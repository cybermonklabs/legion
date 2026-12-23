package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// branchClient reads the issue's repository as GitHub serves it now, using the existing
// Implement App's token for that owner, including when the issue predates a transfer.
func (r *outbox) branchClient(ctx context.Context, issue record.Issue) (githubrest.Client, error) {
	recorded, err := issue.Repository()
	if err != nil {
		return githubrest.Client{}, err
	}
	repo := r.repositories.serving(recorded)
	github, err := implementClient(ctx, r.tokens, r.githubAPI, repo)
	if err != nil {
		return githubrest.Client{}, fmt.Errorf("mint the implement App token for %s: %w", repo, err)
	}
	return github, nil
}

// readBranchTask finds the task whose ancestry the row can still read. An earlier generation,
// a lingering tree or a removed task has no work.
func (r *outbox) readBranchTask(ctx context.Context, row record.OutboxRow, generation uint64, id string) (record.Issue, *record.StoredPlan, record.PlanTask, error) {
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return record.Issue{}, nil, record.PlanTask{}, err
	}
	if generation != issue.Generation {
		return issue, nil, record.PlanTask{}, nil
	}
	root, err := r.root(ctx, issue)
	if err != nil || root != nil && root.Lingers() {
		return issue, nil, record.PlanTask{}, err
	}
	var stored *record.StoredPlan
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err = r.records.Plan(ctx, tx, issue.Key, generation)
		return err
	}); err != nil {
		return issue, nil, record.PlanTask{}, fmt.Errorf("read task %s of %s for outbox row %d: %w", id, issue.Key, row.ID, err)
	}
	task, ok := stored.TaskOf(id)
	if !ok {
		return issue, nil, record.PlanTask{}, nil
	}
	return issue, stored, task, nil
}

// inputsNotContained lists the missing input IDs and their commit IDs in task ID order.
func inputsNotContained(sources, contained map[string]string) string {
	var missing []string
	for _, id := range slices.Sorted(maps.Keys(sources)) {
		if _, ok := contained[id]; !ok {
			missing = append(missing, id+"="+sources[id])
		}
	}
	return strings.Join(missing, ", ")
}

// The recorded ancestry read proves the needing task's second fence. The outbox makes a GitHub
// outage or an input still at work a durable wait, without network calls under the project lock.
// An input
// still at work is a wait (wait.ErrWaiting), not a failure, and ends once that input passes. A head
// that lacks an input is a wait of the run that finds it, whose answer the engine keeps and acts on
// by its own rules; a retry of the row finds that read standing for the same inputs
// (record.ReadInputsKey) and finishes without acting. The read is of the task's joined head, the
// head of its last own pass, a commit that does not change: where the task's branch or pull
// request stands now does not fence it, and whether a pass at that head stands at the pull
// request's head is the workflow core's to read (its carriedTo).
func (r *outbox) readTaskAttestations(ctx context.Context, row record.OutboxRow, payload record.TaskAttestationRead) error {
	issue, stored, task, err := r.readBranchTask(ctx, row, payload.Generation, payload.Task)
	if err != nil || stored == nil {
		return err
	}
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
	github, err := r.branchClient(ctx, issue)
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
