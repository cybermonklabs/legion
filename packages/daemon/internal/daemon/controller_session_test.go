package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const controllerSessionFile = "/sessions/controller.jsonl"

const (
	agedOutLine = "supervise: the controller's session is older than controller_session_max_age_hours; this relaunch starts a fresh session in its place"
	unagedLine  = "supervise: the controller's session id is no UUIDv7, so controller_session_max_age_hours cannot read its age and its relaunches resume it"
)

func sessionAged(now time.Time, age time.Duration) string {
	ms := now.Add(-age).UnixMilli()
	return fmt.Sprintf("%08x-%04x-7abc-8def-0123456789ab", ms>>16, ms&0xffff)
}

func keptController(t *testing.T, c supervise.Claim) (*controllerKeeper, *supervisor, *fake.Runtime, *syncBuffer) {
	t.Helper()
	return keptControllerAged(t, c, 72*time.Hour)
}

func keptControllerAged(t *testing.T, c supervise.Claim, maxAge time.Duration) (*controllerKeeper, *supervisor, *fake.Runtime, *syncBuffer) {
	t.Helper()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	sup.deps.Log = log
	sup.deps.ControllerSessionMaxAge = maxAge
	token := claim.ControllerToken("legion")
	c.Token, c.Project, c.Role, c.Generation = token, "legion", claim.RoleController, 1
	c.SessionFile = controllerSessionFile
	if c.State != supervise.StateFailed && c.State != supervise.StateQueued {
		c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "31999:999999",
			Tmux: &runtime.TmuxLocator{Window: "@99", Pane: "%99"}}
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if _, _, err := createPinnedForTest(t, sup, context.Background(), c); err != nil {
		t.Fatalf("create the controller's claim: %v", err)
	}
	k := newControllerKeeper(context.Background(), sup, "legion", time.Minute, log)
	return k, sup, rt, logs
}

func controllerOf(t *testing.T, sup *supervisor) supervise.Claim {
	t.Helper()
	m, ok := sup.Machine(claim.ControllerToken("legion"))
	if !ok {
		t.Fatal("the supervisor holds no controller machine")
	}
	return m.Claim()
}

func controllerDies(t *testing.T, sup *supervisor, displaced bool) {
	t.Helper()
	m, _ := sup.Machine(claim.ControllerToken("legion"))
	c := m.Claim()
	if err := m.Handle(context.Background(), supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *c.Locator, Kind: runtime.Gone, At: time.Now(), Displaced: displaced}}); err != nil {
		t.Fatalf("report the controller's process gone: %v", err)
	}
}

func keepOnce(t *testing.T, k *controllerKeeper) {
	t.Helper()
	if err := k.keep(); err != nil {
		t.Fatalf("keep: %v", err)
	}
}

func wantUntouched(t *testing.T, sup *supervisor, rt *fake.Runtime, state supervise.ClaimState, session string) {
	t.Helper()
	for _, method := range []string{"Stop", "Spawn", "Resume"} {
		if calls := rt.CallsOf(method); len(calls) != 0 {
			t.Fatalf("the runtime was asked %d times to %s, want never", len(calls), method)
		}
	}
	if c := controllerOf(t, sup); c.State != state || c.Session != session {
		t.Fatalf("the controller is %s on %q, want %s on %q kept", c.State, c.Session, state, session)
	}
}

func wantFreshFor(t *testing.T, sup *supervisor, rt *fake.Runtime, logs *syncBuffer, old string) {
	t.Helper()
	if resumes, spawns := rt.CallsOf("Resume"), rt.CallsOf("Spawn"); len(resumes) != 0 || len(spawns) != 1 || spawns[0].Spec.ResumeSessionFile != "" {
		t.Fatalf("the relaunch started %d resumes and %d spawns (%+v), want one fresh spawn", len(resumes), len(spawns), spawns)
	}
	c := controllerOf(t, sup)
	if c.Session != "" || c.Abandoned.Session != old || !strings.Contains(c.Abandoned.Why, "older than controller_session_max_age_hours") {
		t.Fatalf("the controller records %q and abandoned %+v, want %s left behind for its age", c.Session, c.Abandoned, old)
	}
	lines := linesOf(t, logs, agedOutLine)
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["session"] != old || lines[0]["requirement"] != "R3" {
		t.Fatalf("the R3 lines are %+v, want one at Warn naming %s", lines, old)
	}
}

