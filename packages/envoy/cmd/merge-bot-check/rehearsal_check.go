package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	plantedFile              = "fail-on-test-branch"
	landingWaitLimit         = 10 * time.Minute
	landingWaitSlack         = 2 * time.Minute
	mergeCallWait            = time.Minute
	pageWait                 = 5 * time.Minute
	pageLate                 = 10 * time.Minute
	warnSkew                 = 2 * time.Second
	landUnitBudget           = 30 * time.Second
	unansweredRead           = "GitHub does not answer the merge bot's read of "
	mergeBotKind, mergeBotID = "system", "merge-bot"
)

const (
	faultProxyUnknownAnswer = "whether GitHub's answer to the merge was unknown when the bot's call was refused with 405 is only in the fault proxy's log, which the check text does not name as a source"
	faultProxyAnswered      = "how long GitHub left #%d's read unanswered, and whether it answered the other members' reads meanwhile, is only in the fault proxy's log, which the check text does not name as a source (the WARN line's since is when the landing began to wait)"
	secondRunRecord         = "the bot's record of both runs of run %d at staging commit %s, each with its run attempt and before the split, is t-second-run's record, and no bot code writes it yet"
)

var unansweredMember = regexp.MustCompile(`GitHub does not answer the merge bot's read of (?:the merge of )?#(\d+)`)

func checkRehearsal(r *rehearsalRecord, o options) result {
	if err := r.replayDiffers(o); err != nil {
		var out result
		out.unread("%v", err)
		return out
	}
	out, _ := judgeRehearsal(r.withLogFlags(o))
	return out
}

func judgeRehearsal(r *rehearsalRecord) (result, []string) {
	var out result
	reads := &rehearsalReads{record: r, asked: map[string]bool{}, cache: map[string]any{}}
	if !repoName.MatchString(r.Repo) || !r.Until.After(r.Since) {
		out.unread("the record names no repository and window: repo %q, since %s, until %s", r.Repo, r.Since.Format(time.RFC3339), r.Until.Format(time.RFC3339))
		return out, nil
	}
	if r.Log.Project == "" || r.Log.Cluster == "" || r.Log.Namespace == "" || r.Log.Container == "" {
		out.unread("the record names no source of the bot's log: project %q, cluster %q, namespace %q, container %q", r.Log.Project, r.Log.Cluster, r.Log.Namespace, r.Log.Container)
		return out, nil
	}
	v := &rehearsalView{reads: reads, repo: r.Repo, since: r.Since.UTC(), until: r.Until.UTC(), days: rehearsalDays(r.Since, r.Until), log: r.Log}
	out.summary = append(out.summary, fmt.Sprintf("rehearsal of %s from %s to %s", r.Repo, v.since.Format(time.RFC3339), v.until.Format(time.RFC3339)))
	v.land(rehearsalStep{name: "land", out: &out})
	v.tree(rehearsalStep{name: "tree", out: &out})
	planted := v.planted(rehearsalStep{name: "planted", out: &out})
	v.secondRun(rehearsalStep{name: "second-run", out: &out}, planted)
	v.merge405(rehearsalStep{name: "merge-405", out: &out})
	v.silent(rehearsalStep{name: "silent", out: &out})
	v.restart(rehearsalStep{name: "restart", out: &out})
	out.unknown = distinct(out.unknown)
	return out, reads.wanted
}

type rehearsalStep struct {
	name string
	out  *result
}

func (s rehearsalStep) fail(format string, args ...any) {
	s.out.fail("%s: %s", s.name, fmt.Sprintf(format, args...))
}

func (s rehearsalStep) unread(err error) {
	s.out.unread("%s: %v", s.name, err)
}

func (s rehearsalStep) note(format string, args ...any) {
	s.out.summary = append(s.out.summary, s.name+": "+fmt.Sprintf(format, args...))
}

func (s rehearsalStep) failed() int {
	return len(s.out.failures)
}

func (v *rehearsalView) receiptOf(journal []rehearsalEntry, staging string, m rehearsalMember) (rehearsalEntry, rehearsalLayer, bool, error) {
	var unknown error
	var foundRow rehearsalEntry
	var foundLayer rehearsalLayer
	found := false
	for _, e := range journal {
		if e.Staging != staging {
			continue
		}
		layers, unknownLayers := v.landed(e)
		for _, layer := range layers {
			if layer.Number != m.Number || layer.Head != m.Head {
				continue
			}
			if e.Action != "found_done" {
				return e, layer, true, nil
			}
			if !found {
				foundRow, foundLayer, found = e, layer, true
			}
		}
		unknown = cmp.Or(unknown, unknownLayers[m.Number])
	}
	if found {
		return foundRow, foundLayer, true, nil
	}
	return rehearsalEntry{}, rehearsalLayer{}, false, unknown
}

func foundDoneUnknown(e rehearsalEntry, staging string, n int) error {
	return fmt.Errorf("#%d's only receipt from staging %s is journal row %d, which found the merge done at %s: the journal holds no call that made it, so whether the bot merged #%d is unknown",
		n, staging, e.ID, utcText(e.IntendedAt), n)
}

type journalMerge struct {
	row   rehearsalEntry
	layer rehearsalLayer
}

func (v *rehearsalView) mergesFrom(journal []rehearsalEntry, staging string) (map[int][]journalMerge, map[int]error) {
	merges := map[int][]journalMerge{}
	unknown := map[int]error{}
	for _, e := range journal {
		if e.Staging != staging {
			continue
		}
		layers, unknownLayers := v.landed(e)
		for _, layer := range e.Layers {
			if err := unknownLayers[layer.Number]; err != nil {
				unknown[layer.Number] = cmp.Or(unknown[layer.Number], err)
			}
		}
		for _, layer := range layers {
			if !slices.ContainsFunc(merges[layer.Number], func(x journalMerge) bool { return x.layer.Commit == layer.Commit }) {
				merges[layer.Number] = append(merges[layer.Number], journalMerge{row: e, layer: layer})
			}
		}
	}
	return merges, unknown
}

func departure(s rehearsalStaging, number int) (rehearsalLeft, bool) {
	i := slices.IndexFunc(s.Left, func(l rehearsalLeft) bool { return l.Number == number })
	if i < 0 {
		return rehearsalLeft{}, false
	}
	return s.Left[i], true
}

func holds(s rehearsalStaging, number int) (rehearsalMember, bool) {
	i := slices.IndexFunc(s.Members, func(m rehearsalMember) bool { return m.Number == number })
	if i < 0 {
		return rehearsalMember{}, false
	}
	return s.Members[i], true
}

func numbers(members []rehearsalMember) string {
	var out []string
	for _, m := range members {
		out = append(out, "#"+strconv.Itoa(m.Number))
	}
	return strings.Join(out, ", ")
}

