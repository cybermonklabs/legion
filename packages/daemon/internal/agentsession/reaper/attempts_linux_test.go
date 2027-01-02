package reaper

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

// attemptOf is the reaper's record of one attempt, or nil when it lists none.
func attemptOf(s *Supervisor, id uuid.UUID) *Attempt {
	for _, a := range s.Attempts() {
		if a.AttemptID == id {
			return &a
		}
	}
	return nil
}

// restart closes a supervisor and starts another on the same socket, as a reaper that died and
// came back would be.
func restart(t *testing.T, s *Supervisor, dir string) *Supervisor {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return listenTest(t, dir, 7)
}

// An abort that lands after a launch's checks and before its clone stops the clone. The launch
// lets go of the lock to check the program's path and make its leaf; an abort in that gap makes
// NoFork answer true, so a clone that still followed would make that proof false.
func TestAnAbortBeforeTheCloneStopsTheClone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenTest(t, dir, 7)
	id := uuid.New()
	if err := s.Claim(id); err != nil {
		t.Fatal(err)
	}
	var aborted error
	s.beforeClone = func(at uuid.UUID) { aborted = s.Abort(at) }
	mark := filepath.Join(dir, "ran")
	_, err := s.startWith(id, []string{"/bin/touch", mark}, dir, nullStdio(t), false)
	if aborted != nil {
		t.Fatalf("the abort inside the window was refused: %v", aborted)
	}
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("a launch aborted before its clone answered %v; want ErrAborted", err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("the program ran after its attempt was aborted")
	}
	proof, err := s.NoFork(id)
	if err != nil || !proof {
		t.Fatalf("NoFork answered %v, %v for an attempt aborted before any clone; want true", proof, err)
	}
	if got := attemptOf(s, id); got == nil || got.Cloned || got.State != StateAborted {
		t.Fatalf("the attempt is recorded as %+v; want aborted and never cloned", got)
	}
}

// A seal that lands in the same window stops the clone too: the seal fixes the calls a drain
// covers, so no call may be cloned into the generation after it.
func TestASealBeforeTheCloneStopsTheClone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenTest(t, dir, 7)
	id := uuid.New()
	if err := s.Claim(id); err != nil {
		t.Fatal(err)
	}
	var sealed error
	s.beforeClone = func(uuid.UUID) { sealed = s.Seal() }
	mark := filepath.Join(dir, "ran")
	_, err := s.startWith(id, []string{"/bin/touch", mark}, dir, nullStdio(t), false)
	if sealed != nil {
		t.Fatalf("the seal inside the window was refused: %v", sealed)
	}
	if !errors.Is(err, ErrNotSealed) {
		t.Fatalf("a launch sealed out before its clone answered %v; want ErrNotSealed", err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("the program ran after its generation was sealed")
	}
	if got := attemptOf(s, id); got == nil || got.Cloned {
		t.Fatalf("the attempt is recorded as %+v; want never cloned", got)
	}
	// The right was never used, and an abort now proves it.
	if err := s.Abort(id); err != nil {
		t.Fatal(err)
	}
	if proof, err := s.NoFork(id); err != nil || !proof {
		t.Fatalf("NoFork answered %v, %v; want true", proof, err)
	}
}

// A claim survives a restart, so the restarted reaper can still abort it and prove no fork.
// Before the journal, the restarted reaper answered ErrNoClaim, and an abort then had nothing to
// stand on.
func TestAClaimSurvivesARestartAndCanStillBeAborted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenTest(t, dir, 7)
	id := uuid.New()
	if err := s.Claim(id); err != nil {
		t.Fatal(err)
	}
	s = restart(t, s, dir)
	if err := s.Claim(id); !errors.Is(err, ErrClaimed) {
		t.Fatalf("after a restart the claimed attempt was claimed again: %v", err)
	}
	if proof, err := s.NoFork(id); err != nil || proof {
		t.Fatalf("after a restart NoFork answered %v, %v for a claim still usable; want false", proof, err)
	}
	if err := s.Abort(id); err != nil {
		t.Fatalf("after a restart the claimed attempt could not be aborted: %v", err)
	}
	if proof, err := s.NoFork(id); err != nil || !proof {
		t.Fatalf("NoFork answered %v, %v for the aborted claim; want true", proof, err)
	}
	// The abort is kept too: a second restart still proves it.
	s = restart(t, s, dir)
	if proof, err := s.NoFork(id); err != nil || !proof {
		t.Fatalf("after a second restart NoFork answered %v, %v; want true", proof, err)
	}
}

