import Cores.Sessions.Proofs.SettleWanted
import Cores.Sessions.Proofs.StartFrame
import Cores.Sessions.Proofs.C5

/-!
# `relaunch_only_desired`, its first clause

Only `grant` starts a session, and it grants only an agent the line holds: one waiting and, after its
agent rule, wanted. A wanted agent stays wanted for the rest of the step (`SR`).
-/

namespace Sessions

/-- What `grant k` does to the agents: the agent of key `k` keeps what `wanted` reads and starts;
every other agent stays; the one session it starts is the agent's. -/
theorem Ctx.grant_spec (c : Ctx) (k : String) (hnd : (c.s.agents.map (·.key)).Nodup) :
    SR c (c.grant k) ∧
    (∀ x ∈ (c.grant k).out, x.kind = EffectStartSession → x ∈ c.out ∨ x.startSession.agent = k) ∧
    Rel2 (fun a a' => a.key ≠ k → a' = a) c.s.agents (c.grant k).s.agents := by
  unfold Ctx.grant
  split
  · exact ⟨SR.refl c, fun x hx _ => .inl hx, Rel2.refl (fun _ _ => rfl) _⟩
  · rename_i a0 hfind
    have hk0 := (State.agent?_mem hfind).2
    have huniq : ∀ b ∈ c.s.agents, b.key = k → b = a0 := fun b hb hk => State.agent?_unique hnd hfind hb hk
    extract_lets now a1
    split
    rename_i mode why _
    extract_lets a2 a3 a4 head a5 a6 iss c1
    have h1 : a1.key = a0.key ∧ a1.issue = a0.issue ∧ a1.wants = a0.wants ∧ a1.taskStopped = a0.taskStopped := by
      simp only [a1]
      split
      · split
        · exact ⟨rfl, rfl, rfl, rfl⟩
        · split <;> exact ⟨rfl, rfl, rfl, rfl⟩
      · exact ⟨rfl, rfl, rfl, rfl⟩
    have h2 : a2.key = a1.key ∧ a2.issue = a1.issue ∧ a2.wants = a1.wants ∧ a2.taskStopped = a1.taskStopped := by
      simp only [a2]; cases why <;> exact ⟨rfl, rfl, rfl, rfl⟩
    have h3 : a3.key = a2.key ∧ a3.issue = a2.issue ∧ a3.wants = a2.wants ∧ a3.taskStopped = a2.taskStopped := by
      simp only [a3]; split <;> exact ⟨rfl, rfl, rfl, rfl⟩
    have h6 : a6.key = a4.key ∧ a6.issue = a4.issue ∧ a6.wants = a4.wants ∧ a6.taskStopped = a4.taskStopped ∧
        a6.proc = ProcLaunching := by
      simp only [a6]; split <;> exact ⟨rfl, rfl, rfl, rfl, rfl⟩
    have hrw : RW a0 a6 := ⟨h6.1.trans (h3.1.trans (h2.1.trans h1.1)), h6.2.2.1.trans (h3.2.2.1.trans
      (h2.2.2.1.trans h1.2.2.1)), h6.2.1.trans (h3.2.1.trans (h2.2.1.trans h1.2.1)),
      h6.2.2.2.1.trans (h3.2.2.2.trans (h2.2.2.2.trans h1.2.2.2)), fun hp => by
        rw [h6.2.2.2.2] at hp; simp [ProcLaunching, ProcFailed] at hp⟩
    have hk6 : a6.key = k := hrw.1.trans hk0
    have hc1 : SR c c1 := by
      refine ⟨Rel2.map_self fun b hb => ?_, Rel2.refl IR.refl _, rfl⟩
      split
      · rename_i hbk
        rw [huniq b hb (by simpa using hbk)]; exact hrw
      · exact RW.refl b
    have hu1 : Rel2 (fun (a a' : Agent) => a.key ≠ k → a' = a) c.s.agents c1.s.agents := by
      refine Rel2.map_self fun b _ => ?_
      split
      · rename_i hbk
        intro hne; exact absurd (by simpa using hbk) hne
      · intro _; rfl
    have hut : ∀ (d : Ctx) (f : Agent → Agent), Rel2 (fun (a a' : Agent) => a.key ≠ k → a' = a) c.s.agents
        d.s.agents → Rel2 (fun (a a' : Agent) => a.key ≠ k → a' = a) c.s.agents (d.modAgent k f).s.agents := by
      intro d f hd
      refine Rel2.trans (R := fun (a a' : Agent) => a.key ≠ k → a' = a) ?_ hd (Rel2.map_self fun b _ => ?_)
      · intro x y z hxy hyz hne
        rw [hyz (by rw [hxy hne]; exact hne), hxy hne]
      · split
        · rename_i hbk
          intro hne; exact absurd (by simpa using hbk) hne
        · intro _; rfl
    simp only [Ctx.emit_eq]
    try dsimp only
    have hstart : ∀ (d : Ctx) (E : Effect), d.out = c1.out ++ [E] → E.startSession.agent = k →
        ∀ x ∈ d.out, x.kind = EffectStartSession → x ∈ c.out ∨ x.startSession.agent = k := by
      intro d E hd hE x hx _
      rw [hd, List.mem_append, List.mem_singleton] at hx
      rcases hx with hx | rfl
      · exact .inl hx
      · exact .inr hE
    split
    · refine ⟨SR.setS (SR.modAgent (SR.emit_ hc1 _) _ _ (by intro a; exact ⟨rfl, rfl, rfl, rfl, by simp⟩)) _
        (by rfl) (by rfl) (by rfl), hstart _ _ rfl hk6, hut _ _ hu1⟩
    · refine ⟨SR.modAgent (SR.emit_ hc1 _) _ _ (by intro a; exact ⟨rfl, rfl, rfl, rfl, by simp⟩),
        hstart _ _ rfl hk6, hut _ _ hu1⟩

theorem wanted_congr {s s' : State} (h1 : s'.issues = s.issues) (h2 : s'.paused = s.paused) (a : Agent) :
    s'.wanted a = s.wanted a := by
  unfold State.wanted State.eligible State.recipient State.blocked State.issueOf State.issue?
  rw [h1, h2]

theorem Ctx.modAgent_agent? (c : Ctx) (k : String) (f : Agent → Agent) (hf : ∀ a, (f a).key = a.key) :
    (c.modAgent k f).s.agent? k = (c.s.agent? k).map f := by
  have hkey : ∀ a, (if a.key == k then f a else a).key = a.key := by
    intro a; split <;> simp [hf]
  simp only [State.agent?, Ctx.modAgent, Ctx.setS_s, List.find?_map]
  have : ((fun a : Agent => a.key == k) ∘ fun a => if a.key == k then f a else a) = fun a => a.key == k := by
    funext a; simp only [Function.comp, hkey]
  rw [this]
  cases h : c.s.agents.find? (fun a => a.key == k) with
  | none => rfl
  | some a =>
    have hk : a.key = k := by simpa using List.find?_some h
    simp [hk]

@[simp] theorem Ctx.removeHold_agents (c : Ctx) (k : String) (n : Int64) : (c.removeHold k n).s.agents = c.s.agents := by
  unfold Ctx.removeHold; split <;> rfl

theorem State.agent?_of_mem {s : State} {a : Agent} (hnd : (s.agents.map (·.key)).Nodup) (ha : a ∈ s.agents) :
    s.agent? a.key = some a :=
  find?_key (key := Agent.key) hnd ha

@[simp] theorem Ctx.emit__agent? (c : Ctx) (e : Effect) (k : String) : (c.emit_ e).s.agent? k = c.s.agent? k := rfl
@[simp] theorem Ctx.removeHold_agent? (c : Ctx) (k : String) (n : Int64) (k' : String) :
    (c.removeHold k n).s.agent? k' = c.s.agent? k' := by
  unfold Ctx.removeHold; split <;> rfl
@[simp] theorem Ctx.lastSeq_agent? (c : Ctx) (x : Int64) (k : String) :
    (c.setS { c.s with lastSeq := x }).s.agent? k = c.s.agent? k := rfl

theorem wanted_of_fields (s : State) (a a' : Agent) (h0 : a'.key = a.key) (h1 : a'.wants = a.wants)
    (h2 : a'.issue = a.issue) (h3 : a'.taskStopped = a.taskStopped) (h4 : a'.proc = ProcFailed → a.proc = ProcFailed)
    (h : s.wanted a = true) : s.wanted a' = true :=
  wanted_mono (a := a) (a' := a') ⟨h0, h1, h2, h3, h4⟩ rfl (by unfold State.issueOf; rw [h2]; exact IR.refl _) h

/-- After its rule, an agent that waits is wanted. -/
theorem Ctx.agentRule_post (c : Ctx) (k : String) (a' : Agent) (h : (c.agentRule k).s.agent? k = some a')
    (hw : a'.proc = ProcWaiting) : (c.agentRule k).s.wanted a' = true := by
  have hiss : (c.agentRule k).s.issues = c.s.issues := rf_issues (Ctx.rf_agentRule c k)
  have hp : (c.agentRule k).s.paused = c.s.paused := (SR.agentRule (SR.refl c) k).paused
  rw [wanted_congr hiss hp]
  revert h hw
  unfold Ctx.agentRule
  split
  · rename_i hn
    intro h; rw [hn] at h; cases h
  · rename_i a0 hfind
    dsimp only
    repeat' split
    all_goals intro h hw
    all_goals try simp (disch := intro _; rfl) only [Ctx.modAgent_agent?, Ctx.stop, Ctx.emit_eq, hfind,
      Option.map_some, Option.some.injEq, Ctx.emit__agent?, Ctx.removeHold_agent?, Ctx.lastSeq_agent?] at h
    all_goals first
      | (subst h; simp [ProcFailed, ProcWaiting, ProcDown, ProcStopping] at hw; done)
      | (subst h
         refine wanted_of_fields c.s a0 _ rfl rfl rfl rfl (by simp [ProcFailed, ProcWaiting]) ?_
         simp_all [ProcFailed, ProcWaiting, ProcDown, ProcStopping, ProcLaunching, ProcBooting, ProcRegistered,
           ProcReady, live, starting]
         done)
      | (simp_all [ProcFailed, ProcWaiting, ProcDown, ProcStopping, ProcLaunching, ProcBooting, ProcRegistered,
          ProcReady, live, starting]; done)

/-! ## Only the agent of key `k` changes -/

def Others (k : String) (c d : Ctx) : Prop :=
  Rel2 (fun (a a' : Agent) => a'.key = a.key ∧ (a.key ≠ k → a' = a)) c.s.agents d.s.agents

theorem Others.refl (k : String) (c : Ctx) : Others k c c := Rel2.refl (fun _ => ⟨rfl, fun _ => rfl⟩) _

theorem Others.trans {k : String} {c d e : Ctx} (h₁ : Others k c d) (h₂ : Others k d e) : Others k c e :=
  Rel2.trans (R := fun (a a' : Agent) => a'.key = a.key ∧ (a.key ≠ k → a' = a))
    (fun _ _ _ hxy hyz => ⟨hyz.1.trans hxy.1, fun hne => by rw [hyz.2 (by rw [hxy.1]; exact hne), hxy.2 hne]⟩) h₁ h₂

theorem Others.agents {k : String} {c d d' : Ctx} (h : Others k c d) (he : d'.s.agents = d.s.agents) :
    Others k c d' := by
  unfold Others; rw [he]; exact h

theorem Others.modAgent {k : String} {c d : Ctx} (h : Others k c d) (f : Agent → Agent)
    (hf : ∀ a, (f a).key = a.key) : Others k c (d.modAgent k f) :=
  h.trans (Rel2.map_self fun a _ => by
    split
    · rename_i hk
      exact ⟨hf a, fun hne => absurd (by simpa using hk) hne⟩
    · exact ⟨rfl, fun _ => rfl⟩)

theorem Others.emit_ {k : String} {c d : Ctx} (h : Others k c d) (e : Effect) : Others k c (d.emit_ e) := h

theorem Others.removeHold {k : String} {c d : Ctx} (h : Others k c d) (k' : String) (n : Int64) :
    Others k c (d.removeHold k' n) :=
  h.agents (Ctx.removeHold_agents d k' n)

theorem Others.lastSeq {k : String} {c d : Ctx} (h : Others k c d) (x : Int64) :
    Others k c (d.setS { d.s with lastSeq := x }) := h

theorem Others.stop {k : String} {c d : Ctx} (h : Others k c d) (w : String) : Others k c (d.stop k w) := by
  unfold Ctx.stop
  split
  · exact h
  · simp only [Ctx.emit_eq]
    exact Others.emit_ (Others.removeHold (Others.modAgent (Others.emit_ h _) _ (by intro a; rfl)) _ _) _

theorem Ctx.agentRule_others (c : Ctx) (k : String) : Others k c (c.agentRule k) := by
  unfold Ctx.agentRule
  split
  · exact Others.refl k c
  · dsimp only
    repeat' split
    all_goals first
      | exact Others.refl k c
      | exact Others.modAgent (Others.refl k c) _ (by intro a; rfl)
      | exact Others.stop (Others.refl k c) _
      | exact Others.modAgent (Others.stop (Others.refl k c) _) _ (by intro a; rfl)
      | exact Others.modAgent (Others.lastSeq (Others.refl k c) _) _ (by intro a; rfl)

theorem Ctx.markOwed_others (c : Ctx) (k : String) : Others k c (c.markOwed k) := by
  unfold Ctx.markOwed
  exact Others.modAgent (Others.refl k c) _ (by intro a; (try dsimp only); split <;> (try split) <;> rfl)

theorem keys_of_SR {c d : Ctx} (h : SR c d) : d.s.agents.map (·.key) = c.s.agents.map (·.key) :=
  Rel2.map_eq (fun _ _ h => h.1) h.ag

/-- After every agent's rule, each waiting agent is wanted. -/
def WW (c : Ctx) : Prop := ∀ a ∈ c.s.agents, a.proc = ProcWaiting → c.s.wanted a = true

theorem agentFold_WW : ∀ (ks : List String) (c : Ctx), (c.s.agents.map (·.key)).Nodup →
    (∀ a ∈ c.s.agents, a.key ∉ ks → a.proc = ProcWaiting → c.s.wanted a = true) →
    WW (ks.foldl (fun c k => (c.markOwed k).agentRule k) c)
  | [], c, _, h => fun a ha hw => h a ha (by simp) hw
  | k :: ks, c, hnd, h => by
    rw [List.foldl_cons]
    have hsr : SR c ((c.markOwed k).agentRule k) := SR.agentRule (SR.markOwed (SR.refl c) k) k
    have hnd1 : (((c.markOwed k).agentRule k).s.agents.map (·.key)).Nodup := by rw [keys_of_SR hsr]; exact hnd
    refine agentFold_WW ks _ hnd1 fun a ha hks hw => ?_
    by_cases hk : a.key = k
    · have hfa := State.agent?_of_mem hnd1 ha
      rw [hk] at hfa
      exact Ctx.agentRule_post _ k a hfa hw
    · obtain ⟨a0, ha0, hkey, heq⟩ := ((c.markOwed_others k).trans ((c.markOwed k).agentRule_others k)).mem_right ha
      have ha0' : a = a0 := heq (by rw [← hkey]; exact hk)
      subst ha0'
      have hiss : ((c.markOwed k).agentRule k).s.issues = c.s.issues :=
        rf_issues ((Ctx.rf_agentRule _ k).trans (Ctx.rf_markOwed c k))
      rw [wanted_congr hiss hsr.paused]
      exact h a ha0 (by simp [hk, hks]) hw

/-! ## The line grants wanted agents -/

def SV (c : Ctx) : Prop := ∀ x ∈ c.out, x.kind = EffectStartSession → c.s.startedWanted x.startSession.agent

theorem SV.of_SR {c d : Ctx} (hv : SV c) (h : SR c d) (hq : sq d = sq c) : SV d := by
  intro x hx hk
  have hx' : x ∈ c.out := by
    have : x ∈ d.out.filter isStart := List.mem_filter.2 ⟨hx, by simp [isStart, hk]⟩
    rw [show d.out.filter isStart = c.out.filter isStart from hq] at this
    exact (List.mem_filter.1 this).1
  obtain ⟨a, ha, hka, hwa⟩ := hv x hx' hk
  obtain ⟨a', ha', hk', hw'⟩ := h.wanted ha hwa
  exact ⟨a', ha', hk'.trans hka, hw'⟩

theorem mem_sortBy {α : Type} {lt : α → α → Bool} : ∀ {l : List α} {y : α}, y ∈ sortBy lt l ↔ y ∈ l
  | [], _ => by simp [sortBy]
  | x :: xs, y => by
    simp only [sortBy]
    rw [mem_insertBy, mem_sortBy, List.mem_cons]

theorem nodup_sortBy {α : Type} {key : α → String} {lt : α → α → Bool} :
    ∀ {l : List α}, (l.map key).Nodup → ((sortBy lt l).map key).Nodup
  | [], _ => by simp [sortBy]
  | x :: xs, h => by
    rw [List.map_cons, List.nodup_cons] at h
    simp only [sortBy]
    refine nodup_insertBy ?_ (nodup_sortBy h.2)
    intro hk
    obtain ⟨y, hy, hyk⟩ := List.mem_map.1 hk
    exact h.1 (hyk ▸ List.mem_map_of_mem (mem_sortBy.1 hy))

theorem nodup_filter_map {α : Type} {key : α → String} (p : α → Bool) :
    ∀ {l : List α}, (l.map key).Nodup → ((l.filter p).map key).Nodup
  | [], _ => by simp
  | x :: xs, h => by
    rw [List.map_cons, List.nodup_cons] at h
    rw [List.filter_cons]
    split
    · rw [List.map_cons, List.nodup_cons]
      refine ⟨fun hk => h.1 ?_, nodup_filter_map p h.2⟩
      obtain ⟨y, hy, hyk⟩ := List.mem_map.1 hk
      exact hyk ▸ List.mem_map_of_mem (List.mem_filter.1 hy).1
    · exact nodup_filter_map p h.2

/-- What the line keeps while it grants the waiting agents `rem` not yet reached. -/
def LI (c : Ctx) (cb : Ctx × Bool) (rem : List String) : Prop :=
  SR c cb.1 ∧ (cb.1.s.agents.map (·.key)).Nodup ∧ SV cb.1 ∧ rem.Nodup ∧
    ∀ k ∈ rem, ∃ a ∈ cb.1.s.agents, a.key = k ∧ a.proc = ProcWaiting ∧ cb.1.s.wanted a = true

theorem LI.grant {c d : Ctx} {k : String} {rem : List String} (h : LI c (d, false) (k :: rem)) :
    LI c (d.grant k, false) rem := by
  obtain ⟨hsr, hnd, hsv, hrn, hrem⟩ := h
  obtain ⟨hg, hst, hot⟩ := d.grant_spec k hnd
  obtain ⟨a, ha, hka, -, hwa⟩ := hrem k (List.mem_cons_self ..)
  rw [List.nodup_cons] at hrn
  refine ⟨hsr.trans hg, by rw [keys_of_SR hg]; exact hnd, ?_, hrn.2, ?_⟩
  · intro x hx hk
    rcases hst x hx hk with hx | hx
    · obtain ⟨b, hb, hkb, hwb⟩ := hsv x hx hk
      obtain ⟨b', hb', hk', hw'⟩ := hg.wanted hb hwb
      exact ⟨b', hb', hk'.trans hkb, hw'⟩
    · obtain ⟨a', ha', hk', hw'⟩ := hg.wanted ha hwa
      exact ⟨a', ha', hk'.trans (hka.trans hx.symm), hw'⟩
  · intro k' hk'
    obtain ⟨b, hb, hkb, hpb, hwb⟩ := hrem k' (List.mem_cons_of_mem _ hk')
    obtain ⟨b', hb', hbb⟩ := hot.mem_left hb
    have hne : b.key ≠ k := fun he => hrn.1 (he ▸ hkb ▸ hk')
    rw [hbb hne] at hb'
    exact ⟨b, hb', hkb, hpb, wanted_mono (RW.refl b) hg.paused (issueOf_IR hg.is rfl) hwb⟩

theorem LI.same {c : Ctx} {cb cb' : Ctx × Bool} {k : String} {rem : List String} (h : LI c cb (k :: rem))
    (he : cb'.1 = cb.1) : LI c cb' rem := by
  obtain ⟨hsr, hnd, hsv, hrn, hrem⟩ := h
  unfold LI
  rw [he]
  exact ⟨hsr, hnd, hsv, (List.nodup_cons.1 hrn).2, fun k' hk' => hrem k' (List.mem_cons_of_mem _ hk')⟩

theorem LI.rate {c d : Ctx} {hb : Bool} {rem : List String} (h : LI c (d, hb) rem) (t : Core.Time) :
    LI c (d.setS { d.s with rateTAT := t }, false) rem := by
  obtain ⟨hsr, hnd, hsv, hrn, hrem⟩ := h
  have hs : SR d (d.setS { d.s with rateTAT := t }) := SR.setS (SR.refl d) _ rfl rfl rfl
  exact ⟨hsr.trans hs, hnd, hsv.of_SR hs rfl, hrn, hrem⟩

theorem Ctx.line_SV (c : Ctx) (hnd : (c.s.agents.map (·.key)).Nodup) (hww : WW c) (hsv : SV c) :
    SR c c.line ∧ (c.line.s.agents.map (·.key)).Nodup ∧ SV c.line := by
  unfold Ctx.line
  generalize hws : (sortBy c.s.lineLt (c.s.agents.filter (·.proc == ProcWaiting))).map (·.key) = ws
  have h0 : LI c (c, false) ws := by
    refine ⟨SR.refl c, hnd, hsv, hws ▸ nodup_sortBy (nodup_filter_map _ hnd), fun k hk => ?_⟩
    rw [← hws] at hk
    obtain ⟨a, ha, rfl⟩ := List.mem_map.1 hk
    obtain ⟨ha', hpa⟩ := List.mem_filter.1 (mem_sortBy.1 ha)
    have hw : a.proc = ProcWaiting := by simpa using hpa
    exact ⟨a, ha', rfl, hw, hww a ha' hw⟩
  suffices key : ∀ (rem : List String) (cb : Ctx × Bool), LI c cb rem → LI c (rem.foldl (fun (cb : Ctx × Bool) k =>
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
        else (c.grant k, heldBack)) cb) [] by
    obtain ⟨h1, h2, h3, -, -⟩ := key ws (c, false) h0
    exact ⟨h1, h2, h3⟩
  intro rem
  induction rem with
  | nil => intro cb h; exact h
  | cons k rem ih =>
    intro cb h
    rw [List.foldl_cons]
    apply ih
    obtain ⟨d, hb⟩ := cb
    try dsimp only
    split
    · exact h.same rfl
    · try dsimp only
      split
      · exact h.same rfl
      · split
        · split
          · exact h.same rfl
          · try dsimp only
            split
            · exact h.same rfl
            · rename_i hhb _
              simp only [Bool.not_eq_true] at hhb
              subst hhb
              exact (LI.rate h _).grant
        · have h' : LI c (d, false) (k :: rem) := by
            obtain ⟨h1, h2, h3, h4, h5⟩ := h; exact ⟨h1, h2, h3, h4, h5⟩
          exact h'.grant

/-! ## The settle loop and the step -/

theorem SV.reconcile {c : Ctx} (hnd : (c.s.agents.map (·.key)).Nodup) (hv : SV c) :
    (c.reconcile.s.agents.map (·.key)).Nodup ∧ SV c.reconcile := by
  unfold Ctx.reconcile
  dsimp only
  have h1 := foldl_inv (P := SR c) (fun d k h => SR.opStep h k) (c.s.issues.map (·.key)) c (SR.refl c)
  have q1 := sq_foldl _ (fun d k => Ctx.sq_opStep d k) (c.s.issues.map (·.key)) c
  generalize (c.s.issues.map (·.key)).foldl Ctx.opStep c = c1 at h1 q1
  have h2 := h1.openReplacements
  have q2 := (Ctx.sq_openReplacements c1).trans q1
  generalize c1.openReplacements = c2 at h2 q2
  have hnd2 : (c2.s.agents.map (·.key)).Nodup := by rw [keys_of_SR h2]; exact hnd
  have hww := agentFold_WW (c2.s.agents.map (·.key)) c2 hnd2 fun a ha hk => absurd (List.mem_map_of_mem ha) hk
  have h3 := foldl_inv (P := SR c) (fun d k h => SR.agentRule (SR.markOwed h k) k) (c2.s.agents.map (·.key)) c2 h2
  have q3 := (sq_foldl (fun c k => (c.markOwed k).agentRule k) (fun d k => by simp only [Ctx.sq_agentRule,
    Ctx.sq_markOwed]) (c2.s.agents.map (·.key)) c2).trans q2
  generalize (c2.s.agents.map (·.key)).foldl (fun c k => (c.markOwed k).agentRule k) c2 = c3 at h3 q3 hww
  have hnd3 : (c3.s.agents.map (·.key)).Nodup := by rw [keys_of_SR h3]; exact hnd
  obtain ⟨h4, hnd4, hv4⟩ := c3.line_SV hnd3 hww (hv.of_SR h3 q3)
  have h5 : SR c3.line c3.line.wakeDue := SR.wakeDue (SR.refl _)
  exact ⟨by rw [keys_of_SR h5]; exact hnd4, hv4.of_SR h5 (Ctx.sq_wakeDue _)⟩

theorem SV.settle : ∀ (n : Nat) {c : Ctx}, (c.s.agents.map (·.key)).Nodup → SV c →
    ((Ctx.settle n c).s.agents.map (·.key)).Nodup ∧ SV (Ctx.settle n c)
  | 0, _, hnd, hv => ⟨hnd, hv⟩
  | n + 1, c, hnd, hv => by
    unfold Ctx.settle
    dsimp only
    have hr := SV.reconcile hnd hv
    split
    · exact hr
    · exact SV.settle n hr.1 hr.2

/-- The step's result is the settle loop's, after the facts and the alarm. -/
theorem step_settle (l : Limits) (s : State) (e : Event) : ∃ c0 c : Ctx, step l s e = (c.s, c.out) ∧
    c0 = (({ l, s := { s with now := max s.now e.at } } : Ctx).expire).apply e ∧
    ∃ n, SR (Ctx.settle n c0) c ∧ sq c = sq (Ctx.settle n c0) :=
  ⟨_, _, rfl, rfl, _, SR.updateAlarm (SR.tellFacts (SR.refl _)), (Ctx.sq_updateAlarm _).trans (Ctx.sq_tellFacts _)⟩

theorem relaunch_started_wanted (l : Limits) (s : State) (e : Event) (hr : Reach step l s) :
    ∀ x ∈ (step l s e).2, x.kind = EffectStartSession → (step l s e).1.startedWanted x.startSession.agent := by
  obtain ⟨-, -, -, has, -, -, -⟩ := c5_step l s e (nodup_of_reach l hr)
  obtain ⟨c0, c, heq, hc0, n, hsr, hsq⟩ := step_settle l s e
  have hnd0 : (c0.s.agents.map (·.key)).Nodup := by rw [hc0]; exact has.apply.1.nd
  have hv0 : SV c0 := by
    intro x hx hk
    have : x ∈ sq c0 := List.mem_filter.2 ⟨hx, by simp [isStart, hk]⟩
    rw [hc0, Ctx.sq_apply, Ctx.sq_expire] at this
    simp [sq] at this
  have hv := (SV.settle n hnd0 hv0).2.of_SR hsr hsq
  rw [heq]
  exact hv

end Sessions
