package raw

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// childrenWaitEnds judges the same states as the recorded releases' ChildrenFirstCandidates
// and ChildOpen. Started parents wait only in the explicitly recorded awaiting_children visit.
// A renewed notice proves a wait, not a phase movement.
func (b *traceBuilder) childrenWaitEnds(iss *issueTrace) {
	candidates := b.childrenOf(iss.key)
	var notices []window.Wait
	for _, w := range iss.waits {
		if w.Kind == window.WaitChildren {
			notices = append(notices, w)
		}
	}
	if len(candidates) == 0 && len(notices) == 0 {
		return
	}
	iss.waits = slices.DeleteFunc(iss.waits, func(w window.Wait) bool { return w.Kind == window.WaitChildren })
	moments := []time.Time{b.t.start}
	add := func(at time.Time) {
		if !at.IsZero() && !at.Before(b.t.start) {
			moments = append(moments, at)
		}
	}
	trees := map[string]bool{}
	addVisits := func(in *issueTrace) {
		for _, v := range in.visits {
			add(v.enter)
			add(v.exit)
		}
	}
	addVisits(iss)
	for _, ev := range iss.dispatch {
		if ev.Issue != nil {
			add(ev.At)
		}
	}
	for _, entry := range iss.entries {
		trees[entry.Tree] = true
		add(entry.At)
		for _, changed := range entry.Trees {
			trees[changed.Tree] = true
			add(changed.At)
		}
	}
	for tree := range trees {
		if root := b.t.issues[tree]; root != nil {
			addVisits(root)
			for _, ev := range root.dispatch {
				if ev.Issue != nil {
					add(ev.At)
				}
			}
			for _, leave := range root.leaves {
				add(leave.At)
			}
			for _, g := range root.gates {
				add(g.At)
			}
			for _, l := range root.lingers {
				add(l.At)
				add(l.Closed)
			}
			for _, entry := range root.entries {
				add(entry.At)
			}
		}
	}
	for _, key := range candidates {
		child := b.t.issues[key]
		addVisits(child)
		for _, leave := range child.leaves {
			add(leave.At)
		}
		for _, ev := range child.dispatch {
			if ev.Issue != nil {
				add(ev.At)
			}
		}
	}
	for _, notice := range notices {
		add(notice.Start)
	}
	slices.SortFunc(moments, time.Time.Compare)
	moments = slices.CompactFunc(moments, time.Time.Equal)
	var waiting *window.Wait
	var visitWaiting *visit
	for _, at := range moments {
		v := iss.visitAt(at)
		admitted := v != nil && v.phase == PhaseAdmitted
		awaiting := v != nil && v.phase == PhaseAwaitingChildren
		root := b.t.issues[treeOf(iss, at)]
		live := root != nil && root.visitAt(at) != nil && !root.leftAt(at)
		if shown := b.dispatchStateAt(iss, at); shown != nil && OutOfWorkflow(shown.Status) {
			live = false
		}
		var proof time.Time
		told := false
		if v != nil {
			for _, notice := range notices {
				if standsAt(v.enter, v.exit, notice.Start) && !notice.Start.After(at) {
					proof = maxTime(proof, notice.Start)
					told = told || notice.Start.Equal(at) && notice.Told
				}
			}
		}
		gate := awaiting || root != nil && b.childrenGateOpen(root, at, proof)
		open := b.childrenAt(iss.key, candidates, at)
		// A notice still proves a wait when none of the supplied child histories names its child.
		hasChild := len(open) > 0 || len(candidates) == 0 && !proof.IsZero()
		if waiting != nil {
			end := ""
			switch {
			case !hasChild:
				end = window.EndedByChildDone
				for _, key := range waiting.On {
					if st := b.dispatchStateAt(b.t.issues[key], at); st != nil && st.Parent != iss.key {
						end = window.EndedByChildMovedOut
					}
				}
			case !gate && v == visitWaiting:
				end = window.EndedByGateClosed
			case v != visitWaiting:
				end = window.EndedByMovedOn
				if visitWaiting.left {
					end = window.EndedByLeftWorkflow
				}
			case !live:
				end = window.EndedByLeftWorkflow
			}
			if end != "" {
				waiting.End, waiting.EndedBy = at, end
				iss.waits = append(iss.waits, *waiting)
				waiting = nil
			}
		}
		if waiting == nil && (admitted || awaiting) && live && gate && hasChild {
			waiting = &window.Wait{Kind: window.WaitChildren, Start: at, On: open, Told: told}
			visitWaiting = v
		} else if waiting != nil && told {
			waiting.Told = true
		}
	}
	if waiting != nil {
		iss.waits = append(iss.waits, *waiting)
	}
}

