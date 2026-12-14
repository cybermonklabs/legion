import Cores.Sessions.Proofs.Keys

/-!
# The effects a step emits only grow

`OG c d`: every effect `c` has emitted is among those of `d`. Each function from the settle loop on
only appends, so an effect the event's handler emits is in the step's output.
-/

namespace Sessions

structure OG (c d : Ctx) : Prop where
  mem : ∀ x ∈ c.out, x ∈ d.out

theorem OG.refl (c : Ctx) : OG c c := ⟨fun _ h => h⟩
theorem OG.trans {c d e : Ctx} (h₁ : OG c d) (h₂ : OG d e) : OG c e := ⟨fun x h => h₂.mem x (h₁.mem x h)⟩

theorem OG.emit_ {c d : Ctx} (h : OG c d) (e : Effect) : OG c (d.emit_ e) := ⟨fun x hx => by
  rw [Ctx.emit__out]; exact List.mem_append_left _ (h.mem x hx)⟩
theorem OG.setS {c d : Ctx} (h : OG c d) (s : State) : OG c (d.setS s) := ⟨h.mem⟩
theorem OG.modAgent {c d : Ctx} (h : OG c d) (k : String) (f : Agent → Agent) : OG c (d.modAgent k f) := ⟨h.mem⟩
theorem OG.modIssue {c d : Ctx} (h : OG c d) (k : String) (f : Issue → Issue) : OG c (d.modIssue k f) := ⟨h.mem⟩
theorem OG.modOp {c d : Ctx} (h : OG c d) (k : String) (f : Op → Op) : OG c (d.modOp k f) := ⟨h.mem⟩
theorem OG.removeWait {c d : Ctx} (h : OG c d) (w : Wait) : OG c (d.removeWait w) := ⟨h.mem⟩
theorem OG.ite {c d₁ d₂ : Ctx} {p : Prop} [Decidable p] (h₁ : OG c d₁) (h₂ : OG c d₂) :
    OG c (if p then d₁ else d₂) := by
  split
  · exact h₁
  · exact h₂
theorem OG.foldl {β : Type} {c : Ctx} (g : Ctx → β → Ctx) (hg : ∀ d b, OG d (g d b)) :
    ∀ (xs : List β) (d : Ctx), OG c d → OG c (xs.foldl g d)
  | [], _, h => h
  | x :: xs, d, h => OG.foldl g hg xs (g d x) (h.trans (hg d x))

theorem OG.removeHold {c d : Ctx} (h : OG c d) (k : String) (n : Int64) : OG c (d.removeHold k n) := by
  unfold Ctx.removeHold
  split
  · exact h
  · exact h.setS _
theorem OG.stop {c d : Ctx} (h : OG c d) (k w : String) : OG c (d.stop k w) := by
  unfold Ctx.stop
  split
  · exact h
  · simp only [Ctx.emit_eq]
    exact (((h.emit_ _).modAgent _ _).removeHold _ _).emit_ _
theorem OG.emitPhase {c d : Ctx} (h : OG c d) (k : String) : OG c (d.emitPhase k) := by
  rw [Ctx.emitPhase_eq]
  split
  · exact h
  · split
    · exact h
    · exact (h.emit_ _).modOp _ _
theorem OG.endParkEarly {c d : Ctx} (h : OG c d) (k : String) : OG c (d.endParkEarly k) := by
  unfold Ctx.endParkEarly
  split
  · exact h
  · dsimp only
    split
    · exact (h.modOp _ _).emitPhase _
    · refine OG.modOp ?_ _ _
      split
      · exact h.emit_ _
      · exact h
