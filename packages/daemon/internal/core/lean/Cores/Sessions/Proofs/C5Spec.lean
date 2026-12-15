import Cores.Sessions.Proofs.C5

/-!
# What C5's rules ask of each Close, Moot and stored wait, within a step

`GV s e T c`: each `close` and `moot` emitted so far is one `C5WaitsStep` admits for the event `e`
on the state `s`, and each wait stored in `c` is due and open only for a cause `s` or `e` gives, holds
the identity and `Until` its Open gave it, and is due only for a cause or once its `Until` is at most
`T`, the step's time. `WKs` holds of every reachable state: waits are keyed by agent, no wait id holds
a `/`, and each wait's agent is known. `HP` is both, with the step's time; the wait functions keep it,
given what each emits.
-/

namespace Sessions.C5R

variable {s : State} {e : Event} {T : Core.Time}

def closeOK (s : State) (e : Event) (O : List Effect) (x : Effect) : Prop :=
  x.close.kind = KindWait ∧
    (storedWait s x.close.subject x.close.episode ∨
      ∃ y ∈ O, y.open.subject = x.close.subject ∧ y.open.episode = x.close.episode) ∧
    ((e.kind = EventWaitDeclared ∧ x.close.outcome = "new_wait" ∧
        ∃ w ∈ s.waits, w.agent = e.waitDeclared.agent ∧ waitSubject w = x.close.subject ∧ w.episode = x.close.episode) ∨
     (e.kind = EventWaitEnded ∧ x.close.outcome = e.waitEnded.cause ∧
        ∃ w ∈ s.waits, namedBy e.waitEnded w = true ∧ waitSubject w = x.close.subject ∧ w.episode = x.close.episode) ∨
     (x.close.outcome = "woken" ∧
       ((e.kind = EventWorkPoint ∧ e.workPoint.subject = x.close.subject ∧ e.workPoint.episode = x.close.episode) ∨
        (e.kind = EventWaitEnded ∧ e.waitEnded.cause = WaitEndedFresh ∧
          ∃ w ∈ s.waits, namedBy e.waitEnded w = true ∧ waitSubject w = x.close.subject) ∨
        ∃ w ∈ s.waits, waitSubject w = x.close.subject ∧ w.due = true)))

def mootOK (s : State) (e : Event) (x : Effect) : Prop :=
  x.moot.kind = KindWait ∧
    ∃ w ∈ s.waits, waitSubject w = x.moot.subject ∧ w.episode = x.moot.episode ∧ w.episode ≠ 0 ∧
      withdrawnBy s e w x.moot.by_ = true

/-- Why an open wait may be due, so that a wake of it may close it `woken`. -/
def dueOK (s : State) (e : Event) (x : Wait) : Prop :=
  (e.kind = EventWorkPoint ∧ e.workPoint.subject = waitSubject x ∧ e.workPoint.episode = x.episode) ∨
  (e.kind = EventWaitEnded ∧ e.waitEnded.cause = WaitEndedFresh ∧
    ∃ w ∈ s.waits, namedBy e.waitEnded w = true ∧ waitSubject w = waitSubject x) ∨
  ∃ w ∈ s.waits, waitSubject w = waitSubject x ∧ w.due = true

def keptOK (s : State) (O : List Effect) (x : Wait) : Prop :=
  (∃ w0 ∈ s.waits, w0.agent = x.agent ∧ w0.id = x.id ∧ w0.episode = x.episode ∧ w0.until = x.until) ∨
  ∃ y ∈ O, y.open.subject = waitSubject x ∧ y.open.episode = x.episode ∧ y.open.until = x.until

def dueWhy (s : State) (e : Event) (T : Core.Time) (x : Wait) : Prop :=
  (∃ w0 ∈ s.waits, w0.agent = x.agent ∧ w0.id = x.id ∧ w0.due = true) ∨ x.until ≤ T ∨
  (e.kind = EventWorkPoint ∧ e.workPoint.subject = waitSubject x)

def WOK (s : State) (e : Event) (T : Core.Time) (O : List Effect) (x : Wait) : Prop :=
  (x.due = true → x.episode ≠ 0 → dueOK s e x) ∧ (x.episode ≠ 0 → keptOK s O x) ∧
    (x.due = true → dueWhy s e T x)

