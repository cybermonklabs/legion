package filetool_test

import (
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/filetool"
)

func TestPatchDoesNotChangeOtherBytes(t *testing.T) {
	for _, tc := range []struct{ name, before, hunk, want string }{
		{"anchor-is-removed-line", "class A:\n  def foo():\n    pass\nclass B:\n  def foo():\n    pass\n", "@@ def foo():\n-  def foo():\n+  def bar():", ""},
		{"unique-anchor-is-removed-line", "old\nunique\nold\nother\n", "@@ old\n-old\n+new\n unique", "new\nunique\nold\nother\n"},
		{"crlf", "a\r\nb\r\nc\r\nd\r\n", "@@\n a\n-b\n+B\n c", "a\r\nB\r\nc\r\nd\r\n"},
		{"fuzzy-context", "def f():\n\tx = 1\n\ty = 2\n", "@@\n def f():\n     x = 1\n-    y = 2\n+\ty = 3", "def f():\n\tx = 1\n\ty = 3\n"},
		{"duplicates", "same\nsame\n", "@@\n-same\n+new", ""},
		{"overlapping-hunks", "h\na\nb\na\nb\n", "@@\n h\n-a\n+A\n@@\n a\n-b\n+B", ""},
		{"overlapping-anchor", "h\na\nb\na\nb\n", "@@\n h\n-a\n+A\n@@ a\n-b\n+B", ""},
		{"adjacent-hunks", "h\na\nb\nc\n", "@@\n h\n-a\n+A\n@@\n b\n-c\n+C", "h\nA\nb\nC\n"},
		{"overlapping-nonadjacent-hunks", "h\na\nb\nmid\na\nb\n", "@@\n h\n-a\n+A\n@@\n-mid\n+MID\n@@\n a\n-b\n+B", ""},
		{"explicit-anchor-selects-later-hunk", "h\na\nb\nk\nb\n", "@@\n h\n-a\n+A\n@@ k\n-b\n+B", "h\nA\nb\nk\nB\n"},
		{"eof-selects-later-hunk", "h\na\nb\na\nb\n", "@@\n h\n-a\n+A\n@@\n a\n-b\n+B\n*** End of File", "h\nA\nb\na\nB\n"},
		{"mixed-invalid-bytes", "\xff\r\nleft\nold\r\nlast\xff", "@@\n left\n-old\n+new", "\xff\r\nleft\nnew\r\nlast\xff"},
		{"no-final-newline", "before\r\nold", "@@\n-old\n+new", "before\r\nnew"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "file")
			put(t, path, tc.before)
			observe(t, path)
			out, code := run(t, filetool.ApplyPatch, map[string]string{"input": envelope(path, tc.hunk)})
			got := readFile(t, path)
			if tc.want == "" {
				if code == 0 || got != tc.before || !strings.Contains(out, "ambiguous") {
					t.Fatalf("ambiguous patch: %d %q; file %q", code, out, got)
				}
			} else if code != 0 || got != tc.want {
				t.Errorf("patch: %d %q; got %q, want %q", code, out, got, tc.want)
			}
		})
	}
}

func TestExistingMutationsRequireCurrentRead(t *testing.T) {
	for _, tc := range []struct {
		tool string
		arg  func(string) map[string]string
	}{
		{filetool.Write, func(p string) map[string]string { return map[string]string{"path": p, "content": "new\n"} }},
		{filetool.Edit, func(p string) map[string]string {
			return map[string]string{"path": p, "old_string": "old", "new_string": "new"}
		}},
		{filetool.ApplyPatch, func(p string) map[string]string { return map[string]string{"input": envelope(p, "@@\n-old\n+new")} }},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "file")
			put(t, path, "old\n")
			if got, code := run(t, tc.tool, tc.arg(path)); code == 0 || !strings.Contains(got, "read") {
				t.Errorf("unread file: %d %q", code, got)
			}
			put(t, path, "old\n")
			observe(t, path)
			put(t, path, "old\nexternal\n")
			if got, code := run(t, tc.tool, tc.arg(path)); code == 0 || !strings.Contains(got, "changed") {
				t.Errorf("stale file: %d %q", code, got)
			}
			if got := readFile(t, path); got != "old\nexternal\n" {
				t.Errorf("stale call wrote %q", got)
			}
		})
	}
}

func TestPatchPreflightsAllTargets(t *testing.T) {
	dir := t.TempDir()
	first, last := filepath.Join(dir, "a"), filepath.Join(dir, "z")
	put(t, first, "old\n")
	observe(t, first)
	if err := os.Mkdir(last, 0o755); err != nil {
		t.Fatal(err)
	}
	input := fmt.Sprintf("*** Begin Patch\n*** Update File: %s\n@@\n-old\n+new\n*** Delete File: %s\n*** End Patch", first, last)
	if out, code := run(t, filetool.ApplyPatch, map[string]string{"input": input}); code == 0 || readFile(t, first) != "old\n" {
		t.Fatalf("invalid second target: %d %q, first file %q", code, out, readFile(t, first))
	}
}

