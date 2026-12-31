package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestTheReleaseLeavesAClaimOnAStoppedTasksStepToTheTasksRestartAndNoDeliveryWaitsForIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		role      claim.Role
		at        phase.Phase
		stops     func(issue record.Issue, architect claim.Token) intake.Fact
		lostModel string
	}{
		{name: "a task its architect stopped", role: claim.RoleTester, at: phase.Testing,
			stops: func(issue record.Issue, architect claim.Token) intake.Fact {
				return intake.TaskStopped{Issue: issue.Key, Task: "a", By: architect, Generation: issue.Generation}
			}},
		{name: "a task the boot stopped for a role whose model the deployment no longer lists", role: "checker", at: phase.Step, lostModel: "m-b",
			stops: func(record.Issue, claim.Token) intake.Fact { return intake.DaemonBooted{Boot: 1} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			left, started := stoppedByRelease(t, tc.role), stoppedByRelease(t, claim.RoleImplementer)
			rig := newReleaseDeliveryRig(t, left, started)
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: tc.at, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
			architect := mustClaimToken(t, issue.Key, claim.RoleArchitect)
			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				version := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
					GivenBy: architect, GivenAt: rig.clock.Now()}
				task := record.PlanTask{Issue: issue.Key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.",
					State: record.TaskWaiting}
				steps := []record.PlanStep{
					{Issue: issue.Key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation"},
					{Issue: issue.Key, Generation: 1, Task: "a", Position: 2, Role: string(tc.role), Type: "testing"},
				}
				if err := rig.records.DeletePlan(ctx, tx, issue.Key, issue.Generation); err != nil {
					return err
				}
				if err := rig.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
					return err
				}
				if tc.lostModel != "" {
					if err := rig.records.PutPlanRoles(ctx, tx, issue.Key, 1, 2, []record.PlanRole{{Issue: issue.Key, Generation: 1,
						Role: string(tc.role), PlanVersion: 2, Type: stepplan.TypeTesting, Model: tc.lostModel}}); err != nil {
						return err
					}
				}
				if _, err := seedIssueAt(ctx, tx, rig.records, issue, tc.at); err != nil {
					return err
				}
				return rig.records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: 0, AdmittedAt: rig.clock.Now()})
			}); err != nil {
				t.Fatalf("seed %s at step 2 of task a: %v", issue.Key, err)
			}
			openTree(t, rig.pool, "LEGION", issue.Tree)
			engine := workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			if result, err := intake.ApplyFact(ctx, rig.pool, "test", "stop", tc.stops(issue, architect), engine); err != nil || result.Refusal != nil {
				t.Fatalf("the stop of task a = %+v, %v; want it taken", result.Refusal, err)
			}
			var held *record.Issue
			var stopped claim.Role
			if err := store.TransactWith(ctx, rig.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				if held, err = rig.records.Issue(ctx, tx, issue.Key); err != nil || held == nil {
					return err
				}
				stopped, err = workflow.StoppedStepRole(ctx, rig.records, tx, *held, "a")
				return err
			}); err != nil || held == nil || !record.HeldFor(*held, record.HoldTaskStopped) || stopped != tc.role {
				t.Fatalf("the premise: %s after the stop is %+v with its stopped step's role %q, %v; want it held for its stopped task, whose step is the %s's",
					issue.Key, held, stopped, err, tc.role)
			}
			if _, err := rig.pool.Exec(ctx, "delete from outbox"); err != nil {
				t.Fatalf("deliver the stop's rows: %v", err)
			}

			var stop []store.ProjectReleaseClaim
			for _, c := range []supervise.Claim{left, started} {
				rig.supervise(t, c)
				stop = append(stop, store.ProjectReleaseClaim{Token: c.Token, Tree: c.Tree, Issue: c.Issue, Role: c.Role, Session: c.Session,
					State: supervise.StateWorking})
			}
			saysEach := func(t *testing.T, lines []api.ReleasedClaim) {
				t.Helper()
				if len(lines) != len(stop) {
					t.Fatalf("the claim lines are %+v, want one for each of the %d claims stopped", lines, len(stop))
				}
				for _, line := range lines {
					if starts := line.Token == started.Token; line.Ended != api.ReleasedClaimStopped || line.BootStarts != starts {
						t.Errorf("the line of the %s is %+v, want it ended project_release, which the next boot starts: %t", line.Role, line, starts)
					}
				}
			}
			t.Run("the dry run", func(t *testing.T) {
				r := testReleaser(ctx, &projectRelease{}, stoppedRecord{&releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), stop: stop}}, rig.sup,
					&releasePods{})
				r.bootLeaves = rig.runner.bootLeaves
				view, dry, err := r.Start(ctx, time.Second, true)
				if err != nil || dry || !view.DryRun {
					t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, dry, err)
				}
				saysEach(t, view.Result.Claims)
			})
			t.Run("the release", func(t *testing.T) {
				released := &releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stop}
				saysEach(t, runRelease(t, released, rig.sup, &releasePods{}, func(r *projectReleaser) { r.bootLeaves = rig.runner.bootLeaves }).Claims)
			})

			rig.publisher.setAbsent(notify.RoleTopicPrefix + string(left.Token))
			rig.enqueue(t, record.RoleMessage{Role: string(left.Token), Body: "CI settled at the head"})
			rig.endsUndelivered(t, "for a claim left to its stopped task's restart", 0, 0)
		})
	}
}

type releaseBootDispatch struct {
	*bootClaimDispatch
	dispatch.TaskIssueClient
	people *dispatch.WorkflowPeople
	work   map[string]dispatch.WorkflowSnapshot
}

func (d releaseBootDispatch) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	row, err := d.IssueRow(ctx, key)
	var people *dispatch.WorkflowPeople
	if key == "LEGION-208" {
		people = d.people
	}
	snapshot := dispatch.WorkflowSnapshot{Issue: row.Key, Project: row.Project, Status: row.Status, Revision: row.LastSeq,
		Open: true, Labeled: row.HandedOver, Admission: dispatch.WorkflowAdmission{Eligible: row.Status == "in_progress"}, People: people}
	if work, ok := d.work[key]; ok {
		snapshot.Plan, snapshot.Tasks, snapshot.Attempts = work.Plan, work.Tasks, work.Attempts
	}
	return snapshot, err
}

func (d releaseBootDispatch) updateStanding(key, status string, labeled bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	row := d.shown[key]
	row.Status, row.LastSeq, row.HandedOver = status, 2, labeled
	if !labeled {
		row.Labels = nil
	}
	d.shown[key] = row
	for i, listed := range d.listing {
		if listed.Key == key {
			d.listing[i].Status, d.listing[i].LastSeq = row.Status, row.LastSeq
			d.listing[i].HandedOver, d.listing[i].Labels = row.HandedOver, row.Labels
			return
		}
	}
}

type releaseBootScenario int

const (
	releaseBootStaysInWorkflow releaseBootScenario = iota
	releaseBootBacklogBeforePrediction
	releaseBootBacklogBeforeBoot
	releaseBootBacklogBeforeProcess
	releaseBootBacklogAlreadyRecorded
	releaseBootLabelRemoved
	releaseBootEditedWait
	releaseBootOlderStart
)

