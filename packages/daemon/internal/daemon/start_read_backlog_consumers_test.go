package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheStartReadWaitsOnTheDaemonsOwnGitHubConsumer(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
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
	t.Cleanup(consumers.Close)
	githubSubject := intake.GitHubRepositoryPrefix(ghrepo.MustParse("acme/widgets")) + ".pr.86.synchronize"
	githubSent, err := js.Publish(ctx, githubSubject, []byte(`{}`))
	if err != nil {
		t.Fatalf("publish a GitHub message: %v", err)
	}
	const unrelated = 200_000
	const unrelatedSubject = "notifications.dispatch.issue.OTHER-1.issue.updated"
	testnats.PublishRepeated(t, ctx, js, unrelatedSubject, []byte(`{}`), unrelated)
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	info, err := stream.Info(ctx, jetstream.WithSubjectFilter(unrelatedSubject))
	if err != nil || info.State.LastSeq-githubSent.Sequence != unrelated || info.State.Subjects[unrelatedSubject] != unrelated {
		t.Fatalf("stream after GitHub sequence %d = %+v, %v, want %d subsequent stored messages on %s", githubSent.Sequence, info, err, unrelated, unrelatedSubject)
	}
	consumer, err := stream.Consumer(ctx, "legion-go-CAPTURE-github")
	if err != nil {
		t.Fatalf("read the GitHub consumer: %v", err)
	}
	other, err := js.Publish(ctx, "notifications.github.acme.widgets.ignored-for-intake", nil)
	if err != nil || other.Sequence != info.State.LastSeq+1 {
		t.Fatalf("publish the newer same-repository subject outside the GitHub filters: %+v, %v", other, err)
	}
	checkWaiting := func(want uint64) {
		t.Helper()
		info, err := consumer.Info(ctx)
		if err != nil || info.NumPending != want || info.NumAckPending != 0 {
			t.Fatalf("the live GitHub consumer = %+v, %v, want %d pending and none unacknowledged", info, err, want)
		}
	}

	watcher := testnats.Connect(t, js.Conn().ConnectedUrl())
	gets, err := watcher.SubscribeSync("$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	probes, err := watcher.SubscribeSync("$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-CAPTURE-github-probe-leader")
	if err != nil {
		t.Fatal(err)
	}
	if err := watcher.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	countRequests := func(sub *nats.Subscription) int {
		for _, conn := range []*nats.Conn{js.Conn(), watcher} {
			if err := conn.FlushWithContext(ctx); err != nil {
				t.Error(err)
				return -1
			}
		}
		count, _, err := sub.Pending()
		if err != nil {
			t.Error(err)
			return -1
		}
		return count
	}
	if _, err := stream.GetMsg(ctx, githubSent.Sequence); err != nil {
		t.Fatalf("send the counter's control GET: %v", err)
	}
	if count := countRequests(gets); count != 1 {
		t.Fatalf("the counter saw %d requests for one control GET", count)
	}
	type firstRead struct {
		gets int
		at   time.Time
		info *jetstream.ConsumerInfo
		err  error
	}
	reads := make(chan firstRead, 1)
	var sawFirst atomic.Bool
	updated := time.Date(2026, 12, 19, 20, 2, 56, 0, time.UTC)
	api := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		if (r.URL.Path == "/repos/acme/widgets/pulls/86" || r.URL.Path == "/repos/acme/widgets/pulls/87") && sawFirst.CompareAndSwap(false, true) {
			at := time.Now()
			info, err := consumer.Info(ctx)
			reads <- firstRead{gets: countRequests(gets), at: at, info: info, err: err}
		}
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
	baseline, probed := 1, 0
	startLogCount := 0
	checkStartRead := func(runtime *workflowRuntime, label string, pending uint64, maxGets, wantProbes int) {
		t.Helper()
		checkWaiting(pending)
		sawFirst.Store(false)
		started := time.Now()
		runtime.readIssuesAtStart(ctx)
		var first firstRead
		select {
		case first = <-reads:
		default:
			t.Fatalf("%s reached no GitHub pull request HTTP read", label)
		}
		after := countRequests(gets)
		if first.gets < baseline || after < first.gets {
			t.Fatalf("%s could not count requests: baseline %d, first read %d, after read %d", label, baseline, first.gets, after)
		}
		t.Logf("%s: %d STREAM.MSG.GET requests before the first GitHub read", label, first.gets-baseline)
		if first.gets-baseline > maxGets {
			t.Errorf("%s: %d STREAM.MSG.GET requests before the first GitHub read, want at most %d", label, first.gets-baseline, maxGets)
		}
		if after-baseline > maxGets {
			t.Errorf("%s: %d STREAM.MSG.GET requests throughout the startup read, want at most %d", label, after-baseline, maxGets)
		}
		baseline = after
		afterProbes := countRequests(probes)
		if got := afterProbes - probed; got != wantProbes {
			t.Errorf("%s: made %d GitHub leader probes, want %d", label, got, wantProbes)
		}
		probed = afterProbes
		if first.err != nil || first.info.NumPending != pending || first.info.NumAckPending != 0 {
			t.Errorf("%s at the first HTTP read: consumer info = %+v, %v, want %d pending and none unacknowledged", label, first.info, first.err, pending)
		}
		starts := loggedMessages(t, logs.String(), "boot_read_started")
		if len(starts) != startLogCount+1 {
			t.Fatalf("%s: got %d start markers, want %d", label, len(starts), startLogCount+1)
		}
		entry := starts[startLogCount]
		startLogCount = len(starts)
		stamp, _ := entry["time"].(string)
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil || at.Before(started) || at.After(first.at) || entry["backlog_caught_up"] != (pending == 0) {
			t.Errorf("%s: start marker %v, %v, want it before the first HTTP read with the caught-up outcome", label, entry, err)
		}
		if elapsed := first.at.Sub(started); elapsed >= 10*time.Second {
			t.Errorf("%s reached the first GitHub read after %s with a %s catch-up opportunity", label, elapsed, runtime.catchUpBound)
		}
		checkWaiting(pending)
	}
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

	checkStartRead(w, "consumer reports pending work", 1, 0, 0)
	if warned := loggedMessages(t, logs.String(), "start read: the GitHub backlog was not caught up; reading anyway"); len(warned) != 1 {
		t.Fatalf("with a GitHub message unacknowledged the start logged %v, want one warning that it reads anyway", warned)
	}
	caughtUp([]bool{false}, "with a GitHub message unacknowledged")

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

	quietPool := isolatedOutboxPool(t)
	seedCapture(t, quietPool, phase.Testing, "testing", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: "test-claim"})
	seedSecondIssue(t, quietPool)
	quiet := readRuntime(quietPool, api.URL, slog.New(slog.NewJSONHandler(logs, nil)))
	quiet.consumers, quiet.catchUpBound, quiet.catchUpEvery = consumers, w.catchUpBound, w.catchUpEvery
	checkStartRead(quiet, "quiet consumer with unrelated messages after its last ack", 0, 1, 1)
	caughtUp([]bool{false, true}, "with the GitHub message acknowledged")
	if warned := loggedMessages(t, logs.String(), "start read: the GitHub backlog was not caught up; reading anyway"); len(warned) != 1 {
		t.Fatalf("after the acknowledgement the starts logged %d warnings, want still the first start's one", len(warned))
	}
}

