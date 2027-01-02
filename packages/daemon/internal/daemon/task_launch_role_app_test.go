package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestTaskLaunchCredentialsUseTheAuthoredRoleForTheExactIssue(t *testing.T) {
	t.Parallel()
	prompt := "Build the generated client."
	const role claim.Role = "generator"
	ctx := withTaskLaunch(t.Context(), taskLaunchSpec{
		Snapshot:   dispatch.WorkflowSnapshot{Issue: "LEGION-209"},
		Definition: dispatch.WorkflowTask{Role: string(role), Type: "implementation", RolePrompt: &prompt},
	})
	apps := roleApps(nil)
	if app, err := apps.Of(ctx, "LEGION-209", role); err != nil || app != appauth.Implement {
		t.Fatalf("authored implementation app = %s, %v, want implementation credentials", app, err)
	}
	for _, scope := range []struct {
		issue string
		role  claim.Role
	}{{"LEGION-210", role}, {"LEGION-209", "other-generator"}} {
		if app, err := apps.Of(ctx, scope.issue, scope.role); !errors.Is(err, appauth.ErrRoleNotDefined) {
			t.Fatalf("app for %s role %s = %s, %v, want the ordinary role lookup", scope.issue, scope.role, app, err)
		}
	}
	if app, err := apps.Of(ctx, "LEGION-209", claim.RoleReviewer); err != nil || app != appauth.Review {
		t.Fatalf("built-in reviewer app = %s, %v, want review credentials", app, err)
	}
}

func TestOutsideTaskCredentialsUseTheSelectedOriginalRepositoryRole(t *testing.T) {
	t.Parallel()
	const issue, team = "SOURCE-1", "TEAM-2"
	const role claim.Role = "source-checker"
	launch := taskLaunchSpec{
		Snapshot: dispatch.WorkflowSnapshot{Issue: issue}, WorkerIssue: team, Outside: true,
		Definition:     dispatch.WorkflowTask{Role: string(role)},
		RepositoryRole: &stepplan.PlanRole{Name: string(role), Type: stepplan.TypeReview},
	}
	apps := roleApps(func(context.Context, string, claim.Role) (record.PlanRole, bool, error) {
		return record.PlanRole{Role: string(role), Type: stepplan.TypeImplementation}, true, nil
	})
	ctx := withTaskLaunch(t.Context(), launch)
	if app, err := apps.Of(ctx, team, role); err != nil || app != appauth.Review {
		t.Fatalf("App for the exact original repository role = %s, %v, want review credentials", app, err)
	}
	if app, err := apps.Of(ctx, issue, role); err != nil || app != appauth.Implement {
		t.Fatalf("App for another issue = %s, %v, want the ordinary lookup", app, err)
	}
	launch.RepositoryRole = nil
	ctx = withTaskLaunch(t.Context(), launch)
	if app, err := apps.Of(ctx, team, role); !errors.Is(err, appauth.ErrRoleNotDefined) {
		t.Fatalf("App for the missing outside repository role = %s, %v, want refusal before minting credentials", app, err)
	}
}

