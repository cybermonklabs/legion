package main

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// shadowStagings reads Dispatch's stagings of the shadowDays UTC days that end on the day of the
// read, and keeps the stagings at the --group and --planted commits. A day whose read fails is
// recorded with its error. It gives every staging that the read days list, each once, for the
// runs of main they list (shadowMainRuns).
func (c *apiClient) shadowStagings(ctx context.Context, r *buildShadowRecord) []shadowStaging {
	r.StagingDays, r.Stagings = []string{}, []shadowStaging{}
	var listed []shadowStaging
	seen := map[string]bool{}
	for i := range shadowDays {
		date := utcDay(r.ReadAt).AddDate(0, 0, -i).Format(time.DateOnly)
		rows, err := c.shadowStagingDay(ctx, r.Repo, date)
		if err != nil {
			if r.StagingDayErrors == nil {
				r.StagingDayErrors = map[string]string{}
			}
			r.StagingDayErrors[date] = err.Error()
			continue
		}
		r.StagingDays = append(r.StagingDays, date)
		for _, s := range rows {
			if !seen[s.ID] {
				seen[s.ID] = true
				listed = append(listed, s)
			}
		}
	}
	for _, s := range listed {
		if s.SHA == r.Group || s.SHA == r.Planted {
			s.MainRuns = nil
			r.Stagings = append(r.Stagings, s)
		}
	}
	return listed
}

// shadowStagingDay reads Dispatch's stagings that started on one UTC day.
func (c *apiClient) shadowStagingDay(ctx context.Context, repo, date string) ([]shadowStaging, error) {
	raw, err := c.dispatchDayRaw(ctx, "staging", repo, date)
	if err != nil {
		return nil, err
	}
	rows, g := readStagingRows("Dispatch staging for "+date, raw, func(s shadowStaging) string { return s.ID })
	if len(g) != 0 {
		return nil, buildReadError(g)
	}
	for i := range rows {
		rows[i].Tester = stagingTester(rows[i].Tester)
	}
	return rows, nil
}

// shadowMainRuns reads the runs of main at the base of each kept staging. A staging lists the
// runs of main it launched after its landing, and it ends at or after the merge that made the
// base, so on or after the day of the base commit's committer date. For each base, the check reads
// that date from GitHub and Dispatch's stagings that ended on each UTC day from that date's
// through the read's. It keeps every run of main at a base that those stagings or the listed ones
// list, each staging once. A read that fails is recorded with its error, and the check reads that
// base's runs as unread.
func (c *apiClient) shadowMainRuns(ctx context.Context, r *buildShadowRecord, listed []shadowStaging) {
	listed = slices.Clone(listed)
	seen, bases := map[string]bool{}, map[string]bool{}
	for _, s := range listed {
		seen[s.ID] = true
	}
	for _, s := range r.Stagings {
		// A base that is no full commit names no commit to read; the check says so once.
		if bases[s.BaseSHA] || !stagingCommit(s.BaseSHA) {
			continue
		}
		bases[s.BaseSHA] = true
		read, ended := c.readBaseCommit(ctx, r, s.BaseSHA)
		r.BaseCommits = append(r.BaseCommits, read)
		for _, e := range ended {
			if !seen[e.ID] {
				seen[e.ID] = true
				listed = append(listed, e)
			}
		}
	}
	for _, s := range listed {
		for _, run := range s.MainRuns {
			if bases[run.Commit] {
				r.MainRuns = append(r.MainRuns, shadowMainRun{Staging: s.ID, Run: run})
			}
		}
	}
}

