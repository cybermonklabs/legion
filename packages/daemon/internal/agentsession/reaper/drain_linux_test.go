package reaper

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/procreap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A launch whose clone mark is on disk and whose Start has not returned can clone at any moment.
// A drain that read the attempt then would find no child and an empty leaf, answer ended, and the
// log would close the rights that drain covered while the launch still went on to clone under one
// of them.
//
// The launch is held between its durable mark and its clone. While it is held, the seal, the kill
// and the report all go through, and none may answer ended. Once it is let go, the drain kills and
// asks until it answers ended, and at that moment the child is dead and its leaf empty.
//
// Control: remove the `if at.inFlight { ... return false, nil }` check in callsEnded
// (drain_linux.go). While the launch is held its leaf is empty and no child is recorded, so
// callsEnded answers ended and this fails at "callsEnded answered true, <nil> while a launch was
// past its clone mark".
func TestADrainWaitsForALaunchPastItsCloneMark(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, instance, instanceID := listenBound(t, dir)
	id := uuid.New()
	if err := s.Claim(id); err != nil {
		t.Fatal(err)
	}
	leafPath := filepath.Join(instance, callLeafPrefix+id.String())

	held := make(chan struct{})
	var heldOnce sync.Once
	markHeld := func() { heldOnce.Do(func() { close(held) }) }
	release := make(chan struct{})
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	s.afterCloneMark = func(uuid.UUID) {
		markHeld()
		<-release
	}
	type launch struct {
		child Child
		err   error
	}
	launched := make(chan launch, 1)
	finished := make(chan struct{})
	stdio := nullStdio(t)
	go func() {
		defer close(finished)
		// A launch that returns without reaching its clone ends the wait below too.
		defer markHeld()
		child, err := s.startWith(id, []string{"/bin/sleep", "30"}, dir, stdio, false)
		launched <- launch{child, err}
	}()
	// On a failure below, the held launch is let go and its child killed, so the supervisor's
	// Close does not wait out the sleep.
	t.Cleanup(func() {
		letGo()
		<-finished
		_ = os.WriteFile(filepath.Join(leafPath, "cgroup.kill"), []byte("1"), 0)
	})
	testwait.Receive(t, "the launch to reach its clone", held)
	select {
	case got := <-launched:
		t.Fatalf("the launch returned %+v, %v before it was held at its clone", got.child, got.err)
	default:
	}

	if cloned := journalLine(t, dir, id, opCloned); cloned.LeafID == 0 {
		t.Fatalf("the held launch's clone mark is %+v; want it on disk naming its leaf", cloned)
	}
	if err := s.Seal(); err != nil {
		t.Fatal(err)
	}
	if err := s.KillCalls(); err != nil {
		t.Fatalf("the kill refused while a launch was in flight: %v", err)
	}
	if ended, err := s.callsEnded(); err != nil || ended {
		t.Fatalf("callsEnded answered %v, %v while a launch was past its clone mark; want false, nil", ended, err)
	}
	challenge := Challenge{DrainID: "drain-in-flight", Cutoff: 11, Generation: 7, RequestSeq: 3, InstanceID: instanceID}
	if seen, err := s.ReportOwn(challenge, 7, 3); err != nil || seen.Empty {
		t.Fatalf("the report answered %+v, %v while a launch was past its clone mark; want not empty", seen, err)
	}

	letGo()
	testwait.Eventually(t, "the drain to answer that the calls ended", func() bool {
		if err := s.KillCalls(); err != nil {
			t.Logf("kill the calls: %v", err)
		}
		ended, err := s.callsEnded()
		if err != nil {
			t.Logf("read the calls: %v", err)
		}
		return ended
	})
	got := testwait.Receive(t, "the held launch to return", launched)
	if got.err != nil {
		t.Fatalf("the launch past its clone mark failed: %v", got.err)
	}
	if got.child.PID <= 0 || got.child.Start == 0 {
		t.Fatalf("the launch past its clone mark returned no child: %+v", got.child)
	}
	if procreap.Alive(got.child.PID, got.child.Start) {
		t.Fatalf("the drain answered ended while child %d still runs", got.child.PID)
	}
	switch events, err := os.ReadFile(filepath.Join(leafPath, "cgroup.events")); {
	case errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENODEV):
		// Retired, or being retired as it was read, which happens only once the leaf read empty.
	case err != nil:
		t.Fatal(err)
	case !strings.Contains(string(events), "populated 0"):
		t.Fatalf("the drain answered ended while the call's leaf reads %q", events)
	}
	if seen, err := s.ReportOwn(challenge, 7, 3); err != nil || !seen.Empty {
		t.Fatalf("the report answered %+v, %v once the calls ended; want empty", seen, err)
	}
}

