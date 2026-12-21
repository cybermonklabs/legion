import Cores.Workflow.ProgressClose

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
      (try unfold MemberContract) <;> decide +kernel))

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

open Close Stalls
def MemberWait (s : State) (k : Nat) : Prop :=
  (taskIndex s.tasks (s.agentWaiters.getD k default).task).2 = true ∧
    (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD k default).task).1 default).state = TaskRunning ∧
    memberStanding (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD k default).task).1 default)
      (s.agentWaiters.getD k default).place = true

instance (s : State) (k : Nat) : Decidable (MemberWait s k) := by unfold MemberWait; infer_instance


namespace MW

def stepP : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }
def stepT : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "k" }
/-- The checker at place 3, joined to the tester (`together`), of agent `k`. -/
def stepC (together : Bool) : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", agent := "k", together }
def stepX : LineStep := { (default : LineStep) with phase := Implementing, role := Implementer, claim := "x", agent := "k" }

/-- Task `a` stands at its group's first member (the tester), waiting for nothing; the checker is joined when
`together`. -/
def a (together : Bool) : Task :=
  { (default : Task) with id := "a", line := [stepP, stepT, stepC together], «at» := 2, state := TaskRunning }
/-- Task `b` waits for its agent `k` at its one step. -/
def b : Task := { (default : Task) with id := "b", line := [stepX], «at» := 1, state := TaskRunning, wait := WaitAgent }

/-- The held start of `task` at `place` on `step`, episode `ep`, recording the step's agents. -/
def waitOf (task : String) (place : Int64) (step : LineStep) (ep : Int64) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task, place, role := step.role, claim := step.claim, agent := step.agent,
    claimAgent := step.claim, episode := ep, childrenHeld := false,
    start := { (default : Owe) with task, place, role := step.role, claim := step.claim, phase := step.phase } }

/-- `a`'s checker waits for `k` first (index 0), `b` behind it (index 1); no step runs under `k`. -/
def st (together : Bool) : State :=
  { (default : State) with
    issue := "LEG-1", generation := 3, tasks := [a together, b], runningAgentsKnown := true,
    agentWaiters := [waitOf "a" 3 (stepC together) 1, waitOf "b" 1 stepX 2] }

/-- CHECK's counterexample to the old `chain_ends`: every held start is blocked (`b`'s by `a`'s member wait, earlier
in the queue) and every held start is the core's own, yet no running step holds `k`, so the old conclusion fails; the
chain ends at `a`'s member wait. -/
theorem witness :
    HeldBlocked (st true) ∧ (∀ w ∈ (st true).agentWaiters, w.episode ≠ 0) ∧ HeldStart (st true) b 1 ∧
      ¬ (∃ k ≤ 1, ∃ o, OccupantHolds (st true) k o) ∧ MemberWait (st true) 0 := by
  refine ⟨?_, by decide +kernel, by decide +kernel, ?_, by decide +kernel⟩
  · intro t ht _ hw i hh
    have hl : (st true).agentWaiters.length = 2 := rfl
    have hi := hh.1
    have ht' : t = a true ∨ t = b := by simpa [st] using ht
    rcases (by omega : i = 0 ∨ i = 1) with rfl | rfl
    · rcases ht' with rfl | rfl
      · exact absurd hw (by decide +kernel)
      · exact absurd hh.2.1 (by decide +kernel)
    · exact Or.inr ⟨0, by decide +kernel⟩
  · rintro ⟨k, -, o, ho⟩
    have h1 : o ∈ (st true).runningAgents := ho.1
    have hnil : (st true).runningAgents = [] := rfl
    rw [hnil] at h1
    simp at h1

/-- The control: with `a` in no group, its checker's wait is not kept (`EntrySuperseded`) and is no member's wait, so
the chain never ends there and the old conclusion is all `chain_ends` can give. -/
theorem control :
    invalidAgentWait (st false) ((st false).agentWaiters.getD 0 default) = Core.EntrySuperseded ∧
      ¬ MemberWait (st false) 0 := by
  decide +kernel

end MW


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
    runs := [
      { (default : Run) with task := "a", place := 1, role := Planner, claim := "p", entry := 1, given := true },
      { (default : Run) with
        task := "b", place := 1, role := Implementer, claim := "j", entry := 1, given := true }],
    openRuns := [
      { generation := 3, task := "a", place := 1, role := Planner, claim := "p", entry := 1, retroOpen := false },
      { generation := 3, task := "b", place := 1, role := Implementer, claim := "j", entry := 1, retroOpen := false }],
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

