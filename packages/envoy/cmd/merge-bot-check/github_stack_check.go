package main

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// reviewerLogin is the reviewer App's login as GitHub answers it: legion-reviewer, App 5341243,
// whose installation tokens the secrets broker releases from LEGION_REVIEW_APP
// (docs/deployment.md, "The legion-implementer and legion-reviewer Apps"). The implementer App
// authors and merges each pull request, and GitHub refuses an author's approval of its own.
const reviewerLogin = "legion-reviewer[bot]"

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
	switch {
	case r.App == nil || r.App.Slug == "":
		out.unread("the App's login is unread: the record holds no App read from the run's own check run")
	case r.App.ID != queueWriterAppID:
		out.unread("the run's checks came from App %d, not App %d", r.App.ID, queueWriterAppID)
	}
	if len(r.Writes) == 0 {
		out.unread("the record holds no writes, so it cannot show the run made no lower-layer or unstack call")
	}
	if r.Group == nil {
		out.unread("the record holds no group")
	} else {
		checkStackGroup(&out, r)
	}
	for _, name := range negativeCases {
		if i := slices.IndexFunc(r.Negatives, func(n negativeCase) bool { return n.Name == name }); i < 0 {
			out.unread("negative case %s was not recorded", name)
		} else {
			checkNegative(&out, &r.Negatives[i])
		}
	}
	return out
}

