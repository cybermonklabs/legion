import Cores.Workflow.Step

namespace Workflow

set_option linter.unusedSimpArgs false

def noticeOf (n : Notice) : Effect := { (default : Effect) with kind := EffectNotice, notice := n }

/-- The phase-finished notice an entry tells, numbered `id`: none when the notice has no kind. -/
def toldAt (n : Notice) (id : Core.EffectID) : List Effect := if n.kind = "" then [] else [{ noticeOf n with id }]

/-- The phase-finished notice an entry tells, unnumbered. -/
def told (n : Notice) : List Effect := if n.kind = "" then [] else [noticeOf n]

/-- The last effect id after the phase-finished notice is told from `x`. -/
def afterTold (n : Notice) (x : Core.EffectID) : Core.EffectID := if n.kind = "" then x else x + 1

/-- A terminal default start waits when included work still holds the acceptance. -/
def terminalWaitAt (s : State) (t : Task) : Bool :=
  let phase := (stepAt t t.«at»).1.phase
  ((phase == Retro || (phase == Merging && !(t.line.any fun step => step.phase == Retro))) &&
    s.childrenWait.start == "") && (acceptanceHoldOf s (ownTaskPullMerged s t)).2.2

def childKeys (children : List OpenChild) : List String :=
  children.foldl (fun acc child => if acc.contains child.key then acc else acc ++ [child.key]) []

def childWaitState (B : Stepping) (i : Nat) (t : Task) (cause : String) (children : List OpenChild) : State :=
  let phase := (stepAt t t.«at»).1.phase
  let repeats := phase != Retro && phase != Merging
  { B.s with
    tasks := B.s.tasks.set i { t with state := TaskAwaitingChildren },
    childrenWait := {
      owner := t.id, start := phase, since := B.«at»,
      reason := childrenWaitReason B.s.issue cause children, children := childKeys children },
    childrenWaitedAt := if repeats then B.«at» else B.s.childrenWaitedAt,
    runs := if repeats then B.s.runs.map (fun run => { run with beforeWait := true }) else B.s.runs }

