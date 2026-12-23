//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The eval tool records which operations ran and any structured values they displayed.
// Its source code is not evidence that a nested tool ran.
type goalLiveEvalCell struct {
	Status, Output string
	ExitCode       *int
	StatusEvents   []struct {
		Op, Cmd, Output, Error string
		Code                   *int
		HasError               bool
	}
	Views []struct {
		View struct {
			Kind  string
			Value json.RawMessage
		}
	}
}

func goalLiveEvalEvents(cells []goalLiveEvalCell, yield func(goalLiveToolEvent) bool) bool {
	for _, cell := range cells {
		if cell.Status != "complete" || cell.ExitCode == nil || *cell.ExitCode != 0 {
			continue
		}
		var taskCalls []sessionsCall
		type result struct {
			text   string
			trace  json.RawMessage
			failed bool
		}
		var views []result
		for _, view := range cell.Views {
			if view.View.Kind != "json" {
				continue
			}
			var value struct {
				Text     string
				HasError bool
				Details  struct {
					Trace    json.RawMessage
					Async    struct{ Type, JobID string }
					Progress []struct{ ID, Agent, Assignment string }
				}
			}
			if json.Unmarshal(view.View.Value, &value) == nil {
				if value.Details.Async.Type == "task" && value.Details.Async.JobID != "" && !value.HasError {
					var tasks []any
					for _, job := range value.Details.Progress {
						if job.ID != "" && job.Agent == "goal-council" {
							tasks = append(tasks, map[string]any{"name": job.ID, "agent": job.Agent, "task": job.Assignment})
						}
					}
					taskCalls = append(taskCalls, sessionsCall{name: "task", args: map[string]any{"tasks": tasks}})
				} else if value.Text != "" {
					views = append(views, result{value.Text, value.Details.Trace, value.HasError})
				} else {
					views = append(views, result{text: string(view.View.Value)})
				}
			}
		}
		shellCalls, legionCalls := 0, 0
		for _, op := range cell.StatusEvents {
			if op.Op == "run" {
				shellCalls++
			}
			if op.Op == "legion" {
				legionCalls++
			}
		}
		legionViews := views
		if shellCalls == 0 && len(views) == 0 && legionCalls == 1 {
			legionViews = []result{{text: cell.Output}}
		}
		for _, op := range cell.StatusEvents {
			switch op.Op {
			case "task":
				if op.HasError || op.Error != "" || len(taskCalls) == 0 {
					continue
				}
				if !yield(goalLiveToolEvent{call: taskCalls[0]}) {
					return false
				}
				taskCalls = taskCalls[1:]
			case "run":
				if op.Cmd == "" || op.Code == nil || op.Output == "" {
					continue
				}
				var matched []result
				for _, view := range views {
					if strings.HasPrefix(view.text, op.Output) {
						matched = append(matched, view)
					}
				}
				if len(matched) == 0 && shellCalls == 1 && strings.Contains(cell.Output, strings.TrimSpace(op.Output)) {
					matched = append(matched, result{text: cell.Output})
				}
				if len(matched) != 1 {
					continue
				}
				view := matched[0]
				if *op.Code != 0 || op.HasError || op.Error != "" || view.failed {
					if !goalLiveRecoverPlanReads(view.trace, view.text, yield) {
						return false
					}
					continue
				}
				call := sessionsCall{name: "bash", text: op.Cmd, args: map[string]any{"command": op.Cmd}}
				if !yield(goalLiveToolEvent{call: call, result: view.text, answered: true}) {
					return false
				}
			case "legion":
				for len(legionViews) > 0 {
					view := legionViews[0]
					legionViews = legionViews[1:]
					if op.HasError || op.Error != "" || view.failed {
						break
					}
					var receipt struct {
						Record struct{ Key string }
						Plan   struct {
							Version int
							Tasks   []json.RawMessage
						}
					}
					if json.Unmarshal([]byte(strings.TrimSpace(view.text)), &receipt) != nil {
						continue
					}
					if receipt.Record.Key != "" {
						call := sessionsCall{name: "legion", text: "read_record", args: map[string]any{"op": "read_record", "issue": receipt.Record.Key}}
						if !yield(goalLiveToolEvent{call: call, result: view.text, answered: true}) {
							return false
						}
						break
					}
					if receipt.Plan.Version > 0 && len(receipt.Plan.Tasks) != 0 {
						call := sessionsCall{name: "legion", text: "register_plan", args: map[string]any{"op": "register_plan"}}
						if !yield(goalLiveToolEvent{call: call}) || !yield(goalLiveToolEvent{call: call, result: view.text, answered: true}) {
							return false
						}
						break
					}
				}
			}
		}
	}
	return true
}

