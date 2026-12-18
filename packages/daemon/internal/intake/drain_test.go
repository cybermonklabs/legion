package intake_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	drainProject = "LEGION"
	drainRepo    = "acme/widgets"
	// drainRunning is the slotted roots the project runs, each with a live child, and the cap: the
	// Legion issues' trees and two more, so the store holds running trees that no event names.
	drainRunning = drainLegionIssues + 2
	// drainRecords is every issue record the project keeps; the ones beyond the running trees are
	// done, finished trees of a root and drainDoneChildren children each: two of them.
	drainRecords      = 2*drainRunning + 2*(1+drainDoneChildren)
	drainDoneChildren = 4
	// drainLegionIssues each get drainLegionSteps events: opened, two pushes, the checks of the
	// last head and an approval of it. Two, whose events alternate on the stream (drainBacklog), so
	// each event must reach its own issue's pull request and not the one an event last named.
	drainLegionIssues = 2
	drainLegionSteps  = 5
	drainLegion       = drainLegionIssues * drainLegionSteps
	// drainStride is the events of other pull requests and workflows that wait on the stream before
	// each Legion event: one of each kind drainBacklog cycles through, which are five.
	drainStride = 5
	// drainOthers is the events of pull requests and workflows that are not Legion's.
	drainOthers = drainLegion * drainStride
	// drainKept is the events of other pull requests the daemon keeps, each in a transaction of its
	// own that calls no handler's Apply: of each stride, the review and the checks settlement
	// (drainBacklog).
	drainKept = drainOthers * 2 / drainStride
	// lagMessage is the message of lagWatch's warn line (consume.go), word for word: a consumer
	// reached a message more than consumerLagWarn after its publish. The row leaves out a warn line
	// only when its message is this one and its fields are lagFields (isLagLine), so a line that
	// differs in either, a changed wording among them, fails the row.
	lagMessage = "intake: a durable consumer is behind its stream; every event it has not reached yet waits for it"
)

// lagFields are the fields of lagWatch's warn line beside slog's own time, level and msg, in order.
var lagFields = []string{"behindSeconds", "consumer", "delivered", "pending", "published_at", "stream_seq", "subject"}

func drainRoot(i int) string  { return fmt.Sprintf("LEGION-%d", 1000+i) }
func drainChild(i int) string { return fmt.Sprintf("LEGION-%d", 2000+i) }

// drainRepositories records an issue on acme/widgets at main, as the daemon would once GitHub
// answers for it; a repository nothing has read GitHub for is answered as unread.
type drainRepositories struct{}

func (drainRepositories) ResolveRepository(resolved string) (workflow.Resolution, error) {
	if resolved == drainRepo {
		return workflow.Resolution{Repo: drainRepo, DefaultBranch: "main", GitHubRepo: drainRepo}, nil
	}
	return workflow.Resolution{Refusal: "GitHub has not been read for " + resolved + " yet", Unread: true}, nil
}

// transactions counts the read-write transactions a pool's connections begin. A read-only
// transaction, which every read outside a fact runs in (store.TransactWith), is not counted: it
// takes no fact lock and writes nothing. Each durable's periodic checkpoint
// (record.PutIntakeCheckpoint) is a read-write transaction of its own, written every
// CheckpointEvery whatever the messages are, so it is counted apart (checkpoints) and taken off
// the messages' count (perMessage).
type transactions struct{ begun, checkpoints atomic.Int64 }

func (c *transactions) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sql := strings.ToLower(strings.TrimSpace(data.SQL))
	if strings.HasPrefix(sql, "begin") && !strings.Contains(sql, "read only") {
		c.begun.Add(1)
	}
	if strings.HasPrefix(sql, "update intake_epochs set checkpoint_seq") {
		c.checkpoints.Add(1)
	}
	return ctx
}

// perMessage is the read-write transactions begun but the checkpoints'.
func (c *transactions) perMessage() int64 { return c.begun.Load() - c.checkpoints.Load() }

func (c *transactions) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// warnings keeps every log line at warn or above the consumer and the handlers write, one JSON
// object a line, so the row reads each line's message and fields as slog wrote them.
type warnings = testlog.Buffer

