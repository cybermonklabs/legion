//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

const project = "../../lean"

var proofs = leanlink.NewTheorems(project, "Cores.Notice.Proofs",
	"Notice.notice_reaches_someone", "Notice.controller_only_when_due", "Notice.no_notice_dropped",
	"Notice.upgrade_notice_never_to_controller", "Notice.no_start_for_ineligible", "Notice.ids_unique",
	"Notice.escalated_at_most_once", "Notice.exactly_one_on_expiry", "Notice.controller_never_carries",
	"Notice.moved_on_once", "Notice.runner_keep_within", "Notice.no_escalation_after_take",
	"Notice.no_move_while_awaiting", "Notice.kept_within_bound", "Notice.keep_in_grains", "Notice.withdraw_unsent")

func TestLean_notice_reaches_someone(t *testing.T) { proofs.Check(t, "Notice.notice_reaches_someone") }

func TestLean_controller_only_when_due(t *testing.T) {
	proofs.Check(t, "Notice.controller_only_when_due")
}

func TestLean_no_notice_dropped(t *testing.T) { proofs.Check(t, "Notice.no_notice_dropped") }

func TestLean_withdraw_unsent(t *testing.T) { proofs.Check(t, "Notice.withdraw_unsent") }

func TestLean_upgrade_notice_never_to_controller(t *testing.T) {
	proofs.Check(t, "Notice.upgrade_notice_never_to_controller")
}

func TestLean_no_start_for_ineligible(t *testing.T) {
	proofs.Check(t, "Notice.no_start_for_ineligible")
}

func TestLean_ids_unique(t *testing.T) { proofs.Check(t, "Notice.ids_unique") }

func TestLean_escalated_at_most_once(t *testing.T) {
	proofs.Check(t, "Notice.escalated_at_most_once")
}

func TestLean_exactly_one_on_expiry(t *testing.T) { proofs.Check(t, "Notice.exactly_one_on_expiry") }

func TestLean_controller_never_carries(t *testing.T) {
	proofs.Check(t, "Notice.controller_never_carries")
}

func TestLean_moved_on_once(t *testing.T) { proofs.Check(t, "Notice.moved_on_once") }

func TestLean_runner_keep_within(t *testing.T) { proofs.Check(t, "Notice.runner_keep_within") }

func TestLean_no_escalation_after_take(t *testing.T) {
	proofs.Check(t, "Notice.no_escalation_after_take")
}

func TestLean_no_move_while_awaiting(t *testing.T) {
	proofs.Check(t, "Notice.no_move_while_awaiting")
}

func TestLean_kept_within_bound(t *testing.T) { proofs.Check(t, "Notice.kept_within_bound") }

func TestLean_keep_in_grains(t *testing.T) { proofs.Check(t, "Notice.keep_in_grains") }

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
	"Notice.ConflictRows.holder_refusal_to_issue", "Notice.ConflictRows.denied_to_issue",
	"Notice.ConflictRows.no_subscriber_kept_then_issue", "Notice.ConflictRows.no_claim_to_issue",
	"Notice.ConflictRows.released_delivers_and_starts", "Notice.ConflictRows.paused_to_issue",
	"Notice.ConflictRows.paused_with_controller_to_issue",
	"Notice.ConflictRows.paused_controller_first_never_published",
	"Notice.ConflictRows.paused_owner_first_to_issue")

func TestLean_ConflictRows_live_reached(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.live_reached")
}

func TestLean_ConflictRows_not_delivered_publishes_again(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.not_delivered_publishes_again")
}

func TestLean_ConflictRows_holder_refusal_to_issue(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.holder_refusal_to_issue")
}

func TestLean_ConflictRows_denied_to_issue(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.denied_to_issue")
}

func TestLean_ConflictRows_no_subscriber_kept_then_issue(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.no_subscriber_kept_then_issue")
}

func TestLean_ConflictRows_no_claim_to_issue(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.no_claim_to_issue")
}

