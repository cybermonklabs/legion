import Cores.Sessions.Proofs.C5Spec

/-!
# C5's rules through the event's handler

`Start s e T c`: `c` is `s` after its deadlines, at the step's time `T`. Each handler keeps `HP`, and
each emits what C5's rules require of it: the Close of the declaring agent's open wait, the Close a
task or news `wait_ended` names, the Moot of each open wait the event withdraws, the Open of each
wait the event releases, and at a work point the Close of its wait or the wait kept due.
-/

namespace Sessions.C5R

variable {s : State} {e : Event} {T : Core.Time}

structure Start (s : State) (e : Event) (T : Core.Time) (c : Ctx) : Prop where
  hp : HP s e T c
  waits : c.s.waits = s.waits
  outW : c.out.filter isW = []
  ag : agIss c.s = agIss s
  issues : c.s.issues = s.issues
  paused : c.s.paused = s.paused

theorem Start.nd {c : Ctx} (h : Start s e T c) : (s.waits.map (·.agent)).Nodup := h.waits ▸ h.hp.wk.1

theorem Start.ids {c : Ctx} (h : Start s e T c) : ∀ w ∈ s.waits, w.id.toList.contains '/' = false :=
  h.waits ▸ h.hp.wk.2.1

/-! ## Frames of the wait functions -/

/-- The agents, the issues and the pause, which the wait functions keep. -/
def ip (c : Ctx) : List Agent × List Issue × Bool := (c.s.agents, c.s.issues, c.s.paused)

theorem ip_moot (c : Ctx) (w : Wait) (b : Core.Withdrawal) : ip (c.moot w b) = ip c := by
  unfold Ctx.moot; split <;> rfl

theorem ip_endWait (c : Ctx) (w : Wait) (o : String) : ip (c.endWait w o) = ip c := by
  unfold Ctx.endWait; dsimp only; split <;> rfl

theorem ip_wakeC (c : Ctx) (w : Wait) : ip (c.wakeC w) = ip c := by
  rw [Ctx.wakeC_eq]
  split
  · rw [ip_endWait]
    unfold Ctx.wakeFrom
    split <;> rfl
  · rfl

theorem agent?_of_ip {c d : Ctx} (h : ip d = ip c) (k : String) : d.s.agent? k = c.s.agent? k := by
  simp only [State.agent?, show d.s.agents = c.s.agents from congrArg (·.1) h]

theorem blocked_of_ip {c d : Ctx} (h : ip d = ip c) (a : Agent) : d.s.blocked a = c.s.blocked a := by
  have hi : d.s.issues = c.s.issues := congrArg (·.2.1) h
  have hp : d.s.paused = c.s.paused := congrArg (·.2.2) h
  unfold State.blocked State.issueOf State.issue?
  rw [hi, hp]

def Grow (c d : Ctx) : Prop := ∀ x ∈ c.out, x ∈ d.out

theorem Grow.refl (c : Ctx) : Grow c c := fun _ h => h
theorem Grow.trans {c d f : Ctx} (h₁ : Grow c d) (h₂ : Grow d f) : Grow c f := fun x h => h₂ x (h₁ x h)
theorem Grow.emit_ (c : Ctx) (x : Effect) : Grow c (c.emit_ x) := fun y hy => by
  rw [Ctx.emit__out]; exact List.mem_append_left _ hy
theorem Grow.setS (c : Ctx) (st : State) : Grow c (c.setS st) := fun _ h => h

theorem Grow.moot (c : Ctx) (w : Wait) (b : Core.Withdrawal) : Grow c (c.moot w b) := by
  unfold Ctx.moot; split
  · exact Grow.emit_ _ _
  · exact Grow.refl c

theorem Grow.endWait (c : Ctx) (w : Wait) (o : String) : Grow c (c.endWait w o) := by
  unfold Ctx.endWait; dsimp only; split
  · exact Grow.emit_ _ _
  · exact Grow.refl _

theorem Grow.openWaitC (c : Ctx) (w : Wait) : Grow c (c.openWaitC w) := by
  rw [Ctx.openWaitC_eq]; exact Grow.emit_ _ _

theorem Grow.wakeC (c : Ctx) (w : Wait) : Grow c (c.wakeC w) := by
  rw [Ctx.wakeC_eq]
  split
  · refine Grow.trans ?_ (Grow.trans (Grow.emit_ _ _) (Grow.endWait _ _ _))
    unfold Ctx.wakeFrom; split
    · exact Grow.setS _ _
    · exact Grow.refl c
  · exact Grow.refl c

