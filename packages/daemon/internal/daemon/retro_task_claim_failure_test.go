package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestARetroAfterTheCloseEndsWhenItsAgentsTaskClaimFails holds the end of a retro after the close whose agent's
// claim fails. The close opens the retro on the implementer's own claim (retroAgent names it when no run of the
// role names another), and an implementer task whose plan agent is the implementer launches on that same claim, so
// the claim can hold a task launch. The daemon leaves the terminal fact of a claim in task custody to the task
// observation (claimDurableState through taskClaimCustody, and replayTerminal at the boot), but only that
// claim's ClaimFailed ends the retro (workflow's endRetroOfFailedClaim). So the failure of such a claim still
// reaches the workflow, live and at the boot replay, and the retro ends stopped by its agent's going. A claim with no
// failure time failed before the claims kept one, and its retro ends too. The failure of a claim in task custody that
// works no open retro stays with the task observation. A failure from before the retro opened reaches the workflow
// marked RetroOnly, and the workflow keeps the retro while its retro start is queued and ends it when none is.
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
		noStart    bool
		wantKept   bool
		wantEnded  bool
	}{
		{name: "live, the agent's claim holds a task launch", taskLaunch: true, wantEnded: true},
		{name: "live, the agent's claim holds no task launch", taskLaunch: false, wantEnded: true},
		{name: "at the boot replay, the agent's claim holds a task launch", taskLaunch: true, atBoot: true, wantEnded: true},
		{name: "at the boot replay, the agent's claim holds no task launch", taskLaunch: false, atBoot: true, wantEnded: true},
		{name: "live, a claim that holds a task launch works no open retro", taskLaunch: true, noClose: true},
		{name: "at the boot replay, a claim that holds a task launch works no open retro", taskLaunch: true, atBoot: true, noClose: true},
		{name: "at the boot replay, the claim failed before the retro opened, whose start is queued", taskLaunch: true, atBoot: true,
			stored: failedBeforeTheRetro, wantKept: true},
		{name: "at the boot replay, the claim failed before the retro opened, with no start queued", taskLaunch: true, atBoot: true,
			stored: failedBeforeTheRetro, noStart: true, wantEnded: true},
		{name: "at the boot replay, the claim has no failure time", taskLaunch: true, atBoot: true, stored: noFailureTime, wantEnded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newFailedRetroAgentRig(t, claim.RoleImplementer, tc.taskLaunch, !tc.noClose)
			failed := r.failTheAgent(!tc.atBoot)
			if tc.atBoot {
				before := r.retro()
				if before.ended {
					t.Fatalf("the retro is %+v before the boot replay, want it open: no live fact reached the workflow", before)
				}
				if tc.stored != nil {
					tc.stored(&failed, before.openedAt)
				}
				if tc.noStart {
					if _, err := r.st.Pool().Exec(r.ctx, `delete from outbox where kind = 'supervise' and issue = $1 and payload->>'op' = 'start'`,
						custodyTestIssue); err != nil {
						t.Fatal(err)
					}
				}
				if tc.wantKept || tc.noStart {
					var retroStarts int
					if err := r.st.Pool().QueryRow(r.ctx, `select count(*) from outbox where kind = 'supervise' and issue = $1
						and payload->>'op' = 'start' and payload->>'retroRun' is not null`, custodyTestIssue).Scan(&retroStarts); err != nil {
						t.Fatal(err)
					}
					if (retroStarts > 0) != tc.wantKept {
						t.Fatalf("UNKNOWN: the queued retro starts of %s = %d, want some: %t", custodyTestIssue, retroStarts, tc.wantKept)
					}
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
			if tc.wantKept {
				if !applied[id] || got.ended {
					t.Fatalf("after the replay of a failure from before the retro opened, whose start is queued, the terminal fact %s is applied: "+
						"%t and the retro is %+v; want it applied as RetroOnly and the retro open for its start", id, applied[id], got)
				}
				return
			}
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
	role    claim.Role
	agent   claim.Token
}

// newFailedRetroAgentRig starts a root's run as the phase walk does, with role's own claim holding a task launch or
// not. With closed set, the engine's close of the done issue opens the retro after the close on the implementer's own
// claim; for an architect, the retro is then the owner's, on the architect's claim, as retroAgent names it for a merging
// task with no implementation step (workflow's TestTheRetroAfterACloseKeepsItsMergingTasksOwnImplementer).
func newFailedRetroAgentRig(t *testing.T, role claim.Role, taskLaunch, closed bool) *failedRetroAgentRig {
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
	agent, err := claim.AgentToken("legion", issue.Key, claim.Agent(role))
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
		t.Fatalf("the %s's claim %s holds a task launch: %t (%v), want %t", role, agent, held, err, taskLaunch)
	}

	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: 24 * time.Hour}, quietLogger(), workflowtest.Core)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Limits.LaunchFailures = 1
	r := &failedRetroAgentRig{t: t, ctx: ctx, st: st, records: records, engine: engine, sup: sup, role: role, agent: agent}
	if !closed {
		return r
	}
	applyFact(t, pool, "dispatch", "ev-done", intake.DispatchIssue{Key: issue.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.closed",
		Status: "done", Title: issue.Title, Rank: "A"}, engine)
	if role == claim.RoleArchitect {
		if _, err := pool.Exec(ctx, `update run_retros set agent = $1 where issue = $2 and generation = 1 and opened_at is not null`,
			string(agent), issue.Key); err != nil {
			t.Fatalf("name the owner's claim %s the agent of the retro after the close: %v", agent, err)
		}
	}
	if open := r.retro(); !open.opened || open.ended || open.agent != agent {
		t.Fatalf("after the close the retro after the close is %+v, want it open on the %s's claim %s", open, role, agent)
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
		Issue: custodyTestIssue, Role: r.role, State: supervise.StateQueued})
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
	// An architect's claim spends no launch budget and relaunches after its pod ends (supervise's exhausts), so it
	// fails by a session conflict, one of the ends an architect's claim has.
	end, want := supervise.Event(supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now(),
	}}), supervise.StateExhausted
	if r.role == claim.RoleArchitect {
		end, want = supervise.SessionConflict{Claim: r.agent, Reason: "the session name is another claim's"}, supervise.StateFailed
	}
	if err := machine.Handle(r.ctx, end); err != nil {
		r.t.Fatalf("the retro's agent ends by %T: %v", end, err)
	}
	testwait.Returns(r.t, "the agent's machine's decisions in flight to end", machine.Wait)
	failed := machine.Claim()
	if failed.State != want || failed.FailedAt.IsZero() || r.role != claim.RoleArchitect && failed.FailureCause != supervise.CauseDied {
		r.t.Fatalf("the retro's agent after %T is %s (cause %q) failed at %s, want %s with a failure time", end, failed.State,
			failed.FailureCause, failed.FailedAt, want)
	}
	return failed
}

