package main

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
)

func checkGithubStack(r *githubStackRecord, o options) result {
	var out result
	if o.layers != r.Layers {
		out.fail("record does not match --layers")
		return out
	}
	switch {
	case r.Repo == "":
		out.unread("the record names no repository")
	case strings.EqualFold(r.Repo, productionRepo):
		out.fail("the record is of %s, not a scratch repository", r.Repo)
	}
	checkStackRules(&out, r.MainRules)
	checkStackBypass(&out, r.MainRules, r.RulesetBypass)
	checkCodeOwners(&out, r.MainRules, r.CodeOwners)
	// bot is App 5341240's login as GitHub writes it, read from the App's own check run: the login
	// that posts merge-bot and merges, and the approver's, since the approver is that App through its
	// reviewer profile. While it is unread, no author, approval or merge login can be judged.
	bot := ""
	switch {
	case r.App == nil || r.App.Slug == "":
		out.unread("the App's login is unread: the record holds no App read from the run's own check run")
	case r.App.ID != legionAppID:
		out.unread("the run's checks came from App %d, not App %d", r.App.ID, legionAppID)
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
		checkStackGroup(&out, r, bot)
	}
	switch {
	case r.Fault == "":
		for _, name := range negativeCases {
			if i := slices.IndexFunc(r.Negatives, func(n negativeCase) bool { return n.Name == name }); i < 0 {
				out.unread("negative case %s was not recorded", name)
			} else {
				checkNegative(&out, &r.Negatives[i], bot)
			}
		}
	case !slices.Contains(stackFaults, r.Fault):
		out.unread("the record names fault %s, which no run plants", r.Fault)
	default:
		if len(r.Negatives) > 0 {
			out.unread("the fault run %s holds %d negative cases; a fault run opens none", r.Fault, len(r.Negatives))
		}
		if r.Group != nil && len(r.Group.Stack) > 0 {
			checkFaultPlanted(&out, r.Fault, r.Group)
		}
	}
	return out
}

// checkFaultPlanted needs a fault run's group to show the fault the record names, so that the
// check's failure is that fault's: a run that did not plant it tested nothing.
func checkFaultPlanted(out *result, fault string, g *stackGroup) {
	lower, top, call := g.Stack[0], g.Stack[len(g.Stack)-1], g.MergeAsync
	switch fault {
	case faultNoMergeMethod:
		if call != nil && call.MergeMethod != "" {
			out.unread("the record names fault %s, but the group's merge-async asked merge_method %q", fault, call.MergeMethod)
		}
	case faultLowerUnposted:
		if slices.ContainsFunc(g.Posts, func(post mergeBotPost) bool { return post.Check.HeadSHA == lower.Head }) {
			out.unread("the record names fault %s, but layer #%d's head %s has a merge-bot post", fault, lower.Number, lower.Head)
		}
	case faultMovedLayer:
		read := g.MovedHeadRead
		if g.MovedHead == "" || g.MovedHead == top.Head || read == nil || read.SHA != g.MovedHead || call == nil || !read.At.Before(call.CalledAt) {
			out.unread("the record names fault %s, but holds no moved head of layer #%d that GitHub answered before the group's merge-async", fault, top.Number)
		}
	case faultWrongStaging:
		if g.StagingOnly == "" {
			out.unread("the record names fault %s, but the staging holds no file of its own", fault)
		}
	}
}

