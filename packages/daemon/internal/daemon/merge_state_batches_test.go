package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func ownWork(key string) pullRead {
	number, seeded := map[string]int{"CAPTURE-1": 86, "CAPTURE-2": 87, "CAPTURE-3": 88, "CAPTURE-4": 89}[key]
	if !seeded {
		panic("no pull request is seeded for " + key)
	}
	return pullReadOf("acme/widgets", number)
}

type batchRequest struct {
	Query     string `json:"query"`
	Variables struct {
		Owner string `json:"owner"`
		Name  string `json:"name"`
		Head  string `json:"head"`
		After string `json:"after"`
	} `json:"variables"`
}

var askedAlias = regexp.MustCompile(`(\w+): pullRequest\(number: (\d+)\)`)

func readBatchRequest(t *testing.T, r *http.Request) []int {
	t.Helper()
	return readMergeQuery(t, r, nil)
}

func readMergeQuery(t *testing.T, r *http.Request, headPage func(batchRequest)) []int {
	t.Helper()
	var request batchRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		t.Errorf("decode the GraphQL request: %v", err)
		return nil
	}
	if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer outbox-token" ||
		request.Variables.Owner != "acme" || request.Variables.Name != "widgets" || strings.Contains(request.Query, "pullRequests(") {
		t.Errorf("GraphQL was sent %s %+v with %q, want acme/widgets's pull requests by number under the implement App's token",
			r.Method, request.Variables, r.Header.Get("Authorization"))
	}
	if headPage != nil && request.Variables.Head != "" {
		headPage(request)
		return nil
	}
	var numbers []int
	for _, match := range askedAlias.FindAllStringSubmatch(request.Query, -1) {
		number, _ := strconv.Atoi(match[2])
		if match[1] != pullAlias(number) {
			t.Errorf("the query asks for pull request %d under the alias %s, want %s", number, match[1], pullAlias(number))
		}
		numbers = append(numbers, number)
	}
	return numbers
}

func batchNode(number int, head, mergeable, state string) map[string]any {
	return map[string]any{"number": number, "state": "OPEN", "headRefOid": head, "headRefName": fmt.Sprintf("legion/CAPTURE-%d", number-85),
		"baseRefName": "main", "baseRefOid": answeredBase, "mergeable": mergeable, "mergeStateStatus": state,
		"reviewRequests": map[string]any{"totalCount": 0}, "commits": rollupOf(head, "SUCCESS")}
}

func rollupOf(head, state string) map[string]any {
	if state == "" {
		return rollupCounted(head, "", nil, nil)
	}
	run := state
	if state == "PENDING" {
		run = "IN_PROGRESS"
	}
	return rollupCounted(head, state, map[string]int{run: 1}, nil)
}

func rollupCounted(head, state string, runs, statuses map[string]int) map[string]any {
	var rollup any
	if state != "" {
		counted := func(states []string, by map[string]int) []any {
			out := make([]any, 0, len(states))
			for _, s := range states {
				out = append(out, map[string]any{"state": s, "count": by[s]})
			}
			return out
		}
		rollup = map[string]any{"state": state, "contexts": map[string]any{
			"checkRunCountsByState": counted([]string{"ACTION_REQUIRED", "CANCELLED", "COMPLETED", "FAILURE", "IN_PROGRESS", "NEUTRAL",
				"PENDING", "QUEUED", "SKIPPED", "STALE", "STARTUP_FAILURE", "SUCCESS", "TIMED_OUT", "WAITING"}, runs),
			"statusContextCountsByState": counted([]string{"EXPECTED", "ERROR", "FAILURE", "PENDING", "SUCCESS"}, statuses)}}
	}
	return map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": head, "statusCheckRollup": rollup}}}}
}

func batchAnswer(t *testing.T, asked []int, nodes ...map[string]any) string {
	t.Helper()
	repository := map[string]any{}
	var errs []map[string]any
	for _, number := range asked {
		alias := pullAlias(number)
		repository[alias] = nil
		for _, node := range nodes {
			if node["number"] == number {
				repository[alias] = node
			}
		}
		if repository[alias] == nil {
			errs = append(errs, map[string]any{"type": "NOT_FOUND", "path": []any{"repository", alias},
				"message": fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", number)})
		}
	}
	answer := map[string]any{"data": map[string]any{"repository": repository}}
	if len(errs) > 0 {
		answer["errors"] = errs
	}
	body, err := json.Marshal(answer)
	if err != nil {
		t.Errorf("encode the batch answer: %v", err)
	}
	return string(body)
}

func graphQLAnswerOf(t *testing.T, rest pullAnswer, asked []int) (int, string) {
	t.Helper()
	if rest.status >= http.StatusMultipleChoices {
		return rest.status, rest.body
	}
	var pull githubPullRequest
	if err := json.Unmarshal([]byte(rest.body), &pull); err != nil {
		t.Errorf("decode the REST answer %s: %v", rest.body, err)
		return http.StatusInternalServerError, `{"message":"the stand-in's answer did not decode"}`
	}
	mergeable := "UNKNOWN"
	if pull.Mergeable != nil {
		mergeable = "CONFLICTING"
		if *pull.Mergeable {
			mergeable = "MERGEABLE"
		}
	}
	state := "OPEN"
	if pull.State != "open" {
		state = "CLOSED"
	}
	if pull.Merged {
		state = "MERGED"
	}
	node := batchNode(pull.Number, pull.Head.SHA, mergeable, strings.ToUpper(pull.MergeableState))
	node["state"], node["headRefName"], node["baseRefName"], node["baseRefOid"] = state, pull.Head.Ref, pull.Base.Ref, pull.Base.SHA
	node["closedAt"] = pull.ClosedAt
	node["updatedAt"], node["body"] = pull.UpdatedAt, pull.Body
	node["baseRepository"] = map[string]any{"nameWithOwner": pull.baseRepository()}
	node["mergeCommit"], node["mergedAt"] = map[string]any{"oid": pull.MergeCommitSHA}, pull.MergedAt
	if count := pull.reviewsRequested(); count != nil {
		node["reviewRequests"] = map[string]any{"totalCount": *count}
	}
	return http.StatusOK, batchAnswer(t, asked, node)
}

type batchRig struct {
	w       *workflowRuntime
	logs    *syncBuffer
	queries atomic.Int32
	rest    atomic.Int32
	mu      sync.Mutex
	asked   [][]int
}

func newBatchRig(t *testing.T, pool *store.Pool, answer func(query int32, asked []int, header http.Header) (int, string), contexts ...headContextAnswer) *batchRig {
	t.Helper()
	rig := &batchRig{logs: &syncBuffer{}}
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/graphql" {
			rig.rest.Add(1)
			http.NotFound(w, r)
			return
		}
		asked, handled := readMergeQueryWithContexts(t, w, r, contexts)
		if handled {
			return
		}
		rig.mu.Lock()
		rig.asked = append(rig.asked, asked)
		rig.mu.Unlock()
		status, body := answer(rig.queries.Add(1), asked, w.Header())
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}})
	rig.w = readRuntime(pool, api, slog.New(slog.NewJSONHandler(rig.logs, nil)))
	rig.w.mergeStateRetry = readRigWait
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go rig.w.readMergeStates(ctx)
	return rig
}

func (rig *batchRig) askedOf() [][]int {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return slices.Clone(rig.asked)
}

func (rig *batchRig) ended() bool {
	running, waiting := ladders(rig.w)
	return running == 0 && waiting == 0
}

func seedOnMain(t *testing.T, pool *store.Pool, key string, number int, at phase.Phase, status, rank string) {
	t.Helper()
	seedOnBase(t, pool, key, number, "main", at, status, rank)
}

func seedOnBase(t *testing.T, pool *store.Pool, key string, number int, base string, at phase.Phase, status, rank string) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: key, Project: "CAPTURE", Title: "root", Phase: at, Generation: 1, Status: status, Rank: rank}, at); err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets",
			Number: number, Branch: "legion/" + key, Base: base, HeadSHA: fmt.Sprintf("head-%d", number), Failing: []string{},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}); err != nil {
			return err
		}
		rows := []record.PhaseRow{{Issue: key, Role: claim.RoleImplementer, Claim: claim.Token("implement-" + key)}}
		if at == phase.Reviewing {
			rows = append(rows, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: claim.Token("review-" + key)})
		}
		for _, row := range rows {
			if err := records.PutPhase(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed %s: %v", key, err)
	}
}

func recordedPull(t *testing.T, pool *store.Pool, issue string) *record.PullRequest {
	t.Helper()
	recorded, err := issueRecord(context.Background(), pool, record.NewStore(), issue, "")
	pr := recorded.pullRequest()
	if err != nil || pr == nil {
		t.Fatalf("read %s's pull request: %v, %v", issue, pr, err)
	}
	return pr
}

func pushOntoMain(t *testing.T, pool *store.Pool, w *workflowRuntime, after string) {
	t.Helper()
	applyFact(t, pool, "github", "push-onto-main-"+after, intake.BasePush{Repo: "acme/widgets", Branch: "main", After: after}, w.handlers...)
	drainBaseRecheckRows(t, w)
}

func drainBaseRecheckRows(t *testing.T, w *workflowRuntime) {
	t.Helper()
	ctx := t.Context()
	runner := w.newOutbox(nil, nil, nil, nil, false)
	runner.engine = w.engine
	rows, err := runner.listDue(ctx, "", []record.OutboxKind{record.OutboxKindBaseRecheck}, runner.now())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if err := runner.runRow(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	rows, err = runner.listDue(ctx, "", []record.OutboxKind{record.OutboxKindBaseMergeRead}, runner.now())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		reader := w.newOutbox(nil, nil, nil, nil, false)
		queued := make(chan struct{})
		finished := make(chan error, 1)
		reader.readBaseBatch = func(ctx context.Context, row record.OutboxRow, work record.BaseMergeRead) error {
			first, err := w.queueDurableBaseBatch(ctx, row, work)
			close(queued)
			if err != nil {
				return err
			}
			return waitBaseFirstReads(ctx, first)
		}
		go func() { finished <- reader.runRow(ctx, row) }()
		select {
		case err := <-finished:
			if err != nil {
				t.Fatal(err)
			}
		case <-queued:
			t.Cleanup(func() {
				if err := testwait.Receive(t, "durable base read worker to return", finished); err != nil {
					t.Error(err)
				}
			})
		case <-testwait.Context(t).Done():
			t.Fatal("the durable base read worker did not queue its batch")
		}
	}
}

type baseDrainGateTrace struct {
	pgx.QueryTracer
	pgx.BatchTracer
	mu      sync.Mutex
	active  bool
	started map[*pgx.Conn]time.Time
	total   time.Duration
	peak    time.Duration
	holds   int
}

func (trace *baseDrainGateTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	trace.QueryTracer.TraceQueryEnd(ctx, conn, data)
	trace.mu.Lock()
	defer trace.mu.Unlock()
	switch tag := data.CommandTag.String(); {
	case !trace.active:
	case tag == "SELECT 1" && ctx.Value(baseDrainLockQuery{}) == true && data.Err == nil:
		trace.started[conn] = time.Now()
	case tag == "COMMIT" || tag == "ROLLBACK":
		if started, ok := trace.started[conn]; ok {
			held := time.Since(started)
			trace.total += held
			trace.peak = max(trace.peak, held)
			trace.holds++
			delete(trace.started, conn)
		}
	}
}

type baseDrainLockQuery struct{}

func (trace *baseDrainGateTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = trace.QueryTracer.TraceQueryStart(ctx, conn, data)
	if data.SQL == "select legion_take_exclusive($1)" {
		return context.WithValue(ctx, baseDrainLockQuery{}, true)
	}
	return ctx
}

