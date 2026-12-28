package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The released writer opens a step's run and queues its start when the plan reaches the step. When the step's
// claim is suspended by its operator or its controller, the start waits in the outbox and never reaches the claim:
// the claim keeps its session, serves no entry and has no delivery. The import must carry that run with no launch
// of its own, so that the saved start, handed over once, makes its one launch after the resume.
func TestTaskWorkflowImportCarriesASavedStartToItsOneLaunch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := testpg.OpenStore(ctx, testpg.Clone(t, "legion_saved_start"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	const issue, worker, session = "LEGION-313", "legion-legion-legion-313-implementer", "a4a3cf1e3362a5a6"
	if _, err := st.Pool().Exec(ctx, `insert into issues (key,tree,project,title,phase,generation,status,rank,last_dispatch_seq)
		values ($1,$1,'LEGION','Change the widget','implementing',1,'in_progress','A',1)`, issue); err != nil {
		t.Fatal(err)
	}
	back, err := migrations.WayBack(migrations.RetainedTaskHistory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, back); err != nil {
		t.Fatal(err)
	}
	started := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	start := record.SuperviseRequest{Op: "start", Tree: issue, Role: "implementer", Task: "Continue Change the widget. Issue: LEGION-313.",
		Agent: "step:1:a", Generation: 1, Phase: "implementing", Entry: 1, PlanTask: "a", NeedsSlot: true, OwedEffect: 1,
		Obligation: &record.ObligationRef{Kind: "step", Subject: issue + "/a/1/implementer/1", Episode: 1}, ObligationGeneration: 1,
		MinPluginContract: 408}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: issue, Generation: 1, Source: record.PlanSourceDefault, GivenAt: started}
		task := record.PlanTask{Issue: issue, Generation: 1, Task: "a", State: record.TaskRunning,
			Branch: "legion/LEGION-313", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, BlockText: "Change the widget."}
		implement := record.PlanStep{Issue: issue, Generation: 1, Task: task.Task, Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"}
		test := record.PlanStep{Issue: issue, Generation: 1, Task: task.Task, Position: 2, Role: "tester", Type: "testing", Agent: "tester"}
		if err := putLegacyPlan(ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{implement, test}); err != nil {
			return err
		}
		if err := putLegacyStepRun(ctx, tx, version, task.Branch, legacyStepRun{Step: implement, Claim: worker,
			Entry: record.RunEntry{Entry: 1}, StartedAt: started, Starts: 1, Mark: record.RunOpen}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into claims (token,project,tree,issue,role,generation,session,session_file,state,
			launch_failures,prompt_failures,prompt_retires,uncertain_streak,serving_generation,served_entry,given_entry)
			values ($1,'legion',$2,$2,'implementer',1,$3,'','queued',0,0,0,0,0,0,0)`, worker, issue, session); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('supervise', $1, $2, 9, now(), 'held by the claim''s suspension')`, issue, start)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	stage, err := store.ReadTaskWorkflowImport(ctx, st.Pool(), issue)
	if err != nil || stage.ID == "" || stage.Imported {
		t.Fatalf("read the captured import: %+v, %v", stage, err)
	}
	var source legacyTaskWorkflow
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		t.Fatal(err)
	}
	var run string
	for _, r := range source.Runs {
		run = r.ID(issue)
	}
	bindings, err := store.ReadLegacyTaskBindings(ctx, st.Pool(), issue)
	if err != nil {
		t.Fatal(err)
	}
	live, err := source.LiveTaskLaunches(issue, stage.Generation, bindings)
	if err != nil {
		t.Fatalf("the import refused a saved start the released writer still owes: %v", err)
	}
	if len(live) != 0 {
		t.Fatalf("the import bound the saved start to the captured session before it ran: %+v", live)
	}
	team, err := store.ReserveImportedTaskTeam(ctx, st.Pool(), issue)
	if err != nil {
		t.Fatal(err)
	}
	input, err := convertTaskWorkflow(issue, stage, team, source, bindings)
	if err != nil {
		t.Fatalf("the import refused a saved start the released writer still owes: %v", err)
	}
	attempt := findImportAttempt(input.Attempts, run)
	if len(input.Attempts) != 1 || attempt == nil || !attempt.Current || len(attempt.Launches) != 0 || attempt.Report != nil {
		t.Fatalf("the saved run must be one current attempt with no launch of its own: %+v", input.Attempts)
	}
	processes := source.processes(issue, input)
	if len(processes) != 0 {
		t.Fatalf("the import bound a process to a start that never ran: %+v", processes)
	}
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if stage.Payload, err = store.KeepTaskWorkflowImport(ctx, st.Pool(), issue, stage, body); err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Appendf(nil, `{"import_id":%q,"plan_id":%q}`, stage.ID, input.Plan.ID)
	if err := store.CompleteTaskWorkflowImport(ctx, st.Pool(), issue, stage.ID, receipt, processes); err != nil {
		t.Fatal(err)
	}
	var row record.OutboxRow
	if err := st.Pool().QueryRow(ctx, `select id, issue, payload from outbox where issue = $1 and kind = 'supervise'`, issue).
		Scan(&row.ID, &row.Issue, &row.Payload); err != nil {
		t.Fatal(err)
	}
	var kept record.SuperviseRequest
	if err := json.Unmarshal(row.Payload, &kept); err != nil {
		t.Fatal(err)
	}
	var reads, owed int
	r := &outbox{pool: st.Pool(), coreNow: time.Now,
		readAffectedIssue: func(context.Context, string) error { reads++; return nil },
		owedDelivered: func(_ context.Context, _ string, id core.EffectID, _ time.Time) error {
			if id == core.EffectID(start.OwedEffect) {
				owed++
			}
			return nil
		}}
	handed, err := r.handOffImportedWorkerStart(ctx, row, kept)
	if err != nil || !handed || reads != 1 || owed != 1 {
		t.Fatalf("the saved start was not handed to the imported run once: handed %t, %v, %d reads, %d owed effects", handed, err, reads, owed)
	}
}

