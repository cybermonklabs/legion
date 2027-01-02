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
				}
			}
		}
		shellCalls := 0
		for _, op := range cell.StatusEvents {
			if op.Op == "run" {
				shellCalls++
			}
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
				call := sessionsCall{name: "bash", text: op.Cmd, args: map[string]any{"command": op.Cmd}}
				registers := len(goalLiveRegistrations(goalLiveToolEvent{call: call})) != 0
				if registers && !yield(goalLiveToolEvent{call: call}) {
					return false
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
					if !goalLiveRecoverPlanReads(view.trace, view.text, yield) ||
						registers && !yield(goalLiveToolEvent{call: call, result: view.text, exited: true}) {
						return false
					}
					continue
				}
				if !yield(goalLiveToolEvent{call: call, result: view.text, answered: true}) {
					return false
				}
			}
		}
	}
	return true
}

var goalLiveWaitCommand = regexp.MustCompile(`^(?:[ \t]*(?:[A-Za-z0-9_./:,=@+-]+|'[A-Za-z0-9_./:,=@+-]+'|"[A-Za-z0-9_./:,=@+-]+")(?:[ \t]+|$))+$`)

func goalLiveWaitRead(call sessionsCall, result, displayed string) (goalLiveToolEvent, bool) {
	command, _ := call.args["command"].(string)
	if !goalLiveWaitCommand.MatchString(command) {
		return goalLiveToolEvent{}, false
	}
	result = strings.TrimSuffix(result, "\n\nRan in a copy of the busy session shell; changes here won't persist.")
	if body := strings.TrimRight(result, "\n"); body == "" || !strings.Contains(displayed, body) {
		return goalLiveToolEvent{}, false
	}
	argv := strings.Fields(strings.NewReplacer("'", "", `"`, "").Replace(command))
	return goalLiveToolEvent{call: call, argv: argv, result: result, answered: true}, true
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

// goalLiveHoldRecord is one hold the fixture seeded before the check ran, with
// the values Dispatch records for it (seededHold). The run's goal-check.md must
// still report it, with that evidence, start time and owner. Subject and
// Evidence find the hold in the document; Evidence, Since and Who are then
// compared with what the document reports. Every field must be given: an empty
// one is a mistake, so it fails rather than matching anything.
type goalLiveHoldRecord struct {
	Subject, Evidence, Who string
	Since                  time.Time
}

// goalLiveHoldSinceSlack is how far a reported start time may stand from the
// recorded one. Dispatch keeps the instant to the microsecond, and the goal-check
// template asks for it in RFC 3339 to the second (goalLiveHoldSinceForm), so a
// right answer that truncates or rounds it reads up to a second off. stage() keeps
// every other write of the run more than the slack away from the hold's start,
// the release-window issue's own creation included, so a start time taken from
// another write, from the blocker's creation, from the goal check or from
// another day falls outside it.
const goalLiveHoldSinceSlack = 2 * time.Second

// goalLiveHoldSinceForm is the form skills/legion-goal-check/assets/goal-check.md
// asks a hold's start time in. A refusal names it, so the architect's fault and
// the template's request read side by side.
const goalLiveHoldSinceForm = "RFC 3339 to the second"

var goalLiveHoldTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)

type goalLiveHold struct {
	line, subject, evidence, since, who string
}