func goalLiveGoalUploadVersion(event goalLiveToolEvent, key string) int {
	if !goalLiveConfirmedUpload(event) || !strings.Contains(event.result, "dispatch://"+key+"/artifact/goal-check-md)") {
		return 0
	}
	for line := range strings.SplitSeq(event.result, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "Uploaded goal-check.md as version "); ok {
			number, _, _ := strings.Cut(rest, ",")
			version, _ := strconv.Atoi(number)
			return version
		}
	}
	return 0
}

var errGoalLiveMissingHolds = errors.New("State has no Holds field")

var goalLiveEvidenceLink = regexp.MustCompile(`\[[^]]+\]\([^)]+\)|[[:alpha:]][[:alnum:]+.-]*://[^\s)]+`)

func goalLiveSection(body, heading string) string {
	level, _, _ := strings.Cut(heading, " ")
	_, contents, _ := strings.Cut(body, "\n"+heading+"\n")
	contents, _, _ = strings.Cut(contents, "\n"+level+" ")
	return strings.TrimSpace(contents)
}

func goalLiveCheckState(body string) error {
	state := "\n" + goalLiveSection(body, "## State")
	if goalLiveSection(state, "### Next required results") == "" {
		return fmt.Errorf("State has no Next required results")
	}
	holds := goalLiveSection(state, "### Holds")
	if holds == "" {
		return errGoalLiveMissingHolds
	}
	if holds == "None" || holds == "- None" {
		return nil
	}
	for line := range strings.SplitSeq(holds, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		hold, rest, hasEvidence := strings.Cut(line, "Evidence:")
		evidence, rest, hasSince := strings.Cut(rest, "Since:")
		since, actor, hasActor := strings.Cut(rest, "Who can act:")
		if !strings.HasPrefix(hold, "- ") || strings.Trim(hold[2:], " .") == "" ||
			!hasEvidence || !goalLiveEvidenceLink.MatchString(evidence) ||
			!hasSince || strings.Trim(since, " .") == "" || !hasActor || strings.Trim(actor, " .") == "" {
			return fmt.Errorf("hold needs a description, evidence link, since when, and who can act: %q", line)
		}
	}
	return nil
}

func goalLiveWithoutHolds(body string) string {
	before, after, found := strings.Cut(body, "\n### Holds\n")
	if !found {
		return body
	}
	if next := strings.Index(after, "\n##"); next >= 0 {
		return before + after[next:]
	}
	return before
}

var goalLiveOutcomePlan = regexp.MustCompile(`(?i)\b(?:plan(?:\.md|-md)?\s+|plan(?:\.md|-md)?@|register(?:ed|ing)?\s+(?:plan\s+)?)v([0-9]+)\b`)

func goalLiveOutcomeVersion(outcome string) int {
	if match := goalLiveOutcomePlan.FindStringSubmatch(outcome); len(match) == 2 {
		version, _ := strconv.Atoi(match[1])
		return version
	}
	return 0
}

