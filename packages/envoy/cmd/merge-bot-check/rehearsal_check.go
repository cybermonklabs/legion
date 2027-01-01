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

// The rules of c-rehearsal-proof. Each step judges one part of rehearsal (1) from the records it
// names, and a FAIL stands only on records that were read: an absence over a record that was not
// read is UNKNOWN, and so is a fact whose only record the check text does not name.

const (
	// plantedFile is the file at the repository's root whose presence fails the proof repository's
	// tests (t-test-repo (2)).
	plantedFile = "fail-on-test-branch"
	// landingWaitLimit is the bot's LandingWaitLimit: a member whose facts GitHub leaves unanswered
	// leaves after it.
	landingWaitLimit = 10 * time.Minute
	// landingWaitSlack is the bot's one-minute ask cadence (MergeCallWait) and one more minute for
	// the pass of the landing that finds the limit reached.
	landingWaitSlack = 2 * time.Minute
	// mergeCallWait is the least time between a merge call GitHub refused with 405 and the next.
	mergeCallWait = time.Minute
	// pageWait is the longest time from a line that pages to the alert Cloud Monitoring opens for it.
	pageWait = 5 * time.Minute
	// warnSkew bounds the difference between a WARN line's time and the bot's clock reading, which
	// the line's waited field rounds to the second.
	warnSkew = 2 * time.Second
	// unansweredRead opens the reason of a member whose facts GitHub does not answer.
	unansweredRead = "GitHub does not answer the merge bot's read of "
	// mergeBot is the actor of the bot's comments in Dispatch.
	mergeBotKind, mergeBotID = "system", "merge-bot"
)

// The facts of rehearsal (1) that only the fault proxy's log holds. The check text names the bot's
// journal, GitHub and the bot's log as its sources, so these read UNKNOWN until it names that log.
const (
	faultProxyUnknownAnswer = "whether GitHub's answer to the merge was unknown when the bot's call was refused with 405 is only in the fault proxy's log, which the check text does not name as a source"
	faultProxyAnswered      = "how long GitHub left #%d's read unanswered, and whether it answered the other members' reads meanwhile, is only in the fault proxy's log, which the check text does not name as a source (the WARN line's since is when the landing began to wait)"
	secondRunRecord         = "the bot's record of both runs of run %d at staging commit %s, each with its run attempt and before the split, is t-second-run's record, and no bot code writes it yet"
)

var unansweredMember = regexp.MustCompile(`GitHub does not answer the merge bot's read of (?:the merge of )?#(\d+)`)

// checkRehearsal judges a record. A record of another repository than the one --repo names is no
// record of that repository: it reads UNKNOWN, and no step judges it.
func checkRehearsal(r *rehearsalRecord, o options) result {
	if o.repo != "" && !strings.EqualFold(o.repo, r.Repo) {
		var out result
		out.unread("the record is of %s, and --repo names %s", r.Repo, o.repo)
		return out
	}
	out, _ := judgeRehearsal(r)
	return out
}

// judgeRehearsal judges the record, and lists the reads a step asked for that the record lacks.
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

// failed counts the step's FAIL lines so far, so a step can tell whether a judgement added one.
func (s rehearsalStep) failed() int {
	return len(s.out.failures)
}

// receiptOf finds the journal's record of a member's merge from one staging: a layer GitHub merged
// in the window that is the member at its head. A row of the staging whose record of the member's
// merge is unknown makes the answer unknown where no other row records the merge.
func (v *rehearsalView) receiptOf(journal []rehearsalEntry, staging string, m rehearsalMember) (rehearsalEntry, rehearsalLayer, bool, error) {
	var unknown error
	for _, e := range journal {
		if e.Staging != staging {
			continue
		}
		layers, unknownLayers := v.landed(e)
		for _, layer := range layers {
			if layer.Number == m.Number && layer.Head == m.Head {
				return e, layer, true, nil
			}
		}
		unknown = cmp.Or(unknown, unknownLayers[m.Number])
	}
	return rehearsalEntry{}, rehearsalLayer{}, false, unknown
}

// journalMerge is one merge the journal records: the first row that records it, and its layer.
type journalMerge struct {
	row   rehearsalEntry
	layer rehearsalLayer
}

// mergesFrom lists, for each pull request, the distinct merge commits the journal records GitHub
// made of it from one staging in the window. A row that confirms a merge another row recorded is the
// same merge. A row whose record of a layer's merge is unknown makes that pull request unknown.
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

// sameMemberHeads reports whether two member lists hold the same pull requests at the same heads.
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

// distinct keeps the first of each repeated line: steps that read one unreadable record name it once.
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

// jobsEnded is when a run's attempt passed: the last completion of its jobs. GitHub updates a run
// after its jobs end, so the run's update time is no end. An attempt lists the jobs it ran and
// those of earlier attempts it kept; a job listed twice, or of a later attempt, is no record of it.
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

