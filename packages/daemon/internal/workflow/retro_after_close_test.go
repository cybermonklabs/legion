package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// retroOpened is when the clock of every rig of the retro Legion runs after a close starts. A test
// that needs a moment apart from it, a retro's bound say, moves the clock by hand (retroRig.at).
var retroOpened = time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)

// retroRig is the issues whose closes the tests of the retro after a close drive (INFRA-5602): the
// pool, the engine on a clock the test moves, the Dispatch sequence the next event of an issue
// takes, and apply, which applies a fact as the daemon does and fails the test on an error. The
// issues are the root LEGION-208 and the issues a test seeds beneath it on the Dispatch chain,
// which every decision reads from the copy (seedIssue writes each one's row of it); each one's run
// starts through the admission's own start of a first phase (StartFirstPhase) and moves on through
// the engine's transitions, so the record of the run is the one the engine itself writes.
type retroRig struct {
	pool   *pgxpool.Pool
	engine *Engine
	clock  *checkClock
	seq    int64
	apply  func(id string, fact intake.Fact) intake.Result
}

// newRetroRig is a rig over a clone of its own, under the project's default steps with the design
// gate off and the tester as the role of the production check.
func newRetroRig(t *testing.T) *retroRig {
	t.Helper()
	pool := migratedPool(t)
	clock := &checkClock{now: retroOpened}
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateOff.Steps(), ReviewRoundCap: 3,
		ProductionCheckBound: 48 * time.Hour, ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		Clock: clock.Now}, nil)
	return &retroRig{pool: pool, engine: engine, clock: clock, seq: 10, apply: applyFacts(t, pool, engine)}
}

// at moves the rig's clock to d past retroOpened.
func (r *retroRig) at(d time.Duration) { r.clock.now = retroOpened.Add(d) }

// root seeds the root LEGION-208 standing at at, generation 1, with its open pull request #42
// (stepRoot).
func (r *retroRig) root(t *testing.T, at phase.Phase) {
	t.Helper()
	stepRoot(t, r.pool, at)
}

// member seeds key beneath parent on the Dispatch chain, under the root LEGION-208, standing at at,
// generation 3, titled by its key, and its open pull request numbered pr (none for 0). Its record
// stores LEGION-208 as its tree, as the release before reads it; no decision reads that.
func (r *retroRig) member(t *testing.T, key, parent string, at phase.Phase, pr int) {
	t.Helper()
	seedIssue(t, r.pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: key, Parent: &parent, Phase: at, Generation: 3, Status: "in_progress", Rank: "V", LastDispatchSeq: 1})
	if pr != 0 {
		seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: pr,
			Branch: "legion/" + key, HeadSHA: "head-" + key, Failing: []string{}})
	}
}

// runTo starts key's first phase as the admission does (StartFirstPhase) and moves it on to at
// (walkTo).
func (r *retroRig) runTo(t *testing.T, key string, at phase.Phase) {
	t.Helper()
	firstStep(t, r.pool, r.engine, key)
	r.walkTo(t, key, at)
}

// walkTo moves key on through the default steps from where it stands until it stands in at:
// implementing, testing, reviewing, accepting, retro or merging. The move into retro is the
// owner's sign-off, which starts the retro's step row and queues the implementer's start of the
// retro.
func (r *retroRig) walkTo(t *testing.T, key string, at phase.Phase) {
	t.Helper()
	for _, step := range []struct {
		to      phase.Phase
		trigger TriggerKind
	}{
		{phase.Implementing, TriggerPlannerCompleted},
		{phase.Testing, TriggerImplementationReady},
		{phase.Reviewing, TriggerTesterPassed},
		{phase.Accepting, TriggerReviewApproved},
		{phase.Retro, TriggerSignOff},
		{phase.Merging, TriggerRetroCompleted},
	} {
		if issueAt(t, r.pool, key) == at {
			return
		}
		move(t, r.pool, r.engine, key, step.trigger, record.TaskPlace{}, record.PhaseRow{})
		if got := issueAt(t, r.pool, key); got != step.to {
			t.Fatalf("the %s of %s left it in %s, want %s", step.trigger, key, got, step.to)
		}
	}
	issueStandsIn(t, r.pool, key, at)
}

// moved is a Dispatch event of key moving it to status, as the record's own copy of the issue
// spells it (movedOf).
func (r *retroRig) moved(t *testing.T, key, status, session string) intake.DispatchIssue {
	t.Helper()
	issue := issueRecord(t, r.pool, key)
	if issue == nil {
		t.Fatalf("%s is not recorded", key)
	}
	return r.movedOf(*issue, status, session)
}

// movedOf is a Dispatch event of issue, as its record spells it, moving it to status, with the
// legion label every issue Legion records carries, at the rig's next sequence, written by session
// ("" for a person or the daemon).
func (r *retroRig) movedOf(issue record.Issue, status, session string) intake.DispatchIssue {
	r.seq++
	fact := intake.DispatchIssue{Key: issue.Key, ResolvedRepo: "sjawhar/legion", Seq: r.seq, Type: "issue.updated", Status: status, Title: issue.Title,
		Rank: issue.Rank, ActorSession: session, Labels: []string{dispatch.LegionLabel}}
	if issue.Parent != nil {
		fact.Parent = *issue.Parent
	}
	return fact
}

// event applies fact, a Dispatch event, in the daemon's handler order (daemon/workflow.go): the
// copy of Dispatch's issues first (blockers.Mirror), so every reading of the chain in the fact
// shows the status the event carries, then the engine. The boot's open of each run no start
// counted comes before it, and what it left is kept, as for every fact the rig applies
// (applyFacts).
func (r *retroRig) event(t *testing.T, id string, fact intake.DispatchIssue) intake.Result {
	t.Helper()
	bootBefore(t, r.pool, r.engine)
	result := applyMirrored(t, r.pool, r.engine, id, fact)
	factLeft(t, r.pool)
	return result
}

// person is a person's move of key to status in the Dispatch dashboard, applied as the daemon
// applies it (event); a refusal fails the test.
func (r *retroRig) person(t *testing.T, key, status string) {
	t.Helper()
	fact := r.moved(t, key, status, "")
	if result := r.event(t, fmt.Sprintf("%s-%s-%d", key, status, fact.Seq), fact); result.Refusal != nil {
		t.Fatalf("a person's %s on %s was refused: %+v", status, key, result.Refusal)
	}
}

// ownerSession is the session of the root's architect, the architect of an issue above each issue
// beneath the root on the Dispatch chain, so its done on a child stands (architectAbovesMove).
const ownerSession = "ses-root-architect"

// owner is the root architect's move of key to status, from its session (ownerSession, which
// seedOwner records).
func (r *retroRig) owner(t *testing.T, key, status string) {
	t.Helper()
	fact := r.moved(t, key, status, ownerSession)
	if result := r.event(t, fmt.Sprintf("%s-%s-%d-by-owner", key, status, fact.Seq), fact); result.Refusal != nil {
		t.Fatalf("the owning architect's %s on %s was refused: %+v", status, key, result.Refusal)
	}
}

// seedOwner records the root architect's claim holding ownerSession, as its launch leaves it, with
// each name its record gives that session held (claim_sessions, supervise.RecordedHolds), as its
// registration holds them, so the daemon publishes it as the root's architect.
func (r *retroRig) seedOwner(t *testing.T) {
	t.Helper()
	seedRunClaim(t, r.pool, "LEGION-208", claim.RoleArchitect, 1, "working", "", ownerSession)
	token := treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
	for _, hold := range supervise.RecordedHolds(ownerSession, "") {
		if _, err := r.pool.Exec(t.Context(), `insert into claim_sessions (project, kind, name, claim) values ('legion', $1, $2, $3)`,
			string(hold.Kind), hold.Name, token); err != nil {
			t.Fatalf("hold %s %s for the root architect's claim: %v", hold.Kind, hold.Name, err)
		}
	}
}

// report is the report of key's retro after its close, from the implementer's claim, on run
// generation, with a rating of the plan: the fact the completion route applies (intake.RetroReport).
func (r *retroRig) report(t *testing.T, key string, generation uint64) intake.Result {
	t.Helper()
	return r.apply(fmt.Sprintf("retro-after-close:%s:%d", key, generation), intake.RetroReport{Issue: key,
		Claim: claim.Token(treeRoleToken(t, key, claim.RoleImplementer)), Generation: generation,
		PlanRating: record.PlanRating{Rating: 4, Reason: "The plan put the tests first."}})
}

// landsClose is Dispatch's echo of the close the daemon queued for key (record.PendingClose), the
// merge's or close_root's, as an event of the daemon's own session: it lands the close
// (closeLanded), which moves key to phase done and out of Legion's work. A refusal fails the test.
func (r *retroRig) landsClose(t *testing.T, key string) {
	t.Helper()
	issue := issueRecord(t, r.pool, key)
	if issue == nil || issue.PendingClose == nil {
		t.Fatalf("%s = %+v, want it to hold the close the daemon queued", key, issue)
	}
	fact := r.movedOf(*issue, "done", "")
	fact.Type, fact.DaemonActor = "issue.closed", true
	if result := r.event(t, fmt.Sprintf("%s-closed-%d", key, fact.Seq), fact); result.Refusal != nil {
		t.Fatalf("Dispatch's echo of the daemon's close of %s was refused: %+v", key, result.Refusal)
	}
	leftIn(t, r.pool, key, "done", phase.Done)
}

