package windowjudge

import (
	"slices"
	"strconv"
	"strings"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
)

// The rule judge of the recorded-history replay (R24, dispatch://INFRA-6534/spec#b-r-replay):
// CheckRules checks the verdicts the canonical evaluator returned at one moment against assertions
// over that moment's facts. The assertions are written again from the spec's rules and from the
// merge window's Quint model (tests/models/merge-window/merge_window.qnt, its properties
// holdersReady to giveWayOnlyPastReadGap), each predicate one function named after the model's
// property. The judge never asks the evaluator again for an expected answer, and it holds no rank
// or readiness rule of the evaluator's: rules_rank.go and rules_ready.go state them from the spec's
// text. A predicate that needs a fact the snapshot or the record lacks reports that gap as unjudged,
// with its rule, its predicate and its reason, and never takes the fact as clean, equal, empty or
// current. A violation is a rule break unless one of the four known causes of the evaluator's old
// rank explains it (judgeRanked).
//
// The rules, the predicates that judge them, and what each leaves unjudged on the recorded week (as
// windowjudge's snapshot reads it at this head: every pull request's reviews unread, no head branch,
// no stack read, review mode, ReadAt set to the moment itself) and why:
//
//   - R1, R19 (rank): inside holdersHigher, lowerWaits, highestNeverHeld, capByRank, capWaitsOnlyWhenFull and R25's queued-top exemption; unjudged: a tie at one board place (no creation time recorded), a raise whose walk reaches a blocker of no recorded status (Record.UnreadBlockers), and, of a pull request that may be a stack layer (no head branches recorded), a comparison that a rank an open pull request counts at could settle by R7's inheritance (inheritBound).
//   - R2 (ready): inside every predicate through readinessOf; unjudged: a pull request outside the queue, whose reviews are unread, and an approval that counts only through the carry.
//   - R3 (window): holdersReady, holdersHigher, holdersConflict, lowerWaits; unjudged: what R2 and R1 leave open, a pair with no directional answer, and a hold by a holder whose queue place is unread, which its rank does not justify.
//   - R4 (entry): queuedKeepsItsStay; unjudged: a queued pull request whose queue place was not read at its head.
//   - R5 (fresh): no predicate; unjudged at every moment: event deliveries and reconcile passes are not recorded.
//   - R6 (names): highestNeverHeld, sharedHeadJudgedOnce, and lowerWaits's naming of the holder; unjudged: what R2 and R1 leave open.
//   - R7 (stacks): stackNeverHoldsItself; stack rank inheritance is not derived, only bounded by the ranks of the snapshot's open pull requests (inheritBound); unjudged: a relation only branches show, since no stack is read.
//   - R8 (unknown): noSuccessOnUnread, giveWayOnlyPastReadGap, and recovery across moments through GaveWay (judgedAgainOnRecovery); unjudged: the 15-minute give-way and the recovery, since the record holds no complete-read times.
//   - R9 (no signal): no predicate; unjudged at every moment: labels, titles and branch names are not recorded.
//   - R25 (queue ahead): queuedConflictNeverFree; unjudged: a pair with no directional answer, or an entry whose queue place is unread.
//   - R26 (cap, the replay's setting): capRespected, capByRank, capWaitsOnlyWhenFull, and initialTailTrim at a repository's first judged moment; unjudged: a moment whose queue read is missing or stale, places a move the queue has not read may take, and a tail trim of a queue that already holds entries at its first moment.

// RecordFacts are facts only the record holds, read at the same moment as the snapshot. The record
// holds no issue creation time, so a tie of two issues at one board place is unjudged (gapCreation).
type RecordFacts struct {
	// BlockedBy maps an issue key to the keys of its unfinished start prerequisites at the moment.
	BlockedBy map[string][]string
	// BlockedByRead is false where the record's blocked_by links are not read at all at this
	// moment (then no rank raise can be judged).
	BlockedByRead bool
	// UnreadBlockers is each blocker, with a blocked_by link standing at the moment, whose
	// Dispatch status is not read then, a blocker that is no issue of the window among them:
	// whether it is unfinished, and so the raise it passes on, is not read. A raise whose walk
	// reaches one is unjudged; every other raise stays judged.
	UnreadBlockers map[string]bool
	// ReadTimesRecorded is true where the snapshot's ReadAt is the start of a complete read of the
	// repository that the record holds. It is false where the replay set ReadAt to the moment
	// itself, as windowjudge's snapshot does for the recorded week: R8's 15-minute give-way is then
	// unjudged, never a pass.
	ReadTimesRecorded bool
}

