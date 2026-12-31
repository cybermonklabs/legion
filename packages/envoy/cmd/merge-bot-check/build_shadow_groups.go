package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// The codes of why a group of the session's record does not count.
const (
	shadowNoResult     = "no_result"
	shadowRunsMissing  = "runs_missing"
	shadowNotMerged    = "not_merged_at_tested_head"
	shadowOtherChanges = "other_changes"
	shadowPlantedFault = "planted_fault"
)

var shadowReasons = []string{shadowNoResult, shadowRunsMissing, shadowNotMerged, shadowOtherChanges, shadowPlantedFault}

// shadowFailureStatuses are the statuses of a failed target of a run of main that R5 counts as a
// failure: the failure outcomes of a Bazel run, less FLAKY.
var shadowFailureStatuses = []string{"FAILED", "TIMEOUT", "FAILED_TO_BUILD"}

// shadowCountedGroups is how many groups of the session's record must count, each with no fault.
const shadowCountedGroups = 25

type shadowMemberKey struct {
	number int
	head   string
}

// shadowJudged is a group of the session's record as the check reads it: the stage-mode stagings
// of the window it names, by start, the members they tested, and its own members, once each.
type shadowJudged struct {
	index    int
	label    string
	record   shadowRecordGroup
	planted  bool
	stagings []shadowStaging
	recorded map[string]shadowRecordStaging
	tested   map[shadowMemberKey]string
	order    []shadowMemberKey
	members  []shadowRecordMember
	// blind holds each member whose runs' failures the record gives in a form the check cannot
	// read, so R5's comparison of that member is unread.
	blind map[shadowMemberKey]bool
	// faulty is a group with a fault; unread a group whose faults are not all read.
	faulty, unread bool
}

// testedBy reports whether a staging of the group tested the member at its head.
func (g *shadowJudged) testedBy(m shadowRecordMember) bool {
	_, ok := g.tested[shadowMemberKey{m.Number, m.Head}]
	return ok
}

type shadowGroupJudge struct {
	out      *result
	r        *buildShadowRecord
	w        shadowWindow
	outcomes map[string]string
	window   string
	stage    map[string]shadowStaging
	pulls    map[int]shadowPull
	commits  map[string]shadowCommit
	said     map[string]bool
}

func shadowStageIndex(w shadowWindow) map[string]shadowStaging {
	stage := make(map[string]shadowStaging, len(w.stage))
	for _, s := range w.stage {
		stage[s.ID] = s
	}
	return stage
}

// checkShadowRecordGroups judges the groups of the session's record against the window's
// stage-mode stagings, GitHub's merges and main's runs, and counts the groups free of every fault.
func checkShadowRecordGroups(out *result, r *buildShadowRecord, w shadowWindow, outcomes map[string]string, window string) {
	if len(r.Session.Groups) == 0 {
		out.unread("the session's record holds no group")
		return
	}
	j := &shadowGroupJudge{out: out, r: r, w: w, outcomes: outcomes, window: window, stage: shadowStageIndex(w), said: map[string]bool{}}
	if r.Pulls != nil {
		// A pull request the read holds twice has no one answer, so it is not read.
		pulls, times := map[int]shadowPull{}, map[int]int{}
		for _, p := range r.Pulls {
			pulls[p.Number] = p
			times[p.Number]++
		}
		for number, n := range times {
			if n > 1 {
				delete(pulls, number)
			}
		}
		j.pulls = pulls
	}
	j.commits = map[string]shadowCommit{}
	for _, c := range r.Commits {
		j.commits[c.SHA] = c
	}
	groups := j.partition()
	j.merges(groups)
	for _, g := range groups {
		j.judge(g)
	}
	j.count(groups)
}

// outside says why the window holds no stage-mode staging id: its group started before --since,
// in the smoke window, or the journal holds no stage-mode group id in the window.
func (j *shadowGroupJudge) outside(id string) string {
	return shadowOutside(j.r, j.w, id, j.window)
}

func shadowOutside(r *buildShadowRecord, w shadowWindow, id, window string) string {
	if first, read := w.first[id]; read && first.StartedAt.Before(r.Since) {
		return fmt.Sprintf("its group started before --since: its first staging %s started at %s, before %s",
			first.ID, first.StartedAt.UTC().Format(time.RFC3339), r.Since.UTC().Format(time.RFC3339))
	}
	return fmt.Sprintf("the journal holds no stage-mode group %s on the build service %s", id, window)
}

