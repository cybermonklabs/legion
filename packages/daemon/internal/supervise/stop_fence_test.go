package supervise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const stopRow = int64(40)

func stoppedAt(t *testing.T, stopped int64, state ClaimState, paced bool) *harness {
	t.Helper()
	h := newBareHarness(t)
	if paced {
		h.pace = pacedDeps(wakeRate)
		h.pace(&h.deps)
	}
	c := queuedClaim()
	c.State, c.Generation, c.LastStartRow, c.StoppedStartRow = state, 3, 31, stopped
	if state == StateLaunching {
		c.Session, c.SessionFile = session, sessionFile
	}
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	if paced {
		ahead := h.machineFor(wakeClaim(secondToken, StateQueued))
		h.mustPostTo(ahead, RequestSpawn{Claim: secondToken})
	}
	return h
}

func wantRefusedOrNone(t *testing.T, err error) {
	t.Helper()
	var refused *RefusedError
	if err != nil && !errors.As(err, &refused) {
		t.Fatalf("the launch answered %v, want a refusal or no error", err)
	}
}

func TestAStoppedClaimWithNoLaterStartLaunchesNothing(t *testing.T) {
	t.Parallel()
	for _, launch := range []struct {
		name  string
		state ClaimState
		paced bool
		ask   func(h *harness) error
	}{
		{name: "a spawn, as a wake or the controller keeper asks", state: StateQueued, ask: func(h *harness) error {
			return h.handle(RequestSpawn{Claim: h.token})
		}},
		{name: "its turn in the wake pacing", state: StateQueued, paced: true, ask: func(h *harness) error {
			err := h.handle(RequestSpawn{Claim: h.token})
			h.advance(wakeInterval + wakePart)
			return err
		}},
		{name: "a boot relaunch", state: StateLaunching, ask: func(h *harness) error {
			if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !released {
				return fmt.Errorf("the boot's release of the unfinished launch = %t, %w", released, err)
			}
			return h.handle(RequestSpawn{Claim: h.token, Unfinished: true})
		}},
		{name: "the task queue's start of a process", state: StateQueued, ask: func(h *harness) error {
			return h.m.StartTaskProcess(h.ctx, nil)
		}},
	} {
		t.Run(launch.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name       string
				stopped    int64
				starts     int
				generation uint64
				state      ClaimState
			}{
				{name: "stopped", stopped: stopRow, generation: 3, state: StateQueued},
				{name: "control: no stop", starts: 1, generation: 4, state: StateLaunching},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					h := stoppedAt(t, tc.stopped, launch.state, launch.paced)

					err := launch.ask(h)

					if tc.stopped == 0 && err != nil {
						t.Fatalf("the launch of the claim no stop released answered %v", err)
					}
					wantRefusedOrNone(t, err)
					h.wantStarts(h.token, tc.starts)
					for where, got := range map[string]Claim{"the machine": h.claim(), "the store": h.store.load(h.token)} {
						if got.Generation != tc.generation || got.State != tc.state {
							t.Fatalf("%s holds the claim at generation %d, %s; want generation %d, %s",
								where, got.Generation, got.State, tc.generation, tc.state)
						}
					}
				})
			}
		})
	}
}

func TestAStartHandedOverAfterTheStopRunsAndAnOlderOneDoesNot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stopped int64
		row     int64
		starts  int
	}{
		{name: "a start queued before the stop", stopped: stopRow, row: 35},
		{name: "the stop's own row", stopped: stopRow, row: stopRow},
		{name: "a start queued after the stop", stopped: stopRow, row: 41, starts: 1},
		{name: "control: no stop, a start of an older row", row: 35, starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := stoppedAt(t, tc.stopped, StateQueued, false)
			if err := h.m.StartedBy(h.ctx, tc.row, nil); err != nil {
				t.Fatalf("hand start row %d over: %v", tc.row, err)
			}

			err := h.handle(RequestSpawn{Claim: h.token})

			wantRefusedOrNone(t, err)
			h.wantStarts(h.token, tc.starts)
			if got := h.store.load(h.token).LastStartRow; got != tc.row {
				t.Fatalf("the claim's last start row is %d, want %d, the row handed over", got, tc.row)
			}
		})
	}
}