// RankBase says which features of the one rank (R1, R19) the evaluator under judgement has.
type RankBase struct {
	CrossProject bool // two projects' issues of one priority are not tied
	BoardFirst   bool // board rank before priority (priority is no part of rank)
	TieBreak     bool // two issues at one board place are ordered by creation time then key
	BlockedBy    bool // an unfinished prerequisite raises the rank of what it blocks
}

// OneRank is whether the base has every feature of the one rank: then every rank difference is a
// rule break, and none is a known failure.
func (b RankBase) OneRank() bool {
	return b.CrossProject && b.BoardFirst && b.TieBreak && b.BlockedBy
}

// Lacks is the cause of each feature the base lacks, in causeOrder.
func (b RankBase) Lacks() []Cause {
	var lacks []Cause
	for _, c := range causeOrder {
		if !b.has(c) {
			lacks = append(lacks, c)
		}
	}
	return lacks
}

// has is whether the base has the feature whose absence c names.
func (b RankBase) has(c Cause) bool {
	switch c {
	case CauseCrossProject:
		return b.CrossProject
	case CausePriorityFirst:
		return b.BoardFirst
	case CauseBoardTie:
		return b.TieBreak
	case CauseBlockedBy:
		return b.BlockedBy
	}
	return false
}

// with is b with the feature whose absence c names set to has.
func (b RankBase) with(c Cause, has bool) RankBase {
	switch c {
	case CauseCrossProject:
		b.CrossProject = has
	case CausePriorityFirst:
		b.BoardFirst = has
	case CauseBoardTie:
		b.TieBreak = has
	case CauseBlockedBy:
		b.BlockedBy = has
	}
	return b
}

// Cause is one of the four known causes of the evaluator's old rank (dispatch://INFRA-6534/ask/
// e0906137-19fe-43c5-be7a-7a40d9f7226b; model_replay_test.go's rankGap): two projects' issues of
// one priority rank equal; priority before board rank; two issues at one board place rank equal; no
// blocked_by raise.
type Cause string

// The four known causes, each the absence of one feature of RankBase.
const (
	CauseCrossProject  Cause = "cross-project-tie"
	CausePriorityFirst Cause = "priority-first"
	CauseBoardTie      Cause = "board-place-tie"
	CauseBlockedBy     Cause = "no-blocked-by-raise"
)

// causeOrder is the order the causes are named and tried in (model_replay_test.go's rankCause): from
// the evaluator's old rank toward the spec's.
var causeOrder = []Cause{CauseCrossProject, CausePriorityFirst, CauseBoardTie, CauseBlockedBy}

// RuleInput is one moment of one repository as the replay judged it.
type RuleInput struct {
	Snapshot   bridge.SnapshotInput
	Evaluation bridge.Evaluation
	Answers    bridge.Answers // the directional answers the evaluation was judged with (may be nil)
	Now        time.Time
	QueueCap   uint // the cap setting the snapshot was prepared with; 0 = none
	Record     RecordFacts
	Base       RankBase
}

// RuleBreak is one verdict that breaks a predicate: the rule and the predicate, the repository and
// the moment, the head the verdict is at, the pull request whose verdict it is (Pull), the other
// pull request the predicate read (Holder: the holder, the queue entry, the other pull request at
// the head, or the pull request waiting for the cap; 0 for none), and Line, what is wrong in plain
// words.
type RuleBreak struct {
	Rule, Predicate, Repo string
	At                    time.Time
	Head                  string
	Pull, Holder          int
	Line                  string
}

// Unjudged is one gap: a predicate of a rule that a moment's facts cannot settle, and why. The reason
// names a kind of missing fact, never a pull request, so a report counts each kind across moments.
type Unjudged struct{ Rule, Predicate, Reason string }

