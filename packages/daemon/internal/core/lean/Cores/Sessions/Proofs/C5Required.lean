import Cores.Sessions.Proofs.C5Handlers

/-!
# The effects C5's rules require of the event's handler

Waits are keyed by agent, so the wait a `wait_declared` or a `wait_ended` naming its agent finds is
the one wait of that agent; a wait id holds no `/`, so the wait a work point finds by subject has the
agent and id of every wait of that subject.
-/

namespace Sessions.C5R

variable {s : State} {e : Event} {T : Core.Time}

theorem apply_issueFacts (c : Ctx) (e : Event) (he : e.kind = EventIssueFacts) :
    c.apply e = c.issueFacts e.issueFacts := by
  unfold Ctx.apply; simp [he]

theorem apply_pauseSet (c : Ctx) (e : Event) (he : e.kind = EventPauseSet) : c.apply e = c.pauseSet e.paused := by
  unfold Ctx.apply; simp [he]

theorem apply_waitEnded (c : Ctx) (e : Event) (he : e.kind = EventWaitEnded) :
    c.apply e = c.waitEnded e.waitEnded := by
  unfold Ctx.apply; simp [he]

theorem apply_workPoint (c : Ctx) (e : Event) (he : e.kind = EventWorkPoint) :
    c.apply e = c.workPoint e.workPoint := by
  unfold Ctx.apply; simp [he]

/-! ## The folds over the waits -/

theorem mootWaits_has {c : Ctx} {inA : Agent → Bool} {b : Core.Withdrawal} {w : Wait} (hw : w ∈ c.s.waits)
    {a : Agent} (ha : c.s.agent? w.agent = some a) (hai : a.issue ≠ "") (hin : inA a = true) (hep : w.episode ≠ 0) :
    ∃ x ∈ (c.mootWaits inA b).out, x.kind = EffectMoot ∧
      x.moot = { kind := KindWait, subject := waitSubject w, episode := w.episode, by_ := b } := by
  unfold Ctx.mootWaits
  refine fold_has (P := fun d : Ctx => ip d = ip c) (fun d v hd => ?_) (fun d v hd => ?_) c.s.waits c rfl
    (.inr ⟨w, hw, fun d hd => ?_⟩)
  · dsimp only
    split
    · split
      · exact hd
      · exact (ip_moot d v b).trans hd
    · exact hd
  · dsimp only
    split
    · split
      · exact Grow.refl d
      · exact (Grow.moot d v b).trans (Grow.setS _ _)
    · exact Grow.refl d
  · dsimp only
    rw [agent?_of_ip hd, ha]
    dsimp only
    rw [ite_eq_right (by simp [hai, hin, hep])]
    unfold Ctx.moot
    rw [ite_eq_left (by simpa using hep)]
    simp only [Ctx.modWait, Ctx.setS_out, Ctx.emit__out]
    exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl⟩

theorem reopenWaits_has {c : Ctx} {inA : Agent → Bool} {w : Wait} (hw : w ∈ c.s.waits) {a : Agent}
    (ha : c.s.agent? w.agent = some a) (hai : a.issue ≠ "") (hin : inA a = true) (hep : w.episode = 0)
    (hfree : free c.s a.issue = true) :
    ∃ x ∈ (c.reopenWaits inA).out, x.kind = EffectOpen ∧ x.open.subject = waitSubject w ∧ x.open.until = w.until := by
  unfold Ctx.reopenWaits
  refine fold_has (P := fun d : Ctx => ip d = ip c) (fun d v hd => ?_) (fun d v hd => ?_) c.s.waits c rfl
    (.inr ⟨w, hw, fun d hd => ?_⟩)
  · dsimp only
    split
    · split
      · exact hd
      · split
        · exact hd
        · simp only [Ctx.openWait_eq]; exact hd
    · exact hd
  · dsimp only
    split
    · split
      · exact Grow.refl d
      · split
        · exact Grow.refl d
        · simp only [Ctx.openWait_eq]; exact (Grow.openWaitC d v).trans (Grow.setS _ _)
    · exact Grow.refl d
  · dsimp only
    rw [agent?_of_ip hd, ha]
    dsimp only
    rw [ite_eq_right (by simp [hai, hin, hep])]
    have hnb := notHeld_free c.s a
    rw [hfree] at hnb
    rw [blocked_of_ip hd, ite_eq_right (by
      revert hnb
      simp only [bne]
      cases c.s.blocked a == BlockedBacklog <;> cases c.s.blocked a == BlockedPaused <;> simp)]
    simp only [Ctx.openWait_eq, Ctx.modWait, Ctx.setS_out, Ctx.openWaitC_eq, Ctx.emit__out]
    exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl, rfl⟩

