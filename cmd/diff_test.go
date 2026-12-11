package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// captureOutput captures stdout during function execution
func captureOutput(f func() error) (string, error) {
	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	err := f()

	_ = w.Close()
	os.Stdout = old

	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	return buf.String(), err
}

func TestDiffCommand(t *testing.T) {
	tests := []struct {
		name            string
		setupFiles      func(t *testing.T, tmpDir string) (input, expected string)
		score           string
		useScore        bool
		wantExitCode    int
		wantScore       *string
		checkDiffOutput func(t *testing.T, diffOutput string)
	}{
		{
			name: "identical files",
			setupFiles: func(t *testing.T, tmpDir string) (string, string) {
				content := "Hello, World!\nThis is a test file.\n"
				input := filepath.Join(tmpDir, "input.txt")
				expected := filepath.Join(tmpDir, "expected.txt")

				_ = os.WriteFile(input, []byte(content), 0644)
				_ = os.WriteFile(expected, []byte(content), 0644)

				return input, expected
			},
			useScore:     true,
			score:        "100",
			wantExitCode: 0,
			wantScore:    stringPtr("100"),
			checkDiffOutput: func(t *testing.T, diffOutput string) {
				if diffOutput != "" {
					t.Errorf("Expected empty diff output for identical files, got: %s", diffOutput)
				}
			},
		},
		{
			name: "different files",
			setupFiles: func(t *testing.T, tmpDir string) (string, string) {
				input := filepath.Join(tmpDir, "input.txt")
				expected := filepath.Join(tmpDir, "expected.txt")

				_ = os.WriteFile(input, []byte("Line 1\nLine 2\nLine 3\n"), 0644)
				_ = os.WriteFile(expected, []byte("Line 1\nLine 2 modified\nLine 3\n"), 0644)

				return input, expected
			},
			useScore:     true,
			score:        "100",
			wantExitCode: 1,
			wantScore:    stringPtr("0"),
			checkDiffOutput: func(t *testing.T, diffOutput string) {
				if !strings.Contains(diffOutput, "Line 2") {
					t.Errorf("Expected diff output to contain 'Line 2', got: %s", diffOutput)
				}
			},
		},
		{
			name: "without score flag",
			setupFiles: func(t *testing.T, tmpDir string) (string, string) {
				content := "Same content"
				input := filepath.Join(tmpDir, "input.txt")
				expected := filepath.Join(tmpDir, "expected.txt")

				_ = os.WriteFile(input, []byte(content), 0644)
				_ = os.WriteFile(expected, []byte(content), 0644)

				return input, expected
			},
			useScore:     false,
			wantExitCode: 0,
			wantScore:    nil,
		},
		{
			name: "empty files",
			setupFiles: func(t *testing.T, tmpDir string) (string, string) {
				input := filepath.Join(tmpDir, "input.txt")
				expected := filepath.Join(tmpDir, "expected.txt")

				_ = os.WriteFile(input, []byte(""), 0644)
				_ = os.WriteFile(expected, []byte(""), 0644)

				return input, expected
			},
			useScore:     true,
			score:        "50",
			wantExitCode: 0,
			wantScore:    stringPtr("50"),
		},
		{
			name: "one empty one non-empty",
			setupFiles: func(t *testing.T, tmpDir string) (string, string) {
				input := filepath.Join(tmpDir, "input.txt")
				expected := filepath.Join(tmpDir, "expected.txt")

				_ = os.WriteFile(input, []byte("Content"), 0644)
				_ = os.WriteFile(expected, []byte(""), 0644)

				return input, expected
			},
			useScore:     true,
			score:        "75",
			wantExitCode: 1,
			wantScore:    stringPtr("0"),
			checkDiffOutput: func(t *testing.T, diffOutput string) {
				if !strings.Contains(diffOutput, "Content") {
					t.Errorf("Expected diff output to contain 'Content', got: %s", diffOutput)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			inputFile, expectedFile := tt.setupFiles(t, tmpDir)
			outputFile := filepath.Join(tmpDir, "diff_output.txt")
			stderrFile := filepath.Join(tmpDir, "diff_stderr.txt")

			// Reset flags
			diffInputFile = inputFile
			diffExpectedFile = expectedFile
			diffOutputFile = outputFile
			diffStderrFile = stderrFile
			diffFlags = ""
			diffCommonFlags.ScoreSet = tt.useScore
			diffCommonFlags.Score = tt.score

			// Capture output
			output, err := captureOutput(func() error {
				return diffCommand(diffCmd, []string{})
			})

			if err != nil {
				t.Fatalf("diffCommand returned error: %v", err)
			}

			// Parse JSON output
			var result struct {
				Command       string  `json:"command"`
				Input         string  `json:"input"`
				Expected      *string `json:"expected,omitempty"`
				Output        string  `json:"output"`
				Stderr        string  `json:"stderr"`
				ExitCode      int     `json:"exit_code"`
				ExecutionTime int64   `json:"execution_time"`
				Score         *string `json:"score,omitempty"`
			}
			if err := json.Unmarshal([]byte(output), &result); err != nil {
				t.Fatalf("Failed to parse JSON output: %v\nOutput: %s", err, output)
			}

			// Check exit code
			if result.ExitCode != tt.wantExitCode {
				t.Errorf("Exit code = %d, want %d", result.ExitCode, tt.wantExitCode)
			}

			// Check score
			if tt.wantScore == nil {
				if result.Score != nil {
					t.Errorf("Score should be nil, got %s", *result.Score)
				}
			} else {
				if result.Score == nil {
					t.Errorf("Score should not be nil, expected %s", *tt.wantScore)
				} else if *result.Score != *tt.wantScore {
					t.Errorf("Score = %s, want %s", *result.Score, *tt.wantScore)
				}
			}

			// Check diff output if provided
			if tt.checkDiffOutput != nil {
				diffContent, err := os.ReadFile(outputFile)
				if err != nil {
					t.Fatalf("Failed to read diff output file: %v", err)
				}
				tt.checkDiffOutput(t, string(diffContent))
			}

			// Verify execution time is reasonable
			if result.ExecutionTime < 0 {
				t.Errorf("Execution time should be non-negative, got %d", result.ExecutionTime)
			}
		})
	}
}

func TestDiffCommandValidation(t *testing.T) {
	tests := []struct {
		name         string
		inputFile    string
		expectedFile string
		outputFile   string
		stderrFile   string
		wantError    string
	}{
		{
			name:         "missing input flag",
			inputFile:    "",
			expectedFile: "expected.txt",
			outputFile:   "output.txt",
			stderrFile:   "stderr.txt",
			wantError:    "required flag 'input' not set",
		},
		{
			name:         "missing expected flag",
			inputFile:    "input.txt",
			expectedFile: "",
			outputFile:   "output.txt",
			stderrFile:   "stderr.txt",
			wantError:    "required flag 'expected' not set",
		},
		{
			name:         "missing output flag",
			inputFile:    "input.txt",
			expectedFile: "expected.txt",
			outputFile:   "",
			stderrFile:   "stderr.txt",
			wantError:    "required flag 'output' not set",
		},
		{
			name:         "missing stderr flag",
			inputFile:    "input.txt",
			expectedFile: "expected.txt",
			outputFile:   "output.txt",
			stderrFile:   "",
			wantError:    "required flag 'stderr' not set",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Set flags
			diffInputFile = tt.inputFile
			diffExpectedFile = tt.expectedFile
			diffOutputFile = tt.outputFile
			diffStderrFile = tt.stderrFile
			diffFlags = ""

			err := diffCommand(diffCmd, []string{})

			if err == nil {
				t.Fatal("Expected error but got none")
			}

			if !strings.Contains(err.Error(), tt.wantError) {
				t.Errorf("Error = %v, want error containing %q", err, tt.wantError)
			}
		})
	}
}

