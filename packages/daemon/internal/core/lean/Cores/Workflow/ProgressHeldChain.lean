import Cores.Workflow.ProgressClose
import Cores.Workflow.ProgressStalls
set_option maxErrors 100000

/-!
# M2's blockers: well founded, and an earlier held start blocks with no running step (INFRA-6532)

Main's decision of 2026-12-19 (G1On10082's relay): M2 needs a blocker (`Blocked`: a running step, or an earlier held
start, holds the agent; Go's `agentWaitReady` is false, `Step.lean:160-175`), and a next move cannot be circular.

- **No cycle.** An earlier held start that blocks the held start at `i` stands at a lower index (`EarlierHolds`:
  `j < i`), so the relation is well founded (`earlier_wf`) and no chain of held starts blocking each other through
  earlier held starts returns to its start (`earlier_chain_lt`, `no_self_block`); a running step's task waits for nothing
  at a step or for its join (`Occupants`), so it holds no held start of a task that waits for its agent
  (`occupant_not_held`), and no chain runs through a running step back to a held start. `NextMove` is inductive, so the
  move M2 reads of each blocker's task is a smaller derivation.
- **Every chain ends in a running step or a joined step's own wait.** Where every held start is blocked
  (`HeldBlocked`, which the close's last `AgentAvailable` leaves), each held start of a waiting task has a held start at
  or below it that a running step blocks, or that is a standing member's wait (`MemberWait`), whose task runs, waits
  for nothing at a step and moves itself (`chain_ends`, `memberWait_moves`).
- **The occupant-only form is false** (`EH`, the route G1On10082 took to Main on 2026-12-19): in a state `Inv` admits,
  `t` waits for agent `{x, ct}` on held start 1, `u` for `{x, cu}` on held start 0, and `w` runs, waiting for its join,
  as `{z, cu}`. `agentsMatch` is not transitive: `w`'s step holds `u`'s agent (claim `cu`) and `u`'s held start holds
  `t`'s (planned `x`), but no running step holds `t`'s. The close with no acts changes nothing (`EH.route`), and every
  move of `t` is M2 at held start 1, whose only blocker is the earlier held start (`EH.t_moves_only_held`): a form of M2
  that needs a running step leaves `t` with no move. The blocker form gives every task its move (`EH.blocker_moves`):
  `t` M2 behind `u`, `u` M2 behind `w`'s running step, `w` M5.
-/

namespace Workflow
namespace Progress
namespace HeldChain

open Close Stalls

/-! ## No cycle -/

/-- **The earlier-held-start blockers are well founded**: an earlier held start stands at a lower index. -/
theorem earlier_wf (s : State) : WellFounded (fun j i => EarlierHolds s i j) :=
  Subrelation.wf (fun h => h.1) (measure id).wf

/-- A chain of earlier-held-start blockers descends: each link is to a lower index. -/
inductive Chain (s : State) : Nat → Nat → Prop
  | one {i j : Nat} : EarlierHolds s i j → Chain s i j
  | cons {i j k : Nat} : EarlierHolds s i j → Chain s j k → Chain s i k

/-- Every chain of earlier-held-start blockers ends at a lower index than it starts. -/
theorem earlier_chain_lt {s : State} {i k : Nat} (h : Chain s i k) : k < i := by
  induction h with
  | one h => exact h.1
  | cons h _ ih => exact Nat.lt_trans ih h.1

/-- **No held start blocks itself through a chain of earlier held starts.** -/
theorem no_self_block (s : State) (i : Nat) : ¬ Chain s i i := fun h => Nat.lt_irrefl i (earlier_chain_lt h)

/-- A running step's task waits for nothing at a step or for its join (`Occupants`): it holds no held start of a task
that waits for its agent, so no chain of blockers runs through a running step back to a held start. -/
theorem occupant_not_held {s : State} (hO : Occupants s) (hN : (s.tasks.map (·.id)).Nodup) {a : AgentOccupant}
    (ha : a ∈ s.runningAgents) {u : Task} (hu : u ∈ s.tasks) (hid : u.id = a.task) : u.wait ≠ WaitAgent := by
  obtain ⟨v, hv, hvid, hvs⟩ := hO.2 a ha
  have : u = v := C5Frames.eq_of_ids_nodup hN hu hv (hid.trans hvid.symm)
  subst this
  rcases hvs with ⟨hi, -⟩ | ⟨-, hw⟩
  · rw [hi.2]; decide
  · rw [hw]; decide

/-! ## Every chain ends in a running step or a member's wait -/

/-- The held start at index `k` is a standing member's own wait: the wait Go's `waitMember` opens
(`core/workflow/group.go:228-243`) and `invalidAgentWait` keeps (`core/workflow/agent_wait.go:174`), of a running task
found in the state. Its task waits for nothing at the step its group stands at. -/
def MemberWait (s : State) (k : Nat) : Prop :=
  (taskIndex s.tasks (s.agentWaiters.getD k default).task).2 = true ∧
    (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD k default).task).1 default).state = TaskRunning ∧
    memberStanding (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD k default).task).1 default)
      (s.agentWaiters.getD k default).place = true