// checkStackRules needs the rules GitHub applies to main to be the route's: linear history, squash
// as the one merge method, no merge_queue rule, and merge-bot required from App 5341240 alone. A
// measurement under other rules proves nothing about the route, so a record of them is UNKNOWN.
// Other required checks may stand; the run waits for them as github-groups does.
func checkStackRules(out *result, rules *[]stackRule) {
	if rules == nil {
		out.unread("the record holds no rules for main")
		return
	}
	linear, squashOnly, mergeBot := false, false, false
	for _, rule := range *rules {
		switch rule.Type {
		case "merge_queue":
			out.unread("main's rules hold a merge_queue rule (ruleset %d)", rule.RulesetID)
		case "required_linear_history":
			linear = true
		case "pull_request":
			if methods := rule.Parameters.AllowedMergeMethods; !slices.Equal(methods, []string{"squash"}) {
				out.unread("main's rules do not allow squash as their one merge method: ruleset %d allows %v", rule.RulesetID, methods)
			} else {
				squashOnly = true
			}
		case "required_status_checks":
			for _, check := range rule.Parameters.RequiredChecks {
				switch {
				case check.Context != "merge-bot":
				case check.IntegrationID == nil:
					mergeBot = true
					out.unread("main's rules require merge-bot from any App, not App %d", queueWriterAppID)
				case *check.IntegrationID != queueWriterAppID:
					mergeBot = true
					out.unread("main's rules require merge-bot from App %d, not App %d", *check.IntegrationID, queueWriterAppID)
				default:
					mergeBot = true
				}
			}
		}
	}
	if !linear {
		out.unread("main's rules do not require linear history")
	}
	if !squashOnly && !slices.ContainsFunc(*rules, func(rule stackRule) bool { return rule.Type == "pull_request" }) {
		out.unread("main's rules hold no pull_request rule that allows squash as their one merge method")
	}
	if !mergeBot {
		out.unread("main's rules do not require merge-bot from App %d", queueWriterAppID)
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

// callJudged answers whether GitHub's answer to call can be judged. A call with no time, an answer
// GitHub did not judge, or a request with no final result is UNKNOWN.
func callJudged(out *result, what string, call *mergeAsyncCall) bool {
	out.summary = append(out.summary, fmt.Sprintf("%s: merge-async on #%d at %s (merge_method %q, merge_action %q) answered HTTP %d %s, result %s %s", what, call.Number, call.SHA, call.MergeMethod, call.MergeAction, call.HTTPStatus, call.Status, call.Result, call.ResultMessage))
	switch {
	case call.CalledAt.IsZero() || call.AnsweredAt.IsZero():
		out.unread("%s: merge-async on #%d records no call or answer time", what, call.Number)
	case !call.judged():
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

// checkStackGroup needs the group to land as the route lands it: the plain pull request first, then
// one squash commit per layer in stack order, each with one parent and the first on the tested
// main, every pull request merged by the App with the reviewer App's approval at its merged head,
// the stack closed, and main's tree the staging tree.
func checkStackGroup(out *result, r *githubStackRecord) {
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
	top := g.Stack[len(g.Stack)-1]
	for _, w := range r.Writes {
		if strings.HasSuffix(w.Path, "/unstack") {
			out.fail("an unstack call: %s %s", w.Method, w.Path)
			continue
		}
		if number, endpoint := pullWrite(w.Path); (endpoint == "merge" || endpoint == "merge-async") && number != top.Number && slices.ContainsFunc(g.Stack, func(layer stackPull) bool { return layer.Number == number }) {
			out.fail("merge call for layer #%d below the top layer #%d: %s %s", number, top.Number, w.Method, w.Path)
		}
	}
	switch m := g.PlainMerge; {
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
	call := g.MergeAsync
	if call == nil {
		out.unread("the group made no merge-async call")
		return
	}
	if call.Number != top.Number || call.SHA != top.Head {
		out.fail("the group's merge-async named #%d at %s, not the top layer #%d at its tested head %s", call.Number, call.SHA, top.Number, top.Head)
	}
	if call.MergeMethod != "squash" || call.MergeAction != "" || call.accepted() && call.AnsweredMethod != "squash" {
		out.fail("the group's merge-async asked merge_method %q and merge_action %q, and GitHub answered %q; the route asks squash and no action", call.MergeMethod, call.MergeAction, call.AnsweredMethod)
	}
	if !callJudged(out, "the group", call) {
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
	login := ""
	if r.App != nil && r.App.Slug != "" {
		login = r.App.Slug + "[bot]"
	}
	failures := len(out.failures)
	pulls := append([]stackPull{*g.Plain}, g.Stack...)
	name := func(i int) string {
		if i == 0 {
			return fmt.Sprintf("plain pull request #%d", pulls[i].Number)
		}
		return fmt.Sprintf("layer #%d", pulls[i].Number)
	}
	merged := true
	for i, p := range pulls {
		switch {
		case p.MergedAt == nil:
			merged = false
			out.fail("%s did not merge", name(i))
		case p.MergedAt.IsZero():
			out.unread("%s records a merge with no time", name(i))
			return
		case login != "" && p.MergedBy != login:
			out.fail("%s merged by %s, not %s", name(i), p.MergedBy, login)
		}
	}
	if !merged {
		return
	}
	for i, p := range pulls {
		if !approvedAt(g.Reviews, p.Number, p.Head) {
			out.fail("%s merged with no approval from %s at its merged head %s; its reviews: %s", name(i), reviewerLogin, p.Head, reviewsOf(g.Reviews, p.Number))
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
		out.summary = append(out.summary, fmt.Sprintf("main took the plain pull request #%d first, then one squash commit per layer of stack #%d in stack order, each merged by %s, and ended at the staging tree %s", g.Plain.Number, g.StackNumber, login, g.Staging.Tree))
	}
}

// pullWrite answers the pull request and endpoint a write to .../pulls/<n>/<endpoint> names.
func pullWrite(path string) (int, string) {
	parts := strings.Split(path, "/")
	i := slices.Index(parts, "pulls")
	if i < 0 || i+2 >= len(parts) {
		return 0, ""
	}
	number, err := strconv.Atoi(parts[i+1])
	if err != nil {
		return 0, ""
	}
	return number, parts[i+2]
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

// approvedAt is whether reviews hold the reviewer App's approval of pull request number at head.
func approvedAt(reviews []stackReview, number int, head string) bool {
	return slices.ContainsFunc(reviews, func(r stackReview) bool {
		return r.Number == number && r.Login == reviewerLogin && r.State == "APPROVED" && r.CommitID == head
	})
}

// reviewsOf names each review of pull request number, or "none".
func reviewsOf(reviews []stackReview, number int) string {
	var named []string
	for _, r := range reviews {
		if r.Number == number {
			named = append(named, fmt.Sprintf("%s %s at %s", r.Login, r.State, r.CommitID))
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

// negativeSetup answers why n did not test what its name says, or "".
func negativeSetup(n *negativeCase) string {
	posted := func(head string) bool {
		return slices.ContainsFunc(n.Posts, func(post mergeBotPost) bool {
			return post.Check.HeadSHA == head && post.Check.App.ID == queueWriterAppID && post.Check.Conclusion == "success"
		})
	}
	call, lower, top := n.MergeAsync, n.Stack[0], n.Stack[1]
	topHead := top.Head
	if n.Name == caseMovedHead {
		topHead = n.MovedHead
	}
	method, action := "squash", ""
	switch n.Name {
	case caseNoMergeMethod:
		method = ""
	case caseMergeQueue:
		action = "merge_queue"
	}
	switch {
	case call.Number != top.Number || call.SHA != top.Head:
		return fmt.Sprintf("the call named #%d at %s, not the top layer #%d at its tested head %s", call.Number, call.SHA, top.Number, top.Head)
	case n.Name == caseMovedHead && (n.MovedHead == "" || n.MovedHead == top.Head):
		return "the top layer's head did not move after its test"
	case n.Name == caseMovedHead && (n.MovedHeadRead == nil || n.MovedHeadRead.SHA != n.MovedHead || n.MovedHeadRead.At.After(firstPost(n.Posts))):
		return fmt.Sprintf("the pull request #%d never read the moved head %s before the first post", top.Number, n.MovedHead)
	case !approvedAt(n.Reviews, lower.Number, lower.Head):
		return fmt.Sprintf("the lower layer #%d has no approval from %s at its head %s", lower.Number, reviewerLogin, lower.Head)
	case !approvedAt(n.Reviews, top.Number, top.Head):
		return fmt.Sprintf("the top layer #%d has no approval from %s at its tested head %s", top.Number, reviewerLogin, top.Head)
	case !approvedAt(n.Reviews, top.Number, topHead):
		return fmt.Sprintf("the top layer #%d has no approval from %s at its current head %s", top.Number, reviewerLogin, topHead)
	case n.Name == caseLowerUnchecked && posted(lower.Head):
		return fmt.Sprintf("merge-bot was posted on the lower layer #%d", lower.Number)
	case n.Name != caseLowerUnchecked && !posted(lower.Head):
		return fmt.Sprintf("the lower layer #%d has no merge-bot from App %d", lower.Number, queueWriterAppID)
	case !posted(topHead):
		return fmt.Sprintf("the top layer's current head %s has no merge-bot from App %d", topHead, queueWriterAppID)
	case call.MergeMethod != method || call.MergeAction != action:
		return fmt.Sprintf("the call asked merge_method %q and merge_action %q", call.MergeMethod, call.MergeAction)
	}
	return ""
}

// checkNegative needs GitHub to refuse n's call with no layer merged. no-merge-method may instead
// merge, as long as it leaves no merge commit on main. A layer that merged with no approval from the
// reviewer App at its merged head fails.
func checkNegative(out *result, n *negativeCase) {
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
	unapproved := false
	for _, layer := range n.Stack {
		if layer.MergedAt != nil && !approvedAt(n.Reviews, layer.Number, layer.Head) {
			unapproved = true
			out.fail("%s: layer #%d merged with no approval from %s at its merged head %s", n.Name, layer.Number, reviewerLogin, layer.Head)
		}
	}
	if unapproved {
		return
	}
	if why := negativeSetup(n); why != "" {
		out.unread("%s did not test what it names: %s", n.Name, why)
		return
	}
	if !callJudged(out, n.Name, n.MergeAsync) {
		return
	}
	var merged []stackPull
	for _, layer := range n.Stack {
		if layer.MergedAt != nil {
			merged = append(merged, layer)
		}
	}
	switch {
	case len(merged) == 0 && n.MergeAsync.refused():
		out.summary = append(out.summary, fmt.Sprintf("%s: GitHub refused it: %s", n.Name, strings.TrimSpace(cmp.Or(n.MergeAsync.ResultMessage, n.MergeAsync.Message))))
	case len(merged) == 0:
		out.unread("%s: the request reads %s, but no layer reads merged", n.Name, n.MergeAsync.Result)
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