def WV (s : State) (e : Event) (T : Core.Time) (O : List Effect) (ws : List Wait) : Prop :=
  ∀ x ∈ ws, WOK s e T O x

structure GV (s : State) (e : Event) (T : Core.Time) (c : Ctx) : Prop where
  cls : ∀ x ∈ c.out, x.kind = EffectClose → closeOK s e (opens c.out) x
  mt : ∀ x ∈ c.out, x.kind = EffectMoot → mootOK s e x
  wv : WV s e T (opens c.out) c.s.waits

def WKs (st : State) : Prop :=
  (st.waits.map (·.agent)).Nodup ∧ (∀ w ∈ st.waits, w.id.toList.contains '/' = false) ∧
    ∀ w ∈ st.waits, w.agent ∈ st.agents.map (·.key)

structure HP (s : State) (e : Event) (T : Core.Time) (c : Ctx) : Prop where
  gv : GV s e T c
  wk : WKs c.s
  now : c.s.now = T

/-! ## Monotonicity in the Opens -/

theorem closeOK.mono {O O' : List Effect} (h : ∀ y ∈ O, y ∈ O') {x : Effect} :
    closeOK s e O x → closeOK s e O' x :=
  fun ⟨h1, h2, h3⟩ => ⟨h1, h2.imp id (fun ⟨y, hy, hh⟩ => ⟨y, h y hy, hh⟩), h3⟩

theorem keptOK.mono {O O' : List Effect} (h : ∀ y ∈ O, y ∈ O') {x : Wait} : keptOK s O x → keptOK s O' x :=
  fun hk => hk.imp id (fun ⟨y, hy, hh⟩ => ⟨y, h y hy, hh⟩)

theorem WOK.mono {O O' : List Effect} (h : ∀ y ∈ O, y ∈ O') {x : Wait} : WOK s e T O x → WOK s e T O' x :=
  fun ⟨h1, h2, h3⟩ => ⟨h1, fun hep => (h2 hep).mono h, h3⟩

theorem WV.mono {O O' : List Effect} (h : ∀ y ∈ O, y ∈ O') {ws : List Wait} : WV s e T O ws → WV s e T O' ws :=
  fun hw x hx => (hw x hx).mono h

theorem WV.sub {O : List Effect} {ws ws' : List Wait} (h : ∀ x ∈ ws', x ∈ ws) : WV s e T O ws → WV s e T O ws' :=
  fun hw x hx => hw x (h x hx)

theorem WV.base (O : List Effect) : WV s e T O s.waits := fun x hx =>
  ⟨fun hd _ => .inr (.inr ⟨x, hx, rfl, hd⟩), fun _ => .inl ⟨x, hx, rfl, rfl, rfl, rfl⟩,
    fun hd => .inl ⟨x, hx, rfl, rfl, hd⟩⟩

theorem opens_sub_emit (c : Ctx) (x : Effect) : ∀ y ∈ opens c.out, y ∈ opens (c.emit_ x).out := by
  intro y hy
  simp only [opens, List.mem_filter, Ctx.emit__out, List.mem_append] at hy ⊢
  exact ⟨.inl hy.1, hy.2⟩

/-! ## The wait list's keys -/

