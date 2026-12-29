package bus

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// TestKeptLaneSubjectsListsOnlyAnAnswerThatReachesTheSweepsEnd checks that the lane list refuses
// an answer that predates the sequence the sweep read through, or is of another stream: a stream
// member that lags its leader answers a stream info during an election from such a state, and a
// list from it can leave out a lane that holds a copy.
func TestKeptLaneSubjectsListsOnlyAnAnswerThatReachesTheSweepsEnd(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1), WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	want := []string{KeptRoleForSubject(time.Hour, "lanes-b"), KeptRoleSubject("lanes-a")}
	for _, subject := range want {
		if _, err := client.JS().Publish(subject, []byte("{}"), nats.Context(ctx)); err != nil {
			t.Fatalf("store a copy on %s: %v", subject, err)
		}
	}
	slices.Sort(want)
	stream, last, err := client.StreamIDAndLastSequence(ctx)
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}

	got, err := client.KeptLaneSubjects(ctx, stream, last)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("KeptLaneSubjects through %d = %v (%v), want %v", last, got, err, want)
	}
	if got, err := client.KeptLaneSubjects(ctx, stream, last+1); err == nil {
		t.Fatalf("KeptLaneSubjects through %d, past the stream's last sequence %d, = %v, want an error: the answer predates the sweep's end", last+1, last, got)
	}
	if got, err := client.KeptLaneSubjects(ctx, stream+"-other", last); err == nil {
		t.Fatalf("KeptLaneSubjects of stream %q = %v, want an error: the answer is of stream %q", stream+"-other", got, stream)
	}
}