func wantResumed(t *testing.T, rt *fake.Runtime, logs *syncBuffer) {
	t.Helper()
	if resumes, spawns := rt.CallsOf("Resume"), rt.CallsOf("Spawn"); len(resumes) != 1 || len(spawns) != 0 || resumes[0].Spec.ResumeSessionFile != controllerSessionFile {
		t.Fatalf("the relaunch started %d resumes and %d spawns, want the one resume of %s", len(resumes), len(spawns), controllerSessionFile)
	}
	if lines := linesOf(t, logs, agedOutLine); len(lines) != 0 {
		t.Fatalf("the relaunch wrote %d R3 lines for a session it kept, want none", len(lines))
	}
}

func linesOf(t *testing.T, logs *syncBuffer, msg string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range strings.Split(logs.String(), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode the log line %s: %v", line, err)
		}
		if record["msg"] == msg {
			lines = append(lines, record)
		}
	}
	return lines
}

func TestTheKeeperEndsNoControllerTurnForItsLength(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, open := range []time.Duration{91 * time.Minute, 10 * time.Hour} {
		t.Run(open.String(), func(t *testing.T) {
			start := now.Add(-open)
			k, sup, rt, _ := keptController(t, supervise.Claim{State: supervise.StateWorking, Session: "ses_controller",
				LastTurnStart: start, LastTurnEnd: start.Add(-time.Minute), SessionRun: supervise.SessionRun{TurnFinished: true},
				Step: supervise.StepRecord{At: start, TurnStartedAt: start, Tool: "bash", CallID: "toolu_1"}})
			keepOnce(t, k)
			keepOnce(t, k)
			wantUntouched(t, sup, rt, supervise.StateWorking, "ses_controller")
			c := controllerOf(t, sup)
			if _, inTurn := c.OpenTurn(); c.SessionRun.Ends != 0 || !inTurn {
				t.Fatalf("the controller's run is %+v with its turn open %t, want no end counted and the turn still open", c.SessionRun, inTurn)
			}
		})
	}
}

func TestAnOldControllerSessionIsReplacedAtADaemonDrivenRelaunch(t *testing.T) {
	t.Parallel()
	now := time.Now()
	idle := func(session string) supervise.Claim {
		return supervise.Claim{State: supervise.StateIdle, Session: session, LastTurnStart: now.Add(-2 * time.Hour),
			LastTurnEnd: now.Add(-time.Hour), SessionRun: supervise.SessionRun{TurnFinished: true}}
	}

	for _, death := range []struct {
		name      string
		displaced bool
	}{{"a death", false}, {"a pod update's displacement", true}} {
		t.Run("a: "+death.name+" of a controller with a session 73 hours old relaunches it in a fresh session", func(t *testing.T) {
			old := sessionAged(now, 73*time.Hour)
			_, sup, rt, logs := keptController(t, idle(old))
			controllerDies(t, sup, death.displaced)
			wantFreshFor(t, sup, rt, logs, old)
		})
	}

	t.Run("a: the keeper's retry of a failed controller with a session 73 hours old relaunches it in a fresh session", func(t *testing.T) {
		old := sessionAged(now, 73*time.Hour)
		k, sup, rt, logs := keptController(t, supervise.Claim{State: supervise.StateFailed, Session: old})
		start := time.Now()
		k.now = func() time.Time { return start }
		keepOnce(t, k)
		k.now = func() time.Time { return start.Add(61 * time.Second) }
		keepOnce(t, k)
		wantFreshFor(t, sup, rt, logs, old)
	})

	for _, state := range []supervise.ClaimState{supervise.StateReady, supervise.StateWorking, supervise.StateIdle} {
		t.Run("b: a live "+string(state)+" controller with a session 73 hours old is not stopped by the keeper", func(t *testing.T) {
			old := sessionAged(now, 73*time.Hour)
			c := idle(old)
			c.State = state
			if state == supervise.StateWorking {
				c.LastTurnStart, c.LastTurnEnd = now.Add(-time.Minute), now.Add(-2*time.Minute)
			}
			k, sup, rt, logs := keptController(t, c)
			keepOnce(t, k)
			keepOnce(t, k)
			wantUntouched(t, sup, rt, state, old)
			if lines := linesOf(t, logs, agedOutLine); len(lines) != 0 {
				t.Fatalf("the keeper's looks wrote %d R3 lines, want none", len(lines))
			}
		})
	}

	t.Run("d: a death of a controller with a session 71 hours old resumes it", func(t *testing.T) {
		young := sessionAged(now, 71*time.Hour)
		_, sup, rt, logs := keptController(t, idle(young))
		controllerDies(t, sup, false)
		wantResumed(t, rt, logs)
	})

	t.Run("e: with controller_session_max_age_hours 0 a death of a controller with a session 30 days old resumes it", func(t *testing.T) {
		old := sessionAged(now, 30*24*time.Hour)
		_, sup, rt, logs := keptControllerAged(t, idle(old), 0)
		controllerDies(t, sup, false)
		wantResumed(t, rt, logs)
	})

	t.Run("a death of a controller whose session id is no UUIDv7 resumes it, and one Warn line says the rule cannot read its age", func(t *testing.T) {
		_, sup, rt, logs := keptController(t, idle("ses_controller"))
		controllerDies(t, sup, false)
		wantResumed(t, rt, logs)
		lines := linesOf(t, logs, unagedLine)
		if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["session"] != "ses_controller" {
			t.Fatalf("the lines for an id the rule reads no age off are %+v, want one at Warn", lines)
		}
	})
}

