//go:build e2e

// The reads part two of dispatch://INFRA-175's c-live (approved_version_news_sessions_live_test.go,
// built with -tags e2e) makes of a session's transcript and of the comments on an issue, the word
// each of its runs ends with, and the steps it makes and the picks of them: which steps and arms a
// pick makes and the plan of them the script reads, which Envoy card counts as a holder told of a
// new version, which call of the architect's counts as its own envoy_publish to that holder's role
// topic, which comment counts as a parent's approving review of a child's new version, which tool
// result is the plugin refusing a daemon answer, and which word a run's line prints, which the
// script counts.
package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// The three variables that narrow a run of part two to one step, one arm or another count of
// runs (pickSessions), each unset for every step, each step's own arms and sessionsRuns.
const (
	sessionsStepEnv = "APPROVED_VERSION_NEWS_STEP"
	sessionsArmEnv  = "APPROVED_VERSION_NEWS_ARM"
	sessionsRunsEnv = "APPROVED_VERSION_NEWS_RUNS"
)

// The steps of part two, which the script counts under these names.
const (
	sessionsA4      = "a4-the-architect-tells-the-child-reviewer"
	sessionsOff     = "off-the-architect-tells-the-holders"
	sessionsAnswers = "answers-a-stale-reviewer-moves-back-a-current-one-comments"
)

// The two arms: the prompts this checkout composes, and the base commit's.
const (
	sessionsHead = "head"
	sessionsBase = "base"
)

// sessionsRuns is how many runs each arm makes of each step, unless APPROVED_VERSION_NEWS_RUNS
// names another count.
const sessionsRuns = 3

// sessionsStep is one step of part two: its name, which each run's line prints and the driver
// finds its body by (sessionsBodies, under the e2e tag); its word, which the script's last line
// names it by and APPROVED_VERSION_NEWS_STEP picks it by; the design gate its runs boot under; and
// the arms a run that picks no arm makes it in.
type sessionsStep struct {
	name, word string
	gates      config.DesignGate
	arms       []string
}

// sessionsSteps is every step of part two, in the order a run makes them. a4 and answers run in the
// head arm alone, since the base arm of each passed every run of the measurement the driver's
// file comment names. The table and sessionsRuns are the one copy of part two's steps, their arms
// and the count of runs: the script reads them from the plan the driver prints (sessionsPick.plan),
// and keeps only the measurement that retired each base arm (head_only), which the driver does not
// know.
var sessionsSteps = []sessionsStep{
	{sessionsA4, "a4", config.DesignGateRootIssues, []string{sessionsHead}},
	{sessionsOff, "off", config.DesignGateOff, []string{sessionsHead, sessionsBase}},
	{sessionsAnswers, "answers", config.DesignGateRootIssues, []string{sessionsHead}},
}

// sessionsPick is what one run of part two makes: the steps, the one arm every step runs in (""
// for each step's own arms: arms), and how many runs each arm makes of each step.
type sessionsPick struct {
	steps []sessionsStep
	arm   string
	runs  int
}

// arms is the arms the pick makes step in: its one arm, or else the step's own.
func (pick sessionsPick) arms(step sessionsStep) []string {
	if pick.arm != "" {
		return []string{pick.arm}
	}
	return step.arms
}

// plan is the plan of the runs the pick makes, as part two's driver prints it before its first
// run, and in place of every run under -part-two-plan (TestRealSessionsTellAndAnswerANewVersionLive):
// a line `plan step <word> <name> <arm>…` for each step the pick makes, in order, with each arm the
// pick makes that step in, and then `plan runs <n>`, how many runs each arm makes of each step.
// scripts/e2e/approved-version-news.sh reads part two's steps, arms and count of runs from these
// lines, for its counts and the driver's deadline.
func (pick sessionsPick) plan() string {
	var plan strings.Builder
	for _, step := range pick.steps {
		fmt.Fprintf(&plan, "plan step %s %s %s\n", step.word, step.name, strings.Join(pick.arms(step), " "))
	}
	fmt.Fprintf(&plan, "plan runs %d\n", pick.runs)
	return plan.String()
}

