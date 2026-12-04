// Package contract is the FROZEN wire contract between core's grading
// workflows and the ghost agent (RFD 0015 Decision 3: the command
// channel is Temporal; the agent is a worker on a per-run task queue and
// each command is an activity).
//
// This file is a duplicated-but-pinned copy of the core repo's
// internal/pipeline/agentcontract/contract.go (RFD 0015): the golden JSON
// fixtures under testdata/ are byte-identical across the two repos and pin
// the encoding (Temporal's default data converter marshals activity
// payloads as JSON, so the json tags below are the wire format). Editing
// this file requires the same edit to the core copy, the same update to
// both repos' testdata goldens, and a ProtocolVersion bump unless an agent
// that ignores the change still stages the workspace and runs the exec
// correctly; a field that is optional on the wire can still need the bump.
package contract

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ProtocolVersion is the newest protocol this contract describes and is
// carried on every activity input. The agent accepts any version from
// MinProtocolVersion to its own ProtocolVersion and echoes the version it
// was sent; outside that range it fails the activity with a non-retryable
// ApplicationError of type ProtocolMismatchErrorType, so a stale agent
// surfaces as "agent too old, rebuild the environment image" at the
// readiness handshake instead of as a payload decode error mid-run.
//
// Version 2 requires memory-budget enforcement and the concurrency setting
// in EnvMaxConcurrentExecs, which the container memory cap depends on.
// Version 3 (ProtocolVersionObjects) adds FetchSubmissionInput.Objects and
// FetchSubmissionInput.Answer, version 4 (ProtocolVersionPlacements) adds
// FetchSubmissionInput.Placements, and version 5 (ProtocolVersionFiles)
// adds CollectFilesActivity and PlaceFilesActivity. An input carrying a
// field below the version that introduced it, or one of those activities
// sent below 5, is a mismatch. Core sends the lowest version whose fields
// and activities the run uses, so an agent built for 5 serves a core still
// sending 2 to 4, and an image whose agent predates 5 keeps grading every
// run that neither collects nor places files.
const ProtocolVersion = 5

// MinProtocolVersion is the oldest protocol the agent still serves. Core
// sends it for a run that uses no field of a later version.
const MinProtocolVersion = 2

// ProtocolVersionObjects is the version that introduced
// FetchSubmissionInput.Objects and FetchSubmissionInput.Answer. Core sends
// it for a run that uses either and places no student file.
const ProtocolVersionObjects = 3

// ProtocolVersionPlacements is the version that introduced
// FetchSubmissionInput.Placements. Core sends it for a run that places
// student files.
const ProtocolVersionPlacements = 4

// ProtocolVersionFiles is the version that introduced CollectFilesActivity
// and PlaceFilesActivity. Core sends it on every activity of a run that
// schedules either, the fetch included, so an agent that predates 5 fails
// the run at the readiness handshake rather than at the first of those
// activities, which such an agent has not registered.
const ProtocolVersionFiles = 5

// ProtocolMismatchErrorType is the Temporal ApplicationError type the
// agent uses for version-skew failures. Core treats it as terminal for
// the run (non-retryable): retrying cannot fix a stale image.
const ProtocolMismatchErrorType = "GhostProtocolMismatch"

// StagingInvalidErrorType is the Temporal ApplicationError type the agent
// uses when the workspace cannot be staged as instructed and a rerun cannot
// fix it: a teacher file (an object, or a file mirrored from a mount) would
// be destroyed by the answer, an object, or a student placement, because it
// is a directory holding a teacher file at the write's target or sits where
// the target needs a directory; one object's targets nest (one is inside
// another); or an object's key does not exist. Core treats it as a
// configuration failure of the marking scheme and does not retry. Nothing
// the student delivers raises it: a delivered file or directory in the way
// is removed, several delivered root files matching the stem are resolved
// by name order, and a placement key that does not exist is a plain
// activity error (see PlacementSpec).
const StagingInvalidErrorType = "GhostStagingInvalid"

