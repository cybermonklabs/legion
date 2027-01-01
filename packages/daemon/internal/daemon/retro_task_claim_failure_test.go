package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestARetroAfterTheCloseEndsWhenItsAgentsTaskClaimFails holds the end of a retro after the close whose agent's
// claim fails. The close opens the retro on the implementer's own claim (retroAgent names it when no run of the
// role names another), and an implementer task whose plan agent is the implementer launches on that same claim, so
// the claim can hold a task launch. The daemon leaves the terminal fact of a claim in task custody to the task
// observation (claimDurableState through taskClaimObservation, and replayTerminal at the boot), but only that
// claim's ClaimFailed ends the retro (workflow's endRetroOfFailedClaim). So the failure of such a claim still
// reaches the workflow, live and at the boot replay, and the retro ends stopped by its agent's going. The failure of
// a claim in task custody that works no retro open at its failure stays with the task observation.
func TestARetroAfterTheCloseEndsWhenItsAgentsTaskClaimFails(t *testing.T) {
	t.Parallel()
	failedBeforeTheRetro := func(failed *supervise.Claim, opened time.Time) { failed.FailedAt = opened.Add(-time.Minute) }
	noFailureTime := func(failed *supervise.Claim, _ time.Time) { failed.FailedAt = time.Time{} }
	for _, tc := range []struct {
		name       string
		taskLaunch bool
		atBoot     bool
		noClose    bool
		stored     func(failed *supervise.Claim, opened time.Time)
		wantEnded  bool
	}{
		{name: "live, the agent's claim holds a task launch", taskLaunch: true, wantEnded: true},
		{name: "live, the agent's claim holds no task launch", taskLaunch: false, wantEnded: true},
		{name: "at the boot replay, the agent's claim holds a task launch", taskLaunch: true, atBoot: true, wantEnded: true},
		{name: "at the boot replay, the agent's claim holds no task launch", taskLaunch: false, atBoot: true, wantEnded: true},
		{name: "live, a claim that holds a task launch works no open retro", taskLaunch: true, noClose: true},
		{name: "at the boot replay, a claim that holds a task launch works no open retro", taskLaunch: true, atBoot: true, noClose: true},
		{name: "at the boot replay, the claim failed before the retro opened", taskLaunch: true, atBoot: true, stored: failedBeforeTheRetro},
		{name: "at the boot replay, the claim has no failure time", taskLaunch: true, atBoot: true, stored: noFailureTime},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newFailedRetroAgentRig(t, tc.taskLaunch, !tc.noClose)
			failed := r.failTheAgent(!tc.atBoot)
			if tc.atBoot {
				before := r.retro()
				if before.ended {
					t.Fatalf("the retro is %+v before the boot replay, want it open: no live fact reached the workflow", before)
				}
				if tc.stored != nil {
					tc.stored(&failed, before.openedAt)
				}
				restarted := &workflowRuntime{pool: r.st.Pool(), records: r.records, bootStore: r.st, handlers: []intake.Handler{r.engine},
					log: quietLogger(), limits: r.sup.deps.Limits}
				if err := restarted.replayTerminal(r.ctx, []supervise.Claim{failed}, bootTimeout); err != nil {
					t.Fatalf("replay the failed claim at the boot: %v", err)
				}
			}
			id := terminalEventID(failed, failed.State)
			applied, err := intake.Applied(r.ctx, r.st.Pool(), terminalSource, []string{id})
			if err != nil {
				t.Fatal(err)
			}
			got := r.retro()
			if !tc.wantEnded {
				if applied[id] || got.ended {
					t.Fatalf("after the failure of %s the terminal fact %s is applied: %t and the retro is %+v; want the fact left to the task "+
						"observation and any retro open", r.agent, id, applied[id], got)
				}
				return
			}
			if !applied[id] || !got.ended || got.outcome != string(record.RetroOutcomeStopped) || got.endedBy != string(record.RetroEndAgentGone) {
				t.Fatalf("after the failure of its agent %s (task launch %t) the terminal fact %s is applied: %t and the retro after the close is %+v; "+
					"want it applied and the retro ended stopped by its agent's going", r.agent, tc.taskLaunch, id, applied[id], got)
			}
		})
	}
}