// mark is the id of the newest outbox row, 0 for none: every row a later fact writes is newer.
func (r *retroRig) mark(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := r.pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from outbox`).Scan(&id); err != nil {
		t.Fatalf("read the newest outbox row: %v", err)
	}
	return id
}

// closeOnChecks is what closes key once its merge stood it in verifying at run: the outbox's read
// of its checks, which finds no check and no child and opens the production check, the tester's
// pass of that check's first look, and the read after the pass, which queues its close, and
// Dispatch's echo of that close (landsClose).
func (r *retroRig) closeOnChecks(t *testing.T, key string, run uint64) {
	t.Helper()
	issueStandsIn(t, r.pool, key, phase.Verifying)
	read := func(id string, after time.Duration) {
		r.apply(id, intake.CloseChecksRead{Issue: key, Generation: run, ReadAt: r.clock.now.Add(after),
			Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: key}}})
	}
	read("read:"+key, time.Second)
	check := productionCheck(t, r.pool, key)
	if check == nil {
		t.Fatalf("%s has no production check after the read of its checks", key)
	}
	if result := r.apply("look:"+key, intake.CheckReport{Issue: key, Look: 1, OpenedAt: check.OpenedAt, Verdict: "pass", Summary: "the change works in production"}); result.Refusal != nil {
		t.Fatalf("the pass of %s's production check was refused: %+v", key, result.Refusal)
	}
	read("read-after-the-pass:"+key, 2*time.Second)
	r.landsClose(t, key)
}

// readChecks applies the outbox's read of key's checks at run, begun a second after the rig's
// clock, answering checks and listing no child, as fact id.
func (r *retroRig) readChecks(id, key string, run uint64, checks ...dispatch.CheckBlock) {
	answer := answerOf(key, nil, checks...)
	r.apply(id, intake.CloseChecksRead{Issue: key, Generation: run, ReadAt: r.clock.now.Add(time.Second), Answer: &answer})
}

// issueStandsIn fails unless key stands in want.
func issueStandsIn(t *testing.T, pool *pgxpool.Pool, key string, want phase.Phase) {
	t.Helper()
	if got := issueAt(t, pool, key); got != want {
		t.Fatalf("%s stands in %s, want %s", key, got, want)
	}
}

// leftIn fails unless key is out of Legion's work at Dispatch's status, standing in at: a person's
// move out of work keeps the phase the issue stood in (R20 of dispatch://INFRA-3320), and the
// landing of the daemon's own close moves it to phase done (closeLanded).
func leftIn(t *testing.T, pool *pgxpool.Pool, key, status string, at phase.Phase) {
	t.Helper()
	if issue := issueRecord(t, pool, key); issue == nil || issue.Phase != at || issue.Status != status || record.InLegionsWork(*issue) {
		t.Fatalf("%s = %+v, want it out of Legion's work at %s, standing in %s", key, issue, status, at)
	}
}

// seedRunClaim records the claim of role on issue, serving run generation, in state (suspended
// where suspendedBy names who suspended it), holding session. Its stored tree is LEGION-208, as the
// release before reads it.
func seedRunClaim(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, generation uint64, state, suspendedBy, session string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		suspended_by, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', 'LEGION-208', $2, $3, 1, $4, '', $5, $6, $7, 0, 0, 0, 0)
		on conflict (token) do update set state = excluded.state, suspended_by = excluded.suspended_by, session = excluded.session,
		serving_generation = excluded.serving_generation`,
		treeRoleToken(t, issue, role), issue, string(role), session, state, suspendedBy, int64(generation)); err != nil {
		t.Fatalf("seed the %s claim of %s: %v", role, issue, err)
	}
}

