package contract

// The golden files under testdata/ are the frozen wire contract: they
// are byte-identical copies of the core repo's
// internal/pipeline/agentcontract/testdata fixtures. If a change here
// breaks these tests, it breaks the agent protocol. Update both repos
// together and bump ProtocolVersion unless an agent that ignores the
// change still stages the workspace and runs the exec correctly. Fixtures
// are regenerated in the core repo (UPDATE_GOLDEN=1) and copied verbatim.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func intPtr(v int) *int       { return &v }
func strPtr(s string) *string { return &s }

// canonicalFetchInput is a run that overlays teacher objects and moves the
// answer, sent at the version that introduced them.
func canonicalFetchInput() FetchSubmissionInput {
	return FetchSubmissionInput{
		ProtocolVersion: ProtocolVersionObjects,
		Downloads: []DownloadSpec{
			{Bucket: "course-1", Prefix: "submissions/42/", TargetDir: "."},
			{Bucket: "course-1", Prefix: "exams/7/marking-scheme/expected/", TargetDir: "expected"},
		},
		Objects: []ObjectSpec{
			{Bucket: "course-1", Key: "exams/7/marking-scheme-asset/q_java/v1/src/main/java/app/Main.java", TargetPaths: []string{"src/main/java/app/Main.java"}},
			{Bucket: "course-1", Key: "exams/7/marking-scheme-asset/q_java/v1/pom.xml", TargetPaths: []string{"pom.xml", "examination-assets/q_java/pom.xml"}},
		},
		Answer: &AnswerSpec{Stem: "q_java", TargetPath: "src/main/java/app/Solution.java"},
	}
}

// canonicalPlacementsFetchInput is a run that places student files: no
// delivery mirror and no answer, teacher objects, and one placement per
// delivered file, one of them over the skeleton stub.
func canonicalPlacementsFetchInput() FetchSubmissionInput {
	return FetchSubmissionInput{
		ProtocolVersion: ProtocolVersionPlacements,
		Downloads: []DownloadSpec{
			{Bucket: "course-1", Prefix: "exams/7/marking-scheme/expected/", TargetDir: "expected"},
		},
		Objects: []ObjectSpec{
			{Bucket: "course-1", Key: "exams/7/marking-scheme-asset/q_java/v1/src/main/java/app/Solution.java", TargetPaths: []string{"src/main/java/app/Solution.java"}},
		},
		Placements: []PlacementSpec{
			{Bucket: "course-1", Key: "submissions/42/q_java/Solution.java", TargetPath: "src/main/java/app/Solution.java"},
			{Bucket: "course-1", Key: "submissions/42/report.pdf", TargetPath: "report.pdf"},
		},
	}
}

func canonicalFetchResult() FetchSubmissionResult {
	return FetchSubmissionResult{
		AgentProtocolVersion: ProtocolVersion,
		AgentVersion:         "v0.9.0",
		Files:                12,
		Bytes:                40960,
	}
}

func canonicalRunExecInput() RunExecInput {
	return RunExecInput{
		ProtocolVersion: ProtocolVersion,
		Stage:           "test",
		ScenarioCode:    "q_sa",
		Spec: ExecSpec{
			Command:          "diff",
			Args:             []string{"--ignore-case", "q_sa.txt", "expected/q_sa.expected"},
			StdinPath:        strPtr("q_sa.in"),
			StdoutPath:       strPtr("q_sa.out"),
			TimeoutMs:        10000,
			OutputLimitBytes: 64 << 20,
			MemoryLimitBytes: 256 << 20,
			Env:              map[string]string{"LANG": "C"},
			Workdir:          ".",
		},
		StdioUpload: StdioUploadSpec{
			Bucket:    "course-1",
			KeyPrefix: "runs/55/test/q_sa",
		},
	}
}

func canonicalExecResult() ExecResult {
	return ExecResult{
		Command:             "diff",
		Args:                []string{"--ignore-case", "q_sa.txt", "expected/q_sa.expected"},
		ExitCode:            intPtr(0),
		TimedOut:            false,
		OutputLimitExceeded: false,
		OutputLimitBytes:    64 << 20,
		StdoutBytes:         512,
		StderrBytes:         0,
		MemoryLimitExceeded: false,
		MemoryLimitBytes:    256 << 20,
		PeakMemoryBytes:     3 << 20,
		StartedAt:           time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC),
		EndedAt:             time.Date(2026, 6, 10, 12, 0, 1, 500000000, time.UTC),
		DurationMs:          1500,
		StdinURI:            URIFor("course-1", "runs/55/test/q_sa/stdin"),
		StdoutURI:           URIFor("course-1", "runs/55/test/q_sa/stdout"),
		StderrURI:           URIFor("course-1", "runs/55/test/q_sa/stderr"),
	}
}

// canonicalInfraErrorExecResult is an exec whose command exited 0 but whose
// stdout upload failed: the error and its kind travel together.
func canonicalInfraErrorExecResult() ExecResult {
	r := canonicalExecResult()
	r.Error = "upload stdout: connection reset by peer"
	r.ErrorKind = ErrorKindInfra
	r.StdoutURI = ""
	return r
}

