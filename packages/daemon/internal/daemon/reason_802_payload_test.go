package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// The import payloads the Dispatch-side close cases are fed. They are produced by the real import
// code (convertTaskWorkflow) over the two-generation fixture, written to testdata, and compared on
// every run. Set LEGION_REASON802_WRITE=1 to rewrite them.
//
// The Dispatch side of INFRA-3570 that holds the inclusion evidence (#13824, a7ed879e) and the
// daemon side that builds this payload (#14262 over #13801, da761f10) have no common head: merging
// them leaves 152 conflicting paths. So the payload crosses between them as these files, which the
// real producer writes.
//
// testdata/reason802 is the one canonical path for them, inside this package's Bazel data glob. It
// holds the payloads the conversion that carries an earlier generation's delivered result writes,
// one per variant. LEGION_REASON802_DIR names another directory to write to.
func reason802PayloadDir() string {
	if dir := os.Getenv("LEGION_REASON802_DIR"); dir != "" {
		return dir
	}
	return "testdata/reason802"
}

type reason802Payload struct {
	name       string
	passedHead string
	ambiguous  bool
}

func reason802Payloads() []reason802Payload {
	return []reason802Payload{
		// Generation 3 reported the commit that is the merged pull's own final head.
		{name: "current-head", passedHead: twoGenerationPullHead},
		// Generation 3 reported an earlier commit of that pull: INFRA-9633's recorded shape.
		{name: "earlier-valid-report", passedHead: twoGenerationPassedHead},
		// Generation 3 reported a commit the merged pull does not hold.
		{name: "unmerged", passedHead: twoGenerationUnmergedHead},
		// Two eligible earlier results: the producer selects none.
		{name: "ambiguous", passedHead: twoGenerationPassedHead, ambiguous: true},
	}
}

// TestTheTwoGenerationImportPayloadsAreTheProducersOwn writes the payloads when
// LEGION_REASON802_WRITE=1 and otherwise reads the checked-in ones and states what they must say.
// It does not compare them byte for byte with this tree's own conversion: the files are the
// converter's output, and a tree without that conversion would fail a comparison for a reason that
// is not a defect. What matters is the meaning, and that is what this checks.
func TestTheTwoGenerationImportPayloadsAreTheProducersOwn(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_REASON802_WRITE") == "1" {
		for _, payload := range reason802Payloads() {
			stage, source := twoGenerationSourceWith(t, payload.passedHead, payload.ambiguous)
			imported, err := convertTaskWorkflow(twoGenerationIssue, stage, twoGenerationTeam, source, nil)
			if err != nil {
				t.Fatalf("convert the %s variant: %v", payload.name, err)
			}
			body, err := json.MarshalIndent(imported, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(reason802PayloadDir(), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(reason802PayloadDir(), payload.name+".json"), append(body, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	selected := make(map[string]string, len(reason802Payloads()))
	for _, payload := range reason802Payloads() {
		held, err := os.ReadFile(filepath.Join(reason802PayloadDir(), payload.name+".json"))
		if err != nil {
			t.Fatalf("read the saved %s payload: %v. Write them again with LEGION_REASON802_WRITE=1.", payload.name, err)
		}
		var imported dispatch.TaskWorkflowImport
		if err := json.Unmarshal(held, &imported); err != nil {
			t.Fatalf("decode the saved %s payload: %v", payload.name, err)
		}
		var planner, result *dispatch.TaskImportAttempt
		for i := range imported.Attempts {
			attempt := &imported.Attempts[i]
			if attempt.ID == twoGenerationPlannerRun {
				planner = attempt
			}
			if attempt.Result {
				if result != nil {
					t.Fatalf("the %s payload selects more than one result", payload.name)
				}
				result = attempt
			}
		}
		if planner == nil || !planner.Current || planner.Report != nil {
			t.Fatalf("the %s payload's generation-4 planner is %+v, want the current attempt with no report", payload.name, planner)
		}
		if payload.ambiguous {
			if result != nil {
				t.Fatalf("the %s payload selects %s, want none: two earlier results are a history the producer cannot read",
					payload.name, result.ID)
			}
			continue
		}
		if result == nil || result.Current || result.Decision != "pass" || result.Report == nil ||
			result.Report.HandoffID == "" || result.Report.PullRequest == nil {
			t.Fatalf("the %s payload selects %+v, want one earlier passing attempt with its report, handoff and pull request",
				payload.name, result)
		}
		if result.Report.Commit != payload.passedHead {
			t.Fatalf("the %s payload's selected result reports %s, want its variant's commit %s",
				payload.name, result.Report.Commit, payload.passedHead)
		}
		selected[payload.name] = result.Report.Commit
	}
	for name, commit := range selected {
		for other, head := range selected {
			if name != other && commit == head {
				t.Fatalf("the %s and %s payloads report the same commit %s, so no close case over them can tell them apart",
					name, other, commit)
			}
		}
	}
}
