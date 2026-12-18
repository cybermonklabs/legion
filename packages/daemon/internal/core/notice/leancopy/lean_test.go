//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

const project = "../../lean"

var proofs = leanlink.NewTheorems(project, "Cores.Notice.Proofs",
	"Notice.notice_reaches_someone", "Notice.controller_only_when_due", "Notice.no_notice_dropped",
	"Notice.upgrade_notice_never_to_controller", "Notice.no_start_for_ineligible", "Notice.ids_unique")

func TestLean_notice_reaches_someone(t *testing.T) { proofs.Check(t, "Notice.notice_reaches_someone") }

func TestLean_controller_only_when_due(t *testing.T) {
	proofs.Check(t, "Notice.controller_only_when_due")
}

func TestLean_no_notice_dropped(t *testing.T) { proofs.Check(t, "Notice.no_notice_dropped") }

func TestLean_upgrade_notice_never_to_controller(t *testing.T) {
	proofs.Check(t, "Notice.upgrade_notice_never_to_controller")
}

func TestLean_no_start_for_ineligible(t *testing.T) {
	proofs.Check(t, "Notice.no_start_for_ineligible")
}

func TestLean_ids_unique(t *testing.T) { proofs.Check(t, "Notice.ids_unique") }

var wire = leanlink.NewTheorems(project, "Cores.Notice.Wire",
	"Notice.nat_get_put", "Notice.target_get_put", "Notice.holder_get_put", "Notice.notice_get_put",
	"Notice.state_get_put", "Notice.event_get_put", "Notice.effect_get_put", "Notice.noticeRun_get_put")

func TestLean_nat_get_put(t *testing.T)       { wire.Check(t, "Notice.nat_get_put") }
func TestLean_target_get_put(t *testing.T)    { wire.Check(t, "Notice.target_get_put") }
func TestLean_holder_get_put(t *testing.T)    { wire.Check(t, "Notice.holder_get_put") }
func TestLean_notice_get_put(t *testing.T)    { wire.Check(t, "Notice.notice_get_put") }
func TestLean_state_get_put(t *testing.T)     { wire.Check(t, "Notice.state_get_put") }
func TestLean_event_get_put(t *testing.T)     { wire.Check(t, "Notice.event_get_put") }
func TestLean_effect_get_put(t *testing.T)    { wire.Check(t, "Notice.effect_get_put") }
func TestLean_noticeRun_get_put(t *testing.T) { wire.Check(t, "Notice.noticeRun_get_put") }

var conflictRows = leanlink.NewTheorems(project, "Cores.Notice.ConflictRows",
	"Notice.ConflictRows.live_reached", "Notice.ConflictRows.not_delivered_publishes_again",
	"Notice.ConflictRows.holder_refusal_to_controller", "Notice.ConflictRows.denied_to_controller",
	"Notice.ConflictRows.no_subscriber_kept_then_controller", "Notice.ConflictRows.no_claim_to_controller",
	"Notice.ConflictRows.released_delivers_and_starts", "Notice.ConflictRows.paused_to_controller",
	"Notice.ConflictRows.paused_with_controller_to_outage",
	"Notice.ConflictRows.paused_controller_first_never_published",
	"Notice.ConflictRows.paused_owner_first_publishes")

func TestLean_ConflictRows_live_reached(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.live_reached")
}

func TestLean_ConflictRows_not_delivered_publishes_again(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.not_delivered_publishes_again")
}

func TestLean_ConflictRows_holder_refusal_to_controller(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.holder_refusal_to_controller")
}

func TestLean_ConflictRows_denied_to_controller(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.denied_to_controller")
}

func TestLean_ConflictRows_no_subscriber_kept_then_controller(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.no_subscriber_kept_then_controller")
}

func TestLean_ConflictRows_no_claim_to_controller(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.no_claim_to_controller")
}

func TestLean_ConflictRows_released_delivers_and_starts(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.released_delivers_and_starts")
}

func TestLean_ConflictRows_paused_to_controller(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.paused_to_controller")
}

func TestLean_ConflictRows_paused_with_controller_to_outage(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.paused_with_controller_to_outage")
}

func TestLean_ConflictRows_paused_controller_first_never_published(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.paused_controller_first_never_published")
}

func TestLean_ConflictRows_paused_owner_first_publishes(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.paused_owner_first_publishes")
}

// fault is a planted fault's module: refutes proves the plant breaks a statement, and control that
// the model meets the same instance.
func fault(name string, theorems ...string) *leanlink.Theorems {
	names := []string{"Notice.Faults." + name + ".refutes", "Notice.Faults." + name + ".control"}
	for _, theorem := range theorems {
		names = append(names, "Notice.Faults."+name+"."+theorem)
	}
	return leanlink.NewTheorems(project, "Cores.Notice.Faults."+name, names...)
}

