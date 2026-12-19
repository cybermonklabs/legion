import Cores.Daemon.WorkflowRound

/-!
Planted faults of the round obligation's route (LEGION 2026-12-19 07:21:25Z), each the copy of the routed step at a
workflow core's event but for one line, and each refuted on the runs of `RoundWitness` with a control on the same run:

- `dropRound`, the route before this step (infra-6532/approval-bool 7ae3028a, `coreEffect`): the round effect and the
  round Moot pass on as effects of the step, and no report closes a round. A round that answers nothing, the reviewer
  gone, makes no entry and tells nobody. `workflow_round_opens` and `workflow_obligation_created` refute it; the
  control: the copy makes the entry and tells the architect at its work point.
- `keepAnswered`: the copy without the round close of a report (`answerRound`): the reviewer's next report leaves the
  first entry open. `workflow_round_ends` refutes it; the control: the copy closes it.
- `roundMootPassed`: the copy, but the core's round Moot passes on as an effect of the step: an approval at the head
  ends the round in the core and leaves its entry open. `workflow_round_ends` refutes it; the control: the copy ends it.
-/

namespace Daemon.Faults.RouteRound

open Daemon Daemon.RoundWitness Workflow

/-- 7ae3028a's `coreEffect`: a Moot of kind `round` and a round effect pass on. -/
def coreEffectDrop (l : Limits) (issue : String) (at_ : Core.Time) (st : WorkflowRouting) (f : Workflow.Effect) :
    WorkflowRouting :=
  if f.kind = EffectOpen then give l st (openEvent at_ f.open)
  else if f.kind = EffectClose then give l st (closeEvent at_ f.close)
  else if f.kind = EffectMoot ∧ f.moot.kind ≠ "round" then give l st (mootEvent at_ f.moot)
  else { st with effects := st.effects ++ [{ part := partWorkflow, issue, workflow := f, table := default }] }

