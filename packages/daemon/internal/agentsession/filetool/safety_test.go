package filetool_test

import (
	"bytes"
	"errors"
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
		{"nested-anchors", "class A:\n  def f():\n    x = 1\nclass B:\n  def f():\n    x = 1\n", "@@ class B:\n@@ def f():\n-    x = 1\n+    x = 2", "class A:\n  def f():\n    x = 1\nclass B:\n  def f():\n    x = 2\n"},
		{"ordered-repeat", "x\na\nx\nb\n", "@@\n-a\n+A\n@@\n-x\n+X", "x\nA\nX\nb\n"},
		{"overlapping-nonadjacent-hunks", "h\na\nb\nmid\na\nb\n", "@@\n h\n-a\n+A\n@@\n-mid\n+MID\n@@\n a\n-b\n+B", ""},
		{"explicit-anchor-selects-later-hunk", "h\na\nb\nk\nb\n", "@@\n h\n-a\n+A\n@@ k\n-b\n+B", "h\nA\nb\nk\nB\n"},
		{"anchor-places-body-that-repeats-an-earlier-hunk", "h\nb\nk\nb\n", "@@\n h\n-b\n+B\n@@ k\n-b\n+X", "h\nB\nk\nX\n"},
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
		if out, code := runInReply(t, t.Name(), 1<<60, filetool.Write, map[string]string{"path": path, "content": newText}); code != 0 {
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
			reply := 2 * nextReply.Add(1)
			edit := func(i int) result {
				t.Helper()
				old := [2]string{"alpha", "beta"}[i]
				out, status := runInReply(t, sides[i], reply, filetool.Edit, map[string]string{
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
			if sides[0] == sides[1] {
				if ok.status != 0 || stale.status != 0 || readFile(t, path) != "ALPHA\nBETA\n" {
					t.Fatalf("same-reply deltas: %+v / %+v; file %q", ok, stale, readFile(t, path))
				}
				return
			}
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
			reply = 2 * nextReply.Add(1)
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
	hard, fifo := filepath.Join(dir, "hardlink"), filepath.Join(dir, "fifo")
	for _, err := range []error{os.Link(original, hard), syscall.Mkfifo(fifo, 0o600)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{hard, fifo} {
		out, status := run(t, filetool.Write, map[string]string{"path": path, "content": "overwritten\n"})
		if status != 1 || (!strings.Contains(out, "not a regular file") && !strings.Contains(out, "hard links")) {
			t.Errorf("write to %s: %d %q", path, status, out)
		}
	}
	if got := readFile(t, original); got != "original\n" {
		t.Fatalf("link target was damaged: %q", got)
	}
}

func TestRevisionVisibilityAcrossReplies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	write := func(content string) map[string]string { return map[string]string{"path": path, "content": content} }
	read := map[string]string{"path": path}
	edit := map[string]string{"path": path, "old_string": "first", "new_string": "edited"}
	call := func(reply int64, tool string, args map[string]string, want string) {
		t.Helper()
		out, code := runInReply(t, t.Name(), reply, tool, args)
		if (want == "" && code != 0) || (want != "" && (code == 0 || !strings.Contains(out, want))) {
			t.Fatalf("reply %d, %s: %d %q, want error %q", reply, tool, code, out, want)
		}
	}
	call(2, filetool.Write, write("first\n"), "")
	call(2, filetool.Write, write("lost\n"), "in this reply")
	call(2, filetool.Edit, edit, "in this reply")
	call(4, filetool.Edit, edit, "")
	call(4, filetool.Write, write("lost\n"), "in this reply")
	call(6, filetool.Write, write("second\n"), "")
	call(8, filetool.Write, write("third\n"), "") // No reread after a successful whole write.
	put(t, path, "external\n")
	call(10, filetool.Read, read, "")
	call(10, filetool.Write, write("stale\n"), "in this reply")
	call(12, filetool.Write, write("seen\n"), "")
	del := map[string]string{"input": "*** Begin Patch\n*** Delete File: " + path + "\n*** End Patch"}
	call(14, filetool.ApplyPatch, del, "")
	call(14, filetool.Write, write("lost\n"), "in this reply")
	call(16, filetool.Write, write("recreated\n"), "")
	if got := readFile(t, path); got != "recreated\n" {
		t.Errorf("final file is %q", got)
	}
}

func TestUncommittedFileResultDoesNotAuthorizeOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	write := func(content string) map[string]string { return map[string]string{"path": path, "content": content} }
	if out, status := runJSON(t, t.Name(), 2, filetool.Write, bytes.NewReader(args(t, write("first\n"))), false); status != 0 {
		t.Fatal(out)
	}
	if out, status := runInReply(t, t.Name(), 4, filetool.Write, write("second\n")); status == 0 || !strings.Contains(out, "did not report success") {
		t.Fatalf("uncommitted mutation authorized an overwrite: %d %q", status, out)
	}
	if got := readFile(t, path); got != "first\n" {
		t.Errorf("uncommitted write was overwritten: %q", got)
	}
}

func TestWriteAfterPartialReadOfCurrentBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	put(t, path, strings.Repeat("x", 3000)+"\nsecond\n")
	if out, status := run(t, filetool.Read, map[string]any{"path": path, "limit": 1}); status != 0 || !strings.Contains(out, "line cut") {
		t.Fatalf("expected a limited read: %d %q", status, out)
	}
	if out, status := run(t, filetool.Write, map[string]string{"path": path, "content": "replacement\n"}); status != 0 {
		t.Fatal(out)
	}
}

func TestSymlinkedFileChangesItsTarget(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	put(t, target, "one\r\ntwo\r\nthree\r\n")
	if err := os.Symlink("target", link); err != nil {
		t.Fatal(err)
	}
	observe(t, link)
	out, status := run(t, filetool.Edit, map[string]string{"path": link, "old_string": "one\ntwo", "new_string": "ONE\nTWO"})
	if status != 0 || readFile(t, target) != "ONE\r\nTWO\r\nthree\r\n" {
		t.Fatalf("edit of CRLF through a link: %d %q; target %q", status, out, readFile(t, target))
	}
	if out, status := run(t, filetool.Write, map[string]string{"path": link, "content": "new\n"}); status != 0 || readFile(t, target) != "new\n" {
		t.Fatalf("write through a link: %d %q; target %q", status, out, readFile(t, target))
	}
	if dest, err := os.Readlink(link); err != nil || dest != "target" {
		t.Fatalf("the link was replaced: %q %v", dest, err)
	}
}

func TestRefusedPatchMakesNoDirectories(t *testing.T) {
	dir := t.TempDir()
	input := fmt.Sprintf("*** Begin Patch\n*** Add File: %s\n+x\n*** Update File: %s\n@@\n-x\n+y\n*** End Patch",
		filepath.Join(dir, "new/deeper/file"), filepath.Join(dir, "missing"))
	if out, code := run(t, filetool.ApplyPatch, map[string]string{"input": input}); code == 0 {
		t.Fatalf("patch of a missing file applied: %q", out)
	}
	if _, err := os.Lstat(filepath.Join(dir, "new")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused patch left a directory: %v", err)
	}
}

// Keep disk fuzzing focused on publication. The matcher corpora run in memory.
func FuzzWritePublishesExactContent(f *testing.F) {
	f.Add("")
	f.Add("line 1\r\n\tline 2")
	f.Add("☃\x00\n")
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 4096 {
			input = input[:4096]
		}
		want := strings.ToValidUTF8(input, "\uFFFD")
		path := filepath.Join(t.TempDir(), "new")
		if out, code := run(t, filetool.Write, map[string]string{"path": path, "content": want}); code != 0 {
			t.Fatalf("write: %d %q", code, out)
		}
		if got := readFile(t, path); got != want {
			t.Fatalf("wrote %q, want %q", got, want)
		}
	})
}
