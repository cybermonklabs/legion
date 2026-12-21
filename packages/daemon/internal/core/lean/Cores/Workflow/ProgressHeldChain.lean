import Cores.Workflow.Progress

namespace Workflow.Progress.Stalls

instance heldStartExists (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance
instance (s : State) : Decidable (Rows.Contract s) := by unfold Rows.Contract; infer_instance
instance (s : State) : Decidable (OneMerge s) := by unfold OneMerge; infer_instance
instance (s : State) : Decidable (OwesApart s) := by unfold OwesApart; infer_instance
instance (s : State) : Decidable (EntriesBelow s) := by unfold EntriesBelow; infer_instance
instance (s : State) : Decidable (RunsApart s) := by unfold RunsApart; infer_instance
instance (s : State) (o : Owe) : Decidable (StartMatches s o) := by unfold StartMatches; infer_instance
instance (s : State) (e : Event) : Decidable (EventOK s e) := by unfold EventOK; infer_instance
instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance
instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance
instance (P : List (String × Int64)) (s : State) : Decidable (Ledger P s) := by unfold Ledger; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance
instance (s : State) : Decidable (NoHolds s) := by unfold NoHolds; infer_instance
instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance

/-- `Contract` of a concrete state, the needs ranked by `r`: every other part is decided. -/
syntax "contract_dec " term : tactic
macro_rules
  | `(tactic| contract_dec $r) =>
    `(tactic| (unfold Contract; refine ⟨?_, ?_, ?_, ⟨$r, ?_⟩, ?_⟩ <;>
      try unfold MemberContract <;> decide +kernel))

/-- `Inv` of a concrete state, the needs ranked by `r`. -/
syntax "inv_dec " term : tactic
macro_rules
  | `(tactic| inv_dec $r) =>
    `(tactic| (unfold Inv; exact ⟨by contract_dec $r, by decide +kernel, by decide +kernel, by decide +kernel⟩))

theorem idle_other_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hI : Idle t) (hO : ¬ StartOwed s t)
    (hR : ¬ ReportOwed s t) (hA : phaseAt t ≠ Accepting) (hP : phaseAt t ≠ Implementing) (hM : phaseAt t ≠ Merging)
    (h0 : t.«at» ≠ 0) : ¬ NextMove reaches s t := by
  have hs : t.state = TaskRunning := hI.1
  have hw : t.wait = "" := hI.2
  have hnp : t.state ≠ TaskPassed := by rw [hs]; decide +kernel
  have hna : t.wait ≠ WaitAttestation := by rw [hw]; decide +kernel
  intro h
  cases h with
  | owed _ ho => exact hO ho
  | held _ _ hw' => rw [hw] at hw'; exact absurd hw' (by decide +kernel)
  | report _ hr => exact hR hr
  | read ha _ => rcases ha with ha | ha
                 · exact hnp ha
                 · exact hna ha.2
  | join _ hw' => rw [hw] at hw'; exact absurd hw' (by decide +kernel)
  | waitsOn ha _ _ => rcases ha with ha | ha
                      · exact hnp ha
                      · exact hna ha.2
  | notice _ hn _ =>
    cases hn with
    | acceptance _ hp => exact hA hp
    | pullRequestElsewhere _ hp _ => exact hP hp
    | mergedIntoIssueBase _ hp => exact hM hp
    | closeHeld _ hp => exact hM hp
    | pullRequestClosed _ hp => exact hM hp
  | mergeQueued hq => exact hM hq.2.1
  | needsWait hu => exact h0 hu.2.2
  | startReady _ hu => exact h0 hu.2.2


end Workflow.Progress.Stalls

namespace Workflow.Progress.HeldChain

open Stalls

namespace GH

def planS : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

/-- The tester under the planned agent `agent`. -/
def testS (agent : String) : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent }

/-- The checker, joined to the tester before it, under the planned agent `k`. -/
def checkS : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", agent := "k", together := true }

/-- Task `b`'s implementer under the planned agent `x`. -/
def otherS : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "j", implements := true, agent := "x" }

/-- Task `a` at its planner, its tester under `agent` and its checker joined after it; task `b` runs its implementer
under `x`, which the record lists as running. -/
def before (agent : String) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", runningAgentsKnown := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2" },
    tasks := [{ (default : Task) with id := "a", line := [planS, testS agent, checkS], «at» := 1, state := TaskRunning },
              { (default : Task) with id := "b", line := [otherS], «at» := 1, state := TaskRunning }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Planner, claim := "p", entry := 1, given := true },
             { (default : Run) with task := "b", place := 1, role := Implementer, claim := "j", entry := 1,
               given := true }],
    openRuns := [{ generation := 3, task := "a", place := 1, role := Planner, claim := "p", entry := 1,
                   retroOpen := false },
                 { generation := 3, task := "b", place := 1, role := Implementer, claim := "j", entry := 1,
                   retroOpen := false }],
    runningAgents := [{ task := "b", place := 1, agent := "x", claimAgent := "j", childrenHeld := false }] }

/-- The planner's pass of entry 1 at the pull request's head. -/
def plannerPass : Report :=
  { (default : Report) with
    key := "p-1", claim := "p", role := Planner, task := "a", generation := 3, serving := 3, entry := 1,
    commit := "h2", body := "{}", record := "rec", version := 1, session := "s" }

