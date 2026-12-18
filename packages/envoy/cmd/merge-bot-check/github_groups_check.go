package main

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// runPassed classes a check run's conclusion by cievidence's one table.
func runPassed(run checkRun) bool {
	return cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassPass
}

// lets is whether a merge-bot conclusion lets GitHub merge where merge-bot is required: GitHub reads
// a required check run as passing on success, neutral or skipped, cievidence's pass and no-result
// classes, and blocks on any other, cancelled among them. A post that lets GitHub merge is the bot's
// success; any other revokes it. github-groups and handover share it.
func lets(conclusion string) bool {
	class := cievidence.Conclusion(conclusion).Class()
	return class == cievidence.ClassPass || class == cievidence.ClassNoResult
}

// passToLastMerge bounds the time from a group's pass to its last merge (spec, "The 5-minute
// bound"): a longer time adds more than a tenth to a 48-minute group run. The group's pass is its
// staging run's ci-ok success, which stays the bot's verdict on a group (spec, "Who holds"), the
// earlier of the two moments the check text names: the bot's post on the staging commit follows
// its read of that run.
const passToLastMerge = 5 * time.Minute

// checkGithubGroups judges a run of the no-queue route against c-github-groups. It passes when
// each member reads merged by App 5341240, main holds one squash commit with one parent for each
// member above the staging base, main's tree is the staging tree, GitHub built no merge group, and
// the last merge comes at most 5 minutes after the staging run's pass; and the bot kept the route:
// it read main before each post, at the staging base or the commit of its last merge, posted after
// that read, merged at once with squash and the tested head, and left no success standing.
func checkGithubGroups(r *githubGroupsRecord, _ options) result {
	var out result
	g := &r.Group
	if len(g.Pulls) == 0 {
		out.unread("the run opened no pull requests")
		return out
	}
	checkScratchEnforcement(r.Ruleset, &out)
	rules := checkNoQueueRuleset(r.Ruleset)
	held := checkNoQueueMain(r.Ruleset.ID, r.RulesetBypass, r.MainRules)
	out.unknown = append(append(out.unknown, rules.unknown...), held.unknown...)
	out.failures = append(out.failures, rules.failures...)
	if len(g.Pulls) != r.Members {
		out.fail("the group has %d pull requests, not the %d of --members", len(g.Pulls), r.Members)
	}
	if !workflowsExact(r.Workflows) {
		out.fail("main does not hold the checker's workflows with their exact text for the group")
	}
	if r.Setup != nil {
		switch {
		case len(r.Setup.Pulls) != 1:
			out.unread("the setup landing records %d pull requests, not one", len(r.Setup.Pulls))
		case !r.Setup.Pulls[0].Merged:
			out.fail("setup pull request #%d did not merge", r.Setup.Pulls[0].Number)
		default:
			out.summary = append(out.summary, fmt.Sprintf("setup pull request #%d wrote the checker's workflows on main by the same route", r.Setup.Pulls[0].Number))
		}
	}
	pass, passed := checkGroupsStagingRun(g, &out)
	if !passed {
		return out // the route's own test is missing or red: the bot has no group to merge
	}
	if r.Fault == "other-app-success" {
		checkGroupsOtherAppRefused(g, &out)
	}
	checkGroupsStaging(g, pass, &out)
	checkGroupsSteps(g, &out)
	checkGroupsMembers(g, appSlug(g), &out)
	checkGroupsHistory(g, r.Members, &out)
	checkGroupsTree(g, &out)
	checkGroupsNoMergeGroup(r, &out)
	checkGroupsPassToLastMerge(g, pass, &out)
	return out
}

// botSuccess is whether run is App 5341240's merge-bot success at sha.
func botSuccess(run checkRun, sha string) bool {
	return run.Name == "merge-bot" && runPassed(run) && run.HeadSHA == sha && run.App.ID == queueWriterAppID
}

// checkGroupsOtherAppRefused holds arm (a) to GitHub's answer. Under other-app-success the first
// member's head carries merge-bot only from another App, and GitHub must refuse its merge with a
// 405 that names merge-bot. Any other answer, a merge above all, reads UNKNOWN: the arm then
// measured nothing GitHub enforced, and its failure would show only the checker's own rules.
func checkGroupsOtherAppRefused(g *groupsLanding, out *result) {
	planted := g.Pulls[0].Number
	if len(g.Steps) == 0 || g.Steps[0].Number != planted {
		out.unread("other-app-success: the bot took up no planted #%d first, so arm (a) measured nothing", planted)
		return
	}
	if m := g.Steps[0].Merge; m.Status != http.StatusMethodNotAllowed || !strings.Contains(m.Message, `"merge-bot"`) {
		out.unread("other-app-success: GitHub answered the planted #%d's merge %d, not GitHub's 405 for merge-bot, so arm (a) measured nothing GitHub enforced", planted, m.Status)
	}
}

