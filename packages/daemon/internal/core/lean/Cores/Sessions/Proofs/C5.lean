import Cores.Sessions.Proofs.Waits

/-!
# `c5_waits`

The deadlines keep `wq`; the event's handler emits the opens, closes and moots `GW` admits, its
opens under the episodes after `s.lastEpisode` in order; the settle loop only closes waits a wake
ends, which `WI` admits; the facts and the alarm keep `wq`.
-/

namespace Sessions

variable {s : State} {e : Event}

def consec (s : State) (O : List Effect) : Prop :=
  O.map (·.open.episode) = (List.range O.length).map (fun n => s.lastEpisode + 1 + n.toInt64)

theorem consec_nil : consec s [] := rfl

theorem consec_snoc {O : List Effect} {y : Effect} (h : consec s O)
    (hy : y.open.episode = s.lastEpisode + 1 + O.length.toInt64) : consec s (O ++ [y]) := by
  unfold consec at *
  simp only [List.map_append, List.length_append, List.length_singleton, List.range_succ, h, hy,
    List.map_cons, List.map_nil]

theorem episode_next (a : Int64) (n : Nat) : a + n.toInt64 + 1 = a + 1 + n.toInt64 := by
  rw [Int64.add_assoc, Int64.add_comm _ 1, ← Int64.add_assoc]

theorem toInt64_succ (n : Nat) : (n + 1).toInt64 = n.toInt64 + 1 := by
  simp only [Nat.toInt64, Int64.ofNat_add]
  rfl

/-! ## Facts the waits' functions keep -/

def wp (c : Ctx) := (c.s.lastEpisode, c.s.now, agIss c.s, isOwn c.s, opens c.out)

theorem opens_nil_of {c : Ctx} (h : c.out.filter isW = []) : opens c.out = [] := by
  rw [opens_filterW, h]; rfl

theorem Ctx.wp_removeWait (c : Ctx) (w : Wait) : wp (c.removeWait w) = wp c := rfl
theorem Ctx.wp_modWait (c : Ctx) (w : Wait) (f : Wait → Wait) : wp (c.modWait w f) = wp c := rfl

theorem wp_emit_ {c : Ctx} {x : Effect} (h : x.kind ≠ EffectOpen) : wp (c.emit_ x) = wp c := by
  simp only [wp, Ctx.emit__out, Ctx.emit__s]
  rw [opens_append_of (by exact h)]
  rfl

theorem Ctx.wp_endWait (c : Ctx) (w : Wait) (o : String) : wp (c.endWait w o) = wp c := by
  unfold Ctx.endWait; dsimp only; split
  · rw [wp_emit_ (by simp), Ctx.wp_removeWait]
  · exact Ctx.wp_removeWait c w

theorem Ctx.wp_moot (c : Ctx) (w : Wait) (b : String) : wp (c.moot w b) = wp c := by
  unfold Ctx.moot; split
  · exact wp_emit_ (by simp)
  · rfl

theorem Ctx.wp_wakeC (c : Ctx) (w : Wait) : wp (c.wakeC w) = wp c := by
  unfold Ctx.wakeC Ctx.wake; split
  · dsimp only; rw [Ctx.wp_endWait, wp_emit_ (by simp)]
  · rfl

theorem Ctx.wakeC_waits (c : Ctx) (w : Wait) : ∀ x ∈ (c.wakeC w).s.waits, x ∈ c.s.waits := by
  unfold Ctx.wakeC Ctx.wake; split
  · dsimp only
    unfold Ctx.endWait; dsimp only
    split
    · intro x hx; exact (List.mem_filter.1 hx).1
    · intro x hx; exact (List.mem_filter.1 hx).1
  · intro x hx; exact hx

theorem opens_of_wp {c c' : Ctx} (h : wp c' = wp c) : opens c'.out = opens c.out := congrArg (·.2.2.2.2) h
theorem lastEp_of_wp {c c' : Ctx} (h : wp c' = wp c) : c'.s.lastEpisode = c.s.lastEpisode := congrArg (·.1) h
theorem now_of_wp {c c' : Ctx} (h : wp c' = wp c) : c'.s.now = c.s.now := congrArg (·.2.1) h
theorem owner_of_wp {c c' : Ctx} (h : wp c' = wp c) : c'.s.waitOwner = c.s.waitOwner :=
  waitOwner_congr (congrArg (·.2.2.1) h) (congrArg (·.2.2.2.1) h)

