import Cores.Sessions.Proofs.Issues

/-!
# The settle loop keeps `SInv`

`SInv l c0 c`: the round's state `c` keeps the invariant, every `release_pod` emitted names a
releasing park or replacement, and each issue of `c` relates to its issue in `c0`, where the loop
started, by `RS l`.
-/

namespace Sessions

structure SInv (l : Limits) (c0 c : Ctx) : Prop where
  lim : c.l = l
  inv : Inv c.s
  j : J c
  rs : Rel2 (RS l) c0.s.issues c.s.issues

theorem SInv.of_rf {l : Limits} {c0 c c' : Ctx} (h : rf c' = rf c) (hs : SInv l c0 c) : SInv l c0 c' where
  lim := (rf_l h).trans hs.lim
  inv := by unfold Inv; rw [rf_issues h]; exact hs.inv
  j := J.of_rf h hs.j
  rs := by rw [rf_issues h]; exact hs.rs

theorem SInv.next {l : Limits} {c0 c c' : Ctx} (hs : SInv l c0 c) (hr : Rel2 (RS l) c.s.issues c'.s.issues)
    (hl : c'.l = c.l) (hj : J c') : SInv l c0 c' where
  lim := hl.trans hs.lim
  inv := Inv.of_RS hr hs.inv
  j := hj
  rs := Rel2.trans (R := RS l) (fun _ _ _ h₁ h₂ => RS.trans h₁ h₂) hs.rs hr

theorem foldl_inv {β : Type} {P : Ctx → Prop} {g : Ctx → β → Ctx} (h : ∀ c b, P c → P (g c b)) :
    ∀ (xs : List β) (c : Ctx), P c → P (xs.foldl g c)
  | [], _, hc => hc
  | x :: xs, c, hc => foldl_inv h xs (g c x) (h c x hc)

theorem SInv.modIssue {l : Limits} {c0 c : Ctx} {k : String} {f : Issue → Issue} (hs : SInv l c0 c)
    (h : ∀ i ∈ c.s.issues, i.key = k → RS l i (f i)) : SInv l c0 (c.modIssue k f) :=
  have hr := rel2_modIssue (RS.refl l) c k f h
  hs.next hr rfl (J.of_rel2 (fun _ _ h hp => h.rel hp) hr rfl hs.j)

theorem SInv.modOp {l : Limits} {c0 c : Ctx} {k : String} {is : Issue} {f : Op → Op} (hs : SInv l c0 c)
    (hfind : c.s.issue? k = some is) (hph : is.op.phase ≠ PhaseReleasing)
    (hkind : (f is.op).kind = is.op.kind ∨ (f is.op).kind = OpNone) (hok : OpOK is.op → OpOK (f is.op)) :
    SInv l c0 (c.modOp k f) := by
  refine hs.modIssue fun i hi hk => ?_
  rw [State.issue?_unique hs.inv.1 hfind hi hk]
  refine ⟨rfl, rfl, hok, ?_, ?_, id, fun h => absurd h hph⟩
  · intro h; rcases hkind with hk | hk
    · exact hk ▸ h
    · rw [hk] at h; exact absurd h (by decide)
  · intro h; rcases hkind with hk | hk
    · exact .inl (hk ▸ h)
    · rw [hk] at h; exact absurd h (by decide)

theorem SInv.emitPhase {l : Limits} {c0 c : Ctx} {k : String} (hs : SInv l c0 c) : SInv l c0 (c.emitPhase k) :=
  hs.next ((c.emitPhase_tweak k).imp fun _ _ h => h.rs l) (c.emitPhase_l k) (J.emitPhase hs.inv hs.j)

theorem SInv.endParkEarly {l : Limits} {c0 c : Ctx} {k : String} (hs : SInv l c0 c)
    (hph : ∀ is, c.s.issue? k = some is → is.op.phase ≠ PhaseReleasing) : SInv l c0 (c.endParkEarly k) := by
  unfold Ctx.endParkEarly
  split
  · exact hs
  · rename_i is hfind
    dsimp only
    split
    · rename_i hfr
      exact (hs.modOp hfind (hph is hfind) (.inl rfl)
        fun hok => OpOK.of_kind (hok.kind_of_frozen hfr)).emitPhase
    · split
      · exact SInv.modOp (SInv.of_rf (rf_emit_ c _ (by simp)) hs)
          (by rw [State.issue?_congr rfl]; exact hfind) (hph is hfind) (.inr rfl) fun _ => OpOK.empty
      · exact hs.modOp hfind (hph is hfind) (.inr rfl) fun _ => OpOK.empty