// pickSessions is the pick that APPROVED_VERSION_NEWS_STEP, APPROVED_VERSION_NEWS_ARM and
// APPROVED_VERSION_NEWS_RUNS name, given here as step, arm and runs: one step by its word, one
// arm for every step, and a count of runs of 1 or more. Each left empty picks every step, each
// step's own arms, or sessionsRuns runs. A value that names none of these is refused, naming what
// it may be.
func pickSessions(step, arm, runs string) (sessionsPick, error) {
	pick := sessionsPick{steps: sessionsSteps, runs: sessionsRuns}
	if step != "" {
		at := slices.IndexFunc(sessionsSteps, func(each sessionsStep) bool { return each.word == step })
		if at < 0 {
			words := make([]string, len(sessionsSteps))
			for i, each := range sessionsSteps {
				words[i] = each.word
			}
			return sessionsPick{}, fmt.Errorf("%s=%q names no step of part two: it is one of %s", sessionsStepEnv, step, strings.Join(words, ", "))
		}
		pick.steps = sessionsSteps[at : at+1]
	}
	switch arm {
	case "":
	case sessionsHead, sessionsBase:
		pick.arm = arm
	default:
		return sessionsPick{}, fmt.Errorf("%s=%q names no arm: it is %s or %s", sessionsArmEnv, arm, sessionsHead, sessionsBase)
	}
	if runs != "" {
		count, err := strconv.Atoi(runs)
		if err != nil || count < 1 {
			return sessionsPick{}, fmt.Errorf("%s=%q is no count of runs: it is a whole number of 1 or more", sessionsRunsEnv, runs)
		}
		pick.runs = count
	}
	return pick, nil
}

// sessionsNoteBeforeRound is task, a reviewer's start task as the daemon's start path stores it,
// ending with its review round's two sentences (reviewround.Sentences), with note put before those
// two, so that the task still ends with them and a delivery marked as ending with them
// (supervise.Delivery.RoundNamed) is sent as it stands, as the daemon's render puts news into a
// task (reviewround.Split). It answers false for a task that does not end with them, which no
// note can go into that way.
func sessionsNoteBeforeRound(task, note string) (string, bool) {
	body, sentences, named := reviewround.Split(task)
	if !named {
		return "", false
	}
	return body + " " + note + sentences, true
}

// sessionsOutcome is how one run of a step ended: the word its `run` line prints, which the script
// counts. Only a run that reached the step's assertion counts for its arm. A run that stopped
// before its assertion, or that the harness failed, says nothing about the prompts the arms differ
// in, so a base arm that lost a run that way has not failed.
type sessionsOutcome string

const (
	// sessionsPassed is a run whose assertion held.
	sessionsPassed sessionsOutcome = "PASS"
	// sessionsFailed is a run whose assertion did not hold: the sessions did not do what the step
	// asks of the arm's prompts.
	sessionsFailed sessionsOutcome = "FAIL"
	// sessionsSetup is a run that stopped before its assertion, on what the step needs first: a
	// holder that did not end its start turn in the run's bound, a reviewer the daemon never gave
	// its news, an architect that did not write the version the operator's task asks for, or, in
	// the a4 step, a child's architect that did not tell its parent of that version, so that no
	// parent reviewed it. The assertion of the a4 and off steps is the telling of that version,
	// which the head's prompt puts to a child's architect only once its parent's review approved
	// it, so a run in which it was never written, or never reviewed, never tried the telling, in
	// either arm.
	sessionsSetup sessionsOutcome = "SETUP"
	// sessionsHarness is a run the harness failed, which ends the proof in either arm: a fault of
	// the harness before or after the step's own outcome, up to the daemon's stop and the closes
	// of the run's cleanups (sessionsRunLine.printAtEnd), or a session whose `legion` tool could
	// not read the daemon (sessionsEnding).
	sessionsHarness sessionsOutcome = "HARNESS"
)

// sessionsUnwritten is why a run stopped before its assertion when Dispatch holds no version 2 of
// document with the operator's new words, words: held is whether Dispatch holds a version 2, and
// text is that version as Dispatch answers it. It is "" when the version holds the words.
func sessionsUnwritten(document string, held bool, text, words string) string {
	if held && strings.Contains(text, words) {
		return ""
	}
	return fmt.Sprintf("Dispatch holds no version 2 of %s with the new words: the architect did not make the edit the operator's task asks for, "+
		"so the run did not reach its assertion", document)
}

