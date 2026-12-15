import Cores.Sessions.Proofs.C5Required

/-!
# `c5_step_rules`

The settle loop keeps `HP`: its wakes close only due waits, which `WV` admits. It keeps every Open,
Close and Moot the handler emitted, and a wait the handler kept open stays stored or is closed. The
facts and the alarm keep `wq`. So `HP` holds at the end of every step, `WKs` of every reachable
state, and each clause of `C5WaitsStep` follows from `HP` at the step's end or from what the handler
emitted; the Opens' shape, their count at a declaration, their episodes and the counter are
`c5_step`'s and `episodes_step`'s.
-/

namespace Sessions.C5R

variable {s : State} {e : Event} {T : Core.Time}

def KeepW (c d : Ctx) : Prop := ∀ x ∈ c.out, isW x = true → x ∈ d.out

theorem KeepW.refl (c : Ctx) : KeepW c c := fun _ h _ => h
theorem KeepW.trans {c d f : Ctx} (h₁ : KeepW c d) (h₂ : KeepW d f) : KeepW c f :=
  fun x hx hw => h₂ x (h₁ x hx hw) hw
theorem KeepW.of_grow {c d : Ctx} (h : Grow c d) : KeepW c d := fun x hx _ => h x hx
theorem KeepW.of_wq {c d : Ctx} (h : wq d = wq c) : KeepW c d := fun x hx hw => by
  have hf : d.out.filter isW = c.out.filter isW := congrArg (·.2.2.2.1) h
  have : x ∈ c.out.filter isW := List.mem_filter.2 ⟨hx, hw⟩
  rw [← hf] at this
  exact (List.mem_filter.1 this).1

theorem opens_keep {c d : Ctx} (h : KeepW c d) : ∀ y ∈ opens c.out, y ∈ opens d.out := fun y hy => by
  have hm := List.mem_filter.1 hy
  have hk : y.kind = EffectOpen := by simpa using hm.2
  exact List.mem_filter.2 ⟨h y hm.1 (by simp [isW, hk]), hm.2⟩

theorem waits_of_wq {c c' : Ctx} (h : wq c' = wq c) : c'.s.waits = c.s.waits := congrArg (·.1) h

def KC (u : Wait) (d : Ctx) : Prop :=
  u ∈ d.s.waits ∨ ∃ x ∈ d.out, x.kind = EffectClose ∧ x.close.subject = waitSubject u ∧ x.close.episode = u.episode

theorem KC.of_keep {u : Wait} {c d : Ctx} (hw : d.s.waits = c.s.waits) (hk : KeepW c d) : KC u c → KC u d
  | .inl h => .inl (hw ▸ h)
  | .inr ⟨x, hx, h1, h2⟩ => .inr ⟨x, hk x hx (by simp [isW, h1]), h1, h2⟩

/-! ## The wakes of the due waits -/

theorem wakeC_keeps' (c : Ctx) (v w : Wait) (hw : w ∈ c.s.waits) (hne : ¬ (w.agent = v.agent ∧ w.id = v.id)) :
    w ∈ (c.wakeC v).s.waits := by
  have hf : (!(w.agent == v.agent && w.id == v.id)) = true := by
    by_cases h1 : w.agent = v.agent <;> by_cases h2 : w.id = v.id <;> simp_all
  rw [Ctx.wakeC_eq]
  split
  · have h0 : (c.wakeFrom v).s.waits = c.s.waits := by unfold Ctx.wakeFrom; split <;> rfl
    unfold Ctx.endWait Ctx.removeWait
    dsimp only
    split
    all_goals
      refine List.mem_filter.2 ⟨?_, hf⟩
      simp only [Ctx.emit__s, h0]
      exact hw
  · exact hw

theorem wakeDue_agents (c : Ctx) : c.wakeDue.s.agents = c.s.agents := by
  unfold Ctx.wakeDue
  refine foldl_inv_mem (P := fun d : Ctx => d.s.agents = c.s.agents) _ (fun d w _ hd => ?_) c rfl
  try dsimp only
  split
  · exact (congrArg (·.1) (ip_wakeC d w)).trans hd
  · exact hd

theorem Grow.wakeDue (c : Ctx) : Grow c c.wakeDue := by
  unfold Ctx.wakeDue
  refine foldl_inv_mem (P := fun d : Ctx => Grow c d) _ (fun d w _ hd => ?_) c (Grow.refl c)
  try dsimp only
  split
  · exact hd.trans (Grow.wakeC d w)
  · exact hd

