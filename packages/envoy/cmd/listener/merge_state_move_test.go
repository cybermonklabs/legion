package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/store"
)

// The same session/head identity must survive both a completed send and a crash
// after storing the send but before the old record acknowledged it.
//
//nolint:paralleltest // consumer.Fetch holds a 100 ms quiet window for a repeated receipt after the move.
func TestMergeStateMoveRetainsSentAndQueuedIdentity(t *testing.T) {
	for _, acknowledged := range []bool{true, false} {
		name := "crash-after-publish"
		if acknowledged {
			name = "recorded-send"
		}
		t.Run(name, func(t *testing.T) {
			client := setupTestNATS(t)
			registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
			if err != nil {
				t.Fatal(err)
			}
			if err := registry.WaitForCacheReady(t.Context()); err != nil {
				t.Fatal(err)
			}
			old := mergestate.PullRequest{Owner: "sjawhar", Repo: "legion", Number: "6058"}
			current := mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
			const session = "ses_move"
			if _, err := registry.Upsert(store.Interest{SessionID: session, MachineID: "machine-1"}, []string{mergestate.Topic(old)}); err != nil {
				t.Fatal(err)
			}
			if err := mergestate.Open(t.Context(), client, 1); err != nil {
				t.Fatal(err)
			}
			bucket := &mergestate.Bound{Client: client}
			now := time.Unix(100, 0)
			event := mergestate.Event{Head: "head", Base: "main", ConfirmedAt: now.UnixMilli()}
			oldRecord := mergestate.Record{PullRequest: old, Told: []string{"head"}, Standing: &event}
			if acknowledged {
				oldRecord.Delivered = map[string][]string{"head": {session}}
				oldRecord.Reached = []string{session}
			} else {
				oldRecord.Pending = &event
				oldRecord.Queued = []mergestate.Delivery{{Event: event, Session: session}}
			}
			value, err := json.Marshal(oldRecord)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := bucket.Create(mergestate.Key(old), value); err != nil {
				t.Fatal(err)
			}
			consumer, err := client.JS().PullSubscribe(contracts.LegacyAgentSubject(session), "move-identity", nats.DeliverNew(), nats.ManualAck())
			if err != nil {
				t.Fatal(err)
			}
			if err := client.Publish(mergestate.Copy(old, event, session)); err != nil {
				t.Fatal(err)
			}
			first, err := consumer.Fetch(1, nats.MaxWait(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if err := first[0].AckSync(); err != nil {
				t.Fatal(err)
			}

			// Restart with the configured move. Only the former subscription remains.
			renames, err := ghrename.Parse("sjawhar/legion=cybermonklabs/legion")
			if err != nil {
				t.Fatal(err)
			}
			subscribers := &mergeStateSubscribers{renames: renames}
			subscribers.set(registry)
			listener := &mergestate.Listener{Bucket: bucket, Subscribers: subscribers, Publisher: client, Now: func() time.Time { return now }}
			reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: &renameMergeGitHub{t: t}, Now: listener.Now,
				NewResolver: func() mergestate.RepositoryResolver {
					return func(context.Context, mergestate.PullRequest) ([]mergestate.PullRequest, error) {
						return []mergestate.PullRequest{current}, nil
					}
				}}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			reader.Pass(t.Context())
			reader.Pass(t.Context())
			now = now.Add(mergestate.ConfirmWait)
			reader.Pass(t.Context())
			for range 2 {
				if err := listener.PublishPending(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
			}
			if more, err := consumer.Fetch(1, nats.MaxWait(100*time.Millisecond)); len(more) != 0 || err != nats.ErrTimeout {
				t.Fatalf("repository move repeated the same head/session receipt: messages=%d err=%v", len(more), err)
			}
		})
	}
}
