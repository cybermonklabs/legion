package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// waitedHead (X) is the head LEGION-1's pull request stands at when a merge forward is asked: the
// commit the implementer's report names, which the owner's step was told to read. landedHead (Y)
// is the head the merge leaves. Each is spelled as GitHub spells a head, as the routes take the
// commit a caller names (api's namedCommit).
const (
	waitedHead = "1111111111111111111111111111111111111111"
	landedHead = "2222222222222222222222222222222222222222"
)

// stepWaitRig is ownerHoldRig with the daemon's workflow engine: LEGION-1 stands at the owner's
// step `place` of its task (role `role`, in phase at), the steps before it ended, the
// implementer's report at waitedHead on the implementer's row, the owner's run of the step open at
// its first start with the entry 1 its start raised, holding the task its start told (startTask),
// and pull request #42 open at waitedHead, whose conflict with main the record holds confirmed.
// The entry is the run's (record.RunStart.Entry), where every reader of a step's entry reads it;
// the phases rows hold each step's report. The owner's claim runs at launch ownerHoldLaunch in
// session ownerHoldSession. app is the role whose App the owner's slot holds for the step
// (record.OwnerActOfRun), the step's role on plan rows. A rig of no words is a run on the default
// plan at its default `acceptance:owner`, step 5 of task default, which the issue's seed writes
// and places, with its runs (seedIssueAt): its start raises no entry. The original's run of no
// plan rows, whose owner's slot acted as nobody, has no B7 form: the seed writes the default plan,
// and its open run keeps the step's role, so the daemon's ActsAs answers the acceptance (app
// claim.RoleAcceptance), whose App, the review App, is the owner's own.
type stepWaitRig struct {
	*ownerHoldRig
	engine      *workflow.Engine
	at          phase.Phase
	role        claim.Role
	app         claim.Role
	place       record.StepPlace
	steps       int
	implementer claim.Token
}

func newStepWaitRig(t *testing.T, at phase.Phase, step int, words ...string) *stepWaitRig {
	t.Helper()
	ctx := context.Background()
	r := &stepWaitRig{ownerHoldRig: newOwnerHoldRig(t, at, record.TaskPlace{Kind: record.PlaceStep, Position: step}, words...), at: at,
		role: claim.RoleAcceptance, app: claim.RoleAcceptance, place: record.StepPlace{Task: stepplan.DefaultTask, Kind: record.PlaceStep, Place: step},
		steps: step, implementer: mustClaimToken(t, "LEGION-1", claim.RoleImplementer)}
	r.engine = workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger())
	// The default plan's implementer works its step 2.
	rows := []record.PhaseRow{{Issue: "LEGION-1", Role: claim.RoleImplementer, Claim: r.implementer, StepTask: stepplan.DefaultTask, StepPlace: 2,
		HandoffCommit: waitedHead}}
	if len(words) > 0 {
		role, _, _ := strings.Cut(words[step-1], ":")
		r.role, r.app, r.place.Task, r.steps = claim.Role(role), claim.Role(role), "a", len(words)
		if words[0] == "implementer:owner" {
			r.implementer = r.owner
		}
		rows = []record.PhaseRow{
			{Issue: "LEGION-1", Role: claim.RoleImplementer, Claim: r.implementer, StepTask: "a", StepPlace: 1, HandoffCommit: waitedHead},
			{Issue: "LEGION-1", Role: r.role, Claim: r.owner, StepTask: "a", StepPlace: step},
		}
	}
	r.relaunched(t, ownerHoldLaunch, ownerHoldSession)
	// The pull request is written before the runs, so each run's start reads it as the run's own
	// (record.Run.PullRequest), as a start of a task on an open pull request does.
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, row := range rows {
			if err := r.records.PutPhase(ctx, tx, row); err != nil {
				return err
			}
		}
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: "LEGION-1", Repo: "acme/widgets", Number: 42, Branch: claim.IssueBranch("LEGION-1"),
			State: record.PullRequestOpen, HeadSHA: waitedHead, Base: "main", Failing: []string{}, ConflictingHead: waitedHead})
	}); err != nil {
		t.Fatalf("seed LEGION-1's rows and its pull request: %v", err)
	}
	if len(words) == 0 {
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := r.records.Issue(ctx, tx, "LEGION-1")
			if err != nil || issue == nil {
				return fmt.Errorf("read LEGION-1: %v (found %t)", err, issue != nil)
			}
			_, err = seedIssueAt(ctx, tx, r.records, *issue, at)
			return err
		}); err != nil {
			t.Fatalf("seed LEGION-1 on the default plan at %s: %v", at, err)
		}
		return r
	}
	for earlier := 1; earlier < step; earlier++ {
		r.raised(t, earlier, true)
	}
	r.raised(t, step, false)
	return r
}

