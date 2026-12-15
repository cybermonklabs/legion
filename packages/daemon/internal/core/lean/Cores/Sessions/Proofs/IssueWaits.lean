import Cores.Sessions.Proofs.C5Rules
import Cores.Sessions.Proofs.Grow

/-!
# `no_wait_outlives_its_issue` and `blocked_declare_opens_nothing`

The settle loop stores no wait: it keeps each agent's key and issue, and each wait it keeps was stored
before it; a wait no due wake names stays. So what the event's handler leaves of the waits is what the
step leaves, and the handler is where the two statements are decided: `endWaitsAtClose` at a move to
closed, and `waitDeclared` with its `opens` test.
-/

namespace Sessions

/-! ## What the settle loop does to the waits -/

theorem wakeDue_waits (c : Ctx) : ∀ x ∈ c.wakeDue.s.waits, x ∈ c.s.waits := by
  unfold Ctx.wakeDue
  refine foldl_inv_mem (P := fun d : Ctx => ∀ x ∈ d.s.waits, x ∈ c.s.waits) _ (fun d w _ hd => ?_) c
    (fun _ h => h)
  try dsimp only
  split
  · exact fun x hx => hd x (Ctx.wakeC_waits d w x hx)
  · exact hd

/-- A wake ends only the wait of its own agent and id. -/
theorem Ctx.wakeC_keeps (c : Ctx) (v w : Wait) (hw : w ∈ c.s.waits) (hne : ¬ (w.agent = v.agent ∧ w.id = v.id)) :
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

/-- A wait that is not due, the only one of its agent, outlasts the due wakes. -/
theorem wakeDue_keeps (c : Ctx) (w : Wait) (hw : w ∈ c.s.waits) (hdue : w.due = false)
    (hu : ∀ v ∈ c.s.waits, v.agent = w.agent → v = w) : w ∈ c.wakeDue.s.waits := by
  unfold Ctx.wakeDue
  refine foldl_inv_mem (P := fun d : Ctx => w ∈ d.s.waits) _ (fun d v hv hd => ?_) c hw
  try dsimp only
  split
  · rename_i hvd
    refine Ctx.wakeC_keeps d v w hd fun ⟨ha, _⟩ => ?_
    rw [hu v hv ha.symm, hdue] at hvd
    cases hvd
  · exact hd

/-- Through `reconcile`, each wait was stored before it, each agent keeps its key and issue, and a
wait that is not due and the only one of its agent stays. -/
theorem reconcile_waits (c : Ctx) (hnd : ND c) :
    (∀ x ∈ c.reconcile.s.waits, x ∈ c.s.waits) ∧ agIss c.reconcile.s = agIss c.s ∧
      ∀ w ∈ c.s.waits, w.due = false → (∀ v ∈ c.s.waits, v.agent = w.agent → v = w) →
        w ∈ c.reconcile.s.waits := by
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
  have hw : c4.s.waits = c.s.waits := congrArg (·.1) h4
  have ha : agIss c4.s = agIss c.s := congrArg (fun p => p.2.2.2.2.1) h4
  refine ⟨fun x hx => hw ▸ wakeDue_waits c4 x hx, ?_, fun w hwm hdue hu => ?_⟩
  · rw [show agIss c4.wakeDue.s = agIss c4.s from congrArg (·.1) (Ctx.ahq_wakeDue c4), ha]
  · exact wakeDue_keeps c4 w (hw ▸ hwm) hdue (hw ▸ hu)

