package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func roleClaim(t *testing.T, key string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken(testProject, key, role)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func claimInTurn(t *testing.T, h *harness, key string, role claim.Role, token claim.Token, at phase.Phase, entry int64) liveClaim {
	t.Helper()
	token, boot := h.launchAs(key, key, role, token)
	session := "ses_late_" + string(role) + "_" + key
	c := liveClaim{h: h, token: token, session: session, secret: h.registered(boot, session).Secret, tree: key, issue: key}
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	if err := machine.Handle(context.Background(), supervise.RequestReady{Claim: token, Generation: machine.Claim().Generation, Session: machine.Claim().Session}); err != nil {
		t.Fatalf("ready %s: %v", token, err)
	}
	c.worksTask(t, supervise.RequestDeliver{ID: "outbox:late:" + string(token), Task: "the task of entry", Generation: 1, Phase: at, Entry: entry, Role: role})
	return c
}

func commitSeed(t *testing.T, h *harness, key string, put func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.Transact(context.Background(), h.store.Pool(), put); err != nil {
		t.Fatalf("seed %s: %v", key, err)
	}
}

func seedPlan(t *testing.T, h *harness, key string, tasks []record.PlanTask, steps []record.PlanStep) {
	t.Helper()
	for i := range tasks {
		tasks[i].Issue, tasks[i].Generation, tasks[i].PlanVersion = key, 1, 1
	}
	for i := range steps {
		steps[i].Issue, steps[i].Generation = key, 1
	}
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	commitSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPlan(ctx, tx, v, tasks, steps)
	})
}

func endSeededRuns(ctx context.Context, tx pgx.Tx, key string) error {
	records := record.NewStore()
	open, err := records.OpenRuns(ctx, tx, []string{key})
	if err != nil {
		return err
	}
	for _, run := range open {
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return err
		}
	}
	return nil
}

func startStepRun(ctx context.Context, t *testing.T, tx pgx.Tx, key, task string, position int, token claim.Token, entry int64, at time.Time, open bool) error {
	records := record.NewStore()
	place := record.TaskPlace{Kind: record.PlaceStep, Position: position}
	var given record.RunEntry
	if entry != 0 {
		given = record.RunEntry{Entry: entry, Task: "Work " + task + "."}
	}
	run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, task), place, record.RunStart{Claim: token, StartedAt: at, Entry: given,
		Record: func(record.StepRef) record.StepRecord {
			return record.StepRecord{Task: task, Step: position, Kind: place.Kind, Agent: string(token), Generation: 1, StartedAt: &at}
		}})
	if err != nil || open {
		return err
	}
	_, _, err = records.EndRun(ctx, tx, run.Ref, "")
	return err
}
