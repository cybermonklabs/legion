import Cores.Workflow.C5Reach
import Cores.Workflow.StaleGate

/-!
# A task never leaves its merge while a rerun is owed (INFRA-6532 S3)

LEGION, 2026-12-18 15:32Z (R24's order; A8): a step whose pass went stale runs again in place while its task stands at
its merge, and the merger merges only once each of them passed again. So a task with a rerun owed (`Task.reruns`) never
leaves its merge: it stands there until its reruns are done, or a return leaves the merge, which drops them first
(LEGION's Q2: "that return leaves the merge"). At a review step that runs again at the merge, a request for changes on
work already on main passes that run (`rerunPassed`), as the copy's `settleRound` reads the rerun first.

- `KeepsMerge`: a task stands at its merge, or owes no rerun.
- `SettleKeepsMerge`: the round settled at a review step that runs again at the merge leaves its task `KeepsMerge`
  (`settleRound_keeps_merge`). `Faults/RoundRerunsDropped.lean` plants the order before 15:32Z and refutes it.
-/

namespace Workflow.MergeKept

open Workflow Workflow.C5Reach

/-- A task stands at its merge, or owes no rerun. -/
def KeepsMerge (u : Task) : Prop := standing u = Merging ∨ u.reruns = []

/-- `u` owes no rerun where it has the id `id`. -/
def FreeOf (id : String) (u : Task) : Prop := u.id = id → u.reruns = []

/-- No task of `l` with the id `id` owes a rerun. -/
def NoReruns (id : String) (l : List Task) : Prop := ∀ T ∈ l, FreeOf id T

/-- A newly owed rerun after entry can only be the selected reviewer at the merge. -/
def ReviewRerunsOnly (id : String) (l : List Task) : Prop :=
  ∀ t ∈ l, t.id = id →
    t.reruns = [] ∨
      standing t = Merging ∧ t.reruns = [rolePlace t Reviewer] ∧
        (stepAt t (rolePlace t Reviewer)).1.role = Reviewer

theorem NoReruns.reviewOnly {l : List Task} (h : NoReruns id l) : ReviewRerunsOnly id l :=
  fun t ht hid => Or.inl (h t ht hid)

theorem reviewOnly_afterEntry (st : Stepping) (t : Task) (step : LineStep) (id : String)
    (bounded : ∀ u ∈ st.s.tasks, u.line.length < 2 ^ 62) (before : NoReruns id st.s.tasks) :
    ReviewRerunsOnly id (afterEntry st t step).s.tasks := by
  by_cases same : (afterEntry st t step).s.tasks = st.s.tasks
  · rw [same]
    exact before.reviewOnly
  obtain ⟨merge, valid, earlier⟩ := Rows.afterEntry_changed_site st t step same
  let ti := (taskIndex st.s.tasks t.id).1
  let u := st.s.tasks.getD ti default
  have hwrite := (Rows.afterEntry_tasks st t step).resolve_left same
  change (afterEntry st t step).s.tasks =
    putTask st.s.tasks ti { u with reruns := joinReruns u [rolePlace u Reviewer] } at hwrite
  by_cases hi : ti < st.s.tasks.length
  · have mem : u ∈ st.s.tasks := Rows.getD_mem hi
    have length := bounded u mem
    rw [hwrite]
    intro out hm hid
    rcases List.mem_or_eq_of_mem_set hm with hm | rfl
    · exact Or.inl (before out hm hid)
    · have empty : u.reruns = [] := before u mem hid
      have ok : (stepAt u (rolePlace u Reviewer)).2 = true := by
        have hvalid : isStepPlace u (rolePlace u Reviewer) = true := valid
        simp only [isStepPlace, Bool.and_eq_true] at hvalid
        exact hvalid.1.1
      have only := StaleGate.joinReruns_singleton length empty ok
      have role := CaseRules.rolePlace_selects_role length earlier valid
      exact Or.inr ⟨merge, only, role⟩
  · have keep : (afterEntry st t step).s.tasks = st.s.tasks := by
      simpa only [putTask, List.set_eq_of_length_le (Nat.le_of_not_gt hi)] using hwrite
    exact (same keep).elim

theorem FreeOf.fields {id : String} {t u : Task} (h : FreeOf id t) (h1 : u.id = t.id) (h2 : u.reruns = t.reruns) :
    FreeOf id u := fun hu => h2.trans (h (h1.symm.trans hu))

theorem freeOf_default (id : String) : FreeOf id (default : Task) := fun _ => rfl

theorem NoReruns.getD {id : String} {l : List Task} (h : NoReruns id l) (i : Nat) : FreeOf id (l.getD i default) := by
  rw [List.getD_eq_getElem?_getD]
  cases hi : l[i]? with
  | none => exact freeOf_default id
  | some T => exact h T (List.mem_of_getElem? hi)

theorem NoReruns.set {id : String} {l : List Task} {i : Nat} {u : Task} (h : NoReruns id l) (hu : FreeOf id u) :
    NoReruns id (l.set i u) := by
  intro T hT
  rcases List.mem_or_eq_of_mem_set hT with hT | rfl
  · exact h T hT
  · exact hu

set_option hygiene false in
/-- Closes a `FreeOf` goal of a task the step helpers write. -/
macro "freeok" : tactic => `(tactic| first
  | assumption
  | exact FreeOf.fields (by assumption) rfl rfl
  | exact FreeOf.fields (NoReruns.getD (by assumption) _) rfl rfl
  | exact NoReruns.getD (by assumption) _)

set_option hygiene false in
/-- Closes a `NoReruns` goal on a list built from a `NoReruns` list by the step helpers. -/
macro "free_close" : tactic => `(tactic| (
  (try simp only [emit_tasks, tellEnded_tasks, mootOwed_tasks, owe_tasks, forget_tasks, remember_tasks,
    rememberHeld_tasks, mootAgentTask_tasks', putTask])
  repeat (first
    | assumption
    | (apply NoReruns.set (by assumption); freeok)
    | (apply NoReruns.set; freeok))))

variable {id : String}

theorem free_holdsStart {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : NoReruns id x.s.tasks) (ht : FreeOf id t) : NoReruns id (holdsStart x t mb c reason n).2.s.tasks := by
  unfold holdsStart holdRetro awaitChildren
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals free_close

theorem free_waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : NoReruns id x.s.tasks) (ht : FreeOf id t) : NoReruns id (waitAgent x t step start since).s.tasks := by
  unfold waitAgent
  dsimp only [Id.run, pure, bind]
  simp only [emit_tasks, mootAgentTask_tasks', putTask]
  exact h.set (FreeOf.fields ht rfl rfl)

theorem free_takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : NoReruns id x.s.tasks) (ht : FreeOf id t) : NoReruns id (takeMerge x t step claim n).s.tasks := by
  unfold takeMerge
  dsimp only [Id.run, pure, bind]
  free_close

set_option backward.split false in
theorem free_enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : NoReruns id x.s.tasks) (ht : FreeOf id t) :
    NoReruns id (enterReady x t step claim mb c reason n fromAgent failed).s.tasks := by
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals (try simp only [emit_tasks, tellEnded_tasks, mootOwed_tasks, owe_tasks, remember_tasks,
    mootAgentTask_tasks'])
  all_goals first
    | exact h
    | exact free_takeMerge (by (try simp only [mootOwed_tasks, mootAgentTask_tasks']); exact h) ht

private def LinesBounded (l : List Task) : Prop := ∀ u ∈ l, u.line.length < 2 ^ 62

private theorem boundedSet {l : List Task} {i : Nat} {t : Task}
    (h : LinesBounded l) (ht : t.line.length < 2 ^ 62) : LinesBounded (l.set i t) := by
  intro u hu
  rcases List.mem_or_eq_of_mem_set hu with hu | rfl
  · exact h u hu
  · exact ht

private theorem boundedGetD {l : List Task} (h : LinesBounded l) (i : Nat) :
    (l.getD i default).line.length < 2 ^ 62 := by
  by_cases hi : i < l.length
  · exact h _ (Rows.getD_mem hi)
  · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]
    decide

private theorem boundedFrame {a b : List Task} {i : Nat} (ha : LinesBounded a)
    (hf : Rows.Frame i a b) : LinesBounded b := by
  intro u hu
  obtain ⟨j, hj, hget⟩ := List.getElem_of_mem hu
  have hu' : b.getD j default = u := by simpa [List.getD_eq_getElem?_getD, hj] using hget
  rw [← hu']
  by_cases hji : j = i
  · subst j
    rw [show (b.getD i default).line = (a.getD i default).line from congrArg (fun k => k.2.2.2) hf.2.2]
    exact boundedGetD ha i
  · rw [hf.2.1 j hji]
    exact boundedGetD ha j

private theorem boundedHoldsStart (x : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (hx : LinesBounded x.s.tasks) (ht : t.line.length < 2 ^ 62) :
    LinesBounded (holdsStart x t mb c reason n).2.s.tasks := by
  unfold holdsStart holdRetro awaitChildren
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals (simp only [emit_tasks, tellEnded_tasks, mootOwed_tasks, owe_tasks, forget_tasks, remember_tasks,
    rememberHeld_tasks, mootAgentTask_tasks', putTask])
  all_goals first | exact hx | exact boundedSet hx ht

private theorem boundedEnterReady (x : Stepping) (t : Task) (step : LineStep) (claim reason : String)
    (mb : Bool) (c : Handoff) (n : Notice) (failed : FailedInput)
    (h : LinesBounded x.s.tasks) (ht : t.line.length < 2 ^ 62) :
    LinesBounded (enterReady x t step claim mb c reason n false failed).s.tasks := by
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals (try simp only [emit_tasks, tellEnded_tasks, mootOwed_tasks, owe_tasks, remember_tasks,
    mootAgentTask_tasks'])
  all_goals first
    | exact h
    | (unfold takeMerge
       simp only [emit_tasks, tellEnded_tasks, mootOwed_tasks, forget_tasks, mootAgentTask_tasks', putTask]
       exact boundedSet h ht)

/-- Off merge an entry leaves no reruns. At the merge it may queue exactly the selected reviewer's
step when it discovers a saved approval with no completion behind it. The line bound is the
representability clause of `Rows.Contract`; it prevents the `Int64` place counter from wrapping. -/
theorem free_enter {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : NoReruns id x.s.tasks) (ht : FreeOf id t)
    (bounded : ∀ u ∈ x.s.tasks, u.line.length < 2 ^ 62) (boundedEntry : t.line.length < 2 ^ 62) :
    ReviewRerunsOnly id (enter x t mb c reason n).s.tasks := by
  have h1 : NoReruns id (holdsStart (forgetRunningAgent x t.id) t mb c reason n).2.s.tasks :=
    free_holdsStart (by rw [forget_tasks]; exact h) ht
  have hB : LinesBounded (holdsStart (forgetRunningAgent x t.id) t mb c reason n).2.s.tasks :=
    boundedHoldsStart _ _ _ _ _ _ (by rw [forget_tasks]; exact bounded) boundedEntry
  unfold enter
  simp only []
  generalize holdsStart (forgetRunningAgent x t.id) t mb c reason n = q at h1 hB ⊢
  obtain ⟨b, st'⟩ := q
  cases b <;> dsimp only [Id.run, pure, bind] at h1 hB ⊢
  · simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals (try simp only [tellEnded_tasks])
    all_goals first
      | with_reducible exact h1.reviewOnly
      | with_reducible exact (free_waitAgent (by (try simp only [mootOwed_tasks]); exact h1)
          (NoReruns.getD h1 _)).reviewOnly
      | (apply reviewOnly_afterEntry
         · apply boundedEnterReady
           · exact hB
           · exact boundedGetD hB _
         · exact free_enterReady h1 (NoReruns.getD h1 _))
  · simp only [↓reduceIte]
    rw [rememberHeld_tasks]
    exact h1.reviewOnly

/-- A return to an actual non-merge destination cannot queue a review in `afterEntry`. -/
theorem free_enter_off_merge {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : NoReruns id x.s.tasks) (ht : FreeOf id t)
    (stored : Rows.key t = Rows.key (x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default))
    (away : (stepAt t t.«at»).1.phase ≠ Merging) :
    NoReruns id (enter x t mb c reason n).s.tasks := by
  have h1 : NoReruns id (holdsStart (forgetRunningAgent x t.id) t mb c reason n).2.s.tasks :=
    free_holdsStart (by rw [forget_tasks]; exact h) ht
  have f : Rows.Frame (taskIndex x.s.tasks t.id).1 x.s.tasks
      (holdsStart (forgetRunningAgent x t.id) t mb c reason n).2.s.tasks := by
    simpa only [forget_tasks] using
      Rows.holdsStart_frame (forgetRunningAgent x t.id) t mb c reason n (by simpa only [forget_tasks] using stored)
  unfold enter
  simp only []
  generalize holdsStart (forgetRunningAgent x t.id) t mb c reason n = q at h1 f ⊢
  obtain ⟨b, s'⟩ := q
  cases b <;> dsimp only [Id.run, pure, bind] at h1 f ⊢
  · let u := s'.s.tasks.getD (taskIndex s'.s.tasks t.id).1 default
    have keyEq : Rows.key u = Rows.key t := by
      dsimp [u]
      rw [f.taskIndex]
      exact f.2.2.trans stored.symm
    have sameLine : u.line = t.line := congrArg (fun k => k.2.2.2) keyEq
    have samePlace : u.«at» = t.«at» := congrArg (fun k => k.2.1) keyEq
    have away' : (stepAt u u.«at»).1.phase ≠ Merging := by
      rw [Rows.stepAt_congr sameLine, samePlace]
      exact away
    simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals (try simp only [tellEnded_tasks])
    all_goals first
      | with_reducible exact h1
      | with_reducible exact free_waitAgent (by (try simp only [mootOwed_tasks]); exact h1) (NoReruns.getD h1 _)
      | (rw [Rows.afterEntry_of_ne _ _ _ away']; exact free_enterReady h1 (NoReruns.getD h1 _))
  · simp only [↓reduceIte]
    rw [rememberHeld_tasks]
    exact h1

theorem NoReruns.setAt {l : List Task} {i : Nat} {u : Task} (h : NoReruns id l) (hu : i < l.length → FreeOf id u) :
    NoReruns id (l.set i u) := by
  by_cases hi : i < l.length
  · exact h.set (hu hi)
  · rw [List.set_eq_of_length_le (Nat.le_of_not_gt hi)]
    exact h

theorem free_waitAttestation {st : Stepping} {ti : Nat} (h : NoReruns id st.s.tasks) :
    NoReruns id (waitAttestation st ti).s.tasks := by
  unfold waitAttestation
  dsimp only
  split
  · show NoReruns id ((forgetRunningAgent _ _).s.tasks.set ti _)
    rw [forget_tasks, mootOwed_tasks]
    exact h.set (FreeOf.fields (h.getD ti) rfl rfl)
  · exact h

theorem contractSameTasks {a b : State} (h : Rows.Contract a) (ht : b.tasks = a.tasks) :
    Rows.Contract b := by
  unfold Rows.Contract at h ⊢
  simpa only [ht] using h

theorem contractFrame {a b : State} {i : Nat} (h : Rows.Contract a) (hf : Rows.Frame i a.tasks b.tasks) :
    Rows.Contract b := by
  have readLine : ∀ t ∈ b.tasks, ∃ u ∈ a.tasks, t.line = u.line := by
    intro t ht
    obtain ⟨j, hj, he⟩ := List.getElem_of_mem ht
    have hget : b.tasks.getD j default = t := by simpa [List.getD_eq_getElem?_getD, hj] using he
    have hj' : j < a.tasks.length := by rw [← hf.1]; exact hj
    refine ⟨_, Rows.getD_mem hj', ?_⟩
    have hl : (b.tasks.getD j default).line = (a.tasks.getD j default).line :=
      congrArg (fun k => k.2.2.2) (hf.key_eq j)
    simpa only [hget] using hl
  refine ⟨by rw [hf.ids]; exact h.1, ?_, ?_⟩
  · intro t ht step hs himpl
    obtain ⟨u, hu, hl⟩ := readLine t ht
    exact h.2.1 u hu step (hl ▸ hs) himpl
  · intro t ht
    obtain ⟨u, hu, hl⟩ := readLine t ht
    rw [hl]
    exact h.2.2 u hu

private theorem contractPut {s : State} {i : Nat} {t : Task} (h : Rows.Contract s)
    (hi : i < s.tasks.length) (hid : (s.tasks.getD i default).id = t.id)
    (hl : t.line = (s.tasks.getD i default).line) :
    Rows.Contract { s with tasks := putTask s.tasks i t } := by
  refine ⟨by rw [putTask, SettleFrame.map_id_set hid]; exact h.1, ?_, ?_⟩
  · intro u hu
    rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · exact h.2.1 u hu
    · intro step hs himpl
      exact h.2.1 _ (Rows.getD_mem hi) step (hl ▸ hs) himpl
  · intro u hu
    rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · exact h.2.2 u hu
    · rw [hl]
      exact h.2.2 _ (Rows.getD_mem hi)

theorem free_returnInputStep {p : Stepping} {t : Task} {row : Row} {c : Handoff} {i : String}
    (h : NoReruns id p.s.tasks) (hc : Rows.Contract p.s) :
    NoReruns id (returnInputStep p t row c i).s.tasks ∧ Rows.Contract (returnInputStep p t row c i).s := by
  unfold returnInputStep
  dsimp only
  split
  · exact ⟨h, hc⟩
  · rename_i taken
    let k := (taskIndex p.s.tasks i).1
    let input := p.s.tasks.getD k default
    have hn : lastImplementation input ≠ 0 := fun he => taken (by simpa [input, k, he])
    have hi : k < p.s.tasks.length := by
      by_contra hg
      have hd : input = default := by simp [input, List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega : p.s.tasks.length ≤ k)]
      exact hn (by rw [hd]; decide)
    have hm : input ∈ p.s.tasks := Rows.getD_mem hi
    have hiStep := ((Rows.lastImplementation_spec input (hc.2.2 input hm)).1 hn).2
    have off : (stepAt input (lastImplementation input)).1.phase ≠ Merging :=
      (hc.2.1 input hm _ (Rows.mem_of_stepAt hiStep) hiStep).2.2
    let mv := returnedInput p.s i
    let L := leftFrom p input (lastImplementation input)
    let q : Stepping := { L with s.tasks := putTask L.s.tasks k mv }
    have hLt : L.s.tasks = p.s.tasks := C5Reach.leftFrom_tasks _ _ _
    have hi' : k < L.s.tasks.length := by rw [hLt]; exact hi
    have hSelf : (taskIndex p.s.tasks mv.id).1 = k := Rows.taskIndex_getD_self p.s.tasks i
    have hMap : q.s.tasks.map (·.id) = p.s.tasks.map (·.id) := by
      dsimp only [q]
      rw [hLt, putTask, SettleFrame.map_id_set (show (p.s.tasks.getD k default).id = mv.id from rfl)]
    have hqk : (taskIndex q.s.tasks mv.id).1 = k :=
      (congrArg Prod.fst (SettleFrame.taskIndex_ids hMap mv.id)).trans hSelf
    have hkey : Rows.key mv = Rows.key (q.s.tasks.getD (taskIndex q.s.tasks mv.id).1 default) := by
      rw [hqk]
      exact congrArg Rows.key (Rows.putTask_getD_same hi').symm
    have hQc : Rows.Contract q.s := by
      apply contractPut (contractSameTasks hc hLt) hi'
      · rw [hLt]; rfl
      · rw [hLt]; rfl
    have hQ : NoReruns id q.s.tasks := by rw [show q.s.tasks = putTask L.s.tasks k mv from rfl, hLt]; exact h.set (fun _ => rfl)
    have h1 := free_enter_off_merge (x := q) (t := mv) (mb := true) (c := c) (reason := "") (n := default)
      hQ (fun _ => rfl) hkey off
    have h2 := contractFrame hQc (Rows.enter_frame q mv true c "" default hkey)
    change NoReruns id (markAgentWait
      { enter q mv true c "" default with effects := oweFailedFrom (enter q mv true c "" default).effects
        L.effects.length i (returnWhy p.s t row i) } L.effects.length i (returnWhy p.s t row i)).s.tasks ∧ _
    obtain ⟨ws, hws⟩ := markAgentWait_eq
      { enter q mv true c "" default with effects := oweFailedFrom (enter q mv true c "" default).effects
        L.effects.length i (returnWhy p.s t row i) } L.effects.length i (returnWhy p.s t row i)
    rw [hws]
    exact ⟨h1, h2⟩

theorem free_returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : NoReruns id st.s.tasks)
    (hc : Rows.Contract st.s) :
    NoReruns id (returnAttested st ti c).2.s.tasks ∧ Rows.Contract (returnAttested st ti c).2.s := by
  by_cases hg : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_pure, hg, ↓reduceIte]
    exact ⟨h, hc⟩
  by_cases hf : (failedFor st ti).length == 0
  · unfold Workflow.returnAttested
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact ⟨h, hc⟩
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor st ti ≠ [] := by
    intro hn; rw [hn] at hf; exact hf rfl
  rw [returnAttested_input_trace st ti c ha himp hins hf']
  rw [returnInputTrace_loop]
  refine forIn_keep (fun q : Stepping => NoReruns id q.s.tasks ∧ Rows.Contract q.s) ?_
    fun _ _ p hp => free_returnInputStep hp.1 hp.2
  unfold failedTells
  have waitFrame : Rows.Frame ti st.s.tasks (waitAttestation st ti).s.tasks := by
    unfold waitAttestation
    dsimp only
    split
    · rw [forget_tasks, mootOwed_tasks]
      exact Rows.Frame.put rfl
    · exact Rows.Frame.refl _ _
  refine forIn_keep (fun q : Stepping => NoReruns id q.s.tasks ∧ Rows.Contract q.s)
    ⟨free_waitAttestation h, contractFrame hc waitFrame⟩ fun _ _ p hp => ?_
  have he := (SettleFrame.same_tellInputHead p _ _ _ _).1
  exact ⟨by rw [he]; exact hp.1, contractSameTasks hp.2 he⟩

set_option backward.split false in
/-- A return off the merge clears the reruns. A return entering the merge can instead require its
selected reviewer, exactly as a normal entry does. -/
theorem free_returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : NoReruns id st.s.tasks) (hc : Rows.Contract st.s) :
    ReviewRerunsOnly id (returnWork st ti rt c reason n w).s.tasks := by
  have hr := (free_returnAttested (ti := ti) (c := c) h hc).1
  unfold returnWork
  dsimp only [Id.run, pure, bind]
  generalize hra : returnAttested st ti c = p at hr ⊢
  obtain ⟨returned, P⟩ := p
  dsimp only at hr ⊢
  cases returned
  · have hP : P = st := by
      have := returnAttested_false (c := c) (st := st) (ti := ti) (by rw [hra])
      rw [hra] at this
      exact this
    subst hP
    simp only [Bool.false_eq_true, ↓reduceIte]
    split
    · exact h.reviewOnly
    · rw [emit_tasks]
      refine free_enter ?_ (FreeOf.fields (h.getD ti) rfl rfl) ?_ (boundedGetD hc.2.2 ti)
      · simp only [putTask, C5Reach.leftFrom_tasks]
        exact h.set (FreeOf.fields (h.getD ti) rfl rfl)
      · simp only [putTask, C5Reach.leftFrom_tasks]
        exact boundedSet hc.2.2 (boundedGetD hc.2.2 ti)
  · simp only [↓reduceIte]
    split <;> (try simp only [emit_tasks]) <;> exact hr.reviewOnly

/-- Clearing the reruns of the task at `ti`, with the ids of the tasks distinct, leaves no task of its id owing one. -/
theorem noReruns_clear {l : List Task} {ti : Nat} (hN : (l.map (·.id)).Nodup) (hti : ti < l.length) :
    NoReruns (l.getD ti default).id (putTask l ti { l.getD ti default with reruns := [] }) := by
  intro T hT hid
  unfold putTask at hT
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hT
  have hj' : j < l.length := by rw [List.length_set] at hj; exact hj
  by_cases hji : ti = j
  · subst hji
    simp
  · rw [List.getElem_set_ne hji] at hid ⊢
    exfalso
    have hg : (l.getD ti default) = l[ti] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some]
    have hid2 : l[j].id = l[ti].id := hid.trans (congrArg Task.id hg)
    have hP := List.pairwise_iff_getElem.mp hN
    rcases Nat.lt_or_gt_of_ne hji with hlt | hlt
    · exact hP ti j (by simpa using hti) (by simpa using hj') hlt (by simpa using hid2.symm)
    · exact hP j ti (by simpa using hj') (by simpa using hti) hlt (by simpa using hid2)

/-- A task written back with only its reruns changed stands where it stood. -/
theorem standing_reruns (t : Task) (l : List Int64) : standing { t with reruns := l } = standing t := rfl

/-- A task written back with only its round changed stands where it stood. -/
theorem standing_round (t : Task) (r : Int64) : standing { t with round := r } = standing t := rfl

/-- LEGION 2026-12-18 15:32Z over the settle: the round settled at a review step that runs again at the task's merge
(`reviewRerun`) leaves the task at `ti` standing at its merge, or owing no rerun. The task ids are distinct (the
loader's contract, `TestLoadOnlyIncludesTasksOfTheCurrentGeneration`). -/
def SettleKeepsMerge
    (settle : Stepping → Nat → Row → String → Core.Time → Handoff → Notice → StepRecord → Stepping) : Prop :=
  ∀ st ti row by_ «at» c n w, Rows.Contract st.s → ti < st.s.tasks.length →
    reviewRerun (st.s.tasks.getD ti default) = true →
    KeepsMerge ((settle st ti row by_ «at» c n w).s.tasks.getD ti default)

/-- A return off the merge owes no rerun. If it returns to the merge itself, approval checking can
queue just the selected reviewer. The plan and its line places meet the loader's rows contract. -/
theorem returnWork_cleared (X : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (n : Notice)
    (w : StepRecord) (loaded : Rows.Contract X.s) (hl : ti < X.s.tasks.length) :
    let out := (returnWork (clearReruns X ti) ti rt c reason n w).s.tasks.getD ti default
    out.reruns = [] ∨ standing out = Merging ∧ out.reruns = [rolePlace out Reviewer] ∧
      (stepAt out (rolePlace out Reviewer)).1.role = Reviewer := by
  have hNX := loaded.1
  have hC := noReruns_clear hNX hl
  have hcClear : Rows.Contract (clearReruns X ti).s := contractPut loaded hl rfl rfl
  have hNC : (ids (clearReruns X ti).s.tasks).Nodup := by rw [ids_clearReruns]; exact hNX
  have hlC : ti < (clearReruns X ti).s.tasks.length := by rw [clearReruns_length]; exact hl
  have hI := ids_returnWork (clearReruns X ti) ti rt c reason n w hNC hlC
  have hF := free_returnWork (ti := ti) (rt := rt) (c := c) (reason := reason) (n := n) (w := w)
    (show NoReruns (X.s.tasks.getD ti default).id (clearReruns X ti).s.tasks from hC) hcClear
  have hlO : ti < (returnWork (clearReruns X ti) ti rt c reason n w).s.tasks.length := by
    have := congrArg List.length hI
    simp only [ids, List.length_map] at this
    rw [this]; exact hlC
  apply hF _ (by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlO, Option.getD_some]
    exact List.getElem_mem hlO)
  have hidO := congrArg (fun l => l.getD ti "") hI
  simp only [ids, List.getD_eq_getElem?_getD, List.getElem?_map, List.getElem?_eq_getElem hlO,
    List.getElem?_eq_getElem hlC, Option.map_some, Option.getD_some] at hidO
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlO, Option.getD_some, hidO]
  show ((putTask X.s.tasks ti _)[ti]'hlC).id = _
  simp only [putTask, List.getElem_set_self]

/-- LEGION 2026-12-18 16:54Z, answer (a), over the settle's rejoin of an attester: a rejoin of a task at its merge that
owes a rerun leaves it standing at its merge or owing no rerun (a rejoin is a return out of the merge, LEGION's Q2). -/
def RejoinKeepsMerge (rejoin : Stepping → Nat → Stepping) : Prop :=
  ∀ st ti, standing (st.s.tasks.getD ti default) = Merging → (st.s.tasks.getD ti default).reruns ≠ [] →
    KeepsMerge ((rejoin st ti).s.tasks.getD ti default)

/-- The copy's rejoin drops the owed reruns with the rest of the task's return fields (and its open round, INFRA-6532
spec R7 revised 2026-12-19, which writes no task beyond it). -/
theorem rejoinAttester_keeps_merge : RejoinKeepsMerge rejoinAttester := by
  intro st ti hstand _
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact Or.inl hstand
  · split
    all_goals
      simp only [emit_tasks, clearRejoinedRound_eq, mootOwed_tasks, putTask]
      rcases Nat.lt_or_ge ti st.s.tasks.length with hi | hi
      · right
        rw [List.getD_eq_getElem?_getD, List.getElem?_set_self (by simpa using hi), Option.getD_some]
      · rw [List.set_eq_of_length_le (by simpa using hi)]
        exact Or.inl hstand

set_option maxHeartbeats 4000000 in
set_option backward.split false in
/-- The copy's settle keeps a task at its merge while a rerun is owed: an approval, or at the reviewer's completion a
request for changes on work already on main, passes the rerun (`rerunPassed`, which keeps the task's place, or, where it
passes the last rerun of a task whose own pull request merged to main, takes that merge and leaves the task owing no
rerun, CoreDeletions-2's bc1627a4), and at another fact such a request only tells (`tellRejection`); a request for
changes that returns the task drops its reruns first (`clearReruns`); every other round writes at most the task's round
(`roundOpens`, INFRA-6532 spec R7 revised 2026-12-19), which keeps where it stands. -/
theorem settleRound_keeps_merge : SettleKeepsMerge settleRound := by
  intro st ti row by_ at_ c n w loaded hti hrr
  have hstand : standing (st.s.tasks.getD ti default) = Merging := by
    unfold reviewRerun at hrr
    simp only [Bool.and_eq_true, beq_iff_eq] at hrr
    exact hrr.1
  have keep : ∀ X : Stepping, X.s.tasks = st.s.tasks → KeepsMerge (X.s.tasks.getD ti default) :=
    fun X hX => by rw [hX]; exact Or.inl hstand
  have keepP : ∀ (X : Stepping) (place : Int64), X.s.tasks = st.s.tasks →
      KeepsMerge ((rerunPassed X ti place w).s.tasks.getD ti default) := by
    intro X place hX
    rcases Rows.rerunPassed_tasks X ti place w with e | e | ⟨ht, hlt, e⟩ | ⟨-, e⟩
    · rw [e, hX]; exact Or.inl hstand
    · have hti' : ti < X.s.tasks.length := by rw [hX]; exact hti
      rw [e, putTask, SettleFrame.getD_set_self hti']
      exact Or.inl ((standing_reruns _ _).trans (by rw [hX]; exact hstand))
    · rw [e]
      exact Or.inr (Rows.reruns_take ht hlt _)
    · have hti' : ti < X.s.tasks.length := by rw [hX]; exact hti
      rw [e, putTask, SettleFrame.getD_set_self hti']
      exact Or.inl ((standing_reruns _ _).trans ((standing_reruns _ _).trans (by rw [hX]; exact hstand)))
  have hrej := (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have happ := (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  have hrt : (rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by rw [hrej.2]
  have hat : (approveAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by rw [happ.2]
  have keepO : ∀ (Y : Stepping) (b : String), Y.s.tasks = st.s.tasks →
      KeepsMerge ((roundOpens Y ti b w).s.tasks.getD ti default) := by
    intro Y b hY
    obtain ⟨y, hy⟩ := (roundOpens_tasks Y ti b w).getD ti
    rw [hy, hY]
    exact Or.inl ((standing_round _ _).trans hstand)
  have back : ∀ (X : Stepping) (rt : Int64) (reason : String), X.s.tasks = st.s.tasks →
      KeepsMerge ((returnWork (clearReruns X ti) ti rt c reason n w).s.tasks.getD ti default) :=
    fun X rt reason hX => by
      rcases returnWork_cleared X ti rt c reason n w (contractSameTasks loaded hX) (by rw [hX]; exact hti)
        with he | ⟨hm, _, _⟩
      · exact Or.inr he
      · exact Or.inl hm
  unfold settleRound
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | with_reducible exact keep _ (tellRejection_tasks _ _ _ _ _)
    | with_reducible exact keepP _ _ (tellRejection_tasks _ _ _ _ _)
    | with_reducible exact keepP _ _ rfl
    | with_reducible exact back _ _ _ hrt
    | (with_reducible refine keepO _ _ ?_; rw [tellRejection_tasks, hrt]; done)
    | (with_reducible refine keepO _ _ ?_; rw [tellStuckMergeState_tasks]; done)
    | (with_reducible refine keepO _ _ ?_; rw [stuckRound_tasks]; done)
    | (with_reducible refine keepO _ _ ?_; rw [hat]; done)
    | (with_reducible refine keepO _ _ ?_; rfl)
    | (rename_i h; exfalso; simp only [hrr, Bool.not_true, Bool.false_eq_true, not_true_eq_false] at h)

/-- LEGION 2026-12-18 16:27Z (decision (b)) over an entry: an entry (`enterReady`) of a task at its merge that owes a
rerun, from a held start or not, leaves the task standing at its merge: it takes no merge already made until every owed
rerun passed. The task stands in the list at its id's index (`taskIndex`), and the ids are distinct. -/
def EntryKeepsMerge (entry : Stepping → Task → LineStep → String → Bool → Handoff → String → Notice → Bool →
    FailedInput → Stepping) : Prop :=
  ∀ st t step claim mb c reason n fromAgent failed,
    (taskIndex st.s.tasks t.id).2 = true → st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default = t →
    standing t = Merging → t.reruns ≠ [] →
    KeepsMerge ((entry st t step claim mb c reason n fromAgent failed).s.tasks.getD (taskIndex st.s.tasks t.id).1
      default)

set_option maxHeartbeats 1000000 in
/-- An entry of a task that owes a rerun takes no merge (`takesMergeNow` reads the task's reruns), so it writes no
task. -/
theorem enterReady_tasks_rerun (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (fromAgent : Bool) (failed : FailedInput) (h : t.reruns.isEmpty = false) :
    (enterReady st t step claim mb c reason n fromAgent failed).s.tasks = st.s.tasks := by
  have hno : ∀ s : State, takesMergeNow s t = false := fun s => by simp [takesMergeNow, h]
  unfold enterReady
  simp only [Rows.id_pure, Rows.id_run, hno, Bool.and_false,
    Bool.false_eq_true, ↓reduceIte, Rows.ite_id_s_tasks, ite_self, emit_tasks, tellEnded_tasks,
    owe_tasks, Rows.rememberRunningAgent_tasks, mootOwed_tasks, Rows.mootAgentTask_tasks]

/-- The copy's entry keeps a task that owes a rerun at its merge (decision (b), `takesMergeNow`). -/
theorem enterReady_keeps_merge : EntryKeepsMerge enterReady := by
  intro st t step claim mb c reason n fromAgent failed _ ht hstand hre
  have hno : t.reruns.isEmpty = false := by
    cases hr : t.reruns with
    | nil => exact absurd hr hre
    | cons _ _ => rfl
  rw [enterReady_tasks_rerun st t step claim mb c reason n fromAgent failed hno, ht]
  exact Or.inl hstand

/-- info: 'Workflow.MergeKept.FreeOf.fields' does not depend on any axioms -/
#guard_msgs in #print axioms FreeOf.fields
/-- info: 'Workflow.MergeKept.freeOf_default' does not depend on any axioms -/
#guard_msgs in #print axioms freeOf_default
/-- info: 'Workflow.MergeKept.NoReruns.getD' depends on axioms: [propext] -/
#guard_msgs in #print axioms NoReruns.getD
/-- info: 'Workflow.MergeKept.NoReruns.set' depends on axioms: [propext] -/
#guard_msgs in #print axioms NoReruns.set
/-- info: 'Workflow.MergeKept.free_holdsStart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_holdsStart
/-- info: 'Workflow.MergeKept.free_waitAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_waitAgent
/-- info: 'Workflow.MergeKept.free_takeMerge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_takeMerge
/-- info: 'Workflow.MergeKept.free_enterReady' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_enterReady
/-- info: 'Workflow.MergeKept.free_enter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_enter
/-- info: 'Workflow.MergeKept.NoReruns.setAt' depends on axioms: [propext] -/
#guard_msgs in #print axioms NoReruns.setAt
/-- info: 'Workflow.MergeKept.free_waitAttestation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_waitAttestation
/-- info: 'Workflow.MergeKept.free_returnInputStep' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_returnInputStep
/-- info: 'Workflow.MergeKept.free_returnAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_returnAttested
/-- info: 'Workflow.MergeKept.free_returnWork' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_returnWork
/-- info: 'Workflow.MergeKept.noReruns_clear' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms noReruns_clear
/-- info: 'Workflow.MergeKept.standing_reruns' depends on axioms: [propext] -/
#guard_msgs in #print axioms standing_reruns
/-- info: 'Workflow.MergeKept.standing_round' depends on axioms: [propext] -/
#guard_msgs in #print axioms standing_round
/-- info: 'Workflow.MergeKept.settleRound_keeps_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_keeps_merge
/-- info: 'Workflow.MergeKept.enterReady_tasks_rerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterReady_tasks_rerun
/-- info: 'Workflow.MergeKept.enterReady_keeps_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterReady_keeps_merge
/-- info: 'Workflow.MergeKept.returnWork_cleared' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnWork_cleared
/-- info: 'Workflow.MergeKept.rejoinAttester_keeps_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoinAttester_keeps_merge

end Workflow.MergeKept
