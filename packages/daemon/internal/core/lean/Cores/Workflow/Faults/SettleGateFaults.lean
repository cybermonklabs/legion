import Cores.Workflow.SettleAttest

/-!
# Three settles of the attestations that move a task wrongly, each refuted by `settle_moves`' rule

doc.go lines 553 and 562-569: a task that waits for attestation at a step whose work stands moves on where the merge's
gate is not read or opens, and waits for attestation where it is read and shut; a move on leaves its place (lines
551-557). Each settle below is one pass of the copy's settle (`settlePass`, which `settleAttestations` repeats until a
pass changes nothing) with its move changed:

- `holdsOpen` holds the task wherever the gate is read, open or shut; on `gateOpenCase` the rule ends `m`'s step.
- `ignoresGate` moves the task on without reading the gate; on `gateCase` the rule keeps `m` waiting.
- `endsInPlace` writes the step's `end_step` and leaves the task where it was; on `soloCase` the rule moves `x` past
  its last place, waiting for nothing.
-/

namespace Workflow.Faults.SettleGateFaults

open Workflow SettleFrame SettleAttest

/-- The copy's loop body (at c2101c3a) with its move on `move`, which takes the approval the move binds (the approved
head, or "", and the pull request of the selected run, as `moveOnWithApproval` takes them). -/
def body (move : Stepping → Nat → Task → Handoff → Notice → StepRecord → String → Int64 → Stepping) (settled : State)
    (t : Task) (st : Stepping) : Id (ForInStep Stepping) := do
  let (ti, _) := taskIndex st.s.tasks t.id
  let (_, ready) := joinInputs settled.tasks t
  if !implements t && ready &&
      (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
      !joinedCurrent settled.tasks t && t.«at» != 0 then
    return .yield (rejoinAttester st ti)
  let (step, ok) := stepAt t t.«at»
  if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
    return .yield st
  let row := rowAt st.s.rows t.id t.«at» step.role
  if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
    if !implements t && t.joinedHead == "" && !(latestRunAt settled.runs t.id (firstAttesting t)).2 then
      return .yield (rejoinAttester st ti true)
    return .yield st
  let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
  if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t) then
    return .yield (rejoinAttester st ti)
  if step.phase == Reviewing && !onMain t &&
      !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
        (!row.decision.person || row.commit != "" || row.record != "")) then
    return .yield st
  if step.phase == Merging && !t.reruns.isEmpty then
    return .yield st
  let (word, writer) := handoffOf step.phase
  let word := if writer != row.role then "" else word
  let (entry, ran) := entryRun st.s.runs t.id t.«at» step.role
  let (ended, worked) := endingOf st.s t step.phase row entry
  let pull := if ran then entry.pullRequest else t.pullNumber
  let approvedHead :=
    if step.phase == Reviewing && !rejected && row.decision.state == DecisionApproved && pull > 0 then row.decision.head
    else ""
  return .yield (move st ti t { word, version := row.version, role := row.role, session := row.session,
                                head := row.commit, verdict := row.verdict, summary := row.summary,
                                body := row.report } ended worked approvedHead pull)

/-- The settle's pass (`settlePass`) with its move on `move`. -/
def settleWith (move : Stepping → Nat → Task → Handoff → Notice → StepRecord → String → Int64 → Stepping)
    (st : Stepping) : Stepping :=
  if (!st.s.attests || st.s.lingers) = true then st
  else Id.run (forIn (finishAttested st).s.tasks (finishAttested st) (body move (finishAttested st).s))

/-- Holds the task wherever the merge's gate is read. -/
def holdsOpen (st : Stepping) (ti : Nat) (t : Task) (c : Handoff) (n : Notice) (w : StepRecord) (head : String)
    (pull : Int64) : Stepping :=
  if (merges t && lastStepOf t) = true then st else moveOnWithApproval st ti c n w head pull

