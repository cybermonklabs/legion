package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type goingGateSQL struct {
	pid uint32
	sql string
}

type goingGateTrace struct {
	mu            sync.Mutex
	pids          map[uint32]bool
	sql           []goingGateSQL
	pid           uint32
	stopAt        string
	entered       chan struct{}
	release       chan struct{}
	tried         chan string
	failUnlock    bool
	failedUnlocks int
}

type goingGateTryKey struct{}

func newGoingGateTrace() *goingGateTrace {
	return &goingGateTrace{pids: make(map[uint32]bool), tried: make(chan string, 32)}
}

func goingGateStatementIs(sql, want string) bool {
	got := strings.ToLower(strings.TrimSpace(sql))
	if want == "begin" {
		return got == "begin" || strings.HasPrefix(got, "begin ")
	}
	return got == want
}

func (g *goingGateTrace) record(pid uint32, sql string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if strings.Contains(sql, "pg_try_advisory_lock(hashtextextended(") {
		g.pids[pid] = true
	}
	if g.pids[pid] {
		g.sql = append(g.sql, goingGateSQL{pid, sql})
	}
}

func (g *goingGateTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	pid := conn.PgConn().PID()
	trySQL, _ := advisorystore.TryGoingPlanWritesSession("").Fragment()
	trying := data.SQL == trySQL
	g.record(pid, data.SQL)
	g.mu.Lock()
	if g.failUnlock && strings.Contains(data.SQL, "pg_advisory_unlock(hashtextextended(") {
		g.failedUnlocks++
		g.mu.Unlock()
		failed, cancel := context.WithCancel(ctx)
		cancel()
		return failed
	}
	var entered, release chan struct{}
	if g.entered != nil && g.pid == pid && goingGateStatementIs(data.SQL, g.stopAt) {
		entered, release, g.entered = g.entered, g.release, nil
	}
	g.mu.Unlock()
	if entered != nil {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	if trying {
		return context.WithValue(ctx, goingGateTryKey{}, "going_plan_writes:"+data.Args[0].(string))
	}
	return ctx
}

func (g *goingGateTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	key, tried := ctx.Value(goingGateTryKey{}).(string)
	if !tried || data.Err != nil {
		return
	}
	select {
	case g.tried <- key:
	default:
	}
}

func (g *goingGateTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (g *goingGateTrace) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	g.record(conn.PgConn().PID(), data.SQL)
}

func (g *goingGateTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (g *goingGateTrace) hold(pid uint32, statement string) (<-chan struct{}, func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pid, g.stopAt = pid, statement
	g.entered, g.release = make(chan struct{}), make(chan struct{})
	release := g.release
	return g.entered, sync.OnceFunc(func() { close(release) })
}

func (g *goingGateTrace) statements() []goingGateSQL {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]goingGateSQL(nil), g.sql...)
}

func reopenGoingGateStore(t *testing.T, database *store.Store, trace *goingGateTrace) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = trace
	})
}

func goingGateClient(t *testing.T, served *server) agentwire.Client {
	t.Helper()
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	return agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
}

func requireGoingGateIdle(t *testing.T, database *store.Store, run string) uint32 {
	t.Helper()
	var pid uint32
	var state string
	var transaction bool
	if err := database.Pool.QueryRow(t.Context(), `select a.pid, a.state, a.xact_start is not null
		from pg_stat_activity a join pg_locks l on l.pid = a.pid
		where a.datname = current_database() and l.locktype = 'advisory' and l.granted and l.objsubid = 1
		and l.classid::bigint = ((hashtextextended($1, 0) >> 32) & 4294967295)
		and l.objid::bigint = (hashtextextended($1, 0) & 4294967295)`, "going_plan_writes:"+run).
		Scan(&pid, &state, &transaction); err != nil {
		t.Fatalf("find the exact run's advisory-lock owner: %v", err)
	}
	if state != "idle" || transaction {
		t.Fatalf("canonical preparation holds backend %d in state %q with transaction=%t, want idle without a transaction", pid, state, transaction)
	}
	return pid
}