theorem GW.modWait {c : Ctx} {w : Wait} {f : Wait → Wait} (g : GW s e c)
    (hf : ∀ x, waitSubject (f x) = waitSubject x)
    (h : ∀ x ∈ c.s.waits, x.agent = w.agent → x.id = w.id →
      ((f x).due = true → (f x).episode ≠ 0 → dueCause s e (waitSubject x)) ∧
      ((f x).episode ≠ 0 → storedWait s (waitSubject x) (f x).episode ∨
        opened (opens c.out) (waitSubject x) (f x).episode)) :
    GW s e (c.modWait w f) := by
  unfold Ctx.modWait
  refine g.setWaits fun x' hx' => ?_
  obtain ⟨x, hx, rfl⟩ := List.mem_map.1 hx'
  split
  · rename_i hm
    simp only [Bool.and_eq_true, beq_iff_eq] at hm
    rw [hf]; exact h x hx hm.1 hm.2
  · exact g.wi x hx

theorem foldl_inv_mem {β : Type} {P : Ctx → Prop} {g : Ctx → β → Ctx} :
    ∀ (xs : List β), (∀ c b, b ∈ xs → P c → P (g c b)) → ∀ (c : Ctx), P c → P (xs.foldl g c)
  | [], _, _, hc => hc
  | x :: xs, h, c, hc =>
    foldl_inv_mem xs (fun c b hb => h c b (List.mem_cons_of_mem _ hb)) (g c x) (h c x (List.mem_cons_self ..) hc)

/-! ## The handlers of the waits' events -/

/-- The state an event's handler starts from: `s` after its deadlines. -/
structure AS (s : State) (e : Event) (c : Ctx) : Prop where
  waits : c.s.waits = s.waits
  lastEp : c.s.lastEpisode = s.lastEpisode
  now : c.s.now = max s.now e.at
  outW : c.out.filter isW = []
  ag : agIss c.s = agIss s
  gw : GW s e c

theorem AS.opens_nil {c : Ctx} (h : AS s e c) : opens c.out = [] := opens_nil_of h.outW

theorem toInt64_zero : (0 : Nat).toInt64 = 0 := rfl

theorem AS.waitDeclared {c : Ctx} {ev : WaitDeclared} (h : AS s e c) (he : e.kind = EventWaitDeclared)
    (hev : e.waitDeclared = ev) :
    GW s e (c.waitDeclared ev) ∧ consec s (opens (c.waitDeclared ev).out) ∧
      (ev.for > 0 → ev.wait.toList.contains '/' = false → (c.s.agent? ev.agent).isSome →
        (opens (c.waitDeclared ev).out).length = 1) := by
  unfold Ctx.waitDeclared
  split
  · rename_i hle
    refine ⟨h.gw, by rw [h.opens_nil]; exact consec_nil, fun hgt hsl _ => absurd hle ?_⟩
    simp only [Bool.or_eq_true, decide_eq_true_eq, hsl, Bool.false_eq_true, or_false]
    exact Int64.not_le.2 hgt
  · rename_i hle
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, Bool.not_eq_true] at hle
    have hgt : ev.for > 0 := Int64.not_le.1 hle.1
    have hsl : ev.wait.toList.contains '/' = false := hle.2
    split
    · rename_i hn
      refine ⟨h.gw, by rw [h.opens_nil]; exact consec_nil, fun _ _ hs => ?_⟩
      cases hx : c.s.agent? ev.agent <;> simp [hx] at hn hs
    · extract_lets c2 w
      simp only [Ctx.openWait_eq]
      have hwp2 : wp c2 = wp c := by
        simp only [c2]; split
        · exact Ctx.wp_endWait ..
        · rfl
      have g2 : GW s e c2 := by
        simp only [c2]; split
        · rename_i old hold
          have hmem : old ∈ s.waits := h.waits ▸ List.mem_of_find?_eq_some hold
          refine h.gw.endWait fun _ => ⟨rfl, .inl ⟨old, hmem, rfl, rfl⟩, .inl ⟨he, rfl⟩⟩
        · exact h.gw
      have hop2 : opens c2.out = [] := (opens_of_wp hwp2).trans h.opens_nil
      have hlast2 : c2.s.lastEpisode = s.lastEpisode := (lastEp_of_wp hwp2).trans h.lastEp
      have hnow2 : c2.s.now = max s.now e.at := (now_of_wp hwp2).trans h.now
      have g3 : GW s e (c2.openWaitC w) := by
        refine g2.openWait ⟨rfl, rfl, .inl ⟨he, hev ▸ hgt, hev ▸ hsl, ?_, ?_, ?_, ?_⟩⟩
        · show ev.agent ++ "/" ++ ev.wait = e.waitDeclared.agent ++ "/" ++ e.waitDeclared.wait; rw [hev]
        · show c2.s.lastEpisode + 1 = s.lastEpisode + 1; rw [hlast2]
        · show c2.s.waitOwner ev.agent = c2.s.waitOwner e.waitDeclared.agent; rw [hev]
        · show c2.s.now + ev.for = max s.now e.at + e.waitDeclared.for; rw [hnow2, hev]
      let y : Effect := {
        kind := EffectOpen, id := c2.s.lastEffect + 1,
        «open» := {
          kind := KindWait, subject := waitSubject w, episode := c2.s.lastEpisode + 1,
          owner := c2.s.waitOwner w.agent, workLimit := "", «until» := w.until } }
      have hop3 : opens (c2.openWaitC w).out = [y] := by
        rw [Ctx.openWaitC_eq, Ctx.emit__out, opens_append_open rfl]
        simp only [Ctx.setS_out, hop2, List.nil_append]
        rfl
      refine ⟨?_, ?_, fun _ _ _ => ?_⟩
      · refine g3.setWaits fun x hx => ?_
        rcases mem_putBy hx with rfl | hx
        · refine ⟨fun hd => absurd hd (by simp), fun _ => .inr ?_⟩
          rw [show (c2.openWaitC w).out = (c2.openWaitC w).out from rfl, hop3]
          exact ⟨_, List.mem_singleton_self _, rfl, rfl⟩
        · exact g3.wi x hx
      · show consec s (opens (c2.openWaitC w).out)
        rw [hop3]
        show [c2.s.lastEpisode + 1] = [s.lastEpisode + 1 + (0 : Nat).toInt64]
        rw [hlast2, toInt64_zero, Int64.add_zero]
      · show (opens (c2.openWaitC w).out).length = 1
        rw [hop3]; rfl

