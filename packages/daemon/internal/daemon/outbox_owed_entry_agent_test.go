package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

// The send of the work an entry owes (workflow.Engine.SendOwedEntry, which admission, the boot and
// the silence repair all reach) carries the agent of the step the issue stands in
// (record.SuperviseRequest.Agent), and the claim that start reaches records it as the agent of its
// session (supervise.Claim.SessionAgent). So a claim that holds the step's agent already resumes
// its session — one spawn's worth of launches more, none — while a claim whose session is another
// agent's starts in a session of its own. The root's plan runs its implementer at step 1, step:1:p,
// so the owed start of its implementer names that agent, and the implementer's claim records it.
// The fault: the owed-entry start named no agent, so the claim took whatever session it held.
func TestAnOwedEntryStartCarriesItsStepsAgentToTheClaim(t *testing.T) {
	t.Parallel()
	stepAgent := stepplan.Agent{Task: "p", Place: 1}.ID()
	otherAgent := stepplan.Agent{Task: "p", Place: 2}.ID()
	for _, tc := range []struct {
		name string
		// held is the agent the claim records before the owed start; resumes is whether the owed
		// start keeps that session rather than beginning one of its own.
		held    stepplan.AgentID
		resumes bool
	}{
		{name: "the claim holds the step's own agent", held: stepAgent, resumes: true},
		{name: "the claim holds another agent's session", held: otherAgent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			const key = "LEGION-208"
			issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: key, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
			putOutboxIssue(t, pool, records, issue)

			owner := mustClaimToken(t, key, claim.RoleArchitect)
			roles := stepplan.BuiltinRoles()
			steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
				{Issue: key, Generation: 1, Task: "p", Position: 1, Role: "implementer", Type: roles["implementer"].Type},
				{Issue: key, Generation: 1, Task: "p", Position: 2, Role: "reviewer", Type: roles["reviewer"].Type},
				{Issue: key, Generation: 1, Task: "p", Position: 3, Role: "tester", Type: roles["tester"].Type},
			})
			version := record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact",
				Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)}
			task := record.PlanTask{Issue: key, Generation: 1, Task: "p", PlanVersion: 2, BlockText: "Build the widget.",
				State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
			token := mustClaimToken(t, key, claim.RoleImplementer)
			// The implementer's phases row names the entry whose work the owed start sends, as a
			// transition of the run before wrote it.
			row := record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: token, StepTask: "p", StepPlace: 1,
				Entry: 3, EntryTask: "Continue the widget. Issue: LEGION-208. Phase: implementing."}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
					return err
				}
				return records.PutPhase(ctx, tx, row)
			}); err != nil {
				t.Fatalf("write the plan and the implementer's phases row: %v", err)
			}

			// A claim the daemon suspended, recording held as the agent of its session ses-held.
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			machine, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: key, Issue: key,
				Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
			if err != nil {
				t.Fatalf("create the implementer's claim: %v", err)
			}
			if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token, Exempt: true, Start: supervise.StartWork{Agent: tc.held}}); err != nil {
				t.Fatalf("spawn the held agent: %v", err)
			}
			launch := machine.Claim().Generation
			if err := machine.Handle(ctx, supervise.RequestRegister{Claim: token, Generation: launch, Session: "ses-held", SessionFile: "/tmp/ses-held.jsonl"}); err != nil {
				t.Fatalf("register the held session: %v", err)
			}
			if err := machine.Handle(ctx, supervise.RequestReady{Claim: token, Generation: launch, Session: "ses-held"}); err != nil {
				t.Fatalf("ready the held session: %v", err)
			}
			if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon, Reason: "its task was stopped"}); err != nil {
				t.Fatalf("suspend the held agent: %v", err)
			}
			if got := machine.Claim().SessionAgent; got != tc.held {
				t.Fatalf("the claim records the agent %q of its session, want the held %q", got, tc.held)
			}
			spawns, resumes := len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume"))

			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
				Steps: config.DesignGateOff.Steps()}, quietLogger())
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				fctx := engine.OpenFact(ctx)
				scope, err := engine.PromotedScope(fctx, tx, issue, claim.RoleImplementer)
				if err != nil {
					return err
				}
				if err := engine.SendOwedEntry(fctx, tx, scope, claim.RoleImplementer, row); err != nil {
					return err
				}
				return engine.SettleFact(fctx, tx)
			}); err != nil {
				t.Fatalf("send the implementer the work its entry owes: %v", err)
			}

			starts := roleStartRows(t, pool, key, claim.RoleImplementer)
			if len(starts) != 1 {
				t.Fatalf("the implementer's owed-entry start rows = %+v, want the one SendOwedEntry wrote", starts)
			}
			start := starts[0]
			if start.request.Agent != stepAgent {
				t.Fatalf("the owed-entry start names the agent %q, want the step's %q", start.request.Agent, stepAgent)
			}

			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
				tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + key}, nil
				},
			}
			if err := runner.execute(ctx, start.row); err != nil {
				t.Fatalf("run the owed-entry start row: %v", err)
			}
			machine.Wait()
			if got := machine.Claim().SessionAgent; got != stepAgent {
				t.Fatalf("the implementer's claim records the agent %q of its session after the start, want the step's %q", got, stepAgent)
			}
			nowSpawns, nowResumes := len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume"))
			if tc.resumes {
				if nowResumes-resumes != 1 || nowSpawns != spawns || machine.Claim().Session != "ses-held" {
					t.Fatalf("the start for the step's own agent made %d spawns and %d resumes, session %q; want the held session resumed once",
						nowSpawns-spawns, nowResumes-resumes, machine.Claim().Session)
				}
				return
			}
			if nowSpawns-spawns != 1 || nowResumes != resumes || machine.Claim().Session == "ses-held" {
				t.Fatalf("the start for another agent made %d spawns and %d resumes, session %q; want one spawn of a new session",
					nowSpawns-spawns, nowResumes-resumes, machine.Claim().Session)
			}
		})
	}
}