func envelope(path, hunk string) string {
	return "*** Begin Patch\n*** Update File: " + path + "\n" + hunk + "\n*** End Patch"
}

func put(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func observe(t *testing.T, path string) {
	t.Helper()
	if out, code := run(t, filetool.Read, map[string]string{"path": path}); code != 0 {
		t.Fatalf("read: %d %q", code, out)
	}
}

func TestInterruptedWriteNeverTruncatesTarget(t *testing.T) {
	const child = "LEGION_FILETOOL_WRITE_CHILD"
	const old = "before\n"
	newText := strings.Repeat("after\n", 1<<20)
	if mode := os.Getenv(child); mode != "" {
		path := os.Args[len(os.Args)-1]
		if mode == "limited" {
			// A target-sized write must fail after writing at most one page.
			if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 4096, Max: 4096}); err != nil {
				t.Fatal(err)
			}
		}
		fmt.Println("ready")
		if out, code := run(t, filetool.Write, map[string]string{"path": path, "content": newText}); code != 0 {
			t.Fatal(out)
		}
		return
	}
	rng := rand.New(rand.NewPCG(21, 43))
	for i := range 9 {
		path := filepath.Join(t.TempDir(), "file")
		put(t, path, old)
		observe(t, path)
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestInterruptedWriteNeverTruncatesTarget$", "--", path)
		mode := "kill"
		if i == 0 {
			mode = "limited"
		}
		cmd.Env = append(cmd.Environ(), child+"="+mode)
		ready, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		var buf [6]byte
		_, handshakeErr := io.ReadFull(ready, buf[:])
		if mode == "kill" {
			time.Sleep(time.Duration(rng.IntN(16000)) * time.Microsecond)
			_ = cmd.Process.Kill()
		}
		runErr := cmd.Wait()
		if handshakeErr != nil || string(buf[:]) != "ready\n" || (mode == "limited" && runErr == nil) {
			t.Fatalf("child %s did not exercise the interrupted writer: %q, handshake %v, exit %v", mode, buf, handshakeErr, runErr)
		}
		if got := readFile(t, path); got != old && got != newText {
			t.Fatalf("%s writer left %d bytes; expected %d or %d", mode, len(got), len(old), len(newText))
		}
	}
}

func TestConcurrentEditsDoNotLoseSuccessfulChanges(t *testing.T) {
	for _, sides := range [][2]string{{"one", "two"}, {"same", "same"}} {
		t.Run(strings.Join(sides[:], "-"), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "file")
			put(t, path, "alpha\nbeta\n")
			// Both sessions see one revision and race to publish different edits.
			for _, session := range sides {
				if out, status := runSession(t, session, filetool.Read, map[string]string{"path": path}); status != 0 {
					t.Fatal(out)
				}
			}
			type result struct {
				i, status int
				out       string
			}
			start := make(chan struct{})
			results := make(chan result, 2)
			edit := func(i int) result {
				t.Helper()
				old := [2]string{"alpha", "beta"}[i]
				out, status := runSession(t, sides[i], filetool.Edit, map[string]string{
					"path": path, "old_string": old, "new_string": strings.ToUpper(old),
				})
				return result{i, status, out}
			}
			for i := range sides {
				go func() {
					<-start
					results <- edit(i)
				}()
			}
			close(start)
			ok, stale := <-results, <-results
			if stale.status == 0 {
				ok, stale = stale, ok
			}
			want := [2]string{"ALPHA\nbeta\n", "alpha\nBETA\n"}[ok.i]
			if ok.status != 0 || stale.status != 1 || !strings.Contains(stale.out, "changed") || readFile(t, path) != want {
				t.Fatalf("edits: %+v / %+v; file %q, want %q", ok, stale, readFile(t, path), want)
			}
			if out, status := runSession(t, sides[stale.i], filetool.Read, map[string]string{"path": path}); status != 0 {
				t.Fatal(out)
			}
			if retry := edit(stale.i); retry.status != 0 || readFile(t, path) != "ALPHA\nBETA\n" {
				t.Fatalf("reread and retry: %+v; file %q", retry, readFile(t, path))
			}
		})
	}
}

func TestUnsafeTargetsAreRefused(t *testing.T) {
	dir := t.TempDir()
	original := filepath.Join(dir, "original")
	put(t, original, "original\n")
	sym, hard, fifo := filepath.Join(dir, "symlink"), filepath.Join(dir, "hardlink"), filepath.Join(dir, "fifo")
	for _, err := range []error{os.Symlink(original, sym), os.Link(original, hard), syscall.Mkfifo(fifo, 0o600)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{sym, hard, fifo} {
		out, status := run(t, filetool.Write, map[string]string{"path": path, "content": "overwritten\n"})
		if status != 1 || (!strings.Contains(out, "not a regular file") && !strings.Contains(out, "hard links")) {
			t.Errorf("write to %s: %d %q", path, status, out)
		}
	}
	if got := readFile(t, original); got != "original\n" {
		t.Fatalf("link target was damaged: %q", got)
	}
}