/-- The running snapshot's order when each task had only its own place. -/
def TaskOnlyOrder (s : State) : Prop := s.runningAgents.Pairwise (fun a b => a.task < b.task)

instance (s : State) : Decidable (TaskOnlyOrder s) := by unfold TaskOnlyOrder; infer_instance

/-- On a plan with no joins, the loader's place contract makes the two snapshot orders agree. -/
theorem occupants_no_joins {s : State} (hj : NoJoinedLines s) (hn : (s.tasks.map (·.id)).Nodup)
    (hp : ∀ o ∈ s.runningAgents, ∀ t ∈ s.tasks, t.id = o.task →
      o.place = t.«at» ∨ memberStanding t o.place = true) :
    Occupants s ↔ TaskOnlyOrder s ∧
      (∀ a ∈ s.runningAgents, ∃ t ∈ s.tasks, t.id = a.task ∧
        (Idle t ∧ (stepAt t t.«at»).2 = true ∨ t.state = TaskRunning ∧ t.wait = WaitJoin)) := by
  constructor
  · intro h
    refine ⟨h.1.imp_of_mem (fun {a b} ha hb hab => ?_), h.2⟩
    rcases hab with hlt | ⟨hid, hlt⟩
    · exact hlt
    · obtain ⟨ta, hta, haid, -⟩ := h.2 a ha
      obtain ⟨tb, htb, hbid, -⟩ := h.2 b hb
      have ht : ta = tb := C5Frames.eq_of_ids_nodup hn hta htb (haid.trans (hid.trans hbid.symm))
      have hown : ∀ o ∈ s.runningAgents, ∀ t ∈ s.tasks, t.id = o.task → o.place = t.«at» := by
        intro o ho t hm he
        rcases hp o ho t hm he with he | hm'
        · exact he
        · have hg := (memberStanding_parts hm').2.2.1
          rw [grouped_no_joins t (hj t hm)] at hg
          cases hg
      rw [hown a ha ta hta haid, hown b hb tb htb hbid, ht] at hlt
      exact (Int64.lt_irrefl hlt).elim
  · intro h
    exact ⟨h.1.imp (fun h => Or.inl h), h.2⟩

/-- info: 'Workflow.Progress.HeldChain.occupants_no_joins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms occupants_no_joins

namespace MemberRelease

def first : LineStep := GH.testS "x"

def later (joined : Bool) : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r", agent := "y", together := joined }

def before (joined : Bool) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 1, runningAgentsKnown := true,
    tasks := [{ (default : Task) with id := "a", state := TaskRunning, «at» := 1, line := [first, later joined] }],
    agentWaiters := [MW.waitOf "a" 2 (later joined) 1],
    runningAgents := [{ task := "a", place := 1, agent := "x", claimAgent := "t", childrenHeld := false }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Tester, claim := "t", entry := 1, given := true }],
    openRuns := [
      { generation := 3, task := "a", place := 1, role := Tester, claim := "t", entry := 1, retroOpen := false }],
    rows := [{ (default : Row) with task := "a", place := 2, role := Reviewer, decision.state := "approved" }] }

def available : Event := NewAgentAvailable 300 3

/-- The reviewer starts beside the tester, so task-only occupant order and the old row frame both fail. -/
theorem witness :
    Inv (before true) ∧ EventOK (before true) available ∧ IdsPositive (step (before true) available).2 ∧
    ((step (before true) available).1.runningAgents.map (·.task) = ["a", "a"]) ∧
    Occupants (step (before true) available).1 ∧ ¬ TaskOnlyOrder (step (before true) available).1 ∧
    rowOf (step (before true) available).1.rows "a" 2 Reviewer ≠ rowOf (before true).rows "a" 2 Reviewer := by
  exact ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

/-- Without the join, that wait is stale. The tester stays the only occupant and the review row is unchanged. -/
theorem control :
    Inv (before false) ∧ Occupants (step (before false) available).1 ∧
    (step (before false) available).1.runningAgents = (before false).runningAgents ∧
    TaskOnlyOrder (step (before false) available).1 ∧
    (step (before false) available).1.rows = (before false).rows := by
  exact ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- `AgentAvailable` cannot keep the task-only occupant invariant under the old premises. -/
theorem refutes : ¬ (∀ s, Inv s → TaskOnlyOrder s → EventOK s available → IdsPositive (step s available).2 →
    TaskOnlyOrder (step s available).1) := by
  intro h
  obtain ⟨hi, hok, hp, -, -, hnot, -⟩ := witness
  exact hnot (h (before true) hi (by decide +kernel) hok hp)

