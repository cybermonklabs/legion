package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A read-only task_branch operation proves the needing task's second ancestry fence. Keeping
// this operation in the outbox makes GitHub outages and an input still at work durable waits,
// without making network calls under the project barrier or resetting any agent's branch. An input
// still at work is a wait (wait.ErrWaiting), not a failure, and ends once that input passes. A head
// that lacks an input is a wait of the run that finds it, whose answer the engine keeps and acts on
// by its own rules; a retry of the row finds that read standing for the same inputs
// (record.ReadInputsKey), and its validator drops it. The validator (validateTaskAttestations)
// holds the read to the task and the run it serves, waits while an input is at work, and hands
// what its one transaction read of the run here.
func (r *outbox) readTaskAttestations(ctx context.Context, payload record.TaskBranch, validation taskBranchValidation) error {
	issue, stored, task := validation.issue, validation.stored, validation.task
	starts, mergedHead := validation.attestation.starts, validation.attestation.mergedHead
	inputs, _ := stored.ReadInputs(task.Task, validation.attestation.evidence)
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := r.branchClient(ctx, issue)
	if err != nil {
		return err
	}
	head := mergedHead
	if head == "" {
		head, err = ghbranch.Head(ctx, github, repo, task.BranchOf(issue.Key))
		if err != nil {
			return err
		}
	}
	if task.JoinedHead == "" || head != task.JoinedHead {
		return fmt.Errorf("task %s branch head %s has no last-step pass (last passed head %s)", task.Task, head, task.JoinedHead)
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
	if mergedHead == "" {
		now, err := ghbranch.Head(ctx, github, repo, task.BranchOf(issue.Key))
		if err != nil {
			return err
		}
		if now != head {
			return fmt.Errorf("task %s moved from %s to %s during its ancestry read", task.Task, head, now)
		}
	}
	snapshot, err := json.Marshal(inputs)
	if err != nil {
		return err
	}
	// The key names the run the read serves by its count of starts. A replay of one run's read is
	// one fact, and a later run of the same place is a new fact: an owner's acceptance raises no
	// entry, so a sign-off after a return at the same head would otherwise repeat the first key.
	// Its prefix is one no release before this one wrote: such a release kept a read's answer under
	// task-attestations: as an addition to the inputs a pass carried, the upgrade drops the marker
	// that answer wrote, and the same read asked again must be applied, not dropped as a duplicate.
	// It names the digest of the task's last read too, the one this read replaces, so inputs that
	// change and change back at one head are read again rather than dropped as the first read's duplicate.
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
