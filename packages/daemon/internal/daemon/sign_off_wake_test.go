package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The queue the merger's start after the owner's sign-off waits in, on the rig of
// message_wake_test.go (priorityWakeRig). Each issue is driven through the workflow engine as the
// daemon applies its facts, and the merger's start that the move into merging queued is read from
// the outbox and run through the rig's executor, so the row under test is the one the workflow
// wrote. Its launch waits in the pacing's first queue, and its wake line names the reason
// "sign-off" (supervise.WakeRanFields); every other start keeps the second queue and names no
// reason.

// signOffReason is the reason the wake line of the merger's start after the owner's sign-off
// names.
const signOffReason = "sign-off"

// newSignOffWakeRig is newPriorityWakeRig whose runtime provisions each workspace in the claim's
// own pod (fake.Runtime.InPod), as the Sandbox runtime does, so a start that creates or brings
// back a claim clones nothing on this host.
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
// daemon builds it for project LEGION, with no step of the design gate gated and reviewReadApp as
// the review App.
func (r *priorityWakeRig) engine() *workflow.Engine {
	r.t.Helper()
	tables, err := r.st.PodRecordsOf("LEGION")
	if err != nil {
		r.t.Fatal(err)
	}
	return workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Pods: tables,
		ReviewAppLogin: reviewReadApp, Clock: r.clock.Now}, quietLogger(), workflowtest.Core)
}

