package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/store"
)

type renameMergeGitHub struct {
	t     *testing.T
	calls int
}

func (g *renameMergeGitHub) MergeStates(_ context.Context, _ int64, pulls []mergestate.PullRequest) (mergestate.Read, error) {
	g.calls++
	for _, p := range pulls {
		if p.Owner != "cybermonklabs" || p.Repo != "legion" {
			g.t.Fatalf("read former or guessed repository %s/%s", p.Owner, p.Repo)
		}
	}
	return conflictingRead(pulls, "head"), nil
}

func oneInstallation(context.Context, string, string) (int64, error) { return 1, nil }

func conflictingRead(pulls []mergestate.PullRequest, head string) mergestate.Read {
	read := mergestate.Read{Answers: map[mergestate.PullRequest]mergestate.Answer{}, Sent: true}
	for _, p := range pulls {
		read.Answers[p] = mergestate.Answer{PullRequest: p, State: "OPEN", Head: head, Base: "main", Mergeable: mergestate.Conflicting}
	}
	return read
}

//nolint:paralleltest // formerNameNotice holds a 100 ms consumer.Fetch quiet window for a duplicate receipt.
func TestMergeStateFormerNameSubscriberReceivesExactlyOneCanonicalNotice(t *testing.T) {
	formerNameNotice(t, "cybermonklabs/legion")
}

//nolint:paralleltest // formerNameNotice holds a 100 ms consumer.Fetch quiet window for a duplicate receipt.
func TestMergeStateMixedCaseCurrentNameDeliversToFormerSubscriber(t *testing.T) {
	formerNameNotice(t, "CyberMonkLabs/Legion")
}

func formerNameNotice(t *testing.T, current string) {
	client := setupTestNATS(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	oldTopic := "notifications.github.sjawhar.legion.pr.6058.>"
	if _, err := registry.Upsert(store.Interest{SessionID: "ses_rename", MachineID: "machine-1"}, []string{oldTopic}); err != nil {
		t.Fatal(err)
	}
	renames, err := ghrename.Parse("sjawhar/legion=" + current)
	if err != nil {
		t.Fatal(err)
	}
	subs := &mergeStateSubscribers{renames: renames}
	subs.set(registry, nil, slog.Default())
	if err := mergestate.Open(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	bucket := &mergestate.Bound{Client: client}
	now := time.Unix(100, 0)
	listener := &mergestate.Listener{Bucket: bucket, Subscribers: subs, Publisher: client, Now: func() time.Time { return now }}
	consumer, err := client.JS().PullSubscribe(contracts.LegacyAgentSubject("ses_rename"), "rename-merge", nats.DeliverNew(), nats.ManualAck())
	if err != nil {
		t.Fatal(err)
	}
	gh := &renameMergeGitHub{t: t}
	canonical := mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
	reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: gh, Installation: oneInstallation, Now: listener.Now, NewResolver: func() mergestate.RepositoryResolver {
		return func(_ context.Context, p mergestate.PullRequest) ([]mergestate.PullRequest, error) {
			if p.Owner != "cybermonklabs" || p.Repo != "legion" {
				return nil, fmt.Errorf("catalog has no former repository %s/%s", p.Owner, p.Repo)
			}
			return []mergestate.PullRequest{canonical}, nil
		}
	}}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	reader.ResolveTopics(t.Context())
	reader.Pass(t.Context())
	now = now.Add(mergestate.ConfirmWait)
	reader.Pass(t.Context())
	if err := listener.PublishPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	messages, err := consumer.Fetch(1, nats.MaxWait(time.Second))
	if err != nil {
		t.Fatalf("former-name subscriber received no canonical merge-state notice: %v", err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(messages[0].Data, &envelope); err != nil {
		t.Fatal(err)
	}
	var payload mergestate.Payload
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Repo != "cybermonklabs/legion" || payload.HeadSHA != "head" || gh.calls != 2 {
		t.Fatalf("notice=%+v GitHub reads=%d", payload, gh.calls)
	}
	if err := messages[0].AckSync(); err != nil {
		t.Fatal(err)
	}
	if more, err := consumer.Fetch(1, nats.MaxWait(100*time.Millisecond)); len(more) != 0 || err != nats.ErrTimeout {
		t.Fatalf("notice repeated: messages=%d err=%v", len(more), err)
	}
	if _, err := registry.Upsert(store.Interest{SessionID: "ses_rename", MachineID: "machine-1"}, []string{oldTopic, mergestate.Topic(canonical)}); err != nil {
		t.Fatal(err)
	}
	if got := followersOf(t, subs, canonical).Sessions(canonical); !slices.Equal(got, []string{"ses_rename"}) {
		t.Fatalf("renamed sessions=%v", got)
	}
	subscriptions, err := followersOf(t, subs).Subscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(subscriptions) != 1 || subscriptions[0].Owner != canonical.Owner || !slices.Equal(subscriptions[0].Sessions, []string{"ses_rename"}) {
		t.Fatalf("renamed discoveries=%+v", subscriptions)
	}
}

// A rename alias names its former repository in the letter case it was configured with. A session's
// topic that spells another installed repository, whose name matches the alias's former name only
// without regard to letter case, keeps naming that repository, so discovery finds it.
func TestMergeStateRenameAliasLeavesAnotherRepositoryInAnotherCaseAlone(t *testing.T) {
	client := setupTestNATS(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	topic := "notifications.github.acme.site_io.pr.1.merge_state"
	if _, err := registry.Upsert(store.Interest{SessionID: "ses_site", MachineID: "machine-1"}, []string{topic}); err != nil {
		t.Fatal(err)
	}
	renames, err := ghrename.Parse("Acme/Site.IO=acme/newrepo")
	if err != nil {
		t.Fatal(err)
	}
	subs := &mergeStateSubscribers{renames: renames}
	subs.set(registry, nil, slog.Default())
	subscriptions, err := followersOf(t, subs).Subscriptions()
	if err != nil {
		t.Fatal(err)
	}
	want := mergestate.PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
	if len(subscriptions) != 1 || subscriptions[0].PullRequest != want || !slices.Equal(subscriptions[0].Sessions, []string{"ses_site"}) {
		t.Fatalf("the subscription to %s became %+v, want %+v for ses_site", topic, subscriptions, want)
	}
	renamed := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "1"}
	if got := followersOf(t, subs, renamed).Sessions(renamed); len(got) != 0 {
		t.Fatalf("the renamed repository acme/newrepo#1 found the sessions %v, want none", got)
	}
}
