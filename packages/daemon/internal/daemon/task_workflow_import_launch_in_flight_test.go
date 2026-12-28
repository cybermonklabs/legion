package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The released writer (v34.1.0, 6ca8f1c4) queues a merger's task with generation 0 and entry 0, and confirms it
// when the agent takes it. When that writer stops while the merger's launch is in flight, the live merger claim
// keeps its session and its one delivery row stays queued. The released writer serves that store; the import must
// not refuse it as unidentifiable retained input.
func TestTaskWorkflowImportTakesAMergerWhoseLaunchWasInFlight(t *testing.T) {
	t.Parallel()
	t.Run("the predecessor stopped with the merger's delivery queued", func(t *testing.T) {
		importMergerLaunchInFlight(t, false)
	})
	t.Run("control: the merger's delivery is confirmed", func(t *testing.T) {
		importMergerLaunchInFlight(t, true)
	})
}

const inFlightMerger, inFlightMergerSession = "legion-legion-legion-312-merger", "09705cfcdcf27623"

type mergerInFlightImport struct {
	run       string
	live      map[string]store.LegacyTaskBinding
	input     dispatch.TaskWorkflowImport
	processes []store.ImportedTaskProcess
}

func TestTaskWorkflowImportBindsAnInFlightMergerToItsOwnLaunch(t *testing.T) {
	t.Parallel()
	got := importMergerLaunchInFlight(t, false)
	want := store.LegacyTaskBinding{Run: got.run, Claim: inFlightMerger, Number: 4, Session: inFlightMergerSession}
	if len(got.live) != 1 || got.live[got.run] != want {
		t.Fatalf("the live launches of the in-flight merger are %+v, want only %+v", got.live, want)
	}
	attempt := findImportAttempt(got.input.Attempts, got.run)
	if attempt == nil || !attempt.Current || len(attempt.Launches) != 1 {
		t.Fatalf("the merge run must keep exactly its one in-flight launch: %+v", attempt)
	}
	if l := attempt.Launches[0]; l.Number != 4 || l.Session != inFlightMergerSession || l.Retired || l.Agent != inFlightMerger {
		t.Fatalf("the in-flight launch moved to another session or generation: %+v", l)
	}
	if len(got.processes) != 1 {
		t.Fatalf("the import bound %d processes, want the merger's one: %+v", len(got.processes), got.processes)
	}
	if p := got.processes[0]; p.Claim != inFlightMerger || p.Session != inFlightMergerSession || p.Generation != 4 ||
		p.Launch != 4 || p.Attempt != got.run {
		t.Fatalf("the merger's process is not its own launch: %+v", p)
	}
}