var (
	f1UnheldWaits             = fault("F1UnheldWaits")
	f2Fence                   = fault("F2Fence")
	f3ComingWaits             = fault("F3ComingWaits")
	f4EndedDropped            = fault("F4EndedDropped")
	f5LingerDropped           = fault("F5LingerDropped")
	f6UnroutableDropped       = fault("F6UnroutableDropped")
	f7ModeDropped             = fault("F7ModeDropped")
	f8DeniedDropped           = fault("F8DeniedDropped")
	f9RefusedDropped          = fault("F9RefusedDropped")
	f10CopiesSpent            = fault("F10CopiesSpent")
	f11ListenerTook           = fault("F11ListenerTook")
	f12TableTellsLater        = fault("F12TableTellsLater")
	c1NoControllerWaits       = fault("C1NoControllerWaits")
	c2ControllerWaits         = fault("C2ControllerWaits")
	c3NoControllerDropped     = fault("C3NoControllerDropped")
	r1ReleasedDropped         = fault("R1ReleasedDropped")
	r2KeptOnIssue             = fault("R2KeptOnIssue")
	r3ConflictDropped         = fault("R3ConflictDropped", "refutes_drop", "control_drop")
	u1UpgradeToController     = fault("U1UpgradeToController")
	obligationControllerPoint = fault("ObligationControllerPoint")
	startIneligible           = fault("StartIneligible")
	raiseTwice                = fault("RaiseTwice")
)

func TestLean_Faults_F1UnheldWaits_refutes(t *testing.T) {
	f1UnheldWaits.Check(t, "Notice.Faults.F1UnheldWaits.refutes")
}

func TestLean_Faults_F1UnheldWaits_control(t *testing.T) {
	f1UnheldWaits.Check(t, "Notice.Faults.F1UnheldWaits.control")
}

func TestLean_Faults_F2Fence_refutes(t *testing.T) { f2Fence.Check(t, "Notice.Faults.F2Fence.refutes") }
func TestLean_Faults_F2Fence_control(t *testing.T) { f2Fence.Check(t, "Notice.Faults.F2Fence.control") }

func TestLean_Faults_F3ComingWaits_refutes(t *testing.T) {
	f3ComingWaits.Check(t, "Notice.Faults.F3ComingWaits.refutes")
}

func TestLean_Faults_F3ComingWaits_control(t *testing.T) {
	f3ComingWaits.Check(t, "Notice.Faults.F3ComingWaits.control")
}

func TestLean_Faults_F4EndedDropped_refutes(t *testing.T) {
	f4EndedDropped.Check(t, "Notice.Faults.F4EndedDropped.refutes")
}

func TestLean_Faults_F4EndedDropped_control(t *testing.T) {
	f4EndedDropped.Check(t, "Notice.Faults.F4EndedDropped.control")
}

func TestLean_Faults_F5LingerDropped_refutes(t *testing.T) {
	f5LingerDropped.Check(t, "Notice.Faults.F5LingerDropped.refutes")
}

func TestLean_Faults_F5LingerDropped_control(t *testing.T) {
	f5LingerDropped.Check(t, "Notice.Faults.F5LingerDropped.control")
}

func TestLean_Faults_F6UnroutableDropped_refutes(t *testing.T) {
	f6UnroutableDropped.Check(t, "Notice.Faults.F6UnroutableDropped.refutes")
}

func TestLean_Faults_F6UnroutableDropped_control(t *testing.T) {
	f6UnroutableDropped.Check(t, "Notice.Faults.F6UnroutableDropped.control")
}

func TestLean_Faults_F7ModeDropped_refutes(t *testing.T) {
	f7ModeDropped.Check(t, "Notice.Faults.F7ModeDropped.refutes")
}

func TestLean_Faults_F7ModeDropped_control(t *testing.T) {
	f7ModeDropped.Check(t, "Notice.Faults.F7ModeDropped.control")
}

func TestLean_Faults_F8DeniedDropped_refutes(t *testing.T) {
	f8DeniedDropped.Check(t, "Notice.Faults.F8DeniedDropped.refutes")
}

func TestLean_Faults_F8DeniedDropped_control(t *testing.T) {
	f8DeniedDropped.Check(t, "Notice.Faults.F8DeniedDropped.control")
}

func TestLean_Faults_F9RefusedDropped_refutes(t *testing.T) {
	f9RefusedDropped.Check(t, "Notice.Faults.F9RefusedDropped.refutes")
}

func TestLean_Faults_F9RefusedDropped_control(t *testing.T) {
	f9RefusedDropped.Check(t, "Notice.Faults.F9RefusedDropped.control")
}

func TestLean_Faults_F10CopiesSpent_refutes(t *testing.T) {
	f10CopiesSpent.Check(t, "Notice.Faults.F10CopiesSpent.refutes")
}

func TestLean_Faults_F10CopiesSpent_control(t *testing.T) {
	f10CopiesSpent.Check(t, "Notice.Faults.F10CopiesSpent.control")
}

