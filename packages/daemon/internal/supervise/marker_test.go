package supervise

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestEveryTakePredicateReadsAConfirmedPushRowAsNoTake(t *testing.T) {
	for _, row := range []struct {
		name      string
		started   bool
		readsTake func(*Machine) bool
	}{
		{"taken", false, func(m *Machine) bool { return m.claim.Pending.taken() }},
		{"awaitsStart", false, func(m *Machine) bool { return m.claim.Pending.awaitsStart() }},
		{"startRecorded", true, func(m *Machine) bool { return m.claim.Pending.startRecorded() }},
		{"takePhase", true, func(m *Machine) bool { return m.takePhase() != waitNone }},
		{"takesTurnRan", true, func(m *Machine) bool { return m.takesTurnRan() }},
		{"takeAwaitsTurn", false, func(m *Machine) bool { return m.takeAwaitsTurn() }},
		{"reportHolds", true, func(m *Machine) bool { return m.reportHolds() }},
		{"boundedReportHolds", true, func(m *Machine) bool { return m.boundedReportHolds() }},
		{"heldWaits", true, func(m *Machine) bool { m.held = &RequestSuspend{}; return m.heldWaits() }},
		{"firstWaitNow", false, func(m *Machine) bool { _, waits := m.firstWaitNow(); return waits }},
		{"secondWaitNow", false, func(m *Machine) bool { _, waits := m.secondWaitNow(); return waits }},
		{"turnMayHaveRunUnseen", false, func(m *Machine) bool { m.connSeen = viewClosed; return m.turnMayHaveRunUnseen() }},
		{"markTurnUnseen", false, func(m *Machine) bool { m.markTurnUnseen(); return m.turnUnseen }},
		{"replaceableTake", false, func(m *Machine) bool { return m.replaceableTake(m.claim.Pending) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := &Machine{
				claim: Claim{State: StateIdle, PluginContract: testTakeContract,
					Pending:             &Delivery{ID: "relaunch:1", ConfirmedAt: epoch, TurnStarted: row.started},
					TaskWrittenRevision: TaskRevision{Epoch: "bucket", Revision: 1}},
				deps: Deps{TaskTakeContract: testTakeContract, Timeouts: Timeouts{Take: time.Minute, TurnStart: time.Minute}},
			}
			if row.readsTake(m) {
				t.Fatal("treated a confirmed push row as a take")
			}
		})
	}
	t.Run("creditRan", func(t *testing.T) {
		h := newHarness(t)
		m := h.m
		m.claim.Pending = &Delivery{ID: "push", ConfirmedAt: epoch, Carried: []byte(`["news"]`)}
		if err := m.creditRan(context.Background()); err != nil {
			t.Fatal(err)
		}
		if m.claim.Pending.Ran {
			t.Fatal("made push news credit final as though the take ran")
		}
	})
	t.Run("ServingAt", func(t *testing.T) {
		c := Claim{Pending: &Delivery{ConfirmedAt: epoch, Generation: 3, Entry: 8, Phase: phase.Implementing}}
		if run, entry := c.ServingAt(4, phase.Implementing); run != 3 || entry != 8 {
			t.Fatalf("ServingAt for a confirmed push row = (%d, %d), want (3, 8)", run, entry)
		}
	})
}

func TestTakesTasksIsFalseAtZeroForEveryContract(t *testing.T) {
	for _, contract := range []int{math.MinInt, -1, 0, 1, testTakeContract, math.MaxInt} {
		if takesTasks(contract, 0) {
			t.Errorf("takesTasks(%d, 0) = true, want false", contract)
		}
	}
}

func TestTakesTasksUsesTheConfiguredContract(t *testing.T) {
	for _, row := range []struct {
		name   string
		plugin int
		want   bool
	}{
		{"unregistered", 0, false},
		{"below", testTakeContract - 1, false},
		{"at", testTakeContract, true},
		{"above", testTakeContract + 1, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := takesTasks(row.plugin, testTakeContract); got != row.want {
				t.Fatalf("takesTasks(%d, %d) = %t, want %t", row.plugin, testTakeContract, got, row.want)
			}
		})
	}
}