func TestProjectReleaseBootStartsTheArchitectOfATaskStoppedAtItsAcceptance(t *testing.T) {
	t.Parallel()
	testReleaseBootAtStoppedAcceptance(t, releaseBootStaysInWorkflow)
}

func TestProjectReleaseBootLeavesBackloggedAcceptanceArchitectStopped(t *testing.T) {
	t.Parallel()
	t.Run("Dispatch moved it before either release prediction", func(t *testing.T) {
		testReleaseBootAtStoppedAcceptance(t, releaseBootBacklogBeforePrediction)
	})
	t.Run("moved before boot", func(t *testing.T) {
		testReleaseBootAtStoppedAcceptance(t, releaseBootBacklogBeforeBoot)
	})
	t.Run("moved after the outbox accepted its start", func(t *testing.T) {
		testReleaseBootAtStoppedAcceptance(t, releaseBootBacklogBeforeProcess)
	})
	t.Run("the daemon already recorded the move", func(t *testing.T) {
		testReleaseBootAtStoppedAcceptance(t, releaseBootBacklogAlreadyRecorded)
	})
}

func TestProjectReleaseBootLeavesUnlabelledAcceptanceArchitectStopped(t *testing.T) {
	t.Parallel()
	testReleaseBootAtStoppedAcceptance(t, releaseBootLabelRemoved)
}

func TestProjectReleaseBootStartsTheAcceptanceArchitectWithEarlierRequests(t *testing.T) {
	t.Parallel()
	t.Run("a queued deadline whose ask changed", func(t *testing.T) {
		testReleaseBootAtStoppedAcceptance(t, releaseBootEditedWait)
	})
	t.Run("a queued start of an older generation", func(t *testing.T) {
		testReleaseBootAtStoppedAcceptance(t, releaseBootOlderStart)
	})
}

func TestProjectReleaseBootLeavesTheNativeOwnerClaimToTaskCustody(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newReleaseDeliveryRig(t)
	rig.runner.taskStore = rig.st
	keys := []string{"LEGION-208", "LEGION-209", "LEGION-210", "LEGION-211", "LEGION-212", "LEGION-213", "LEGION-214", "LEGION-215",
		"LEGION-216", "LEGION-217", "LEGION-218"}
	board := releaseBootDispatch{
		bootClaimDispatch: &bootClaimDispatch{outboxDispatch: &outboxDispatch{}, shown: map[string]dispatch.Issue{}},
		work:              map[string]dispatch.WorkflowSnapshot{},
	}
	rig.runner.dispatch = &board
	var stop []store.ProjectReleaseClaim
	for i, key := range keys {
		root := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: "Implementing root",
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := seedIssueAt(ctx, tx, rig.records, root, root.Phase); err != nil {
				return err
			}
			return rig.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: i, AdmittedAt: rig.clock.Now()})
		}); err != nil {
			t.Fatal(err)
		}
		openTree(t, rig.pool, root.Project, key)
		board.shown[key] = dispatch.Issue{Key: key, Project: root.Project, Status: root.Status, HandedOver: true, LastSeq: 1}
		owner := stoppedByRelease(t, claim.RoleArchitect)
		owner.Token, owner.Issue, owner.Tree = mustClaimToken(t, key, claim.RoleArchitect), key, key
		if 7 <= i && i <= 9 {
			owner.LastStartRow, owner.StoppedStartRow = 3, 7
		}
		if _, err := rig.st.PutClaim(ctx, owner); err != nil {
			t.Fatalf("store %s as the release left it: %v", owner.Token, err)
		}
		rig.supervise(t, owner)
		stop = append(stop, store.ProjectReleaseClaim{Token: owner.Token, Tree: owner.Tree, Issue: owner.Issue,
			Role: owner.Role, Session: owner.Session, State: supervise.StateWorking})
		if i != 1 {
			var team, attempt string
			if err := rig.pool.QueryRow(ctx, `with owner_team as (insert into task_issue_custody (issue) values ($1) returning team_run)
				insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, session, process_generation, ended_at, team_run)
				select $1, 'build', gen_random_uuid(), 1, $2, $3, $4, now(), team_run from owner_team
				returning team_run::text, attempt::text`, key, owner.Token, owner.Session, owner.Generation).Scan(&team, &attempt); err != nil {
				t.Fatalf("store the ended native launch under owner claim %s: %v", owner.Token, err)
			}
			if i == 0 {
				board.work[key] = dispatch.WorkflowSnapshot{Plan: &dispatch.WorkflowPlan{ID: "settled-plan"}}
			}
			if i >= 2 {
				task := dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner"}
				slot := dispatch.WorkflowTaskSlot{ID: task.ID, Key: "build", TeamRun: team, Attempt: attempt, LaunchReady: true, ReadinessRevision: 1}
				native := dispatch.WorkflowAttempt{ID: attempt, TaskKey: slot.Key, TeamIssue: key, TeamRun: team, PlanID: "plan",
					Definition: task, Current: true, Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: "architect"}}}
				attempts := []dispatch.WorkflowAttempt{native}
				switch i {
				case 3:
					task.Agent = "implementer"
					slot.TeamRun, slot.Attempt, slot.Ready, slot.LaunchReady = "", "", true, false
					native.Current, native.Launches[0].Retired = false, true
					attempts = []dispatch.WorkflowAttempt{native}
				case 4:
					slot.TeamRun, slot.Attempt, slot.Ready, slot.LaunchReady = "", "", true, false
					native.Current, native.Launches[0].Retired = false, true
					later := dispatch.WorkflowAttempt{ID: "6f1c2b9e-3d4a-4e5f-8a7b-9c0d1e2f3a4b", TaskKey: slot.Key, TeamIssue: key,
						TeamRun: team, PlanID: "plan", Definition: task, Previous: attempt,
						Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: "task-0f1e2d3c4b5a69788796a5b4", Retired: true}}}
					attempts = []dispatch.WorkflowAttempt{native, later}
				case 5:
					slot.TeamRun, slot.Attempt, slot.Ready, slot.LaunchReady = "", "", true, false
					earlier := dispatch.WorkflowAttempt{ID: "8b3e4c5d-6f70-4182-93a4-b5c6d7e8f901", TaskKey: slot.Key, TeamIssue: key,
						TeamRun: team, PlanID: "plan", Definition: task,
						Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: "task-0f1e2d3c4b5a69788796a5b4", Retired: true}}}
					native.Current, native.Previous, native.Launches[0].Retired = false, earlier.ID, true
					attempts = []dispatch.WorkflowAttempt{earlier, native}
				case 6:
					slot.TeamRun = "9c4f5d6e-7081-4293-a4b5-c6d7e8f90a1b"
				case 8, 9:
					slot.TeamRun, slot.Attempt, slot.Ready, slot.LaunchReady = "", "", true, false
					native.Current, native.Launches[0].Retired = false, true
					if i == 8 {
						if _, err := rig.pool.Exec(ctx, `insert into task_take_requests (issue, task_key, team_run, readiness_revision, reserved_outbox_row)
							values ($1, 'build', $2::uuid, 1, 5)`, key, team); err != nil {
							t.Fatalf("store the take of %s reserved before the stop: %v", key, err)
						}
					}
					attempts = []dispatch.WorkflowAttempt{native}
				case 10:
					slot.TeamRun, slot.Attempt, slot.Ready, slot.LaunchReady = "", "", true, false
					native.Current, native.Launches[0].Retired = false, true
					other := dispatch.WorkflowAttempt{ID: "a1b2c3d4-e5f6-4071-8293-a4b5c6d7e8f9", TaskKey: slot.Key, TeamIssue: key,
						TeamRun: team, PlanID: "plan", Definition: task,
						Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: "task-0f1e2d3c4b5a69788796a5b4", Retired: true}}}
					attempts = []dispatch.WorkflowAttempt{native, other}
				}
				board.work[key] = dispatch.WorkflowSnapshot{Plan: &dispatch.WorkflowPlan{ID: "plan", Tasks: []dispatch.WorkflowTask{task}},
					Tasks: []dispatch.WorkflowTaskSlot{slot}, Attempts: attempts}
			}
		}
		if starts := startRequestsOf(t, rig.pool, key); len(starts) != 0 {
			t.Fatalf("before boot, %s has starts %+v", key, starts)
		}
	}
	wantedStarts := map[string]bool{keys[0]: false, keys[1]: true, keys[2]: true, keys[3]: false, keys[4]: false, keys[5]: true,
		keys[6]: false, keys[7]: false, keys[8]: false, keys[9]: true, keys[10]: false}
	unknown := keys[10]

	checkForecast := func(t *testing.T, lines []api.ReleasedClaim) {
		t.Helper()
		if len(lines) != len(stop) {
			t.Fatalf("the release returned claims %+v, want %d root architects", lines, len(stop))
		}
		seen := make(map[string]bool, len(lines))
		for _, line := range lines {
			want, expected := wantedStarts[line.Issue]
			if !expected || seen[line.Issue] || line.Ended != api.ReleasedClaimStopped || line.BootStarts != want {
				t.Errorf("forecast for %s is %+v, want a stopped architect with BootStarts=%t", line.Issue, line, want)
			}
			if line.BootStartUnknown != (line.Issue == unknown) || line.BootStartUnknown && line.Detail == "" {
				t.Errorf("forecast for %s is %+v, want BootStartUnknown=%t, with the reason in its detail", line.Issue, line, line.Issue == unknown)
			}
			seen[line.Issue] = true
		}
	}
	t.Run("dry run", func(t *testing.T) {
		r := testReleaser(ctx, &projectRelease{}, stoppedRecord{&releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), stop: stop}},
			rig.sup, &releasePods{})
		r.bootLeaves = rig.runner.bootLeaves
		view, started, err := r.Start(ctx, time.Second, true)
		if err != nil || started || !view.DryRun {
			t.Fatalf("the dry run answered %+v, started %t, %v", view, started, err)
		}
		checkForecast(t, view.Result.Claims)
	})
	t.Run("completed release", func(t *testing.T) {
		work := board.work[keys[2]]
		slot, native := &work.Tasks[0], &work.Attempts[0]
		slot.TeamRun, slot.Attempt, slot.Ready, slot.LaunchReady = "", "", true, false
		native.Current, native.Launches[0].Retired = false, true
		released := &releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stop}
		checkForecast(t, runRelease(t, released, rig.sup, &releasePods{}, func(r *projectReleaser) { r.bootLeaves = rig.runner.bootLeaves }).Claims)
	})

	engine := workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	for i, id := range []string{"release-custody-boot-1", "release-custody-boot-2"} {
		if _, err := intake.ApplyFact(ctx, rig.pool, "daemon", id, intake.DaemonBooted{Boot: int64(i + 1)}, engine); err != nil {
			t.Fatalf("apply boot %s: %v", id, err)
		}
	}
	for _, key := range append([]string{keys[0]}, keys[2:]...) {
		if starts := startRequestsOf(t, rig.pool, key); len(starts) != 0 {
			t.Errorf("boot queued %+v for %s, whose owner token belongs to task custody", starts, key)
		}
	}
	want := record.SuperviseRequest{Op: "start", Tree: keys[1], Role: claim.RoleArchitect, Generation: 1, RuleResume: true,
		ReleaseGeneration: 1}
	if starts := startRequestsOf(t, rig.pool, keys[1]); len(starts) != 1 || starts[0] != want {
		t.Errorf("boot queued %+v for %s, want one retained architect restart %+v", starts, keys[1], want)
	}

	for _, key := range keys {
		token := mustClaimToken(t, key, claim.RoleArchitect)
		machine, found := rig.sup.Machine(token)
		if !found {
			t.Fatalf("no machine supervises %s", token)
		}
		waited := rig.runner.awaitsBootStart(ctx, machine.View(), "the role message")
		waits := waited != nil && strings.Contains(waited.Error(), "after the start the daemon's boot gives a claim the project release stopped")
		if waits != wantedStarts[key] || !waits && waited != nil {
			t.Errorf("a role message to the architect of %s: awaitsBootStart = %v; want it to wait for the architect's start: %t, as the release forecast says",
				key, waited, wantedStarts[key])
		}
	}
}

