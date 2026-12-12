package sim

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Frozen fca92741 rank-decision constants, owned by the simulator so no live
// record.SlotRule, record.OrderLine or record.LineBeforeRank change moves a
// recorded release's policy (fca92741 record/admission_rank.go:17-20,99-102,135-158).
const (
	frozenHiddenRankTTL             = 60 * time.Second
	frozenRankSettingPriorityFirst  = "priority_first"
	frozenRankSettingBoardRankAlone = "board_rank_alone"
	frozenBandAll                   = "all"
	frozenBandNone                  = "none"
	frozenRankReasonNoRoute         = "Dispatch has no delivery-rank route: it runs a release before the reader release"
)

const (
	frozenReturnedIDZero uint8 = iota
	frozenReturnedIDOwed
	frozenReturnedIDUnknown
)

// candidateRecordedRule contains only predicates verified at all four immutable commits.
// It never reads record.MainRule or live daemon policy helpers. Native paths below are
// under packages/daemon/internal.
// Native citation abbreviations: A=0101acdf, B=9d1aabcf, C=4803fa09, D=fca92741.
//
// Their record.TreeSteps/JoinsByRegistration bodies are identical; blockers.waitsOf excludes
// person resumes, unopened own-root architects and carried queued roots at each commit.
// Their workflow childrenHolding/holdForChildren stop a started parent, acceptanceHeld holds
// its acceptance, merge_forward keeps its phase, and retroAtClose can owe a retro after close.
// 0101acdf already has classify.ConflictDefersForRound; all four report that choice
// while handling conflicts only at qualified reads and native phase entries.
// All four readmit methods call releaseTreeSlots on their own root's new generation.
func candidateRecordedRule(name string) slotRule {
	return slotRule{
		name:                     name,
		order:                    lineByPriorityFirst,
		keepsSlotIn:              beforeTheStepPhase(),
		bindsPastReview:          false,
		linkWaitGivesBack:        true,
		childrenWaitGivesBack:    true,
		rootWaitKeepsSlot:        true,
		childrenWaitStopsPhase:   true,
		criteriaJoinsGate:        true,
		openChildHoldsAcceptance: true,
		verifyingChildClosed:     false,
		conflict:                 conflictMergeForward,
		releaseAtReady:           false,
		startsNow:                true,
		retroAfterClose:          true,
		retroBesideMerge:         false,
		conflictDefersForRound:   true,
		conflictByBaseRules:      true,
		readmissionReleasesTree:  true,
	}
}

// candidateThirtyNineRule reads 0101acdfdd582af9e4ff787b145b7335effe893a:
// record/project.go PhaseKeepsSlot:1242-1250, Waiting:1753-1806,
// blockers/blockers.go waitsOf:361-381, record/children_first.go ChildOpen:254-268,
// admit/admit.go capLets:3094-3106. This build has neither step nor verifying nor
// per-run retro-beside-merge.
func candidateThirtyNineRule() slotRule {
	return candidateRecordedRule("legion-v26.39.2")
}

// candidateHundredEightRule reads 9d1aabcf25c5a5a043e67941ccbccdbbfd6d53fb:
// record/slot_rule.go MainRule:75-82 includes step, and record/children_first.go
// ChildOpen:254-277 excludes a child in verifying. No approval binding exists yet.
func candidateHundredEightRule() slotRule {
	r := candidateRecordedRule("legion-v26.108.2")
	r.keepsSlotIn = append(r.keepsSlotIn, phase.Step)
	r.verifyingChildClosed = true
	r.conflictTaskPlacement = true
	return r
}

// candidateHundredTwelveRule reads 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65:
// record/slot_rule.go MainRule:83-91 and KeepsSlotAt:138-147 bind past-review slots.
// record/run_retro.go RunRetro.RetroBesideMerge and workflow/line.go:61-67 retain
// each run's own line, including false on carried, legacy and no-plan runs.
func candidateHundredTwelveRule() slotRule {
	r := candidateRecordedRule("legion-v26.112.0")
	r.keepsSlotIn = append(r.keepsSlotIn, phase.Step, phase.Accepting, phase.Retro, phase.Merging)
	r.bindsPastReview = true
	r.verifyingChildClosed = true
	r.retroByRun = true
	r.acceptanceMergeByLastStep = true
	r.conflictTaskPlacement = true
	return r
}

// candidateHundredThirtyFourRule reads fca92741bccbcdcfc2028e90bc0b89a4b1fe72bf:
// record/slot_rule.go MainRule:82-90 and KeepsSlotAt:137-146 match 4803fa09. Its
// waiting line instead reads Dispatch's retained rank decision (blockers/blockers.go
// JudgeLine:484-509, admit/admit.go:3248-3255), with lineBeforeRankFrozen only for
// frozenRankReasonNoRoute; classify/decisions.go:1578-1602 also defers conflict
// requests while head checks are still running.
func candidateHundredThirtyFourRule() slotRule {
	r := candidateHundredTwelveRule()
	r.name = "legion-v26.134.1"
	r.order = ""
	r.dispatchRank = true
	r.conflictDefersRunningChecks = true
	return r
}

// scheduleRankReads schedules wakes at retained rank-state interval edges and
// hidden-input expiry deadlines for policies governed by Dispatch rank decisions.
func (r *run) scheduleRankReads() {
	if !r.shaped || !r.rule.dispatchRank {
		return
	}
	wakes := make(map[time.Time]PassKind)
	add := func(at time.Time, kind PassKind) {
		if at.After(r.w.From) {
			at = at.UTC()
			if wakes[at] != PassDeadline {
				wakes[at] = kind
			}
		}
	}
	for _, rr := range r.w.RankReads {
		add(rr.From, PassPriority)
		add(rr.To, PassPriority)
		if rr.Decision != nil && rr.Decision.HiddenInputs {
			add(rr.Decision.RequestedAt.Add(frozenHiddenRankTTL), PassDeadline)
		}
	}
	moments := make([]time.Time, 0, len(wakes))
	for at := range wakes {
		moments = append(moments, at)
	}
	slices.SortFunc(moments, time.Time.Compare)
	for _, at := range moments {
		r.schedule(event{at: at, kind: wakes[at]})
	}
}

