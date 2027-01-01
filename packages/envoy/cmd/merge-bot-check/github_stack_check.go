package main

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func checkGithubStack(r *githubStackRecord, o options) result {
	var out result
	// A replay that names no --layers judges the record by its own layer count: the live
	// default of three must not fail a record of another size.
	if o.layersGiven && o.layers != r.Layers {
		out.unread("--layers %d differs from the recorded %d, so the record's run is not the run this replay names", o.layers, r.Layers)
		return out
	}
	if r.Layers < 2 || r.Layers > 30 {
		out.unread("the record names %d stack layers; a run opens two through thirty", r.Layers)
		return out
	}
	t, err := recordedStackTarget(r, o)
	if err != nil {
		out.unread("%v", err)
		return out
	}
	switch {
	case r.Repo == "":
		out.unread("the record names no repository")
	case strings.EqualFold(r.Repo, t.ProductionRepo):
		out.fail("the record is of %s, not a scratch repository", r.Repo)
	}
	checkStackRules(&out, r.MainRules, t)
	checkStackProtection(&out, r.MainProtection, r.MainStatusChecks, t)
	checkStackBypass(&out, r.MainRules, r.RulesetBypass)
	checkCodeOwners(&out, r.MainRules, r.CodeOwners, t)
	bot := ""
	switch {
	case r.App == nil || r.App.Slug == "":
		out.unread("the App's login is unread: the record holds no App read from the run's own check run")
	case r.App.ID != t.AppID:
		out.unread("the run's checks came from App %d, not App %d", r.App.ID, t.AppID)
	default:
		bot = r.App.Slug + "[bot]"
	}
	if len(r.Writes) == 0 {
		out.unread("the record holds no writes, so it cannot show the run made no lower-layer or unstack call")
	}
	checkDistinct(&out, r)
	if r.Group == nil {
		out.unread("the record holds no group")
	} else {
		checkStackGroup(&out, r, bot, t)
	}
	switch {
	case r.Fault == "":
		for _, name := range negativeCases {
			if i := slices.IndexFunc(r.Negatives, func(n negativeCase) bool { return n.Name == name }); i < 0 {
				out.unread("negative case %s was not recorded", name)
			} else {
				checkNegative(&out, &r.Negatives[i], bot, t)
			}
		}
	case !slices.Contains(stackFaults, r.Fault):
		out.unread("the record names fault %s, which no run plants", r.Fault)
	default:
		if len(r.Negatives) > 0 {
			out.unread("the fault run %s holds %d negative cases; a fault run opens none", r.Fault, len(r.Negatives))
		}
		if r.Group != nil && len(r.Group.Stack) > 0 {
			checkFaultPlanted(&out, r.Fault, r.Group, bot, t)
		}
	}
	return out
}

func checkFaultPlanted(out *result, fault string, g *stackGroup, bot string, t githubStackTarget) {
	lower, top, call := g.Stack[0], g.Stack[len(g.Stack)-1], g.MergeAsync
	switch fault {
	case faultNoMergeMethod:
		if call != nil && call.MergeMethod != "" {
			out.unread("the record names fault %s, but the group's merge-async asked merge_method %q", fault, call.MergeMethod)
		}
	case faultLowerUnposted:
		if slices.ContainsFunc(g.Posts, func(post mergeBotPost) bool { return post.Check.HeadSHA == lower.Head }) {
			out.unread("the record names fault %s, but layer #%d's head %s has a %s post", fault, lower.Number, lower.Head, t.CheckName)
		}
	case faultMovedLayer:
		read := g.MovedHeadRead
		if g.MovedHead == "" || g.MovedHead == top.Head || read == nil || read.SHA != g.MovedHead || call == nil || !read.At.Before(call.CalledAt) {
			out.unread("the record names fault %s, but holds no moved head of layer #%d that GitHub answered before the group's merge-async", fault, top.Number)
		} else if why := movedLayerUnready(g, bot, t); why != "" {
			out.unread("the record names fault %s, but %s", fault, why)
		}
	case faultWrongStaging:
		if g.StagingOnly == "" {
			out.unread("the record names fault %s, but the staging holds no file of its own", fault)
		}
	}
}

