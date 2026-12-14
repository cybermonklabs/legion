//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// What a wake's route theorem needs of the cores, for every limits, state and event: the sessions
// core's wakes and Closes as woken come in pairs, each Close right after the wake naming its
// episode; the delivery core and its place end a wait only with cause task; a task_ready of an agent
// the delivery core is ready for leaves it owing a deliver obligation the task carries, and the
// place's table holding its entry.
var sessionsWake = leanlink.NewTheorems("../../lean", "Cores.Daemon.SessionsWake",
	"Daemon.Wake.wake_first", "Daemon.Wake.wake_run", "Daemon.Wake.task_cause", "Daemon.Wake.place_task_cause",
	"Daemon.Wake.ready_records", "Daemon.Wake.place_records")

func TestLean_wake_first(t *testing.T) { sessionsWake.Check(t, "Daemon.Wake.wake_first") }
func TestLean_wake_run(t *testing.T)   { sessionsWake.Check(t, "Daemon.Wake.wake_run") }
func TestLean_task_cause(t *testing.T) { sessionsWake.Check(t, "Daemon.Wake.task_cause") }
func TestLean_place_task_cause(t *testing.T) {
	sessionsWake.Check(t, "Daemon.Wake.place_task_cause")
}
func TestLean_ready_records(t *testing.T) { sessionsWake.Check(t, "Daemon.Wake.ready_records") }
func TestLean_place_records(t *testing.T) { sessionsWake.Check(t, "Daemon.Wake.place_records") }

// A sessions step that drops its wake closes a wait as woken with no wake right before it, and the
// unchanged step emits the wake naming the episode right before the Close.
var sessionsWokenWithoutWake = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.SessionsWokenWithoutWake",
	"Daemon.Faults.SessionsWokenWithoutWake.refutes", "Daemon.Faults.SessionsWokenWithoutWake.valid")

func TestLean_woken_without_wake_breaks_wake_first(t *testing.T) {
	sessionsWokenWithoutWake.Check(t, "Daemon.Faults.SessionsWokenWithoutWake.refutes")
	sessionsWokenWithoutWake.Check(t, "Daemon.Faults.SessionsWokenWithoutWake.valid")
}

// A sessions step that emits each woken Close twice leaves one wake for two Closes.
var sessionsDoubleWokenClose = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.SessionsDoubleWokenClose",
	"Daemon.Faults.SessionsDoubleWokenClose.refutes", "Daemon.Faults.SessionsDoubleWokenClose.valid")

func TestLean_double_woken_close_breaks_wake_first(t *testing.T) {
	sessionsDoubleWokenClose.Check(t, "Daemon.Faults.SessionsDoubleWokenClose.refutes")
	sessionsDoubleWokenClose.Check(t, "Daemon.Faults.SessionsDoubleWokenClose.valid")
}

// A delivery step that drops its deliver Opens takes a ready agent's task_ready and leaves no record
// the task carries, and the unchanged step opens the task's deliver obligation.
var deliveryReadyNoOpen = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.DeliveryReadyNoOpen",
	"Daemon.Faults.DeliveryReadyNoOpen.refutes", "Daemon.Faults.DeliveryReadyNoOpen.valid")

func TestLean_ready_no_open_breaks_ready_records(t *testing.T) {
	deliveryReadyNoOpen.Check(t, "Daemon.Faults.DeliveryReadyNoOpen.refutes")
	deliveryReadyNoOpen.Check(t, "Daemon.Faults.DeliveryReadyNoOpen.valid")
}

// A delivery step that ends a wait with cause woken, where the unchanged step names task.
var deliveryWaitEndedWoken = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.DeliveryWaitEndedWoken",
	"Daemon.Faults.DeliveryWaitEndedWoken.refutes", "Daemon.Faults.DeliveryWaitEndedWoken.valid")

func TestLean_wait_ended_woken_breaks_task_cause(t *testing.T) {
	deliveryWaitEndedWoken.Check(t, "Daemon.Faults.DeliveryWaitEndedWoken.refutes")
	deliveryWaitEndedWoken.Check(t, "Daemon.Faults.DeliveryWaitEndedWoken.valid")
}

// The traced routing's state and effects are StepSessions' own, and its log is the execution: it
// replays to the step, or, for a refused step, to a run that leaves a request waiting.
var sessionsTrace = leanlink.NewTheorems("../../lean", "Cores.Daemon.SessionsTrace",
	"Daemon.stepSessionsTraced_eq", "Daemon.stepSessionsTraced_replays")

