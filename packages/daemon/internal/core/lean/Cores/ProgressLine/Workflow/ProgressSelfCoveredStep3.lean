import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep2

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: the writers of the evidence and the events but the report (INFRA-6532)

A row the walk may write (`RowOK`): on the own key of a task that implements, at a place behind it that its attestation
reads, a pass at its passed head. `putAttestation` of such a row keeps `SelfFrame` (`frame_put`); a report's evidence is
such rows (`keep_frame`). An own row of the task's join attempt and of an entry no older than the evidence's own row at
that key is accepted (`own_put_fresh`). The events but the report keep `SelfFrame` (`KSR`, the walk over an event's
output).
-/

namespace Workflow

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false

/-! ## The writers of the evidence -/

/-- A row the walk may put into the evidence of a state with tasks `tasks` on a plan whose attests is `att`: where it is
on the own key of a task that implements, at a place behind that task that its attestation reads, it is a pass at that
task's passed head. -/
def RowOK (tasks : List Task) (att : Bool) (a : Attestation) : Prop :=
  ∀ u ∈ tasks, implements u = true → a.task = u.id → a.attester = u.id → Behind u a.position →
    AttAt att u a.position → a.sourceHead = u.passedHead ∧ a.verdict = VerdictPass

/-- `putAttestation` keeps a task's own current pass at a place where the row, on that key, is a pass at its passed
head. -/
theorem own_put {ev : List Attestation} {a : Attestation} {u : Task} {p : Int64} (hs : EvSorted ev)
    (ha : a.task = u.id → a.attester = u.id → a.position = p → a.sourceHead = u.passedHead ∧ a.verdict = VerdictPass)
    (h : OwnAt ev u p) : OwnAt (putAttestation ev a) u p := by
  by_cases hm : evMatch u.id u.id p a = true
  · simp only [evMatch, Bool.and_eq_true, beq_iff_eq] at hm
    obtain ⟨⟨h1, h2⟩, h3⟩ := hm
    by_cases hacc : (evidenceOf ev a.task a.attester a.position).2 = true ∧
        ((compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
          (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry)) = .lt
    · have he : putAttestation ev a = ev := by
        rw [putAttestation_eq]
        simp only [hacc.1, hacc.2, Bool.true_and, beq_self_eq_true, ↓reduceIte]
      rw [he]
      exact h
    · have he := evidenceOf_put_self hs hacc
      obtain ⟨g1, g2⟩ := ha h1 h2 h3
      rw [h1, h2, h3] at he
      unfold OwnAt
      rw [he]
      exact ⟨rfl, g1, g2⟩
  · unfold OwnAt
    rw [evidenceOf_put_ne (Bool.eq_false_iff.mpr hm)]
    exact h

/-- A row the walk may put keeps the frame. -/
theorem frame_put {s : State} {a : Attestation} (hF : SelfFrame s) (ha : RowOK s.tasks s.attests a) :
    SelfFrame { s with evidence := putAttestation s.evidence a } := by
  refine ⟨hF.nodup, hF.lines, putAttestation_sorted hF.sorted a, hF.joined, fun u hu himp => ?_, hF.steps⟩
  obtain ⟨h1, h2⟩ := hF.ind u hu himp
  refine ⟨fun k hk hat hb => own_put hF.sorted (fun e1 e2 e3 => ?_) (h1 k hk hat hb), h2⟩
  rw [← e3] at hat hb
  exact ha u hu himp e1 e2 hb hat

theorem eq_of_id {l : List Task} (hN : (l.map (·.id)).Nodup) {u t : Task} (hu : u ∈ l) (ht : t ∈ l)
    (h : u.id = t.id) : u = t := by
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hu
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem ht
  have gi : l.getD i default = l[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  have gj : l.getD j default = l[j] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
  have h1 := Rows.taskIndex_nodup hN hi
  have h2 := Rows.taskIndex_nodup hN hj
  rw [gi, h] at h1
  rw [gj] at h2
  have hij : i = j := h1.symm.trans h2
  subst hij
  rfl

/-- A row whose attester implements nothing, a task of the state, is on no own key of a task that implements. -/
theorem rowOK_of_attester {s : State} {a : Attestation} {t : Task} (hN : (s.tasks.map (·.id)).Nodup)
    (ht : t ∈ s.tasks) (himp : implements t = false) (hat : a.attester = t.id) : RowOK s.tasks s.attests a := by
  intro u hu hu' _ hau _ _
  rw [eq_of_id hN hu ht (hau.symm.trans hat), himp] at hu'
  exact absurd hu' (by decide)

/-- A row of a pass, at the passed head of the task of its input id, is one the walk may put. -/
theorem rowOK_pass {s : State} {a : Attestation} (hN : (s.tasks.map (·.id)).Nodup)
    (hs : a.sourceHead = (taskOf s.tasks a.task).1.passedHead) (hv : a.verdict = VerdictPass) :
    RowOK s.tasks s.attests a := by
  intro u hu _ hta _ _ _
  refine ⟨?_, hv⟩
  rw [hs, hta]
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hu
  have := taskOf_getD hN hi
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] at this
  rw [this]

/-- A row at a place not behind the task of its own key, where it is on one, is one the walk may put. -/
theorem rowOK_ahead {s : State} {a : Attestation} {t : Task} (hN : (s.tasks.map (·.id)).Nodup)
    (ht : t ∈ s.tasks) (hat : a.attester = t.id) (hp : a.position = t.«at») (hb : ¬ Behind t t.«at») :
    RowOK s.tasks s.attests a := by
  intro u hu _ _ hau hB _
  have := eq_of_id hN hu ht (hau.symm.trans hat)
  subst this
  rw [hp] at hB
  exact absurd hB hb

/-- The evidence loop of `keepAttestations` (`keepEvidence`) keeps the frame where each row is one the walk may put,
and keeps the tasks and the plan. -/
theorem keepEvidence_frame (kept : List Attestation) (st : Stepping) (hF : SelfFrame st.s)
    (hk : ∀ a ∈ kept, RowOK st.s.tasks st.s.attests a) :
    SelfFrame (keepEvidence st kept).s ∧ (keepEvidence st kept).s.tasks = st.s.tasks ∧
      (keepEvidence st kept).s.attests = st.s.attests := by
  unfold keepEvidence
  simp only [Id.run_bind, Id.run_pure, bind_pure]
  refine C5Reach.forIn_keep (fun q : Stepping => SelfFrame q.s ∧ q.s.tasks = st.s.tasks ∧ q.s.attests = st.s.attests)
    ⟨hF, rfl, rfl⟩ ?_
  intro a ha b hb
  exact ⟨frame_put hb.1 (by rw [hb.2.1, hb.2.2]; exact hk a ha), hb.2.1, hb.2.2⟩

theorem joinedLoop (u : Task) (r : Report) (acc : List Input) :
    Id.run (forIn r.read.inputs { u with joinedHead := r.commit, joinedInputs := acc } fun «in» t =>
      if («in».key != t.id) = true then pure (ForInStep.yield { t with joinedInputs := t.joinedInputs ++ [«in»] })
      else pure (ForInStep.yield t)) =
      { u with joinedHead := r.commit, joinedInputs := acc ++ r.read.inputs.filter (fun i => i.key != u.id) } := by
  generalize r.read.inputs = l
  induction l generalizing acc with
  | nil => simp
  | cons x xs ih =>
    rw [List.forIn_cons]
    by_cases hx : (x.key != u.id) = true
    · simp only [hx, ↓reduceIte]
      show Id.run (forIn xs { u with joinedHead := r.commit, joinedInputs := acc ++ [x] } _) = _
      rw [ih, List.filter_cons_of_pos (p := fun i : Input => i.key != u.id) hx, List.append_assoc]
      rfl
    · simp only [hx, Bool.false_eq_true, ↓reduceIte]
      show Id.run (forIn xs { u with joinedHead := r.commit, joinedInputs := acc } _) = _
      rw [ih, List.filter_cons_of_neg (p := fun i : Input => i.key != u.id) hx]

theorem joinedOf_eq (u : Task) (r : Report) :
    joinedOf u r =
      { u with joinedHead := r.commit, joinedInputs := r.read.inputs.filter (fun i => i.key != u.id) } := by
  unfold joinedOf
  have := joinedLoop u r []
  simpa using this

/-- **A report's evidence keeps the frame** where each row it keeps is one the walk may put, and the inputs its read
names, where it names a head, stand in key order. -/
theorem keep_frame {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (hF : SelfFrame st.s)
    (hk : ∀ a ∈ kept, RowOK st.s.tasks st.s.attests a) (hr : InputsSorted r.read.inputs) :
    SelfFrame (keepAttestations st ti r kept).s := by
  have hE := (keepEvidence_frame kept st hF hk).1
  rw [keepAttestations_eq]
  split
  · exact hE
  · have hR := KS.refl (keepEvidence st kept) hE
    refine KS.frame hE (KS.put hR rfl rfl rfl ⟨?_, ?_, ?_⟩)
    · rw [joinedOf_eq]; rfl
    · rw [joinedOf_eq]
      exact hr.filter _
    · rw [joinedOf_eq]
      exact clause_congr (hR.task ti).2.2 rfl rfl rfl rfl rfl rfl

theorem i64_cmp_lt {a b : Int64} : compare a b = .lt ↔ a < b := by
  simp [compare, compareOfLessAndEq]
  split <;> simp_all

/-! ## An own row no older than the evidence's -/

/-- The evidence's own row of `u` at `p`, where it has one, is of an earlier join attempt of `u`, or of its join attempt
and an entry no later than `e`. -/
def FreshAt (ev : List Attestation) (u : Task) (p e : Int64) : Prop :=
  (evidenceOf ev u.id u.id p).2 = true →
    (evidenceOf ev u.id u.id p).1.attempt < u.joinAttempt ∨
      (evidenceOf ev u.id u.id p).1.attempt = u.joinAttempt ∧ (evidenceOf ev u.id u.id p).1.entry ≤ e

/-- **An own row of the join attempt and of an entry no older than the evidence's is the row of its key** after
`putAttestation`, over evidence in key order. -/
theorem own_put_fresh {ev : List Attestation} {u : Task} {p e : Int64} {a : Attestation} (hs : EvSorted ev)
    (hf : FreshAt ev u p e) (h1 : a.task = u.id) (h2 : a.attester = u.id) (h3 : a.position = p)
    (h4 : a.attempt = u.joinAttempt) (h5 : a.entry = e) :
    evidenceOf (putAttestation ev a) u.id u.id p = (a, true) := by
  have hk : evidenceOf ev u.id u.id p = evidenceOf ev a.task a.attester a.position := by rw [h1, h2, h3]
  have hk' : evidenceOf (putAttestation ev a) u.id u.id p =
      evidenceOf (putAttestation ev a) a.task a.attester a.position := by rw [h1, h2, h3]
  rw [hk']
  refine evidenceOf_put_self hs fun ⟨hfound, hlt⟩ => ?_
  have hf' := hf (by rw [hk]; exact hfound)
  rw [hk] at hf'
  rw [Ordering.then_eq_lt] at hlt
  rcases hlt with hlt | ⟨heq, hlt⟩
  · rw [i64_cmp_lt, h4] at hlt
    rcases hf' with hf' | ⟨hf', -⟩
    · exact Int64.lt_irrefl (Int64.lt_trans hlt hf')
    · rw [hf'] at hlt; exact Int64.lt_irrefl hlt
  · rw [i64_cmp_lt, h5] at hlt
    have heq' : a.attempt = (evidenceOf ev a.task a.attester a.position).1.attempt :=
      Std.LawfulEqCmp.eq_of_compare heq
    rcases hf' with hf' | ⟨-, hf'⟩
    · rw [← heq', h4] at hf'; exact Int64.lt_irrefl hf'
    · exact absurd hlt (Int64.not_lt.mpr hf')

/-- After an own row of the join attempt and the entry `e` is the row of its key, the evidence is fresh for `e`. -/
theorem freshAt_of_row {ev : List Attestation} {u : Task} {p e : Int64} {a : Attestation}
    (h : evidenceOf ev u.id u.id p = (a, true)) (h4 : a.attempt = u.joinAttempt) (h5 : a.entry = e) :
    FreshAt ev u p e := by
  intro _
  rw [h]
  exact Or.inr ⟨h4, by rw [h5]; exact Int64.le_refl _⟩

/-- A row on another key keeps the evidence fresh. -/
theorem freshAt_put_ne {ev : List Attestation} {u : Task} {p e : Int64} {a : Attestation} (hf : FreshAt ev u p e)
    (hm : evMatch u.id u.id p a = false) : FreshAt (putAttestation ev a) u p e := by
  unfold FreshAt
  rw [evidenceOf_put_ne hm]
  exact hf

/-! ## The output of an event -/

/-- The output of an event keeps the frame of the reference `a`: it is the state of a stepping `KS a` holds of. -/
def KSR (a : Stepping) (p : State × List Effect) : Prop := ∃ y : Stepping, KS a y ∧ y.s = p.1

theorem ksR_mk {a x : Stepping} {l : List Effect} (h : KS a x) : KSR a (x.s, l) := ⟨x, h, rfl⟩

theorem ksR_ref {a : Stepping} {l : List Effect} (hF : SelfFrame a.s) : KSR a (a.s, l) := ⟨a, KS.refl a hF, rfl⟩

theorem ksR_pure {a : Stepping} {p : State × List Effect} (h : KSR a p) :
    KSR a (pure p : Id (State × List Effect)) := h

theorem ksR_run {a : Stepping} {x : Id (State × List Effect)} (h : KSR a x) : KSR a (Id.run x) := h

theorem ksR_ite {a : Stepping} {x y : Id (State × List Effect)} {c : Prop} [Decidable c] (hx : KSR a x)
    (hy : KSR a y) : KSR a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem ksR_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (State × List Effect)} (hm : KS a m)
    (hk : ∀ y, KS a y → KSR a (k y)) : KSR a (m >>= k : Id (State × List Effect)) := hk _ hm

theorem ksR_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)}
    {k : Stepping × β → Id (State × List Effect)} (hm : KS a (Id.run m).1)
    (hk : ∀ y : Stepping × β, KS a y.1 → KSR a (k y)) : KSR a (m >>= k : Id (State × List Effect)) := hk _ hm

theorem ksR_state {a : Stepping} {S : State} {l : List Effect} (h : KS a ⟨S, [], 0⟩) : KSR a (S, l) := ⟨_, h, rfl⟩

theorem KSR.frame {a : Stepping} {p : State × List Effect} (hF : SelfFrame a.s) (h : KSR a p) : SelfFrame p.1 := by
  obtain ⟨y, hy, he⟩ := h
  rw [← he]
  exact KS.frame hF hy

open Lean Elab Tactic Meta in
/-- One step of `KSR` by the head of the output the goal names, else `ks_step`. -/
elab "ksr_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isAppOf ``_root_.ProgressLine.Workflow.SelfCovStep.KSR then
    let x := tgt.appArg!.consumeMData
    if x.isLet then
      evalTactic (← `(tactic| dsimp only))
      return
    let env ← getEnv
    let t ← (match x.getAppFn.constName? with
      | some ``ite => `(tactic| first | split | apply ksR_ite)
      | some ``dite => `(tactic| split)
      | some ``Bind.bind => `(tactic| first | apply ksR_bind | apply ksR_bind_fst)
      | some ``Id.run => `(tactic| apply ksR_run)
      | some ``Pure.pure => `(tactic| apply ksR_pure)
      | some ``Prod.mk => `(tactic| first | apply ksR_mk | exact ksR_ref (by assumption) | apply ksR_state |
          fail "ksr_step")
      | some c =>
        if isMatcherCore env c then `(tactic| split)
        else throwError "ksr_step: no step for {x}"
      | none => throwError "ksr_step: no step for {x}" : TacticM (TSyntax `tactic))
    evalTactic t
  else
    evalTactic (← `(tactic| ks_step))

/-! ## The phase of a task's place -/

theorem phase_of_standing {t : Task} {p : Phase} (h : standing t = p) (h1 : p ≠ Admitted) (h2 : p ≠ Held)
    (h3 : p ≠ AwaitingChildren) (h4 : p ≠ Verifying) (h5 : p ≠ Done) : (stepAt t t.«at»).1.phase = p := by
  unfold standing at h
  split at h
  · rcases hs : stepAt t t.«at» with ⟨step, ok⟩
    rw [hs] at h
    dsimp only at h
    split at h
    · exact h
    · exact absurd h.symm h1
  · split at h
    · exact absurd h.symm h2
    · split at h
      · exact absurd h.symm h3
      · split at h
        · exact absurd h.symm h4
        · exact absurd h.symm h5

/-- A task whose place is no attesting phase may move on. -/
theorem MoveOK.of_phase {a x : Stepping} {ti : Nat} (hF : SelfFrame a.s) (h : KS a x)
    (h1 : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase ≠ Testing)
    (h2 : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase ≠ Reviewing)
    (h3 : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase ≠ StepPhase) :
    MoveOK a x ti := by
  intro _ ha
  rcases att_phase (KS.line hF h ti).2 ha with ⟨hp, -⟩ | ⟨hp, -⟩ | ⟨hp, -⟩
  · exact absurd hp h1
  · exact absurd hp h2
  · exact absurd hp h3

/-- A task standing at an implementation, a plan or a retro may move on. -/
theorem MoveOK.of_standing {a x : Stepping} {ti : Nat} (hF : SelfFrame a.s) (h : KS a x)
    (hs : standing (x.s.tasks.getD ti default) = Implementing ∨ standing (x.s.tasks.getD ti default) = Planning ∨
      standing (x.s.tasks.getD ti default) = Retro) : MoveOK a x ti := by
  rcases hs with hs | hs | hs <;>
    have hp := phase_of_standing hs (by decide) (by decide) (by decide) (by decide) (by decide) <;>
    exact MoveOK.of_phase hF h (by rw [hp]; decide) (by rw [hp]; decide) (by rw [hp]; decide)

/-! ## The events but the report -/

theorem delivered_frame (s : State) (e : Core.EffectID) (hF : SelfFrame s) :
    SelfFrame (closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e) Core.Delivered).s :=
  KS.frame (a := { s, effects := [], «at» := 0 }) hF (KS.closeOwed (KS.refl _ hF))

theorem settle_frame (s : State) (at_ : Core.Time) (hF : SelfFrame s) : SelfFrame (settle s at_).1 :=
  KS.frame (a := { s, effects := [], «at» := at_ }) hF
    (KS.returnLacking (KS.joinCarried (KS.releaseHeldRetro (KS.endOverRuns
      (KS.settleAttestations hF (KS.refl _ hF))))))

theorem settleStart_frame (s : State) (at_ : Core.Time) (p : StartPlace) (hF : SelfFrame s) :
    SelfFrame (settleStart s at_ p).1 :=
  KS.frame (a := { s, effects := [], «at» := at_ }) hF (KS.endOverRuns (KS.refl _ hF))

/-- The end of the merge run (`endMergeRun`, `Step.lean:598-609`) moots an owed task, emits an end_step and drops the
run from the open runs: no task, evidence or plan. -/
theorem KS.endMergeRun {a x : Stepping} {r : OpenRun} (h : KS a x) : KS a (endMergeRun x r) := by
  ok_unfold [Workflow.endMergeRun]
  repeat' ks_step

/-- Rule 2's pull request at the merge (`atMergePull`, `Step.lean:611-629`): it ends the open merge run, tells its
merger, or enters the task at its merge (`enter`, `EnterOK`). -/
theorem KS.atMergePull {a x : Stepping} {t : Task} {pr : PullRequest} (h : KS a x) (ht : EnterOK a t) :
    KS a (atMergePull x t pr) := by
  ok_unfold [Workflow.atMergePull]
  repeat' ks_step
  all_goals assumption

/-- A task of the reference at an index of its list is entered as `EnterOK` reads it (distinct ids). -/
theorem EnterOK.of_ref {s : State} {E : List Effect} {t : Core.Time} (hF : SelfFrame s) {i : Nat}
    (hi : i < s.tasks.length) : EnterOK { s, effects := E, «at» := t } (s.tasks.getD i default) := by
  show TaskOK s (taskIndex s.tasks (s.tasks.getD i default).id).1 (s.tasks.getD i default)
  rw [Rows.taskIndex_nodup hF.nodup hi]
  exact KS.task (KS.refl { s, effects := E, «at» := t } hF) i

set_option maxHeartbeats 1000000 in
theorem pullRequestEvent_frame (s : State) (at_ : Core.Time) (p : PullRequestEvent) (hF : SelfFrame s) :
    SelfFrame (pullRequestEvent s at_ p).1 := by
  have hF' : SelfFrame ({ s, effects := [], «at» := at_ } : Stepping).s := hF
  suffices H : KSR { s, effects := [], «at» := at_ } (pullRequestEvent s at_ p) from KSR.frame hF' H
  ok_unfold [Workflow.pullRequestEvent]
  repeat' ksr_step
  all_goals first
    | assumption
    | exact SettleFrame.taskIndex_bound (by simp_all)
    | exact EnterOK.of_ref hF (SettleFrame.taskIndex_bound (by simp_all))
    | exact MoveOK.of_standing hF' (KS.mk (KS.refl _ hF') rfl rfl rfl) (Or.inl (by simp_all))

theorem agentAvailable_frame (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hF : SelfFrame s) : SelfFrame (agentAvailable s at_ g point).1 := by
  have hF' : SelfFrame ({ s, effects := [], «at» := at_ } : Stepping).s := hF
  suffices H : KSR { s, effects := [], «at» := at_ } (agentAvailable s at_ g point) from KSR.frame hF' H
  ok_unfold [Workflow.agentAvailable]
  repeat' ksr_step
  all_goals try assumption

theorem awaitAgent_frame (s : State) (at_ : Core.Time) (start : Owe) (hF : SelfFrame s) :
    SelfFrame (awaitAgent s at_ start).1 := by
  have hR := KS.refl ({ s, effects := [], «at» := at_ } : Stepping) hF
  have hput : ∀ ti, KS { s, effects := [], «at» := at_ }
      { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := at_ } :=
    fun ti => KS.put hR rfl rfl rfl (TaskOK.waitNe (KS.task hR ti) rfl rfl rfl rfl rfl (by dsimp only; decide))
  rcases AwaitAgentRepeat.awaitAgent_cases s at_ start with hc | ⟨ti, -, -, -, -, hc⟩ | ⟨ti, stp, hT, -, -, hc⟩ |
      ⟨ti, stp, since, hT, -, hc⟩ <;> rw [hc]
  · exact hF
  · exact KS.frame (a := { s, effects := [], «at» := at_ }) hF (hput ti)
  · have hti : ti < s.tasks.length := by
      have := SettleFrame.taskIndex_bound (l := s.tasks) (id := start.task) (by rw [hT.1])
      rwa [hT.1] at this
    refine KS.frame (a := { s, effects := [], «at» := at_ }) hF (KS.enterReady (hput ti) ?_)
    exact EnterOK.of_at hR hti (TaskOK.waitNe (KS.task hR ti) rfl rfl rfl rfl rfl (by dsimp only; decide)) rfl
  · have hti : ti < s.tasks.length := by
      have := SettleFrame.taskIndex_bound (l := s.tasks) (id := start.task) (by rw [hT.1])
      rwa [hT.1] at this
    exact KS.frame (a := { s, effects := [], «at» := at_ }) hF
      (KS.waitAgent (KS.forgetRunningAgent (KS.mootOwed hR)) (KS.fresh_at hR hti))

end SelfCovStep

end Workflow

end ProgressLine
