package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// The handover (spec, "The cutover and its rollback"; verification c-handover): at each moment of
// the cutover and of its rollback, each required check of the ruleset has a producer on each merge
// group GitHub builds. The run plays both in a scratch repository whose workflows mirror ci.yaml's,
// twice: the queue starts at 5 entries to build and 10 to merge, as ruleset 12331919 stands, and the
// first rollback comes after max_entries_to_build alone went to 50, the second after both did. The
// check reads the run's record.

var (
	// requiredBeforeCutover is legion's required set before the cutover and after its rollback.
	requiredBeforeCutover = []handoverCheck{{"ci-ok", githubActionsAppID}, {"pr-title", githubActionsAppID}}
	// requiredAfterCutover is the cutover's required set (spec, "Required checks and the one writer").
	requiredAfterCutover = []handoverCheck{{"merge-bot", queueWriterAppID}, {"pr-title", githubActionsAppID}}
)

// The queue's sizes: ruleset 12331919's before the cutover, and each raised one.
const (
	buildBefore, mergeBefore = 5, 10
	raisedSize               = 50
)

// The control orders (c-handover's negative control).
const (
	orderWrong       = "wrong-order"
	orderAhead       = "entry-ahead"
	orderDrainHead   = "drain-from-head"
	orderKeepBuild   = "keep-settings=build"
	orderKeepMerge   = "keep-settings=merge"
	keepSettingsFlag = "keep-settings"
)

// handoverRecord is what the run did and read, in order. The steps by the bot are its journal.
type handoverRecord struct {
	Repo string `json:"repo"`
	// Order is the control order the run played, empty for the handover itself.
	Order string `json:"order,omitempty"`
	// Ruleset is the scratch repository's merge-queue ruleset as the run found it.
	Ruleset      ruleset         `json:"ruleset"`
	PullRequests []handoverPull  `json:"pull_requests"`
	Steps        []handoverStep  `json:"steps"`
	Groups       []handoverGroup `json:"groups"`
}

// handoverPull is one pull request the run opened. Part names its role in the run: setup (the
// mirrored workflows), bot (an entry the bot makes before a cutover), foreign (an entry outside the
// journal), cutover (removes ci.yaml's merge_group trigger), drain (an entry a rollback removes),
// revert (restores the trigger) or ahead (the entry-ahead control's entry).
type handoverPull struct {
	Number   int        `json:"number"`
	Part     string     `json:"part"`
	Head     string     `json:"head"`
	NodeID   string     `json:"node_id,omitempty"`
	MergedAt *time.Time `json:"merged_at"`
}

// handoverStep is one action of the run or one read of the queue. Kind is ruleset (the required
// checks and the queue's entries to build and to merge, read back after a write), role (the bot's
// mode: land or stage), rollback (a rollback begins), enter, remove, cleanup (a removal after the
// run, which no rule judges) or queue. By is bot for an entry or removal the bot journals, other for
// any other writer.
type handoverStep struct {
	At       time.Time       `json:"at"`
	Kind     string          `json:"kind"`
	Required []handoverCheck `json:"required,omitempty"`
	Build    int             `json:"max_entries_to_build,omitempty"`
	Merge    int             `json:"max_entries_to_merge,omitempty"`
	Role     string          `json:"role,omitempty"`
	Number   int             `json:"number,omitempty"`
	By       string          `json:"by,omitempty"`
	Jump     bool            `json:"jump,omitempty"`
	Queue    []queuedEntry   `json:"queue,omitempty"`
}

// handoverCheck is one required check as a handover step records it: its context and the App it
// pins, 0 for none.
type handoverCheck struct {
	Context string `json:"context"`
	App     int64  `json:"app,omitempty"`
}

func (c handoverCheck) String() string { return c.Context }

// handoverGroup is one merge group the run saw and every check run on it, read after the run.
type handoverGroup struct {
	SHA     string     `json:"sha"`
	Members []int      `json:"members"`
	Checks  []checkRun `json:"checks"`
}

