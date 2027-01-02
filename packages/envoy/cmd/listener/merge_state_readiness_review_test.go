package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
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
	}{
		{"pull_request", true}, {"pull_request", false}, {"push", true}, {"push", false},
		{"restart", false},
	} {
		readyBeforeTrigger := tc.readyBeforeTrigger
		name := tc.event + "/ready-before-trigger"
		if !readyBeforeTrigger {
			name = tc.event + "/trigger-while-opening"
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
			subs.set(registry)
			listener := &mergestate.Listener{Bucket: bucket, Subscribers: subs, Publisher: client, Now: func() time.Time { return now }}
			gate := newMergeStateReadiness(false)
			open := func() {
				gate.open(t.Context(), listener, func(context.Context) error { return nil }, slog.Default())
			}
			start := func() {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				logger := slog.New(slog.NewTextHandler(rereviewReadyLog{cancel: cancel}, nil))
				gate.run(ctx, logger)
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
				open()
			}
			before := retained().OwedSeq
			body := map[string]any{"action": "synchronize", "repository": map[string]any{"owner": map[string]any{"login": "acme"}, "name": "widgets"}, "pull_request": map[string]any{"state": "open", "number": float64(7), "head": map[string]any{"sha": "new-head"}, "base": map[string]any{"ref": "main"}}}
			if tc.event == "push" {
				body["ref"] = "refs/heads/main"
			}
			if tc.event != "restart" {
				if err := gate.Observe(t.Context(), "d-"+tc.event, tc.event, body); err != nil {
					t.Fatalf("webhook before or after readiness: %v", err)
				}
			}
			if err := listener.WorkPushes(t.Context()); err != nil {
				t.Fatalf("work off the pushes noted so far: %v", err)
			}
			if readyBeforeTrigger {
				if after := retained().OwedSeq; after != before+1 {
					t.Fatalf("the ready gate's %s delivery added %d owed reads, want 1: the gate must pass it to the listener", tc.event, after-before)
				}
				if err := gate.Observe(t.Context(), "d-"+tc.event, tc.event, body); err != nil {
					t.Fatalf("the repeated webhook: %v", err)
				}
				if after := retained().OwedSeq; after != before+1 {
					t.Fatalf("the ready gate's %s delivery told twice added %d owed reads, want 1: the gate must pass its GUID to the listener", tc.event, after-before)
				}
			} else {
				if retained().Owed {
					t.Fatal("not-ready adapter unexpectedly recorded the trigger")
				}
				open()
			}
			start()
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
			err := gate.Observe(t.Context(), "", tc.event, body)
			if err != nil {
				t.Fatalf("webhook while the merge-state store is opening: %v", err)
			}
		})
	}
}

func TestAStandbyRefreshesTheDeliveriesItTookBeforeItsStoreOpened(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		delivery bool
		opening  bool
		intake   bool
	}{
		{name: "a delivery answered before the open", delivery: true},
		{name: "a delivery answered while the store opens", delivery: true, opening: true},
		{name: "an intake-mode push refused while the store opens", delivery: true, opening: true, intake: true},
		{name: "no delivery before the open"},
	} {
		t.Run(row.name, func(t *testing.T) {
			client := setupTestNATS(t)
			registry, err := store.Open(t.Context(), client.Connection(), store.WithReplicas(1))
			if err != nil {
				t.Fatal(err)
			}
			if err := registry.WaitForCacheReady(t.Context()); err != nil {
				t.Fatal(err)
			}
			pull := mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
			if _, err := registry.Upsert(store.Interest{SessionID: "s1", MachineID: "m1"}, []string{mergestate.Topic(pull)}); err != nil {
				t.Fatal(err)
			}
			if err := mergestate.Open(t.Context(), client, 1); err != nil {
				t.Fatal(err)
			}
			bucket := &mergestate.Bound{Client: client}
			now := time.Unix(100, 0)
			record := mergestate.Record{
				PullRequest: pull,
				Base:        "main",
				OwedSeq:     1,
				Standing:    &mergestate.Event{Head: "old-head", Base: "main", ConfirmedAt: now.UnixMilli()},
				Told:        []string{"old-head"},
				Reached:     []string{"s1"},
				Delivered:   map[string][]string{"old-head": {"s1"}},
				Observed:    []string{"s1"},
			}
			data, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := bucket.Create(mergestate.Key(pull), data); err != nil {
				t.Fatal(err)
			}
			retained := func() mergestate.Record {
				t.Helper()
				data, _, err := bucket.Get(mergestate.Key(pull))
				if err != nil {
					t.Fatal(err)
				}
				var record mergestate.Record
				if err := json.Unmarshal(data, &record); err != nil {
					t.Fatal(err)
				}
				return record
			}
			subs := &mergeStateSubscribers{}
			subs.set(registry)
			listener := &mergestate.Listener{Bucket: bucket, Subscribers: subs, Publisher: client, Now: func() time.Time { return now }}
			gate := newMergeStateReadiness(row.intake)
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			body := map[string]any{
				"ref": "refs/heads/main",
				"repository": map[string]any{
					"owner": map[string]any{"login": "acme"},
					"name":  "widgets",
				},
			}
			observe := func() {
				t.Helper()
				for range 2 {
					err := gate.Observe(t.Context(), "d-before-open", "push", body)
					if row.intake && err == nil {
						t.Fatal("intake mode accepted a push while the store was opening")
					}
					if !row.intake && err != nil {
						t.Fatalf("answer a push while the store is not open: %v", err)
					}
				}
				if record := retained(); record.Owed || record.OwedSeq != 1 {
					t.Fatalf("a delivery reached the unopened store: %+v", record)
				}
			}
			if row.delivery && !row.opening {
				observe()
			}
			opening := make(chan struct{})
			held, release := newRelease(t)
			go gate.open(t.Context(), listener, func(context.Context) error {
				close(opening)
				select {
				case <-held:
					return nil
				case <-t.Context().Done():
					return t.Context().Err()
				}
			}, logger)
			testwait.Receive(t, "the store open to start", opening)
			if row.opening {
				observe()
			}
			release()
			testwait.Receive(t, "the store open and its refresh to finish without a holder", gate.opened)
			wantSeq := uint64(1)
			if row.delivery {
				wantSeq = 2
			}
			if record := retained(); record.Owed != row.delivery || record.OwedSeq != wantSeq {
				t.Fatalf("the open left owed=%v owed_seq=%d, want owed=%v owed_seq=%d", record.Owed, record.OwedSeq, row.delivery, wantSeq)
			}
			if err := gate.Observe(t.Context(), "d-after-open", "push", body); err != nil {
				t.Fatalf("answer a push after the store opened: %v", err)
			}
			working, stop := context.WithCancel(t.Context())
			worked := gate.startPushes(working, client)
			testwait.Until(t, "a pod that holds no delivery lease to mark the pull request of the push it answered", func() (mergestate.Record, bool) {
				record := retained()
				return record, record.Owed && record.OwedSeq == wantSeq+1
			})
			stop()
			testwait.Receive(t, "the work on pushes to end with its context", worked)
		})
	}
}