theorem HP.wakeDue {c : Ctx} (h : HP s e T c) : HP s e T c.wakeDue := by
  unfold Ctx.wakeDue
  refine foldl_inv_mem' (P := fun d : Ctx => HP s e T d ∧ Grow c d) (Q := fun d => HP s e T d) c.s.waits ?_ c
    ⟨h, Grow.refl c⟩ fun _ h => h.1
  intro d w hw ⟨hd, hg⟩
  try dsimp only
  split
  · rename_i hdue
    refine ⟨hd.wakeC fun hep => ?_, hg.trans (Grow.wakeC d w)⟩
    have hwo := h.gv.wv w hw
    refine ⟨rfl, ?_, .inr (.inr ⟨rfl, hwo.1 hdue hep⟩)⟩
    rcases hwo.2.1 hep with ⟨w0, hw0, ha, hi, he, -⟩ | ⟨y, hy, h1, h2, -⟩
    · exact .inl ⟨w0, hw0, by simp only [waitSubject, ha, hi], he⟩
    · exact .inr ⟨y, opens_keep (KeepW.of_grow hg) y hy, h1, h2⟩
  · exact ⟨hd, hg⟩

theorem KC.wakeDue {c : Ctx} {u : Wait} (hnd : (c.s.waits.map (·.agent)).Nodup) (hep : u.episode ≠ 0)
    (h : KC u c) : KC u c.wakeDue := by
  unfold Ctx.wakeDue
  refine foldl_inv_mem' (P := fun d : Ctx => KC u d ∧ ∀ x ∈ d.s.waits, x ∈ c.s.waits) (Q := KC u) c.s.waits ?_ c
    ⟨h, fun _ h => h⟩ fun _ h => h.1
  intro d w hw ⟨hk, hsub⟩
  try dsimp only
  split
  · refine ⟨?_, fun x hx => hsub x (Ctx.wakeC_waits d w x hx)⟩
    rcases hk with hu | ⟨x, hx, h1⟩
    · by_cases hrm : u.agent = w.agent ∧ u.id = w.id
      · by_cases hb : d.wakeB w = true
        · have huw : u = w := wait_unique hnd (hsub u hu) hw hrm.1
          subst huw
          obtain ⟨x, hx, hk, hc⟩ := wakeC_closes hb hep
          exact .inr ⟨x, hx, hk, by rw [hc], by rw [hc]⟩
        · show KC u (d.wakeC w)
          rw [wakeC_of_not hb]; exact .inl hu
      · exact .inl (wakeC_keeps' d w u hu hrm)
    · exact .inr ⟨x, Grow.wakeC d w x hx, h1⟩
  · exact ⟨hk, hsub⟩

/-! ## The settle loop -/

theorem reconcile_rules {c : Ctx} (h : HP s e T c) (hnd : (c.s.agents.map (·.key)).Nodup) :
    HP s e T c.reconcile ∧ KeepW c c.reconcile ∧ (∀ u, u.episode ≠ 0 → KC u c → KC u c.reconcile) ∧
      c.reconcile.s.agents.map (·.key) = c.s.agents.map (·.key) := by
  unfold Ctx.reconcile
  dsimp only
  have h1 := wq_foldl _ (fun c k => Ctx.wq_opStep c k) (c.s.issues.map (·.key)) c
  generalize (c.s.issues.map (·.key)).foldl Ctx.opStep c = c1 at h1
  have h2 := (Ctx.wq_openReplacements c1).trans h1
  generalize c1.openReplacements = c2 at h2
  have h3 := (wq_foldl (fun c k => (c.markOwed k).agentRule k)
    (fun c k => by simp only [Ctx.wq_agentRule, Ctx.wq_markOwed]) (c2.s.agents.map (·.key)) c2).trans h2
  generalize (c2.s.agents.map (·.key)).foldl (fun c k => (c.markOwed k).agentRule k) c2 = c3 at h3
  have h4 := (Ctx.wq_line c3 (by rw [keys_of_wq h3]; exact hnd)).trans h3
  generalize c3.line = c4 at h4
  have hp4 := h.of_wq h4
  have hw4 : c4.s.waits = c.s.waits := congrArg (·.1) h4
  refine ⟨hp4.wakeDue, (KeepW.of_wq h4).trans (KeepW.of_grow (Grow.wakeDue _)), fun u hu hk => ?_, ?_⟩
  · exact KC.wakeDue hp4.wk.1 hu (KC.of_keep hw4 (KeepW.of_wq h4) hk)
  · rw [wakeDue_agents, keys_of_wq h4]

theorem settle_rules : ∀ (n : Nat) (c : Ctx), (c.s.agents.map (·.key)).Nodup → HP s e T c →
    HP s e T (Ctx.settle n c) ∧ KeepW c (Ctx.settle n c) ∧
      ∀ u, u.episode ≠ 0 → KC u c → KC u (Ctx.settle n c)
  | 0, c, _, h => ⟨h, KeepW.refl c, fun _ _ hk => hk⟩
  | n + 1, c, hnd, h => by
    unfold Ctx.settle
    dsimp only
    obtain ⟨hr, hkr, hkc, hkeys⟩ := reconcile_rules h hnd
    split
    · exact ⟨hr, hkr, hkc⟩
    · obtain ⟨h2, hk2, hc2⟩ := settle_rules n c.reconcile (by rw [hkeys]; exact hnd) hr
      exact ⟨h2, hkr.trans hk2, fun u hu hk => hc2 u hu (hkc u hu hk)⟩

/-! ## The step -/

/-- The step's contexts: `s` at the event's time after its deadlines, after the event's handler, and
at the step's end. -/
abbrev atStart (l : Limits) (s : State) (e : Event) : Ctx := ({ l, s := { s with now := max s.now e.at } } : Ctx).expire
abbrev atHandler (l : Limits) (s : State) (e : Event) : Ctx := (atStart l s e).apply e
abbrev atEnd (l : Limits) (s : State) (e : Event) : Ctx :=
  (Ctx.settle (3 * (atHandler l s e).s.agents.length + 2 * (atHandler l s e).s.issues.length + 2)
    (atHandler l s e)).tellFacts.updateAlarm

theorem step_atEnd (l : Limits) (s : State) (e : Event) : step l s e = ((atEnd l s e).s, (atEnd l s e).out) := rfl

theorem start_atStart (l : Limits) (s : State) (e : Event) (hwk : WKs s) :
    Start s e (max s.now e.at) (atStart l s e) := by
  let ci : Ctx := { l, s := { s with now := max s.now e.at } }
  have hq : wq ci.expire = wq ci := Ctx.wq_expire ci
  obtain ⟨hp, hi⟩ := Ctx.pz_expire ci
  have hw : ci.expire.s.waits = s.waits := congrArg (·.1) hq
  have hout : ci.expire.out.filter isW = [] := congrArg (·.2.2.2.1) hq
  have hag : agIss ci.expire.s = agIss s := congrArg (·.2.2.2.2.1) hq
  have hnow : ci.expire.s.now = max s.now e.at := congrArg (·.2.2.1) hq
  refine ⟨⟨⟨fun x hx hk => ?_, fun x hx hk => ?_, ?_⟩, ?_, hnow⟩, hw, hout, hag, hi, hp⟩
  · have := (mem_filterW (.inr (.inl hk))).2 hx
    rw [hout] at this; cases this
  · have := (mem_filterW (.inr (.inr hk))).2 hx
    rw [hout] at this; cases this
  · rw [hw]; exact WV.base _
  · exact hwk.of (by rw [hw]; exact WL.refl _) (by rw [keys_of_agIss hag]; exact fun _ h => h)

theorem end_rules (l : Limits) (s : State) (e : Event) (hnd : (s.agents.map (·.key)).Nodup) (hwk : WKs s) :
    HP s e (max s.now e.at) (atEnd l s e) ∧ KeepW (atHandler l s e) (atEnd l s e) ∧
      ∀ u, u.episode ≠ 0 → KC u (atHandler l s e) → KC u (atEnd l s e) := by
  obtain ⟨-, -, -, has, -, -, -⟩ := c5_step l s e hnd
  have hH := (start_atStart l s e hwk).apply
  obtain ⟨hS, hkS, hcS⟩ := settle_rules (3 * (atHandler l s e).s.agents.length +
    2 * (atHandler l s e).s.issues.length + 2) (atHandler l s e) has.apply.1.nd hH
  have hT := (Ctx.wq_updateAlarm _).trans (Ctx.wq_tellFacts
    (Ctx.settle (3 * (atHandler l s e).s.agents.length + 2 * (atHandler l s e).s.issues.length + 2)
      (atHandler l s e)))
  exact ⟨hS.of_wq hT, hkS.trans (KeepW.of_wq hT),
    fun u hu hk => KC.of_keep (waits_of_wq hT) (KeepW.of_wq hT) (hcS u hu hk)⟩

theorem wk_of_reach (l : Limits) : ∀ {s : State}, Reach step l s → WKs s
  | _, .init => ⟨List.nodup_nil, fun _ h => absurd h List.not_mem_nil, fun _ h => absurd h List.not_mem_nil⟩
  | _, @Reach.step _ _ s e h => by
    rw [step_atEnd]
    dsimp only
    exact (end_rules l s e (nodup_of_reach l h) (wk_of_reach l h)).1.wk

theorem rules_atEnd (l : Limits) (s : State) (e : Event) (hnd : (s.agents.map (·.key)).Nodup) (hwk : WKs s) :
    C5WaitsStep s e ((atEnd l s e).s, (atEnd l s e).out) := by
  have hS := start_atStart l s e hwk
  obtain ⟨hE, hkE, hcE⟩ := end_rules l s e hnd hwk
  obtain ⟨-, -, -, has, -, -, -⟩ := c5_step l s e hnd
  have hA := has.apply
  have hG := GW.settle (3 * (atHandler l s e).s.agents.length + 2 * (atHandler l s e).s.issues.length + 2) hA.1
  have hT := (Ctx.wq_updateAlarm _).trans (Ctx.wq_tellFacts
    (Ctx.settle (3 * (atHandler l s e).s.agents.length + 2 * (atHandler l s e).s.issues.length + 2)
      (atHandler l s e)))
  have gE : GW s e (atEnd l s e) := hG.1.of_wq hT
  have hopE : opens (atEnd l s e).out = opens ((atStart l s e).apply e).out := (opens_of_wq hT).trans hG.2
  have hkeep : ∀ x ∈ ((atStart l s e).apply e).out, isW x = true → x ∈ (atEnd l s e).out := hkE
  unfold C5WaitsStep
  dsimp only
  refine ⟨fun x hx hk => gE.opn x hx hk, fun he hfor hsl hsome => ?_, by rw [hopE]; exact hA.2,
    fun x hx hk => hE.gv.cls x hx hk, fun x hx hk => hE.gv.mt x hx hk, fun w hw hro => ?_,
    fun he hfor hsl w hw hwa hep => ?_, fun he hc hag w hw hn hep => ?_, fun w hw hep hwd hag => ?_,
    fun he hk w hw hs hwe hep => ?_, fun w hw hep => (hE.gv.wv w hw).2.1 hep, fun w hw hd => ?_⟩
  · have hwd := has.waitDeclared he rfl
    rw [hopE, Ctx.apply_waitDeclared _ _ he]
    refine hwd.2.2 hfor hsl ?_
    obtain ⟨hp, hi⟩ := Ctx.pz_expire ({ l, s := { s with now := max s.now e.at } } : Ctx)
    rw [notHeld_congr _ (agentIssue_congr has.ag _) hi hp]
    exact hsome
  · obtain ⟨x, hx, h1, h2⟩ := hS.reopens w hw hro
    exact ⟨x, opens_keep hkE x hx, h1, h2⟩
  · obtain ⟨x, hx, hk, hc⟩ := hS.newWait he hfor hsl w hw hwa hep
    exact ⟨x, hkeep x hx (by simp [isW, hk]), hk, hc⟩
  · obtain ⟨x, hx, hk, hc'⟩ := hS.endedCloses he hc hag w hw hn hep
    exact ⟨x, hkeep x hx (by simp [isW, hk]), hk, hc'⟩
  · obtain ⟨x, hx, hk, h1⟩ := hS.moots w hw hep hwd hag
    exact ⟨x, hkeep x hx (by simp [isW, hk]), hk, h1⟩
  · rcases hS.workPointKeeps he hk w hw hs hwe hep with ⟨x, hx, hxk, h1⟩ | ⟨w', hw', ha, hi, hep', hd⟩
    · exact .inl ⟨x, hkeep x hx (by simp [isW, hxk]), hxk, h1⟩
    · rcases hcE w' (by rw [hep']; exact hep) (.inl hw') with h' | ⟨x, hx, hxk, h1, h2⟩
      · exact .inr ⟨w', h', ha, hi, hep', hd⟩
      · refine .inl ⟨x, hx, hxk, ?_, h2.trans hep'⟩
        rw [h1]; simp only [waitSubject, ha, hi]
  · rcases (hE.gv.wv w hw).2.2 hd with h' | h' | h'
    · exact .inl h'
    · exact .inr (.inl (by rw [hE.now]; exact h'))
    · exact .inr (.inr h')

end Sessions.C5R

namespace Sessions

theorem c5_step_rules : ∀ l s e, Reach step l s → C5WaitsStep s e (step l s e) ∧
    ∃ n : Nat, (opens (step l s e).2).length ≤ n ∧ (step l s e).1.lastEpisode = s.lastEpisode + n.toInt64 := by
  intro l s e hr
  have hnd := nodup_of_reach l hr
  obtain ⟨n, hn1, hn2⟩ := episodes_step l s e hnd
  refine ⟨?_, n, hn1, hn2⟩
  rw [C5R.step_atEnd]
  exact C5R.rules_atEnd l s e hnd (C5R.wk_of_reach l hr)

/-- info: 'Sessions.c5_step_rules' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.c5_step_rules

end Sessions