instance (s : State) (k : Nat) : Decidable (MemberWait s k) := by unfold MemberWait; infer_instance

/-- A held start of a task in no group is no member's wait: `chain_ends` reads its old conclusion there. -/
theorem not_memberWait_of_not_grouped {s : State} {k : Nat}
    (h : grouped (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD k default).task).1 default) = false) :
    ¬ MemberWait s k := by
  rintro ⟨-, -, hm⟩
  obtain ⟨-, -, hg, -⟩ := memberStanding_parts hm
  rw [h] at hg
  exact absurd hg (by decide)

/-- **A member's wait at the chain's end moves**, in every state `MemberWait` allows: its task runs (`MemberWait`) and
waits for nothing (`memberStanding` reads `t.wait == ""`, as Go's `memberStanding` does,
`core/workflow/group.go:92-94`), so it is `Idle` whatever else holds, and it stands at a step, so it has started.
`idle_direct` gives its move in each case: its start owed (M1), its own step's run open with the report owed (M3), its
acceptance owed, or its merge (M7, M8). That is the route an occupant's task takes, with no premise but the close's. -/
theorem memberWait_moves {reaches : Notice → Prop} {s : State} (hI : Inv s) (hC : Excluded s)
    (hR : ∀ t n, NoticeOwed s t n → reaches n) {k : Nat} (h : MemberWait s k) :
    ∀ u ∈ s.tasks, u.id = (s.agentWaiters.getD k default).task → NextMove reaches s u := by
  intro u hu hid
  obtain ⟨hf, hrun, hmem⟩ := h
  obtain ⟨-, hm, hidm⟩ := C5Frames.taskIndex_found hf
  have : u = s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD k default).task).1 default :=
    C5Frames.eq_of_ids_nodup (nodup_of_inv hI) hu hm (hid.trans hidm.symm)
  subst this
  obtain ⟨-, hw0, hgr, -⟩ := memberStanding_parts hmem
  exact idle_direct hI hC hR hm ⟨hrun, hw0⟩
    (not_unstarted_of_step (isStepPlace_eq_true (isStepPlace_of_grouped hgr)).1)

/-- **Every chain of blockers ends in a running step or a member's wait**: where every held start is blocked and
every held start is the core's own (episode ≠ 0, `Contract`), each held start of a task that waits for its agent has a
held start at or below it that a running step blocks, or that is a standing member's wait (`MemberWait`), whose task
moves itself (`memberWait_moves`). For a state in no group the second end never occurs
(`not_memberWait_of_not_grouped`). -/
theorem chain_ends {s : State} (hep : ∀ w ∈ s.agentWaiters, w.episode ≠ 0)
    (hB : HeldBlocked s) :
    ∀ i, ∀ t ∈ s.tasks, t.state = TaskRunning → t.wait = WaitAgent → HeldStart s t i →
      ∃ k ≤ i, (∃ a, OccupantHolds s k a) ∨ MemberWait s k := by
  intro i
  induction i using Nat.strongRecOn with
  | _ i ih =>
    intro t ht hs hw hh
    rcases hB t ht hs hw i hh with ⟨a, ha⟩ | ⟨j, hj⟩
    · exact ⟨i, Nat.le_refl i, Or.inl ⟨a, ha⟩⟩
    · obtain ⟨hji, hg, hch, hinv, hf, hrun, -, -⟩ := hj
      obtain ⟨-, hm, hid⟩ := C5Frames.taskIndex_found hf
      rcases (invalidAgentWait_keeps hinv).2.2 with ⟨hwait, hat⟩ | hmem
      · have hjl : j < s.agentWaiters.length := Nat.lt_trans hji hh.1
        have hepj : (s.agentWaiters.getD j default).episode ≠ 0 := by
          refine hep _ ?_
          simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hjl, Option.getD_some]
          exact List.getElem_mem hjl
        obtain ⟨k, hk, hend⟩ := ih j hji _ hm hrun hwait ⟨hjl, hid.symm, hat.symm, hg, hepj, hinv, hch⟩
        exact ⟨k, Nat.le_trans hk (Nat.le_of_lt hji), hend⟩
      · exact ⟨j, Nat.le_of_lt hji, Or.inr ⟨hf, hrun, hmem⟩⟩

