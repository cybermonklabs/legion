package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheHoldWhileATaskVerifiesStandsTheIssueInVerifyingAndCloses(t *testing.T) {
	t.Parallel()
	rig, gen := heldWhileVerifying(t)
	if issue := rig.issue(waitRoot); issue.Phase != phase.Verifying || issue.OwnState != record.IssueVerifying {
		t.Fatalf("after r failed a the issue stands in %s with own state %q, want verifying: the hold moved no task, "+
			"and r, held for the verifying, reads as passed", issue.Phase, issue.OwnState)
	}
	closeFromVerifying(t, rig, gen)
}

func TestTheSplitRecordMainLeavesStillClosesFromVerifying(t *testing.T) {
	t.Parallel()
	rig, gen := heldWhileVerifying(t)

	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update plan_tasks
			set state = case task when 'a' then 'running' else state end,
				pass = case task when 'a' then 1 else pass end,
				step_wait = case task when 'a' then '' else 'attestation' end,
				step_wait_since = case task when 'a' then null else step_wait_since end
			where issue = $1 and generation = $2 and task in ('a', 'r')`, waitRoot, int64(gen))
		return err
	})
	seedRunAt(t, rig.pool, waitRoot, gen, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, waitRoot, "impl-a"), record.RunEntry{Entry: 2}, stepClock, true)
	standAsRows(t, rig.pool, waitRoot)
	if issue := rig.issue(waitRoot); issue.Phase != phase.Implementing || issue.OwnState != record.IssueVerifying {
		t.Fatalf("the seeded record stands in %s with own state %q, want the split: implementing, own state verifying",
			issue.Phase, issue.OwnState)
	}

	again := completedBy(t, waitRoot, claim.RoleImplementer, "impl-a", "a", "")
	again.Generation, again.Commit, again.HandoffRecord = gen, "head-a", "a-again"
	again.Entry = taskRoleRun(t, rig.pool, rig.engine, waitRoot, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "a's implementation again at head-a", applyFactsRaw(t, rig.pool, rig.engine)("a-again", again))
	if a := tasksOf(t, rig.pool, rig.engine, waitRoot)["a"]; a.State != record.TaskPassed || a.PassedHead != "head-a" {
		t.Fatalf("a after its implementation again at head-a = %s at %+v waiting for %q, passed head %q; want it passed at head-a",
			a.State, a.Place, a.StepWait, a.PassedHead)
	}
	if issue := rig.issue(waitRoot); issue.Phase != phase.Verifying || issue.OwnState != record.IssueVerifying {
		t.Fatalf("after a passed again the issue stands in %s with own state %q, and r is %+v; want it in verifying, where its close reaches it",
			issue.Phase, issue.OwnState, tasksOf(t, rig.pool, rig.engine, waitRoot)["r"])
	}
	closeFromVerifying(t, rig, gen)
}

func TestASettleOnlyHoldWhileATaskVerifiesStandsTheIssueInVerifying(t *testing.T) {
	t.Parallel()
	rig, gen := verifyingBesideAAndR(t)

	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		if _, err := tx.Exec(ctx, `update plan_tasks set state = 'running', step_wait = 'attestation', step_wait_since = $3
			where issue = $1 and generation = $2 and task = 'r'`, waitRoot, int64(gen), stepClock); err != nil {
			return err
		}
		phases, err := store.Phases(ctx, tx, waitRoot)
		if err != nil {
			return err
		}
		row := record.PhaseRow{Issue: waitRoot, Role: claim.RoleTester, StepTask: "r", StepPlace: 1, Claim: agentClaim(t, waitRoot, "test-r")}
		for _, stands := range phases {
			if stands.Role == claim.RoleTester && stands.StepTask == "r" && stands.StepPlace == 1 {
				row = stands
			}
		}
		row.Verdict, row.Summary, row.CompletedAt, row.HandoffRecord = "fail", "a fails its test", stepClock, "r-failed"
		return store.PutPhase(ctx, tx, row)
	})
	seedRunAt(t, rig.pool, waitRoot, gen, record.StepPlace{Task: "r", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, waitRoot, "test-r"), record.RunEntry{Entry: 2}, stepClock, false)
	standAsRows(t, rig.pool, waitRoot)
	if issue := rig.issue(waitRoot); issue.Phase != phase.Testing || issue.OwnState != record.IssueVerifying {
		t.Fatalf("control: r waiting for its attestation stands the issue in %s with own state %q, want testing", issue.Phase, issue.OwnState)
	}

	applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.store.DeleteHandover(ctx, tx, waitRoot)
	})
	if r := tasksOf(t, rig.pool, rig.engine, waitRoot)["r"]; r.State != record.TaskRunning || r.StepWait != record.StepWaitVerifying {
		t.Fatalf("after the settle r = %s waiting for %q, want running and held for the verifying", r.State, r.StepWait)
	}
	if issue := rig.issue(waitRoot); issue.Phase != phase.Verifying || issue.OwnState != record.IssueVerifying {
		t.Fatalf("after the settle held r the issue stands in %s with own state %q, want verifying", issue.Phase, issue.OwnState)
	}
}

func TestALingeringCloseOfAHeldIssueStandsDone(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{true, false} {
		name := "r held running for the verifying"
		if !held {
			name = "control: r passed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, gen := heldWhileVerifying(t)
			if !held {
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(t.Context(), `update plan_tasks set state = 'passed', step_wait = '', step_wait_since = null
						where issue = $1 and generation = $2 and task = 'r'`, waitRoot, int64(gen))
					return err
				})
				standAsRows(t, rig.pool, waitRoot)
			}
			member := rig.issue(waitRoot)
			if member.Phase != phase.Verifying || member.OwnState != record.IssueVerifying {
				t.Fatalf("before the close the issue stands in %s with own state %q, want verifying", member.Phase, member.OwnState)
			}

			treeRoot := "LEGION-207"
			until := rig.now.Add(time.Hour)
			seedAt(t, rig.pool, record.Issue{Key: treeRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: treeRoot,
				Project: member.Project, Title: "root", Generation: gen, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
				Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
			member.Tree, member.Parent = treeRoot, &treeRoot
			seedIssue(t, rig.pool, member)
			rig.engine.cfg.ProductionCheckRole = ""
			suspensions := rig.rows(waitRoot, string(record.OutboxKindIssueSuspend))
			apply := applyFactsRaw(t, rig.pool, rig.engine)
			merge := member.Merge
			merge.Base = member.DefaultBranch
			mustTake(t, "the member's merge snapshot read", apply("member-merge-snapshot", intake.MergeSnapshotRead{
				Issue: waitRoot, Generation: gen, Merged: true, Branch: claim.IssueBranch(waitRoot), Merge: merge,
			}))
			answer := answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
			mustTake(t, "the passing read of the member's checks", apply("member-checks-passed", intake.CloseChecksRead{
				Issue: waitRoot, Generation: gen, ReadAt: rig.now.Add(time.Second), Answer: &answer,
			}))

			closed := rig.issue(waitRoot)
			if closed.ClosedOnChecksAt == nil {
				t.Errorf("the member was not marked closed on its checks; stored wait: %+v", rig.stored(waitRoot))
			}
			if got := rig.rows(waitRoot, string(record.OutboxKindIssueSuspend)); got != suspensions {
				t.Errorf("the member's close queued %d pod suspensions, want none in a lingering tree", got-suspensions)
			}
			if closed.Phase != phase.Done || closed.Status != "done" {
				t.Errorf("the lingering close wrote the issue at %s with status %q and own state %q; want done, status done",
					closed.Phase, closed.Status, closed.OwnState)
			}
			for id, task := range tasksOf(t, rig.pool, rig.engine, waitRoot) {
				if task.StepWait != record.StepWaitNone {
					t.Errorf("after the lingering close task %s is %s waiting for %q, want no task waiting", id, task.State, task.StepWait)
				}
			}
		})
	}
}

func verifyingBesideAAndR(t *testing.T) (*waitRig, uint64) {
	t.Helper()
	pool, engine := attestationPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	apply := applyFacts(t, pool, engine)
	rig := &waitRig{t: t, pool: pool, engine: engine, now: stepClock, apply: apply}
	pull := recordedPR(t, pool, key)
	pull.HeadSHA, pull.Base = headOne, "main"
	seedPR(t, pool, pull)

	m := keyed(t, "m", "", []string{"implementer", "reviewer"})
	m.Merges = true
	mustTake(t, "the plan for m", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, m)))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	(&retroRig{pool: pool, engine: engine, apply: apply}).walkTo(t, key, phase.Merging)
	retro, found := runRetroOf(t, pool, key, gen)
	if !found || !retro.open() || retro.agent == "" {
		t.Fatalf("m's retro beside the merge = %+v (found %t), want it open on its agent's claim", retro, found)
	}

	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `insert into plan_key_names (issue, name, agent_key, generation) values
			($1, 'impl-a', 'impl-a', $2), ($1, 'test-q', 'test-q', $2), ($1, 'test-r', 'test-r', $2)`, key, int64(gen))
		return err
	})
	a := keyed(t, "a", "", []string{"implementer:impl-a"})
	q := keyed(t, "q", "", []string{"tester:test-q"}, "a")
	r := keyed(t, "r", "", []string{"tester:test-r"}, "a", "q", "m")
	r.MergeVeto = true
	mustTake(t, "the plan adding companion tasks without changing m's delivery inputs",
		apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, m, a, q, r)))
	seedTaskBranch(t, pool, key, "a", claim.IssueBranch(key)+".a")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: waitRepo, Number: 44,
		Branch: claim.IssueBranch(key) + ".a", Base: "main", HeadSHA: "head-a", Failing: []string{}})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		stored, err := records.Plan(ctx, tx, key, gen)
		if err != nil {
			return err
		}
		for _, id := range []string{"a", "q"} {
			task, _ := stored.TaskOf(id)
			if err := records.MoveTask(ctx, tx, task.ID, stepPlace(1), record.TaskPassed); err != nil {
				return err
			}
			if err := records.SetPassedHead(ctx, tx, key, gen, id, "head-"+id); err != nil {
				return err
			}
		}
		if err := records.SetJoinedHeads(ctx, tx, key, gen, "a", "head-a", nil); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, key, gen, "q", "head-q", map[string]string{"a": "head-a"}); err != nil {
			return err
		}
		return records.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: gen, Task: "a", Attester: "q",
			Position: 1, Entry: 1, SourceHead: "head-a", ReadHead: "head-q", Verdict: "pass"})
	})
	assertSplitDeliveryEvidence(t, rig, gen)
	mustTake(t, "m's observed merge", rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitRootNumber,
		Base: "main", HeadSHA: headOne, MergeSHA: waitRootMerge, MergedAt: rig.now}))
	startSplitTestR(t, rig, gen, 1)
	pass := completedBy(t, key, claim.RoleTester, "test-r", "r", "pass")
	pass.Entry = taskRoleRun(t, pool, engine, key, "r", claim.RoleTester).Entry.Entry
	mustTake(t, "r's first pass after m delivered", completeRaw(t, pool, engine, "r-first-pass", pass))
	mustTake(t, "m's retro report", reportRetro(rig, claim.Token(retro.agent), gen))
	if issue := rig.issue(waitRoot); issue.OwnState != record.IssueVerifying || issue.Phase != phase.Verifying {
		t.Fatalf("after m's merge and r's first test the issue stands in %s with own state %q, want verifying", issue.Phase, issue.OwnState)
	}
	return rig, gen
}

func assertSplitDeliveryEvidence(t *testing.T, rig *waitRig, gen uint64) {
	t.Helper()
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		stored, err := records.Plan(ctx, tx, waitRoot, gen)
		if err != nil {
			return err
		}
		pull, err := records.MergePullRequestRow(ctx, tx, waitRoot)
		if err != nil {
			return err
		}
		evidence, err := records.Attestations(ctx, tx, waitRoot, gen)
		if err != nil {
			return err
		}
		if owner, _ := stored.MergingTask(); owner != "m" || pull == nil || pull.Task != owner || pull.Number != waitRootNumber {
			t.Fatalf("the plan's merger is %q and the merge pull reader returned %+v; want m's pull #%d", owner, pull, waitRootNumber)
		}
		m, _ := stored.TaskOf("m")
		if pull.HeadSHA != headOne || m.PassedHead != headOne ||
			!stored.ReadStandsOnPull(m, pull, evidence) ||
			!stored.IndependentPassStandsAt("m", headOne, evidence) ||
			!stored.IndependentPassStandsAt("a", "head-a", evidence) {
			t.Fatalf("split delivery requires m's standing native read and current independent passes for m and a: m=%+v pull=%+v evidence=%+v", m, pull, evidence)
		}
		return nil
	})
}

func startSplitTestR(t *testing.T, rig *waitRig, gen uint64, entry int64) {
	t.Helper()
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		stored, err := records.Plan(ctx, tx, waitRoot, gen)
		if err != nil {
			return err
		}
		r, _ := stored.TaskOf("r")
		if err := records.MoveTask(ctx, tx, r.ID, stepPlace(1), record.TaskRunning); err != nil {
			return err
		}
		return records.SetJoinedHeads(ctx, tx, waitRoot, gen, "r", "head-r",
			map[string]string{"a": "head-a", "m": headOne, "q": "head-q"})
	})
	seedRunAt(t, rig.pool, waitRoot, gen, record.StepPlace{Task: "r", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, waitRoot, "test-r"), record.RunEntry{Entry: entry}, stepClock, true)
	standAsRows(t, rig.pool, waitRoot)
}

func heldWhileVerifying(t *testing.T) (*waitRig, uint64) {
	t.Helper()
	rig, gen := verifyingBesideAAndR(t)
	startSplitTestR(t, rig, gen, 2)

	fail := completedBy(t, waitRoot, claim.RoleTester, "test-r", "r", "fail")
	fail.Generation, fail.HandoffRecord, fail.FailedTasks = gen, "r-fails-a", []string{"a"}
	fail.Entry = taskRoleRun(t, rig.pool, rig.engine, waitRoot, "r", claim.RoleTester).Entry.Entry
	mustTake(t, "r's tester failing a", completeRaw(t, rig.pool, rig.engine, "r-fails-a:failed:a", fail))
	tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
	if a, r := tasks["a"], tasks["r"]; a.State != record.TaskPassed || a.StepWait != record.StepWaitVerifying ||
		r.State != record.TaskRunning || r.StepWait != record.StepWaitVerifying {
		t.Fatalf("after r failed a: a = %+v, r = %+v; want a held passed and each waiting for the verifying", a, r)
	}
	assertSplitDeliveryEvidence(t, rig, gen)
	return rig, gen
}

func closeFromVerifying(t *testing.T, rig *waitRig, gen uint64) {
	t.Helper()
	read := func(after time.Duration) {
		rig.fact(intake.CloseChecksRead{Issue: waitRoot, Generation: gen, ReadAt: rig.now.Add(after),
			Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: waitRoot}}})
	}
	read(time.Second)
	check := productionCheck(t, rig.pool, waitRoot)
	if check == nil {
		t.Fatalf("%s has no production check after the read of its checks; its stored wait is %+v", waitRoot, rig.stored(waitRoot))
	}
	mustTake(t, "the pass of the production check's first look", rig.fact(intake.CheckReport{Issue: waitRoot, Look: 1,
		OpenedAt: check.OpenedAt, Verdict: "pass", Summary: "the change works in production"}))
	read(2 * time.Second)
	if issue := rig.issue(waitRoot); issue.Phase != phase.Done {
		t.Fatalf("after the production check passed and its checks were read again the issue stands in %s; its stored wait is %+v",
			issue.Phase, rig.stored(waitRoot))
	}
	for id, task := range tasksOf(t, rig.pool, rig.engine, waitRoot) {
		if task.StepWait != record.StepWaitNone {
			t.Errorf("after the close task %s is %s waiting for %q, want no task waiting", id, task.State, task.StepWait)
		}
	}
}