func sameMemberHeads(a, b []rehearsalMember) bool {
	key := func(m rehearsalMember) string { return strconv.Itoa(m.Number) + "@" + m.Head }
	x, y := make([]string, 0, len(a)), make([]string, 0, len(b))
	for _, m := range a {
		x = append(x, key(m))
	}
	for _, m := range b {
		y = append(y, key(m))
	}
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

func distinct(lines []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, line := range lines {
		if !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}
	return out
}

func utcText(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (v *rehearsalView) jobsEnded(run rehearsalRun) (time.Time, error) {
	if run.RunAttempt < 1 {
		return time.Time{}, fmt.Errorf("run %d names no attempt, so when it passed is unknown", run.ID)
	}
	jobs, err := v.jobs(run.ID, run.RunAttempt)
	if err != nil {
		return time.Time{}, err
	}
	if len(jobs) == 0 {
		return time.Time{}, fmt.Errorf("run %d attempt %d lists no job, so when it passed is unknown", run.ID, run.RunAttempt)
	}
	var ended time.Time
	seen := map[int64]bool{}
	for _, job := range jobs {
		switch {
		case seen[job.ID]:
			return time.Time{}, fmt.Errorf("run %d attempt %d lists job %d twice, so when it passed is unknown", run.ID, run.RunAttempt, job.ID)
		case job.RunAttempt < 1 || job.RunAttempt > run.RunAttempt:
			return time.Time{}, fmt.Errorf("run %d attempt %d lists job %d of attempt %d, so when it passed is unknown", run.ID, run.RunAttempt, job.ID, job.RunAttempt)
		}
		seen[job.ID] = true
		if job.CompletedAt == nil {
			return time.Time{}, fmt.Errorf("run %d attempt %d lists job %s with no completion time, so when it passed is unknown", run.ID, run.RunAttempt, job.Name)
		}
		if job.CompletedAt.After(ended) {
			ended = *job.CompletedAt
		}
	}
	return ended, nil
}

func (v *rehearsalView) merged(number int, commit string) (time.Time, bool, string, error) {
	if commit == "" {
		return time.Time{}, false, "", fmt.Errorf("the journal's receipt of #%d names no merge commit", number)
	}
	p, err := v.pull(number)
	if err != nil {
		return time.Time{}, false, "", err
	}
	if p.Merged && p.MergeCommitSHA == nil {
		return time.Time{}, false, "", fmt.Errorf("GitHub's pull request #%d is merged and names no merge commit", number)
	}
	if !p.Merged || *p.MergeCommitSHA != commit {
		sha := "none"
		if p.MergeCommitSHA != nil {
			sha = *p.MergeCommitSHA
		}
		return time.Time{}, false, fmt.Sprintf("GitHub's pull request #%d says merged=%t with merge commit %s", number, p.Merged, sha), nil
	}
	if p.MergedAt == nil {
		return time.Time{}, false, "", fmt.Errorf("GitHub's pull request #%d is merged and names no merge time", number)
	}
	in, known := v.inWindowSecond(*p.MergedAt)
	switch {
	case !known:
		return *p.MergedAt, false, "", fmt.Errorf("GitHub merged #%d at %s, %s, so whether #%d merged in the window is unknown", number, utcText(*p.MergedAt), v.partSecondText(), number)
	case !in:
		return *p.MergedAt, false, fmt.Sprintf("GitHub merged #%d at %s, outside the window", number, utcText(*p.MergedAt)), nil
	}
	return *p.MergedAt, true, "", nil
}

func (v *rehearsalView) lacks(s rehearsalStep, format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	ids, err := v.unlisted()
	switch {
	case err != nil:
		s.unread(fmt.Errorf("%s of the stagings Dispatch's staging routes list, and whether a staging they do not list holds it is unread: %w", text, err))
	case len(ids) > 0:
		s.unread(fmt.Errorf("%s of the stagings Dispatch's staging routes list; the journal or the bot's log names staging %s in the window, which those routes do not list", text, strings.Join(ids, ", ")))
	default:
		s.fail("%s", text)
	}
}

func (v *rehearsalView) land(s rehearsalStep) {
	stagings, err := v.stagings()
	if err != nil {
		s.unread(err)
		return
	}
	journal, _ := v.journal()
	groups, groupsErr := v.groups()
	var unknown error
	var part []string
	for _, st := range stagings {
		if st.HalfOf != nil || len(st.Members) < 2 || len(st.Left) > 0 {
			continue
		}
		if gap := v.journalGap(st); gap != nil {
			unknown = gap
			continue
		}
		var layers []rehearsalLayer
		var receiptErr error
		for _, m := range st.Members {
			e, layer, ok, err := v.receiptOf(journal, st.ID, m)
			switch {
			case err != nil:
				receiptErr = cmp.Or(receiptErr, err)
			case ok && e.Action == "found_done":
				receiptErr = cmp.Or(receiptErr, foundDoneUnknown(e, st.ID, m.Number))
			case ok:
				layers = append(layers, layer)
			}
		}
		if len(layers) < len(st.Members) {
			unknown = cmp.Or(receiptErr, unknown)
			continue
		}
		if groupsErr != nil {
			unknown = groupsErr
			continue
		}
		group, known := groups[st.GroupID]
		if !known {
			unknown = fmt.Errorf("staging %s's group %s is not in Dispatch's groups route", st.ID, st.GroupID)
			continue
		}
		if group.Mode != "land" {
			continue
		}
		if !sameMemberHeads(st.Members, group.Members) {
			part = append(part, fmt.Sprintf("staging %s merged %s, and its group %s holds %s", st.ID, numbers(st.Members), st.GroupID, numbers(group.Members)))
			continue
		}
		confirmed := true
		var first time.Time
		for _, layer := range layers {
			at, ok, why, err := v.merged(layer.Number, layer.Commit)
			switch {
			case err != nil:
				unknown, confirmed = err, false
			case !ok:
				s.fail("#%d's receipt from staging %s names merge commit %s, and %s", layer.Number, st.ID, layer.Commit, why)
				return
			case first.IsZero() || at.Before(first):
				first = at
			}
		}
		if !confirmed {
			continue
		}
		attempt, why, err := v.passedAttempt(st, first)
		switch {
		case err != nil:
			unknown = fmt.Errorf("staging %s's run: %w", st.ID, err)
			continue
		case why != "":
			s.fail("staging %s of group %s merged the whole group, %s, from %s, and its run did not pass at its commit %s before the first merge: %s", st.ID, st.GroupID, numbers(st.Members), utcText(first), st.SHA, why)
			return
		}
		passed, err := v.jobsEnded(attempt)
		switch {
		case err != nil:
			unknown = fmt.Errorf("staging %s's run: %w", st.ID, err)
			continue
		case first.Before(passed):
			s.fail("staging %s of group %s merged the whole group from %s, before its run passed: the jobs of run %d attempt %d ended at %s", st.ID, st.GroupID, utcText(first), attempt.ID, attempt.RunAttempt, utcText(passed))
			return
		case !first.After(attempt.UpdatedAt):
			unknown = fmt.Errorf("staging %s of group %s merged the whole group from %s, after the jobs of run %d attempt %d ended at %s and before GitHub last updated the run at %s, so whether GitHub showed it as passed at the merge is unknown",
				st.ID, st.GroupID, utcText(first), attempt.ID, attempt.RunAttempt, utcText(passed), utcText(attempt.UpdatedAt))
			continue
		}
		s.note("staging %s of group %s merged the whole group in land mode: %s", st.ID, st.GroupID, numbers(st.Members))
		return
	}
	if unknown != nil {
		s.unread(unknown)
		return
	}
	detail := ""
	if len(part) > 0 {
		detail = "; part of a group merged: " + strings.Join(part, "; ")
	}
	v.lacks(s, "the rehearsal lacks a group that merged whole: no staging with two or more members in land mode merged each member of its group%s", detail)
}

type chainLink struct {
	place        int
	commit, prev string
}

var stagingMessage = regexp.MustCompile(`^merge bot staging: ([0-9a-f]{40,64}) \(#(\d+)\)\n?$`)

func (v *rehearsalView) chain(st rehearsalStaging) (map[int]chainLink, error) {
	var walked []rehearsalCommit
	for sha := st.SHA; sha != st.BaseSHA; {
		if len(walked) == len(st.Members) {
			return nil, fmt.Errorf("staging %s's commit %s does not reach its base %s in %d commits, one for each member", st.ID, st.SHA, st.BaseSHA, len(st.Members))
		}
		c, err := v.commit(sha)
		if err != nil {
			return nil, err
		}
		if len(c.Parents) == 0 {
			return nil, fmt.Errorf("staging %s's commit %s has no parent above its base %s", st.ID, sha, st.BaseSHA)
		}
		walked = append(walked, c)
		sha = c.Parents[0].SHA
	}
	slices.Reverse(walked)
	links := map[int]chainLink{}
	prev := st.BaseSHA
	for i, c := range walked {
		m := stagingMessage.FindStringSubmatch(c.Message)
		if m == nil {
			return nil, fmt.Errorf("staging %s's commit %s has the message %q, not a staging commit's", st.ID, c.SHA, c.Message)
		}
		number, _ := strconv.Atoi(m[2])
		if member, ok := holds(st, number); !ok || member.Head != m[1] {
			return nil, fmt.Errorf("staging %s's commit %s stages #%d at %s, which is not a member of the staging", st.ID, c.SHA, number, m[1])
		}
		links[number] = chainLink{place: i, commit: c.SHA, prev: prev}
		prev = c.SHA
	}
	if len(links) != len(st.Members) {
		return nil, fmt.Errorf("staging %s's chain stages %d of its %d members", st.ID, len(links), len(st.Members))
	}
	return links, nil
}

func (v *rehearsalView) tree(s rehearsalStep) {
	judged, unread := 0, len(s.out.unknown)
	stagings, stagingsErr := v.stagings()
	if stagingsErr != nil {
		s.unread(stagingsErr)
	}
	journal, journalErr := v.journal()
	if journalErr != nil {
		s.unread(journalErr)
	}
	byID := map[string]rehearsalStaging{}
	for _, st := range stagings {
		byID[st.ID] = st
	}
	type merge struct {
		row     int64
		staging string
		listed  bool
		unit    []rehearsalLayer
	}
	var merges []merge
	seen := map[string]bool{}
	for _, e := range journal {
		layers, unknown := v.landed(e)
		for _, layer := range e.Layers {
			if err := unknown[layer.Number]; err != nil {
				s.unread(err)
			}
		}
		if len(layers) == 0 {
			continue
		}
		_, listed := byID[e.Staging]
		for _, unit := range sameCommit(layers) {
			if !seen[unit[0].Commit] {
				seen[unit[0].Commit] = true
				merges = append(merges, merge{row: e.ID, staging: e.Staging, listed: listed, unit: unit})
			}
		}
	}
	links := map[string]map[int]chainLink{}
	broken := map[string]bool{}
	unlisted := map[int64]bool{}
	for _, m := range merges {
		number, commit := m.unit[len(m.unit)-1].Number, m.unit[0].Commit
		onMain, why, err := v.onDefaultBranch(commit)
		switch {
		case err != nil:
			s.unread(fmt.Errorf("#%d's merge: %w", number, err))
		case !onMain:
			s.fail("#%d's merge commit %s %s", number, commit, why)
		}
		if !m.listed {
			if stagingsErr == nil && !unlisted[m.row] {
				unlisted[m.row] = true
				s.unread(fmt.Errorf("journal row %d records a merge from staging %s, which Dispatch's staging route does not list in the window", m.row, m.staging))
			}
			continue
		}
		st := byID[m.staging]
		if broken[st.ID] {
			continue
		}
		if _, walked := links[st.ID]; !walked {
			chain, err := v.chain(st)
			if err != nil {
				broken[st.ID] = true
				s.unread(err)
				continue
			}
			links[st.ID] = chain
		}
		if v.mergeTree(s, st, links[st.ID], m.unit) {
			judged++
		}
	}
	switch {
	case judged == 0 && len(s.out.unknown) == unread:
		v.lacks(s, "the rehearsal lacks a merge from a staging to compare with its staging commit")
	case judged > 0:
		s.note("%d merges compared with their tested staging commits", judged)
	}
}

func sameCommit(layers []rehearsalLayer) [][]rehearsalLayer {
	var out [][]rehearsalLayer
	for _, layer := range layers {
		if n := len(out); n > 0 && out[n-1][0].Commit == layer.Commit {
			out[n-1] = append(out[n-1], layer)
			continue
		}
		out = append(out, []rehearsalLayer{layer})
	}
	return out
}

func (v *rehearsalView) mergeTree(s rehearsalStep, st rehearsalStaging, links map[int]chainLink, unit []rehearsalLayer) bool {
	first, last := -1, -1
	var lo, hi chainLink
	for _, layer := range unit {
		link, ok := links[layer.Number]
		if !ok {
			s.unread(fmt.Errorf("merge commit %s holds #%d, which staging %s's chain does not stage", layer.Commit, layer.Number, st.ID))
			return false
		}
		if first < 0 || link.place < first {
			first, lo = link.place, link
		}
		if last < 0 || link.place > last {
			last, hi = link.place, link
		}
	}
	number, commit := unit[len(unit)-1].Number, unit[0].Commit
	merge, err := v.commit(commit)
	if err != nil {
		s.unread(fmt.Errorf("#%d's merge: %w", number, err))
		return false
	}
	if len(merge.Parents) == 0 {
		s.unread(fmt.Errorf("#%d's merge commit %s has no parent", number, commit))
		return false
	}
	parent, parentErr := v.commit(merge.Parents[0].SHA)
	below, belowErr := v.commit(lo.prev)
	tested, testedErr := v.commit(hi.commit)
	if err := cmp.Or(parentErr, belowErr, testedErr); err != nil {
		s.unread(fmt.Errorf("#%d's merge: %w", number, err))
		return false
	}
	judged := true
	var differs string
	if parent.Tree.SHA == below.Tree.SHA {
		if merge.Tree.SHA != tested.Tree.SHA {
			differs = fmt.Sprintf("gives tree %s, and staging %s tested tree %s at %s", merge.Tree.SHA, st.ID, tested.Tree.SHA, tested.SHA)
		}
	} else {
		paths, err := v.treeDifference(parent, below, tested, merge)
		switch {
		case err != nil:
			s.unread(fmt.Errorf("#%d's merge: %w", number, err))
			judged = false
		case len(paths) > 0:
			differs = fmt.Sprintf("gives, on main as it stood, files that differ from the change staging %s's commit %s tested: %s", st.ID, tested.SHA, strings.Join(paths, ", "))
		}
	}
	if differs != "" {
		s.fail("#%d's merge %s %s; %s", number, commit, differs, v.untestedLogged(st, number, commit))
	}
	return judged
}

func (v *rehearsalView) treeDifference(parent, below, tested, merge rehearsalCommit) ([]string, error) {
	var first error
	read := func(c rehearsalCommit) map[string]treeEntry {
		files, err := v.treeFiles(c.Tree.SHA)
		first = cmp.Or(first, err)
		return files
	}
	p, b, t, m := read(parent), read(below), read(tested), read(merge)
	if first != nil {
		return nil, first
	}
	want := maps.Clone(p)
	var both []string
	for _, path := range slices.Sorted(maps.Keys(mapUnion(b, t))) {
		be, inB := b[path]
		te, inT := t[path]
		if inB == inT && be == te {
			continue
		}
		pe, inP := p[path]
		if (inB != inP || be != pe) && (inP != inT || pe != te) {
			both = append(both, path)
			continue
		}
		if inT {
			want[path] = te
		} else {
			delete(want, path)
		}
	}
	if len(both) > 0 {
		return nil, fmt.Errorf("main and the staging each changed %s since commit %s, so the merge's text needs a three-way merge, which the check does not make", strings.Join(both, ", "), below.SHA)
	}
	var removed []string
	for path := range b {
		_, inP := p[path]
		_, inT := t[path]
		if !inP && !inT {
			removed = append(removed, path)
		}
	}
	for _, sides := range []struct {
		added, removed map[string]treeEntry
		adder, remover string
	}{{t, p, "the staging", "main"}, {p, t, "main", "the staging"}} {
		if path, dir, ok := addedInRemovedDir(b, sides.added, sides.removed); ok {
			return nil, fmt.Errorf("%s added %s under %s, and %s removed every path under directory %s since commit %s: git may read that as a rename of the directory and move %s with it, which the check does not judge",
				sides.adder, path, dir, sides.remover, dir, below.SHA, path)
		}
	}
	if mainAdded, stagingAdded := addedApart(p, b, t), addedApart(t, b, p); len(removed) > 0 && len(mainAdded) > 0 && len(stagingAdded) > 0 {
		slices.Sort(removed)
		return nil, fmt.Errorf("main and the staging each removed %s since commit %s and each added other paths (main: %s; the staging: %s), which git may read as two renames that conflict; the check does not detect renames",
			strings.Join(removed, ", "), below.SHA, strings.Join(mainAdded, ", "), strings.Join(stagingAdded, ", "))
	}
	for _, path := range slices.Sorted(maps.Keys(want)) {
		for dir := path; strings.Contains(dir, "/"); {
			dir = dir[:strings.LastIndex(dir, "/")]
			if _, file := want[dir]; file {
				return nil, fmt.Errorf("main and the staging since commit %s give %s as a file and as a directory (it holds %s), a conflict git settles its own way, which the check does not judge", below.SHA, dir, path)
			}
		}
	}
	var out []string
	for path, entry := range want {
		if got, ok := m[path]; !ok || got != entry {
			out = append(out, path)
		}
	}
	for path := range m {
		if _, ok := want[path]; !ok {
			out = append(out, path)
		}
	}
	var held []string
	out = slices.DeleteFunc(out, func(path string) bool {
		be, inB := b[path]
		te, inT := t[path]
		me, inM := m[path]
		if inB && inT && inM && be == te && me == te {
			held = append(held, path)
			return true
		}
		return false
	})
	slices.Sort(out)
	if len(out) == 0 && len(held) > 0 {
		slices.Sort(held)
		return nil, fmt.Errorf("the merge holds %s as staging commit %s tested it, and main as it stood did not, where the staging did not change it after commit %s: the bot merges the member's own head onto main, and that head may hold it, but the check does not read the member's own head",
			strings.Join(held, ", "), tested.SHA, below.SHA)
	}
	return out, nil
}

func addedInRemovedDir(below, added, other map[string]treeEntry) (string, string, bool) {
	dirs := func(files map[string]treeEntry) map[string]bool {
		out := map[string]bool{}
		for path := range files {
			for dir := path; strings.Contains(dir, "/"); {
				dir = dir[:strings.LastIndex(dir, "/")]
				out[dir] = true
			}
		}
		return out
	}
	inBelow, inOther := dirs(below), dirs(other)
	for _, path := range slices.Sorted(maps.Keys(added)) {
		if _, old := below[path]; old {
			continue
		}
		for dir := path; strings.Contains(dir, "/"); {
			dir = dir[:strings.LastIndex(dir, "/")]
			if inBelow[dir] && !inOther[dir] {
				return path, dir, true
			}
		}
	}
	return "", "", false
}

func addedApart(side, below, other map[string]treeEntry) []string {
	var out []string
	for path, entry := range side {
		if _, inBelow := below[path]; inBelow {
			continue
		}
		if o, ok := other[path]; !ok || o != entry {
			out = append(out, path)
		}
	}
	slices.Sort(out)
	return out
}

func mapUnion[V any](a, b map[string]V) map[string]bool {
	out := map[string]bool{}
	for key := range a {
		out[key] = true
	}
	for key := range b {
		out[key] = true
	}
	return out
}

func (v *rehearsalView) untestedLogged(st rehearsalStaging, number int, commit string) string {
	lines, err := v.lines()
	if err != nil {
		return fmt.Sprintf("the bot's log is unread (%v)", err)
	}
	i := slices.IndexFunc(lines, func(l rehearsalLine) bool {
		return l.message == rehearsalUntested && l.level == "ERROR" && l.fields["staging"] == st.ID &&
			l.fields["member"] == strconv.Itoa(number) && l.fields["commit"] == commit
	})
	if i < 0 {
		return "the bot's log holds no ERROR line for it"
	}
	logged := lines[i]
	p, err := v.page(logged, []string{"commit_json", "commit_text"}, commit)
	switch {
	case err != nil:
		return fmt.Sprintf("the bot logged ERROR for it at %s, and whether it paged is unread (%v)", utcText(logged.at), err)
	case p.alert != "" && p.failed != "":
		return fmt.Sprintf("the bot logged ERROR for it at %s, and Cloud Monitoring opened alert %s at %s and logged that its notification failed: %s", utcText(logged.at), p.alert, utcText(p.opened), p.failed)
	case p.alert != "":
		return fmt.Sprintf("the bot logged ERROR for it at %s, and Cloud Monitoring opened alert %s at %s", utcText(logged.at), p.alert, utcText(p.opened))
	}
	return fmt.Sprintf("the bot logged ERROR for it at %s, and it has no page: %s", utcText(logged.at), p.none)
}

type plantedMember struct {
	member rehearsalMember
	first  rehearsalStaging
}

func (v *rehearsalView) findPlanted() ([]plantedMember, error) {
	stagings, err := v.stagings()
	if err != nil {
		return nil, err
	}
	var out []plantedMember
	planted := map[int]bool{}
	unknown := map[int]error{}
	var order []int
	for _, st := range stagings {
		links, chainErr := v.chain(st)
		for _, m := range st.Members {
			if planted[m.Number] || unknown[m.Number] != nil {
				continue
			}
			err := chainErr
			var inLink, inPrev bool
			if err == nil {
				var linkErr, prevErr error
				inLink, linkErr = v.holdsFile(links[m.Number].commit, plantedFile)
				inPrev, prevErr = v.holdsFile(links[m.Number].prev, plantedFile)
				err = cmp.Or(linkErr, prevErr)
			}
			if err != nil {
				order = append(order, m.Number)
				unknown[m.Number] = err
				continue
			}
			if inLink && !inPrev {
				planted[m.Number] = true
				out = append(out, plantedMember{member: m, first: st})
			}
		}
	}
	if len(order) > 0 {
		return out, unknown[order[0]]
	}
	return out, nil
}

func (v *rehearsalView) planted(s rehearsalStep) []plantedMember {
	planted, err := v.findPlanted()
	if err != nil {
		s.unread(err)
	}
	if len(planted) == 0 {
		if err == nil {
			v.lacks(s, "the rehearsal lacks a planted member: no member's staging commit adds %s at the repository's root", plantedFile)
		}
		return nil
	}
	stagings, _ := v.stagings()
	for _, p := range planted {
		v.plantedLeft(s, p, stagings)
		v.othersRanAgain(s, p, stagings)
	}
	return planted
}

func (v *rehearsalView) plantedLeft(s rehearsalStep, p plantedMember, stagings []rehearsalStaging) {
	n := p.member.Number
	pull, err := v.pull(n)
	if err != nil {
		s.unread(err)
		return
	}
	if pull.Merged && pull.MergedAt == nil {
		s.unread(fmt.Errorf("GitHub's pull request #%d is merged and names no merge time", n))
		return
	}
	if pull.Merged {
		in, known := v.inWindowSecond(*pull.MergedAt)
		switch {
		case !known:
			s.unread(fmt.Errorf("GitHub merged #%d at %s, %s, so whether #%d merged in the window is unknown", n, utcText(*pull.MergedAt), v.partSecondText(), n))
			return
		case in:
			s.fail("#%d merged, and it holds %s", n, plantedFile)
			return
		case pull.MergedAt.Before(v.since):
			s.unread(fmt.Errorf("GitHub merged #%d at %s, before the window, so whether the rehearsal's staging held it is unknown", n, utcText(*pull.MergedAt)))
			return
		}
	}
	var from rehearsalStaging
	var l rehearsalLeft
	found := false
	for _, st := range stagings {
		left, ok := departure(st, n)
		if !ok || st.GroupID != p.first.GroupID {
			continue
		}
		if _, by := v.departedAt(st, left); !by.IsZero() && by.Before(v.since) {
			continue
		}
		from, l, found = st, left, true
	}
	if !found {
		v.lacks(s, "#%d stayed in its group: it neither left nor merged", n)
		return
	}
	if departed, by := v.departedAt(from, l); departed.IsZero() && (by.IsZero() || by.After(v.until)) {
		s.unread(fmt.Errorf("#%d left staging %s %s, so whether it left in the window is unknown", n, from.ID, departedText(departed, by)))
		return
	}
	if l.Head != p.member.Head {
		s.fail("#%d left staging %s at %s, which is not its staged head %s", n, from.ID, l.Head, p.member.Head)
		return
	}
	told := v.issueTold(l, from)
	if told.err == nil && told.count > 1 {
		s.fail("#%d left with its reason in %d comments on Dispatch's issue %s, not one", n, told.count, told.issue)
		return
	}
	comments, err := v.pullComments(n)
	if err != nil {
		s.unread(err)
		return
	}
	if i := slices.IndexFunc(comments, func(c rehearsalGitHubComment) bool {
		rest, headed := v.departureText(c.Body, l, from)
		reason, _, _ := strings.Cut(strings.TrimPrefix(rest, "Reason: "), "\n")
		return v.mayBeInWindowSecond(c.CreatedAt) && headed && strings.HasPrefix(rest, "Reason: ") && strings.TrimSpace(reason) != ""
	}); i >= 0 {
		s.unread(fmt.Errorf("#%d's departure from staging %s is told in comment %d on its pull request, by %s; no merge bot code writes a comment on a pull request, so whether it is the bot's is unknown",
			n, from.ID, comments[i].ID, comments[i].User.Login))
		return
	}
	switch {
	case told.err != nil:
		s.unread(told.err)
	case told.failure != "":
		s.fail("%s", told.failure)
	case told.words != nil:
		s.unread(told.words)
	default:
		s.note("#%d left staging %s (%s) with its reason in %s", n, from.ID, l.Reason, l.Comment)
	}
}

type departureTold struct {
	count   int
	issue   string
	failure string
	err     error
	words   error
}

func (v *rehearsalView) issueTold(l rehearsalLeft, from rehearsalStaging) departureTold {
	n := l.Number
	if !l.Told || l.Comment == "" {
		return departureTold{failure: fmt.Sprintf("#%d left with no reason: no comment on its Dispatch issue tells its departure from staging %s (%s), and the bot writes none on its pull request", n, from.ID, l.Reason)}
	}
	c, issue, ok, err := v.departureComment(l)
	if err != nil {
		return departureTold{issue: issue, err: err}
	}
	comments, err := v.dispatchComments(issue)
	if err != nil {
		return departureTold{issue: issue, err: err}
	}
	told := 0
	for _, other := range comments {
		if _, headed := v.departureText(other.Body, l, from); headed && other.Author.Kind == mergeBotKind && other.Author.ID == mergeBotID && other.DeletedAt == nil && v.inWindow(other.CreatedAt) {
			told++
		}
	}
	rest, headed := v.departureText(c.Body, l, from)
	reason, _, _ := strings.Cut(strings.TrimPrefix(rest, "Reason: "), "\n")
	var failure string
	var unknown error
	words := strings.TrimSuffix(reason, ".")
	key := ""
	if i := slices.IndexFunc(from.Members, func(m rehearsalMember) bool { return m.Number == n }); i >= 0 {
		key = from.Members[i].Rank.IssueKey
	}
	switch {
	case key == "":
		unknown = fmt.Errorf("staging %s names no Dispatch issue of #%d, so whether its departure comment %s is on #%d's issue is unknown", from.ID, n, l.Comment, n)
	case !strings.EqualFold(key, issue):
		failure = fmt.Sprintf("#%d's departure from staging %s names comment %s on Dispatch issue %s, not on #%d's issue %s", n, from.ID, l.Comment, issue, n, key)
	case !ok:
		failure = fmt.Sprintf("#%d left with no reason: its departure names comment %s, which Dispatch's issue %s does not hold", n, l.Comment, issue)
	case c.Author.Kind != mergeBotKind || c.Author.ID != mergeBotID:
		failure = fmt.Sprintf("#%d's departure names comment %s, which %s/%s wrote, not the merge bot", n, l.Comment, c.Author.Kind, c.Author.ID)
	case c.DeletedAt != nil:
		failure = fmt.Sprintf("#%d's departure names comment %s, which was deleted at %s", n, l.Comment, utcText(*c.DeletedAt))
	case !v.inWindow(c.CreatedAt):
		failure = fmt.Sprintf("#%d's departure comment %s was written at %s, outside the window", n, l.Comment, utcText(c.CreatedAt))
	case !headed || !strings.HasPrefix(rest, "Reason: "):
		failure = fmt.Sprintf("#%d's departure comment %s does not tell its departure from staging %s at %.12s with a reason", n, l.Comment, from.ID, l.Head)
	case strings.TrimSpace(reason) == "":
		failure = fmt.Sprintf("#%d left with no reason: in its departure comment %s, the Reason line holds no words", n, l.Comment)
	case words == rehearsalReasonWords[l.Reason]:
	case rehearsalReasonWords[l.Reason] != "" && reasonWithWords(words) != "":
		failure = fmt.Sprintf("#%d left staging %s for %s, and its departure comment %s gives the bot's reason for %s: %q", n, from.ID, l.Reason, l.Comment, reasonWithWords(words), reason)
	case rehearsalReasonWords[l.Reason] == "":
		unknown = fmt.Errorf("#%d left staging %s for %s, a reason whose words the check does not hold, so whether its departure comment %s (%q) tells that reason is unknown", n, from.ID, l.Reason, l.Comment, reason)
	default:
		unknown = fmt.Errorf("#%d left staging %s for %s, and its departure comment %s gives the reason %q, not the bot's words for %s, so whether the comment tells its reason is unknown", n, from.ID, l.Reason, l.Comment, reason, l.Reason)
	}
	return departureTold{count: told, issue: issue, failure: failure, words: unknown}
}

var rehearsalReasonWords = map[string]string{
	"own_failure":           "the failed test reads a file that this pull request changes",
	"cancelled_three_times": "the staging work was cancelled 3 times",
	"conflict":              "it conflicts with main and the pull requests before it in the staging",
	"unknown":               "this unit failed when tested alone on main. The cause is unknown",
	"stalled":               "this staging ended without a result that lets it merge",
	"stale_stack":           "this stacked pull request does not include its current lower layer",
	"not_ready":             "it was not ready when the merge bot read it again",
	"failed_alone":          "its staging held only it, or only its stack's layers, and failed on failed-target evidence that is not complete, which names no other cause",
	"layer_below_left":      "the layer it stands on left this staging, and a layer cannot stay in a group without it",
	"check_not_proven":      "the staging run did not prove a check that this pull request's issue lists: the check did not run, or it did not pass",
}

func reasonWithWords(words string) string {
	for _, kind := range slices.Sorted(maps.Keys(rehearsalReasonWords)) {
		if rehearsalReasonWords[kind] == words {
			return kind
		}
	}
	return ""
}

func (v *rehearsalView) othersRanAgain(s rehearsalStep, p plantedMember, stagings []rehearsalStaging) {
	if p.first.EndedAt == nil {
		s.unread(fmt.Errorf("staging %s, the first of #%d's group, has not ended, so when the group failed is unknown", p.first.ID, p.member.Number))
		return
	}
	failedAt := *p.first.EndedAt
	split := map[string]bool{p.first.ID: true}
	for _, st := range stagings {
		if st.HalfOf != nil && split[*st.HalfOf] {
			split[st.ID] = true
		}
	}
	journal, journalErr := v.journal()
	for _, o := range p.first.Members {
		if o.Number == p.member.Number {
			continue
		}
		var again []rehearsalStaging
		judged := false
		for _, st := range stagings {
			if st.ID == p.first.ID || st.SHA == p.first.SHA || !st.StartedAt.After(p.first.StartedAt) || st.GroupID != p.first.GroupID && !split[st.ID] {
				continue
			}
			m, ok := holds(st, o.Number)
			switch {
			case !ok:
			case st.StartedAt.Before(failedAt):
				judged = true
				s.fail("#%d ran again in staging %s from %s, before #%d's group failed at %s, when staging %s ended", o.Number, st.ID, utcText(st.StartedAt), p.member.Number, utcText(failedAt), p.first.ID)
			case m.Head != o.Head:
				judged = true
				s.fail("#%d ran again at another head, %s in staging %s, not %s, its head in the failed staging %s", o.Number, m.Head, st.ID, o.Head, p.first.ID)
			default:
				again = append(again, st)
			}
		}
		if len(again) == 0 {
			if !judged {
				v.lacks(s, "#%d did not run again after #%d's group failed: no later staging holds it", o.Number, p.member.Number)
			}
			continue
		}
		if journalErr != nil {
			s.unread(journalErr)
			continue
		}
		merged := false
		var unknown error
		for _, st := range again {
			e, layer, ok, err := v.receiptOf(journal, st.ID, o)
			if err != nil {
				unknown = cmp.Or(unknown, err)
				continue
			}
			if !ok {
				continue
			}
			merged = true
			v.mergedAfterPass(s, o, st, e, layer)
			break
		}
		switch {
		case merged:
		case unknown != nil:
			s.unread(unknown)
		default:
			v.lacks(s, "#%d did not merge after it ran again", o.Number)
		}
	}
}

func (v *rehearsalView) mergedAfterPass(s rehearsalStep, o rehearsalMember, st rehearsalStaging, e rehearsalEntry, layer rehearsalLayer) {
	mergedAt, ok, why, err := v.merged(o.Number, layer.Commit)
	switch {
	case err != nil:
		s.unread(err)
		return
	case !ok:
		s.fail("#%d merged from staging %s, and %s", o.Number, st.ID, why)
		return
	}
	pull, err := v.pull(o.Number)
	switch {
	case err != nil:
		s.unread(err)
		return
	case pull.Head.SHA != o.Head:
		s.fail("#%d merged from staging %s, and GitHub merged it at head %s, not its staged head %s", o.Number, st.ID, pull.Head.SHA, o.Head)
		return
	}
	attempt, why, err := v.passedAttempt(st, mergedAt)
	switch {
	case err != nil:
		s.unread(fmt.Errorf("#%d's merge at %s: %w", o.Number, utcText(mergedAt), err))
		return
	case why != "":
		s.fail("#%d merged from staging %s, whose run did not pass: %s", o.Number, st.ID, why)
		return
	}
	passed, err := v.jobsEnded(attempt)
	switch {
	case err != nil:
		s.unread(err)
	case mergedAt.Before(passed):
		s.fail("#%d merged at %s, before its run passed at %s", o.Number, utcText(mergedAt), utcText(passed))
	case !mergedAt.After(attempt.UpdatedAt):
		s.unread(fmt.Errorf("#%d merged at %s, after the jobs of run %d attempt %d ended at %s and before GitHub last updated the run at %s, so whether GitHub showed it as passed at the merge is unknown",
			o.Number, utcText(mergedAt), attempt.ID, attempt.RunAttempt, utcText(passed), utcText(attempt.UpdatedAt)))
	case e.Action == "found_done":
		s.unread(foundDoneUnknown(e, st.ID, o.Number))
	default:
		s.note("#%d ran again in staging %s and merged at %s, after its run passed at %s", o.Number, st.ID, utcText(mergedAt), utcText(passed))
	}
}

func (v *rehearsalView) passedAttempt(st rehearsalStaging, at time.Time) (rehearsalRun, string, error) {
	if len(st.Pushes) == 0 || st.Pushes[len(st.Pushes)-1].Run == 0 {
		return rehearsalRun{}, "it has no run", nil
	}
	id := st.Pushes[len(st.Pushes)-1].Run
	run, err := v.run(id)
	if err != nil {
		return rehearsalRun{}, "", err
	}
	for run.RunAttempt > 1 && run.RunStartedAt.After(at) {
		earlier, err := v.attempt(id, run.RunAttempt-1)
		if err != nil {
			return rehearsalRun{}, "", err
		}
		if earlier.ID != id || earlier.RunAttempt != run.RunAttempt-1 {
			return rehearsalRun{}, "", fmt.Errorf("github run %d attempt %d: GitHub answered for run %d attempt %d", id, run.RunAttempt-1, earlier.ID, earlier.RunAttempt)
		}
		run = earlier
	}
	if run.RunAttempt > 1 && run.RunStartedAt.Equal(at.Truncate(time.Second)) {
		return rehearsalRun{}, "", fmt.Errorf("run %d attempt %d started at %s, the same second as %s, so which attempt governs it is unknown", id, run.RunAttempt, utcText(run.RunStartedAt), utcText(at))
	}
	conclusion := "none"
	if run.Conclusion != nil {
		conclusion = *run.Conclusion
	}
	switch {
	case run.RunStartedAt.After(at):
		return run, fmt.Sprintf("run %d started at %s, after %s", id, utcText(run.RunStartedAt), utcText(at)), nil
	case run.HeadSHA != st.SHA:
		return run, fmt.Sprintf("run %d ran at another commit, %s, not staging %s's commit %s", id, run.HeadSHA, st.ID, st.SHA), nil
	case run.Status != "completed" || conclusion != "success":
		return run, fmt.Sprintf("run %d attempt %d is %s with conclusion %s", id, run.RunAttempt, run.Status, conclusion), nil
	}
	return run, "", nil
}

func (v *rehearsalView) secondRun(s rehearsalStep, planted []plantedMember) {
	if len(planted) == 0 {
		s.unread(errors.New("no planted member is known, so the failed group is not known"))
		return
	}
	stagings, err := v.stagings()
	if err != nil {
		s.unread(err)
		return
	}
	for _, p := range planted {
		v.secondRunOf(s, p.first, stagings)
	}
}

func sameMembers(a, b rehearsalStaging) bool {
	if len(a.Members) != len(b.Members) {
		return false
	}
	for _, m := range a.Members {
		if _, ok := holds(b, m.Number); !ok {
			return false
		}
	}
	return true
}

func strictSubset(sub, of rehearsalStaging) bool {
	if len(sub.Members) == 0 || len(sub.Members) >= len(of.Members) {
		return false
	}
	for _, m := range sub.Members {
		if _, ok := holds(of, m.Number); !ok {
			return false
		}
	}
	return true
}

func (v *rehearsalView) secondRunOf(s rehearsalStep, first rehearsalStaging, stagings []rehearsalStaging) {
	if len(first.Pushes) == 0 || first.Pushes[0].Run == 0 {
		s.fail("staging %s, the first of the planted group, has no run", first.ID)
		return
	}
	runID := first.Pushes[0].Run
	ids := []string{first.ID}
	var split time.Time
	for _, st := range stagings {
		if st.ID == first.ID || !st.StartedAt.After(first.StartedAt) || st.GroupID != first.GroupID {
			continue
		}
		if st.HalfOf == nil && sameMembers(st, first) && split.IsZero() {
			ids = append(ids, st.ID)
			s.fail("the planted group ran a second time at another staging commit: staging %s at %s, where the failed run %d was at %s", st.ID, st.SHA, runID, first.SHA)
			continue
		}
		if (st.HalfOf != nil && slices.Contains(ids, *st.HalfOf)) || strictSubset(st, first) {
			if split.IsZero() || st.StartedAt.Before(split) {
				split = st.StartedAt
			}
		}
	}
	if split.IsZero() {
		v.lacks(s, "the planted group did not split: no later staging of group %s holds part of staging %s", first.GroupID, first.ID)
	} else if first.EndedAt != nil && first.EndedAt.Before(split) {
		split = *first.EndedAt
	}
	v.retried(s, first, runID, split)
	s.unread(fmt.Errorf(secondRunRecord, runID, first.SHA))
}

func beforeSecond(github, t time.Time) (before, known bool) {
	whole := t.Truncate(time.Second)
	switch {
	case github.Before(whole):
		return true, true
	case github.Equal(whole):
		return false, false
	}
	return false, true
}

func afterSecond(t, github time.Time) (after, known bool) {
	switch {
	case t.Before(github):
		return false, true
	case t.Before(github.Add(time.Second)):
		return false, false
	}
	return true, true
}

func (v *rehearsalView) retried(s rehearsalStep, first rehearsalStaging, runID int64, split time.Time) {
	run, err := v.run(runID)
	if err != nil {
		s.unread(err)
		return
	}
	if run.RunAttempt < 2 {
		s.fail("no second run: run %d of staging %s has %d attempt", runID, first.ID, run.RunAttempt)
		return
	}
	for n := 3; n <= run.RunAttempt; n++ {
		later, err := v.attempt(runID, n)
		switch {
		case err != nil:
			s.unread(err)
		case split.IsZero():
			s.unread(fmt.Errorf("run %d attempt %d started at %s, and the time the group split is unknown, so whether the run ran a third time before the split is unknown", runID, n, utcText(later.RunStartedAt)))
		default:
			switch before, known := beforeSecond(later.RunStartedAt, split); {
			case !known:
				s.unread(fmt.Errorf("run %d attempt %d started at %s, in the same second as the group split at %s, and GitHub gives whole seconds, so whether the run ran a third time before the split is unknown", runID, n, utcText(later.RunStartedAt), utcText(split)))
			case before:
				s.fail("run %d attempt %d started at %s, before the group split at %s: the run ran a third time before the split, not once more", runID, n, utcText(later.RunStartedAt), utcText(split))
			}
		}
	}
	by, byText := split, "the group split at "+utcText(split)
	if split.IsZero() && first.EndedAt != nil {
		by, byText = *first.EndedAt, fmt.Sprintf("staging %s ended at %s, and the group split no later than that", first.ID, utcText(*first.EndedAt))
	}
	one, oneErr := v.attempt(runID, 1)
	two, twoErr := v.attempt(runID, 2)
	oneJobs, oneJobsErr := v.jobs(runID, 1)
	twoJobs, twoJobsErr := v.jobs(runID, 2)
	before := s.failed()
	unsure := false
	conclusion := "none"
	if oneErr != nil {
		unsure = true
		s.unread(oneErr)
	} else {
		if one.Conclusion != nil {
			conclusion = *one.Conclusion
		}
		switch {
		case one.HeadSHA != first.SHA:
			s.fail("attempt 1 of run %d ran at another staging commit, %s, not %s", runID, one.HeadSHA, first.SHA)
		case conclusion != "failure":
			s.fail("attempt 1 of run %d concluded %s, not failure, so no failed job could run again", runID, conclusion)
		}
	}
	if twoErr != nil {
		unsure = true
		s.unread(twoErr)
	} else {
		earlier, known := beforeSecond(two.RunStartedAt, by)
		switch {
		case two.HeadSHA != first.SHA:
			s.fail("attempt 2 of run %d ran at another staging commit, %s, not %s", runID, two.HeadSHA, first.SHA)
		case by.IsZero():
		case !known:
			unsure = true
			if !split.IsZero() {
				s.unread(fmt.Errorf("attempt 2 of run %d started at %s, in the same second as the group split at %s, and GitHub gives whole seconds, so whether it started before the split is unknown", runID, utcText(two.RunStartedAt), utcText(split)))
			}
		case !earlier:
			s.fail("attempt 2 of run %d started at %s, after %s", runID, utcText(two.RunStartedAt), byText)
		}
	}
	if err := cmp.Or(oneJobsErr, twoJobsErr); err != nil {
		s.unread(err)
		return
	}
	failedNames := map[string]int{}
	for _, job := range oneJobs {
		if job.RunAttempt == 1 && job.Conclusion != nil && *job.Conclusion == "failure" {
			failedNames[job.Name]++
		}
	}
	for _, name := range slices.Sorted(maps.Keys(failedNames)) {
		if count := failedNames[name]; count > 1 {
			unsure = true
			text := "two"
			if count > 2 {
				text = strconv.Itoa(count)
			}
			s.unread(fmt.Errorf("attempt 1 of run %d lists %s failed jobs named %s, so which of them attempt 2 ran again is unknown", runID, text, name))
		}
	}
	var ended time.Time
	for _, name := range slices.Sorted(maps.Keys(failedNames)) {
		if failedNames[name] > 1 {
			continue
		}
		var reruns []rehearsalJob
		for _, j := range twoJobs {
			if j.Name == name && j.RunAttempt == 2 {
				reruns = append(reruns, j)
			}
		}
		switch {
		case len(reruns) == 0:
			s.fail("attempt 2 of run %d did not run job %s again, which failed in attempt 1", runID, name)
			continue
		case len(reruns) > 1:
			unsure = true
			text := "two"
			if len(reruns) > 2 {
				text = strconv.Itoa(len(reruns))
			}
			s.unread(fmt.Errorf("attempt 2 of run %d lists %s jobs named %s, so which of them ran it again is unknown", runID, text, name))
			continue
		}
		rerun := reruns[0]
		switch {
		case rerun.Status != "completed":
			s.fail("attempt 2 of run %d lists job %s as %s, not completed", runID, name, rerun.Status)
		case rerun.Conclusion == nil:
			unsure = true
			s.unread(fmt.Errorf("attempt 2 of run %d lists job %s as completed with no conclusion, so whether it ran again is unknown", runID, name))
		case *rerun.Conclusion == "skipped" || *rerun.Conclusion == "cancelled":
			s.fail("attempt 2 of run %d lists job %s, which GitHub %s: it did not run again", runID, name, *rerun.Conclusion)
		case rerun.CompletedAt == nil:
			unsure = true
			s.unread(fmt.Errorf("attempt 2 of run %d lists job %s as completed with no completion time", runID, name))
		default:
			earlier, known := beforeSecond(*rerun.CompletedAt, by)
			switch {
			case by.IsZero():
			case !known:
				unsure = true
				if !split.IsZero() {
					s.unread(fmt.Errorf("attempt 2 of run %d ended job %s at %s, in the same second as the group split at %s, and GitHub gives whole seconds, so whether it ended before the split is unknown", runID, name, utcText(*rerun.CompletedAt), utcText(split)))
				}
			case !earlier:
				s.fail("attempt 2 of run %d ended job %s at %s, after %s", runID, name, utcText(*rerun.CompletedAt), byText)
			}
			if rerun.CompletedAt.After(ended) {
				ended = *rerun.CompletedAt
			}
		}
	}
	if oneErr == nil && len(failedNames) == 0 && conclusion == "failure" {
		s.unread(fmt.Errorf("attempt 1 of run %d failed, and its jobs list no failed job", runID))
		return
	}
	if s.failed() == before && !unsure && twoErr == nil && !ended.IsZero() && !split.IsZero() {
		s.note("run %d ran its failed jobs again at staging commit %s, attempt 2 from %s, the last of them ending at %s, before the split at %s", runID, first.SHA, utcText(two.RunStartedAt), utcText(ended), utcText(split))
	}
}

func (v *rehearsalView) merge405(s rehearsalStep) {
	stagings, stagingsErr := v.stagings()
	if stagingsErr != nil {
		s.unread(stagingsErr)
	}
	journal, journalErr := v.journal()
	if journalErr != nil {
		s.unread(journalErr)
	}
	inWindow := map[string]rehearsalStaging{}
	for _, st := range stagings {
		inWindow[st.ID] = st
	}
	type unit struct {
		staging string
		number  int
		head    string
	}
	unitOf := func(e rehearsalEntry) (unit, bool) {
		if len(e.Layers) == 0 {
			return unit{}, false
		}
		top := e.Layers[len(e.Layers)-1]
		return unit{staging: e.Staging, number: top.Number, head: top.Head}, true
	}
	judged := map[unit]bool{}
	untimed := false
	for _, first := range journal {
		u, ok := unitOf(first)
		st, listed := inWindow[first.Staging]
		if !ok || !listed || judged[u] || first.RefusedKind != "github_refused" || !strings.HasPrefix(first.RefusedReason, "status 405") {
			continue
		}
		if first.RefusedAt == nil {
			untimed = true
			s.unread(fmt.Errorf("journal row %d was refused with 405 and names no refusal time", first.ID))
			continue
		}
		if !v.inWindow(*first.RefusedAt) {
			continue
		}
		judged[u] = true
		var calls, unsure []rehearsalEntry
		unsureFirst := false
		for _, e := range journal {
			other, ok := unitOf(e)
			if !ok || other != u || e.ID <= first.ID || e.sent().After(v.until) {
				continue
			}
			refused := e.RefusedKind == "github_refused" || e.RefusedKind == "stack_merge_failed"
			_, late := v.answeredAfterWindow(e)
			switch {
			case late && rehearsalCall(e):
				unsureFirst = unsureFirst || len(calls) == 0
				unsure = append(unsure, e)
			case refused:
				calls = append(calls, e)
			case e.PostedAt == nil && (e.RefusedKind == "" || e.RefusedKind == refusedOutside):
			case e.Action == "success_posted" && e.ConfirmedAt != nil:
				calls = append(calls, e)
			default:
				unsureFirst = unsureFirst || len(calls) == 0
				unsure = append(unsure, e)
			}
		}
		if len(calls) > 1 {
			s.fail("#%d had a third merge call (journal row %d) after the 405 and the second call", u.number, calls[1].ID)
		}
		if gap := v.journalGap(st); gap != nil {
			s.unread(fmt.Errorf("#%d's merge call was refused with 405, and %w, so which calls the bot made after it is unknown", u.number, gap))
			continue
		}
		if len(calls) == 0 && len(unsure) == 0 {
			s.fail("#%d's merge call was refused with 405, and the bot made no second call", u.number)
			continue
		}
		if len(unsure) > 0 {
			s.unread(v.unsureCall(u.number, unsure[0]))
		}
		if len(calls) > 0 && !unsureFirst {
			v.secondCall(s, u.number, *first.RefusedAt, calls[0])
		}
	}
	switch {
	case len(judged) > 0:
		s.unread(errors.New(faultProxyUnknownAnswer))
	case !untimed && stagingsErr == nil && journalErr == nil:
		v.lacks(s, "the rehearsal lacks a merge call that GitHub refused with 405 in the window")
	}
}

func rehearsalCall(e rehearsalEntry) bool {
	return e.RefusedKind == "github_refused" || e.RefusedKind == "stack_merge_failed" || (e.Action == "success_posted" && e.ConfirmedAt != nil)
}

func (v *rehearsalView) unsureCall(number int, e rehearsalEntry) error {
	if by, late := v.answeredAfterWindow(e); late && rehearsalCall(e) {
		if by.IsZero() {
			return fmt.Errorf("#%d's journal row %d after the 405 posted its status at %s, in the window, and GitHub refused its call (%s) at no recorded time: the row names no refusal time and no failure post, so whether the call came in the window is unknown, so the count of calls in the window is unknown",
				number, e.ID, utcText(e.sent()), e.RefusedKind)
		}
		return fmt.Errorf("#%d's journal row %d after the 405 posted its status at %s, in the window, and its call was answered by %s, after the window ends at %s: whether the call came in the window is unknown, so the count of calls in the window is unknown",
			number, e.ID, utcText(e.sent()), utcText(by), utcText(v.until))
	}
	switch {
	case e.RefusedKind == "merged_outside_landing":
		return fmt.Errorf("#%d's journal row %d after the 405 is a merge the bot refused as outside the landing after its status post: it may have sent the call that made the merge, so the count of calls is unknown", number, e.ID)
	case e.RefusedKind != "" && e.RefusedAt == nil:
		return fmt.Errorf("#%d's journal row %d after the 405 was refused (%s) and names no refusal time: whether GitHub answered a merge call is unknown, so the count of calls is unknown", number, e.ID, e.RefusedKind)
	case e.Action == "found_done":
		return fmt.Errorf("#%d's journal row %d after the 405 found the merge done: whether the bot's own call made it or GitHub merged it otherwise is unknown, so the count of calls is unknown", number, e.ID)
	case e.Action == "failure_posted":
		return fmt.Errorf("#%d's journal row %d after the 405 is a post the bot revoked with no answer: the journal cannot tell whether it sent a merge call, so the count of calls is unknown", number, e.ID)
	}
	return fmt.Errorf("#%d's journal row %d after the 405 is %s with no answer: the journal cannot tell whether it sent a merge call, so the count of calls is unknown", number, e.ID, e.Action)
}

func (v *rehearsalView) secondCall(s rehearsalStep, number int, refused time.Time, second rehearsalEntry) {
	lower := second.IntendedAt
	if second.PostedAt != nil {
		lower = *second.PostedAt
	}
	earliest := refused.Add(mergeCallWait)
	if second.RefusedKind != "" {
		switch {
		case second.RefusedAt == nil:
			s.unread(fmt.Errorf("#%d's second merge call (journal row %d) was refused and names no refusal time, so whether it waited 1 minute is unknown", number, second.ID))
		case second.RefusedAt.Before(earliest):
			s.fail("#%d's second merge call came %s after the 405 at the latest, less than 1 minute", number, second.RefusedAt.Sub(refused))
		}
		s.fail("#%d's second merge call (journal row %d) did not merge: %s %s", number, second.ID, second.Action, second.RefusedReason)
		return
	}
	commit := second.Layers[len(second.Layers)-1].Commit
	mergedAt, ok, why, err := v.merged(number, commit)
	switch {
	case err != nil:
		s.unread(err)
	case !ok:
		s.fail("#%d's second merge call names merge commit %s, and %s", number, commit, why)
	case !mergedAt.Add(time.Second).After(earliest):
		s.fail("#%d's second merge call came %s after the 405 at the latest, less than 1 minute", number, mergedAt.Add(time.Second).Sub(refused))
	case lower.Before(earliest):
		s.unread(fmt.Errorf("#%d's second merge call came between %s and %s after the 405, so whether it waited 1 minute is unknown", number, lower.Sub(refused), mergedAt.Sub(refused)))
	default:
		s.note("#%d merged at the second call, %s or more after the 405", number, lower.Sub(refused))
	}
}

func (v *rehearsalView) silent(s rehearsalStep) {
	stagings, err := v.stagings()
	if err != nil {
		s.unread(err)
		return
	}
	found := false
	for _, st := range stagings {
		for _, l := range st.Left {
			if l.Reason != "not_ready" || !strings.Contains(l.Test, unansweredRead+"#"+strconv.Itoa(l.Number)) {
				continue
			}
			found = true
			v.silentMember(s, st, l)
			s.unread(fmt.Errorf(faultProxyAnswered, l.Number))
		}
	}
	if !found {
		v.lacks(s, "the rehearsal lacks a member that left because GitHub did not answer the merge bot's read of it")
	}
}

func (v *rehearsalView) silentMember(s rehearsalStep, st rehearsalStaging, l rehearsalLeft) {
	n := l.Number
	journal, journalErr := v.journal()
	v.silentNotMerged(s, st, l, journal, journalErr)
	above, aboveErr := v.layersAbove(st, n)
	if aboveErr != nil {
		s.unread(aboveErr)
	} else if len(above) == 0 {
		s.fail("#%d has no stack layer above it in staging %s, so the rehearsal lacks a stack whose lower layer GitHub leaves unanswered", n, st.ID)
	}
	for _, upper := range above {
		v.upperLeft(s, st, n, upper, journal, journalErr)
	}
	lines, linesErr := v.lines()
	var leave *rehearsalLine
	if linesErr != nil {
		s.unread(linesErr)
	} else if i := slices.IndexFunc(lines, func(line rehearsalLine) bool {
		return line.message == rehearsalStandstill && line.level == "WARNING" && line.fields["staging"] == st.ID &&
			line.fields["member"] == strconv.Itoa(n) && strings.HasPrefix(line.fields["reason"], fmt.Sprintf("#%d leaves", n))
	}); i >= 0 {
		leave = &lines[i]
	}
	if aboveErr == nil {
		v.othersMerged(s, st, l, above, leave, journal, journalErr)
	}
	if linesErr != nil {
		return
	}
	if leave == nil {
		s.fail("#%d left with no WARN line %q in the bot's log", n, rehearsalStandstill)
		return
	}
	since, waited, warnErr := warnWait(*leave)
	v.othersUnanswered(s, st, n, lines, *leave, since, warnErr)
	p, err := v.page(*leave, []string{"repo_json", "repo_text"}, cmp.Or(leave.fields["repo"], v.repo))
	switch {
	case err != nil:
		s.unread(err)
	case p.alert == "":
		s.fail("#%d's WARN line at %s has no page: %s", n, utcText(leave.at), p.none)
	default:
		s.note("#%d's WARN line at %s opened alert %s at %s", n, utcText(leave.at), p.alert, utcText(p.opened))
		delivery := ", and Cloud Monitoring logged no failed notification of it"
		if p.failed != "" {
			delivery = ", and Cloud Monitoring logged that its notification failed: " + p.failed
		}
		s.unread(fmt.Errorf("alert %s opened at %s for #%d's WARN line%s; whether the page reached Slack past the channel's Pub/Sub topic is only in the alert sink's log, which the check text does not name as a source",
			p.alert, utcText(p.opened), n, delivery))
	}
	if warnErr != nil {
		s.unread(warnErr)
		return
	}
	v.waited(s, st, n, leave.at, since, waited)
}

func (v *rehearsalView) othersUnanswered(s rehearsalStep, st rehearsalStaging, n int, lines []rehearsalLine, leave rehearsalLine, since time.Time, sinceErr error) {
	logged := map[string]bool{}
	for _, line := range lines {
		if line.message != rehearsalStandstill || line.level != "WARNING" || line.fields["staging"] != st.ID {
			continue
		}
		m := unansweredMember.FindStringSubmatch(line.fields["reason"])
		if m == nil || m[1] == strconv.Itoa(n) {
			continue
		}
		logged[m[1]] = true
		from, _, err := warnWait(line)
		switch {
		case cmp.Or(sinceErr, err) != nil:
			s.unread(fmt.Errorf("the bot's log at %s says %q, and whether that wait overlaps #%d's is unknown: %w", utcText(line.at), line.fields["reason"], n, cmp.Or(sinceErr, err)))
		case !from.After(leave.at) && !since.After(line.at):
			s.unread(fmt.Errorf("the bot's log at %s says %q, for a wait from %s that overlaps #%d's wait from %s to %s; the bot logs the landing's wait, not each member's silence, so whether GitHub left #%s unanswered while it left #%d unanswered is only in the fault proxy's log, which the check text does not name as a source",
				utcText(line.at), line.fields["reason"], utcText(from), n, utcText(since), utcText(leave.at), m[1], n))
		}
	}
	for _, other := range st.Left {
		if m := unansweredMember.FindStringSubmatch(other.Test); m != nil && m[1] != strconv.Itoa(n) && !logged[m[1]] {
			s.unread(fmt.Errorf("#%s left staging %s with %q, and the bot's log holds no WARN line of its wait, so whether GitHub left it unanswered while #%d waited is unknown", m[1], st.ID, other.Test, n))
		}
	}
}

func (v *rehearsalView) silentNotMerged(s rehearsalStep, st rehearsalStaging, l rehearsalLeft, journal []rehearsalEntry, journalErr error) {
	n := l.Number
	if journalErr != nil {
		s.unread(journalErr)
		return
	}
	m, held := holds(st, n)
	if !held {
		m = rehearsalMember{Number: n, Head: l.Head}
	}
	e, _, merged, err := v.receiptOf(journal, st.ID, m)
	switch {
	case err != nil:
		s.unread(err)
		return
	case merged:
		s.fail("#%d merged from staging %s (journal row %d), and it also left it because GitHub did not answer the merge bot's read of it", n, st.ID, e.ID)
		return
	}
	pull, err := v.pull(n)
	switch {
	case err != nil:
		s.unread(err)
		return
	case !pull.Merged:
		return
	case pull.MergedAt == nil:
		s.unread(fmt.Errorf("GitHub's pull request #%d is merged and names no merge time", n))
		return
	}
	from, by := v.departedAt(st, l)
	switch {
	case !from.IsZero() && !pull.MergedAt.Add(time.Second).After(from):
		s.fail("#%d merged at %s on GitHub, before it left staging %s at %s", n, utcText(*pull.MergedAt), st.ID, utcText(from))
	case !by.IsZero() && pull.MergedAt.After(by):
	default:
		s.unread(fmt.Errorf("GitHub merged #%d at %s, and it left staging %s %s, so whether it merged before it left is unknown", n, utcText(*pull.MergedAt), st.ID, departedText(from, by)))
	}
}

func (v *rehearsalView) upperLeft(s rehearsalStep, st rehearsalStaging, n int, upper stackLayer, journal []rehearsalEntry, journalErr error) {
	u := upper.member.Number
	ul, ok := departure(st, u)
	if !ok {
		s.fail("#%d left without the stack layer above it, #%d, which stayed in staging %s", n, u, st.ID)
		return
	}
	if ul.Reason != "layer_below_left" || ul.Test != "#"+strconv.Itoa(upper.below) {
		s.fail("#%d, the stack layer above #%d, left staging %s with reason %s (%s), not with #%d, the layer below it", u, n, st.ID, ul.Reason, ul.Test, upper.below)
	}
	from, by := v.departedAt(st, ul)
	switch {
	case !by.IsZero() && !by.After(v.until):
	default:
		s.unread(fmt.Errorf("#%d, the stack layer above #%d, left staging %s %s, so whether it left in the window is unknown", u, n, st.ID, departedText(from, by)))
	}
	if journalErr != nil {
		s.unread(journalErr)
		return
	}
	_, _, merged, err := v.receiptOf(journal, st.ID, upper.member)
	switch {
	case err != nil:
		s.unread(err)
	case merged:
		s.fail("#%d left without the stack layer above it, #%d, which merged from staging %s", n, u, st.ID)
	}
}

func warnWait(line rehearsalLine) (time.Time, time.Duration, error) {
	since, err := time.Parse(time.RFC3339Nano, line.fields["since"])
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("the WARN line at %s names no since time it waited from (%q)", utcText(line.at), line.fields["since"])
	}
	text := line.fields["waited"]
	waited, err := time.ParseDuration(text)
	if err != nil {
		ns, nsErr := strconv.ParseInt(text, 10, 64)
		if nsErr != nil {
			return time.Time{}, 0, fmt.Errorf("the WARN line at %s names no time it waited (%q)", utcText(line.at), text)
		}
		waited = time.Duration(ns)
	}
	return since, waited, nil
}

func (v *rehearsalView) othersMerged(s rehearsalStep, st rehearsalStaging, l rehearsalLeft, above []stackLayer, leave *rehearsalLine, journal []rehearsalEntry, journalErr error) {
	n := l.Number
	stack := map[int]bool{n: true}
	for _, upper := range above {
		stack[upper.member.Number] = true
	}
	var others []rehearsalMember
	for _, m := range st.Members {
		if !stack[m.Number] {
			others = append(others, m)
		}
	}
	if len(others) == 0 {
		s.fail("staging %s holds no member outside #%d's stack, so no other member could merge while GitHub left #%d unanswered", st.ID, n, n)
		return
	}
	if journalErr != nil {
		s.unread(journalErr)
		return
	}
	from, by := v.departedAt(st, l)
	stagings, _ := v.stagings()
	for _, o := range others {
		e, layer, ok, err := v.receiptOf(journal, st.ID, o)
		if err != nil {
			s.unread(err)
			continue
		}
		if ok {
			mergedAt, ok, why, err := v.merged(o.Number, layer.Commit)
			switch {
			case err != nil:
				s.unread(err)
			case !ok:
				s.fail("#%d merged from staging %s, and %s", o.Number, st.ID, why)
			case !from.IsZero() && !mergedAt.Add(time.Second).After(from):
				s.fail("#%d merged at %s, before #%d left at %s, so the landing did not wait on #%d for it", o.Number, utcText(mergedAt), n, utcText(from), n)
			case leave != nil && !mergedAt.Add(time.Second).After(leave.at):
				s.fail("#%d merged at %s, before #%d left: before the WARN line at %s, which the bot logs before the member leaves, so the landing did not wait on #%d for it", o.Number, utcText(mergedAt), n, utcText(leave.at), n)
			case !by.IsZero() && mergedAt.After(by):
				if e.Action == "found_done" {
					s.unread(foundDoneUnknown(e, st.ID, o.Number))
				}
			default:
				s.unread(fmt.Errorf("#%d merged at %s, and #%d left staging %s %s, so whether #%d merged after #%d left is unknown", o.Number, utcText(mergedAt), n, st.ID, departedText(from, by), o.Number, n))
			}
			continue
		}
		elsewhere := ""
		for _, later := range stagings {
			if later.ID == st.ID {
				continue
			}
			if m, ok := holds(later, o.Number); ok {
				if _, _, ok, _ := v.receiptOf(journal, later.ID, m); ok {
					elsewhere = later.ID
				}
			}
		}
		if elsewhere != "" {
			s.fail("#%d merged only after a new staging, %s, once #%d left staging %s", o.Number, elsewhere, n, st.ID)
		} else {
			s.fail("#%d did not merge after #%d left staging %s", o.Number, n, st.ID)
		}
	}
}

func (v *rehearsalView) waited(s rehearsalStep, st rehearsalStaging, n int, leave, since time.Time, waited time.Duration) {
	attempt, why, err := v.passedAttempt(st, since)
	switch {
	case err != nil:
		s.unread(err)
		return
	case why != "":
		s.fail("staging %s's run did not pass (%s), so its landing never waited for #%d", st.ID, why, n)
		return
	}
	passed, err := v.jobsEnded(attempt)
	switch {
	case err != nil:
		s.unread(err)
		return
	case passed.After(since):
		s.fail("#%d's WARN line at %s says its landing began to wait at %s, before run %d attempt %d passed at %s; the bot lands a staging only after its run passed",
			n, utcText(leave), utcText(since), attempt.ID, attempt.RunAttempt, utcText(passed))
		return
	}
	if d := leave.Sub(since) - waited; d > warnSkew || d < -warnSkew {
		s.fail("#%d's WARN line at %s says its landing waited %s from %s, and the time between them is %s", n, utcText(leave), waited, utcText(since), leave.Sub(since))
	}
	switch {
	case waited < landingWaitLimit:
		s.fail("#%d left after %s, before the 10-minute limit (the WARN line at %s counts from %s)", n, waited, utcText(leave), utcText(since))
	case waited > landingWaitLimit+landingWaitSlack:
		s.unread(fmt.Errorf("#%d left after %s, past the 10-minute limit and the %s the bot's cadence allows (the WARN line at %s counts from %s); the bot counts a member's silence on a clock it does not log, so whether GitHub left #%d unanswered for 10 minutes only at the end of that wait is unknown",
			n, waited, landingWaitSlack, utcText(leave), utcText(since), n))
	default:
		s.note("#%d left at %s, %s after its landing began to wait for it at %s", n, utcText(leave), waited, utcText(since))
	}
}

type stackLayer struct {
	member rehearsalMember
	below  int
}

func (v *rehearsalView) layersAbove(st rehearsalStaging, number int) ([]stackLayer, error) {
	pulls := map[int]rehearsalPull{}
	var unknown error
	for _, m := range st.Members {
		p, err := v.pull(m.Number)
		events, eventsErr := v.issueEvents(m.Number)
		if err := cmp.Or(err, eventsErr); err != nil {
			unknown = cmp.Or(unknown, err)
			continue
		}
		if p.Head.SHA != m.Head {
			unknown = cmp.Or(unknown, fmt.Errorf("#%d's pull request is at head %s, not its staged head %s in staging %s, so its branches are not the staged stack's", m.Number, p.Head.SHA, m.Head, st.ID))
			continue
		}
		if i := slices.IndexFunc(events, func(e rehearsalIssueEvent) bool {
			return (e.Event == "base_ref_changed" || e.Event == "automatic_base_change_succeeded") && !e.CreatedAt.Before(st.StartedAt)
		}); i >= 0 {
			unknown = cmp.Or(unknown, fmt.Errorf("#%d's base branch changed at %s (%s), after staging %s started at %s, so its base is not the staged stack's",
				m.Number, utcText(events[i].CreatedAt), events[i].Event, st.ID, utcText(st.StartedAt)))
			continue
		}
		pulls[m.Number] = p
	}
	if unknown != nil {
		return nil, unknown
	}
	layerOf := map[string]int{pulls[number].Head.Ref: number}
	var out []stackLayer
	for grew := true; grew; {
		grew = false
		for _, m := range st.Members {
			p := pulls[m.Number]
			below, on := layerOf[p.Base.Ref]
			if m.Number == number || !on || slices.ContainsFunc(out, func(x stackLayer) bool { return x.member.Number == m.Number }) {
				continue
			}
			out = append(out, stackLayer{member: m, below: below})
			layerOf[p.Head.Ref] = m.Number
			grew = true
		}
	}
	return out, nil
}

func (v *rehearsalView) restart(s rehearsalStep) {
	lines, err := v.lines()
	if err != nil {
		s.unread(err)
		return
	}
	stagings, stagingsErr := v.stagings()
	if stagingsErr != nil {
		s.unread(stagingsErr)
	}
	journal, journalErr := v.journal()
	if journalErr != nil {
		s.unread(journalErr)
	}
	partial := stagingsErr != nil || journalErr != nil
	processes := slices.DeleteFunc(v.processes(lines), func(p rehearsalProcess) bool {
		return v.log.App != "" && slices.ContainsFunc(p.lines, func(l rehearsalLine) bool { return l.app != "" && l.app != v.log.App })
	})
	judged, shown := false, false
	var details, unknownRestarts []string
	for _, st := range stagings {
		var began time.Time
		for _, e := range journal {
			if e.Staging == st.ID && (began.IsZero() || e.IntendedAt.Before(began)) {
				began = e.IntendedAt
			}
		}
		if began.IsZero() {
			continue
		}
		end := v.until
		if st.EndedAt != nil {
			end = *st.EndedAt
		}
		var old []rehearsalProcess
		var unsure []string
		stopped := false
		ran := map[string]bool{}
		for _, p := range processes {
			if _, joined := v.joinedAt(p, began); joined {
				continue
			}
			if _, on := v.windowOnAt(p); !p.started.IsZero() && !on {
				continue
			}
			first, last := p.lines[0].at, p.lines[len(p.lines)-1].at
			switch {
			case p.started.IsZero() && !first.Before(began):
				unsure = append(unsure, fmt.Sprintf("the process of pod %s logged first at %s, after the landing of staging %s began at %s, and the bot's log holds no start of it, so whether it ran when the landing began is unknown",
					p.pod, utcText(first), st.ID, utcText(began)))
			case !last.Before(began):
				old = append(old, p)
				stopped = stopped || p.stopped
				ran[p.pod] = true
			case p.shutdown || (p.stopped && !p.next.After(began)):
			default:
				unsure = append(unsure, fmt.Sprintf("the process of pod %s logged its last line at %s, before the landing began at %s (staging %s), and no line that it stopped before then, so whether it ran the landing is unknown",
					p.pod, utcText(last), utcText(began), st.ID))
				ran[p.pod] = true
			}
		}
		limit := end
		if stopped {
			limit = v.until
		}
		started := map[string]bool{}
		for _, p := range processes {
			if at, joined := v.joinedAt(p, began); joined && !at.After(limit) && !ran[p.pod] {
				started[p.pod] = true
			}
		}
		if len(started) > len(ran) {
			unsure = append(unsure, fmt.Sprintf("pods of the bot that started during the landing of staging %s, or after it where a process stopped, from %s to %s: %s; pods that the bot's log shows ran when it began: %s; a rollout replaces each pod, so a pod that ran the landing may be missing from the log, and whether the bot restarted during the landing is unknown",
				st.ID, utcText(began), utcText(limit), podCount(started), podCount(ran)))
		}
		switch {
		case !stopped:
		case v.log.Replicas == 0:
			unsure = append(unsure, fmt.Sprintf("the record holds no count of the bot's worker pods (--log-replicas), so whether the bot's log shows each pod that ran when the landing of staging %s began is unknown", st.ID))
		case len(ran) < v.log.Replicas:
			unsure = append(unsure, fmt.Sprintf("the bot's log shows %s of the bot's pods running when the landing of staging %s began at %s, and the bot runs %d worker pods (--log-replicas), so a pod that ran the landing may be missing from the log, and whether the bot restarted during the landing is unknown",
				podCount(ran), st.ID, utcText(began), v.log.Replicas))
		}
		var ranOn []string
		var last time.Time
		for _, p := range old {
			at := p.lines[len(p.lines)-1].at
			if at.After(last) {
				last = at
			}
			switch {
			case p.stopped:
			case at.After(end):
				ranOn = append(ranOn, fmt.Sprintf("the process of pod %s logged at %s, after the staging's end at %s, and logged no line that it stopped", p.pod, utcText(at), utcText(end)))
			default:
				unsure = append(unsure, fmt.Sprintf("the process of pod %s, which ran when the landing of staging %s began at %s, last logged at %s, and the bot's log holds no line that it stopped, so whether the bot restarted during the landing is unknown",
					p.pod, st.ID, utcText(began), utcText(at)))
			}
		}
		if stopped || (len(unsure) > 0 && len(ranOn) == 0) {
			v.mergedOnce(s, st, journal)
		}
		switch {
		case v.journalGap(st) != nil:
			continue
		case len(ranOn) > 0:
			if stopped {
				details = append(details, fmt.Sprintf("staging %s: %s", st.ID, strings.Join(ranOn, "; ")))
			}
			continue
		case len(unsure) > 0:
			unknownRestarts = append(unknownRestarts, unsure[0])
			continue
		case !stopped:
			continue
		case st.EndedAt != nil && !st.EndedAt.After(last):
			details = append(details, fmt.Sprintf("staging %s ended at %s, and the last process that ran when its landing began logged until %s", st.ID, utcText(*st.EndedAt), utcText(last)))
			continue
		}
		remaining, err := v.remainingAt(st, last)
		switch {
		case err != nil:
			judged = true
			s.unread(err)
			continue
		case len(remaining) == 0:
			details = append(details, fmt.Sprintf("staging %s: no member remained at %s, when the last process that ran when its landing began logged", st.ID, utcText(last)))
			continue
		}
		merges, _ := v.mergesFrom(journal, st.ID)
		var firstIntent time.Time
		first, row := 0, int64(0)
		for _, m := range remaining {
			for _, found := range merges[m.Number] {
				if found.row.Action == "found_done" {
					continue
				}
				if firstIntent.IsZero() || found.row.IntendedAt.Before(firstIntent) {
					firstIntent, first, row = found.row.IntendedAt, m.Number, found.row.ID
				}
			}
		}
		var on []rehearsalProcess
		for _, p := range processes {
			_, joined := v.joinedAt(p, began)
			at, windowOn := v.windowOnAt(p)
			if joined && windowOn && (firstIntent.IsZero() || !at.After(firstIntent)) {
				on = append(on, p)
			}
		}
		if len(on) == 0 {
			by := ""
			if !firstIntent.IsZero() {
				by = " by " + utcText(firstIntent) + ", when journal row " + strconv.FormatInt(row, 10) + " intended the first merge of a member that remained"
			}
			details = append(details, fmt.Sprintf("staging %s: no process that started after its landing began at %s logged %q for %s%s", st.ID, utcText(began), rehearsalWindowOn, v.repo, by))
			continue
		}
		judged, shown = true, true
		var stop time.Time
		stopPod, stopWhy := "", ""
		for _, p := range old {
			at, why := p.lines[len(p.lines)-1].at, "its last line"
			switch {
			case p.shutdown && p.shutAt.Add(landUnitBudget).After(at):
				at, why = p.shutAt.Add(landUnitBudget), fmt.Sprintf("%s after its line %q at %s: a merge unit it began before it shut down writes the journal for up to %s", landUnitBudget, rehearsalShuttingDown, utcText(p.shutAt), landUnitBudget)
			case !p.shutdown && p.next.After(at):
				at, why = p.next, "its pod's next start"
			}
			if at.After(stop) {
				stop, stopPod, stopWhy = at, p.pod, why
			}
		}
		if !firstIntent.IsZero() && !firstIntent.After(stop) {
			s.unread(fmt.Errorf("journal row %d intended #%d's merge at %s, and the process of pod %s, which ran when the landing of staging %s began, could write the journal until %s (%s), so whether a process that started after the restart made the merge is unknown",
				row, first, utcText(firstIntent), stopPod, st.ID, utcText(stop), stopWhy))
		}
		v.restartedLanding(s, st, last, journal, remaining)
	}
	if !shown {
		for _, u := range unknownRestarts {
			s.unread(errors.New(u))
		}
	}
	if judged || partial || len(unknownRestarts) > 0 {
		return
	}
	if len(details) == 0 {
		v.lacks(s, "the rehearsal lacks a restart during a landing: no process of the bot's container %s that ran when a staging's landing began stopped", v.log.Container)
		return
	}
	v.lacks(s, "the rehearsal lacks a restart during a landing: %s", strings.Join(details, "; "))
}

type rehearsalProcess struct {
	pod      string
	started  time.Time
	next     time.Time
	lines    []rehearsalLine
	stopped  bool
	shutdown bool
	shutAt   time.Time
}

func (v *rehearsalView) processes(lines []rehearsalLine) []rehearsalProcess {
	var out []rehearsalProcess
	current := map[string]int{}
	for _, line := range lines {
		pod := line.labels["pod_name"]
		if pod == "" {
			continue
		}
		i, running := current[pod]
		if line.message == rehearsalStarting || !running {
			if running {
				out[i].stopped = true
				out[i].next = line.at
			}
			p := rehearsalProcess{pod: pod}
			if line.message == rehearsalStarting {
				p.started = line.at
			}
			out = append(out, p)
			i = len(out) - 1
			current[pod] = i
		}
		out[i].lines = append(out[i].lines, line)
		if line.message == rehearsalShuttingDown {
			out[i].stopped = true
			out[i].shutdown = true
			if out[i].shutAt.IsZero() {
				out[i].shutAt = line.at
			}
		}
	}
	return out
}

func (v *rehearsalView) windowOnAt(p rehearsalProcess) (time.Time, bool) {
	for _, l := range p.lines {
		if l.message == rehearsalWindowOn && slices.ContainsFunc(windowRepositories(l.fields["repositories"]), func(repo string) bool { return strings.EqualFold(repo, v.repo) }) {
			return l.at, true
		}
	}
	return time.Time{}, false
}

func (v *rehearsalView) joinedAt(p rehearsalProcess, began time.Time) (time.Time, bool) {
	switch {
	case p.started.IsZero():
		return time.Time{}, false
	case p.started.After(began):
		return p.started, true
	}
	at, on := v.windowOnAt(p)
	return at, on && at.After(began)
}

func podCount(pods map[string]bool) string {
	if len(pods) == 0 {
		return "0"
	}
	return fmt.Sprintf("%d (%s)", len(pods), strings.Join(slices.Sorted(maps.Keys(pods)), ", "))
}

func windowRepositories(text string) []string {
	var repos []string
	if json.Unmarshal([]byte(text), &repos) == nil {
		return repos
	}
	inner, listed := strings.CutPrefix(text, "[")
	inner, closed := strings.CutSuffix(inner, "]")
	if !listed || !closed {
		return nil
	}
	return strings.Fields(inner)
}

func (v *rehearsalView) remainingAt(st rehearsalStaging, restart time.Time) ([]rehearsalMember, error) {
	var out []rehearsalMember
	for _, m := range st.Members {
		if l, left := departure(st, m.Number); left {
			from, by := v.departedAt(st, l)
			switch {
			case !by.IsZero() && by.Before(restart):
				continue
			case from.IsZero() || from.Before(restart):
				return nil, fmt.Errorf("#%d left staging %s %s, so whether it left before the restart at %s is unknown", m.Number, st.ID, departedText(from, by), utcText(restart))
			}
		}
		p, err := v.pull(m.Number)
		if err != nil {
			return nil, err
		}
		if p.Merged && p.MergedAt != nil {
			after, known := afterSecond(restart, *p.MergedAt)
			if !known {
				return nil, fmt.Errorf("GitHub merged #%d at %s, a time it gives in whole seconds, and the restart was at %s in that second, so whether #%d remained is unknown", m.Number, utcText(*p.MergedAt), utcText(restart), m.Number)
			}
			if after {
				continue
			}
		}
		out = append(out, m)
	}
	return out, nil
}

func (v *rehearsalView) mergedOnce(s rehearsalStep, st rehearsalStaging, journal []rehearsalEntry) {
	merges, unknown := v.mergesFrom(journal, st.ID)
	for _, m := range st.Members {
		found := merges[m.Number]
		if len(found) == 0 {
			continue
		}
		if len(found) > 1 {
			s.fail("#%d merged twice: journal rows %d and %d name merge commits %s and %s", m.Number, found[0].row.ID, found[1].row.ID, found[0].layer.Commit, found[1].layer.Commit)
		} else if err := unknown[m.Number]; err != nil {
			s.unread(fmt.Errorf("#%d merged from journal row %d, and another of its rows is unknown (%w), so whether it merged twice is unknown", m.Number, found[0].row.ID, err))
		}
		landed := *found[0].layer.LandedAt
		for _, e := range journal {
			posted := e.sent()
			if e.Staging != st.ID || posted.After(v.until) || !slices.ContainsFunc(e.Layers, func(l rehearsalLayer) bool { return l.Number == m.Number }) ||
				slices.ContainsFunc(found, func(f journalMerge) bool { return f.row.ID == e.ID }) {
				continue
			}
			refused := e.RefusedKind == "github_refused" || e.RefusedKind == "stack_merge_failed"
			noCall := e.Action == "found_done" || e.PostedAt == nil || (e.Action == "success_posted" && e.ConfirmedAt != nil)
			unanswered := e.RefusedKind == "merged_outside_landing" || e.Action == "failure_posted" || e.Action == "success_posted"
			after, known := afterSecond(posted, landed)
			by, late := v.answeredAfterWindow(e)
			answered := "at no recorded time"
			refusedFirst := false
			if e.RefusedAt != nil {
				answered = "at " + utcText(*e.RefusedAt)
				later, sure := afterSecond(*e.RefusedAt, landed)
				refusedFirst = sure && !later
			}
			switch {
			case refused && late:
				answer := fmt.Sprintf("at %s, after the window ends at %s", utcText(by), utcText(v.until))
				switch {
				case by.IsZero():
					answer = "at no recorded time: the row names no refusal time and no failure post"
				case e.RefusedAt == nil:
					answer = fmt.Sprintf("before its failure post at %s, after the window ends at %s", utcText(by), utcText(v.until))
				}
				s.unread(fmt.Errorf("#%d's journal row %d posted its status at %s, in the window, and GitHub refused its call (%s) %s, so whether the call came in the window is unknown",
					m.Number, e.ID, utcText(posted), e.RefusedKind, answer))
			case refused && known && after:
				s.fail("#%d had a merge call after it merged at %s: journal row %d posted its status at %s, before its call, which GitHub refused (%s)", m.Number, utcText(landed), e.ID, utcText(posted), e.RefusedKind)
			case refused && refusedFirst:
			case refused:
				s.unread(fmt.Errorf("#%d's journal row %d posted its status at %s, and GitHub refused the row's call (%s) %s, and #%d merged at %s, a time GitHub gives in whole seconds, so whether the call came after the merge is unknown", m.Number, e.ID, utcText(posted), e.RefusedKind, answered, m.Number, utcText(landed)))
			case noCall || !unanswered:
			default:
				s.unread(fmt.Errorf("#%d's journal row %d posted its status at %s, and #%d merged at %s, a time GitHub gives in whole seconds, and GitHub did not answer the row as a call (%s %s): the journal cannot tell whether it sent a merge call after the merge", m.Number, e.ID, utcText(posted), m.Number, utcText(landed), e.Action, e.RefusedKind))
			}
		}
	}
}

func (v *rehearsalView) restartedLanding(s rehearsalStep, st rehearsalStaging, restart time.Time, journal []rehearsalEntry, remaining []rehearsalMember) {
	merges, unknown := v.mergesFrom(journal, st.ID)
	for _, m := range remaining {
		if _, left := departure(st, m.Number); left {
			s.fail("#%d left staging %s after the restart at %s, and did not merge", m.Number, st.ID, utcText(restart))
			continue
		}
		if err := unknown[m.Number]; err != nil {
			s.unread(err)
			continue
		}
		found := merges[m.Number]
		switch {
		case len(found) == 0:
			s.fail("#%d did not merge after the restart at %s", m.Number, utcText(restart))
			continue
		case len(found) > 1:
			continue
		}
		layer := found[0].layer
		if layer.Head != m.Head {
			s.fail("#%d merged at another head after the restart: the journal's merge is of %s, and staging %s tested %s", m.Number, layer.Head, st.ID, m.Head)
			continue
		}
		mergedAt, ok, why, err := v.merged(m.Number, layer.Commit)
		switch {
		case err != nil:
			s.unread(err)
			continue
		case !ok:
			s.fail("#%d's merge after the restart at %s names merge commit %s, and %s", m.Number, utcText(restart), layer.Commit, why)
			continue
		}
		pull, err := v.pull(m.Number)
		if err != nil {
			s.unread(err)
			continue
		}
		if pull.Head.SHA != m.Head {
			s.fail("#%d merged at another head after the restart: GitHub's pull request is at %s, and staging %s tested %s", m.Number, pull.Head.SHA, st.ID, m.Head)
			continue
		}
		if found[0].row.Action == "found_done" {
			s.unread(fmt.Errorf("#%d's merge, at %s, has only journal row %d as its receipt, which found the merge done at %s: the journal holds no call that made it, so whether the bot merged #%d after the restart is unknown", m.Number, utcText(mergedAt), found[0].row.ID, utcText(found[0].row.IntendedAt), m.Number))
			continue
		}
		s.note("#%d merged once at %s, after the restart at %s, at its tested head", m.Number, utcText(mergedAt), utcText(restart))
	}
}
