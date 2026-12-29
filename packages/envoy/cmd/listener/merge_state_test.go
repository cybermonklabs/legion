package main

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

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

type mergeStateCatalog struct{ owner, repo string }

func (c mergeStateCatalog) ReadInstallations(context.Context) ([]mergestate.Installation, error) {
	return []mergestate.Installation{{ID: 1, AccountLogin: c.owner}}, nil
}

func (c mergeStateCatalog) ReadInstallationRepositoriesByID(context.Context, int64) ([]string, error) {
	return []string{c.owner + "/" + c.repo}, nil
}

type askedGitHub struct{ asked []mergestate.PullRequest }

func (g *askedGitHub) MergeStates(_ context.Context, _ int64, pulls []mergestate.PullRequest) (mergestate.Read, error) {
	g.asked = append(g.asked, pulls...)
	read := mergestate.Read{Answers: map[mergestate.PullRequest]mergestate.Answer{}, Sent: true}
	for _, p := range pulls {
		read.Answers[p] = mergestate.Answer{PullRequest: p, State: "OPEN", Head: "head", Base: "main", Mergeable: mergestate.Mergeable}
	}
	return read, nil
}

// A subscription topic need not spell the repository's owner and name in GitHub's letter case:
// discovery matches a topic to a repository without regard to case, and so must the listener's scan
// and its interest cache's lookup of a record's sessions. A record that a webhook owed a read while
// nobody subscribed, so that its lease ran out, is read once a session subscribes to its topic in
// another case, after one scan and the topic's discovery.
func TestMergeStateTopicInAnotherCaseGetsTheReadAWebhookOwed(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := mergestate.Open(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	bucket := &mergestate.Bound{Client: client}
	canonical := mergestate.PullRequest{Owner: "Acme", Repo: "Site.IO", Number: "1"}
	retained := func(p mergestate.PullRequest) mergestate.Record {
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
	data, err := json.Marshal(mergestate.Record{PullRequest: canonical, Base: "main", OwedSeq: 1, Observed: []string{"ses_before"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Create(mergestate.Key(canonical), data); err != nil {
		t.Fatal(err)
	}
	subs := &mergeStateSubscribers{}
	subs.set(registry)
	now := time.Unix(100, 0)
	listener := &mergestate.Listener{Bucket: bucket, Subscribers: subs, Publisher: client, Now: func() time.Time { return now }}
	body := map[string]any{"action": "synchronize", "repository": map[string]any{"owner": map[string]any{"login": canonical.Owner}, "name": canonical.Repo},
		"pull_request": map[string]any{"state": "open", "number": float64(1), "head": map[string]any{"sha": "head"}, "base": map[string]any{"ref": "main"}}}
	if err := listener.Observe(t.Context(), "pull_request", body); err != nil {
		t.Fatal(err)
	}
	if r := retained(canonical); !r.Owed || r.InterestUntil > now.UnixMilli() {
		t.Fatalf("control: the webhook with no subscriber left %+v, want the record owed a read with a lease that ran out", r)
	}
	const topic = "notifications.github.acme.site_io.pr.1.merge_state"
	if _, err := registry.Upsert(store.Interest{SessionID: "ses_lower", MachineID: "machine-1"}, []string{topic}); err != nil {
		t.Fatalf("subscribe ses_lower: %v", err)
	}
	github := &askedGitHub{}
	reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: github, Installation: oneInstallation, Now: listener.Now,
		NewResolver: func() mergestate.RepositoryResolver {
			return mergestate.NewRepositoryResolver(mergeStateCatalog{owner: canonical.Owner, repo: canonical.Repo})
		}}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	reader.ResolveTopics(t.Context())
	subject, ok := mergestate.NamesPullRequest(topic)
	if !ok {
		t.Fatal("control: the topic names no pull request")
	}
	subject.TopicOnly = true
	if r := retained(subject); !r.Resolved {
		t.Fatalf("control: discovery left the topic record %+v, want it resolved to %s/%s#%s without regard to case", r, canonical.Owner, canonical.Repo, canonical.Number)
	}
	reader.Pass(t.Context())
	reader.Pass(t.Context())
	if !slices.Contains(github.asked, canonical) {
		t.Fatalf("after a scan and discovery GitHub was asked for %v, want %s/%s#%s, which a webhook owed and ses_lower subscribes to as %s",
			github.asked, canonical.Owner, canonical.Repo, canonical.Number, topic)
	}
}