theorem SInv.opStep {l : Limits} {c0 c : Ctx} (k : String) (hs : SInv l c0 c) : SInv l c0 (c.opStep k) := by
  unfold Ctx.opStep
  split
  · exact hs
  · rename_i is hfind
    have hok := hs.inv.2 is (State.issue?_mem hfind).1
    dsimp only
    split
    · rename_i hd
      simp only [beq_iff_eq] at hd
      split
      · exact (hs.modOp hfind (by rw [hd]; decide) (.inl rfl)
          fun _ => OpOK.of_kind (hok.kind_of_phase (by rw [hd]; decide))).emitPhase
      · exact hs
    · split
      · split
        · exact hs.emitPhase
        · exact hs
      · split
        · rename_i hst
          simp only [beq_iff_eq] at hst
          generalize (if is.op.kind == OpPark then "backlog" else "pod replacement") = why
          split
          · split
            · exact hs.endParkEarly fun is' h => by
                rw [hfind] at h; cases h; rw [hst]; decide
            · exact hs
          · have hrf : ∀ (xs : List String) (c : Ctx), rf (xs.foldl (fun c j =>
                match c.s.agent? j with
                | some a => if a.issue == k && live a.proc then c.stop j why else c
                | none => c) c) = rf c := by
              apply rf_foldl
              intro c j
              try dsimp only
              split
              · split
                · exact Ctx.rf_stop ..
                · rfl
              · rfl
            have hs' := SInv.of_rf (hrf (c.s.agents.map (·.key)) c) hs
            have hfind' := (State.issue?_congr (rf_issues (hrf (c.s.agents.map (·.key)) c)) k).trans hfind
            split
            · exact (hs'.modOp hfind' (by rw [hst]; decide) (.inl rfl)
                fun _ => OpOK.of_kind (hok.kind_of_phase (by rw [hst]; decide))).emitPhase
            · exact hs'
        · split
          · rename_i hrel
            simp only [beq_iff_eq] at hrel
            split
            · exact (hs.modOp hfind (by rw [hrel]; decide) (.inl rfl)
                fun _ => OpOK.of_kind (hok.kind_of_phase (by rw [hrel]; decide))).emitPhase
            · exact hs
          · exact hs

theorem State.wantReplace_cause {l : Limits} {s : State} {is : Issue} (h : s.wantReplace l is = true) :
    is.replaceAsked ≠ "" ∨ is.drift.any (bd l) = true := by
  unfold State.wantReplace at h
  split at h
  · simp at h
  · split at h
    · rename_i ha
      left; simpa using ha
    · right
      simp only [List.any_eq_true, Bool.or_eq_true, Bool.and_eq_true] at h ⊢
      obtain ⟨x, hx, hb⟩ := h
      refine ⟨x, hx, ?_⟩
      simp only [bd, Bool.or_eq_true]
      rcases hb with hb | hb
      · exact .inl hb
      · exact .inr hb.2

theorem SInv.openReplacements {l : Limits} {c0 c : Ctx} (hs : SInv l c0 c) : SInv l c0 c.openReplacements := by
  unfold Ctx.openReplacements
  apply foldl_inv _ _ c hs
  intro c k hs
  try dsimp only
  split
  · exact hs
  · rename_i is hfind
    split
    · exact hs
    · rename_i hw
      simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not,
        Bool.not_eq_false] at hw
      obtain ⟨hnone, hwant⟩ := hw
      have hok := hs.inv.2 is (State.issue?_mem hfind).1
      have hph := hok.phase_of_none hnone
      rw [hs.lim] at hwant
      simp only [Ctx.replaceGate_eq]
      have hs' := SInv.of_rf (Ctx.rf_replaceGateC c) hs
      have hfind' := (State.issue?_congr (rf_issues (Ctx.rf_replaceGateC c)) k).trans hfind
      split
      · exact hs'
      · refine hs'.modIssue fun i hi hk => ?_
        rw [State.issue?_unique hs'.inv.1 hfind' hi hk]
        refine ⟨rfl, rfl, fun _ => OpOK.of_kind (.inr rfl), ?_, fun _ => ?_, ?_, ?_⟩
        · intro h; simp at h
        · exact .inr (State.wantReplace_cause hwant)
        · intro h; exact absurd rfl h
        · intro h; rw [hph] at h; exact absurd h (by decide)

theorem SInv.reconcile {l : Limits} {c0 c : Ctx} (hs : SInv l c0 c) : SInv l c0 c.reconcile := by
  unfold Ctx.reconcile
  dsimp only
  refine SInv.of_rf (Ctx.rf_wakeDue _) ?_
  refine SInv.of_rf (Ctx.rf_line _) ?_
  refine SInv.of_rf (rf_foldl _ (fun c k => by simp only [Ctx.rf_agentRule, Ctx.rf_markOwed]) _ _) ?_
  exact SInv.openReplacements (foldl_inv (fun c k hs => SInv.opStep k hs) _ c hs)

theorem SInv.settle {l : Limits} {c0 : Ctx} : ∀ (n : Nat) (c : Ctx), SInv l c0 c → SInv l c0 (Ctx.settle n c)
  | 0, _, hs => hs
  | n + 1, c, hs => by
    unfold Ctx.settle
    dsimp only
    split
    · exact hs.reconcile
    · exact SInv.settle n _ hs.reconcile

end Sessions