theorem OG.opStep {c d : Ctx} (h : OG c d) (k : String) : OG c (d.opStep k) := by
  unfold Ctx.opStep
  split
  · exact h
  · rename_i is _
    dsimp only
    generalize (if is.op.kind == OpPark then "backlog" else "pod replacement") = why
    have hf : ∀ (xs : List String) (d' : Ctx), OG c d' → OG c (xs.foldl (fun c j =>
        match c.s.agent? j with
        | some a => if a.issue == k && live a.proc then c.stop j why else c
        | none => c) d') := by
      refine OG.foldl _ (fun d j => ?_)
      split
      · split
        · exact (OG.refl d).stop _ _
        · exact OG.refl d
      · exact OG.refl d
    repeat' split
    all_goals first
      | exact h
      | exact (h.modOp _ _).emitPhase _
      | exact h.emitPhase _
      | exact h.endParkEarly _
      | exact ((hf _ _ h).modOp _ _).emitPhase _
      | exact hf _ _ h
theorem OG.replaceGateC {c d : Ctx} (h : OG c d) : OG c d.replaceGateC := by
  unfold Ctx.replaceGateC Ctx.replaceGate
  dsimp only
  repeat' split
  all_goals first | exact h.setS _ | exact h
theorem OG.openReplacements {c d : Ctx} (h : OG c d) : OG c d.openReplacements := by
  unfold Ctx.openReplacements
  refine OG.foldl _ (fun d k => ?_) _ d h
  try dsimp only
  split
  · exact OG.refl d
  · split
    · exact OG.refl d
    · simp only [Ctx.replaceGate_eq]
      split
      · exact (OG.refl d).replaceGateC
      · exact ((OG.refl d).replaceGateC).modIssue _ _
theorem OG.markOwed {c d : Ctx} (h : OG c d) (k : String) : OG c (d.markOwed k) := h.modAgent _ _
theorem OG.agentRule {c d : Ctx} (h : OG c d) (k : String) : OG c (d.agentRule k) := by
  unfold Ctx.agentRule
  split
  · exact h
  · dsimp only
    repeat' split
    all_goals first
      | exact h
      | exact h.modAgent _ _
      | exact h.stop _ _
      | exact (h.stop _ _).modAgent _ _
      | exact (h.setS _).modAgent _ _
theorem OG.grant {c d : Ctx} (h : OG c d) (k : String) : OG c (d.grant k) := by
  unfold Ctx.grant
  split
  · exact h
  · extract_lets now a1
    split
    extract_lets a2 a3 a4 head a5 a6 iss c1
    have hc1 : OG c c1 := ⟨h.mem⟩
    simp only [Ctx.emit_eq]
    split
    · exact ((hc1.emit_ _).modAgent _ _).setS _
    · exact (hc1.emit_ _).modAgent _ _
theorem OG.line {c d : Ctx} (h : OG c d) : OG c d.line := by
  unfold Ctx.line
  suffices key : ∀ (ks : List String) (cb : Ctx × Bool), OG c cb.1 → OG c (ks.foldl (fun (cb : Ctx × Bool) k =>
      let (c, heldBack) := cb
      match c.s.agent? k with
      | none => (c, heldBack)
      | some a =>
        let pod := (c.s.issueOf a).pod
        if c.s.gated a && (c.s.holds.find? (·.pod == pod)).any (·.agent != a.key) then (c, heldBack)
        else if c.l.ratePerMinute > 0 && !c.s.exempt c.l a then
          if heldBack then (c, heldBack)
          else
            let iv := 60000 / c.l.ratePerMinute
            let t := max c.s.rateTAT c.s.now
            if t - c.s.now > (c.l.rateBurst - 1) * iv then (c, true)
            else ((c.setS { c.s with rateTAT := t + iv }).grant k, heldBack)
        else (c.grant k, heldBack)) cb).1 from key _ (d, false) h
  intro ks
  induction ks with
  | nil => intro cb h; exact h
  | cons k ks ih =>
    intro cb h
    rw [List.foldl_cons]
    apply ih
    obtain ⟨d, hb⟩ := cb
    try dsimp only
    split
    · exact h
    · try dsimp only
      repeat' split
      all_goals
        try dsimp only
        first
          | exact (h.setS _).grant _
          | exact h
theorem OG.wakeC {c d : Ctx} (h : OG c d) (w : Wait) : OG c (d.wakeC w) := by
  rw [Ctx.wakeC_eq]
  split
  · have h0 : OG c (d.wakeFrom w) := by
      unfold Ctx.wakeFrom
      split
      · exact h.setS _
      · exact h
    unfold Ctx.endWait
    dsimp only
    split
    · exact ((h0.emit_ _).removeWait _).emit_ _
    · exact (h0.emit_ _).removeWait _
  · exact h
theorem OG.wakeDue {c d : Ctx} (h : OG c d) : OG c d.wakeDue := by
  unfold Ctx.wakeDue
  refine OG.foldl _ (fun d w => ?_) _ d h
  try dsimp only
  split
  · exact (OG.refl d).wakeC w
  · exact OG.refl d
theorem OG.reconcile {c d : Ctx} (h : OG c d) : OG c d.reconcile := by
  unfold Ctx.reconcile
  dsimp only
  refine OG.wakeDue (OG.line ?_)
  refine OG.foldl _ (fun d k => ((OG.refl d).markOwed k).agentRule k) _ _ ?_
  exact OG.openReplacements (OG.foldl _ (fun d k => (OG.refl d).opStep k) _ d h)
theorem OG.settle : ∀ (n : Nat) {c d : Ctx}, OG c d → OG c (Ctx.settle n d)
  | 0, _, _, h => h
  | n + 1, c, d, h => by
    unfold Ctx.settle
    dsimp only
    split
    · exact h.reconcile
    · exact OG.settle n h.reconcile
theorem OG.tellFacts {c d : Ctx} (h : OG c d) : OG c d.tellFacts := by
  unfold Ctx.tellFacts
  refine OG.foldl _ (fun d k => ?_) _ d h
  try dsimp only
  split
  · exact OG.refl d
  · try dsimp only
    split
    · exact OG.refl d
    · exact ((OG.refl d).modAgent _ _).emit_ _
theorem OG.updateAlarm {c d : Ctx} (h : OG c d) : OG c d.updateAlarm := by
  unfold Ctx.updateAlarm
  exact OG.ite h ((h.setS _).emit_ _)

/-- An effect the event's handler emits is in the step's output. -/
theorem OG.step (l : Limits) (s : State) (e : Event) : OG (startC l s e) (stepC l s e) := by
  unfold stepC
  exact (OG.settle _ (OG.refl _)).tellFacts.updateAlarm

end Sessions
