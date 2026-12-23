package supervise

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

// A task can need a plugin newer than some sessions run: the task carries the contract it needs
// (Delivery.MinPluginContract), and the daemon never sends it to a session whose registered plugin
// is below that floor. These tests drive one machine over the fake runtime and connection.

const (
	floorContract = 30
	olderContract = floorContract - 1
	markedTask    = "work that needs the newer plugin"
)

// floorHarness is a ready claim whose session registered olderContract with a daemon of that same
// contract, after which the daemon moved to floorContract: the session the daemon adopted at the
// boot of a newer release.
func floorHarness(t *testing.T) *harness {
	t.Helper()
	h := updateHarness(t, olderContract)
	h.reach(StateReady)
	// The harness's own deps are what its later registrations declare (register), so both move.
	h.deps.PluginContract = floorContract
	h.m.deps.PluginContract = floorContract
	return h
}

// A session registered at or above the task's floor is sent the task, as any task.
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

// A session registered below the task's floor whose plugin no relaunch of this daemon can move is
// sent nothing: the task stays owed, unconfirmed, with its floor, and the process is not replaced.
// That holds for a claim whose launch installs no plugin (a Claude Code worker under Kubernetes runs
// its image's own) and for a daemon that knows no plugin to relaunch onto. The same session is
// still sent a task with no floor, as before: the floor alone holds the marked task back.
func TestAMarkedTaskIsNeverSentToAnOlderPluginNoRelaunchCanMove(t *testing.T) {
	t.Parallel()
	for name, unmovable := range map[string]func(*harness){
		"its launch installs no plugin": func(h *harness) {
			h.m.deps.PluginRelaunchable = true
			h.m.deps.NoPluginInstall = func(context.Context, Claim) (bool, error) { return true, nil }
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

			// The same claim with no marked task is sent ordinary work as before.
			plain := floorHarness(t)
			unmovable(plain)
			plain.must(RequestDeliver{Claim: plain.token, Task: "ordinary work"})
			if sent := plain.wantPrompts(1); sent[0].Message != "ordinary work" {
				t.Fatalf("the unmarked task was sent as %q", sent[0].Message)
			}
		})
	}
}

// A task held for a session below its floor is judged once per delivery: the claim's install is
// read at most once for it, and the stale-plugin check, which would read the install again, is not
// asked, because the floor holds the task whatever that check reads. Here the launch installs no
// plugin, so no relaunch can move the session, and the later sends of the same task read nothing.
// Its red (prs2-red-floor-once-15905aaa): this test at 15905aaa, where the stale-plugin check
// runs first and both read the install at every send.
func TestAFlooredTaskReadsTheClaimsInstallOncePerDelivery(t *testing.T) {
	t.Parallel()
	h := floorHarness(t)
	var reads atomic.Int32
	h.m.deps.PluginRelaunchable = true
	h.m.deps.NoPluginInstall = func(context.Context, Claim) (bool, error) {
		reads.Add(1)
		return true, nil
	}

	h.must(RequestDeliver{Claim: h.token, Task: markedTask, MinPluginContract: floorContract, ID: "outbox:1"})
	for range 2 {
		// Each later task is refused behind the held one, and that refusal sends the held task
		// where a send can go now (refuseBehindPending).
		if err := h.handle(RequestDeliver{Claim: h.token, Task: "later work", ID: "outbox:2"}); !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("a later task was answered %v, want it refused behind the held one", err)
		}
	}

	h.wantPrompts(0)
	if p := h.pending(); p.ID != "outbox:1" || p.MinPluginContract != floorContract {
		t.Fatalf("the claim holds %+v, want the marked task held with its floor", p)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("three sends of one floored task read the claim's install %d times, want once", got)
	}
	if got := strings.Count(h.logs.String(), "the pending task needs a newer plugin than this session registered"); got != 1 {
		t.Fatalf("the log says %d times why the task waits, want once; the log:\n%s", got, h.logs.String())
	}
}

// A marked task held for a session below its floor goes with the relaunch that moves the session
// onto this daemon's plugin: the old process is sent nothing, the stale-plugin lane's relaunch
// replaces it, and the replacement, registered on this daemon's contract, is sent the task at its
// ready.
func TestAMarkedTaskToAnOlderPluginGoesWithTheRelaunchThatMovesIt(t *testing.T) {
	t.Parallel()
	h := floorHarness(t)
	h.m.deps.PluginRelaunchable = true

	h.must(RequestDeliver{Claim: h.token, Task: markedTask, MinPluginContract: floorContract})
	before := len(h.wantPrompts(0))

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	h.wantCalls("Resume", 1)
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

// A launch made for a marked task whose process registers a plugin below the task's floor is taken
// as any launch: no refusal answers its registration or its ready, and the claim does not fail. The
// task stays held, with its floor, and is not sent to the older plugin (gatePluginTask). Here the
// launch installs no plugin (a Claude Code worker under Kubernetes runs its image's own), so no
// relaunch can move the session, and the task waits for a launch that can.
//
// Its control (prs2-plant-floor-refusal.patch): a refusal of a registration below the held task's
// floor put back, under which the registration is refused.
func TestARegistrationBelowAHeldTasksFloorIsAcceptedAndTheTaskStaysHeld(t *testing.T) {
	t.Parallel()
	h := updateHarness(t, floorContract)
	h.deps.NoPluginInstall = func(context.Context, Claim) (bool, error) { return true, nil }
	h.m.deps.NoPluginInstall = h.deps.NoPluginInstall
	h.m.deps.PluginRelaunchable = true
	task := RequestDeliver{Claim: h.token, Task: markedTask, MinPluginContract: floorContract, Row: 7}
	if err := h.m.StartedBy(h.ctx, task.Row, &task); err != nil {
		t.Fatal(err)
	}
	h.must(RequestSpawn{Claim: h.token})
	h.wantState(StateLaunching)
	// The outbox hands the start's task to the claim after StartedBy, which queues none itself: the
	// task is held while the agent starts, and its send comes at the ready.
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
