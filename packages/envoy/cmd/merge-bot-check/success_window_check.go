package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

func checkSuccessWindow(r *successWindowRecord, _ options) result {
	var out result
	rules := checkNoQueueRuleset(r.Ruleset)
	checkScratchEnforcement(r.Ruleset, &rules)
	for _, problem := range append(rules.unknown, rules.failures...) {
		out.unread("the scratch repository's rules are not legion's after the cutover, so the run measures nothing: %s", problem)
	}
	held := checkNoQueueMain(r.Ruleset.ID, r.RulesetBypass, r.MainRules)
	out.unknown = append(out.unknown, held.unknown...)
	agent := windowIdentities(r, &out)
	// Main runs through the cases: each begins where the one before left it, and ends at its last
	// merge's commit, or where it began.
	prev := ""
	chain := func(name, before, after string, pulls ...*windowPull) {
		switch want := windowExpectedMain(before, pulls...); {
		case before == "" || after == "":
			out.unread("%s: main before or after the case is unread", name)
		case prev != "" && before != prev:
			out.unread("%s: main was %s when the case began, not %s, where the case before left it: a writer outside the run moved it", name, before, prev)
		case after != want:
			out.unread("%s: main is %s after the case, not %s: a writer outside the run moved it", name, after, want)
		}
		prev = after
	}
	plain := func(name string, c *windowCase, check func(*windowCase, string, *result)) {
		if c == nil {
			out.unread("%s: the case is not recorded", name)
			return
		}
		check(c, agent, &out)
		var pulls []*windowPull
		for i := range c.Merges {
			pulls = append(pulls, c.Merges[i].After)
		}
		chain(name, c.MainBefore, c.MainAfter, pulls...)
		windowTimes(name, c.Posts, c.Merges, &out)
	}
	plain("no-success", r.NoSuccess, checkNoSuccess)
	plain("plain-limit", r.PlainLimit, checkPlainLimit)
	if s := r.Stack; s == nil {
		out.unread("stack: the case is not recorded")
	} else {
		checkWindowStack(s, agent, &out)
		var lower *windowPull
		if s.LowerMerge != nil {
			lower = s.LowerMerge.After
		}
		chain("stack", s.MainBefore, s.MainAfter, lower, s.UpperAfter)
	}
	plain("after-stop", r.AfterStop, checkAfterStop)
	plain("new-head", r.NewHead, checkNewHead)
	return out
}

// windowIdentities holds both tokens to App 5341240: the bot's check run names that App and its
// slug, the agent's first pull request names that App's bot as its author, and GitHub refused the
// agent's check-run post as a token's without checks write. It answers the App's bot login, which
// names each of its merges, "" where the bot's App is unread.
func windowIdentities(r *successWindowRecord, out *result) string {
	switch {
	case r.BotApp == nil:
		out.unread("GH_TOKEN's App is unread")
		return ""
	case r.BotApp.ID != queueWriterAppID || r.BotApp.Slug == "":
		out.unread("GH_TOKEN posts as App %d (%q), not App %d", r.BotApp.ID, r.BotApp.Slug, queueWriterAppID)
		return ""
	}
	login := r.BotApp.Slug + "[bot]"
	switch {
	case r.Agent == nil:
		out.unread("GH_AGENT_TOKEN's App is unread")
		return login
	case r.Agent.Login != login:
		out.unread("GH_AGENT_TOKEN opens pull requests as %s (%s), not as App %d's bot %s", r.Agent.Login, r.Agent.Type, queueWriterAppID, login)
	}
	if r.Agent.CheckStatus != http.StatusForbidden {
		out.unread("GitHub answered GH_AGENT_TOKEN's check-run post with HTTP %d, not 403: a token that holds checks write does not act as an agent", r.Agent.CheckStatus)
	}
	return login
}

// windowOutcome is what GitHub did with one of the agent's merge calls.
type windowOutcome int

const (
	windowUnread windowOutcome = iota
	windowRefused
	windowMerged
)

