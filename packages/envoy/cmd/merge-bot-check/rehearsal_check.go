package main

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The rules of c-rehearsal-proof. Each step judges one part of rehearsal (1) from the records it
// names, and a FAIL stands only on records that were read: an absence over a record that was not
// read is UNKNOWN.

const (
	// plantedFile is the file whose presence fails the proof repository's tests (t-test-repo (2)).
	plantedFile = "fail-on-test-branch"
	// landingWaitLimit is the bot's LandingWaitLimit: a member whose facts GitHub leaves unanswered
	// leaves after it.
	landingWaitLimit = 10 * time.Minute
	// landingWaitSlack is the bot's one-minute ask cadence (MergeCallWait) and one more minute for
	// the pass of the landing that finds the limit reached.
	landingWaitSlack = 2 * time.Minute
	// mergeCallWait is the least time between a merge call GitHub refused with 405 and the next.
	mergeCallWait = time.Minute
	// unansweredRead opens the reason of a member whose facts GitHub does not answer.
	unansweredRead = "GitHub does not answer the merge bot's read of "
)

var commentID = regexp.MustCompile(`#issuecomment-(\d+)$`)

var unansweredMember = regexp.MustCompile(`GitHub does not answer the merge bot's read of (?:the merge of )?#(\d+)`)