// applyFrozenRank evaluates fca92741's retained Dispatch rank state at r.now
// (fca92741 blockers/blockers.go:484-509, admit/admit.go:3248-3255) using only
// simulator-owned frozen logic. Missing rank state when a line has candidates
// is an incomplete input rather than a fallback to priority-first.
func (r *run) applyFrozenRank(p *Pass) {
	line := r.frozenRankLine()
	if len(line) == 0 {
		p.Line = nil
		return
	}
	rr, found, ambiguous := rankReadAt(r.w.RankReads, r.now)
	if ambiguous {
		if r.incomplete == nil {
			r.incomplete = &window.UnreadableInput{
				Kind:    "rank-decision",
				Subject: r.w.Project,
				Reason:  "overlapping-rank-state",
				Detail:  "multiple retained Dispatch delivery rank states cover " + r.now.Format(time.RFC3339Nano),
			}
		}
		p.Line = nil
		return
	}
	if !found {
		if r.incomplete == nil {
			r.incomplete = &window.UnreadableInput{
				Kind:    "rank-decision",
				Subject: r.w.Project,
				Reason:  "missing-rank-state",
				Detail: "no retained Dispatch delivery rank state covers " + r.now.Format(time.RFC3339Nano) +
					": it falls before a build that writes the delivery-rank lines, or between a process's start and its first rank line",
			}
		}
		p.Line = nil
		return
	}
	if rr.Unread != "" {
		if rr.Unread == frozenRankReasonNoRoute {
			if !r.requireFrozenChildrenReturn(line) {
				p.Line = nil
				return
			}
			p.Line = eligibleFrozenRank(r.lineBeforeRankFrozen(line))
			return
		}
		// Any unread state other than explicit no-route holds promotion while
		// still letting releases run (fca92741 admit/admit.go:3248-3255).
		p.Line = nil
		return
	}
	if rr.Decision == nil {
		p.Line = nil
		return
	}
	d := rr.Decision
	if d.Project != r.w.Project {
		p.Line = nil
		return
	}
	if d.HiddenInputs && !r.now.Before(d.RequestedAt.Add(frozenHiddenRankTTL)) {
		p.Line = nil
		return
	}
	// fca92741 admit/admit.go:3118-3179 runs releaseSlots and releaseSlotsForWaits
	// before the final JudgeLine. CoversHolders (record/admission_rank.go:44-59)
	// checks the exact post-release holder key set; First and RankHolder.BelowFirst
	// are observational only for SlotsReading.BelowFirstWaiting (blockers/slots.go:78-127,
	// record/slots_reading.go:128-141) and do not gate admission promotion.
	keptHolding := make([]IssueState, 0, len(p.Holding))
	for _, h := range p.Holding {
		if !r.rule.givesBack(h) {
			keptHolding = append(keptHolding, h)
		}
	}
	if !coversHoldersFrozen(d.Holders, keptHolding) {
		p.Line = nil
		return
	}
	if !r.requireFrozenChildrenReturn(line) {
		p.Line = nil
		return
	}
	if !coversWaitingFrozen(d.Waiting, line) {
		p.Line = nil
		return
	}
	waiting := r.waitingBaseOrderFrozen(line)
	if waiting == nil {
		p.Line = nil
		return
	}
	if !coversReturnedFrozen(d.Returned, waiting) {
		p.Line = nil
		return
	}
	ordered, ok := orderLineFrozen(waiting, *d)
	if !ok {
		p.Line = nil
		return
	}
	p.Line = eligibleFrozenRank(ordered)
}

// frozenRankHolds identifies D's three line kinds that can carry Holds: answered
// roots, queued roots awaiting promotion and admitted first phases. Continuing
// holders start their owed work without entering Waiting (D project.go:1663-1812).
func (r *run) frozenRankHolds(iss *issueRun, root string) bool {
	return iss.standsAtAdmitted() || r.carriedRootQueued(iss) ||
		root == iss.key && iss.awaitingPersonResume()
}

// frozenRankIndependent is work released by an existing row or by a phase that
// needs none. Neither is a promotion through D's Waiting line.
func (r *run) frozenRankIndependent(iss *issueRun, state IssueState) bool {
	if iss.frozenChildrenReturn.fenced || iss.frozenChildrenReturn.stopped && iss.frozenChildrenReturn.at.IsZero() {
		return false
	}
	return (state.Slot || !r.rule.keepsSlotAt(state)) && !r.frozenRankHolds(iss, state.Root)
}

// frozenChildrenReturn scopes D's awaiting_children provenance to the simulated
// piece and the native entry's membership. A fence cannot become a wait-release
// mark through the simulator's shared forWait/givenAt fallback.
type frozenChildrenReturn struct {
	stage            *stage
	pieceGeneration  uint64
	nativeGeneration uint64
	tree             string
	membership       int
	stopped          bool
	fenced           bool
	at               time.Time
}

// frozenChildrenReturnAt follows D's StopForChildren/ReturnFromChildren: the stop
// writes no wait-release mark, and the return owes a start at that pass's instant
// (admit/admit.go:3100-3118, workflow/awaiting_children.go:842-848,919-924).
func (r *run) frozenChildrenReturnAt(iss *issueRun, waiting string) time.Time {
	back := &iss.frozenChildrenReturn
	if !back.stopped && !back.fenced && waiting != WaitChildren {
		return time.Time{}
	}
	stage := iss.current()
	if (back.stopped || back.fenced) &&
		(back.stage != stage || back.pieceGeneration != iss.gen || iss.running || iss.slot) {
		*back = frozenChildrenReturn{}
	}
	if !back.stopped && !back.fenced && waiting != WaitChildren || iss.running || iss.standsAtAdmitted() {
		return time.Time{}
	}
	tree := r.treeOf(iss)
	nativeGeneration := frozenStageGeneration(stage, r.now)
	membership := 0
	if stage != nil && stage.entry != nil {
		for _, moved := range stage.entry.Trees {
			if moved.At.After(r.now) {
				break
			}
			membership++
		}
	}
	if back.stopped && (back.nativeGeneration != nativeGeneration || back.tree != tree || back.membership != membership) {
		back.stopped, back.fenced, back.at = false, true, time.Time{}
	}
	if back.fenced {
		return time.Time{}
	}
	if r.treeStopped(tree) {
		return back.at
	}
	_, held := r.startedHold(iss, tree)
	if waiting == WaitChildren && held {
		*back = frozenChildrenReturn{
			stage: stage, pieceGeneration: iss.gen, nativeGeneration: nativeGeneration,
			tree: tree, membership: membership, stopped: true,
		}
	} else if back.stopped && back.at.IsZero() && !held &&
		(waiting == "" || waiting == WaitLink) && r.frozenRankRound == 0 {
		back.at = r.now
	}
	return back.at
}

// requireFrozenChildrenReturn is read only by an active retained decision or
// no-route ordering, never by an unread or expired rank hold.
func (r *run) requireFrozenChildrenReturn(line []IssueState) bool {
	for _, state := range line {
		iss := r.issues[state.Key]
		back := &iss.frozenChildrenReturn
		if !back.fenced {
			continue
		}
		if r.incomplete == nil {
			r.incomplete = &window.UnreadableInput{
				Kind: "rank-decision", Subject: iss.key,
				Reason: "missing-current-generation-return-provenance",
				Detail: fmt.Sprintf("Saved native generation %d tree %s expired. "+
					"At %s, the saved entry reads current native generation %d tree %s. "+
					"Current-generation admission/owed-start or awaiting_children return evidence is missing (time and ID provenance). "+
					"Shared wait-release fields cannot establish it.",
					back.nativeGeneration, back.tree, r.now.Format(time.RFC3339Nano),
					frozenStageGeneration(iss.current(), r.now), r.treeOf(iss)),
			}
		}
		return false
	}
	return true
}

