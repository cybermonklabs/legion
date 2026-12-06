package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The queue the merger's start after the owner's sign-off waits in (dispatch://INFRA-8036 R1), on
// the rig of message_wake_test.go (priorityWakeRig): the issue is driven through the workflow
// engine as the daemon applies its facts — the root architect's sign_off of the owner's
// acceptance, which moves it to retro, then the implementer's completion of the retro, which moves
// it into merging — and the merger's start that move queued is read from the outbox table and run
// through the rig's executor, so the row under test is the one the workflow writes. Its launch
// waits in the pacing's first queue (wakepace.First), ahead of the second queue's backlog, and its
// wake line names that queue with the reason "sign-off" (supervise.WakeRanFields); every other
// start keeps the second queue and writes no reason. The first queue keeps it across the daemon's
// restart, where the boot's pass places it (placeRelaunches), and across the end of a pause, where
// the release of the launch the pause's gate held joins it (supervise's letOutHeldLaunch).

// signOffReason is the reason the wake line of a launch the first queue let out names for the
// merger's start after the owner's sign-off.
const signOffReason = "sign-off"

// newSignOffWakeRig is newPriorityWakeRig whose runtime provisions each claim's workspace in the
// claim's own pod (fake.Runtime.InPod), as the Sandbox runtime does: the starts these tests run
// create the claims they launch, and a start that creates its claim first provisions the issue's
// workspace (outbox.provisionWorkspace), which on the daemon's host would clone acme/widgets from
// github.com.
func newSignOffWakeRig(t *testing.T) *priorityWakeRig {
	t.Helper()
	r := newPriorityWakeRig(t)
	r.rt.fake().InPod = true
	return r
}

// rootIn records the rig's next issue, LEGION-<n>, a root of its own tree standing in at with the
// status that phase shows (workflow.PhaseStatus), and opens its tree's lifecycle as admission's
// promotion does.
func (r *priorityWakeRig) rootIn(at phase.Phase) string {
	r.t.Helper()
	r.issue++
	key := fmt.Sprintf("LEGION-%d", r.issue)
	putOutboxIssue(r.t, r.pool, r.records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Phase: at,
		Generation: 1, Status: workflow.PhaseStatus(at), Rank: "U"})
	if _, err := r.st.OpenTreeLifecycle(r.t.Context(), "legion", key, "workflow"); err != nil {
		r.t.Fatal(err)
	}
	return key
}

// engine is the workflow engine over the rig's records and pod tables on the rig's clock, as the
// daemon builds it for project LEGION, with no step of the design gate gated.
func (r *priorityWakeRig) engine() *workflow.Engine {
	r.t.Helper()
	tables, err := r.st.PodRecordsOf("LEGION")
	if err != nil {
		r.t.Fatal(err)
	}
	return workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Pods: tables,
		Clock: r.clock.Now}, quietLogger())
}

