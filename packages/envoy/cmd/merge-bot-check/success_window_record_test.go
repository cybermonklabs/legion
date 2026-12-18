package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// The recorded runs: the measurement with each outcome of merge-async, each fault and each UNKNOWN
// case, each recorded live against the stand-in as TestSuccessWindowStandIn runs it.
func TestSuccessWindowFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"pass", 0, ""},
		{"stack-failed", 0, ""},
		{"keep-success", 1, "after-stop: GitHub merged the agent's call"},
		{"old-head", 1, "new-head: GitHub merged the agent's call on #6 at its earlier head"},
		{"plain-limit-refused", 3, "plain-limit: GitHub refused the agent's merge of #2 right after the bot's success"},
		{"stack-limit-refused", 3, "stack:"},
		{"async-pending", 3, `stack: merge-async on #4 reads "pending"`},
		{"bot-other-app", 3, "GH_TOKEN posts as App 15368"},
		{"agent-other-app", 3, "GH_AGENT_TOKEN opens pull requests as other-agent[bot]"},
		{"agent-checks-write", 3, "holds checks write"},
		{"checks-unread", 3, "check-runs: HTTP 502"},
		{"merge-unread", 3, "merge: HTTP 502"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "success-window", tc)
		})
	}
}

// A recorded run replays as it was recorded: the record of a replay holds the same facts.
func TestSuccessWindowRecordReplaysWhole(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "record.json")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"success-window", "--from-file", "testdata/success-window/pass.json", "--record", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	before, after := readFixture[successWindowRecord](t, "success-window", "pass"), successWindowRecord{}
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &after)
	}
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("the replay's record differs from the recorded run (%v)", err)
	}
}

// windowPlant is one rule broken in a copy of a recorded run, and what the check must say of it: a
// FAIL or UNKNOWN line holding says, or a pass where says is empty.
type windowPlant struct {
	name    string
	fixture string // pass.json where empty
	plant   func(*successWindowRecord)
	fail    bool
	says    string
}