// RuleReport is what CheckRules found. Checked counts, by "<rule> <predicate>", each time a
// predicate was evaluated to an answer, whatever the answer; Unjudged counts each gap; Breaks are
// the violations no known cause explains (bounded by the caller); Known are the violations a known
// cause of the evaluator's old rank explains, by cause: each is a failure counted apart, never an
// agreement. A count of verdict kinds is never a count of rule breaks.
type RuleReport struct {
	Checked  map[string]int
	Unjudged map[Unjudged]int
	Breaks   []RuleBreak
	Known    map[Cause][]RuleBreak
}

// Add merges other's counts and violations into r (the replay adds one report per moment).
func (r *RuleReport) Add(other RuleReport) {
	if r.Checked == nil {
		r.Checked = map[string]int{}
	}
	if r.Unjudged == nil {
		r.Unjudged = map[Unjudged]int{}
	}
	if r.Known == nil {
		r.Known = map[Cause][]RuleBreak{}
	}
	for key, n := range other.Checked {
		r.Checked[key] += n
	}
	for gap, n := range other.Unjudged {
		r.Unjudged[gap] += n
	}
	r.Breaks = append(r.Breaks, other.Breaks...)
	for cause, breaks := range other.Known {
		r.Known[cause] = append(r.Known[cause], breaks...)
	}
}

// CheckRules checks in's evaluation against every predicate of rules_checks.go, each evaluated where
// the moment's facts allow, and names R5's and R9's facts the record does not hold as gaps.
func CheckRules(in RuleInput) RuleReport {
	s := newScene(in)
	s.unrecorded()
	s.holdersReady()
	s.holdersHigher()
	s.holdersConflict()
	s.lowerWaits()
	s.stackNeverHoldsItself()
	s.highestNeverHeld()
	s.sharedHeadJudgedOnce()
	s.queuedConflictNeverFree()
	s.queuedKeepsItsStay()
	s.capRespected()
	s.capByRank()
	s.capWaitsOnlyWhenFull()
	s.noSuccessOnUnread()
	s.giveWayOnlyPastReadGap()
	return s.report
}

// GaveWay is, for each pull request with a verdict in in's evaluation, whether that verdict gives way
// (R8). R8's recovery, "When its reads come back, it judges every head again", reads two consecutive
// moments, so the replay compares GaveWay at one moment with the verdicts of the next.
func GaveWay(in RuleInput) map[int]bool {
	gave := map[int]bool{}
	for _, h := range in.Evaluation.Heads {
		for _, v := range h.PullRequests {
			if v.Kind != bridge.MergeGroup {
				gave[v.Number] = gave[v.Number] || v.Kind == bridge.GivesWay
			}
		}
	}
	return gave
}

// readGap is R8's bound: "When the window has read nothing of a repository's queue and approvals for
// 15 minutes", it gives way. A read exactly 15 minutes old is within it; an older one is past it.
const readGap = 15 * time.Minute

// The gaps the predicates report: each names a kind of fact the moment lacks, never a pull request.
const (
	gapNotInSnapshot = "the pull request is not in the snapshot"
	gapLink          = "a pull request's issue link is not read"
	gapIssue         = "a pull request's issue is not read"
	gapBlockedBy     = "the record's blocked_by links or issue statuses are not read at this moment"
	gapBlockedIssue  = "an issue that a pull request's issue blocks is not in the snapshot"
	gapCreation      = "issue creation time not recorded"
	gapDefaultBranch = "the repository's default branch is not read"
	gapBaseBranch    = "a pull request's base branch is not read"
	gapHeadBranch    = "a pull request's head branch is not read while another pull request is based on a branch other than the default branch"
	gapStack         = "a pull request is a layer of a stack, and the rank a stack inherits and the layers below a layer (R7) are not judged here"
	gapStackRead     = "a pull request's stack is not read"
	gapState         = "a pull request's state at its head is not read"
	gapReviews       = "a pull request's reviews are not read"
	gapReviewHistory = "a pull request's review history is not read"
	gapCarry         = "an approval counts only through R2's carry across merges of the base, which needs Git answers this judge does not read"
	gapApprovalCheck = "a pull request's approval check is not read"
	gapChecks        = "a pull request's checks at its head are not read"
	gapQueuePlace    = "a pull request's queue place is not read at its head"
	gapAnswer        = "directional answer not given"
	gapAnswerError   = "the directional answer is an error"
	gapBase          = "the base commit is not read"
	gapQueueNotRead  = "the merge queue has no recorded read"
	gapQueueOlder    = "the recorded read of the merge queue is older than the repository's last complete read"
	gapQueueStale    = "the recorded read of the merge queue is older than 15 minutes"
	gapQueueMissing  = "a pull request found queued is missing from the recorded queue"
	gapReadTimes     = "the record holds no complete-read times of the repository, so R8's 15-minute bound cannot be placed"
	gapWatchStart    = "the repository has no complete read, and the moment the window began to watch it is not recorded"
	gapOldRank       = "the spec's rank finds a violation, and whether the evaluator's old rank explains it needs a fact not recorded: "
	gapEvents        = "event deliveries and reconcile passes are not recorded"
	gapSignals       = "labels, titles and branch names are not recorded"
	gapTailTrim      = "the run's queue already holds entries at its first moment and an observer applies no tail trim"
)

