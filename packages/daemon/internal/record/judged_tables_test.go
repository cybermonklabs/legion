package record_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// An admission judgement reads only the tables whose writes record.Store.JudgedWrites counts
// (record's judgedTables). The admission pass uses its last judgement again while that count does
// not change (admit's finalJudgement). So if a judgement read a table that is not on the list, a
// write to that table would leave the old judgement in use, and the pass would publish a stale
// admission block and a stale free-slot answer.
//
// The seeded project makes every read a pass can make return rows:
//   - a live tree with its slot, its lifecycle and its open design gate;
//   - a start the project owes;
//   - an admitted child whose Dispatch row has a claim and waits on an unfinished issue, and that
//     has an open child of its own in Dispatch;
//   - an admitted parent whose first step keeps an earlier owner's plan for an unmerged run;
//   - a member whose parent is done;
//   - a member of a tree whose root is done;
//   - a member at a step of a role the deployment defines, with that step's open run, whose
//     record computes its step role from the step-run rows (stepRoleSQL), so the judgement's
//     read of it reads step_starts.
//
// The test reads the slots and judges the admission as a pass does (blockers.JudgeAdmissionUnder), in a
// new transaction. Then it reads in that same transaction each user table that Postgres counts a
// scan of (pg_stat_xact_user_tables), and fails with the name of each scanned table that is not on
// the list. It reads those counts at the start of the transaction too, and takes as scanned only
// the tables whose count rose: Postgres shows there a backend's counts of earlier transactions it
// has not flushed yet, and the pool gives the judgement the backend the seed ran on, so the seed's
// own reads would else read as the judgement's.
func TestAnAdmissionJudgementReadsOnlyTheJudgedTables(t *testing.T) {
	ctx := context.Background()
	st := testpg.CloneStore(t, "legion_record_test")
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	records := record.NewStoreWithBlockerMerges("LEGION", time.Hour, func() time.Time { return now })
	const (
		root, child, grandchild, blocker = "LEGION-1", "LEGION-2", "LEGION-3", "LEGION-9"
		member, doneParent               = "LEGION-4", "LEGION-5"
		stepping                         = "LEGION-6"
		doneRoot, doneRootMember         = "LEGION-10", "LEGION-11"
		keptParent, keptChild            = "LEGION-12", "LEGION-13"
	)
	issue := func(key, tree, parent string, at phase.Phase, status string) record.Issue {
		seeded := record.Issue{Key: key, Tree: tree, Project: "LEGION", Title: key, Phase: at, Generation: 1, Status: status,
			Rank: "A" + key, HandedOver: key == tree, LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
		if parent != "" {
			seeded.Parent = &parent
		}
		return seeded
	}
	approved := 1
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, seeded := range []record.Issue{
			issue(root, root, "", phase.Implementing, "in_progress"),
			issue(child, root, root, phase.Admitted, "todo"),
			issue(doneParent, root, root, phase.Done, "done"),
			issue(member, root, doneParent, phase.Implementing, "in_progress"),
			issue(doneRoot, doneRoot, "", phase.Done, "done"),
			issue(doneRootMember, doneRoot, doneRoot, phase.Admitted, "todo"),
		} {
			seedAt(t, tx, seeded, seeded.Phase)
		}
		kept := issue(keptParent, root, root, phase.Admitted, "todo")
		kept.Generation = 2
		seedAt(t, tx, kept, kept.Phase)
		earlierGiver, err := claim.AgentToken("legion", doneRoot, claim.Agent(claim.RoleArchitect))
		if err != nil {
			return err
		}
		earlierVersion := record.PlanVersion{Issue: keptParent, Generation: 1, Version: 1, ArtifactID: "artifact-older-plan",
			Source: record.PlanSourceOwner, GivenBy: earlierGiver, GivenAt: now.Add(-time.Minute)}
		earlierPlace := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		earlierTask := record.PlanTask{Issue: keptParent, Generation: 1, Task: "keep", PlanVersion: 1, BlockText: "Keep the work.",
			State: record.TaskRunning, Place: earlierPlace}
		earlierStep := record.PlanStep{Issue: keptParent, Generation: 1, Task: "keep", Position: 1,
			Role: string(claim.RoleImplementer), Type: "implementation"}
		if err := records.PutPlan(ctx, tx, earlierVersion, []record.PlanTask{earlierTask}, []record.PlanStep{earlierStep}); err != nil {
			return err
		}
		earlierID, err := recordtest.TaskOf(ctx, tx, records, keptParent, 1, earlierTask.Task)
		if err != nil {
			return err
		}
		implementer, err := claim.AgentToken("legion", keptParent, claim.Agent(claim.RoleImplementer))
		if err != nil {
			return err
		}
		if _, err := startTestRun(ctx, tx, earlierID, earlierPlace, implementer, string(claim.RoleImplementer), record.RunEntry{}, now.Add(-time.Minute)); err != nil {
			return err
		}
		// The member at step: its plan `implementer checker`, its task running at the checker's
		// step, and that step's open run, the run the record of it reads its step role from.
		version := record.PlanVersion{Issue: stepping, Generation: 1, Version: 1, ArtifactID: "artifact-plan-6", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-legion-1-architect", GivenAt: now}
		task := record.PlanTask{Issue: stepping, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Check the change.",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
		steps := []record.PlanStep{
			{Issue: stepping, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: stepping, Generation: 1, Task: "a", Position: 2, Role: "checker", Type: "review"},
		}
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		taskID, err := recordtest.TaskOf(ctx, tx, records, stepping, 1, task.Task)
		if err != nil {
			return err
		}
		checker, err := claim.AgentToken("legion", stepping, "checker")
		if err != nil {
			return err
		}
		if _, err := startTestRun(ctx, tx, taskID, task.Place, checker, "checker", record.RunEntry{}, now); err != nil {
			return err
		}
		seedAt(t, tx, issue(stepping, root, root, phase.Step, "in_progress"), phase.Step)
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: 0, AdmittedAt: now}); err != nil {
			return err
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: root, Step: record.DesignStepSpec, ArtifactID: "artifact-1",
			LatestVersion: 1, ApprovedVersion: &approved}); err != nil {
			return err
		}
		for _, mirrored := range []record.DispatchReading{
			{Key: child, Project: "LEGION", Seq: 2, Status: record.Carry("todo"), Parent: record.Carry(root),
				Blockers: record.Carry([]string{blocker}), ClaimedBy: "user:alice", ClaimSeq: 2},
			{Key: grandchild, Project: "LEGION", Seq: 3, Status: record.Carry("todo"), Parent: record.Carry(child),
				Blockers: record.Carry[[]string](nil)},
			{Key: keptChild, Project: "LEGION", Seq: 4, Status: record.Carry("todo"), Parent: record.Carry(keptParent),
				Blockers: record.Carry[[]string](nil)},
			{Key: blocker, Project: "LEGION", Seq: 4, Status: record.Carry("in_progress"), Parent: record.Carry(""),
				Blockers: record.Carry[[]string](nil)},
		} {
			if err := records.PutDispatchIssue(ctx, tx, mirrored); err != nil {
				return err
			}
		}
		if err := records.PutBlockerMergeReads(ctx, tx, []record.BlockerMerge{{
			Issue: blocker, Seq: 4, ReadAt: now, Repo: "acme/widgets", Known: true,
		}}); err != nil {
			return err
		}
		if _, err := records.AcceptBlockerMerges(ctx, tx, child, 1, "merge", []string{grandchild}); err != nil {
			return err
		}
		owed, err := record.NewOutboxRow(member, record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleImplementer,
			Generation: 1, Phase: phase.Implementing, Task: "Implement the change.", NeedsSlot: true}, now)
		if err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, owed)
	}); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the tree of %s: %v", root, err)
	}

	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// scans is the count of scans of each user table that Postgres shows the transaction.
	scans := func(when string) map[string]int64 {
		t.Helper()
		rows, err := tx.Query(ctx, `select relname, seq_scan + coalesce(idx_scan, 0) from pg_stat_xact_user_tables`)
		if err != nil {
			t.Fatalf("read the scans of the transaction %s: %v", when, err)
		}
		counts := map[string]int64{}
		var table string
		var count int64
		if _, err := pgx.ForEachRow(rows, []any{&table, &count}, func() error {
			counts[table] = count
			return nil
		}); err != nil {
			t.Fatalf("read the scans of the transaction %s: %v", when, err)
		}
		return counts
	}
	before := scans("before the judgement")
	slots, err := records.Slots(ctx, tx)
	if err != nil {
		t.Fatalf("read the slots: %v", err)
	}
	judged, err := blockers.JudgeAdmissionUnder(ctx, tx, records, "LEGION", []record.DesignStep{record.DesignStepSpec},
		record.SlotRule{}, ghrepo.Renames{}, slots, 3, now)
	if err != nil {
		t.Fatalf("judge the admission: %v", err)
	}
	// Each conditional read of the judgement found the rows it reads, so each of them ran.
	facts := judged.Facts
	var unread []string
	for read, found := range map[string]bool{
		"the tree's lifecycle":            len(facts.Lifecycles) > 0,
		"the open gate":                   facts.Gates[root].Open(),
		"the owed start":                  len(facts.OwedRows) > 0,
		"the done parent":                 len(facts.Parents) > 0,
		"the done root":                   len(facts.Roots) > 0,
		"the child's open Dispatch child": len(facts.ChildWaits[child].Open) > 0,
		"the child's Dispatch row":        len(judged.Rows[child].Blockers) > 0,
		"the blocker's merge observation": judged.Rows[blocker].Merge != nil && judged.Rows[blocker].Merge.Seq == 4 &&
			judged.Rows[blocker].Merge.ReadAt.Equal(now),
		"the child's accepted merge": judged.Rows[child].Accepted[grandchild] == "merge",
	} {
		if !found {
			unread = append(unread, read)
		}
	}
	if len(unread) > 0 {
		slices.Sort(unread)
		t.Fatalf("the judgement did not read %s: the seed no longer makes every read of a judgement", strings.Join(unread, ", "))
	}
	if wait, waits := facts.ChildWaits[keptParent]; waits {
		t.Fatalf("admission holds %s on %+v, want it to select the earlier owner's plan that still has a run", keptParent, wait.Open)
	}

	var scanned []string
	for table, count := range scans("after the judgement") {
		if count > before[table] {
			scanned = append(scanned, table)
		}
	}
	slices.Sort(scanned)
	if !slices.Contains(scanned, "issues") {
		t.Fatalf("the transaction counts scans of %v and none of issues: Postgres counted none of the judgement's reads", scanned)
	}
	if !slices.Contains(scanned, "plan_roles") || !slices.Contains(scanned, "run_retros") {
		t.Fatalf("the transaction counted reads of %v, want plan_roles and run_retros from the kept-plan selection", scanned)
	}
	for _, table := range []string{"blocker_merge_reads", "blocker_merge_acceptances"} {
		if !slices.Contains(scanned, table) {
			t.Errorf("the transaction counts scans of %v and none of %s", scanned, table)
		}
	}
	var outside []string
	for _, table := range scanned {
		if !slices.Contains(record.JudgedTables, table) {
			outside = append(outside, table)
		}
	}
	if len(outside) > 0 {
		t.Fatalf("an admission judgement reads %v, which judgedTables does not hold: a write to one of them leaves the pass's last judgement in use (admit's finalJudgement); it read %v",
			outside, scanned)
	}
	// The premise of the list's step_starts: the judgement read the step role of the member at
	// step, which its record computes from that step's open run.
	if !slices.Contains(scanned, "step_starts") {
		t.Fatalf("the transaction counts scans of %v and none of step_starts: the judgement read no step role of %s, the member at step", scanned, stepping)
	}
	if stepped, err := records.Issue(ctx, tx, stepping); err != nil || stepped == nil || stepped.ObservedStepRole != "checker" {
		t.Fatalf("%s reads %+v, %v; want its step role checker, the role of its step's open run", stepping, stepped, err)
	}
	t.Logf("an admission judgement reads %v", scanned)
}
