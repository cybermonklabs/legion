//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var (
	codecLaws         = leanlink.NewTheorems(leanProject, "Cores.Close.Codec", "Close.Rules.facts_get_put", "Close.Rules.wait_get_put")
	dropsUnknownFault = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.DropsUnknown",
		"Close.Faults.DropsUnknown.refutes", "Close.Faults.DropsUnknown.control")
	readBeforeEntryFault = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.ReadBeforeEntry",
		"Close.Faults.ReadBeforeEntry.refutes", "Close.Faults.ReadBeforeEntry.control")
	personsCloseFault = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.PersonsClose",
		"Close.Faults.PersonsClose.refutes_reads_facts_only", "Close.Faults.PersonsClose.refutes_sound",
		"Close.Faults.PersonsClose.control")
	doors = leanlink.NewTheorems(leanProject, "Cores.Close.Doors",
		"Close.Doors.doors_sound", "Close.Doors.doors_done_means",
		"Close.Doors.Cases.stamp_changes_status_writer", "Close.Doors.Cases.named_done_needs_initiator",
		"Close.Doors.Cases.unnamed_done_allows_any_person",
		"Close.Doors.Cases.named_wait_does_not_restrict_other_statuses", "Close.Doors.Cases.held_change_keeps_request_wait")
	architectsParkFault = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.ArchitectsPark",
		"Close.Faults.ArchitectsPark.refutes", "Close.Faults.ArchitectsPark.control",
		"Close.Faults.ArchitectsPark.stopped_merge_enters_verifying",
		"Close.Faults.ArchitectsPark.stopped_merge_waits_and_rechecks",
		"Close.Faults.ArchitectsPark.stopped_merge_needs_own_merge_and_row",
		"Close.Faults.ArchitectsPark.parks_and_architect_done_do_not_take_stopped_merge")
	outsideSessionPersonFault = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.OutsideSessionPerson",
		"Close.Faults.OutsideSessionPerson.refutes", "Close.Faults.OutsideSessionPerson.control",
		"Close.Faults.OutsideSessionPerson.unstamped_owner_refutes",
		"Close.Faults.OutsideSessionPerson.unstamped_owner_control")
	controllerParkFault = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.ControllerPark",
		"Close.Faults.ControllerPark.refutes", "Close.Faults.ControllerPark.control")
	mergeClosesFault = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.MergeCloses",
		"Close.Faults.MergeCloses.refutes", "Close.Faults.MergeCloses.refutes_lingering", "Close.Faults.MergeCloses.control")
	rulesGuarantee = leanlink.NewTheorems(leanProject, "Cores.Close.RulesGuarantee", "Close.Rules.ruled_sound", "Close.Rules.ruled_every_agreed_check_passed", "Close.Rules.ruled_reads_facts_only", "Close.Rules.ruled_tells_once", "Close.Rules.loaded_reads_count", "Close.Rules.fresh_needs_loaded", "Close.Rules.migrated_loaded", "Close.Rules.migrated_stamps", "Close.Rules.migrated_keeps", "Close.Rules.migrated_keeps_reads", "Close.Rules.migrated_once")
	ruleCases      = leanlink.NewTheorems(leanProject, "Cores.Close.RuleCases", "Close.RuleCases.case_clean", "Close.RuleCases.case_unlisted", "Close.RuleCases.case_unlisted_told", "Close.RuleCases.case_null", "Close.RuleCases.case_time_only", "Close.RuleCases.case_migrated", "Close.RuleCases.case_assessment_open", "Close.RuleCases.case_assessment_replaced", "Close.RuleCases.case_check_reason", "Close.RuleCases.case_check_reason_answered", "Close.RuleCases.case_production_row_off")
	ruleFaults     = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.RuleFaults", "Close.Faults.RuleFaults.Unlisted.refutes", "Close.Faults.RuleFaults.Unlisted.control", "Close.Faults.RuleFaults.Null.refutes", "Close.Faults.RuleFaults.Null.control", "Close.Faults.RuleFaults.TimeOnly.refutes", "Close.Faults.RuleFaults.TimeOnly.control", "Close.Faults.RuleFaults.Prefiltered.refutes", "Close.Faults.RuleFaults.Prefiltered.control", "Close.Faults.RuleFaults.CheckReason.refutes", "Close.Faults.RuleFaults.CheckReason.control", "Close.Faults.RuleFaults.TellEvery.refutes", "Close.Faults.RuleFaults.TellEvery.control", "Close.Faults.RuleFaults.EntryMissing.refutes", "Close.Faults.RuleFaults.EntryMissing.control", "Close.Faults.RuleFaults.EntryGenerationless.refutes", "Close.Faults.RuleFaults.EntryGenerationless.control", "Close.Faults.RuleFaults.EntryOtherGeneration.refutes", "Close.Faults.RuleFaults.EntryOtherGeneration.control", "Close.Faults.RuleFaults.MigrationRestamps.refutes", "Close.Faults.RuleFaults.MigrationRestamps.control", "Close.Faults.RuleFaults.MigrationZeroOnly.refutes", "Close.Faults.RuleFaults.MigrationZeroOnly.control")
)

