import Cores.Sessions.Proofs.LineFrame

/-!
# The settle functions other than the agent rule and `grant` keep the frame

Under `JL`, `opStep` ends no park (each stopping operation that comes back has a stopping agent) and
stops only controllers, whose stops remove no hold; `openReplacements` opens replacements only where
no operation is; the wakes, the facts and the alarm change no agent field the line reads.
-/

namespace Sessions

attribute [local simp] ProcDown ProcWaiting ProcLaunching ProcBooting ProcRegistered ProcReady ProcStopping ProcFailed

theorem FR.emit_ {c d : Ctx} (h : FR c d) (e : Effect) (he : e.kind ≠ EffectStartSession) : FR c (d.emit_ e) :=
  ⟨h.l, h.now, h.paused, h.ag, h.is, h.holds, (sq_emit_ d e he).trans h.sq⟩

theorem FR.setS {c d : Ctx} (h : FR c d) (st : State) (h1 : st.agents = d.s.agents) (h2 : st.issues = d.s.issues)
    (h3 : st.holds = d.s.holds) (h4 : st.now = d.s.now) (h5 : st.paused = d.s.paused) : FR c (d.setS st) :=
  ⟨h.l, h4.trans h.now, h5.trans h.paused, h1 ▸ h.ag, h2 ▸ h.is, h3.trans h.holds, h.sq⟩

theorem FR.modIssue {c d : Ctx} (h : FR c d) (k : String) (f : Issue → Issue)
    (hf : ∀ i ∈ d.s.issues, i.key = k → IRS i (f i)) : FR c (d.modIssue k f) :=
  ⟨h.l, h.now, h.paused, h.ag, Rel2.trans (R := IRS) (fun _ _ _ h h' => IRS.trans h h') h.is
    (rel2_modIssue IRS.refl d k f hf), h.holds, h.sq⟩

theorem FR.modAgent {c d : Ctx} (h : FR c d) (k : String) (f : Agent → Agent)
    (hf : ∀ a ∈ d.s.agents, a.key = k → AT a (f a)) : FR c (d.modAgent k f) :=
  ⟨h.l, h.now, h.paused, Rel2.trans (R := AT) (fun _ _ _ h h' => AT.trans h h') h.ag
    (Rel2.map_self fun a ha => by
      split
      · rename_i hk; exact hf a ha (by simpa using hk)
      · exact AT.refl a), h.is, h.holds, h.sq⟩

/-- A change of an operation that keeps its kind, phase, `Back` and frozen pod. -/
theorem IRS.op {i : Issue} {o : Op} (hk : o.kind = i.op.kind) (hp : o.phase = i.op.phase) (hb : o.back = i.op.back)
    (hf : o.frozen = i.op.frozen) : IRS i { i with op := o } :=
  ⟨rfl, rfl, rfl, rfl, rfl, by simp only [hk], fun h => hk ▸ h, fun h => hp ▸ h, fun h => ⟨hp ▸ h, hb⟩,
    fun h => hp ▸ h, hf⟩

/-- A move of an operation to a phase that is neither stopping nor dropping. -/
theorem IRS.phase {i : Issue} {o : Op} (hk : o.kind = i.op.kind) (hf : o.frozen = i.op.frozen)
    (hn : i.op.kind ≠ OpNone) (hpd : o.phase ≠ PhaseDropping) (hps : o.phase ≠ PhaseStopping)
    (hbs : beforeStopping i.op.phase = true → beforeStopping o.phase = true) : IRS i { i with op := o } :=
  ⟨rfl, rfl, rfl, rfl, rfl, by simp only [hk], fun _ => hk ▸ hn, fun h => absurd h hpd, fun h => absurd h hps,
    hbs, hf⟩

theorem FR.modOp {c d : Ctx} (h : FR c d) {k : String} {is : Issue} (hnd : (d.s.issues.map (·.key)).Nodup)
    (hfind : d.s.issue? k = some is) (f : Op → Op) (hr : IRS is { is with op := f is.op }) : FR c (d.modOp k f) :=
  h.modIssue k _ fun _ hi hk => State.issue?_unique hnd hfind hi hk ▸ hr