// raised opens the first run of LEGION-1's step at of the rig's task, as a start does
// (record.Store.StartRun), under the agent of that step, keeping the step's role and type as the
// workflow's start keeps them, and ends it where ended. The run of the owner's step carries the
// entry 1 its start raised, holding the task its start told (startTask).
func (r *stepWaitRig) raised(t *testing.T, at int, ended bool) {
	t.Helper()
	ctx := context.Background()
	place := record.TaskPlace{Kind: record.PlaceStep, Position: at}
	agent, entry := r.implementer, record.RunEntry{}
	if at == r.place.Place {
		agent, entry = r.owner, record.RunEntry{Entry: 1, Task: r.startTask()}
	}
	kept := record.StepRecord{Task: r.place.Task, Kind: record.PlaceStep, Step: at, Agent: string(agent), Generation: 1, StartedAt: new(r.now)}
	if step, ok := record.StepOfPlace(plannedSteps(record.Issue{Key: "LEGION-1", Generation: 1}, r.words), place); ok {
		kept.Role, kept.Type = step.Role, string(step.Type)
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := r.records.StartRun(ctx, tx, r.taskA(t, ctx, tx), place, record.RunStart{Claim: agent, StartedAt: r.now, Entry: entry,
			Record: func(record.StepRef) record.StepRecord { return kept }})
		if err != nil || !ended {
			return err
		}
		_, _, err = r.records.EndRun(ctx, tx, run.Ref)
		return err
	}); err != nil {
		t.Fatalf("start LEGION-1's step %d: %v", at, err)
	}
}

// startTask is the task the start of the owner's step told it: the step, and the commit the
// implementer reported, waitedHead, which the step reads.
func (r *stepWaitRig) startTask() string {
	return fmt.Sprintf("Step %d of %d of LEGION-1: %s. Handoff commit: %s.", r.place.Place, r.steps, r.role, waitedHead)
}

// stepNotice is the owner-step of the owner's step's run at its count of starts, with the task
// reason, as the workflow's tellOwner queues it.
func (r *stepWaitRig) stepNotice(starts int64, reason string) record.Notice {
	return record.Notice{Kind: record.OwnerStepNotice, Role: r.role, Phase: r.at, Reason: reason,
		OwnerStep: &record.NoticeStep{Task: r.place.Task, Kind: r.place.Kind, Place: r.place.Place, Starts: starts}}
}

// toldItsStep tells the owner its step's run by the owner-step its start queued, through the
// executor, while the owner's slot holds the App of the step, before any merge forward.
func (r *stepWaitRig) toldItsStep(t *testing.T) {
	t.Helper()
	r.actsAs(t, r.app, "while its step runs, before any merge forward")
	r.rt.ScriptSlotHolds(nil)
	r.tell(t, r.stepNotice(1, r.startTask()), 1)
}

// actsAs fails the test unless the daemon's ActsAs answers the owner's slot holding the App of
// want, or acting as nobody, holding the owner's own App, where want is "".
func (r *stepWaitRig) actsAs(t *testing.T, want claim.Role, when string) {
	t.Helper()
	role, acts, err := ownerActsAs(r.pool, r.records)(context.Background(), r.owner)
	if err != nil || acts != (want != "") || role != want {
		t.Fatalf("the owner's slot %s acts as (%q, %v, %v), want the App of the %q", when, role, acts, err, want)
	}
}

// apply applies fact under id through the daemon's engine, as a route or a webhook applies it.
func (r *stepWaitRig) apply(t *testing.T, id string, fact intake.Fact) intake.Result {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), r.pool, "api", id, fact, r.engine)
	if err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	return result
}

// taken applies fact under id and fails the test unless the workflow took it.
func (r *stepWaitRig) taken(t *testing.T, id string, fact intake.Fact) {
	t.Helper()
	wasTaken(t, r.apply(t, id, fact), id)
}

// conflicts asks LEGION-1's merge forward through the workflow: GitHub's read of head waitedHead
// answers it conflicting with main, the record holds that conflict confirmed, and the base's rules
// require a check that is not green on the head (classify.ConflictNeedsMerge), so the agent of the
// task's implementation step is asked to merge main forward (workflow's mergeForward).
func (r *stepWaitRig) conflicts(t *testing.T) {
	t.Helper()
	r.taken(t, "conflicting-read", intake.PullRequestMergeability{Repo: "acme/widgets", Number: 42, Base: "main", HeadSHA: waitedHead,
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, Rules: &record.BaseRules{Required: []string{"lint"}}})
	if pr := r.pullRequest(t); !pr.MergeForwardOpen() || pr.MergeForward.Head != waitedHead || pr.MergeForward.Agent != r.implementer {
		t.Fatalf("the conflicting read left the merge forward %+v, want one of head %s asked of %s: this case proves nothing", pr.MergeForward, waitedHead, r.implementer)
	}
}

// asked records LEGION-1's merge forward of head waitedHead asked of agent in the phase the issue
// stands in, as mergeForward writes it, where no read asks it: at an acceptance no step follows,
// the conflict waits for the merger (classify.MergeComesNext), and the ask stands from before.
func (r *stepWaitRig) asked(t *testing.T, agent claim.Token) {
	t.Helper()
	pr := r.pullRequest(t)
	pr.MergeForward = &record.MergeForward{Head: waitedHead, Base: "main", Phase: r.at, Agent: agent, Role: claim.RoleImplementer,
		Why: record.ConflictCheckNotGreen, AskedAt: r.now}
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, pr)
	}); err != nil {
		t.Fatalf("record the merge forward asked of %s: %v", agent, err)
	}
}