// FilesInvalidErrorType is the Temporal ApplicationError type the agent
// uses when a CollectFilesInput or a PlaceFilesInput cannot be carried out
// and a rerun cannot fix it: a path FilePathValid refuses, a bound out of
// range, two placement targets that are equal or nest, a target that would
// replace a protected path, an object whose content does not match its
// declared size or SHA-256, or a workspace entry in a target's way that the
// agent is not permitted to remove. Core fails the stage the activity
// serves and does not retry. A missing object key, a storage failure, and a
// file that changes while it is collected are plain, retryable errors.
const FilesInvalidErrorType = "GhostFilesInvalid"

// Activity names the agent registers on its per-run task queue and the
// PipelineRunWorkflow schedules by name.
const (
	// FetchSubmissionActivity is always the run's first activity. Its
	// schedule-to-start timeout doubles as the readiness gate (an agent
	// that never connects never starts it), and its result carries the
	// agent's protocol version for the skew check.
	FetchSubmissionActivity = "ghost-fetch-submission"
	// RunExecActivity runs exactly one resolved exec spec per invocation,
	// a single (stage, scenario) pair, never a batch (RFD 0015 Decision
	// 1: per-exec command granularity).
	RunExecActivity = "ghost-run-exec"
	// CollectFilesActivity uploads regular files of the workspace under the
	// run's storage prefix and returns their manifest (CollectFilesInput).
	// It needs ProtocolVersionFiles.
	CollectFilesActivity = "ghost-collect-files"
	// PlaceFilesActivity writes stored objects to workspace paths between
	// two exec activities (PlaceFilesInput). It needs ProtocolVersionFiles.
	PlaceFilesActivity = "ghost-place-files"
)

// Agent boot configuration environment variables, injected by the
// runner backend at dispatch. The names are part of this contract; the
// delivery mechanism (plain env vs file vs secret mount) is the v1
// interim and may be hardened (RFD 0015 Decision 8) without renaming.
// The agent must read these at boot and scrub them from the
// environment it spawns student commands with.
const (
	EnvTemporalAddress   = "GHOST_AGENT_TEMPORAL_ADDRESS"
	EnvTemporalNamespace = "GHOST_AGENT_TEMPORAL_NAMESPACE"
	EnvTaskQueue         = "GHOST_AGENT_TASK_QUEUE"
	// EnvTemporalAuthToken is empty in the trusted-network interim; once
	// the per-run-queue token authorizer ships, it is required.
	EnvTemporalAuthToken = "GHOST_AGENT_TEMPORAL_AUTH_TOKEN"

	EnvStorageEndpoint  = "GHOST_AGENT_STORAGE_ENDPOINT"
	EnvStorageAccessKey = "GHOST_AGENT_STORAGE_ACCESS_KEY"
	EnvStorageSecretKey = "GHOST_AGENT_STORAGE_SECRET_KEY"
	// EnvStorageSessionToken is empty with static interim credentials; it
	// is populated once per-run STS credentials ship.
	EnvStorageSessionToken = "GHOST_AGENT_STORAGE_SESSION_TOKEN"
	EnvStorageSecure       = "GHOST_AGENT_STORAGE_SECURE"

	// EnvWorkdir is the run workspace root all relative paths resolve
	// against (downloads land here; ExecSpec.Workdir is relative to it).
	EnvWorkdir = "GHOST_AGENT_WORKDIR"

	// EnvMaxConcurrentExecs bounds how many run-exec activities the agent
	// serves at once. Core sets it at dispatch and sizes the container's
	// memory cap from the same number, because every concurrently running
	// exec's memory budget must fit under the cap for the per-exec budget
	// to bind before the cap does. An unset or non-positive value leaves
	// the agent's own default in effect.
	EnvMaxConcurrentExecs = "GHOST_AGENT_MAX_CONCURRENT_EXECS"
)

