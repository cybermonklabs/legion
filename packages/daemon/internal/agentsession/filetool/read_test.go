package filetool_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/filetool"
)

func TestReadBoundsMemoryForHugeLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	const size = 16 << 20
	prefix := strings.Repeat("x", 1999) + "\xff"
	put(t, path, "skip\n"+prefix+strings.Repeat("x", size-len(prefix))+"\r\nlast")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	out, code := run(t, filetool.Read, map[string]any{"path": path, "offset": 2})
	runtime.ReadMemStats(&after)
	want := "     2\t" + prefix + " [line cut at 2000 of 16777217 bytes]\n     3\tlast\n"
	if code != 0 || out != want {
		t.Fatalf("read exit %d, output %q; want %q", code, out, want)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("read allocated %d bytes for a %d-byte line", allocated, size)
	if allocated > 4<<20 {
		t.Fatalf("read allocated %d bytes; want less than 4 MiB", allocated)
	}
}

func TestReadFragmentsPreserveExactOutput(t *testing.T) {
	for _, tc := range []struct {
		name, text, want string
		offset, limit    int
	}{
		{"empty", "", "", 1, 1},
		{"crlf-and-empty", "one\r\n\n", "     1\tone\r\n     2\t\n", 1, 2},
		{"fragment-boundary", strings.Repeat("x", 4096) + "\n", "     1\t" + strings.Repeat("x", 2000) + " [line cut at 2000 of 4096 bytes]\n", 1, 1},
		{"unterminated-fragment", strings.Repeat("x", 4096), "     1\t" + strings.Repeat("x", 2000) + " [line cut at 2000 of 4096 bytes]\n", 1, 1},
		{"empty-next-line", "first\n\n", "     1\tfirst\n[more lines follow line 1; read on with offset 2]\n", 1, 1},
		{"skip-oversized", strings.Repeat("x", 8192) + "\nlast", "     2\tlast\n", 2, 1},
		{"offset-past-end", "first\nlast", "", 3, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "file")
			put(t, path, tc.text)
			if out, code := run(t, filetool.Read, map[string]any{"path": path, "offset": tc.offset, "limit": tc.limit}); code != 0 || out != tc.want {
				t.Fatalf("read exit %d, output %q; want %q", code, out, tc.want)
			}
		})
	}
}

func TestLimitedReadDetectsChangesBeyondVisibleBytes(t *testing.T) {
	for _, pos := range []int64{5000, 40000} {
		path := filepath.Join(t.TempDir(), "file")
		original := strings.Repeat("x", 8192) + "\n" + strings.Repeat("tail\n", 10000)
		put(t, path, original)
		read := func() {
			t.Helper()
			out, code := run(t, filetool.Read, map[string]any{"path": path, "limit": 1})
			want := "     1\t" + strings.Repeat("x", 2000) + " [line cut at 2000 of 8192 bytes]\n[more lines follow line 1; read on with offset 2]\n"
			if code != 0 || out != want {
				t.Fatalf("limited read exit %d, output %q; want %q", code, out, want)
			}
		}
		read()
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteAt([]byte("Z"), pos)
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("outside write: %v; close: %v", err, closeErr)
		}
		write := map[string]string{"path": path, "content": "replacement\n"}
		if out, code := run(t, filetool.Write, write); code != 1 || !strings.Contains(out, "changed since") {
			t.Fatalf("change at byte %d: write exit %d, output %q", pos, code, out)
		}
		if got := readFile(t, path); got != original[:pos]+"Z"+original[pos+1:] {
			t.Fatalf("stale write modified the file after outside edit at byte %d", pos)
		}
		read()
		if out, code := run(t, filetool.Write, write); code != 0 || readFile(t, path) != "replacement\n" {
			t.Fatalf("write after reread exit %d, output %q", code, out)
		}
	}
}