/-- The state the planner's pass leaves: `a` enters its group at the tester. -/
def entered (agent : String) : State := (step (before agent) (NewReport 200 plannerPass)).1

/-- **Reached**: from a state that meets `Inv`, the planner's pass enters `a`'s group; the tester's agent `x` is
busy (`b` runs on it), so the group's first member waits for it in the agent queue and the checker starts: `a` is in
`GroupHeadWaits` and carries no `IdleCarried`. -/
theorem reached :
    Inv (before "x") ∧ GroupHeadWaits (entered "x") ((entered "x").tasks.getD 0 default) ∧
      ¬ IdleCarried (entered "x") ((entered "x").tasks.getD 0 default) := by
  refine ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel⟩

/-- **The control**: the same entry with the tester under a free agent `y`: the first member's start is owed, so `a`
is outside `GroupHeadWaits` and has its move (M1). -/
theorem control (reaches : Notice → Prop) :
    ¬ GroupHeadWaits (entered "y") ((entered "y").tasks.getD 0 default) ∧
      NextMove reaches (entered "y") ((entered "y").tasks.getD 0 default) :=
  ⟨by decide +kernel, NextMove.owed (by decide +kernel) (by decide +kernel)⟩

/-- Task `id` at its tester (place 1) under the planned agent `head` (claim `ch`), its checker joined at place 2
under `member` (claim `cm`). -/
def pair (id head ch member cm : String) : Task :=
  { (default : Task) with
    id, «at» := 1, state := TaskRunning,
    line := [{ (default : LineStep) with phase := Testing, role := Tester, claim := ch, agent := head },
             { (default : LineStep) with
               phase := StepPhase, role := "checker", claim := cm, agent := member, together := true }] }

def tT : Task := pair "t" "A" "ct1" "B" "ct2"
def tU : Task := pair "u" "B" "cu1" "A" "cu2"

/-- The first member's held start of `x`, under `agent` and `claim`, episode `ep`. -/
def headWait (x : Task) (agent claim : String) (ep : Int64) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := x.id, place := 1, role := Tester, claim, agent, claimAgent := claim, episode := ep,
    childrenHeld := false,
    start := { (default : Owe) with task := x.id, place := 1, role := Tester, claim, phase := Testing } }

def occT : AgentOccupant := { task := "t", place := 2, agent := "B", claimAgent := "ct2", childrenHeld := false }
def occU : AgentOccupant := { task := "u", place := 2, agent := "A", claimAgent := "cu2", childrenHeld := false }

/-- `t`'s first member waits for `A`, which `u`'s checker runs on; `u`'s first member waits for `B`, which `t`'s
checker runs on. -/
def cyc : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true, tasks := [tT, tU],
    agentWaiters := [headWait tT "A" "ct1" 1, headWait tU "B" "cu1" 2],
    runningAgents := [occT, occU],
    openRuns := [{ generation := 3, task := "t", place := 2, role := "checker", claim := "ct2", entry := 1,
                   retroOpen := false },
                 { generation := 3, task := "u", place := 2, role := "checker", claim := "cu2", entry := 1,
                   retroOpen := false }] }

/-- **The cycle**: both tasks are in `GroupHeadWaits` and carry no `IdleCarried`, so only a `Carried` widened to admit
`GroupHeadWaits` holds there; each first member's held start is blocked only by the other task's occupant, no earlier
held start blocks either; and neither task has a `NextMove`. -/
theorem cycle (reaches : Notice → Prop) :
    GroupHeadWaits cyc tT ∧ GroupHeadWaits cyc tU ∧ ¬ IdleCarried cyc tT ∧ ¬ IdleCarried cyc tU ∧
      HeldStart cyc tT 0 ∧ HeldStart cyc tU 1 ∧ OccupantHolds cyc 0 occU ∧ OccupantHolds cyc 1 occT ∧
      (∀ a, OccupantHolds cyc 0 a → a = occU) ∧ (∀ a, OccupantHolds cyc 1 a → a = occT) ∧
      (∀ j, ¬ EarlierHolds cyc 0 j) ∧ (∀ j, ¬ EarlierHolds cyc 1 j) ∧
      ¬ NextMove reaches cyc tT ∧ ¬ NextMove reaches cyc tU := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, fun a ha => ?_, fun a ha => ?_, fun j hj => ?_,
    fun j hj => ?_, ?_, ?_⟩
  · have hm : a = occT ∨ a = occU := by simpa [cyc] using ha.1
    rcases hm with rfl | rfl
    · exact absurd ha (by decide +kernel)
    · rfl
  · have hm : a = occT ∨ a = occU := by simpa [cyc] using ha.1
    rcases hm with rfl | rfl
    · rfl
    · exact absurd ha (by decide +kernel)
  · exact Nat.not_lt_zero j hj.1
  · have hj0 : j = 0 := by have := hj.1; omega
    subst hj0
    exact absurd hj (by decide +kernel)
  · exact idle_other_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel)
  · exact idle_other_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel)

end GH

/-- info: 'Workflow.Progress.HeldChain.GH.reached' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GH.reached
/-- info: 'Workflow.Progress.HeldChain.GH.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GH.control
/-- info: 'Workflow.Progress.HeldChain.GH.cycle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GH.cycle

end Workflow.Progress.HeldChain