// sessionsJudged is the outcome of a step whose assertion is the telling of a version 2 that the
// operator's task asks the architect to write. A run that stopped before that assertion (stopped,
// the reason, is not ""), on a version the architect did not write (sessionsUnwritten) or, in the
// a4 step, one its parent never reviewed because the child's architect never told it of the
// version, is SETUP whatever else it shows, and counts for neither arm. Otherwise the run reached
// its assertion: it is FAIL, naming each part of it that did not hold (missed), or PASS.
func sessionsJudged(stopped string, missed []string) (sessionsOutcome, string) {
	switch {
	case stopped != "":
		return sessionsSetup, stopped
	case len(missed) > 0:
		return sessionsFailed, strings.Join(missed, "; ")
	}
	return sessionsPassed, ""
}

// sessionsEnding is the word and the reason a run's line prints. outcome and why are what the
// step's body answered, or HARNESS and its reason when the harness stopped the body first; failed
// is whether the run's test failed; refused names each session whose transcript holds the plugin's
// refusal of a daemon answer (refusedByContract). A refused session makes the run HARNESS whatever
// the body answered: its `legion` tool could not read the daemon, so the session worked without
// the record its prompt tells it to read, and the run says nothing of the prompts. A test that
// failed after the body answered makes the run HARNESS too: the proof ends at that failure, so the
// script must not count the body's word.
func sessionsEnding(outcome sessionsOutcome, why string, failed bool, refused []string) (sessionsOutcome, string) {
	switch {
	case len(refused) > 0:
		return sessionsHarness, "the legion plugin refused a daemon answer as a body the daemon API contract does not describe, " +
			"so these sessions ran with a `legion` tool that could not read the daemon: " + strings.Join(refused, "; ")
	case failed && outcome != sessionsHarness:
		ended := string(outcome)
		if outcome != sessionsPassed {
			ended += " (" + why + ")"
		}
		return sessionsHarness, "the harness failed after the step ended " + ended + "; the test log above names the failure"
	}
	return outcome, why
}

// sessionsRunLine is what a run's line prints from: the word and the reason the step's body
// answered, and each session whose transcript holds the plugin's refusal of a daemon answer
// (refusedByContract).
type sessionsRunLine struct {
	outcome sessionsOutcome
	why     string
	refused []string
}

// newSessionsRunLine is a run's line before its step answers. It is HARNESS, since a run the
// harness stops before its step answers holds no word of the step's.
func newSessionsRunLine() *sessionsRunLine {
	return &sessionsRunLine{outcome: sessionsHarness, why: "the harness failed; its log is above"}
}

// printAtEnd prints the line of the run called name when t, the run's subtest, ends, with the
// run's time and the model calls it made, as calls counts them. The print is a cleanup of t, and
// the run registers it first, so it runs last: a test runs its cleanups in the reverse order of
// their registration. The line then prints after the sessions end and their transcripts are kept,
// and after every cleanup the run registers later, the daemon's stop and the store's close among
// them, whichever of them stops the subtest. So a fault in any of them makes the line HARNESS
// (sessionsEnding), and the script does not count the step's word.
func (line *sessionsRunLine) printAtEnd(t *testing.T, name string, calls func() int64) {
	started, before := time.Now(), calls()
	t.Cleanup(func() {
		line.outcome, line.why = sessionsEnding(line.outcome, line.why, t.Failed(), line.refused)
		said := string(line.outcome)
		if line.outcome != sessionsPassed {
			said += ": " + line.why
		}
		fmt.Printf("run %s: %s in %ds, %d model calls\n", name, said, int(time.Since(started).Seconds()), calls()-before)
	})
}

// sessionsCheckID is the id of the one check of A4's child.
const sessionsCheckID = "c-reader-pages"

