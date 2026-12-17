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
// and the check reads its record.

const githubActionsAppID int64 = 15368

var (
	// requiredBeforeCutover is legion's required set before the cutover and after its rollback.
	requiredBeforeCutover = []requiredCheck{{"ci-ok", githubActionsAppID}, {"pr-title", githubActionsAppID}}
	// requiredAfterCutover is the cutover's required set (spec, "Required checks and the one writer").
	requiredAfterCutover = []requiredCheck{{"merge-bot", queueWriterAppID}, {"pr-title", githubActionsAppID}}
)

// The control orders (c-handover's negative control).
const (
	orderWrong     = "wrong-order"
	orderAhead     = "entry-ahead"
	orderDrainHead = "drain-from-head"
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
// mirrored workflows), bot (an entry the bot makes before the cutover), foreign (an entry outside the
// journal), cutover (removes ci.yaml's merge_group trigger), drain (an entry the rollback removes),
// revert (restores the trigger) or ahead (the entry-ahead control's entry).
type handoverPull struct {
	Number   int        `json:"number"`
	Part     string     `json:"part"`
	Head     string     `json:"head"`
	NodeID   string     `json:"node_id,omitempty"`
	MergedAt *time.Time `json:"merged_at"`
}

// handoverStep is one action of the run or one read of the queue. Kind is required (the ruleset's
// required checks, read back after the write), role (the bot's mode: land or stage), rollback (the
// rollback begins), enter, remove, cleanup (a removal after the run, which no rule judges) or queue.
// By is bot for an entry or removal the bot journals, other for any other writer.
type handoverStep struct {
	At       time.Time       `json:"at"`
	Kind     string          `json:"kind"`
	Required []requiredCheck `json:"required,omitempty"`
	Role     string          `json:"role,omitempty"`
	Number   int             `json:"number,omitempty"`
	By       string          `json:"by,omitempty"`
	Jump     bool            `json:"jump,omitempty"`
	Queue    []queuedEntry   `json:"queue,omitempty"`
}

// requiredCheck is one required check of the ruleset and the App it pins, 0 for none.
type requiredCheck struct {
	Context string `json:"context"`
	App     int64  `json:"app,omitempty"`
}

func (c requiredCheck) String() string { return c.Context }

// handoverGroup is one merge group the run saw and every check run on it, read after the run.
type handoverGroup struct {
	SHA     string     `json:"sha"`
	Members []int      `json:"members"`
	Checks  []checkRun `json:"checks"`
}

func sortedRequired(checks []requiredCheck) []requiredCheck {
	out := slices.Clone(checks)
	slices.SortFunc(out, func(a, b requiredCheck) int { return strings.Compare(a.Context, b.Context) })
	return out
}

func requires(checks []requiredCheck, name string) bool {
	return slices.ContainsFunc(checks, func(c requiredCheck) bool { return c.Context == name })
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

// handoverJudge walks the steps in order. queued is the queue as the steps leave it: the last read,
// then the entries and removals after it.
type handoverJudge struct {
	out      result
	seen     map[string]bool
	pulls    map[int]handoverPull
	revertPR int
	required []requiredCheck
	role     string
	rollback bool
	// revertPhase holds from the rollback's return to ci-ok: the revert must be the only entry.
	revertPhase      bool
	byBot            map[int]bool
	queued           []int
	read             []queuedEntry
	haveRead         bool
	changedSinceRead bool
	// pending is a drain removal no queue read has shown done; beforeRemoval is the read it was
	// made against, until the next read.
	pending, removed int
	beforeRemoval    []queuedEntry
	needs            map[string]map[requiredCheck]bool
	groupOrder       []string
	members          map[string][]int
	owner            map[string]int // each merge group's own entry: the last entry it holds
	lastGroup        map[int]string
	// The phases a complete run shows.
	cutover, foreignRemoved, drainedWithOthers, staged bool
	revertEntries, revertLeft                          int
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
		j.needs[group] = map[requiredCheck]bool{}
		j.groupOrder = append(j.groupOrder, group)
	}
	for _, check := range j.required {
		j.needs[group][check] = true
	}
}

func (j *handoverJudge) dequeue(number int) {
	j.queued = slices.DeleteFunc(j.queued, func(n int) bool { return n == number })
	delete(j.byBot, number)
	j.changedSinceRead = true
}

func (j *handoverJudge) aheadOfRevert(number int, ahead bool) {
	if ahead {
		j.fail("#%d entered ahead of the revert #%d", number, j.revertPR)
	} else {
		j.fail("#%d was queued with the revert #%d, which must be the only entry", number, j.revertPR)
	}
}

func (j *handoverJudge) requiredStep(s handoverStep) {
	next := sortedRequired(s.Required)
	if len(next) == 0 {
		j.unread("the required-check change at %s recorded no check", s.At.Format(time.RFC3339))
		return
	}
	before, after := requires(j.required, "ci-ok"), requires(next, "ci-ok")
	switch {
	case j.required == nil || !before && after:
		if !slices.Equal(next, requiredBeforeCutover) {
			j.fail("the required checks at %s are %v, want %v", s.At.Format(time.RFC3339), next, requiredBeforeCutover)
		}
		if j.required != nil {
			j.revertPhase = j.rollback
			if !j.rollback {
				j.fail("ci-ok became required again at %s before the rollback began", s.At.Format(time.RFC3339))
			}
			if j.role != "stage" {
				j.fail("ci-ok became required again while the bot was in %q mode, not stage", j.role)
			}
			if len(j.queued) > 0 {
				j.fail("ci-ok became required again with %s queued", listed(j.queued))
			}
		}
	case before && !after:
		if !slices.Equal(next, requiredAfterCutover) {
			j.fail("the cutover's required checks are %v, want %v", next, requiredAfterCutover)
		}
		if j.role != "land" {
			j.fail("the ruleset left ci-ok while the bot was in %q mode, not land", j.role)
		}
		for _, n := range j.queued {
			if !j.byBot[n] {
				j.fail("the ruleset left ci-ok while the queue held #%d, which the bot did not enter", n)
			}
		}
		j.cutover = true
	case !slices.Equal(next, j.required):
		j.fail("the required checks changed to %v at %s, neither the cutover's nor the rollback's change", next, s.At.Format(time.RFC3339))
	}
	j.required = next
	// A merge group queued across the change needs both sets.
	for _, e := range j.read {
		if e.Group != "" && slices.Contains(j.queued, e.Number) {
			j.need(e.Group)
		}
	}
}

func (j *handoverJudge) enterStep(s handoverStep, p handoverPull) {
	if j.required == nil {
		j.fail("#%d entered before the run set the required checks", s.Number)
	}
	if p.Part == "cutover" && requires(j.required, "ci-ok") {
		j.fail("#%d, which removes the merge_group trigger, entered while ci-ok was required", s.Number)
	}
	if s.By == "bot" && j.rollback {
		j.fail("the bot entered #%d after the rollback began", s.Number)
	}
	if p.Part == "revert" {
		j.revertEntries++
	} else if j.revertPhase {
		j.aheadOfRevert(s.Number, s.Jump || !slices.Contains(j.queued, j.revertPR))
	}
	j.queued = slices.DeleteFunc(j.queued, func(n int) bool { return n == s.Number })
	if s.Jump {
		j.queued = append([]int{s.Number}, j.queued...)
	} else {
		j.queued = append(j.queued, s.Number)
	}
	j.byBot[s.Number] = s.By == "bot"
	j.changedSinceRead = true
}

func (j *handoverJudge) removeStep(s handoverStep, p handoverPull) {
	if s.By == "bot" && j.rollback {
		pos, last := slices.Index(numbers(j.read), s.Number), len(j.read)-1
		switch {
		case !j.haveRead || pos < 0:
			j.fail("the bot removed #%d, which its last queue read did not hold", s.Number)
		case pos == 0 && last > 0:
			j.fail("the bot removed #%d from the head of the queue, ahead of %s", s.Number, listed(numbers(j.read[1:])))
		case pos != last:
			j.fail("the bot removed #%d from position %d of %d, not the tail", s.Number, pos+1, last+1)
		}
		if j.pending != 0 {
			j.fail("the bot removed #%d before a queue read showed #%d gone", s.Number, j.pending)
		}
		if pos == last && last > 0 {
			j.drainedWithOthers = true
		}
		j.pending, j.removed, j.beforeRemoval = s.Number, s.Number, j.read
	}
	if p.Part == "foreign" && s.By == "bot" && !j.cutover {
		if j.role != "land" {
			j.fail("the bot removed #%d, which it did not enter, in %q mode, not land", s.Number, j.role)
		}
		j.foreignRemoved = true
	}
	if p.Part == "revert" {
		j.revertLeft++
	}
	j.dequeue(s.Number)
}

func (j *handoverJudge) queueStep(s handoverStep) {
	queue := numbers(s.Queue)
	if j.pending != 0 && !slices.Contains(queue, j.pending) {
		j.pending = 0
	}
	if j.beforeRemoval != nil {
		for _, e := range s.Queue {
			for _, old := range j.beforeRemoval {
				if old.Number == e.Number && old.Group != "" && e.Group != "" && old.Group != e.Group {
					j.fail("removing #%d built merge group %s for #%d", j.removed, e.Group, e.Number)
				}
			}
		}
		j.beforeRemoval = nil
	}
	if j.revertPhase {
		at := slices.Index(queue, j.revertPR)
		for i, n := range queue {
			if n != j.revertPR {
				j.aheadOfRevert(n, at < 0 || i < at)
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
	j.read, j.queued, j.haveRead, j.changedSinceRead = s.Queue, queue, true, false
}

func checkHandover(r *handoverRecord, _ options) result {
	j := &handoverJudge{seen: map[string]bool{}, pulls: map[int]handoverPull{}, byBot: map[int]bool{}, needs: map[string]map[requiredCheck]bool{}, members: map[string][]int{}, owner: map[string]int{}, lastGroup: map[int]string{}}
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
	settings := checkMergeQueueSettings(r.Ruleset)
	j.out.unknown = append(j.out.unknown, settings.unknown...)
	j.out.failures = append(j.out.failures, settings.failures...)
	cutoverPR := 0
	for _, p := range r.PullRequests {
		j.pulls[p.Number] = p
		switch {
		case p.Part == "cutover" && cutoverPR == 0:
			cutoverPR = p.Number
		case p.Part == "revert" && j.revertPR == 0:
			j.revertPR = p.Number
		}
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
		case "required":
			j.requiredStep(s)
		case "role":
			if s.Role == "stage" {
				switch {
				case !j.haveRead || j.changedSinceRead:
					j.fail("the bot went to stage mode at %s before a queue read showed the queue empty", at)
				case len(j.read) > 0:
					j.fail("the bot went to stage mode with %s still queued", listed(numbers(j.read)))
				}
				j.staged = j.staged || j.rollback
			} else if s.Role != "land" {
				j.unread("the role step at %s names mode %q, not land or stage", at, s.Role)
			}
			j.role = s.Role
		case "rollback":
			if j.role != "land" {
				j.fail("the rollback began with the bot in %q mode, not land", j.role)
			}
			j.rollback = true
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
	j.landed("cutover pull request", cutoverPR, groups)
	j.landed("revert", j.revertPR, groups)
	if !j.cutover {
		j.fail("the record shows no change of the required checks from %v to %v", requiredBeforeCutover, requiredAfterCutover)
	}
	if !j.foreignRemoved {
		j.fail("the record shows no entry outside the bot's journal removed before the cutover")
	}
	switch {
	case !j.rollback:
		j.fail("the record shows no rollback")
	case !j.drainedWithOthers:
		j.fail("the rollback removed no entry from the tail while another entry was queued")
	}
	if !j.staged {
		j.fail("the bot did not go to stage mode after the rollback")
	}
	if !j.revertPhase {
		j.fail("the record shows no return of the required checks to %v after the rollback", requiredBeforeCutover)
	}
	if j.revertPR != 0 && (j.revertLeft == 0 || j.revertEntries < 2) {
		j.fail("the revert #%d did not leave the queue unmerged and enter again", j.revertPR)
	}
	return j.out
}

func mapKeys[K comparable, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// producedBy is whether run is a producer of check on the merge group: any status counts, since a
// group the run removed may never finish its checks.
func producedBy(run checkRun, sha string, check requiredCheck) bool {
	return run.Name == check.Context && run.HeadSHA == sha && (check.App == 0 || run.App.ID == check.App)
}

// landed fails unless the pull request merged with every check its own merge group needed passed.
func (j *handoverJudge) landed(what string, number int, groups map[string]handoverGroup) {
	if number == 0 {
		j.fail("the record names no %s", what)
		return
	}
	if j.pulls[number].MergedAt == nil {
		j.fail("the %s #%d did not merge", what, number)
		return
	}
	sha := j.lastGroup[number]
	if sha == "" {
		j.unread("the %s #%d merged with no merge group the run read", what, number)
		return
	}
	for _, check := range sortedRequired(mapKeys(j.needs[sha])) {
		if !slices.ContainsFunc(groups[sha].Checks, func(run checkRun) bool {
			return producedBy(run, sha, check) && run.Status == "completed" && cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassPass
		}) {
			j.fail("the %s #%d merged without a passed %s on its merge group %s", what, number, check.Context, sha)
		}
	}
}
