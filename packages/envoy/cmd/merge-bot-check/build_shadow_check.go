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

// checkBuildShadow judges the rehearsal's record: the two stagings, read once each, then the rules
// of the help text in turn.
func checkBuildShadow(r *buildShadowRecord, _ options) result {
	var out result
	if !repoName.MatchString(r.Repo) || !stagingCommit(r.Group) || !stagingCommit(r.Planted) || r.Group == r.Planted || r.ReadAt.IsZero() {
		out.unread("the record names no repository, two staging commits or a time of the read")
		return out
	}
	if r.Stagings == nil {
		out.unread("the record holds no read of the bot's stagings")
		return out
	}
	for _, c := range []struct{ flag, commit string }{{"--group", r.Group}, {"--planted", r.Planted}} {
		at := r.stagingsAt(c.commit)
		switch len(at) {
		case 0:
			from, through := "", ""
			if n := len(r.StagingDays); n > 0 {
				from, through = r.StagingDays[n-1], r.StagingDays[0]
			}
			out.unread("Dispatch lists no staging at the %s commit %s on any day from %s through %s", c.flag, c.commit, from, through)
		case 1:
		default:
			ids := make([]string, len(at))
			for i, s := range at {
				ids[i] = s.ID
			}
			slices.Sort(ids)
			out.unread("Dispatch lists %d stagings at the %s commit %s (%s), not one", len(at), c.flag, c.commit, strings.Join(ids, ", "))
		}
	}
	if len(out.unknown) > 0 {
		return out
	}
	if r.Groups == nil {
		out.unread("Dispatch's groups were not read")
	}
	if r.Journal == nil {
		out.unread("the bot's merge journal was not read")
	}
	if len(out.unknown) > 0 {
		return out
	}
	trainRead := len(r.Train) > 0
	if !trainRead {
		out.unread("no train run was read")
	}
	commentsRead := false
	switch {
	case r.CommentsError != "":
		out.unread("the comments of %s were not read: %s", r.Issue, r.CommentsError)
	case r.Comments == nil:
		out.unread("the comments of %s were not read", r.Issue)
	default:
		commentsRead = true
	}
	group, planted := r.stagingsAt(r.Group)[0], r.stagingsAt(r.Planted)[0]
	// Rule 1: the build service tested each staging, and Dispatch's groups give its group stage
	// mode. A staging another tester tested is judged by this rule alone.
	var build []shadowStaging
	groupOf := map[string]*shadowGroup{}
	for _, s := range []shadowStaging{group, planted} {
		if s.Tester != "build" {
			out.fail("staging %s was tested by %s, not the build service", s.ID, cmp.Or(s.Tester, "no named tester"))
			continue
		}
		build = append(build, s)
		i := slices.IndexFunc(r.Groups, func(g shadowGroup) bool { return g.ID == s.GroupID })
		days := shadowGroupDays(s)
		switch {
		case i < 0:
			out.unread("Dispatch's groups of %s and %s hold no group %s of staging %s", days[0], days[1], s.GroupID, s.ID)
			continue
		case r.Groups[i].Mode == "":
			out.unread("group %s of staging %s records no mode", s.GroupID, s.ID)
		case r.Groups[i].Mode != "stage":
			out.fail("group %s of staging %s was admitted in %s mode, not stage", s.GroupID, s.ID, r.Groups[i].Mode)
		}
		groupOf[s.ID] = &r.Groups[i]
	}
	// Rule 2.
	stage := map[string]bool{}
	for _, s := range build {
		stage[s.ID] = true
	}
	checkShadowJournal(&out, r.Journal, stage)
	checkShadowPosts(&out, r, build, stage)
	checkShadowRuns(&out, r, build)
	// Rules 3 to 5, and the rules of each staging.
	said := map[string]bool{}
	for _, s := range build {
		base := readShadowBase(&out, r, s, said)
		a := analyzeShadowStaging(&out, r, s, base)
		switch s.ID {
		case group.ID:
			if g := groupOf[s.ID]; g != nil {
				checkShadowSize(&out, s, g)
			}
			if trainRead {
				checkShadowTrain(&out, r, a, base)
			}
		case planted.ID:
			checkShadowPlanted(&out, r, a, commentsRead)
		}
	}
	return out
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

// checkShadowPosts reads the merge-bot check runs at each member's head that started from its
// staging's start to the read. The bot names in a run's external ID the merge journal entry it
// posted the run for (merge-bot-merge-<entry>), or the pull request of a sweep
// (merge-bot-sweep-<number>). A post for another group's entry, or a sweep of the member, is no post
// for the stage-mode group.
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

// shadowRefPrefix is the test-branch prefix of the build service: the recorded one, or else the one
// that the build-service push refs of the stagings share.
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

func checkShadowRuns(out *result, r *buildShadowRecord, stagings []shadowStaging) {
	prefix, err := shadowRefPrefix(r.RefPrefix, stagings)
	switch {
	case err != nil:
		out.unread("%v", err)
	case r.RefPrefix == "":
		out.summary = append(out.summary, fmt.Sprintf("the test-branch prefix %s comes from the push refs", prefix))
	}
	reads, repeated := uniqueBy("pushes", r.Pushes, func(g shadowPushRead) string { return fmt.Sprintf("%s/%d", g.Staging, g.Push) })
	caches := map[string]bool{}
	judged := map[int64]bool{}
	for _, s := range stagings {
		for _, p := range s.Pushes {
			if p.Build == nil {
				continue
			}
			run := fmt.Sprintf("%s/%d", s.ID, p.N)
			g, read := reads[run]
			switch {
			case len(repeated.about(run)) != 0:
				out.unread("the evidence of push %d of stage group %s is recorded more than once", p.N, s.ID)
			case read && g.ReadError != "":
				out.unread("run %s: %s", run, g.ReadError)
			case !read || g.Evidence == nil:
				out.unread("the evidence of push %d of stage group %s was not read", p.N, s.ID)
			default:
				if err == nil {
					checkActions(out, p.Ref, prefix, g.Actions)
					for _, a := range g.Actions {
						judged[a.ID] = true
					}
				}
				checkShadowPush(out, r, s, p, g, caches)
			}
		}
	}
	earliest := r.ReadAt
	for _, s := range stagings {
		if s.StartedAt.Before(earliest) {
			earliest = s.StartedAt
		}
	}
	window := fmt.Sprintf("GitHub's Actions runs created from %s to %s were not read", earliest.UTC().Format(time.RFC3339), r.ReadAt.UTC().Format(time.RFC3339))
	switch {
	case r.WindowActionsError != "":
		out.unread("%s: %s", window, r.WindowActionsError)
	case r.WindowActionsRuns == nil:
		out.unread("%s", window)
	case err == nil:
		checkWindowActions(out, prefix, r.WindowActionsRuns, judged)
	}
	if len(caches) > 1 {
		endpoints := slices.Sorted(maps.Keys(caches))
		for i, endpoint := range endpoints {
			endpoints[i] = strconv.Quote(endpoint)
		}
		out.fail("the parts name %d remote caches, %s, not one shared cache", len(endpoints), strings.Join(endpoints, " and "))
	}
}

// checkWindowActions judges every GitHub Actions run created from the earlier start to the read on
// a branch under the test-branch prefix, whether or not a staging holds that branch. A run the
// read of a push's ref already judged is not judged twice.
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

// underRun reports the lines of a check that does not name the run as lines of that run.
func underRun(out *result, what string, sub result) {
	for _, failure := range sub.failures {
		out.fail("%s: %s", what, failure)
	}
	for _, unknown := range sub.unknown {
		out.unread("%s: %s", what, unknown)
	}
	out.summary = append(out.summary, sub.summary...)
}

// checkShadowPush holds a push to its Job creates and, with an accepted result, to the staging
// commit on its base, the shared cache, and a report of each test target it owed: each test of
// //... for a first run, each named test for a second run. Only a run that names no target owes
// the coverage of //....
func checkShadowPush(out *result, r *buildShadowRecord, s shadowStaging, p buildPush, g shadowPushRead, caches map[string]bool) {
	run := fmt.Sprintf("%s/%d", s.ID, p.N)
	what := "run " + run
	if len(p.Build.Jobs) > 0 {
		checkJobsCreated(out, what, r.Principal, p.Build, g.Evidence.Audit)
	}
	if !acceptedResult(p) {
		return
	}
	var sub result
	defer func() { underRun(out, what, sub) }()
	if !checkBuildRunIdentity(&sub, r.Repo, run, &s.buildStaging, &p) {
		return
	}
	checkPartJobs(out, what, p.Build, g.Evidence.Parts)
	checkTested(&sub, &buildRunRecord{Staging: &s.buildStaging, Group: g.Evidence, BaseFiles: g.BaseFiles})
	queried := checkQueryList(&sub, g.QueryRun, g.Query, s.SHA, "no list of //... at its commit was given (--query-dir)")
	if queried && len(p.Named) == 0 {
		checkCoverage(out, what, g.Query, attempted(g.Evidence.Parts))
	}
	checkRunEnd(out, what, p.Build, g.Evidence.Parts)
	for _, part := range g.Evidence.Parts {
		if part.BEP == nil || !part.BEP.Complete {
			continue
		}
		endpoint := part.BEP.Options["remote_cache"]
		if endpoint == "" {
			out.fail("%s: part %s's Bazel command names no remote cache, so it did not use the shared cache", what, part.Job)
			continue
		}
		caches[endpoint] = true
	}
	if !queried {
		return
	}
	tests := queryTests(g.Query)
	if len(p.Named) > 0 {
		tests = slices.DeleteFunc(tests, func(t queryTarget) bool { return !slices.Contains(p.Named, t.Label) })
	}
	if len(tests) == 0 {
		sub.unread("the list of //... at the staging commit holds no test target the run owed")
		return
	}
	for _, part := range g.Evidence.Parts {
		if part.BEP == nil || !part.BEP.Complete || part.TestXML == nil && len(part.BEP.Tests) > 0 {
			sub.unread("part %s's BEP and test.xml files were not read whole", part.Job)
			return
		}
	}
	// A batch of another push of the staging is that push's; any other batch at the commit is a fault.
	batches := slices.DeleteFunc(slices.Clone(g.Batches), func(b targetReportBatch) bool { return b.Run != run && strings.HasPrefix(b.Run, s.ID+"/") })
	checkTargetBatches(&sub, run, &s.buildStaging, tests, g.Evidence.Parts, batches)
	checkReportsHaveResults(&sub, run, tests, batches)
}

// checkReportsHaveResults holds a run, passed or failed, to a result of each test target for each
// member: a report with no result and no failure that kept the target from running gives no
// result, even when it says the target's output is missing. In a failed run, a target that a
// failure kept from running names that failure, so only a target with neither is a fault.
func checkReportsHaveResults(out *result, run string, tests []queryTarget, batches []targetReportBatch) {
	i := slices.IndexFunc(batches, func(b targetReportBatch) bool { return b.Run == run })
	if i < 0 {
		return
	}
	for _, target := range tests {
		for _, report := range batches[i].Reports {
			if report.Target != target.Label || report.Result != "" || report.Failure != "" {
				continue
			}
			missing := ""
			if report.MissingOutput {
				missing = ", and its output is missing"
			}
			for _, m := range report.Members {
				out.fail("%s has no result for #%d at %s: its report holds no result%s", target.Label, m.Number, m.Head, missing)
			}
		}
	}
}

// attempted returns the parts with each target that Bazel tried and failed, or kept from running,
// counted as built and tested: the part covered it, and its failure is the run's finding.
func attempted(parts []buildPartRead) []buildPartRead {
	out := slices.Clone(parts)
	for i, part := range parts {
		if part.BEP == nil || len(part.BEP.Failed) == 0 {
			continue
		}
		bep := *part.BEP
		bep.Built, bep.Tests = slices.Clone(bep.Built), maps.Clone(bep.Tests)
		for label := range part.BEP.Failed {
			bep.Built = append(bep.Built, label)
			if bep.Tests[label].Status == "" {
				bep.Tests[label] = bepTest{Status: "FAILED_TO_BUILD"}
			}
		}
		out[i].BEP = &bep
	}
	return out
}

// shadowBase is what the check reads at a staging's base, as the bot reads it: the failed-targets
// entries of the one accepted run of main there, by label, and the status its BEPs give each
// label. With no such run, or two or more, it holds none. known is false when the runs of main at
// the base, or that one run, were not read, or when the run has no readable part, a part Job with
// no read result, or a part that tested another commit.
type shadowBase struct {
	commit  string
	runs    int
	known   bool
	entries map[string][]shadowFailedTarget
	status  map[string]string
}

// baseCommitGap says what of the runs of main at a base was not read: the base commit's date, or
// the stagings that ended on a day from that date's through the read's. read is false when any
// of them was not read; gap is empty when the record holds no read of the base at all.
func (r *buildShadowRecord) baseCommitGap(base string) (gap string, read bool) {
	i := slices.IndexFunc(r.BaseCommits, func(c shadowBaseCommitRead) bool { return c.Commit == base })
	switch {
	case i < 0:
		return "", false
	case r.BaseCommits[i].ReadError != "":
		return r.BaseCommits[i].ReadError, false
	case r.BaseCommits[i].CommittedAt == nil:
		return "the record holds no committer date of the base commit", false
	}
	c := r.BaseCommits[i]
	for d := utcDay(*c.CommittedAt); !d.After(utcDay(r.ReadAt)); d = d.AddDate(0, 0, 1) {
		if day := d.Format(time.DateOnly); !slices.Contains(c.Days, day) {
			return "the stagings that ended on " + day + " were not read", false
		}
	}
	return "", true
}

// readShadowBase reads a staging's base from the record, saying an unread run once for each commit.
func readShadowBase(out *result, r *buildShadowRecord, s shadowStaging, said map[string]bool) shadowBase {
	mains := acceptedMainRuns(r.MainRuns, s.BaseSHA)
	b := shadowBase{commit: s.BaseSHA, runs: len(mains), known: true, entries: map[string][]shadowFailedTarget{}, status: map[string]string{}}
	if gap, read := r.baseCommitGap(s.BaseSHA); !read {
		b.known = false
		switch {
		case said[s.BaseSHA]:
		case gap == "":
			out.unread("the runs of main at the base %s were not read", s.BaseSHA)
		default:
			out.unread("the runs of main at the base %s were not read: %s", s.BaseSHA, gap)
		}
		said[s.BaseSHA] = true
		return b
	}
	switch {
	case b.runs == 0:
		out.summary = append(out.summary, fmt.Sprintf("staging %s: Dispatch lists no accepted run of main at the base %s, so, like the bot, the check reads no failure records at the base", s.ID, s.BaseSHA))
		return b
	case b.runs > 1:
		out.summary = append(out.summary, fmt.Sprintf("staging %s: Dispatch lists %d accepted runs of main at the base %s; like the bot, which takes exactly one, the check reads no failure records at the base", s.ID, b.runs, s.BaseSHA))
		return b
	}
	i := slices.IndexFunc(r.BaseRuns, func(read shadowBaseRead) bool { return read.Commit == s.BaseSHA })
	if i < 0 || r.BaseRuns[i].ReadError != "" {
		b.known = false
		if !said[s.BaseSHA] {
			if i < 0 {
				out.unread("the run of main at %s was not read", s.BaseSHA)
			} else {
				out.unread("the run of main at %s was not read: %s", s.BaseSHA, r.BaseRuns[i].ReadError)
			}
		}
		said[s.BaseSHA] = true
		return b
	}
	// The one accepted run gives the base's records only where each of its parts was read and tested
	// the base; otherwise the base's records are unknown, not empty.
	run := r.BaseRuns[i]
	gap := ""
	if len(run.Parts) == 0 {
		gap = fmt.Sprintf("main's run at base %s has no readable part, so the base's failure records are unknown", s.BaseSHA)
	}
	readParts := map[string]bool{}
	for _, part := range run.Parts {
		readParts[part.Job] = true
	}
	for _, job := range mains[0].Build.Jobs {
		if gap != "" || job.Role != "part" || readParts[job.Name] {
			continue
		}
		if job.End != "" && job.End != "complete" {
			gap = fmt.Sprintf("main's run at base %s: part %s ended %s with no result, so the base's failure records are unknown", s.BaseSHA, job.Name, job.End)
		} else {
			gap = fmt.Sprintf("main's run at base %s: part %s has no result, so the base's failure records are unknown", s.BaseSHA, job.Name)
		}
	}
	for _, part := range run.Parts {
		if gap != "" {
			break
		}
		if part.BEP == nil || part.BEP.Commit != s.BaseSHA {
			tested := "no commit"
			if part.BEP != nil {
				tested = cmp.Or(part.BEP.Commit, tested)
			}
			gap = fmt.Sprintf("main's run at base %s: part %s tested %s, so the base's failure records are unknown", s.BaseSHA, part.Job, tested)
			break
		}
	}
	if gap != "" {
		b.known = false
		if !said[s.BaseSHA] {
			out.unread("%s", gap)
		}
		said[s.BaseSHA] = true
		return b
	}
	if !said["statuses "+s.BaseSHA] {
		checkFailedTargetStatuses(out, "main's run at the base "+s.BaseSHA, run.Parts, run.FailedTargets)
	}
	said["statuses "+s.BaseSHA] = true
	b.entries, b.status = failedTargetsByLabel(run.FailedTargets), runStatuses(run.Parts)
	return b
}

// checkFailedTargetStatuses holds each entry of a part's failed-targets.json to the status that
// its part's BEP gives the label. The check compares failures by the BEP's status, so a
// disagreement is unread evidence and changes no comparison.
func checkFailedTargetStatuses(out *result, run string, parts []buildPartRead, files map[string][]shadowFailedTarget) {
	for _, part := range parts {
		for _, e := range files[part.Job] {
			if status := bepStatus(part.BEP, e.Label); status != e.Status {
				out.unread("%s: part %s's %s gives %s status %s, but its BEP gives %s", run, part.Job, mergebot.FailedTargetsName, e.Label, e.Status, cmp.Or(status, "no status"))
			}
		}
	}
}

// failedTargetsByLabel gives the entries of failed-targets.json files, by label, in the order of
// their parts' Jobs.
func failedTargetsByLabel(files map[string][]shadowFailedTarget) map[string][]shadowFailedTarget {
	entries := map[string][]shadowFailedTarget{}
	for _, job := range slices.Sorted(maps.Keys(files)) {
		for _, e := range files[job] {
			entries[e.Label] = append(entries[e.Label], e)
		}
	}
	return entries
}

// matches reports whether a failure matches the base as the bot compares them: the label FAILED in
// the base's BEPs, each entry of the label at the base is FAILED with the same failure records,
// the failure's BEP status is FAILED with records, and each of its records is among the base's.
func (b shadowBase) matches(label, status string, records []string) bool {
	base := b.entries[label]
	if len(base) == 0 || b.status[label] != "FAILED" || status != "FAILED" || len(records) == 0 {
		return false
	}
	for _, e := range base {
		if e.Status != "FAILED" || !shadowSubMultiset(e.Records, base[0].Records) || !shadowSubMultiset(base[0].Records, e.Records) {
			return false
		}
	}
	return shadowSubMultiset(records, base[0].Records)
}

// shadowSubMultiset reports whether each record of a is in b, as many times as a holds it.
func shadowSubMultiset(a, b []string) bool {
	left := map[string]int{}
	for _, record := range b {
		left[record]++
	}
	for _, record := range a {
		if left[record] == 0 {
			return false
		}
		left[record]--
	}
	return true
}

// bepStatus is a label's status in a BEP: its test status, or FAILED_TO_BUILD for a target Bazel
// did not build.
func bepStatus(bep *bepRead, label string) string {
	if bep == nil {
		return ""
	}
	if status := bep.Tests[label].Status; status != "" {
		return status
	}
	if _, failed := bep.Failed[label]; failed {
		return "FAILED_TO_BUILD"
	}
	return ""
}

// runStatuses gives the status of each label the parts' BEPs give one.
func runStatuses(parts []buildPartRead) map[string]string {
	statuses := map[string]string{}
	for _, part := range parts {
		if part.BEP == nil {
			continue
		}
		for label := range part.BEP.Tests {
			if status := bepStatus(part.BEP, label); status != "" {
				statuses[label] = status
			}
		}
		for label := range part.BEP.Failed {
			statuses[label] = bepStatus(part.BEP, label)
		}
	}
	return statuses
}

// botFailedLabels are the labels a run of the bot failed, as the bot reads its parts: in a part
// that exited 1 or 3, each label whose status is not PASSED, FLAKY too, and each target Bazel did
// not build. A part that exited 0 beside such a label is no result to the bot: contradiction names it.
func botFailedLabels(parts []buildPartRead) (labels []string, contradiction string) {
	failed := map[string]bool{}
	for _, part := range parts {
		if part.BEP == nil || part.Exit == nil {
			continue
		}
		var notPassed []string
		for label := range part.BEP.Tests {
			if status := bepStatus(part.BEP, label); status != "" && status != "PASSED" {
				notPassed = append(notPassed, label)
			}
		}
		notPassed = append(notPassed, slices.Collect(maps.Keys(part.BEP.Failed))...)
		slices.Sort(notPassed)
		notPassed = slices.Compact(notPassed)
		switch *part.Exit {
		case 1, 3:
			for _, label := range notPassed {
				failed[label] = true
			}
		case 0:
			if len(notPassed) > 0 && contradiction == "" {
				contradiction = fmt.Sprintf("part %s exited 0, but its BEP gives %s status %s", part.Job, notPassed[0], bepStatus(part.BEP, notPassed[0]))
			}
		default:
			for _, label := range bepFailedLabels(part.BEP) {
				failed[label] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(failed)), contradiction
}

// shadowAnalysis is what rules 3 to 5 read of a staging: the bot's verdict ("" when unread or
// when the staging has no result), the first run's statuses and base matches, the counted second
// run's statuses, and the failed tests left after the second run.
type shadowAnalysis struct {
	s            shadowStaging
	verdict      string
	firstFailed  []string
	firstStatus  map[string]string
	firstMatch   map[string]bool
	secondStatus map[string]string
	left         []string
	leftKnown    bool
}

func joinedOrNone(labels []string) string {
	if len(labels) == 0 {
		return "none"
	}
	return strings.Join(labels, ", ")
}

// analyzeShadowStaging applies rules 3 to 5 to a staging: the bot's verdict, the first run, its
// target set and the second run. A rule whose evidence was not read gives way, and the others run.
func analyzeShadowStaging(out *result, r *buildShadowRecord, s shadowStaging, base shadowBase) *shadowAnalysis {
	a := &shadowAnalysis{s: s, firstStatus: map[string]string{}, firstMatch: map[string]bool{}}
	reads := map[int]shadowPushRead{}
	for _, read := range r.Pushes {
		if read.Staging == s.ID {
			reads[read.Push] = read
		}
	}
	var pushes, accepted, named, unnamed, seconds []buildPush
	for _, p := range s.Pushes {
		if p.Build != nil {
			pushes = append(pushes, p)
		}
	}
	slices.SortFunc(pushes, func(x, y buildPush) int { return cmp.Compare(x.N, y.N) })
	for _, p := range pushes {
		switch {
		case len(p.Named) > 0:
			named = append(named, p)
		case p.Reason == "second_run":
			unnamed = append(unnamed, p)
		}
		if acceptedResult(p) {
			accepted = append(accepted, p)
			if len(p.Named) > 0 {
				seconds = append(seconds, p)
			}
		}
	}
	// Rule 5: the bot's verdict is the staging's.
	switch {
	case len(accepted) == 0 && s.EndedAt != nil:
		out.fail("staging %s ended with no result", s.ID)
		return a
	case s.EndedAt == nil || s.Verdict == "":
		out.unread("staging %s has not ended; the bot's verdict is not recorded", s.ID)
	case s.Verdict == string(mergebot.StagingPassed) || s.Verdict == string(mergebot.StagingLands):
		a.verdict = "passed"
	case s.Verdict == string(mergebot.StagingLeaves) || s.Verdict == string(mergebot.StagingSplits):
		a.verdict = "failed"
	default:
		out.unread("staging %s ended with verdict %s, which is neither a pass nor a failure of its group", s.ID, s.Verdict)
	}
	if len(accepted) == 0 {
		return a
	}
	if a.verdict != "" {
		last := accepted[len(accepted)-1]
		out.summary = append(out.summary, fmt.Sprintf("staging %s: the bot gave %s (outcome %s, verdict %s)", s.ID, a.verdict, last.Build.Result.Outcome, s.Verdict))
	}
	// The failed labels of each accepted run whose evidence was read and gives a result. Rule 2
	// says a run whose evidence was not read.
	failed, known := map[int][]string{}, map[int]bool{}
	for _, p := range accepted {
		read, ok := reads[p.N]
		if !ok || read.Evidence == nil || read.ReadError != "" {
			continue
		}
		labels, contradiction := botFailedLabels(read.Evidence.Parts)
		if contradiction != "" {
			out.unread("run %s/%d: %s, so the run has no result", s.ID, p.N, contradiction)
			continue
		}
		failed[p.N], known[p.N] = labels, true
	}
	fi := slices.IndexFunc(accepted, func(p buildPush) bool { return len(p.Named) == 0 && p.Reason != "second_run" })
	if fi < 0 {
		out.unread("staging %s: no push that names no target has an accepted result, so its first run is unread", s.ID)
		return a
	}
	first := accepted[fi]
	// Rule 4: a second run names each target once, and every push of it names the same targets.
	twice := map[string]bool{}
	for _, p := range named {
		counts := map[string]int{}
		for _, label := range p.Named {
			counts[label]++
		}
		for _, label := range slices.Sorted(maps.Keys(counts)) {
			switch n := counts[label]; {
			case n < 2 || twice[label]:
			case n == 2:
				out.fail("staging %s: the second run names %s twice", s.ID, label)
			default:
				out.fail("staging %s: the second run names %s %d times", s.ID, label, n)
			}
			twice[label] = twice[label] || counts[label] > 1
		}
	}
	sortedNamed := func(p buildPush) []string { return slices.Compact(slices.Sorted(slices.Values(p.Named))) }
	for _, p := range named[min(1, len(named)):] {
		if !slices.Equal(sortedNamed(p), sortedNamed(named[0])) || p.NamedOf != named[0].NamedOf {
			out.fail("staging %s: push %d names %s of push %d, but push %d names %s of push %d", s.ID, p.N, strings.Join(sortedNamed(p), ", "), p.NamedOf,
				named[0].N, strings.Join(sortedNamed(named[0]), ", "), named[0].NamedOf)
		}
	}
	if len(seconds) > 1 {
		ns := make([]string, len(seconds))
		for i, p := range seconds {
			ns[i] = strconv.Itoa(p.N)
		}
		out.fail("staging %s has %d second runs with results, pushes %s and %s; the bot runs the failed tests once more", s.ID, len(seconds),
			strings.Join(ns[:len(ns)-1], ", "), ns[len(ns)-1])
	}
	var counted *buildPush
	if len(seconds) > 0 {
		counted = &seconds[len(seconds)-1]
	}
	ref := counted
	if ref == nil && len(named) > 0 {
		ref = &named[0]
	}
	if ref != nil && ref.NamedOf != first.N {
		out.fail("staging %s: the second run names push %d as its first run, not push %d", s.ID, ref.NamedOf, first.N)
	}
	// Rule 3: the first run's failed tests, less those that match the base, form the target set.
	setKnown := base.known && known[first.N]
	var set []string
	if known[first.N] {
		firstRead := reads[first.N]
		a.firstFailed = failed[first.N]
		a.firstStatus = runStatuses(firstRead.Evidence.Parts)
		for _, part := range firstRead.Evidence.Parts {
			if _, listed := firstRead.FailedTargets[part.Job]; partFailed(part) && !listed {
				out.unread("run %s/%d: part %s failed, and its %s was not read, so the second run's target set is unread", s.ID, first.N, part.Job, mergebot.FailedTargetsName)
				setKnown = false
			}
		}
		checkFailedTargetStatuses(out, fmt.Sprintf("run %s/%d", s.ID, first.N), firstRead.Evidence.Parts, firstRead.FailedTargets)
		entries := failedTargetsByLabel(firstRead.FailedTargets)
		for _, label := range a.firstFailed {
			e := entries[label]
			a.firstMatch[label] = len(e) > 0 && base.matches(label, a.firstStatus[label], e[0].Records)
			if !a.firstMatch[label] {
				set = append(set, label)
			}
		}
	}
	// Rule 4: the second run runs exactly the target set.
	if setKnown {
		switch {
		case len(named) == 0 && len(set) > 0:
			out.fail("the first run of staging %s failed with target set %s and has no second run", s.ID, strings.Join(set, ", "))
		case len(named) > 0 && len(set) == 0:
			out.fail("staging %s: push %d is a second run, but the first run left an empty target set", s.ID, named[0].N)
		case len(named) > 0:
			names := sortedNamed(*ref)
			for _, label := range set {
				if slices.Contains(names, label) {
					continue
				}
				switch {
				case a.firstStatus[label] != "FAILED" || base.runs > 1:
					out.fail("staging %s: the second run omits %s of its set", s.ID, label)
				case len(base.entries[label]) > 0:
					out.fail("staging %s: the set omits %s, a new failure in a target that already failed at the base %s", s.ID, label, base.commit)
				default:
					out.fail("staging %s: the set omits %s, which has no matching failure record at the base %s", s.ID, label, base.commit)
				}
			}
			for _, label := range names {
				if !slices.Contains(set, label) {
					out.fail("staging %s: the second run runs %s outside its set", s.ID, label)
				}
			}
			if slices.Equal(names, set) {
				out.summary = append(out.summary, fmt.Sprintf("staging %s: the second run runs exactly its target set %s", s.ID, strings.Join(set, ", ")))
			}
		}
	}
	// A push with reason second_run that names no target is a second run of an empty set.
	for _, p := range unnamed {
		if setKnown && len(set) == 0 {
			out.fail("staging %s: push %d is a second run, but the first run left an empty target set", s.ID, p.N)
		} else {
			out.unread("staging %s: push %d has reason second_run, but names no target", s.ID, p.N)
		}
	}
	switch {
	case len(named) == 0:
		a.leftKnown = true
	case counted == nil:
		out.unread("staging %s: no push of the second run has an accepted result, so its tests are unread", s.ID)
	case !known[counted.N]:
		// Rule 2, or the run's own result, already says the run is unread.
	default:
		a.secondStatus = runStatuses(reads[counted.N].Evidence.Parts)
		for _, label := range slices.Sorted(maps.Keys(a.secondStatus)) {
			if !slices.Contains(counted.Named, label) {
				out.fail("staging %s: the second run tested %s outside its set", s.ID, label)
			}
		}
		for _, label := range sortedNamed(*counted) {
			if a.secondStatus[label] == "" {
				out.fail("staging %s: the second run has no result of %s of its set", s.ID, label)
			}
		}
		a.left, a.leftKnown = failed[counted.N], true
	}
	return a
}

// checkShadowSize holds the --group staging to its group's size: as many members, or fewer when
// every ready pull request is in it.
func checkShadowSize(out *result, s shadowStaging, g *shadowGroup) {
	n := len(s.Members)
	if g.Size == nil {
		out.unread("group %s of staging %s records no size", g.ID, s.ID)
		return
	}
	size := *g.Size
	switch {
	case n > size:
		out.fail("group %s holds %d members, more than its size %d", g.ID, n, size)
		return
	case n == size:
		out.summary = append(out.summary, fmt.Sprintf("group %s holds %d of size %d", g.ID, n, size))
		return
	}
	in := map[int]bool{}
	for _, m := range s.Members {
		in[m.Number] = true
	}
	var ready []int
	for _, l := range g.LeftOut {
		if l.Reason == "beyond_size" {
			ready = append(ready, l.Number)
		}
	}
	for _, m := range g.Members {
		if !in[m.Number] {
			ready = append(ready, m.Number)
		}
	}
	slices.Sort(ready)
	ready = slices.Compact(ready)
	switch len(ready) {
	case 0:
		out.summary = append(out.summary, fmt.Sprintf("group %s holds %d members, every ready pull request, below its size %d", g.ID, n, size))
	case 1:
		out.fail("group %s holds %d members, fewer than its size %d, while %s was ready", g.ID, n, size, listed(ready))
	default:
		out.fail("group %s holds %d members, fewer than its size %d, while %s were ready", g.ID, n, size, listed(ready))
	}
}

// checkShadowTrain compares the --group staging with the train's full run of its pull requests.
func checkShadowTrain(out *result, r *buildShadowRecord, a *shadowAnalysis, base shadowBase) {
	unread := false
	for _, part := range r.Train {
		if part.ReadError != "" {
			out.unread("train run %s was not read: %s", part.URL, part.ReadError)
			unread = true
		}
	}
	if unread {
		return
	}
	wrong := false
	for _, part := range r.Train {
		commits := []string{part.Commit}
		if part.BEP != nil && part.BEP.Commit != part.Commit {
			commits = append(commits, part.BEP.Commit)
		}
		for _, commit := range commits {
			if commit != a.s.SHA {
				out.fail("train run %s tested %s, not the staging commit %s", part.URL, commit, a.s.SHA)
				wrong = true
			}
		}
	}
	if wrong {
		return
	}
	if r.GroupQuery == nil {
		out.unread("the list of //... at the --group commit %s was not read (--query-dir)", a.s.SHA)
		return
	}
	tests := queryTests(r.GroupQuery)
	isTest := map[string]bool{}
	for _, t := range tests {
		isTest[t.Label] = true
	}
	for _, part := range r.Train {
		for _, label := range part.Labels {
			if !isTest[label] {
				out.fail("train part %s names %s, which is not a test of //... at the staging commit", part.URL, label)
			}
		}
	}
	// Each part's BEP gives a result for each test the part names, and for no other label.
	undeclared := false
	for _, part := range r.Train {
		if part.BEP == nil || !part.BEP.Complete {
			// The exit rules say such a part has no result.
			continue
		}
		results := map[string]bool{}
		for label := range part.BEP.Tests {
			if bepStatus(part.BEP, label) != "" {
				results[label] = true
			}
		}
		for label := range part.BEP.Failed {
			results[label] = true
		}
		for _, label := range slices.Sorted(maps.Keys(results)) {
			if !slices.Contains(part.Labels, label) {
				out.fail("train part %s has a result for %s, which it does not declare", part.URL, label)
				undeclared = true
			}
		}
		for _, label := range part.Labels {
			if isTest[label] && !results[label] {
				out.fail("train part %s has no result for its %s", part.URL, label)
				undeclared = true
			}
		}
	}
	if undeclared {
		return
	}
	// A part's exit and its BEP agree, or the part has no result.
	noResult := false
	for _, part := range r.Train {
		failed := bepFailedLabels(part.BEP)
		switch {
		case part.Exit == nil:
			out.unread("train part %s records no exit, so it has no result", part.URL)
		case part.BEP == nil || !part.BEP.Complete || *part.Exit != 0 && *part.Exit != 1 && *part.Exit != 3:
			out.unread("train part %s ended with exit %d and no result", part.URL, *part.Exit)
		case *part.Exit == 0 && len(failed) > 0:
			out.unread("train part %s exited 0, but its BEP gives %s status %s", part.URL, failed[0], bepStatus(part.BEP, failed[0]))
		case *part.Exit != 0 && len(failed) == 0:
			out.unread("train part %s exited %d, but its BEP gives no failed target", part.URL, *part.Exit)
		default:
			continue
		}
		noResult = true
	}
	if noResult {
		return
	}
	where := map[string][]string{}
	status := map[string]string{}
	for _, part := range r.Train {
		labels := map[string]bool{}
		for label := range part.BEP.Tests {
			labels[label] = true
		}
		for label := range part.BEP.Failed {
			labels[label] = true
		}
		for label := range labels {
			if s := bepStatus(part.BEP, label); s != "" {
				where[label] = append(where[label], part.URL)
				status[label] = s
			}
		}
	}
	duplicate := false
	for _, label := range slices.Sorted(maps.Keys(where)) {
		if len(where[label]) > 1 {
			out.unread("the train's full run has results of %s in %d parts", label, len(where[label]))
			duplicate = true
		}
	}
	if duplicate {
		return
	}
	for _, part := range r.Train {
		for _, filter := range part.BEP.SizeFilters {
			out.fail("the train's full run: part %s's Bazel command holds the size filter --test_size_filters=%s", part.URL, filter)
		}
	}
	for _, t := range tests {
		if len(where[t.Label]) == 0 {
			out.fail("the train's full run: no part tested %s, a test of //...", t.Label)
		}
	}
	// The failure records of each FAILED test, from its logs.
	var trainFailed []string
	records := map[string][]string{}
	missing := false
	for _, part := range r.Train {
		for _, label := range bepFailedLabels(part.BEP) {
			trainFailed = append(trainFailed, label)
			if status[label] != "FAILED" {
				continue
			}
			read, ok := part.Records[label]
			if !ok {
				out.unread("train part %s has no test.log of failed test %s", part.URL, label)
				missing = true
				continue
			}
			records[label] = read
		}
	}
	if missing || !base.known {
		return
	}
	slices.Sort(trainFailed)
	var newFailures []string
	trainMatch := map[string]bool{}
	for _, label := range trainFailed {
		if base.matches(label, status[label], records[label]) {
			trainMatch[label] = true
		} else {
			newFailures = append(newFailures, label)
		}
	}
	trainVerdict := "passed"
	if len(newFailures) > 0 {
		trainVerdict = "failed"
	}
	out.summary = append(out.summary, fmt.Sprintf("the train's full run gives %s: new failures %s", trainVerdict, joinedOrNone(newFailures)))
	rows := map[string]bool{}
	for _, labels := range [][]string{a.firstFailed, slices.Collect(maps.Keys(a.secondStatus)), trainFailed} {
		for _, label := range labels {
			rows[label] = true
		}
	}
	// The rows give statuses in lower case: an output that is not PASS names no PASS.
	or := func(s string) string { return cmp.Or(strings.ToLower(s), "not run") }
	for _, label := range slices.Sorted(maps.Keys(rows)) {
		match := "no"
		if a.firstMatch[label] || trainMatch[label] {
			match = "yes"
		}
		out.summary = append(out.summary, fmt.Sprintf("%s: first run %s, second run %s, train %s, base match %s", label, or(a.firstStatus[label]), or(a.secondStatus[label]), or(status[label]), match))
	}
	if a.verdict == "" {
		return
	}
	if a.verdict != trainVerdict {
		out.fail("the bot gave group %s %s, but the train's full run gives %s: new failures %s", a.s.ID, a.verdict, trainVerdict, joinedOrNone(newFailures))
		return
	}
	if !a.leftKnown {
		return
	}
	var differ []string
	if only := shadowLabelsLess(a.left, newFailures); len(only) > 0 {
		differ = append(differ, strings.Join(only, ", ")+" only after the second run")
	}
	if only := shadowLabelsLess(newFailures, a.left); len(only) > 0 {
		differ = append(differ, strings.Join(only, ", ")+" only in the train's full run")
	}
	if len(differ) > 0 {
		out.fail("the failed tests left after the second run of staging %s differ from the train's new failures: %s", a.s.ID, strings.Join(differ, "; "))
	}
}

// shadowLabelsLess are the labels of a that b does not hold.
func shadowLabelsLess(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(label string) bool { return slices.Contains(b, label) })
}

// checkShadowPlanted holds the bot to failing the planted group with one member of the staging,
// at its head, that left for its own failure and a test that failed in the second run, and a
// comment on the issue written before the start naming both.
func checkShadowPlanted(out *result, r *buildShadowRecord, a *shadowAnalysis, commentsRead bool) {
	s := a.s
	switch a.verdict {
	case "":
		return
	case "passed":
		out.fail("the bot passed the planted group %s", s.ID)
		return
	}
	var own []dispatchStagingLeft
	for _, l := range s.Left {
		if l.Reason == mergebot.LeftOwnFailure || l.Reason == mergebot.LeftFailedAlone {
			own = append(own, l)
		}
	}
	switch {
	case len(own) == 0:
		out.fail("the bot failed the planted group %s and named no member", s.ID)
		return
	case len(own) > 1:
		numbers := make([]int, len(own))
		for i, l := range own {
			numbers[i] = l.Number
		}
		slices.Sort(numbers)
		out.fail("the bot failed the planted group %s with members %s", s.ID, listed(numbers))
		return
	case own[0].Test == "":
		out.fail("the bot failed the planted group %s with #%d and named no failed test", s.ID, own[0].Number)
		return
	}
	m := own[0]
	if !slices.ContainsFunc(s.Members, func(member goalMember) bool { return member.Number == m.Number && member.Head == m.Head }) {
		out.fail("the bot failed the planted group %s with #%d at %s, which is not a member of the staging", s.ID, m.Number, m.Head)
		return
	}
	if a.leftKnown && !slices.Contains(a.left, m.Test) {
		out.fail("the bot named %s, which did not fail in the second run of the planted group %s", m.Test, s.ID)
		return
	}
	if !commentsRead {
		return
	}
	start := s.StartedAt.UTC().Format(time.RFC3339)
	var reasons []string
	for _, c := range r.Comments {
		if !c.CreatedAt.Before(s.StartedAt) {
			continue
		}
		member, test := shadowNamesMember(c.Body, m.Number), shadowNamesWord(c.Body, m.Test)
		switch {
		case c.IssueKey == nil:
			reasons = append(reasons, fmt.Sprintf("comment %s names no issue", c.ID))
		case *c.IssueKey != r.Issue:
			reasons = append(reasons, fmt.Sprintf("comment %s is on %s, not %s", c.ID, *c.IssueKey, r.Issue))
		case c.DeletedAt != nil:
			reasons = append(reasons, fmt.Sprintf("comment %s was deleted at %s", c.ID, c.DeletedAt.UTC().Format(time.RFC3339)))
		case c.EditedAt != nil && !c.EditedAt.Before(s.StartedAt):
			reasons = append(reasons, fmt.Sprintf("comment %s was edited at %s, at or after the start", c.ID, c.EditedAt.UTC().Format(time.RFC3339)))
		case member && test:
			out.summary = append(out.summary, fmt.Sprintf("comment %s on %s, written at %s before the planted group %s started at %s, names #%d and %s",
				c.ID, r.Issue, c.CreatedAt.UTC().Format(time.RFC3339), s.ID, start, m.Number, m.Test))
			return
		case test:
			reasons = append(reasons, fmt.Sprintf("comment %s names %s but not #%d", c.ID, m.Test, m.Number))
		case member:
			reasons = append(reasons, fmt.Sprintf("comment %s names #%d but not %s", c.ID, m.Number, m.Test))
		default:
			reasons = append(reasons, fmt.Sprintf("comment %s names neither #%d nor %s", c.ID, m.Number, m.Test))
		}
	}
	fault := fmt.Sprintf("no comment on %s written before the planted group %s started at %s names #%d and %s", r.Issue, s.ID, start, m.Number, m.Test)
	if len(reasons) > 0 {
		fault += ": " + strings.Join(reasons, "; ")
	}
	out.fail("%s", fault)
}