func TestTheStartReadReusesItsGitHubProbeAfterAcknowledgement(t *testing.T) {
	t.Parallel()
	t.Run("the stream keeps the captured end", func(t *testing.T) {
		testStartReadReusesGitHubProbe(t, false)
	})
	t.Run("a matching event arrives after the cut", func(t *testing.T) {
		testStartReadReusesGitHubProbe(t, true)
	})
}

func testStartReadReusesGitHubProbe(t *testing.T, publishAfterCut bool) {
	t.Helper()
	ctx := testwait.Context(t)
	js := workflowJetStream(t, workflowNATS(t))
	masked := &startupConsumerInfo{JetStream: js}
	repo := ghrepo.MustParse("acme/widgets")
	consumers, err := intake.OpenConsumers(ctx, masked, isolatedOutboxPool(t), intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{repo}, Logger: quietLogger(),
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the startup probe consumer"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the startup probe consumer"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	const streamName = "ENVOY_NOTIFICATIONS"
	const durable = "legion-go-CAPTURE-github"
	matching, err := js.Publish(ctx, intake.GitHubRepositoryPrefix(repo)+".pr.86.synchronize", nil)
	if err != nil {
		t.Fatal(err)
	}
	cut, err := js.Publish(ctx, "notifications.dispatch.issue.OTHER-1.issue.updated", nil)
	if err != nil || cut.Sequence != matching.Sequence+1 {
		t.Fatalf("publish the unrelated suffix: %+v, %v", cut, err)
	}
	consumer, err := js.Consumer(ctx, streamName, durable)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the live GitHub consumer to count the matching event", func() bool {
		info, err := consumer.Info(ctx)
		return err == nil && info.NumPending == 1 && info.NumAckPending == 0
	})
	watcher := testnats.Connect(t, js.Conn().ConnectedUrl())
	probes, err := watcher.SubscribeSync("$JS.API.CONSUMER.CREATE." + streamName + "." + durable + "-probe-leader")
	if err != nil {
		t.Fatal(err)
	}
	if err := watcher.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	polls := 0
	var pendingAfterAck uint64
	masked.consumer = func(read context.Context, stream jetstream.Stream, name string) (jetstream.Consumer, error) {
		if name != durable {
			return stream.Consumer(read, name)
		}
		polls++
		if polls == 1 && publishAfterCut {
			late, err := js.Publish(read, intake.GitHubRepositoryPrefix(repo)+".pr.87.synchronize", nil)
			if err != nil || late.Sequence != cut.Sequence+1 {
				t.Fatalf("publish the GitHub event after the captured cut: %+v, %v", late, err)
			}
			testwait.Eventually(t, "the live consumer to count the post-cut event", func() bool {
				info, err := consumer.Info(read)
				return err == nil && info.NumPending == 2
			})
			pendingAfterAck = 1
		}
		if polls == 2 {
			message, err := consumer.Next(jetstream.FetchContext(read))
			if err != nil {
				t.Fatalf("pull the matching GitHub event: %v", err)
			}
			meta, err := message.Metadata()
			if err != nil || meta.Sequence.Stream != matching.Sequence {
				t.Fatalf("GitHub delivery = %+v, %v, want sequence %d", meta, err, matching.Sequence)
			}
			if err := message.DoubleAck(read); err != nil {
				t.Fatalf("acknowledge the matching GitHub event: %v", err)
			}
		}
		real, err := stream.Consumer(read, name)
		if err != nil {
			return nil, err
		}
		info := *real.CachedInfo()
		switch polls {
		case 1:
			if info.NumPending != 1+pendingAfterAck || info.NumAckPending != 0 || info.Delivered.Stream >= matching.Sequence {
				t.Fatalf("first GitHub poll = %+v, want the matching event pending before delivery", info)
			}
			info.NumPending = 0
			return startupMaskedConsumer{Consumer: real, info: info}, nil
		case 2:
			if info.NumPending != pendingAfterAck || info.NumAckPending != 0 || info.AckFloor.Stream != matching.Sequence || info.Delivered.Stream >= cut.Sequence {
				t.Fatalf("GitHub poll after acknowledgement = %+v, want %d pending after the cut and acknowledgement at %d below the cut %d",
					info, pendingAfterAck, matching.Sequence, cut.Sequence)
			}
		}
		return real, nil
	}
	w := workflowRuntime{consumers: consumers, log: quietLogger(), catchUpBound: 2 * time.Second, catchUpEvery: time.Millisecond}
	caughtUp := w.awaitGitHubBacklog(ctx)
	if err := watcher.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	count, _, err := probes.Pending()
	if err != nil || count != 1 || polls < 2 {
		t.Fatalf("startup made %d leader probe requests in %d polls, %v, want one probe and a poll after acknowledgement", count, polls, err)
	}
	if !caughtUp {
		t.Fatalf("startup did not reuse its leader proof through %d after GitHub acknowledged %d", cut.Sequence, matching.Sequence)
	}
}

type startupConsumerInfo struct {
	jetstream.JetStream
	consumer func(context.Context, jetstream.Stream, string) (jetstream.Consumer, error)
}

func (s *startupConsumerInfo) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := s.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	return startupConsumerInfoStream{Stream: stream, source: s}, nil
}

type startupConsumerInfoStream struct {
	jetstream.Stream
	source *startupConsumerInfo
}

func (s startupConsumerInfoStream) Consumer(ctx context.Context, name string) (jetstream.Consumer, error) {
	if s.source.consumer == nil {
		return s.Stream.Consumer(ctx, name)
	}
	return s.source.consumer(ctx, s.Stream, name)
}

type startupMaskedConsumer struct {
	jetstream.Consumer
	info jetstream.ConsumerInfo
}

func (c startupMaskedConsumer) CachedInfo() *jetstream.ConsumerInfo { return &c.info }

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
			read, err := consumers.GitHubCaughtUp(ctx, int64(ack.Sequence), nil)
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
