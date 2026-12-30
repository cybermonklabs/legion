package bus

import (
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type resumeFloorMissRig struct {
	consumers *SessionConsumers
	session   string
	streamID  string
	subject   string
	floor     uint64
	faults    atomic.Int32
	misses    atomic.Int32
}

// newResumeFloorMissRig stores a resume record and connects a SessionConsumers through a relay
// that can make stored-message reads of the resume subject miss. Call rig.arm(n) before each
// resumeFloor call to set how many reads to rewrite.
func newResumeFloorMissRig(t *testing.T) *resumeFloorMissRig {
	t.Helper()
	url := testnats.URL(t)

	owner, err := ConnectOwningStream([]string{url}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	captureEnvoyLanes(t, owner)

	rig := &resumeFloorMissRig{
		session: "ses_resume_floor_miss",
		floor:   42,
	}
	rig.subject = SessionResumeSubject(rig.session)

	// The relay intercepts $JS.API.STREAM.MSG.GET requests whose body names the resume subject
	// in last_by_subj. For armed reads it rewrites the subject to one the stream holds nothing
	// on, so the server answers "no message found". filteredStreamInfo ($JS.API.STREAM.INFO)
	// passes through unaffected.
	absent := contracts.LegacyAgentSubject("ses_absent_for_miss_relay")
	relay := testnats.StartPublishRewriteRelayOn(t, url,
		"$JS.API.STREAM.MSG.GET."+Stream,
		func(data []byte) ([]byte, error) {
			var req struct {
				LastFor string `json:"last_by_subj,omitempty"`
			}
			if err := json.Unmarshal(data, &req); err != nil || req.LastFor != rig.subject {
				return data, nil
			}
			for {
				left := rig.faults.Load()
				if left == 0 {
					return data, nil
				}
				if left > 0 && !rig.faults.CompareAndSwap(left, left-1) {
					continue
				}
				break
			}
			rig.misses.Add(1)
			return json.Marshal(struct {
				LastFor string `json:"last_by_subj"`
			}{LastFor: absent})
		})

	consumers, err := ConnectSessionConsumers([]string{relay.URL()}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers through the relay: %v", err)
	}
	t.Cleanup(consumers.Close)
	rig.consumers = consumers

	ctx := testwait.Context(t)
	rig.streamID = streamIDOf(t, consumers)

	record, _ := json.Marshal(SessionResumeRecord{Floor: rig.floor, StreamID: rig.streamID})
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.client.publishStoredRaw(ctx, rig.subject, record, msgIDHeader(id.New()))
		return err
	}); err != nil {
		t.Fatalf("publish the resume record: %v", err)
	}
	return rig
}

// arm sets the number of stored-message reads that the relay will rewrite to miss.
// A negative value arms indefinitely.
func (r *resumeFloorMissRig) arm(n int32) {
	r.faults.Store(n)
	r.misses.Store(0)
}

// TestResumeFloorRecoversFromATransientMiss verifies that resumeFloor recovers when the leader
// lists the resume record but the first stored-message read misses. The storedPastMiss guard
// inside LastStoredMessage retries and returns the recorded floor.
//
// Negative control: change session_resume.go:88 from s.client.LastStoredMessage to
// s.client.lastStoredMessageOnce. The test fails: resumeFloor returns recorded=false.
func TestResumeFloorRecoversFromATransientMiss(t *testing.T) {
	t.Parallel()
	rig := newResumeFloorMissRig(t)
	rig.arm(1)

	ctx := testwait.Context(t)
	var got uint64
	var recorded bool
	if err := madeAgainOnceBack(ctx, func() (err error) {
		got, recorded, err = rig.consumers.resumeFloor(ctx, rig.session, rig.streamID)
		return err
	}); err != nil {
		t.Fatalf("resumeFloor: %v", err)
	}
	if intercepted := rig.misses.Load(); intercepted == 0 {
		t.Fatal("the relay did not intercept a stored-message read; the fault was not armed")
	}
	if !recorded || got != rig.floor {
		t.Fatalf("resumeFloor = floor %d, recorded %t; want floor %d, recorded true", got, recorded, rig.floor)
	}
}

// TestResumeFloorFailsOnAPersistentMiss verifies that resumeFloor returns an error when the
// leader lists the resume record but every stored-message read misses. The registration is
// refused rather than created on the wrong floor.
//
// Negative control: change session_resume.go:88 from s.client.LastStoredMessage to
// s.client.lastStoredMessageOnce. The test fails: resumeFloor returns (0, false, nil).
func TestResumeFloorFailsOnAPersistentMiss(t *testing.T) {
	t.Parallel()
	rig := newResumeFloorMissRig(t)
	rig.arm(-1)

	ctx := testwait.Context(t)
	_, _, err := rig.consumers.resumeFloor(ctx, rig.session, rig.streamID)
	if intercepted := rig.misses.Load(); intercepted == 0 {
		t.Fatal("the relay did not intercept a stored-message read; the fault was not armed")
	}
	if err == nil {
		t.Fatal("resumeFloor returned no error for a persistently unreadable resume record")
	}
	if !errors.Is(err, ErrUnreadableSubject) {
		t.Fatalf("resumeFloor = %v; want ErrUnreadableSubject", err)
	}
}
