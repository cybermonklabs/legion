import Cores.Workflow.Fact
import Cores.Workflow.ProofsBase

namespace Workflow.Faults.StaleAgentReservations

/-! Each plant removes just the reservation write from the entry it exercises. The real event and
its leaf have the same whole output on the fixture, so the plant can copy the leaf without copying
the surrounding settle or hand-off loops. The following agent-available event reads that output
without a reload. Its start of `b` distinguishes the copies. -/

private def rejoinWithoutForget (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if implements t || !ok then
    return st
  let «from» := standing t
  st := mootOwed st (fun o => o.task == t.id) Core.EntrySuperseded
  t := { t with «at» := place, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1, joinAttempt := t.joinAttempt + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := clearRejoinedRound st t place step
  st := (emit st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt, role := step.role, place, phase := step.phase, «from»,
              reason := rejoinReason } }).2
  return st

private def waitMemberWithoutForget (st : Stepping) (t : Task) (place : Int64) (step : LineStep)
    (start : Owe) (since : Core.Time) : Stepping := Id.run do
  let mut st := mootAgentMember st t.id place Core.EntrySuperseded
  let claim := start.claim
  let o : Owe := { (default : Owe) with
    claim, role := step.role, task := t.id, place, phase := step.phase, movedBack := start.movedBack,
    report := start.report, reason := start.reason, failed := start.failed, groupReports := start.groupReports }
  let a := agentOfStep step claim
  let identity : AgentWaitIdentity :=
    { generation := st.s.generation, since, agent := a.planned, claimAgent := a.claim }
  let (id, next) := emit st { (default : Effect) with kind := EffectAwaitAgent, owe := o, agentWait := identity }
  st := next
  let w := waiterOfAwait { (default : Effect) with id, kind := EffectAwaitAgent, owe := o, agentWait := identity }
  st := { st with s.agentWaiters := put st.s.agentWaiters w fun a b =>
    (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode) }
  let opened : Core.Open := { kind := "start", subject := agentWaitSubject st.s.issue w, episode := id,
                              owner := st.s.owner, workLimit := Core.StartBound, «until» := 0 }
  return (emit st { (default : Effect) with kind := EffectOpen, «open» := opened }).2

private def waitingB (line : LineStep) : Task :=
  { (default : Task) with id := "b", «at» := 1, state := TaskRunning, line := [line], wait := WaitAgent }

private def waiterB (line : LineStep) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "b", place := 1, role := line.role, claim := line.claim, since := 100,
    agent := line.agent, claimAgent := line.claim, episode := 7,
    start := { (default : Owe) with task := "b", place := 1, role := line.role, claim := line.claim, phase := line.phase } }

private def aTester : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "c", agent := "x", attests := true }
private def bTester : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "d", agent := "x" }
private def uImplementer : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }
private def attester : AgentOccupant :=
  { task := "a", place := 1, agent := "x", claimAgent := "c", childrenHeld := false }

private def rejoinBefore (prior : Bool) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 7, runningAgentsKnown := true, attests := true,
    tasks := [
      { (default : Task) with
        id := "a", «at» := 1, state := TaskRunning, line := [aTester], needs := ["u"],
        joinedInputs := [{ key := "u", head := "h1" }] },
      waitingB bTester,
      { (default : Task) with id := "u", «at» := 1, state := TaskDone, line := [uImplementer], passedHead := "h2" } ],
    runningAgents := if prior then [attester] else [], agentWaiters := [waiterB bTester] }

private def tester : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "s", agent := "x" }
private def checker : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "checker", claim := "m", agent := "x", together := true }
private def critic : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := "critic", claim := "m", agent := "y" }
private def lead : AgentOccupant :=
  { task := "a", place := 1, agent := "x", claimAgent := "s", childrenHeld := false }
private def member : AgentOccupant :=
  { task := "a", place := 2, agent := "x", claimAgent := "m", childrenHeld := false }
private def group : Task :=
  { (default : Task) with id := "a", «at» := 1, state := TaskRunning, line := [tester, checker] }