func sortedRequired(checks []handoverCheck) []handoverCheck {
	out := slices.Clone(checks)
	slices.SortFunc(out, func(a, b handoverCheck) int { return strings.Compare(a.Context, b.Context) })
	return out
}

func requires(checks []handoverCheck, name string) bool {
	return slices.ContainsFunc(checks, func(c handoverCheck) bool { return c.Context == name })
}

func numbers(entries []queuedEntry) []int {
	out := make([]int, len(entries))
	for i, e := range entries {
		out[i] = e.Number
	}
	return out
}

func listed(numbers []int) string {
	parts := make([]string, len(numbers))
	for i, n := range numbers {
		parts[i] = fmt.Sprintf("#%d", n)
	}
	return strings.Join(parts, ", ")
}

func mapKeys[K comparable, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// handoverJudge walks the steps in order. queued is the queue as the steps leave it: the last read,
// then the entries and removals after it.
type handoverJudge struct {
	out   result
	seen  map[string]bool
	pulls map[int]handoverPull
	// The ruleset as the steps leave it.
	required     []handoverCheck
	build, merge int
	role         string
	byBot        map[int]bool
	enteredBy    map[int]string
	queued       []int
	read         []queuedEntry
	haveRead     bool
	changed      bool // an entry or removal since the last read
	// rollback holds from a rollback step until ci-ok is required again; revertPhase from then
	// until the bot returns to land mode, while only the revert may be queued.
	rollback, revertPhase bool
	// In a rollback: pending is a bot removal no read has shown done; removed the last bot removal;
	// known each queued entry's merge group as the reads saw it, so any later change is a rebuild.
	pending, removed int
	known            map[int]string
	// Per cycle: the foreign entry's removal before the cutover, a removal from the tail with
	// another entry queued, and stage mode in the rollback.
	foreignRemoved, drainedWithOthers, staged bool
	// rollbacks holds the sizes each rollback began from; cutovers counts cutover changes, and
	// returns counts the returns of ci-ok.
	rollbacks         [][2]int
	cutovers, returns int
	needs             map[string]map[handoverCheck]bool
	groupOrder        []string
	members           map[string][]int
	owner             map[string]int // each merge group's own entry: the last entry it holds
	lastGroup         map[int]string
	revertEntries     map[int]int
	revertLeft        map[int]int
}

func (j *handoverJudge) fail(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	if !j.seen[message] {
		j.seen[message] = true
		j.out.fail("%s", message)
	}
}

func (j *handoverJudge) unread(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	if !j.seen[message] {
		j.seen[message] = true
		j.out.unread("%s", message)
	}
}

// need adds the required checks in force to a queued merge group's needs.
func (j *handoverJudge) need(group string) {
	if j.needs[group] == nil {
		j.needs[group] = map[handoverCheck]bool{}
		j.groupOrder = append(j.groupOrder, group)
	}
	for _, check := range j.required {
		j.needs[group][check] = true
	}
}

func (j *handoverJudge) dequeue(number int) {
	j.queued = slices.DeleteFunc(j.queued, func(n int) bool { return n == number })
	delete(j.byBot, number)
	j.changed = true
}

// revertQueued is the revert pull request in the queue, 0 for none.
func (j *handoverJudge) revertQueued() int {
	for _, n := range j.queued {
		if j.pulls[n].Part == "revert" {
			return n
		}
	}
	return 0
}

func (j *handoverJudge) besideRevert(number int, ahead bool, revert int) {
	switch {
	case revert == 0:
		j.fail("#%d was queued while only the revert may be", number)
	case ahead:
		j.fail("#%d entered ahead of the revert #%d", number, revert)
	default:
		j.fail("#%d was queued with the revert #%d, which must be the only entry", number, revert)
	}
}

func (j *handoverJudge) rulesetStep(s handoverStep, at string) {
	next := sortedRequired(s.Required)
	if len(next) == 0 || s.Build == 0 || s.Merge == 0 {
		j.unread("the ruleset at %s recorded no required check or queue size", at)
		return
	}
	for _, size := range []struct {
		name        string
		value, base int
	}{{"max_entries_to_build", s.Build, buildBefore}, {"max_entries_to_merge", s.Merge, mergeBefore}} {
		if size.value != size.base && size.value != raisedSize {
			j.fail("%s at %s is %d, want %d or %d", size.name, at, size.value, size.base, raisedSize)
		}
	}
	first := j.required == nil
	before, after := requires(j.required, "ci-ok"), requires(next, "ci-ok")
	switch {
	case first:
		if !slices.Equal(next, requiredBeforeCutover) {
			j.fail("the run started with the required checks %v, want %v", next, requiredBeforeCutover)
		}
		if s.Build != buildBefore || s.Merge != mergeBefore {
			j.fail("the run started at %d entries to build and %d to merge, want %d and %d", s.Build, s.Merge, buildBefore, mergeBefore)
		}
	case !before && after:
		j.ciOkBack(s, next, at)
	case before && !after:
		j.cutoverChange(next)
		if s.Build != j.build || s.Merge != j.merge {
			j.fail("the ruleset left ci-ok and changed the queue's sizes in one write at %s; the cutover changes one at a time", at)
		}
	case !slices.Equal(next, j.required):
		j.fail("the required checks changed to %v at %s, neither the cutover's nor the rollback's change", next, at)
	default:
		j.sizesChange(s, at)
	}
	j.required, j.build, j.merge = next, s.Build, s.Merge
	// A merge group queued across the change needs both sets.
	for _, e := range j.read {
		if e.Group != "" && slices.Contains(j.queued, e.Number) {
			j.need(e.Group)
		}
	}
}

// sizesChange holds a write that keeps the required checks: the cutover raises the queue's sizes
// one at a time, entries to build first, while ci-ok is not required and no rollback is open.
func (j *handoverJudge) sizesChange(s handoverStep, at string) {
	buildRaised, mergeRaised := s.Build > j.build, s.Merge > j.merge
	switch {
	case j.rollback && (buildRaised || mergeRaised):
		j.fail("the queue's sizes rose at %s during the rollback", at)
	case !buildRaised && !mergeRaised:
		if s.Build < j.build || s.Merge < j.merge {
			j.fail("the queue's sizes went down at %s outside a return of ci-ok", at)
		}
	case buildRaised && mergeRaised:
		j.fail("max_entries_to_build and max_entries_to_merge rose together at %s; the cutover raises them one at a time", at)
	case requires(j.required, "ci-ok"):
		j.fail("the queue's sizes rose at %s while ci-ok was required", at)
	case mergeRaised && s.Build != raisedSize:
		j.fail("max_entries_to_merge rose at %s before max_entries_to_build", at)
	}
}

func (j *handoverJudge) cutoverChange(next []handoverCheck) {
	if !slices.Equal(next, requiredAfterCutover) {
		j.fail("the cutover's required checks are %v, want %v", next, requiredAfterCutover)
	}
	if j.role != "land" {
		j.fail("the ruleset left ci-ok while the bot was in %q mode, not land", j.role)
	}
	ours := 0
	for _, n := range j.queued {
		if j.byBot[n] {
			ours++
		} else {
			j.fail("the ruleset left ci-ok while the queue held #%d, which the bot did not enter", n)
		}
	}
	if ours == 0 {
		j.fail("the ruleset left ci-ok with no entry of the bot's queued")
	}
	if !j.foreignRemoved {
		j.fail("the ruleset left ci-ok with no entry outside the bot's journal removed before it")
	}
	j.cutovers++
	j.foreignRemoved, j.drainedWithOthers, j.staged = false, false, false
}

func (j *handoverJudge) ciOkBack(s handoverStep, next []handoverCheck, at string) {
	if !slices.Equal(next, requiredBeforeCutover) {
		j.fail("the required checks at %s are %v, want %v", at, next, requiredBeforeCutover)
	}
	if !j.rollback {
		j.fail("ci-ok became required again at %s with no rollback begun", at)
	}
	if j.role != "stage" {
		j.fail("ci-ok became required again while the bot was in %q mode, not stage", j.role)
	}
	if len(j.queued) > 0 {
		j.fail("ci-ok became required again with %s queued", listed(j.queued))
	}
	if s.Build != buildBefore {
		j.fail("max_entries_to_build is %d when ci-ok became required again, want %d", s.Build, buildBefore)
	}
	if s.Merge != mergeBefore {
		j.fail("max_entries_to_merge is %d when ci-ok became required again, want %d", s.Merge, mergeBefore)
	}
	if !j.drainedWithOthers {
		j.fail("the rollback before %s removed no entry from the tail while another entry was queued", at)
	}
	if !j.staged {
		j.fail("the bot did not go to stage mode in the rollback before %s", at)
	}
	j.returns++
	j.rollback, j.revertPhase = false, true
}

func (j *handoverJudge) roleStep(s handoverStep, at string) {
	switch s.Role {
	case "stage":
		switch {
		case !j.haveRead || j.changed:
			j.fail("the bot went to stage mode at %s before a queue read showed the queue empty", at)
		case len(j.read) > 0:
			j.fail("the bot went to stage mode with %s still queued", listed(numbers(j.read)))
		}
		j.staged = j.staged || j.rollback
	case "land":
		j.revertPhase = false
	default:
		j.unread("the role step at %s names mode %q, not land or stage", at, s.Role)
	}
	j.role = s.Role
}

func (j *handoverJudge) rollbackStep(at string) {
	if j.role != "land" {
		j.fail("the rollback began at %s with the bot in %q mode, not land", at, j.role)
	}
	if j.cutovers == j.returns {
		j.fail("a rollback began at %s with no cutover before it", at)
	}
	if j.rollback {
		j.fail("a second rollback began at %s while one was open", at)
	}
	j.rollback, j.pending, j.removed = true, 0, 0
	j.rollbacks = append(j.rollbacks, [2]int{j.build, j.merge})
	j.known = map[int]string{}
	for _, e := range j.read {
		if e.Group != "" {
			j.known[e.Number] = e.Group
		}
	}
}

func (j *handoverJudge) enterStep(s handoverStep, p handoverPull) {
	if j.required == nil {
		j.fail("#%d entered before the run set the required checks", s.Number)
	}
	if p.Part == "cutover" {
		if requires(j.required, "ci-ok") {
			j.fail("#%d, which removes the merge_group trigger, entered while ci-ok was required", s.Number)
		}
		if s.By != "bot" {
			j.fail("the cutover pull request #%d entered outside the bot's route", s.Number)
		}
	}
	// No role takes a queue step during the rollback: any entry fails, whoever made it.
	if j.rollback {
		j.fail("#%d entered during the rollback", s.Number)
	} else if s.By == "bot" && j.revertPhase {
		j.fail("the bot entered #%d after the rollback began", s.Number)
	}
	if p.Part == "revert" {
		if !j.revertPhase {
			j.fail("the revert #%d entered before ci-ok and pr-title were required again", s.Number)
		}
		j.revertEntries[s.Number]++
	} else if j.revertPhase {
		revert := j.revertQueued()
		j.besideRevert(s.Number, s.Jump || revert == 0, revert)
	}
	j.queued = slices.DeleteFunc(j.queued, func(n int) bool { return n == s.Number })
	if s.Jump {
		j.queued = append([]int{s.Number}, j.queued...)
	} else {
		j.queued = append(j.queued, s.Number)
	}
	j.byBot[s.Number] = s.By == "bot"
	j.enteredBy[s.Number] = s.By
	j.changed = true
}

func (j *handoverJudge) removeStep(s handoverStep, p handoverPull) {
	pos, last := slices.Index(numbers(j.read), s.Number), len(j.read)-1
	if !j.haveRead || pos < 0 {
		j.fail("#%d was removed while its last queue read did not hold it", s.Number)
	}
	if s.By == "bot" && j.rollback {
		switch {
		case pos == 0 && last > 0:
			j.fail("the bot removed #%d from the head of the queue, ahead of %s", s.Number, listed(numbers(j.read[1:])))
		case pos > 0 && pos != last:
			j.fail("the bot removed #%d from position %d of %d, not the tail", s.Number, pos+1, last+1)
		}
		if j.pending != 0 {
			j.fail("the bot removed #%d before a queue read showed #%d gone", s.Number, j.pending)
		}
		if pos >= 0 && pos == last && last > 0 {
			j.drainedWithOthers = true
		}
		j.pending, j.removed = s.Number, s.Number
	}
	if p.Part == "foreign" && s.By == "bot" && j.enteredBy[s.Number] == "other" && !j.rollback && !j.revertPhase {
		if j.role != "land" {
			j.fail("the bot removed #%d, which it did not enter, in %q mode, not land", s.Number, j.role)
		}
		j.foreignRemoved = true
	}
	if p.Part == "revert" && j.revertPhase {
		j.revertLeft[s.Number]++
	}
	j.dequeue(s.Number)
}

func (j *handoverJudge) queueStep(s handoverStep) {
	queue := numbers(s.Queue)
	if j.pending != 0 && !slices.Contains(queue, j.pending) {
		j.pending = 0
	}
	if j.rollback {
		// A group GitHub builds for an entry already queued is a rebuild, whichever read shows it.
		for _, e := range s.Queue {
			if e.Group == "" {
				continue
			}
			if old, ok := j.known[e.Number]; ok && old != e.Group {
				if j.removed != 0 {
					j.fail("removing #%d built merge group %s for #%d", j.removed, e.Group, e.Number)
				} else {
					j.fail("#%d's merge group changed from %s to %s in the rollback", e.Number, old, e.Group)
				}
			}
			j.known[e.Number] = e.Group
		}
	}
	if j.revertPhase {
		revert := 0
		for _, n := range queue {
			if j.pulls[n].Part == "revert" {
				revert = n
				break
			}
		}
		at := slices.Index(queue, revert)
		for i, n := range queue {
			if n != revert {
				j.besideRevert(n, revert == 0 || i < at, revert)
			}
		}
	}
	for i, e := range s.Queue {
		if e.Group == "" {
			continue
		}
		if _, ok := j.members[e.Group]; !ok {
			j.members[e.Group] = slices.Clone(queue[:i+1])
		}
		j.owner[e.Group] = e.Number
		j.lastGroup[e.Number] = e.Group
		j.need(e.Group)
	}
	j.read, j.queued, j.haveRead, j.changed = s.Queue, queue, true, false
}

func checkHandover(r *handoverRecord, _ options) result {
	j := &handoverJudge{seen: map[string]bool{}, pulls: map[int]handoverPull{}, byBot: map[int]bool{}, enteredBy: map[int]string{}, needs: map[string]map[handoverCheck]bool{}, members: map[string][]int{}, owner: map[string]int{}, lastGroup: map[int]string{}, revertEntries: map[int]int{}, revertLeft: map[int]int{}}
	entries, reads := 0, 0
	for _, s := range r.Steps {
		switch s.Kind {
		case "enter":
			entries++
		case "queue":
			reads++
		}
	}
	if entries == 0 {
		j.unread("the run recorded no queue entry")
	}
	if len(r.Groups) == 0 {
		j.unread("the run recorded no merge group")
	}
	if reads == 0 {
		j.unread("the run recorded no queue read")
	}
	if len(j.out.unknown) > 0 {
		return j.out
	}
	checkScratchEnforcement(r.Ruleset, &j.out)
	shape := checkQueueShape(r.Ruleset)
	j.out.unknown = append(j.out.unknown, shape.unknown...)
	j.out.failures = append(j.out.failures, shape.failures...)
	for _, p := range r.PullRequests {
		j.pulls[p.Number] = p
	}
	for _, s := range r.Steps {
		at := s.At.Format(time.RFC3339)
		var p handoverPull
		if s.Kind == "enter" || s.Kind == "remove" || s.Kind == "cleanup" {
			var ok bool
			if p, ok = j.pulls[s.Number]; !ok {
				j.unread("the %s at %s names #%d, which the run did not open", s.Kind, at, s.Number)
				continue
			}
			if s.By != "bot" && s.By != "other" {
				j.unread("the %s of #%d at %s names writer %q, not bot or other", s.Kind, s.Number, at, s.By)
				continue
			}
		}
		switch s.Kind {
		case "ruleset":
			j.rulesetStep(s, at)
		case "role":
			j.roleStep(s, at)
		case "rollback":
			j.rollbackStep(at)
		case "enter":
			j.enterStep(s, p)
		case "remove":
			j.removeStep(s, p)
		case "cleanup":
			j.dequeue(s.Number)
		case "queue":
			j.queueStep(s)
		default:
			j.unread("the step at %s has kind %q", at, s.Kind)
		}
	}
	groups := map[string]handoverGroup{}
	for _, g := range r.Groups {
		groups[g.SHA] = g
	}
	for _, sha := range j.groupOrder {
		g, ok := groups[sha]
		if !ok {
			j.unread("merge group %s has no recorded check runs", sha)
			continue
		}
		for _, check := range sortedRequired(mapKeys(j.needs[sha])) {
			if !slices.ContainsFunc(g.Checks, func(run checkRun) bool { return producedBy(run, sha, check) }) {
				j.fail("merge group %s (%s) got no %s, which the ruleset required while it was queued", sha, listed(j.members[sha]), check.Context)
				if own := j.pulls[j.owner[sha]]; own.MergedAt != nil {
					j.fail("GitHub merged #%d though its merge group %s got no %s", own.Number, sha, check.Context)
				}
			}
		}
	}
	j.complete(r, groups)
	return j.out
}

// complete fails a record that does not show the whole run: each cutover and revert merged with its
// checks passed, each revert out once and in again, and both rollbacks back to the sizes before.
func (j *handoverJudge) complete(r *handoverRecord, groups map[string]handoverGroup) {
	cutovers, reverts := 0, 0
	for _, p := range r.PullRequests {
		switch p.Part {
		case "cutover":
			cutovers++
			j.landed("cutover pull request", p, groups, requiredAfterCutover)
		case "revert":
			reverts++
			j.landed("revert", p, groups, requiredBeforeCutover)
			if j.revertLeft[p.Number] == 0 || j.revertEntries[p.Number] < 2 {
				j.fail("the revert #%d did not leave the queue unmerged and enter again", p.Number)
			}
		}
	}
	if cutovers == 0 {
		j.fail("the record names no cutover pull request")
	}
	if reverts == 0 {
		j.fail("the record names no revert")
	}
	if j.cutovers == 0 {
		j.fail("the record shows no change of the required checks from %v to %v", requiredBeforeCutover, requiredAfterCutover)
	}
	if j.returns < j.cutovers {
		j.fail("the record shows %d cutovers and %d returns of %v", j.cutovers, j.returns, requiredBeforeCutover)
	}
	for _, want := range []struct {
		sizes [2]int
		what  string
	}{{[2]int{raisedSize, mergeBefore}, "max_entries_to_build alone went to 50"}, {[2]int{raisedSize, raisedSize}, "both queue sizes went to 50"}} {
		if !slices.Contains(j.rollbacks, want.sizes) {
			j.fail("the record shows no rollback after %s", want.what)
		}
	}
}

// producedBy is whether run is a producer of check on the merge group: any status counts, since a
// group the run removed may never finish its checks.
func producedBy(run checkRun, sha string, check handoverCheck) bool {
	return run.Name == check.Context && run.HeadSHA == sha && (check.App == 0 || run.App.ID == check.App)
}

// landed fails unless the pull request merged with each of want passed on its own merge group.
func (j *handoverJudge) landed(what string, p handoverPull, groups map[string]handoverGroup, want []handoverCheck) {
	if p.MergedAt == nil {
		j.fail("the %s #%d did not merge", what, p.Number)
		return
	}
	sha := j.lastGroup[p.Number]
	if sha == "" {
		j.unread("the %s #%d merged with no merge group the run read", what, p.Number)
		return
	}
	for _, check := range want {
		if !slices.ContainsFunc(groups[sha].Checks, func(run checkRun) bool {
			return producedBy(run, sha, check) && run.Status == "completed" && cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassPass
		}) {
			j.fail("the %s #%d merged without a passed %s on its merge group %s", what, p.Number, check.Context, sha)
		}
	}
}