func TestABaseReadDrains754PullRequests(t *testing.T) {
	t.Parallel()
	const count = 754
	seed := isolatedOutboxPool(t)
	ctx := testwait.Context(t)
	if _, err := seed.Exec(ctx, `
		with fixture as (
			select n, 'CAPTURE-' || n as issue from generate_series(1, $1::int) n
		), seeded as (
			insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, github_repo, default_branch)
			select issue, issue, 'CAPTURE', issue, 'reviewing', 1, 'needs_review', n::text, 1, 'acme/widgets', 'acme/widgets', 'main'
			from fixture returning key
		)
		insert into pull_requests (issue, repo, number, branch, base, head_sha, head_updated_at, failing, check_runs,
			generation, snapshot, fix_attempts, blocked_attempts, head_counted, merge_state)
		select issue, 'acme/widgets', n, 'legion/' || issue, 'main', 'head-' || n, now(), '[]', '[]',
			1, '', 0, 0, '', 'clean' from fixture join seeded on seeded.key = fixture.issue`, count); err != nil {
		t.Fatal(err)
	}
	cfg := seed.Config()
	baseTracer := cfg.ConnConfig.Tracer
	batchTracer, ok := baseTracer.(pgx.BatchTracer)
	if !ok {
		t.Fatalf("the pool tracer %T cannot observe PostgreSQL batches", baseTracer)
	}
	trace := &baseDrainGateTrace{QueryTracer: baseTracer, BatchTracer: batchTracer, started: map[*pgx.Conn]time.Time{}}
	cfg.ConnConfig.Tracer = trace
	pgxPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pgxPool.Close)
	pool := testpg.ForProject(pgxPool).(*store.Pool)
	rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
		nodes := make([]map[string]any, 0, len(asked))
		for _, n := range asked {
			nodes = append(nodes, batchNode(n, fmt.Sprintf("head-%d", n), "MERGEABLE", "CLEAN"))
		}
		return http.StatusOK, batchAnswer(t, asked, nodes...)
	})
	applyFact(t, pool, "github", "large-drain", intake.BasePush{Repo: "acme/widgets", Branch: "main", After: "main-2"}, rig.w.handlers...)
	runner := rig.w.newOutbox(nil, nil, nil, nil, false)
	runner.engine = rig.w.engine
	for _, kind := range []record.OutboxKind{record.OutboxKindBaseRecheck, record.OutboxKindBaseMergeRead} {
		rows, err := runner.listDue(ctx, "", []record.OutboxKind{kind}, runner.now())
		if err != nil || len(rows) != 1 {
			t.Fatalf("before draining %s: got %d rows, error %v, want one", kind, len(rows), err)
		}
		if kind == record.OutboxKindBaseMergeRead {
			trace.mu.Lock()
			trace.active = true
			trace.mu.Unlock()
		}
		if err := runner.runRow(ctx, rows[0]); err != nil {
			t.Fatal(err)
		}
	}
	var answered int
	if err := pool.QueryRow(ctx, `select count(*) from pull_requests where state_read_at > merge_read_fence`).Scan(&answered); err != nil || answered != count {
		t.Fatalf("answered %d pull requests, want %d, error %v", answered, count, err)
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if trace.holds != count || len(trace.started) != 0 {
		t.Fatalf("the drain saw %d completed exclusive barriers and %d still open, want %d and 0", trace.holds, len(trace.started), count)
	}
	t.Logf("drained %d answered targets through %d GitHub batches: summed exclusive barrier hold %.6f s, maximum %.6f s", answered,
		rig.queries.Load(), trace.total.Seconds(), trace.peak.Seconds())
}

func TestABasePushReadsItsOwedPullRequestsByNumberInChunks(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Reviewing, "needs_review", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	seedOnMain(t, pool, "CAPTURE-3", 88, phase.Testing, "testing", "W")
	seedOnMain(t, pool, "CAPTURE-4", 89, phase.Implementing, "in_progress", "X")
	seedOnMain(t, pool, "CAPTURE-5", 90, phase.Implementing, "backlog", "Y")
	states := map[int]string{86: "BLOCKED", 87: "BEHIND", 88: "UNSTABLE", 89: "BEHIND", 90: "DIRTY"}
	rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
		var nodes []map[string]any
		for _, number := range asked {
			nodes = append(nodes, batchNode(number, fmt.Sprintf("head-%d", number), "MERGEABLE", states[number]))
		}
		return http.StatusOK, batchAnswer(t, asked, nodes...)
	})
	rig.w.baseChunk = 2

	pushOntoMain(t, pool, rig.w, "main-2")
	want := map[string]record.MergeState{"CAPTURE-1": record.MergeStateBlocked, "CAPTURE-2": record.MergeStateBehind,
		"CAPTURE-3": record.MergeStateUnstable, "CAPTURE-4": record.MergeStateBehind}
	testwait.Eventually(t, "the owed pull requests to hold GitHub's answers and the batch to end", func() bool {
		for issue, state := range want {
			if recordedPull(t, pool, issue).MergeState != state {
				return false
			}
		}
		return rig.ended()
	})
	if asked := rig.askedOf(); len(asked) != 2 || !slices.Equal(asked[0], []int{86, 87}) || !slices.Equal(asked[1], []int{88, 89}) {
		t.Fatalf("the push asked GitHub for %v, want two queries, [86 87] and [88 89]", asked)
	}
	if pr := recordedPull(t, pool, "CAPTURE-5"); pr.MergeState != record.MergeStateClean || pr.Mergeability != record.MergeabilityMergeable || pr.ConflictRead != nil {
		t.Fatalf("the backlog pull request holds %s/%s and conflict read %+v, want no new read", pr.Mergeability, pr.MergeState, pr.ConflictRead)
	}
	if got := rig.rest.Load(); got != 0 {
		t.Fatalf("the push made %d REST reads, want none", got)
	}
	read := loggedMessages(t, rig.logs.String(), "github: read the merge state of pull requests on a base by number")
	if len(read) != 2 || read[0]["asked"] != float64(2) || read[1]["asked"] != float64(2) || read[0]["base"] != "main" {
		t.Fatalf("the batch logged %v, want one line for each of its two queries on main", read)
	}
}

type baseDiscoveryFailure struct {
	record.Store
	fail       bool
	failedRead int
}

func (s *baseDiscoveryFailure) PullRequestByNumber(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	if s.fail && number == 87 {
		s.failedRead++
		_, err := tx.Exec(ctx, "select 1 / 0")
		return nil, err
	}
	return s.Store.PullRequestByNumber(ctx, tx, repo, number)
}

func TestABasePushKeepsDiscoveryDueWhenAReadFails(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Reviewing, "needs_review", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Reviewing, "needs_review", "V")
	w := readRuntime(pool, "", quietLogger())
	fault := &baseDiscoveryFailure{Store: record.NewStore(), fail: true}
	w.engineOver(fault)
	const eventID = "base-with-a-failed-discovery"
	fact := intake.BasePush{Repo: "acme/widgets", Branch: "main", After: "main-2"}
	result, err := intake.ApplyFact(ctx, pool, "github", eventID, fact, w.handlers...)
	if err != nil || result.Duplicate || result.Refusal != nil || result.Unspent {
		t.Fatalf("apply the base push: result %+v, error %v", result, err)
	}
	for _, key := range []string{"CAPTURE-1", "CAPTURE-2"} {
		if pr := recordedPull(t, pool, key); pr == nil || pr.BaseMoved != fact.After || pr.MergeReadFence.IsZero() {
			t.Fatalf("the spent push recorded %+v for %s, want the committed base fence", pr, key)
		}
	}
	runner := w.newOutbox(nil, nil, nil, nil, false)
	runner.engine = w.engine
	kinds := []record.OutboxKind{"base_recheck"}
	rows, err := runner.listDue(ctx, "", kinds, runner.now())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if err := runner.runRow(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if fault.failedRead != 1 || len(w.baseReadOf) != 0 {
		t.Fatalf("discovery hit %d injected errors and scheduled %v, want one error and no premature batch", fault.failedRead, w.baseReadOf)
	}
	result, err = intake.ApplyFact(ctx, pool, "github", eventID, fact, w.handlers...)
	if err != nil || !result.Duplicate {
		t.Fatalf("redeliver the committed push: result %+v, error %v, want duplicate", result, err)
	}
	var retryAt time.Time
	var attempts int
	if err := pool.QueryRow(ctx, `select next_at, attempts from outbox where kind = 'base_recheck'`).Scan(&retryAt, &attempts); err != nil || attempts != 1 {
		t.Fatalf("after the discovery error and duplicate push, the outbox has %d attempts, error %v, want one pending retry", attempts, err)
	}

	fault.fail = false
	runner.now = func() time.Time { return retryAt }
	rows, err = runner.listDue(ctx, "", kinds, retryAt)
	if err != nil || len(rows) != 1 {
		t.Fatalf("at the recorded retry time got %d discovery rows, error %v, want 1", len(rows), err)
	}
	if err := runner.runRow(ctx, rows[0]); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'base_recheck'`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("after retry have %d discovery rows, error %v, want none", pending, err)
	}
	batches, err := runner.listDue(ctx, "", []record.OutboxKind{record.OutboxKindBaseMergeRead}, retryAt)
	if err != nil || len(batches) != 1 {
		t.Fatalf("after retry, got %d durable read batches, error %v, want one", len(batches), err)
	}
	payload, err := record.DecodeOutboxPayload(batches[0])
	batch, ok := payload.(record.BaseMergeRead)
	var numbers []int
	for _, pr := range batch.Pulls {
		numbers = append(numbers, pr.Number)
	}
	if err != nil || !ok || batch.Repo != "acme/widgets" || batch.Branch != "main" || !slices.Equal(numbers, []int{86, 87}) {
		t.Fatalf("discovery retry queued %+v, error %v, want one batch for acme/widgets:main with both pull requests", payload, err)
	}
}

func TestABaseDiscoveryCannotRepeatADrainedBatchAfterItsLeaseExpires(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Reviewing, "needs_review", "U")
	rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
		return http.StatusOK, batchAnswer(t, asked, batchNode(86, "head-86", "CONFLICTING", "DIRTY"))
	})
	ladder := clocktest.New(time.Now().UTC().Add(time.Second))
	rig.w.mergeStateClock = ladder
	now := time.Now().UTC()
	runner := rig.w.newOutbox(nil, nil, nil, nil, false)
	runner.engine = rig.w.engine
	runner.now = func() time.Time { return now }
	runner.failFinish = func(row record.OutboxRow) error {
		switch row.Kind {
		case record.OutboxKindBaseMergeRead:
			return fmt.Errorf("fixture could not finish the completed durable read")
		case record.OutboxKindBaseRecheck:
		default:
			return nil
		}
		testwait.Eventually(t, "the first GitHub batch to drain before failing discovery finish", func() bool {
			return rig.queries.Load() > 0 && rig.ended()
		})
		return fmt.Errorf("fixture could not finish discovery after the batch drained")
	}
	applyFact(t, pool, "github", "push-discovery-before-finish-failure",
		intake.BasePush{Repo: "acme/widgets", Branch: "main", After: "main-2"}, rig.w.handlers...)
	now = time.Now().UTC()
	runDue := func(kind record.OutboxKind) int {
		t.Helper()
		rows, err := runner.listDue(ctx, "", []record.OutboxKind{kind}, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if err := runner.runRow(ctx, row); err != nil {
				t.Fatal(err)
			}
		}
		return len(rows)
	}
	if got := runDue(record.OutboxKindBaseRecheck); got != 1 {
		t.Fatalf("the push queued %d discovery jobs, want one", got)
	}
	if got := runDue(record.OutboxKindBaseMergeRead); got != 1 {
		t.Fatalf("discovery queued %d durable read jobs, want one", got)
	}
	testwait.Eventually(t, "the first batch to drain", func() bool {
		return rig.queries.Load() > 0 && rig.ended()
	})
	first := recordedPull(t, pool, "CAPTURE-1")
	if rig.queries.Load() != 1 || first.ConflictRead == nil || first.ConflictingHead != "" ||
		first.StateReadAt.IsZero() || first.EvidenceReadAt.IsZero() {
		t.Fatalf("first batch: queries=%d, first conflict=%+v, confirmed=%q, evidence=%s, state=%s",
			rig.queries.Load(), first.ConflictRead, first.ConflictingHead, first.EvidenceReadAt, first.StateReadAt)
	}

	now = now.Add(2*outboxLease + time.Minute)
	ladder.Advance(2*outboxLease + time.Minute)
	replayed := runDue(record.OutboxKindBaseRecheck)
	runner.failFinish = nil
	if got := runDue(record.OutboxKindBaseMergeRead); got != 1 {
		t.Fatalf("the failed read finish left %d durable read jobs to reclaim, want one", got)
	}
	testwait.Eventually(t, "any replayed batch to drain", rig.ended)
	after := recordedPull(t, pool, "CAPTURE-1")
	if got := rig.queries.Load(); got != 1 {
		t.Errorf("GitHub was queried %d times after reclaiming %d discovery rows, want one query total", got, replayed)
	}
	if !after.StateReadAt.Equal(first.StateReadAt) || !after.EvidenceReadAt.Equal(first.EvidenceReadAt) {
		t.Errorf("discovery replay rewrote state %s -> %s and evidence %s -> %s",
			first.StateReadAt, after.StateReadAt, first.EvidenceReadAt, after.EvidenceReadAt)
	}
	if after.ConflictingHead != "" || after.ConflictRead == nil {
		t.Errorf("discovery replay matured the tentative conflict: confirmed=%q, first=%+v", after.ConflictingHead, after.ConflictRead)
	}
}

func TestABaseMergeabilityAnswerCannotApplyAfterItsReadLeaseIsReclaimed(t *testing.T) {
	t.Parallel()
	checkReclaimedBaseMergeabilityRead(t, false)
}

func TestABaseMergeabilityReadRemembersNoAnswerAfterReclaim(t *testing.T) {
	t.Parallel()
	checkReclaimedBaseMergeabilityRead(t, true)
}

func checkReclaimedBaseMergeabilityRead(t *testing.T, replayNoAnswer bool) {
	t.Helper()
	ctx := testwait.Context(t)
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Merging, "retro", "U")
	onWire := make(chan struct{})
	reply := make(chan struct{})
	release := sync.OnceFunc(func() { close(reply) })
	defer release()
	rig := newBatchRig(t, pool, func(query int32, asked []int, _ http.Header) (int, string) {
		if query == 1 {
			close(onWire)
			<-reply
			return http.StatusOK, batchAnswer(t, asked, batchNode(86, "head-86", "CONFLICTING", "DIRTY"))
		}
		return http.StatusOK, batchAnswer(t, asked)
	})
	applyFact(t, pool, "github", "push-for-reclaimed-answer",
		intake.BasePush{Repo: "acme/widgets", Branch: "main", After: "main-2"}, rig.w.handlers...)
	runner := rig.w.newOutbox(nil, nil, nil, nil, false)
	runner.engine = rig.w.engine
	now := time.Now().UTC()
	discovery := []record.OutboxKind{record.OutboxKindBaseRecheck}
	rows, err := runner.listDue(ctx, "", discovery, now)
	if err != nil || len(rows) != 1 {
		t.Fatalf("find discovery: got %d rows, error %v, want one", len(rows), err)
	}
	if err := runner.runRow(ctx, rows[0]); err != nil {
		t.Fatal(err)
	}
	now = time.Now().UTC()
	reads := []record.OutboxKind{record.OutboxKindBaseMergeRead}
	rows, err = runner.listDue(ctx, "", reads, now)
	if err != nil || len(rows) != 1 {
		t.Fatalf("find durable read: got %d rows, error %v, want one", len(rows), err)
	}
	claim := func(at time.Time) record.OutboxRow {
		t.Helper()
		var row record.OutboxRow
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var ok bool
			var err error
			row, ok, err = runner.records.ClaimRow(ctx, tx, rows[0].ID, at, outboxLease)
			if err == nil && !ok {
				return fmt.Errorf("the expected read lease was not claimable")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return row
	}
	old := claim(now)
	stale := make(chan error, 1)
	go func() { stale <- runner.execute(ctx, old) }()
	testwait.Receive(t, "the old worker's GitHub request to leave", onWire)

	newer := claim(now.Add(2 * outboxLease))
	if old.LeaseToken == newer.LeaseToken {
		t.Fatal("reclaiming the read did not replace its lease")
	}
	before := recordedPull(t, pool, "CAPTURE-1")
	if replayNoAnswer {
		replacement := readRuntime(pool, rig.w.githubAPI, quietLogger())
		go replacement.readMergeStates(ctx)
		replacementRunner := replacement.newOutbox(nil, nil, nil, nil, false)
		if err := replacementRunner.execute(ctx, newer); err != nil {
			t.Fatalf("the replacement worker could not complete its no-answer read: %v", err)
		}
		before = recordedPull(t, pool, "CAPTURE-1")
		if rig.queries.Load() != 2 || !before.StateReadAt.IsZero() || before.ConflictRead != nil {
			t.Fatalf("the new worker did not finish an unanswered read: queries=%d state=%s conflict=%+v",
				rig.queries.Load(), before.StateReadAt, before.ConflictRead)
		}
		again := claim(now.Add(4 * outboxLease))
		if err := replacementRunner.execute(ctx, again); err != nil {
			t.Fatalf("resume the job after its unanswered target completed: %v", err)
		}
		if got := rig.queries.Load(); got != 2 {
			t.Errorf("reclaiming the unanswered target made %d queries total, want only the old and replacement attempts", got)
		}
		var saved string
		if err := pool.QueryRow(ctx, `select outcome from base_merge_read_outcomes where outbox_id = $1 and repo = $2 and number = $3`,
			again.ID, "acme/widgets", 86).Scan(&saved); err != nil || saved != "no_answer" {
			t.Errorf("the reclaimed job stored outcome %q, want no_answer, error %v", saved, err)
		}
		if !slices.Equal(newer.Payload, again.Payload) {
			t.Errorf("completing the target changed the job payload: %s -> %s", newer.Payload, again.Payload)
		}
	} else {
		payload, err := record.DecodeOutboxPayload(newer)
		work, ok := payload.(record.BaseMergeRead)
		if err != nil || !ok || len(work.Pulls) != 1 || work.Pulls[0].Outcome != "" {
			t.Fatalf("the replacement lease does not hold a pending target: payload %+v, error %v", payload, err)
		}
	}
	release()
	if err := testwait.Receive(t, "the old worker to receive its delayed response", stale); !errors.Is(err, record.ErrOutboxLeaseLost) {
		t.Errorf("the old worker returned %v, want ErrOutboxLeaseLost", err)
	}
	testwait.Eventually(t, "the old worker's one-shot batch to drain", rig.ended)
	after := recordedPull(t, pool, "CAPTURE-1")
	if !after.StateReadAt.Equal(before.StateReadAt) || !after.EvidenceReadAt.Equal(before.EvidenceReadAt) ||
		after.ConflictRead != nil || after.ConflictingHead != "" || after.BaseMoved != before.BaseMoved {
		t.Fatalf("reclaimed answer rewrote the pull request: state %s -> %s, evidence %s -> %s, base %q -> %q, tentative conflict %+v, confirmed %q",
			before.StateReadAt, after.StateReadAt, before.EvidenceReadAt, after.EvidenceReadAt,
			before.BaseMoved, after.BaseMoved, after.ConflictRead, after.ConflictingHead)
	}
}

func TestAnUnappliedOrdinaryReadLeavesTheDurableBaseTargetPending(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := testwait.Context(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	var activity atomic.Int32
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/acme/widgets/pulls/86":
			_, _ = io.WriteString(w, `{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"newer"},"mergeable":true,"mergeable_state":"clean"}`)
		case strings.HasSuffix(r.URL.Path, "/activity"):
			activity.Add(1)
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"You have exceeded a secondary rate limit."}`)
		default:
			t.Errorf("unexpected GitHub request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}})
	w := readRuntime(pool, api, quietLogger())
	row, work := claimBaseReviewRead(t, ctx, w)
	done := make(chan error, 1)
	go func() { done <- w.readDurableBaseBatch(ctx, row, work) }()
	pull := ownWork("CAPTURE-1")
	testwait.Eventually(t, "the durable target to queue without starting its GitHub query", func() bool {
		key, _ := w.heldUnder(pull)
		return key != ""
	})
	_ = w.climbMergeState(ctx, pull)
	if pr := recordedPull(t, pool, "CAPTURE-1"); activity.Load() != 1 || pr.HeadSHA != "head-86" || pr.StateReadAt.After(pr.MergeReadFence) {
		t.Fatalf("the refused activity read did not leave the old head and unsatisfied fence: %d requests, head %q, read %s, fence %s",
			activity.Load(), pr.HeadSHA, pr.StateReadAt, pr.MergeReadFence)
	}
	if err := testwait.Receive(t, "the durable waiter to report the abandoned target", done); err == nil {
		t.Fatal("the durable read reported success without an outcome or a recorded observation after its fence")
	}
}

