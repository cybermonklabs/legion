import Cores.Workflow.C5

namespace Workflow.AcceptingMootCauseProbe

private def headStep : LineStep :=
  { (default : LineStep) with role := Tester, phase := Testing, claim := "I/tester", agent := "tester" }

private def tailStep (joined : Bool) (phase : Phase) : LineStep := { (default : LineStep) with
  role := "tail", phase, claim := "I/tail", agent := "tail", together := joined }

private def tailWait (phase : Phase) : AgentWaiter :=
  let start : Owe := { (default : Owe) with task := "t", place := 2, claim := "I/tail", role := "tail", phase }
  { (default : AgentWaiter) with
    generation := 1, task := "t", place := 2, role := "tail", claim := "I/tail", agent := "tail"
    claimAgent := "I/tail", since := 1, episode := 1, start }

private def source (joined : Bool) (phase : Phase) : State :=
  let task : Task := { (default : Task) with
    id := "t", «at» := 1, state := TaskRunning, line := [headStep, tailStep joined phase], groupTaken := [1, 2] }
  { (default : State) with
    issue := "I", generation := 1, lastEffect := 2, runningAgentsKnown := true, tasks := [task]
    rows := [{ (default : Row) with task := "t", place := 1, role := Tester, commit := "new", completed := 1 },
      { (default : Row) with task := "t", place := 2, role := "tail", commit := "old", completed := 1 }]
    agentWaiters := [tailWait phase]
    owed := [{ (default : Owed) with task := "t", place := 2, role := "tail", claim := "I/tail", effect := 2 }] }

private def event : Event :=
  NewPullRequest 3 { (default : PullRequestEvent) with
    task := "t", own := true, pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "new" } }

private def output (joined : Bool) (phase : Phase) := step (source joined phase) event

private def withdraws (ep : Int64) (f : Effect) : Bool :=
  f.kind == EffectMoot && f.moot.by_ == Core.EntrySuperseded && f.moot.episode == ep

private def paid (f : Effect) : Bool :=
  f.kind == EffectOweTask || f.kind == EffectAwaitAgent || f.kind == EffectTakeMerge || f.kind == EffectJoin

/-- The fixed accepting rerun withdraws both retained starts, although neither member starts worker work. -/
theorem accepting_moot_witness :
    let out := output true Accepting
    out.2.any (withdraws 1) = true ∧ out.2.any (withdraws 2) = true ∧
      out.2.any paid = false ∧ out.1.owed = [] ∧ out.1.agentWaiters = [] ∧
      (source true Accepting).owed ≠ out.1.owed ∧
      (stepAt ((source true Accepting).tasks.getD 0 default) 1).1.phase ≠ Accepting := by
  decide +kernel

/-- A testing member can answer the withdrawal by restarting. The unjoined sample does not rerun the tail. -/
theorem worker_and_ungrouped_control :
    (output true Testing).2.any (fun f => f.kind == EffectOweTask && f.owe.place == 2) = true ∧
      (output false Accepting).2.any (withdraws 2) = false ∧
      (output false Accepting).1.owed = (source false Accepting).owed := by
  decide +kernel

private def illicitMoot (s : State) : List Effect :=
  (mootAgentMember { s, effects := [], «at» := event.«at» } "t" 2 Core.EntrySuperseded).effects