// An abort of an attempt the reaper never saw is kept as a tombstone, so a claim that arrives
// late, even after a restart, cannot open a right the abort closed.
func TestATombstoneRefusesALateClaimAfterARestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenTest(t, dir, 7)
	id := uuid.New()
	if err := s.Abort(id); err != nil {
		t.Fatalf("an unseen attempt could not be aborted: %v", err)
	}
	if err := s.Claim(id); !errors.Is(err, ErrAborted) {
		t.Fatalf("a claim after the tombstone answered %v; want ErrAborted", err)
	}
	s = restart(t, s, dir)
	if err := s.Claim(id); !errors.Is(err, ErrAborted) {
		t.Fatalf("after a restart a claim after the tombstone answered %v; want ErrAborted", err)
	}
	mark := filepath.Join(dir, "ran")
	if _, err := s.Start(id, []string{"/bin/touch", mark}, dir); !errors.Is(err, ErrAborted) {
		t.Fatalf("a launch of the tombstoned attempt answered %v; want ErrAborted", err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("a tombstoned attempt ran its program")
	}
	if proof, err := s.NoFork(id); err != nil || !proof {
		t.Fatalf("NoFork answered %v, %v for the tombstone; want true", proof, err)
	}
}

// A started attempt stays started across a restart: its child is still recorded, it is never
// proof of no fork, and it cannot be aborted.
func TestAStartedAttemptSurvivesARestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenTest(t, dir, 7)
	id := uuid.New()
	if err := s.Claim(id); err != nil {
		t.Fatal(err)
	}
	child, err := s.Start(id, []string{"/bin/true"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	s = restart(t, s, dir)
	got := attemptOf(s, id)
	if got == nil || got.State != StateStarted || !got.Cloned || got.Child != child {
		t.Fatalf("after a restart the started attempt is %+v; want started with child %+v", got, child)
	}
	if proof, err := s.NoFork(id); err != nil || proof {
		t.Fatalf("after a restart NoFork answered %v, %v for a started attempt; want false", proof, err)
	}
	if err := s.Abort(id); !errors.Is(err, ErrStarted) {
		t.Fatalf("after a restart a started attempt was aborted: %v", err)
	}
	if _, err := s.Start(id, []string{"/bin/true"}, dir); !errors.Is(err, ErrStarted) {
		t.Fatalf("after a restart a started attempt launched again: %v", err)
	}
}

// A clone whose exec failed stays a clone across a restart: the restarted reaper never reads it
// as a right that was never used.
func TestAFailedExecSurvivesARestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	notAnExecutable := filepath.Join(dir, "not-an-executable")
	if err := os.WriteFile(notAnExecutable, []byte("\x7fthis is not an executable format\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := listenTest(t, dir, 7)
	id := uuid.New()
	if err := s.Claim(id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.startWith(id, []string{notAnExecutable}, dir, nullStdio(t), false); err == nil {
		t.Fatal("a file in no executable format started a process")
	}
	s = restart(t, s, dir)
	got := attemptOf(s, id)
	if got == nil || got.State != StateFailed || !got.Cloned || got.ExecError == "" {
		t.Fatalf("after a restart the failed exec is %+v; want failed, cloned, with its exec error", got)
	}
	if proof, err := s.NoFork(id); err != nil || proof {
		t.Fatalf("after a restart NoFork answered %v, %v for a clone; want false", proof, err)
	}
	if err := s.Abort(id); !errors.Is(err, ErrStarted) {
		t.Fatalf("after a restart a cloned attempt was aborted: %v", err)
	}
}

// A journal line a crash cut short is dropped, and the lines before it still hold. The torn line
// was never synced, so nothing was answered or cloned on it.
func TestATornLastJournalLineIsDropped(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenTest(t, dir, 7)
	id := uuid.New()
	if err := s.Claim(id); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	journal, err := os.OpenFile(filepath.Join(dir, attemptsName), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.WriteString(`{"attempt_id":"` + id.String() + `","op":"abo`); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	s = listenTest(t, dir, 7)
	if got := attemptOf(s, id); got == nil || got.State != StateClaimed {
		t.Fatalf("after a torn abort the attempt is %+v; want still claimed", got)
	}
	if proof, err := s.NoFork(id); err != nil || proof {
		t.Fatalf("a torn abort was read as a proof: %v, %v", proof, err)
	}
}

// halfWrite writes the first half of a journal line and reports it, with err, as the append a
// full disk can give: some bytes on the file, and no whole line.
func halfWrite(err error) func(*os.File, []byte) (int, error) {
	return func(f *os.File, line []byte) (int, error) {
		n, writeErr := f.Write(line[:len(line)/2])
		if writeErr != nil {
			return n, writeErr
		}
		return n, err
	}
}

func journalSize(t *testing.T, dir string) int64 {
	t.Helper()
	info, err := os.Stat(filepath.Join(dir, attemptsName))
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

// An append that lands only part of its line is cut back off the journal, so the next append
// starts a line of its own and a restart reads every line that was kept. Without the cut, the
// next line joins the torn one into a line nobody can read, and the restarted reaper refuses the
// whole journal.
//
// Control: remove the cutBack call in keepAttempt (attempts_linux.go) and this fails at "the
// journal is N bytes after the failed append"; past that check, the restart could not read the
// journal at all.
func TestAShortJournalAppendIsCutBack(t *testing.T) {
	t.Parallel()
	for name, short := range map[string]error{
		"a short write that reports no error": nil,
		"a short write that reports an error": errors.New("no space left on the test's device"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			s := listenTest(t, dir, 7)
			kept, torn, after := uuid.New(), uuid.New(), uuid.New()
			if err := s.Claim(kept); err != nil {
				t.Fatal(err)
			}
			size := journalSize(t, dir)
			s.writeJournal = halfWrite(short)
			if err := s.Claim(torn); err == nil {
				t.Fatal("a claim whose journal line was cut short was granted")
			}
			s.writeJournal = nil
			if got := journalSize(t, dir); got != size {
				t.Fatalf("the journal is %d bytes after the failed append; it was %d before it", got, size)
			}
			if err := s.Claim(after); err != nil {
				t.Fatalf("the journal refused an append after a failed one was cut back: %v", err)
			}
			s = restart(t, s, dir)
			for _, id := range []uuid.UUID{kept, after} {
				if got := attemptOf(s, id); got == nil || got.State != StateClaimed {
					t.Fatalf("after a restart the kept claim %s is %+v; want claimed", id, got)
				}
			}
			if got := attemptOf(s, torn); got != nil {
				t.Fatalf("after a restart the refused claim is %+v; want none", got)
			}
		})
	}
}

// An append that fails and cannot be cut back leaves a torn line at the end of the journal. Any
// line appended after it would join it, so this process keeps nothing more: every later
// transition is refused and none is acted on. A restart is a new process, which drops the torn
// tail as a crash's and holds every line before it.
//
// Control: remove the journalBroken check at the top of keepAttempt (attempts_linux.go) and the
// later claim is granted, failing at "a claim after the journal broke".
func TestAJournalThatCannotBeCutBackRefusesEveryLaterTransition(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenTest(t, dir, 7)
	kept := uuid.New()
	if err := s.Claim(kept); err != nil {
		t.Fatal(err)
	}
	// The write closes the journal after landing half its line, so the truncation that would
	// repair it fails too.
	s.writeJournal = func(f *os.File, line []byte) (int, error) {
		n, err := halfWrite(errors.New("the test's device failed"))(f, line)
		_ = f.Close()
		return n, err
	}
	if err := s.Claim(uuid.New()); err == nil {
		t.Fatal("a claim whose journal line was cut short was granted")
	}
	s.writeJournal = nil
	size := journalSize(t, dir)
	later := uuid.New()
	if err := s.Claim(later); !errors.Is(err, ErrJournalBroken) {
		t.Fatalf("a claim after the journal broke answered %v; want ErrJournalBroken", err)
	}
	if got := attemptOf(s, later); got != nil {
		t.Fatalf("the refused claim is held as %+v", got)
	}
	// An abort is refused too, and so proves nothing: it could not be kept.
	if err := s.Abort(kept); !errors.Is(err, ErrJournalBroken) {
		t.Fatalf("an abort after the journal broke answered %v; want ErrJournalBroken", err)
	}
	if proof, err := s.NoFork(kept); err != nil || proof {
		t.Fatalf("NoFork answered %v, %v for an abort that was never kept; want false", proof, err)
	}
	if got := journalSize(t, dir); got != size {
		t.Fatalf("the broken journal grew from %d to %d bytes", size, got)
	}
	s = restart(t, s, dir)
	if got := attemptOf(s, kept); got == nil || got.State != StateClaimed {
		t.Fatalf("after a restart the kept claim is %+v; want claimed", got)
	}
	if got := attemptOf(s, later); got != nil {
		t.Fatalf("after a restart the refused claim is %+v; want none", got)
	}
}
