import Cores.Workflow.Witnesses.MainGateRoute

/-!
# MainGateStalls: the merge gate that holds a task on main for a task not done (ProgressProof's `mainGate`)

ProgressProof's `r5_stuck` (`scratch/ClosePort/reach/MainGate.lean` in `infra-6532-progress`, kernel-checked on the
copy at `ce14c883`): `t` passed at `h1`, its own head read; the merge task `m`, whose own pull request #12 a person
merged to main, waits for attestation at its review, approved at its pull head `hm`, its evidence of `t` a pass at
`h0`. `m`'s gate waited for `t` to be done (`Attest.lean:835-837` at `1c9a1df9`), `t`'s finish waited for `m`'s pass at
`h1`, which only `m`'s review run again could write, and no rejoin takes a task on main (`Step.lean:476`, `:493`). The
close was a fixpoint and nothing moved.

`todayGate` is `mergeAttested` at `1c9a1df9`: the other tasks first, then the task on main. `oldSettleAttestations` is
the settle of the attestations at `1c9a1df9` with that gate (`oldPassAttested`, `oldMoveOn`, `oldSettlePass`, each the
copy's but for the gate it reads). `stuck` is `mainGate`'s configuration planted on the route of
`Witnesses/MainGateRoute.lean`: its end state with `m` as it stood before fact 4's report, waiting at its review.

- `refutes_gate`: the plant's gate refutes `MainGate.mergeAttested_on_main`'s statement (`StandsOnMainAtGate`) at
  `stuck`: `m` is on main and the plant keeps its gate shut.
- `refutes_settle`: the plant's settle refutes `MainGate.settle_moves_on_main`'s statement (`MovesOnMain`) at `stuck`:
  `m` is on main and waits where its work stands, and the plant's settle ends no step.
- `controls`: at `stuck` the plant's settle leaves the state as it was and is a fixpoint of the plant's pass (today's
  stall), where the copy's settle moves `m` into its merge, takes it, and leaves `t` passed at `h1`. With `m`'s own pull
  request open (not on main) the plant and the copy settle alike, rejoining `m` for its stale evidence, and the copy's
  gate stays shut for `m` there: the rule acts on main alone.
-/

namespace Workflow.Faults.MainGateStalls

open Workflow Workflow.Witnesses.MainGateRoute

/-! ## The planted gate and settle -/

/-- `mergeAttested` at `1c9a1df9`: each other task done or standing as on main first, then the task on main or its own
coverage. -/
def todayGate (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := finishAttested st
  let t := st.s.tasks.getD ti default
  st := queueAttestationRead st st.s t
  for u in st.s.tasks do
    if u.id != t.id && !inputDone u then
      return (false, st)
  return ((onMain t || (passedHeadCurrent st.s t && inputsDone st.s.tasks t && joinedCurrent st.s.tasks t &&
    taskAttested st.s t.id && attesterCovered st.s t && containsAttestationHeads st.s t)), st)

/-- The copy's `passAttested` with `todayGate`. -/
def oldPassAttested (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let mut head := row.commit
    if step.phase == Reviewing && row.decision.state == DecisionApproved then
      head := row.decision.head
    if head == "" && t.pullState != "" then
      head := t.pullHead
    if implemented || !implements t then
      t := { t with passedHead := head }
    t := { t with joinedHead := head }
    changed := true
  if st.s.attests && merges t && lastStep && t.«at» < Int64.ofNat t.line.length then
    st := { st with s.tasks := putTask st.s.tasks ti t }
    let (attested, st') := todayGate st ti
    st := st'
    if !attested then
      return (true, waitAttestation st ti)
    t := st.s.tasks.getD ti default
    changed := t.wait != ""
  if changed then
    t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  return (false, st)

/-- The copy's `moveOn` with `oldPassAttested`. -/
def oldMoveOn (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping :=
    Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := oldPassAttested st ti
  if held then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  if t.«at» + 1 > Int64.ofNat t.line.length then
    t := { t with state := doneState st.s t }
    st := forgetRunningAgent st t.id
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := tellEnded st ended
  else
    t := { t with «at» := t.«at» + 1 }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := enter st t false carried "" ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- The copy's `settlePass` with `oldMoveOn`. -/
def oldSettlePass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && !onMain t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked ||
          t.state == TaskDone && ownEvidenceStale settled t) &&
        (!joinedCurrent settled.tasks t || (t.state == TaskPassed || t.state == TaskDone) && ownEvidenceStale settled t) then
      st := rejoinAttester st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
      continue
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && !onMain t && (rejected || !joinedCurrent settled.tasks t || ownEvidenceStale settled t) then
      st := rejoinAttester st ti
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := oldMoveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                            verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

def oldRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := oldSettlePass st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks then next
    else oldRounds fuel next

/-- The settle of the attestations at `1c9a1df9`, with `todayGate`. -/
def oldSettleAttestations (st : Stepping) : Stepping := oldRounds (st.s.tasks.length + 1) st

/-! ## The statements -/

/-- `MainGate.settle_moves_on_main`'s statement over a settle `p`: it ends the step of every task of its input on main
that waits for attestation where its work stands and whose join is ready after the rerun of the done attesters. -/
def MovesOnMain (p : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∃ m, (p st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      onMain (st.s.tasks.getD j default) = true → SettleAttest.WaitsSettled st.s (st.s.tasks.getD j default) →
      SettleAttest.JoinReady (rerunDone st).s (st.s.tasks.getD j default) →
      SettleAttest.EndsStep st.s (st.s.tasks.getD j default) m

/-- The copy keeps it. -/
theorem rule : MovesOnMain settleAttestations := fun st hN ha hl => MainGate.settle_moves_on_main st hN ha hl

/-! ## `mainGate` planted -/

/-- `mainGate`'s configuration on the route: its end state with `t` passed at `h1`, its own head read, having compared
the inputs it needs now, none (main's `read:t` digest, #9982), as fact 4's report and fact 5 left it on
`infra-6532/main-gate` (on the combined copy that report is refused, `MainGateRoute.fact4_takes_merge`), and `m` as it
stood before fact 4's report, on main, waiting for attestation at its review. -/
def stuck : State :=
  withTask (withTask r5 0 { (r5.tasks.getD 0 default) with
    state := TaskPassed, passedHead := "h1", joinedHead := "h1", joinedInputs := [{ key := "head:t", head := "h1" }],
    readCompared := [], readComparedKnown := true })
    1 (r3.tasks.getD 1 default)

def stuckStep : Stepping := { s := stuck, effects := [], «at» := 600 }

/-- The same with `m`'s own pull request open: not on main. -/
def stuckOpen : State :=
  { withTask stuck 1 { (stuck.tasks.getD 1 default) with pullState := PullRequestOpen } with
    pullRequest := { stuck.pullRequest with state := PullRequestOpen } }

def stuckOpenStep : Stepping := { s := stuckOpen, effects := [], «at» := 600 }

/-- `stuck` is `mainGate`: `t` passed at `h1`, its own head read; `m` on main, waiting for attestation at its review,
approved at `hm`, its work standing, its evidence of `t` the pass at `h0`, its join holding `t` at `h0`. -/
theorem stuck_is_main_gate :
    (stuck.tasks.getD 0 default).state = TaskPassed ∧ (stuck.tasks.getD 0 default).passedHead = "h1" ∧
      ownHeadCovered (stuck.tasks.getD 0 default) = true ∧
      onMain (stuck.tasks.getD 1 default) = true ∧ (stuck.tasks.getD 1 default).wait = WaitAttestation ∧
      (stuck.tasks.getD 1 default).«at» = 1 ∧ SettleAttest.WaitsSettled stuck (stuck.tasks.getD 1 default) ∧
      stuck.evidence = [passH0] ∧ headOf (stuck.tasks.getD 1 default).joinedInputs "t" = "h0" ∧
      (stuck.tasks.map (·.id)).Nodup ∧ stuck.attests = true ∧ stuck.lingers = false := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem controls :
    (oldSettleAttestations stuckStep).s = stuck ∧ (oldSettleAttestations stuckStep).effects = [] ∧
      (oldSettlePass (oldSettleAttestations stuckStep)).s = stuck ∧
      (oldSettlePass (oldSettleAttestations stuckStep)).effects = [] ∧
      ((settleAttestations stuckStep).s.tasks.getD 1 default).state = TaskVerifying ∧
      (settleAttestations stuckStep).effects.any (fun e => e.kind == EffectTakeMerge && e.merge.number == 12) = true ∧
      ((settleAttestations stuckStep).s.tasks.getD 0 default).state = TaskPassed ∧
      ((settleAttestations stuckStep).s.tasks.getD 0 default).passedHead = "h1" ∧
      (oldSettleAttestations stuckOpenStep).s = (settleAttestations stuckOpenStep).s ∧
      (oldSettleAttestations stuckOpenStep).effects = (settleAttestations stuckOpenStep).effects ∧
      ((settleAttestations stuckOpenStep).s.tasks.getD 1 default).wait = WaitJoin ∧
      (mergeAttested stuckOpenStep 1).1 = false := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- The plant's gate keeps `m`'s gate shut though `m` is on main. -/
theorem refutes_gate : ¬ MainGate.StandsOnMainAtGate todayGate := by
  intro h
  have hm : onMain ((finishAttested stuckStep).s.tasks.getD 1 default) = true := by decide +kernel
  have hg := h stuckStep 1 hm
  have hs : (todayGate stuckStep 1).1 = false := by decide +kernel
  rw [hs] at hg
  exact absurd hg (by decide)

/-- The plant's settle ends no step of `m`, on main and waiting where its work stands. -/
theorem refutes_settle : ¬ MovesOnMain oldSettleAttestations := by
  intro h
  obtain ⟨-, -, -, hm, -, -, hws, -, -, hN, ha, hl⟩ := stuck_is_main_gate
  obtain ⟨m, hm', hall⟩ := h stuckStep hN ha hl
  obtain ⟨f, hf, -⟩ := hall 1 (by decide +kernel) hm hws (by unfold SettleAttest.JoinReady; decide +kernel)
  have he : m = [] := by
    have h0 : (oldSettleAttestations stuckStep).effects = [] := controls.2.1
    rw [h0] at hm'
    exact (List.append_eq_nil_iff.mp hm'.symm).2
  rw [he] at hf
  cases hf

/-- info: 'Workflow.Faults.MainGateStalls.rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule
/-- info: 'Workflow.Faults.MainGateStalls.stuck_is_main_gate' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stuck_is_main_gate
/-- info: 'Workflow.Faults.MainGateStalls.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.MainGateStalls.refutes_gate' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_gate
/-- info: 'Workflow.Faults.MainGateStalls.refutes_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_settle

end Workflow.Faults.MainGateStalls