theorem fold_has {β : Type} {g : Ctx → β → Ctx} {P : Ctx → Prop} (hP : ∀ d b, P d → P (g d b))
    (hG : ∀ d b, P d → Grow d (g d b)) {Q : Effect → Prop} :
    ∀ (L : List β) (d : Ctx), P d → ((∃ x ∈ d.out, Q x) ∨ ∃ b ∈ L, ∀ d', P d' → ∃ x ∈ (g d' b).out, Q x) →
      ∃ x ∈ (L.foldl g d).out, Q x
  | [], _, _, h => h.elim id (fun ⟨_, hb, _⟩ => absurd hb List.not_mem_nil)
  | b :: L, d, hd, h => by
    rw [List.foldl_cons]
    refine fold_has hP hG L (g d b) (hP d b hd) ?_
    rcases h with ⟨x, hx, hq⟩ | ⟨b', hb', hx⟩
    · exact .inl ⟨x, hG d b hd x hx, hq⟩
    · rcases List.mem_cons.1 hb' with rfl | hb'
      · exact .inl (hx d hd)
      · exact .inr ⟨b', hb', hx⟩

theorem mem_modWait {c : Ctx} {w x' : Wait} {f : Wait → Wait} (h : x' ∈ (c.modWait w f).s.waits) :
    ∃ x ∈ c.s.waits, x' = x ∨ (x' = f x ∧ x.agent = w.agent ∧ x.id = w.id) := by
  obtain ⟨x, hx, rfl⟩ := List.mem_map.1 h
  refine ⟨x, hx, ?_⟩
  split
  · rename_i hm
    simp only [Bool.and_eq_true, beq_iff_eq] at hm
    exact .inr ⟨rfl, hm⟩
  · exact .inl rfl

theorem Ctx.wakeB_eq' (c : Ctx) (w : Wait) :
    c.wakeB w = (c.s.agent? w.agent).any (fun a => c.s.wanted a && c.s.blocked a == "") := by
  unfold Ctx.wakeB Ctx.wake
  split
  · rename_i hc
    dsimp only
    first
      | exact hc.symm
      | (split <;> exact hc.symm)
  · rename_i hc
    simpa using hc

theorem wakeC_of_not {c : Ctx} {w : Wait} (h : ¬ c.wakeB w = true) : c.wakeC w = c := by
  rw [Ctx.wakeB_eq'] at h
  rw [Ctx.wakeC_eq, ite_eq_right h]

theorem wakeC_closes {c : Ctx} {w : Wait} (h : c.wakeB w = true) (hep : w.episode ≠ 0) :
    ∃ x ∈ (c.wakeC w).out, x.kind = EffectClose ∧
      x.close = { kind := KindWait, subject := waitSubject w, episode := w.episode, outcome := "woken" } := by
  rw [Ctx.wakeB_eq'] at h
  rw [Ctx.wakeC_eq, ite_eq_left h]
  unfold Ctx.endWait
  dsimp only
  rw [ite_eq_left (by simpa using hep), Ctx.emit__out]
  exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl⟩

/-! ## Which waits an event names and withdraws -/

theorem find_namedBy (L : List Wait) (ev : WaitEnded) :
    (if ev.wait != "" then L.find? (fun w => w.id == ev.wait && (ev.agent == "" || w.agent == ev.agent))
      else L.find? (·.agent == ev.agent)) = L.find? (namedBy ev) := by
  by_cases h : (ev.wait != "") = true
  · rw [ite_eq_left h]; congr 1; funext w; simp only [namedBy, h, ↓reduceIte]
  · rw [ite_eq_right h]; congr 1; funext w; simp only [namedBy, h, ↓reduceIte, Bool.false_eq_true]

theorem namedBy_agent {ev : WaitEnded} {v : Wait} (hag : ev.agent ≠ "") (h : namedBy ev v = true) :
    v.agent = ev.agent := by
  unfold namedBy at h
  split at h
  · simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at h
    exact h.2.resolve_left hag
  · simpa using h

theorem find_unique {L : List Wait} (hnd : (L.map (·.agent)).Nodup) {p : Wait → Bool} {k : String}
    (hp : ∀ v ∈ L, p v = true → v.agent = k) {w : Wait} (hw : w ∈ L) (hpw : p w = true) : L.find? p = some w := by
  cases hf : L.find? p with
  | none => exact absurd hpw (List.find?_eq_none.1 hf w hw)
  | some v =>
    have hv := List.mem_of_find?_eq_some hf
    rw [wait_unique hnd hv hw ((hp v hv (List.find?_some hf)).trans (hp w hw hpw).symm)]

theorem withdrawn_backlog {w : Wait} (he : e.kind = EventIssueFacts) (hb : e.issueFacts.status = Backlog)
    (hprev : s.statusOf e.issueFacts.issue ≠ Backlog) (hne : e.issueFacts.issue ≠ "")
    (hof : (s.agent? w.agent).any (·.issue == e.issueFacts.issue) = true) : withdrawnBy s e w Core.Backlog = true := by
  unfold withdrawnBy
  simp only [he, hb, hof, Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, hprev, hne,
    not_false_eq_true, and_true, true_and, true_or]

theorem withdrawn_pause {w : Wait} (he : e.kind = EventPauseSet) (hp : e.paused = true) (hs : s.paused = false)
    (hof : (s.agent? w.agent).any (·.issue != "") = true) : withdrawnBy s e w Core.ProjectPause = true := by
  unfold withdrawnBy
  simp [he, hp, hs, hof]

theorem withdrawn_runEnd {w : Wait} (he : e.kind = EventWaitEnded) (hr : e.waitEnded.cause = WaitEndedRunEnd)
    (hn : namedBy e.waitEnded w = true) : withdrawnBy s e w Core.RunEnd = true := by
  unfold withdrawnBy
  simp [he, hr, hn]

theorem withdrawn_closed {w : Wait} (he : e.kind = EventIssueFacts) (hc : e.issueFacts.status = Closed)
    (hprev : s.statusOf e.issueFacts.issue ≠ Closed)
    (hof : (s.agent? w.agent).any (·.issue == e.issueFacts.issue) = true) : withdrawnBy s e w Core.RunEnd = true := by
  unfold withdrawnBy
  simp only [he, hc, hof, Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, hprev,
    not_false_eq_true, and_true, true_and, or_true]

theorem withdrawnBy_backlog (s : State) (e : Event) (w : Wait) : withdrawnBy s e w Core.Backlog =
    (e.kind == EventIssueFacts && e.issueFacts.status == Backlog && s.statusOf e.issueFacts.issue != Backlog &&
      e.issueFacts.issue != "" && (s.agent? w.agent).any (·.issue == e.issueFacts.issue)) := by
  unfold withdrawnBy
  have h1 : (Core.Backlog == Core.Backlog) = true := by decide
  have h2 : (Core.Backlog == Core.ProjectPause) = false := by decide
  have h3 : (Core.Backlog == Core.RunEnd) = false := by decide
  simp only [h1, h2, h3, Bool.and_true, Bool.and_false, Bool.or_false]

theorem withdrawnBy_pause (s : State) (e : Event) (w : Wait) : withdrawnBy s e w Core.ProjectPause =
    (e.kind == EventPauseSet && e.paused && !s.paused && (s.agent? w.agent).any (·.issue != "")) := by
  unfold withdrawnBy
  have h1 : (Core.ProjectPause == Core.Backlog) = false := by decide
  have h2 : (Core.ProjectPause == Core.ProjectPause) = true := by decide
  have h3 : (Core.ProjectPause == Core.RunEnd) = false := by decide
  simp only [h1, h2, h3, Bool.and_true, Bool.and_false, Bool.or_false, Bool.false_or]

theorem withdrawnBy_runEnd (s : State) (e : Event) (w : Wait) : withdrawnBy s e w Core.RunEnd =
    ((e.kind == EventWaitEnded && e.waitEnded.cause == WaitEndedRunEnd && namedBy e.waitEnded w) ||
      (e.kind == EventIssueFacts && e.issueFacts.status == Closed && s.statusOf e.issueFacts.issue != Closed &&
        (s.agent? w.agent).any (·.issue == e.issueFacts.issue))) := by
  unfold withdrawnBy
  have h1 : (Core.RunEnd == Core.Backlog) = false := by decide
  have h2 : (Core.RunEnd == Core.ProjectPause) = false := by decide
  have h3 : (Core.RunEnd == Core.RunEnd) = true := by decide
  simp only [h1, h2, h3, Bool.and_true, Bool.and_false, Bool.or_false, Bool.false_or]

/-- The withdrawals a Moot is required for, by event. -/
theorem withdrawn_cases {w : Wait}
    (h : (withdrawnBy s e w Core.Backlog || withdrawnBy s e w Core.ProjectPause || withdrawnBy s e w Core.RunEnd) = true) :
    (e.kind = EventIssueFacts ∧ e.issueFacts.status = Backlog ∧ s.statusOf e.issueFacts.issue ≠ Backlog ∧
      e.issueFacts.issue ≠ "" ∧ (s.agent? w.agent).any (·.issue == e.issueFacts.issue) = true) ∨
    (e.kind = EventPauseSet ∧ e.paused = true ∧ s.paused = false ∧ (s.agent? w.agent).any (·.issue != "") = true) ∨
    (e.kind = EventWaitEnded ∧ e.waitEnded.cause = WaitEndedRunEnd ∧ namedBy e.waitEnded w = true) ∨
    (e.kind = EventIssueFacts ∧ e.issueFacts.status = Closed ∧ s.statusOf e.issueFacts.issue ≠ Closed ∧
      (s.agent? w.agent).any (·.issue == e.issueFacts.issue) = true) := by
  rw [withdrawnBy_backlog, withdrawnBy_pause, withdrawnBy_runEnd] at h
  simp only [Bool.or_eq_true] at h
  rcases h with (h | h) | (h | h)
  · simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq] at h
    exact .inl ⟨h.1.1.1.1, h.1.1.1.2, h.1.1.2, h.1.2, h.2⟩
  · simp only [Bool.and_eq_true, beq_iff_eq] at h
    exact .inr (.inl ⟨h.1.1.1, h.1.1.2, by simpa using h.1.2, h.2⟩)
  · simp only [Bool.and_eq_true, beq_iff_eq] at h
    exact .inr (.inr (.inl ⟨h.1.1, h.1.2, h.2⟩))
  · simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq] at h
    exact .inr (.inr (.inr ⟨h.1.1.1, h.1.1.2, h.1.2, h.2⟩))

theorem agent?_issue {st st' : State} (h : agIss st' = agIss st) {k : String} {a : Agent} (ha : st'.agent? k = some a) :
    ∃ a', st.agent? k = some a' ∧ a'.issue = a.issue := by
  have := agentIssue_congr h k
  rw [ha] at this
  cases hs : st.agent? k with
  | none => rw [hs] at this; cases this
  | some a' => rw [hs] at this; exact ⟨a', rfl, (Option.some.inj this).symm⟩

theorem agent?_issue' {st st' : State} (h : agIss st' = agIss st) {k : String} {a : Agent} (ha : st.agent? k = some a) :
    ∃ a', st'.agent? k = some a' ∧ a'.issue = a.issue := agent?_issue h.symm ha

/-! ## The issue facts' status -/

theorem issueFactsSet_status (c : Ctx) (ev : IssueFacts) :
    ∀ i, (c.issueFactsSet ev).s.issue? ev.issue = some i → i.status = ev.status := by
  intro i hi
  unfold Ctx.issueFactsSet at hi
  dsimp only at hi
  split at hi
  · rename_i hn; rw [hn] at hi; cases hi
  · rw [Ctx.modIssue_issue? _ _ (fun i => { i with status := ev.status }) (fun _ => rfl)] at hi
    obtain ⟨j, -, rfl⟩ := Option.map_eq_some_iff.1 hi
    rfl

theorem issueFactsSet_pn (c : Ctx) (ev : IssueFacts) :
    (c.issueFactsSet ev).s.paused = c.s.paused ∧ (c.issueFactsSet ev).s.now = c.s.now := by
  let pn (d : Ctx) : Bool × Core.Time := (d.s.paused, d.s.now)
  have hm : ∀ (d : Ctx) k f, pn (d.modIssue k f) = pn d := fun _ _ _ => rfl
  have hmo : ∀ (d : Ctx) k f, pn (d.modOp k f) = pn d := fun _ _ _ => rfl
  have hem : ∀ (d : Ctx) x, pn (d.emit_ x) = pn d := fun _ _ => rfl
  have hite : ∀ (p : Prop) [Decidable p] (a b : Ctx), pn (if p then a else b) = if p then pn a else pn b := by
    intro p _ a b; split <;> rfl
  have hn : pn (c.issueOrNew ev.issue) = pn c := by unfold Ctx.issueOrNew; split <;> rfl
  have h : pn (c.issueFactsSet ev) = pn c := by
    unfold Ctx.issueFactsSet
    dsimp only
    split
    · rw [hm, hn]
    · simp only [hm, hmo, hite, hem, ite_self, hn]
  exact ⟨congrArg (·.1) h, congrArg (·.2) h⟩

/-! ## The handlers of the waits' events -/

theorem Start.waitDeclared {c : Ctx} {ev : WaitDeclared} (h : Start s e T c) (he : e.kind = EventWaitDeclared)
    (hev : e.waitDeclared = ev) : HP s e T (c.waitDeclared ev) := by
  unfold Ctx.waitDeclared
  split
  · exact h.hp
  · rename_i hle
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, Bool.not_eq_true] at hle
    have hsl : ev.wait.toList.contains '/' = false := hle.2
    split
    · exact h.hp
    · rename_i hn
      extract_lets c2 w o
      have h2 : HP s e T c2 := by
        simp only [c2]; split
        · rename_i old hold
          have hmem : old ∈ s.waits := h.waits ▸ List.mem_of_find?_eq_some hold
          have hag : old.agent = ev.agent := by simpa using List.find?_some hold
          exact h.hp.endWait fun _ => ⟨rfl, .inl ⟨old, hmem, rfl, rfl⟩,
            .inl ⟨he, rfl, old, hmem, by rw [hev]; exact hag, rfl, rfl⟩⟩
        · exact h.hp
      have hag2 : c2.s.agents = c.s.agents := by
        simp only [c2]; split
        · exact (Ctx.endWait_frame ..).1
        · rfl
      have hknown : ev.agent ∈ c2.s.agents.map (·.key) := by
        rw [hag2, ← agent?_isSome_iff]
        cases hx : c.s.agent? ev.agent <;> simp_all
      have hfin : ∀ (d : Ctx) (ep : Int64), HP s e T d → d.s.agents = c2.s.agents →
          (ep ≠ 0 → keptOK s (opens d.out) { w with episode := ep }) →
          HP s e T (d.setS { d.s with waits := putBy (·.agent) { w with episode := ep } d.s.waits }) := by
        intro d ep hd hda hk
        refine hd.setWaits (fun x hx => ?_) ⟨nodup_putBy hd.wk.1, fun x hx => ?_, fun x hx => ?_⟩
        · rcases mem_putBy hx with rfl | hx
          · exact ⟨fun hdue => absurd (show false = true from hdue) (by decide), hk,
              fun hdue => absurd (show false = true from hdue) (by decide)⟩
          · exact hd.gv.wv x hx
        · rcases mem_putBy hx with rfl | hx
          · exact hsl
          · exact hd.wk.2.1 x hx
        · rcases mem_putBy hx with rfl | hx
          · show ev.agent ∈ d.s.agents.map (·.key)
            rw [hda]; exact hknown
          · exact hd.wk.2.2 x hx
      by_cases ho : o = true
      · rw [ite_eq_left ho]
        simp only [Ctx.openWait_eq]
        let y : Effect := {
          kind := EffectOpen, id := c2.s.lastEffect + 1,
          «open» := {
            kind := KindWait, subject := waitSubject w, episode := c2.s.lastEpisode + 1,
            owner := c2.s.waitOwner w.agent, workLimit := "", «until» := w.until } }
        have hy : y ∈ opens (c2.openWaitC w).out := by
          rw [Ctx.openWaitC_eq, Ctx.emit__out, opens_append_open rfl]
          exact List.mem_append_right _ (List.mem_singleton_self _)
        exact hfin _ _ (h2.openWaitC w) rfl fun _ => .inr ⟨y, hy, rfl, rfl, rfl⟩
      · rw [ite_eq_right ho]
        exact hfin _ _ h2 rfl fun h0 => absurd rfl h0

theorem Start.waitEnded {c : Ctx} {ev : WaitEnded} (h : Start s e T c) (he : e.kind = EventWaitEnded)
    (hev : e.waitEnded = ev) : HP s e T (c.waitEnded ev) := by
  unfold Ctx.waitEnded
  dsimp only
  split
  · exact h.hp.emit_other ⟨by simp, by simp⟩
  split
  · exact h.hp
  · rename_i w hw
    rw [find_namedBy] at hw
    have hmem : w ∈ s.waits := h.waits ▸ List.mem_of_find?_eq_some hw
    have hnb : namedBy e.waitEnded w = true := hev ▸ List.find?_some hw
    split
    · rename_i hf
      simp only [beq_iff_eq] at hf
      refine h.hp.modWait (fun _ => ⟨rfl, rfl⟩) fun x hx hxa hxi =>
        ⟨fun _ _ => .inr (.inl ⟨he, by rw [hev]; exact hf, w, hmem, hnb, ?_⟩),
          fun _ => .inl ⟨x, h.waits ▸ hx, rfl, rfl, rfl, rfl⟩, fun hd => ?_⟩
      · simp only [waitSubject, hxa, hxi]
      · simp only [Bool.or_eq_true, decide_eq_true_eq] at hd
        rcases hd with hd | hd
        · exact .inl ⟨x, h.waits ▸ hx, rfl, rfl, hd⟩
        · exact .inr (.inl (h.hp.now ▸ hd))
    · split
      · rename_i _ hr
        simp only [beq_iff_eq] at hr
        exact (h.hp.removeWait w).moot fun hep =>
          ⟨rfl, w, hmem, rfl, rfl, hep, withdrawn_runEnd he (by rw [hev]; exact hr) hnb⟩
      · exact h.hp.endWait fun _ => ⟨rfl, .inl ⟨w, hmem, rfl, rfl⟩,
          .inr (.inl ⟨he, by rw [hev], w, hmem, hnb, rfl, rfl⟩)⟩

theorem Start.workPoint {c : Ctx} {ev : WorkPoint} (h : Start s e T c) (he : e.kind = EventWorkPoint)
    (hev : e.workPoint = ev) : HP s e T (c.workPoint ev) := by
  unfold Ctx.workPoint
  split
  · exact h.hp
  · split
    · exact h.hp
    · rename_i v hv
      have hmem : v ∈ s.waits := h.waits ▸ List.mem_of_find?_eq_some hv
      have hp := List.find?_some hv
      simp only [Bool.and_eq_true, beq_iff_eq] at hp
      simp only [Ctx.wake_eq]
      split
      · exact h.hp.wakeC fun _ => ⟨rfl, .inl ⟨v, hmem, rfl, rfl⟩,
          .inr (.inr ⟨rfl, .inl ⟨he, by rw [hev, hp.1], by rw [hev, hp.2]⟩⟩)⟩
      · rename_i hwoke
        rw [wakeC_of_not hwoke]
        refine h.hp.modWait (fun _ => ⟨rfl, rfl⟩) fun x hx hxa _ => ?_
        have hxv : x = v := wait_unique h.nd (h.waits ▸ hx) hmem hxa
        subst hxv
        exact ⟨fun _ _ => .inl ⟨he, by rw [hev]; exact hp.1.symm, by rw [hev]; exact hp.2.symm⟩,
          fun _ => .inl ⟨x, hmem, rfl, rfl, rfl, rfl⟩, fun _ => .inr (.inr ⟨he, by rw [hev]; exact hp.1.symm⟩)⟩

theorem HP.mootWaits {c : Ctx} {inA : Agent → Bool} {b : Core.Withdrawal} (h : HP s e T c) (hw : c.s.waits = s.waits)
    (hwhy : ∀ w ∈ s.waits, ∀ a, c.s.agent? w.agent = some a → a.issue ≠ "" → inA a = true → w.episode ≠ 0 →
      withdrawnBy s e w b = true) : HP s e T (c.mootWaits inA b) := by
  unfold Ctx.mootWaits
  refine foldl_inv_mem' (P := fun d : Ctx => HP s e T d ∧ ip d = ip c) (Q := fun d => HP s e T d) c.s.waits ?_ c
    ⟨h, rfl⟩ fun _ h => h.1
  intro d w hw' ⟨hd, hip⟩
  have hmem : w ∈ s.waits := hw ▸ hw'
  try dsimp only
  split
  · rename_i a ha
    split
    · exact ⟨hd, hip⟩
    · rename_i hskip
      simp only [Bool.or_eq_true, beq_iff_eq, Bool.not_eq_true', not_or, Bool.not_eq_false] at hskip
      have h1 := hd.moot (w := w) (b := b) fun hep =>
        ⟨rfl, w, hmem, rfl, rfl, hep, hwhy w hmem a ((agent?_of_ip hip _).symm.trans ha) hskip.1.1 hskip.1.2 hep⟩
      refine ⟨h1.modWait (fun _ => ⟨rfl, rfl⟩) fun x hx _ _ =>
        ⟨fun _ h0 => absurd rfl h0, fun h0 => absurd rfl h0, fun hdx => ?_⟩, ?_⟩
      · simp only [Bool.or_eq_true, decide_eq_true_eq] at hdx
        rcases hdx with hdx | hdx
        · exact (h1.gv.wv x hx).2.2 hdx
        · exact .inr (.inl (hd.now ▸ hdx))
      · exact (ip_moot d w b).trans hip
  · exact ⟨hd, hip⟩

/-- Waits are keyed by agent, so the wait `modWait` reopens is the one `openWait` opened, and it keeps
the `Until` its Open takes. -/
theorem HP.reopenWaits {c : Ctx} {inA : Agent → Bool} (h : HP s e T c) (hw : c.s.waits = s.waits)
    (hnd : (s.waits.map (·.agent)).Nodup) : HP s e T (c.reopenWaits inA) := by
  unfold Ctx.reopenWaits
  refine foldl_inv_mem' (P := fun d : Ctx => HP s e T d ∧
      (∀ x ∈ d.s.waits, ∃ v ∈ s.waits, v.agent = x.agent ∧ v.id = x.id ∧ v.until = x.until) ∧
      (∀ x ∈ d.s.waits, x.due = true → ∃ w0 ∈ s.waits, waitSubject w0 = waitSubject x ∧ w0.due = true))
    (Q := fun d => HP s e T d) c.s.waits ?_ c
    ⟨h, fun x hx => ⟨x, hw ▸ hx, rfl, rfl, rfl⟩, fun x hx hd => ⟨x, hw ▸ hx, rfl, hd⟩⟩ fun _ h => h.1
  intro d w hw' ⟨hd, hu, hdu⟩
  have hmem : w ∈ s.waits := hw ▸ hw'
  try dsimp only
  split
  · split
    · exact ⟨hd, hu, hdu⟩
    · split
      · exact ⟨hd, hu, hdu⟩
      · simp only [Ctx.openWait_eq]
        let y : Effect := {
          kind := EffectOpen, id := d.s.lastEffect + 1,
          «open» := {
            kind := KindWait, subject := waitSubject w, episode := d.s.lastEpisode + 1,
            owner := d.s.waitOwner w.agent, workLimit := "", «until» := w.until } }
        have hy : y ∈ opens (d.openWaitC w).out := by
          rw [Ctx.openWaitC_eq, Ctx.emit__out, opens_append_open rfl]
          exact List.mem_append_right _ (List.mem_singleton_self _)
        have h1 := hd.openWaitC w
        refine ⟨h1.modWait (fun _ => ⟨rfl, rfl⟩) fun x hx hxa hxi =>
          ⟨fun hdx _ => .inr (.inr (hdu x hx hdx)), fun _ => .inr ⟨y, hy, ?_, rfl, ?_⟩, (h1.gv.wv x hx).2.2⟩,
          fun x' hx' => ?_, fun x' hx' hd' => ?_⟩
        · show waitSubject w = waitSubject x
          simp only [waitSubject, hxa, hxi]
        · obtain ⟨v, hv, hva, -, hvu⟩ := hu x hx
          have hvw := wait_unique hnd hv hmem (hva.trans hxa)
          subst hvw
          exact hvu
        · obtain ⟨x, hx, hx1 | ⟨hx1, -⟩⟩ := mem_modWait hx'
          · rw [hx1]; exact hu x hx
          · rw [hx1]; exact hu x hx
        · obtain ⟨x, hx, hx1 | ⟨hx1, -⟩⟩ := mem_modWait hx'
          · rw [hx1] at hd' ⊢; exact hdu x hx hd'
          · rw [hx1] at hd' ⊢; exact hdu x hx hd'
  · exact ⟨hd, hu, hdu⟩

theorem HP.endWaitsAtClose {c : Ctx} {inA : Agent → Bool} (h : HP s e T c) (hw : c.s.waits = s.waits)
    (hwhy : ∀ w ∈ s.waits, (c.s.agent? w.agent).any inA = true → w.episode ≠ 0 →
      withdrawnBy s e w Core.RunEnd = true) : HP s e T (c.endWaitsAtClose inA) := by
  unfold Ctx.endWaitsAtClose
  dsimp only
  obtain ⟨hd, hdw, -⟩ := foldl_inv_mem
    (P := fun d : Ctx => HP s e T d ∧ d.s.waits = c.s.waits ∧ ip d = ip c)
    (g := fun d w => d.moot w Core.RunEnd) (c.s.waits.filter fun w => (c.s.agent? w.agent).any inA)
    (fun d w hwm ⟨hd, hdw, hip⟩ =>
      have hm := List.mem_filter.1 hwm
      ⟨hd.moot fun hep => ⟨rfl, w, hw ▸ hm.1, rfl, rfl, hep, hwhy w (hw ▸ hm.1) hm.2 hep⟩,
        (Ctx.moot_waits ..).trans hdw, (ip_moot ..).trans hip⟩) c ⟨h, rfl, rfl⟩
  refine hd.setWaits (hd.gv.wv.sub fun x hx => hdw ▸ (List.mem_filter.1 hx).1) (hd.wk.of ?_ fun _ hk => hk)
  rw [hdw]; exact WL.filter _ _

theorem Start.issueFacts {c : Ctx} {ev : IssueFacts} (h : Start s e T c) (he : e.kind = EventIssueFacts)
    (hev : e.issueFacts = ev) : HP s e T (c.issueFacts ev) := by
  unfold Ctx.issueFacts
  dsimp only
  obtain ⟨hw, -, ho, hag⟩ := c.issueFactsSet_frame ev
  have h1 : HP s e T (c.issueFactsSet ev) :=
    h.hp.of_frame hw ho (issueFactsSet_pn c ev).2 (by rw [hag]; exact fun _ hk => hk)
  have hw1 : (c.issueFactsSet ev).s.waits = s.waits := hw.trans h.waits
  have hag1 : agIss (c.issueFactsSet ev).s = agIss s := by simp only [agIss, hag]; exact h.ag
  have hprev : ((c.s.issue? ev.issue).map (·.status)).getD "" = s.statusOf e.issueFacts.issue := by
    simp only [State.statusOf, State.issue?, h.issues, hev]
  have hof : ∀ w : Wait, ∀ a, (c.issueFactsSet ev).s.agent? w.agent = some a → (a.issue == ev.issue) = true →
      (s.agent? w.agent).any (·.issue == e.issueFacts.issue) = true := by
    intro w a ha hin
    obtain ⟨a', ha', hai⟩ := agent?_issue hag1 ha
    rw [ha', hev]; simpa [hai] using hin
  split
  · rename_i hc
    simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq, hprev] at hc
    refine h1.mootWaits hw1 fun w _ a ha hai hin _ =>
      withdrawn_backlog he (by rw [hev]; exact hc.2) hc.1 ?_ (hof w a ha hin)
    rw [hev, ← (beq_iff_eq.1 hin)]; exact hai
  · split
    · exact h1.reopenWaits hw1 h.nd
    · split
      · rename_i _ _ hc
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq, hprev] at hc
        refine h1.endWaitsAtClose hw1 fun w _ hin _ => ?_
        cases ha : (c.issueFactsSet ev).s.agent? w.agent with
        | none => rw [ha] at hin; cases hin
        | some a =>
          rw [ha] at hin
          exact withdrawn_closed he (by rw [hev]; exact hc.2) hc.1 (hof w a ha hin)
      · exact h1

