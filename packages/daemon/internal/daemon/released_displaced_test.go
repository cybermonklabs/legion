package daemon

// These proofs drive the booted daemon's recovery through PostgreSQL, JetStream and the fake
// runtime. They use baseline-compatible routes and events so the same proof can test the old
// recovery behavior without copying the implementation into the control.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	unchargedDecisionLogMsg = "supervise: decided recovery after an uncharged process end"
	launchedLogMsg          = "supervise: launched"
	gonePodSweepLogMsg      = "supervise: the pod this issue's claims record is not there, and no update round is open over it; nothing is decided of this issue"
)

func TestABootedDaemonReleasesAClaimWithNoWorkWhosePodWent(t *testing.T) {
	t.Parallel()

	t.Run("update-round-and-outside-end-release-idle-claims-arm-backstop-and-wake-on-task", func(t *testing.T) {
		r := newPauseDaemonRig(t, nil)
		r.o.orphanSweep = 100 * time.Millisecond

		issue1 := r.issue(1)
		issue2 := r.issue(2)
		pod1 := "pod-" + strings.ToLower(issue1)
		pod2 := "pod-" + strings.ToLower(issue2)
		opened := r.clock.Now().Add(-time.Minute)

		roles := []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleReviewer, claim.RoleTester}
		claims1 := make([]supervise.Claim, 0, len(roles))
		for _, role := range roles {
			c := inPodRound(r.running(issue1, role, supervise.StateIdle), opened)
			c.Locator.Sandbox.PodUID = pod1
			c.Locator.Incarnation = runtime.SandboxIncarnation(pod1, 1)
			c.UpdateRound = supervise.PodRound(pod1)
			claims1 = append(claims1, c)
		}
		claims2 := make([]supervise.Claim, 0, len(roles))
		for _, role := range roles {
			c := r.running(issue2, role, supervise.StateIdle)
			c.Locator.Sandbox.PodUID = pod2
			c.Locator.Incarnation = runtime.SandboxIncarnation(pod2, 1)
			claims2 = append(claims2, c)
		}

		r.seed(r.root(issue1, phase.Implementing), claims1...)
		r.seed(r.root(issue2, phase.Testing), claims2...)

		// Record background activity on issue1's reviewer and issue2's reviewer so EndedWork records
		// what each end ended and we can verify that record stays on the released claim.
		rev1 := r.token(issue1, claim.RoleReviewer)
		rev2 := r.token(issue2, claim.RoleReviewer)
		for _, tok := range []claim.Token{rev1, rev2} {
			if _, err := r.st.PutClaimActivity(r.ctx, tok, 1, claim.SessionActivity{
				At:             r.clock.Now(),
				BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"subagent"}},
			}); err != nil {
				t.Fatalf("seed background activity for %s: %v", tok, err)
			}
		}

		// Script pod1 as replaced by its update round and both pods gone from the cluster.
		r.rt.ScriptIssuePod(issue1, pod1)
		r.rt.ScriptIssuePodDrift(issue1, runtime.DriftReason{Kind: runtime.DriftAccount, Text: "account default, now legion-worker"})
		r.rt.ScriptSuspendedOver(pod1)
		r.rt.ScriptIssuePod(issue2, pod2)

		r.boot()
		mark := r.mark()

		// Issue 1: update round replaces its pod -> displaced observations, pod gone.
		for _, c := range claims1 {
			r.rt.ScriptPodGone(c.Token, true)
			r.rt.Emit(runtime.Observation{
				Locator:   *c.Locator,
				Kind:      runtime.Gone,
				At:        r.clock.Now(),
				Displaced: true,
				Detail:    "update round replaced issue pod",
			})
		}
		// Issue 2: pod ended from outside -> PodEndNotOurs observations, pod gone.
		for _, c := range claims2 {
			r.rt.ScriptPodGone(c.Token, true)
			r.rt.Emit(runtime.Observation{
				Locator:    *c.Locator,
				Kind:       runtime.Gone,
				At:         r.clock.Now(),
				EndReading: runtime.PodEndNotOurs,
				Detail:     "cluster evicted pod from outside",
			})
		}

		allClaims := append(slices.Clone(claims1), claims2...)
		for _, c := range allClaims {
			r.awaitState(c.Token, supervise.StateSuspended, "claim with no work released")
		}

		// Let several orphan sweeps run over the gone pods to prove no sweep line reports claims
		// holding a gone pod.
		r.awaitFullSweep()
		r.awaitFullSweep()

		if goneLines := r.linesAfter(mark, gonePodSweepLogMsg); len(goneLines) != 0 {
			t.Fatalf("sweep wrote %d gone-pod lines, want 0: %+v", len(goneLines), goneLines)
		}

		// Check GET /legion/v1/state and GET /legion/v1/issues/{key}/record and operator claims
		// and logs for every released claim.
		stateBody := rawRouteJSON(t, r, "/legion/v1/state")
		record1 := rawRouteJSON(t, r, "/legion/v1/issues/"+issue1+"/record")
		record2 := rawRouteJSON(t, r, "/legion/v1/issues/"+issue2+"/record")

		storedClaims, err := r.st.EveryClaimOfProject(r.ctx, r.project)
		if err != nil {
			t.Fatalf("read stored claims: %v", err)
		}
		storedByToken := map[claim.Token]supervise.Claim{}
		for _, sc := range storedClaims {
			storedByToken[sc.Token] = sc
		}

		for _, c := range allClaims {
			// No supervise: launched line and no runtime launch.
			if launched := r.linesOf(launchedLogMsg, c.Token); len(launched) != 0 {
				t.Fatalf("%s logged %d %q lines, want 0", c.Token, len(launched), launchedLogMsg)
			}
			if got := len(r.rt.launchesOf(c.Token)); got != 0 {
				t.Fatalf("%s had %d runtime launches, want 0", c.Token, got)
			}

			// Operator view: suspended with source released and no locator.
			op := r.d.claim(c.Token)
			if op.State != string(supervise.StateSuspended) || op.SuspendedBy != string(supervise.SuspendedByReleased) || op.Locator != nil {
				t.Fatalf("operator claim %s = state:%q suspendedBy:%q locator:%+v, want suspended/released/nil",
					c.Token, op.State, op.SuspendedBy, op.Locator)
			}

			// State route and issue record route both show suspended with no locator.
			wantIssueClaimInStateAndRecord(t, stateBody, c.Issue, record1, record2, issue1, c.Role, string(supervise.StateSuspended), false)

			// Stored claim keeps EndedWork of what the end ended.
			sc := storedByToken[c.Token]
			if c.Issue == issue1 {
				if sc.EndedWork.Cause != "its pod was replaced" || !sc.EndedWork.Displaced {
					t.Fatalf("stored %s EndedWork = %+v, want displaced cause kept", c.Token, sc.EndedWork)
				}
			} else {
				if sc.EndedWork.Cause != "its pod was ended from outside it" || !sc.EndedWork.FromOutside {
					t.Fatalf("stored %s EndedWork = %+v, want from-outside cause kept", c.Token, sc.EndedWork)
				}
			}
			if (c.Token == rev1 || c.Token == rev2) && !sc.EndedWork.Background {
				t.Fatalf("stored %s EndedWork = %+v, want background work record preserved", c.Token, sc.EndedWork)
			}

			// Decision log line: one line with all required inputs and decision="released".
			wantEnd := "displaced"
			if c.Issue == issue2 {
				wantEnd = "ended_from_outside"
			}
			wantBootedDecisionLog(t, r, c.Token, c.Issue, wantEnd, "released", map[string]any{
				"hasTask":               false,
				"messageMarked":         false,
				"waitingSuspension":     false,
				"controller":            false,
				"recoveryPrerequisites": true,
				"prerequisiteReason":    "ok",
			})
		}

		// Open-phase workers have their backstop armed; non-open roles do not.
		if n := r.count(`select count(*) from pod_wake_backstops where project = $1 and issue = $2 and role = $3 and not fired`,
			r.project, issue1, string(claim.RoleImplementer)); n != 1 {
			t.Fatalf("open backstops for %s implementer = %d, want 1", issue1, n)
		}
		if n := r.count(`select count(*) from pod_wake_backstops where project = $1 and issue = $2 and role = $3 and not fired`,
			r.project, issue2, string(claim.RoleTester)); n != 1 {
			t.Fatalf("open backstops for %s tester = %d, want 1", issue2, n)
		}
		if n := r.count(`select count(*) from pod_wake_backstops where project = $1 and issue = $2 and role = $3 and not fired`,
			r.project, issue1, string(claim.RoleReviewer)); n != 0 {
			t.Fatalf("open backstops for non-open %s reviewer = %d, want 0", issue1, n)
		}

		// A task queued for a released claim afterwards starts that claim. The claim is issue1's
		// implementer: a reviewer's launch also reads its recorded pull request from GitHub
		// (workflowRuntime.reviewCommits), which this rig records none of.
		impl1 := r.token(issue1, claim.RoleImplementer)
		r.deliver(impl1, "carry on with the implementation")
		testwait.Eventually(t, "released implementer to start once given a task", func() bool {
			return len(r.rt.launchesOf(impl1)) == 1
		})
	})

	t.Run("task-message-mark-cutoff-turn-held-suspension-and-controller", func(t *testing.T) {
		r := newPauseDaemonRig(t, nil)

		issueTask := r.issue(1)
		issueMark := r.issue(2)
		issueCut := r.issue(3)
		issueHeld := r.issue(4)

		cTask := r.running(issueTask, claim.RoleImplementer, supervise.StateReady)
		cTask.Pending = &supervise.Delivery{ID: "outbox:101", Task: "finish pending work", Phase: phase.Implementing, Generation: 1}

		cMark := r.running(issueMark, claim.RoleImplementer, supervise.StateIdle)
		cMark.LastTurnStart = r.clock.Now().Add(-5 * time.Minute)
		cMark.LastTurnEnd = r.clock.Now().Add(-4 * time.Minute)

		cCut := r.running(issueCut, claim.RoleImplementer, supervise.StateWorking)
		cCut.LastTurnStart = r.clock.Now().Add(-time.Minute)
		cCut.Pending = &supervise.Delivery{
			ID:          "outbox:102",
			Task:        "mid-turn task",
			Phase:       phase.Implementing,
			Generation:  1,
			ConfirmedAt: r.clock.Now().Add(-time.Minute),
		}

		cHeld := r.running(issueHeld, claim.RoleImplementer, supervise.StateWorking)
		cHeld.LastTurnStart = r.clock.Now().Add(-time.Minute)

		r.seed(r.root(issueTask, phase.Implementing), cTask)
		r.seed(r.root(issueMark, phase.Implementing), cMark)
		r.seed(r.root(issueCut, phase.Implementing), cCut)
		r.seed(r.root(issueHeld, phase.Implementing), cHeld)

		r.boot()
		r.controllerUp()

		// 1. Mark cMark via real Envoy listener wake report so its message mark stands.
		r.applyFact("wake", "mark-before-end", intake.ListenerWake{
			Kind:   intake.ListenerWakeRole,
			Role:   string(cMark.Token),
			At:     r.clock.Now().Add(-time.Second),
			Report: "mark-before-end",
		})
		testwait.Eventually(t, "message mark to reach machine", func() bool {
			return r.claim(cMark.Token).MessageMarked()
		})

		// 2. Hold a controller suspension over cHeld (in turn).
		if err := r.machine(cHeld.Token).Handle(r.ctx, supervise.RequestSuspend{
			Claim:  cHeld.Token,
			By:     supervise.SuspendedByController,
			Reason: "controller holds this worker",
		}); !errors.Is(err, supervise.ErrSuspendHeld) {
			t.Fatalf("controller suspend of %s = %v, want ErrSuspendHeld", cHeld.Token, err)
		}

		// Capture controller's current locator and launch count before displacing it.
		ctrlToken := r.controller()
		ctrlLaunchesBefore := len(r.rt.launchesOf(ctrlToken))
		ctrlLoc := r.claim(ctrlToken).Locator
		if ctrlLoc == nil {
			t.Fatalf("controller %s has nil locator after controllerUp", ctrlToken)
		}

		// Emit uncharged ends for all five claims.
		r.rt.Emit(runtime.Observation{Locator: *cTask.Locator, Kind: runtime.Gone, At: r.clock.Now(), Displaced: true})
		r.rt.Emit(runtime.Observation{Locator: *cMark.Locator, Kind: runtime.Gone, At: r.clock.Now(), EndReading: runtime.PodEndNotOurs})
		r.rt.Emit(runtime.Observation{Locator: *cCut.Locator, Kind: runtime.Gone, At: r.clock.Now(), Displaced: true})
		r.rt.Emit(runtime.Observation{Locator: *cHeld.Locator, Kind: runtime.Gone, At: r.clock.Now(), EndReading: runtime.PodEndNotOurs})
		r.rt.Emit(runtime.Observation{Locator: *ctrlLoc, Kind: runtime.Gone, At: r.clock.Now(), Displaced: true})

		// Wait for held suspension to settle as suspended by controller (never released).
		r.awaitState(cHeld.Token, supervise.StateSuspended, "held controller suspension ends")
		if op := r.d.claim(cHeld.Token); op.SuspendedBy != string(supervise.SuspendedByController) {
			t.Fatalf("held claim %s suspendedBy = %q, want %q", cHeld.Token, op.SuspendedBy, supervise.SuspendedByController)
		}
		if got := len(r.rt.launchesOf(cHeld.Token)); got != 0 {
			t.Fatalf("held claim %s launched %d times, want 0", cHeld.Token, got)
		}
		wantBootedDecisionLog(t, r, cHeld.Token, issueHeld, "ended_from_outside", "suspended", map[string]any{
			"waitingSuspension":     true,
			"waitingSuspensionBy":   string(supervise.SuspendedByController),
			"suspendedBy":           string(supervise.SuspendedByController),
			"controller":            false,
			"recoveryPrerequisites": true,
		})

		// Controller relaunches uncharged immediately (exempt from pacing).
		testwait.Eventually(t, "controller claim to relaunch uncharged", func() bool {
			return len(r.rt.launchesOf(ctrlToken)) == ctrlLaunchesBefore+1
		})
		if b := r.d.claim(ctrlToken).Budgets; b.LaunchFailures != 0 || b.Deaths != 0 {
			t.Fatalf("controller budgets = %+v, want uncharged", b)
		}
		wantBootedDecisionLog(t, r, ctrlToken, "", "displaced", "relaunched", map[string]any{
			"controller":            true,
			"recoveryPrerequisites": true,
		})

		// Advance clock in pacing intervals so all three paced relaunches (cTask, cMark, cCut) run.
		testwait.Eventually(t, "task, message-marked and cut-off-turn claims to relaunch through pacing", func() bool {
			if len(r.rt.launchesOf(cTask.Token)) == 1 && len(r.rt.launchesOf(cMark.Token)) == 1 && len(r.rt.launchesOf(cCut.Token)) == 1 {
				return true
			}
			r.clock.advance(15 * time.Second)
			return false
		})

		for _, tok := range []claim.Token{cTask.Token, cMark.Token, cCut.Token} {
			op := r.d.claim(tok)
			if op.Budgets.LaunchFailures != 0 || op.Budgets.Deaths != 0 {
				t.Fatalf("%s budgets = %+v, want uncharged relaunch", tok, op.Budgets)
			}
		}

		// Verify cut-off turn's task was taken back (unconfirmed, interrupted, new ID) and NOT lost.
		cutStored := r.claim(cCut.Token)
		if cutStored.Pending == nil || !cutStored.Pending.Interrupted || !cutStored.Pending.ConfirmedAt.IsZero() || cutStored.Pending.ID == "outbox:102" {
			t.Fatalf("cut-off turn %s pending = %+v, want taken back unconfirmed and interrupted", cCut.Token, cutStored.Pending)
		}

		wantBootedDecisionLog(t, r, cTask.Token, issueTask, "displaced", "relaunched", map[string]any{
			"hasTask":               true,
			"messageMarked":         false,
			"waitingSuspension":     false,
			"controller":            false,
			"recoveryPrerequisites": true,
		})
		wantBootedDecisionLog(t, r, cMark.Token, issueMark, "ended_from_outside", "relaunched", map[string]any{
			"hasTask":               false,
			"messageMarked":         true,
			"waitingSuspension":     false,
			"controller":            false,
			"recoveryPrerequisites": true,
		})
		wantBootedDecisionLog(t, r, cCut.Token, issueCut, "displaced", "relaunched", map[string]any{
			"hasTask":               true,
			"messageMarked":         false,
			"waitingSuspension":     false,
			"controller":            false,
			"recoveryPrerequisites": true,
		})
	})

	t.Run("message-during-release-and-after-release-each-wake-the-claim", func(t *testing.T) {
		r := newPauseDaemonRig(t, nil)

		issueRace := r.issue(1)
		issueMark := r.issue(2)
		issueAfter := r.issue(3)

		cRace := r.running(issueRace, claim.RoleImplementer, supervise.StateIdle)
		cMark := r.running(issueMark, claim.RoleImplementer, supervise.StateIdle)
		cAfter := r.running(issueAfter, claim.RoleImplementer, supervise.StateIdle)

		r.seed(r.root(issueRace, phase.Implementing), cRace)
		r.seed(r.root(issueMark, phase.Implementing), cMark)
		r.seed(r.root(issueAfter, phase.Implementing), cAfter)

		// Gate cRace's release transaction where it writes the claim row released: a trigger on
		// claims, for cRace's token alone, names its backend and waits on an advisory lock the test
		// holds. The release reads the row for update before it writes it (store's lockedClaim), so
		// the waiting transaction holds the claim row's lock.
		const gate = "message-during-release"
		for _, statement := range []string{
			fmt.Sprintf(`create function message_during_release_gate() returns trigger language plpgsql as $$
			begin
				if new.token = '%s' and new.state = '%s' and new.suspended_by = '%s' then
					perform set_config('application_name', '%s', true);
					perform pg_advisory_xact_lock(hashtext('%s'));
				end if;
				return new;
			end $$`, strings.ReplaceAll(string(cRace.Token), "'", "''"), supervise.StateSuspended, supervise.SuspendedByReleased, gate, gate),
			`create trigger message_during_release_gate before insert or update on claims
				for each row execute function message_during_release_gate()`,
		} {
			if _, err := r.pool.Exec(r.ctx, statement); err != nil {
				t.Fatalf("gate the release of %s: %v", cRace.Token, err)
			}
		}
		dropGate := dropOnLift(t, fmt.Sprintf("the gate of %s's release", cRace.Token), r, []string{
			`drop trigger if exists message_during_release_gate on claims`,
			`drop function if exists message_during_release_gate()`,
		})
		holding, held, free := make(chan int, 1), make(chan error, 1), make(chan struct{})
		go func() {
			defer close(holding)
			held <- store.Transact(store.ForConcurrentWorker(r.ctx), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, gate); err != nil {
					return err
				}
				var pid int
				if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
					return err
				}
				holding <- pid
				<-free
				return nil
			})
		}()
		openGate := sync.OnceFunc(func() { close(free) })
		t.Cleanup(openGate)
		holder := testwait.Receive(t, "the test's hold of the gate's advisory lock", holding)
		if holder == 0 {
			t.Fatalf("hold the gate's advisory lock: %v", <-held)
		}

		r.boot()

		// 1. A listener's report that comes while cRace's release is made wakes it. The displaced
		// end's decision reads no message mark and releases the claim, and the release's
		// transaction waits at the gate. The report then finds the claim live, and its mark waits on
		// the claim row behind the release. Once the gate opens, the release commits, the mark lands
		// on the released row, and the report reads the claim again after its mark, finds it
		// released and wakes it (workflow's listenerWake). The report's mark reaches the released
		// claim's machine too (MessageMarked), and the two make one launch between them.
		r.rt.Emit(runtime.Observation{Locator: *cRace.Locator, Kind: runtime.Gone, At: r.clock.Now(), Displaced: true})
		var releasing int
		testwait.Eventually(t, "cRace's release transaction to wait at the gate", func() bool {
			return r.pool.QueryRow(r.ctx, `select pid from pg_stat_activity where datname = current_database()
				and application_name = $1 and $2::integer = any(pg_blocking_pids(pid))`, gate, holder).Scan(&releasing) == nil
		})

		wake := intake.ListenerWake{
			Kind:   intake.ListenerWakeRole,
			Role:   string(cRace.Token),
			At:     r.clock.Now().Add(time.Second),
			Report: "wake-during-release",
		}
		applied := make(chan struct{})
		go func() {
			defer close(applied)
			r.applyFact("wake", "wake-during-release", wake)
		}()
		testwait.Eventually(t, "the listener's mark of cRace to wait on the claim row behind the release", func() bool {
			return r.count(`select count(*) from pg_stat_activity where datname = current_database()
				and query like '%update claims set message_mark_at%' and $1::integer = any(pg_blocking_pids(pid))`, releasing) == 1
		})
		openGate()
		if err := testwait.Receive(t, "the test's hold of the gate's advisory lock to end", held); err != nil {
			t.Fatalf("hold the gate's advisory lock: %v", err)
		}
		testwait.Receive(t, "the listener's report of cRace to be applied", applied)
		dropGate()

		wantBootedDecisionLog(t, r, cRace.Token, issueRace, "displaced", "released", map[string]any{
			"hasTask":               false,
			"messageMarked":         false,
			"waitingSuspension":     false,
			"controller":            false,
			"recoveryPrerequisites": true,
			"prerequisiteReason":    "ok",
		})
		r.awaitLaunch(cRace.Token, 1)
		drained := make(chan struct{})
		r.supervisor().drained(cRace.Token, drained)
		testwait.Receive(t, "cRace's machine to decide every event posted to it", drained)
		if got := len(r.rt.launchesOf(cRace.Token)); got != 1 {
			t.Fatalf("cRace launched %d times, want 1: the report's wake and its mark's wake make one launch", got)
		}

		// 2. Direct MessageMarked reaching a released claim wakes it.
		r.rt.Emit(runtime.Observation{Locator: *cMark.Locator, Kind: runtime.Gone, At: r.clock.Now(), Displaced: true})
		r.awaitState(cMark.Token, supervise.StateSuspended, "cMark released without work")
		if len(r.rt.launchesOf(cMark.Token)) != 0 {
			t.Fatalf("cMark launched before message mark")
		}
		r.handle(cMark.Token, supervise.MessageMarked{Claim: cMark.Token, At: r.clock.Now().Add(2 * time.Second)})
		testwait.Eventually(t, "released cMark to launch on MessageMarked", func() bool {
			if len(r.rt.launchesOf(cMark.Token)) == 1 {
				return true
			}
			r.clock.advance(15 * time.Second)
			return false
		})

		// 3. Listener report arriving after cAfter was released wakes it.
		r.rt.Emit(runtime.Observation{Locator: *cAfter.Locator, Kind: runtime.Gone, At: r.clock.Now(), EndReading: runtime.PodEndNotOurs})
		r.awaitState(cAfter.Token, supervise.StateSuspended, "cAfter released without work")
		r.applyFact("wake", "wake-after-release", intake.ListenerWake{
			Kind:    intake.ListenerWakeAgent,
			Session: cAfter.Session,
			At:      r.clock.Now().Add(3 * time.Second),
			Report:  "wake-after-release",
		})
		testwait.Eventually(t, "released cAfter to launch on listener wake report", func() bool {
			if len(r.rt.launchesOf(cAfter.Token)) == 1 {
				return true
			}
			r.clock.advance(15 * time.Second)
			return false
		})
	})

	t.Run("notice-and-phase-start-each-wake-a-claim-released-after-its-pod-ended-from-outside", func(t *testing.T) {
		r := newPauseDaemonRig(t, nil)
		r.o.orphanSweep = 100 * time.Millisecond

		issueNotice := r.issue(1)
		issueStart := r.issue(2)
		cArch := r.running(issueNotice, claim.RoleArchitect, supervise.StateIdle)
		cImpl := r.running(issueStart, claim.RoleImplementer, supervise.StateIdle)
		r.seed(r.root(issueNotice, phase.Implementing), cArch)
		r.seed(r.root(issueStart, phase.Implementing), cImpl)
		r.rt.ScriptIssuePod(issueNotice, "pod-"+strings.ToLower(issueNotice))
		r.rt.ScriptIssuePod(issueStart, "pod-"+strings.ToLower(issueStart))
		r.boot()

		// Both pods end from outside, and each claim, holding no work, is released.
		for _, c := range []supervise.Claim{cArch, cImpl} {
			r.rt.ScriptPodGone(c.Token, true)
			r.rt.Emit(runtime.Observation{
				Locator:    *c.Locator,
				Kind:       runtime.Gone,
				At:         r.clock.Now(),
				EndReading: runtime.PodEndNotOurs,
				Detail:     "cluster evicted pod from outside",
			})
		}
		for _, c := range []supervise.Claim{cArch, cImpl} {
			got := r.awaitState(c.Token, supervise.StateSuspended, "claim with no work released")
			if got.SuspendedBy != supervise.SuspendedByReleased || got.Locator != nil || len(r.rt.launchesOf(c.Token)) != 0 {
				t.Fatalf("%s after its pod ended = %s by %s with locator %+v and %d launches, want released with no locator and no launch",
					c.Token, got.State, got.SuspendedBy, got.Locator, len(r.rt.launchesOf(c.Token)))
			}
		}
		r.awaitFullSweep()
		for _, c := range []supervise.Claim{cArch, cImpl} {
			if got := len(r.rt.launchesOf(c.Token)); got != 0 {
				t.Fatalf("%s launched %d times before any notice or start, want 0", c.Token, got)
			}
		}

		// 1. A notice for the released architect wakes it. The row's first attempt wakes the
		// architect before it publishes (deliverNotice's wakeForDelivery), and the publish is
		// refused while no session holds the role, so the row stays and its attempts rise only
		// after the wake: once they do, the architect is no longer released.
		notice := r.enqueue(issueNotice, record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"})
		noticeAttempts := heldRowAttempts(t, r, notice)
		testwait.Eventually(t, "the first attempt of the architect's notice row", func() bool {
			return noticeAttempts() != 0
		})
		if c := r.claim(cArch.Token); c.Released() {
			t.Fatalf("%s after the first attempt of notice row %d is %s by %s, want woken: a notice of a claim released with no work wakes it",
				cArch.Token, notice, c.State, c.SuspendedBy)
		}
		r.awaitLaunch(cArch.Token, 1)
		r.advance(time.Minute)
		drained := make(chan struct{})
		r.supervisor().drained(cArch.Token, drained)
		testwait.Receive(t, "the architect's machine to decide every event posted to it", drained)
		if got := len(r.rt.launchesOf(cArch.Token)); got != 1 {
			t.Fatalf("%s launched %d times for notice row %d, want 1", cArch.Token, got, notice)
		}

		// 2. A start of the released implementer's phase wakes it. The start row runs the
		// claim's resume before the row ends (outbox's supervise), so once the row has left the
		// outbox the implementer is no longer released.
		rec := r.recordOf(issueStart)
		if rec == nil {
			t.Fatalf("no record of %s", issueStart)
		}
		start := r.enqueue(issueStart, record.SuperviseRequest{Op: "start", Tree: issueStart, Role: claim.RoleImplementer,
			Task: "Start the implementing phase.", Generation: rec.GenerationOf("start", claim.RoleImplementer)})
		testwait.Eventually(t, "the implementer's start row to leave the outbox", func() bool {
			_, queued := r.outboxRows(issueStart)[start]
			return !queued
		})
		if c := r.claim(cImpl.Token); c.Released() {
			t.Fatalf("%s after start row %d ran is %s by %s, want woken: a phase start of a claim released with no work wakes it",
				cImpl.Token, start, c.State, c.SuspendedBy)
		}
		r.awaitLaunch(cImpl.Token, 1)
		r.advance(time.Minute)
		drained = make(chan struct{})
		r.supervisor().drained(cImpl.Token, drained)
		testwait.Receive(t, "the implementer's machine to decide every event posted to it", drained)
		if got := len(r.rt.launchesOf(cImpl.Token)); got != 1 {
			t.Fatalf("%s launched %d times for start row %d, want 1", cImpl.Token, got, start)
		}
	})

	t.Run("restart-replay-releases-no-work-outside-end-and-keeps-work-and-faulted-deaths", func(t *testing.T) {
		r := newPauseDaemonRig(t, nil)

		issueNoWork := r.issue(1)
		issueWork := r.issue(2)
		issueDied := r.issue(3)

		cNoWork := r.running(issueNoWork, claim.RoleImplementer, supervise.StateIdle)
		cNoWork.DeathCharged = true
		cNoWork.EndedWork = supervise.EndedWork{
			At:          r.clock.Now().Add(-time.Minute),
			Cause:       "its pod was ended from outside it",
			FromOutside: true,
			Generation:  1,
			Told:        true,
		}

		cWork := r.running(issueWork, claim.RoleImplementer, supervise.StateIdle)
		cWork.DeathCharged = true
		cWork.EndedWork = supervise.EndedWork{
			At:          r.clock.Now().Add(-time.Minute),
			Cause:       "its pod was ended from outside it",
			FromOutside: true,
			Generation:  1,
			Told:        true,
		}
		cWork.Pending = &supervise.Delivery{ID: "outbox:201", Task: "resume after restart", Phase: phase.Implementing, Generation: 1}

		// Faulted process death with no task must still relaunch as before (non-goal).
		cDied := r.running(issueDied, claim.RoleImplementer, supervise.StateIdle)
		cDied.DeathCharged = true
		cDied.LastDeathCause = "gone: exited with status 1"
		cDied.EndedWork = supervise.EndedWork{
			At:         r.clock.Now().Add(-time.Minute),
			Cause:      "the process died",
			Died:       true,
			Generation: 1,
			Told:       true,
		}

		r.seed(r.root(issueNoWork, phase.Implementing), cNoWork)
		r.seed(r.root(issueWork, phase.Implementing), cWork)
		r.seed(r.root(issueDied, phase.Implementing), cDied)

		// Boot without emitting any runtime observation: boot's RecordedDeath replay decides all three.
		r.boot()

		r.awaitState(cNoWork.Token, supervise.StateSuspended, "boot replay releases recorded outside end with no work")
		if op := r.d.claim(cNoWork.Token); op.SuspendedBy != string(supervise.SuspendedByReleased) || op.Locator != nil {
			t.Fatalf("replayed no-work claim %s = state:%q suspendedBy:%q locator:%+v, want suspended/released/nil",
				cNoWork.Token, op.State, op.SuspendedBy, op.Locator)
		}
		if launched := len(r.rt.launchesOf(cNoWork.Token)); launched != 0 {
			t.Fatalf("replayed no-work claim %s launched %d times, want 0", cNoWork.Token, launched)
		}
		if n := r.count(`select count(*) from pod_wake_backstops where project = $1 and issue = $2 and role = $3 and not fired`,
			r.project, issueNoWork, string(claim.RoleImplementer)); n != 1 {
			t.Fatalf("replayed open worker backstop count = %d, want 1", n)
		}
		wantBootedDecisionLog(t, r, cNoWork.Token, issueNoWork, "recorded_end_from_outside", "released", map[string]any{
			"hasTask":               false,
			"messageMarked":         false,
			"waitingSuspension":     false,
			"controller":            false,
			"recoveryPrerequisites": true,
			"prerequisiteReason":    "ok",
		})

		testwait.Eventually(t, "replayed work and faulted-death claims to launch", func() bool {
			if len(r.rt.launchesOf(cWork.Token)) == 1 && len(r.rt.launchesOf(cDied.Token)) == 1 {
				return true
			}
			r.clock.advance(15 * time.Second)
			return false
		})
		wantBootedDecisionLog(t, r, cWork.Token, issueWork, "recorded_end_from_outside", "relaunched", map[string]any{
			"hasTask":               true,
			"recoveryPrerequisites": true,
		})
		if launched := len(r.rt.launchesOf(cNoWork.Token)); launched != 0 {
			t.Fatalf("replayed no-work claim %s launched %d times after clock advance, want 0", cNoWork.Token, launched)
		}
	})

	t.Run("idle-release-off-capability-absent-and-freshness-expired-relaunch-uncharged", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			idleOff    bool
			dropReport bool
			stale      bool
			wantReason string
		}{
			{name: "idle-release-off", idleOff: true, wantReason: "idle_release_off"},
			{name: "listener-wake-capability-absent", dropReport: true, wantReason: "listener_wake_capability_absent"},
			{name: "listener-freshness-expired", stale: true, wantReason: "listener_freshness_expired"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var tune func(*config.Config)
				if tc.idleOff {
					tune = func(cfg *config.Config) {
						cfg.Runtime.Kubernetes.IdleRelease.IdleMinutes = 0
					}
				}
				r := newPauseDaemonRig(t, tune)
				issue := r.issue(1)
				c := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
				r.seed(r.root(issue, phase.Implementing), c)
				r.boot()

				switch {
				case tc.dropReport:
					if _, err := r.pool.Exec(r.ctx, `delete from listener_reports where project = $1`, r.project); err != nil {
						t.Fatalf("delete listener_reports: %v", err)
					}
				case tc.stale:
					expired := r.clock.Now().UTC().Add(-listenerReadyWindow - time.Minute)
					if _, err := r.pool.Exec(r.ctx, `update listener_reports set ready_at = $2 where project = $1`, r.project, expired); err != nil {
						t.Fatalf("age listener_reports: %v", err)
					}
				}

				r.rt.Emit(runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: r.clock.Now(), Displaced: true})

				// Advance clock without calling r.reportListener() so missing/stale listener state stays intact.
				testwait.Eventually(t, "claim to relaunch uncharged when prerequisites fail", func() bool {
					if len(r.rt.launchesOf(c.Token)) == 1 {
						return true
					}
					r.clock.advance(15 * time.Second)
					return false
				})
				if b := r.d.claim(c.Token).Budgets; b.LaunchFailures != 0 || b.Deaths != 0 {
					t.Fatalf("%s budgets = %+v, want uncharged relaunch", c.Token, b)
				}
				wantBootedDecisionLog(t, r, c.Token, issue, "displaced", "relaunched", map[string]any{
					"hasTask":               false,
					"messageMarked":         false,
					"waitingSuspension":     false,
					"controller":            false,
					"recoveryPrerequisites": false,
					"prerequisiteReason":    tc.wantReason,
				})
			})
		}
	})
}

