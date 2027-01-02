package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestPlanWithLoneImplementerRuns(t *testing.T) {
	t.Parallel()
	r, client := newTypedPlanRig(t)
	artifact := r.document("plan.md", `:::plan_task{#a role="implementer" merges="false"}
Implement the change.
:::
`)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan version 1 = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	agent, start := takeTypedPlanTask(r, "a")
	head := r.repo.Commit(t, claim.IssueBranch(r.key), map[string]string{"a.txt": "implemented a\n"}, "implement a")
	submitTypedPlanReport(t, client, agent, start, report.Facts{
		Summary: "Implemented a.", Commit: head, Body: `{"summary":"Implemented a."}`,
	})
}

func TestAWorkerReportStartsTheReadySuccessorWhileTheArchitectIsStopped(t *testing.T) {
	t.Parallel()
	r, client := newTypedPlanRig(t)
	built := "dispatch://" + r.key + "/artifact/plan-md#b-a"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false"}
Implement the change.
:::

:::plan_task{#c role="tester" needs=%[1]q attests=%[1]q}
Check the implementation.
:::
`, built))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan version 1 = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	agent, start := takeTypedPlanTask(r, "a")
	architect := r.token(claim.RoleArchitect)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/agents/stop", api.ClaimRequest{
		GrantID: operatorControllerGrant(t, r.d), Issue: r.key, Role: string(claim.RoleArchitect),
	}, false); status != http.StatusOK {
		t.Fatalf("stop the architect of %s = %d %s, want 200", r.key, status, body)
	}
	testwait.Eventually(t, "the architect's process to end", func() bool {
		held := r.d.claim(architect)
		return held.State == "queued" && held.Locator == nil
	})
	launches := r.launchesOfRole(claim.RoleArchitect)
	head := r.repo.Commit(t, claim.IssueBranch(r.key), map[string]string{"a.txt": "implemented a\n"}, "implement a")
	facts := report.Facts{Summary: "Implemented a.", Commit: head, Body: `{"summary":"Implemented a."}`}
	before := readTypedPlan(t, client, r.key)
	missing := uuid.NewString()
	_, err := client.SubmitRunReport(t.Context(), r.key, missing, report.Submission{
		Launch: start.Launch, BindingID: start.BindingID, Session: agent.session, Facts: facts,
	})
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) || refusal.Status != http.StatusNotFound || refusal.Code != "RUN_REPORT_NOT_FOUND" {
		t.Fatalf("report for missing attempt %s: got %v, want 404 RUN_REPORT_NOT_FOUND", missing, err)
	}
	after := readTypedPlan(t, client, r.key)
	if !reflect.DeepEqual(after.Plan, before.Plan) || !reflect.DeepEqual(after.Attempts, before.Attempts) ||
		!reflect.DeepEqual(after.Tasks, before.Tasks) || !reflect.DeepEqual(after.PullRequests, before.PullRequests) {
		t.Fatalf("refused report for %s changed the selected plan, attempts, task slots or pull requests", missing)
	}
	submitTypedPlanReport(t, client, agent, start, facts)
	testwait.Eventually(t, "the tester of the ready task c to start", func() bool {
		return typedPlanSlot(t, readTypedPlan(t, client, r.key), "c").Attempt != "" &&
			slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
				return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && call.Spec.Role == claim.RoleTester
			})
	})
	if held, again := r.d.claim(architect), r.launchesOfRole(claim.RoleArchitect); held.State != "queued" || held.Locator != nil || len(again) != len(launches) {
		t.Fatalf("the architect of %s is %s with process %v after launches %v, want it still stopped after %v", r.key, held.State, held.Locator, again, launches)
	}
	t.Logf("with the architect %s stopped after launches %v, the report of a at %s started the tester of c", architect, launches, head)
}

func TestPlanVersionCanDeleteOnlyReader(t *testing.T) {
	t.Parallel()
	r, client := newTypedPlanRig(t)
	const work = ":::plan_task{#a role=\"implementer\" merges=\"false\"}\nImplement the change.\n:::\n\n"
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := r.document("plan.md", work+fmt.Sprintf(`:::plan_task{#c role="tester" needs=%[1]q attests=%[1]q}
Check the implementation.
:::

:::plan_task{#m role="joiner" needs=%[2]q merges="false"}
Integrate the work.
:::
`, block+"a", block+"a "+block+"c"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan version 1 = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	agent, start := takeTypedPlanTask(r, "a")
	before := readTypedPlan(t, client, r.key)
	if reader := typedPlanSlot(t, before, "c"); reader.Ready || reader.Attempt != "" {
		t.Fatalf("the reader of work in progress already acquired an attempt: %+v", reader)
	}
	updateTypedPlan(r, artifact, 2, work+fmt.Sprintf(`:::plan_task{#m role="joiner" needs=%q merges="false"}
Integrate the work.
:::
`, block+"a"), http.StatusOK)
	after := readTypedPlan(t, client, r.key)
	implementation := typedPlanSlot(t, after, "a")
	join := typedPlanSlot(t, after, "m")
	if after.Plan == nil || after.Plan.Version == nil || *after.Plan.Version != 2 || len(after.Plan.Tasks) != 2 ||
		implementation.Attempt != start.Run || join.Ready || join.Attempt != "" {
		t.Fatalf("version 2 lost the running implementer or advanced its dependent: plan %+v, implementer %+v, join %+v", after.Plan, implementation, join)
	}
	head := r.repo.Commit(t, claim.IssueBranch(r.key), map[string]string{"a.txt": "implemented a\n"}, "implement a")
	submitTypedPlanReport(t, client, agent, start, report.Facts{Summary: "Implemented a.", Commit: head, Body: `{"summary":"Implemented a."}`})
}

func newTypedPlanRig(t *testing.T, configure ...func(*tasksRig)) (*tasksRig, *dispatch.HTTPClient) {
	t.Helper()
	nats := workflowNATS(t)
	proof := newLiveProofOn(t, nats)
	r := newTasksPodRig(t, &proof, false)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, github: r.githubURL, env: createsStaged})
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, 1, config.Project{}, nil)
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	for _, setup := range configure {
		setup(r)
	}
	client := typedPlanDispatchClient(t, r.cfg)
	r.boot()
	r.registerArchitects()
	return r, client
}

func typedPlanDispatchClient(t *testing.T, cfg config.Config) *dispatch.HTTPClient {
	t.Helper()
	cfg.DispatchTokenBroker = true
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(t.Context(), cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate to scratch Dispatch for %s: %v", cfg.Project, err)
	}
	return daemonDispatchClient(cfg, transport, "")
}

func approveTypedPlan(r *tasksRig) {
	r.t.Helper()
	spec := r.specs[r.key]
	r.person(http.MethodPost, "/api/v1/artifacts/"+spec+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
}

func takeTypedPlanTask(r *tasksRig, id string) (*stepClaimant, reportTaskIdentity) {
	r.t.Helper()
	task := takeNativeTask(r, typedPlanDispatchClient(r.t, r.cfg), "the implementer's typed task "+id, nil, func(attempt dispatch.WorkflowAttempt) bool {
		return attempt.Definition.ID == id && attempt.Definition.Role == string(claim.RoleImplementer)
	})
	return task.worker, task.start
}

func takeNativeTask(r *tasksRig, client *dispatch.HTTPClient, what string, attach []claim.Role, wanted func(dispatch.WorkflowAttempt) bool) attestationTask {
	t := r.t
	t.Helper()
	var task attestationTask
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, what, func() bool {
		r.attach(attach...)
		view := readTypedPlan(t, client, r.key)
		for _, attempt := range view.Attempts {
			if !attempt.Current || !wanted(attempt) {
				continue
			}
			slot := typedPlanSlot(t, view, attempt.Definition.ID)
			saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, attempt.ID)
			if err != nil {
				t.Fatalf("read the launch of %s: %v", what, err)
			}
			if slot.Attempt != attempt.ID || !found || saved.ProcessLocator == nil || saved.ProcessGeneration == 0 ||
				r.launchesTaken[attempt.ID] == saved.Launch {
				continue
			}
			worker := r.claims[saved.Claim]
			if worker == nil || worker.session != saved.Session || worker.generation != saved.ProcessGeneration {
				continue
			}
			for _, launch := range attempt.Launches {
				if launch.Number == saved.Launch && !launch.Retired && launch.Session == worker.session && launch.Placement != nil {
					task = attestationTask{worker: worker, saved: saved, placement: *launch.Placement, start: reportTaskIdentity{
						Issue: r.key, Run: attempt.ID, Launch: saved.Launch, BindingID: saved.BindingID,
					}}
					return true
				}
			}
		}
		return false
	})
	if r.launchesTaken == nil {
		r.launchesTaken = map[string]uint64{}
	}
	r.launchesTaken[task.start.Run] = task.start.Launch
	task.worker.startTurn()
	return task
}

func submitTypedPlanReport(t *testing.T, client *dispatch.HTTPClient, agent *stepClaimant, start reportTaskIdentity, facts report.Facts) report.Receipt {
	t.Helper()
	receipt, err := client.SubmitRunReport(t.Context(), agent.issue, start.Run, report.Submission{
		Launch: start.Launch, BindingID: start.BindingID, Session: agent.session, Facts: facts,
	})
	if err != nil || !receipt.ForLaunch(agent.issue, start.Run, start.Launch, agent.session) || receipt.Commit != facts.Commit {
		t.Fatalf("submit work for %s = %+v, %v, want the report of the launched attempt at %s", agent.issue, receipt, err, facts.Commit)
	}
	testwait.Eventually(t, "the selected attempt to hold its reported work", func() bool {
		view := readTypedPlan(t, client, agent.issue)
		for _, attempt := range view.Attempts {
			if attempt.ID == start.Run && attempt.Report != nil && attempt.Report.ID == receipt.ID {
				return true
			}
		}
		return false
	})
	return receipt
}

func readTypedPlan(t *testing.T, client *dispatch.HTTPClient, issue string) dispatch.WorkflowSnapshot {
	t.Helper()
	view, err := client.WorkflowSnapshot(t.Context(), issue)
	if err != nil || view.Issue != issue {
		t.Fatalf("read task workflow for %s = %+v, %v", issue, view, err)
	}
	return view
}

func typedPlanSlot(t *testing.T, view dispatch.WorkflowSnapshot, id string) dispatch.WorkflowTaskSlot {
	t.Helper()
	for _, slot := range view.Tasks {
		if slot.ID == id {
			return slot
		}
	}
	t.Fatalf("the workflow of %s has no task %s: %+v", view.Issue, id, view.Tasks)
	return dispatch.WorkflowTaskSlot{}
}

func updateTypedPlan(r *tasksRig, artifact string, version int, body string, wantStatus int) string {
	r.t.Helper()
	replaced := r.upload("plan.md", body, r.live(artifact).Token)
	if replaced.id != artifact || replaced.version != version {
		r.t.Fatalf("upload plan version %d: got %+v for artifact %s", version, replaced, artifact)
	}
	status, response := r.registerPlan(artifact, version)
	if status != wantStatus {
		r.t.Fatalf("register plan version %d = %d %s, want %d", version, status, response, wantStatus)
	}
	return response
}

func (r *tasksRig) runAttests() bool {
	r.t.Helper()
	var attests bool
	if err := r.st.Pool().QueryRow(context.Background(), `select task_attestations from run_retros
		where issue = $1 and generation = (select generation from issues where key = $1)`, r.key).Scan(&attests); err != nil {
		r.t.Fatalf("read the run of %s: %v", r.key, err)
	}
	return attests
}

func (r *tasksRig) attestationsOf(task string) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select attester || '@' || position from task_attestations
		where issue = $1 and task = $2 and verdict = 'pass' order by attester, position`, r.key, task)
	if err != nil {
		r.t.Fatalf("read the attestations of task %s of %s: %v", task, r.key, err)
	}
	defer rows.Close()
	passes := []string{}
	for rows.Next() {
		var pass string
		if err := rows.Scan(&pass); err != nil {
			r.t.Fatal(err)
		}
		passes = append(passes, pass)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return passes
}

func (r *tasksRig) assertAWaitedForC(at phase.Phase) {
	r.t.Helper()
	for _, step := range r.walked {
		if step.task == "c" && step.phase == string(at) {
			if got := step.tasks["a"].state; got != record.TaskPassed {
				r.t.Errorf("a stood %s when c's reader was taken, want passed: a waits for its attester", got)
			}
			return
		}
	}
	r.t.Errorf("the walk took no %s step of c", at)
}
