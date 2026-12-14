import Cores.Sessions.Proofs.Wanted
import Cores.Sessions.Proofs.WaitFrame
import Cores.Sessions.Proofs.Settle

/-!
# The settle loop keeps wanted agents wanted

`SR c d`: each agent and issue of `d` relates to its own in `c` by `RW` and `IR`, and the pause stays.
Every function of the settle loop, and the facts and the alarm, relate their input and output so.
-/

namespace Sessions

attribute [local simp] ProcDown ProcWaiting ProcLaunching ProcBooting ProcRegistered ProcReady ProcStopping ProcFailed

structure SR (c d : Ctx) : Prop where
  ag : Rel2 RW c.s.agents d.s.agents
  is : Rel2 IR c.s.issues d.s.issues
  paused : d.s.paused = c.s.paused

theorem SR.refl (c : Ctx) : SR c c := ⟨Rel2.refl RW.refl _, Rel2.refl IR.refl _, rfl⟩

theorem SR.trans {c d e : Ctx} (h₁ : SR c d) (h₂ : SR d e) : SR c e :=
  ⟨Rel2.trans (R := RW) (fun _ _ _ h h' => RW.trans h h') h₁.ag h₂.ag,
    Rel2.trans (R := IR) (fun _ _ _ h h' => IR.trans h h') h₁.is h₂.is, h₂.paused.trans h₁.paused⟩

theorem SR.wanted {c d : Ctx} (h : SR c d) {a : Agent} (ha : a ∈ c.s.agents) (hw : c.s.wanted a = true) :
    ∃ a' ∈ d.s.agents, a'.key = a.key ∧ a'.issue = a.issue ∧ d.s.wanted a' = true := by
  obtain ⟨a', ha', hr⟩ := h.ag.mem_left ha
  exact ⟨a', ha', hr.1, hr.2.2.1, wanted_mono hr h.paused (issueOf_IR h.is hr.2.2.1) hw⟩

theorem rel2_map_if {α : Type} {R : α → α → Prop} (hR : ∀ a, R a a) (p : α → Bool) (f : α → α)
    (hf : ∀ a, R a (f a)) (l : List α) : Rel2 R l (l.map fun a => if p a then f a else a) :=
  Rel2.map_self fun a _ => by
    split
    · exact hf a
    · exact hR a

theorem SR.emit_ {c d : Ctx} (h : SR c d) (e : Effect) : SR c (d.emit_ e) := ⟨h.ag, h.is, h.paused⟩
theorem SR.setS {c d : Ctx} (h : SR c d) (s : State) (h1 : s.agents = d.s.agents) (h2 : s.issues = d.s.issues)
    (h3 : s.paused = d.s.paused) : SR c (d.setS s) := ⟨h1 ▸ h.ag, h2 ▸ h.is, h3.trans h.paused⟩
theorem SR.modAgent {c d : Ctx} (h : SR c d) (k : String) (f : Agent → Agent) (hf : ∀ a, RW a (f a)) :
    SR c (d.modAgent k f) :=
  h.trans ⟨rel2_map_if RW.refl _ f hf _, Rel2.refl IR.refl _, rfl⟩
theorem SR.modIssue {c d : Ctx} (h : SR c d) (k : String) (f : Issue → Issue) (hf : ∀ i, IR i (f i)) :
    SR c (d.modIssue k f) :=
  h.trans ⟨Rel2.refl RW.refl _, rel2_map_if IR.refl _ f hf _, rfl⟩
theorem SR.modOp {c d : Ctx} (h : SR c d) (k : String) (f : Op → Op) (hf : ∀ o, (f o).kind = OpPark → o.kind = OpPark) :
    SR c (d.modOp k f) :=
  SR.modIssue h k _ fun i => ⟨rfl, rfl, rfl, hf i.op⟩

theorem SR.removeHold {c d : Ctx} (h : SR c d) (k : String) (n : Int64) : SR c (d.removeHold k n) := by
  unfold Ctx.removeHold; split
  · exact h
  · exact SR.setS h _ (by rfl) (by rfl) (by rfl)

theorem SR.ite {c d₁ d₂ : Ctx} {p : Prop} [Decidable p] (h₁ : SR c d₁) (h₂ : SR c d₂) :
    SR c (if p then d₁ else d₂) := by
  split
  · exact h₁
  · exact h₂

theorem SR.stop {c d : Ctx} (h : SR c d) (k w : String) : SR c (d.stop k w) := by
  unfold Ctx.stop
  split
  · exact h
  · simp only [Ctx.emit_eq]
    exact SR.emit_ (SR.removeHold (SR.modAgent (SR.emit_ h _) _ _
      (by intro a; exact ⟨rfl, rfl, rfl, rfl, by simp⟩)) _ _) _

theorem SR.emitPhase {c d : Ctx} (h : SR c d) (k : String) : SR c (d.emitPhase k) := by
  rw [Ctx.emitPhase_eq]
  split
  · exact h
  · split
    · exact h
    · exact SR.modOp (SR.emit_ h _) _ _ (by intro _ hk; exact hk)

