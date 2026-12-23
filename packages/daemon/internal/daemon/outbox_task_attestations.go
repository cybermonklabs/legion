package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (r *outbox) readTaskAttestations(ctx context.Context, payload record.TaskBranch, issue record.Issue, stored *record.StoredPlan, task record.PlanTask) error {
	if !stored.TaskAttestations || task.JoinAttempt != payload.Attempt ||
		!(task.State == record.TaskPassed || task.State == record.TaskRunning && task.StepWait == record.StepWaitAttestation) {
		return nil
	}
	if _, ready := stored.JoinInputs(task.Task); !ready {
		return wait.Errorf("read attestation ancestry of task %s: an input is running", task.Task)
	}
	var evidence []record.Attestation
	var current bool
	var starts int64
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := r.records.LatestRun(ctx, tx, issue.Key, task.Place.StepPlace(task.Task))
		if err != nil {
			return err
		}
		current = found && task.ReadsRun(run, payload.AttestationPosition, payload.AttestationEntry)
		if !current {
			r.log.Info("outbox task attestation read serves a stale run; finished without acting", "issue", issue.Key,
				"task", task.Task, "found", found, "run_entry", run.Entry.Entry, "payload_entry", payload.AttestationEntry,
				"position", task.Place.Position, "payload_position", payload.AttestationPosition)
			return nil
		}
		starts = run.Ref.Starts()
		evidence, err = r.records.Attestations(ctx, tx, issue.Key, issue.Generation)
		return err
	}); err != nil {
		return err
	}
	if !current {
		return nil
	}
	if stored.ReadStands(task, evidence) {
		return nil
	}
	inputs, _ := stored.ReadInputs(task.Task, evidence)
	if task.JoinedHead == "" {
		return fmt.Errorf("task %s has no last-step pass whose head to read", task.Task)
	}
	head := task.JoinedHead
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, _, err := r.branchClient(ctx, issue)
	if err != nil {
		return err
	}
	covered := make(map[string]string, len(inputs)+1)
	for id, source := range inputs {
		if source == head {
			covered[id] = source
			continue
		}
		comparison, err := github.Compare(ctx, source, head)
		if err != nil {
			return fmt.Errorf("compare attested input %s at %s with task %s head %s: %w", id, source, task.Task, head, err)
		}
		switch comparison.Status {
		case "ahead", "identical":
			covered[id] = source
		case "behind", "diverged":
		default:
			return fmt.Errorf("compare attested input %s: unknown GitHub status %q", id, comparison.Status)
		}
	}
	covered[record.HeadReadKey(task.Task)] = head
	snapshot, err := json.Marshal(inputs)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("task-head-read:%s:%d:%s:%d:%d:%d:%d:%s:%x:%s", issue.Key, issue.Generation, task.Task, task.JoinAttempt, task.Place.Position,
		payload.AttestationEntry, starts, head, sha256.Sum256(snapshot), task.JoinedInputs[record.ReadInputsKey(task.Task)])
	result, err := intake.ApplyFact(ctx, r.pool, "outbox", key, intake.TaskJoined{Issue: issue.Key, Generation: issue.Generation,
		Task: task.Task, Branch: task.BranchOf(issue.Key), Needs: task.Needs, Attempt: task.JoinAttempt,
		Head: head, Inputs: covered, SourceHeads: inputs, ReadAttestations: true,
		AttestationPosition: task.Place.Position, AttestationEntry: payload.AttestationEntry}, r.handlers...)
	if err != nil {
		return err
	}
	if result.Refusal != nil {
		return fmt.Errorf("the ancestry result of task %s was refused: %s", task.Task, result.Refusal.Message)
	}
	if len(covered) != len(inputs)+1 {
		return wait.Errorf("task %s head %s does not contain every input it needs; the engine keeps this answer: inputs not contained: %s",
			task.Task, head, inputsNotContained(inputs, covered))
	}
	return nil
}
