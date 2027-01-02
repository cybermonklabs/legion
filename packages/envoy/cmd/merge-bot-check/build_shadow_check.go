package main

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func checkBuildShadow(r *buildShadowRecord, _ options) result {
	var out result
	if !dispatchIssueKey.MatchString(r.Issue) {
		out.unread("the record's issue %q is no Dispatch issue key", r.Issue)
		return out
	}
	if !repoName.MatchString(r.Repo) || !stagingCommit(r.Group) || !stagingCommit(r.Planted) || r.Group == r.Planted || r.ReadAt.IsZero() {
		out.unread("the record names no repository, two staging commits or a time of the read")
		return out
	}
	for _, id := range []struct{ key, value string }{{"group_staging", r.GroupStaging}, {"planted_staging", r.PlantedStaging}} {
		if id.value != "" && !stagingID(id.value) {
			out.unread("the record's %s %q is no journal id of a staging", id.key, id.value)
			return out
		}
	}
	if r.GroupStaging != "" && r.GroupStaging == r.PlantedStaging {
		out.unread("the record names staging %s for both --group-staging and --planted-staging", r.GroupStaging)
		return out
	}
	if r.Stagings == nil {
		out.unread("the record holds no read of the bot's stagings")
		return out
	}
	daysUnread := checkShadowDays(&out, r)
	selections := r.selections()
	for _, sel := range selections {
		at := r.candidates(sel)
		switch {
		case len(at) == 1 && at[0].SHA == sel.commit:
		case len(at) == 1:
			out.fail("staging %s (%s) is at commit %s, not at the %s commit %s", at[0].ID, sel.idFlag, at[0].SHA, sel.flag, sel.commit)
		case len(at) > 1 && sel.id != "":
			out.unread("the record holds staging %s (%s) %d times", sel.id, sel.idFlag, len(at))
		case len(at) > 1:
			ids := make([]string, len(at))
			for i, s := range at {
				ids[i] = s.ID
			}
			slices.Sort(ids)
			out.unread("Dispatch lists %d stagings at the %s commit %s (%s), not one; %s names one", len(at), sel.flag, sel.commit, strings.Join(ids, ", "), sel.idFlag)
		case !daysUnread:
			from, through := "", ""
			if n := len(r.StagingDays); n > 0 {
				from, through = r.StagingDays[n-1], r.StagingDays[0]
			}
			if sel.id != "" {
				out.unread("Dispatch lists no staging %s (%s) on any day from %s through %s", sel.id, sel.idFlag, from, through)
			} else {
				out.unread("Dispatch lists no staging at the %s commit %s on any day from %s through %s", sel.flag, sel.commit, from, through)
			}
		}
	}
	judged := r.judgedStagings()
	_, groupJudged := r.selected(selections[0])
	_, plantedJudged := r.selected(selections[1])
	journalRead := r.Journal != nil
	if !journalRead {
		out.unread("the bot's merge journal was not read")
	} else {
		for _, day := range r.journalDays() {
			if !slices.Contains(r.JournalDays, day) {
				unreadWith(&out, "the bot's merge journal of "+day+" was not read", r.JournalDayErrors[day])
			}
		}
	}
	trainRead := len(r.Train) > 0
	if groupJudged && !trainRead {
		out.unread("no train run was read")
	}
	commentsRead := false
	switch {
	case !plantedJudged:
	case r.CommentsError != "":
		out.unread("the comments of %s were not read: %s", r.Issue, r.CommentsError)
	case r.Comments == nil:
		out.unread("the comments of %s were not read", r.Issue)
	default:
		commentsRead = true
	}
	groupOf := shadowGroupsOf(&out, r, judged)
	var build []shadowStaging
	for _, s := range judged {
		if s.Tester == "build" {
			build = append(build, s)
		} else {
			out.fail("staging %s was tested by %s, not the build service", s.ID, cmp.Or(s.Tester, "no named tester"))
		}
		switch g := groupOf[s.ID]; {
		case g == nil:
		case g.Mode == "":
			out.unread("group %s of staging %s records no mode", s.GroupID, s.ID)
		case g.Mode != "stage":
			out.fail("group %s of staging %s was admitted in %s mode, not stage", s.GroupID, s.ID, g.Mode)
		}
		checkShadowMembers(&out, s)
		if s.SHA == r.Planted {
			checkPlantedMembers(&out, s)
		}
		if g := groupOf[s.ID]; g != nil && s.SHA == r.Group {
			checkShadowSize(&out, s, g)
		}
	}
	stage := map[string]bool{}
	for _, s := range judged {
		stage[s.ID] = true
	}
	if journalRead {
		checkShadowJournal(&out, r.Journal, stage)
	}
	checkShadowPosts(&out, r, judged, stage)
	queries := shadowQueryJudge{}
	if len(build) > 0 {
		checkShadowRuns(&out, r, build, queries)
	} else if len(judged) > 0 {
		out.unread("no selected staging was tested by the build service, so its run rules judged nothing")
	}
	said := map[string]bool{}
	for _, s := range judged {
		base := readShadowBase(&out, r, s, said)
		a := analyzeShadowStaging(&out, r, s, base, queries)
		switch s.SHA {
		case r.Group:
			if trainRead {
				checkShadowTrain(&out, r, a, base, queries)
			}
		case r.Planted:
			checkShadowPlanted(&out, r, a, commentsRead)
		}
	}
	return out
}