func importMergerLaunchInFlight(t *testing.T, confirmed bool) mergerInFlightImport {
	t.Helper()
	ctx := t.Context()
	st, err := testpg.OpenStore(ctx, testpg.Clone(t, "legion_merger_in_flight"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	const issue = "LEGION-312"
	const implementer, tester, merger = "legion-legion-legion-312-implementer", "legion-legion-legion-312-tester", inFlightMerger
	const head = "eac757516a834fde9b360881fcf3da00e03e5368"
	if _, err := st.Pool().Exec(ctx, `insert into issues (key,tree,project,title,phase,generation,status,rank,last_dispatch_seq)
		values ($1,$1,'LEGION','Change the widget','merging',1,'in_progress','A',1)`, issue); err != nil {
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
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: issue, Generation: 1, Source: record.PlanSourceDefault, GivenAt: started}
		task := record.PlanTask{Issue: issue, Generation: 1, Task: "default", State: record.TaskRunning,
			Branch: "legion/LEGION-312", Place: record.TaskPlace{Kind: record.PlaceMerge}, BlockText: "Change the widget."}
		implement := record.PlanStep{Issue: issue, Generation: 1, Task: task.Task, Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"}
		test := record.PlanStep{Issue: issue, Generation: 1, Task: task.Task, Position: 2, Role: "tester", Type: "testing", Agent: "tester"}
		if err := putLegacyPlan(ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{implement, test}); err != nil {
			return err
		}
		pull := &record.RunPullRequest{Repo: "acme/widgets", Number: 2}
		for _, run := range []legacyStepRun{
			{Step: implement, Claim: implementer, Entry: record.RunEntry{Entry: 1}, StartedAt: started, Starts: 1, Mark: record.RunEnded, PullRequest: pull, EndCommit: head},
			{Step: test, Claim: tester, Entry: record.RunEntry{Entry: 2}, StartedAt: started.Add(10 * time.Minute), Starts: 1, Mark: record.RunEnded, PullRequest: pull, StartCommit: head, EndCommit: head},
			{Step: test, Kind: record.PlaceMerge, Claim: merger, Entry: record.RunEntry{Entry: 1}, StartedAt: started.Add(20 * time.Minute), Starts: 1, Mark: record.RunOpen, PullRequest: pull},
		} {
			if err := putLegacyStepRun(ctx, tx, version, task.Branch, run); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update step_starts set record = record || jsonb_build_object('result','passed','endCommit',$2::text,
			'ended_at',$3::timestamptz) where issue = $1 and run = 'ended'`, issue, head, started.Add(15*time.Minute)); err != nil {
			return err
		}
		for _, c := range []struct {
			token, role, session, state string
			generation, entry           int
		}{
			{implementer, "implementer", "db26331caffb385d", "idle", 1, 1},
			{tester, "tester", "364062487d0504d6", "idle", 1, 2},
			{merger, "merger", inFlightMergerSession, "launching", 4, 0},
		} {
			serving := 1
			if c.entry == 0 {
				serving = 0
			}
			if _, err := tx.Exec(ctx, `insert into claims (token,project,tree,issue,role,generation,session,session_file,state,
				launch_failures,prompt_failures,prompt_retires,uncertain_streak,serving_generation,served_entry,given_entry)
				values ($1,'legion',$2,$2,$3,$4,$5,'',$6,0,0,0,0,$7,$8,$8)`,
				c.token, issue, c.role, c.generation, c.session, c.state, serving, c.entry); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase, entry, confirmed_at)
			values ($1, 'outbox:300', 'Merge the change. Issue: LEGION-312. Phase: merging.', $2, 0, 'merging', 0, case when $3 then $2::timestamptz end)`,
			merger, started.Add(20*time.Minute), confirmed)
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
	bindings, err := store.ReadLegacyTaskBindings(ctx, st.Pool(), issue)
	if err != nil {
		t.Fatal(err)
	}
	live, err := source.LiveTaskLaunches(issue, stage.Generation, bindings)
	if err != nil {
		t.Fatalf("the import refused a store the released writer serves: %v", err)
	}
	team, err := store.ReserveImportedTaskTeam(ctx, st.Pool(), issue)
	if err != nil {
		t.Fatal(err)
	}
	input, err := convertTaskWorkflow(issue, stage, team, source, bindings)
	if err != nil {
		t.Fatalf("the import refused a store the released writer serves: %v", err)
	}
	got := mergerInFlightImport{live: live, input: input, processes: source.processes(issue, input)}
	for _, run := range source.Runs {
		if run.Kind == "merge" {
			got.run = run.ID(issue)
		}
	}
	return got
}

func TestTaskWorkflowImportStillRefusesALiveRunItCannotIdentify(t *testing.T) {
	t.Parallel()
	const issue, run = "LEGION-312", "8188e2da-9cc8-5a9d-8c30-cebc61439a33"
	const queued = `"queued_at":"2026-01-01T00:00:00Z"`
	for _, tc := range []struct {
		name, role, deliveries string
		refused                bool
	}{
		{"a merger with no delivery", "merger", `[]`, true},
		{"a merger whose queued delivery is news", "merger",
			`[{"claim_token":%[1]q,"delivery_id":"news","phase":"merging","news_only":true,` + queued + `}]`, true},
		{"a merger whose queued delivery names another entry", "merger",
			`[{"claim_token":%[1]q,"delivery_id":"outbox:300","phase":"merging","generation":1,"entry":3,` + queued + `}]`, true},
		{"a merger whose queued delivery is of another phase", "merger",
			`[{"claim_token":%[1]q,"delivery_id":"outbox:300","phase":"","generation":0,"entry":0,` + queued + `}]`, true},
		{"a merger whose queued delivery is another claim's", "merger",
			`[{"claim_token":"legion-legion-legion-312-tester","delivery_id":"outbox:300","phase":"merging",` + queued + `}]`, true},
		{"a tester claim whose queued delivery has the merger's shape", "tester",
			`[{"claim_token":%[1]q,"delivery_id":"outbox:300","phase":"merging",` + queued + `}]`, true},
		{"control: a claim with no role", "", `[]`, false},
		{"control: a merger whose launch is in flight", "merger",
			`[{"claim_token":%[1]q,"delivery_id":"outbox:300","phase":"merging",` + queued + `}]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var source store.LegacyTaskSource
			if err := json.Unmarshal(fmt.Appendf(nil, `{
				"tasks":[{"task":"a","generation":1,"state":"running"}],
				"claims":[{"token":%[1]q,"role":%[2]q,"session":%[3]q,"generation":4,"state":"launching"}],
				"deliveries":`+tc.deliveries+`,
				"runs":[{"task":"a","kind":"merge","place":0,"starts":1,"generation":1,"entry":1,
					"claim":%[1]q,"role":"merger","run":"open","record":{"id":%[4]q}}]
			}`, inFlightMerger, tc.role, inFlightMergerSession, run), &source); err != nil {
				t.Fatal(err)
			}
			live, err := source.LiveTaskLaunches(issue, 1, nil)
			if tc.refused {
				if !errors.Is(err, store.ErrRetainedTaskInput) {
					t.Fatalf("the import took a live run it cannot identify: %+v, %v", live, err)
				}
				return
			}
			want := store.LegacyTaskBinding{Run: run, Claim: inFlightMerger, Number: 4, Session: inFlightMergerSession}
			if err != nil || len(live) != 1 || live[run] != want {
				t.Fatalf("the live launches are %+v, %v, want only %+v", live, err, want)
			}
		})
	}
}