// queuedStarts is every start of role on issue the outbox holds, oldest first, each read whole
// from the outbox table as the lane reads a row it claims.
func (r *priorityWakeRig) queuedStarts(issue string, role claim.Role) []record.OutboxRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select id, kind, issue, payload, created_at, next_at from outbox
		where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = $2 order by id`,
		issue, string(role))
	if err != nil {
		r.t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	starts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var out record.OutboxRow
		return out, row.Scan(&out.ID, &out.Kind, &out.Issue, &out.Payload, &out.CreatedAt, &out.NextAt)
	})
	if err != nil {
		r.t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	return starts
}

// runQueuedStart runs, through the rig's executor, the one start of role on issue the outbox holds,
// which must be the workflow's start of that role's phase at, and answers the role's claim: the
// row creates it where the role holds none, and brings it back where it is retired.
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
// run through the rig's executor.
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

// signedOffIntoMerging is the rig's next issue, one with no plan rows, moved into merging by the
// owner's sign-off: it stands at the owner's acceptance with that step's run open, the root
// architect's sign_off moves it to retro, and the implementer's completion of the retro moves it
// into merging. It answers the issue, whose outbox then holds the merger's start, not yet run.
func (r *priorityWakeRig) signedOffIntoMerging() string {
	r.t.Helper()
	key := r.rootIn(phase.Accepting)
	head := r.seedSignOffReviewHead(key)
	owner := mustClaimToken(r.t, key, claim.RoleArchitect)
	seedAcceptanceRun(r.t, r.pool, key, "default", 1, owner, record.RunOpen, r.clock.Now())
	engine := r.engine()
	r.signOff(key, head, engine)
	r.wantPhase(key, phase.Retro, "the owner's sign-off")
	r.completeRetro(key, head, engine)
	r.wantPhase(key, phase.Merging, "the retro's completion")
	return key
}

func (r *priorityWakeRig) seedSignOffReviewHead(key string) string {
	r.t.Helper()
	head := "sha-" + key
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: "default", StepPlace: 4,
			HandoffCommit: head})
	}); err != nil {
		r.t.Fatalf("seed the review head of %s: %v", key, err)
	}
	return head
}

// signedOffBeforeTheReview is the rig's next issue, whose owner's plan runs the task
// `implementer acceptance:owner reviewer`, moved into merging through the workflow engine:
// admission's start of the task's first step, the implementer's completion, the owner's sign-off,
// which moves it on to the reviewer's step, and the review App's approval with the reviewer's
// completion, the pass of the task's last step. The run walks the line of the retro beside the
// merge, where that pass moves the issue into merging, unless oldLine marks its row of run_retros
// as one of the line before (retro_beside_merge false), where the pass moves it into retro and
// the retro's completion moves it into merging. It answers the issue, whose outbox then holds the
// merger's start, not yet run.
func (r *priorityWakeRig) signedOffBeforeTheReview(oldLine bool) string {
	r.t.Helper()
	ctx := r.t.Context()
	key := r.rootIn(phase.Admitted)
	head, number := fmt.Sprintf("%040d", r.issue), 100+r.issue
	holdSlot(r.t, r.pool, key)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(r.t, key, claim.RoleArchitect), GivenAt: r.clock.Now()}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.",
			State: record.TaskWaiting}
		roles := planwords.BuiltinRoles()
		var steps []record.PlanStep
		for i, word := range []string{"implementer", "acceptance:owner", "reviewer"} {
			role, agent, _ := strings.Cut(word, ":")
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "a", Position: i + 1, Role: role,
				AgentKey: agent, Type: roles[role].Type})
		}
		if err := r.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key,
			Repo: "acme/widgets", Number: number, Branch: claim.IssueBranch(key), HeadSHA: head, CheckedHead: head,
			Failing: []string{}, Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	}); err != nil {
		r.t.Fatalf("seed the plan and the pull request of %s: %v", key, err)
	}
	engine := r.engine()
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		ctx = engine.OpenFact(ctx)
		admitted, err := r.records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if err := engine.StartFirstPhase(ctx, tx, *admitted, nil); err != nil {
			return err
		}
		return engine.SettleFact(ctx, tx)
	}); err != nil {
		r.t.Fatalf("start the first step of %s: %v", key, err)
	}
	r.wantPhase(key, phase.Implementing, "admission's start of its first step")
	if oldLine {
		tag, err := r.pool.Exec(ctx, `update run_retros set retro_beside_merge = false where issue = $1 and generation = 1`, key)
		if err != nil || tag.RowsAffected() != 1 {
			r.t.Fatalf("mark the run of %s as one of the line before the retro beside the merge: %d rows, %v", key, tag.RowsAffected(), err)
		}
	}
	applyCompletion(r.t, r.pool, "implemented-"+key, intake.HandoffComplete{Generation: 1, Issue: key, Task: "a",
		Role: claim.RoleImplementer, Claim: mustClaimToken(r.t, key, claim.RoleImplementer), Summary: "implemented",
		Commit: head, HandoffRecord: "implement-" + key, HandoffVersion: 1}, engine)
	r.wantPhase(key, phase.Accepting, "the implementer's completion")
	r.signOff(key, head, engine)
	r.wantPhase(key, phase.Reviewing, "the owner's sign-off")
	seedReviewerSession(r.t, r.pool, "LEGION", key, "ses-reviewer")
	applyFact(r.t, r.pool, "github", "approved-"+key, intake.PullRequestReview{Repo: "acme/widgets", Number: number,
		State: "approved", CommitID: head, HeadSHA: head, Author: reviewReadApp,
		Body: "ship it", Submitted: submittedFor(mustClaimToken(r.t, key, claim.RoleReviewer), head, 0)}, engine)
	// The real outbox verifies the last own-step head before the merge gate opens.
	var reviewed record.Run
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		reviewed, found, err = r.records.LatestRun(ctx, tx, key, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 3})
		if err == nil && !found {
			return fmt.Errorf("the reviewer's run of %s is missing", key)
		}
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	applyFact(r.t, r.pool, "outbox", "verified-head-"+key, intake.TaskJoined{Issue: key, Generation: 1, Task: "a",
		Branch: claim.IssueBranch(key), Head: head, Inputs: map[string]string{"head:a": head}, SourceHeads: map[string]string{},
		ReadAttestations: true, AttestationPosition: 3, AttestationEntry: reviewed.Entry.Entry}, engine)
	applyCompletion(r.t, r.pool, "reviewed-"+key, intake.HandoffComplete{Generation: 1, Issue: key, Task: "a",
		Role: claim.RoleReviewer, Claim: mustClaimToken(r.t, key, claim.RoleReviewer), Summary: "approved",
		Commit: head, HandoffRecord: "review-" + key, HandoffVersion: 1}, engine)
	if oldLine {
		r.wantPhase(key, phase.Retro, "the reviewer's approval")
		r.completeRetro(key, head, engine)
	}
	r.wantPhase(key, phase.Merging, "the pass of the task's last step")
	return key
}

// signOff applies the root architect's sign_off of the run of key's acceptance that stands open,
// as the route builds it.
func (r *priorityWakeRig) signOff(key, commit string, engine *workflow.Engine) {
	r.t.Helper()
	var entry record.StepEntry
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		entry, err = openStepNow(ctx, tx, r.records, key)
		return err
	}); err != nil {
		r.t.Fatalf("read the run of %s's acceptance: %v", key, err)
	}
	applyFact(r.t, r.pool, "api", "sign-off-"+key, intake.SignOff{Issue: key, By: mustClaimToken(r.t, key, claim.RoleArchitect),
		Generation: 1, Entry: entry, Commit: commit}, engine)
}

// completeRetro applies the implementer's completion of key's retro at commit.
func (r *priorityWakeRig) completeRetro(key, commit string, engine *workflow.Engine) {
	r.t.Helper()
	applyCompletion(r.t, r.pool, "retro-"+key, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleImplementer,
		Claim: mustClaimToken(r.t, key, claim.RoleImplementer), Summary: "retro done", Commit: commit}, engine)
}

// mergerAfterSignOff is the merger's start the move into merging owes after the owner's sign-off
// (signedOffIntoMerging), run from the outbox through the rig's executor. It answers the merger's
// claim, whose launch then meets the wake gate.
func (r *priorityWakeRig) mergerAfterSignOff() claim.Token {
	r.t.Helper()
	return r.runQueuedStart(r.signedOffIntoMerging(), claim.RoleMerger, phase.Merging)
}

// retiredMerger records key's merger as a claim its own exit retired, its session kept, so the
// merger's start after the owner's sign-off brings that claim back rather than creating one. It
// fails unless the supervisor holds that claim, retired, under the merger's token.
func (r *priorityWakeRig) retiredMerger(key string) claim.Token {
	r.t.Helper()
	token := mustClaimToken(r.t, key, claim.RoleMerger)
	c := liveClaim(r.issue, token, r.sup.deps.PluginContract)
	c.Token, c.Project, c.Tree, c.Issue, c.Role = token, "legion", key, key, claim.RoleMerger
	c.State, c.ServingGeneration, c.Locator = supervise.StateQueued, 1, nil
	m, created, err := createPinnedForTest(r.t, r.sup, r.t.Context(), c, "")
	if err != nil {
		r.t.Fatalf("record the retired merger of %s: %v", key, err)
	}
	if got := m.Claim(); !created || got.Token != token || got.State != supervise.StateQueued {
		r.t.Fatalf("the supervisor holds %s as %s (created %t), want the retired merger %s", got.Token, got.State, created, token)
	}
	return token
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

// wantHeldByThePause fails unless the pause's gate holds token's launch: the claim launching with
// no process and no wake of the pacing's, and nothing launched yet.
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
// and `other` for the second, and reason, where a reason of "" wants the line to carry none. The
// test goes on, so the check of the launch order that follows still says where the launch ran.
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

// pausable hands the rig's machines the daemon's half of the project's pause (newProjectPause),
// wired as the daemon's run wires it, at the rig's pace. A machine reads its deps where it is
// built, so a test calls this before it seeds any claim.
func (r *priorityWakeRig) pausable() *projectPause {
	r.t.Helper()
	cfg := config.Config{Project: "LEGION", WorkerWakesPerMinute: testWakeRate, WorkerWakeBurst: testWakeBurst}
	w := &workflowRuntime{pool: r.pool, records: r.records, handlers: []intake.Handler{r.engine()}, log: quietLogger()}
	pauses, err := newProjectPause(cfg, r.st, w, r.clock, quietLogger(), nil)
	if err != nil {
		r.t.Fatalf("build the project's pause: %v", err)
	}
	r.sup.deps.Paused = pauses.service.Paused
	pauses.supervisor = r.sup
	return pauses
}

// drainEveryMachine waits until every machine the rig supervises has handled each event posted to
// it so far, such as the resume's event, which the daemon posts to every machine and does not wait
// for.
func (r *priorityWakeRig) drainEveryMachine(what string) {
	r.t.Helper()
	for _, m := range r.sup.supervised() {
		token := m.Published().Token
		done := make(chan struct{})
		r.sup.drained(token, done)
		testwait.Receive(r.t, fmt.Sprintf("the machine of %s to handle %s", token, what), done)
	}
}

// owingStore is the rig's store whose next claim write, once owe is set, fails as a write the
// database did not answer: the machine owes it and makes it again at its next decision
// (supervise's claimWriteFailed, repair).
type owingStore struct {
	*store.Store
	owe atomic.Bool
}

func (s *owingStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if s.owe.CompareAndSwap(true, false) {
		return false, errors.New("the database did not answer the claim's write")
	}
	return s.Store.PutClaim(ctx, c)
}

// The merger's start that the first move into merging after the owner's sign-off owes waits in the
// pacing's first queue, ahead of a backlog of displaced relaunches in the second, wherever the
// owner's acceptance stands in the task, on either line of the retro, and whether the start creates
// the merger's claim or brings back a retired one. Its wake line names the first queue and the
// reason "sign-off"; every other line names the second and no reason.
//
// With no plan rows the acceptance is the last step before the retro and the merge, and a tester's
// and a reviewer's phase starts of two other issues run beside the merger's, the tester's before it
// and the reviewer's after it: the merger launches at the earliest held turn, ahead of all 22.
// Negative control: without the mark the start launches 22nd from the second queue, and its line
// names the queue "other" and no reason.
//
// On the plan `implementer acceptance:owner reviewer` the reviewer's approval passes the task's last
// step after the sign-off: on the line of the retro beside the merge that pass starts the merger,
// and on the line before it the retro's completion does.
//
// A retired merger is marked before the start brings it back, so its launch takes the first queue
// both when a free token launches it at once, with no turn waited, and when it waits behind the
// backlog. Negative control: with no mark written on a retired claim the free token's launch
// names the queue "other" and no reason.
//
// A start whose record of its row against the merger's claim the database did not take fails,
// owing that write, and runs again: the store answers the mark it holds though its own last start
// row is behind, and the machine, which records the row, reads the mark as standing, so the merger
// launches first. Negative control: a mark answered only where the store's last start row is the
// row leaves the machine unmarked, and the merger launches last.
func TestTheMergerStartAfterASignOffTakesTheFirstQueue(t *testing.T) {
	t.Parallel()
	t.Run("no plan rows", func(t *testing.T) {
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
	})

	for _, line := range []struct {
		name    string
		oldLine bool
	}{{"the retro beside the merge", false}, {"the retro before the merge", true}} {
		t.Run("implementer acceptance:owner reviewer, "+line.name, func(t *testing.T) {
			t.Parallel()
			r := newSignOffWakeRig(t)
			displaced := r.displacedRelaunches(20)
			merger := r.runQueuedStart(r.signedOffBeforeTheReview(line.oldLine), claim.RoleMerger, phase.Merging)
			r.wantWaitingInThePacing(merger)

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

	t.Run("a retired merger with a free token", func(t *testing.T) {
		t.Parallel()
		r := newSignOffWakeRig(t)
		key := r.signedOffIntoMerging()
		merger := r.retiredMerger(key)
		// One interval earns the bucket the token the rig's open spent, so the launch need wait no
		// turn.
		r.clock.advance(testWakeInterval)
		r.runQueuedStart(key, claim.RoleMerger, phase.Merging)
		testwait.Eventually(t, "the retired merger's launch", func() bool { return len(r.rt.launches()) > 0 })
		launches := r.rt.launches()
		if want := wakeOrigin.Add(testWakeInterval); len(launches) != 1 || launches[0].claim != merger || !launches[0].at.Equal(want) {
			t.Fatalf("the start of the retired merger made the launches %v; want the one of %s at %s, with no turn waited", launches, merger, want)
		}
		r.wantWakeReason(merger, "message", signOffReason)
		if line, _ := wakeLineOf(t, r.logged, merger); line["waited"] != false {
			t.Errorf("the launch of %s wrote %v; want a launch that waited no turn", merger, line)
		}
	})

	t.Run("a retired merger behind a backlog", func(t *testing.T) {
		t.Parallel()
		r := newSignOffWakeRig(t)
		displaced := r.displacedRelaunches(20)
		key := r.signedOffIntoMerging()
		merger := r.retiredMerger(key)
		r.runQueuedStart(key, claim.RoleMerger, phase.Merging)
		r.wantWaitingInThePacing(merger)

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

	t.Run("the start's record of its row owed, then the row run again", func(t *testing.T) {
		t.Parallel()
		r := newSignOffWakeRig(t)
		displaced := r.displacedRelaunches(20)
		key := r.signedOffIntoMerging()
		// The merger's machine, which the start creates, writes through a store whose next claim
		// write the database does not answer.
		owing := &owingStore{Store: r.st}
		r.sup.deps.Store = owing
		starts := r.queuedStarts(key, claim.RoleMerger)
		if len(starts) != 1 {
			t.Fatalf("the outbox holds %d starts of %s's merger, want the one the workflow queued", len(starts), key)
		}
		owing.owe.Store(true)
		if err := r.runner.execute(t.Context(), starts[0]); err == nil || !strings.Contains(err.Error(), "record the start of claim") {
			t.Fatalf("the merger's start with its record of the row unwritten = %v; want the row failed at that record for its retry", err)
		}
		merger := r.runQueuedStart(key, claim.RoleMerger, phase.Merging)
		r.wantWaitingInThePacing(merger)

		launches := r.run(21)
		r.wantWakeReason(merger, "message", signOffReason)
		for _, token := range displaced {
			r.wantWakeReason(token, "other", "")
		}
		wantWakeOrder(t, launches, slices.Concat([]claim.Token{merger}, displaced))
	})
}

// The merger's start after the owner's sign-off keeps the first queue when the daemon restarts, or
// the project's pause ends, before its launch runs.
//
// A restart: the merger's launch waits in the pacing beside a rule resume whose work was owed an
// hour before the merger's task was queued, so the owed order alone would launch that resume
// first. The boot's pass places the merger in the first queue from the claim the store holds
// (placeRelaunches): it launches first, and its wake line names the first queue with the reason
// "sign-off". Negative control: without the mark the pass places the merger in the second queue
// behind the resume, and it launches second.
//
// A pause: 20 displaced relaunches wait in the second queue, and the project is paused through the
// daemon's pause service; the merger's start, which the workflow queued before the pause, then
// runs as a row leased before the pause began runs, and the pause's gate holds the merger's launch
// with no place in the pacing. The resume's release of that launch joins the first queue
// (supervise's letOutHeldLaunch): the merger launches at the earliest held turn, ahead of the 20,
// with the reason "sign-off". Negative control: without the mark the release joins the second
// queue behind the 20, and the merger launches last.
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