func checkRehearsal(r *rehearsalRecord, o options) result {
	out, _ := judgeRehearsal(r)
	if o.repo != "" && o.repo != r.Repo {
		out.unread("the record is of %s, and --repo names %s", r.Repo, o.repo)
	}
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
	v := &rehearsalView{reads: reads, repo: r.Repo, since: r.Since.UTC(), until: r.Until.UTC(), days: rehearsalDays(r.Since, r.Until)}
	out.summary = append(out.summary, fmt.Sprintf("rehearsal of %s from %s to %s", r.Repo, v.since.Format(time.RFC3339), v.until.Format(time.RFC3339)))
	v.land(rehearsalStep{name: "land", out: &out})
	v.tree(rehearsalStep{name: "tree", out: &out})
	planted := v.planted(rehearsalStep{name: "planted", out: &out})
	v.secondRun(rehearsalStep{name: "second-run", out: &out}, planted)
	v.merge405(rehearsalStep{name: "merge-405", out: &out})
	v.silent(rehearsalStep{name: "silent", out: &out})
	v.restart(rehearsalStep{name: "restart", out: &out})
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

func receipt(e rehearsalEntry) bool {
	return e.ConfirmedAt != nil && (e.Action == "success_posted" || e.Action == "found_done")
}

// receiptOf finds the journal's receipt of a member's merge from one staging: a confirmed merge
// whose layer is the member at its head.
func receiptOf(journal []rehearsalEntry, staging string, m rehearsalMember) (rehearsalEntry, rehearsalLayer, bool) {
	for _, e := range journal {
		if e.Staging != staging || !receipt(e) {
			continue
		}
		for _, layer := range e.Layers {
			if layer.Number == m.Number && layer.Head == m.Head {
				return e, layer, true
			}
		}
	}
	return rehearsalEntry{}, rehearsalLayer{}, false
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

func utcText(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// passedAt is the time the staging's last run passed: the run's last update with conclusion success.
func (v *rehearsalView) passedAt(s rehearsalStaging) (time.Time, bool, error) {
	if len(s.Pushes) == 0 || s.Pushes[len(s.Pushes)-1].Run == 0 {
		return time.Time{}, false, nil
	}
	run, err := v.run(s.Pushes[len(s.Pushes)-1].Run)
	if err != nil {
		return time.Time{}, false, err
	}
	if run.Conclusion == nil || *run.Conclusion != "success" {
		return time.Time{}, false, nil
	}
	return run.UpdatedAt, true, nil
}

// merged checks a receipt against GitHub: the pull request merged, with the receipt's commit.
func (v *rehearsalView) merged(number int, commit string) (bool, string, error) {
	p, err := v.pull(number)
	if err != nil {
		return false, "", err
	}
	if !p.Merged || p.MergeCommitSHA == nil || *p.MergeCommitSHA != commit {
		sha := "none"
		if p.MergeCommitSHA != nil {
			sha = *p.MergeCommitSHA
		}
		return false, fmt.Sprintf("GitHub's pull request #%d says merged=%t with merge commit %s", number, p.Merged, sha), nil
	}
	return true, "", nil
}

// land: one whole group merged in land mode: a staging with no half and two or more members, none
// of which left, each with a receipt from it that GitHub confirms.
func (v *rehearsalView) land(s rehearsalStep) {
	stagings, err := v.stagings()
	if err != nil {
		s.unread(err)
		return
	}
	journal, journalErr := v.journal()
	groups, groupsErr := v.groups()
	var unknown error
	for _, st := range stagings {
		if st.HalfOf != nil || len(st.Members) < 2 || len(st.Left) > 0 {
			continue
		}
		if journalErr != nil {
			unknown = journalErr
			continue
		}
		var layers []rehearsalLayer
		for _, m := range st.Members {
			if _, layer, ok := receiptOf(journal, st.ID, m); ok {
				layers = append(layers, layer)
			}
		}
		if len(layers) < len(st.Members) {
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
		confirmed := true
		for _, layer := range layers {
			ok, why, err := v.merged(layer.Number, layer.Commit)
			switch {
			case err != nil:
				unknown, confirmed = err, false
			case !ok:
				s.fail("#%d's receipt from staging %s names merge commit %s, and %s", layer.Number, st.ID, layer.Commit, why)
				return
			}
		}
		if confirmed {
			s.note("staging %s of group %s merged whole in land mode: %s", st.ID, st.GroupID, numbers(st.Members))
			return
		}
	}
	if unknown != nil {
		s.unread(unknown)
		return
	}
	s.fail("the rehearsal lacks a group that merged whole: no staging with two or more members in land mode merged each of them")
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

// tree: after each merge, main's tree is the tree of the member's staging commit. Where main
// moved under the staging, the merge's change is compared with the staging commit's change.
func (v *rehearsalView) tree(s rehearsalStep) {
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
	judged, unread := 0, len(s.out.unknown)
	for _, st := range stagings {
		var merges [][]rehearsalLayer
		seen := map[string]bool{}
		for _, e := range journal {
			if e.Staging != st.ID || !receipt(e) {
				continue
			}
			for _, unit := range sameCommit(e.Layers) {
				if !seen[unit[0].Commit] {
					seen[unit[0].Commit] = true
					merges = append(merges, unit)
				}
			}
		}
		if len(merges) == 0 {
			continue
		}
		links, err := v.chain(st)
		if err != nil {
			s.unread(err)
			continue
		}
		for _, unit := range merges {
			if v.mergeTree(s, st, links, unit) {
				judged++
			}
		}
	}
	if judged == 0 && len(s.out.unknown) == unread {
		s.fail("the rehearsal lacks a merge from a staging to compare with its staging commit")
	}
}

// sameCommit splits a journal row's layers into the runs of layers that one merge commit holds.
func sameCommit(layers []rehearsalLayer) [][]rehearsalLayer {
	var out [][]rehearsalLayer
	for _, layer := range layers {
		if layer.Commit == "" {
			continue
		}
		if n := len(out); n > 0 && out[n-1][0].Commit == layer.Commit {
			out[n-1] = append(out[n-1], layer)
			continue
		}
		out = append(out, []rehearsalLayer{layer})
	}
	return out
}

// mergeTree judges one merge commit against the staging commits of the layers it holds, and
// reports whether it judged it.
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
	parent, err := v.commit(merge.Parents[0].SHA)
	if err != nil {
		s.unread(fmt.Errorf("#%d's merge: %w", number, err))
		return false
	}
	below, err := v.commit(lo.prev)
	if err != nil {
		s.unread(fmt.Errorf("#%d's staging: %w", number, err))
		return false
	}
	tested, err := v.commit(hi.commit)
	if err != nil {
		s.unread(fmt.Errorf("#%d's staging: %w", number, err))
		return false
	}
	var differs string
	if parent.Tree.SHA == below.Tree.SHA {
		if merge.Tree.SHA == tested.Tree.SHA {
			return true
		}
		differs = fmt.Sprintf("gives tree %s, and staging %s tested tree %s at %s", merge.Tree.SHA, st.ID, tested.Tree.SHA, tested.SHA)
	} else {
		mergeChange, err := v.compare(parent.SHA, merge.SHA)
		if err != nil {
			s.unread(fmt.Errorf("#%d's merge: %w", number, err))
			return false
		}
		testedChange, err := v.compare(below.SHA, tested.SHA)
		if err != nil {
			s.unread(fmt.Errorf("#%d's staging: %w", number, err))
			return false
		}
		only := fileDifference(mergeChange, testedChange)
		if len(only) == 0 {
			return true
		}
		differs = fmt.Sprintf("changes files that staging %s's commit %s does not change as it does: %s", st.ID, tested.SHA, strings.Join(only, ", "))
	}
	s.fail("#%d's merge %s %s; %s", number, commit, differs, v.untestedLogged(st, number, commit))
	return true
}

func fileDifference(a, b []rehearsalFileChange) []string {
	key := func(f rehearsalFileChange) string {
		sha := ""
		if f.SHA != nil {
			sha = *f.SHA
		}
		return strings.Join([]string{f.Filename, f.Status, sha, f.PreviousFilename}, "\x00")
	}
	inA, inB := map[string]bool{}, map[string]bool{}
	for _, f := range a {
		inA[key(f)] = true
	}
	for _, f := range b {
		inB[key(f)] = true
	}
	var out []string
	for _, f := range a {
		if !inB[key(f)] {
			out = append(out, f.Filename)
		}
	}
	for _, f := range b {
		if !inA[key(f)] && !slices.Contains(out, f.Filename) {
			out = append(out, f.Filename)
		}
	}
	slices.Sort(out)
	return out
}

// untestedLogged says whether the bot logged ERROR for a merge with an untested tree, and paged.
func (v *rehearsalView) untestedLogged(st rehearsalStaging, number int, commit string) string {
	lines, err := v.lines()
	if err != nil {
		return fmt.Sprintf("the bot's log is unread (%v)", err)
	}
	logged := slices.ContainsFunc(lines, func(l rehearsalLine) bool {
		return l.message == rehearsalUntested && l.level == "ERROR" && l.fields["staging"] == st.ID &&
			l.fields["member"] == strconv.Itoa(number) && l.fields["commit"] == commit
	})
	if !logged {
		return "the bot's log holds no ERROR line for it"
	}
	paged, err := v.pages("ERROR", rehearsalUntested)
	switch {
	case err != nil:
		return fmt.Sprintf("the bot logged ERROR for it, and whether a policy pages it is unread (%v)", err)
	case paged:
		return "the bot logged ERROR for it, and an enabled alert policy pages it"
	}
	return "the bot logged ERROR for it, and no enabled alert policy pages it"
}

// plantedMember is a member whose pull request adds the planted file, and the first staging that
// held it.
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
	var unknown error
	seen := map[int]bool{}
	for _, st := range stagings {
		for _, m := range st.Members {
			if seen[m.Number] {
				continue
			}
			seen[m.Number] = true
			files, err := v.files(m.Number)
			if err != nil {
				unknown = err
				continue
			}
			if slices.ContainsFunc(files, func(f rehearsalFileChange) bool { return path.Base(f.Filename) == plantedFile && f.Status != "removed" }) {
				out = append(out, plantedMember{member: m, first: st})
			}
		}
	}
	if len(out) == 0 && unknown != nil {
		return nil, unknown
	}
	return out, nil
}

// planted: the planted member left with its reason, in one comment on its pull request, and did
// not merge; the others of its first staging ran again at a new staging commit and merged from it
// once its run passed.
func (v *rehearsalView) planted(s rehearsalStep) []plantedMember {
	planted, err := v.findPlanted()
	if err != nil {
		s.unread(err)
		return nil
	}
	if len(planted) == 0 {
		s.fail("the rehearsal lacks a planted member: no member's pull request adds %s", plantedFile)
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
	if pull.Merged {
		s.fail("#%d merged, and it holds %s", n, plantedFile)
		return
	}
	var left []rehearsalLeft
	for _, st := range stagings {
		if l, ok := departure(st, n); ok && st.GroupID == p.first.GroupID {
			left = append(left, l)
		}
	}
	if len(left) == 0 {
		s.fail("#%d stayed in its group: it neither left nor merged", n)
		return
	}
	var comments []string
	for _, l := range left {
		if l.Comment != "" && !slices.Contains(comments, l.Comment) {
			comments = append(comments, l.Comment)
		}
	}
	if len(comments) == 0 || !left[len(left)-1].Told {
		s.fail("#%d left with no reason: its departure (%s) names no comment that tells it", n, left[len(left)-1].Reason)
		return
	}
	if len(comments) > 1 {
		s.fail("#%d left with its reason in %d comments, not one: %s", n, len(comments), strings.Join(comments, ", "))
		return
	}
	listed, err := v.comments(n)
	if err != nil {
		s.unread(err)
		return
	}
	id := commentID.FindStringSubmatch(comments[0])
	if !slices.ContainsFunc(listed, func(c rehearsalComment) bool {
		return c.HTMLURL == comments[0] || id != nil && strconv.FormatInt(c.ID, 10) == id[1]
	}) {
		s.fail("#%d left with no reason: its departure names comment %s, which is not on its pull request", n, comments[0])
		return
	}
	s.note("#%d left (%s) with its reason in %s", n, left[len(left)-1].Reason, comments[0])
}

func (v *rehearsalView) othersRanAgain(s rehearsalStep, p plantedMember, stagings []rehearsalStaging) {
	journal, journalErr := v.journal()
	for _, o := range p.first.Members {
		if o.Number == p.member.Number {
			continue
		}
		var again []rehearsalStaging
		for _, st := range stagings {
			if st.StartedAt.After(p.first.StartedAt) && st.SHA != p.first.SHA {
				if _, ok := holds(st, o.Number); ok {
					again = append(again, st)
				}
			}
		}
		if len(again) == 0 {
			s.fail("#%d did not run again after #%d's group failed: no later staging holds it", o.Number, p.member.Number)
			continue
		}
		if journalErr != nil {
			s.unread(journalErr)
			continue
		}
		merged := false
		for _, st := range again {
			m, _ := holds(st, o.Number)
			e, _, ok := receiptOf(journal, st.ID, m)
			if !ok {
				continue
			}
			passed, ok, err := v.passedAt(st)
			switch {
			case err != nil:
				s.unread(err)
			case !ok:
				s.fail("#%d merged from staging %s, whose run did not pass", o.Number, st.ID)
			case e.ConfirmedAt.Before(passed):
				s.fail("#%d merged from staging %s at %s, before its run passed at %s", o.Number, st.ID, utcText(*e.ConfirmedAt), utcText(passed))
			default:
				s.note("#%d ran again in staging %s and merged after its run passed", o.Number, st.ID)
			}
			merged = true
			break
		}
		if !merged {
			s.fail("#%d did not merge after it ran again", o.Number)
		}
	}
}

// secondRun: the failed run of the planted member's first staging ran once more at the same
// staging commit before the group split, and the bot's record shows both attempts at that commit,
// each recorded before the split.
func (v *rehearsalView) secondRun(s rehearsalStep, planted []plantedMember) {
	if len(planted) == 0 {
		s.unread(fmt.Errorf("no planted member is known, so the failed group is not known"))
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
	// The split: the first half of this staging, or of a staging that ran the same members again, or
	// the first later staging of the group that holds fewer of them.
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
	run, err := v.run(runID)
	if err != nil {
		s.unread(err)
	} else if run.RunAttempt < 2 {
		s.fail("no second run: run %d of staging %s has %d attempt", runID, first.ID, run.RunAttempt)
	} else if second, err := v.attempt(runID, 2); err != nil {
		s.unread(err)
	} else {
		switch {
		case second.HeadSHA != first.SHA:
			s.fail("attempt 2 of run %d ran at another staging commit, %s, not %s", runID, second.HeadSHA, first.SHA)
		case !second.RunStartedAt.Before(split):
			s.fail("attempt 2 of run %d started at %s, after the group split at %s", runID, utcText(second.RunStartedAt), utcText(split))
		default:
			s.note("run %d ran again at staging commit %s, attempt 2 from %s, before the split at %s", runID, first.SHA, utcText(second.RunStartedAt), utcText(split))
		}
	}
	v.recordedAttempts(s, first, runID, split)
}

// recordedAttempts judges t-second-run's record of the run's attempts: Dispatch's staging route
// with attempts=true, which no released Dispatch serves yet.
func (v *rehearsalView) recordedAttempts(s rehearsalStep, first rehearsalStaging, runID int64, split time.Time) {
	const owner = "the bot's record of a run's attempts is t-second-run's (the staging route with attempts=true), and no bot code writes it yet"
	stagings, err := v.attemptStagings()
	if err != nil {
		s.unread(fmt.Errorf("%w; %s", err, owner))
		return
	}
	i := slices.IndexFunc(stagings, func(st rehearsalStaging) bool { return st.ID == first.ID })
	if i < 0 || len(stagings[i].Pushes) == 0 || stagings[i].Pushes[0].Reruns == nil {
		s.unread(fmt.Errorf("staging %s's first push has no record of its run's attempts; %s", first.ID, owner))
		return
	}
	var attempts []rehearsalAttempt
	for _, reruns := range *stagings[i].Pushes[0].Reruns {
		if reruns.Run == runID {
			attempts = append(attempts, reruns.Attempts...)
		}
	}
	if len(attempts) < 2 {
		s.fail("the bot's record shows %d attempt of run %d, not both runs", len(attempts), runID)
		return
	}
	for _, a := range attempts {
		switch {
		case a.Commit != first.SHA:
			s.fail("the bot's record shows attempt %d of run %d at another staging commit, %s", a.Attempt, runID, a.Commit)
		case !a.RecordedAt.Before(split):
			s.fail("the bot recorded attempt %d of run %d at %s, after the group split at %s", a.Attempt, runID, utcText(a.RecordedAt), utcText(split))
		}
	}
}

// merge405: a merge call GitHub refused with 405 was made once more, 1 minute or more after the
// refusal, and that call merged; there was no third call.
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
	for _, first := range journal {
		u, ok := unitOf(first)
		if !ok || !inWindow[first.Staging] || judged[u] || first.RefusedKind != "github_refused" || !strings.HasPrefix(first.RefusedReason, "status 405") {
			continue
		}
		judged[u] = true
		firstAt := first.IntendedAt
		if first.PostedAt != nil {
			firstAt = *first.PostedAt
		}
		var calls []rehearsalEntry
		for _, e := range journal {
			if other, ok := unitOf(e); ok && other == u && e.PostedAt != nil && e.ID != first.ID && e.PostedAt.After(firstAt) {
				calls = append(calls, e)
			}
		}
		slices.SortFunc(calls, func(a, b rehearsalEntry) int { return a.PostedAt.Compare(*b.PostedAt) })
		if len(calls) == 0 {
			s.fail("#%d's merge call was refused with 405, and the bot made no second call", u.number)
			continue
		}
		if first.RefusedAt == nil {
			s.unread(fmt.Errorf("journal row %d was refused with 405 and names no refusal time", first.ID))
			continue
		}
		second := calls[0]
		if wait := second.PostedAt.Sub(*first.RefusedAt); wait < mergeCallWait {
			s.fail("#%d's second merge call came %s after the 405, less than 1 minute", u.number, wait)
		}
		if len(calls) > 1 {
			s.fail("#%d had a third merge call (journal row %d) after the 405 and the second call", u.number, calls[1].ID)
		}
		if !receipt(second) {
			s.fail("#%d's second merge call (journal row %d) did not merge: %s %s", u.number, second.ID, second.Action, second.RefusedReason)
			continue
		}
		commit := second.Layers[len(second.Layers)-1].Commit
		ok, why, err := v.merged(u.number, commit)
		switch {
		case err != nil:
			s.unread(err)
		case !ok:
			s.fail("#%d's second merge call names merge commit %s, and %s", u.number, commit, why)
		default:
			s.note("#%d merged at the second call, %s after the 405. GitHub's unknown answer before the 405 is in the fault proxy's log only, which this check does not read", u.number, second.PostedAt.Sub(*first.RefusedAt))
		}
	}
	if len(judged) == 0 {
		s.fail("the rehearsal lacks a merge call that GitHub refused with 405")
	}
}

// silent: the member whose facts GitHub left unanswered left 10 minutes after its landing could
// first wait for it, with the stack layers above it, a WARN line and a page; GitHub answered the
// others, and they merged from the same staging.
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
		}
	}
	if !found {
		s.fail("the rehearsal lacks a member that left because GitHub did not answer the merge bot's read of it")
	}
}

func (v *rehearsalView) silentMember(s rehearsalStep, st rehearsalStaging, l rehearsalLeft) {
	n := l.Number
	journal, journalErr := v.journal()
	// The layers above: members of the staging whose base is the member's branch, and so on up.
	above, aboveErr := v.layersAbove(st, n)
	if aboveErr != nil {
		s.unread(aboveErr)
	} else if len(above) == 0 {
		s.fail("#%d has no stack layer above it in staging %s, so the rehearsal lacks a stack whose lower layer GitHub leaves unanswered", n, st.ID)
	}
	for _, upper := range above {
		if _, ok := departure(st, upper.Number); !ok {
			s.fail("#%d left without the stack layer above it, #%d, which stayed in staging %s", n, upper.Number, st.ID)
			continue
		}
		if journalErr != nil {
			s.unread(journalErr)
			continue
		}
		if _, _, merged := receiptOf(journal, st.ID, upper); merged {
			s.fail("#%d left without the stack layer above it, #%d, which merged from staging %s", n, upper.Number, st.ID)
		}
	}
	for _, other := range st.Left {
		if m := unansweredMember.FindStringSubmatch(other.Test); m != nil && m[1] != strconv.Itoa(n) {
			s.fail("GitHub also left #%s's facts unanswered: it left staging %s with %q", m[1], st.ID, other.Test)
		}
	}
	// The others: members outside the stack, which merge from this staging.
	stack := map[int]bool{n: true}
	for _, upper := range above {
		stack[upper.Number] = true
	}
	var others []rehearsalMember
	for _, m := range st.Members {
		if !stack[m.Number] {
			others = append(others, m)
		}
	}
	if len(others) == 0 {
		s.fail("staging %s holds no member outside #%d's stack, so no other member could merge while GitHub left #%d unanswered", st.ID, n, n)
	}
	if journalErr != nil {
		if len(others) > 0 {
			s.unread(journalErr)
		}
	} else {
		stagings, _ := v.stagings()
		for _, o := range others {
			if _, _, ok := receiptOf(journal, st.ID, o); ok {
				continue
			}
			elsewhere := ""
			for _, later := range stagings {
				if later.ID == st.ID {
					continue
				}
				if m, ok := holds(later, o.Number); ok {
					if _, _, ok := receiptOf(journal, later.ID, m); ok {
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
	// The WARN line of the departure, its page, and the time it took.
	lines, err := v.lines()
	if err != nil {
		s.unread(err)
		return
	}
	var leave *rehearsalLine
	for i, line := range lines {
		if line.message != rehearsalStandstill || line.level != "WARNING" || line.fields["staging"] != st.ID {
			continue
		}
		if m := unansweredMember.FindStringSubmatch(line.fields["reason"]); m != nil && m[1] != strconv.Itoa(n) {
			s.fail("GitHub also left #%s's facts unanswered: the bot's log at %s says %q", m[1], utcText(line.at), line.fields["reason"])
		}
		if line.fields["member"] == strconv.Itoa(n) && strings.HasPrefix(line.fields["reason"], fmt.Sprintf("#%d leaves", n)) && leave == nil {
			leave = &lines[i]
		}
	}
	if leave == nil {
		s.fail("#%d left with no WARN line %q in the bot's log", n, rehearsalStandstill)
		return
	}
	paged, err := v.pages("WARNING", rehearsalStandstill)
	switch {
	case err != nil:
		s.unread(err)
	case !paged:
		s.fail("#%d's WARN line at %s has no page: no enabled alert policy matches %q", n, utcText(leave.at), rehearsalStandstill)
	}
	passed, ok, err := v.passedAt(st)
	if err != nil {
		s.unread(err)
		return
	}
	if !ok {
		s.fail("staging %s's run did not pass, so its landing never waited for #%d", st.ID, n)
		return
	}
	if journalErr != nil {
		s.unread(journalErr)
		return
	}
	start := passed
	for _, e := range journal {
		if e.Staging == st.ID && receipt(e) && e.ConfirmedAt.Before(leave.at) && e.ConfirmedAt.After(start) {
			start = *e.ConfirmedAt
		}
	}
	waited := leave.at.Sub(start)
	switch {
	case waited < landingWaitLimit:
		s.fail("#%d left after %s, before the 10-minute limit (from %s to %s)", n, waited, utcText(start), utcText(leave.at))
	case waited > landingWaitLimit+landingWaitSlack:
		s.fail("#%d stayed in its group past 10 minutes: it left at %s, %s after %s", n, utcText(leave.at), waited, utcText(start))
	default:
		s.note("#%d left at %s, %s after its landing could first merge it, with the WARN line and its page", n, utcText(leave.at), waited)
	}
}

// layersAbove lists the members of the staging stacked on the member: a pull request whose base
// branch is the head branch of the member or of a layer above it.
func (v *rehearsalView) layersAbove(st rehearsalStaging, number int) ([]rehearsalMember, error) {
	pulls := map[int]rehearsalPull{}
	var unknown error
	for _, m := range st.Members {
		p, err := v.pull(m.Number)
		if err != nil {
			unknown = err
			continue
		}
		pulls[m.Number] = p
	}
	if unknown != nil {
		return nil, unknown
	}
	branches := map[string]bool{pulls[number].Head.Ref: true}
	var out []rehearsalMember
	for grew := true; grew; {
		grew = false
		for _, m := range st.Members {
			p := pulls[m.Number]
			if m.Number == number || slices.ContainsFunc(out, func(x rehearsalMember) bool { return x.Number == m.Number }) || !branches[p.Base.Ref] {
				continue
			}
			out = append(out, m)
			branches[p.Head.Ref] = true
			grew = true
		}
	}
	return out, nil
}

// restart: the bot restarted during a landing, and then merged each remaining member once, at its
// tested head.
func (v *rehearsalView) restart(s rehearsalStep) {
	lines, err := v.lines()
	if err != nil {
		s.unread(err)
		return
	}
	var starts []time.Time
	for _, line := range lines {
		if line.message == rehearsalStarting {
			starts = append(starts, line.at)
		}
	}
	if len(starts) == 0 {
		s.fail("the rehearsal lacks a restart: the bot's log holds no %q line in the window", rehearsalStarting)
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
	judged := false
	for _, restart := range starts {
		for _, st := range stagings {
			before, after := false, false
			for _, e := range journal {
				if e.Staging != st.ID {
					continue
				}
				before = before || e.IntendedAt.Before(restart)
				after = after || receipt(e) && e.ConfirmedAt.After(restart)
			}
			if before && after {
				judged = true
				v.restartedLanding(s, st, restart, journal)
			}
		}
	}
	if !judged {
		s.fail("the rehearsal lacks a restart during a landing: no staging has a merge intended before a restart and one confirmed after it")
	}
}

func (v *rehearsalView) restartedLanding(s rehearsalStep, st rehearsalStaging, restart time.Time, journal []rehearsalEntry) {
	for _, m := range st.Members {
		if _, left := departure(st, m.Number); left {
			continue
		}
		var merges []rehearsalEntry
		var layers []rehearsalLayer
		for _, e := range journal {
			if !receipt(e) {
				continue
			}
			for _, layer := range e.Layers {
				if layer.Number == m.Number {
					merges = append(merges, e)
					layers = append(layers, layer)
				}
			}
		}
		if len(merges) > 0 && merges[0].ConfirmedAt.Before(restart) {
			continue
		}
		if len(merges) == 0 {
			s.fail("#%d did not merge after the restart at %s", m.Number, utcText(restart))
			continue
		}
		if len(merges) > 1 {
			s.fail("#%d merged twice after the restart at %s: journal rows %d and %d", m.Number, utcText(restart), merges[0].ID, merges[1].ID)
			continue
		}
		if layers[0].Head != m.Head {
			s.fail("#%d merged at another head after the restart: the journal's merge is of %s, and staging %s tested %s", m.Number, layers[0].Head, st.ID, m.Head)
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
		s.note("#%d merged once after the restart at %s, at its tested head", m.Number, utcText(restart))
	}
}