theorem FR.emitPhase {c d : Ctx} (h : FR c d) (k : String) : FR c (d.emitPhase k) := by
  rw [Ctx.emitPhase_eq]
  split
  · exact h
  · split
    · exact h
    · rename_i e he
      exact (h.emit_ _ (phaseEffect_notStart he)).modIssue k _ fun i _ _ => IRS.op rfl rfl rfl rfl

theorem removeHold_none {c : Ctx} {k : String} (n : Int64) (h : ∀ x ∈ c.s.holds, x.agent ≠ k) :
    c.removeHold k n = c := by
  unfold Ctx.removeHold
  split
  · rfl
  · rename_i x hx
    have hm := List.mem_of_find?_eq_some hx
    have hk := List.find?_some hx
    simp only [Bool.and_eq_true, beq_iff_eq] at hk
    exact absurd hk.1 (h x hm)

/-- No hold names a controller. -/
theorem hold_not_ctl {st : State} (hhi : HI st) (hnd : (st.agents.map (·.key)).Nodup) {a : Agent}
    (ha : a ∈ st.agents) (hi : a.issue = "") : ∀ x ∈ st.holds, x.agent ≠ a.key := by
  intro x hx he
  obtain ⟨y, hy, hyk, hyi⟩ := hhi x.agent (List.mem_map_of_mem hx)
  have := State.agent?_unique hnd (State.agent?_of_mem hnd ha) hy (hyk.trans he)
  rw [this] at hyi
  exact hyi hi

theorem HI.of_FR {c d : Ctx} (hc : HI c.s) (h : FR c d) : HI d.s := fun k hk => by
  have hk' : k ∈ hag c.s := by unfold hag at hk ⊢; rw [h.holds] at hk; exact hk
  obtain ⟨y, hy, hyk, hyi⟩ := hc k hk'
  obtain ⟨y', hy', hr⟩ := h.ag.mem_left hy
  exact ⟨y', hy', hr.1.key.trans hyk, hr.1.issue ▸ hyi⟩