func TestLean_ConflictRows_released_delivers_and_starts(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.released_delivers_and_starts")
}

func TestLean_ConflictRows_paused_to_issue(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.paused_to_issue")
}

func TestLean_ConflictRows_paused_with_controller_to_issue(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.paused_with_controller_to_issue")
}

func TestLean_ConflictRows_paused_controller_first_never_published(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.paused_controller_first_never_published")
}

func TestLean_ConflictRows_paused_owner_first_to_issue(t *testing.T) {
	conflictRows.Check(t, "Notice.ConflictRows.paused_owner_first_to_issue")
}

var expiryRows = leanlink.NewTheorems(project, "Cores.Notice.ExpiryRows",
	"Notice.ExpiryRows.dead_letter_in_time", "Notice.ExpiryRows.dead_letter_by_existing_rules",
	"Notice.ExpiryRows.envoy_down_bound", "Notice.ExpiryRows.late_dead_letter_no_change",
	"Notice.ExpiryRows.taken_before_expiry", "Notice.ExpiryRows.controller_dead_letter",
	"Notice.ExpiryRows.taken_at_controller", "Notice.ExpiryRows.dead_letter_while_awaiting",
	"Notice.ExpiryRows.holder_receipt_ends", "Notice.ExpiryRows.holder_dead_letter_to_issue",
	"Notice.ExpiryRows.republish_keeps_time_left", "Notice.ExpiryRows.no_publish_without_keep_left",
	"Notice.ExpiryRows.controller_republish_keeps_time_left", "Notice.ExpiryRows.grain_boundary")

func TestLean_ExpiryRows_dead_letter_in_time(t *testing.T) {
	expiryRows.Check(t, "Notice.ExpiryRows.dead_letter_in_time")
}

func TestLean_ExpiryRows_dead_letter_by_existing_rules(t *testing.T) {
	expiryRows.Check(t, "Notice.ExpiryRows.dead_letter_by_existing_rules")
}

func TestLean_ExpiryRows_envoy_down_bound(t *testing.T) {
	expiryRows.Check(t, "Notice.ExpiryRows.envoy_down_bound")
}

func TestLean_ExpiryRows_late_dead_letter_no_change(t *testing.T) {
	expiryRows.Check(t, "Notice.ExpiryRows.late_dead_letter_no_change")
}

func TestLean_ExpiryRows_taken_before_expiry(t *testing.T) {
	expiryRows.Check(t, "Notice.ExpiryRows.taken_before_expiry")
}

func TestLean_ExpiryRows_controller_dead_letter(t *testing.T) {
	expiryRows.Check(t, "Notice.ExpiryRows.controller_dead_letter")
}

func TestLean_ExpiryRows_taken_at_controller(t *testing.T) {
	expiryRows.Check(t, "Notice.ExpiryRows.taken_at_controller")
}

func TestLean_ExpiryRows_dead_letter_while_awaiting(t *testing.T) {
	expiryRows.Check(t, "Notice.ExpiryRows.dead_letter_while_awaiting")
}

func TestLean_ExpiryRows_holder_receipt_ends(t *testing.T) {
	expiryRows.Check(t, "Notice.ExpiryRows.holder_receipt_ends")
}

func TestLean_ExpiryRows_holder_dead_letter_to_issue(t *testing.T) {
	expiryRows.Check(t, "Notice.ExpiryRows.holder_dead_letter_to_issue")
}

func TestLean_ExpiryRows_republish_keeps_time_left(t *testing.T) {
	expiryRows.Check(t, "Notice.ExpiryRows.republish_keeps_time_left")
}

func TestLean_ExpiryRows_no_publish_without_keep_left(t *testing.T) {
	expiryRows.Check(t, "Notice.ExpiryRows.no_publish_without_keep_left")
}

func TestLean_ExpiryRows_controller_republish_keeps_time_left(t *testing.T) {
	expiryRows.Check(t, "Notice.ExpiryRows.controller_republish_keeps_time_left")
}

