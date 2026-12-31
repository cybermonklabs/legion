package daemon

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type automaticNoticeOutcome struct {
	pool   *store.Pool
	issue  string
	logs   string
	waiter claim.Token
}

func TestTheControllerGetsNoAutomaticNoticeOfTheseSixEvents(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		drive         func(t *testing.T) automaticNoticeOutcome
		architectKind string
		architectSays func(o automaticNoticeOutcome) []string
		logged        string
	}{
		{
			name: "a limit holds back the round a start waits on",
			drive: func(t *testing.T) automaticNoticeOutcome {
				rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
				rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
				rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
				rig.startWaits(checkerRole, checkerWaits, true)
				rig.sweepsSettled(2)
				return automaticNoticeOutcome{pool: rig.pool, issue: podUpdateIssue, logs: rig.logs.String()}
			},
			logged: "supervise: a limit of the project holds back the update round that a start or a claim waits on for this issue's pod; " +
				"the daemon opens it at a later sweep, when the limit lets it",
		},
		{
			name: "a cache that is not ready holds a round over breaking drift past the grace period",
			drive: func(t *testing.T) automaticNoticeOutcome {
				rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
				rig.driftsBy(driftOf(runtime.DriftFloor))
				rig.s.runtime = &stalledOpeningCacheRuntime{podUpdateCacheRuntime: &podUpdateCacheRuntime{Runtime: rig.rt},
					wait: errors.New("the replacement repository cache is failing")}
				rig.sweepsSettled(1)
				rig.clock.advance(podUpdateGrace)
				rig.sweepsSettled(2)
				return automaticNoticeOutcome{pool: rig.pool, issue: podUpdateIssue, logs: rig.logs.String()}
			},
			logged: "supervise: the pod update round waits for the replacement repository cache before opening",
		},
		{
			name: "an update round is held past its bound",
			drive: func(t *testing.T) automaticNoticeOutcome {
				rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
				rig.drifts(podUpdateDrift)
				rig.tick()
				rig.awaitRound(claim.RoleImplementer, podUpdateRound)
				rig.signal(claim.RoleImplementer, "a1b2c3d")
				rig.rt.FailReplacePod(errors.New("the api server refused the suspension"))
				rig.awaitReplacement(1, "for the one attempt the runtime refused")
				rig.clockAt(podUpdateBound)
				rig.tick()
				return automaticNoticeOutcome{pool: rig.pool, issue: podUpdateIssue, waiter: rig.tokens[claim.RoleImplementer]}
			},
			architectKind: "message-refused",
			architectSays: func(o automaticNoticeOutcome) []string {
				return []string{"The update round " + podUpdateRound + " of " + podUpdateIssue, "over the pod " + podUpdatePod,
					"The pod replacement failed.", "the api server refused the suspension", "implementer " + string(o.waiter) + " (", ", answered)"}
			},
		},
		{
			name: "the memory guard of the controller's pod ends a program",
			drive: func(t *testing.T) automaticNoticeOutcome {
				pool := isolatedOutboxPool(t)
				logs := &syncBuffer{}
				engine := workflow.New(record.NewStore(), workflow.Config{Project: "LEGION", Repositories: testRepositories,
					Steps: config.DesignGateRootIssues.Steps()}, slog.New(slog.NewJSONHandler(logs, nil)), workflowtest.Core)
				kills := &memoryGuardKills{}
				kills.bind(pool, []intake.Handler{engine})
				if err := kills.controllerKilled(context.Background(), claim.ControllerToken("legion"), "pod-controller", memoryGuardKill()); err != nil {
					t.Fatalf("apply the controller's kill: %v", err)
				}
				return automaticNoticeOutcome{pool: pool, issue: "LEGION", logs: logs.String()}
			},
			logged: "workflow: the memory guard ended a program of the controller",
		},
		{
			name: "a closed tree holds the start of a production check's look",
			drive: func(t *testing.T) automaticNoticeOutcome {
				r := newBuilderRig(t)
				issue := checkRoot()
				issue.LingerUntil = nil
				r.put(issue)
				r.openTree(issue.Key)
				r.sup.store = r.st
				closeProductionLookTree(t, r, issue.Key)
				now := time.Now().UTC().Truncate(time.Microsecond)
				clock := func() time.Time { return now }
				logs := &syncBuffer{}
				engine := workflow.New(r.records, workflow.Config{Project: builderProject, Clock: clock}, slog.New(slog.NewJSONHandler(logs, nil)), workflowtest.Core)
				r.runner.handlers, r.runner.now = []intake.Handler{engine}, clock
				check := openCheck(issue, "a1b2c3d4")
				check.Role, check.BoundAt, check.FailedLooks = claim.RoleTester, now.Add(8*workflow.CheckLookBound), 1
				putProductionCheck(t, r.pool, r.records, check)
				start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role,
					Generation: issue.Generation, CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt,
					LookID: check.CurrentLookID(), Task: "Production check of " + issue.Key}, now)
				start.ID = 107
				if err := r.runner.execute(r.ctx, start); err != nil {
					t.Fatalf("hold the look's start: %v", err)
				}
				return automaticNoticeOutcome{pool: r.pool, issue: issue.Key, logs: logs.String()}
			},
			logged: "workflow: production check look ended without a report",
		},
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
			if tc.logged != "" {
				if lines := loggedMessages(t, o.logs, tc.logged); len(lines) == 0 {
					t.Errorf("the daemon logged no line %q; logs:\n%s", tc.logged, o.logs)
				}
			}
		})
	}
}
