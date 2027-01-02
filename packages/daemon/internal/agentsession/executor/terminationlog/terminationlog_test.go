package terminationlog

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
// The kubelet puts the runtime's message and ": " before the file, so the file starts with a
// newline that keeps them off the first incarnation.
func TestEachIncarnationIsALineOfItsOwn(t *testing.T) {
	t.Parallel()
	path := messageFile(t, "")
	first, second := uuid.New(), uuid.New()
	for _, inc := range []uuid.UUID{first, second} {
		if err := Append(path, inc); err != nil {
			t.Fatalf("Append(%s): %v", inc, err)
		}
	}
	want := "\n" + first.String() + "\n\n" + second.String() + "\n"
	if got := read(t, path); got != want {
		t.Fatalf("the termination message = %q, want %q", got, want)
	}
	for _, line := range strings.Fields(want) {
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
	if got, want := read(t, path), earlier+"\n"+inc.String()+"\n"; got != want {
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

// 26 lines of 38 bytes fit in 1024. The 27th is refused, and the refusal writes nothing, so the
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
	if written != 26 {
		t.Fatalf("%d incarnations fit, want 26", written)
	}
	before := read(t, path)
	if len(before) != 26*38 {
		t.Fatalf("the file holds %d bytes, want %d", len(before), 26*38)
	}
	if err := Append(path, uuid.New()); !errors.Is(err, ErrFull) {
		t.Fatalf("Append on a full file = %v, want ErrFull", err)
	}
	if got := read(t, path); got != before {
		t.Fatal("a refused Append changed the file")
	}
}

// Both newlines count toward the limit: a file whose free space fits the incarnation and one
// newline, but not the newline that comes before it, is full.
func TestBothNewlinesCountTowardTheLimit(t *testing.T) {
	t.Parallel()
	path := messageFile(t, strings.Repeat("x", Limit-37))
	if err := Append(path, uuid.New()); !errors.Is(err, ErrFull) {
		t.Fatalf("Append = %v, want ErrFull", err)
	}
	path = messageFile(t, strings.Repeat("x", Limit-38))
	if err := Append(path, uuid.New()); err != nil {
		t.Fatalf("Append with room for both newlines and the incarnation: %v", err)
	}
	if got := len(read(t, path)); got != Limit {
		t.Fatalf("the file holds %d bytes, want %d", got, Limit)
	}
}

// A line that is not synced can be lost when the node fails, and a failed close can mean that the
// write never reached the file. Either way the executor must not register, so each failure must
// reach the caller.
func TestAppendFailsWhenAStepFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		step string
		fail func(*steps, error)
	}{
		{"write", func(s *steps, injected error) {
			s.write = func(*os.File, string) (int, error) { return 0, injected }
		}},
		{"sync", func(s *steps, injected error) {
			s.sync = func(*os.File) error { return injected }
		}},
		{"close", func(s *steps, injected error) {
			s.close = func(f *os.File) error { return errors.Join(f.Close(), injected) }
		}},
	} {
		injected := errors.New("injected " + tc.step + " failure")
		s := onDisk
		tc.fail(&s, injected)
		err := s.append(messageFile(t, ""), uuid.New())
		if !errors.Is(err, injected) || !strings.Contains(err.Error(), tc.step+" the termination message") {
			t.Errorf("with a failed %s, Append = %v; want an error that wraps %q", tc.step, err, injected)
		}
	}
}

// Two writers that each find room for the last line must not both write it. The first holds its
// lock from its size check through its write, so the second, which starts while the first is
// writing, waits for it and then finds the file full.
func TestTwoWritersContendForTheLastLine(t *testing.T) {
	t.Parallel()
	before := strings.Repeat("x", Limit-38)
	path := messageFile(t, before)
	first, second := uuid.New(), uuid.New()
	secondLocks := make(chan struct{}, 1)
	secondDone := make(chan error, 1)
	later := onDisk
	later.flock = func(fd, how int) error {
		select {
		case secondLocks <- struct{}{}:
		default:
		}
		return syscall.Flock(fd, how)
	}
	earlier := onDisk
	earlier.write = func(f *os.File, line string) (int, error) {
		probe, err := os.Open(path)
		if err != nil {
			return 0, err
		}
		defer probe.Close()
		if err := syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Errorf("while the first writer writes, another lock on the file = %v, want EWOULDBLOCK", err)
		}
		go func() { secondDone <- later.append(path, second) }()
		select {
		case <-secondLocks:
		case err := <-secondDone:
			secondDone <- err
		}
		return f.WriteString(line)
	}
	if err := earlier.append(path, first); err != nil {
		t.Fatalf("the first writer: %v", err)
	}
	if err := <-secondDone; !errors.Is(err, ErrFull) {
		t.Fatalf("the second writer = %v, want ErrFull", err)
	}
	if got, want := read(t, path), before+"\n"+first.String()+"\n"; got != want {
		t.Fatalf("the termination message = %q, want %q", got, want)
	}
}