func TestLean_facts_get_put(t *testing.T) { codecLaws.Check(t, "Close.Rules.facts_get_put") }
func TestLean_wait_get_put(t *testing.T)  { codecLaws.Check(t, "Close.Rules.wait_get_put") }

func TestLean_drops_unknown_refutes(t *testing.T) {
	dropsUnknownFault.Check(t, "Close.Faults.DropsUnknown.refutes")
}
func TestLean_drops_unknown_control(t *testing.T) {
	dropsUnknownFault.Check(t, "Close.Faults.DropsUnknown.control")
}
func TestLean_read_before_entry_refutes(t *testing.T) {
	readBeforeEntryFault.Check(t, "Close.Faults.ReadBeforeEntry.refutes")
}
func TestLean_read_before_entry_control(t *testing.T) {
	readBeforeEntryFault.Check(t, "Close.Faults.ReadBeforeEntry.control")
}
func TestLean_persons_close_refutes_reads_facts_only(t *testing.T) {
	personsCloseFault.Check(t, "Close.Faults.PersonsClose.refutes_reads_facts_only")
}
func TestLean_persons_close_refutes_sound(t *testing.T) {
	personsCloseFault.Check(t, "Close.Faults.PersonsClose.refutes_sound")
}
func TestLean_persons_close_control(t *testing.T) {
	personsCloseFault.Check(t, "Close.Faults.PersonsClose.control")
}

func TestLean_doors_sound(t *testing.T)      { doors.Check(t, "Close.Doors.doors_sound") }
func TestLean_doors_done_means(t *testing.T) { doors.Check(t, "Close.Doors.doors_done_means") }

func TestLean_stamp_changes_status_writer(t *testing.T) {
	doors.Check(t, "Close.Doors.Cases.stamp_changes_status_writer")
}
func TestLean_named_done_needs_initiator(t *testing.T) {
	doors.Check(t, "Close.Doors.Cases.named_done_needs_initiator")
}
func TestLean_unnamed_done_allows_any_person(t *testing.T) {
	doors.Check(t, "Close.Doors.Cases.unnamed_done_allows_any_person")
}
func TestLean_named_wait_does_not_restrict_other_statuses(t *testing.T) {
	doors.Check(t, "Close.Doors.Cases.named_wait_does_not_restrict_other_statuses")
}
func TestLean_held_change_keeps_request_wait(t *testing.T) {
	doors.Check(t, "Close.Doors.Cases.held_change_keeps_request_wait")
}