// partition reads each group of the record: each staging it names must be a stage-mode staging of
// the window that no other group names, and the stagings of one of the bot's groups (a shared
// group_id, or a split half and the staging it split from) are all in one group of the record.
func (j *shadowGroupJudge) partition() []*shadowJudged {
	type holding struct {
		group   int
		staging shadowStaging
	}
	planted := ""
	if p := j.r.Session.Planted; p != nil {
		planted = p.Staging
	}
	var groups []*shadowJudged
	named := map[string]bool{}
	held := map[string]holding{}
	for i, rg := range j.r.Session.Groups {
		g := &shadowJudged{index: i, record: rg, recorded: map[string]shadowRecordStaging{}, tested: map[shadowMemberKey]string{}, blind: map[shadowMemberKey]bool{}}
		groups = append(groups, g)
		if len(rg.Stagings) == 0 {
			j.out.fail("the session's record holds a group with no staging (groups[%d])", i)
			g.label, g.faulty = fmt.Sprintf("groups[%d]", i), true
			continue
		}
		g.label = rg.Stagings[0].ID
		own := ""
		for _, rs := range rg.Stagings {
			if planted != "" && rs.ID == planted {
				g.planted = true
			}
			if named[rs.ID] {
				j.out.fail("the session's record names staging %s twice, so its group is counted twice", rs.ID)
				g.faulty = true
				continue
			}
			named[rs.ID] = true
			s, ok := j.stage[rs.ID]
			if !ok {
				j.out.fail("the session's record names staging %s, but %s", rs.ID, j.outside(rs.ID))
				g.faulty = true
				continue
			}
			root := j.w.root[s.ID]
			if own == "" {
				own = root
			} else if root != own {
				j.out.fail("group %s of the session's record holds staging %s of another of the bot's groups", g.label, s.ID)
				g.faulty = true
			}
			if h, ok := held[root]; !ok {
				held[root] = holding{i, s}
			} else if h.group != i {
				j.out.fail("%s", shadowCountedTwice(s, h.staging))
				g.faulty = true
			}
			g.stagings = append(g.stagings, s)
			g.recorded[s.ID] = rs
		}
		slices.SortStableFunc(g.stagings, func(a, b shadowStaging) int { return a.StartedAt.Compare(b.StartedAt) })
		j.readMembers(g)
	}
	for _, s := range j.w.stage {
		if !named[s.ID] {
			j.out.fail("the session's record leaves out stage-mode staging %s", s.ID)
		}
	}
	return groups
}

// shadowCountedTwice names how staging s and the staging held, in another group of the record,
// are of one of the bot's groups.
func shadowCountedTwice(s, held shadowStaging) string {
	const twice = "the session's record counts a group twice: "
	switch {
	case s.GroupID != "" && s.GroupID == held.GroupID:
		return fmt.Sprintf(twice+"staging %s is a second run of group %s, whose staging %s is in another of the record's groups", s.ID, s.GroupID, held.ID)
	case s.HalfOf != nil && *s.HalfOf == held.ID:
		return fmt.Sprintf(twice+"staging %s is a split half of staging %s, which is in another of the record's groups", s.ID, held.ID)
	case held.HalfOf != nil && *held.HalfOf == s.ID:
		return fmt.Sprintf(twice+"staging %s is a split half of staging %s, which is in another of the record's groups", held.ID, s.ID)
	}
	return fmt.Sprintf(twice+"stagings %s and %s are of one of the bot's groups, but in two of the record's groups", held.ID, s.ID)
}