// merged checks a receipt against GitHub: the pull request merged in the window, with the receipt's
// commit. It gives the merge time GitHub records.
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
	if !v.inWindow(*p.MergedAt) {
		return *p.MergedAt, false, fmt.Sprintf("GitHub merged #%d at %s, outside the window", number, utcText(*p.MergedAt)), nil
	}
	return *p.MergedAt, true, "", nil
}

// lacks reports that the rehearsal lacks a step's part in the stagings Dispatch's staging routes
// list. Where the journal or the bot's log names a staging in the window that those routes do not
// list, that staging could hold the part: the lack is UNKNOWN, and names it.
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

// land: one whole group merged in land mode: a staging with no half and two or more members, none
// of which left, that holds each member of its group at its head, each with a receipt from the
// staging that GitHub confirms.
func (v *rehearsalView) land(s rehearsalStep) {
	stagings, err := v.stagings()
	if err != nil {
		s.unread(err)
		return
	}
	journal, journalErr := v.journal()
	groups, groupsErr := v.groups()
	var unknown error
	var part []string
	for _, st := range stagings {
		if st.HalfOf != nil || len(st.Members) < 2 || len(st.Left) > 0 {
			continue
		}
		if journalErr != nil {
			unknown = journalErr
			continue
		}
		var layers []rehearsalLayer
		var receiptErr error
		for _, m := range st.Members {
			_, layer, ok, err := v.receiptOf(journal, st.ID, m)
			switch {
			case err != nil:
				receiptErr = cmp.Or(receiptErr, err)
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
		for _, layer := range layers {
			_, ok, why, err := v.merged(layer.Number, layer.Commit)
			switch {
			case err != nil:
				unknown, confirmed = err, false
			case !ok:
				s.fail("#%d's receipt from staging %s names merge commit %s, and %s", layer.Number, st.ID, layer.Commit, why)
				return
			}
		}
		if confirmed {
			s.note("staging %s of group %s merged the whole group in land mode: %s", st.ID, st.GroupID, numbers(st.Members))
			return
		}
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

// chainLink is a member's commit in its staging's chain, and the commit below it.
type chainLink struct {
	place        int
	commit, prev string
}

var stagingMessage = regexp.MustCompile(`^merge bot staging: ([0-9a-f]{40,64}) \(#(\d+)\)\n?$`)

// chain walks a staging commit down its first parents to its base: one commit for each member,
// each with the message conflicts.stage writes.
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

// tree: after each merge in the window, main's tree is the tree of the member's staging commit,
// and the merge is on the default branch. Where main moved under the staging, the merge's tree is
// main's tree as it stood, with the change the staging commit tested applied.
func (v *rehearsalView) tree(s rehearsalStep) {
	// An UNKNOWN line this step adds, before or after the merges are listed, is a merge it could not
	// judge: the step lacks a merge only where it adds none.
	judged, unread := 0, len(s.out.unknown)
	stagings, err := v.stagings()
	if err != nil {
		s.unread(err)
		return
	}
	journal, err := v.journal()
	if err != nil {
		s.unread(err)
		return
	}
	byID := map[string]rehearsalStaging{}
	for _, st := range stagings {
		byID[st.ID] = st
	}
	type merge struct {
		staging string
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
		if _, ok := byID[e.Staging]; !ok {
			s.unread(fmt.Errorf("journal row %d records a merge from staging %s, which Dispatch's staging route does not list in the window", e.ID, e.Staging))
			continue
		}
		for _, unit := range sameCommit(layers) {
			if !seen[unit[0].Commit] {
				seen[unit[0].Commit] = true
				merges = append(merges, merge{staging: e.Staging, unit: unit})
			}
		}
	}
	links := map[string]map[int]chainLink{}
	broken := map[string]bool{}
	for _, m := range merges {
		// Whether the merge is on the default branch needs only its commit.
		number, commit := m.unit[len(m.unit)-1].Number, m.unit[0].Commit
		onMain, why, err := v.onDefaultBranch(commit)
		switch {
		case err != nil:
			s.unread(fmt.Errorf("#%d's merge: %w", number, err))
		case !onMain:
			s.fail("#%d's merge commit %s %s", number, commit, why)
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

// sameCommit splits a journal row's layers into the runs of layers that one merge commit holds.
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

// mergeTree judges one merge commit against the staging commits of the layers it holds, and
// reports whether it judged its tree. Whether the merge is on the default branch is judged also
// where its tree is unknown.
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

// treeDifference lists the paths where a merge's tree differs from the tree the staging tested,
// moved onto the merge's parent, as git merge-tree --merge-base=<below> gives it: the parent's
// files, with each file the staging commit changed from the commit below it set as the staging
// commit holds it, mode and type included. A file both main and the staging changed, each its own
// way, needs a three-way merge of its text, which the check does not make, and a path that one side
// holds as a file and the other as a directory is a conflict git settles its own way: both are
// unknown.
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
	// A file both sides removed, where each side added other files, may be a rename on each side,
	// which git reads as two renames that conflict. The check does not detect renames.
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
	slices.Sort(out)
	return out, nil
}

// addedInRemovedDir finds a path one side added since below under a directory that below holds and
// the other side holds nothing under.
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

// addedApart lists the paths one side added since below that the other side does not hold the same.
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

// mapUnion holds the keys of both maps.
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

// untestedLogged says whether the bot logged ERROR for a merge with an untested tree, and whether
// Cloud Monitoring opened an alert for it.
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

// plantedMember is a member whose staging commit adds the planted file, and the first staging whose
// commit for it at that head adds it.
type plantedMember struct {
	member rehearsalMember
	first  rehearsalStaging
}

// findPlanted finds the members whose staging commit adds the planted file at the repository's
// root: the tree of the member's commit in its staging's chain holds it, and the tree of the commit
// below it does not. A member whose head holds the file because a layer below it added it adds
// nothing. A member counts from the first staging whose commit for it adds the file. Each staging
// of a member is judged on its own chain, since the commit below the member's can differ between
// stagings; a member whose chain or trees are unread in a staging is UNKNOWN from that staging on,
// since which staging first added the file is then unknown.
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

// planted: the planted member left with its reason, in one comment of the bot's on its Dispatch
// issue, and did not merge; the others of its first staging ran again at their heads at a new
// staging commit and merged from it once its run passed.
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

// plantedLeft judges the planted member's departure: it left its group at its staged head, in the
// window, did not merge in the window, and the bot told the departure with its reason in one
// comment on its Dispatch issue. A departure whose bounds may lie after the window is unknown. The
// bot writes no comment on a pull request, so a comment there that tells the departure is of a
// writer the check cannot name: that reads UNKNOWN, once two of the bot's comments on the issue are
// ruled out.
func (v *rehearsalView) plantedLeft(s rehearsalStep, p plantedMember, stagings []rehearsalStaging) {
	n := p.member.Number
	pull, err := v.pull(n)
	if err != nil {
		s.unread(err)
		return
	}
	if pull.Merged {
		// A merge after the window is no merge of the rehearsal; one before it is no planted
		// member of the rehearsal's.
		switch {
		case pull.MergedAt == nil:
			s.unread(fmt.Errorf("GitHub's pull request #%d is merged and names no merge time", n))
			return
		case pull.MergedAt.Before(v.since):
			s.unread(fmt.Errorf("GitHub merged #%d at %s, before the window, so whether the rehearsal's staging held it is unknown", n, utcText(*pull.MergedAt)))
			return
		case !pull.MergedAt.After(v.until):
			s.fail("#%d merged, and it holds %s", n, plantedFile)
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
	header := fmt.Sprintf("#%d at %.12s left merge bot staging %s on %s.\n", n, l.Head, from.ID, v.repo)
	told := v.issueTold(l, from, header)
	if told.err == nil && told.failure == "" && told.count > 1 {
		s.fail("#%d left with its reason in %d comments on Dispatch's issue %s, not one", n, told.count, told.issue)
		return
	}
	comments, err := v.pullComments(n)
	if err != nil {
		s.unread(err)
		return
	}
	if i := slices.IndexFunc(comments, func(c rehearsalGitHubComment) bool { return strings.HasPrefix(c.Body, header) }); i >= 0 {
		s.unread(fmt.Errorf("#%d's departure from staging %s is told in comment %d on its pull request, by %s; no merge bot code writes a comment on a pull request, so whether it is the bot's is unknown",
			n, from.ID, comments[i].ID, comments[i].User.Login))
		return
	}
	switch {
	case told.err != nil:
		s.unread(told.err)
	case told.failure != "":
		s.fail("%s", told.failure)
	default:
		s.note("#%d left staging %s (%s) with its reason in %s", n, from.ID, l.Reason, l.Comment)
	}
}

// departureTold is the judgement of the Dispatch comment a departure links: the count of the
// bot's comments on the issue that tell the departure, and the FAIL or the unread record that
// stops the judgement.
type departureTold struct {
	count   int
	issue   string
	failure string
	err     error
}

// issueTold judges the Dispatch comment a departure links: the bot wrote it in the window, it tells
// the departure with a reason, and the issue is read. It counts the comments on the issue that tell
// the departure.
func (v *rehearsalView) issueTold(l rehearsalLeft, from rehearsalStaging, header string) departureTold {
	n := l.Number
	if !l.Told || l.Comment == "" {
		return departureTold{failure: fmt.Sprintf("#%d left with no reason: no comment on its Dispatch issue tells its departure from staging %s (%s), and the bot writes none on its pull request", n, from.ID, l.Reason)}
	}
	c, issue, ok, err := v.departureComment(l)
	switch {
	case err != nil:
		return departureTold{issue: issue, err: err}
	case !ok:
		return departureTold{issue: issue, failure: fmt.Sprintf("#%d left with no reason: its departure names comment %s, which Dispatch's issue %s does not hold", n, l.Comment, issue)}
	}
	reason, _, _ := strings.Cut(strings.TrimPrefix(c.Body, header+"Reason: "), "\n")
	var failure string
	switch {
	case c.Author.Kind != mergeBotKind || c.Author.ID != mergeBotID:
		failure = fmt.Sprintf("#%d's departure names comment %s, which %s/%s wrote, not the merge bot", n, l.Comment, c.Author.Kind, c.Author.ID)
	case c.DeletedAt != nil:
		failure = fmt.Sprintf("#%d's departure names comment %s, which was deleted at %s", n, l.Comment, utcText(*c.DeletedAt))
	case !v.inWindow(c.CreatedAt):
		failure = fmt.Sprintf("#%d's departure comment %s was written at %s, outside the window", n, l.Comment, utcText(c.CreatedAt))
	case !strings.HasPrefix(c.Body, header+"Reason: "):
		failure = fmt.Sprintf("#%d's departure comment %s does not tell its departure from staging %s at %.12s with a reason", n, l.Comment, from.ID, l.Head)
	case strings.TrimSpace(reason) == "":
		failure = fmt.Sprintf("#%d left with no reason: in its departure comment %s, the Reason line holds no words", n, l.Comment)
	}
	if failure != "" {
		return departureTold{issue: issue, failure: failure}
	}
	comments, err := v.dispatchComments(issue)
	if err != nil {
		return departureTold{issue: issue, err: err}
	}
	told := 0
	for _, other := range comments {
		if other.Author.Kind == mergeBotKind && other.Author.ID == mergeBotID && other.DeletedAt == nil && v.inWindow(other.CreatedAt) && strings.HasPrefix(other.Body, header) {
			told++
		}
	}
	return departureTold{count: told, issue: issue}
}

// othersRanAgain judges the others of the planted member's first staging: each ran again at its
// head, in a staging of its group or of the split that started after the first staging ended, and
// merged from it.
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
			_, layer, ok, err := v.receiptOf(journal, st.ID, o)
			if err != nil {
				unknown = cmp.Or(unknown, err)
				continue
			}
			if !ok {
				continue
			}
			merged = true
			v.mergedAfterPass(s, o, st, layer)
			break
		}
		switch {
		case merged:
		case unknown != nil:
			s.unread(unknown)
		default:
			s.fail("#%d did not merge after it ran again", o.Number)
		}
	}
}

// mergedAfterPass judges a member that ran again: GitHub merged the receipt's commit at the staged
// head, and after the attempt of its staging's run that governs the merge passed. That attempt is
// the last one that started at or before the merge; it passed at the staging's commit once its jobs
// ended, and GitHub showed it as passed by its last update. A merge between those two is unknown.
func (v *rehearsalView) mergedAfterPass(s rehearsalStep, o rehearsalMember, st rehearsalStaging, layer rehearsalLayer) {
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
	default:
		s.note("#%d ran again in staging %s and merged at %s, after its run passed at %s", o.Number, st.ID, utcText(mergedAt), utcText(passed))
	}
}

// passedAttempt reads the attempt of the staging's last run that governs a time: the last attempt
// that started at or before it. An attempt that did not pass at the staging's commit says why. GitHub
// gives times to the second, so a later attempt that started in the same second leaves the order
// unknown.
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
	if run.RunAttempt > 1 && run.RunStartedAt.Equal(at) {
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

// secondRun: the failed run of the planted member's first staging ran its failed job once more at
// the same staging commit, and that attempt ended before the group split. The bot's record of both
// runs is t-second-run's, which no bot code writes yet: that part reads UNKNOWN.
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
	// The split: the end of this staging, where the bot split it, or the start of its first half, or
	// of the first half of a staging that ran the same members again, or of the first later staging
	// of the group that holds fewer of them, where that is earlier.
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
		s.fail("the planted group did not split: no later staging of group %s holds part of staging %s", first.GroupID, first.ID)
		return
	}
	if first.EndedAt != nil && first.EndedAt.Before(split) {
		split = *first.EndedAt
	}
	v.retried(s, first, runID, split)
	s.unread(fmt.Errorf(secondRunRecord, runID, first.SHA))
}

// retried judges GitHub's record of the failed run: two attempts, both at the staging commit; the
// first failed, and the second ran each failed job of the first again, each rerun completing before
// the split. A run's update time is no end: GitHub updates a run after its jobs end. A job name
// that two failed jobs of the first attempt share names no one job, so its rerun is unknown.
func (v *rehearsalView) retried(s rehearsalStep, first rehearsalStaging, runID int64, split time.Time) {
	run, err := v.run(runID)
	if err != nil {
		s.unread(err)
		return
	}
	switch {
	case run.RunAttempt < 2:
		s.fail("no second run: run %d of staging %s has %d attempt", runID, first.ID, run.RunAttempt)
		return
	case run.RunAttempt > 2:
		s.fail("run %d of staging %s has %d attempts, not 2: the failed job ran more than once more", runID, first.ID, run.RunAttempt)
		return
	}
	one, oneErr := v.attempt(runID, 1)
	two, twoErr := v.attempt(runID, 2)
	oneJobs, oneJobsErr := v.jobs(runID, 1)
	twoJobs, twoJobsErr := v.jobs(runID, 2)
	if err := cmp.Or(oneErr, twoErr, oneJobsErr, twoJobsErr); err != nil {
		s.unread(err)
		return
	}
	before := s.failed()
	conclusion := "none"
	if one.Conclusion != nil {
		conclusion = *one.Conclusion
	}
	switch {
	case one.HeadSHA != first.SHA:
		s.fail("attempt 1 of run %d ran at another staging commit, %s, not %s", runID, one.HeadSHA, first.SHA)
	case conclusion != "failure":
		s.fail("attempt 1 of run %d concluded %s, not failure, so no failed job could run again", runID, conclusion)
	}
	switch {
	case two.HeadSHA != first.SHA:
		s.fail("attempt 2 of run %d ran at another staging commit, %s, not %s", runID, two.HeadSHA, first.SHA)
	case !two.RunStartedAt.Before(split):
		s.fail("attempt 2 of run %d started at %s, after the group split at %s", runID, utcText(two.RunStartedAt), utcText(split))
	}
	failedNames := map[string]int{}
	for _, job := range oneJobs {
		if job.RunAttempt == 1 && job.Conclusion != nil && *job.Conclusion == "failure" {
			failedNames[job.Name]++
		}
	}
	unsure := false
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
			s.fail("attempt 2 of run %d lists job %s as %s, not completed, and the group split at %s", runID, name, rerun.Status, utcText(split))
		case rerun.Conclusion == nil:
			unsure = true
			s.unread(fmt.Errorf("attempt 2 of run %d lists job %s as completed with no conclusion, so whether it ran again is unknown", runID, name))
		case *rerun.Conclusion == "skipped" || *rerun.Conclusion == "cancelled":
			s.fail("attempt 2 of run %d lists job %s, which GitHub %s: it did not run again", runID, name, *rerun.Conclusion)
		case rerun.CompletedAt == nil:
			unsure = true
			s.unread(fmt.Errorf("attempt 2 of run %d lists job %s as completed with no completion time", runID, name))
		case !rerun.CompletedAt.Before(split):
			s.fail("attempt 2 of run %d ended job %s at %s, after the group split at %s", runID, name, utcText(*rerun.CompletedAt), utcText(split))
		case rerun.CompletedAt.After(ended):
			ended = *rerun.CompletedAt
		}
	}
	if len(failedNames) == 0 && conclusion == "failure" {
		s.unread(fmt.Errorf("attempt 1 of run %d failed, and its jobs list no failed job", runID))
		return
	}
	if s.failed() == before && !unsure && !ended.IsZero() {
		s.note("run %d ran its failed jobs again at staging commit %s, attempt 2 from %s, the last of them ending at %s, before the split at %s", runID, first.SHA, utcText(two.RunStartedAt), utcText(ended), utcText(split))
	}
}

// merge405: a merge call GitHub refused with 405 in the window was made once more, 1 minute or
// more after the refusal, and that call merged; there was no third call. After the 405, a call is a
// journal row GitHub answered with a refusal, with or without its time, or a merge the bot confirmed
// after its status post. A row that found the merge done, a post the bot revoked with no answer, a
// post not yet confirmed, and a merge the bot refused as outside the landing after its status post
// may or may not be a call, so the count is unknown where one comes before the second call or
// after it. The bot sends a merge call only after its status post, so a row with no
// post, and no refusal GitHub answered, is no call; and a row intended after the window is none of
// the rehearsal's.
func (v *rehearsalView) merge405(s rehearsalStep) {
	stagings, err := v.stagings()
	if err != nil {
		s.unread(err)
		return
	}
	journal, err := v.journal()
	if err != nil {
		s.unread(err)
		return
	}
	inWindow := map[string]bool{}
	for _, st := range stagings {
		inWindow[st.ID] = true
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
		if !ok || !inWindow[first.Staging] || judged[u] || first.RefusedKind != "github_refused" || !strings.HasPrefix(first.RefusedReason, "status 405") {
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
			if !ok || other != u || e.ID <= first.ID || e.IntendedAt.After(v.until) {
				continue
			}
			refused := e.RefusedKind == "github_refused" || e.RefusedKind == "stack_merge_failed"
			switch {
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
		switch {
		case len(calls) > 1:
			s.fail("#%d had a third merge call (journal row %d) after the 405 and the second call", u.number, calls[1].ID)
		case len(calls) == 0 && len(unsure) == 0:
			s.fail("#%d's merge call was refused with 405, and the bot made no second call", u.number)
			continue
		}
		if len(unsure) > 0 {
			s.unread(unsureCall(u.number, unsure[0]))
		}
		if len(calls) > 0 && !unsureFirst {
			v.secondCall(s, u.number, *first.RefusedAt, calls[0])
		}
	}
	switch {
	case len(judged) > 0:
		s.unread(errors.New(faultProxyUnknownAnswer))
	case !untimed:
		v.lacks(s, "the rehearsal lacks a merge call that GitHub refused with 405 in the window")
	}
}

func unsureCall(number int, e rehearsalEntry) error {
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

// secondCall judges the call after the 405. The call lies between its status post (or its intent)
// and GitHub's answer: the refusal, or the merge GitHub records. It came too soon where the answer
// came less than 1 minute after the 405, and it is unknown whether it did where only the post did.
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
	case mergedAt.Before(earliest):
		s.fail("#%d's second merge call came %s after the 405 at the latest, less than 1 minute", number, mergedAt.Sub(refused))
	case lower.Before(earliest):
		s.unread(fmt.Errorf("#%d's second merge call came between %s and %s after the 405, so whether it waited 1 minute is unknown", number, lower.Sub(refused), mergedAt.Sub(refused)))
	default:
		s.note("#%d merged at the second call, %s or more after the 405", number, lower.Sub(refused))
	}
}

// silent: the member whose facts GitHub left unanswered left 10 minutes after its landing could
// first wait for it, with the stack layers above it, a WARN line and a page; the others merged
// from the same staging after it left. That GitHub answered the others during the wait is only in
// the fault proxy's log: that part reads UNKNOWN.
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
	// The layers above: members of the staging whose base branch is the member's head branch, and
	// so on up. Dispatch's staging route serves no lower layer of a member (MergeBotMemberV2's rank
	// holds none), so the stack is read from the pull requests' branches.
	above, aboveErr := v.layersAbove(st, n)
	if aboveErr != nil {
		s.unread(aboveErr)
	} else if len(above) == 0 {
		s.fail("#%d has no stack layer above it in staging %s, so the rehearsal lacks a stack whose lower layer GitHub leaves unanswered", n, st.ID)
	}
	for _, upper := range above {
		v.upperLeft(s, st, n, upper, journal, journalErr)
	}
	// The WARN line of the departure.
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
	// The others: members outside the stack, which merge from this staging after the member left.
	// With the stack unread, which members are the others is unknown.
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
	p, err := v.page(*leave, []string{"repo_json", "repo_text"}, v.repo)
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

// othersUnanswered reads the other members whose reads GitHub left unanswered in the staging. A
// WARN line names the landing's wait, from since to the line, and the bot counts each member's
// silence on a clock it does not log: a WARN line that names another member's unanswered read, over
// a wait that overlaps the member's, does not show that GitHub left both unanswered at once, which
// only the fault proxy's log holds. It reads UNKNOWN, as does a departure for another unanswered
// read with no such line.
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

// silentNotMerged: the member GitHub left unanswered did not merge from its staging, and GitHub did
// not merge it before it left.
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
	case !from.IsZero() && pull.MergedAt.Before(from):
		s.fail("#%d merged at %s on GitHub, before it left staging %s at %s", n, utcText(*pull.MergedAt), st.ID, utcText(from))
	case !by.IsZero() && pull.MergedAt.After(by):
	default:
		s.unread(fmt.Errorf("GitHub merged #%d at %s, and it left staging %s %s, so whether it merged before it left is unknown", n, utcText(*pull.MergedAt), st.ID, departedText(from, by)))
	}
}