// mergeLands lands the merge forward through the workflow: the synchronize that moves the pull
// request from waitedHead to landedHead (workflow's mergeForwardLanded).
func (r *stepWaitRig) mergeLands(t *testing.T) {
	t.Helper()
	r.taken(t, "synchronize-the-merge", intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 42, Branch: claim.IssueBranch("LEGION-1"), Base: "main",
		HeadSHA: landedHead, Before: waitedHead, Sender: "legion-implementer[bot]"})
	if pr := r.pullRequest(t); pr.MergeForward == nil || pr.MergeForward.Landed != landedHead || pr.HeadSHA != landedHead {
		t.Fatalf("the synchronize left the pull request %+v, want its merge forward landed at %s: this case proves nothing", pr, landedHead)
	}
}

// run is the latest run of the owner's step, as the complete_step route reads the run the
// owner's report names (record.Store.LatestRun).
func (r *stepWaitRig) run(t *testing.T) record.Run {
	t.Helper()
	var run record.Run
	r.read(t, "the run of LEGION-1's owner's step", func(ctx context.Context, tx pgx.Tx) error {
		latest, found, err := r.records.LatestRun(ctx, tx, "LEGION-1", r.place)
		if err == nil && !found {
			err = fmt.Errorf("no run of %+v", r.place)
		}
		run = latest
		return err
	})
	return run
}

// completes is the owner's report of its step by complete_step, its verdict pass, naming commit
// as the commit it read, as the route applies it: at a review step the completion of the
// reviewer under the owner's claim, with its handoff record, of the run the report names (its
// OwnerRun and that run's entry); at the acceptance its sign-off (api's complete_step).
func (r *stepWaitRig) completes(t *testing.T, id, commit string) intake.Result {
	t.Helper()
	if r.role == claim.RoleAcceptance {
		return r.apply(t, id, intake.SignOff{Issue: "LEGION-1", Task: r.place.Task, By: r.owner, Generation: 1, Entry: r.openStep(t), Commit: commit})
	}
	run := r.run(t)
	return r.apply(t, id, intake.HandoffComplete{Generation: 1, Issue: "LEGION-1", Task: r.place.Task, Role: r.role, Claim: r.owner, OwnerRun: run.Ref,
		Summary: "The change holds at the head it read.", Verdict: "pass", Commit: commit, HandoffRecord: "review-" + id, HandoffVersion: 1,
		Entry: run.Entry.Entry})
}

// movesBack is the owner's own request_backward_move of its step to implementing, naming commit
// ("" for none), from a claim on the contract that added `commit` (api's phaseBackward).
func (r *stepWaitRig) movesBack(t *testing.T, id, commit string) intake.Result {
	t.Helper()
	return r.apply(t, id, intake.BackwardMove{Issue: "LEGION-1", Task: r.place.Task, Requester: claim.RoleArchitect, To: phase.Implementing,
		Reason: "The rollback path is untested.", By: r.owner, Generation: 1, Entry: r.openStep(t), Commit: commit, Direct: true, CommitRequired: true})
}

// signsOff is the owner's own sign_off, naming commit ("" for none), from a claim on the contract
// that added `commit` where required, else from an older one (api's signOff).
func (r *stepWaitRig) signsOff(t *testing.T, id, commit string, required bool) intake.Result {
	t.Helper()
	return r.apply(t, id, intake.SignOff{Issue: "LEGION-1", Task: r.place.Task, By: r.owner, Generation: 1, Entry: r.openStep(t), Commit: commit,
		Direct: true, CommitRequired: required})
}

// read runs read in a read-only transaction and fails the test on its error.
func (r *stepWaitRig) read(t *testing.T, what string, read func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.TransactWith(context.Background(), r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, read); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
}

func (r *stepWaitRig) issue(t *testing.T) record.Issue {
	t.Helper()
	var issue *record.Issue
	r.read(t, "LEGION-1", func(ctx context.Context, tx pgx.Tx) (err error) {
		issue, err = r.records.Issue(ctx, tx, "LEGION-1")
		return err
	})
	return *issue
}

// pullRequest is LEGION-1's pull request on its branch (record.Store.PullRequestOnBranch).
func (r *stepWaitRig) pullRequest(t *testing.T) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	r.read(t, "LEGION-1's pull request", func(ctx context.Context, tx pgx.Tx) (err error) {
		pr, err = r.records.PullRequestOnBranch(ctx, tx, "LEGION-1", claim.IssueBranch("LEGION-1"))
		if err == nil && pr == nil {
			err = fmt.Errorf("the record holds no pull request on %s", claim.IssueBranch("LEGION-1"))
		}
		return err
	})
	return *pr
}

// openStep is the run of the step LEGION-1 stands at, as a route reads it (record.Store.OpenStep).
func (r *stepWaitRig) openStep(t *testing.T) record.StepEntry {
	t.Helper()
	var entry record.StepEntry
	r.read(t, "LEGION-1's open step", func(ctx context.Context, tx pgx.Tx) (err error) {
		entry, err = r.records.OpenStep(ctx, tx, "LEGION-1")
		return err
	})
	return entry
}

// row is role's phases row of LEGION-1 of the owner's step (record.StepRowOf), the role's row of
// no step where the step's own row does not stand, and the zero row where it has none.
func (r *stepWaitRig) row(t *testing.T, role claim.Role) record.PhaseRow {
	t.Helper()
	var rows []record.PhaseRow
	r.read(t, "LEGION-1's phases rows", func(ctx context.Context, tx pgx.Tx) (err error) {
		rows, err = r.records.Phases(ctx, tx, "LEGION-1")
		return err
	})
	row, _ := record.StepRowOf(rows, role, r.place.Task, r.place.Place)
	return row
}