// deliverRetro stands for the outbox having run the start of key's retro, which the move into
// retro queued: the start's row is gone, as the outbox deletes a row it ran, and the implementer's
// claim is working the retro of run generation. A retro whose start is still queued is one the
// outbox has not delivered (c20); this one is running (c13, s9).
func deliverRetro(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = $1
		and payload->>'op' = 'start' and payload->>'phase' = 'retro'`, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("deliver the start of %s's retro: %d rows, %v; want its one queued start", key, tag.RowsAffected(), err)
	}
	seedRunClaim(t, pool, key, claim.RoleImplementer, generation, "working", "", "ses-implementer-"+key)
}

// rowsSince is issue's outbox rows of kind newer than mark, oldest first.
func rowsSince(t *testing.T, pool *pgxpool.Pool, issue, kind string, mark int64) []outboxRow {
	t.Helper()
	var got []outboxRow
	for _, row := range issueOutboxOf(t, pool, issue, kind) {
		if row.id > mark {
			got = append(got, row)
		}
	}
	return got
}

// supervisesSince decodes issue's supervise rows newer than mark, oldest first.
func supervisesSince(t *testing.T, pool *pgxpool.Pool, issue string, mark int64) []record.SuperviseRequest {
	t.Helper()
	var got []record.SuperviseRequest
	for _, row := range rowsSince(t, pool, issue, string(record.OutboxKindSupervise), mark) {
		got = append(got, decodeSupervise(t, row))
	}
	return got
}

// retroStartsOf is every start among requests that delivers a retro after a close: it names the
// run the retro is of (record.SuperviseRequest.RetroRun).
func retroStartsOf(requests []record.SuperviseRequest) []record.SuperviseRequest {
	var got []record.SuperviseRequest
	for _, request := range requests {
		if request.Op == "start" && request.RetroRun != 0 {
			got = append(got, request)
		}
	}
	return got
}

// retroWakesOf is every start among requests marked as a retro's wake
// (record.SuperviseRequest.RetroWake).
func retroWakesOf(requests []record.SuperviseRequest) []record.SuperviseRequest {
	var got []record.SuperviseRequest
	for _, request := range requests {
		if request.Op == "start" && request.RetroWake {
			got = append(got, request)
		}
	}
	return got
}

// phaseStartsOf is every start among requests of the phase at.
func phaseStartsOf(requests []record.SuperviseRequest, at phase.Phase) []record.SuperviseRequest {
	var got []record.SuperviseRequest
	for _, request := range requests {
		if request.Op == "start" && request.Phase == at {
			got = append(got, request)
		}
	}
	return got
}

// checkStartsOf is every start among requests of a production check's look.
func checkStartsOf(requests []record.SuperviseRequest) []record.SuperviseRequest {
	var got []record.SuperviseRequest
	for _, request := range requests {
		if request.Op == "start" && request.CheckLook != 0 {
			got = append(got, request)
		}
	}
	return got
}

// stopsOf is every row among requests that stops role's claim: a close of the issue, a suspend and
// a close of the tree.
func stopsOf(requests []record.SuperviseRequest, role claim.Role) []record.SuperviseRequest {
	var got []record.SuperviseRequest
	for _, request := range requests {
		if request.Role == role && (request.Op == "issue_close" || request.Op == "suspend" || request.Op == "tree_close") {
			got = append(got, request)
		}
	}
	return got
}

// retroStepsSince is the writes of issue's step records newer than mark that are of its retro: the
// starts, the ends, and every write carrying a rating of the plan, each in the order written.
func retroStepsSince(t *testing.T, pool *pgxpool.Pool, issue string, mark int64) (starts, ends, rated []record.StepRecord) {
	t.Helper()
	for _, row := range rowsSince(t, pool, issue, string(record.OutboxKindStepRecord), mark) {
		var write record.StepRecord
		if err := json.Unmarshal(row.payload, &write); err != nil {
			t.Fatalf("decode step record row %d of %s: %v", row.id, issue, err)
		}
		switch {
		case write.PlanRating != nil:
			rated = append(rated, write)
		case write.Kind != "retro":
		case isStart(write):
			starts = append(starts, write)
		case isEnd(write):
			ends = append(ends, write)
		}
	}
	return starts, ends, rated
}

// retroStartedAt is when the newest start of key's retro step row started, from the step records
// its outbox holds.
func retroStartedAt(t *testing.T, pool *pgxpool.Pool, key string) time.Time {
	t.Helper()
	starts, _, _ := retroStepsSince(t, pool, key, 0)
	if len(starts) == 0 || starts[len(starts)-1].StartedAt == nil {
		t.Fatalf("%s's step records hold no start of its retro: %+v", key, starts)
	}
	return *starts[len(starts)-1].StartedAt
}

// runRetroRow is one row of run_retros as SQL reads it: the record of one run of an issue, the one
// source of whether the run started, whether it had its retro, and of the retro after its close.
type runRetroRow struct {
	generation                               uint64
	tree                                     string
	startedAt                                time.Time
	retroStartedAt, openedAt, boundAt, ended *time.Time
	agent                                    string
	entry                                    int64
	outcome                                  record.RetroOutcome
	endedBy                                  record.RetroEndCause
}

// open is whether the row holds a retro after a close that has not ended.
func (row runRetroRow) open() bool { return row.openedAt != nil && row.ended == nil }

// runRetrosOf reads issue's rows of run_retros, newest run first. It reads the table through SQL,
// not through the record's methods, so a row is judged by what the database holds.
func runRetrosOf(t *testing.T, pool *pgxpool.Pool, issue string) []runRetroRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, entry, ended_at, outcome, ended_by
		from run_retros where issue = $1 order by generation desc`, issue)
	if err != nil {
		t.Fatalf("read the run_retros rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var got []runRetroRow
	for rows.Next() {
		var row runRetroRow
		var generation int64
		if err := rows.Scan(&generation, &row.tree, &row.startedAt, &row.retroStartedAt, &row.openedAt, &row.boundAt, &row.agent, &row.entry, &row.ended,
			&row.outcome, &row.endedBy); err != nil {
			t.Fatalf("scan a run_retros row of %s: %v", issue, err)
		}
		row.generation = uint64(generation)
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the run_retros rows of %s: %v", issue, err)
	}
	return got
}

// runRetroOf is issue's row of run generation, and whether run_retros holds one.
func runRetroOf(t *testing.T, pool *pgxpool.Pool, issue string, generation uint64) (runRetroRow, bool) {
	t.Helper()
	for _, row := range runRetrosOf(t, pool, issue) {
		if row.generation == generation {
			return row, true
		}
	}
	return runRetroRow{}, false
}

// assertOneRetroStart fails unless the rows since mark hold exactly one start of key's retro after
// its close, and no start of the retro phase: the implementer's (the retro's agent on main), naming
// run, no phase, no entry and no look, at the issue's generation as it stands, whose task opens as
// every retro task does (taskOpening at the retro: the working copy line, which a rig that places
// no working copy writes naming the branch alone, then the continue line). It answers that start.
func assertOneRetroStart(t *testing.T, pool *pgxpool.Pool, key string, run uint64, mark int64) record.SuperviseRequest {
	t.Helper()
	issue := issueRecord(t, pool, key)
	supervises := supervisesSince(t, pool, key, mark)
	starts := retroStartsOf(supervises)
	if len(starts) != 1 {
		t.Fatalf("starts of %s's retro after its close = %+v, want exactly one, of run %d", key, starts, run)
	}
	start := starts[0]
	if start.Role != claim.RoleImplementer || start.RetroRun != run || start.Phase != "" || start.Entry != 0 || start.CheckLook != 0 ||
		start.RetroWake || start.WakeKind != "" || start.News || start.NeedsSlot || start.Tree != issue.Tree || start.Generation != issue.Generation {
		t.Fatalf("the start of %s's retro after its close = %+v, want the implementer's, of run %d, with no phase, entry or look, at generation %d of tree %s",
			key, start, run, issue.Generation, issue.Tree)
	}
	retro := *issue
	retro.Phase = phase.Retro
	if lead := taskOpening(retro, WorkingCopy(retro, nil)); !strings.HasPrefix(start.Task, lead) {
		t.Fatalf("the task of %s's retro after its close = %q, want it to open %q", key, start.Task, lead)
	}
	if phased := phaseStartsOf(supervises, phase.Retro); len(phased) != 0 {
		t.Fatalf("starts of %s's retro phase after its close = %+v, want none: the retro after a close names no phase", key, phased)
	}
	return start
}

// assertSpared fails unless nothing since mark stops a claim of roles on key, and no IssueSuspend
// of key is queued since mark: the close keeps the retro's agent, and the pod it works in, with
// any role it spares beside it.
func assertSpared(t *testing.T, pool *pgxpool.Pool, key string, mark int64, roles ...claim.Role) {
	t.Helper()
	supervises := supervisesSince(t, pool, key, mark)
	for _, role := range roles {
		if stops := stopsOf(supervises, role); len(stops) != 0 {
			t.Fatalf("the close of %s stopped its %s: %+v, want the claim spared", key, role, stops)
		}
	}
	if got := rowsSince(t, pool, key, string(record.OutboxKindIssueSuspend), mark); len(got) != 0 {
		t.Fatalf("issue_suspend rows of %s since its close = %d, want none while its spared claims hold the pod", key, len(got))
	}
}

// assertRunRetroOpen fails unless the row of key's run holds a retro after its close that is open,
// run by agent and bound at bound, and the bound row is queued for that run at that moment.
func assertRunRetroOpen(t *testing.T, pool *pgxpool.Pool, key string, run uint64, agent string, bound time.Time, mark int64) {
	t.Helper()
	bounds := rowsSince(t, pool, key, string(record.OutboxKindRetroBound), mark)
	if len(bounds) != 1 || !bounds[0].nextAt.Equal(bound) {
		t.Fatalf("retro_bound rows of %s since its close = %+v, want one due at %s", key, bounds, bound)
	}
	var payload record.RetroBound
	if err := json.Unmarshal(bounds[0].payload, &payload); err != nil || payload.Generation != run {
		t.Fatalf("the retro_bound row of %s = %s (%v), want it of run %d", key, bounds[0].payload, err, run)
	}
	row, found := runRetroOf(t, pool, key, run)
	if !found || !row.open() || row.boundAt == nil || !row.boundAt.Equal(bound) || row.agent != agent {
		t.Fatalf("the run_retros row of %s run %d = %+v (found %t), want a retro after its close open, by %s, bound at %s", key, run, row, found, agent, bound)
	}
}

// assertRetroOwed fails unless the close since mark owes key the retro of run and starts it: one
// start of it (assertOneRetroStart), one start of the retro's step row under the implementer's
// claim at run, the implementer spared with no IssueSuspend (assertSpared), and the run's record
// open, bound 24 hours after the step row's start (assertRunRetroOpen). It answers the start.
func assertRetroOwed(t *testing.T, pool *pgxpool.Pool, key string, run uint64, mark int64) record.SuperviseRequest {
	t.Helper()
	start := assertOneRetroStart(t, pool, key, run, mark)
	agent := treeRoleToken(t, key, claim.RoleImplementer)
	steps, ends, _ := retroStepsSince(t, pool, key, mark)
	if len(steps) != 1 || steps[0].Agent != agent || steps[0].Generation != run || steps[0].StartedAt == nil || len(ends) != 0 {
		t.Fatalf("the retro step rows of %s since its close: starts %+v, ends %+v; want one start, by %s, of run %d, and no end", key, steps, ends, agent, run)
	}
	assertSpared(t, pool, key, mark, claim.RoleImplementer)
	assertRunRetroOpen(t, pool, key, run, agent, steps[0].StartedAt.Add(RetroAfterCloseBound), mark)
	return start
}

// assertNoRetroQueued fails unless nothing since mark starts a retro of key: no start of a retro
// after a close, no start of the retro phase, no start of a retro step row and no bound row.
func assertNoRetroQueued(t *testing.T, pool *pgxpool.Pool, key string, mark int64) {
	t.Helper()
	supervises := supervisesSince(t, pool, key, mark)
	if starts := retroStartsOf(supervises); len(starts) != 0 {
		t.Fatalf("starts of a retro after the close of %s = %+v, want none", key, starts)
	}
	if starts := phaseStartsOf(supervises, phase.Retro); len(starts) != 0 {
		t.Fatalf("starts of %s's retro phase since its close = %+v, want none", key, starts)
	}
	if steps, _, _ := retroStepsSince(t, pool, key, mark); len(steps) != 0 {
		t.Fatalf("retro step starts of %s since its close = %+v, want none", key, steps)
	}
	if bounds := rowsSince(t, pool, key, string(record.OutboxKindRetroBound), mark); len(bounds) != 0 {
		t.Fatalf("retro_bound rows of %s since its close = %d, want none", key, len(bounds))
	}
}

// assertClosedAsToday fails unless the close since mark stopped key's implementer stops times and
// queued suspensions IssueSuspend rows: what a close that owes no retro does, as it did before.
func assertClosedAsToday(t *testing.T, pool *pgxpool.Pool, key string, mark int64, stops, suspensions int) {
	t.Helper()
	if got := stopsOf(supervisesSince(t, pool, key, mark), claim.RoleImplementer); len(got) != stops {
		t.Fatalf("stops of %s's implementer since its close = %+v, want %d", key, got, stops)
	}
	if got := rowsSince(t, pool, key, string(record.OutboxKindIssueSuspend), mark); len(got) != suspensions {
		t.Fatalf("issue_suspend rows of %s since its close = %d, want %d", key, len(got), suspensions)
	}
}

// assertRetroHad fails unless key's newest run is run and its record says the retro started in it
// before the close, and holds no retro after a close.
func assertRetroHad(t *testing.T, pool *pgxpool.Pool, key string, run uint64) {
	t.Helper()
	rows := runRetrosOf(t, pool, key)
	if len(rows) == 0 || rows[0].generation != run || rows[0].retroStartedAt == nil || rows[0].openedAt != nil {
		t.Fatalf("the run_retros rows of %s = %+v, want run %d newest, its retro started, and no retro after a close", key, rows, run)
	}
}

// assertNeverStarted fails unless run_retros holds no row of key: no run of it ever started.
func assertNeverStarted(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if rows := runRetrosOf(t, pool, key); len(rows) != 0 {
		t.Fatalf("the run_retros rows of %s = %+v, want none: no run of it started", key, rows)
	}
}

// closedInItsRetro is row c13: a child closed by a person while its retro runs, which keeps the
// phase it stood in, keeps that retro's turn, its step row and its claim, the close starts nothing
// of the retro, and the run's record opens on the running retro with the implementer's retro
// entry, on which its completion is taken.
// newsQueued first queues a start of the implementer for news alone at the retro, as the news of
// an approved design queues one (design_news.go): that start brings the claim no work of the
// retro, so the close still reads the retro as running rather than queued, and opens no second.
func closedInItsRetro(t *testing.T, newsQueued bool) {
	t.Helper()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	r.runTo(t, "LEGION-209", phase.Retro)
	deliverRetro(t, r.pool, "LEGION-209", 3)
	if newsQueued {
		seedOutboxRow(t, r.pool, "LEGION-209", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer,
			Generation: 3, Phase: phase.Retro, News: true})
	}
	started := retroStartedAt(t, r.pool, "LEGION-209")
	r.at(2 * time.Hour)
	mark := r.mark(t)
	r.person(t, "LEGION-209", "done")
	leftIn(t, r.pool, "LEGION-209", "done", phase.Retro)
	supervises := supervisesSince(t, r.pool, "LEGION-209", mark)
	if starts := append(retroStartsOf(supervises), phaseStartsOf(supervises, phase.Retro)...); len(starts) != 0 {
		t.Fatalf("starts of the child's retro since its close = %+v, want none: the running retro keeps its turn", starts)
	}
	if starts, ends, _ := retroStepsSince(t, r.pool, "LEGION-209", mark); len(starts) != 0 || len(ends) != 0 {
		t.Fatalf("the running retro's step row at the close: starts %+v, ends %+v; want neither: the retro keeps its turn and its row", starts, ends)
	}
	assertSpared(t, r.pool, "LEGION-209", mark, claim.RoleImplementer)
	assertRunRetroOpen(t, r.pool, "LEGION-209", 3, treeRoleToken(t, "LEGION-209", claim.RoleImplementer), started.Add(RetroAfterCloseBound), mark)
	var entry int64
	if err := r.pool.QueryRow(t.Context(), `select entry from phases where issue = 'LEGION-209' and role = 'implementer'`).Scan(&entry); err != nil {
		t.Fatalf("read the implementer's phases row of the child: %v", err)
	}
	if row, _ := runRetroOf(t, r.pool, "LEGION-209", 3); entry == 0 || row.entry != entry {
		t.Fatalf("the run_retros row of the child names entry %d, want the implementer's retro entry %d: the running retro's completion is taken on it",
			row.entry, entry)
	}
}