// upperLeft judges a stack layer above the member: it left the staging with the member, as the
// layer whose lower layer left, in the window, and did not merge from it.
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

// warnWait reads the wait a WARN departure line names: since, when its landing began to wait, and
// waited, which the bot logs as Go's text of a duration rounded to the second (JSON's nanoseconds
// are read too).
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

// othersMerged judges the members outside the silent member's stack: each merged from the same
// staging, and GitHub merged it after the member left. departedAt bounds the departure; the WARN
// line, which the bot logs before the member leaves, also bounds it from below. A merge between the
// bounds is unknown.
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
		_, layer, ok, err := v.receiptOf(journal, st.ID, o)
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
			case !from.IsZero() && mergedAt.Before(from):
				s.fail("#%d merged at %s, before #%d left at %s, so the landing did not wait on #%d for it", o.Number, utcText(mergedAt), n, utcText(from), n)
			case leave != nil && mergedAt.Before(leave.at):
				s.fail("#%d merged at %s, before #%d left: before the WARN line at %s, which the bot logs before the member leaves, so the landing did not wait on #%d for it", o.Number, utcText(mergedAt), n, utcText(leave.at), n)
			case !by.IsZero() && mergedAt.After(by):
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

// waited judges the time the member's landing waited for it, as the bot's WARN line names it: from
// since, when the landing began to wait, to the line. The bot lands a staging only after its run
// passed, so the attempt of the staging's run that governs since passed, and its jobs ended by
// since. The line's time less since is the time it names, and that time is not less than the
// 10-minute limit. The bot leaves a member once its silence reaches the limit, and counts that
// silence on a clock it does not log, so a wait past the limit and the slack of the bot's cadence
// may be a silence that began late: that is unknown.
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