// frozenRankLine reads D's Waiting after this pass's releases, independently of
// readLine's start candidates. Waits remain present for coverage and ordering;
// promotion skips them only after the retained decision has covered the line.
func (r *run) frozenRankLine() []IssueState {
	line := r.orderBuf[:0]
	for iss := range r.activeIssues() {
		due, working, carried := r.due(iss), iss.worksWithoutSlot(), r.carriedRootQueued(iss)
		candidate := due || working || carried
		// Active includes future stages. Read waits only for candidates and
		// existing rows or wait-release marks, not work that has yet to arrive.
		if !candidate && !iss.forWait && !iss.slot {
			continue
		}
		waiting, _ := r.heldOf(iss)
		returnedAt := r.frozenChildrenReturnAt(iss, waiting)
		// A queued tree cannot return an awaiting_children member, and
		// opening it cannot do so in a later promotion round of this pass.
		if iss.frozenChildrenReturn.stopped && returnedAt.IsZero() {
			continue
		}
		switch waiting {
		case "":
			if !candidate {
				continue
			}
		case WaitLink, WaitChildren:
		default:
			continue
		}
		state := r.keptState(iss, waiting)
		fenced := iss.frozenChildrenReturn.fenced
		switch {
		case fenced:
			// The fence expired this issue's entry time, ID and simulated phase:
			// native adoption re-enters a todo member at admitted, where the line
			// offers its first phase, or parks it at done (workflow/adopt.go:343-352,
			// engine.go:1227-1232). So no old phase, expired mark or shared wait
			// field decides its line entry.
		case waiting == "":
			if r.frozenRankIndependent(iss, state) {
				continue
			}
		default:
			queued := waiting == WaitLink && (carried ||
				due && !iss.started && state.Root == iss.key && iss.standsAtAdmitted())
			if !queued {
				releasedWait := iss.started && r.rule.keepsSlotAt(state) &&
					(!state.Slot && (iss.forWait || waiting == WaitLink && due) ||
						state.Slot && r.rule.givesBack(state))
				if !releasedWait {
					continue
				}
			}
		}
		// A started parent's children stop its phase at awaiting_children,
		// which needs no slot. Only an admitted root keeps a wait-release mark.
		// After a fence, open children still hold a member of another tree,
		// admitted or parked (D project.go:1907-1927). A fenced own root can
		// queue as a root, which reads no child wait (project.go:1736-1773), and
		// the saved inputs do not establish whether it does, so it is not excluded.
		if waiting == WaitChildren && (state.Root != iss.key || !fenced && !iss.standsAtAdmitted()) {
			continue
		}
		if !r.requireStageAnchor(iss) || !r.requireTreeState(state.Root) || state.TreeStopped {
			continue
		}
		if fenced {
			// Keep only the unresolved issue's identity, not an inferred native
			// part, wait or time. An active rank read must request its provenance.
			line = append(line, IssueState{Key: iss.key})
			continue
		}
		if state.Slot && r.rule.givesBack(state) {
			state.Slot, state.Due = false, r.now
		} else if !returnedAt.IsZero() {
			state.Due = returnedAt
		} else if iss.forWait {
			state.Due = iss.givenAt
		}
		line = append(line, state)
	}
	r.orderBuf = line
	return line
}

// eligibleFrozenRank applies the promotion loop's decided wait skip after coverage
// and ordering. SlotWaiters excludes these keys from Waiting, not from Returned.
func eligibleFrozenRank(line []IssueState) []IssueState {
	return slices.DeleteFunc(line, func(s IssueState) bool { return s.Waiting })
}

func rankReadAt(reads []window.RankRead, at time.Time) (found *window.RankRead, ok, ambiguous bool) {
	for i := range reads {
		rr := &reads[i]
		if standing(rr.From, rr.To, at) {
			if ok {
				return nil, false, true
			}
			found, ok = rr, true
		}
	}
	return found, ok, false
}

// returnedIDFrozen distinguishes Waiting's zero-ID entries from owed-start rows.
// The latter have positive native IDs whose values are not retained. A root's first
// worker phase is identifiable only while it is pending at the retained gate opening;
// do not assign zero to an admitted-boundary entry whose provenance is unestablished.
func (r *run) returnedIDFrozen(state IssueState) uint8 {
	iss := r.issues[state.Key]
	if iss == nil {
		return frozenReturnedIDUnknown
	}
	if !iss.frozenChildrenReturn.at.IsZero() {
		return frozenReturnedIDOwed
	}
	if !iss.slot && iss.forWait || iss.slot && (state.WaitKind == WaitLink || state.WaitKind == WaitChildren) && r.rule.givesBack(state) {
		return frozenReturnedIDZero
	}
	if state.Root == state.Key && !iss.running {
		// Waiting's answered-root timed entry also has no ID (project.go:1663-1670).
		if iss.awaitingPersonResume() {
			return frozenReturnedIDZero
		}
		if iss.standsAtAdmitted() {
			gate := r.gateStateOf(state.Key)
			if gate.open && !gate.unmapped && state.Due.Equal(gate.since) {
				return frozenReturnedIDZero
			}
			return frozenReturnedIDUnknown
		}
	}
	return frozenReturnedIDOwed
}

// waitingBaseOrderFrozen ports D's Waiting order (record/project.go:1825-1839):
// returned time, native entry ID, key, then starting keys. Zero IDs precede owed
// starts. Two tied owed starts need their absent row IDs; an unestablished ID kind
// likewise cannot decide a tie. Refuse only when a current decision or no-route
// fallback actually reads this order.
func (r *run) waitingBaseOrderFrozen(line []IssueState) []IssueState {
	if len(line) < 2 {
		return line
	}
	positions, ids := make([]int, len(line)), make([]uint8, len(line))
	for i := range line {
		positions[i] = i
		if line[i].Returned {
			ids[i] = r.returnedIDFrozen(line[i])
		}
	}
	slices.SortFunc(positions, func(i, j int) int {
		a, b := &line[i], &line[j]
		if a.Returned != b.Returned {
			if a.Returned {
				return -1
			}
			return 1
		}
		if a.Returned {
			return cmp.Or(a.Due.Compare(b.Due), cmp.Compare(ids[i], ids[j]), strings.Compare(a.Key, b.Key))
		}
		return strings.Compare(a.Key, b.Key)
	})
	for first := 0; first < len(positions) && line[positions[first]].Returned; {
		at := line[positions[first]].Due
		end, owed, unknown := first, 0, false
		for end < len(positions) && line[positions[end]].Returned && line[positions[end]].Due.Equal(at) {
			switch ids[positions[end]] {
			case frozenReturnedIDOwed:
				owed++
			case frozenReturnedIDUnknown:
				unknown = true
			}
			end++
		}
		if owed > 1 || unknown && end-first > 1 {
			keys := make([]string, end-first)
			for i := first; i < end; i++ {
				keys[i-first] = line[positions[i]].Key
			}
			if r.incomplete == nil {
				r.incomplete = &window.UnreadableInput{Kind: "rank-decision", Subject: r.w.Project,
					Reason: "unknown-returned-tie-order",
					Detail: fmt.Sprintf("native returned order at %s needs missing owed-start row IDs or first-phase ID provenance for %s",
						at.Format(time.RFC3339Nano), strings.Join(keys, ", "))}
			}
			return nil
		}
		first = end
	}
	for i := range line {
		if positions[i] == i {
			continue
		}
		saved := line[i]
		for at := i; ; {
			next := positions[at]
			positions[at] = at
			if next == i {
				line[at] = saved
				break
			}
			line[at] = line[next]
			at = next
		}
	}
	return line
}

