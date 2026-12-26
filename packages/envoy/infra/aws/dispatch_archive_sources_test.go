//go:build natslive

package aws_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const archiveScratch = "dispatch_archive_retired_scratch"

const archiveScratchCreation = "create table public." + archiveScratch + " (id integer primary key, value text not null); insert into public." + archiveScratch + " values (1, 'archived scratch row');"

const archiveScratchContraction = "drop table public." + archiveScratch

type archiveInputManifest struct {
	ComparisonBase struct {
		Revision string `json:"revision"`
		State    string `json:"state"`
	} `json:"comparison_base"`
	PreviousRelease struct {
		Revision string `json:"revision"`
	} `json:"previous_release"`
	Drivers map[string]string `json:"drivers"`
}

type archiveSource struct {
	role, revision, digest, driver string
}

func archiveRunfile(t *testing.T, name string) string {
	t.Helper()
	require.NotEmpty(t, name, "required archive input is not declared")
	if filepath.IsAbs(name) {
		return name
	}
	root := os.Getenv("TEST_SRCDIR")
	require.NotEmpty(t, root, "archive reconstruction requires declared Bazel runfiles")
	if strings.HasPrefix(name, "../") {
		return filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(name, "../")))
	}
	if strings.HasPrefix(name, os.Getenv("TEST_WORKSPACE")+"/") {
		return filepath.Join(root, filepath.FromSlash(name))
	}
	return filepath.Join(root, os.Getenv("TEST_WORKSPACE"), filepath.FromSlash(name))
}

func archiveRead(t *testing.T, filename string) []byte {
	t.Helper()
	data, err := os.ReadFile(filename)
	require.NoError(t, err)
	return data
}

func archiveDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func archiveRevisionInputs(t *testing.T) []archiveSource {
	t.Helper()
	manifestPath := archiveRunfile(t, os.Getenv("DISPATCH_ARCHIVE_INPUTS"))
	var manifest archiveInputManifest
	require.NoError(t, json.Unmarshal(archiveRead(t, manifestPath), &manifest))
	require.Regexp(t, `^[0-9a-f]{40}$`, manifest.PreviousRelease.Revision)
	state := strings.TrimSpace(string(archiveRead(t, archiveRunfile(t, manifest.ComparisonBase.State))))
	require.Equal(t, "base", state, "actual comparison-base source is required; none/unset is not a successful reconstruction proof")
	baseRevision := strings.TrimSpace(string(archiveRead(t, archiveRunfile(t, manifest.ComparisonBase.Revision))))
	require.Regexp(t, `^([0-9a-f]{40}|[0-9a-f]{64})$`, baseRevision)
	sources := []archiveSource{
		{role: "previous_release", revision: manifest.PreviousRelease.Revision},
		{role: "comparison_base", revision: baseRevision},
		{role: "candidate", revision: "candidate"},
	}
	for i := range sources {
		source := &sources[i]
		source.driver = archiveRunfile(t, manifest.Drivers[source.role])
		read := func(name string) string {
			return strings.TrimSpace(string(archiveRead(t, filepath.Join(source.driver, name))))
		}
		require.Equal(t, source.revision, read("revision"), "lifecycle executable revision must match its declared source role")
		wantRole := map[string]string{"previous_release": "release", "comparison_base": "base", "candidate": "candidate"}[source.role]
		require.Equal(t, wantRole, read("role"), "lifecycle executable must match its declared comparison role")
		source.digest = read("source.sha256")
		require.Regexp(t, `^[0-9a-f]{64}$`, source.digest)
		if source.role == "candidate" {
			source.revision = "declared-source-sha256:" + source.digest
		}
		t.Logf("source role=%s revision=%s source_sha256=%s lifecycle_executable_sha256=%s source_receipt_sha256=%s build_inputs_sha256=%s migration_runner=revision_native_Store.Migrate all_deferred=true migration_bytes=unchanged", source.role, source.revision, source.digest,
			archiveDigest(archiveRead(t, filepath.Join(source.driver, "driver"))),
			archiveDigest(archiveRead(t, filepath.Join(source.driver, "source-files.sha256"))),
			archiveDigest(archiveRead(t, filepath.Join(source.driver, "build-inputs.sha256"))))
	}
	return sources
}