func TestLean_Faults_F11ListenerTook_refutes(t *testing.T) {
	f11ListenerTook.Check(t, "Notice.Faults.F11ListenerTook.refutes")
}

func TestLean_Faults_F11ListenerTook_control(t *testing.T) {
	f11ListenerTook.Check(t, "Notice.Faults.F11ListenerTook.control")
}

func TestLean_Faults_F12TableTellsLater_refutes(t *testing.T) {
	f12TableTellsLater.Check(t, "Notice.Faults.F12TableTellsLater.refutes")
}

func TestLean_Faults_F12TableTellsLater_control(t *testing.T) {
	f12TableTellsLater.Check(t, "Notice.Faults.F12TableTellsLater.control")
}

func TestLean_Faults_C1NoControllerWaits_refutes(t *testing.T) {
	c1NoControllerWaits.Check(t, "Notice.Faults.C1NoControllerWaits.refutes")
}

func TestLean_Faults_C1NoControllerWaits_control(t *testing.T) {
	c1NoControllerWaits.Check(t, "Notice.Faults.C1NoControllerWaits.control")
}

func TestLean_Faults_C2ControllerWaits_refutes(t *testing.T) {
	c2ControllerWaits.Check(t, "Notice.Faults.C2ControllerWaits.refutes")
}

func TestLean_Faults_C2ControllerWaits_control(t *testing.T) {
	c2ControllerWaits.Check(t, "Notice.Faults.C2ControllerWaits.control")
}

func TestLean_Faults_C3NoControllerDropped_refutes(t *testing.T) {
	c3NoControllerDropped.Check(t, "Notice.Faults.C3NoControllerDropped.refutes")
}

func TestLean_Faults_C3NoControllerDropped_control(t *testing.T) {
	c3NoControllerDropped.Check(t, "Notice.Faults.C3NoControllerDropped.control")
}

func TestLean_Faults_R1ReleasedDropped_refutes(t *testing.T) {
	r1ReleasedDropped.Check(t, "Notice.Faults.R1ReleasedDropped.refutes")
}

func TestLean_Faults_R1ReleasedDropped_control(t *testing.T) {
	r1ReleasedDropped.Check(t, "Notice.Faults.R1ReleasedDropped.control")
}

func TestLean_Faults_R2KeptOnIssue_refutes(t *testing.T) {
	r2KeptOnIssue.Check(t, "Notice.Faults.R2KeptOnIssue.refutes")
}

func TestLean_Faults_R2KeptOnIssue_control(t *testing.T) {
	r2KeptOnIssue.Check(t, "Notice.Faults.R2KeptOnIssue.control")
}

func TestLean_Faults_R3ConflictDropped_refutes(t *testing.T) {
	r3ConflictDropped.Check(t, "Notice.Faults.R3ConflictDropped.refutes")
}

func TestLean_Faults_R3ConflictDropped_control(t *testing.T) {
	r3ConflictDropped.Check(t, "Notice.Faults.R3ConflictDropped.control")
}

func TestLean_Faults_R3ConflictDropped_refutes_drop(t *testing.T) {
	r3ConflictDropped.Check(t, "Notice.Faults.R3ConflictDropped.refutes_drop")
}

func TestLean_Faults_R3ConflictDropped_control_drop(t *testing.T) {
	r3ConflictDropped.Check(t, "Notice.Faults.R3ConflictDropped.control_drop")
}

func TestLean_Faults_U1UpgradeToController_refutes(t *testing.T) {
	u1UpgradeToController.Check(t, "Notice.Faults.U1UpgradeToController.refutes")
}

func TestLean_Faults_U1UpgradeToController_control(t *testing.T) {
	u1UpgradeToController.Check(t, "Notice.Faults.U1UpgradeToController.control")
}

func TestLean_Faults_ObligationControllerPoint_refutes(t *testing.T) {
	obligationControllerPoint.Check(t, "Notice.Faults.ObligationControllerPoint.refutes")
}

func TestLean_Faults_ObligationControllerPoint_control(t *testing.T) {
	obligationControllerPoint.Check(t, "Notice.Faults.ObligationControllerPoint.control")
}

func TestLean_Faults_StartIneligible_refutes(t *testing.T) {
	startIneligible.Check(t, "Notice.Faults.StartIneligible.refutes")
}

func TestLean_Faults_StartIneligible_control(t *testing.T) {
	startIneligible.Check(t, "Notice.Faults.StartIneligible.control")
}

func TestLean_Faults_RaiseTwice_refutes(t *testing.T) {
	raiseTwice.Check(t, "Notice.Faults.RaiseTwice.refutes")
}

func TestLean_Faults_RaiseTwice_control(t *testing.T) {
	raiseTwice.Check(t, "Notice.Faults.RaiseTwice.control")
}
