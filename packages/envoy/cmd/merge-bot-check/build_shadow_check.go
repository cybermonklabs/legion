package main

import (
	"cmp"
	"encoding/json"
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
	reads, repeated := uniqueBy("pushes", r.Pushes, func(g shadowPushRead) string { return pushRun(g.Staging, g.Push) })
	j := &shadowRunJudge{prefix: prefix, prefixRead: err == nil, judged: map[int64]bool{}, caches: map[string]bool{}, queries: queries}
	for _, s := range stagings {
		for _, p := range s.Pushes {
			if p.Build == nil {
				continue
			}
			run := pushRun(s.ID, p.N)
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

func underRun(out *result, what string, sub result) {
	for _, failure := range sub.failures {
		out.fail("%s: %s", what, failure)
	}
	for _, unknown := range sub.unknown {
		out.unread("%s: %s", what, unknown)
	}
	out.summary = append(out.summary, sub.summary...)
}

func checkShadowPush(out *result, r *buildShadowRecord, s shadowStaging, p buildPush, g shadowPushRead, j *shadowRunJudge) {
	run := pushRun(s.ID, p.N)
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
	if !acceptedBuild(p.Build) {
		return
	}
	if g.ReadError != "" {
		out.unread("%s: %s", what, g.ReadError)
		checkReadParts(out, what, s, g.Evidence.Parts)
		if len(p.Named) == 0 {
			checkSizeFilters(out, what, attempted(g.Evidence.Parts))
			if wholeBEPs(p.Build, g.Evidence.Parts) && j.queries.usable(out, s.SHA, g.Query, g.QueryRun, g.QueryError) {
				var suites result
				checkSuiteLabels(&suites, g.Query)
				underRun(out, what, suites)
				checkCoverage(out, what, g.Query, attempted(g.Evidence.Parts), g.Evidence.Plan)
			}
		}
		j.checkCaches(out, what, g.Evidence.Parts)
		j.checkReportsBesideAnUnreadObject(out, what, run, s, p, g)
		return
	}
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
	if len(p.Named) == 0 {
		checkSizeFilters(out, what, attempted(g.Evidence.Parts))
	}
	queried := j.queries.usable(out, s.SHA, g.Query, g.QueryRun, g.QueryError)
	whole := !slices.ContainsFunc(g.Evidence.Parts, func(part buildPartRead) bool { return !bepWhole(part) })
	if queried && whole && len(p.Named) == 0 {
		checkSuiteLabels(&sub, g.Query)
		checkCoverage(out, what, g.Query, attempted(g.Evidence.Parts), g.Evidence.Plan)
	}
	checkRunEnd(out, what, p.Build, g.Evidence.Parts)
	j.checkCaches(out, what, g.Evidence.Parts)
	if !queried || !whole {
		return
	}
	tests := pushTests(g.Query, p.Named)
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
	// The reports of the staging's other runs, and of another staging Dispatch lists at the same
	// commit, are not this run's: one commit can have more than one staging.
	stagings := map[string]bool{s.ID: true}
	for _, other := range r.stagingsAt(s.SHA) {
		stagings[other.ID] = true
	}
	batches := slices.DeleteFunc(slices.Clone(g.Batches), func(b targetReportBatch) bool {
		staging, _, found := strings.Cut(b.Run, "/")
		return b.Run != run && found && stagings[staging]
	})
	checkTargetBatches(&sub, run, &s.buildStaging, tests, g.Evidence.Parts, batches)
	checkReportsHaveResults(&sub, run, tests, batches)
}

func (j *shadowRunJudge) checkReportsBesideAnUnreadObject(out *result, what, run string, s shadowStaging, p buildPush, g shadowPushRead) {
	if g.BatchesError != "" || !slices.ContainsFunc(g.Batches, func(b targetReportBatch) bool { return b.Run == run }) {
		return
	}
	if !j.queries.usable(out, s.SHA, g.Query, g.QueryRun, g.QueryError) {
		return
	}
	var sub result
	checkReportsHaveResults(&sub, run, pushTests(g.Query, p.Named), g.Batches)
	underRun(out, what, sub)
}

func pushTests(query []queryTarget, named []string) []queryTarget {
	tests := queryTests(query)
	if len(named) > 0 {
		tests = slices.DeleteFunc(tests, func(t queryTarget) bool { return !slices.Contains(named, t.Label) })
	}
	return tests
}

func pushRun(staging string, n int) string { return staging + "/" + strconv.Itoa(n) }

func sameNamedOf(a, b *int) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func namedOfText(n *int) string {
	if n == nil {
		return "none"
	}
	return strconv.Itoa(*n)
}

func (j *shadowRunJudge) checkCaches(out *result, what string, parts []buildPartRead) {
	for _, part := range parts {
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
}

func checkReadParts(out *result, what string, s shadowStaging, parts []buildPartRead) {
	var sub result
	for _, part := range parts {
		if part.BaseFiles != nil && part.Commit != s.SHA {
			sub.fail("part %s's part.json names commit %q, not the staging commit %s", part.Job, part.Commit, s.SHA)
		}
		if part.BaseFiles != nil && stagingCommit(s.BaseSHA) && part.Base != s.BaseSHA {
			sub.fail("part %s's part.json names base %q, not the staging's base %s", part.Job, part.Base, s.BaseSHA)
		}
		if part.BEP == nil || !part.BEP.Complete {
			continue
		}
		if part.BEP.Commit != s.SHA {
			sub.fail("part %s's BEP names commit %q, not the staging commit %s", part.Job, part.BEP.Commit, s.SHA)
		}
		if stagingCommit(s.BaseSHA) && part.BEP.Base != s.BaseSHA {
			sub.fail("part %s's BEP names base %q, not the staging's base %s", part.Job, part.BEP.Base, s.BaseSHA)
		}
	}
	underRun(out, what, sub)
}

func wholeBEPs(build *buildService, parts []buildPartRead) bool {
	if len(parts) == 0 {
		return false
	}
	read := map[string]bool{}
	for _, part := range parts {
		if !bepWhole(part) {
			return false
		}
		read[part.Job] = true
	}
	return !slices.ContainsFunc(build.Jobs, func(job buildJob) bool { return job.Role == "part" && job.End == "complete" && !read[job.Name] })
}

type shadowQueryJudge map[string]bool

func (j shadowQueryJudge) usable(out *result, commit string, query []queryTarget, run *queryRun, readError string) bool {
	recorded, err := json.Marshal(struct {
		Commit    string
		Query     []queryTarget
		Run       *queryRun
		ReadError string
	}{commit, query, run, readError})
	if err != nil {
		out.unread("the list of //... at %s cannot be compared: %v", commit, err)
		return false
	}
	if usable, judged := j[string(recorded)]; judged {
		return usable
	}
	usable := judgeShadowQuery(out, commit, query, run, readError)
	j[string(recorded)] = usable
	return usable
}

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

type shadowBase struct {
	commit     string
	runs       int
	known      bool
	files      map[string]shadowFailedFile
	status     map[string]string
	recordless map[string]bool
	trainWhy   string
}

func (r *buildShadowRecord) baseCommitGap(base string) (gap string, read bool) {
	i := slices.IndexFunc(r.BaseCommits, func(c shadowBaseCommitRead) bool { return c.Commit == base })
	switch {
	case i < 0:
		return "", false
	case r.BaseCommits[i].ReadError != "":
		return r.BaseCommits[i].ReadError, false
	case r.BaseCommits[i].CommittedAt == nil:
		return "the record holds no committer date of the base commit", false
	case r.BaseCommits[i].CommittedAt.After(r.ReadAt):
		return fmt.Sprintf("the record dates the base commit at %s, after the read at %s", r.BaseCommits[i].CommittedAt.UTC().Format(time.RFC3339), r.ReadAt.UTC().Format(time.RFC3339)), false
	case len(r.BaseCommits[i].Days) == 0:
		return "the record lists no day of the stagings that ended from the base commit's date through the read", false
	}
	c := r.BaseCommits[i]
	for d := utcDay(*c.CommittedAt); !d.After(utcDay(r.ReadAt)); d = d.AddDate(0, 0, 1) {
		if day := d.Format(time.DateOnly); !slices.Contains(c.Days, day) {
			return "the stagings that ended on " + day + " were not read", false
		}
	}
	return "", true
}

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
	unusable := func(why string) {
		b.trainWhy = fmt.Sprintf("main's run at base %s failed, but the bot could not use its failure records for staging %s, so the train's new failures are unknown: %s",
			s.BaseSHA, s.ID, why)
	}
	noBase := fmt.Sprintf("Dispatch lists no accepted run of main at base %s that ended before the bot decided on staging %s", s.BaseSHA, s.ID)
	switch late := acceptedMainRuns(r.MainRuns, s.BaseSHA); {
	case b.runs == 0 && len(late) > 0:
		ended := make([]string, len(late))
		for i, run := range late {
			ended[i] = fmt.Sprintf("its accepted run with Job %s ended at %s", mainRunKey(run), run.Build.Result.RecordedAt.UTC().Format(time.RFC3339))
		}
		b.trainWhy = fmt.Sprintf("%s at %s: %s, so the train's new failures are unknown", noBase, decided.UTC().Format(time.RFC3339), strings.Join(ended, ", and "))
		return noRecords("Dispatch accepted no run of main at the base %s by %s, when the bot computed the target set, so, like the bot, the check reads no failure records at the base",
			s.BaseSHA, decided.UTC().Format(time.RFC3339))
	case b.runs == 0:
		b.trainWhy = noBase + ", so the train's new failures are unknown"
		return noRecords("Dispatch lists no accepted run of main at the base %s, so, like the bot, the check reads no failure records at the base", s.BaseSHA)
	case b.runs > 1:
		b.trainWhy = fmt.Sprintf("Dispatch lists %d accepted runs of main at base %s that ended before the bot decided on staging %s, and the bot uses none, so the train's new failures are unknown",
			b.runs, s.BaseSHA, s.ID)
		return noRecords("Dispatch lists %d accepted runs of main at the base %s; like the bot, which takes exactly one, the check reads no failure records at the base", b.runs, s.BaseSHA)
	}
	mainRun := mains[0]
	if mainRun.Build.Result.Outcome != "failed" {
		return b
	}
	if !slices.ContainsFunc(mainRun.Build.Jobs, func(job buildJob) bool { return job.Role == "part" }) {
		unusable("it lists no part Job")
		return noRecords("main's run at base %s failed but lists no part Job, so, like the bot, the check reads no failure records at the base", s.BaseSHA)
	}
	for _, job := range mainRun.Build.Jobs {
		if job.Role == "part" && job.End != "complete" {
			unusable(fmt.Sprintf("part Job %s ended %s", job.Name, job.End))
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
	run := r.BaseRuns[i]
	read := map[string]bool{}
	for _, part := range run.Parts {
		read[part.Job] = true
		switch {
		case testedNothing(part):
		case part.BEP == nil || !part.BEP.Complete:
			return unknown("main's run at base %s: part %s's BEP was not read whole, so the base's failure records are unknown", s.BaseSHA, part.Job)
		case part.BEP.Commit != s.BaseSHA:
			return unknown("main's run at base %s: part %s tested %s, so the base's failure records are unknown", s.BaseSHA, part.Job, cmp.Or(part.BEP.Commit, "no commit"))
		case part.BEP.Exit == nil:
			return unknown("main's run at base %s: part %s's BEP records no exit, so the base's failure records are unknown", s.BaseSHA, part.Job)
		case part.Exit == nil:
			return unknown("main's run at base %s: part %s's Bazel exit was not read, so the base's failure records are unknown", s.BaseSHA, part.Job)
		case *part.Exit != *part.BEP.Exit:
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
		for _, label := range slices.Sorted(maps.Keys(part.BEP.Tests)) {
			if test := part.BEP.Tests[label]; test.Status == "FAILED" && len(test.Attempts) == 0 {
				return unknown("main's run at base %s: part %s's recorded BEP holds no attempts of %s, so the base's failure records are unknown", s.BaseSHA, part.Job, label)
			}
		}
	}
	b.recordless = map[string]bool{}
	for _, part := range run.Parts {
		for _, label := range slices.Sorted(maps.Keys(part.BEP.Tests)) {
			why := recordless(label, part.BEP.Tests[label])
			if part.BEP.Tests[label].Status != "FAILED" || why == "" || b.recordless[label] {
				continue
			}
			b.recordless[label] = true
			if key := "recordless " + s.BaseSHA + " " + label; !said[key] {
				said[key] = true
				out.summary = append(out.summary, fmt.Sprintf("main's run at base %s: part %s's BEP %s, so, like the bot's writer, the base gives %s no failure records", s.BaseSHA, part.Job, why, label))
			}
		}
	}
	for _, part := range run.Parts {
		for _, label := range slices.Sorted(maps.Keys(part.BEP.Tests)) {
			test := part.BEP.Tests[label]
			if !test.Ran && !test.Cached {
				continue
			}
			if part.TestXML == nil {
				return unknown("main's run at base %s: part %s's test.xml files were not read, so the base's failure records are unknown", s.BaseSHA, part.Job)
			}
			if _, held := part.TestXML[label]; !held {
				unusable(fmt.Sprintf("part %s holds no whole test.xml output of %s", part.Job, label))
				return noRecords("main's run at base %s: part %s holds no whole test.xml output of %s, so, like the bot (missing test output), the check reads no failure records at the base",
					s.BaseSHA, part.Job, label)
			}
		}
	}
	halted := ""
	for _, part := range run.Parts {
		if !partFailed(part) {
			continue
		}
		file, listed := run.FailedTargets[part.Job]
		why := baseFileUnused(file, listed)
		if label, excused := fileLeavesOut(part, file); why == "" && label != "" {
			if excused {
				halted = cmp.Or(halted, fmt.Sprintf("main's run at base %s: part %s's %s leaves out %s, %s, so the base's failure records are unknown",
					s.BaseSHA, part.Job, mergebot.FailedTargetsName, label, haltedExcuse))
				continue
			}
			why = fmt.Sprintf("has a %s that leaves out %s, which failed in the part", mergebot.FailedTargetsName, label)
		}
		if why != "" {
			unusable("part " + part.Job + " " + why)
			return noRecords("main's run at base %s: part %s %s, so, like the bot, the check reads no failure records at the base", s.BaseSHA, part.Job, why)
		}
	}
	if halted != "" {
		return unknown("%s", halted)
	}
	if !said["statuses "+s.BaseSHA] {
		checkFailedTargetStatuses(out, "main's run at the base "+s.BaseSHA, run.Parts, run.FailedTargets)
	}
	said["statuses "+s.BaseSHA] = true
	b.files, b.status = run.FailedTargets, runStatuses(run.Parts)
	return b
}

var shadowBuildServiceClasses = []string{"spawn.REMOTE_CACHE_EVICTED", "execution.ACTION_INPUT_LOST", "actionRewinding.LOST_INPUT_TOO_MANY_TIMES"}

func buildServiceFailure(t shadowFailedTarget) bool {
	return t.Status == "FAILED_TO_BUILD" && t.Infrastructure && slices.Contains(shadowBuildServiceClasses, t.Class)
}

func buildServiceMark(f shadowFailedFile) bool {
	return !f.TargetsOnly && f.Infrastructure != "" && f.InfrastructureExit == 0 && slices.ContainsFunc(f.Targets, func(t shadowFailedTarget) bool {
		return buildServiceFailure(t) && strings.HasPrefix(f.Infrastructure, t.Label+" failed to build ")
	})
}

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
	case len(file.Packages) == 0 || len(file.GlobalNames) == 0:
		return "has a " + name + " that names no packages or no global files, so a removed or global file could reach a target unseen"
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

// haltedExcuse says why the check cannot tell whether the bot uses a failed-targets.json that
// leaves out a test Bazel halted before testing and aborted (fileLeavesOut).
const haltedExcuse = "a test that Bazel halted before testing and aborted; the bot excuses such a test only when the part failed in build setup alone, " +
	"which the check does not read"

// fileLeavesOut returns a target that failed in part and that the part's failed-targets.json
// leaves out. The bot does not use such a file: it compares none of the part's failures with the
// base, so the second run runs each of them again (checkPartFailedTargets,
// internal/dispatch/mergebot/build_result.go:1087-1092 at 524814f048df, and causeOfFiles,
// cause.go:277-280). A target failed when its test summary is not PASSED or its build failed
// (build_result.go:552-555); one Bazel only aborted, kept from running, need not be listed, and
// the bot's writer lists none. A file that lists targets only need not list each one. The bot
// also excuses a test Bazel halted before testing and aborted when the part failed in build
// setup alone (build_result.go:968-978, 1016-1022 and 1064), which the check does not read: for
// such a test alone, excused is true.
func fileLeavesOut(part buildPartRead, file shadowFailedFile) (label string, excused bool) {
	if file.TargetsOnly || part.BEP == nil {
		return "", false
	}
	listed := map[string]bool{}
	for _, t := range file.Targets {
		listed[strings.TrimPrefix(t.Label, "@@")] = true
	}
	bep, halted := part.BEP, ""
	for _, label := range slices.Sorted(maps.Keys(bepStatuses(bep))) {
		status, buildFailed := bep.Tests[label].Status, slices.Contains(bep.BuildFailed, label)
		_, aborted := bep.Failed[label]
		switch {
		case listed[label] || !buildFailed && (status == "" || status == "PASSED"):
		case !buildFailed && aborted && status == "TOOL_HALTED_BEFORE_TESTING" && part.Exit != nil && *part.Exit == 1 && len(bep.BuildFailed) > 0:
			halted = cmp.Or(halted, label)
		default:
			return label, false
		}
	}
	return halted, halted != ""
}

// fileUncompared says why the bot compares none of the failures that a run's failed-targets.json
// lists with the base (causeOfFiles, internal/dispatch/mergebot/cause.go:276-352 at
// 524814f048df): the file is of another version, marks infrastructure, lists targets only, names
// no packages or no global files, or leaves out a target that failed in its part
// (fileLeavesOut). When the check cannot tell whether the bot compares the file, unsure says why.
func fileUncompared(part buildPartRead, file shadowFailedFile) (why, unsure string) {
	name := mergebot.FailedTargetsName
	switch {
	case file.Version != mergebot.FailedTargetsVersion:
		return fmt.Sprintf("its %s is version %d", name, file.Version), ""
	case file.Infrastructure != "" && !buildServiceMark(file):
		return fmt.Sprintf("its %s marks infrastructure %q", name, file.Infrastructure), ""
	case file.TargetsOnly:
		return "its " + name + " lists targets only", ""
	case len(file.Packages) == 0 || len(file.GlobalNames) == 0:
		return "its " + name + " names no packages or no global files", ""
	}
	switch label, excused := fileLeavesOut(part, file); {
	case label == "":
		return "", ""
	case excused:
		return "", fmt.Sprintf("part %s's %s leaves out %s, %s", part.Job, name, label, haltedExcuse)
	default:
		return fmt.Sprintf("its %s leaves out %s, which failed in the part", name, label), ""
	}
}

func checkFailedTargetStatuses(out *result, run string, parts []buildPartRead, files map[string]shadowFailedFile) {
	for _, part := range parts {
		for _, e := range files[part.Job].Targets {
			if status := bepStatus(part.BEP, e.Label); status != e.Status {
				out.unread("%s: part %s's %s gives %s status %s, but its BEP gives %s", run, part.Job, mergebot.FailedTargetsName, e.Label, e.Status, cmp.Or(status, "no status"))
			}
		}
	}
}

func (b shadowBase) baseEntries(label string, take func(shadowFailedFile) bool) []shadowFailedTarget {
	if b.recordless[label] {
		return nil
	}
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

func agreedBase(entries []shadowFailedTarget) bool {
	if len(entries) == 0 {
		return false
	}
	for _, e := range entries {
		if e.Status != "FAILED" || len(e.Records) != len(entries[0].Records) || !shadowSubMultiset(e.Records, entries[0].Records) {
			return false
		}
	}
	return true
}

type shadowEntry struct {
	shadowFailedTarget
	part    string
	options []string
}

type shadowUncompared struct{ part, why string }

// runEntries returns the failure records of a run's failed-targets.json files by target, and the
// targets whose failures the bot does not compare with the base, each with its part and why
// (fileUncompared). unsure says why the check cannot tell whether the bot compares a file.
func runEntries(parts []buildPartRead, files map[string]shadowFailedFile) (map[string][]shadowEntry, map[string]shadowUncompared, string) {
	entries, uncompared := map[string][]shadowEntry{}, map[string]shadowUncompared{}
	byJob := map[string]buildPartRead{}
	for _, part := range parts {
		byJob[part.Job] = part
	}
	unsure := ""
	for _, job := range slices.Sorted(maps.Keys(files)) {
		file := files[job]
		why, excused := fileUncompared(byJob[job], file)
		unsure = cmp.Or(unsure, excused)
		for _, t := range file.Targets {
			entries[t.Label] = append(entries[t.Label], shadowEntry{t, job, file.BazelOptions})
			if _, said := uncompared[t.Label]; why != "" && !said {
				uncompared[t.Label] = shadowUncompared{job, why}
			}
		}
	}
	return entries, uncompared, unsure
}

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

func (b shadowBase) trainMatches(label, status string, records []string) bool {
	base := b.baseEntries(label, everyFile)
	return b.status[label] == "FAILED" && status == "FAILED" && len(records) > 0 && agreedBase(base) && shadowSubMultiset(records, base[0].Records)
}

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

func bepStatuses(bep *bepRead) map[string]string {
	statuses := map[string]string{}
	if bep == nil {
		return statuses
	}
	for label := range bep.Tests {
		if status := bepStatus(bep, label); status != "" {
			statuses[label] = status
		}
	}
	for label := range bep.Failed {
		statuses[label] = bepStatus(bep, label)
	}
	return statuses
}

func runStatuses(parts []buildPartRead) map[string]string {
	statuses := map[string]string{}
	for _, part := range parts {
		maps.Copy(statuses, bepStatuses(part.BEP))
	}
	return statuses
}

func botFailedLabels(parts []buildPartRead) (labels []string, contradiction string, known bool) {
	failed := map[string]bool{}
	for _, part := range parts {
		if testedNothing(part) {
			continue
		}
		if part.Exit == nil || part.BEP == nil || !part.BEP.Complete {
			return nil, "", false
		}
		if part.BEP.Exit == nil {
			return nil, fmt.Sprintf("part %s's BEP records no exit", part.Job), false
		}
		if *part.BEP.Exit != *part.Exit {
			return nil, fmt.Sprintf("part %s's group.exit gives %d, but its BEP ends with exit %d", part.Job, *part.Exit, *part.BEP.Exit), false
		}
		notPassed := notPassedLabels(part.BEP)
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

func trainFailedLabels(part shadowTrainPart) []string {
	if part.BEP == nil || part.Exit == nil || *part.Exit != 1 && *part.Exit != 3 {
		return bepFailedLabels(part.BEP)
	}
	return notPassedLabels(part.BEP)
}

func notPassedLabels(bep *bepRead) []string {
	var labels []string
	for label, status := range bepStatuses(bep) {
		if _, unbuilt := bep.Failed[label]; unbuilt || status != "PASSED" {
			labels = append(labels, label)
		}
	}
	slices.Sort(labels)
	return labels
}

func recordless(label string, test bepTest) string {
	if test.Aborted {
		return "reports an attempt of " + label + " twice, or at a run, shard or attempt below 1"
	}
	for _, config := range slices.Sorted(maps.Keys(test.Attempts)) {
		switch a := test.Attempts[config]; {
		case len(a.Repeated) > 0:
			return fmt.Sprintf("repeats the %s of %s in configuration %s", strings.Join(a.Repeated, " and the "), label, config)
		case a.Runs == nil && a.Positions == 0:
			return fmt.Sprintf("builds %s in configuration %s, but holds no summary of it there", label, config)
		case a.Runs == nil:
			return fmt.Sprintf("holds %s of %s in configuration %s, but no summary of it there", countOf(a.Positions, "distinct attempt"), label, config)
		case a.Positions != *a.Runs || *a.Runs == 0:
			return fmt.Sprintf("holds %s of %s in configuration %s, but its summary counts %s", countOf(a.Positions, "distinct attempt"), label, config, countOf(*a.Runs, "run"))
		}
	}
	return ""
}

func countOf(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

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

func analyzeShadowStaging(out *result, r *buildShadowRecord, s shadowStaging, base shadowBase, queries shadowQueryJudge) *shadowAnalysis {
	a := &shadowAnalysis{s: s, firstStatus: map[string]string{}, firstMatch: map[string]bool{}}
	reads := map[int]shadowPushRead{}
	for _, read := range r.Pushes {
		if read.Staging == s.ID {
			reads[read.Push] = read
		}
	}
	// secondPushes are the pushes of the second run (isSecondRun), with or without a result.
	var pushes, accepted, secondPushes, seconds, firsts []buildPush
	for _, p := range s.Pushes {
		if p.Build != nil {
			pushes = append(pushes, p)
		}
	}
	slices.SortFunc(pushes, func(x, y buildPush) int { return cmp.Compare(x.N, y.N) })
	for _, p := range pushes {
		second := isSecondRun(p)
		if second {
			secondPushes = append(secondPushes, p)
		}
		if !acceptedBuild(p.Build) {
			continue
		}
		accepted = append(accepted, p)
		if second {
			seconds = append(seconds, p)
		} else {
			firsts = append(firsts, p)
		}
	}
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
		if s.EndedAt != nil && len(seconds) > 0 {
			out.fail("staging %s has an accepted second run, push %d, but no push that names no target has an accepted result", s.ID, seconds[0].N)
			return a
		}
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
	twice := map[string]bool{}
	for _, p := range secondPushes {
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
	namesText := func(names []string) string {
		if len(names) == 0 {
			return "no target"
		}
		return strings.Join(names, ", ")
	}
	if len(secondPushes) > 1 {
		want := sortedNamed(secondPushes[0])
		for _, p := range secondPushes[1:] {
			if got := sortedNamed(p); !slices.Equal(got, want) || !sameNamedOf(p.NamedOf, secondPushes[0].NamedOf) {
				out.fail("staging %s: push %d names %s of push %s, but push %d names %s of push %s", s.ID, p.N, namesText(got), namedOfText(p.NamedOf),
					secondPushes[0].N, namesText(want), namedOfText(secondPushes[0].NamedOf))
			}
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
	if ref == nil && len(secondPushes) > 0 {
		ref = &secondPushes[0]
	}
	switch {
	case ref == nil:
	case ref.NamedOf == nil:
		out.unread("staging %s: push %d is a second run, but names no first run (named_of)", s.ID, ref.N)
	case *ref.NamedOf != first.N:
		out.fail("staging %s: the second run names push %d as its first run, not push %d", s.ID, *ref.NamedOf, first.N)
	}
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
		}
		checkFailedTargetStatuses(out, "run "+pushRun(s.ID, first.N), firstRead.Evidence.Parts, firstRead.FailedTargets)
		var entries map[string][]shadowEntry
		var unsure string
		entries, uncompared, unsure = runEntries(firstRead.Evidence.Parts, firstRead.FailedTargets)
		if unsure != "" {
			out.unread("run %s/%d: %s, so the second run's target set is unknown", s.ID, first.N, unsure)
			setKnown = false
		}
		for _, part := range firstRead.Evidence.Parts {
			for _, label := range slices.Sorted(maps.Keys(part.BEP.Tests)) {
				if test := part.BEP.Tests[label]; test.Status == "FAILED" && len(test.Attempts) == 0 {
					out.unread("run %s/%d: part %s's recorded BEP holds no attempts of %s, so the target set is unknown", s.ID, first.N, part.Job, label)
					setKnown = false
					continue
				}
				why := recordless(label, part.BEP.Tests[label])
				if _, said := uncompared[label]; part.BEP.Tests[label].Status == "FAILED" && why != "" && !said {
					uncompared[label] = shadowUncompared{part.Job, "its BEP " + why + ", so the bot's writer gives it no failure records"}
				}
			}
		}
		for _, label := range a.firstFailed {
			_, skip := uncompared[label]
			a.firstMatch[label] = !skip && base.firstMatches(label, a.firstStatus[label], entries[label])
			if !a.firstMatch[label] {
				set = append(set, label)
			}
		}
	}
	if setKnown {
		switch {
		case len(secondPushes) == 0 && len(set) > 0:
			out.fail("the first run of staging %s failed with target set %s and has no second run", s.ID, strings.Join(set, ", "))
		case len(secondPushes) == 0:
		case len(set) == 0:
			out.fail("staging %s: push %d is a second run, but the first run left an empty target set", s.ID, secondPushes[0].N)
		case len(ref.Named) == 0:
			out.summary = append(out.summary, fmt.Sprintf("staging %s: the second run, push %d, repeats the whole run and names no test, as the bot does when the names of "+
				"its set %s do not fit in its command", s.ID, ref.N, strings.Join(set, ", ")))
		default:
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
	switch {
	case len(secondPushes) == 0:
		a.left, a.leftKnown = set, setKnown
	case counted == nil:
		out.unread("staging %s: no push of the second run has an accepted result, so its tests are unread", s.ID)
	case !known[counted.N]:
	default:
		read := reads[counted.N]
		parts := read.Evidence.Parts
		a.secondStatus = runStatuses(parts)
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
		// A second run that names no test repeats the whole run: the run rules check that it
		// tested each test of //... (checkShadowPush).
		for _, label := range slices.Sorted(maps.Keys(a.secondStatus)) {
			if len(counted.Named) > 0 && !slices.Contains(counted.Named, label) {
				out.fail("staging %s: the second run tested %s outside its set", s.ID, label)
			}
		}
		for _, label := range sortedNamed(*counted) {
			if a.secondStatus[label] == "" && (testsRead || !builtOnly[label]) {
				out.fail("staging %s: the second run has no result of %s of its set", s.ID, label)
			}
		}
		// The bot compares the second run's failures with the pinned base again and leaves out
		// those that match it (runCause, internal/dispatch/mergebot/build_cause.go:169 and 238-242
		// at 524814f048df), through the second run's own failed-targets.json files.
		a.left, a.leftKnown = failed[counted.N], true
		if base.known {
			entries, uncompared, unsure := runEntries(parts, read.FailedTargets)
			if unsure != "" {
				out.unread("run %s/%d: %s, so the failed tests left after the second run are unknown", s.ID, counted.N, unsure)
				a.leftKnown = false
			}
			a.left = slices.DeleteFunc(slices.Clone(a.left), func(label string) bool {
				_, skip := uncompared[label]
				return !skip && base.firstMatches(label, a.secondStatus[label], entries[label])
			})
		}
	}
	return a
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

// checkPlantedMembers fails a planted staging of fewer than two different pull requests: with one,
// the bot's refusal cannot show that it finds the member that broke the group.
func checkPlantedMembers(out *result, s shadowStaging) {
	in := map[int]bool{}
	for _, m := range s.Members {
		in[m.Number] = true
	}
	if len(in) >= 2 {
		return
	}
	held := "no pull request"
	if len(in) == 1 {
		held = listed(slices.Sorted(maps.Keys(in)))
	}
	out.fail("the planted staging %s holds %s; it must hold at least two pull requests, so that the bot shows which member broke the group", s.ID, held)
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

func checkShadowTrain(out *result, r *buildShadowRecord, a *shadowAnalysis, base shadowBase, queries shadowQueryJudge) {
	stop := false
	for _, part := range r.Train {
		if part.ReadError != "" {
			out.unread("train run %s was not read: %s", part.URL, part.ReadError)
			tested := []string{part.Commit}
			if part.BEP != nil && part.BEP.Commit != part.Commit {
				tested = append(tested, part.BEP.Commit)
			}
			for _, commit := range tested {
				if commit != "" && commit != a.s.SHA {
					out.fail("train run %s tested %s, not the staging commit %s", part.URL, commit, a.s.SHA)
				}
			}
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
	undeclared := false
	for _, part := range r.Train {
		if part.BEP == nil || !part.BEP.Complete {
			continue
		}
		results := bepStatuses(part.BEP)
		for _, label := range slices.Sorted(maps.Keys(results)) {
			if !slices.Contains(part.Labels, label) {
				out.fail("train part %s has a result for %s, which it does not declare", part.URL, label)
				undeclared = true
			}
		}
		for _, label := range part.Labels {
			if _, result := results[label]; isTest[label] && !result {
				out.fail("train part %s has no result for its %s", part.URL, label)
				undeclared = true
			}
		}
	}
	if undeclared {
		return
	}
	noResult := false
	for _, part := range r.Train {
		failed := trainFailedLabels(part)
		switch {
		case part.Exit == nil:
			out.unread("train part %s records no exit, so it has no result", part.URL)
		case part.BEP == nil || !part.BEP.Complete || *part.Exit != 0 && *part.Exit != 1 && *part.Exit != 3:
			out.unread("train part %s ended with exit %d and no result", part.URL, *part.Exit)
		case part.BEP.Exit == nil:
			out.unread("train part %s: its BEP records no exit, so it has no result", part.URL)
		case *part.BEP.Exit != *part.Exit:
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
		for label, s := range bepStatuses(part.BEP) {
			where[label] = append(where[label], part.URL)
			status[label] = s
		}
	}
	duplicate := false
	for _, label := range slices.Sorted(maps.Keys(where)) {
		if len(where[label]) > 1 {
			out.fail("the train's full run has results of %s in %d parts", label, len(where[label]))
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
			out.unread("the train's full run: no read part tested %s, a test of //...; a --train-run may be missing", t.Label)
			return
		}
	}
	var trainFailed []string
	records := map[string][]string{}
	missing := false
	for _, part := range r.Train {
		for _, label := range trainFailedLabels(part) {
			trainFailed = append(trainFailed, label)
			if status[label] != "FAILED" {
				continue
			}
			if len(part.BEP.Tests[label].Attempts) == 0 {
				out.unread("train part %s: its recorded BEP holds no attempts of %s, so the check cannot tell whether %s has failure records", part.URL, label, label)
				missing = true
				continue
			}
			if why := recordless(label, part.BEP.Tests[label]); why != "" {
				out.summary = append(out.summary, fmt.Sprintf("train part %s: its BEP %s, so, like the bot's writer, the check reads no failure records of %s", part.URL, why, label))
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
	if missing || !base.known && len(trainFailed) > 0 {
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
	counted := base.trainWhy == "" || len(trainFailed) == 0
	if counted {
		out.summary = append(out.summary, fmt.Sprintf("the train's full run gives %s: new failures %s", trainVerdict, joinedOrNone(newFailures)))
	} else {
		out.unread("%s", base.trainWhy)
	}
	rows := map[string]bool{}
	for _, labels := range [][]string{a.firstFailed, slices.Collect(maps.Keys(a.secondStatus)), trainFailed} {
		for _, label := range labels {
			rows[label] = true
		}
	}
	or := func(s string) string { return cmp.Or(strings.ToLower(s), "not run") }
	for _, label := range slices.Sorted(maps.Keys(rows)) {
		match := "no"
		if a.firstMatch[label] || trainMatch[label] {
			match = "yes"
		}
		out.summary = append(out.summary, fmt.Sprintf("%s: first run %s, second run %s, train %s, base match %s", label, or(a.firstStatus[label]), or(a.secondStatus[label]), or(status[label]), match))
	}
	if !counted || a.verdict == "" {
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

func shadowLabelsLess(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(label string) bool { return slices.Contains(b, label) })
}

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
