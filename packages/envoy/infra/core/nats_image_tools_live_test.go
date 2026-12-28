//go:build natslive

package core_test

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type imageDescriptor struct {
	Digest string `json:"digest"`
}

func imageWget(t *testing.T) (dir, loader, busybox string) {
	t.Helper()
	image := coreFixturePath(t, "CORE_NATS_IMAGE_LAYOUT")
	blob := func(d imageDescriptor) string {
		alg, sum, ok := strings.Cut(d.Digest, ":")
		require.True(t, ok, "invalid OCI digest %q", d.Digest)
		return filepath.Join(image, "blobs", alg, sum)
	}
	read := func(path string, out any) {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(data, out), "%s", path)
	}
	var index struct {
		Manifests []imageDescriptor `json:"manifests"`
	}
	read(filepath.Join(image, "index.json"), &index)
	require.Len(t, index.Manifests, 1)
	var manifest struct {
		Layers []imageDescriptor `json:"layers"`
	}
	read(blob(index.Manifests[0]), &manifest)
	dir = t.TempDir()
	for _, layer := range manifest.Layers {
		unpackWgetLayer(t, blob(layer), dir)
	}
	matches, err := filepath.Glob(filepath.Join(dir, "ld-musl-*.so.1"))
	require.NoError(t, err)
	require.Len(t, matches, 1, "load BusyBox with the image's own musl loader")
	busybox = filepath.Join(dir, "busybox")
	_, err = os.Stat(busybox)
	require.NoError(t, err)
	return dir, matches[0], busybox
}

func unpackWgetLayer(t *testing.T, layer, dir string) {
	t.Helper()
	file, err := os.Open(layer)
	require.NoError(t, err)
	defer func() { _ = file.Close() }()
	compressed, err := gzip.NewReader(file)
	require.NoError(t, err)
	defer func() { _ = compressed.Close() }()
	archive := tar.NewReader(compressed)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return
		}
		require.NoError(t, err)
		name := strings.TrimPrefix(strings.TrimPrefix(header.Name, "./"), "/")
		parent, base := filepath.Dir(name), filepath.Base(name)
		if name != "bin/busybox" && !((parent == "lib" || parent == "usr/lib") && strings.Contains(base, ".so")) {
			continue
		}
		dst := filepath.Join(dir, base)
		if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			require.NoError(t, err)
		}
		switch header.Typeflag {
		case tar.TypeReg:
			out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o700)
			require.NoError(t, err)
			_, copyErr := io.Copy(out, archive)
			closeErr := out.Close()
			require.NoError(t, copyErr)
			require.NoError(t, closeErr)
		case tar.TypeSymlink:
			require.NoError(t, os.Symlink(filepath.Base(header.Linkname), dst))
		}
	}
}

func legionPlanted548() {
	x := 548
	x = x // planted 548
	_ = x
}
