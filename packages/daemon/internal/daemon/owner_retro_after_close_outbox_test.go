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
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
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
	r.seedRetroPlans(issue, agent, words)
}

// seedRetroPlans is seedRetroPlan of a plan given in versions, each of versions the words of one
// version, in order, all before the run's first step: each version's agents are named over the
// rows of the version before it (record.NameAgents), as register_plan names a later version's, and
// the last version is the plan in force, whose task a the retro's run is of. A later version keeps
// where each task of the version before stands (record.Store.PutPlan), so each version writes task
// a done at its retro's place. It answers the steps of the plan in force as named.
func (r *retroOutboxRig) seedRetroPlans(issue record.Issue, agent claim.Token, versions ...string) []record.PlanStep {
	r.t.Helper()
	var earlier, steps []record.PlanStep
	for at, words := range versions {
		steps = r.versionSteps(issue, words)
		steps = record.NameAgents(earlier, nil, nil, steps)
		if at < len(versions)-1 {
			r.putVersion(issue, at+1, record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: at + 1,
				BlockText: "Check the widget.", State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceRetro}}, steps)
			earlier = steps
		}
	}
	r.seedRetroRun(issue, agent, len(versions), steps)
	return steps
}

// versionSteps is task a's steps of words at issue's generation, each step's role of its type
// among Legion's own roles.
func (r *retroOutboxRig) versionSteps(issue record.Issue, words string) []record.PlanStep {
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
	return steps
}

// putVersion writes version of issue's plan, with its one task and its named steps, as the owner's.
func (r *retroOutboxRig) putVersion(issue record.Issue, version int, task record.PlanTask, steps []record.PlanStep) {
	r.t.Helper()
	v := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: version, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(r.t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps)
	}); err != nil {
		r.t.Fatalf("seed version %d of the plan of %s: %v", version, issue.Key, err)
	}
}

// seedRetroRun writes version of issue's plan, steps as named, its task a done at its retro's place,
// and the retro's run of that plan open, run 1, under agent (seedRetroPlan).
func (r *retroOutboxRig) seedRetroRun(issue record.Issue, agent claim.Token, version int, steps []record.PlanStep) {
	r.t.Helper()
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: version, BlockText: "Check the widget.",
		State: record.TaskDone, Place: retro}
	kept := record.StepRecord{Task: "a", Kind: record.PlaceRetro, Agent: string(agent), Generation: issue.Generation, Role: string(claim.RoleImplementer)}
	if step, ok := record.StepOfPlace(steps, retro); ok {
		kept.Role, kept.Type = step.Role, string(step.Type)
	}
	started := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	kept.StartedAt = &started
	r.putVersion(issue, version, task, steps)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		// The kept record carries the id every write of a step record names (workflow.StepID), as
		// the workflow's start writes it.
		_, err := r.records.StartRun(ctx, tx, storedTaskID(r.t, tx, r.records, issue.Key, issue.Generation, "a"), retro,
			record.RunStart{Claim: agent, StartedAt: started, Record: func(ref record.StepRef) record.StepRecord {
				kept.ID = workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts())
				return kept
			}})
		return err
	}); err != nil {
		r.t.Fatalf("seed the retro's run of %s: %v", issue.Key, err)
	}
}