// Every way an issue reaches done today, each a row of the inventory of INFRA-5602's plan (R1 and
// R3 are over the class of closes): a close of a run that started — by the issue's own first phase
// or by the first phase of an issue beneath it — whose retro never started owes that run its retro,
// and the close starts it after the fact, as a production check's look starts after a merge. The
// start is the implementer's (the agent of the retro on main), names the run and no phase, and
// carries the retro's task; the implementer's claim is spared, with any checking role, so no
// IssueSuspend takes the pod; the retro's step row starts under that claim, and the run's record
// opens the retro with its bound, 24 hours after that start. A close of a run that had its retro —
// one that passed, one that moved the work back, one after an earlier close of the run — owes none,
// nor does a close of an issue Legion never started; such a close stops the claims as it did
// before. A merged issue closes on its checks once its production check closed in verifying, so
// that close spares no checking role and writes the one IssueSuspend; one whose next change ended
// before its retro owes that change's run its retro there, and the retro's end writes the
// suspension of that run. An issue parked in backlog, icebox or triage and then closed gets its
// retro at the close, never at the park. A retro running at the close keeps its turn and its step
// row; one whose start is queued and not delivered goes out with no phase on the same step row.
// The owning architect's done on a child whose work merged is set back, since its checks decide
// its close (D16), so a person closes such a child here. A person's close keeps the phase the
// issue stood in, and the daemon's own close, the merge's, close_root's or the checks', lands at
// Dispatch's echo of it (landsClose). What becomes of an issue's parent decides nothing of the
// issue's retro: the parent's move out of Legion's work stops nothing of the issue (R17 of
// dispatch://INFRA-3320).
func TestEveryCloseOfAStartedRunWithNoRetroStartsItsRetro(t *testing.T) {
	t.Parallel()
	parks := []string{"backlog", "icebox", "triage"}
	type row struct {
		name string
		run  func(t *testing.T)
	}
	rows := []row{
		{"c1 a child in implementing, its owning architect's done", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Implementing)
			r.seedOwner(t)
			mark := r.mark(t)
			r.owner(t, "LEGION-209", "done")
			leftIn(t, r.pool, "LEGION-209", "done", phase.Implementing)
			assertRetroOwed(t, r.pool, "LEGION-209", 3, mark)
		}},
		{"c2 a child in testing, a person's done", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Testing)
			mark := r.mark(t)
			r.person(t, "LEGION-209", "done")
			leftIn(t, r.pool, "LEGION-209", "done", phase.Testing)
			assertRetroOwed(t, r.pool, "LEGION-209", 3, mark)
		}},
		{"c3 a running root after its first phase, a person's done", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Admitted)
			r.runTo(t, "LEGION-208", phase.Implementing)
			mark := r.mark(t)
			r.person(t, "LEGION-208", "done")
			leftIn(t, r.pool, "LEGION-208", "done", phase.Implementing)
			assertRetroOwed(t, r.pool, "LEGION-208", 1, mark)
		}},
	}
	for _, park := range parks {
		rows = append(rows,
			row{"c4 a child moved to " + park + ", then a person's done", func(t *testing.T) {
				r := newRetroRig(t)
				r.root(t, phase.Implementing)
				r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
				r.runTo(t, "LEGION-209", phase.Implementing)
				parked := r.mark(t)
				r.person(t, "LEGION-209", park)
				leftIn(t, r.pool, "LEGION-209", park, phase.Implementing)
				assertNoRetroQueued(t, r.pool, "LEGION-209", parked)
				mark := r.mark(t)
				r.person(t, "LEGION-209", "done")
				assertRetroOwed(t, r.pool, "LEGION-209", 3, mark)
			}},
			row{"c5 a root moved to " + park + ", then a person's done", func(t *testing.T) {
				r := newRetroRig(t)
				r.root(t, phase.Admitted)
				r.runTo(t, "LEGION-208", phase.Implementing)
				r.person(t, "LEGION-208", park)
				leftIn(t, r.pool, "LEGION-208", park, phase.Implementing)
				mark := r.mark(t)
				r.person(t, "LEGION-208", "done")
				assertRetroOwed(t, r.pool, "LEGION-208", 1, mark)
			}},
			row{"c24 a child whose parent a person moved to " + park + ", a person's done", func(t *testing.T) {
				r := newRetroRig(t)
				r.root(t, phase.Implementing)
				r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
				r.runTo(t, "LEGION-209", phase.Implementing)
				parked := r.mark(t)
				r.person(t, "LEGION-208", park)
				leftIn(t, r.pool, "LEGION-208", park, phase.Implementing)
				if child := issueRecord(t, r.pool, "LEGION-209"); child.Phase != phase.Implementing || !record.InLegionsWork(*child) {
					t.Fatalf("the child once its parent left Legion's work = %+v, want it still in its work, in implementing", child)
				}
				supervises := supervisesSince(t, r.pool, "LEGION-209", parked)
				for _, role := range claim.Roles {
					if stops := stopsOf(supervises, role); len(stops) != 0 {
						t.Fatalf("the parent's move to %s stopped the child's %s: %+v, want nothing of the child stopped", park, role, stops)
					}
				}
				mark := r.mark(t)
				r.person(t, "LEGION-209", "done")
				assertRetroOwed(t, r.pool, "LEGION-209", 3, mark)
			}},
		)
	}
	rows = append(rows,
		row{"c8 a parent held before its retro for its children, a person's done", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Admitted)
			seedStepsPlan(t, r.pool, "LEGION-208", 1, "implementer", "reviewer")
			move(t, r.pool, r.engine, "LEGION-208", TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			move(t, r.pool, r.engine, "LEGION-208", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			// The child enters once the parent stands in reviewing: an open Dispatch child holds each
			// start of planning through accepting in awaiting_children, and the retro's is none of them.
			r.member(t, heldParentChild, "LEGION-208", phase.Implementing, 43)
			approveReview(t, r.pool, r.engine)
			if held := issueRecord(t, r.pool, "LEGION-208"); !record.HeldForChildren(*held) {
				t.Fatalf("the parent = %+v, want it held before its retro for its children", held)
			}
			mark := r.mark(t)
			r.person(t, "LEGION-208", "done")
			assertRetroOwed(t, r.pool, "LEGION-208", 1, mark)
		}},
		row{"c9 a parent that never started a phase of its own, whose child started, a person's done", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 0)
			r.member(t, "LEGION-210", "LEGION-209", phase.Admitted, 44)
			r.runTo(t, "LEGION-210", phase.Planning)
			issueStandsIn(t, r.pool, "LEGION-209", phase.Admitted)
			if starts := roleStartsOf(t, r.pool, "LEGION-209", claim.RoleImplementer); len(starts) != 0 {
				t.Fatalf("starts of the parent's implementer = %+v, want none: it never launched", starts)
			}
			var claims int
			if err := r.pool.QueryRow(t.Context(), `select count(*) from claims where token = $1`,
				treeRoleToken(t, "LEGION-209", claim.RoleImplementer)).Scan(&claims); err != nil || claims != 0 {
				t.Fatalf("claims of the parent's implementer = %d, %v; want none", claims, err)
			}
			mark := r.mark(t)
			r.person(t, "LEGION-209", "done")
			assertRetroOwed(t, r.pool, "LEGION-209", 3, mark)
		}},
		row{"c10 close_root on a root in admitted whose child started and closed", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Admitted)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Planning)
			r.person(t, "LEGION-209", "done")
			leftIn(t, r.pool, "LEGION-209", "done", phase.Planning)
			issueStandsIn(t, r.pool, "LEGION-208", phase.Admitted)
			mark := r.mark(t)
			if result := r.apply("close-root", intake.CloseRoot{Issue: "LEGION-208", Reason: "the person decided the tree is done"}); result.Refusal != nil {
				t.Fatalf("close_root was refused: %+v", result.Refusal)
			}
			r.landsClose(t, "LEGION-208")
			assertRetroOwed(t, r.pool, "LEGION-208", 1, mark)
		}},
		row{"c11 a child whose parent a person moved to backlog, its pull request merged early, a person's done", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Implementing)
			r.person(t, "LEGION-208", "backlog")
			leftIn(t, r.pool, "LEGION-208", "backlog", phase.Implementing)
			r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
			issueStandsIn(t, r.pool, "LEGION-209", phase.Implementing)
			if notices := noticesOf(t, r.pool, "LEGION-209", "pr-merged"); len(notices) != 1 {
				t.Fatalf("pr-merged notices of the child = %+v, want the one the early merge sends", notices)
			}
			mark := r.mark(t)
			r.person(t, "LEGION-209", "done")
			assertRetroOwed(t, r.pool, "LEGION-209", 3, mark)
			if checks := checkStartsOf(supervisesSince(t, r.pool, "LEGION-209", mark)); len(checks) != 1 || checks[0].Role != claim.RoleTester {
				t.Fatalf("starts of the child's check = %+v, want the tester's look beside the retro", checks)
			}
			assertSpared(t, r.pool, "LEGION-209", mark, claim.RoleTester)
		}},
		row{"c12 a child in testing whose pull request merged, a person's done", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Testing)
			r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
			issueStandsIn(t, r.pool, "LEGION-209", phase.Testing)
			mark := r.mark(t)
			r.person(t, "LEGION-209", "done")
			assertRetroOwed(t, r.pool, "LEGION-209", 3, mark)
			if checks := checkStartsOf(supervisesSince(t, r.pool, "LEGION-209", mark)); len(checks) != 1 || checks[0].Role != claim.RoleTester {
				t.Fatalf("starts of the child's check = %+v, want the tester's look beside the retro", checks)
			}
			assertSpared(t, r.pool, "LEGION-209", mark, claim.RoleTester, claim.RoleImplementer)
		}},
		row{"c13 an issue in retro, a person's done", func(t *testing.T) { closedInItsRetro(t, false) }},
		row{"c13 an issue in retro with a start of the implementer queued for news alone, a person's done", func(t *testing.T) {
			closedInItsRetro(t, true)
		}},
		row{"c14 an issue closed on its checks after its merge from merging", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Merging)
			mark := r.mark(t)
			r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
			r.closeOnChecks(t, "LEGION-209", 3)
			assertNoRetroQueued(t, r.pool, "LEGION-209", mark)
			assertClosedAsToday(t, r.pool, "LEGION-209", mark, 1, 1)
			assertRetroHad(t, r.pool, "LEGION-209", 3)
		}},
		row{"c15 a merged parent that closes on its checks once the last issue beneath it leaves", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Merging)
			r.member(t, "LEGION-210", "LEGION-209", phase.Implementing, 0)
			r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
			issueStandsIn(t, r.pool, "LEGION-209", phase.Verifying)
			mark := r.mark(t)
			r.person(t, "LEGION-210", "done")
			r.closeOnChecks(t, "LEGION-209", 3)
			assertNoRetroQueued(t, r.pool, "LEGION-209", mark)
			assertClosedAsToday(t, r.pool, "LEGION-209", mark, 1, 1)
			assertRetroHad(t, r.pool, "LEGION-209", 3)
		}},
		row{"c16 a retro passed, the merger returned the work, then a person's done", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Merging)
			move(t, r.pool, r.engine, "LEGION-209", TriggerBackward, stepPlace(2), record.PhaseRow{})
			issueStandsIn(t, r.pool, "LEGION-209", phase.Implementing)
			mark := r.mark(t)
			r.person(t, "LEGION-209", "done")
			assertNoRetroQueued(t, r.pool, "LEGION-209", mark)
			assertClosedAsToday(t, r.pool, "LEGION-209", mark, 1, 1)
			assertRetroHad(t, r.pool, "LEGION-209", 3)
		}},
		row{"c17 a child closed before its first phase", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			mark := r.mark(t)
			r.person(t, "LEGION-209", "done")
			leftIn(t, r.pool, "LEGION-209", "done", phase.Admitted)
			assertNoRetroQueued(t, r.pool, "LEGION-209", mark)
			assertClosedAsToday(t, r.pool, "LEGION-209", mark, 1, 1)
			assertNeverStarted(t, r.pool, "LEGION-209")
		}},
		row{"c17 a root close_root'd in admitted with nothing started beneath", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Admitted)
			mark := r.mark(t)
			if result := r.apply("close-root", intake.CloseRoot{Issue: "LEGION-208", Reason: "the person decided no change is needed"}); result.Refusal != nil {
				t.Fatalf("close_root was refused: %+v", result.Refusal)
			}
			r.landsClose(t, "LEGION-208")
			assertNoRetroQueued(t, r.pool, "LEGION-208", mark)
			assertClosedAsToday(t, r.pool, "LEGION-208", mark, 1, 1)
			assertNeverStarted(t, r.pool, "LEGION-208")
		}},
		row{"c18 a child stopped and set back to todo, which returns it to work in its run, then a person's done", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Implementing)
			r.person(t, "LEGION-209", "backlog")
			r.person(t, "LEGION-209", "todo")
			if child := issueRecord(t, r.pool, "LEGION-209"); child.Phase != phase.Implementing || child.Generation != 3 || !record.InLegionsWork(*child) {
				t.Fatalf("the child set back to todo = %+v, want it back in its work, in implementing, in its run (generation 3)", child)
			}
			mark := r.mark(t)
			r.person(t, "LEGION-209", "done")
			assertRetroOwed(t, r.pool, "LEGION-209", 3, mark)
		}},
		row{"c18 a child its merge closed, set back to todo and closed before run 2's first phase, run 1 had its retro", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Merging)
			r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
			r.landsClose(t, "LEGION-209")
			r.person(t, "LEGION-209", "todo")
			if child := issueRecord(t, r.pool, "LEGION-209"); child.Phase != phase.Admitted || child.Generation != 4 {
				t.Fatalf("the child set back to todo = %+v, want run 2 (generation 4) at admitted", child)
			}
			mark := r.mark(t)
			r.person(t, "LEGION-209", "done")
			assertNoRetroQueued(t, r.pool, "LEGION-209", mark)
			assertClosedAsToday(t, r.pool, "LEGION-209", mark, 1, 1)
			assertRetroHad(t, r.pool, "LEGION-209", 3)
		}},
		row{"c18 a child closed, set back to todo in its run and closed again, its retro after the first close ended by the todo", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Implementing)
			r.person(t, "LEGION-209", "done")
			r.person(t, "LEGION-209", "todo")
			if child := issueRecord(t, r.pool, "LEGION-209"); child.Phase != phase.Implementing || child.Generation != 3 || !record.InLegionsWork(*child) {
				t.Fatalf("the child set back to todo = %+v, want it back in its work, in implementing, in its run (generation 3)", child)
			}
			mark := r.mark(t)
			r.person(t, "LEGION-209", "done")
			assertNoRetroQueued(t, r.pool, "LEGION-209", mark)
			assertClosedAsToday(t, r.pool, "LEGION-209", mark, 1, 1)
			rows := runRetrosOf(t, r.pool, "LEGION-209")
			if len(rows) != 1 || rows[0].generation != 3 || rows[0].openedAt == nil || rows[0].ended == nil || rows[0].endedBy != record.RetroEndTodo {
				t.Fatalf("the run_retros rows of the child = %+v, want its run (generation 3) alone, its retro after the first close opened and ended by the todo", rows)
			}
		}},
		row{"c19 a waiting root that leaves while the operator runs a tree under its key", func(t *testing.T) {
			r := newRetroRig(t)
			seedIssue(t, r.pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
			seedOperatorTree(t, r.pool, "LEGION-208")
			mark := r.mark(t)
			r.person(t, "LEGION-208", "done")
			leftIn(t, r.pool, "LEGION-208", "done", phase.Admitted)
			assertNoRetroQueued(t, r.pool, "LEGION-208", mark)
			assertClosedAsToday(t, r.pool, "LEGION-208", mark, 0, 0)
			assertNeverStarted(t, r.pool, "LEGION-208")
		}},
		row{"c20 a retro start queued and not yet delivered, a person's done", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Retro)
			if queued := phaseStartsOf(superviseRowsOf(t, r.pool, "LEGION-209", "start"), phase.Retro); len(queued) != 1 {
				t.Fatalf("queued starts of the retro = %+v, want the one the move into retro queued", queued)
			}
			started := retroStartedAt(t, r.pool, "LEGION-209")
			r.at(2 * time.Hour)
			mark := r.mark(t)
			r.person(t, "LEGION-209", "done")
			assertOneRetroStart(t, r.pool, "LEGION-209", 3, mark)
			if starts, ends, _ := retroStepsSince(t, r.pool, "LEGION-209", mark); len(starts) != 0 || len(ends) != 0 {
				t.Fatalf("the retro step rows of the child since its close: starts %+v, ends %+v; want neither: the task goes out on the row already started", starts, ends)
			}
			agent := treeRoleToken(t, "LEGION-209", claim.RoleImplementer)
			assertSpared(t, r.pool, "LEGION-209", mark, claim.RoleImplementer)
			assertRunRetroOpen(t, r.pool, "LEGION-209", 3, agent, started.Add(RetroAfterCloseBound), mark)
		}},
		row{"c23 a child in merging whose parent a person moved to backlog, its pull request merges, closed on its checks", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Merging)
			r.person(t, "LEGION-208", "backlog")
			leftIn(t, r.pool, "LEGION-208", "backlog", phase.Implementing)
			mark := r.mark(t)
			r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
			r.closeOnChecks(t, "LEGION-209", 3)
			assertNoRetroQueued(t, r.pool, "LEGION-209", mark)
			assertClosedAsToday(t, r.pool, "LEGION-209", mark, 1, 0)
			assertRetroHad(t, r.pool, "LEGION-209", 3)
		}},
		row{"c26 an issue in merging with an open pull request, a person's done", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Merging)
			mark := r.mark(t)
			r.person(t, "LEGION-209", "done")
			assertNoRetroQueued(t, r.pool, "LEGION-209", mark)
			assertClosedAsToday(t, r.pool, "LEGION-209", mark, 1, 1)
			assertRetroHad(t, r.pool, "LEGION-209", 3)
		}},
		row{"c27 an issue whose retro moved the work back, then a person's done in implementing", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Retro)
			move(t, r.pool, r.engine, "LEGION-209", TriggerBackward, stepPlace(2), record.PhaseRow{})
			issueStandsIn(t, r.pool, "LEGION-209", phase.Implementing)
			if _, ends, _ := retroStepsSince(t, r.pool, "LEGION-209", 0); len(ends) != 1 || resultOf(ends[0]) != string(ResultFailed) {
				t.Fatalf("ends of the retro's step row = %+v, want the one the move back ended failed", ends)
			}
			mark := r.mark(t)
			r.person(t, "LEGION-209", "done")
			assertNoRetroQueued(t, r.pool, "LEGION-209", mark)
			assertClosedAsToday(t, r.pool, "LEGION-209", mark, 1, 1)
			assertRetroHad(t, r.pool, "LEGION-209", 3)
		}},
		row{"c28 a merged root whose next change ended before its retro, closed on its checks", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Admitted)
			// The merge's base branch is what a read's basis is held to (record.CloseFacts).
			seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/LEGION-208", Base: "main", HeadSHA: "head", Failing: []string{}})
			r.runTo(t, "LEGION-208", phase.Merging)
			r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", HeadSHA: "head", MergedAt: retroOpened})
			issueStandsIn(t, r.pool, "LEGION-208", phase.Verifying)
			// The merger's completion never came, so the change starts only once the hour after the
			// merge has passed (changeDue), at the read of the failed check then.
			r.at(time.Hour + time.Minute)
			r.readChecks("read-the-fail:LEGION-208", "LEGION-208", 1, failing("c-after", "merge-42"))
			r.at(time.Hour + 2*time.Minute)
			firstStep(t, r.pool, r.engine, "LEGION-208")
			if root := issueRecord(t, r.pool, "LEGION-208"); root.Generation != 2 || root.TreeRun() != 1 {
				t.Fatalf("the root in its next change = generation %d, tree's run %d; want 2 and 1: the row's premise", root.Generation, root.TreeRun())
			}
			r.at(time.Hour + 3*time.Minute)
			r.readChecks("read-the-pass:LEGION-208", "LEGION-208", 2, passing("c-after", "merge-42"))
			r.at(time.Hour + 4*time.Minute)
			mark := r.mark(t)
			r.closeOnChecks(t, "LEGION-208", 2)
			lingering(t, r.pool, "LEGION-208")
			assertRetroOwed(t, r.pool, "LEGION-208", 2, mark)
			if got := rowsSince(t, r.pool, "LEGION-208", string(record.OutboxKindIssueSuspend), mark); len(got) != 0 {
				t.Fatalf("issue_suspend rows of the root at its close = %d, want none: the retro's agent holds the pod", len(got))
			}
			reported := r.mark(t)
			if result := r.report(t, "LEGION-208", 2); result.Refusal != nil {
				t.Fatalf("the retro's report was refused: %+v", result.Refusal)
			}
			if got := rowsSince(t, r.pool, "LEGION-208", string(record.OutboxKindIssueSuspend), reported); len(got) != 1 {
				t.Fatalf("issue_suspend rows of the root at its retro's end = %d, want one", len(got))
			}
			suspensions := issueSuspensions(t, r.pool, "LEGION-208")
			if last := suspensions[len(suspensions)-1]; last.Generation != 2 || last.TreeGeneration != 1 {
				t.Fatalf("the suspension at the retro's end = %+v, want the root's generation 2 and its tree's run 1, which store.IssueSuspension acts on", last)
			}
		}},
	)
	for _, end := range []struct {
		name    string
		outcome record.RetroOutcome
		end     func(t *testing.T, r *retroRig)
	}{
		{"passed", record.RetroOutcomePassed, func(t *testing.T, r *retroRig) {
			if result := r.report(t, "LEGION-209", 3); result.Refusal != nil {
				t.Fatalf("the retro's report was refused: %+v", result.Refusal)
			}
		}},
		{"stopped at its bound", record.RetroOutcomeStopped, func(t *testing.T, r *retroRig) {
			r.at(RetroAfterCloseBound + time.Hour)
			r.apply("retro-bound:LEGION-209:3", intake.RetroBoundEnded{Issue: "LEGION-209", Generation: 3})
		}},
	} {
		rows = append(rows, row{"s13 a retro after a close that ended " + end.name + ", then a move to backlog and a done again", func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Implementing)
			r.person(t, "LEGION-209", "done")
			end.end(t, r)
			r.person(t, "LEGION-209", "backlog")
			mark := r.mark(t)
			r.person(t, "LEGION-209", "done")
			assertNoRetroQueued(t, r.pool, "LEGION-209", mark)
			assertClosedAsToday(t, r.pool, "LEGION-209", mark, 1, 1)
			rows := runRetrosOf(t, r.pool, "LEGION-209")
			if len(rows) != 1 || rows[0].openedAt == nil || rows[0].ended == nil || rows[0].outcome != end.outcome {
				t.Fatalf("the run_retros rows of the child = %+v, want its one retro after a close, ended %s", rows, end.outcome)
			}
		}})
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

