package daemon

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A daemon's start read waits on its own intake consumers, not on a stand-in: with a GitHub
// message stored on the notification stream and not yet acknowledged by the GitHub consumer, the
// start reads only once its bound passes, says so, and its summary says backlog_caught_up false.
// Once the consumer has acknowledged the message, the next start finds the backlog caught up at
// once and says backlog_caught_up true.
func TestTheStartReadWaitsOnTheDaemonsOwnGitHubConsumer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Testing, "testing", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: "test-claim"})
	seedSecondIssue(t, pool)
	js := workflowJetStream(t, workflowNATS(t))
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")},
		AckWait: time.Hour, NakDelay: time.Millisecond, Logger: quietLogger(),
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the start read's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the start read's consumers"),
		ReadDispatchLog:          dispatchtest.NoStoredEventLogReader(t, "the start read's consumers"),
		RepairGitHub:             githubtest.NoCoverageRepair(t, "the start read's consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	if _, err := js.Publish(ctx, intake.GitHubRepositoryPrefix(ghrepo.MustParse("acme/widgets"))+".pr.86.synchronize", []byte(`{}`)); err != nil {
		t.Fatalf("publish a GitHub message: %v", err)
	}
	updated := time.Date(2026, 12, 19, 20, 2, 56, 0, time.UTC)
	api := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls/86":
			w.Write([]byte(currentAnswer.json(86, "CAPTURE-1", updated)))
		case "/repos/acme/widgets/pulls/87":
			w.Write([]byte(currentAnswer.json(87, "CAPTURE-2", updated)))
		default:
			http.NotFound(w, r)
		}
	}})
	logs := &syncBuffer{}
	w := readRuntime(pool, api.URL, slog.New(slog.NewJSONHandler(logs, nil)))
	w.consumers, w.catchUpBound, w.catchUpEvery = consumers, 300*time.Millisecond, 10*time.Millisecond
	caughtUp := func(want []bool, when string) {
		t.Helper()
		var got []bool
		for _, line := range loggedMessages(t, logs.String(), "boot_read_summary") {
			caught, ok := line["backlog_caught_up"].(bool)
			if !ok {
				t.Fatalf("%s a start's summary %v carries no boolean backlog_caught_up", when, line)
			}
			got = append(got, caught)
		}
		if len(got) != len(want) {
			t.Fatalf("%s the starts logged %d summaries, want %d", when, len(got), len(want))
		}
		for at := range want {
			if got[at] != want[at] {
				t.Fatalf("%s the starts' summaries say backlog_caught_up %v, want %v", when, got, want)
			}
		}
	}

	w.readIssuesAtStart(ctx)
	if warned := loggedMessages(t, logs.String(), "start read: the GitHub backlog was not caught up; reading anyway"); len(warned) != 1 {
		t.Fatalf("with a GitHub message unacknowledged the start logged %v, want one warning that it reads anyway", warned)
	}
	caughtUp([]bool{false}, "with a GitHub message unacknowledged")

	consumer, err := js.Consumer(ctx, "ENVOY_NOTIFICATIONS", "legion-go-CAPTURE-github")
	if err != nil {
		t.Fatalf("read the GitHub consumer: %v", err)
	}
	batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(10*time.Second))
	if err != nil {
		t.Fatalf("fetch the GitHub message: %v", err)
	}
	acked := 0
	for message := range batch.Messages() {
		if err := message.DoubleAck(ctx); err != nil {
			t.Fatalf("acknowledge the GitHub message: %v", err)
		}
		acked++
	}
	if acked != 1 {
		t.Fatalf("UNKNOWN: the GitHub consumer delivered %d messages, want the one published: the case's premise", acked)
	}

	w.readIssuesAtStart(ctx)
	caughtUp([]bool{false, true}, "with the GitHub message acknowledged")
	if warned := loggedMessages(t, logs.String(), "start read: the GitHub backlog was not caught up; reading anyway"); len(warned) != 1 {
		t.Fatalf("after the acknowledgement the starts logged %d warnings, want still the first start's one", len(warned))
	}
}
