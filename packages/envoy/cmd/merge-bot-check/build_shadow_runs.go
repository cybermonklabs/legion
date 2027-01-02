package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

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

func readFailedTargets(ctx context.Context, cmd commandRunner, root string, build *buildService, parts []buildPartRead) (map[string]shadowFailedFile, error) {
	jobs := map[string]buildJob{}
	for _, job := range build.Jobs {
		jobs[job.Name] = job
	}
	read := map[string]shadowFailedFile{}
	for _, part := range parts {
		job, ok := jobs[part.Job]
		if !ok || !partFailed(part) {
			continue
		}
		i := slices.IndexFunc(job.Objects, func(o buildObject) bool { return o.Name == mergebot.FailedTargetsName })
		if i < 0 {
			continue
		}
		b, err := fetchJobObject(ctx, cmd, root, "part "+job.Name, job, job.Objects[i])
		if err != nil {
			return read, err
		}
		file, g := decodeStrict[shadowFailedFile]("part "+job.Name+" "+mergebot.FailedTargetsName, b, false)
		if len(g) != 0 {
			return read, buildReadError(g)
		}
		read[part.Job] = file
	}
	return read, nil
}

func (c *apiClient) readShadowPush(ctx context.Context, cmd commandRunner, o options, s shadowStaging, p buildPush, queries shadowQueries, reports map[string][]targetReportBatch) shadowPushRead {
	read := shadowPushRead{Staging: s.ID, Push: p.N, Evidence: &buildEvidence{}}
	var err error
	if read.Actions, err = c.refRuns(ctx, o.repo, strings.TrimPrefix(p.Ref, "refs/heads/")); err != nil {
		read.Actions, read.ActionsError = nil, err.Error()
	}
	var names []string
	for _, job := range p.Build.Jobs {
		if job.Name != "" {
			names = append(names, job.Name)
		}
	}
	if len(names) > 0 {
		if read.Evidence.Audit, err = collectBuildAuditCreates(ctx, cmd, o, names, s.StartedAt); err != nil {
			read.Evidence.Audit, read.AuditError = nil, err.Error()
		}
	}
	if !acceptedBuild(p.Build) {
		return read
	}
	if err := readShadowParts(ctx, cmd, o, s, p, &read); err != nil {
		read.ReadError = err.Error()
	}
	if read.Query, read.QueryRun, err = queries.read(o.queryDir, s.SHA); err != nil {
		read.Query, read.QueryRun, read.QueryError = nil, nil, err.Error()
	}
	batches, done := reports[s.SHA]
	if !done {
		raw, err := c.dispatchTargetReportsRaw(ctx, o.repo, s.SHA)
		if err != nil {
			read.BatchesError = err.Error()
			return read
		}
		var g gaps
		if batches, g = readTargetReports("Dispatch target reports at "+s.SHA, raw); len(g) != 0 {
			read.BatchesError = buildReadError(g).Error()
			return read
		}
		reports[s.SHA] = batches
	}
	read.Batches = batches
	return read
}

func readShadowParts(ctx context.Context, cmd commandRunner, o options, s shadowStaging, p buildPush, read *shadowPushRead) error {
	if err := readBuildEvidence(ctx, cmd, o, s.StartedAt, p.Build, evidenceReads{exitAndBase: true, testXML: true, keepGoing: true, plan: true}, read.Evidence); err != nil {
		return err
	}
	var err error
	if read.FailedTargets, err = readFailedTargets(ctx, cmd, o.objects, p.Build, read.Evidence.Parts); err != nil || !stagingCommit(s.BaseSHA) {
		return err
	}
	read.BaseFiles, err = hashBaseFiles(ctx, cmd, s.BaseSHA, read.Evidence.Parts)
	return err
}

type shadowQueries map[string]shadowQueryRead

type shadowQueryRead struct {
	query []queryTarget
	run   *queryRun
	err   error
}

func (q shadowQueries) read(dir, commit string) ([]queryTarget, *queryRun, error) {
	read, done := q[commit]
	if !done {
		read.query, read.run, read.err = readShadowQuery(dir, commit)
		q[commit] = read
	}
	return read.query, read.run, read.err
}

func readShadowQuery(dir, commit string) ([]queryTarget, *queryRun, error) {
	if !buildCommit(commit) {
		return nil, nil, nil
	}
	list, record := filepath.Join(dir, commit+".jsonl"), filepath.Join(dir, commit+".json")
	for _, name := range []string{list, record} {
		if _, err := os.Stat(name); errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil
		}
	}
	query, err := readQueryFile(list)
	if err != nil {
		return nil, nil, err
	}
	run, err := readBuildQueryRun(record)
	return query, run, err
}