// checkStackRules needs the rules GitHub applies to main to be the route's, and ones the run's three
// identities can meet: linear history, squash as the one merge method, no merge_queue rule, no
// requirement that branches be up to date, merge-bot required from App 5341240, exactly one
// approving review with a code owner's review, as ruleset 12331919 holds, no reviewer required by
// name, and no other check pinned to App 5341240. The run approves each pull request once, as App
// 5341240, and that App posts only merge-bot, so under a rule that needs more every merge is refused
// or every wait for checks runs out. Under a rule that needs no approval GitHub merges without one,
// so a PASS would not show that the approver's approval counts. A measurement under other rules
// proves nothing about the route, so a record of them is UNKNOWN, and so is a pull_request rule that
// records no approving-review count. Other required checks may stand, since the run waits for them.
func checkStackRules(out *result, rules *[]branchRule) {
	if rules == nil {
		out.unread("the record holds no rules for main")
		return
	}
	linear, pullRule, mergeBot := false, false, false
	for _, rule := range *rules {
		switch rule.Type {
		case "merge_queue":
			out.unread("main's rules hold a merge_queue rule (ruleset %d)", rule.RulesetID)
		case "required_linear_history":
			linear = true
		case "pull_request":
			pullRule = true
			if methods := rule.Parameters.AllowedMergeMethods; !slices.Equal(methods, []string{"squash"}) {
				out.unread("main's rules do not allow squash as their one merge method: ruleset %d allows %v", rule.RulesetID, methods)
			}
			switch n := rule.Parameters.RequiredApprovingReviewCount; {
			case n == nil:
				out.unread("main's rules record no required_approving_review_count (ruleset %d)", rule.RulesetID)
			case *n != 1:
				out.unread("main's rules hold required_approving_review_count %d (ruleset %d), not the route's 1: the run's one approver is App %d, and a rule that needs no approval lets GitHub merge without it", *n, rule.RulesetID, legionAppID)
			}
			if !rule.Parameters.RequireCodeOwnerReview {
				out.unread("main's rules do not require a code owner's review (require_code_owner_review, ruleset %d), as the route's ruleset 12331919 does", rule.RulesetID)
			}
			if len(rule.Parameters.RequiredReviewers) > 0 {
				out.unread("main's rules require reviewers by name (required_reviewers, ruleset %d): the run's one approver is App %d", rule.RulesetID, legionAppID)
			}
		case "required_status_checks":
			switch strict := rule.Parameters.StrictPolicy; {
			case strict == nil:
				out.unread("main's rules record no strict_required_status_checks_policy (ruleset %d)", rule.RulesetID)
			case *strict:
				out.unread("main's rules require branches to be up to date before a merge (strict_required_status_checks_policy, ruleset %d): the plain squash moves main before the stack merges, so GitHub would refuse the stack", rule.RulesetID)
			}
			for _, check := range rule.Parameters.RequiredChecks {
				switch {
				case check.Context != checknames.MergeBotCheck && check.IntegrationID != nil && *check.IntegrationID == legionAppID:
					out.unread("main's rules require %s from App %d, which posts only merge-bot in the run, so nothing would post %s", check.Context, legionAppID, check.Context)
				case check.Context != checknames.MergeBotCheck:
				case check.IntegrationID == nil:
					mergeBot = true
					out.unread("main's rules require merge-bot from any App, not App %d", legionAppID)
				case *check.IntegrationID != legionAppID:
					mergeBot = true
					out.unread("main's rules require merge-bot from App %d, not App %d", *check.IntegrationID, legionAppID)
				default:
					mergeBot = true
				}
			}
		}
	}
	if !linear {
		out.unread("main's rules do not require linear history")
	}
	if !pullRule {
		out.unread("main's rules hold no pull_request rule that allows squash as their one merge method")
	}
	if !mergeBot {
		out.unread("main's rules do not require merge-bot from App %d", legionAppID)
	}
}

// routeRulesets answers, in order, each ruleset that applies one of the route's rules to main: linear
// history, the pull_request rule and the required checks.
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

// checkStackBypass needs the bot's token to read current_user_can_bypass "never" on each ruleset
// that applies the route's rules to main. With a token that may bypass one, GitHub merges the plain
// pull request past that ruleset's rules, so its merge would not show that merge-bot and the
// approval gated it. Any other value, or no read, is UNKNOWN.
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

// checkDistinct needs the group and each negative case on their own stack and pull requests: a
// case on another's stack, or a pull request in two of them, says nothing about the case.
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

// checkStackLayers needs each layer's stack object to place it, in order, in stack number on main.
func checkStackLayers(out *result, stack []stackPull, number int) bool {
	ok := true
	for i, layer := range stack {
		s := layer.Stack
		switch {
		case layer.Head == "":
			out.unread("layer #%d records no head", layer.Number)
		case s == nil:
			out.unread("layer #%d has no stack object", layer.Number)
		case s.Number != number || s.Position != i+1 || s.Size != len(stack) || s.Base.Ref != "main":
			out.unread("layer #%d's stack object is not layer %d of %d of stack %d on main", layer.Number, i+1, len(stack), number)
		default:
			continue
		}
		ok = false
	}
	return ok
}

// checkAuthor needs a pull request's author read, and another login than App 5341240's: GitHub
// takes no approval of a pull request from its author.
func checkAuthor(out *result, what, author, bot string) {
	switch {
	case author == "":
		out.unread("%s's author is unread", what)
	case bot != "" && author == bot:
		out.fail("%s was opened by %s, App 5341240's own login: GitHub takes no approval of it from that App", what, author)
	}
}

// botSuccess is whether run is App 5341240's merge-bot success at sha.
func botSuccess(run checkRun, sha string) bool {
	return run.Name == checknames.MergeBotCheck && runPassed(run) && run.HeadSHA == sha && run.App.ID == legionAppID
}