// The start of a retro after a close is the row the outbox delivers to the retro's agent, as a
// production check's look is: a start of the implementer that names the run of the retro and no
// phase, no entry, no look, no wake and no slot, which the record's own decode takes (the outbox
// reads every row through it), and whose task opens as the retro's; and the retro's step row has
// its start, under that claim, written with it. The delivery itself is the outbox's
// (internal/daemon).
func TestTheStartOfARetroAfterACloseNamesNoPhaseAndItsRun(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	r.runTo(t, "LEGION-209", phase.Implementing)
	mark := r.mark(t)
	r.person(t, "LEGION-209", "done")

	var delivered []outboxRow
	for _, row := range rowsSince(t, r.pool, "LEGION-209", string(record.OutboxKindSupervise), mark) {
		if request := decodeSupervise(t, row); request.Op == "start" && request.RetroRun != 0 {
			delivered = append(delivered, row)
		}
	}
	if len(delivered) != 1 {
		t.Fatalf("starts of the child's retro after its close = %d, want the one the outbox delivers", len(delivered))
	}
	decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: delivered[0].id, Kind: record.OutboxKindSupervise, Issue: "LEGION-209", Payload: delivered[0].payload})
	if err != nil {
		t.Fatalf("the record's decode of the retro's start: %v", err)
	}
	start, ok := decoded.(record.SuperviseRequest)
	if !ok {
		t.Fatalf("the retro's start decodes to %T, want a supervise request", decoded)
	}
	if start.Op != "start" || start.Role != claim.RoleImplementer || start.Tree != "LEGION-208" || start.Generation != 3 || start.RetroRun != 3 ||
		start.Phase != "" || start.Entry != 0 || start.CheckLook != 0 || !start.CheckOpenedAt.IsZero() || start.WakeKind != "" || start.RetroWake ||
		start.News || start.NeedsSlot || start.Task == "" {
		t.Fatalf("the retro's start = %+v, want the implementer's of run 3 at generation 3 with its task and no phase, entry, look, wake or slot", start)
	}
	steps, _, _ := retroStepsSince(t, r.pool, "LEGION-209", mark)
	agent := treeRoleToken(t, "LEGION-209", claim.RoleImplementer)
	if len(steps) != 1 || steps[0].Agent != agent || steps[0].Generation != 3 || steps[0].StartedAt == nil || !steps[0].StartedAt.Equal(retroOpened) {
		t.Fatalf("the retro step starts written with it = %+v, want one, by %s, of run 3, started at the close", steps, agent)
	}
}

