package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/store"
)

type rereviewReadyGitHub struct{ calls int }

func (g *rereviewReadyGitHub) MergeStates(_ context.Context, _ int64, pulls []mergestate.PullRequest) (mergestate.Read, error) {
	g.calls++
	return conflictingRead(pulls, "new-head"), nil
}

type rereviewReadyLog struct{ cancel context.CancelFunc }

func (l rereviewReadyLog) Write(p []byte) (int, error) {
	l.cancel()
	return len(p), nil
}

func TestRereviewReadinessGapMustRefreshStanding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		event              string
		readyBeforeTrigger bool
		cold               bool
	}{
		{"pull_request", true, false}, {"pull_request", false, false}, {"push", true, false}, {"push", false, false},
		{"restart", false, false}, {"push", false, true}, {"restart", false, true},
	} {
		readyBeforeTrigger := tc.readyBeforeTrigger
		name := tc.event + "/ready-before-trigger"
		if !readyBeforeTrigger {
			name = tc.event + "/trigger-while-opening"
		}
		if tc.cold {
			// The interest cache's warm-up timed out: the start refresh sees no session, and the
			// cache fills before the first scan.
			name += "/cold-cache"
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
			p := mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
			if _, err := registry.Upsert(store.Interest{SessionID: "s1", MachineID: "m1"}, []string{mergestate.Topic(p)}); err != nil {
				t.Fatal(err)
			}
			if err := mergestate.Open(t.Context(), client, 1); err != nil {
				t.Fatal(err)
			}
			bucket := &mergestate.Bound{Client: client}
			now := time.Unix(100, 0)
			standing := &mergestate.Event{Head: "old-head", Base: "main", ConfirmedAt: now.UnixMilli()}
			r := mergestate.Record{PullRequest: p, Base: "main", OwedSeq: 1, Standing: standing, Told: []string{"old-head"}, Reached: []string{"s1"}, Delivered: map[string][]string{"old-head": {"s1"}}, Observed: []string{"s1"}}
			data, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := bucket.Create(mergestate.Key(p), data); err != nil {
				t.Fatal(err)
			}
			subs := &mergeStateSubscribers{}
			if !tc.cold {
				subs.set(registry)
			}
			listener := &mergestate.Listener{Bucket: bucket, Subscribers: subs, Publisher: client, Now: func() time.Time { return now }}
			gate := &mergeStateReadiness{}
			start := func() {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				logger := slog.New(slog.NewTextHandler(rereviewReadyLog{cancel: cancel}, nil))
				gate.run(ctx, listener, func(context.Context) error { return nil }, logger)
			}
			retained := func() mergestate.Record {
				t.Helper()
				data, _, err := bucket.Get(mergestate.Key(p))
				if err != nil {
					t.Fatal(err)
				}
				var r mergestate.Record
				if err := json.Unmarshal(data, &r); err != nil {
					t.Fatal(err)
				}
				return r
			}
			if readyBeforeTrigger {
				start()
			}
			before := retained().OwedSeq
			body := map[string]any{"action": "synchronize", "repository": map[string]any{"owner": map[string]any{"login": "acme"}, "name": "widgets"}, "pull_request": map[string]any{"state": "open", "number": float64(7), "head": map[string]any{"sha": "new-head"}, "base": map[string]any{"ref": "main"}}}
			if tc.event == "push" {
				body["ref"] = "refs/heads/main"
			}
			if tc.event != "restart" {
				if err := gate.Observe(t.Context(), tc.event, body); err != nil {
					t.Fatalf("webhook before or after readiness: %v", err)
				}
			}
			if readyBeforeTrigger {
				if after := retained().OwedSeq; after != before+1 {
					t.Fatalf("the ready gate's %s delivery added %d owed reads, want 1: the gate must pass it to the listener", tc.event, after-before)
				}
			} else {
				if retained().Owed {
					t.Fatal("not-ready adapter unexpectedly recorded the trigger")
				}
				start()
			}
			if tc.cold {
				subs.set(registry)
			}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			github := &rereviewReadyGitHub{}
			reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: github, Installation: oneInstallation, Now: listener.Now, NewResolver: func() mergestate.RepositoryResolver {
				return func(context.Context, mergestate.PullRequest) ([]mergestate.PullRequest, error) {
					return []mergestate.PullRequest{p}, nil
				}
			}}
			reader.ResolveTopics(t.Context())
			reader.Pass(t.Context())
			now = now.Add(mergestate.ConfirmWait)
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			reader.Pass(t.Context())
			if github.calls != 2 {
				t.Fatalf("recovery made %d GitHub reads, want two reads of new-head; retained standing old-head blocked catch-up", github.calls)
			}
			if standing := retained().Standing; standing == nil || standing.Head != "new-head" {
				t.Fatalf("recovery left the standing conflict %+v, want new-head confirmed", standing)
			}
		})
	}
}

func TestMergeStateNotReadyKeepsWebhooksServing(t *testing.T) {
	t.Parallel()
	gate := &mergeStateReadiness{}
	for _, tc := range []struct {
		name, event, action, ref string
	}{
		{"comment", "issue_comment", "created", ""},
		{"label", "pull_request", "labeled", ""},
		{"title edit", "pull_request", "edited", ""},
		{"tag push", "push", "", "refs/tags/v1"},
		{"head push", "pull_request", "synchronize", ""},
		{"base push", "push", "", "refs/heads/main"},
		{"close", "pull_request", "closed", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"action": tc.action, "ref": tc.ref, "repository": map[string]any{"owner": map[string]any{"login": "acme"}, "name": "widgets"}, "pull_request": map[string]any{"state": "open", "number": float64(7)}}
			err := gate.Observe(t.Context(), tc.event, body)
			if err != nil {
				t.Fatalf("webhook while the merge-state store is opening: %v", err)
			}
		})
	}
}