func TestLean_stepSessionsTraced_eq(t *testing.T) {
	sessionsTrace.Check(t, "Daemon.stepSessionsTraced_eq")
}

func TestLean_stepSessionsTraced_replays(t *testing.T) {
	sessionsTrace.Check(t, "Daemon.stepSessionsTraced_replays")
}

// StepSessions' log is its execution; it refuses a step whole after applying exactly its budget, or
// applies at most its budget, every request once in the order made, each call of a core making
// exactly its own requests.
var sessionsRequests = leanlink.NewTheorems("../../lean", "Cores.Daemon.SessionsRequests",
	"Daemon.routed_requests")

func TestLean_routed_requests(t *testing.T) { sessionsRequests.Check(t, "Daemon.routed_requests") }

// Each wait closed as woken has its own wake, whose task_ready the queue applies to the delivery
// core, which leaves the task's record in the core and the place's table.
var sessionsWakePasses = leanlink.NewTheorems("../../lean", "Cores.Daemon.SessionsWakePasses",
	"Daemon.wake_passes", "Daemon.wake_record_final")

func TestLean_wake_passes(t *testing.T) { sessionsWakePasses.Check(t, "Daemon.wake_passes") }

// Where every later replay step keeps the record, a ready agent's task_ready leaves the final state
// owing the deliver obligation the task carries and the final table holding its entry.
func TestLean_wake_record_final(t *testing.T) {
	sessionsWakePasses.Check(t, "Daemon.wake_record_final")
}

var sessionsWakeWitness = leanlink.NewTheorems("../../lean", "Cores.Daemon.SessionsWakeWitness",
	"Daemon.SessionsWakeWitness.wakePasses_reached", "Daemon.SessionsWakeWitness.recordFinal_reached")

func TestLean_wakePasses_reached(t *testing.T) {
	sessionsWakeWitness.Check(t, "Daemon.SessionsWakeWitness.wakePasses_reached")
}

func TestLean_recordFinal_reached(t *testing.T) {
	sessionsWakeWitness.Check(t, "Daemon.SessionsWakeWitness.recordFinal_reached")
}

// A routing that drops the sessions core's wake refutes wake_passes and routed_requests, and the
// unchanged routing passes the wake at the same event.
var sessionsDropWake = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.SessionsDropWake",
	"Daemon.Faults.SessionsDropWake.refutes", "Daemon.Faults.SessionsDropWake.refutes_routed",
	"Daemon.Faults.SessionsDropWake.valid")

func TestLean_drop_wake_breaks_wake_passes(t *testing.T) {
	sessionsDropWake.Check(t, "Daemon.Faults.SessionsDropWake.refutes")
	sessionsDropWake.Check(t, "Daemon.Faults.SessionsDropWake.valid")
}

func TestLean_drop_wake_breaks_routed_requests(t *testing.T) {
	sessionsDropWake.Check(t, "Daemon.Faults.SessionsDropWake.refutes_routed")
	sessionsDropWake.Check(t, "Daemon.Faults.SessionsDropWake.valid")
}

// A place that gives the wake call's deliver Open no table step: its log replays to no step, and
// its final table lacks the record every premise of wake_record_final says it holds.
var sessionsDropDeliverOpen = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.SessionsDropDeliverOpen",
	"Daemon.Faults.SessionsDropDeliverOpen.refutes", "Daemon.Faults.SessionsDropDeliverOpen.refutes_final",
	"Daemon.Faults.SessionsDropDeliverOpen.valid")

func TestLean_drop_deliver_open_breaks_wake_passes(t *testing.T) {
	sessionsDropDeliverOpen.Check(t, "Daemon.Faults.SessionsDropDeliverOpen.refutes")
	sessionsDropDeliverOpen.Check(t, "Daemon.Faults.SessionsDropDeliverOpen.valid")
}

func TestLean_drop_deliver_open_breaks_wake_record_final(t *testing.T) {
	sessionsDropDeliverOpen.Check(t, "Daemon.Faults.SessionsDropDeliverOpen.refutes_final")
	sessionsDropDeliverOpen.Check(t, "Daemon.Faults.SessionsDropDeliverOpen.valid")
}

