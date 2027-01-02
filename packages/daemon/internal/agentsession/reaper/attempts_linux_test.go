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
	s.beforeClone = func(uuid.UUID) { s.Seal() }
	mark := filepath.Join(dir, "ran")
	_, err := s.startWith(id, []string{"/bin/touch", mark}, dir, nullStdio(t), false)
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