type failedRetroAgentRig struct {
	t       *testing.T
	ctx     context.Context
	st      *store.Store
	records record.Store
	engine  *workflow.Engine
	sup     *supervisor
	agent   claim.Token
}

// newFailedRetroAgentRig starts a root's run as the phase walk does, with its implementer's claim holding a task
// launch or not. With closed set, the engine's close of the done issue opens the retro after the close on that claim.
func newFailedRetroAgentRig(t *testing.T, taskLaunch, closed bool) *failedRetroAgentRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st := openOutboxStore(t, pool)
	records := record.NewStore()
	issue := record.Issue{Key: custodyTestIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: custodyTestIssue, Title: "Build the fixture", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A",
		LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, issue)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, time.Now().Add(-time.Hour).UTC(), true)
	}); err != nil {
		t.Fatalf("mark the run of %s started: %v", issue.Key, err)
	}
	agent, err := claim.AgentToken("legion", issue.Key, claim.Agent(claim.RoleImplementer))
	if err != nil {
		t.Fatal(err)
	}
	if taskLaunch {
		take, err := st.ReserveTaskTake(ctx, issue.Key, "build", 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
			t.Fatal(err)
		}
		if _, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: issue.Key, Task: take.Task, Attempt: custodyTestAttempt, Launch: 1},
			take.TeamRun, agent); err != nil {
			t.Fatal(err)
		}
	}
	if held, err := st.HasTaskClaim(ctx, agent); err != nil || held != taskLaunch {
		t.Fatalf("the implementer's claim %s holds a task launch: %t (%v), want %t", agent, held, err, taskLaunch)
	}

	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: 24 * time.Hour}, quietLogger(), workflowtest.Core)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Limits.LaunchFailures = 1
	r := &failedRetroAgentRig{t: t, ctx: ctx, st: st, records: records, engine: engine, sup: sup, agent: agent}
	if !closed {
		return r
	}
	applyFact(t, pool, "dispatch", "ev-done", intake.DispatchIssue{Key: issue.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.closed",
		Status: "done", Title: issue.Title, Rank: "A"}, engine)
	if open := r.retro(); !open.opened || open.ended || open.agent != agent {
		t.Fatalf("after the close the retro after the close is %+v, want it open on the implementer's claim %s", open, agent)
	}
	return r
}

// failTheAgent brings the retro's agent up through its supervisor and ends its pod in a turn, which exhausts the
// claim. With live set, the claim's durable states reach the workflow as the daemon wires them, with its task
// custody read.
func (r *failedRetroAgentRig) failTheAgent(live bool) supervise.Claim {
	r.t.Helper()
	if live {
		w := &workflowRuntime{pool: r.st.Pool(), records: r.records, bootStore: r.st, life: r.ctx, handlers: []intake.Handler{r.engine},
			log: quietLogger(), limits: r.sup.deps.Limits}
		r.sup.OnDurableState(w.claimDurableState)
	}
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: r.agent, Project: "legion", Tree: custodyTestIssue,
		Issue: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		r.t.Fatal(err)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(r.agent, fake.NewConn())
	if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: r.agent}); err != nil {
		r.t.Fatalf("spawn the retro's agent: %v", err)
	}
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: r.agent, Generation: generation},
		supervise.RequestRegister{Claim: r.agent, Generation: generation, Session: "ses-retro", SessionFile: "/tmp/retro.jsonl"},
		supervise.RequestReady{Claim: r.agent, Generation: generation, Session: "ses-retro"},
		supervise.StreamTurnStart{Claim: r.agent},
	} {
		if err := machine.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("bring the retro's agent into a turn: handle %T: %v", ev, err)
		}
	}
	if err := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now(),
	}}); err != nil {
		r.t.Fatalf("the retro's agent's pod ends: %v", err)
	}
	testwait.Returns(r.t, "the agent's machine's decisions in flight to end", machine.Wait)
	failed := machine.Claim()
	if failed.State != supervise.StateExhausted || failed.FailureCause != supervise.CauseDied {
		r.t.Fatalf("the retro's agent after its pod ended is %s with cause %q, want exhausted for its death", failed.State, failed.FailureCause)
	}
	return failed
}