// lineBeforeRankFrozen is the simulator-owned frozen port of fca92741's
// record/line_before_rank.go:22-62, used ONLY when RankRead.Unread equals
// frozenRankReasonNoRoute.
func (r *run) lineBeforeRankFrozen(line []IssueState) []IssueState {
	ordered := r.waitingBaseOrderFrozen(line)
	if ordered == nil {
		return nil
	}
	// Native fallback reorders only the starting suffix by board rank; returned
	// work keeps Waiting's time/ID/key order before the stable band sort.
	if first := slices.IndexFunc(ordered, func(s IssueState) bool { return !s.Returned }); first >= 0 {
		recordedOrder(ordered[first:])
	}
	positions, bandOf := make([]int, len(ordered)), make([]int, len(ordered))
	for i := range ordered {
		positions[i] = i
		p := ordered[i].Priority
		if p == "" {
			if root := r.issues[ordered[i].Root]; root != nil {
				p = priorityOf(root.in, root.factsAt(r.now))
			}
		}
		bandOf[i] = band(p)
	}
	slices.SortStableFunc(positions, func(i, j int) int { return cmp.Compare(bandOf[i], bandOf[j]) })
	for i := range ordered {
		if positions[i] == i {
			continue
		}
		saved := ordered[i]
		for at := i; ; {
			next := positions[at]
			positions[at] = at
			if next == i {
				ordered[at] = saved
				break
			}
			ordered[at] = ordered[next]
			at = next
		}
	}
	return ordered
}

// coversHoldersFrozen ports fca92741 record/admission_rank.go:44-59.
func coversHoldersFrozen(holders []window.RankHolder, holding []IssueState) bool {
	if len(holders) != len(holding) {
		return false
	}
	remaining := make(map[string]struct{}, len(holding))
	for _, h := range holding {
		remaining[h.Key] = struct{}{}
	}
	for _, h := range holders {
		if _, exists := remaining[h.Issue]; !exists {
			return false
		}
		delete(remaining, h.Issue)
	}
	return true
}

// coversWaitingFrozen ports fca92741 blockers/slots.go:140-154 +
// record/admission_rank.go:63-65.
func coversWaitingFrozen(want []string, line []IssueState) bool {
	var waiting []string
	for _, entry := range line {
		if entry.Waiting || entry.Slot {
			continue
		}
		waiting = append(waiting, entry.Key)
	}
	slices.Sort(waiting)
	return slices.Equal(want, waiting)
}

// coversReturnedFrozen ports fca92741 record/admission_rank.go:69-81.
func coversReturnedFrozen(want []string, line []IssueState) bool {
	next := 0
	for _, entry := range line {
		if !entry.Returned {
			continue
		}
		if next == len(want) || want[next] != entry.Key {
			return false
		}
		next++
	}
	return next == len(want)
}

// orderLineFrozen ports fca92741 record/admission_rank.go:206-282:
// valid bands for priority_first or board_rank_alone covering exact keys in their
// parts; returned entries preserve their waiting order within their assigned band
// and starting entries take Dispatch's order.
func orderLineFrozen(line []IssueState, decision window.RankDecision) ([]IssueState, bool) {
	labels := [...]string{"P0", "P1", "P2", "P3", frozenBandNone}
	switch decision.Setting {
	case frozenRankSettingPriorityFirst:
	case frozenRankSettingBoardRankAlone:
		if len(decision.Bands) > 1 || len(decision.Bands) == 1 && decision.Bands[0].Band != frozenBandAll {
			return nil, false
		}
	default:
		return nil, false
	}

	remaining := make(map[string]int, len(line))
	for i, entry := range line {
		if _, exists := remaining[entry.Key]; exists {
			return nil, false
		}
		remaining[entry.Key] = i
	}
	placed := make([]IssueState, len(line))
	returnedBand := make([]int, len(line))
	var cursors [len(labels)]int
	var offset, nextLabel int
	for b, rb := range decision.Bands {
		if decision.Setting == frozenRankSettingPriorityFirst {
			for nextLabel < len(labels) && labels[nextLabel] != rb.Band {
				nextLabel++
			}
			if nextLabel == len(labels) {
				return nil, false
			}
			nextLabel++
		}
		cursors[b] = offset
		for _, key := range rb.Returned {
			i, found := remaining[key]
			if !found || !line[i].Returned {
				return nil, false
			}
			delete(remaining, key)
			returnedBand[i] = b
		}
		offset += len(rb.Returned)
		for _, key := range rb.Starting {
			i, found := remaining[key]
			if !found || line[i].Returned {
				return nil, false
			}
			delete(remaining, key)
			placed[offset] = line[i]
			offset++
		}
	}
	if len(remaining) != 0 {
		return nil, false
	}
	for i, entry := range line {
		if entry.Returned {
			b := returnedBand[i]
			placed[cursors[b]] = entry
			cursors[b]++
		}
	}
	return placed, true
}

// shapePerRunRetro handles work shaping when either the recorded rule or the run's
// rule follows per-run persisted retro-beside-merge state (4803fa09/fca92741).
// Absence of a per-run fact leaves cross-rule reshaping incomplete rather than
// inventing a release-wide true constant.
func (r *run) shapePerRunRetro(iss *issueRun, st *stage, recorded slotRule) {
	if recorded.retroByRun && r.rule.retroByRun {
		return
	}
	if !slices.ContainsFunc(st.pieces, func(p piece) bool { return p.phase == phase.Retro }) {
		return
	}
	beside, found, conflict := runRetroLineFor(iss.in.Timeline.RetroLines, st.entry, st.recBase)
	if conflict != "" {
		if r.incomplete == nil {
			r.incomplete = &window.UnreadableInput{
				Kind:    "retro-line",
				Subject: iss.key,
				Reason:  "conflicting-run-retro-line",
				Detail:  conflict,
			}
		}
		return
	}
	if !found {
		gen := uint64(0)
		if st.entry != nil {
			gen = st.entry.GenerationAt(st.recBase)
		}
		if r.incomplete == nil {
			r.incomplete = &window.UnreadableInput{
				Kind:    "retro-line",
				Subject: iss.key,
				Reason:  "missing-run-retro-line",
				Detail:  fmt.Sprintf("missing persisted retroBesideMerge state for %s run %d; carried, legacy and no-plan runs may remain false", iss.key, gen),
			}
		}
		return
	}
	if recorded.retroByRun {
		if beside != r.rule.retroBesideMerge {
			moveRetro(st, r.rule.retroBesideMerge)
		}
		return
	}
	if recorded.retroBesideMerge != beside {
		moveRetro(st, beside)
	}
}

