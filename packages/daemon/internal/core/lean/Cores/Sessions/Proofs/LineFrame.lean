import Cores.Sessions.Proofs.Rank

/-!
# The line's order to the end of the step: the frame

Clause 2 of `relaunch_only_desired` reads the state the step ends in, rounds after the line that
granted `b`. From the first line of the step on, `JL` holds: no settle function stops an agent of an
issue except through a hold-free controller, an agent that waited when the step began waits or is
gone for good, and each started or waiting agent's `owedSince` is one `markOwed` keeps. `PV` is the
clause for the sessions started so far. `FR c d` relates a context to what a settle function other
than an agent's rule and `grant` makes of it; `FR` keeps `JL` and `PV`.
-/

namespace Sessions

attribute [local simp] ProcDown ProcWaiting ProcLaunching ProcBooting ProcRegistered ProcReady ProcStopping ProcFailed

/-! ## Agents and issues -/

/-- The fields of an agent the settle loop changes only through `grant` or the agent's rule. -/
structure AFix (a a' : Agent) : Prop where
  key : a'.key = a.key
  issue : a'.issue = a.issue
  wants : a'.wants = a.wants
  ts : a'.taskStopped = a.taskStopped
  np : a'.noPlugin = a.noPlugin
  plugin : a'.plugin = a.plugin
  head : a'.launchHead = a.launchHead
  work : a'.work = a.work
  line : a'.line = a.line
  owed : a'.owedSince = a.owedSince

theorem AFix.refl (a : Agent) : AFix a a := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem AFix.trans {a b c : Agent} (h₁ : AFix a b) (h₂ : AFix b c) : AFix a c :=
  ⟨h₂.key.trans h₁.key, h₂.issue.trans h₁.issue, h₂.wants.trans h₁.wants, h₂.ts.trans h₁.ts,
    h₂.np.trans h₁.np, h₂.plugin.trans h₁.plugin, h₂.head.trans h₁.head, h₂.work.trans h₁.work,
    h₂.line.trans h₁.line, h₂.owed.trans h₁.owed⟩

/-- The fields of an agent no settle function other than `grant` changes. -/
structure AFix0 (a a' : Agent) : Prop where
  key : a'.key = a.key
  issue : a'.issue = a.issue
  wants : a'.wants = a.wants
  ts : a'.taskStopped = a.taskStopped
  np : a'.noPlugin = a.noPlugin
  plugin : a'.plugin = a.plugin
  head : a'.launchHead = a.launchHead
  work : a'.work = a.work

theorem AFix.to0 {a a' : Agent} (h : AFix a a') : AFix0 a a' :=
  ⟨h.key, h.issue, h.wants, h.ts, h.np, h.plugin, h.head, h.work⟩

/-- An agent stays, or a live one stops. -/
def AT (a a' : Agent) : Prop :=
  AFix a a' ∧ ((a'.proc = a.proc ∧ a'.recover = a.recover ∧ a'.replace = a.replace) ∨
    (live a.proc = true ∧ a'.proc = ProcStopping ∧ (a'.recover = a.recover ∨ a.proc = ProcReady)))

theorem live_stopping : live ProcStopping = false := by simp [live, starting]

theorem AT.refl (a : Agent) : AT a a := ⟨AFix.refl a, .inl ⟨rfl, rfl, rfl⟩⟩

theorem AT.trans {a b c : Agent} (h₁ : AT a b) (h₂ : AT b c) : AT a c := by
  refine ⟨h₁.1.trans h₂.1, ?_⟩
  rcases h₁.2 with ⟨p1, r1, q1⟩ | ⟨l1, p1, r1⟩ <;> rcases h₂.2 with ⟨p2, r2, q2⟩ | ⟨l2, p2, r2⟩
  · exact .inl ⟨p2.trans p1, r2.trans r1, q2.trans q1⟩
  · refine .inr ⟨p1 ▸ l2, p2, ?_⟩
    rcases r2 with r2 | r2
    · exact .inl (r2.trans r1)
    · exact .inr (p1 ▸ r2)
  · refine .inr ⟨l1, p2.trans p1, ?_⟩
    rcases r1 with r1 | r1
    · exact .inl (r2.trans r1)
    · exact .inr r1
  · rw [p1, live_stopping] at l2; cases l2

