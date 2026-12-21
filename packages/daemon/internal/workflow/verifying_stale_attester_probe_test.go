package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The state of the Lean copy's witness Workflow.Witnesses.VerifyingRerunStall.attester_stalls
// (core/lean/Cores/Workflow/Witnesses/VerifyingRerunStall.lean): the merging task m verifies; t
// implements and passed off main at head-t (the copy's h1), and the read of its own head stands;
// u, a tester of t, is done, implements nothing, its join's inputs are ready, and its join of t and
// its own pass of t are both at t's older head old-t (the copy's h0); m attests nothing. While m
// verifies, the done-attester rerun (the core's rerunsDone) skips u, and nothing waits for the
// verifying. The test ends the verifying the two normal ways and logs, after each event, where the
// issue stands and where t and u stand: the close on its checks (as closeFromVerifying closes it),
// and a next change, which the production check's fail starts. Each subtest asks whether t moves
// once the verifying ends: its row changes, or u reruns. It fails where t never moves.
//
// Walked: m, through real moves into its merge, with the retro beside it (walkedMergeBesideTasks).
// Seeded through the store after that walk: version 2 of the plan, adding t, passed, and u, done,
// with m needing u; their branches and runs at step 1; t's open pull request #44 at head-t; u's join
// of t at head-t and its pass of t at head-t; t's base ancestry seeded empty, so t is not on main.
// Then real facts: the merge of m's own pull request and the retro's report, after which m
// verifies. Seeded again while m verifies: u's join of t and its pass of t, both moved to old-t.
// Then real facts: a settle, and the answer to the queued read of t's own head.
func TestTheEndOfAVerifyingMovesAPassedTaskWhoseDoneTesterIsStale(t *testing.T) {
	t.Parallel()

	t.Run("the close on its checks", func(t *testing.T) {
		t.Parallel()
		p := staleTesterWhileVerifying(t)
		p.closeRead(time.Second)
		p.after("the read of its checks")
		check := productionCheck(t, p.rig.pool, waitRoot)
		if check == nil {
			t.Fatalf("%s has no production check after the read of its checks; its stored wait is %+v", waitRoot, p.rig.stored(waitRoot))
		}
		mustTake(t, "the pass of the production check's first look", p.rig.fact(intake.CheckReport{Issue: waitRoot, Look: 1,
			OpenedAt: check.OpenedAt, Verdict: "pass", Summary: "the change works in production"}))
		p.after("the pass of the production check's first look")
		p.closeRead(2 * time.Second)
		p.after("the read after the pass")
		p.verdict()
	})

	t.Run("a next change from the production check's fail", func(t *testing.T) {
		t.Parallel()
		p := staleTesterWhileVerifying(t)
		p.closeRead(time.Second)
		p.after("the read of its checks")
		check := productionCheck(t, p.rig.pool, waitRoot)
		if check == nil {
			t.Fatalf("%s has no production check after the read of its checks; its stored wait is %+v", waitRoot, p.rig.stored(waitRoot))
		}
		mustTake(t, "the fail of the production check's first look", p.rig.fact(intake.CheckReport{Issue: waitRoot, Look: 1,
			OpenedAt: check.OpenedAt, Verdict: "fail", Summary: "the change fails in production"}))
		p.after("the fail of the production check's first look")
		if p.rig.issue(waitRoot).NextChange == 0 {
			// The merger's completion of the merged generation is owed, so the change waits until
			// MergerCompletionBound after the merge (changeDue), and the read then starts it. The
			// engine's clock follows the rig's from here, so the bound can come.
			p.rig.engine.cfg.Clock = func() time.Time { return p.rig.now }
			p.rig.now = p.rig.now.Add(MergerCompletionBound + time.Minute)
			p.closeRead(time.Second)
			p.after("the read of its checks at the merger's completion bound")
		}
		if issue := p.rig.issue(waitRoot); issue.NextChange == 0 {
			t.Errorf("no next change started after the production check's fail and the read at the merger's bound: issue at %s, generation %d",
				issue.Phase, issue.Generation)
		}
		p.verdict()
	})
}

// verifyingProbe is the rig of a probe of staleTesterWhileVerifying: the run's generation, t and u
// as the seed left them, and the first event after which t's row changed or u reran.
type verifyingProbe struct {
	t            *testing.T
	rig          *waitRig
	gen          uint64
	seedT, seedU record.PlanTask
	movedAfter   string
	goneAfter    string
}