theorem AS.waitEnded {c : Ctx} {ev : WaitEnded} (h : AS s e c) (he : e.kind = EventWaitEnded)
    (hev : e.waitEnded = ev) : GW s e (c.waitEnded ev) ∧ opens (c.waitEnded ev).out = [] := by
  unfold Ctx.waitEnded
  dsimp only
  split
  · exact ⟨h.gw, h.opens_nil⟩
  · rename_i w hw
    have hmem : w ∈ s.waits := by
      rw [← h.waits]; split at hw <;> exact List.mem_of_find?_eq_some hw
    split
    · rename_i hf
      simp only [beq_iff_eq] at hf
      refine ⟨h.gw.modWait (fun _ => rfl) fun x hx _ _ => ⟨fun _ _ => .inr (.inl ⟨he, hev ▸ hf⟩), fun _ =>
        .inl ⟨x, h.waits ▸ hx, rfl, rfl⟩⟩, ?_⟩
      rw [opens_of_wp (Ctx.wp_modWait ..)]; exact h.opens_nil
    · split
      · rename_i _ hr
        simp only [beq_iff_eq] at hr
        refine ⟨(h.gw.removeWait w).moot fun _ => ⟨rfl, ⟨w, hmem, rfl, rfl⟩, .inr (.inr ⟨he, hev ▸ hr, rfl⟩)⟩, ?_⟩
        rw [opens_of_wp (Ctx.wp_moot ..), opens_of_wp (Ctx.wp_removeWait ..)]; exact h.opens_nil
      · refine ⟨h.gw.endWait fun _ => ⟨rfl, .inl ⟨w, hmem, rfl, rfl⟩, .inr (.inl ⟨he, hev ▸ rfl⟩)⟩, ?_⟩
        rw [opens_of_wp (Ctx.wp_endWait ..)]; exact h.opens_nil

theorem AS.workPoint {c : Ctx} {ev : WorkPoint} (h : AS s e c) (he : e.kind = EventWorkPoint) :
    GW s e (c.workPoint ev) ∧ opens (c.workPoint ev).out = [] := by
  unfold Ctx.workPoint
  split
  · exact ⟨h.gw, h.opens_nil⟩
  · split
    · exact ⟨h.gw, h.opens_nil⟩
    · rename_i w hw
      have hmem : w ∈ s.waits := h.waits ▸ List.mem_of_find?_eq_some hw
      simp only [Ctx.wake_eq]
      have g1 : GW s e (c.wakeC w) := h.gw.wake fun _ => ⟨rfl, .inl ⟨w, hmem, rfl, rfl⟩, .inr (.inr ⟨rfl, .inl he⟩)⟩
      have hop1 : opens (c.wakeC w).out = [] := (opens_of_wp (Ctx.wp_wakeC ..)).trans h.opens_nil
      split
      · exact ⟨g1, hop1⟩
      · refine ⟨g1.modWait (fun _ => rfl) fun x hx _ _ => ⟨fun _ _ => .inl he, fun hep => g1.wi x hx |>.2 hep⟩, ?_⟩
        rw [opens_of_wp (Ctx.wp_modWait ..)]; exact hop1

