package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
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

func (g *renameMergeGitHub) MergeStates(_ context.Context, owner, repo string, numbers []string) (map[string]mergestate.Answer, error) {
	g.calls++
	if owner != "cybermonklabs" || repo != "legion" {
		g.t.Fatalf("read former or guessed repository %s/%s", owner, repo)
	}
	out := map[string]mergestate.Answer{}
	for _, n := range numbers {
		out[n] = mergestate.Answer{PullRequest: mergestate.PullRequest{Owner: owner, Repo: repo, Number: n}, State: "OPEN", Head: "head", Base: "main", Mergeable: mergestate.Conflicting}
	}
	return out, nil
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
	reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: gh, Now: listener.Now, NewResolver: func() mergestate.RepositoryResolver {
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
	reader.Pass(t.Context())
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

// GitHub spells the current name of a renamed repository as it likes, so the canonical record
// the reader writes may differ in letter case from the subject the listener's scan derives. A
// scan between the first conflicting read and the confirming read must keep the former-name
// subscriber's notice.
//
//nolint:paralleltest // the consumer holds a one-second fetch window.
func TestMergeStateFormerNameNoticeSurvivesAScanBetweenTheReads(t *testing.T) {
	for _, current := range []string{"CyberMonkLabs/Legion", "cybermonklabs/legion"} {
		t.Run(current, func(t *testing.T) {
			client := setupTestNATS(t)
			registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
			if err != nil {
				t.Fatal(err)
			}
			if err := registry.WaitForCacheReady(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := registry.Upsert(store.Interest{SessionID: "ses_scan", MachineID: "machine-1"}, []string{"notifications.github.sjawhar.legion.pr.6058.>"}); err != nil {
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
			start := time.Unix(100, 0)
			now := start
			listener := &mergestate.Listener{Bucket: bucket, Subscribers: subs, Publisher: client, Now: func() time.Time { return now }}
			consumer, err := client.JS().PullSubscribe(contracts.LegacyAgentSubject("ses_scan"), "scan-merge", nats.DeliverNew(), nats.ManualAck())
			if err != nil {
				t.Fatal(err)
			}
			owner, repo, _ := strings.Cut(current, "/")
			canonical := mergestate.PullRequest{Owner: owner, Repo: repo, Number: "6058"}
			gh := &caseMergeGitHub{}
			reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: gh, Now: listener.Now, NewResolver: func() mergestate.RepositoryResolver {
				return func(context.Context, mergestate.PullRequest) ([]mergestate.PullRequest, error) {
					return []mergestate.PullRequest{canonical}, nil
				}
			}}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			reader.Pass(t.Context())
			reader.Pass(t.Context())
			if gh.calls != 1 {
				t.Fatalf("UNKNOWN: the first read did not happen: %d GitHub reads", gh.calls)
			}
			now = start.Add(30 * time.Second)
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			now = start.Add(mergestate.ConfirmWait)
			reader.Pass(t.Context())
			if err := listener.PublishPending(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			if messages, err := consumer.Fetch(1, nats.MaxWait(time.Second)); err != nil || len(messages) == 0 {
				t.Fatalf("the former-name subscriber received no notice after a scan between the reads: %d GitHub reads, %v", gh.calls, err)
			}
		})
	}
}

type caseMergeGitHub struct{ calls int }

func (g *caseMergeGitHub) MergeStates(_ context.Context, owner, repo string, numbers []string) (map[string]mergestate.Answer, error) {
	g.calls++
	out := map[string]mergestate.Answer{}
	for _, n := range numbers {
		out[n] = mergestate.Answer{PullRequest: mergestate.PullRequest{Owner: owner, Repo: repo, Number: n}, State: "OPEN", Head: "head", Base: "main", Mergeable: mergestate.Conflicting}
	}
	return out, nil
}
