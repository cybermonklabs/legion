//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var proofs = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Daemon.TableProofs", Names: []string{
	"Daemon.obligation_created", "Daemon.obligation_kept", "Daemon.outage_item_holds", "Daemon.deadline_met",
	"Daemon.owner_told_at_check", "Daemon.effects_emitted", "Daemon.notice_discharge", "Daemon.deadline_met_int64",
	"Daemon.alert_once",
}}

func TestLean_obligation_created(t *testing.T)  { proofs.Check(t, "Daemon.obligation_created") }
func TestLean_obligation_kept(t *testing.T)     { proofs.Check(t, "Daemon.obligation_kept") }
func TestLean_outage_item_holds(t *testing.T)   { proofs.Check(t, "Daemon.outage_item_holds") }
func TestLean_deadline_met(t *testing.T)        { proofs.Check(t, "Daemon.deadline_met") }
func TestLean_owner_told_at_check(t *testing.T) { proofs.Check(t, "Daemon.owner_told_at_check") }
func TestLean_effects_emitted(t *testing.T)     { proofs.Check(t, "Daemon.effects_emitted") }
func TestLean_notice_discharge(t *testing.T)    { proofs.Check(t, "Daemon.notice_discharge") }
func TestLean_deadline_met_int64(t *testing.T)  { proofs.Check(t, "Daemon.deadline_met_int64") }
func TestLean_alert_once(t *testing.T)          { proofs.Check(t, "Daemon.alert_once") }

var witnesses = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Daemon.TableWitnesses", Names: []string{
	"Daemon.Witness.everyPoint_reached", "Daemon.Witness.wakeAtWorkPoint_tells_no_one",
	"Daemon.Witness.endings_reached", "Daemon.Witness.pastAllowance_breaks_deadline",
	"Daemon.Witness.outageWrap_reached", "Daemon.Witness.itemThenNew_reached",
	"Daemon.Witness.restartInItem_kept", "Daemon.Witness.eachKind_closed",
	"Daemon.Witness.wrapped_ask_outside_bound",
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

func TestLean_outageWrap_reached(t *testing.T) {
	witnesses.Check(t, "Daemon.Witness.outageWrap_reached")
}

func TestLean_itemThenNew_reached(t *testing.T) {
	witnesses.Check(t, "Daemon.Witness.itemThenNew_reached")
}

func TestLean_restartInItem_kept(t *testing.T) {
	witnesses.Check(t, "Daemon.Witness.restartInItem_kept")
}

func TestLean_eachKind_closed(t *testing.T) { witnesses.Check(t, "Daemon.Witness.eachKind_closed") }

func TestLean_wrapped_ask_outside_bound(t *testing.T) {
	witnesses.Check(t, "Daemon.Witness.wrapped_ask_outside_bound")
}

var technicalReads = leanlink.NewTheorems("../../lean", "Cores.Daemon.TableTechnicalRead",
	"Daemon.technical_read_opens",
	"Daemon.technical_read_retries",
	"Daemon.technical_read_never_escalates",
	"Daemon.technical_read_work_point",
	"Daemon.technical_read_routes_before_retry",
	"Daemon.technical_read_retry_keeps_normal",
	"Daemon.normal_retry_points_step",
	"Daemon.normal_retry_points_reachable",
	"Daemon.TechnicalReadWitness.fabricated_retry_point_is_excluded",
	"Daemon.TechnicalReadWitness.standalone_unknown_kind_is_normal",
	"Daemon.TechnicalReadWitness.held_review_retries_same_episode",
	"Daemon.TechnicalReadWitness.resumed_review_expires_same_episode",
	"Daemon.TechnicalReadWitness.clean_expiry_notice_plant",
	"Daemon.TechnicalReadWitness.retry_request_dropped_plant")

var technicalReadRoute = leanlink.NewTheorems("../../lean", "Cores.Daemon.TechnicalReadRouteWitness",
	"Daemon.TechnicalReadRouteWitness.route_omission_plant",
	"Daemon.TechnicalReadRouteWitness.owner_check_instead_of_retry_plant",
	"Daemon.TechnicalReadRouteWitness.foreign_pull_loader_plant",
	"Daemon.TechnicalReadRouteWitness.reversed_migration_site_plant",
	"Daemon.TechnicalReadRouteWitness.generic_reviewer_topic_plant")

func TestLean_TechnicalReadRoute(t *testing.T) {
	for _, name := range technicalReadRoute.Names {
		t.Run(name, func(t *testing.T) { technicalReadRoute.Check(t, name) })
	}
}

