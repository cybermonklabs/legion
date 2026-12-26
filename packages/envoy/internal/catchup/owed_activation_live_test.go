//go:build natslive

package catchup_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// activatedCase is a context N that handled its own copy at handled, stored after N's registration
// marker, while X's mailbox holds the twin of that copy at sibling, above N's read_seq and at least a
// second younger. record is N's position there, which says activated, and N's checks run an hour after
// the twin was stored.
type activatedCase struct {
	*viewCase
	handled, sibling uint64
	record           native.NativePosition
	at               time.Time
}

// newActivatedCase starts the case, and removes N's registration marker once a check of record
// without its activated has read the twin's age: that check reads the merged view though the marker
// stands at or below read_seq, and leaves an age for the next check to replace.
func newActivatedCase(t *testing.T) *activatedCase {
	t.Helper()
	clock := &fixedClock{}
	v := newViewCase(t, replicaConfig{now: clock.now})
	marker := v.r.writer.RegistrationMarker(rigSession, v.n, v.cut)
	handled := v.own()
	v.r.apart(handled)
	c := &activatedCase{viewCase: v, handled: handled, sibling: v.direct(v.x), record: native.NativePosition{
		MailboxStreamID: v.identity, MailboxSeq: handled,
		RegistrationSeq: v.cut, RegistrationStream: v.r.writer.RegistrationStream(), ReadSeq: handled, Activated: true,
	}}
	c.at = v.r.storedAt(c.sibling).Add(time.Hour)
	clock.set(c.at)
	c.unactivated()
	claimDelete(v.r, native.MailboxStream, marker)
	return c
}

// unactivated writes record without its activated, and checks that N owes the twin.
func (c *activatedCase) unactivated() {
	c.t.Helper()
	record := c.record
	record.Activated = false
	c.r.writer.Position(rigSession, c.n, record)
	c.owes("under a position that does not say activated", c.age(c.sibling))
}

// age is the age at N's checks of the copy at seq.
func (c *activatedCase) age(seq uint64) int64 { return ageAt(c.at, c.r.storedAt(seq)) }

// owes fails the test unless N's tail check reads the oldest-owed age want.
func (c *activatedCase) owes(what string, want int64) {
	c.t.Helper()
	c.c.tail()
	if got := owedAge(c.t, c.a.service); got != want {
		c.t.Errorf("%s the oldest-owed age is %d s, want %d s; N's handled copy %d is %d s old, its twin %d in X's mailbox %d s",
			what, got, want, c.handled, c.age(c.handled), c.sibling, c.age(c.sibling))
	}
}

// A context whose position says activated, under its registration in force and the stream's identity,
// owes nothing for a copy of another mailbox above its read_seq, though its registration marker has
// left its mailbox.
func TestOldestOwedOfAnActivatedContextLeavesOutASiblingsCopy(t *testing.T) {
	c := newActivatedCase(t)
	c.r.writer.Position(rigSession, c.n, c.record)
	c.owes("under a position that says activated, with the marker gone,", 0)
}

// A position that says activated under another pair than the registration in force, by its sequence
// or by its stream, says nothing of that registration: N's merged view counts from its first item,
// which is N's own copy that the position names as handled.
func TestOldestOwedTakesNoActivationOfAnotherRegistration(t *testing.T) {
	c := newActivatedCase(t)
	sequence, stream := c.record, c.record
	sequence.RegistrationSeq--
	stream.RegistrationStream = resolutionStream(t, "another-identity")
	for _, row := range []struct {
		name   string
		record native.NativePosition
	}{{"registration_seq", sequence}, {"registration_stream", stream}} {
		c.unactivated()
		c.r.writer.Position(rigSession, c.n, row.record)
		c.owes("under a position that says activated with another "+row.name, c.age(c.handled))
	}
}

// A position that says activated under the mailbox stream identity from before a restore of
// ENVOY_MAILBOXES says nothing of the restored stream: N owes X's older copy, not its own newer one.
func TestOldestOwedTakesNoActivationOfAnotherMailboxStream(t *testing.T) {
	clock := &fixedClock{}
	v := newViewCase(t, replicaConfig{now: clock.now})
	earlier := v.direct(v.x)
	v.r.apart(earlier)
	handled := v.own()
	at := v.r.storedAt(handled).Add(time.Hour)
	clock.set(at)
	v.r.writer.Position(rigSession, v.n, native.NativePosition{
		MailboxStreamID: v.identity, MailboxSeq: handled,
		RegistrationSeq: v.cut, RegistrationStream: v.r.writer.RegistrationStream(), ReadSeq: handled, Activated: true,
	})
	v.r.writer.RestoreMailboxes(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "test-written-mailboxes-restore", PreviousStreamID: v.identity, StreamID: "mailboxes-after-the-restore", RestoredThrough: v.r.writer.MailboxTail(),
	})
	v.c.tail()
	if got, want := owedAge(t, v.a.service), ageAt(at, v.r.storedAt(earlier)); got != want {
		t.Errorf("the restored context owes %d s, want %d s from its sibling's older copy %d, not its own newer copy %d", got, want, earlier, handled)
	}
}