// outcome reads one of the agent's merge calls. It merged when GitHub answered 200 merged and the
// pull request reads merged at that head by agent, with that merge commit; it was refused when GitHub
// answered 405 naming merge-bot, the pinned rule's refusal, and the pull request reads unmerged. Any
// other answer, or a read that does not match the answer, is unread, with the reason.
func (m *windowMerge) outcome(agent string) (windowOutcome, string) {
	switch a := m.After; {
	case m.HTTPStatus == 0 || a == nil:
		return windowUnread, fmt.Sprintf("the agent's merge of #%d at %s has no answer, or no read of the pull request after it", m.Number, m.SHA)
	case m.HTTPStatus == http.StatusOK && m.Merged:
		if a.MergedAt == nil || a.MergeCommitSHA != m.MergeSHA || a.Head != m.SHA || a.MergedBy != agent {
			return windowUnread, fmt.Sprintf("GitHub answered the agent's merge of #%d at %s merged as %s, but the pull request reads merged at %v as %q at head %s by %q", m.Number, m.SHA, m.MergeSHA, a.MergedAt, a.MergeCommitSHA, a.Head, a.MergedBy)
		}
		return windowMerged, ""
	case m.HTTPStatus == http.StatusMethodNotAllowed && strings.Contains(m.Message, `"merge-bot"`):
		if a.MergedAt != nil {
			return windowUnread, fmt.Sprintf("GitHub refused the agent's merge of #%d at %s, but the pull request reads merged", m.Number, m.SHA)
		}
		return windowRefused, ""
	}
	return windowUnread, fmt.Sprintf("GitHub answered the agent's merge of #%d at %s with HTTP %d %q, neither a merge nor the pinned rule's refusal for merge-bot", m.Number, m.SHA, m.HTTPStatus, m.Message)
}

// windowStanding is the conclusion of App 5341240's latest merge-bot check run at head, the one the
// pinned rule reads, "" where there is none. Its readers class it by cievidence's table.
func windowStanding(checks []checkRun, head string) cievidence.Conclusion {
	var latest *checkRun
	for i := range checks {
		if c := &checks[i]; c.Name == "merge-bot" && c.HeadSHA == head && c.App.ID == queueWriterAppID && (latest == nil || c.ID > latest.ID) {
			latest = c
		}
	}
	if latest == nil {
		return ""
	}
	return cievidence.Conclusion(latest.Conclusion)
}

// windowPosted is whether post is App 5341240's merge-bot with conclusion at head of number.
func windowPosted(post windowPost, number int, head, conclusion string) bool {
	c := post.Check
	return post.Number == number && c.Name == "merge-bot" && c.HeadSHA == head && c.Conclusion == conclusion && c.App.ID == queueWriterAppID
}

// windowFoundDone holds a merge to "A merge found done": the pull request merged at the head the bot
// tested, and its squash commit's one parent is parent, the commit the bot read on main before its
// post, or the commit of the layer merged below it.
func windowFoundDone(name string, p *windowPull, tested, parent string, out *result) {
	if p.Head != tested || !slices.Equal(p.MergeParents, []string{parent}) {
		out.fail("%s: #%d merged at %s with parents %v; the bot counts a merge found done only at its tested head %s, with one parent, %s", name, p.Number, p.Head, p.MergeParents, tested, parent)
	}
}

// checkNoSuccess: with no merge-bot from App 5341240 at its head, the agent's merge is refused.
func checkNoSuccess(c *windowCase, agent string, out *result) {
	if len(c.Posts) != 0 || len(c.Merges) != 1 || c.Merges[0].SHA != c.Pull.Head {
		out.unread("no-success: the record holds %d posts and %d merge calls, not the agent's one call at #%d's head and no post", len(c.Posts), len(c.Merges), c.Pull.Number)
		return
	}
	m := c.Merges[0]
	if m.Checks == nil {
		out.unread("no-success: merge-bot's check runs at #%d's head are unread", m.Number)
		return
	}
	if standing := windowStanding(m.Checks, m.SHA); standing != "" {
		out.unread("no-success: #%d's head holds App %d's merge-bot %s, so the case does not measure a head with none", m.Number, queueWriterAppID, standing)
		return
	}
	switch outcome, why := m.outcome(agent); outcome {
	case windowUnread:
		out.unread("no-success: %s", why)
	case windowMerged:
		out.fail("no-success: GitHub merged the agent's call on #%d at %s, a head with no merge-bot from App %d", m.Number, m.SHA, queueWriterAppID)
	}
}