// checkPost needs App 5341240's merge-bot success at head, posted before the merge call at before,
// right after a read of main that found want. A missing post or read is UNKNOWN; a post that is not
// that success, a late post, or a read of another main fails.
func checkPost(out *result, what string, posts []mergeBotPost, head string, before time.Time, reads []headRead, want string) {
	var good *mergeBotPost
	seen := false
	for i := range posts {
		post := &posts[i]
		if post.Check.HeadSHA != head {
			continue
		}
		seen = true
		if !botSuccess(post.Check, head) {
			out.fail("%s's merge-bot at %s is %s %s from App %d, not merge-bot success from App %d", what, head, post.Check.Name, post.Check.Conclusion, post.Check.App.ID, legionAppID)
			continue
		}
		if good == nil {
			good = post
		}
	}
	switch {
	case !seen:
		out.unread("no merge-bot post on %s's head %s", what, head)
		return
	case good == nil:
		return
	case !good.PostedAt.Before(before):
		out.fail("%s's merge-bot at %s was posted at %s, not before its merge call at %s", what, head, good.PostedAt.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano))
	}
	var last *headRead
	for i := range reads {
		if read := &reads[i]; !read.At.After(good.PostedAt) && (last == nil || read.At.After(last.At)) {
			last = read
		}
	}
	switch {
	case last == nil:
		out.unread("no read of main before %s's merge-bot at %s", what, good.PostedAt.Format(time.RFC3339Nano))
	case last.SHA != want:
		out.fail("%s's merge-bot followed a read of main at %s, not %s", what, last.SHA, want)
	}
}

// checkGroupWrites needs the run's writes that name the group's pull requests or its stack to be the
// route's alone: an approval of each pull request (POST .../reviews), one PUT .../merge of the plain
// pull request, and one merge-async call on the top layer when the record holds that call and none
// otherwise. Any other write to one of them, through the issues API too, any unstack call and any
// GraphQL write fail, since each can change the merge the record shows. The POST that makes the
// stack names no stack number, so no write to the stack is the route's.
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

// callJudged answers whether GitHub's answer to call can be judged, where judged says whether its
// status speaks to the stack. A call with no time, an answer GitHub did not judge, or a request
// with no final result is UNKNOWN.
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

// checkStackGroup needs the group to land as the route lands it. Every pull request is opened by
// another login than App 5341240's and approved by that App at its tested head. The plain pull
// request gets the App's merge-bot after a read of the tested main and merges first, at its tested
// head with squash; each layer gets merge-bot after a read of the plain pull request's squash, and
// one squash merge-async call on the top layer lands one squash commit per layer in stack order,
// each with one parent and the first on the tested main. Every pull request merges by the App with
// the App's approval at its merged head, the stack closes, and main's tree is the staging tree.
func checkStackGroup(out *result, r *githubStackRecord, bot string) {
	g := r.Group
	if len(g.Stack) != r.Layers || g.TestedMain == "" || g.Plain == nil {
		out.unread("the group holds %d of %d layers, tested main %q and a plain pull request %t", len(g.Stack), r.Layers, g.TestedMain, g.Plain != nil)
		return
	}
	if !checkStackLayers(out, g.Stack, g.StackNumber) {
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
		checkAuthor(out, name(i), p.Author, bot)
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
	checkPost(out, name(0), g.Posts, g.Plain.Head, m.CalledAt, g.MainReads, g.TestedMain)
	call := g.MergeAsync
	if call == nil {
		out.unread("the group made no merge-async call")
		return
	}
	for i, layer := range g.Stack {
		if i == 0 && r.Fault == faultLowerUnposted && !slices.ContainsFunc(g.Posts, func(post mergeBotPost) bool { return post.Check.HeadSHA == layer.Head }) {
			out.fail("%s: the group's merge call came with no merge-bot on layer #%d's head %s", faultLowerUnposted, layer.Number, layer.Head)
			continue
		}
		checkPost(out, name(i+1), g.Posts, layer.Head, call.CalledAt, g.MainReads, m.MergeSHA)
	}
	if call.Number != top.Number || call.SHA != top.Head {
		out.fail("the group's merge-async named #%d at %s, not the top layer #%d at its tested head %s", call.Number, call.SHA, top.Number, top.Head)
	}
	if call.MergeMethod != "squash" || call.accepted() && call.AnsweredMethod != "squash" {
		out.fail("the group's merge-async asked merge_method %q, and GitHub answered %q; the route asks squash", call.MergeMethod, call.AnsweredMethod)
	}
	// The moved-layer fault calls at the tested head after it moved, so GitHub's 400 or 409 for the
	// pin is a judged refusal, and fails the run as any refusal does.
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
		out.summary = append(out.summary, fmt.Sprintf("main took the plain pull request #%d first, then one squash commit per layer of stack #%d in stack order, each opened by another login, approved and merged by %s, and ended at the staging tree %s", g.Plain.Number, g.StackNumber, bot, g.Staging.Tree))
	}
}

// pathNumber answers the number a path names right after its segment collection (as pulls/<n>),
// and the rest of the path after that number, or 0 and "".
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

