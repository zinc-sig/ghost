package helpers

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/zinc-sig/ghost/cmd/config"
	contextparser "github.com/zinc-sig/ghost/internal/context"
	"github.com/zinc-sig/ghost/internal/filetree"
	"github.com/zinc-sig/ghost/internal/upload"
)

// BuildUploadConfig builds upload configuration from all sources
func BuildUploadConfig(cfg *config.UploadConfig) (map[string]any, error) {
	// Use the new generic builder with GHOST_UPLOAD_CONFIG prefix
	result, err := contextparser.BuildContextWithPrefix(
		"GHOST_UPLOAD_CONFIG",
		cfg.Config,
		cfg.ConfigKV,
		cfg.ConfigFile,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to build upload config: %w", err)
	}

	if result == nil {
		return make(map[string]any), nil
	}

	if m, ok := result.(map[string]any); ok {
		return m, nil
	}

	return nil, fmt.Errorf("upload config must be an object/map")
}

// parseUploadEnv and toLowerSnakeCase are no longer needed - using ParseEnvWithPrefix

// ParseUploadFiles parses the upload files list and returns a map of local to remote paths
// Format: local[:remote] where remote is optional (defaults to local path).
// A local path can name a file or a directory.
func ParseUploadFiles(files []string) (map[string]string, error) {
	result := make(map[string]string)

	for _, file := range files {
		if file == "" {
			continue
		}

		var localPath, remotePath string
		parts := strings.SplitN(file, ":", 2)

		if len(parts) == 2 {
			// Explicit mapping: local:remote
			localPath = strings.TrimSpace(parts[0])
			remotePath = strings.TrimSpace(parts[1])
		} else {
			// No colon: use same path for both
			localPath = strings.TrimSpace(file)
			remotePath = localPath
		}

		if localPath == "" {
			return nil, fmt.Errorf("empty local path in upload file specification: %s", file)
		}
		if remotePath == "" {
			return nil, fmt.Errorf("empty remote path in upload file specification: %s", file)
		}

		// Check for duplicate local paths
		if _, exists := result[localPath]; exists {
			return nil, fmt.Errorf("duplicate local path in upload files: %s", localPath)
		}

		result[localPath] = remotePath
	}

	return result, nil
}

// ValidateUploadFiles checks if all specified files and directories exist
func ValidateUploadFiles(files map[string]string) error {
	for localPath := range files {
		if _, err := os.Stat(localPath); err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("upload file does not exist: %s", localPath)
			}
			return fmt.Errorf("failed to check upload file %s: %w", localPath, err)
		}
	}
	return nil
}

// SetupUploadProvider creates and configures an upload provider
func SetupUploadProvider(cfg *config.UploadConfig, dryRun bool) (upload.Provider, map[string]any, error) {
	if cfg.Provider == "" {
		return nil, nil, nil
	}

	uploadConf, err := BuildUploadConfig(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to build upload config: %w", err)
	}

	provider, err := upload.NewProvider(cfg.Provider)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create upload provider: %w", err)
	}

	// Skip actual configuration/validation in dry run mode
	if !dryRun {
		if err := provider.Configure(uploadConf); err != nil {
			return nil, nil, fmt.Errorf("failed to configure upload provider: %w", err)
		}
	}

	return provider, uploadConf, nil
}

