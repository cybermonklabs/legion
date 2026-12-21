package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const silenceProbeWaitSlot = "implementer-2"

// Two open plan steps share the same derived issue phase, which cannot identify either one.
// The first task's agent declares a wait on its own run. Only the second task's agent, whose
// assignment lost its delivery, is prompted again.
func TestSilenceSweepKeepsTwoOpenStepDeadlinesUnderOnePhaseCopy(t *testing.T) {
	t.Parallel()
	const silenceBound = time.Second // The deadline loop arms wall timers using this duration.
	const repairSecret = "repair-step-session-secret"
	const waitSecret = "waiting-step-session-secret"
	const waitingOn = "the remote check"
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.WorkerSilence = silenceBound
		cfg.ProbeInterval = 3 * time.Hour
		cfg.WorkerBootTimeout = 3 * time.Hour
		cfg.WorkerStallBackstops = map[claim.Role]time.Duration{claim.RoleImplementer: 3 * time.Hour}
	})
	r.clock.advanceTo(r.clock.Now().Truncate(time.Second).Add(time.Second))
	issue := r.issue(1)
	silent := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	waiting := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	token, err := claim.AgentToken(r.project, issue, silenceProbeWaitSlot)
	if err != nil {
		t.Fatalf("name the waiting step's own agent: %v", err)
	}
	waiting.Token, waiting.Session = token, "ses-"+string(token)
	waiting.SessionFile = "/sessions/" + string(token) + ".jsonl"
	waiting.Locator = pauseRigPodLocator(token, issue)
	waiting.BootTokenHash = supervise.HashBootToken(pauseRigBootToken(token))
	// The daemon recorded both assignments. The silent session has no surviving delivery of its
	// task. Do not seed an owed entry: admission would then resend it independently of silence.
	silent.GivenEntry = 1
	waiting.GivenEntry, waiting.ServedEntry = 1, 1
	repairHash, waitHash := sha256.Sum256([]byte(repairSecret)), sha256.Sum256([]byte(waitSecret))
	silent.CapabilityHash, waiting.CapabilityHash = repairHash[:], waitHash[:]
	seedSilenceOpenSteps(t, r, issue, silent, waiting)
	architect := r.token(issue, claim.RoleArchitect)
	r.envoy.hold(architect)
	r.envoy.hold(silent.Token)
	r.envoy.hold(waiting.Token)
	r.boot()
	silentShim := r.dialShim(pauseRigBootToken(silent.Token))
	waitShim := r.dialShim(pauseRigBootToken(waiting.Token))

	assertSilenceOpenSteps(t, r, issue, silent.Token, waiting.Token)

	steppedAt := r.clock.Now()
	wakeAt := steppedAt.Add(2 * time.Hour)
	// The HTTP server stamps declarations with wall time, independently of the sweep clock.
	declarationStart := time.Now().UTC().Truncate(time.Microsecond)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{
		ClaimToken: waiting.Token, SessionID: waiting.Session, Secret: waitSecret,
		WaitingOn: waitingOn, WakeAt: wakeAt.Format(time.RFC3339),
	}, false)
	declarationEnd := time.Now().UTC()
	if status != http.StatusOK {
		t.Fatalf("declare the waiting step's two-hour wait: HTTP %d: %s", status, body)
	}
	var answer api.WaitResponse
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode the wait: %v", err)
	}
	wait := answer.Wait
	if wait == nil || wait.ID == "" || wait.Issue != issue || wait.Task != "check" || wait.Position != 1 ||
		wait.Claim != waiting.Token || !wait.WakeAt.Equal(wakeAt) {
		t.Fatalf("wait declaration = %+v, want the first task's open step with wake time %s", wait, wakeAt)
	}
	if wait.DeclaredAt.Before(declarationStart) || wait.DeclaredAt.After(declarationEnd) {
		t.Fatalf("wait declared at %s, outside its HTTP request interval [%s, %s]", wait.DeclaredAt, declarationStart, declarationEnd)
	}

	// End the silent agent's turn first. In the phase-key control the waiting agent's later
	// deadline write replaces the silent agent's row.
	for _, worker := range []struct {
		claim supervise.Claim
		shim  *shim
	}{{silent, silentShim}, {waiting, waitShim}} {
		worker.shim.send(shimwire.AgentStart{})
		r.awaitState(worker.claim.Token, supervise.StateWorking, "the daemon read the agent's turn start")
		worker.shim.send(shimwire.AgentEnd{})
		if c := r.awaitState(worker.claim.Token, supervise.StateIdle, "the daemon read the agent's turn end"); c.Pending != nil {
			t.Fatalf("%s holds delivery %+v before the silence deadline", c.Token, c.Pending)
		}
	}

	deadline := steppedAt.Add(silenceBound)
	r.eventually("the stored silence deadlines to be scheduled", func() bool {
		dues := openStepSilenceDeadlines(t, r, issue)
		if len(dues) == 0 {
			return false
		}
		for _, due := range dues {
			if !due.Equal(deadline) {
				return false
			}
		}
		return true
	})
	before := openStepSilenceDeadlines(t, r, issue)
	if len(before) != 2 || !before[silent.Token].Equal(deadline) || !before[waiting.Token].Equal(deadline) {
		t.Errorf("want two distinct open-step deadlines at %s for %s and %s, got %d: %v", deadline, silent.Token, waiting.Token, len(before), before)
	}
	assertNoSilencePrompt(t, silentShim, "before the silent step's deadline")
	assertNoSilencePrompt(t, waitShim, "before the waiting step's deadline")
	assertSilenceOpenSteps(t, r, issue, silent.Token, waiting.Token)
	t.Logf("%s has two open steps sharing its derived implementing phase; stored deadlines %v; wait %s names %s", issue, before, wait.ID, wakeAt)

	// PastBound is strict. Move by one microsecond past the deadline, at the store's precision,
	// and hold that clock reading while the daemon's own sweep and outbox deliver the work.
	pastDeadline := deadline.Add(time.Microsecond)
	r.clock.advanceTo(pastDeadline)
	r.eventually("the daemon's timer to judge the open-step deadlines it kept", func() bool {
		dues := openStepSilenceDeadlines(t, r, issue)
		for token := range before {
			if !dues[token].After(pastDeadline) {
				return false
			}
		}
		return true
	})
	t.Logf("deadlines judged at %s: %v", pastDeadline, openStepSilenceDeadlines(t, r, issue))
	prompt := readSilenceProbePrompt(t, silentShim, 5*time.Second)
	if prompt == nil {
		t.Fatalf("no redelivery for %s after its open step's deadline %s", silent.Token, deadline)
	}
	if prompt.DeliveryID == "" || !strings.Contains(prompt.Message, "Task: repair.") ||
		!strings.Contains(prompt.Message, "Resume the existing phase work.") || strings.Contains(prompt.Message, "Task: check.") {
		t.Fatalf("silent step received %+v, want its repair task, not the waiting task", prompt)
	}
	t.Logf("silent step received delivery %s at %s: %s", prompt.DeliveryID, r.clock.Now(), prompt.Message)
	silentShim.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	// Leave the repaired worker in this turn. A new silence after the turn would be entitled
	// to its own delivery and is not the silence under test.
	silentShim.send(shimwire.AgentStart{})
	r.awaitState(silent.Token, supervise.StateWorking, "the repaired worker took the task")
	assertNoSilencePrompt(t, silentShim, "after the silent step took its one repair")
	assertNoSilencePrompt(t, waitShim, "after the waiting step's silence deadline")

	var notices []pauseEnvoyPublish
	r.eventually("the architect to receive the silent step's Envoy notice", func() bool {
		notices = nil
		for _, message := range r.envoy.publishedTo(architect) {
			if message.message == "worker-silent on "+issue {
				notices = append(notices, message)
			}
		}
		return len(notices) != 0
	})
	if len(notices) != 1 || !notices[0].at.Equal(pastDeadline) {
		t.Fatalf("Envoy notices = %+v, want one notice of the silent implementer's repair at %s", notices, pastDeadline)
	}
	t.Logf("one Envoy notice at %s: %s", notices[0].at, notices[0].message)
	assertSilenceOpenSteps(t, r, issue, silent.Token, waiting.Token)

	justBeforeWake := wakeAt.Add(-time.Second)
	r.clock.advanceTo(justBeforeWake)
	// The clock jump does not wake a wall timer. A report from the repair turn wakes the
	// daemon through its claim-event hook without changing the waiting claim or deadline.
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
		ClaimToken: silent.Token, SessionID: silent.Session, Secret: repairSecret,
		Activity: claim.SessionActivity{At: time.Now().UTC()},
	}, false); status != http.StatusNoContent {
		t.Fatalf("report activity of the repaired agent: HTTP %d: %s", status, body)
	}
	r.eventually("the waiting step's deadline to be judged just before its named wake", func() bool {
		return openStepSilenceDeadlines(t, r, issue)[waiting.Token].After(justBeforeWake)
	})
	assertNoSilencePrompt(t, waitShim, "one second before the declared wait's wake")
	assertNoSilencePrompt(t, silentShim, "no second delivery of the repair")
	if got := r.envoy.publishedTo(waiting.Token); len(got) != 0 {
		t.Fatalf("Envoy messages to the waiting step before %s: %+v", wakeAt, got)
	}
	if got := r.count(`select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and (payload->>'claim' = $2 or payload->>'planTask' = 'check')`, issue, string(waiting.Token)); got != 0 {
		t.Fatalf("the waiting step has %d queued starts before its named wake %s", got, wakeAt)
	}
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := r.records.RunOfWait(ctx, tx, issue, wait.ID)
		if err != nil {
			return err
		}
		if !found || run.Claim != waiting.Token || run.Ref.Task().String() != "check" || run.Wait == nil ||
			run.Wait.EndedAt != nil || !run.Wait.WakeAt.Equal(wakeAt) {
			return fmt.Errorf("wait %s on the first task's open step is not still standing until %s: %+v", wait.ID, wakeAt, run)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("no delivery or queued start for the waiting step as of %s", justBeforeWake)
}