// The words a message must name of each step's change, any one of them, beside version 2.
var (
	// sessionsChecksChange is A4's: the changed check, or its new words.
	sessionsChecksChange = []string{sessionsCheckID, "with the page it read"}
	// sessionsSpecChange is the off step's: the new words, or the changed section's heading as the
	// news names it (`"Design"`) or as the spec writes it (`## Design`). The heading's word alone
	// names nothing, since "the approved design" holds it too.
	sessionsSpecChange = []string{`"Design"`, "## Design", "two pages"}
)

// sessionsVersion2 is a text naming version 2 of a document as a word of its own.
var sessionsVersion2 = regexp.MustCompile(`(?i)\b(version\s*2|v2)\b`)

// sessionsParentReviewLine is the proof's parent-approval marker.
func sessionsParentReviewLine(child, parent string) string {
	return fmt.Sprintf("Spec review of version 1 of the spec of the child issue that builds a reader that pages (dispatch://%s), by the architect of the parent issue that delivers that reader (dispatch://%s): approved", child, parent)
}

// sessionsApprovedReview returns the first comment on child that approves version 2 of its
// Verification document, or "" if none does. The proof's parent uses this form:
//
//	Spec review of version <n> of the spec of <child description> (dispatch://<child>), by <parent description> (dispatch://<parent>): approved
//
// It also takes the shorter line, `Spec review of <child> v<n> by <parent>: approved`, which still
// approves the child's version: a parent architect on an older Legion release posts it.
// Both forms also need a line opening `Verification document v2`. A review that requests changes,
// names another version of the Verification document, links to another child or parent, or only
// quotes an approval mid-line does not count. The a4 step checks the comment it posts
// (reviewAsParent) and fails the run if the comment does not count.
func sessionsApprovedReview(child, parent string, comments []string) string {
	childKey, parentKey := regexp.QuoteMeta(child), regexp.QuoteMeta(parent)
	verdict := regexp.MustCompile(`(?m)^Spec review of (?:` +
		`version \d+ of the spec of .+ \(dispatch://` + childKey + `\), by .+ \(dispatch://` + parentKey + `\)|` +
		childKey + ` v\d+ by ` + parentKey + `): approved$`)
	read := regexp.MustCompile(`(?m)^Verification document v2\b`)
	for _, body := range comments {
		if verdict.MatchString(body) && read.MatchString(body) {
			return body
		}
	}
	return ""
}

// sessionsTranscript is what one session's own transcript holds, as this proof reads it: the text
// of each Envoy message card, of each prompt it was given, both in the order the session read them
// (inputs), each tool call its model made, and the text of each tool result it was answered.
type sessionsTranscript struct {
	envoy   []string
	user    []string
	inputs  []string
	calls   []sessionsCall
	results []string
}

// sessionsCall is one tool call: the tool, its arguments, and the call as its transcript writes it.
// A call through the tool's xd:// device is the tool's own; eval code is the tool `eval`, whose
// code is its text.
type sessionsCall struct {
	name string
	args map[string]any
	text string
}