func TestARateLimitedBaseReadCannotReaskAfterLeaseOrFenceChanges(t *testing.T) {
	t.Parallel()
	for _, changed := range []string{"lease", "fence"} {
		t.Run(changed, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			pool := isolatedOutboxPool(t)
			seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
			if _, err := pool.Exec(ctx, `update pull_requests set merge_state = 'blocked', mergeability = 'UNKNOWN',
				null_mergeable_reads = 1, null_mergeable_since = now(), state_read_at = now(), evidence_read_at = now()
				where issue = 'CAPTURE-1'`); err != nil {
				t.Fatal(err)
			}
			w := readRuntime(pool, "", quietLogger())
			row, work := claimBaseReviewRead(t, ctx, w)
			requests, err := w.queueDurableBaseBatch(ctx, row, work)
			if err != nil || len(requests) != 1 {
				t.Fatalf("queue the leased target: %d requests, error %v", len(requests), err)
			}
			pull := requests[0].pull
			key, _ := w.heldUnder(pull)
			old := baseReading{pull: pull, owed: w.baseReads[key].owed[pull], pr: *recordedPull(t, pool, "CAPTURE-1")}
			if changed == "lease" {
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					next, ok, err := w.records.ClaimRow(ctx, tx, row.ID, time.Now().Add(2*outboxLease), outboxLease)
					if err == nil && (!ok || row.LeaseToken == next.LeaseToken) {
						return errors.New("the next worker did not reclaim the read")
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				applyFact(t, pool, "github", "advance-base-during-rate-limit",
					intake.BasePush{Repo: work.Repo, Branch: work.Branch, After: "main-3"}, w.handlers...)
				if pr := recordedPull(t, pool, "CAPTURE-1"); !pr.MergeReadFence.After(old.pr.MergeReadFence) || pr.HeadSHA != old.pr.HeadSHA {
					t.Fatalf("the second push did not move the fence while holding the head: %+v", pr)
				}
			}
			w.sendBack(ctx, key, old, errors.New("rate limited"), time.Second, false, true)
			var asked int
			if err := pool.QueryRow(ctx, `select count(*) from processed_events where source = 'github' and event_id like 'merge-state-unread:%'`).Scan(&asked); err != nil {
				t.Fatal(err)
			}
			if asked != 0 {
				t.Fatalf("the refused answer asked the round again %d times after its %s changed", asked, changed)
			}
		})
	}
}

func claimBaseReviewRead(t *testing.T, ctx context.Context, w *workflowRuntime) (record.OutboxRow, record.BaseMergeRead) {
	t.Helper()
	applyFact(t, w.pool, "github", "push-for-base-review-read",
		intake.BasePush{Repo: "acme/widgets", Branch: "main", After: "main-2"}, w.handlers...)
	runner := w.newOutbox(nil, nil, nil, nil, false)
	runner.engine = w.engine
	discovery, err := runner.listDue(ctx, "", []record.OutboxKind{record.OutboxKindBaseRecheck}, runner.now())
	if err != nil || len(discovery) != 1 {
		t.Fatalf("find one discovery row: %d rows, error %v", len(discovery), err)
	}
	if err := runner.runRow(ctx, discovery[0]); err != nil {
		t.Fatal(err)
	}
	due, err := runner.listDue(ctx, "", []record.OutboxKind{record.OutboxKindBaseMergeRead}, runner.now())
	if err != nil || len(due) != 1 {
		t.Fatalf("find one read row: %d rows, error %v", len(due), err)
	}
	var row record.OutboxRow
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var ok bool
		var err error
		row, ok, err = w.records.ClaimRow(ctx, tx, due[0].ID, time.Now(), outboxLease)
		if err == nil && !ok {
			return errors.New("the read job was not claimable")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	payload, err := record.DecodeOutboxPayload(row)
	work, ok := payload.(record.BaseMergeRead)
	if err != nil || !ok || len(work.Pulls) != 1 {
		t.Fatalf("read job does not have one base mergeability target: %+v, error %v", payload, err)
	}
	return row, work
}

func TestADeclinedLeasedAnswerCannotCompleteItsDurableTarget(t *testing.T) {
	t.Parallel()
	for _, answerState := range []string{"draft", "closed"} {
		t.Run(answerState, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			pool := isolatedOutboxPool(t)
			seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
			w := readRuntime(pool, "", quietLogger())
			row, work := claimBaseReviewRead(t, ctx, w)
			requests, err := w.queueDurableBaseBatch(ctx, row, work)
			if err != nil || len(requests) != 1 {
				t.Fatalf("queue the leased target: %d requests, error %v", len(requests), err)
			}
			pull := requests[0].pull
			key, _ := w.heldUnder(pull)
			reading := baseReading{pull: pull, owed: w.baseReads[key].owed[pull], pr: *recordedPull(t, pool, "CAPTURE-1")}
			readAt := reading.pr.MergeReadFence.Add(time.Second)
			answer := githubPullRequest{
				Number: 86, State: "open", MergeableState: "draft", UpdatedAt: readAt,
			}
			answer.Head.SHA, answer.Base.Ref = reading.pr.HeadSHA, reading.pr.Base
			if answerState == "closed" {
				answer.State, answer.ClosedAt = "closed", readAt
			}
			if _, err := pool.Exec(ctx, `update pull_requests set draft = false, draft_changed_at = $1,
				head_updated_at = $1 where issue = 'CAPTURE-1'`, readAt.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			applied, _, err := w.takeLeasedBaseAnswer(ctx, reading, githubrest.Client{}, answer, readAt)
			if err == nil || applied {
				t.Errorf("a declined %s answer applied=%t, error %v, want a retry", answerState, applied, err)
			}
			var outcomes int
			if err := pool.QueryRow(ctx, `select count(*) from base_merge_read_outcomes where outbox_id = $1`, row.ID).Scan(&outcomes); err != nil {
				t.Fatal(err)
			}
			if pr := recordedPull(t, pool, "CAPTURE-1"); outcomes != 0 || pr.State != record.PullRequestOpen ||
				!pr.MergeReadFence.Equal(reading.pr.MergeReadFence) || pr.StateReadAt.After(pr.MergeReadFence) {
				t.Fatalf("declined %s answer: outcomes=%d state=%s read=%s fence=%s; want the open target to remain pending",
					answerState, outcomes, pr.State, pr.StateReadAt, pr.MergeReadFence)
			}
		})
	}
}

func TestALeasedBaseAnswerRespectsObservationOrder(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name           string
		observedAfter  time.Duration
		wantState      record.MergeState
		wantReadOffset time.Duration
	}{
		{name: "later answer applies", observedAfter: -time.Second, wantState: record.MergeStateDirty},
		{name: "earlier answer leaves newer fact", observedAfter: time.Second, wantState: record.MergeStateClean, wantReadOffset: time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedOnMain(t, pool, "CAPTURE-1", 86, phase.Merging, "retro", "U")
			onWire, reply := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(reply) })
			defer release()
			rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
				close(onWire)
				<-reply
				return http.StatusOK, batchAnswer(t, asked, batchNode(86, "head-86", "CONFLICTING", "DIRTY"))
			})
			at := time.Now().UTC().Truncate(time.Microsecond).Add(time.Minute)
			rig.w.mergeStateClock = clocktest.New(at)
			pushOntoMain(t, pool, rig.w, "main-2")
			testwait.Receive(t, "the leased GitHub request to start", onWire)

			fence := recordedPull(t, pool, "CAPTURE-1").MergeReadFence
			observedAt := at.Add(test.observedAfter)
			applyFact(t, pool, "github", "competing-clean-observation", intake.PullRequestMergeability{
				Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "head-86",
				Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: observedAt,
			}, rig.w.handlers...)
			before := recordedPull(t, pool, "CAPTURE-1")
			if fence.IsZero() || !at.After(fence) || !before.StateReadAt.Equal(observedAt) || !before.StateReadAt.After(fence) ||
				!before.MergeReadFence.Equal(fence) || before.MergeState != record.MergeStateClean {
				t.Fatalf("the competing clean observation did not land beyond the unchanged fence: %+v", before)
			}
			release()
			testwait.Eventually(t, "the leased answer to finish", rig.ended)
			after := recordedPull(t, pool, "CAPTURE-1")
			if wantAt := at.Add(test.wantReadOffset); after.MergeState != test.wantState ||
				!after.StateReadAt.Equal(wantAt) || !after.EvidenceReadAt.Equal(wantAt) {
				t.Fatalf("stored state %s read at %s, evidence at %s, want %s read and evidenced at %s",
					after.MergeState, after.StateReadAt, after.EvidenceReadAt, test.wantState, wantAt)
			}
			if n := rig.queries.Load(); n != 1 {
				t.Fatalf("GitHub was queried %d times, want one held answer", n)
			}
		})
	}
}