/-- The engine can write both joined members in its sorted running snapshot. The task-only order would reject it. -/
theorem snapshot_witness :
    let s := (step (before true) available).1
    SnapshotOf s s.runningAgents ∧ ¬ TaskOnlyOrder s :=
  ⟨by decide +kernel, witness.2.2.2.2.2.1⟩

/-- An ungrouped running step meets both snapshot orders. -/
theorem snapshot_control :
    let s := (step (before false) available).1
    SnapshotOf s s.runningAgents ∧ TaskOnlyOrder s :=
  ⟨by decide +kernel, control.2.2.2.1⟩

end MemberRelease

namespace SameGroupBlocksHead

def head : LineStep := MemberRelease.first

def other (joined : Bool) : LineStep := { (MemberRelease.later joined) with agent := "x" }

def task (joined : Bool) : Task :=
  { (default : Task) with
    id := "a", state := TaskRunning, «at» := 1, line := [head, other joined],
    wait := if joined then "" else WaitAgent }

def occupant : AgentOccupant :=
  { task := "a", place := 2, agent := "x", claimAgent := "r", childrenHeld := false }

def before (joined : Bool) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 1, runningAgentsKnown := true,
    tasks := [task joined], agentWaiters := [MW.waitOf "a" 1 head 1],
    runningAgents := if joined then [occupant] else [],
    runs := [{ (default : Run) with task := "a", place := 1, role := Tester, claim := "t", entry := 1, given := true },
      { (default : Run) with task := "a", place := 2, role := Reviewer, claim := "r", entry := 1, given := true }],
    openRuns := [
      { generation := 3, task := "a", place := 1, role := Tester, claim := "t", entry := 1, retroOpen := false },
      { generation := 3, task := "a", place := 2, role := Reviewer, claim := "r", entry := 1, retroOpen := false }] }

def after (joined : Bool) : State := (step (before joined) MemberRelease.available).1

/-- The ordinary blocker predicates miss a member of the same task. Its run keeps the head of the group waiting. -/
theorem witness :
    Inv (before true) ∧ HeldStart (before true) (task true) 0 ∧
    (∀ a, ¬ OccupantHolds (before true) 0 a) ∧ (∀ j, ¬ EarlierHolds (before true) 0 j) ∧
    MemberHolds (before true) ((before true).agentWaiters.getD 0 default) ∧
    HeldStart (after true) ((after true).tasks.getD 0 default) 0 := by
  refine ⟨by inv_dec (fun _ => 0), by decide +kernel, ?_, fun j hj => Nat.not_lt_zero j hj.1,
    by decide +kernel, by decide +kernel⟩
  intro a ha
  have he : a = occupant := by simpa [before] using ha.1
  subst a
  exact ha.2.1 rfl

/-- At a task waiting for its agent, with no joined step, the hand-on releases the same held start. -/
theorem control :
    Inv (before false) ∧ (task false).wait = WaitAgent ∧ HeldStart (before false) (task false) 0 ∧
    (after false).agentWaiters = [] ∧ ((after false).tasks.getD 0 default).wait = "" ∧
    StartOwed (after false) ((after false).tasks.getD 0 default) := by
  exact ⟨by inv_dec (fun _ => 0), rfl, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

end SameGroupBlocksHead


/-- info: 'Workflow.Progress.HeldChain.MW.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MW.witness
/-- info: 'Workflow.Progress.HeldChain.MW.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MW.control
/-- info: 'Workflow.Progress.HeldChain.GH.reached' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GH.reached
/-- info: 'Workflow.Progress.HeldChain.GH.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GH.control
/-- info: 'Workflow.Progress.HeldChain.GH.cycle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GH.cycle
/-- info: 'Workflow.Progress.HeldChain.MemberRelease.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MemberRelease.witness
/-- info: 'Workflow.Progress.HeldChain.MemberRelease.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MemberRelease.control
/--
info: 'Workflow.Progress.HeldChain.SameGroupBlocksHead.witness' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SameGroupBlocksHead.witness
/--
info: 'Workflow.Progress.HeldChain.SameGroupBlocksHead.control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SameGroupBlocksHead.control
/-- info: 'Workflow.Progress.HeldChain.MemberRelease.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MemberRelease.refutes
/--
info: 'Workflow.Progress.HeldChain.MemberRelease.snapshot_witness' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms MemberRelease.snapshot_witness
/--
info: 'Workflow.Progress.HeldChain.MemberRelease.snapshot_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms MemberRelease.snapshot_control

end Workflow.Progress.HeldChain
