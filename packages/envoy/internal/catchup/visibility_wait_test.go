package catchup

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type waitTestClock struct{ at time.Duration }

func (c *waitTestClock) Now() time.Duration { return c.at }

func TestAWaitKeepsItsStartUntilOneOfItsEnds(t *testing.T) {
	clock := &waitTestClock{}
	w := visibilityWaits{clock: clock}
	key := copyKey{mailbox: "mailbox", identity: "stream", seq: 4}
	record := func(cause waitCause) {
		w.record("N", "C", "own", key, &copyWaitError{cause: cause, needs: []string{"W"}})
	}
	record(causeStale)
	clock.at = 68 * time.Hour
	record(causeNoLine)
	if got := w.samples(); len(got) != 1 || got[0].Value != 244800 || got[0].Labels[1][1] != "no_line" {
		t.Fatalf("68-hour wait lost its start or cause: %+v", got)
	}
	w.forgetThrough("N", "C", "stream", "mailbox", 4, 4)
	if got := w.samples(); len(got) != 0 {
		t.Fatalf("read past copy kept wait: %+v", got)
	}
	record(causeNoLine)
	w.forgetHeld(w.cutoff(), func(wait visibilityWait) bool { return len(wait.needs) == 1 && wait.needs[0] == "W" })
	if got := w.samples(); len(got) != 0 {
		t.Fatalf("held inputs kept wait: %+v", got)
	}
	record(causeNoLine)
	clock.at += 72 * time.Hour
	if got := w.samples(); len(got) != 0 {
		t.Fatalf("72-hour start retained: %+v", got)
	}
	record(causeNoLine)
	w.forgetThrough("N", "C", "stream", "mailbox", key.seq+1, 0)
	if got := w.samples(); len(got) != 0 {
		t.Fatalf("read starting past copy kept wait: %+v", got)
	}
}

// A merged read that starts past both copies forgets the wait on its own session's mailbox and
// keeps the inherited read's wait on a predecessor's mailbox of the same stream, which it never
// reads.
func TestAMergedReadKeepsAnInheritedReadsWait(t *testing.T) {
	clock := &waitTestClock{}
	w := visibilityWaits{clock: clock}
	inherited := copyKey{mailbox: native.SessionMailboxPrefix + "P.C", identity: "stream", seq: 4}
	own := copyKey{mailbox: native.SessionMailboxPrefix + "N.D", identity: "stream", seq: 5}
	for _, at := range []time.Duration{0, 780 * time.Second} {
		clock.at = at
		w.record("N", "C", "inherited", inherited, &copyWaitError{cause: causeNoLine})
		w.record("N", "C", "merged", own, &copyWaitError{cause: causeNoLine})
	}
	w.forgetThrough("N", "C", "stream", "", 6, 0)
	if got := w.samples(); len(got) != 1 || got[0].Labels[0][1] != "inherited" || got[0].Value != 780 {
		t.Fatalf("a merged read past both copies left %+v, want the inherited wait alone at 780", got)
	}
}

func TestTheGaugeIsTheLongestRecentWait(t *testing.T) {
	clock := &waitTestClock{}
	w := visibilityWaits{clock: clock}
	key := copyKey{mailbox: "mailbox", identity: "stream", seq: 4}
	w.record("N", "C", "own", key, &copyWaitError{cause: causeNoLine})
	clock.at = 100 * time.Second
	key.seq = 5
	w.record("N", "C", "own", key, &copyWaitError{cause: causeNoLine})
	clock.at = 200 * time.Second
	w.record("N", "C", "own", key, &copyWaitError{cause: causeNoLine})
	key.seq = 4
	w.record("N", "C", "own", key, &copyWaitError{cause: causeNoLine})
	if got := w.samples(); len(got) != 1 || got[0].Value != 200 {
		t.Fatalf("gauge did not choose longest: %+v", got)
	}
	clock.at += 14*time.Minute + 59*time.Second
	if got := w.samples(); len(got) != 1 || got[0].Value != 200 {
		t.Fatalf("quiet gauge grew or expired early: %+v", got)
	}
	clock.at += time.Second
	if got := w.samples(); len(got) != 0 {
		t.Fatalf("15-minute sample remained: %+v", got)
	}
}

func TestAHeldWaitScanKeepsWaitsRecordedAfterItsView(t *testing.T) {
	clock := &waitTestClock{}
	w := visibilityWaits{clock: clock}
	first := copyKey{mailbox: "mailbox", identity: "stream", seq: 4}
	later := copyKey{mailbox: "mailbox", identity: "stream", seq: 5}
	record := func(key copyKey) {
		w.record("N", "C", "own", key, &copyWaitError{cause: causeNoLine, needs: []string{"W"}})
	}
	record(first)
	cutoff := w.cutoff()
	clock.at = time.Minute
	record(first)
	record(later)
	w.forgetHeld(cutoff, func(wait visibilityWait) bool {
		t.Errorf("the old view evaluated a later wait at sequence %d", wait.key.seq)
		return true
	})
	if got := w.samples(); len(got) != 1 || got[0].Value != 60 {
		t.Fatalf("the old view deleted a later wait: %+v", got)
	}
	w.forgetHeld(w.cutoff(), func(visibilityWait) bool { return true })
	if got := w.samples(); len(got) != 0 {
		t.Fatalf("a new view kept decided waits: %+v", got)
	}
}

func TestAHeldWaitScanKeepsAWaitUpdatedDuringItsDecision(t *testing.T) {
	clock := &waitTestClock{}
	w := visibilityWaits{clock: clock}
	key := copyKey{mailbox: "mailbox", identity: "stream", seq: 4}
	record := func() {
		w.record("N", "C", "own", key, &copyWaitError{cause: causeNoLine, needs: []string{"W"}})
	}
	record()
	w.forgetHeld(w.cutoff(), func(visibilityWait) bool {
		clock.at = time.Minute
		record()
		return true
	})
	if got := w.samples(); len(got) != 1 || got[0].Value != 60 {
		t.Fatalf("the old decision deleted a refreshed wait: %+v", got)
	}
}