func goingGateLockOwner(t *testing.T, database *store.Store, run string) uint32 {
	t.Helper()
	var pid uint32
	if err := database.Pool.QueryRow(t.Context(), `select l.pid from pg_locks l
		where l.database = (select oid from pg_database where datname = current_database())
		and l.locktype = 'advisory' and l.granted and l.objsubid = 1
		and l.classid::bigint = ((hashtextextended($1, 0) >> 32) & 4294967295)
		and l.objid::bigint = (hashtextextended($1, 0) & 4294967295)`, "going_plan_writes:"+run).Scan(&pid); err != nil {
		t.Fatalf("read the exact run's advisory-lock owner: %v", err)
	}
	return pid
}

func goingGateConnections(database *store.Store) (total, acquired int32) {
	for _, pool := range database.Pool.Stats() {
		if pool.Name == "session-locks" {
			return pool.Stat.TotalConns(), pool.Stat.AcquiredConns()
		}
	}
	return 0, 0
}

type goingGateCallResult struct {
	answer agentwire.CallAnswer
	err    error
}

func startGoingGateCall(ctx context.Context, client agentwire.Client, request agentwire.CallRequest) <-chan goingGateCallResult {
	done := make(chan goingGateCallResult, 1)
	go func() {
		answer, err := client.Call(ctx, request)
		done <- goingGateCallResult{answer, err}
	}()
	return done
}

func requireGoingGateAnswer(t *testing.T, got goingGateCallResult) agentwire.CallAnswer {
	t.Helper()
	if got.err != nil || got.answer.Status < 200 || got.answer.Status >= 300 || got.answer.Cut {
		t.Fatalf("approved canonical call: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
	}
	return got.answer
}

func goingGateRequest(run *agentwire.ClaimedRun, step int) agentwire.CallRequest {
	row := run.Rows[0]
	return agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
}

func requireGoingGateEffects(t *testing.T, database *store.Store, run, issue string, effects int) {
	t.Helper()
	var events, landings int
	if err := database.Pool.QueryRow(t.Context(), `select
		(select count(*) from events where issue_key = $2 and type = 'issue.updated' and actor->'act'->>'run' = $1::text),
		(select count(*) from going_plan_landings where run_id = $1::uuid and effect is not null)`, run, issue).
		Scan(&events, &landings); err != nil || events != effects || landings != effects {
		t.Fatalf("run has %d canonical issue effects and %d effect landings, want %d of each (%v)", events, landings, effects, err)
	}
}

// holdGoingCanonical replaces the handler that an approved row's write goes to. Call it before
// w.propose: that starts the agent listener, whose goroutines read the handler.
func holdGoingCanonical(t *testing.T, served *server) (<-chan struct{}, func(), *atomic.Int32) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	t.Cleanup(resume)
	canonical := served.goingWrites
	var entries atomic.Int32
	gate := http.NewServeMux()
	gate.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if entries.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		canonical.ServeHTTP(w, r)
	})
	served.goingWrites = gate
	return entered, resume, &entries
}