private def handBefore (prior : Bool) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 7, runningAgentsKnown := true, tasks := [group, waitingB critic],
    openRuns := [{ (default : OpenRun) with
      task := "a", place := 1, role := Tester, claim := "s", entry := 1, generation := 3 }],
    runningAgents := if prior then [lead, member] else [lead], agentWaiters := [waiterB critic] }

private def handed : Event := NewAwaitAgent 300
  { (default : Owe) with task := "a", place := 1, role := Tester, claim := "s", phase := Testing }
private def checkerStart : Owe := { (default : Owe) with claim := "m" }
private def atEvent (s : State) : Stepping := { s, effects := [], «at» := 300 }
private def available (r : State × List Effect) : State := (step r.1 (NewAgentAvailable 310 3)).1
private def queued (s : State) : List (String × Int64) := s.agentWaiters.map fun w => (w.task, w.place)

def HandsOnB (r : State × List Effect) : Prop := (available r).owed.map (·.task) = ["b"]

/-- A rejoin without the removal still waits for the join, but its old agent alone holds `b`. -/
theorem rejoin_refutes :
    let b := rejoinBefore true
    let good := step b (NewSettle 300)
    let bad := (rejoinWithoutForget (atEvent b) 0).out
    ¬ HandsOnB bad ∧ (bad.1.tasks.getD 0 default).wait = WaitJoin ∧ bad.2 = good.2 ∧
    bad.1.runningAgents = [attester] ∧ queued (available bad) = [("b", 1)] ∧ (available bad).owed = [] := by
  unfold HandsOnB
  decide +kernel

theorem rejoin_control :
    let b := rejoinBefore true
    let good := step b (NewSettle 300)
    HandsOnB good ∧ good.1.runningAgents = [] ∧ queued (available good) = [] ∧
    good = (rejoinAttester (atEvent b) 0).out ∧
    (rejoinWithoutForget (atEvent (rejoinBefore false)) 0).out = step (rejoinBefore false) (NewSettle 300) := by
  unfold HandsOnB
  decide +kernel

/-- A busy checker still queues, but keeping its old claim agent stops `b` from starting. -/
theorem member_wait_refutes :
    let b := handBefore true
    let good := step b handed
    let bad := (waitMemberWithoutForget (atEvent b) group 2 checker checkerStart 300).out
    ¬ HandsOnB bad ∧ queued bad.1 = [("b", 1), ("a", 2)] ∧ queued good.1 = queued bad.1 ∧ bad.2 = good.2 ∧
    bad.1.runningAgents = [lead, member] ∧ queued (available bad) = [("b", 1), ("a", 2)] ∧
    (available bad).owed = [] := by
  unfold HandsOnB
  decide +kernel

theorem member_wait_control :
    let b := handBefore true
    let good := step b handed
    HandsOnB good ∧ good.1.runningAgents = [lead] ∧ queued (available good) = [("a", 2)] ∧
    good = (waitMember (atEvent b) group 2 checker checkerStart 300).out ∧
    (waitMemberWithoutForget (atEvent (handBefore false)) group 2 checker checkerStart 300).out =
      step (handBefore false) handed := by
  unfold HandsOnB
  decide +kernel

/-- info: 'Workflow.Faults.StaleAgentReservations.rejoin_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoin_refutes
/-- info: 'Workflow.Faults.StaleAgentReservations.rejoin_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoin_control
/-- info: 'Workflow.Faults.StaleAgentReservations.member_wait_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_wait_refutes
/-- info: 'Workflow.Faults.StaleAgentReservations.member_wait_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_wait_control

