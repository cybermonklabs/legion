package bus

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestResumeFloorRecoversFromATransientMiss verifies that resumeFloor, the method planCreate and
// freshSessions.createWithFloor call during registration, recovers when the stream's leader lists
// the resume record (filteredStreamInfo Total > 0) but the first stored-message read transiently
// returns "no message found". The storedPastMiss guard inside LastStoredMessage retries the read
// and returns the recorded floor.
//
// The test stores a resume record for the session, connects the delivery client through an
// UnreadableReads relay that fails the first LastRead of the resume subject, and calls resumeFloor.
// A correct resumeFloor enters resumeFloorBy with LastStoredMessage (which includes storedPastMiss);
// a resumeFloor that passed lastStoredMessageOnce instead would return (0, false, nil) on the
// first miss and the consumer would start at firstOwnMessage rather than floor+1.
//
// To run the negative control, change session_resume.go:88 from s.client.LastStoredMessage to
// s.client.lastStoredMessageOnce. The test then fails: resumeFloor returns recorded=false because
// lastStoredMessageOnce does not retry after a miss.
func TestResumeFloorRecoversFromATransientMiss(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)

	// The owner connects directly and creates the stream.
	owner, err := ConnectOwningStream([]string{url}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	captureEnvoyLanes(t, owner)

	// The delivery client connects through the unreadable-reads relay.
	reads := bustest.StartUnreadableReads(t, url)
	consumers, err := ConnectSessionConsumers([]string{reads.URL()}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers through the relay: %v", err)
	}
	t.Cleanup(consumers.Close)

	ctx := testwait.Context(t)
	session := "ses_resume_transient_miss"
	streamID := streamIDOf(t, consumers)

	// Store a resume record for the session.
	floor := uint64(42)
	record, err := json.Marshal(SessionResumeRecord{Floor: floor, StreamID: streamID})
	if err != nil {
		t.Fatalf("marshal resume record: %v", err)
	}
	subject := SessionResumeSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.client.publishStoredRaw(ctx, subject, record, msgIDHeader(id.New()))
		return err
	}); err != nil {
		t.Fatalf("publish the resume record: %v", err)
	}

	// Fail one LastRead of the resume subject: the first lastStoredMessageOnce inside
	// LastStoredMessage returns "no message found". The storedPastMiss guard checks
	// filteredStreamInfo (Total > 0, still listed), retries, and finds the record.
	reads.Fail(bustest.LastRead, subject, 1)

	var got uint64
	var recorded bool
	if err := madeAgainOnceBack(ctx, func() (err error) {
		got, recorded, err = consumers.resumeFloor(ctx, session, streamID)
		return err
	}); err != nil {
		t.Fatalf("resumeFloor after a transient miss: %v", err)
	}
	if !recorded || got != floor {
		t.Fatalf("resumeFloor after a transient miss = floor %d, recorded %t; want floor %d, recorded true: "+
			"storedPastMiss must recover the record after a transient miss", got, recorded, floor)
	}
}

// TestResumeFloorFailsOnAPersistentMiss verifies that resumeFloor fails safely when the stream's
// leader persistently lists a resume record (filteredStreamInfo Total > 0) but the stored-message
// read never returns it: the leader cannot open the storage block. LastStoredMessage's storedPastMiss
// guard retries and, after a second miss, returns ErrUnreadableSubject. resumeFloorBy wraps that
// error and the registration is refused rather than created on the wrong floor.
//
// A resumeFloor that bypassed storedPastMiss (using lastStoredMessageOnce) would return
// (0, false, nil) and let the consumer start at firstOwnMessage — the wrong floor.
func TestResumeFloorFailsOnAPersistentMiss(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)

	owner, err := ConnectOwningStream([]string{url}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	captureEnvoyLanes(t, owner)

	reads := bustest.StartUnreadableReads(t, url)
	consumers, err := ConnectSessionConsumers([]string{reads.URL()}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers through the relay: %v", err)
	}
	t.Cleanup(consumers.Close)

	ctx := testwait.Context(t)
	session := "ses_resume_persistent_miss"
	streamID := streamIDOf(t, consumers)

	// Store a resume record for the session.
	floor := uint64(99)
	record, err := json.Marshal(SessionResumeRecord{Floor: floor, StreamID: streamID})
	if err != nil {
		t.Fatalf("marshal resume record: %v", err)
	}
	subject := SessionResumeSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.client.publishStoredRaw(ctx, subject, record, msgIDHeader(id.New()))
		return err
	}); err != nil {
		t.Fatalf("publish the resume record: %v", err)
	}

	// Fail every LastRead of the resume subject indefinitely. The filteredStreamInfo
	// inside resumeFloor still sees Total > 0, so it enters resumeFloorBy with
	// LastStoredMessage. storedPastMiss retries and finds the subject still listed but
	// unreadable, returning ErrUnreadableSubject. resumeFloorBy wraps that as a read
	// error, and the registration is refused.
	reads.Fail(bustest.LastRead, subject, -1)

	_, _, err = consumers.resumeFloor(ctx, session, streamID)
	if err == nil {
		t.Fatal("resumeFloor with a persistently unreadable resume record returned no error; " +
			"want an error so the registration is refused rather than created on the wrong floor")
	}
	if !errors.Is(err, ErrUnreadableSubject) {
		t.Fatalf("resumeFloor with a persistently unreadable resume record = %v; want ErrUnreadableSubject "+
			"wrapped in the read error", err)
	}
}