func TestOutsideTaskCredentialAuthorityUsesTheOriginalLaunch(t *testing.T) {
	t.Parallel()
	const role claim.Role = "source-checker"
	const issue, team, task = "ACME-1", "OTHER-1", "ACME-1/plan-md#work@1"
	saved := store.SavedTaskLaunch{
		TaskLaunch:      claim.TaskLaunch{Issue: issue, Task: task, Attempt: "attempt", Launch: 2},
		TaskLaunchProof: claim.TaskLaunchProof{TeamRun: "team-run", BindingID: "binding"},
		Session:         "session",
	}
	for _, tc := range []struct {
		name   string
		change func(*dispatch.WorkflowSnapshot)
	}{
		{"current", nil},
		{"revoked", func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Current = false }},
		{"missing original", func(s *dispatch.WorkflowSnapshot) { s.Attempts = nil }},
		{"missing role", func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Launches[0].RoleType = "" }},
		{"obsolete binding", func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Launches[0].BindingID = "old" }},
		{"ambiguous original", func(s *dispatch.WorkflowSnapshot) { s.Attempts = append(s.Attempts, s.Attempts[0]) }},
		{"ambiguous launch", func(s *dispatch.WorkflowSnapshot) {
			a := &s.Attempts[0]
			a.Launches = append(a.Launches, a.Launches[0])
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := ghrepo.MustParse("acme/source")
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Open: true,
				Tasks: []dispatch.WorkflowTaskSlot{{Key: task, Attempt: saved.Attempt, TeamRun: saved.TeamRun}},
				Attempts: []dispatch.WorkflowAttempt{{
					ID: saved.Attempt, Current: true, TaskKey: task, TeamRun: saved.TeamRun, TeamIssue: team, TeamProject: "OTHER",
					Definition: dispatch.WorkflowTask{Role: string(role), Type: "implementation"},
					Launches: []dispatch.WorkflowLaunch{{
						Number: 2, Session: saved.Session, BindingID: saved.BindingID,
						RoleType: string(stepplan.TypeReview), Placement: &report.Placement{Repository: source.String()},
					}},
				}},
			}
			if tc.change != nil {
				tc.change(&snapshot)
			}
			got, err := originalTaskLease(snapshot, saved, team, "OTHER", role, "implementation")
			if tc.change != nil {
				if got != nil || !errors.Is(err, store.ErrTaskCustodyChanged) {
					t.Fatalf("retired or ambiguous authority returned %+v, %v", got, err)
				}
				return
			}
			want := appauth.OutsideTaskLease{
				Repository: source, Role: role, Planned: appauth.Planned{Defines: true, Type: stepplan.TypeReview},
				BindingID: saved.BindingID,
			}
			if err != nil || got == nil || *got != want {
				t.Fatalf("current original authority = %+v, %v, want %+v", got, err, want)
			}
			snapshot.Attempts[0].Definition.Attests = []string{"build"}
			snapshot.Attempts[0].Launches[0].RoleType = taskBindingRoleType(snapshot.Attempts[0].Definition, "implementation")
			got, err = originalTaskLease(snapshot, saved, team, "OTHER", role, "implementation")
			want.Planned.Type = stepplan.TypeImplementation
			if err != nil || got == nil || *got != want {
				t.Fatalf("marked attester authority = %+v, %v, want the configured session role %+v", got, err, want)
			}
			t.Run("rollback renewal", func(t *testing.T) {
				lease, err := originalTaskLease(snapshot, saved, team, "OTHER", role, "")
				if err != nil || lease == nil || lease.BindingID != saved.BindingID || lease.Repository != source {
					t.Fatalf("the rolled-back credential read lost the original binding or repository: %+v, %v", lease, err)
				}
				profile, err := lease.RepositoryRole()
				if err != nil || profile.App != appauth.Review || profile.Profile != string(claim.RoleArchitect) {
					t.Fatalf("the saved checker binding cannot renew its review credential: %+v, %v", profile, err)
				}
				lease.Planned.Type = "reviewing"
				if _, err := lease.RepositoryRole(); !errors.Is(err, appauth.ErrUnknownRoleType) {
					t.Fatalf("the unsupported spelling must fail credential renewal, got %v", err)
				}
			})
		})
	}
	for _, tc := range []struct {
		name     string
		role     claim.Role
		taskID   string
		kind     stepplan.Type
		roleType string
	}{
		{"authored role called retro", claim.RoleRetro, "retro", stepplan.TypeImplementation, "implementation"},
		{"generated retro", claim.RoleRetro, "generated/retro/1/work", stepplan.TypeReview, ""},
		{"present custom type", "auditor", "audit", "security", "security"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := ghrepo.MustParse("acme/source")
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Open: true,
				Tasks: []dispatch.WorkflowTaskSlot{{Key: task, Attempt: saved.Attempt, TeamRun: saved.TeamRun}},
				Attempts: []dispatch.WorkflowAttempt{{
					ID: saved.Attempt, Current: true, TaskKey: task, TeamRun: saved.TeamRun, TeamIssue: team, TeamProject: "OTHER",
					Definition: dispatch.WorkflowTask{ID: tc.taskID, BlockID: tc.taskID, Role: string(tc.role)},
					Launches: []dispatch.WorkflowLaunch{{
						Number: 2, Session: saved.Session, BindingID: saved.BindingID,
						RoleType: tc.roleType, Placement: &report.Placement{Repository: source.String()},
					}},
				}},
			}
			got, err := originalTaskLease(snapshot, saved, team, "OTHER", tc.role, "")
			want := appauth.OutsideTaskLease{
				Repository: source, Role: tc.role, Planned: appauth.Planned{Defines: true, Type: tc.kind},
				BindingID: saved.BindingID,
			}
			if err != nil || got == nil || *got != want {
				t.Fatalf("current original authority = %+v, %v, want %+v", got, err, want)
			}
		})
	}
}

