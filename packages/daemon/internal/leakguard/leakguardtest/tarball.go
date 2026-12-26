package leakguardtest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"maps"
	"slices"
	"testing"
)

const TarballPrefix = "example-org-deployment-84d835ba5d00f97212253ffa221898f1f234a772/"

const checkDirectory = "leak-check"

type Member struct {
	Body string
	Mode int64
	Link string
}

const InventoryPath = "shared/leakcheck/install-files.txt"

const Inventory = `home public-leak-check.sh
home public_leak_check.py
shared leak-check-tests.py
home README.md
home must-pass-lines.txt
shared revert-gate/run.py
home gitleaks.toml 69
shared gh-value-options.json 69
`

func GitHubTarball(t testing.TB, check map[string]Member) []byte {
	t.Helper()
	return gitHubTarball(t, check, nil)
}

func TaggedTarball(t testing.TB, check map[string]Member, inventory string) []byte {
	t.Helper()
	return gitHubTarball(t, check, &Member{Body: inventory, Mode: 0o644})
}

func gitHubTarball(t testing.TB, check map[string]Member, inventory *Member) []byte {
	t.Helper()
	return gzipTar(t, func(archive *tar.Writer) {
		if err := archive.WriteHeader(&tar.Header{Name: TarballPrefix + checkDirectory + "/", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
		writeMember(t, archive, TarballPrefix+"CONTRIBUTING.md", Member{Body: "the rest of the repository\n", Mode: 0o644})
		for _, name := range slices.Sorted(maps.Keys(check)) {
			writeMember(t, archive, TarballPrefix+checkDirectory+"/"+name, check[name])
		}
		if inventory != nil {
			writeMember(t, archive, TarballPrefix+InventoryPath, *inventory)
		}
	})
}

func Tarball(t testing.TB, members map[string]Member) []byte {
	t.Helper()
	return gzipTar(t, func(archive *tar.Writer) {
		for _, name := range slices.Sorted(maps.Keys(members)) {
			writeMember(t, archive, name, members[name])
		}
	})
}

func gzipTar(t testing.TB, write func(*tar.Writer)) []byte {
	t.Helper()
	var raw bytes.Buffer
	zipped := gzip.NewWriter(&raw)
	archive := tar.NewWriter(zipped)
	write(archive)
	for _, closer := range []interface{ Close() error }{archive, zipped} {
		if err := closer.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return raw.Bytes()
}

func writeMember(t testing.TB, archive *tar.Writer, name string, m Member) {
	t.Helper()
	header := &tar.Header{Name: name, Mode: m.Mode, Size: int64(len(m.Body))}
	if m.Link != "" {
		header = &tar.Header{Name: name, Mode: m.Mode, Typeflag: tar.TypeSymlink, Linkname: m.Link}
	}
	if err := archive.WriteHeader(header); err != nil {
		t.Fatal(err)
	}
	if m.Link == "" {
		if _, err := archive.Write([]byte(m.Body)); err != nil {
			t.Fatal(err)
		}
	}
}