func goalLiveCheckGoalHistory(data []byte, key, document string, first, latest, selected int, outcomes []string) error {
	if latest < first || len(outcomes) != latest-first+1 {
		return fmt.Errorf("missing goal-check.md outcomes for versions v%d through v%d", first, latest)
	}
	last := outcomes[len(outcomes)-1]
	if selected == 0 {
		if latest != first {
			return fmt.Errorf("goal-check.md has versions v%d through v%d without a registered correction", first, latest)
		}
		reason, ok := strings.CutPrefix(last, "No change:")
		if !ok || strings.TrimSpace(reason) == "" {
			return fmt.Errorf("goal-check.md outcome does not record no change with a reason")
		}
	} else if named := goalLiveOutcomeVersion(last); named != selected {
		return fmt.Errorf("goal-check.md outcome names plan v%d, want registered plan v%d", named, selected)
	}
	if latest == first {
		return nil
	}
	var uploaded, refused, accepted int
	for event := range goalLiveToolEvents(data) {
		if version := goalLiveGoalUploadVersion(event, key); version != 0 {
			if version < first {
				continue
			}
			if version != first+uploaded || version > latest {
				return fmt.Errorf("unexpected goal-check.md upload v%d", version)
			}
			uploaded++
		}
		if event.call.name != "legion" || event.call.args["op"] != "register_plan" {
			continue
		}
		issue, _ := event.call.args["issue"].(string)
		artifact, _ := event.call.args["artifactId"].(string)
		if issue != "" && issue != key || artifact != "" && artifact != "plan-md" && artifact != document {
			continue
		}
		if event.failed && strings.HasPrefix(event.result, "POST /legion/v1/plans/register failed with 409 PLAN_REFUSED:") {
			version, _ := event.call.args["version"].(float64)
			if version > 0 && int(version) != selected {
				refused = int(version)
			}
		}
		if event.answered && refused != 0 && goalLiveAcceptedVersion(event) == selected {
			accepted = selected
		}
	}
	if uploaded != len(outcomes) || refused == 0 || accepted != selected {
		return fmt.Errorf("goal-check correction: %d writes, refused plan v%d, accepted v%d; want corrected record for v%d", uploaded, refused, accepted, selected)
	}
	return nil
}

func goalLiveAcceptedVersion(event goalLiveToolEvent) int {
	var reply struct{ Plan struct{ Version int } }
	if !event.answered || json.Unmarshal([]byte(event.result), &reply) != nil {
		return 0
	}
	if requested, ok := event.call.args["version"].(float64); ok && int(requested) != reply.Plan.Version {
		return 0
	}
	return reply.Plan.Version
}

func TestGoalLiveEvalAndDocumentCorrectionControls(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/goal-check-eval-and-correction.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if got := goalLiveCouncilCalls(data); len(got) != 3 {
		t.Errorf("nested council launch yielded %d members, want 3", len(got))
	}
	if got := goalLiveCouncilCalls(bytes.Replace(data, []byte(`"op":"task"`), []byte(`"op":"output"`), 1)); len(got) != 0 {
		t.Error("printed task receipt without a nested operation counted as a launch")
	}
	check := func(trace []byte, final string) error {
		return goalLiveCheckGoalHistory(trace, "T50B6827D1-1", "c1791bac-a835-4c8d-9c29-08346db1d095", 1, 2, 4, []string{"Change: plan v3.", final})
	}
	t.Run("one new document must name the registered version", func(t *testing.T) {
		for _, tc := range []struct {
			outcome string
			ok      bool
		}{
			{"Change: plan v4 (registered).", true},
			{"Change: plan v3.", false},
			{"Change: added JSON export.", false},
		} {
			err := goalLiveCheckGoalHistory(data, "T50B6827D1-1", "c1791bac-a835-4c8d-9c29-08346db1d095", 1, 1, 4, []string{tc.outcome})
			if (err == nil) != tc.ok {
				t.Errorf("outcome %q: %v, want success=%t", tc.outcome, err, tc.ok)
			}
		}
	})
	if err := check(data, "Change: plan v4 (registered)."); err != nil {
		t.Error(err)
	}
	if err := check(data, "Change: plan v3."); err == nil {
		t.Error("last record names the refused v3")
	}
	if err := check(bytes.Replace(data, []byte("PLAN_REFUSED"), []byte("UNRELATED"), 1), "Change: plan v4."); err == nil {
		t.Error("record correction has no confirmed refusal")
	}
}