func runRetroLineFor(lines []window.RunRetroLine, entry *window.Entry, at time.Time) (beside, found bool, conflict string) {
	if entry == nil {
		return false, false, ""
	}
	gen := entry.GenerationAt(at)
	if gen == 0 {
		return false, false, ""
	}
	for _, rl := range lines {
		if rl.Generation != gen {
			continue
		}
		if found && rl.BesideMerge != beside {
			return false, false, fmt.Sprintf("conflicting retroBesideMerge observations for run %d", gen)
		}
		beside, found = rl.BesideMerge, true
	}
	return beside, found, ""
}

// frozenConflictNeedsMerge ports the ordered native predicate at A
// classify/decisions.go:1544-1563, B:1564-1583, C:1568-1587 and D:1578-1600.
// Confirmation and the mergeForward guards are separate callers' predicates.
func (r *run) frozenConflictNeedsMerge(facts *window.ConflictRead, in phase.Phase, head string) (bool, string) {
	physical := in
	if in == phase.Held {
		var reason string
		in, reason = r.frozenStandsAt(in, facts.HeldFrom, facts.HeldForChildren)
		if reason != "" {
			return false, reason
		}
		if in == phase.Held {
			return false, ""
		}
	}
	if in == phase.Merging {
		return true, ""
	}
	if physical == phase.Reviewing {
		reviewer := facts.Reviewer
		reviewed := reviewer != nil && facts.State.PullState == "open" && facts.State.ConflictHead == head &&
			reviewer.HandoffRecord != "" && reviewer.HandoffCommit == head && reviewer.Decision == ""
		if reviewed {
			if facts.HeadChecks == nil {
				return false, "missing the technical-review read's head-check rollup"
			}
			if *facts.HeadChecks != "concluded" {
				return false, ""
			}
			if facts.Rules == nil || facts.Rules.Unread != "" {
				return true, ""
			}
			if len(facts.Rules.Required) > 0 && facts.Results == nil {
				return false, "missing the technical-review head's complete check/status context set"
			}
			for _, required := range facts.Rules.Required {
				if !slices.Contains(*facts.Results, required) {
					return true, ""
				}
			}
			return false, ""
		}
	}
	if in == phase.Testing || in == phase.Reviewing || in == phase.Retro {
		return false, ""
	}
	if next, reason := r.frozenMergeComesNext(in, facts.State.TaskLine); next || reason != "" {
		return false, reason
	}
	if facts.Rules == nil || facts.Rules.Unread != "" || facts.Rules.Strict {
		return true, ""
	}
	if len(facts.Rules.Required) > 0 && facts.Green == nil {
		return false, "missing the head's complete green check/status context set"
	}
	for _, required := range facts.Rules.Required {
		if slices.Contains(*facts.Green, required) {
			continue
		}
		if r.rule.conflictDefersRunningChecks {
			if facts.HeadChecks == nil {
				return false, "missing the native read's head-check rollup; absent history is not HeadChecksUnread"
			}
			switch *facts.HeadChecks {
			case "running":
				return false, ""
			case "", "concluded":
			default:
				return false, "unread retained head-check rollup value " + *facts.HeadChecks
			}
		}
		return true, ""
	}
	return false, ""
}

func frozenLineSteps(line []string, byLastStep bool) []string {
	end := len(line)
	if byLastStep {
		// C/D LineSteps removes at most one trailing merge, then one retro.
		if end > 0 && line[end-1] == string(phase.Merging) {
			end--
		}
		if end > 0 && line[end-1] == string(phase.Retro) {
			end--
		}
		return line[:end]
	}
	// B LineSteps strips a trailing [retro, merging] pair.
	if end >= 2 && line[end-2] == string(phase.Retro) && line[end-1] == string(phase.Merging) {
		end -= 2
	}
	return line[:end]
}

func (r *run) frozenMergeComesNext(in phase.Phase, line []string) (bool, string) {
	if in == phase.Retro || in == phase.Merging {
		return true, ""
	}
	if in != phase.Accepting {
		return false, ""
	}
	if line == nil {
		return false, "missing the task line that decides whether merge follows acceptance"
	}
	if r.rule.acceptanceMergeByLastStep {
		steps := frozenLineSteps(line, true)
		return len(steps) > 0 && steps[len(steps)-1] == string(phase.Accepting), ""
	}
	at := slices.Index(line, string(phase.Accepting))
	return at >= 0 && at+1 < len(line) && line[at+1] == string(phase.Retro), ""
}

// frozenConflictState retains identity and native mutations, not a future work
// request. Every action still needs independently qualified current PR/task facts.
type frozenConflictState struct {
	stage      *stage
	generation uint64
	task       string
	head       string
	at         time.Time // Recorded application coordinate of this cached snapshot.
	// A qualified snapshot owns its stamp, including zero after a head move or reopen.
	stateReadAt time.Time
	clean       bool // A freshness-only marker can still retain an owed native ask.
	known       bool
	state       window.ConflictState
}

func (r *run) frozenConflictInput(iss *issueRun, kind, detail string) {
	if r.incomplete == nil {
		r.incomplete = &window.UnreadableInput{Kind: kind, Subject: iss.key,
			Reason: "missing-conflict-input", Detail: detail}
	}
}

func frozenConflictScope(iss *issueRun, task string, state *window.ConflictState, at time.Time) string {
	if state == nil {
		return "missing native current PR, confirmation and ask state"
	}
	stage := iss.current()
	generation := frozenStageGeneration(stage, at)
	if state.Issue != iss.key || state.Generation == 0 || generation == 0 || generation != state.Generation {
		return "native conflict state does not identify this issue run"
	}
	if state.Task != task {
		return "native conflict state does not identify this task"
	}
	if state.CurrentHead == "" || state.Base == "" {
		return "missing the native current PR head or base branch name"
	}
	switch state.PullState {
	case "open", "closed", "merged":
		return ""
	default:
		return "missing the native current PR open/closed/merged state"
	}
}

func frozenStageGeneration(stage *stage, at time.Time) uint64 {
	if stage == nil || stage.entry == nil {
		return 0
	}
	return stage.entry.GenerationAt(at)
}

