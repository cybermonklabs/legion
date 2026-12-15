package sessions

import (
	"cmp"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func byIssue(x, y Issue) int { return cmp.Compare(x.Key, y.Key) }

// issueOrNew is the index of issue key, added with no facts where the core has none.
func (st *stepping) issueOrNew(key string) int {
	if i, ok := st.issueAt(key); ok {
		return i
	}
	st.s.Issues = put(st.s.Issues, Issue{Key: key}, byIssue)
	i, _ := st.issueAt(key)
	return i
}

func (st *stepping) issueFacts(ev IssueFacts) {
	i := st.issueOrNew(ev.Issue)
	is := &st.s.Issues[i]
	is.Rank, is.Owners, is.Pod = ev.Rank, listed(ev.Owners), ev.Pod
	switch {
	case is.Status != Backlog && ev.Status == Backlog:
		is.Epoch++
		op := &is.Op
		switch {
		case op.Kind == OpNone && st.parkable(*is):
			is.Op = Op{Kind: OpPark, Phase: PhaseDraining, Epoch: is.Epoch, Admission: is.Admission, DrainBy: st.s.Now + st.l.DrainBound}
		case op.Phase == PhaseRestoring || op.Phase == PhaseDropping:
			if op.Then == OpPark && op.Admission != 0 {
				// The park to come keeps the allocation it holds, counted until its work is safe; the
				// allocation of a run admitted since is given back.
				if is.Admission != 0 && is.Admission != op.Admission {
					st.emit(Effect{Kind: EffectReturnSlot, ReturnSlot: Admitted{Issue: is.Key, Admission: is.Admission}})
				}
			} else {
				op.Then, op.Admission = OpPark, is.Admission
			}
		case op.Kind == OpReplace:
			op.Kind, op.Admission = OpPark, is.Admission
		case op.Back:
			// The park goes on with the allocation of the admission that set Back, to give back at its
			// release; an allocation that admission replaced is given back now.
			if op.Admission != 0 && op.Admission != is.Admission {
				st.emit(Effect{Kind: EffectReturnSlot, ReturnSlot: Admitted{Issue: is.Key, Admission: op.Admission}})
			}
			op.Admission, op.Back = is.Admission, false
		}
		is.Admission = 0
	case is.Status == Backlog && ev.Status == Workflow:
		is.Epoch++
	}
	prev := is.Status
	is.Status = ev.Status
	ofIssue := func(a Agent) bool { return a.Issue == ev.Issue }
	switch {
	case prev != Backlog && ev.Status == Backlog:
		st.mootWaits(ofIssue, core.Backlog)
	case prev == Backlog && ev.Status == Workflow:
		st.reopenWaits(ofIssue)
	case prev != Closed && ev.Status == Closed:
		st.endWaitsAtClose(ofIssue)
	}
}

// parkable says a park of issue would have something to do: an allocation to give back, a pod to
// save and release, or an agent whose work to save. An issue first seen in backlog, as each one is
// at a daemon's first boot, has none, and its park would only send saves and releases of nothing.
func (st *stepping) parkable(issue Issue) bool {
	return issue.Admission != 0 || issue.Pod != "" ||
		st.agentsOf(issue.Key, func(a Agent) bool { return live(a.Proc) || a.Proc == ProcStopping })
}

// admitted records the admission of issue's run. An admission of an issue outside the workflow came
// after the issue left it, or for an issue the core has no facts of: it is given back.
func (st *stepping) admitted(ev Admitted) {
	i, ok := st.issueAt(ev.Issue)
	if !ok || st.s.Issues[i].Status != Workflow {
		st.emit(Effect{Kind: EffectReturnSlot, ReturnSlot: ev})
		return
	}
	is := &st.s.Issues[i]
	is.Admission = ev.Admission
	if is.Op.Kind != OpPark {
		return
	}
	switch is.Op.Phase {
	case PhaseReleased:
		is.Op.Phase = PhaseRestoring
		st.emitPhase(i)
	case PhaseDraining:
		st.endParkEarly(i)
	case PhaseFreezing, PhaseSaving, PhaseThawing, PhaseReleasing:
		if is.Op.Effect == 0 || st.cancel(is.Op.Effect) {
			st.s.Issues[i].Op.Effect = 0
			st.endParkEarly(i)
		} else {
			st.s.Issues[i].Op.Back = true
		}
	case PhaseStopping:
		is.Op.Back = true
	}
}

func (st *stepping) replacePod(ev ReplacePod) {
	if i, ok := st.issueAt(ev.Issue); ok {
		st.s.Issues[i].ReplaceAsked = ev.Reason
	}
}

func (st *stepping) drift(ev Drift) {
	i, ok := st.issueAt(ev.Issue)
	if !ok || st.s.Issues[i].PodUID != ev.PodUID {
		return
	}
	kinds := listed(ev.Kinds)
	slices.Sort(kinds)
	st.s.Issues[i].Drift = slices.Compact(kinds)
}

func (st *stepping) podSeen(ev PodSeen) {
	st.setPod(st.issueOrNew(ev.Issue), ev.Pod, ev.PodUID, ev.Volume)
}

// setPod records issue i's live pod; a pod of another UID drifts from nothing yet, and its launcher
// may look a session up again.
func (st *stepping) setPod(i int, pod, uid, volume string) {
	is := &st.s.Issues[i]
	changed := is.PodUID != uid
	is.Pod, is.PodUID, is.Volume = pod, uid, volume
	if !changed {
		return
	}
	is.Drift = nil
	for j := range st.s.Agents {
		if st.s.Agents[j].Issue == is.Key {
			st.s.Agents[j].LookupUnavailable = false
		}
	}
}

func (st *stepping) agentsOf(issue string, match func(Agent) bool) bool {
	return slices.ContainsFunc(st.s.Agents, func(a Agent) bool { return a.Issue == issue && match(a) })
}

func (st *stepping) wantReplace(i int) bool {
	is := st.s.Issues[i]
	if is.Status != Workflow || is.Pod == "" {
		return false
	}
	if is.ReplaceAsked != "" {
		return true
	}
	waits := st.agentsOf(is.Key, func(a Agent) bool { return a.Proc == ProcWaiting })
	return slices.ContainsFunc(is.Drift, func(k string) bool {
		return slices.Contains(st.l.BreakingDrift, k) || (waits && slices.Contains(st.l.StartWaitDrift, k))
	})
}

// replacementWaits says some issue with no operation wants its pod replaced.
func (st *stepping) replacementWaits() bool {
	for i := range st.s.Issues {
		if st.s.Issues[i].Op.Kind == OpNone && st.wantReplace(i) {
			return true
		}
	}
	return false
}

// openReplacements opens the replacements the gate allows, the issues taken by (Rank, Key).
func (st *stepping) openReplacements() {
	order := make([]int, len(st.s.Issues))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(x, y int) int {
		return cmp.Or(cmp.Compare(st.s.Issues[x].Rank, st.s.Issues[y].Rank), cmp.Compare(st.s.Issues[x].Key, st.s.Issues[y].Key))
	})
	for _, i := range order {
		if st.s.Issues[i].Op.Kind != OpNone || !st.wantReplace(i) || !st.replaceGate() {
			continue
		}
		is := &st.s.Issues[i]
		is.Epoch++
		cause := is.ReplaceAsked
		if cause == "" {
			cause = "drift"
		}
		is.Op = Op{Kind: OpReplace, Phase: PhaseDraining, Epoch: is.Epoch, DrainBy: st.s.Now + st.l.DrainBound, Cause: cause}
		is.ReplaceAsked = ""
	}
}

