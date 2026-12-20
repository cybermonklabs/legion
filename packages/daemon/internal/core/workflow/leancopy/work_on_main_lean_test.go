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
	"Workflow.Witnesses.WorkOnMainVerdict.control_naming_failed_beside_approval_refused")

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
