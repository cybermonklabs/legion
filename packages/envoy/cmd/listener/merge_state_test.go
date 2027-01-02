package main

import (
	"encoding/json"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func followersOf(t *testing.T, subs *mergeStateSubscribers, pulls ...mergestate.PullRequest) mergestate.Followers {
	t.Helper()
	followers, err := subs.Read(t.Context(), pulls...)
	if err != nil {
		t.Fatalf("read who follows %v: %v", pulls, err)
	}
	return followers
}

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
	if _, err := subs.Read(t.Context(), pr6058); err == nil {
		t.Fatal("before the registry is set, a read of the followers answers")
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
	subs.set(registry, nil, slog.Default())
	if got, want := followersOf(t, subs, pr6058).Sessions(pr6058), []string{"ses_kind", "ses_owner"}; !slices.Equal(got, want) {
		t.Fatalf("sessions of #6058 %v, want %v", got, want)
	}
	pr6204 := mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6204"}
	if got := followersOf(t, subs, pr6204).Sessions(pr6204); got != nil {
		t.Fatalf("#6204, which only a monitor covers, has sessions %v", got)
	}
	subscriptions, err := followersOf(t, subs).Subscriptions()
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
	subs.set(registry, nil, slog.Default())
	if got := followersOf(t, subs, p).Sessions(p); !slices.Equal(got, []string{live}) {
		t.Fatalf("sessions of #6058 %v, want only %s", got, live)
	}
	subscriptions, err := followersOf(t, subs).Subscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(subscriptions) != 1 || !slices.Equal(subscriptions[0].Sessions, []string{live}) {
		t.Fatalf("subscriptions %+v, want #6058 with only %s", subscriptions, live)
	}
}
