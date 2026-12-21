import Cores.Workflow.Step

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

end Workflow.Faults.StaleAgentReservations