func shadowGroupsOf(out *result, r *buildShadowRecord, judged []shadowStaging) map[string]*shadowGroup {
	groupOf := map[string]*shadowGroup{}
	if r.Groups == nil {
		out.unread("Dispatch's groups were not read")
		return groupOf
	}
	unread := map[string]bool{}
	for _, day := range r.groupDays() {
		if !slices.Contains(r.GroupDays, day) {
			unread[day] = true
			unreadWith(out, "Dispatch's groups of "+day+" were not read", r.GroupDayErrors[day])
		}
	}
	for _, s := range judged {
		i := slices.IndexFunc(r.Groups, func(g shadowGroup) bool { return g.ID == s.GroupID })
		days := shadowGroupDays(s)
		switch {
		case i >= 0:
			groupOf[s.ID] = &r.Groups[i]
		case !unread[days[0]] && !unread[days[1]]:
			out.unread("Dispatch's groups of %s and %s hold no group %s of staging %s", days[0], days[1], s.GroupID, s.ID)
		}
	}
	return groupOf
}

func unreadWith(out *result, what, err string) {
	if err == "" {
		out.unread("%s", what)
		return
	}
	out.unread("%s: %s", what, err)
}

func checkShadowDays(out *result, r *buildShadowRecord) (unread bool) {
	for i := range shadowDays {
		day := utcDay(r.ReadAt).AddDate(0, 0, -i).Format(time.DateOnly)
		if slices.Contains(r.StagingDays, day) {
			continue
		}
		unread = true
		unreadWith(out, "Dispatch's stagings of "+day+" were not read", r.StagingDayErrors[day])
	}
	return unread
}

func checkShadowJournal(out *result, journal []dispatchJournalEntry, stage map[string]bool) {
	for _, e := range journal {
		if !stage[e.Staging] {
			continue
		}
		kind := "a merge record"
		switch e.Action {
		case mergebot.MergeIntended:
			kind = "a merge call"
		case mergebot.MergeSuccessPosted, mergebot.MergeFailurePosted:
			kind = "a " + checknames.MergeBotCheck + " post"
		}
		out.fail("the merge journal holds entry %d, %s (action %s), for stage group %s: a stage-mode group gets no merge call and no %s post",
			e.ID, kind, e.Action, e.Staging, checknames.MergeBotCheck)
	}
}

func checkShadowPosts(out *result, r *buildShadowRecord, stagings []shadowStaging, stage map[string]bool) {
	entries := map[int64]dispatchJournalEntry{}
	for _, e := range r.Journal {
		entries[e.ID] = e
	}
	until := r.ReadAt.UTC().Format(time.RFC3339)
	for _, s := range stagings {
		for _, m := range s.Members {
			runs, read := r.Checks[m.Head]
			switch {
			case r.ChecksErrors[m.Head] != "":
				out.unread("GitHub's %s check runs at #%d's head %s were not read: %s", checknames.MergeBotCheck, m.Number, m.Head, r.ChecksErrors[m.Head])
				continue
			case !read || runs == nil:
				out.unread("GitHub's %s check runs at #%d's head %s were not read", checknames.MergeBotCheck, m.Number, m.Head)
				continue
			}
			for _, run := range runs {
				if run.Name != checknames.MergeBotCheck || run.HeadSHA != m.Head || run.StartedAt.Before(s.StartedAt) || !run.StartedAt.Before(r.ReadAt) {
					continue
				}
				external := ""
				if run.ExternalID != nil {
					external = *run.ExternalID
				}
				if number, sweep := strings.CutPrefix(external, "merge-bot-sweep-"); sweep && number == strconv.Itoa(m.Number) {
					continue
				}
				post := fmt.Sprintf("GitHub holds %s check run %d of App %d at #%d's head %s, a member of stage group %s, started at %s, before %s",
					checknames.MergeBotCheck, run.ID, run.App.ID, m.Number, m.Head, s.ID, run.StartedAt.UTC().Format(time.RFC3339), until)
				entry, merge := strings.CutPrefix(external, "merge-bot-merge-")
				id, err := strconv.ParseInt(entry, 10, 64)
				if !merge || err != nil || strconv.FormatInt(id, 10) != entry {
					out.fail("%s, and its external ID %q names no merge journal entry of another group and no sweep of #%d", post, external, m.Number)
					continue
				}
				e, held := entries[id]
				switch {
				case !held:
					out.unread("GitHub's %s check run %d at #%d's head %s is the post of merge journal entry %d, which the journal read does not hold, so it cannot be told from a post for stage group %s",
						checknames.MergeBotCheck, run.ID, m.Number, m.Head, id, s.ID)
				case stage[e.Staging]:
					out.fail("%s: it is the post of merge journal entry %d, for stage group %s", post, id, e.Staging)
				}
			}
		}
	}
}

