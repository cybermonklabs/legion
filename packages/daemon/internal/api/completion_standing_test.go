package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheClaimedRecordUsesTheCompletionsTaskStanding(t *testing.T) {
	const key = "LEGION-208"
	const token claim.Token = "legion-legion-legion-208-tester"
	const foreignToken claim.Token = "legion-legion-legion-209-tester"
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name    string
		change  func(*completionRecords)
		foreign bool
		want    string
	}{
		{name: "no plan keeps issue standing", change: func(f *completionRecords) { f.plan, f.ran = nil, false }, want: "implementing"},
		{name: "architect without a run reads its one task", change: func(f *completionRecords) {
			f.plan.Tasks, f.ran = f.plan.Tasks[:1], false
		}, want: "testing"},
		{name: "architect without a run reads its done task", change: func(f *completionRecords) {
			f.plan.Tasks, f.ran = f.plan.Tasks[:1], false
			f.plan.Tasks[0].State = record.TaskDone
		}, want: "done"},
		{name: "running agent precedes late row, and another issue's claim of that agent selects nothing", change: func(f *completionRecords) {
			i := f.issues[key]
			i.Running = []record.RunningStep{{Task: "a", RunsAsAgent: "tester", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}}
			f.issues[key] = i
			f.rows[0].StepTask = "b"
		}, foreign: true, want: "testing"},
		{name: "an earlier row with a higher entry is not the latest", change: func(f *completionRecords) {
			f.rows = append(f.rows, record.PhaseRow{Claim: token, StepTask: "b", Entry: 99, EntryRaisedAt: at.Add(-time.Second)})
		}, want: "testing"},
		{name: "entry breaks equal timestamp tie", change: func(f *completionRecords) {
			f.rows[0].Entry = 2
			f.rows = append(f.rows, record.PhaseRow{Claim: token, StepTask: "b", Entry: 1, EntryRaisedAt: at})
		}, want: "testing"},
		{name: "another token cannot choose task", change: func(f *completionRecords) {
			f.rows = append(f.rows, record.PhaseRow{Claim: "legion-legion-legion-208-reviewer", StepTask: "b", Entry: 99, EntryRaisedAt: at.Add(time.Second)})
		}, want: "testing"},
		{name: "row before task plans uses merging task", change: func(f *completionRecords) {
			f.rows[0].StepTask, f.ran = "", false
		}, want: "merging"},
		{name: "no row uses merging task", change: func(f *completionRecords) { f.rows, f.ran = nil, false }, want: "merging"},
		{name: "latest row names no planned task", change: func(f *completionRecords) {
			f.rows[0].StepTask, f.plan.Tasks[0].Task = "gone", "gone"
		}},
		{name: "no row and no merging task", change: func(f *completionRecords) {
			f.rows, f.ran = nil, false
			f.plan.Tasks[1].Needs = nil
		}},
		{name: "stopped task does not replace the stored run's phase", change: func(f *completionRecords) { f.plan.Tasks[0].State = record.TaskStopped }, want: "testing"},
		{name: "done task does not replace the stored run's phase", change: func(f *completionRecords) { f.plan.Tasks[0].State = record.TaskDone }, want: "testing"},
	} {
		t.Run(row.name, func(t *testing.T) {
			h, _ := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			seedTwoTasks(t, h, key)
			seedIssueAt(t, h, key, phase.Implementing)
			f := &completionRecords{
				issues: map[string]record.Issue{key: {Key: key, Phase: phase.Implementing, Generation: 1}},
				rows:   []record.PhaseRow{{Claim: token, StepTask: "a", Entry: 1, EntryRaisedAt: at}},
			}
			// The selected run is written by the existing multi-task fixture's StartRun and
			// read back from the store, not inferred from the phase rows planted below.
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				var err error
				f.plan, err = records.Plan(ctx, tx, key, 1)
				if err != nil {
					return err
				}
				f.run, f.ran, err = records.RunOfClaim(ctx, tx, key, 1, token)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if of, known := f.run.Phase(); f.plan == nil || len(f.plan.Tasks) != 2 || !f.ran || !known || of != phase.Testing {
				t.Fatalf("premise: plan %+v, run %+v (found %t), want task a's stored testing run", f.plan, f.run, f.ran)
			}
			f.plan.Tasks[1].Needs = []string{"a"}
			f.plan.Tasks[1].Place = record.TaskPlace{Kind: record.PlaceMerge}
			row.change(f)
			c := supervise.Claim{Token: token, Project: "legion", Issue: key, Role: claim.RoleArchitect, State: supervise.StateRetired}
			opts := completionRecordOptions(phase.Implementing, c, f)
			if row.foreign {
				src := opts.State.(fakeSource)
				src.claims = append(src.claims, supervise.Claim{Token: foreignToken, Project: "legion", Issue: "LEGION-209", Tree: "LEGION-209",
					Role: claim.RoleArchitect, State: supervise.StateRetired})
				opts.State = src
			}
			handler := NewServer("127.0.0.1", 0, opts).Handler
			if row.foreign {
				foreign := recordNaming(t, handler, "192.0.2.1:1", key, foreignToken, DaemonAPIVersion())
				wantCompletionPhase(t, foreign, "")
				wantCompletionRetroReport(t, foreign, "")
			}
			body := recordNaming(t, handler, "192.0.2.1:1", key, token, DaemonAPIVersion())
			wantCompletionPhase(t, body, row.want)
			wantCompletionRetroReport(t, body, "false")
			if string(body["phase"]) != `"implementing"` {
				t.Fatalf("record phase = %s, want unchanged issue standing", body["phase"])
			}
		})
	}
}

func TestTheClaimedRecordRefusesIncompleteSnapshots(t *testing.T) {
	for _, failed := range []string{"source", "claim", "issue", "rows", "plan", "retro", "commit"} {
		t.Run(failed, func(t *testing.T) {
			c := supervise.Claim{Token: "legion-legion-legion-208-tester", Project: "legion", Issue: "LEGION-208", Role: claim.RoleTester}
			tx := &fakeTx{}
			if failed == "commit" {
				tx.commitErr = pgx.ErrTxCommitRollback
			}
			records := &completionRecords{issues: map[string]record.Issue{"LEGION-208": {Key: "LEGION-208", Phase: phase.Implementing}}, fail: failed}
			opts := completionRecordOptions(phase.Implementing, c, records)
			opts.StateTransactions = &fakeStateTransactions{tx: tx}
			src := opts.State.(fakeSource)
			switch failed {
			case "source":
				src.err = errors.New("source failed")
			case "claim":
				src.claimErr = errors.New("claim read failed")
			}
			opts.State = src
			handler := NewServer("127.0.0.1", 0, opts).Handler
			response := asked(t, handler, "192.0.2.1:1", "/legion/v1/issues/LEGION-208/record?claim="+string(c.Token), DaemonAPIVersion())
			if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "completionPhase") || strings.Contains(response.Body.String(), "completionRetroReport") {
				t.Fatalf("partial snapshot = %d %s, want 500 without metadata", response.Code, response.Body)
			}
			if failed != "commit" && (!tx.rolledBack || tx.committed) {
				t.Fatalf("failed read left transaction %+v", tx)
			}
		})
	}
}
