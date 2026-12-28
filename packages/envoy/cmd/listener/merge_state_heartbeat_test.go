package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/store"
)

// countingMergeGitHub answers every merge-state query UNKNOWN and counts the queries.
type countingMergeGitHub struct{ calls int }

func (g *countingMergeGitHub) MergeStates(_ context.Context, owner, repo string, numbers []string) (map[string]mergestate.Answer, error) {
	g.calls++
	out := map[string]mergestate.Answer{}
	for _, n := range numbers {
		out[n] = mergestate.Answer{PullRequest: mergestate.PullRequest{Owner: owner, Repo: repo, Number: n}, State: "OPEN", Head: "h", Base: "main", Mergeable: mergestate.Unknown}
	}
	return out, nil
}

// TestMergeStateHeartbeatThroughTheBucket: the listener, built as main builds it, writes the
// merge-state heartbeat through its Bound bucket on a scan, and a Dispatch reader on the same bucket
// reads a subscribed pull request after it.
func TestMergeStateHeartbeatThroughTheBucket(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	p := mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
	if _, err := registry.Upsert(store.Interest{SessionID: "ses_beat", MachineID: "machine-1"}, []string{mergestate.Topic(p)}); err != nil {
		t.Fatalf("subscribe ses_beat: %v", err)
	}
	if err := mergestate.Open(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	bucket := &mergestate.Bound{Client: client}
	owed, err := json.Marshal(mergestate.Record{PullRequest: p, Base: "main", Owed: true, OwedSeq: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Create(mergestate.Key(p), owed); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100, 0)
	clock := func() time.Time { return now }
	subs := &mergeStateSubscribers{}
	subs.set(registry)
	listener := &mergestate.Listener{Bucket: bucket, Subscribers: subs, Publisher: client, Now: clock}
	github := &countingMergeGitHub{}
	reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: github, Now: clock}

	reader.Pass(t.Context())
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := bucket.Get("merge_heartbeat"); errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatal("a scan through the listener's Bound bucket wrote no merge_heartbeat")
	} else if err != nil {
		t.Fatal(err)
	}
	now = now.Add(mergestate.PassInterval)
	reader.Pass(t.Context())
	if github.calls != 1 {
		t.Fatalf("the reader on the listener's bucket sent %d merge-state queries after the scan's heartbeat, want 1", github.calls)
	}
}
