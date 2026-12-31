package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLeanReadCorruptBlobIsUnreadable(t *testing.T) {
	h := task3History(t, nil)
	sha := h.remote.commitOn(h.base, factsAt(1), "Add a proof", map[string]string{task3Witness: task3Clean})
	pair := task3Pair{h.base, sha}
	row := task3ReadRows(t, h, task3CLIConfig{}, pair)[0]
	task3RequireAddedDecl(t, row, task3Witness, "theorem", "witness", 0)

	git := func(args ...string) string {
		return h.remote.git(h.remote.work, gitTestEnvironment(t), args...)
	}
	id := strings.TrimSpace(git("rev-parse", sha+":"+task3Witness))
	objects := strings.TrimSpace(git("rev-parse", "--path-format=absolute", "--git-path", "objects"))
	file := filepath.Join(objects, id[:2], id[2:])
	altered := strings.Replace(task3Clean, "witness", "damaged", 1)
	var compressed bytes.Buffer
	writer := zlib.NewWriter(&compressed)
	if _, err := fmt.Fprintf(writer, "blob %d\x00%s", len(altered), altered); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, compressed.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(git("cat-file", "-t", id)); got != "blob" {
		t.Fatalf("metadata control: got %q, want blob", got)
	}
	row = task3ReadRows(t, h, task3CLIConfig{}, pair)[0]
	task3RequireUncertain(t, row, task3Added(t, row, task3Witness), "after", "lean_blob_unreadable")
}

func TestLeanCheckoutPreservesPinnedPackage(t *testing.T) {
	dep, first, _ := task3Dependency(t)
	h := task3PackageHistory(t, first)
	entry := task3EnvironmentAt(h, h.base)
	entry.PackageSources.Packages = []task3Package{task3PackagePin(dep, first)}
	config := task3CLIConfig{registry: task3Registry(t, entry)}
	good := h.remote.commitOn(h.base, factsAt(1), "Use the pinned package", map[string]string{
		task3Witness: "import Dep\ntheorem witness : True := available\n",
	})
	bad := h.remote.commitOn(good, factsAt(2), "Track a file in the pinned package", map[string]string{
		task3PackageDir + "/Dep.lean": "theorem available : True := True.intro\n",
		task3Witness:                  "import Dep\ntheorem replacement : True := available\n",
	})
	rows := task3ReadRows(t, h, config, task3Pair{h.base, good}, task3Pair{good, bad})
	task3RequireAddedDecl(t, rows[0], task3Witness, "theorem", "witness", 0)
	got := task3FindFile(t, rows[1], task3Witness)
	if got.Before == nil || *got.Before != 0 {
		t.Fatalf("pinned before side = %s", rows[1].Files)
	}
	task3RequireUncertain(t, rows[1], got, "after", "lean_environment_unavailable")

	ancestor := h.remote.commitOn(good, factsAt(3), "Track a symlink above the pinned package", map[string]string{
		"vendor/packages": linkTo + "../Quartz",
		task3Witness:      "theorem fresh : True := True.intro\n",
	})
	gotRow := task3ReadRows(t, h, config, task3Pair{good, ancestor})[0]
	task3RequireUncertain(t, gotRow, task3FindFile(t, gotRow, task3Witness), "after", "lean_environment_unavailable")
}

func TestLayerRestorePackageSymlinks(t *testing.T) {
	for _, tc := range []struct {
		name, target string
	}{
		{"within package", "../README.md"},
		{"across package boundary", "../../other/README.md"},
		{"through another link", "../docs/alias/../other/README.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var data bytes.Buffer
			compressed := gzip.NewWriter(&data)
			layer := tar.NewWriter(compressed)
			const source = "workdir/source/" + task3PackageDir
			const other = "vendor/packages/other"
			const readme = "package source\n"
			const alias = "docs/README.md"
			for _, header := range []tar.Header{
				{Name: source + "/docs/alias", Linkname: "..", Typeflag: tar.TypeSymlink, Mode: 0o777},
				{Name: source + "/" + alias, Linkname: tc.target, Typeflag: tar.TypeSymlink, Mode: 0o777},
				{Name: source + "/README.md", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(readme))},
				{Name: "workdir/source/" + other + "/README.md", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(readme))},
			} {
				if err := layer.WriteHeader(&header); err != nil {
					t.Fatal(err)
				}
				if header.Typeflag == tar.TypeReg {
					if _, err := io.WriteString(layer, readme); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := layer.Close(); err != nil {
				t.Fatal(err)
			}
			if err := compressed.Close(); err != nil {
				t.Fatal(err)
			}
			work := t.TempDir()
			checkout := filepath.Join(work, "checkout")
			if err := os.Mkdir(checkout, 0o755); err != nil {
				t.Fatal(err)
			}
			env := &leanEnv{work: work}
			env.openLayer = func(context.Context, string, string) (io.ReadCloser, string, error) {
				return io.NopCloser(bytes.NewReader(data.Bytes())), "application/vnd.oci.image.layer.v1.tar+gzip", nil
			}
			err := env.restoreLeanLayer(t.Context(), checkout, "registry.example/fixture/image@"+task3Digest([]byte("fixture manifest")), task3Digest(data.Bytes()), []string{task3PackageDir, other})
			if tc.name != "within package" {
				if err == nil {
					t.Fatal("restored a symlink escaping the package")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(checkout, task3PackageDir, alias)
			if got, err := os.Readlink(link); got != tc.target || err != nil {
				t.Fatalf("restored symlink = %q, %v", got, err)
			}
			if got, err := os.ReadFile(link); string(got) != readme || err != nil {
				t.Fatalf("restored linked contents = %q, %v", got, err)
			}
			if got, err := os.ReadFile(filepath.Join(checkout, other, "README.md")); string(got) != readme || err != nil {
				t.Fatalf("other package did not contain the outside target: %q, %v", got, err)
			}
		})
	}
}

func TestLeanReadMatchesRegistryByGitHubOrigin(t *testing.T) {
	h := task3History(t, nil)
	entry := task3EnvironmentAt(h, h.base)
	entry.Repository = "example/quartz"
	config := task3CLIConfig{registry: task3Registry(t, entry)}
	r := h.remote
	r.git(r.work, nil, "remote", "add", "origin", "https://github.com/example/quartz.git")
	sha := r.commitOn(h.base, factsAt(1), "Add a proof", map[string]string{task3Witness: task3Clean})
	pair := task3Pair{h.base, sha}
	row := task3ReadRows(t, h, config, pair)[0]
	task3RequireAddedDecl(t, row, task3Witness, "theorem", "witness", 0)

	r.git(r.work, nil, "remote", "set-url", "origin", "https://github.com/example/other.git")
	row = task3ReadRows(t, h, config, pair)[0]
	task3RequireUncertain(t, row, task3Added(t, row, task3Witness), "after", "lean_environment_unavailable")
}
