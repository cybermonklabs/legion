import Cores.Sessions.Proofs.Issues

/-!
# An event's handler keeps `AInv`

`AInv l s e c`: the handler of `e`, applied to the state `s` after its deadlines, has emitted no
`release_pod` yet, and each issue of `c` holds a park only for a cause `parkCause s e` names, a
replacement only where `s` held one, and an ask only where `s` held one or `e` is the ask. Only the
save result emits a `release_pod`; `AFin` replaces the first clause by `J`.
-/

namespace Sessions

def RAe (s : State) (e : Event) (i i' : Issue) : Prop :=
  i'.key = i.key ∧ (OpOK i.op → OpOK i'.op) ∧
    (i'.op.kind = OpPark → i.op.kind = OpPark ∨ parkCause s e i') ∧
    (i'.op.kind = OpReplace → i.op.kind = OpReplace) ∧
    (i'.replaceAsked ≠ "" → i.replaceAsked ≠ "" ∨ (e.kind = EventReplacePod ∧ e.replacePod.issue = i'.key))

def PA (s : State) (e : Event) (iss : List Issue) : Prop :=
  ∀ i ∈ iss, (i.op.kind = OpPark → parkCause s e i) ∧
    (i.op.kind = OpReplace → s.opKind? i.key = some OpReplace) ∧
    (i.replaceAsked ≠ "" → (s.issue? i.key).any (·.replaceAsked != "") = true ∨
      (e.kind = EventReplacePod ∧ e.replacePod.issue = i.key))

theorem RAe.refl (s : State) (e : Event) (i : Issue) : RAe s e i i :=
  ⟨rfl, id, .inl, id, .inl⟩

theorem RA.rae {s : State} {e : Event} {i i' : Issue} (h : RA i i') : RAe s e i i' :=
  ⟨h.1, h.2.1, fun hp => .inl (h.2.2.1 hp), h.2.2.2.1, fun ha => .inl (h.2.2.2.2 ha)⟩

theorem PA.of_rel2 {s : State} {e : Event} {iss iss' : List Issue} (hr : Rel2 (RAe s e) iss iss')
    (h : PA s e iss) : PA s e iss' := by
  intro i' hi'
  obtain ⟨i, hi, h1, -, h3, h4, h5⟩ := hr.mem_right hi'
  obtain ⟨p1, p2, p3⟩ := h i hi
  refine ⟨fun hp => ?_, fun hr => ?_, fun ha => ?_⟩
  · rcases h3 hp with hp | hp
    · have := p1 hp
      simp only [parkCause] at this ⊢
      rw [h1]; exact this
    · exact hp
  · rw [h1]; exact p2 (h4 hr)
  · rcases h5 ha with ha | ha
    · rw [h1]; exact p3 ha
    · exact .inr ha

theorem PA.base {s : State} (e : Event) (hnd : (s.issues.map (·.key)).Nodup) : PA s e s.issues := by
  intro i hi
  have hf := State.issue?_of_mem hnd hi
  refine ⟨fun hp => .inl ?_, fun hr => ?_, fun ha => .inl ?_⟩
  · simp [State.opKind?, hf, hp]
  · simp [State.opKind?, hf, hr]
  · simpa [hf] using ha

structure AInv (l : Limits) (s : State) (e : Event) (c : Ctx) : Prop where
  lim : c.l = l
  inv : Inv c.s
  nil : c.out.filter isRel = []
  pa : PA s e c.s.issues

structure AFin (l : Limits) (s : State) (e : Event) (c : Ctx) : Prop where
  lim : c.l = l
  inv : Inv c.s
  j : J c
  pa : PA s e c.s.issues

variable {l : Limits} {s : State} {e : Event}

theorem AInv.fin {c : Ctx} (h : AInv l s e c) : AFin l s e c := ⟨h.lim, h.inv, J.of_nil h.nil, h.pa⟩

theorem AFin.dite {c₁ c₂ : Ctx} {p : Prop} [Decidable p] (h₁ : p → AFin l s e c₁) (h₂ : ¬p → AFin l s e c₂) :
    AFin l s e (if p then c₁ else c₂) := by
  split
  · exact h₁ ‹_›
  · exact h₂ ‹_›

theorem AInv.of_rf {c c' : Ctx} (h : rf c' = rf c) (ha : AInv l s e c) : AInv l s e c' where
  lim := (rf_l h).trans ha.lim
  inv := by unfold Inv; rw [rf_issues h]; exact ha.inv
  nil := (rf_out h).trans ha.nil
  pa := by rw [rf_issues h]; exact ha.pa