theorem Start.pauseSet {c : Ctx} {p : Bool} (h : Start s e T c) (he : e.kind = EventPauseSet) (hp : e.paused = p) :
    HP s e T (c.pauseSet p) := by
  unfold Ctx.pauseSet
  dsimp only
  have h1 : HP s e T (c.setS { c.s with paused := p }) := h.hp.setS { c.s with paused := p } rfl rfl rfl
  split
  · rename_i hc
    simp only [Bool.and_eq_true, Bool.not_eq_true'] at hc
    refine h1.mootWaits h.waits fun w _ a ha hai _ _ => withdrawn_pause he (hp.trans hc.1) (h.paused ▸ hc.2) ?_
    obtain ⟨a', ha', hai'⟩ := agent?_issue (st' := (c.setS { c.s with paused := p }).s) h.ag ha
    rw [ha']; simpa [hai'] using hai
  · split
    · exact h1.reopenWaits h.waits h.nd
    · exact h1

/-! ## The other handlers -/

abbrev DK (c d : Ctx) : Prop :=
  d.s.waits = c.s.waits ∧ d.out = c.out ∧ d.s.now = c.s.now ∧
    ∀ k ∈ c.s.agents.map (·.key), k ∈ d.s.agents.map (·.key)

theorem DK.refl (c : Ctx) : DK c c := ⟨rfl, rfl, rfl, fun _ h => h⟩

