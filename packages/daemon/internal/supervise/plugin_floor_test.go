package supervise

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	floorContract = 30
	olderContract = floorContract - 1
	markedTask    = "work that needs the newer plugin"
)

func floorHarness(t *testing.T) *harness {
	t.Helper()
	h := updateHarness(t, olderContract)
	h.reach(StateReady)
	h.deps.PluginContract = floorContract
	h.m.deps.PluginContract = floorContract
	return h
}

func TestAMarkedTaskGoesToASessionAtOrAboveItsFloor(t *testing.T) {
	t.Parallel()
	for _, floor := range []int{floorContract, olderContract} {
		h := updateHarness(t, floorContract)
		h.reach(StateReady)

		h.must(RequestDeliver{Claim: h.token, Task: markedTask, MinPluginContract: floor})

		sent := h.wantPrompts(1)
		if sent[0].Message != markedTask {
			t.Fatalf("floor %d: the session at contract %d was sent %q, want the task", floor, floorContract, sent[0].Message)
		}
		h.wantCalls("Resume", 0)
	}
}

func TestAMarkedTaskIsNeverSentToAnOlderPluginNoRelaunchCanMove(t *testing.T) {
	t.Parallel()
	for name, unmovable := range map[string]func(*harness){
		"its launch installs no plugin": func(h *harness) {
			h.m.deps.PluginRelaunchable = true
			h.m.deps.NoPluginInstall = func(Claim) bool { return true }
		},
		"the daemon knows no plugin to relaunch onto": func(h *harness) {
			h.m.deps.PluginRelaunchable = false
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := floorHarness(t)
			unmovable(h)

			h.must(RequestDeliver{Claim: h.token, Task: markedTask, MinPluginContract: floorContract})

			h.wantPrompts(0)
			h.wantState(StateReady)
			h.wantCalls("Resume", 0)
			if p := h.pending(); p.Task != markedTask || p.MinPluginContract != floorContract || !p.ConfirmedAt.IsZero() {
				t.Fatalf("the held task is %+v, want %q owed unconfirmed at floor %d", p, markedTask, floorContract)
			}
			if !strings.Contains(h.logs.String(), "the pending task needs a newer plugin than this session registered") {
				t.Fatalf("no line says why the task waits; the log:\n%s", h.logs.String())
			}

			plain := floorHarness(t)
			unmovable(plain)
			plain.must(RequestDeliver{Claim: plain.token, Task: "ordinary work"})
			if sent := plain.wantPrompts(1); sent[0].Message != "ordinary work" {
				t.Fatalf("the unmarked task was sent as %q", sent[0].Message)
			}
		})
	}
}

func TestAFlooredTaskReadsTheClaimsInstallOncePerDelivery(t *testing.T) {
	t.Parallel()
	h := floorHarness(t)
	var reads atomic.Int32
	h.m.deps.PluginRelaunchable = true
	h.m.deps.NoPluginInstall = func(Claim) bool {
		reads.Add(1)
		return true
	}

	h.must(RequestDeliver{Claim: h.token, Task: markedTask, MinPluginContract: floorContract, ID: "outbox:1"})
	for range 2 {
		if err := h.handle(RequestDeliver{Claim: h.token, Task: "later work", ID: "outbox:2"}); !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("a later task was answered %v, want it refused behind the held one", err)
		}
	}

	h.wantPrompts(0)
	if p := h.pending(); p.ID != "outbox:1" || p.MinPluginContract != floorContract {
		t.Fatalf("the claim holds %+v, want the marked task held with its floor", p)
	}
	if got := reads.Load(); got != 1 {
		t.Errorf("three sends of one floored task read the claim's install %d times, want once", got)
	}
	if got := strings.Count(h.logs.String(), "the pending task needs a newer plugin than this session registered"); got != 1 {
		t.Fatalf("the log says %d times why the task waits, want once; the log:\n%s", got, h.logs.String())
	}
}

func TestAMarkedTaskToAnOlderPluginGoesWithTheRelaunchThatMovesIt(t *testing.T) {
	t.Parallel()
	h := floorHarness(t)
	h.m.deps.PluginRelaunchable = true

	h.must(RequestDeliver{Claim: h.token, Task: markedTask, MinPluginContract: floorContract})
	before := len(h.wantPrompts(0))
	h.wantCalls("Resume", 1)
	if lines := h.logs.lines(staleRelaunchLine, "trigger=task"); len(lines) != 1 {
		t.Fatalf("relaunch lines = %q, want one, raised by the task's delivery", lines)
	}
	h.relaunched()

	prompts := h.conn.Prompts()
	if len(prompts) != before+1 || !strings.HasSuffix(prompts[len(prompts)-1].Message, markedTask) {
		t.Fatalf("the relaunched session was sent %+v, want one prompt carrying the marked task", prompts[before:])
	}
	if c := h.claim(); c.PluginContract != floorContract || c.Pending == nil || c.Pending.MinPluginContract != floorContract {
		t.Fatalf("after the relaunch the claim is at contract %d holding %+v, want contract %d holding the marked task",
			c.PluginContract, c.Pending, floorContract)
	}
}

func TestARegistrationBelowAHeldTasksFloorIsAcceptedAndTheTaskStaysHeld(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, floorContract)
	h.deps.NoPluginInstall = func(Claim) bool { return true }
	h.m.deps.NoPluginInstall = h.deps.NoPluginInstall
	h.m.deps.PluginRelaunchable = true
	task := RequestDeliver{Claim: h.token, Task: markedTask, MinPluginContract: floorContract, Row: 7}
	if err := h.m.StartedBy(h.ctx, task.Row, &task); err != nil {
		t.Fatal(err)
	}
	h.must(RequestSpawn{Claim: h.token})
	h.wantState(StateLaunching)
	h.must(task)
	if p := h.pending(); p.Task != markedTask || p.MinPluginContract != floorContract {
		t.Fatalf("while the agent starts the claim holds %+v, want the marked task with its floor", p)
	}
	h.connect()

	if err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: olderContract}); err != nil {
		t.Fatalf("the registration below the held task's floor answered %v, want it taken", err)
	}
	h.ready()

	h.wantState(StateReady)
	c := h.claim()
	if c.FailureCause != "" || c.PluginContract != olderContract {
		t.Fatalf("after the ready the claim is cause %q at contract %d, want no failure at contract %d", c.FailureCause, c.PluginContract, olderContract)
	}
	if p := h.pending(); p.Task != markedTask || p.MinPluginContract != floorContract || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the ready the claim holds %+v, want the marked task still held with its floor", p)
	}
	h.wantPrompts(0)
}