func rawRouteJSON(t *testing.T, r *pauseDaemonRig, path string) map[string]any {
	t.Helper()
	status, body := r.d.request(http.MethodGet, path, nil, false)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d; body %s", path, status, body)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode GET %s: %v", path, err)
	}
	return out
}

func wantIssueClaimInStateAndRecord(t *testing.T, stateBody map[string]any, issue string, record1, record2 map[string]any, issue1 string, role claim.Role, wantState string, wantLocator bool) {
	t.Helper()
	issues, _ := stateBody["issues"].(map[string]any)
	stateIssue, _ := issues[issue].(map[string]any)
	rec := record2
	if issue == issue1 {
		rec = record1
	}
	for label, doc := range map[string]map[string]any{"GET /legion/v1/state": stateIssue, "GET /legion/v1/issues/" + issue + "/record": rec} {
		var cv map[string]any
		if role == claim.RoleArchitect {
			cv, _ = doc["architect"].(map[string]any)
		} else {
			workers, _ := doc["workers"].(map[string]any)
			pv, _ := workers[string(role)].(map[string]any)
			cv, _ = pv["claim"].(map[string]any)
		}
		if cv == nil {
			t.Fatalf("%s missing claim %s/%s: %+v", label, issue, role, doc)
		}
		if gotState, _ := cv["state"].(string); gotState != wantState {
			t.Fatalf("%s claim %s/%s state = %q, want %q", label, issue, role, gotState, wantState)
		}
		_, hasLocator := cv["locator"]
		if hasLocator != wantLocator {
			t.Fatalf("%s claim %s/%s has locator = %t (%v), want %t", label, issue, role, hasLocator, cv["locator"], wantLocator)
		}
	}
}