// The retro after a close is run by the claim of the worker on the implementer's step
// (record.WorkerClaim), the claim the close spares and the run's record names (retroAtClose), as
// retroHoldsRole reads it: here the implementer's phases row names the planner's claim on its
// step, an agent that started as the planner, so that claim's is the retro's step start and the
// run's record. The control is the implementer's row on no step, whose own claim runs the retro.
func TestARetroAfterACloseIsRunByTheWorkerOnItsRolesStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		one  bool
	}{
		{name: "the planner's claim on the implementer's step", one: true},
		{name: "the implementer's own claim"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Implementing)
			agent := treeRoleToken(t, "LEGION-209", claim.RoleImplementer)
			if tc.one {
				agent = treeRoleToken(t, "LEGION-209", claim.RolePlanner)
				if _, err := r.pool.Exec(t.Context(), `update phases set claim = $1, step_task = 'a' where issue = 'LEGION-209' and role = 'implementer'`, agent); err != nil {
					t.Fatalf("name the planner's claim on the implementer's step: %v", err)
				}
			}
			mark := r.mark(t)
			r.person(t, "LEGION-209", "done")
			if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || row.agent != agent {
				t.Fatalf("the run_retros row of LEGION-209 run 3 = %+v (found %t), want its retro run by %s", row, found, agent)
			}
			if steps, _, _ := retroStepsSince(t, r.pool, "LEGION-209", mark); len(steps) != 1 || steps[0].Agent != agent {
				t.Fatalf("the retro step starts = %+v, want one, by %s", steps, agent)
			}
		})
	}
}

// The report of a retro after a close (intake.RetroReport, the completion route's fact) from the
// claim that serves it ends the retro's step row passed and writes the plan's rating onto that
// run's record, as a retro's completion does, and writes no status: the issue stays out of
// Legion's work at done, in the phase its close kept, as the close left it. The run's record ends
// passed, by the report. The retro's agent is done with the issue, so its claim is closed; the pod
// goes with it (an IssueSuspend) where nothing else of the issue holds it, and stays where a
// production check of the issue is still open, whose close writes the suspension.
func TestTheReportOfARetroAfterACloseEndsItsRowAndRatesThePlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// checked runs the child to testing and merges its pull request early, so a person's done
		// opens its production check beside the retro (c12).
		checked     bool
		suspensions int
	}{
		{name: "nothing else of the issue is spared", suspensions: 1},
		{name: "the tester's production check is still open", checked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			if tc.checked {
				r.runTo(t, "LEGION-209", phase.Testing)
				r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
			} else {
				r.runTo(t, "LEGION-209", phase.Implementing)
			}
			r.person(t, "LEGION-209", "done")
			before := issueRecord(t, r.pool, "LEGION-209")
			mark := r.mark(t)
			if result := r.report(t, "LEGION-209", 3); result.Refusal != nil {
				t.Fatalf("the retro's report was refused: %+v", result.Refusal)
			}

			agent := treeRoleToken(t, "LEGION-209", claim.RoleImplementer)
			_, ends, rated := retroStepsSince(t, r.pool, "LEGION-209", mark)
			if len(ends) != 1 || resultOf(ends[0]) != string(ResultPassed) || ends[0].Agent != agent || ends[0].Generation != 3 {
				t.Fatalf("ends of the retro's step row at its report = %+v, want one, passed, by %s, of run 3", ends, agent)
			}
			if len(rated) != 1 || rated[0].ID != ends[0].ID || rated[0].PlanRating == nil || *rated[0].PlanRating != (record.PlanRating{Rating: 4, Reason: "The plan put the tests first."}) {
				t.Fatalf("ratings written at the report = %+v, want the report's on the record of the retro's run %s", rated, ends[0].ID)
			}
			if writes := rowsSince(t, r.pool, "LEGION-209", string(record.OutboxKindDispatchStatus), mark); len(writes) != 0 {
				t.Fatalf("status writes at the report = %d, want none: the status stays as the close left it", len(writes))
			}
			if after := issueRecord(t, r.pool, "LEGION-209"); after.Phase != before.Phase || after.Status != before.Status || record.InLegionsWork(*after) {
				t.Fatalf("the child after the report = %s/%s, want it out of Legion's work at %s in %s, as its close left it", after.Phase, after.Status,
					before.Status, before.Phase)
			}
			supervises := supervisesSince(t, r.pool, "LEGION-209", mark)
			if closes := stopsOf(supervises, claim.RoleImplementer); len(closes) != 1 || closes[0].Op != "issue_close" {
				t.Fatalf("stops of the retro's agent at its report = %+v, want its claim closed", closes)
			}
			if tc.checked {
				if stops := stopsOf(supervises, claim.RoleTester); len(stops) != 0 {
					t.Fatalf("stops of the tester at the retro's report = %+v, want none: its check is open", stops)
				}
			}
			if got := rowsSince(t, r.pool, "LEGION-209", string(record.OutboxKindIssueSuspend), mark); len(got) != tc.suspensions {
				t.Fatalf("issue_suspend rows at the report = %d, want %d", len(got), tc.suspensions)
			}
			row, found := runRetroOf(t, r.pool, "LEGION-209", 3)
			if !found || row.ended == nil || row.outcome != record.RetroOutcomePassed || row.endedBy != record.RetroEndReport {
				t.Fatalf("the run_retros row after the report = %+v (found %t), want it ended passed by the report", row, found)
			}
		})
	}
}

// A closed issue moves nowhere, its retro after the close included: a backward move of it while
// that retro runs, from the retro's own agent, is refused BACKWARD_REFUSED and writes nothing, and
// the retro stays open.
func TestABackwardMoveOfAClosedIssueIsRefusedWhileItsRetroRuns(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	r.runTo(t, "LEGION-209", phase.Implementing)
	closed := r.mark(t)
	r.person(t, "LEGION-209", "done")
	if starts := retroStartsOf(supervisesSince(t, r.pool, "LEGION-209", closed)); len(starts) != 1 {
		t.Fatalf("starts of the child's retro after its close = %+v, want the one its retro runs on", starts)
	}

	mark := r.mark(t)
	result := r.apply("move-back", intake.BackwardMove{Issue: "LEGION-209", Requester: claim.RoleImplementer, To: phase.Implementing,
		Reason: "the retro found a requirement unmet"})
	if code := refusalCode(result); code != "BACKWARD_REFUSED" {
		t.Fatalf("the move back of the closed child = %q (%+v), want BACKWARD_REFUSED", code, result.Refusal)
	}
	if got := r.mark(t); got != mark {
		t.Fatalf("the refused move back wrote outbox rows up to %d past %d, want none", got, mark)
	}
	leftIn(t, r.pool, "LEGION-209", "done", phase.Implementing)
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || !row.open() {
		t.Fatalf("the run_retros row after the refused move = %+v (found %t), want the retro still open", row, found)
	}
}

