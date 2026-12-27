//go:build natslive

package catchup_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
)

// A registration that replaces a listed context's registration at the cap removes the other
// contexts' retired entries in its batch (R2, case 33's fourth run): at a context cap of 2, of two
// registered contexts the second retires, and the first registers again with another topic set.
// The registration commits, and the slot record lists the first context alone, under its new
// registration.
func TestAReRegistrationOfAListedContextAtTheCapRemovesTheRetiredEntries(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{env: capOf2})
	listed := r.contextOf(1, rigSession, 0)
	listed.registered(alphaTopic)
	retired := r.contextOf(1, rigSession, 1)
	retired.registered(alphaTopic)
	retired.retired()
	listed.registered(alphaTopic, betaTopic)
	listsExactly(t, r, "the re-registration of a listed context at the cap", rigSession, listed)
}

// A batch the stream refuses busy is read again before it is sent again (R2: "is read again and
// sent again"): a second context's registration has its commit batch refused busy at its send, and
// the test writes the session's slot record again then. The registration reads the slot record
// again, finds it moved and decides again from fresh reads, so it never sends the batch built on
// the record it read before: its commit batch goes out twice, the refused one and the one decided
// again, which commits, and the slot record lists both contexts.
func TestABatchRefusedBusyIsReadAgainBeforeItIsSentAgain(t *testing.T) {
	r := newRig(t, rigConfig{})
	slot := slotSubject(t, rigSession)
	var watched atomic.Pointer[string]
	var sends atomic.Int64
	var moveErr atomic.Pointer[error]
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BucketSending: func(ctx context.Context, subject string, batch bool) error {
		if head := watched.Load(); !batch || head == nil || subject != *head {
			return nil
		}
		if sends.Add(1) != 1 {
			return nil
		}
		operator := &bus.Client{Conn: r.operator}
		msg, err := operator.LastBySubject(ctx, catchuptest.ContextRecordsStream, slot)
		if err == nil {
			_, err = operator.PublishIfLastSubjectSequence(ctx, catchuptest.ContextRecordsStream, bus.SubjectWrite{Subject: msg.Subject, Data: msg.Data}, "", msg.Sequence)
		}
		if err != nil {
			moveErr.Store(&err)
		}
		return bus.ErrBatchBusy
	}}})
	first := r.contextOf(1, rigSession, 0)
	first.registered(alphaTopic)
	second := r.contextOf(1, rigSession, 1)
	head := catchuptest.HeadKey(t, second.sid, second.ctx)
	watched.Store(&head)
	second.registered(alphaTopic)
	if failed := moveErr.Load(); failed != nil {
		t.Fatalf("write the slot record %s again from the busy refusal: %v", slot, *failed)
	}
	if n := sends.Load(); n != 2 {
		t.Errorf("the registration sent its commit batch %d times, want the busy one and the one decided again from fresh reads", n)
	}
	listsExactly(t, r, "the registration whose busy batch met a moved slot record", rigSession, first, second)
}