// FetchSubmissionInput asks the agent to download the run's inputs (the
// student submission and the derived/config assets) into the run
// workspace (RFD 0015 Decision 7: the agent fetches its own inputs).
//
// The agent stages the workspace in this order, on every attempt from
// scratch: every Downloads entry in list order, then the answer is set
// aside (see AnswerSpec), then every Objects entry in list order, then the
// answer is placed, then every Placements entry in list order. A later
// write replaces whatever an earlier one left at the same path, so a
// teacher object overwrites a student-delivered file and a student
// placement overwrites a teacher object. Objects and Answer require
// protocol 3 and Placements requires protocol 4; an input below those
// versions carries none of them.
type FetchSubmissionInput struct {
	ProtocolVersion int            `json:"protocol_version"`
	Downloads       []DownloadSpec `json:"downloads"`
	// Objects are single teacher-owned files written to one or more
	// workspace paths after the prefix downloads.
	Objects []ObjectSpec `json:"objects,omitempty"`
	// Answer names the student's answer file and where it ends up. Present
	// whenever the run carries Objects or a submission path, so the answer
	// survives the object overlay.
	Answer *AnswerSpec `json:"answer,omitempty"`
	// Placements are single student files from the delivery, each written
	// to one workspace path after the objects and the answer.
	Placements []PlacementSpec `json:"placements,omitempty"`
}

// DownloadSpec is one object-storage prefix to mirror into the
// workspace. The agent must apply path-traversal defence: an object key
// under Prefix must never produce a file outside TargetDir (reject
// keys whose relative path escapes, e.g. via "..").
type DownloadSpec struct {
	Bucket string `json:"bucket"`
	Prefix string `json:"prefix"`
	// TargetDir is relative to the run workspace root; "." for the root.
	TargetDir string `json:"target_dir"`
}

// ObjectSpec is one object-storage key written to every TargetPaths entry.
// Each target is relative to the run workspace root and must resolve
// inside it; the agent creates missing parent directories, and a file
// where a parent directory must be or a directory at the target is
// removed before the write. The object is fetched before any target is
// prepared, so a missing key (StagingInvalidErrorType) changes nothing in
// the workspace; two targets where one is inside the other, or a target
// that would destroy a mounted teacher file, is StagingInvalidErrorType.
type ObjectSpec struct {
	Bucket      string   `json:"bucket"`
	Key         string   `json:"key"`
	TargetPaths []string `json:"target_paths"`
}

// AnswerSpec identifies the student's answer file among the downloaded
// root files and says where the agent places it once the objects are
// written. The answer is the regular file at the workspace root whose name
// minus its extension equals Stem, read from the files the current attempt
// downloaded, never from an earlier attempt. No match is a no-op (a teacher
// stub at the target, if any, stays); when several root files match, the
// first by byte-wise name order is the answer and the others stay where
// they are, because only the student's delivery can produce that shape.
// The answer is placed after the objects and always wins its target: a
// teacher object at the same path is replaced, and a student-delivered
// file or directory in the way is removed. A teacher directory at the
// target (holding an object's file or a file mirrored from a mount), or a
// teacher file where a parent directory of the target must be, is
// StagingInvalidErrorType.
type AnswerSpec struct {
	Stem string `json:"stem"`
	// TargetPath is relative to the run workspace root. Empty means the
	// answer is restored under its original root name after the objects
	// are written, so a teacher object with that name cannot replace it.
	TargetPath string `json:"target_path"`
}

// PlacementSpec is a student placement: one object-storage key from the
// student's delivery written to TargetPath, which is relative to the run
// workspace root and must resolve inside it. Placements are written after
// the objects and the answer, and each wins its target the way the answer
// does: a teacher object or a file mirrored from a mount at the same path
// is replaced, so a student file replaces a skeleton stub, and a delivered
// file or directory in the way is removed. A teacher directory at the
// target, or a teacher file where a parent directory of the target must
// be, is StagingInvalidErrorType. The object is fetched before the target
// is prepared, so a missing key changes nothing in the workspace; it fails
// the activity with a plain, retryable error rather than
// StagingInvalidErrorType, because a delivered file missing from storage
// is not a problem of the marking scheme.
type PlacementSpec struct {
	Bucket     string `json:"bucket"`
	Key        string `json:"key"`
	TargetPath string `json:"target_path"`
}