func TestProjectReleaseKeepsTheRecordedEndWhenTheForecastFails(t *testing.T) {
	t.Parallel()
	rig := newReleaseDeliveryRig(t)
	owner := stoppedByRelease(t, claim.RoleArchitect)
	rig.supervise(t, owner)
	stopped := store.ProjectReleaseClaim{Token: owner.Token, Tree: owner.Tree, Issue: owner.Issue,
		Role: owner.Role, Session: owner.Session, State: supervise.StateWorking}
	released := &releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore),
		finished: make(chan json.RawMessage, 1), stop: []store.ProjectReleaseClaim{stopped}}
	const fault = "the task roster forecast was unavailable"
	result := runRelease(t, released, rig.sup, &releasePods{}, func(r *projectReleaser) {
		r.bootLeaves = func(context.Context, []store.ProjectReleaseClaim) (bootForecast, error) {
			return bootForecast{}, errors.New(fault)
		}
	})
	if len(result.Claims) != 1 {
		t.Fatalf("release recorded %+v, want exactly the stopped architect", result.Claims)
	}
	got := result.Claims[0]
	if got.Token != owner.Token || got.Session != owner.Session || got.Ended != api.ReleasedClaimStopped {
		t.Errorf("release lost the recorded end of %s in session %s after a forecast failure: %+v", owner.Token, owner.Session, got)
	}
	if got.BootStarts || !got.BootStartUnknown || !strings.Contains(got.Detail, fault) {
		t.Errorf("release did not report the unread forecast separately: %+v", got)
	}
}

