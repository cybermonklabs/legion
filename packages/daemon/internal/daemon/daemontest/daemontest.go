// Package daemontest seeds the record for a test above the workflow: it takes an issue to a named
// place (Place) by the moves the daemon makes to reach it, and then writes the issue where its rows
// put it through the workflow's one writer, so a test never names a phase or writes a row the
// daemon would not. A test below the workflow, which cannot import it, seeds with recordtest.
package daemontest

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Place is a place SeedTo takes an issue to: Admitted, a step of a task running (StepRunning) and
// a task at its owner's acceptance (OwnerAcceptance).
type Place struct {
	task     string
	position int
	owner    bool
}

// Admitted is an issue admitted: its plan's tasks waiting at no act, or no plan rows.
var Admitted = Place{}

// StepRunning is task running at its step at position, with that step's run open.
func StepRunning(task string, position int) Place {
	return Place{task: task, position: position}
}

// OwnerAcceptance is task running at its owner's acceptance, the step of its line the owner works
// (plan.Agent.Owner, the step of role acceptance), with that step's run open under the claim of the
// issue's architect.
func OwnerAcceptance(task string) Place {
	return Place{task: task, owner: true}
}

// String names where p takes an issue.
func (p Place) String() string {
	switch {
	case p.task == "":
		return "admitted"
	case p.owner:
		return "task " + p.task + " at its owner's acceptance"
	}
	return fmt.Sprintf("task %s running at step %d", p.task, p.position)
}

// SeedTo takes issue to where, in a transaction of its own on pool, through records (SeedToIn), and
// answers the issue as the store reads it back, failing t where the seed is refused.
func SeedTo(t testing.TB, pool store.TxPool, records record.Store, issue record.Issue, where Place) record.Issue {
	t.Helper()
	var seeded record.Issue
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		seeded, err = SeedToIn(ctx, tx, records, issue, where)
		return err
	}); err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, where, err)
	}
	return seeded
}

// SeedToIn takes issue to where in tx, through records: admitted as admission records it (SeedAt),
// and otherwise the task of the plan the test wrote first at the issue's generation, or of the
// default plan its first step writes where it wrote none (SeedAt at planning), put at its place as
// the moves of its walk leave it (recordtest.SeedTaskAt), and the issue then written where the one
// function of where an issue stands puts it, by the workflow's one writer
// (workflow.Engine.WriteIssue): the test never names the phase, which the rows give.
func SeedToIn(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, where Place) (record.Issue, error) {
	if where.task == "" {
		return SeedAt(ctx, tx, records, issue, phase.Admitted)
	}
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return record.Issue{}, err
	}
	if stored == nil {
		if _, err := SeedAt(ctx, tx, records, issue, phase.Planning); err != nil {
			return record.Issue{}, err
		}
		if stored, err = records.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return record.Issue{}, err
		}
	}
	place := record.TaskPlace{Kind: record.PlaceStep, Position: where.position}
	if where.owner {
		if place, err = ownerAcceptancePlace(stored, where.task); err != nil {
			return record.Issue{}, err
		}
	}
	if err := recordtest.SeedTaskAt(ctx, tx, records, issue, where.task, place); err != nil {
		return record.Issue{}, err
	}
	if err := engineOf(records, issue).WriteIssue(ctx, tx, issue); err != nil {
		return record.Issue{}, err
	}
	return readBack(ctx, tx, records, issue.Key)
}

// SeedAt seeds issue standing at at in tx, through records (recordtest.SeedAt: a store scoped to a
// project, or one that marks the live records on commit, as well as the record's own), and holds
// the workflow's one writer to it (WriteAsSeeded).
func SeedAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase) (record.Issue, error) {
	seeded, err := recordtest.SeedAt(ctx, tx, records, issue, at)
	if err != nil {
		return record.Issue{}, err
	}
	return seeded, WriteAsSeeded(ctx, tx, records, seeded)
}

// WriteAsSeeded writes seeded again through the workflow's one writer (workflow.Engine.WriteIssue),
// which writes the copy of its phase and its hold where the one function of where an issue stands
// puts it (record.Store.PutStanding), and refuses a seed that function puts at another phase or
// hold than the seed wrote: a state the workflow cannot write is no state a test seeds.
func WriteAsSeeded(ctx context.Context, tx pgx.Tx, records record.Store, seeded record.Issue) error {
	if err := engineOf(records, seeded).WriteIssue(ctx, tx, seeded); err != nil {
		return err
	}
	written, err := readBack(ctx, tx, records, seeded.Key)
	if err != nil {
		return err
	}
	held := (written.Hold == nil) == (seeded.Hold == nil) &&
		(written.Hold == nil || written.Hold.From == seeded.Hold.From && written.Hold.Reason == seeded.Hold.Reason)
	if written.Phase != seeded.Phase || !held {
		return fmt.Errorf("seed %s: its rows put it at %s with hold %+v, not at %s with hold %+v",
			seeded.Key, written.Phase, written.Hold, seeded.Phase, seeded.Hold)
	}
	return nil
}

// WriteIssue writes issue in tx, through records, where its rows and its own states put it, by the
// workflow's one writer (workflow.Engine.WriteIssue), whatever the copy of its phase names: the
// write of a test that moved the issue's tasks, or carried its plan, with the store's own moves.
func WriteIssue(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	return engineOf(records, issue).WriteIssue(ctx, tx, issue)
}

// engineOf is the workflow of issue's project over records, logging nowhere: the one writer of an
// issue a seed writes through.
func engineOf(records record.Store, issue record.Issue) *workflow.Engine {
	return workflow.New(records, workflow.Config{Project: issue.Project}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// readBack is the issue keyed key as records reads it in tx.
func readBack(ctx context.Context, tx pgx.Tx, records record.Store, key string) (record.Issue, error) {
	written, err := records.Issue(ctx, tx, key)
	if err != nil || written == nil {
		return record.Issue{}, fmt.Errorf("read %s after its seed: %v (recorded %t)", key, err, written != nil)
	}
	return *written, nil
}

// ownerAcceptancePlace is the place of the step of task that its owner works in stored, the step of
// role acceptance, or why task has none.
func ownerAcceptancePlace(stored *record.StoredPlan, task string) (record.TaskPlace, error) {
	for _, step := range stored.Steps[task] {
		if (plan.Agent{Key: step.AgentKey}).Owner() {
			return record.TaskPlace{Kind: record.PlaceStep, Position: step.Position}, nil
		}
	}
	return record.TaskPlace{}, fmt.Errorf("task %s has no step its owner works", task)
}