func (iss *issueRun) rememberFrozenConflict(key raw.PullKey, task, head string, state *window.ConflictState, at time.Time) frozenConflictState {
	stage := iss.current()
	held := frozenConflictState{stage: stage, generation: frozenStageGeneration(stage, at), task: task, head: head, at: at}
	if state != nil {
		held.known, held.state = true, *state
		held.task, held.head = state.Task, state.CurrentHead
		held.stateReadAt = state.StateReadAt
	}
	if iss.frozenConflicts == nil {
		iss.frozenConflicts = make(map[raw.PullKey]frozenConflictState)
	}
	iss.frozenConflicts[key] = held
	return held
}

func (r *run) frozenStandsAt(in phase.Phase, heldFrom string, heldForChildren bool) (phase.Phase, string) {
	if in != phase.Held {
		return in, ""
	}
	if heldForChildren && r.rule.retroByRun {
		return phase.Retro, ""
	}
	if heldFrom == "" {
		return "", "missing the held issue's native from phase"
	}
	return phase.Phase(heldFrom), ""
}

// frozenConflictReadWork follows native review.go's confirmation before asking
// ConflictNeedsMerge. A single dirty/CONFLICTING answer never proves confirmation.
func (r *run) frozenConflictReadWork(iss *issueRun, read *window.MergeStateRead, decision ConflictDecision, ending bool, back *sendBackRead) bool {
	key := raw.PullKey{Repo: decision.Repo, Number: decision.PullRequest}
	// Native review.go:273-283 drops every stale outcome before changing the PR
	// or its work. Do not replace the cached state with this read while checking it.
	if read.RecordedHead != "" && read.RecordedHead != decision.Head {
		return false
	}
	facts := read.Conflict
	inputAt := cmp.Or(read.ReadAt, read.At)
	reason := ""
	if facts == nil {
		reason = "no independently retained native conflict inputs at " + read.At.Format(time.RFC3339Nano)
	} else if facts.Evidence == "" || facts.HeadSHA != decision.Head || facts.BaseSHA != decision.Base ||
		facts.HeadSHA == "" || facts.BaseSHA == "" || !facts.ReadAt.Equal(inputAt) {
		reason = "retained conflict inputs do not identify this head, base and native read"
	} else {
		reason = frozenConflictScope(iss, read.Task, facts.State, read.At)
	}
	stage := iss.current()
	gen := frozenStageGeneration(stage, read.At)
	prior, cached := iss.frozenConflicts[key]
	cached = cached && gen != 0 && prior.stage == stage && prior.generation == gen &&
		prior.task == read.Task && prior.head == decision.Head
	if reason != "" && cached {
		if pull := r.pullOf(key.Repo, key.Number); pull != nil {
			for _, head := range pull.Heads {
				if head.At.After(prior.at) && !head.At.After(read.At) && head.SHA != prior.head {
					cached = false
					break
				}
			}
		}
	}
	if reason == "" {
		if facts.State.CurrentHead != decision.Head ||
			!read.ReadAt.IsZero() && read.ReadAt.Before(facts.State.StateReadAt) {
			return false
		}
	} else if read.RecordedHead == "" {
		head := ""
		if pull := r.pullOf(key.Repo, key.Number); pull != nil {
			head = pull.HeadAt(read.At)
		}
		if head == "" && cached {
			head = prior.head
		}
		if head != "" && head != decision.Head {
			return false
		}
	}
	if reason != "" && cached && !read.ReadAt.IsZero() && read.ReadAt.Before(prior.stateReadAt) {
		// The window retains head moves, but no PR reopen timeline. A reopen at
		// this same head would clear the stamp and accept this otherwise old read.
		// Only a qualified native StateReadAt can distinguish the two outcomes.
		r.frozenConflictInput(iss, "conflict-read", "missing native read-state lifetime: a same-head PR reopen could have cleared the cached read stamp")
		return false
	}
	// An unstamped native fact bypasses the time guard and confirms at the
	// engine's clock, but neither erases nor advances the last real read stamp.
	readAt := cmp.Or(read.ReadAt, r.now)
	r.forgetFrozenHeads(iss, read.At)
	var held frozenConflictState
	switch {
	case reason == "":
		held = iss.rememberFrozenConflict(key, read.Task, decision.Head, facts.State, read.At)
	case cached && prior.head == decision.Head:
		held = prior
	default:
		held = iss.rememberFrozenConflict(key, read.Task, decision.Head, nil, read.At)
	}
	held.at = read.At
	if !read.ReadAt.IsZero() {
		held.stateReadAt = read.ReadAt
	}
	held.clean = !decision.Conflict
	if held.clean {
		held.state.ConflictHead, held.state.First = "", nil
		iss.frozenConflicts[key] = held
		return r.dropConflictLoop(iss, back)
	}
	iss.frozenConflicts[key] = held
	if reason != "" {
		// These branches cannot ask even when the missing confirmation was true.
		if back != nil || decision.Phase == phase.Testing || decision.Phase == phase.Retro {
			return false
		}
		r.frozenConflictInput(iss, "conflict-read", reason)
		return false
	}
	state := &held.state
	if state.PullState != "open" {
		held.clean = true
		iss.frozenConflicts[key] = held
		return false
	}
	confirmed := state.ConflictHead == state.CurrentHead
	if !confirmed {
		first := state.First
		if first != nil && first.Head == state.CurrentHead && first.Base == cmp.Or(read.Base, state.Base) {
			confirmed = !first.At.IsZero() && readAt.Sub(first.At) >= time.Minute
		} else {
			state.First = &window.ConflictFirstRead{Head: state.CurrentHead, Base: cmp.Or(read.Base, state.Base), At: readAt}
		}
		if confirmed {
			state.ConflictHead, state.First = state.CurrentHead, nil
		}
	}
	iss.frozenConflicts[key] = held
	if !confirmed || back != nil {
		return false
	}
	qualified := *facts
	qualified.State = state
	act, reason := r.frozenConflictNeedsMerge(&qualified, decision.Phase, decision.Head)
	if reason != "" {
		r.frozenConflictInput(iss, "conflict-read", reason)
		return false
	}
	if !act {
		return false
	}
	stands, reason := r.frozenStandsAt(decision.Phase, facts.HeldFrom, facts.HeldForChildren)
	if reason != "" {
		r.frozenConflictInput(iss, "conflict-read", reason)
		return false
	}
	allowed, reason := r.frozenMergeForwardAllowed(state, stands)
	if reason != "" {
		r.frozenConflictInput(iss, "conflict-read", reason)
		return false
	}
	if !allowed {
		return false
	}
	moved := r.addConflictLoop(iss, ending, true)
	if moved {
		held.state.Ask = frozenNewAsk(state, stands, read.At)
		iss.frozenConflicts[key] = held
	}
	return moved
}

