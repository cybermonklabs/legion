import Cores.Workflow.OwesAtStandingWalk
import Cores.Workflow.DoneKeptStep

/-!
# No start stays owed where its task does not stand, over every step and every run

`step_owes_at_standing`: every event of the copy's `step`, from a state with distinct task ids that holds no start
owed where its task does not stand (`OwesAtStanding`), leaves a state that holds none. Each event's output is a
stepping the walk (`OwesAtStandingWalk.lean`) reaches from the input (`OwesOut`), as `DoneKeptStep.lean` reaches its
outputs:

- a refused report changes no task and no owe, but rule 8c's re-owe of a stale entry, which owes it only where
  `runsFreeAt` reads its task at that place (`standsAt_of_runsFreeAt`);
- a taken report: rule 17's writes before the move (`C5Reach.Pre`: the record of the report, the owe of the run it
  ends closed, the attestations kept), then at most one move of its own task (`C5Reach.ReachAt`), which stands in the
  list, then the settle of the attestations;
- `Delivered` closes owes; the pull request's event, `AgentAvailable` and a start's work point, `AwaitAgent`, the settle
  and the settle before a start each run functions the walk covers, with the tasks they hand an entry read by their id
  or at their index (`EnterAt.fresh_id`, `EnterAt.put_self`).

A task id is a name within the issue, not a key across issues: a `State` is one issue's (`State.issue`, `tasks`, `owed`,
Types.lean), its tasks are that issue's tasks of one generation, and an owe (`Owed`, Types.lean) carries no issue of its
own: its obligation's subject is `subjectOf st.s.issue o.task o.place o.role o.entry` (Stepping.lean, `owe`), the issue
read from the state. So the owe's key `(issue, task)` is `task` within one state, two issues that each hold a task `a`
are two states, and the distinct ids read here are distinct within the one issue: the loader's contract
`C5Frames.DistinctTasks`, which `plan.FromBlocks` gives (it refuses one id on two blocks, `plan/blocks.go:66-67`;
`plan_test.go`, "two tasks, one id"), which `plan_tasks`' key `(issue, generation, task)` keeps in the store (migration
`20261117034837_issue_plans.up.sql:95`), which `AgentInv` (StartAgentStep.lean) already carries, and which every step of
the copy keeps (`DoneKept.run_nodup`: no step adds, drops or renames a task). `OwesInv` folds it into the invariant, so
`step_keeps_owes_inv` and `run_keeps_owes_inv` take the invariant alone. Without distinct ids the statement does not
hold (`Faults/OwesAtStanding.lean`, `needs_distinct_ids`).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open OwesStanding

/-- The statement over a step function: from a state with distinct task ids that holds no start owed where its task
does not stand, the step leaves no start owed where its task does not stand. -/
def StepOwesAtStanding (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), (s.tasks.map (·.id)).Nodup → OwesAtStanding s → OwesAtStanding (stepFn s e).1

namespace OwesStanding

/-- The input's stepping, the walk's reference. -/
abbrev ref (s : State) : Stepping := { s, effects := [], «at» := 0 }

/-- What the statement reads of a step's output: a stepping the walk reached from the input. -/
def OwesOut (s : State) (out : State × List Effect) : Prop := ∃ x : Stepping, out.1 = x.s ∧ KeepsOwes (ref s) x

theorem owesOut_of {s : State} {X : Stepping} (h : KeepsOwes (ref s) X) : OwesOut s (X.s, X.effects) := ⟨X, rfl, h⟩

theorem owesOut_same {s : State} (hN : (s.tasks.map (·.id)).Nodup) (hO : OwesAtStanding s) (E : List Effect) :
    OwesOut s (s, E) :=
  ⟨ref s, rfl, KeepsOwes.refl (ref s) hN hO⟩

theorem owesAt_of {s : State} {out : State × List Effect} (h : OwesOut s out) : OwesAtStanding out.1 := by
  obtain ⟨x, hx, hk⟩ := h
  rw [hx]
  exact hk.inv

theorem owesOut_refuse {s : State} {X : Stepping} {status : Int64} {code w : String} (h : KeepsOwes (ref s) X) :
    OwesOut s (refuse X status code w) :=
  owesOut_of (KeepsOwes.emit
    (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w } }) h)

