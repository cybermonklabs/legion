package main

import (
	"cmp"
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
	// unansweredRead opens the reason of a member whose facts GitHub does not answer.
	unansweredRead = "GitHub does not answer the merge bot's read of "
	// mergeBot is the actor of the bot's comments in Dispatch.
	mergeBotKind, mergeBotID = "system", "merge-bot"
)

// The facts of rehearsal (1) that only the fault proxy's log holds. The check text names the bot's
// journal, GitHub and the bot's log as its sources, so these read UNKNOWN until it names that log.
const (
	faultProxyUnknownAnswer = "whether GitHub's answer to the merge was unknown when the bot's call was refused with 405 is only in the fault proxy's log, which the check text does not name as a source"
	faultProxyAnswered      = "whether GitHub answered the other members' reads while it left #%d's unanswered is only in the fault proxy's log, which the check text does not name as a source"
	secondRunRecord         = "the bot's record of both runs of run %d at staging commit %s, each with its run attempt and before the split, is t-second-run's record, and no bot code writes it yet"
)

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

// receiptOf finds the journal's receipt of a member's merge from one staging: a merge confirmed in
// the window whose layer is the member at its head.
func (v *rehearsalView) receiptOf(journal []rehearsalEntry, staging string, m rehearsalMember) (rehearsalEntry, rehearsalLayer, bool) {
	for _, e := range journal {
		if e.Staging != staging || !v.receipt(e) {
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

// receiptsOf lists every receipt in the window, from any staging, that merges the pull request.
func (v *rehearsalView) receiptsOf(journal []rehearsalEntry, number int) ([]rehearsalEntry, []rehearsalLayer) {
	var rows []rehearsalEntry
	var layers []rehearsalLayer
	for _, e := range journal {
		if !v.receipt(e) {
			continue
		}
		for _, layer := range e.Layers {
			if layer.Number == number {
				rows = append(rows, e)
				layers = append(layers, layer)
			}
		}
	}
	return rows, layers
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

// passedAt is when the staging's last run passed: the run's last update, where the run ran at the
// staging's commit and completed with success. A run that did not pass says why.
func (v *rehearsalView) passedAt(s rehearsalStaging) (time.Time, bool, string, error) {
	if len(s.Pushes) == 0 || s.Pushes[len(s.Pushes)-1].Run == 0 {
		return time.Time{}, false, "it has no run", nil
	}
	id := s.Pushes[len(s.Pushes)-1].Run
	run, err := v.run(id)
	if err != nil {
		return time.Time{}, false, "", err
	}
	conclusion := "none"
	if run.Conclusion != nil {
		conclusion = *run.Conclusion
	}
	switch {
	case run.HeadSHA != s.SHA:
		return time.Time{}, false, fmt.Sprintf("run %d ran at another commit, %s, not staging %s's commit %s", id, run.HeadSHA, s.ID, s.SHA), nil
	case run.Status != "completed" || conclusion != "success":
		return time.Time{}, false, fmt.Sprintf("run %d is %s with conclusion %s", id, run.Status, conclusion), nil
	}
	return run.UpdatedAt, true, "", nil
}

// merged checks a receipt against GitHub: the pull request merged by the window's end, with the
// receipt's commit. It gives the merge time GitHub records.
func (v *rehearsalView) merged(number int, commit string) (time.Time, bool, string, error) {
	if commit == "" {
		return time.Time{}, false, "", fmt.Errorf("the journal's receipt of #%d names no merge commit", number)
	}
	p, err := v.pull(number)
	if err != nil {
		return time.Time{}, false, "", err
	}
	if !p.Merged || p.MergeCommitSHA == nil || *p.MergeCommitSHA != commit {
		sha := "none"
		if p.MergeCommitSHA != nil {
			sha = *p.MergeCommitSHA
		}
		return time.Time{}, false, fmt.Sprintf("GitHub's pull request #%d says merged=%t with merge commit %s", number, p.Merged, sha), nil
	}
	if p.MergedAt == nil {
		return time.Time{}, false, "", fmt.Errorf("GitHub's pull request #%d is merged and names no merge time", number)
	}
	if p.MergedAt.After(v.until) {
		return *p.MergedAt, false, fmt.Sprintf("GitHub merged #%d at %s, after the window", number, utcText(*p.MergedAt)), nil
	}
	return *p.MergedAt, true, "", nil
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
		for _, m := range st.Members {
			if _, layer, ok := v.receiptOf(journal, st.ID, m); ok {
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
	s.fail("the rehearsal lacks a group that merged whole: no staging with two or more members in land mode merged each member of its group%s", detail)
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
		if !v.receipt(e) {
			continue
		}
		if _, ok := byID[e.Staging]; !ok {
			s.unread(fmt.Errorf("journal row %d is a receipt from staging %s, which Dispatch's staging route does not list in the window", e.ID, e.Staging))
			continue
		}
		if i := slices.IndexFunc(e.Layers, func(l rehearsalLayer) bool { return l.Commit == "" }); i >= 0 {
			s.unread(fmt.Errorf("journal row %d's receipt of #%d names no merge commit", e.ID, e.Layers[i].Number))
			continue
		}
		for _, unit := range sameCommit(e.Layers) {
			if !seen[unit[0].Commit] {
				seen[unit[0].Commit] = true
				merges = append(merges, merge{staging: e.Staging, unit: unit})
			}
		}
	}
	judged, unread := 0, len(s.out.unknown)
	links := map[string]map[int]chainLink{}
	broken := map[string]bool{}
	for _, m := range merges {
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
		s.fail("the rehearsal lacks a merge from a staging to compare with its staging commit")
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
	parent, parentErr := v.commit(merge.Parents[0].SHA)
	below, belowErr := v.commit(lo.prev)
	tested, testedErr := v.commit(hi.commit)
	if err := cmp.Or(parentErr, belowErr, testedErr); err != nil {
		s.unread(fmt.Errorf("#%d's merge: %w", number, err))
		return false
	}
	var differs string
	if parent.Tree.SHA == below.Tree.SHA {
		if merge.Tree.SHA != tested.Tree.SHA {
			differs = fmt.Sprintf("gives tree %s, and staging %s tested tree %s at %s", merge.Tree.SHA, st.ID, tested.Tree.SHA, tested.SHA)
		}
	} else {
		paths, err := v.treeDifference(parent, below, tested, merge)
		if err != nil {
			s.unread(fmt.Errorf("#%d's merge: %w", number, err))
			return false
		}
		if len(paths) > 0 {
			differs = fmt.Sprintf("gives, on main as it stood, files that differ from the change staging %s's commit %s tested: %s", st.ID, tested.SHA, strings.Join(paths, ", "))
		}
	}
	if differs != "" {
		s.fail("#%d's merge %s %s; %s", number, commit, differs, v.untestedLogged(st, number, commit))
	}
	onMain, why, err := v.onDefaultBranch(commit)
	switch {
	case err != nil:
		s.unread(fmt.Errorf("#%d's merge: %w", number, err))
	case !onMain:
		s.fail("#%d's merge commit %s %s", number, commit, why)
	}
	return true
}

// treeDifference lists the paths where a merge's tree differs from the tree the staging tested,
// moved onto the merge's parent: the parent's files, with each file the staging commit changed
// from the commit below it set as the staging commit holds it, mode and type included.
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
	for path, entry := range t {
		if before, ok := b[path]; !ok || before != entry {
			want[path] = entry
		}
	}
	for path := range b {
		if _, ok := t[path]; !ok {
			delete(want, path)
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
		return "the bot logged ERROR for it, and an enabled alert policy with an enabled channel pages it"
	}
	return "the bot logged ERROR for it, and no enabled alert policy with an enabled notification channel pages it"
}

// plantedMember is a member whose pull request adds the planted file, and the first staging that
// held it.
type plantedMember struct {
	member rehearsalMember
	first  rehearsalStaging
}

// findPlanted finds the members whose staged head adds the planted file at the repository's root.
// GitHub lists a pull request's files at its current head, so a member whose head moved since its
// staging, or whose file list is unread or may be partial, is UNKNOWN.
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
			pull, pullErr := v.pull(m.Number)
			files, filesErr := v.files(m.Number)
			if err := cmp.Or(pullErr, filesErr); err != nil {
				unknown = err
				continue
			}
			if pull.Head.SHA != m.Head {
				unknown = fmt.Errorf("#%d's pull request is at %s, and staging %s staged %s, so its file list is not the staged head's", m.Number, pull.Head.SHA, st.ID, m.Head)
				continue
			}
			if slices.ContainsFunc(files, func(f rehearsalFileChange) bool { return f.Filename == plantedFile && f.Status != "removed" }) {
				out = append(out, plantedMember{member: m, first: st})
			}
		}
	}
	return out, unknown
}

// planted: the planted member left with its reason, in one comment on its Dispatch issue, and did
// not merge; the others of its first staging ran again at their heads at a new staging commit and
// merged from it once its run passed.
func (v *rehearsalView) planted(s rehearsalStep) []plantedMember {
	planted, err := v.findPlanted()
	if err != nil {
		s.unread(err)
	}
	if len(planted) == 0 {
		if err == nil {
			s.fail("the rehearsal lacks a planted member: no member's staged head adds %s at the repository's root", plantedFile)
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
	if pull.Merged {
		s.fail("#%d merged, and it holds %s", n, plantedFile)
		return
	}
	var from rehearsalStaging
	var l rehearsalLeft
	found := false
	for _, st := range stagings {
		if left, ok := departure(st, n); ok && st.GroupID == p.first.GroupID {
			from, l, found = st, left, true
		}
	}
	if !found {
		s.fail("#%d stayed in its group: it neither left nor merged", n)
		return
	}
	if !l.Told || l.Comment == "" {
		s.fail("#%d left with no reason: its departure from staging %s (%s) names no comment that tells it", n, from.ID, l.Reason)
		return
	}
	c, issue, ok, err := v.departureComment(l)
	switch {
	case err != nil:
		s.unread(err)
		return
	case !ok:
		s.fail("#%d left with no reason: its departure names comment %s, which Dispatch's issue %s does not hold", n, l.Comment, issue)
		return
	}
	body := fmt.Sprintf("#%d at %.12s left merge bot staging %s on %s.\nReason: ", n, l.Head, from.ID, v.repo)
	switch {
	case c.Author.Kind != mergeBotKind || c.Author.ID != mergeBotID:
		s.fail("#%d's departure names comment %s, which %s/%s wrote, not the merge bot", n, l.Comment, c.Author.Kind, c.Author.ID)
		return
	case c.DeletedAt != nil:
		s.fail("#%d's departure names comment %s, which was deleted at %s", n, l.Comment, utcText(*c.DeletedAt))
		return
	case !v.inWindow(c.CreatedAt):
		s.fail("#%d's departure comment %s was written at %s, outside the window", n, l.Comment, utcText(c.CreatedAt))
		return
	case !strings.HasPrefix(c.Body, body):
		s.fail("#%d's departure comment %s does not tell its departure from staging %s at %.12s with a reason", n, l.Comment, from.ID, l.Head)
		return
	}
	comments, err := v.dispatchComments(issue)
	if err != nil {
		s.unread(err)
		return
	}
	told := 0
	for _, other := range comments {
		if other.Author.Kind == mergeBotKind && other.Author.ID == mergeBotID && other.DeletedAt == nil && v.inWindow(other.CreatedAt) &&
			strings.HasPrefix(other.Body, fmt.Sprintf("#%d at ", n)) && (strings.Contains(other.Body, " left merge bot staging ") || strings.Contains(other.Body, " was left out of merge bot group ")) {
			told++
		}
	}
	if told != 1 {
		s.fail("#%d left with its reason in %d departure comments on Dispatch's issue %s, not one", n, told, issue)
		return
	}
	s.note("#%d left staging %s (%s) with its reason in %s", n, from.ID, l.Reason, l.Comment)
}

func (v *rehearsalView) othersRanAgain(s rehearsalStep, p plantedMember, stagings []rehearsalStaging) {
	journal, journalErr := v.journal()
	for _, o := range p.first.Members {
		if o.Number == p.member.Number {
			continue
		}
		var again []rehearsalStaging
		moved := false
		for _, st := range stagings {
			if !st.StartedAt.After(p.first.StartedAt) || st.SHA == p.first.SHA {
				continue
			}
			m, ok := holds(st, o.Number)
			switch {
			case !ok:
			case m.Head != o.Head:
				moved = true
				s.fail("#%d ran again at another head, %s in staging %s, not %s, its head in the failed staging %s", o.Number, m.Head, st.ID, o.Head, p.first.ID)
			default:
				again = append(again, st)
			}
		}
		if len(again) == 0 {
			if !moved {
				s.fail("#%d did not run again after #%d's group failed: no later staging holds it", o.Number, p.member.Number)
			}
			continue
		}
		if journalErr != nil {
			s.unread(journalErr)
			continue
		}
		merged := false
		for _, st := range again {
			_, layer, ok := v.receiptOf(journal, st.ID, o)
			if !ok {
				continue
			}
			merged = true
			v.mergedAfterPass(s, o, st, layer)
			break
		}
		if !merged {
			s.fail("#%d did not merge after it ran again", o.Number)
		}
	}
}

// mergedAfterPass judges a member that ran again: its staging's run passed at the staging's commit,
// and GitHub merged the receipt's commit after that.
func (v *rehearsalView) mergedAfterPass(s rehearsalStep, o rehearsalMember, st rehearsalStaging, layer rehearsalLayer) {
	passed, ok, why, err := v.passedAt(st)
	switch {
	case err != nil:
		s.unread(err)
		return
	case !ok:
		s.fail("#%d merged from staging %s, whose run did not pass: %s", o.Number, st.ID, why)
		return
	}
	mergedAt, ok, why, err := v.merged(o.Number, layer.Commit)
	switch {
	case err != nil:
		s.unread(err)
	case !ok:
		s.fail("#%d merged from staging %s, and %s", o.Number, st.ID, why)
	case mergedAt.Before(passed):
		s.fail("#%d merged at %s, before its run passed at %s", o.Number, utcText(mergedAt), utcText(passed))
	default:
		s.note("#%d ran again in staging %s and merged at %s, after its run passed at %s", o.Number, st.ID, utcText(mergedAt), utcText(passed))
	}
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
	v.retried(s, first, runID, split)
	s.unread(fmt.Errorf(secondRunRecord, runID, first.SHA))
}

// retried judges GitHub's record of the failed run: two attempts, both at the staging commit; the
// first failed, the second ran each failed job of the first again and ended before the split.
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
	case two.Status != "completed":
		s.fail("attempt 2 of run %d is %s, not completed, and the group split at %s", runID, two.Status, utcText(split))
	case !two.UpdatedAt.Before(split):
		s.fail("attempt 2 of run %d ended at %s, after the group split at %s", runID, utcText(two.UpdatedAt), utcText(split))
	}
	failedJobs := 0
	for _, job := range oneJobs {
		if job.RunAttempt != 1 || job.Conclusion == nil || *job.Conclusion != "failure" {
			continue
		}
		failedJobs++
		if !slices.ContainsFunc(twoJobs, func(j rehearsalJob) bool { return j.Name == job.Name && j.RunAttempt == 2 }) {
			s.fail("attempt 2 of run %d did not run job %s again, which failed in attempt 1", runID, job.Name)
		}
	}
	if failedJobs == 0 && conclusion == "failure" {
		s.unread(fmt.Errorf("attempt 1 of run %d failed, and its jobs list no failed job", runID))
		return
	}
	if s.failed() == before {
		s.note("run %d ran its failed jobs again at staging commit %s, attempt 2 from %s to %s, before the split at %s", runID, first.SHA, utcText(two.RunStartedAt), utcText(two.UpdatedAt), utcText(split))
	}
}

// merge405: a merge call GitHub refused with 405 was made once more, 1 minute or more after the
// refusal, and that call merged; there was no third call. A call is a journal row GitHub answered:
// a refusal, or a merge the bot confirmed after its status post. A status post alone is no call.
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
		if first.RefusedAt == nil {
			s.unread(fmt.Errorf("journal row %d was refused with 405 and names no refusal time", first.ID))
			continue
		}
		if first.RefusedAt.After(v.until) {
			continue
		}
		judged[u] = true
		refused := *first.RefusedAt
		var calls []rehearsalEntry
		for _, e := range journal {
			other, ok := unitOf(e)
			if !ok || other != u || e.ID <= first.ID {
				continue
			}
			if e.RefusedAt != nil && !e.RefusedAt.After(v.until) || e.Action == "success_posted" && v.receipt(e) {
				calls = append(calls, e)
			}
		}
		if len(calls) == 0 {
			s.fail("#%d's merge call was refused with 405, and the bot made no second call", u.number)
			continue
		}
		if len(calls) > 1 {
			s.fail("#%d had a third merge call (journal row %d) after the 405 and the second call", u.number, calls[1].ID)
		}
		v.secondCall(s, u.number, refused, calls[0])
	}
	if len(judged) == 0 {
		s.fail("the rehearsal lacks a merge call that GitHub refused with 405")
		return
	}
	s.unread(errors.New(faultProxyUnknownAnswer))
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
	if !v.receipt(second) {
		if second.RefusedAt.Before(earliest) {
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
		s.fail("the rehearsal lacks a member that left because GitHub did not answer the merge bot's read of it")
	}
}

func (v *rehearsalView) silentMember(s rehearsalStep, st rehearsalStaging, l rehearsalLeft) {
	n := l.Number
	journal, journalErr := v.journal()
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
		ul, ok := departure(st, upper.Number)
		if !ok {
			s.fail("#%d left without the stack layer above it, #%d, which stayed in staging %s", n, upper.Number, st.ID)
			continue
		}
		at, _, err := v.departedAt(st, ul)
		switch {
		case err != nil:
			s.unread(err)
		case at.After(v.until):
			s.fail("#%d left without the stack layer above it, #%d, which left staging %s only at %s, after the window", n, upper.Number, st.ID, utcText(at))
		}
		if journalErr != nil {
			s.unread(journalErr)
			continue
		}
		if _, _, merged := v.receiptOf(journal, st.ID, upper); merged {
			s.fail("#%d left without the stack layer above it, #%d, which merged from staging %s", n, upper.Number, st.ID)
		}
	}
	for _, other := range st.Left {
		if m := unansweredMember.FindStringSubmatch(other.Test); m != nil && m[1] != strconv.Itoa(n) {
			s.fail("GitHub also left #%s's facts unanswered: it left staging %s with %q", m[1], st.ID, other.Test)
		}
	}
	// The WARN line of the departure.
	lines, linesErr := v.lines()
	var leave *rehearsalLine
	if linesErr != nil {
		s.unread(linesErr)
	} else {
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
	}
	// The others: members outside the stack, which merge from this staging after the member left.
	// With the stack unread, which members are the others is unknown.
	if aboveErr == nil {
		v.othersMerged(s, st, n, above, leave, journal, journalErr)
	}
	if linesErr != nil {
		return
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
		s.fail("#%d's WARN line at %s has no page: no enabled alert policy with an enabled notification channel matches %q", n, utcText(leave.at), rehearsalStandstill)
	}
	v.waited(s, st, n, leave.at, journal, journalErr)
}

// othersMerged judges the members outside the silent member's stack: each merged from the same
// staging, and GitHub merged it after the member left.
func (v *rehearsalView) othersMerged(s rehearsalStep, st rehearsalStaging, n int, above []rehearsalMember, leave *rehearsalLine, journal []rehearsalEntry, journalErr error) {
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
		return
	}
	if journalErr != nil {
		s.unread(journalErr)
		return
	}
	stagings, _ := v.stagings()
	for _, o := range others {
		if _, layer, ok := v.receiptOf(journal, st.ID, o); ok {
			mergedAt, ok, why, err := v.merged(o.Number, layer.Commit)
			switch {
			case err != nil:
				s.unread(err)
			case !ok:
				s.fail("#%d merged from staging %s, and %s", o.Number, st.ID, why)
			case leave != nil && mergedAt.Before(leave.at):
				s.fail("#%d merged at %s, before #%d left at %s, so the landing did not wait on #%d for it", o.Number, utcText(mergedAt), n, utcText(leave.at), n)
			}
			continue
		}
		elsewhere := ""
		for _, later := range stagings {
			if later.ID == st.ID {
				continue
			}
			if m, ok := holds(later, o.Number); ok {
				if _, _, ok := v.receiptOf(journal, later.ID, m); ok {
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

// waited judges the time the member's landing waited for it: from the later of its run's pass and
// the last merge from the staging before the departure, to the WARN line.
func (v *rehearsalView) waited(s rehearsalStep, st rehearsalStaging, n int, leave time.Time, journal []rehearsalEntry, journalErr error) {
	passed, ok, why, err := v.passedAt(st)
	switch {
	case err != nil:
		s.unread(err)
		return
	case !ok:
		s.fail("staging %s's run did not pass (%s), so its landing never waited for #%d", st.ID, why, n)
		return
	case journalErr != nil:
		s.unread(journalErr)
		return
	}
	start := passed
	for _, e := range journal {
		if e.Staging == st.ID && v.receipt(e) && e.ConfirmedAt.Before(leave) && e.ConfirmedAt.After(start) {
			start = *e.ConfirmedAt
		}
	}
	waited := leave.Sub(start)
	switch {
	case waited < landingWaitLimit:
		s.fail("#%d left after %s, before the 10-minute limit (from %s to %s)", n, waited, utcText(start), utcText(leave))
	case waited > landingWaitLimit+landingWaitSlack:
		s.fail("#%d stayed in its group past 10 minutes: it left at %s, %s after %s", n, utcText(leave), waited, utcText(start))
	default:
		s.note("#%d left at %s, %s after its landing could first merge it, with the WARN line and its page", n, utcText(leave), waited)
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
			unknown = cmp.Or(unknown, err)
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
// tested head. A restart is a "dispatch: starting" line from the bot's own Dispatch container; a
// landing is a staging with a merge intended before it and a member neither merged nor gone by then.
func (v *rehearsalView) restart(s rehearsalStep) {
	lines, err := v.lines()
	if err != nil {
		s.unread(err)
		return
	}
	var starts []time.Time
	for _, line := range lines {
		if line.message == rehearsalStarting && v.botLine(line) {
			starts = append(starts, line.at)
		}
	}
	if len(starts) == 0 {
		s.fail("the rehearsal lacks a restart: the bot's log holds no %q line from container %s in the window", rehearsalStarting, v.log.Container)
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
			if !slices.ContainsFunc(journal, func(e rehearsalEntry) bool { return e.Staging == st.ID && e.IntendedAt.Before(restart) }) {
				continue
			}
			remaining, err := v.remainingAt(st, restart)
			if err != nil {
				judged = true
				s.unread(err)
				continue
			}
			if len(remaining) == 0 {
				continue
			}
			judged = true
			v.restartedLanding(s, st, restart, journal, remaining)
		}
	}
	if !judged {
		s.fail("the rehearsal lacks a restart during a landing: no staging had a merge intended before a restart and a member still to merge")
	}
}

// remainingAt lists the members of a staging that GitHub had not merged and that had not left by
// the restart.
func (v *rehearsalView) remainingAt(st rehearsalStaging, restart time.Time) ([]rehearsalMember, error) {
	var out []rehearsalMember
	for _, m := range st.Members {
		if l, left := departure(st, m.Number); left {
			at, exact, err := v.departedAt(st, l)
			switch {
			case err != nil:
				return nil, err
			case at.Before(restart):
				continue
			case !exact:
				return nil, fmt.Errorf("#%d left staging %s by %s, its end, and whether it left before the restart at %s is unknown", m.Number, st.ID, utcText(at), utcText(restart))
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

func (v *rehearsalView) restartedLanding(s rehearsalStep, st rehearsalStaging, restart time.Time, journal []rehearsalEntry, remaining []rehearsalMember) {
	twice := map[int]bool{}
	for _, m := range st.Members {
		if rows, _ := v.receiptsOf(journal, m.Number); len(rows) > 1 {
			twice[m.Number] = true
			s.fail("#%d merged twice: journal rows %d and %d are both receipts of its merge", m.Number, rows[0].ID, rows[1].ID)
		}
	}
	for _, m := range remaining {
		if twice[m.Number] {
			continue
		}
		if _, left := departure(st, m.Number); left {
			s.fail("#%d left staging %s after the restart at %s, and did not merge", m.Number, st.ID, utcText(restart))
			continue
		}
		rows, layers := v.receiptsOf(journal, m.Number)
		if len(rows) == 0 {
			s.fail("#%d did not merge after the restart at %s", m.Number, utcText(restart))
			continue
		}
		if layers[0].Head != m.Head {
			s.fail("#%d merged at another head after the restart: the journal's merge is of %s, and staging %s tested %s", m.Number, layers[0].Head, st.ID, m.Head)
			continue
		}
		mergedAt, ok, why, err := v.merged(m.Number, layers[0].Commit)
		switch {
		case err != nil:
			s.unread(err)
			continue
		case !ok:
			s.fail("#%d's merge after the restart at %s names merge commit %s, and %s", m.Number, utcText(restart), layers[0].Commit, why)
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
