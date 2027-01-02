//go:build twobuild && retainedmergerrollback

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestThePreviousDispatchReadsARetainedMergerAfterRollback(t *testing.T) {
	t.Parallel()
	const workerEnvironment = "DISPATCH_TEST_RETAINED_MERGER_WORKER"
	const workerReady = "the bound merger worker is ready"
	if os.Getenv(workerEnvironment) == "1" {
		fmt.Println(workerReady)
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		return
	}
	if os.Getenv(previousBuildVariable) == "" {
		t.Fatal("the retained merger rollback needs the pinned previous Dispatch build")
	}
	previous := openPinnedBuild(t, previousBuildVariable, releaseOneRelease, "supported previous Dispatch", "RELEASE_ONE_BASE_COMMIT")
	if !previous.earlier {
		t.Fatal("the rollback control must not use the candidate as its previous reader")
	}
	builds := newTwoBuildsOf(t, previous)
	current := builds.startCurrent(t, nil)
	rig := testserver.NewTaskWorkflowRigOnStore(t, builds.database)
	rig.HoldSettlementRepository(t)
	issue, team := rig.Issue.Key, uuid.NewString()
	fixture := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: team}
	const repo, number, head, merge = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, apitest.LifecycleNextHead
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	apitest.WriteHead(t, builds.database, repo, number, head, "open", issue)
	apitest.VerifyFixturePullRepository(t, builds.database, repo, number)
	apitest.SeedExec(t, builds.database, "the protected branch", `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`, repo, strings.Repeat("b", 40))

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestThePreviousDispatchReadsARetainedMergerAfterRollback$", "-test.v")
	cmd.Env = []string{workerEnvironment + "=1"}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	child := cmdtest.Start(t, "retained merger worker", cmd)
	t.Cleanup(func() { _ = input.Close() })
	child.WaitForOutput(t, workerReady)
	worker := rig.Worker(t, fmt.Sprintf("session-retained-merger-%d", child.Cmd.Process.Pid))
	producer := rig.Worker(t, "session-retained-producer")
	work, merger, binding := uuid.NewString(), uuid.NewString(), uuid.NewString()
	legacy, importID, plan := "converted-"+uuid.NewString(), uuid.NewString(), uuid.NewString()
	placement := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: repo, Revision: head, PullRequest: number,
		RepositoryID: repositoryID, PullID: pullID}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID, "team_run": team,
		"plan": map[string]any{"id": plan, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "work", "role": "implementer", "merges": true},
			{"id": legacy, "role": "merger", "merges": false, "repository": repo, "pull_request": number},
		}},
		"attempts": []map[string]any{
			{"id": work, "task": "work", "team_run": team, "current": true, "legacy_task": "default", "decision": "pass",
				"launches": []map[string]any{{"number": 1, "session": producer.Token, "retired": true, "binding_id": uuid.NewString(),
					"agent_key": "legion-retained-producer", "placement": placement}},
				"report": report.Receipt{Issue: issue, Run: work, Launch: 1, Session: producer.Token, ID: uuid.NewString(), Status: report.Applied,
					Facts: report.Facts{Summary: "The retained change", Verdict: "pass", Commit: head,
						PullRequest: &report.ResultPullRequest{Repository: repo, Number: number}}}},
			{"id": merger, "task": legacy, "team_run": team, "current": true, "legacy_task": "default", "started_at": time.Now().UTC(),
				"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding,
					"agent_key": "legion-retained-merger", "placement": placement}}},
		},
	}), importID, plan, 1)

	now := time.Now().UTC()
	if err := delivery.UpsertPullRequestHead(t.Context(), builds.database.Pool, api.ServerDepsForTest(rig.Served).Events,
		apitest.WithTestPullIDs(delivery.PullRequestHead{Repo: repo, Number: number, HeadSHA: head, HeadRef: "legion/" + issue,
			BaseRef: "main", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
			State: "merged", MergeCommitSHA: merge, MergedAt: &now, EventAt: &now, CheckedAt: &now, VerifiedHeadRepository: repo})); err != nil {
		t.Fatal(err)
	}
	apitest.VerifyFixturePullRepository(t, builds.database, repo, number)
	read := func(p *dispatchProcess) workflowstore.TaskWorkflow {
		t.Helper()
		var state workflowstore.TaskWorkflow
		if err := json.Unmarshal(p.call(t, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", "", http.StatusOK), &state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	if a := apitest.TaskAttemptIn(t, read(current), merger); a.Delivered || a.Report != nil || len(a.Launches) != 1 || a.Launches[0].EndedAt != nil {
		t.Fatalf("protected finalization settled a worker which has not exited: %+v", a)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	child.WaitExit(t, "the bound merger worker received end of input")
	if !child.Cmd.ProcessState.Success() {
		t.Fatal("the bound merger worker did not exit cleanly")
	}
	t.Log("the process bound to retained launch 1 exited before its end was written to Dispatch")
	ended := time.Now().UTC().Truncate(time.Microsecond)
	apitest.WantStatus(t, "record the real worker's end", rig.Call(t, http.MethodPut, "/runs/"+merger+"/launches/1/execution", rig.Daemon,
		report.LaunchExecution{TeamRun: team, BindingID: binding, EndedAt: &ended}), http.StatusOK)
	settled := read(current)
	if a, slot := apitest.TaskAttemptIn(t, settled, merger), apitest.TaskSlotIn(t, settled, legacy); !a.Delivered || a.Report != nil || !slot.CompletedWithoutCommit {
		t.Fatalf("the protected pull did not settle the ended merger: %+v %+v", a, slot)
	}
	workKey := apitest.TaskSlotIn(t, settled, "work").Key
	index := slices.IndexFunc(settled.Tasks, func(s workflowstore.TaskSlot) bool {
		return s.Role == "retro" && s.Serves != nil && *s.Serves == workKey
	})
	if index < 0 || !settled.Tasks[index].Ready {
		t.Fatal("the independently anchored producer has no retrospective after protected delivery")
	}
	retro := testserver.TakeGeneratedRolesTask(t, fixture, settled.Tasks[index])
	retrospective := rig.Worker(t, "session-retained-retrospective")
	retroBinding := fixture.ConfirmAt(t, retro, retrospective, head)
	fixture.ReportFor(t, retro, retroBinding, retrospective, report.Facts{Summary: "Retrospective of retained delivery"})
	closeRig := testserver.CloseRig{RouteTour: rig.RouteTour, Issue: issue, Project: core.LegionProjectOfForTest(issue), Daemon: rig.Daemon}
	closeRig.RequireVerifiedCloseOnce(t)
	if mark := closeRig.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
		t.Fatalf("verified Close did not record its disposition: %+v", mark)
	}
	t.Log("verified Close recorded one transition after the protected merge and worker exit")

	assertRetained := func(p *dispatchProcess) {
		t.Helper()
		state := read(p)
		a, slot := apitest.TaskAttemptIn(t, state, merger), apitest.TaskSlotIn(t, state, legacy)
		if state.Open || slot.Attempt != merger || slot.TeamRun != team || a.TeamRun != team || a.Report != nil ||
			len(a.Launches) != 1 || a.Launches[0].Number != 1 || a.Launches[0].Session != worker.Token ||
			a.Launches[0].EndedAt == nil || !a.Launches[0].EndedAt.Equal(ended) ||
			a.Launches[0].Placement == nil || *a.Launches[0].Placement != placement {
			t.Fatalf("the closed workflow changed the retained attempt, claim or launch: %+v %+v", a, slot)
		}
		if !slices.ContainsFunc(state.PullRequests, func(p workflowstore.TaskPull) bool {
			return p.Repository == repo && p.Number == number && p.RepositoryID == repositoryID && p.PullID == pullID &&
				p.State == "merged" && p.Protected && p.Head == head && p.Merge == merge
		}) {
			t.Fatal("the closed workflow lost the immutable protected delivery")
		}
		var kept string
		if err := builds.database.Pool.QueryRow(t.Context(), `select binding_id::text from workflow_run_launches
			where issue_key = $1 and run_id = $2::uuid and launch = 1`, issue, merger).Scan(&kept); err != nil || kept != binding {
			t.Fatalf("the original binding did not survive: %s, %v", kept, err)
		}
	}
	assertRetained(current)
	stop(t, current)
	priorReader := builds.startPrevious(t, nil)
	assertRetained(priorReader)
	t.Logf("supported previous Dispatch %s read the same closed attempt, claim, launch, binding and immutable protected delivery after rollback", previous.commit)
}