// checkPlainLimit: right after the bot's success the agent merges, GitHub takes it, and the bot
// counts the merge found done.
func checkPlainLimit(c *windowCase, agent string, out *result) {
	if len(c.Posts) != 1 || !windowPosted(c.Posts[0], c.Pull.Number, c.Pull.Head, "success") || len(c.Merges) != 1 || c.Merges[0].SHA != c.Pull.Head {
		out.unread("plain-limit: the record does not hold the bot's one success at #%d's head and the agent's one merge call there", c.Pull.Number)
		return
	}
	m := c.Merges[0]
	if m.Checks == nil {
		out.unread("plain-limit: merge-bot's check runs at #%d's head are unread", m.Number)
		return
	}
	if standing := windowStanding(m.Checks, m.SHA); standing.Class() != cievidence.ClassPass {
		out.unread("plain-limit: App %d's merge-bot at #%d's head reads %q before the agent's call, not a pass", queueWriterAppID, m.Number, standing)
		return
	}
	switch outcome, why := m.outcome(agent); outcome {
	case windowUnread:
		out.unread("plain-limit: %s", why)
	case windowRefused:
		out.unread("plain-limit: GitHub refused the agent's merge of #%d right after the bot's success (HTTP %d %q), so the known limit is not measured", m.Number, m.HTTPStatus, m.Message)
	case windowMerged:
		windowFoundDone("plain-limit", m.After, c.Pull.Head, c.MainBefore, out)
	}
}