theorem AInv.ofRel {c c' : Ctx} (ha : AInv l s e c) (hr : Rel2 (RAe s e) c.s.issues c'.s.issues) (hl : c'.l = c.l)
    (hout : c'.out.filter isRel = c.out.filter isRel) : AInv l s e c' where
  lim := hl.trans ha.lim
  inv := Inv.of_rel2 (fun _ _ h => h.1) (fun _ _ h => h.2.1) hr ha.inv
  nil := hout.trans ha.nil
  pa := PA.of_rel2 hr ha.pa

theorem AInv.modIssue {c : Ctx} {k : String} {f : Issue → Issue} (ha : AInv l s e c)
    (hf : ∀ i ∈ c.s.issues, i.key = k → RAe s e i (f i)) : AInv l s e (c.modIssue k f) :=
  ha.ofRel (rel2_modIssue (RAe.refl s e) c k f hf) rfl rfl

theorem AInv.tweak {c c' : Ctx} (ha : AInv l s e c) (hr : Rel2 Tweak c.s.issues c'.s.issues) (hl : c'.l = c.l)
    (hout : c'.out.filter isRel = c.out.filter isRel) : AInv l s e c' :=
  ha.ofRel (hr.imp fun _ _ h => h.ra.rae) hl hout

/-- The issue of key `k` holds a park or a replacement. -/
def KP (c : Ctx) (k : String) : Prop := ∀ i ∈ c.s.issues, i.key = k → i.op.kind = OpPark ∨ i.op.kind = OpReplace

theorem KP.of_mem {c : Ctx} {is : Issue} (hinv : Inv c.s) (hmem : is ∈ c.s.issues) (hph : is.op.phase ≠ PhaseNone) :
    KP c is.key := fun i hi hk => by
  rw [State.issue?_unique hinv.1 (State.issue?_of_mem hinv.1 hmem) hi hk]
  exact (hinv.2 is hmem).kind_of_phase hph

theorem KP.of_rf {c c' : Ctx} {k : String} (h : rf c' = rf c) (hk : KP c k) : KP c' k := by
  unfold KP; rw [rf_issues h]; exact hk

theorem KP.modIssue {c : Ctx} {k k' : String} {f : Issue → Issue} (hk : KP c k)
    (hf : ∀ i, (f i).key = i.key ∧ (f i).op.kind = i.op.kind) : KP (c.modIssue k' f) k := by
  intro i' hi' hik
  rw [Ctx.modIssue_issues, List.mem_map] at hi'
  obtain ⟨i, hi, rfl⟩ := hi'
  have hkey : (if i.key == k' then f i else i).key = i.key := by split <;> simp [hf]
  have hkind : (if i.key == k' then f i else i).op.kind = i.op.kind := by split <;> simp [hf]
  rw [hkind]; exact hk i hi (hkey ▸ hik)

theorem KP.modOp {c : Ctx} {k k' : String} {f : Op → Op} (hk : KP c k) (hf : ∀ o, (f o).kind = o.kind) :
    KP (c.modOp k' f) k :=
  hk.modIssue fun i => ⟨rfl, hf i.op⟩

theorem KP.tweak {c c' : Ctx} {k : String} (hk : KP c k) (hr : Rel2 Tweak c.s.issues c'.s.issues) : KP c' k := by
  intro i' hi' hik
  obtain ⟨i, hi, h1, -, -, h4, -⟩ := hr.mem_right hi'
  rw [h4]; exact hk i hi (h1 ▸ hik)

theorem AInv.modIssueKP {c : Ctx} {k : String} {f : Issue → Issue} (ha : AInv l s e c) (hkp : KP c k)
    (hf : ∀ i, (f i).key = i.key ∧ (f i).op.kind = i.op.kind ∧ (f i).replaceAsked = i.replaceAsked) :
    AInv l s e (c.modIssue k f) :=
  ha.modIssue fun i hi hk => ⟨(hf i).1, fun _ => OpOK.of_kind ((hf i).2.1 ▸ hkp i hi hk),
    fun hp => .inl ((hf i).2.1 ▸ hp), fun hr => (hf i).2.1 ▸ hr, fun hq => .inl ((hf i).2.2 ▸ hq)⟩

theorem AInv.modOpKP {c : Ctx} {k : String} {f : Op → Op} (ha : AInv l s e c) (hkp : KP c k)
    (hf : ∀ o, (f o).kind = o.kind) : AInv l s e (c.modOp k f) :=
  ha.modIssueKP hkp fun i => ⟨rfl, hf i.op, rfl⟩

theorem AInv.emitPhase {c : Ctx} {k : String} (ha : AInv l s e c)
    (hph : ∀ is, c.s.issue? k = some is → is.op.phase ≠ PhaseReleasing) : AInv l s e (c.emitPhase k) :=
  ha.tweak (c.emitPhase_tweak k) (c.emitPhase_l k) (Ctx.emitPhase_out_of hph)

theorem AInv.emitPhase_modOp {c : Ctx} {k : String} {f : Op → Op} (ha : AInv l s e (c.modOp k f))
    (hP : ∀ o, (f o).phase ≠ PhaseReleasing) : AInv l s e ((c.modOp k f).emitPhase k) :=
  ha.emitPhase fun is' h' => by
    rw [Ctx.modOp_issue?, Option.map_eq_some_iff] at h'
    obtain ⟨is, -, rfl⟩ := h'
    exact hP is.op

theorem AFin.emitPhase {c : Ctx} {k : String} (ha : AFin l s e c) : AFin l s e (c.emitPhase k) where
  lim := (c.emitPhase_l k).trans ha.lim
  inv := Inv.of_rel2 (fun _ _ h => h.1) (fun _ _ h => h.ra.2.1) (c.emitPhase_tweak k) ha.inv
  j := J.emitPhase ha.inv ha.j
  pa := PA.of_rel2 ((c.emitPhase_tweak k).imp fun _ _ h => h.ra.rae) ha.pa

theorem AInv.failedTry {c : Ctx} {k : String} (ha : AInv l s e c) : AInv l s e (c.failedTry k) :=
  ha.tweak (rel2_tweak_modOp c k _ fun _ => ⟨rfl, rfl, rfl⟩) rfl rfl

theorem KP.failedTry {c : Ctx} {k k' : String} (hk : KP c k) : KP (c.failedTry k') k := hk.modOp fun _ => rfl

theorem AInv.endParkEarly {c : Ctx} {k : String} (ha : AInv l s e c) : AInv l s e (c.endParkEarly k) := by
  unfold Ctx.endParkEarly
  split
  · exact ha
  · rename_i is hfind
    dsimp only
    have hmem := (State.issue?_mem hfind)
    split
    · rename_i hfr
      have hkp : KP c k := hmem.2 ▸ fun i hi hk => by
        rw [State.issue?_unique ha.inv.1 (State.issue?_of_mem ha.inv.1 hmem.1) hi hk]
        exact (ha.inv.2 is hmem.1).kind_of_frozen hfr
      exact AInv.emitPhase_modOp (AInv.modOpKP ha hkp fun _ => by rfl) fun _ => by simp
    · have hc : ∀ {c : Ctx}, AInv l s e c → AInv l s e (c.modOp k fun _ => {}) := fun ha =>
        ha.modIssue fun i _ _ => ⟨rfl, fun _ => OpOK.empty, fun hp => by simp at hp, fun hr => by simp at hr,
          fun hq => .inl hq⟩
      split
      · exact hc (ha.of_rf (rf_emit_ c _ (by simp)))
      · exact hc ha

theorem AInv.issueOrNew {c : Ctx} {k : String} (ha : AInv l s e c) : AInv l s e (c.issueOrNew k) := by
  unfold Ctx.issueOrNew
  split
  · exact ha
  · rename_i hany
    have hput : putBy (·.key) ({ key := k } : Issue) c.s.issues =
        insertBy (fun a b => decide (a.key < b.key)) { key := k } c.s.issues := by
      unfold putBy; simp only [hany, Bool.false_eq_true, ↓reduceIte]
    have hnot : k ∉ c.s.issues.map (·.key) := by
      intro hk; apply hany; obtain ⟨i, hi, rfl⟩ := List.mem_map.1 hk; exact List.any_eq_true.2 ⟨i, hi, by simp⟩
    refine ⟨ha.lim, ⟨?_, ?_⟩, ha.nil, ?_⟩
    · simp only [Ctx.setS_s]; rw [hput]; exact nodup_insertBy hnot ha.inv.1
    · intro i hi
      simp only [Ctx.setS_s] at hi; rw [hput, mem_insertBy] at hi
      rcases hi with rfl | hi
      · exact OpOK.empty
      · exact ha.inv.2 i hi
    · intro i hi
      simp only [Ctx.setS_s] at hi; rw [hput, mem_insertBy] at hi
      rcases hi with rfl | hi
      · exact ⟨fun hp => by simp at hp, fun hr => by simp at hr, fun hq => absurd rfl hq⟩
      · exact ha.pa i hi

theorem RAe.op_eq {i i' : Issue} (h1 : i'.key = i.key) (h2 : i'.op = i.op) (h3 : i'.replaceAsked = i.replaceAsked) :
    RAe s e i i' :=
  ⟨h1, fun h => h2 ▸ h, fun hp => .inl (h2 ▸ hp), fun hr => h2 ▸ hr, fun hq => .inl (h3 ▸ hq)⟩

theorem RAe.op_same {i i' : Issue} (h1 : i'.key = i.key) (hk : i'.op.kind = i.op.kind) (hp : i'.op.phase = i.op.phase)
    (hf : i'.op.frozen = i.op.frozen) (h3 : i'.replaceAsked = i.replaceAsked) : RAe s e i i' :=
  ⟨h1, OpOK.congr hk hp hf, fun h => .inl (hk ▸ h), fun h => hk ▸ h, fun hq => .inl (h3 ▸ hq)⟩

theorem RAe.park {i i' : Issue} (h1 : i'.key = i.key) (hk : i'.op.kind = OpPark) (hc : parkCause s e i')
    (h3 : i'.replaceAsked = i.replaceAsked) : RAe s e i i' :=
  ⟨h1, fun _ => OpOK.of_kind (.inl hk), fun _ => .inr hc, fun h => by rw [hk] at h; simp at h,
    fun hq => .inl (h3 ▸ hq)⟩

theorem RAe.clear {i i' : Issue} (h1 : i'.key = i.key) (hop : i'.op = {}) (h3 : i'.replaceAsked = i.replaceAsked) :
    RAe s e i i' :=
  ⟨h1, fun _ => hop ▸ OpOK.empty, fun hp => by rw [hop] at hp; simp at hp, fun hr => by rw [hop] at hr; simp at hr,
    fun hq => .inl (h3 ▸ hq)⟩

theorem OpOK.unfreeze {o : Op} (h : OpOK o) : OpOK { o with frozen := false, effect := 0 } := by
  rcases h with h | h | h
  · exact .inl h
  · exact .inr (.inl h)
  · exact .inr (.inr ⟨h.1, rfl⟩)

theorem AFin.tweak {c c' : Ctx} (ha : AFin l s e c) (hr : Rel2 Tweak c.s.issues c'.s.issues) (hl : c'.l = c.l)
    (hout : c'.out.filter isRel = c.out.filter isRel) : AFin l s e c' where
  lim := hl.trans ha.lim
  inv := Inv.of_rel2 (fun _ _ h => h.1) (fun _ _ h => h.ra.2.1) hr ha.inv
  j := J.of_rel2 (fun _ _ h hp => h.rel hp) hr hout ha.j
  pa := PA.of_rel2 (hr.imp fun _ _ h => h.ra.rae) ha.pa

theorem rel2_emit {R : Issue → Issue → Prop} {a : List Issue} {d : Ctx} {e : Effect} (h : Rel2 R a d.s.issues) :
    Rel2 R a (d.emit_ e).s.issues := h

/-- `tellSave` and `tellUnsaved` mark the operation told and emit a tell. -/
theorem Ctx.tellSave_tweak (c : Ctx) (k w : String) : Rel2 Tweak c.s.issues (c.tellSave k w).s.issues ∧
    (c.tellSave k w).l = c.l ∧ (c.tellSave k w).out.filter isRel = c.out.filter isRel := by
  unfold Ctx.tellSave
  split
  · exact ⟨Rel2.refl Tweak.refl _, rfl, rfl⟩
  · split
    · exact ⟨Rel2.refl Tweak.refl _, rfl, rfl⟩
    · dsimp only
      refine ⟨rel2_emit (rel2_tweak_modOp c k _ ?_), rfl, ?_⟩
      · intro o; exact ⟨rfl, rfl, rfl⟩
      · simp [isRel, Ctx.modOp, Ctx.modIssue, Ctx.setS]

theorem Ctx.tellUnsaved_tweak (c : Ctx) (k w : String) : Rel2 Tweak c.s.issues (c.tellUnsaved k w).s.issues ∧
    (c.tellUnsaved k w).l = c.l ∧ (c.tellUnsaved k w).out.filter isRel = c.out.filter isRel := by
  unfold Ctx.tellUnsaved
  split
  · exact ⟨Rel2.refl Tweak.refl _, rfl, rfl⟩
  · split
    · exact ⟨Rel2.refl Tweak.refl _, rfl, rfl⟩
    · dsimp only
      refine ⟨rel2_emit (rel2_tweak_modOp c k _ ?_), rfl, ?_⟩
      · intro o; exact ⟨rfl, rfl, rfl⟩
      · simp [isRel, Ctx.modOp, Ctx.modIssue, Ctx.setS]

theorem AInv.tellSave {c : Ctx} {k w : String} (ha : AInv l s e c) : AInv l s e (c.tellSave k w) :=
  ha.tweak (c.tellSave_tweak k w).1 (c.tellSave_tweak k w).2.1 (c.tellSave_tweak k w).2.2
theorem AInv.tellUnsaved {c : Ctx} {k w : String} (ha : AInv l s e c) : AInv l s e (c.tellUnsaved k w) :=
  ha.tweak (c.tellUnsaved_tweak k w).1 (c.tellUnsaved_tweak k w).2.1 (c.tellUnsaved_tweak k w).2.2
theorem AFin.tellUnsaved {c : Ctx} {k w : String} (ha : AFin l s e c) : AFin l s e (c.tellUnsaved k w) :=
  ha.tweak (c.tellUnsaved_tweak k w).1 (c.tellUnsaved_tweak k w).2.1 (c.tellUnsaved_tweak k w).2.2
theorem KP.tellSave {c : Ctx} {k k' w : String} (hk : KP c k) : KP (c.tellSave k' w) k := hk.tweak (c.tellSave_tweak k' w).1
theorem KP.tellUnsaved {c : Ctx} {k k' w : String} (hk : KP c k) : KP (c.tellUnsaved k' w) k :=
  hk.tweak (c.tellUnsaved_tweak k' w).1

theorem AInv.issueFactsSet {c : Ctx} {ev : IssueFacts} (he : e.kind = EventIssueFacts) (hev : e.issueFacts = ev)
    (ha : AInv l s e c) : AInv l s e (c.issueFactsSet ev) := by
  have hpc : ev.status = Backlog → ∀ i : Issue, i.key = ev.issue → parkCause s e i := fun hb i hk =>
    .inr (.inl ⟨he, by rw [hev]; exact hk.symm, by rw [hev]; exact hb⟩)
  unfold Ctx.issueFactsSet
  dsimp only
  have h1 := (ha.issueOrNew (k := ev.issue)).modIssue (k := ev.issue)
    (f := fun is => { is with rank := ev.rank, owners := ev.owners, pod := ev.pod }) fun i _ _ => RAe.op_eq rfl rfl rfl
  split
  · exact h1
  · rename_i is hfind
    refine AInv.modIssue ?_ fun i _ _ => RAe.op_eq rfl rfl rfl
    split
    · rename_i hcond
      have hb : ev.status = Backlog := by
        simp only [Bool.and_eq_true, bne_iff_ne, beq_iff_eq] at hcond; exact hcond.2
      refine AInv.modIssue ?_ fun i _ _ => RAe.op_eq rfl rfl rfl
      split
      · exact h1.modIssue fun i _ hk => RAe.park rfl rfl (hpc hb _ hk) rfl
      · split
        · exact h1.modIssue fun i _ _ => RAe.op_same rfl rfl rfl rfl rfl
        · split
          · exact h1.modIssue fun i _ hk => RAe.park rfl rfl (hpc hb _ hk) rfl
          · split
            · split
              · exact (h1.of_rf (rf_emit_ _ _ (by simp))).modIssue fun i _ _ => RAe.op_same rfl rfl rfl rfl rfl
              · exact h1.modIssue fun i _ _ => RAe.op_same rfl rfl rfl rfl rfl
            · exact h1
    · split
      · exact h1.modIssue fun i _ _ => RAe.op_eq rfl rfl rfl
      · exact h1

theorem AInv.admitted {c : Ctx} (ev : Admitted) (ha : AInv l s e c) : AInv l s e (c.admitted ev) := by
  unfold Ctx.admitted
  split
  · exact ha.of_rf (rf_emit_ _ _ (by simp))
  · rename_i is hfind
    split
    · exact ha.of_rf (rf_emit_ _ _ (by simp))
    · obtain ⟨hmem, hkey⟩ := State.issue?_mem hfind
      dsimp only
      have h1 := ha.modIssue (k := is.key) (f := fun is => { is with admission := ev.admission })
        fun i _ _ => (Tweak.refl i).ra.rae
      split
      · exact h1
      · rename_i hpark
        simp only [bne_iff_ne, ne_eq, Decidable.not_not] at hpark
        have hkp : KP (c.modIssue is.key fun is => { is with admission := ev.admission }) is.key :=
          KP.modIssue (fun i hi hk => by
            rw [State.issue?_unique ha.inv.1 (State.issue?_of_mem ha.inv.1 hmem) hi hk]
            exact .inl hpark) fun _ => ⟨rfl, rfl⟩
        split
        · exact AInv.emitPhase_modOp (AInv.modOpKP h1 hkp fun _ => by rfl) fun _ => by simp
        · split
          · exact h1.endParkEarly
          · split
            · simp only [Ctx.cancel_eq]
              split
              · split
                · exact AInv.endParkEarly (AInv.modOpKP h1 hkp fun _ => by rfl)
                · exact AInv.modOpKP h1 hkp fun _ => by rfl
              · have h2 := h1.of_rf (Ctx.rf_cancelC _ is.op.effect)
                have hkp2 := hkp.of_rf (Ctx.rf_cancelC _ is.op.effect)
                split
                · exact AInv.endParkEarly (AInv.modOpKP h2 hkp2 fun _ => by rfl)
                · exact AInv.modOpKP h2 hkp2 fun _ => by rfl
            · split
              · exact AInv.modOpKP h1 hkp fun _ => by rfl
              · exact h1

theorem AInv.replacePod {c : Ctx} {ev : ReplacePod} (he : e.kind = EventReplacePod) (hev : e.replacePod = ev)
    (ha : AInv l s e c) : AInv l s e (c.replacePod ev) :=
  ha.modIssue fun i _ hk => ⟨rfl, id, .inl, id, fun _ => .inr ⟨he, by rw [hev]; exact hk.symm⟩⟩

theorem AInv.drift {c : Ctx} (ev : Drift) (ha : AInv l s e c) : AInv l s e (c.drift ev) := by
  refine ha.modIssue fun i _ _ => ?_
  try dsimp only
  split
  · exact RAe.refl s e i
  · exact ⟨rfl, id, .inl, id, .inl⟩

theorem AInv.setPod {c : Ctx} {k pod uid vol : String} (ha : AInv l s e c) : AInv l s e (c.setPod k pod uid vol) := by
  unfold Ctx.setPod
  split
  · exact ha
  · dsimp only
    split
    · exact AInv.modIssue ha fun i _ _ => ⟨rfl, id, .inl, id, .inl⟩
    · exact AInv.of_rf (rf_setS _ _ rfl) (AInv.modIssue ha fun i _ _ => ⟨rfl, id, .inl, id, .inl⟩)

theorem KP.setPod {c : Ctx} {k k' pod uid vol : String} (hk : KP c k) : KP (c.setPod k' pod uid vol) k := by
  unfold Ctx.setPod
  split
  · exact hk
  · dsimp only
    split
    · exact KP.modIssue hk fun _ => ⟨rfl, rfl⟩
    · exact KP.of_rf (rf_setS _ _ rfl) (KP.modIssue hk fun _ => ⟨rfl, rfl⟩)

theorem AInv.podSeen {c : Ctx} (ev : PodSeen) (ha : AInv l s e c) : AInv l s e (c.podSeen ev) :=
  ha.issueOrNew.setPod

theorem AInv.movedTo {c : Ctx} {k : String} {t : Target} (ha : AInv l s e c) : AInv l s e (c.movedTo k t) := by
  unfold Ctx.movedTo
  exact ha.setPod.modIssue fun i _ _ => ⟨rfl, OpOK.unfreeze, fun h => .inl h, id, .inl⟩

theorem KP.movedTo {c : Ctx} {k k' : String} {t : Target} (hk : KP c k) : KP (c.movedTo k' t) k := by
  unfold Ctx.movedTo
  exact hk.setPod.modOp fun _ => rfl

theorem State.opOf_spec {s : State} {eff : Core.EffectID} {ph : OpPhase} {is : Issue} (h : s.opOf eff ph = some is) :
    is ∈ s.issues ∧ is.op.phase = ph := by
  refine ⟨List.mem_of_find?_eq_some h, ?_⟩
  have := List.find?_some h
  simp only [Bool.and_eq_true, beq_iff_eq] at this
  exact this.2

theorem AFin.recapture {c : Ctx} {k : String} {t : Target} (ha : AInv l s e c) (hkp : KP c k) :
    AFin l s e (c.recapture k t) := by
  unfold Ctx.recapture
  dsimp only
  have h1 : AInv l s e (c.movedTo k t) := ha.movedTo
  have hkp1 : KP (c.movedTo k t) k := hkp.movedTo
  split
  · exact (AInv.modOpKP h1 hkp1 fun _ => by rfl).fin
  · split
    · exact (AInv.modOpKP h1.failedTry.tellSave hkp1.failedTry.tellSave fun _ => by rfl).fin
    · have h2 := (AInv.modOpKP h1 hkp1 (f := fun o => { o with target := t, phase := PhaseReleasing })
        fun _ => by rfl).fin
      split
      · exact h2.emitPhase.tellUnsaved
      · exact h2.emitPhase

theorem AFin.releaseKept {c : Ctx} (ev : ReleaseKept) (ha : AInv l s e c) : AFin l s e (c.releaseKept ev) := by
  unfold Ctx.releaseKept
  split
  · exact ha.fin
  · rename_i is hfind
    split
    · exact ha.fin
    · rename_i hkv
      have hkv' : keepsVolume is = true := by
        revert hkv; cases keepsVolume is <;> simp
      have hbs : beforeStopping is.op.phase = true := by
        simp only [keepsVolume, Bool.and_eq_true] at hkv'; exact hkv'.2
      have hph : is.op.phase ≠ PhaseNone := by
        intro h0; rw [h0] at hbs; simp [beforeStopping] at hbs
      have hkp := KP.of_mem ha.inv (State.issue?_mem hfind).1 hph
      dsimp only
      have h2 := (AInv.modOpKP ha hkp
        (f := fun o => { o with target := { volume := is.volume }, phase := PhaseReleasing }) fun _ => by rfl).fin
      exact h2.emitPhase.tellUnsaved

theorem AFin.frozen {c : Ctx} (ev : Frozen) (ha : AInv l s e c) : AFin l s e (c.frozen ev) := by
  unfold Ctx.frozen
  split
  · exact ha.fin
  · rename_i is hop
    obtain ⟨hmem, hph⟩ := State.opOf_spec hop
    have hkp := KP.of_mem ha.inv hmem (by rw [hph]; decide)
    dsimp only
    have h1 := ha.modOpKP hkp (f := fun o => { o with effect := 0 }) fun _ => by rfl
    have hkp1 := hkp.modOp (k' := is.key) (f := fun o => { o with effect := 0 }) fun _ => by rfl
    split
    · split
      · exact h1.movedTo.endParkEarly.fin
      · exact (AInv.modOpKP h1 hkp1 fun _ => by rfl).endParkEarly.fin
    · split
      · exact AFin.recapture h1 hkp1
      · split
        · exact (AInv.emitPhase_modOp (AInv.modOpKP h1 hkp1 fun _ => by rfl) fun _ => by simp).fin
        · exact (AInv.failedTry (AInv.modOpKP h1 hkp1 fun _ => by rfl)).fin

theorem AFin.thawed {c : Ctx} (ev : Thawed) (ha : AInv l s e c) : AFin l s e (c.thawed ev) := by
  unfold Ctx.thawed
  split
  · exact ha.fin
  · rename_i is hop
    obtain ⟨hmem, hph⟩ := State.opOf_spec hop
    have hkp := KP.of_mem ha.inv hmem (by rw [hph]; decide)
    dsimp only
    have h1 := ha.modOpKP hkp (f := fun o => { o with frozen := false, effect := 0 }) fun _ => by rfl
    have hkp1 := hkp.modOp (k' := is.key) (f := fun o => { o with frozen := false, effect := 0 }) fun _ => by rfl
    split
    · split
      · exact h1.movedTo.endParkEarly.fin
      · exact h1.endParkEarly.fin
    · split
      · exact AFin.recapture h1 hkp1
      · exact (AInv.modOpKP h1 hkp1 fun _ => by rfl).fin

theorem AFin.thawTell {c : Ctx} {k w : String} (h : AInv l s e c) (hk : KP c k) (b1 b2 : Bool) :
    AFin l s e (if b2 = true then
        ((if b1 = true then c.tellUnsaved k w else c).modOp k fun o => { o with phase := PhaseThawing }).emitPhase k
      else if b1 = true then c.tellUnsaved k w else c) := by
  cases b1 <;> cases b2 <;> simp only [Bool.false_eq_true, ↓reduceIte]
  · exact h.fin
  · exact (AInv.emitPhase_modOp (AInv.modOpKP h hk fun _ => by rfl) fun _ => by simp).fin
  · exact h.tellUnsaved.fin
  · exact (AInv.emitPhase_modOp (AInv.modOpKP h.tellUnsaved hk.tellUnsaved fun _ => by rfl) fun _ => by simp).fin

theorem AFin.saved {c : Ctx} (ev : Saved) (ha : AInv l s e c) : AFin l s e (c.saved ev) := by
  unfold Ctx.saved
  split
  · exact ha.fin
  · rename_i is hop
    obtain ⟨hmem, hph⟩ := State.opOf_spec hop
    have hkp := KP.of_mem ha.inv hmem (by rw [hph]; decide)
    dsimp only
    have h1 := ha.modOpKP hkp (f := fun o => { o with effect := 0 }) fun _ => by rfl
    have hkp1 := hkp.modOp (k' := is.key) (f := fun o => { o with effect := 0 }) fun _ => by rfl
    split
    · split
      · exact h1.movedTo.endParkEarly.fin
      · exact h1.endParkEarly.fin
    · split
      · exact AFin.recapture h1 hkp1
      · split
        · have h2 := h1.modOpKP hkp1 (f := fun o => { o with
            manifest := sortBy copyLt ev.manifest, attempts := 0, cause := "",
            phase := if o.final then PhaseReleasing else PhaseStopping }) fun _ => by rfl
          split
          · exact h2.fin.emitPhase
          · exact h2.fin
        · have h2 := ((h1.modOpKP hkp1 (f := fun o => { o with cause := ev.cause }) fun _ => by rfl).failedTry
            (k := is.key)).tellSave (k := is.key) (w := ev.cause)
          have hkp2 := ((hkp1.modOp (k' := is.key) (f := fun o => { o with cause := ev.cause }) fun _ => by rfl).failedTry
            (k' := is.key)).tellSave (k' := is.key) (w := ev.cause)
          exact AFin.thawTell h2 hkp2 _ _

theorem AFin.released {c : Ctx} (ev : Released) (ha : AInv l s e c) : AFin l s e (c.released ev) := by
  unfold Ctx.released
  split
  · exact ha.fin
  · rename_i is hop
    obtain ⟨hmem, hph⟩ := State.opOf_spec hop
    have hkp := KP.of_mem ha.inv hmem (by rw [hph]; decide)
    dsimp only
    have h1 := ha.modOpKP hkp (f := fun o => { o with effect := 0 }) fun _ => by rfl
    have hkp1 := hkp.modOp (k' := is.key) (f := fun o => { o with effect := 0 }) fun _ => by rfl
    split
    · have h2 := h1.modIssueKP hkp1
        (f := fun i => { i with pod := "", podUID := "", volume := "", drift := [], op := { i.op with frozen := false } })
        fun _ => ⟨rfl, rfl, rfl⟩
      have hkp2 := hkp1.modIssue (k' := is.key)
        (f := fun i => { i with pod := "", podUID := "", volume := "", drift := [], op := { i.op with frozen := false } })
        fun _ => ⟨rfl, rfl⟩
      split
      · exact (AInv.emitPhase_modOp (AInv.modOpKP h2 hkp2 fun _ => by rfl) fun _ => by simp).fin
      · have hstep : ∀ {C : Ctx}, AInv l s e C → KP C is.key → ∀ (restore : Bool),
            AInv l s e (if restore = true then (C.modOp is.key fun o =>
                { o with back := false, phase := if restore = true then PhaseRestoring else PhaseReleased }).emitPhase
                is.key
              else C.modOp is.key fun o =>
                { o with back := false, phase := if restore = true then PhaseRestoring else PhaseReleased }) := by
          intro C hC hkC restore
          cases restore
          · simp only [Bool.false_eq_true, ↓reduceIte]
            exact AInv.modOpKP hC hkC fun _ => by rfl
          · simp only [↓reduceIte]
            exact AInv.emitPhase_modOp (AInv.modOpKP hC hkC fun _ => by rfl) fun _ => by simp
        refine AInv.fin (hstep ?_ ?_ _)
        · split
          · exact h2.of_rf (rf_emit_ _ _ (by simp))
          · exact h2
        · split
          · exact hkp2.of_rf (rf_emit_ _ _ (by simp))
          · exact hkp2
    · split
      · split
        · exact h1.movedTo.endParkEarly.fin
        · exact h1.endParkEarly.fin
      · split
        · exact AFin.recapture h1 hkp1
        · split
          · exact (AInv.emitPhase_modOp (AInv.modOpKP h1 hkp1 fun _ => by rfl) fun _ => by simp).fin
          · exact h1.failedTry.fin

theorem AInv.restored {c : Ctx} (ev : Restored) (ha : AInv l s e c) : AInv l s e (c.restored ev) := by
  unfold Ctx.restored
  split
  · exact ha
  · rename_i is hop
    obtain ⟨hmem, hph⟩ := State.opOf_spec hop
    have hkp := KP.of_mem ha.inv hmem (by rw [hph]; decide)
    dsimp only
    have h1 := ha.modOpKP hkp (f := fun o => { o with effect := 0 }) fun _ => by rfl
    have hkp1 := hkp.modOp (k' := is.key) (f := fun o => { o with effect := 0 }) fun _ => by rfl
    split
    · exact h1.failedTry
    · have h2 := (h1.setPod (k := is.key) (pod := ev.pod) (uid := ev.podUID) (vol := ev.volume)).modIssueKP
        (hkp1.setPod (k' := is.key) (pod := ev.pod) (uid := ev.podUID) (vol := ev.volume)) (k := is.key)
        (f := fun is => { is with drift := [] }) fun _ => ⟨rfl, rfl, rfl⟩
      have hkp2 := (hkp1.setPod (k' := is.key) (pod := ev.pod) (uid := ev.podUID) (vol := ev.volume)).modIssue
        (k' := is.key) (f := fun is => { is with drift := [] }) fun _ => ⟨rfl, rfl⟩
      exact AInv.emitPhase_modOp (AInv.modOpKP h2 hkp2 fun _ => by rfl) fun _ => by simp

theorem AInv.dropped {c : Ctx} (eff : Core.EffectID) (hs : c.s.issues = s.issues) (ha : AInv l s e c) :
    AInv l s e (c.dropped eff) := by
  unfold Ctx.dropped
  split
  · exact ha
  · rename_i is hop
    have hmem := (State.opOf_spec hop).1
    dsimp only
    split
    · rename_i hthen
      simp only [Bool.and_eq_true, beq_iff_eq] at hthen
      refine ha.modIssue fun i hi hk => ?_
      have hie : i = is := State.issue?_unique ha.inv.1 (State.issue?_of_mem ha.inv.1 hmem) hi hk
      subst hie
      refine RAe.park rfl rfl ?_ rfl
      simp only [parkCause]
      right; right
      rw [← State.issue?_congr hs, State.issue?_of_mem ha.inv.1 hi]
      simp [hthen.1]
    · have h2 := ha.modIssue (k := is.key) (f := fun is => { is with op := {} }) fun i _ _ => RAe.clear rfl rfl rfl
      split
      · exact h2.of_rf (rf_emit_ _ _ (by simp))
      · exact h2

theorem AFin.result {c : Ctx} (ev : Event) (hs : c.s.issues = s.issues) (ha : AInv l s e c) :
    AFin l s e (c.result ev) := by
  unfold Ctx.result
  dsimp only
  simp only [Ctx.takePending_eq]
  generalize hid : (if ev.kind == EventSpawned then ev.spawned.effect else _) = id
  have h1 := ha.of_rf (Ctx.rf_takePendingC c id)
  have hs1 : (c.takePendingC id).s.issues = s.issues := (rf_issues (Ctx.rf_takePendingC c id)).trans hs
  refine AFin.dite (fun _ => h1.fin) fun _ => ?_
  refine AFin.dite (fun _ => (h1.of_rf (Ctx.rf_spawned _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (h1.of_rf (Ctx.rf_startRefused _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (h1.of_rf (Ctx.rf_stopped _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => AFin.frozen _ h1) fun _ => ?_
  refine AFin.dite (fun _ => AFin.thawed _ h1) fun _ => ?_
  refine AFin.dite (fun _ => AFin.saved _ h1) fun _ => ?_
  refine AFin.dite (fun _ => AFin.released _ h1) fun _ => ?_
  refine AFin.dite (fun _ => (h1.restored _).fin) fun _ => ?_
  refine AFin.dite (fun _ => (h1.dropped _ hs1).fin) fun _ => ?_
  exact h1.fin

theorem AInv.issueFacts {c : Ctx} {ev : IssueFacts} (he : e.kind = EventIssueFacts) (hev : e.issueFacts = ev)
    (ha : AInv l s e c) : AInv l s e (c.issueFacts ev) := by
  unfold Ctx.issueFacts
  dsimp only
  have h1 := ha.issueFactsSet he hev
  split
  · exact h1.of_rf (Ctx.rf_mootWaits _ _ _)
  · split
    · exact h1.of_rf (Ctx.rf_reopenWaits _ _)
    · split
      · exact h1.of_rf (Ctx.rf_endWaitsAtClose _ _)
      · exact h1

theorem AFin.apply {c : Ctx} (hs : c.s.issues = s.issues) (ha : AInv l s e c) : AFin l s e (c.apply e) := by
  unfold Ctx.apply
  dsimp only
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_desired _ _)).fin) fun _ => ?_
  refine AFin.dite (fun hk => (ha.issueFacts (by simpa using hk) rfl).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.admitted _).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_pauseSet _ _)).fin) fun _ => ?_
  refine AFin.dite (fun hk => (ha.replacePod (by simpa using hk) rfl).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.drift _).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.podSeen _).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_need _ _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_need _ _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_retry _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_waitDeclared _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_waitEnded _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_workPoint _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_forget _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_stopAsked _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_ended _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (rf_foldl _ (fun c b => Ctx.rf_ended c b) _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_inventory _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_stale _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_registered _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_registerRefused _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_ready _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_begin _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => AFin.result e hs ha) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_replace _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_fail _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_progress _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => (ha.of_rf (Ctx.rf_work _ _ _)).fin) fun _ => ?_
  refine AFin.dite (fun _ => AFin.releaseKept _ ha) fun _ => ?_
  exact ha.fin

end Sessions
