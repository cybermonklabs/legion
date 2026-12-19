package claudebridge

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
)

// TestClaudeResumeReadsTheContractsFixture holds claudeResume's leaf rule, chain walk and step,
// which copy Claude Code's loader as claude-envoy's live view also does (resumedLeaf and chainTo in
// packages/claude-envoy/src/claude-transcript.ts), to fixtures/claude-resume-leaf.json, which
// claude-envoy's src/claude-transcript.test.ts reads against the TypeScript: a change to either
// copy's rules that the other does not follow is red on the side that did not move.
func TestClaudeResumeReadsTheContractsFixture(t *testing.T) {
	var fixture struct {
		StepMs int64 `json:"step_ms"`
		Cases  []struct {
			Name       string            `json:"name"`
			MeasuredOn []string          `json:"measured_on"`
			Rows       []json.RawMessage `json:"rows"`
			Outcome    string            `json:"outcome"`
			Leaf       string            `json:"leaf"`
			Chain      []string          `json:"chain"`
		} `json:"cases"`
	}
	outcomes := map[resumeOutcome]string{resumesRows: "resumes", resumesEmpty: "empty", resumeExits: "exits"}
	readContractsFixture(t, "claude-resume-leaf.json", &fixture)
	if fixture.StepMs != claudeResumeStep {
		t.Fatalf("claude-resume-leaf.json's step_ms is %d, but claudeResumeStep is %d", fixture.StepMs, claudeResumeStep)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("claude-resume-leaf.json holds no case")
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			if len(c.MeasuredOn) == 0 {
				t.Fatal("the case names no release it was measured on")
			}
			var lines bytes.Buffer
			for _, row := range c.Rows {
				if err := json.Compact(&lines, row); err != nil {
					t.Fatal(err)
				}
				lines.WriteByte('\n')
			}
			resume := resumeOf(t, lines.String())
			leaf, outcome := resume.leaf()
			chain := resume.walk(leaf)
			slices.Reverse(chain)
			if outcomes[outcome] != c.Outcome || leaf != c.Leaf || !slices.Equal(chain, c.Chain) {
				t.Fatalf("the bridge %s from %q holding %q, want %s from %q holding %q", outcomes[outcome], leaf, chain, c.Outcome, c.Leaf, c.Chain)
			}
		})
	}
}