func TestLean_architects_park_refutes(t *testing.T) {
	architectsParkFault.Check(t, "Close.Faults.ArchitectsPark.refutes")
}
func TestLean_architects_park_control(t *testing.T) {
	architectsParkFault.Check(t, "Close.Faults.ArchitectsPark.control")
}
func TestLean_stopped_merge_enters_verifying(t *testing.T) {
	architectsParkFault.Check(t, "Close.Faults.ArchitectsPark.stopped_merge_enters_verifying")
}
func TestLean_stopped_merge_waits_and_rechecks(t *testing.T) {
	architectsParkFault.Check(t, "Close.Faults.ArchitectsPark.stopped_merge_waits_and_rechecks")
}
func TestLean_stopped_merge_needs_own_merge_and_row(t *testing.T) {
	architectsParkFault.Check(t, "Close.Faults.ArchitectsPark.stopped_merge_needs_own_merge_and_row")
}
func TestLean_parks_and_architect_done_do_not_take_stopped_merge(t *testing.T) {
	architectsParkFault.Check(t, "Close.Faults.ArchitectsPark.parks_and_architect_done_do_not_take_stopped_merge")
}
func TestLean_outside_session_person_refutes(t *testing.T) {
	outsideSessionPersonFault.Check(t, "Close.Faults.OutsideSessionPerson.refutes")
}
func TestLean_outside_session_person_control(t *testing.T) {
	outsideSessionPersonFault.Check(t, "Close.Faults.OutsideSessionPerson.control")
}
func TestLean_unstamped_owner_refutes(t *testing.T) {
	outsideSessionPersonFault.Check(t, "Close.Faults.OutsideSessionPerson.unstamped_owner_refutes")
}
func TestLean_unstamped_owner_control(t *testing.T) {
	outsideSessionPersonFault.Check(t, "Close.Faults.OutsideSessionPerson.unstamped_owner_control")
}
func TestLean_controller_park_refutes(t *testing.T) {
	controllerParkFault.Check(t, "Close.Faults.ControllerPark.refutes")
}
func TestLean_controller_park_control(t *testing.T) {
	controllerParkFault.Check(t, "Close.Faults.ControllerPark.control")
}
func TestLean_merge_closes_refutes(t *testing.T) {
	mergeClosesFault.Check(t, "Close.Faults.MergeCloses.refutes")
}
func TestLean_merge_closes_refutes_lingering(t *testing.T) {
	mergeClosesFault.Check(t, "Close.Faults.MergeCloses.refutes_lingering")
}
func TestLean_merge_closes_control(t *testing.T) {
	mergeClosesFault.Check(t, "Close.Faults.MergeCloses.control")
}

func TestLean_ruled_sound(t *testing.T) { rulesGuarantee.Check(t, "Close.Rules.ruled_sound") }
func TestLean_ruled_every_agreed_check_passed(t *testing.T) {
	rulesGuarantee.Check(t, "Close.Rules.ruled_every_agreed_check_passed")
}
func TestLean_ruled_reads_facts_only(t *testing.T) {
	rulesGuarantee.Check(t, "Close.Rules.ruled_reads_facts_only")
}
func TestLean_ruled_tells_once(t *testing.T) { rulesGuarantee.Check(t, "Close.Rules.ruled_tells_once") }
func TestLean_loaded_reads_count(t *testing.T) {
	rulesGuarantee.Check(t, "Close.Rules.loaded_reads_count")
}
func TestLean_fresh_needs_loaded(t *testing.T) {
	rulesGuarantee.Check(t, "Close.Rules.fresh_needs_loaded")
}
func TestLean_migrated_loaded(t *testing.T) { rulesGuarantee.Check(t, "Close.Rules.migrated_loaded") }
func TestLean_migrated_stamps(t *testing.T) { rulesGuarantee.Check(t, "Close.Rules.migrated_stamps") }
func TestLean_migrated_keeps(t *testing.T)  { rulesGuarantee.Check(t, "Close.Rules.migrated_keeps") }
func TestLean_migrated_keeps_reads(t *testing.T) {
	rulesGuarantee.Check(t, "Close.Rules.migrated_keeps_reads")
}
func TestLean_migrated_once(t *testing.T)      { rulesGuarantee.Check(t, "Close.Rules.migrated_once") }
func TestLean_rule_case_clean(t *testing.T)    { ruleCases.Check(t, "Close.RuleCases.case_clean") }
func TestLean_rule_case_unlisted(t *testing.T) { ruleCases.Check(t, "Close.RuleCases.case_unlisted") }
func TestLean_rule_case_unlisted_told(t *testing.T) {
	ruleCases.Check(t, "Close.RuleCases.case_unlisted_told")
}
func TestLean_rule_case_null(t *testing.T)      { ruleCases.Check(t, "Close.RuleCases.case_null") }
func TestLean_rule_case_time_only(t *testing.T) { ruleCases.Check(t, "Close.RuleCases.case_time_only") }
func TestLean_rule_case_migrated(t *testing.T)  { ruleCases.Check(t, "Close.RuleCases.case_migrated") }
func TestLean_rule_case_assessment_open(t *testing.T) {
	ruleCases.Check(t, "Close.RuleCases.case_assessment_open")
}
func TestLean_rule_case_assessment_replaced(t *testing.T) {
	ruleCases.Check(t, "Close.RuleCases.case_assessment_replaced")
}
func TestLean_rule_case_check_reason(t *testing.T) {
	ruleCases.Check(t, "Close.RuleCases.case_check_reason")
}
func TestLean_rule_case_check_reason_answered(t *testing.T) {
	ruleCases.Check(t, "Close.RuleCases.case_check_reason_answered")
}
func TestLean_rule_case_production_row_off(t *testing.T) {
	ruleCases.Check(t, "Close.RuleCases.case_production_row_off")
}
func TestLean_rule_unlisted_refutes(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.Unlisted.refutes")
}
func TestLean_rule_unlisted_control(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.Unlisted.control")
}
func TestLean_rule_null_refutes(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.Null.refutes")
}
func TestLean_rule_null_control(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.Null.control")
}
func TestLean_rule_time_only_refutes(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.TimeOnly.refutes")
}
func TestLean_rule_time_only_control(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.TimeOnly.control")
}
func TestLean_rule_prefiltered_refutes(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.Prefiltered.refutes")
}
func TestLean_rule_prefiltered_control(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.Prefiltered.control")
}
func TestLean_rule_check_reason_refutes(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.CheckReason.refutes")
}
func TestLean_rule_check_reason_control(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.CheckReason.control")
}
func TestLean_rule_tell_every_refutes(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.TellEvery.refutes")
}
func TestLean_rule_tell_every_control(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.TellEvery.control")
}
func TestLean_rule_entry_missing_refutes(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.EntryMissing.refutes")
}
func TestLean_rule_entry_missing_control(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.EntryMissing.control")
}
func TestLean_rule_entry_generationless_refutes(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.EntryGenerationless.refutes")
}
func TestLean_rule_entry_generationless_control(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.EntryGenerationless.control")
}
func TestLean_rule_entry_other_generation_refutes(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.EntryOtherGeneration.refutes")
}
func TestLean_rule_entry_other_generation_control(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.EntryOtherGeneration.control")
}
func TestLean_rule_migration_restamps_refutes(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.MigrationRestamps.refutes")
}
func TestLean_rule_migration_restamps_control(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.MigrationRestamps.control")
}
func TestLean_rule_migration_zero_only_refutes(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.MigrationZeroOnly.refutes")
}
func TestLean_rule_migration_zero_only_control(t *testing.T) {
	ruleFaults.Check(t, "Close.Faults.RuleFaults.MigrationZeroOnly.control")
}