/-- The routed step with 7ae3028a's core route: no round close at a report. -/
def dropRound (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.part = partWorkflow then
    let st : WorkflowRouting := { s, effects := [] }
    let (i, found) := issueIndex st.s.issues e.issue
    if !found then (s, [])
    else
      let r := Workflow.step (st.s.issues.getD i default) e.workflow
      let st := r.2.foldl (coreEffectDrop l e.issue e.workflow.«at»)
        { st with s := { st.s with issues := st.s.issues.set i r.1 } }
      (st.s, st.effects)
  else stepWorkflow l s e

/-- The copy's route without `answerRound`. -/
def keepAnswered (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.part = partWorkflow then
    let st : WorkflowRouting := { s, effects := [] }
    let (i, found) := issueIndex st.s.issues e.issue
    if !found then (s, [])
    else
      let si := st.s.issues.getD i default
      let r := Workflow.step si e.workflow
      let st := r.2.foldl (coreEffect l e.issue si.owner e.workflow.«at»)
        { st with s := { st.s with issues := st.s.issues.set i r.1 } }
      (st.s, st.effects)
  else stepWorkflow l s e

/-- The copy's `coreEffect`, but a Moot of kind `round` passes on. -/
def coreEffectMootPassed (l : Limits) (issue owner : String) (at_ : Core.Time) (st : WorkflowRouting)
    (f : Workflow.Effect) : WorkflowRouting :=
  if f.kind = EffectMoot ∧ f.moot.kind = "round" then
    { st with effects := st.effects ++ [{ part := partWorkflow, issue, workflow := f, table := default }] }
  else coreEffect l issue owner at_ st f

/-- The copy's route with `coreEffectMootPassed`. -/
def roundMootPassed (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.part = partWorkflow then
    let st : WorkflowRouting := { s, effects := [] }
    let (i, found) := issueIndex st.s.issues e.issue
    if !found then (s, [])
    else
      let si := st.s.issues.getD i default
      let r := Workflow.step si e.workflow
      let st := r.2.foldl (coreEffectMootPassed l e.issue si.owner e.workflow.«at»)
        { st with s := { st.s with issues := st.s.issues.set i r.1 } }
      let st := if e.workflow.kind = EventReport then
        si.tasks.foldl (answerRound l e.issue e.workflow.«at» r.1) st else st
      (st.s, st.effects)
  else stepWorkflow l s e

/-! ## `dropRound`: a round that answers nothing, the reviewer gone -/

/-- On the reviewer's completion the core asks a round effect, above the empty table's Highest and the only Open of
its key the route takes; `dropRound` makes no entry of it, and nothing of the same step ends it. -/
theorem drop_fires :
    ∃ f ∈ answer start completed, f.kind = EffectRound ∧
      above start.table.highest (roundID (answeredIssue completed) f) = true ∧
      (taken start completed).countP (opensOf "round" (roundSubject (answeredIssue completed) f.owe.task)) = 1 ∧
      find? (roundID (answeredIssue completed) f) (dropRound defaultLimits start completed).1.table.entries = none ∧
      ¬ EndedByCore start completed (roundID (answeredIssue completed) f) := by
  decide +kernel

theorem drop_breaks_workflow_round_opens : ¬ WorkflowRoundOpens dropRound := by
  intro h
  obtain ⟨f, hf, hk, habove, hone, hnone, hnot⟩ := drop_fires
  rcases h defaultLimits start completed inv_empty f hf hk habove hone with ⟨x, hx, -⟩ | hend
  · rw [hnone] at hx; cases hx
  · exact hnot hend

theorem drop_breaks_workflow_obligation_created : ¬ WorkflowCreated dropRound := by
  intro h
  obtain ⟨f, hf, hk, habove, hone, hnone, hnot⟩ := drop_fires
  have hg := take_mem_taken hf
  rw [takeEffect_round hk] at hg
  rcases (h defaultLimits start completed).2.2.2.1 inv_empty _ hg rfl habove hone with ⟨x, hx, -⟩ | hend
  · have hx' : find? (roundID (answeredIssue completed) f)
        (dropRound defaultLimits start completed).1.table.entries = some x := hx
    rw [hnone] at hx'; cases hx'
  · exact hnot hend

/-- The control on the same run: the copy makes the round entry at the completion, and at its work point tells the
architect; `dropRound` makes none, and at that point tells nobody. -/
theorem drop_control :
    opened.table.entries.map (·.id) = [roundRef] ∧
      (dropRound defaultLimits start completed).1.table.entries = [] ∧
      tableActs stepWorkflow goneRun 1 = [("owner_notice", "LEG-7/architect")] ∧
      tableActs dropRound goneRun 1 = [] := by
  decide +kernel

/-! ## `keepAnswered`: the reviewer answers in time -/

/-- At the reviewer's next report the core clears the episode the task held, and `keepAnswered` keeps its entry. -/
theorem keep_fires :
    (∃ x, find? roundRef opened.table.entries = some x) ∧ roundRef.kind = "round" ∧
      RoundEnded opened answeredAgain roundRef ∧
      (find? roundRef (keepAnswered defaultLimits opened answeredAgain).1.table.entries).isSome = true := by
  refine ⟨?_, by decide +kernel, Or.inl ?_, by decide +kernel⟩
  · exact Option.isSome_iff_exists.mp (by decide +kernel)
  · have h : (answeredCloses opened answeredAgain).any (fun c => closeID c == roundRef) = true := by decide +kernel
    obtain ⟨c, hc, hcid⟩ := List.any_eq_true.mp h
    exact ⟨c, hc, by simpa using hcid⟩

theorem keep_answered_breaks_workflow_round_ends : ¬ WorkflowRoundEnds keepAnswered := by
  intro h
  obtain ⟨⟨x, hx⟩, hk, hend, hsome⟩ := keep_fires
  have hinv : Inv opened.table := workflow_keeps_inv defaultLimits start completed inv_empty
  have hgone := (h defaultLimits opened answeredAgain hinv roundRef x hx hk).2 hend
  rw [hgone.1] at hsome
  cases hsome

/-- The control on the same run: the copy closes the first entry at the reviewer's next report; `keepAnswered`
keeps it. -/
theorem keep_answered_control :
    (find? roundRef (stepWorkflow defaultLimits opened answeredAgain).1.table.entries).isNone = true ∧
      (find? roundRef (keepAnswered defaultLimits opened answeredAgain).1.table.entries).isSome = true := by
  decide +kernel

/-! ## `roundMootPassed`: an approval at the head -/

/-- At the approval the core moots the round's episode, and `roundMootPassed` keeps its entry. -/
theorem moot_fires :
    (∃ x, find? roundRef opened.table.entries = some x) ∧ roundRef.kind = "round" ∧
      RoundEnded opened approved roundRef ∧
      (find? roundRef (roundMootPassed defaultLimits opened approved).1.table.entries).isSome = true := by
  refine ⟨?_, by decide +kernel, Or.inr ?_, by decide +kernel⟩
  · exact Option.isSome_iff_exists.mp (by decide +kernel)
  · have h : (answer opened approved).any
        (fun f => f.kind == EffectMoot && mootID f.moot == roundRef) = true := by decide +kernel
    obtain ⟨f, hf, hfk⟩ := List.any_eq_true.mp h
    simp only [Bool.and_eq_true, beq_iff_eq] at hfk
    exact ⟨f, hf, hfk.1, hfk.2⟩

theorem moot_passed_breaks_workflow_round_ends : ¬ WorkflowRoundEnds roundMootPassed := by
  intro h
  obtain ⟨⟨x, hx⟩, hk, hend, hsome⟩ := moot_fires
  have hinv : Inv opened.table := workflow_keeps_inv defaultLimits start completed inv_empty
  have hgone := (h defaultLimits opened approved hinv roundRef x hx hk).2 hend
  rw [hgone.1] at hsome
  cases hsome

/-- The control on the same run: the copy ends the entry by the core's round Moot; `roundMootPassed` keeps it. -/
theorem moot_passed_control :
    (find? roundRef (stepWorkflow defaultLimits opened approved).1.table.entries).isNone = true ∧
      (find? roundRef (roundMootPassed defaultLimits opened approved).1.table.entries).isSome = true := by
  decide +kernel

/-- info: 'Daemon.Faults.RouteRound.drop_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms drop_fires
/--
info: 'Daemon.Faults.RouteRound.drop_breaks_workflow_round_opens' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms drop_breaks_workflow_round_opens
/--
info: 'Daemon.Faults.RouteRound.drop_breaks_workflow_obligation_created' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms drop_breaks_workflow_obligation_created
/-- info: 'Daemon.Faults.RouteRound.drop_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms drop_control
/-- info: 'Daemon.Faults.RouteRound.keep_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keep_fires
/--
info: 'Daemon.Faults.RouteRound.keep_answered_breaks_workflow_round_ends' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms keep_answered_breaks_workflow_round_ends
/-- info: 'Daemon.Faults.RouteRound.keep_answered_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keep_answered_control
/-- info: 'Daemon.Faults.RouteRound.moot_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moot_fires
/--
info: 'Daemon.Faults.RouteRound.moot_passed_breaks_workflow_round_ends' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms moot_passed_breaks_workflow_round_ends
/-- info: 'Daemon.Faults.RouteRound.moot_passed_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moot_passed_control

end Daemon.Faults.RouteRound
