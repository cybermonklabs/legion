package intake_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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
	drainProject      = "LEGION"
	drainRepo         = "acme/widgets"
	drainRunning      = drainLegionIssues + 2
	drainRecords      = 2*drainRunning + 2*(1+drainDoneChildren)
	drainDoneChildren = 4
	drainLegionIssues = 2
	drainLegionSteps  = 5
	drainLegion       = drainLegionIssues * drainLegionSteps
	drainStride       = 5
	drainOthers       = drainLegion * drainStride
	drainKept         = drainOthers * 2 / drainStride
	lagMessage        = "intake: a durable consumer is behind its stream; every event it has not reached yet waits for it"
)

var lagFields = []string{"behindSeconds", "consumer", "delivered", "pending", "published_at", "stream_seq", "subject"}

func drainRoot(i int) string  { return fmt.Sprintf("LEGION-%d", 1000+i) }
func drainChild(i int) string { return fmt.Sprintf("LEGION-%d", 2000+i) }

type drainRepositories struct{}

func (drainRepositories) ResolveRepository(resolved string) (workflow.Resolution, error) {
	if resolved == drainRepo {
		return workflow.Resolution{Repo: drainRepo, DefaultBranch: "main", GitHubRepo: drainRepo}, nil
	}
	return workflow.Resolution{Refusal: "GitHub has not been read for " + resolved + " yet", Unread: true}, nil
}

type transactions struct{ begun atomic.Int64 }

func (c *transactions) count(sql string) {
	sql = strings.ToLower(strings.TrimSpace(sql))
	if strings.HasPrefix(sql, "begin") && !strings.Contains(sql, "read only") {
		c.begun.Add(1)
	}
}

func (c *transactions) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.count(data.SQL)
	return ctx
}

func (c *transactions) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *transactions) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		c.count(query.SQL)
	}
	return ctx
}

func (*transactions) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*transactions) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

type warnings = testlog.Buffer

func TestABacklogOfOtherPullRequestsDrainsAndAppliesEveryLegionEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	requests := testwait.Context(t)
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
	var asked atomic.Int64
	consumers, err := intake.OpenConsumers(requests, js, testpg.ForProject(pool), intake.ConsumerSpec{
		Project: drainProject, Repositories: []ghrepo.Repository{repository},
		AckWait: testwait.Remaining(t), NakDelay: time.Second, Logger: log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the drain's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the drain's consumers"),
		ReviewPermission: func(context.Context, intake.PullRequestReview) (bool, error) {
			asked.Add(1)
			return true, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	counter.begun.Store(0)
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
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := testwait.Receive(t, "the consumers' Run to end", done); err != nil {
			t.Errorf("Run: %v", err)
		}
	}
	defer stop()

	if !testwait.Holds(testwait.Remaining(t), 20*time.Millisecond, func() bool {
		count, err := intake.ConsumerWaiting(requests, github)
		if unread = err; err != nil {
			return false
		}
		if waiting = count; waiting == 0 {
			return true
		}
		if begun := counter.begun.Load(); begun > drainLegion+drainKept {
			t.Fatalf("%d transactions begun with %d messages still waiting, want one for each of the %d Legion events, one for each of the %d kept facts, and none for any other",
				begun, waiting, drainLegion, drainKept)
		}
		return false
	}) {
		t.Fatalf("the backlog of %d events is not drained after %s: %d still wait at the last read%s", len(backlog), time.Since(started).Round(time.Millisecond), waiting, lastFailure(unread))
	}
	drained := time.Since(started)
	stop()
	t.Logf("a backlog of %d events, %d of them Legion's, drained in %s", len(backlog), drainLegion, drained.Round(time.Millisecond))

	info, err := github.Info(requests)
	if err != nil {
		t.Fatalf("read the GitHub consumer's info: %v", err)
	}
	if info.Delivered.Consumer != uint64(len(backlog)) || info.AckFloor.Stream != last {
		t.Errorf("the GitHub consumer delivered %d messages and acknowledged through stream sequence %d, want each of the %d delivered once and every one through %d acknowledged",
			info.Delivered.Consumer, info.AckFloor.Stream, len(backlog), last)
	}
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

	if begun := counter.begun.Load(); begun != drainLegion+drainKept {
		t.Errorf("%d transactions begun, want %d: one for each Legion event, one for each kept fact and none for any other", begun, drainLegion+drainKept)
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

type drainEvent struct {
	subject string
	data    []byte
	id      string
	legion  bool
	kept    bool
}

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

func lastFailure(err error) string {
	if err == nil {
		return ""
	}
	return "; the last read failed: " + err.Error()
}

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
		ctx := context.Background()
		requests := make([]record.StepPullRequest, drainLegionIssues)
		for i := range requests {
			requests[i] = record.StepPullRequest{Repo: drainRepo, Number: 100 + i}
		}
		facts, err := records.ReviewFacts(ctx, tx, requests)
		if err != nil {
			return err
		}
		if len(facts) != drainLegionIssues {
			t.Errorf("%d reviews stored, want one for each of the %d Legion pull requests", len(facts), drainLegionIssues)
		}
		for i := range drainLegionIssues {
			pr, err := records.PullRequestByNumber(ctx, tx, drainRepo, 100+i)
			if err != nil {
				return err
			}
			head := drainHead(i, 3)
			switch {
			case pr == nil:
				t.Errorf("%s#%d is not recorded, want %s's pull request", drainRepo, 100+i, drainChild(i))
			case pr.Issue != drainChild(i) || pr.HeadSHA != head || pr.CheckedHead != head || pr.Snapshot != drainSnapshot(head):
				t.Errorf("%s#%d is recorded on %s at head %s, settled at %s (%s); want %s at %s, settled there (%s)",
					drainRepo, 100+i, pr.Issue, pr.HeadSHA, pr.CheckedHead, pr.Snapshot, drainChild(i), head, drainSnapshot(head))
			}
			if !slices.ContainsFunc(facts, func(f record.ReviewFact) bool {
				return f.Repo == drainRepo && f.Number == 100+i && f.ReviewID == drainReviewID(i) &&
					f.Head == head && f.Author == "maintainer" && f.State == "approved" &&
					f.CanWrite && !f.Dismissed && !f.SubmittedAt.IsZero()
			}) {
				t.Errorf("%s#%d is missing the stored approval %d by maintainer at %s", drainRepo, 100+i, drainReviewID(i), head)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the recorded pull requests: %v", err)
	}
}

func drainPool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open test pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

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