// A repository Legion works in carries far more GitHub events than Legion's own pull requests:
// other pull requests opened and pushed to, their reviews and CI settlements, and every workflow
// its CI runs. Every event waits behind the ones before it on the GitHub consumer, so a backlog of
// other pull requests' events holds Legion's own back for as long as the consumer takes over them.
// Here a project runs drainRunning trees and keeps finished records beside them, and each Legion
// event waits on the stream behind one event of each kind that is not Legion's. The daemon's
// consumer, with the handlers the daemon runs, drains them: every Legion event is applied, every
// review and checks settlement of another pull request is kept in a transaction that calls no
// handler's Apply, and every other event is acknowledged with no read-write transaction. The
// backlog is the size those checks need, every kind of event before every Legion event, and no
// larger: how long a larger one takes to drain is a measurement, which a pass or a failure here
// would not make. The drain's time is logged.
func TestABacklogOfOtherPullRequestsDrainsAndAppliesEveryLegionEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// requests bounds the row's own NATS requests (publishes, consumer info) by the row's deadline,
	// the test binary's deadline less 30 s (testwait.Remaining), in place of the five seconds the
	// client gives a request whose context has no deadline (nats.go's defaultAPITimeout), so a NATS
	// server the machine holds is waited out.
	requests, cancelRequests := context.WithTimeout(ctx, testwait.Remaining(t))
	defer cancelRequests()
	dsn := testpg.Clone(t, "legion_intake_drain_test")
	direct := drainPool(t, dsn)
	seedDrainProject(t, direct)

	counter := &transactions{}
	counted, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse the database URL: %v", err)
	}
	counted.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(ctx, counted)
	if err != nil {
		t.Fatalf("open the counted pool: %v", err)
	}
	t.Cleanup(pool.Close)

	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	logs := &warnings{}
	log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	repository := ghrepo.MustParse(drainRepo)
	records, _, _, handlers := daemonHandlers(drainProject, drainRunning, log)
	// GitHub answers that the approver can write to the repository; the count is every review the
	// consumer asked GitHub about.
	var asked atomic.Int64
	consumers, err := intake.OpenConsumers(ctx, js, testpg.Counted(pool), intake.ConsumerSpec{
		Project: drainProject, Repositories: []ghrepo.Repository{repository},
		AckWait: testwait.Remaining(t), NakDelay: time.Second, Logger: log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the drain's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the drain's consumers"),
		ReadDispatchLog:          dispatchtest.NoStoredEventLogReader(t, "the drain's consumers"),
		RepairGitHub:             githubtest.NoCoverageRepair(t, "the drain's consumers"),
		ReviewPermission: func(context.Context, intake.PullRequestReview) (bool, error) {
			asked.Add(1)
			return true, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	counter.begun.Store(0)
	counter.checkpoints.Store(0)
	github, err := stream.Consumer(requests, "legion-go-"+drainProject+"-github")
	if err != nil {
		t.Fatalf("read the GitHub consumer: %v", err)
	}

	backlog := drainBacklog()
	started := time.Now()
	var last uint64
	for _, event := range backlog {
		ack, err := js.Publish(requests, event.subject, event.data)
		if err != nil {
			t.Fatalf("publish %s: %v", event.subject, err)
		}
		last = ack.Sequence
	}
	// A publish's ack says the stream stored the message; the server counts it into a consumer's
	// pending afterwards, in a goroutine of its own (nats-server's signalConsumersLoop, which
	// processStreamSignal's npc++ runs under), so a read right after the last ack can trail it by
	// a message: CI read 5049 of 5050 once, when this backlog was 5,050 events. The count must
	// reach the backlog, not be read once, and the wait for it is bounded by the test binary's
	// deadline less 30 s (testwait.Remaining) rather than by a span of its own, which a loaded
	// server could outrun.
	// A read that fails, the server held past the row's deadline among them, makes the next poll
	// read again, and the wait's own message names the last count read and the last failure.
	var waiting uint64
	var unread error
	if !testwait.Holds(testwait.Remaining(t), 10*time.Millisecond, func() bool {
		count, err := intake.ConsumerWaiting(requests, github)
		if unread = err; err != nil {
			return false
		}
		waiting = count
		return waiting == uint64(len(backlog))
	}) {
		t.Fatalf("the GitHub consumer has %d messages waiting before it runs, want the backlog's %d%s", waiting, len(backlog), lastFailure(unread))
	}

	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- consumers.Run(run, handlers...)
	}()
	stop := sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	defer stop()

	// The wait is a hang guard, bounded by the test binary's deadline less 30 s
	// (testwait.Remaining) and not by a span the handlers' store work must finish inside.
	if !testwait.Holds(testwait.Remaining(t), 20*time.Millisecond, func() bool {
		count, err := intake.ConsumerWaiting(requests, github)
		if unread = err; err != nil {
			return false
		}
		if waiting = count; waiting == 0 {
			return true
		}
		// Each Legion event costs its fact's transaction, and each review or checks settlement of
		// a pull request the daemon does not record costs the transaction that keeps it (kept.go),
		// which calls no handler's Apply. Every other event of another pull request, and every
		// workflow run, still costs none; the checkpoints are counted apart.
		if begun := counter.perMessage(); begun > drainLegion+drainKept {
			t.Fatalf("%d transactions begun beside %d checkpoints with %d messages still waiting, want one for each of the %d Legion events, one for each of the %d kept facts, and none for any other",
				begun, counter.checkpoints.Load(), waiting, drainLegion, drainKept)
		}
		return false
	}) {
		t.Fatalf("the backlog of %d events is not drained after %s: %d still wait at the last read%s", len(backlog), time.Since(started).Round(time.Millisecond), waiting, lastFailure(unread))
	}
	drained := time.Since(started)
	stop()
	t.Logf("a backlog of %d events, %d of them Legion's, drained in %s", len(backlog), drainLegion, drained.Round(time.Millisecond))

	// Every message was delivered once, so none was nacked or redelivered, and every one through the
	// last was acknowledged, so none was left waiting for its acknowledgement. The window the
	// ConsumerSpec above takes is what makes this exact count sound: a handling here is a decode,
	// for a review or a checks settlement the store read of whether its pull request is recorded,
	// and for a Legion event one transaction, and a redelivery the count would see needs the whole
	// window to pass before that handling's acknowledgement reaches the server. A fixed window let
	// the machine decide that count: a store read of 61 s was cut at the 30 s this row used to set,
	// and its message naked and delivered again. The window is what is left of the test binary's
	// deadline less 30 s (testwait.Remaining), so a read however slow is waited out. This consumer is
	// intake.OpenConsumers' own (the delivery mechanism: ConsumerSpec.HandlerLimit's comment in
	// consume.go).
	info, err := github.Info(requests)
	if err != nil {
		t.Fatalf("read the GitHub consumer's info: %v", err)
	}
	if info.Delivered.Consumer != uint64(len(backlog)) || info.AckFloor.Stream != last {
		t.Errorf("the GitHub consumer delivered %d messages and acknowledged through stream sequence %d, want each of the %d delivered once and every one through %d acknowledged",
			info.Delivered.Consumer, info.AckFloor.Stream, len(backlog), last)
	}
	// Nothing was logged at warn or above, so no message was poison, dropped, refused, read with a
	// field taken as absent, cut or failed: a dropped settlement, a committed refusal and a field
	// taken as absent are each acknowledged, so the count above cannot see them. One line is left
	// out: lagWatch's (consume.go), which says the consumer reached a message more than
	// consumerLagWarn, five minutes, after its publish. It tells how long the drain took, not
	// whether it drained, and here that time follows from how long the handlers' store reads take:
	// one read held 300 s writes it while every count of this row holds, so the row's verdict does
	// not depend on how long a store read takes.
	// That line is known by what slog wrote of it, its message and its fields (isLagLine), never by
	// its text appearing somewhere in a line: another line that quotes it is not it. The lines
	// left out are logged.
	var others strings.Builder
	for _, line := range strings.Split(logs.String(), "\n") {
		if line == "" {
			continue
		}
		if isLagLine(line) {
			t.Logf("left out of the warn lines, the drain's time: %s", line)
			continue
		}
		others.WriteString(line + "\n")
	}
	if others.Len() != 0 {
		t.Errorf("the consumer and the handlers logged, want nothing at warn or above but lagWatch's line:\n%s", others.String())
	}

	// Only the Legion events and the kept facts took a transaction beside the checkpoints, and each
	// Legion event was applied. A kept fact's transaction writes its mark and its kept row and calls
	// no handler's Apply (kept.go), so the marks hold the Legion events and the kept reviews and
	// settlements.
	if begun := counter.perMessage(); begun != drainLegion+drainKept {
		t.Errorf("%d transactions begun beside %d checkpoints, want %d: one for each Legion event, one for each kept fact and none for any other",
			begun, counter.checkpoints.Load(), drainLegion+drainKept)
	}
	var want []string
	for _, event := range backlog {
		if event.legion || event.kept {
			want = append(want, event.id)
		}
	}
	slices.Sort(want)
	if got := gitHubEventIDs(t, direct, "processed_events"); !slices.Equal(got, want) {
		t.Errorf("processed events = %d, want exactly the %d Legion events and kept facts", len(got), len(want))
	}
	// Each review and checks settlement of another pull request is kept, to be applied when that
	// pull request is recorded (kept.go), and no Legion event is.
	var kept []string
	for _, event := range backlog {
		if event.kept {
			kept = append(kept, event.id)
		}
	}
	slices.Sort(kept)
	if got := gitHubEventIDs(t, direct, "kept_pull_request_facts"); !slices.Equal(got, kept) {
		t.Errorf("kept facts = %d, want exactly the %d reviews and checks settlements of other pull requests", len(got), len(kept))
	}
	if got := asked.Load(); got != drainLegionIssues {
		t.Errorf("GitHub was asked about %d reviewers, want %d: one for each Legion pull request's approval and none for any other pull request", got, drainLegionIssues)
	}
	assertDrainedPullRequests(t, direct, records)
}

// drainEvent is one message of the backlog: its subject and envelope, the id its fact is applied
// under (processed_events; intake's envoyEnvelope.factID: a webhook delivery's dedupe key, a
// settlement's event id), whether it is a Legion event, and whether the daemon keeps it for the
// pull request it names, which it does not record (kept.go): a review or a checks settlement of
// another pull request.
type drainEvent struct {
	subject string
	data    []byte
	id      string
	legion  bool
	kept    bool
}

// drainBacklog is drainOthers events of pull requests and workflows that are not Legion's, one
// Legion event after every drainStride of them. The others cycle through a pull request opened on a
// branch that is no issue's, a push to it, an approval and a CI settlement of a pull request the
// daemon does not record, and a run of a workflow no deploy names. Each Legion pull request is
// opened on its issue's branch, pushed to twice, settled green at its last head and approved there.
func drainBacklog() []drainEvent {
	events := make([]drainEvent, 0, drainOthers+drainLegion)
	at := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	for j := range drainOthers {
		number := 1000 + j
		switch j % drainStride {
		case 0:
			events = append(events, drainPullRequestEvent(fmt.Sprintf("other-%d", j), number, "opened", fmt.Sprintf("feature/change-%d", number), fmt.Sprintf("other-%d-a", number), at))
		case 1:
			events = append(events, drainPullRequestEvent(fmt.Sprintf("other-%d", j), number-1, "synchronize", fmt.Sprintf("feature/change-%d", number-1), fmt.Sprintf("other-%d-b", number-1), at))
		case 2:
			events = append(events, drainReviewEvent(fmt.Sprintf("other-%d", j), number, int64(100_000+j), fmt.Sprintf("other-%d-a", number), at))
			events[len(events)-1].kept = true
		case 3:
			events = append(events, drainChecksEvent(fmt.Sprintf("other-%d", j), number, fmt.Sprintf("other-%d-a", number), int64(200_000+j)))
			events[len(events)-1].kept = true
		case 4:
			events = append(events, drainWorkflowRunEvent(fmt.Sprintf("other-%d", j), int64(300_000+j), at))
		}
		if j%drainStride != drainStride-1 {
			continue
		}
		k := j / drainStride
		i, step := k%drainLegionIssues, k/drainLegionIssues
		branch, number, id := "legion/"+drainChild(i), 100+i, fmt.Sprintf("legion-%d", k)
		updated := at.Add(time.Duration(k) * time.Minute)
		switch step {
		case 0:
			events = append(events, drainPullRequestEvent(id, number, "opened", branch, drainHead(i, 1), updated))
		case 1:
			events = append(events, drainPullRequestEvent(id, number, "synchronize", branch, drainHead(i, 2), updated))
		case 2:
			events = append(events, drainPullRequestEvent(id, number, "synchronize", branch, drainHead(i, 3), updated))
		case 3:
			events = append(events, drainChecksEvent(id, number, drainHead(i, 3), int64(400_000+i)))
		case 4:
			events = append(events, drainReviewEvent(id, number, drainReviewID(i), drainHead(i, 3), updated))
		}
		events[len(events)-1].legion = true
	}
	return events
}

func drainHead(i, push int) string { return fmt.Sprintf("%s-head-%d", drainChild(i), push) }
func drainReviewID(i int) int64    { return int64(7000 + i) }

const drainSubjectPrefix = "notifications.github.acme.widgets"

// drainWebhookEnvelope is the envelope Envoy's listener publishes for one GitHub webhook delivery
// (Envoy's contracts.GithubEnvelope): its payload is the normalizer's map of strings.
func drainWebhookEnvelope(delivery, subject, summary string, payload map[string]string) drainEvent {
	return drainEvent{subject: subject, id: "github." + delivery, data: drainJSON(map[string]any{
		"event_id": delivery + "-event", "source": "github", "source_event_id": delivery, "topic": subject,
		"dedupe_key": "github." + delivery, "issued_at": int64(1_790_124_795_391), "payload_summary": summary,
		"payload": string(drainJSON(payload)), "trace_id": delivery + "-trace",
	})}
}

func drainPullRequestEvent(delivery string, number int, action, branch, head string, updated time.Time) drainEvent {
	n := strconv.Itoa(number)
	return drainWebhookEnvelope(delivery, drainSubjectPrefix+".pr."+n, "pr "+action+": "+drainRepo+"#"+n, map[string]string{
		"kind": "pr", "action": action, "repo": drainRepo, "number": n, "title": "change " + n, "author": "someone",
		"url": "https://github.com/" + drainRepo + "/pull/" + n, "head_sha": head, "head_ref": branch, "head_repo": drainRepo, "base_ref": "main",
		"merged": "false", "merge_commit_sha": "", "merged_by": "", "updated_at": updated.Format(time.RFC3339), "body": "a change",
	})
}

func drainReviewEvent(delivery string, number int, id int64, head string, submitted time.Time) drainEvent {
	n := strconv.Itoa(number)
	return drainWebhookEnvelope(delivery, drainSubjectPrefix+".pr."+n+".review", "review approved on "+drainRepo+"#"+n, map[string]string{
		"kind": "review", "action": "submitted", "repo": drainRepo, "number": n, "title": "change " + n, "parent_kind": "pr",
		"author": "maintainer", "url": "https://github.com/" + drainRepo + "/pull/" + n + "#review", "state": "approved",
		"review_id": strconv.FormatInt(id, 10), "submitted_at": submitted.Format(time.RFC3339), "commit_id": head, "head_sha": head,
		"body": "looks good",
	})
}

func drainWorkflowRunEvent(delivery string, run int64, updated time.Time) drainEvent {
	id := strconv.FormatInt(run, 10)
	return drainWebhookEnvelope(delivery, drainSubjectPrefix+".workflow.ci_yaml.completed", "workflow CI completed on "+drainRepo, map[string]string{
		"kind": "workflow", "action": "completed", "repo": drainRepo, "workflow": "CI", "path": ".github/workflows/ci.yaml",
		"branch": "main", "head_branch": "main", "status": "completed", "conclusion": "success", "run_id": id, "run_attempt": "1",
		"head_sha": "main-" + id, "pr_numbers": "", "run_started_at": updated.Format(time.RFC3339), "updated_at": updated.Format(time.RFC3339),
		"url": "https://github.com/" + drainRepo + "/actions/runs/" + id,
	})
}

// drainChecksEvent is the settled pr.<n>.checks envelope Envoy's CI store publishes: one green
// check run at head.
func drainChecksEvent(id string, number int, head string, run int64) drainEvent {
	n := strconv.Itoa(number)
	subject := drainSubjectPrefix + ".pr." + n + ".checks"
	none := map[string]any{"count": 0, "checks": []string{}}
	return drainEvent{subject: subject, id: id + "-checks", data: drainJSON(map[string]any{
		"event_id": id + "-checks", "source": "github", "source_event_id": id + "-settlement", "topic": subject,
		"dedupe_key": "github.checks." + drainRepo + ".pr." + n + "." + head + ".g0", "issued_at": int64(1_790_124_840_596),
		"payload_summary": "checks settled on " + drainRepo + "#" + n + ": 1 passed", "trace_id": id + "-trace",
		"payload": string(drainJSON(map[string]any{
			"kind": "checks", "repo": drainRepo, "number": n, "sha": head, "check_runs": []map[string]any{{"name": "unit", "id": run}},
			"generation": 0, "snapshot": drainSnapshot(head), "settled_at": int64(1_790_124_840_596),
			"failed": none, "running": none, "queued": none, "cancelled": none, "skipped": none,
			"passed": map[string]any{"count": 1, "checks": []string{"unit"}}, "failing_checks": []any{},
		})),
	})}
}

func drainSnapshot(head string) string { return "settled-" + head }

func drainJSON(value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

// lastFailure is how a wait's message names the last read that failed, or nothing when the last
// read answered.
func lastFailure(err error) string {
	if err == nil {
		return ""
	}
	return "; the last read failed: " + err.Error()
}

// isLagLine reports whether line, one JSON object the row's logger wrote, is lagWatch's warn line:
// level WARN, the message lagMessage word for word, and beside slog's time, level and msg exactly
// the fields lagFields names. A line that is not one JSON object is not it.
func isLagLine(line string) bool {
	var fields map[string]any
	if err := json.Unmarshal([]byte(line), &fields); err != nil {
		return false
	}
	if fields["level"] != "WARN" || fields["msg"] != lagMessage {
		return false
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		if key != "time" && key != "level" && key != "msg" {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return slices.Equal(keys, lagFields)
}

// gitHubEventIDs is the id of every event the table holds (processed_events or
// kept_pull_request_facts), sorted in Go's byte order as the test's expected list is: an SQL
// `order by` follows the database's collation, which can order punctuation differently
// (`other-38-checks` before `other-3-checks`).
func gitHubEventIDs(t *testing.T, pool *pgxpool.Pool, table string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select source || ':' || event_id from `+table)
	if err != nil {
		t.Fatalf("read the events of %s: %v", table, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the events of %s: %v", table, err)
	}
	for i, id := range ids {
		source, eventID, _ := strings.Cut(id, ":")
		if source != "github" {
			t.Fatalf("%s holds event %s from %s, want only GitHub's", table, eventID, source)
		}
		ids[i] = eventID
	}
	slices.Sort(ids)
	return ids
}

// assertDrainedPullRequests checks that each Legion pull request is recorded on its issue at its
// last head, settled green there and approved, and that no other pull request is recorded.
func assertDrainedPullRequests(t *testing.T, pool *pgxpool.Pool, records record.Store) {
	t.Helper()
	var recorded int
	if err := pool.QueryRow(context.Background(), `select count(*) from pull_requests`).Scan(&recorded); err != nil {
		t.Fatalf("count the recorded pull requests: %v", err)
	}
	if recorded != drainLegionIssues {
		t.Errorf("%d pull requests recorded, want the %d Legion ones", recorded, drainLegionIssues)
	}
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		for i := range drainLegionIssues {
			pr, err := records.PullRequestByNumber(context.Background(), tx, drainRepo, 100+i)
			if err != nil {
				return err
			}
			head := drainHead(i, 3)
			switch {
			case pr == nil:
				t.Errorf("%s#%d is not recorded, want %s's pull request", drainRepo, 100+i, drainChild(i))
			case pr.Issue != drainChild(i) || pr.HeadSHA != head || pr.CheckedHead != head || pr.Snapshot != drainSnapshot(head) || pr.ReviewSeen.ID != drainReviewID(i):
				t.Errorf("%s#%d is recorded on %s at head %s, settled at %s (%s), newest review %d; want %s at %s, settled there (%s), review %d",
					drainRepo, 100+i, pr.Issue, pr.HeadSHA, pr.CheckedHead, pr.Snapshot, pr.ReviewSeen.ID, drainChild(i), head, drainSnapshot(head), drainReviewID(i))
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the recorded pull requests: %v", err)
	}
}

// drainPool is the database at dsn — a clone of the package's migrated template — reached
// directly. It takes the URL rather than making one, since the caller also needs it for a pool or
// a client of its own.
func drainPool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open test pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// seedDrainProject copies in drainRunning slotted roots implementing, each with a child
// implementing, and done trees up to drainRecords records, every record with its Dispatch mirror
// row, in one transaction of bulk copies.
//
// Each running root's tree gets its lifecycle row open under the workflow, and each running
// issue the implementer claim its phase names, because those two rows are what say a tree runs
// and its worker is at work. Without the lifecycle the tree is no live tree, so the admission
// pass takes the issue's slot and then takes the root out of the workflow (admit's unslotted);
// without the claim the slot holds an issue whose worker has no task, which the pass repairs by
// starting its phase again (admit's resumeSlottedWorkers). Both are faults in a real store and
// both are reported at WARN, which is what these tests read. No daemon leaves either behind —
// admission opens the lifecycle when it promotes the root, and a worker at work holds its claim
// — and a pre-release store, the one place a running tree ever stood without a lifecycle row,
// gets that row from the backfill of store/migrations/0033_tree_lifecycle.up.sql.
func seedDrainProject(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	admitted := time.Date(2026, 10, 28, 8, 0, 0, 0, time.UTC)
	token, err := claim.ProjectToken(drainProject)
	if err != nil {
		t.Fatalf("the project token of %s: %v", drainProject, err)
	}
	var issues, mirror, slots, lifecycles, claims [][]any
	add := func(key, tree string, parent *string, at phase.Phase, status string) {
		issues = append(issues, []any{key, tree, drainProject, key, parent, string(at), int64(1), status, status, "M", true, int64(1), drainRepo, "main", drainRepo})
		mirror = append(mirror, []any{key, drainProject, status, []string{}, int64(1)})
	}
	working := func(key, tree string) {
		t.Helper()
		held, err := claim.NewToken(token, key, claim.RoleImplementer)
		if err != nil {
			t.Fatalf("the implementer token of %s: %v", key, err)
		}
		claims = append(claims, []any{string(held), token, tree, key, string(claim.RoleImplementer), int64(1),
			"ses-" + key, "/sessions/ses-" + key + ".jsonl", string(supervise.StateWorking), int64(1), int64(0), int64(0), int64(0), int64(0)})
	}
	for i := range drainRunning {
		root := drainRoot(i)
		add(root, root, nil, phase.Implementing, "in_progress")
		add(drainChild(i), root, &root, phase.Implementing, "in_progress")
		slots = append(slots, []any{root, i, admitted})
		lifecycles = append(lifecycles, []any{token, root, int64(1), "workflow"})
		working(root, root)
		working(drainChild(i), root)
	}
	for tree := 0; len(issues) < drainRecords; tree++ {
		root := fmt.Sprintf("LEGION-%d", 10_000+tree*(1+drainDoneChildren))
		add(root, root, nil, phase.Done, "done")
		for c := 1; c <= drainDoneChildren && len(issues) < drainRecords; c++ {
			add(fmt.Sprintf("LEGION-%d", 10_000+tree*(1+drainDoneChildren)+c), root, &root, phase.Done, "done")
		}
	}
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		for _, table := range []struct {
			name    string
			columns []string
			rows    [][]any
		}{
			{"issues", []string{"key", "tree", "project", "title", "parent", "phase", "generation", "status", "dispatch_status", "rank", "handed_over",
				"last_dispatch_seq", "repo", "default_branch", "github_repo"}, issues},
			{"dispatch_issues", []string{"key", "project", "status", "blockers", "dispatch_seq"}, mirror},
			{"slots", []string{"issue", "index", "admitted_at"}, slots},
			{"tree_lifecycles", []string{"project", "tree", "epoch", "authority"}, lifecycles},
			{"claims", []string{"token", "project", "tree", "issue", "role", "generation", "session", "session_file", "state",
				"serving_generation", "launch_failures", "prompt_failures", "prompt_retires", "uncertain_streak"}, claims},
		} {
			if _, err := tx.CopyFrom(context.Background(), pgx.Identifier{table.name}, table.columns, pgx.CopyFromRows(table.rows)); err != nil {
				return fmt.Errorf("copy %d rows into %s: %w", len(table.rows), table.name, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
}