private theorem retired_task_absent (q : Stepping) (id : String) (hk : q.s.runningAgentsKnown = true) :
    ∀ o ∈ (forgetRunningAgent q id).s.runningAgents, o.task ≠ id := by
  unfold forgetRunningAgent
  simp only [hk, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  split
  · intro o ho
    exact bne_iff_ne.mp (List.mem_filter.mp ho).2
  · rename_i hn
    intro o ho he
    exact hn (List.any_eq_true.mpr ⟨o, ho, beq_iff_eq.mpr he⟩)

/-- A rejoin into `WaitJoin` leaves no occupant for that task, including its joined members. -/
theorem actual_rejoin_removes_occupants (x : Stepping) (i : Nat) (hk : x.s.runningAgentsKnown = true)
    (hv : aTaskVerifies x.s.tasks = false)
    (hi : implements (x.s.tasks.getD i default) = false)
    (hs : (stepAt (x.s.tasks.getD i default) (firstAttesting (x.s.tasks.getD i default))).2 = true) :
    ∀ o ∈ (rejoinAttester x i).s.runningAgents, o.task ≠ (x.s.tasks.getD i default).id := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  generalize hT : x.s.tasks.getD i default = T at hi hs ⊢
  generalize hS : stepAt T (firstAttesting T) = p at hs ⊢
  obtain ⟨step, ok⟩ := p
  dsimp only at hs
  subst ok
  simp only [hi, hv, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte, emit, clearRejoinedRound_eq]
  exact retired_task_absent _ _ (by rw [mootOwed_eq]; exact hk)

/-- While a task verifies, the rejoin defers. A new wait clears the attester's occupant (`attest.go:1268`);
an existing wait leaves it alone. Neither branch emits an effect. -/
theorem actual_rejoin_waits_for_verifying (x : Stepping) (i : Nat) (hv : aTaskVerifies x.s.tasks = true)
    (hi : implements (x.s.tasks.getD i default) = false)
    (hs : (stepAt (x.s.tasks.getD i default) (firstAttesting (x.s.tasks.getD i default))).2 = true)
    (hh : holdable (x.s.tasks.getD i default) = true) :
    let out := rejoinAttester x i
    (out.s.tasks.getD i default).wait = WaitVerifying ∧
      out.s.runningAgents = (if (x.s.tasks.getD i default).wait = WaitVerifying then x.s.runningAgents
        else (forgetRunningAgent x (x.s.tasks.getD i default).id).s.runningAgents) ∧
      out.effects = x.effects := by
  have he : rejoinAttester x i = waitVerifying x i := by
    unfold rejoinAttester
    dsimp only [Id.run, pure, bind]
    generalize hT : x.s.tasks.getD i default = T at hi hs ⊢
    generalize hS : stepAt T (firstAttesting T) = p at hs ⊢
    obtain ⟨step, ok⟩ := p
    dsimp only at hs
    subst ok
    simp [hi, hv]
  have hl : i < x.s.tasks.length := by
    rcases Nat.lt_or_ge i x.s.tasks.length with h | h
    · exact h
    · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none h] at hh
      exact absurd hh (by decide)
  have hwritten : ((waitVerifying x i).s.tasks.getD i default).wait = WaitVerifying := by
    rw [waitVerifying_getD_self x i hl, verifyingHeld, if_pos hh]
  dsimp only
  rw [he]
  refine ⟨hwritten, ?_⟩
  by_cases hw : (x.s.tasks.getD i default).wait = WaitVerifying
  · have hskip : skipWaitVerifying (x.s.tasks.getD i default) = true := by
      simp only [skipWaitVerifying, hw, beq_self_eq_true, Bool.or_true]
    have hstay : waitVerifying x i = x := by
      unfold waitVerifying
      rw [if_pos hskip]
    rw [hstay, if_pos hw]
    exact ⟨rfl, rfl⟩
  · rcases waitVerifying_cases x i with h | ⟨-, h⟩
    · rw [h] at hwritten
      exact (hw hwritten).elim
    · rw [h, if_neg hw]
      exact ⟨rfl, rfl⟩

private def rejoinWhileVerifying (verifying : Bool) : State :=
  let s := rejoinBefore true
  let tasks := s.tasks.set 0 { s.tasks.getD 0 default with wait := WaitAttestation }
  let verifier : Task := { (default : Task) with id := "v", state := TaskVerifying }
  { s with tasks := if verifying then tasks ++ [verifier] else tasks }

theorem verifying_defers_rejoin :
    let x := atEvent (rejoinWhileVerifying true)
    let task := x.s.tasks.getD 0 default
    let out := rejoinAttester x 0
    x.s.runningAgentsKnown = true ∧ implements task = false ∧
      (stepAt task (firstAttesting task)).2 = true ∧ aTaskVerifies x.s.tasks = true ∧
      (out.s.tasks.getD 0 default).wait = WaitVerifying ∧
      attester ∈ x.s.runningAgents ∧ attester ∉ out.s.runningAgents ∧ attester.task = task.id := by
  decide +kernel