func TestLean_ExpiryRows_grain_boundary(t *testing.T) {
	expiryRows.Check(t, "Notice.ExpiryRows.grain_boundary")
}

var exactlyOne = leanlink.NewTheorems(project, "Cores.Notice.ExactlyOne",
	"Notice.ExactlyOne.two_clock_case", "Notice.ExactlyOne.at_once_two_clock",
	"Notice.ExactlyOne.controller_two_clock_case", "Notice.ExactlyOne.at_once_two_clock_ctl")

func TestLean_ExactlyOne_two_clock_case(t *testing.T) {
	exactlyOne.Check(t, "Notice.ExactlyOne.two_clock_case")
}

func TestLean_ExactlyOne_at_once_two_clock(t *testing.T) {
	exactlyOne.Check(t, "Notice.ExactlyOne.at_once_two_clock")
}

func TestLean_ExactlyOne_controller_two_clock_case(t *testing.T) {
	exactlyOne.Check(t, "Notice.ExactlyOne.controller_two_clock_case")
}

func TestLean_ExactlyOne_at_once_two_clock_ctl(t *testing.T) {
	exactlyOne.Check(t, "Notice.ExactlyOne.at_once_two_clock_ctl")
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
	e1KeepClock               = fault("E1KeepClock", "refutes_taken", "control_taken")
	e2ShortBound              = fault("E2ShortBound", "refutes_taken", "control_taken")
	e3ExpiredTwice            = fault("E3ExpiredTwice", "refutes_late", "control_late")
	e4ControllerKeepClock     = fault("E4ControllerKeepClock")
	t1TakeIgnored             = fault("T1TakeIgnored")
	a1MoveWhileAwaiting       = fault("A1MoveWhileAwaiting")
	h1HolderReached           = fault("H1HolderReached", "refutes_reach", "control_reach")
	k1FullKeepRepublish       = fault("K1FullKeepRepublish", "control_no_publish", "refutes_ctl",
		"control_ctl")
	g1SubGrainKeep      = fault("G1SubGrainKeep", "control_floor")
	c4ControllerCarries = fault("C4ControllerCarries", "control_delivered", "control_upgrade")
	d1DoubleAlert       = fault("D1DoubleAlert", "refutes_held")
	k2RunnerKeepAsGiven = fault("K2RunnerKeepAsGiven", "control_at_step")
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

func TestLean_Faults_E1KeepClock_refutes(t *testing.T) {
	e1KeepClock.Check(t, "Notice.Faults.E1KeepClock.refutes")
}

func TestLean_Faults_E1KeepClock_control(t *testing.T) {
	e1KeepClock.Check(t, "Notice.Faults.E1KeepClock.control")
}

func TestLean_Faults_E1KeepClock_refutes_taken(t *testing.T) {
	e1KeepClock.Check(t, "Notice.Faults.E1KeepClock.refutes_taken")
}

func TestLean_Faults_E1KeepClock_control_taken(t *testing.T) {
	e1KeepClock.Check(t, "Notice.Faults.E1KeepClock.control_taken")
}

func TestLean_Faults_E2ShortBound_refutes(t *testing.T) {
	e2ShortBound.Check(t, "Notice.Faults.E2ShortBound.refutes")
}

func TestLean_Faults_E2ShortBound_control(t *testing.T) {
	e2ShortBound.Check(t, "Notice.Faults.E2ShortBound.control")
}

func TestLean_Faults_E2ShortBound_refutes_taken(t *testing.T) {
	e2ShortBound.Check(t, "Notice.Faults.E2ShortBound.refutes_taken")
}

func TestLean_Faults_E2ShortBound_control_taken(t *testing.T) {
	e2ShortBound.Check(t, "Notice.Faults.E2ShortBound.control_taken")
}

func TestLean_Faults_E3ExpiredTwice_refutes(t *testing.T) {
	e3ExpiredTwice.Check(t, "Notice.Faults.E3ExpiredTwice.refutes")
}

func TestLean_Faults_E3ExpiredTwice_control(t *testing.T) {
	e3ExpiredTwice.Check(t, "Notice.Faults.E3ExpiredTwice.control")
}

func TestLean_Faults_E3ExpiredTwice_refutes_late(t *testing.T) {
	e3ExpiredTwice.Check(t, "Notice.Faults.E3ExpiredTwice.refutes_late")
}

func TestLean_Faults_E3ExpiredTwice_control_late(t *testing.T) {
	e3ExpiredTwice.Check(t, "Notice.Faults.E3ExpiredTwice.control_late")
}

func TestLean_Faults_E4ControllerKeepClock_refutes(t *testing.T) {
	e4ControllerKeepClock.Check(t, "Notice.Faults.E4ControllerKeepClock.refutes")
}

func TestLean_Faults_E4ControllerKeepClock_control(t *testing.T) {
	e4ControllerKeepClock.Check(t, "Notice.Faults.E4ControllerKeepClock.control")
}

func TestLean_Faults_T1TakeIgnored_refutes(t *testing.T) {
	t1TakeIgnored.Check(t, "Notice.Faults.T1TakeIgnored.refutes")
}

func TestLean_Faults_T1TakeIgnored_control(t *testing.T) {
	t1TakeIgnored.Check(t, "Notice.Faults.T1TakeIgnored.control")
}

func TestLean_Faults_A1MoveWhileAwaiting_refutes(t *testing.T) {
	a1MoveWhileAwaiting.Check(t, "Notice.Faults.A1MoveWhileAwaiting.refutes")
}

func TestLean_Faults_A1MoveWhileAwaiting_control(t *testing.T) {
	a1MoveWhileAwaiting.Check(t, "Notice.Faults.A1MoveWhileAwaiting.control")
}

func TestLean_Faults_H1HolderReached_refutes(t *testing.T) {
	h1HolderReached.Check(t, "Notice.Faults.H1HolderReached.refutes")
}

func TestLean_Faults_H1HolderReached_control(t *testing.T) {
	h1HolderReached.Check(t, "Notice.Faults.H1HolderReached.control")
}

func TestLean_Faults_H1HolderReached_refutes_reach(t *testing.T) {
	h1HolderReached.Check(t, "Notice.Faults.H1HolderReached.refutes_reach")
}

func TestLean_Faults_H1HolderReached_control_reach(t *testing.T) {
	h1HolderReached.Check(t, "Notice.Faults.H1HolderReached.control_reach")
}

func TestLean_Faults_K1FullKeepRepublish_refutes(t *testing.T) {
	k1FullKeepRepublish.Check(t, "Notice.Faults.K1FullKeepRepublish.refutes")
}

func TestLean_Faults_K1FullKeepRepublish_control(t *testing.T) {
	k1FullKeepRepublish.Check(t, "Notice.Faults.K1FullKeepRepublish.control")
}

func TestLean_Faults_K1FullKeepRepublish_control_no_publish(t *testing.T) {
	k1FullKeepRepublish.Check(t, "Notice.Faults.K1FullKeepRepublish.control_no_publish")
}

func TestLean_Faults_K1FullKeepRepublish_refutes_ctl(t *testing.T) {
	k1FullKeepRepublish.Check(t, "Notice.Faults.K1FullKeepRepublish.refutes_ctl")
}

func TestLean_Faults_K1FullKeepRepublish_control_ctl(t *testing.T) {
	k1FullKeepRepublish.Check(t, "Notice.Faults.K1FullKeepRepublish.control_ctl")
}

func TestLean_Faults_G1SubGrainKeep_refutes(t *testing.T) {
	g1SubGrainKeep.Check(t, "Notice.Faults.G1SubGrainKeep.refutes")
}

func TestLean_Faults_G1SubGrainKeep_control(t *testing.T) {
	g1SubGrainKeep.Check(t, "Notice.Faults.G1SubGrainKeep.control")
}

func TestLean_Faults_G1SubGrainKeep_control_floor(t *testing.T) {
	g1SubGrainKeep.Check(t, "Notice.Faults.G1SubGrainKeep.control_floor")
}

func TestLean_Faults_C4ControllerCarries_refutes(t *testing.T) {
	c4ControllerCarries.Check(t, "Notice.Faults.C4ControllerCarries.refutes")
}

func TestLean_Faults_C4ControllerCarries_control(t *testing.T) {
	c4ControllerCarries.Check(t, "Notice.Faults.C4ControllerCarries.control")
}

func TestLean_Faults_C4ControllerCarries_control_delivered(t *testing.T) {
	c4ControllerCarries.Check(t, "Notice.Faults.C4ControllerCarries.control_delivered")
}

func TestLean_Faults_C4ControllerCarries_control_upgrade(t *testing.T) {
	c4ControllerCarries.Check(t, "Notice.Faults.C4ControllerCarries.control_upgrade")
}

func TestLean_Faults_D1DoubleAlert_refutes(t *testing.T) {
	d1DoubleAlert.Check(t, "Notice.Faults.D1DoubleAlert.refutes")
}

func TestLean_Faults_D1DoubleAlert_refutes_held(t *testing.T) {
	d1DoubleAlert.Check(t, "Notice.Faults.D1DoubleAlert.refutes_held")
}

func TestLean_Faults_D1DoubleAlert_control(t *testing.T) {
	d1DoubleAlert.Check(t, "Notice.Faults.D1DoubleAlert.control")
}

func TestLean_Faults_K2RunnerKeepAsGiven_refutes(t *testing.T) {
	k2RunnerKeepAsGiven.Check(t, "Notice.Faults.K2RunnerKeepAsGiven.refutes")
}

func TestLean_Faults_K2RunnerKeepAsGiven_control(t *testing.T) {
	k2RunnerKeepAsGiven.Check(t, "Notice.Faults.K2RunnerKeepAsGiven.control")
}

func TestLean_Faults_K2RunnerKeepAsGiven_control_at_step(t *testing.T) {
	k2RunnerKeepAsGiven.Check(t, "Notice.Faults.K2RunnerKeepAsGiven.control_at_step")
}

var carrierProofs = leanlink.NewTheorems(project, "Cores.Notice.Carrier",
	"Notice.controller_not_startable", "Notice.carrier_failure_feeds_outage")

func TestLean_controller_not_startable(t *testing.T) {
	carrierProofs.Check(t, "Notice.controller_not_startable")
}

func TestLean_carrier_failure_feeds_outage(t *testing.T) {
	carrierProofs.Check(t, "Notice.carrier_failure_feeds_outage")
}

var c5ControllerStarts = leanlink.NewTheorems(project, "Cores.Notice.Faults.C5ControllerStarts",
	"Notice.Faults.C5ControllerStarts.refutes", "Notice.Faults.C5ControllerStarts.control")

func TestLean_Faults_C5ControllerStarts_refutes(t *testing.T) {
	c5ControllerStarts.Check(t, "Notice.Faults.C5ControllerStarts.refutes")
}

func TestLean_Faults_C5ControllerStarts_control(t *testing.T) {
	c5ControllerStarts.Check(t, "Notice.Faults.C5ControllerStarts.control")
}

var o1CarrierFailureDropped = leanlink.NewTheorems(project, "Cores.Notice.Faults.O1CarrierFailureDropped",
	"Notice.Faults.O1CarrierFailureDropped.refutes", "Notice.Faults.O1CarrierFailureDropped.control")

func TestLean_Faults_O1CarrierFailureDropped_refutes(t *testing.T) {
	o1CarrierFailureDropped.Check(t, "Notice.Faults.O1CarrierFailureDropped.refutes")
}

func TestLean_Faults_O1CarrierFailureDropped_control(t *testing.T) {
	o1CarrierFailureDropped.Check(t, "Notice.Faults.O1CarrierFailureDropped.control")
}