// factRefusedAs fails the test unless result is the refusal 409 code, which it answers. It is the
// original's refusedAs, named apart from the route helper of that name (status_routes_scratch_dispatch_test.go).
func factRefusedAs(t *testing.T, result intake.Result, code, what string) intake.Refusal {
	t.Helper()
	if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != code {
		t.Fatalf("%s = %+v, want 409 %s", what, result.Refusal, code)
	}
	return *result.Refusal
}

// wasTaken fails the test unless result, the act what, was taken.
func wasTaken(t *testing.T, result intake.Result, what string) {
	t.Helper()
	if result.Refusal != nil {
		t.Fatalf("%s = %+v, want it taken", what, result.Refusal)
	}
}

// changedNothing fails the test unless LEGION-1 still stands where it stood at entry, the run of
// the owner's step open, in the rig's phase, and the step's row records no verdict, no reported
// commit and no reviewed commit.
func (r *stepWaitRig) changedNothing(t *testing.T, entry record.StepEntry, what string) {
	t.Helper()
	if at, open := r.issue(t).Phase, r.openStep(t); at != r.at || open != entry {
		t.Fatalf("after %s LEGION-1 stands in %s at the run %+v, want %s at %+v: it changed nothing", what, at, open, r.at, entry)
	}
	if row := r.row(t, r.role); row.Verdict != "" || row.HandoffCommit != "" || row.ReviewedHead != "" {
		t.Fatalf("after %s the %s's row holds verdict %q, reported commit %q and reviewed commit %q, want none", what, r.role, row.Verdict, row.HandoffCommit,
			row.ReviewedHead)
	}
}

// waitsForTheMerge fails the test unless result, the owner's act ending its step while the merge
// forward asked of it is open, is refused 409 OWNER_STEP_WAITS_FOR_MERGE_FORWARD and changed
// nothing.
func (r *stepWaitRig) waitsForTheMerge(t *testing.T, act string, result intake.Result, entry record.StepEntry) {
	t.Helper()
	factRefusedAs(t, result, "OWNER_STEP_WAITS_FOR_MERGE_FORWARD", "the owner's "+act+" while the merge forward asked of it is open")
	r.changedNothing(t, entry, "the owner's "+act+" while the merge forward asked of it is open")
}

// recorded fails the test unless the owner's step was taken: LEGION-1 stands in phase moved, and
// the step's row records commit as the commit the step reviewed.
func (r *stepWaitRig) recorded(t *testing.T, moved phase.Phase, commit, what string) {
	t.Helper()
	if at := r.issue(t).Phase; at != moved {
		t.Fatalf("after %s LEGION-1 stands in %s, want %s", what, at, moved)
	}
	if got := r.row(t, r.role).ReviewedHead; got != commit {
		t.Fatalf("after %s the %s's row records the reviewed commit %q, want %q", what, r.role, got, commit)
	}
}

