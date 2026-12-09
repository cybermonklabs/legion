package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedRetroPlan writes the plan words as the plan rows of issue's run, at the issue's generation,
// its task a done at its retro's place, as the close leaves the task of an issue closed at done
// (workflow's leaveState), each step's agent named as the daemon names it when it stores a plan
// (record.NameAgents), and the retro's run of that plan open, run 1, under agent, started a
// minute ago as a start opens it (record.Store.StartRun), keeping the work the retro does as the
// workflow's start keeps it: the role and the type of the task's last step of the type
// implementation, and the implementer's role with no type where it has none (record.StepOfPlace;
// workflow's restoreEndedOwner reads that case). That is what a run that owes the retro after its
// close holds, whose agent record.PlaceWorker names on those rows.
func (r *retroOutboxRig) seedRetroPlan(issue record.Issue, agent claim.Token, words string) {
	r.t.Helper()
	named, err := planwords.ParseSteps(words)
	if err != nil {
		r.t.Fatalf("parse the steps %q: %v", words, err)
	}
	roles := planwords.BuiltinRoles()
	steps := make([]record.PlanStep, len(named))
	for i, step := range named {
		steps[i] = record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: i + 1, Role: step.Role,
			Type: roles[step.Role].Type, AgentKey: step.Key}
	}
	v := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(r.t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Check the widget.",
		State: record.TaskDone, Place: retro}
	kept := record.StepRecord{Task: "a", Kind: record.PlaceRetro, Agent: string(agent), Generation: issue.Generation, Role: string(claim.RoleImplementer)}
	if step, ok := record.StepOfPlace(steps, retro); ok {
		kept.Role, kept.Type = step.Role, string(step.Type)
	}
	started := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	kept.StartedAt = &started
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		// The kept record carries the id every write of a step record names (workflow.StepID), as
		// the workflow's start writes it.
		_, err := r.records.StartRun(ctx, tx, storedTaskID(r.t, tx, r.records, issue.Key, issue.Generation, "a"), retro,
			record.RunStart{Claim: agent, StartedAt: started, Record: func(ref record.StepRef) record.StepRecord {
				kept.ID = workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts())
				return kept
			}})
		return err
	}); err != nil {
		r.t.Fatalf("seed the plan %q of %s and its retro's run: %v", words, issue.Key, err)
	}
}

// newestRow is the id of the newest outbox row, 0 for none.
func (r *retroOutboxRig) newestRow() int64 {
	r.t.Helper()
	var id int64
	if err := r.pool.QueryRow(r.ctx, `select coalesce(max(id), 0) from outbox`).Scan(&id); err != nil {
		r.t.Fatalf("read the newest outbox row: %v", err)
	}
	return id
}

