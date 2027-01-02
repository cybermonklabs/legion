package daemon

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// The two-generation fixture of INFRA-9633, as the issue's own records read it at
// 2026-12-27T03:51:06Z (dispatch://INFRA-3570/comment/e4d8fbf2-ed41-4947-812e-1482ef413fca):
//
//   - Generation 3 delivered. Task `default` passed at commit 8f0ecfb8 with implementation report
//     896a18d6-b10d-4456-aec6-076d964832f8, and theorem-labs/agent-infra#22004 merged it. The pull's
//     final head is d093ac43, which holds 8f0ecfb8; its squash on main is 4e9a0da6, which does not.
//   - Generation 4 exists only because of the daemon's `unmerged_head` reason 802. It holds one task,
//     also named `default`, whose planner has started and now stands in a declared wait. It has no
//     commit, no pull request and no merge.
//
// The fixture invents no generation-4 work. twoGenerationUnmergedHead replaces the delivered head
// with one that the merged pull does not hold, so the negative case and the positive case differ by
// that one commit and nothing else.
//
// This file is the fixture alone, so it can move to another base unchanged.
const (
	twoGenerationIssue    = "LEGION-9633"
	twoGenerationTeam     = "legion"
	twoGenerationImportID = "c0d1b5a0-7b1a-4a23-9b60-0f3b6a4f2d11"

	twoGenerationTask       = "default"
	twoGenerationRepository = "theorem-labs/agent-infra"
	twoGenerationPull       = 22004

	// The delivered generation-3 facts.
	twoGenerationPassedHead  = "8f0ecfb8a1ee42b3e6378561532842befd2946a3"
	twoGenerationPullHead    = "d093ac43495aed0f012614d6bc6462a6df7a01fc"
	twoGenerationSquash      = "4e9a0da6ec134ccbb4fac2b2b2ef657c36b32a4a"
	twoGenerationReport      = "896a18d6-b10d-4456-aec6-076d964832f8"
	twoGenerationWorkRun     = "5c897a43-a9c3-5f4f-9ade-afd4f4baaa34"
	twoGenerationWorkSession = "session-9633-implementer"

	// A head the merged pull does not hold: the negative case.
	twoGenerationUnmergedHead = "1111111111111111111111111111111111111111"

	// The generation-4 planner that has nothing to build.
	twoGenerationPlannerRun     = "7f6f0a4e-2c91-4c2e-9d3b-1b0c2f5a8e41"
	twoGenerationPlannerSession = "session-9633-planner"
	twoGenerationPlannerWait    = "b2c0d4e6-18a7-4f55-80b2-6d5a9c3e7f10"

	// A second passing run of the same task at the same head in the same earlier generation: two
	// eligible results, which is the ambiguous history.
	twoGenerationSecondRun     = "2b1e9a77-6c54-4f1a-9f0e-3d2a1b5c7e90"
	twoGenerationSecondReport  = "4d7c2e10-98ab-4c3d-8e5f-1a2b3c4d5e6f"
	twoGenerationSecondSession = "session-9633-implementer-2"
)

// twoGenerationSource builds the daemon's retained workflow for the shape above. passedHead is the
// commit generation 3's task reported: twoGenerationPassedHead for the recorded case, or
// twoGenerationUnmergedHead for work the merged pull does not hold.
func twoGenerationSource(t *testing.T, passedHead string) (store.TaskWorkflowImportStage, legacyTaskWorkflow) {
	t.Helper()
	return twoGenerationSourceWith(t, passedHead, false)
}

// twoGenerationSourceWith adds, when ambiguous, a second passing run of the same task in the same
// earlier generation, on its own commit and pull request. Two eligible earlier results are a history
// the producer cannot read: it selects none.
func twoGenerationSourceWith(t *testing.T, passedHead string, ambiguous bool) (store.TaskWorkflowImportStage, legacyTaskWorkflow) {
	t.Helper()
	second := ""
	if ambiguous {
		second = fmt.Sprintf(`,
			{"task":%q,"kind":"step","place":1,"starts":2,"generation":3,"run":"closed","role":"implementer",
			 "end_commit":%q,"pr_repo":%q,"pr_number":%d,
			 "record":{"id":%q,"result":"passed","report":%q,"session":%q,"endCommit":%q}}`,
			twoGenerationTask, passedHead, twoGenerationRepository, twoGenerationPull,
			twoGenerationSecondRun, twoGenerationSecondReport, twoGenerationSecondSession, passedHead)
	}
	stage := store.TaskWorkflowImportStage{
		ID: twoGenerationImportID, Generation: 4,
		Tasks: json.RawMessage(fmt.Sprintf(`[
			{"id":%q,"role":"implementer","generation":3,"legacy_task":%q,"legacy_place":1,"merges":true},
			{"id":%q,"role":"planner","generation":4,"legacy_task":%q,"legacy_place":1,"merges":true}
		]`, twoGenerationTask, twoGenerationTask, twoGenerationTask, twoGenerationTask)),
	}
	var source legacyTaskWorkflow
	body := fmt.Sprintf(`{
		"issue":{"repo":%q,"github_repo":%q},
		"tasks":[
			{"task":%q,"generation":3,"plan_version":0,"state":"done","ended_unmerged":true,"passed_head":%q},
			{"task":%q,"generation":4,"plan_version":0,"state":"running","ended_unmerged":false,"passed_head":""}
		],
		"runs":[
			{"task":%q,"kind":"step","place":1,"starts":1,"generation":3,"run":"closed","role":"implementer",
			 "end_commit":%q,"pr_repo":%q,"pr_number":%d,
			 "record":{"id":%q,"result":"passed","report":%q,"session":%q,"endCommit":%q}},
			{"task":%q,"kind":"step","place":1,"starts":1,"generation":4,"run":"open","role":"planner",
			 "record":{"id":%q,"session":%q},
			 "declared_wait":{"id":%q,"waitingOn":"a person","wakeAt":"2026-12-28T00:00:00Z","session":%q}}%s
		]
	}`,
		twoGenerationRepository, twoGenerationRepository,
		twoGenerationTask, passedHead,
		twoGenerationTask,
		twoGenerationTask, passedHead, twoGenerationRepository, twoGenerationPull,
		twoGenerationWorkRun, twoGenerationReport, twoGenerationWorkSession, passedHead,
		twoGenerationTask,
		twoGenerationPlannerRun, twoGenerationPlannerSession,
		twoGenerationPlannerWait, twoGenerationPlannerSession, second)
	if err := json.Unmarshal([]byte(body), &source); err != nil {
		t.Fatalf("decode the two-generation fixture: %v", err)
	}
	return stage, source
}