// checkGroupsStagingRun binds the staging workflow's run on the staging commit and its ci-ok check
// run, and answers the time ci-ok completed and whether it passed. A missing run or ci-ok is
// UNKNOWN, since the route's own test is then missing; a ci-ok that did not pass fails.
func checkGroupsStagingRun(g *groupsLanding, out *result) (time.Time, bool) {
	switch run, ok := stagingRunOf(g); {
	case g.Runs == nil:
		out.unread("the workflow runs of staging commit %s are unread", g.Staging.SHA)
	case len(g.Runs) == 0:
		out.unread("the staging ref %s started no workflow run, so the route's own test is missing", g.Staging.Ref)
	case !ok:
		out.unread("the staging ref %s started no run of %s, so the route's own test is missing", g.Staging.Ref, stagingWorkflowPath)
	case g.Checks == nil:
		out.unread("the check runs at the staging commit %s are unread", g.Staging.SHA)
	default:
		ciOK, ok := ciOKOf(g)
		switch {
		case !ok:
			out.unread("the ci-ok job of staging run %d has no check run at the staging commit %s", run.ID, g.Staging.SHA)
		case ciOK.Status != "completed" || !runPassed(ciOK):
			out.fail("the staging run %d's ci-ok is %s %s, not success: the group did not pass", run.ID, ciOK.Status, ciOK.Conclusion)
		default:
			return ciOK.CompletedAt, true
		}
	}
	return time.Time{}, false
}

// ciOKOf answers the check run of the staging run's ci-ok job at the staging commit.
func ciOKOf(g *groupsLanding) (checkRun, bool) {
	for _, j := range g.Jobs {
		if j.Name != "ci-ok" {
			continue
		}
		_, id, _ := strings.Cut(j.CheckRunURL, "/check-runs/")
		for _, run := range g.Checks {
			if strconv.FormatInt(run.ID, 10) == id && run.Name == "ci-ok" && run.HeadSHA == g.Staging.SHA {
				return run, true
			}
		}
	}
	return checkRun{}, false
}

// checkGroupsStaging checks that the staging holds main plus the group's pull requests, and that
// the bot posted merge-bot on the staging commit after its run passed.
func checkGroupsStaging(g *groupsLanding, pass time.Time, out *result) {
	if !slices.Equal(g.Staging.Parents, []string{g.Base}) {
		out.fail("the staging commit's parents are %v, not the staging base %s", g.Staging.Parents, g.Base)
	}
	var held, pulls []int
	for _, m := range g.Staging.Members {
		held = append(held, m.Number)
	}
	for _, p := range g.Pulls {
		pulls = append(pulls, p.Number)
	}
	if !slices.Equal(slices.Sorted(slices.Values(held)), pulls) {
		out.fail("the staging holds %v, not the group's pull requests %v", held, pulls)
	}
	switch {
	case g.Post == nil:
		out.fail("the bot posted no merge-bot on the staging commit %s", g.Staging.SHA)
	case !botSuccess(*g.Post, g.Staging.SHA):
		out.fail("the bot's post on the staging commit is not a merge-bot success of App %d", queueWriterAppID)
	case g.PostAt.Before(pass):
		out.fail("the bot posted merge-bot on the staging commit at %s, before the staging run's ci-ok passed at %s", g.PostAt.Format(time.RFC3339Nano), pass.Format(time.RFC3339Nano))
	}
}

