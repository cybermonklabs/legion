//go:build natslive

package catchup_test

import (
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAWitnessNeedsTheCopyNamedByALoneValidationRecord(t *testing.T) {
	w := newSendingWitnessCase(t)
	// ENVOY_CONTROL's first message is the start's witness; the read below answers it as gone, as
	// once the copy a validation record names has aged out.
	const named = 1
	validation := controlValidation(w.r, named)
	if validation <= named {
		t.Fatalf("the validation record landed at %d, want it above the message %d it names", validation, named)
	}
	put := w.pinned.AnswerStreamReadsForTest(func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == native.ControlStream && read.Subject == "" && read.Seq == named {
			return bus.SubjectMessage{}, bus.ErrNoMessage
		}
		return leader()
	})
	defer put()
	var writes atomic.Int64
	w.pinned.AnswerStoresForTest(func(write bus.StoredWrite, store func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if witnessStore(write) {
			writes.Add(1)
		}
		return store()
	})
	for attempt := uint64(1); attempt <= 2; attempt++ {
		if err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), w.a.service, id.New(), attempt); err == nil {
			t.Fatalf("attempt %d took a lone validation record as a found copy", attempt)
		}
	}
	if writes.Load() != 0 {
		t.Fatalf("a lone validation record whose predecessor is absent stored %d witnesses", writes.Load())
	}
}
