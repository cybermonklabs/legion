package bus

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestFirstOwnMessageReturnsTheEarliestSequenceAcrossSubjects verifies that the concurrent
// reads in firstOwnMessage return the minimum sequence, same as the sequential version did.
func TestFirstOwnMessageReturnsTheEarliestSequenceAcrossSubjects(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	captureEnvoyLanes(t, owner)
	ctx := testwait.Context(t)

	session := "ses_first_own_concurrent"

	// Store a message on the agent subject first.
	agentSubject := contracts.LegacyAgentSubject(session)
	firstSeq := storeOwnCopy(t, owner, agentSubject, "earliest, on the agent subject")

	// Store a later message on a dispatch form.
	dispatchSubject, err := native.DispatchAgentSubject("TEST", session)
	if err != nil {
		t.Fatalf("dispatch subject: %v", err)
	}
	laterSeq := storeOwnCopy(t, owner, dispatchSubject, "later, on a dispatch form")
	if laterSeq <= firstSeq {
		t.Fatalf("later sequence %d is not after %d", laterSeq, firstSeq)
	}

	// firstOwnMessage must return the earliest, regardless of which concurrent goroutine
	// finishes first.
	var got uint64
	if err := madeAgainOnceBack(ctx, func() (err error) {
		got, err = consumers.firstOwnMessage(ctx, session, laterSeq+100)
		return err
	}); err != nil {
		t.Fatalf("firstOwnMessage: %v", err)
	}
	if got != firstSeq {
		t.Errorf("firstOwnMessage = %d, want %d (the earliest own-subject message)", got, firstSeq)
	}
}

// TestFirstOwnMessageReturnsNoneWhenNoSubjectHasMessages verifies that firstOwnMessage returns
// the none value when no own subject has messages, exercising the concurrent phase-1 early exit.
func TestFirstOwnMessageReturnsNoneWhenNoSubjectHasMessages(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)

	session := "ses_first_own_empty"
	const none uint64 = 999

	var got uint64
	if err := madeAgainOnceBack(ctx, func() (err error) {
		got, err = consumers.firstOwnMessage(ctx, session, none)
		return err
	}); err != nil {
		t.Fatalf("firstOwnMessage: %v", err)
	}
	if got != none {
		t.Errorf("firstOwnMessage = %d, want %d (the none value)", got, none)
	}
}

// TestFirstOwnMessagePropagatesCancelledContext verifies that cancelling the context stops the
// concurrent reads and surfaces the cancellation error.
func TestFirstOwnMessagePropagatesCancelledContext(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)

	session := "ses_first_own_cancel"
	ctx, cancel := context.WithCancel(testwait.Context(t))
	cancel() // cancel immediately

	_, err := consumers.firstOwnMessage(ctx, session, 999)
	if err == nil {
		t.Fatal("firstOwnMessage with cancelled context returned no error")
	}
}

// TestASessionWithAResumeRecordDoesNotReadOwnSubjects verifies that planCreate with a stored
// resume record uses the floor without calling firstOwnMessage. It subscribes a sniffer to
// the stream info API subject and counts how many requests carry an own-subject filter.
//
// The test calls planCreate directly with consumerStart{seq:0, caller:false} — the shape a
// new session's first registration takes when no prior kept start exists. With a resume record
// present, the correct planCreate enters the "case recorded:" branch at startSeq = floor + 1
// and never calls firstOwnMessage. The speculative 6ee3a926 planCreate runs firstOwnMessage
// concurrently with resumeFloor regardless, producing at least len(SessionOwnSubjects) reads.
func TestASessionWithAResumeRecordDoesNotReadOwnSubjects(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	captureEnvoyLanes(t, owner)
	ctx := testwait.Context(t)

	session := "ses_resume_skips_own"
	agentSubject := contracts.LegacyAgentSubject(session)

	// Store a message on the agent subject at a known sequence.
	ownSeq := storeOwnCopy(t, owner, agentSubject, "stored before the resume record")

	// Store several more messages to advance the stream past the own-subject message.
	for i := 0; i < 5; i++ {
		publishStored(t, owner, "notifications.github.o.r.push", "filler")
	}

	// Record a resume floor above the own-subject message, as a consumer deletion would.
	streamID := streamIDOf(t, consumers)
	floor := ownSeq + 3
	record, err := json.Marshal(SessionResumeRecord{Floor: floor, StreamID: streamID})
	if err != nil {
		t.Fatalf("marshal resume record: %v", err)
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.client.publishStoredRaw(ctx, SessionResumeSubject(session), record, msgIDHeader(id.New()))
		return err
	}); err != nil {
		t.Fatalf("publish resume record: %v", err)
	}

	// Open a sniffer connection and subscribe to the stream info API subject. Only requests
	// whose body carries a subjects_filter matching one of the session's own subjects count
	// as an own-subject read (filteredStreamInfo). The unfiltered streamState calls and the
	// resume-subject read carry different filters and are ignored.
	ownSubjects := SessionOwnSubjects(session)
	ownSet := make(map[string]bool, len(ownSubjects))
	for _, s := range ownSubjects {
		ownSet[s] = true
	}

	var ownReadCount atomic.Int32
	sniffer := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(sniffer.Close)
	if _, err := sniffer.Subscribe("$JS.API.STREAM.INFO."+Stream, func(msg *natsgo.Msg) {
		var body struct {
			Filter string `json:"subjects_filter"`
		}
		if json.Unmarshal(msg.Data, &body) == nil && ownSet[body.Filter] {
			ownReadCount.Add(1)
		}
	}); err != nil {
		t.Fatalf("subscribe the sniffer: %v", err)
	}
	if err := sniffer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the sniffer: %v", err)
	}

	// Call planCreate directly with caller=false so that firstOwnMessage is in scope.
	// The speculative 6ee3a926 planCreate runs firstOwnMessage concurrently when
	// seq==0 && !caller; the correct planCreate runs resumeFloor first and skips
	// firstOwnMessage when the resume record is found.
	name, _ := SessionConsumerName(session)
	filters := SessionConsumerFilters(ownSubjects, nil)
	start := consumerStart{seq: 0, caller: false}
	var planned *SessionConsumerCreate
	if err := madeAgainOnceBack(ctx, func() (err error) {
		planned, err = consumers.planCreate(ctx, session, name, filters, start)
		return err
	}); err != nil {
		t.Fatalf("planCreate: %v", err)
	}

	// Wait for sniffer callbacks to settle.
	if err := consumers.client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush delivery: %v", err)
	}
	if err := sniffer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush sniffer: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	// The planned consumer must start at floor+1.
	if planned.Start.StartSeq != floor+1 {
		t.Errorf("planCreate start = %d, want %d (floor+1); own-subject sequence %d",
			planned.Start.StartSeq, floor+1, ownSeq)
	}

	// The sniffer must have seen zero own-subject reads. The correct planCreate reads only
	// the resume subject's filteredStreamInfo (for resumeFloor) and the unfiltered streamState;
	// it never calls firstOwnMessage when the resume record exists. The speculative 6ee3a926
	// always calls firstOwnMessage, producing at least 6 own-subject reads.
	if n := ownReadCount.Load(); n != 0 {
		t.Errorf("planCreate with a resume record made %d own-subject filteredStreamInfo reads, want 0: "+
			"planCreate must not call firstOwnMessage when a resume record exists", n)
	}
}
