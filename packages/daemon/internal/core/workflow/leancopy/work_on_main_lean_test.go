//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The witnesses of the report alone deciding a step of work on main (INFRA-3570 spec v135, "A review round" and
// "Work on main"; LEGION's rulings of 2026-12-20): each case of the core's TestTheReportAloneDecidesAStepOfWorkOnMain,
// TestAReviewersPassOfWorkOnMainAttestsIt, TestAReviewersVerdictOnWorkNotOnMainIsReadAsNone,
// TestAReviewOfWorkOnMainPassesAtItsReportsHead and TestApprovedReviewWithAFailVerdictIsTakenAsWithNone on the copy's
// step, with its control.

var wovWitnesses = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.WorkOnMainVerdict",
	"Workflow.Witnesses.WorkOnMainVerdict.case_pass_beside_own_request",
	"Workflow.Witnesses.WorkOnMainVerdict.control_pass_beside_own_request",
	"Workflow.Witnesses.WorkOnMainVerdict.case_fail_without_request_no_attest",
	"Workflow.Witnesses.WorkOnMainVerdict.control_fail_without_request_no_attest",
	"Workflow.Witnesses.WorkOnMainVerdict.case_fail_beside_approval",
	"Workflow.Witnesses.WorkOnMainVerdict.control_fail_beside_approval",
	"Workflow.Witnesses.WorkOnMainVerdict.case_pass_undecided",
	"Workflow.Witnesses.WorkOnMainVerdict.control_pass_undecided",
	"Workflow.Witnesses.WorkOnMainVerdict.case_pass_approval_other_head",
	"Workflow.Witnesses.WorkOnMainVerdict.control_pass_approval_other_head",
	"Workflow.Witnesses.WorkOnMainVerdict.case_pass_beside_linked_request",
	"Workflow.Witnesses.WorkOnMainVerdict.control_pass_beside_linked_request",
	"Workflow.Witnesses.WorkOnMainVerdict.case_tester_fail_tells_once",
	"Workflow.Witnesses.WorkOnMainVerdict.control_tester_fail_tells_once",
	"Workflow.Witnesses.WorkOnMainVerdict.case_fail_beside_own_request",
	"Workflow.Witnesses.WorkOnMainVerdict.control_fail_beside_own_request",
	"Workflow.Witnesses.WorkOnMainVerdict.case_integration_pass_beside_request",
	"Workflow.Witnesses.WorkOnMainVerdict.control_integration_pass_beside_request",
	"Workflow.Witnesses.WorkOnMainVerdict.case_integration_fail_beside_approval",
	"Workflow.Witnesses.WorkOnMainVerdict.control_integration_fail_beside_approval",
	"Workflow.Witnesses.WorkOnMainVerdict.case_reviewer_pass_attests",
	"Workflow.Witnesses.WorkOnMainVerdict.control_reviewer_pass_attests",
	"Workflow.Witnesses.WorkOnMainVerdict.case_none_beside_approval",
	"Workflow.Witnesses.WorkOnMainVerdict.guard_none_beside_request",
	"Workflow.Witnesses.WorkOnMainVerdict.case_none_undecided",
	"Workflow.Witnesses.WorkOnMainVerdict.guard_none_beside_approval_no_attest",
	"Workflow.Witnesses.WorkOnMainVerdict.case_none_integration_beside_approval",
	"Workflow.Witnesses.WorkOnMainVerdict.case_review_passes_at_report_head",
	"Workflow.Witnesses.WorkOnMainVerdict.control_review_passes_at_report_head",
	"Workflow.Witnesses.WorkOnMainVerdict.case_fail_verdict_beside_approval_as_none",
	"Workflow.Witnesses.WorkOnMainVerdict.control_naming_failed_beside_approval_refused",
	"Workflow.Witnesses.WorkOnMainVerdict.case_approval_without_report_waits_on_main",
	"Workflow.Witnesses.WorkOnMainVerdict.control_approval_ends_at_its_head_off_main",
	"Workflow.Witnesses.WorkOnMainVerdict.guard_attester_review_passes_at_approval_head",
	"Workflow.Witnesses.WorkOnMainVerdict.guard_reviewer_fail_off_main_tells_stuck",
	"Workflow.Witnesses.WorkOnMainVerdict.control_reviewer_none_off_main_tells_stuck",
	"Workflow.Witnesses.WorkOnMainVerdict.guard_linked_tell_keys_on_decision_head",
	"Workflow.Witnesses.WorkOnMainVerdict.case_integration_fail_verdict_naming_nothing",
	"Workflow.Witnesses.WorkOnMainVerdict.control_integration_fail_verdict_naming_nothing",
	"Workflow.Witnesses.WorkOnMainVerdict.case_integration_fail_verdict_beside_request",
	"Workflow.Witnesses.WorkOnMainVerdict.control_integration_fail_verdict_beside_request",
	"Workflow.Witnesses.WorkOnMainVerdict.case_reviewer_pass_naming_refused",
	"Workflow.Witnesses.WorkOnMainVerdict.control_tester_pass_naming_refused",
	"Workflow.Witnesses.WorkOnMainVerdict.control_reviewer_naming_without_verdict_taken",
	"Workflow.Witnesses.WorkOnMainVerdict.case_attester_passes_at_head_review_read",
	"Workflow.Witnesses.WorkOnMainVerdict.control_attester_round_waits_off_main",
	"Workflow.Witnesses.WorkOnMainVerdict.case_approval_stands_nothing_on_main",
	"Workflow.Witnesses.WorkOnMainVerdict.control_approval_moves_off_main",
	"Workflow.Witnesses.WorkOnMainVerdict.case_pass_naming_beside_request_refused",
	"Workflow.Witnesses.WorkOnMainVerdict.guard_pass_naming_beside_request_refused_on_main",
	"Workflow.Witnesses.WorkOnMainVerdict.guard_push_after_approval_holds_github_decided",
	"Workflow.Witnesses.WorkOnMainVerdict.control_no_push_moves_github_decided",
	"Workflow.Witnesses.WorkOnMainVerdict.case_push_after_report_sends_back_to_review",
	"Workflow.Witnesses.WorkOnMainVerdict.control_no_push_keeps_report_decided_at_gate",
	"Workflow.Witnesses.WorkOnMainVerdict.case_report_reviewed",
	"Workflow.Witnesses.WorkOnMainVerdict.control_report_reviewed")