// readMembers holds the group's members to the members its stagings tested, each once, and reads
// the codes and the failures the record gives.
func (j *shadowGroupJudge) readMembers(g *shadowJudged) {
	for _, s := range g.stagings {
		for _, m := range s.Members {
			k := shadowMemberKey{m.Number, m.Head}
			if _, ok := g.tested[k]; !ok {
				g.tested[k] = s.ID
				g.order = append(g.order, k)
			}
		}
	}
	listed := map[shadowMemberKey]bool{}
	for _, m := range g.record.Members {
		k := shadowMemberKey{m.Number, m.Head}
		if listed[k] {
			j.out.fail("group %s of the session's record names #%d at %s twice", g.label, m.Number, m.Head)
			g.faulty = true
			continue
		}
		listed[k] = true
		g.members = append(g.members, m)
		if _, ok := g.tested[k]; !ok && len(g.stagings) > 0 {
			j.out.fail("group %s of the session's record names #%d at %s, which no staging of the group tested", g.label, m.Number, m.Head)
			g.faulty = true
		}
	}
	if len(g.stagings) > 0 {
		for _, k := range g.order {
			if !listed[k] {
				j.out.fail("group %s of the session's record leaves out #%d at %s, which staging %s tested", g.label, k.number, k.head, g.tested[k])
				g.faulty = true
			}
		}
	}
	if g.record.Reason != "" && !slices.Contains(shadowReasons, g.record.Reason) {
		j.out.fail("group %s gives the reason %q, which is none of %s", g.label, g.record.Reason, shadowAnd(shadowReasons))
		g.faulty = true
	}
	for _, m := range g.members {
		for _, run := range []*shadowMainRun{m.MergeRun, m.ParentRun} {
			if run == nil || run.Failures == nil {
				continue
			}
			labels := map[string]bool{}
			for _, f := range *run.Failures {
				switch {
				case f.Label == "":
					j.out.unread("the session's record gives #%d's run at %s a failure with no label", m.Number, run.Commit)
				case !slices.Contains(shadowFailureStatuses, f.Status):
					j.out.unread("the session's record gives #%d's run at %s a failure of %s with status %q, which is none of %s", m.Number, run.Commit, f.Label, f.Status, shadowAnd(shadowFailureStatuses))
				case labels[f.Label]:
					j.out.unread("the session's record gives #%d's run at %s two failures of %s", m.Number, run.Commit, f.Label)
				default:
					labels[f.Label] = true
					continue
				}
				g.unread = true
				g.blind[shadowMemberKey{m.Number, m.Head}] = true
			}
		}
	}
}