// FetchSubmissionResult reports the download outcome and completes the
// readiness/version handshake.
type FetchSubmissionResult struct {
	AgentProtocolVersion int `json:"agent_protocol_version"`
	// AgentVersion is the ghost build version (diagnostics only; the
	// protocol version is what gates compatibility).
	AgentVersion string `json:"agent_version"`
	Files        int    `json:"files"`
	Bytes        int64  `json:"bytes"`
}

// RunExecInput is one resolved exec command. The workflow schedules one
// per (stage, scenario) on the per-run queue; stage/scenario_code are
// echoed for the agent's logging/tracing only. The workflow keys the
// result by the activity it scheduled, and dependency gating (skipped)
// is entirely the workflow's concern.
type RunExecInput struct {
	ProtocolVersion int             `json:"protocol_version"`
	Stage           string          `json:"stage"`
	ScenarioCode    string          `json:"scenario_code"`
	Spec            ExecSpec        `json:"spec"`
	StdioUpload     StdioUploadSpec `json:"stdio_upload"`
}

// StdioUploadSpec tells the agent where to upload the captured stdio.
// Keys are KeyPrefix + "/stdin" | "/stdout" | "/stderr"; the resulting
// URIs (see URIFor) are opaque handles to everything downstream.
type StdioUploadSpec struct {
	Bucket    string `json:"bucket"`
	KeyPrefix string `json:"key_prefix"`
}

// ExecSpec is the wire form of one scenario's command after RFD 0013
// inheritance/merge (the unit of work of RFD 0015 § Terminology).
//
// Semantics the agent must honour:
//   - No shell: Command is the program, Args the argument vector.
//   - Stdin: StdinContent is an inline literal the agent materialises
//     (and uploads as the stdin artifact); StdinPath is a workspace-
//     relative (or absolute, e.g. /dev/null) file. At most one is set.
//   - StdoutPath/StderrPath are *file write* destinations relative to
//     the effective workdir, for later stages to consume. Stream capture
//     to object storage happens unconditionally regardless of these.
//   - Workdir is relative to the run workspace root ("." = root).
//   - Env is overlaid on the agent's *scrubbed* base environment. The
//     student process must never inherit the GHOST_AGENT_* credentials.
type ExecSpec struct {
	Command      string   `json:"command"`
	Args         []string `json:"args"`
	StdinContent *string  `json:"stdin_content,omitempty"`
	StdinPath    *string  `json:"stdin_path,omitempty"`
	StdoutPath   *string  `json:"stdout_path,omitempty"`
	StderrPath   *string  `json:"stderr_path,omitempty"`
	// TimeoutMs of 0 means the runtime default applies (agent-side).
	TimeoutMs int64 `json:"timeout_ms"`
	// OutputLimitBytes caps every file the command (and its descendants)
	// writes, per file (stdio captures included), via RLIMIT_FSIZE in the
	// child; breach kills the writer with SIGXFSZ and the exec is flagged
	// (ExecResult.OutputLimitExceeded), mirroring the timeout's
	// kill-and-flag semantics. Deliberately per-file, unlike supervise's
	// total-budget --max-output-bytes. 0 means the runtime default applies
	// (agent-side, GHOST_AGENT_DEFAULT_OUTPUT_LIMIT).
	OutputLimitBytes int64 `json:"output_limit_bytes"`
	// MemoryLimitBytes budgets the anonymous memory of the exec's process
	// group. The agent samples the group and kills it when the sum passes
	// the budget, flagging ExecResult.MemoryLimitExceeded; the container's
	// cgroup cap backstops what sampling misses, and the agent attributes
	// a kernel kill at the cap to the exec as well. Core sends the
	// effective budget on every exec. 0 means no per-exec budget, so only
	// the container cap applies; unlike OutputLimitBytes, 0 selects no
	// agent-side default, because an agent that enforced a default of its
	// own under a core that sizes the container without one would kill
	// execs the container had room for.
	MemoryLimitBytes int64             `json:"memory_limit_bytes"`
	Env              map[string]string `json:"env,omitempty"`
	Workdir          string            `json:"workdir"`
}