// scene is one RuleInput as the predicates read it, with what they derive from it kept once.
type scene struct {
	in     RuleInput
	report RuleReport
	// pulls is each pull request of the snapshot by number, the first where the snapshot repeats a
	// number; numbers are their numbers in order, and atHead the numbers at each head, in order.
	pulls   map[int]bridge.SnapshotPullRequest
	numbers []int
	atHead  map[string][]int
	// byHeadRef is the pull request heading each branch that one pull request alone heads, ambiguous
	// each branch that several head, and refsKnown whether every pull request's head branch is known.
	byHeadRef map[string]int
	ambiguous map[string]bool
	refsKnown bool
	// heads is each head of the evaluation with a pull request's verdict, merge groups left out, and
	// hasVerdict whether a pull request has a verdict.
	heads      []bridge.HeadVerdict
	hasVerdict map[int]bool
	// blocks is, for each issue, the issues it is an unfinished start prerequisite of (R19).
	blocks map[string][]string
	// pastGap is whether the snapshot's last complete read is more than readGap before Now, so the
	// evaluator's input gives way (R8): none of the window's holds or its cap applies then.
	pastGap bool
	ready   map[int]readiness
	alone   map[int]aloneFact
	// ranks is each pull request's ranks by its issue under each rule (issueRanks), and reach every
	// rank of the snapshot's pull requests under each rule (reachOf), each found once.
	ranks map[rankKey]rankFact
	reach map[RankBase]rankFact
}

func newScene(in RuleInput) *scene {
	s := &scene{
		in:         in,
		report:     RuleReport{Checked: map[string]int{}, Unjudged: map[Unjudged]int{}, Known: map[Cause][]RuleBreak{}},
		pulls:      make(map[int]bridge.SnapshotPullRequest, len(in.Snapshot.PullRequests)),
		atHead:     map[string][]int{},
		byHeadRef:  map[string]int{},
		ambiguous:  map[string]bool{},
		refsKnown:  true,
		hasVerdict: map[int]bool{},
		blocks:     map[string][]string{},
		ready:      map[int]readiness{},
		alone:      map[int]aloneFact{},
		ranks:      map[rankKey]rankFact{},
		reach:      map[RankBase]rankFact{},
	}
	for _, p := range in.Snapshot.PullRequests {
		if _, held := s.pulls[p.Number]; held {
			continue
		}
		s.pulls[p.Number] = p
		s.numbers = append(s.numbers, p.Number)
		s.atHead[p.Head] = append(s.atHead[p.Head], p.Number)
		_, seen := s.byHeadRef[p.HeadRef]
		switch {
		case p.HeadRef == "":
			s.refsKnown = false
		case seen:
			s.ambiguous[p.HeadRef] = true
		default:
			s.byHeadRef[p.HeadRef] = p.Number
		}
	}
	for ref := range s.ambiguous {
		delete(s.byHeadRef, ref)
	}
	slices.Sort(s.numbers)
	for _, numbers := range s.atHead {
		slices.Sort(numbers)
	}
	for _, h := range in.Evaluation.Heads {
		var members []bridge.PullRequestVerdict
		for _, v := range h.PullRequests {
			if v.Kind == bridge.MergeGroup {
				continue
			}
			members = append(members, v)
			s.hasVerdict[v.Number] = true
		}
		if len(members) > 0 {
			h.PullRequests = members
			s.heads = append(s.heads, h)
		}
	}
	for issue, prerequisites := range in.Record.BlockedBy {
		for _, prerequisite := range prerequisites {
			s.blocks[prerequisite] = append(s.blocks[prerequisite], issue)
		}
	}
	for issue, blocked := range s.blocks {
		slices.Sort(blocked)
		s.blocks[issue] = slices.Compact(blocked)
	}
	if in.Snapshot.ReadAt != nil {
		s.pastGap = in.Now.Sub(*in.Snapshot.ReadAt) > readGap
	}
	return s
}