func shadowRefPrefix(recorded string, stagings []shadowStaging) (string, error) {
	if recorded != "" {
		if !validStagingPrefix(recorded) {
			return "", fmt.Errorf("the recorded test-branch prefix %q is no branch prefix that ends in /", recorded)
		}
		return recorded, nil
	}
	prefixes := map[string]bool{}
	for _, s := range stagings {
		for _, p := range s.Pushes {
			if p.Build == nil {
				continue
			}
			prefix, found := strings.CutSuffix(strings.TrimPrefix(p.Ref, "refs/heads/"), s.ID+"/"+strconv.Itoa(p.N))
			if !found || !validStagingPrefix(prefix) {
				return "", fmt.Errorf("push %d of stage group %s names ref %q, which is no test branch <prefix>%s/%d, so the test-branch prefix is unread", p.N, s.ID, p.Ref, s.ID, p.N)
			}
			prefixes[prefix] = true
		}
	}
	if len(prefixes) != 1 {
		return "", fmt.Errorf("the build-service pushes name %d test-branch prefixes (%s), not one, so the prefix is unread",
			len(prefixes), strings.Join(slices.Sorted(maps.Keys(prefixes)), ", "))
	}
	return slices.Sorted(maps.Keys(prefixes))[0], nil
}

func checkWindowActions(out *result, prefix string, runs []shadowWindowRun, judged map[int64]bool) {
	if runs == nil {
		out.unread("GitHub Actions runs created from the earlier staging start to the read were not read")
		return
	}
	for _, run := range runs {
		if run.HeadBranch == nil || judged[run.ID] {
			continue
		}
		branch := strings.TrimPrefix(*run.HeadBranch, "refs/heads/")
		if strings.HasPrefix(branch, prefix) {
			out.fail("GitHub Actions run %d (%s) ran on %s, a ref of the build-service tester", run.ID, run.Path, branch)
		}
	}
}

func countOf(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

func joinedOrNone(labels []string) string {
	if len(labels) == 0 {
		return "none"
	}
	return strings.Join(labels, ", ")
}

func shadowVerdict(out *result, s shadowStaging) string {
	switch {
	case s.EndedAt == nil || s.Verdict == "":
		out.unread("staging %s has not ended; the bot's verdict is not recorded", s.ID)
	case s.Verdict == string(mergebot.StagingPassed) || s.Verdict == string(mergebot.StagingLands):
		return "passed"
	case s.Verdict == string(mergebot.StagingLeaves) || s.Verdict == string(mergebot.StagingSplits):
		return "failed"
	default:
		out.fail("staging %s ended with verdict %s, which gives its group no pass or fail verdict", s.ID, s.Verdict)
	}
	return ""
}

func checkShadowMembers(out *result, s shadowStaging) {
	in := map[int]int{}
	for _, m := range s.Members {
		in[m.Number]++
	}
	for _, number := range slices.Sorted(maps.Keys(in)) {
		if in[number] > 1 {
			out.fail("staging %s holds #%d %d times; a group holds each pull request once", s.ID, number, in[number])
		}
	}
}

func checkShadowSize(out *result, s shadowStaging, g *shadowGroup) {
	in := map[int]int{}
	for _, m := range s.Members {
		in[m.Number]++
	}
	n := len(in)
	if g.Size == nil {
		out.unread("group %s of staging %s records no size", g.ID, s.ID)
		return
	}
	size := *g.Size
	switch {
	case n > size:
		out.fail("group %s holds %s, more than its size %d", g.ID, shadowMembers(n), size)
		return
	case n == size:
		out.summary = append(out.summary, fmt.Sprintf("group %s holds %d of size %d", g.ID, n, size))
		return
	}
	var ready []int
	for _, l := range g.LeftOut {
		if l.Reason == "beyond_size" {
			ready = append(ready, l.Number)
		}
	}
	for _, m := range g.Members {
		if in[m.Number] == 0 {
			ready = append(ready, m.Number)
		}
	}
	slices.Sort(ready)
	ready = slices.Compact(ready)
	switch len(ready) {
	case 0:
		out.summary = append(out.summary, fmt.Sprintf("group %s holds %s, every ready pull request, below its size %d", g.ID, shadowMembers(n), size))
	case 1:
		out.fail("group %s holds %s, fewer than its size %d, while %s was ready", g.ID, shadowMembers(n), size, listed(ready))
	default:
		out.fail("group %s holds %s, fewer than its size %d, while %s were ready", g.ID, shadowMembers(n), size, listed(ready))
	}
}

func shadowMembers(n int) string {
	if n == 1 {
		return "1 member"
	}
	return strconv.Itoa(n) + " members"
}
