package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var followedPull = mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}

type mergeStateLists struct {
	client   *bus.Client
	registry *store.Registry
	subs     *mergeStateSubscribers
}

func newMergeStateLists(t *testing.T) *mergeStateLists {
	t.Helper()
	client := setupTestNATS(t)
	addStreamSubject(t, client.JS(), native.SessionListPrefix+">")
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(registry.StopWatch)
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	renames, err := ghrename.Parse("acme/gadgets=acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	return &mergeStateLists{client: client, registry: registry, subs: &mergeStateSubscribers{renames: renames}}
}

func (l *mergeStateLists) readsTheLog(t *testing.T) {
	t.Helper()
	l.subs.set(l.registry, store.OpenListFollowers(t.Context(), l.client, clock.Real(), slog.Default()), slog.Default())
}

func (l *mergeStateLists) cannotReadTheLog(t *testing.T) {
	t.Helper()
	ended, end := context.WithCancel(t.Context())
	end()
	l.subs.set(l.registry, store.OpenListFollowers(ended, l.client, clock.Real(), slog.Default()), slog.Default())
}

func (l *mergeStateLists) followsInTheBucket(t *testing.T, session string, topics ...string) {
	t.Helper()
	if _, err := l.registry.Upsert(store.Interest{SessionID: session, MachineID: "machine-1"}, topics); err != nil {
		t.Fatalf("subscribe %s: %v", session, err)
	}
}

func (l *mergeStateLists) followsInTheLog(t *testing.T, session string, topics ...string) {
	t.Helper()
	scope, err := native.EncodeTokenAnswer(native.TokenAnswer{
		Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}, Owner: "fleet", BindingGeneration: 1,
		OnBehalfOf: "person:fleet@example.com", Member: native.TokenMemberFull,
	})
	if err != nil {
		t.Fatal(err)
	}
	header, body, err := listentry.Encode(listentry.Entry{Write: strings.Repeat("a", 32), Count: 1, List: listentry.List{
		ContextID: strings.Repeat("c", 64), ListID: "list-1", Scope: scope, Topics: topics, TakenOff: map[string][]string{},
	}})
	if err != nil {
		t.Fatalf("encode the list of %s: %v", session, err)
	}
	if _, err := l.client.JS().PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body}, nats.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the list of %s: %v", session, err)
	}
}

func TestMergeStateSubscribersAreTheSessionsOfTheBucketAndOfTheLog(t *testing.T) {
	t.Parallel()
	lists := newMergeStateLists(t)
	lists.followsInTheBucket(t, "ses_bucket", mergestate.Topic(followedPull))
	lists.followsInTheBucket(t, "ses_moving", mergestate.Topic(followedPull))
	lists.followsInTheLog(t, "ses_moving", mergestate.Topic(followedPull))
	lists.followsInTheLog(t, "ses_log", "notifications.github.acme.widgets.pr.7.>")
	lists.followsInTheLog(t, "ses_former_name", "notifications.github.acme.gadgets.pr.7.>")
	lists.followsInTheLog(t, "ses_every_pull", "notifications.github.acme.widgets.>")
	lists.readsTheLog(t)

	want := []string{"ses_bucket", "ses_former_name", "ses_log", "ses_moving"}
	if got := followersOf(t, lists.subs, followedPull).Sessions(followedPull); !reflect.DeepEqual(got, want) {
		t.Errorf("asked for one pull request: its sessions are %v, want %v", got, want)
	}
	every := followersOf(t, lists.subs)
	if got := every.Sessions(followedPull); !reflect.DeepEqual(got, want) {
		t.Errorf("asked for every pull request: the sessions of this one are %v, want %v", got, want)
	}
	discovered := followedPull
	discovered.TopicOnly = true
	got, err := every.Subscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if want := []mergestate.Subscription{{PullRequest: discovered, Sessions: want}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the subscriptions are %+v, want %+v", got, want)
	}
}

func TestAConflictReachesAFollowerInTheLogThatWasNotReadWhenTheConflictWasPublished(t *testing.T) {
	t.Parallel()
	lists := newMergeStateLists(t)
	lists.followsInTheBucket(t, "ses_bucket", mergestate.Topic(followedPull))
	lists.followsInTheLog(t, "ses_log", mergestate.Topic(followedPull))
	lists.cannotReadTheLog(t)

	if err := mergestate.Open(t.Context(), lists.client, 1); err != nil {
		t.Fatal(err)
	}
	bucket := &mergestate.Bound{Client: lists.client}
	confirmed := time.Now()
	record, err := json.Marshal(mergestate.Record{PullRequest: followedPull, Base: "main", OwedSeq: 1,
		Pending: &mergestate.Event{Head: "head", Base: "main", ConfirmedAt: confirmed.UnixMilli()}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Create(mergestate.Key(followedPull), record); err != nil {
		t.Fatal(err)
	}
	listener := &mergestate.Listener{Bucket: bucket, Subscribers: lists.subs, Publisher: lists.client}
	told := func(session string) int {
		t.Helper()
		info, err := lists.client.JS().StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: contracts.LegacyAgentSubject(session)}, nats.Context(testwait.Context(t)))
		if err != nil {
			t.Fatal(err)
		}
		return int(info.State.Subjects[contracts.LegacyAgentSubject(session)])
	}

	if err := listener.PublishPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if bucket, log := told("ses_bucket"), told("ses_log"); bucket != 1 || log != 0 {
		t.Fatalf("with the lists of the log unread, the bucket's session got %d copies and the log's %d, want 1 and 0", bucket, log)
	}
	lists.readsTheLog(t)
	for range 2 {
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
	}
	if bucket, log := told("ses_bucket"), told("ses_log"); bucket != 1 || log != 1 {
		t.Fatalf("once the lists are read, the bucket's session has %d copies and the log's %d, want 1 of each", bucket, log)
	}
}
