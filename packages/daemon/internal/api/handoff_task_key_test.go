package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

type taskStanding struct {
	task  string
	state record.TaskState
	place int
	pass  int
}

func seedTaskPlan(t *testing.T, h *harness, key string, s taskStanding) {
	t.Helper()
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	tasks := []record.PlanTask{{Issue: key, Generation: 1, Task: s.task, PlanVersion: 1, BlockText: "Task " + s.task + ".", State: record.TaskWaiting}}
	steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
		{Issue: key, Generation: 1, Task: s.task, Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: 1, Task: s.task, Position: 2, Role: "tester", Type: "testing"}})
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		if s.place > 0 {
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, s.task), record.TaskPlace{Kind: record.PlaceStep, Position: s.place}, record.TaskRunning); err != nil {
				return err
			}
		}
		if s.state == record.TaskStopped {
			if err := records.StopTask(ctx, tx, storedTaskID(t, tx, records, key, 1, s.task), "task "+s.task+" of "+key+" was stopped by its owner"); err != nil {
				return err
			}
		}
		return records.PutReturnCounts(ctx, tx, key, 1, s.task, record.ReturnCounts{Pass: s.pass})
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
}