// A seal survives a restart: the restarted reaper of a sealed generation refuses the launch of a
// right claimed before the seal, and refuses a new claim, as the reaper that sealed did. A seal
// held in memory alone was forgotten by a restart, and the restarted reaper would clone into a
// generation whose drain had already fixed the calls it covers.
//
// Control, in the same test: a claim kept across a restart before any seal still launches, so the
// refusal after the seal comes from the seal and not from the restart. Remove the readSeal call
// in Listen (reaper_linux.go), or the replaceDurably call in Seal (drain_linux.go), and the
// restarted reaper is not sealed, failing at "the restarted reaper of a sealed generation is not
// sealed"; past that check, its launch clones and its new claim is granted.
func TestASealSurvivesARestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	socket := filepath.Join(dir, "reap.sock")
	s := listenTest(t, dir, 7)
	before, after := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{before, after} {
		if err := s.Claim(id); err != nil {
			t.Fatal(err)
		}
	}

	s = restart(t, s, dir)
	ran := filepath.Join(dir, "ran-before-the-seal")
	if _, err := s.startWith(before, []string{"/bin/touch", ran}, dir, nullStdio(t), false); err != nil {
		t.Fatalf("a claim kept across a restart before any seal did not launch: %v", err)
	}
	testwait.Eventually(t, "the launch before the seal to run", func() bool {
		_, err := os.Stat(ran)
		return err == nil
	})

	c, err := Dial(socket, 7)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Seal(); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	s = restart(t, s, dir)
	if !s.Sealed() {
		t.Fatal("the restarted reaper of a sealed generation is not sealed")
	}
	c, err = Dial(socket, 7)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	stdio, _, _, _ := pipes(t)
	mark := filepath.Join(dir, "ran-after-the-seal")
	if _, err := c.Launch(after, []string{"/bin/touch", mark}, dir, stdio, false); !errors.Is(err, ErrNotSealed) {
		t.Fatalf("a launch after a restart of a sealed generation answered %v; want ErrNotSealed", err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("the restarted reaper of a sealed generation ran a program")
	}
	if got := attemptOf(s, after); got == nil || got.Cloned || got.State != StateClaimed {
		t.Fatalf("the refused attempt is %+v; want claimed and never cloned", got)
	}
	if err := c.Abort(after); err != nil {
		t.Fatal(err)
	}
	if proof, err := c.NoFork(after); err != nil || !proof {
		t.Fatalf("NoFork answered %v, %v for the refused attempt once aborted; want true", proof, err)
	}
	if err := c.Claim(uuid.New()); !errors.Is(err, ErrNotSealed) {
		t.Fatalf("a new claim after a restart of a sealed generation answered %v; want ErrNotSealed", err)
	}
}

// A seal that cannot be kept is refused, across the socket too, and changes nothing: admission
// stays open and the drain's evidence still answers ErrNotSealed. A seal answered as done but not
// kept would let a drain close rights on a seal that a restart of this reaper forgets.
//
// Control, in the same test: with the obstacle gone, the same seal is kept and answered, so the
// refusal came from the write. Make the seal op in do (reaper_linux.go) answer without the error
// Seal returns, or drop the `return err` after replaceDurably in Seal (drain_linux.go), and this
// fails at "a seal that could not be kept was answered as done".
func TestASealThatCannotBeKeptIsRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, c := dialIn(t, dir, 7)
	// A directory where the seal's record goes: the rename that keeps the seal cannot replace it.
	obstacle := filepath.Join(dir, sealName)
	if err := os.Mkdir(obstacle, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := c.Seal(); err == nil {
		t.Fatal("a seal that could not be kept was answered as done")
	}
	if s.Sealed() {
		t.Fatal("a seal that could not be kept closed admission")
	}
	if _, err := s.callsEnded(); !errors.Is(err, ErrNotSealed) {
		t.Fatalf("callsEnded answered %v after a seal that could not be kept; want ErrNotSealed", err)
	}
	if err := os.Remove(obstacle); err != nil {
		t.Fatal(err)
	}
	if err := c.Seal(); err != nil {
		t.Fatalf("the seal was refused once it could be kept: %v", err)
	}
	if !s.Sealed() {
		t.Fatal("a kept seal did not close admission")
	}
	if ended, err := s.callsEnded(); err != nil || !ended {
		t.Fatalf("callsEnded answered %v, %v for a sealed generation that launched nothing; want true", ended, err)
	}
}