func testReleaseBootAtStoppedAcceptance(t *testing.T, scenario releaseBootScenario) {
	t.Helper()
	ctx := context.Background()
	architect := stoppedByRelease(t, claim.RoleArchitect)
	rig := newReleaseDeliveryRig(t, architect)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Accepting, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
	if scenario == releaseBootOlderStart {
		issue.Generation = 2
	}
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, rig.records, issue, phase.Accepting); err != nil {
			return err
		}
		return rig.records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: 0, AdmittedAt: rig.clock.Now()})
	}); err != nil {
		t.Fatalf("seed %s at the owner acceptance: %v", issue.Key, err)
	}
	openTree(t, rig.pool, "LEGION", issue.Tree)
	cfg := config.Config{Project: "LEGION", AdmissionCap: 2}
	engine, admission, handlers := composeWorkflow(rig.records, cfg, workflow.Config{Project: cfg.Project,
		Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, workflowtest.Core, rig.clock.Now, quietLogger())
	const task = "default"
	stop := intake.TaskStopped{Issue: issue.Key, Task: task, By: architect.Token, Generation: issue.Generation}
	if result, err := intake.ApplyFact(ctx, rig.pool, "test", "stop", stop, engine); err != nil || result.Refusal != nil {
		t.Fatalf("the stop of the owner acceptance = %+v, %v; want it taken", result.Refusal, err)
	}
	var held *record.Issue
	var stopped claim.Role
	if err := store.TransactWith(ctx, rig.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if held, err = rig.records.Issue(ctx, tx, issue.Key); err != nil || held == nil {
			return err
		}
		stopped, err = workflow.StoppedStepRole(ctx, rig.records, tx, *held, task)
		return err
	}); err != nil || held == nil || !record.HeldFor(*held, record.HoldTaskStopped) || held.Hold.From != phase.Accepting || stopped != "" {
		t.Fatalf("the premise: %s after the stop is %+v with its stopped step's role %q, %v; want it held from accepting for its stopped task, at no role's step",
			issue.Key, held, stopped, err)
	}
	if _, err := rig.pool.Exec(ctx, "delete from outbox"); err != nil {
		t.Fatalf("deliver the stop's rows: %v", err)
	}

	var boot *workflowRuntime
	listedRoot := dispatch.IssueSummary{Key: issue.Key, Title: issue.Title, Status: issue.Status, Rank: issue.Rank,
		HandedOver: true, Labels: []string{"legion"}, ResolvedRepo: issue.Repo, LastSeq: 1}
	liveRoot := listedRoot.Issue()
	liveRoot.Project = cfg.Project
	board := releaseBootDispatch{bootClaimDispatch: &bootClaimDispatch{outboxDispatch: &outboxDispatch{},
		listing: []dispatch.IssueSummary{listedRoot}, shown: map[string]dispatch.Issue{issue.Key: liveRoot}}}
	if scenario == releaseBootBacklogBeforePrediction {
		if held.Status != "in_progress" || !held.HandedOver {
			t.Fatalf("the daemon records %s with legion label %t, want in_progress with its label before prediction", held.Status, held.HandedOver)
		}
		board.updateStanding(issue.Key, "backlog", true)
	}
	rig.runner.dispatch = &board
	rig.sup.deps.CheckProcessStart = func(ctx context.Context, c supervise.Claim) error {
		if scenario == releaseBootBacklogBeforeProcess && c.Token == architect.Token {
			board.updateStanding(c.Issue, "backlog", true)
		}
		return boot.checkArchitectProcessStart(ctx, c)
	}
	machine := rig.supervise(t, architect)
	stopSet := []store.ProjectReleaseClaim{{Token: architect.Token, Tree: architect.Tree, Issue: architect.Issue, Role: architect.Role,
		Session: architect.Session, State: supervise.StateWorking}}
	predictsStart := func(t *testing.T, lines []api.ReleasedClaim) {
		t.Helper()
		want := scenario != releaseBootBacklogBeforePrediction
		if len(lines) != 1 || lines[0].Token != architect.Token || lines[0].Ended != api.ReleasedClaimStopped || lines[0].BootStarts != want {
			t.Errorf("the claim lines are %+v, want the architect's alone, ended project_release, with BootStarts=%t", lines, want)
		}
	}
	if _, err := rig.st.PutClaim(ctx, architect); err != nil {
		t.Fatalf("store the architect's claim as the release left it: %v", err)
	}
	t.Run("the dry run", func(t *testing.T) {
		r := testReleaser(ctx, &projectRelease{}, stoppedRecord{&releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), stop: stopSet}}, rig.sup,
			&releasePods{})
		r.bootLeaves = rig.runner.bootLeaves
		view, dry, err := r.Start(ctx, time.Second, true)
		if err != nil || dry || !view.DryRun {
			t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, dry, err)
		}
		predictsStart(t, view.Result.Claims)
	})
	t.Run("the release", func(t *testing.T) {
		released := &releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stopSet}
		predictsStart(t, runRelease(t, released, rig.sup, &releasePods{}, func(r *projectReleaser) { r.bootLeaves = rig.runner.bootLeaves }).Claims)
	})

	control := issue
	control.Key, control.Tree, control.Phase = "LEGION-209", "LEGION-209", phase.Admitted
	controlToken := mustClaimToken(t, control.Key, claim.RoleArchitect)
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, rig.records, control, control.Phase); err != nil {
			return err
		}
		if err := rig.records.PutSlot(ctx, tx, record.Slot{Issue: control.Key, Index: 1, AdmittedAt: rig.clock.Now()}); err != nil {
			return err
		}
		return rig.records.PutPhase(ctx, tx, record.PhaseRow{Issue: control.Key, Role: claim.RoleArchitect,
			Claim: controlToken, Entry: 2, EntryTask: "Take up the admitted root.", EntryRaisedAt: rig.clock.Now()})
	}); err != nil {
		t.Fatalf("seed the admitted root whose architect is owed an entry: %v", err)
	}
	openTree(t, rig.pool, cfg.Project, control.Tree)
	for _, key := range []string{issue.Key, control.Key} {
		if before := startRequestsOf(t, rig.pool, key); len(before) != 0 {
			t.Fatalf("%s has a start before boot: %+v", key, before)
		}
	}
	listedControl := dispatch.IssueSummary{Key: control.Key, Title: control.Title, Status: control.Status, Rank: control.Rank,
		HandedOver: true, Labels: []string{"legion"}, ResolvedRepo: control.Repo, LastSeq: 1}
	liveControl := listedControl.Issue()
	liveControl.Project = cfg.Project
	board.listing = append(board.listing, listedControl)
	board.shown[control.Key] = liveControl
	switch scenario {
	case releaseBootBacklogBeforeBoot, releaseBootBacklogAlreadyRecorded:
		board.updateStanding(issue.Key, "backlog", true)
	case releaseBootLabelRemoved:
		board.updateStanding(issue.Key, "in_progress", false)
	}
	if scenario == releaseBootBacklogAlreadyRecorded {
		held.Status, held.DispatchStatus, held.LastDispatchSeq = "backlog", "backlog", 2
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			return engine.WriteIssue(ctx, tx, *held)
		}); err != nil {
			t.Fatalf("record the Backlog move: %v", err)
		}
	}
	if scenario == releaseBootEditedWait {
		link := "dispatch://" + issue.Key + "/ask/changed"
		board.people = &dispatch.WorkflowPeople{
			Asks: []dispatch.WorkflowAsk{{ID: "changed", Link: link, Revision: 3, State: "open", WaitingOn: "human"}},
			Waits: []dispatch.WorkflowWait{{ID: "deadline", AskID: "changed", AskRevision: 3, Link: link, Current: true,
				Deadline: new(rig.clock.Now()), Declared: &dispatch.WorkflowPeopleSource{EventID: 42, Sequence: 4,
					Actor: dispatch.Actor{Kind: "session", ID: architect.Session}}}},
		}
	}
	boot = &workflowRuntime{pool: rig.pool, records: rig.records, bootStore: rig.st, dispatchProject: cfg.Project,
		engine: engine, admission: admission, handlers: handlers, log: quietLogger(), gatedSteps: engine.GatedSteps(),
		dispatch: board, taskIssues: &taskIssueQueue{client: board}, now: rig.clock.Now,
		caughtUp: map[string]struct{}{caughtUpKey(control): {}}}
	switch scenario {
	case releaseBootEditedWait:
		snapshot, err := board.WorkflowSnapshot(ctx, issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		if err := boot.reconcilePersonWaits(ctx, snapshot); err != nil {
			t.Fatalf("queue the architect's expired wait: %v", err)
		}
		before := startRequestsOf(t, rig.pool, issue.Key)
		if len(before) != 1 || before[0].WaitID == "" || before[0].Generation != held.GenerationOf("start", claim.RoleArchitect) {
			t.Fatalf("the expired wait queued %+v, want one start for the architect's current generation", before)
		}
		board.people.Asks[0].Revision++
	case releaseBootOlderStart:
		rig.enqueue(t, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
			Generation: held.GenerationOf("start", claim.RoleArchitect) - 1, Task: "An obsolete request"})
	}
	admission.UseTaskAdmission(board.WorkflowSnapshot, func(string) {})
	if err := boot.reconcileTaskAdmissionAtBoot(ctx); err != nil {
		t.Fatalf("native startup admission: %v", err)
	}
	if err := boot.catchUpAwaiting(ctx); err != nil {
		t.Fatalf("boot catch-up: %v", err)
	}
	for _, id := range []int64{1, 2} {
		if err := boot.booted(ctx, id); err != nil {
			t.Fatalf("boot %d: %v", id, err)
		}
	}
	if err := boot.repairOwnersAcceptances(ctx); err != nil {
		t.Fatalf("repair owner acceptances: %v", err)
	}
	controlStarts := startRequestsOf(t, rig.pool, control.Key)
	if len(controlStarts) != 1 || controlStarts[0].Entry != 2 {
		t.Fatalf("boot queued %+v for %s, want one start at entry 2", controlStarts, controlToken)
	}
	if of, err := controlStarts[0].ClaimOf(architect.Project, control.Key); err != nil || of != controlToken {
		t.Fatalf("the admitted root's start resolves to %s, %v, want %s", of, err, controlToken)
	}
	t.Logf("boot queued one start for %s at entry 2", controlToken)
	starts := startRequestsOf(t, rig.pool, issue.Key)
	if scenario == releaseBootEditedWait || scenario == releaseBootOlderStart {
		rig.sup.deps.Conns.(*fake.Conns).Register(architect.Token, fake.NewConn())
		rig.run(t)
		launches := 0
		for _, call := range rig.sup.deps.Runtime.(*fake.Runtime).Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect.Token {
				launches++
			}
		}
		if launches != 1 || len(starts) != 1 {
			t.Fatalf("boot of release-stopped %s had %d queued starts and %d runtime launches, want one of each; requests %+v",
				architect.Token, len(starts), launches, starts)
		}
		if got := machine.Claim(); got.Pending != nil {
			t.Fatalf("boot carried an obsolete delivery to %s: %+v", architect.Token, got.Pending)
		}
		return
	}
	if scenario == releaseBootBacklogAlreadyRecorded {
		if len(starts) != 0 {
			t.Fatalf("boot queued %+v for backlogged %s, want no starts", starts, architect.Token)
		}
	} else {
		if len(starts) != 1 || !starts[0].RuleResume || starts[0].ReleaseGeneration != architect.Generation {
			t.Fatalf("boot queued %+v for release-stopped %s, want one restart of generation %d", starts, architect.Token, architect.Generation)
		}
		if of, err := starts[0].ClaimOf(architect.Project, issue.Key); err != nil || of != architect.Token {
			t.Fatalf("the accepting root's start resolves to %s, %v, want %s", of, err, architect.Token)
		}
		t.Logf("boot queued one start for release-stopped %s held from acceptance", architect.Token)
	}

	rig.sup.deps.Conns.(*fake.Conns).Register(architect.Token, fake.NewConn())
	if scenario != releaseBootStaysInWorkflow {
		rig.run(t)
		shown, err := board.IssueRow(ctx, issue.Key)
		wantStatus, wantLabel := "backlog", true
		if scenario == releaseBootLabelRemoved {
			wantStatus, wantLabel = "in_progress", false
		}
		if err != nil || shown.Status != wantStatus || shown.HandedOver != wantLabel || shown.LastSeq != 2 {
			t.Fatalf("Dispatch after the change = %+v, %v, want status %s and legion label %t at revision 2", shown, err, wantStatus, wantLabel)
		}
		recorded, err := store.ReadOnly(ctx, rig.pool, "read the root whose move was missed", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
			return rig.records.Issue(ctx, tx, issue.Key)
		})
		wantRecorded := "in_progress"
		if scenario == releaseBootBacklogAlreadyRecorded {
			wantRecorded = "backlog"
		}
		if err != nil || recorded == nil || recorded.Status != wantRecorded || !recorded.HandedOver {
			t.Fatalf("daemon's issue = %+v, %v, want status %s with its legion label", recorded, err, wantRecorded)
		}
		for _, call := range rig.sup.deps.Runtime.(*fake.Runtime).Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect.Token {
				t.Fatalf("%s reached runtime %s after Dispatch stopped %s", architect.Token, call.Method, issue.Key)
			}
		}
		if scenario != releaseBootBacklogBeforeProcess && !machine.Claim().ProjectReleased() {
			t.Fatalf("after the outbox saw the stop, %s is %s without its release stop", architect.Token, machine.Claim().State)
		}
		t.Logf("Dispatch shows %s with legion label %t at revision %d, daemon records %s, and %s made no runtime start",
			shown.Status, shown.HandedOver, shown.LastSeq, recorded.Status, architect.Token)
		return
	}

	topic := notify.RoleTopicPrefix + string(architect.Token)
	rig.publisher.setAbsent(topic)
	rig.enqueue(t, record.RoleMessage{Role: string(architect.Token), Body: "CI settled at the head"})
	rig.waits(t, "while the boot's start brings the architect back")
	if got := machine.Claim(); got.State != supervise.StateLaunching || got.Locator == nil {
		t.Fatalf("after the boot's start the architect is %s with locator %+v, want a launching process", got.State, got.Locator)
	}
	rig.register(t, machine, architect)
	rig.ready(t, machine, architect)
	rig.publisher.setAbsent()
	rig.run(t)
	if attempts, delivered := rig.publisher.snapshot(); attempts != 1 || len(delivered) != 1 || delivered[0].topic != topic {
		t.Fatalf("once the architect is back: %d publish attempts delivered %+v, want the one publish to %s", attempts, delivered, topic)
	}
	if left := outboxRows(t, rig.pool); left != 0 {
		t.Fatalf("once the architect is back: outbox rows left = %d, want the row finished", left)
	}
}