// A retro after a close that nobody reports ends at its bound, 24 hours after its step row's start,
// and never sooner: the bound's fact before then is a wait until that moment. At the bound its
// step row ends stopped with no rating, the run's record ends stopped by the bound, the agent's
// claim is closed and the pod goes with it (an IssueSuspend), since nothing else of the issue is
// spared. A report that arrives after that is refused and records nothing.
func TestARetroAfterACloseThatNobodyReportsEndsAtItsBound(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	r.runTo(t, "LEGION-209", phase.Implementing)
	r.person(t, "LEGION-209", "done")
	bound := retroOpened.Add(RetroAfterCloseBound)
	ended := intake.RetroBoundEnded{Issue: "LEGION-209", Generation: 3}

	r.at(RetroAfterCloseBound - time.Hour)
	early := r.mark(t)
	_, err := intake.ApplyFact(context.Background(), r.pool, "outbox", "retro-bound:LEGION-209:3", ended, r.engine, admissionStub{})
	if !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the bound's fact an hour before the bound = %v, want a wait", err)
	}
	if at, ok := wait.UntilAt(err); !ok || !at.Equal(bound) {
		t.Fatalf("the wait names %s (%t), want the bound %s, 24 hours after the retro's start", at, ok, bound)
	}
	if got := r.mark(t); got != early {
		t.Fatalf("the bound's fact before the bound wrote outbox rows up to %d past %d, want none", got, early)
	}

	r.at(RetroAfterCloseBound)
	mark := r.mark(t)
	r.apply("retro-bound:LEGION-209:3", ended)
	agent := treeRoleToken(t, "LEGION-209", claim.RoleImplementer)
	_, ends, rated := retroStepsSince(t, r.pool, "LEGION-209", mark)
	if len(ends) != 1 || resultOf(ends[0]) != string(ResultStopped) || ends[0].Agent != agent || len(rated) != 0 {
		t.Fatalf("the retro's step row at its bound: ends %+v, ratings %+v; want one end, stopped, by %s, and no rating", ends, rated, agent)
	}
	if closes := stopsOf(supervisesSince(t, r.pool, "LEGION-209", mark), claim.RoleImplementer); len(closes) != 1 || closes[0].Op != "issue_close" {
		t.Fatalf("stops of the retro's agent at its bound = %+v, want its claim closed", closes)
	}
	if got := rowsSince(t, r.pool, "LEGION-209", string(record.OutboxKindIssueSuspend), mark); len(got) != 1 {
		t.Fatalf("issue_suspend rows at the bound = %d, want the one that takes the pod", len(got))
	}
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || row.ended == nil || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndBound {
		t.Fatalf("the run_retros row at the bound = %+v (found %t), want it ended stopped by the bound", row, found)
	}

	late := r.mark(t)
	if result := r.report(t, "LEGION-209", 3); result.Refusal == nil {
		t.Fatalf("a report after the bound was taken, want it refused")
	}
	if _, ends, rated := retroStepsSince(t, r.pool, "LEGION-209", late); len(ends) != 0 || len(rated) != 0 {
		t.Fatalf("a refused report after the bound wrote ends %+v and ratings %+v, want nothing", ends, rated)
	}
}

// A todo on a closed issue while its retro after the close is open takes the issue back into
// Legion's work and ends that retro: its step row ends stopped with no rating, and the run's record
// ends stopped by the todo. A person's done kept the phase the child stood in, so the child's todo
// returns it to work in the same run, in that phase (ReturnToWork); the landing of the root's
// close_root moved the root to phase done, so its todo opens its next run, at admitted at the next
// generation (NewRun). Neither ends a retro of another issue: the root's todo leaves its child's
// own retro open.
func TestATodoOnAClosedIssueEndsItsOpenRetro(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// close runs key and closes its run, run, which started and had no retro.
		key   string
		run   uint64
		close func(t *testing.T, r *retroRig)
		// at and generation are where the todo takes key.
		at         phase.Phase
		generation uint64
	}{
		{name: "a person's done on a child, which its todo returns to work (ReturnToWork)", key: "LEGION-209", run: 3,
			close: func(t *testing.T, r *retroRig) {
				r.root(t, phase.Implementing)
				r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
				r.runTo(t, "LEGION-209", phase.Implementing)
				r.person(t, "LEGION-209", "done")
			},
			at: phase.Implementing, generation: 3},
		{name: "close_root's close of a root, whose todo opens its next run (NewRun)", key: "LEGION-208", run: 1,
			close: func(t *testing.T, r *retroRig) {
				r.root(t, phase.Admitted)
				r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
				r.runTo(t, "LEGION-209", phase.Planning)
				r.person(t, "LEGION-209", "done")
				if result := r.apply("close-root", intake.CloseRoot{Issue: "LEGION-208", Reason: "the person decided the tree is done"}); result.Refusal != nil {
					t.Fatalf("close_root was refused: %+v", result.Refusal)
				}
				r.landsClose(t, "LEGION-208")
			},
			at: phase.Admitted, generation: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			tc.close(t, r)
			if row, found := runRetroOf(t, r.pool, tc.key, tc.run); !found || !row.open() {
				t.Fatalf("the run_retros row of %s run %d after its close = %+v (found %t), want its retro after the close open", tc.key, tc.run, row, found)
			}
			mark := r.mark(t)
			r.person(t, tc.key, "todo")
			if back := issueRecord(t, r.pool, tc.key); back.Phase != tc.at || back.Generation != tc.generation || !record.InLegionsWork(*back) {
				t.Fatalf("%s set back to todo = %+v, want it in Legion's work in %s at generation %d", tc.key, back, tc.at, tc.generation)
			}
			_, ends, rated := retroStepsSince(t, r.pool, tc.key, mark)
			if len(ends) != 1 || resultOf(ends[0]) != string(ResultStopped) || ends[0].Generation != tc.run || len(rated) != 0 {
				t.Fatalf("the retro's step row at the todo: ends %+v, ratings %+v; want one end of run %d, stopped, and no rating", ends, rated, tc.run)
			}
			if row, found := runRetroOf(t, r.pool, tc.key, tc.run); !found || row.ended == nil || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndTodo {
				t.Fatalf("the run_retros row at the todo = %+v (found %t), want it ended stopped by the todo", row, found)
			}
			if tc.key != "LEGION-209" {
				if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || !row.open() {
					t.Fatalf("the child's run_retros row after its parent's todo = %+v (found %t), want the child's own retro still open", row, found)
				}
			}
		})
	}
}

// A retro after a close is its own issue's (R17 of dispatch://INFRA-3320). The close of a child's
// parent opens the parent's own retro, since the parent's run started when its child's did, and
// stops nothing of the child: the child's open retro after its close keeps its agent and its pod
// (no IssueSuspend of the child), every other claim of the child is left as its own close left it,
// and the child's report is taken after its parent's close.
func TestAParentsCloseLeavesAChildsOwnRetroAlone(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	r.runTo(t, "LEGION-209", phase.Implementing)
	r.person(t, "LEGION-209", "done")
	mark := r.mark(t)
	r.person(t, "LEGION-208", "done")
	leftIn(t, r.pool, "LEGION-208", "done", phase.Implementing)
	if row, found := runRetroOf(t, r.pool, "LEGION-208", 1); !found || !row.open() {
		t.Fatalf("the parent's run_retros row after its close = %+v (found %t), want its own retro after the close open", row, found)
	}

	supervises := supervisesSince(t, r.pool, "LEGION-209", mark)
	for _, role := range claim.Roles {
		if stops := stopsOf(supervises, role); len(stops) != 0 {
			t.Fatalf("the parent's close stopped the child's %s: %+v, want nothing of the child stopped", role, stops)
		}
	}
	if got := rowsSince(t, r.pool, "LEGION-209", string(record.OutboxKindIssueSuspend), mark); len(got) != 0 {
		t.Fatalf("issue_suspend rows of the child at its parent's close = %d, want none while its retro's agent holds the pod", len(got))
	}
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || !row.open() {
		t.Fatalf("the child's run_retros row after its parent's close = %+v (found %t), want its retro still open", row, found)
	}
	reported := r.mark(t)
	if result := r.report(t, "LEGION-209", 3); result.Refusal != nil {
		t.Fatalf("the child's report after its parent's close was refused: %+v", result.Refusal)
	}
	if _, ends, _ := retroStepsSince(t, r.pool, "LEGION-209", reported); len(ends) != 1 || resultOf(ends[0]) != string(ResultPassed) {
		t.Fatalf("ends of the child's retro at its report = %+v, want one, passed", ends)
	}
}

// A root closed by a person while its own retro runs keeps that retro's turn: the close stops the
// root's other claims but not the implementer working the retro, takes no pod, starts nothing new
// and ends nothing of the retro's step row, and the run's record opens on that running retro. Its
// completion is taken although the root is out of Legion's work: the step row ends passed with the
// rating.
func TestARootClosedInItsRetroKeepsItsTurn(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.runTo(t, "LEGION-208", phase.Retro)
	deliverRetro(t, r.pool, "LEGION-208", 1)
	started := retroStartedAt(t, r.pool, "LEGION-208")
	r.at(2 * time.Hour)
	mark := r.mark(t)
	r.person(t, "LEGION-208", "done")
	leftIn(t, r.pool, "LEGION-208", "done", phase.Retro)

	supervises := supervisesSince(t, r.pool, "LEGION-208", mark)
	if stops := stopsOf(supervises, claim.RoleImplementer); len(stops) != 0 {
		t.Fatalf("the root's close stopped the implementer working its retro: %+v, want its turn kept", stops)
	}
	if got := rowsSince(t, r.pool, "LEGION-208", string(record.OutboxKindIssueSuspend), mark); len(got) != 0 {
		t.Fatalf("issue_suspend rows of the root at its close = %d, want none while its retro runs", len(got))
	}
	if starts := retroStartsOf(supervises); len(starts) != 0 {
		t.Fatalf("starts of a retro after the root's close = %+v, want none: its retro is running", starts)
	}
	if starts, ends, _ := retroStepsSince(t, r.pool, "LEGION-208", mark); len(starts) != 0 || len(ends) != 0 {
		t.Fatalf("the root's retro step row at its close: starts %+v, ends %+v; want neither", starts, ends)
	}
	assertRunRetroOpen(t, r.pool, "LEGION-208", 1, treeRoleToken(t, "LEGION-208", claim.RoleImplementer), started.Add(RetroAfterCloseBound), mark)
	reported := r.mark(t)
	if result := r.report(t, "LEGION-208", 1); result.Refusal != nil {
		t.Fatalf("the root's retro completion while it is out of Legion's work was refused: %+v", result.Refusal)
	}
	if _, ends, rated := retroStepsSince(t, r.pool, "LEGION-208", reported); len(ends) != 1 || resultOf(ends[0]) != string(ResultPassed) || len(rated) != 1 {
		t.Fatalf("the root's retro at its completion: ends %+v, ratings %+v; want one end, passed, and its rating", ends, rated)
	}
}