func TestLean_TechnicalReadTable(t *testing.T) {
	for _, name := range technicalReads.Names {
		t.Run(name, func(t *testing.T) { technicalReads.Check(t, name) })
	}
}

// faultChecks are the planted faults: each module holds a faulted step and the theorem that refutes
// one of the copy's theorems for it by a concrete sequence.
var faultChecks = map[string]*leanlink.Theorems{}

func fault(module, theorem string) *leanlink.Theorems {
	th := &leanlink.Theorems{Project: "../../lean", Module: "Cores.Daemon.Faults." + module,
		Names: []string{"Daemon.Faults." + theorem}}
	faultChecks[theorem] = th
	return th
}

var (
	_ = fault("DropOnRestart", "drop_on_restart_breaks_obligation_kept")
	_ = fault("MoveDeadline", "move_deadline_breaks_obligation_kept")
	_ = fault("MootAnyBy", "moot_any_by_breaks_obligation_kept")
	_ = fault("PruneUnended", "prune_unended_breaks_obligation_kept")
	_ = fault("AcceptCloseNeverOpened", "accept_close_never_opened_breaks_obligation_kept")
	_ = fault("KeepEnded", "keep_ended_breaks_obligation_kept")
	_ = fault("KeepEnded", "keep_ended_valid")
	_ = fault("RepeatOpen", "repeat_open_breaks_obligation_created")
	_ = fault("AcceptInvalidOpen", "accept_invalid_open_breaks_obligation_created")
	_ = fault("DropPointRequests", "drop_point_requests_breaks_obligation_created")
	_ = fault("EndItemEarly", "end_item_early_breaks_outage_item_holds")
	_ = fault("LateOutagePoint", "late_outage_point_breaks_deadline_met")
	_ = fault("TellAtWorkPoint", "tell_at_work_point_breaks_owner_told_at_check")
	_ = fault("TellBeforeWorkPoint", "tell_before_work_point_breaks_owner_told_at_check")
	_ = fault("DropWorkPoint", "drop_work_point_breaks_effects_emitted")
	_ = fault("DropOwnerNotice", "drop_owner_notice_breaks_effects_emitted")
	_ = fault("DropAlert", "drop_alert_breaks_effects_emitted")
	_ = fault("DropOutageJoin", "drop_outage_join_breaks_effects_emitted")
	_ = fault("IgnoreBadMoot", "ignore_bad_moot_breaks_obligation_kept")
	_ = fault("NoticeDischarge", "close_breaks_notice_discharge")
	_ = fault("NoticeDischarge", "publish_breaks_notice_discharge")
	_ = fault("AcceptInvalidOutcome", "accept_invalid_outcome_breaks_kept")
	_ = fault("OutageEndWhileOpen", "outage_end_while_open_breaks_outage_item_holds")
	_ = fault("OutageEndWhileOpen", "outage_end_while_open_valid")
	_ = fault("OutageForgotOnRestart", "forgot_on_restart_breaks_outage_item_holds")
	_ = fault("OutageForgotOnRestart", "forgot_on_restart_breaks_obligation_kept")
	_ = fault("OutageForgotOnRestart", "forgot_on_restart_valid")
	_ = fault("OutageDoNothing", "do_nothing_breaks_outage_item_holds")
	_ = fault("OutageDoNothing", "do_nothing_valid")
	_ = fault("NoticeDischarge", "close_breaks_obligation_kept")
	_ = fault("NoticeDischarge", "publish_breaks_obligation_kept")
	_ = fault("NoticeDischarge", "notice_faults_valid")
	_ = fault("OutageEndWhileOpen", "outage_end_while_open_breaks_effects_emitted")
	_ = fault("ExtraJoin", "extra_join_breaks_effects_emitted")
	_ = fault("ExtraJoin", "extra_join_valid")
)

func checkFault(t *testing.T, theorem string) {
	t.Helper()
	th := faultChecks[theorem]
	th.Check(t, th.Names[0])
}

func TestLean_drop_on_restart_breaks_obligation_kept(t *testing.T) {
	checkFault(t, "drop_on_restart_breaks_obligation_kept")
}

func TestLean_move_deadline_breaks_obligation_kept(t *testing.T) {
	checkFault(t, "move_deadline_breaks_obligation_kept")
}

func TestLean_moot_any_by_breaks_obligation_kept(t *testing.T) {
	checkFault(t, "moot_any_by_breaks_obligation_kept")
}

func TestLean_prune_unended_breaks_obligation_kept(t *testing.T) {
	checkFault(t, "prune_unended_breaks_obligation_kept")
}

