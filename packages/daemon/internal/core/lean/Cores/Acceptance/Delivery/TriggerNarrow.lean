import Cores.Delivery.C5Triggers
import Cores.Delivery.Faults.C5Common

/-!
# Acceptance: what `delivery_opens_at_trigger` requires, and a step that opens less

`OpensAtTrigger` requires a deliver Open only at a `task_ready` whose agent holds no task at all,
is known, not blocked, not waiting, and whose entry is at most 0, and a notice Open only at a
`notice_ready`. `trig_of_agree` proves that every step equal to the copy's on exactly those events
satisfies it, whatever it does at every other event.

The copy opens a deliver obligation at more events than that: a `task_ready` for an agent that
already holds a task, a `task_ready` with an entry above 0, a `task_ready` of a waiting agent, the
agent's first facts or its unblock (`facts`), a requeue of a started task (`requeued`), and the
relaunch record (`relaunchRecord`). `stepNarrow` opens no deliver obligation at a `task_ready`
outside the theorem's case; it satisfies `OpensAtTrigger` (`narrow_opens_at_trigger`), and
`narrow_differs_*` show two reachable `task_ready`s where the copy opens the task's obligation and
`stepNarrow` opens none.
-/

namespace Delivery.Acceptance.TriggerNarrow

open Delivery Delivery.Witness Delivery.Faults.C5

/-- The body of `OpensAtTrigger` at one state and event, word for word. -/
def TrigAt (f : StepFn) (l : Limits) (s : State) (e : Event) : Prop :=
    (e.kind = EventTaskReady → (∀ u ∈ s.tasks, u.agent ≠ e.taskReady.agent) →
      (∀ o ∈ s.owed, o.kind = KindDeliver → o.subject ≠ deliverSubject e.taskReady.agent e.taskReady.task) →
      (s.sessOf e.taskReady.agent).known = true → (s.sessOf e.taskReady.agent).facts.blocked = "" →
      (s.sessOf e.taskReady.agent).facts.waiting = false → e.taskReady.entry ≤ 0 →
      ((opens (f l s e).2).head?).map (·.«open») = some
        ⟨KindDeliver, deliverSubject e.taskReady.agent e.taskReady.task, s.lastEpisode + 1,
          (s.sessOf e.taskReady.agent).facts.owner,
          if (s.sessOf e.taskReady.agent).up then Core.DeliverBound else Core.StartBound, 0⟩) ∧
    (e.kind = EventNoticeReady → e.noticeReady.telling = false →
      (∀ n ∈ s.notices, n.id ≠ e.noticeReady.notice) →
      ((opens (f l s e).2).head?).map (·.«open») = some
        ⟨KindNotice, Core.deliveryNoticeSubject e.noticeReady.to e.noticeReady.notice,
          s.lastEpisode + 1, e.noticeReady.to, Core.NoticeBound, 0⟩) ∧
    (e.kind = EventNoticeReady → (e.noticeReady.telling = true ∨ ∃ n ∈ s.notices, n.id = e.noticeReady.notice) →
      ∀ x ∈ (f l s e).2, x.kind = EffectOpen → x.«open».kind ≠ KindNotice)

theorem opensAtTrigger_iff (f : StepFn) : OpensAtTrigger f ↔ ∀ l s e, Reach f l s → TrigAt f l s e :=
  Iff.rfl