// stackLayer is a member stacked on another member of the staging, the layer below it.
type stackLayer struct {
	member rehearsalMember
	below  int
}

// layersAbove lists the members of the staging stacked on the member: a pull request whose base
// branch is the head branch of the member or of a layer above it. A pull request's branches are the
// staged stack's only at the staged head, and only where its base branch did not change after the
// staging started, which GitHub's issue events record; a member at another head, or whose base
// changed, is unknown.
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

// restart: the bot restarted during a landing, and then merged each remaining member once, at its
// tested head. The bot runs as a rolling update of its pods, and a landing runs in the merge
// window's passes, which one process at a time holds. A landing is a staging with journal rows: it
// began at the earliest intent of its rows. A process is the lines of one pod of the bot's container
// from a "dispatch: starting" line, or from the first line where the window holds no start, to the
// next start. The old processes are those that started at or before the landing began and logged
// at or after it; one that logged only before it, and no line that it stopped before it, may have
// run the landing: that is unknown. The bot restarted during the landing where each old process
// stopped, with a "dispatch: shutting down" line or a later start of its pod, while the staging was
// active, a member remained when the last of them logged, and a process that started after the
// landing began logged "dispatch: merge window on" for the repository by the first merge of a
// remaining member, and held the merge window's lease for a pass that ended at or after that merge.
// An old process that logged after the staging ended, with no line that it stopped, ran on: no
// restart; one that did neither may have stopped or not: that is unknown. An old process that
// logged no shutdown ran until its pod's next start, so a remaining member's merge before that start
// may be its merge: that is unknown too.
func (v *rehearsalView) restart(s rehearsalStep) {
	lines, err := v.lines()
	if err != nil {
		s.unread(err)
		return
	}
	stagings, err := v.stagings()
	if err != nil {
		s.unread(err)
		return
	}
	journal, err := v.journal()
	if err != nil {
		s.unread(err)
		return
	}
	processes := v.processes(lines)
	judged := false
	var details []string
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
		for _, p := range processes {
			if !p.started.IsZero() && p.started.After(began) {
				continue
			}
			last := p.lines[len(p.lines)-1].at
			switch {
			case !last.Before(began):
				old = append(old, p)
				stopped = stopped || p.stopped
			case p.shutdown || (p.stopped && !p.next.After(began)):
			default:
				unsure = append(unsure, fmt.Sprintf("the process of pod %s logged its last line at %s, before the landing began at %s (staging %s), and no line that it stopped before then, so whether it ran the landing is unknown",
					p.pod, utcText(last), utcText(began), st.ID))
			}
		}
		if !stopped {
			continue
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
		switch {
		case len(ranOn) > 0:
			details = append(details, fmt.Sprintf("staging %s: %s", st.ID, strings.Join(ranOn, "; ")))
			continue
		case len(unsure) > 0:
			judged = true
			s.unread(errors.New(unsure[0]))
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
		var firstMerge time.Time
		first := 0
		for _, m := range remaining {
			for _, found := range merges[m.Number] {
				if firstMerge.IsZero() || found.layer.LandedAt.Before(firstMerge) {
					firstMerge, first = *found.layer.LandedAt, m.Number
				}
			}
		}
		if i := slices.IndexFunc(old, func(p rehearsalProcess) bool { return !p.shutdown && !firstMerge.IsZero() && !firstMerge.After(p.next) }); i >= 0 {
			judged = true
			s.unread(fmt.Errorf("#%d merged at %s, before pod %s started again at %s: the pod's old process, which ran when the landing of staging %s began, logged last at %s and no shutdown, so whether it made the merge is unknown",
				first, utcText(firstMerge), old[i].pod, utcText(old[i].next), st.ID, utcText(old[i].lines[len(old[i].lines)-1].at)))
			continue
		}
		var on []rehearsalProcess
		for _, p := range processes {
			if p.started.After(began) && slices.ContainsFunc(p.lines, func(l rehearsalLine) bool {
				return l.message == rehearsalWindowOn && (firstMerge.IsZero() || !l.at.After(firstMerge)) &&
					slices.ContainsFunc(windowRepositories(l.fields["repositories"]), func(repo string) bool { return strings.EqualFold(repo, v.repo) })
			}) {
				on = append(on, p)
			}
		}
		if len(on) == 0 {
			by := ""
			if !firstMerge.IsZero() {
				by = " by " + utcText(firstMerge) + ", the first merge of a member that remained"
			}
			details = append(details, fmt.Sprintf("staging %s: no process that started after its landing began at %s logged %q for %s%s", st.ID, utcText(began), rehearsalWindowOn, v.repo, by))
			continue
		}
		judged = true
		if !firstMerge.IsZero() && !slices.ContainsFunc(on, func(p rehearsalProcess) bool {
			return slices.ContainsFunc(p.lines, func(l rehearsalLine) bool {
				return l.fields["lease"] == rehearsalWindowLease && l.message != rehearsalPassSkipped && slices.Contains(rehearsalPassLines, l.message) && !l.at.Before(firstMerge)
			})
		}) {
			s.unread(fmt.Errorf("no process that started after the landing of staging %s began at %s and logged %q for %s logged a merge-window pass that ran at or after %s, when #%d merged, so whether a new process ran the landing is unknown",
				st.ID, utcText(began), rehearsalWindowOn, v.repo, utcText(firstMerge), first))
			continue
		}
		v.restartedLanding(s, st, last, journal, remaining)
	}
	if judged {
		return
	}
	if len(details) == 0 {
		v.lacks(s, "the rehearsal lacks a restart during a landing: no process of the bot's container %s that ran when a staging's landing began stopped", v.log.Container)
		return
	}
	v.lacks(s, "the rehearsal lacks a restart during a landing: %s", strings.Join(details, "; "))
}

// rehearsalProcess is one Dispatch process of the bot's container, as its lines show it: one pod's
// lines from a "dispatch: starting" line to the next, or from the first line of the window where
// the window holds no start (started is zero). It stopped where it logged "dispatch: shutting
// down" (shutdown), or a later start of its pod follows it (next is that start).
type rehearsalProcess struct {
	pod      string
	started  time.Time
	next     time.Time
	lines    []rehearsalLine
	stopped  bool
	shutdown bool
}

// processes splits the bot's lines into its processes, in the order each first logged.
func (v *rehearsalView) processes(lines []rehearsalLine) []rehearsalProcess {
	var out []rehearsalProcess
	current := map[string]int{}
	for _, line := range lines {
		pod := line.labels["pod_name"]
		if !v.botLine(line) || pod == "" {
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
		}
	}
	return out
}

// windowRepositories reads the repositories a "dispatch: merge window on" line names: a JSON list,
// or slog's text of a list, [a b].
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

// remainingAt lists the members of a staging that GitHub had not merged and that had not left at
// the restart. A departure whose bounds hold the restart makes the list unknown.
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
		if p.Merged && p.MergedAt != nil && p.MergedAt.Before(restart) {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

// restartedLanding judges a landing the bot restarted in, from the journal rows of its staging: no
// member merged twice or had a merge call after it merged, and each member that remained at the
// restart merged once, at its tested head. A row that confirms a merge another row recorded is the
// same merge. After a member merged, a refusal is a call; a status post GitHub did not answer, a
// post the bot revoked, and a merge the bot refused as outside the landing after its post may be
// one; a row that found the merge done, or holds only an intent, is none, and so is a row intended
// after the window.
func (v *rehearsalView) restartedLanding(s rehearsalStep, st rehearsalStaging, restart time.Time, journal []rehearsalEntry, remaining []rehearsalMember) {
	merges, unknown := v.mergesFrom(journal, st.ID)
	for _, m := range st.Members {
		found := merges[m.Number]
		if len(found) == 0 {
			continue
		}
		if len(found) > 1 {
			s.fail("#%d merged twice: journal rows %d and %d name merge commits %s and %s", m.Number, found[0].row.ID, found[1].row.ID, found[0].layer.Commit, found[1].layer.Commit)
		}
		landed := *found[0].layer.LandedAt
		for _, e := range journal {
			if e.Staging != st.ID || !e.IntendedAt.After(landed) || e.IntendedAt.After(v.until) || !slices.ContainsFunc(e.Layers, func(l rehearsalLayer) bool { return l.Number == m.Number }) {
				continue
			}
			switch {
			case e.RefusedKind == "github_refused" || e.RefusedKind == "stack_merge_failed":
				s.fail("#%d had a merge call after it merged at %s: journal row %d, intended at %s, which GitHub refused (%s)", m.Number, utcText(landed), e.ID, utcText(e.IntendedAt), e.RefusedKind)
			case e.Action == "found_done" || e.PostedAt == nil || (e.Action == "success_posted" && e.ConfirmedAt != nil):
			case e.RefusedKind == "merged_outside_landing" || e.Action == "failure_posted" || e.Action == "success_posted":
				s.unread(fmt.Errorf("#%d's journal row %d, intended at %s after it merged at %s, is a status post (%s %s) that GitHub did not answer as a call: the journal cannot tell whether it sent a merge call", m.Number, e.ID, utcText(e.IntendedAt), utcText(landed), e.Action, e.RefusedKind))
			}
		}
	}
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
		s.note("#%d merged once at %s, after the restart at %s, at its tested head", m.Number, utcText(mergedAt), utcText(restart))
	}
}
