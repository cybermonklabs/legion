import Cores.Sessions.Proofs.SlotInv
import Cores.Sessions.Proofs.RetFrame
import Cores.Sessions.Proofs.NoIdlePodStop

/-!
# Kept volumes within a step

For a step from `s` by `e`, `KC s e c` holds of each context the step passes through: each issue's
operation that is stopping or releasing a volume may release it (`volumeReleasable`), a park keeps
the admission it held in `s` unless `e` moves its issue to backlog, each `release_pod` emitted so far
releases a volume the step may release, and each `return_slot` emitted so far is the late admission's
or names an admission no operation that keeps a volume still holds. `kv` is what these read of an
issue.
-/

namespace Sessions

structure KV where
  key : String
  kind : OpKind
  phase : OpPhase
  tvol : String
  oadm : Int64
  volume : String

def kv (i : Issue) : KV := ⟨i.key, i.op.kind, i.op.phase, i.op.target.volume, i.op.admission, i.volume⟩

section
variable (s : State) (e : Event)

def sAdm (k : String) : Int64 := ((s.issue? k).map (·.op.admission)).getD 0

def ibk (k : String) : Prop := e.kind = EventIssueFacts ∧ e.issueFacts.issue = k ∧ e.issueFacts.status = Backlog

structure KOK (w : KV) : Prop where
  rc : (w.phase = PhaseStopping ∨ w.phase = PhaseReleasing) → w.tvol ≠ "" → volumeReleasable s e w.key w.tvol
  pa : w.kind = OpPark → w.oadm = sAdm s w.key ∨ ibk e w.key

def NRv (w : KV) (r : Int64) : Prop := w.kind = OpNone ∨ w.oadm ≠ r ∨ w.volume = ""

def lateRet (x : Effect) : Prop := e.kind = EventAdmitted ∧ x.returnSlot = e.admitted

structure KC (c : Ctx) : Prop where
  nd : (c.s.issues.map (·.key)).Nodup
  ok : ∀ i ∈ c.s.issues, KOK s e (kv i)
  ro : ∀ x ∈ c.out, x.kind = EffectReleasePod → x.podWork.target.volume ≠ "" →
    volumeReleasable s e x.podWork.issue x.podWork.target.volume
  rs : ∀ x ∈ c.out, x.kind = EffectReturnSlot → lateRet e x ∨
    (x.returnSlot.admission ≠ 0 ∧ ∀ i ∈ c.s.issues, i.key = x.returnSlot.issue → NRv (kv i) x.returnSlot.admission)

end

variable {s : State} {e : Event}

def kvl (c : Ctx) : List KV := c.s.issues.map kv

theorem mem_filter_rel {l : List Effect} {x : Effect} (h : x.kind = EffectReleasePod) : x ∈ l.filter isRel ↔ x ∈ l := by
  rw [List.mem_filter]; simp [isRel, h]

theorem mem_filter_ret {l : List Effect} {x : Effect} (h : x.kind = EffectReturnSlot) : x ∈ l.filter isRet ↔ x ∈ l := by
  rw [List.mem_filter]; simp [isRet, h]

/-- A context that reads alike in its issues and emits no new release or return keeps `KC`. -/
theorem KC.of_eq {c c' : Ctx} (hk : kvl c' = kvl c) (hrel : c'.out.filter isRel = c.out.filter isRel)
    (hret : rq c' = rq c) (h : KC s e c) : KC s e c' := by
  have hkeys : c'.s.issues.map (·.key) = c.s.issues.map (·.key) := by
    have := congrArg (List.map KV.key) hk
    simpa [kvl, kv, List.map_map, Function.comp_def] using this
  have hmem : ∀ i' ∈ c'.s.issues, ∃ i ∈ c.s.issues, kv i = kv i' := fun i' hi' => by
    have : kv i' ∈ kvl c := by rw [← hk]; exact List.mem_map_of_mem hi'
    obtain ⟨i, hi, he⟩ := List.mem_map.1 this
    exact ⟨i, hi, he⟩
  have hmem' : ∀ i ∈ c.s.issues, ∃ i' ∈ c'.s.issues, kv i' = kv i := fun i hi => by
    have : kv i ∈ kvl c' := by rw [hk]; exact List.mem_map_of_mem hi
    obtain ⟨i', hi', he⟩ := List.mem_map.1 this
    exact ⟨i', hi', he⟩
  refine ⟨by rw [hkeys]; exact h.nd, fun i' hi' => ?_, fun x hx hk' => ?_, fun x hx hk' => ?_⟩
  · obtain ⟨i, hi, he⟩ := hmem i' hi'
    rw [← he]; exact h.ok i hi
  · exact h.ro x ((mem_filter_rel hk').1 (hrel ▸ (mem_filter_rel hk').2 hx)) hk'
  · have hx' : x ∈ c.out := (mem_filter_ret hk').1 (by
      have : x ∈ rq c' := (mem_filter_ret hk').2 hx
      rw [hret] at this; exact this)
    rcases h.rs x hx' hk' with hl | ⟨hne, hall⟩
    · exact .inl hl
    · refine .inr ⟨hne, fun i' hi' hik => ?_⟩
      obtain ⟨i, hi, he⟩ := hmem i' hi'
      have hk2 : i.key = i'.key := congrArg KV.key he
      rw [← he]; exact hall i hi (hk2.trans hik)

theorem KC.of_rf {c c' : Ctx} (he : rf c' = rf c) (hret : rq c' = rq c) (h : KC s e c) : KC s e c' :=
  h.of_eq (by simp [kvl, rf_issues he]) (rf_out he) hret

/-! ## The issue of one key -/

def kvAt (c : Ctx) (k : String) : Option KV := (c.s.issue? k).map kv

def KK (s : State) (e : Event) (c : Ctx) (k : String) (w : KV) : Prop := KC s e c ∧ kvAt c k = some w

theorem KK.ok {c : Ctx} {k : String} {w : KV} (h : KK s e c k w) : KOK s e w := by
  obtain ⟨hc, hv⟩ := h
  obtain ⟨j, hj, rfl⟩ := Option.map_eq_some_iff.1 hv
  exact hc.ok j (State.issue?_mem hj).1

theorem KK.key {c : Ctx} {k : String} {w : KV} (h : KK s e c k w) : w.key = k := by
  obtain ⟨-, hv⟩ := h
  obtain ⟨j, hj, rfl⟩ := Option.map_eq_some_iff.1 hv
  exact (State.issue?_mem hj).2

theorem KK.of_find {c : Ctx} {k : String} {is : Issue} (h : KC s e c) (hf : c.s.issue? k = some is) :
    KK s e c k (kv is) :=
  ⟨h, by unfold kvAt; rw [hf]; rfl⟩

theorem KK.of_eq {c c' : Ctx} {k : String} {w : KV} (hk : kvl c' = kvl c)
    (hrel : c'.out.filter isRel = c.out.filter isRel) (hret : rq c' = rq c) (h : KK s e c k w) : KK s e c' k w := by
  refine ⟨h.1.of_eq hk hrel hret, ?_⟩
  have h1 : kvAt c' k = ((kvl c').find? (·.key == k)) := by
    simp only [kvAt, kvl, State.issue?, List.find?_map]; rfl
  have h2 : kvAt c k = ((kvl c).find? (·.key == k)) := by
    simp only [kvAt, kvl, State.issue?, List.find?_map]; rfl
  rw [h1, hk, ← h2]; exact h.2