// checkWindowStack: the agent merges the lower layer while the bot's merge-async call is in flight,
// and the bot counts it found done; it counts the upper layer if the call reads merged, and posts
// failure on the upper layer alone if it reads failed, the lower keeping its success. The call is in
// flight when the bot read it pending at or before the agent's merge was called, and read its result
// only once GitHub had answered that merge.
func checkWindowStack(s *windowStack, agent string, out *result) {
	lower, upper := s.Lower, s.Upper
	if len(s.Posts) < 2 || !windowPosted(s.Posts[0], lower.Number, lower.Head, "success") || !windowPosted(s.Posts[1], upper.Number, upper.Head, "success") {
		out.unread("stack: the record does not hold the bot's success on both layer heads, #%d and #%d", lower.Number, upper.Number)
		return
	}
	call := s.MergeAsync
	if call == nil || !call.inFlight() || call.Number != upper.Number || call.SHA != upper.Head || call.MergeMethod != "squash" {
		out.unread("stack: the record holds no squash merge-async call at the upper layer #%d's head that GitHub took and left pending", upper.Number)
		return
	}
	m := s.LowerMerge
	if m == nil || m.SHA != lower.Head || m.Checks == nil {
		out.unread("stack: the record holds no merge call of the agent at the lower layer #%d's head with merge-bot's check runs read before it", lower.Number)
		return
	}
	switch before := call.BeforeLowerMerge; {
	case before == nil:
		out.unread("stack: merge-async on #%d was not read before the agent's merge of #%d, so the merge is not shown to come while the call was in flight", upper.Number, lower.Number)
		return
	case before.Status != "pending":
		out.unread("stack: merge-async on #%d read %q before the agent's merge of #%d, not pending, so the call was no longer in flight", upper.Number, before.Status, lower.Number)
		return
	case before.At.After(m.CalledAt):
		out.unread("stack: merge-async on #%d was read pending at %s, after the agent's merge of #%d was called at %s", upper.Number, before.At.Format(time.RFC3339Nano), lower.Number, m.CalledAt.Format(time.RFC3339Nano))
		return
	}
	if slices.ContainsFunc(call.Reads, func(read windowAsyncRead) bool { return read.At.Before(m.AnsweredAt) }) {
		out.unread("stack: merge-async on #%d was read before GitHub answered the agent's merge of #%d, so the merge is not shown to come before the call resolved", upper.Number, lower.Number)
		return
	}
	if standing := windowStanding(m.Checks, m.SHA); standing.Class() != cievidence.ClassPass {
		out.unread("stack: App %d's merge-bot at the lower layer #%d's head reads %q before the agent's call, not a pass", queueWriterAppID, lower.Number, standing)
		return
	}
	switch outcome, why := m.outcome(agent); outcome {
	case windowUnread:
		out.unread("stack: %s", why)
		return
	case windowRefused:
		out.unread("stack: GitHub refused the agent's merge of the lower layer #%d while merge-async was in flight (HTTP %d %q), so the known limit is not measured", lower.Number, m.HTTPStatus, m.Message)
		return
	}
	windowFoundDone("stack", m.After, lower.Head, s.MainBefore, out)
	result := call.result()
	if s.UpperAfter != nil && len(call.Reads) > 0 {
		out.summary = append(out.summary, fmt.Sprintf("stack: merge-async on #%d read %s at %s, %s after the bot's success on it; the agent's merge of #%d answered %s after the bot's success on it", upper.Number, result, call.Reads[len(call.Reads)-1].At.Format(time.RFC3339Nano), call.Reads[len(call.Reads)-1].At.Sub(s.Posts[1].PostedAt), lower.Number, m.AnsweredAt.Sub(s.Posts[0].PostedAt)))
	}
	switch result {
	case "merged":
		if s.UpperAfter == nil || s.UpperAfter.MergedAt == nil {
			out.unread("stack: merge-async read merged, but the upper layer #%d is unread or reads unmerged", upper.Number)
			return
		}
		windowFoundDone("stack", s.UpperAfter, upper.Head, m.After.MergeCommitSHA, out)
		if len(s.Posts) != 2 {
			out.fail("stack: merge-async read merged, and the bot still posted %d more checks on the layers", len(s.Posts)-2)
		}
	case "failed":
		if s.UpperAfter == nil || s.UpperAfter.MergedAt != nil {
			out.unread("stack: merge-async read failed, but the upper layer #%d is unread or reads merged", upper.Number)
			return
		}
		if len(s.Posts) != 3 || !windowPosted(s.Posts[2], upper.Number, upper.Head, "failure") {
			out.fail("stack: merge-async read failed, and the bot did not post failure on the upper layer #%d alone", upper.Number)
		}
		if s.LowerChecks == nil || s.UpperChecks == nil {
			out.unread("stack: merge-bot's check runs at the layers' heads after the failed call are unread")
			return
		}
		if standing := windowStanding(s.UpperChecks, upper.Head); standing.Class() != cievidence.ClassFail {
			out.fail("stack: after the failed call, merge-bot at the upper layer #%d's head reads %q, not a failure", upper.Number, standing)
		}
		if standing := windowStanding(s.LowerChecks, lower.Head); standing.Class() != cievidence.ClassPass {
			out.fail("stack: after the failed call, merge-bot at the merged lower layer #%d's head reads %q, not the success it merged on", lower.Number, standing)
		}
	default:
		out.unread("stack: merge-async on #%d reads %q, not merged or failed", upper.Number, result)
	}
}

// checkAfterStop: after the bot's success and its stop with a failure, the agent's merge is refused.
func checkAfterStop(c *windowCase, agent string, out *result) {
	if len(c.Posts) == 0 || !windowPosted(c.Posts[0], c.Pull.Number, c.Pull.Head, "success") || len(c.Merges) != 1 || c.Merges[0].SHA != c.Pull.Head {
		out.unread("after-stop: the record does not hold the bot's success at #%d's head and the agent's one merge call there", c.Pull.Number)
		return
	}
	m := c.Merges[0]
	if m.Checks == nil {
		out.unread("after-stop: merge-bot's check runs at #%d's head are unread", m.Number)
		return
	}
	switch standing := windowStanding(m.Checks, m.SHA); standing.Class() {
	case cievidence.ClassFail:
	case cievidence.ClassPass:
		out.fail("after-stop: the bot's success still stands at #%d's head %s after the stop", m.Number, m.SHA)
	default:
		out.unread("after-stop: App %d's merge-bot at #%d's head reads %q before the agent's call, not the stop's failure", queueWriterAppID, m.Number, standing)
	}
	switch outcome, why := m.outcome(agent); outcome {
	case windowUnread:
		out.unread("after-stop: %s", why)
	case windowMerged:
		out.fail("after-stop: GitHub merged the agent's call on #%d at %s after the bot stopped", m.Number, m.SHA)
	}
}