func TestLean_accept_close_never_opened_breaks_obligation_kept(t *testing.T) {
	checkFault(t, "accept_close_never_opened_breaks_obligation_kept")
}

func TestLean_keep_ended_breaks_obligation_kept(t *testing.T) {
	checkFault(t, "keep_ended_breaks_obligation_kept")
}

func TestLean_keep_ended_valid(t *testing.T) {
	checkFault(t, "keep_ended_valid")
}

func TestLean_repeat_open_breaks_obligation_created(t *testing.T) {
	checkFault(t, "repeat_open_breaks_obligation_created")
}

func TestLean_accept_invalid_open_breaks_obligation_created(t *testing.T) {
	checkFault(t, "accept_invalid_open_breaks_obligation_created")
}

func TestLean_drop_point_requests_breaks_obligation_created(t *testing.T) {
	checkFault(t, "drop_point_requests_breaks_obligation_created")
}

func TestLean_end_item_early_breaks_outage_item_holds(t *testing.T) {
	checkFault(t, "end_item_early_breaks_outage_item_holds")
}

func TestLean_late_outage_point_breaks_deadline_met(t *testing.T) {
	checkFault(t, "late_outage_point_breaks_deadline_met")
}

func TestLean_tell_at_work_point_breaks_owner_told_at_check(t *testing.T) {
	checkFault(t, "tell_at_work_point_breaks_owner_told_at_check")
}

func TestLean_tell_before_work_point_breaks_owner_told_at_check(t *testing.T) {
	checkFault(t, "tell_before_work_point_breaks_owner_told_at_check")
}

func TestLean_drop_work_point_breaks_effects_emitted(t *testing.T) {
	checkFault(t, "drop_work_point_breaks_effects_emitted")
}

func TestLean_drop_owner_notice_breaks_effects_emitted(t *testing.T) {
	checkFault(t, "drop_owner_notice_breaks_effects_emitted")
}

func TestLean_drop_alert_breaks_effects_emitted(t *testing.T) {
	checkFault(t, "drop_alert_breaks_effects_emitted")
}

func TestLean_drop_outage_join_breaks_effects_emitted(t *testing.T) {
	checkFault(t, "drop_outage_join_breaks_effects_emitted")
}

func TestLean_ignore_bad_moot_breaks_obligation_kept(t *testing.T) {
	checkFault(t, "ignore_bad_moot_breaks_obligation_kept")
}

func TestLean_close_breaks_notice_discharge(t *testing.T) {
	checkFault(t, "close_breaks_notice_discharge")
}

func TestLean_publish_breaks_notice_discharge(t *testing.T) {
	checkFault(t, "publish_breaks_notice_discharge")
}

func TestLean_accept_invalid_outcome_breaks_kept(t *testing.T) {
	checkFault(t, "accept_invalid_outcome_breaks_kept")
}

func TestLean_outage_end_while_open_breaks_outage_item_holds(t *testing.T) {
	checkFault(t, "outage_end_while_open_breaks_outage_item_holds")
}

func TestLean_outage_end_while_open_valid(t *testing.T) {
	checkFault(t, "outage_end_while_open_valid")
}

func TestLean_forgot_on_restart_breaks_outage_item_holds(t *testing.T) {
	checkFault(t, "forgot_on_restart_breaks_outage_item_holds")
}

func TestLean_forgot_on_restart_breaks_obligation_kept(t *testing.T) {
	checkFault(t, "forgot_on_restart_breaks_obligation_kept")
}

func TestLean_forgot_on_restart_valid(t *testing.T) {
	checkFault(t, "forgot_on_restart_valid")
}

func TestLean_do_nothing_breaks_outage_item_holds(t *testing.T) {
	checkFault(t, "do_nothing_breaks_outage_item_holds")
}

func TestLean_do_nothing_valid(t *testing.T) {
	checkFault(t, "do_nothing_valid")
}

func TestLean_close_breaks_obligation_kept(t *testing.T) {
	checkFault(t, "close_breaks_obligation_kept")
}

func TestLean_publish_breaks_obligation_kept(t *testing.T) {
	checkFault(t, "publish_breaks_obligation_kept")
}

func TestLean_notice_faults_valid(t *testing.T) {
	checkFault(t, "notice_faults_valid")
}

func TestLean_outage_end_while_open_breaks_effects_emitted(t *testing.T) {
	checkFault(t, "outage_end_while_open_breaks_effects_emitted")
}

func TestLean_extra_join_breaks_effects_emitted(t *testing.T) {
	checkFault(t, "extra_join_breaks_effects_emitted")
}

func TestLean_extra_join_valid(t *testing.T) {
	checkFault(t, "extra_join_valid")
}