func TestGoingSessionGateExcludesWholeCanonicalOperation(t *testing.T) {
	t.Parallel()
	trace := newGoingGateTrace()
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{store: reopenGoingGateStore(t, storetest.Open(t), trace)})
	otherTrace := newGoingGateTrace()
	other := newHeaderCommandWitnessWithOptions(t, testServerOptions{store: reopenGoingGateStore(t, w.db, otherTrace)})
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	entered, resume, entries := holdGoingCanonical(t, w.server)
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the held row", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	request := goingGateRequest(run, step)
	ctx := testwait.Context(t)
	first := startGoingGateCall(ctx, client, request)
	testwait.Receive(t, "the approved row to reach its canonical handler", entered)
	pid := requireGoingGateIdle(t, w.db, run.ID)

	const duplicates = 6
	local := make([]<-chan goingGateCallResult, duplicates)
	for i := range local {
		local[i] = startGoingGateCall(ctx, client, request)
	}
	remote := startGoingGateCall(ctx, goingGateClient(t, other.server), request)
	testwait.Receive(t, "the other server to try the held run's advisory key", otherTrace.tried)
	if owner := goingGateLockOwner(t, w.db, run.ID); owner != pid {
		t.Fatalf("the remote duplicate replaced gate backend %d with %d before release", pid, owner)
	}
	if got := entries.Load(); got != 1 {
		t.Fatalf("%d same-run calls entered canonical preparation before release, want one", got)
	}
	if total, acquired := goingGateConnections(w.db); total != 1 || acquired != 1 {
		t.Fatalf("same-key calls use %d gate connections (%d acquired), want only their owner's one", total, acquired)
	}
	select {
	case got := <-remote:
		t.Fatalf("the other server answered the duplicate while the run was held: %+v (%v)", got.answer, got.err)
	default:
	}

	otherIssue := createProjectIssue(t, other.alice, commandWitnessProject, "Unpublished tide notice", "")
	otherPath, otherClient := other.propose(t, "Publish the tide notice", e4Rename(t, otherIssue, "Published tide notice"))
	otherPlan := other.readPlan(t, otherPath)
	requireCommandStatus(t, "approve the independent run", other.review(t, otherPath, otherPlan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	otherRun, otherStep := claimCommandRows(t, otherClient, otherPlan.Run, []int{0})
	requireGoingGateAnswer(t, testwait.Receive(t, "another run on the other server to commit while the first is held",
		startGoingGateCall(ctx, otherClient, goingGateRequest(otherRun, otherStep))))
	e4IssueTitle(t, other.alice, otherIssue, "", "Published tide notice")
	requireGoingGateEffects(t, other.db, otherRun.ID, otherIssue, 1)
	requireGoingGateEffects(t, w.db, run.ID, issue, 0)
	requireGoingGateIdle(t, w.db, run.ID)
	if got := entries.Load(); got != 1 {
		t.Fatalf("%d canonical entries while another run completed, want the held owner alone", got)
	}

	resume()
	answer := requireGoingGateAnswer(t, testwait.Receive(t, "the held canonical call to finish", first))
	for _, done := range append(local, remote) {
		got := requireGoingGateAnswer(t, testwait.Receive(t, "a same-run duplicate to replay the durable answer", done))
		if !reflect.DeepEqual(got, answer) {
			t.Fatalf("duplicate returned %+v, want the saved answer %+v", got, answer)
		}
	}
	if got := entries.Load(); got != 1 {
		t.Fatalf("replayed calls entered the canonical handler %d times, want once", got)
	}
	e4IssueTitle(t, w.alice, issue, "", "Published chart")
	requireGoingGateEffects(t, w.db, run.ID, issue, 1)
}

func TestGoingSessionGateLossLeavesNoEffectOrLanding(t *testing.T) {
	t.Parallel()
	for _, family := range []string{"issue", "suggestion"} {
		for _, boundary := range []string{"before_begin", "before_commit"} {
			t.Run(family+"/"+boundary, func(t *testing.T) {
				trace := newGoingGateTrace()
				w := newHeaderCommandWitnessWithOptions(t, testServerOptions{store: reopenGoingGateStore(t, storetest.Open(t), trace)})
				var change agentwire.PlanChange
				var issue string
				var document commandDocumentFixture
				if family == "suggestion" {
					document = seedCommandDocument(t, w)
					issue, change = document.issue, document.suggestChange(t)
				} else {
					issue = createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
					change = e4Rename(t, issue, "Published chart")
				}
				entered, resume, _ := holdGoingCanonical(t, w.server)
				path, client := w.propose(t, "Apply the reviewed change", change)
				plan := w.readPlan(t, path)
				requireCommandStatus(t, "approve the session-loss row", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
				run, step := claimCommandRows(t, client, plan.Run, []int{0})
				request := goingGateRequest(run, step)
				before := w.issues(t)
				ctx := testwait.Context(t)
				done := startGoingGateCall(ctx, client, request)
				testwait.Receive(t, "the session-loss row to reach its canonical handler", entered)
				pid := requireGoingGateIdle(t, w.db, run.ID)
				statement := "begin"
				if boundary == "before_commit" {
					statement = "commit"
				}
				atStatement, allowStatement := trace.hold(pid, statement)
				defer allowStatement()
				resume()
				testwait.Receive(t, "the canonical transaction to reach "+statement+" on the lock-owning backend", atStatement)
				if boundary == "before_commit" {
					fragment := "update issues"
					if family == "suggestion" {
						fragment = "insert into comments"
					}
					var domain, landing bool
					for _, ran := range trace.statements() {
						if ran.pid == pid {
							sql := strings.ToLower(ran.sql)
							domain = domain || strings.Contains(sql, fragment)
							landing = landing || strings.Contains(sql, "insert into going_plan_landings")
						}
					}
					if !domain || !landing {
						t.Fatalf("before COMMIT, gate backend %d ran domain SQL=%t and landing SQL=%t; want both", pid, domain, landing)
					}
				}
				var terminated bool
				if err := w.db.Pool.QueryRow(ctx, `select pg_terminate_backend($1)`, pid).Scan(&terminated); err != nil || !terminated {
					t.Fatalf("terminate the exact run gate backend %d: terminated=%t (%v)", pid, terminated, err)
				}
				testwait.Until(t, "the terminated gate backend to disappear before its held statement is released", func() (bool, bool) {
					var there bool
					if err := w.db.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where pid = $1)`, pid).Scan(&there); err != nil {
						t.Fatal(err)
					}
					return there, !there
				})
				allowStatement()
				failed := testwait.Receive(t, "the call whose gate backend ended to fail", done)
				if failed.err == nil {
					t.Fatalf("a call with a terminated gate returned success: HTTP %d %s", failed.answer.Status, failed.answer.Body)
				}
				w.unchanged(t, before)
				landings, err := goingplan.Landings(ctx, w.db.Pool, run.ID)
				if err != nil || len(landings) != 0 {
					t.Fatalf("the terminated operation left %d landings, want none (%v)", len(landings), err)
				}
				if family == "suggestion" {
					document.requireDocument(t, "after gate loss", commandDocumentState{commandDocumentBefore, 1, 1})
					document.requireSuggestions(t, 0, 0)
				} else {
					requireGoingGateEffects(t, w.db, run.ID, issue, 0)
				}

				if err := goingrun.ReleaseClaim(ctx, w.db.Pool, run.ID, run.LeaseToken); err != nil {
					t.Fatal(err)
				}
				fresh, freshStep := claimCommandRows(t, client, run.ID, []int{0})
				if fresh.LeaseToken == run.LeaseToken {
					t.Fatal("the fresh owner retained the failed owner's lease token")
				}
				freshRequest := goingGateRequest(fresh, freshStep)
				answer := requireGoingGateAnswer(t, testwait.Receive(t, "a fresh owner of the same run to commit", startGoingGateCall(ctx, client, freshRequest)))
				replay := requireGoingGateAnswer(t, testwait.Receive(t, "the fresh owner's saved answer to replay", startGoingGateCall(ctx, client, freshRequest)))
				if !reflect.DeepEqual(answer, replay) {
					t.Fatalf("fresh owner replay changed the answer: %+v vs %+v", answer, replay)
				}
				landings, err = goingplan.Landings(ctx, w.db.Pool, run.ID)
				if err != nil || len(landings) != 1 || landings[0].Effect == nil {
					t.Fatalf("fresh owner has %d landings, want one with its effect (%v)", len(landings), err)
				}
				if family == "suggestion" {
					document.requireDocument(t, "after fresh suggestion and replay", commandDocumentState{commandDocumentBefore, 1, 1})
					document.requireSuggestions(t, 1, 1)
					if landings[0].Effect.Kind != "suggestion" || landings[0].Effect.Comment != document.requireOpenRevision(t) {
						t.Fatalf("fresh suggestion's landing does not identify its stored comment: %+v", landings[0].Effect)
					}
				} else {
					e4IssueTitle(t, w.alice, issue, "", "Published chart")
					requireGoingGateEffects(t, w.db, run.ID, issue, 1)
				}
			})
		}
	}
}

func TestGoingSessionGateSurvivesCanonicalAttemptRetry(t *testing.T) {
	t.Parallel()
	trace := newGoingGateTrace()
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{store: reopenGoingGateStore(t, storetest.Open(t), trace), testHooks: true})
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	entered, resume, _ := holdGoingCanonical(t, w.server)
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the retried row", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	canonicalPath := "/api/v2/issues/" + issue
	fault := armTestConflict(t, w.alice, http.MethodPatch, canonicalPath, "40001", 1, store.BeforeFirstWrite, 1, "")
	ctx := testwait.Context(t)
	request := goingGateRequest(run, step)
	baseline := len(trace.statements())
	done := startGoingGateCall(ctx, client, request)
	testwait.Receive(t, "the retried row to reach its canonical handler", entered)
	pid := requireGoingGateIdle(t, w.db, run.ID)
	resume()
	answer := requireGoingGateAnswer(t, testwait.Receive(t, "the canonical retry to answer", done))
	attempts := readTestAttempts(t, w.alice, http.MethodPatch, canonicalPath)
	if len(attempts) != 2 || attempts[0].Attempt != 1 || attempts[0].CaseID != fault || attempts[0].SQLState != "40001" ||
		len(attempts[0].DurableReasons) != 0 || attempts[0].WritingTransactions != 1 || attempts[1].Attempt != 2 ||
		attempts[1].SQLState != "" || attempts[1].CaseID != "" || attempts[1].Status != http.StatusOK ||
		attempts[1].WritingTransactions != 1 || len(attempts[1].DurableReasons) != 1 || attempts[0].RequestID != attempts[1].RequestID {
		t.Fatalf("canonical attempts = %+v, want one rolled-back conflict and one durable successor of the same request", attempts)
	}
	var begins, commits, rollbacks, locks int
	for _, ran := range trace.statements()[baseline:] {
		switch {
		case goingGateStatementIs(ran.sql, "begin"):
			begins++
		case goingGateStatementIs(ran.sql, "commit"):
			commits++
		case goingGateStatementIs(ran.sql, "rollback"):
			rollbacks++
		default:
			if strings.Contains(ran.sql, "pg_try_advisory_lock(hashtextextended(") {
				locks++
			}
		}
		if ran.pid != pid {
			t.Fatalf("canonical retry used backend %d after acquiring the gate on %d: %s", ran.pid, pid, ran.sql)
		}
	}
	if begins != 2 || commits != 1 || rollbacks != 1 || locks != 1 {
		t.Fatalf("gate backend %d ran %d BEGINs, %d COMMITs, %d ROLLBACKs and %d gate acquisitions, want 2, 1, 1, 1", pid, begins, commits, rollbacks, locks)
	}
	replay := requireGoingGateAnswer(t, testwait.Receive(t, "the retried call to replay its one stored answer", startGoingGateCall(ctx, client, request)))
	if !reflect.DeepEqual(answer, replay) {
		t.Fatalf("retry replay changed the saved answer: %+v vs %+v", answer, replay)
	}
	e4IssueTitle(t, w.alice, issue, "", "Published chart")
	requireGoingGateEffects(t, w.db, run.ID, issue, 1)
	landings, err := goingplan.Landings(ctx, w.db.Pool, run.ID)
	if err != nil || len(landings) != 1 || !json.Valid(landings[0].Answer.Body) {
		t.Fatalf("retried canonical call did not retain one complete saved answer: %+v (%v)", landings, err)
	}
}

func TestGoingSessionGateKeepsTheSuggestionsACreateOffered(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Archive search drops rows past offset fifty")
	const title = "Rows past offset fifty disappear from the archive search"
	path, client := w.propose(t, "File the archive search issue", agentwire.PlanChange{Tool: "dispatch_issue",
		Arguments: commandJSON(t, map[string]any{"project": commandWitnessProject, "title": title, "force": true})})
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the create", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	var offered, stored int
	if err := w.db.Pool.QueryRow(t.Context(), `select c.related_count,
		(select count(*) from write_suggestions s where s.source_kind = 'issue' and s.source_issue_key = i.key and s.role = 'related')
		from issues i join related_checks c on c.source_kind = 'issue' and c.source_issue_key = i.key
		where i.project_key = $1 and i.title = $2`, commandWitnessProject, title).Scan(&offered, &stored); err != nil {
		t.Fatalf("read what the command's create offered: %v", err)
	}
	if offered == 0 || stored != offered {
		t.Fatalf("the command's create offered %d related items and stored %d, want each offered one stored", offered, stored)
	}
}

func TestGoingSessionGateSuggestionFailureKeepsTheCommittedCreate(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{testHooks: true})
	createTestIssue(t, w.alice, commandWitnessProject, "Archive search drops rows past offset fifty")
	seedExec(t, w.db, "refuse the post-commit offer batch", `
		create function refuse_command_offers() returns trigger language plpgsql as $$
		begin
			raise exception 'offer batch conflict' using errcode = '40001';
		end $$`)
	seedExec(t, w.db, "apply the offer fault only to suggestion storage", `
		create trigger refuse_command_offers before insert on write_suggestions
		for each row execute function refuse_command_offers()`)
	const title = "Rows past offset fifty disappear from the archive search"
	path, client := w.propose(t, "File the archive search issue", agentwire.PlanChange{Tool: "dispatch_issue",
		Arguments: commandJSON(t, map[string]any{"project": commandWitnessProject, "title": title, "force": true})})
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the create", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	ctx := testwait.Context(t)
	request := goingGateRequest(run, step)
	answer := requireGoingGateAnswer(t, testwait.Receive(t, "the committed create despite its offer failure",
		startGoingGateCall(ctx, client, request)))
	replay := requireGoingGateAnswer(t, testwait.Receive(t, "the committed create's saved answer",
		startGoingGateCall(ctx, client, request)))
	if !reflect.DeepEqual(answer, replay) {
		t.Fatalf("failed offer storage changed the saved answer: %+v vs %+v", answer, replay)
	}
	var offered, stored, created int
	if err := w.db.Pool.QueryRow(ctx, `select c.related_count,
		(select count(*) from write_suggestions s where s.source_kind = 'issue' and s.source_issue_key = i.key),
		(select count(*) from issues where project_key = $1 and title = $2)
		from issues i join related_checks c on c.source_kind = 'issue' and c.source_issue_key = i.key
		where i.project_key = $1 and i.title = $2`, commandWitnessProject, title).Scan(&offered, &stored, &created); err != nil {
		t.Fatalf("read the committed create and its refused offers: %v", err)
	}
	if offered == 0 || stored != 0 || created != 1 {
		t.Fatalf("create offered %d, stored %d and created %d issues, want offers, no stored offers and one issue", offered, stored, created)
	}
	attempts := readTestAttempts(t, w.alice, http.MethodPost, "/api/v2/issues")
	if len(attempts) != 1 || attempts[0].Status != http.StatusCreated {
		t.Fatalf("failed ancillary offer send caused another create attempt: %+v", attempts)
	}
	var preserved bool
	for _, reason := range attempts[0].DurableReasons {
		preserved = preserved || reason == "bare writing batch"
	}
	if !preserved {
		t.Fatalf("failed offer send lost its originating attempt's pre-send durability: %+v", attempts[0])
	}
	landings, err := goingplan.Landings(ctx, w.db.Pool, run.ID)
	if err != nil || len(landings) != 1 || landings[0].Effect == nil || landings[0].Effect.Kind != "create" {
		t.Fatalf("failed offer send left landings %+v, want one committed create (%v)", landings, err)
	}
}

type heldGoingConditionalEdit struct {
	docs.API
	artifact atomic.Pointer[string]
	entered  chan struct{}
	release  chan struct{}
	once     sync.Once
}

func (h *heldGoingConditionalEdit) AcquireConditionalEdit(ctx context.Context, artifact string) (func(), error) {
	release, err := h.API.AcquireConditionalEdit(ctx, artifact)
	wanted := h.artifact.Load()
	if err != nil || wanted == nil || artifact != *wanted {
		return release, err
	}
	h.once.Do(func() {
		close(h.entered)
		select {
		case <-h.release:
		case <-ctx.Done():
		}
	})
	return release, nil
}

func TestGoingSessionGateWaitsForDocumentPreparationWithoutATransaction(t *testing.T) {
	t.Parallel()
	hold := &heldGoingConditionalEdit{entered: make(chan struct{}), release: make(chan struct{})}
	resume := sync.OnceFunc(func() { close(hold.release) })
	defer resume()
	f := seedCommandDocument(t, newHeaderCommandWitnessWithOptions(t, testServerOptions{
		documentAPI: func(api docs.API) docs.API {
			hold.API = api
			return hold
		},
	}))
	hold.artifact.Store(&f.artifact)
	args := f.directEdit()
	args["artifact"] = f.artifact
	path, client := f.propose(t, "Edit the reviewed document", agentwire.PlanChange{
		Tool: commandDocumentEditTool, Arguments: commandJSON(t, args),
	})
	plan := f.readPlan(t, path)
	requireCommandStatus(t, "approve the direct edit", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	ctx := testwait.Context(t)
	request := goingGateRequest(run, step)
	first := startGoingGateCall(ctx, client, request)
	testwait.Receive(t, "the canonical handler's document admission", hold.entered)
	pid := requireGoingGateIdle(t, f.db, run.ID)
	duplicate := startGoingGateCall(ctx, client, request)
	otherIssue := createProjectIssue(t, f.alice, commandWitnessProject, "Unpublished tide notice", "")
	otherPath, otherClient := f.propose(t, "Publish the tide notice", e4Rename(t, otherIssue, "Published tide notice"))
	otherPlan := f.readPlan(t, otherPath)
	requireCommandStatus(t, "approve another run", f.review(t, otherPath, otherPlan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	otherRun, otherStep := claimCommandRows(t, otherClient, otherPlan.Run, []int{0})
	requireGoingGateAnswer(t, testwait.Receive(t, "another run while the document dependency is held",
		startGoingGateCall(ctx, otherClient, goingGateRequest(otherRun, otherStep))))
	if owner := requireGoingGateIdle(t, f.db, run.ID); owner != pid {
		t.Fatalf("document preparation moved gate session from %d to %d", pid, owner)
	}
	resume()
	answer := requireGoingGateAnswer(t, testwait.Receive(t, "the admitted document edit", first))
	replay := requireGoingGateAnswer(t, testwait.Receive(t, "the duplicate document edit", duplicate))
	if !reflect.DeepEqual(answer, replay) {
		t.Fatalf("document duplicate returned %+v, want saved answer %+v", replay, answer)
	}
	f.requireDocument(t, "one applied document edit", commandDocumentState{commandDocumentAfter, 2, 2})
	var queued, landings int
	if err := f.db.Pool.QueryRow(ctx, `select
		(select coalesce(sum(queued), 0)::int from doc_conditional_edit_queue where artifact_id = $1),
		(select count(*) from going_plan_landings where run_id = $2::uuid)`, f.artifact, run.ID).Scan(&queued, &landings); err != nil || queued != 0 || landings != 1 {
		t.Fatalf("document edit has %d queued and %d landings, want zero queued and one landing (%v)", queued, landings, err)
	}
}

func TestGoingSessionGateCleanupFailureKeepsCommittedAnswers(t *testing.T) {
	t.Parallel()
	trace := newGoingGateTrace()
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{store: reopenGoingGateStore(t, storetest.Open(t), trace)})
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the row", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	trace.mu.Lock()
	trace.failUnlock = true
	trace.mu.Unlock()
	applyCommandRows(t, client, plan.Run, []int{0})
	e4IssueTitle(t, w.alice, issue, "", "Published chart")
	requireGoingGateEffects(t, w.db, plan.Run, issue, 1)
	landings, err := goingplan.Landings(t.Context(), w.db.Pool, plan.Run)
	if err != nil || len(landings) != 1 || landings[0].Answer.Status != http.StatusOK {
		t.Fatalf("cleanup failure lost the saved apply answer: %+v (%v)", landings, err)
	}
	first := reverseCommand(w.alice, path)
	requireCommandStatus(t, "reverse despite failed gate release", first, http.StatusOK)
	second := reverseCommand(w.alice, path)
	requireCommandStatus(t, "replay reversal despite failed gate release", second, http.StatusOK)
	if !reflect.DeepEqual(decodeBody[goingplan.Undo](t, first), decodeBody[goingplan.Undo](t, second)) {
		t.Fatalf("gate cleanup failure changed reversal replay: %s vs %s", first.Body, second.Body)
	}
	e4IssueTitle(t, w.alice, issue, "", "Unpublished chart")
	var edits int
	if err := w.db.Pool.QueryRow(t.Context(), `select count(*) from events
		where issue_key = $1 and type = 'issue.updated' and actor->'act'->>'run' = $2`, issue, plan.Run).
		Scan(&edits); err != nil || edits != 2 {
		t.Fatalf("cleanup failures produced %d edits, want apply and one reversal (%v)", edits, err)
	}
	trace.mu.Lock()
	failures := trace.failedUnlocks
	trace.mu.Unlock()
	if failures != 3 {
		t.Fatalf("refused %d gate unlocks, want apply, reversal and replay", failures)
	}
}

func TestGoingSessionGateExcludesReversalUntilApplyRechecksItsLease(t *testing.T) {
	t.Parallel()
	trace := newGoingGateTrace()
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{store: reopenGoingGateStore(t, storetest.Open(t), trace)})
	otherTrace := newGoingGateTrace()
	other := newHeaderCommandWitnessWithOptions(t, testServerOptions{store: reopenGoingGateStore(t, w.db, otherTrace)})
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	entered, resume, _ := holdGoingCanonical(t, w.server)
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the held apply", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	ctx := testwait.Context(t)
	apply := startGoingGateCall(ctx, client, goingGateRequest(run, step))
	testwait.Receive(t, "the apply to hold its gate before the canonical write", entered)
	pid := requireGoingGateIdle(t, w.db, run.ID)
	if err := client.End(ctx, agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	var status int
	var body []byte
	go func() {
		response := reverseCommand(other.alice, path)
		status, body = response.Code, response.Body.Bytes()
		close(ended)
	}()
	for _, stage := range []string{"first try", "retry after refusal"} {
		if key := testwait.Receive(t, "the reversal's "+stage+" on the held run key", otherTrace.tried); key != "going_plan_writes:"+run.ID {
			t.Fatalf("reversal tried advisory key %q, want the held apply's run key", key)
		}
	}
	if owner := goingGateLockOwner(t, w.db, run.ID); owner != pid {
		t.Fatalf("reversal replaced held apply backend %d with %d", pid, owner)
	}
	select {
	case <-ended:
		t.Fatalf("reversal answered before the held apply finished: HTTP %d %s", status, body)
	default:
	}
	resume()
	refused := testwait.Receive(t, "the held apply to recheck its ended lease", apply)
	requireAgentCode(t, refused.err, agentwire.CodeStaleLease)
	testwait.Receive(t, "reversal after the stale apply rolls back", ended)
	var undo goingplan.Undo
	if err := json.Unmarshal(body, &undo); err != nil || status != http.StatusOK || undo.Run != run.ID || len(undo.Lines) != 0 {
		t.Fatalf("reversal of the uncommitted apply: HTTP %d %s (%v)", status, body, err)
	}
	e4IssueTitle(t, w.alice, issue, "", "Unpublished chart")
	requireGoingGateEffects(t, w.db, run.ID, issue, 0)
}