theorem SR.endParkEarly {c d : Ctx} (h : SR c d) (k : String) : SR c (d.endParkEarly k) := by
  unfold Ctx.endParkEarly
  split
  · exact h
  · dsimp only
    split
    · exact SR.emitPhase (SR.modOp h _ _ (by intro _ hk; exact hk)) _
    · refine SR.modOp ?_ _ _ fun _ hk => by simp at hk
      split
      · exact SR.emit_ h _
      · exact h

theorem SR.opStep {c d : Ctx} (h : SR c d) (k : String) : SR c (d.opStep k) := by
  unfold Ctx.opStep
  split
  · exact h
  · rename_i is _
    dsimp only
    generalize (if is.op.kind == OpPark then "backlog" else "pod replacement") = why
    have hfold : ∀ (xs : List String) (d' : Ctx), SR c d' → SR c (xs.foldl (fun c j =>
        match c.s.agent? j with
        | some a => if a.issue == k && live a.proc then c.stop j why else c
        | none => c) d') := by
      intro xs
      induction xs with
      | nil => intro d' h'; exact h'
      | cons j js ih =>
        intro d' h'
        apply ih
        dsimp only
        split
        · split
          · exact SR.stop h' _ _
          · exact h'
        · exact h'
    repeat' split
    all_goals first
      | exact h
      | exact SR.emitPhase (SR.modOp h _ _ (by intro _ hk; exact hk)) _
      | exact SR.emitPhase h _
      | exact SR.endParkEarly h _
      | exact SR.emitPhase (SR.modOp (hfold _ _ h) _ _ (by intro _ hk; exact hk)) _
      | exact hfold _ _ h

theorem SR.openReplacements {c d : Ctx} (h : SR c d) : SR c d.openReplacements := by
  unfold Ctx.openReplacements
  refine foldl_inv (P := SR c) (fun d' k h' => ?_) _ d h
  try dsimp only
  split
  · exact h'
  · split
    · exact h'
    · simp only [Ctx.replaceGate_eq]
      have h1 : SR c d'.replaceGateC := by
        unfold Ctx.replaceGateC Ctx.replaceGate
        dsimp only
        repeat' split
        all_goals first | exact h' | exact SR.setS h' _ (by rfl) (by rfl) (by rfl)
      split
      · exact h1
      · exact SR.modIssue h1 _ _ fun i => ⟨rfl, rfl, rfl, fun hk => by simp at hk⟩

theorem SR.markOwed {c d : Ctx} (h : SR c d) (k : String) : SR c (d.markOwed k) := by
  unfold Ctx.markOwed
  refine SR.modAgent h _ _ fun a => ?_
  try dsimp only
  split
  · exact ⟨rfl, rfl, rfl, rfl, by simp⟩
  · split
    · exact ⟨rfl, rfl, rfl, rfl, by simp⟩
    · exact RW.refl a

theorem SR.agentRule {c d : Ctx} (h : SR c d) (k : String) : SR c (d.agentRule k) := by
  unfold Ctx.agentRule
  split
  · exact h
  · dsimp only
    repeat' split
    all_goals first
      | exact h
      | exact SR.modAgent h _ _ (by intro a; exact ⟨rfl, rfl, rfl, rfl, by simp⟩)
      | exact SR.stop h _ _
      | exact SR.modAgent (SR.stop h _ _) _ _ (by intro a; exact ⟨rfl, rfl, rfl, rfl, fun hp => hp⟩)
      | exact SR.modAgent (SR.setS h _ (by rfl) (by rfl) (by rfl)) _ _
          (by intro a; exact ⟨rfl, rfl, rfl, rfl, by simp⟩)

theorem SR.wakeC {c d : Ctx} (h : SR c d) (w : Wait) : SR c (d.wakeC w) := by
  rw [Ctx.wakeC_eq]
  split
  · have h0 : SR c (d.wakeFrom w) := by
      unfold Ctx.wakeFrom
      split
      · exact SR.setS h _ (by rfl) (by rfl) (by rfl)
      · exact h
    unfold Ctx.endWait Ctx.removeWait
    dsimp only
    split
    · exact SR.emit_ (SR.setS (SR.emit_ h0 _) _ (by rfl) (by rfl) (by rfl)) _
    · exact SR.setS (SR.emit_ h0 _) _ (by rfl) (by rfl) (by rfl)
  · exact h

theorem SR.wakeDue {c d : Ctx} (h : SR c d) : SR c d.wakeDue := by
  unfold Ctx.wakeDue
  refine foldl_inv (P := SR c) (fun d' w h' => ?_) _ d h
  try dsimp only
  split
  · exact SR.wakeC h' w
  · exact h'

theorem SR.tellFacts {c d : Ctx} (h : SR c d) : SR c d.tellFacts := by
  unfold Ctx.tellFacts
  refine foldl_inv (P := SR c) (fun d' k h' => ?_) _ d h
  try dsimp only
  split
  · exact h'
  · try dsimp only
    split
    · exact h'
    · exact SR.emit_ (SR.modAgent h' _ _ (by intro a; exact RW.refl a)) _

theorem SR.updateAlarm {c d : Ctx} (h : SR c d) : SR c d.updateAlarm := by
  unfold Ctx.updateAlarm
  try dsimp only
  exact SR.ite h (SR.emit_ (SR.setS h _ (by rfl) (by rfl) (by rfl)) _)

end Sessions