func TestTaskWorkflowImportStillRefusesASavedStartItCannotMatch(t *testing.T) {
	t.Parallel()
	const issue, run, worker = "LEGION-313", "5fa19d2f-c094-55f5-b76e-b01e36cdec34", "legion-legion-legion-313-implementer"
	const start = `{"kind":"supervise","issue":"LEGION-313","payload":{"op":"start","role":"implementer","task":"Continue.",` +
		`"planTask":"a","phase":"implementing","generation":1,"entry":%d%s}}`
	for _, tc := range []struct {
		name, role, outbox, deliveries string
		refused                        bool
	}{
		{"no saved start", "implementer", `[]`, `[]`, true},
		{"a saved start of another entry", "implementer", `[` + fmt.Sprintf(start, 2, "") + `]`, `[]`, true},
		{"a saved start the outbox runs itself", "implementer", `[` + fmt.Sprintf(start, 1, `,"resumeTask":true`) + `]`, `[]`, true},
		{"two saved starts of the run", "implementer", `[` + fmt.Sprintf(start, 1, "") + `,` + fmt.Sprintf(start, 1, "") + `]`, `[]`, true},
		{"a saved start of another claim", "implementer", `[` + fmt.Sprintf(start, 1, `,"claim":"legion-legion-legion-313-task-a"`) + `]`, `[]`, true},
		{"a saved start beside an unconfirmed delivery", "implementer", `[` + fmt.Sprintf(start, 1, "") + `]`,
			`[{"claim_token":"` + worker + `","delivery_id":"news","news_only":true,"queued_at":"2026-01-01T00:00:00Z"}]`, true},
		{"a saved start of another role's step", "tester", `[` + fmt.Sprintf(start, 1, "") + `]`, `[]`, true},
		{"control: the run's one saved start", "implementer", `[` + fmt.Sprintf(start, 1, "") + `]`, `[]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var source store.LegacyTaskSource
			if err := json.Unmarshal(fmt.Appendf(nil, `{
				"tasks":[{"task":"a","generation":1,"state":"running"}],
				"claims":[{"token":%[1]q,"role":%[2]q,"session":"a4a3cf1e3362a5a6","generation":1,"state":"suspended"}],
				"deliveries":%[3]s,
				"outbox":%[4]s,
				"runs":[{"task":"a","kind":"step","place":1,"starts":1,"generation":1,"entry":1,
					"claim":%[1]q,"role":"implementer","run":"open","record":{"id":%[5]q}}]
			}`, worker, tc.role, tc.deliveries, tc.outbox, run), &source); err != nil {
				t.Fatal(err)
			}
			live, err := source.LiveTaskLaunches(issue, 1, nil)
			if tc.refused {
				if !errors.Is(err, store.ErrRetainedTaskInput) {
					t.Fatalf("the import took a saved start it cannot match: %+v, %v", live, err)
				}
				return
			}
			if err != nil || len(live) != 0 {
				t.Fatalf("the run's one saved start must leave the run unlaunched: %+v, %v", live, err)
			}
		})
	}
}
