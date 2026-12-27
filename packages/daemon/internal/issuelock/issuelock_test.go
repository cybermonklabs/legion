package issuelock

import (
	"testing"
	"time"
)

func TestAcceptingHoldsOnlyWhileAnAcceptanceHoldsTheIssue(t *testing.T) {
	waiting := make(chan string, 1)
	locks := Locks{Waiting: func(issue string) { waiting <- issue }}
	release := locks.Lock("LEGION-1")
	if locks.Accepting("LEGION-1") {
		t.Fatal("Accepting is true while a plain writer holds LEGION-1")
	}
	release()

	accepted := locks.Accept("LEGION-1")
	if !locks.Accepting("LEGION-1") || locks.Accepting("LEGION-2") {
		t.Fatalf("Accepting = %v for LEGION-1 and %v for LEGION-2 under LEGION-1's acceptance, want true and false",
			locks.Accepting("LEGION-1"), locks.Accepting("LEGION-2"))
	}
	locks.Lock("LEGION-2")()
	took := make(chan struct{})
	go func() {
		locks.Lock("LEGION-1")()
		close(took)
	}()
	select {
	case <-took:
		t.Fatal("a writer of LEGION-1 took its lock while its acceptance held it")
	case issue := <-waiting:
		if issue != "LEGION-1" {
			t.Fatalf("the set saw a writer wait on %s, want LEGION-1", issue)
		}
	case <-time.After(time.Minute):
		t.Fatal("a writer of LEGION-1 neither took its lock nor waited on it within a minute")
	}
	if !locks.Accepting("LEGION-1") {
		t.Fatal("Accepting is false for LEGION-1 while a writer waits on its acceptance")
	}
	accepted()
	select {
	case <-took:
	case <-time.After(time.Minute):
		t.Fatal("the writer of LEGION-1 did not take its lock within a minute of the acceptance's release")
	}
	if locks.Accepting("LEGION-1") {
		t.Fatal("Accepting is true for LEGION-1 after its acceptance released it")
	}
	if len(locks.locks) != 0 {
		t.Fatalf("the set keeps %d locks once no writer holds or waits on one, want none", len(locks.locks))
	}
}

func TestTryLockDoesNotWaitOrReleaseAnotherOwner(t *testing.T) {
	locks := Locks{Waiting: func(issue string) { t.Errorf("TryLock waited on %s", issue) }}
	ctx := t.Context()
	release := locks.Accept("LEGION-1")
	if unlock, ok := locks.TryLock(ctx, "LEGION-1"); ok {
		unlock()
		t.Fatal("TryLock acquired an issue whose acceptance still held it")
	}
	if !locks.Accepting("LEGION-1") {
		t.Fatal("the failed TryLock removed the owner's acceptance")
	}
	unrelated, ok := locks.TryLock(ctx, "LEGION-2")
	if !ok {
		t.Fatal("the held issue blocked a different issue")
	}
	unrelated()
	release()
	unlock, ok := locks.TryLock(ctx, "LEGION-1")
	if !ok {
		t.Fatal("TryLock did not acquire the issue after its owner released it")
	}
	unlock()
	if len(locks.locks) != 0 {
		t.Fatalf("the set kept %d locks after their release", len(locks.locks))
	}
}

func TestTryLockUsesOnlyTheActiveOwnerInItsContext(t *testing.T) {
	var locks, other Locks
	owned, release := locks.LockContext(t.Context(), "LEGION-1")
	borrowed, ok := locks.TryLock(owned, "LEGION-1")
	if !ok {
		t.Fatal("the current owner could not use its own lock")
	}
	borrowed()
	otherHeld := other.Lock("LEGION-1")
	if unlock, ok := other.TryLock(owned, "LEGION-1"); ok {
		unlock()
		t.Fatal("a context from another lock table reused an unrelated owner's lock")
	}
	otherHeld()
	release()
	reacquired := locks.Lock("LEGION-1")
	defer reacquired()
	if unlock, ok := locks.TryLock(owned, "LEGION-1"); ok {
		unlock()
		t.Fatal("a stale context reused a lock acquired by a newer owner")
	}
}
