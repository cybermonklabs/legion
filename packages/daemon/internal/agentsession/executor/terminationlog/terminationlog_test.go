package terminationlog

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func messageFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "termination-log")
	if err := os.WriteFile(path, []byte(contents), 0o666); err != nil {
		t.Fatal(err)
	}
	return path
}

func read(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// The fencer splits the message on newlines and compares whole lines with the incarnation's
// canonical text, so each incarnation must be exactly one line, lower case, with nothing around it.
func TestEachIncarnationIsALineOfItsOwn(t *testing.T) {
	t.Parallel()
	path := messageFile(t, "")
	first, second := uuid.New(), uuid.New()
	for _, inc := range []uuid.UUID{first, second} {
		if err := Append(path, inc); err != nil {
			t.Fatalf("Append(%s): %v", inc, err)
		}
	}
	want := first.String() + "\n" + second.String() + "\n"
	if got := read(t, path); got != want {
		t.Fatalf("the termination message = %q, want %q", got, want)
	}
	for _, line := range strings.Split(strings.TrimSuffix(want, "\n"), "\n") {
		if line != strings.ToLower(line) || len(line) != 36 {
			t.Fatalf("line %q is not a canonical UUID", line)
		}
	}
}

func TestAppendKeepsWhatIsAlreadyThere(t *testing.T) {
	t.Parallel()
	earlier := "executor: " + uuid.NewString() + "\n"
	path := messageFile(t, earlier)
	inc := uuid.New()
	if err := Append(path, inc); err != nil {
		t.Fatal(err)
	}
	if got, want := read(t, path), earlier+inc.String()+"\n"; got != want {
		t.Fatalf("the termination message = %q, want %q", got, want)
	}
}

func TestAppendEndsAnotherWritersUnfinishedLine(t *testing.T) {
	t.Parallel()
	path := messageFile(t, "partial")
	inc := uuid.New()
	if err := Append(path, inc); err != nil {
		t.Fatal(err)
	}
	if got, want := read(t, path), "partial\n"+inc.String()+"\n"; got != want {
		t.Fatalf("the termination message = %q, want %q", got, want)
	}
}

func TestAppendNeverCreatesTheFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "termination-log")
	err := Append(path, uuid.New())
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Append on a missing file = %v, want a not-exist error", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Append created the file: stat = %v", err)
	}
}

// A device accepts every write and keeps none of it, so a line written there proves nothing.
func TestAppendRefusesAFileThatIsNotRegular(t *testing.T) {
	t.Parallel()
	if err := Append(os.DevNull, uuid.New()); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("Append(%s) = %v, want a refusal", os.DevNull, err)
	}
	if err := Append(t.TempDir(), uuid.New()); err == nil {
		t.Fatal("Append on a directory succeeded")
	}
}

func TestAppendRefusesTheNilIncarnation(t *testing.T) {
	t.Parallel()
	path := messageFile(t, "")
	if err := Append(path, uuid.Nil); err == nil {
		t.Fatal("Append wrote the nil incarnation")
	}
	if got := read(t, path); got != "" {
		t.Fatalf("the termination message = %q after a refusal, want it empty", got)
	}
}

// 27 lines of 37 bytes fit in 1024. The 28th is refused, and the refusal writes nothing, so the
// lines already there stay whole.
func TestAppendStopsAtTheLimitAndWritesNothingThen(t *testing.T) {
	t.Parallel()
	path := messageFile(t, "")
	written := 0
	for {
		err := Append(path, uuid.New())
		if errors.Is(err, ErrFull) {
			break
		}
		if err != nil {
			t.Fatalf("Append %d: %v", written+1, err)
		}
		written++
		if written > Limit {
			t.Fatal("Append never refused")
		}
	}
	if written != 27 {
		t.Fatalf("%d incarnations fit, want 27", written)
	}
	before := read(t, path)
	if len(before) != 27*37 {
		t.Fatalf("the file holds %d bytes, want %d", len(before), 27*37)
	}
	if err := Append(path, uuid.New()); !errors.Is(err, ErrFull) {
		t.Fatalf("Append on a full file = %v, want ErrFull", err)
	}
	if got := read(t, path); got != before {
		t.Fatal("a refused Append changed the file")
	}
}

// The separator counts toward the limit: a file whose free space fits the line but not the
// newline that must come before it is full.
func TestTheSeparatorCountsTowardTheLimit(t *testing.T) {
	t.Parallel()
	path := messageFile(t, strings.Repeat("x", Limit-37))
	if err := Append(path, uuid.New()); !errors.Is(err, ErrFull) {
		t.Fatalf("Append = %v, want ErrFull", err)
	}
	path = messageFile(t, strings.Repeat("x", Limit-38))
	if err := Append(path, uuid.New()); err != nil {
		t.Fatalf("Append with room for the separator and the line: %v", err)
	}
	if got := len(read(t, path)); got != Limit {
		t.Fatalf("the file holds %d bytes, want %d", got, Limit)
	}
}