// Each rule of the check, broken alone in a copy of pass.json or stack-failed.json, is named by a
// line of its kind; a fact the rule does not read leaves the run passing.
func TestSuccessWindowChecksEachRule(t *testing.T) {
	t.Parallel()
	const agent = windowAppSlug + "[bot]"
	planted := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	merged := func(m *windowMerge, parent string) {
		m.HTTPStatus, m.Merged, m.MergeSHA, m.Message = http.StatusOK, true, "planted-merge", "Pull Request successfully merged"
		m.After.Head, m.After.MergedAt, m.After.MergeCommitSHA, m.After.MergedBy, m.After.MergeParents = m.SHA, &planted, "planted-merge", agent, []string{parent}
	}
	refused := func(m *windowMerge) {
		m.HTTPStatus, m.Merged, m.MergeSHA, m.Message = http.StatusMethodNotAllowed, false, "", "Repository rule violations found\n\nRequired status check \"merge-bot\" is expected.\n\n"
		m.After.MergedAt, m.After.MergeCommitSHA, m.After.MergedBy, m.After.MergeParents = nil, "", "", nil
	}
	mergeBot := func(id int64, head, conclusion string, app int64) checkRun {
		var c checkRun
		c.ID, c.Name, c.HeadSHA, c.Conclusion, c.App.ID = id, "merge-bot", head, conclusion, app
		return c
	}
	const later = int64(1) << 40 // an id above every recorded check run's
	// ruleOf is the index of the recorded ruleset's rule of typ, -1 for none.
	ruleOf := func(r *successWindowRecord, typ string) int {
		for i := range r.Ruleset.Rules {
			if r.Ruleset.Rules[i].Type == typ {
				return i
			}
		}
		return -1
	}
	for _, tc := range []windowPlant{
		// Both tokens are App 5341240's: the bot's with checks write, the agent's without.
		{name: "the bot's App unread", plant: func(r *successWindowRecord) { r.BotApp = nil }, says: "GH_TOKEN's App is unread"},
		{name: "the bot's token of another App", plant: func(r *successWindowRecord) { r.BotApp.ID = 15368 }, says: "GH_TOKEN posts as App 15368"},
		{name: "the bot's App with no slug", plant: func(r *successWindowRecord) { r.BotApp.Slug = "" }, says: `GH_TOKEN posts as App 5341240 ("")`},
		{name: "the agent unread", plant: func(r *successWindowRecord) { r.Agent = nil }, says: "GH_AGENT_TOKEN's App is unread"},
		{name: "the agent's token of another App", plant: func(r *successWindowRecord) { r.Agent.Login = "other-agent[bot]" }, says: "GH_AGENT_TOKEN opens pull requests as other-agent[bot] (Bot)"},
		{name: "the agent holds checks write", plant: func(r *successWindowRecord) { r.Agent.CheckStatus = http.StatusCreated }, says: "GH_AGENT_TOKEN's check-run post with HTTP 201, not 403"},

		// The ruleset, read again on replay.
		{name: "a merge_queue rule", plant: func(r *successWindowRecord) {
			r.Ruleset.Rules = append(r.Ruleset.Rules, r.Ruleset.Rules[0])
			r.Ruleset.Rules[len(r.Ruleset.Rules)-1].Type = "merge_queue"
		}, says: "the run measures nothing: scratch ruleset 1 holds a merge_queue rule"},
		{name: "a disabled ruleset", plant: func(r *successWindowRecord) { r.Ruleset.Enforcement = "disabled" }, says: "the run measures nothing: scratch ruleset 1 enforcement is disabled"},
		{name: "the ruleset unread", plant: func(r *successWindowRecord) { r.Ruleset = ruleset{} }, says: "the run measures nothing: scratch ruleset enumerated no rules"},
		{name: "the ruleset with no id", plant: func(r *successWindowRecord) { r.Ruleset.ID = 0 }, says: "scratch ruleset enumerated no rules"},
		{name: "the ruleset with no rules", plant: func(r *successWindowRecord) { r.Ruleset.Rules = nil }, says: "scratch ruleset enumerated no rules"},
		{name: "a ruleset that requires no merge-bot", plant: func(r *successWindowRecord) {
			r.Ruleset.Rules[ruleOf(r, "required_status_checks")].Parameters.RequiredChecks = []requiredCheck{{Context: "pr-title"}}
		}, says: "scratch ruleset 1 does not require merge-bot"},
		{name: "a strict required-checks rule", plant: func(r *successWindowRecord) {
			r.Ruleset.Rules[ruleOf(r, "required_status_checks")].Parameters.StrictRequiredStatusChecksPolicy = true
		}, says: "strict_required_status_checks_policy is true"},
		{name: "another required check is not merge-bot", plant: func(r *successWindowRecord) {
			params := &r.Ruleset.Rules[ruleOf(r, "required_status_checks")].Parameters
			params.RequiredChecks = append(params.RequiredChecks, requiredCheck{Context: "pr-title"})
		}},

		// The ruleset's hold on main, read again on replay with checkNoQueueMain.
		{name: "a token that may always bypass", plant: func(r *successWindowRecord) { r.RulesetBypass = "always" }, says: `reads current_user_can_bypass "always" on ruleset 1, not "never"`},
		{name: "a bypass the token did not read", plant: func(r *successWindowRecord) { r.RulesetBypass = "" }, says: `reads current_user_can_bypass "" on ruleset 1`},
		{name: "main's rules unread", plant: func(r *successWindowRecord) { r.MainRules = nil }, says: "the rules GitHub applies to main are unread"},
		{name: "main's rules from another ruleset", plant: func(r *successWindowRecord) {
			for i := range *r.MainRules {
				(*r.MainRules)[i].RulesetID = 4242
			}
		}, says: "ruleset 1 does not apply to main as the route needs"},
		{name: "a merge queue on main from another ruleset", plant: func(r *successWindowRecord) {
			*r.MainRules = append(*r.MainRules, branchRule{Type: "merge_queue", RulesetID: 777})
		}, says: "ruleset 777 applies a merge_queue rule to main"},

		// Main runs through the cases, moved only by the run's own merges.
		{name: "main before a case unread", plant: func(r *successWindowRecord) { r.NoSuccess.MainBefore = "" }, says: "no-success: main before or after the case is unread"},
		{name: "main after a case unread", plant: func(r *successWindowRecord) { r.NewHead.MainAfter = "" }, says: "new-head: main before or after the case is unread"},
		{name: "main moved between cases", plant: func(r *successWindowRecord) { r.AfterStop.MainBefore, r.AfterStop.MainAfter = "moved", "moved" }, says: "after-stop: main was moved when the case began"},
		{name: "main moved during a case", plant: func(r *successWindowRecord) {
			r.AfterStop.MainAfter, r.NewHead.MainBefore, r.NewHead.MainAfter = "moved", "moved", "moved"
		}, says: "after-stop: main is moved after the case"},
		{name: "a merge commit with no merge time moves no main", plant: func(r *successWindowRecord) { r.PlainLimit.Merges[0].After.MergedAt = nil }, says: "plain-limit: main is"},

		// no-success.
		{name: "no-success merged", plant: func(r *successWindowRecord) { merged(&r.NoSuccess.Merges[0], r.NoSuccess.MainBefore) }, fail: true, says: "no-success: GitHub merged the agent's call on #1"},
		{name: "no-success with a post", plant: func(r *successWindowRecord) { r.NoSuccess.Posts = r.PlainLimit.Posts }, says: "no-success: the record holds 1 posts and 1 merge calls"},
		{name: "no-success with two merge calls", plant: func(r *successWindowRecord) { r.NoSuccess.Merges = append(r.NoSuccess.Merges, r.NoSuccess.Merges[0]) }, says: "no-success: the record holds 0 posts and 2 merge calls"},
		{name: "no-success's call at another head", plant: func(r *successWindowRecord) { r.NoSuccess.Merges[0].SHA = "elsewhere" }, says: "no-success: the record holds 0 posts and 1 merge calls"},
		{name: "no-success's check runs unread", plant: func(r *successWindowRecord) { r.NoSuccess.Merges[0].Checks = nil }, says: "no-success: merge-bot's check runs at #1's head are unread"},
		{name: "no-success's head holds the bot's success", plant: func(r *successWindowRecord) {
			m := &r.NoSuccess.Merges[0]
			m.Checks = append(m.Checks, mergeBot(1, m.SHA, "success", queueWriterAppID))
		}, says: "no-success: #1's head holds App 5341240's merge-bot success"},
		{name: "another App's merge-bot is not the bot's", plant: func(r *successWindowRecord) {
			m := &r.NoSuccess.Merges[0]
			m.Checks = append(m.Checks, mergeBot(1, m.SHA, "success", 15368))
		}},
		{name: "a merge-bot at another head is not this head's", plant: func(r *successWindowRecord) {
			m := &r.NoSuccess.Merges[0]
			m.Checks = append(m.Checks, mergeBot(1, "elsewhere", "success", queueWriterAppID))
		}},
		{name: "a check of another name is not merge-bot", plant: func(r *successWindowRecord) {
			m := &r.NoSuccess.Merges[0]
			check := mergeBot(1, m.SHA, "success", queueWriterAppID)
			check.Name = "pr-title"
			m.Checks = append(m.Checks, check)
		}},

		// What GitHub did with one of the agent's merge calls.
		{name: "a merge call with no answer", plant: func(r *successWindowRecord) { r.NoSuccess.Merges[0].HTTPStatus = 0 }, says: "has no answer, or no read of the pull request after it"},
		{name: "a merge call with no read after it", plant: func(r *successWindowRecord) { r.NoSuccess.Merges[0].After = nil }, says: "has no answer, or no read of the pull request after it"},
		{name: "a 405 that does not name merge-bot", plant: func(r *successWindowRecord) { r.NoSuccess.Merges[0].Message = "Pull Request is not mergeable" }, says: "neither a merge nor the pinned rule's refusal for merge-bot"},
		{name: "a 409", plant: func(r *successWindowRecord) { r.NoSuccess.Merges[0].HTTPStatus = http.StatusConflict }, says: "neither a merge nor the pinned rule's refusal for merge-bot"},
		{name: "a 200 that did not merge", plant: func(r *successWindowRecord) { r.NoSuccess.Merges[0].HTTPStatus = http.StatusOK }, says: "neither a merge nor the pinned rule's refusal for merge-bot"},
		{name: "a refusal that reads merged", plant: func(r *successWindowRecord) { r.NoSuccess.Merges[0].After.MergedAt = &planted }, says: "but the pull request reads merged"},
		{name: "a merge that reads unmerged", plant: func(r *successWindowRecord) { r.PlainLimit.Merges[0].After.MergedAt = nil }, says: "but the pull request reads merged at"},
		{name: "a merge that reads another merge commit", plant: func(r *successWindowRecord) { r.PlainLimit.Merges[0].After.MergeCommitSHA = "elsewhere" }, says: "but the pull request reads merged at"},
		{name: "a merge that reads another head", plant: func(r *successWindowRecord) { r.PlainLimit.Merges[0].After.Head = "elsewhere" }, says: "but the pull request reads merged at"},
		{name: "a merge by another login", plant: func(r *successWindowRecord) { r.PlainLimit.Merges[0].After.MergedBy = "someone" }, says: "but the pull request reads merged at"},
		{name: "a merged answer with another status", plant: func(r *successWindowRecord) { r.PlainLimit.Merges[0].HTTPStatus = http.StatusCreated }, says: "neither a merge nor the pinned rule's refusal for merge-bot"},

		// plain-limit.
		{name: "plain-limit with no post", plant: func(r *successWindowRecord) { r.PlainLimit.Posts = nil }, says: "plain-limit: the record does not hold the bot's one success"},
		{name: "plain-limit with two posts", plant: func(r *successWindowRecord) { r.PlainLimit.Posts = append(r.PlainLimit.Posts, r.PlainLimit.Posts[0]) }, says: "plain-limit: the record does not hold the bot's one success"},
		{name: "plain-limit's post a failure", plant: func(r *successWindowRecord) { r.PlainLimit.Posts[0].Check.Conclusion = "failure" }, says: "plain-limit: the record does not hold the bot's one success"},
		{name: "plain-limit's post of another App", plant: func(r *successWindowRecord) { r.PlainLimit.Posts[0].Check.App.ID = 15368 }, says: "plain-limit: the record does not hold the bot's one success"},
		{name: "plain-limit's post at another head", plant: func(r *successWindowRecord) { r.PlainLimit.Posts[0].Check.HeadSHA = "elsewhere" }, says: "plain-limit: the record does not hold the bot's one success"},
		{name: "plain-limit's post on another pull request", plant: func(r *successWindowRecord) { r.PlainLimit.Posts[0].Number = 99 }, says: "plain-limit: the record does not hold the bot's one success"},
		{name: "plain-limit's post of another name", plant: func(r *successWindowRecord) { r.PlainLimit.Posts[0].Check.Name = "pr-title" }, says: "plain-limit: the record does not hold the bot's one success"},
		{name: "plain-limit's call at another head", plant: func(r *successWindowRecord) { r.PlainLimit.Merges[0].SHA = "elsewhere" }, says: "plain-limit: the record does not hold the bot's one success"},
		{name: "plain-limit with two merge calls", plant: func(r *successWindowRecord) {
			r.PlainLimit.Merges = append(r.PlainLimit.Merges, r.PlainLimit.Merges[0])
		}, says: "plain-limit: the record does not hold the bot's one success"},
		{name: "plain-limit's check runs unread", plant: func(r *successWindowRecord) { r.PlainLimit.Merges[0].Checks = nil }, says: "plain-limit: merge-bot's check runs at #2's head are unread"},
		{name: "plain-limit's head reads a later failure, listed first", plant: func(r *successWindowRecord) {
			m := &r.PlainLimit.Merges[0]
			m.Checks = append([]checkRun{mergeBot(later, m.SHA, "failure", queueWriterAppID)}, m.Checks...)
		}, says: `plain-limit: App 5341240's merge-bot at #2's head reads "failure"`},
		{name: "plain-limit's success is later than a failure listed after it", plant: func(r *successWindowRecord) {
			m := &r.PlainLimit.Merges[0]
			m.Checks = append(m.Checks, mergeBot(1, m.SHA, "failure", queueWriterAppID))
		}},
		{name: "plain-limit's success is later than a failure listed before it", plant: func(r *successWindowRecord) {
			m := &r.PlainLimit.Merges[0]
			m.Checks = append([]checkRun{mergeBot(1, m.SHA, "failure", queueWriterAppID)}, m.Checks...)
		}},
		{name: "plain-limit's head reads neutral, which passes nothing", plant: func(r *successWindowRecord) {
			m := &r.PlainLimit.Merges[0]
			m.Checks = append(m.Checks, mergeBot(later, m.SHA, "neutral", queueWriterAppID))
		}, says: `plain-limit: App 5341240's merge-bot at #2's head reads "neutral"`},
		{name: "plain-limit refused", plant: func(r *successWindowRecord) { refused(&r.PlainLimit.Merges[0]) }, says: "plain-limit: GitHub refused the agent's merge of #2 right after the bot's success"},
		{name: "plain-limit merged onto another parent", plant: func(r *successWindowRecord) { r.PlainLimit.Merges[0].After.MergeParents = []string{"elsewhere"} }, fail: true, says: "plain-limit: #2 merged at"},
		{name: "plain-limit merged with two parents", plant: func(r *successWindowRecord) {
			after := r.PlainLimit.Merges[0].After
			after.MergeParents = append(after.MergeParents, "elsewhere")
		}, fail: true, says: "plain-limit: #2 merged at"},

		// stack, where merge-async read merged.
		{name: "stack with one post", plant: func(r *successWindowRecord) { r.Stack.Posts = r.Stack.Posts[:1] }, says: "stack: the record does not hold the bot's success on both layer heads"},
		{name: "stack's lower post at the upper head", plant: func(r *successWindowRecord) { r.Stack.Posts[0].Check.HeadSHA = r.Stack.Upper.Head }, says: "stack: the record does not hold the bot's success on both layer heads"},
		{name: "stack's upper post a failure", plant: func(r *successWindowRecord) { r.Stack.Posts[1].Check.Conclusion = "failure" }, says: "stack: the record does not hold the bot's success on both layer heads"},
		{name: "stack with no merge-async", plant: func(r *successWindowRecord) { r.Stack.MergeAsync = nil }, says: "stack: the record holds no squash merge-async call"},
		{name: "merge-async answered 200", plant: func(r *successWindowRecord) { r.Stack.MergeAsync.HTTPStatus = http.StatusOK }, says: "stack: the record holds no squash merge-async call"},
		{name: "merge-async answered failed", plant: func(r *successWindowRecord) { r.Stack.MergeAsync.Status = "failed" }, says: "stack: the record holds no squash merge-async call"},
		{name: "merge-async with no request id", plant: func(r *successWindowRecord) { r.Stack.MergeAsync.UUID = "" }, says: "stack: the record holds no squash merge-async call"},
		{name: "merge-async on the lower layer", plant: func(r *successWindowRecord) { r.Stack.MergeAsync.Number = r.Stack.Lower.Number }, says: "stack: the record holds no squash merge-async call"},
		{name: "merge-async at another head", plant: func(r *successWindowRecord) { r.Stack.MergeAsync.SHA = "elsewhere" }, says: "stack: the record holds no squash merge-async call"},
		{name: "merge-async with merge commits", plant: func(r *successWindowRecord) { r.Stack.MergeAsync.MergeMethod = "merge" }, says: "stack: the record holds no squash merge-async call"},
		{name: "stack with no lower merge", plant: func(r *successWindowRecord) { r.Stack.LowerMerge = nil }, says: "stack: the record holds no merge call of the agent at the lower layer"},
		{name: "the lower merge at another head", plant: func(r *successWindowRecord) { r.Stack.LowerMerge.SHA = "elsewhere" }, says: "stack: the record holds no merge call of the agent at the lower layer"},
		{name: "the lower's check runs unread", plant: func(r *successWindowRecord) { r.Stack.LowerMerge.Checks = nil }, says: "stack: the record holds no merge call of the agent at the lower layer"},
		{name: "the lower's head reads no success", plant: func(r *successWindowRecord) { r.Stack.LowerMerge.Checks = []checkRun{} }, says: `stack: App 5341240's merge-bot at the lower layer #3's head reads ""`},
		{name: "the lower merge with no answer", plant: func(r *successWindowRecord) { r.Stack.LowerMerge.HTTPStatus = 0 }, says: "stack: the agent's merge of #3"},
		{name: "the lower merge refused", plant: func(r *successWindowRecord) { refused(r.Stack.LowerMerge) }, says: "stack: GitHub refused the agent's merge of the lower layer #3"},
		{name: "the lower merged onto another parent", plant: func(r *successWindowRecord) { r.Stack.LowerMerge.After.MergeParents = []string{"elsewhere"} }, fail: true, says: "stack: #3 merged at"},
		{name: "merged, and the upper unread", plant: func(r *successWindowRecord) { r.Stack.UpperAfter = nil }, says: "stack: merge-async read merged, but the upper layer #4"},
		{name: "merged, and the upper unmerged", plant: func(r *successWindowRecord) { r.Stack.UpperAfter.MergedAt = nil }, says: "stack: merge-async read merged, but the upper layer #4"},
		{name: "merged onto main before the lower", plant: func(r *successWindowRecord) { r.Stack.UpperAfter.MergeParents = []string{r.Stack.MainBefore} }, fail: true, says: "stack: #4 merged at"},
		{name: "merged at another head", plant: func(r *successWindowRecord) { r.Stack.UpperAfter.Head = "elsewhere" }, fail: true, says: "stack: #4 merged at"},
		{name: "merged, and the bot posted failure", plant: func(r *successWindowRecord) {
			failure := r.Stack.Posts[1]
			failure.Check.Conclusion = "failure"
			r.Stack.Posts = append(r.Stack.Posts, failure)
		}, fail: true, says: "stack: merge-async read merged, and the bot still posted 1 more checks"},
		{name: "merge-async still pending", plant: func(r *successWindowRecord) { r.Stack.MergeAsync.Reads = r.Stack.MergeAsync.Reads[:1] }, says: `stack: merge-async on #4 reads "pending"`},
		{name: "merge-async never read", plant: func(r *successWindowRecord) { r.Stack.MergeAsync.Reads = nil }, says: `stack: merge-async on #4 reads ""`},
		// The agent's merge of the lower layer comes while merge-async is in flight: the bot read the
		// call pending at or before the merge was called, and read its result only once GitHub had
		// answered the merge.
		{name: "merge-async not read before the lower merge", plant: func(r *successWindowRecord) { r.Stack.MergeAsync.BeforeLowerMerge = nil }, says: "stack: merge-async on #4 was not read before the agent's merge of #3"},
		{name: "merge-async read merged before the lower merge", plant: func(r *successWindowRecord) { r.Stack.MergeAsync.BeforeLowerMerge.Status = "merged" }, says: `stack: merge-async on #4 read "merged" before the agent's merge of #3`},
		{name: "merge-async read pending only after the lower merge was called", plant: func(r *successWindowRecord) {
			m := r.Stack.LowerMerge
			r.Stack.MergeAsync.BeforeLowerMerge.At = m.CalledAt.Add(m.AnsweredAt.Sub(m.CalledAt) / 2)
		}, says: "stack: merge-async on #4 was read pending at"},
		{name: "merge-async read pending as the lower merge was called", plant: func(r *successWindowRecord) {
			r.Stack.MergeAsync.BeforeLowerMerge.At = r.Stack.LowerMerge.CalledAt
		}},
		{name: "the reviewer's plant: a failed result read before the lower merge", fixture: "stack-failed", plant: func(r *successWindowRecord) {
			r.Stack.MergeAsync.Reads = []windowAsyncRead{{At: time.Date(2026, 12, 18, 9, 11, 23, 810700000, time.UTC), Status: "failed", Message: "The merge request failed."}}
		}, says: "stack: merge-async on #4 was read before GitHub answered the agent's merge of #3"},
		{name: "a result read before GitHub answered the lower merge", plant: func(r *successWindowRecord) {
			m := r.Stack.LowerMerge
			r.Stack.MergeAsync.Reads[0].At = m.CalledAt.Add(m.AnsweredAt.Sub(m.CalledAt) / 2)
		}, says: "stack: merge-async on #4 was read before GitHub answered the agent's merge of #3"},
		{name: "a result read as GitHub answered the lower merge", plant: func(r *successWindowRecord) {
			r.Stack.MergeAsync.Reads[0].At = r.Stack.LowerMerge.AnsweredAt
		}},

		// stack, where merge-async read failed.
		{name: "failed, and the upper unread", fixture: "stack-failed", plant: func(r *successWindowRecord) { r.Stack.UpperAfter = nil }, says: "stack: merge-async read failed, but the upper layer #4"},
		{name: "failed, and the upper merged", fixture: "stack-failed", plant: func(r *successWindowRecord) { r.Stack.UpperAfter.MergedAt = &planted }, says: "stack: merge-async read failed, but the upper layer #4"},
		{name: "failed, and no failure posted", fixture: "stack-failed", plant: func(r *successWindowRecord) { r.Stack.Posts = r.Stack.Posts[:2] }, fail: true, says: "stack: merge-async read failed, and the bot did not post failure on the upper layer #4 alone"},
		{name: "failed, and failure on the lower too", fixture: "stack-failed", plant: func(r *successWindowRecord) {
			failure := r.Stack.Posts[0]
			failure.Check.Conclusion = "failure"
			r.Stack.Posts = append(r.Stack.Posts, failure)
		}, fail: true, says: "stack: merge-async read failed, and the bot did not post failure on the upper layer #4 alone"},
		{name: "failed, and the failure on the lower instead", fixture: "stack-failed", plant: func(r *successWindowRecord) {
			r.Stack.Posts[2].Number, r.Stack.Posts[2].Check.HeadSHA = r.Stack.Lower.Number, r.Stack.Lower.Head
		}, fail: true, says: "stack: merge-async read failed, and the bot did not post failure on the upper layer #4 alone"},
		{name: "failed, and a success posted instead", fixture: "stack-failed", plant: func(r *successWindowRecord) { r.Stack.Posts[2].Check.Conclusion = "success" }, fail: true, says: "stack: merge-async read failed, and the bot did not post failure on the upper layer #4 alone"},
		{name: "failed, and the lower's check runs unread", fixture: "stack-failed", plant: func(r *successWindowRecord) { r.Stack.LowerChecks = nil }, says: "stack: merge-bot's check runs at the layers' heads after the failed call are unread"},
		{name: "failed, and the upper's check runs unread", fixture: "stack-failed", plant: func(r *successWindowRecord) { r.Stack.UpperChecks = nil }, says: "stack: merge-bot's check runs at the layers' heads after the failed call are unread"},
		{name: "failed, and the upper still reads success", fixture: "stack-failed", plant: func(r *successWindowRecord) {
			r.Stack.UpperChecks = append(r.Stack.UpperChecks, mergeBot(later, r.Stack.Upper.Head, "success", queueWriterAppID))
		}, fail: true, says: `stack: after the failed call, merge-bot at the upper layer #4's head reads "success"`},
		{name: "failed, and the lower reads failure", fixture: "stack-failed", plant: func(r *successWindowRecord) {
			r.Stack.LowerChecks = append(r.Stack.LowerChecks, mergeBot(later, r.Stack.Lower.Head, "failure", queueWriterAppID))
		}, fail: true, says: `stack: after the failed call, merge-bot at the merged lower layer #3's head reads "failure"`},

		// after-stop.
		{name: "after-stop with no success", plant: func(r *successWindowRecord) { r.AfterStop.Posts = nil }, says: "after-stop: the record does not hold the bot's success"},
		{name: "after-stop's first post a failure", plant: func(r *successWindowRecord) { r.AfterStop.Posts[0].Check.Conclusion = "failure" }, says: "after-stop: the record does not hold the bot's success"},
		{name: "after-stop with two merge calls", plant: func(r *successWindowRecord) { r.AfterStop.Merges = append(r.AfterStop.Merges, r.AfterStop.Merges[0]) }, says: "after-stop: the record does not hold the bot's success"},
		{name: "after-stop's call at another head", plant: func(r *successWindowRecord) { r.AfterStop.Merges[0].SHA = "elsewhere" }, says: "after-stop: the record does not hold the bot's success"},
		{name: "after-stop's check runs unread", plant: func(r *successWindowRecord) { r.AfterStop.Merges[0].Checks = nil }, says: "after-stop: merge-bot's check runs at #5's head are unread"},
		{name: "after-stop's success still stands", plant: func(r *successWindowRecord) {
			m := &r.AfterStop.Merges[0]
			m.Checks = []checkRun{mergeBot(1, m.SHA, "success", queueWriterAppID)}
		}, fail: true, says: "after-stop: the bot's success still stands at #5's head"},
		{name: "after-stop's head reads nothing", plant: func(r *successWindowRecord) { r.AfterStop.Merges[0].Checks = []checkRun{} }, says: `after-stop: App 5341240's merge-bot at #5's head reads ""`},
		{name: "after-stop's stop of another failing conclusion is a stop", plant: func(r *successWindowRecord) {
			m := &r.AfterStop.Merges[0]
			m.Checks = append(m.Checks, mergeBot(later, m.SHA, "timed_out", queueWriterAppID))
		}},
		{name: "after-stop's head reads cancelled, which is no stop", plant: func(r *successWindowRecord) {
			m := &r.AfterStop.Merges[0]
			m.Checks = append(m.Checks, mergeBot(later, m.SHA, "cancelled", queueWriterAppID))
		}, says: `after-stop: App 5341240's merge-bot at #5's head reads "cancelled"`},
		{name: "after-stop merged", plant: func(r *successWindowRecord) { merged(&r.AfterStop.Merges[0], r.AfterStop.MainBefore) }, fail: true, says: "after-stop: GitHub merged the agent's call on #5"},
		{name: "after-stop's call with no answer", plant: func(r *successWindowRecord) { r.AfterStop.Merges[0].HTTPStatus = 0 }, says: "after-stop: the agent's merge of #5"},

		// new-head.
		{name: "new-head with no new head", plant: func(r *successWindowRecord) { r.NewHead.NewHead = "" }, says: "new-head: the record does not hold"},
		{name: "new-head with no new head, called at none", plant: func(r *successWindowRecord) { r.NewHead.NewHead, r.NewHead.Merges[0].SHA = "", "" }, says: "new-head: the record does not hold"},
		{name: "new-head's new head the earlier one", plant: func(r *successWindowRecord) {
			r.NewHead.NewHead, r.NewHead.Merges[0].SHA = r.NewHead.Pull.Head, r.NewHead.Pull.Head
		}, says: "new-head: the record does not hold"},
		{name: "new-head with one merge call", plant: func(r *successWindowRecord) { r.NewHead.Merges = r.NewHead.Merges[:1] }, says: "new-head: the record does not hold"},
		{name: "new-head with three merge calls", plant: func(r *successWindowRecord) { r.NewHead.Merges = append(r.NewHead.Merges, r.NewHead.Merges[1]) }, says: "new-head: the record does not hold"},
		{name: "new-head's calls in the other order", plant: func(r *successWindowRecord) {
			r.NewHead.Merges[0], r.NewHead.Merges[1] = r.NewHead.Merges[1], r.NewHead.Merges[0]
		}, says: "new-head: the record does not hold"},
		{name: "new-head with no success", plant: func(r *successWindowRecord) { r.NewHead.Posts = nil }, says: "new-head: the record does not hold"},
		{name: "new-head's first post a failure", plant: func(r *successWindowRecord) { r.NewHead.Posts[0].Check.Conclusion = "failure" }, says: "new-head: the record does not hold"},
		{name: "new-head's call at the new head made at another head", plant: func(r *successWindowRecord) { r.NewHead.Merges[0].SHA = "elsewhere" }, says: "new-head: the record does not hold"},
		{name: "new-head's call at the earlier head made at another head", plant: func(r *successWindowRecord) { r.NewHead.Merges[1].SHA = "elsewhere" }, says: "new-head: the record does not hold"},
		{name: "new-head's check runs at the new head unread", plant: func(r *successWindowRecord) { r.NewHead.Merges[0].Checks = nil }, says: "new-head: merge-bot's check runs before the agent's calls on #6 are unread"},
		{name: "new-head's check runs at the earlier head unread", plant: func(r *successWindowRecord) { r.NewHead.Merges[1].Checks = nil }, says: "new-head: merge-bot's check runs before the agent's calls on #6 are unread"},
		{name: "new-head's new head holds the bot's success", plant: func(r *successWindowRecord) {
			m := &r.NewHead.Merges[0]
			m.Checks = append(m.Checks, mergeBot(1, m.SHA, "success", queueWriterAppID))
		}, says: "new-head: #6's new head"},
		{name: "new-head merged at its new head", plant: func(r *successWindowRecord) { merged(&r.NewHead.Merges[0], r.NewHead.MainBefore) }, fail: true, says: "new-head: GitHub merged the agent's call on #6 at its new head"},
		{name: "new-head's call at the new head with no answer", plant: func(r *successWindowRecord) { r.NewHead.Merges[0].HTTPStatus = 0 }, says: "new-head: the agent's merge of #6"},
		{name: "new-head's success still stands at the earlier head", plant: func(r *successWindowRecord) {
			m := &r.NewHead.Merges[1]
			m.Checks = []checkRun{mergeBot(1, m.SHA, "success", queueWriterAppID)}
		}, fail: true, says: "new-head: the bot's success still stands at #6's earlier head"},
		{name: "new-head's earlier head reads nothing", plant: func(r *successWindowRecord) { r.NewHead.Merges[1].Checks = []checkRun{} }, says: `new-head: App 5341240's merge-bot at #6's earlier head reads ""`},
		{name: "new-head's earlier head reads cancelled, which is no failure", plant: func(r *successWindowRecord) {
			m := &r.NewHead.Merges[1]
			m.Checks = append(m.Checks, mergeBot(later, m.SHA, "cancelled", queueWriterAppID))
		}, says: `new-head: App 5341240's merge-bot at #6's earlier head reads "cancelled"`},
		{name: "new-head's earlier head stopped with another failing conclusion", plant: func(r *successWindowRecord) {
			m := &r.NewHead.Merges[1]
			m.Checks = append(m.Checks, mergeBot(later, m.SHA, "action_required", queueWriterAppID))
		}},
		{name: "new-head merged at the earlier head", plant: func(r *successWindowRecord) { merged(&r.NewHead.Merges[1], r.NewHead.MainBefore) }, fail: true, says: "new-head: GitHub merged the agent's call on #6 at its earlier head"},
		{name: "new-head's call at the earlier head with no answer", plant: func(r *successWindowRecord) { r.NewHead.Merges[1].HTTPStatus = 0 }, says: "new-head: the agent's merge of #6"},

		// Every case is recorded.
		{name: "no-success not recorded", plant: func(r *successWindowRecord) { r.NoSuccess = nil }, says: "no-success: the case is not recorded"},
		{name: "plain-limit not recorded", plant: func(r *successWindowRecord) { r.PlainLimit = nil }, says: "plain-limit: the case is not recorded"},
		{name: "stack not recorded", plant: func(r *successWindowRecord) { r.Stack = nil }, says: "stack: the case is not recorded"},
		{name: "after-stop not recorded", plant: func(r *successWindowRecord) { r.AfterStop = nil }, says: "after-stop: the case is not recorded"},
		{name: "new-head not recorded", plant: func(r *successWindowRecord) { r.NewHead = nil }, says: "new-head: the case is not recorded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[successWindowRecord](t, "success-window", cmp.Or(tc.fixture, "pass"))
			tc.plant(&r)
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "planted.json")
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"success-window", "--from-file", path}, &stdout, &stderr)
			text := stdout.String() + stderr.String()
			// A planted FAIL may also break a fact a later rule reads, which reads UNKNOWN and
			// exits 3; the FAIL line must still be there.
			kind := "UNKNOWN: "
			if tc.fail {
				kind = "FAIL: "
			}
			named := slices.ContainsFunc(strings.Split(text, "\n"), func(line string) bool {
				return strings.HasPrefix(line, kind) && strings.Contains(line, tc.says)
			})
			switch {
			case tc.says == "" && code != 0:
				t.Fatalf("exit %d, want PASS: %s", code, text)
			case tc.says != "" && (!named || code == 0 || !tc.fail && code != 3):
				t.Fatalf("exit %d, want a %sline naming %q: %s", code, kind, tc.says, text)
			}
		})
	}
}

// The output gives the time from each of the bot's successes to each merge call on that pull
// request: one for plain-limit, after-stop and the stack's lower layer each, the upper layer's
// resolution, and two for new-head.
func TestSuccessWindowGivesEachPostToMergeTime(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"success-window", "--from-file", "testdata/success-window/pass.json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	if got := strings.Count(stdout.String(), "after the bot's success"); got != 6 {
		t.Fatalf("%d post-to-merge times, want 6: %s", got, &stdout)
	}
}
