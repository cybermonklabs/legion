package volumetar

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type entry struct {
	header tar.Header
	body   string
}

func archive(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, e := range entries {
		h := e.header
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if e.body != "" {
			if _, err := w.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExtractWritesTheVolumeAndSummarizesTheStream(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2027, time.January, 2, 3, 0, 0, 0, time.UTC)
	data := archive(t,
		entry{header: tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: at.Add(-time.Hour)}},
		entry{header: tar.Header{Name: "./scratch/data/notes.md", Typeflag: tar.TypeReg, Mode: 0o640, ModTime: at}, body: "notes\n"},
		entry{header: tar.Header{Name: "./bin/run", Typeflag: tar.TypeReg, Mode: 0o755, ModTime: at.Add(-time.Minute)}, body: "#!/bin/sh\n"},
		entry{header: tar.Header{Name: "./link", Typeflag: tar.TypeSymlink, Linkname: "scratch/data/notes.md", ModTime: at}},
		entry{header: tar.Header{Name: "./hard", Typeflag: tar.TypeLink, Linkname: "./bin/run", ModTime: at}},
		entry{header: tar.Header{Name: "./dev/null", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3, ModTime: at}},
		entry{header: tar.Header{Name: "./fifo", Typeflag: tar.TypeFifo, ModTime: at.Add(time.Second)}},
	)
	summary, err := Extract(bytes.NewReader(data), dir)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if summary.SHA256 != hex.EncodeToString(sum[:]) || summary.Bytes != int64(len(data)) || summary.Files != 2 {
		t.Fatalf("summary %+v, want the stream's digest, %d bytes and 2 files", summary, len(data))
	}
	if !summary.Newest.Equal(at.Add(time.Second)) || summary.NewestPath != "fifo" {
		t.Fatalf("newest %s %s", summary.Newest, summary.NewestPath)
	}
	if strings.Join(summary.Skipped, ",") != "dev/null,fifo" {
		t.Fatalf("skipped %v", summary.Skipped)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "link")); string(got) != "notes\n" {
		t.Fatalf("the link reads %q", got)
	}
	info, err := os.Stat(filepath.Join(dir, "bin", "run"))
	if err != nil || info.Mode().Perm() != 0o755 || !info.ModTime().Equal(at.Add(-time.Minute)) {
		t.Fatalf("bin/run: %v %v", info, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "dev", "null")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a device was made: %v", err)
	}
}

func TestExtractRefusesAnEntryThatLeavesTheDirectory(t *testing.T) {
	outside := t.TempDir()
	cases := map[string][]entry{
		"absolute": {{header: tar.Header{Name: filepath.Join(outside, "x"), Typeflag: tar.TypeReg}, body: "x"}},
		"dotdot":   {{header: tar.Header{Name: "a/../../x", Typeflag: tar.TypeReg}, body: "x"}},
		"through a link": {
			{header: tar.Header{Name: "out", Typeflag: tar.TypeSymlink, Linkname: outside}},
			{header: tar.Header{Name: "out/x", Typeflag: tar.TypeReg}, body: "x"},
		},
		"hard link outside": {{header: tar.Header{Name: "h", Typeflag: tar.TypeLink, Linkname: "../etc/passwd"}}},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Extract(bytes.NewReader(archive(t, entries...)), t.TempDir()); err == nil {
				t.Fatal("the entry was taken")
			}
			if _, err := os.Lstat(filepath.Join(outside, "x")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("a file was written outside the directory: %v", err)
			}
		})
	}
}

func TestExtractReplacesAFileAndRefusesToReplaceADirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Extract(bytes.NewReader(archive(t, entry{header: tar.Header{Name: "token", Typeflag: tar.TypeReg}, body: "new"})), dir); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "token")); string(got) != "new" {
		t.Fatalf("token holds %q", got)
	}
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Extract(bytes.NewReader(archive(t, entry{header: tar.Header{Name: "d", Typeflag: tar.TypeReg}, body: "x"})), dir); err == nil {
		t.Fatal("a file replaced a directory")
	}
}