// queuedRows is every row of LEGION-1's outbox no runner holds that the owner's next notices are
// told by: each notice, and each write of the owner's slot back to its own App, in the order
// written.
func (r *stepWaitRig) queuedRows(t *testing.T) []record.OutboxRow {
	t.Helper()
	rows, err := r.pool.Query(context.Background(), `select id, kind, payload from outbox where issue = 'LEGION-1' and lease_token = ''
		and (kind = $1 or kind = $2 and payload->>'op' = 'slot_credential') order by id`, string(record.OutboxKindNotice), string(record.OutboxKindSupervise))
	if err != nil {
		t.Fatalf("read LEGION-1's outbox: %v", err)
	}
	defer rows.Close()
	var queued []record.OutboxRow
	for rows.Next() {
		row := record.OutboxRow{Issue: "LEGION-1"}
		var kind string
		if err := rows.Scan(&row.ID, &kind, &row.Payload); err != nil {
			t.Fatalf("read a row of LEGION-1's outbox: %v", err)
		}
		row.Kind = record.OutboxKind(kind)
		queued = append(queued, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read LEGION-1's outbox: %v", err)
	}
	return queued
}

// ownerStepsOut is every owner-step the outbox has published, in order.
func (r *stepWaitRig) ownerStepsOut() []record.Notice {
	_, delivered := r.pub.snapshot()
	var told []record.Notice
	for _, d := range delivered {
		if notice, ok := d.payload.(record.Notice); ok && notice.Kind == record.OwnerStepNotice {
			told = append(told, notice)
		}
	}
	return told
}

// delivered runs every row queuedRows reads through the executor, each under its lease and in the
// order written, as the runner does, with the owner's slot holding whichever App it is asked for,
// and answers the owner-steps it published.
func (r *stepWaitRig) delivered(t *testing.T) []record.Notice {
	t.Helper()
	r.rt.ScriptSlotHolds(nil)
	before := len(r.ownerStepsOut())
	for _, row := range r.queuedRows(t) {
		row.LeaseToken = leaseOutboxRow(t, r.pool, row.ID)
		r.ran(t, row, fmt.Sprintf("LEGION-1's outbox row %d (%s)", row.ID, row.Kind))
	}
	return r.ownerStepsOut()[before:]
}

// toldOnce delivers what LEGION-1's outbox holds (delivered) and fails the test unless it told the
// owner exactly one owner-step, of the run of its step at starts, naming each of heads.
func (r *stepWaitRig) toldOnce(t *testing.T, starts int64, heads ...string) record.Notice {
	t.Helper()
	told := r.delivered(t)
	if len(told) != 1 || told[0].OwnerStep == nil || *told[0].OwnerStep != *r.stepNotice(starts, "").OwnerStep {
		t.Fatalf("the outbox told the owner the owner-steps %+v, want exactly one of its step's run %d", told, starts)
	}
	for _, head := range heads {
		if !strings.Contains(told[0].Reason, head) {
			t.Fatalf("the owner-step told the owner %q, want it to name head %s", told[0].Reason, head)
		}
	}
	return told[0]
}

// nextRunNames has the agent of step 1 report it again at landedHead, LEGION-1 back at step 1 after
// the owner's move, so the task walks on to the next run of the owner's review step, and fails the
// test unless the one owner-step that start queues names commit as the commit its run before read,
// ` Last reviewed commit: <commit>.` (workflow's namingTheReviewRound). The report names the run of
// step 1 the move started, by that run's entry, and the owner's report names that run itself
// (OwnerRun), as each report's route builds it.
func (r *stepWaitRig) nextRunNames(t *testing.T, commit string) {
	t.Helper()
	if at := r.issue(t).Phase; at != phase.Implementing {
		t.Fatalf("LEGION-1 stands in %s after the owner's move, want implementing", at)
	}
	var implemented record.Run
	r.read(t, "the run of LEGION-1's step 1", func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := r.records.LatestRun(ctx, tx, "LEGION-1", record.StepPlace{Task: r.place.Task, Kind: record.PlaceStep, Place: 1})
		if err == nil && !found {
			err = fmt.Errorf("no run of step 1")
		}
		implemented = run
		return err
	})
	report := intake.HandoffComplete{Generation: 1, Issue: "LEGION-1", Task: r.place.Task, Role: claim.RoleImplementer, Claim: r.implementer,
		Summary: "The rollback path is tested.", Commit: landedHead, HandoffRecord: "implement-2", HandoffVersion: 1, Entry: implemented.Entry.Entry}
	if r.implementer == r.owner {
		report.OwnerRun = implemented.Ref
	}
	r.taken(t, "implemented-again", report)
	var next []record.Notice
	for _, notice := range r.queuedOwnerSteps(t) {
		if notice.OwnerStep != nil && notice.OwnerStep.Place == r.place.Place && notice.OwnerStep.Starts == 2 {
			next = append(next, notice)
		}
	}
	if len(next) != 1 {
		t.Fatalf("the walk back to step %d queued the owner-steps %+v of its next run, want one", r.place.Place, next)
	}
	if line := reviewround.CommitLabel + ": " + commit + "."; !strings.Contains(next[0].Reason, line) {
		t.Fatalf("the next run of the owner's review step is told %q, want it to hold %q", next[0].Reason, line)
	}
}

