package bus

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStreamStateUnchanged(t *testing.T) {
	t.Parallel()
	base := StreamState{Created: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), FirstSeq: 2, LastSeq: 5, Msgs: 3}
	otherZone := base
	otherZone.Created = base.Created.In(time.FixedZone("other", 3600))
	rows := []struct {
		name  string
		state StreamState
		want  bool
	}{
		{"same", base, true},
		{"same instant in another zone", otherZone, true},
		{"created", StreamState{Created: base.Created.Add(time.Second), FirstSeq: 2, LastSeq: 5, Msgs: 3}, false},
		{"first sequence", StreamState{Created: base.Created, FirstSeq: 3, LastSeq: 5, Msgs: 3}, false},
		{"last sequence", StreamState{Created: base.Created, FirstSeq: 2, LastSeq: 6, Msgs: 3}, false},
		{"messages", StreamState{Created: base.Created, FirstSeq: 2, LastSeq: 5, Msgs: 2}, false},
		{"unrelated metadata", StreamState{Created: base.Created, FirstSeq: 2, LastSeq: 5, Msgs: 3, Name: "other", MaxAge: time.Hour, FromLeader: true}, true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if got := base.Unchanged(row.state); got != row.want {
				t.Errorf("Unchanged(%+v) = %t, want %t", row.state, got, row.want)
			}
		})
	}
}

const streamReadBehindALostOne = time.Second

func lostStreamRead(t *testing.T) (*SessionConsumers, *testnats.UnansweredRelay) {
	t.Helper()
	_, uri := testnats.StartOnMemoryFilesystem(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	consumers, err := ConnectSessionConsumers([]string{relay.URL()}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers through the relay: %v", err)
	}
	t.Cleanup(consumers.Close)

	relay.ArmOwnInbox(1)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	answered := make(chan error, 1)
	go func() {
		_, err := consumers.StreamID(ctx)
		answered <- err
	}()
	testnats.AwaitSent(t, relay, 1, "the session consumers' read of the stream", answered)
	return consumers, relay
}

func ensureFresh(consumers *SessionConsumers, sessionID string) (time.Duration, error) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*sessionStreamReadWait)
	defer cancel()
	start, err := consumers.Ensure(ctx, sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0)
	if err == nil && !start.Created {
		err = fmt.Errorf("Ensure of a session with no consumer = %+v, want it created", start)
	}
	return time.Since(started), err
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the create must answer within streamReadBehindALostOne (1 s), a wall-clock bound.
func TestALostStreamReadHoldsAnotherSessionsCreateOnlyForTheOverlap(t *testing.T) {
	consumers, _ := lostStreamRead(t)

	took, err := ensureFresh(consumers, "ses_create_behind_a_lost_read")
	if err != nil {
		t.Fatalf("a create behind a lost stream read: %v", err)
	}
	if took > streamReadBehindALostOne {
		t.Fatalf("a create behind a lost stream read took %s, want within %s: the next read must not wait out the lost one",
			took.Round(time.Millisecond), streamReadBehindALostOne)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each create of the burst must answer within streamReadBehindALostOne (1 s), a wall-clock bound.
func TestABurstOfCreatesBehindALostStreamReadSharesOneRead(t *testing.T) {
	const burst = 10
	consumers, relay := lostStreamRead(t)

	var wg sync.WaitGroup
	errs := make([]error, burst)
	took := make([]time.Duration, burst)
	for i := range burst {
		wg.Go(func() { took[i], errs[i] = ensureFresh(consumers, fmt.Sprintf("ses_burst_behind_a_lost_read_%d", i)) })
	}
	wg.Wait()

	for i := range burst {
		if errs[i] != nil {
			t.Fatalf("create %d of the burst: %v", i, errs[i])
		}
		if took[i] > streamReadBehindALostOne {
			t.Fatalf("create %d of the burst took %s, want within %s", i, took[i].Round(time.Millisecond), streamReadBehindALostOne)
		}
	}
	if reads := relay.Sent() - 1; reads != 1 {
		t.Fatalf("a burst of %d creates behind a lost stream read sent %d stream reads, want 1 shared by all of them", burst, reads)
	}
}

func TestClientStreamIDAnswersErrNoStreamIDForAStreamWithNoIdentity(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithKeepInterval(time.Hour))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	js := client.JS()
	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	want := info.Config.Metadata[StreamIDMetadataKey]
	if id, err := client.StreamID(ctx); err != nil || id == "" || id != want {
		t.Fatalf("StreamID = %q, %v; want the stream's identity %q", id, err, want)
	}

	unidentified := info.Config
	unidentified.Metadata = maps.Clone(info.Config.Metadata)
	delete(unidentified.Metadata, StreamIDMetadataKey)
	if _, err := js.UpdateStream(&unidentified); err != nil {
		t.Fatalf("remove the stream's identity: %v", err)
	}
	if id, err := client.StreamID(ctx); !errors.Is(err, ErrNoStreamID) || id != "" {
		t.Fatalf("StreamID of a stream with no identity = %q, %v; want \"\" and ErrNoStreamID", id, err)
	}
}