// HandleUploads uploads files using the provider
// files: map of standard output/error files (local -> remote)
// additionalFiles: map of additional files and directories to upload
// (local -> remote); a directory is uploaded with everything below it
func HandleUploads(provider upload.Provider, files map[string]string, additionalFiles map[string]string, verbose bool, dryRun bool) error {
	if provider == nil {
		return nil
	}

	// Merge all files to upload
	allFiles := make(map[string]string)
	for k, v := range files {
		allFiles[k] = v
	}
	for k, v := range additionalFiles {
		if _, exists := allFiles[k]; exists {
			return fmt.Errorf("additional file conflicts with standard output file: %s", k)
		}
		allFiles[k] = v
	}

	if dryRun {
		fmt.Fprintln(os.Stderr, "[DRY RUN] Would upload the following files:")
		// Show standard files first
		for localPath, remotePath := range files {
			fmt.Fprintf(os.Stderr, "  %s → %s (standard)\n", localPath, remotePath)
		}
		// Then show additional files
		for localPath, remotePath := range additionalFiles {
			kind := "additional"
			if info, err := os.Stat(localPath); err == nil && info.IsDir() {
				kind = "additional folder"
			}
			fmt.Fprintf(os.Stderr, "  %s → %s (%s)\n", localPath, remotePath, kind)
		}
		return nil
	}

	ctx := context.Background()
	for localPath, remotePath := range allFiles {
		info, err := os.Stat(localPath)
		if err != nil {
			return fmt.Errorf("failed to open %s for upload: %w", localPath, err)
		}
		if info.IsDir() {
			err = uploadDir(ctx, provider, localPath, remotePath, verbose)
		} else {
			err = uploadFile(ctx, provider, localPath, remotePath, verbose)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// uploadFile uploads the file at localPath to remotePath.
func uploadFile(ctx context.Context, provider upload.Provider, localPath, remotePath string, verbose bool) error {
	f, err := os.Open(localPath)
	if err != nil {
		return fmt.Errorf("failed to open %s for upload: %w", localPath, err)
	}
	defer func() { _ = f.Close() }()
	return uploadReader(ctx, provider, f, remotePath, verbose)
}

// uploadReader uploads what r holds to remotePath.
func uploadReader(ctx context.Context, provider upload.Provider, r io.Reader, remotePath string, verbose bool) error {
	if err := provider.Upload(ctx, r, remotePath); err != nil {
		return fmt.Errorf("failed to upload to %s: %w", remotePath, err)
	}
	if verbose {
		fmt.Fprintf(os.Stderr, "✓ Uploaded to: %s\n", remotePath)
	}
	return nil
}

// uploadDir uploads every regular file below the directory localPath to its
// path in the directory, under remotePath. The command that ran can have
// written the directory, so no symbolic link is followed, localPath itself
// included: links and special files are left out and counted on stderr, and
// a file or directory that cannot be opened fails the upload.
func uploadDir(ctx context.Context, provider upload.Provider, localPath, remotePath string, verbose bool) error {
	// The walk starts at the parent, so localPath is opened below it without
	// following a link. ".", ".." and "/" name no entry of a parent.
	clean := filepath.Clean(localPath)
	root, start := filepath.Dir(clean), filepath.Base(clean)
	if start == "." || start == ".." || start == string(filepath.Separator) {
		root, start = clean, ""
	}
	if start != "" {
		if info, err := os.Lstat(clean); err == nil && !info.IsDir() {
			return fmt.Errorf("failed to upload %s: it is a symbolic link to a directory", localPath)
		}
	}
	leftOut := 0
	w := &filetree.Walker{
		Root: root,
		Visit: func(rel string, f *os.File, _ int64) error {
			below := strings.TrimPrefix(strings.TrimPrefix(rel, start), "/")
			return uploadReader(ctx, provider, f, path.Join(remotePath, below), verbose)
		},
		LeftOut: func(rel string, err error) error {
			if err != nil {
				return fmt.Errorf("failed to upload %s: %w", filepath.Join(root, rel), err)
			}
			leftOut++
			return nil
		},
	}
	if err := w.Walk(ctx, start); err != nil {
		return err
	}
	if leftOut > 0 {
		fmt.Fprintf(os.Stderr, "Left out of the upload of %s: %d symbolic links or special files\n", localPath, leftOut)
	}
	return nil
}

// PrintUploadInfo prints upload configuration in verbose mode
func PrintUploadInfo(provider upload.Provider, config map[string]any, outputPath, stderrPath string, additionalFiles map[string]string, dryRun bool) {
	header := "Upload Configuration"
	if dryRun {
		header = "Upload Configuration (DRY RUN)"
	}
	fmt.Fprintln(os.Stderr, "========================================")
	fmt.Fprintln(os.Stderr, header)
	fmt.Fprintln(os.Stderr, "========================================")
	fmt.Fprintf(os.Stderr, "Provider:       %s\n", provider.Name())

	// Print relevant config based on provider type
	if provider.Name() == "minio" {
		if endpoint, ok := config["endpoint"]; ok {
			fmt.Fprintf(os.Stderr, "Endpoint:       %v\n", endpoint)
		}
		if bucket, ok := config["bucket"]; ok {
			fmt.Fprintf(os.Stderr, "Bucket:         %v\n", bucket)
		}
		if prefix, ok := config["prefix"]; ok && prefix != "" {
			fmt.Fprintf(os.Stderr, "Prefix:         %v\n", prefix)
		}
		// Redact sensitive fields
		if _, ok := config["access_key"]; ok {
			fmt.Fprintf(os.Stderr, "Access Key:     ***REDACTED***\n")
		}
		if _, ok := config["secret_key"]; ok {
			fmt.Fprintf(os.Stderr, "Secret Key:     ***REDACTED***\n")
		}
	}

	fmt.Fprintf(os.Stderr, "Output Path:    %s\n", outputPath)
	fmt.Fprintf(os.Stderr, "Stderr Path:    %s\n", stderrPath)

	// Print additional files if any
	if len(additionalFiles) > 0 {
		fmt.Fprintln(os.Stderr, "Additional Files:")
		for localPath, remotePath := range additionalFiles {
			fmt.Fprintf(os.Stderr, "  %s → %s\n", localPath, remotePath)
		}
	}

	fmt.Fprintln(os.Stderr, "----------------------------------------")
}
