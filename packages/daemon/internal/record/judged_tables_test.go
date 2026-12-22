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
//   - a member whose parent is done;
//   - a member of a tree whose root is done;
//   - a member at a step of a role the deployment defines, with that step's open run, whose
//     record computes its step role from the step-run rows (stepRoleSQL), so the judgement's
//     read of it reads step_starts.
//
// The test reads the slots and judges the admission as a pass does (blockers.JudgeAdmission), in a
// new transaction. Then it reads in that same transaction each user table that Postgres counts a
// scan of (pg_stat_xact_user_tables), and fails with the name of each scanned table that is not on
// the list. It reads those counts at the start of the transaction too, and takes as scanned only
// the tables whose count rose: Postgres shows there a backend's counts of earlier transactions it
// has not flushed yet, and the pool gives the judgement the backend the seed ran on, so the seed's
// own reads would else read as the judgement's.
func TestAnAdmissionJudgementReadsOnlyTheJudgedTables(t *testing.T) {
	ctx := context.Background()
	st := testpg.CloneStore(t, "legion_record_test")
	records := record.NewStore()
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	const (
		root, child, grandchild, blocker = "LEGION-1", "LEGION-2", "LEGION-3", "LEGION-9"
		member, doneParent               = "LEGION-4", "LEGION-5"
		stepping                         = "LEGION-6"
		doneRoot, doneRootMember         = "LEGION-10", "LEGION-11"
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
			{Key: blocker, Project: "LEGION", Seq: 4, Status: record.Carry("in_progress"), Parent: record.Carry(""),
				Blockers: record.Carry[[]string](nil)},
		} {
			if err := records.PutDispatchIssue(ctx, tx, mirrored); err != nil {
				return err
			}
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
	judged, err := blockers.JudgeAdmission(ctx, tx, records, "LEGION", []record.DesignStep{record.DesignStepSpec}, slots, 3, now)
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
		"the child's open Dispatch child": len(facts.ChildWaits) > 0,
		"the child's Dispatch row":        len(judged.Rows[child].Blockers) > 0,
	} {
		if !found {
			unread = append(unread, read)
		}
	}
	if len(unread) > 0 {
		slices.Sort(unread)
		t.Fatalf("the judgement did not read %s: the seed no longer makes every read of a judgement", strings.Join(unread, ", "))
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

func TestWorkflowRootReadsExcludeOnlyTheMovedFormerRoot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_record_test")
	records := record.NewStore()
	const former, receiver, kept = "LEGION-21", "LEGION-22", "LEGION-23"
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, key := range []string{former, receiver, kept} {
			issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", Rank: key, HandedOver: true,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
			if key == former {
				issue.Parent = new(receiver)
			}
			seedAt(t, tx, issue, issue.Phase)
			if err := records.PutGate(ctx, tx, record.DesignGate{Issue: key, Step: record.DesignStepSpec,
				ArtifactID: "artifact-" + key, LatestVersion: 1, ApprovedVersion: new(1)}); err != nil {
				return err
			}
		}
		for _, key := range []string{former, kept} {
			if err := records.PutIssueManager(ctx, tx, key, record.Manager{Tree: receiver, ManagedAway: key == former,
				Operation: "53d3c7f4-fce4-45e6-8e68-9700f4aeb03d"}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the roots and their management rows: %v", err)
	}
	for _, key := range []string{former, receiver, kept} {
		if _, err := st.OpenTreeLifecycle(ctx, "legion", key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the physical lifecycle of %s: %v", key, err)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		issues, err := records.Issues(ctx, tx)
		must(t, err)
		steps := []record.DesignStep{record.DesignStepSpec}
		facts, err := record.ReadLineFacts(ctx, tx, records, "LEGION", issues, steps)
		must(t, err)
		if len(facts.Lifecycles) != 2 || len(facts.Gates) != 2 {
			t.Errorf("bulk facts have %d lifecycles and %d gates, want two of each: the receiving root and the kept-parent root",
				len(facts.Lifecycles), len(facts.Gates))
		}
		for _, issue := range issues {
			want := issue.Key != former
			if _, found := facts.Lifecycles[issue.Key]; found != want || facts.Gates[issue.Key].Open() != want {
				t.Errorf("bulk facts of %s: lifecycle found %t, gate open %t; want both %t", issue.Key, found, facts.Gates[issue.Key].Open(), want)
			}
			runs, err := record.TreeRunning(ctx, records, tx, issue, steps)
			must(t, err)
			if runs != want {
				t.Errorf("TreeRunning(%s) = %t, want %t", issue.Key, runs, want)
			}
		}
		physical, found, err := records.TreeLifecycle(ctx, tx, "legion", former)
		must(t, err)
		if !found || !physical.OpenUnderWorkflow() {
			t.Fatalf("the former root's physical lifetime = %+v (found %t), want an open lifetime the workflow classification does not use", physical, found)
		}
	})
}