// canonicalCollectInput collects the whole workspace with the bounds of a
// prompt stage's copy.
func canonicalCollectInput() CollectFilesInput {
	return CollectFilesInput{
		ProtocolVersion: ProtocolVersionFiles,
		Bucket:          "course-1",
		KeyPrefix:       "runs/55/files/review",
		MaxFiles:        FilesMaxCount,
		MaxTotalBytes:   FilesMaxBytes,
		MaxFileBytes:    256 << 10,
	}
}

// canonicalCollectResult lists one uploaded file and one file over the file
// bound, which is listed with its digest and not uploaded, and reports that
// a bound left a file out.
func canonicalCollectResult() CollectFilesResult {
	return CollectFilesResult{
		Files: []CollectedFile{
			{
				Path:     "main.py",
				Size:     12,
				SHA256:   "6f1ed002ab5595859014ebf0951522d9a1e1ef3fb19b3b02a7b1b1d4f0b4c0e1",
				Uploaded: true,
				Key:      FileKey("runs/55/files/review", "6f1ed002ab5595859014ebf0951522d9a1e1ef3fb19b3b02a7b1b1d4f0b4c0e1"),
			},
			{
				Path:   "out/model.bin",
				Size:   300000,
				SHA256: "0c1b2a3948576e5f4d3c2b1a09f8e7d6c5b4a39281706f5e4d3c2b1a09f8e7d6",
			},
		},
		Truncated: true,
	}
}

// canonicalPlaceInput places two files a prompt stage wrote, with the
// teacher's files protected.
func canonicalPlaceInput() PlaceFilesInput {
	return PlaceFilesInput{
		ProtocolVersion: ProtocolVersionFiles,
		Files: []PlaceFileSpec{
			{Bucket: "course-1", Key: "runs/55/written/0a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f9", TargetPath: "main.py", Size: 40, SHA256: "0a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f9"},
			{Bucket: "course-1", Key: "runs/55/written/f9e8d7c6b5a4938271605f4e3d2c1b0af9e8d7c6b5a4938271605f4e3d2c1b0a", TargetPath: "review/notes.txt", Size: 7, SHA256: "f9e8d7c6b5a4938271605f4e3d2c1b0af9e8d7c6b5a4938271605f4e3d2c1b0a"},
		},
		Protected: []string{"tests/test_main.py", "expected"},
	}
}

func canonicalPlaceResult() PlaceFilesResult {
	return PlaceFilesResult{Files: 2, Bytes: 47}
}

func checkGolden(t *testing.T, name string, v any) {
	t.Helper()
	got, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("marshal %s: %v", name, err)
	}
	got = append(got, '\n')

	want, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("missing golden %s (copy from the core repo): %v", name, err)
	}
	if string(want) != string(got) {
		t.Errorf("wire encoding drifted from the frozen contract for %s — if intentional, update BOTH repos' contract copies and goldens, and consider a ProtocolVersion bump\nwant:\n%s\ngot:\n%s", name, want, got)
	}
}

func TestWireEncodingFrozen(t *testing.T) {
	checkGolden(t, "fetch_submission_input.golden.json", canonicalFetchInput())
	checkGolden(t, "fetch_submission_input_placements.golden.json", canonicalPlacementsFetchInput())
	checkGolden(t, "fetch_submission_result.golden.json", canonicalFetchResult())
	checkGolden(t, "run_exec_input.golden.json", canonicalRunExecInput())
	checkGolden(t, "exec_result.golden.json", canonicalExecResult())
	checkGolden(t, "exec_result_infra_error.golden.json", canonicalInfraErrorExecResult())
	checkGolden(t, "collect_files_input.golden.json", canonicalCollectInput())
	checkGolden(t, "collect_files_result.golden.json", canonicalCollectResult())
	checkGolden(t, "place_files_input.golden.json", canonicalPlaceInput())
	checkGolden(t, "place_files_result.golden.json", canonicalPlaceResult())
}