// workerDied counts the worker-died notices the workflow queued for the rig's issue.
func (r *failedRetroAgentRig) workerDied() int {
	r.t.Helper()
	var n int
	if err := r.st.Pool().QueryRow(r.ctx, `select count(*) from outbox where kind = 'notice' and issue = $1
		and payload->>'kind' = 'worker-died'`, custodyTestIssue).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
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

// TestAnOwnersRetroAfterTheCloseEndsWhenTheOwnersClaimFails holds the end of an owner's retro by the failure of the
// owner's claim, an architect's. The workflow handles an architect's failure apart (the owner's restart and notices),
// and the retro's end comes before that handling. The owner's claim can hold a task launch too, for an owner's step:
// then the daemon marks the failure as in task custody, and the workflow ends the retro and leaves the rest of the
// failure to the task observation, so it queues no worker-died notice of its own.
func TestAnOwnersRetroAfterTheCloseEndsWhenTheOwnersClaimFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		taskLaunch bool
		atBoot     bool
		wantDied   int
	}{
		{name: "live, the owner's claim holds no task launch", wantDied: 1},
		{name: "at the boot replay, the owner's claim holds no task launch", atBoot: true, wantDied: 1},
		{name: "live, the owner's claim holds a task launch", taskLaunch: true},
		{name: "at the boot replay, the owner's claim holds a task launch", taskLaunch: true, atBoot: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newFailedRetroAgentRig(t, claim.RoleArchitect, tc.taskLaunch, true)
			died := r.workerDied()
			failed := r.failTheAgent(!tc.atBoot)
			if tc.atBoot {
				if before := r.retro(); before.ended {
					t.Fatalf("the owner's retro is %+v before the boot replay, want it open: no live fact reached the workflow", before)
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
			if !applied[id] || !got.ended || got.outcome != string(record.RetroOutcomeStopped) || got.endedBy != string(record.RetroEndAgentGone) {
				t.Fatalf("after the failure of the owner's claim %s (task launch %t) the terminal fact %s is applied: %t and the owner's retro is %+v; "+
					"want it applied and the retro ended stopped by its agent's going", r.agent, tc.taskLaunch, id, applied[id], got)
			}
			if gotDied := r.workerDied() - died; gotDied != tc.wantDied {
				t.Fatalf("the workflow queued %d worker-died notices for the failure of the owner's claim (task launch %t), want %d", gotDied,
					tc.taskLaunch, tc.wantDied)
			}
		})
	}
}

