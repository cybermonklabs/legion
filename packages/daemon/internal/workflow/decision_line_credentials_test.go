package workflow

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

func TestBothConflictLinesRedactNestedCheckNames(t *testing.T) {
	t.Parallel()
	for _, context := range []string{"ci / ordinary", "https://user:" + "synthetic-secret" + "@example.invalid/check"} {
		t.Run(context, func(t *testing.T) {
			t.Parallel()
			at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
			pr := record.PullRequest{HeadSHA: headOne, Base: "main",
				CheckRuns:    []record.AttemptRun{{Name: context, ID: 1}},
				Statuses:     []record.CommitStatus{{Context: context, State: record.CommitStatusSuccess, CreatedAt: at}},
				MergeForward: &record.MergeForward{Head: headOne, Base: "main", Phase: phase.Merging, Checks: []string{context}},
			}
			rules := record.BaseRules{Required: []string{context}}
			green := []string{context}
			before, err := json.Marshal([]any{pr, rules, green})
			if err != nil {
				t.Fatal(err)
			}
			line := testlog.RenderedLine(t, ConflictRuleLine, conflictRuleAttrs(conflictRuleInputs{
				site: conflictSiteMergeStateRead, pr: &pr, rules: &rules, green: green,
			}))
			want := redact.URLCredentials(context)
			line.Object(t, "rules").WantValues(t, map[string]any{"required": []any{want}})
			line.WantValues(t, map[string]any{
				"checkRuns": []any{map[string]any{"name": want, "id": float64(1)}},
				"statuses":  []any{map[string]any{"context": want, "state": "success", "created_at": testlog.JSONTime(at)}},
				"green":     []any{want},
			})
			line.Object(t, "mergeForward").WantValues(t, map[string]any{"checks": []any{want}})
			entry := testlog.RenderedLine(t, PhaseEntryConflictLine, phaseEntryConflictAttrs(phaseEntryInputs{pr: &pr}, enteredEntry{}))
			entry.Object(t, "mergeForward").WantValues(t, map[string]any{"checks": []any{want}})
			after, err := json.Marshal([]any{pr, rules, green})
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Errorf("logging changed rule inputs: before %s, after %s", before, after)
			}
		})
	}
}
