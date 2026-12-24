//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAStoredWitnessWhoseAcknowledgementIsLostProvesNothing(t *testing.T) {
	w := newSendingWitnessCase(t)
	before := catchup.AppliedForTest(w.a.service)
	seq := w.r.writer.PassCopy(chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
	ack := w.a.pinned.WithholdPublishAck(native.ControlStream, w.r.streamInfo(native.ControlStream).State.LastSeq+1)
	defer ack.Release()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	answer := make(chan error, 1)
	go func() { answer <- catchup.WitnessSendingAttemptForTest(ctx, w.a.service, id.New(), 1) }()
	testwait.Receive(t, "the stream's actual witness acknowledgement to be withheld", ack.Held())
	if got := catchup.AppliedForTest(w.a.service); got.Seq != before.Seq || got.Identity != before.Identity {
		t.Fatalf("before the witness acknowledgement, the replica applied copy %d of %s, want %d of %s", got.Seq, got.Identity, before.Seq, before.Identity)
	}
	cancel()
	if err := testwait.Receive(t, "the unanswered witness attempt", answer); !errors.Is(err, bus.ErrUnacknowledged) {
		t.Fatalf("the held acknowledgement answered %v, want unacknowledged", err)
	}
	if got := catchup.AppliedForTest(w.a.service); got.Seq == seq {
		t.Fatal("an unacknowledged witness applied its copy")
	}
	ack.Drop()
	if err := w.attempt(t); err != nil {
		t.Fatalf("the new attempt after a lost acknowledgement: %v", err)
	}
}

func TestTheEmptyPassWitnessReadsTheGuardBeforeWriting(t *testing.T) {
	seam := &guardSeam{}
	r := newRig(t, rigConfig{})
	a := r.start("guarded-witness", 0, replicaConfig{hooks: catchup.Hooks{GuardWriting: seam.guardWriting, GuardReads: seam.api}})
	pinned, err := catchup.PinnedForTest(a.service)
	if err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int64
	pinned.AnswerStoresForTest(func(write bus.StoredWrite, store func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if witnessStore(write) {
			writes.Add(1)
		}
		return store()
	})
	seam.hold(native.ControlPassSubject)
	if err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), a.service, id.New(), 1); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the witness over an unreadable pass subject answered %v, want unreadable", err)
	}
	if writes.Load() != 0 {
		t.Fatal("a witness write bypassed the guard's unreadable pass subject")
	}
	seam.release()
	if err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), a.service, id.New(), 2); err != nil {
		t.Fatalf("the witness after the pass subject becomes readable: %v", err)
	}
	if writes.Load() != 1 {
		t.Fatalf("the readable empty pass subject stored %d witnesses, want one", writes.Load())
	}
}
