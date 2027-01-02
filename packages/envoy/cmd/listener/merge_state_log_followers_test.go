package main

import (
	"context"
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

func (l *mergeStateLists) whole(t *testing.T, pulls ...mergestate.PullRequest) mergestate.Followers {
	t.Helper()
	var followers mergestate.Followers
	testwait.Eventually(t, "the lists of the log to be read", func() bool {
		followers = followersOf(t, l.subs, pulls...)
		return followers.Whole()
	})
	return followers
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
	if got := lists.whole(t, followedPull).Sessions(followedPull); !reflect.DeepEqual(got, want) {
		t.Errorf("asked for one pull request: its sessions are %v, want %v", got, want)
	}
	every := lists.whole(t)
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
	pull := mergestate.PullRequest{Owner: "Acme", Repo: "Widgets", Number: "7"}
	lists.followsInTheBucket(t, "ses_bucket", mergestate.Topic(pull))
	lists.followsInTheLog(t, "ses_log", mergestate.Topic(pull))
	lists.followsInTheLog(t, "ses_former_name", "notifications.github.acme.gadgets.pr.7.>")
	lists.followsInTheLog(t, "ses_other_case", mergestate.Topic(followedPull))
	lists.cannotReadTheLog(t)

	if err := mergestate.Open(t.Context(), lists.client, 1); err != nil {
		t.Fatal(err)
	}
	bucket := &mergestate.Bound{Client: lists.client}
	confirmed := time.Now()
	record := mergestate.Record{PullRequest: pull}
	record.Owe("main")
	conflict := mergestate.Answer{PullRequest: pull, State: "OPEN", Head: "head", Base: "main", Mergeable: mergestate.Conflicting, Seq: record.OwedSeq}
	record.Apply(conflict, confirmed.Add(-mergestate.ConfirmWait))
	if !record.Apply(conflict, confirmed) {
		t.Fatalf("control: the second answer left %+v, want a confirmed conflict", record)
	}
	if _, err := bucket.Create(mergestate.Key(pull), mustJSON(t, record)); err != nil {
		t.Fatal(err)
	}
	listener := &mergestate.Listener{Bucket: bucket, Subscribers: lists.subs, Publisher: lists.client}
	sessions := []string{"ses_bucket", "ses_log", "ses_former_name", "ses_other_case"}
	told := func() map[string]uint64 {
		t.Helper()
		copies := map[string]uint64{}
		for _, session := range sessions {
			subject := contracts.LegacyAgentSubject(session)
			info, err := lists.client.JS().StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: subject}, nats.Context(testwait.Context(t)))
			if err != nil {
				t.Fatal(err)
			}
			copies[session] = info.State.Subjects[subject]
		}
		return copies
	}

	if err := listener.PublishPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	want := map[string]uint64{"ses_bucket": 1, "ses_log": 0, "ses_former_name": 0, "ses_other_case": 0}
	if got := told(); !reflect.DeepEqual(got, want) {
		t.Fatalf("with the lists of the log unread, the copies are %v, want %v", got, want)
	}
	lists.readsTheLog(t)
	lists.whole(t)
	want["ses_log"], want["ses_former_name"] = 1, 1
	testwait.Eventually(t, "a scan that reads the lists to copy the conflict", func() bool {
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		return told()["ses_log"] > 0
	})
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if got := told(); !reflect.DeepEqual(got, want) {
		t.Fatalf("once the lists are read, the copies are %v, want %v", got, want)
	}
}