var (
	unmerged = leanlink.NewTheorems(leanProject, "Cores.Close.Unmerged",
		"Close.Unmerged.ruled_no_close_unmerged", "Close.Unmerged.no_close_over_unmerged",
		"Close.Unmerged.closeWaitOf_unmerged", "Close.Unmerged.judged_never_closes",
		"Close.Unmerged.unmerged_starts_change", "Close.Unmerged.unmerged_waits_for_runs",
		"Close.Unmerged.main_gate_change", "Close.Unmerged.main_gate_no_door_closes")
	closesOverUnmergedFault = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.ClosesOverUnmerged",
		"Close.Faults.ClosesOverUnmerged.refutes", "Close.Faults.ClosesOverUnmerged.control")
)

func TestLean_ruled_no_close_unmerged(t *testing.T) {
	unmerged.Check(t, "Close.Unmerged.ruled_no_close_unmerged")
}
func TestLean_no_close_over_unmerged(t *testing.T) {
	unmerged.Check(t, "Close.Unmerged.no_close_over_unmerged")
}
func TestLean_closeWaitOf_unmerged(t *testing.T) {
	unmerged.Check(t, "Close.Unmerged.closeWaitOf_unmerged")
}
func TestLean_judged_never_closes(t *testing.T) {
	unmerged.Check(t, "Close.Unmerged.judged_never_closes")
}
func TestLean_unmerged_starts_change(t *testing.T) {
	unmerged.Check(t, "Close.Unmerged.unmerged_starts_change")
}
func TestLean_unmerged_waits_for_runs(t *testing.T) {
	unmerged.Check(t, "Close.Unmerged.unmerged_waits_for_runs")
}
func TestLean_main_gate_change(t *testing.T) { unmerged.Check(t, "Close.Unmerged.main_gate_change") }
func TestLean_main_gate_no_door_closes(t *testing.T) {
	unmerged.Check(t, "Close.Unmerged.main_gate_no_door_closes")
}
func TestLean_closes_over_unmerged_refutes(t *testing.T) {
	closesOverUnmergedFault.Check(t, "Close.Faults.ClosesOverUnmerged.refutes")
}
func TestLean_closes_over_unmerged_control(t *testing.T) {
	closesOverUnmergedFault.Check(t, "Close.Faults.ClosesOverUnmerged.control")
}