// agentClaimOf records the claim of the agent name of issue in role, suspended by the daemon in
// session, with a connection the runtime holds: the claim a numbered agent of a role runs on
// (claim.AgentToken), as claimOfSession records a role's own.
func (r *retroOutboxRig) agentClaimOf(issue record.Issue, role claim.Role, name claim.Agent, session string) (*supervise.Machine, claim.Token) {
	r.t.Helper()
	token, err := claim.AgentToken("legion", issue.Key, name)
	if err != nil {
		r.t.Fatal(err)
	}
	machine, _, err := r.sup.Create(r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, TreeEpoch: 1, Issue: issue.Key, Role: role,
		Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon, Session: session, SessionFile: sessionFileOf(session)}, "")
	if err != nil {
		r.t.Fatalf("record the claim %s: %v", token, err)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	return machine, token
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
// root (a controller notice), which names the step the owner failed at, its retro after its close,
// and says that the retro ends at its bound, in place of the stop_task or park a step in the
// workflow is stopped by. The outbox acts on each start, the claim launches with zero start-task
// deliveries, and its ready queues exactly one owner-step of the retro, with its task id, its place
// and its run's count of starts, from which the owner's rated complete_step is taken on the done
// issue.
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
				var died []record.Notice
				for _, row := range r.rowsSince(closed.Key, string(kind), mark) {
					var notice record.Notice
					if err := json.Unmarshal(row.Payload, &notice); err != nil {
						t.Fatal(err)
					}
					if notice.Kind == "worker-died" {
						died = append(died, notice)
					}
				}
				if len(died) != 1 {
					t.Fatalf("failure %d queued the worker-died rows %+v of kind %s, want one", failure, died, kind)
				}
				for _, want := range []string{"at its retro after its close, which only it is told", "The retro ends at its bound, 24 hours after it started, should nobody report it."} {
					if !strings.Contains(died[0].Reason, want) {
						t.Fatalf("failure %d told %q, want it to hold %q", failure, died[0].Reason, want)
					}
				}
				if strings.Contains(died[0].Reason, "stop_task") || strings.Contains(died[0].Reason, "park") {
					t.Fatalf("failure %d told %q, want no stop_task or park, which no retro after a close is stopped by", failure, died[0].Reason)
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
// queues exactly one owner-step of the retro. And z's, on `implementer:x reviewer` replaced before
// its first step by `implementer:z reviewer`: register_plan names z over the earlier version's rows,
// where x's key holds the role's name, so z runs on the numbered claim implementer-2, not the
// role's own; its start, of z's claim with the retro's task, gives z that task, and x, the other
// agent of the role, receives nothing.
//
// The controls: retroHolds building the claim from the start's role alone (the z row fails: the
// start of z's retro finishes without acting); and a start of the owner's retro that carries
// openRetroAfterClose's worker task (the owner rows fail: the owner gets a start-task delivery
// naming handoff_complete).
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
	t.Run("z of implementer:x reviewer replaced before its first step by implementer:z reviewer", func(t *testing.T) {
		t.Parallel()
		closed := retroClosedChild()
		r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
		numbered := claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)
		x, xToken := r.agentClaimOf(closed, claim.RoleImplementer, claim.RoleAgentName(claim.RoleImplementer), retroAgentSession)
		z, zToken := r.agentClaimOf(closed, claim.RoleImplementer, numbered, "ses_implementer_2")
		if named := r.seedRetroPlans(closed, zToken, "implementer:x reviewer", "implementer:z reviewer"); named[0].Agent != numbered {
			t.Fatalf("z of %s is named %q, want %s: this case proves nothing", closed.Key, named[0].Agent, numbered)
		}
		run := r.openRetroAfterClose(closed, zToken)
		start := mustOutboxRow(t, closed.Key, record.SuperviseRequest{Op: "start", Tree: closed.Tree, Role: claim.RoleImplementer, Claim: zToken,
			Agent: "key:z", Generation: closed.Generation, RetroRun: run, Task: retroTaskLine(closed)}, time.Now())
		start.ID = 82
		if err := r.runner.execute(r.ctx, start); err != nil {
			t.Fatalf("the start of z's retro after the close = %v, want z resumed", err)
		}
		heldRetroTask(t, z, 82, closed, run)
		if got := x.Claim(); got.State != supervise.StateSuspended || got.LastStartRow != 0 || got.Pending != nil {
			t.Fatalf("x, %s, after the start of z's retro = %s with last start %d holding %+v, want it left suspended with nothing",
				xToken, got.State, got.LastStartRow, got.Pending)
		}
	})
}