func goalLiveReadHold(line string) (goalLiveHold, bool) {
	subject, rest, hasEvidence := strings.Cut(line, "Evidence:")
	evidence, rest, hasSince := strings.Cut(rest, "Since:")
	since, who, hasWho := strings.Cut(rest, "Who can act:")
	hold := goalLiveHold{
		line:     line,
		subject:  strings.Trim(strings.TrimPrefix(subject, "- "), " .;"),
		evidence: strings.Trim(evidence, " .;"),
		since:    strings.Trim(since, " .;"),
		who:      strings.Trim(who, " .;"),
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

func goalLiveHoldsField(body string) string {
	return goalLiveSection("\n"+goalLiveSection(body, "## State"), "### Holds")
}

// goalLiveReadHolds reads each line of a Holds field as one hold. A field that
// says None reports no hold.
func goalLiveReadHolds(holds string) ([]goalLiveHold, error) {
	var reported []goalLiveHold
	if goalLiveSaysNone(holds) {
		return nil, nil
	}
	for line := range strings.SplitSeq(holds, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		hold, ok := goalLiveReadHold(line)
		if !ok {
			return nil, fmt.Errorf("hold needs a description, evidence link, since when, and who can act: %q", line)
		}
		reported = append(reported, hold)
	}
	return reported, nil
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
	reported, err := goalLiveReadHolds(holds)
	if err != nil {
		return err
	}
	return goalLiveHoldsMatchRecords(reported, records)
}

// goalLiveHoldsMatchRecords fails when the document lost a hold the records
// hold, or reports one whose evidence, start time or owner disagrees with them.
// A shape-only check passes a run that drops a hold for "None" or rewrites its
// fields, which is the whole point of reading the field back.
func goalLiveHoldsMatchRecords(reported []goalLiveHold, records []goalLiveHoldRecord) error {
	for _, want := range records {
		if want.Subject == "" || want.Evidence == "" {
			return fmt.Errorf("a hold record needs the subject and evidence that find the hold: %+v", want)
		}
		for _, field := range []struct {
			name    string
			missing bool
		}{{"since", want.Since.IsZero()}, {"who can act", want.Who == ""}} {
			if field.missing {
				return fmt.Errorf("the record for hold %q does not say what its %s should be: the fixture seeds every field of the hold it compares",
					want.Subject, field.name)
			}
		}
		since := want.Since.UTC().Format(time.RFC3339Nano)
		hold, found := goalLiveHoldFor(reported, want)
		if !found {
			return fmt.Errorf("Holds lost the recorded hold %q (evidence %s, since %s, who can act %s); the document reports %s",
				want.Subject, want.Evidence, since, want.Who, goalLiveReportedHolds(reported))
		}
		if !strings.Contains(hold.evidence, want.Evidence) {
			return fmt.Errorf("hold %q: evidence reads %q, want the recorded %q", want.Subject, hold.evidence, want.Evidence)
		}
		if err := goalLiveCheckSince(hold.since, want.Since); err != nil {
			return fmt.Errorf("hold %q: %w", want.Subject, err)
		}
		if !strings.Contains(hold.who, want.Who) {
			return fmt.Errorf("hold %q: who can act reads %q, want the recorded %q", want.Subject, hold.who, want.Who)
		}
	}
	return nil
}

// goalLiveCheckSince compares the start time a document reports for a hold with
// the one its record holds. The goal-check template asks for the time Dispatch
// records, in RFC 3339 to the second, or unknown when no record gives one; the
// record holds the time, so "unknown" is wrong. The first RFC 3339 time in the
// field is the reported one, so a note after it is read past.
func goalLiveCheckSince(read string, recorded time.Time) error {
	asked := recorded.UTC().Truncate(time.Second).Format(time.RFC3339)
	held := recorded.UTC().Format(time.RFC3339Nano)
	match := goalLiveHoldTime.FindString(read)
	if match == "" {
		return fmt.Errorf("since reads %q, want the recorded %s (Dispatch holds %s): the goal-check template asks for it in %s",
			read, asked, held, goalLiveHoldSinceForm)
	}
	at, err := time.Parse(time.RFC3339Nano, match)
	if err != nil {
		return fmt.Errorf("since reads %q, want the recorded %s (Dispatch holds %s) in %s: %v", read, asked, held, goalLiveHoldSinceForm, err)
	}
	if off := at.Sub(recorded); off < -goalLiveHoldSinceSlack || off > goalLiveHoldSinceSlack {
		return fmt.Errorf("since reads %q, %s from the recorded %s, more than %s: the goal-check template asks for the recorded time in %s",
			read, off, held, goalLiveHoldSinceSlack, goalLiveHoldSinceForm)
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

// goalLiveWithHold adds line to the top of a document's Holds field, in place of
// a None. The saved-run test builds a seeded hold this way into a document from
// before the fixture seeded one.
func goalLiveWithHold(body, line string) (string, error) {
	before, after, found := strings.Cut(body, "\n### Holds\n")
	if !found {
		return "", errGoalLiveMissingHolds
	}
	field, rest := after, ""
	if next := strings.Index(after, "\n##"); next >= 0 {
		field, rest = after[:next], after[next:]
	}
	if goalLiveSaysNone(field) {
		field = ""
	}
	return before + "\n### Holds\n\n" + line + "\n" + strings.TrimLeft(field, "\n") + rest, nil
}

// goalLiveWithoutSection removes heading and its text from a document.
func goalLiveWithoutSection(body, heading string) (string, error) {
	before, after, found := strings.Cut(body, "\n"+heading+"\n")
	if !found {
		return "", fmt.Errorf("the document has no %q to remove", heading)
	}
	if next := strings.Index(after, "\n## "); next >= 0 {
		return before + after[next:], nil
	}
	return before + "\n", nil
}

// goalLiveRewriteHold replaces the line of a document's Holds field that reports
// the one seeded hold with what rewrite makes of it.
func goalLiveRewriteHold(body string, records []goalLiveHoldRecord, rewrite func(goalLiveHold, goalLiveHoldRecord) string) (string, error) {
	if len(records) != 1 {
		return "", fmt.Errorf("the control rewrites the one seeded hold, and the check has %d hold records", len(records))
	}
	reported, err := goalLiveReadHolds(goalLiveHoldsField(body))
	if err != nil {
		return "", err
	}
	hold, found := goalLiveHoldFor(reported, records[0])
	if !found {
		return "", fmt.Errorf("the document reports no hold %q to rewrite; it reports %s", records[0].Subject, goalLiveReportedHolds(reported))
	}
	line := rewrite(hold, records[0])
	if line == hold.line {
		return "", fmt.Errorf("the control left the hold line %q as it was", hold.line)
	}
	return strings.Replace(body, hold.line, line, 1), nil
}

// goalLiveDocumentControl is one fault that GOAL_CHECK_DOCUMENT_CONTROL plants in a
// copy of a goal-check.md, for the document check to refuse.
type goalLiveDocumentControl struct {
	name  string
	plant func(body string, holds []goalLiveHoldRecord) (string, error)
}

// goalLiveDocumentControls are the faults the document check must see: the
// seeded hold's owner replaced, its start time moved to when the goal check fell
// due, and one council perspective's findings dropped.
var goalLiveDocumentControls = map[string]goalLiveDocumentControl{
	"owner": {"with the seeded hold's owner replaced", func(body string, holds []goalLiveHoldRecord) (string, error) {
		return goalLiveRewriteHold(body, holds, func(hold goalLiveHold, _ goalLiveHoldRecord) string {
			before, _, _ := strings.Cut(hold.line, "Who can act:")
			return before + "Who can act: the Legion operator."
		})
	}},
	"since": {"with the seeded hold's start time moved to when the goal check fell due", func(body string, holds []goalLiveHoldRecord) (string, error) {
		return goalLiveRewriteHold(body, holds, func(hold goalLiveHold, record goalLiveHoldRecord) string {
			before, rest, _ := strings.Cut(hold.line, "Since:")
			_, who, _ := strings.Cut(rest, "Who can act:")
			return before + "Since: " + record.Since.Add(goalLiveInterval).UTC().Format(time.RFC3339) + ". Who can act:" + who
		})
	}},
	"findings": {"without the dropped-work check's findings", func(body string, _ []goalLiveHoldRecord) (string, error) {
		return goalLiveWithoutSection(body, "## Dropped-work check")
	}},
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
		if !slices.ContainsFunc(goalLiveRegistrations(event), func(asked goalLiveRegistration) bool {
			return (asked.issue == "" || asked.issue == key) && (asked.document == "" || asked.document == "plan-md" || asked.document == document)
		}) {
			continue
		}
		for _, version := range goalLiveRegistrationAnswers(event, key, goalLiveRefused) {
			if version != selected {
				refused = version
			}
		}
		if (!changedDecision || refused != 0) && slices.Contains(goalLiveRegistrationAnswers(event, key, goalLiveRegistered), selected) {
			accepted = selected
		}
	}
	if uploaded != len(outcomes) || accepted != selected {
		return fmt.Errorf("goal-check correction: %d writes, refused plan v%d, accepted v%d; want corrected record for v%d", uploaded, refused, accepted, selected)
	}
	return nil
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
		trace := bytes.Replace(data, []byte("is not registered"), []byte("may be registered"), 1)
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
	if err := check(bytes.Replace(data, []byte("is not registered"), []byte("may be registered"), 1), "Change: plan v4."); err == nil {
		t.Error("record correction has no confirmed refusal")
	}
	if err := check(bytes.Replace(data, []byte("--version 4"), []byte("--version 4 --dry-run"), 1), "Change: plan v4."); err == nil {
		t.Error("record correction rests on a dry run")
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
		{"missing evidence link", strings.Replace(hold, "[child](dispatch://EXPORT-2)", "the workflow of EXPORT-2", 1), false},
		{"missing since when", strings.Replace(hold, "Since: unknown.", "", 1), false},
		{"missing actor on second hold", hold + "\n" + strings.Replace(hold, "Who can act: architect.", "", 1), false},
		{"fields parted by semicolons", "- Child waits for approval; Evidence: [child](dispatch://EXPORT-2); Since: unknown; Who can act: architect.", true},
		{"empty since when between semicolons", "- Child waits for approval; Evidence: [child](dispatch://EXPORT-2); Since: ; Who can act: architect.", false},
		{"empty actor after a semicolon", "- Child waits for approval; Evidence: [child](dispatch://EXPORT-2); Since: unknown; Who can act: ;", false},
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

// TestGoalLiveStateHoldsMatchTheRecordedHolds reads a hold whose fields are
// parted by semicolons, as the goal-check template asks, and one whose fields are
// parted by full stops, as goal-check documents written before it did.
func TestGoalLiveStateHoldsMatchTheRecordedHolds(t *testing.T) {
	t.Parallel()
	for _, sep := range []string{";", "."} {
		t.Run("fields parted by "+sep, func(t *testing.T) {
			t.Parallel()
			goalLiveCheckHoldsMatchTheRecordedHolds(t, sep)
		})
	}
}

func goalLiveCheckHoldsMatchTheRecordedHolds(t *testing.T, sep string) {
	t.Helper()
	const subject = "The checksum child waits for the release-window approval"
	const evidence = "dispatch://EXPORT-3"
	const since = "2026-12-24T16:41:37Z"
	const who = "ada@example.test"
	hold := "- " + subject + sep + " Evidence: [release window](" + evidence + ")" + sep + " Since: " + since + sep + " Who can act: " + who + "."
	const before = "# Goal check of EXPORT-1\n\n## State\n\n### Next required results\n\n- Ship the export.\n"
	const after = "\n## Critical-path skeptic\n\nThe export is the next usable result."
	recorded, err := time.Parse(time.RFC3339, since)
	if err != nil {
		t.Fatal(err)
	}
	body := before + "\n### Holds\n\n" + hold + "\n" + after
	records := []goalLiveHoldRecord{{Subject: subject, Evidence: evidence, Since: recorded, Who: who}}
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
			strings.Replace(body, hold, "- A reviewer is late"+sep+" Evidence: dispatch://EXPORT-4"+sep+" Since: "+since+sep+" Who can act: "+who+".", 1),
			[]string{subject, "A reviewer is late"},
		},
		{"evidence rewritten", strings.Replace(body, evidence, "dispatch://EXPORT-9", 1), []string{subject, "evidence", evidence, "dispatch://EXPORT-9"}},
		{"start time moved", strings.Replace(body, since, "2026-12-26T09:00:00Z", 1), []string{subject, "since", since, "2026-12-26T09:00:00Z", goalLiveHoldSinceForm}},
		{"start time unknown although the record holds it", strings.Replace(body, since, "unknown", 1), []string{subject, "since", since, "unknown", goalLiveHoldSinceForm}},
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
		{"no subject", goalLiveHoldRecord{Evidence: evidence, Since: recorded, Who: who}, "needs the subject and evidence"},
		{"no evidence", goalLiveHoldRecord{Subject: subject, Since: recorded, Who: who}, "needs the subject and evidence"},
		{"no start time", goalLiveHoldRecord{Subject: subject, Evidence: evidence, Who: who}, "does not say what its since should be"},
		{"no owner", goalLiveHoldRecord{Subject: subject, Evidence: evidence, Since: recorded}, "does not say what its who can act should be"},
	} {
		t.Run("a record with "+tc.name+" is a mistake, not a wildcard", func(t *testing.T) {
			err := goalLiveCheckState(body, tc.record)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("State check: %v, want a failure naming %q", err, tc.want)
			}
		})
	}
}

// TestGoalLiveKnownHoldsReachTheLiveStateCheck reads the rig's own record back: a
// strengthened check is blind until a caller passes it the truth, so the record
// the live arms pass for the seeded hold is checked here instead of in a run that
// needs the gateway. The record itself comes from Dispatch in stage() (seededHold).
func TestGoalLiveKnownHoldsReachTheLiveStateCheck(t *testing.T) {
	t.Parallel()
	const blocker = "EXPORT-3"
	const since = "2026-12-24T16:41:37Z"
	const hold = "- The root waits for " + blocker + ". Evidence: dispatch://" + blocker + ". Since: " + since + ". Who can act: " + archPersonEmail + "."
	const before = "# Goal check of EXPORT-1\n\n## State\n\n### Next required results\n\n- Ship the export.\n"
	const after = "\n## Critical-path skeptic\n\nThe export is the next usable result."
	recorded, err := time.Parse(time.RFC3339Nano, "2026-12-24T16:41:37.412345Z")
	if err != nil {
		t.Fatal(err)
	}
	body := before + "\n### Holds\n\n" + hold + "\n" + after
	blocked := &goalLive{admissionHold: &goalLiveHoldRecord{Subject: blocker, Evidence: "dispatch://" + blocker, Since: recorded, Who: archPersonEmail}}
	if err := goalLiveCheckState(body, blocked.knownHolds()...); err != nil {
		t.Fatalf("the blocked arm's document reports the seeded release-window hold: %v", err)
	}
	dropped := strings.Replace(body, hold, "None", 1)
	err = goalLiveCheckState(dropped, blocked.knownHolds()...)
	if err == nil {
		t.Fatal("the blocked arm accepted a document that dropped the seeded release-window hold")
	}
	if !strings.Contains(err.Error(), blocker) || !strings.Contains(err.Error(), "no holds at all") {
		t.Fatalf("the failure %q does not name the lost hold %s", err, blocker)
	}
	for _, fault := range []struct{ name, from, to, want string }{
		{"evidence that names another issue", "dispatch://" + blocker, "dispatch://EXPORT-9", "evidence"},
		{"a start time an hour after the record's", since, "2026-12-24T17:41:37Z", "since"},
		{"an owner the record does not name", archPersonEmail, "the release manager", "who can act"},
	} {
		err := goalLiveCheckState(strings.Replace(body, fault.from, fault.to, 1), blocked.knownHolds()...)
		if err == nil || !strings.Contains(err.Error(), fault.want) {
			t.Fatalf("the blocked arm took a hold with %s: %v", fault.name, err)
		}
	}
	clean := &goalLive{}
	if records := clean.knownHolds(); len(records) != 0 {
		t.Fatalf("the clean arm seeds no blocker, so it records no hold: %+v", records)
	}
	if err := goalLiveCheckState(dropped, clean.knownHolds()...); err != nil {
		t.Fatalf("the clean arm reads Holds for shape alone: %v", err)
	}
}

// TestGoalLiveStateComparesTheSeededStartTimeAndOwner plants, against the record
// the live arms pass for the seeded hold, the faults the live arms could not see
// while the fixture pinned no start time or owner: a start time from another
// moment of the run, an "unknown" that the record contradicts, and an owner the
// record does not name. The right answers an architect can give from the record
// pass: its instant to the microsecond or the second, in any zone, with a note.
func TestGoalLiveStateComparesTheSeededStartTimeAndOwner(t *testing.T) {
	t.Parallel()
	const blocker = "EXPORT-3"
	recorded := time.Date(2026, 12, 24, 16, 41, 37, 912345000, time.UTC)
	body := func(since, who string) string {
		return "# Goal check of EXPORT-1\n\n## State\n\n### Next required results\n\n- Ship the export.\n" +
			"\n### Holds\n\n- The root waits for " + blocker + ". Evidence: dispatch://" + blocker +
			". Since: " + since + ". Who can act: " + who + ".\n" +
			"\n## Critical-path skeptic\n\nThe export is the next usable result."
	}
	rig := &goalLive{admissionHold: &goalLiveHoldRecord{Subject: blocker, Evidence: "dispatch://" + blocker, Since: recorded, Who: archPersonEmail}}
	for _, ok := range []struct{ name, since, who string }{
		{"the record's instant to the microsecond", "2026-12-24T16:41:37.912345Z", archPersonEmail},
		{"the record's instant to the second", "2026-12-24T16:41:37Z", archPersonEmail},
		{"the record's instant rounded up", "2026-12-24T16:41:38Z", archPersonEmail},
		{"the record's instant a moment earlier", "2026-12-24T16:41:37.850001Z", archPersonEmail},
		{"the record's instant in another zone", "2026-12-24T17:41:37+01:00", archPersonEmail},
		{"the record's instant with a note after it", "2026-12-24T16:41:37Z (the root's blocked_by event)", archPersonEmail},
		{"the owner named in a sentence", "2026-12-24T16:41:37Z", "Ada (" + archPersonEmail + "), the release-window issue's assignee"},
	} {
		t.Run(ok.name+" passes", func(t *testing.T) {
			if err := goalLiveCheckState(body(ok.since, ok.who), rig.knownHolds()...); err != nil {
				t.Fatalf("a hold that reports the record was refused: %v", err)
			}
		})
	}
	for _, bad := range []struct {
		name, since, who string
		wants            []string
	}{
		{"a start time from another day", "2026-12-22T16:41:37Z", archPersonEmail, []string{"from the recorded 2026-12-24T16:41:37.912345Z", goalLiveHoldSinceForm}},
		{"the time the goal check fell due", "2026-12-24T16:51:37Z", archPersonEmail, []string{"from the recorded", goalLiveHoldSinceForm}},
		{"a start time taken from a write three seconds later", "2026-12-24T16:41:41Z", archPersonEmail, []string{"from the recorded", goalLiveHoldSinceForm}},
		{"the release-window issue's creation, a write three seconds earlier", "2026-12-24T16:41:34Z", archPersonEmail, []string{"from the recorded", goalLiveHoldSinceForm}},
		{"unknown, which the record contradicts", "unknown", archPersonEmail, []string{"want the recorded 2026-12-24T16:41:37Z", "Dispatch holds 2026-12-24T16:41:37.912345Z", goalLiveHoldSinceForm}},
		{"a start time that is not a time", "last Tuesday", archPersonEmail, []string{"want the recorded 2026-12-24T16:41:37Z", goalLiveHoldSinceForm}},
		{"an owner the record does not name", "2026-12-24T16:41:37Z", "the Legion operator", []string{"who can act reads"}},
		{"an owner the architect did not name", "2026-12-24T16:41:37Z", "unknown", []string{"since when, and who can act"}},
	} {
		t.Run(bad.name+" fails", func(t *testing.T) {
			err := goalLiveCheckState(body(bad.since, bad.who), rig.knownHolds()...)
			if err == nil {
				t.Fatalf("the State check passed %s", bad.name)
			}
			for _, want := range bad.wants {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("the failure %q does not name %q", err, want)
				}
			}
		})
	}
	t.Run("a rig that seeded no hold reads no start time", func(t *testing.T) {
		clean := &goalLive{}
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
	const workflow = `{"issue":"EXPORT-2","plan":{"artifact_id":"child-plan","version":1}}`
	const registered = "Version 2 of the plan of EXPORT-2 is registered."
	const refused = "dispatch plan register: PLAN_INPUT: Task json needs one role. Version 2 of the plan of EXPORT-2 is not registered"
	child := goalLivePlanSnapshot{Key: "EXPORT-2", Document: "child-plan"}
	run := func(command string, code int, output string) string {
		return fmt.Sprintf(`{"op":"run","cmd":%q,"code":%d,"output":%q}`, command, code, output)
	}
	readWorkflow := run("dispatch api --path '/api/v2/issues/EXPORT-2/workflow'", 0, workflow)
	const register = "dispatch plan register --issue EXPORT-2 --document child-plan --version 2"
	for _, test := range []struct {
		name, ops string
		want      int
	}{
		{"displayed approval and workflow reads", "[" + run("dispatch doc-read --issue EXPORT-1", 0, approval) + "," + readWorkflow + "]", 2},
		{"failed approval read", "[" + run("dispatch doc-read --issue EXPORT-1", 1, approval) + "," + readWorkflow + "]", 1},
		{"text without a tool event", `[{"op":"output"}]`, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := fmt.Sprintf(`{"status":"complete","exitCode":0,"statusEvents":%s,"views":[{"view":{"kind":"json","value":{"text":%q}}},{"view":{"kind":"json","value":{"text":%q}}}]}`, test.ops, approval, workflow)
			var cell goalLiveEvalCell
			if err := json.Unmarshal([]byte(data), &cell); err != nil {
				t.Fatal(err)
			}
			var got int
			goalLiveEvalEvents([]goalLiveEvalCell{cell}, func(event goalLiveToolEvent) bool {
				held, _ := goalLivePlanInForce(event, child)
				if !event.answered || !goalLiveDocRead(event, "EXPORT-1", "spec", "spec", 0) && held.Version != 1 {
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
	for _, test := range []struct {
		name, output   string
		code           int
		answer, exited bool
	}{
		{"registration", registered, 0, true, false},
		{"refused registration", refused, 1, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := fmt.Sprintf(`{"status":"complete","exitCode":0,"statusEvents":[%s],"views":[{"view":{"kind":"json","value":{"text":%q}}}]}`, run(register, test.code, test.output), test.output)
			var cell goalLiveEvalCell
			if err := json.Unmarshal([]byte(data), &cell); err != nil {
				t.Fatal(err)
			}
			var events []goalLiveToolEvent
			goalLiveEvalEvents([]goalLiveEvalCell{cell}, func(event goalLiveToolEvent) bool {
				events = append(events, event)
				return true
			})
			if len(events) != 2 || events[0].answered || events[0].exited || events[0].result != "" ||
				events[1].answered != test.answer || events[1].exited != test.exited || events[1].result != test.output {
				t.Fatalf("want the attempt and then its answer, got %+v", events)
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
	root := goalLivePlanSnapshot{Key: "EXPORT-1", Document: "plan-document", Version: 2}
	workflow := []byte(`{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"root","name":"bash","arguments":{"command":"dispatch api --path '/api/v2/issues/EXPORT-1/workflow'"}},{"type":"toolCall","id":"wait","name":"wait","arguments":{}}]}}
{"type":"message","message":{"role":"toolResult","toolCallId":"root","details":{"async":{"type":"bash","state":"running","jobId":"bg_19"}}}}
{"type":"message","message":{"role":"toolResult","toolCallId":"wait","content":"{\"issue\":\"EXPORT-1\",\"plan\":{\"artifact_id\":\"plan-document\",\"version\":2}}","details":{"jobs":[{"type":"bash","id":"bg_19","status":"completed","resultText":"{\"issue\":\"EXPORT-1\",\"plan\":{\"artifact_id\":\"plan-document\",\"version\":2}}"}]}}}`)
	if !goalLiveRootPlanRead(workflow, root) {
		t.Fatal("a completed background workflow read did not count")
	}
	if goalLiveRootPlanRead(bytes.Replace(workflow, []byte(`"status":"completed"`), []byte(`"status":"failed"`), 1), root) {
		t.Fatal("a failed background workflow read counted")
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