// rowsSince is issue's outbox rows of kind newer than mark, oldest first, with their payloads.
func (r *retroOutboxRig) rowsSince(issue, kind string, mark int64) []record.OutboxRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, payload from outbox where issue = $1 and kind = $2 and id > $3 order by id`, issue, kind, mark)
	if err != nil {
		r.t.Fatalf("read the %s rows of %s: %v", kind, issue, err)
	}
	defer rows.Close()
	var got []record.OutboxRow
	for rows.Next() {
		row := record.OutboxRow{Issue: issue, Kind: record.OutboxKind(kind)}
		if err := rows.Scan(&row.ID, &row.Payload); err != nil {
			r.t.Fatalf("read a %s row of %s: %v", kind, issue, err)
		}
		got = append(got, row)
	}
	return got
}

// ownerStepsOf is every owner-step of issue the outbox holds, oldest first.
func (r *retroOutboxRig) ownerStepsOf(issue string) []record.Notice {
	r.t.Helper()
	return noticesOfKind(r.t, r.pool, issue, record.OwnerStepNotice)
}

// ready applies the ready of the launch of token's claim on issue, as the supervisor applies the
// ready of each launch (workflowRuntime.applyTerminal).
func (r *retroOutboxRig) ready(engine *workflow.Engine, issue record.Issue, machine *supervise.Machine, token claim.Token) {
	r.t.Helper()
	launch := machine.Claim().Generation
	if _, err := intake.ApplyFact(r.ctx, r.pool, "supervise", fmt.Sprintf("ready:%s:%d", token, launch),
		intake.ClaimReady{Issue: issue.Key, Role: claim.RoleArchitect, Claim: token, Launch: launch}, engine); err != nil {
		r.t.Fatalf("apply the ready of %s: %v", token, err)
	}
}

// stepRoute is the daemon's route of the owner's report of a step of its own, complete_step, over
// the rig's supervisor, applying through engine: it posts req under a grant of machine's claim and
// answers the status and the body.
func (r *retroOutboxRig) stepRoute(engine *workflow.Engine, machine *supervise.Machine, req api.CompleteStepRequest) (int, string) {
	r.t.Helper()
	grants := credential.New(nil)
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Steps: config.DesignGateRootIssues.Steps(), Supervisor: r.sup, Project: "legion", DispatchProject: "LEGION",
		Pool: r.pool, Handlers: []intake.Handler{engine}, Record: r.records, Grants: grants,
		Dispatch: &fleetHandoffs{handoffs: map[string]dispatch.Handoff{}}, Log: quietLogger(),
	}).Handler
	grant, err := grants.Mint(machine.Claim())
	if err != nil {
		r.t.Fatalf("mint the grant of %s: %v", machine.Claim().Token, err)
	}
	req.GrantID = grant.ID
	body, err := json.Marshal(req)
	if err != nil {
		r.t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/legion/v1/steps/complete", bytes.NewReader(body)))
	return recorder.Code, strings.TrimSpace(recorder.Body.String())
}

// reportFrom posts the owner's rated report built from told, the retro's owner-step (step 0, the
// task and the run it names), through complete_step, and fails unless it is taken and ends issue's
// retro of run passed by the report.
func (r *retroOutboxRig) reportFrom(engine *workflow.Engine, machine *supervise.Machine, issue record.Issue, run uint64, told record.Notice) {
	r.t.Helper()
	step, starts := told.OwnerStep.Place, told.OwnerStep.Starts
	rating, reason := 4, "The plan fit the work."
	if code, body := r.stepRoute(engine, machine, api.CompleteStepRequest{Issue: issue.Key, Step: &step, Task: told.OwnerStep.Task, Run: &starts,
		Summary: "the retro of the closed run", PlanRating: &rating, PlanReason: &reason}); code != http.StatusOK {
		r.t.Fatalf("the owner's rated report built from its owner-step = %d %s, want it taken", code, body)
	}
	if got := r.runRetro(issue, run); got == nil || got.EndedAt == nil || got.Outcome != record.RetroOutcomePassed || got.EndedBy != record.RetroEndReport {
		r.t.Fatalf("the record of run %d of %s after the owner's report = %+v, want its retro ended passed by the report", run, issue.Key, got)
	}
}

// retroOwnerCases are the two issues of an owner's retro after a close: a closed child of a tree
// the workflow runs, whose worker-died reaches the architect above it, and a closed root whose
// tree lingers, whose worker-died reaches the controller.
var retroOwnerCases = []struct {
	name   string
	issues func() []record.Issue
}{
	{name: "a child", issues: func() []record.Issue { return []record.Issue{retroRunningTree(), retroClosedChild()} }},
	{name: "a root", issues: func() []record.Issue { return []record.Issue{checkRoot()} }},
}

// An owner that fails at its retro after a close, a child's and a root's on the plan `tester`, is
// started again at each failure by a start of the retro after the close that only launches the
// claim: each of two failures queues, in its transaction, exactly one start with the retro's run
// (record.SuperviseRequest.RetroRun), of the owner's claim and with no task, and exactly one
// worker-died, to the architect above a child (a notice of the child) and to the controller for a
// root (a controller notice). The outbox acts on each start, the claim launches with zero
// start-task deliveries, and its ready queues exactly one owner-step of the retro, with its task
// id, its place and its run's count of starts, from which the owner's rated complete_step is taken
// on the done issue.
//
// The controls: claimFailed returning for an architect's claim of an issue out of the workflow
// (nothing starts the owner and nobody is told); restartFailedOwner restarting through
// childArchitectStart (the outbox finishes that start without launching the claim); and a start of
// the kept owner that carries a task (the owner gets a start-task delivery beside its owner-step).
func TestAFailedOwnerAtItsRetroAfterACloseIsStartedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range retroOwnerCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issues := tc.issues()
			closed := issues[len(issues)-1]
			r := newRetroOutboxRig(t, issues)
			engine := r.wakeEngine()
			machine, owner := r.claimOfSession(closed, claim.RoleArchitect, supervise.StateFailed, "", retroArchitectSession)
			r.seedRetroPlan(closed, owner, "tester")
			run := r.openRetroAfterClose(closed, owner)
			for failure := 1; failure <= 2; failure++ {
				mark := r.newestRow()
				if _, err := intake.ApplyFact(r.ctx, r.pool, "supervise", fmt.Sprintf("owner-failed-%d", failure), intake.ClaimFailed{Issue: closed.Key,
					Role: claim.RoleArchitect, Claim: owner, Reason: "the process died", Cause: supervise.CauseDied}, engine); err != nil {
					t.Fatalf("apply failure %d of the owner: %v", failure, err)
				}
				var starts []record.OutboxRow
				for _, row := range r.rowsSince(closed.Key, string(record.OutboxKindSupervise), mark) {
					var request record.SuperviseRequest
					if err := json.Unmarshal(row.Payload, &request); err != nil {
						t.Fatal(err)
					}
					if request.Op != "start" {
						continue
					}
					// A row of a role's own claim names none (record.SuperviseClaimNamed), so the
					// claim it starts is read as its reader reads it.
					started, err := request.ClaimOf("legion", closed.Key)
					if err != nil {
						t.Fatal(err)
					}
					if request.RetroRun != run || request.Task != "" || started != owner || request.Role != claim.RoleArchitect {
						t.Fatalf("failure %d queued the start %+v, want the start of the retro after the close of run %d of the owner's claim, with no task",
							failure, request, run)
					}
					starts = append(starts, row)
				}
				if len(starts) != 1 {
					t.Fatalf("failure %d queued %d starts of the owner, want one", failure, len(starts))
				}
				kind := record.OutboxKindNotice
				if claim.IsTreeRoot(closed.Key, closed.Tree) {
					kind = record.OutboxKindControllerNotice
				}
				died := 0
				for _, row := range r.rowsSince(closed.Key, string(kind), mark) {
					if strings.Contains(string(row.Payload), `"worker-died"`) {
						died++
					}
				}
				if died != 1 {
					t.Fatalf("failure %d queued %d worker-died rows of kind %s, want one", failure, died, kind)
				}
				if err := r.runner.execute(r.ctx, starts[0]); err != nil {
					t.Fatalf("the outbox's run of the owner's start after failure %d = %v, want the claim launched", failure, err)
				}
				if _, err := r.pool.Exec(r.ctx, `delete from outbox where id = $1`, starts[0].ID); err != nil {
					t.Fatal(err)
				}
			}
			if got := machine.Claim(); got.LastStartRow == 0 || got.State == supervise.StateFailed {
				t.Fatalf("the owner after the starts = %s with last start %d, want it launched again", got.State, got.LastStartRow)
			}
			readyUpAs(r.ctx, t, machine, owner, retroArchitectSession)
			if p := machine.Claim().Pending; p != nil {
				t.Fatalf("the owner launched holding the task %+v, want none: its retro reaches it as an owner-step", p)
			}
			if prompts := r.promptsOf(owner); len(prompts) != 0 {
				t.Fatalf("the owner was sent %d prompts at its launch, want zero start-task deliveries", len(prompts))
			}
			r.ready(engine, closed, machine, owner)
			told := r.ownerStepsOf(closed.Key)
			if len(told) != 1 || told[0].OwnerStep == nil || *told[0].OwnerStep != retroOwnerRetro {
				t.Fatalf("the ready of the restarted owner queued the owner-steps %+v, want exactly one of the retro %+v", told, retroOwnerRetro)
			}
			r.reportFrom(engine, machine, closed, run, told[0])
		})
	}
}

// The start of the retro after a close launches the claim the run's record names
// (record.RunRetro.Agent, record.PlaceWorker's agent on the run's walk). The owner's, on the plan
// `tester`, for a child and for a root: its start (record.SuperviseRequest.RetroRun, of the owner's
// claim, with no task) resumes the owner's claim with zero start-task deliveries, and its ready
// queues exactly one owner-step of the retro.
//
// The original's further row, y's retro on `implementer:x reviewer implementer:y`, runs a role at
// two steps of one task, which is INFRA-4377's change (#6120, open) and which this release's plan
// validation refuses; it is not ported (the source report names it beside D56).
//
// The control: a start of the owner's retro that carries openRetroAfterClose's worker task (the
// owner rows fail: the owner gets a start-task delivery naming handoff_complete).
func TestTheRetroAfterACloseReachesTheAgentItsRunRecords(t *testing.T) {
	t.Parallel()
	for _, tc := range retroOwnerCases {
		t.Run("the owner, "+tc.name, func(t *testing.T) {
			t.Parallel()
			issues := tc.issues()
			closed := issues[len(issues)-1]
			r := newRetroOutboxRig(t, issues)
			engine := r.wakeEngine()
			machine, owner := r.claimOfSession(closed, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByDaemon, retroArchitectSession)
			r.seedRetroPlan(closed, owner, "tester")
			run := r.openRetroAfterClose(closed, owner)
			start := mustOutboxRow(t, closed.Key, record.SuperviseRequest{Op: "start", Tree: closed.Tree, Role: claim.RoleArchitect, Claim: owner,
				Generation: closed.Generation, RetroRun: run}, time.Now())
			start.ID = 81
			if err := r.runner.execute(r.ctx, start); err != nil {
				t.Fatalf("the start of the owner's retro after the close = %v, want the owner resumed", err)
			}
			if got := machine.Claim(); got.LastStartRow != 81 || got.State == supervise.StateSuspended || got.Pending != nil {
				t.Fatalf("the owner after the start = %s with last start %d holding %+v, want it resumed by row 81 holding no task",
					got.State, got.LastStartRow, got.Pending)
			}
			readyUpAs(r.ctx, t, machine, owner, retroArchitectSession)
			if prompts := r.promptsOf(owner); len(prompts) != 0 {
				t.Fatalf("the owner was sent %d prompts at its launch, want zero start-task deliveries", len(prompts))
			}
			r.ready(engine, closed, machine, owner)
			if told := r.ownerStepsOf(closed.Key); len(told) != 1 || told[0].OwnerStep == nil || *told[0].OwnerStep != retroOwnerRetro {
				t.Fatalf("the owner's ready queued the owner-steps %+v, want exactly one of the retro %+v", told, retroOwnerRetro)
			}
		})
	}
}