// shadowAnd lists words as "a, b and c".
func shadowAnd(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

func shadowNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// once gives a line one time, however many groups it bears on.
func (j *shadowGroupJudge) once(unread bool, format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if j.said[line] {
		return
	}
	j.said[line] = true
	if unread {
		j.out.unread("%s", line)
	} else {
		j.out.fail("%s", line)
	}
}

// pull returns GitHub's pull request number. One not read is UNKNOWN, named once.
func (j *shadowGroupJudge) pull(number int) (shadowPull, bool) {
	if j.pulls == nil {
		return shadowPull{}, false
	}
	p, ok := j.pulls[number]
	if !ok {
		j.once(true, "GitHub's pull request #%d was not read", number)
	}
	return p, ok
}

// merges holds each member of the record that a staging of its group tested to GitHub: a merge it
// gives is GitHub's merge of its tested head, with GitHub's merge commit and that commit's first
// parent, and a merge of the tested head that it leaves out is not one.
func (j *shadowGroupJudge) merges(groups []*shadowJudged) {
	if j.pulls == nil {
		for _, g := range groups {
			if len(g.members) > 0 {
				j.once(true, "GitHub's pull requests of the members the session's record names were not read")
				g.unread = true
			}
		}
		return
	}
	for _, g := range groups {
		for _, m := range g.members {
			// A member no staging of the group tested fails as such, and GitHub's pull request of
			// one that no stage-mode staging of the window tested is not read.
			if !g.testedBy(m) {
				continue
			}
			p, ok := j.pull(m.Number)
			if !ok {
				g.unread = true
				continue
			}
			merge := ""
			if p.MergeCommitSHA != nil {
				merge = *p.MergeCommitSHA
			}
			if !m.Merged {
				if p.Merged && p.Head.SHA == m.Head {
					j.once(false, "the session's record says the train did not merge #%d at %s, but GitHub shows it merged at that head, so the record owes its comparison", m.Number, m.Head)
					g.faulty = true
				}
				continue
			}
			switch {
			case !p.Merged:
				j.once(false, "the session's record says the train merged #%d at %s, but GitHub shows #%d not merged", m.Number, m.Head, m.Number)
			case p.Head.SHA != m.Head:
				j.once(false, "the session's record says the train merged #%d at its tested head %s, but GitHub shows it merged at head %s", m.Number, m.Head, p.Head.SHA)
			case m.MergeCommit != merge:
				j.once(false, "the session's record gives #%d's merge commit as %s, but GitHub gives %s", m.Number, shadowNone(m.MergeCommit), shadowNone(merge))
			default:
				c, read := j.commits[merge]
				if !read {
					j.once(true, "GitHub's commit %s, #%d's merge commit, was not read", merge, m.Number)
					g.unread = true
					continue
				}
				parent := ""
				if len(c.Parents) > 0 {
					parent = c.Parents[0].SHA
				}
				if m.Parent == parent {
					continue
				}
				j.once(false, "the session's record gives #%d's parent as %s, but the first parent of its merge commit %s on GitHub is %s", m.Number, shadowNone(m.Parent), merge, shadowNone(parent))
			}
			g.faulty = true
		}
	}
}

// shadowRunGap names what is missing of main's runs for a member the train merged.
type shadowRunGap struct {
	number int
	detail string
}

// runsMissing lists, for each member the train merged, a run of main at its merge commit or its
// parent that the record does not give, gives at another commit or with no run id, or gives with
// its failures unread.
func runsMissing(g *shadowJudged) []shadowRunGap {
	var gaps []shadowRunGap
	for _, m := range g.members {
		if !m.Merged || !g.testedBy(m) {
			continue
		}
		for _, run := range []struct {
			read     *shadowMainRun
			at, what string
		}{{m.MergeRun, m.MergeCommit, "merge commit"}, {m.ParentRun, m.Parent, "parent"}} {
			switch {
			case run.read == nil:
				gaps = append(gaps, shadowRunGap{m.Number, fmt.Sprintf("no run at its %s %s", run.what, shadowNone(run.at))})
			case run.read.Commit != run.at:
				gaps = append(gaps, shadowRunGap{m.Number, fmt.Sprintf("the run at its %s %s is of commit %s", run.what, shadowNone(run.at), shadowNone(run.read.Commit))})
			case strings.TrimSpace(run.read.Run) == "":
				gaps = append(gaps, shadowRunGap{m.Number, fmt.Sprintf("the run at its %s %s gives no run id", run.what, shadowNone(run.at))})
			case run.read.Failures == nil:
				gaps = append(gaps, shadowRunGap{m.Number, fmt.Sprintf("the failures of the run at its %s %s were not read", run.what, shadowNone(run.at))})
			}
		}
	}
	return gaps
}

// shadowNewFailures lists the failures at a member's merge commit that its parent does not have,
// as R5 counts them: a merge failure is the parent's only when the parent has a failure of the
// same target, both FAILED, and the merge failure's records are some, each of them among the
// parent failure's records as many times. A new failure in a test that already failed at the
// parent, or a failure with no records, is new. ok is false when the runs are not both read.
func shadowNewFailures(m shadowRecordMember) (labels []string, ok bool) {
	if m.MergeRun == nil || m.ParentRun == nil || m.MergeRun.Failures == nil || m.ParentRun.Failures == nil ||
		m.MergeRun.Commit != m.MergeCommit || m.ParentRun.Commit != m.Parent {
		return nil, false
	}
	parent := map[string]shadowRunFailure{}
	for _, f := range *m.ParentRun.Failures {
		parent[f.Label] = f
	}
	for _, f := range *m.MergeRun.Failures {
		p, had := parent[f.Label]
		if had && f.Status == "FAILED" && p.Status == "FAILED" && len(f.Records) > 0 && shadowSubMultiset(f.Records, p.Records) {
			continue
		}
		labels = append(labels, f.Label)
	}
	slices.Sort(labels)
	return slices.Compact(labels), true
}

func shadowSubMultiset(part, whole []string) bool {
	left := map[string]int{}
	for _, r := range whole {
		left[r]++
	}
	for _, r := range part {
		if left[r] == 0 {
			return false
		}
		left[r]--
	}
	return true
}

// shadowMerged is a member the train merged, with GitHub's time of the merge and its new failures.
type shadowMerged struct {
	member shadowRecordMember
	at     *time.Time
	fresh  []string
}

// otherChanges orders the members the train merged by GitHub's merge time and finds each one with
// new failures. Member k has other changes before it when its parent is not member k-1's merge
// commit. It returns the faults of a counted group: a new failure with other changes at or before
// it, or a new failure of a member a passed staging tested; and whether a member with new
// failures has other changes at or before it. unread is a merge whose time is not read, or, when
// no member with new failures has other changes at or before it, a member whose failures the
// record gives in a form the check cannot read.
func (j *shadowGroupJudge) otherChanges(g *shadowJudged) (faults []string, holds, unread bool) {
	var merged []shadowMerged
	fresh, blind := false, false
	for _, m := range g.members {
		if !m.Merged || !g.testedBy(m) {
			continue
		}
		if g.blind[shadowMemberKey{m.Number, m.Head}] {
			blind = true
			merged = append(merged, shadowMerged{member: m})
			continue
		}
		labels, _ := shadowNewFailures(m)
		merged = append(merged, shadowMerged{member: m, fresh: labels})
		fresh = fresh || len(labels) > 0
	}
	if !fresh {
		return nil, false, blind
	}
	for i := range merged {
		p, ok := j.pull(merged[i].member.Number)
		if !ok {
			unread = true
			continue
		}
		merged[i].at = p.MergedAt
	}
	if unread {
		return nil, false, true
	}
	slices.SortStableFunc(merged, func(a, b shadowMerged) int {
		switch {
		case a.at == nil && b.at != nil:
			return 1
		case a.at != nil && b.at == nil:
			return -1
		case a.at != nil && !a.at.Equal(*b.at):
			return a.at.Compare(*b.at)
		case b.member.Parent == a.member.MergeCommit:
			return -1
		case a.member.Parent == b.member.MergeCommit:
			return 1
		}
		return a.member.Number - b.member.Number
	})
	other := -1
	for i, m := range merged {
		if i >= 1 && m.member.Parent != merged[i-1].member.MergeCommit {
			other = i
		}
		if len(m.fresh) == 0 {
			continue
		}
		if other >= 1 {
			holds = true
			faults = append(faults, fmt.Sprintf("group %s is counted where other changes that the train merged between its members can cause the failure at #%d's merge commit: %s is not #%d's merge commit",
				g.label, m.member.Number, shadowNone(merged[other].member.Parent), merged[other-1].member.Number))
			continue
		}
		if j.passedTested(g, m.member) {
			faults = append(faults, fmt.Sprintf("the bot passed group %s, but #%d's merge commit %s has failures its parent lacks: %s",
				g.label, m.member.Number, m.member.MergeCommit, strings.Join(m.fresh, ", ")))
		}
	}
	return faults, holds, blind && !holds
}

// passedTested reports whether a staging of the group that passed tested the member at its head.
func (j *shadowGroupJudge) passedTested(g *shadowJudged, m shadowRecordMember) bool {
	for _, s := range g.stagings {
		if j.outcomes[s.ID] != "passed" {
			continue
		}
		if slices.ContainsFunc(s.Members, func(t goalMember) bool { return t.Number == m.Number && t.Head == m.Head }) {
			return true
		}
	}
	return false
}

// notMergedAtHead lists each member of a passed staging of the group that GitHub does not show
// merged at the head the staging tested. unread is a member whose pull request is not read.
func (j *shadowGroupJudge) notMergedAtHead(g *shadowJudged) (members []shadowMemberKey, unread bool) {
	seen := map[shadowMemberKey]bool{}
	for _, s := range g.stagings {
		if j.outcomes[s.ID] != "passed" {
			continue
		}
		for _, m := range s.Members {
			k := shadowMemberKey{m.Number, m.Head}
			if seen[k] {
				continue
			}
			seen[k] = true
			p, ok := j.pull(m.Number)
			if !ok {
				unread = true
				continue
			}
			if !p.Merged || p.Head.SHA != m.Head {
				members = append(members, k)
			}
		}
	}
	return members, unread
}

// journalFacts holds each staging of the group to the journal: its commit, its result and, for a
// failed staging, the cause the bot gave.
func (j *shadowGroupJudge) journalFacts(g *shadowJudged) {
	for _, s := range g.stagings {
		rs, outcome := g.recorded[s.ID], j.outcomes[s.ID]
		if rs.Commit != s.SHA {
			j.out.fail("the session's record gives staging %s the commit %s, but the journal gives %s", s.ID, shadowNone(rs.Commit), s.SHA)
			g.faulty = true
		}
		if rs.Result != outcome {
			j.out.fail("the session's record gives staging %s the result %s, but the journal records its run %s", s.ID, shadowNone(rs.Result), describeOutcome(outcome))
			g.faulty = true
		}
		judged := shadowCause(strings.TrimSpace(rs.Cause), rs.CauseMembers)
		switch {
		case outcome == "failed" && strings.TrimSpace(rs.Cause) == "":
			j.out.fail("the session's record judges no cause of failed group %s", s.ID)
			g.faulty = true
		case outcome == "failed" && s.Verdict == "":
			j.out.unread("the journal holds no verdict of failed group %s, so its judged cause cannot be compared", s.ID)
			g.unread = true
		case outcome == "failed" && judged != shadowCause(s.Verdict, leftForOwnFailure(s)):
			j.out.fail("the session's record judges the cause of failed group %s as %s, but the journal gives %s", s.ID, judged, shadowCause(s.Verdict, leftForOwnFailure(s)))
			g.faulty = true
		case outcome != "failed" && (strings.TrimSpace(rs.Cause) != "" || len(rs.CauseMembers) > 0):
			j.out.fail("the session's record judges the cause %s of staging %s, but the journal records its run %s", judged, s.ID, describeOutcome(outcome))
			g.faulty = true
		}
	}
}

// judge holds a group to the rules of a counted group, or to the reason it gives for not counting.
// A group that names no stage-mode staging of the window has its own faults only.
func (j *shadowGroupJudge) judge(g *shadowJudged) {
	if len(g.stagings) == 0 {
		return
	}
	j.journalFacts(g)
	if g.planted {
		if !g.record.Counted && g.record.Reason == "" {
			j.out.fail("group %s does not count, and the session's record gives no reason", g.label)
		} else if !g.record.Counted && g.record.Reason != shadowPlantedFault {
			j.out.fail("the planted fault's group %s gives the reason %s, not %s", g.label, g.record.Reason, shadowPlantedFault)
		}
		return
	}
	last := g.stagings[len(g.stagings)-1]
	outcome := j.outcomes[last.ID]
	missing := runsMissing(g)
	fail := func(format string, args ...any) {
		j.out.fail(format, args...)
		g.faulty = true
	}
	if g.record.Counted {
		if outcome == "" {
			fail("group %s is counted, but its last staging %s did not end with a pass or a failure", g.label, last.ID)
		}
		notMerged, unread := j.notMergedAtHead(g)
		g.unread = g.unread || unread
		for _, k := range notMerged {
			fail("group %s is counted as a passed group with #%d, which the train did not merge at its tested head %s", g.label, k.number, k.head)
		}
		for _, gap := range missing {
			fail("group %s is counted with a run of main missing for #%d: %s", g.label, gap.number, gap.detail)
		}
		faults, _, unread := j.otherChanges(g)
		g.unread = g.unread || unread
		for _, fault := range faults {
			fail("%s", fault)
		}
		if g.record.Reason != "" {
			fail("group %s is counted, but gives the reason %s", g.label, g.record.Reason)
		}
		return
	}
	does := fmt.Sprintf("group %s does not count as %s, but ", g.label, g.record.Reason)
	switch g.record.Reason {
	case "":
		fail("group %s does not count, and the session's record gives no reason", g.label)
	case shadowNoResult:
		if outcome != "" {
			fail("%sits last staging %s ended %s", does, last.ID, outcome)
		}
	case shadowRunsMissing:
		if len(missing) == 0 {
			fail("%sthe session's record gives main's runs at the merge commit and the parent, with their failures, of each member the train merged", does)
		}
	case shadowNotMerged:
		if notMerged, unread := j.notMergedAtHead(g); !unread && len(notMerged) == 0 {
			fail("%sGitHub shows each member of its passed stagings merged at its tested head", does)
		}
	case shadowOtherChanges:
		if _, holds, unread := j.otherChanges(g); !unread && !holds {
			fail("%sno member the train merged has a new failure with other changes at or before it", does)
		}
	case shadowPlantedFault:
		if p := j.r.Session.Planted; p == nil {
			fail("%sthe session's record names no planted fault", does)
		} else {
			fail("%sthe planted fault names staging %s of another group", does, p.Staging)
		}
	}
}

// count needs at least 25 counted groups free of every fault; the planted fault's group never
// counts. A group whose faults are not all read may yet count.
func (j *shadowGroupJudge) count(groups []*shadowJudged) {
	counted, faulty, unread := 0, 0, 0
	for _, g := range groups {
		if !g.record.Counted || g.planted {
			continue
		}
		counted++
		switch {
		case g.faulty:
			faulty++
		case g.unread:
			unread++
		}
	}
	clean := counted - faulty - unread
	j.out.summary = append(j.out.summary, fmt.Sprintf("the session's record holds %d groups: %d counted, %d of them with no fault, and %d that do not count",
		len(groups), counted, clean, len(groups)-counted))
	if clean+unread >= shadowCountedGroups {
		return
	}
	if faulty == 0 {
		j.out.fail("the record holds %d counted groups; at least %d must count", counted, shadowCountedGroups)
		return
	}
	j.out.fail("the record holds %d counted groups, %d of them with a fault; at least %d must count with none", counted, faulty, shadowCountedGroups)
}