private theorem bareMoot_refused {s : State} {w : AgentWaiter}
    (hnotOwe : ∀ f ∈ illicitMoot s, f.kind ≠ EffectOweTask ∧ f.kind ≠ EffectAwaitAgent)
    (hnotTake : ∀ f ∈ illicitMoot s, f.kind ≠ EffectTakeMerge)
    (hnotMerged : ∀ t ∈ s.tasks, t.pullState ≠ PullRequestMerged)
    (hnotGroup : ¬ AcceptanceGroupEntry s event w.task)
    (hnotMember : ¬ AcceptanceMemberEntry s event w.task w.place)
    (hnotReturn : ¬ AttestedGroupReturnWithdraws s event w) :
    ¬ StartWithdrawn s event (illicitMoot s) w Core.EntrySuperseded := by
  rintro (⟨hk, -⟩ | ⟨_, ⟨-, hentry⟩ | ⟨-, hentry⟩, -⟩)
  · exact absurd hk (by decide)
  · rcases hentry with ⟨f, hf, hk | hk, -⟩ | ⟨f, hf, hk, -⟩ | ⟨t, ht, -, hm, -⟩ | h
    · exact (hnotOwe f hf).1 hk
    · exact (hnotOwe f hf).2 hk
    · exact hnotTake f hf hk
    · exact hnotMerged t ht hm
    · exact hnotGroup h
  · exact hentry.elim hnotMember hnotReturn