// leftAt follows sim.leftByRecord (sim.exitBetween): daemon leaves, done moves and lingers
// are authoritative. With none, a Dispatch exit reversed by active work in the same generation
// is no exit, and returning to todo alone waits for readmission. Nothing at the entry's own
// instant is an exit or a reversal, and the next entry fences the reading.
func (iss *issueTrace) leftAt(at time.Time) bool {
	entry := iss.entryAt(at)
	if entry == nil {
		return false
	}
	var until time.Time
	for _, next := range iss.entries {
		if next.At.After(at) {
			until = next.At
			break
		}
	}
	var exit time.Time
	first := func(moment time.Time) {
		if moment.After(entry.At) && (until.IsZero() || moment.Before(until)) && (exit.IsZero() || moment.Before(exit)) {
			exit = moment
		}
	}
	for _, leave := range iss.leaves {
		first(leave.At)
	}
	for _, linger := range iss.lingers {
		first(linger.At)
	}
	for _, v := range iss.visits {
		if v.out != nil && v.out.to == PhaseDone {
			first(v.out.at)
		}
	}
	if exit.IsZero() {
		for _, ev := range iss.dispatch {
			if ev.Issue == nil || !ev.At.After(entry.At) || !until.IsZero() && !ev.At.Before(until) {
				continue
			}
			if OutOfWorkflow(ev.Issue.Status) {
				first(ev.At)
			} else if ev.Issue.Status != "todo" {
				exit = time.Time{}
			}
		}
	}
	return !exit.IsZero() && !exit.After(at)
}

// childrenGateOpen reads the generation's registered steps. A notice proves the aggregate gate
// open at its own moment, even when its registration is outside the supplied history: from there
// the gate is the aggregate's, which each later open or close line moves, until a registration
// gives the steps their rows again. Verdicts never create a row. Open/close lines take precedence
// over verdicts where the log holds them.
func (b *traceBuilder) childrenGateOpen(root *issueTrace, at, proof time.Time) bool {
	var since time.Time
	if entry := root.entryAt(at); entry != nil {
		since = entry.At
	}
	steps := b.t.requiredGateSteps()
	type row struct {
		artifact         string
		version          int
		registered, open bool
	}
	var held [4]row
	rows := held[:0]
	for range steps {
		rows = append(rows, row{})
	}
	proven := !proof.IsZero() && !proof.Before(since)
	// aggregated says the notice's proof stands for the gate, and aggregateOpen whether the open
	// and close lines since have left that gate open.
	aggregated, aggregateOpen := false, false
	for _, g := range root.gates {
		if g.At.After(at) {
			break
		}
		if g.At.Before(since) {
			continue
		}
		if proven && g.At.After(proof) {
			for i := range rows {
				rows[i].open = true
			}
			aggregated, aggregateOpen = true, true
			proven = false
		}
		switch g.Kind {
		case "registered":
			if i := slices.Index(steps, registeredStep(g)); i >= 0 {
				rows[i] = row{g.Artifact, g.Version, true, g.Open}
				aggregated = false
			}
		case "opened", "closed":
			for i := range rows {
				if rows[i].registered && rows[i].artifact == g.Artifact {
					rows[i].open = g.Kind == "opened"
					rows[i].version = g.Version
				}
			}
			if aggregated {
				aggregateOpen = g.Kind == "opened"
			}
		case "approved", "changes_requested":
			if !b.t.gateLines {
				for i := range rows {
					if rows[i].registered && rows[i].artifact == g.Artifact && g.Version >= rows[i].version {
						rows[i].open = g.Kind == "approved"
						rows[i].version = g.Version
					}
				}
			}
		}
	}
	if proven {
		return true
	}
	if aggregated {
		return aggregateOpen
	}
	for _, row := range rows {
		if !row.registered || !row.open {
			return false
		}
	}
	return true
}