theorem AT.failed {a a' : Agent} (h : AT a a') : (a'.proc == ProcFailed) = (a.proc == ProcFailed) := by
  rcases h.2 with ⟨hp, -, -⟩ | ⟨hl, hp, -⟩
  · rw [hp]
  · rw [hp]
    cases hf : a.proc == ProcFailed
    · simp
    · rw [beq_iff_eq] at hf; rw [hf] at hl; simp [live, starting] at hl

/-- What the settle loop, other than ending a park, never changes of an issue. -/
structure IRS (i i' : Issue) : Prop where
  key : i'.key = i.key
  status : i'.status = i.status
  adm : i'.admission = i.admission
  rank : i'.rank = i.rank
  pod : i'.pod = i.pod
  park : (i'.op.kind != OpPark) = (i.op.kind != OpPark)
  none : i.op.kind ≠ OpNone → i'.op.kind ≠ OpNone
  drop : i'.op.phase = PhaseDropping → i.op.phase = PhaseDropping
  stop : i'.op.phase = PhaseStopping → i.op.phase = PhaseStopping ∧ i'.op.back = i.op.back
  bs : beforeStopping i.op.phase = true → beforeStopping i'.op.phase = true
  frozen : i'.op.frozen = i.op.frozen

theorem IRS.refl (i : Issue) : IRS i i := ⟨rfl, rfl, rfl, rfl, rfl, rfl, id, id, fun h => ⟨h, rfl⟩, id, rfl⟩

theorem IRS.trans {a b c : Issue} (h₁ : IRS a b) (h₂ : IRS b c) : IRS a c :=
  ⟨h₂.key.trans h₁.key, h₂.status.trans h₁.status, h₂.adm.trans h₁.adm, h₂.rank.trans h₁.rank,
    h₂.pod.trans h₁.pod, h₂.park.trans h₁.park, h₂.none ∘ h₁.none, h₁.drop ∘ h₂.drop,
    fun h => ⟨(h₁.stop (h₂.stop h).1).1, (h₂.stop h).2.trans (h₁.stop (h₂.stop h).1).2⟩, h₂.bs ∘ h₁.bs,
    h₂.frozen.trans h₁.frozen⟩

theorem issueOf_IRS {st st' : State} (hr : Rel2 IRS st.issues st'.issues) {a a' : Agent} (hi : a'.issue = a.issue) :
    IRS (st.issueOf a) (st'.issueOf a') := by
  unfold State.issueOf State.issue?
  rw [hi]
  split
  · exact IRS.refl _
  · rcases find?_rel2 (key := Issue.key) (fun _ _ h => h.key) a.issue hr with ⟨h1, h2⟩ | ⟨i, i', h1, h2, h⟩
    · rw [h1, h2]; exact IRS.refl _
    · rw [h1, h2]; exact h

/-! ## What the line and the agent rule read -/

/-- The fields of an agent that `wanted` and the line's order read. -/
structure AW (a a' : Agent) : Prop where
  key : a'.key = a.key
  issue : a'.issue = a.issue
  wants : a'.wants = a.wants
  ts : a'.taskStopped = a.taskStopped

theorem AFix0.w {a a' : Agent} (h : AFix0 a a') : AW a a' := ⟨h.key, h.issue, h.wants, h.ts⟩

/-- Agent `a` of `st` and agent `a'` of `st'` read alike. -/
structure Same (st st' : State) (a a' : Agent) : Prop where
  fix : AW a a'
  failed : (a'.proc == ProcFailed) = (a.proc == ProcFailed)
  paused : st'.paused = st.paused
  iss : IRS (st.issueOf a) (st'.issueOf a')

section same
variable {st st' : State} {a a' : Agent} (h : Same st st' a a')
include h

theorem Same.eligible (w : Want) : st'.eligible w a' = st.eligible w a := by
  unfold State.eligible State.recipient State.blocked
  simp only [h.fix.issue, h.fix.ts, h.failed, h.paused, h.iss.status, h.iss.adm, h.iss.park]

theorem Same.wanted : st'.wanted a' = st.wanted a := by
  unfold State.wanted; rw [h.fix.wants]; exact congrArg _ (funext h.eligible)

theorem Same.workWanted : st'.workWanted a' = st.workWanted a := by
  simp only [State.workWanted, h.fix.wants, h.eligible]

theorem Same.hasStep : st'.hasStep a' = st.hasStep a := by
  simp only [State.hasStep, h.fix.wants, h.eligible]

theorem Same.headMoved (hh : a'.launchHead = a.launchHead) : st'.headMoved a' = st.headMoved a := by
  simp only [State.headMoved, State.wantHead, h.fix.wants, h.eligible, hh]

theorem Same.rank : st'.rank a' = st.rank a := by
  simp only [State.rank, h.fix.issue, h.iss.rank]

theorem Same.frozenAgent : st'.frozenAgent a' = st.frozenAgent a := by
  simp only [State.frozenAgent, h.fix.issue, h.iss.frozen]

theorem Same.gated : st'.gated a' = st.gated a := by
  simp only [State.gated, h.fix.issue, h.iss.pod]

theorem Same.held (hh : st.held a = true) : st'.held a' = true := by
  unfold State.held at *
  simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, h.fix.issue] at hh ⊢
  exact ⟨⟨hh.1.1, h.iss.none hh.1.2⟩, fun hd => hh.2 (h.iss.drop hd)⟩

theorem Same.replaceWhy (hp : a'.proc = a.proc) (hr : a'.replace = a.replace) (hx : AFix0 a a') (l : Limits) :
    st'.replaceWhy l a' = st.replaceWhy l a := by
  unfold State.replaceWhy State.beforeTask stalePlugin
  rw [hp, hr, hx.work, h.fix.issue, hx.np, hx.plugin, h.headMoved hx.head]

end same

theorem exempt_congr {st st' : State} {a a' : Agent} (hnow : st'.now = st.now) (ho : a'.owedSince = a.owedSince)
    (l : Limits) : st'.exempt l a' = st.exempt l a := by
  simp only [State.exempt, ho, hnow]

theorem Same.lineLt {st st' : State} {a a' b b' : Agent} (ha : Same st st' a a') (hb : Same st st' b b')
    (hra : a'.recover = a.recover) (hrb : b'.recover = b.recover) (hla : a'.line = a.line)
    (hlb : b'.line = b.line) : st'.lineLt a' b' = st.lineLt a b := by
  simp only [State.lineLt, ha.rank, hb.rank, hra, hrb, ha.hasStep, hb.hasStep, hla, hlb, ha.fix.key, hb.fix.key]

theorem Same.passed {l : Limits} {st st' : State} {a a' b b' : Agent} (ha : Same st st' a a')
    (hb : Same st st' b b') (hholds : st'.holds = st.holds) (hnow : st'.now = st.now)
    (hoa : a'.owedSince = a.owedSince) (hob : b'.owedSince = b.owedSince) :
    passedOver l st' a' b' ↔ passedOver l st a b := by
  unfold Sessions.passedOver
  simp only [ha.gated, hholds, ha.iss.pod, ha.fix.key, exempt_congr hnow hoa, exempt_congr hnow hob]

/-! ## The invariant from the first line on -/

/-- Agent key `k` waited when the step began. -/
def W0 (s : State) (k : String) : Prop := (s.agent? k).any (·.proc == ProcWaiting) = true

/-- The agent rule stops the agent by R1. -/
def R1c (st : State) (a : Agent) : Prop :=
  live a.proc = true ∧ st.wanted a = false ∧ beforeStopping (st.issueOf a).op.phase = false ∧
    (a.proc != ProcReady || !a.work.busy) = true

/-- The agent rule stops the agent by R2. -/
def R2c (l : Limits) (st : State) (a : Agent) : Prop :=
  a.proc = ProcReady ∧ st.wanted a = true ∧ st.frozenAgent a = false ∧ st.replaceWhy l a ≠ ""

/-- `opStep` of the agent's issue stops the agent. -/
def OSc (st : State) (a : Agent) : Prop :=
  live a.proc = true ∧ (st.issueOf a).op.phase = PhaseStopping ∧ (st.issueOf a).op.back = false

/-- `markOwed` keeps the agent's `owedSince`. -/
def Fix (st : State) (a : Agent) : Prop :=
  (st.workWanted a = false → a.owedSince = 0) ∧
    (st.workWanted a = true → a.proc ≠ ProcReady → a.owedSince = 0 → st.now = 0)

def started (c : Ctx) (k : String) : Prop := ∃ x ∈ sq c, x.startSession.agent = k

/-- The agent does not wait again in this step. -/
def Gone (st : State) (a : Agent) : Prop :=
  (a.proc = ProcDown ∧ (st.wanted a = false ∨ st.held a = true)) ∨ a.proc = ProcLaunching ∨
    a.proc = ProcStopping

structure JL (l : Limits) (s : State) (c0 c : Ctx) : Prop where
  si : SInv l c0 c
  nd : (c.s.agents.map (·.key)).Nodup
  hi : HI c.s
  j1 : ∀ i ∈ c.s.issues, i.op.phase = PhaseStopping → i.op.back = true →
    c.s.agentsOf i.key (·.proc == ProcStopping) = true
  os : ∀ a ∈ c.s.agents, a.issue ≠ "" → ¬ OSc c.s a
  w0 : ∀ a ∈ c.s.agents, W0 s a.key → a.proc = ProcWaiting ∨ Gone c.s a
  st : ∀ a ∈ c.s.agents, started c a.key → (a.proc = ProcLaunching ∨ a.proc = ProcStopping) ∧ a.line = 0
  rs : sq c ≠ [] → ∀ a ∈ c.s.agents, a.issue ≠ "" → ¬ R1c c.s a ∧ ¬ R2c l c.s a
  fx : sq c ≠ [] → ∀ a ∈ c.s.agents, a.proc = ProcWaiting ∨ started c a.key → Fix c.s a

/-- Clause 2 for the sessions started so far. -/
def PV (l : Limits) (s : State) (c : Ctx) : Prop :=
  ∀ x ∈ sq c, ∀ b ∈ c.s.agents, b.key = x.startSession.agent →
    ∀ a ∈ c.s.agents, a.proc = ProcWaiting → W0 s a.key → 0 < a.line → c.s.lineLt a b = true →
      passedOver l c.s a b

/-! ## The frame -/

structure FR (c d : Ctx) : Prop where
  l : d.l = c.l
  now : d.s.now = c.s.now
  paused : d.s.paused = c.s.paused
  ag : Rel2 AT c.s.agents d.s.agents
  is : Rel2 IRS c.s.issues d.s.issues
  holds : d.s.holds = c.s.holds
  sq : sq d = sq c

theorem FR.refl (c : Ctx) : FR c c :=
  ⟨rfl, rfl, rfl, Rel2.refl AT.refl _, Rel2.refl IRS.refl _, rfl, rfl⟩

theorem FR.trans {c d e : Ctx} (h₁ : FR c d) (h₂ : FR d e) : FR c e :=
  ⟨h₂.l.trans h₁.l, h₂.now.trans h₁.now, h₂.paused.trans h₁.paused,
    Rel2.trans (R := AT) (fun _ _ _ h h' => AT.trans h h') h₁.ag h₂.ag,
    Rel2.trans (R := IRS) (fun _ _ _ h h' => IRS.trans h h') h₁.is h₂.is, h₂.holds.trans h₁.holds,
    h₂.sq.trans h₁.sq⟩

theorem FR.same {c d : Ctx} (h : FR c d) {a a' : Agent} (ha : AT a a') : Same c.s d.s a a' :=
  ⟨ha.1.to0.w, ha.failed, h.paused, issueOf_IRS h.is ha.1.issue⟩

theorem FR.keys {c d : Ctx} (h : FR c d) : d.s.agents.map (·.key) = c.s.agents.map (·.key) :=
  Rel2.map_eq (fun _ _ h => h.1.key) h.ag

theorem FR.startedIff {c d : Ctx} (h : FR c d) (k : String) : started d k ↔ started c k := by
  unfold Sessions.started; rw [h.sq]

theorem mem_agentsOf {st : State} {k : String} {p : Agent → Bool} :
    st.agentsOf k p = true ↔ ∃ a ∈ st.agents, a.issue = k ∧ p a = true := by
  simp [State.agentsOf]

section frame
variable {l : Limits} {s : State} {c0 c d : Ctx}

theorem JL.of_FR (hj : JL l s c0 c) (h : FR c d) (hsi : SInv l c0 d) : JL l s c0 d where
  si := hsi
  nd := by rw [h.keys]; exact hj.nd
  hi := fun k hk => by
    have hk' : k ∈ hag c.s := by unfold hag at hk ⊢; rw [h.holds] at hk; exact hk
    obtain ⟨y, hy, hyk, hyi⟩ := hj.hi k hk'
    obtain ⟨y', hy', hr⟩ := h.ag.mem_left hy
    exact ⟨y', hy', hr.1.key.trans hyk, hr.1.issue ▸ hyi⟩
  j1 := fun i' hi' hp hb => by
    obtain ⟨i, hi, hr⟩ := h.is.mem_right hi'
    obtain ⟨hp0, hb0⟩ := hr.stop hp
    obtain ⟨y, hy, hyi, hys⟩ := mem_agentsOf.1 (hj.j1 i hi hp0 (hb0 ▸ hb))
    obtain ⟨y', hy', hry⟩ := h.ag.mem_left hy
    refine mem_agentsOf.2 ⟨y', hy', hry.1.issue.trans (hyi.trans hr.key.symm), ?_⟩
    rcases hry.2 with ⟨hp', -, -⟩ | ⟨hl, -, -⟩
    · rw [hp']; exact hys
    · rw [beq_iff_eq] at hys; rw [hys, live_stopping] at hl; cases hl
  os := fun a' ha' hne hos => by
    obtain ⟨a, ha, hr⟩ := h.ag.mem_right ha'
    have hsm := h.same hr
    obtain ⟨hl', hp', hb'⟩ := hos
    rcases hr.2 with ⟨hp, -, -⟩ | ⟨-, hp, -⟩
    · obtain ⟨hp0, hb0⟩ := hsm.iss.stop hp'
      exact hj.os a ha (hr.1.issue ▸ hne) ⟨hp ▸ hl', hp0, hb0 ▸ hb'⟩
    · rw [hp, live_stopping] at hl'; cases hl'
  w0 := fun a' ha' hw => by
    obtain ⟨a, ha, hr⟩ := h.ag.mem_right ha'
    have hsm := h.same hr
    rcases hj.w0 a ha (hr.1.key ▸ hw) with hp | hg
    · rcases hr.2 with ⟨hp', -, -⟩ | ⟨hl, -, -⟩
      · exact .inl (hp'.trans hp)
      · rw [hp] at hl; simp [live, starting] at hl
    · rcases hr.2 with ⟨hp', -, -⟩ | ⟨-, hp', -⟩
      · right
        rcases hg with ⟨hd, hwh⟩ | hg | hg
        · refine .inl ⟨hp'.trans hd, ?_⟩
          rcases hwh with hwh | hwh
          · exact .inl (hsm.wanted.trans hwh)
          · exact .inr (hsm.held hwh)
        · exact .inr (.inl (hp'.trans hg))
        · exact .inr (.inr (hp'.trans hg))
      · exact .inr (.inr (.inr hp'))
  st := fun a' ha' hs => by
    obtain ⟨a, ha, hr⟩ := h.ag.mem_right ha'
    obtain ⟨hp, hl⟩ := hj.st a ha ((h.startedIff _).1 (hr.1.key ▸ hs))
    refine ⟨?_, hr.1.line.trans hl⟩
    rcases hr.2 with ⟨hp', -, -⟩ | ⟨-, hp', -⟩
    · exact hp'.symm ▸ hp
    · exact .inr hp'
  rs := fun hne a' ha' hi => by
    have hne' : sq c ≠ [] := h.sq ▸ hne
    obtain ⟨a, ha, hr⟩ := h.ag.mem_right ha'
    have hsm := h.same hr
    obtain ⟨n1, n2⟩ := hj.rs hne' a ha (hr.1.issue ▸ hi)
    refine ⟨fun ⟨hl', hw', hb', hbusy⟩ => ?_, fun ⟨hp', hw', hf', hy'⟩ => ?_⟩
    · rcases hr.2 with ⟨hp, -, -⟩ | ⟨-, hp, -⟩
      · refine n1 ⟨hp ▸ hl', hsm.wanted ▸ hw', ?_, by rw [← hp, ← hr.1.work]; exact hbusy⟩
        cases hb : beforeStopping (c.s.issueOf a).op.phase
        · rfl
        · rw [hsm.iss.bs hb] at hb'; cases hb'
      · rw [hp, live_stopping] at hl'; cases hl'
    · rcases hr.2 with ⟨hp, -, hrep⟩ | ⟨-, hp, -⟩
      · exact n2 ⟨hp ▸ hp', hsm.wanted ▸ hw', hsm.frozenAgent ▸ hf', hsm.replaceWhy hp hrep hr.1.to0 l ▸ hy'⟩
      · rw [hp] at hp'; simp at hp'
  fx := fun hne a' ha' hwa => by
    have hne' : sq c ≠ [] := h.sq ▸ hne
    obtain ⟨a, ha, hr⟩ := h.ag.mem_right ha'
    have hsm := h.same hr
    have hst : started d a'.key ↔ started c a.key := by rw [hr.1.key]; exact h.startedIff _
    rcases hr.2 with ⟨hp, -, -⟩ | ⟨-, hp, -⟩
    · obtain ⟨f1, f2⟩ := hj.fx hne' a ha (by rw [← hp, ← hst]; exact hwa)
      refine ⟨fun hw => hr.1.owed.trans (f1 (hsm.workWanted ▸ hw)), fun hw hpr ho => ?_⟩
      rw [h.now]
      exact f2 (hsm.workWanted ▸ hw) (hp ▸ hpr) (hr.1.owed ▸ ho)
    · have hs' : started c a.key := by
        rcases hwa with hw | hw
        · rw [hp] at hw; simp at hw
        · exact hst.1 hw
      obtain ⟨f1, f2⟩ := hj.fx hne' a ha (.inr hs')
      have hnr : a.proc ≠ ProcReady := by
        rcases (hj.st a ha hs').1 with h1 | h1 <;> rw [h1] <;> simp
      refine ⟨fun hw => hr.1.owed.trans (f1 (hsm.workWanted ▸ hw)), fun hw _ ho => ?_⟩
      rw [h.now]
      exact f2 (hsm.workWanted ▸ hw) hnr (hr.1.owed ▸ ho)

theorem PV.of_FR (hj : JL l s c0 c) (hp : PV l s c) (h : FR c d) : PV l s d := by
  intro x hx b' hb' hkb a' ha' hwa hw0 hla hlt
  rw [h.sq] at hx
  obtain ⟨b, hb, hrb⟩ := h.ag.mem_right hb'
  obtain ⟨a, ha, hra⟩ := h.ag.mem_right ha'
  have hsa := h.same hra
  have hsb := h.same hrb
  have hwa0 : a.proc = ProcWaiting := by
    rcases hra.2 with ⟨hp, -, -⟩ | ⟨-, hp, -⟩
    · exact hp ▸ hwa
    · rw [hp] at hwa; simp at hwa
  have hreca : a'.recover = a.recover := by
    rcases hra.2 with ⟨-, hr, -⟩ | ⟨-, hp, -⟩
    · exact hr
    · rw [hp] at hwa; simp at hwa
  have hsb0 : started c b.key := ⟨x, hx, (hrb.1.key.symm.trans hkb).symm⟩
  have hrecb : b'.recover = b.recover := by
    rcases hrb.2 with ⟨-, hr, -⟩ | ⟨-, -, hr⟩
    · exact hr
    · rcases hr with hr | hr
      · exact hr
      · rcases (hj.st b hb hsb0).1 with h1 | h1 <;> rw [h1] at hr <;> simp at hr
  rw [hsa.lineLt hsb hreca hrecb hra.1.line hrb.1.line] at hlt
  have := hp x hx b hb (hrb.1.key.symm.trans hkb) a ha hwa0 (hra.1.key ▸ hw0) (hra.1.line ▸ hla) hlt
  rw [hsa.passed hsb h.holds h.now hra.1.owed hrb.1.owed]
  exact this

end frame

end Sessions
