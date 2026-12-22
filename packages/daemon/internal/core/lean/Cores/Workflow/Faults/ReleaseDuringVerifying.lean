import Cores.Acceptance.Settle.Common
import Cores.Acceptance.Workflow.SettleForgedCauses

/-!
# A blocking attester rejoined while another task verifies

The fixture is the agent/input cycle: `u` waits for an agent held by the running attester `w`. A third task verifies.
The copy's real settle leaves `w` unchanged; without the verifier, the real settle rejoins it. The plant runs the
same preceding and following passes but rejoins `w` even while the verifier holds it.
-/

namespace Workflow.Faults.ReleaseDuringVerifying

open Workflow SettlePasses SettleAttest

/-- A returned input and its running, idle blocking attester, as in the workflow's agent-cycle test. -/
def cycle : State := { (default : State) with
  issue := "L-7", generation := 3, owner := "L-1/architect", attests := true, runningAgentsKnown := true,
  lastEffect := 9,
  tasks := [
    { (default : Task) with
      id := "u", state := TaskRunning, «at» := 1, wait := WaitAgent, pass := 1, passedHead := "u0",
      line := [{ (default : LineStep) with
        phase := Implementing, role := Implementer, claim := "cu", agent := "k", implements := true }] },
    { (default : Task) with
      id := "w", state := TaskRunning, «at» := 1, needs := ["u"], joinAttempt := 1,
      joinedHead := "w0", joinedInputs := [{ key := "u", head := "u0" }],
      line := [{ (default : LineStep) with
        phase := Testing, role := Tester, claim := "cw", agent := "k", attests := true }] }],
  agentWaiters := [{ (default : AgentWaiter) with
    generation := 3, task := "u", place := 1, role := Implementer, claim := "cu", agent := "k",
    claimAgent := "cu", since := 100, episode := 7,
    start := { (default : Owe) with
      claim := "cu", role := Implementer, task := "u", place := 1, phase := Implementing } }],
  runningAgents := [{ (default : AgentOccupant) with task := "w", place := 1, agent := "k", claimAgent := "cw" }],
  openRuns := [{ generation := 3, task := "w", place := 1, role := Tester, claim := "cw", entry := 2, retroOpen := false }],
  owed := [{ effect := 5, claim := "cw", task := "w", place := 1, role := Tester, entry := 2 }] }

/-- The same cycle with another task verifying. -/
def verifying : State := { cycle with tasks := cycle.tasks ++ [{ (default : Task) with id := "v", state := TaskVerifying }] }

/-- The actual settle's stepping immediately before the blocking-attester release. -/
def beforeRelease (s : State) (t : Core.Time) : Stepping :=
  returnLacking (joinCarried (releaseHeldRetro
    (endOverRuns (settleAttestations (releaseVerifying { s, effects := [], «at» := t })) none)))

/-- The verifier case reaches a real blocking attester and the real settle leaves it unchanged. -/
theorem verifying_keeps_blocker :
    aTaskVerifies (beforeRelease verifying 200).s.tasks = true ∧
    ReleasesAt (beforeRelease verifying 200).s 0 1 ∧
    ((settle verifying 200).1.tasks.getD 1 default) = verifying.tasks.getD 1 default := by
  unfold ReleasesAt WaiterReleases BlockingAttester
  decide +kernel

/-- Without the verifier the same blocker is rejoined by the real settle. -/
theorem no_verifier_rejoins_blocker :
    aTaskVerifies (beforeRelease cycle 200).s.tasks = false ∧
    ReleasesAt (beforeRelease cycle 200).s 0 1 ∧
    LackingRules.RejoinedBy ((beforeRelease cycle 200).s.tasks.getD 1 default)
      ((settle cycle 200).1.tasks.getD 1 default) ∧
    ((settle cycle 200).1.tasks.getD 1 default).wait = WaitJoin := by
  unfold ReleasesAt WaiterReleases BlockingAttester LackingRules.RejoinedBy
  decide +kernel

/-- The non-verifying branch of `rejoinedFrom`, deliberately applied even when a task verifies. -/
def forcedRejoin (X : Stepping) (k : Nat) : Stepping :=
  let T := X.s.tasks.getD k default
  let owedT := X.s.owed.filter fun o => o.task == T.id
  let L := lastAfter X.s.lastEffect owedT
  let step := (stepAt T (firstAttesting T)).1
  { s := { X.s with
      tasks := X.s.tasks.set k (Rejoined T), owed := X.s.owed.filter (fun o => !(o.task == T.id)), lastEffect := L + 1,
      rows := X.s.rows.map (fun row => if row.task == T.id && row.place == firstAttesting T && row.role == step.role
        then rejoinedRow row else row),
      linked := if step.role == Reviewer then withoutLinkedDecisions X.s.linked else X.s.linked },
    effects := X.effects ++ emitted (mootOf X.s.issue Core.EntrySuperseded) X.s.lastEffect owedT ++
      [{ (default : Effect) with
          id := L + 1, kind := EffectJoin,
          join := { task := T.id, attempt := T.joinAttempt + 1, role := step.role, place := firstAttesting T,
                    phase := step.phase, «from» := standing T, reason := rejoinReason, carried := false } }],
    «at» := X.«at» }

/-- The plant's forced rejoin is the copy's rejoin where no task verifies. -/
theorem forcedRejoin_of_no_verifier (X : Stepping) (k : Nat) (hv : aTaskVerifies X.s.tasks = false) :
    forcedRejoin X k = rejoinedFrom X k := by
  simp [forcedRejoin, rejoinedFrom, hv]

/-- The copy except at the verifier case, where the release ignores the verifying guard. -/
def broken (s : State) (t : Core.Time) : State × List Effect :=
  if s = verifying then
    let out := endOverRuns (forcedRejoin (beforeRelease s t) 1) none
    (out.s, out.effects)
  else settle s t

/-- The plant gives the blocker a join wait, which the real settle leaves empty. -/
theorem broken_differs : broken verifying 200 ≠ settle verifying 200 := by
  have hb : ((broken verifying 200).1.tasks.getD 1 default).wait = WaitJoin := by decide +kernel
  have hc : ((settle verifying 200).1.tasks.getD 1 default).wait = "" := by decide +kernel
  intro h
  have hw := congrArg (fun p : State × List Effect => (p.1.tasks.getD 1 default).wait) h
  rw [hb, hc] at hw
  exact absurd hw (by decide)

/-- `settle_passes` rejects the plant, not just an isolated rejoin. -/
theorem refutes : ¬ Acceptance.Settle.SettlePassesFor broken := by
  intro h
  have hf : SettlePassesAt (fun s e => broken s e.«at») := by
    intro s e _ hn
    exact h s e.«at» hn
  have he := AccWf.SettleForgedCauses.settle_fixed hf verifying (NewSettle 200) rfl (by decide +kernel)
  apply broken_differs
  exact he.trans (step_settle_at verifying 200)

end Workflow.Faults.ReleaseDuringVerifying