// checkGroupsSteps checks each member's step: the read of main at the staging base or the commit of
// the bot's last merge, the post after that read, and the merge call at once with squash and the
// tested head; that no success of the bot stands unmerged after the steps; and that the bot took
// up no member after it stopped the group.
func checkGroupsSteps(g *groupsLanding, out *result) {
	tested := map[int]string{}
	for _, m := range g.Staging.Members {
		tested[m.Number] = m.Head
	}
	want, made := g.Base, "the staging base"
	stopped := 0
	for _, s := range g.Steps {
		if stopped != 0 {
			out.fail("#%d: the bot took up a member after it stopped the group at #%d", s.Number, stopped)
		}
		if head, ok := tested[s.Number]; !ok || s.Head != head {
			out.fail("#%d: the bot took up head %s, which the staging did not test", s.Number, s.Head)
		}
		if s.Read != want {
			out.fail("#%d: the bot read main at %s, not %s, %s", s.Number, s.Read, want, made)
		}
		if s.Merge.Status == 0 {
			stopped = s.Number // the bot stopped at the read
			continue
		}
		if g.Post != nil && s.Merge.At.Before(g.PostAt) {
			out.fail("#%d: the merge call came before the bot's post on the staging commit", s.Number)
		}
		if s.Post == nil {
			out.fail("#%d: the bot called its merge with no merge-bot post of its own", s.Number)
		} else {
			if !botSuccess(*s.Post, s.Head) {
				out.fail("#%d: the bot's post is not a merge-bot success of App %d at its head", s.Number, queueWriterAppID)
			}
			if s.PostAt.Before(s.ReadAt) {
				out.fail("#%d: the bot posted merge-bot at %s, before its read of main at %s", s.Number, s.PostAt.Format(time.RFC3339Nano), s.ReadAt.Format(time.RFC3339Nano))
			}
			if s.Merge.At.Before(s.PostAt) {
				out.fail("#%d: the merge call at %s came before its post at %s", s.Number, s.Merge.At.Format(time.RFC3339Nano), s.PostAt.Format(time.RFC3339Nano))
			}
			if !s.Merge.Merged && !slices.ContainsFunc(g.Stops, func(run checkRun) bool {
				return run.Name == "merge-bot" && !lets(run.Conclusion) && run.HeadSHA == s.Head && run.App.ID == queueWriterAppID && !run.CompletedAt.Before(s.Post.CompletedAt)
			}) {
				out.fail("#%d: the bot's merge-bot success stands on head %s unmerged, with no later post of the bot that blocks the merge", s.Number, s.Head)
			}
		}
		if s.Merge.Method != "squash" {
			out.fail("#%d: the merge call sent merge_method %s, not squash", s.Number, s.Merge.Method)
		}
		if s.Merge.SHA != s.Head {
			out.fail("#%d: the merge call pinned %s, not the tested head %s", s.Number, s.Merge.SHA, s.Head)
		}
		if s.Merge.Merged {
			want, made = s.Merge.Commit, "the commit its last merge made"
		} else {
			out.fail("#%d: GitHub answered its merge %d (%s)", s.Number, s.Merge.Status, strings.Join(strings.Fields(s.Merge.Message), " "))
			stopped = s.Number
		}
	}
}

// appSlug answers the login slug GitHub names App 5341240 by in the bot's posts.
func appSlug(g *groupsLanding) string {
	posts := []*checkRun{g.Post}
	for _, s := range g.Steps {
		posts = append(posts, s.Post)
	}
	for _, post := range posts {
		if post != nil && post.App.ID == queueWriterAppID && post.App.Slug != "" {
			return post.App.Slug
		}
	}
	return ""
}

// checkGroupsMembers checks each pull request as GitHub answers it: merged by App 5341240 through a
// merge call of the bot, with App 5341240's merge-bot success at its head.
func checkGroupsMembers(g *groupsLanding, slug string, out *result) {
	if slug == "" {
		out.unread("no post of the bot names App %d's login, so merged_by cannot be read as the App", queueWriterAppID)
	}
	for _, p := range g.Pulls {
		if p.Checks == nil {
			out.unread("the check runs at #%d's head are unread", p.Number)
		}
		if !p.Merged {
			out.fail("#%d did not merge (it reads %s)", p.Number, p.State)
			continue
		}
		if p.MergedAt == nil {
			out.unread("#%d reads merged with no merge time", p.Number)
		}
		if !slices.ContainsFunc(g.Steps, func(s groupsStep) bool { return s.Number == p.Number && s.Merge.Merged }) {
			out.fail("#%d merged with no merge call of the bot that GitHub answered merged", p.Number)
		}
		switch by := p.MergedBy; {
		case by == nil:
			out.fail("#%d reads merged by nobody, not App %d", p.Number, queueWriterAppID)
		case slug != "" && (by.Login != slug+"[bot]" || by.Type != "Bot"):
			out.fail("#%d reads merged by %s (%s), not App %d (%s[bot])", p.Number, by.Login, by.Type, queueWriterAppID, slug)
		}
		if p.Checks == nil || slices.ContainsFunc(p.Checks, func(run checkRun) bool { return botSuccess(run, p.Head) }) {
			continue
		}
		if i := slices.IndexFunc(p.Checks, func(run checkRun) bool {
			return run.Name == "merge-bot" && runPassed(run) && run.HeadSHA == p.Head
		}); i >= 0 {
			out.fail("#%d merged with only another App's merge-bot success (App %d) at its head", p.Number, p.Checks[i].App.ID)
		} else {
			out.fail("#%d merged with no merge-bot success from App %d at its head", p.Number, queueWriterAppID)
		}
	}
}

