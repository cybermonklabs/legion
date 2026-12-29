package main

import (
	"context"
	"encoding/json"
	"fmt"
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
	formerNameNotice(t, "cybermonklabs/legion", "notifications.github.sjawhar.legion.pr.6058.>")
}

//nolint:paralleltest // formerNameNotice holds a 100 ms consumer.Fetch quiet window for a duplicate receipt.
func TestMergeStateMixedCaseCurrentNameDeliversToFormerSubscriber(t *testing.T) {
	formerNameNotice(t, "CyberMonkLabs/Legion", "notifications.github.sjawhar.legion.pr.6058.>")
}

// A subscription to the former name in another letter case than the configured rename names the
// same topic, as discovery matches one: the session gets the one canonical notice.
//
//nolint:paralleltest // formerNameNotice holds a 100 ms consumer.Fetch quiet window for a duplicate receipt.
func TestMergeStateFormerNameInAnotherCaseReceivesExactlyOneCanonicalNotice(t *testing.T) {
	formerNameNotice(t, "cybermonklabs/legion", "notifications.github.Sjawhar.Legion.pr.6058.>")
}

func formerNameNotice(t *testing.T, current, oldTopic string) {
	client := setupTestNATS(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Upsert(store.Interest{SessionID: "ses_rename", MachineID: "machine-1"}, []string{oldTopic}); err != nil {
		t.Fatal(err)
	}
	renames, err := ghrename.Parse("sjawhar/legion=" + current)
	if err != nil {
		t.Fatal(err)
	}
	subs := &mergeStateSubscribers{renames: renames}
	subs.set(registry)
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
	if got := subs.Sessions(canonical); !slices.Equal(got, []string{"ses_rename"}) {
		t.Fatalf("renamed sessions=%v", got)
	}
	subscriptions, err := subs.Subscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(subscriptions) != 1 || subscriptions[0].Owner != canonical.Owner || !slices.Equal(subscriptions[0].Sessions, []string{"ses_rename"}) {
		t.Fatalf("renamed discoveries=%+v", subscriptions)
	}
}
