package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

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

func (c *apiClient) shadowMainRuns(ctx context.Context, r *buildShadowRecord, listed []shadowStaging) {
	listed = slices.Clone(listed)
	seen, bases := map[string]bool{}, map[string]bool{}
	for _, s := range listed {
		seen[s.ID] = true
	}
	for _, s := range r.judgedStagings() {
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

func acceptedMainRuns(runs []shadowMainRun, commit string) []buildMainRead {
	var accepted []buildMainRead
	for _, m := range runs {
		if m.Run.Commit == commit && acceptedBuild(m.Run.Build) {
			accepted = append(accepted, m.Run)
		}
	}
	return accepted
}

func shadowDecisionTime(s shadowStaging, readAt time.Time) time.Time {
	first := -1
	for i, p := range s.Pushes {
		if isSecondRun(p) && (first < 0 || p.N < s.Pushes[first].N) {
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

func mainRunKey(run buildMainRead) string {
	if run.Build == nil || len(run.Build.Jobs) == 0 {
		return ""
	}
	return run.Build.Jobs[0].Name
}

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
		err := readBuildEvidence(ctx, cmd, o, s.StartedAt, runs[0].Build, evidenceReads{exitAndBase: true, testXML: true}, &e)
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
