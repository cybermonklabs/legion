package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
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

	// A reader in another repository decodes the names below, and no Go type of this module holds them for it.
	var whole map[string]any
	require.NoError(t, json.Unmarshal(written, &whole))
	require.ElementsMatch(t, []string{"schema", "source_commit", "programs"}, slices.Collect(maps.Keys(whole)))
	unset, need := map[string]int{}, map[string]any{}
	for _, one := range whole["programs"].([]any) {
		program := one.(map[string]any)
		require.ElementsMatch(t, []string{"program", "unset", "needs"}, slices.Collect(maps.Keys(program)))
		unset[program["program"].(string)] = len(program["unset"].([]any))
		for _, one := range program["needs"].([]any) {
			maps.Copy(need, one.(map[string]any))
		}
	}
	require.ElementsMatch(t, []string{"act", "subject", "queue", "sign_in"}, slices.Collect(maps.Keys(need)))
	require.Len(t, unset, 2)
	require.Contains(t, unset, "envoy-dispatch")
	require.NotZero(t, unset["envoy-listener"], "the listener's needs hold only while some settings are unset")

	require.Equal(t, 0, run([]string{commit}, &stdout, &stderr), stderr.String())
	require.Equal(t, string(written), stdout.String())
}

func TestADocumentThatNamesNoCommitIsNotWritten(t *testing.T) {
	t.Parallel()
	for _, commit := range []string{"main", strings.Repeat("0", 40)} {
		path := filepath.Join(t.TempDir(), "dispatch-requirements.json")
		var stdout, stderr bytes.Buffer
		require.Equal(t, 1, run([]string{commit, path}, &stdout, &stderr), "commit %q", commit)
		require.NotEmpty(t, stderr.String(), "commit %q", commit)
		require.NoFileExists(t, path, "commit %q", commit)
	}
}
