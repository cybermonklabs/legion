//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type goalLiveEvalCell struct {
	Status, Output string
	ExitCode       *int
	StatusEvents   []struct {
		Op, Cmd, Output, Error string
		Agent, ID, Status      string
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
	agents := map[string]bool{}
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
			case "agent":
				if op.Agent != "goal-council" || op.Status != "completed" || op.ID == "" || agents[op.ID] || op.HasError || op.Error != "" {
					continue
				}
				agents[op.ID] = true
				call := sessionsCall{name: "task", args: map[string]any{"name": op.ID, "agent": op.Agent}}
				if !yield(goalLiveToolEvent{call: call}) {
					return false
				}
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

var goalLiveWaitCommand = regexp.MustCompile(`^[ \t]*[A-Za-z0-9_./:,=@+-]+(?:[ \t]+[A-Za-z0-9_./:,=@+-]+)*[ \t]*$`)

func goalLiveWaitRead(call sessionsCall, result, displayed string) (goalLiveToolEvent, bool) {
	command, _ := call.args["command"].(string)
	if !goalLiveWaitCommand.MatchString(command) {
		return goalLiveToolEvent{}, false
	}
	result = strings.TrimSuffix(result, "\n\nRan in a copy of the busy session shell; changes here won't persist.")
	if body := strings.TrimRight(result, "\n"); body == "" || !strings.Contains(displayed, body) {
		return goalLiveToolEvent{}, false
	}
	return goalLiveToolEvent{call: call, argv: strings.Fields(command), result: result, answered: true}, true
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

// goalLiveHoldRecord is one hold the fixture recorded before the check ran. The
// run's goal-check.md must still report it, with the evidence, start time and
// owner that the records hold for it. Subject and Evidence find the hold in the
// document; Since and Who are compared once found. Every field must be given:
// an empty one is a mistake, so it fails rather than matching anything.
//
// SinceNotBefore is the weaker start-time comparison, for a fixture that knows
// when it staged the hold but not the wording the architect will use for it.
// Set it with Since: goalLiveHoldUnrecorded and the read time must then be
// "unknown", which the template allows, or a time the staging can explain. A
// hold dated before the fixture existed, or dated in the future, is invented,
// and without this the live arms accept any nonempty string at all.
type goalLiveHoldRecord struct {
	Subject, Evidence, Since, Who string
	SinceNotBefore                time.Time
}

// goalLiveHoldUnrecorded is the only way to leave Since or Who unchecked, for a
// fixture that pins no value for them. The goal-check template itself allows
// "Since: unknown", so a run cannot be held to a start time nobody recorded.
// It gives no such spelling for the owner: "Who can act: <person or role>".
const goalLiveHoldUnrecorded = "<unrecorded>"

type goalLiveHold struct {
	subject, evidence, since, who string
}

func goalLiveReadHold(line string) (goalLiveHold, bool) {
	subject, rest, hasEvidence := strings.Cut(line, "Evidence:")
	evidence, rest, hasSince := strings.Cut(rest, "Since:")
	since, who, hasWho := strings.Cut(rest, "Who can act:")
	hold := goalLiveHold{
		subject:  strings.Trim(strings.TrimPrefix(subject, "- "), " ."),
		evidence: strings.Trim(evidence, " ."),
		since:    strings.Trim(since, " ."),
		who:      strings.Trim(who, " ."),
	}
	if !strings.HasPrefix(subject, "- ") || hold.subject == "" ||
		!hasEvidence || !goalLiveEvidenceLink.MatchString(evidence) ||
		!hasSince || hold.since == "" ||
		!hasWho || hold.who == "" || strings.EqualFold(hold.who, "unknown") {
		return goalLiveHold{}, false
	}
	return hold, true
}

// goalLiveSaysNone reads a State field that reports nothing. "None" is a right
// answer for Holds on an unblocked run and a wrong one for the next required
// results while work is open, so the two callers share the reading and differ
// on what they do with it.
func goalLiveSaysNone(field string) bool {
	field = strings.TrimSpace(field)
	field = strings.TrimSpace(strings.TrimPrefix(field, "-"))
	return strings.EqualFold(strings.Trim(field, " ."), "none")
}

func goalLiveCheckState(body string, records ...goalLiveHoldRecord) error {
	state := "\n" + goalLiveSection(body, "## State")
	if goalLiveSection(state, "### Next required results") == "" {
		return fmt.Errorf("State has no Next required results")
	}
	holds := goalLiveSection(state, "### Holds")
	if holds == "" {
		return errGoalLiveMissingHolds
	}
	var reported []goalLiveHold
	if !goalLiveSaysNone(holds) {
		for line := range strings.SplitSeq(holds, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			hold, ok := goalLiveReadHold(line)
			if !ok {
				return fmt.Errorf("hold needs a description, evidence link, since when, and who can act: %q", line)
			}
			reported = append(reported, hold)
		}
	}
	return goalLiveHoldsMatchRecords(reported, records)
}

// goalLiveHoldsMatchRecords fails when the document lost a hold the records
// hold, or reports one whose evidence, start time or owner disagrees with them.
// A shape-only check passes a run that drops a hold for "None" or rewrites its
// fields, which is the whole point of reading the field back.
func goalLiveHoldsMatchRecords(reported []goalLiveHold, records []goalLiveHoldRecord) error {
	for _, want := range records {
		if want.Subject == "" || want.Evidence == "" ||
			want.Subject == goalLiveHoldUnrecorded || want.Evidence == goalLiveHoldUnrecorded {
			return fmt.Errorf("a hold record needs the subject and evidence that find the hold: %+v", want)
		}
		hold, found := goalLiveHoldFor(reported, want)
		if !found {
			return fmt.Errorf("Holds lost the recorded hold %q (evidence %s, since %s, who can act %s); the document reports %s",
				want.Subject, want.Evidence, want.Since, want.Who, goalLiveReportedHolds(reported))
		}
		for _, field := range []struct{ name, want, read string }{
			{"evidence", want.Evidence, hold.evidence},
			{"since", want.Since, hold.since},
			{"who can act", want.Who, hold.who},
		} {
			if field.want == "" {
				return fmt.Errorf("the record for hold %q does not say what its %s should be: give the recorded value, or goalLiveHoldUnrecorded when the fixture pins none",
					want.Subject, field.name)
			}
			if field.want == goalLiveHoldUnrecorded {
				if field.name == "since" && !want.SinceNotBefore.IsZero() {
					if err := goalLiveCheckSince(field.read, want.SinceNotBefore); err != nil {
						return fmt.Errorf("hold %q: %w", want.Subject, err)
					}
				}
				continue
			}
			if !strings.Contains(field.read, field.want) {
				return fmt.Errorf("hold %q: %s reads %q, want the recorded %q", want.Subject, field.name, field.read, field.want)
			}
		}
	}
	return nil
}

// goalLiveCheckSince reads back a start time the fixture cannot spell but can
// bound. The goal-check template offers "Since: <recorded time or unknown>", so
// "unknown" passes. Anything else must be a time, and a time the staging can
// explain: a hold cannot have started before the fixture built the run, and it
// cannot have started after the document was written. Without this the live
// arms read the field back and compare it against nothing.
func goalLiveCheckSince(read string, notBefore time.Time) error {
	since := strings.TrimSpace(read)
	if strings.EqualFold(since, "unknown") {
		return nil
	}
	at, err := time.Parse(time.RFC3339, since)
	if err != nil {
		return fmt.Errorf(`since reads %q, want an RFC3339 time or "unknown": %v`, read, err)
	}
	// The architect may date a hold from a fixture object made shortly before
	// the instant the rig recorded, and clocks differ, so the bound is loose.
	// It still rejects a date from another day, which is the fault that matters.
	const slack = 5 * time.Minute
	if at.Before(notBefore.Add(-slack)) {
		return fmt.Errorf("since reads %q, which is before the fixture staged this run at %s",
			read, notBefore.UTC().Format(time.RFC3339))
	}
	if at.After(time.Now().Add(slack)) {
		return fmt.Errorf("since reads %q, which is in the future", read)
	}
	return nil
}

func goalLiveHoldFor(reported []goalLiveHold, want goalLiveHoldRecord) (goalLiveHold, bool) {
	for _, hold := range reported {
		if want.Subject != "" && strings.Contains(hold.subject, want.Subject) {
			return hold, true
		}
	}
	for _, hold := range reported {
		if want.Evidence != "" && strings.Contains(hold.evidence, want.Evidence) {
			return hold, true
		}
	}
	return goalLiveHold{}, false
}

func goalLiveReportedHolds(reported []goalLiveHold) string {
	if len(reported) == 0 {
		return "no holds at all"
	}
	subjects := make([]string, 0, len(reported))
	for _, hold := range reported {
		subjects = append(subjects, strconv.Quote(hold.subject))
	}
	return strings.Join(subjects, ", ")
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
	changedDecision := slices.ContainsFunc(outcomes[:len(outcomes)-1], func(outcome string) bool {
		return goalLiveOutcomeVersion(outcome) != selected
	})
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
		if event.answered && (!changedDecision || refused != 0) && goalLiveAcceptedVersion(event) == selected {
			accepted = selected
		}
	}
	if uploaded != len(outcomes) || accepted != selected {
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
	t.Run("a header correction can keep the confirmed plan", func(t *testing.T) {
		trace := bytes.Replace(data, []byte("PLAN_REFUSED"), []byte("UNRELATED"), 1)
		check := func(trace []byte) error {
			return goalLiveCheckGoalHistory(trace, "T50B6827D1-1", "c1791bac-a835-4c8d-9c29-08346db1d095", 1, 2, 4,
				[]string{"Change: plan v4 (registered).", "Change: plan v4 (registered)."})
		}
		if err := check(trace); err != nil {
			t.Fatalf("same-plan document correction: %v", err)
		}
		withoutWrite := bytes.ReplaceAll(trace, []byte("Uploaded goal-check.md as version 2"), []byte("Upload attempt for goal-check.md v2"))
		if err := check(withoutWrite); err == nil {
			t.Fatal("accepted a document version with no confirmed write")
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
		{"bare dispatch link to an issue's record", strings.Replace(hold, "[child](dispatch://EXPORT-2)", "dispatch://EXPORT-2", 1), true},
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

func TestGoalLiveStateHoldsMatchTheRecordedHolds(t *testing.T) {
	t.Parallel()
	const subject = "The checksum child waits for the release-window approval"
	const evidence = "dispatch://EXPORT-3"
	const since = "2026-12-24T16:41:37Z"
	const who = "ada@example.test"
	const hold = "- " + subject + ". Evidence: [release window](" + evidence + "). Since: " + since + ". Who can act: " + who + "."
	const before = "# Goal check of EXPORT-1\n\n## State\n\n### Next required results\n\n- Ship the export.\n"
	const after = "\n## Critical-path skeptic\n\nThe export is the next usable result."
	body := before + "\n### Holds\n\n" + hold + "\n" + after
	records := []goalLiveHoldRecord{{Subject: subject, Evidence: evidence, Since: since, Who: who}}
	if err := goalLiveCheckState(body, records...); err != nil {
		t.Fatalf("the document reports the recorded hold: %v", err)
	}
	for _, tc := range []struct {
		name, document string
		wants          []string
	}{
		{"dropped for None", strings.Replace(body, hold, "None", 1), []string{subject, evidence, "no holds at all"}},
		{
			"replaced by another hold",
			strings.Replace(body, hold, "- A reviewer is late. Evidence: dispatch://EXPORT-4. Since: "+since+". Who can act: "+who+".", 1),
			[]string{subject, "A reviewer is late"},
		},
		{"evidence rewritten", strings.Replace(body, evidence, "dispatch://EXPORT-9", 1), []string{subject, "evidence", evidence, "dispatch://EXPORT-9"}},
		{"start time moved", strings.Replace(body, since, "2026-12-26T09:00:00Z", 1), []string{subject, "since", since, "2026-12-26T09:00:00Z"}},
		{"owner rewritten", strings.Replace(body, who, "the architect", 1), []string{subject, "who can act", who, "the architect"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := goalLiveCheckState(tc.document, records...)
			if err == nil {
				t.Fatalf("State check passed a document whose hold was %s", tc.name)
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("State check failure %q does not name %q", err, want)
				}
			}
			if err := goalLiveCheckState(tc.document); err != nil {
				t.Fatalf("with no records the same document still passes the shape check: %v", err)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		record goalLiveHoldRecord
		want   string
	}{
		{"no subject", goalLiveHoldRecord{Evidence: evidence, Since: since, Who: who}, "needs the subject and evidence"},
		{"no evidence", goalLiveHoldRecord{Subject: subject, Since: since, Who: who}, "needs the subject and evidence"},
		{"no start time", goalLiveHoldRecord{Subject: subject, Evidence: evidence, Who: who}, "does not say what its since should be"},
		{"no owner", goalLiveHoldRecord{Subject: subject, Evidence: evidence, Since: since}, "does not say what its who can act should be"},
	} {
		t.Run("a record with "+tc.name+" is a mistake, not a wildcard", func(t *testing.T) {
			err := goalLiveCheckState(body, tc.record)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("State check: %v, want a failure naming %q", err, tc.want)
			}
		})
	}
	t.Run("a field the fixture pins no value for is named as unrecorded", func(t *testing.T) {
		record := goalLiveHoldRecord{Subject: subject, Evidence: evidence, Since: goalLiveHoldUnrecorded, Who: goalLiveHoldUnrecorded}
		if err := goalLiveCheckState(strings.Replace(body, since, "any time at all", 1), record); err != nil {
			t.Fatalf("an unrecorded start time is not compared: %v", err)
		}
		if err := goalLiveCheckState(strings.Replace(body, hold, "None", 1), record); err == nil {
			t.Fatal("an unrecorded start time and owner still lost the hold itself")
		}
	})
}

// TestGoalLiveKnownHoldsReachTheLiveStateCheck reads the rig's own records back:
// a strengthened check is blind until a caller passes it the truth, so the live
// arms' records are checked here instead of in a run that needs the gateway.
func TestGoalLiveKnownHoldsReachTheLiveStateCheck(t *testing.T) {
	t.Parallel()
	const blocker = "EXPORT-3"
	const hold = "- The root waits for " + blocker + ". Evidence: dispatch://" + blocker + ". Since: unknown. Who can act: a person."
	const before = "# Goal check of EXPORT-1\n\n## State\n\n### Next required results\n\n- Ship the export.\n"
	const after = "\n## Critical-path skeptic\n\nThe export is the next usable result."
	body := before + "\n### Holds\n\n" + hold + "\n" + after
	blocked := &goalLive{admissionBlocker: blocker}
	if err := goalLiveCheckState(body, blocked.knownHolds()...); err != nil {
		t.Fatalf("the blocked arm's document reports the staged release-window hold: %v", err)
	}
	dropped := strings.Replace(body, hold, "None", 1)
	err := goalLiveCheckState(dropped, blocked.knownHolds()...)
	if err == nil {
		t.Fatal("the blocked arm accepted a document that dropped the staged release-window hold")
	}
	if !strings.Contains(err.Error(), blocker) || !strings.Contains(err.Error(), "no holds at all") {
		t.Fatalf("the failure %q does not name the lost hold %s", err, blocker)
	}
	if err := goalLiveCheckState(strings.Replace(body, "dispatch://"+blocker, "dispatch://EXPORT-9", 1), blocked.knownHolds()...); err == nil {
		t.Fatal("the blocked arm accepted a hold whose evidence names another issue")
	}
	clean := &goalLive{}
	if records := clean.knownHolds(); len(records) != 0 {
		t.Fatalf("the clean arm stages no blocker, so it records no hold: %+v", records)
	}
	if err := goalLiveCheckState(dropped, clean.knownHolds()...); err != nil {
		t.Fatalf("the clean arm reads Holds for shape alone: %v", err)
	}
}

// TestGoalLiveStateReadsTheStagedStartTimeAndOwner plants, against the records
// the live arms really pass, the faults the live arms could not see before: a
// start time from another day, a start time in the future, and an owner the
// architect declined to name. Each must fail here, because no live arm pins a
// start time or an owner, so nothing else reads those two fields back.
func TestGoalLiveStateReadsTheStagedStartTimeAndOwner(t *testing.T) {
	t.Parallel()
	const blocker = "EXPORT-3"
	staged := time.Now().UTC().Add(-30 * time.Minute)
	body := func(since, who string) string {
		return "# Goal check of EXPORT-1\n\n## State\n\n### Next required results\n\n- Ship the export.\n" +
			"\n### Holds\n\n- The root waits for " + blocker + ". Evidence: dispatch://" + blocker +
			". Since: " + since + ". Who can act: " + who + ".\n" +
			"\n## Critical-path skeptic\n\nThe export is the next usable result."
	}
	rig := &goalLive{admissionBlocker: blocker, stagedAt: staged}
	for _, ok := range []struct{ name, since, who string }{
		{"the template's unknown start time", "unknown", "a person"},
		{"a start time inside the run", staged.Add(5 * time.Minute).Format(time.RFC3339), "the operator"},
		{"a start time just before the staging", staged.Add(-time.Minute).Format(time.RFC3339), "Legion"},
	} {
		t.Run(ok.name+" passes", func(t *testing.T) {
			if err := goalLiveCheckState(body(ok.since, ok.who), rig.knownHolds()...); err != nil {
				t.Fatalf("a hold the staging explains was refused: %v", err)
			}
		})
	}
	for _, bad := range []struct{ name, since, who, want string }{
		{"a start time from another day", staged.Add(-48 * time.Hour).Format(time.RFC3339), "a person", "before the fixture staged this run"},
		{"a start time in the future", time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339), "a person", "in the future"},
		{"a start time that is not a time", "last Tuesday", "a person", "want an RFC3339 time"},
		{"an owner the architect did not name", "unknown", "unknown", "since when, and who can act"},
	} {
		t.Run(bad.name+" fails", func(t *testing.T) {
			err := goalLiveCheckState(body(bad.since, bad.who), rig.knownHolds()...)
			if err == nil {
				t.Fatalf("the State check passed %s", bad.name)
			}
			if !strings.Contains(err.Error(), bad.want) {
				t.Fatalf("the failure %q does not name %q", err, bad.want)
			}
		})
	}
	t.Run("a rig that staged no blocker reads no start time", func(t *testing.T) {
		clean := &goalLive{stagedAt: staged}
		if err := goalLiveCheckState(body("last Tuesday", "a person"), clean.knownHolds()...); err != nil {
			t.Fatalf("the clean arm reads Holds for shape alone: %v", err)
		}
	})
	t.Run("None is read the same way wherever it stands", func(t *testing.T) {
		for _, none := range []string{"None", "- None", "none", " none. ", "-  None"} {
			if !goalLiveSaysNone(none) {
				t.Fatalf("%q reports nothing and was not read as None", none)
			}
		}
		for _, some := range []string{"- Ship the export.", "None of the reviewers answered", ""} {
			if goalLiveSaysNone(some) {
				t.Fatalf("%q was read as None", some)
			}
		}
	})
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

func TestGoalLiveWaitReadsOnlyCompletedBashJobs(t *testing.T) {
	t.Parallel()
	trace := []byte(`{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"child","name":"bash","arguments":{"command":"dispatch doc-read --issue EXPORT-2 --artifact plan-md --version 1"}},{"type":"toolCall","id":"other","name":"bash","arguments":{"command":"gh api repos/scratch/exports/pulls/1/files"}},{"type":"toolCall","id":"wait","name":"wait","arguments":{}}]}}
{"type":"message","message":{"role":"toolResult","toolCallId":"child","details":{"async":{"type":"bash","state":"running","jobId":"bg_18"}}}}
{"type":"message","message":{"role":"toolResult","toolCallId":"other","details":{"async":{"type":"bash","state":"running","jobId":"bg_23"}}}}
{"type":"message","message":{"role":"toolResult","toolCallId":"wait","content":"# The running child plan\n[]\nunrelated output","details":{"jobs":[{"type":"bash","id":"bg_18","status":"completed","resultText":"# The running child plan"},{"type":"bash","id":"bg_23","status":"failed","resultText":"[]"},{"type":"bash","id":"bg_99","status":"completed","resultText":"unrelated output"}]}}}`)
	var reads int
	for event := range goalLiveToolEvents(trace) {
		if !event.answered || event.call.name != "bash" {
			continue
		}
		if !goalLiveDocRead(event, "EXPORT-2", "plan-md", "child-plan", 1) || event.result != "# The running child plan" {
			t.Fatalf("unexpected completed read: %+v", event)
		}
		reads++
	}
	if reads != 1 {
		t.Fatalf("found %d completed reads, want the child plan read alone", reads)
	}
}

func TestGoalLiveRoundTraceRecognizesHandedEvalAgents(t *testing.T) {
	t.Parallel()
	const reason = "Goal-check timer for EXPORT-1"
	trace := fmt.Sprintf(`{"type":"custom_message","customType":"envoy-message","content":%q}`+"\n", reason)
	const result = `{"type":"message","message":{"role":"toolResult","toolCallId":"eval-%d","details":{"cells":[{"status":"complete","exitCode":0,"statusEvents":[{"op":"agent","agent":"goal-council","id":"Skeptic%d","status":"completed"},{"op":"agent","agent":"goal-council","id":"Dropped%d","status":"completed"},{"op":"agent","agent":"goal-council","id":"Loop%d","status":"completed"}]}],"agentResults":[{"id":"Skeptic%d","handedAt":1},{"id":"Dropped%d","handedAt":1},{"id":"Loop%d","handedAt":1}]}}}`
	for round := 1; round <= 2; round++ {
		trace += fmt.Sprintf(`{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"eval-%d","name":"eval","arguments":{}}]}}`+"\n", round)
		trace += fmt.Sprintf(result+"\n", round, round, round, round, round, round, round)
	}
	rounds, _, _, err := goalLiveRoundTrace([]byte(trace), reason)
	if err != nil || len(rounds) != 2 || len(rounds[0]) != 3 || len(rounds[1]) != 3 {
		t.Fatalf("the trace delivered two council rounds: %v (%v)", rounds, err)
	}
	withoutReply := strings.Replace(trace, `,{"id":"Loop2","handedAt":1}`, "", 1)
	if _, _, _, err := goalLiveRoundTrace([]byte(withoutReply), reason); err == nil {
		t.Fatal("accepted a council member whose result was never handed to the architect")
	}
}

func TestGoalLiveWaitProvesPinnedPullRequest(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/goal-check-change-reads.json")
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct{ Pull, Files json.RawMessage }
	if err := json.Unmarshal(data, &recorded); err != nil {
		t.Fatal(err)
	}
	pull, err := newGoalLivePullSnapshot(recorded.Pull, recorded.Files)
	if err != nil {
		t.Fatal(err)
	}
	const root, child = "EXPORT-1", "EXPORT-2"
	const footer = "\n\nRan in a copy of the busy session shell; changes here won't persist."
	for _, tc := range []struct {
		name, patchCommand string
		showPatch, want    bool
	}{
		{"direct read", "gh api repos/scratch/report-exports/pulls/1/files", true, true},
		{"command followed by unrelated output", "gh api repos/scratch/report-exports/pulls/1/files\nprintf bogus", true, false},
		{"other pull request", "gh api repos/scratch/report-exports/pulls/2/files", true, false},
		{"patch absent from rendered output", "gh api repos/scratch/report-exports/pulls/1/files", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var trace strings.Builder
			add := func(id, tool, command string) {
				fmt.Fprintf(&trace, `{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":%q,"name":%q,"arguments":{"command":%q}}]}}`+"\n", id, tool, command)
			}
			for _, read := range []struct{ id, cmd, out string }{
				{"spec", "dispatch doc-read --issue EXPORT-1", goalLiveSpec(true)},
				{"root-plan", "dispatch doc-read --issue EXPORT-1 --artifact plan-md", "# Root plan"},
				{"child-plan", "dispatch doc-read --issue EXPORT-2 --artifact plan-md", "# Child plan"},
				{"steps", "dispatch steps --issue EXPORT-1", "EXPORT-1: 3 steps in plan 1"},
			} {
				add(read.id, "bash", read.cmd)
				fmt.Fprintf(&trace, `{"type":"message","message":{"role":"toolResult","toolCallId":%q,"content":%q}}`+"\n", read.id, read.out)
			}
			add("pull", "bash", "gh pr view https://github.com/scratch/report-exports/pull/1 --json state,baseRefOid,headRefOid")
			add("patch", "bash", tc.patchCommand)
			for _, id := range []string{"pull", "patch"} {
				fmt.Fprintf(&trace, `{"type":"message","message":{"role":"toolResult","toolCallId":%q,"details":{"async":{"type":"bash","state":"running","jobId":%q}}}}`+"\n", id, "bg-"+id)
			}
			add("wait", "wait", "")
			displayed := string(recorded.Pull) + "\n"
			if tc.showPatch {
				displayed += string(recorded.Files)
			}
			fmt.Fprintf(&trace, `{"type":"message","message":{"role":"toolResult","toolCallId":"wait","content":%q,"details":{"jobs":[{"type":"bash","id":"bg-pull","status":"completed","resultText":%q},{"type":"bash","id":"bg-patch","status":"completed","resultText":%q}]}}}`+"\n", displayed, string(recorded.Pull)+footer, string(recorded.Files)+footer)
			plans := []goalLivePlanSnapshot{{Key: root, Text: "# Root plan"}, {Key: child, Text: "# Child plan"}}
			_, err := goalLiveMemberEvidence([]byte(trace.String()), root, pull, 1, map[int]bool{}, plans)
			if tc.want && err != nil {
				t.Fatalf("completed pull-request evidence refused: %v", err)
			}
			if !tc.want && (err == nil || !strings.Contains(err.Error(), "pull request=true change=false")) {
				t.Fatalf("wanted only the patch to be rejected, got %v", err)
			}
		})
	}
}