func TestProjectReleaseBootDistinguishesIssueAbsenceFromABare404(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		code      string
		wantRetry bool
	}{
		{name: "bare 404", wantRetry: true},
		{name: "coded issue absence", code: dispatch.IssueNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			architect := stoppedByRelease(t, claim.RoleArchitect)
			rig := newReleaseDeliveryRig(t, architect)
			issue := record.Issue{Key: architect.Issue, Tree: architect.Tree, Project: "LEGION", Repo: "acme/widgets",
				DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: "Workflow", Rank: "U", Generation: architect.ServingGeneration,
				Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 1, HandedOver: true,
				Phase: phase.Held, Hold: &record.Hold{From: phase.Accepting, Reason: record.HoldTaskStopped}}
			putOutboxIssue(t, rig.pool, rig.records, issue)
			openTree(t, rig.pool, "LEGION", issue.Tree)
			if _, err := rig.st.PutClaim(ctx, architect); err != nil {
				t.Fatalf("store the released architect: %v", err)
			}
			machine := rig.supervise(t, architect)
			rig.sup.deps.Conns.(*fake.Conns).Register(architect.Token, fake.NewConn())

			var reads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodGet || (req.URL.Path != "/api/v2/issues/"+issue.Key && req.URL.Path != "/api/v1/issues/"+issue.Key) {
					t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL)
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				reads.Add(1)
				if tc.code == "" {
					http.NotFound(w, req)
					return
				}
				answerRefusal(w, http.StatusNotFound, tc.code, "issue not found")
			}))
			t.Cleanup(server.Close)
			rig.runner.dispatch = dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport, dispatch.Logs(quietLogger()))

			rig.enqueue(t, record.ReleaseStoppedStart(issue.Tree, claim.RoleArchitect, architect.Token, issue.GenerationOf("start", claim.RoleArchitect)))
			rig.run(t)
			if reads.Load() == 0 {
				t.Fatal("the outbox did not ask Dispatch for the released architect's issue")
			}
			row, present := readHeldRow(t, rig.pool, issue.Key)
			if tc.wantRetry {
				if !present || row.attempts != 1 || row.leased || !row.nextAt.After(rig.clock.Now()) || !strings.Contains(row.lastError, "404") {
					t.Errorf("outbox row present=%t, %v, want a released lease and one 404 attempt scheduled to retry", present, row)
				}
			} else if present {
				t.Errorf("outbox row remains after Dispatch confirmed the issue is missing: %v", row)
			}
			stored, found, err := rig.st.ClaimOfProject(ctx, architect.Project, architect.Token)
			if err != nil || !found || !stored.ProjectReleased() || !machine.Claim().ProjectReleased() {
				t.Fatalf("claim %s after Dispatch answered: stored %+v (found %t, %v), supervised %+v, want both still marked release-stopped",
					architect.Token, stored, found, err, machine.Claim())
			}
			for _, call := range rig.sup.deps.Runtime.(*fake.Runtime).Calls() {
				if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect.Token {
					t.Errorf("%s reached runtime %s after Dispatch answered 404", architect.Token, call.Method)
				}
			}
		})
	}
}