func TestLean_Witnesses_WorkOnMainVerdict_case_report_reviewed(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_report_reviewed")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_report_reviewed(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_report_reviewed")
}

func TestLean_Witnesses_WorkOnMainVerdict_case_pass_beside_own_request(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_pass_beside_own_request")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_pass_beside_own_request(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_pass_beside_own_request")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_fail_without_request_no_attest(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_fail_without_request_no_attest")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_fail_without_request_no_attest(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_fail_without_request_no_attest")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_fail_beside_approval(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_fail_beside_approval")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_fail_beside_approval(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_fail_beside_approval")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_pass_undecided(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_pass_undecided")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_pass_undecided(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_pass_undecided")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_pass_approval_other_head(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_pass_approval_other_head")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_pass_approval_other_head(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_pass_approval_other_head")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_pass_beside_linked_request(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_pass_beside_linked_request")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_pass_beside_linked_request(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_pass_beside_linked_request")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_tester_fail_tells_once(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_tester_fail_tells_once")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_tester_fail_tells_once(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_tester_fail_tells_once")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_fail_beside_own_request(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_fail_beside_own_request")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_fail_beside_own_request(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_fail_beside_own_request")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_integration_pass_beside_request(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_integration_pass_beside_request")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_integration_pass_beside_request(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_integration_pass_beside_request")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_integration_fail_beside_approval(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_integration_fail_beside_approval")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_integration_fail_beside_approval(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_integration_fail_beside_approval")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_reviewer_pass_attests(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_reviewer_pass_attests")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_reviewer_pass_attests(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_reviewer_pass_attests")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_none_beside_approval(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_none_beside_approval")
}
func TestLean_Witnesses_WorkOnMainVerdict_guard_none_beside_request(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.guard_none_beside_request")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_none_undecided(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_none_undecided")
}
func TestLean_Witnesses_WorkOnMainVerdict_guard_none_beside_approval_no_attest(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.guard_none_beside_approval_no_attest")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_none_integration_beside_approval(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_none_integration_beside_approval")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_review_passes_at_report_head(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_review_passes_at_report_head")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_review_passes_at_report_head(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_review_passes_at_report_head")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_fail_verdict_beside_approval_as_none(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_fail_verdict_beside_approval_as_none")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_naming_failed_beside_approval_refused(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_naming_failed_beside_approval_refused")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_approval_without_report_waits_on_main(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_approval_without_report_waits_on_main")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_approval_ends_at_its_head_off_main(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_approval_ends_at_its_head_off_main")
}
func TestLean_Witnesses_WorkOnMainVerdict_guard_attester_review_passes_at_approval_head(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.guard_attester_review_passes_at_approval_head")
}
func TestLean_Witnesses_WorkOnMainVerdict_guard_reviewer_fail_off_main_tells_stuck(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.guard_reviewer_fail_off_main_tells_stuck")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_reviewer_none_off_main_tells_stuck(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_reviewer_none_off_main_tells_stuck")
}
func TestLean_Witnesses_WorkOnMainVerdict_guard_linked_tell_keys_on_decision_head(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.guard_linked_tell_keys_on_decision_head")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_integration_fail_verdict_naming_nothing(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_integration_fail_verdict_naming_nothing")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_integration_fail_verdict_naming_nothing(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_integration_fail_verdict_naming_nothing")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_integration_fail_verdict_beside_request(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_integration_fail_verdict_beside_request")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_integration_fail_verdict_beside_request(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_integration_fail_verdict_beside_request")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_reviewer_pass_naming_refused(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_reviewer_pass_naming_refused")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_tester_pass_naming_refused(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_tester_pass_naming_refused")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_reviewer_naming_without_verdict_taken(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_reviewer_naming_without_verdict_taken")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_attester_passes_at_head_review_read(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_attester_passes_at_head_review_read")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_attester_round_waits_off_main(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_attester_round_waits_off_main")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_approval_stands_nothing_on_main(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_approval_stands_nothing_on_main")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_approval_moves_off_main(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_approval_moves_off_main")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_pass_naming_beside_request_refused(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_pass_naming_beside_request_refused")
}
func TestLean_Witnesses_WorkOnMainVerdict_guard_pass_naming_beside_request_refused_on_main(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.guard_pass_naming_beside_request_refused_on_main")
}
func TestLean_Witnesses_WorkOnMainVerdict_guard_push_after_approval_holds_github_decided(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.guard_push_after_approval_holds_github_decided")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_no_push_moves_github_decided(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_no_push_moves_github_decided")
}
func TestLean_Witnesses_WorkOnMainVerdict_case_push_after_report_sends_back_to_review(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.case_push_after_report_sends_back_to_review")
}
func TestLean_Witnesses_WorkOnMainVerdict_control_no_push_keeps_report_decided_at_gate(t *testing.T) {
	wovWitnesses.Check(t, "Workflow.Witnesses.WorkOnMainVerdict.control_no_push_keeps_report_decided_at_gate")
}