// ExecResult carries the RFD 0013 exec_result fields the agent can know
// on its own. The workflow owns the rest: `skipped` (dependency gating)
// and the derived per-scenario/stage state. The empty string on
// Error/URIs encodes the contract's null, matching the persistence layer.
type ExecResult struct {
	// Command/Args echo the resolved values actually executed.
	Command string   `json:"command"`
	Args    []string `json:"args"`
	// ExitCode is null only when the process could not be spawned (in
	// which case Error explains why).
	ExitCode *int `json:"exit_code"`
	// TimedOut reports that the agent killed the process for exceeding
	// its timeout (the exec still produces a result, not an error).
	TimedOut bool `json:"timed_out"`
	// OutputLimitExceeded reports that the exec hit its per-file output
	// limit (ExecSpec.OutputLimitBytes / the agent default): either the
	// kernel killed the direct child with SIGXFSZ, or a stdio capture
	// reached the limit even though the child exited normally (a
	// descendant took the signal, or a handler swallowed it and writes
	// failed with EFBIG). Like TimedOut, the exec still produces a
	// result, not an error.
	OutputLimitExceeded bool `json:"output_limit_exceeded"`
	// OutputLimitBytes echoes the per-file limit that was enforced for
	// this exec (spec value or agent default), so the flag above is
	// readable without the config at hand. 0 = no limit was enforced.
	OutputLimitBytes int64 `json:"output_limit_bytes"`
	// StdoutBytes/StderrBytes are the captured sizes on disk after the
	// exec (before upload). With OutputLimitExceeded set they show which
	// stream hit the cap; on normal runs they are grader-facing metadata.
	StdoutBytes int64 `json:"stdout_bytes"`
	StderrBytes int64 `json:"stderr_bytes"`
	// MemoryLimitExceeded reports that the exec was ended for memory:
	// the agent killed the process group past ExecSpec.MemoryLimitBytes,
	// or the kernel killed a process in the group at the container cap
	// and the agent attributed that kill from the cgroup's oom_kill
	// counter. Like TimedOut, it is a result, not an error.
	MemoryLimitExceeded bool `json:"memory_limit_exceeded"`
	// MemoryLimitBytes echoes the budget enforced for this exec, so the
	// flag above is readable without the config at hand. 0 = no per-exec
	// budget was enforced.
	MemoryLimitBytes int64 `json:"memory_limit_bytes"`
	// PeakMemoryBytes is the largest sampled anonymous-memory sum of the
	// exec's process group. 0 = not measured.
	PeakMemoryBytes int64 `json:"peak_memory_bytes"`
	// Error is a human-readable failure of the exec itself (spawn error,
	// upload failure, and so on). The empty string means none. A non-zero
	// exit is not an error.
	Error string `json:"error,omitempty"`
	// ErrorKind classifies Error; see ErrorKind. It is empty when Error is
	// empty, and also when the agent predates the field, in which case
	// core treats the error as it treats ErrorKindCommand.
	ErrorKind  ErrorKind `json:"error_kind,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	EndedAt    time.Time `json:"ended_at"`
	DurationMs int64     `json:"duration_ms"`
	// Stdio URIs: always populated for stdout/stderr on an executed
	// command (zero-byte object for empty output); StdinURI populated
	// iff stdin was provided. The empty string means not captured.
	StdinURI  string `json:"stdin_uri,omitempty"`
	StdoutURI string `json:"stdout_uri,omitempty"`
	StderrURI string `json:"stderr_uri,omitempty"`
}

// ErrorKind says whether a rerun of the exec in a fresh container could
// clear its error, which decides how core treats the exec's run. The field
// is additive and optional: an agent that predates it sends no kind, a core
// that predates it ignores the kind, and either way the error is treated as
// ErrorKindCommand. Core treats a kind it does not know the same way.
type ErrorKind string

const (
	// ErrorKindInfra is a failure of the agent or the infrastructure it
	// depends on, which nothing the command does can produce: an object
	// storage upload, the agent's own staging, spawning the sandboxed child,
	// or waiting for it. Core fails the run as an infrastructure failure and
	// retries it, and a run whose retry fails the same way is left without
	// results, so its scores are ungraded rather than zero. When an exec
	// has several errors and one of them is infra, the kind is infra.
	ErrorKindInfra ErrorKind = "infra"
	// ErrorKindCommand is a failure the command or its spec causes, which a
	// rerun repeats: the command left a directory, a file, or a symlink at
	// a workspace path the agent writes (the workdir or a capture copy
	// destination), or a spec path leaves the workspace. Core records the
	// scenario as an error and scores it as the formula says.
	ErrorKindCommand ErrorKind = "command"
)

// URIFor is the frozen stdio-URI format: s3://<bucket>/<key>. The URI is
// an opaque dereferenceable handle: only core's artifact-serving layer
// ever parses it back.
func URIFor(bucket, key string) string {
	return "s3://" + bucket + "/" + key
}

// Bounds of the files activities. The agent enforces each of them whatever
// an input says.
const (
	// FilesMaxCount bounds CollectFilesInput.MaxFiles and the number of
	// PlaceFilesInput.Files.
	FilesMaxCount = 1024
	// FilesMaxBytes bounds CollectFilesInput.MaxTotalBytes and the summed
	// sizes of PlaceFilesInput.Files.
	FilesMaxBytes = 16 << 20
	// FilePathMaxBytes bounds one path; FilePathValid refuses a longer one.
	FilePathMaxBytes = 1024
	// FilesMaxPathBytes bounds the summed byte lengths of the paths one
	// collect result lists, or one place input targets. JSON writes a byte
	// as at most a six-byte escape, so the paths of one payload stay well
	// inside Temporal's payload limit.
	FilesMaxPathBytes = 128 << 10
)

// CollectFilesInput asks the agent to upload regular files of the workspace
// under the run's storage prefix and return their manifest. The agent walks
// without following a symbolic link and lists only regular files whose path
// FilePathValid accepts; any other entry, and a file or directory it cannot
// open, is left out, which is not truncation. A file a bound leaves out marks
// the result Truncated and the walk goes on, so a later file that fits is
// still listed. A retry over the same workspace uploads the same bytes to the
// same keys and returns the same result. README.md states the walk order.
type CollectFilesInput struct {
	ProtocolVersion int `json:"protocol_version"`
	// Bucket and KeyPrefix name where content goes: a listed file within
	// MaxFileBytes is uploaded to FileKey(KeyPrefix, its SHA-256) in Bucket.
	Bucket    string `json:"bucket"`
	KeyPrefix string `json:"key_prefix"`
	// Paths are the workspace-relative files and directories to collect,
	// each "." or a path FilePathValid accepts; empty collects the whole
	// workspace. A path that does not exist, or is a symbolic link, adds
	// nothing.
	Paths []string `json:"paths,omitempty"`
	// MaxFiles bounds the number of files listed, from 1 to FilesMaxCount.
	MaxFiles int `json:"max_files"`
	// MaxTotalBytes bounds the summed sizes of the files listed, uploaded or
	// not, from 1 to FilesMaxBytes.
	MaxTotalBytes int64 `json:"max_total_bytes"`
	// MaxFileBytes bounds the size of a file that is uploaded, from 1 to
	// MaxTotalBytes. A larger file that fits the other bounds is listed with
	// its size and digest and is not uploaded.
	MaxFileBytes int64 `json:"max_file_bytes"`
}

// CollectFilesResult is the manifest of one collect.
type CollectFilesResult struct {
	// Files are the listed files in byte-wise path order.
	Files []CollectedFile `json:"files"`
	// Truncated reports that a bound left out at least one regular file the
	// walk reached with a path FilePathValid accepts, or that the walk
	// stopped at the agent's limit on the directory entries one collect
	// reads.
	Truncated bool `json:"truncated"`
}

// CollectedFile is one listed file. Size and SHA256 (lower-case hex)
// describe the whole content the agent read; the agent never lists part of
// a file.
type CollectedFile struct {
	// Path is workspace-relative, and FilePathValid accepts it.
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	// Uploaded reports that the content is stored at Key, which is
	// FileKey(CollectFilesInput.KeyPrefix, SHA256). A file over
	// CollectFilesInput.MaxFileBytes has Uploaded false and an empty Key.
	Uploaded bool   `json:"uploaded"`
	Key      string `json:"key,omitempty"`
}

// PlaceFilesInput asks the agent to write stored objects to workspace
// paths, such as the files a prompt stage wrote, before the next exec
// stage. The agent checks every target first, then downloads every object
// into its staging area and checks its size and SHA-256, and writes only
// when all of them pass; a refusal, a mismatch, or a missing key changes
// nothing in the workspace. Each target is written as a new file with mode
// 0644, so a symbolic link or a hard link at the target is replaced and
// never written through, and anything else at the target or where a parent
// directory must be is removed. A retry writes the same files.
type PlaceFilesInput struct {
	ProtocolVersion int `json:"protocol_version"`
	// Files are written in list order: at most FilesMaxCount, with summed
	// sizes of at most FilesMaxBytes and no two targets equal or nested.
	Files []PlaceFileSpec `json:"files"`
	// Protected are workspace-relative paths no target may replace. A target
	// equal to one, inside one, or holding one below it is refused. The
	// check compares paths and does not read the workspace, so it gives the
	// same answer on a retry.
	Protected []string `json:"protected,omitempty"`
}

// PlaceFileSpec is one stored object written to one workspace path. Size
// and SHA256 (lower-case hex) are what the object must hold; the agent reads
// at most Size plus one byte of it.
type PlaceFileSpec struct {
	Bucket string `json:"bucket"`
	Key    string `json:"key"`
	// TargetPath is workspace-relative, and FilePathValid accepts it.
	TargetPath string `json:"target_path"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
}

// PlaceFilesResult counts the files and bytes a place wrote.
type PlaceFilesResult struct {
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
}

// FileKey is the frozen storage key of collected content: the key prefix, a
// slash, and the content's lower-case hex SHA-256. Equal contents share one
// object, so a retried collect writes the same keys.
func FileKey(keyPrefix, sha256 string) string {
	return keyPrefix + "/" + sha256
}

// FilePathValid reports whether p is a workspace path the files activities
// accept: 1 to FilePathMaxBytes bytes of valid UTF-8, relative, with names
// separated by single slashes, each name 1 to 255 bytes and neither "." nor
// "..", and no backslash or control character.
func FilePathValid(p string) bool {
	if p == "" || len(p) > FilePathMaxBytes || !utf8.ValidString(p) {
		return false
	}
	if strings.ContainsFunc(p, func(r rune) bool { return r == '\\' || unicode.IsControl(r) }) {
		return false
	}
	for name := range strings.SplitSeq(p, "/") {
		if name == "" || name == "." || name == ".." || len(name) > 255 {
			return false
		}
	}
	return true
}

// SHA256Valid reports whether s is a SHA-256 digest in the form the files
// activities use: 64 lower-case hex digits.
func SHA256Valid(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