// The release's forecast and the boot decide a released root architect's restart by one rule: the release says the
// next boot starts the architect exactly where the boot queues its restart and the outbox launches it, also where the
// claim still names the tree its issue left.
func TestProjectReleaseForecastsTheBootsRestartOfEachReleasedRootArchitect(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newReleaseDeliveryRig(t)
	board := releaseBootDispatch{
		bootClaimDispatch: &bootClaimDispatch{outboxDispatch: &outboxDispatch{}, shown: map[string]dispatch.Issue{}},
	}
	rig.runner.dispatch = &board
	rows := []struct {
		name, key                       string
		noSession, stopHolds, rootStops bool
		earlierTree                     string
		bootStarts                      bool
	}{
		{name: "an architect that kept its session", key: "LEGION-208", bootStarts: true},
		{name: "an architect with no session", key: "LEGION-209", noSession: true},
		{name: "an architect a stop holds", key: "LEGION-210", stopHolds: true},
		{name: "the architect of a stopped root", key: "LEGION-211", rootStops: true},
		{name: "an architect whose issue became its own tree's root after its claim last started", key: "LEGION-212",
			earlierTree: "LEGION-112", bootStarts: true},
	}
	machines := map[string]*supervise.Machine{}
	of := map[string]int{}
	var stop []store.ProjectReleaseClaim
	for i, row := range rows {
		of[row.key] = i
		root := record.Issue{Key: row.key, Tree: row.key, Project: "LEGION", Title: "Implementing root",
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := seedIssueAt(ctx, tx, rig.records, root, root.Phase); err != nil {
				return err
			}
			if row.rootStops {
				if _, err := rig.records.MarkStoppedBy(ctx, tx, []string{row.key}, row.key, "session:operator"); err != nil {
					return err
				}
			}
			return rig.records.PutSlot(ctx, tx, record.Slot{Issue: row.key, Index: i, AdmittedAt: rig.clock.Now()})
		}); err != nil {
			t.Fatalf("seed %s (%s): %v", row.key, row.name, err)
		}
		openTree(t, rig.pool, root.Project, row.key)
		board.shown[row.key] = dispatch.Issue{Key: row.key, Project: root.Project, Status: root.Status, HandedOver: true, LastSeq: 1}
		owner := stoppedByRelease(t, claim.RoleArchitect)
		owner.Token, owner.Issue, owner.Tree = mustClaimToken(t, row.key, claim.RoleArchitect), row.key, row.key
		owner.Session, owner.SessionFile = "ses-architect-"+row.key, "/tmp/architect-"+row.key+".jsonl"
		if row.earlierTree != "" {
			openTree(t, rig.pool, root.Project, row.earlierTree)
			owner.Tree = row.earlierTree
		}
		if row.noSession {
			owner.Session, owner.SessionFile = "", ""
		}
		if row.stopHolds {
			owner.LastStartRow, owner.StoppedStartRow = 3, 7
		}
		if _, err := rig.st.PutClaim(ctx, owner); err != nil {
			t.Fatalf("store %s as the release left it: %v", owner.Token, err)
		}
		machines[row.key] = rig.supervise(t, owner)
		stop = append(stop, store.ProjectReleaseClaim{Token: owner.Token, Tree: owner.Tree, Issue: owner.Issue,
			Role: owner.Role, Session: owner.Session, State: supervise.StateWorking})
	}
	forecasts := func(t *testing.T, lines []api.ReleasedClaim) {
		t.Helper()
		if len(lines) != len(rows) {
			t.Fatalf("the release returned claims %+v, want one for each of the %d root architects", lines, len(rows))
		}
		for _, line := range lines {
			at, listed := of[line.Issue]
			if !listed || line.Ended != api.ReleasedClaimStopped || line.BootStarts != rows[at].bootStarts {
				t.Errorf("the line of %s is %+v, want it stopped by the release and BootStarts=%t", line.Issue, line, listed && rows[at].bootStarts)
			}
		}
	}
	t.Run("dry run", func(t *testing.T) {
		r := testReleaser(ctx, &projectRelease{}, stoppedRecord{&releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), stop: stop}},
			rig.sup, &releasePods{})
		r.bootLeaves = rig.runner.bootLeaves
		view, started, err := r.Start(ctx, time.Second, true)
		if err != nil || started || !view.DryRun {
			t.Fatalf("the dry run answered %+v, started %t, %v", view, started, err)
		}
		forecasts(t, view.Result.Claims)
	})
	t.Run("completed release", func(t *testing.T) {
		released := &releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stop}
		forecasts(t, runRelease(t, released, rig.sup, &releasePods{}, func(r *projectReleaser) { r.bootLeaves = rig.runner.bootLeaves }).Claims)
	})

	engine := workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	for i, id := range []string{"release-gate-boot-1", "release-gate-boot-2"} {
		if _, err := intake.ApplyFact(ctx, rig.pool, "daemon", id, intake.DaemonBooted{Boot: int64(i + 1)}, engine); err != nil {
			t.Fatalf("apply boot %s: %v", id, err)
		}
	}
	for _, row := range rows {
		starts := startRequestsOf(t, rig.pool, row.key)
		if len(starts) > 1 || (len(starts) == 1) != row.bootStarts {
			t.Errorf("boot queued %+v for %s (%s), want a restart: %t", starts, row.key, row.name, row.bootStarts)
		}
	}
	rig.run(t)
	for _, row := range rows {
		if got := machines[row.key].Claim(); (got.State == supervise.StateLaunching) != row.bootStarts ||
			row.bootStarts && got.Tree != row.key {
			t.Errorf("after the boot's starts ran, %s (%s) is %s on tree %s, want it launching on its issue's tree: %t",
				row.key, row.name, got.State, got.Tree, row.bootStarts)
		}
	}
}