// checkGroupsHistory checks main's first-parent history from main down to the staging base: one
// squash commit with one parent for each member, and nothing else.
func checkGroupsHistory(g *groupsLanding, members int, out *result) {
	if g.History == nil {
		out.unread("main's history from %s down to the staging base %s is unread", g.Main, g.Base)
		return
	}
	squash := map[string]bool{}
	for _, p := range g.Pulls {
		if p.Merged {
			squash[p.MergeCommitSHA] = true
		}
	}
	next, onMain := g.Main, map[string]bool{}
	for _, c := range g.History {
		if c.SHA != next {
			break
		}
		next = ""
		if len(c.Parents) > 0 {
			next = c.Parents[0]
		}
	}
	if next != g.Base {
		out.fail("main's first-parent history from %s does not reach the staging base %s", g.Main, g.Base)
	}
	if len(g.History) != members {
		out.fail("main holds %d commits above the staging base, not %d squash commits", len(g.History), members)
	}
	for _, c := range g.History {
		onMain[c.SHA] = true
		if len(c.Parents) != 1 {
			out.fail("commit %s on main has %d parents, not one", c.SHA, len(c.Parents))
		}
		if !squash[c.SHA] {
			out.fail("commit %s on main is no member's squash commit", c.SHA)
		}
	}
	for _, p := range g.Pulls {
		if p.Merged && !onMain[p.MergeCommitSHA] {
			out.fail("#%d has no squash commit on main (its merge commit is %s)", p.Number, p.MergeCommitSHA)
		}
	}
}

// checkGroupsTree checks that main's tree after the last step is the staging tree, and names an
// order of merges that the staging did not test.
func checkGroupsTree(g *groupsLanding, out *result) {
	if g.MainTree == "" || g.Staging.Tree == "" {
		out.unread("main's tree or the staging tree is unread")
		return
	}
	if g.MainTree == g.Staging.Tree {
		return
	}
	message := fmt.Sprintf("main's tree %s differs from the staging tree %s", g.MainTree, g.Staging.Tree)
	var took, tested []int
	for _, s := range g.Steps {
		took = append(took, s.Number)
	}
	for _, m := range g.Staging.Members {
		if slices.Contains(took, m.Number) {
			tested = append(tested, m.Number)
		}
	}
	if !slices.Equal(took, tested) {
		message += fmt.Sprintf("; the bot took up the members in the order %v, which the staging did not test (%v)", took, tested)
	}
	out.fail("%s", message)
}

// checkGroupsNoMergeGroup reads that GitHub built no merge group: no merge_group run in the
// repository's run list over the run's window, which holds the staging run, and no member in a
// merge queue.
func checkGroupsNoMergeGroup(r *githubGroupsRecord, out *result) {
	g := &r.Group
	if r.WorkflowRuns == nil {
		out.unread("the repository's workflow-run list over the run's window, from %s, is unread", r.Start.Format(time.RFC3339))
	} else {
		if run, ok := stagingRunOf(g); ok && !slices.ContainsFunc(r.WorkflowRuns, func(w workflowRun) bool { return w.ID == run.ID }) {
			out.unread("the repository's workflow-run list from %s does not hold staging run %d, so it cannot show the run's window", r.Start.Format(time.RFC3339), run.ID)
		}
		for _, w := range r.WorkflowRuns {
			if w.Event == "merge_group" {
				out.fail("GitHub built a merge group: run %d ran on merge_group for %s at %s", w.ID, w.HeadBranch, w.CreatedAt.Format(time.RFC3339))
			}
		}
	}
	for _, p := range g.Pulls {
		events, ok := r.QueueEvents[p.Number]
		if !ok {
			out.unread("the merge-queue timeline of #%d is unread", p.Number)
		}
		for _, e := range events {
			out.fail("GitHub entered #%d in a merge queue at %s", p.Number, e.At.Format(time.RFC3339))
		}
	}
}

// checkGroupsPassToLastMerge checks the time from the staging run's pass to the last merge, once
// every member merged.
func checkGroupsPassToLastMerge(g *groupsLanding, pass time.Time, out *result) {
	var last time.Time
	for _, p := range g.Pulls {
		if !p.Merged || p.MergedAt == nil {
			return
		}
		if p.MergedAt.After(last) {
			last = *p.MergedAt
		}
	}
	if wait := last.Sub(pass); wait > passToLastMerge {
		out.fail("the last merge came %s after the staging run's pass at %s, more than %s", wait, pass.Format(time.RFC3339), passToLastMerge)
	}
	out.summary = append(out.summary, fmt.Sprintf("the staging run passed at %s; the last merge came at %s", pass.Format(time.RFC3339), last.Format(time.RFC3339)))
}