func (st *stepping) replaceGate() bool {
	if st.l.ReplaceMaxOpen > 0 {
		open := 0
		for _, is := range st.s.Issues {
			if is.Op.Kind == OpReplace {
				open++
			}
		}
		if int64(open) >= st.l.ReplaceMaxOpen {
			return false
		}
	}
	if st.l.ReplacePerMinute > 0 {
		iv := core.Time(60000 / st.l.ReplacePerMinute)
		t := max(st.s.ReplaceTAT, st.s.Now)
		if t-st.s.Now > core.Time(st.l.ReplacePerMinute-1)*iv {
			return false
		}
		st.s.ReplaceTAT = t + iv
	}
	return true
}

// quiet says no agent of issue can write to its pod now: each that is live or stopping has quiet work.
func (st *stepping) quiet(issue string) bool {
	return !st.agentsOf(issue, func(a Agent) bool {
		return (live(a.Proc) || a.Proc == ProcStopping) && !a.Work.Quiet
	})
}

func (st *stepping) opStep(i int) {
	is := st.s.Issues[i]
	op := is.Op
	switch op.Phase {
	case PhaseDraining:
		if (st.isDue(op.DrainBy) || st.quiet(is.Key)) && (op.RetryAt == 0 || op.RetryAt <= st.s.Now) {
			p := &st.s.Issues[i].Op
			p.Target = Target{Pod: is.Pod, PodUID: is.PodUID, Volume: is.Volume}
			p.Phase = PhaseSaving
			if st.agentsOf(is.Key, func(a Agent) bool { return live(a.Proc) }) {
				p.Phase = PhaseFreezing
			}
			st.emitPhase(i)
		}
	case PhaseFreezing, PhaseSaving, PhaseReleasing, PhaseRestoring, PhaseDropping:
		if op.Effect == 0 && op.RetryAt <= st.s.Now {
			st.emitPhase(i)
		}
	case PhaseStopping:
		stopping := func(a Agent) bool { return a.Proc == ProcStopping }
		if op.Back {
			if !st.agentsOf(is.Key, stopping) {
				st.endParkEarly(i)
			}
			return
		}
		why := "pod replacement"
		if op.Kind == OpPark {
			why = "backlog"
		}
		for j := range st.s.Agents {
			if st.s.Agents[j].Issue == is.Key && live(st.s.Agents[j].Proc) {
				st.stop(j, why)
			}
		}
		if !st.agentsOf(is.Key, func(a Agent) bool { return live(a.Proc) || stopping(a) }) {
			st.s.Issues[i].Op.Phase = PhaseReleasing
			st.emitPhase(i)
		}
	case PhaseReleased:
		// A closed issue gets no admission, so a wanted agent of it ends the park through a restore.
		if is.Status == Closed && st.agentsOf(is.Key, st.wanted) {
			st.s.Issues[i].Op.Phase = PhaseRestoring
			st.emitPhase(i)
		}
	}
}

