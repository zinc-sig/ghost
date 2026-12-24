# Configuration Reference

Complete reference for all Ghost configuration options including command-line flags and environment variables.

## Command-Line Flags

### Common I/O Flags (run, exec, supervise, diff)

| Flag | Short | Description | Required | Default |
|------|-------|-------------|----------|---------|
| `--input` | `-i` | Input file to redirect to stdin | ✅ Yes | - |
| `--output` | `-o` | Output file to capture stdout (supports `local:remote` syntax on `run`/`diff`) | ✅ Yes | - |
| `--stderr` | `-e` | Error file to capture stderr (supports `local:remote` syntax on `run`/`diff`) | ✅ Yes | - |
| `--help` | `-h` | Show help information | No | - |

`--verbose`/`-v` and `--score` are available on `run` and `diff` only.

### Execution Timeout

| Flag | Short | Description | Commands | Default |
|------|-------|-------------|----------|---------|
| `--timeout` | `-t` | Execution timeout (e.g., 30s, 2m, 500ms) | `run`, `supervise`, `diff` | - |

`--timeout` is **not** available on `exec`: exec replaces the process via `execve`, so no parent survives to enforce a deadline. Enforce `exec` timeouts from the caller/orchestrator (the grading agent wraps each `ghost exec` in its own timer) or use `ghost supervise`.

### Exec & Supervise Isolation Flags

Available **only** on `exec` and `supervise`. Network isolation is the container/cluster's responsibility (egress NetworkPolicy), not ghost's.

| Flag | Description | Required | Default |
|------|-------------|----------|---------|
| `--landlock` | Apply Landlock filesystem restrictions only, no namespaces (Linux only) | No | `false` |
| `--workdir` | Working directory for Landlock read-write rules | No | Current directory |
| `--max-pids` | Maximum processes for current user via RLIMIT_NPROC (includes ghost itself; 0 = no limit) | No | `0` |
| `--seccomp-profile-json` | Inline Docker-format seccomp profile JSON (single-sourced from core) compiled to a BPF syscall filter and installed via `seccomp(2)` with TSYNC; empty applies no filter (opt-in, Linux only) | No | `""` (no filter) |
| `--oom-victim` | `exec` only. Write 1000 to `/proc/self/oom_score_adj` before Landlock so the kernel kills the command tree, not the parent, at the container memory cap; descendants inherit it and Landlock blocks lowering it | No | `false` |

### Supervise-Only Flags

