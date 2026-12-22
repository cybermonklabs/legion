package workflow

import (
	"cmp"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func (st *stepping) requestAuxiliary(t Task, place int64, read *AuxiliaryRead) {
	step, ok := stepAt(t, place)
	if !ok || !isStepPlace(t, place) || !step.Attests || step.Owner || read.Head == "" || len(read.Inputs) == 0 ||
		st.s.Lingers || st.s.OutOfWorkflow || aTaskVerifies(st.s.Tasks) || auxiliaryPending(st.s, t.ID, place) {
		return
	}
	attests := attestedInputs(st.s, t, place)
	for i, in := range read.Inputs {
		if in.Head == "" || !slices.Contains(attests, in.Key) || i > 0 && read.Inputs[i-1].Key >= in.Key {
			return
		}
	}
	// A running ordinary step owns its place and must not be replaced by an extra run.
	if slices.ContainsFunc(st.s.OpenRuns, func(r OpenRun) bool {
		return r.Generation == st.s.Generation && r.Task == t.ID && r.Place == place
	}) {
		return
	}
	o := Owe{Task: t.ID, Place: place, Role: step.Role, Claim: claimOf(st.s, t, place), Phase: step.Phase, AuxiliaryRead: read}
	if o.Claim == "" {
		return
	}
	a := agentOfStep(step, o.Claim)
	if !auxiliaryStartHeld(st.s, step, a) && !slices.ContainsFunc(st.s.AgentWaiters, func(w AgentWaiter) bool {
		return !w.ChildrenHeld && invalidAgentWait(st.s, w) == "" && agentsMatch(a, agentIdentity{planned: w.Agent, claim: w.ClaimAgent})
	}) {
		st.giveAuxiliary(o)
		return
	}
	identity := AgentWaitIdentity{Generation: st.s.Generation, Since: st.at, Agent: a.planned, ClaimAgent: a.claim}
	id := st.emit(Effect{Kind: EffectAwaitAgent, Owe: o, AgentWait: identity})
	w := AgentWaiter{Generation: identity.Generation, Task: o.Task, Place: place, Role: o.Role, Claim: o.Claim,
		Agent: a.planned, ClaimAgent: a.claim, Since: st.at, Episode: id, Start: o}
	st.s.AgentWaiters = put(st.s.AgentWaiters, w, func(a, b AgentWaiter) int {
		return cmp.Or(cmp.Compare(a.Since, b.Since), cmp.Compare(a.Task, b.Task), cmp.Compare(a.Episode, b.Episode))
	})
	st.emit(Effect{Kind: EffectOpen, Open: core.Open{Kind: "start", Subject: agentWaitSubject(st.s.Issue, w),
		Episode: int64(id), Owner: st.s.Owner, WorkLimit: core.StartBound}})
}

func (st *stepping) giveAuxiliary(o Owe) {
	o.Entry = max(highestEntry(st.s.Runs, o.Role), roleEntry(st.s.Entries, o.Role)) + 1
	st.s.Runs = putRun(st.s.Runs, Run{Task: o.Task, Place: o.Place, Role: o.Role, Claim: o.Claim, Entry: o.Entry,
		Given: true, Phase: o.Phase, AuxiliaryRead: o.AuxiliaryRead})
	st.owe(Effect{Kind: EffectOweTask, Owe: o})
}

// The ordinary running-agent snapshot excludes mergers, which reserve their agent by standing.
func auxiliaryStartHeld(s State, step LineStep, a agentIdentity) bool {
	return agentHeld(s, "", step, a) || mergerHeld(s, "", a)
}

func auxiliaryPending(s State, task string, place int64) bool {
	return slices.ContainsFunc(s.AgentWaiters, func(w AgentWaiter) bool {
		return w.Start.AuxiliaryRead != nil && w.Task == task && (place == 0 || w.Place == place) && invalidAgentWait(s, w) == ""
	}) || slices.ContainsFunc(s.Owed, func(o Owed) bool {
		return o.Auxiliary && o.Task == task && (place == 0 || o.Place == place)
	}) || slices.ContainsFunc(s.OpenRuns, func(r OpenRun) bool {
		return r.Auxiliary && r.Generation == s.Generation && r.Task == task && (place == 0 || r.Place == place)
	})
}

func auxiliaryAgentHeld(s State, identity agentIdentity) bool {
	for _, run := range s.Runs {
		if run.AuxiliaryRead == nil || !auxiliaryRunOpen(s, run) {
			continue
		}
		t, _ := taskOf(s.Tasks, run.Task)
		step, ok := stepAt(t, run.Place)
		if ok && agentsMatch(identity, agentOfStep(step, run.Claim)) {
			return true
		}
	}
	return false
}

func auxiliaryRunOpen(s State, run Run) bool {
	return slices.ContainsFunc(s.OpenRuns, func(r OpenRun) bool {
		return r.Auxiliary && r.Generation == s.Generation && r.Task == run.Task && r.Place == run.Place &&
			r.Role == run.Role && r.Claim == run.Claim && r.Entry == run.Entry
	}) || slices.ContainsFunc(s.Owed, func(o Owed) bool {
		return o.Auxiliary && o.Task == run.Task && o.Place == run.Place && o.Role == run.Role && o.Claim == run.Claim && o.Entry == run.Entry
	})
}

func auxiliaryInputsCurrent(s State, attester Task, place int64, read *AuxiliaryRead) bool {
	targets := attestedInputs(s, attester, place)
	return !slices.ContainsFunc(read.Inputs, func(in Input) bool {
		t, found := taskOf(s.Tasks, in.Key)
		return !found || in.Head != t.PassedHead || !slices.Contains(targets, in.Key)
	})
}

func (st *stepping) completeAuxiliary(run Run, r Report) (State, []Effect) {
	if !auxiliaryRunOpen(st.s, run) {
		return st.refuse(409, "HANDOFF_NOT_CURRENT_STEP", "the extra attestation run is no longer open")
	}
	t, found := taskOf(st.s.Tasks, run.Task)
	if !found || st.s.Lingers || st.s.OutOfWorkflow {
		return st.refuse(409, "HANDOFF_NOT_CURRENT_STEP", "the extra attestation run no longer belongs to an active plan")
	}
	read := run.AuxiliaryRead
	if r.Commit != read.Head || r.Read.Head != read.Head || r.Read.Task != run.Task || r.Read.Position != run.Place ||
		r.Read.Entry != run.Entry || !slices.Equal(r.Read.Inputs, read.Inputs) {
		return st.refuse(409, "ATTESTATION_STALE_READ", staleReadRemedy)
	}
	// Without a verdict, the report cannot establish whether the recorded inputs passed or failed.
	if r.Verdict != VerdictPass && r.Verdict != VerdictFail {
		return st.refuse(400, "STEP_VERDICT_REQUIRED", "the extra attestation must report pass or fail")
	}
	end := StepRecord{Task: run.Task, Place: run.Place, Role: run.Role, Claim: run.Claim, Entry: run.Entry,
		Commit: r.Commit, Result: ResultStopped, Generation: st.s.Generation, Auxiliary: true}
	matches := func(o Owed) bool {
		return o.Auxiliary && o.Task == run.Task && o.Place == run.Place && o.Role == run.Role && o.Claim == run.Claim && o.Entry == run.Entry
	}
	// The read identifies the old entry. It cannot cover or revoke an input the plan no longer
	// names or whose head has moved.
	if !auxiliaryInputsCurrent(st.s, t, run.Place, read) {
		st.spend(r)
		st.mootOwed(matches, core.EntrySuperseded)
		st.endAuxiliary(end)
		return st.s, st.effects
	}
	inputs := make([]string, 0, len(read.Inputs))
	for _, in := range read.Inputs {
		inputs = append(inputs, in.Key)
	}
	failed, code, words := attestationReport(t.ID, inputs, r.FailedTasks, r.Verdict == VerdictFail)
	if code != "" {
		return st.refuse(409, code, words)
	}
	if onMainFailure(st.s, t.ID, failed) {
		return st.refuse(409, "FAILED_INPUTS_ON_MAIN", onMainWords(t.ID, failed))
	}
	st.spend(r)
	st.closeOwed(matches, core.Delivered)
	end.Result, end.Record = ResultPassed, r.Record
	if r.Verdict == VerdictFail {
		end.Result = ResultFailed
	}
	st.endAuxiliary(end)
	var carried Handoff
	for _, in := range read.Inputs {
		verdict := VerdictPass
		if slices.Contains(failed, in.Key) {
			verdict = VerdictFail
		}
		st.s.Evidence = putAttestation(st.s.Evidence, Attestation{Task: in.Key, Attester: t.ID, Position: run.Place,
			Entry: run.Entry, Attempt: t.JoinAttempt, SourceHead: in.Head, ReadHead: read.Head, Verdict: verdict, Report: r.Record})
		if verdict == VerdictFail {
			ii, ok := taskIndex(st.s.Tasks, in.Key)
			if ok && revocable(st.s.Tasks[ii]) {
				input := st.s.Tasks[ii]
				st.tellInputHead(in.Key, in.Head, verdict, read.Head)
				if place := lastImplementation(input); place != 0 {
					if carried.Auxiliary == nil {
						word, _ := handoffOf(run.Phase)
						carried = Handoff{Word: word, Version: r.Version, Role: r.Role, Session: r.Session,
							Head: r.Commit, Verdict: r.Verdict, Summary: r.Summary, Body: r.Body,
							Auxiliary: &AuxiliaryHandoff{Phase: run.Phase, Record: r.Record}}
					}
					st.returnInput(ii, place, FailedInput{Task: t.ID, Place: run.Place, Input: in.Key, Head: in.Head}, carried)
				}
			}
		}
	}
	return st.s, st.effects
}

func (st *stepping) endAuxiliary(end StepRecord) {
	st.s.OpenRuns = slices.DeleteFunc(slices.Clone(st.s.OpenRuns), func(r OpenRun) bool {
		return r.Auxiliary && r.Task == end.Task && r.Place == end.Place && r.Role == end.Role && r.Claim == end.Claim && r.Entry == end.Entry
	})
	st.emit(Effect{Kind: EffectEndStep, Step: end})
}

func exactAuxiliaryRun(s State, r Report) (Run, bool) {
	if run := exactReportRun(s.Runs, r); run != nil && run.AuxiliaryRead != nil {
		return *run, true
	}
	return Run{}, false
}