/-- A planted withdrawal names the live episode but gives no cause at this non-acceptance member. -/
theorem testing_withdrawal_refused :
    (illicitMoot (source true Testing)).any (withdraws 1) = true ∧
    ¬ StartWithdrawn (source true Testing) event (illicitMoot (source true Testing))
      (tailWait Testing) Core.EntrySuperseded := by
  refine ⟨by decide +kernel, bareMoot_refused (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (not_acceptanceGroupEntry (by decide +kernel)) ?_
    (fun h => absurd h.2.1 (by decide +kernel))⟩
  rintro ⟨t, ht, -, -, hphase, -⟩
  exact (by decide +kernel : ∀ u ∈ (source true Testing).tasks, (stepAt u 2).1.phase ≠ Accepting) t ht hphase

/-- The same planted withdrawal at an acceptance step outside a group also lacks a cause. -/
theorem ungrouped_withdrawal_refused :
    (illicitMoot (source false Accepting)).any (withdraws 1) = true ∧
    ¬ StartWithdrawn (source false Accepting) event (illicitMoot (source false Accepting))
      (tailWait Accepting) Core.EntrySuperseded := by
  have hline : ∀ t ∈ (source false Accepting).tasks, ∀ l ∈ t.line, l.together = false := by decide +kernel
  refine ⟨by decide +kernel, bareMoot_refused (by decide +kernel) (by decide +kernel)
    (by decide +kernel) ?_ ?_ (fun h => absurd h.2.1 (by decide +kernel))⟩
  · rintro ⟨t, ht, -, q, -, hg, -⟩
    rw [grouped_no_joins { t with «at» := q } (hline t ht)] at hg
    contradiction
  · rintro ⟨t, ht, -, hg, -⟩
    rw [grouped_no_joins (memberView t 2) (hline t ht)] at hg
    contradiction

end Workflow.AcceptingMootCauseProbe

namespace Workflow.StaleAttestedReturnProbe

private def line (joined : Bool) : List LineStep :=
  [{ (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
   { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true },
   { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", together := joined }]

private def waiter : AgentWaiter := { (default : AgentWaiter) with
  task := "a", place := 3, role := "checker", claim := "c", claimAgent := "c", generation := 3,
  since := 1, episode := 1,
  start := { (default : Owe) with task := "a", place := 3, role := "checker", claim := "c", phase := StepPhase } }

private def source (joined held : Bool) : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true,
  runningAgentsKnown := true, lastEffect := 10,
  pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2" },
  tasks := [{ (default : Task) with
    id := "a", «at» := 2, state := TaskRunning, needs := ["b"], line := line joined,
    groupTaken := if joined then [2, 3] else [] },
    { (default : Task) with
      id := "b", «at» := 2, state := TaskPassed, passedHead := "hb",
      line := [{ (default : LineStep) with phase := Implementing, role := Implementer, claim := "j", implements := true },
        { (default : LineStep) with phase := Testing, role := Tester, claim := "u" }] }],
  runs := [{ (default : Run) with task := "a", place := 1, role := Planner, claim := "p", entry := 1, given := true },
    { (default : Run) with task := "a", place := 2, role := Tester, claim := "t", entry := 1, given := true },
    { (default : Run) with task := "a", place := 3, role := "checker", claim := "c", entry := 1, given := true }],
  rows := [{ (default : Row) with
      task := "a", place := 2, role := Tester, claim := "t", commit := "h2", verdict := VerdictFail, completed := 150 },
    { (default : Row) with
      task := "a", place := 3, role := "checker", claim := "c", commit := "h2", verdict := VerdictPass, completed := 160 }],
  evidence := [{ (default : Attestation) with
    task := "b", attester := "a", position := 2, verdict := VerdictFail, entry := 1 }],
  owed := [{ (default : Owed) with effect := 9, claim := "u", task := "b", place := 2, role := Tester, entry := 1 },
    { (default : Owed) with effect := 10, claim := "c", task := "a", place := 3, role := "checker", entry := 1 }],
  agentWaiters := if held then [waiter] else [] }

private def event : Event := NewPullRequest 300 { (default : PullRequestEvent) with
  task := "a", own := true,
  pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2" } }

private def isWithdrawal (f : Effect) : Bool :=
  f.kind == EffectMoot && f.moot.kind == "start" && f.moot.subject == "L-7/a/3/checker/agent-wait" &&
    f.moot.episode == 1 && f.moot.by_ == Core.EntrySuperseded

private def entryOfA (f : Effect) : Bool :=
  ((f.kind == EffectOweTask || f.kind == EffectAwaitAgent) && f.owe.task == "a") ||
    (f.kind == EffectTakeMerge && f.step.task == "a")

theorem taken_wait_withdrawn_without_entry :
    let s := source true true
    let out := step s event
    invalidAgentWait s waiter = Core.EntrySuperseded ∧
    out.2.countP isWithdrawal = 1 ∧ out.1.agentWaiters = [] ∧
    (out.1.tasks.getD 0 default).wait = WaitAttestation ∧
    (out.1.tasks.getD 0 default).groupTaken = [] ∧
    (out.1.tasks.getD 1 default).pass = 1 ∧
    out.2.any entryOfA = false ∧
    s.tasks.all (fun t => t.pullState != PullRequestMerged && t.line.all (fun l => l.phase != Accepting)) = true := by
  decide +kernel

/-- An unjoined return keeps the old held start. -/
theorem unjoined_control :
    (step (source false true) event).1.agentWaiters = [waiter] ∧
    (step (source false true) event).2.countP isWithdrawal = 0 := by
  decide +kernel

/-- A joined return with no old wait emits no withdrawal. -/
theorem joined_no_wait_control :
    (step (source true false) event).2.countP isWithdrawal = 0 := by
  decide +kernel

private def noOwe : State :=
  let s := source true true
  { s with owed := s.owed.filter (fun o => !(o.task == "a" && o.place == 3)) }

private def owesKey (f : Effect) : Bool :=
  (f.kind == EffectOweTask || f.kind == EffectOweEntry) && f.owe.task == "a" && f.owe.place == 3

theorem no_owe_plant_has_no_cause :
    let out := step noOwe event
    let plant := mootAgentMember { s := out.1, effects := out.2, «at» := event.«at» } "a" 3 Core.EntrySuperseded
    noOwe.owed.any (fun o => o.task == "a" && o.place == 3) = false ∧
    out.2.any owesKey = false ∧ out.2.any entryOfA = false ∧
    out.2.countP isWithdrawal = 0 ∧ out.1.agentWaiters = [waiter] ∧
    plant.effects.countP isWithdrawal = 1 ∧ plant.s.agentWaiters = [] := by
  decide +kernel

private def plantedEffects : List Effect :=
  let out := step noOwe event
  (mootAgentMember { s := out.1, effects := out.2, «at» := event.«at» } "a" 3 Core.EntrySuperseded).effects

theorem no_owe_withdrawal_refused :
    ¬ StartWithdrawn noOwe event plantedEffects waiter Core.EntrySuperseded := by
  rintro (⟨hk, -⟩ | ⟨_, ⟨-, hentry⟩ | ⟨-, (haccept | hreturn)⟩, -⟩)
  · exact absurd hk (by decide)
  · rcases hentry with ⟨f, hf, hk, ht, -⟩ | ⟨f, hf, hk, ht, -⟩ | ⟨t, ht, -, hm, -⟩ | h
    · exact (by decide +kernel : ∀ f ∈ plantedEffects,
        (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) → f.owe.task ≠ "a") f hf hk ht
    · exact (by decide +kernel : ∀ f ∈ plantedEffects, f.kind = EffectTakeMerge → f.step.task ≠ "a") f hf hk ht
    · exact (by decide +kernel : ∀ t ∈ noOwe.tasks, t.pullState ≠ PullRequestMerged) t ht hm
    · exact not_acceptanceGroupEntry (by decide +kernel) h
  · obtain ⟨t, ht, -, -, hphase, -⟩ := haccept
    have hn : ∀ t ∈ noOwe.tasks, ∀ l ∈ t.line, l.phase ≠ Accepting := by decide +kernel
    exact stepAt_not_accepting (by decide) (hn t ht) 3 hphase
  · obtain ⟨-, -, -, t, _, _, _, z, ti, reports, _, _, _, _, _, _, _, _, _, o, _, ht, hp, hsource⟩ := hreturn
    rcases hsource with hi | ⟨f, hf, hk, _, _, _, htask, hplace, _, _⟩
    · exact (by decide +kernel : ∀ o ∈ noOwe.owed, o.task = "a" → o.place ≠ 3) o hi ht hp
    · exact (by decide +kernel : ∀ f ∈ (step noOwe event).2,
        (f.kind = EffectOweTask ∨ f.kind = EffectOweEntry) → f.owe.task = "a" → f.owe.place ≠ 3)
        f hf hk (htask.trans ht) (hplace.trans hp)

private def unjoinedPlantEffects : List Effect :=
  let out := step (source false true) event
  (mootAgentMember { s := out.1, effects := out.2, «at» := event.«at» } "a" 3 Core.EntrySuperseded).effects

/-- Keep the attesting plan and the owe at the planted wait's key, but remove the join. No cause permits the moot. -/
theorem unjoined_attested_plant_refused :
    let s := source false true
    s.attests = true ∧ s.owed.any (fun o => o.task == "a" && o.place == 3) = true ∧
    unjoinedPlantEffects.countP isWithdrawal = 1 ∧
    ¬ StartWithdrawn s event unjoinedPlantEffects waiter Core.EntrySuperseded := by
  have hn : ∀ t ∈ (source false true).tasks, ∀ l ∈ t.line, l.together = false := by decide +kernel
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, ?_⟩
  rintro (⟨hk, -⟩ | ⟨_, ⟨-, hentry⟩ | ⟨-, (haccept | hreturn)⟩, -⟩)
  · exact absurd hk (by decide)
  · rcases hentry with ⟨f, hf, hk, ht, -⟩ | ⟨f, hf, hk, ht, -⟩ | ⟨t, ht, -, hm, -⟩ | h
    · exact (by decide +kernel : ∀ f ∈ unjoinedPlantEffects,
        (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) → f.owe.task ≠ "a") f hf hk ht
    · exact (by decide +kernel : ∀ f ∈ unjoinedPlantEffects, f.kind = EffectTakeMerge → f.step.task ≠ "a") f hf hk ht
    · exact (by decide +kernel : ∀ t ∈ (source false true).tasks, t.pullState ≠ PullRequestMerged) t ht hm
    · obtain ⟨t, ht, -, p, -, hg, -⟩ := h
      rw [grouped_no_joins { t with «at» := p } (hn t ht)] at hg
      contradiction
  · obtain ⟨t, ht, -, hg, -⟩ := haccept
    rw [grouped_no_joins (memberView t 3) (hn t ht)] at hg
    contradiction
  · obtain ⟨-, -, -, t, ht, -, hg, -⟩ := hreturn
    rw [grouped_no_joins t (hn t ht)] at hg
    contradiction

/-- info: 'Workflow.StaleAttestedReturnProbe.unjoined_attested_plant_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unjoined_attested_plant_refused

end Workflow.StaleAttestedReturnProbe

/-- info: 'Workflow.AcceptingMootCauseProbe.accepting_moot_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.AcceptingMootCauseProbe.accepting_moot_witness
/-- info: 'Workflow.AcceptingMootCauseProbe.worker_and_ungrouped_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.AcceptingMootCauseProbe.worker_and_ungrouped_control
/-- info: 'Workflow.AcceptingMootCauseProbe.testing_withdrawal_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.AcceptingMootCauseProbe.testing_withdrawal_refused
/-- info: 'Workflow.AcceptingMootCauseProbe.ungrouped_withdrawal_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.AcceptingMootCauseProbe.ungrouped_withdrawal_refused
/-- info: 'Workflow.StaleAttestedReturnProbe.taken_wait_withdrawn_without_entry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.StaleAttestedReturnProbe.taken_wait_withdrawn_without_entry
/-- info: 'Workflow.StaleAttestedReturnProbe.unjoined_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.StaleAttestedReturnProbe.unjoined_control
/-- info: 'Workflow.StaleAttestedReturnProbe.joined_no_wait_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.StaleAttestedReturnProbe.joined_no_wait_control
/-- info: 'Workflow.StaleAttestedReturnProbe.no_owe_plant_has_no_cause' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.StaleAttestedReturnProbe.no_owe_plant_has_no_cause
/-- info: 'Workflow.StaleAttestedReturnProbe.no_owe_withdrawal_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.StaleAttestedReturnProbe.no_owe_withdrawal_refused

namespace Workflow.ReturnFailedInputVerifyingProbe

private def input : Task := { (default : Task) with
  id := "b", «at» := 2, state := TaskPassed, passedHead := "hb",
  line := [{ (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }] }

private def source (verifies : Bool) : Stepping :=
  { s := { (default : State) with
      tasks := [input, { (default : Task) with id := "v", state := if verifies then TaskVerifying else TaskDone }],
      generation := 1, runningAgentsKnown := true }, effects := [], «at» := 200 }

private def failed : GroupFailure := { place := 3, input := "b", row := default }

private def oldAnswer (x : Stepping) : Stepping :=
  returnInputStep x { (default : Task) with id := "a", «at» := failed.place } failed.row default failed.input

theorem verifier_refutes_old_equation :
    let x := source true
    let out := returnFailedInput x "a" failed default
    aTaskVerifies x.s.tasks = true ∧ out.out ≠ (oldAnswer x).out ∧
    (out.s.tasks.getD 0 default).wait = WaitVerifying ∧
    (out.s.tasks.getD 0 default).«at» = 2 ∧ out.effects = [] := by
  decide +kernel

theorem no_verifier_control :
    let x := source false
    let out := returnFailedInput x "a" failed default
    aTaskVerifies x.s.tasks = false ∧ out.out = (oldAnswer x).out ∧
    (out.s.tasks.getD 0 default).«at» = 1 ∧
    out.effects.any (fun f => f.kind == EffectOweTask && f.owe.task == "b" && f.owe.place == 1) = true := by
  decide +kernel

end Workflow.ReturnFailedInputVerifyingProbe

/-- info: 'Workflow.ReturnFailedInputVerifyingProbe.verifier_refutes_old_equation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReturnFailedInputVerifyingProbe.verifier_refutes_old_equation
/-- info: 'Workflow.ReturnFailedInputVerifyingProbe.no_verifier_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReturnFailedInputVerifyingProbe.no_verifier_control