// emitPhase emits the effect of issue i's operation's phase and records it as the one in flight.
func (st *stepping) emitPhase(i int) {
	is := st.s.Issues[i]
	op := is.Op
	e := Effect{PodWork: PodWork{Issue: is.Key, Epoch: op.Epoch, Target: op.Target}}
	switch op.Phase {
	case PhaseFreezing:
		e.Kind = EffectFreezePod
	case PhaseThawing:
		e.Kind = EffectThawPod
	case PhaseSaving:
		e.Kind, e.PodWork.Final = EffectSaveWork, op.Final
	case PhaseReleasing:
		e.Kind = EffectReleasePod
	case PhaseRestoring, PhaseDropping:
		e = Effect{Kind: EffectRestoreWork, SavedWork: SavedWork{Issue: is.Key, Epoch: op.Epoch, Manifest: listed(op.Manifest)}}
		if op.Phase == PhaseDropping {
			e.Kind = EffectDropSaved
		}
	default:
		return
	}
	st.s.Issues[i].Op.Effect = st.emit(e)
}

// endParkEarly ends issue i's park, its agents still in the pod: a frozen pod is thawed first, and
// an allocation the admission core replaced is given back.
func (st *stepping) endParkEarly(i int) {
	is := &st.s.Issues[i]
	if is.Op.Frozen {
		is.Op.Phase = PhaseThawing
		st.emitPhase(i)
		return
	}
	if is.Op.Admission != 0 && is.Op.Admission != is.Admission {
		st.emit(Effect{Kind: EffectReturnSlot, ReturnSlot: Admitted{Issue: is.Key, Admission: is.Op.Admission}})
	}
	st.s.Issues[i].Op = Op{}
}

// opOf is the index of the issue whose operation awaits effect in phase.
func (st *stepping) opOf(effect core.EffectID, phase OpPhase) (int, bool) {
	for i, is := range st.s.Issues {
		if is.Op.Effect == effect && is.Op.Phase == phase {
			return i, true
		}
	}
	return 0, false
}

func (st *stepping) opBackoff(n int64) core.Time {
	return min(st.l.OpRetryFirst<<shift(n-1, 20), st.l.OpRetryMax)
}

// failedTry counts a failed try of issue i's phase, to be tried again after its backoff.
func (st *stepping) failedTry(i int) {
	op := &st.s.Issues[i].Op
	op.Attempts++
	op.RetryAt = st.s.Now + st.opBackoff(op.Attempts)
}