// readBaseCommit reads a base commit's committer date from GitHub, then Dispatch's stagings
// that ended on each UTC day from that date's through the read's. Each staging a day lists must
// have ended on that day: a list that ignores by=ended is no list of the stagings that ended.
func (c *apiClient) readBaseCommit(ctx context.Context, r *buildShadowRecord, commit string) (shadowBaseCommitRead, []shadowStaging) {
	read := shadowBaseCommitRead{Commit: commit, Days: []string{}}
	var got struct {
		Commit struct {
			Committer struct {
				Date time.Time `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
	}
	if err := c.get(ctx, "/repos/"+r.Repo+"/commits/"+url.PathEscape(commit), &got); err != nil {
		read.ReadError = err.Error()
		return read, nil
	}
	if got.Commit.Committer.Date.IsZero() {
		read.ReadError = "GitHub gives commit " + commit + " no committer date"
		return read, nil
	}
	date := got.Commit.Committer.Date.UTC()
	if date.After(r.ReadAt) {
		read.ReadError = fmt.Sprintf("GitHub dates the base commit at %s, after the read at %s", date.Format(time.RFC3339), r.ReadAt.UTC().Format(time.RFC3339))
		return read, nil
	}
	read.CommittedAt = &date
	var ended []shadowStaging
	for d := utcDay(date); !d.After(utcDay(r.ReadAt)); d = d.AddDate(0, 0, 1) {
		day := d.Format(time.DateOnly)
		raw, err := c.dispatchRaw(ctx, "merge-bot/staging", url.Values{"repo": {r.Repo}, "day": {day}, "by": {"ended"}})
		if err != nil {
			read.ReadError = err.Error()
			return read, ended
		}
		source := "Dispatch stagings that ended on " + day
		rows, g := readStagingRows(source, raw, func(s shadowStaging) string { return s.ID })
		if len(g) != 0 {
			read.ReadError = buildReadError(g).Error()
			return read, ended
		}
		for _, s := range rows {
			switch {
			case s.EndedAt == nil:
				read.ReadError = fmt.Sprintf("%s list staging %s, which has not ended", source, s.ID)
			case s.EndedAt.UTC().Format(time.DateOnly) != day:
				read.ReadError = fmt.Sprintf("%s list staging %s, which ended at %s", source, s.ID, s.EndedAt.UTC().Format(time.RFC3339))
			default:
				continue
			}
			return read, ended
		}
		read.Days = append(read.Days, day)
		ended = append(ended, rows...)
	}
	return read, ended
}

// shadowGroupDays are the days whose groups hold a staging's group: the day before its start, as
// a group formed before midnight can stage after it, and the day of its start.
func shadowGroupDays(s shadowStaging) []string {
	start := utcDay(s.StartedAt)
	return []string{start.AddDate(0, 0, -1).Format(time.DateOnly), start.Format(time.DateOnly)}
}

// shadowGroups reads Dispatch's groups of each staging's group days, each day once.
func (c *apiClient) shadowGroups(ctx context.Context, repo string, stagings []shadowStaging) ([]shadowGroup, error) {
	days := map[string]bool{}
	for _, s := range stagings {
		for _, day := range shadowGroupDays(s) {
			days[day] = true
		}
	}
	groups, seen := []shadowGroup{}, map[string]bool{}
	for _, date := range slices.Sorted(maps.Keys(days)) {
		raw, err := c.dispatchDayRaw(ctx, "groups", repo, date)
		if err != nil {
			return nil, err
		}
		view, g := decodeStrict[struct {
			Groups []shadowGroup `json:"groups"`
		}]("Dispatch groups for "+date, raw, false)
		if len(g) != 0 {
			return nil, buildReadError(g)
		}
		for _, group := range view.Groups {
			if !seen[group.ID] {
				seen[group.ID] = true
				groups = append(groups, group)
			}
		}
	}
	return groups, nil
}

func (c *apiClient) shadowJournal(ctx context.Context, repo string, from, through time.Time) ([]dispatchJournalEntry, error) {
	entries := []dispatchJournalEntry{}
	for d := from; !d.After(through); d = d.AddDate(0, 0, 1) {
		date := d.Format(time.DateOnly)
		raw, err := c.dispatchDayRaw(ctx, "journal", repo, date)
		if err != nil {
			return nil, err
		}
		rows, g := readDispatchJournal("Dispatch merge journal of "+repo+" for "+date, raw)
		if len(g) != 0 {
			return nil, buildReadError(g)
		}
		entries = append(entries, rows...)
	}
	return entries, nil
}

func (c *apiClient) mergeBotRuns(ctx context.Context, repo, head string) ([]shadowCheckRun, error) {
	query := url.Values{"check_name": {checknames.MergeBotCheck}, "filter": {"all"}}
	path := "/repos/" + repo + "/commits/" + url.PathEscape(head) + "/check-runs?" + query.Encode()
	read, err := c.readListPages(ctx, listRead{source: checknames.MergeBotCheck + " check runs at " + head, key: "check_runs", limit: githubResultLimit}, path)
	if err != nil {
		return nil, err
	}
	runs, g := listRows[shadowCheckRun](read, false)
	if len(g) != 0 {
		return nil, buildReadError(g)
	}
	return runs, nil
}

// windowActionsRuns lists every GitHub Actions run created from since to until, whatever its
// branch or event. A slice of the window that reaches GitHub's 1000-result limit is read again
// as two halves. GitHub's created range is inclusive and to the second, so it runs from the second
// that holds since to the second that holds the last instant before until.
func (c *apiClient) windowActionsRuns(ctx context.Context, repo string, since, until time.Time) ([]shadowWindowRun, error) {
	first, last := since.Truncate(time.Second), until.Add(-time.Nanosecond).Truncate(time.Second)
	if !until.After(since) || last.Before(first) {
		return []shadowWindowRun{}, nil
	}
	created := first.UTC().Format(time.RFC3339) + ".." + last.UTC().Format(time.RFC3339)
	path := "/repos/" + repo + "/actions/runs?" + url.Values{"created": {created}}.Encode()
	pages, err := c.readListPages(ctx, listRead{source: "workflow runs created " + created, key: "workflow_runs", limit: githubResultLimit}, path)
	if err != nil {
		return nil, err
	}
	if pages.Total != nil && *pages.Total >= githubResultLimit {
		mid := since.Add(until.Sub(since) / 2).Truncate(time.Second)
		if !mid.After(since) {
			return nil, fmt.Errorf("GitHub %s: total_count is %d, at GitHub's %d-result limit within one second", pages.Source, *pages.Total, githubResultLimit)
		}
		first, err := c.windowActionsRuns(ctx, repo, since, mid)
		if err != nil {
			return nil, err
		}
		second, err := c.windowActionsRuns(ctx, repo, mid, until)
		return append(first, second...), err
	}
	runs, g := listRows[shadowWindowRun](pages, false)
	if len(g) != 0 {
		return nil, buildReadError(g)
	}
	for _, run := range runs {
		if run.ID <= 0 || run.Path == "" {
			return nil, fmt.Errorf("GitHub %s: an Actions run has no ID or workflow path", pages.Source)
		}
	}
	return runs, nil
}

// acceptedBuild reports whether Dispatch accepted a run's result: passed or failed.
func acceptedBuild(b *buildService) bool {
	return b != nil && b.Result != nil && (b.Result.Outcome == "passed" || b.Result.Outcome == "failed")
}

// bepFailedLabels are the labels a BEP gives as failed: a test whose status is not PASSED or
// FLAKY, and a target Bazel did not build.
func bepFailedLabels(bep *bepRead) []string {
	if bep == nil {
		return nil
	}
	var failed []string
	for label, status := range bepStatuses(bep) {
		if _, unbuilt := bep.Failed[label]; unbuilt || status != "PASSED" && status != "FLAKY" {
			failed = append(failed, label)
		}
	}
	slices.Sort(failed)
	return failed
}

// partFailed reports whether a part failed: a Bazel exit other than 0, save a passed part that
// only builds targets, or a failed label.
func partFailed(part buildPartRead) bool {
	return part.Exit != nil && *part.Exit != 0 && !passedBuildOnly(part) || len(bepFailedLabels(part.BEP)) > 0
}

// readFailedTargets reads the failed-targets.json of each failed part that lists one, by the
// part's Job. A failed part that lists none has no entry.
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
		b, err := fetchJobObject(ctx, cmd, root, job, job.Objects[i])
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

// readShadowPush reads a push's witnesses, each on its own: the Actions runs on its branch, the
// audit rows of its Jobs and, with an accepted result, its parts with their failed-targets.json
// files and the base files they staged, the list of //... at the staging commit, and Dispatch's
// target reports there. A read that fails is recorded with its error, and the others still run.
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

// readShadowParts reads an accepted push's parts, the failed-targets.json of each failed part, and
// the base files the parts staged, at a base that is a full commit.
func readShadowParts(ctx context.Context, cmd commandRunner, o options, s shadowStaging, p buildPush, read *shadowPushRead) error {
	if err := readBuildEvidence(ctx, cmd, o, s.StartedAt, p.Build, evidenceReads{exitAndBase: true, testXML: true}, read.Evidence); err != nil {
		return err
	}
	var err error
	if read.FailedTargets, err = readFailedTargets(ctx, cmd, o.objects, p.Build, read.Evidence.Parts); err != nil || !stagingCommit(s.BaseSHA) {
		return err
	}
	read.BaseFiles, err = hashBaseFiles(ctx, cmd, s.BaseSHA, read.Evidence.Parts)
	return err
}

// shadowQueries holds the read of the list of //... at each commit, so that each is read once.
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

// readShadowQuery reads the independent list of //... at a staging commit. A commit with no files in
// the directory has no list, and the run's coverage reads UNKNOWN.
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

// acceptedMainRuns are the runs of main at commit with an accepted result, passed or failed.
func acceptedMainRuns(runs []shadowMainRun, commit string) []buildMainRead {
	var accepted []buildMainRead
	for _, m := range runs {
		if m.Run.Commit == commit && acceptedBuild(m.Run.Build) {
			accepted = append(accepted, m.Run)
		}
	}
	return accepted
}

// shadowDecisionTime is when the bot computed a staging's target set, the last time a run of main
// at its base can count: the intent of its first push that names targets, or else the staging's
// end, or else the read.
func shadowDecisionTime(s shadowStaging, readAt time.Time) time.Time {
	first := -1
	for i, p := range s.Pushes {
		if len(p.Named) > 0 && (first < 0 || p.N < s.Pushes[first].N) {
			first = i
		}
	}
	switch {
	case first >= 0:
		return s.Pushes[first].IntendedAt
	case s.EndedAt != nil:
		return *s.EndedAt
	}
	return readAt
}

// countedMainRuns are the runs of main at base whose accepted result Dispatch recorded by at, as
// the bot reads them when it computes a target set. untimed reports an accepted run whose result
// has no time, which may or may not count.
func countedMainRuns(runs []shadowMainRun, base string, at time.Time) (counted []buildMainRead, untimed bool) {
	for _, run := range acceptedMainRuns(runs, base) {
		switch recorded := run.Build.Result.RecordedAt; {
		case recorded == nil:
			untimed = true
		case !recorded.After(at):
			counted = append(counted, run)
		}
	}
	return counted, untimed
}

// mainRunKey names a run of main by its first Job.
func mainRunKey(run buildMainRead) string {
	if run.Build == nil || len(run.Build.Jobs) == 0 {
		return ""
	}
	return run.Build.Jobs[0].Name
}

// readShadowBases reads, for each staging, the one run of main at its base that counts for it
// (countedMainRuns): its parts and the failed-targets.json of each failed part, each run once. A
// staging with no such run, or with two or more, reads none: like the bot, which takes exactly one,
// the check reads no failure records there. A read that fails is recorded with its error.
func readShadowBases(ctx context.Context, cmd commandRunner, o options, r *buildShadowRecord, stagings []shadowStaging) []shadowBaseRead {
	reads, done := []shadowBaseRead{}, map[string]bool{}
	for _, s := range stagings {
		if !stagingCommit(s.BaseSHA) {
			continue
		}
		runs, untimed := countedMainRuns(r.MainRuns, s.BaseSHA, shadowDecisionTime(s, r.ReadAt))
		if untimed || len(runs) != 1 {
			continue
		}
		read := shadowBaseRead{Commit: s.BaseSHA, Run: mainRunKey(runs[0])}
		if done[read.Commit+" "+read.Run] {
			continue
		}
		done[read.Commit+" "+read.Run] = true
		e := buildEvidence{}
		err := readBuildEvidence(ctx, cmd, o, s.StartedAt, runs[0].Build, evidenceReads{exitAndBase: true}, &e)
		read.Parts = e.Parts
		if err == nil {
			read.FailedTargets, err = readFailedTargets(ctx, cmd, o.objects, runs[0].Build, e.Parts)
		}
		if err != nil {
			read.ReadError = err.Error()
		}
		reads = append(reads, read)
	}
	return reads
}

// trainRunRecord is the run record of a part of the train's full run, as the runner writes it.
type trainRunRecord struct {
	TestRun *struct {
		Commit   string   `json:"commit"`
		Labels   []string `json:"labels"`
		Exit     *int     `json:"exit"`
		Evidence *struct {
			Object string `json:"object"`
			SHA256 string `json:"sha256"`
		} `json:"evidence"`
	} `json:"test_run"`
}

// readTrainPart reads a part of the train's full run: its run-record.json, the archive its evidence
// names, held to its SHA-256, the archive's ordinary/bep.json, and the failure records of each
// test whose status is FAILED, from the logs of its FAILED results (trainFailedLogs). query gives
// each test's rule class. A read that fails is recorded with its error.
func readTrainPart(ctx context.Context, cmd commandRunner, at string, query []queryTarget) shadowTrainPart {
	part := shadowTrainPart{URL: at}
	unread := func(err error) shadowTrainPart {
		part.ReadError = err.Error()
		return part
	}
	raw, err := cmd(ctx, "gcloud", "storage", "cat", at)
	if err != nil {
		return unread(err)
	}
	record, g := decodeStrict[trainRunRecord]("its run record", raw, false)
	switch {
	case len(g) != 0:
		return unread(buildReadError(g))
	case record.TestRun == nil:
		return unread(errors.New("its run record holds no test_run"))
	case record.TestRun.Evidence == nil || !validBuildObjects(record.TestRun.Evidence.Object) || len(record.TestRun.Evidence.SHA256) != sha256.Size*2:
		return unread(errors.New("its run record names no gs:// evidence object with a SHA-256"))
	}
	run := record.TestRun
	part.Commit, part.Exit = run.Commit, run.Exit
	// The run record names labels as Bazel does; @@ names the main repository, as in BEP and
	// query labels.
	for _, label := range run.Labels {
		part.Labels = append(part.Labels, strings.TrimPrefix(label, "@@"))
	}
	part.Object, part.SHA256 = run.Evidence.Object, run.Evidence.SHA256
	archive, err := cmd(ctx, "gcloud", "storage", "cat", part.Object)
	if err != nil {
		return unread(fmt.Errorf("its archive %s was not read: %w", part.Object, err))
	}
	if sum := sha256.Sum256(archive); hex.EncodeToString(sum[:]) != part.SHA256 {
		return unread(fmt.Errorf("its archive %s has SHA-256 %s, not %s as its run record gives", part.Object, hex.EncodeToString(sum[:]), part.SHA256))
	}
	const bepMember = "ordinary/bep.json"
	members, err := trainArchiveMembers(archive, func(name string) bool { return name == bepMember })
	if err != nil {
		return unread(fmt.Errorf("its archive %s was not read: %w", part.Object, err))
	}
	events, ok := members[bepMember]
	if !ok {
		return unread(fmt.Errorf("its archive %s holds no %s", part.Object, bepMember))
	}
	bep, err := readBEP(bytes.NewReader(events))
	if err != nil {
		return unread(fmt.Errorf("its archive's %s: %w", bepMember, err))
	}
	part.BEP, part.Workspace = &bep, bepWorkspace(events)
	results, err := trainFailedLogs(events)
	if err != nil {
		return unread(fmt.Errorf("its archive's %s: %w", bepMember, err))
	}
	// The logs of a test are read only when each FAILED result of it names one; a test with a
	// FAILED result that names none has no records, and the check reads it UNKNOWN.
	read := map[string][]trainFailedLog{}
	wanted := map[string]bool{}
	for _, label := range bepFailedLabels(&bep) {
		logs := results[label]
		if bep.Tests[label].Status != "FAILED" || len(logs) == 0 || slices.ContainsFunc(logs, func(l trainFailedLog) bool { return l.Member == "" }) {
			continue
		}
		read[label] = logs
		for _, l := range logs {
			wanted[l.Member] = true
		}
	}
	if members, err = trainArchiveMembers(archive, func(name string) bool { return wanted[name] }); err != nil {
		return unread(fmt.Errorf("its archive %s was not read: %w", part.Object, err))
	}
	rules := map[string]queryTarget{}
	for _, target := range query {
		rules[target.Label] = target
	}
	dir, err := os.MkdirTemp("", "build-shadow-train-")
	if err != nil {
		return unread(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	part.Logs, part.Records = map[string][]string{}, map[string][]string{}
	for i, label := range slices.Sorted(maps.Keys(read)) {
		// As the bot's failed-targets.json joins them (readTargetFailureRecords): the records of
		// each log in turn, and none for the test when a log gives none or the logs together pass
		// the size limit.
		records, size, whole := []string{}, 0, true
		for j, l := range read[label] {
			data, ok := members[l.Member]
			if !ok {
				return unread(fmt.Errorf("its archive %s lacks %s, the test.log of the FAILED result %s of %s", part.Object, l.Member, l.Place(), label))
			}
			part.Logs[label] = append(part.Logs[label], l.Member)
			size += len(data)
			stem := filepath.Join(dir, strconv.Itoa(i)+"-"+strconv.Itoa(j))
			if err := os.WriteFile(stem+".log", data, 0o600); err != nil {
				return unread(err)
			}
			fromLog, _ := readFailureRecords(stem, part.Workspace, label, rules[label].Class, rules[label].Tags)
			if len(fromLog) == 0 || size > failedTargetLogLimit {
				whole = false
			}
			records = append(records, fromLog...)
		}
		if !whole {
			records = []string{}
		}
		part.Records[label] = records
	}
	return part
}

// bepWorkspace is the workspace directory a BEP's started event names, "" where it names none.
func bepWorkspace(events []byte) string {
	for line := range bytes.Lines(events) {
		var e struct {
			Started *struct {
				WorkspaceDirectory string `json:"workspaceDirectory"`
			} `json:"started"`
		}
		if json.Unmarshal(line, &e) == nil && e.Started != nil {
			return e.Started.WorkspaceDirectory
		}
	}
	return ""
}

// trainFailedLog is a FAILED test result of a train part's BEP and the archive member of the
// test.log its testActionOutput names, "" when it names none, or more than one, or one outside a
// testlogs directory.
type trainFailedLog struct {
	Config              string
	Run, Shard, Attempt int
	Member              string
}

// Place names the result as its run, shard and attempt.
func (l trainFailedLog) Place() string {
	return fmt.Sprintf("run %d shard %d attempt %d", l.Run, l.Shard, l.Attempt)
}

// trainFailedLogs lists, by label, each test result of a BEP whose status is FAILED, of any run,
// shard or attempt, in the order of configuration, run, shard and attempt: as the bot's
// failed_targets.sh (write_failed_logs) takes the logs of a failed target, a result of another
// status adds no log, and an earlier attempt that failed adds its log under test_attempts/. The
// runner keeps the file a result names at ordinary/testlogs/ and its path below testlogs/.
func trainFailedLogs(events []byte) (map[string][]trainFailedLog, error) {
	type output struct {
		Name string `json:"name"`
		URI  string `json:"uri"`
	}
	type event struct {
		ID struct {
			TestResult *struct {
				Label         string `json:"label"`
				Run           int    `json:"run"`
				Shard         int    `json:"shard"`
				Attempt       int    `json:"attempt"`
				Configuration struct {
					ID string `json:"id"`
				} `json:"configuration"`
			} `json:"testResult"`
		} `json:"id"`
		TestResult *struct {
			Status           string   `json:"status"`
			TestActionOutput []output `json:"testActionOutput"`
		} `json:"testResult"`
	}
	logs := map[string][]trainFailedLog{}
	for line := range bytes.Lines(events) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e event
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, err
		}
		id := e.ID.TestResult
		if id == nil || e.TestResult == nil || e.TestResult.Status != "FAILED" {
			continue
		}
		l := trainFailedLog{Config: id.Configuration.ID, Run: id.Run, Shard: id.Shard, Attempt: id.Attempt}
		var named []string
		for _, o := range e.TestResult.TestActionOutput {
			if o.Name == "test.log" {
				named = append(named, o.URI)
			}
		}
		if len(named) == 1 {
			l.Member = trainLogMember(named[0])
		}
		label := strings.TrimPrefix(id.Label, "@@")
		logs[label] = append(logs[label], l)
	}
	for _, list := range logs {
		slices.SortFunc(list, func(a, b trainFailedLog) int {
			return cmp.Or(strings.Compare(a.Config, b.Config), cmp.Compare(a.Run, b.Run), cmp.Compare(a.Shard, b.Shard), cmp.Compare(a.Attempt, b.Attempt))
		})
	}
	return logs, nil
}

// trainLogMember is the archive member the runner keeps a test output at: ordinary/testlogs/ and
// the file URI's path below its first testlogs/ (retained_output_member), or "" for a URI that is
// no local path under a testlogs directory.
func trainLogMember(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || u.Host != "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	_, below, found := strings.Cut(u.Path, "/testlogs/")
	if !found || below == "" || path.Clean(below) != below || strings.HasPrefix(below, "../") {
		return ""
	}
	return "ordinary/testlogs/" + below
}

// trainArchiveMembers reads the regular members of a gzipped tar archive that want names, by
// their names without a leading ./.
func trainArchiveMembers(archive []byte, want func(string) bool) (map[string][]byte, error) {
	zipped, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	members := map[string][]byte{}
	files := tar.NewReader(zipped)
	for {
		header, err := files.Next()
		if errors.Is(err, io.EOF) {
			return members, nil
		}
		if err != nil {
			return nil, err
		}
		name := strings.TrimPrefix(path.Clean(header.Name), "./")
		if header.Typeflag != tar.TypeReg || !want(name) {
			continue
		}
		if _, twice := members[name]; twice {
			return nil, fmt.Errorf("it holds %s twice", name)
		}
		b, err := io.ReadAll(io.LimitReader(files, inputLimit+1))
		if err != nil {
			return nil, err
		}
		if len(b) > inputLimit {
			return nil, fmt.Errorf("its %s is larger than %d bytes", name, inputLimit)
		}
		members[name] = b
	}
}

// shadowComments lists the comments of issue, a page of up to 200 at a time from offset 0 until
// the issue's total.
func (c *apiClient) shadowComments(ctx context.Context, issue string) ([]shadowComment, error) {
	name := "comments of " + issue
	comments := []shadowComment{}
	for offset, total := 0, -1; total < 0 || offset < total; {
		var b []byte
		query := url.Values{"limit": {"200"}, "offset": {strconv.Itoa(offset)}}
		if err := c.dispatchAnswer(ctx, "/api/v2/issues/"+url.PathEscape(issue)+"/comments", name, query, func(body io.Reader) error {
			read, err := io.ReadAll(io.LimitReader(body, inputLimit+1))
			if err != nil || len(read) > inputLimit {
				//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
				return fmt.Errorf("Dispatch %s: response unreadable", name)
			}
			b = read
			return nil
		}); err != nil {
			return nil, err
		}
		page, g := decodeStrict[struct {
			Items []json.RawMessage `json:"items"`
			Total int               `json:"total"`
		}]("Dispatch "+name, b, false)
		if len(g) != 0 {
			return nil, buildReadError(g)
		}
		if len(page.Items) == 0 {
			if offset < page.Total {
				//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
				return nil, fmt.Errorf("Dispatch %s: the page at offset %d is empty, but the list holds %d", name, offset, page.Total)
			}
			break
		}
		for i, raw := range page.Items {
			comment, g := decodeStrict[shadowComment]("Dispatch "+name, raw, false)
			if len(g) != 0 {
				return nil, buildReadError(g.under(fmt.Sprintf("items[%d]", offset+i)))
			}
			comments = append(comments, comment)
		}
		offset, total = offset+len(page.Items), page.Total
	}
	return comments, nil
}

// shadowNamesMember reports whether body names #number as a token of its own: '#' at the start of
// the text or after whitespace (any Unicode space), a backtick, '(' or '[', and after the number the
// end of the text, whitespace, a backtick or one of . , ; : ! ? ) ]. A digit or a letter after it
// makes another token.
func shadowNamesMember(body string, number int) bool {
	needle := "#" + strconv.Itoa(number)
	for i := 0; ; {
		k := strings.Index(body[i:], needle)
		if k < 0 {
			return false
		}
		at, end := i+k, i+k+len(needle)
		before, _ := utf8.DecodeLastRuneInString(body[:at])
		after, _ := utf8.DecodeRuneInString(body[end:])
		if (at == 0 || unicode.IsSpace(before) || strings.ContainsRune("`([", before)) &&
			(end == len(body) || unicode.IsSpace(after) || strings.ContainsRune("`.,;:!?)]", after)) {
			return true
		}
		i = at + 1
	}
}

// shadowNamesWord reports whether body holds word as a whole label. A Bazel target name can hold
// most punctuation, so a label starts only at the start of the text, after whitespace (any Unicode
// space) or after a backtick, and ends only at the end of the text, whitespace or a backtick. One
// full stop before the end or whitespace is the sentence's own.
func shadowNamesWord(body, word string) bool {
	for i := 0; word != ""; {
		k := strings.Index(body[i:], word)
		if k < 0 {
			return false
		}
		at, end := i+k, i+k+len(word)
		before, _ := utf8.DecodeLastRuneInString(body[:at])
		if (at == 0 || shadowBoundsWord(before)) && shadowClosesWord(body[end:]) {
			return true
		}
		i = at + 1
	}
	return false
}

// shadowBoundsWord is a rune that bounds a whole label: whitespace or a backtick.
func shadowBoundsWord(r rune) bool {
	return unicode.IsSpace(r) || r == '`'
}

// shadowClosesWord reports whether rest, the text after a label, ends the label: the end of the
// text, whitespace or a backtick, or one full stop at the end of the text or before whitespace.
// Any other rune, such as ',', ')', '-', '/' or a letter, continues the label.
func shadowClosesWord(rest string) bool {
	if rest == "" {
		return true
	}
	first, size := utf8.DecodeRuneInString(rest)
	if first != '.' {
		return shadowBoundsWord(first)
	}
	next, _ := utf8.DecodeRuneInString(rest[size:])
	return size == len(rest) || unicode.IsSpace(next)
}
