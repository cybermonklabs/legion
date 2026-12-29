package main

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/mergestate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestMergeStateSubscribersAreTheSessionsThatNameThePullRequest(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	subs := &mergeStateSubscribers{}
	pr6058 := mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
	if got := subs.Sessions(pr6058); got != nil {
		t.Fatalf("before the registry is set, %s has sessions %v", pr6058.Number, got)
	}
	for session, topics := range map[string][]string{
		"ses_owner":   {"notifications.github.cybermonklabs.legion.pr.6058.>"},
		"ses_kind":    {"notifications.github.cybermonklabs.legion.pr.6058.merge_state"},
		"ses_monitor": {"notifications.github.>", "notifications.github.cybermonklabs.legion.pr.>"},
		"ses_checks":  {"notifications.github.cybermonklabs.legion.pr.6058.checks"},
		"ses_other":   {"notifications.github.cybermonklabs.legion.pr.4206.*"},
	} {
		if _, err := registry.Upsert(store.Interest{SessionID: session, MachineID: "machine-1"}, topics); err != nil {
			t.Fatalf("subscribe %s: %v", session, err)
		}
	}
	subs.set(registry)
	if got, want := subs.Sessions(pr6058), []string{"ses_kind", "ses_owner"}; !slices.Equal(got, want) {
		t.Fatalf("sessions of #6058 %v, want %v", got, want)
	}
	if got := subs.Sessions(mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6204"}); got != nil {
		t.Fatalf("#6204, which only a monitor covers, has sessions %v", got)
	}
	subscriptions, err := subs.Subscriptions()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, s := range subscriptions {
		got[s.Number] = s.Sessions
	}
	if len(got) != 2 || !slices.Equal(got["6058"], []string{"ses_kind", "ses_owner"}) || !slices.Equal(got["4206"], []string{"ses_other"}) {
		t.Fatalf("subscriptions %v, want #6058's two sessions and #4206's one", got)
	}
}

func TestMergeStateSubscribersLeaveOutAStoppedRow(t *testing.T) {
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
	const live, stopped = "ses_live", "ses_stopped"
	if _, err := registry.Upsert(store.Interest{SessionID: live, MachineID: "machine-1"}, []string{mergestate.Topic(p)}); err != nil {
		t.Fatalf("subscribe %s: %v", live, err)
	}
	raw, err := json.Marshal(listenerwire.Interest{SessionID: stopped, Stopped: true, Topics: []string{mergestate.Topic(p)}, UpdatedAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawInterestBucket(t, client).Put(stopped, raw); err != nil {
		t.Fatalf("store the stopped row: %v", err)
	}
	testwait.Eventually(t, "the registry to hold the stopped row", func() bool {
		row, ok := registry.Cached(stopped)
		return ok && row.Stopped
	})
	subs := &mergeStateSubscribers{}
	subs.set(registry)
	if got := subs.Sessions(p); !slices.Equal(got, []string{live}) {
		t.Fatalf("sessions of #6058 %v, want only %s", got, live)
	}
	subscriptions, err := subs.Subscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(subscriptions) != 1 || !slices.Equal(subscriptions[0].Sessions, []string{live}) {
		t.Fatalf("subscriptions %+v, want #6058 with only %s", subscriptions, live)
	}
}
