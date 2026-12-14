import Cores.Sessions.Proofs.LineRule

/-!
# The line

`grant k` changes only agent `k`, which starts with no place in the line, and puts a hold of `k`; a
hold that keeps an agent other than `k` off its pod still does after it. `lineLt_lift` reads an order
against the started agent, whose place is `0`, as one against the agent it was while it waited.
-/

namespace Sessions

attribute [local simp] ProcDown ProcWaiting ProcLaunching ProcBooting ProcRegistered ProcReady ProcStopping ProcFailed

theorem Rel2.comp {α : Type} {R S T : α → α → Prop} (h : ∀ a b c, R a b → S b c → T a c) :
    ∀ {l₁ l₂ l₃ : List α}, Rel2 R l₁ l₂ → Rel2 S l₂ l₃ → Rel2 T l₁ l₃
  | _, _, _, .nil, .nil => .nil
  | _, _, _, .cons h₁ t₁, .cons h₂ t₂ => .cons (h _ _ _ h₁ h₂) (Rel2.comp h t₁ t₂)

/-- What `grant k` does to each agent. -/
def GR (k : String) (b b' : Agent) : Prop :=
  b'.key = b.key ∧ (b.key ≠ k → b' = b) ∧
    (b.key = k → AW b b' ∧ b'.recover = b.recover ∧ b'.owedSince = b.owedSince ∧ b'.proc = ProcLaunching ∧
      b'.line = 0)

theorem Ctx.grant_k (c : Ctx) (k : String) (hnd : (c.s.agents.map (·.key)).Nodup) :
    Rel2 (GR k) c.s.agents (c.grant k).s.agents ∧
      ((c.grant k).s.holds = c.s.holds ∨
        ∃ h : PodHold, h.agent = k ∧ (c.grant k).s.holds = putBy (·.pod) h c.s.holds) ∧
      (c.grant k).s.now = c.s.now := by
  unfold Ctx.grant
  split
  · rename_i hnone
    refine ⟨Rel2.imp_mem (R := fun b b' => b' = b) (fun b b' hb _ he => ?_)
      (Rel2.refl (R := fun b b' => b' = b) (fun _ => rfl) _), .inl rfl, rfl⟩
    rw [he]
    have hk : b.key ≠ k := by
      have := List.find?_eq_none.1 hnone b hb
      simpa using this
    exact ⟨rfl, fun _ => rfl, fun h => absurd h hk⟩
  · rename_i a0 hfind
    have hk0 := (State.agent?_mem hfind).2
    have huniq : ∀ b ∈ c.s.agents, b.key = k → b = a0 := fun b hb hk => State.agent?_unique hnd hfind hb hk
    extract_lets now a1
    split
    rename_i mode why _
    extract_lets a2 a3 a4 head a5 a6 iss c1
    have e1 : AW a0 a1 ∧ a1.recover = a0.recover ∧ a1.owedSince = a0.owedSince := by
      simp only [a1]
      split
      · split
        · exact ⟨⟨rfl, rfl, rfl, rfl⟩, rfl, rfl⟩
        · split <;> exact ⟨⟨rfl, rfl, rfl, rfl⟩, rfl, rfl⟩
      · exact ⟨⟨rfl, rfl, rfl, rfl⟩, rfl, rfl⟩
    have e2 : AW a1 a2 ∧ a2.recover = a1.recover ∧ a2.owedSince = a1.owedSince := by
      simp only [a2]; cases why <;> exact ⟨⟨rfl, rfl, rfl, rfl⟩, rfl, rfl⟩
    have e3 : AW a2 a3 ∧ a3.recover = a2.recover ∧ a3.owedSince = a2.owedSince := by
      simp only [a3]; split <;> exact ⟨⟨rfl, rfl, rfl, rfl⟩, rfl, rfl⟩
    have e6 : AW a4 a6 ∧ a6.recover = a4.recover ∧ a6.owedSince = a4.owedSince ∧ a6.proc = ProcLaunching ∧
        a6.line = 0 := by
      simp only [a6]; split <;> exact ⟨⟨rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl, rfl⟩
    have hw : AW a0 a6 := ⟨e6.1.key.trans (e3.1.key.trans (e2.1.key.trans e1.1.key)),
      e6.1.issue.trans (e3.1.issue.trans (e2.1.issue.trans e1.1.issue)),
      e6.1.wants.trans (e3.1.wants.trans (e2.1.wants.trans e1.1.wants)),
      e6.1.ts.trans (e3.1.ts.trans (e2.1.ts.trans e1.1.ts))⟩
    have h1 : Rel2 (GR k) c.s.agents c1.s.agents := by
      refine Rel2.map_self fun b hb => ?_
      split
      · rename_i hbk
        have hbk' : b.key = k := by simpa using hbk
        rw [huniq b hb hbk']
        exact ⟨hw.key, fun h => absurd hk0 h, fun _ => ⟨hw, e6.2.1.trans (e3.2.1.trans (e2.2.1.trans e1.2.1)),
          e6.2.2.1.trans (e3.2.2.trans (e2.2.2.trans e1.2.2)), e6.2.2.2.1, e6.2.2.2.2⟩⟩
      · rename_i hbk
        exact ⟨rfl, fun _ => rfl, fun h => absurd (by simp [h]) hbk⟩
    have hmod : ∀ (d : Ctx) (f : Agent → Agent), Rel2 (GR k) c.s.agents d.s.agents →
        (∀ x, AW x (f x) ∧ (f x).recover = x.recover ∧ (f x).owedSince = x.owedSince ∧ (f x).proc = x.proc ∧
          (f x).line = x.line) → Rel2 (GR k) c.s.agents (d.modAgent k f).s.agents := by
      intro d f hd hf
      refine Rel2.comp (S := fun b b' => b'.key = b.key ∧ (b.key ≠ k → b' = b) ∧ (b.key = k →
          AW b b' ∧ b'.recover = b.recover ∧ b'.owedSince = b.owedSince ∧ b'.proc = b.proc ∧ b'.line = b.line))
        (fun x y z hxy hyz => ?_) hd (Rel2.map_self fun b _ => ?_)
      · obtain ⟨k1, n1, s1⟩ := hxy
        obtain ⟨k2, n2, s2⟩ := hyz
        refine ⟨k2.trans k1, fun hne => (n2 (by rw [k1]; exact hne)).trans (n1 hne), fun hk => ?_⟩
        obtain ⟨w1, r1, o1, p1, l1⟩ := s1 hk
        obtain ⟨w2, r2, o2, p2, l2⟩ := s2 (by rw [k1]; exact hk)
        exact ⟨⟨w2.key.trans w1.key, w2.issue.trans w1.issue, w2.wants.trans w1.wants, w2.ts.trans w1.ts⟩,
          r2.trans r1, o2.trans o1, p2.trans p1, l2.trans l1⟩
      · split
        · rename_i hbk
          have hbk' : b.key = k := by simpa using hbk
          exact ⟨(hf b).1.key, fun h => absurd hbk' h, fun _ => hf b⟩
        · rename_i hbk
          exact ⟨rfl, fun _ => rfl, fun h => absurd (by simp [h]) hbk⟩
    simp only [Ctx.emit_eq]
    try dsimp only
    split
    · refine ⟨hmod _ _ h1 fun x => ?_, .inr ⟨_, hw.key.trans hk0, rfl⟩, rfl⟩
      exact ⟨⟨rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl, rfl⟩
    · refine ⟨hmod _ _ h1 fun x => ?_, .inl rfl, rfl⟩
      exact ⟨⟨rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl, rfl⟩

/-! ## A hold that keeps an agent off its pod -/

theorem find?_insertBy_any {α : Type} {lt : α → α → Bool} {q P : α → Bool} {x : α} (hx : q x = true → P x = true) :
    ∀ {l : List α}, (l.find? q).any P = true → ((insertBy lt x l).find? q).any P = true
  | [], h => by simp at h
  | y :: ys, h => by
    unfold insertBy
    split
    · rw [List.find?_cons] at h ⊢
      split
      · rename_i hy; rw [hy] at h; exact h
      · rename_i hy
        simp only [hy] at h
        exact find?_insertBy_any hx h
    · rw [List.find?_cons]
      split
      · rename_i hq; simpa using hx hq
      · exact h

theorem find?_putBy_any {xs : List PodHold} {h : PodHold} {p y : String} (hh : h.agent ≠ y)
    (hx : (xs.find? (·.pod == p)).any (·.agent != y) = true) :
    ((putBy (·.pod) h xs).find? (·.pod == p)).any (·.agent != y) = true := by
  unfold putBy
  split
  · rw [List.find?_map]
    have hq : ((fun x : PodHold => x.pod == p) ∘ fun z => if z.pod == h.pod then h else z) =
        fun x => x.pod == p := by
      funext z
      simp only [Function.comp]
      split
      · rename_i hz; rw [beq_iff_eq] at hz; rw [hz]
      · rfl
    rw [hq]
    cases hf : xs.find? (·.pod == p) with
    | none => rw [hf] at hx; simp at hx
    | some z =>
      rw [hf] at hx
      simp only [Option.map_some, Option.any_some] at hx ⊢
      split
      · simpa using hh
      · exact hx
  · exact find?_insertBy_any (fun _ => by simpa using hh) hx

/-! ## The order against a started agent -/

theorem lineLt_lift {st st' : State} {x b y : Agent} (h : st.lineLt x b = true) (hb : b.line = 0)
    (hx : 0 < x.line) (hr : st.rank b = st'.rank y) (hrec : b.recover = y.recover)
    (hs : st.hasStep b = st'.hasStep y) (hrx : st.rank x = st'.rank x) (hsx : st.hasStep x = st'.hasStep x) :
    st'.lineLt x y = true := by
  rw [lineLt_iff] at h ⊢
  unfold lexLt lineKey at *
  have hx' : 0 < x.line.toInt := Int64.lt_iff_toInt_lt.1 hx
  rw [hb] at h
  simp only [hr, hrec, hs, hrx, hsx] at h ⊢
  have h0 : (0 : Int64).toInt = 0 := rfl
  rw [h0] at h
  rcases h with h | ⟨e1, h | ⟨e2, h | ⟨e3, h | ⟨e4, -⟩⟩⟩⟩
  · exact .inl h
  · exact .inr ⟨e1, .inl h⟩
  · exact .inr ⟨e1, .inr ⟨e2, .inl h⟩⟩
  · omega
  · omega

theorem Inv.issueOf {st : State} (h : Inv st) (a : Agent) : OpOK (st.issueOf a).op := by
  unfold State.issueOf
  split
  · exact OpOK.empty
  · cases hf : st.issue? a.issue with
    | none => exact OpOK.empty
    | some i => exact h.2 i (State.issue?_mem hf).1

theorem split_at_key {L : List Agent} {pre rem : List String} {k : String} (hnd : (L.map (·.key)).Nodup)
    (h : L.map (·.key) = pre ++ k :: rem) {y : Agent} (hy : y ∈ L) (hyr : y.key ∈ rem) :
    ∃ L1 yk L3, L = L1 ++ yk :: L3 ∧ yk.key = k ∧ y ∈ L3 := by
  obtain ⟨L1, L2, hL, h1, h2⟩ := List.map_eq_append_iff.1 h
  obtain ⟨yk, L3, hL2, hk, h3⟩ := List.map_eq_cons_iff.1 h2
  refine ⟨L1, yk, L3, by rw [hL, hL2], hk, ?_⟩
  have hnd' : (pre ++ k :: rem).Nodup := h ▸ hnd
  obtain ⟨-, hnd2, hdis⟩ := List.nodup_append.1 hnd'
  rw [hL, hL2] at hy
  rcases List.mem_append.1 hy with hy | hy
  · exact absurd rfl (hdis y.key (h1 ▸ List.mem_map_of_mem hy) y.key (List.mem_cons_of_mem _ hyr))
  · rcases List.mem_cons.1 hy with rfl | hy
    · exact absurd (hk ▸ hyr) (List.nodup_cons.1 hnd2).1
    · exact hy

/-! ## The line's fold -/

/-- The line passed agent `y` over: a hold of another agent on its pod, or the start bucket. -/
def Skipped (l : Limits) (st : State) (hb : Bool) (y : Agent) : Prop :=
  (st.gated y = true ∧ (st.holds.find? (·.pod == (st.issueOf y).pod)).any (·.agent != y.key) = true) ∨
  (l.ratePerMinute > 0 ∧ st.exempt l y = false ∧ hb = true)

def lineList (cj : Ctx) : List Agent := sortBy cj.s.lineLt (cj.s.agents.filter (·.proc == ProcWaiting))

/-- What the line keeps while it grants the waiting agents `rem` not yet reached. -/
structure LV (l : Limits) (s : State) (c0 cj : Ctx) (cb : Ctx × Bool) (rem : List String) : Prop where
  jl : JL l s c0 cb.1
  pv : PV l s cb.1
  ls : LS l cb.1
  st : StEq cj.s cb.1.s
  wt : ∀ y ∈ cb.1.s.agents, y.proc = ProcWaiting → y ∈ cj.s.agents
  un : ∀ y ∈ cj.s.agents, y.key ∈ rem → y ∈ cb.1.s.agents
  nd : rem.Nodup
  ndj : (cj.s.agents.map (·.key)).Nodup
  suf : ∃ pre, (lineList cj).map (·.key) = pre ++ rem
  sk : ∀ y ∈ cb.1.s.agents, y.proc = ProcWaiting → y.key ∉ rem → Skipped l cb.1.s cb.2 y

theorem StEq.trans {a b c : State} (h₁ : StEq a b) (h₂ : StEq b c) : StEq a c :=
  ⟨h₂.issues.trans h₁.issues, h₂.paused.trans h₁.paused, h₂.now.trans h₁.now⟩

/-- A grant keeps every hold that keeps an agent other than the granted one off its pod. -/
theorem gate_keep {st st' : State} {k : String} {y : Agent} (hyk : y.key ≠ k) (hst : StEq st st')
    (hH : st'.holds = st.holds ∨ ∃ h : PodHold, h.agent = k ∧ st'.holds = putBy (·.pod) h st.holds)
    (hg : st.gated y = true ∧ (st.holds.find? (·.pod == (st.issueOf y).pod)).any (·.agent != y.key) = true) :
    st'.gated y = true ∧ (st'.holds.find? (·.pod == (st'.issueOf y).pod)).any (·.agent != y.key) = true := by
  refine ⟨(hst.same y).gated ▸ hg.1, ?_⟩
  rw [hst.issueOf]
  rcases hH with hH | ⟨h, hha, hH⟩
  · rw [hH]; exact hg.2
  · rw [hH]; exact find?_putBy_any (by rw [hha]; exact fun he => hyk he.symm) hg.2

section line
variable {l : Limits} {s : State} {c0 : Ctx}

theorem LV.skip {cj d : Ctx} {hb hb' : Bool} {k : String} {rem : List String} (h : LV l s c0 cj (d, hb) (k :: rem))
    (hk : ∀ a ∈ d.s.agents, a.key = k → a.proc = ProcWaiting → Skipped l d.s hb' a)
    (hmono : hb = true → hb' = true) : LV l s c0 cj (d, hb') rem := by
  obtain ⟨hjl, hpv, hls, hst, hwt, hun, hnd, hndj, ⟨pre, hpre⟩, hsk⟩ := h
  refine ⟨hjl, hpv, hls, hst, hwt, fun y hy hk' => hun y hy (List.mem_cons_of_mem _ hk'),
    (List.nodup_cons.1 hnd).2, hndj, ⟨pre ++ [k], by rw [hpre]; simp⟩, fun y hy hw hr => ?_⟩
  by_cases hyk : y.key = k
  · exact hk y hy hyk hw
  · rcases hsk y hy hw (by simp [hyk, hr]) with hg | ⟨r1, r2, r3⟩
    · exact .inl hg
    · exact .inr ⟨r1, r2, hmono r3⟩

theorem LV.rate {cj d : Ctx} {rem : List String} (h : LV l s c0 cj (d, false) rem) (t : Core.Time) :
    LV l s c0 cj (d.setS { d.s with rateTAT := t }, false) rem := by
  have hf : FR d (d.setS { d.s with rateTAT := t }) := FR.setS (FR.refl d) _ rfl rfl rfl rfl rfl
  have hjp := JP.of_FR ⟨h.jl, h.pv⟩ hf (SInv.of_rf (c := d) rfl h.jl.si)
  have hst : StEq d.s (d.setS { d.s with rateTAT := t }).s := ⟨rfl, rfl, rfl⟩
  refine ⟨hjp.1, hjp.2, fun a ha => ?_, h.st.trans hst, h.wt, h.un, h.nd, h.ndj, h.suf, fun y hy hw hr => ?_⟩
  · obtain ⟨p1, p2, p3⟩ := h.ls a ha
    refine ⟨fun hi => ?_, fun hw => (hst.fix a).2 (p2 hw), fun hw => ?_⟩
    · obtain ⟨n1, n2⟩ := p1 hi
      exact ⟨fun hr => n1 ((hst.r1 a).1 hr), fun hr => n2 ((hst.r2 l a).1 hr)⟩
    · obtain ⟨w1, w2⟩ := p3 hw
      exact ⟨((hst.same a).wanted).trans w1, (hst.held a).trans w2⟩
  · rcases h.sk y hy hw hr with hg | hr'
    · exact .inl hg
    · exact .inr hr'

theorem LV.grant {cj d : Ctx} {hb : Bool} {k : String} {rem : List String} {a : Agent}
    (h : LV l s c0 cj (d, hb) (k :: rem)) (hfa : d.s.agent? k = some a)
    (hgc : l.ratePerMinute > 0 → d.s.exempt l a = false → hb = false) :
    LV l s c0 cj (d.grant k, hb) rem := by
  obtain ⟨hjl, hpv, hls, hstj, hwt, hun, hnd, hndj, ⟨pre, hpre⟩, hsk⟩ := h
  dsimp only at hjl hpv hls hstj hwt hun hsk
  have hndd := hjl.nd
  obtain ⟨hG, hH, hN⟩ := d.grant_k k hndd
  obtain ⟨hSR, hstart, -⟩ := d.grant_spec k hndd
  obtain ⟨ha, hak⟩ := State.agent?_mem hfa
  have hkL : k ∈ (lineList cj).map (·.key) := by rw [hpre]; simp
  obtain ⟨yk, hykL, hykk⟩ := List.mem_map.1 hkL
  obtain ⟨hykcj, hykw⟩ := List.mem_filter.1 (mem_sortBy.1 hykL)
  have hya : yk = a :=
    State.agent?_unique hndd hfa (hun yk hykcj (by rw [hykk]; exact List.mem_cons_self ..)) hykk
  have haw : a.proc = ProcWaiting := by rw [← hya]; simpa using hykw
  have hst' : StEq d.s (d.grant k).s := ⟨rf_issues (Ctx.rf_grant d k), hSR.paused, hN⟩
  have hsi' : SInv l c0 (d.grant k) := SInv.of_rf (Ctx.rf_grant d k) hjl.si
  have hnd' : (((d.grant k).s.agents).map (·.key)).Nodup := by
    rw [Rel2.map_eq (fun _ _ h => h.1) hG]; exact hndd
  have hhi' : HI (d.grant k).s := HI.of_HR hjl.hi (HR.grant d k hndd)
  obtain ⟨-, p2a, p3a⟩ := hls a ha
  obtain ⟨hwa, hha⟩ := p3a haw
  have hfxa : Fix d.s a := p2a (.inl haw)
  have hnk : ¬ started d k := fun hs => by
    rcases (hjl.st a ha (hak ▸ hs)).1 with h1 | h1 <;> rw [haw] at h1 <;> simp at h1
  have hsq : ∀ x ∈ sq (d.grant k), x ∈ sq d ∨ x.startSession.agent = k := by
    intro x hx
    obtain ⟨hx1, hx2⟩ := List.mem_filter.1 hx
    have hxk : x.kind = EffectStartSession := by simpa [isStart] using hx2
    rcases hstart x hx1 hxk with h1 | h1
    · exact .inl (List.mem_filter.2 ⟨h1, hx2⟩)
    · exact .inr h1.1
  have hstd : ∀ k', k' ≠ k → started (d.grant k) k' → started d k' := by
    intro k' hne ⟨x, hx, hxk⟩
    rcases hsq x hx with h1 | h1
    · exact ⟨x, h1, hxk⟩
    · exact absurd (hxk.symm.trans h1) hne
  have hph : a.issue ≠ "" → (d.s.issueOf a).op.phase ≠ PhaseStopping := by
    intro hai hp
    have hok := Inv.issueOf hjl.si.inv a
    have hkn : (d.s.issueOf a).op.kind ≠ OpNone := by
      intro hk; rw [hok.phase_of_none hk] at hp; exact absurd hp (by decide)
    have : d.s.held a = true := by
      unfold State.held
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq]
      exact ⟨⟨hai, hkn⟩, by rw [hp]; decide⟩
    rw [hha] at this; cases this
  have hnew : ∀ y', GR k a y' →
      Same d.s (d.grant k).s a y' ∧ y'.proc = ProcLaunching ∧ y'.line = 0 ∧ y'.recover = a.recover ∧
      y'.owedSince = a.owedSince ∧
      (y'.issue ≠ "" → ¬ R1c (d.grant k).s y' ∧ ¬ R2c l (d.grant k).s y' ∧ ¬ OSc (d.grant k).s y') ∧
      Fix (d.grant k).s y' := by
    intro y' hg
    obtain ⟨hw', hr', ho', hp', hl'⟩ := hg.2.2 hak
    have hio : (d.grant k).s.issueOf y' = d.s.issueOf a := by
      unfold State.issueOf State.issue?; rw [hst'.issues, hw'.issue]
    have hs : Same d.s (d.grant k).s a y' :=
      ⟨hw', by rw [hp', haw]; simp, hst'.paused, by rw [hio]; exact IRS.refl _⟩
    refine ⟨hs, hp', hl', hr', ho', fun hi => ⟨fun hr => ?_, fun hr => ?_, fun ho => ?_⟩, ?_⟩
    · have h1 := hr.2.1; rw [hs.wanted, hwa] at h1; cases h1
    · have h1 := hr.1; rw [hp'] at h1; simp at h1
    · have h1 := ho.2.1; rw [hio] at h1; exact hph (hw'.issue ▸ hi) h1
    · exact Fix.transfer hfxa (by rw [haw]; simp) hs.workWanted ho' hst'.now
  refine ⟨⟨hsi', hnd', hhi', ?_, ?_, ?_, ?_, ?_, ?_⟩, ?_, ?_, hstj.trans hst', ?_, ?_,
    (List.nodup_cons.1 hnd).2, hndj, ⟨pre ++ [k], by rw [hpre]; simp⟩, ?_⟩
  · intro i hi hp hb'
    rw [hst'.issues] at hi
    obtain ⟨y, hy, hyi, hys⟩ := mem_agentsOf.1 (hjl.j1 i hi hp hb')
    obtain ⟨y', hy', hgr⟩ := hG.mem_left hy
    have hyk : y.key ≠ k := fun he => by
      rw [State.agent?_unique hndd hfa hy he, haw] at hys; simp at hys
    rw [hgr.2.1 hyk] at hy'
    exact mem_agentsOf.2 ⟨y, hy', hyi, hys⟩
  · intro y' hy' hi ho
    obtain ⟨y, hy, hgr⟩ := hG.mem_right hy'
    by_cases hyk : y.key = k
    · rw [State.agent?_unique hndd hfa hy hyk] at hgr
      exact ((hnew y' hgr).2.2.2.2.2.1 hi).2.2 ho
    · have he := hgr.2.1 hyk
      subst he
      exact hjl.os y' hy hi ((hst'.os y').1 ho)
  · intro y' hy' hw
    obtain ⟨y, hy, hgr⟩ := hG.mem_right hy'
    by_cases hyk : y.key = k
    · rw [State.agent?_unique hndd hfa hy hyk] at hgr
      exact .inr (.inr (.inl (hnew y' hgr).2.1))
    · have he := hgr.2.1 hyk
      subst he
      rcases hjl.w0 y' hy hw with hp | hg
      · exact .inl hp
      · exact .inr ((hst'.gone y').2 hg)
  · intro y' hy' hs
    obtain ⟨y, hy, hgr⟩ := hG.mem_right hy'
    by_cases hyk : y.key = k
    · rw [State.agent?_unique hndd hfa hy hyk] at hgr
      obtain ⟨-, hp, hl, -⟩ := hnew y' hgr
      exact ⟨.inl hp, hl⟩
    · have he := hgr.2.1 hyk
      subst he
      exact hjl.st y' hy (hstd _ hyk hs)
  · intro _ y' hy' hi
    obtain ⟨y, hy, hgr⟩ := hG.mem_right hy'
    by_cases hyk : y.key = k
    · rw [State.agent?_unique hndd hfa hy hyk] at hgr
      obtain ⟨n1, n2, -⟩ := (hnew y' hgr).2.2.2.2.2.1 hi
      exact ⟨n1, n2⟩
    · have he := hgr.2.1 hyk
      subst he
      obtain ⟨n1, n2⟩ := (hls y' hy).1 hi
      exact ⟨fun hr => n1 ((hst'.r1 y').1 hr), fun hr => n2 ((hst'.r2 l y').1 hr)⟩
  · intro _ y' hy' hwa
    obtain ⟨y, hy, hgr⟩ := hG.mem_right hy'
    by_cases hyk : y.key = k
    · rw [State.agent?_unique hndd hfa hy hyk] at hgr
      exact (hnew y' hgr).2.2.2.2.2.2
    · have he := hgr.2.1 hyk
      subst he
      exact (hst'.fix y').2 ((hls y' hy).2.1 (hwa.imp_right (hstd _ hyk)))
  · intro x hx b'' hb'' hkb a'' ha'' hwa'' hw0 hla hlt
    obtain ⟨a0, ha0, hga⟩ := hG.mem_right ha''
    have ha0k : a0.key ≠ k := fun he => by
      rw [State.agent?_unique hndd hfa ha0 he] at hga
      rw [(hnew a'' hga).2.1] at hwa''; simp at hwa''
    have hea := hga.2.1 ha0k
    subst hea
    obtain ⟨b0, hb0, hgb⟩ := hG.mem_right hb''
    rcases hsq x hx with hxd | hxk
    · have hb0k : b0.key ≠ k := fun he => hnk ⟨x, hxd, ((hkb.symm.trans hgb.1).trans he)⟩
      have heb := hgb.2.1 hb0k
      subst heb
      have hlt' : d.s.lineLt a'' b'' = true := by
        rw [← (hst'.same a'').lineLt (hst'.same b'') rfl rfl rfl rfl]; exact hlt
      rcases hpv x hxd b'' hb0 hkb a'' ha0 hwa'' hw0 hla hlt' with hg | ⟨r1, r2, r3⟩
      · exact .inl (gate_keep ha0k hst' hH hg)
      · exact .inr ⟨r1, by rw [exempt_congr hst'.now rfl]; exact r2,
          by rw [exempt_congr hst'.now rfl]; exact r3⟩
    · have hb0k : b0.key = k := hgb.1.symm.trans (hkb.trans hxk)
      rw [State.agent?_unique hndd hfa hb0 hb0k] at hgb
      obtain ⟨hsb, -, hlb, hrb, hob, -⟩ := hnew b'' hgb
      have hcj : a'' ∈ cj.s.agents := hwt a'' ha0 hwa''
      have hL : a'' ∈ lineList cj := mem_sortBy.2 (List.mem_filter.2 ⟨hcj, by simp [hwa'']⟩)
      by_cases hr : a''.key ∈ rem
      · exfalso
        have hndL : ((lineList cj).map (·.key)).Nodup := nodup_sortBy (nodup_filter_map _ hndj)
        obtain ⟨L1, yk', L3, hL', hyk', hmem⟩ := split_at_key hndL hpre hL hr
        have hbefore := sortBy_lineLt_before cj.s _ hL' hmem
        have hyk'L : yk' ∈ lineList cj := by rw [hL']; exact List.mem_append_right _ (List.mem_cons_self ..)
        have hyk'cj : yk' ∈ cj.s.agents := (List.mem_filter.1 (mem_sortBy.1 hyk'L)).1
        have hyk'a : yk' = a :=
          State.agent?_unique hndd hfa (hun yk' hyk'cj (by rw [hyk']; exact List.mem_cons_self ..)) hyk'
        rw [hyk'a] at hbefore
        have hstc : StEq cj.s (d.grant k).s := hstj.trans hst'
        have := lineLt_lift (st := (d.grant k).s) (st' := cj.s) hlt hlb hla
          (hsb.rank.trans (hstj.same a).rank) hrb (hsb.hasStep.trans (hstj.same a).hasStep)
          (hstc.same a'').rank (hstc.same a'').hasStep
        rw [hbefore] at this; cases this
      · rcases hsk a'' ha0 hwa'' (by simp [ha0k, hr]) with hg | ⟨r1, r2, r3⟩
        · exact .inl (gate_keep ha0k hst' hH hg)
        · have hex : d.s.exempt l a = true := by
            cases he : d.s.exempt l a
            · rw [hgc r1 he] at r3; cases r3
            · rfl
          exact .inr ⟨r1, by rw [exempt_congr hst'.now rfl]; exact r2,
            by rw [exempt_congr hst'.now hob]; exact hex⟩
  · intro y' hy'
    obtain ⟨y, hy, hgr⟩ := hG.mem_right hy'
    by_cases hyk : y.key = k
    · rw [State.agent?_unique hndd hfa hy hyk] at hgr
      obtain ⟨-, hp, -, -, -, hpost, hfx⟩ := hnew y' hgr
      exact ⟨fun hi => ⟨(hpost hi).1, (hpost hi).2.1⟩, fun _ => hfx, fun hw => by rw [hp] at hw; simp at hw⟩
    · have he := hgr.2.1 hyk
      subst he
      obtain ⟨p1, p2, p3⟩ := hls y' hy
      refine ⟨fun hi => ?_, fun hw => (hst'.fix y').2 (p2 (hw.imp_right (hstd _ hyk))), fun hw => ?_⟩
      · obtain ⟨n1, n2⟩ := p1 hi
        exact ⟨fun hr => n1 ((hst'.r1 y').1 hr), fun hr => n2 ((hst'.r2 l y').1 hr)⟩
      · obtain ⟨w1, w2⟩ := p3 hw
        exact ⟨((hst'.same y').wanted).trans w1, (hst'.held y').trans w2⟩
  · intro y' hy' hw
    obtain ⟨y, hy, hgr⟩ := hG.mem_right hy'
    by_cases hyk : y.key = k
    · rw [State.agent?_unique hndd hfa hy hyk] at hgr
      rw [(hnew y' hgr).2.1] at hw; simp at hw
    · have he := hgr.2.1 hyk
      subst he
      exact hwt y' hy hw
  · intro y hy hr
    have hyd := hun y hy (List.mem_cons_of_mem _ hr)
    have hyk : y.key ≠ k := fun he => (List.nodup_cons.1 hnd).1 (he ▸ hr)
    obtain ⟨y', hy', hgr⟩ := hG.mem_left hyd
    rw [hgr.2.1 hyk] at hy'
    exact hy'
  · intro y' hy' hw hr
    obtain ⟨y, hy, hgr⟩ := hG.mem_right hy'
    by_cases hyk : y.key = k
    · rw [State.agent?_unique hndd hfa hy hyk] at hgr
      rw [(hnew y' hgr).2.1] at hw; simp at hw
    · have he := hgr.2.1 hyk
      subst he
      rcases hsk y' hy hw (by simp [hyk, hr]) with hg | ⟨r1, r2, r3⟩
      · exact .inl (gate_keep hyk hst' hH hg)
      · exact .inr ⟨r1, by rw [exempt_congr hst'.now rfl]; exact r2, r3⟩

end line

end Sessions