func TestAFailingBaseReadReturnsItsDocumentLaneToTheOutbox(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		status     int
		body       string
		retryAfter time.Duration
	}{
		{name: "persistent query failure", status: http.StatusServiceUnavailable, body: `{"message":"upstream unavailable"}`},
		{name: "persistent rate limit", status: http.StatusForbidden, body: `{"message":"You have exceeded a secondary rate limit."}`, retryAfter: 90 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			seedOnMain(t, pool, "CAPTURE-1", 86, phase.Merging, "retro", "U")
			seedOnMain(t, pool, "CAPTURE-2", 87, phase.Merging, "retro", "V")
			var asked [][]int
			var mu sync.Mutex
			var recovered atomic.Bool
			api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				numbers := readMergeQuery(t, r, nil)
				mu.Lock()
				asked = append(asked, numbers)
				mu.Unlock()
				switch {
				case slices.Equal(numbers, []int{86}):
					_, _ = io.WriteString(w, batchAnswer(t, numbers))
				case !recovered.Load():
					if tc.retryAfter != 0 {
						w.Header().Set("Retry-After", strconv.Itoa(int(tc.retryAfter.Seconds())))
					}
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				default:
					_, _ = io.WriteString(w, batchAnswer(t, numbers, batchNode(87, "head-87", "MERGEABLE", "BLOCKED")))
				}
			}})
			w := readRuntime(pool, api, quietLogger())
			w.baseChunk = 1
			repo := ghrepo.MustParse("acme/widgets")
			clock := clocktest.New(time.Now().UTC().Truncate(time.Microsecond).Add(time.Second))
			w.mergeStateClock = clock
			w.queryGate(implementScope(repo)).clock = clock

			applyFact(t, pool, "github", "push-before-base-read-failure",
				intake.BasePush{Repo: repo.String(), Branch: "main", After: "main-2"}, w.handlers...)
			runner := w.newOutbox(nil, nil, nil, nil, false)
			runner.engine = w.engine
			due := func(kind record.OutboxKind) record.OutboxRow {
				t.Helper()
				rows, err := runner.listDue(ctx, "", []record.OutboxKind{kind}, runner.now())
				if err != nil || len(rows) != 1 {
					t.Fatalf("find due %s: got %d rows, error %v, want one", kind, len(rows), err)
				}
				return rows[0]
			}
			if err := runner.runRow(ctx, due(record.OutboxKindBaseRecheck)); err != nil {
				t.Fatal(err)
			}
			row := due(record.OutboxKindBaseMergeRead)
			startRead := func(row record.OutboxRow) (<-chan error, []baseRequest) {
				t.Helper()
				started := make(chan []baseRequest, 1)
				ended := make(chan error, 1)
				runner.readBaseBatch = func(ctx context.Context, claimed record.OutboxRow, work record.BaseMergeRead) error {
					requests, err := w.queueDurableBaseBatch(ctx, claimed, work)
					started <- requests
					if err != nil {
						return err
					}
					return waitBaseFirstReads(ctx, requests)
				}
				go func() { ended <- runner.runRow(ctx, row) }()
				return ended, testwait.Receive(t, "the leased outbox work to queue its targets", started)
			}
			ended, requests := startRead(row)
			if len(requests) != 2 {
				t.Fatalf("queued %d first reads, want both targets", len(requests))
			}
			key := baseReadKey(repo, "main")
			const ladderReads = 5
			for read := 1; read <= ladderReads; read++ {
				clock.Advance(30 * time.Minute)
				w.readBase(ctx, key)
				if read < ladderReads {
					select {
					case <-requests[1].first.done:
						t.Fatalf("the durable target returned its lane after read %d, want it held until read %d", read, ladderReads)
					default:
					}
				}
			}
			select {
			case <-requests[1].first.done:
			default:
				t.Fatal("the repeatedly failed target still held the document-lane waiter after the last read")
			}
			if err := testwait.Receive(t, "the document row to return and schedule a retry", ended); err != nil {
				t.Fatal(err)
			}
			var next time.Time
			var lastError, lease string
			var attempts int
			if err := pool.QueryRow(ctx, `select next_at, attempts, last_error, lease_token from outbox where id = $1`, row.ID).
				Scan(&next, &attempts, &lastError, &lease); err != nil {
				t.Fatal(err)
			}
			if attempts != 1 || lease != "" || !strings.Contains(lastError, strconv.Itoa(tc.status)) ||
				next.Before(row.NextAt.Add(tc.retryAfter)) {
				t.Fatalf("retry stored attempts %d, lease %q, next %s, cause %q", attempts, lease, next, lastError)
			}
			if _, active := w.heldUnder(ownWork("CAPTURE-2")); active != 0 {
				t.Fatal("the exhausted durable target stayed in the batch queue")
			}
			recovered.Store(true)
			runner.now = func() time.Time { return next.Add(time.Second) }
			retried, queuedAgain := startRead(due(record.OutboxKindBaseMergeRead))
			if len(queuedAgain) != 1 || queuedAgain[0].pull != ownWork("CAPTURE-2") {
				t.Fatalf("after reclaim, queued %+v, want only the failed target 87", queuedAgain)
			}
			clock.Advance(30 * time.Minute)
			w.readBase(ctx, key)
			if err := testwait.Receive(t, "the retried document row to finish", retried); err != nil {
				t.Fatal(err)
			}
			if pr := recordedPull(t, pool, "CAPTURE-2"); pr.MergeState != record.MergeStateBlocked {
				t.Fatalf("the retried answer recorded %s, want blocked", pr.MergeState)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(asked) != ladderReads+2 || !slices.Equal(asked[0], []int{86}) || slices.ContainsFunc(asked[1:], func(numbers []int) bool {
				return !slices.Equal(numbers, []int{87})
			}) {
				t.Fatalf("GitHub was asked for %v, want 86 once and 87 until it recovers", asked)
			}
		})
	}
}

func TestABaseDiscoveryKeepsItsJobWhenTheDurableReadCannotBeSaved(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Reviewing, "needs_review", "U")
	w := readRuntime(pool, "", quietLogger())
	applyFact(t, pool, "github", "push-before-base-read-insert-refusal",
		intake.BasePush{Repo: "acme/widgets", Branch: "main", After: "main-2"}, w.handlers...)
	if _, err := pool.Exec(ctx, `create function fail_base_read_insert() returns trigger language plpgsql as $$
		begin
			if new.kind = 'base_merge_read' then
				raise exception 'fixture blocked the read job insert';
			end if;
			return new;
		end;
		$$;
		create trigger fail_base_read_insert before insert on outbox
		for each row execute function fail_base_read_insert()`); err != nil {
		t.Fatal(err)
	}
	runner := w.newOutbox(nil, nil, nil, nil, false)
	runner.engine = w.engine
	now := runner.now()
	runner.now = func() time.Time { return now }
	discovery := []record.OutboxKind{record.OutboxKindBaseRecheck}
	rows, err := runner.listDue(ctx, "", discovery, now)
	if err != nil || len(rows) != 1 {
		t.Fatalf("before injecting failure: got %d discovery rows, error %v, want one", len(rows), err)
	}
	if err := runner.runRow(ctx, rows[0]); err != nil {
		t.Fatal(err)
	}
	var retryAt time.Time
	if err := pool.QueryRow(ctx, `select next_at from outbox where id = $1 and attempts = 1
		and last_error like '%fixture blocked the read job insert%'`, rows[0].ID).Scan(&retryAt); err != nil {
		t.Fatalf("the discovery lease was not retained for retry: %v", err)
	}
	reads := []record.OutboxKind{record.OutboxKindBaseMergeRead}
	if jobs, err := runner.listDue(ctx, "", reads, retryAt); err != nil || len(jobs) != 0 {
		t.Fatalf("after the failed insert got %d read jobs, error %v, want none", len(jobs), err)
	}
	if _, err := pool.Exec(ctx, "drop trigger fail_base_read_insert on outbox"); err != nil {
		t.Fatal(err)
	}
	now = retryAt
	if err := runner.runRow(ctx, rows[0]); err != nil {
		t.Fatal(err)
	}
	if jobs, err := runner.listDue(ctx, "", reads, now); err != nil || len(jobs) != 1 {
		t.Fatalf("after retry got %d read jobs, error %v, want one", len(jobs), err)
	}
	if jobs, err := runner.listDue(ctx, "", discovery, now.Add(2*outboxLease)); err != nil || len(jobs) != 0 {
		t.Fatalf("after retry got %d reclaimable discovery jobs, error %v, want none", len(jobs), err)
	}
}

func TestAnUnknownAnswerReadsTheBaseBatchAgainOnTheLadder(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	rig := newBatchRig(t, pool, func(query int32, asked []int, _ http.Header) (int, string) {
		first := batchNode(86, "head-86", "UNKNOWN", "UNKNOWN")
		if query > mergeStateLadderReads {
			first = batchNode(86, "head-86", "MERGEABLE", "BLOCKED")
		}
		second := batchNode(87, "head-87", "MERGEABLE", "CLEAN")
		if query == 1 {
			second = batchNode(87, "head-87", "UNKNOWN", "UNKNOWN")
		}
		return http.StatusOK, batchAnswer(t, asked, first, second)
	})

	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.Eventually(t, "the read after the climb to answer 86 and the batch to end", func() bool {
		return recordedPull(t, pool, "CAPTURE-1").MergeState == record.MergeStateBlocked && rig.ended()
	})
	asked := rig.askedOf()
	want := [][]int{{86, 87}, {86, 87}, {86}, {86}, {86}, {86}}
	if len(asked) != len(want) {
		t.Fatalf("GitHub was asked for %v, want %v: the climb's five reads, each of what is still owed, and one read after it", asked, want)
	}
	for i := range want {
		if !slices.Equal(asked[i], want[i]) {
			t.Fatalf("GitHub was asked for %v, want %v", asked, want)
		}
	}
	if got := rig.rest.Load(); got != 0 {
		t.Fatalf("GitHub was read %d times over REST, want none", got)
	}
	if pr := recordedPull(t, pool, "CAPTURE-2"); pr.MergeState != record.MergeStateClean || pr.Mergeability != record.MergeabilityMergeable {
		t.Fatalf("87 holds %s/%s, want GitHub's MERGEABLE/clean from the second read", pr.Mergeability, pr.MergeState)
	}
	follows := loggedLines(t, rig.logs.String(), followReadLine)
	if len(follows) != 1 || follows[0]["issue"] != "CAPTURE-1" || follows[0]["attempt"] != float64(1) ||
		follows[0]["wait"] != float64(2*readRigWait) || follows[0]["answered"] != string(record.MergeStateBlocked) || follows[0]["head"] != "head-86" {
		t.Fatalf("the reads after the climb logged %v, want one for CAPTURE-1, after twice the ladder's wait, answering blocked", follows)
	}
	mark := rig.queries.Load()
	laddersReturned(t, "the ladder of main's batch to return")
	if got := rig.queries.Load(); got != mark || !rig.ended() {
		t.Fatalf("GitHub was queried %d times after the batch ended (ended %t), want none", got-mark, rig.ended())
	}
	if testwait.Holds(2*mergeStateFollowWaits*readRigWait, testwait.Poll, func() bool { return rig.queries.Load() != mark }) {
		t.Fatalf("GitHub was queried %d times after the batch ended, want none", rig.queries.Load()-mark)
	}
}