func TestWireDecodingRoundTrips(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "fetch_submission_input.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fetch FetchSubmissionInput
	if err := json.Unmarshal(raw, &fetch); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(canonicalFetchInput(), fetch) {
		t.Errorf("FetchSubmissionInput round-trip mismatch: %+v", fetch)
	}

	raw, err = os.ReadFile(filepath.Join("testdata", "fetch_submission_input_placements.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var placed FetchSubmissionInput
	if err := json.Unmarshal(raw, &placed); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(canonicalPlacementsFetchInput(), placed) {
		t.Errorf("FetchSubmissionInput with placements round-trip mismatch: %+v", placed)
	}

	raw, err = os.ReadFile(filepath.Join("testdata", "run_exec_input.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var in RunExecInput
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(canonicalRunExecInput(), in) {
		t.Errorf("RunExecInput round-trip mismatch: %+v", in)
	}

	raw, err = os.ReadFile(filepath.Join("testdata", "exec_result.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var res ExecResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if !res.StartedAt.Equal(canonicalExecResult().StartedAt) || !reflect.DeepEqual(res.Args, canonicalExecResult().Args) || *res.ExitCode != 0 {
		t.Errorf("ExecResult round-trip mismatch: %+v", res)
	}
	raw, err = os.ReadFile(filepath.Join("testdata", "exec_result_infra_error.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var infra ExecResult
	if err := json.Unmarshal(raw, &infra); err != nil {
		t.Fatal(err)
	}
	if infra.ErrorKind != ErrorKindInfra || infra.Error != canonicalInfraErrorExecResult().Error {
		t.Errorf("ExecResult with an infra error round-trip mismatch: %+v", infra)
	}
	// An exec_result from an agent that predates ErrorKind decodes with no
	// kind, which core treats as a command error.
	if res.ErrorKind != "" {
		t.Errorf("ExecResult without error_kind decoded kind %q, want empty", res.ErrorKind)
	}

	roundTrip(t, "collect_files_input.golden.json", &CollectFilesInput{}, canonicalCollectInput())
	roundTrip(t, "collect_files_result.golden.json", &CollectFilesResult{}, canonicalCollectResult())
	roundTrip(t, "place_files_input.golden.json", &PlaceFilesInput{}, canonicalPlaceInput())
	roundTrip(t, "place_files_result.golden.json", &PlaceFilesResult{}, canonicalPlaceResult())
}

// roundTrip decodes the golden name into into and compares the value it
// points at with want.
func roundTrip[T any](t *testing.T, name string, into *T, want T) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*into, want) {
		t.Errorf("%s round-trip mismatch: %+v", name, *into)
	}
}

// TestProtocolVersions pins the literal versions and activity names, so a
// renumbering or a rename fails here rather than against a deployed core.
// The files activities need version 5, the newest, and the oldest version
// served stays 2, so an agent built for 5 keeps serving a core that sends 2
// to 4.
func TestProtocolVersions(t *testing.T) {
	pins := []struct {
		name      string
		got, want any
	}{
		{"MinProtocolVersion", MinProtocolVersion, 2},
		{"ProtocolVersionObjects", ProtocolVersionObjects, 3},
		{"ProtocolVersionPlacements", ProtocolVersionPlacements, 4},
		{"ProtocolVersionFiles", ProtocolVersionFiles, 5},
		{"ProtocolVersion", ProtocolVersion, ProtocolVersionFiles},
		{"CollectFilesActivity", CollectFilesActivity, "ghost-collect-files"},
		{"PlaceFilesActivity", PlaceFilesActivity, "ghost-place-files"},
		{"FilesInvalidErrorType", FilesInvalidErrorType, "GhostFilesInvalid"},
	}
	for _, p := range pins {
		if p.got != p.want {
			t.Errorf("%s = %v, want %v", p.name, p.got, p.want)
		}
	}
}

// TestFilePathValid asserts which workspace paths the files activities
// accept. A path that is absolute, unclean, or climbs out with ".." would
// let a placement write outside the workspace; a path JSON cannot carry
// unchanged (invalid UTF-8) would name a different file in the manifest
// than on disk.
func TestFilePathValid(t *testing.T) {
	long := strings.Repeat("a/", FilePathMaxBytes/2)
	valid := []string{
		"main.py",
		"src/main/java/App.java",
		".hidden",
		"a..b",
		"name with spaces.txt",
		"\u00e9t\u00e9.txt",
		"\u4f5c\u696d/\u7b54\u6848.py",
		strings.Repeat("n", 255),
		long[:FilePathMaxBytes-1] + "b",
	}
	invalid := []string{
		"",
		".",
		"..",
		"/etc/passwd",
		"../escape",
		"a/../../escape",
		"a/..",
		"a/./b",
		"./a",
		"a//b",
		"a/",
		"a\\b",
		"tab\there",
		"new\nline",
		"nul\x00byte",
		"del\x7f",
		"c1\u0085",
		"bad\xffutf8",
		strings.Repeat("n", 256),
		long + "b",
	}
	for _, p := range valid {
		if !FilePathValid(p) {
			t.Errorf("FilePathValid(%q) = false, want true", p)
		}
	}
	for _, p := range invalid {
		if FilePathValid(p) {
			t.Errorf("FilePathValid(%q) = true, want false", p)
		}
	}
}

// TestSHA256Valid asserts that only 64 lower-case hex digits are a digest,
// so a digest that differs only in case cannot name a second key.
func TestSHA256Valid(t *testing.T) {
	digest := strings.Repeat("0123456789abcdef", 4)
	if !SHA256Valid(digest) {
		t.Errorf("SHA256Valid(%q) = false, want true", digest)
	}
	for _, s := range []string{strings.ToUpper(digest), digest[:63], digest + "0", digest[:63] + "g", ""} {
		if SHA256Valid(s) {
			t.Errorf("SHA256Valid(%q) = true, want false", s)
		}
	}
	if got, want := FileKey("runs/55/files/review", digest), "runs/55/files/review/"+digest; got != want {
		t.Errorf("FileKey = %q, want %q", got, want)
	}
}