theorem owesOut_refuseSpent {s : State} {X : Stepping} {r : Report} {code w : String} (h : KeepsOwes (ref s) X) :
    OwesOut s (refuseSpent X r code w) :=
  owesOut_refuse (KeepsOwes.spend h)

/-- Rule 8c re-owes a stale entry only where `runsFreeAt` finds the entry's task at the entry's place: with distinct
ids, every task of that id stands there. -/
theorem standsAt_of_runsFreeAt {s : State} {id : String} {place : Int64} (hN : (s.tasks.map (·.id)).Nodup)
    (h : runsFreeAt s.tasks id place = true) : StandsAt s id place := by
  unfold runsFreeAt at h
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  obtain ⟨⟨⟨hf, -⟩, -⟩, hat⟩ := h
  have hid := (C5Frames.taskIndex_found hf).2.2
  have hs := standsAt_of_enterAt (x := ref s) hN (EnterAt.fresh_id (ref s) id)
  rw [hid] at hs
  intro u hu hu'
  rw [hs u hu hu', hat]

end OwesStanding

/-- A record whose tasks and owes are another's. -/
theorem KeepsOwes.same {a x y : Stepping} (h : KeepsOwes a x) (ht : y.s.tasks = x.s.tasks)
    (ho : y.s.owed = x.s.owed) : KeepsOwes a y :=
  ⟨h.1, by rw [ht]; exact h.2.1, fun o hoy u hu hid => h.2.2 o (ho ▸ hoy) u (ht ▸ hu) hid⟩

/-- A reviewer's round of the task at `ti`, which stands in the list: the writers of evidence keep the tasks and the
owes, then the move, the return, or a word to the owner. -/
theorem KeepsOwes.settleRound {a x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsOwes a x) (hti : ti < x.s.tasks.length) :
    KeepsOwes a (settleRound x ti row before at' c n w) := by
  unfold Workflow.settleRound
  dsimp only
  generalize hrr : reviewRound x.s (x.s.tasks.getD ti default) row at' = rr
  obtain ⟨⟨-, heR⟩, -⟩ := rejectedAttestation_shape x (x.s.tasks.getD ti default) row
  obtain ⟨⟨-, heA⟩, -⟩ := approveAttestation_shape x (x.s.tasks.getD ti default) row
  have htR : (rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks = x.s.tasks := by rw [heR]
  have hR : KeepsOwes a (rejectedAttestation x (x.s.tasks.getD ti default) row).2 :=
    KeepsOwes.same h htR (by rw [heR])
  have hA : KeepsOwes a (approveAttestation x (x.s.tasks.getD ti default) row).2 :=
    KeepsOwes.same h (by rw [heA]) (by rw [heA])
  generalize rejectedAttestation x (x.s.tasks.getD ti default) row = R at hR htR ⊢
  generalize approveAttestation x (x.s.tasks.getD ti default) row = P at hA ⊢
  by_cases c1 : (rr.outcome == RoundOutcome.roundRejected) = true
  · rw [ite_eq_left c1]
    by_cases c2 : (!R.1) = true
    · rw [ite_eq_left c2]
      obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_shape R.2 (x.s.tasks.getD ti default) row rr.other
      exact KeepsOwes.openRound (KeepsOwes.same hR (by simp only [Id.run_pure, hs]) (by simp only [Id.run_pure, hs]))
    · rw [ite_eq_right c2]; exact KeepsOwes.returnWork hR (by rw [htR]; exact hti)
  · rw [ite_eq_right c1]
    by_cases c3 : (rr.outcome == RoundOutcome.roundApproved) = true
    · rw [ite_eq_left c3]
      by_cases c4 : (!P.1) = true
      · rw [ite_eq_left c4]; exact KeepsOwes.openRound hA
      · rw [ite_eq_right c4]; exact KeepsOwes.moveOn hA
    · rw [ite_eq_right c3]
      repeat' first
        | exact KeepsOwes.openRound (KeepsOwes.tellStuckMergeState h)
        | exact KeepsOwes.openRound (KeepsOwes.stuckRound h)
        | exact KeepsOwes.openRound h
        | ko_step

namespace OwesStanding

/-- Rule 17 before a taken report moves its task: the walk from the input reaches it. -/
theorem pre_owes {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (hO : OwesAtStanding s) (h : C5Reach.Pre s t r st) : KeepsOwes (ref s) st := by
  induction h with
  | base row h =>
    subst h
    exact KeepsOwes.closeOwed (KeepsOwes.mk (KeepsOwes.refl (ref s) hN hO) rfl rfl)
  | keep ti kept _ ih => exact KeepsOwes.keepAttestations ih
  | merger entry _ ih => exact KeepsOwes.mergerCompleted (KeepsOwes.mk ih rfl rfl)
  | plain f _ _ ih => exact KeepsOwes.emit ih
  | rows rows _ ih => exact KeepsOwes.mk ih rfl rfl
  | lateReview ti entry c row _ ih => exact KeepsOwes.tellLateReview ih
  | pullRequest T commit pr _ ih => exact KeepsOwes.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-- A taken report's stepping before the settle: rule 17's writes, then at most one move of its own task, which stands
in the list. -/
theorem reachAt_owes {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (hO : OwesAtStanding s) (hlt : Case.index s r < s.tasks.length) (h : C5Reach.ReachAt s t r st) :
    KeepsOwes (ref s) st := by
  induction h with
  | pre hp => exact pre_owes hN hO hp
  | moveOn c n w hp => exact KeepsOwes.moveOn (pre_owes hN hO hp)
  | returnWork c reason n w hp =>
    have hk := pre_owes hN hO hp
    exact KeepsOwes.returnWork hk (by rw [hk.length]; exact hlt)
  | settleRound row before at' c n w hp =>
    have hk := pre_owes hN hO hp
    exact KeepsOwes.settleRound hk (by rw [hk.length]; exact hlt)
  | plain f hq hr ih => exact KeepsOwes.emit ih
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-! ## The events -/

theorem owesOut_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup)
    (hO : OwesAtStanding s) : OwesOut s (report s t r) := by
  have hk : KeepsOwes (ref s) { s, effects := [], «at» := t } := KeepsOwes.refl _ hN hO
  rcases report_cases s r with h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]
    exact owesOut_refuse hk
  · rw [report_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]
    exact owesOut_refuse hk
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact owesOut_refuseSpent hk
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact owesOut_refuseSpent hk
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact owesOut_refuse hk
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]
    exact owesOut_refuse hk
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact owesOut_refuse hk
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    refine owesOut_refuse ?_
    split
    · rename_i hfree
      split
      · exact KeepsOwes.emit hk
      · exact KeepsOwes.owe hk (standsAt_of_runsFreeAt hN hfree)
    · exact hk
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact owesOut_refuseSpent hk
    · rw [hw]
      exact owesOut_refuse hk
  · obtain ⟨st, hR, hout⟩ := C5Reach.report_takenAt (t := t) h
    rw [hout]
    exact owesOut_of (KeepsOwes.settleAttestations
      (reachAt_owes hN hO (C5Frames.taskIndex_found (OfTask.bools h.1.1.1).2.1).1 hR))

theorem owesOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) (hO : OwesAtStanding s) : OwesOut s (pullRequestEvent s t p) := by
  have ha : KeepsOwes (ref s) { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t } :=
    KeepsOwes.mk (KeepsOwes.refl (ref s) hN hO) rfl rfl
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  repeat' split
  all_goals first
    | exact owesOut_same hN hO []
    | exact ⟨_, rfl, ha⟩
    | (refine owesOut_of (X := _) ?_
       repeat' ko_step
       all_goals exact (C5Frames.taskIndex_found (l := s.tasks) (id := p.task) (by simp_all)).1)

theorem owesOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) (hO : OwesAtStanding s) : OwesOut s (agentAvailable s at_ g point) := by
  have ha : KeepsOwes (ref s) { s, effects := [], «at» := at_ } := KeepsOwes.refl _ hN hO
  unfold agentAvailable
  split
  · exact owesOut_same hN hO []
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact owesOut_same hN hO []
      | (refine owesOut_of (X := _) ?_
         repeat' ko_step)

/-- An `AwaitAgent` changes nothing, owes its start at once (`enterReady`), or holds it in a wait (`waitAgent`), each
of the task it finds by the start's id (`AwaitAgentRepeat.awaitAgent_cases`). -/
theorem owesOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup)
    (hO : OwesAtStanding s) : OwesOut s (awaitAgent s t start) := by
  have hk : KeepsOwes (ref s) { s, effects := [], «at» := t } := KeepsOwes.refl _ hN hO
  have hE : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterAt { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hti => by
    have h := EnterAt.fresh_id { s, effects := [], «at» := t } start.task
    rwa [hti] at h
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, hT, -, -, h⟩ | ⟨ti, stp, since, hT, -, h⟩ <;>
    rw [h]
  · exact owesOut_same hN hO []
  · exact owesOut_of (KeepsOwes.enterReady hk fun _ => hE ti hT.1)
  · exact owesOut_of (KeepsOwes.waitAgent (KeepsOwes.forgetRunningAgent (KeepsOwes.mootOwed hk))
      fun _ => EnterAt.same (hE ti hT.1) (by ko_frame))

/-- Every step of the copy, from a state with distinct task ids that holds no start owed where its task does not
stand, writes a stepping the walk reaches. -/
theorem step_owesOut (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) (hO : OwesAtStanding s) :
    OwesOut s (step s e) := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact owesOut_report _ _ _ hN hO
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact owesOut_of (KeepsOwes.closeOwed (KeepsOwes.refl _ hN hO))
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact owesOut_pullRequestEvent _ _ _ hN hO
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact owesOut_agentAvailable _ _ _ _ hN hO
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact owesOut_awaitAgent _ _ _ hN hO
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact owesOut_of (KeepsOwes.returnLacking (KeepsOwes.joinCarried
      (KeepsOwes.releaseHeldRetro (KeepsOwes.endOverRuns (KeepsOwes.settleAttestations (KeepsOwes.refl _ hN hO))))))
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact owesOut_of (KeepsOwes.endOverRuns (KeepsOwes.refl _ hN hO))
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact owesOut_agentAvailable _ _ _ _ hN hO
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact owesOut_same hN hO []

end OwesStanding

open OwesStanding

/-- No start stays owed where its task does not stand (LEGION's decision of 2026-12-19 04:37:14Z, #10082 design row
3): every event of the copy's `step`, from a state with distinct task ids that holds no start owed where its task does
not stand, leaves a state that holds none. -/
theorem step_owes_at_standing (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) (h : OwesAtStanding s) :
    OwesAtStanding (step s e).1 :=
  owesAt_of (step_owesOut s e hN h)

/-- The statement as a property of the step function, which the planted fault refutes. -/
theorem step_keeps_owes_at_standing : StepOwesAtStanding step :=
  fun s e hN h => step_owes_at_standing s e hN h

/-- Every state a run of the copy's `step` reaches, from a state with distinct task ids that holds no start owed where
its task does not stand, holds none. -/
theorem run_owes_at_standing (s : State) (es : List Event) (hN : (s.tasks.map (·.id)).Nodup)
    (h : OwesAtStanding s) : OwesAtStanding (DoneKept.runOf step s es) := by
  induction es generalizing s with
  | nil => exact h
  | cons e es ih => exact ih (step s e).1 (DoneKept.run_nodup [e] hN) (step_owes_at_standing s e hN h)

/-- The invariant every step keeps: the issue's tasks have distinct ids (`C5Frames.DistinctTasks`, the loader's
contract) and no start is owed where its task does not stand. -/
def OwesInv (s : State) : Prop := C5Frames.DistinctTasks s ∧ OwesAtStanding s

/-- Every event of the copy's `step` keeps `OwesInv`: the ids, since no step adds, drops or renames a task
(`DoneKept.run_nodup`), and `OwesAtStanding` by `step_owes_at_standing`. -/
theorem step_keeps_owes_inv (s : State) (e : Event) (h : OwesInv s) : OwesInv (step s e).1 :=
  ⟨DoneKept.run_nodup [e] h.1, step_owes_at_standing s e h.1 h.2⟩

/-- Every state a run of the copy's `step` reaches from a state that holds `OwesInv` holds it. -/
theorem run_keeps_owes_inv (s : State) (es : List Event) (h : OwesInv s) : OwesInv (DoneKept.runOf step s es) := by
  induction es generalizing s with
  | nil => exact h
  | cons e es ih => exact ih (step s e).1 (step_keeps_owes_inv s e h)

/-- info: 'Workflow.step_owes_at_standing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_owes_at_standing
/-- info: 'Workflow.step_keeps_owes_at_standing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_owes_at_standing
/-- info: 'Workflow.run_owes_at_standing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_owes_at_standing
/-- info: 'Workflow.step_keeps_owes_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_owes_inv
/-- info: 'Workflow.run_keeps_owes_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_keeps_owes_inv

end Workflow
