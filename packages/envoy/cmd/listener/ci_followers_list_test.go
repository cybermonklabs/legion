package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const widgetsJobs = "notifications.github.acme.widgets.ci.workflow_job.completed"

var ciCopyStreams = []natsgo.StreamConfig{
	{Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"}},
	{Name: "ENVOY_CI_RECEIPTS", Subjects: []string{"envoy.ci.receipts.>"}},
}

type ciListRig struct {
	listLane
	js      natsgo.JetStreamContext
	clock   *clocktest.Fake
	lists   *store.ListFollowers
	handler http.Handler
	rights  json.RawMessage
}

func newCIListRig(t *testing.T, reading context.Context) ciListRig {
	t.Helper()
	client := setupPublishTestClient(t)
	registry := newListenerDeliveryHarnessOn(t, client).registry
	rig := ciListRig{listLane: listLane{client: client}, js: client.JS(), clock: clocktest.New(time.Now())}
	rig.rights, _ = listRights(t, adasToken)
	addStreamSubject(t, rig.js, native.SessionListPrefix+">")
	for _, stream := range ciCopyStreams {
		if _, err := rig.js.AddStream(&stream); err != nil {
			t.Fatal(err)
		}
	}
	renames, err := ghrename.Parse("acme/old-widgets=acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	rig.lists = store.OpenListFollowers(reading, client, rig.clock, logging.New("test").Slog())
	epoch := testCopyEpoch(t, rig.js)
	rig.handler = webhook.GitHubHandler(webhookSecret, "@legion", "", client, nil,
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		webhook.WithCICopies(true, func() int64 { return epoch }, func(context.Context) (int64, error) { return epoch, nil }),
		webhook.WithCISessionFollowers(ciFollowed(registry, rig.lists, renames)))
	return rig
}

func (r ciListRig) following(topic string) listentry.List {
	list := ownList(r.rights)
	list.Topics = []string{topic}
	return list
}

func (r ciListRig) deliver(job int) <-chan int {
	answered := startWebhookDelivery(r.handler, githubDelivery("workflow_job", fmt.Sprintf("5b0a6c1e-3f0e-4d53-9a55-%012d", job),
		strings.Replace(copyEpochJob, `"id":51`, fmt.Sprintf(`"id":%d`, job), 1)))
	code := make(chan int, 1)
	go func() { code <- (<-answered).Code }()
	return code
}

func (r ciListRig) requireAnswer(t *testing.T, when string, answered <-chan int, want int, held uint64) {
	t.Helper()
	if code := testwait.Receive(t, "the webhook to answer: "+when, answered); code != want {
		t.Fatalf("%s: the delivery answered HTTP %d, want %d", when, code, want)
	}
	info, err := r.js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: widgetsJobs}, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.State.Subjects[widgetsJobs]; got != held {
		t.Fatalf("%s: the log holds %d references on %s, want %d", when, got, widgetsJobs, held)
	}
}

func TestACIEventIsStoredForASessionThatFollowsItByItsListInTheLog(t *testing.T) {
	t.Parallel()
	rig := newCIListRig(t, t.Context())
	rig.requireAnswer(t, "no session follows the topic", rig.deliver(100), http.StatusOK, 0)
	rig.stores(t, "ses_a", rig.following(widgetsJobs))
	rig.requireAnswer(t, "a session follows the topic by its list", rig.deliver(101), http.StatusOK, 1)
	rig.stores(t, "ses_a", rig.following("notifications.github.acme.old-widgets.ci.>"))
	if _, err := rig.lists.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	rig.requireAnswer(t, "its newest list names the repository's former name alone", rig.deliver(102), http.StatusOK, 2)
}

func TestTheListenerStoresACIEventForASessionWhoseListNamesTheRepositorysFormerName(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	addStreamSubject(t, client.JS(), native.SessionListPrefix+">")
	for _, stream := range ciCopyStreams {
		testnats.CreateStreamOn(t, client.Conn, stream)
	}
	listener := startCILaneListener(t, client.Conn.ConnectedUrl(), "ci-list-followers", true,
		ciLaneListenerEnv("ENVOY_GITHUB_CI_COPIES=on", "ENVOY_GITHUB_REPOSITORY_RENAMES=acme/old-widgets=acme/widgets")...)
	rights, _ := listRights(t, adasToken)
	list := ownList(rights)
	list.Topics = []string{"notifications.github.acme.old-widgets.ci.>"}
	listLane{client: client}.stores(t, "ses_a", list)
	requireDelivered(t, listener, "workflow_job", uuid.NewString(), []byte(copyEpochJob))
	want := []string{"notifications.github.acme.widgets.ci.receipt", widgetsJobs, "notifications.github.acme.old-widgets.ci.workflow_job.completed"}
	if got := githubLaneSubjects(t, client.JS()); !slices.Equal(got, want) {
		t.Fatalf("the log holds the receipt and the references on %v, want %v", got, want)
	}
}

func TestACIEventIsRefusedUntilTheListsInTheLogAreRead(t *testing.T) {
	t.Parallel()
	neverBegins, stop := context.WithCancel(t.Context())
	stop()
	rig := newCIListRig(t, neverBegins)
	rig.stores(t, "ses_a", rig.following(widgetsJobs))
	answered := rig.deliver(100)
	rig.clock.AwaitArmedAt(t, "the bound of the wait for the lists", rig.clock.Now().Add(time.Second))
	rig.clock.Advance(time.Second)
	rig.requireAnswer(t, "a session's list is not read", answered, http.StatusServiceUnavailable, 0)
}

func TestAListenerReadsTheListsInTheLogWhereItReceivesGitHubsWebhook(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry := newListenerDeliveryHarnessOn(t, client).registry
	for _, row := range []struct {
		name                          string
		githubWebhook, besideDispatch bool
		reads, said                   bool
	}{
		{name: "no GitHub webhook"},
		{name: "GitHub's webhook", githubWebhook: true, reads: true},
		{name: "GitHub's webhook beside Dispatch", githubWebhook: true, besideDispatch: true, said: true},
		{name: "beside Dispatch without a webhook", besideDispatch: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			lists := openListFollowers(t.Context(), client, row.githubWebhook, row.besideDispatch, slog.New(slog.NewTextHandler(&logs, nil)))
			if (lists != nil) != row.reads {
				t.Fatalf("the listener reads the lists: %t, want %t", lists != nil, row.reads)
			}
			testwait.Until(t, "the answer that nobody follows the topic", func() (error, bool) {
				followed, err := ciFollowed(registry, lists, ghrename.Renames{})(t.Context(), widgetsJobs)
				if followed {
					t.Fatal("a session follows the topic, and none was stored")
				}
				return err, err == nil
			})
			if said := strings.Contains(logs.String(), bus.NoSessionConsumerGrantEnvVar); said != row.said {
				t.Fatalf("the listener says that it may not read the lists: %t, want %t:\n%s", said, row.said, &logs)
			}
		})
	}
}