// staleTesterWhileVerifying stands the witness's state (TestTheEndOfAVerifyingMovesAPassedTaskWhoseDoneTesterIsStale)
// and asserts it: the issue in verifying, m verifying, t passed at head-t waiting for nothing with
// the read of its own head answered, u done with its evidence of t at old-t and no join queued,
// and no task waiting for the verifying.
func staleTesterWhileVerifying(t *testing.T) *verifyingProbe {
	t.Helper()
	rig, retroClaim, gen := walkedMergeBesideTasks(t, []planTask{
		{id: "t", steps: []string{"implementer"}, agents: []claim.Agent{"impl-t"}, state: record.TaskPassed, place: stepPlace(1)},
		{id: "u", steps: []string{"tester"}, agents: []claim.Agent{"test-u"}, needs: []string{"t"}, state: record.TaskDone, place: stepPlace(1)},
	}, []string{"u"}, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 44,
		Branch: claim.IssueBranch(waitRoot) + ".t", Base: "main", HeadSHA: "head-t", Failing: []string{}})
	// Seeded: u's join and pass of t at head-t, current until m verifies, so no settle before then
	// reruns u, and t's base ancestry empty.
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		if err := store.SetJoinedHeads(ctx, tx, waitRoot, gen, "u", "head-u", map[string]string{"t": "head-t"}); err != nil {
			return err
		}
		if err := store.PutAttestation(ctx, tx, record.Attestation{Issue: waitRoot, Generation: gen, Task: "t", Attester: "u",
			Position: 1, Entry: 1, SourceHead: "head-t", ReadHead: "head-u", Verdict: "pass"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `alter table plan_tasks add column if not exists passed_head_on_base text not null default ''`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update plan_tasks set passed_head_on_base = '' where issue = $1 and generation = $2 and task = 't' and passed_head = 'head-t'`,
			waitRoot, int64(gen))
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("seed t's base ancestry: %d rows, want 1", tag.RowsAffected())
		}
		return err
	})
	rig.stands(waitRoot, phase.Merging, PhaseStatus(phase.Merging))
	mergeOwnPullRequest(rig)
	mustTake(t, "m's retro report", reportRetro(rig, retroClaim, gen))
	if issue := rig.issue(waitRoot); issue.Phase != phase.Verifying || issue.OwnState != record.IssueVerifying {
		t.Fatalf("after m's merge and its retro the issue stands in %s with own state %q, want verifying", issue.Phase, issue.OwnState)
	}

	// Seeded while m verifies: u's join of t and its pass of t at t's older head old-t.
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		if err := store.SetJoinedHeads(ctx, tx, waitRoot, gen, "u", "head-u", map[string]string{"t": "old-t"}); err != nil {
			return err
		}
		return store.PutAttestation(ctx, tx, record.Attestation{Issue: waitRoot, Generation: gen, Task: "t", Attester: "u",
			Position: 1, Entry: 1, SourceHead: "old-t", ReadHead: "head-u", Verdict: "pass"})
	})
	// A fact that writes only the issue's record runs the settle (held_release_test.go).
	applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.store.DeleteHandover(ctx, tx, waitRoot)
	})
	p := &verifyingProbe{t: t, rig: rig, gen: gen}
	p.log("the settle after u's evidence went stale")

	// The answer to the queued read of t's own head, which compares t's inputs (none) and finds
	// t's own head alone: the read then stands, as the copy's passedInput has it.
	var read record.TaskBranch
	for _, row := range issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindTaskBranch)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindTaskBranch, Issue: waitRoot, Payload: row.payload})
		if err != nil {
			t.Fatal(err)
		}
		if queued := payload.(record.TaskBranch); queued.ReadAttestations && queued.Task == "t" {
			read = queued
		}
	}
	if !read.ReadAttestations {
		t.Fatal("no read of t's own head is queued after the retro and a settle")
	}
	var sources map[string]string
	onTask(t, rig.pool, rig.engine, waitRoot, "t", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		evidence, err := rig.engine.store.Attestations(ctx, tx, waitRoot, s.issue.Generation)
		if err != nil {
			return err
		}
		inputs, ready := s.plan.ReadInputs("t", evidence)
		if !ready {
			return fmt.Errorf("the inputs t's read compares are not ready")
		}
		sources = inputs
		return nil
	})
	own := tasksOf(t, rig.pool, rig.engine, waitRoot)["t"]
	mustTake(t, "the read of t's own head", applyFactsRaw(t, rig.pool, rig.engine)("read-t-own-head", intake.TaskJoined{
		Issue: waitRoot, Generation: read.Generation, Task: "t", Branch: own.BranchOf(waitRoot), Needs: own.Needs, Attempt: read.Attempt,
		Head: own.JoinedHead, Inputs: map[string]string{record.HeadReadKey("t"): own.JoinedHead}, SourceHeads: sources,
		ReadAttestations: true, AttestationPosition: read.AttestationPosition, AttestationEntry: read.AttestationEntry}))
	p.log("the answer to the read of t's own head")

	// The seed the witness names.
	issue, tasks, loaded := rig.issue(waitRoot), tasksOf(t, rig.pool, rig.engine, waitRoot), loadedTasks(t, rig)
	if issue.Phase != phase.Verifying || issue.OwnState != record.IssueVerifying || loaded["m"].State != coreworkflow.TaskVerifying {
		t.Fatalf("seed: the issue stands in %s with own state %q and m is %s, want the issue in verifying and m verifying",
			issue.Phase, issue.OwnState, loaded["m"].State)
	}
	if tk := tasks["t"]; tk.State != record.TaskPassed || tk.PassedHead != "head-t" || tk.StepWait != record.StepWaitNone ||
		tk.JoinedInputs[record.HeadReadKey("t")] != "head-t" || loaded["t"].PassedHeadOnMain {
		t.Fatalf("seed: t = %s at %+v waiting for %q, passed head %q, joined %v, loaded %+v; want passed at head-t, off main, waiting for nothing, its read standing",
			tk.State, tk.Place, tk.StepWait, tk.PassedHead, tk.JoinedInputs, loaded["t"])
	}
	if u := tasks["u"]; u.State != record.TaskDone || u.JoinedInputs["t"] != "old-t" || len(joinRowAttempts(t, rig.pool, waitRoot, "u")) != 0 {
		t.Fatalf("seed: u = %s at %+v, joined %v, joins %v; want done, joined t at old-t, with no join queued",
			u.State, u.Place, u.JoinedInputs, joinRowAttempts(t, rig.pool, waitRoot, "u"))
	}
	stale := false
	for _, a := range committedCoreState(t, rig.pool, rig.engine, waitRoot).Evidence {
		if a.Task == "t" && a.Attester == "u" {
			stale = a.SourceHead == "old-t" && a.Verdict == coreworkflow.VerdictPass
		}
	}
	if !stale {
		t.Fatal("seed: the loaded evidence holds no pass of t by u at old-t")
	}
	for id, task := range tasks {
		if task.StepWait == record.StepWaitVerifying {
			t.Fatalf("seed: task %s waits for the verifying, want no task waiting for it", id)
		}
	}
	p.seedT, p.seedU = tasks["t"], tasks["u"]
	return p
}

// closeRead is the read of the issue's checks coming back, at after past the rig's clock, as
// closeFromVerifying reads them: no check and no child.
func (p *verifyingProbe) closeRead(after time.Duration) {
	p.t.Helper()
	p.rig.fact(intake.CloseChecksRead{Issue: waitRoot, Generation: p.gen, ReadAt: p.rig.now.Add(after),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: waitRoot}}})
}

// planAt is each task of the plan of the run's generation, nil where the store holds no such plan.
func (p *verifyingProbe) planAt(generation uint64) map[string]record.PlanTask {
	p.t.Helper()
	var stored *record.StoredPlan
	seedRecord(p.t, p.rig.pool, func(tx pgx.Tx) error {
		var err error
		stored, err = record.NewStore().Plan(p.t.Context(), tx, waitRoot, generation)
		return err
	})
	if stored == nil {
		return nil
	}
	return tasksIn(stored)
}

// after logs where everything stands after event and keeps the first event after which t's row
// changed from the seed's or u reran.
func (p *verifyingProbe) after(event string) {
	p.t.Helper()
	tasks := p.log(event)
	if tasks == nil {
		if p.goneAfter == "" {
			p.goneAfter = event
		}
		return
	}
	tk, u := tasks["t"], tasks["u"]
	moved := tk.State != p.seedT.State || tk.Place != p.seedT.Place || tk.StepWait != p.seedT.StepWait || tk.Counts.Pass != p.seedT.Counts.Pass
	reran := u.State != p.seedU.State || u.Place != p.seedU.Place || u.StepWait != p.seedU.StepWait ||
		len(joinRowAttempts(p.t, p.rig.pool, waitRoot, "u")) != 0
	if (moved || reran) && p.movedAfter == "" {
		p.movedAfter = event
	}
}

// log logs, after event, the issue's phase, own state, status, generation and next change; t's,
// u's and m's state, place and wait in the run's generation; u's queued joins; the issue's open
// runs; the plan of the issue's generation where it is another; and the loaded copy of t, u and m
// with u's evidence of t. It answers the tasks of the run's generation.
func (p *verifyingProbe) log(event string) map[string]record.PlanTask {
	p.t.Helper()
	issue := p.rig.issue(waitRoot)
	tasks := p.planAt(p.gen)
	line := func(id string) string {
		task, ok := tasks[id]
		if !ok {
			return id + " absent"
		}
		return fmt.Sprintf("%s = %s at %s/%d waiting for %q, passed head %q, joined head %q, joined %v, pass %d",
			id, task.State, task.Place.Kind, task.Place.Position, task.StepWait, task.PassedHead, task.JoinedHead, task.JoinedInputs, task.Counts.Pass)
	}
	var open []string
	seedRecord(p.t, p.rig.pool, func(tx pgx.Tx) error {
		runs, err := record.NewStore().OpenRuns(p.t.Context(), tx, []string{waitRoot})
		for _, run := range runs {
			open = append(open, fmt.Sprintf("%+v %s", run.Ref, run.Role))
		}
		return err
	})
	current := "the same"
	if issue.Generation != p.gen {
		if held := p.planAt(issue.Generation); held == nil {
			current = fmt.Sprintf("none at generation %d", issue.Generation)
		} else {
			var ids []string
			for id, task := range held {
				ids = append(ids, fmt.Sprintf("%s %s", id, task.State))
			}
			current = fmt.Sprintf("generation %d holds %s", issue.Generation, strings.Join(ids, ", "))
		}
	}
	p.t.Logf("after %s: issue at %s, own state %q, status %q, generation %d, next change %d, merger completion owed %t; "+
		"plan of generation %d: %s; %s; %s; u's joins %v; open runs %v; plan of the issue's generation: %s; loaded: %s",
		event, issue.Phase, issue.OwnState, issue.Status, issue.Generation, issue.NextChange, issue.MergerCompletionOwed,
		p.gen, line("t"), line("u"), line("m"), joinRowAttempts(p.t, p.rig.pool, waitRoot, "u"), open, current, p.loaded())
	return tasks
}

// loaded is the loaded copy of the issue as the facts committed it, t, u and m and u's evidence of
// t, or the load's error: the loader may refuse an issue out of the workflow or on a new generation.
func (p *verifyingProbe) loaded() string {
	ctx := p.t.Context()
	tx, err := testpg.Counted(p.rig.pool).BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		return "begin: " + err.Error()
	}
	defer tx.Rollback(ctx)
	s, err := loadCoreState(ctx, tx, p.rig.engine, waitRoot)
	if err != nil {
		return "load: " + err.Error()
	}
	parts := []string{fmt.Sprintf("generation %d, out of workflow %t, lingers %t", s.Generation, s.OutOfWorkflow, s.Lingers)}
	for _, task := range s.Tasks {
		parts = append(parts, fmt.Sprintf("%s %s at %d wait %q read known %t on main %t", task.ID, task.State, task.At, task.Wait,
			task.ReadComparedKnown, task.PassedHeadOnMain))
	}
	for _, a := range s.Evidence {
		if a.Task == "t" {
			parts = append(parts, fmt.Sprintf("evidence of t by %s at %s read %s %s", a.Attester, a.SourceHead, a.ReadHead, a.Verdict))
		}
	}
	return strings.Join(parts, "; ")
}

// verdict fails the test unless t moved, or u reran, after some event once the seed stood, and
// names where the issue ended either way.
func (p *verifyingProbe) verdict() {
	p.t.Helper()
	issue := p.rig.issue(waitRoot)
	if p.movedAfter != "" {
		p.t.Logf("t moved, or u reran, after %s; the issue ended at %s with own state %q, generation %d", p.movedAfter, issue.Phase,
			issue.OwnState, issue.Generation)
		return
	}
	p.t.Errorf("t never moved and u never reran once the verifying ended: the issue ended at %s with own state %q, status %q, generation %d, "+
		"next change %d; the plan of generation %d was gone after %q", issue.Phase, issue.OwnState, issue.Status, issue.Generation,
		issue.NextChange, p.gen, p.goneAfter)
}