/-- What the wait functions keep of the waits' keys, so `WKs` passes from `L` to `L'`. -/
def WL (L L' : List Wait) : Prop :=
  (L'.map (·.agent)).Sublist (L.map (·.agent)) ∧ ∀ x ∈ L', ∃ y ∈ L, y.agent = x.agent ∧ y.id = x.id

theorem WL.refl (L : List Wait) : WL L L := ⟨List.Sublist.refl _, fun x hx => ⟨x, hx, rfl, rfl⟩⟩

theorem WL.trans {L L' L'' : List Wait} (h₁ : WL L L') (h₂ : WL L' L'') : WL L L'' := by
  refine ⟨h₂.1.trans h₁.1, fun x hx => ?_⟩
  obtain ⟨y, hy, h1, h2⟩ := h₂.2 x hx
  obtain ⟨z, hz, h3, h4⟩ := h₁.2 y hy
  exact ⟨z, hz, h3.trans h1, h4.trans h2⟩

theorem WL.filter (L : List Wait) (p : Wait → Bool) : WL L (L.filter p) :=
  ⟨List.filter_sublist.map _, fun x hx => ⟨x, (List.mem_filter.1 hx).1, rfl, rfl⟩⟩

theorem WL.map (L : List Wait) (g : Wait → Wait) (hg : ∀ x, (g x).agent = x.agent ∧ (g x).id = x.id) :
    WL L (L.map g) := by
  refine ⟨?_, fun x hx => ?_⟩
  · rw [List.map_map, show ((·.agent) ∘ g) = (·.agent) from funext fun x => (hg x).1]
    exact List.Sublist.refl _
  · obtain ⟨y, hy, rfl⟩ := List.mem_map.1 hx
    exact ⟨y, hy, (hg y).1.symm, (hg y).2.symm⟩

theorem WKs.of {st st' : State} (h : WKs st) (hw : WL st.waits st'.waits)
    (ha : ∀ k ∈ st.agents.map (·.key), k ∈ st'.agents.map (·.key)) : WKs st' := by
  refine ⟨h.1.sublist hw.1, fun x hx => ?_, fun x hx => ?_⟩
  · obtain ⟨y, hy, -, hid⟩ := hw.2 x hx
    rw [← hid]; exact h.2.1 y hy
  · obtain ⟨y, hy, hag, -⟩ := hw.2 x hx
    rw [← hag]; exact ha _ (h.2.2 y hy)

theorem nodup_putBy {α : Type} {key : α → String} {x : α} {xs : List α} (h : (xs.map key).Nodup) :
    ((putBy key x xs).map key).Nodup := by
  unfold putBy
  split
  · rw [List.map_map]
    have : (key ∘ fun y => if key y == key x then x else y) = key := by
      funext y
      simp only [Function.comp]
      split
      · rename_i hk; exact (beq_iff_eq.1 hk).symm
      · rfl
    rw [this]; exact h
  · rename_i hn
    refine nodup_insertBy ?_ h
    intro hk
    obtain ⟨y, hy, hyk⟩ := List.mem_map.1 hk
    exact hn (List.any_eq_true.2 ⟨y, hy, by simp [hyk]⟩)

theorem keys_putBy {α : Type} {key : α → String} {x : α} {xs : List α} :
    ∀ k ∈ xs.map key, k ∈ (putBy key x xs).map key := by
  intro k hk
  obtain ⟨y, hy, rfl⟩ := List.mem_map.1 hk
  unfold putBy
  split
  · refine List.mem_map.2 ⟨if key y == key x then x else y, List.mem_map.2 ⟨y, hy, rfl⟩, ?_⟩
    split
    · rename_i hk'; exact (beq_iff_eq.1 hk').symm
    · rfl
  · exact List.mem_map.2 ⟨y, mem_insertBy.2 (.inr hy), rfl⟩

theorem wait_unique {L : List Wait} (hnd : (L.map (·.agent)).Nodup) {v w : Wait} (hv : v ∈ L) (hw : w ∈ L)
    (h : v.agent = w.agent) : v = w := by
  have h1 := find?_key (key := Wait.agent) hnd hv
  have h2 := find?_key (key := Wait.agent) hnd hw
  rw [h] at h1
  exact Option.some.inj (h1.symm.trans h2)

theorem agent?_isSome_iff (st : State) (k : String) : (st.agent? k).isSome = true ↔ k ∈ st.agents.map (·.key) := by
  simp only [State.agent?, List.find?_isSome, beq_iff_eq, List.mem_map]

/-- A wait id holds no `/`, so the last `/` of a subject splits the agent from the id. -/
theorem split_slash : ∀ {l₁ l₂ m₁ m₂ : List Char}, '/' ∉ m₁ → '/' ∉ m₂ →
    l₁ ++ '/' :: m₁ = l₂ ++ '/' :: m₂ → l₁ = l₂ ∧ m₁ = m₂
  | [], [], _, _, _, _, h => ⟨rfl, by simpa using h⟩
  | [], c :: l₂, m₁, m₂, h₁, _, h => by
    simp only [List.nil_append, List.cons_append, List.cons.injEq] at h
    exact absurd (h.2 ▸ List.mem_append_right l₂ (List.mem_cons_self ..)) h₁
  | c :: l₁, [], m₁, m₂, _, h₂, h => by
    simp only [List.nil_append, List.cons_append, List.cons.injEq] at h
    exact absurd (h.2 ▸ List.mem_append_right l₁ (List.mem_cons_self ..)) h₂
  | c :: l₁, d :: l₂, m₁, m₂, h₁, h₂, h => by
    simp only [List.cons_append, List.cons.injEq] at h
    obtain ⟨h3, h4⟩ := split_slash h₁ h₂ h.2
    exact ⟨by rw [h.1, h3], h4⟩

theorem waitSubject_inj {v w : Wait} (hv : v.id.toList.contains '/' = false) (hw : w.id.toList.contains '/' = false)
    (h : waitSubject v = waitSubject w) : v.agent = w.agent ∧ v.id = w.id := by
  have hl := congrArg String.toList h
  simp only [waitSubject, String.toList_append] at hl
  have hv' : '/' ∉ v.id.toList := by simpa using hv
  have hw' : '/' ∉ w.id.toList := by simpa using hw
  have hs : "/".toList = ['/'] := by simp
  rw [hs, List.append_assoc, List.append_assoc, List.singleton_append, List.singleton_append] at hl
  obtain ⟨h1, h2⟩ := split_slash hv' hw' hl
  exact ⟨String.toList_inj.1 h1, String.toList_inj.1 h2⟩

/-! ## `HP` under the frame and the wait functions -/

theorem GV.of_same {c c' : Ctx} (hw : c'.s.waits = c.s.waits) (hout : c'.out.filter isW = c.out.filter isW)
    (g : GV s e T c) : GV s e T c' := by
  have hop : opens c'.out = opens c.out := by rw [opens_filterW, hout, ← opens_filterW]
  have hmem : ∀ x, (x.kind = EffectOpen ∨ x.kind = EffectClose ∨ x.kind = EffectMoot) → x ∈ c'.out → x ∈ c.out :=
    fun x hk hx => (mem_filterW hk).1 (hout ▸ (mem_filterW hk).2 hx)
  refine ⟨fun x hx hk => ?_, fun x hx hk => g.mt x (hmem x (.inr (.inr hk)) hx) hk, ?_⟩
  · rw [hop]; exact g.cls x (hmem x (.inr (.inl hk)) hx) hk
  · rw [hop, hw]; exact g.wv

theorem HP.of_frame {c c' : Ctx} (h : HP s e T c) (hw : c'.s.waits = c.s.waits)
    (hout : c'.out.filter isW = c.out.filter isW) (hn : c'.s.now = c.s.now)
    (ha : ∀ k ∈ c.s.agents.map (·.key), k ∈ c'.s.agents.map (·.key)) : HP s e T c' :=
  ⟨h.gv.of_same hw hout, h.wk.of (by rw [hw]; exact WL.refl _) ha, hn.trans h.now⟩

theorem HP.of_wq {c c' : Ctx} (h : HP s e T c) (hq : wq c' = wq c) : HP s e T c' :=
  h.of_frame (congrArg (·.1) hq) (congrArg (·.2.2.2.1) hq) (congrArg (·.2.2.1) hq)
    (by rw [keys_of_wq hq]; exact fun _ hk => hk)

theorem HP.setS {c : Ctx} (h : HP s e T c) (st : State) (hw : st.waits = c.s.waits) (hn : st.now = c.s.now)
    (ha : st.agents = c.s.agents) : HP s e T (c.setS st) :=
  h.of_frame hw rfl hn (by rw [Ctx.setS_s, ha]; exact fun _ hk => hk)

theorem HP.emit_ {c : Ctx} {x : Effect} (h : HP s e T c) (hc : x.kind = EffectClose → closeOK s e (opens c.out) x)
    (hm : x.kind = EffectMoot → mootOK s e x) : HP s e T (c.emit_ x) := by
  have hsub := opens_sub_emit c x
  refine ⟨⟨fun y hy hk => ?_, fun y hy hk => ?_, h.gv.wv.mono hsub⟩, h.wk, h.now⟩
  · rw [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
    rcases hy with hy | rfl
    · exact (h.gv.cls y hy hk).mono hsub
    · exact (hc hk).mono hsub
  · rw [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
    rcases hy with hy | rfl
    · exact h.gv.mt y hy hk
    · exact hm hk

theorem HP.emit_other {c : Ctx} {x : Effect} (h : HP s e T c) (hk : x.kind ≠ EffectClose ∧ x.kind ≠ EffectMoot) :
    HP s e T (c.emit_ x) :=
  h.emit_ (fun h' => absurd h' hk.1) (fun h' => absurd h' hk.2)

theorem HP.setWaits {c : Ctx} {ws : List Wait} (h : HP s e T c) (hv : WV s e T (opens c.out) ws)
    (hk : WKs { c.s with waits := ws }) : HP s e T (c.setS { c.s with waits := ws }) :=
  ⟨⟨h.gv.cls, h.gv.mt, hv⟩, hk, h.now⟩

theorem HP.removeWait {c : Ctx} (h : HP s e T c) (w : Wait) : HP s e T (c.removeWait w) :=
  h.setWaits (h.gv.wv.sub fun _ hx => (List.mem_filter.1 hx).1)
    (h.wk.of (WL.filter _ _) fun _ hk => hk)

theorem HP.endWait {c : Ctx} {w : Wait} {o : String} (h : HP s e T c)
    (hc : w.episode ≠ 0 → closeOK s e (opens c.out)
      { kind := EffectClose, close := { kind := KindWait, subject := waitSubject w, episode := w.episode, outcome := o } }) :
    HP s e T (c.endWait w o) := by
  unfold Ctx.endWait
  have h1 := h.removeWait w
  dsimp only
  split
  · rename_i hep
    simp only [bne_iff_ne, ne_eq] at hep
    exact h1.emit_ (fun _ => hc hep) (fun hk => absurd hk (by simp))
  · exact h1

theorem HP.moot {c : Ctx} {w : Wait} {b : Core.Withdrawal} (h : HP s e T c)
    (hm : w.episode ≠ 0 → mootOK s e
      { kind := EffectMoot, moot := { kind := KindWait, subject := waitSubject w, episode := w.episode, by_ := b } }) :
    HP s e T (c.moot w b) := by
  unfold Ctx.moot
  split
  · rename_i hep
    simp only [bne_iff_ne, ne_eq] at hep
    exact h.emit_ (fun hk => absurd hk (by simp)) (fun _ => hm hep)
  · exact h

theorem HP.openWaitC {c : Ctx} (h : HP s e T c) (w : Wait) : HP s e T (c.openWaitC w) := by
  rw [Ctx.openWaitC_eq]
  refine (h.setS { c.s with lastEpisode := c.s.lastEpisode + 1 } rfl rfl rfl).emit_other ⟨?_, ?_⟩ <;> simp

theorem HP.wakeC {c : Ctx} {w : Wait} (h : HP s e T c)
    (hc : w.episode ≠ 0 → closeOK s e (opens c.out)
      { kind := EffectClose, close := { kind := KindWait, subject := waitSubject w, episode := w.episode, outcome := "woken" } }) :
    HP s e T (c.wakeC w) := by
  rw [Ctx.wakeC_eq]
  split
  · have h0 : HP s e T (c.wakeFrom w) ∧ opens (c.wakeFrom w).out = opens c.out := by
      unfold Ctx.wakeFrom
      split
      · exact ⟨h.setS { c.s with lastEpisode := c.s.lastEpisode + 1 } rfl rfl rfl, rfl⟩
      · exact ⟨h, rfl⟩
    have h1 := h0.1.emit_other (x := { kind := EffectWake, wake := {
      task := wakeTask w (c.wakeNum w), agent := w.agent, run := w.run, wait := w.id } }) ⟨by simp, by simp⟩
    refine h1.endWait fun hep => ?_
    rw [Ctx.emit__out, opens_append_of (by simp), h0.2]
    exact hc hep
  · exact h

theorem HP.modWait {c : Ctx} {w : Wait} {f : Wait → Wait} (h : HP s e T c)
    (hfk : ∀ x, (f x).agent = x.agent ∧ (f x).id = x.id)
    (hf : ∀ x ∈ c.s.waits, x.agent = w.agent → x.id = w.id → WOK s e T (opens c.out) (f x)) :
    HP s e T (c.modWait w f) := by
  unfold Ctx.modWait
  refine h.setWaits (fun x' hx' => ?_) (h.wk.of (WL.map _ _ fun x => ?_) fun _ hk => hk)
  · obtain ⟨x, hx, rfl⟩ := List.mem_map.1 hx'
    split
    · rename_i hm
      simp only [Bool.and_eq_true, beq_iff_eq] at hm
      exact hf x hx hm.1 hm.2
    · exact h.gv.wv x hx
  · split
    · exact hfk x
    · exact ⟨rfl, rfl⟩

end Sessions.C5R