// tellSave tells issue i's owner, once in its operation, that a save of its work failed.
func (st *stepping) tellSave(i int, cause string) {
	is := &st.s.Issues[i]
	if is.Op.SaveTold {
		return
	}
	is.Op.SaveTold = true
	st.emit(Effect{Kind: EffectTell, Tell: Tell{Notice: "save:" + is.Key + ":" + strconv.FormatInt(is.Op.Epoch, 10),
		To: st.ownerOfIssue(is.Key), Issue: is.Key, Cause: "save failed: " + cause}})
}

// tellUnsaved tells issue i's owner, once in its operation, that work of it is lost unsaved.
func (st *stepping) tellUnsaved(i int, cause string) {
	is := &st.s.Issues[i]
	if is.Op.UnsavedTold {
		return
	}
	is.Op.UnsavedTold = true
	st.emit(Effect{Kind: EffectTell, Tell: Tell{Notice: "unsaved:" + is.Key + ":" + strconv.FormatInt(is.Op.Epoch, 10),
		To: st.ownerOfIssue(is.Key), Issue: is.Key, Cause: cause}})
}

// movedTo records live as issue i's pod: a fenced effect of its op found that pod in place of its
// target, so the writers a freeze held went with the target and no effect of the op is in flight.
func (st *stepping) movedTo(i int, live Target) {
	st.setPod(i, live.Pod, live.PodUID, live.Volume)
	op := &st.s.Issues[i].Op
	op.Frozen, op.Effect = false, 0
}

// recapture moves issue i's op on from a fenced result that found live in place of its target. A
// live pod is drained again, to fix it as the target. A releasing op's cover is its Target's volume
// alone (its good save, or release_kept, named that one). A volume kept with no pod and no such cover
// may hold work no good save covers, so the core never releases it: the owner is told, and the op
// drains again until a pod holds the volume or release_kept comes. Otherwise the op releases what
// is left, telling the owner when work it had not saved went with the pod.
func (st *stepping) recapture(i int, live Target) {
	op := &st.s.Issues[i].Op
	unsaved := beforeStopping(op.Phase)
	covered := !unsaved && live.Volume == op.Target.Volume
	st.movedTo(i, live)
	switch {
	case live.Pod != "":
		op.Phase = PhaseDraining
	case live.Volume != "" && !covered:
		st.failedTry(i)
		st.tellSave(i, "no live pod holds its volume")
		op.Phase = PhaseDraining
	default:
		op.Target, op.Phase = live, PhaseReleasing
		st.emitPhase(i)
		if unsaved {
			st.tellUnsaved(i, "its pod and volume went before a save")
		}
	}
}

// keepsVolume says issue's operation keeps a volume that no live pod holds, before a good save of
// its work. A pod's UID says it is live: issue_facts names a pod without one.
func keepsVolume(is Issue) bool {
	return is.Op.Kind != OpNone && is.PodUID == "" && is.Volume != "" && beforeStopping(is.Op.Phase)
}

// releaseKept releases, on By's word, the volume issue's operation keeps, once no effect of the
// operation is in flight. A kept volume holds work no good save covers, whatever an older save left
// in Manifest, so its owner is told that work is lost.
func (st *stepping) releaseKept(ev ReleaseKept) {
	i, ok := st.issueAt(ev.Issue)
	if !ok || !keepsVolume(st.s.Issues[i]) || st.s.Issues[i].Op.Effect != 0 {
		return
	}
	is := &st.s.Issues[i]
	is.Op.Target, is.Op.Phase = Target{Volume: is.Volume}, PhaseReleasing
	st.emitPhase(i)
	st.tellUnsaved(i, "work on the kept volume released unsaved by "+ev.By)
}

func (st *stepping) frozen(ev Frozen) {
	i, ok := st.opOf(ev.Effect, PhaseFreezing)
	if !ok {
		return
	}
	op := &st.s.Issues[i].Op
	op.Effect = 0
	switch {
	case op.Back:
		if ev.Moved {
			st.movedTo(i, ev.Live)
		} else {
			op.Frozen = op.Frozen || ev.OK
		}
		st.endParkEarly(i)
	case ev.Moved:
		st.recapture(i, ev.Live)
	case ev.OK:
		op.Frozen, op.Phase = true, PhaseSaving
		st.emitPhase(i)
	default:
		op.Cause = ev.Cause
		st.failedTry(i)
	}
}