// TestABootEndsTheRetroAnEarlierReleaseLeftOpenOnAFailedClaim holds the boot's end of a retro that an earlier release
// left open on a failed claim. That release applied the failure of the retro's agent and returned before the retro's
// end, for an architect's claim or a claim that works no step, or opened the retro at a close after the claim had
// failed. No fact ends such a retro any more, so the workflow's boot ends it (workflow's endRetrosOfFailedAgents),
// stopped by its agent's going and telling nobody. A second boot changes nothing. A claim that launched again since
// keeps its retro.
func TestABootEndsTheRetroAnEarlierReleaseLeftOpenOnAFailedClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		role                 claim.Role
		failedBeforeTheRetro bool
		relaunched           bool
		wantEnded            bool
	}{
		{name: "the implementer's claim works the retro after the close", role: claim.RoleImplementer, wantEnded: true},
		{name: "the owner's claim works the owner's retro", role: claim.RoleArchitect, wantEnded: true},
		{name: "the claim failed before the retro opened", role: claim.RoleImplementer, failedBeforeTheRetro: true, wantEnded: true},
		{name: "the control: the claim launched again since", role: claim.RoleImplementer, relaunched: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newFailedRetroAgentRig(t, tc.role, false, true)
			failed := r.failTheAgent(false)
			applyFact(t, r.st.Pool(), terminalSource, terminalEventID(failed, failed.State), intake.ClaimFailedOf(failed, r.sup.deps.Limits))
			before := r.retro()
			if before.ended {
				t.Fatalf("the retro is %+v after the earlier release applied its agent's failure, want it open", before)
			}
			// The daemon's supervisor keeps its claims in Postgres, where the workflow's boot reads them. This rig's
			// supervisor keeps them in memory (outboxClaimStore), so the test stores the failed claim as the daemon's
			// store does.
			if _, err := r.st.PutClaim(r.ctx, failed); err != nil {
				t.Fatalf("store the failed claim %s as the daemon's store does: %v", r.agent, err)
			}
			// The earlier release's outbox delivered the start of the retro after the close long ago.
			if _, err := r.st.Pool().Exec(r.ctx, `delete from outbox where kind = 'supervise' and issue = $1 and payload->>'op' = 'start'`,
				custodyTestIssue); err != nil {
				t.Fatal(err)
			}
			seed := func(what, query string, args ...any) {
				t.Helper()
				tag, err := r.st.Pool().Exec(r.ctx, query, args...)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("UNKNOWN: %s: %d rows, %v; want the claim's one row", what, tag.RowsAffected(), err)
				}
			}
			if tc.failedBeforeTheRetro {
				seed("move the claim's failure before the retro opened", `update claims set failed_at = $2 where token = $1`,
					string(r.agent), before.openedAt.Add(-time.Minute))
			}
			if tc.relaunched {
				seed("launch the claim again", `update claims set state = 'queued', failed_at = null where token = $1`, string(r.agent))
			}
			wantState := "failed"
			if tc.relaunched {
				wantState = "queued"
			}
			var stored string
			if err := r.st.Pool().QueryRow(r.ctx, `select state from claims where token = $1`, string(r.agent)).Scan(&stored); err != nil ||
				stored != wantState {
				t.Fatalf("UNKNOWN: the claim %s is stored %q (%v), want %q", r.agent, stored, err, wantState)
			}
			died := r.workerDied()
			var afterFirst failedRetroRow
			for boot := int64(1); boot <= 2; boot++ {
				if _, err := intake.ApplyFact(r.ctx, r.st.Pool(), "daemon", fmt.Sprintf("boot:legion:%d", boot), intake.DaemonBooted{Boot: boot},
					r.engine); err != nil {
					t.Fatalf("boot %d: %v", boot, err)
				}
				if boot == 1 {
					afterFirst = r.retro()
				}
			}
			got := r.retro()
			if got != afterFirst {
				t.Fatalf("the second boot changed the retro from %+v to %+v, want it unchanged", afterFirst, got)
			}
			if !tc.wantEnded {
				if got.ended {
					t.Fatalf("after two boots the retro of a claim that launched again is %+v, want it open", got)
				}
				return
			}
			if !got.ended || got.outcome != string(record.RetroOutcomeStopped) || got.endedBy != string(record.RetroEndAgentGone) {
				t.Fatalf("after two boots the retro of the %s's failed claim is %+v; want it ended stopped by its agent's going", tc.role, got)
			}
			if gotDied := r.workerDied() - died; gotDied != 0 {
				t.Fatalf("the boots queued %d worker-died notices for the failure an earlier release applied, want none", gotDied)
			}
		})
	}
}