// movedLayerUnready says why the group's call does not show the pin, or returns "" when it does:
// the moved head was ready to merge by the call (approved by the bot, ci and the window's check
// read passed there, and the configured check posted there), and GitHub refused the call for the
// pin alone.
func movedLayerUnready(g *stackGroup, bot string, t githubStackTarget) string {
	top, call := g.Stack[len(g.Stack)-1], g.MergeAsync
	what := fmt.Sprintf("layer #%d", top.Number)
	calledAt := call.CalledAt.Truncate(time.Second).Format(time.RFC3339)
	if bot != "" && !approvedAt(g.Reviews, top.Number, g.MovedHead, bot, call.CalledAt) {
		return fmt.Sprintf("%s has no approval from %s at its moved head %s by the group's call at %s", what, bot, g.MovedHead, calledAt)
	}
	switch unmet, found := requiredUnmet(g.RequiredReads, g.MovedHead, call.CalledAt, t); {
	case unmet != "" && !found:
		return fmt.Sprintf("no read of %s's moved head %s by the group's call at %s shows %s passed", what, g.MovedHead, calledAt, unmet)
	case unmet != "":
		return fmt.Sprintf("the last read of %s's moved head %s by the group's call at %s %s", what, g.MovedHead, calledAt, unmet)
	}
	plainMerge := ""
	if g.PlainMerge != nil {
		plainMerge = g.PlainMerge.MergeSHA
	}
	var posted result
	checkPost(&posted, what, g.Posts, g.MovedHead, call.CalledAt, g.MainReads, plainMerge, t)
	if why := strings.Join(append(posted.failures, posted.unknown...), "; "); why != "" {
		return why
	}
	text := strings.TrimSpace(cmp.Or(call.ResultMessage, call.Message))
	switch {
	case !call.pinRefused():
		return fmt.Sprintf("GitHub did not refuse the group's call for the pin: the call answered HTTP %d, and the request reads %s", call.HTTPStatus, call.Result)
	case !slices.Equal(refusalReasons(text, call.SHA, g.MovedHead), []string{reasonPin}):
		return "GitHub refused the group's call for another reason than the pin: " + text
	}
	return ""
}

func checkStackRules(out *result, rules *[]branchRule, t githubStackTarget) {
	if rules == nil {
		out.unread("the record holds no rules for %s", t.MainRef)
		return
	}
	linear, pullRule := false, false
	want := map[string]int64{}
	for _, check := range t.requiredChecks() {
		want[check.name] = check.app
	}
	seen := map[string]bool{}
	for _, rule := range *rules {
		switch rule.Type {
		case "merge_queue":
			out.unread("%s's rules hold a merge_queue rule (ruleset %d)", t.MainRef, rule.RulesetID)
		case "workflows":
			out.unread("%s's rules hold a workflows rule (ruleset %d), which requires workflow runs beside the required checks: the profile %s requires %s, and no other check", t.MainRef, rule.RulesetID, stackProfileCutover, t.requiredSet())
		case "required_linear_history":
			linear = true
		case "pull_request":
			pullRule = true
			if methods := rule.Parameters.AllowedMergeMethods; !slices.Equal(methods, []string{"squash"}) {
				out.unread("%s's rules do not allow squash as their one merge method: ruleset %d allows %v", t.MainRef, rule.RulesetID, methods)
			}
			switch n := rule.Parameters.RequiredApprovingReviewCount; {
			case n == nil:
				out.unread("%s's rules record no required_approving_review_count (ruleset %d)", t.MainRef, rule.RulesetID)
			case *n != 1:
				out.unread("%s's rules hold required_approving_review_count %d (ruleset %d), not the route's 1: the run's one approver is App %d, and a rule that needs no approval lets GitHub merge without it", t.MainRef, *n, rule.RulesetID, t.AppID)
			}
			if !rule.Parameters.RequireCodeOwnerReview {
				out.unread("%s's rules do not require a code owner's review (require_code_owner_review, ruleset %d), as the route requires", t.MainRef, rule.RulesetID)
			}
			if len(rule.Parameters.RequiredReviewers) > 0 {
				out.unread("%s's rules require reviewers by name (required_reviewers, ruleset %d): the run's one approver is App %d", t.MainRef, rule.RulesetID, t.AppID)
			}
		case "required_status_checks":
			switch strict := rule.Parameters.StrictPolicy; {
			case strict == nil:
				out.unread("%s's rules record no strict_required_status_checks_policy (ruleset %d)", t.MainRef, rule.RulesetID)
			case *strict:
				out.unread("%s's rules require branches to be up to date before a merge (strict_required_status_checks_policy, ruleset %d): the plain squash moves main before the stack merges, so GitHub would refuse the stack", t.MainRef, rule.RulesetID)
			}
			if len(rule.Parameters.RequiredChecks) == 0 {
				out.unread("%s's rules hold a required_status_checks rule that lists no check (ruleset %d)", t.MainRef, rule.RulesetID)
			}
			for _, check := range rule.Parameters.RequiredChecks {
				app, ok := want[check.Context]
				switch {
				case !ok:
					from := "any App"
					if check.IntegrationID != nil {
						from = fmt.Sprintf("App %d", *check.IntegrationID)
					}
					out.unread("%s's rules require %s from %s (ruleset %d): the profile %s requires %s, and no other check", t.MainRef, check.Context, from, rule.RulesetID, stackProfileCutover, t.requiredSet())
				case check.IntegrationID == nil:
					seen[check.Context] = true
					out.unread("%s's rules require %s from any App, not App %d", t.MainRef, check.Context, app)
				case *check.IntegrationID != app:
					seen[check.Context] = true
					out.unread("%s's rules require %s from App %d, not App %d", t.MainRef, check.Context, *check.IntegrationID, app)
				default:
					seen[check.Context] = true
				}
			}
		}
	}
	if !linear {
		out.unread("%s's rules do not require linear history", t.MainRef)
	}
	if !pullRule {
		out.unread("%s's rules hold no pull_request rule that allows squash as their one merge method", t.MainRef)
	}
	for _, check := range t.requiredChecks() {
		if !seen[check.name] {
			out.unread("%s's rules do not require %s from App %d", t.MainRef, check.name, check.app)
		}
	}
}