func TestDiffCommandWithNestedDirectories(t *testing.T) {
	tmpDir := t.TempDir()

	// Create input files
	inputFile := filepath.Join(tmpDir, "input.txt")
	expectedFile := filepath.Join(tmpDir, "expected.txt")
	_ = os.WriteFile(inputFile, []byte("test"), 0644)
	_ = os.WriteFile(expectedFile, []byte("test"), 0644)

	// Use nested directory for output
	outputFile := filepath.Join(tmpDir, "nested", "dirs", "diff_output.txt")
	stderrFile := filepath.Join(tmpDir, "nested", "dirs", "diff_stderr.txt")

	// Set flags
	diffInputFile = inputFile
	diffExpectedFile = expectedFile
	diffOutputFile = outputFile
	diffStderrFile = stderrFile
	diffFlags = ""
	diffCommonFlags.ScoreSet = false

	// Run command
	_, err := captureOutput(func() error {
		return diffCommand(diffCmd, []string{})
	})

	if err != nil {
		t.Fatalf("diffCommand returned error: %v", err)
	}

	// Verify nested directories were created
	if _, err := os.Stat(outputFile); os.IsNotExist(err) {
		t.Errorf("Output file was not created in nested directory")
	}
}

// TestDiffCommandWithFlags tests the --diff-flags option
func TestDiffCommandWithFlags(t *testing.T) {
	tests := []struct {
		name         string
		setupFiles   func(t *testing.T, tmpDir string) (input, expected string)
		diffFlags    string
		wantExitCode int
		wantScore    *string
		useScore     bool
		score        string
	}{
		{
			name: "ignore trailing space",
			setupFiles: func(t *testing.T, tmpDir string) (string, string) {
				input := filepath.Join(tmpDir, "input.txt")
				expected := filepath.Join(tmpDir, "expected.txt")

				// Files differ only in trailing spaces
				_ = os.WriteFile(input, []byte("Line 1  \nLine 2    \nLine 3\n"), 0644)
				_ = os.WriteFile(expected, []byte("Line 1\nLine 2\nLine 3\n"), 0644)

				return input, expected
			},
			diffFlags:    "--ignore-trailing-space",
			wantExitCode: 0,
			useScore:     true,
			score:        "100",
			wantScore:    stringPtr("100"),
		},
		{
			name: "ignore trailing space short flag",
			setupFiles: func(t *testing.T, tmpDir string) (string, string) {
				input := filepath.Join(tmpDir, "input.txt")
				expected := filepath.Join(tmpDir, "expected.txt")

				_ = os.WriteFile(input, []byte("test  \n"), 0644)
				_ = os.WriteFile(expected, []byte("test\n"), 0644)

				return input, expected
			},
			diffFlags:    "-Z",
			wantExitCode: 0,
		},
		{
			name: "ignore space change",
			setupFiles: func(t *testing.T, tmpDir string) (string, string) {
				input := filepath.Join(tmpDir, "input.txt")
				expected := filepath.Join(tmpDir, "expected.txt")

				// Files differ in amount of spaces
				_ = os.WriteFile(input, []byte("Line  1\nLine    2\n"), 0644)
				_ = os.WriteFile(expected, []byte("Line 1\nLine 2\n"), 0644)

				return input, expected
			},
			diffFlags:    "--ignore-space-change",
			wantExitCode: 0,
			useScore:     true,
			score:        "100",
			wantScore:    stringPtr("100"),
		},
		{
			name: "ignore all space",
			setupFiles: func(t *testing.T, tmpDir string) (string, string) {
				input := filepath.Join(tmpDir, "input.txt")
				expected := filepath.Join(tmpDir, "expected.txt")

				// Files differ in all whitespace
				_ = os.WriteFile(input, []byte("L i n e 1\n"), 0644)
				_ = os.WriteFile(expected, []byte("Line1\n"), 0644)

				return input, expected
			},
			diffFlags:    "--ignore-all-space",
			wantExitCode: 0,
		},
		{
			name: "ignore blank lines",
			setupFiles: func(t *testing.T, tmpDir string) (string, string) {
				input := filepath.Join(tmpDir, "input.txt")
				expected := filepath.Join(tmpDir, "expected.txt")

				// Files differ only in blank lines
				_ = os.WriteFile(input, []byte("Line 1\n\n\nLine 2\n"), 0644)
				_ = os.WriteFile(expected, []byte("Line 1\nLine 2\n"), 0644)

				return input, expected
			},
			diffFlags:    "--ignore-blank-lines",
			wantExitCode: 0,
		},
		{
			name: "multiple flags combined",
			setupFiles: func(t *testing.T, tmpDir string) (string, string) {
				input := filepath.Join(tmpDir, "input.txt")
				expected := filepath.Join(tmpDir, "expected.txt")

				// Files differ in trailing spaces and blank lines
				_ = os.WriteFile(input, []byte("Line 1  \n\nLine 2    \n\n"), 0644)
				_ = os.WriteFile(expected, []byte("Line 1\nLine 2\n"), 0644)

				return input, expected
			},
			diffFlags:    "--ignore-trailing-space --ignore-blank-lines",
			wantExitCode: 0,
			useScore:     true,
			score:        "100",
			wantScore:    stringPtr("100"),
		},
		{
			name: "short flags combined",
			setupFiles: func(t *testing.T, tmpDir string) (string, string) {
				input := filepath.Join(tmpDir, "input.txt")
				expected := filepath.Join(tmpDir, "expected.txt")

				_ = os.WriteFile(input, []byte("Line  1 \n\n"), 0644)
				_ = os.WriteFile(expected, []byte("Line 1\n"), 0644)

				return input, expected
			},
			diffFlags:    "-b -B",
			wantExitCode: 0,
		},
		{
			name: "flags don't match differences",
			setupFiles: func(t *testing.T, tmpDir string) (string, string) {
				input := filepath.Join(tmpDir, "input.txt")
				expected := filepath.Join(tmpDir, "expected.txt")

				// Real content difference, not just whitespace
				_ = os.WriteFile(input, []byte("Line 1\n"), 0644)
				_ = os.WriteFile(expected, []byte("Line 2\n"), 0644)

				return input, expected
			},
			diffFlags:    "--ignore-trailing-space",
			wantExitCode: 1,
			useScore:     true,
			score:        "100",
			wantScore:    stringPtr("0"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			inputFile, expectedFile := tt.setupFiles(t, tmpDir)
			outputFile := filepath.Join(tmpDir, "diff_output.txt")
			stderrFile := filepath.Join(tmpDir, "diff_stderr.txt")

			// Reset flags
			diffInputFile = inputFile
			diffExpectedFile = expectedFile
			diffOutputFile = outputFile
			diffStderrFile = stderrFile
			diffFlags = tt.diffFlags
			diffCommonFlags.ScoreSet = tt.useScore
			diffCommonFlags.Score = tt.score

			// Capture output
			output, err := captureOutput(func() error {
				return diffCommand(diffCmd, []string{})
			})

			if err != nil {
				t.Fatalf("diffCommand returned error: %v", err)
			}

			// Parse JSON output
			var result struct {
				Command       string  `json:"command"`
				Input         string  `json:"input"`
				Expected      *string `json:"expected,omitempty"`
				Output        string  `json:"output"`
				Stderr        string  `json:"stderr"`
				ExitCode      int     `json:"exit_code"`
				ExecutionTime int64   `json:"execution_time"`
				Score         *string `json:"score,omitempty"`
			}
			if err := json.Unmarshal([]byte(output), &result); err != nil {
				t.Fatalf("Failed to parse JSON output: %v\nOutput: %s", err, output)
			}

			// Check exit code
			if result.ExitCode != tt.wantExitCode {
				t.Errorf("Exit code = %d, want %d", result.ExitCode, tt.wantExitCode)
			}

			// Check score if applicable
			if tt.wantScore == nil {
				if result.Score != nil {
					t.Errorf("Score should be nil, got %s", *result.Score)
				}
			} else {
				if result.Score == nil {
					t.Errorf("Score should not be nil, expected %s", *tt.wantScore)
				} else if *result.Score != *tt.wantScore {
					t.Errorf("Score = %s, want %s", *result.Score, *tt.wantScore)
				}
			}
		})
	}
}

