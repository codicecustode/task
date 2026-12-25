package fingerprint

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/go-task/task/v3/taskfile/ast"
)

func TestTimestampOutputIsolation(t *testing.T) {
	t.Parallel()

	cache := t.TempDir()
	dir := t.TempDir()
	task := &ast.Task{
		Task:      "build",
		Dir:       dir,
		Sources:   []*ast.Glob{{Glob: "source"}},
		Generates: []*ast.Glob{{Glob: "*.out"}},
	}
	for _, name := range []string{"source", "a.out", "b.out"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
	}
	f := NewFingerprinter("timestamp", cache, false, nil)
	checker := NewTimestampChecker(cache, true)
	check := func(want bool) {
		t.Helper()
		ok, err := checker.IsUpToDate(task)
		require.NoError(t, err)
		require.Equal(t, want, ok)
	}

	// Pre-existing outputs with no snapshot retain timestamp behavior.
	check(true)
	require.NoError(t, f.RecordOutputs(task))
	require.NoError(t, os.Remove(filepath.Join(dir, "a.out")))
	check(false)

	// Exclusions and other invocations must not overwrite the original list.
	task.Generates = append(task.Generates, &ast.Glob{Glob: "a.out", Negate: true})
	check(true)
	require.NoError(t, f.RecordOutputs(task))
	task.Generates = []*ast.Glob{{Glob: "b.*"}}
	check(true)
	require.NoError(t, f.RecordOutputs(task))
	task.Generates = []*ast.Glob{{Glob: "*.out"}}
	task.Dir = t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(task.Dir, "b.out"), nil, 0o600))
	check(true)
	require.NoError(t, f.RecordOutputs(task))
	task.Dir = dir
	check(false)
}

func TestConcurrentTimestampOutputWrites(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "build")
	var wg sync.WaitGroup
	for _, data := range []string{"a.out\x00", "b.out\x00c.out\x00"} {
		wg.Go(func() {
			for range 10 {
				assert.NoError(t, writeOutputList(path, data))
			}
		})
	}
	wg.Wait()
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, []string{"a.out\x00", "b.out\x00c.out\x00"}, string(got))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}