func TestABatchAnswerIsStampedWithItsOwnChunksTime(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	second := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	releaseSecond := func() { once.Do(func() { close(release) }) }
	t.Cleanup(releaseSecond)
	rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
		if slices.Contains(asked, 86) {
			return http.StatusOK, batchAnswer(t, asked, batchNode(86, "head-86", "MERGEABLE", "CLEAN"))
		}
		nudge(second)
		<-release
		return http.StatusOK, batchAnswer(t, asked, batchNode(87, "head-87", "MERGEABLE", "BLOCKED"))
	})
	rig.w.baseChunk = 1

	pushOntoMain(t, pool, rig.w, "main-2")
	select {
	case <-second:
	case <-time.After(30 * time.Second):
		t.Fatalf("the batch asked for no second chunk")
	}
	applyFact(t, pool, "github", "newer-read-of-86", intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main",
		HeadSHA: "head-86", Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, ReadAt: time.Now().UTC()}, rig.w.handlers...)
	releaseSecond()
	testwait.Eventually(t, "the second chunk's answer to be recorded and the batch to end", func() bool {
		return recordedPull(t, pool, "CAPTURE-2").MergeState == record.MergeStateBlocked && rig.ended()
	})
	pr := recordedPull(t, pool, "CAPTURE-1")
	if pr.Mergeability != record.MergeabilityConflicting || pr.MergeState != record.MergeStateDirty || pr.ConflictRead == nil || pr.ConflictRead.Head != "head-86" {
		t.Fatalf("86 holds %s/%s with first read %+v, want the newer CONFLICTING read standing: the first chunk's answer is older than it",
			pr.Mergeability, pr.MergeState, pr.ConflictRead)
	}
}

func TestABaseBatchReadCarriesTheBaseCommitGitHubNames(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
		return http.StatusOK, batchAnswer(t, asked, batchNode(86, "head-86", "MERGEABLE", "CLEAN"), batchNode(87, "head-87", "CONFLICTING", "DIRTY"))
	})
	facts := &outboxFactHandler{}
	rig.w.handlers = append(rig.w.handlers, facts)

	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.Eventually(t, "both answers applied and the batch ended", func() bool {
		return len(mergeabilityFacts(facts)) >= 2 && rig.ended()
	})
	want := map[int]record.Mergeability{86: record.MergeabilityMergeable, 87: record.MergeabilityConflicting}
	answered := map[int]bool{}
	for _, read := range mergeabilityFacts(facts) {
		if read.Mergeable != want[read.Number] || read.HeadSHA != fmt.Sprintf("head-%d", read.Number) || read.Base != "main" || read.BaseSHA != answeredBase {
			t.Errorf("the batch applied %+v for #%d, want %s of head-%d on main at base commit %s", read, read.Number, want[read.Number], read.Number, answeredBase)
		}
		answered[read.Number] = true
	}
	if !answered[86] || !answered[87] {
		t.Fatalf("the batch applied answers for %v, want both 86 and 87", answered)
	}
}

func TestAFailedChunkKeepsTheChunksReadBeforeIt(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	rig := newBatchRig(t, pool, func(query int32, asked []int, _ http.Header) (int, string) {
		if query == 2 {
			return http.StatusBadGateway, `{"message":"Server Error"}`
		}
		return http.StatusOK, batchAnswer(t, asked, batchNode(86, "head-86", "MERGEABLE", "BLOCKED"), batchNode(87, "head-87", "MERGEABLE", "CLEAN"))
	})
	rig.w.baseChunk = 1

	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.Eventually(t, "both pull requests answered and the batch ended", func() bool {
		return recordedPull(t, pool, "CAPTURE-1").MergeState == record.MergeStateBlocked &&
			recordedPull(t, pool, "CAPTURE-2").MergeState == record.MergeStateClean && rig.ended()
	})
	if asked := rig.askedOf(); len(asked) != 3 || !slices.Equal(asked[0], []int{86}) || !slices.Equal(asked[1], []int{87}) || !slices.Equal(asked[2], []int{87}) {
		t.Fatalf("GitHub was asked for %v, want [86], the failed [87] and [87] again: 86's answer was kept", asked)
	}
}

func TestAChunkGitHubCannotAnswerWholeIsAskedAgainOnePullRequestAtATime(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
		if len(asked) > 1 {
			return http.StatusBadGateway, timedOutAnswer
		}
		return http.StatusOK, batchAnswer(t, asked, batchNode(86, "head-86", "MERGEABLE", "BLOCKED"), batchNode(87, "head-87", "MERGEABLE", "CLEAN"))
	})

	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.Eventually(t, "both pull requests answered and the batch ended", func() bool {
		return recordedPull(t, pool, "CAPTURE-1").MergeState == record.MergeStateBlocked &&
			recordedPull(t, pool, "CAPTURE-2").MergeState == record.MergeStateClean && rig.ended()
	})
	if asked := rig.askedOf(); len(asked) != 3 || !slices.Equal(asked[0], []int{86, 87}) || !slices.Equal(asked[1], []int{86}) || !slices.Equal(asked[2], []int{87}) {
		t.Fatalf("GitHub was asked for %v, want [86 87] and, after its 502, [86] and [87] in the same read", asked)
	}
}

func TestAFailedBatchReadKeepsItsRequestsAndReadsThemAgain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	held := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	releaseFailure := func() { once.Do(func() { close(release) }) }
	t.Cleanup(releaseFailure)
	rig := newBatchRig(t, pool, func(query int32, asked []int, _ http.Header) (int, string) {
		switch query {
		case 1:
			return http.StatusOK, batchAnswer(t, asked, batchNode(86, "head-86", "UNKNOWN", "UNKNOWN"))
		case 2:
			nudge(held)
			<-release
			return http.StatusOK, `{"data":null,"errors":[{"type":"INTERNAL","message":"Something went wrong while executing your query."}]}`
		}
		return http.StatusOK, batchAnswer(t, asked, batchNode(86, "head-86", "MERGEABLE", "BLOCKED"), batchNode(87, "head-87", "MERGEABLE", "CLEAN"))
	})
	rig.w.baseChunk = 1

	pushOntoMain(t, pool, rig.w, "main-2")
	select {
	case <-held:
	case <-time.After(30 * time.Second):
		t.Fatalf("the batch read no second chunk")
	}
	pushOntoMain(t, pool, rig.w, "main-3")
	releaseFailure()
	testwait.Eventually(t, "the reads after the failure to answer both and the batch to end", func() bool {
		return recordedPull(t, pool, "CAPTURE-1").MergeState == record.MergeStateBlocked &&
			recordedPull(t, pool, "CAPTURE-2").MergeState == record.MergeStateClean && rig.ended()
	})
	if failed := loggedMessages(t, rig.logs.String(), "github: read the merge state of the open pull requests on a base whose reads were asked for"); len(failed) != 1 {
		t.Fatalf("the batch logged %v, want the one failed read", failed)
	}
}

func TestAPullRequestGitHubLeavesOutOfAnAnswerKeepsTheOthersAnswered(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	rig := newBatchRig(t, pool, func(query int32, asked []int, _ http.Header) (int, string) {
		nodes := []map[string]any{batchNode(86, "head-86", "MERGEABLE", "BLOCKED")}
		if query > 1 {
			nodes = append(nodes, batchNode(87, "head-87", "MERGEABLE", "CLEAN"))
		}
		return http.StatusOK, batchAnswer(t, asked, nodes...)
	})

	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.Eventually(t, "both pull requests answered and the batch ended", func() bool {
		return recordedPull(t, pool, "CAPTURE-1").MergeState == record.MergeStateBlocked &&
			recordedPull(t, pool, "CAPTURE-2").MergeState == record.MergeStateClean && rig.ended()
	})
	if asked := rig.askedOf(); len(asked) != 2 || !slices.Equal(asked[0], []int{86, 87}) || !slices.Equal(asked[1], []int{87}) {
		t.Fatalf("GitHub was asked for %v, want [86 87] and then 87 alone: 86's answer beside 87's error was kept", asked)
	}
	left := loggedMessages(t, rig.logs.String(), "github: GitHub answered nothing for a pull request owed a merge-state read")
	if len(left) != 1 || left[0]["pullRequest"] != float64(87) || !strings.Contains(fmt.Sprint(left[0]["error"]), "Could not resolve") {
		t.Fatalf("the batch logged %v, want one line for 87 naming GitHub's error", left)
	}
}

func TestARateLimitedBatchReadWaitsWhatGitHubAsks(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	var mu sync.Mutex
	var at []time.Time
	rig := newBatchRig(t, pool, func(query int32, asked []int, header http.Header) (int, string) {
		mu.Lock()
		at = append(at, time.Now())
		mu.Unlock()
		if query == 1 {
			header.Set("Retry-After", "1")
			return http.StatusForbidden, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
		}
		return http.StatusOK, batchAnswer(t, asked, batchNode(86, "head-86", "MERGEABLE", "BLOCKED"))
	})

	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.Eventually(t, "86 answered after the limit and the batch ended", func() bool {
		return recordedPull(t, pool, "CAPTURE-1").MergeState == record.MergeStateBlocked && rig.ended()
	})
	mu.Lock()
	defer mu.Unlock()
	if len(at) != 2 || at[1].Sub(at[0]) < time.Second {
		t.Fatalf("GitHub was queried at %v, want twice, the second at least the second GitHub's Retry-After asked after the first", at)
	}
}

func TestAContextReadStopKeepsBatchAnswersAndLeavesLaterQueriesOwed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		retrySeconds int
		wantContexts int32
	}{
		{name: "GitHub rate limit", retrySeconds: 60, wantContexts: 1},
		{name: "token mint failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
			seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
			seedOnMain(t, pool, "CAPTURE-3", 88, phase.Testing, "testing", "W")
			armed := &armedFailure{}
			var counts, contexts atomic.Int32
			api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				asked := readMergeQuery(t, r, func(request batchRequest) {
					contexts.Add(1)
					if tc.retrySeconds == 0 || request.Variables.Head != "head-86" {
						t.Errorf("unexpected context read of %q", request.Variables.Head)
						http.Error(w, "unexpected context read", http.StatusBadRequest)
						return
					}
					w.Header().Set("Retry-After", strconv.Itoa(tc.retrySeconds))
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = io.WriteString(w, `{"message":"You have exceeded a secondary rate limit."}`)
				})
				if len(asked) == 0 {
					return
				}
				if counts.Add(1) == 1 && tc.retrySeconds == 0 {
					armed.on.Store(true)
				}
				if !slices.Equal(asked, []int{86, 87}) {
					t.Errorf("count query asked for %v, want only the first chunk [86 87]", asked)
				}
				_, _ = io.WriteString(w, eachAsked(t, asked, func(n int) map[string]any {
					head := fmt.Sprintf("head-%d", n)
					node := batchNode(n, head, "MERGEABLE", "BLOCKED")
					node["commits"] = rollupOf(head, "PENDING")
					return node
				}))
			}})
			w := readRuntime(pool, api, quietLogger())
			w.tokens = failingTokens{Tokens: w.tokens, armed: armed}
			w.baseChunk = 2
			w.mergeStateRetry = readRigWait
			clock := clocktest.New(time.Now().UTC())
			w.mergeStateClock = clock
			repo := ghrepo.MustParse("acme/widgets")
			key := baseReadKey(repo, "main")
			w.queueBaseReads(repo, "main", []baseRequest{{pull: ownWork("CAPTURE-1")}, {pull: ownWork("CAPTURE-2")}, {pull: ownWork("CAPTURE-3")}}, false)
			clock.Advance(2 * w.mergeStateWait())

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			w.readBase(ctx, key)
			if ctx.Err() != nil {
				t.Errorf("the base read waited on the installation hold instead of returning: %v", ctx.Err())
			}
			if counts.Load() != 1 || contexts.Load() != tc.wantContexts {
				t.Errorf("made %d count reads and %d context reads, want one count read and %d context reads", counts.Load(), contexts.Load(), tc.wantContexts)
			}
			for _, issue := range []string{"CAPTURE-1", "CAPTURE-2"} {
				pr := recordedPull(t, pool, issue)
				if pr.MergeState != record.MergeStateBlocked || pr.HeadChecks != record.HeadChecksUnread || pr.ReviewsRequested == nil {
					t.Errorf("%s: merge state = %s, checks = %q, review count = %v; want blocked with unread checks and the review count intact",
						issue, pr.MergeState, pr.HeadChecks, pr.ReviewsRequested)
				}
			}
			if pr := recordedPull(t, pool, "CAPTURE-3"); pr.MergeState != record.MergeStateClean {
				t.Errorf("the later chunk changed the third pull request to %s; want clean from its previous read", pr.MergeState)
			}
			wantDue := clock.Now().Add(max(4*w.mergeStateWait(), time.Duration(tc.retrySeconds)*time.Second))
			for _, issue := range []string{"CAPTURE-1", "CAPTURE-2", "CAPTURE-3"} {
				place, owed := w.baseReads[key].owed[ownWork(issue)]
				if !owed || place.attempt != 1 || !place.due.Equal(wantDue) {
					t.Errorf("%s: owed = %t, attempt = %d, due = %s; want one attempt and next read due %s",
						issue, owed, place.attempt, place.due, wantDue)
				}
			}
		})
	}
}