func TestAnAskedRetryOfAStoppedClaimStartsItAndReleasesTheStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		ask     func(h *harness) Event
		starts  int
		stopped int64
	}{
		{name: "the operator's retry", starts: 1, ask: func(h *harness) Event {
			return RequestAskedRetry{Claim: h.token, By: AskedByOperator}
		}},
		{name: "the controller's retry", starts: 1, ask: func(h *harness) Event {
			return RequestAskedRetry{Claim: h.token, By: AskedByController}
		}},
		{name: "the operator's retry in a new session", starts: 1, ask: func(h *harness) Event {
			return RequestAskedRetry{Claim: h.token, By: AskedByOperator, FreshSession: true}
		}},
		{name: "the controller's fresh session", starts: 1, ask: func(h *harness) Event {
			return RequestFreshSession{Claim: h.token, By: AskedByController}
		}},
		{name: "control: a spawn", stopped: stopRow, ask: func(h *harness) Event {
			return RequestSpawn{Claim: h.token}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := stoppedAt(t, stopRow, StateQueued, false)

			wantRefusedOrNone(t, h.handle(tc.ask(h)))

			h.wantStarts(h.token, tc.starts)
			for where, got := range map[string]Claim{"the machine": h.claim(), "the store": h.store.load(h.token)} {
				if got.StoppedStartRow != tc.stopped {
					t.Fatalf("%s records the stop at row %d after the request, want %d", where, got.StoppedStartRow, tc.stopped)
				}
			}
		})
	}
}

func stoppedBehind(t *testing.T, task bool, wrap func(*memStore) Store) *harness {
	t.Helper()
	h := newBareHarness(t)
	if task {
		h.deps.TaskClaim = func(context.Context, claim.Token) (bool, error) { return true, nil }
	}
	if wrap != nil {
		h.deps.Store = wrap(h.store)
	}
	c := queuedClaim()
	c.State, c.Generation, c.LastStartRow, c.StoppedStartRow = StateQueued, 3, 31, stopRow
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func wantStopAt(t *testing.T, h *harness, when string, want int64) {
	t.Helper()
	for where, got := range map[string]Claim{"the machine": h.claim(), "the store": h.store.load(h.token)} {
		if got.StoppedStartRow != want {
			t.Fatalf("%s: %s records the stop at row %d, want %d", when, where, got.StoppedStartRow, want)
		}
	}
}

func TestAnAskedRetryWritesTheStopsReleaseWithTheClaimItAdmits(t *testing.T) {
	t.Parallel()
	t.Run("a task worker's retry, then a rebuild, then the task queue's start", func(t *testing.T) {
		t.Parallel()
		h := stoppedBehind(t, true, nil)

		if err := h.handle(RequestAskedRetry{Claim: h.token, By: AskedByOperator}); err != nil {
			t.Fatalf("the retry of the task worker answered %v", err)
		}
		h.wantStarts(h.token, 0)
		wantStopAt(t, h, "after the retry", 0)
		h.restart()
		wantStopAt(t, h, "after a rebuild from the store", 0)

		if err := h.m.StartTaskProcess(h.ctx, nil); err != nil {
			t.Fatalf("the task queue's start after the rebuild answered %v", err)
		}
		h.wantStarts(h.token, 1)
	})

	t.Run("a retry the launch check refuses releases the stop in the store and says so", func(t *testing.T) {
		t.Parallel()
		var check *unansweredCheckLaunchStore
		h := stoppedBehind(t, false, func(s *memStore) Store {
			check = &unansweredCheckLaunchStore{memStore: s, failing: true}
			return check
		})

		err := h.handle(RequestAskedRetry{Claim: h.token, By: AskedByOperator})

		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("released the stop at outbox row %d", stopRow)) {
			t.Fatalf("the retry the launch check refused answered %v, want an error that says it released the stop at row %d", err, stopRow)
		}
		h.wantStarts(h.token, 0)
		wantStopAt(t, h, "after the refused launch", 0)
		h.restart()
		wantStopAt(t, h, "after a rebuild from the store", 0)
	})

	t.Run("a retry refused at its admission keeps the stop", func(t *testing.T) {
		t.Parallel()
		h := stoppedBehind(t, false, func(s *memStore) Store { return &epochStore{memStore: s, reserved: true} })

		if err := h.handle(RequestAskedRetry{Claim: h.token, By: AskedByOperator}); !errors.Is(err, treelifecycle.ErrCleanupReserved) {
			t.Fatalf("the retry the admission refused answered %v, want %v", err, treelifecycle.ErrCleanupReserved)
		}
		h.wantStarts(h.token, 0)
		wantStopAt(t, h, "after the refused retry", stopRow)
	})
}

