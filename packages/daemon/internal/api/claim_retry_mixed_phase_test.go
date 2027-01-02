package api

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// A claim can still own an open step when a different task determines the issue's phase.
// An operator retry or controller fresh session of that claim must ask the workflow for its
// work rather than relaunching only the process.
func TestRetryOfAWorkerOutsideTheIssueDisplayPhaseAppliesItsFact(t *testing.T) {
	t.Parallel()
	const root, issue = "LEGION-208", "LEGION-209"
	const reviewerEntry = 11
	const reviewer = claim.RoleReviewer
	for _, tc := range []struct {
		name     string
		joined   bool
		operator bool
		role     claim.Role
		status   int
		code     string
	}{
		{name: "operator retry", operator: true, role: reviewer, status: http.StatusAccepted},
		{name: "controller fresh session of a joined reviewer", joined: true, role: reviewer, status: http.StatusOK},
		{name: "controller names a different role", joined: true, role: claim.RoleTester, status: http.StatusConflict, code: "CLAIM_NOT_OF_ROLE"},
		{name: "controller names an invalid role", joined: true, role: claim.RoleController, status: http.StatusBadRequest, code: "INVALID_ROLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := &factRecorder{}
			h := freshSessionHarness(t, facts)
			seedIssueAt(t, h, root, phase.Planning)
			token, _ := h.launchIn(root, issue, reviewer)
			h.ready(token, "ses_reviewer", 1)

			place := func(n int) record.TaskPlace { return record.TaskPlace{Kind: record.PlaceStep, Position: n} }
			lead := place(3)
			if tc.joined {
				lead = place(2)
			}
			now := time.Now().UTC()
			version := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: "mixed-retry", Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: now}
			tasks := []record.PlanTask{
				{Issue: issue, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting},
				{Issue: issue, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting},
			}
			steps := []record.PlanStep{
				{Issue: issue, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
				{Issue: issue, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer-2"},
				{Issue: issue, Generation: 1, Task: "b", Position: 2, Role: "tester", Type: plan.TypeTesting, Agent: "tester"},
				{Issue: issue, Generation: 1, Task: "b", Position: 3, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer", Together: tc.joined},
			}
			records := record.NewStore()
			if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
					return err
				}
				a := storedTaskID(t, tx, records, issue, 1, "a")
				if err := records.MoveTask(ctx, tx, a, place(1), record.TaskRunning); err != nil {
					return err
				}
				b := storedTaskID(t, tx, records, issue, 1, "b")
				return records.MoveTask(ctx, tx, b, lead, record.TaskRunning)
			}); err != nil {
				t.Fatalf("seed the two task places: %v", err)
			}
			parent := root
			h.recordIssue(record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: testProject, Tree: root, Parent: &parent, Title: issue, Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
			slotOf(t, h, issue)
			for _, worker := range []struct {
				task string
				step int
				role claim.Role
			}{{"a", 1, claim.RoleImplementer}, {"b", 2, claim.RoleTester}} {
				if worker.role == claim.RoleTester && !tc.joined {
					continue
				}
				other, err := claim.NewToken(testProject, issue, worker.role)
				if err != nil {
					t.Fatal(err)
				}
				ranStep(t, h, issue, worker.task, worker.step, other, true)
			}
			if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				b := storedTaskID(t, tx, records, issue, 1, "b")
				_, err := records.StartRun(ctx, tx, b, place(3), record.RunStart{Claim: token, StartedAt: now,
					Entry: record.RunEntry{Entry: reviewerEntry, Task: "Review task b."},
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{Task: "b", Step: ref.Position(), Kind: ref.Kind(), Role: string(reviewer),
							Agent: string(token), Generation: ref.Generation(), StartedAt: &now}
					}})
				return err
			}); err != nil {
				t.Fatalf("record the reviewer's run at its own place: %v", err)
			}

			path := "/legion/v1/operator/claims/" + string(token)
			if got := h.operator(http.MethodPost, path+"/stop", nil); got.Code != http.StatusOK || h.stored(token).State != supervise.StateQueued {
				t.Fatalf("stop reviewer = %d %s, claim %s; want a queued reviewer", got.Code, got.Body, h.stored(token).State)
			}
			standing := readIssue(t, h, issue)
			if standing == nil || standing.Phase != phase.Implementing || standing.RunsAt(phase.Implementing, reviewer) {
				t.Fatalf("issue must display implementing without a reviewer at that phase, got %+v", standing)
			}
			if !slices.ContainsFunc(standing.Running, func(step record.RunningStep) bool {
				return step.Task == "b" && step.Role == reviewer && step.Place == lead && step.At == place(3)
			}) {
				t.Fatalf("running steps = %+v, want reviewer at b/3 with task lead %+v", standing.Running, lead)
			}
			var scope record.Run
			if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				scope, _, err = records.RunOfClaim(ctx, tx, issue, standing.Generation, token)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if scope.Mark != record.RunOpen || scope.Role != reviewer || scope.Claim != token || scope.Entry.Entry != reviewerEntry ||
				scope.Ref.Place() != place(3).StepPlace("b") {
				t.Fatalf("reviewer's saved scope = %+v, want its open claim at task b, step 3, entry %d", scope, reviewerEntry)
			}
			if task := planTasksOf(t, h, issue)["b"]; task.Place != lead || task.State != record.TaskRunning {
				t.Fatalf("task b = %+v, want it still running at %+v", task, lead)
			}

			before := len(facts.recorded())
			if tc.operator {
				if got := h.operator(http.MethodPost, path+"/retry", nil); got.Code != tc.status {
					t.Errorf("retry = %d %s, want %d", got.Code, got.Body, tc.status)
				}
			} else {
				got := h.request(http.MethodPost, "/legion/v1/claims/fresh-session", ClaimRequest{
					GrantID: controllerGrant(t, h).GrantID, Issue: issue, Role: string(tc.role), Claim: string(token),
				}, nil)
				if tc.code != "" {
					refused(t, got, tc.status, tc.code)
					if applied := facts.recorded()[before:]; len(applied) != 0 {
						t.Errorf("refused fresh session applied %#v", applied)
					}
					if after := h.stored(token); after.State != supervise.StateQueued || after.Session != "ses_reviewer" {
						t.Errorf("refused fresh session changed reviewer to %s in %q", after.State, after.Session)
					}
					return
				}
				if got.Code != tc.status {
					t.Errorf("fresh session = %d %s, want %d", got.Code, got.Body, tc.status)
				}
			}
			applied := facts.recorded()[before:]
			want := intake.RestartPhase{Issue: issue, Role: reviewer, Claim: token, FreshSession: !tc.operator}
			if len(applied) != 1 {
				t.Fatalf("applied %#v; want one RestartPhase for the stored reviewer %+v", applied, want)
			}
			if got, ok := applied[0].(intake.RestartPhase); !ok || got.Issue != want.Issue || got.Role != want.Role ||
				got.Claim != want.Claim || got.FreshSession != want.FreshSession {
				t.Errorf("applied %#v, want %+v", applied[0], want)
			}
		})
	}
}
