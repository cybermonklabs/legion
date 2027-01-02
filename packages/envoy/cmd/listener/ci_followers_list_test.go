package main

import (
	"context"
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
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/listener/mergenews"
	"github.com/sjawhar/envoy/internal/listener/mergenewstest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

const widgetsJobs = "notifications.github.acme.widgets.ci.workflow_job.completed"

var ciCopyStreams = []natsgo.StreamConfig{
	{Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"}},
	{Name: "ENVOY_CI_RECEIPTS", Subjects: []string{"envoy.ci.receipts.>"}},
}

type ciListRig struct {
	client  *bus.Client
	lists   *store.ListFollowers
	handler http.Handler
}

func newCIListRig(t *testing.T, reading context.Context) ciListRig {
	t.Helper()
	client := parttest.Client(t)
	rig := ciListRig{client: client}
	for _, stream := range ciCopyStreams {
		if _, err := client.JS().AddStream(&stream); err != nil {
			t.Fatal(err)
		}
	}
	renames, err := ghrename.Parse("acme/old-widgets=acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	rig.lists = store.OpenListFollowers(reading, client, clocktest.New(time.Now()), logging.New("test").Slog())
	epoch := testCopyEpoch(t, client.JS())
	rig.handler = webhook.GitHubHandler(parttest.WebhookSecret, "@legion", "", client, nil,
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		webhook.WithCICopies(true, func() int64 { return epoch }, func(context.Context) (int64, error) { return epoch, nil }),
		webhook.WithCISessionFollowers(mergenews.NewFollows(renames, rig.lists, slog.Default()).Followed))
	return rig
}

func (r ciListRig) deliver(job int) <-chan int {
	answered := parttest.StartDelivery(r.handler, parttest.GitHubDelivery("workflow_job", fmt.Sprintf("5b0a6c1e-3f0e-4d53-9a55-%012d", job),
		strings.Replace(parttest.CompletedJob, `"id":51`, fmt.Sprintf(`"id":%d`, job), 1)))
	code := make(chan int, 1)
	go func() { code <- (<-answered).Code }()
	return code
}

func (r ciListRig) requireAnswer(t *testing.T, when string, answered <-chan int, want int, held uint64) {
	t.Helper()
	if code := testwait.Receive(t, "the webhook to answer: "+when, answered); code != want {
		t.Fatalf("%s: the delivery answered HTTP %d, want %d", when, code, want)
	}
	info, err := r.client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: widgetsJobs}, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.State.Subjects[widgetsJobs]; got != held {
		t.Fatalf("%s: the log holds %d references on %s, want %d", when, got, widgetsJobs, held)
	}
}

func (r ciListRig) requireListsRead(t *testing.T) {
	t.Helper()
	if _, err := r.lists.List(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestACIEventIsStoredForASessionThatFollowsItByItsListInTheLog(t *testing.T) {
	t.Parallel()
	rig := newCIListRig(t, t.Context())
	rig.requireListsRead(t)
	rig.requireAnswer(t, "no session follows the topic", rig.deliver(100), http.StatusOK, 0)
	mergenewstest.StoreSessionList(t, rig.client, "ses_a", widgetsJobs)
	rig.requireAnswer(t, "a session follows the topic by its list", rig.deliver(101), http.StatusOK, 1)
	mergenewstest.StoreSessionList(t, rig.client, "ses_a", "notifications.github.acme.old-widgets.ci.>")
	rig.requireListsRead(t)
	rig.requireAnswer(t, "its newest list names the repository's former name alone", rig.deliver(102), http.StatusOK, 2)
}

func TestTheListenerStoresACIEventForASessionWhoseListNamesTheRepositorysFormerName(t *testing.T) {
	t.Parallel()
	client := parttest.OwningClient(t)
	for _, stream := range ciCopyStreams {
		testnats.CreateStreamOn(t, client.Conn, stream)
	}
	listener := startCILaneListener(t, client.Conn.ConnectedUrl(), "ci-list-followers", true,
		ciLaneListenerEnv("ENVOY_GITHUB_CI_COPIES=on", "ENVOY_GITHUB_REPOSITORY_RENAMES=acme/old-widgets=acme/widgets")...)
	deliverUntilUnfollowed(t, listener, client.JS())
	before := len(githubLaneSubjects(t, client.JS()))
	mergenewstest.StoreSessionList(t, client, "ses_a", "notifications.github.acme.old-widgets.ci.>")
	deliverUntilTaken(t, listener, uuid.NewString(), []byte(parttest.CompletedJob))
	want := []string{"notifications.github.acme.widgets.ci.receipt", widgetsJobs, "notifications.github.acme.old-widgets.ci.workflow_job.completed"}
	if got := githubLaneSubjects(t, client.JS())[before:]; !slices.Equal(got, want) {
		t.Fatalf("the log holds the receipt and the references on %v, want %v", got, want)
	}
}

func TestACIEventIsStoredWhileTheListsInTheLogAreNotRead(t *testing.T) {
	t.Parallel()
	neverBegins, stop := context.WithCancel(t.Context())
	stop()
	rig := newCIListRig(t, neverBegins)
	rig.requireAnswer(t, "no session's list is read", rig.deliver(100), http.StatusOK, 1)
}

func testCopyEpoch(t *testing.T, js natsgo.JetStreamContext) int64 {
	t.Helper()
	info, err := js.StreamInfo("ENVOY_CI_COPIES")
	if err != nil {
		t.Fatal(err)
	}
	return bus.StreamEpoch(info.Created)
}