func TestAOneReadWhoseQueryReadNothingIsMadeByTheNextQuery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		first func(header http.Header) (int, string)
	}{
		{name: "a failed query", first: func(http.Header) (int, string) { return http.StatusBadGateway, `{"message":"Server Error"}` }},
		{name: "a rate limit", first: func(header http.Header) (int, string) {
			header.Set("Retry-After", "1")
			return http.StatusForbidden, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedOnMain(t, pool, "CAPTURE-1", 86, phase.Merging, "retro", "U")
			rig := newBatchRig(t, pool, func(query int32, asked []int, header http.Header) (int, string) {
				if query == 1 {
					return tc.first(header)
				}
				return http.StatusOK, batchAnswer(t, asked, batchNode(86, "head-86", "UNKNOWN", "UNKNOWN"))
			})

			pushOntoMain(t, pool, rig.w, "main-2")
			testwait.Eventually(t, "the batch to end", rig.ended)
			laddersReturned(t, "the ladder of main's batch to return")
			if got := rig.queries.Load(); got != 2 || !rig.ended() {
				t.Fatalf("GitHub was queried %d times (the batch ended %t), want twice: the first read nothing of the pull request, the second was its one read", got, rig.ended())
			}
			if testwait.Holds(2*mergeStateFollowWaits*rig.w.mergeStateWait(), testwait.Poll, func() bool { return rig.queries.Load() != 2 }) {
				t.Fatalf("GitHub was queried %d times, want twice: the first read nothing of the pull request, the second was its one read", rig.queries.Load())
			}
			if got := recordedPull(t, pool, "CAPTURE-1").MergeState; got != record.MergeStateUnknown {
				t.Fatalf("the record holds merge state %s, want unknown from the second query", got)
			}
		})
	}
}

func TestAOneReadSurvivesAFailedPullRequestRecordRead(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t, func(t *testing.T, pool *store.Pool) {
		seedOnMain(t, pool, "CAPTURE-1", 86, phase.Merging, "retro", "U")
	}, forever)
	armed := &armedFailure{}
	rig.w.records = failingPullRecords{Store: rig.w.records, armed: armed}
	rig.w.readOnceOnBase(*recordedPull(t, rig.pool, "CAPTURE-1"))

	ctx := context.Background()
	key := baseReadKey(ghrepo.MustParse("acme/widgets"), "main")
	if held, _ := rig.w.heldUnder(ownWork("CAPTURE-1")); held != key {
		t.Fatalf("CAPTURE-1 is held by %q, want %q before its read", held, key)
	}
	armed.on.Store(true)
	rig.w.readBase(ctx, key)
	if armed.on.Load() || rig.reads.Load() != 0 {
		t.Fatal("the first turn must fail to read the record and make no GitHub read")
	}
	rig.w.readBase(ctx, key)
	if got := rig.reads.Load(); got != 1 {
		t.Fatalf("GitHub was read %d times after the record recovered, want the one read still owed", got)
	}
	if held, _ := rig.w.heldUnder(ownWork("CAPTURE-1")); held != "" {
		t.Fatalf("CAPTURE-1 is still held by %q after its one read, want no batch", held)
	}
}

func TestARetargetedPullRequestIsFollowedOnTheBaseGitHubNames(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	rig := newBatchRig(t, pool, func(query int32, asked []int, _ http.Header) (int, string) {
		node := batchNode(86, "head-86", "UNKNOWN", "UNKNOWN")
		if query > 1 {
			node = batchNode(86, "head-86", "MERGEABLE", "BLOCKED")
		}
		node["baseRefName"] = "release"
		return http.StatusOK, batchAnswer(t, asked, node)
	})

	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.Eventually(t, "the pull request to be read on its new base and its reads to end", func() bool {
		return recordedPull(t, pool, "CAPTURE-1").MergeState == record.MergeStateBlocked && rig.ended()
	})
	if pr := recordedPull(t, pool, "CAPTURE-1"); pr.Base != "release" || pr.Mergeability != record.MergeabilityMergeable {
		t.Fatalf("86 is recorded on %q as %s, want GitHub's base release and its MERGEABLE", pr.Base, pr.Mergeability)
	}
	if got, queries := rig.rest.Load(), rig.queries.Load(); got != 0 || queries != 2 {
		t.Fatalf("86 was read %d times over REST in %d queries, want no REST read and two queries", got, queries)
	}
	moved := loggedMessages(t, rig.logs.String(), "github: GitHub holds a pull request owed a merge-state read on another base")
	onRelease := slices.DeleteFunc(loggedMessages(t, rig.logs.String(), "github: read the merge state of pull requests on a base by number"),
		func(line map[string]any) bool { return line["base"] != "release" })
	if len(moved) != 1 || moved[0]["now"] != "release" || len(onRelease) != 1 {
		t.Fatalf("the batch logged moves %v and reads on release %v, want one move to release and one read there, which answered blocked", moved, onRelease)
	}
}

func TestARetargetedPullRequestDoesNotBounceBetweenBases(t *testing.T) {
	t.Parallel()
	checkStaleRetargetDoesNotBounce(t, "release")
}

func TestAlternatingStaleRetargetHintsDoNotBounceBetweenBases(t *testing.T) {
	t.Parallel()
	checkStaleRetargetDoesNotBounce(t, "main")
}

func checkStaleRetargetDoesNotBounce(t *testing.T, evenHint string) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	recordCapture(t, pool, func(pr *record.PullRequest) { pr.HeadUpdatedAt = captureHeadUpdated })
	rig := newBatchRig(t, pool, func(query int32, asked []int, _ http.Header) (int, string) {
		node := batchNode(86, "head-elsewhere", "UNKNOWN", "UNKNOWN")
		node["baseRefName"] = "release"
		if query%2 == 0 {
			node["baseRefName"] = evenHint
		}
		node["updatedAt"] = captureHeadUpdated.Add(-time.Minute)
		return http.StatusOK, batchAnswer(t, asked, node)
	})

	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.Eventually(t, "three reads after the climb", func() bool {
		return len(loggedLines(t, rig.logs.String(), followReadLine)) >= 3
	})
	if pr := recordedPull(t, pool, "CAPTURE-1"); pr.Base != "main" || pr.HeadSHA != "head-86" {
		t.Fatalf("86 is recorded on %q at %q, want the record left on main at head-86: GitHub answered another head", pr.Base, pr.HeadSHA)
	}
	moved := loggedMessages(t, rig.logs.String(), "github: GitHub holds a pull request owed a merge-state read on another base")
	if len(moved) != 1 {
		t.Fatalf("the batch logged %d moves %v, want one move to release and none back", len(moved), moved)
	}
	rig.w.mergeStateMu.Lock()
	held := rig.w.baseReadOf[ownWork("CAPTURE-1")]
	rig.w.mergeStateMu.Unlock()
	if want := baseReadKey(ghrepo.MustParse("acme/widgets"), "release"); held != want {
		t.Fatalf("CAPTURE-1 is followed by %q, want %q", held, want)
	}
}

func TestAStaleRetargetKeepsTheLeaseUntilTheNewBaseAnswers(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	recordCapture(t, pool, func(pr *record.PullRequest) { pr.HeadUpdatedAt = captureHeadUpdated })
	readingRelease := make(chan struct{})
	release := make(chan struct{})
	letReleaseAnswer := sync.OnceFunc(func() { close(release) })
	rig := newBatchRig(t, pool, func(query int32, asked []int, _ http.Header) (int, string) {
		node := batchNode(86, "head-86", "MERGEABLE", "BLOCKED")
		node["baseRefName"] = "release"
		switch query {
		case 1:
			node = batchNode(86, "head-elsewhere", "UNKNOWN", "UNKNOWN")
			node["baseRefName"] = "release"
			node["updatedAt"] = captureHeadUpdated.Add(-time.Minute)
		case 2:
			close(readingRelease)
			select {
			case <-release:
			case <-t.Context().Done():
			}
		}
		return http.StatusOK, batchAnswer(t, asked, node)
	})
	t.Cleanup(letReleaseAnswer)

	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the read on release", func() bool {
		select {
		case <-readingRelease:
			return true
		default:
			return false
		}
	})
	applyFact(t, pool, "github", "unrelated-base-push", intake.BasePush{Repo: "acme/widgets", Branch: "unrelated", After: "unrelated-2"}, rig.w.handlers...)
	var rows int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind in ('base_recheck', 'base_merge_read')`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("while release is held, the outbox has %d base read jobs, want the original lease and no work for the unrelated push: %v", rows, err)
	}
	if pr := recordedPull(t, pool, "CAPTURE-1"); pr.Base != "main" || pr.HeadSHA != "head-86" || pr.StateReadAt.After(pr.MergeReadFence) {
		t.Fatalf("the stale answer changed the recorded pull or satisfied the fence: %+v", pr)
	}
	rig.w.followOnBase(*recordedPull(t, pool, "CAPTURE-1"))
	if held, _ := rig.w.heldUnder(ownWork("CAPTURE-1")); held != baseReadKey(ghrepo.MustParse("acme/widgets"), "release") {
		t.Fatalf("an ordinary read moved the held lease to %q, want it to remain on release", held)
	}

	letReleaseAnswer()
	testwait.Eventually(t, "the leased read to apply and leave the outbox", func() bool {
		pr := recordedPull(t, pool, "CAPTURE-1")
		err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind in ('base_recheck', 'base_merge_read')`).Scan(&rows)
		return err == nil && rows == 0 && rig.ended() && pr.Base == "release" && pr.HeadSHA == "head-86" && pr.MergeState == record.MergeStateBlocked
	})
	if got := rig.queries.Load(); got != 2 {
		t.Fatalf("GitHub was read %d times, want one read on each base", got)
	}
	reads := loggedMessages(t, rig.logs.String(), "github: read the merge state of pull requests on a base by number")
	if len(reads) != 2 || reads[0]["base"] != "main" || reads[1]["base"] != "release" {
		t.Fatalf("the leased read logged %v, want main then release", reads)
	}
}

func TestARetargetedLeaseKeepsADraftRefusalAtTheCurrentHeadPending(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	recordCapture(t, pool, func(pr *record.PullRequest) { pr.HeadUpdatedAt = captureHeadUpdated })
	readingRelease := make(chan struct{})
	release := make(chan struct{})
	letReleaseAnswer := sync.OnceFunc(func() { close(release) })
	defer letReleaseAnswer()
	rig := newBatchRig(t, pool, func(query int32, asked []int, _ http.Header) (int, string) {
		node := batchNode(86, "head-new", "UNKNOWN", "DRAFT")
		if query == 1 {
			node = batchNode(86, "head-elsewhere", "UNKNOWN", "UNKNOWN")
			node["updatedAt"] = captureHeadUpdated.Add(-time.Minute)
		} else if query == 2 {
			close(readingRelease)
			<-release
		}
		node["baseRefName"] = "release"
		return http.StatusOK, batchAnswer(t, asked, node)
	})
	row, _ := claimBaseReviewRead(t, ctx, rig.w)
	runner := rig.w.newOutbox(nil, nil, nil, nil, false)
	finished := make(chan error, 1)
	go func() { finished <- runner.execute(ctx, row) }()
	testwait.Receive(t, "the leased read on release", readingRelease)
	recordCapture(t, pool, func(pr *record.PullRequest) {
		pr.HeadSHA = "head-new"
		pr.HeadUpdatedAt = captureHeadUpdated.Add(time.Minute)
	})
	readyAt := time.Now().Add(time.Minute)
	if _, err := pool.Exec(ctx, `update pull_requests set draft = false, draft_changed_at = $1 where issue = 'CAPTURE-1'`, readyAt); err != nil {
		t.Fatal(err)
	}
	if pr := recordedPull(t, pool, "CAPTURE-1"); pr.HeadSHA != "head-new" || pr.Draft || !pr.DraftChangedAt.After(time.Now()) {
		t.Fatalf("the store did not record the new ready head before the reply: %+v", pr)
	}
	letReleaseAnswer()

	if err := testwait.Receive(t, "the declined leased read to return", finished); !errors.Is(err, errUnapplied) {
		t.Errorf("the read returned %v, want the declined answer to leave the target retryable", err)
	}
	var outcomes []string
	if err := pool.QueryRow(ctx, `select coalesce(array_agg(outcome), '{}') from base_merge_read_outcomes where outbox_id = $1`, row.ID).Scan(&outcomes); err != nil || len(outcomes) != 0 {
		t.Fatalf("the read stored terminal outcomes %v for the declined draft answer, want none: %v", outcomes, err)
	}
}

