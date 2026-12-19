import Cores.Workflow.Faults.StaleEvidenceStalls

/-!
# FinishedAttesterUncovered: the settle that does not rerun a done attester whose evidence is stale

LEGION's decision of 2026-12-18 08:34Z (INFRA-3570, #10082, item 4 of ProgressProof's sheet of the exclusions nothing
removed, dispatch://INFRA-6532/artifact/progress-open-exclusions-2026-12-18-md): the stale-evidence rerun of 07:39Z
covers done attesters too. ProgressProof's state `testerFinished` (`ProgressCloseCx.lean` on `infra-6532/progress-wip`,
`cx_finishedAttesterUncovered`), ported here onto the copy:

- `a` implements, passed again at `h1`, the read of its own head standing.
- `b`, its tester (one test step that attests, needs `a`), is done; its join holds `a` at `h0`, and its evidence is a pass
  of `a` at `h0`.

The route to it, read from the code by ProgressProof: `b` finishes once `a` is done; a later failure that names `a`
(the merge's review rejecting it: `returnAttested`, then `returnInputs`, whose `revocable` takes a done task) returns
`a` to its implementation, and `a` passes again at a new head. Before the decision no pass rejoined the done `b`, so
`a`'s finish waited for `b`'s cover of `a` at `h1` that only `b`'s step, run again, writes: no next move.

`widenedSettlePass` is the settle's pass of LEGION's 07:39Z rule without done attesters (`Step.lean` at
`infra-6532/stale-evidence` 03ee2f3c), repeated as `settleRounds` repeats the copy's pass: the settle without the
rerun of the done attesters. The rule, `RejoinsStale` (`StaleEvidenceStalls.lean`, reading done attesters under guard (a)
of 15:08Z), holds of the copy (`StaleEvidenceStalls.rejoin_rule`) and fails for the widened settle at `testerFinished`
(`refutes`). `controls`: there the copy rejoins `b`, its join asked, where the widened settle leaves every task as it was
(`facts`); with `b`'s evidence a pass of `a` at `h1` the copy rejoins nothing, and `a` is done.
-/

namespace Workflow.Faults.FinishedAttesterUncovered

open Workflow Workflow.SettleAttest Workflow.StaleEvidence Workflow.Faults.StaleEvidenceStalls

/-! ## The planted settle -/

/-- The settle's pass of LEGION's 07:39Z rule: a done attester is never rejoined. -/
def widenedSettlePass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && !onMain t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        (!joinedCurrent settled.tasks t || t.state == TaskPassed && ownEvidenceStale settled t) then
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
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

/-- The settle of the 07:39Z rule: its pass repeated until a pass changes nothing, as `settleRounds` repeats the copy's. -/
def widenedRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := widenedSettlePass st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks then next
    else widenedRounds fuel next

def widenedSettleAttestations (st : Stepping) : Stepping := widenedRounds (st.s.tasks.length + 1) st

/-! ## ProgressProof's state -/

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true }

/-- `a` implements and passed again at `h1`, its own head read, having compared the inputs it needs now, none (main's
`read:a` digest, #9982). -/
def inputAgain : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:a", head := "h1" }], readComparedKnown := true }

/-- `b`, `a`'s tester, done; its join holds `a` at `h0`. -/
def doneTester : Task :=
  { (default : Task) with
    id := "b", line := [testStep], «at» := 1, state := TaskDone, needs := ["a"], passedHead := "hb", joinedHead := "hb",
    joinedInputs := [{ key := "a", head := "h0" }] }

/-- `b`'s evidence: a pass of `a` at `h0`, read at `r0`. -/
def oldPass : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "b", position := 1, sourceHead := "h0", readHead := "r0", verdict := VerdictPass }

def testerFinished : State :=
  { (default : State) with
    attests := true, tasks := [inputAgain, doneTester], runningAgentsKnown := true, evidence := [oldPass] }

/-- The control: `b`'s evidence a pass of `a` at `h1`. -/
def testerCurrent : State := { testerFinished with evidence := [{ oldPass with sourceHead := "h1" }] }

theorem facts :
    (testerFinished.tasks.map (·.id)).Nodup ∧ testerFinished.attests = true ∧ testerFinished.lingers = false ∧
      implements (testerFinished.tasks.getD 1 default) = false ∧
      onMain (testerFinished.tasks.getD 1 default) = false ∧
      JoinReady testerFinished (testerFinished.tasks.getD 1 default) ∧
      (testerFinished.tasks.getD 1 default).state = TaskDone ∧
      ownEvidenceStale testerFinished (testerFinished.tasks.getD 1 default) = true ∧
      (stepAt (testerFinished.tasks.getD 1 default) (firstAttesting (testerFinished.tasks.getD 1 default))).2 = true ∧
      (widenedSettleAttestations (at300 testerFinished)).s.tasks = testerFinished.tasks ∧
      (widenedSettleAttestations (at300 testerFinished)).effects = [] ∧
      testerFinished.outOfWorkflow = false ∧ (∀ u ∈ testerFinished.tasks, u.state ≠ TaskVerifying) := by
  decide +kernel

/-- The controls: at `testerFinished` the copy rejoins `b`, its join asked, where the widened settle leaves every task as
it was (`facts`); with `b`'s evidence a pass of `a` at `h1`, `b` holds no stale evidence, the copy rejoins nothing, and
`a` is done. -/
theorem controls :
    (settleAttestations (at300 testerFinished)).s.tasks.getD 1 default = Rejoined (testerFinished.tasks.getD 1 default) ∧
      (settleAttestations (at300 testerFinished)).effects.map (·.kind) = [EffectJoin] ∧
      (settleAttestations (at300 testerFinished)).s.tasks.getD 0 default = inputAgain ∧
      ownEvidenceStale testerCurrent (testerCurrent.tasks.getD 1 default) = false ∧
      (settleAttestations (at300 testerCurrent)).s.tasks.getD 1 default = doneTester ∧
      ((settleAttestations (at300 testerCurrent)).effects.map (·.kind)).contains EffectJoin = false ∧
      ((settleAttestations (at300 testerCurrent)).s.tasks.getD 0 default).state = TaskDone := by
  decide +kernel

/-- The widened settle asks no join where the done `b` holds a pass of `a` at `h0` and `a` passed at `h1`: it breaks the
rule. -/
theorem refutes : ¬ RejoinsStale widenedSettleAttestations := by
  intro h
  obtain ⟨hN, ha, hl, hi, -, hj, hd, hs, hok, -, he, ho, hv⟩ := facts
  obtain ⟨m, hm', f, hf, -⟩ := h (at300 testerFinished) hN ha hl 1 (by decide) hi
    ((ownEvidenceStale_iff _ _).mp hs) hok (Or.inr ⟨hd, hj, ho, hv⟩)
  have hm0 : m = [] := by
    rw [he] at hm'
    simpa [at300] using hm'.symm
  rw [hm0] at hf
  cases hf

/-- info: 'Workflow.Faults.FinishedAttesterUncovered.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/--
info: 'Workflow.Faults.FinishedAttesterUncovered.controls' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms controls
/--
info: 'Workflow.Faults.FinishedAttesterUncovered.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes

end Workflow.Faults.FinishedAttesterUncovered