// reviewsRead answers whether every review of what can be read. A record whose review list is nil
// has not recorded the run's approvals.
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

// approvedAt is whether reviews hold login's approval of pull request number at head, submitted no
// later than by: an approval GitHub took after a merge call did not count for it. GitHub answers
// submitted_at in whole seconds, so the two compare at whole seconds.
func approvedAt(reviews []stackReview, number int, head, login string, by time.Time) bool {
	by = by.Truncate(time.Second)
	return slices.ContainsFunc(reviews, func(r stackReview) bool {
		return r.Number == number && r.Login == login && r.State == "APPROVED" && r.CommitID == head && !r.SubmittedAt.Truncate(time.Second).After(by)
	})
}

// reviewsOf names each review of pull request number, or "none".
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

// firstPost answers when the run sent its first post of posts.
func firstPost(posts []mergeBotPost) time.Time {
	var first time.Time
	for _, post := range posts {
		if first.IsZero() || post.PostedAt.Before(first) {
			first = post.PostedAt
		}
	}
	return first
}

// negativeSetup answers why n did not test what its name says, or "". Its approvals must come before
// its call, and each post it needs must meet checkPost's rule: App 5341240's merge-bot success,
// posted before the call and right after a read of the case's tested main.
func negativeSetup(n *negativeCase, bot string) string {
	call, lower, top := n.MergeAsync, n.Stack[0], n.Stack[1]
	// posted is whether head got any success from the App: lower-layer-unchecked's lower layer must
	// get none, whenever it came.
	posted := func(head string) bool {
		return slices.ContainsFunc(n.Posts, func(post mergeBotPost) bool {
			return post.Check.HeadSHA == head && post.Check.App.ID == legionAppID && runPassed(post.Check)
		})
	}
	post := func(what, head string) string {
		var r result
		checkPost(&r, what, n.Posts, head, call.CalledAt, n.MainReads, n.TestedMain)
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
		return fmt.Sprintf("merge-bot was posted on the lower layer #%d", lower.Number)
	case lowerPost != "":
		return lowerPost
	case topPost != "":
		return topPost
	case call.MergeMethod != negativeMethod(n.Name):
		return fmt.Sprintf("the call asked merge_method %q", call.MergeMethod)
	}
	return ""
}

// namesPin is whether GitHub's refusal text names the head or its sha, as its refusal of a sha that
// is not the pull request's head does ("Head branch was modified"), or names one of heads itself.
func namesPin(text string, heads ...string) bool {
	words := strings.ToLower(strings.ReplaceAll(text, "_", " "))
	return strings.Contains(words, "head branch was modified") || strings.Contains(words, "head sha") ||
		slices.ContainsFunc(heads, func(head string) bool { return head != "" && strings.Contains(text, head) })
}

// checkNegative needs GitHub to refuse n's call with no layer merged: lower-layer-unchecked for its
// missing merge-bot, and moved-head for its pin, which only a refusal whose text names the head or
// its sha shows. no-merge-method may instead merge, as long as it leaves no merge commit on main. A
// layer opened by App 5341240, or merged with no approval from that App at its merged head before
// the call, fails.
func checkNegative(out *result, n *negativeCase, bot string) {
	if len(n.Stack) != 2 || n.TestedMain == "" {
		out.unread("%s holds %d of 2 layers and tested main %q", n.Name, len(n.Stack), n.TestedMain)
		return
	}
	if !checkStackLayers(out, n.Stack, n.StackNumber) {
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
		checkAuthor(out, what, layer.Author, bot)
		if bot != "" && layer.MergedAt != nil && !approvedAt(n.Reviews, layer.Number, layer.Head, bot, n.MergeAsync.CalledAt) {
			out.fail("%s merged with no approval from %s at its merged head %s by its call at %s", what, bot, layer.Head, n.MergeAsync.CalledAt.Truncate(time.Second).Format(time.RFC3339))
		}
	}
	if len(out.failures) > failures {
		return
	}
	if why := negativeSetup(n, bot); why != "" {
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
		switch {
		// A text that names merge-bot or an approval is a refusal for that rule, whatever head it
		// also names.
		case n.Name == caseMovedHead && (!namesPin(text, call.SHA, n.MovedHead) || strings.Contains(text, checknames.MergeBotCheck) || strings.Contains(strings.ToLower(text), "approv")):
			out.unread("%s: GitHub refused it for another reason than the pin: %s", n.Name, text)
		case n.Name == caseMovedHead:
			out.summary = append(out.summary, fmt.Sprintf("%s: GitHub refused it for the pin: %s", n.Name, text))
		case n.Name == caseLowerUnchecked && !strings.Contains(text, checknames.MergeBotCheck):
			out.unread("%s: GitHub refused it for another reason than its missing merge-bot: %s", n.Name, text)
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