func TestARetargetedLeaseSurvivesAFollowRequestOnAThirdBase(t *testing.T) {
	t.Parallel()
	w, repo, first, reading := retargetedBaseForHandoffTest()
	w.queueBaseReads(repo, "staging", []baseRequest{{pull: reading.pull, head: "head-new"}}, false)
	key, _ := w.heldUnder(reading.pull)
	if want := baseReadKey(repo, "staging"); key != want {
		t.Fatalf("the follow request is held by %q, want %q", key, want)
	}
	if got := w.baseReads[key].owed[reading.pull].first; !slices.Equal(got, []*baseFirstRead{first}) {
		t.Fatal("the handoff dropped the pending first read")
	}
	w.retireLeasedBaseRead(baseReadKey(repo, "release"), reading, errors.New("a late error from the old batch"), 0)
	select {
	case <-first.done:
		t.Fatal("the handoff or old batch completed the transferred first read without an answer")
	default:
	}
}

func TestARetargetedLeaseKeepsACoalescedFollowDuringRetry(t *testing.T) {
	t.Parallel()
	w, repo, _, reading := retargetedBaseForHandoffTest()
	w.queueBaseReads(repo, "main", []baseRequest{{pull: reading.pull, head: reading.pr.HeadSHA}}, false)
	key := baseReadKey(repo, "release")
	w.sendBack(t.Context(), key, reading, errors.New("GitHub returned 503"), 0, false, true)
	if !w.baseReads[key].owed[reading.pull].background {
		t.Fatal("retrying the durable read dropped the coalesced follow request")
	}
}

func retargetedBaseForHandoffTest() (*workflowRuntime, ghrepo.Repository, *baseFirstRead, baseReading) {
	w := readRuntime(nil, "", quietLogger())
	repo := ghrepo.MustParse("acme/widgets")
	first := &baseFirstRead{base: "main", done: make(chan struct{})}
	reading := baseReading{pull: ownWork("CAPTURE-1"), pr: record.PullRequest{Issue: "CAPTURE-1", Base: "main", HeadSHA: "head-86"}}
	w.queueBaseReads(repo, "main", []baseRequest{{pull: reading.pull, first: first}}, true)
	main := baseReadKey(repo, "main")
	place := w.baseReads[main].owed[reading.pull]
	place.head = reading.pr.HeadSHA
	w.moveBase(main, reading, place, repo, "release")
	reading.owed = w.baseReads[baseReadKey(repo, "release")].owed[reading.pull]
	return w, repo, first, reading
}

func TestAHeadHandedOverIsReadOnItsOwnLadder(t *testing.T) {
	t.Parallel()
	const unit = 25 * time.Millisecond
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	var reads87 atomic.Int32
	rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
		nodes := []map[string]any{batchNode(86, "head-86", "UNKNOWN", "UNKNOWN")}
		if slices.Contains(asked, 87) {
			state := "UNKNOWN"
			if reads87.Add(1) > 1 {
				state = "BLOCKED"
			}
			nodes = append(nodes, batchNode(87, "head-87", "MERGEABLE", state))
			if state == "UNKNOWN" {
				nodes[1]["mergeable"] = "UNKNOWN"
			}
		}
		return http.StatusOK, batchAnswer(t, asked, nodes...)
	})
	rig.w.mergeStateRetry = unit
	ladder := clocktest.New(time.Now().UTC())
	rig.w.mergeStateClock = ladder
	start := ladder.Now()
	after := func(waits int) time.Time { return start.Add(time.Duration(waits) * unit) }
	repo := ghrepo.MustParse("acme/widgets")
	followsOf := func(issue string) []map[string]any {
		return slices.DeleteFunc(loggedLines(t, rig.logs.String(), followReadLine), func(line map[string]any) bool { return line["issue"] != issue })
	}

	rig.w.queueBaseReads(repo, "main", []baseRequest{{pull: ownWork("CAPTURE-1"), head: "head-86"}}, false)
	for _, due := range []int{2, 6, 14} {
		moveLadderTo(t, ladder, fmt.Sprintf("86's read due %d of the ladder's waits after its handover", due), after(due))
	}
	waitForLadderTimer(t, ladder, "86's fourth read to wait, sixteen of the ladder's waits after its third", after(30))
	if follows := followsOf("CAPTURE-1"); len(follows) != 3 {
		t.Fatalf("86's reads after its handover logged %v before its fourth one's wait, want three", follows)
	}
	rig.w.queueBaseReads(repo, "main", []baseRequest{{pull: ownWork("CAPTURE-2"), head: "head-87"}}, false)
	for _, due := range []int{16, 20, 30} {
		moveLadderTo(t, ladder, fmt.Sprintf("the read due %d of the ladder's waits after 86's handover", due), after(due))
	}
	testwait.Eventually(t, "87's two reads and 86's fourth", func() bool {
		return len(followsOf("CAPTURE-2")) >= 2 && len(followsOf("CAPTURE-1")) >= 4
	})
	first, second := followsOf("CAPTURE-2")[0], followsOf("CAPTURE-2")[1]
	if first["attempt"] != float64(1) || first["wait"] != float64(2*unit) || second["attempt"] != float64(2) || second["wait"] != float64(4*unit) ||
		second["answered"] != string(record.MergeStateBlocked) {
		t.Fatalf("87's reads logged %v and %v, want its own ladder: attempt 1 after two of the ladder's waits, then 2 after four, answering blocked", first, second)
	}
	for i, line := range followsOf("CAPTURE-1")[:4] {
		if want := float64(unit) * float64(int(2)<<i); line["attempt"] != float64(i+1) || line["wait"] != want {
			t.Fatalf("86's read %d logged %v, want attempt %d after %s: 87's handover leaves its ladder as it was", i+1, line, i+1, time.Duration(want))
		}
	}
	for _, asked := range rig.askedOf() {
		if slices.Contains(asked, 87) && !slices.Equal(asked, []int{87}) {
			t.Fatalf("GitHub was asked for %v, want 87 read on its own while 86's next read is not due", rig.askedOf())
		}
	}
}

func TestAWakeAloneEndsNoFollowWhileAPullRequestIsOwed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := readRuntime(nil, "", quietLogger())
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		repo := ghrepo.MustParse("acme/widgets")
		key := baseReadKey(repo, "main")
		const wait = 100 * time.Millisecond
		due := func() {
			w.mergeStateMu.Lock()
			defer w.mergeStateMu.Unlock()
			if w.baseReads == nil {
				w.baseReads = map[string]*baseRead{key: {repo: repo, base: "main", wake: make(chan struct{}, 1), owed: map[pullRead]baseOwed{}}}
				w.baseReadOf = map[pullRead]string{}
			}
			w.baseAsks++
			w.baseReads[key].owed[ownWork("CAPTURE-1")] = baseOwed{head: "head-86", asked: w.baseAsks, wait: wait, due: time.Now().UTC().Add(wait)}
			w.baseReadOf[ownWork("CAPTURE-1")] = key
		}
		waited := func() (bool, time.Duration) {
			t.Helper()
			start := time.Now()
			read := w.baseFollowWait(ctx, key)
			return read, time.Since(start)
		}

		due()
		nudge(w.baseReads[key].wake)
		if read, took := waited(); !read || took < wait*9/10 {
			t.Fatalf("with a wake whose request was taken up, the follow's wait answered read %t after %s, want a read when the pull request falls due, %s on", read, took, wait)
		}
		if climb, goes := w.baseLadderNext(ctx, key); !goes || climb {
			t.Fatalf("with a pull request owed and no request standing the ladder goes on %t, climbing %t; want it to follow on", goes, climb)
		}
		due()
		go func() {
			time.Sleep(wait / 4)
			w.queueBaseReads(repo, "main", []baseRequest{{pull: ownWork("CAPTURE-3")}}, true)
		}()
		if read, took := waited(); read || took >= wait {
			t.Fatalf("with a climb asked during it, the follow's wait answered read %t after %s, want it ended before its %s", read, took, wait)
		}
		if climb, goes := w.baseLadderNext(ctx, key); !goes || !climb {
			t.Fatalf("with a climb asked the ladder goes on %t, climbing %t; want it to climb", goes, climb)
		}
		w.mergeStateMu.Lock()
		for _, issue := range []string{"CAPTURE-1", "CAPTURE-3"} {
			w.leaveBaseLocked(ownWork(issue))
		}
		w.mergeStateMu.Unlock()
		if _, goes := w.baseLadderNext(ctx, key); goes {
			t.Fatalf("with nothing owed the ladder goes on, want it ended")
		}
		if running, _ := ladders(w); running != 0 {
			t.Fatalf("%d ladders are marked running after the batch ended, want none", running)
		}
	})
}

func TestAMoveDecidedOnAnOlderReadKeepsTheNewerHeadHandedOver(t *testing.T) {
	t.Parallel()
	w := readRuntime(nil, "", quietLogger())
	repo := ghrepo.MustParse("acme/widgets")
	from, to := baseReadKey(repo, "main"), baseReadKey(repo, "release")
	reading := baseReading{pull: ownWork("CAPTURE-1"), pr: record.PullRequest{Issue: "CAPTURE-1"}}
	owedOnMain := func() baseOwed {
		w.mergeStateMu.Lock()
		defer w.mergeStateMu.Unlock()
		w.baseAsks++
		place := baseOwed{head: "old", asked: w.baseAsks}
		w.baseReads = map[string]*baseRead{from: {repo: repo, base: "main", wake: make(chan struct{}, 1),
			owed: map[pullRead]baseOwed{ownWork("CAPTURE-1"): place}}}
		w.baseReadOf = map[pullRead]string{ownWork("CAPTURE-1"): from}
		return place
	}
	handOver := func() {
		w.queueBaseReads(repo, "release", []baseRequest{{pull: ownWork("CAPTURE-1"), head: "newer"}}, false)
	}
	followed := func() (string, string) {
		w.mergeStateMu.Lock()
		defer w.mergeStateMu.Unlock()
		held := w.baseReadOf[ownWork("CAPTURE-1")]
		if read := w.baseReads[held]; read != nil {
			return held, read.owed[ownWork("CAPTURE-1")].head
		}
		return held, ""
	}

	place := owedOnMain()
	handOver()
	w.moveBase(from, reading, place, repo, "release")
	if held, head := followed(); held != to || head != "newer" {
		t.Fatalf("after the newer handover and then the older move, CAPTURE-1 is followed by %q at %q; want release's batch at newer", held, head)
	}

	place = owedOnMain()
	w.moveBase(from, reading, place, repo, "release")
	handOver()
	if held, head := followed(); held != to || head != "newer" {
		t.Fatalf("after the older move and then the newer handover, CAPTURE-1 is followed by %q at %q; want release's batch at newer", held, head)
	}

	for round := range 2000 {
		place := owedOnMain()
		start := make(chan struct{})
		var both sync.WaitGroup
		both.Add(2)
		go func() {
			defer both.Done()
			<-start
			runtime.Gosched()
			w.moveBase(from, reading, place, repo, "release")
		}()
		go func() {
			defer both.Done()
			<-start
			handOver()
		}()
		close(start)
		testwait.Returns(t, "the raced move and handover to end", both.Wait)
		if held, head := followed(); held != to || head != "newer" {
			t.Fatalf("round %d: with the older move and the newer handover raced, CAPTURE-1 is followed by %q at %q; want release's batch at newer", round, held, head)
		}
	}
}

const timedOutAnswer = `{"message":"We couldn't respond to your request in time. Sorry about that. Please try resubmitting your request and contact us if the problem persists."}`

type queryAt struct {
	asked      []int
	start, end time.Time
}

type queryLog struct {
	mu      sync.Mutex
	queries []queryAt
}

func (l *queryLog) add(q queryAt) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.queries = append(l.queries, q)
}

func (l *queryLog) all() []queryAt {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.queries)
}

func eachAsked(t *testing.T, asked []int, node func(number int) map[string]any) string {
	t.Helper()
	nodes := make([]map[string]any, 0, len(asked))
	for _, number := range asked {
		nodes = append(nodes, node(number))
	}
	return batchAnswer(t, asked, nodes...)
}

func TestAFastServerErrorIsAFailedReadOfItsChunk(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	rig := newBatchRig(t, pool, func(query int32, asked []int, _ http.Header) (int, string) {
		if query == 1 {
			return http.StatusBadGateway, `{"message":"Server Error"}`
		}
		return http.StatusOK, eachAsked(t, asked, func(n int) map[string]any { return batchNode(n, fmt.Sprintf("head-%d", n), "MERGEABLE", "BLOCKED") })
	})

	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.Eventually(t, "both pull requests answered and the batch ended", func() bool {
		return recordedPull(t, pool, "CAPTURE-1").MergeState == record.MergeStateBlocked &&
			recordedPull(t, pool, "CAPTURE-2").MergeState == record.MergeStateBlocked && rig.ended()
	})
	if asked := rig.askedOf(); len(asked) != 2 || !slices.Equal(asked[0], []int{86, 87}) || !slices.Equal(asked[1], []int{86, 87}) {
		t.Fatalf("GitHub was asked for %v, want [86 87] twice: a fast 502 is a failed read of the chunk, not a reason to ask for each alone", asked)
	}
}