// checkStackProtection judges main's classic branch protection, which must require no status
// check: the profile's checks come from rulesets alone. statusChecks is the run's own read of the
// required status checks, which it makes when the protection answer leaves them out.
func checkStackProtection(out *result, protection *branchProtection, statusChecks *statusChecksRead, t githubStackTarget) {
	where := t.MainRef + "'s classic branch protection"
	notProtected := protection != nil && protection.HTTPStatus == http.StatusNotFound && protection.Message == "Branch not protected"
	switch {
	case protection == nil:
		out.unread("the record holds no classic branch protection for %s", t.MainRef)
		return
	case notProtected && protection.RequiredStatusChecks != nil:
		out.unread("%s answered HTTP %d %q and also holds required status checks", where, protection.HTTPStatus, protection.Message)
		return
	case notProtected && protection.Enabled != nil && *protection.Enabled:
		out.unread("%s answered HTTP %d %q and also reads enabled", where, protection.HTTPStatus, protection.Message)
		return
	case notProtected:
		out.summary = append(out.summary, fmt.Sprintf("%s: GitHub returned HTTP %d %q", where, protection.HTTPStatus, protection.Message))
		return
	case protection.HTTPStatus != http.StatusOK:
		out.unread("%s is unreadable: HTTP %d %q, and the profile %s requires %s, and no other check", where, protection.HTTPStatus, protection.Message, stackProfileCutover, t.requiredSet())
		return
	case protection.Message != "":
		out.unread("%s answered HTTP %d with the message %q", where, protection.HTTPStatus, protection.Message)
		return
	case protection.Enabled != nil && !*protection.Enabled:
		return
	}
	var names []string
	switch checks := protection.RequiredStatusChecks; {
	case checks != nil && checks.Contexts == nil && checks.Checks == nil:
		out.unread("%s reads required_status_checks with no contexts and no checks list", where)
		return
	case checks != nil:
		names = slices.Clone(checks.Contexts)
		for _, check := range checks.Checks {
			names = append(names, check.Context)
		}
	case statusChecks == nil:
		out.unread("%s omits required_status_checks, and the record holds no read of %s's required status checks", where, t.MainRef)
		return
	case statusChecks.HTTPStatus == http.StatusNotFound && statusChecks.Message == "Required status checks not enabled" && (statusChecks.Contexts != nil || statusChecks.Checks != nil):
		out.unread("%s's required status checks answered HTTP %d %q and also list checks", t.MainRef, statusChecks.HTTPStatus, statusChecks.Message)
		return
	case statusChecks.HTTPStatus == http.StatusNotFound && statusChecks.Message == "Required status checks not enabled":
		return
	case statusChecks.HTTPStatus != http.StatusOK:
		out.unread("%s's required status checks are unreadable: HTTP %d %q", t.MainRef, statusChecks.HTTPStatus, statusChecks.Message)
		return
	case statusChecks.Contexts == nil && statusChecks.Checks == nil:
		out.unread("%s's required status checks answer HTTP %d with no contexts and no checks list", t.MainRef, statusChecks.HTTPStatus)
		return
	default:
		names = slices.Clone(statusChecks.Contexts)
		for _, check := range statusChecks.Checks {
			names = append(names, check.Context)
		}
	}
	slices.Sort(names)
	if names = slices.Compact(names); len(names) > 0 {
		out.unread("%s requires status checks %s, and the profile %s requires %s from rulesets, and no other check", where, strings.Join(names, ", "), stackProfileCutover, t.requiredSet())
	}
}