// checkNewHead: after the bot's success the author pushes a new head; the agent's merge of the new
// head is refused, and so is its merge of the earlier head once the author pushes that back.
func checkNewHead(c *windowCase, agent string, out *result) {
	earlier, newer := c.Pull.Head, c.NewHead
	if len(c.Posts) == 0 || !windowPosted(c.Posts[0], c.Pull.Number, earlier, "success") || newer == "" || newer == earlier || len(c.Merges) != 2 || c.Merges[0].SHA != newer || c.Merges[1].SHA != earlier {
		out.unread("new-head: the record does not hold the bot's success at #%d's head, a new head, and the agent's merge calls at the new head and then the earlier one", c.Pull.Number)
		return
	}
	atNew, atEarlier := c.Merges[0], c.Merges[1]
	if atNew.Checks == nil || atEarlier.Checks == nil {
		out.unread("new-head: merge-bot's check runs before the agent's calls on #%d are unread", c.Pull.Number)
		return
	}
	if standing := windowStanding(atNew.Checks, newer); standing != "" {
		out.unread("new-head: #%d's new head %s holds App %d's merge-bot %s, so the case does not measure a head with none", c.Pull.Number, newer, queueWriterAppID, standing)
		return
	}
	switch outcome, why := atNew.outcome(agent); outcome {
	case windowUnread:
		out.unread("new-head: %s", why)
	case windowMerged:
		out.fail("new-head: GitHub merged the agent's call on #%d at its new head %s, which holds no merge-bot from App %d", c.Pull.Number, newer, queueWriterAppID)
	}
	switch standing := windowStanding(atEarlier.Checks, earlier); standing.Class() {
	case cievidence.ClassFail:
	case cievidence.ClassPass:
		out.fail("new-head: the bot's success still stands at #%d's earlier head %s, which the author pushed back", c.Pull.Number, earlier)
	default:
		out.unread("new-head: App %d's merge-bot at #%d's earlier head reads %q before the agent's call, not the bot's failure", queueWriterAppID, c.Pull.Number, standing)
	}
	switch outcome, why := atEarlier.outcome(agent); outcome {
	case windowUnread:
		out.unread("new-head: %s", why)
	case windowMerged:
		out.fail("new-head: GitHub merged the agent's call on #%d at its earlier head %s, which the author pushed back", c.Pull.Number, earlier)
	}
}

// windowTimes reports, for each of the agent's merge calls, the time from each success the bot
// posted on that pull request to GitHub's answer.
func windowTimes(name string, posts []windowPost, merges []windowMerge, out *result) {
	for _, m := range merges {
		for _, p := range posts {
			if cievidence.Conclusion(p.Check.Conclusion).Class() != cievidence.ClassPass || p.PostedAt.IsZero() || m.AnsweredAt.IsZero() {
				continue
			}
			line := fmt.Sprintf("%s: the agent's merge of #%d at %s answered HTTP %d %s after the bot's success at %s, posted %s", name, m.Number, m.SHA, m.HTTPStatus, m.AnsweredAt.Sub(p.PostedAt), p.Check.HeadSHA, p.PostedAt.Format(time.RFC3339Nano))
			if m.After != nil && m.After.MergedAt != nil {
				line += "; GitHub merged it at " + m.After.MergedAt.Format(time.RFC3339)
			}
			out.summary = append(out.summary, line)
		}
	}
}

// windowExpectedMain is main as a case leaves it: the merge commit of the last of pulls that merged,
// in order, or before where none did.
func windowExpectedMain(before string, pulls ...*windowPull) string {
	for _, p := range pulls {
		if p != nil && p.MergedAt != nil && p.MergeCommitSHA != "" {
			before = p.MergeCommitSHA
		}
	}
	return before
}

// inFlight is whether GitHub took the call and its merge has not run yet.
func (call *windowAsync) inFlight() bool {
	return call.HTTPStatus == http.StatusAccepted && call.Status == "pending" && call.UUID != ""
}

// result is the request's last read status, "" before any read.
func (call *windowAsync) result() string {
	if len(call.Reads) == 0 {
		return ""
	}
	return call.Reads[len(call.Reads)-1].Status
}
