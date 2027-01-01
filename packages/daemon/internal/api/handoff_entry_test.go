package api

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func giveLegacyHandoffLaunch(t *testing.T, h *harness, worker liveClaim, run record.Run) record.ReportLaunch {
	t.Helper()
	held := h.stored(worker.token)
	if run.Mark != record.RunOpen || run.Kept.ID == "" || run.Entry.Entry != held.ServingEntry(run.Role) ||
		run.Ref.Generation() != held.ServingRun() || held.Session != worker.session {
		t.Fatalf("the original run %+v is not served by %s in session %s", run, worker.token, worker.session)
	}
	launch := record.ReportLaunch{Issue: worker.issue, Run: run.Kept.ID, Launch: held.Generation,
		Claim: string(worker.token), Role: string(run.Role), Session: held.Session,
		BindingID: "c4d17402-3db1-4a93-87d8-f51027385642"}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, prepared, err := record.PrepareReportLaunch(ctx, tx, launch); err != nil || !prepared {
			return fmt.Errorf("prepare the original report launch: %t, %v", prepared, err)
		}
		if acknowledged, err := record.AcknowledgeReportLaunch(ctx, tx, launch); err != nil || !acknowledged {
			return fmt.Errorf("acknowledge the original report launch: %t, %v", acknowledged, err)
		}
		chosen, given, err := record.ChooseReportLaunch(ctx, tx, launch)
		if err != nil || !given || chosen.BindingID != launch.BindingID {
			return fmt.Errorf("give the original report launch: %+v, %t, %v", chosen, given, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return launch
}

func recaptureLegacyHandoff(t *testing.T, h *harness, launch record.ReportLaunch, handoffID string) {
	t.Helper()
	ctx := t.Context()
	before, err := store.ReadTaskWorkflowImport(ctx, h.store.Pool(), launch.Issue)
	if err != nil || before.ID != "" {
		t.Fatalf("before capture, import = %+v (%v), want no import", before, err)
	}
	// The API fixture uses the current schema. Fold its positional writes
	// back to the earlier shape, then let the migration capture them.
	back, err := migrations.WayBack(migrations.RetainedTaskHistory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.Pool().Exec(ctx, back); err != nil {
		t.Fatalf("restore the schema that the import captures: %v", err)
	}
	if _, err := h.store.Migrate(ctx); err != nil {
		t.Fatalf("capture the original run and its receipt: %v", err)
	}
	stage, err := store.ReadTaskWorkflowImport(ctx, h.store.Pool(), launch.Issue)
	if err != nil || stage.ID == "" {
		t.Fatalf("after capture, import = %+v (%v), want the original run", stage, err)
	}
	var source store.LegacyTaskSource
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		t.Fatal(err)
	}
	source, err = source.WithEndedReports(launch.Issue)
	if err != nil {
		t.Fatalf("read the positional writer's terminal report: %v", err)
	}
	var keptRun bool
	for _, run := range source.Runs {
		if run.ID(launch.Issue) == launch.Run && run.Claim == launch.Claim && run.Role == launch.Role {
			if run.State != "ended" || run.Record.Report != handoffID || run.Record.Session != launch.Session ||
				run.Record.Result != "passed" {
				t.Fatalf("run %s has no terminal report from the original launch: %+v", launch.Run, run)
			}
			keptRun = true
			break
		}
	}
	if !keptRun {
		t.Fatalf("capture lost run %s of %s", launch.Run, launch.Claim)
	}
	var keptReport bool
	for _, phase := range source.Phases {
		if phase.Handoff == handoffID && phase.Claim == launch.Claim && phase.Session == launch.Session &&
			phase.Role == launch.Role && phase.CompletedAt != nil {
			keptReport = true
			break
		}
	}
	if !keptReport {
		t.Fatalf("capture lost accepted report %s from %s in session %s", handoffID, launch.Claim, launch.Session)
	}
	bindings, err := store.ReadLegacyTaskBindings(ctx, h.store.Pool(), launch.Issue)
	if err != nil || len(bindings) != 1 || !bindings[0].Given || bindings[0].ID != launch.BindingID ||
		bindings[0].Run != launch.Run || bindings[0].Claim != launch.Claim ||
		bindings[0].Number != launch.Launch || bindings[0].Session != launch.Session {
		t.Fatalf("retained launch = %+v (%v), want the given launch %+v", bindings, err, launch)
	}
}

func newEntryHarness(t *testing.T) (*harness, *workflow.Engine, *factRecorder) {
	t.Helper()
	return newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()})
}

func applyEntryFact(t *testing.T, h *harness, engine *workflow.Engine, id string, fact intake.Fact) {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), h.store.Pool(), "test", id, fact, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %s (%T) = %+v, %v; want it taken", id, fact, result.Refusal, err)
	}
}

