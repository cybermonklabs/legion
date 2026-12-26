package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatchneeds"
)

func TestTheDocumentNamesTheCommitAndEachPrograms(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("0123456789", 4)
	path := filepath.Join(t.TempDir(), "dispatch-requirements.json")
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run([]string{commit, path}, &stdout, &stderr), stderr.String())
	require.Empty(t, stdout.String())
	written, err := os.ReadFile(path)
	require.NoError(t, err)

	decoder := json.NewDecoder(bytes.NewReader(written))
	decoder.DisallowUnknownFields()
	var document dispatchneeds.Document
	require.NoError(t, decoder.Decode(&document))
	require.Equal(t, commit, document.SourceCommit)
	require.Nil(t, document.Image, "only the release that publishes the image can name it")
	needs := map[string]int{}
	for _, program := range document.Programs {
		needs[program.Program] = len(program.Needs)
	}
	require.Len(t, needs, 2)
	require.NotZero(t, needs[dispatchneeds.Dispatch])
	require.NotZero(t, needs[dispatchneeds.Listener])

	require.Equal(t, 0, run([]string{commit}, &stdout, &stderr), stderr.String())
	require.Equal(t, string(written), stdout.String())
}

func TestADocumentThatNamesNoCommitIsNotWritten(t *testing.T) {
	t.Parallel()
	for _, commit := range []string{"", "main", strings.Repeat("a", 39), strings.Repeat("A", 40), strings.Repeat("0", 40)} {
		path := filepath.Join(t.TempDir(), "dispatch-requirements.json")
		var stdout, stderr bytes.Buffer
		require.Equal(t, 1, run([]string{commit, path}, &stdout, &stderr), "commit %q", commit)
		require.NotEmpty(t, stderr.String(), "commit %q", commit)
		require.NoFileExists(t, path, "commit %q", commit)
	}
}