theorem settle_waits : ∀ (n : Nat) (c : Ctx), ND c →
    (∀ x ∈ (Ctx.settle n c).s.waits, x ∈ c.s.waits) ∧ agIss (Ctx.settle n c).s = agIss c.s ∧
      ∀ w ∈ c.s.waits, w.due = false → (∀ v ∈ c.s.waits, v.agent = w.agent → v = w) →
        w ∈ (Ctx.settle n c).s.waits
  | 0, _, _ => ⟨fun _ h => h, rfl, fun _ h _ _ => h⟩
  | n + 1, c, hnd => by
    unfold Ctx.settle
    dsimp only
    obtain ⟨h1w, h1a, h1k⟩ := reconcile_waits c hnd
    split
    · exact ⟨h1w, h1a, h1k⟩
    · have hnd' : ND c.reconcile := by unfold ND; rw [keys_reconcile c hnd]; exact hnd
      obtain ⟨h2w, h2a, h2k⟩ := settle_waits n c.reconcile hnd'
      exact ⟨fun x hx => h1w x (h2w x hx), h2a.trans h1a,
        fun w hw hdue hu => h2k w (h1k w hw hdue hu) hdue fun v hv => hu v (h1w v hv)⟩

/-- What the step keeps of the waits its handler left. -/
theorem stepC_waits (l : Limits) (s : State) (e : Event) (hnd : (s.agents.map (·.key)).Nodup) :
    (∀ x ∈ (stepC l s e).s.waits, x ∈ (startC l s e).s.waits) ∧
      agIss (stepC l s e).s = agIss (startC l s e).s ∧
      ∀ w ∈ (startC l s e).s.waits, w.due = false →
        (∀ v ∈ (startC l s e).s.waits, v.agent = w.agent → v = w) → w ∈ (stepC l s e).s.waits := by
  obtain ⟨hw, ha, hk⟩ := settle_waits (3 * (startC l s e).s.agents.length + 2 * (startC l s e).s.issues.length + 2)
    (startC l s e) (nd_c0 l s e hnd)
  have hq : wq (stepC l s e) = wq (Ctx.settle (3 * (startC l s e).s.agents.length +
      2 * (startC l s e).s.issues.length + 2) (startC l s e)) :=
    (Ctx.wq_updateAlarm _).trans (Ctx.wq_tellFacts _)
  generalize stepC l s e = T at hq ⊢
  generalize Ctx.settle _ (startC l s e) = S at hq hw ha hk
  generalize startC l s e = C at hw ha hk ⊢
  have hqw : T.s.waits = S.s.waits := congrArg (·.1) hq
  have hqa : agIss T.s = agIss S.s := congrArg (fun p => p.2.2.2.2.1) hq
  rw [hqw, hqa]
  exact ⟨hw, ha, hk⟩

/-! ## The state the handler starts from -/

/-- The handler's context: `s` at the event's time, after its deadlines. -/
abbrev startE (l : Limits) (s : State) (e : Event) : Ctx := ({ l, s := { s with now := max s.now e.at } } : Ctx).expire

theorem startE_frame (l : Limits) (s : State) (e : Event) :
    (startE l s e).s.waits = s.waits ∧ agIss (startE l s e).s = agIss s ∧ (startE l s e).s.issues = s.issues ∧
      (startE l s e).s.paused = s.paused := by
  have hq := Ctx.wq_expire ({ l, s := { s with now := max s.now e.at } } : Ctx)
  obtain ⟨hp, hi⟩ := Ctx.pz_expire ({ l, s := { s with now := max s.now e.at } } : Ctx)
  exact ⟨congrArg (·.1) hq, congrArg (fun p => p.2.2.2.2.1) hq, hi, hp⟩

theorem statusOf_congr {s s' : State} (h : s'.issues = s.issues) (k : String) : s'.statusOf k = s.statusOf k := by
  simp only [State.statusOf, State.issue?, h]

