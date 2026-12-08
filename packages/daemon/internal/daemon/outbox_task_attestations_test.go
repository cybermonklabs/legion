package daemon

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestAttestingJoinUsesThePassedCommitNotAMovingBranch(t *testing.T) {
	t.Parallel()
	r := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "c", needs: []string{"a"}, stepType: stepplan.TypeReview})
	old := r.github.Commit(t, r.branch(t, "a"), map[string]string{"a.txt": "passed\n"}, "A's passed implementation")
	ctx := context.Background()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.MarkRunStarted(ctx, tx, taskBranchIssue.Key, 1, taskBranchIssue.Key, time.Now()); err != nil {
			return err
		}
		if err := r.records.MoveTask(ctx, tx, storedTaskID(t, tx, r.records, taskBranchIssue.Key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed); err != nil {
			return err
		}
		if err := r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "a", old); err != nil {
			return err
		}
		return r.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, "a", old, nil)
	}); err != nil {
		t.Fatal(err)
	}
	newer := r.github.Commit(t, r.branch(t, "a"), map[string]string{"not-passed.txt": "not in the read\n"}, "an unpassed later push")
	r.run(t, "c")
	joined := r.github.Head(t, r.branch(t, "c"))
	git := fixturegit.Isolated(t, t.TempDir())
	git.Run(r.github.Dir(), "git", "merge-base", "--is-ancestor", old, joined)
	if _, err := git.Try(r.github.Dir(), "git", "merge-base", "--is-ancestor", newer, joined); err == nil {
		t.Fatal("the attester joined the moving branch rather than the recorded passed SHA")
	}
	if c := r.task(t, "c"); c.JoinedHead != joined || c.JoinedInputs["a"] != old || c.StepWait != record.StepWaitNone {
		t.Fatalf("the trusted join snapshot was not persisted: %+v", c)
	}
}

func TestAnEarlyDependentWaitsUntilItsOwnHeadContainsItsInputsAttestationHead(t *testing.T) {
	t.Parallel()
	r := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "c", needs: []string{"a"}, stepType: stepplan.TypeReview},
		plannedTask{id: "d", needs: []string{"a"}}, plannedTask{id: "e", needs: []string{"c", "d"}, stepType: stepplan.TypeReview})
	git := fixturegit.Isolated(t, t.TempDir())
	a := r.github.Commit(t, r.branch(t, "a"), map[string]string{"a.txt": "implementation\n"}, "A")
	git.Run(r.github.Dir(), "git", "branch", r.branch(t, "c"), a)
	attested := r.github.Commit(t, r.branch(t, "c"), map[string]string{"review.txt": "the attester's commit\n"}, "A attested with C's work")
	git.Run(r.github.Dir(), "git", "branch", r.branch(t, "d"), a)
	d := r.github.Commit(t, r.branch(t, "d"), map[string]string{"d.txt": "the dependent's own work\n"}, "D started early")
	ctx := context.Background()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.MarkRunStarted(ctx, tx, taskBranchIssue.Key, 1, taskBranchIssue.Key, time.Now()); err != nil {
			return err
		}
		for _, task := range []struct {
			id, head string
			state    record.TaskState
		}{{"a", a, record.TaskDone}, {"c", attested, record.TaskDone}, {"d", d, record.TaskPassed}} {
			if err := r.records.MoveTask(ctx, tx, storedTaskID(t, tx, r.records, taskBranchIssue.Key, 1, task.id), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, task.state); err != nil {
				return err
			}
			if err := r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, task.id, task.head); err != nil {
				return err
			}
			var inputs map[string]string
			if task.id != "a" {
				inputs = map[string]string{"a": a, "work:a": a}
			}
			if err := r.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, task.id, task.head, inputs); err != nil {
				return err
			}
		}
		if err := r.records.HoldTask(ctx, tx, storedTaskID(t, tx, r.records, taskBranchIssue.Key, 1, "e"), record.HoldEscalated); err != nil {
			return err
		}
		for _, evidence := range []record.Attestation{
			{Task: "a", Attester: "c", SourceHead: a, ReadHead: attested},
			{Task: "a", Attester: "e", SourceHead: a, ReadHead: d},
			{Task: "d", Attester: "e", SourceHead: d, ReadHead: d},
		} {
			evidence.Issue, evidence.Generation, evidence.Position, evidence.Entry, evidence.Attempt, evidence.Verdict = taskBranchIssue.Key, 1, 1, 1, 1, "pass"
			if err := r.records.PutAttestation(ctx, tx, evidence); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	row, err := record.NewOutboxRow(taskBranchIssue.Key, record.TaskBranch{Generation: 1, Task: "d", Attempt: r.task(t, "d").JoinAttempt, ReadAttestations: true, AttestationPosition: 1}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	row.ID = 9001
	if err := r.runner.execute(ctx, row); err == nil {
		t.Fatal("D finished although its head lacks the head that attested A")
	}
	if task := r.task(t, "d"); task.State != record.TaskPassed {
		t.Fatalf("a pass at another head released D: %+v", task)
	}
	// Moving the branch is not a step pass. E's read still attests D at its old own-pass head.
	tree := git.Run(r.github.Dir(), "git", "merge-tree", "--write-tree", d, attested)
	merged := git.Run(r.github.Dir(), "git", "commit-tree", tree, "-p", d, "-p", attested, "-m", "include the attested input")
	git.Run(r.github.Dir(), "git", "update-ref", "refs/heads/"+r.branch(t, "d"), merged, d)
	control := os.Getenv("C1_ATTESTATION_HEAD_CONTROL")
	if control != "" && control != "promote-unpassed" {
		t.Fatalf("unknown C1_ATTESTATION_HEAD_CONTROL %q", control)
	}
	if control == "promote-unpassed" {
		// The old read-only result promoted joined_head without a new own-step pass.
		// Reproduce that state change, leaving passed_head and E's old evidence untouched.
		inputs := r.task(t, "d").JoinedInputs
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, "d", merged, inputs)
		}); err != nil {
			t.Fatal(err)
		}
	}
	err = r.runner.execute(ctx, row)
	task := r.task(t, "d")
	if task.State == record.TaskDone || task.JoinedHead != d || task.PassedHead != d {
		t.Fatalf("an unpassed branch head became done using old own-step or attester evidence: %+v", task)
	}
	if err == nil {
		t.Fatal("a moved but unpassed branch head did not hold finalization")
	}
	git.Run(r.github.Dir(), "git", "merge-base", "--is-ancestor", d, merged)
	git.Run(r.github.Dir(), "git", "merge-base", "--is-ancestor", attested, merged)
}