See [USAGE.md](USAGE.md#supervise-mode) for the result-trailer schema and stream frame.

| Flag | Description | Required | Default |
|------|-------------|----------|---------|
| `--max-output-bytes` | Total `/output` byte cap (stdout + stderr), enforced at write time; excess is dropped and `truncated` is set | No | `1048576` |
| `--result-file` | Path the result trailer JSON is written to | No | `/output/.result` |

### Legacy `run`/`diff` Sandbox Flags

The legacy `run` and `diff` commands keep the original `--sandbox` flag, which applies Landlock filesystem restrictions (Linux only). Network isolation is the container/cluster's responsibility (egress NetworkPolicy), not ghost's. These flags are **not** available on `exec`/`supervise` (use `--landlock`/`--workdir` there).

| Flag | Description | Required | Default |
|------|-------------|----------|---------|
| `--sandbox` | Apply Landlock filesystem isolation (Linux only) | No | `false` |
| `--sandbox-workdir` | Working directory for Landlock read-write rules | No | Current directory |

### Heartbeat Flags

| Flag | Description | Required | Default |
|------|-------------|----------|---------|
| `--interval` | Duration between heartbeat writes (e.g., 5s, 1m) | No | `10s` |
| `--file` | File path to write heartbeat timestamps to | No | `/output/.heartbeat` |

### Diff-Specific Flags

| Flag | Short | Description | Required | Default |
|------|-------|-------------|----------|---------|
| `--expected` | `-x` | Expected file to compare against | ✅ Yes | - |
| `--diff-flags` | - | Flags to pass to diff command | No | - |

Common diff flags for grading:
- `--ignore-trailing-space` or `-Z`: Ignore white space at line end
- `--ignore-space-change` or `-b`: Ignore changes in amount of white space
- `--ignore-all-space` or `-w`: Ignore all white space
- `--ignore-blank-lines` or `-B`: Ignore blank line changes

ghost runs `diff` with `LC_ALL=C`, whatever locale the image sets. GNU
diffutils 3.12 does not apply `-Z` under a UTF-8 locale, and musl's default
locale on Alpine is UTF-8, so the C locale is what makes the result the same
on every image. In the C locale `-b` and `-w` treat only ASCII white space as
white space, and `-i` folds only ASCII letters. Other bytes, such as UTF-8
text, are compared exactly.

### Context Configuration Flags

| Flag | Description | Example |
|------|-------------|---------|
| `--context` | Context data as JSON string | `'{"user": "alice", "env": "prod"}'` |
| `--context-kv` | Key=value pairs (repeatable) | `"user_id=123" "score=95.5"` |
| `--context-file` | Path to JSON file | `metadata.json` |

### Upload Configuration Flags

| Flag | Description | Example |
|------|-------------|---------|
| `--upload-provider` | Provider type | `minio` |
| `--upload-config` | Configuration as JSON | `'{"endpoint": "localhost:9000"}'` |
| `--upload-config-kv` | Config key=value pairs (repeatable) | `"bucket=results"` |
| `--upload-config-file` | Path to config JSON file | `upload-config.json` |
| `--upload-files` | Additional files or folders to upload (repeatable) | `"output.bin"`, `"local.txt:remote/path.txt"` or `"out/:results/"` |

### Webhook Configuration Flags

| Flag | Description | Default |
|------|-------------|---------|
| `--webhook-url` | Webhook endpoint URL | - |
| `--webhook-method` | HTTP method (GET, POST, PUT, PATCH, DELETE) | `POST` |
| `--webhook-auth-type` | Authentication type (none, bearer, api-key) | `none` |
| `--webhook-auth-token` | Authentication token | - |
| `--webhook-retries` | Maximum retry attempts (0 = no retries) | `3` |
| `--webhook-retry-delay` | Initial delay between retries | `1s` |
| `--webhook-timeout` | Total timeout for webhook including retries | `30s` |
| `--webhook-config` | Configuration as JSON | - |
| `--webhook-config-kv` | Config key=value pairs (repeatable) | - |
| `--webhook-config-file` | Path to config JSON file | - |

## Environment Variables

### Context Variables

| Variable | Description | Example |
|----------|-------------|---------|
| `GHOST_CONTEXT` | JSON object for context data | `{"env": "production"}` |
| `GHOST_CONTEXT_*` | Individual context keys (lowercased) | `GHOST_CONTEXT_USER_ID=123` |

**Type Inference**: Values in `GHOST_CONTEXT_*` variables are automatically converted:
- Numbers: `"123"` becomes `123`, `"3.14"` becomes `3.14`
- Booleans: `"true"` becomes `true`, `"false"` becomes `false`
- Strings: Everything else remains as strings

### Sandbox Variables

| Variable | Description | Default |
|----------|-------------|---------|
| `GHOST_LANDLOCK_BEST_EFFORT` | When `true`, `exec --landlock`, `supervise --landlock`, `run --sandbox`, and the agent run commands without Landlock on a kernel that does not enforce it, instead of refusing. For development hosts only. | `false` |

### Upload Configuration Variables

| Variable | Description | Example |
|----------|-------------|---------|
| `GHOST_UPLOAD_CONFIG_ENDPOINT` | MinIO/S3 endpoint | `localhost:9000` or `http://localhost:9000` |
| `GHOST_UPLOAD_CONFIG_ACCESS_KEY` | Access key | `minioadmin` |
| `GHOST_UPLOAD_CONFIG_SECRET_KEY` | Secret key | `minioadmin` |
| `GHOST_UPLOAD_CONFIG_BUCKET` | Target bucket | `ghost-results` |
| `GHOST_UPLOAD_CONFIG_PREFIX` | Path prefix | `tests/` |
| `GHOST_UPLOAD_CONFIG_SECURE` | Enable SSL (ignored if protocol in endpoint) | `true` |
| `GHOST_UPLOAD_CONFIG_*` | Any other MinIO/S3 option | Various |

### Webhook Configuration Variables

| Variable | Description | Default |
|----------|-------------|---------|
| `GHOST_WEBHOOK_URL` | Webhook endpoint | - |
| `GHOST_WEBHOOK_METHOD` | HTTP method | `POST` |
| `GHOST_WEBHOOK_AUTH_TYPE` | Auth type (none, bearer, api-key) | `none` |
| `GHOST_WEBHOOK_AUTH_TOKEN` | Auth token | - |
| `GHOST_WEBHOOK_RETRIES` | Max retry attempts | `3` |
| `GHOST_WEBHOOK_RETRY_DELAY` | Initial retry delay | `1s` |
| `GHOST_WEBHOOK_TIMEOUT` | Total timeout including retries | `30s` |
| `GHOST_WEBHOOK_*` | Any other webhook option | Various |

## Configuration Precedence

When the same configuration key appears in multiple sources, the precedence order is:

1. **Direct flags** (highest priority) - e.g., `--webhook-url`
2. **Key-value pairs** - e.g., `--webhook-config-kv "url=..."`
3. **JSON string** - e.g., `--webhook-config '{"url": "..."}'`
4. **Config file** - e.g., `--webhook-config-file config.json`
5. **Environment variables** (lowest priority) - e.g., `GHOST_WEBHOOK_URL`

An explicitly passed `--webhook-*` flag wins over `--webhook-config`/`--webhook-config-kv`/`--webhook-config-file`/env even when the flag's value equals its default (e.g. `--webhook-method POST`), because precedence is keyed off which flags were explicitly set, not their values.

### Example: Multiple Configuration Sources

```bash
# Environment variable (lowest priority)
export GHOST_WEBHOOK_URL=https://default.example.com

# Config file (webhook-config.json)
{
  "url": "https://file.example.com",
  "retries": 5
}

# Command with multiple sources
ghost run -i input.txt -o output.txt -e stderr.txt \
  --webhook-config-file webhook-config.json \       # Sets URL to file.example.com
  --webhook-config '{"url": "https://json.example.com"}' \  # Overrides to json.example.com
  --webhook-config-kv "url=https://kv.example.com" \       # Overrides to kv.example.com
  --webhook-url https://flag.example.com \                 # Final override to flag.example.com
  -- ./my-command

# Result: URL will be https://flag.example.com
```

## Provider-Specific Configuration

### MinIO/S3 Upload Configuration

Required fields:
- `endpoint`: MinIO/S3 endpoint (with or without protocol)
  - With protocol: `http://localhost:9000` or `https://s3.amazonaws.com`
  - Without protocol: `localhost:9000` (uses `secure` config or defaults to HTTPS)
- `access_key`: Access key for authentication
- `secret_key`: Secret key for authentication
- `bucket`: Target bucket name

Optional fields:
- `prefix`: Path prefix for uploaded files
- `secure`: Enable SSL/TLS (default: true)
  - Automatically set based on protocol if included in endpoint
  - `http://` sets secure=false, `https://` sets secure=true
  - Only used when endpoint has no protocol prefix
- `region`: AWS region (for S3)

#### Output File Upload Syntax

The output and stderr flags support `local:remote` syntax when using upload providers:

Format: `local_path:remote_path`
- **With colon**: Saves to `local_path` and uploads to `remote_path`
- **Without colon** (backward compatible): Creates temp file, uploads to specified path
- Allows keeping local copies while uploading to remote storage

Examples:
```bash
# Save locally AND upload
-o local_output.txt:remote/output.txt

# Backward compatible (temp file, upload only)
-o remote/output.txt

# Mixed usage
-o results.log:uploads/results.log -e /dev/null
```

#### Additional Files Upload

The `--upload-files` flag allows uploading files and folders created by your command alongside the standard output/stderr files.

Format: `local_path[:remote_path]`
- If remote path is omitted, the local path is used as the remote path
- Can be specified multiple times for multiple files
- Files and folders are validated to exist after command execution
- A folder is uploaded with every file below it, and the files keep their paths in the folder
- In a folder, symbolic links and special files are left out, and a line on stderr gives their number. A folder that is itself a symbolic link, or that holds a file or folder that cannot be read, fails the upload. An empty folder uploads nothing
- All uploads respect the configured prefix

Examples:
```bash
# Upload with same local/remote path
--upload-files "output.bin"

# Upload with different remote path  
--upload-files "local.txt:remote/path.txt"

# Multiple files
--upload-files "result1.csv" \
--upload-files "result2.csv:data/result2.csv" \
--upload-files "summary.json:reports/summary.json"

# A folder: out/plots/a.png is uploaded to results/plots/a.png
--upload-files "out/:results/"
```

Example configurations:

```json
// Using protocol in endpoint (recommended)
{
  "endpoint": "https://s3.amazonaws.com",
  "access_key": "AKIAIOSFODNN7EXAMPLE",
  "secret_key": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
  "bucket": "my-bucket",
  "prefix": "ghost-outputs/",
  "region": "us-east-1"
}

// Using explicit secure flag (backward compatible)
{
  "endpoint": "localhost:9000",
  "access_key": "minioadmin",
  "secret_key": "minioadmin",
  "bucket": "test-bucket",
  "secure": false
}

// Protocol in URL overrides secure flag
{
  "endpoint": "http://minio.local:9000",
  "access_key": "admin",
  "secret_key": "password",
  "bucket": "uploads",
  "secure": true  // Ignored - http:// forces secure=false
}
```

### Webhook Retry Behavior

The webhook client implements exponential backoff with the following behavior:

- **Initial delay**: Configured via `retry_delay` (default: 1s)
- **Backoff multiplier**: 2.0 (doubles each retry)
- **Max delay**: 30 seconds (caps the retry delay)
- **Retryable status codes**: 408, 429, 500, 502, 503, 504

Example retry sequence with defaults:
1. First retry: 1 second delay
2. Second retry: 2 seconds delay
3. Third retry: 4 seconds delay
4. Fourth retry: 8 seconds delay
5. Fifth retry: 16 seconds delay
6. Sixth+ retry: 30 seconds delay (capped)

## JSON Output Fields

### Always Present Fields

| Field | Type | Description |
|-------|------|-------------|
| `command` | string | Full command that was executed |
| `status` | string | Execution status: "success", "failed", or "timeout" |
| `input` | string | Input file path |
| `output` | string | Output file path |
| `stderr` | string | Stderr file path |
| `exit_code` | integer | Process exit code (-1 for timeout) |
| `execution_time` | integer | Execution time in milliseconds |

### Optional Fields

| Field | Type | When Present |
|-------|------|--------------|
| `expected` | string | Only in diff command output |
| `timeout` | integer | When `--timeout` flag is used (milliseconds) |
| `score` | string | When `--score` flag is used. A decimal number written as a JSON string, for example `"95.5"`, so no digits are lost: the given score if the command exits with 0, otherwise `"0"` |
| `context` | object/any | When context is provided via any method |
| `webhook_sent` | boolean | When webhook is configured |
| `webhook_error` | string | When webhook fails (empty on success) |

## Configuration Examples

### Full Context Configuration

```bash
# Using all context input methods with precedence
export GHOST_CONTEXT='{"env": "production"}'
export GHOST_CONTEXT_BUILD_ID=123

echo '{"version": "1.0.0"}' > context.json

ghost run -i input.txt -o output.txt -e stderr.txt \
  --context-file context.json \
  --context '{"feature": "auth"}' \
  --context-kv "user=alice" \
  --context-kv "priority=high" \
  -- ./my-app

# Resulting context:
# {
#   "env": "production",     # from environment
#   "build_id": 123,         # from environment
#   "version": "1.0.0",      # from file
#   "feature": "auth",       # from JSON flag
#   "user": "alice",         # from key-value
#   "priority": "high"       # from key-value
# }
```

### Complete Webhook Configuration

```bash
# Configure webhook with all options
ghost run -i input.txt -o output.txt -e stderr.txt \
  --webhook-url https://api.example.com/webhooks/ghost \
  --webhook-method POST \
  --webhook-auth-type bearer \
  --webhook-auth-token "eyJhbGciOiJIUzI1NiIs..." \
  --webhook-retries 5 \
  --webhook-retry-delay 2s \
  --webhook-timeout 45s \
  -- ./critical-process
```

### MinIO Upload with Environment Variables

```bash
# Set up MinIO configuration
export GHOST_UPLOAD_CONFIG_ENDPOINT=minio.example.com
export GHOST_UPLOAD_CONFIG_ACCESS_KEY=myaccesskey
export GHOST_UPLOAD_CONFIG_SECRET_KEY=mysecretkey
export GHOST_UPLOAD_CONFIG_BUCKET=results
export GHOST_UPLOAD_CONFIG_PREFIX=ci-builds/
export GHOST_UPLOAD_CONFIG_SECURE=true

# Run with upload enabled
ghost run -i test.txt -o output.txt -e stderr.txt \
  --upload-provider minio \
  -- ./run-tests

# Files will be uploaded to:
# minio.example.com/results/ci-builds/output.txt
# minio.example.com/results/ci-builds/stderr.txt
```