theorem any_issue_congr {s s' : State} (h : agIss s' = agIss s) (k i : String) :
    (s'.agent? k).any (·.issue == i) = (s.agent? k).any (·.issue == i) := by
  have := agentIssue_congr h k
  cases h1 : s'.agent? k <;> cases h2 : s.agent? k <;> simp_all

theorem held_any (s : State) (k : String) :
    (s.agent? k).any (fun a => s.blocked a == BlockedBacklog || s.blocked a == BlockedPaused) =
      ((s.agent? k).map (·.issue)).any (fun i => !free s i) := by
  cases s.agent? k with
  | none => rfl
  | some a =>
    simp only [Option.any_some, Option.map_some, ← notHeld_free]
    simp only [bne, Bool.not_and, Bool.not_not]

theorem held_congr {s s' : State} (k : String) (ha : (s'.agent? k).map (·.issue) = (s.agent? k).map (·.issue))
    (hi : s'.issues = s.issues) (hp : s'.paused = s.paused) :
    (s'.agent? k).any (fun a => s'.blocked a == BlockedBacklog || s'.blocked a == BlockedPaused) =
      (s.agent? k).any (fun a => s.blocked a == BlockedBacklog || s.blocked a == BlockedPaused) := by
  rw [held_any, held_any, ha]
  have : free s' = free s := by funext i; simp only [free, State.issue?, hi, hp]
  rw [this]

/-! ## `no_wait_outlives_its_issue` -/

theorem Ctx.og_moot (c : Ctx) (w : Wait) (b : Core.Withdrawal) : OG c (c.moot w b) := by
  unfold Ctx.moot
  split
  · exact (OG.refl c).emit_ _
  · exact OG.refl c

/-- Each wait with an open obligation that the fold withdraws by `b` is mooted by `b`. -/
theorem moot_fold (b : Core.Withdrawal) : ∀ (ws : List Wait) (c : Ctx), ∀ w ∈ ws, w.episode ≠ 0 →
    ∃ x ∈ (ws.foldl (fun c w => c.moot w b) c).out, x.kind = EffectMoot ∧
      x.moot = { kind := KindWait, subject := waitSubject w, episode := w.episode, by_ := b }
  | [], _, _, hw, _ => absurd hw List.not_mem_nil
  | v :: ws, c, w, hw, h0 => by
    rw [List.foldl_cons]
    by_cases hwv : w = v
    · have hm : ∃ x ∈ (c.moot w b).out, x.kind = EffectMoot ∧
          x.moot = { kind := KindWait, subject := waitSubject w, episode := w.episode, by_ := b } := by
        unfold Ctx.moot
        rw [ite_eq_left (by simpa using h0), Ctx.emit__out]
        exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl⟩
      obtain ⟨x, hx, hk, hmx⟩ := hm
      rw [← hwv]
      exact ⟨x, (OG.foldl _ (fun d w => Ctx.og_moot d w b) ws _ (OG.refl _)).mem x hx, hk, hmx⟩
    · exact moot_fold b ws _ w ((List.mem_cons.1 hw).resolve_left hwv) h0

theorem Ctx.moot_fold_frame (b : Core.Withdrawal) : ∀ (ws : List Wait) (c : Ctx),
    (ws.foldl (fun c w => c.moot w b) c).s.waits = c.s.waits ∧
      (ws.foldl (fun c w => c.moot w b) c).s.agents = c.s.agents
  | [], _ => ⟨rfl, rfl⟩
  | v :: ws, c => by
    rw [List.foldl_cons]
    obtain ⟨h1, h2⟩ := Ctx.moot_fold_frame b ws (c.moot v b)
    have hv : (c.moot v b).s.waits = c.s.waits ∧ (c.moot v b).s.agents = c.s.agents := by
      unfold Ctx.moot; split <;> exact ⟨rfl, rfl⟩
    exact ⟨h1.trans hv.1, h2.trans hv.2⟩

/-- `endWaitsAtClose`: the waits of agents `inA` names are dropped, each with an open obligation
mooted by `run_end`; the agents stay. -/
theorem Ctx.endWaitsAtClose_spec (c : Ctx) (inA : Agent → Bool) :
    (c.endWaitsAtClose inA).s.waits = c.s.waits.filter (fun w => !(c.s.agent? w.agent).any inA) ∧
      (c.endWaitsAtClose inA).s.agents = c.s.agents ∧
      ∀ w ∈ c.s.waits, w.episode ≠ 0 → (c.s.agent? w.agent).any inA = true →
        ∃ x ∈ (c.endWaitsAtClose inA).out, x.kind = EffectMoot ∧
          x.moot = { kind := KindWait, subject := waitSubject w, episode := w.episode, by_ := Core.RunEnd } := by
  unfold Ctx.endWaitsAtClose
  dsimp only
  obtain ⟨hw, ha⟩ := Ctx.moot_fold_frame Core.RunEnd (c.s.waits.filter fun w => (c.s.agent? w.agent).any inA) c
  refine ⟨by simp only [Ctx.setS_s, hw], by simp only [Ctx.setS_s, ha], fun w hwm h0 hin => ?_⟩
  exact moot_fold Core.RunEnd _ c w (List.mem_filter.2 ⟨hwm, hin⟩) h0

/-- The handler of a move of an issue to closed. -/
theorem startC_closed (l : Limits) (s : State) (e : Event) (he : e.kind = EventIssueFacts)
    (hcl : e.issueFacts.status = Closed) (hprev : s.statusOf e.issueFacts.issue ≠ Closed) :
    startC l s e = ((startE l s e).issueFactsSet e.issueFacts).endWaitsAtClose
      (fun a => a.issue == e.issueFacts.issue) := by
  have hprev' : (startE l s e).s.statusOf e.issueFacts.issue ≠ Closed := by
    rw [statusOf_congr (startE_frame l s e).2.2.1]; exact hprev
  show (startE l s e).apply e = _
  rw [show (startE l s e).apply e = (startE l s e).issueFacts e.issueFacts by unfold Ctx.apply; simp [he]]
  unfold Ctx.issueFacts
  simp only [State.statusOf] at hprev'
  rw [ite_eq_right (by simp [hcl]), ite_eq_right (by simp [hcl]), ite_eq_left (by simpa [hcl] using hprev')]

theorem no_wait_outlives_its_issue : NoWaitOutlivesItsIssue step := by
  refine ⟨plan_tracked, ?_⟩
  intro l s e hr he hcl hprev
  dsimp only
  have hnd := nodup_of_reach l hr
  rw [step_fst, step_snd]
  obtain ⟨hsw, hsa, -⟩ := stepC_waits l s e hnd
  obtain ⟨hEw, hEa, -, -⟩ := startE_frame l s e
  have hst := startC_closed l s e he hcl hprev
  obtain ⟨hFw, -, -, hFag⟩ := Ctx.issueFactsSet_frame (startE l s e) e.issueFacts
  generalize (startE l s e).issueFactsSet e.issueFacts = cF at hst hFw hFag
  obtain ⟨hCw, hCa, hCm⟩ := Ctx.endWaitsAtClose_spec cF (fun a => a.issue == e.issueFacts.issue)
  have hFa : agIss cF.s = agIss s := by simp only [agIss, hFag]; exact hEa
  refine ⟨fun w hw h0 hin => ?_, fun a ha hai w hw hwa => ?_⟩
  · rw [← any_issue_congr hFa] at hin
    obtain ⟨x, hx, hk, hm⟩ := hCm w (by rw [hFw, hEw]; exact hw) h0 hin
    rw [← hst] at hx
    exact ⟨x, (OG.step l s e).mem x hx, hk, hm⟩
  · have hw0 := hsw w hw
    rw [hst, hCw] at hw0
    have hnot := (List.mem_filter.1 hw0).2
    have hCa' : agIss (cF.endWaitsAtClose fun a => a.issue == e.issueFacts.issue).s = agIss cF.s := by
      simp only [agIss, hCa]
    have hpair : (a.key, a.issue) ∈ agIss cF.s := by
      rw [← hCa', ← hst, ← hsa]
      exact mem_agIss.2 ⟨a, ha, rfl, rfl⟩
    obtain ⟨y, hy, hyk, hyi⟩ := mem_agIss.1 hpair
    have hndF : (cF.s.agents.map (·.key)).Nodup := by
      rw [keys_of_agIss hFa]; exact hnd
    have hfy : cF.s.agent? w.agent = some y := by
      rw [hwa, ← hyk]; exact find?_key (key := Agent.key) hndF hy
    rw [hfy] at hnot
    simp [hyi, hai] at hnot

/-! ## `blocked_declare_opens_nothing` -/

theorem putBy_key {α : Type} {key : α → String} {x y : α} {xs : List α} (hy : y ∈ putBy key x xs)
    (hk : key y = key x) : y = x := by
  rcases mem_putBy hy with h | hxs
  · exact h
  · unfold putBy at hy
    split at hy
    · obtain ⟨y0, -, hy0⟩ := List.mem_map.1 hy
      by_cases hk0 : key y0 = key x
      · simpa [hk0] using hy0.symm
      · simp only [hk0, beq_iff_eq, ↓reduceIte] at hy0
        exact absurd (hy0 ▸ hk) hk0
    · rename_i hnone
      exact absurd (List.any_eq_true.2 ⟨y, hxs, by simp [hk]⟩) hnone

/-- A `wait_declared` while a backlog or a pause holds its agent opens nothing and stores the wait
with episode 0, not due, the only one of its agent. -/
theorem Ctx.waitDeclared_held (c : Ctx) (ev : WaitDeclared) (h0 : opens c.out = []) (hfor : ev.for > 0)
    (hsl : ev.wait.toList.contains '/' = false)
    (hheld : (c.s.agent? ev.agent).any (fun a => c.s.blocked a == BlockedBacklog || c.s.blocked a == BlockedPaused)) :
    opens (c.waitDeclared ev).out = [] ∧
      ∃ w ∈ (c.waitDeclared ev).s.waits, w.agent = ev.agent ∧ w.id = ev.wait ∧ w.episode = 0 ∧ w.due = false ∧
        ∀ v ∈ (c.waitDeclared ev).s.waits, v.agent = w.agent → v = w := by
  have hsome : (c.s.agent? ev.agent).isNone = false := by
    cases h : c.s.agent? ev.agent <;> simp_all
  unfold Ctx.waitDeclared
  rw [ite_eq_right (by simp only [Bool.or_eq_true, decide_eq_true_eq, hsl, Bool.false_eq_true, or_false]; exact Int64.not_le.2 hfor),
    ite_eq_right (by simp [hsome])]
  extract_lets c2 w o
  have hfr2 : c2.s.agents = c.s.agents ∧ c2.s.issues = c.s.issues ∧ c2.s.paused = c.s.paused := by
    simp only [c2]; split
    · exact Ctx.endWait_frame ..
    · exact ⟨rfl, rfl, rfl⟩
  have hop2 : opens c2.out = [] := by
    simp only [c2]; split
    · rw [opens_of_wp (Ctx.wp_endWait ..)]; exact h0
    · exact h0
  have ho : o = false := by
    simp only [o]
    have hh := held_congr (s := c.s) (s' := c2.s) ev.agent (by simp only [State.agent?, hfr2.1]) hfr2.2.1 hfr2.2.2
    rw [← hh] at hheld
    revert hheld
    cases c2.s.agent? ev.agent with
    | none => intro; rfl
    | some a =>
      simp only [Option.any_some]
      cases hb : c2.s.blocked a == BlockedBacklog <;> cases hp : c2.s.blocked a == BlockedPaused <;>
        simp_all [bne]
  rw [ite_eq_right (by simp [ho])]
  dsimp only
  refine ⟨hop2, { w with episode := 0 }, ?_, rfl, rfl, rfl, rfl, fun v hv hva => putBy_key hv hva⟩
  unfold putBy
  split
  · rename_i hany
    obtain ⟨y, hy, hyk⟩ := List.any_eq_true.1 hany
    exact List.mem_map.2 ⟨y, hy, by simp [hyk]⟩
  · exact mem_insertBy.2 (.inl rfl)

theorem blocked_declare_opens_nothing : BlockedDeclareOpensNothing step := by
  refine ⟨plan_tracked, ?_⟩
  intro l s e hr
  dsimp only
  have hnd := nodup_of_reach l hr
  obtain ⟨c0, c, heq, has, hc0, -, hop⟩ := c5_step l s e hnd
  obtain ⟨hEw, hEa, hEi, hEp⟩ := startE_frame l s e
  have hopn : ∀ x ∈ (step l s e).2, x.kind = EffectOpen → opens c0.out ≠ [] := by
    intro x hx hk hnil
    rw [heq] at hx
    have : x ∈ opens c.out := List.mem_filter.2 ⟨hx, by simp [hk]⟩
    rw [hop, hnil] at this
    cases this
  refine ⟨fun he hfor hsl hheld => ?_, fun x hx hk => ?_⟩
  · have hheld' : ((startE l s e).s.agent? e.waitDeclared.agent).any
        (fun a => (startE l s e).s.blocked a == BlockedBacklog || (startE l s e).s.blocked a == BlockedPaused) := by
      rw [held_congr _ (agentIssue_congr hEa _) hEi hEp]; exact hheld
    obtain ⟨hop0, w, hw, hwa, hwi, hwe, hwd, hwu⟩ :=
      Ctx.waitDeclared_held (startE l s e) e.waitDeclared has.opens_nil hfor hsl hheld'
    have hst : startC l s e = (startE l s e).waitDeclared e.waitDeclared := Ctx.apply_waitDeclared _ _ he
    obtain ⟨-, -, hk⟩ := stepC_waits l s e hnd
    rw [← hst] at hw hwu hop0
    refine ⟨?_, w, by rw [step_fst]; exact hk w hw hwd hwu, hwa, hwi, hwe⟩
    rw [heq, hop, hc0]; exact hop0
  · have hne := hopn x hx hk
    obtain ⟨-, -, hcase⟩ := (c5_step_rules l s e hr).1.1 x hx hk
    rcases hcase with ⟨he, -⟩ | ⟨⟨he, hwf⟩ | ⟨he, hpf⟩, -⟩
    · exact .inl he
    · refine .inr (.inl ⟨he, ?_, hwf⟩)
      refine Classical.byContradiction fun hb => ?_
      apply hne
      rw [hc0, show (startE l s e).apply e = (startE l s e).issueFacts e.issueFacts by unfold Ctx.apply; simp [he]]
      have hb' : (startE l s e).s.statusOf e.issueFacts.issue ≠ Backlog := by
        rw [statusOf_congr hEi]; exact hb
      simp only [State.statusOf] at hb'
      unfold Ctx.issueFacts
      rw [ite_eq_right (by simp [hwf]), ite_eq_right (by simp [hb']), ite_eq_right (by simp [hwf])]
      obtain ⟨-, -, ho, -⟩ := Ctx.issueFactsSet_frame (startE l s e) e.issueFacts
      rw [opens_filterW, ho, ← opens_filterW]; exact has.opens_nil
    · refine .inr (.inr ⟨he, ?_, hpf⟩)
      refine Classical.byContradiction fun hp => ?_
      apply hne
      rw [hc0, show (startE l s e).apply e = (startE l s e).pauseSet e.paused by unfold Ctx.apply; simp [he]]
      have hp' : (startE l s e).s.paused = false := by rw [hEp]; simpa using hp
      unfold Ctx.pauseSet
      dsimp only
      rw [ite_eq_right (by simp [hpf]), ite_eq_right (by simp [hp'])]
      exact has.opens_nil

end Sessions
