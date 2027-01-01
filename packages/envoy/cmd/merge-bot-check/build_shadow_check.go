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
// of the help text in turn. A rule whose evidence was not read reads UNKNOWN, and the other rules
// still judge.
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
	if r.Stagings == nil {
		out.unread("the record holds no read of the bot's stagings")
		return out
	}
	daysUnread := checkShadowDays(&out, r)
	found := true
	for _, c := range []struct{ flag, commit string }{{"--group", r.Group}, {"--planted", r.Planted}} {
		at := r.stagingsAt(c.commit)
		switch {
		case len(at) == 1:
			continue
		case len(at) > 1:
			ids := make([]string, len(at))
			for i, s := range at {
				ids[i] = s.ID
			}
			slices.Sort(ids)
			out.unread("Dispatch lists %d stagings at the %s commit %s (%s), not one", len(at), c.flag, c.commit, strings.Join(ids, ", "))
		case !daysUnread:
			// A day whose stagings were not read may hold the staging: that day's line says so.
			from, through := "", ""
			if n := len(r.StagingDays); n > 0 {
				from, through = r.StagingDays[n-1], r.StagingDays[0]
			}
			out.unread("Dispatch lists no staging at the %s commit %s on any day from %s through %s", c.flag, c.commit, from, through)
		}
		found = false
	}
	if !found {
		return out
	}
	groupsRead := r.GroupsError == "" && r.Groups != nil
	if !groupsRead {
		unreadWith(&out, "Dispatch's groups were not read", r.GroupsError)
	}
	journalRead := r.JournalError == "" && r.Journal != nil
	if !journalRead {
		unreadWith(&out, "the bot's merge journal was not read", r.JournalError)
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
	// mode. The rules that need the build service's runs judge only a staging it tested; the
	// others judge both.
	var build []shadowStaging
	groupOf := map[string]*shadowGroup{}
	for _, s := range []shadowStaging{group, planted} {
		if s.Tester == "build" {
			build = append(build, s)
		} else {
			out.fail("staging %s was tested by %s, not the build service", s.ID, cmp.Or(s.Tester, "no named tester"))
		}
		if !groupsRead {
			continue
		}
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
	// Rule 6 holds the --group staging to its group's size, whichever tester tested it.
	if g := groupOf[group.ID]; g != nil {
		checkShadowSize(&out, group, g)
	}
	// Rule 2.
	stage := map[string]bool{}
	for _, s := range build {
		stage[s.ID] = true
	}
	if journalRead {
		checkShadowJournal(&out, r.Journal, stage)
	}
	checkShadowPosts(&out, r, build, stage)
	queries := shadowQueryJudge{}
	checkShadowRuns(&out, r, build, queries)
	// Rules 3 to 5, and the rules of each staging.
	said := map[string]bool{}
	for _, s := range []shadowStaging{group, planted} {
		base := readShadowBase(&out, r, s, said)
		a := analyzeShadowStaging(&out, r, s, base, queries)
		switch s.ID {
		case group.ID:
			if trainRead {
				checkShadowTrain(&out, r, a, base, queries)
			}
		case planted.ID:
			checkShadowPlanted(&out, r, a, commentsRead)
		}
	}
	return out
}

// unreadWith says what was not read, with the error of its read where the record holds one.
func unreadWith(out *result, what, err string) {
	if err == "" {
		out.unread("%s", what)
		return
	}
	out.unread("%s: %s", what, err)
}

// checkShadowDays holds the record to Dispatch's stagings of each of the shadowDays UTC days that
// end on the day of the read, and says each day whose stagings were not read. It reports whether
// any day was not read.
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

// shadowRunJudge is what the judgement of each push shares: the test-branch prefix, the Actions
// runs already judged, the remote caches the parts name, and the lists of //... already judged.
type shadowRunJudge struct {
	prefix     string
	prefixRead bool
	judged     map[int64]bool
	caches     map[string]bool
	queries    shadowQueryJudge
}

func checkShadowRuns(out *result, r *buildShadowRecord, stagings []shadowStaging, queries shadowQueryJudge) {
	prefix, err := shadowRefPrefix(r.RefPrefix, stagings)
	switch {
	case err != nil:
		out.unread("%v", err)
	case r.RefPrefix == "":
		out.summary = append(out.summary, fmt.Sprintf("the test-branch prefix %s comes from the push refs", prefix))
	}
	reads, repeated := uniqueBy("pushes", r.Pushes, func(g shadowPushRead) string { return fmt.Sprintf("%s/%d", g.Staging, g.Push) })
	j := &shadowRunJudge{prefix: prefix, prefixRead: err == nil, judged: map[int64]bool{}, caches: map[string]bool{}, queries: queries}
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
			case !read || g.Evidence == nil:
				out.unread("the evidence of push %d of stage group %s was not read", p.N, s.ID)
			default:
				checkShadowPush(out, r, s, p, g, j)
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
		checkWindowActions(out, prefix, r.WindowActionsRuns, j.judged)
	}
	if len(j.caches) > 1 {
		endpoints := slices.Sorted(maps.Keys(j.caches))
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

// checkShadowPush judges each witness of a push on its own: the audit rows of its Job creates, the
// Actions runs on its branch and, with an accepted result, the staging commit and base its parts
// name, the shared cache, and a report of each test target it owed: each test of //... for a first
// run, each named test for a second run. Only a run that names no target owes the coverage of
// //.... A push at a base that is no full commit is judged by its audit rows and Actions runs alone.
func checkShadowPush(out *result, r *buildShadowRecord, s shadowStaging, p buildPush, g shadowPushRead, j *shadowRunJudge) {
	run := fmt.Sprintf("%s/%d", s.ID, p.N)
	what := "run " + run
	switch {
	case len(p.Build.Jobs) == 0:
	case g.AuditError != "":
		out.unread("%s: the audit rows of its Jobs were not read: %s", what, g.AuditError)
	default:
		checkJobsCreated(out, what, r.Principal, p.Build, g.Evidence.Audit)
	}
	switch {
	case g.ActionsError != "":
		out.unread("GitHub Actions runs on %s were not read: %s", strings.TrimPrefix(p.Ref, "refs/heads/"), g.ActionsError)
	case j.prefixRead:
		checkActions(out, p.Ref, j.prefix, g.Actions)
		for _, a := range g.Actions {
			j.judged[a.ID] = true
		}
	}
	if !acceptedResult(p) {
		return
	}
	if g.ReadError != "" {
		out.unread("%s: %s", what, g.ReadError)
		return
	}
	// readShadowBase says once for the staging that its base is no full commit.
	if !stagingCommit(s.BaseSHA) {
		return
	}
	var sub result
	defer func() { underRun(out, what, sub) }()
	if !checkBuildRunIdentity(&sub, r.Repo, run, &s.buildStaging, &p) {
		return
	}
	checkPartJobs(out, what, p.Build, g.Evidence.Parts)
	checkTested(&sub, &buildRunRecord{Staging: &s.buildStaging, Group: g.Evidence, BaseFiles: g.BaseFiles})
	for _, part := range g.Evidence.Parts {
		if part.Commit != s.SHA {
			sub.fail("part %s's part.json names commit %q, not the staging commit %s", part.Job, part.Commit, s.SHA)
		}
		if part.Base != s.BaseSHA {
			sub.fail("part %s's part.json names base %q, not the staging's base %s", part.Job, part.Base, s.BaseSHA)
		}
	}
	queried := j.queries.usable(out, s.SHA, g.Query, g.QueryRun, g.QueryError)
	// A BEP that is not whole names no whole set of targets; checkTested says so.
	whole := !slices.ContainsFunc(g.Evidence.Parts, func(part buildPartRead) bool { return part.BEP == nil || !part.BEP.Complete })
	if queried && whole && len(p.Named) == 0 {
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
		j.caches[endpoint] = true
	}
	if !queried || !whole {
		return
	}
	tests := queryTests(g.Query)
	if len(p.Named) > 0 {
		tests = slices.DeleteFunc(tests, func(t queryTarget) bool { return !slices.Contains(p.Named, t.Label) })
	}
	// A run that owes no test, such as a second run of targets that are not tests, owes no report.
	if len(tests) == 0 {
		return
	}
	for _, part := range g.Evidence.Parts {
		if part.TestXML == nil && len(part.BEP.Tests) > 0 {
			sub.unread("part %s's BEP and test.xml files were not read whole", part.Job)
			return
		}
	}
	if g.BatchesError != "" {
		sub.unread("Dispatch's target reports at %s were not read: %s", s.SHA, g.BatchesError)
		return
	}
	// A batch of another push of the staging is that push's; any other batch at the commit is a fault.
	batches := slices.DeleteFunc(slices.Clone(g.Batches), func(b targetReportBatch) bool { return b.Run != run && strings.HasPrefix(b.Run, s.ID+"/") })
	checkTargetBatches(&sub, run, &s.buildStaging, tests, g.Evidence.Parts, batches)
	checkReportsHaveResults(&sub, run, tests, batches)
}

// shadowQueryJudge judges the list of //... at each commit once, for every run and train part that
// reads it, and keeps whether the list can judge what was tested.
type shadowQueryJudge map[string]bool

func (j shadowQueryJudge) usable(out *result, commit string, query []queryTarget, run *queryRun, readError string) bool {
	if usable, judged := j[commit]; judged {
		return usable
	}
	usable := judgeShadowQuery(out, commit, query, run, readError)
	j[commit] = usable
	return usable
}

// judgeShadowQuery holds the list of //... at a commit to the bazel query run that listed it: the
// run's commit, a zero exit and the same count of targets, each target once with its label and
// class, and at least one test.
func judgeShadowQuery(out *result, commit string, query []queryTarget, run *queryRun, readError string) bool {
	switch {
	case readError != "":
		out.unread("the list of //... at %s was not read: %s", commit, readError)
	case run == nil:
		out.unread("no list of //... at %s was given (--query-dir)", commit)
	case run.Exit == nil || run.Targets == nil:
		out.unread("the bazel query run that listed //... at %s was not recorded with its exit and target count", commit)
	case *run.Exit != 0:
		out.unread("bazel query over //... at %s exited %d, so its list is partial", commit, *run.Exit)
	case run.Commit != commit:
		out.unread("the list of //... at %s was queried at %q", commit, run.Commit)
	case *run.Targets != len(query):
		out.unread("the list of //... at %s holds %d targets, but bazel query listed %d: the list is partial", commit, len(query), *run.Targets)
	default:
		if _, g := uniqueBy("labels", query, func(t queryTarget) string { return t.Label }); len(g) != 0 {
			g.from("the list of //... at " + commit).report(out)
			return false
		}
		if slices.ContainsFunc(query, func(t queryTarget) bool { return t.Label == "" || t.Class == "" }) {
			out.unread("the list of //... at %s has a rule without a label or class", commit)
			return false
		}
		if len(queryTests(query)) == 0 {
			out.unread("the list of //... at %s holds no test target", commit)
			return false
		}
		return true
	}
	return false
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
		if bep.Tests == nil {
			bep.Tests = map[string]bepTest{}
		}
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
// files of the one run of main there that Dispatch accepted by the time the bot computed the
// staging's target set, and the status its BEPs give each label. With no such run, or two or
// more, or a run the bot takes no base files from, it holds none. known is false when the runs of
// main at the base, or that one run, were not read, or when the run has a part that was not read
// whole, whose exits disagree or that tested another commit.
type shadowBase struct {
	commit string
	runs   int
	known  bool
	files  map[string]shadowFailedFile
	status map[string]string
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

// readShadowBase reads a staging's base from the record, saying a gap once for each commit.
func readShadowBase(out *result, r *buildShadowRecord, s shadowStaging, said map[string]bool) shadowBase {
	b := shadowBase{commit: s.BaseSHA, known: true, status: map[string]string{}}
	unknown := func(format string, args ...any) shadowBase {
		b.known = false
		if !said[s.BaseSHA] {
			out.unread(format, args...)
		}
		said[s.BaseSHA] = true
		return b
	}
	noRecords := func(format string, args ...any) shadowBase {
		out.summary = append(out.summary, fmt.Sprintf("staging %s: ", s.ID)+fmt.Sprintf(format, args...))
		return b
	}
	if !stagingCommit(s.BaseSHA) {
		b.known = false
		out.unread("staging %s names base %q, not a full commit", s.ID, s.BaseSHA)
		return b
	}
	if gap, read := r.baseCommitGap(s.BaseSHA); !read {
		if gap == "" {
			return unknown("the runs of main at the base %s were not read", s.BaseSHA)
		}
		return unknown("the runs of main at the base %s were not read: %s", s.BaseSHA, gap)
	}
	decided := shadowDecisionTime(s, r.ReadAt)
	mains, untimed := countedMainRuns(r.MainRuns, s.BaseSHA, decided)
	if untimed {
		return unknown("main's run at base %s has no time of its accepted result, so the base's failure records are unknown", s.BaseSHA)
	}
	b.runs = len(mains)
	switch {
	case b.runs == 0 && len(acceptedMainRuns(r.MainRuns, s.BaseSHA)) > 0:
		return noRecords("Dispatch accepted no run of main at the base %s by %s, when the bot computed the target set, so, like the bot, the check reads no failure records at the base",
			s.BaseSHA, decided.UTC().Format(time.RFC3339))
	case b.runs == 0:
		return noRecords("Dispatch lists no accepted run of main at the base %s, so, like the bot, the check reads no failure records at the base", s.BaseSHA)
	case b.runs > 1:
		return noRecords("Dispatch lists %d accepted runs of main at the base %s; like the bot, which takes exactly one, the check reads no failure records at the base", b.runs, s.BaseSHA)
	}
	mainRun := mains[0]
	if mainRun.Build.Result.Outcome != "failed" {
		return b
	}
	for _, job := range mainRun.Build.Jobs {
		if job.Role == "part" && job.End != "complete" {
			return noRecords("main's run at base %s has part Job %s that ended %s, so, like the bot, the check reads no failure records at the base", s.BaseSHA, job.Name, job.End)
		}
	}
	i := slices.IndexFunc(r.BaseRuns, func(read shadowBaseRead) bool { return read.Commit == s.BaseSHA && read.Run == mainRunKey(mainRun) })
	switch {
	case i < 0:
		return unknown("the run of main at %s was not read", s.BaseSHA)
	case r.BaseRuns[i].ReadError != "":
		return unknown("the run of main at %s was not read: %s", s.BaseSHA, r.BaseRuns[i].ReadError)
	}
	// The one accepted run gives the base's records only where each of its parts was read whole and
	// tested the base; otherwise the base's records are unknown, not empty.
	run := r.BaseRuns[i]
	read := map[string]bool{}
	for _, part := range run.Parts {
		read[part.Job] = true
		switch {
		case part.BEP == nil || !part.BEP.Complete:
			return unknown("main's run at base %s: part %s's BEP was not read whole, so the base's failure records are unknown", s.BaseSHA, part.Job)
		case part.BEP.Commit != s.BaseSHA:
			return unknown("main's run at base %s: part %s tested %s, so the base's failure records are unknown", s.BaseSHA, part.Job, cmp.Or(part.BEP.Commit, "no commit"))
		case part.Exit != nil && part.BEP.Exit != nil && *part.Exit != *part.BEP.Exit:
			return unknown("main's run at base %s: part %s's group.exit gives %d, but its BEP ends with exit %d, so the base's failure records are unknown",
				s.BaseSHA, part.Job, *part.Exit, *part.BEP.Exit)
		}
	}
	for _, job := range mainRun.Build.Jobs {
		if job.Role == "part" && !read[job.Name] {
			return unknown("main's run at base %s: part %s has no result, so the base's failure records are unknown", s.BaseSHA, job.Name)
		}
	}
	for _, part := range run.Parts {
		if !partFailed(part) {
			continue
		}
		file, listed := run.FailedTargets[part.Job]
		if why := baseFileUnused(file, listed); why != "" {
			return noRecords("main's run at base %s: part %s %s, so, like the bot, the check reads no failure records at the base", s.BaseSHA, part.Job, why)
		}
	}
	if !said["statuses "+s.BaseSHA] {
		checkFailedTargetStatuses(out, "main's run at the base "+s.BaseSHA, run.Parts, run.FailedTargets)
	}
	said["statuses "+s.BaseSHA] = true
	b.files, b.status = run.FailedTargets, runStatuses(run.Parts)
	return b
}

// shadowBuildServiceClasses are the classes Bazel gives a target that failed to build because the
// remote cache lost a blob or an input: the build service's fault, not the code's.
var shadowBuildServiceClasses = []string{"spawn.REMOTE_CACHE_EVICTED", "execution.ACTION_INPUT_LOST", "actionRewinding.LOST_INPUT_TOO_MANY_TIMES"}

// buildServiceFailure reports whether a target failed to build for a fault of the build service.
func buildServiceFailure(t shadowFailedTarget) bool {
	return t.Status == "FAILED_TO_BUILD" && t.Infrastructure && slices.Contains(shadowBuildServiceClasses, t.Class)
}

// buildServiceMark reports whether a file's infrastructure mark is one the writer gives for a
// target that failed for a fault of the build service.
func buildServiceMark(f shadowFailedFile) bool {
	return !f.TargetsOnly && f.Infrastructure != "" && f.InfrastructureExit == 0 && slices.ContainsFunc(f.Targets, func(t shadowFailedTarget) bool {
		return buildServiceFailure(t) && strings.HasPrefix(f.Infrastructure, t.Label+" failed to build ")
	})
}

// baseFileUnused says why the bot takes no base files from a failed part of a run of main, "" when
// it takes them: the part lists no failed-targets.json, or its file is not version 2, lists
// targets only, names no Bazel options, marks an infrastructure fault other than the build
// service's own, or gives a target a Bazel exit of 128 or more.
func baseFileUnused(file shadowFailedFile, listed bool) string {
	name := mergebot.FailedTargetsName
	switch {
	case !listed:
		return "lists no " + name
	case file.Version != mergebot.FailedTargetsVersion:
		return fmt.Sprintf("has a %s of version %d", name, file.Version)
	case file.TargetsOnly:
		return "has a " + name + " that lists targets only"
	case len(file.BazelOptions) == 0:
		return "has a " + name + " that names no Bazel options"
	case file.Infrastructure != "" && !buildServiceMark(file):
		return fmt.Sprintf("has a %s that marks infrastructure %q", name, file.Infrastructure)
	}
	for _, t := range file.Targets {
		if t.Exit >= 128 {
			return fmt.Sprintf("has a %s that gives %s Bazel exit %d", name, t.Label, t.Exit)
		}
	}
	return ""
}

// firstFileUncompared says why the bot does not compare a first run's failed-targets.json with the
// base, "" when it does: the file is not version 2, or marks an infrastructure fault other than
// the build service's own.
func firstFileUncompared(file shadowFailedFile) string {
	switch {
	case file.Version != mergebot.FailedTargetsVersion:
		return fmt.Sprintf("its %s is version %d", mergebot.FailedTargetsName, file.Version)
	case file.Infrastructure != "" && !buildServiceMark(file):
		return fmt.Sprintf("its %s marks infrastructure %q", mergebot.FailedTargetsName, file.Infrastructure)
	}
	return ""
}

// checkFailedTargetStatuses holds each entry of a part's failed-targets.json to the status that
// its part's BEP gives the label. The check compares failures by the BEP's status, so a
// disagreement is unread evidence and changes no comparison.
func checkFailedTargetStatuses(out *result, run string, parts []buildPartRead, files map[string]shadowFailedFile) {
	for _, part := range parts {
		for _, e := range files[part.Job].Targets {
			if status := bepStatus(part.BEP, e.Label); status != e.Status {
				out.unread("%s: part %s's %s gives %s status %s, but its BEP gives %s", run, part.Job, mergebot.FailedTargetsName, e.Label, e.Status, cmp.Or(status, "no status"))
			}
		}
	}
}

// baseEntries are the base's entries of label, less the build service's own failures, in the files
// that take reports whether to read.
func (b shadowBase) baseEntries(label string, take func(shadowFailedFile) bool) []shadowFailedTarget {
	var entries []shadowFailedTarget
	for _, job := range slices.Sorted(maps.Keys(b.files)) {
		if !take(b.files[job]) {
			continue
		}
		for _, t := range b.files[job].Targets {
			if t.Label == label && !buildServiceFailure(t) {
				entries = append(entries, t)
			}
		}
	}
	return entries
}

func everyFile(shadowFailedFile) bool { return true }

// agreedBase reports whether the base's entries of a label agree: at least one, each FAILED with
// the same failure records.
func agreedBase(entries []shadowFailedTarget) bool {
	if len(entries) == 0 {
		return false
	}
	for _, e := range entries {
		if e.Status != "FAILED" || !shadowSubMultiset(e.Records, entries[0].Records) || !shadowSubMultiset(entries[0].Records, e.Records) {
			return false
		}
	}
	return true
}

// shadowEntry is an entry of a first run's failed-targets.json, with its part and the Bazel
// options its file names.
type shadowEntry struct {
	shadowFailedTarget
	part    string
	options []string
}

// shadowUncompared is a first-run failure the bot does not compare with the base: its part and why.
type shadowUncompared struct{ part, why string }

// firstRunEntries gives the entries of a first run's failed-targets.json files, by label, in the
// order of their parts' Jobs, and the labels of a file the bot does not compare with the base.
func firstRunEntries(files map[string]shadowFailedFile) (map[string][]shadowEntry, map[string]shadowUncompared) {
	entries, uncompared := map[string][]shadowEntry{}, map[string]shadowUncompared{}
	for _, job := range slices.Sorted(maps.Keys(files)) {
		file := files[job]
		why := firstFileUncompared(file)
		for _, t := range file.Targets {
			entries[t.Label] = append(entries[t.Label], shadowEntry{t, job, file.BazelOptions})
			if _, said := uncompared[t.Label]; why != "" && !said {
				uncompared[t.Label] = shadowUncompared{job, why}
			}
		}
	}
	return entries, uncompared
}

// firstMatches reports whether a first-run failure matches the base as the bot compares them: the
// label FAILED in both runs' BEPs, and each of its first-run entries is FAILED with failure
// records, each one among the records of the base's entries in the files with the same Bazel
// options, which agree.
func (b shadowBase) firstMatches(label, status string, entries []shadowEntry) bool {
	if b.status[label] != "FAILED" || status != "FAILED" || len(entries) == 0 {
		return false
	}
	for _, e := range entries {
		base := b.baseEntries(label, func(f shadowFailedFile) bool { return slices.Equal(f.BazelOptions, e.options) })
		if e.Status != "FAILED" || len(e.Records) == 0 || !agreedBase(base) || !shadowSubMultiset(e.Records, base[0].Records) {
			return false
		}
	}
	return true
}

// trainMatches reports whether a train failure matches the base: the label FAILED in the base's
// BEPs and the train's, the base's entries agree, and each of the train's records is among theirs.
func (b shadowBase) trainMatches(label, status string, records []string) bool {
	base := b.baseEntries(label, everyFile)
	return b.status[label] == "FAILED" && status == "FAILED" && len(records) > 0 && agreedBase(base) && shadowSubMultiset(records, base[0].Records)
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
// not build. A part whose exit or whole BEP was not read leaves them unknown, and other rules say
// so. A part whose group.exit and BEP exit differ, or that exited 0 beside such a label, is no
// result to the bot: contradiction names it.
func botFailedLabels(parts []buildPartRead) (labels []string, contradiction string, known bool) {
	failed := map[string]bool{}
	for _, part := range parts {
		if part.Exit == nil || part.BEP == nil || !part.BEP.Complete {
			return nil, "", false
		}
		if bep := part.BEP.Exit; bep != nil && *bep != *part.Exit {
			return nil, fmt.Sprintf("part %s's group.exit gives %d, but its BEP ends with exit %d", part.Job, *part.Exit, *bep), false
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
			if len(notPassed) > 0 {
				return nil, fmt.Sprintf("part %s exited 0, but its BEP gives %s status %s", part.Job, notPassed[0], bepStatus(part.BEP, notPassed[0])), false
			}
		default:
			for _, label := range bepFailedLabels(part.BEP) {
				failed[label] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(failed)), "", true
}

// trainFailedLabels are the labels a train part failed: in a part that exits 1 or 3, each label
// whose status is not PASSED, FLAKY too, and each target Bazel did not build; in a part that
// exits 0, where a FLAKY test passed, the labels bepFailedLabels gives.
func trainFailedLabels(part shadowTrainPart) []string {
	if part.BEP == nil || part.Exit == nil || *part.Exit != 1 && *part.Exit != 3 {
		return bepFailedLabels(part.BEP)
	}
	failed := map[string]bool{}
	for label, test := range part.BEP.Tests {
		if test.Status != "" && test.Status != "PASSED" {
			failed[label] = true
		}
	}
	for label := range part.BEP.Failed {
		failed[label] = true
	}
	return slices.Sorted(maps.Keys(failed))
}

// shadowResults names a count of test results.
func shadowResults(n int) string {
	if n == 1 {
		return "1 result"
	}
	return strconv.Itoa(n) + " results"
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

// shadowVerdict is the bot's verdict on a staging's group, passed or failed, or "" where it is
// not recorded or is neither.
func shadowVerdict(out *result, s shadowStaging) string {
	switch {
	case s.EndedAt == nil || s.Verdict == "":
		out.unread("staging %s has not ended; the bot's verdict is not recorded", s.ID)
	case s.Verdict == string(mergebot.StagingPassed) || s.Verdict == string(mergebot.StagingLands):
		return "passed"
	case s.Verdict == string(mergebot.StagingLeaves) || s.Verdict == string(mergebot.StagingSplits):
		return "failed"
	default:
		out.unread("staging %s ended with verdict %s, which is neither a pass nor a failure of its group", s.ID, s.Verdict)
	}
	return ""
}

// analyzeShadowStaging applies rules 3 to 5 to a staging: the bot's verdict, the first run, its
// target set and the second run. A rule whose evidence was not read gives way, and the others run.
func analyzeShadowStaging(out *result, r *buildShadowRecord, s shadowStaging, base shadowBase, queries shadowQueryJudge) *shadowAnalysis {
	a := &shadowAnalysis{s: s, firstStatus: map[string]string{}, firstMatch: map[string]bool{}}
	reads := map[int]shadowPushRead{}
	for _, read := range r.Pushes {
		if read.Staging == s.ID {
			reads[read.Push] = read
		}
	}
	var pushes, accepted, named, unnamed, seconds, firsts []buildPush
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
		if !acceptedResult(p) {
			continue
		}
		accepted = append(accepted, p)
		switch {
		case len(p.Named) > 0:
			seconds = append(seconds, p)
		case p.Reason != "second_run":
			firsts = append(firsts, p)
		}
	}
	// Rule 5: the bot's verdict is the staging's. Rule 1 says why the runs of a staging another
	// tester tested are not judged.
	switch {
	case s.Tester != "build":
		a.verdict = shadowVerdict(out, s)
		return a
	case len(accepted) == 0 && s.EndedAt != nil:
		out.fail("staging %s ended with no result", s.ID)
		return a
	}
	a.verdict = shadowVerdict(out, s)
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
		labels, contradiction, whole := botFailedLabels(read.Evidence.Parts)
		switch {
		case contradiction != "":
			out.unread("run %s/%d: %s, so the run has no result", s.ID, p.N, contradiction)
		case whole:
			failed[p.N], known[p.N] = labels, true
		}
	}
	if len(firsts) == 0 {
		out.unread("staging %s: no push that names no target has an accepted result, so its first run is unread", s.ID)
		return a
	}
	if len(firsts) > 1 {
		ns := make([]string, len(firsts))
		for i, p := range firsts {
			ns[i] = strconv.Itoa(p.N)
		}
		out.fail("staging %s has %d accepted runs that name no target, pushes %s and %s; the bot runs //... once", s.ID, len(firsts),
			strings.Join(ns[:len(ns)-1], ", "), ns[len(ns)-1])
	}
	first := firsts[0]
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
	for _, p := range seconds {
		if p.N < first.N {
			out.fail("staging %s: the second run, push %d, comes before its first run, push %d", s.ID, p.N, first.N)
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
	switch {
	case ref == nil:
	case ref.NamedOf == 0:
		out.unread("staging %s: push %d names targets but no first run (named_of)", s.ID, ref.N)
	case ref.NamedOf != first.N:
		out.fail("staging %s: the second run names push %d as its first run, not push %d", s.ID, ref.NamedOf, first.N)
	}
	// Rule 3: the first run's failed tests, less those that match the base, form the target set.
	setKnown := base.known && known[first.N]
	var set []string
	uncompared := map[string]shadowUncompared{}
	if known[first.N] {
		firstRead := reads[first.N]
		a.firstFailed = failed[first.N]
		a.firstStatus = runStatuses(firstRead.Evidence.Parts)
		for _, part := range firstRead.Evidence.Parts {
			if _, listed := firstRead.FailedTargets[part.Job]; partFailed(part) && !listed {
				out.unread("run %s/%d: part %s failed, and its %s was not read, so the second run's target set is unread", s.ID, first.N, part.Job, mergebot.FailedTargetsName)
				setKnown = false
			}
			// The records of a failed test need each run its summary counts.
			for _, label := range slices.Sorted(maps.Keys(part.BEP.Tests)) {
				if test := part.BEP.Tests[label]; test.Status == "FAILED" && test.Runs > test.Results {
					out.unread("run %s/%d: part %s's BEP's summary of %s counts %d runs, but it holds %s, so the target set is unknown",
						s.ID, first.N, part.Job, label, test.Runs, shadowResults(test.Results))
					setKnown = false
				}
			}
		}
		checkFailedTargetStatuses(out, fmt.Sprintf("run %s/%d", s.ID, first.N), firstRead.Evidence.Parts, firstRead.FailedTargets)
		var entries map[string][]shadowEntry
		entries, uncompared = firstRunEntries(firstRead.FailedTargets)
		for _, label := range a.firstFailed {
			_, skip := uncompared[label]
			a.firstMatch[label] = !skip && base.firstMatches(label, a.firstStatus[label], entries[label])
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
				switch u, skip := uncompared[label]; {
				case a.firstStatus[label] != "FAILED" || base.runs > 1:
					out.fail("staging %s: the second run omits %s of its set", s.ID, label)
				case skip:
					out.fail("staging %s: the set omits %s, whose failure in part %s the bot does not compare with the base (%s)", s.ID, label, u.part, u.why)
				case len(base.baseEntries(label, everyFile)) > 0:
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
		// With no second run, the failures left are the first run's set.
		a.left, a.leftKnown = set, setKnown
	case counted == nil:
		out.unread("staging %s: no push of the second run has an accepted result, so its tests are unread", s.ID)
	case !known[counted.N]:
		// Rule 2, or the run's own result, already says the run is unread.
	default:
		read := reads[counted.N]
		parts := read.Evidence.Parts
		a.secondStatus = runStatuses(parts)
		// A target that is not a test of //... has its build as its result; a test needs a test
		// result. The list of //... at the staging commit tells them apart, and where it was not
		// read, its own line says so.
		testsRead := queries.usable(out, s.SHA, read.Query, read.QueryRun, read.QueryError)
		isTest := map[string]bool{}
		for _, t := range queryTests(read.Query) {
			isTest[t.Label] = true
		}
		builtOnly := map[string]bool{}
		for _, part := range parts {
			for _, label := range part.BEP.Built {
				switch {
				case a.secondStatus[label] != "":
				case testsRead && !isTest[label]:
					a.secondStatus[label] = "BUILT"
				default:
					builtOnly[label] = true
				}
			}
		}
		for _, label := range slices.Sorted(maps.Keys(a.secondStatus)) {
			if !slices.Contains(counted.Named, label) {
				out.fail("staging %s: the second run tested %s outside its set", s.ID, label)
			}
		}
		for _, label := range sortedNamed(*counted) {
			if a.secondStatus[label] == "" && (testsRead || !builtOnly[label]) {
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
func checkShadowTrain(out *result, r *buildShadowRecord, a *shadowAnalysis, base shadowBase, queries shadowQueryJudge) {
	// Each read part tested the staging commit; an unread part, or a part at another commit, stops
	// the comparison.
	stop := false
	for _, part := range r.Train {
		if part.ReadError != "" {
			out.unread("train run %s was not read: %s", part.URL, part.ReadError)
			stop = true
			continue
		}
		switch {
		case part.Commit == "":
			out.unread("train part %s names no commit", part.URL)
			stop = true
		case part.Commit != a.s.SHA:
			out.fail("train run %s tested %s, not the staging commit %s", part.URL, part.Commit, a.s.SHA)
			stop = true
		}
		switch {
		case part.BEP == nil || part.BEP.Commit == part.Commit && part.Commit != "":
		case part.BEP.Commit == "":
			out.unread("train part %s: its BEP names no commit", part.URL)
			stop = true
		case part.BEP.Commit != a.s.SHA:
			out.fail("train run %s tested %s, not the staging commit %s", part.URL, part.BEP.Commit, a.s.SHA)
			stop = true
		}
	}
	if stop || !queries.usable(out, a.s.SHA, r.GroupQuery, r.GroupQueryRun, r.GroupQueryError) {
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
	// A part's exit, its BEP's exit and its results agree, or the part has no result.
	noResult := false
	for _, part := range r.Train {
		failed := trainFailedLabels(part)
		switch {
		case part.Exit == nil:
			out.unread("train part %s records no exit, so it has no result", part.URL)
		case part.BEP == nil || !part.BEP.Complete || *part.Exit != 0 && *part.Exit != 1 && *part.Exit != 3:
			out.unread("train part %s ended with exit %d and no result", part.URL, *part.Exit)
		case part.BEP.Exit != nil && *part.BEP.Exit != *part.Exit:
			out.unread("train part %s: its run record gives exit %d, but its BEP ends with exit %d, so it has no result", part.URL, *part.Exit, *part.BEP.Exit)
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
	// A test that no read part tested may be in a part whose --train-run was not given.
	for _, t := range tests {
		if len(where[t.Label]) == 0 {
			out.unread("the train's full run: no read part tested %s, a test of //...; a --train-run may be missing", t.Label)
			return
		}
	}
	// The failure records of each FAILED test, from its logs, which need each run its summary counts.
	var trainFailed []string
	records := map[string][]string{}
	missing := false
	for _, part := range r.Train {
		for _, label := range trainFailedLabels(part) {
			trainFailed = append(trainFailed, label)
			if status[label] != "FAILED" {
				continue
			}
			if test := part.BEP.Tests[label]; test.Runs > test.Results {
				out.unread("train part %s: its BEP's summary of %s counts %d runs, but it holds %s, so %s has no records", part.URL, label, test.Runs, shadowResults(test.Results), label)
				missing = true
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
		if base.trainMatches(label, status[label], records[label]) {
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
