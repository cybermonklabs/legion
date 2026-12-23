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

const (
	sessionsStepEnv = "APPROVED_VERSION_NEWS_STEP"
	sessionsArmEnv  = "APPROVED_VERSION_NEWS_ARM"
	sessionsRunsEnv = "APPROVED_VERSION_NEWS_RUNS"
)

const (
	sessionsA4      = "a4-the-architect-tells-the-child-reviewer"
	sessionsOff     = "off-the-architect-tells-the-holders"
	sessionsAnswers = "answers-a-stale-reviewer-moves-back-a-current-one-comments"
)

const (
	sessionsHead = "head"
	sessionsBase = "base"
)

const sessionsRuns = 3

type sessionsStep struct {
	name, word string
	gates      config.DesignGate
	arms       []string
}

var sessionsSteps = []sessionsStep{
	{sessionsA4, "a4", config.DesignGateRootIssues, []string{sessionsHead}},
	{sessionsOff, "off", config.DesignGateOff, []string{sessionsHead, sessionsBase}},
	{sessionsAnswers, "answers", config.DesignGateRootIssues, []string{sessionsHead}},
}

type sessionsPick struct {
	steps []sessionsStep
	arm   string
	runs  int
}

func (pick sessionsPick) arms(step sessionsStep) []string {
	if pick.arm != "" {
		return []string{pick.arm}
	}
	return step.arms
}

func (pick sessionsPick) plan() string {
	var plan strings.Builder
	for _, step := range pick.steps {
		fmt.Fprintf(&plan, "plan step %s %s %s\n", step.word, step.name, strings.Join(pick.arms(step), " "))
	}
	fmt.Fprintf(&plan, "plan runs %d\n", pick.runs)
	return plan.String()
}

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

func sessionsNoteBeforeRound(task, note string) (string, bool) {
	body, sentences, named := reviewround.Split(task)
	if !named {
		return "", false
	}
	return body + " " + note + sentences, true
}

type sessionsOutcome string

const (
	sessionsPassed  sessionsOutcome = "PASS"
	sessionsFailed  sessionsOutcome = "FAIL"
	sessionsSetup   sessionsOutcome = "SETUP"
	sessionsHarness sessionsOutcome = "HARNESS"
)

func sessionsUnwritten(document string, held bool, text, words string) string {
	if held && strings.Contains(text, words) {
		return ""
	}
	return fmt.Sprintf("Dispatch holds no version 2 of %s with the new words: the architect did not make the edit the operator's task asks for, "+
		"so the run did not reach its assertion", document)
}

func sessionsJudged(stopped string, missed []string) (sessionsOutcome, string) {
	switch {
	case stopped != "":
		return sessionsSetup, stopped
	case len(missed) > 0:
		return sessionsFailed, strings.Join(missed, "; ")
	}
	return sessionsPassed, ""
}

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

type sessionsRunLine struct {
	outcome sessionsOutcome
	why     string
	refused []string
}

func newSessionsRunLine() *sessionsRunLine {
	return &sessionsRunLine{outcome: sessionsHarness, why: "the harness failed; its log is above"}
}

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

const sessionsCheckID = "c-reader-pages"

var (
	sessionsChecksChange = []string{sessionsCheckID, "with the page it read"}
	sessionsSpecChange   = []string{`"Design"`, "## Design", "two pages"}
)

var sessionsVersion2 = regexp.MustCompile(`(?i)\b(version\s*2|v2)\b`)

func sessionsParentReviewLine(child, parent string) string {
	return fmt.Sprintf("Spec review of version 1 of the spec of the child issue that builds a reader that pages (dispatch://%s), by the architect of the parent issue that delivers that reader (dispatch://%s): approved", child, parent)
}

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

type sessionsTranscript struct {
	envoy   []string
	user    []string
	inputs  []string
	calls   []sessionsCall
	results []string
}

type sessionsCall struct {
	name string
	args map[string]any
	text string
}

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

func (read sessionsTranscript) calling(tool string) []sessionsCall {
	var found []sessionsCall
	for _, call := range read.calls {
		if call.name == tool || (call.name == "eval" && strings.Contains(call.text, tool)) {
			found = append(found, call)
		}
	}
	return found
}

func (read sessionsTranscript) toldOf(change ...string) string {
	for _, card := range read.envoy {
		if sessionsNamesChange(card, change...) {
			return card
		}
	}
	return ""
}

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

var sessionsContractRefusal = regexp.MustCompile(`[A-Z]+ /\S* answered \d+ with a body the daemon API contract does not describe: [^\n]*`)

func (read sessionsTranscript) refusedByContract() string {
	for _, result := range read.results {
		if refusal := sessionsContractRefusal.FindString(result); refusal != "" {
			return refusal
		}
	}
	return ""
}