func roleEntry(t *testing.T, h *harness, issue string, role claim.Role) int64 {
	t.Helper()
	if role != claim.RoleArchitect {
		return entryRunOf(t, h, issue, role).Entry.Entry
	}
	var entry int64
	if err := h.store.Pool().QueryRow(context.Background(),
		"select entry from phases where issue = $1 and role = $2", issue, string(role)).Scan(&entry); err != nil {
		t.Fatalf("read the %s's entry on %s: %v", role, issue, err)
	}
	return entry
}

func assertIssuePhase(t *testing.T, h *harness, want phase.Phase) {
	t.Helper()
	var got phase.Phase
	if err := h.store.Pool().QueryRow(context.Background(), "select phase from issues where key = 'LEGION-208'").Scan(&got); err != nil {
		t.Fatalf("read the phase: %v", err)
	}
	if got != want {
		t.Fatalf("the issue is in %s, want %s", got, want)
	}
}

func seedEntry(t *testing.T, h *harness, issue string, role claim.Role, entry int64) {
	t.Helper()
	putEntry(t, h, issue, role, entry, false)
}

func putEntry(t *testing.T, h *harness, issue string, role claim.Role, entry int64, movedBack bool) {
	t.Helper()
	ctx := context.Background()
	task := ""
	if entry > 0 {
		task = "work this phase entry"
	}
	row := record.PhaseRow{Issue: issue, Role: role, Claim: claim.Token(string(role) + "-claim")}
	if role == claim.RoleArchitect {
		row.Entry, row.EntryTask = entry, task
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, row)
	}); err != nil {
		t.Fatalf("put the %s's row of %s on entry %d: %v", role, issue, entry, err)
	}
	if role != claim.RoleArchitect && entry > 0 {
		seedEntryRun(t, h, issue, role, record.RunEntry{Entry: entry, Task: task, MovedBack: movedBack})
	}
}

func queuedStart(t *testing.T, h *harness, issue string, role claim.Role) (int64, record.SuperviseRequest) {
	t.Helper()
	var id int64
	var payload []byte
	err := h.store.Pool().QueryRow(context.Background(), `select id, payload from outbox
		where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = $2
			and coalesce(payload->>'task', '') <> ''
		order by id desc limit 1`, issue, string(role)).Scan(&id, &payload)
	if err != nil {
		t.Fatalf("read the %s's queued start on %s: %v", role, issue, err)
	}
	var request record.SuperviseRequest
	if err := json.Unmarshal(payload, &request); err != nil {
		t.Fatalf("decode the %s's start: %v", role, err)
	}
	return id, request
}

func takeStart(t *testing.T, h *harness, token claim.Token, issue string, role claim.Role) int64 {
	t.Helper()
	row, start := queuedStart(t, h, issue, role)
	if start.Entry == 0 {
		t.Fatalf("the %s's start on %s is of no entry: %+v", role, issue, start)
	}
	takeTask(t, h, token, fmt.Sprintf("outbox:%d", row), start.Task, start.Entry, start.Generation)
	return start.Entry
}

func takeTask(t *testing.T, h *harness, token claim.Token, id, task string, entry int64, generation uint64) {
	t.Helper()
	queueTask(t, h, token, id, task, entry, generation)
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	if err := machine.Handle(context.Background(), supervise.StreamTurnStart{Claim: token, DeliveryID: id}); err != nil {
		t.Fatalf("start the turn of %s: %v", token, err)
	}
}

func queueTask(t *testing.T, h *harness, token claim.Token, id, task string, entry int64, generation uint64) {
	t.Helper()
	deliverPhaseTask(t, h, token, id, task, "", entry, generation)
}

func recordedCompletions(t *testing.T, h *harness, role claim.Role) int {
	t.Helper()
	var stored int
	if err := h.store.Pool().QueryRow(context.Background(),
		"select count(*) from processed_events where event_id like $1", "handoff:LEGION-208:%:"+string(role)+":%").Scan(&stored); err != nil {
		t.Fatalf("count the recorded %s completions: %v", role, err)
	}
	return stored
}

func wireStepStands(h *harness) {
	h.supervisor.deps.StepStands = func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
		stands := true
		err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			issue, err := records.Issue(ctx, tx, c.Issue)
			if err != nil || issue == nil {
				return err
			}
			generation := d.Generation
			switch {
			case generation == 0:
				generation = issue.Generation
			case generation != issue.Generation:
				stands = false
				return nil
			}
			stands, err = records.StepStands(ctx, tx, c.Issue, generation, c.Token, d.Phase, "")
			return err
		})
		return stands, err
	}
}

func deliverPhaseTask(t *testing.T, h *harness, token claim.Token, id, task string, p phase.Phase, entry int64, generation uint64) {
	t.Helper()
	ctx := context.Background()
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	if machine.Claim().State == supervise.StateWorking {
		if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
			t.Fatalf("end the turn of %s: %v", token, err)
		}
	}
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: token, Task: task, ID: id,
		Phase: p, Generation: generation, Entry: entry}); err != nil {
		t.Fatalf("deliver %s to %s: %v", id, token, err)
	}
}