/-! ## The old conclusion is false for joined steps -/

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

/-! ## The occupant-only form is false: an earlier held start blocks with no running step -/

namespace EH

/-- `u`'s step: planned agent `x`, claim `cu`. -/
def stepU : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "cu", agent := "x" }
/-- `t`'s step: planned agent `x`, claim `ct`. -/
def stepT : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "ct", agent := "x" }
/-- `w`'s step: planned agent `z`, claim `cu`. -/
def stepW : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "cu", agent := "z" }
def u : Task := { (default : Task) with id := "u", line := [stepU], «at» := 1, state := TaskRunning, wait := WaitAgent }
def t : Task := { (default : Task) with id := "t", line := [stepT], «at» := 1, state := TaskRunning, wait := WaitAgent }
def w : Task := { (default : Task) with id := "w", line := [stepW], «at» := 1, state := TaskRunning, wait := WaitJoin }

/-- The held start of `x` at place 1 on `step`, episode `ep`, recording the step's agents (`WantsWait`). -/
def waitOf (x : Task) (step : LineStep) (ep : Int64) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := x.id, place := 1, role := step.role, claim := step.claim, agent := step.agent,
    claimAgent := step.claim, episode := ep, childrenHeld := false,
    start := { (default : Owe) with task := x.id, place := 1, role := step.role, claim := step.claim,
                                    phase := step.phase } }

/-- `w`'s running step, as agent `z` and claim agent `cu`. -/
def occW : AgentOccupant := { task := "w", place := 1, agent := "z", claimAgent := "cu", childrenHeld := false }

/-- `u` holds its start (episode 1) for `{x, cu}`, `t` (episode 2) for `{x, ct}`; `w` runs, waiting for its join, as
`{z, cu}`. -/
def s : State :=
  { (default : State) with
    issue := "LEG-1", generation := 3, tasks := [t, u, w], runningAgentsKnown := true,
    agentWaiters := [waitOf u stepU 1, waitOf t stepT 2], runningAgents := [occW] }