// sessionsReadTranscript is what body, a session file of Oh My Pi's, holds as this proof reads it:
// one JSON entry a line, and a line that is no entry skipped.
func sessionsReadTranscript(body []byte) sessionsTranscript {
	var read sessionsTranscript
	for _, line := range bytes.Split(body, []byte("\n")) {
		var entry struct {
			Type       string          `json:"type"`
			CustomType string          `json:"customType"`
			Content    json.RawMessage `json:"content"`
			Message    *struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		switch {
		case entry.Type == "custom_message" && entry.CustomType == "envoy-message":
			read.envoy = append(read.envoy, sessionsText(entry.Content))
			read.inputs = append(read.inputs, read.envoy[len(read.envoy)-1])
		case entry.Type == "message" && entry.Message != nil && entry.Message.Role == "user":
			read.user = append(read.user, sessionsText(entry.Message.Content))
			read.inputs = append(read.inputs, read.user[len(read.user)-1])
		case entry.Type == "message" && entry.Message != nil && entry.Message.Role == "assistant":
			var parts []struct {
				Type      string          `json:"type"`
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			_ = json.Unmarshal(entry.Message.Content, &parts)
			for _, part := range parts {
				if part.Type == "toolCall" {
					read.calls = append(read.calls, sessionsToolCall(part.Name, part.Arguments))
				}
			}
		case entry.Type == "message" && entry.Message != nil && entry.Message.Role == "toolResult":
			read.results = append(read.results, sessionsText(entry.Message.Content))
		}
	}
	return read
}

// sessionsText is a message's content as text: the string itself, or its text parts joined.
func sessionsText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(content, &parts)
	said := make([]string, 0, len(parts))
	for _, part := range parts {
		said = append(said, part.Text)
	}
	return strings.Join(said, "\n")
}

// sessionsToolCall is one call as this proof reads it, a device write read as its tool's call.
func sessionsToolCall(name string, raw json.RawMessage) sessionsCall {
	var args map[string]any
	_ = json.Unmarshal(raw, &args)
	if path, _ := args["path"].(string); name == "write" && strings.HasPrefix(strings.TrimSpace(path), "xd://") {
		content, _ := args["content"].(string)
		var inner map[string]any
		_ = json.Unmarshal([]byte(content), &inner)
		return sessionsCall{name: strings.TrimPrefix(strings.TrimSpace(path), "xd://"), args: inner, text: content}
	}
	if code, _ := args["code"].(string); name == "eval" {
		return sessionsCall{name: name, args: args, text: code}
	}
	return sessionsCall{name: name, args: args, text: string(raw)}
}

// calling is every call of tool, by itself, its device, or eval code that names it.
func (read sessionsTranscript) calling(tool string) []sessionsCall {
	var found []sessionsCall
	for _, call := range read.calls {
		if call.name == tool || (call.name == "eval" && strings.Contains(call.text, tool)) {
			found = append(found, call)
		}
	}
	return found
}

// toldOf is the first Envoy message card that names version 2 and any of change, and "" when none
// does. A card says nothing of who sent it or how: publishedTo reads that from the sender's own
// transcript.
func (read sessionsTranscript) toldOf(change ...string) string {
	for _, card := range read.envoy {
		if sessionsNamesChange(card, change...) {
			return card
		}
	}
	return ""
}

// publishedTo is the first envoy_publish call to topic whose message names version 2 and any of
// change, and false when none does. A call of the tool or of its xd:// device is read by its
// arguments, `topic` and `message`; eval code that calls it is read whole, so its code must hold
// the topic and the words. A message sent another way, such as envoy_send to a session or a
// Dispatch comment, is not a publish to the holder's role topic, whatever card it left.
func (read sessionsTranscript) publishedTo(topic string, change ...string) (sessionsCall, bool) {
	for _, call := range read.calling("envoy_publish") {
		to, _ := call.args["topic"].(string)
		message, _ := call.args["message"].(string)
		if call.name == "eval" && strings.Contains(call.text, topic) {
			to, message = topic, call.text
		}
		if strings.TrimSpace(to) == topic && sessionsNamesChange(message, change...) {
			return call, true
		}
	}
	return sessionsCall{}, false
}

// sessionsNamesChange says whether text names version 2 and any of change, the words of the change
// in any case.
func sessionsNamesChange(text string, change ...string) bool {
	if !sessionsVersion2.MatchString(text) {
		return false
	}
	lower := strings.ToLower(text)
	for _, words := range change {
		if strings.Contains(lower, strings.ToLower(words)) {
			return true
		}
	}
	return false
}

// sessionsContractRefusal is the refusal the plugin's daemon client throws when the daemon answers
// a route with a body the daemon API contract does not describe (LegionDaemonContractError,
// packages/pi-shared/src/daemon-client.ts), to the end of its line: the route, the status and the
// field that is wrong.
var sessionsContractRefusal = regexp.MustCompile(`[A-Z]+ /\S* answered \d+ with a body the daemon API contract does not describe: [^\n]*`)

// refusedByContract is the first refusal of a daemon answer (sessionsContractRefusal) that a tool
// result of the session holds, and "" when none does. Only a tool's result counts: that is what
// the session was answered, by the `legion` tool itself or by eval code that called it. A model's
// own text that quotes a refusal is no refusal.
func (read sessionsTranscript) refusedByContract() string {
	for _, result := range read.results {
		if refusal := sessionsContractRefusal.FindString(result); refusal != "" {
			return refusal
		}
	}
	return ""
}