// TestAFailureWhoseTaskCustodyTheDaemonCannotReadWaitsForTheBootReplay holds a live failure whose task custody the
// daemon cannot read. The daemon does not guess the custody. A store failure stops the daemon, as a fact the store
// refuses does (settleLive); another read error leaves the fact unapplied with an alert, as a fact that fails to apply
// does. Either way the boot replay, which reads the custody again, applies the fact in full. The claim is the owner's,
// whose failure, applied in full, also tells the owner's worker-died notice; one marked RetroOnly tells none.
func TestAFailureWhoseTaskCustodyTheDaemonCannotReadWaitsForTheBootReplay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		store     bool
		wantLine  string
		wantStops bool
	}{
		{name: "a store failure stops the daemon", store: true, wantLine: storeRefusedLine, wantStops: true},
		{name: "another read error leaves the fact unapplied", wantLine: unappliedLine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newFailedRetroAgentRig(t, claim.RoleArchitect, false, true)
			died := r.workerDied()
			failed := r.failTheAgent(false)
			// Only the custody read fails: the claim's retro still reads as open at its failure.
			restore := breakTaskCustodyRead(t, r.ctx, r.st, failed.Token, tc.store)
			logged := &testlog.Buffer{}
			log := slog.New(slog.NewJSONHandler(logged, nil))
			alerts, err := alertline.NewRoute(t.Context(), log, "LEGION", "")
			if err != nil {
				t.Fatal(err)
			}
			w := &workflowRuntime{pool: r.st.Pool(), records: r.records, bootStore: r.st, life: r.ctx, handlers: []intake.Handler{r.engine},
				log: log, alerts: alerts, dispatchProject: "LEGION", limits: r.sup.deps.Limits, failed: make(chan error, 1)}
			w.claimDurableState(failed, failed.State)
			restore()
			id := terminalEventID(failed, failed.State)
			applied, err := intake.Applied(r.ctx, r.st.Pool(), terminalSource, []string{id})
			if err != nil {
				t.Fatal(err)
			}
			if got := r.retro(); applied[id] || got.ended {
				t.Fatalf("with the claim's task custody unread, the fact %s is applied: %t and the retro is %+v; want the fact unapplied and "+
					"the retro open", id, applied[id], got)
			}
			for _, line := range []string{storeRefusedLine, unappliedLine} {
				want := 0
				if line == tc.wantLine {
					want = 1
				}
				if lines := jsonLines(t, logged, line); len(lines) != want {
					t.Fatalf("the lines %q = %+v, want %d for the failure whose custody the daemon could not read", line, lines, want)
				}
			}
			select {
			case stop := <-w.failed:
				if !tc.wantStops {
					t.Fatalf("the daemon stops with %v for a custody read error that is not the store's, want it to go on", stop)
				}
			default:
				if tc.wantStops {
					t.Fatal("the daemon goes on after the store failed the custody read, want it to stop as for a fact the store refused")
				}
			}
			restarted := &workflowRuntime{pool: r.st.Pool(), records: r.records, bootStore: r.st, handlers: []intake.Handler{r.engine},
				log: quietLogger(), limits: r.sup.deps.Limits}
			if err := restarted.replayTerminal(r.ctx, []supervise.Claim{failed}, bootTimeout); err != nil {
				t.Fatalf("replay the failed claim at the boot: %v", err)
			}
			if applied, err = intake.Applied(r.ctx, r.st.Pool(), terminalSource, []string{id}); err != nil {
				t.Fatal(err)
			}
			if got := r.retro(); !applied[id] || !got.ended || got.endedBy != string(record.RetroEndAgentGone) {
				t.Fatalf("after the boot replay the fact %s is applied: %t and the retro is %+v; want it applied and the retro ended by its "+
					"agent's going", id, applied[id], got)
			}
			if gotDied := r.workerDied() - died; gotDied != 1 {
				t.Fatalf("the owner's failure queued %d worker-died notices, want 1: the boot applies it in full", gotDied)
			}
		})
	}
}