/-- The registered proof, `delivery_opens_at_trigger`, with its unused `Reach` dropped: the copy
meets the body at every state. -/
theorem trig_any (l : Limits) (s : State) (e : Event) : TrigAt step l s e := by
  obtain ⟨new, hstep, hnew⟩ := step_after_row l s e
  have hkeep := TrigKeeps.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St)
  generalize St.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St) = st1 at hstep hkeep
  obtain ⟨hn, ho, hl, he, hs, ht⟩ := hkeep
  have he0 : opens st1.effects = [] := he
  refine ⟨fun hk hnt howe hknown hblocked hwait hent => ?_, fun hk htell hnn => ?_, fun hk hcase => ?_⟩
  · have hsess := sessOf_eq_of_keys (st := st1) (hs e.taskReady.agent) hknown
    have hnt1 : ∀ u ∈ st1.s.tasks, u.agent ≠ e.taskReady.agent := fun u hu h => by
      obtain ⟨v, hv, hva⟩ := ht u hu
      exact hnt v hv (hva.trans h)
    have howe1 : ∀ o ∈ st1.s.owed, o.kind = KindDeliver →
        o.subject ≠ deliverSubject e.taskReady.agent e.taskReady.task := by
      rw [ho]; exact howe
    have hk1 : (st1.sess e.taskReady.agent).known = true := hsess.1.trans hknown
    have hb1 : (st1.sess e.taskReady.agent).facts.blocked = "" := by rw [hsess.2.1]; exact hblocked
    have hw1 : (st1.sess e.taskReady.agent).facts.waiting = false := by rw [hsess.2.1]; exact hwait
    rw [hstep, apply_taskReady _ _ hk, opens_append,
      taskReady_opens st1 _ hnt1 hsess.2.2.2 hk1 hb1 hw1 hent howe1, he0]
    simp only [List.nil_append, List.cons_append, List.head?_cons, Option.map_some]
    rw [hl, hsess.2.1, hsess.2.2.1]
    rfl
  · have hnone : st1.noticeOf e.noticeReady.notice = none := by
      unfold St.noticeOf
      rw [hn, List.find?_eq_none]
      intro n hm h
      exact hnn n hm (by simpa using h)
    rw [hstep, apply_noticeReady _ _ hk, htell, opens_append, addNotice_effects _ _ _ _ _ hnone,
      opens_append_open _ _ rfl, he0]
    simp only [List.nil_append, List.cons_append, List.head?_cons, Option.map_some]
    rw [hl]
    rfl
  · intro x hx hkx hkn
    rw [hstep] at hx
    rcases List.mem_append.1 hx with hx | hx
    · have hq : (st1.addNotice e.noticeReady.notice e.noticeReady.to e.noticeReady.issue e.noticeReady.cause
          e.noticeReady.telling).effects = st1.effects := by
        refine addNotice_quiet _ _ _ _ _ _ ?_
        rcases hcase with h | ⟨n, hm, hid⟩
        · exact Or.inl h
        · right
          unfold St.noticeOf
          rw [hn, List.find?_isSome]
          exact ⟨n, hm, by simp [hid]⟩
      rw [apply_noticeReady _ _ hk, hq] at hx
      have hop : x ∈ opens st1.effects := List.mem_filter.2 ⟨hx, by simpa using hkx⟩
      rw [he0] at hop
      exact absurd hop List.not_mem_nil
    · exact hnew x hx hkx hkn

/-- The case the deliver clause covers. -/
def Covered (s : State) (e : Event) : Prop :=
  e.kind = EventTaskReady ∧ (∀ u ∈ s.tasks, u.agent ≠ e.taskReady.agent) ∧
    (∀ o ∈ s.owed, o.kind = KindDeliver → o.subject ≠ deliverSubject e.taskReady.agent e.taskReady.task) ∧
    (s.sessOf e.taskReady.agent).known = true ∧ (s.sessOf e.taskReady.agent).facts.blocked = "" ∧
    (s.sessOf e.taskReady.agent).facts.waiting = false ∧ e.taskReady.entry ≤ 0

/-- Every step equal to the copy's at a covered `task_ready` and at a `notice_ready` satisfies the
registered statement, whatever it does elsewhere. -/
theorem trig_of_agree (f : StepFn)
    (hf : ∀ l s e, Covered s e ∨ e.kind = EventNoticeReady → f l s e = step l s e) : OpensAtTrigger f := by
  intro l s e _
  have ht := trig_any l s e
  refine ⟨fun hk h1 h2 h3 h4 h5 h6 => ?_, fun hk h1 h2 => ?_, fun hk h1 => ?_⟩
  · rw [hf l s e (Or.inl ⟨hk, h1, h2, h3, h4, h5, h6⟩)]; exact ht.1 hk h1 h2 h3 h4 h5 h6
  · rw [hf l s e (Or.inr hk)]; exact ht.2.1 hk h1 h2
  · rw [hf l s e (Or.inr hk)]; exact ht.2.2 hk h1