func TestAHoldsConsumptionReleasesNoStopAndItsLaunchIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stopped int64
		park    bool
		starts  int
	}{
		{name: "a stop, no parked launch", stopped: stopRow},
		{name: "a stop, a parked launch", stopped: stopRow, park: true},
		{name: "control: no stop, no parked launch", starts: 1},
		{name: "control: no stop, a parked launch", park: true, starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			c := heldClaim("operator")
			c.State, c.Generation, c.LastStartRow, c.StoppedStartRow = StateQueued, 3, stopRow, tc.stopped
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			if tc.park {
				wantRefusedOrNone(t, h.handle(RequestSpawn{Claim: h.token}))
				h.wantStarts(h.token, 0)
			}

			err := h.handle(ConsumeHold{Claim: h.token, By: AskedByOperator})

			h.wantStarts(h.token, tc.starts)
			if h.claim().Held != "" {
				t.Fatalf("the machine holds the claim by %q after the consumption, want no hold", h.claim().Held)
			}
			wantStopAt(t, h, "after the consumption", tc.stopped)
			if tc.stopped == 0 {
				if err != nil {
					t.Fatalf("the consumption of the claim no stop released answered %v", err)
				}
				return
			}
			var refused *RefusedError
			if !errors.As(err, &refused) || !errors.Is(err, ErrStopFenced) {
				t.Fatalf("the consumption of the stopped claim answered %v, want the stop's refusal (%v)", err, ErrStopFenced)
			}
		})
	}
}

func TestAStopsRefusalWhoseReturnToQueuedFailsToWriteAnswersTheWriteFailureAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		refuse bool
	}{
		{name: "the write of the claim's return to queued fails", refuse: true},
		{name: "control: the write lands"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := heldClaim("operator")
			c.State, c.Generation, c.LastStartRow, c.StoppedStartRow = StateQueued, 3, stopRow, stopRow
			h, s := refusingHarness(t, c)
			wantRefusedOrNone(t, h.handle(RequestSpawn{Claim: h.token}))
			h.wantStarts(h.token, 0)
			if tc.refuse {
				s.refuseWhere(func(method string, c Claim) bool {
					return (method == "PutClaim" || method == "PutClaimAndDelivery") && c.State == StateQueued
				})
			}

			err := h.handle(ConsumeHold{Claim: h.token, By: AskedByOperator})

			h.wantStarts(h.token, 0)
			if tc.refuse && (!errors.Is(err, s.err) || errors.Is(err, ErrStopFenced) || stopFencedAlone(err)) {
				t.Fatalf("the consumption answered %v; want the failed write (%v) and not the stop's refusal (%v), which its callers read as a launch the stop refused and nothing failed",
					err, s.err, ErrStopFenced)
			}
			if !tc.refuse && (!errors.Is(err, ErrStopFenced) || !stopFencedAlone(err)) {
				t.Fatalf("the consumption answered %v, want the stop's refusal alone (%v)", err, ErrStopFenced)
			}
		})
	}
}

func TestAStopsRefusalOfATimersLaunchIsLoggedAsRoutine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stopped int64
		starts  int
	}{
		{name: "stopped", stopped: stopRow},
		{name: "control: no stop", starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := stoppedAt(t, tc.stopped, StateQueued, true)

			wantRefusedOrNone(t, h.handle(RequestSpawn{Claim: h.token}))
			h.advance(wakeInterval + wakePart)

			h.wantStarts(h.token, tc.starts)
			if levels := h.records.levels(timerLine); slices.Contains(levels, slog.LevelError) {
				t.Fatalf("the timer's launch logged %q at %v, want no error", timerLine, levels)
			}
			if tc.stopped != 0 && len(h.records.of("supervise: a stop refused a timer's launch")) == 0 {
				t.Fatal("the stop's refusal of the timer's launch was not logged as the stop's refusal")
			}
		})
	}
}

