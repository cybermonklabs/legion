import Cores.Sessions.Proofs.LineOps

/-!
# The agent rule, one agent at a time

`ARule` is what the rule of agent `k` makes of it, read in the state the rule starts from: it stays
(and then no rule stops it and, waiting, it is wanted and not held), a live agent stops by R1 or R2,
a waiting agent goes down unwanted or held, a down agent waits again wanted and not held, or a failed
one stays failed or goes down. `markOwed` before it changes only `owedSince`, to one it keeps.
-/

namespace Sessions

attribute [local simp] ProcDown ProcWaiting ProcLaunching ProcBooting ProcRegistered ProcReady ProcStopping ProcFailed

/-- How the rule moves the agent's process. -/
def ARc (lim : Limits) (st : State) (a a' : Agent) : Prop :=
  (a'.proc = a.proc ∧ a'.line = a.line ∧ a'.recover = a.recover ∧ a'.replace = a.replace ∧
      ¬ R1c st a ∧ ¬ R2c lim st a ∧ (a.proc = ProcWaiting → st.wanted a = true ∧ st.held a = false)) ∨
    (live a.proc = true ∧ a'.proc = ProcStopping ∧ a'.line = a.line ∧
      (a'.recover = a.recover ∨ a.proc = ProcReady) ∧ (R1c st a ∨ R2c lim st a)) ∨
    (a.proc = ProcWaiting ∧ a'.proc = ProcDown ∧ (st.wanted a = false ∨ st.held a = true)) ∨
    (a.proc = ProcDown ∧ a'.proc = ProcWaiting ∧ st.wanted a = true ∧ st.held a = false) ∨
    (a.proc = ProcFailed ∧ (a'.proc = ProcFailed ∨ a'.proc = ProcDown))

def ARule (lim : Limits) (st : State) (a a' : Agent) : Prop :=
  (AFix0 a a' ∧ a'.owedSince = a.owedSince) ∧ ARc lim st a a'

theorem AFix0.refl (a : Agent) : AFix0 a a := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem Ctx.stop_now (c : Ctx) (k w : String) : (c.stop k w).s.now = c.s.now := by
  unfold Ctx.stop
  split
  · rfl
  · simp only [Ctx.emit_eq]
    unfold Ctx.removeHold
    split <;> rfl

theorem Ctx.stop_holds (c : Ctx) (k w : String) (h : ∀ x ∈ c.s.holds, x.agent ≠ k) :
    (c.stop k w).s.holds = c.s.holds := by
  unfold Ctx.stop
  split
  · rfl
  · rename_i a0 hfind
    have hk0 := (State.agent?_mem hfind).2
    simp only [Ctx.emit_eq]
    rw [removeHold_none _ ?hh]
    · rfl
    · intro x hx; rw [hk0]; exact h x hx

theorem Ctx.stop_agent? (c : Ctx) (k w : String) (a : Agent) (hfa : c.s.agent? k = some a) (a' : Agent)
    (h : (c.stop k w).s.agent? k = some a') :
    AFix a a' ∧ a'.proc = ProcStopping ∧ a'.recover = a.recover := by
  unfold Ctx.stop at h
  rw [hfa] at h
  simp only [Ctx.emit_eq, Ctx.removeHold_agent?, Ctx.emit__agent?] at h
  rw [Ctx.modAgent_agent? _ _ _ (fun _ => by rfl)] at h
  simp only [Ctx.emit__agent?, hfa, Option.map_some, Option.some.injEq] at h
  subst h
  exact ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, rfl⟩

theorem Ctx.agentRule_spec (c : Ctx) (k : String) (a : Agent) (hfa : c.s.agent? k = some a) :
    (∀ a', (c.agentRule k).s.agent? k = some a' → ARule c.l c.s a a') ∧
      ((c.agentRule k).s.holds = c.s.holds ∨ ((R1c c.s a ∨ R2c c.l c.s a) ∧
        ((∀ x ∈ c.s.holds, x.agent ≠ k) → (c.agentRule k).s.holds = c.s.holds))) ∧
      (c.agentRule k).s.now = c.s.now := by
  have hmod : ∀ (f : Agent → Agent), (∀ a, (f a).key = a.key) → ∀ a', (c.modAgent k f).s.agent? k = some a' →
      a' = f a := by
    intro f hf a' h
    rw [Ctx.modAgent_agent? _ _ _ hf, hfa] at h
    simp only [Option.map_some, Option.some.injEq] at h
    exact h.symm
  have hsame : ∀ a', c.s.agent? k = some a' → a' = a := by
    intro a' h; rw [hfa] at h; cases h; rfl
  unfold Ctx.agentRule
  rw [hfa]
  dsimp only
  split
  · rename_i h0
    have hf : a.proc = ProcFailed := by simp only [Bool.and_eq_true, beq_iff_eq] at h0; exact h0.2
    have hfl : ∀ a', a'.proc = ProcFailed ∨ a'.proc = ProcDown → AFix0 a a' → a'.owedSince = a.owedSince →
        ARule c.l c.s a a' := fun a' hp h1 h2 => ⟨⟨h1, h2⟩, .inr (.inr (.inr (.inr ⟨hf, hp⟩)))⟩
    split
    · refine ⟨fun a' h => ?_, .inl rfl, rfl⟩
      rw [hmod _ (fun _ => by rfl) a' h]
      exact hfl _ (.inl hf) ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl
    · split
      · refine ⟨fun a' h => ?_, .inl rfl, rfl⟩
        rw [hmod _ (fun _ => by rfl) a' h]
        exact hfl _ (.inr rfl) ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl
      · refine ⟨fun a' h => ?_, .inl rfl, rfl⟩
        rw [hsame a' h]
        exact hfl _ (.inl hf) (AFix0.refl a) rfl
  · rename_i h0
    split
    · rename_i h1
      simp only [Bool.and_eq_true, Bool.not_eq_true'] at h1
      split
      · rename_i h2
        have hr1 : R1c c.s a := ⟨h1.1.1, h1.1.2, h1.2, h2⟩
        refine ⟨fun a' h => ?_, .inr ⟨.inl hr1, Ctx.stop_holds c k _⟩, Ctx.stop_now c k _⟩
        obtain ⟨hx, hp, hr⟩ := Ctx.stop_agent? c k _ a hfa a' h
        exact ⟨⟨hx.to0, hx.owed⟩, .inr (.inl ⟨h1.1.1, hp, hx.line, .inl hr, .inl hr1⟩)⟩
      · rename_i h2
        refine ⟨fun a' h => ?_, .inl rfl, rfl⟩
        rw [hsame a' h]
        refine ⟨⟨AFix0.refl a, rfl⟩, .inl ⟨rfl, rfl, rfl, rfl, fun hr => h2 hr.2.2.2, fun hr => ?_, fun hw => ?_⟩⟩
        · rw [hr.2.1] at h1; cases h1.1.2
        · have := h1.1.1; rw [hw] at this; simp [live, starting] at this
    · rename_i h1
      have nr1 : ¬ R1c c.s a := fun hr => h1 (by simp [hr.1, hr.2.1, hr.2.2.1])
      split
      · rename_i h2
        simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at h2
        split
        · rename_i h3
          have hr2 : R2c c.l c.s a := ⟨h2.1.1, h2.1.2, h2.2, by simpa using h3⟩
          refine ⟨fun a' h => ?_, .inr ⟨.inr hr2, fun hh => Ctx.stop_holds c k _ hh⟩, Ctx.stop_now c k _⟩
          rw [Ctx.modAgent_agent? _ _ _ (fun _ => by rfl)] at h
          cases hs : (c.stop k (c.s.replaceWhy c.l a)).s.agent? k with
          | none => rw [hs] at h; cases h
          | some a1 =>
            rw [hs] at h
            simp only [Option.map_some, Option.some.injEq] at h
            subst h
            obtain ⟨hx, hp, -⟩ := Ctx.stop_agent? c k _ a hfa a1 hs
            exact ⟨⟨⟨hx.key, hx.issue, hx.wants, hx.ts, hx.np, hx.plugin, hx.head, hx.work⟩, hx.owed⟩,
              .inr (.inl ⟨by rw [h2.1.1]; rfl, hp, hx.line, .inr h2.1.1, .inr hr2⟩)⟩
        · rename_i h3
          refine ⟨fun a' h => ?_, .inl rfl, rfl⟩
          rw [hsame a' h]
          refine ⟨⟨AFix0.refl a, rfl⟩, .inl ⟨rfl, rfl, rfl, rfl, nr1, fun hr => h3 (by simpa using hr.2.2.2), ?_⟩⟩
          intro hw; rw [h2.1.1] at hw; simp at hw
      · rename_i h2
        have nr2 : ¬ R2c c.l c.s a := fun hr => h2 (by simp [hr.1, hr.2.1, hr.2.2.1])
        split
        · rename_i h3
          simp only [Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true, Bool.not_eq_true'] at h3
          refine ⟨fun a' h => ?_, .inl rfl, rfl⟩
          rw [hmod _ (fun _ => by rfl) a' h]
          exact ⟨⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩, .inr (.inr (.inl ⟨h3.1, rfl, h3.2⟩))⟩
        · rename_i h3
          split
          · rename_i h4
            simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at h4
            refine ⟨fun a' h => ?_, .inl rfl, rfl⟩
            rw [Ctx.modAgent_agent? _ _ _ (fun _ => by rfl), Ctx.lastSeq_agent?, hfa] at h
            simp only [Option.map_some, Option.some.injEq] at h
            subst h
            exact ⟨⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩,
              .inr (.inr (.inr (.inl ⟨h4.1.1.1, rfl, h4.1.1.2, h4.1.2⟩)))⟩
          · rename_i h4
            split
            · rename_i h5
              have hf : a.proc = ProcFailed := by
                simp only [Bool.and_eq_true, beq_iff_eq] at h5; exact h5.1.2
              refine ⟨fun a' h => ?_, .inl rfl, rfl⟩
              rw [hmod _ (fun _ => by rfl) a' h]
              exact ⟨⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩, .inr (.inr (.inr (.inr ⟨hf, .inr rfl⟩)))⟩
            · refine ⟨fun a' h => ?_, .inl rfl, rfl⟩
              rw [hsame a' h]
              refine ⟨⟨AFix0.refl a, rfl⟩, .inl ⟨rfl, rfl, rfl, rfl, nr1, nr2, fun hw => ?_⟩⟩
              cases hwn : c.s.wanted a <;> cases hhd : c.s.held a <;> simp [hw, hwn, hhd] at h3 ⊢

theorem Ctx.agentRule_now (c : Ctx) (k : String) : (c.agentRule k).s.now = c.s.now := by
  cases hf : c.s.agent? k with
  | none => unfold Ctx.agentRule; rw [hf]
  | some a => exact (c.agentRule_spec k a hf).2.2

/-! ## States that read alike -/

structure StEq (st st' : State) : Prop where
  issues : st'.issues = st.issues
  paused : st'.paused = st.paused
  now : st'.now = st.now

section steq
variable {st st' : State} (h : StEq st st')
include h

theorem StEq.issueOf (a : Agent) : st'.issueOf a = st.issueOf a := by
  unfold State.issueOf State.issue?; rw [h.issues]

theorem StEq.same (a : Agent) : Same st st' a a :=
  ⟨(AFix0.refl a).w, rfl, h.paused, by rw [h.issueOf]; exact IRS.refl _⟩

theorem StEq.held (a : Agent) : st'.held a = st.held a := by
  unfold State.held; rw [h.issueOf]

theorem StEq.r1 (a : Agent) : R1c st' a ↔ R1c st a := by
  unfold Sessions.R1c; rw [(h.same a).wanted, h.issueOf]

theorem StEq.r2 (lim : Limits) (a : Agent) : R2c lim st' a ↔ R2c lim st a := by
  unfold Sessions.R2c
  rw [(h.same a).wanted, (h.same a).frozenAgent, (h.same a).replaceWhy rfl rfl (AFix0.refl a)]

theorem StEq.os (a : Agent) : OSc st' a ↔ OSc st a := by
  unfold Sessions.OSc; rw [h.issueOf]

theorem StEq.fix (a : Agent) : Fix st' a ↔ Fix st a := by
  unfold Sessions.Fix; rw [(h.same a).workWanted, h.now]

theorem StEq.gone (a : Agent) : Gone st' a ↔ Gone st a := by
  unfold Sessions.Gone; rw [(h.same a).wanted, h.held]

end steq

theorem ARule.congr {lim : Limits} {st st' : State} {a a' : Agent} (h : StEq st st') (hr : ARule lim st' a a') :
    ARule lim st a a' := by
  obtain ⟨hf, hc⟩ := hr
  have hw := (h.same a).wanted
  have hh := h.held a
  refine ⟨hf, ?_⟩
  rcases hc with ⟨p1, p2, p3, p4, n1, n2, w⟩ | ⟨l1, l2, l3, l4, r⟩ | ⟨w1, w2, w3⟩ | ⟨d1, d2, d3, d4⟩ | f
  · exact .inl ⟨p1, p2, p3, p4, fun hr => n1 ((h.r1 a).2 hr), fun hr => n2 ((h.r2 lim a).2 hr),
      fun hp => by rw [← hw, ← hh]; exact w hp⟩
  · exact .inr (.inl ⟨l1, l2, l3, l4, r.imp (h.r1 a).1 (h.r2 lim a).1⟩)
  · exact .inr (.inr (.inl ⟨w1, w2, by rw [← hw, ← hh]; exact w3⟩))
  · exact .inr (.inr (.inr (.inl ⟨d1, d2, by rw [← hw]; exact d3, by rw [← hh]; exact d4⟩)))
  · exact .inr (.inr (.inr (.inr f)))

/-- `owedSince` is read by neither `wanted`, `held` nor the agent rule. -/
theorem Same.owed (st : State) (a : Agent) (x : Core.Time) : Same st st a { a with owedSince := x } :=
  ⟨⟨rfl, rfl, rfl, rfl⟩, rfl, rfl, IRS.refl _⟩

theorem Ctx.markOwed_spec (c : Ctx) (k : String) (a : Agent) (hfa : c.s.agent? k = some a) :
    ∃ a1, (c.markOwed k).s.agent? k = some a1 ∧ a1 = { a with owedSince := a1.owedSince } ∧
      (Fix c.s a → a1.owedSince = a.owedSince) ∧ (a.proc ≠ ProcReady → Fix c.s a1) := by
  have hw : ∀ x : Core.Time, c.s.workWanted { a with owedSince := x } = c.s.workWanted a :=
    fun x => (Same.owed c.s a x).workWanted
  unfold Ctx.markOwed
  dsimp only
  rw [Ctx.modAgent_agent? _ _ _ (fun _ => by split <;> (try split) <;> rfl), hfa]
  refine ⟨_, rfl, ?_⟩
  dsimp only
  split
  · rename_i h1
    simp only [Bool.not_eq_true'] at h1
    refine ⟨rfl, fun hf => (hf.1 h1).symm, fun _ => ⟨fun _ => rfl, fun h2 => ?_⟩⟩
    rw [hw, h1] at h2; cases h2
  · rename_i h1
    simp only [Bool.not_eq_true', Bool.not_eq_false] at h1
    split
    · rename_i h2
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at h2
      refine ⟨rfl, fun hf => ?_, fun _ => ⟨fun h3 => ?_, fun _ _ h4 => h4⟩⟩
      · show c.s.now = a.owedSince
        rw [h2.2]; exact hf.2 h1 h2.1 h2.2
      · rw [hw, h1] at h3; cases h3
    · rename_i h2
      refine ⟨rfl, fun _ => rfl, fun hnr => ⟨fun h3 => ?_, fun _ _ h4 => ?_⟩⟩
      · rw [h1] at h3; cases h3
      · exfalso; apply h2; simp [hnr, h4]

/-! ## The agents' rules, one after another -/

theorem Rel2.imp_mem {α : Type} {R S : α → α → Prop} :
    ∀ {l l' : List α}, (∀ a b, a ∈ l → b ∈ l' → R a b → S a b) → Rel2 R l l' → Rel2 S l l'
  | _, _, _, .nil => .nil
  | _, _, h, .cons h₁ t => .cons (h _ _ (List.mem_cons_self ..) (List.mem_cons_self ..) h₁)
      (Rel2.imp_mem (fun a b ha hb hr => h a b (List.mem_cons_of_mem _ ha) (List.mem_cons_of_mem _ hb) hr) t)

/-- What the step `markOwed` then the rule makes of agent `k`, read in the state it starts from. -/
def KR (lim : Limits) (st : State) (a a' : Agent) : Prop :=
  ∃ a1 : Agent, a1 = { a with owedSince := a1.owedSince } ∧ (Fix st a → a1.owedSince = a.owedSince) ∧
    (a.proc ≠ ProcReady → Fix st a1) ∧ ARule lim st a1 a'

theorem Ctx.agentStep_rel (e : Ctx) (k : String) (hnd : (e.s.agents.map (·.key)).Nodup) :
    Rel2 (fun a a' => a'.key = a.key ∧ ((a.key ≠ k ∧ a' = a) ∨ (a.key = k ∧ KR e.l e.s a a')))
      e.s.agents ((e.markOwed k).agentRule k).s.agents := by
  have hoth := (e.markOwed_others k).trans ((e.markOwed k).agentRule_others k)
  have hnd2 : (((e.markOwed k).agentRule k).s.agents.map (·.key)).Nodup := by
    rw [Rel2.map_eq (fun _ _ h => h.1) hoth]; exact hnd
  refine Rel2.imp_mem (fun a a' ha ha' hr => ⟨hr.1, ?_⟩) hoth
  by_cases hk : a.key = k
  · refine .inr ⟨hk, ?_⟩
    have hfa : e.s.agent? k = some a := hk ▸ State.agent?_of_mem hnd ha
    obtain ⟨a1, h1, heq, hfx, hfr⟩ := e.markOwed_spec k a hfa
    have hfa' : ((e.markOwed k).agentRule k).s.agent? k = some a' := by
      have := State.agent?_of_mem hnd2 ha'
      rwa [hr.1, hk] at this
    exact ⟨a1, heq, hfx, hfr, ARule.congr ⟨rfl, rfl, rfl⟩ ((Ctx.agentRule_spec _ k a1 h1).1 a' hfa')⟩
  · exact .inl ⟨hk, hr.2 hk⟩

theorem AFix0.trans {a b c : Agent} (h₁ : AFix0 a b) (h₂ : AFix0 b c) : AFix0 a c :=
  ⟨h₂.key.trans h₁.key, h₂.issue.trans h₁.issue, h₂.wants.trans h₁.wants, h₂.ts.trans h₁.ts,
    h₂.np.trans h₁.np, h₂.plugin.trans h₁.plugin, h₂.head.trans h₁.head, h₂.work.trans h₁.work⟩

section steqA
variable {st st' : State} (h : StEq st st') {a a' : Agent} (hf : AFix0 a a')
include h hf

theorem StEq.issueOfA : st'.issueOf a' = st.issueOf a := by
  unfold State.issueOf State.issue?; rw [h.issues, hf.issue]

theorem StEq.sameA (hfl : (a'.proc == ProcFailed) = (a.proc == ProcFailed)) : Same st st' a a' :=
  ⟨hf.w, hfl, h.paused, by rw [h.issueOfA hf]; exact IRS.refl _⟩

theorem StEq.heldA : st'.held a' = st.held a := by
  unfold State.held; rw [h.issueOfA hf, hf.issue]

theorem StEq.r1A (hp : a'.proc = a.proc) : R1c st' a' ↔ R1c st a := by
  unfold Sessions.R1c
  rw [(h.sameA hf (by rw [hp])).wanted, h.issueOfA hf, hp, hf.work]

theorem StEq.r2A (hp : a'.proc = a.proc) (hr : a'.replace = a.replace) (lim : Limits) :
    R2c lim st' a' ↔ R2c lim st a := by
  have hs := h.sameA hf (by rw [hp])
  unfold Sessions.R2c
  rw [hs.wanted, hs.frozenAgent, hs.replaceWhy hp hr hf, hp]

theorem StEq.osA (hp : a'.proc = a.proc) : OSc st' a' ↔ OSc st a := by
  unfold Sessions.OSc; rw [h.issueOfA hf, hp]

end steqA

theorem Fix.transfer {st st' : State} {a a' : Agent} (hfx : Fix st a) (hnr : a.proc ≠ ProcReady)
    (hw : st'.workWanted a' = st.workWanted a) (ho : a'.owedSince = a.owedSince) (hn : st'.now = st.now) :
    Fix st' a' :=
  ⟨fun h1 => ho.trans (hfx.1 (hw ▸ h1)), fun h1 _ h3 => hn.trans (hfx.2 (hw ▸ h1) hnr (ho ▸ h3))⟩

theorem owedEq {a a1 : Agent} (h : a1 = { a with owedSince := a1.owedSince }) :
    AFix0 a a1 ∧ a1.proc = a.proc ∧ a1.line = a.line ∧ a1.recover = a.recover ∧ a1.replace = a.replace := by
  rw [h]; exact ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl, rfl⟩

theorem notLive {p : Proc} (h : p = ProcStopping ∨ p = ProcDown ∨ p = ProcWaiting ∨ p = ProcFailed) :
    live p = false ∧ p ≠ ProcReady := by
  rcases h with h | h | h | h <;> subst h <;> simp [live, starting]

section fold
variable {l : Limits} {s : State} {c0 : Ctx}

/-- After the rules of the agents whose keys are not in `rem`. -/
structure AF (l : Limits) (s : State) (c0 e : Ctx) (rem : List String) : Prop where
  jl : JL l s c0 e
  pv : PV l s e
  nd : rem.Nodup
  done : ∀ a ∈ e.s.agents, a.key ∉ rem →
    (a.issue ≠ "" → ¬ R1c e.s a ∧ ¬ R2c l e.s a) ∧
    (a.proc = ProcWaiting ∨ started e a.key → Fix e.s a) ∧
    (a.proc = ProcWaiting → e.s.wanted a = true ∧ e.s.held a = false)

theorem AF.step {e : Ctx} {k : String} {rem : List String} (h : AF l s c0 e (k :: rem)) :
    AF l s c0 ((e.markOwed k).agentRule k) rem := by
  have hnd := h.jl.nd
  have hl : e.l = l := h.jl.si.lim
  have hR := e.agentStep_rel k hnd
  have hst : StEq e.s ((e.markOwed k).agentRule k).s :=
    ⟨rf_issues ((Ctx.rf_agentRule _ k).trans (Ctx.rf_markOwed e k)),
      (SR.agentRule (SR.markOwed (SR.refl e) k) k).paused, Ctx.agentRule_now _ k⟩
  have hsq : sq ((e.markOwed k).agentRule k) = sq e := by simp only [Ctx.sq_agentRule, Ctx.sq_markOwed]
  have hsi : SInv l c0 ((e.markOwed k).agentRule k) :=
    SInv.of_rf ((Ctx.rf_agentRule _ k).trans (Ctx.rf_markOwed e k)) h.jl.si
  have hhi : HI ((e.markOwed k).agentRule k).s :=
    HI.of_HR h.jl.hi ((HR.of_eq (ahq_modAgent _ _ _ fun a => by
      (try dsimp only); split <;> (try split) <;> exact ⟨rfl, rfl⟩)).trans (HR.agentRule _ k))
  have hholds : sq e ≠ [] → ((e.markOwed k).agentRule k).s.holds = e.s.holds := by
    intro hne
    cases hfa : e.s.agent? k with
    | none =>
      have h1 : (e.markOwed k).s.agent? k = none := by
        unfold Ctx.markOwed
        rw [Ctx.modAgent_agent? _ _ _ (fun _ => by (try dsimp only); split <;> (try split) <;> rfl), hfa]; rfl
      unfold Ctx.agentRule; rw [h1]; rfl
    | some a =>
      obtain ⟨a1, h1, heq, -, -⟩ := e.markOwed_spec k a hfa
      obtain ⟨hf1, hp1, -, -, hr1⟩ := owedEq heq
      have ha := (State.agent?_mem hfa).1
      have hk := (State.agent?_mem hfa).2
      rcases (Ctx.agentRule_spec _ k a1 h1).2.1 with hh | ⟨hr, hh⟩
      · exact hh
      · by_cases hi : a.issue = ""
        · exact hh (by intro x hx; rw [← hk]; exact hold_not_ctl h.jl.hi hnd ha hi x hx)
        · exfalso
          obtain ⟨n1, n2⟩ := h.jl.rs hne a ha hi
          have hst1 : StEq e.s (e.markOwed k).s := ⟨rfl, rfl, rfl⟩
          rcases hr with hr | hr
          · exact n1 ((hst1.r1A hf1 hp1).1 hr)
          · rw [show (e.markOwed k).l = l from hl] at hr
            exact n2 ((hst1.r2A hf1 hp1 hr1 l).1 hr)
  have hnd2 : ((((e.markOwed k).agentRule k).s.agents).map (·.key)).Nodup := by
    rw [Rel2.map_eq (fun _ _ h => h.1) hR]; exact hnd
  have hstd : ∀ k', started ((e.markOwed k).agentRule k) k' ↔ started e k' := fun k' => by
    unfold Sessions.started; rw [hsq]
  have hK : ∀ a a', a.key = k → KR e.l e.s a a' →
      ∃ a1 : Agent, AFix0 a a' ∧ (Fix e.s a → a'.owedSince = a.owedSince) ∧
        (a.proc ≠ ProcReady → Fix e.s a1) ∧ a'.owedSince = a1.owedSince ∧ a1.proc = a.proc ∧
        e.s.workWanted a1 = e.s.workWanted a ∧ ARc l e.s a a' := by
    intro a a' _ ⟨a1, heq, hfx, hfr, hrule⟩
    obtain ⟨hf1, hp1, hl1, hrc1, hrp1⟩ := owedEq heq
    obtain ⟨⟨hf', ho'⟩, hc⟩ := hrule
    have hee : StEq e.s e.s := ⟨rfl, rfl, rfl⟩
    have hs1 := hee.sameA hf1 (by rw [hp1])
    have hw1 : e.s.wanted a1 = e.s.wanted a := hs1.wanted
    have hh1 : e.s.held a1 = e.s.held a := hee.heldA hf1
    have hr1 : R1c e.s a1 ↔ R1c e.s a := hee.r1A hf1 hp1
    have hr2 : R2c l e.s a1 ↔ R2c l e.s a := hee.r2A hf1 hp1 hrp1 l
    rw [hl] at hc
    refine ⟨a1, hf1.trans hf', fun hfa => ho'.trans (hfx hfa), hfr, ho', hp1, hs1.workWanted, ?_⟩
    rcases hc with ⟨p1, p2, p3, p4, n1, n2, w⟩ | ⟨l1, l2, l3, l4, r⟩ | ⟨w1, w2, w3⟩ | ⟨d1, d2, d3, d4⟩ | f
    · exact .inl ⟨p1.trans hp1, p2.trans hl1, p3.trans hrc1, p4.trans hrp1, fun hr => n1 (hr1.2 hr),
        fun hr => n2 (hr2.2 hr), fun hp => by rw [← hw1, ← hh1]; exact w (hp1.trans hp)⟩
    · exact .inr (.inl ⟨hp1 ▸ l1, l2, l3.trans hl1, by rw [← hrc1, ← hp1]; exact l4, r.imp hr1.1 hr2.1⟩)
    · exact .inr (.inr (.inl ⟨hp1 ▸ w1, w2, by rw [← hw1, ← hh1]; exact w3⟩))
    · exact .inr (.inr (.inr (.inl ⟨hp1 ▸ d1, d2, hw1 ▸ d3, hh1 ▸ d4⟩)))
    · exact .inr (.inr (.inr (.inr ⟨hp1 ▸ f.1, f.2⟩)))
  have hfl : ∀ {a a' : Agent}, ARc l e.s a a' → a.proc ≠ ProcFailed →
      (a'.proc == ProcFailed) = (a.proc == ProcFailed) := by
    intro a a' hc hnf
    have hnf' : (a.proc == ProcFailed) = false := by simpa using hnf
    rw [hnf']
    rcases hc with ⟨p1, -⟩ | ⟨-, p2, -⟩ | ⟨-, p2, -⟩ | ⟨-, p2, -⟩ | ⟨f1, -⟩
    · rw [p1, hnf']
    · rw [p2]; simp
    · rw [p2]; simp
    · rw [p2]; simp
    · exact absurd f1 hnf
  have hnl : ∀ {a a' : Agent}, ARc l e.s a a' → live a'.proc = true → a'.proc = a.proc ∧ ¬ R1c e.s a ∧
      ¬ R2c l e.s a ∧ a'.replace = a.replace := by
    intro a a' hc hlv
    rcases hc with ⟨p1, -, -, p4, n1, n2, -⟩ | ⟨-, p2, -⟩ | ⟨-, p2, -⟩ | ⟨-, p2, -⟩ | ⟨-, p2⟩
    · exact ⟨p1, n1, n2, p4⟩
    · rw [(notLive (.inl p2)).1] at hlv; cases hlv
    · rw [(notLive (.inr (.inl p2))).1] at hlv; cases hlv
    · rw [(notLive (.inr (.inr (.inl p2)))).1] at hlv; cases hlv
    · rcases p2 with p2 | p2
      · rw [(notLive (.inr (.inr (.inr p2)))).1] at hlv; cases hlv
      · rw [(notLive (.inr (.inl p2))).1] at hlv; cases hlv
  have hKpost : ∀ a a', a ∈ e.s.agents → a.key = k → KR e.l e.s a a' →
      (¬ R1c ((e.markOwed k).agentRule k).s a' ∧ ¬ R2c l ((e.markOwed k).agentRule k).s a') ∧
      (a'.proc = ProcWaiting ∨ started ((e.markOwed k).agentRule k) a'.key →
        Fix ((e.markOwed k).agentRule k).s a') ∧
      (a'.proc = ProcWaiting → ((e.markOwed k).agentRule k).s.wanted a' = true ∧
        ((e.markOwed k).agentRule k).s.held a' = false) := by
    intro a a' ha hk hkr
    obtain ⟨a1, hf, -, hfr, ho1, hp1, hww, hc⟩ := hK a a' hk hkr
    refine ⟨⟨fun hr => ?_, fun hr => ?_⟩, fun hwa => ?_, fun hwa => ?_⟩
    · obtain ⟨hp, n1, -, -⟩ := hnl hc hr.1
      exact n1 ((hst.r1A hf hp).1 hr)
    · have hlv : live a'.proc = true := by rw [hr.1]; simp [live, starting]
      obtain ⟨hp, -, n2, hrp⟩ := hnl hc hlv
      exact n2 ((hst.r2A hf hp hrp l).1 hr)
    · have hnr : a.proc ≠ ProcReady := by
        rcases hwa with hwa | hwa
        · rcases hc with ⟨p1, -⟩ | ⟨-, p2, -⟩ | ⟨-, p2, -⟩ | ⟨d1, -⟩ | ⟨-, p2⟩
          · rw [← p1, hwa]; simp
          · rw [p2] at hwa; simp at hwa
          · rw [p2] at hwa; simp at hwa
          · rw [d1]; simp
          · rcases p2 with p2 | p2 <;> rw [p2] at hwa <;> simp at hwa
        · have hs : started e a.key := by rw [← hf.key]; exact (hstd _).1 hwa
          rcases (h.jl.st a ha hs).1 with h1 | h1 <;> rw [h1] <;> simp
      have hnf : a.proc ≠ ProcFailed := by
        intro hf0
        rcases hwa with hwa | hwa
        · rcases hc with ⟨p1, -⟩ | ⟨l1, -⟩ | ⟨w1, -⟩ | ⟨d1, -⟩ | ⟨-, p2⟩
          · rw [p1, hf0] at hwa; simp at hwa
          · rw [hf0] at l1; simp [live, starting] at l1
          · rw [hf0] at w1; simp at w1
          · rw [hf0] at d1; simp at d1
          · rcases p2 with p2 | p2 <;> rw [p2] at hwa <;> simp at hwa
        · have hs : started e a.key := by rw [← hf.key]; exact (hstd _).1 hwa
          rcases (h.jl.st a ha hs).1 with h1 | h1 <;> rw [h1] at hf0 <;> simp at hf0
      exact Fix.transfer (hfr hnr) (by rw [hp1]; exact hnr)
        (((hst.sameA hf (hfl hc hnf)).workWanted).trans hww.symm) ho1 hst.now
    · rcases hc with ⟨p1, -, -, -, -, -, w⟩ | ⟨-, p2, -⟩ | ⟨-, p2, -⟩ | ⟨d1, d2, d3, d4⟩ | ⟨-, p2⟩
      · have hwa0 : a.proc = ProcWaiting := p1 ▸ hwa
        obtain ⟨w1, w2⟩ := w hwa0
        exact ⟨((hst.sameA hf (by rw [p1])).wanted).trans w1, (hst.heldA hf).trans w2⟩
      · rw [p2] at hwa; simp at hwa
      · rw [p2] at hwa; simp at hwa
      · have hfe : (a'.proc == ProcFailed) = (a.proc == ProcFailed) := by rw [d1, d2]; simp
        exact ⟨((hst.sameA hf hfe).wanted).trans d3, (hst.heldA hf).trans d4⟩
      · rcases p2 with p2 | p2 <;> rw [p2] at hwa <;> simp at hwa
  refine ⟨⟨hsi, hnd2, hhi, ?_, ?_, ?_, ?_, ?_, ?_⟩, ?_, (List.nodup_cons.1 h.nd).2, ?_⟩
  · intro i hi hp hb
    rw [hst.issues] at hi
    obtain ⟨y, hy, hyi, hys⟩ := mem_agentsOf.1 (h.jl.j1 i hi hp hb)
    obtain ⟨y', hy', -, hc⟩ := hR.mem_left hy
    rcases hc with ⟨-, rfl⟩ | ⟨hk, hkr⟩
    · exact mem_agentsOf.2 ⟨y', hy', hyi, hys⟩
    · obtain ⟨-, hf, -, -, -, -, -, hc⟩ := hK y y' hk hkr
      have hs : y.proc = ProcStopping := by simpa using hys
      refine mem_agentsOf.2 ⟨y', hy', hf.issue.trans hyi, ?_⟩
      rcases hc with ⟨p1, -⟩ | ⟨l1, -⟩ | ⟨w1, -⟩ | ⟨d1, -⟩ | ⟨f1, -⟩
      · simp [p1, hs]
      · rw [hs, live_stopping] at l1; cases l1
      · rw [hs] at w1; simp at w1
      · rw [hs] at d1; simp at d1
      · rw [hs] at f1; simp at f1
  · intro a' ha' hne hos
    obtain ⟨a, ha, -, hc⟩ := hR.mem_right ha'
    rcases hc with ⟨-, rfl⟩ | ⟨hk, hkr⟩
    · exact h.jl.os a' ha hne ((hst.os a').1 hos)
    · obtain ⟨-, hf, -, -, -, -, -, hc⟩ := hK a a' hk hkr
      obtain ⟨hp, -⟩ := hnl hc hos.1
      exact h.jl.os a ha (hf.issue ▸ hne) ((hst.osA hf hp).1 hos)
  · intro a' ha' hw
    obtain ⟨a, ha, hka, hc⟩ := hR.mem_right ha'
    rcases hc with ⟨-, rfl⟩ | ⟨hk, hkr⟩
    · rcases h.jl.w0 a' ha hw with hp | hg
      · exact .inl hp
      · exact .inr ((hst.gone a').2 hg)
    · obtain ⟨-, hf, -, -, -, -, -, hc⟩ := hK a a' hk hkr
      have hw' : W0 s a.key := hka ▸ hw
      have hwq : ∀ {p : Prop}, a.proc ≠ ProcFailed → (e.s.wanted a = false ∨ p) →
          ((e.markOwed k).agentRule k).s.wanted a' = false ∨ p := by
        intro p hnf hq
        rw [(hst.sameA hf (hfl hc hnf)).wanted]; exact hq
      rcases h.jl.w0 a ha hw' with hp | hg
      · rcases hc with ⟨p1, -⟩ | ⟨-, p2, -⟩ | ⟨-, w2, w3⟩ | ⟨d1, -⟩ | ⟨f1, -⟩
        · exact .inl (p1.trans hp)
        · exact .inr (.inr (.inr p2))
        · have hnf : a.proc ≠ ProcFailed := by rw [hp]; simp
          refine .inr (.inl ⟨w2, ?_⟩)
          rw [hst.heldA hf]; exact hwq hnf w3
        · rw [hp] at d1; simp at d1
        · rw [hp] at f1; simp at f1
      · rcases hc with ⟨p1, -⟩ | ⟨-, p2, -⟩ | ⟨w1, -⟩ | ⟨d1, -, d3, d4⟩ | ⟨f1, -⟩
        · right
          rcases hg with ⟨hd, hq⟩ | hg | hg
          · have hnf : a.proc ≠ ProcFailed := by rw [hd]; simp
            refine .inl ⟨p1.trans hd, ?_⟩
            rw [hst.heldA hf]; exact hwq hnf hq
          · exact .inr (.inl (p1.trans hg))
          · exact .inr (.inr (p1.trans hg))
        · exact .inr (.inr (.inr p2))
        · rcases hg with ⟨hd, -⟩ | hg | hg
          · rw [w1] at hd; simp at hd
          · rw [w1] at hg; simp at hg
          · rw [w1] at hg; simp at hg
        · rcases hg with ⟨-, hq⟩ | hg | hg
          · rcases hq with hq | hq
            · rw [d3] at hq; cases hq
            · rw [d4] at hq; cases hq
          · rw [d1] at hg; simp at hg
          · rw [d1] at hg; simp at hg
        · rcases hg with ⟨hd, -⟩ | hg | hg
          · rw [f1] at hd; simp at hd
          · rw [f1] at hg; simp at hg
          · rw [f1] at hg; simp at hg
  · intro a' ha' hs'
    obtain ⟨a, ha, hka, hc⟩ := hR.mem_right ha'
    have hs : started e a.key := by rw [← hka]; exact (hstd _).1 hs'
    obtain ⟨hp, hl0⟩ := h.jl.st a ha hs
    rcases hc with ⟨-, rfl⟩ | ⟨hk, hkr⟩
    · exact ⟨hp, hl0⟩
    · obtain ⟨-, -, -, -, -, -, -, hc⟩ := hK a a' hk hkr
      rcases hc with ⟨p1, p2, -⟩ | ⟨-, p2, l3, -⟩ | ⟨w1, -⟩ | ⟨d1, -⟩ | ⟨f1, -⟩
      · exact ⟨by rw [p1]; exact hp, p2.trans hl0⟩
      · exact ⟨.inr p2, l3.trans hl0⟩
      · rcases hp with hp | hp <;> rw [hp] at w1 <;> simp at w1
      · rcases hp with hp | hp <;> rw [hp] at d1 <;> simp at d1
      · rcases hp with hp | hp <;> rw [hp] at f1 <;> simp at f1
  · intro hne a' ha' hi
    have hne' : sq e ≠ [] := hsq ▸ hne
    obtain ⟨a, ha, -, hc⟩ := hR.mem_right ha'
    rcases hc with ⟨-, rfl⟩ | ⟨hk, hkr⟩
    · obtain ⟨n1, n2⟩ := h.jl.rs hne' a' ha hi
      exact ⟨fun hr => n1 ((hst.r1 a').1 hr), fun hr => n2 ((hst.r2 l a').1 hr)⟩
    · exact (hKpost a a' ha hk hkr).1
  · intro hne a' ha' hwa
    obtain ⟨a, ha, -, hc⟩ := hR.mem_right ha'
    rcases hc with ⟨-, rfl⟩ | ⟨hk, hkr⟩
    · exact (hst.fix a').2 (h.jl.fx (hsq ▸ hne) a' ha (hwa.imp_right (hstd _).1))
    · exact (hKpost a a' ha hk hkr).2.1 hwa
  · intro x hx b'' hb'' hkb a'' ha'' hwa hw0 hla hlt
    rw [hsq] at hx
    have hne : sq e ≠ [] := List.ne_nil_of_mem hx
    obtain ⟨a0, ha0, hka0, hca⟩ := hR.mem_right ha''
    obtain ⟨b0, hb0, hkb0, hcb⟩ := hR.mem_right hb''
    have hA : AFix0 a0 a'' ∧ a''.proc = a0.proc ∧ a''.line = a0.line ∧ a''.recover = a0.recover ∧
        a''.owedSince = a0.owedSince := by
      rcases hca with ⟨-, rfl⟩ | ⟨hk, hkr⟩
      · exact ⟨AFix0.refl _, rfl, rfl, rfl, rfl⟩
      · obtain ⟨-, hf, hfo, -, -, -, -, hc⟩ := hK a0 a'' hk hkr
        rcases hc with ⟨p1, p2, p3, -⟩ | ⟨-, p2, -⟩ | ⟨-, p2, -⟩ | ⟨d1, -, d3, d4⟩ | ⟨-, p2⟩
        · exact ⟨hf, p1, p2, p3, hfo (h.jl.fx hne a0 ha0 (.inl (p1 ▸ hwa)))⟩
        · rw [p2] at hwa; simp at hwa
        · rw [p2] at hwa; simp at hwa
        · exfalso
          rcases h.jl.w0 a0 ha0 (hka0 ▸ hw0) with hp | ⟨-, hq⟩ | hg | hg
          · rw [d1] at hp; simp at hp
          · rcases hq with hq | hq
            · rw [d3] at hq; cases hq
            · rw [d4] at hq; cases hq
          · rw [d1] at hg; simp at hg
          · rw [d1] at hg; simp at hg
        · rcases p2 with p2 | p2 <;> rw [p2] at hwa <;> simp at hwa
    have hsb0 : started e b0.key := ⟨x, hx, (hkb0.symm.trans hkb).symm⟩
    have hB : AFix0 b0 b'' ∧ (b''.proc == ProcFailed) = (b0.proc == ProcFailed) ∧ b''.line = b0.line ∧
        b''.recover = b0.recover ∧ b''.owedSince = b0.owedSince := by
      obtain ⟨hp, -⟩ := h.jl.st b0 hb0 hsb0
      rcases hcb with ⟨-, rfl⟩ | ⟨hk, hkr⟩
      · exact ⟨AFix0.refl _, rfl, rfl, rfl, rfl⟩
      · obtain ⟨-, hf, hfo, -, -, -, -, hc⟩ := hK b0 b'' hk hkr
        have hnf : b0.proc ≠ ProcFailed := by rcases hp with hp | hp <;> rw [hp] <;> simp
        have ho := hfo (h.jl.fx hne b0 hb0 (.inr hsb0))
        rcases hc with ⟨p1, p2, p3, -⟩ | ⟨-, p2, l3, l4, -⟩ | ⟨w1, -⟩ | ⟨d1, -⟩ | ⟨f1, -⟩
        · exact ⟨hf, by rw [p1], p2, p3, ho⟩
        · refine ⟨hf, ?_, l3, ?_, ho⟩
          · have : (b0.proc == ProcFailed) = false := by simpa using hnf
            rw [p2, this]; simp
          · rcases l4 with l4 | l4
            · exact l4
            · rcases hp with hp | hp <;> rw [hp] at l4 <;> simp at l4
        · rcases hp with hp | hp <;> rw [hp] at w1 <;> simp at w1
        · rcases hp with hp | hp <;> rw [hp] at d1 <;> simp at d1
        · rcases hp with hp | hp <;> rw [hp] at f1 <;> simp at f1
    have hsa := hst.sameA hA.1 (by rw [hA.2.1])
    have hsb := hst.sameA hB.1 hB.2.1
    rw [hsa.lineLt hsb hA.2.2.2.1 hB.2.2.2.1 hA.2.2.1 hB.2.2.1] at hlt
    rw [hsa.passed hsb (hholds hne) hst.now hA.2.2.2.2 hB.2.2.2.2]
    exact h.pv x hx b0 hb0 (hkb0.symm.trans hkb) a0 ha0 (hA.2.1 ▸ hwa) (hka0 ▸ hw0) (hA.2.2.1 ▸ hla) hlt
  · intro a' ha' hrem
    obtain ⟨a, ha, -, hc⟩ := hR.mem_right ha'
    rcases hc with ⟨hk, rfl⟩ | ⟨hk, hkr⟩
    · obtain ⟨d1, d2, d3⟩ := h.done a' ha (by simp [hk, hrem])
      refine ⟨fun hi => ?_, fun hw => (hst.fix a').2 (d2 (hw.imp_right (hstd _).1)), fun hw => ?_⟩
      · obtain ⟨n1, n2⟩ := d1 hi
        exact ⟨fun hr => n1 ((hst.r1 a').1 hr), fun hr => n2 ((hst.r2 l a').1 hr)⟩
      · obtain ⟨w1, w2⟩ := d3 hw
        exact ⟨((hst.same a').wanted).trans w1, (hst.held a').trans w2⟩
    · obtain ⟨p1, p2, p3⟩ := hKpost a a' ha hk hkr
      exact ⟨fun _ => p1, p2, p3⟩

theorem AF.fold : ∀ (ks : List String) (e : Ctx), AF l s c0 e ks →
    AF l s c0 (ks.foldl (fun c k => (c.markOwed k).agentRule k) e) []
  | [], _, h => h
  | _ :: ks, _, h => AF.fold ks _ h.step

end fold

/-- What the line reads of the agents after every agent's rule. -/
def LS (l : Limits) (e : Ctx) : Prop := ∀ a ∈ e.s.agents,
  (a.issue ≠ "" → ¬ R1c e.s a ∧ ¬ R2c l e.s a) ∧
  (a.proc = ProcWaiting ∨ started e a.key → Fix e.s a) ∧
  (a.proc = ProcWaiting → e.s.wanted a = true ∧ e.s.held a = false)

theorem JP.agentFold {l : Limits} {s : State} {c0 e : Ctx} (h : JL l s c0 e ∧ PV l s e) :
    JL l s c0 ((e.s.agents.map (·.key)).foldl (fun c k => (c.markOwed k).agentRule k) e) ∧
      PV l s ((e.s.agents.map (·.key)).foldl (fun c k => (c.markOwed k).agentRule k) e) ∧
      LS l ((e.s.agents.map (·.key)).foldl (fun c k => (c.markOwed k).agentRule k) e) := by
  have h0 : AF l s c0 e (e.s.agents.map (·.key)) :=
    ⟨h.1, h.2, h.1.nd, fun a ha hn => absurd (List.mem_map_of_mem ha) hn⟩
  have h1 := AF.fold _ _ h0
  exact ⟨h1.jl, h1.pv, fun a ha => h1.done a ha (by simp)⟩

end Sessions