theorem endWaitsAtClose_has {c : Ctx} {inA : Agent → Bool} {w : Wait} (hw : w ∈ c.s.waits)
    (hin : (c.s.agent? w.agent).any inA = true) (hep : w.episode ≠ 0) :
    ∃ x ∈ (c.endWaitsAtClose inA).out, x.kind = EffectMoot ∧
      x.moot = { kind := KindWait, subject := waitSubject w, episode := w.episode, by_ := Core.RunEnd } := by
  unfold Ctx.endWaitsAtClose
  dsimp only
  simp only [Ctx.setS_out]
  refine fold_has (g := fun d v => d.moot v Core.RunEnd) (P := fun _ => True) (fun _ _ _ => trivial)
    (fun d v _ => Grow.moot d v _) _ c trivial (.inr ⟨w, List.mem_filter.2 ⟨hw, hin⟩, fun d _ => ?_⟩)
  unfold Ctx.moot
  rw [ite_eq_left (by simpa using hep), Ctx.emit__out]
  exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl⟩

/-! ## The required effects, by event -/

theorem Start.newWait {c : Ctx} (h : Start s e T c) (he : e.kind = EventWaitDeclared) (hfor : e.waitDeclared.for > 0)
    (hsl : e.waitDeclared.wait.toList.contains '/' = false) (w : Wait) (hw : w ∈ s.waits)
    (hwa : w.agent = e.waitDeclared.agent) (hep : w.episode ≠ 0) :
    ∃ x ∈ (c.apply e).out, x.kind = EffectClose ∧
      x.close = { kind := KindWait, subject := waitSubject w, episode := w.episode, outcome := "new_wait" } := by
  rw [Ctx.apply_waitDeclared _ _ he]
  have hwc : w ∈ c.s.waits := h.waits ▸ hw
  have hknown : (c.s.agent? e.waitDeclared.agent).isSome = true := by
    rw [agent?_isSome_iff, ← hwa]; exact h.hp.wk.2.2 w hwc
  have hfind : c.s.waits.find? (·.agent == e.waitDeclared.agent) = some w := by
    rw [← hwa]; exact find?_key (key := Wait.agent) h.hp.wk.1 hwc
  generalize e.waitDeclared = ev at hfor hsl hwa hknown hfind
  unfold Ctx.waitDeclared
  rw [ite_eq_right (by
    simp only [Bool.or_eq_true, decide_eq_true_eq, hsl, Bool.false_eq_true, or_false]
    exact Int64.not_le.2 hfor)]
  rw [ite_eq_right (by intro h0; rw [Option.isNone_iff_eq_none] at h0; rw [h0] at hknown; cases hknown)]
  extract_lets c2 w' o
  have hc2 : ∃ x ∈ c2.out, x.kind = EffectClose ∧
      x.close = { kind := KindWait, subject := waitSubject w, episode := w.episode, outcome := "new_wait" } := by
    simp only [c2, hfind]
    unfold Ctx.endWait
    dsimp only
    rw [ite_eq_left (by simpa using hep), Ctx.emit__out]
    exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl⟩
  obtain ⟨x, hx, hk, hc⟩ := hc2
  refine ⟨x, ?_, hk, hc⟩
  by_cases ho : o = true
  · rw [ite_eq_left ho]
    simp only [Ctx.openWait_eq]
    exact Grow.openWaitC c2 w' x hx
  · rw [ite_eq_right ho]
    exact hx

theorem waitEnded_found {c : Ctx} {ev : WaitEnded} {w : Wait} (hc : (ev.cause == WaitEndedTask ||
    ev.cause == WaitEndedNews || ev.cause == WaitEndedFresh || ev.cause == WaitEndedRunEnd) = true)
    (hfind : c.s.waits.find? (namedBy ev) = some w) :
    c.waitEnded ev = if ev.cause == WaitEndedFresh then
        c.modWait w fun x => { x with due := x.due || x.until <= c.s.now }
      else if ev.cause == WaitEndedRunEnd then (c.removeWait w).moot w Core.RunEnd
      else c.endWait w ev.cause := by
  unfold Ctx.waitEnded
  dsimp only
  rw [ite_eq_right (by simp [hc]), find_namedBy, hfind]