// Helper function to create string pointer
func stringPtr(s string) *string {
	return &s
}

// TestDiffCommandRunsInCLocale asserts that ghost runs diff with LC_ALL=C when
// its own locale is UTF-8. GNU diffutils 3.12 ignores -Z under a UTF-8 locale,
// so a diff that inherited the locale would fail trailing-space comparisons. A
// stub diff on PATH records the locale it receives, so the result does not
// depend on the diffutils version installed on the test host.
func TestDiffCommandRunsInCLocale(t *testing.T) {
	stubDir := t.TempDir()
	stub := "#!/bin/sh\nprintf '%s' \"$LC_ALL\"\n"
	if err := os.WriteFile(filepath.Join(stubDir, "diff"), []byte(stub), 0755); err != nil {
		t.Fatalf("write stub diff: %v", err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("LC_ALL", "C.UTF-8")

	tmpDir := t.TempDir()
	diffInputFile = filepath.Join(tmpDir, "input.txt")
	diffExpectedFile = filepath.Join(tmpDir, "expected.txt")
	diffOutputFile = filepath.Join(tmpDir, "diff_output.txt")
	diffStderrFile = filepath.Join(tmpDir, "diff_stderr.txt")
	diffFlags = "-Z"
	diffCommonFlags.ScoreSet = false
	diffCommonFlags.Score = ""
	_ = os.WriteFile(diffInputFile, []byte("test  \n"), 0644)
	_ = os.WriteFile(diffExpectedFile, []byte("test\n"), 0644)

	if _, err := captureOutput(func() error {
		return diffCommand(diffCmd, []string{})
	}); err != nil {
		t.Fatalf("diffCommand returned error: %v", err)
	}

	got, err := os.ReadFile(diffOutputFile)
	if err != nil {
		t.Fatalf("read diff output: %v", err)
	}
	if string(got) != "C" {
		t.Errorf("diff ran with LC_ALL = %q, want %q", got, "C")
	}
}