// TestAWorkingClaimWhoseTaskCustodyTheDaemonCannotReadIsLogged holds the custody read of a claim in a state that
// has no terminal fact: an error of that read is logged with the claim, and the daemon goes on.
func TestAWorkingClaimWhoseTaskCustodyTheDaemonCannotReadIsLogged(t *testing.T) {
	t.Parallel()
	r := newFailedRetroAgentRig(t, claim.RoleArchitect, false, true)
	working := r.failTheAgent(false)
	working.State = supervise.StateWorking
	restore := breakTaskCustodyRead(t, r.ctx, r.st, working.Token, false)
	logged := &testlog.Buffer{}
	w := &workflowRuntime{pool: r.st.Pool(), records: r.records, bootStore: r.st, life: r.ctx, handlers: []intake.Handler{r.engine},
		log: slog.New(slog.NewJSONHandler(logged, nil)), limits: r.sup.deps.Limits, failed: make(chan error, 1)}
	w.claimDurableState(working, supervise.StateWorking)
	restore()
	lines := jsonLines(t, logged, custodyUnreadLine)
	if len(lines) != 1 || lines[0]["claim"] != string(working.Token) || lines[0]["level"] != "WARN" {
		t.Fatalf("the lines %q = %+v, want one warning naming the claim %s", custodyUnreadLine, lines, working.Token)
	}
	select {
	case stop := <-w.failed:
		t.Fatalf("the daemon stops with %v for the custody read of a working claim, want it to go on", stop)
	default:
	}
}

// breakTaskCustodyRead makes the task custody read of token fail until the returned func restores it: with storeFails
// set, as the store fails (storeFailure: the table is missing), and otherwise with an error of another kind.
func breakTaskCustodyRead(t *testing.T, ctx context.Context, st *store.Store, token claim.Token, storeFails bool) func() {
	t.Helper()
	pool := st.Pool()
	if _, err := pool.Exec(ctx, `alter table task_agent_launches rename to task_agent_launches_unread`); err != nil {
		t.Fatal(err)
	}
	if !storeFails {
		if _, err := pool.Exec(ctx, `create function task_agent_launches_unreadable() returns setof task_agent_launches_unread
			language plpgsql as $$ begin raise exception 'the task custody is unreadable'; end $$`); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `create view task_agent_launches as select * from task_agent_launches_unreadable()`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.HasTaskClaim(ctx, token); err == nil || storeFailure(err) != storeFails {
		t.Fatalf("UNKNOWN: the broken custody read of %s returns %v (a store failure: %t), want an error that is a store failure: %t",
			token, err, err != nil && storeFailure(err), storeFails)
	}
	return func() {
		t.Helper()
		if !storeFails {
			if _, err := pool.Exec(ctx, `drop view task_agent_launches`); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `drop function task_agent_launches_unreadable()`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := pool.Exec(ctx, `alter table task_agent_launches_unread rename to task_agent_launches`); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAFailedClaimInTaskCustodyReachesOnlyTheRetroOfItsOwnIssue holds which failures of a claim in task custody still
// reach the workflow: only a failure of the agent of an open retro of the claim's own issue. The workflow weighs when
// the retro opened against the failure (endRetrosOfGoneAgent), so a retro that opened after the failure reaches it too.
func TestAFailedClaimInTaskCustodyReachesOnlyTheRetroOfItsOwnIssue(t *testing.T) {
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
		}, want: true},
		{name: "the retro is of another issue", edit: func(c *supervise.Claim, _ map[store.RetroAgent]time.Time) { c.Issue = "LEGION-210" }},
		{name: "the claim has no failure time", edit: func(c *supervise.Claim, _ map[store.RetroAgent]time.Time) { c.FailedAt = time.Time{} }, want: true},
		{name: "the claim is an architect's", edit: func(c *supervise.Claim, _ map[store.RetroAgent]time.Time) { c.Role = claim.RoleArchitect }, want: true},
		{name: "the claim names no issue", edit: func(c *supervise.Claim, _ map[store.RetroAgent]time.Time) { c.Issue = "" }},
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
			if got := worksOpenRetro(retros, c); got != tc.want {
				t.Fatalf("the failure of %+v with open retros %v reaches the workflow: %t, want %t", c, retros, got, tc.want)
			}
		})
	}
}
