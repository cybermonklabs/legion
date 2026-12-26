package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func seedEntryRun(t *testing.T, pool store.TxPool, issue string, role claim.Role, entry record.RunEntry, raisedAt time.Time) record.Run {
	t.Helper()
	var run record.Run
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, err = recordtest.SeedEntry(ctx, tx, record.NewStore(), issue, role, entry, raisedAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return run
}

func roleEntryRun(t *testing.T, pool store.TxPool, issue string, role claim.Role) record.Run {
	t.Helper()
	var run record.Run
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		runs, err := record.NewStore().EntryRuns(ctx, tx, []string{issue})
		run, _ = record.RoleEntryRun(runs, issue, role)
		return err
	}); err != nil {
		t.Fatalf("read the entry runs of %s: %v", issue, err)
	}
	return run
}

func restartRun(ctx context.Context, tx pgx.Tx, records record.Store, run record.Run, token claim.Token, entry record.RunEntry, at time.Time) (record.Run, error) {
	if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
		return record.Run{}, err
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return records.StartRun(ctx, tx, run.Ref.Task(), run.Ref.Place().TaskPlace(),
		record.RunStart{Claim: token, StartedAt: at, Entry: entry, Record: func(ref record.StepRef) record.StepRecord {
			kept := run.Kept
			kept.ID = workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts())
			kept.Agent, kept.StartedAt = string(token), &at
			return kept
		}})
}

func roleRowNowTx(ctx context.Context, tx pgx.Tx, records record.Store, issue string, role claim.Role) (record.PhaseRow, []record.Run, error) {
	rows, err := records.Phases(ctx, tx, issue)
	if err != nil {
		return record.PhaseRow{}, nil, err
	}
	runs, err := records.EntryRuns(ctx, tx, []string{issue})
	if err != nil {
		return record.PhaseRow{}, nil, err
	}
	return recordtest.RowNow(rows, runs, issue, role), runs, nil
}

func seedRunningPlan(ctx context.Context, tx pgx.Tx, records record.Store, version record.PlanVersion,
	tasks []record.PlanTask, steps []record.PlanStep, entries map[string]record.RunEntry, workers map[string]claim.Token,
) error {
	open, err := records.OpenRuns(ctx, tx, []string{version.Issue})
	if err != nil {
		return err
	}
	for _, run := range open {
		if run.Ref.Generation() == version.Generation {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
	}
	if err := records.DeletePlan(ctx, tx, version.Issue, version.Generation); err != nil {
		return err
	}
	if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
		return err
	}
	stored, err := records.Plan(ctx, tx, version.Issue, version.Generation)
	if err != nil {
		return err
	}
	project, err := claim.ProjectToken(claim.ProjectOfKey(version.Issue))
	if err != nil {
		return err
	}
	for _, task := range stored.Tasks {
		if !task.State.RunningOrHeld() {
			continue
		}
		if _, err := records.AssignTaskBranch(ctx, tx, task.ID); err != nil {
			return err
		}
		step, _ := record.StepOfPlace(stored.Steps[task.Task], task.Place)
		role := record.PlaceRoleAt(stored.Steps[task.Task], task.Place)
		token := workers[task.Task]
		if token == "" {
			if token, err = record.StepRunClaim(project, task.Issue, role, step, true); err != nil {
				return err
			}
		}
		started := time.Now().UTC()
		if _, err := records.StartRun(ctx, tx, task.ID, task.Place,
			record.RunStart{Claim: token, StartedAt: started, Entry: entries[task.Task],
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(task.Issue, task.Generation, ref.Place(), ref.Starts()),
						Task: task.Task, Step: task.Place.Position, Kind: task.Place.Kind, Role: string(role), Type: string(step.Type),
						Agent: string(token), Generation: task.Generation, StartedAt: &started}
				}}); err != nil {
			return err
		}
	}
	return nil
}

type reportBackfillDispatch struct {
	outboxDispatch
	dispatch.RunReports
	writes       []stepPut
	binding      report.Binding
	run          string
	writesAtBind int
}

func (d *reportBackfillDispatch) PutStep(_ context.Context, issue, id string, write dispatch.StepWrite) error {
	d.writes = append(d.writes, stepPut{Issue: issue, ID: id, Write: write})
	return nil
}

func (d *reportBackfillDispatch) BindReportLaunch(_ context.Context, _, run string, _ uint64, binding report.Binding) error {
	d.run, d.binding = run, binding
	d.writesAtBind = len(d.writes)
	return nil
}

func TestABindBackfillsTheEndedDurableStartBeforeTheReplacement(t *testing.T) {
	t.Parallel()
	rig := newFreshSessionRig(t, &switchStore{})
	c := rig.machine.Claim()
	if !c.Launched() || c.Session == "" {
		t.Fatalf("the fixture's worker is not bound to a live launch: %+v", c)
	}
	entry := record.RunEntry{Entry: 3, Task: phaseTask}
	previous := seedEntryRun(t, rig.pool, rig.issue.Key, claim.RoleImplementer, entry, time.Time{})
	if previous.Kept.StartedAt == nil {
		t.Fatal("the earlier durable run has no start to backfill")
	}
	var next record.Run
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		next, err = restartRun(ctx, tx, rig.records, previous, c.Token, entry, *previous.Kept.StartedAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if previous.Ref.Place() != next.Ref.Place() || previous.Ref.Starts()+1 != next.Ref.Starts() || previous.Kept.ID == next.Kept.ID {
		t.Fatalf("setup did not create successive durable starts in the same slot: %+v, %+v", previous, next)
	}
	type projection struct {
		ID      string
		Ordinal int64
	}
	want, err := store.ReadOnly(t.Context(), rig.pool, "read the test's durable start population", func(ctx context.Context, tx pgx.Tx) ([]projection, error) {
		rows, err := tx.Query(ctx, `select record->>'id', starts from step_starts
			where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5
			  and started_at is not null order by starts`,
			next.Ref.Issue(), int64(next.Ref.Generation()), next.Ref.Task().String(), next.Ref.Kind(), next.Ref.Position())
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[projection])
	})
	if err != nil || len(want) < 2 || want[len(want)-2] != (projection{previous.Kept.ID, previous.Ref.Starts()}) ||
		want[len(want)-1] != (projection{next.Kept.ID, next.Ref.Starts()}) {
		t.Fatalf("the fixture did not enumerate its two explicit durable starts: %+v, error %v", want, err)
	}
	client := &reportBackfillDispatch{}
	w := &workflowRuntime{pool: rig.pool, records: rig.records, dispatch: client, log: quietLogger()}
	if err := w.registerReportLaunch(t.Context(), client, c, next); err != nil {
		t.Fatal(err)
	}
	if client.writesAtBind != len(want) || len(client.writes) != len(want) {
		t.Fatalf("the bind's earlier writes were %+v; want all %d durable starts", client.writes, len(want))
	}
	for i, start := range want {
		if got := client.writes[i]; got.ID != start.ID || got.Write.StartOrdinal != start.Ordinal {
			t.Fatalf("projected start %d was %s at %d, want %s at %d", i, got.ID, got.Write.StartOrdinal, start.ID, start.Ordinal)
		}
	}
	if client.run != next.Kept.ID || client.binding.Start != next.Ref.Starts() {
		t.Fatalf("bound %q at %d, want %q at %d", client.run, client.binding.Start, next.Kept.ID, next.Ref.Starts())
	}
}
