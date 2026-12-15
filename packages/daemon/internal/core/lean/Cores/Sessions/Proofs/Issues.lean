import Cores.Sessions.Proofs.Frame

/-!
# The issues of a reachable state and the functions that change them

`Inv` holds of every reachable state: issue keys are distinct, so `issue? k` names the one issue a
`modIssue k` changes, and an operation with a phase or a frozen pod has a kind. `Rel2 R` relates two
issue lists element by element; each function that changes issues relates its input and output by one
of the relations below.
-/

namespace Sessions

/-! ## Lists -/

inductive Rel2 {α : Type} (R : α → α → Prop) : List α → List α → Prop
  | nil : Rel2 R [] []
  | cons {a b : α} {l l' : List α} : R a b → Rel2 R l l' → Rel2 R (a :: l) (b :: l')

namespace Rel2

variable {α : Type} {R S : α → α → Prop}

theorem refl (hR : ∀ a, R a a) : ∀ l : List α, Rel2 R l l
  | [] => .nil
  | a :: l => .cons (hR a) (refl hR l)

theorem trans (hR : ∀ a b c, R a b → R b c → R a c) :
    ∀ {l₁ l₂ l₃ : List α}, Rel2 R l₁ l₂ → Rel2 R l₂ l₃ → Rel2 R l₁ l₃
  | _, _, _, .nil, .nil => .nil
  | _, _, _, .cons h₁ t₁, .cons h₂ t₂ => .cons (hR _ _ _ h₁ h₂) (trans hR t₁ t₂)

theorem imp (h : ∀ a b, R a b → S a b) : ∀ {l l' : List α}, Rel2 R l l' → Rel2 S l l'
  | _, _, .nil => .nil
  | _, _, .cons h₁ t => .cons (h _ _ h₁) (imp h t)

theorem map_self {g : α → α} : ∀ {l : List α}, (∀ a ∈ l, R a (g a)) → Rel2 R l (l.map g)
  | [], _ => .nil
  | a :: l, h => .cons (h a (List.mem_cons_self ..)) (map_self fun b hb => h b (List.mem_cons_of_mem _ hb))

theorem mem_right : ∀ {l l' : List α} {b : α}, Rel2 R l l' → b ∈ l' → ∃ a ∈ l, R a b
  | _, _, _, .nil, hb => by simp at hb
  | _, _, _, .cons (a := a) h t, hb => by
    rcases List.mem_cons.1 hb with rfl | hb
    · exact ⟨a, List.mem_cons_self .., h⟩
    · obtain ⟨a', ha', h'⟩ := mem_right t hb
      exact ⟨a', List.mem_cons_of_mem _ ha', h'⟩

theorem mem_left : ∀ {l l' : List α} {a : α}, Rel2 R l l' → a ∈ l → ∃ b ∈ l', R a b
  | _, _, _, .nil, ha => by simp at ha
  | _, _, _, .cons (b := b) h t, ha => by
    rcases List.mem_cons.1 ha with rfl | ha
    · exact ⟨b, List.mem_cons_self .., h⟩
    · obtain ⟨b', hb', h'⟩ := mem_left t ha
      exact ⟨b', List.mem_cons_of_mem _ hb', h'⟩

theorem map_eq {β : Type} {f : α → β} (h : ∀ a b, R a b → f b = f a) :
    ∀ {l l' : List α}, Rel2 R l l' → l'.map f = l.map f
  | _, _, .nil => rfl
  | _, _, .cons h₁ t => by simp [h _ _ h₁, map_eq h t]

end Rel2

theorem mem_insertBy {α : Type} {lt : α → α → Bool} {x : α} :
    ∀ {l : List α} {y : α}, y ∈ insertBy lt x l ↔ y = x ∨ y ∈ l
  | [], y => by simp [insertBy]
  | z :: zs, y => by
    unfold insertBy
    split
    · rw [List.mem_cons, mem_insertBy, List.mem_cons, or_left_comm]
    · exact List.mem_cons

theorem mem_putBy {α : Type} {key : α → String} {x y : α} {xs : List α} (h : y ∈ putBy key x xs) : y = x ∨ y ∈ xs := by
  unfold putBy at h
  split at h
  · obtain ⟨z, hz, rfl⟩ := List.mem_map.1 h
    split
    · exact .inl rfl
    · exact .inr hz
  · exact mem_insertBy.1 h

theorem nodup_insertBy {α : Type} {key : α → String} {lt : α → α → Bool} {x : α} :
    ∀ {l : List α}, key x ∉ l.map key → (l.map key).Nodup → ((insertBy lt x l).map key).Nodup
  | [], _, _ => by simp [insertBy]
  | z :: zs, hx, hnd => by
    rw [List.map_cons, List.nodup_cons] at hnd
    rw [List.map_cons, List.mem_cons, not_or] at hx
    unfold insertBy
    split
    · rw [List.map_cons, List.nodup_cons]
      refine ⟨?_, nodup_insertBy hx.2 hnd.2⟩
      intro hz
      obtain ⟨y, hy, hk⟩ := List.mem_map.1 hz
      rcases mem_insertBy.1 hy with rfl | hy
      · exact hx.1 hk
      · exact hnd.1 (hk ▸ List.mem_map_of_mem hy)
    · simp only [List.map_cons, List.nodup_cons, List.mem_cons]
      exact ⟨fun h => h.elim hx.1 hx.2, hnd.1, hnd.2⟩

theorem find?_key {α : Type} {key : α → String} :
    ∀ {l : List α} {i : α}, (l.map key).Nodup → i ∈ l → l.find? (fun x => key x == key i) = some i
  | [], _, _, h => by simp at h
  | j :: l, i, hnd, hi => by
    rw [List.map_cons, List.nodup_cons] at hnd
    rw [List.find?_cons]
    by_cases hj : key j = key i
    · have : j = i := by
        rcases List.mem_cons.1 hi with rfl | hi'
        · rfl
        · exact absurd (hj ▸ List.mem_map_of_mem hi') hnd.1
      simp [hj, this]
    · have hi' : i ∈ l := by
        rcases List.mem_cons.1 hi with rfl | h
        · exact absurd rfl hj
        · exact h
      have hb : (key j == key i) = false := by simpa using hj
      rw [hb]
      exact find?_key hnd.2 hi'

/-! ## The invariant -/

def OpOK (o : Op) : Prop := o.kind = OpPark ∨ o.kind = OpReplace ∨ (o.phase = PhaseNone ∧ o.frozen = false)

def Inv (s : State) : Prop := (s.issues.map (·.key)).Nodup ∧ ∀ i ∈ s.issues, OpOK i.op

theorem OpOK.kind_of_phase {o : Op} (h : OpOK o) (hp : o.phase ≠ PhaseNone) :
    o.kind = OpPark ∨ o.kind = OpReplace := by
  rcases h with h | h | h
  · exact .inl h
  · exact .inr h
  · exact absurd h.1 hp

theorem OpOK.kind_of_frozen {o : Op} (h : OpOK o) (hf : o.frozen = true) :
    o.kind = OpPark ∨ o.kind = OpReplace := by
  rcases h with h | h | h
  · exact .inl h
  · exact .inr h
  · simp [h.2] at hf

theorem OpOK.phase_of_none {o : Op} (h : OpOK o) (hk : o.kind = OpNone) : o.phase = PhaseNone := by
  rcases h with h | h | h
  · rw [hk] at h; exact absurd h (by decide)
  · rw [hk] at h; exact absurd h (by decide)
  · exact h.1

theorem OpOK.of_kind {o : Op} (h : o.kind = OpPark ∨ o.kind = OpReplace) : OpOK o := by
  rcases h with h | h
  · exact .inl h
  · exact .inr (.inl h)

theorem OpOK.empty : OpOK {} := .inr (.inr ⟨rfl, rfl⟩)

theorem Inv.empty : Inv {} := ⟨by simp, by simp⟩

/-! ## Rows by key -/

theorem State.issue?_mem {s : State} {k : String} {is : Issue} (h : s.issue? k = some is) :
    is ∈ s.issues ∧ is.key = k :=
  ⟨List.mem_of_find?_eq_some h, by simpa using List.find?_some h⟩

theorem State.issue?_of_mem {s : State} {i : Issue} (hnd : (s.issues.map (·.key)).Nodup)
    (hi : i ∈ s.issues) : s.issue? i.key = some i :=
  find?_key (key := Issue.key) hnd hi

theorem State.issue?_unique {s : State} {k : String} {is i : Issue} (hnd : (s.issues.map (·.key)).Nodup)
    (h : s.issue? k = some is) (hi : i ∈ s.issues) (hk : i.key = k) : i = is := by
  have := State.issue?_of_mem hnd hi
  rw [hk, h] at this
  exact (Option.some.inj this).symm

theorem State.issue?_congr {s s' : State} (h : s'.issues = s.issues) (k : String) : s'.issue? k = s.issue? k := by
  simp [State.issue?, h]

theorem Ctx.modIssue_issues (c : Ctx) (k : String) (f : Issue → Issue) :
    (c.modIssue k f).s.issues = c.s.issues.map fun i => if i.key == k then f i else i := rfl

theorem Ctx.modIssue_l (c : Ctx) (k : String) (f : Issue → Issue) : (c.modIssue k f).l = c.l := rfl
theorem Ctx.modIssue_out (c : Ctx) (k : String) (f : Issue → Issue) : (c.modIssue k f).out = c.out := rfl

theorem Ctx.modIssue_issue? (c : Ctx) (k : String) (f : Issue → Issue) (hf : ∀ i, (f i).key = i.key) :
    (c.modIssue k f).s.issue? k = (c.s.issue? k).map f := by
  have hkey : ∀ i, (if i.key == k then f i else i).key = i.key := by
    intro i; split <;> simp [hf]
  simp only [State.issue?, Ctx.modIssue_issues, List.find?_map]
  have : ((fun i : Issue => i.key == k) ∘ fun i => if i.key == k then f i else i) = fun i => i.key == k := by
    funext i; simp only [Function.comp, hkey]
  rw [this]
  cases h : c.s.issues.find? (fun i => i.key == k) with
  | none => rfl
  | some i =>
    have hk : i.key = k := by simpa using List.find?_some h
    simp [hk]

theorem rel2_modIssue {R : Issue → Issue → Prop} (hR : ∀ i, R i i) (c : Ctx) (k : String) (f : Issue → Issue)
    (h : ∀ i ∈ c.s.issues, i.key = k → R i (f i)) : Rel2 R c.s.issues (c.modIssue k f).s.issues := by
  rw [Ctx.modIssue_issues]
  apply Rel2.map_self
  intro i hi
  split
  next hk => exact h i hi (by simpa using hk)
  · exact hR i

/-! ## Relations between an issue and the issue a function makes of it -/

/-- Only fields that no property reads changed. -/
def Tweak (i i' : Issue) : Prop :=
  i'.key = i.key ∧ i'.drift = i.drift ∧ i'.replaceAsked = i.replaceAsked ∧ i'.op.kind = i.op.kind ∧
    i'.op.phase = i.op.phase ∧ i'.op.frozen = i.op.frozen

/-- What an event's handler may do to an issue: no new park, no new replacement, no new ask. -/
def RA (i i' : Issue) : Prop :=
  i'.key = i.key ∧ (OpOK i.op → OpOK i'.op) ∧ (i'.op.kind = OpPark → i.op.kind = OpPark) ∧
    (i'.op.kind = OpReplace → i.op.kind = OpReplace) ∧ (i'.replaceAsked ≠ "" → i.replaceAsked ≠ "")

def bd (l : Limits) (k : String) : Bool := l.breakingDrift.contains k || l.startWaitDrift.contains k

/-- What the settle loop may do to an issue: open a replacement the limits or an ask justify, end an
operation, and never leave the releasing phase. -/
def RS (l : Limits) (i i' : Issue) : Prop :=
  i'.key = i.key ∧ i'.drift = i.drift ∧ (OpOK i.op → OpOK i'.op) ∧ (i'.op.kind = OpPark → i.op.kind = OpPark) ∧
    (i'.op.kind = OpReplace → i.op.kind = OpReplace ∨ i.replaceAsked ≠ "" ∨ i.drift.any (bd l) = true) ∧
    (i'.replaceAsked ≠ "" → i.replaceAsked ≠ "") ∧
    (i.op.phase = PhaseReleasing → i'.op.phase = PhaseReleasing ∧ i'.op.kind = i.op.kind)

theorem Tweak.refl (i : Issue) : Tweak i i := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem Tweak.trans {a b c : Issue} (h₁ : Tweak a b) (h₂ : Tweak b c) : Tweak a c := by
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := h₁
  obtain ⟨g1, g2, g3, g4, g5, g6⟩ := h₂
  exact ⟨g1.trans h1, g2.trans h2, g3.trans h3, g4.trans h4, g5.trans h5, g6.trans h6⟩

theorem OpOK.congr {o o' : Op} (hk : o'.kind = o.kind) (hp : o'.phase = o.phase) (hf : o'.frozen = o.frozen)
    (h : OpOK o) : OpOK o' := by
  unfold OpOK at *; rw [hk, hp, hf]; exact h

theorem Tweak.ra {i i' : Issue} (h : Tweak i i') : RA i i' := by
  obtain ⟨h1, -, h3, h4, h5, h6⟩ := h
  exact ⟨h1, OpOK.congr h4 h5 h6, fun h => h4 ▸ h, fun h => h4 ▸ h, fun h => h3 ▸ h⟩

theorem Tweak.rs (l : Limits) {i i' : Issue} (h : Tweak i i') : RS l i i' := by
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := h
  exact ⟨h1, h2, OpOK.congr h4 h5 h6, fun h => h4 ▸ h, fun h => .inl (h4 ▸ h), fun h => h3 ▸ h,
    fun h => ⟨h5.trans h, h4⟩⟩

theorem RA.refl (i : Issue) : RA i i := (Tweak.refl i).ra

theorem RA.trans {a b c : Issue} (h₁ : RA a b) (h₂ : RA b c) : RA a c := by
  obtain ⟨h1, h2, h3, h4, h5⟩ := h₁
  obtain ⟨g1, g2, g3, g4, g5⟩ := h₂
  exact ⟨g1.trans h1, g2 ∘ h2, h3 ∘ g3, h4 ∘ g4, h5 ∘ g5⟩

theorem RS.refl (l : Limits) (i : Issue) : RS l i i := (Tweak.refl i).rs l

theorem RS.trans {l : Limits} {a b c : Issue} (h₁ : RS l a b) (h₂ : RS l b c) : RS l a c := by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h₁
  obtain ⟨g1, g2, g3, g4, g5, g6, g7⟩ := h₂
  refine ⟨g1.trans h1, g2.trans h2, g3 ∘ h3, h4 ∘ g4, ?_, h6 ∘ g6, ?_⟩
  · intro hc
    rcases g5 hc with hb | hb | hb
    · exact h5 hb
    · exact .inr (.inl (h6 hb))
    · exact .inr (.inr (h2 ▸ hb))
  · intro ha
    obtain ⟨hb1, hb2⟩ := h7 ha
    obtain ⟨hc1, hc2⟩ := g7 hb1
    exact ⟨hc1, hc2.trans hb2⟩

theorem Inv.of_rel2 {s s' : State} {R : Issue → Issue → Prop} (hkey : ∀ i i', R i i' → i'.key = i.key)
    (hok : ∀ i i', R i i' → OpOK i.op → OpOK i'.op) (hr : Rel2 R s.issues s'.issues) (h : Inv s) : Inv s' := by
  refine ⟨?_, ?_⟩
  · rw [Rel2.map_eq (f := Issue.key) hkey hr]; exact h.1
  · intro i' hi'
    obtain ⟨i, hi, hR⟩ := hr.mem_right hi'
    exact hok i i' hR (h.2 i hi)

theorem Inv.of_RA {s s' : State} (hr : Rel2 RA s.issues s'.issues) (h : Inv s) : Inv s' :=
  Inv.of_rel2 (fun _ _ h => h.1) (fun _ _ h => h.2.1) hr h

theorem Inv.of_RS {l : Limits} {s s' : State} (hr : Rel2 (RS l) s.issues s'.issues) (h : Inv s) : Inv s' :=
  Inv.of_rel2 (fun _ _ h => h.1) (fun _ _ h => h.2.2.1) hr h

/-- A `modOp` relates the issue it changes by `R`, given what the operation is now. -/
theorem rel2_modOp {R : Issue → Issue → Prop} (hR : ∀ i, R i i) {c : Ctx} {k : String} {is : Issue}
    (hnd : (c.s.issues.map (·.key)).Nodup) (hfind : c.s.issue? k = some is) (f : Op → Op)
    (h : R is { is with op := f is.op }) : Rel2 R c.s.issues (c.modOp k f).s.issues :=
  rel2_modIssue hR c k _ fun i hi hk => State.issue?_unique hnd hfind hi hk ▸ h

theorem Ctx.modOp_issue? (c : Ctx) (k : String) (f : Op → Op) :
    (c.modOp k f).s.issue? k = (c.s.issue? k).map fun i => { i with op := f i.op } :=
  Ctx.modIssue_issue? c k _ fun _ => rfl

theorem rel2_tweak_modOp (c : Ctx) (k : String) (f : Op → Op)
    (h : ∀ o, (f o).kind = o.kind ∧ (f o).phase = o.phase ∧ (f o).frozen = o.frozen) :
    Rel2 Tweak c.s.issues (c.modOp k f).s.issues :=
  rel2_modIssue Tweak.refl c k _ fun _ _ _ => ⟨rfl, rfl, rfl, (h _).1, (h _).2.1, (h _).2.2⟩

/-! ## Effects of `release_pod` and the issues they name -/

/-- Each `release_pod` emitted names an issue whose operation, a park or a replacement, is releasing. -/
def J (c : Ctx) : Prop :=
  ∀ x ∈ c.out.filter isRel, ∃ i ∈ c.s.issues, i.key = x.podWork.issue ∧ i.op.phase = PhaseReleasing ∧
    (i.op.kind = OpPark ∨ i.op.kind = OpReplace)

theorem rf_issues {c c' : Ctx} (h : rf c' = rf c) : c'.s.issues = c.s.issues := congrArg (·.2.1) h
theorem rf_l {c c' : Ctx} (h : rf c' = rf c) : c'.l = c.l := congrArg (·.1) h
theorem rf_out {c c' : Ctx} (h : rf c' = rf c) : c'.out.filter isRel = c.out.filter isRel := congrArg (·.2.2) h

theorem J.of_rf {c c' : Ctx} (h : rf c' = rf c) (hJ : J c) : J c' := by
  unfold J; rw [rf_out h, rf_issues h]; exact hJ

theorem J.of_rel2 {c c' : Ctx} {R : Issue → Issue → Prop}
    (hR : ∀ i i', R i i' → i.op.phase = PhaseReleasing → i'.key = i.key ∧ i'.op.phase = PhaseReleasing ∧
      i'.op.kind = i.op.kind)
    (hr : Rel2 R c.s.issues c'.s.issues) (hout : c'.out.filter isRel = c.out.filter isRel) (hJ : J c) : J c' := by
  intro x hx
  rw [hout] at hx
  obtain ⟨i, hi, hk, hp, hkind⟩ := hJ x hx
  obtain ⟨i', hi', hR'⟩ := hr.mem_left hi
  obtain ⟨h1, h2, h3⟩ := hR i i' hR' hp
  exact ⟨i', hi', h1.trans hk, h2, h3 ▸ hkind⟩

theorem J.of_nil {c : Ctx} (h : c.out.filter isRel = []) : J c := by
  intro x hx; rw [h] at hx; simp at hx

theorem Tweak.rel {i i' : Issue} (h : Tweak i i') (_ : i.op.phase = PhaseReleasing) :
    i'.key = i.key ∧ i'.op.phase = PhaseReleasing ∧ i'.op.kind = i.op.kind :=
  ⟨h.1, h.2.2.2.2.1.trans ‹_›, h.2.2.2.1⟩

theorem RS.rel {l : Limits} {i i' : Issue} (h : RS l i i') (hp : i.op.phase = PhaseReleasing) :
    i'.key = i.key ∧ i'.op.phase = PhaseReleasing ∧ i'.op.kind = i.op.kind :=
  ⟨h.1, (h.2.2.2.2.2.2 hp).1, (h.2.2.2.2.2.2 hp).2⟩

/-! ## `emitPhase` -/

/-- The effect of the operation's phase, as `emitPhase` chooses it. -/
def phaseEffect (is : Issue) : Option Effect :=
  let op := is.op
  let pw : PodWork := { issue := is.key, epoch := op.epoch, target := op.target }
  if op.phase == PhaseFreezing then some { kind := EffectFreezePod, podWork := pw }
  else if op.phase == PhaseThawing then some { kind := EffectThawPod, podWork := pw }
  else if op.phase == PhaseSaving then some { kind := EffectSaveWork, podWork := { pw with final := op.final } }
  else if op.phase == PhaseReleasing then some { kind := EffectReleasePod, podWork := pw }
  else if op.phase == PhaseRestoring || op.phase == PhaseDropping then
    some {
      kind := if op.phase == PhaseDropping then EffectDropSaved else EffectRestoreWork,
      savedWork := { issue := is.key, epoch := op.epoch, manifest := op.manifest } }
  else none

theorem Ctx.emitPhase_eq (c : Ctx) (k : String) : c.emitPhase k =
    match c.s.issue? k with
    | none => c
    | some is =>
      match phaseEffect is with
      | none => c
      | some e => (c.emit_ e).modOp k fun o => { o with effect := c.s.lastEffect + 1 } := by
  unfold Ctx.emitPhase phaseEffect
  rfl

theorem phaseEffect_rel {is : Issue} {e : Effect} (h : phaseEffect is = some e) (hk : isRel e = true) :
    is.op.phase = PhaseReleasing ∧ e.podWork.issue = is.key := by
  simp only [isRel, beq_iff_eq] at hk
  revert h
  unfold phaseEffect
  dsimp only
  repeat' split
  all_goals intro h
  all_goals first
    | (simp at h; done)
    | (cases h; simp_all)

theorem Ctx.emitPhase_l (c : Ctx) (k : String) : (c.emitPhase k).l = c.l := by
  rw [Ctx.emitPhase_eq]
  repeat' split
  all_goals rfl

theorem Ctx.emitPhase_tweak (c : Ctx) (k : String) : Rel2 Tweak c.s.issues (c.emitPhase k).s.issues := by
  rw [Ctx.emitPhase_eq]
  repeat' split
  · exact Rel2.refl Tweak.refl _
  · exact Rel2.refl Tweak.refl _
  · exact rel2_tweak_modOp (c.emit_ _) k _ fun _ => ⟨rfl, rfl, rfl⟩

/-- The `release_pod` effects `emitPhase` adds: one, naming the issue, when its operation is releasing. -/
theorem Ctx.emitPhase_out (c : Ctx) (k : String) :
    (c.emitPhase k).out.filter isRel = c.out.filter isRel ∨
    ∃ is, c.s.issue? k = some is ∧ is.op.phase = PhaseReleasing ∧
      ∃ x, (c.emitPhase k).out.filter isRel = c.out.filter isRel ++ [x] ∧ x.podWork.issue = is.key := by
  rw [Ctx.emitPhase_eq]
  split
  · exact .inl rfl
  · rename_i is hfind
    split
    · exact .inl rfl
    · rename_i e he
      simp only [Ctx.modOp, Ctx.modIssue, Ctx.setS_out, Ctx.emit__out, List.filter_append]
      by_cases hr : isRel { e with id := c.s.lastEffect + 1 } = true
      · have := phaseEffect_rel he (by simpa [isRel] using hr)
        exact .inr ⟨is, hfind, this.1, { e with id := c.s.lastEffect + 1 }, by simp [hr], this.2⟩
      · exact .inl (by simp [hr])

theorem Ctx.emitPhase_out_of {c : Ctx} {k : String}
    (h : ∀ is, c.s.issue? k = some is → is.op.phase ≠ PhaseReleasing) :
    (c.emitPhase k).out.filter isRel = c.out.filter isRel := by
  rcases c.emitPhase_out k with h' | ⟨is, hf, hp, -⟩
  · exact h'
  · exact absurd hp (h is hf)

theorem J.emitPhase {c : Ctx} {k : String} (hinv : Inv c.s) (hJ : J c) : J (c.emitPhase k) := by
  have hr := c.emitPhase_tweak k
  rcases c.emitPhase_out k with h' | ⟨is, hf, hp, x, hx, hxk⟩
  · exact J.of_rel2 (fun _ _ h hp => h.rel hp) hr h' hJ
  · intro y hy
    rw [hx, List.mem_append, List.mem_singleton] at hy
    rcases hy with hy | rfl
    · obtain ⟨i, hi, hk, hp', hkind⟩ := hJ y hy
      obtain ⟨i', hi', ht⟩ := hr.mem_left hi
      obtain ⟨h1, h2, h3⟩ := ht.rel hp'
      exact ⟨i', hi', h1.trans hk, h2, h3 ▸ hkind⟩
    · obtain ⟨his, -⟩ := State.issue?_mem hf
      obtain ⟨i', hi', ht⟩ := hr.mem_left his
      obtain ⟨h1, h2, h3⟩ := ht.rel hp
      exact ⟨i', hi', h1.trans hxk.symm, h2,
        h3 ▸ (hinv.2 is his).kind_of_phase (by rw [hp]; decide)⟩

end Sessions
