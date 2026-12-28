package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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

// TestMergeStateSubscribersMatchAPullRequestInAnyLetterCase: GitHub matches owner and repository
// names without letter case, so a session subscribed to a pull request's topic in one spelling is a
// session of the pull request in every spelling: directly, as cybermonklabs/legion for GitHub's
// CyberMonkLabs/Legion and the reverse, and through a former name whose configured rename spells it
// in another letter case, whose subscription then names the current repository. A topic of another
// number or another repository is not.
func TestMergeStateSubscribersMatchAPullRequestInAnyLetterCase(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	for session, topic := range map[string]string{
		"ses_lower":  "notifications.github.cybermonklabs.legion.pr.6058.>",
		"ses_mixed":  "notifications.github.CyberMonkLabs.Legion.pr.6058.merge_state",
		"ses_former": "notifications.github.sjawhar.legion.pr.6058.>",
		"ses_number": "notifications.github.cybermonklabs.legion.pr.6204.>",
		"ses_repo":   "notifications.github.cybermonklabs.legion2.pr.6058.>",
	} {
		if _, err := registry.Upsert(store.Interest{SessionID: session, MachineID: "machine-1"}, []string{topic}); err != nil {
			t.Fatalf("subscribe %s: %v", session, err)
		}
	}
	renames, err := ghrename.Parse("SJawhar/Legion=CyberMonkLabs/Legion")
	if err != nil {
		t.Fatal(err)
	}
	subs := &mergeStateSubscribers{renames: renames}
	subs.set(registry)
	want := []string{"ses_former", "ses_lower", "ses_mixed"}
	for _, p := range []mergestate.PullRequest{
		{Owner: "CyberMonkLabs", Repo: "Legion", Number: "6058"},
		{Owner: "cybermonklabs", Repo: "legion", Number: "6058"},
	} {
		if got := subs.Sessions(p); !slices.Equal(got, want) {
			t.Fatalf("sessions of %s/%s#%s %v, want %v", p.Owner, p.Repo, p.Number, got, want)
		}
	}
	subscriptions, err := subs.Subscriptions()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range subscriptions {
		if strings.EqualFold(s.Owner, "sjawhar") {
			t.Fatalf("subscription %s/%s#%s %v keeps the former name the rename SJawhar/Legion=CyberMonkLabs/Legion spells in another letter case; want it under cybermonklabs/legion",
				s.Owner, s.Repo, s.Number, s.Sessions)
		}
	}
}

// TestMergeStateSubscribersFoldOnceAScan: the lookup without letter case costs one registry listing
// a scan, not one a call. Subscriptions, which the listener's scan calls first, indexes the live
// rows' pull requests without letter case, and Sessions reads that index and confirms each
// candidate against its cached row. So a row in GitHub's spelling is a session of the pull request
// in any spelling; a row that stops after the scan is no session at once; and a row in another
// letter case that subscribes after the scan is a session from the next scan on.
func TestMergeStateSubscribersFoldOnceAScan(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	const topic = "notifications.github.CyberMonkLabs.Legion.pr.6058.merge_state"
	p := mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
	if _, err := registry.Upsert(store.Interest{SessionID: "ses_mixed", MachineID: "machine-1"}, []string{topic}); err != nil {
		t.Fatalf("subscribe ses_mixed: %v", err)
	}
	subs := &mergeStateSubscribers{}
	subs.set(registry)
	if _, err := subs.Subscriptions(); err != nil {
		t.Fatal(err)
	}
	if got := subs.Sessions(p); !slices.Equal(got, []string{"ses_mixed"}) {
		t.Fatalf("sessions of %s/%s#%s %v, want ses_mixed, subscribed as CyberMonkLabs/Legion", p.Owner, p.Repo, p.Number, got)
	}
	raw, err := json.Marshal(listenerwire.Interest{SessionID: "ses_mixed", Stopped: true, Topics: []string{topic}, UpdatedAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawInterestBucket(t, client).Put("ses_mixed", raw); err != nil {
		t.Fatalf("stop ses_mixed: %v", err)
	}
	testwait.Eventually(t, "the registry to hold the stopped row", func() bool {
		row, ok := registry.Cached("ses_mixed")
		return ok && row.Stopped
	})
	if got := subs.Sessions(p); got != nil {
		t.Fatalf("after ses_mixed stopped, sessions of %s/%s#%s %v; want none: the scan's index names a candidate, the live row decides", p.Owner, p.Repo, p.Number, got)
	}
	if _, err := registry.Upsert(store.Interest{SessionID: "ses_late", MachineID: "machine-1"}, []string{topic}); err != nil {
		t.Fatalf("subscribe ses_late: %v", err)
	}
	testwait.Eventually(t, "the registry to hold ses_late", func() bool {
		_, ok := registry.Cached("ses_late")
		return ok
	})
	if got := subs.Sessions(p); got != nil {
		t.Fatalf("between scans, sessions of %s/%s#%s %v; want none yet: Sessions listed the registry itself, where the scan's index answers", p.Owner, p.Repo, p.Number, got)
	}
	if _, err := subs.Subscriptions(); err != nil {
		t.Fatal(err)
	}
	if got := subs.Sessions(p); !slices.Equal(got, []string{"ses_late"}) {
		t.Fatalf("after the next scan, sessions of %s/%s#%s %v, want ses_late", p.Owner, p.Repo, p.Number, got)
	}
}
