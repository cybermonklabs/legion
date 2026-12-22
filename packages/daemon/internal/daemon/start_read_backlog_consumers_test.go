package daemon

import (
	"context"
	"encoding/json"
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
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

func TestAnEditedPullRequestRecordsItsNewBaseInLifecycleOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Testing, "testing")
	if _, err := pool.Exec(ctx, `update pull_requests set base = 'main', mergeability = 'MERGEABLE', merge_state = 'clean' where number = 86`); err != nil {
		t.Fatal(err)
	}
	repo := ghrepo.MustParse("acme/widgets")
	js := workflowJetStream(t, workflowNATS(t))
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{repo}, Logger: quietLogger(),
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the base edit consumer"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the base edit consumer"),
	})
	if err != nil {
		t.Fatal(err)
	}
	w := readRuntime(pool, "", quietLogger())
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- consumers.Run(run, w.handlers...) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	deliver := func(id, base string, at time.Time) {
		t.Helper()
		subject := intake.GitHubRepositoryPrefix(repo) + ".pr.86"
		payload, err := json.Marshal(map[string]string{"kind": "pr", "action": "edited", "number": "86", "repo": repo.String(),
			"head_ref": "legion/CAPTURE-1", "head_repo": repo.String(), "head_sha": "code", "state": "open",
			"base_ref": base, "updated_at": at.Format(time.RFC3339)})
		if err != nil {
			t.Fatal(err)
		}
		envelope, err := json.Marshal(map[string]any{"event_id": id, "source": "github", "source_event_id": id, "topic": subject,
			"dedupe_key": "github." + id, "trace_id": id, "issued_at": time.Now().UnixMilli(), "payload_summary": "pull request edited", "payload": string(payload)})
		if err != nil {
			t.Fatal(err)
		}
		ack, err := js.Publish(ctx, subject, envelope)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the GitHub consumer to acknowledge "+id, func() bool {
			read, err := consumers.GitHubCaughtUp(ctx, int64(ack.Sequence))
			return err == nil && read.CaughtUp
		})
		var invalid int
		if err := pool.QueryRow(ctx, `select count(*) from intake_failures where project = 'CAPTURE'`).Scan(&invalid); err != nil || invalid != 0 {
			t.Fatalf("the consumer could not apply a well-formed event: %d failures, %v", invalid, err)
		}
	}
	latest := captureHeadUpdated.Add(2 * time.Hour)
	deliver("title-edit", "main", latest.Add(-2*time.Minute))
	if row := row86(t, pool); row.MergeState != record.MergeStateClean || row.HeadSHA != "code" {
		t.Fatalf("a title edit changed the head or invalidated its answer: %+v", row)
	}
	deliver("new-base", "release", latest)
	deliver("stale-base", "staging", latest.Add(-time.Minute))
	if row := row86(t, pool); row.Base != "release" || row.HeadSHA != "code" || row.MergeState != record.MergeStateUnread {
		t.Fatalf("after the old edit was replayed, base=%q head=%q merge state=%q; want release, code, unread", row.Base, row.HeadSHA, row.MergeState)
	}
}