func frozenOpenAsk(state *window.ConflictState) bool {
	return state.PullState == "open" && state.Ask != nil && state.Ask.Head == state.CurrentHead && state.Ask.Landed == ""
}

func frozenAskOwed(ask *window.ConflictAsk, in phase.Phase) bool {
	switch {
	case ask.Withdrawn:
		return false
	case ask.Role == "merger":
		return in == phase.Merging
	case ask.Phase == string(phase.Implementing):
		return in == phase.Implementing
	}
	return true
}

func frozenNewAsk(state *window.ConflictState, in phase.Phase, at time.Time) *window.ConflictAsk {
	role := "implementer"
	if in == phase.Merging {
		role = "merger"
	}
	return &window.ConflictAsk{Head: state.CurrentHead, Base: state.Base, Role: role, Phase: string(in), AskedAt: at}
}

// frozenMergeForwardAllowed ports the guards before the native ask: A phase
// standing; B/C/D actual task-place rank; and the independent PR/ask/linger fences.
func (r *run) frozenMergeForwardAllowed(state *window.ConflictState, in phase.Phase) (bool, string) {
	if state.PullState != "open" {
		return false, ""
	}
	if state.TaskLine == nil {
		return false, "missing the current task line for native MergeForwardStands"
	}
	implementer := slices.Index(state.TaskLine, string(phase.Implementing))
	if implementer < 0 {
		return false, ""
	}
	if r.rule.conflictTaskPlacement {
		if state.Place == nil {
			return false, "missing the current task placement for native MergeForwardStands"
		}
		steps := frozenLineSteps(state.TaskLine, r.rule.acceptanceMergeByLastStep)
		switch state.Place.Kind {
		case "step":
			if state.Place.Position < 1 || state.Place.Position > len(steps) ||
				steps[state.Place.Position-1] != string(in) {
				return false, "task placement does not identify the phase that entered or read"
			}
			if state.Place.Position <= implementer {
				return false, ""
			}
		case "retro":
			if state.Place.Position != 0 || in != phase.Retro {
				return false, "retro task placement does not identify this phase"
			}
		case "merge":
			if state.Place.Position != 0 || in != phase.Merging {
				return false, "merge task placement does not identify this phase"
			}
		case "":
			return false, ""
		default:
			return false, "unread current task placement kind " + state.Place.Kind
		}
	} else {
		implementer, here := -1, -1
		for at, p := range state.TaskLine {
			switch p {
			case string(phase.Implementing):
				implementer = at
			case string(in):
				here = at
			}
		}
		if !(in == phase.Implementing && implementer >= 0 || implementer >= 0 && here > implementer) {
			return false, ""
		}
	}
	if frozenOpenAsk(state) && frozenAskOwed(state.Ask, in) {
		return false, ""
	}
	if state.Lingers == nil {
		return false, "missing native TreeLingers state at the merge-forward act"
	}
	return !*state.Lingers, ""
}

// readFrozenEntries preserves the native move as its own fact. It is not the
// preceding worker's end or a synthetic merge-state read.
func (r *run) readFrozenEntries() {
	if !r.shaped || !r.rule.conflictByBaseRules {
		return
	}
	for _, key := range r.keys {
		iss := r.issues[key]
		for at := range iss.in.Timeline.Moves {
			move := &iss.in.Timeline.Moves[at]
			if move.At.Before(r.w.From) || move.To == string(phase.Done) || len(iss.stages) == 0 {
				continue
			}
			stage := markStage(iss, move.At)
			stage.marks = append(stage.marks, mark{rec: move.At, phaseEntry: move})
		}
	}
}

func (r *run) forgetFrozenHeads(iss *issueRun, at time.Time) {
	stage := iss.current()
	gen := frozenStageGeneration(stage, at)
	for key, held := range iss.frozenConflicts {
		if held.stage != stage || gen != 0 && held.generation != gen {
			delete(iss.frozenConflicts, key)
			continue
		}
		if pull := r.pullOf(key.Repo, key.Number); pull != nil {
			if head := pull.HeadAt(at); head != "" && head != held.head {
				delete(iss.frozenConflicts, key)
			}
		}
	}
}

// A nil task matches held state of every task: at an aggregate worker boundary, which retains no
// task identity, and at a move whose line names no task. It answers only whether an entry is
// needed, so a caller refuses on it and never selects or changes a state by it.
func (iss *issueRun) needsFrozenEntry(in phase.Phase, at time.Time, task *string) bool {
	stage := iss.current()
	gen := frozenStageGeneration(stage, at)
	for _, held := range iss.frozenConflicts {
		if held.stage != stage || gen != 0 && held.generation != gen || task != nil && held.task != *task ||
			held.clean && (!held.known || !frozenOpenAsk(&held.state)) {
			continue
		}
		if in == phase.Merging || in == phase.Held || !held.known || frozenOpenAsk(&held.state) {
			return true
		}
	}
	return false
}

// requireFrozenEntry does not act on a worker boundary. It refuses only when
// work crossed an action-bearing phase without retaining its actual native entry.
func (r *run) requireFrozenEntry(iss *issueRun, current piece) {
	if !r.shaped || !r.rule.conflictByBaseRules || !current.spans() || iss.ran != 0 ||
		current.phase == phase.Implementing || current.phase == phase.Testing || current.phase == phase.Reviewing ||
		current.phase == phase.Retro || iss.piece == 0 {
		return
	}
	stage := iss.current()
	previous := stage.pieces[iss.piece-1]
	r.forgetFrozenHeads(iss, current.recStart)
	if previous.phase == current.phase || !iss.needsFrozenEntry(current.phase, current.recStart, nil) {
		return
	}
	for _, fact := range stage.marks {
		if fact.phaseEntry != nil && fact.phaseEntry.To == string(current.phase) &&
			!fact.rec.Before(previous.recEnd) && !fact.rec.After(current.recStart) {
			return
		}
	}
	r.frozenConflictInput(iss, "conflict-entry", "missing actual native phase-entry time and current PR/task prerequisites")
}