func storedDelivery(sup *supervisor) (supervise.Delivery, bool) {
	store := sup.deps.Store.(*outboxClaimStore)
	store.mu.Lock()
	defer store.mu.Unlock()
	d, ok := store.deliveries[claim.ControllerToken("legion")]
	return d, ok
}

func TestAnAgedControllerSessionReplacementIsLogged(t *testing.T) {
	t.Parallel()
	now := time.Now()
	old := sessionAged(now, 73*time.Hour)
	k, sup, _, logs := keptController(t, supervise.Claim{State: supervise.StateIdle, Session: old,
		LastTurnStart: now.Add(-2 * time.Hour), LastTurnEnd: now.Add(-time.Hour), SessionRun: supervise.SessionRun{TurnFinished: true}})
	controllerDies(t, sup, false)

	replaced := linesOf(t, logs, agedOutLine)
	if len(replaced) != 1 || replaced[0]["level"] != "WARN" {
		t.Fatalf("the replacement lines are %+v, want one at Warn", replaced)
	}
	for key, want := range map[string]string{"claim": string(claim.ControllerToken("legion")), "session": old, "requirement": "R3"} {
		if got := replaced[0][key]; got != want {
			t.Errorf("the replacement line's %s is %v, want %s", key, got, want)
		}
	}
	reason, _ := replaced[0]["reason"].(string)
	if !strings.Contains(reason, "older than controller_session_max_age_hours (72h0m0s)") {
		t.Errorf("the replacement line's reason is %q, want it to name the age bound", reason)
	}

	m, _ := sup.Machine(claim.ControllerToken("legion"))
	token := m.Claim().Token
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	fresh := sessionAged(now, 0)
	generation := m.Claim().Generation
	handleAll(t, m,
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: fresh, SessionFile: "/sessions/fresh.jsonl",
			CapabilityHash: []byte("capability"), PluginContract: sup.deps.PluginContract},
		supervise.RequestReady{Claim: token, Generation: generation, Session: fresh})
	ready := linesOf(t, logs, "supervise: the controller's fresh session is ready in place of the session it replaced")
	if len(ready) != 1 || ready[0]["oldSession"] != old || ready[0]["newSession"] != fresh || ready[0]["claim"] != string(token) {
		t.Fatalf("the fresh session's ready lines are %+v, want one naming %s and %s", ready, old, fresh)
	}
	claimReadyHook(k, nil)(m.Claim())
	testwait.Returns(t, "the controller's machine's decisions in flight to end", m.Wait)
	if got := conn.Prompts(); len(got) != 0 {
		t.Fatalf("the fresh controller received %v before an operator gave it a task", got)
	}
	const task = "Report the release blockers."
	handleAll(t, m, supervise.RequestDeliver{Claim: token, Task: task})
	testwait.Returns(t, "the controller's operator task to reach the connection", m.Wait)
	if got := conn.Prompts(); len(got) != 1 || got[0].Message != task {
		t.Fatalf("the fresh controller received %v, want the operator's task alone: %q", got, task)
	}
}