/-- The withdrawal of each open wait of the agents `inA` names, each moot naming a wait of `s`. -/
theorem GW.mootWaits {c : Ctx} {inA : Agent → Bool} {b : Core.Withdrawal} (g : GW s e c) (hw : c.s.waits = s.waits)
    (hc : mootCause e b) : GW s e (c.mootWaits inA b) ∧ opens (c.mootWaits inA b).out = opens c.out := by
  unfold Ctx.mootWaits
  refine foldl_inv_mem (P := fun c' => GW s e c' ∧ opens c'.out = opens c.out) _ ?_ c ⟨g, rfl⟩
  intro c' w hw' ⟨g', hop'⟩
  have hmem : w ∈ s.waits := hw ▸ hw'
  try dsimp only
  split
  · split
    · exact ⟨g', hop'⟩
    · rename_i hskip
      have g1 := g'.moot (w := w) (b := b) fun _ => ⟨rfl, ⟨w, hmem, rfl, rfl⟩, hc⟩
      refine ⟨g1.modWait (fun _ => rfl) fun x _ _ _ => ⟨fun _ h0 => absurd rfl h0, fun h0 => absurd rfl h0⟩, ?_⟩
      rw [opens_of_wp (Ctx.wp_modWait ..), opens_of_wp (Ctx.wp_moot ..)]; exact hop'
  · exact ⟨g', hop'⟩

theorem foldl_inv_mem' {β : Type} {P Q : Ctx → Prop} {g : Ctx → β → Ctx} (xs : List β)
    (h : ∀ c b, b ∈ xs → P c → P (g c b)) (c : Ctx) (hc : P c) (hq : ∀ c, P c → Q c) : Q (xs.foldl g c) :=
  hq _ (foldl_inv_mem xs h c hc)

/-- The kept waits of the agents `inA` names, opened again under the next episodes in order. -/
theorem GW.reopenWaits {c : Ctx} {inA : Agent → Bool} (g : GW s e c) (hw : c.s.waits = s.waits)
    (hop : opens c.out = []) (hlast : c.s.lastEpisode = s.lastEpisode) (hr : reopening e) :
    GW s e (c.reopenWaits inA) ∧ consec s (opens (c.reopenWaits inA).out) := by
  unfold Ctx.reopenWaits
  refine foldl_inv_mem' (P := fun c' => GW s e c' ∧ (∀ x ∈ c'.s.waits, x.due = true → dueCause s e (waitSubject x)) ∧
      c'.s.lastEpisode = s.lastEpisode + (opens c'.out).length.toInt64 ∧ consec s (opens c'.out))
    (Q := fun c' => GW s e c' ∧ consec s (opens c'.out)) c.s.waits ?_ c
    ⟨g, fun x hx hd => .inr (.inr ⟨x, hw ▸ hx, rfl, hd⟩), by rw [hop, hlast]; simp [toInt64_zero],
      by rw [hop]; exact consec_nil⟩ fun _ h => ⟨h.1, h.2.2.2⟩
  intro c' w hw' ⟨g', hdue, hlast', hcons⟩
  have hmem : w ∈ s.waits := hw ▸ hw'
  try dsimp only
  split
  · split
    · exact ⟨g', hdue, hlast', hcons⟩
    · rename_i hskip
      have hep0 : w.episode = 0 := Classical.byContradiction fun hz => hskip (by simp [hz])
      split
      · exact ⟨g', hdue, hlast', hcons⟩
      · simp only [Ctx.openWait_eq]
        have g1 : GW s e (c'.openWaitC w) := g'.openWait ⟨rfl, rfl, .inr ⟨hr, w, hmem, rfl, hep0, rfl, rfl⟩⟩
        let y : Effect := {
          kind := EffectOpen, id := c'.s.lastEffect + 1,
          «open» := {
            kind := KindWait, subject := waitSubject w, episode := c'.s.lastEpisode + 1,
            owner := c'.s.waitOwner w.agent, workLimit := "", «until» := w.until } }
        have hop1 : opens (c'.openWaitC w).out = opens c'.out ++ [y] := by
          rw [Ctx.openWaitC_eq, Ctx.emit__out, opens_append_open rfl]; rfl
        have hlast1 : (c'.openWaitC w).s.lastEpisode = c'.s.lastEpisode + 1 := rfl
        have hw1 : (c'.openWaitC w).s.waits = c'.s.waits := rfl
        refine ⟨?_, ?_, ?_, ?_⟩
        · refine g1.modWait (fun _ => rfl) fun x hx hag hid => ⟨fun hd _ => hdue x (hw1 ▸ hx) hd, fun _ => .inr ?_⟩
          rw [hop1]
          refine ⟨_, List.mem_append_right _ (List.mem_singleton_self _), ?_, rfl⟩
          show waitSubject w = waitSubject x
          simp only [waitSubject, hag, hid]
        · intro x hx hd
          obtain ⟨x0, hx0, rfl⟩ := List.mem_map.1 hx
          by_cases hm : (x0.agent == w.agent && x0.id == w.id) = true <;>
            simp only [hm, ↓reduceIte, Bool.false_eq_true] at hd ⊢ <;> exact hdue x0 (hw1 ▸ hx0) hd
        · show c'.s.lastEpisode + 1 = s.lastEpisode + (opens (c'.openWaitC w).out).length.toInt64
          rw [hop1, List.length_append, List.length_singleton, toInt64_succ, hlast', Int64.add_assoc]
        · show consec s (opens (c'.openWaitC w).out)
          rw [hop1]
          refine consec_snoc hcons ?_
          show c'.s.lastEpisode + 1 = _
          rw [hlast', episode_next]
  · exact ⟨g', hdue, hlast', hcons⟩

/-! ## The other handlers -/

theorem opens_of_wq {c c' : Ctx} (h : wq c' = wq c) : opens c'.out = opens c.out := by
  rw [opens_filterW, opens_filterW, show c'.out.filter isW = c.out.filter isW from congrArg (·.2.2.2.1) h]

theorem AS.of_wq {c c' : Ctx} (h : AS s e c) (hw : wq c' = wq c) : GW s e c' ∧ consec s (opens c'.out) :=
  ⟨h.gw.of_wq hw, by rw [opens_of_wq hw, h.opens_nil]; exact consec_nil⟩

theorem AS.of_noOpens {c c' : Ctx} (h : AS s e c) (hw : c'.s.waits = c.s.waits) (hout : c'.out = c.out)
    (hnd : (c'.s.agents.map (·.key)).Nodup) : GW s e c' ∧ consec s (opens c'.out) :=
  ⟨h.gw.of_noOpens hw (by rw [hout]) hnd h.opens_nil, by rw [hout, h.opens_nil]; exact consec_nil⟩

theorem Ctx.issueOrNew_frame (c : Ctx) (k : String) : (c.issueOrNew k).s.waits = c.s.waits ∧
    (c.issueOrNew k).s.lastEpisode = c.s.lastEpisode ∧ (c.issueOrNew k).out = c.out ∧
    (c.issueOrNew k).s.agents = c.s.agents := by
  unfold Ctx.issueOrNew; split <;> exact ⟨rfl, rfl, rfl, rfl⟩

def wfp (c : Ctx) := (c.s.waits, c.s.lastEpisode, c.out.filter isW, c.s.agents)

theorem wfp_emit_ (c : Ctx) (x : Effect) (h : isW x = false) : wfp (c.emit_ x) = wfp c := by
  simp only [wfp, Ctx.emit__out, List.filter_append, Ctx.emit__s]
  have : isW { x with id := c.s.lastEffect + 1 } = false := h
  simp [this]

theorem wfp_ite (p : Prop) [Decidable p] (a b : Ctx) : wfp (if p then a else b) = if p then wfp a else wfp b := by
  split <;> rfl

theorem Ctx.issueFactsSet_frame (c : Ctx) (ev : IssueFacts) : (c.issueFactsSet ev).s.waits = c.s.waits ∧
    (c.issueFactsSet ev).s.lastEpisode = c.s.lastEpisode ∧ (c.issueFactsSet ev).out.filter isW = c.out.filter isW ∧
    (c.issueFactsSet ev).s.agents = c.s.agents := by
  have hm : ∀ (d : Ctx) k f, wfp (d.modIssue k f) = wfp d := fun _ _ _ => rfl
  have hmo : ∀ (d : Ctx) k f, wfp (d.modOp k f) = wfp d := fun _ _ _ => rfl
  have hn : wfp (c.issueOrNew ev.issue) = wfp c := by unfold Ctx.issueOrNew; split <;> rfl
  have h : wfp (c.issueFactsSet ev) = wfp c := by
    unfold Ctx.issueFactsSet
    dsimp only
    split
    · rw [hm, hn]
    · simp (disch := simp [isW]) only [hm, hmo, wfp_ite, wfp_emit_, ite_self, hn]
  exact ⟨congrArg (·.1) h, congrArg (·.2.1) h, congrArg (·.2.2.1) h, congrArg (·.2.2.2) h⟩

theorem keys_modAgent (c : Ctx) (k : String) (f : Agent → Agent) (hf : ∀ a, (f a).key = a.key) :
    (c.modAgent k f).s.agents.map (·.key) = c.s.agents.map (·.key) := by
  unfold Ctx.modAgent
  exact map_map_self (fun a => by split <;> simp [hf]) _

/-- What `desired` keeps: the waits, the effects, and distinct agent keys. -/
abbrev DF (c d : Ctx) : Prop :=
  d.s.waits = c.s.waits ∧ d.out = c.out ∧ ((c.s.agents.map (·.key)).Nodup → (d.s.agents.map (·.key)).Nodup)

theorem DF.refl (c : Ctx) : DF c c := ⟨rfl, rfl, id⟩

theorem DF.modAgent {c d : Ctx} (h : DF c d) (k : String) (f : Agent → Agent) (hf : ∀ a, (f a).key = a.key) :
    DF c (d.modAgent k f) :=
  ⟨h.1, h.2.1, fun hn => by rw [keys_modAgent _ _ _ hf]; exact h.2.2 hn⟩

theorem DF.put (c : Ctx) (a : Agent) (hnone : ¬(c.s.agent? a.key).isSome = true) :
    DF c (c.setS { c.s with agents := putBy (·.key) a c.s.agents }) := by
  refine ⟨rfl, rfl, fun hnd => ?_⟩
  have hnot : ∀ x ∈ c.s.agents, x.key ≠ a.key := by
    intro x hx hk
    apply hnone
    have : (c.s.agents.find? (·.key == a.key)).isSome := by
      rw [List.find?_isSome]; exact ⟨x, hx, by simp [hk]⟩
    simpa [State.agent?] using this
  show ((putBy (·.key) a c.s.agents).map (·.key)).Nodup
  unfold putBy
  rw [if_neg (by simpa using hnot)]
  refine nodup_insertBy ?_ hnd
  intro hk
  obtain ⟨x, hx, hxk⟩ := List.mem_map.1 hk
  exact hnot x hx hxk

theorem Ctx.desired_frame (c : Ctx) (ev : Desired) : DF c (c.desired ev) := by
  unfold Ctx.desired
  dsimp only
  repeat' split
  all_goals
    repeat (apply DF.modAgent _ _ _ (fun a => by (try split) <;> simp))
    first
      | exact DF.refl c
      | exact DF.put c _ ‹_›

theorem AS.pauseSet {c : Ctx} {p : Bool} (h : AS s e c) (he : e.kind = EventPauseSet) (hp : e.paused = p) :
    GW s e (c.pauseSet p) ∧ consec s (opens (c.pauseSet p).out) := by
  unfold Ctx.pauseSet
  dsimp only
  have g1 : GW s e (c.setS { c.s with paused := p }) := h.gw.of_wq (wq_setS_plain _ _ rfl rfl rfl rfl rfl)
  have hop1 : opens (c.setS { c.s with paused := p }).out = [] := h.opens_nil
  split
  · rename_i hc
    have hpt : p = true := by simp at hc; exact hc.1
    have := g1.mootWaits (inA := fun _ => true) (b := Core.ProjectPause) h.waits (.inr (.inl ⟨he, hp.trans hpt, rfl⟩))
    exact ⟨this.1, by rw [this.2, hop1]; exact consec_nil⟩
  · split
    · rename_i _ hc
      have hpf : p = false := by simp at hc; exact hc.1
      exact g1.reopenWaits h.waits hop1 h.lastEp (.inr ⟨he, hp.trans hpf⟩)
    · exact ⟨g1, by rw [hop1]; exact consec_nil⟩

theorem AS.issueFacts {c : Ctx} {ev : IssueFacts} (h : AS s e c) (he : e.kind = EventIssueFacts)
    (hev : e.issueFacts = ev) : GW s e (c.issueFacts ev) ∧ consec s (opens (c.issueFacts ev).out) := by
  unfold Ctx.issueFacts
  dsimp only
  obtain ⟨hw, hl, ho, hag⟩ := c.issueFactsSet_frame ev
  have g1 : GW s e (c.issueFactsSet ev) := h.gw.of_noOpens hw ho (by rw [hag]; exact h.gw.nd) h.opens_nil
  have hop1 : opens (c.issueFactsSet ev).out = [] := by rw [opens_filterW, ho, ← opens_filterW]; exact h.opens_nil
  split
  · rename_i hc
    have hb : ev.status = Backlog := by simp at hc; exact hc.2
    have := g1.mootWaits (inA := fun a => a.issue == ev.issue) (b := Core.Backlog) (hw.trans h.waits)
      (.inl ⟨he, hev ▸ hb, rfl⟩)
    exact ⟨this.1, by rw [this.2, hop1]; exact consec_nil⟩
  · split
    · rename_i _ hc
      have hwf : ev.status = Workflow := by simp at hc; exact hc.2
      exact g1.reopenWaits (hw.trans h.waits) hop1 (hl.trans h.lastEp) (.inl ⟨he, hev ▸ hwf⟩)
    · exact ⟨g1, by rw [hop1]; exact consec_nil⟩

theorem AS.desired {c : Ctx} (ev : Desired) (h : AS s e c) : GW s e (c.desired ev) ∧ consec s (opens (c.desired ev).out) :=
  have hf := c.desired_frame ev
  h.of_noOpens hf.1 hf.2.1 (hf.2.2 h.gw.nd)

theorem AS.podSeen {c : Ctx} (ev : PodSeen) (h : AS s e c) : GW s e (c.podSeen ev) ∧ consec s (opens (c.podSeen ev).out) := by
  unfold Ctx.podSeen
  obtain ⟨hw, -, ho, hag⟩ := c.issueOrNew_frame ev.issue
  have hwq := Ctx.wq_setPod (c.issueOrNew ev.issue) ev.issue ev.pod ev.podUID ev.volume
  have hout : ((c.issueOrNew ev.issue).setPod ev.issue ev.pod ev.podUID ev.volume).out =
      (c.issueOrNew ev.issue).out := by
    unfold Ctx.setPod; split
    · rfl
    · dsimp only; split <;> rfl
  refine h.of_noOpens ?_ (hout.trans ho) ?_
  · exact (congrArg (·.1) hwq).trans hw
  · rw [keys_of_wq hwq, hag]; exact h.gw.nd

theorem Ctx.apply_waitDeclared (c : Ctx) (e : Event) (he : e.kind = EventWaitDeclared) :
    c.apply e = c.waitDeclared e.waitDeclared := by
  unfold Ctx.apply; simp [he]

theorem AS.apply {c : Ctx} (h : AS s e c) : GW s e (c.apply e) ∧ consec s (opens (c.apply e).out) := by
  have hd : ∀ {c₁ c₂ : Ctx} {p : Prop} [Decidable p], (p → GW s e c₁ ∧ consec s (opens c₁.out)) →
      (¬p → GW s e c₂ ∧ consec s (opens c₂.out)) → GW s e (if p then c₁ else c₂) ∧
        consec s (opens (if p then c₁ else c₂).out) := by
    intro c₁ c₂ p _ h₁ h₂; split
    · exact h₁ ‹_›
    · exact h₂ ‹_›
  unfold Ctx.apply
  dsimp only
  refine hd (fun _ => h.desired _) fun _ => ?_
  refine hd (fun hk => h.issueFacts (by simpa using hk) rfl) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_admitted _ _)) fun _ => ?_
  refine hd (fun hk => h.pauseSet (by simpa using hk) rfl) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_replacePod _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_drift _ _)) fun _ => ?_
  refine hd (fun _ => h.podSeen _) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_need _ _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_need _ _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_retry _ _)) fun _ => ?_
  refine hd (fun hk => (h.waitDeclared (by simpa using hk) rfl).imp_right And.left) fun _ => ?_
  refine hd (fun hk => (h.waitEnded (by simpa using hk) rfl).imp_right fun h0 => by rw [h0]; exact consec_nil)
    fun _ => ?_
  refine hd (fun hk => (h.workPoint (by simpa using hk)).imp_right fun h0 => by rw [h0]; exact consec_nil)
    fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_forget _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_stopAsked _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_ended _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (wq_foldl _ (fun c b => Ctx.wq_ended c b) _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_inventory _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_stale _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_registered _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_registerRefused _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_ready _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_begin _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_result _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_replace _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_fail _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_progress _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_work _ _ _)) fun _ => ?_
  refine hd (fun _ => h.of_wq (Ctx.wq_releaseKept _ _)) fun _ => ?_
  exact h.of_wq rfl

/-! ## The settle loop -/

theorem GW.wakeDue {c : Ctx} (g : GW s e c) : GW s e c.wakeDue ∧ opens c.wakeDue.out = opens c.out := by
  unfold Ctx.wakeDue
  refine foldl_inv_mem' (P := fun c' => GW s e c' ∧ opens c'.out = opens c.out ∧ ∀ x ∈ c'.s.waits, x ∈ c.s.waits)
    (Q := fun c' => GW s e c' ∧ opens c'.out = opens c.out) c.s.waits ?_ c ⟨g, rfl, fun _ h => h⟩
    fun _ h => ⟨h.1, h.2.1⟩
  intro c' w hw ⟨g', hop', hsub⟩
  try dsimp only
  split
  · rename_i hdue
    refine ⟨g'.wake fun hep => ?_, (opens_of_wp (Ctx.wp_wakeC ..)).trans hop',
      fun x hx => hsub x (Ctx.wakeC_waits c' w x hx)⟩
    have hwi := g.wi w hw
    rw [hop']
    exact ⟨rfl, (hwi.2 hep), .inr (.inr ⟨rfl, hwi.1 hdue hep⟩)⟩
  · exact ⟨g', hop', hsub⟩

theorem GW.reconcile {c : Ctx} (g : GW s e c) : GW s e c.reconcile ∧ opens c.reconcile.out = opens c.out := by
  unfold Ctx.reconcile
  dsimp only
  have h1 := wq_foldl _ (fun c k => Ctx.wq_opStep c k) (c.s.issues.map (·.key)) c
  generalize (c.s.issues.map (·.key)).foldl Ctx.opStep c = c1 at h1
  have h2 := (Ctx.wq_openReplacements c1).trans h1
  generalize c1.openReplacements = c2 at h2
  have h3 := (wq_foldl (fun c k => (c.markOwed k).agentRule k)
    (fun c k => by simp only [Ctx.wq_agentRule, Ctx.wq_markOwed]) (c2.s.agents.map (·.key)) c2).trans h2
  generalize (c2.s.agents.map (·.key)).foldl (fun c k => (c.markOwed k).agentRule k) c2 = c3 at h3
  have g3 := g.of_wq h3
  have h4 := (Ctx.wq_line c3 g3.nd).trans h3
  have := (g.of_wq h4).wakeDue
  exact ⟨this.1, this.2.trans (opens_of_wq h4)⟩

theorem GW.settle : ∀ (n : Nat) {c : Ctx}, GW s e c → GW s e (Ctx.settle n c) ∧ opens (Ctx.settle n c).out = opens c.out
  | 0, _, g => ⟨g, rfl⟩
  | n + 1, c, g => by
    unfold Ctx.settle
    dsimp only
    have hr := g.reconcile
    split
    · exact hr
    · have := GW.settle n hr.1
      exact ⟨this.1, this.2.trans hr.2⟩

/-! ## The step -/

theorem c5_step (l : Limits) (s : State) (e : Event) (hnd : (s.agents.map (·.key)).Nodup) :
    ∃ c0 c : Ctx, step l s e = (c.s, c.out) ∧ AS s e (({ l, s := { s with now := max s.now e.at } } : Ctx).expire) ∧
      c0 = (({ l, s := { s with now := max s.now e.at } } : Ctx).expire).apply e ∧
      GW s e c ∧ opens c.out = opens c0.out := by
  let ci : Ctx := { l, s := { s with now := max s.now e.at } }
  have hwq : wq ci.expire = wq ci := Ctx.wq_expire ci
  have has : AS s e ci.expire := {
    waits := congrArg (·.1) hwq
    lastEp := congrArg (·.2.1) hwq
    now := congrArg (·.2.2.1) hwq
    outW := congrArg (·.2.2.2.1) hwq
    ag := congrArg (·.2.2.2.2.1) hwq
    gw := {
      nd := by rw [keys_of_wq hwq]; exact hnd
      opn := fun x hx hk => by
        have := (mem_filterW (.inl hk)).2 hx
        rw [show ci.expire.out.filter isW = [] from congrArg (·.2.2.2.1) hwq] at this
        simp at this
      cls := fun x hx hk => by
        have := (mem_filterW (.inr (.inl hk))).2 hx
        rw [show ci.expire.out.filter isW = [] from congrArg (·.2.2.2.1) hwq] at this
        simp at this
      mt := fun x hx hk => by
        have := (mem_filterW (.inr (.inr hk))).2 hx
        rw [show ci.expire.out.filter isW = [] from congrArg (·.2.2.2.1) hwq] at this
        simp at this
      wi := by rw [show ci.expire.s.waits = s.waits from congrArg (·.1) hwq]; exact WI.base _ } }
  have hA := has.apply
  have hS := GW.settle (3 * (ci.expire.apply e).s.agents.length + 2 * (ci.expire.apply e).s.issues.length + 2) hA.1
  have hT := (Ctx.wq_updateAlarm _).trans (Ctx.wq_tellFacts
    (Ctx.settle (3 * (ci.expire.apply e).s.agents.length + 2 * (ci.expire.apply e).s.issues.length + 2)
      (ci.expire.apply e)))
  exact ⟨_, _, rfl, has, rfl, hS.1.of_wq hT, (opens_of_wq hT).trans hS.2⟩

theorem nodup_of_reach (l : Limits) : ∀ {s : State}, Reach step l s → (s.agents.map (·.key)).Nodup
  | _, .init => by simp
  | _, .step e h => by
    obtain ⟨c0, c, heq, -, -, hg, -⟩ := c5_step l _ e (nodup_of_reach l h)
    rw [heq]
    exact hg.nd

theorem agent?_isSome_congr {s s' : State} (k : String) (h : s'.agents.map (·.key) = s.agents.map (·.key)) :
    (s'.agent? k).isSome = (s.agent? k).isSome := by
  have key : ∀ t : State, (t.agent? k).isSome = true ↔ k ∈ t.agents.map (·.key) := by
    intro t
    simp only [State.agent?, List.find?_isSome, List.mem_map, beq_iff_eq]
  apply Bool.eq_iff_iff.2
  rw [key, key, h]

theorem c5_waits : C5Waits step := by
  intro l s e hr
  obtain ⟨c0, c, heq, has, hc0, hg, hop⟩ := c5_step l s e (nodup_of_reach l hr)
  have hA := has.apply
  rw [← hc0] at hA
  dsimp only
  rw [heq]
  refine ⟨fun x hx hk => hg.opn x hx hk, fun he hfor hsl hsome => ?_, by rw [hop]; exact hA.2,
    fun x hx hk => hg.cls x hx hk, fun x hx hk => hg.mt x hx hk⟩
  have hwd := has.waitDeclared he rfl
  rw [hop, hc0, Ctx.apply_waitDeclared _ _ he]
  refine hwd.2.2 hfor hsl ?_
  rw [agent?_isSome_congr _ (keys_of_agIss has.ag)]
  exact hsome

end Sessions
