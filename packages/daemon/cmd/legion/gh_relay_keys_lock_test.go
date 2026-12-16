package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// A call whose earlier attempt's call has just ended takes that attempt, and a third identical call
// at the same moment does not: it finds the attempt held, and gets an id of its own. Here call B
// opens the lock file of A's attempt, A then ends (done) with no answer, and only then does B take
// the lock. A done that removed the lock file left B holding the lock of a file no longer in the
// directory, so C created a new one, locked it too, and took B's attempt: two sends under one
// marker.
func TestACallEndingAsTheNextOpensItsLockLeavesTheAttemptHeld(t *testing.T) {
	t.Parallel()
	w := &ghKeyedWrites{dir: filepath.Join(t.TempDir(), "writes"), session: "s2keys-session", uid: os.Getuid(),
		now: time.Now, stderr: io.Discard, opened: func() {}}
	const key = "a key"
	ctx := context.Background()
	a, _, sending, err := w.begin(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	// B's first open is the one of A's attempt; its sweep opens lock files again, without a pause.
	opened, ended := make(chan struct{}), make(chan struct{})
	var first sync.Once
	w.opened = func() {
		first.Do(func() {
			close(opened)
			<-ended
		})
	}
	type begun struct {
		attempt ghKeyedAttempt
		earlier bool
		sending *os.File
		err     error
	}
	result := make(chan begun)
	go func() {
		var b begun
		b.attempt, b.earlier, b.sending, b.err = w.begin(ctx, key)
		result <- b
	}()
	<-opened
	(&ghKeyedWrite{sending: sending}).done()
	close(ended)
	b := <-result
	if b.err != nil || !b.earlier || b.attempt.ID != a.ID {
		t.Fatalf("B took %+v (earlier %v, %v); want A's attempt %s, taken again", b.attempt, b.earlier, b.err, a.ID)
	}
	defer (&ghKeyedWrite{sending: b.sending}).done()
	w.opened = func() {}
	c, earlier, cSending, err := w.begin(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer (&ghKeyedWrite{sending: cSending}).done()
	if earlier || c.ID == b.attempt.ID {
		t.Fatalf("C took %s (earlier %v) while B holds %s; want an id of its own", c.ID, earlier, b.attempt.ID)
	}
}