// unrecorded names the facts of R5 and R9 the record does not hold: event deliveries and reconcile
// passes (R5: "Dispatch recomputes the verdicts that an event touches, as the event arrives ... A
// reconcile pass reads GitHub again at least every 5 minutes"), and labels, titles and branch names
// (R9: "No label, title or branch name lets a pull request pass"). No predicate of either can be
// evaluated, so each is a gap at every moment, never a pass.
func (s *scene) unrecorded() {
	s.unjudged("R5", "recomputedOnEachEvent", gapEvents)
	s.unjudged("R9", "noLabelTitleOrBranchPasses", gapSignals)
}

// check counts one evaluation of a predicate.
func (s *scene) check(rule, predicate string) {
	s.report.Checked[rule+" "+predicate]++
}

// unjudged counts one gap of a predicate.
func (s *scene) unjudged(rule, predicate, reason string) {
	s.report.Unjudged[Unjudged{Rule: rule, Predicate: predicate, Reason: reason}]++
}

// broke counts b's predicate evaluated, and b as a break.
func (s *scene) broke(b RuleBreak) {
	s.check(b.Rule, b.Predicate)
	s.report.Breaks = append(s.report.Breaks, b)
}

// explained counts b's predicate evaluated, and b as a known failure of cause.
func (s *scene) explained(cause Cause, b RuleBreak) {
	s.check(b.Rule, b.Predicate)
	s.report.Known[cause] = append(s.report.Known[cause], b)
}

// site is a break of predicate of rule by the verdict of pull at head, other the pull request it read.
func (s *scene) site(rule, predicate, head string, pull, other int, line string) RuleBreak {
	return RuleBreak{Rule: rule, Predicate: predicate, Repo: s.in.Snapshot.Repo, At: s.in.Now, Head: head, Pull: pull, Holder: other, Line: line}
}

// pastReadGap is whether predicate of rule is not evaluated because the evaluator's input is past R8's
// read gap, where "none of the window's holds applies, the cap of R26 included" (the model's
// holdChecked). Where the record holds no complete-read times, ReadAt does not say whether the window
// truly gave way, so the skip is a gap, never a silent pass.
func (s *scene) pastReadGap(rule, predicate string) bool {
	if !s.pastGap {
		return false
	}
	if !s.in.Record.ReadTimesRecorded {
		s.unjudged(rule, predicate, gapReadTimes)
	}
	return true
}

// conj is a Kleene conjunction of a predicate's terms that keeps the gap of its first open term.
type conj struct {
	t   tri
	gap string
}

// allOf is the conjunction of no terms: yes.
func allOf() conj { return conj{t: yes} }

// and adds a term, open with gap where t is maybe.
func (c *conj) and(t tri, gap string) {
	if t == maybe && c.gap == "" {
		c.gap = gap
	}
	c.t = c.t.and(t)
}

// result is the conjunction, with the gap only where it is open.
func (c conj) result() (tri, string) {
	if c.t != maybe {
		return c.t, ""
	}
	return maybe, c.gap
}

// rankedCheck evaluates a rank-based predicate under one rank rule: yes where the verdict is
// consistent with it, no where the verdict breaks it, and maybe, with the gap, where a fact is
// missing.
type rankedCheck func(r ranker) (tri, string)