/-- `moveOn` with the pass let through and its wait left, the gate never read. -/
def ignoresGate (st : Stepping) (ti : Nat) (_ : Task) (carried : Handoff) (ended : Notice) (worked : StepRecord)
    (_ : String) (_ : Int64) : Stepping := Id.run do
  let mut t := st.s.tasks.getD ti default
  t := { t with wait := "" }
  let mut st := { st with s.tasks := putTask st.s.tasks ti t }
  if t.«at» + 1 > Int64.ofNat t.line.length then
    t := { t with state := doneState st.s t }
    st := forgetRunningAgent st t.id
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := tellEnded st ended
  else
    t := { t with «at» := t.«at» + 1 }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := enter st t false carried "" ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultPassed } }).2
  return st

/-- Writes the step's `end_step` and leaves the task where it was. -/
def endsInPlace (st : Stepping) (_ : Nat) (_ : Task) (_ : Handoff) (_ : Notice) (worked : StepRecord) (_ : String)
    (_ : Int64) : Stepping :=
  (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultPassed } }).2

/-- `settle_rule`'s conclusion for the settle's pass `settle`: the copy's settle repeats the pass, and the rule states
each pass, so `copy_settles` reads the pass. -/
def Settles (settle : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∃ m, (settle st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      AttestRule st j ((settle st).s.tasks.getD j default) m

theorem copy_settles : Settles settlePass := fun st hN ha hl => settle_rule st hN ha hl

/-- On `gateOpenCase` the gate opens at `m`'s move, so the rule ends its step; `holdsOpen` writes no `end_step`. -/
theorem holdsOpen_refuted : ¬ Settles (settleWith holdsOpen) := by
  intro h
  obtain ⟨m, hm, hj⟩ := h gateOpenCase (by decide) rfl rfl
  have h1 := hj 0 (by decide)
  unfold AttestRule at h1
  obtain ⟨-, -, h3, -⟩ := h1
  obtain ⟨⟨f, hf, hk, ht, -⟩, -⟩ := h3 (by decide +kernel) (Or.inr (by decide +kernel))
  have hn : (settleWith holdsOpen gateOpenCase).effects.any
      (fun f => f.kind == EffectEndStep && f.step.task == "m") = false := by decide +kernel
  rw [hm, show gateOpenCase.effects = [] from rfl, List.nil_append] at hn
  have := List.any_eq_false.mp hn f hf
  simp only [hk, ht, beq_self_eq_true, Bool.true_and] at this
  exact this (by decide)

/-- On `gateCase` the gate is read and shut at `m`'s move, so the rule keeps `m` waiting for attestation;
`ignoresGate` moves it on. -/
theorem ignoresGate_refuted : ¬ Settles (settleWith ignoresGate) := by
  intro h
  obtain ⟨m, -, hj⟩ := h gateCase (by decide) rfl rfl
  have h1 := hj 0 (by decide)
  unfold AttestRule at h1
  obtain ⟨-, -, -, h4, -⟩ := h1
  have hw := (h4 (by decide +kernel) (by decide +kernel) (by decide +kernel)).1
  have hn : ((settleWith ignoresGate gateCase).s.tasks.getD 0 default).wait ≠ WaitAttestation := by decide +kernel
  exact hn hw

/-- On `soloCase` no gate is read and `x` stands at its last place, so the rule moves it past, waiting for nothing;
`endsInPlace` leaves it waiting for attestation. -/
theorem endsInPlace_refuted : ¬ Settles (settleWith endsInPlace) := by
  intro h
  obtain ⟨m, hm, hj⟩ := h soloCase (by decide) rfl rfl
  have h1 := hj 0 (by decide)
  unfold AttestRule at h1
  obtain ⟨-, -, h3, -⟩ := h1
  obtain ⟨-, hmv⟩ := h3 (by decide +kernel) (Or.inl (by decide +kernel))
  have hw := movedOn_last_wait hmv (by decide +kernel)
  have hn : ((settleWith endsInPlace soloCase).s.tasks.getD 0 default).wait = WaitAttestation := by decide +kernel
  rw [hn] at hw
  exact absurd hw (by decide)

/-- info: 'Workflow.Faults.SettleGateFaults.holdsOpen_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holdsOpen_refuted
/--
info: 'Workflow.Faults.SettleGateFaults.ignoresGate_refuted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ignoresGate_refuted
/--
info: 'Workflow.Faults.SettleGateFaults.endsInPlace_refuted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms endsInPlace_refuted

end Workflow.Faults.SettleGateFaults