func seedSilenceOpenSteps(t *testing.T, r *pauseDaemonRig, issue string, silent, waiting supervise.Claim) {
	t.Helper()
	r.seed(r.root(issue, phase.Implementing), silent, waiting)
	version := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: "two-open-steps", Source: record.PlanSourceOwner,
		GivenBy: r.token(issue, claim.RoleArchitect), GivenAt: r.clock.Now()}
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	tasks := []record.PlanTask{
		{Issue: issue, Generation: 1, Task: "check", PlanVersion: 1, BlockText: "Check the importer.", State: record.TaskRunning, Place: place},
		{Issue: issue, Generation: 1, Task: "repair", PlanVersion: 1, BlockText: "Repair the cache.", State: record.TaskRunning, Place: place},
	}
	const waitAgentKey = "check-importer"
	steps := record.NameAgents(nil, []record.KeyName{{Name: silenceProbeWaitSlot, AgentKey: waitAgentKey, Generation: 1}}, nil, []record.PlanStep{
		{Issue: issue, Generation: 1, Task: "check", Position: 1, Role: string(waiting.Role), Type: "implementation", AgentKey: waitAgentKey},
		{Issue: issue, Generation: 1, Task: "repair", Position: 1, Role: string(silent.Role), Type: "implementation"},
	})
	entries := map[string]record.RunEntry{
		"check":  {Entry: 1, Task: tasks[0].BlockText},
		"repair": {Entry: 1, Task: tasks[1].BlockText},
	}
	workers := map[string]claim.Token{"check": waiting.Token, "repair": silent.Token}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := seedRunningPlan(ctx, tx, r.records, version, tasks, steps, entries, workers); err != nil {
			return err
		}
		recorded, err := r.records.Issue(ctx, tx, issue)
		if err != nil {
			return err
		}
		if recorded == nil {
			return fmt.Errorf("no issue %s from which to derive the compatibility phase", issue)
		}
		return writesAsSeeded(ctx, tx, r.records, *recorded)
	}); err != nil {
		t.Fatalf("seed the two open steps: %v", err)
	}
}