func TestAFailedMintStopsTheRead(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
		return http.StatusOK, eachAsked(t, asked, func(n int) map[string]any { return batchNode(n, fmt.Sprintf("head-%d", n), "MERGEABLE", "BLOCKED") })
	})
	rig.w.baseChunk = 1
	armed := &armedFailure{}
	armed.on.Store(true)
	rig.w.tokens = failingTokens{Tokens: rig.w.tokens, armed: armed}

	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.Eventually(t, "both pull requests answered and the batch ended", func() bool {
		return recordedPull(t, pool, "CAPTURE-1").MergeState == record.MergeStateBlocked &&
			recordedPull(t, pool, "CAPTURE-2").MergeState == record.MergeStateBlocked && rig.ended()
	})
	if asked := rig.askedOf(); len(asked) != 2 || !slices.Equal(asked[0], []int{86}) || !slices.Equal(asked[1], []int{87}) {
		t.Fatalf("GitHub was asked for %v, want [86] and then [87], both by the climb's next read: the read whose first mint failed sends no query", asked)
	}
	if minted := loggedLines(t, rig.logs.String(), "github: mint the implement App token to read the merge state"); len(minted) != 1 {
		t.Fatalf("the daemon logged %v, want the failed mint once", minted)
	}
}

func TestAPullRequestThatFailedAloneIsAskedForAloneUntilGitHubAnswersIt(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	seedOnMain(t, pool, "CAPTURE-3", 88, phase.Testing, "testing", "W")
	var alone87 atomic.Int32
	rig := newBatchRig(t, pool, func(query int32, asked []int, _ http.Header) (int, string) {
		switch {
		case len(asked) > 1 && slices.Contains(asked, 87):
			return http.StatusBadGateway, timedOutAnswer
		case slices.Equal(asked, []int{87}) && alone87.Add(1) == 1:
			return http.StatusBadGateway, timedOutAnswer
		}
		state := "BLOCKED"
		if query <= 4 {
			state = "UNKNOWN"
		}
		return http.StatusOK, eachAsked(t, asked, func(n int) map[string]any {
			node := batchNode(n, fmt.Sprintf("head-%d", n), "MERGEABLE", state)
			if state == "UNKNOWN" {
				node["mergeable"] = "UNKNOWN"
			}
			return node
		})
	})

	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.Eventually(t, "the three pull requests answered and the batch ended", func() bool {
		for _, issue := range []string{"CAPTURE-1", "CAPTURE-2", "CAPTURE-3"} {
			if recordedPull(t, pool, issue).MergeState != record.MergeStateBlocked {
				return false
			}
		}
		return rig.ended()
	})
	want := [][]int{{86, 87, 88}, {86}, {87}, {88}, {86, 88}, {87}}
	asked := rig.askedOf()
	if len(asked) != len(want) {
		t.Fatalf("GitHub was asked for %v, want %v", asked, want)
	}
	for i := range want {
		if !slices.Equal(asked[i], want[i]) {
			t.Fatalf("GitHub was asked for %v, want %v: after its own query timed out, 87 is asked for alone and the others together", asked, want)
		}
	}
}

func TestA200SecondaryLimitHoldsTheInstallationBeforeAnySplit(t *testing.T) {
	t.Parallel()
	for _, limit := range []struct {
		name string
		body string
	}{
		{name: "no type", body: `{"data":null,"errors":[{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}]}`},
		{name: "another type", body: `{"data":null,"errors":[{"type":"FORBIDDEN","message":"Try again later."}]}`},
	} {
		t.Run(limit.name+" with a Retry-After", func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
			seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
			queries := &queryLog{}
			rig := newBatchRig(t, pool, func(query int32, asked []int, header http.Header) (int, string) {
				queries.add(queryAt{asked: asked, start: time.Now()})
				if query == 1 {
					header.Set("Retry-After", "1")
					return http.StatusOK, limit.body
				}
				return http.StatusOK, eachAsked(t, asked, func(n int) map[string]any { return batchNode(n, fmt.Sprintf("head-%d", n), "MERGEABLE", "BLOCKED") })
			})
			pushOntoMain(t, pool, rig.w, "main-2")
			testwait.Eventually(t, "both answered after the hold and the batch ended", func() bool {
				return recordedPull(t, pool, "CAPTURE-2").MergeState == record.MergeStateBlocked && rig.ended()
			})
			served := queries.all()
			if len(served) != 2 || !slices.Equal(served[1].asked, []int{86, 87}) || served[1].start.Sub(served[0].start) < time.Second {
				t.Fatalf("GitHub was queried %v, want twice for [86 87], the second at least the Retry-After's second after the first", served)
			}
		})
	}

	t.Run("the secondary limit's message alone", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
		seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
		rig := newBatchRig(t, pool, func(int32, []int, http.Header) (int, string) {
			return http.StatusOK, `{"data":null,"errors":[{"message":"You have exceeded a secondary rate limit."}]}`
		})
		pushOntoMain(t, pool, rig.w, "main-2")
		testwait.Eventually(t, "the first query", func() bool { return rig.queries.Load() >= 1 })
		gate := rig.w.queryGate("implement write acme")
		testwait.Eventually(t, "the installation's hold", func() bool {
			gate.mu.Lock()
			defer gate.mu.Unlock()
			return time.Until(gate.hold) > 55*time.Second
		})
		testwait.Eventually(t, "the ladder's next query to wait in the installation's gate", func() bool {
			return slices.ContainsFunc(ownLadders(), waitsInGate.MatchString)
		})
		if got := rig.queries.Load(); got != 1 {
			t.Fatalf("GitHub was queried %d times, want once: the message alone holds the installation a minute", got)
		}
		if testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { return rig.queries.Load() != 1 }) {
			t.Fatalf("GitHub was queried %d times, want once: the message alone holds the installation a minute", rig.queries.Load())
		}
	})
}

func TestTwoBasesOfOneInstallationShareItsHold(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnBase(t, pool, "CAPTURE-1", 86, "main", phase.Testing, "testing", "U")
	seedOnBase(t, pool, "CAPTURE-2", 87, "release", phase.Testing, "testing", "V")
	queries := &queryLog{}
	rig := newBatchRig(t, pool, func(query int32, asked []int, header http.Header) (int, string) {
		queries.add(queryAt{asked: asked, start: time.Now()})
		if query == 1 {
			header.Set("Retry-After", "1")
			return http.StatusForbidden, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
		}
		return http.StatusOK, eachAsked(t, asked, func(n int) map[string]any {
			node := batchNode(n, fmt.Sprintf("head-%d", n), "MERGEABLE", "BLOCKED")
			if n == 87 {
				node["baseRefName"] = "release"
			}
			return node
		})
	})

	pushOntoMain(t, pool, rig.w, "main-2")
	applyFact(t, pool, "github", "push-onto-release", intake.BasePush{Repo: "acme/widgets", Branch: "release", After: "release-2"}, rig.w.handlers...)
	drainBaseRecheckRows(t, rig.w)
	testwait.Eventually(t, "both bases answered and their batches ended", func() bool {
		return recordedPull(t, pool, "CAPTURE-1").MergeState == record.MergeStateBlocked &&
			recordedPull(t, pool, "CAPTURE-2").MergeState == record.MergeStateBlocked && rig.ended()
	})
	served := queries.all()
	for _, later := range served[1:] {
		if later.start.Sub(served[0].start) < time.Second {
			t.Fatalf("GitHub was queried %v, want every query after the limited one at least the Retry-After's second after it, whatever its base", served)
		}
	}
}

func TestTheInstallationsQueriesArePaced(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	seedOnMain(t, pool, "CAPTURE-3", 88, phase.Testing, "testing", "W")
	queries := &queryLog{}
	rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
		start := time.Now()
		time.Sleep(40 * time.Millisecond)
		body := eachAsked(t, asked, func(n int) map[string]any { return batchNode(n, fmt.Sprintf("head-%d", n), "MERGEABLE", "BLOCKED") })
		queries.add(queryAt{asked: asked, start: start, end: time.Now()})
		return http.StatusOK, body
	})
	rig.w.baseChunk = 1

	pushOntoMain(t, pool, rig.w, "main-2")
	testwait.Eventually(t, "the three answered and the batch ended", func() bool {
		return recordedPull(t, pool, "CAPTURE-3").MergeState == record.MergeStateBlocked && rig.ended()
	})
	served := queries.all()
	if len(served) != 3 {
		t.Fatalf("GitHub was queried %v, want three queries of one pull request each", served)
	}
	for i := 1; i < len(served); i++ {
		if pause, took := served[i].start.Sub(served[i-1].end), served[i-1].end.Sub(served[i-1].start); pause < took {
			t.Fatalf("query %d began %s after query %d ended, which took %s: want each query to wait as long as the one before it took", i+1, pause, i, took)
		}
	}
}

func TestAFollowerIsReadNoSoonerThanItIsDue(t *testing.T) {
	t.Parallel()
	const unit = 50 * time.Millisecond
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	queries := &queryLog{}
	rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
		start := time.Now()
		body := eachAsked(t, asked, func(n int) map[string]any { return batchNode(n, fmt.Sprintf("head-%d", n), "UNKNOWN", "UNKNOWN") })
		queries.add(queryAt{asked: asked, start: start, end: time.Now()})
		return http.StatusOK, body
	})
	rig.w.mergeStateRetry = unit
	repo := ghrepo.MustParse("acme/widgets")
	handed := map[int]time.Time{}
	handed[86] = time.Now()
	rig.w.queueBaseReads(repo, "main", []baseRequest{{pull: ownWork("CAPTURE-1"), head: "head-86"}}, false)
	time.Sleep(unit)
	handed[87] = time.Now()
	rig.w.queueBaseReads(repo, "main", []baseRequest{{pull: ownWork("CAPTURE-2"), head: "head-87"}}, false)
	followsOf := func(issue string) []map[string]any {
		return slices.DeleteFunc(loggedLines(t, rig.logs.String(), followReadLine), func(line map[string]any) bool { return line["issue"] != issue })
	}
	testwait.Eventually(t, "three reads of each", func() bool { return len(followsOf("CAPTURE-1")) >= 3 && len(followsOf("CAPTURE-2")) >= 3 })

	for number, issue := range map[int]string{86: "CAPTURE-1", 87: "CAPTURE-2"} {
		var reads []queryAt
		for _, q := range queries.all() {
			if slices.Contains(q.asked, number) {
				reads = append(reads, q)
			}
		}
		logs := followsOf(issue)
		for k := range 3 {
			wait := time.Duration(logs[k]["wait"].(float64))
			since := handed[number]
			if k > 0 {
				since = reads[k-1].end
			}
			if got := reads[k].start.Sub(since); got < wait {
				t.Fatalf("%s's read %d came %s after the one before it (or its handover), where its log names a wait of %s: a read comes no sooner than it is due", issue, k+1, got, wait)
			}
		}
	}
}

func TestAClimbLeavesTheOtherFollowersOnTheirLadders(t *testing.T) {
	t.Parallel()
	const unit = 50 * time.Millisecond
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
		return http.StatusOK, eachAsked(t, asked, func(n int) map[string]any {
			if n == 87 {
				return batchNode(n, "head-87", "MERGEABLE", "BLOCKED")
			}
			return batchNode(n, "head-86", "UNKNOWN", "UNKNOWN")
		})
	})
	rig.w.mergeStateRetry = unit
	repo := ghrepo.MustParse("acme/widgets")
	followsOf := func(issue string) []map[string]any {
		return slices.DeleteFunc(loggedLines(t, rig.logs.String(), followReadLine), func(line map[string]any) bool { return line["issue"] != issue })
	}

	rig.w.queueBaseReads(repo, "main", []baseRequest{{pull: ownWork("CAPTURE-1"), head: "head-86"}}, false)
	testwait.Eventually(t, "86's second read on its ladder", func() bool { return len(followsOf("CAPTURE-1")) >= 2 })
	rig.w.queueBaseReads(repo, "main", []baseRequest{{pull: ownWork("CAPTURE-2")}}, true)
	testwait.Eventually(t, "87 answered and 86's fourth read", func() bool {
		return recordedPull(t, pool, "CAPTURE-2").MergeState == record.MergeStateBlocked && len(followsOf("CAPTURE-1")) >= 4
	})
	for i, line := range followsOf("CAPTURE-1")[:4] {
		if want := float64(unit) * float64(int(2)<<i); line["attempt"] != float64(i+1) || line["wait"] != want {
			t.Fatalf("86's read %d logged %v, want attempt %d after %s: 87's climb leaves 86's ladder as it was", i+1, line, i+1, time.Duration(want))
		}
	}
	for _, asked := range rig.askedOf() {
		if slices.Contains(asked, 86) && slices.Contains(asked, 87) {
			t.Fatalf("GitHub was asked for %v, want 87's climb to read 87 alone while 86 is not due", rig.askedOf())
		}
	}
}