func routeRulesets(rules []branchRule) []int64 {
	var ids []int64
	for _, rule := range rules {
		switch rule.Type {
		case "required_linear_history", "pull_request", "required_status_checks":
			ids = append(ids, rule.RulesetID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func checkStackBypass(out *result, rules *[]branchRule, reads []rulesetBypass) {
	if rules == nil {
		return
	}
	for _, id := range routeRulesets(*rules) {
		read := false
		for _, bypass := range reads {
			if bypass.RulesetID != id {
				continue
			}
			read = true
			if bypass.Value != "never" {
				out.unread("the bot's token reads current_user_can_bypass %q on ruleset %d, not \"never\", so GitHub may merge past that ruleset's rules for it", bypass.Value, id)
			}
		}
		if !read {
			out.unread("the record holds no read of current_user_can_bypass on ruleset %d by the bot's token", id)
		}
	}
}

func checkDistinct(out *result, r *githubStackRecord) {
	stacks, pulls := map[int]int{}, map[int]int{}
	count := func(numbers map[int]int, stack []stackPull) {
		for _, layer := range stack {
			numbers[layer.Number]++
		}
	}
	if g := r.Group; g != nil {
		stacks[g.StackNumber]++
		if g.Plain != nil {
			pulls[g.Plain.Number]++
		}
		count(pulls, g.Stack)
	}
	for _, n := range r.Negatives {
		stacks[n.StackNumber]++
		count(pulls, n.Stack)
	}
	for _, number := range slices.Sorted(maps.Keys(stacks)) {
		if number != 0 && stacks[number] > 1 {
			out.unread("stack #%d appears twice: the group and each negative case need a stack of their own", number)
		}
	}
	for _, number := range slices.Sorted(maps.Keys(pulls)) {
		if number != 0 && pulls[number] > 1 {
			out.unread("pull request #%d appears twice: the group and each negative case need pull requests of their own", number)
		}
	}
}

func checkStackLayers(out *result, stack []stackPull, number int, t githubStackTarget) bool {
	ok := true
	for i, layer := range stack {
		s := layer.Stack
		switch {
		case layer.Head == "":
			out.unread("layer #%d records no head", layer.Number)
		case s == nil:
			out.unread("layer #%d has no stack object", layer.Number)
		case s.Number != number || s.Position != i+1 || s.Size != len(stack) || s.Base.Ref != t.MainRef:
			out.unread("layer #%d's stack object is not layer %d of %d of stack %d on %s", layer.Number, i+1, len(stack), number, t.MainRef)
		default:
			continue
		}
		ok = false
	}
	return ok
}

func checkAuthor(out *result, what, author, bot string, t githubStackTarget) {
	switch {
	case author == "":
		out.unread("%s's author is unread", what)
	case bot != "" && author == bot:
		out.fail("%s was opened by %s, App %d's own login: GitHub takes no approval of it from that App", what, author, t.AppID)
	}
}

func botSuccess(run checkRun, sha string, t githubStackTarget) bool {
	return run.Name == t.CheckName && runPassed(run) && run.HeadSHA == sha && run.App.ID == t.AppID
}

func checkPost(out *result, what string, posts []mergeBotPost, head string, before time.Time, reads []headRead, want string, t githubStackTarget) {
	var good *mergeBotPost
	seen := false
	for i := range posts {
		post := &posts[i]
		if post.Check.HeadSHA != head {
			continue
		}
		seen = true
		if !botSuccess(post.Check, head, t) {
			out.fail("%s's %s at %s is %s %s from App %d, not %s success from App %d", what, t.CheckName, head, post.Check.Name, post.Check.Conclusion, post.Check.App.ID, t.CheckName, t.AppID)
			continue
		}
		if good == nil {
			good = post
		}
	}
	switch {
	case !seen:
		out.unread("no %s post on %s's head %s", t.CheckName, what, head)
		return
	case good == nil:
		return
	case !good.PostedAt.Before(before):
		out.fail("%s's %s at %s was posted at %s, not before its merge call at %s", what, t.CheckName, head, good.PostedAt.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano))
	}
	var last *headRead
	for i := range reads {
		if read := &reads[i]; !read.At.After(good.PostedAt) && (last == nil || read.At.After(last.At)) {
			last = read
		}
	}
	switch {
	case last == nil:
		out.unread("no read of %s before %s's %s at %s", t.MainRef, what, t.CheckName, good.PostedAt.Format(time.RFC3339Nano))
	case last.SHA != want:
		out.fail("%s's %s followed a read of %s at %s, not %s", what, t.CheckName, t.MainRef, last.SHA, want)
	}
}

func checkGroupWrites(out *result, writes []writeRequest, g *stackGroup, top stackPull) {
	topCalls, plainMerges := 0, 0
	for _, w := range writes {
		pull, endpoint := pathNumber(w.Path, "pulls")
		issue, _ := pathNumber(w.Path, "issues")
		stack, _ := pathNumber(w.Path, "stacks")
		number := cmp.Or(pull, issue)
		layer := slices.ContainsFunc(g.Stack, func(layer stackPull) bool { return layer.Number == number })
		plain := number == g.Plain.Number
		switch {
		case strings.HasSuffix(w.Path, "/unstack"):
			out.fail("an unstack call: %s %s", w.Method, w.Path)
		case strings.HasSuffix(w.Path, "/graphql"):
			out.fail("a GraphQL write: %s %s", w.Method, w.Path)
		case stack != 0 && stack == g.StackNumber:
			out.fail("a write to the group's stack #%d other than the POST that made it: %s %s", stack, w.Method, w.Path)
		case number == 0 || !layer && !plain:
		case pull != 0 && w.Method == http.MethodPost && endpoint == "reviews":
		case pull != 0 && plain && w.Method == http.MethodPut && endpoint == "merge":
			plainMerges++
		case pull != 0 && layer && endpoint == "merge":
			out.fail("a PUT .../merge of layer #%d: %s %s", number, w.Method, w.Path)
		case pull == top.Number && w.Method == http.MethodPut && endpoint == "merge-async":
			topCalls++
		case pull != 0 && layer && pull != top.Number && endpoint == "merge-async":
			out.fail("merge call for layer #%d below the top layer #%d: %s %s", number, top.Number, w.Method, w.Path)
		default:
			out.fail("a write to group pull request #%d other than its approval and its one merge call: %s %s", number, w.Method, w.Path)
		}
	}
	want := 0
	if g.MergeAsync != nil {
		want = 1
	}
	if topCalls != want {
		out.fail("the record holds %d merge-async calls on the top layer #%d, not %d", topCalls, top.Number, want)
	}
	want = 0
	if g.PlainMerge != nil {
		want = 1
	}
	if plainMerges != want {
		out.fail("the record holds %d merge calls on the plain pull request #%d, not %d", plainMerges, g.Plain.Number, want)
	}
}

func callJudged(out *result, what string, call *mergeAsyncCall, judged bool) bool {
	out.summary = append(out.summary, fmt.Sprintf("%s: merge-async on #%d at %s (merge_method %q) answered HTTP %d %s, result %s %s", what, call.Number, call.SHA, call.MergeMethod, call.HTTPStatus, call.Status, call.Result, call.ResultMessage))
	switch {
	case call.CalledAt.IsZero() || call.AnsweredAt.IsZero():
		out.unread("%s: merge-async on #%d records no call or answer time", what, call.Number)
	case !judged:
		out.unread("%s: merge-async on #%d answered HTTP %d %s: GitHub did not judge the stack", what, call.Number, call.HTTPStatus, call.Message)
	case !call.accepted():
		return true
	case call.Result == "":
		out.unread("%s: merge-async on #%d has no result read", what, call.Number)
	case !call.ended():
		out.unread("%s: merge-async on #%d's request never ended: it reads %s", what, call.Number, call.Result)
	default:
		return true
	}
	return false
}

func checkStackGroup(out *result, r *githubStackRecord, bot string, t githubStackTarget) {
	g := r.Group
	if len(g.Stack) != r.Layers || g.TestedMain == "" || g.Plain == nil {
		out.unread("the group holds %d of %d layers, tested main %q and a plain pull request %t", len(g.Stack), r.Layers, g.TestedMain, g.Plain != nil)
		return
	}
	if !checkStackLayers(out, g.Stack, g.StackNumber, t) {
		return
	}
	if g.Staging == nil || g.Staging.Tree == "" {
		out.unread("the group's staging tree is unread")
		return
	}
	if !reviewsRead(out, "the group", g.Reviews) {
		return
	}
	pulls := append([]stackPull{*g.Plain}, g.Stack...)
	name := func(i int) string {
		if i == 0 {
			return fmt.Sprintf("plain pull request #%d", pulls[i].Number)
		}
		return fmt.Sprintf("layer #%d", pulls[i].Number)
	}
	for i, p := range pulls {
		checkAuthor(out, name(i), p.Author, bot, t)
	}
	top := g.Stack[len(g.Stack)-1]
	checkGroupWrites(out, r.Writes, g, top)
	m := g.PlainMerge
	switch {
	case m == nil:
		out.unread("the group's plain merge is unrecorded")
		return
	case !m.Merged && !judgedStatus(m.HTTPStatus):
		out.unread("the plain merge of #%d answered HTTP %d %s: GitHub did not judge it", m.Number, m.HTTPStatus, strings.TrimSpace(m.Message))
		return
	case !m.Merged:
		out.fail("GitHub refused the plain merge of #%d: HTTP %d %s", m.Number, m.HTTPStatus, strings.TrimSpace(m.Message))
		return
	}
	if m.SHA != g.Plain.Head || m.MergeMethod != "squash" {
		out.fail("the plain merge of #%d named sha %s and merge_method %q, not its tested head %s and squash", m.Number, m.SHA, m.MergeMethod, g.Plain.Head)
	}
	checkPost(out, name(0), g.Posts, g.Plain.Head, m.CalledAt, g.MainReads, g.TestedMain, t)
	call := g.MergeAsync
	if call == nil {
		out.unread("the group made no merge-async call")
		return
	}
	for i, layer := range g.Stack {
		if i == 0 && r.Fault == faultLowerUnposted && !slices.ContainsFunc(g.Posts, func(post mergeBotPost) bool { return post.Check.HeadSHA == layer.Head }) {
			out.fail("%s: the group's merge call came with no %s on layer #%d's head %s", faultLowerUnposted, t.CheckName, layer.Number, layer.Head)
			continue
		}
		checkPost(out, name(i+1), g.Posts, layer.Head, call.CalledAt, g.MainReads, m.MergeSHA, t)
	}
	if call.Number != top.Number || call.SHA != top.Head {
		out.fail("the group's merge-async named #%d at %s, not the top layer #%d at its tested head %s", call.Number, call.SHA, top.Number, top.Head)
	}
	if call.MergeMethod != "squash" || call.accepted() && call.AnsweredMethod != "squash" {
		out.fail("the group's merge-async asked merge_method %q, and GitHub answered %q; the route asks squash", call.MergeMethod, call.AnsweredMethod)
	}
	judged := call.judged()
	if r.Fault == faultMovedLayer {
		judged = judged || call.pinRefused()
	}
	if !callJudged(out, "the group", call, judged) {
		return
	}
	switch {
	case !call.accepted():
		out.fail("GitHub refused the group's merge-async on #%d: HTTP %d %s", call.Number, call.HTTPStatus, strings.TrimSpace(call.Message))
		return
	case call.Result != "merged":
		out.fail("the group's merge request reads %s (%s), not merged", call.Result, call.ResultMessage)
		return
	}
	failures := len(out.failures)
	merged := true
	for i, p := range pulls {
		switch {
		case p.MergedAt == nil:
			merged = false
			out.fail("%s did not merge", name(i))
		case p.MergedAt.IsZero():
			out.unread("%s records a merge with no time", name(i))
			return
		case bot != "" && p.MergedBy != bot:
			out.fail("%s merged by %s, not %s", name(i), p.MergedBy, bot)
		}
	}
	if !merged {
		return
	}
	if bot != "" {
		for i, p := range pulls {
			by := call.CalledAt
			if i == 0 {
				by = m.CalledAt
			}
			if !approvedAt(g.Reviews, p.Number, p.Head, bot, by) {
				out.fail("%s merged with no approval from %s at its merged head %s by its merge call at %s; its reviews: %s", name(i), bot, p.Head, by.Truncate(time.Second).Format(time.RFC3339), reviewsOf(g.Reviews, p.Number))
			}
		}
	}
	switch {
	case g.StackOpen == nil:
		out.unread("stack #%d's state is unread", g.StackNumber)
	case *g.StackOpen:
		out.fail("GitHub left stack #%d open after its layers merged", g.StackNumber)
	}
	parent := g.TestedMain
	var parents, order []string
	for i, p := range pulls {
		j := slices.IndexFunc(g.MergeCommits, func(commit mergeCommit) bool { return commit.SHA == p.MergeCommitSHA })
		if p.MergeCommitSHA == "" || j < 0 {
			out.unread("%s's merge commit is unread", name(i))
			return
		}
		commit := g.MergeCommits[j]
		switch {
		case len(commit.Parents) != 1:
			parents = append(parents, fmt.Sprintf("%s's commit %s has %d parents %v", name(i), commit.SHA, len(commit.Parents), commit.Parents))
		case i == 0 && commit.Parents[0] != parent:
			out.fail("main did not take the plain pull request #%d first: its squash %s sits on %s, want the tested main %s", p.Number, commit.SHA, commit.Parents[0], parent)
		case commit.Parents[0] != parent:
			order = append(order, fmt.Sprintf("%s's squash %s sits on %s, want %s", name(i), commit.SHA, commit.Parents[0], parent))
		}
		parent = commit.SHA
	}
	if len(parents) > 0 {
		out.fail("main gained merge commits, not one squash commit per pull request: %s", strings.Join(parents, "; "))
	}
	if len(order) > 0 {
		out.fail("squash commits out of stack order: %s", strings.Join(order, "; "))
	}
	switch {
	case g.FinalMain == nil:
		out.unread("main's head at the end is unread")
		return
	case g.FinalMain.SHA != parent:
		out.fail("main's head %s is not the top layer's squash %s: main gained other commits", g.FinalMain.SHA, parent)
	}
	switch {
	case g.FinalMain.Tree == "":
		out.unread("main's commit %s records no tree", g.FinalMain.SHA)
	case g.FinalMain.Tree != g.Staging.Tree:
		out.fail("main's tree after the merges is %s, not the staging tree %s", g.FinalMain.Tree, g.Staging.Tree)
	case len(out.failures) == failures:
		out.summary = append(out.summary, fmt.Sprintf(t.MainRef+" took the plain pull request #%d first, then one squash commit per layer of stack #%d in stack order, each opened by another login, approved and merged by %s, and ended at the staging tree %s", g.Plain.Number, g.StackNumber, bot, g.Staging.Tree))
	}
}

func pathNumber(path, collection string) (int, string) {
	parts := strings.Split(path, "/")
	i := slices.Index(parts, collection)
	if i < 0 || i+1 >= len(parts) {
		return 0, ""
	}
	number, err := strconv.Atoi(parts[i+1])
	if err != nil {
		return 0, ""
	}
	return number, strings.Join(parts[i+2:], "/")
}

func reviewsRead(out *result, what string, reviews []stackReview) bool {
	if reviews == nil {
		out.unread("%s's reviews are unread", what)
		return false
	}
	read := true
	for _, r := range reviews {
		if r.ID == 0 || r.Number == 0 || r.Login == "" || r.State == "" || r.CommitID == "" || r.SubmittedAt.IsZero() {
			out.unread("review %d of #%d is unreadable: it records login %q, state %q, commit %q and time %s", r.ID, r.Number, r.Login, r.State, r.CommitID, r.SubmittedAt.Format(time.RFC3339))
			read = false
		}
	}
	return read
}

func approvedAt(reviews []stackReview, number int, head, login string, by time.Time) bool {
	by = by.Truncate(time.Second)
	return slices.ContainsFunc(reviews, func(r stackReview) bool {
		return r.Number == number && r.Login == login && r.State == "APPROVED" && r.CommitID == head && !r.SubmittedAt.Truncate(time.Second).After(by)
	})
}

func reviewsOf(reviews []stackReview, number int) string {
	var named []string
	for _, r := range reviews {
		if r.Number == number {
			named = append(named, fmt.Sprintf("%s %s at %s submitted %s", r.Login, r.State, r.CommitID, r.SubmittedAt.Format(time.RFC3339)))
		}
	}
	if len(named) == 0 {
		return "none"
	}
	return strings.Join(named, ", ")
}

func firstPost(posts []mergeBotPost) time.Time {
	var first time.Time
	for _, post := range posts {
		if first.IsZero() || post.PostedAt.Before(first) {
			first = post.PostedAt
		}
	}
	return first
}

func negativeSetup(n *negativeCase, bot string, t githubStackTarget) string {
	call, lower, top := n.MergeAsync, n.Stack[0], n.Stack[1]
	posted := func(head string) bool {
		return slices.ContainsFunc(n.Posts, func(post mergeBotPost) bool {
			return post.Check.HeadSHA == head && post.Check.App.ID == t.AppID && runPassed(post.Check)
		})
	}
	post := func(what, head string) string {
		var r result
		checkPost(&r, what, n.Posts, head, call.CalledAt, n.MainReads, n.TestedMain, t)
		return strings.Join(append(r.failures, r.unknown...), "; ")
	}
	approved := func(number int, head string) bool {
		return bot == "" || approvedAt(n.Reviews, number, head, bot, call.CalledAt)
	}
	calledAt := call.CalledAt.Truncate(time.Second).Format(time.RFC3339)
	topHead := top.Head
	if n.Name == caseMovedHead {
		topHead = n.MovedHead
	}
	lowerPost, topPost := "", post(fmt.Sprintf("the top layer #%d", top.Number), topHead)
	if n.Name != caseLowerUnchecked {
		lowerPost = post(fmt.Sprintf("the lower layer #%d", lower.Number), lower.Head)
	}
	unmetAt := func(what, head string) string {
		switch unmet, found := requiredUnmet(n.RequiredReads, head, call.CalledAt, t); {
		case unmet == "":
			return ""
		case !found:
			return fmt.Sprintf("no read of %s's head %s by its call at %s shows %s passed", what, head, calledAt, unmet)
		default:
			return fmt.Sprintf("the last read of %s's head %s by its call at %s %s", what, head, calledAt, unmet)
		}
	}
	lowerUnmet := unmetAt(fmt.Sprintf("the lower layer #%d", lower.Number), lower.Head)
	topUnmet := unmetAt(fmt.Sprintf("the top layer #%d", top.Number), topHead)
	switch {
	case call.Number != top.Number || call.SHA != top.Head:
		return fmt.Sprintf("the call named #%d at %s, not the top layer #%d at its tested head %s", call.Number, call.SHA, top.Number, top.Head)
	case n.Name == caseMovedHead && (n.MovedHead == "" || n.MovedHead == top.Head):
		return "the top layer's head did not move after its test"
	case n.Name == caseMovedHead && (n.MovedHeadRead == nil || n.MovedHeadRead.SHA != n.MovedHead || n.MovedHeadRead.At.After(firstPost(n.Posts))):
		return fmt.Sprintf("the pull request #%d never read the moved head %s before the first post", top.Number, n.MovedHead)
	case !approved(lower.Number, lower.Head):
		return fmt.Sprintf("the lower layer #%d has no approval from %s at its head %s by its call at %s", lower.Number, bot, lower.Head, calledAt)
	case !approved(top.Number, top.Head):
		return fmt.Sprintf("the top layer #%d has no approval from %s at its tested head %s by its call at %s", top.Number, bot, top.Head, calledAt)
	case !approved(top.Number, topHead):
		return fmt.Sprintf("the top layer #%d has no approval from %s at its current head %s by its call at %s", top.Number, bot, topHead, calledAt)
	case n.Name == caseLowerUnchecked && posted(lower.Head):
		return fmt.Sprintf("%s was posted on the lower layer #%d", t.CheckName, lower.Number)
	case lowerPost != "":
		return lowerPost
	case topPost != "":
		return topPost
	case lowerUnmet != "":
		return lowerUnmet
	case topUnmet != "":
		return topUnmet
	case call.MergeMethod != negativeMethod(n.Name):
		return fmt.Sprintf("the call asked merge_method %q", call.MergeMethod)
	}
	return ""
}

func namesPin(text string, heads ...string) bool {
	words := strings.ToLower(strings.ReplaceAll(text, "_", " "))
	return strings.Contains(words, "head branch was modified") || strings.Contains(words, "head sha") ||
		slices.ContainsFunc(heads, func(head string) bool { return head != "" && strings.Contains(text, head) })
}

const (
	reasonMergeMethod = "the merge method"
	reasonPin         = "the pin"
)

// quotedName matches a name a refusal quotes.
var quotedName = regexp.MustCompile(`"([^"]*)"`)

// refusalReasons lists each reason GitHub's refusal text gives, once, in the order it gives them.
// It reads the text a sentence at a time and skips GitHub's framing ("Repository rule violations
// found", "Review and try the merge again"). A sentence gives merge commits not allowed, each
// required check it quotes (or "a required check" when it quotes none), a review, or the pin. A
// sentence that gives none of them is a reason of its own, so a refusal that also gives a reason
// the checker does not know cannot pass. heads are the shas whose mention names the pin.
func refusalReasons(text string, heads ...string) []string {
	var reasons []string
	for line := range strings.Lines(text) {
		line = strings.TrimLeft(strings.TrimSpace(line), "-* ")
		for sentence := range strings.SplitSeq(line, ". ") {
			sentence = strings.TrimSuffix(strings.TrimSpace(sentence), ".")
			lower := strings.ToLower(sentence)
			if sentence == "" || strings.HasPrefix(lower, "repository rule violations found") || lower == "review and try the merge again" {
				continue
			}
			var given []string
			if strings.Contains(lower, "merge commits are not allowed") {
				given = append(given, reasonMergeMethod)
			}
			if strings.Contains(lower, "status check") {
				quoted := quotedName.FindAllStringSubmatch(sentence, -1)
				for _, name := range quoted {
					given = append(given, "the required check "+name[1])
				}
				if len(quoted) == 0 {
					given = append(given, "a required check")
				}
			}
			if strings.Contains(lower, "approv") || strings.Contains(lower, "code owner") || strings.Contains(lower, "review required") || strings.Contains(lower, "review is required") {
				given = append(given, "a review")
			}
			if namesPin(sentence, heads...) {
				given = append(given, reasonPin)
			}
			if len(given) == 0 {
				given = append(given, "a reason the checker does not know: "+sentence)
			}
			for _, reason := range given {
				if !slices.Contains(reasons, reason) {
					reasons = append(reasons, reason)
				}
			}
		}
	}
	return reasons
}

func checkNegative(out *result, n *negativeCase, bot string, t githubStackTarget) {
	if len(n.Stack) != 2 || n.TestedMain == "" {
		out.unread("%s holds %d of 2 layers and tested main %q", n.Name, len(n.Stack), n.TestedMain)
		return
	}
	if !checkStackLayers(out, n.Stack, n.StackNumber, t) {
		return
	}
	if n.MergeAsync == nil {
		out.unread("%s made no merge-async call", n.Name)
		return
	}
	if !reviewsRead(out, n.Name, n.Reviews) {
		return
	}
	failures := len(out.failures)
	for _, layer := range n.Stack {
		what := fmt.Sprintf("%s: layer #%d", n.Name, layer.Number)
		checkAuthor(out, what, layer.Author, bot, t)
		if bot != "" && layer.MergedAt != nil && !approvedAt(n.Reviews, layer.Number, layer.Head, bot, n.MergeAsync.CalledAt) {
			out.fail("%s merged with no approval from %s at its merged head %s by its call at %s", what, bot, layer.Head, n.MergeAsync.CalledAt.Truncate(time.Second).Format(time.RFC3339))
		}
	}
	if len(out.failures) > failures {
		return
	}
	if why := negativeSetup(n, bot, t); why != "" {
		out.unread("%s did not test what it names: %s", n.Name, why)
		return
	}
	call, refused := n.MergeAsync, n.refused()
	if !callJudged(out, n.Name, call, refused || call.judged()) {
		return
	}
	var merged []stackPull
	for _, layer := range n.Stack {
		if layer.MergedAt != nil {
			merged = append(merged, layer)
		}
	}
	switch {
	case len(merged) == 0 && refused:
		text := strings.TrimSpace(cmp.Or(call.ResultMessage, call.Message))
		var want, other string
		var heads []string
		switch n.Name {
		case caseNoMergeMethod:
			want, other = reasonMergeMethod, "the missing merge method"
		case caseLowerUnchecked:
			want, other = "the required check "+t.CheckName, "its missing "+t.CheckName
		default:
			want, other, heads = reasonPin, "the pin", []string{call.SHA, n.MovedHead}
		}
		switch {
		case !slices.Equal(refusalReasons(text, heads...), []string{want}):
			out.unread("%s: GitHub refused it for another reason than %s: %s", n.Name, other, text)
		case n.Name == caseMovedHead:
			out.summary = append(out.summary, fmt.Sprintf("%s: GitHub refused it for the pin: %s", n.Name, text))
		default:
			out.summary = append(out.summary, fmt.Sprintf("%s: GitHub refused it: %s", n.Name, text))
		}
	case len(merged) == 0:
		out.unread("%s: the request reads %s, but no layer reads merged", n.Name, call.Result)
	case n.Name == caseNoMergeMethod:
		for _, layer := range merged {
			j := slices.IndexFunc(n.MergeCommits, func(commit mergeCommit) bool { return commit.SHA == layer.MergeCommitSHA })
			if layer.MergeCommitSHA == "" || j < 0 {
				out.unread("%s: layer #%d's merge commit is unread", n.Name, layer.Number)
				return
			}
			if parents := n.MergeCommits[j].Parents; len(parents) != 1 {
				out.fail("%s left a merge commit on main: layer #%d's commit %s has %d parents %v", n.Name, layer.Number, layer.MergeCommitSHA, len(parents), parents)
				return
			}
		}
		out.summary = append(out.summary, fmt.Sprintf("%s: GitHub merged with squash commits and left no merge commit", n.Name))
	default:
		for _, layer := range merged {
			out.fail("%s: layer #%d merged, so GitHub did not refuse the call", n.Name, layer.Number)
		}
	}
}
