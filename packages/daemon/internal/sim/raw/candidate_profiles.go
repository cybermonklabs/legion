package raw

import (
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// These values read immutable source, not record.MainRule. Paths in these comments are under
// packages/daemon/internal at the full commit in historicalReleases.
//
// 0101acdf: phase/phase.go:16-48; workflow/table.go:99-100; workflow/engine.go arrive:3208 and
// record/record.go Issue.CarriesRun:4125. A plan may start in any working phase, not just planning.
// 9d1aabcf, 4803fa09 and fca92741 add step and verifying (phase/phase.go:16-59).
// Their arrive marks the same start (:3912, :4035, :4251); verifying is post-merge work's
// standing, not a new first step. Neither awaiting_children nor held alone proves a start.
var (
	candidateWorkingPhases = []Phase{PhasePlanning, PhaseImplementing, PhaseTesting, PhaseReviewing,
		PhaseAccepting, PhaseRetro, PhaseMerging}
	candidatePhases = []Phase{PhaseAdmitted, PhaseAwaitingPerson, PhaseAwaitingChildren, PhasePlanning,
		PhaseImplementing, PhaseTesting, PhaseReviewing, PhaseAccepting, PhaseRetro, PhaseMerging, PhaseDone, PhaseHeld}
	candidateStepPhases = append(slices.Clone(candidatePhases), PhaseStep, "verifying")
	candidateStepStarts = append(slices.Clone(candidateWorkingPhases), PhaseStep, "verifying")
	candidateStepOpens  = append(slices.Clone(candidateWorkingPhases), PhaseStep)

	// 0101acdf record/project.go PhaseKeepsSlot:1242-1250; blockers/blockers.go waitsOf:361-381.
	// Unlike main, this build has no step phase.
	candidateEarlySlots = ruleSpec{keptPhases: []Phase{PhaseAdmitted, PhaseAwaitingPerson, PhasePlanning,
		PhaseImplementing, PhaseTesting, PhaseReviewing, PhaseHeld}, linkWaitGivesBack: true,
		childrenWaitGivesBack: true, rootWaitKeepsSlot: true}
	// 9d1aabcf record/slot_rule.go MainRule:75-82; blockers/blockers.go waitsOf:366-389.
	candidateStepSlots = ruleSpec{keptPhases: []Phase{PhaseAdmitted, PhaseAwaitingPerson, PhasePlanning,
		PhaseImplementing, PhaseTesting, PhaseReviewing, PhaseStep, PhaseHeld}, linkWaitGivesBack: true,
		childrenWaitGivesBack: true, rootWaitKeepsSlot: true}
	// 4803fa09 record/slot_rule.go MainRule:83-91, KeepsSlotAt:138-147; fca92741
	// MainRule:82-90, KeepsSlotAt:137-146. These predicates have equal bodies at both builds.
	// The phase list is eligibility, not proof of the persisted approval binding.
	candidateBoundSlots = ruleSpec{keptPhases: []Phase{PhaseAdmitted, PhaseAwaitingPerson, PhasePlanning,
		PhaseImplementing, PhaseTesting, PhaseReviewing, PhaseStep, PhaseAccepting, PhaseRetro, PhaseMerging,
		PhaseHeld}, bindsPastReview: true, linkWaitGivesBack: true, childrenWaitGivesBack: true,
		rootWaitKeepsSlot: true}
)

// candidateObservation numbers an issue only where every writer's source makes the field its
// own-run number. 9d1aabcf/4803fa09/fca92741 record/record.go GenerationOf and claim/tree.go
// StartGeneration distinguish an architect's tree-run start from an ordinary issue-run row.
// Their admit/architect_stall.go:293-295 also names TreeRun, unlike 0101acdf's own Generation.
// Claim launch counters never enter this path.
func (b *traceBuilder) candidateObservation(iss *issueTrace, l NativeRunObservation) {
	if l.Msg == "workflow: the retro beside the merge opened" && l.Run != 0 {
		// openRetroOn (4803fa09 workflow/retro.go:260-265, fca92741 :274-279) names that
		// issue/run, not whatever later run is current.
		iss.retroLines = append(iss.retroLines, window.RunRetroLine{At: l.Time, Generation: l.Run,
			BesideMerge: true, Evidence: "native: " + l.Msg})
		return
	}
	if l.Msg == "workflow: the next change of an issue starts" {
		b.nextChange(iss, l)
		return
	}
	if l.Generation == 0 {
		return
	}
	qualified := l.Msg == "outbox supervise row serves an earlier generation; finished without acting" ||
		l.Msg == "admission: the controller was told a root's architect has stalled"
	if !qualified {
		b.numberRun(iss, l.Generation, l.Time)
		return
	}
	builds, _, reason := b.history.inForceAt(l.Time, b.history.nativeAt(l.Time))
	if reason != "" {
		b.unreadReentry(iss, l.Time, "native generation unread: "+reason)
		return
	}
	answer := func(build buildInForce) (own bool, why string) {
		if !build.rule.treeRunNumbers {
			return true, ""
		}
		if l.Msg == "admission: the controller was told a root's architect has stalled" {
			return false, ""
		}
		if l.Op == "" || l.Role == "" {
			return false, "missing supervise op or role for " + build.name
		}
		if l.Op == "start" && l.Role == "architect" {
			tree, errReason := b.storedTree(iss, l.Time, nil)
			if errReason != "" {
				return false, errReason
			}
			return tree != iss.key, ""
		}
		return true, ""
	}
	own, why := answer(builds[0])
	if why != "" {
		b.unreadReentry(iss, l.Time, "native generation unread: "+why)
		return
	}
	for _, build := range builds[1:] {
		other, otherWhy := answer(build)
		if otherWhy != "" {
			b.unreadReentry(iss, l.Time, "native generation unread: "+otherWhy)
			return
		}
		if other != own {
			b.unreadReentry(iss, l.Time, "candidate builds disagree on whether "+l.Msg+" names the issue's own generation: "+inForceNames(builds))
			return
		}
	}
	b.history.agree(iss.key, l.Time, "whether "+l.Msg+" names the issue's own generation", distinctBuilds(builds))
	if !own {
		// The field is still retained on the observation. It proves no own-run number;
		// reconcileIssueRuns reports an unanchored own run if no independent anchor exists.
		return
	}
	b.numberRun(iss, l.Generation, l.Time)
}

// nextChange applies the committed StartNextChange transition, not a Dispatch readmission.
// The native line proves the new issue generation, admitted phase, todo status and tree.
// It proves no tree-generation change and no worker start.
func (b *traceBuilder) nextChange(iss *issueTrace, l NativeRunObservation) {
	builds, _, reason := b.history.inForceAt(l.Time, b.history.nativeAt(l.Time))
	if reason == "" {
		for _, build := range builds {
			if !build.rule.nextChanges {
				reason = "build " + build.name + " has no source-proven next-change transition"
				break
			}
		}
	}
	if reason == "" && (l.NextGeneration == 0 || l.Tree == "") {
		reason = "missing next-change issue generation or tree"
	}
	if reason != "" {
		b.unreadReentry(iss, l.Time, reason)
		return
	}
	delete(b.awaitingLeave, iss.key)
	delete(b.reentering, iss.key)
	b.openRun(iss, l.Time, l.Tree, window.EntryNativeNextChange, 0)
	b.numberRun(iss, l.NextGeneration, l.Time)
	iss.noteTree(l.Tree, l.Time)
	b.history.agree(iss.key, l.Time, "whether StartNextChange opens the named issue generation at admitted", distinctBuilds(builds))
	b.history.answerStopped(l.Time)
}

// matchedNextChangeWrite consumes only an event independently identified by the native
// matcher. fca92741 workflow/next_change_write.go:67-99 matches UUID and write sequence;
// B and C have no such contract. A match remains proof after phase, leave or new-run
// progress. Its absence takes the ordinary status path, never an actor shortcut.
func (b *traceBuilder) matchedNextChangeWrite(iss *issueTrace, ev DispatchEvent) bool {
	if b.history == nil || ev.Issue.Status != "todo" || ev.Issue.WriteID == "" || !daemonWrote(ev.Actor, iss.key) {
		return false
	}
	for _, proof := range b.history.ownWrites[iss.key] {
		if proof.Write != ev.Issue.WriteID || proof.WriteSeq != ev.Seq {
			continue
		}
		builds, _, reason := b.history.inForceAt(proof.Time, b.history.nativeAt(proof.Time))
		if reason != "" {
			b.unreadReentry(iss, ev.At, "next-change write identity unread: "+reason)
			return false
		}
		for _, build := range builds {
			if !build.rule.markedNextChange {
				b.unreadReentry(iss, ev.At, "build "+build.name+" has no source-proven marked next-change matcher")
				return false
			}
		}
		return true
	}
	return false
}

// taskEmitterUnread is why a multi-task phase line cannot be read at its instant, "" where it
// can: a build in force whose engine writes no task with the issue's own aggregate phase
// (historicalRule.taskPhases), or a line that names no aggregate issuePhase. A build that
// writes the pair always writes both fields (workflow.Engine.arrive's textNamesTask branch).
func (b *traceBuilder) taskEmitterUnread(l PhaseChanged) string {
	builds, _, reason := b.history.inForceAt(l.Time, b.history.nativeAt(l.Time))
	if reason != "" {
		return reason
	}
	for _, build := range builds {
		if !build.rule.taskPhases {
			return "build " + build.name + " has no source-proven task/aggregate phase emitter"
		}
	}
	if l.IssuePhase == "" {
		return "missing aggregate issuePhase on task " + l.Task
	}
	return ""
}

// aggregateMove keeps a multi-task line's own transition in taskMoves and answers the line as
// the issue's physical move: out of the phase the issue's visit stands in, into the aggregate
// issuePhase the line names (9d1aabcf/4803fa09/fca92741 and HEAD workflow.Engine.arrive, over
// record's issuePhaseOfTasks). It answers false where the line moves a task alone and leaves
// the issue where it stood, which is no move of the issue and no merger's ready mark.
func (b *traceBuilder) aggregateMove(iss *issueTrace, l PhaseChanged) (PhaseChanged, bool) {
	if l.Task == "" {
		return l, true
	}
	iss.taskMoves = append(iss.taskMoves, taskMoveOf(l))
	if reason := b.taskEmitterUnread(l); reason != "" {
		b.unreadReentry(iss, l.Time, reason)
		return l, false
	}
	if proves, _ := b.history.provesStartAt(l.Time, l.From, l.To); proves {
		iss.taskWork = append(iss.taskWork, l.Time)
	}
	v := iss.openVisit()
	if v == nil {
		b.unreadReentry(iss, l.Time, "missing the issue's standing phase before task "+l.Task+" moved")
		return l, false
	}
	l.From, l.To = v.phase, l.IssuePhase
	if foldPhase(l.From) == foldPhase(l.To) {
		// The task moved and the issue stayed where it stood: its membership is still observed.
		iss.observePhase(l)
		return l, false
	}
	return l, true
}

// taskMoveOf keeps the original task transition in each carry and in-reach path.
func taskMoveOf(l PhaseChanged) window.TaskPhaseMove {
	return window.TaskPhaseMove{At: l.Time, Task: l.Task, From: string(l.From), To: string(l.To),
		IssuePhase: string(l.IssuePhase), Trigger: string(l.Trigger)}
}

// candidateSlotFact is the runtime fact a source-supported slot predicate still needs. The
// raw inputs have no persisted SlotBinding, plan edits or stopped-task record. A phase name
// cannot supply those facts (4803fa09/fca92741 record/slot_rule.go KeepsSlotAt).
func (r *slotReading) candidateSlotFact(at time.Time, p Phase, rule ruleSpec) string {
	if rule.bindsPastReview && (p == PhaseAccepting || p == PhaseRetro || p == PhaseMerging) {
		return fmt.Sprintf("missing live approval binding and held-before-retro state at %s in %s", at.Format(time.RFC3339Nano), p)
	}
	return ""
}

// candidateWaitFact applies waitsOf's exclusions before an issue wait releases a slot. A person
// wait is explicit; an admitted architect or carried queued root needs the saved gate and
// promotion history. Merely learning this release's code supplies neither runtime fact.
func (r *slotReading) candidateWaitFact(at time.Time, w window.Wait, rule ruleSpec) (excluded bool, reason string) {
	if w.Kind != window.WaitLink && w.Kind != window.WaitChildren {
		return false, ""
	}
	v := r.iss.visitAt(at)
	if v == nil {
		return false, ""
	}
	if rule.bindsPastReview && (v.phase == PhaseAccepting || v.phase == PhaseRetro || v.phase == PhaseMerging) {
		return true, ""
	}
	if !rule.rootWaitKeepsSlot || treeOf(r.iss, at) != r.iss.key {
		return false, ""
	}
	if v.phase == PhaseAwaitingPerson {
		return true, ""
	}
	if v.phase == PhaseAdmitted {
		return false, "missing whether this admitted root is an unopened architect or a carried queued root"
	}
	if slices.ContainsFunc(r.iss.handovers, func(h window.RootHandover) bool {
		return !h.At.After(at) && (h.RunningBy.IsZero() || h.RunningBy.After(at))
	}) {
		return false, "missing whether this handed-over root is still a queued root exempt from wait release"
	}
	return false, ""
}

// frozenTreeLive evaluates the retained parts of A/B/C/D's treeLive, not an open
// visit standing in for lifecycle authority and cleanup. Native witnesses:
// record/project.go treeLive at A:1929, B:2101, C:2100, D:2050; QueuedRoot and
// ran at A:1852/1886, B:2024/2058, C:2023/2057, D:1973/2007; all lifecycles'
// OpenUnderWorkflow requires workflow authority with no cleanup reservation.
func (b *traceBuilder) frozenTreeLive(tree string, at time.Time) (live, known bool) {
	root := b.t.issues[tree]
	if root == nil {
		return false, false
	}
	entry := root.entryAt(at)
	if entry == nil {
		return false, false
	}
	for _, mark := range b.history.uncertain[tree] {
		if !mark.Before(entry.At) && !mark.After(at) {
			return false, false
		}
	}
	for _, linger := range root.lingers {
		// Expiry does not clear LingerUntil; only a new run does.
		if !linger.At.Before(entry.At) && !linger.At.After(at) {
			return false, true
		}
	}
	v := root.visitAt(at)
	if v != nil && v.phase == PhaseAwaitingPerson && entry.TreeAt(at) == tree &&
		slices.ContainsFunc(root.waits, func(w window.Wait) bool {
			return w.Kind == window.WaitPerson && standsAt(w.Start, w.End, at)
		}) {
		return true, true
	}
	// WaitsForSlot proves QueuedRoot, including label, todo, gate, former-tree
	// and MembersOwed/lifecycle distinctions. Keep that proof only while this
	// run's same admitted/labelled todo stands and no gate could change ran.
	if v != nil && v.phase == PhaseAdmitted && entry.TreeAt(at) == tree {
		state := latestDispatchStateAt(root, at)
		if state != nil && !state.LabelsMissing && state.Status == "todo" && hasLegionLabel(state.Labels) {
			for _, queued := range root.queued {
				if !queued.Before(entry.At) && !queued.After(at) &&
					b.firstGateRan(root, queued, at.Add(time.Nanosecond)).IsZero() {
					return true, true
				}
			}
		}
	}
	// A working phase, gate registration, slot row or done leave supplies no
	// current lifecycle authority/cleanup state. A retro may keep its workflow
	// lifecycle open after done, so absence of a visit does not prove false.
	return false, false
}

func latestDispatchStateAt(iss *issueTrace, at time.Time) *DispatchIssueState {
	var state *DispatchIssueState
	for _, ev := range iss.dispatch {
		if ev.Issue != nil && !ev.At.After(at) {
			state = ev.Issue
		}
	}
	return state
}
