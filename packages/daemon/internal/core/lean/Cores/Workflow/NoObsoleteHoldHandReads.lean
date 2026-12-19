import Cores.Workflow.NoObsoleteHold
import Cores.Workflow.OwnHeadRead
import Cores.Workflow.EntryZeroRuns

/-!
# No obsolete hold: what the reasons read of a task

The reasons (`HoldReason`) and the exclusion (`Unsettled`) of a task `t` that does not wait for its agent read `t`
itself, and of the state only: of every task, its id, needs, line, heads, whether its steps passed (`view`) and
whether it is an input done (`inputDone`), together its `form`; the plan's attests; the evidence; the rows of `t`'s
id; and whether a run of `t` stands at its place (`latestRunAt`). None reads another task's place or wait. So a step
that keeps these (`ReadsKept`) keeps the task's reasons and its exclusion (`ReadsKept.reasons`). The hand-on and the
engine's close acts change only what this frame leaves out for a task they do not move.
-/

namespace Workflow.NoObsoleteHold.Hand

open Workflow SettleAttest

set_option linter.unusedSimpArgs false

/-! ## The fields of another task the reasons read -/

/-- What the reasons read of a task of the list: its `view` and whether it is an input done. -/
def form (u : Task) : (String × List String × List LineStep × String × String × Bool) × Bool :=
  (view u, inputDone u)

/-- What the reasons of `t` read of a state is the same in `p` and `q`. -/
structure ReadsKept (p q : State) (t : Task) : Prop where
  forms : q.tasks.map form = p.tasks.map form
  attests : q.attests = p.attests
  evidence : q.evidence = p.evidence
  rows : ∀ pl r, rowOf q.rows t.id pl r = rowOf p.rows t.id pl r
  ran : (latestRunAt q.runs t.id t.«at»).2 = (latestRunAt p.runs t.id t.«at»).2

theorem getD_map_eq {β : Type} {f : Task → β} {a b : List Task} (h : a.map f = b.map f) (i : Nat) :
    f (a.getD i default) = f (b.getD i default) := by
  have h' := congrArg (fun l => l[i]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  rcases ha : a[i]? with _ | x <;> rcases hb : b[i]? with _ | y <;> simp_all

theorem views_of_forms {a b : List Task} (h : a.map form = b.map form) : a.map view = b.map view := by
  have := congrArg (List.map Prod.fst) h
  simpa [List.map_map, Function.comp_def, form] using this

theorem taskOf_form {a b : List Task} (h : a.map form = b.map form) (id : String) :
    (taskOf a id).2 = (taskOf b id).2 ∧ form (taskOf a id).1 = form (taskOf b id).1 := by
  unfold taskOf
  rw [taskIndex_ids (ids_of_view (views_of_forms h)) id]
  generalize taskIndex b id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · exact ⟨rfl, rfl⟩
  · exact ⟨rfl, getD_map_eq h i⟩

/-! ## The task found by id, read through its view -/

theorem taskOf_ok {a b : List Task} (h : a.map view = b.map view) (id : String) :
    (taskOf a id).2 = (taskOf b id).2 := (taskOf_view h id).1

theorem taskOf_passedHead {a b : List Task} (h : a.map view = b.map view) (id : String) :
    (taskOf a id).1.passedHead = (taskOf b id).1.passedHead := (view_eq (taskOf_view h id).2).2.2.2.1

theorem taskOf_stepsPassed {a b : List Task} (h : a.map view = b.map view) (id : String) :
    stepsPassed (taskOf a id).1 = stepsPassed (taskOf b id).1 := (view_eq (taskOf_view h id).2).2.2.2.2.2

theorem inputsDone_form {a b : List Task} (h : a.map form = b.map form) (t : Task) :
    inputsDone a t = inputsDone b t := by
  unfold inputsDone
  congr 1
  funext id
  obtain ⟨hok, hf⟩ := taskOf_form h id
  rw [hok, show inputDone (taskOf a id).1 = inputDone (taskOf b id).1 from congrArg Prod.snd hf]

/-! ## The attesters' reads -/