// frozenPhaseEntry follows mergeForwardOnEntry (A:127-166, B:131-171,
// C:133-173, D:145-187), not a scheduled round-end rework.
func (r *run) frozenPhaseEntry(iss *issueRun, move *window.PhaseMove) bool {
	r.forgetFrozenHeads(iss, move.At)
	in := phase.Phase(move.To)
	entry := move.ConflictEntry
	if entry != nil && entry.NoPullRequest {
		// The daemon reads only the entered task's pull request at an entry (PullRequestOfTask) and
		// returns where it has none (D:145-150), whatever another task's state holds; only a missing
		// or unpaired entry leaves that unestablished.
		if entry.Evidence == "" || !entry.At.Equal(move.At) || entry.Phase != move.To ||
			entry.Repo != "" || entry.PullRequest != 0 || entry.State != nil {
			r.frozenConflictInput(iss, "conflict-entry", "retained no-pull-request entry does not identify this native move")
		}
		return false
	}
	if entry == nil {
		// The daemon acts at an entry only on the entered task's pull request (PullRequestOfTask), so
		// a held state stands for the move's task only where both name the same task, or neither
		// names one, as in a run with no plan rows. Where exactly one of them names a task, the two
		// are not established as one: a move whose line names no task, as a plan of one task's line
		// names none, or a state that no rule line named. Such a state is never selected or changed
		// from the move; it only refuses the move where the entry could act on it.
		unestablished := func(held frozenConflictState) bool { return (held.task == "") != (move.Task == "") }
		if in == phase.Implementing {
			// Without a retained PR identity, only an unambiguous PR of this exact
			// task/run can stand for PullRequestOfTask (native merge_forward.go:147).
			var selected raw.PullKey
			found := false
			for key, held := range iss.frozenConflicts {
				if unestablished(held) && (!held.known || held.state.Ask != nil) {
					r.frozenConflictInput(iss, "conflict-entry", "missing the task of this implementing entry, which a tracked PR of an unestablished task could be")
					return false
				}
				if held.task != move.Task {
					continue
				}
				if found {
					r.frozenConflictInput(iss, "conflict-entry", "missing the current PR identity for this task's implementing entry")
					return false
				}
				selected, found = key, true
			}
			if found {
				if frozenStageGeneration(iss.current(), move.At) == 0 {
					r.frozenConflictInput(iss, "conflict-entry", "missing the issue generation at this task's implementing entry")
					return false
				}
				held := iss.frozenConflicts[selected]
				held.state.Ask = nil
				iss.frozenConflicts[selected] = held
			}
			return false
		}
		// A move that names no task needs an entry where a state of any task needs one; a move that
		// names one, where its own task's state or a state of no established task does.
		task, unnamed := &move.Task, ""
		if move.Task == "" {
			task = nil
		}
		if in != phase.Testing && in != phase.Reviewing && in != phase.Retro && (iss.needsFrozenEntry(in, move.At, task) ||
			move.Task != "" && iss.needsFrozenEntry(in, move.At, &unnamed)) {
			r.frozenConflictInput(iss, "conflict-entry", "missing independently qualified current PR/task state at native entry")
		}
		return false
	}
	if entry.Evidence == "" || !entry.At.Equal(move.At) || entry.Phase != move.To ||
		entry.Repo == "" || entry.PullRequest <= 0 {
		r.frozenConflictInput(iss, "conflict-entry", "retained conflict entry does not identify this native move and PR")
		return false
	}
	if reason := frozenConflictScope(iss, move.Task, entry.State, move.At); reason != "" {
		r.frozenConflictInput(iss, "conflict-entry", reason)
		return false
	}
	key := raw.PullKey{Repo: entry.Repo, Number: entry.PullRequest}
	held := iss.rememberFrozenConflict(key, move.Task, entry.State.CurrentHead, entry.State, move.At)
	state := &held.state
	if in == phase.Implementing {
		state.Ask = nil
		iss.frozenConflicts[key] = held
		return false
	}
	stands, reason := r.frozenStandsAt(in, entry.HeldFrom, entry.HeldForChildren)
	if reason != "" {
		r.frozenConflictInput(iss, "conflict-entry", reason)
		return false
	}
	if stands == phase.Testing || stands == phase.Reviewing {
		r.withdrawFrozenAsk(iss, key, &held, stands, true)
		return false
	}
	open := frozenOpenAsk(state)
	if open && frozenAskOwed(state.Ask, stands) {
		return false // Native re-tell/hold, not another merge-forward work request.
	}
	moved := false
	if state.ConflictHead != "" && state.ConflictHead == state.CurrentHead && (open || stands == phase.Merging) {
		needs := stands == phase.Merging
		if !needs {
			next, reason := r.frozenMergeComesNext(stands, state.TaskLine)
			if reason != "" {
				r.frozenConflictInput(iss, "conflict-entry", reason)
				return false
			}
			needs = !next
		}
		if needs {
			allowed, reason := r.frozenMergeForwardAllowed(state, stands)
			if reason != "" {
				r.frozenConflictInput(iss, "conflict-entry", reason)
				return false
			}
			if allowed {
				moved = r.placeFrozenEntryLoop(iss, in)
				if moved {
					state.Ask = frozenNewAsk(state, stands, move.At)
					iss.frozenConflicts[key] = held
				}
			}
		}
	}
	r.withdrawFrozenAsk(iss, key, &held, stands, false)
	return moved
}

// withdrawFrozenAsk ports workflow/merge_forward.go withdrawUnowed (D:222-240).
func (r *run) withdrawFrozenAsk(iss *issueRun, key raw.PullKey, held *frozenConflictState, stands phase.Phase, deferring bool) {
	state := &held.state
	if !frozenOpenAsk(state) || state.Ask.Role == "merger" || state.Ask.Withdrawn ||
		!deferring && frozenAskOwed(state.Ask, stands) {
		return
	}
	if state.Lingers == nil {
		r.frozenConflictInput(iss, "conflict-entry", "missing native TreeLingers state for ask withdrawal")
		return
	}
	if !*state.Lingers {
		asked := *state.Ask
		asked.Withdrawn = true
		state.Ask = &asked
		iss.frozenConflicts[key] = *held
	}
}

// placeFrozenEntryLoop acts in the entered phase, including an entry before its
// first worker starts. A gap entry must not put rework in the preceding phase.
func (r *run) placeFrozenEntryLoop(iss *issueRun, in phase.Phase) bool {
	stage := iss.current()
	if stage == nil || iss.piece >= len(stage.pieces) {
		r.frozenConflictInput(iss, "conflict-entry", "native merge-forward entry has no corresponding current work")
		return false
	}
	current := stage.pieces[iss.piece]
	if current.phase != in {
		r.frozenConflictInput(iss, "conflict-entry", "native entry does not identify the current task's work phase")
		return false
	}
	if iss.running {
		return r.addConflictLoop(iss, false, true)
	}
	if len(r.loops) == 0 && (r.ownLoops || r.lengths == nil) {
		return false
	}
	loop := r.drawLoop(in, in)
	r.drew[DrawnConflictLoop]++
	due := time.Duration(0)
	if iss.started {
		due = r.now.Sub(iss.base)
	}
	added := make([]piece, 0, loop.Turns())
	for _, length := range loop.Rework {
		added = append(added, loopPiece(in, current.recEnd, time.Duration(length), due))
		due += time.Duration(length)
	}
	returned := current
	returned.recStart, returned.length, returned.due = current.recEnd, time.Duration(loop.Return), due
	returned.turns, returned.unknownTurn = nil, nil
	added = append(added, returned)
	stage.pieces = slices.Replace(stage.pieces, iss.piece, iss.piece+1, added...)
	iss.ran, iss.left = 0, added[0].length
	r.nextPiece(iss)
	return true
}