func wantBootedDecisionLog(t *testing.T, r *pauseDaemonRig, token claim.Token, issue, wantEnd, wantDecision string, wantAttrs map[string]any) {
	t.Helper()
	var lines []map[string]any
	testwait.Eventually(t, fmt.Sprintf("decision log line for %s", token), func() bool {
		lines = r.linesOf(unchargedDecisionLogMsg, token)
		return len(lines) >= 1
	})
	if len(lines) != 1 {
		t.Fatalf("%s logged %d decision lines, want exactly 1: %+v", token, len(lines), lines)
	}
	entry := lines[0]
	for _, key := range []string{
		"claim", "issue", "end", "hasTask", "messageMarked", "waitingSuspension",
		"waitingSuspensionBy", "controller", "recoveryPrerequisites", "prerequisiteReason", "decision",
	} {
		if _, ok := entry[key]; !ok {
			t.Errorf("decision log for %s missing required key %q: %+v", token, key, entry)
		}
	}
	checks := map[string]any{
		"claim":    string(token),
		"issue":    issue,
		"end":      wantEnd,
		"decision": wantDecision,
	}
	for k, v := range wantAttrs {
		checks[k] = v
	}
	for k, want := range checks {
		if got := entry[k]; got != want {
			t.Errorf("decision log for %s key %q = %#v, want %#v (entry %+v)", token, k, got, want, entry)
		}
	}
}
