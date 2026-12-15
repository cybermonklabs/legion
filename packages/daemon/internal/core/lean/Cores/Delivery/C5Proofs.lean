import Lean
import Cores.Delivery.Frame

/-!
# `Delivery.C5Proofs`: the delivery core's part of contract C5, for the copy

Every function of the copy only appends effects. `Ext (Allowed O e) st st'` says what one appended:
each effect is allowed at the event `e` (an Open of `OpenShape`, a Close at a work outcome of an
obligation in `O`, a Moot at a withdrawing event of an obligation in `O`, a `notice_carried` of the
report `e`), the Opens among them name the next episodes one after another, and every obligation the
core holds afterwards it held before or opened among them. One lemma for each function of the copy
proves it from the lemmas of the functions it calls; the step's is the theorems' common part.
-/

namespace Delivery

/-- What names an obligation. -/
def oKey (o : Owed) : String × String × Int64 := (o.kind, o.subject, o.episode)

/-- The obligation an Open names. -/
def openKey (x : Effect) : String × String × Int64 := (x.«open».kind, x.«open».subject, x.«open».episode)

/-- The events at which the core opens a notice obligation: a `notice_ready` of a notice that tells
no obligation, opening that notice; or a `prepared` whose refusal the owner is told of. -/
def NoticeOpenAt (e : Event) (o : Core.Open) : Prop :=
  (e.kind = EventNoticeReady ∧ e.noticeReady.telling = false ∧
    o.subject = Core.deliveryNoticeSubject e.noticeReady.to e.noticeReady.notice) ∨
    e.kind = EventPrepared

/-- `x` is an effect the step that applies `e` may emit, where the core held the obligations `O`. -/
def Allowed (O : List Owed) (e : Event) (x : Effect) : Prop :=
  (x.kind = EffectOpen → OpenShape x.«open») ∧
  (x.kind = EffectClose → CloseAt e x.close ∧
    ∃ o ∈ O, o.kind = x.close.kind ∧ o.subject = x.close.subject ∧ o.episode = x.close.episode) ∧
  (x.kind = EffectMoot → MootAt e x.moot ∧
    ∃ o ∈ O, o.kind = x.moot.kind ∧ o.subject = x.moot.subject ∧ o.episode = x.moot.episode) ∧
  (x.kind = EffectNoticeCarried → e.kind = EventNoticeShown ∧ x.noticeCarried.notice = e.noticeShown.notice ∧
    x.noticeCarried.agent = e.noticeShown.agent ∧ x.noticeCarried.launch = e.noticeShown.launch) ∧
  (x.kind = EffectOpen → x.«open».kind = KindNotice → NoticeOpenAt e x.«open»)

/-- An effect of none of the four obligation kinds is allowed at every event. -/
theorem allowed_of_kind {O : List Owed} {e : Event} (x : Effect) (k : String) (hk : x.kind = k)
    (hb : k ≠ "open" ∧ k ≠ "close" ∧ k ≠ "moot" ∧ k ≠ "notice_carried") : Allowed O e x := by
  obtain ⟨h1, h2, h3, h4⟩ := hb
  refine ⟨fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_⟩ <;> rw [hk] at h <;> contradiction

theorem consecutive_append :
    ∀ {n m k : Int64} {a b : List Int64}, Consecutive n a m → Consecutive m b k → Consecutive n (a ++ b) k
  | n, m, k, [], b, h1, h2 => by simp only [Consecutive] at h1; subst h1; simpa using h2
  | n, m, k, x :: xs, b, h1, h2 => by
    simp only [Consecutive] at h1
    exact ⟨h1.1, consecutive_append h1.2 h2⟩

theorem opens_append (a b : List Effect) : opens (a ++ b) = opens a ++ opens b := by
  simp [opens, List.filter_append]

/-- An obligation ends by a Close, a Moot, or carriage of its notice. -/
def Ends (x : Effect) (o : Owed) : Prop :=
  (x.kind = EffectClose ∧ (x.close.kind, x.close.subject, x.close.episode) = oKey o) ∨
  (x.kind = EffectMoot ∧ (x.moot.kind, x.moot.subject, x.moot.episode) = oKey o) ∨
  (x.kind = EffectNoticeCarried ∧ o.kind = KindNotice ∧ x.noticeCarried.subject = o.subject ∧
    x.noticeCarried.episode = o.episode)

theorem Ends.of_key {x : Effect} {o o' : Owed} (h : Ends x o) (hk : oKey o = oKey o') : Ends x o' := by
  rcases h with ⟨h1, h2⟩ | ⟨h1, h2⟩ | ⟨h1, h2, h3, h4⟩
  · exact Or.inl ⟨h1, h2.trans hk⟩
  · exact Or.inr (Or.inl ⟨h1, h2.trans hk⟩)
  · simp only [oKey, Prod.mk.injEq] at hk
    exact Or.inr (Or.inr ⟨h1, hk.1 ▸ h2, h3.trans hk.2.1, h4.trans hk.2.2⟩)