def childWaitEffects (B : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (children : List OpenChild) (last : Core.EffectID) : List Effect :=
  let step := (stepAt t t.«at»).1
  let cause := heldCause ended.phase ended.role mb ended.why
  [{ (default : Effect) with
     id := last + 1, kind := EffectAwaitChildren,
     owe := { (default : Owe) with
       claim := claimOf B.s t t.«at», role := step.role, task := t.id, place := t.«at»,
       phase := step.phase, movedBack := mb, report := c, reason, groupReports := B.carry },
     notice := { (default : Notice) with why := cause } },
   { noticeOf { (default : Notice) with
       to := B.s.owner, kind := NoticeAwaitingChildren, task := t.id,
       place := t.«at», role := Architect, phase := ended.phase, summary := c.summary, verdict := c.verdict,
       why := awaitingChildrenWords B.s.issue t cause children } with id := last + 1 + 1 }]
/-- The hold chooses the terminal case first, then the ordinary child wait. -/
theorem holdsStart_eq (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    holdsStart st t mb c reason n =
      if terminalWaitAt st.s t then
        (true, awaitChildren (tellEnded st n) (taskIndex st.s.tasks t.id).1 t mb c reason n (completionChildren st.s))
      else if childrenHold st t n.phase then
        (true, awaitChildren st (taskIndex st.s.tasks t.id).1 t mb c reason n st.s.openChildren)
      else (false, st) := by
  let gate := ((stepAt t t.«at»).1.phase == Retro ||
      ((stepAt t t.«at»).1.phase == Merging && !(t.line.any fun step => step.phase == Retro))) &&
    st.s.childrenWait.start == ""
  let accepts := (acceptanceHoldOf st.s (ownTaskPullMerged st.s t)).2.2
  unfold holdsStart terminalWaitAt
  simp only [Id.run_bind, Id.run_pure]
  cases hg : gate <;> cases ha : accepts <;>
    simp only [show (((stepAt t t.«at»).1.phase == Retro ||
        ((stepAt t t.«at»).1.phase == Merging && !(t.line.any fun step => step.phase == Retro))) &&
        st.s.childrenWait.start == "") = _ from hg,
      show (acceptanceHoldOf st.s (ownTaskPullMerged st.s t)).2.2 = _ from ha,
      Bool.true_and, Bool.false_and, Bool.false_eq_true, ↓reduceIte, Id.run_pure] <;>
    first | rfl | (split <;> rfl)

theorem tellEnded_eq (st : Stepping) {n : Notice} (hk : n.kind ≠ "") :
    tellEnded st n = (emit st (noticeOf n)).2 := by
  unfold tellEnded
  simp only [bne_iff_ne, ne_eq, hk, not_false_eq_true, ↓reduceIte]
  rfl

theorem tellEnded_spec (st : Stepping) (n : Notice) :
    tellEnded st n =
      { st with s.lastEffect := afterTold n st.s.lastEffect, effects := st.effects ++ toldAt n (st.s.lastEffect + 1) } := by
  unfold tellEnded afterTold toldAt
  by_cases hk : n.kind = ""
  · simp [hk]
  · simp only [bne_iff_ne, ne_eq, hk, not_false_eq_true, ↓reduceIte, emit]
    rfl

theorem childKeys_forIn (cs : List OpenChild) (acc : List String) :
    (forIn (m := Id) cs acc fun child r =>
      if (!r.contains child.key) = true then (pure (ForInStep.yield (r ++ [child.key])) : Id _)
      else pure (ForInStep.yield r)) =
      cs.foldl (fun acc c => if acc.contains c.key then acc else acc ++ [c.key]) acc := by
  induction cs generalizing acc with
  | nil => rfl
  | cons c cs ih =>
    simp only [List.forIn_cons, List.foldl_cons]
    by_cases h : acc.contains c.key = true
    · simp only [h, Bool.not_true, Bool.false_eq_true, ↓reduceIte]; exact ih acc
    · simp only [h, Bool.not_false, ↓reduceIte, Bool.false_eq_true]; exact ih _

theorem runs_beforeWait (runs : List Run) :
    (if runs.any (fun run => !run.beforeWait) = true then runs.map ({ · with beforeWait := true }) else runs) =
      runs.map ({ · with beforeWait := true }) := by
  split
  · rfl
  · rename_i h
    simp only [List.any_eq_true, Bool.not_eq_true', not_exists, not_and, Bool.not_eq_false] at h
    conv => lhs; rw [← List.map_id runs]
    apply List.map_congr_left
    intro run hrun
    have := h run hrun
    cases run
    simp_all

theorem awaitChildren_eq (st : Stepping) (i : Nat) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (n : Notice) (children : List OpenChild) :
    awaitChildren st i t mb c reason n children =
      { st with s := { childWaitState st i t (heldCause n.phase n.role mb n.why) children with
                        lastEffect := st.s.lastEffect + 1 + 1 },
                effects := st.effects ++ childWaitEffects st t mb c reason n children st.s.lastEffect } := by
  unfold awaitChildren childWaitState childWaitEffects
  simp only [Id.run_pure, Id.run_bind, putTask, emit, childKeys_forIn, childKeys,
    List.append_assoc, List.cons_append, List.nil_append]
  split
  · rename_i h
    try simp only [h, ↓reduceIte]
    by_cases ha : (st.s.runs.any fun run => !run.beforeWait) = true
    · simp only [ha, ↓reduceIte] <;> rfl
    · have hm : st.s.runs.map ({ · with beforeWait := true }) = st.s.runs := by
        have := runs_beforeWait st.s.runs
        simp only [ha, ↓reduceIte] at this
        exact this.symm
      simp only [ha, ↓reduceIte, hm] <;> rfl
  · rename_i h
    first | rfl | (simp only [h, ↓reduceIte] <;> rfl)

end Workflow


namespace Workflow.ChildWaitMove

private def waitChildren (st : Stepping) (t : Task) : List OpenChild :=
  if terminalWaitAt st.s t then completionChildren st.s else st.s.openChildren

private def waitBase (st : Stepping) (t : Task) (n : Notice) : Stepping :=
  if terminalWaitAt st.s t then tellEnded st n else st

private theorem wait_answer (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (n : Notice) (h : (holdsStart st t mb c reason n).1 = true) :
    (holdsStart st t mb c reason n).2 =
      awaitChildren (waitBase st t n) (taskIndex st.s.tasks t.id).1 t mb c reason n (waitChildren st t) := by
  rw [holdsStart_eq] at h ⊢
  cases ht : terminalWaitAt st.s t
  · cases hc : childrenHold st t n.phase
    · simp [ht, hc] at h
    · simp [waitBase, waitChildren, ht, hc]
  · simp [waitBase, waitChildren, ht]

private theorem waitBase_frame (st : Stepping) (t : Task) (n : Notice) :
    (waitBase st t n).s.issue = st.s.issue ∧ (waitBase st t n).s.tasks = st.s.tasks ∧
      (waitBase st t n).«at» = st.«at» := by
  unfold waitBase
  split
  · rw [tellEnded_spec]
    exact ⟨rfl, rfl, rfl⟩
  · exact ⟨rfl, rfl, rfl⟩

private theorem held_phase_nonempty (st : Stepping) (t : Task) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (h : (holdsStart st t mb c reason n).1 = true) :
    (stepAt t t.«at»).1.phase ≠ "" := by
  intro hp
  have ht : terminalWaitAt st.s t = false := by simp [terminalWaitAt, hp, Retro, Merging]
  have hc : childrenHold st t n.phase = false := by
    simp [childrenHold, childCanHoldStart, openChildHolds, hp, Planning, Implementing, Testing, Reviewing,
      StepPhase, Accepting]
  simp [holdsStart_eq, ht, hc] at h

/-- Either surviving child wait saves the start at its exact task and phase and carries the
entry's movement flag and work context in the `await_children` effect. -/
theorem holdsStart_sets_move (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) {reason : String}
    (h : (holdsStart st t mb c reason n).1 = true) :
    let out := (holdsStart st t mb c reason n).2
    out.s.tasks = st.s.tasks.set (taskIndex st.s.tasks t.id).1 { t with state := TaskAwaitingChildren } ∧
    out.s.childrenWait.owner = t.id ∧ out.s.childrenWait.start = (stepAt t t.«at»).1.phase ∧
    out.s.childrenWait.since = st.«at» ∧
    ∃ f ∈ out.effects, f.kind = EffectAwaitChildren ∧ f.owe.task = t.id ∧ f.owe.place = t.«at» ∧
      f.owe.movedBack = mb ∧ f.owe.report = c ∧ f.owe.reason = reason := by
  dsimp only
  rw [wait_answer st t mb c reason n h, awaitChildren_eq]
  obtain ⟨_, hts, hat⟩ := waitBase_frame st t n
  refine ⟨?_, rfl, rfl, hat, ?_⟩
  · exact congrArg (fun ts : List Task => ts.set (taskIndex st.s.tasks t.id).1 { t with state := TaskAwaitingChildren }) hts
  · let fs := childWaitEffects (waitBase st t n) t mb c reason n (waitChildren st t) (waitBase st t n).s.lastEffect
    refine ⟨fs.getD 0 default, ?_, rfl, rfl, rfl, rfl, rfl, rfl⟩
    exact List.mem_append_right _ List.mem_cons_self

/-- The saved reason and the two new effects all name the move the caller gave. A terminal wait
can tell the ended step first, but that notice is not the wait notice. -/
theorem holdsStart_words (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) {reason : String}
    (h : (holdsStart st t mb c reason n).1 = true) :
    let out := (holdsStart st t mb c reason n).2
    let cause := heldCause n.phase n.role mb n.why
    let children := waitChildren st t
    out.s.childrenWait.reason = childrenWaitReason st.s.issue cause children ∧
    ∃ previous write notice, out.effects = st.effects ++ previous ++ [write, notice] ∧
      write.kind = EffectAwaitChildren ∧ write.notice.why = cause ∧
      notice.kind = EffectNotice ∧ notice.notice.kind = NoticeAwaitingChildren ∧
      notice.notice.why = awaitingChildrenWords st.s.issue { t with state := TaskAwaitingChildren } cause children := by
  dsimp only
  rw [wait_answer st t mb c reason n h, awaitChildren_eq]
  obtain ⟨hi, _, _⟩ := waitBase_frame st t n
  refine ⟨congrArg (fun issue => childrenWaitReason issue (heldCause n.phase n.role mb n.why) (waitChildren st t)) hi, ?_⟩
  let b := waitBase st t n
  let fs := childWaitEffects b t mb c reason n (waitChildren st t) b.s.lastEffect
  have he : fs = [fs.getD 0 default, fs.getD 1 default] := rfl
  have hb : b.effects = st.effects ++
      (if terminalWaitAt st.s t then toldAt n (st.s.lastEffect + 1) else []) := by
    by_cases ht : terminalWaitAt st.s t = true
    · simp [b, waitBase, ht, tellEnded_spec]
    · simp [b, waitBase, ht]
  let prior := if terminalWaitAt st.s t then toldAt n (st.s.lastEffect + 1) else []
  refine ⟨prior, fs.getD 0 default, fs.getD 1 default, ?_, rfl, rfl, rfl, rfl, ?_⟩
  · change b.effects ++ fs = st.effects ++ prior ++ [fs.getD 0 default, fs.getD 1 default]
    rw [← he, hb] <;> simp [prior, List.append_assoc]
  · exact congrArg (fun issue =>
      awaitingChildrenWords issue { t with state := TaskAwaitingChildren } (heldCause n.phase n.role mb n.why)
        (waitChildren st t)) hi

/-- There is no retro-held retell. Rechecking a saved child-start wait preserves the original
move and reason, and emits no new wait notice, even if the caller now gives a different move. -/
theorem retell_after_hold (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) {reason : String}
    (h : (holdsStart st t mb c reason n).1 = true) (mb' : Bool) (c' : Handoff) (n' : Notice) (reason' : String) :
    let out := (holdsStart st t mb c reason n).2
    holdsStart out { t with state := TaskAwaitingChildren } mb' c' reason' n' = (false, out) := by
  dsimp only
  have hs := (holdsStart_sets_move st t mb c n h).2.2.1
  have hne := held_phase_nonempty st t mb c reason n h
  rw [holdsStart_eq]
  simp [terminalWaitAt, childrenHold, childCanHoldStart, hs, hne]

private def child : OpenChild := { key := "L-8", status := "todo", cycle := "" }

private def terminalTask : Task :=
  { (default : Task) with
    id := "a", state := TaskRunning, «at» := 2, line :=
      [{ (default : LineStep) with phase := Testing, role := Tester },
       { (default : LineStep) with phase := Retro, role := Implementer, claim := "i" }] }

private def base : Stepping :=
  { s := { (default : State) with
      issue := "L-7", owner := "L-1/architect", tasks := [terminalTask] },
    effects := [], «at» := 300 }

private def ended : Notice :=
  { (default : Notice) with
    kind := NoticePhaseFinished, task := "a", place := 1, phase := Testing,
    role := Tester, why := "move back to resolve the included work" }

/-- An included child still holds the default terminal start. The old assertions about a
`held_for_children` task and a `retro-held` notice do not describe this wait; the saved move
and reason do. Without that child input, there is no hold at this start. -/
theorem deleted_retro_shape_refuted :
    let st := { base with s.openChildren := [child] }
    let (held, out) := holdsStart st terminalTask true default "return" ended
    held = true ∧
    (out.s.tasks.getD 0 default).state = TaskAwaitingChildren ∧
    (out.s.tasks.getD 0 default).state ≠ "held_for_children" ∧
    out.effects.any (fun f => f.notice.kind == "retro-held") = false ∧
    out.effects.any (fun f => f.kind == EffectAwaitChildren && f.owe.movedBack &&
      f.notice.why == ended.why) = true ∧
    (holdsStart base terminalTask true default "return" ended).1 = false := by
  decide +kernel

end Workflow.ChildWaitMove