// A sessions step whose wake names a run the woken wait does not have.
var sessionsWakeWrongRun = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.SessionsWakeWrongRun",
	"Daemon.Faults.SessionsWakeWrongRun.refutes", "Daemon.Faults.SessionsWakeWrongRun.valid")

func TestLean_wake_wrong_run_breaks_wake_run(t *testing.T) {
	sessionsWakeWrongRun.Check(t, "Daemon.Faults.SessionsWakeWrongRun.refutes")
	sessionsWakeWrongRun.Check(t, "Daemon.Faults.SessionsWakeWrongRun.valid")
}

// A queue that is a stack applies the newest request first.
var sessionsNewestFirst = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.SessionsNewestFirst",
	"Daemon.Faults.SessionsNewestFirst.refutes", "Daemon.Faults.SessionsNewestFirst.valid")

func TestLean_newest_first_breaks_routed_requests(t *testing.T) {
	sessionsNewestFirst.Check(t, "Daemon.Faults.SessionsNewestFirst.refutes")
	sessionsNewestFirst.Check(t, "Daemon.Faults.SessionsNewestFirst.valid")
}

// A wake given to the delivery core as a notice_ready.
var sessionsWakeAsNotice = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.SessionsWakeAsNotice",
	"Daemon.Faults.SessionsWakeAsNotice.refutes", "Daemon.Faults.SessionsWakeAsNotice.valid")

func TestLean_wake_as_notice_breaks_routed_requests(t *testing.T) {
	sessionsWakeAsNotice.Check(t, "Daemon.Faults.SessionsWakeAsNotice.refutes")
	sessionsWakeAsNotice.Check(t, "Daemon.Faults.SessionsWakeAsNotice.valid")
}

// A delivery work request queued twice.
var sessionsDoubleWork = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.SessionsDoubleWork",
	"Daemon.Faults.SessionsDoubleWork.refutes", "Daemon.Faults.SessionsDoubleWork.valid")

func TestLean_double_work_breaks_routed_requests(t *testing.T) {
	sessionsDoubleWork.Check(t, "Daemon.Faults.SessionsDoubleWork.refutes")
	sessionsDoubleWork.Check(t, "Daemon.Faults.SessionsDoubleWork.valid")
}

// A refused step that commits what it applied.
var sessionsPartialCommit = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.SessionsPartialCommit",
	"Daemon.Faults.SessionsPartialCommit.refutes", "Daemon.Faults.SessionsPartialCommit.valid")

func TestLean_partial_commit_breaks_routed_requests(t *testing.T) {
	sessionsPartialCommit.Check(t, "Daemon.Faults.SessionsPartialCommit.refutes")
	sessionsPartialCommit.Check(t, "Daemon.Faults.SessionsPartialCommit.valid")
}

// A step the budget refuses, run under a larger budget.
var sessionsBudgetBypass = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.SessionsBudgetBypass",
	"Daemon.Faults.SessionsBudgetBypass.refutes", "Daemon.Faults.SessionsBudgetBypass.valid")

func TestLean_budget_bypass_breaks_routed_requests(t *testing.T) {
	sessionsBudgetBypass.Check(t, "Daemon.Faults.SessionsBudgetBypass.refutes")
	sessionsBudgetBypass.Check(t, "Daemon.Faults.SessionsBudgetBypass.valid")
}

// A step refused with budget left.
var sessionsRefuseEarly = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.SessionsRefuseEarly",
	"Daemon.Faults.SessionsRefuseEarly.refutes", "Daemon.Faults.SessionsRefuseEarly.valid")

func TestLean_refuse_early_breaks_routed_requests(t *testing.T) {
	sessionsRefuseEarly.Check(t, "Daemon.Faults.SessionsRefuseEarly.refutes")
	sessionsRefuseEarly.Check(t, "Daemon.Faults.SessionsRefuseEarly.valid")
}

// A request applied whose call is not logged.
var sessionsUnloggedCall = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.SessionsUnloggedCall",
	"Daemon.Faults.SessionsUnloggedCall.refutes", "Daemon.Faults.SessionsUnloggedCall.valid")

func TestLean_unlogged_call_breaks_routed_requests(t *testing.T) {
	sessionsUnloggedCall.Check(t, "Daemon.Faults.SessionsUnloggedCall.refutes")
	sessionsUnloggedCall.Check(t, "Daemon.Faults.SessionsUnloggedCall.valid")
}