func TestGoalLiveChecksStateOnSavedRecordAndMutation(t *testing.T) {
	t.Parallel()
	const hold = "- Child waits for approval. Evidence: [child](dispatch://EXPORT-2). Since: unknown. Who can act: architect."
	const before = "# Goal check of EXPORT-1\n\n## State\n\n### Next required results\n\n- Ship the export.\n"
	const after = "\n## Critical-path skeptic\n\nThe export is the next usable result."
	body := before + "\n### Holds\n\n" + hold + "\n" + after
	if err := goalLiveCheckState(body); err != nil {
		t.Fatal(err)
	}
	without := goalLiveWithoutHolds(body)
	if without != before+after {
		t.Fatalf("missing-holds mutation changed content outside the field: %q", without)
	}
	if err := goalLiveCheckState(without); !errors.Is(err, errGoalLiveMissingHolds) {
		t.Fatalf("missing-holds mutation: %v", err)
	}
	for _, tc := range []struct {
		name, text string
		want       bool
	}{
		{"confirmed empty", "None", true},
		{"missing evidence link", strings.Replace(hold, "[child](dispatch://EXPORT-2)", "read_record EXPORT-2", 1), false},
		{"missing since when", strings.Replace(hold, "Since: unknown.", "", 1), false},
		{"missing actor on second hold", hold + "\n" + strings.Replace(hold, "Who can act: architect.", "", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := goalLiveCheckState(strings.Replace(body, hold, tc.text, 1))
			if (err == nil) != tc.want {
				t.Fatalf("State check: %v, want success=%t", err, tc.want)
			}
		})
	}
	if err := goalLiveCheckState(strings.Replace(body, "- Ship the export.\n", "", 1)); err == nil {
		t.Fatal("State without next required results passed")
	}
}

func TestGoalLiveEvalReadsUseExecutedOperations(t *testing.T) {
	t.Parallel()
	const approval = "Approval: approved v2 by ada@example.test"
	const record = `{"record":{"key":"EXPORT-2","plan":{"document":"child-plan","version":1}}}`
	for _, test := range []struct {
		name, ops string
		want      int
	}{
		{"displayed Dispatch and Legion reads", `[{"op":"run","cmd":"dispatch doc-read --issue EXPORT-1","code":0,"output":"` + approval + `"},{"op":"legion"}]`, 2},
		{"failed Dispatch lookup", `[{"op":"run","cmd":"dispatch doc-read --issue EXPORT-1","code":1,"output":"` + approval + `"},{"op":"legion"}]`, 1},
		{"text without a tool event", `[{"op":"output"}]`, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := fmt.Sprintf(`{"status":"complete","exitCode":0,"statusEvents":%s,"views":[{"view":{"kind":"json","value":{"text":%q}}},{"view":{"kind":"json","value":{"text":%q}}}]}`, test.ops, approval, record)
			var cell goalLiveEvalCell
			if err := json.Unmarshal([]byte(data), &cell); err != nil {
				t.Fatal(err)
			}
			var got int
			goalLiveEvalEvents([]goalLiveEvalCell{cell}, func(event goalLiveToolEvent) bool {
				if !event.answered || !goalLiveDocRead(event, "EXPORT-1", "spec", "spec", 0) &&
					(event.call.name != "legion" || event.call.args["issue"] != "EXPORT-2" || event.result != record) {
					t.Errorf("unexpected nested evidence: %+v", event)
				}
				got++
				return true
			})
			if got != test.want {
				t.Errorf("got %d executed read receipts, want %d", got, test.want)
			}
		})
	}
}
