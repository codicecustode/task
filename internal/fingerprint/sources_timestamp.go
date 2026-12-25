package fingerprint

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zeebo/xxh3"

	"github.com/go-task/task/v3/taskfile/ast"
)

// TimestampChecker checks if any source change compared with the generated files,
// using file modifications timestamps.
type TimestampChecker struct {
	tempDir string
	dry     bool
}

func NewTimestampChecker(tempDir string, dry bool) *TimestampChecker {
	return &TimestampChecker{
		tempDir: tempDir,
		dry:     dry,
	}
}

// IsUpToDate implements the Checker interface
func (checker *TimestampChecker) IsUpToDate(t *ast.Task) (bool, error) {
	if len(t.Sources) == 0 {
		return false, nil
	}

	sources, err := Globs(t.Dir, t.Sources, t.ShouldUseGitignore())
	if err != nil {
		return false, nil
	}

	// If generates are declared, ensure they all exist. A missing generated
	// file means the task must run regardless of timestamps.
	if len(t.Generates) > 0 {
		for _, g := range t.Generates {
			// Exclusion patterns don't represent output files; skip them.
			if g.Negate {
				continue
			}
			files, err := glob(t.Dir, g.Glob)
			if os.IsNotExist(err) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			if len(files) == 0 {
				return false, nil
			}
		}
	}

	generates, err := Globs(t.Dir, t.Generates, t.ShouldUseGitignore())
	if err != nil {
		return false, nil
	}
	if hasOutputGlob(t) && !outputsPresent(outputListPath(checker.tempDir, t), generates) {
		return false, nil
	}

	timestampFile := checker.timestampFilePath(t)

	// If the file exists, add the file path to the generates.
	// If the generate file is old, the task will be executed.
	_, err = os.Stat(timestampFile)
	if err == nil {
		generates = append(generates, timestampFile)
	} else {
		// Create the timestamp file for the next execution when the file does not exist.
		if !checker.dry {
			if err := os.MkdirAll(filepath.Dir(timestampFile), 0o755); err != nil {
				return false, err
			}
			f, err := os.Create(timestampFile)
			if err != nil {
				return false, err
			}
			f.Close()
		}
	}

	taskTime := time.Now()

	// Compare the time of the generates and sources. If the generates are old, the task will be executed.

	// Get the max time of the generates.
	generateMaxTime, err := getMaxTime(generates...)
	if err != nil || generateMaxTime.IsZero() {
		return false, nil
	}

	// Check if any of the source files is newer than the max time of the generates.
	shouldUpdate, err := anyFileNewerThan(sources, generateMaxTime)
	if err != nil {
		return false, nil
	}

	// Modify the metadata of the file to the the current time.
	if !checker.dry {
		if err := os.Chtimes(timestampFile, taskTime, taskTime); err != nil {
			return false, err
		}
	}

	return !shouldUpdate, nil
}

func (checker *TimestampChecker) Kind() string {
	return "timestamp"
}

// Value implements the Checker Interface
func (checker *TimestampChecker) Value(t *ast.Task) (any, error) {
	sources, err := Globs(t.Dir, t.Sources, t.ShouldUseGitignore())
	if err != nil {
		return time.Now(), err
	}

	sourcesMaxTime, err := getMaxTime(sources...)
	if err != nil {
		return time.Now(), err
	}

	if sourcesMaxTime.IsZero() {
		return time.Unix(0, 0), nil
	}

	return sourcesMaxTime, nil
}

func getMaxTime(files ...string) (time.Time, error) {
	var t time.Time
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			return time.Time{}, err
		}
		t = maxTime(t, info.ModTime())
	}
	return t, nil
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// If the modification time of any of the files is newer than the the given time, returns true.
// This function is lazy, as it stops when it finds a file newer than the given time.
func anyFileNewerThan(files []string, givenTime time.Time) (bool, error) {
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			return false, err
		}
		if info.ModTime().After(givenTime) {
			return true, nil
		}
	}
	return false, nil
}

// OnError invalidates the snapshot even if a failed command left fresh outputs.
func (checker *TimestampChecker) OnError(t *ast.Task) error {
	if !checker.dry && len(t.Sources) > 0 && hasOutputGlob(t) {
		return writeOutputList(outputListPath(checker.tempDir, t), "")
	}
	return nil
}

func (checker *TimestampChecker) timestampFilePath(t *ast.Task) string {
	return filepath.Join(checker.tempDir, "timestamp", normalizeFilename(t.Task))
}

func hasOutputGlob(t *ast.Task) bool {
	for _, g := range t.Generates {
		if !g.Negate && strings.ContainsAny(g.Glob, "*?[") {
			return true
		}
	}
	return false
}

// RecordOutputs saves the final matches separately so it never advances the timestamp.
func (f *Fingerprinter) RecordOutputs(t *ast.Task) error {
	if f.dry || len(t.Sources) == 0 || f.Kind(t) != "timestamp" || !hasOutputGlob(t) {
		return nil
	}
	files, err := Globs(t.Dir, t.Generates, t.ShouldUseGitignore())
	if err != nil {
		return err
	}
	// NUL cannot occur in a filename. A terminator distinguishes an empty
	// set of matches from the zero-byte marker left by a failed run.
	return writeOutputList(outputListPath(f.tempDir, t), strings.Join(files, "\x00")+"\x00")
}

func outputsPresent(path string, current []string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		// Existing builds without a snapshot still use the usual timestamp check.
		return os.IsNotExist(err)
	}
	if len(data) == 0 || data[len(data)-1] != 0 {
		return false
	}
	// Globs sorts the paths. Only missing matches matter, not new ones.
	for file := range strings.SplitSeq(string(data), "\x00") {
		if file != "" {
			if _, found := slices.BinarySearch(current, file); !found {
				return false
			}
		}
	}
	return true
}

func writeOutputList(path, data string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Concurrent runs must never see a partially written list.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".outputs-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func outputListPath(tempDir string, t *ast.Task) string {
	// The same task can run with different directories or templated patterns.
	h := xxh3.New()
	fmt.Fprintf(h, "%s\x00%s\x00%t", t.Task, t.Dir, t.ShouldUseGitignore())
	for _, g := range t.Generates {
		fmt.Fprintf(h, "\x00%t:%s", g.Negate, g.Glob)
	}
	return filepath.Join(tempDir, "outputs", fmt.Sprintf("%x", h.Sum64()))
}