// An owner's step told before a merge forward was asked of the owner waits for it. B7 asks a
// merge forward by GitHub's conflicting read only where the base's rules decide the conflict
// (classify.ConflictNeedsMerge): a conflict in testing or reviewing waits for the round
// (classify.ConflictDefersForRound) and one at an acceptance no step follows waits for the merger
// (classify.MergeComesNext). So the review step a read holds is an acceptance of the owner that a
// step of the task follows: on `implementer:owner acceptance:owner tester` with pull request #42,
// the owner-step of `acceptance:owner` is told while the owner's slot holds the acceptance's App;
// GitHub's read then finds head X conflicting, and the merge forward is asked of the owner, the
// agent of the implementation step: the slot holds the implement App, and the ask, which covers
// the hold, says the acceptance waits (record.OwnersStepWaits). While the ask is open every end of
// the step by the owner answers 409 OWNER_STEP_WAITS_FOR_MERGE_FORWARD and changes nothing: its
// complete_step, its direct request_backward_move, and its sign_off. The merge lands at Y: the slot
// holds the step's App again, exactly one owner-step of the step is told, naming both heads, and
// the owner's complete_step is then taken; in a second run of the case its direct move is.
//
// From the landing on, the landed head is the step's one source: the direct move with `commit` Y
// records Y, and the next run of the review step names `Last reviewed commit: Y.`, whoever pushed
// the merge (on `implementer acceptance:owner tester` the fresh implementer did); a sign_off with `commit` Y
// records Y. A move or sign_off after the landing that names no commit, from a claim on the
// contract that added `commit`, answers 409 OWNER_COMMIT_REQUIRED, one that names X 409
// HANDOFF_HEAD_MERGED_FORWARD, each changing nothing; one from an older claim is taken,
// recording the pull request's head. A report at X arriving after the landing, the acceptance's
// pass among them, answers HANDOFF_HEAD_MERGED_FORWARD, with a message that names Y. An ask that
// ends with the pull request closed unmerged tells the step once, naming X, where it goes on. The
// end of the ask drops the run's queued owner-step naming X alone, and writes what it tells onto
// the step's run as its task (record.Store.GiveRunTask), so a fresh session's catch-up after an
// unheard landing is told Y; a delivery already past its lease when the merge lands finishes, and
// the one the landing queued follows it. On a run on the default plan the default
// `acceptance:owner` is told once more at the landing of a merge forward asked of the implementer.
// Each rig's run has no row of run_retros, so it walks the line before the retro beside the merge
// (record.StoredPlan.RetroBesideMerge false): the pass of the task's last step moves the issue into
// its retro.
//
// The controls are the check's mutations, each of which fails the row it names.
func TestAnOwnersStepToldBeforeAMergeForwardWaitsForIt(t *testing.T) {
	t.Parallel()
	// The review step a conflicting read holds on B7: an acceptance of the owner that a step follows.
	review := []string{"implementer:owner", "acceptance:owner", "tester"}
	acceptance := []string{"implementer:owner", "acceptance:owner"}

	t.Run("the review step's complete_step waits for the merge and is taken once it landed", func(t *testing.T) {
		t.Parallel()
		r := newStepWaitRig(t, phase.Accepting, 2, review...)
		r.toldItsStep(t)
		r.conflicts(t)
		r.actsAs(t, claim.RoleImplementer, "while the merge forward asked of the owner is open")
		var ask record.MergeForwardMessage
		r.queuedRow(t, "the ask of the owner", func(payload record.OutboxPayload) bool {
			message, ok := payload.(record.MergeForwardMessage)
			if ok && message.Step == record.MergeForwardAsk {
				ask = message
			}
			return ok && message.Step == record.MergeForwardAsk
		})
		if words := ask.Message("LEGION-1", r.pullRequest(t)); ask.Claim != r.owner || ask.Covers != record.MergeForwardHold ||
			!strings.Contains(words, record.OwnersStepWaits(phase.Accepting)) {
			t.Fatalf("the ask %+v says %q, want it to the owner, covering the hold, saying its review waits", ask, words)
		}
		entry := r.openStep(t)
		r.waitsForTheMerge(t, "complete_step", r.completes(t, "report-while-open", waitedHead), entry)
		r.waitsForTheMerge(t, "request_backward_move", r.movesBack(t, "move-while-open", waitedHead), entry)
		r.mergeLands(t)
		r.actsAs(t, claim.RoleAcceptance, "once the merge landed")
		r.toldOnce(t, 1, waitedHead, landedHead)
		wasTaken(t, r.completes(t, "report-at-the-landed-head", landedHead), "the owner's complete_step at the landed head")
		r.recorded(t, phase.Testing, landedHead, "the owner's complete_step at the landed head")
	})

	t.Run("the review step's direct request_backward_move waits for the merge and is taken once it landed", func(t *testing.T) {
		t.Parallel()
		r := newStepWaitRig(t, phase.Accepting, 2, review...)
		r.toldItsStep(t)
		r.conflicts(t)
		r.actsAs(t, claim.RoleImplementer, "while the merge forward asked of the owner is open")
		entry := r.openStep(t)
		r.waitsForTheMerge(t, "request_backward_move", r.movesBack(t, "move-while-open", waitedHead), entry)
		r.mergeLands(t)
		r.actsAs(t, claim.RoleAcceptance, "once the merge landed")
		r.toldOnce(t, 1, waitedHead, landedHead)
		wasTaken(t, r.movesBack(t, "move-at-the-landed-head", landedHead), "the owner's direct request_backward_move at the landed head")
		if at := r.issue(t).Phase; at != phase.Implementing {
			t.Fatalf("after the owner's direct move LEGION-1 stands in %s, want implementing", at)
		}
	})

	t.Run("from the landing on the landed head is what the direct move records and the next run names", func(t *testing.T) {
		t.Parallel()
		r := newStepWaitRig(t, phase.Accepting, 2, review...)
		r.toldItsStep(t)
		r.conflicts(t)
		r.mergeLands(t)
		r.toldOnce(t, 1, waitedHead, landedHead)
		wasTaken(t, r.movesBack(t, "move-at-the-landed-head", landedHead), "the owner's direct request_backward_move at the landed head")
		r.recorded(t, phase.Implementing, landedHead, "the owner's direct request_backward_move at the landed head")
		r.nextRunNames(t, landedHead)
	})

	t.Run("the acceptance's sign_off waits for the merge and once it landed records the head it names", func(t *testing.T) {
		t.Parallel()
		r := newStepWaitRig(t, phase.Accepting, 2, acceptance...)
		r.toldItsStep(t)
		r.asked(t, r.owner)
		r.actsAs(t, claim.RoleImplementer, "while the merge forward asked of the owner is open")
		entry := r.openStep(t)
		r.waitsForTheMerge(t, "sign_off", r.signsOff(t, "sign-off-while-open", "", true), entry)
		r.mergeLands(t)
		r.actsAs(t, claim.RoleAcceptance, "once the merge landed")
		r.toldOnce(t, 1, waitedHead, landedHead)
		wasTaken(t, r.signsOff(t, "sign-off-at-the-landed-head", landedHead, true), "the owner's sign_off naming the landed head")
		r.recorded(t, phase.Retro, landedHead, "the owner's sign_off naming the landed head")
	})

	t.Run("an ask that ends with the pull request closed unmerged tells the step once at the head it waited at", func(t *testing.T) {
		t.Parallel()
		r := newStepWaitRig(t, phase.Accepting, 2, review...)
		r.toldItsStep(t)
		r.conflicts(t)
		r.taken(t, "close-unmerged", intake.PullRequestClosed{Repo: "acme/widgets", Number: 42})
		if pr := r.pullRequest(t); pr.State != record.PullRequestClosed || pr.HeadSHA != waitedHead {
			t.Fatalf("the close left the pull request %+v, want it closed at %s: this case proves nothing", pr, waitedHead)
		}
		r.actsAs(t, claim.RoleAcceptance, "once the ask ended with the pull request closed")
		r.toldOnce(t, 1, waitedHead)
		wasTaken(t, r.completes(t, "report-at-the-head-it-waited-at", waitedHead), "the owner's complete_step at the head its step waited at")
		r.recorded(t, phase.Testing, waitedHead, "the owner's complete_step at the head its step waited at")
	})

	t.Run("a fresh session after an unheard landing is told the landed head and its sign_off naming it records it", func(t *testing.T) {
		t.Parallel()
		r := newStepWaitRig(t, phase.Accepting, 2, acceptance...)
		r.toldItsStep(t)
		r.asked(t, r.owner)
		r.mergeLands(t)
		r.toldOnce(t, 1, waitedHead, landedHead)
		r.relaunched(t, ownerHoldLaunch+1, "ses_fresh")
		r.ready(t, "ready-in-a-fresh-session", ownerHoldLaunch+1, false)
		caught := r.queuedOwnerSteps(t)
		if len(caught) != 1 || caught[0].OwnerStep == nil || *caught[0].OwnerStep != *r.stepNotice(1, "").OwnerStep || !strings.Contains(caught[0].Reason, landedHead) {
			t.Fatalf("the fresh session's launch queued the owner-steps %+v, want one of the acceptance's run naming head %s", caught, landedHead)
		}
		wasTaken(t, r.signsOff(t, "sign-off-at-the-landed-head", landedHead, true), "the owner's sign_off naming the landed head")
		r.recorded(t, phase.Retro, landedHead, "the owner's sign_off naming the landed head")
	})

	t.Run("the merge a fresh implementer pushed gives the owner's waiting review the landed head", func(t *testing.T) {
		t.Parallel()
		r := newStepWaitRig(t, phase.Accepting, 2, "implementer", "acceptance:owner", "tester")
		r.toldItsStep(t)
		r.conflicts(t)
		r.actsAs(t, claim.RoleAcceptance, "while the merge forward asked of the fresh implementer is open")
		r.mergeLands(t)
		r.toldOnce(t, 1, waitedHead, landedHead)
		wasTaken(t, r.movesBack(t, "move-at-the-landed-head", landedHead), "the owner's direct request_backward_move at the landed head")
		r.recorded(t, phase.Implementing, landedHead, "the owner's direct request_backward_move at the landed head")
		r.nextRunNames(t, landedHead)
	})

	t.Run("the acceptance's pass at the replaced head is refused after the landing and its pass at the landed head is taken", func(t *testing.T) {
		t.Parallel()
		r := newStepWaitRig(t, phase.Accepting, 2, acceptance...)
		r.toldItsStep(t)
		r.asked(t, r.owner)
		r.mergeLands(t)
		entry := r.openStep(t)
		factRefusedAs(t, r.completes(t, "pass-at-the-replaced-head", waitedHead), "HANDOFF_HEAD_MERGED_FORWARD", "the owner's pass at the replaced head after the landing")
		r.changedNothing(t, entry, "the owner's pass at the replaced head")
		wasTaken(t, r.completes(t, "pass-at-the-landed-head", landedHead), "the owner's pass at the landed head")
		r.recorded(t, phase.Retro, landedHead, "the owner's pass at the landed head")
	})

	t.Run("the landing drops the queued owner-step naming the replaced head and tells the step once", func(t *testing.T) {
		t.Parallel()
		r := newStepWaitRig(t, phase.Accepting, 2, review...)
		r.toldItsStep(t)
		r.conflicts(t)
		if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := r.records.EnqueueID(ctx, tx, mustOutboxRow(t, "LEGION-1", r.stepNotice(1, r.startTask()), r.now))
			return err
		}); err != nil {
			t.Fatalf("queue an owner-step of the step naming head %s alone: %v", waitedHead, err)
		}
		r.mergeLands(t)
		if told := r.delivered(t); len(told) != 1 || !strings.Contains(told[0].Reason, landedHead) {
			t.Fatalf("the outbox told the owner the owner-steps %+v after the landing, want exactly one, naming head %s, and none naming %s alone", told, landedHead,
				waitedHead)
		}
	})

	// The default steps' acceptance told while a merge forward asked of the implementer is open, the
	// merge landed, and its refusals before the owner names the head it read.
	landedOnTheDefaultSteps := func(t *testing.T) *stepWaitRig {
		t.Helper()
		r := newStepWaitRig(t, phase.Accepting, 5)
		r.toldItsStep(t)
		r.asked(t, r.implementer)
		r.actsAs(t, r.app, "while the merge forward asked of the implementer is open")
		r.mergeLands(t)
		r.toldOnce(t, 1, landedHead)
		entry := r.openStep(t)
		factRefusedAs(t, r.completes(t, "pass-at-the-replaced-head", waitedHead), "HANDOFF_HEAD_MERGED_FORWARD", "the owner's pass at the replaced head after the landing")
		r.changedNothing(t, entry, "the owner's pass at the replaced head")
		factRefusedAs(t, r.signsOff(t, "sign-off-naming-no-commit", "", true), "OWNER_COMMIT_REQUIRED", "the sign_off naming no commit from a claim on the contract")
		r.changedNothing(t, entry, "the sign_off naming no commit from a claim on the contract")
		return r
	}
	t.Run("the default steps: an older claim's sign_off naming no commit is taken", func(t *testing.T) {
		t.Parallel()
		r := landedOnTheDefaultSteps(t)
		wasTaken(t, r.signsOff(t, "sign-off-of-an-older-claim", "", false), "the sign_off naming no commit from a claim below the contract")
		r.recorded(t, phase.Retro, r.pullRequest(t).HeadSHA, "the sign_off naming no commit from a claim below the contract")
	})
	t.Run("the default steps: a sign_off naming the landed head records it", func(t *testing.T) {
		t.Parallel()
		r := landedOnTheDefaultSteps(t)
		wasTaken(t, r.signsOff(t, "sign-off-at-the-landed-head", landedHead, true), "the owner's sign_off naming the landed head")
		r.recorded(t, phase.Retro, landedHead, "the owner's sign_off naming the landed head")
	})

	for _, tc := range []struct {
		name  string
		at    phase.Phase
		words []string
		moved phase.Phase
		read  bool
		ends  func(r *stepWaitRig, t *testing.T, id, commit string) intake.Result
	}{
		{name: "after the landing the review step's direct request_backward_move names the head it read", at: phase.Accepting, words: review, moved: phase.Implementing, read: true,
			ends: func(r *stepWaitRig, t *testing.T, id, commit string) intake.Result { return r.movesBack(t, id, commit) }},
		{name: "after the landing the acceptance's sign_off names the head it read", at: phase.Accepting, words: acceptance, moved: phase.Retro,
			ends: func(r *stepWaitRig, t *testing.T, id, commit string) intake.Result {
				return r.signsOff(t, id, commit, true)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStepWaitRig(t, tc.at, 2, tc.words...)
			r.toldItsStep(t)
			if tc.read {
				r.conflicts(t)
			} else {
				r.asked(t, r.owner)
			}
			r.mergeLands(t)
			entry := r.openStep(t)
			factRefusedAs(t, tc.ends(r, t, "naming-no-commit", ""), "OWNER_COMMIT_REQUIRED", "the end naming no commit, sent before the landing reached the owner")
			r.changedNothing(t, entry, "the end naming no commit")
			factRefusedAs(t, tc.ends(r, t, "naming-the-replaced-head", waitedHead), "HANDOFF_HEAD_MERGED_FORWARD", "the end naming the head the landing replaced")
			r.changedNothing(t, entry, "the end naming the head the landing replaced")
			r.toldOnce(t, 1, waitedHead, landedHead)
			wasTaken(t, tc.ends(r, t, "naming-the-landed-head", landedHead), "the end naming the landed head, once the owner read it")
			r.recorded(t, tc.moved, landedHead, "the end naming the landed head")
		})
	}

	t.Run("an owner-step past its lease when the merge lands is delivered and the telling of the landed head follows it", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		r := newStepWaitRig(t, phase.Accepting, 2, "implementer", "acceptance:owner", "tester")
		r.toldItsStep(t)
		r.conflicts(t)
		if told := r.delivered(t); len(told) != 0 {
			t.Fatalf("the ask of the fresh implementer told the owner the owner-steps %+v, want none", told)
		}
		inFlight := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, "LEGION-1", r.stepNotice(1, r.startTask()), r.now))
		paused := newGate()
		r.runner.notices = &gatedPublisher{holderPublisher: r.pub, gate: paused}
		done := make(chan error, 1)
		go func() { done <- r.runner.execute(ctx, inFlight) }()
		testwait.Eventually(t, "the owner-step naming the replaced head to reach its publish", func() bool { return paused.entries() == 1 || len(done) == 1 })
		if paused.entries() != 1 {
			t.Fatalf("the owner-step naming head %s ended %v before its publish, want it paused there: this case proves nothing", waitedHead, <-done)
		}
		r.mergeLands(t)
		paused.open()
		if err := <-done; err != nil {
			t.Fatalf("the owner-step naming head %s, resumed after the landing = %v", waitedHead, err)
		}
		if _, err := r.pool.Exec(ctx, "delete from outbox where id = $1", inFlight.ID); err != nil {
			t.Fatalf("finish row %d: %v", inFlight.ID, err)
		}
		r.delivered(t)
		if out := r.ownerStepsOut(); len(out) != 3 || out[1].Reason != r.startTask() || !strings.Contains(out[2].Reason, landedHead) {
			t.Fatalf("the owner was told the owner-steps %+v, want the step's first telling, then head %s, then head %s", out, waitedHead, landedHead)
		}
		refused := factRefusedAs(t, r.completes(t, "report-at-the-replaced-head", waitedHead), "HANDOFF_HEAD_MERGED_FORWARD", "the owner's report at the replaced head")
		if !strings.Contains(refused.Message, landedHead) {
			t.Fatalf("the refusal of the report at the replaced head says %q, want it to name head %s", refused.Message, landedHead)
		}
		wasTaken(t, r.completes(t, "report-at-the-landed-head", landedHead), "the owner's report at the landed head")
		r.recorded(t, phase.Testing, landedHead, "the owner's report at the landed head")
	})
}