theorem Start.endedFind {c : Ctx} (h : Start s e T c) (hag : e.waitEnded.agent ≠ "") {w : Wait} (hw : w ∈ s.waits)
    (hn : namedBy e.waitEnded w = true) : c.s.waits.find? (namedBy e.waitEnded) = some w :=
  find_unique (k := e.waitEnded.agent) h.hp.wk.1 (fun _ _ hv => namedBy_agent hag hv) (h.waits ▸ hw) hn

theorem Start.endedCloses {c : Ctx} (h : Start s e T c) (he : e.kind = EventWaitEnded)
    (hcause : e.waitEnded.cause = WaitEndedTask ∨ e.waitEnded.cause = WaitEndedNews) (hag : e.waitEnded.agent ≠ "")
    (w : Wait) (hw : w ∈ s.waits) (hn : namedBy e.waitEnded w = true) (hep : w.episode ≠ 0) :
    ∃ x ∈ (c.apply e).out, x.kind = EffectClose ∧
      x.close = { kind := KindWait, subject := waitSubject w, episode := w.episode, outcome := e.waitEnded.cause } := by
  rw [apply_waitEnded c e he, waitEnded_found (by rcases hcause with h1 | h1 <;> simp [h1]) (h.endedFind hag hw hn),
    ite_eq_right (by rcases hcause with h1 | h1 <;> simp [h1] <;> decide),
    ite_eq_right (by rcases hcause with h1 | h1 <;> simp [h1] <;> decide)]
  unfold Ctx.endWait
  dsimp only
  rw [ite_eq_left (by simpa using hep), Ctx.emit__out]
  exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl⟩

theorem Start.runEndMoots {c : Ctx} (h : Start s e T c) (he : e.kind = EventWaitEnded)
    (hr : e.waitEnded.cause = WaitEndedRunEnd) (hag : e.waitEnded.agent ≠ "") (w : Wait) (hw : w ∈ s.waits)
    (hn : namedBy e.waitEnded w = true) (hep : w.episode ≠ 0) :
    ∃ x ∈ (c.apply e).out, x.kind = EffectMoot ∧
      x.moot = { kind := KindWait, subject := waitSubject w, episode := w.episode, by_ := Core.RunEnd } := by
  rw [apply_waitEnded c e he, waitEnded_found (by simp [hr]) (h.endedFind hag hw hn),
    ite_eq_right (by simp [hr]; decide), ite_eq_left (by simp [hr])]
  unfold Ctx.moot
  rw [ite_eq_left (by simpa using hep), Ctx.emit__out]
  exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl⟩

theorem Start.workPointKeeps {c : Ctx} (h : Start s e T c) (he : e.kind = EventWorkPoint)
    (hk : e.workPoint.kind = KindWait) (w : Wait) (hw : w ∈ s.waits) (hs : waitSubject w = e.workPoint.subject)
    (hwe : w.episode = e.workPoint.episode) (hep : w.episode ≠ 0) :
    (∃ x ∈ (c.apply e).out, x.kind = EffectClose ∧ x.close.subject = waitSubject w ∧ x.close.episode = w.episode) ∨
    ∃ w' ∈ (c.apply e).s.waits, w'.agent = w.agent ∧ w'.id = w.id ∧ w'.episode = w.episode ∧ w'.due = true := by
  rw [apply_workPoint c e he]
  have hwc : w ∈ c.s.waits := h.waits ▸ hw
  generalize e.workPoint = ev at hk hs hwe
  unfold Ctx.workPoint
  rw [ite_eq_right (by simp [hk, ← hwe, hep])]
  split
  · rename_i hnone
    exact absurd (by simp [hs, hwe]) (List.find?_eq_none.1 hnone w hwc)
  · rename_i v hv
    have hvm : v ∈ s.waits := h.waits ▸ List.mem_of_find?_eq_some hv
    have hp := List.find?_some hv
    simp only [Bool.and_eq_true, beq_iff_eq] at hp
    simp only [Ctx.wake_eq]
    split
    · rename_i hwoke
      obtain ⟨x, hx, hxk, hxc⟩ := wakeC_closes hwoke (by rw [hp.2, ← hwe]; exact hep)
      exact .inl ⟨x, hx, hxk, by rw [hxc]; exact hp.1.trans hs.symm, by rw [hxc]; exact hp.2.trans hwe.symm⟩
    · rename_i hwoke
      rw [wakeC_of_not hwoke]
      have hvw := waitSubject_inj (h.ids v hvm) (h.ids w hw) (hp.1.trans hs.symm)
      refine .inr ⟨{ w with due := true }, List.mem_map.2 ⟨w, hwc, ?_⟩, rfl, rfl, rfl, rfl⟩
      simp [hvw.1, hvw.2]

