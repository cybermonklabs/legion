package main

import (
	"fmt"
	"io"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/codesurvival"
)

// TestPatchStreamReadsEachCommitAsParseDiffReadsItsWholeText feeds git log output through the
// job's patchStream, which hands each line to a DiffStream as it reads it, and holds each commit's
// files to what ParseDiff reads of that commit's whole text. The table holds renames, binary
// markers, "\ No newline" lines, lines longer than the stream's buffer, one of them with a commit
// line's \x01 and another with a file's header past the buffer, a line that fills the buffer
// exactly, and empty commits.
func TestPatchStreamReadsEachCommitAsParseDiffReadsItsWholeText(t *testing.T) {
	t.Parallel()
	long := func(prefix string, n int, tail string) string { return prefix + strings.Repeat("x", n) + tail }
	commits := []struct{ name, patch string }{
		{"a rename with an edit", "diff --git a/old.go b/new.go\nsimilarity index 90%\nrename from old.go\nrename to new.go\n" +
			"index 1111111..2222222 100644\n--- a/old.go\n+++ b/new.go\n@@ -3 +3 @@\n-a\n+b\n"},
		{"an exact rename", "diff --git a/x.txt b/y.txt\nsimilarity index 100%\nrename from x.txt\nrename to y.txt\n"},
		{"a copy", "diff --git a/x.txt b/z.txt\nsimilarity index 95%\ncopy from x.txt\ncopy to z.txt\n" +
			"index 1111111..3333333 100644\n--- a/x.txt\n+++ b/z.txt\n@@ -1,0 +2 @@\n+added\n"},
		{"binary markers", "diff --git a/img.png b/img.png\nindex 1111111..2222222 100644\nBinary files a/img.png and b/img.png differ\n" +
			"diff --git a/new.bin b/new.bin\nnew file mode 100644\nindex 0000000..4444444\nBinary files /dev/null and b/new.bin differ\n"},
		{"no newline at the end", "diff --git a/x b/x\nindex 1111111..2222222 100644\n--- a/x\n+++ b/x\n@@ -2 +2,2 @@\n-c\n" +
			"\\ No newline at end of file\n+c\n+d\n\\ No newline at end of file\n"},
		{"lines longer than the buffer", "diff --git a/gen.txt b/gen.txt\nnew file mode 100644\nindex 0000000..5555555\n--- /dev/null\n" +
			"+++ b/gen.txt\n@@ -0,0 +1,4 @@\n" + long("+", 5*patchBuffer, "\n") +
			long("+", patchBuffer-1, "\x01"+strings.Repeat("f", 40)+"\n") +
			long("+", patchBuffer-1, "diff --git a/z b/z\n") + "+short\n" +
			"diff --git a/old.txt b/old.txt\nindex 6666666..7777777 100644\n--- a/old.txt\n+++ b/old.txt\n@@ -2,2 +1,0 @@\n" +
			long("-", 3*patchBuffer, "\n") + "-gone\n"},
		{"a line that fills the buffer and one a byte short", "diff --git a/edge.txt b/edge.txt\nindex 1111111..2222222 100644\n--- a/edge.txt\n" +
			"+++ b/edge.txt\n@@ -1 +1,2 @@\n" + long("-", patchBuffer-2, "\n") + long("+", patchBuffer-1, "\n") + long("+", patchBuffer-2, "\n")},
		{"an empty commit", ""},
		{"a commit of a blank line", "\n"},
		{"a mode change, a deleted file and a submodule", "diff --git a/run.sh b/run.sh\nold mode 100644\nnew mode 100755\n" +
			"diff --git a/gone.txt b/gone.txt\ndeleted file mode 100644\nindex 1111111..0000000\n--- a/gone.txt\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-a\n-b\n" +
			"diff --git a/vendor/lib b/vendor/lib\nnew file mode 160000\nindex 0000000..8888888\n--- /dev/null\n+++ b/vendor/lib\n@@ -0,0 +1 @@\n+Subproject commit 8888888\n"},
	}
	var log strings.Builder
	shas := make([]string, len(commits))
	for i, commit := range commits {
		shas[i] = fmt.Sprintf("%040x", i+1)
		log.WriteString("\x01" + shas[i] + "\n" + commit.patch)
	}
	stream := newPatchStream(strings.NewReader(log.String()))
	for i, commit := range commits {
		want, err := codesurvival.ParseDiff([]byte(commit.patch))
		if err != nil {
			t.Fatalf("%s: ParseDiff of the whole text: %v", commit.name, err)
		}
		got, err := stream.read(shas[i])
		if err != nil {
			t.Fatalf("%s: the stream: %v", commit.name, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the stream read\n%+v\nwhere ParseDiff of the whole text read\n%+v", commit.name, got, want)
		}
	}
	if stream.next != "" {
		t.Fatalf("the stream read commit %s past the last one", stream.next)
	}
	// The long lines' hunks hold each line once: four added lines, then two removed.
	long4, _ := codesurvival.ParseDiff([]byte(commits[5].patch))
	if len(long4) != 2 || long4[0].Hunks[0].Added != 4 || long4[1].Hunks[0].Removed != 2 {
		t.Fatalf("the long lines' files are %+v, want four added lines and two removed", long4)
	}
}

// TestPatchStreamHoldsNoCommitsPatch reads a generated commit of over 200 MiB, a new file of
// 1 KiB lines and some 1 MiB lines in one hunk, then a small commit after it, through the job's
// patchStream, and bounds what the read allocates in all: the stream holds its buffer and the
// files' few fields, not the patch. The job before it appended the whole patch to one slice and
// allocated at least the patch's size.
func TestPatchStreamHoldsNoCommitsPatch(t *testing.T) {
	const shortLines, longLines = 200_000, 10
	short := "+" + strings.Repeat("a", 1023) + "\n"
	longLine := "+" + strings.Repeat("b", 1<<20) + "\n"
	big, small := strings.Repeat("1", 40), strings.Repeat("2", 40)
	generated := &repeatReader{parts: []repeatPart{
		{data: "\x01" + big + "\ndiff --git a/gen.txt b/gen.txt\nnew file mode 100644\nindex 0000000..1111111\n--- /dev/null\n+++ b/gen.txt\n" +
			fmt.Sprintf("@@ -0,0 +1,%d @@\n", shortLines+longLines), times: 1},
		{data: short, times: shortLines / 2},
		{data: longLine, times: longLines},
		{data: short, times: shortLines / 2},
		{data: "\x01" + small + "\ndiff --git a/x b/x\nindex 1111111..2222222 100644\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n", times: 1},
	}}
	size := generated.size()
	stream := newPatchStream(generated)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	files, err := stream.read(big)
	if err != nil {
		t.Fatal(err)
	}
	next, err := stream.read(small)
	if err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("read %d MiB of patch; allocated %d bytes in all; heap in use %d KiB before, %d KiB after",
		size>>20, allocated, before.HeapInuse>>10, after.HeapInuse>>10)
	if len(files) != 1 || len(files[0].Hunks) != 1 || files[0].Hunks[0].Added != shortLines+longLines || files[0].Hunks[0].NewStart != 1 {
		t.Fatalf("the generated commit read %+v, want one file with one hunk of %d added lines", files, shortLines+longLines)
	}
	if len(next) != 1 || next[0].NewPath != "x" || stream.next != "" {
		t.Fatalf("the commit after it read %+v (next %q), want x alone and the end", next, stream.next)
	}
	if size < 200<<20 {
		t.Fatalf("the generated patch is %d bytes, want at least 200 MiB", size)
	}
	if allocated > 2<<20 {
		t.Fatalf("reading a %d MiB patch allocated %d KiB, want under 2 MiB whatever the patch's size", size>>20, allocated>>10)
	}
}

// TestPatchStreamKeepsEachFilesHunksAtTheirSize reads a commit of 20,000 files, of five hunks and
// of seventeen in turn, and holds each file's hunks to no spare capacity: a commit of a few
// hundred thousand files keeps, per file, its paths, its status and its hunks alone. Before, each
// file kept the slice its hunks were appended to, eight hunks' room for five; a copy rounded up to
// the allocator's size, as slices.Clone gives, keeps eighteen hunks' room for seventeen.
func TestPatchStreamKeepsEachFilesHunksAtTheirSize(t *testing.T) {
	const files = 20_000
	counts := [2]int{5, 17}
	var log strings.Builder
	log.WriteString("\x01" + strings.Repeat("3", 40) + "\n")
	for i := range files {
		fmt.Fprintf(&log, "diff --git a/dir/f%05d.txt b/dir/f%05d.txt\nindex 1111111..2222222 100644\n--- a/dir/f%05d.txt\n+++ b/dir/f%05d.txt\n", i, i, i, i)
		for h := range counts[i%2] {
			fmt.Fprintf(&log, "@@ -%d +%d @@\n-old\n+new\n", 10*h+1, 10*h+1)
		}
	}
	stream := newPatchStream(strings.NewReader(log.String()))
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	read, err := stream.read(strings.Repeat("3", 40))
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	t.Logf("%d files of 5 and 17 hunks in turn: %d bytes of live heap per file, the patch %d bytes per file",
		files, (int64(after.HeapAlloc)-int64(before.HeapAlloc))/files, log.Len()/files)
	if len(read) != files {
		t.Fatalf("read %d files, want %d", len(read), files)
	}
	for i, file := range read {
		if want := counts[i%2]; len(file.Hunks) != want || cap(file.Hunks) != want {
			t.Fatalf("%s holds %d hunks in room for %d, want %d in room for %d", file.NewPath, len(file.Hunks), cap(file.Hunks), want, want)
		}
	}
}

// repeatReader reads each part's data its times over, in order, holding each part's data once.
type repeatReader struct {
	parts []repeatPart
	at    int
}

type repeatPart struct {
	data  string
	times int
}

func (r *repeatReader) size() int {
	n := 0
	for _, part := range r.parts {
		n += len(part.data) * part.times
	}
	return n
}

func (r *repeatReader) Read(p []byte) (int, error) {
	for len(r.parts) > 0 && r.parts[0].times == 0 {
		r.parts, r.at = r.parts[1:], 0
	}
	if len(r.parts) == 0 {
		return 0, io.EOF
	}
	part := &r.parts[0]
	n := copy(p, part.data[r.at:])
	if r.at += n; r.at == len(part.data) {
		part.times, r.at = part.times-1, 0
	}
	return n, nil
}