// A forecast that cannot read one released root architect's start, as where Dispatch has not caught up with its issue,
// says of that architect alone that whether the next boot starts it is not known, with the reason, and still says
// whether the next boot starts each other claim.
func TestAReleaseForecastThatCannotReadOneRootArchitectStillForecastsTheOthers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newReleaseDeliveryRig(t)
	board := releaseBootDispatch{
		bootClaimDispatch: &bootClaimDispatch{outboxDispatch: &outboxDispatch{}, shown: map[string]dispatch.Issue{}},
	}
	rig.runner.dispatch = &board
	tokens := map[string]claim.Token{}
	var stop []store.ProjectReleaseClaim
	for i, key := range []string{"LEGION-208", "LEGION-209"} {
		root := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: "Implementing root", Repo: "acme/widgets",
			GitHubRepo: "acme/widgets", DefaultBranch: "main", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			Rank: "U", HandedOver: true}
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := seedIssueAt(ctx, tx, rig.records, root, root.Phase); err != nil {
				return err
			}
			return rig.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: i, AdmittedAt: rig.clock.Now()})
		}); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
		openTree(t, rig.pool, root.Project, key)
		board.shown[key] = dispatch.Issue{Key: key, Project: root.Project, Status: root.Status, HandedOver: true, LastSeq: 1}
		owner := stoppedByRelease(t, claim.RoleArchitect)
		owner.Token, owner.Issue, owner.Tree = mustClaimToken(t, key, claim.RoleArchitect), key, key
		if _, err := rig.st.PutClaim(ctx, owner); err != nil {
			t.Fatalf("store %s as the release left it: %v", owner.Token, err)
		}
		tokens[key] = owner.Token
		stop = append(stop, store.ProjectReleaseClaim{Token: owner.Token, Tree: owner.Tree, Issue: owner.Issue,
			Role: owner.Role, Session: owner.Session, State: supervise.StateWorking})
	}
	if _, err := rig.pool.Exec(ctx, `update issues set last_dispatch_seq = 2 where key = 'LEGION-209'`); err != nil {
		t.Fatalf("record a change of LEGION-209 that Dispatch's answer has not caught up with: %v", err)
	}
	forecast, err := rig.runner.bootLeaves(ctx, stop)
	if err != nil {
		t.Fatalf("the forecast = %v, want one that says which start it could not read", err)
	}
	if starts, why := forecast.starts(tokens["LEGION-208"]); !starts || why != "" {
		t.Errorf("the forecast of LEGION-208's architect = %t (%q), want the next boot to start it", starts, why)
	}
	if starts, why := forecast.starts(tokens["LEGION-209"]); starts || !strings.Contains(why, "current Dispatch status") {
		t.Errorf("the forecast of LEGION-209's architect = %t (%q), want not known, for its current Dispatch status", starts, why)
	}
}

func TestBootNativeMainScriptsTestAtTheHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	architect := stoppedByRelease(t, claim.RoleArchitect)
	rig := newReleaseDeliveryRig(t, architect)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Accepting, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, rig.records, issue, phase.Accepting); err != nil {
			return err
		}
		return rig.records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: 0, AdmittedAt: rig.clock.Now()})
	}); err != nil {
		t.Fatalf("seed %s at the owner acceptance: %v", issue.Key, err)
	}
	openTree(t, rig.pool, "LEGION", issue.Tree)
	cfg := config.Config{Project: "LEGION", AdmissionCap: 2}
	engine, admission, handlers := composeWorkflow(rig.records, cfg, workflow.Config{Project: cfg.Project,
		Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, workflowtest.Core, rig.clock.Now, quietLogger())
	const task = "default"
	stop := intake.TaskStopped{Issue: issue.Key, Task: task, By: architect.Token, Generation: issue.Generation}
	if result, err := intake.ApplyFact(ctx, rig.pool, "test", "stop", stop, engine); err != nil || result.Refusal != nil {
		t.Fatalf("the stop of the owner acceptance = %+v, %v; want it taken", result.Refusal, err)
	}
	var held *record.Issue
	var stopped claim.Role
	if err := store.TransactWith(ctx, rig.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if held, err = rig.records.Issue(ctx, tx, issue.Key); err != nil || held == nil {
			return err
		}
		stopped, err = workflow.StoppedStepRole(ctx, rig.records, tx, *held, task)
		return err
	}); err != nil || held == nil || !record.HeldFor(*held, record.HoldTaskStopped) || held.Hold.From != phase.Accepting || stopped != "" {
		t.Fatalf("the premise: %s after the stop is %+v with its stopped step's role %q, %v; want it held from accepting for its stopped task, at no role's step",
			issue.Key, held, stopped, err)
	}
	if _, err := rig.pool.Exec(ctx, "delete from outbox"); err != nil {
		t.Fatalf("deliver the stop's rows: %v", err)
	}

	machine := rig.supervise(t, architect)
	// The rig's supervisor keeps its claims in memory (outboxClaimStore), where the release reads them, while the
	// forecast and the boot read the claims table. In the daemon both are the one claims table, and the release's stop
	// set is read from it (store.projectReleaseStopSet), so the claim is there before the release: store the same claim
	// in the table too before the release.
	if _, err := rig.st.PutClaim(ctx, architect); err != nil {
		t.Fatalf("store the architect's claim as the release left it: %v", err)
	}
	// The daemon's outbox reads Dispatch through the client its boot lists issues with; the rig's outbox has none. Its
	// reads get the issue's row from the listing the boot reads below, and are recorded.
	subjectRow := dispatch.IssueSummary{Key: issue.Key, Title: issue.Title, Status: issue.Status, Rank: issue.Rank, HandedOver: true,
		Labels: []string{"legion"}, ResolvedRepo: issue.Repo, LastSeq: 1}
	issueReads := &listedIssueReads{outboxDispatch: &outboxDispatch{}, project: issue.Project, rows: []dispatch.IssueSummary{subjectRow}}
	rig.runner.dispatch = issueReads
	stopSet := []store.ProjectReleaseClaim{{Token: architect.Token, Tree: architect.Tree, Issue: architect.Issue, Role: architect.Role,
		Session: architect.Session, State: supervise.StateWorking}}
	startsIt := func(t *testing.T, lines []api.ReleasedClaim) {
		t.Helper()
		if len(lines) != 1 || lines[0].Token != architect.Token || lines[0].Ended != api.ReleasedClaimStopped || !lines[0].BootStarts {
			t.Errorf("the claim lines are %+v, want the architect's alone, ended project_release, which the next boot starts", lines)
		}
	}
	t.Run("the dry run", func(t *testing.T) {
		r := testReleaser(ctx, &projectRelease{}, stoppedRecord{&releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), stop: stopSet}}, rig.sup,
			&releasePods{})
		r.bootLeaves = rig.runner.bootLeaves
		view, dry, err := r.Start(ctx, time.Second, true)
		if err != nil || dry || !view.DryRun {
			t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, dry, err)
		}
		startsIt(t, view.Result.Claims)
	})
	t.Run("the release", func(t *testing.T) {
		released := &releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stopSet}
		startsIt(t, runRelease(t, released, rig.sup, &releasePods{}, func(r *projectReleaser) { r.bootLeaves = rig.runner.bootLeaves }).Claims)
	})

	control := issue
	control.Key, control.Tree, control.Phase = "LEGION-209", "LEGION-209", phase.Admitted
	controlToken := mustClaimToken(t, control.Key, claim.RoleArchitect)
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, rig.records, control, control.Phase); err != nil {
			return err
		}
		if err := rig.records.PutSlot(ctx, tx, record.Slot{Issue: control.Key, Index: 1, AdmittedAt: rig.clock.Now()}); err != nil {
			return err
		}
		return rig.records.PutPhase(ctx, tx, record.PhaseRow{Issue: control.Key, Role: claim.RoleArchitect,
			Claim: controlToken, Entry: 2, EntryTask: "Take up the admitted root.", EntryRaisedAt: rig.clock.Now()})
	}); err != nil {
		t.Fatalf("seed the admitted root whose architect is owed an entry: %v", err)
	}
	openTree(t, rig.pool, cfg.Project, control.Tree)
	stoppedClaims, err := store.ReadOnly(ctx, rig.pool, "read batch of project-release-stopped claims", func(ctx context.Context, tx pgx.Tx) ([]record.SuspendedClaim, error) {
		return rig.records.ProjectReleasedClaims(ctx, tx, architect.Project)
	})
	if err != nil || len(stoppedClaims) != 1 || stoppedClaims[0].Token != architect.Token {
		t.Fatalf("release-stopped census = %+v, %v; want the accepting root architect", stoppedClaims, err)
	}
	for _, key := range []string{issue.Key, control.Key} {
		if before := startRequestsOf(t, rig.pool, key); len(before) != 0 {
			t.Fatalf("%s has a start before boot: %+v", key, before)
		}
	}
	boot := &workflowRuntime{pool: rig.pool, records: rig.records, bootStore: rig.st, dispatchProject: cfg.Project,
		engine: engine, admission: admission, handlers: handlers, log: quietLogger()}
	listed := []dispatch.IssueSummary{
		subjectRow,
		{Key: control.Key, Title: control.Title, Status: control.Status, Rank: control.Rank, HandedOver: true,
			Labels: []string{"legion"}, ResolvedRepo: control.Repo, LastSeq: 1},
	}
	boot.dispatch = &bootClaimDispatch{outboxDispatch: &outboxDispatch{}, listing: listed}
	issueReads.listed(listed)
	boot.gatedSteps = engine.GatedSteps()
	boot.caughtUp = map[string]struct{}{caughtUpKey(control): {}}
	admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		for _, item := range listed {
			if item.Key == key {
				return dispatch.WorkflowSnapshot{Issue: key, Project: cfg.Project, Revision: item.LastSeq,
					Status: item.Status, Open: true, Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true}}, nil
			}
		}
		t.Errorf("native admission unexpectedly read %s", key)
		return dispatch.WorkflowSnapshot{}, nil
	}, func(string) {})
	if err := boot.reconcileTaskAdmissionAtBoot(ctx); err != nil {
		t.Fatalf("native startup admission: %v", err)
	}
	nativeControl := startRequestsOf(t, rig.pool, control.Key)
	nativeSubject := startRequestsOf(t, rig.pool, issue.Key)
	t.Logf("native startup listing included %d issues, produced %d admitted-root starts and %d accepting-root starts", len(listed), len(nativeControl), len(nativeSubject))
	if len(nativeControl) != 1 || nativeControl[0].Entry != 2 {
		t.Fatalf("native startup did not produce the admitted architect control at entry 2: %+v", nativeControl)
	}
	if err := boot.booted(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := boot.repairOwnersAcceptances(ctx); err != nil {
		t.Fatalf("repair owner acceptances: %v", err)
	}
	controlStarts := startRequestsOf(t, rig.pool, control.Key)
	starts := startRequestsOf(t, rig.pool, issue.Key)
	t.Logf("release-stopped claims: %+v; starts of the admitted root: %+v; starts of the accepting root: %+v",
		stoppedClaims, controlStarts, starts)
	if len(controlStarts) != 1 || controlStarts[0].Entry != 2 {
		t.Fatalf("the boot's starts of the admitted root = %+v, want one start for architect entry 2", controlStarts)
	}
	if of, err := controlStarts[0].ClaimOf(architect.Project, control.Key); err != nil || of != controlToken {
		t.Fatalf("the admitted root's start resolves to %s, %v, want %s", of, err, controlToken)
	}
	if len(starts) != 1 || !starts[0].RuleResume {
		t.Fatalf("the boot's starts of the accepting root = %+v, want one architect start resumed by rule", starts)
	}
	if of, err := starts[0].ClaimOf(architect.Project, issue.Key); err != nil || of != architect.Token {
		t.Fatalf("the accepting root's start resolves to %s, %v, want %s", of, err, architect.Token)
	}

	topic := notify.RoleTopicPrefix + string(architect.Token)
	rig.publisher.setAbsent(topic)
	readsBefore := issueReads.readsOf(issue.Key)
	rig.enqueue(t, record.RoleMessage{Role: string(architect.Token), Body: "CI settled at the head"})
	rig.sup.deps.Conns.(*fake.Conns).Register(architect.Token, fake.NewConn())
	rig.waits(t, "while the boot's start brings the architect back")
	if got := machine.Claim(); got.State != supervise.StateLaunching {
		t.Fatalf("after the boot's start the architect is %s, want it launching", got.State)
	}
	if reads := issueReads.readsOf(issue.Key); reads <= readsBefore {
		t.Fatalf("the outbox launched the architect with %d reads of %s from Dispatch since the boot, want the reads its start makes",
			reads-readsBefore, issue.Key)
	}
	rig.register(t, machine, architect)
	rig.ready(t, machine, architect)
	rig.publisher.setAbsent()
	rig.run(t)
	if attempts, delivered := rig.publisher.snapshot(); attempts != 1 || len(delivered) != 1 || delivered[0].topic != topic {
		t.Fatalf("once the architect is back: %d publish attempts delivered %+v, want the one publish to %s", attempts, delivered, topic)
	}
	if left := outboxRows(t, rig.pool); left != 0 {
		t.Fatalf("once the architect is back: outbox rows left = %d, want the row finished", left)
	}
}
