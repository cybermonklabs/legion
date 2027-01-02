//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type publicTakeRuntime struct {
	*composedWorkerRuntime
}

func (publicTakeRuntime) TaskPodPlacement(_ context.Context, _ string, _ claim.Agent, role claim.Role) (string, runtime.PodLack, error) {
	return "take-worker-pod", runtime.PodLack{Role: role == claim.RoleImplementer}, nil
}

func composedPublicTake(t *testing.T) {
	f := prepareDaemonTemplateAlongside(t, func() *composedOutside {
		return newComposedOutside(t, "public-take")
	})
	app := f.sourceApp(f.home, f.other)
	f.decorateRuntime = func(rig *personHandoverRig, rt *composedWorkerRuntime) runtime.Runtime {
		if rig == f.other {
			return publicTakeRuntime{composedWorkerRuntime: rt}
		}
		return rt
	}
	const sourceRepoID int64 = 81
	repoID := f.publicTakeRepositoryID()
	if repoID != sourceRepoID {
		t.Fatalf("registered source repository ID = %d, want %d", repoID, sourceRepoID)
	}
	f.home.boot()
	f.other.boot()
	first := f.team(f.other, "First contender for the original work")
	second := f.team(f.home, "Second contender for the original work")
	former := f.team(f.other, "Team whose planning authority will expire")

	source := composedOutsideRaceSource(t, f, first, second)
	f.home.approve(source.PrimaryArtifactID)
	const work = "work"
	plan := f.ownerPlan("source-plan", source.Key, f.document(source.Key, work), 1, composedOutsideTask(work))
	ready := f.workflow("ready-before-trials", source.Key).slot(t, work)
	if !ready.Ready || ready.Attempt != "" || ready.TeamRun != "" {
		t.Fatalf("the original task was not ready without a holder: %+v", ready)
	}

	for _, trial := range []struct {
		name, code       string
		upstream, status int
	}{
		{"missing-role", "TASK_TAKE_REFUSED", 0, http.StatusConflict},
		{"repository-404", "TASK_TAKE_REFUSED", http.StatusNotFound, http.StatusConflict},
		{"repository-403", "TASK_TAKE_REFUSED", http.StatusForbidden, http.StatusConflict},
		{"repository-503", "TASK_TAKE_UNAVAILABLE", http.StatusServiceUnavailable, http.StatusServiceUnavailable},
	} {
		app.repositoryStatus.Store(int32(trial.upstream))
		before := app.refusals.Load()
		status, body, takes := f.requestDaemonTake(trial.name, first, source.Key, ready)
		if trial.upstream != 0 && app.refusals.Load() <= before {
			t.Fatalf("%s reached no authenticated repository read", trial.name)
		}
		view := f.workflow(trial.name+"-custody", source.Key)
		slot := view.slot(t, work)
		attempts := publicTakeAttempts(t, view, ready.Key)
		var failure api.Failure
		if trial.upstream == http.StatusForbidden || trial.upstream == http.StatusNotFound {
			if slot.Attempt != "" || len(attempts) != 0 {
				t.Fatalf("%s gave the hidden repository a grant: %+v", trial.name, attempts)
			}
		}
		if status != trial.status || json.Unmarshal(body, &failure) != nil || failure.Code != trial.code {
			t.Fatalf("%s: Take answered HTTP %d %s, want HTTP %d %s", trial.name, status, body, trial.status, trial.code)
		}
		if trial.upstream == 0 && !strings.Contains(failure.Error, "worker pod lacks implementer") {
			t.Fatalf("Take did not name the missing implementer role: %s", failure.Error)
		}
		for _, rig := range []*personHandoverRig{f.home, f.other} {
			f.noWorker(rig, source.Key, trial.name+" started a worker in "+rig.cfg.Project)
		}
		if len(takes) != 0 || len(attempts) != 0 || !slot.Ready || slot.Attempt != "" || slot.TeamRun != "" {
			t.Fatalf("%s changed unheld custody: slot %+v, attempts %+v, signed requests %+v", trial.name, slot, attempts, takes)
		}
		if trial.upstream == 0 {
			f.decorateRuntime = nil
			f.other.restart()
		}
	}
	app.repositoryStatus.Store(0)

	head := f.gitHome.Commit(t, "original-work", map[string]string{"result.txt": "original work\n"}, "Produce original work")
	facts := report.Facts{Summary: "Finish the original task", Commit: head, Body: `{}`}
	oldGrant := f.requireDaemonTaskTake("previous-worker-grant", former, source.Key, ready)
	old := f.worker(former.rig, source.Key, claim.RoleImplementer)
	if old.start.Attempt != oldGrant.Attempt || old.start.TeamIssue != former.issue || old.start.Task != ready.Key {
		t.Fatalf("previous worker did not receive its original task grant: %+v, grant %+v", old.start, oldGrant)
	}
	f.releasePlan("expire-previous-team-authority", former, former.issue)
	obsolete := facts
	obsolete.Summary = "Report from the released team"
	f.requireObsoletePublicTakeReport(old, obsolete)
	beforeRelease := publicTakeAttempts(t, f.workflow("after-obsolete-report", source.Key), ready.Key)
	if len(beforeRelease) != 1 || beforeRelease[0].ID != oldGrant.Attempt || beforeRelease[0].Report != nil {
		t.Fatalf("obsolete report changed the original task's recorded result: %+v", beforeRelease)
	}
	former.rig.setStatus(former.issue, "backlog")
	ready = testwait.Until(t, "the previous team to release the original task", func() (composedOutsideSlot, bool) {
		slot := f.workflow("reopened-original", source.Key).slot(t, work)
		return slot, slot.Ready && slot.Attempt == "" && slot.TeamRun == ""
	})

	grant := raceComposedOutsideCloseTakes(t, f, source.Key, ready, first, second)
	worker := f.worker(first.rig, source.Key, claim.RoleImplementer, old.start.Claim)
	view := f.workflow("winning-worker", source.Key)
	held := view.slot(t, work)
	f.assertStart(worker, source.Key, held)
	if held.TeamRun != first.run || held.Attempt != grant.Attempt || worker.start.TeamIssue != first.issue || worker.start.Attempt == old.start.Attempt {
		t.Fatalf("the new process did not start the signed winning grant: slot %+v, grant %+v, process %+v", held, grant, worker.start)
	}
	attempts := publicTakeAttempts(t, view, ready.Key)
	if len(attempts) != 2 || !slices.ContainsFunc(attempts, func(a dispatch.WorkflowAttempt) bool {
		return !a.Current && a.ID == old.start.Attempt && a.Report == nil
	}) || !slices.ContainsFunc(attempts, func(a dispatch.WorkflowAttempt) bool {
		return a.Current && a.ID == grant.Attempt && a.TeamRun == first.run && a.TeamIssue == first.issue && a.TeamProject == first.rig.cfg.Project
	}) {
		t.Fatalf("the two claimants did not leave exactly one new grant in the winning team: %+v", attempts)
	}
	if place := composedLaunchPlacement(t, view, worker); place.Repository != composedSourceRepo || place.RepositoryID != repoID {
		t.Fatalf("the original task used repository %s ID %d, want %s ID %d", place.Repository, place.RepositoryID, composedSourceRepo, repoID)
	}
	var winnerStarts int
	for _, launch := range f.workerRuntimes[first.rig].launchesFor(source.Key) {
		if launch.attempt == grant.Attempt {
			winnerStarts++
		}
	}
	if winnerStarts != 1 {
		t.Fatalf("the winning daemon launched %d processes for attempt %s, want one", winnerStarts, grant.Attempt)
	}
	f.noWorker(second.rig, source.Key, "the losing daemon started the original task")

	wrong := f.registerRole(first.rig, "unassigned-"+uuid.NewString(), worker.start.Generation)
	receipt := f.report(worker, facts, wrong)
	f.completed("recorded-original-result", source.Key, worker, receipt)
	f.sourceUnchanged(source)
	if view := f.workflow("result-stays-on-selected-plan", source.Key); view.Plan == nil || view.Plan.ID != plan || view.slot(t, work).Attempt != worker.start.Attempt {
		t.Fatalf("the report changed the selected plan or result attempt of the original task: %+v", view)
	}
	f.noWorker(second.rig, source.Key, "the losing daemon started a worker after the accepted report")
	f.finish([]composedWorkerStart{worker.start}, []report.Receipt{receipt})
}