/-! ## A step that opens no deliver obligation for a `task_ready` outside the covered case -/

def coveredB (s : State) (e : Event) : Bool :=
  s.tasks.all (fun u => u.agent != e.taskReady.agent) &&
    s.owed.all (fun o => o.kind != KindDeliver || o.subject != deliverSubject e.taskReady.agent e.taskReady.task) &&
    (s.sessOf e.taskReady.agent).known && (s.sessOf e.taskReady.agent).facts.blocked == "" &&
    !(s.sessOf e.taskReady.agent).facts.waiting && decide (e.taskReady.entry ≤ 0)

theorem coveredB_of {s : State} {e : Event} (h : Covered s e) : coveredB s e = true := by
  obtain ⟨-, h1, h2, h3, h4, h5, h6⟩ := h
  simp only [coveredB, Bool.and_eq_true, List.all_eq_true, bne_iff_ne, ne_eq, Bool.or_eq_true,
    beq_iff_eq, Bool.not_eq_true', decide_eq_true_eq]
  refine ⟨⟨⟨⟨⟨fun u hu => h1 u hu, fun o ho => ?_⟩, h3⟩, h4⟩, h5⟩, h6⟩
  by_cases hk : o.kind = KindDeliver
  · exact Or.inr (h2 o ho hk)
  · exact Or.inl hk

/-- The task's own Open and obligation taken out of a step. -/
def dropOpen (subject : String) (r : State × List Effect) : State × List Effect :=
  let mine := fun (x : Effect) => x.kind == EffectOpen && x.«open».subject == subject
  ({ r.1 with
      owed := r.1.owed.filter (·.subject != subject),
      lastEpisode := if r.2.any mine then r.1.lastEpisode - 1 else r.1.lastEpisode },
    r.2.filter fun x => !mine x)

def stepNarrow : StepFn := fun l s e =>
  if e.kind == EventTaskReady && !coveredB s e then
    dropOpen (deliverSubject e.taskReady.agent e.taskReady.task) (step l s e)
  else step l s e

theorem narrow_opens_at_trigger : OpensAtTrigger stepNarrow := by
  refine trig_of_agree _ fun l s e h => ?_
  rcases h with h | h
  · simp [stepNarrow, coveredB_of h]
  · have : (e.kind == EventTaskReady) = false := by rw [h]; decide
    simp [stepNarrow, this]

/-! ## Two reachable `task_ready`s where the copy opens and `stepNarrow` does not -/

def isOpenOf (subject : String) (x : Effect) : Bool := x.kind == EffectOpen && x.«open».subject == subject

/-- A second task for a worker that holds `T1`. -/
def readyT2 : Event := taskReadyOf 2050 "T2" worker

set_option maxRecDepth 100000 in
theorem narrow_differs_second_task :
    (step defaults (runOf step defaults default oneTask) readyT2).2.any (isOpenOf (deliverSubject worker "T2")) = true ∧
    (stepNarrow defaults (runOf stepNarrow defaults default oneTask) readyT2).2.any
      (isOpenOf (deliverSubject worker "T2")) = false ∧
    (stepNarrow defaults (runOf stepNarrow defaults default oneTask) readyT2).1.owed.any
      (·.subject == deliverSubject worker "T2") = false := by
  decide +kernel

/-- A task of entry 1 for a free worker that holds no task. -/
def readyE1 : Event :=
  { (default : Event) with
    kind := EventTaskReady, «at» := 2000,
    taskReady := { (default : TaskReady) with task := "E1", agent := worker, role := "implementer", entry := 1 } }

set_option maxRecDepth 100000 in
theorem narrow_differs_entry_task :
    (step defaults (runOf step defaults default upPrefix) readyE1).2.any (isOpenOf (deliverSubject worker "E1")) = true ∧
    (stepNarrow defaults (runOf stepNarrow defaults default upPrefix) readyE1).2.any
      (isOpenOf (deliverSubject worker "E1")) = false := by
  decide +kernel

#print axioms trig_any
#print axioms trig_of_agree
#print axioms narrow_opens_at_trigger
#print axioms narrow_differs_second_task
#print axioms narrow_differs_entry_task

end Delivery.Acceptance.TriggerNarrow