theorem KK.of_rf {c c' : Ctx} {k : String} {w : KV} (he : rf c' = rf c) (hret : rq c' = rq c)
    (h : KK s e c k w) : KK s e c' k w :=
  h.of_eq (by simp [kvl, rf_issues he]) (rf_out he) hret

/-- A change of the issue of key `k`: each return so far keeps its reason, or there is none. -/
theorem KK.modIssue {c : Ctx} {k : String} {w w' : KV} (h : KK s e c k w) (g : Issue → Issue)
    (hgk : ∀ j, (g j).key = j.key) (hg : ∀ j : Issue, kv j = w → kv (g j) = w') (hok : KOK s e w')
    (hnr : rq c = [] ∨ ∀ r, r ≠ 0 → NRv w r → NRv w' r) : KK s e (c.modIssue k g) k w' := by
  obtain ⟨⟨hnd, hall, hro, hrs⟩, hv⟩ := h
  obtain ⟨j0, hj0, hqj0⟩ := Option.map_eq_some_iff.1 hv
  have huniq : ∀ j ∈ c.s.issues, j.key = k → j = j0 := fun j hj hk => State.issue?_unique hnd hj0 hj hk
  have hr := rel2_modIssue (R := fun i i' => i'.key = i.key ∧ (KOK s e (kv i) → KOK s e (kv i')) ∧
      (∀ r, r ≠ 0 → NRv (kv i) r → NRv (kv i') r ∨ rq c = []))
    (fun i => ⟨rfl, id, fun _ _ h => .inl h⟩)
    c k g fun i hi hk => ⟨hgk i, fun _ => by rw [huniq i hi hk, hg j0 hqj0]; exact hok, fun r hr0 hn => by
      rw [huniq i hi hk] at hn ⊢
      rw [hg j0 hqj0]
      rw [hqj0] at hn
      rcases hnr with h0 | h0
      · exact .inr h0
      · exact .inl (h0 r hr0 hn)⟩
  refine ⟨⟨?_, fun i' hi' => ?_, hro, fun x hx hk' => ?_⟩, ?_⟩
  · rw [Rel2.map_eq (f := Issue.key) (fun _ _ h => h.1) hr]; exact hnd
  · obtain ⟨i, hi, hR⟩ := hr.mem_right hi'
    exact hR.2.1 (hall i hi)
  · rcases hrs x hx hk' with hl | ⟨hne, hall'⟩
    · exact .inl hl
    · refine .inr ⟨hne, fun i' hi' hik => ?_⟩
      obtain ⟨i, hi, hR⟩ := hr.mem_right hi'
      rcases hR.2.2 _ hne (hall' i hi (hR.1.symm.trans hik)) with h1 | h1
      · exact h1
      · have : x ∈ rq c := (mem_filter_ret hk').2 hx
        rw [h1] at this; simp at this
  · simp only [kvAt]
    rw [Ctx.modIssue_issue? c k g hgk, hj0]
    simp [hg j0 hqj0]

theorem KK.modOp {c : Ctx} {k : String} {w w' : KV} (h : KK s e c k w) (f : Op → Op)
    (hg : ∀ j : Issue, kv j = w → kv { j with op := f j.op } = w') (hok : KOK s e w')
    (hnr : rq c = [] ∨ ∀ r, r ≠ 0 → NRv w r → NRv w' r) : KK s e (c.modOp k f) k w' :=
  h.modIssue _ (fun _ => rfl) hg hok hnr

/-- A change that keeps what `KC` reads of every issue. -/
theorem kvl_modIssue (c : Ctx) (k : String) (g : Issue → Issue) (hgk : ∀ j, (g j).key = j.key)
    (hg : ∀ j, kv (g j) = kv j) : kvl (c.modIssue k g) = kvl c := by
  simp only [kvl, Ctx.modIssue_issues, List.map_map]
  apply List.map_congr_left
  intro j _
  simp only [Function.comp]
  split <;> simp [hg]

theorem KK.keep {c : Ctx} {k k' : String} {w : KV} (h : KK s e c k w) (g : Issue → Issue)
    (hgk : ∀ j, (g j).key = j.key) (hg : ∀ j, kv (g j) = kv j) : KK s e (c.modIssue k' g) k w :=
  KK.of_eq (c := c) (c' := c.modIssue k' g) (kvl_modIssue c k' g hgk hg) rfl rfl h

theorem KK.keepOp {c : Ctx} {k k' : String} {w : KV} (h : KK s e c k w) (f : Op → Op)
    (hf : ∀ o, (f o).kind = o.kind ∧ (f o).phase = o.phase ∧ (f o).target.volume = o.target.volume ∧
      (f o).admission = o.admission) : KK s e (c.modOp k' f) k w :=
  h.keep _ (fun _ => rfl) fun j => by
    obtain ⟨h1, h2, h3, h4⟩ := hf j.op
    simp [kv, h1, h2, h3, h4]

macro "kvop" : tactic => `(tactic| (intro o; exact ⟨rfl, rfl, rfl, rfl⟩))

theorem KK.emit {c : Ctx} {k : String} {w : KV} (h : KK s e c k w) (x : Effect) (hrel : x.kind ≠ EffectReleasePod)
    (hret : x.kind ≠ EffectReturnSlot) : KK s e (c.emit_ x) k w :=
  KK.of_eq (c := c) (c' := c.emit_ x) rfl (by simp [isRel, hrel]) (rq_emit_ c x hret) h

theorem phaseEffect_spec {is : Issue} {x : Effect} (h : phaseEffect is = some x) :
    x.kind ≠ EffectReturnSlot ∧
    (x.kind = EffectReleasePod → is.op.phase = PhaseReleasing ∧ x.podWork.issue = is.key ∧
      x.podWork.target = is.op.target) := by
  revert h
  unfold phaseEffect
  dsimp only
  repeat' split
  all_goals intro h
  all_goals first
    | (simp at h; done)
    | (cases h; simp_all)

theorem KC.emitPhase {c : Ctx} (h : KC s e c) (k : String) : KC s e (c.emitPhase k) := by
  rw [Ctx.emitPhase_eq]
  split
  · exact h
  · rename_i is hfind
    split
    · exact h
    · rename_i x hx
      obtain ⟨hnr, hrel⟩ := phaseEffect_spec hx
      have hkk := KK.of_find h hfind
      have h1 : KC s e (c.emit_ x) := by
        refine ⟨h.nd, h.ok, fun y hy hk hv => ?_, fun y hy hk => ?_⟩
        · rw [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
          rcases hy with hy | rfl
          · exact h.ro y hy hk hv
          · obtain ⟨hp, hi, ht⟩ := hrel hk
            have := hkk.ok.rc (.inr (by simpa [kv] using hp)) (by simpa [kv, ht] using hv)
            simp only [kv] at this
            rw [show ({ x with id := c.s.lastEffect + 1 } : Effect).podWork = x.podWork from rfl, hi, ht]
            exact this
        · rw [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
          rcases hy with hy | rfl
          · exact h.rs y hy hk
          · exact absurd hk hnr
      exact (KK.of_find h1 hfind).keepOp _ (by kvop) |>.1

theorem kvAt_of_kvl {c c' : Ctx} (hk : kvl c' = kvl c) (k : String) : kvAt c' k = kvAt c k := by
  have h1 : ∀ d : Ctx, kvAt d k = ((kvl d).find? (·.key == k)) := fun d => by
    simp only [kvAt, kvl, State.issue?, List.find?_map]; rfl
  rw [h1, h1, hk]

theorem kvl_emitPhase (c : Ctx) (k : String) : kvl (c.emitPhase k) = kvl c := by
  rw [Ctx.emitPhase_eq]
  split
  · rfl
  · split
    · rfl
    · exact kvl_modIssue _ _ _ (fun _ => rfl) (fun _ => rfl)

theorem KK.emitPhase {c : Ctx} {k k' : String} {w : KV} (h : KK s e c k w) : KK s e (c.emitPhase k') k w :=
  ⟨h.1.emitPhase k', (kvAt_of_kvl (kvl_emitPhase c k') k).trans h.2⟩

/-! ## Returns -/

theorem KC.emitRet {c : Ctx} {x : Effect} (h : KC s e c) (hx : x.kind = EffectReturnSlot)
    (hr : x.returnSlot.admission ≠ 0 ∨ lateRet e x)
    (hnr : lateRet e x ∨ ∀ i ∈ c.s.issues, i.key = x.returnSlot.issue → NRv (kv i) x.returnSlot.admission) :
    KC s e (c.emit_ x) := by
  refine ⟨h.nd, h.ok, fun y hy hk hv => ?_, fun y hy hk => ?_⟩
  · rw [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
    rcases hy with hy | rfl
    · exact h.ro y hy hk hv
    · exact absurd (hx.symm.trans hk) (by simp)
  · rw [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
    rcases hy with hy | rfl
    · exact h.rs y hy hk
    · rcases hnr with hl | hall
      · exact .inl hl
      · rcases hr with hr | hl
        · exact .inr ⟨hr, hall⟩
        · exact .inl hl

theorem KK.emitRet {c : Ctx} {k : String} {w : KV} {x : Effect} (h : KK s e c k w) (hx : x.kind = EffectReturnSlot)
    (hr : x.returnSlot.admission ≠ 0 ∨ lateRet e x)
    (hnr : lateRet e x ∨ ∀ i ∈ c.s.issues, i.key = x.returnSlot.issue → NRv (kv i) x.returnSlot.admission) :
    KK s e (c.emit_ x) k w :=
  ⟨h.1.emitRet hx hr hnr, h.2⟩

theorem modOp_empty_kind {c : Ctx} {k : String} : ∀ i ∈ (c.modOp k fun _ => {}).s.issues, i.key = k →
    i.op.kind = OpNone := by
  intro i hi hk
  rw [Ctx.modOp, Ctx.modIssue_issues, List.mem_map] at hi
  obtain ⟨j, -, rfl⟩ := hi
  by_cases hj : j.key = k
  · simp [hj]
  · simp [hj] at hk

theorem KK.endOp {c : Ctx} {k : String} {w : KV} (h : KK s e c k w) :
    KK s e (c.modOp k fun _ => {}) k { w with kind := OpNone, phase := PhaseNone, tvol := "", oadm := 0 } :=
  h.modOp _ (fun j hj => by rw [← hj]; rfl) ⟨fun hp => by rcases hp with hp | hp <;> simp at hp,
    fun hp => by simp at hp⟩ (.inr fun _ _ _ => .inl rfl)

/-- An operation ended, and its allocation given back. -/
theorem KK.endRet {c : Ctx} {k : String} {w : KV} {x : Effect} (h : KK s e c k w) (hx : x.kind = EffectReturnSlot)
    (hxk : x.returnSlot.issue = k) (hr : x.returnSlot.admission ≠ 0) :
    KC s e ((c.emit_ x).modOp k fun _ => {}) := by
  have h1 := h.endOp
  show KC s e ((c.modOp k fun _ => {}).emit_ x)
  exact h1.1.emitRet hx (.inl hr) (.inr fun i hi hik => .inl (modOp_empty_kind i hi (hik.trans hxk)))

/-! ## Ending and moving an operation -/

theorem KK.endParkEarly {c : Ctx} {k : String} {w : KV} (h : KK s e c k w) : KC s e (c.endParkEarly k) := by
  have hok := h.ok
  unfold Ctx.endParkEarly
  split
  · exact h.1
  · rename_i is hfind
    have hw : kv is = w := by
      have := h.2; unfold kvAt at this; rw [hfind] at this; exact Option.some.inj this
    split
    · exact ((h.modOp _ (fun j hj => by rw [← hj]; rfl) (w' := { w with phase := PhaseThawing })
        ⟨fun hp => by rcases hp with hp | hp <;> simp at hp, hok.pa⟩
        (.inr fun _ _ hn => hn)).1.emitPhase k)
    · dsimp only
      split
      · rename_i hc
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hc
        exact h.endRet rfl (State.issue?_mem hfind).2 hc.1
      · exact h.endOp.1

theorem kvl_failedTry (c : Ctx) (k : String) : kvl (c.failedTry k) = kvl c :=
  kvl_modIssue _ _ _ (fun _ => rfl) (fun _ => rfl)

theorem KK.failedTry {c : Ctx} {k k' : String} {w : KV} (h : KK s e c k w) : KK s e (c.failedTry k') k w := by
  unfold Ctx.failedTry; exact h.keepOp _ (by kvop)

theorem KK.tellSave {c : Ctx} {k k' : String} {w : KV} (h : KK s e c k w) (why : String) :
    KK s e (c.tellSave k' why) k w := by
  unfold Ctx.tellSave
  split
  · exact h
  · split
    · exact h
    · exact (h.keepOp _ (by kvop)).emit _ (by simp) (by simp)

theorem KK.tellUnsaved {c : Ctx} {k k' : String} {w : KV} (h : KK s e c k w) (why : String) :
    KK s e (c.tellUnsaved k' why) k w := by
  unfold Ctx.tellUnsaved
  split
  · exact h
  · split
    · exact h
    · exact (h.keepOp _ (by kvop)).emit _ (by simp) (by simp)

theorem rq_setPod' (c : Ctx) (k p u v : String) : rq (c.setPod k p u v) = rq c := Ctx.rq_setPod c k p u v

/-- A pod or volume set while no allocation has been given back in the step. -/
theorem KK.setPod {c : Ctx} {k : String} {w : KV} (h : KK s e c k w) (h0 : rq c = []) (p u v : String) :
    ∃ w', KK s e (c.setPod k p u v) k w' ∧ w'.kind = w.kind ∧ w'.phase = w.phase ∧ w'.tvol = w.tvol ∧
      w'.oadm = w.oadm ∧ w'.key = w.key := by
  have hok := h.ok
  have hk := h.key
  unfold Ctx.setPod
  split
  · exact ⟨w, h, rfl, rfl, rfl, rfl, rfl⟩
  · rename_i is hfind
    have hw : kv is = w := by
      have := h.2; unfold kvAt at this; rw [hfind] at this; exact Option.some.inj this
    dsimp only
    have h1 := h.modIssue (fun i => { i with
      pod := p, podUID := u, volume := v, drift := if is.podUID != u then [] else i.drift }) (fun _ => rfl)
      (w' := { w with volume := v }) (fun j hj => by rw [← hj]; rfl) ⟨hok.rc, hok.pa⟩ (.inl h0)
    split
    · exact ⟨_, h1, rfl, rfl, rfl, rfl, rfl⟩
    · exact ⟨_, h1.of_eq (c := c.modIssue k _) (c' := (c.modIssue k _).setS _) rfl rfl rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem KK.movedTo {c : Ctx} {k : String} {w : KV} (h : KK s e c k w) (h0 : rq c = []) (t : Target) :
    ∃ w', KK s e (c.movedTo k t) k w' ∧ w'.kind = w.kind ∧ w'.phase = w.phase ∧ w'.tvol = w.tvol ∧
      w'.oadm = w.oadm ∧ w'.key = w.key := by
  obtain ⟨w', h1, h2⟩ := h.setPod h0 t.pod t.podUID t.volume
  exact ⟨w', h1.keepOp _ (by kvop), h2⟩

theorem KC.rq_nil_of {c c' : Ctx} (h : rq c = []) (he : rq c' = rq c) : rq c' = [] := he.trans h

/-- `recapture` from a phase before releasing, or from releasing past a good save. -/
theorem KK.recapture {c : Ctx} {k : String} {w : KV} (h : KK s e c k w) (h0 : rq c = [])
    (hS : (s.issue? k).map kv = some w) (hk : w.kind ≠ OpNone) (t : Target) : KC s e (c.recapture k t) := by
  have hok := h.ok
  have hkey := h.key
  unfold Ctx.recapture
  dsimp only
  obtain ⟨is, hfind⟩ : ∃ is, c.s.issue? k = some is := by
    have := h.2; unfold kvAt at this
    cases hc : c.s.issue? k with
    | none => rw [hc] at this; cases this
    | some is => exact ⟨is, rfl⟩
  have hw : kv is = w := by
    have := h.2; unfold kvAt at this; rw [hfind] at this; exact Option.some.inj this
  rw [hfind]
  simp only [Option.map_some, Option.getD_some]
  obtain ⟨w', h1, hk', hp', ht', ha', hkey'⟩ := h.movedTo h0 t
  have h0' : rq (c.movedTo k t) = [] := (Ctx.rq_movedTo c k t).trans h0
  have hpa : w'.kind = OpPark → w'.oadm = sAdm s w'.key ∨ ibk e w'.key := fun hp => by
    rw [hk'] at hp; rw [ha', hkey']; exact hok.pa hp
  have hD : KOK s e { w' with phase := PhaseDraining } :=
    ⟨fun hp => by rcases hp with hp | hp <;> simp at hp, hpa⟩
  split
  · exact (h1.modOp _ (fun j hj => by rw [← hj]; rfl) hD (.inl h0')).1
  · split
    · exact ((h1.failedTry.tellSave _).modOp _ (fun j hj => by rw [← hj]; rfl) hD
        (.inl ((Ctx.rq_tellSave _ _ _).trans ((Ctx.rq_failedTry _ _).trans h0')))).1
    · rename_i htp hcov
      have hR : KOK s e { w' with tvol := t.volume, phase := PhaseReleasing } := by
        refine ⟨fun _ hv => ?_, hpa⟩
        have hv' : t.volume ≠ "" := hv
        have hcv : (!beforeStopping is.op.phase && t.volume == is.op.target.volume) = true := by
          cases hb : (!beforeStopping is.op.phase && t.volume == is.op.target.volume)
          · exfalso; apply hcov; simp [hb, hv']
          · rfl
        simp only [Bool.and_eq_true, Bool.not_eq_true', beq_iff_eq] at hcv
        left
        show (s.issue? w'.key).any (savedVolume · t.volume) = true
        rw [hkey', hkey]
        obtain ⟨j0, hj0, hkj⟩ := Option.map_eq_some_iff.1 hS
        rw [hj0]
        simp only [Option.any_some, savedVolume, Bool.and_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true',
          beq_iff_eq]
        have hkk : j0.op.kind = is.op.kind := by
          have := congrArg KV.kind (hkj.trans hw.symm); simpa [kv] using this
        have hpp : j0.op.phase = is.op.phase := by
          have := congrArg KV.phase (hkj.trans hw.symm); simpa [kv] using this
        have htt : j0.op.target.volume = is.op.target.volume := by
          have := congrArg KV.tvol (hkj.trans hw.symm); simpa [kv] using this
        refine ⟨⟨fun h0 => hk ?_, by rw [hpp]; exact hcv.1⟩, by rw [htt, hcv.2]⟩
        rw [← hkj]; simpa [kv] using h0
      have h2 := (h1.modOp (fun o => { o with target := t, phase := PhaseReleasing }) (fun j hj => by rw [← hj]; rfl)
        hR (.inl h0')).emitPhase (k' := k)
      split
      · exact (h2.tellUnsaved _).1
      · exact h2.1

/-! ## Moves within a phase set -/

theorem KOK.phase {w : KV} (h : KOK s e w) (p : OpPhase) (hp : p ≠ PhaseStopping ∧ p ≠ PhaseReleasing) :
    KOK s e { w with phase := p } :=
  ⟨fun h0 => by
    exfalso
    rcases h0 with h0 | h0
    · exact hp.1 h0
    · exact hp.2 h0, h.pa⟩

theorem KK.kv_of_mem {c : Ctx} {k : String} {w : KV} (h : KK s e c k w) {i : Issue} (hi : i ∈ c.s.issues)
    (hk : i.key = k) : kv i = w := by
  obtain ⟨hc, hv⟩ := h
  obtain ⟨j, hj, rfl⟩ := Option.map_eq_some_iff.1 hv
  rw [State.issue?_unique hc.nd hj hi hk]

theorem KK.modOpKC {c : Ctx} {k : String} {w : KV} (h : KK s e c k w) (h0 : rq c = []) (f : Op → Op)
    (hg : ∀ j : Issue, kv j = w → KOK s e (kv { j with op := f j.op })) : KC s e (c.modOp k f) := by
  obtain ⟨⟨hnd, hall, hro, hrs⟩, hv⟩ := h
  obtain ⟨j0, hj0, hqj0⟩ := Option.map_eq_some_iff.1 hv
  have huniq : ∀ j ∈ c.s.issues, j.key = k → j = j0 := fun j hj hk => State.issue?_unique hnd hj0 hj hk
  have hr := rel2_modIssue (R := fun i i' => i'.key = i.key ∧ (KOK s e (kv i) → KOK s e (kv i')))
    (fun i => ⟨rfl, id⟩) c k (fun i => { i with op := f i.op }) fun i hi hk =>
      ⟨rfl, fun _ => by rw [huniq i hi hk]; exact hg j0 hqj0⟩
  refine ⟨?_, fun i' hi' => ?_, hro, fun x hx hk' => ?_⟩
  · rw [show (c.modOp k f).s.issues.map (·.key) = c.s.issues.map (·.key) from
      Rel2.map_eq (fun _ _ h => h.1) hr]
    exact hnd
  · obtain ⟨i, hi, hR⟩ := hr.mem_right hi'
    exact hR.2 (hall i hi)
  · have : x ∈ rq c := (mem_filter_ret hk').2 hx
    rw [h0] at this; simp at this

theorem opOf_ctx {c : Ctx} {eff : Core.EffectID} {ph : OpPhase} {is : Issue} (h : KC s e c)
    (hs : c.s.issues = s.issues) (hop : c.s.opOf eff ph = some is) :
    KK s e c is.key (kv is) ∧ (s.issue? is.key).map kv = some (kv is) ∧ s.issue? is.key = some is ∧
      is.op.phase = ph ∧ is.op.effect = eff ∧ is ∈ s.issues := by
  have hmem := List.mem_of_find?_eq_some hop
  have hc := List.find?_some hop
  simp only [Bool.and_eq_true, beq_iff_eq] at hc
  have hfind : c.s.issue? is.key = some is := State.issue?_of_mem h.nd hmem
  have hsi : s.issue? is.key = some is := by rw [← State.issue?_congr hs]; exact hfind
  exact ⟨KK.of_find h hfind, by rw [hsi]; rfl, hsi, hc.2, hc.1, hs ▸ hmem⟩

theorem kind_ne_none {is : Issue} (hinv : Inv s) (hm : is ∈ s.issues) (hp : is.op.phase ≠ PhaseNone) :
    (kv is).kind ≠ OpNone := by
  rcases (hinv.2 is hm).kind_of_phase hp with h | h <;> simp [kv, h]

theorem sAdm_of {k : String} {is : Issue} (h : s.issue? k = some is) : sAdm s k = is.op.admission := by
  simp [sAdm, h]

/-! ## The handlers of the operations' results -/

section handlers
variable {c : Ctx} (h : KC s e c) (hs : c.s.issues = s.issues) (h0 : rq c = []) (hinv : Inv s)
include h hs h0 hinv

theorem KC.frozen (ev : Frozen) : KC s e (c.frozen ev) := by
  unfold Ctx.frozen
  split
  · exact h
  · rename_i is hop
    obtain ⟨hk0, hS, -, hph, -, hm⟩ := opOf_ctx h hs hop
    have hk := kind_ne_none hinv hm (by rw [hph]; decide)
    have hok := hk0.ok
    dsimp only
    have h1 := hk0.keepOp (k' := is.key) (fun o => { o with effect := 0 }) (by kvop)
    have h01 : rq (c.modOp is.key fun o => { o with effect := 0 }) = [] := h0
    split
    · split
      · obtain ⟨w', h2, -⟩ := h1.movedTo h01 ev.live
        exact h2.endParkEarly
      · exact (h1.keepOp (k' := is.key) (fun o => { o with frozen := o.frozen || ev.ok }) (by kvop)).endParkEarly
    · split
      · exact h1.recapture h01 hS hk _
      · split
        · exact ((h1.modOp _ (fun j hj => by rw [← hj]; rfl) (hok.phase PhaseSaving (by simp))
            (.inr fun _ _ hn => hn)).emitPhase (k' := is.key)).1
        · exact ((h1.keepOp (k' := is.key) (fun o => { o with cause := ev.cause }) (by kvop)).failedTry
            (k' := is.key)).1

theorem KC.thawed (ev : Thawed) : KC s e (c.thawed ev) := by
  unfold Ctx.thawed
  split
  · exact h
  · rename_i is hop
    obtain ⟨hk0, hS, -, hph, -, hm⟩ := opOf_ctx h hs hop
    have hk := kind_ne_none hinv hm (by rw [hph]; decide)
    have hok := hk0.ok
    dsimp only
    have h1 := hk0.keepOp (k' := is.key) (fun o => { o with frozen := false, effect := 0 }) (by kvop)
    have h01 : rq (c.modOp is.key fun o => { o with frozen := false, effect := 0 }) = [] := h0
    split
    · split
      · obtain ⟨w', h2, -⟩ := h1.movedTo h01 ev.live
        exact h2.endParkEarly
      · exact h1.endParkEarly
    · split
      · exact h1.recapture h01 hS hk _
      · exact (h1.modOp _ (fun j hj => by rw [← hj]; rfl) (hok.phase PhaseDraining (by simp))
          (.inr fun _ _ hn => hn)).1

theorem KC.saved (he : e.kind = EventSaved) (ev : Saved) (hev : e.saved = ev) : KC s e (c.saved ev) := by
  unfold Ctx.saved
  split
  · exact h
  · rename_i is hop
    obtain ⟨hk0, hS, hsi, hph, heff, hm⟩ := opOf_ctx h hs hop
    have hk := kind_ne_none hinv hm (by rw [hph]; decide)
    have hok := hk0.ok
    dsimp only
    have h1 := hk0.keepOp (k' := is.key) (fun o => { o with effect := 0 }) (by kvop)
    have h01 : rq (c.modOp is.key fun o => { o with effect := 0 }) = [] := h0
    split
    · split
      · obtain ⟨w', h2, -⟩ := h1.movedTo h01 ev.live
        exact h2.endParkEarly
      · exact h1.endParkEarly
    · rename_i hnb
      split
      · exact h1.recapture h01 hS hk _
      · rename_i hmv
        split
        · rename_i hgood
          have h2 : KC s e ((c.modOp is.key fun o => { o with effect := 0 }).modOp is.key fun o => { o with
              manifest := sortBy copyLt ev.manifest, attempts := 0, cause := "",
              phase := if o.final then PhaseReleasing else PhaseStopping }) := by
            refine h1.modOpKC h01 _ fun j hj => ⟨fun _ _ => ?_, ?_⟩
            · have hjk : j.key = is.key := congrArg KV.key hj
              have hjt : j.op.target.volume = is.op.target.volume := congrArg KV.tvol hj
              right; left
              refine ⟨⟨he, by rw [hev]; exact hgood, by rw [hev]; simpa using hmv, ?_⟩, ?_⟩
              · show (s.issue? j.key).any (·.op.effect == e.saved.effect) = true
                rw [hjk, hsi, hev]; simp [heff]
              · show (s.issue? j.key).any (·.op.target.volume == j.op.target.volume) = true
                rw [hjk, hsi, hjt]; simp
            · intro hp
              have := hok.pa (by rw [← hj]; exact hp)
              rw [← hj] at this; exact this
          split
          · exact h2.emitPhase is.key
          · exact h2
        · have h2 := ((h1.keepOp (k' := is.key) (fun o => { o with cause := ev.cause }) (by kvop)).failedTry
            (k' := is.key)).tellSave (k' := is.key) ev.cause
          have hT := hok.phase PhaseThawing (by simp)
          have hrq : rq ((((c.modOp is.key fun o => { o with effect := 0 }).modOp is.key fun o =>
              { o with cause := ev.cause }).failedTry is.key).tellSave is.key ev.cause) = [] := by
            rw [Ctx.rq_tellSave, Ctx.rq_failedTry]; exact h01
          have h3 : ∀ {D : Ctx}, KK s e D is.key (kv is) → ∀ (b : Bool),
              KC s e (if b = true then (D.modOp is.key fun o => { o with phase := PhaseThawing }).emitPhase is.key
                else D) := by
            intro D hD b
            cases b
            · exact hD.1
            · exact ((hD.modOp _ (fun j hj => by rw [← hj]; rfl) hT (.inr fun _ _ hn => hn)).emitPhase
                (k' := is.key)).1
          have hD : ∀ (b : Bool) (w : String), KK s e (if b = true then
              ((((c.modOp is.key fun o => { o with effect := 0 }).modOp is.key fun o =>
                { o with cause := ev.cause }).failedTry is.key).tellSave is.key ev.cause).tellUnsaved is.key w
              else (((c.modOp is.key fun o => { o with effect := 0 }).modOp is.key fun o =>
                { o with cause := ev.cause }).failedTry is.key).tellSave is.key ev.cause) is.key (kv is) := by
            intro b w
            cases b
            · exact h2
            · exact h2.tellUnsaved w
          exact h3 (hD _ _) _

theorem KC.released (ev : Released) : KC s e (c.released ev) := by
  unfold Ctx.released
  split
  · exact h
  · rename_i is hop
    obtain ⟨hk0, hS, -, hph, -, hm⟩ := opOf_ctx h hs hop
    have hk := kind_ne_none hinv hm (by rw [hph]; decide)
    have hok := hk0.ok
    dsimp only
    have h1 := hk0.keepOp (k' := is.key) (fun o => { o with effect := 0 }) (by kvop)
    have h01 : rq (c.modOp is.key fun o => { o with effect := 0 }) = [] := h0
    split
    · have h2 := h1.modIssue (fun i => { i with
        pod := "", podUID := "", volume := "", drift := [], op := { i.op with frozen := false } })
        (fun _ => rfl) (w' := { kv is with volume := "" }) (fun j hj => by rw [← hj]; rfl) ⟨hok.rc, hok.pa⟩ (.inl h01)
      have hok1 := h2.ok
      split
      · exact ((h2.modOp _ (fun j hj => by rw [← hj]; rfl) (hok1.phase PhaseRestoring (by simp))
          (.inr fun _ _ hn => hn)).emitPhase (k' := is.key)).1
      · try dsimp only
        have h3 : ∀ {D : Ctx}, KK s e D is.key { kv is with volume := "" } →
            KC s e (if (is.op.back && is.admission != 0) = true then (D.modOp is.key fun o => { o with
                back := false,
                phase := if (is.op.back && is.admission != 0) = true then PhaseRestoring else PhaseReleased }).emitPhase
                is.key
              else D.modOp is.key fun o => { o with
                back := false,
                phase := if (is.op.back && is.admission != 0) = true then PhaseRestoring else PhaseReleased }) := by
          intro D hD
          by_cases hres : (is.op.back && is.admission != 0) = true
          · simp only [hres, ↓reduceIte]
            exact ((hD.modOp _ (fun j hj => by rw [← hj]; rfl) (hok1.phase PhaseRestoring (by simp))
              (.inr fun _ _ hn => hn)).emitPhase (k' := is.key)).1
          · simp only [hres, Bool.false_eq_true, ↓reduceIte]
            exact (hD.modOp _ (fun j hj => by rw [← hj]; rfl) (hok1.phase PhaseReleased (by simp))
              (.inr fun _ _ hn => hn)).1
        refine h3 ?_
        split
        · rename_i hc
          simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hc
          exact h2.emitRet rfl (.inl hc.2) (.inr fun i hi hik => .inr (.inr (by
            have := h2.kv_of_mem hi hik; have := congrArg KV.volume this; simpa [kv] using this)))
        · exact h2
    · split
      · split
        · obtain ⟨w', h2, -⟩ := h1.movedTo h01 ev.live
          exact h2.endParkEarly
        · exact h1.endParkEarly
      · split
        · exact h1.recapture h01 hS hk _
        · split
          · exact ((h1.modOp _ (fun j hj => by rw [← hj]; rfl) (hok.phase PhaseSaving (by simp))
              (.inr fun _ _ hn => hn)).emitPhase (k' := is.key)).1
          · exact (h1.failedTry (k' := is.key)).1

theorem KC.restored (ev : Restored) : KC s e (c.restored ev) := by
  unfold Ctx.restored
  split
  · exact h
  · rename_i is hop
    obtain ⟨hk0, -, -, -, -, -⟩ := opOf_ctx h hs hop
    dsimp only
    have h1 := hk0.keepOp (k' := is.key) (fun o => { o with effect := 0 }) (by kvop)
    have h01 : rq (c.modOp is.key fun o => { o with effect := 0 }) = [] := h0
    split
    · exact (h1.failedTry (k' := is.key)).1
    · obtain ⟨w', h2, -⟩ := h1.setPod h01 ev.pod ev.podUID ev.volume
      have h3 := h2.keep (k' := is.key) (fun is => { is with drift := [] }) (fun _ => rfl) (fun _ => rfl)
      exact ((h3.modOp _ (fun j hj => by rw [← hj]; rfl) (h3.ok.phase PhaseDropping (by simp))
        (.inr fun _ _ hn => hn)).emitPhase (k' := is.key)).1

theorem KC.dropped (eff : Core.EffectID) : KC s e (c.dropped eff) := by
  unfold Ctx.dropped
  split
  · exact h
  · rename_i is hop
    obtain ⟨hk0, -, hsi, -, -, -⟩ := opOf_ctx h hs hop
    have hkey := hk0.key
    dsimp only
    split
    · refine (hk0.modIssue (fun i => { i with
        op := {
          kind := OpPark, phase := PhaseDraining, epoch := i.epoch, admission := is.op.admission,
          drainBy := c.s.now + c.l.drainBound } }) (fun _ => rfl)
        (w' := { kv is with kind := OpPark, phase := PhaseDraining, tvol := "", oadm := is.op.admission })
        (fun j hj => by rw [← hj]; rfl) ⟨fun hp => by rcases hp with hp | hp <;> simp at hp,
          fun _ => .inl (sAdm_of hsi).symm⟩ (.inl h0)).1
    · have h2 : KK s e (c.modOp is.key fun _ => {}) is.key _ := hk0.endOp
      split
      · rename_i hc
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at hc
        exact h2.1.emitRet rfl (.inl hc.1.2) (.inr fun i hi hik => .inl (modOp_empty_kind i hi hik))
      · exact h2.1

theorem KC.releaseKept (he : e.kind = EventReleaseKept) (ev : ReleaseKept) (hev : e.releaseKept = ev) :
    KC s e (c.releaseKept ev) := by
  unfold Ctx.releaseKept
  split
  · exact h
  · rename_i is hfind
    split
    · exact h
    · have hk0 := KK.of_find h hfind
      have hok := hk0.ok
      have hk1 : is.key = ev.issue := (State.issue?_mem hfind).2
      dsimp only
      rw [hk1]
      have h2 := hk0.modOp (fun o => { o with target := { volume := is.volume }, phase := PhaseReleasing })
        (w' := { kv is with tvol := is.volume, phase := PhaseReleasing }) (fun j hj => by rw [← hj]; rfl)
        ⟨fun _ _ => .inr (.inr ⟨he, by rw [hev]; exact hk1.symm⟩), hok.pa⟩ (.inl h0)
      exact ((h2.emitPhase (k' := ev.issue)).tellUnsaved _).1

theorem KC.admitted (he : e.kind = EventAdmitted) (ev : Admitted) (hev : e.admitted = ev) :
    KC s e (c.admitted ev) := by
  have hlate : lateRet e ({ kind := EffectReturnSlot, returnSlot := ev } : Effect) := ⟨he, hev.symm⟩
  unfold Ctx.admitted
  split
  · exact h.emitRet rfl (.inr hlate) (.inl hlate)
  · rename_i is hfind
    split
    · exact h.emitRet rfl (.inr hlate) (.inl hlate)
    · have hk0 := KK.of_find h hfind
      have hk1 : is.key = ev.issue := (State.issue?_mem hfind).2
      try dsimp only
      rw [hk1]
      have h1 := hk0.keep (k' := ev.issue) (fun is => { is with admission := ev.admission }) (fun _ => rfl)
        (fun _ => rfl)
      have hok := h1.ok
      split
      · exact h1.1
      · split
        · exact ((h1.modOp _ (fun j hj => by rw [← hj]; rfl) (hok.phase PhaseRestoring (by simp))
            (.inr fun _ _ hn => hn)).emitPhase (k' := ev.issue)).1
        · split
          · exact h1.endParkEarly
          · split
            · simp only [Ctx.cancel_eq]
              split
              · split
                · exact (h1.keepOp (k' := ev.issue) (fun o => { o with effect := 0 }) (by kvop)).endParkEarly
                · exact (h1.keepOp (k' := ev.issue) (fun o => { o with back := true }) (by kvop)).1
              · have h2 := h1.of_rf (Ctx.rf_cancelC _ is.op.effect) (Ctx.rq_cancelC _ _)
                split
                · exact (h2.keepOp (k' := ev.issue) (fun o => { o with effect := 0 }) (by kvop)).endParkEarly
                · exact (h2.keepOp (k' := ev.issue) (fun o => { o with back := true }) (by kvop)).1
            · split
              · exact (h1.keepOp (k' := ev.issue) (fun o => { o with back := true }) (by kvop)).1
              · exact h1.1

end handlers

theorem KC.issueOrNew {c : Ctx} (h : KC s e c) (k : String) : KC s e (c.issueOrNew k) := by
  unfold Ctx.issueOrNew
  split
  · exact h
  · rename_i hany
    have hput : putBy (·.key) ({ key := k } : Issue) c.s.issues =
        insertBy (fun a b => decide (a.key < b.key)) { key := k } c.s.issues := by
      unfold putBy; simp only [hany, Bool.false_eq_true, ↓reduceIte]
    have hnot : k ∉ c.s.issues.map (·.key) := by
      intro hk; apply hany; obtain ⟨i, hi, rfl⟩ := List.mem_map.1 hk; exact List.any_eq_true.2 ⟨i, hi, by simp⟩
    refine ⟨?_, ?_, h.ro, fun x hx hk' => ?_⟩
    · simp only [Ctx.setS_s]; rw [hput]; exact nodup_insertBy hnot h.nd
    · intro i hi
      simp only [Ctx.setS_s] at hi; rw [hput, mem_insertBy] at hi
      rcases hi with rfl | hi
      · exact ⟨fun hp => by rcases hp with hp | hp <;> simp [kv] at hp, fun hp => by simp [kv] at hp⟩
      · exact h.ok i hi
    · rcases h.rs x hx hk' with hl | ⟨hne, hall⟩
      · exact .inl hl
      · refine .inr ⟨hne, fun i hi hik => ?_⟩
        simp only [Ctx.setS_s] at hi; rw [hput, mem_insertBy] at hi
        rcases hi with rfl | hi
        · exact .inl rfl
        · exact hall i hi hik

theorem KC.setPod {c : Ctx} (h : KC s e c) (h0 : rq c = []) (k p u v : String) : KC s e (c.setPod k p u v) := by
  cases hf : c.s.issue? k with
  | none => unfold Ctx.setPod; rw [hf]; exact h
  | some is =>
    obtain ⟨w', h2, -⟩ := (KK.of_find h hf).setPod h0 p u v
    exact h2.1

theorem KC.keepIssue {c : Ctx} (h : KC s e c) (k : String) (g : Issue → Issue) (hgk : ∀ j, (g j).key = j.key)
    (hg : ∀ j, kv (g j) = kv j) : KC s e (c.modIssue k g) :=
  h.of_eq (kvl_modIssue c k g hgk hg) rfl rfl

theorem KC.issueFactsSet {c : Ctx} (h : KC s e c) (h0 : rq c = []) (he : e.kind = EventIssueFacts)
    (ev : IssueFacts) (hev : e.issueFacts = ev) : KC s e (c.issueFactsSet ev) := by
  unfold Ctx.issueFactsSet
  dsimp only
  have h1 : KC s e ((c.issueOrNew ev.issue).modIssue ev.issue fun is => { is with
      rank := ev.rank, owners := ev.owners, pod := ev.pod }) :=
    (h.issueOrNew ev.issue).keepIssue _ _ (fun _ => by rfl) (fun _ => by rfl)
  have h01 : rq ((c.issueOrNew ev.issue).modIssue ev.issue fun is => { is with
      rank := ev.rank, owners := ev.owners, pod := ev.pod }) = [] := by
    rw [rq_modIssue, Ctx.rq_issueOrNew]; exact h0
  generalize ((c.issueOrNew ev.issue).modIssue ev.issue fun is => { is with
    rank := ev.rank, owners := ev.owners, pod := ev.pod }) = c1 at h1 h01 ⊢
  split
  · exact h1
  · rename_i is hfind
    have hk0 := KK.of_find h1 hfind
    have hok := hk0.ok
    have hk1 : is.key = ev.issue := (State.issue?_mem hfind).2
    have hfinal : ∀ {D : Ctx}, KC s e D → KC s e (D.modIssue ev.issue fun i => { i with status := ev.status }) :=
      fun hD => hD.keepIssue _ _ (fun _ => by rfl) (fun _ => by rfl)
    try dsimp only
    split
    · rename_i hent
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at hent
      obtain ⟨hnb, heb⟩ := hent
      have hib : ibk e (kv is).key := ⟨he, by rw [hev]; exact hk1.symm, by rw [hev]; exact heb⟩
      have hin : ∀ {D : Ctx}, (∃ w, KK s e D ev.issue w) →
          KC s e ((D.modIssue ev.issue fun i => { i with epoch := is.epoch + 1, admission := 0 }).modIssue ev.issue
            fun i => { i with status := ev.status }) := by
        rintro D ⟨w, hD⟩
        exact hfinal (hD.1.keepIssue _ _ (fun _ => by rfl) (fun _ => by rfl))
      apply hin
      split
      · exact ⟨_, hk0.modIssue _ (fun _ => by rfl)
          (w' := { kv is with kind := OpPark, phase := PhaseDraining, tvol := "", oadm := is.admission })
          (fun j hj => by rw [← hj]; rfl) ⟨fun hp => by rcases hp with hp | hp <;> simp at hp, fun _ => .inr hib⟩
          (.inl h01)⟩
      · split
        · rename_i hc
          have hph : is.op.phase = PhaseRestoring ∨ is.op.phase = PhaseDropping := by simpa using hc
          exact ⟨_, hk0.modOp _ (w' := { kv is with oadm := is.admission }) (fun j hj => by rw [← hj]; rfl)
            ⟨fun hp => by
              rcases hp with hp | hp <;> rcases hph with h2 | h2 <;> simp [kv, h2] at hp,
              fun _ => .inr hib⟩ (.inl h01)⟩
        · split
          · exact ⟨_, hk0.modOp _ (w' := { kv is with kind := OpPark, oadm := is.admission })
              (fun j hj => by rw [← hj]; rfl) ⟨hok.rc, fun _ => .inr hib⟩ (.inl h01)⟩
          · split
            · have h2 := hk0.modOp (fun o => { o with admission := is.admission, back := false })
                (w' := { kv is with oadm := is.admission }) (fun j hj => by rw [← hj]; rfl)
                ⟨hok.rc, fun _ => .inr hib⟩ (.inl h01)
              split
              · rename_i hc
                simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hc
                refine ⟨{ kv is with oadm := is.admission }, ?_⟩
                show KK s e ((c1.modOp ev.issue fun o => { o with admission := is.admission, back := false }).emit_
                  { kind := EffectReturnSlot, returnSlot := { issue := is.key, admission := is.op.admission } })
                  ev.issue { kv is with oadm := is.admission }
                exact h2.emitRet rfl (.inl hc.1) (.inr fun i hi hik => .inr (.inl (by
                  have := congrArg KV.oadm (h2.kv_of_mem hi (hik.trans hk1))
                  show (kv i).oadm ≠ is.op.admission
                  rw [this]; exact fun h3 => hc.2 h3.symm)))
              · exact ⟨_, h2⟩
            · exact ⟨_, hk0⟩
    · split
      · exact hfinal (h1.keepIssue _ _ (fun _ => by rfl) (fun _ => by rfl))
      · exact hfinal h1

theorem KC.issueFacts {c : Ctx} (h : KC s e c) (h0 : rq c = []) (he : e.kind = EventIssueFacts)
    (ev : IssueFacts) (hev : e.issueFacts = ev) : KC s e (c.issueFacts ev) := by
  unfold Ctx.issueFacts
  have h1 := h.issueFactsSet h0 he ev hev
  try dsimp only
  split
  · exact h1.of_rf (Ctx.rf_mootWaits _ _ _) (Ctx.rq_mootWaits _ _ _)
  · split
    · exact h1.of_rf (Ctx.rf_reopenWaits _ _) (Ctx.rq_reopenWaits _ _)
    · split
      · exact h1.of_rf (Ctx.rf_endWaitsAtClose _ _) (Ctx.rq_endWaitsAtClose _ _)
      · exact h1

/-! ## An event's handler -/

theorem KC.dite {c₁ c₂ : Ctx} {p : Prop} [Decidable p] (h₁ : p → KC s e c₁) (h₂ : ¬p → KC s e c₂) :
    KC s e (if p then c₁ else c₂) := by
  split
  · exact h₁ ‹_›
  · exact h₂ ‹_›

theorem KC.result {c : Ctx} (h : KC s e c) (hs : c.s.issues = s.issues) (h0 : rq c = []) (hinv : Inv s) :
    KC s e (c.result e) := by
  unfold Ctx.result
  dsimp only
  simp only [Ctx.takePending_eq]
  generalize (if e.kind == EventSpawned then e.spawned.effect else _) = id
  have h1 := h.of_rf (Ctx.rf_takePendingC c id) (Ctx.rq_takePendingC c id)
  have hs1 : (c.takePendingC id).s.issues = s.issues := (rf_issues (Ctx.rf_takePendingC c id)).trans hs
  have h01 : rq (c.takePendingC id) = [] := (Ctx.rq_takePendingC c id).trans h0
  refine KC.dite (fun _ => h1) fun _ => ?_
  refine KC.dite (fun _ => h1.of_rf (Ctx.rf_spawned _ _) (Ctx.rq_spawned _ _)) fun _ => ?_
  refine KC.dite (fun _ => h1.of_rf (Ctx.rf_startRefused _ _) (Ctx.rq_startRefused _ _)) fun _ => ?_
  refine KC.dite (fun _ => h1.of_rf (Ctx.rf_stopped _ _) (Ctx.rq_stopped _ _)) fun _ => ?_
  refine KC.dite (fun _ => h1.frozen hs1 h01 hinv _) fun _ => ?_
  refine KC.dite (fun _ => h1.thawed hs1 h01 hinv _) fun _ => ?_
  refine KC.dite (fun hk => h1.saved hs1 h01 hinv (by simpa using hk) _ rfl) fun _ => ?_
  refine KC.dite (fun _ => h1.released hs1 h01 hinv _) fun _ => ?_
  refine KC.dite (fun _ => h1.restored hs1 h01 hinv _) fun _ => ?_
  refine KC.dite (fun _ => h1.dropped hs1 h01 hinv _) fun _ => ?_
  exact h1

theorem KC.apply {c : Ctx} (h : KC s e c) (hs : c.s.issues = s.issues) (h0 : rq c = []) (hinv : Inv s) :
    KC s e (c.apply e) := by
  unfold Ctx.apply
  dsimp only
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_desired _ _) (Ctx.rq_desired _ _)) fun _ => ?_
  refine KC.dite (fun hk => h.issueFacts h0 (by simpa using hk) _ rfl) fun _ => ?_
  refine KC.dite (fun hk => h.admitted hs h0 hinv (by simpa using hk) _ rfl) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_pauseSet _ _) (Ctx.rq_pauseSet _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.keepIssue _ _ (fun _ => by rfl) (fun _ => by rfl)) fun _ => ?_
  refine KC.dite (fun _ => h.keepIssue _ _ (fun i => by (try dsimp only); split <;> rfl)
    (fun i => by (try dsimp only); split <;> rfl)) fun _ => ?_
  refine KC.dite (fun _ => (h.issueOrNew _).setPod (by rw [Ctx.rq_issueOrNew]; exact h0) _ _ _ _) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_need _ _ _) (Ctx.rq_need _ _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_need _ _ _) (Ctx.rq_need _ _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_retry _ _) (Ctx.rq_retry _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_waitDeclared _ _) (Ctx.rq_waitDeclared _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_waitEnded _ _) (Ctx.rq_waitEnded _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_workPoint _ _) (Ctx.rq_workPoint _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_forget _ _) (Ctx.rq_forget _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_stopAsked _ _) (Ctx.rq_stopAsked _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_ended _ _) (Ctx.rq_ended _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (rf_foldl _ (fun c b => Ctx.rf_ended c b) _ _)
    (rq_foldl _ (fun c b => Ctx.rq_ended c b) _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_inventory _ _) (Ctx.rq_inventory _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_stale _ _) (Ctx.rq_stale _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_registered _ _) (Ctx.rq_registered _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_registerRefused _ _) (Ctx.rq_registerRefused _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_ready _ _) (Ctx.rq_ready _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_begin _ _) (Ctx.rq_begin _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.result hs h0 hinv) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_replace _ _) (Ctx.rq_replace _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_fail _ _) (Ctx.rq_fail _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_progress _ _) (Ctx.rq_progress _ _)) fun _ => ?_
  refine KC.dite (fun _ => h.of_rf (Ctx.rf_work _ _ _) (Ctx.rq_work _ _ _)) fun _ => ?_
  refine KC.dite (fun hk => h.releaseKept hs h0 hinv (by simpa using hk) _ rfl) fun _ => ?_
  exact h

/-! ## The settle loop -/

theorem KOK.retarget {w : KV} (h : KOK s e w) (v : String) (p : OpPhase)
    (hp : p ≠ PhaseStopping ∧ p ≠ PhaseReleasing) : KOK s e { w with tvol := v, phase := p } :=
  ⟨fun h0 => by
    exfalso
    rcases h0 with h0 | h0
    · exact hp.1 h0
    · exact hp.2 h0, h.pa⟩

theorem KOK.release {w : KV} (h : KOK s e w) (hst : w.phase = PhaseStopping) :
    KOK s e { w with phase := PhaseReleasing } :=
  ⟨fun _ hv => h.rc (.inl hst) hv, h.pa⟩

theorem KC.opStep {c : Ctx} (h : KC s e c) (k : String) : KC s e (c.opStep k) := by
  unfold Ctx.opStep
  split
  · exact h
  · rename_i is hfind
    have hk0 := KK.of_find h hfind
    have hok := hk0.ok
    dsimp only
    split
    · split
      · exact ((hk0.modOp _ (fun j hj => by rw [← hj]; rfl)
          (hok.retarget is.volume
            (if (c.s.agentsOf k fun x => live x.proc) = true then PhaseFreezing else PhaseSaving)
            (by split <;> simp)) (.inr fun _ _ hn => hn)).emitPhase (k' := k)).1
      · exact h
    · split
      · split
        · exact h.emitPhase k
        · exact h
      · split
        · rename_i hst
          have hph : (kv is).phase = PhaseStopping := by simpa [kv] using hst
          generalize (if is.op.kind == OpPark then "backlog" else "pod replacement") = why
          split
          · split
            · exact hk0.endParkEarly
            · exact h
          · have hrf : ∀ (xs : List String) (d : Ctx), rf (xs.foldl (fun c j =>
                match c.s.agent? j with
                | some a => if a.issue == k && live a.proc then c.stop j why else c
                | none => c) d) = rf d := by
              apply rf_foldl
              intro d j
              try dsimp only
              split
              · split
                · exact Ctx.rf_stop ..
                · rfl
              · rfl
            have hrq : ∀ (xs : List String) (d : Ctx), rq (xs.foldl (fun c j =>
                match c.s.agent? j with
                | some a => if a.issue == k && live a.proc then c.stop j why else c
                | none => c) d) = rq d := by
              apply rq_foldl
              intro d j
              try dsimp only
              split
              · split
                · exact Ctx.rq_stop ..
                · rfl
              · rfl
            have hk1 := hk0.of_rf (hrf (c.s.agents.map (·.key)) c) (hrq (c.s.agents.map (·.key)) c)
            split
            · exact ((hk1.modOp _ (fun j hj => by rw [← hj]; rfl) (hok.release hph)
                (.inr fun _ _ hn => hn)).emitPhase (k' := k)).1
            · exact hk1.1
        · split
          · split
            · exact ((hk0.modOp _ (fun j hj => by rw [← hj]; rfl) (hok.phase PhaseRestoring (by simp))
                (.inr fun _ _ hn => hn)).emitPhase (k' := k)).1
            · exact h
          · exact h

theorem KC.openReplacements {c : Ctx} (h : KC s e c) : KC s e c.openReplacements := by
  unfold Ctx.openReplacements
  refine foldl_inv (P := KC s e) (fun d k hd => ?_) _ c h
  try dsimp only
  split
  · exact hd
  · rename_i is hfind
    split
    · exact hd
    · simp only [Ctx.replaceGate_eq]
      have hk1 := (KK.of_find hd hfind).of_rf (Ctx.rf_replaceGateC d) (Ctx.rq_replaceGateC d)
      split
      · exact hk1.1
      · exact (hk1.modIssue _ (fun _ => by rfl)
          (w' := { kv is with kind := OpReplace, phase := PhaseDraining, tvol := "", oadm := 0 })
          (fun j hj => by rw [← hj]; rfl)
          ⟨fun hp => by rcases hp with hp | hp <;> simp at hp, fun hp => by simp at hp⟩
          (.inr fun _ hr _ => .inr (.inl (Ne.symm hr)))).1

theorem KC.reconcile {c : Ctx} (h : KC s e c) : KC s e c.reconcile := by
  unfold Ctx.reconcile
  dsimp only
  refine KC.of_rf (Ctx.rf_wakeDue _) (Ctx.rq_wakeDue _) (KC.of_rf (Ctx.rf_line _) (Ctx.rq_line _) ?_)
  refine KC.of_rf (rf_foldl _ (fun c k => by simp only [Ctx.rf_agentRule, Ctx.rf_markOwed]) _ _)
    (rq_foldl _ (fun c k => by simp only [Ctx.rq_agentRule, Ctx.rq_markOwed]) _ _) ?_
  exact KC.openReplacements (foldl_inv (P := KC s e) (fun d k hd => KC.opStep hd k) _ c h)

theorem KC.settle : ∀ (n : Nat) (c : Ctx), KC s e c → KC s e (Ctx.settle n c)
  | 0, _, h => h
  | n + 1, c, h => by
    unfold Ctx.settle
    dsimp only
    split
    · exact h.reconcile
    · exact KC.settle n _ h.reconcile

/-! ## The step -/

theorem kc_start (l : Limits) (s : State) (e : Event) (hinv : Inv s) :
    KC s e ({ l, s := { s with now := max s.now e.at } } : Ctx) := by
  refine ⟨hinv.1, fun i hi => ⟨fun hp hv => .inl ?_, fun _ => .inl ?_⟩, fun x hx => by simp at hx,
    fun x hx => by simp at hx⟩
  · have hf : s.issue? i.key = some i := State.issue?_of_mem hinv.1 hi
    have hp' : i.op.phase = PhaseStopping ∨ i.op.phase = PhaseReleasing := hp
    have hk : i.op.kind ≠ OpNone := kind_ne_none hinv hi (by rcases hp' with hp' | hp' <;> rw [hp'] <;> decide)
    have hb : beforeStopping i.op.phase = false := by rcases hp' with hp' | hp' <;> rw [hp'] <;> decide
    show (s.issue? i.key).any (savedVolume · i.op.target.volume) = true
    rw [hf]
    simp [savedVolume, hb, hk]
  · exact (sAdm_of (State.issue?_of_mem hinv.1 hi)).symm

theorem kc_stepC (l : Limits) (s : State) (e : Event) (hinv : Inv s) : KC s e (stepC l s e) := by
  have h1 := (kc_start l s e hinv).of_rf (Ctx.rf_expire _) (Ctx.rq_expire _)
  have h2 : KC s e (startC l s e) :=
    h1.apply (rf_issues (Ctx.rf_expire _)) ((Ctx.rq_expire _).trans rfl) hinv
  unfold stepC
  exact ((KC.settle _ _ h2).of_rf (Ctx.rf_tellFacts _) (Ctx.rq_tellFacts _)).of_rf (Ctx.rf_updateAlarm _)
    (Ctx.rq_updateAlarm _)

theorem kept_volume_kept : KeptVolumeKept step := by
  refine ⟨plan_tracked, ?_⟩
  intro l s e hr
  have hc := kc_stepC l s e (inv_of_reach l hr)
  unfold KeptVolumeKeptStep VolumeReleasesCovered KeptSlotsHeld
  rw [step_fst, step_snd]
  refine ⟨fun x hx hk hv => hc.ro x hx hk hv, fun i hi hku => ⟨fun x hx hk hik => ?_, fun hp => (hc.ok i hi).pa hp⟩⟩
  have hku' : i.op.kind ≠ OpNone ∧ i.volume ≠ "" := by
    simp only [keptUncovered, Bool.and_eq_true, bne_iff_ne, ne_eq] at hku
    exact ⟨hku.1.1.1, hku.1.2⟩
  rcases hc.rs x hx hk with hl | ⟨-, hall⟩
  · exact .inr hl
  · rcases hall i hi hik.symm with h1 | h1 | h1
    · exact absurd h1 hku'.1
    · exact .inl (Ne.symm h1)
    · exact absurd h1 hku'.2
end Sessions