func (f *composedOutside) publicTakeRepositoryID() int64 {
	t := f.t
	t.Helper()
	status, response := dispatchAnswerAs(t, f.board.base, http.MethodPatch, "/api/v2/projects/"+f.home.cfg.Project,
		map[string]any{"default_repository": composedSourceRepo}, asPerson)
	var project struct {
		Key        string `json:"key"`
		Repository string `json:"default_repository"`
	}
	if status != http.StatusOK || json.Unmarshal(response, &project) != nil || project.Key != f.home.cfg.Project || project.Repository != composedSourceRepo {
		t.Fatalf("register the original repository: HTTP %d %s", status, response)
	}
	pool, err := pgxpool.New(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var repoID int64
	if err := pool.QueryRow(t.Context(), `select coalesce((select repository_id from project_repository_ids
		where project = $1 and repo = $2), 0)`, project.Key, project.Repository).Scan(&repoID); err != nil {
		t.Fatal(err)
	}
	composedCapture(t, f.name+"-registered-repository.json", map[string]any{"project": project.Key, "repository": project.Repository, "id": repoID})
	return repoID
}

func publicTakeAttempts(t *testing.T, view composedOutsideWorkflow, task string) []dispatch.WorkflowAttempt {
	t.Helper()
	var attempts []dispatch.WorkflowAttempt
	for _, raw := range view.Attempts {
		var attempt dispatch.WorkflowAttempt
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatal(err)
		}
		if attempt.TaskKey == task {
			attempts = append(attempts, attempt)
		}
	}
	return attempts
}

func (f *composedOutside) requireObsoletePublicTakeReport(worker composedWorker, facts report.Facts) {
	t := f.t
	t.Helper()
	role := worker.role
	transport, err := composedRoleTransport(f.broker.URL, role.session, getenvOf(map[string]string{
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: role.subject,
		cipherclient.KeyDirVar:           role.keyDir,
	}))
	if err != nil {
		t.Fatal(err)
	}
	answer := f.callKeyedWith(&http.Client{Transport: transport}, "obsolete-worker-report", http.MethodPut,
		fmt.Sprintf("/api/v2/issues/%s/runs/%s/reports", worker.start.Issue, worker.start.Attempt), uuid.NewString(),
		report.Submission{Launch: worker.start.Launch, BindingID: worker.start.BindingID, Facts: facts}, http.StatusConflict)
	var refusal api.Failure
	if json.Unmarshal(answer, &refusal) != nil || refusal.Code != "RUN_REPORT_CONFLICT" {
		t.Fatalf("the obsolete worker received the wrong report refusal: %s", answer)
	}
}
