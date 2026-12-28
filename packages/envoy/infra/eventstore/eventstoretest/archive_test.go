package eventstoretest_test

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/eventstore/eventstoretest"
)

func TestExtractWritesBackWhatArchiveWrote(t *testing.T) {
	t.Parallel()
	built := t.TempDir()
	for _, dir := range eventstoretest.StoreDirs() {
		data := filepath.Join(built, dir, "data")
		require.NoError(t, os.MkdirAll(filepath.Join(data, "store", "abc"), 0o750))
		require.NoError(t, os.MkdirAll(filepath.Join(data, "preprocessed_configs"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(data, "preprocessed_configs", "config.xml"), []byte("written at each start"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(data, "store", "abc", "part"), []byte(dir), 0o640))
		require.NoError(t, os.MkdirAll(filepath.Join(data, "metadata"), 0o755))
		require.NoError(t, os.Symlink("../store/abc", filepath.Join(data, "metadata", "events")))
	}
	require.NoError(t, os.WriteFile(filepath.Join(built, eventstoretest.AppliedFile), []byte(`{"Source":[1],"Destination":[1]}`), 0o644))
	var archive bytes.Buffer
	require.NoError(t, eventstoretest.Archive(built, &archive))

	taken := t.TempDir()
	require.NoError(t, eventstoretest.Extract(bytes.NewReader(archive.Bytes()), taken))
	for _, dir := range eventstoretest.StoreDirs() {
		data := filepath.Join(taken, dir, "data")
		part, err := os.ReadFile(filepath.Join(data, "metadata", "events", "part"))
		require.NoError(t, err, "the link metadata/events leads to the part it led to")
		require.Equal(t, dir, string(part))
		info, err := os.Stat(filepath.Join(data, "store", "abc", "part"))
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o640), info.Mode().Perm(), "the part keeps its mode")
		require.NoDirExists(t, filepath.Join(data, "preprocessed_configs"), "a server writes its configuration again at each start")
	}
	applied, err := eventstoretest.ReadApplied(taken)
	require.NoError(t, err)
	require.Equal(t, eventstoretest.Applied{Source: []int{1}, Destination: []int{1}}, applied)
}

func TestExtractWritesNothingOutsideItsRoot(t *testing.T) {
	t.Parallel()
	for name, entries := range map[string][]tar.Header{
		"a name out of the root": {{Name: "../outside", Typeflag: tar.TypeReg, Mode: 0o644}},
		"a link out of the root": {{Name: "source/data/out", Typeflag: tar.TypeSymlink, Linkname: "../../../outside"}},
		"an absolute link":       {{Name: "source/data/out", Typeflag: tar.TypeSymlink, Linkname: "/tmp"}},
	} {
		t.Run(name, func(t *testing.T) {
			var archive bytes.Buffer
			writer := tar.NewWriter(&archive)
			for _, header := range entries {
				require.NoError(t, writer.WriteHeader(&header))
			}
			require.NoError(t, writer.Close())
			parent := t.TempDir()
			root := filepath.Join(parent, "root")
			require.NoError(t, os.Mkdir(root, 0o755))
			require.ErrorContains(t, eventstoretest.Extract(&archive, root), "not under its root")
			_, err := os.Lstat(filepath.Join(parent, "outside"))
			require.ErrorIs(t, err, os.ErrNotExist)
		})
	}
}