/-- The stop of a live controller. -/
theorem FR.stopCtl {c d : Ctx} (h : FR c d) (hhi : HI d.s) (hnd : (d.s.agents.map (·.key)).Nodup) (k w : String)
    (hctl : ∀ a ∈ d.s.agents, a.key = k → live a.proc = true ∧ a.issue = "") : FR c (d.stop k w) := by
  unfold Ctx.stop
  split
  · exact h
  · rename_i a0 hfind
    obtain ⟨ha0, hk0⟩ := State.agent?_mem hfind
    obtain ⟨-, hi0⟩ := hctl a0 ha0 hk0
    simp only [Ctx.emit_eq]
    rw [removeHold_none _ ?hh]
    · refine FR.emit_ (FR.modAgent (FR.emit_ h _ (by simp)) _ _ fun a ha hk => ?_) _ (by simp)
      have hk' : a.key = k := by simpa using hk
      exact ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, .inr ⟨(hctl a ha hk').1, rfl, .inl rfl⟩⟩
    · exact hold_not_ctl hhi hnd ha0 hi0

section ops
variable {l : Limits} {s : State} {c0 : Ctx}

theorem FR.opStep {d : Ctx} (hj : JL l s c0 d) (k : String) : FR d (d.opStep k) := by
  unfold Ctx.opStep
  split
  · exact FR.refl d
  · rename_i is hfind
    obtain ⟨his, hk⟩ := State.issue?_mem hfind
    have hok : OpOK is.op := hj.si.inv.2 is his
    have hnd := hj.si.inv.1
    have hkind : is.op.phase ≠ PhaseNone → is.op.kind ≠ OpNone := fun hp => by
      rcases hok.kind_of_phase hp with h | h <;> rw [h] <;> decide
    dsimp only
    split
    · rename_i hdr
      have hph : is.op.phase = PhaseDraining := by simpa using hdr
      split
      · refine ((FR.refl d).modOp hnd hfind _ ?_).emitPhase k
        exact IRS.phase rfl rfl (hkind (by rw [hph]; decide)) (by split <;> simp) (by split <;> simp)
          fun _ => by split <;> simp [beforeStopping]
      · exact FR.refl d
    · split
      · split
        · exact (FR.refl d).emitPhase k
        · exact FR.refl d
      · split
        · rename_i hst
          have hph : is.op.phase = PhaseStopping := by simpa using hst
          generalize (if is.op.kind == OpPark then "backlog" else "pod replacement") = why
          split
          · rename_i hback
            split
            · rename_i hno
              have := hj.j1 is his hph (by simpa using hback)
              rw [hk] at this
              simp [this] at hno
            · exact FR.refl d
          · rename_i hback
            have hio : ∀ a : Agent, a.issue = k → a.issue ≠ "" → d.s.issueOf a = is := by
              intro a hai hne
              unfold State.issueOf
              rw [hai] at hne ⊢
              simp [hne, hfind]
            have hos : ∀ a ∈ d.s.agents, a.issue = k → live a.proc = true → a.issue = "" := by
              intro a ha hai hl
              by_cases hne : a.issue = ""
              · exact hne
              · exact absurd ⟨hl, by rw [hio a hai hne, hph], by rw [hio a hai hne]; simpa using hback⟩
                  (hj.os a ha hne)
            have hfold : ∀ (xs : List String) (e : Ctx), FR d e ∧ e.s.issues = d.s.issues →
                FR d (xs.foldl (fun c j =>
                  match c.s.agent? j with
                  | some a => if a.issue == k && live a.proc then c.stop j why else c
                  | none => c) e) ∧
                (xs.foldl (fun c j =>
                  match c.s.agent? j with
                  | some a => if a.issue == k && live a.proc then c.stop j why else c
                  | none => c) e).s.issues = d.s.issues := by
              intro xs
              induction xs with
              | nil => intro e he; exact he
              | cons j js ih =>
                intro e he
                apply ih
                dsimp only
                split
                · rename_i a hfa
                  split
                  · rename_i hc
                    simp only [Bool.and_eq_true, beq_iff_eq] at hc
                    refine ⟨he.1.stopCtl (hj.hi.of_FR he.1) (by rw [he.1.keys]; exact hj.nd) j why
                      fun b hb hbk => ?_, (rf_issues (Ctx.rf_stop _ _ _)).trans he.2⟩
                    have hb' : b = a := State.agent?_unique (by rw [he.1.keys]; exact hj.nd) hfa hb hbk
                    subst hb'
                    obtain ⟨b0, hb0, hr⟩ := he.1.ag.mem_right hb
                    have hl0 : live b0.proc = true := by
                      rcases hr.2 with ⟨hp, -, -⟩ | ⟨-, hp, -⟩
                      · rw [← hp]; exact hc.2
                      · rw [hp, live_stopping] at hc; exact absurd hc.2 (by simp)
                    exact ⟨hc.2, hr.1.issue.trans (hos b0 hb0 (hr.1.issue.symm.trans hc.1) hl0)⟩
                  · exact he
                · exact he
            obtain ⟨h1, h2⟩ := hfold (d.s.agents.map (·.key)) d ⟨FR.refl d, rfl⟩
            split
            · refine (h1.modOp (by rw [h2]; exact hnd) (by rw [State.issue?_congr h2]; exact hfind) _ ?_).emitPhase k
              exact IRS.phase rfl rfl (hkind (by rw [hph]; decide)) (by simp) (by simp)
                fun hb => by rw [hph] at hb; simp [beforeStopping] at hb
            · exact h1
        · split
          · rename_i hrel
            have hph : is.op.phase = PhaseReleased := by simpa using hrel
            split
            · refine ((FR.refl d).modOp hnd hfind _ ?_).emitPhase k
              exact IRS.phase rfl rfl (hkind (by rw [hph]; decide)) (by simp) (by simp)
                fun hb => by rw [hph] at hb; simp [beforeStopping] at hb
            · exact FR.refl d
          · exact FR.refl d

theorem FR.replaceGateC (e : Ctx) : FR e e.replaceGateC := by
  unfold Ctx.replaceGateC Ctx.replaceGate
  dsimp only
  repeat' split
  all_goals first | exact FR.refl e | exact FR.setS (FR.refl e) _ rfl rfl rfl rfl rfl

/-- A replacement opened where the issue has no operation. -/
theorem IRS.newRepl {i : Issue} (hn : i.op.kind = OpNone) (hok : OpOK i.op) (o : Op) (hk : o.kind = OpReplace)
    (hp : o.phase = PhaseDraining) (hf : o.frozen = false) (e : Int64) (r : String) :
    IRS i { i with epoch := e, replaceAsked := r, op := o } := by
  have hf0 : i.op.frozen = false := by
    rcases hok with h | h | h
    · rw [hn] at h; exact absurd h (by decide)
    · rw [hn] at h; exact absurd h (by decide)
    · exact h.2
  refine ⟨rfl, rfl, rfl, rfl, rfl, ?_, fun h => absurd hn h, fun h => ?_, fun h => ?_, fun _ => ?_, ?_⟩
  · simp [hk, hn]
  · rw [hp] at h; exact absurd h (by decide)
  · rw [hp] at h; exact absurd h (by decide)
  · simp [hp, beforeStopping]
  · simp [hf, hf0]

theorem FR.openReplacements {d : Ctx} (hinv : Inv d.s) : FR d d.openReplacements := by
  unfold Ctx.openReplacements
  refine (foldl_inv (P := fun e => FR d e ∧ Inv e.s) (fun e k he => ?_) _ d ⟨FR.refl d, hinv⟩).1
  try dsimp only
  split
  · exact he
  · rename_i is hfind
    split
    · exact he
    · rename_i hw
      have hn : is.op.kind = OpNone := by
        simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hw
        exact hw.1
      simp only [Ctx.replaceGate_eq]
      have hg := FR.replaceGateC e
      have hgi : e.replaceGateC.s.issues = e.s.issues := rf_issues (Ctx.rf_replaceGateC e)
      split
      · exact ⟨he.1.trans hg, by unfold Inv; rw [hgi]; exact he.2⟩
      · have hall : ∀ i ∈ e.replaceGateC.s.issues, i.key = k → i = is := fun i hi hk =>
          State.issue?_unique he.2.1 hfind (hgi ▸ hi) hk
        have hok : OpOK is.op := he.2.2 is (State.issue?_mem hfind).1
        refine ⟨(he.1.trans hg).modIssue k _ fun i hi hk => ?_, ?_⟩
        · rw [hall i hi hk]
          exact IRS.newRepl hn hok _ rfl rfl rfl _ _
        · have hinv' : Inv e.replaceGateC.s := by unfold Inv; rw [hgi]; exact he.2
          refine Inv.of_rel2 (R := fun i i' => i'.key = i.key ∧ (OpOK i.op → OpOK i'.op)) (fun _ _ h => h.1)
            (fun _ _ h => h.2) (rel2_modIssue (fun _ => ⟨rfl, id⟩) _ k _ fun i _ _ => ⟨rfl, fun _ => ?_⟩) hinv'
          exact OpOK.of_kind (.inr rfl)

theorem FR.wakeC (e : Ctx) (w : Wait) : FR e (e.wakeC w) := by
  rw [Ctx.wakeC_eq]
  split
  · have h0 : FR e (e.wakeFrom w) := by
      unfold Ctx.wakeFrom
      split
      · refine FR.setS (FR.refl e) _ ?_ ?_ ?_ ?_ ?_ <;> rfl
      · exact FR.refl e
    unfold Ctx.endWait Ctx.removeWait
    dsimp only
    split
    · refine FR.emit_ (FR.setS (FR.emit_ h0 _ ?_) _ ?_ ?_ ?_ ?_ ?_) _ ?_ <;> first | rfl | simp
    · refine FR.setS (FR.emit_ h0 _ ?_) _ ?_ ?_ ?_ ?_ ?_ <;> first | rfl | simp
  · exact FR.refl e

theorem FR.wakeDue (e : Ctx) : FR e e.wakeDue := by
  unfold Ctx.wakeDue
  refine foldl_inv (P := FR e) (fun d w h => ?_) _ e (FR.refl e)
  try dsimp only
  split
  · exact h.trans (FR.wakeC d w)
  · exact h

theorem FR.tellFacts (e : Ctx) : FR e e.tellFacts := by
  unfold Ctx.tellFacts
  refine foldl_inv (P := FR e) (fun d k h => ?_) _ e (FR.refl e)
  try dsimp only
  split
  · exact h
  · try dsimp only
    split
    · exact h
    · refine FR.emit_ (FR.modAgent h _ _ fun a _ _ => ?_) _ ?_
      · exact ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, .inl ⟨rfl, rfl, rfl⟩⟩
      · simp

theorem FR.updateAlarm (e : Ctx) : FR e e.updateAlarm := by
  have key : ∀ (p : Prop) [Decidable p] (x : Core.Time),
      FR e (if p then e else (e.setS { e.s with alarm := x }).emit_ { kind := EffectAlarm, «at» := x }) := by
    intro p _ x
    split
    · exact FR.refl e
    · refine FR.emit_ (FR.setS (FR.refl e) _ ?_ ?_ ?_ ?_ ?_) _ ?_ <;> first | rfl | simp
  unfold Ctx.updateAlarm
  exact key _ _

/-! ## `JL` and `PV` through these functions -/

theorem JP.of_FR {d e : Ctx} (h : JL l s c0 d ∧ PV l s d) (hf : FR d e) (hsi : SInv l c0 e) :
    JL l s c0 e ∧ PV l s e :=
  ⟨h.1.of_FR hf hsi, h.2.of_FR h.1 hf⟩

theorem JP.opStepFold (ks : List String) (d : Ctx) (h : JL l s c0 d ∧ PV l s d) :
    JL l s c0 (ks.foldl Ctx.opStep d) ∧ PV l s (ks.foldl Ctx.opStep d) :=
  foldl_inv (P := fun e => JL l s c0 e ∧ PV l s e)
    (fun _ k he => JP.of_FR he (FR.opStep he.1 k) (SInv.opStep k he.1.si)) ks d h

theorem JP.openReplacements {d : Ctx} (h : JL l s c0 d ∧ PV l s d) :
    JL l s c0 d.openReplacements ∧ PV l s d.openReplacements :=
  JP.of_FR h (FR.openReplacements h.1.si.inv) (SInv.openReplacements h.1.si)

theorem JP.wakeDue {d : Ctx} (h : JL l s c0 d ∧ PV l s d) : JL l s c0 d.wakeDue ∧ PV l s d.wakeDue :=
  JP.of_FR h (FR.wakeDue d) (SInv.of_rf (Ctx.rf_wakeDue d) h.1.si)

theorem JP.tellFacts {d : Ctx} (h : JL l s c0 d ∧ PV l s d) : JL l s c0 d.tellFacts ∧ PV l s d.tellFacts :=
  JP.of_FR h (FR.tellFacts d) (SInv.of_rf (Ctx.rf_tellFacts d) h.1.si)

theorem JP.updateAlarm {d : Ctx} (h : JL l s c0 d ∧ PV l s d) : JL l s c0 d.updateAlarm ∧ PV l s d.updateAlarm :=
  JP.of_FR h (FR.updateAlarm d) (SInv.of_rf (Ctx.rf_updateAlarm d) h.1.si)

end ops

end Sessions
