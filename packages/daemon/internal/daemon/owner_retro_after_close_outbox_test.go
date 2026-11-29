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
// its task a standing at its retro, each step's agent named as the daemon names it when it stores
// a plan (record.NameAgents), and the retro's step row of that run open, run 1, under agent: what a
// run that owes the retro after its close holds, whose agent record.PlaceWorker names on those rows.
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
	task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Check the widget.",
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceRetro}}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		r.t.Fatalf("seed the plan %q of %s: %v", words, issue.Key, err)
	}
	if _, err := r.pool.Exec(r.ctx, `insert into step_starts (issue, task, kind, place, starts, agent, run, started_at, record)
		values ($1, 'a', 'retro', 0, 1, $2, 'open', now() - interval '1 minute', jsonb_build_object('generation', $3::bigint))`,
		issue.Key, string(agent), int64(issue.Generation)); err != nil {
		r.t.Fatalf("seed the retro's step row of %s: %v", issue.Key, err)
	}
}

// agentClaimOf records issue's claim of the agent name, of role, suspended by the daemon as an idle
// release leaves it, in a session of its own, and answers its machine and its token.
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
	var got []record.Notice
	for _, row := range r.rowsSince(issue, string(record.OutboxKindNotice), 0) {
		var notice record.Notice
		if err := json.Unmarshal(row.Payload, &notice); err != nil {
			r.t.Fatalf("decode notice row %d of %s: %v", row.ID, issue, err)
		}
		if notice.Kind == record.OwnerStepNotice {
			got = append(got, notice)
		}
	}
	return got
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
// The controls: claimFailed as at ed23d08a, which returns for an architect's claim of an issue out
// of the workflow (nothing starts the owner and nobody is told); a restart through
// childArchitectStart, as restartFailedOwner at ed23d08a (the outbox finishes that start without
// launching the claim); and a start of the kept owner that carries a task, as version 42 of the
// plan had it (the owner gets a start-task delivery beside its owner-step).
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
					if request.RetroRun != run || request.Task != "" || request.Claim != owner || request.Role != claim.RoleArchitect {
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
// queues exactly one owner-step of the retro. And y's, on `implementer:x reviewer implementer:y`:
// its start, of y's claim with the retro's task, gives y that task, and x, the other agent of the
// role, receives nothing.
//
// The controls: retroHolds as at bdc1d864, which builds the claim from the start's role alone (the
// y row fails: the start of y's retro finishes without acting); and a start of the owner's retro
// that carries openRetroAfterClose's worker task, as at bdc1d864 (the owner rows fail: the owner
// gets a start-task delivery naming handoff_complete).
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
	t.Run("y of implementer:x reviewer implementer:y", func(t *testing.T) {
		t.Parallel()
		closed := retroClosedChild()
		r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
		x, xToken := r.agentClaimOf(closed, claim.RoleImplementer, "implementer", retroAgentSession)
		y, yToken := r.agentClaimOf(closed, claim.RoleImplementer, "implementer-2", "ses_implementer_2")
		r.seedRetroPlan(closed, yToken, "implementer:x reviewer implementer:y")
		run := r.openRetroAfterClose(closed, yToken)
		start := mustOutboxRow(t, closed.Key, record.SuperviseRequest{Op: "start", Tree: closed.Tree, Role: claim.RoleImplementer, Claim: yToken,
			Agent: "key:y", Generation: closed.Generation, RetroRun: run, Task: retroTaskLine(closed)}, time.Now())
		start.ID = 82
		if err := r.runner.execute(r.ctx, start); err != nil {
			t.Fatalf("the start of y's retro after the close = %v, want y resumed", err)
		}
		heldRetroTask(t, y, 82, closed, run)
		if got := x.Claim(); got.State != supervise.StateSuspended || got.LastStartRow != 0 || got.Pending != nil {
			t.Fatalf("x, %s, after the start of y's retro = %s with last start %d holding %+v, want it left suspended with nothing",
				xToken, got.State, got.LastStartRow, got.Pending)
		}
	})
}