theorem verifying_deferral_control :
    let x := atEvent (rejoinWhileVerifying false)
    let out := rejoinAttester x 0
    aTaskVerifies x.s.tasks = false ∧ (out.s.tasks.getD 0 default).wait = WaitJoin ∧
      out.s.runningAgents = [] := by
  decide +kernel

/-- A passed task already waiting for verification is not held a second time. -/
theorem already_verifying_wait_control :
    let x := atEvent (rejoinWhileVerifying true)
    let t := { x.s.tasks.getD 0 default with state := TaskPassed, wait := WaitVerifying }
    let b := { x with s.tasks := x.s.tasks.set 0 t }
    t.state = TaskPassed ∧ holdable t = true ∧ aTaskVerifies b.s.tasks = true ∧ implements t = false ∧
      (stepAt t (firstAttesting t)).2 = true ∧ b.s.runningAgents = [attester] ∧
      (forgetRunningAgent b t.id).s.runningAgents = [] ∧ rejoinAttester b 0 = b := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, rfl⟩

/-- Dropping the occupant removal from the actual rejoin leaves an occupant on a task waiting for its join. -/
theorem transition_and_plant :
    let b := rejoinBefore true
    let good := step b (NewSettle 300)
    let bad := (rejoinWithoutForget (atEvent b) 0).out
    b.runningAgents = [attester] ∧
      (good.1.tasks.getD 0 default).wait = WaitJoin ∧ good.1.runningAgents = [] ∧
      bad.1.tasks = good.1.tasks ∧ bad.1.runningAgents = [attester] := by
  decide +kernel

/-- info: 'Workflow.Faults.StaleAgentReservations.actual_rejoin_removes_occupants' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms actual_rejoin_removes_occupants
/--
info: 'Workflow.Faults.StaleAgentReservations.actual_rejoin_waits_for_verifying' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms actual_rejoin_waits_for_verifying
/--
info: 'Workflow.Faults.StaleAgentReservations.verifying_defers_rejoin' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms verifying_defers_rejoin
/--
info: 'Workflow.Faults.StaleAgentReservations.verifying_deferral_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms verifying_deferral_control
/--
info: 'Workflow.Faults.StaleAgentReservations.already_verifying_wait_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms already_verifying_wait_control
/-- info: 'Workflow.Faults.StaleAgentReservations.transition_and_plant' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms transition_and_plant

end Workflow.Faults.StaleAgentReservations

namespace Workflow.Progress

/-- The engine starts a join from place zero, where the task has no running occupant. -/
theorem readyJoin_has_no_occupant (s : State) (i : Nat) (hu : Unstarted (s.tasks.getD i default))
    (hunique : ∀ t ∈ s.tasks, t.id = (s.tasks.getD i default).id → t = s.tasks.getD i default)
    (hocc : ∀ o ∈ s.runningAgents, ∃ t ∈ s.tasks, t.id = o.task ∧
      (Idle t ∧ (stepAt t t.«at»).2 = true ∨ t.state = TaskRunning ∧ t.wait = WaitJoin)) :
    ∀ o ∈ (withTask s i (joinWaiting (s.tasks.getD i default))).runningAgents,
      o.task ≠ (s.tasks.getD i default).id := by
  intro o hmem he
  obtain ⟨t, ht, hid, hs⟩ := hocc o hmem
  rw [hunique t ht (hid.trans he)] at hs
  rcases hs with ⟨_, hst⟩ | ⟨_, hw⟩
  · rw [hu.2.2] at hst
    simp [stepAt, show (0 : Int64) < 1 by decide] at hst
  · rw [hu.2.1] at hw
    exact (show "" ≠ WaitJoin by decide) hw

/-- info: 'Workflow.Progress.readyJoin_has_no_occupant' depends on axioms: [propext] -/
#guard_msgs in #print axioms readyJoin_has_no_occupant

end Workflow.Progress
