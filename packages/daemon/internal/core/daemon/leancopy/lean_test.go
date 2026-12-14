//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var proofs = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Daemon.TableProofs", Names: []string{
	"Daemon.obligation_created", "Daemon.obligation_kept", "Daemon.outage_item_holds", "Daemon.deadline_met",
	"Daemon.owner_told_at_check",
}}

func TestLean_obligation_created(t *testing.T)  { proofs.Check(t, "Daemon.obligation_created") }
func TestLean_obligation_kept(t *testing.T)     { proofs.Check(t, "Daemon.obligation_kept") }
func TestLean_outage_item_holds(t *testing.T)   { proofs.Check(t, "Daemon.outage_item_holds") }
func TestLean_deadline_met(t *testing.T)        { proofs.Check(t, "Daemon.deadline_met") }
func TestLean_owner_told_at_check(t *testing.T) { proofs.Check(t, "Daemon.owner_told_at_check") }

var witnesses = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Daemon.TableWitnesses", Names: []string{
	"Daemon.Witness.everyPoint_reached", "Daemon.Witness.wakeAtWorkPoint_tells_no_one",
	"Daemon.Witness.endings_reached", "Daemon.Witness.pastAllowance_breaks_deadline",
}}

func TestLean_everyPoint_reached(t *testing.T) {
	witnesses.Check(t, "Daemon.Witness.everyPoint_reached")
}
func TestLean_wakeAtWorkPoint_tells_no_one(t *testing.T) {
	witnesses.Check(t, "Daemon.Witness.wakeAtWorkPoint_tells_no_one")
}
func TestLean_endings_reached(t *testing.T) { witnesses.Check(t, "Daemon.Witness.endings_reached") }
func TestLean_pastAllowance_breaks_deadline(t *testing.T) {
	witnesses.Check(t, "Daemon.Witness.pastAllowance_breaks_deadline")
}

// fault is a planted fault's module and its theorem that refutes a theorem of the copy.
func fault(module, theorem string) *leanlink.Theorems {
	return &leanlink.Theorems{Project: "../../lean", Module: "Cores.Daemon.Faults." + module,
		Names: []string{"Daemon.Faults." + theorem}}
}

var (
	dropOnRestart     = fault("DropOnRestart", "drop_on_restart_breaks_obligation_kept")
	moveDeadline      = fault("MoveDeadline", "move_deadline_breaks_obligation_kept")
	mootAnyBy         = fault("MootAnyBy", "moot_any_by_breaks_obligation_kept")
	repeatOpen        = fault("RepeatOpen", "repeat_open_breaks_obligation_created")
	acceptInvalidOpen = fault("AcceptInvalidOpen", "accept_invalid_open_breaks_obligation_created")
	endItemEarly      = fault("EndItemEarly", "end_item_early_breaks_outage_item_holds")
	lateOutagePoint   = fault("LateOutagePoint", "late_outage_point_breaks_deadline_met")
	tellAtWorkPoint   = fault("TellAtWorkPoint", "tell_at_work_point_breaks_owner_told_at_check")
	tellBeforeWork    = fault("TellBeforeWorkPoint", "tell_before_work_point_breaks_owner_told_at_check")
	dropRequests      = fault("DropPointRequests", "drop_point_requests_breaks_obligation_created")
	pruneUnended      = fault("PruneUnended", "prune_unended_breaks_obligation_kept")
	closeNeverOpened  = fault("AcceptCloseNeverOpened", "accept_close_never_opened_breaks_obligation_kept")
	keepEnded         = fault("KeepEnded", "keep_ended_breaks_obligation_kept")
)

func TestLean_keep_ended_breaks_obligation_kept(t *testing.T) {
	keepEnded.Check(t, keepEnded.Names[0])
}

func TestLean_prune_unended_breaks_obligation_kept(t *testing.T) {
	pruneUnended.Check(t, pruneUnended.Names[0])
}

func TestLean_accept_close_never_opened_breaks_obligation_kept(t *testing.T) {
	closeNeverOpened.Check(t, closeNeverOpened.Names[0])
}

func TestLean_drop_on_restart_breaks_obligation_kept(t *testing.T) {
	dropOnRestart.Check(t, dropOnRestart.Names[0])
}

func TestLean_move_deadline_breaks_obligation_kept(t *testing.T) {
	moveDeadline.Check(t, moveDeadline.Names[0])
}

func TestLean_moot_any_by_breaks_obligation_kept(t *testing.T) {
	mootAnyBy.Check(t, mootAnyBy.Names[0])
}

func TestLean_repeat_open_breaks_obligation_created(t *testing.T) {
	repeatOpen.Check(t, repeatOpen.Names[0])
}

func TestLean_accept_invalid_open_breaks_obligation_created(t *testing.T) {
	acceptInvalidOpen.Check(t, acceptInvalidOpen.Names[0])
}

func TestLean_end_item_early_breaks_outage_item_holds(t *testing.T) {
	endItemEarly.Check(t, endItemEarly.Names[0])
}

func TestLean_late_outage_point_breaks_deadline_met(t *testing.T) {
	lateOutagePoint.Check(t, lateOutagePoint.Names[0])
}

func TestLean_tell_at_work_point_breaks_owner_told_at_check(t *testing.T) {
	tellAtWorkPoint.Check(t, tellAtWorkPoint.Names[0])
}

func TestLean_tell_before_work_point_breaks_owner_told_at_check(t *testing.T) {
	tellBeforeWork.Check(t, tellBeforeWork.Names[0])
}

func TestLean_drop_point_requests_breaks_obligation_created(t *testing.T) {
	dropRequests.Check(t, dropRequests.Names[0])
}