func assertSilenceOpenSteps(t *testing.T, r *pauseDaemonRig, key string, silent, waiting claim.Token) {
	t.Helper()
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil || issue.Phase != phase.Implementing || len(issue.Running) != 2 {
			return fmt.Errorf("issue = %+v, want two running steps under the same derived implementing phase", issue)
		}
		if issue.Running[0].Task != "check" || issue.Running[1].Task != "repair" {
			return fmt.Errorf("open step order = [%s, %s], want [check, repair]", issue.Running[0].Task, issue.Running[1].Task)
		}
		for _, step := range issue.Running {
			if step.Phase != issue.Phase || !issue.TakesWork(step) {
				return fmt.Errorf("step %+v of %s is not open under the shared phase %s", step, key, issue.Phase)
			}
		}
		runs, err := r.records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		if len(runs) != 2 {
			return fmt.Errorf("open runs = %+v, want two", runs)
		}
		want := map[claim.Token]string{silent: "repair", waiting: "check"}
		for _, run := range runs {
			if task := want[run.Claim]; task == "" || run.Ref.Task().String() != task || run.Ref.Position() != 1 {
				return fmt.Errorf("unexpected open run: %+v", run)
			}
			delete(want, run.Claim)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the issue and its two open steps under one phase copy: %v", err)
	}
}

func openStepSilenceDeadlines(t *testing.T, r *pauseDaemonRig, issue string) map[claim.Token]time.Time {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select token, due from silence_deadlines where issue = $1`, issue)
	if err != nil {
		t.Fatalf("read the silence deadlines of %s: %v", issue, err)
	}
	defer rows.Close()
	dues := make(map[claim.Token]time.Time, 2)
	for rows.Next() {
		var token string
		var due time.Time
		if err := rows.Scan(&token, &due); err != nil {
			t.Fatal(err)
		}
		if _, duplicate := dues[claim.Token(token)]; duplicate {
			t.Fatalf("more than one silence deadline for %s", token)
		}
		dues[claim.Token(token)] = due.UTC()
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return dues
}

func assertNoSilencePrompt(t *testing.T, sh *shim, when string) {
	t.Helper()
	if got := readSilenceProbePrompt(t, sh, time.Second); got != nil {
		t.Fatalf("%s: unwanted prompt %+v", when, got)
	}
}

// A connection that ends or a negotiation left unanswered does not prove there was no prompt.
func readSilenceProbePrompt(t *testing.T, sh *shim, within time.Duration) *shimwire.Prompt {
	t.Helper()
	if err := sh.conn.SetReadDeadline(time.Now().Add(within)); err != nil {
		t.Fatalf("set the prompt read deadline: %v", err)
	}
	for {
		line, err := sh.lines.ReadBytes('\n')
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return nil
		}
		if err != nil {
			t.Fatalf("read a frame from the daemon: %v", err)
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			sh.answerState(f.ID, sh.inTurn.Load())
		case shimwire.Prompt:
			return &f
		default:
			t.Fatalf("the daemon sent %#v, want a prompt or a handshake", f)
		}
	}
}