func (st *stepping) thawed(ev Thawed) {
	i, ok := st.opOf(ev.Effect, PhaseThawing)
	if !ok {
		return
	}
	is := &st.s.Issues[i]
	is.Op.Frozen, is.Op.Effect = false, 0
	if is.Op.Back || (is.Op.Kind == OpPark && is.Status == Workflow && is.Admission != 0) {
		if ev.Moved {
			st.movedTo(i, ev.Live)
		}
		st.endParkEarly(i)
		return
	}
	if ev.Moved {
		st.recapture(i, ev.Live)
		return
	}
	is.Op.Phase = PhaseDraining
}

func (st *stepping) saved(ev Saved) {
	i, ok := st.opOf(ev.Effect, PhaseSaving)
	if !ok {
		return
	}
	is := &st.s.Issues[i]
	op := &is.Op
	op.Effect = 0
	switch {
	case op.Back:
		if ev.Moved {
			st.movedTo(i, ev.Live)
		}
		st.endParkEarly(i)
	case ev.Moved:
		st.recapture(i, ev.Live)
	case ev.OK:
		op.Manifest = listed(ev.Manifest)
		slices.SortStableFunc(op.Manifest, func(x, y SavedCopy) int { return cmp.Compare(x.Copy, y.Copy) })
		op.Attempts, op.Cause = 0, ""
		op.Phase = PhaseStopping
		if op.Final {
			op.Phase = PhaseReleasing
			st.emitPhase(i)
		}
	default:
		op.Cause = ev.Cause
		st.failedTry(i)
		st.tellSave(i, ev.Cause)
		if op.Final {
			st.tellUnsaved(i, "work written after the freeze is unsaved")
		}
		if op.Frozen {
			op.Phase = PhaseThawing
			st.emitPhase(i)
		}
	}
}

func (st *stepping) released(ev Released) {
	i, ok := st.opOf(ev.Effect, PhaseReleasing)
	if !ok {
		return
	}
	is := &st.s.Issues[i]
	op := &is.Op
	op.Effect = 0
	switch {
	case ev.Outcome == ReleaseReleased:
		op.Frozen = false
		is.Pod, is.PodUID, is.Volume, is.Drift = "", "", "", nil
		if op.Kind == OpReplace {
			op.Phase = PhaseRestoring
			st.emitPhase(i)
			return
		}
		if !(op.Back && is.Admission == op.Admission) && op.Admission != 0 {
			st.emit(Effect{Kind: EffectReturnSlot, ReturnSlot: Admitted{Issue: is.Key, Admission: op.Admission}})
		}
		restore := op.Back && is.Admission != 0
		op.Back, op.Phase = false, PhaseReleased
		if restore {
			op.Phase = PhaseRestoring
			st.emitPhase(i)
		}
	case op.Back:
		if ev.Outcome == ReleaseMoved {
			st.movedTo(i, ev.Live)
		}
		st.endParkEarly(i)
	case ev.Outcome == ReleaseMoved:
		st.recapture(i, ev.Live)
	case ev.Outcome == ReleaseUnsaved:
		op.Phase, op.Final = PhaseSaving, true
		st.emitPhase(i)
	default:
		st.failedTry(i)
	}
}

func (st *stepping) restored(ev Restored) {
	i, ok := st.opOf(ev.Effect, PhaseRestoring)
	if !ok {
		return
	}
	st.s.Issues[i].Op.Effect = 0
	if !ev.OK {
		st.failedTry(i)
		return
	}
	st.setPod(i, ev.Pod, ev.PodUID, ev.Volume)
	// Drift reported before the restore, even for this UID, describes the pod the operation replaced.
	st.s.Issues[i].Drift = nil
	st.s.Issues[i].Op.Phase = PhaseDropping
	st.emitPhase(i)
}

func (st *stepping) dropped(effect core.EffectID) {
	i, ok := st.opOf(effect, PhaseDropping)
	if !ok {
		return
	}
	is := &st.s.Issues[i]
	then, adm := is.Op.Then, is.Op.Admission
	is.Op = Op{}
	switch {
	case then == OpPark && is.Status == Backlog:
		is.Op = Op{Kind: OpPark, Phase: PhaseDraining, Epoch: is.Epoch, Admission: adm, DrainBy: st.s.Now + st.l.DrainBound}
	case then == OpPark && adm != 0 && adm != is.Admission:
		st.emit(Effect{Kind: EffectReturnSlot, ReturnSlot: Admitted{Issue: is.Key, Admission: adm}})
	}
}