type failedRetroRow struct {
	opened, ended    bool
	openedAt         time.Time
	agent            claim.Token
	outcome, endedBy string
}

func (r *failedRetroAgentRig) retro() failedRetroRow {
	r.t.Helper()
	var row failedRetroRow
	var agent string
	var openedAt *time.Time
	err := r.st.Pool().QueryRow(r.ctx, `select opened_at, ended_at is not null, coalesce(agent, ''), coalesce(outcome, ''),
		coalesce(ended_by, '') from run_retros where issue = $1 and generation = 1`, custodyTestIssue).
		Scan(&openedAt, &row.ended, &agent, &row.outcome, &row.endedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return row
	}
	if err != nil {
		r.t.Fatal(err)
	}
	if openedAt != nil {
		row.opened, row.openedAt = true, *openedAt
	}
	row.agent = claim.Token(agent)
	return row
}

// TestAFailedClaimInTaskCustodyReachesOnlyTheRetroOfItsOwnIssueOpenAtItsFailure holds which failures of a claim in task
// custody still reach the workflow: only a failure of a claim that is not an architect, with a failure time, of the
// agent of a retro of the claim's own issue that opened at or before that time.
func TestAFailedClaimInTaskCustodyReachesOnlyTheRetroOfItsOwnIssueOpenAtItsFailure(t *testing.T) {
	t.Parallel()
	failedAt := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	agent := claim.Token("legion-legion-legion-209-implementer")
	open := map[store.RetroAgent]time.Time{{Issue: custodyTestIssue, Agent: agent}: failedAt.Add(-time.Minute)}
	base := supervise.Claim{Token: agent, Issue: custodyTestIssue, Role: claim.RoleImplementer, FailedAt: failedAt}
	for _, tc := range []struct {
		name string
		edit func(c *supervise.Claim, open map[store.RetroAgent]time.Time)
		want bool
	}{
		{name: "the retro of its issue opened before its failure", want: true},
		{name: "the retro opened at its failure", edit: func(c *supervise.Claim, open map[store.RetroAgent]time.Time) {
			open[store.RetroAgent{Issue: custodyTestIssue, Agent: agent}] = failedAt
		}, want: true},
		{name: "the retro opened after its failure", edit: func(c *supervise.Claim, open map[store.RetroAgent]time.Time) {
			open[store.RetroAgent{Issue: custodyTestIssue, Agent: agent}] = failedAt.Add(time.Second)
		}},
		{name: "the retro is of another issue", edit: func(c *supervise.Claim, _ map[store.RetroAgent]time.Time) { c.Issue = "LEGION-210" }},
		{name: "the claim has no failure time", edit: func(c *supervise.Claim, _ map[store.RetroAgent]time.Time) { c.FailedAt = time.Time{} }},
		{name: "the claim is an architect's", edit: func(c *supervise.Claim, _ map[store.RetroAgent]time.Time) { c.Role = claim.RoleArchitect }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, retros := base, map[store.RetroAgent]time.Time{}
			for key, at := range open {
				retros[key] = at
			}
			if tc.edit != nil {
				tc.edit(&c, retros)
			}
			if got := retroOpenAtFailure(retros, c); got != tc.want {
				t.Fatalf("the failure of %+v with open retros %v reaches the workflow: %t, want %t", c, retros, got, tc.want)
			}
		})
	}
}