theorem status_ne_backlog {st : State} {k : String} (h : st.statusOf k ≠ Backlog) :
    ((st.issue? k).getD {}).status ≠ Backlog := by
  unfold State.statusOf at h
  cases hi : st.issue? k with
  | none => simp
  | some i => rw [hi] at h; exact h

theorem Start.reopens {c : Ctx} (h : Start s e T c) (w : Wait) (hw : w ∈ s.waits) (hr : reopensAt s e w = true) :
    ∃ x ∈ opens (c.apply e).out, x.open.subject = waitSubject w ∧ x.open.until = w.until := by
  have hwc : w ∈ c.s.waits := h.waits ▸ hw
  have hopen : ∀ {d : Ctx}, (∃ x ∈ d.out, x.kind = EffectOpen ∧ x.open.subject = waitSubject w ∧ x.open.until = w.until) →
      ∃ x ∈ opens d.out, x.open.subject = waitSubject w ∧ x.open.until = w.until :=
    fun ⟨x, hx, hk, h1, h2⟩ => ⟨x, List.mem_filter.2 ⟨hx, by simp [hk]⟩, h1, h2⟩
  unfold reopensAt at hr
  simp only [Bool.and_eq_true, beq_iff_eq] at hr
  obtain ⟨hep, hany⟩ := hr
  cases ha : s.agent? w.agent with
  | none => rw [ha] at hany; cases hany
  | some a =>
    rw [ha] at hany
    simp only [Option.any_some, Bool.and_eq_true, Bool.or_eq_true, bne_iff_ne, ne_eq, beq_iff_eq,
      Bool.not_eq_true'] at hany
    obtain ⟨hai, hcase⟩ := hany
    apply hopen
    rcases hcase with ⟨⟨⟨⟨hk, hiss⟩, hbk⟩, hwf⟩, hnp⟩ | ⟨⟨⟨hk, hnp⟩, hsp⟩, hnb⟩
    · rw [apply_issueFacts c e hk]
      unfold Ctx.issueFacts
      dsimp only
      have hprev : ((c.s.issue? e.issueFacts.issue).map (·.status)).getD "" = Backlog := by
        rw [hiss, ← hbk]; simp only [State.statusOf, State.issue?, h.issues]
      rw [ite_eq_right (by simp [hprev]), ite_eq_left (by simp [hprev, hwf])]
      obtain ⟨hw1, -, -, hag1⟩ := c.issueFactsSet_frame e.issueFacts
      obtain ⟨a', ha', hai'⟩ := agent?_issue' (st' := (c.issueFactsSet e.issueFacts).s)
        (by simp only [agIss, hag1]; exact h.ag) ha
      refine reopenWaits_has (hw1 ▸ hwc) ha' (by rw [hai']; exact hai) (by simp [hai', hiss]) hep ?_
      have hst : (((c.issueFactsSet e.issueFacts).s.issue? a'.issue).getD {}).status ≠ Backlog := by
        rw [hai', ← hiss]
        cases hi : (c.issueFactsSet e.issueFacts).s.issue? e.issueFacts.issue with
        | none => simp
        | some i => simp only [Option.getD_some]; rw [issueFactsSet_status c _ i hi, hwf]; decide
      have hpz : (c.issueFactsSet e.issueFacts).s.paused = false := by
        rw [(issueFactsSet_pn c _).1, h.paused, hnp]
      unfold free
      simp [hst, hpz]
    · rw [apply_pauseSet c e hk, hnp]
      unfold Ctx.pauseSet
      dsimp only
      rw [ite_eq_right (by simp), ite_eq_left (by simp [h.paused, hsp])]
      obtain ⟨a', ha', hai'⟩ := agent?_issue' (st' := (c.setS { c.s with paused := false }).s) h.ag ha
      refine reopenWaits_has hwc ha' (by rw [hai']; exact hai) rfl hep ?_
      have hst : (((c.setS { c.s with paused := false }).s.issue? a'.issue).getD {}).status ≠ Backlog := by
        rw [hai']
        simp only [Ctx.setS_s, State.issue?, h.issues]
        exact status_ne_backlog hnb
      unfold free
      simp only [Bool.or_eq_true, beq_iff_eq, Bool.and_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true']
      exact .inr ⟨hst, rfl⟩

theorem Start.moots {c : Ctx} (h : Start s e T c) (w : Wait) (hw : w ∈ s.waits) (hep : w.episode ≠ 0)
    (hwd : (withdrawnBy s e w Core.Backlog || withdrawnBy s e w Core.ProjectPause ||
      withdrawnBy s e w Core.RunEnd) = true)
    (hag : e.kind = EventWaitEnded → e.waitEnded.agent ≠ "") :
    ∃ x ∈ (c.apply e).out, x.kind = EffectMoot ∧ x.moot.kind = KindWait ∧ x.moot.subject = waitSubject w ∧
      x.moot.episode = w.episode := by
  have hwc : w ∈ c.s.waits := h.waits ▸ hw
  have hfin : ∀ {d : Ctx} {b : Core.Withdrawal}, (∃ x ∈ d.out, x.kind = EffectMoot ∧
      x.moot = { kind := KindWait, subject := waitSubject w, episode := w.episode, by_ := b }) →
      ∃ x ∈ d.out, x.kind = EffectMoot ∧ x.moot.kind = KindWait ∧ x.moot.subject = waitSubject w ∧
        x.moot.episode = w.episode :=
    fun ⟨x, hx, hk, hm⟩ => ⟨x, hx, hk, by rw [hm], by rw [hm], by rw [hm]⟩
  have hprev : ((c.s.issue? e.issueFacts.issue).map (·.status)).getD "" = s.statusOf e.issueFacts.issue := by
    simp only [State.statusOf, State.issue?, h.issues]
  rcases withdrawn_cases hwd with ⟨hk, hb, hpv, hne, hof⟩ | ⟨hk, hp, hsp, hof⟩ | ⟨hk, hr, hn⟩ |
    ⟨hk, hcl, hpv, hof⟩
  · rw [apply_issueFacts c e hk]
    unfold Ctx.issueFacts
    dsimp only
    rw [ite_eq_left (by simp [hprev, hpv, hb])]
    obtain ⟨hw1, -, -, hag1⟩ := c.issueFactsSet_frame e.issueFacts
    cases ha : s.agent? w.agent with
    | none => rw [ha] at hof; cases hof
    | some a =>
      rw [ha] at hof
      simp only [Option.any_some, beq_iff_eq] at hof
      obtain ⟨a', ha', hai'⟩ := agent?_issue' (st' := (c.issueFactsSet e.issueFacts).s)
        (by simp only [agIss, hag1]; exact h.ag) ha
      exact hfin (mootWaits_has (hw1 ▸ hwc) ha' (by rw [hai', hof]; exact hne) (by simp [hai', hof]) hep)
  · rw [apply_pauseSet c e hk, hp]
    unfold Ctx.pauseSet
    dsimp only
    rw [ite_eq_left (by simp [h.paused, hsp])]
    cases ha : s.agent? w.agent with
    | none => rw [ha] at hof; cases hof
    | some a =>
      rw [ha] at hof
      simp only [Option.any_some, bne_iff_ne, ne_eq] at hof
      obtain ⟨a', ha', hai'⟩ := agent?_issue' (st' := (c.setS { c.s with paused := true }).s) h.ag ha
      exact hfin (mootWaits_has hwc ha' (by rw [hai']; exact hof) rfl hep)
  · exact hfin (h.runEndMoots hk hr (hag hk) w hw hn hep)
  · rw [apply_issueFacts c e hk]
    unfold Ctx.issueFacts
    dsimp only
    rw [ite_eq_right (by simp [hcl]), ite_eq_right (by simp [hcl]), ite_eq_left (by simp [hprev, hpv, hcl])]
    obtain ⟨hw1, -, -, hag1⟩ := c.issueFactsSet_frame e.issueFacts
    refine hfin (endWaitsAtClose_has (hw1 ▸ hwc) ?_ hep)
    cases ha : s.agent? w.agent with
    | none => rw [ha] at hof; cases hof
    | some a =>
      rw [ha] at hof
      obtain ⟨a', ha', hai'⟩ := agent?_issue' (st' := (c.issueFactsSet e.issueFacts).s)
        (by simp only [agIss, hag1]; exact h.ag) ha
      rw [ha']
      simpa [hai'] using hof

end Sessions.C5R