theorem DK.modAgent {c d : Ctx} (h : DK c d) (k : String) (f : Agent → Agent) (hf : ∀ a, (f a).key = a.key) :
    DK c (d.modAgent k f) :=
  ⟨h.1, h.2.1, h.2.2.1, fun k' hk => by rw [keys_modAgent _ _ _ hf]; exact h.2.2.2 k' hk⟩

theorem DK.put (c : Ctx) (a : Agent) : DK c (c.setS { c.s with agents := putBy (·.key) a c.s.agents }) :=
  ⟨rfl, rfl, rfl, fun _ hk => keys_putBy _ hk⟩

theorem desired_dk (c : Ctx) (ev : Desired) : DK c (c.desired ev) := by
  unfold Ctx.desired
  dsimp only
  repeat' split
  all_goals
    repeat (apply DK.modAgent _ _ _ (fun a => by (try split) <;> simp))
    first
      | exact DK.refl c
      | exact DK.put c _

theorem Start.desired {c : Ctx} (h : Start s e T c) (ev : Desired) : HP s e T (c.desired ev) :=
  have hd := desired_dk c ev
  h.hp.of_frame hd.1 (by rw [hd.2.1]) hd.2.2.1 hd.2.2.2

theorem Start.podSeen {c : Ctx} (h : Start s e T c) (ev : PodSeen) : HP s e T (c.podSeen ev) := by
  unfold Ctx.podSeen
  obtain ⟨hw, -, ho, hag⟩ := c.issueOrNew_frame ev.issue
  have hn : (c.issueOrNew ev.issue).s.now = c.s.now := by unfold Ctx.issueOrNew; split <;> rfl
  have h1 : HP s e T (c.issueOrNew ev.issue) :=
    h.hp.of_frame hw (by rw [ho]) hn (by rw [hag]; exact fun _ hk => hk)
  exact h1.of_wq (Ctx.wq_setPod ..)