// judgeRanked evaluates a rank-based predicate, whose answer depends on R1's and R19's effective
// rank, under the spec's rank (oneRank), and classifies a violation the way the model's Go replays
// do (model_replay_test.go's classify and rankCause, as ordinary code here). On a base with the one
// rank every violation is a break. Otherwise the evaluator's reconstructed rank is the spec's
// without the features the base lacks: where it breaks the predicate too, the violation is a break;
// where it makes the verdict consistent, the violation is a known failure, counted apart under its
// cause (causeOf); where it needs a fact the moment lacks, neither a break nor a known failure can be
// shown, and the violation is a gap.
func (s *scene) judgeRanked(b RuleBreak, evaluate rankedCheck) {
	spec, gap := evaluate(oneRank)
	switch spec {
	case maybe:
		s.unjudged(b.Rule, b.Predicate, gap)
		return
	case yes:
		s.check(b.Rule, b.Predicate)
		return
	}
	lacks := s.in.Base.Lacks()
	if len(lacks) == 0 {
		s.broke(b)
		return
	}
	old := ranker{base: s.in.Base}
	reconstructed, oldGap := evaluate(old)
	switch reconstructed {
	case no:
		s.broke(b)
	case maybe:
		s.unjudged(b.Rule, b.Predicate, gapOldRank+oldGap)
	default:
		s.explained(causeOf(lacks, evaluate, old), b)
	}
}

// causeOf is the known cause of a violation that the reconstructed rank old explains, as
// model_replay_test.go's rankCause finds it: walking from old toward the spec's rank, returning the
// lacking features one at a time in causeOrder, the first whose return breaks the predicate again.
// Two projects' issues of one priority tie only under a priority-first rank, so the walk keeps each
// feature's absence where the code's rank has it. The spec's rank, every feature returned, breaks the
// predicate, so where no earlier return does, the last feature is the cause.
func causeOf(lacks []Cause, evaluate rankedCheck, old ranker) Cause {
	r := old
	for _, c := range lacks[:len(lacks)-1] {
		r = r.with(c)
		if got, _ := evaluate(r); got != yes {
			return c
		}
	}
	return lacks[len(lacks)-1]
}

// tri is a three-valued answer: the moment's facts settle it yes or no, or leave it open (maybe).
// and, or and not are Kleene's: a settled answer wins where it decides alone.
type tri int8

const (
	maybe tri = iota
	yes
	no
)

func triOf(b bool) tri {
	if b {
		return yes
	}
	return no
}

func (t tri) not() tri {
	switch t {
	case yes:
		return no
	case no:
		return yes
	}
	return maybe
}

func (t tri) and(u tri) tri {
	switch {
	case t == no || u == no:
		return no
	case t == yes && u == yes:
		return yes
	}
	return maybe
}

func (t tri) or(u tri) tri {
	switch {
	case t == yes || u == yes:
		return yes
	case t == no && u == no:
		return no
	}
	return maybe
}

// firstGap is the first gap of gaps that is not "".
func firstGap(gaps ...string) string {
	for _, gap := range gaps {
		if gap != "" {
			return gap
		}
	}
	return ""
}

// short is a commit's first seven characters, as a line names it.
func short(sha string) string {
	return sha[:min(7, len(sha))]
}

// numbersOf is the numbers of the pull requests with a verdict at h, in its order.
func numbersOf(h bridge.HeadVerdict) []int {
	numbers := make([]int, 0, len(h.PullRequests))
	for _, v := range h.PullRequests {
		numbers = append(numbers, v.Number)
	}
	return numbers
}

// numbersOfKind is the numbers of the pull requests at h whose verdict is kind, in its order.
func numbersOfKind(h bridge.HeadVerdict, kind bridge.VerdictKind) []int {
	var numbers []int
	for _, v := range h.PullRequests {
		if v.Kind == kind {
			numbers = append(numbers, v.Number)
		}
	}
	return numbers
}

// namesPull is whether a text of texts names pull request n: "#n" not followed by another digit.
func namesPull(texts []string, n int) bool {
	mark := "#" + strconv.Itoa(n)
	for _, text := range texts {
		for rest := text; ; {
			i := strings.Index(rest, mark)
			if i < 0 {
				break
			}
			rest = rest[i+len(mark):]
			if rest == "" || rest[0] < '0' || rest[0] > '9' {
				return true
			}
		}
	}
	return false
}