func TestOutsideTaskCredentialAuthoritySurvivesAnAdoptedLegacyProcess(t *testing.T) {
	ctx := t.Context()
	st, rig := taskCustodyTestStore(t), newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	life, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	team, err := st.ReserveTaskTake(ctx, custodyTestIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	const source, task = "SOURCE-11", "build"
	take, err := st.ReserveOutsideTaskTake(ctx, custodyTestIssue, team.TeamRun, source, task, 7,
		`{"team_issue":"LEGION-209","capability":{"repository":"owner/repository","role":"implementer"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	worker, machine, _ := readyExecutionWorker(t, rig, life.Epoch, "credential-original")
	held := machine.Claim()
	if held.Locator == nil || held.Session == "" || held.Locator.OutsideTask {
		t.Fatalf("the control needs the registered legacy process without a marker: %+v", held)
	}
	key := claim.TaskLaunch{Issue: source, Task: task, Attempt: custodyTestAttempt, Launch: 1}
	saved, err := st.ReserveTaskLaunch(ctx, key, team.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.BindTaskProcess(ctx, saved, held.Generation); err != nil {
		t.Fatal(err)
	}
	var reads, eligibility atomic.Int64
	var revoked, folded, stopped, unserved atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/internal/issues/"+source+"/workflow", func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		view := dispatch.WorkflowSnapshot{Issue: source, Project: "SOURCE", Open: !folded.Load(),
			Tasks: []dispatch.WorkflowTaskSlot{{Key: task, Attempt: custodyTestAttempt, TeamRun: team.TeamRun}},
			Attempts: []dispatch.WorkflowAttempt{{
				ID: custodyTestAttempt, Current: !revoked.Load(), TaskKey: task, TeamRun: team.TeamRun,
				TeamIssue: custodyTestIssue, TeamProject: "LEGION", Definition: dispatch.WorkflowTask{Role: string(held.Role)},
				Launches: []dispatch.WorkflowLaunch{{
					Number: 1, Session: held.Session, BindingID: saved.BindingID,
					Placement: &report.Placement{Repository: "owner/repository"},
				}},
			}},
		}
		if err := json.NewEncoder(w).Encode(view); err != nil {
			t.Error(err)
		}
	})
	mux.HandleFunc("GET /api/internal/issues/"+source+"/runs/"+custodyTestAttempt+"/launches/1", func(w http.ResponseWriter, r *http.Request) {
		eligibility.Add(1)
		if r.Header.Get("X-Dispatch-Task-Session") != held.Session || r.Header.Get("X-Dispatch-Task-Team") != team.TeamRun ||
			r.Header.Get("X-Dispatch-Task-Binding") != saved.BindingID || r.URL.Query().Get("task") != task {
			t.Errorf("the launch authority read names another launch: %v %s", r.Header, r.URL)
		}
		if unserved.Load() {
			answerNoRoute(w, r)
			return
		}
		if stopped.Load() {
			http.Error(w, `{"code":"RUN_REPORT_STALE","error":"the launch may not work on the task any more"}`, http.StatusConflict)
			return
		}
		if err := json.NewEncoder(w).Encode(report.TaskLaunchEligibility{Eligible: true}); err != nil {
			t.Error(err)
		}
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	open := func() *workflowRuntime {
		return &workflowRuntime{bootStore: st, dispatch: dispatch.New(server.URL, 1, server.Client().Transport), dispatchProject: "LEGION"}
	}
	if got, err := open().outsideTaskLease(ctx, *held.Locator); got != nil || !errors.Is(err, store.ErrTaskCustodyChanged) || reads.Load() != 0 {
		t.Fatalf("before launch registration: authority %+v, reads %d, err %v", got, reads.Load(), err)
	}
	if err := st.RecordTaskSession(ctx, saved, held.Session); err != nil {
		t.Fatal(err)
	}
	restarted := open()
	got, err := restarted.outsideTaskLease(ctx, *held.Locator)
	if err != nil || got == nil || got.Repository.String() != "owner/repository" || got.Role != held.Role || got.BindingID != saved.BindingID || eligibility.Load() != 1 {
		t.Fatalf("after adoption: authority %+v after %d launch reads, want the original repository, role %s and binding %s: %v", got, eligibility.Load(), held.Role, saved.BindingID, err)
	}
	folded.Store(true)
	if got, err := restarted.outsideTaskLease(ctx, *held.Locator); err != nil || got == nil || got.Repository.String() != "owner/repository" || got.Role != held.Role {
		t.Fatalf("after a fold that Dispatch says retains the launch: authority %+v, %v", got, err)
	}
	stopped.Store(true)
	if got, err := restarted.outsideTaskLease(ctx, *held.Locator); got != nil || !errors.Is(err, store.ErrTaskCustodyChanged) || eligibility.Load() != 3 {
		t.Fatalf("after the team stopped: authority %+v after %d launch reads, err %v", got, eligibility.Load(), err)
	}
	stopped.Store(false)
	revoked.Store(true)
	if got, err := restarted.outsideTaskLease(ctx, *held.Locator); got != nil || !errors.Is(err, store.ErrTaskCustodyChanged) || reads.Load() != 4 {
		t.Fatalf("after revocation: authority %+v, reads %d, err %v", got, reads.Load(), err)
	}
	revoked.Store(false)
	unserved.Store(true)
	if got, err := restarted.outsideTaskLease(ctx, *held.Locator); got != nil || !dispatch.NoRoute(err) || errors.Is(err, store.ErrTaskCustodyChanged) {
		t.Fatalf("at a Dispatch without the read of a launch: authority %+v, %v; want its NO_ROUTE, which ends no launch's right to work", got, err)
	}
}
