package contracts

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

const relayDisplayTitle = "Test exact targets · 0123456789abcdef"

const displayTitleCap = 256

const displayTitleMaxPayloadBytes = 1558

const displayTitleMaxStoredBytes = 1818

func TestAWorkflowEnvelopeCarriesItsRunsDisplayTitle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fixture string
		pullRequests  []any
		topics        int
	}{
		{name: "a dispatched run on a branch", fixture: "workflow-run-other-branch-dispatch", topics: 1},
		{name: "a run on the default branch, with its copy", fixture: "workflow-run-default-branch-schedule", topics: 2},
		{
			name: "a run on the default branch that GitHub associates with a pull request", fixture: "workflow-run-default-branch-schedule",
			pullRequests: []any{map[string]any{"number": float64(7)}}, topics: 3,
		},
	} {
		for _, state := range []struct {
			action, status string
			conclusion     any
		}{
			{action: "requested", status: "queued"},
			{action: "in_progress", status: "in_progress"},
			{action: "completed", status: "completed", conclusion: "success"},
		} {
			t.Run(tc.name+", "+state.action, func(t *testing.T) {
				t.Parallel()
				body := githubFixture(t, tc.fixture)
				body["action"] = state.action
				run := mapValue(body["workflow_run"])
				run["status"], run["conclusion"] = state.status, state.conclusion
				run["display_title"] = relayDisplayTitle
				if tc.pullRequests != nil {
					run["pull_requests"] = tc.pullRequests
				}
				items := workflowRunEnvelopes(body)
				if len(items) != tc.topics {
					t.Fatalf("published %d envelopes on %q, want %d", len(items), envelopeTopics(items), tc.topics)
				}
				for _, item := range items {
					if got := decodePayload(t, item.Payload)["display_title"]; got != relayDisplayTitle {
						t.Errorf("the envelope on %s has display_title %q, want the run's %q", item.Topic, got, relayDisplayTitle)
					}
				}
			})
		}
	}
}

func TestAWorkflowDisplayTitleIsCutAtItsOwnCap(t *testing.T) {
	t.Parallel()
	whole := strings.Repeat("界", displayTitleCap)
	for _, tc := range []struct {
		name    string
		title   any
		want    string
		present bool
	}{
		{name: "a title at the cap is kept whole", title: whole, want: whole, present: true},
		{name: "a title past the cap keeps its first runes and an ellipsis", title: whole + "x", want: whole + "…", present: true},
		{name: "an empty title is left out", title: ""},
		{name: "a title that is a number is left out", title: float64(7)},
		{name: "a title that is a boolean is left out", title: true},
		{name: "a run without a title has none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := githubFixture(t, "workflow-run-other-branch-dispatch")
			run := mapValue(body["workflow_run"])
			delete(run, "display_title")
			if tc.title != nil {
				run["display_title"] = tc.title
			}
			items := workflowRunEnvelopes(body)
			if len(items) != 1 {
				t.Fatalf("published %d envelopes, want 1", len(items))
			}
			got, present := decodePayload(t, items[0].Payload)["display_title"]
			if present != tc.present || got != tc.want {
				t.Fatalf("display_title = %.40q… of %d bytes (present %t), want %.40q… of %d bytes (present %t)",
					got, len(got), present, tc.want, len(tc.want), tc.present)
			}
		})
	}
}

func TestADisplayTitleAddsAtMostItsBoundToAWorkflowEnvelope(t *testing.T) {
	t.Parallel()
	sizes := func(t *testing.T, title string) (int, int) {
		t.Helper()
		body := githubFixture(t, "workflow-run-other-branch-dispatch")
		run := mapValue(body["workflow_run"])
		delete(run, "display_title")
		if title != "" {
			run["display_title"] = title
		}
		items := workflowRunEnvelopes(body)
		if len(items) != 1 {
			t.Fatalf("published %d envelopes, want 1", len(items))
		}
		stored, err := json.Marshal(items[0])
		if err != nil {
			t.Fatal(err)
		}
		return len(items[0].Payload), len(stored)
	}
	payloadWithout, storedWithout := sizes(t, "")
	long := displayTitleCap + 1
	for _, tc := range []struct {
		name  string
		title string
		exact bool
	}{
		{name: "a title of runes JSON writes in six bytes each reaches the bound", title: strings.Repeat("<", long), exact: true},
		{name: "control characters", title: strings.Repeat("\x01", long)},
		{name: "line separators", title: strings.Repeat("\u2028", long)},
		{name: "four-byte runes", title: strings.Repeat("😀", long)},
		{name: "quotes", title: strings.Repeat(`"`, long)},
		{name: "backslashes", title: strings.Repeat(`\`, long)},
		{name: "the relay's title", title: relayDisplayTitle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload, stored := sizes(t, tc.title)
			for _, part := range []struct {
				what         string
				added, bound int
			}{
				{what: "payload", added: payload - payloadWithout, bound: displayTitleMaxPayloadBytes},
				{what: "envelope as the bus stores it", added: stored - storedWithout, bound: displayTitleMaxStoredBytes},
			} {
				if part.added > part.bound || tc.exact && part.added != part.bound {
					t.Errorf("the title adds %d bytes to the %s, want at most %d (exactly, for this title: %t)", part.added, part.what, part.bound, tc.exact)
				}
			}
		})
	}
}

func TestTheEnvelopeContractTableNamesTheDisplayTitlesCap(t *testing.T) {
	t.Parallel()
	table, err := os.ReadFile("envelope-contracts.md")
	if err != nil {
		t.Fatal(err)
	}
	payload := len(`,"display_title":""`) + len(`\u003c`)*maxEnvelopeDisplayTitleRunes + len("…")
	stored := len(`,\"display_title\":\"\"`) + len(`\\u003c`)*maxEnvelopeDisplayTitleRunes + len("…")
	row := fmt.Sprintf("| `display_title` | `workflow_run.display_title` | %d runes, then `…` | %d | %d |", maxEnvelopeDisplayTitleRunes, payload, stored)
	if !strings.Contains(string(table), row) {
		t.Fatalf("envelope-contracts.md holds no row starting %q", row)
	}
}
