package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var legionToolOperations = []string{
	"read_record", "handoff_complete", "request_backward_move", "ready_for_update", "declare_wait", "declare a wait",
	"acknowledge_wait", "read_build", "report_defect", "withdraw_defect", "register_plan", "take_task", "sign_off",
	"close_root", "stop_task", "read_state", "fresh_session", "legion` tool", "legion tool",
}

func TestTheWordsAnAgentByCommandGetsNameNoOperationOfTheLegionTool(t *testing.T) {
	said := map[string]string{
		"a recorded defect":                defectRecordedWords(3, "LEGION-7", "abc123", claim.RoleTester, "The retry loop never ends."),
		"a reported defect":                defectReportedWords(claim.RoleMerger, 4, "LEGION-7", "abc123"),
		"a catch-up":                       "the tree of LEGION-7" + awaitingAcceptanceWords([]string{"LEGION-8", "LEGION-9"}),
		"the owner's acceptance":           WithOwnerAcceptanceGuidance("Accept LEGION-7."),
		"the wait on children":             awaitingChildrenNotice("LEGION-7", phase.Implementing, childrenHold{Cause: "a child is open"}, childrenReturn{}).Reason,
		"the end of the wait on children":  leftChildrenWords("LEGION-7", "its pull request merged during the wait", phase.Implementing),
		"news to accept with no step back": holderRule("LEGION-7", phase.Accepting, nil),
		"news to accept":                   holderRule("LEGION-7", phase.Accepting, []phase.Phase{phase.Planning, phase.Implementing}),
		"news to a worker":                 holderRule("LEGION-7", phase.Implementing, nil),
		"news of a member":                 memberWords(NewsMember{Issue: "LEGION-8", State: NewsYouAnswer, Back: []phase.Phase{phase.Implementing}}, nil),
		"a retro":                          openMergedFindingsClause + retroReportClause,
		"the guidance of a retro":          supervise.Delivery{RetroRun: 1}.StepGuidance(),
		"the guidance of a test":           supervise.Delivery{PhaseAssignment: true, Phase: phase.Testing}.StepGuidance(),
		"a review round":                   reviewround.RoundSentence("abc123"),
	}
	for name, text := range said {
		words := claim.CommandWords(text)
		for _, operation := range legionToolOperations {
			if strings.Contains(words, operation) {
				t.Errorf("%s: an agent by command reads %q, which names %q", name, words, operation)
			}
		}
	}
}

func TestARetroByCommandPointsAtNoReportFormAndSaysWhereItsRatingGoes(t *testing.T) {
	if !strings.Contains(retroReportClause, "Report the retro with the legion tool's handoff_complete, with plan_rating and plan_reason, and no verdict.") {
		t.Errorf("a retro with the plugin no longer asks for handoff_complete with plan_rating and plan_reason: %q", retroReportClause)
	}
	words := claim.CommandWords(openMergedFindingsClause + retroReportClause)
	if strings.Contains(words, "end of your task's text") {
		t.Errorf("a retro that no Dispatch task holds points an agent by command at a report form it does not have: %q", words)
	}
	if !strings.Contains(words, "do not send it with `dispatch report`") || !strings.Contains(words, "to the architect's role with Envoy") {
		t.Errorf("a retro by command does not say where its rating goes instead of a report: %q", words)
	}
}