/-- `st'` appended to `st` only effects that `P` takes, whose Opens name the next episodes; every
obligation it holds it held before or opened among them; and every obligation it held it still
holds, or a Close, Moot or notice carriage among them ends. -/
def Ext (P : Effect → Prop) (st st' : St) : Prop :=
  ∃ new, st'.effects = st.effects ++ new ∧ (∀ x ∈ new, P x) ∧
    Consecutive st.s.lastEpisode ((opens new).map (·.«open».episode)) st'.s.lastEpisode ∧
    (∀ o ∈ st'.s.owed, (∃ o' ∈ st.s.owed, oKey o' = oKey o) ∨ ∃ x ∈ opens new, openKey x = oKey o) ∧
    ∀ o ∈ st.s.owed, (∃ o' ∈ st'.s.owed, oKey o' = oKey o) ∨ ∃ x ∈ new, Ends x o

theorem Ext.refl {P : Effect → Prop} (st : St) : Ext P st st :=
  ⟨[], by simp, by simp, rfl, fun o ho => Or.inl ⟨o, ho, rfl⟩, fun o ho => Or.inl ⟨o, ho, rfl⟩⟩

theorem Ext.trans {P : Effect → Prop} {a b c : St} (h1 : Ext P a b) (h2 : Ext P b c) : Ext P a c := by
  obtain ⟨n1, e1, p1, c1, o1, k1⟩ := h1
  obtain ⟨n2, e2, p2, c2, o2, k2⟩ := h2
  refine ⟨n1 ++ n2, by rw [e2, e1, List.append_assoc], fun x hx => ?_, ?_, fun o ho => ?_, fun o ho => ?_⟩
  · rcases List.mem_append.1 hx with hx | hx
    · exact p1 x hx
    · exact p2 x hx
  · rw [opens_append, List.map_append]; exact consecutive_append c1 c2
  · rcases o2 o ho with ⟨o', ho', hk⟩ | ⟨x, hx, hk⟩
    · rcases o1 o' ho' with ⟨o'', ho'', hk'⟩ | ⟨x, hx, hk'⟩
      · exact Or.inl ⟨o'', ho'', hk'.trans hk⟩
      · exact Or.inr ⟨x, by rw [opens_append]; exact List.mem_append_left _ hx, hk'.trans hk⟩
    · exact Or.inr ⟨x, by rw [opens_append]; exact List.mem_append_right _ hx, hk⟩
  · rcases k1 o ho with ⟨o', ho', hk⟩ | ⟨x, hx, he⟩
    · rcases k2 o' ho' with ⟨o'', ho'', hk'⟩ | ⟨x, hx, he⟩
      · exact Or.inl ⟨o'', ho'', hk'.trans hk⟩
      · exact Or.inr ⟨x, List.mem_append_right _ hx, he.of_key hk⟩
    · exact Or.inr ⟨x, List.mem_append_left _ hx, he⟩

/-- A write that appends no effect, keeps the last episode and the obligations. -/
theorem Ext.of_same {P : Effect → Prop} {st st' : St} (he : st'.effects = st.effects)
    (hl : st'.s.lastEpisode = st.s.lastEpisode) (ho : st'.s.owed = st.s.owed) : Ext P st st' :=
  ⟨[], by simp [he], by simp, by simp [opens, Consecutive, hl], fun o h => Or.inl ⟨o, ho ▸ h, rfl⟩,
    fun o h => Or.inl ⟨o, ho ▸ h, rfl⟩⟩

theorem Ext.emit {P : Effect → Prop} (st : St) (x : Effect) (hk : x.kind ≠ EffectOpen)
    (hp : P { x with id := st.s.lastEffect + 1 }) : Ext P st (st.emit x) := by
  refine ⟨[{ x with id := st.s.lastEffect + 1 }], rfl, by simpa using hp, ?_, ?_, ?_⟩
  · have : opens [{ x with id := st.s.lastEffect + 1 }] = [] := by simp [opens, hk]
    rw [this]; show (st.emit x).s.lastEpisode = st.s.lastEpisode; rfl
  · intro o ho; exact Or.inl ⟨o, ho, rfl⟩
  · intro o ho; exact Or.inl ⟨o, ho, rfl⟩

theorem Ext.emitAwaited {P : Effect → Prop} (st : St) (x : Effect) (hk : x.kind ≠ EffectOpen)
    (hp : P { x with id := st.s.lastEffect + 1 }) : Ext P st (st.emitAwaited x).1 := by
  refine ⟨[{ x with id := st.s.lastEffect + 1 }], rfl, by simpa using hp, ?_, ?_, ?_⟩
  · have : opens [{ x with id := st.s.lastEffect + 1 }] = [] := by simp [opens, hk]
    rw [this]; show (st.emitAwaited x).1.s.lastEpisode = st.s.lastEpisode; rfl
  · intro o ho; exact Or.inl ⟨o, ho, rfl⟩
  · intro o ho; exact Or.inl ⟨o, ho, rfl⟩

/-! ## The primitives: each appends nothing, or an effect of none of the four kinds -/

section
variable {O : List Owed} {e : Event} (st : St)

/-- An emitted effect of a kind that is none of the four obligation kinds. -/
theorem St.emit_ext (x : Effect) (k : String) (hk : x.kind = k)
    (hb : k ≠ "open" ∧ k ≠ "close" ∧ k ≠ "moot" ∧ k ≠ "notice_carried") :
    Ext (Allowed O e) st (st.emit x) :=
  Ext.emit st x (by rw [hk]; exact hb.1) (allowed_of_kind _ k hk hb)

theorem St.emitAwaited_ext (x : Effect) (k : String) (hk : x.kind = k)
    (hb : k ≠ "open" ∧ k ≠ "close" ∧ k ≠ "moot" ∧ k ≠ "notice_carried") :
    Ext (Allowed O e) st (st.emitAwaited x).1 :=
  Ext.emitAwaited st x (by rw [hk]; exact hb.1) (allowed_of_kind _ k hk hb)

theorem St.setSessions_ext (xs : List Session) : Ext (Allowed O e) st (st.setSessions xs) :=
  Ext.of_same rfl rfl rfl
theorem St.setTasks_ext (us : List Task) : Ext (Allowed O e) st (st.setTasks us) := Ext.of_same rfl rfl rfl
theorem St.setNotices_ext (ns : List Notice) : Ext (Allowed O e) st (st.setNotices ns) :=
  Ext.of_same rfl rfl rfl
theorem St.setPending_ext (ps : List Pending) : Ext (Allowed O e) st (st.setPending ps) :=
  Ext.of_same rfl rfl rfl
theorem St.onSession_ext (a : String) (f : Session → Session) : Ext (Allowed O e) st (st.onSession a f) :=
  Ext.of_same rfl rfl rfl
theorem St.onTask_ext (seq : Int64) (f : Task → Task) : Ext (Allowed O e) st (st.onTask seq f) :=
  Ext.of_same rfl rfl rfl
theorem St.onNotice_ext (id : String) (f : Notice → Notice) : Ext (Allowed O e) st (st.onNotice id f) :=
  Ext.of_same rfl rfl rfl
theorem St.onNoticeIdx_ext (i : Nat) (f : Notice → Notice) : Ext (Allowed O e) st (st.onNoticeIdx i f) :=
  Ext.of_same rfl rfl rfl
theorem St.addTask_ext (u : Task) : Ext (Allowed O e) st (st.addTask u) := Ext.of_same rfl rfl rfl
theorem St.removeTask_ext (seq : Int64) : Ext (Allowed O e) st (st.removeTask seq) := Ext.of_same rfl rfl rfl
theorem St.removeNotice_ext (id : String) : Ext (Allowed O e) st (st.removeNotice id) :=
  Ext.of_same rfl rfl rfl
theorem St.begin_ext (id : Core.EffectID) : Ext (Allowed O e) st (st.begin id) := Ext.of_same rfl rfl rfl

theorem St.ensureSession_ext (a : String) : Ext (Allowed O e) st (st.ensureSession a) := by
  unfold St.ensureSession; split
  · exact Ext.refl _
  · exact Ext.of_same rfl rfl rfl

theorem St.takePending_ext (id : Core.EffectID) : Ext (Allowed O e) st (st.takePending id).1 := by
  unfold St.takePending; split
  · exact Ext.of_same rfl rfl rfl
  · exact Ext.refl _

theorem St.cancel_ext (id : Core.EffectID) : Ext (Allowed O e) st (st.cancel id).1 := by
  unfold St.cancel; split
  · exact Ext.refl _
  · split
    · exact Ext.of_same rfl rfl rfl
    · exact Ext.of_same rfl rfl rfl

theorem St.observe_ext (a : String) (obs : Obs) : Ext (Allowed O e) st (st.observe a obs).1 := by
  unfold St.observe; split
  · exact Ext.of_same rfl rfl rfl
  · exact Ext.refl _

theorem St.entry_ext (a role : String) (f : RoleEntry → RoleEntry) :
    Ext (Allowed O e) st (st.entry a role f) := by
  unfold St.entry; dsimp only; split
  · exact Ext.of_same rfl rfl rfl
  · exact Ext.of_same rfl rfl rfl

theorem St.dropWithdrawn_ext (seq : Int64) : Ext (Allowed O e) st (st.dropWithdrawn seq).1 := by
  unfold St.dropWithdrawn; split
  · split
    · exact Ext.of_same rfl rfl rfl
    · exact Ext.refl _
  · exact Ext.refl _

theorem St.unneed_ext (n : Notice) : Ext (Allowed O e) st (st.unneed n) := by
  unfold St.unneed; split
  · exact Ext.refl _
  · exact (Ext.of_same rfl rfl rfl).trans (St.emit_ext _ _ "no_need" rfl (by decide))

theorem St.busy_ext (a task : String) (newer : Bool) : Ext (Allowed O e) st (st.busy a task newer) := by
  unfold St.busy; dsimp only; split
  · exact Ext.of_same rfl rfl rfl
  · exact Ext.of_same rfl rfl rfl

theorem St.chargePrompt_ext (a : String) : Ext (Allowed O e) st (st.chargePrompt a) := by
  unfold St.chargePrompt; dsimp only
  split
  · exact Ext.of_same rfl rfl rfl
  · split
    · exact (Ext.of_same rfl rfl rfl).trans (St.emit_ext _ _ "fail" rfl (by decide))
    · exact (Ext.of_same rfl rfl rfl).trans (St.emit_ext _ _ "replace" rfl (by decide))

/-- An Open of the delivery core's shape is allowed at every event, a notice one at the events that
open one. -/
theorem allowed_open {O : List Owed} {e : Event} (x : Effect) (hk : x.kind = "open")
    (hs : OpenShape x.«open») (hn : x.«open».kind = KindNotice → NoticeOpenAt e x.«open») : Allowed O e x := by
  refine ⟨fun _ => hs, fun h => ?_, fun h => ?_, fun h => ?_, fun _ => hn⟩ <;> rw [hk] at h <;> contradiction

/-- The next episode opened, its Open emitted and its obligation held, as `openDeliver` and
`addNotice` write them. -/
theorem Ext.open_owe (o : Core.Open) (ow : Owed) (hs : OpenShape o) (hn : o.kind = KindNotice → NoticeOpenAt e o)
    (hep : o.episode = st.s.lastEpisode + 1) (hk : oKey ow = (o.kind, o.subject, o.episode)) :
    Ext (Allowed O e) st
      (((st.setState { st.s with lastEpisode := st.s.lastEpisode + 1 }).emit (openEffect o)).owe ow) := by
  refine ⟨[{ openEffect o with id := st.s.lastEffect + 1 }], rfl, ?_, ?_, ?_,
    fun o' ho' => Or.inl ⟨o', mem_insertBy_of_mem _ _ _ ho', rfl⟩⟩
  · intro x hx
    simp only [List.mem_singleton] at hx
    subst hx
    exact allowed_open _ rfl hs hn
  · have : opens [{ openEffect o with id := st.s.lastEffect + 1 }] = [{ openEffect o with id := st.s.lastEffect + 1 }] := by
      simp [opens, openEffect, effect, EffectOpen]
    rw [this]
    exact ⟨hep, rfl⟩
  · intro o' ho'
    simp only [St.owe_eq, St.emit_eq, St.setState_eq] at ho'
    rcases mem_insertBy_cases _ _ _ ho' with rfl | ho'
    · exact Or.inr ⟨{ openEffect o with id := st.s.lastEffect + 1 },
        by simp [opens, openEffect, effect, EffectOpen], hk.symm⟩
    · exact Or.inl ⟨o', ho', rfl⟩

/-- `openDeliver` opens the next episode under the deliver or the start bound. -/
theorem St.openDeliver_ext (a id : String) : Ext (Allowed O e) st (st.openDeliver a id) := by
  unfold St.openDeliver
  dsimp only
  split
  · exact Ext.refl _
  · exact Ext.open_owe _ _ _ ⟨rfl, Or.inl ⟨rfl, by split <;> simp⟩⟩
      (fun h => absurd (show KindDeliver = KindNotice from h) (by decide)) rfl rfl

/-- `addNotice` opens the next episode of a new notice that tells no obligation, at a `notice_ready`
of that notice or at a `prepared`. -/
theorem St.addNotice_ext (id to issue cause : String) (telling : Bool)
    (he : (e.kind = EventNoticeReady ∧ id = e.noticeReady.notice ∧ to = e.noticeReady.to ∧
      telling = e.noticeReady.telling) ∨
      e.kind = EventPrepared) :
    Ext (Allowed O e) st (st.addNotice id to issue cause telling) := by
  unfold St.addNotice
  split
  · exact Ext.refl _
  · dsimp only
    split
    · exact Ext.of_same rfl rfl rfl
    · rename_i ht
      refine (Ext.of_same rfl rfl rfl).trans (Ext.open_owe _ _ _ ⟨rfl, Or.inr ⟨rfl, rfl⟩⟩ (fun _ => ?_) rfl rfl)
      rcases he with ⟨h1, h2, hto, h3⟩ | h
      · exact Or.inl ⟨h1, by rw [← h3]; simpa using ht, by simp [hto, h2]⟩
      · exact Or.inr h

theorem St.setState_ext (s : State) (hl : s.lastEpisode = st.s.lastEpisode) (ho : s.owed = st.s.owed) :
    Ext (Allowed O e) st (st.setState s) := Ext.of_same rfl hl ho

theorem allowed_close (x : Effect) (hk : x.kind = "close") (hc : CloseAt e x.close)
    (ho : ∃ o ∈ O, o.kind = x.close.kind ∧ o.subject = x.close.subject ∧ o.episode = x.close.episode) :
    Allowed O e x := by
  refine ⟨fun h => ?_, fun _ => ⟨hc, ho⟩, fun h => ?_, fun h => ?_, fun h => ?_⟩ <;> rw [hk] at h <;> contradiction

theorem allowed_moot (x : Effect) (hk : x.kind = "moot") (hm : MootAt e x.moot)
    (ho : ∃ o ∈ O, o.kind = x.moot.kind ∧ o.subject = x.moot.subject ∧ o.episode = x.moot.episode) :
    Allowed O e x := by
  refine ⟨fun h => ?_, fun h => ?_, fun _ => ⟨hm, ho⟩, fun h => ?_, fun h => ?_⟩ <;> rw [hk] at h <;> contradiction

theorem allowed_carried (x : Effect) (hk : x.kind = "notice_carried")
    (hc : e.kind = EventNoticeShown ∧ x.noticeCarried.notice = e.noticeShown.notice ∧
      x.noticeCarried.agent = e.noticeShown.agent ∧ x.noticeCarried.launch = e.noticeShown.launch) :
    Allowed O e x := by
  refine ⟨fun h => ?_, fun h => ?_, fun h => ?_, fun _ => hc, fun h => ?_⟩ <;> rw [hk] at h <;> contradiction

/-- An emitted effect whose kind is none of the four obligation kinds. -/
theorem St.emit_ext' (x : Effect)
    (hb : x.kind ≠ "open" ∧ x.kind ≠ "close" ∧ x.kind ≠ "moot" ∧ x.kind ≠ "notice_carried") :
    Ext (Allowed O e) st (st.emit x) := St.emit_ext st x _ rfl hb

theorem St.emitAwaited_ext' (x : Effect)
    (hb : x.kind ≠ "open" ∧ x.kind ≠ "close" ∧ x.kind ≠ "moot" ∧ x.kind ≠ "notice_carried") :
    Ext (Allowed O e) st (st.emitAwaited x).1 := St.emitAwaited_ext st x _ rfl hb

theorem St.endOwed_ext (p : Owed → Bool) (mk : Owed → Effect)
    (hmk : ∀ o ∈ st.s.owed, p o = true → (mk o).kind ≠ EffectOpen ∧ Allowed O e (mk o) ∧ Ends (mk o) o) :
    Ext (Allowed O e) st (st.endOwed p mk) := by
  unfold St.endOwed
  dsimp only
  have hfold : ∀ (L : List Owed) (st0 : St),
      (∀ o ∈ L, p o = true → (mk o).kind ≠ EffectOpen ∧ Allowed O e (mk o) ∧ Ends (mk o) o) →
      ∃ new, (L.foldl (fun st o => if p o then st.emit (mk o) else st) st0).effects = st0.effects ++ new ∧
        (∀ x ∈ new, x.kind ≠ EffectOpen ∧ Allowed O e x) ∧
        (L.foldl (fun st o => if p o then st.emit (mk o) else st) st0).s.owed = st0.s.owed ∧
        (L.foldl (fun st o => if p o then st.emit (mk o) else st) st0).s.lastEpisode = st0.s.lastEpisode ∧
        ∀ o ∈ L, p o = true → ∃ x ∈ new, Ends x o := by
    intro L
    induction L with
    | nil => intro st0 _; exact ⟨[], by simp, by simp, rfl, rfl, by simp⟩
    | cons o os ih =>
      intro st0 h
      simp only [List.foldl_cons]
      have h' := fun o' (ho' : o' ∈ os) => h o' (List.mem_cons_of_mem _ ho')
      split
      · rename_i hp
        obtain ⟨hk, ha, hend⟩ := h o (List.mem_cons_self ..) hp
        obtain ⟨new, he, hall, hown, hl, hends⟩ := ih (st0.emit (mk o)) h'
        refine ⟨{ mk o with id := st0.s.lastEffect + 1 } :: new, ?_, ?_, hown, hl, ?_⟩
        · rw [he]; simp [St.emit_eq]
        · intro x hx
          simp only [List.mem_cons] at hx
          rcases hx with rfl | hx
          · exact ⟨hk, ha⟩
          · exact hall x hx
        · intro o' ho' hp'
          simp only [List.mem_cons] at ho'
          rcases ho' with rfl | ho'
          · exact ⟨_, List.mem_cons_self .., hend⟩
          · obtain ⟨x, hx, hx'⟩ := hends o' ho' hp'
            exact ⟨x, List.mem_cons_of_mem _ hx, hx'⟩
      · rename_i hp
        obtain ⟨new, he, hall, hown, hl, hends⟩ := ih st0 h'
        refine ⟨new, he, hall, hown, hl, ?_⟩
        intro o' ho' hp'
        simp only [List.mem_cons] at ho'
        rcases ho' with rfl | ho'
        · simp_all
        · exact hends o' ho' hp'
  obtain ⟨new, he, hall, hown, hl, hends⟩ := hfold _ st hmk
  have hopens : opens new = [] := by
    simp only [opens, List.filter_eq_nil_iff]
    intro x hx; simpa using (hall x hx).1
  refine ⟨new, he, fun x hx => (hall x hx).2, ?_, fun o ho => ?_, fun o ho => ?_⟩
  · rw [hopens]; show _ = st.s.lastEpisode; exact hl
  · simp only [St.setOwed_eq, List.mem_filter] at ho
    rw [hown] at ho
    exact Or.inl ⟨o, ho.1, rfl⟩
  · cases hp : p o
    · refine Or.inl ⟨o, ?_, rfl⟩
      simp only [St.setOwed_eq, List.mem_filter]
      rw [hown]; exact ⟨ho, by simp [hp]⟩
    · exact Or.inr (hends o ho hp)

/-- `closeCarried` at a turn's start: a Close of each deliver obligation the task carries, which the
core held. -/
theorem St.closeCarried_ext (u : Task) (hO : ∀ o ∈ st.s.owed, o ∈ O)
    (he : e.kind = EventTurnStarted ∨ e.kind = EventPromptAnswer ∨ e.kind = EventPromptResult) :
    Ext (Allowed O e) st (st.closeCarried u "started") := by
  unfold St.closeCarried
  refine St.endOwed_ext _ _ _ fun o ho hp =>
    ⟨by show ("close" : String) ≠ "open"; decide, ?_, Or.inl ⟨rfl, rfl⟩⟩
  have hk : o.kind = KindDeliver := by simp [carriedBy] at hp; exact hp.1
  exact allowed_close _ rfl (Or.inl ⟨hk, rfl, he⟩) ⟨o, hO o ho, rfl, rfl, rfl⟩

/-- `mootCarried` at a withdrawing event that names its cause `by_`. -/
theorem St.mootCarried_ext (u : Task) (by_ : String) (hO : ∀ o ∈ st.s.owed, o ∈ O)
    (hm : ∀ o : Owed, o.kind = KindDeliver → MootAt e ⟨o.kind, o.subject, o.episode, by_⟩) :
    Ext (Allowed O e) st (st.mootCarried u by_) := by
  unfold St.mootCarried
  refine St.endOwed_ext _ _ _ fun o ho hp =>
    ⟨by show ("moot" : String) ≠ "open"; decide, ?_, Or.inr (Or.inl ⟨rfl, rfl⟩)⟩
  have hk : o.kind = KindDeliver := by simp [carriedBy] at hp; exact hp.1
  exact allowed_moot _ rfl (hm o hk) ⟨o, hO o ho, rfl, rfl, rfl⟩

theorem St.mootAgent_ext (a by_ : String) (hO : ∀ o ∈ st.s.owed, o ∈ O)
    (hm : ∀ o : Owed, o.kind = KindDeliver → MootAt e ⟨o.kind, o.subject, o.episode, by_⟩) :
    Ext (Allowed O e) st (st.mootAgent a by_) := by
  unfold St.mootAgent
  refine St.endOwed_ext _ _ _ fun o ho hp =>
    ⟨by show ("moot" : String) ≠ "open"; decide, ?_, Or.inr (Or.inl ⟨rfl, rfl⟩)⟩
  have hk : o.kind = KindDeliver := by simp at hp; exact hp.1
  exact allowed_moot _ rfl (hm o hk) ⟨o, hO o ho, rfl, rfl, rfl⟩

theorem St.requeued_ext (seq : Int64) : Ext (Allowed O e) st (st.requeued seq) := by
  unfold St.requeued
  split
  · exact Ext.refl _
  · split
    · exact Ext.refl _
    · exact St.openDeliver_ext _ _ _

theorem St.requeueOrDrop_ext (seq : Int64) : Ext (Allowed O e) st (st.requeueOrDrop seq) := by
  unfold St.requeueOrDrop
  dsimp only
  split
  · exact St.dropWithdrawn_ext _ _
  · exact (St.dropWithdrawn_ext _ _).trans (St.requeued_ext _ _)
/-- Proves that an effect constructor's kind is none of the four obligation kinds. -/
macro "kinds" : tactic => `(tactic| (simp only [effect, renderEffect, prepareEffect, promptEffect,
  askStateEffect, compactEffect, publishEffect, taskStartedEffect, taskEndedEffect, invalidateEffect,
  noticeCarriedEffect, needEffect, noNeedEffect, replaceEffect, failEffect, progressEffect, workEffect,
  waitEndedEffect, alarmEffect, EffectRender, EffectPrepare, EffectPrompt, EffectAskState, EffectCompact,
  EffectPublish, EffectTaskStarted, EffectTaskEnded, EffectInvalidateWork, EffectAlarm, EffectNeed,
  EffectNoNeed, EffectReplace, EffectFail, EffectProgress, EffectWork, EffectWaitEnded]) <;> decide)

/-- The functions `ext_peel` peels, each by its lemma `<function>_ext` (an emit by `emit_ext'`).
The lemmas of `confirm`, `closeCarried`, `mootCarried` and `mootAgent` leave their hypotheses as
goals after the chain's. -/
def peelable : List Lean.Name :=
  [``St.requeueOrDrop, ``St.requeued, ``St.addNotice, ``St.openDeliver, ``St.chargePrompt, ``St.busy,
   ``St.unneed, ``St.dropWithdrawn, ``St.entry, ``St.observe, ``St.cancel, ``St.takePending,
   ``St.ensureSession, ``St.begin, ``St.removeNotice, ``St.removeTask, ``St.addTask, ``St.onSession,
   ``St.onTask, ``St.onNotice, ``St.onNoticeIdx, ``St.setSessions, ``St.setTasks, ``St.setNotices,
   ``St.setPending, ``St.setState, ``St.emit, ``St.emitAwaited, ``St.confirm, ``St.closeCarried,
   ``St.mootCarried, ``St.mootAgent, ``St.answerRejected, ``St.answerOutcome, ``St.resultError,
   ``St.resultOutcome, ``St.replayedStart, ``St.endOwed, ``St.setOwed, ``St.downNotices, ``St.round,
   ``St.roundSessions, ``St.roundNotices, ``St.dispatchNotice, ``St.noticeRoute, ``St.noticeVoid,
   ``St.noticeSend, ``St.voidPublishing, ``St.ask, ``St.relaunchRecord, ``St.send, ``St.expireOne,
   ``St.tellWork, ``St.updateAlarm]

open Lean Elab Tactic Meta in
/-- Puts the goals that are `Ext` first, the side conditions after them. -/
def extFirst : TacticM Unit := do
  let gs ← getGoals
  let isExt := fun (g : MVarId) => do return (← instantiateMVars (← g.getType)).isAppOf ``Ext
  let exts ← gs.filterM isExt
  let others ← gs.filterM fun g => do return !(← isExt g)
  setGoals (exts ++ others)

open Lean Elab Tactic Meta in
/-- Peels the outermost call of the chain on the right of an `Ext` goal: the goal `Ext P st (f X …)`
becomes `Ext P st X`, and `Ext P X (f X …)` is closed by `f`'s lemma. It reads the call's head, so
it never unfolds a function to match another. -/
elab "ext_peel" : tactic => withMainContext do
  let g ← getMainGoal
  let ty := (← instantiateMVars (← g.getType)).consumeMData
  let args := ty.getAppArgs
  if args.size < 3 then throwError "ext_peel: not an Ext goal"
  let st := args[args.size - 2]!
  let t := args[args.size - 1]!.consumeMData.headBeta
  if t == st then
    evalTactic (← `(tactic| exact Ext.refl _))
    return
  if t.isAppOfArity ``Prod.fst 3 && t.appArg!.consumeMData.isAppOfArity ``Prod.mk 4 then
    evalTactic (← `(tactic| dsimp only))
    return
  let call := if t.isAppOfArity ``Prod.fst 3 then t.appArg!.consumeMData.headBeta else t
  if call.isAppOfArity ``List.foldl 5 then
    if t.isAppOfArity ``Prod.fst 3 then
      let lem := mkIdent `Delivery.foldl_ext_pair
      evalTactic (← `(tactic| refine Ext.trans ?_ ($lem _ ?_ _ _)))
    else
      let lem := mkIdent `Delivery.foldl_ext_st
      evalTactic (← `(tactic| refine Ext.trans ?_ ($lem _ ?_ _ _)))
    extFirst
    return
  let some h := call.getAppFn.constName? | throwError "ext_peel: no call in {call.ctorName}: {call}"
  unless peelable.contains h do throwError "ext_peel: {h} is not peeled"
  let some x := call.getAppArgs[0]? | throwError "ext_peel: no argument"
  let xs ← Term.exprToSyntax x
  let lem := mkIdent (if h == ``St.emit then ``St.emit_ext'
    else if h == ``St.emitAwaited then ``St.emitAwaited_ext'
    else Name.mkStr h.getPrefix (h.getString! ++ "_ext"))
  evalTactic (← `(tactic| refine Ext.trans (b := $xs) ?_ ?_))
  evalTactic (← `(tactic| rotate_left))
  evalTactic (← `(tactic| apply $lem:ident))
  if h == ``St.emit || h == ``St.emitAwaited then evalTactic (← `(tactic| kinds))
  if h == ``St.setState then evalTactic (← `(tactic| (rfl; rfl)))
  extFirst

/-- `confirm` at a turn's start: the carried obligations close as started. -/
theorem St.confirm_ext (seq : Int64) (hO : ∀ o ∈ st.s.owed, o ∈ O)
    (he : e.kind = EventTurnStarted ∨ e.kind = EventPromptAnswer ∨ e.kind = EventPromptResult) :
    Ext (Allowed O e) st (st.confirm seq) := by
  unfold St.confirm
  split
  · exact Ext.refl _
  · dsimp only
    repeat' split
    all_goals repeat ext_peel
    all_goals first | exact hO | exact he

theorem Ext.of_keys {P : Effect → Prop} {st st' : St} (he : st'.effects = st.effects)
    (hl : st'.s.lastEpisode = st.s.lastEpisode) (ho : ∀ o ∈ st'.s.owed, ∃ o' ∈ st.s.owed, oKey o' = oKey o)
    (hk : ∀ o ∈ st.s.owed, ∃ o' ∈ st'.s.owed, oKey o' = oKey o) : Ext P st st' :=
  ⟨[], by simp [he], by simp, by simp [opens, Consecutive, hl], fun o h => Or.inl (ho o h),
    fun o h => Or.inl (hk o h)⟩

theorem foldl_ext_st {α : Type} {P : Effect → Prop} (g : St → α → St) (hg : ∀ st a, Ext P st (g st a)) :
    ∀ (L : List α) (st : St), Ext P st (L.foldl g st)
  | [], _ => Ext.refl _
  | a :: as, st => (hg st a).trans (foldl_ext_st g hg as _)

theorem foldl_ext_pair {α : Type} {P : Effect → Prop} (g : St × Bool → α → St × Bool)
    (hg : ∀ acc a, Ext P acc.1 (g acc a).1) : ∀ (L : List α) (acc : St × Bool), Ext P acc.1 (L.foldl g acc).1
  | [], _ => Ext.refl _
  | a :: as, acc => (hg acc a).trans (foldl_ext_pair g hg as _)

/-! ## The rows of the events -/

theorem St.turnOutcome_ext (ev : TurnOutcome) : Ext (Allowed O e) st (st.turnOutcome ev) := by
  unfold St.turnOutcome; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.up_ext (ev : Up) : Ext (Allowed O e) st (st.up ev) := by
  unfold St.up; dsimp only
  repeat ext_peel

theorem St.connected_ext (ev : Connected) : Ext (Allowed O e) st (st.connected ev) := by
  unfold St.connected; repeat' split
  all_goals repeat ext_peel

theorem St.stepSeen_ext (ev : Turn) : Ext (Allowed O e) st (st.stepSeen ev) := by
  unfold St.stepSeen; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.activityReported_ext (ev : Background) : Ext (Allowed O e) st (st.activityReported ev) := by
  unfold St.activityReported; repeat' split
  all_goals repeat ext_peel

theorem St.compactAsked_ext (ev : CompactAsked) : Ext (Allowed O e) st (st.compactAsked ev) := by
  unfold St.compactAsked; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.compactEnded_ext (id : Core.EffectID) (ok : Bool) : Ext (Allowed O e) st (st.compactEnded id ok) := by
  unfold St.compactEnded; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.agentState_ext (ev : AgentState) : Ext (Allowed O e) st (st.agentState ev) := by
  unfold St.agentState; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.restart_ext : Ext (Allowed O e) st st.restart := by
  unfold St.restart; dsimp only
  repeat ext_peel

theorem St.published_ext (ev : Published) : Ext (Allowed O e) st (st.published ev) := by
  unfold St.published; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.turnEnded_ext (ev : Turn) : Ext (Allowed O e) st (st.turnEnded ev) := by
  unfold St.turnEnded; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.workPoint_ext (ev : WorkPoint) : Ext (Allowed O e) st (st.workPoint ev) := by
  unfold St.workPoint; repeat' split
  all_goals repeat ext_peel

theorem St.prepared_ext (ev : Prepared) (he : e.kind = EventPrepared) :
    Ext (Allowed O e) st (st.prepared ev) := by
  unfold St.prepared; dsimp only; repeat' split
  all_goals repeat ext_peel
  all_goals exact Or.inr he

theorem St.lateRefusal_ext (ev : LateRefusal) : Ext (Allowed O e) st (st.lateRefusal ev) := by
  unfold St.lateRefusal; dsimp only; repeat' split
  all_goals repeat ext_peel
/-! What the core holds is the same after each write that ends no obligation: the hypotheses of the
lemmas of `confirm` and of the Moots carry over the writes before them. -/

@[simp] theorem St.observe_owed (a : String) (obs : Obs) : (st.observe a obs).1.s.owed = st.s.owed := by
  unfold St.observe; split <;> rfl
@[simp] theorem St.takePending_owed (id : Core.EffectID) : (st.takePending id).1.s.owed = st.s.owed := by
  unfold St.takePending; split <;> rfl
@[simp] theorem St.cancel_owed (id : Core.EffectID) : (st.cancel id).1.s.owed = st.s.owed := by
  unfold St.cancel; split
  · rfl
  · split <;> rfl
@[simp] theorem St.dropWithdrawn_owed (seq : Int64) : (st.dropWithdrawn seq).1.s.owed = st.s.owed := by
  unfold St.dropWithdrawn; split
  · split <;> rfl
  · rfl
@[simp] theorem St.unneed_owed (n : Notice) : (st.unneed n).s.owed = st.s.owed := by
  unfold St.unneed; split <;> rfl
@[simp] theorem St.ensureSession_owed (a : String) : (st.ensureSession a).s.owed = st.s.owed := by
  unfold St.ensureSession; split <;> rfl

@[simp] theorem St.setState_s' (s : State) : (st.setState s).s = s := rfl
@[simp] theorem St.onTask_owed (seq : Int64) (f : Task → Task) : (st.onTask seq f).s.owed = st.s.owed := rfl
@[simp] theorem St.onSession_owed (a : String) (f : Session → Session) :
    (st.onSession a f).s.owed = st.s.owed := rfl
@[simp] theorem St.onNotice_owed (id : String) (f : Notice → Notice) :
    (st.onNotice id f).s.owed = st.s.owed := rfl
@[simp] theorem St.onNoticeIdx_owed (i : Nat) (f : Notice → Notice) :
    (st.onNoticeIdx i f).s.owed = st.s.owed := rfl
@[simp] theorem St.emit_owed (x : Effect) : (st.emit x).s.owed = st.s.owed := rfl
@[simp] theorem St.emitAwaited_owed (x : Effect) : (st.emitAwaited x).1.s.owed = st.s.owed := rfl
@[simp] theorem St.addTask_owed (u : Task) : (st.addTask u).s.owed = st.s.owed := rfl
@[simp] theorem St.removeTask_owed (seq : Int64) : (st.removeTask seq).s.owed = st.s.owed := rfl
@[simp] theorem St.removeNotice_owed (id : String) : (st.removeNotice id).s.owed = st.s.owed := rfl
@[simp] theorem St.setTasks_owed (us : List Task) : (st.setTasks us).s.owed = st.s.owed := rfl
@[simp] theorem St.setSessions_owed (xs : List Session) : (st.setSessions xs).s.owed = st.s.owed := rfl
@[simp] theorem St.begin_owed (id : Core.EffectID) : (st.begin id).s.owed = st.s.owed := rfl
@[simp] theorem St.entry_owed (a role : String) (f : RoleEntry → RoleEntry) :
    (st.entry a role f).s.owed = st.s.owed := by
  unfold St.entry; dsimp only; split <;> rfl
@[simp] theorem St.busy_owed (a task : String) (newer : Bool) : (st.busy a task newer).s.owed = st.s.owed := by
  unfold St.busy; dsimp only; split <;> rfl
@[simp] theorem St.chargePrompt_owed (a : String) : (st.chargePrompt a).s.owed = st.s.owed := by
  unfold St.chargePrompt; dsimp only; split
  · rfl
  · split <;> rfl

/-- Discharges the hypothesis that the core held only obligations of `O`, from `hO` about the state
the chain started from. -/
macro "owed_from " h:ident : tactic =>
  `(tactic| first | exact $h | (intro o ho; simp at ho; exact $h o ho))

/-- Discharges the event kind a `confirm` closes at. -/
macro "close_kind " h:ident : tactic =>
  `(tactic| first | exact $h | exact Or.inl $h | exact Or.inr (Or.inl $h) | exact Or.inr (Or.inr $h))

theorem St.answerRejected_ext (u : Task) (ev : PromptAnswer) (newer : Bool) :
    Ext (Allowed O e) st (st.answerRejected u ev newer).1 := by
  unfold St.answerRejected; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.answerOutcome_ext (u : Task) (ev : PromptAnswer) (newer : Bool) (hO : ∀ o ∈ st.s.owed, o ∈ O)
    (he : e.kind = EventPromptAnswer) : Ext (Allowed O e) st (st.answerOutcome u ev newer) := by
  unfold St.answerOutcome; dsimp only; repeat' split
  all_goals repeat ext_peel
  all_goals first | owed_from hO | close_kind he

theorem St.promptAnswer_ext (ev : PromptAnswer) (hO : ∀ o ∈ st.s.owed, o ∈ O)
    (he : e.kind = EventPromptAnswer) : Ext (Allowed O e) st (st.promptAnswer ev) := by
  unfold St.promptAnswer; dsimp only; repeat' split
  all_goals repeat ext_peel
  all_goals first | owed_from hO | close_kind he

theorem St.resultError_ext (u : Task) (ev : PromptResult) (cls : ResultClass) (now : Core.Time) :
    Ext (Allowed O e) st (st.resultError u ev cls now) := by
  unfold St.resultError; dsimp only; repeat' split
  all_goals repeat ext_peel

theorem St.resultOutcome_ext (u : Task) (ev : PromptResult) (newer : Bool) (hO : ∀ o ∈ st.s.owed, o ∈ O)
    (he : e.kind = EventPromptResult) : Ext (Allowed O e) st (st.resultOutcome u ev newer) := by
  unfold St.resultOutcome; dsimp only; repeat' split
  all_goals repeat ext_peel
  all_goals first | owed_from hO | close_kind he

theorem St.promptResult_ext (ev : PromptResult) (hO : ∀ o ∈ st.s.owed, o ∈ O)
    (he : e.kind = EventPromptResult) : Ext (Allowed O e) st (st.promptResult ev) := by
  unfold St.promptResult; dsimp only; repeat' split
  all_goals repeat ext_peel
  all_goals first | owed_from hO | close_kind he

theorem St.replayedStart_ext (ev : Turn) (hO : ∀ o ∈ st.s.owed, o ∈ O)
    (he : e.kind = EventTurnStarted) : Ext (Allowed O e) st (st.replayedStart ev) := by
  unfold St.replayedStart; dsimp only; repeat' split
  all_goals repeat ext_peel
  all_goals first | owed_from hO | close_kind he

theorem St.taskWithdrawn_ext (w : Withdrawn) (hO : ∀ o ∈ st.s.owed, o ∈ O)
    (he : e.kind = EventTaskWithdrawn) : Ext (Allowed O e) st (st.taskWithdrawn w) := by
  unfold St.taskWithdrawn; dsimp only; repeat' split
  all_goals repeat ext_peel
  all_goals first | owed_from hO | (intro o hk; exact Or.inl ⟨hk, he, rfl⟩)

theorem St.rendered_ext (ev : Rendered) (hO : ∀ o ∈ st.s.owed, o ∈ O)
    (he : e.kind = EventRendered ∧ ev = e.rendered) : Ext (Allowed O e) st (st.rendered ev) := by
  unfold St.rendered; dsimp only; repeat' split
  all_goals repeat ext_peel
  all_goals first
    | owed_from hO
    | (rename_i hn; intro o hk
       exact Or.inr (Or.inr (Or.inr ⟨hk, he.1, by rw [← he.2]; simpa using hn, rfl⟩)))

theorem St.noticeOf_id {id : String} {n : Notice} (h : st.noticeOf id = some n) : n.id = id := by
  have := List.find?_some h
  simpa using this

theorem St.setOwed_ext (f : Owed → Owed) (hf : ∀ o, oKey (f o) = oKey o) :
    Ext (Allowed O e) st (st.setOwed (st.s.owed.map f)) :=
  Ext.of_keys rfl rfl
    (fun o ho => by
      simp only [St.setOwed_eq, List.mem_map] at ho
      obtain ⟨o', ho', rfl⟩ := ho
      exact ⟨o', ho', (hf o').symm⟩)
    (fun o ho => ⟨f o, by simp only [St.setOwed_eq]; exact List.mem_map.2 ⟨o, ho, rfl⟩, hf o⟩)

/-- A row's body: peel the chain's outermost call where it is one; else inline the `let`s, or split
the outermost `if` or `match`. Peeling comes first, so `split` never looks inside a call. -/
macro "ext_body" : tactic => `(tactic| repeat' (first | ext_peel | dsimp only | split))

/-- A fold's step: its body for every accumulator and element. -/
macro "ext_fold" : tactic => `(tactic| (intro _ _; ext_body))

theorem St.turnStarted_ext (ev : Turn) (hO : ∀ o ∈ st.s.owed, o ∈ O)
    (he : e.kind = EventTurnStarted) : Ext (Allowed O e) st (st.turnStarted ev) := by
  unfold St.turnStarted; ext_body
  all_goals first | owed_from hO | close_kind he

theorem St.facts_ext (ev : AgentFacts) (hO : ∀ o ∈ st.s.owed, o ∈ O)
    (he : e.kind = EventFacts ∧ ev = e.facts) : Ext (Allowed O e) st (st.facts ev) := by
  obtain ⟨hk, rfl⟩ := he
  unfold St.facts; dsimp only
  split
  · rename_i hc
    have hb : e.facts.facts.blocked ≠ "" := by
      intro h; simp [h] at hc
    ext_body
    all_goals first
      | owed_from hO
      | (intro o hko; exact Or.inr (Or.inr (Or.inl ⟨hko, hk, hb, rfl⟩)))
  · ext_body
    all_goals ext_fold

theorem St.noticeWithdrawn_ext (w : Withdrawn) (hO : ∀ o ∈ st.s.owed, o ∈ O)
    (he : e.kind = EventNoticeWithdrawn ∧ w = e.withdrawn) : Ext (Allowed O e) st (st.noticeWithdrawn w) := by
  obtain ⟨hk, rfl⟩ := he
  unfold St.noticeWithdrawn
  split
  · exact Ext.refl _
  · rename_i n hn
    ext_body
    all_goals
      intro o ho hp
      simp only [noticeWait, Bool.and_eq_true, beq_iff_eq] at hp
      refine ⟨by show ("moot" : String) ≠ "open"; decide,
        allowed_moot _ rfl ?_ ⟨o, hO o (by simpa using ho), rfl, rfl, rfl⟩, Or.inr (Or.inl ⟨rfl, rfl⟩)⟩
      exact Or.inr (Or.inl ⟨hp.1, hk, ⟨n.to, by change o.subject = _; rw [hp.2, St.noticeOf_id _ hn]⟩, rfl⟩)

theorem St.noticeShown_ext (ev : NoticeShown)
    (he : e.kind = EventNoticeShown ∧ ev = e.noticeShown) : Ext (Allowed O e) st (st.noticeShown ev) := by
  obtain ⟨hk, rfl⟩ := he
  unfold St.noticeShown
  split
  · exact Ext.refl _
  · rename_i n hn
    dsimp only
    split
    · exact Ext.refl _
    · refine Ext.trans (St.unneed_ext st n) ?_
      let t := st.unneed n
      cases how : t.owedOf KindNotice (Core.deliveryNoticeSubject n.to n.id) with
      | none =>
        simp only [show st.unneed n = t from rfl]
        refine (Ext.emit t _ (by simp [noticeCarriedEffect, effect, EffectNoticeCarried, EffectOpen]) (allowed_carried _ rfl
          ⟨hk, St.noticeOf_id _ hn, rfl, rfl⟩)).trans (St.removeNotice_ext _ _)
      | some owed =>
        have hfind : t.s.owed.find? (noticeWait n) = some owed := by
          exact how
        have hkind : owed.kind = KindNotice := by
          have hp := List.find?_some hfind
          simp only [noticeWait, Bool.and_eq_true, beq_iff_eq] at hp
          exact hp.1
        simp only [show st.unneed n = t from rfl]
        refine Ext.trans ?_ (St.removeNotice_ext _ _)
        let x := noticeCarriedEffect ⟨n.id, e.noticeShown.agent, e.noticeShown.launch, owed.subject, owed.episode⟩
        refine ⟨[{ x with id := t.s.lastEffect + 1 }], rfl, ?_, ?_, ?_, ?_⟩
        · intro y hy
          simp only [List.mem_singleton] at hy
          subst y
          exact allowed_carried _ rfl ⟨hk, St.noticeOf_id _ hn, rfl, rfl⟩
        · simp [opens, x, noticeCarriedEffect, effect, EffectNoticeCarried, EffectOpen, Consecutive,
            St.emit_eq, St.setOwed_eq]
        · intro o ho
          have ho' : o ∈ removeFirst (noticeWait n) t.s.owed := by
            simpa only [St.emit_eq, St.setOwed_eq] using ho
          exact Or.inl ⟨o, mem_removeFirst_subset _ _ _ ho', rfl⟩
        · intro o ho
          rcases mem_removeFirst_or_find (noticeWait n) t.s.owed o ho with ho' | hf
          · exact Or.inl ⟨o, by simpa only [St.emit_eq, St.setOwed_eq] using ho', rfl⟩
          · have : o = owed := Option.some.inj (hf.symm.trans hfind)
            subst o
            exact Or.inr ⟨_, List.mem_singleton_self _, Or.inr (Or.inr ⟨rfl, hkind, rfl, rfl⟩)⟩

theorem St.taskReady_ext (ev : TaskReady) : Ext (Allowed O e) st (st.taskReady ev) := by
  unfold St.taskReady
  split
  · exact Ext.refl _
  · ext_body
    all_goals first
      | (intro o; split <;> rfl)
      | (ext_fold; all_goals (intro o; split <;> rfl))

theorem St.downNotices_ext (agent : String) (launch : Int64) :
    Ext (Allowed O e) st (st.downNotices agent launch) := by
  unfold St.downNotices; ext_body
  all_goals ext_fold

theorem St.down_ext (ev : Down) : Ext (Allowed O e) st (st.down ev) := by
  unfold St.down; ext_body
  all_goals ext_fold

theorem St.expireOne_ext (d : Due) : Ext (Allowed O e) st (st.expireOne d) := by
  unfold St.expireOne; ext_body

theorem St.expire_ext : Ext (Allowed O e) st st.expire := by
  unfold St.expire; ext_body
  all_goals ext_fold

theorem St.ask_ext (b : String) : Ext (Allowed O e) st (st.ask b).1 := by
  unfold St.ask; ext_body

theorem St.relaunchRecord_ext (b : String) : Ext (Allowed O e) st (st.relaunchRecord b).1 := by
  unfold St.relaunchRecord; ext_body

theorem St.send_ext (b : String) : Ext (Allowed O e) st (st.send b).1 := by
  unfold St.send; ext_body

theorem St.voidPublishing_ext (i : Nat) (n : Notice) : Ext (Allowed O e) st (st.voidPublishing i n).1 := by
  unfold St.voidPublishing; ext_body

theorem St.noticeRoute_ext (i : Nat) (n : Notice) : Ext (Allowed O e) st (st.noticeRoute i n).1 := by
  unfold St.noticeRoute; ext_body

theorem St.noticeVoid_ext (i : Nat) : Ext (Allowed O e) st (st.noticeVoid i).1 := by
  unfold St.noticeVoid; ext_body

theorem St.noticeSend_ext (i : Nat) : Ext (Allowed O e) st (st.noticeSend i).1 := by
  unfold St.noticeSend; ext_body

theorem St.dispatchNotice_ext (i : Nat) : Ext (Allowed O e) st (st.dispatchNotice i).1 := by
  unfold St.dispatchNotice; ext_body

theorem St.roundSessions_ext (ch : Bool) : Ext (Allowed O e) st (st.roundSessions ch).1 := by
  unfold St.roundSessions; ext_body
  all_goals ext_fold

theorem St.roundNotices_ext (ch : Bool) : Ext (Allowed O e) st (st.roundNotices ch).1 := by
  unfold St.roundNotices; ext_body
  all_goals ext_fold

theorem St.round_ext : Ext (Allowed O e) st st.round.1 := by
  unfold St.round; ext_body

end

theorem dispatchN_ext {O : List Owed} {e : Event} : ∀ (n : Nat) (st : St), Ext (Allowed O e) st (dispatchN n st)
  | 0, _ => Ext.refl _
  | n + 1, st => by
    unfold dispatchN; dsimp only; split
    · exact (St.round_ext st).trans (dispatchN_ext n _)
    · exact St.round_ext st

section
variable {O : List Owed} {e : Event} (st : St)

theorem St.dispatch_ext : Ext (Allowed O e) st st.dispatch := dispatchN_ext _ _

theorem St.tellWork_ext : Ext (Allowed O e) st st.tellWork := by
  unfold St.tellWork; ext_body
  all_goals ext_fold

theorem St.updateAlarm_ext : Ext (Allowed O e) st st.updateAlarm := by
  unfold St.updateAlarm; ext_body

theorem Ext.ite {P : Effect → Prop} {st a b : St} {c : Prop} [Decidable c] (ha : c → Ext P st a)
    (hb : ¬ c → Ext P st b) : Ext P st (if c then a else b) := by
  split
  · rename_i h; exact ha h
  · rename_i h; exact hb h

/-- Every row of `apply`, with the event's kind its branch tested. -/
theorem St.apply_ext (hO : ∀ o ∈ st.s.owed, o ∈ O) : Ext (Allowed O e) st (st.apply e) := by
  unfold St.apply
  repeat' with_reducible refine Ext.ite (fun hc => ?_) (fun _ => ?_)
  all_goals first
    | exact Ext.refl _
    | (have hk := beq_iff_eq.mp hc
       try dsimp only
       first
        | exact St.taskReady_ext _ _
        | exact St.taskWithdrawn_ext _ _ hO hk
        | exact St.addNotice_ext _ _ _ _ _ _ (Or.inl ⟨hk, rfl, rfl, rfl⟩)
        | exact St.noticeWithdrawn_ext _ _ hO ⟨hk, rfl⟩
        | exact St.compactAsked_ext _ _
        | exact St.begin_ext _ _
        | exact St.workPoint_ext _ _
        | exact St.connected_ext _ _
        | exact St.turnStarted_ext _ _ hO hk
        | exact St.turnEnded_ext _ _
        | exact St.stepSeen_ext _ _
        | exact St.activityReported_ext _ _
        | exact St.promptResult_ext _ _ hO hk
        | exact St.lateRefusal_ext _ _
        | exact St.turnOutcome_ext _ _
        | exact St.noticeShown_ext _ _ ⟨hk, rfl⟩
        | exact St.rendered_ext _ _ hO ⟨hk, rfl⟩
        | exact St.prepared_ext _ _ hk
        | exact St.promptAnswer_ext _ _ hO hk
        | exact St.agentState_ext _ _
        | exact St.published_ext _ _
        | exact St.compactEnded_ext _ _ _
        | exact St.up_ext _ _
        | exact St.down_ext _ _
        | exact St.facts_ext _ _ hO ⟨hk, rfl⟩
        | exact St.restart_ext _)

theorem St.expireOne_owed (d : Due) : (st.expireOne d).s.owed = st.s.owed := by
  unfold St.expireOne; (try dsimp only); (repeat' split) <;> simp

theorem St.expire_owed : st.expire.s.owed = st.s.owed := by
  unfold St.expire; dsimp only
  suffices h : ∀ (L : List Due) (st' : St), (L.foldl St.expireOne st').s.owed = st'.s.owed from h _ _
  intro L
  induction L with
  | nil => intro _; rfl
  | cons d ds ih => intro st'; simp only [List.foldl_cons]; rw [ih, St.expireOne_owed]

end

/-- The step that applies `e` to `s` appends only effects allowed at `e`, given the obligations `s`
held, and keeps or ends each of them. -/
theorem step_ext (l : Limits) (s : State) (e : Event) :
    ∃ st' : St, step l s e = (st'.s, st'.effects) ∧
      Ext (Allowed s.owed e) ⟨l, { s with now := max s.now e.at }, []⟩ st' := by
  refine ⟨_, rfl, ?_⟩
  refine (St.expire_ext _).trans ((St.apply_ext _ ?_).trans ((St.dispatch_ext _).trans
    ((St.tellWork_ext _).trans (St.updateAlarm_ext _))))
  intro o ho
  rw [St.expire_owed] at ho
  exact ho

/-- The effects of one step: each allowed at the event, given what the state held; the Opens of the
next episodes; and each obligation the state held kept, by its key, or ended by one of them. -/
theorem step_new (l : Limits) (s : State) (e : Event) :
    (∀ x ∈ (step l s e).2, Allowed s.owed e x) ∧
    Consecutive s.lastEpisode ((opens (step l s e).2).map (·.«open».episode)) (step l s e).1.lastEpisode ∧
    ∀ o ∈ s.owed, (∃ o' ∈ (step l s e).1.owed, oKey o' = oKey o) ∨ ∃ x ∈ (step l s e).2, Ends x o := by
  obtain ⟨st', hstep, new, heff, hall, hcons, -, hkept⟩ := step_ext l s e
  have hnew : st'.effects = new := by simpa using heff
  rw [hstep]
  exact ⟨fun x hx => hall x (hnew ▸ hx), hnew ▸ hcons, fun o ho => by
    rcases hkept o ho with h | ⟨x, hx, h⟩
    · exact Or.inl h
    · exact Or.inr ⟨x, hnew ▸ hx, h⟩⟩

theorem delivery_opens_shaped : OpensShaped step := by
  intro l s e _
  obtain ⟨st', hstep, new, heff, hall, hcons, -, -⟩ := step_ext l s e
  have hnew : st'.effects = new := by simpa using heff
  rw [hstep]
  refine ⟨fun x hx hk => (hall x (hnew ▸ hx)).1 hk, ?_⟩
  show Consecutive s.lastEpisode ((opens st'.effects).map (·.«open».episode)) st'.s.lastEpisode
  rw [hnew]
  exact hcons

theorem delivery_close_at_outcome : CloseAtOutcome step := by
  intro l s e _ x hx hk
  exact ((step_new l s e).1 x hx).2.1 hk

theorem delivery_moot_at_withdrawing : MootAtWithdrawing step := by
  intro l s e _ x hx hk
  exact ((step_new l s e).1 x hx).2.2.1 hk

theorem delivery_carried_only_at_show : CarriedOnlyAtShow step := by
  intro l s e _ x hx hk
  exact ((step_new l s e).1 x hx).2.2.2.1 hk

theorem delivery_work_point_keeps : WorkPointKeeps step := by
  intro l s e _ hk
  have hnc : ∀ x ∈ (step l s e).2, x.kind ≠ EffectClose ∧ x.kind ≠ EffectMoot := by
    intro x hx
    have ha := (step_new l s e).1 x hx
    refine ⟨fun hc => ?_, fun hm => ?_⟩
    · rcases (ha.2.1 hc).1 with ⟨-, -, h | h | h⟩ | ⟨-, -, h, -⟩ <;> rw [hk] at h <;> exact absurd h (by decide)
    · rcases (ha.2.2.1 hm).1 with ⟨-, h, -⟩ | ⟨-, h, -⟩ | ⟨-, h, -⟩ | ⟨-, h, -⟩ <;> rw [hk] at h <;>
        exact absurd h (by decide)
  refine ⟨hnc, fun o ho => ?_⟩
  rcases (step_new l s e).2.2 o ho with ⟨o', ho', hkey⟩ | ⟨x, hx, h | h | h⟩
  · simp only [oKey, Prod.mk.injEq] at hkey
    exact ⟨o', ho', hkey.1, hkey.2.1, hkey.2.2⟩
  · exact absurd h.1 (hnc x hx).1
  · exact absurd h.1 (hnc x hx).2
  · have hc := ((step_new l s e).1 x hx).2.2.2.1 h.1
    rw [hk] at hc
    exact absurd hc.1 (by decide)

/-- info: 'Delivery.delivery_opens_shaped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_opens_shaped
/-- info: 'Delivery.delivery_close_at_outcome' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_close_at_outcome
/-- info: 'Delivery.delivery_moot_at_withdrawing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_moot_at_withdrawing
/-- info: 'Delivery.delivery_carried_only_at_show' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_carried_only_at_show
/-- info: 'Delivery.delivery_work_point_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_work_point_keeps

end Delivery