theorem attestedInputs_congr {s s' : State} (ha : s.attests = s'.attests) (hv : s.tasks.map view = s'.tasks.map view)
    {t u : Task} (hid : t.id = u.id) (hl : t.line = u.line) (hn : t.needs = u.needs) (p : Int64) :
    attestedInputs s t p = attestedInputs s' u p := by
  have h1 : stepAt t p = stepAt u p := by unfold stepAt; rw [hl]
  have h2 : implements t = implements u := by unfold implements; rw [hl]
  have h3 : lastImplementation t = lastImplementation u := by unfold lastImplementation; rw [hl]
  unfold attestedInputs
  rw [ha, h1, h2, h3, hid, implementationInputs_view hv, OwnHeadRead.implementationInputs_needs hn]

theorem attesterCovered_congr {s s' : State} (ha : s.attests = s'.attests) (hv : s.tasks.map view = s'.tasks.map view)
    (he : s.evidence = s'.evidence) {t u : Task} (hid : t.id = u.id) (hl : t.line = u.line) (hn : t.needs = u.needs) :
    attesterCovered s t = attesterCovered s' u := by
  have hp : ∀ p, isStepPlace t p = isStepPlace u p := by intro p; unfold isStepPlace stepAt; rw [hl]
  unfold attesterCovered
  simp only [hp, attestedInputs_congr ha hv hid hl hn, he, hid, hl, taskOf_passedHead hv, taskOf_stepsPassed hv]

/-- A loop over two task lists of the same views, whose passes agree on tasks of one view, ends alike. -/
theorem forIn_view {β : Type} {a b : List Task} (h : a.map view = b.map view) (init : β)
    (f g : Task → β → Id (ForInStep β)) (hf : ∀ u v r, view u = view v → f u r = g v r) :
    forIn a init f = forIn b init g := by
  induction a generalizing b init with
  | nil =>
    cases b with
    | nil => rfl
    | cons _ _ => simp at h
  | cons x xs ih =>
    cases b with
    | nil => simp at h
    | cons y ys =>
      simp only [List.map_cons, List.cons.injEq] at h
      rw [List.forIn_cons, List.forIn_cons, hf x y init h.1]
      congr 1
      funext r
      cases r with
      | done _ => rfl
      | yield r => exact ih h.2 r

theorem attestedPass_congr {s s' : State} (ha : s.attests = s'.attests) (hv : s.tasks.map view = s'.tasks.map view)
    (he : s.evidence = s'.evidence) (required : List String) :
    attestedPass s required = attestedPass s' required := by
  unfold attestedPass
  simp only [Id.run]
  congr 1
  apply forIn_view hv
  intro u v r huv
  obtain ⟨hid, hn, hl, -⟩ := view_eq huv
  have himp : implements u = implements v := by unfold implements; rw [hl]
  rw [attesterCovered_congr ha hv he hid hl hn, implementationInputs_view hv,
    OwnHeadRead.implementationInputs_needs hn, himp, hid, hl]

theorem growAttested_congr {s s' : State} (ha : s.attests = s'.attests) (hv : s.tasks.map view = s'.tasks.map view)
    (he : s.evidence = s'.evidence) : ∀ (fuel : Nat) (r : List String), growAttested s fuel r = growAttested s' fuel r
  | 0, _ => rfl
  | fuel + 1, r => by
    simp only [growAttested]
    rw [attestedPass_congr ha hv he r]
    split
    · rfl
    · split
      · exact growAttested_congr ha hv he fuel _
      · rfl

theorem taskAttested_congr {s s' : State} (ha : s.attests = s'.attests) (hv : s.tasks.map view = s'.tasks.map view)
    (he : s.evidence = s'.evidence) (id : String) : taskAttested s id = taskAttested s' id := by
  have hlen : s.tasks.length = s'.tasks.length := by simpa using congrArg List.length hv
  unfold taskAttested
  rw [hlen, growAttested_congr ha hv he]

theorem containsAttestationHeads_congr {s s' : State} (hv : s.tasks.map view = s'.tasks.map view)
    (he : s.evidence = s'.evidence) (t : Task) : containsAttestationHeads s t = containsAttestationHeads s' t := by
  unfold containsAttestationHeads
  simp only [implementationInputs_view hv, he, OwnHeadRead.reads_view hv, taskOf_ok hv, taskOf_passedHead hv]

/-- The ancestry read's inputs depend only on task views, evidence and the task's needs. -/
theorem readInputs_view {a b : State} {t : Task} (hv : a.tasks.map view = b.tasks.map view)
    (he : a.evidence = b.evidence) : readInputs a t = readInputs b t := by
  have hI : implementationInputs a.tasks t = implementationInputs b.tasks t := implementationInputs_view hv t
  have hR : ∀ x y, reads a.tasks x y = reads b.tasks x y := OwnHeadRead.reads_view hv
  have hN : neededAttestationHeads a t = neededAttestationHeads b t := by
    unfold neededAttestationHeads
    simp only [Id.run, hI, hR, taskOf_ok hv, taskOf_passedHead hv, he]
  unfold readInputs
  rw [joinInputs_view hv, hN]

theorem readStands_eq {p q : State} {t : Task} (h : ReadsKept p q t) : readStands q t = readStands p t := by
  unfold readStands
  rw [readInputs_view (views_of_forms h.forms) h.evidence]

theorem passedHeadCurrent_eq {p q : State} {t : Task} (h : ReadsKept p q t) :
    passedHeadCurrent q t = passedHeadCurrent p t := by
  unfold passedHeadCurrent
  rw [readStands_eq h]

/-! ## Each reader the reasons use -/

theorem joinReady_iff {p q : State} {t : Task} (h : ReadsKept p q t) : JoinReady q t ↔ JoinReady p t := by
  unfold JoinReady
  rw [joinInputs_view (views_of_forms h.forms)]

theorem joinedCurrent_eq {p q : State} {t : Task} (h : ReadsKept p q t) :
    joinedCurrent q.tasks t = joinedCurrent p.tasks t :=
  joinedCurrent_view (views_of_forms h.forms) t

theorem stepRow_eq {p q : State} {t : Task} (h : ReadsKept p q t) : stepRow q t = stepRow p t := by
  unfold stepRow rowAt
  rw [h.rows]

theorem reviewLets_iff {p q : State} {t : Task} (h : ReadsKept p q t) : ReviewLets q t ↔ ReviewLets p t := by
  unfold ReviewLets
  rw [stepRow_eq h]

theorem complete_iff {p q : State} {t : Task} (h : ReadsKept p q t) :
    AttestationComplete q t ↔ AttestationComplete p t := by
  have hv := views_of_forms h.forms
  unfold AttestationComplete
  rw [inputsDone_form h.forms, joinedCurrent_view hv, taskAttested_congr h.attests hv h.evidence,
    attesterCovered_congr h.attests hv h.evidence rfl rfl rfl, containsAttestationHeads_congr hv h.evidence,
    passedHeadCurrent_eq h]

theorem others_done_iff {a b : List Task} (h : a.map form = b.map form) (id : String) :
    (∀ u ∈ a, u.id ≠ id → inputDone u = true) ↔ (∀ u ∈ b, u.id ≠ id → inputDone u = true) := by
  have key : ∀ {a b : List Task}, a.map form = b.map form →
      (∀ u ∈ a, u.id ≠ id → inputDone u = true) → ∀ u ∈ b, u.id ≠ id → inputDone u = true := by
    intro a b h ha u hu hid
    have hm : form u ∈ a.map form := by rw [h]; exact List.mem_map_of_mem hu
    obtain ⟨v, hv, hvu⟩ := List.mem_map.1 hm
    have h1 : v.id = u.id := congrArg (fun x => x.1.1) hvu
    have h2 : inputDone v = inputDone u := congrArg Prod.snd hvu
    rw [← h2]
    exact ha v hv (h1 ▸ hid)
  exact ⟨key h, key h.symm⟩

theorem gateOpen_iff {p q : State} {t : Task} (h : ReadsKept p q t) : GateOpen q t ↔ GateOpen p t := by
  unfold GateOpen
  rw [others_done_iff h.forms, complete_iff h]

theorem readLacksInput_eq {p q : State} {t : Task} (h : ReadsKept p q t) : readLacksInput q t = readLacksInput p t := by
  have hv := views_of_forms h.forms
  unfold readLacksInput
  rw [inputsDone_form h.forms, readStands_eq h, joinedCurrent_view hv, containsAttestationHeads_congr hv h.evidence]

theorem unreadable_eq {p q : State} {t : Task} (h : ReadsKept p q t) : unreadable q t = unreadable p t := by
  unfold unreadable
  rw [inputsDone_form h.forms, readInputs_view (views_of_forms h.forms) h.evidence, readStands_eq h, h.ran]

theorem returnsLacking_eq {p q : State} {t : Task} (h : ReadsKept p q t) : returnsLacking q t = returnsLacking p t := by
  unfold returnsLacking
  rw [h.attests, readLacksInput_eq h, unreadable_eq h]

theorem rejoinsUnread_eq {p q : State} {t : Task} (h : ReadsKept p q t) : rejoinsUnread q t = rejoinsUnread p t := by
  unfold rejoinsUnread
  rw [h.attests, unreadable_eq h]

theorem rejoinsIdle_iff {p q : State} {t : Task} (h : ReadsKept p q t) : RejoinsIdle q t ↔ RejoinsIdle p t := by
  unfold RejoinsIdle
  rw [joinReady_iff h, joinedCurrent_eq h]

theorem movesNow_iff {p q : State} {t : Task} (h : ReadsKept p q t) : MovesNow q t ↔ MovesNow p t := by
  unfold MovesNow
  rw [returnsLacking_eq h, rejoinsUnread_eq h, rejoinsIdle_iff h]

/-! ## The reasons and the exclusion -/

/-- A task that does not wait for its agent keeps its reasons and its exclusion where what they read is kept. -/
theorem ReadsKept.reasons {p q : State} {t : Task} (h : ReadsKept p q t)
    (hw : ¬ (t.state = TaskRunning ∧ t.wait = WaitAgent)) :
    (HoldReason p t → HoldReason q t) ∧ (Unsettled p t → Unsettled q t) := by
  refine ⟨fun hr => ?_, fun hu => ?_⟩
  · unfold HoldReason at hr ⊢
    unfold JoinPending NeedsUnpassed ApprovalPending GateShut AttestationPending at hr ⊢
    rw [joinReady_iff h, reviewLets_iff h, gateOpen_iff h, returnsLacking_eq h, complete_iff h, movesNow_iff h]
    rcases hr with ha | hr
    · exact absurd ⟨ha.1, ha.2.1⟩ hw
    · exact Or.inr hr
  · unfold Unsettled FinishMissed RejoinMissed MoveMissed at hu ⊢
    rw [complete_iff h, rejoinsIdle_iff h, joinReady_iff h, reviewLets_iff h, gateOpen_iff h]
    exact hu

/-- info: 'Workflow.NoObsoleteHold.Hand.ReadsKept.reasons' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReadsKept.reasons

/-! ## What the writes of the hand-on and the close acts keep -/

/-- A list with one task written as another of the same `f`. -/
theorem map_set_same {β : Type} {f : Task → β} {l : List Task} {k : Nat} {u : Task}
    (h : f u = f (l.getD k default)) : (l.set k u).map f = l.map f := by
  apply List.ext_getElem (by simp)
  intro n h1 h2
  simp only [List.length_map, List.length_set] at h1 h2
  rw [List.getElem_map, List.getElem_map, List.getElem_set]
  split
  · rename_i hk
    subst hk
    rw [h]
    simp [List.getD_eq_getElem?_getD, h2]
  · rfl

/-- A held start's entry clears at most a reviewer's decision of the row of its own task. -/
theorem rowOf_agentRows_ne {rows : List Row} {u : Task} {step : LineStep} {id : String} (h : u.id ≠ id)
    (pl : Int64) (r : String) : rowOf (agentRows rows u step) id pl r = rowOf rows id pl r := by
  unfold agentRows
  split
  · rename_i hc
    have hf : (rowOf rows u.id u.«at» step.role).2 = true := by
      simp only [Bool.and_eq_true] at hc
      exact hc.1.1.2
    exact rowOf_putRow_ne (by rw [(rowOf_key hf).1]; exact h) pl r
  · rfl

/-- A run put in for one task leaves whether a run of another task stands at a place. -/
theorem ran_putRun_ne {runs : List Run} {r : Run} {id : String} (h : r.task ≠ id) (pl : Int64) :
    (latestRunAt (putRun runs r) id pl).2 = (latestRunAt runs id pl).2 := by
  rw [EntryZeroRuns.latestRunAt_ran, EntryZeroRuns.latestRunAt_ran]
  unfold putRun
  apply Bool.eq_iff_iff.2
  simp only [List.any_eq_true]
  constructor
  · rintro ⟨y, hy, hp⟩
    rcases mem_put_cases hy with rfl | hy
    · simp only [EntryZeroRuns.atPlace, Bool.and_eq_true, beq_iff_eq] at hp
      exact absurd hp.1 h
    · exact ⟨y, hy, hp⟩
  · rintro ⟨y, hy, hp⟩
    refine ⟨y, mem_put_of_mem hy fun he => ?_, hp⟩
    simp only [Ordering.then_eq_eq] at he
    have hyr : y.task = r.task := Std.LawfulEqOrd.eq_of_compare he.1
    simp only [EntryZeroRuns.atPlace, Bool.and_eq_true, beq_iff_eq] at hp
    exact h (hyr.symm.trans hp.1)

/-- Two tasks of a list of distinct ids with one id are one task. -/
theorem eq_of_id {a b : Task} : ∀ {l : List Task}, (l.map (·.id)).Nodup → a ∈ l → b ∈ l → a.id = b.id → a = b
  | [], _, ha, _, _ => absurd ha List.not_mem_nil
  | c :: l, hN, ha, hb, h => by
    rw [List.map_cons, List.nodup_cons] at hN
    rcases List.mem_cons.1 ha with rfl | ha' <;> rcases List.mem_cons.1 hb with rfl | hb'
    · rfl
    · exact absurd (h ▸ List.mem_map_of_mem (f := (·.id)) hb') hN.1
    · exact absurd (h.symm ▸ List.mem_map_of_mem (f := (·.id)) ha') hN.1
    · exact eq_of_id hN.2 ha' hb' h

/-! ## The axioms check -/

/-- info: 'Workflow.NoObsoleteHold.Hand.getD_map_eq' depends on axioms: [propext] -/
#guard_msgs in #print axioms getD_map_eq
/-- info: 'Workflow.NoObsoleteHold.Hand.views_of_forms' depends on axioms: [propext] -/
#guard_msgs in #print axioms views_of_forms
/-- info: 'Workflow.NoObsoleteHold.Hand.taskOf_form' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms taskOf_form
/-- info: 'Workflow.NoObsoleteHold.Hand.taskOf_ok' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms taskOf_ok
/-- info: 'Workflow.NoObsoleteHold.Hand.taskOf_passedHead' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms taskOf_passedHead
/-- info: 'Workflow.NoObsoleteHold.Hand.taskOf_stepsPassed' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms taskOf_stepsPassed
/-- info: 'Workflow.NoObsoleteHold.Hand.inputsDone_form' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms inputsDone_form
/-- info: 'Workflow.NoObsoleteHold.Hand.attestedInputs_congr' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms attestedInputs_congr
/-- info: 'Workflow.NoObsoleteHold.Hand.attesterCovered_congr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attesterCovered_congr
/-- info: 'Workflow.NoObsoleteHold.Hand.forIn_view' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms forIn_view
/-- info: 'Workflow.NoObsoleteHold.Hand.attestedPass_congr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestedPass_congr
/-- info: 'Workflow.NoObsoleteHold.Hand.growAttested_congr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms growAttested_congr
/-- info: 'Workflow.NoObsoleteHold.Hand.taskAttested_congr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms taskAttested_congr
/--
info: 'Workflow.NoObsoleteHold.Hand.containsAttestationHeads_congr' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms containsAttestationHeads_congr
/-- info: 'Workflow.NoObsoleteHold.Hand.readInputs_view' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readInputs_view
/-- info: 'Workflow.NoObsoleteHold.Hand.readStands_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readStands_eq
/-- info: 'Workflow.NoObsoleteHold.Hand.passedHeadCurrent_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passedHeadCurrent_eq
/-- info: 'Workflow.NoObsoleteHold.Hand.joinReady_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms joinReady_iff
/-- info: 'Workflow.NoObsoleteHold.Hand.joinedCurrent_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms joinedCurrent_eq
/-- info: 'Workflow.NoObsoleteHold.Hand.stepRow_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stepRow_eq
/-- info: 'Workflow.NoObsoleteHold.Hand.reviewLets_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewLets_iff
/-- info: 'Workflow.NoObsoleteHold.Hand.complete_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms complete_iff
/-- info: 'Workflow.NoObsoleteHold.Hand.others_done_iff' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms others_done_iff
/-- info: 'Workflow.NoObsoleteHold.Hand.gateOpen_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gateOpen_iff
/-- info: 'Workflow.NoObsoleteHold.Hand.readLacksInput_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readLacksInput_eq
/-- info: 'Workflow.NoObsoleteHold.Hand.unreadable_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unreadable_eq
/-- info: 'Workflow.NoObsoleteHold.Hand.returnsLacking_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnsLacking_eq
/-- info: 'Workflow.NoObsoleteHold.Hand.rejoinsUnread_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoinsUnread_eq
/-- info: 'Workflow.NoObsoleteHold.Hand.rejoinsIdle_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoinsIdle_iff
/-- info: 'Workflow.NoObsoleteHold.Hand.movesNow_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms movesNow_iff
/-- info: 'Workflow.NoObsoleteHold.Hand.map_set_same' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms map_set_same
/-- info: 'Workflow.NoObsoleteHold.Hand.rowOf_agentRows_ne' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowOf_agentRows_ne
/-- info: 'Workflow.NoObsoleteHold.Hand.ran_putRun_ne' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ran_putRun_ne
/-- info: 'Workflow.NoObsoleteHold.Hand.eq_of_id' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms eq_of_id

end Workflow.NoObsoleteHold.Hand