func TestAControllerSessionIsReplacedAfterTwoLaunchesEndBeforeAFinishedTurn(t *testing.T) {
	t.Parallel()
	t.Run("f: a fresh session that never finished a turn is not replaced, and the launch held past its launch failures resumes it", func(t *testing.T) {
		k, sup, rt, logs := keptController(t, supervise.Claim{State: supervise.StateReady, Session: "ses_fresh",
			Abandoned: supervise.AbandonedSession{Session: "ses_old", Why: "its launches ended before it finished a turn", At: time.Now().Add(-time.Hour), Told: true}})
		m, _ := sup.Machine(claim.ControllerToken("legion"))
		dies := func() { controllerDies(t, sup, false) }
		dies()
		dies()
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
		if c := m.Claim(); c.State != supervise.StateExhausted || c.Session != "ses_fresh" {
			t.Fatalf("the controller is %s on %q after two ends, want exhausted on ses_fresh kept", c.State, c.Session)
=======
		held := m.View().WakeWaiting
		if c := m.Claim(); c.State != supervise.StateLaunching || c.Locator != nil || c.Failure != "" || c.Session != "ses_fresh" ||
			held == nil || held.Kind != supervise.WakeLaunchHeld {
			t.Fatalf("the controller is %s over %+v with failure %q on %q and the wake %+v after two ends, want its launch held on ses_fresh kept: "+
				"its launch failures ran out, and the controller never ends on a failure budget", c.State, c.Locator, c.Failure, c.Session, held)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
		}
		lines := linesOf(t, logs, "supervise: the controller's session ended two launches in a row and has never finished a turn, so it is not replaced: its next launch resumes it")
		if len(lines) != 1 || lines[0]["level"] != "ERROR" {
			t.Fatalf("the lines that say the session is not replaced are %+v, want one at Error", lines)
		}
		if lines[0]["session"] != "ses_fresh" || lines[0]["oldSession"] != "ses_old" {
			t.Errorf("the Error line names session %v and oldSession %v; want ses_fresh and ses_old", lines[0]["session"], lines[0]["oldSession"])
		}
		resumes := len(rt.CallsOf("Resume"))

		start := time.Now()
		k.now = func() time.Time { return start }
		keepOnce(t, k)
		k.now = func() time.Time { return start.Add(61 * time.Second) }
		keepOnce(t, k)
		if got := len(rt.CallsOf("Resume")); got != resumes {
			t.Fatalf("the keeper relaunched the held controller %d times, want none: it retries only a failed controller", got-resumes)
		}
		sup.deps.Clock.(*hourClock).passTheHold(held.At)
		testwait.Eventually(t, "the held controller to be launched again after the hour", func() bool {
			return len(rt.CallsOf("Resume")) == resumes+1
		})
		testwait.Returns(t, "the controller's machine's decisions in flight to end", m.Wait)

		got := rt.CallsOf("Resume")
		if len(got) != resumes+1 || len(rt.CallsOf("Spawn")) != 0 || got[len(got)-1].Spec.ResumeSessionFile != controllerSessionFile {
			t.Fatalf("after the hour the hold started %d resumes and %d spawns, want one resume of the same session", len(got)-resumes, len(rt.CallsOf("Spawn")))
		}
		if lines := linesOf(t, logs, "controller: retrying the daemon's controller"); len(lines) != 0 {
			t.Fatalf("the keeper's retry lines are %+v, want none: the hold launched the controller", lines)
		}
	})
}