// queuedStarts is every start of role on issue the outbox holds, oldest first, each read whole
// from the outbox table as the lane reads a row it claims: the rows the workflow wrote, and none
// the test builds.
func (r *priorityWakeRig) queuedStarts(issue string, role claim.Role) []record.OutboxRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select id, kind, issue, payload, created_at, next_at from outbox
		where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = $2 order by id`,
		issue, string(role))
	if err != nil {
		r.t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	defer rows.Close()
	var starts []record.OutboxRow
	for rows.Next() {
		var row record.OutboxRow
		var kind string
		var payload []byte
		if err := rows.Scan(&row.ID, &kind, &row.Issue, &payload, &row.CreatedAt, &row.NextAt); err != nil {
			r.t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
		}
		row.Kind, row.Payload = record.OutboxKind(kind), json.RawMessage(payload)
		starts = append(starts, row)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	return starts
}

// runQueuedStart runs, through the rig's executor, the one start of role on issue the outbox holds,
// which must be the workflow's start of that role's phase at, and answers the role's claim. The
// role holds no claim yet, so the row creates it, and the claim's launch meets the wake gate.
func (r *priorityWakeRig) runQueuedStart(issue string, role claim.Role, at phase.Phase) claim.Token {
	r.t.Helper()
	starts := r.queuedStarts(issue, role)
	if len(starts) != 1 {
		r.t.Fatalf("the outbox holds %d starts of %s's %s, want the one the workflow queued", len(starts), issue, role)
	}
	row := starts[0]
	decoded, err := record.DecodeOutboxPayload(row)
	if err != nil {
		r.t.Fatalf("decode the start of %s's %s: %v", issue, role, err)
	}
	if start, ok := decoded.(record.SuperviseRequest); !ok || start.Phase != at {
		r.t.Fatalf("the outbox holds %+v for %s's %s, want the start of its phase %s", decoded, issue, role, at)
	}
	if err := r.runner.execute(r.t.Context(), row); err != nil {
		r.t.Fatalf("execute row %d, the start of %s's %s: %v", row.ID, issue, role, err)
	}
	return mustClaimToken(r.t, issue, role)
}

// phaseStart is the start of role's worker on the rig's next issue, which stands in at holding its
// admission slot: the row the workflow writes for a phase worker's start (workflow.StartOrOwe),
// queued at the rig's clock and run through the rig's executor (runQueuedStart).
func (r *priorityWakeRig) phaseStart(role claim.Role, at phase.Phase) claim.Token {
	r.t.Helper()
	key := r.rootIn(at)
	holdSlot(r.t, r.pool, key)
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return workflow.StartOrOwe(ctx, tx, r.records, key, record.SuperviseRequest{Op: "start", Tree: key, Role: role,
			Task: fmt.Sprintf("Work the %s phase of %s.", at, key), Phase: at, Generation: 1}, r.clock.Now())
	}); err != nil {
		r.t.Fatalf("queue the start of %s's %s: %v", key, role, err)
	}
	return r.runQueuedStart(key, role, at)
}

// wantPhase fails unless issue stands in want after what.
func (r *priorityWakeRig) wantPhase(issue string, want phase.Phase, what string) {
	r.t.Helper()
	if got := readIssue(r.t, r.pool, issue); got == nil || got.Phase != want {
		r.t.Fatalf("after %s the record holds %s as %+v, want it in %s", what, issue, got, want)
	}
}

// signedOffIntoMerging is the rig's next issue moved into merging by the owner's sign-off, through
// the workflow engine as the daemon applies each fact (intake.ApplyFact): the issue stands at the
// owner's acceptance, the last step of today's line before the retro and the merge (an issue with
// no plan rows), with that step's run open; the root architect's sign_off of that run moves it to
// retro, and the implementer's completion of the retro moves it into merging. It answers the
// issue, whose outbox then holds the merger's start that move queued, not yet run.
func (r *priorityWakeRig) signedOffIntoMerging() string {
	r.t.Helper()
	key := r.rootIn(phase.Accepting)
	owner := mustClaimToken(r.t, key, claim.RoleArchitect)
	seedAcceptanceRun(r.t, r.pool, key, "default", 1, owner, record.RunOpen, r.clock.Now())
	var entry record.StepEntry
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		entry, err = r.records.OpenStep(ctx, tx, key)
		return err
	}); err != nil {
		r.t.Fatalf("read the run of %s's acceptance: %v", key, err)
	}
	engine := r.engine()
	applyFact(r.t, r.pool, "api", "sign-off-"+key, intake.SignOff{Issue: key, By: owner, Generation: 1, Entry: entry}, engine)
	r.wantPhase(key, phase.Retro, "the owner's sign-off")
	applyFact(r.t, r.pool, "api", "retro-"+key, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleImplementer,
		Claim: mustClaimToken(r.t, key, claim.RoleImplementer), Summary: "retro done", Commit: "sha-" + key}, engine)
	r.wantPhase(key, phase.Merging, "the retro's completion")
	return key
}

// mergerAfterSignOff is the merger's start the move into merging owes after the owner's sign-off
// (signedOffIntoMerging), run from the outbox through the rig's executor (runQueuedStart). It
// answers the merger's claim, whose launch then meets the wake gate.
func (r *priorityWakeRig) mergerAfterSignOff() claim.Token {
	r.t.Helper()
	return r.runQueuedStart(r.signedOffIntoMerging(), claim.RoleMerger, phase.Merging)
}

// displacedRelaunches is n roles each displaced from its pod in turn (observe), so each one's
// relaunch waits in the pacing's second queue behind the ones before it, as a restart's backlog
// does (TestADeathRelaunchGoesAheadOfDisplacedRelaunches).
func (r *priorityWakeRig) displacedRelaunches(n int) []claim.Token {
	r.t.Helper()
	tokens := make([]claim.Token, 0, n)
	for range n {
		c := r.seed(supervise.StateWorking)
		r.observe(c, true)
		tokens = append(tokens, c.Token)
	}
	return tokens
}

// wantWaitingInThePacing fails unless token's launch waits in the wake pacing (the published view's
// WakeWaiting) and nothing has launched yet.
func (r *priorityWakeRig) wantWaitingInThePacing(token claim.Token) {
	r.t.Helper()
	m, ok := r.sup.Machine(token)
	if !ok {
		r.t.Fatalf("the rig supervises no claim %s", token)
	}
	if view := m.View(); view.WakeWaiting == nil || len(r.rt.launches()) != 0 {
		r.t.Fatalf("%s is %s waiting %+v with launches %v, want its launch waiting in the pacing and nothing launched",
			token, view.State, view.WakeWaiting, r.rt.launches())
	}
}

// wantHeldByThePause fails unless the pause's gate holds token's launch (supervise's pauseGate):
// the claim launching with no process, and no wake of the pacing's, which the published view shows
// none of while the gate holds it, and nothing launched yet.
func (r *priorityWakeRig) wantHeldByThePause(token claim.Token) {
	r.t.Helper()
	m, ok := r.sup.Machine(token)
	if !ok {
		r.t.Fatalf("the rig supervises no claim %s", token)
	}
	if view := m.View(); view.State != supervise.StateLaunching || view.Locator != nil || view.WakeWaiting != nil || len(r.rt.launches()) != 0 {
		r.t.Fatalf("%s is %s recording %+v waiting %+v with launches %v, want its launch held by the pause's gate and nothing launched",
			token, view.State, view.Locator, view.WakeWaiting, r.rt.launches())
	}
}

// wantWakeReason fails the test unless the wake line of token names queue, `message` for the first
// and `other` for the second, and the reason the first queue let it out for: a line of the second
// queue, reason "", carries no reason at all (supervise.WakeRanFields). The test goes on, so the
// check of the launch order that follows still says where the launch ran.
func (r *priorityWakeRig) wantWakeReason(token claim.Token, queue, reason string) {
	r.t.Helper()
	line, ok := wakeLineOf(r.t, r.logged, token)
	if !ok {
		r.t.Errorf("%s wrote no wake line", token)
		return
	}
	got, named := line["reason"]
	if line["queue"] != queue || (reason == "" && named) || (reason != "" && got != reason) {
		r.t.Errorf("the launch of %s wrote %v; want the queue %q with the reason %q (none for \"\")", token, line, queue, reason)
	}
}

// pausable hands the rig's machines the daemon's half of the project's pause (projectPause, built
// by newProjectPause), wired as the daemon's run wires it: the machines read its service's flag
// (supervise.Deps.Paused) and end a pause's suspension in its stop transaction
// (Deps.PauseStopped), and its resume posts the end of the pause to the rig's supervisor's
// machines. Its configuration is one that can hold a pause (pause.Unavailable): runtime kubernetes
// with the idle release on and the wake pacing at the rig's pace. The resume's admission pass is
// applied through the rig's workflow engine. A machine reads its deps where it is built, so a test
// calls this before it seeds any claim.
func (r *priorityWakeRig) pausable() *projectPause {
	r.t.Helper()
	cfg := config.Config{Project: "LEGION", WorkerWakesPerMinute: testWakeRate, WorkerWakeBurst: testWakeBurst,
		Runtime: config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
			IdleRelease: config.IdleReleaseConfig{IdleMinutes: 10, BackstopMinutes: 120}}}}
	w := &workflowRuntime{pool: r.pool, records: r.records, handlers: []intake.Handler{r.engine()}, log: quietLogger()}
	pauses, err := newProjectPause(r.t.Context(), cfg, r.st, "legion", w, r.clock, quietLogger())
	if err != nil {
		r.t.Fatalf("build the project's pause: %v", err)
	}
	r.sup.deps.Paused, r.sup.deps.PauseStopped = pauses.service.Paused, pauses.stopped
	pauses.supervisor = r.sup
	return pauses
}

// drainEveryMachine waits until every machine the rig supervises has handled each event posted to
// it so far (supervisor.drained): what, such as the resume's event (supervise.ResumePause), which
// the daemon's resume posts to every machine and does not wait for.
func (r *priorityWakeRig) drainEveryMachine(what string) {
	r.t.Helper()
	for _, m := range r.sup.supervised() {
		token := m.Published().Token
		done := make(chan struct{})
		r.sup.drained(token, done)
		testwait.Receive(r.t, fmt.Sprintf("the machine of %s to handle %s", token, what), done)
	}
}

// R1 of dispatch://INFRA-8036: with 20 displaced relaunches waiting in the pacing's second queue,
// the merger's start that the move into merging owes after the owner's sign-off waits in the first.
// The issue is driven through the workflow engine (signedOffIntoMerging) and the merger's start
// that move queued is run from the outbox; a tester's and a reviewer's phase starts of two other
// issues run at the same moment, the tester's before it and the reviewer's after it. Nothing else
// waits in the first queue, and the share has let no first-queue launch out in a row (the burst
// left the second), so the merger's launch takes the earliest held turn, ahead of all 22; the
// relaunches, the tester and the reviewer then run in the order they joined. The merger's wake line
// names the first queue with the reason "sign-off"; every other line names the second and no
// reason. Negative control: on main nothing marks that start, so supervise.WakeQueue puts it in the
// second queue behind the 20 relaunches and the tester: it launches 22nd, and its line names the
// queue "other" and no reason.
func TestTheMergerStartAfterASignOffTakesTheFirstQueue(t *testing.T) {
	t.Parallel()
	r := newSignOffWakeRig(t)
	displaced := r.displacedRelaunches(20)
	tester := r.phaseStart(claim.RoleTester, phase.Testing)
	merger := r.mergerAfterSignOff()
	reviewer := r.phaseStart(claim.RoleReviewer, phase.Reviewing)

	launches := r.run(23)
	r.wantWakeReason(merger, "message", signOffReason)
	for _, token := range slices.Concat(displaced, []claim.Token{tester, reviewer}) {
		r.wantWakeReason(token, "other", "")
	}
	wantWakeOrder(t, launches, slices.Concat([]claim.Token{merger}, displaced, []claim.Token{tester, reviewer}))
	if at := launches[0].at; !at.Equal(wakeOrigin.Add(testWakeInterval)) {
		t.Fatalf("the merger launched at %s; want the earliest held turn, %s", at, wakeOrigin.Add(testWakeInterval))
	}
}

// R1 of dispatch://INFRA-8036: the merger's start after the owner's sign-off keeps the first queue
// when the daemon restarts, or the project's pause ends, before its launch runs.
//
// A restart: the merger's start row has run and its launch waits in the pacing, beside a rule
// resume whose work was owed an hour before the merger's task was queued, so the owed order alone
// would launch that resume first. The rig restarts as a daemon's boot does (bootOwing), and the
// boot's pass places the merger in the first queue from the claim the store holds: it launches
// first, and its wake line names the first queue with the reason "sign-off". Negative control: on
// main the claim carries no mark of the sign-off, the pass places the merger in the second queue
// behind the resume, and it launches second.
//
// A pause: 20 displaced relaunches wait in the second queue, and the project is paused through the
// daemon's pause service; the merger's start, which the workflow queued before the pause, then
// runs as a row leased before the pause began runs, and the pause's gate holds the merger's launch
// with no place in the pacing. The project is resumed through the same service, whose daemon half
// (projectPause.Resumed) posts the end of the pause to every machine, and the release of the held
// launch (supervise's letOutHeldLaunch) joins the first queue: the merger launches at the earliest
// held turn, ahead of the 20, with the reason "sign-off". Negative control: on main the release
// joins the second queue behind the 20, and the merger launches last.
func TestTheMergerStartKeepsTheFirstQueueAcrossARestartAndAPause(t *testing.T) {
	t.Parallel()
	t.Run("a restart", func(t *testing.T) {
		t.Parallel()
		r := newSignOffWakeRig(t)
		older := r.start(pods.WakeChecks)
		merger := r.mergerAfterSignOff()
		r.wantWaitingInThePacing(merger)
		// The merger's owed moment is the task its start queued at the rig's clock; the resume, whose
		// row carries no task, is given work owed an hour before it. The merger's own task is not
		// written over: the boot reads the claim and the delivery the store holds.
		claims := r.bootOwing(owedWork{older.Token, wakeOrigin.Add(-time.Hour)})
		read := map[claim.Token]supervise.Claim{}
		for _, c := range claims {
			read[c.Token] = c
		}
		if early, late := owedSince(read[older.Token]), owedSince(read[merger]); compareOwed(early, late) >= 0 {
			t.Fatalf("the boot read the resume owed since %s and the merger since %s; want the resume owed first, so the owed order alone launches it first",
				early, late)
		}
		launches := r.run(2)
		r.wantWakeReason(merger, "message", signOffReason)
		r.wantWakeReason(older.Token, "other", "")
		wantWakeOrder(t, launches, []claim.Token{merger, older.Token})
	})

	t.Run("a pause", func(t *testing.T) {
		t.Parallel()
		r := newSignOffWakeRig(t)
		pauses := r.pausable()
		displaced := r.displacedRelaunches(20)
		key := r.signedOffIntoMerging()
		if _, err := pauses.service.Pause(t.Context(), pauseOperator, "the model provider is refusing every request"); err != nil {
			t.Fatalf("pause LEGION: %v", err)
		}
		merger := r.runQueuedStart(key, claim.RoleMerger, phase.Merging)
		r.wantHeldByThePause(merger)
		if _, _, err := pauses.service.Resume(t.Context(), pauseOperator); err != nil {
			t.Fatalf("resume LEGION: %v", err)
		}
		r.drainEveryMachine("the resume's event")

		launches := r.run(21)
		r.wantWakeReason(merger, "message", signOffReason)
		for _, token := range displaced {
			r.wantWakeReason(token, "other", "")
		}
		wantWakeOrder(t, launches, slices.Concat([]claim.Token{merger}, displaced))
		if at := launches[0].at; !at.Equal(wakeOrigin.Add(testWakeInterval)) {
			t.Fatalf("the merger launched at %s; want the earliest held turn, %s", at, wakeOrigin.Add(testWakeInterval))
		}
	})
}