theorem Start.apply {c : Ctx} (h : Start s e T c) : HP s e T (c.apply e) := by
  have hd : ∀ {c₁ c₂ : Ctx} {p : Prop} [Decidable p], (p → HP s e T c₁) → (¬p → HP s e T c₂) →
      HP s e T (if p then c₁ else c₂) := by
    intro c₁ c₂ p _ h₁ h₂; split
    · exact h₁ ‹_›
    · exact h₂ ‹_›
  unfold Ctx.apply
  dsimp only
  refine hd (fun _ => h.desired _) fun _ => ?_
  refine hd (fun hk => h.issueFacts (by simpa using hk) rfl) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_admitted _ _)) fun _ => ?_
  refine hd (fun hk => h.pauseSet (by simpa using hk) rfl) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_replacePod _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_drift _ _)) fun _ => ?_
  refine hd (fun _ => h.podSeen _) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_need _ _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_need _ _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_retry _ _)) fun _ => ?_
  refine hd (fun hk => h.waitDeclared (by simpa using hk) rfl) fun _ => ?_
  refine hd (fun hk => h.waitEnded (by simpa using hk) rfl) fun _ => ?_
  refine hd (fun hk => h.workPoint (by simpa using hk) rfl) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_forget _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_stopAsked _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_ended _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (wq_foldl _ (fun c b => Ctx.wq_ended c b) _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_inventory _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_stale _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_registered _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_registerRefused _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_ready _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_begin _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_result _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_replace _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_fail _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_progress _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_work _ _ _)) fun _ => ?_
  refine hd (fun _ => h.hp.of_wq (Ctx.wq_releaseKept _ _)) fun _ => ?_
  exact h.hp

end Sessions.C5R