/-- **The route**: `s` keeps the invariant and `Kept`; the fact with no acts meets its contract and its close changes
nothing; `t` is open and waits for its agent on held start 1 alone, which no running step blocks and the earlier held
start 0 (`u`'s) blocks; `w`'s running step blocks `u`'s held start. -/
theorem route :
    Inv s ∧ Kept s ∧ FactActs step 300 [] [] s [] [] ∧ factOf step s [] 300 [] [] = s ∧ s.outOfWorkflow = false ∧
      OpenTask s t ∧ t.wait = WaitAgent ∧ HeldStart s t 1 ∧ (∀ i, HeldStart s t i → i = 1) ∧
      (∀ a, ¬ OccupantHolds s 1 a) ∧ EarlierHolds s 1 0 ∧ OccupantHolds s 0 occW := by
  refine ⟨by inv_dec (fun _ => 0), by decide +kernel, ?_, by decide +kernel, rfl, by decide +kernel, rfl,
    by decide +kernel, fun i hi => ?_, fun a ha => ?_, by decide +kernel, by decide +kernel⟩
  · simp only [FactActs, ActsOK, Progress.CloseOK]
    decide +kernel
  · have h1 := hi.1
    have hl : s.agentWaiters.length = 2 := rfl
    rcases (by omega : i = 0 ∨ i = 1) with rfl | rfl
    · exact absurd hi.2.1 (by decide +kernel)
    · rfl
  · have hm : a = occW := by simpa [s] using ha.1
    subst hm
    exact absurd ha (by decide +kernel)

/-- **Every move of `t` is M2 at held start 1, whose blocker is the earlier held start alone**: `t` runs and waits for
its agent, so no other move applies. A form of M2 that needs a running step leaves `t` with no move. -/
theorem t_moves_only_held (reaches : Notice → Prop) (h : NextMove reaches s t) :
    Blocked s 1 ∧ ∀ a, ¬ OccupantHolds s 1 a := by
  have hw : t.wait = WaitAgent := rfl
  have hu : ¬ Unstarted t := fun h => absurd h.2.2 (by decide)
  have hna : ¬ Attesting t := fun h => by
    rcases h with h | h
    · exact absurd h (by decide)
    · exact absurd h.2 (by decide)
  have hni : ¬ Idle t := fun h => absurd h.2 (by decide)
  refine ⟨?_, route.2.2.2.2.2.2.2.2.2.1⟩
  cases h with
  | owed hi _ => exact absurd hi hni
  | held i _ _ hH hB _ _ _ =>
    have : i = 1 := route.2.2.2.2.2.2.2.2.1 i hH
    subst this
    exact hB
  | report hi _ => exact absurd hi hni
  | read ha _ => exact absurd ha hna
  | join _ hj => exact absurd (hw.symm.trans hj) (by decide)
  | waitsOn ha _ _ => exact absurd ha hna
  | needsWait hu' _ _ _ _ => exact absurd hu' hu
  | notice _ hn _ => cases hn <;> exact absurd ‹Idle t› hni
  | mergeQueued hm => exact absurd hm.1 hni
  | startReady _ hu' _ => exact absurd hu' hu

/-- `w`'s move: M5, it waits for its join. -/
theorem w_moves (reaches : Notice → Prop) : NextMove reaches s w := NextMove.join rfl rfl

/-- `u`'s move: M2 at held start 0, which `w`'s running step blocks; no held start is earlier. -/
theorem u_moves (reaches : Notice → Prop) : NextMove reaches s u := by
  have hN : (s.tasks.map (·.id)).Nodup := by decide +kernel
  refine NextMove.held 0 rfl rfl (by decide +kernel) (Or.inl ⟨occW, route.2.2.2.2.2.2.2.2.2.2.2⟩)
    (fun a ha => ⟨w, by decide +kernel, ?_⟩) (fun a ha v hv hva => ?_) (fun j hj => absurd hj.1 (Nat.not_lt_zero j))
  · have hm : a = occW := by simpa [s] using ha.1
    subst hm; rfl
  · have hm : a = occW := by simpa [s] using ha.1
    subst hm
    have : v = w := C5Frames.eq_of_ids_nodup hN hv (by decide +kernel) hva
    subst this
    exact w_moves reaches

/-- **The blocker form gives every task its move**: `t` M2 behind `u`'s earlier held start, `u` M2 behind `w`'s running
step, `w` M5. -/
theorem blocker_moves (reaches : Notice → Prop) : Progressing reaches s := by
  have hN : (s.tasks.map (·.id)).Nodup := by decide +kernel
  have ht : NextMove reaches s t := by
    refine NextMove.held 1 rfl rfl route.2.2.2.2.2.2.2.1 (Or.inr ⟨0, route.2.2.2.2.2.2.2.2.2.2.1⟩)
      (fun a ha => absurd ha (route.2.2.2.2.2.2.2.2.2.1 a)) (fun a ha => absurd ha (route.2.2.2.2.2.2.2.2.2.1 a))
      (fun j hj v hv hvj => ?_)
    have hj0 : j = 0 := by have := hj.1; omega
    subst hj0
    have : v = u := C5Frames.eq_of_ids_nodup hN hv (by decide +kernel) hvj
    subst this
    exact u_moves reaches
  intro _ x ⟨hx, _⟩
  have hx' : x = t ∨ x = u ∨ x = w := by simpa [s] using hx
  rcases hx' with rfl | rfl | rfl
  · exact ht
  · exact u_moves reaches
  · exact w_moves reaches

end EH

/-! ## A group whose first member waits for its agent: the named exception (`GroupHeadWaits`)

The one named proof exception of guarantee 1 (INFRA-3570 joins; CHECK 2026-12-21 04:30Z and 04:58Z): the progress
invariant's keep proofs do not yet cover a group's entry, hand-off or settle, and those branches are `sorry`s under
`PROOF EXCEPTION (INFRA-3570 joins): t-progress-groups`. `reached` shows one core event takes a state that meets `Inv`
to `GroupHeadWaits`, where `IdleCarried` fails; `control` is the same entry with the tester's agent free, whose task
has its move. `cycle` records why widening `Carried` to admit `GroupHeadWaits` is not enough: two groups whose first
members each wait for an agent the other group's second member runs on, where neither task has a `NextMove`, and the
only blockers of each held start are the other task's occupant, so a held move read at a group's first member would
need each task's move to build the other's. -/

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
        · have hg := (C5Frames.memberStanding_parts hm').2.2.1
          rw [grouped_no_joins t (hj t hm)] at hg
          cases hg
      rw [hown a ha ta hta haid, hown b hb tb htb hbid, ht] at hlt
      exact absurd hlt (Int64.lt_irrefl _)
  · intro h
    exact ⟨h.1.imp (fun h => Or.inl h), h.2⟩

/-- info: 'Workflow.Progress.HeldChain.occupants_no_joins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms occupants_no_joins

namespace MemberRelease

def first : LineStep := GH.testS "x"

def later (joined : Bool) : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r", agent := "y", together := joined }

def before (joined : Bool) : State :=
  { (default : State) with issue := "L-7", generation := 3, lastEffect := 1, runningAgentsKnown := true,
    tasks := [{ (default : Task) with id := "a", state := TaskRunning, «at» := 1, line := [first, later joined] }],
    agentWaiters := [MW.waitOf "a" 2 (later joined) 1],
    runningAgents := [{ task := "a", place := 1, agent := "x", claimAgent := "t", childrenHeld := false }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Tester, claim := "t", entry := 1, given := true }],
    openRuns := [{ generation := 3, task := "a", place := 1, role := Tester, claim := "t", entry := 1,
      retroOpen := false }],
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
  { (default : Task) with id := "a", state := TaskRunning, «at» := 1, line := [head, other joined],
    wait := if joined then "" else WaitAgent }

def occupant : AgentOccupant :=
  { task := "a", place := 2, agent := "x", claimAgent := "r", childrenHeld := false }

def before (joined : Bool) : State :=
  { (default : State) with issue := "L-7", generation := 3, lastEffect := 1, runningAgentsKnown := true,
    tasks := [task joined], agentWaiters := [MW.waitOf "a" 1 head 1],
    runningAgents := if joined then [occupant] else [],
    runs := [{ (default : Run) with task := "a", place := 1, role := Tester, claim := "t", entry := 1, given := true },
      { (default : Run) with task := "a", place := 2, role := Reviewer, claim := "r", entry := 1, given := true }],
    openRuns := [{ generation := 3, task := "a", place := 1, role := Tester, claim := "t", entry := 1,
      retroOpen := false }, { generation := 3, task := "a", place := 2, role := Reviewer, claim := "r", entry := 1,
      retroOpen := false }] }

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

/-- info: 'Workflow.Progress.HeldChain.earlier_wf' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms earlier_wf
/-- info: 'Workflow.Progress.HeldChain.no_self_block' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_self_block
/-- info: 'Workflow.Progress.HeldChain.occupant_not_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms occupant_not_held
/-- info: 'Workflow.Progress.HeldChain.chain_ends' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms chain_ends
/-- info: 'Workflow.Progress.HeldChain.memberWait_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms memberWait_moves
/-- info: 'Workflow.Progress.HeldChain.not_memberWait_of_not_grouped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_memberWait_of_not_grouped
/-- info: 'Workflow.Progress.HeldChain.MW.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MW.witness
/-- info: 'Workflow.Progress.HeldChain.MW.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MW.control
/-- info: 'Workflow.Progress.HeldChain.EH.route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EH.route
/-- info: 'Workflow.Progress.HeldChain.EH.t_moves_only_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EH.t_moves_only_held
/-- info: 'Workflow.Progress.HeldChain.EH.blocker_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EH.blocker_moves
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

end HeldChain
end Progress
end Workflow