func TestATaskTakenAfterTheStopHandsItsStartOverAndAnOlderOneDoesNot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stopped int64
		row     int64
		starts  int
		last    int64
	}{
		{name: "a task taken before the stop", stopped: stopRow, row: 35, last: 31},
		{name: "a task taken at the stop's own row", stopped: stopRow, row: stopRow, last: 31},
		{name: "a task taken with no row of its own", stopped: stopRow, row: 0, last: 31},
		{name: "a task taken after the stop", stopped: stopRow, row: 41, starts: 1, last: 41},
		{name: "control: no stop, a task taken at an older row", row: 35, starts: 1, last: 31},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := stoppedAt(t, tc.stopped, StateQueued, false)

			if err := h.m.TaskStartHandedOver(h.ctx, tc.row); err != nil {
				t.Fatalf("hand the task taken at row %d over: %v", tc.row, err)
			}
			err := h.m.StartTaskProcess(h.ctx, nil)

			wantRefusedOrNone(t, err)
			h.wantStarts(h.token, tc.starts)
			if tc.stopped != 0 && tc.starts == 0 {
				const fenced = "supervise: a stop released this claim's session and no start has been handed to it since; "
				launch, started := h.records.of(fenced+"its launch is refused"), h.records.of(fenced+"the start of its task's process is refused")
				if len(started) != 1 || len(launch) != 0 {
					t.Fatalf("the refused task process start logged %d lines naming that start and %d naming a launch; want one naming that start and none naming a launch",
						len(started), len(launch))
				}
			}
			if got := h.store.load(h.token).LastStartRow; got != tc.last {
				t.Fatalf("the claim's last start row is %d, want %d", got, tc.last)
			}
		})
	}
}

func TestADeliverToAStoppedClaimIsRefusedUntilAStartIsHandedOverAfterTheStop(t *testing.T) {
	t.Parallel()
	const task = "Carry the phase work on."
	for _, tc := range []struct {
		name    string
		stopped int64
		row     int64
		refused bool
	}{
		{name: "the operator's deliver", stopped: stopRow, refused: true},
		{name: "a deliver carried by a start of the stop's own row", stopped: stopRow, row: stopRow, refused: true},
		{name: "a deliver carried by a start queued after the stop", stopped: stopRow, row: 41},
		{name: "control: no stop, the operator's deliver"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := stoppedAt(t, tc.stopped, StateQueued, false)
			deliver := RequestDeliver{Claim: h.token, Task: task, Reason: "operator task"}
			if tc.row != 0 {
				deliver.ID, deliver.Row = fmt.Sprintf("outbox:%d", tc.row), tc.row
				if err := h.m.StartedBy(h.ctx, tc.row, &deliver); err != nil {
					t.Fatalf("hand start row %d over: %v", tc.row, err)
				}
			}

			err := h.handle(deliver)

			var refused *RefusedError
			if got := errors.As(err, &refused); got != tc.refused || (!tc.refused && err != nil) {
				t.Fatalf("the deliver to the claim stopped at row %d, last handed start row %d, answered %v; want refused %t",
					tc.stopped, h.claim().LastStartRow, err, tc.refused)
			}
			if refused != nil && (refused.State != StateQueued || refused.Request != "deliver") {
				t.Fatalf("the refusal = %+v, want one of the deliver to a queued claim", *refused)
			}
			if tc.refused {
				const fenced = "supervise: a stop released this claim's session and no start has been handed to it since; "
				launch, delivered := h.records.of(fenced+"its launch is refused"), h.records.of(fenced+"the task delivered to it is refused")
				if len(delivered) != 1 || len(launch) != 0 {
					t.Fatalf("the refused deliver logged %d lines naming the deliver and %d naming a launch; want one naming the deliver and none naming a launch",
						len(delivered), len(launch))
				}
			}
			for where, got := range map[string]Claim{"the machine": h.claim(), "the store": h.store.load(h.token)} {
				if queued := got.Pending != nil && got.Pending.Task == task; queued == tc.refused {
					t.Fatalf("%s holds the pending task %+v after the deliver; want it queued %t", where, got.Pending, !tc.refused)
				}
			}

			wantRefusedOrNone(t, h.handle(RequestSpawn{Claim: h.token}))
			h.wantStarts(h.token, map[bool]int{false: 1, true: 0}[tc.refused])
		})
	}
}
