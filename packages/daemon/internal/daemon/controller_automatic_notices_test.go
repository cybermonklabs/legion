package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type automaticNoticeOutcome struct {
	pool  *store.Pool
	issue string
}

func TestTheControllerGetsNoAutomaticNoticeOfTheseEvents(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		drive         func(t *testing.T) automaticNoticeOutcome
		architectKind string
		architectSays func(o automaticNoticeOutcome) []string
	}{
		{
			name: "the deployment no longer lists the model of a step's role at its start",
			drive: func(t *testing.T) automaticNoticeOutcome {
				ctx := context.Background()
				pool := isolatedOutboxPool(t)
				records := record.NewStore()
				issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
					Tree: "LEGION-208", Title: "Workflow", Phase: phase.Step, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
				architect := mustClaimToken(t, issue.Key, claim.RoleArchitect)
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					version := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
						GivenBy: architect, GivenAt: time.Now()}
					task := record.PlanTask{Issue: issue.Key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.",
						State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
					steps := []record.PlanStep{
						{Issue: issue.Key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation"},
						{Issue: issue.Key, Generation: 1, Task: "a", Position: 2, Role: "checker", Type: "testing"},
					}
					if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
						return err
					}
					if err := records.PutPlanRoles(ctx, tx, issue.Key, 1, 2, []record.PlanRole{{Issue: issue.Key, Generation: 1,
						Role: "checker", PlanVersion: 2, Type: stepplan.TypeTesting, Model: "m-b"}}); err != nil {
						return err
					}
					seeded, err := seedIssueAt(ctx, tx, records, issue, phase.Step)
					issue = seeded
					return err
				}); err != nil {
					t.Fatalf("seed %s at step 2 of task a: %v", issue.Key, err)
				}
				engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
					Deployment: stepplan.Deployment{Models: []string{"m-a"}, ModelsShown: []string{"m-a"}}}, quietLogger(), workflowtest.Core)
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					started, err := engine.StartStep(ctx, tx, issue, "a", "checker", record.PhaseRow{}, phase.Step, false, "",
						record.ObligationRef{Kind: "step", Subject: issue.Key + "/a", Episode: 7}, 1, time.Time{}, false)
					if err == nil && started {
						t.Errorf("the start of the checker on a model the deployment no longer lists started, want it refused")
					}
					return err
				}); err != nil {
					t.Fatalf("start the checker of %s: %v", issue.Key, err)
				}
				return automaticNoticeOutcome{pool: pool, issue: issue.Key}
			},
			architectKind: "message-refused",
			architectSays: func(automaticNoticeOutcome) []string {
				return []string{"The start of task a of LEGION-208 is refused: step 2 names the role checker, whose model m-b the deployment no longer lists"}
			},
		},
		{
			name: "Dispatch refuses the close of a root whose architect is retired",
			drive: func(t *testing.T) automaticNoticeOutcome {
				ctx := context.Background()
				pool := isolatedOutboxPool(t)
				records := record.NewStore()
				now := time.Now().UTC()
				noticeTree(t, pool, records, true)
				sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
				architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
				runner, _ := refusingCloseRunner(t, pool, records, sup, "LEGION-1", now)
				row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", record.CloseRequest("in_progress", "", 1), now))
				if err := runner.finishRefused(ctx, row, runner.execute(ctx, row)); err != nil {
					t.Fatalf("finish the refused close: %v", err)
				}
				return automaticNoticeOutcome{pool: pool, issue: "LEGION-1"}
			},
			architectKind: "close-refused",
			architectSays: func(automaticNoticeOutcome) []string { return []string{"CLOSE_CHECK_PENDING"} },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := tc.drive(t)
			ctx := context.Background()
			var told []string
			rows, err := o.pool.Query(ctx, `select issue || ' ' || coalesce(payload->>'kind', '') from outbox where kind = $1 order by id`,
				string(record.OutboxKindControllerNotice))
			if err != nil {
				t.Fatalf("read the controller notices: %v", err)
			}
			for rows.Next() {
				var notice string
				if err := rows.Scan(&notice); err != nil {
					t.Fatalf("read a controller notice: %v", err)
				}
				told = append(told, notice)
			}
			rows.Close()
			if len(told) != 0 {
				t.Errorf("the controller was told %q, want nothing: its only automatic notices are of creation, close and priority change", told)
			}
			if tc.architectKind != "" {
				var reasons []string
				rows, err := o.pool.Query(ctx, `select coalesce(payload->>'reason', '') from outbox where kind = $1 and issue = $2
					and payload->>'kind' = $3 and payload->>'role' = $4 order by id`,
					string(record.OutboxKindNotice), o.issue, tc.architectKind, string(claim.RoleArchitect))
				if err != nil {
					t.Fatalf("read the architect's notices: %v", err)
				}
				for rows.Next() {
					var reason string
					if err := rows.Scan(&reason); err != nil {
						t.Fatalf("read an architect's notice: %v", err)
					}
					reasons = append(reasons, reason)
				}
				rows.Close()
				if len(reasons) != 1 {
					t.Fatalf("%s's architect was told %q as %s, want one notice", o.issue, reasons, tc.architectKind)
				}
				for _, want := range tc.architectSays(o) {
					if !strings.Contains(reasons[0], want) {
						t.Errorf("the architect's notice says %q, want it to say %q", reasons[0], want)
					}
				}
			}
		})
	}
}
