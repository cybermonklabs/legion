import Cores.Sessions.Proofs.LineGrant

/-!
# The line through the rounds of the settle loop

A round keeps `JL` and `PV`: its operations and replacements by `FR`, the agents' rules by `AF`,
the line by `LV`, the wakes by `FR`. The first round makes `JL` true: its operations leave no
stopping operation that comes back without a stopping agent, nor one that does not come back with a
live agent of its issue.
-/

namespace Sessions

attribute [local simp] ProcDown ProcWaiting ProcLaunching ProcBooting ProcRegistered ProcReady ProcStopping ProcFailed

section rounds
variable {l : Limits} {s : State} {c0 : Ctx}

theorem JP.line {cj : Ctx} (hj : JL l s c0 cj) (hp : PV l s cj) (hls : LS l cj) :
    JL l s c0 cj.line ∧ PV l s cj.line := by
  have hl : cj.l = l := hj.si.lim
  have h0 : LV l s c0 cj (cj, false) ((lineList cj).map (·.key)) := by
    refine ⟨hj, hp, hls, ⟨rfl, rfl, rfl⟩, fun y hy _ => hy, fun y hy _ => hy,
      nodup_sortBy (nodup_filter_map _ hj.nd), hj.nd, ⟨[], rfl⟩, fun y hy hw hr => absurd ?_ hr⟩
    exact List.mem_map_of_mem (mem_sortBy.2 (List.mem_filter.2 ⟨hy, by simp [hw]⟩))
  unfold Ctx.line
  suffices key : ∀ (rem : List String) (cb : Ctx × Bool), LV l s c0 cj cb rem →
      LV l s c0 cj (rem.foldl (fun (cb : Ctx × Bool) k =>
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
    have := key _ _ h0
    exact ⟨this.jl, this.pv⟩
  intro rem
  induction rem with
  | nil => intro cb h; exact h
  | cons k rem ih =>
    intro cb h
    rw [List.foldl_cons]
    apply ih
    obtain ⟨d, hb⟩ := cb
    have hld : d.l = l := h.jl.si.lim
    have huq : ∀ {a a' : Agent}, d.s.agent? k = some a → a' ∈ d.s.agents → a'.key = k → a' = a :=
      fun hfa ha' hk => State.agent?_unique h.jl.nd hfa ha' hk
    try dsimp only
    split
    · rename_i hn
      refine h.skip (fun a ha hak _ => absurd (hak ▸ State.agent?_of_mem h.jl.nd ha) ?_) id
      rw [hn]; simp
    · rename_i a hfa
      try dsimp only
      split
      · rename_i hg
        refine h.skip (fun a' ha' hak _ => ?_) id
        rw [huq hfa ha' hak]
        simp only [Bool.and_eq_true] at hg
        exact .inl hg
      · rename_i hg
        split
        · rename_i hr
          rw [hld] at hr
          simp only [Bool.and_eq_true, decide_eq_true_eq, Bool.not_eq_true'] at hr
          split
          · rename_i hbt
            refine h.skip (fun a' ha' hak _ => ?_) id
            rw [huq hfa ha' hak]
            exact .inr ⟨hr.1, hr.2, hbt⟩
          · rename_i hbt
            try dsimp only
            split
            · refine h.skip (fun a' ha' hak _ => ?_) (fun _ => rfl)
              rw [huq hfa ha' hak]
              exact .inr ⟨hr.1, hr.2, rfl⟩
            · have hbf : hb = false := by simpa using hbt
              subst hbf
              exact (h.rate _).grant hfa (fun _ _ => rfl)
        · rename_i hr
          rw [hld] at hr
          exact h.grant hfa (fun h1 h2 => absurd (by simp [h1, h2]) hr)

theorem JP.reconcile {c : Ctx} (h : JL l s c0 c ∧ PV l s c) : JL l s c0 c.reconcile ∧ PV l s c.reconcile := by
  unfold Ctx.reconcile
  dsimp only
  have h2 := JP.openReplacements (JP.opStepFold (c.s.issues.map (·.key)) c h)
  obtain ⟨h3, h4, h5⟩ := JP.agentFold h2
  exact JP.wakeDue (JP.line h3 h4 h5)

end rounds

/-! ## The first round's operations -/

/-- Only the issue of key `k` changes. -/
def IK (k : String) (i i' : Issue) : Prop := i'.key = i.key ∧ (i.key ≠ k → i' = i)

theorem IK.refl (k : String) (i : Issue) : IK k i i := ⟨rfl, fun _ => rfl⟩

theorem IK.trans {k : String} {a b c : Issue} (h₁ : IK k a b) (h₂ : IK k b c) : IK k a c :=
  ⟨h₂.1.trans h₁.1, fun hne => (h₂.2 (by rw [h₁.1]; exact hne)).trans (h₁.2 hne)⟩

theorem ik_trans {k : String} {l₁ l₂ l₃ : List Issue} (h₁ : Rel2 (IK k) l₁ l₂) (h₂ : Rel2 (IK k) l₂ l₃) :
    Rel2 (IK k) l₁ l₃ :=
  Rel2.trans (R := IK k) (fun _ _ _ h h' => IK.trans h h') h₁ h₂

theorem ik_modIssue (c : Ctx) (k : String) (f : Issue → Issue) (hf : ∀ i, (f i).key = i.key) :
    Rel2 (IK k) c.s.issues (c.modIssue k f).s.issues :=
  rel2_modIssue (IK.refl k) c k f fun i _ hk => ⟨hf i, fun h => absurd hk h⟩

theorem Ctx.emitPhase_agents (c : Ctx) (k : String) : (c.emitPhase k).s.agents = c.s.agents := by
  rw [Ctx.emitPhase_eq]; repeat' split
  all_goals rfl

theorem ik_emitPhase (c : Ctx) (k : String) : Rel2 (IK k) c.s.issues (c.emitPhase k).s.issues := by
  rw [Ctx.emitPhase_eq]
  split
  · exact Rel2.refl (IK.refl k) _
  · split
    · exact Rel2.refl (IK.refl k) _
    · exact ik_modIssue (c.emit_ _) k _ fun _ => by rfl

theorem Ctx.emitPhase_issue? (c : Ctx) (k : String) (i' : Issue) (h : (c.emitPhase k).s.issue? k = some i') :
    ∃ i, c.s.issue? k = some i ∧ i'.op.phase = i.op.phase ∧ i'.op.back = i.op.back := by
  rw [Ctx.emitPhase_eq] at h
  split at h
  · rename_i hn; exact absurd h (by rw [hn]; simp)
  · rename_i is hf
    split at h
    · rw [hf] at h; cases h; exact ⟨i', hf, rfl, rfl⟩
    · rw [Ctx.modOp_issue?] at h
      have he : ∀ x : Effect, (c.emit_ x).s.issue? k = c.s.issue? k := fun _ => rfl
      rw [he, hf] at h
      simp only [Option.map_some, Option.some.injEq] at h
      exact ⟨is, hf, by rw [← h], by rw [← h]⟩

theorem Ctx.endParkEarly_spec (c : Ctx) (k : String) :
    (c.endParkEarly k).s.agents = c.s.agents ∧ Rel2 (IK k) c.s.issues (c.endParkEarly k).s.issues ∧
    ∀ i', (c.endParkEarly k).s.issue? k = some i' → i'.op.phase ≠ PhaseStopping := by
  unfold Ctx.endParkEarly
  split
  · rename_i hn
    exact ⟨rfl, Rel2.refl (IK.refl k) _, fun i' h => absurd h (by rw [hn]; simp)⟩
  · rename_i is hf
    split
    · refine ⟨Ctx.emitPhase_agents _ k, ik_trans (ik_modIssue c k _ fun _ => by rfl) (ik_emitPhase _ k),
        fun i' h => ?_⟩
      obtain ⟨i, hi, hp, -⟩ := Ctx.emitPhase_issue? _ k i' h
      rw [Ctx.modOp_issue?, hf] at hi
      simp only [Option.map_some, Option.some.injEq] at hi
      rw [hp, ← hi]; simp
    · have hmod : ∀ d : Ctx, d.s.issue? k = some is →
          (d.modOp k fun _ => {}).s.agents = d.s.agents ∧ Rel2 (IK k) d.s.issues (d.modOp k fun _ => {}).s.issues ∧
          ∀ i', (d.modOp k fun _ => {}).s.issue? k = some i' → i'.op.phase ≠ PhaseStopping := by
        intro d hd
        refine ⟨rfl, ik_modIssue d k _ fun _ => by rfl, fun i' h => ?_⟩
        rw [Ctx.modOp_issue?, hd] at h
        simp only [Option.map_some, Option.some.injEq] at h
        rw [← h]; simp
      try dsimp only
      split
      · exact hmod _ hf
      · exact hmod _ hf

theorem AT_stop (c : Ctx) (k w : String) (hnd : (c.s.agents.map (·.key)).Nodup)
    (hl : ∀ a ∈ c.s.agents, a.key = k → live a.proc = true) : Rel2 AT c.s.agents (c.stop k w).s.agents := by
  have ho := Others.stop (Others.refl k c) w
  have hnd' : ((c.stop k w).s.agents.map (·.key)).Nodup := by
    rw [Rel2.map_eq (fun _ _ h => h.1) ho]; exact hnd
  refine Rel2.imp_mem (fun a a' ha ha' hr => ?_) ho
  by_cases hk : a.key = k
  · have hfa : c.s.agent? k = some a := hk ▸ State.agent?_of_mem hnd ha
    have hfa' : (c.stop k w).s.agent? k = some a' := by
      have := State.agent?_of_mem hnd' ha'; rwa [hr.1, hk] at this
    obtain ⟨hx, hp, hr'⟩ := Ctx.stop_agent? c k w a hfa a' hfa'
    exact ⟨hx, .inr ⟨hl a ha hk, hp, .inl hr'⟩⟩
  · rw [hr.2 hk]; exact AT.refl a

/-- One step of the stops of `opStep` at a stopping operation that does not come back. -/
def stopStep (k why : String) (c : Ctx) (j : String) : Ctx :=
  match c.s.agent? j with
  | some a => if a.issue == k && live a.proc then c.stop j why else c
  | none => c

theorem stopStep_spec (k why : String) (e : Ctx) (j : String) (hnd : (e.s.agents.map (·.key)).Nodup) :
    Rel2 AT e.s.agents (stopStep k why e j).s.agents ∧ (stopStep k why e j).s.issues = e.s.issues ∧
    Others j e (stopStep k why e j) ∧
    ∀ y ∈ (stopStep k why e j).s.agents, y.key = j → ¬ (y.issue = k ∧ live y.proc = true) := by
  unfold stopStep
  cases hfa : e.s.agent? j with
  | none =>
    refine ⟨Rel2.refl AT.refl _, rfl, Others.refl j e, fun y hy hyk => ?_⟩
    have := State.agent?_of_mem hnd hy
    rw [hyk, hfa] at this; cases this
  | some a =>
    dsimp only
    split
    · rename_i hc
      simp only [Bool.and_eq_true, beq_iff_eq] at hc
      refine ⟨AT_stop e j why hnd fun b hb hbk => ?_, rf_issues (Ctx.rf_stop _ _ _),
        Others.stop (Others.refl j e) why, fun y hy hyk => ?_⟩
      · rw [State.agent?_unique hnd hfa hb hbk]; exact hc.2
      · have hnd' : ((e.stop j why).s.agents.map (·.key)).Nodup := by
          rw [Rel2.map_eq (fun _ _ h => h.1) (Others.stop (Others.refl j e) why)]; exact hnd
        have := State.agent?_of_mem hnd' hy
        rw [hyk] at this
        obtain ⟨-, hps, -⟩ := Ctx.stop_agent? e j why a hfa y this
        rw [hps, live_stopping]; simp
    · rename_i hc
      refine ⟨Rel2.refl AT.refl _, rfl, Others.refl j e, fun y hy hyk => ?_⟩
      rw [State.agent?_unique hnd hfa hy hyk]
      intro ⟨h1, h2⟩
      exact hc (by simp [h1, h2])

theorem stopFold (k why : String) : ∀ (xs : List String) (e : Ctx), (e.s.agents.map (·.key)).Nodup →
    (∀ y ∈ e.s.agents, y.key ∉ xs → ¬ (y.issue = k ∧ live y.proc = true)) →
    Rel2 AT e.s.agents (xs.foldl (stopStep k why) e).s.agents ∧
      (xs.foldl (stopStep k why) e).s.issues = e.s.issues ∧
      ∀ y ∈ (xs.foldl (stopStep k why) e).s.agents, ¬ (y.issue = k ∧ live y.proc = true)
  | [], e, _, hp => ⟨Rel2.refl AT.refl _, rfl, fun y hy => hp y hy (by simp)⟩
  | j :: js, e, hnd, hp => by
    rw [List.foldl_cons]
    obtain ⟨h1, h2, h3, h4⟩ := stopStep_spec k why e j hnd
    have hnd1 : ((stopStep k why e j).s.agents.map (·.key)).Nodup := by
      rw [Rel2.map_eq (fun _ _ h => h.1) h3]; exact hnd
    obtain ⟨g1, g2, g3⟩ := stopFold k why js _ hnd1 fun y hy hyk => by
      by_cases hj : y.key = j
      · exact h4 y hy hj
      · obtain ⟨y0, hy0, hk0, he⟩ := h3.mem_right hy
        have hy0j : y0.key ≠ j := by rw [← hk0]; exact hj
        rw [he hy0j]
        exact hp y0 hy0 (by simp [← hk0, hyk, hj])
    exact ⟨Rel2.trans (R := AT) (fun _ _ _ h h' => AT.trans h h') h1 g1, g2.trans h2, g3⟩

/-- After `opStep k`: a stopping operation of `k` that comes back has a stopping agent, and one that
does not has no live agent. -/
def OPost (k : String) (c : Ctx) : Prop :=
  ∀ i', c.s.issue? k = some i' → i'.op.phase = PhaseStopping →
    (i'.op.back = true → c.s.agentsOf k (·.proc == ProcStopping) = true) ∧
    (i'.op.back = false → ∀ a ∈ c.s.agents, a.issue = k → live a.proc = false)

theorem Ctx.opStep_r1 (c : Ctx) (k : String) (hnd : (c.s.agents.map (·.key)).Nodup) :
    Rel2 AT c.s.agents (c.opStep k).s.agents ∧ Rel2 (IK k) c.s.issues (c.opStep k).s.issues ∧
    OPost k (c.opStep k) := by
  unfold Ctx.opStep
  split
  · rename_i hn
    exact ⟨Rel2.refl AT.refl _, Rel2.refl (IK.refl k) _, fun i' h => absurd h (by rw [hn]; simp)⟩
  · rename_i is hfind
    have hnot : is.op.phase ≠ PhaseStopping → OPost k c := fun hps i' h hp => by
      rw [hfind] at h; cases h; exact absurd hp hps
    have hme : ∀ (d : Ctx) (f : Op → Op), Rel2 AT c.s.agents d.s.agents → d.s.issues = c.s.issues →
        (f is.op).phase ≠ PhaseStopping →
        Rel2 AT c.s.agents ((d.modOp k f).emitPhase k).s.agents ∧
        Rel2 (IK k) c.s.issues ((d.modOp k f).emitPhase k).s.issues ∧ OPost k ((d.modOp k f).emitPhase k) := by
      intro d f hA hI hf
      have hd : d.s.issue? k = some is := by rw [State.issue?_congr hI]; exact hfind
      refine ⟨by rw [Ctx.emitPhase_agents]; exact hA,
        ik_trans (hI ▸ Rel2.refl (IK.refl k) _) (ik_trans (ik_modIssue d k _ fun _ => by rfl) (ik_emitPhase _ k)),
        fun i' h hp => ?_⟩
      obtain ⟨i, hi, hpi, -⟩ := Ctx.emitPhase_issue? _ k i' h
      rw [Ctx.modOp_issue?, hd] at hi
      simp only [Option.map_some, Option.some.injEq] at hi
      rw [← hi] at hpi
      exact absurd (hpi ▸ hp) hf
    have hrefl : Rel2 AT c.s.agents c.s.agents ∧ Rel2 (IK k) c.s.issues c.s.issues :=
      ⟨Rel2.refl AT.refl _, Rel2.refl (IK.refl k) _⟩
    dsimp only
    split
    · rename_i hdr
      have hph : is.op.phase = PhaseDraining := by simpa using hdr
      split
      · exact hme c _ (Rel2.refl AT.refl _) rfl (by split <;> simp)
      · exact ⟨hrefl.1, hrefl.2, hnot (by rw [hph]; decide)⟩
    · split
      · rename_i hfr
        have hps : is.op.phase ≠ PhaseStopping := by intro hps; rw [hps] at hfr; simp at hfr
        split
        · refine ⟨by rw [Ctx.emitPhase_agents]; exact Rel2.refl AT.refl _, ik_emitPhase c k, fun i' h hp => ?_⟩
          obtain ⟨i, hi, hpi, -⟩ := Ctx.emitPhase_issue? _ k i' h
          rw [hfind] at hi; cases hi
          exact absurd (hpi ▸ hp) hps
        · exact ⟨hrefl.1, hrefl.2, hnot hps⟩
      · split
        · rename_i hst
          have hph : is.op.phase = PhaseStopping := by simpa using hst
          generalize (if is.op.kind == OpPark then "backlog" else "pod replacement") = why
          split
          · rename_i hback
            split
            · obtain ⟨h1, h2, h3⟩ := c.endParkEarly_spec k
              exact ⟨h1 ▸ Rel2.refl AT.refl _, h2, fun i' h hp => absurd hp (h3 i' h)⟩
            · rename_i hag
              refine ⟨hrefl.1, hrefl.2, fun i' h _ => ⟨fun _ => by simpa using hag, fun hb => ?_⟩⟩
              rw [hfind] at h; cases h
              rw [hback] at hb; cases hb
          · rename_i hback
            obtain ⟨g1, g2, g3⟩ := stopFold k why (c.s.agents.map (·.key)) c hnd
              fun y hy hn => absurd (List.mem_map_of_mem hy) hn
            split
            · exact hme _ _ g1 g2 (by simp)
            · refine ⟨g1, g2 ▸ Rel2.refl (IK.refl k) _, fun i' h _ => ⟨fun hb => ?_, fun _ a ha hak => ?_⟩⟩
              · have h' : c.s.issue? k = some i' := by rw [← State.issue?_congr g2]; exact h
                rw [hfind] at h'; cases h'
                exact absurd hb (by simpa using hback)
              · cases hl : live a.proc
                · rfl
                · exact absurd ⟨hak, hl⟩ (g3 a ha)
        · rename_i hnst
          split
          · rename_i hrel
            have hph : is.op.phase = PhaseReleased := by simpa using hrel
            split
            · exact hme c _ (Rel2.refl AT.refl _) rfl (by simp)
            · exact ⟨hrefl.1, hrefl.2, hnot (by rw [hph]; decide)⟩
          · exact ⟨hrefl.1, hrefl.2, hnot (by simpa using hnst)⟩

theorem issue?_IK {k k' : String} {st st' : State} (hr : Rel2 (IK k) st.issues st'.issues) (hk : k' ≠ k) :
    st'.issue? k' = st.issue? k' := by
  rcases find?_rel2 (key := Issue.key) (fun _ _ h => h.1) k' hr with ⟨h1, h2⟩ | ⟨i, i', h1, h2, h⟩
  · unfold State.issue?; rw [h1, h2]
  · have hik : i.key = k' := by simpa using List.find?_some h1
    unfold State.issue?; rw [h1, h2, h.2 (hik ▸ hk)]

section first
variable {l : Limits} {s : State} {c0 : Ctx}

/-- The first round's operations of the issues `done`. -/
structure OF (l : Limits) (s : State) (c0 c : Ctx) (done : List String) : Prop where
  si : SInv l c0 c
  nd : (c.s.agents.map (·.key)).Nodup
  hi : HI c.s
  j1 : ∀ i ∈ c.s.issues, i.key ∈ done → i.op.phase = PhaseStopping → i.op.back = true →
    c.s.agentsOf i.key (·.proc == ProcStopping) = true
  os : ∀ a ∈ c.s.agents, a.issue ∈ done → ¬ OSc c.s a
  w0 : ∀ a ∈ c.s.agents, W0 s a.key → a.proc = ProcWaiting
  sq0 : sq c = []

theorem OF.step {c : Ctx} {done : List String} (h : OF l s c0 c done) (k : String) :
    OF l s c0 (c.opStep k) (k :: done) := by
  obtain ⟨hA, hI, hP⟩ := c.opStep_r1 k h.nd
  have hsi := SInv.opStep k h.si
  refine ⟨hsi, by rw [Rel2.map_eq (fun _ _ h => h.1.key) hA]; exact h.nd, HI.of_HR h.hi (HR.opStep c k),
    fun i' hi' hk hp hb => ?_, fun a' ha' hk ho => ?_, fun a' ha' hw => ?_, (Ctx.sq_opStep c k).trans h.sq0⟩
  · obtain ⟨i, hi, hik⟩ := hI.mem_right hi'
    by_cases hk' : i.key = k
    · have hf : (c.opStep k).s.issue? k = some i' := by
        have := State.issue?_of_mem hsi.inv.1 hi'; rwa [hik.1, hk'] at this
      rw [hik.1, hk']
      exact (hP i' hf hp).1 hb
    · rw [hik.2 hk'] at hp hb ⊢
      have hd : i.key ∈ done := by
        rcases List.mem_cons.1 (hik.1 ▸ hk) with h1 | h1
        · exact absurd h1 hk'
        · exact h1
      obtain ⟨y, hy, hyi, hys⟩ := mem_agentsOf.1 (h.j1 i hi hd hp hb)
      obtain ⟨y', hy', hr⟩ := hA.mem_left hy
      refine mem_agentsOf.2 ⟨y', hy', hr.1.issue.trans hyi, ?_⟩
      rcases hr.2 with ⟨hp', -, -⟩ | ⟨hl, -, -⟩
      · rw [hp']; exact hys
      · have : y.proc = ProcStopping := by simpa using hys
        rw [this, live_stopping] at hl; cases hl
  · obtain ⟨a, ha, hr⟩ := hA.mem_right ha'
    obtain ⟨hl', hp', hb'⟩ := ho
    have hp0 : a'.proc = a.proc := by
      rcases hr.2 with ⟨hp, -, -⟩ | ⟨-, hp, -⟩
      · exact hp
      · rw [hp, live_stopping] at hl'; cases hl'
    by_cases hik : a'.issue = k
    · have hne : a'.issue ≠ "" := by
        intro he
        unfold State.issueOf at hp'
        rw [he] at hp'; simp at hp'
      have hkne : k ≠ "" := hik ▸ hne
      unfold State.issueOf at hp' hb'
      rw [hik] at hp' hb'
      simp only [beq_iff_eq, hkne, ↓reduceIte] at hp' hb'
      cases hf : (c.opStep k).s.issue? k with
      | none => rw [hf] at hp'; simp at hp'
      | some i' =>
        rw [hf] at hp' hb'
        simp only [Option.getD_some] at hp' hb'
        have := (hP i' hf hp').2 hb' a' ha' hik
        rw [hl'] at this; cases this
    · have hd : a'.issue ∈ done := by
        rcases List.mem_cons.1 hk with h1 | h1
        · exact absurd h1 hik
        · exact h1
      have hio : (c.opStep k).s.issueOf a' = c.s.issueOf a := by
        unfold State.issueOf
        rw [hr.1.issue, issue?_IK hI (hr.1.issue ▸ hik)]
      rw [hio] at hp' hb'
      exact h.os a ha (hr.1.issue ▸ hd) ⟨hp0 ▸ hl', hp', hb'⟩
  · obtain ⟨a, ha, hr⟩ := hA.mem_right ha'
    have hwa := h.w0 a ha (hr.1.key ▸ hw)
    rcases hr.2 with ⟨hp, -, -⟩ | ⟨hl, -, -⟩
    · exact hp.trans hwa
    · rw [hwa] at hl; simp [live, starting] at hl

theorem OF.fold : ∀ (ks : List String) (c : Ctx) (done : List String), OF l s c0 c done →
    OF l s c0 (ks.foldl Ctx.opStep c) (ks.reverse ++ done)
  | [], _, _, h => by simpa using h
  | k :: ks, c, done, h => by
    rw [List.foldl_cons]
    have := OF.fold ks _ _ (h.step k)
    simpa using this

theorem OF.toJP {c : Ctx} {done : List String} (h : OF l s c0 c done) (hall : ∀ i ∈ c.s.issues, i.key ∈ done) :
    JL l s c0 c ∧ PV l s c := by
  have hsq : ∀ x, x ∉ sq c := fun x hx => by rw [h.sq0] at hx; cases hx
  have hst : ∀ k, ¬ started c k := fun k ⟨x, hx, _⟩ => hsq x hx
  refine ⟨⟨h.si, h.nd, h.hi, fun i hi => h.j1 i hi (hall i hi), fun a ha hne ho => ?_,
    fun a ha hw => .inl (h.w0 a ha hw), fun a _ hs => absurd hs (hst _), fun hne => absurd h.sq0 hne,
    fun hne => absurd h.sq0 hne⟩, fun x hx => absurd hx (hsq x)⟩
  have hp := ho.2.1
  unfold State.issueOf at hp
  simp only [hne, beq_iff_eq, ↓reduceIte] at hp
  cases hf : c.s.issue? a.issue with
  | none => rw [hf] at hp; simp at hp
  | some i =>
    obtain ⟨hi, hik⟩ := State.issue?_mem hf
    exact h.os a ha (hik ▸ hall i hi) ho

theorem JP.round1 (h0 : OF l s c0 c0 []) : JL l s c0 c0.reconcile ∧ PV l s c0.reconcile := by
  unfold Ctx.reconcile
  dsimp only
  have h1 := OF.fold (c0.s.issues.map (·.key)) c0 [] h0
  have hkeys : ∀ i ∈ (List.foldl Ctx.opStep c0 (c0.s.issues.map (·.key))).s.issues,
      i.key ∈ (c0.s.issues.map (·.key)).reverse ++ [] := by
    intro i hi
    obtain ⟨i0, hi0, hr⟩ := h1.si.rs.mem_right hi
    simp only [List.append_nil, List.mem_reverse]
    rw [hr.1]
    exact List.mem_map_of_mem hi0
  have h2 := JP.openReplacements (h1.toJP hkeys)
  obtain ⟨h3, h4, h5⟩ := JP.agentFold h2
  exact JP.wakeDue (JP.line h3 h4 h5)

theorem JP.settle : ∀ (n : Nat) (c : Ctx), JL l s c0 c ∧ PV l s c →
    JL l s c0 (Ctx.settle n c) ∧ PV l s (Ctx.settle n c)
  | 0, _, h => h
  | n + 1, c, h => by
    unfold Ctx.settle
    dsimp only
    have hr := JP.reconcile h
    split
    · exact hr
    · exact JP.settle n _ hr

end first

/-! ## The step -/

theorem of_c0 (l : Limits) (s : State) (e : Event) (hr : Reach step l s) :
    OF l s (startC l s e) (startC l s e) [] := by
  have hinv := inv_of_reach l hr
  let ci : Ctx := { l, s := { s with now := max s.now e.at } }
  have hrf : rf ci.expire = rf ci := Ctx.rf_expire ci
  have hs : ci.expire.s.issues = s.issues := rf_issues hrf
  have hA : AInv l s e ci.expire := {
    lim := rf_l hrf
    inv := by unfold Inv; rw [hs]; exact hinv
    nil := rf_out hrf
    pa := by rw [hs]; exact PA.base e hinv.1 }
  have hF := AFin.apply hs hA
  have hnd : ((startC l s e).s.agents.map (·.key)).Nodup := nd_c0 l s e (nd_of_reach l hr)
  refine ⟨⟨hF.lim, hF.inv, hF.j, Rel2.refl (RS.refl l) _⟩, hnd, ?_,
    (fun _ _ h => absurd h List.not_mem_nil), (fun _ _ h => absurd h List.not_mem_nil),
    (fun a ha hw => ?_), ?_⟩
  · have hhi : HI s := hi_of_reach l hr
    exact HI.of_HR (hhi : HI ci.s) ((HR.expire _).trans (HR.apply _ e))
  · cases hfa : s.agent? a.key with
    | none => unfold W0 at hw; rw [hfa] at hw; simp at hw
    | some a0 =>
      unfold W0 at hw; rw [hfa] at hw
      have hw0 : a0.proc = ProcWaiting := by simpa using hw
      obtain ⟨ha0, hk0⟩ := State.agent?_mem hfa
      obtain ⟨a', ha', hk', hw'⟩ := waiting_after_events l s e (nd_of_reach l hr) a0 ha0 hw0
      have : a' = a := State.agent?_unique hnd (State.agent?_of_mem hnd ha) ha' (hk'.trans hk0)
      rw [← this]; exact hw'
  · show sq (ci.expire.apply e) = []
    rw [Ctx.sq_apply, Ctx.sq_expire]; rfl

theorem pv_stepC (l : Limits) (s : State) (e : Event) (hr : Reach step l s) : PV l s (stepC l s e) := by
  have h0 := of_c0 l s e hr
  unfold stepC
  generalize hN : 3 * (startC l s e).s.agents.length + 2 * (startC l s e).s.issues.length + 2 = N
  obtain ⟨n, rfl⟩ : ∃ n, N = n + 1 := ⟨N - 1, by omega⟩
  have hS : JL l s (startC l s e) (Ctx.settle (n + 1) (startC l s e)) ∧
      PV l s (Ctx.settle (n + 1) (startC l s e)) := by
    unfold Ctx.settle
    dsimp only
    have h1 := JP.round1 h0
    split
    · exact h1
    · exact JP.settle n _ h1
  exact (JP.updateAlarm (JP.tellFacts hS)).2

/-- Clause 2 of `relaunch_only_desired`. -/
theorem relaunch_passed_over (l : Limits) (s : State) (e : Event) (hr : Reach step l s) :
    ∀ x ∈ (step l s e).2, x.kind = EffectStartSession → ∀ b ∈ (step l s e).1.agents,
      b.key = x.startSession.agent → ∀ a ∈ (step l s e).1.agents, a.proc = ProcWaiting →
        (s.agent? a.key).any (·.proc == ProcWaiting) → 0 < a.line → (step l s e).1.lineLt a b = true →
          passedOver l (step l s e).1 a b := by
  intro x hx hk b hb hkb a ha hwa hw0 hla hlt
  rw [step_snd] at hx
  rw [step_fst] at hb ha hlt ⊢
  exact pv_stepC l s e hr x (List.mem_filter.2 ⟨hx, by simp [isStart, hk]⟩) b hb hkb a ha hwa hw0 hla hlt

theorem relaunch_only_desired : RelaunchOnlyDesired step := fun l s e hr =>
  ⟨relaunch_started_wanted l s e hr, relaunch_passed_over l s e hr⟩

end Sessions