// Every end of a retro after a close, its report, its bound and a todo, takes one path
// (finishRetroAfterClose), which stops what the retro kept of its own issue and nothing of any
// other (R17 of dispatch://INFRA-3320). At the report and at the bound of an issue still closed,
// the retro's agent's claim is closed and its pod goes (an IssueSuspend); a todo takes the issue
// back into Legion's work, whose claims and pod those are, so nothing of it stops. Nothing of the
// issue's gate root stops at any of them, whether the root still works or a person closed it and a
// finding of the retro has queued a retro's wake of its architect: that architect is its own
// issue's, which the idle release takes once its turn ends while the root takes the wake
// (pods.IdleView.RetroHolds), and the close of a left pod once the hour of the wake has passed
// (LeftPodClose), never the retro's end. The wake's start stays queued.
func TestEveryEndOfARetroAfterACloseStopsWhatItKeptOfItsOwnIssueAlone(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	for _, end := range []string{"report", "bound", "todo"} {
		for _, wake := range []bool{false, true} {
			name := "the " + end + ", the gate root still in Legion's work"
			if wake {
				name = "the " + end + ", the gate root closed with a retro's wake of its architect queued"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newRetroRig(t)
				r.engine.cfg.Pods = wakePods(t, r.pool)
				r.root(t, phase.Implementing)
				r.member(t, child, root, phase.Admitted, 43)
				r.runTo(t, child, phase.Implementing)
				r.person(t, child, "done")
				retro, found := runRetroOf(t, r.pool, child, 3)
				if !found || !retro.open() {
					t.Fatalf("the child's run_retros row after its close = %+v (found %t), want its retro after the close open", retro, found)
				}
				if wake {
					r.person(t, root, "done")
					seedRunClaim(t, r.pool, root, claim.RoleArchitect, 1, "suspended", "daemon", "session-architect")
					woken := r.mark(t)
					r.apply("finding", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: treeRoleToken(t, root, claim.RoleArchitect),
						At: r.clock.now, Report: "report-finding"})
					if wakes := retroWakesOf(supervisesSince(t, r.pool, root, woken)); len(wakes) != 1 {
						t.Fatalf("retro wakes of the gate root's architect for the finding = %+v, want one", wakes)
					}
				} else {
					seedRunClaim(t, r.pool, root, claim.RoleArchitect, 1, "working", "", ownerSession)
				}
				r.clock.now = r.clock.now.Add(10 * time.Minute)
				if end == "bound" {
					r.clock.now = retro.boundAt.Add(time.Minute)
				}

				mark := r.mark(t)
				switch end {
				case "report":
					if result := r.report(t, child, 3); result.Refusal != nil {
						t.Fatalf("the report of the child's retro was refused: %+v", result.Refusal)
					}
				case "bound":
					r.apply("retro-bound:LEGION-209:3", intake.RetroBoundEnded{Issue: child, Generation: 3})
				case "todo":
					r.person(t, child, "todo")
				}
				if row, found := runRetroOf(t, r.pool, child, 3); !found || row.ended == nil {
					t.Fatalf("the child's run_retros row after the %s = %+v (found %t), want its retro ended", end, row, found)
				}
				want := 1
				if end == "todo" {
					want = 0
				}
				stops := stopsOf(supervisesSince(t, r.pool, child, mark), claim.RoleImplementer)
				suspensions := len(rowsSince(t, r.pool, child, string(record.OutboxKindIssueSuspend), mark))
				if len(stops) != want || want == 1 && stops[0].Op != "issue_close" || suspensions != want {
					t.Fatalf("at the %s: stops of the retro's agent %+v and %d issue_suspend rows of the child, want %d of each, a stop being its claim's close",
						end, stops, suspensions, want)
				}
				rootSupervises := supervisesSince(t, r.pool, root, mark)
				for _, role := range claim.Roles {
					if stops := stopsOf(rootSupervises, role); len(stops) != 0 {
						t.Fatalf("the end of the child's retro stopped the gate root's %s: %+v, want nothing of another issue stopped", role, stops)
					}
				}
				if got := rowsSince(t, r.pool, root, string(record.OutboxKindIssueSuspend), mark); len(got) != 0 {
					t.Fatalf("issue_suspend rows of the gate root at the end of the child's retro = %d, want none", len(got))
				}
				if wake {
					if wakes := retroWakesOf(supervisesSince(t, r.pool, root, 0)); len(wakes) != 1 {
						t.Fatalf("retro wakes of the gate root's architect queued after the end = %+v, want the one the finding queued", wakes)
					}
				}
			})
		}
	}
}

// The end of a child's retro after its close, the last open retro of a closed, lingering tree,
// takes the root's pod and the child's own (suspendRootPod, stopIssueAfterRetro), each by an
// IssueSuspend at the tree's run, which store.IssueSuspension acts on. The root here had a next
// change before its close, which raised its own generation to 2 and left its tree's run at 1, so
// a suspension that named the root's generation as the tree's run would be dropped and the pod
// would wait for a backstop.
func TestTheEndOfAChildsRetroSuspendsTheRootsPodAtTheTreesRun(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, child, root, phase.Admitted, 43)
	r.runTo(t, child, phase.Implementing)
	r.person(t, child, "done")
	r.person(t, root, "done")
	lingering(t, r.pool, root)
	if result := r.report(t, root, 1); result.Refusal != nil {
		t.Fatalf("the report of the root's retro was refused: %+v", result.Refusal)
	}
	// The root's next change before its close: its own generation raised, its tree's run kept.
	if _, err := r.pool.Exec(t.Context(), `update issues set generation = 2, tree_generation = 1 where key = $1`, root); err != nil {
		t.Fatalf("raise the root's generation past its tree's run: %v", err)
	}
	r.at(10 * time.Minute)
	mark := r.mark(t)
	if result := r.report(t, child, 3); result.Refusal != nil {
		t.Fatalf("the report of the child's retro was refused: %+v", result.Refusal)
	}
	for _, tc := range []struct {
		key        string
		generation uint64
	}{{root, 2}, {child, 3}} {
		if got := rowsSince(t, r.pool, tc.key, string(record.OutboxKindIssueSuspend), mark); len(got) != 1 {
			t.Fatalf("issue_suspend rows of %s at the end of the child's retro = %d, want one", tc.key, len(got))
		}
		suspensions := issueSuspensions(t, r.pool, tc.key)
		if last := suspensions[len(suspensions)-1]; last.Generation != tc.generation || last.TreeGeneration != 1 {
			t.Fatalf("%s's suspension at the end of the child's retro = %+v, want its generation %d and the tree's run 1", tc.key, last, tc.generation)
		}
	}
}

// A run starts with its issue's own first phase, or with the first phase of an issue beneath it in
// that run: the record holds a row for the issue that started and for each issue above it on the
// Dispatch chain, at each one's own run, with the moment it started, and none for an issue whose
// run nothing started (a sibling that waits). The issues above are the chain's, never a stored
// tree's: here each issue beneath the root stores its own key as its tree, and each row writes the
// tree its issue's record stores, for the release before alone. A later first phase of an issue
// whose run already started keeps the first moment.
func TestARunIsStartedByItsOwnFirstPhaseOrOneBeneathIt(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	r.member(t, "LEGION-210", "LEGION-209", phase.Admitted, 44)
	r.member(t, "LEGION-211", "LEGION-208", phase.Admitted, 45)
	if _, err := r.pool.Exec(t.Context(), `update issues set tree = key where key in ('LEGION-209', 'LEGION-210', 'LEGION-211')`); err != nil {
		t.Fatalf("store each issue's own key as its tree: %v", err)
	}
	r.runTo(t, "LEGION-210", phase.Planning)

	for _, tc := range []struct {
		key        string
		generation uint64
	}{{"LEGION-210", 3}, {"LEGION-209", 3}, {"LEGION-208", 1}} {
		if row, found := runRetroOf(t, r.pool, tc.key, tc.generation); !found || row.tree != tc.key || !row.startedAt.Equal(retroOpened) || row.retroStartedAt != nil {
			t.Fatalf("the run_retros row of %s run %d = %+v (found %t), want it started at %s, no retro, writing its record's tree %s", tc.key, tc.generation,
				row, found, retroOpened, tc.key)
		}
	}
	if rows := runRetrosOf(t, r.pool, "LEGION-211"); len(rows) != 0 {
		t.Fatalf("the run_retros rows of the sibling that waits = %+v, want none", rows)
	}

	r.at(time.Hour)
	r.runTo(t, "LEGION-209", phase.Planning)
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || !row.startedAt.Equal(retroOpened) {
		t.Fatalf("the parent's row after its own first phase = %+v (found %t), want its run's first start %s kept", row, found, retroOpened)
	}
}

// A retro that starts marks its run as having had its retro, at the moment its step row started,
// in the transaction that writes that start; a later retro of the same run, after the work went
// back, keeps the first moment, since any retro row of the run counts.
func TestARetroThatStartsMarksItsRun(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	r.runTo(t, "LEGION-209", phase.Accepting)
	r.at(time.Hour)
	move(t, r.pool, r.engine, "LEGION-209", TriggerSignOff, record.TaskPlace{}, record.PhaseRow{})
	first := retroStartedAt(t, r.pool, "LEGION-209")
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || row.retroStartedAt == nil || !row.retroStartedAt.Equal(first) {
		t.Fatalf("the run_retros row once the retro started = %+v (found %t), want its retro started at %s", row, found, first)
	}

	r.at(2 * time.Hour)
	move(t, r.pool, r.engine, "LEGION-209", TriggerBackward, stepPlace(2), record.PhaseRow{})
	for _, trigger := range []TriggerKind{TriggerImplementationReady, TriggerTesterPassed, TriggerReviewApproved, TriggerSignOff} {
		move(t, r.pool, r.engine, "LEGION-209", trigger, record.TaskPlace{}, record.PhaseRow{})
	}
	if again := retroStartedAt(t, r.pool, "LEGION-209"); !again.After(first) {
		t.Fatalf("the second retro started at %s, want it after the first %s", again, first)
	}
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || row.retroStartedAt == nil || !row.retroStartedAt.Equal(first) {
		t.Fatalf("the run_retros row after a second retro = %+v (found %t), want the first retro's start %s kept", row, found, first)
	}
}
