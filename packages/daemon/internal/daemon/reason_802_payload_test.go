package daemon

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

// The saved import payloads feed the Dispatch close cases. Compare them to
// the running converter's output so the close cases exercise what it writes.
// Set LEGION_REASON802_WRITE=1 to write the output to LEGION_REASON802_DIR.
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

// TestTheTwoGenerationImportPayloadsAreTheProducersOwn checks the exact saved
// payloads and the result and custody that each case must produce.
func TestTheTwoGenerationImportPayloadsAreTheProducersOwn(t *testing.T) {
	t.Parallel()
	write := os.Getenv("LEGION_REASON802_WRITE") == "1"
	dir := reason802PayloadDir()
	if write {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	payloads := reason802Payloads()
	selected := make(map[string]string, len(payloads))
	for _, payload := range payloads {
		stage, source := twoGenerationSourceWith(t, payload.passedHead, payload.ambiguous)
		imported, err := convertTaskWorkflow(twoGenerationIssue, stage, twoGenerationTeam, source, nil)
		if err != nil {
			t.Fatalf("convert the %s variant: %v", payload.name, err)
		}
		body, err := json.MarshalIndent(imported, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		body = append(body, '\n')
		path := filepath.Join(dir, payload.name+".json")
		if write {
			if err := os.WriteFile(path, body, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		held, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read the saved %s payload: %v", payload.name, err)
		}
		if !bytes.Equal(held, body) {
			t.Fatalf("the saved %s payload differs from the producer output.\nsaved:\n%s\nproduced:\n%s", payload.name, held, body)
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
