import Cores.Workflow.Step

namespace Workflow.ChildWaitMove

private def childKeys (children : List OpenChild) : List String :=
  children.foldl (fun keys child => if keys.contains child.key then keys else keys ++ [child.key]) []

private theorem childKeys_forIn (cs : List OpenChild) (acc : List String) :
    (forIn (m := Id) cs acc fun child r =>
      if (!r.contains child.key) = true then (pure (ForInStep.yield (r ++ [child.key])) : Id _)
      else pure (ForInStep.yield r)) =
      cs.foldl (fun keys child => if keys.contains child.key then keys else keys ++ [child.key]) acc := by
  induction cs generalizing acc with
  | nil => rfl
  | cons c cs ih =>
    simp only [List.forIn_cons, List.foldl_cons]
    by_cases h : acc.contains c.key = true
    · simp only [h, Bool.not_true, Bool.false_eq_true, ↓reduceIte]; exact ih acc
    · have hf : acc.contains c.key = false := Bool.eq_false_iff.mpr h
      simp only [hf, Bool.not_false, ↓reduceIte, Bool.false_eq_true]; exact ih _

private def waitWrite (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    (reason : String) (children : List OpenChild) : Effect :=
  let step := (stepAt t t.«at»).1
  { (default : Effect) with
    id := st.s.lastEffect + 1, kind := EffectAwaitChildren, children := children,
    owe :=
      { (default : Owe) with
        claim := claimOf st.s t t.«at», role := step.role, task := t.id, place := t.«at», phase := step.phase,
        movedBack := mb, report := c, reason := reason },
    notice := { (default : Notice) with why := heldCause n.phase n.role mb n.why } }

private def waitNotice (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    (children : List OpenChild) : Effect :=
  { (default : Effect) with
    id := st.s.lastEffect + 1 + 1, kind := EffectNotice,
    notice :=
      { (default : Notice) with
        to := st.s.owner, kind := NoticeAwaitingChildren, task := t.id, place := t.«at», role := Architect,
        phase := n.phase, summary := c.summary, verdict := c.verdict,
        why := awaitingChildrenWords st.s.issue { t with state := TaskAwaitingChildren }
          (heldCause n.phase n.role mb n.why) children } }

private theorem terminal_phase {s : State} {t : Task} (h : terminalHold s t = true) :
    terminalChildPhase (stepAt t t.«at»).1.phase = true := by
  simp only [terminalHold, Bool.and_eq_true] at h
  have hh := h.1.1
  unfold heldBefore at hh
  dsimp only at hh
  by_cases hr : ((stepAt t t.«at»).1.phase == Retro) = true
  · simp only [terminalChildPhase, hr, Bool.true_or]
  · by_cases hm : ((stepAt t t.«at»).1.phase == Merging) = true
    · simp only [terminalChildPhase, hm, Bool.or_true]
    · simp [hr, hm] at hh

private theorem awaitTerminal_eq (st : Stepping) (i : Nat) (t : Task) (mb : Bool) (c : Handoff)
    (n : Notice) (reason : String) (children : List OpenChild)
    (hp : terminalChildPhase (stepAt t t.«at»).1.phase = true) :
    awaitChildren st i t mb c n reason children =
      { st with
        s := { st.s with
          tasks := st.s.tasks.set i { t with state := TaskAwaitingChildren },
          childrenWait :=
            { owner := t.id, start := (stepAt t t.«at»).1.phase, since := st.«at»,
              reason := childrenWaitReason st.s.issue (heldCause n.phase n.role mb n.why) children,
              children := childKeys children },
          lastEffect := st.s.lastEffect + 1 + 1 },
        effects := st.effects ++ [waitWrite st t mb c n reason children, waitNotice st t mb c n children] } := by
  unfold awaitChildren waitWrite waitNotice
  simp only [hp, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, putTask, emit,
    childKeys_forIn, childKeys, List.append_assoc, List.cons_append, List.nil_append] <;> rfl

private theorem tellEnded_frame (st : Stepping) (n : Notice) :
    (tellEnded st n).s.tasks = st.s.tasks ∧ (tellEnded st n).s.issue = st.s.issue ∧
      (tellEnded st n).«at» = st.«at» ∧ ∃ l, (tellEnded st n).effects = st.effects ++ l := by
  unfold tellEnded
  split
  · exact ⟨rfl, rfl, rfl, _, rfl⟩
  · exact ⟨rfl, rfl, rfl, [], (List.append_nil _).symm⟩

/-- A terminal hold saves the exact task, phase and move without launching another run. -/
theorem holdsStart_sets_move (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    {reason : String} (h : terminalHold st.s t = true) :
    let out := (holdsStart st t mb c n reason).2
    (holdsStart st t mb c n reason).1 = true ∧
      out.s.tasks = st.s.tasks.set (taskIndex st.s.tasks t.id).1 { t with state := TaskAwaitingChildren } ∧
      out.s.childrenWait.owner = t.id ∧ out.s.childrenWait.start = (stepAt t t.«at»).1.phase ∧
      out.s.childrenWait.since = st.«at» ∧
      ∃ f ∈ out.effects, f.kind = EffectAwaitChildren ∧ f.owe.task = t.id ∧ f.owe.place = t.«at» ∧
        f.owe.movedBack = mb ∧ f.owe.report = c ∧ f.owe.reason = reason ∧ f.children = completionChildren st.s := by
  dsimp only
  rcases hi : taskIndex st.s.tasks t.id with ⟨i, found⟩
  simp only [holdsStart, hi, h, ↓reduceIte]
  rw [awaitTerminal_eq _ _ _ _ _ _ _ _ (terminal_phase h)]
  obtain ⟨ht, -, ha, -⟩ := tellEnded_frame st n
  refine ⟨True.intro, by rw [ht], rfl, rfl, ha,
    waitWrite (tellEnded st n) t mb c n reason (completionChildren st.s), ?_, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  exact List.mem_append_right _ List.mem_cons_self

/-- The saved reason and both new effects name the move the caller gave. -/
theorem holdsStart_words (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    {reason : String} (h : terminalHold st.s t = true) :
    let out := (holdsStart st t mb c n reason).2
    let cause := heldCause n.phase n.role mb n.why
    let children := completionChildren st.s
    out.s.childrenWait.reason = childrenWaitReason st.s.issue cause children ∧
      ∃ previous write notice, out.effects = st.effects ++ previous ++ [write, notice] ∧
        write.kind = EffectAwaitChildren ∧ write.notice.why = cause ∧
        notice.kind = EffectNotice ∧ notice.notice.kind = NoticeAwaitingChildren ∧
        notice.notice.why = awaitingChildrenWords st.s.issue { t with state := TaskAwaitingChildren } cause children := by
  dsimp only
  rcases hidx : taskIndex st.s.tasks t.id with ⟨i, found⟩
  simp only [holdsStart, hidx, h, ↓reduceIte]
  rw [awaitTerminal_eq _ _ _ _ _ _ _ _ (terminal_phase h)]
  obtain ⟨-, hi, -, l, he⟩ := tellEnded_frame st n
  refine ⟨?_, l, waitWrite (tellEnded st n) t mb c n reason (completionChildren st.s),
    waitNotice (tellEnded st n) t mb c n (completionChildren st.s), ?_, rfl, rfl, rfl, rfl, ?_⟩
  · rw [hi]
  · rw [he]
  · simp only [waitNotice, hi]

private def retro : Task :=
  { (default : Task) with
    id := "a", state := TaskRunning, «at» := 2,
    line := [{ (default : LineStep) with phase := Testing, role := Tester },
      { (default : LineStep) with phase := Retro, role := Implementer, claim := "i" }] }

private def base : Stepping :=
  { s := { (default : State) with issue := "L-7", owner := "L-1/architect", tasks := [retro] }, effects := [], «at» := 300 }

private def ended : Notice :=
  { (default : Notice) with
    kind := NoticePhaseFinished, task := "a", place := 1, phase := Testing,
    role := Tester, why := "move back to resolve the included work" }

/-- An included child holds the default retro, with the native move payload and no legacy notice.
Without the child it does not hold the start. -/
example :
    let st := { base with s.openChildren := [{ key := "L-8", status := "todo", cycle := "" }] }
    let (held, out) := holdsStart st retro true default ended "return"
    held = true ∧ (out.s.tasks.getD 0 default).state = TaskAwaitingChildren ∧
      out.effects.any (fun f => f.notice.kind == "retro-held") = false ∧
      out.effects.any (fun f => f.kind == EffectAwaitChildren && f.owe.movedBack && f.notice.why == ended.why) = true ∧
      (holdsStart base retro true default ended "return").1 = false := by
  decide +kernel

end Workflow.ChildWaitMove
