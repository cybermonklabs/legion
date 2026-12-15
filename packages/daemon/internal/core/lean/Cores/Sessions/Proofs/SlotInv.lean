import Cores.Sessions.Proofs.Apply
import Cores.Sessions.Proofs.Settle
import Cores.Sessions.Proofs.Keys

/-!
# The allocations issues in backlog keep, in every reachable state

`QOK (qv i)` is what each issue of a reachable state satisfies. It reads only seven fields of the
issue (`qv`): an issue in backlog holds no admission of its own, and its operation keeps one only
while `backlogSlotJustified` allows it. The other clauses are what the step needs to keep that: an
operation of no kind is empty in these fields, `back` is set only on a park, and each kind has its
phases.
-/

namespace Sessions

structure QV where
  status : Status
  admission : Int64
  kind : OpKind
  phase : OpPhase
  oadm : Int64
  thn : OpKind
  back : Bool

def qv (i : Issue) : QV := ⟨i.status, i.admission, i.op.kind, i.op.phase, i.op.admission, i.op.then, i.op.back⟩

def keptQ (p : OpPhase) : Prop :=
  p = PhaseDraining ∨ p = PhaseFreezing ∨ p = PhaseSaving ∨ p = PhaseThawing ∨ p = PhaseStopping ∨ p = PhaseReleasing

structure QOK (v : QV) : Prop where
  kinds : v.kind = OpNone ∨ v.kind = OpPark ∨ v.kind = OpReplace
  none : v.kind = OpNone → v.oadm = 0 ∧ v.back = false ∧ v.phase = PhaseNone
  back : v.back = true → v.kind = OpPark
  park : v.kind = OpPark → keptQ v.phase ∨ v.phase = PhaseReleased ∨ v.phase = PhaseRestoring ∨ v.phase = PhaseDropping
  repl : v.kind = OpReplace → keptQ v.phase ∨ v.phase = PhaseRestoring ∨ v.phase = PhaseDropping
  bl : v.status = Backlog → v.admission = 0 ∧
    (v.oadm = 0 ∨ v.phase = PhaseReleased ∨ (v.kind = OpPark ∧ keptQ v.phase) ∨ v.thn = OpPark)

theorem keptQ_iff (p : OpPhase) : keptQ p ↔ keptPhases.contains p = true := by
  simp [keptQ, keptPhases]

theorem justified_of {i : Issue} (h : QOK (qv i)) (hs : i.status = Backlog) : backlogSlotJustified i = true := by
  obtain ⟨ha, hj⟩ := h.bl hs
  simp only [qv] at ha hj
  simp only [backlogSlotJustified, Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, ← keptQ_iff]
  exact ⟨ha, by rcases hj with h | h | h | h <;> simp_all⟩

theorem QOK.kind_of_phase {v : QV} (h : QOK v) (hp : v.phase ≠ PhaseNone) : v.kind = OpPark ∨ v.kind = OpReplace := by
  rcases h.kinds with hk | hk | hk
  · exact absurd (h.none hk).2.2 hp
  · exact .inl hk
  · exact .inr hk

/-- A phase move of an operation of a kind, `back` cleared or kept. -/
theorem QOK.move {v : QV} (h : QOK v) (p : OpPhase) (b : Bool) (hk : v.kind = OpPark ∨ v.kind = OpReplace)
    (hb : b = true → v.back = true)
    (hpark : v.kind = OpPark → keptQ p ∨ p = PhaseReleased ∨ p = PhaseRestoring ∨ p = PhaseDropping)
    (hrepl : v.kind = OpReplace → keptQ p ∨ p = PhaseRestoring ∨ p = PhaseDropping)
    (hbl : v.status = Backlog → (v.phase = PhaseReleased → p = PhaseReleased) ∧
      (v.kind = OpPark → keptQ v.phase → keptQ p ∨ p = PhaseReleased)) :
    QOK { v with phase := p, back := b } where
  kinds := .inr hk
  none := fun h0 => by rcases hk with hk | hk <;> rw [hk] at h0 <;> simp at h0
  back := fun h1 => h.back (hb h1)
  park := hpark
  repl := hrepl
  bl := fun hs => by
    obtain ⟨ha, hj⟩ := h.bl hs
    obtain ⟨h1, h2⟩ := hbl hs
    refine ⟨ha, ?_⟩
    rcases hj with hj | hj | ⟨hj1, hj2⟩ | hj
    · exact .inl hj
    · exact .inr (.inl (h1 hj))
    · rcases h2 hj1 hj2 with h3 | h3
      · exact .inr (.inr (.inl ⟨hj1, h3⟩))
      · exact .inr (.inl h3)
    · exact .inr (.inr (.inr hj))

/-- A move between phases a park and a replacement both hold, from one of them. -/
theorem QOK.kept {v : QV} (h : QOK v) (p : OpPhase) (hk : v.kind = OpPark ∨ v.kind = OpReplace)
    (hp : keptQ v.phase) (hp' : keptQ p) : QOK { v with phase := p } :=
  have := h.move p v.back hk id (fun _ => .inl hp') (fun _ => .inl hp') fun _ =>
    ⟨fun h0 => by rw [h0] at hp; simp [keptQ] at hp, fun _ _ => .inl hp'⟩
  this

theorem QOK.empty (v : QV) (ha : v.status = Backlog → v.admission = 0) :
    QOK { v with kind := OpNone, phase := PhaseNone, oadm := 0, thn := "", back := false } where
  kinds := .inl rfl
  none := fun _ => ⟨rfl, rfl, rfl⟩
  back := fun h0 => by simp at h0
  park := fun h0 => by simp at h0
  repl := fun h0 => by simp at h0
  bl := fun hs => ⟨ha hs, .inl rfl⟩

/-! ## The issues of a context -/

def qvl (c : Ctx) : List (String × QV) := c.s.issues.map fun i => (i.key, qv i)

def QC (c : Ctx) : Prop := (c.s.issues.map (·.key)).Nodup ∧ ∀ i ∈ c.s.issues, QOK (qv i)

def qvAt (c : Ctx) (k : String) : Option QV := (c.s.issues.find? (·.key == k)).map qv

theorem qvAt_eq (c : Ctx) (k : String) : qvAt c k = ((qvl c).find? (·.1 == k)).map (·.2) := by
  simp only [qvAt, qvl, List.find?_map, Option.map_map]
  rfl

theorem QC.of_qvl {c c' : Ctx} (he : qvl c' = qvl c) (h : QC c) : QC c' := by
  refine ⟨?_, fun i hi => ?_⟩
  · have := congrArg (List.map Prod.fst) he
    simp only [qvl, List.map_map, Function.comp_def] at this
    rw [show c'.s.issues.map (·.key) = c.s.issues.map (·.key) from this]
    exact h.1
  · have : (i.key, qv i) ∈ qvl c := by rw [← he]; exact List.mem_map_of_mem hi
    obtain ⟨j, hj, he'⟩ := List.mem_map.1 this
    simp only [Prod.mk.injEq] at he'
    rw [← he'.2]; exact h.2 j hj

theorem QC.of_rf {c c' : Ctx} (he : rf c' = rf c) (h : QC c) : QC c' :=
  h.of_qvl (by simp [qvl, rf_issues he])

/-- `QK c k v`: `c` keeps `QOK` and the issue of key `k` reads `v`. -/
def QK (c : Ctx) (k : String) (v : QV) : Prop := QC c ∧ qvAt c k = some v

theorem QK.of_qvl {c c' : Ctx} {k : String} {v : QV} (he : qvl c' = qvl c) (h : QK c k v) : QK c' k v :=
  ⟨h.1.of_qvl he, by rw [qvAt_eq, he, ← qvAt_eq]; exact h.2⟩

theorem QK.of_rf {c c' : Ctx} {k : String} {v : QV} (he : rf c' = rf c) (h : QK c k v) : QK c' k v :=
  h.of_qvl (by simp [qvl, rf_issues he])

theorem QK.ok {c : Ctx} {k : String} {v : QV} (h : QK c k v) : QOK v := by
  obtain ⟨hc, hv⟩ := h
  unfold qvAt at hv
  obtain ⟨j, hj, rfl⟩ := Option.map_eq_some_iff.1 hv
  exact hc.2 j (List.mem_of_find?_eq_some hj)

theorem QK.of_find {c : Ctx} {k : String} {is : Issue} (h : QC c) (hf : c.s.issue? k = some is) : QK c k (qv is) :=
  ⟨h, by unfold qvAt; rw [show c.s.issues.find? (·.key == k) = some is from hf]; rfl⟩

theorem qvAt_of_find {c : Ctx} {k : String} : qvAt c k = (c.s.issue? k).map qv := rfl

/-- A change of the issue of key `k` from what reads `v` to what reads `v'`. -/
theorem QK.modIssue {c : Ctx} {k : String} {v v' : QV} (h : QK c k v) (g : Issue → Issue)
    (hgk : ∀ j, (g j).key = j.key) (hg : ∀ j : Issue, qv j = v → qv (g j) = v') (hq : QOK v') :
    QK (c.modIssue k g) k v' := by
  obtain ⟨⟨hnd, hall⟩, hv⟩ := h
  rw [qvAt_of_find] at hv
  obtain ⟨j0, hj0, hqj0⟩ := Option.map_eq_some_iff.1 hv
  have huniq : ∀ j ∈ c.s.issues, j.key = k → j = j0 := fun j hj hk => State.issue?_unique hnd hj0 hj hk
  have hr := rel2_modIssue (R := fun i i' => i'.key = i.key ∧ (QOK (qv i) → QOK (qv i'))) (fun i => ⟨rfl, id⟩)
    c k g fun i hi hk => ⟨hgk i, fun _ => by rw [huniq i hi hk, hg j0 hqj0]; exact hq⟩
  refine ⟨⟨?_, fun i' hi' => ?_⟩, ?_⟩
  · rw [Rel2.map_eq (f := Issue.key) (fun _ _ h => h.1) hr]; exact hnd
  · obtain ⟨i, hi, hR⟩ := hr.mem_right hi'
    exact hR.2 (hall i hi)
  · rw [qvAt_of_find, Ctx.modIssue_issue? c k g hgk, hj0]
    simp [hg j0 hqj0]

theorem QK.modOp {c : Ctx} {k : String} {v v' : QV} (h : QK c k v) (f : Op → Op)
    (hg : ∀ j : Issue, qv j = v → qv { j with op := f j.op } = v') (hq : QOK v') : QK (c.modOp k f) k v' :=
  h.modIssue _ (fun _ => rfl) hg hq

/-- A change of the issue of key `k` that keeps what `QOK` reads. -/
theorem QK.same {c : Ctx} {k : String} {v : QV} (h : QK c k v) (g : Issue → Issue)
    (hgk : ∀ j, (g j).key = j.key) (hg : ∀ j, qv (g j) = qv j) : QK (c.modIssue k g) k v :=
  h.modIssue g hgk (fun j hj => (hg j).trans hj) h.ok

theorem QK.sameOp {c : Ctx} {k : String} {v : QV} (h : QK c k v) (f : Op → Op)
    (hk : ∀ o, (f o).kind = o.kind) (hp : ∀ o, (f o).phase = o.phase) (ha : ∀ o, (f o).admission = o.admission)
    (ht : ∀ o, (f o).then = o.then) (hb : ∀ o, (f o).back = o.back) : QK (c.modOp k f) k v :=
  h.same _ (fun _ => rfl) fun j => by simp [qv, hk, hp, ha, ht, hb]

/-! ## Functions that keep what `QOK` reads of every issue -/

theorem qvl_modIssue (c : Ctx) (k : String) (g : Issue → Issue) (hgk : ∀ j, (g j).key = j.key)
    (hg : ∀ j, qv (g j) = qv j) : qvl (c.modIssue k g) = qvl c := by
  simp only [qvl, Ctx.modIssue_issues, List.map_map]
  apply List.map_congr_left
  intro j _
  simp only [Function.comp]
  split <;> simp [hgk, hg]

/-- A change of one operation that keeps its kind, phase, admission, `then` and `back`. -/
theorem qvl_modOp (c : Ctx) (k : String) (f : Op → Op) (h : ∀ o, (f o).kind = o.kind ∧ (f o).phase = o.phase ∧
    (f o).admission = o.admission ∧ (f o).then = o.then ∧ (f o).back = o.back) : qvl (c.modOp k f) = qvl c :=
  qvl_modIssue c k _ (fun _ => rfl) fun j => by
    obtain ⟨h1, h2, h3, h4, h5⟩ := h j.op
    simp [qv, h1, h2, h3, h4, h5]

macro "qvop" : tactic => `(tactic| (intro o; exact ⟨rfl, rfl, rfl, rfl, rfl⟩))

@[simp] theorem qvl_emit_ (c : Ctx) (e : Effect) : qvl (c.emit_ e) = qvl c := rfl

theorem qvl_emitPhase (c : Ctx) (k : String) : qvl (c.emitPhase k) = qvl c := by
  rw [Ctx.emitPhase_eq]
  split
  · rfl
  · split
    · rfl
    · exact (qvl_modOp _ _ _ (by qvop)).trans (qvl_emit_ _ _)

theorem qvl_failedTry (c : Ctx) (k : String) : qvl (c.failedTry k) = qvl c :=
  qvl_modOp _ _ _ (by qvop)

theorem qvl_tellSave (c : Ctx) (k w : String) : qvl (c.tellSave k w) = qvl c := by
  unfold Ctx.tellSave
  split
  · rfl
  · split
    · rfl
    · exact (qvl_emit_ _ _).trans (qvl_modOp _ _ _ (by qvop))

theorem qvl_tellUnsaved (c : Ctx) (k w : String) : qvl (c.tellUnsaved k w) = qvl c := by
  unfold Ctx.tellUnsaved
  split
  · rfl
  · split
    · rfl
    · exact (qvl_emit_ _ _).trans (qvl_modOp _ _ _ (by qvop))

theorem qvl_setPod (c : Ctx) (k p u v : String) : qvl (c.setPod k p u v) = qvl c := by
  unfold Ctx.setPod
  split
  · rfl
  · dsimp only
    split
    · exact qvl_modIssue c k _ (fun _ => rfl) (fun _ => rfl)
    · exact qvl_modIssue c k _ (fun _ => rfl) (fun _ => rfl)

theorem qvl_movedTo (c : Ctx) (k : String) (t : Target) : qvl (c.movedTo k t) = qvl c := by
  unfold Ctx.movedTo
  exact (qvl_modOp _ _ _ (by qvop)).trans (qvl_setPod _ _ _ _ _)

/-! ## Ending and moving an operation -/

theorem QOK.thaw {v : QV} (h : QOK v) (hk : v.kind = OpPark ∨ v.kind = OpReplace)
    (hkept : v.status = Backlog → keptQ v.phase) : QOK { v with phase := PhaseThawing } :=
  h.move PhaseThawing v.back hk id (fun _ => .inl (by simp [keptQ])) (fun _ => .inl (by simp [keptQ])) fun hs =>
    ⟨fun h0 => by have := hkept hs; rw [h0] at this; simp [keptQ] at this, fun _ _ => .inl (by simp [keptQ])⟩

theorem QK.endParkEarly {c : Ctx} {k : String} {v : QV} (h : QK c k v) (hk : v.kind = OpPark ∨ v.kind = OpReplace)
    (hkept : v.status = Backlog → keptQ v.phase) : QC (c.endParkEarly k) := by
  have hok := h.ok
  unfold Ctx.endParkEarly
  split
  · exact h.1
  · rename_i is hfind
    split
    · exact (QC.of_qvl (qvl_emitPhase _ _) (h.modOp _ (fun j hj => by rw [← hj]; rfl) (hok.thaw hk hkept)).1)
    · have hE : QOK { v with kind := OpNone, phase := PhaseNone, oadm := 0, thn := "", back := false } :=
        QOK.empty v fun hs => (hok.bl hs).1
      have hq : ∀ (d : Ctx), QK d k v → QC (d.modOp k fun _ => {}) := fun d hd =>
        (hd.modOp _ (fun j hj => by rw [← hj]; rfl) hE).1
      dsimp only
      split
      · exact hq _ (h.of_qvl (qvl_emit_ _ _))
      · exact hq _ h

theorem QK.recapture {c : Ctx} {k : String} {v : QV} (h : QK c k v) (hk : v.kind = OpPark ∨ v.kind = OpReplace)
    (hkept : keptQ v.phase) (t : Target) : QC (c.recapture k t) := by
  have hok := h.ok
  have h1 : QK (c.movedTo k t) k v := h.of_qvl (qvl_movedTo _ _ _)
  have hD := hok.kept PhaseDraining hk hkept (by simp [keptQ])
  have hR := hok.kept PhaseReleasing hk hkept (by simp [keptQ])
  unfold Ctx.recapture
  dsimp only
  split
  · exact (h1.modOp _ (fun j hj => by rw [← hj]; rfl) hD).1
  · split
    · exact ((h1.of_qvl ((qvl_tellSave _ k _).trans (qvl_failedTry _ k))).modOp _
        (fun j hj => by rw [← hj]; rfl) hD).1
    · have h2 : QK (((c.movedTo k t).modOp k fun o => { o with target := t, phase := PhaseReleasing }).emitPhase k)
          k { v with phase := PhaseReleasing } :=
        (h1.modOp (fun o => { o with target := t, phase := PhaseReleasing })
          (fun j hj => by rw [← hj]; rfl) hR).of_qvl (qvl_emitPhase _ k)
      split
      · exact (h2.of_qvl (qvl_tellUnsaved _ k _)).1
      · exact h2.1

/-! ## More moves -/

theorem QK.keep {c : Ctx} {k k' : String} {v : QV} (h : QK c k v) (f : Op → Op)
    (hf : ∀ o, (f o).kind = o.kind ∧ (f o).phase = o.phase ∧ (f o).admission = o.admission ∧ (f o).then = o.then ∧
      (f o).back = o.back) : QK (c.modOp k' f) k v :=
  h.of_qvl (qvl_modOp c k' f hf)

/-- A change of the issue of key `k`, each issue that reads `v` changed to one that keeps `QOK`. -/
theorem QK.modIssueQC {c : Ctx} {k : String} {v : QV} (h : QK c k v) (g : Issue → Issue)
    (hgk : ∀ j, (g j).key = j.key) (hg : ∀ j : Issue, qv j = v → QOK (qv (g j))) : QC (c.modIssue k g) := by
  obtain ⟨⟨hnd, hall⟩, hv⟩ := h
  rw [qvAt_of_find] at hv
  obtain ⟨j0, hj0, hqj0⟩ := Option.map_eq_some_iff.1 hv
  have huniq : ∀ j ∈ c.s.issues, j.key = k → j = j0 := fun j hj hk => State.issue?_unique hnd hj0 hj hk
  have hr := rel2_modIssue (R := fun i i' => i'.key = i.key ∧ (QOK (qv i) → QOK (qv i'))) (fun i => ⟨rfl, id⟩)
    c k g fun i hi hk => ⟨hgk i, fun _ => by rw [huniq i hi hk]; exact hg j0 hqj0⟩
  refine ⟨?_, fun i' hi' => ?_⟩
  · rw [Rel2.map_eq (f := Issue.key) (fun _ _ h => h.1) hr]; exact hnd
  · obtain ⟨i, hi, hR⟩ := hr.mem_right hi'
    exact hR.2 (hall i hi)

theorem QOK.setBack {v : QV} (h : QOK v) (hk : v.kind = OpPark) : QOK { v with back := true } where
  kinds := h.kinds
  none := fun h0 => by rw [hk] at h0; simp at h0
  back := fun _ => hk
  park := h.park
  repl := h.repl
  bl := h.bl

theorem QOK.admit {v : QV} (h : QOK v) (hs : v.status ≠ Backlog) (a : Int64) : QOK { v with admission := a } where
  kinds := h.kinds
  none := h.none
  back := h.back
  park := h.park
  repl := h.repl
  bl := fun h0 => absurd h0 hs

theorem QOK.status {v : QV} (h : QOK v) (st : Status) (hs : st = Backlog → v.status = Backlog) :
    QOK { v with status := st } where
  kinds := h.kinds
  none := h.none
  back := h.back
  park := h.park
  repl := h.repl
  bl := fun h0 => h.bl (hs h0)

theorem keptQ_of_before {p : OpPhase} (h : beforeStopping p = true) : keptQ p := by
  simp only [beforeStopping, Bool.or_eq_true, beq_iff_eq] at h
  unfold keptQ; rcases h with ((h | h) | h) | h <;> simp [h]

theorem opOf_qk {c : Ctx} {eff : Core.EffectID} {ph : OpPhase} {is : Issue} (h : QC c) (hop : c.s.opOf eff ph = some is) :
    QK c is.key (qv is) ∧ (qv is).phase = ph := by
  obtain ⟨hmem, hph⟩ := State.opOf_spec hop
  exact ⟨QK.of_find h (State.issue?_of_mem h.1 hmem), hph⟩

/-! ## The handlers of the operations' results -/

theorem QC.frozen {c : Ctx} (h : QC c) (ev : Frozen) : QC (c.frozen ev) := by
  unfold Ctx.frozen
  split
  · exact h
  · rename_i is hop
    obtain ⟨hk0, hph⟩ := opOf_qk h hop
    have hok := hk0.ok
    have hkind := hok.kind_of_phase (by rw [hph]; decide)
    have hkept : keptQ (qv is).phase := by rw [hph]; simp [keptQ]
    dsimp only
    have h1 := hk0.keep (k' := is.key) (fun o => { o with effect := 0 }) (by qvop)
    split
    · rename_i hb
      have hpark : (qv is).kind = OpPark := hok.back hb
      split
      · exact (h1.of_qvl (qvl_movedTo _ is.key _)).endParkEarly (.inl hpark) fun _ => hkept
      · exact (h1.keep (k' := is.key) (fun o => { o with frozen := o.frozen || ev.ok }) (by qvop)).endParkEarly
          (.inl hpark) fun _ => hkept
    · split
      · exact h1.recapture hkind hkept _
      · split
        · exact ((h1.modOp (fun o => { o with frozen := true, phase := PhaseSaving })
            (fun j hj => by rw [← hj]; rfl) (hok.kept PhaseSaving hkind hkept (by simp [keptQ]))).of_qvl
            (qvl_emitPhase _ is.key)).1
        · exact ((h1.keep (k' := is.key) (fun o => { o with cause := ev.cause }) (by qvop)).of_qvl
            (qvl_failedTry _ is.key)).1

theorem QC.thawed {c : Ctx} (h : QC c) (ev : Thawed) : QC (c.thawed ev) := by
  unfold Ctx.thawed
  split
  · exact h
  · rename_i is hop
    obtain ⟨hk0, hph⟩ := opOf_qk h hop
    have hok := hk0.ok
    have hkind := hok.kind_of_phase (by rw [hph]; decide)
    have hkept : keptQ (qv is).phase := by rw [hph]; simp [keptQ]
    dsimp only
    have h1 := hk0.keep (k' := is.key) (fun o => { o with frozen := false, effect := 0 }) (by qvop)
    split
    · split
      · exact (h1.of_qvl (qvl_movedTo _ is.key _)).endParkEarly hkind fun _ => hkept
      · exact h1.endParkEarly hkind fun _ => hkept
    · split
      · exact h1.recapture hkind hkept _
      · exact (h1.modOp _ (fun j hj => by rw [← hj]; rfl) (hok.kept PhaseDraining hkind hkept (by simp [keptQ]))).1

theorem QC.saved {c : Ctx} (h : QC c) (ev : Saved) : QC (c.saved ev) := by
  unfold Ctx.saved
  split
  · exact h
  · rename_i is hop
    obtain ⟨hk0, hph⟩ := opOf_qk h hop
    have hok := hk0.ok
    have hkind := hok.kind_of_phase (by rw [hph]; decide)
    have hkept : keptQ (qv is).phase := by rw [hph]; simp [keptQ]
    dsimp only
    have h1 := hk0.keep (k' := is.key) (fun o => { o with effect := 0 }) (by qvop)
    split
    · split
      · exact (h1.of_qvl (qvl_movedTo _ is.key _)).endParkEarly hkind fun _ => hkept
      · exact h1.endParkEarly hkind fun _ => hkept
    · split
      · exact h1.recapture hkind hkept _
      · split
        · have h2 : QC ((c.modOp is.key fun o => { o with effect := 0 }).modOp is.key fun o => { o with
              manifest := sortBy copyLt ev.manifest, attempts := 0, cause := "",
              phase := if o.final then PhaseReleasing else PhaseStopping }) :=
            h1.modIssueQC _ (fun _ => rfl) fun j hj => by
              have := hok.kept (if j.op.final then PhaseReleasing else PhaseStopping) hkind hkept
                (by split <;> simp [keptQ])
              rw [← hj] at this
              exact this
          split
          · exact h2.of_qvl (qvl_emitPhase _ is.key)
          · exact h2
        · have h2 := ((h1.keep (k' := is.key) (fun o => { o with cause := ev.cause }) (by qvop)).of_qvl
            (qvl_failedTry _ is.key)).of_qvl (qvl_tellSave _ is.key ev.cause)
          have hT := hok.kept PhaseThawing hkind hkept (by simp [keptQ])
          have h3 : ∀ {D : Ctx}, QK D is.key (qv is) → ∀ (b : Bool),
              QC (if b = true then (D.modOp is.key fun o => { o with phase := PhaseThawing }).emitPhase is.key
                else D) := by
            intro D hD b
            cases b
            · exact hD.1
            · exact ((hD.modOp _ (fun j hj => by rw [← hj]; rfl) hT).of_qvl (qvl_emitPhase _ is.key)).1
          have hD : ∀ {C : Ctx}, QK C is.key (qv is) → ∀ (b : Bool) (w : String),
              QK (if b = true then C.tellUnsaved is.key w else C) is.key (qv is) := by
            intro C hC b w
            cases b
            · exact hC
            · exact hC.of_qvl (qvl_tellUnsaved _ is.key w)
          exact h3 (hD h2 _ _) _

theorem QC.released {c : Ctx} (h : QC c) (ev : Released) : QC (c.released ev) := by
  unfold Ctx.released
  split
  · exact h
  · rename_i is hop
    obtain ⟨hk0, hph⟩ := opOf_qk h hop
    have hok := hk0.ok
    have hkind := hok.kind_of_phase (by rw [hph]; decide)
    have hkept : keptQ (qv is).phase := by rw [hph]; simp [keptQ]
    dsimp only
    have h1 := hk0.keep (k' := is.key) (fun o => { o with effect := 0 }) (by qvop)
    split
    · have h2 := h1.same (k := is.key) (fun is => { is with
        pod := "", podUID := "", volume := "", drift := [], op := { is.op with frozen := false } })
        (fun _ => rfl) (fun _ => rfl)
      split
      · rename_i hr
        have hrep : (qv is).kind = OpReplace := by simpa [qv] using hr
        have hq := hok.move PhaseRestoring (qv is).back hkind id (fun hp => by rw [hrep] at hp; simp at hp)
          (fun _ => .inr (.inl rfl)) fun _ => ⟨fun h0 => by rw [hph] at h0; simp at h0,
            fun hp => by rw [hrep] at hp; simp at hp⟩
        exact ((h2.modOp _ (fun j hj => by rw [← hj]; rfl) hq).of_qvl (qvl_emitPhase _ is.key)).1
      · rename_i hr
        have hpark : (qv is).kind = OpPark := by
          rcases hkind with hk | hk
          · exact hk
          · simp [qv] at hk; simp [hk] at hr
        try dsimp only
        have hqF := hok.move PhaseReleased false hkind (fun h0 => by simp at h0) (fun _ => .inr (.inl rfl))
          (fun hp => by rw [hpark] at hp; simp at hp) fun _ => ⟨fun _ => rfl, fun _ _ => .inr rfl⟩
        have hqT : (is.op.back && is.admission != 0) = true →
            QOK { qv is with phase := PhaseRestoring, back := false } := fun hres =>
          hok.move PhaseRestoring false hkind (fun h0 => by simp at h0) (fun _ => .inr (.inr (.inl rfl)))
            (fun hp => by rw [hpark] at hp; simp at hp) fun hs => by
              have := (hok.bl hs).1
              simp only [qv] at this
              simp [this] at hres
        have h3 : ∀ {D : Ctx}, QK D is.key (qv is) →
            QC (if (is.op.back && is.admission != 0) = true then (D.modOp is.key fun o => { o with
                back := false,
                phase := if (is.op.back && is.admission != 0) = true then PhaseRestoring else PhaseReleased }).emitPhase
                is.key
              else D.modOp is.key fun o => { o with
                back := false,
                phase := if (is.op.back && is.admission != 0) = true then PhaseRestoring else PhaseReleased }) := by
          intro D hD
          by_cases hres : (is.op.back && is.admission != 0) = true
          · simp only [hres, ↓reduceIte]
            exact ((hD.modOp _ (fun j hj => by rw [← hj]; rfl) (hqT hres)).of_qvl (qvl_emitPhase _ is.key)).1
          · simp only [hres, Bool.false_eq_true, ↓reduceIte]
            exact (hD.modOp _ (fun j hj => by rw [← hj]; rfl) hqF).1
        refine h3 ?_
        split
        · exact h2.of_qvl (qvl_emit_ _ _)
        · exact h2
    · split
      · rename_i hb
        have hpark : (qv is).kind = OpPark := hok.back hb
        split
        · exact (h1.of_qvl (qvl_movedTo _ is.key _)).endParkEarly (.inl hpark) fun _ => hkept
        · exact h1.endParkEarly (.inl hpark) fun _ => hkept
      · split
        · exact h1.recapture hkind hkept _
        · split
          · exact ((h1.modOp _ (fun j hj => by rw [← hj]; rfl)
              (hok.kept PhaseSaving hkind hkept (by simp [keptQ]))).of_qvl (qvl_emitPhase _ is.key)).1
          · exact (h1.of_qvl (qvl_failedTry _ is.key)).1

theorem QC.restored {c : Ctx} (h : QC c) (ev : Restored) : QC (c.restored ev) := by
  unfold Ctx.restored
  split
  · exact h
  · rename_i is hop
    obtain ⟨hk0, hph⟩ := opOf_qk h hop
    have hok := hk0.ok
    have hkind := hok.kind_of_phase (by rw [hph]; decide)
    dsimp only
    have h1 := hk0.keep (k' := is.key) (fun o => { o with effect := 0 }) (by qvop)
    split
    · exact (h1.of_qvl (qvl_failedTry _ is.key)).1
    · have h2 := (h1.of_qvl (qvl_setPod _ is.key ev.pod ev.podUID ev.volume)).same (k := is.key)
        (fun is => { is with drift := [] })
        (fun _ => rfl) (fun _ => rfl)
      have hq := hok.move PhaseDropping (qv is).back hkind id (fun _ => .inr (.inr (.inr rfl)))
        (fun _ => .inr (.inr rfl)) fun _ => ⟨fun h0 => by rw [hph] at h0; simp at h0,
          fun _ hk => by rw [hph] at hk; simp [keptQ] at hk⟩
      exact ((h2.modOp _ (fun j hj => by rw [← hj]; rfl) hq).of_qvl (qvl_emitPhase _ is.key)).1

theorem QC.dropped {c : Ctx} (h : QC c) (eff : Core.EffectID) : QC (c.dropped eff) := by
  unfold Ctx.dropped
  split
  · exact h
  · rename_i is hop
    obtain ⟨hk0, -⟩ := opOf_qk h hop
    have hok := hk0.ok
    dsimp only
    split
    · rename_i hc
      simp only [Bool.and_eq_true, beq_iff_eq] at hc
      refine hk0.modIssueQC _ (fun _ => rfl) fun j hj => ?_
      have hb := (hok.bl (by simp [qv, hc.2])).1
      rw [← hj] at hb
      refine ⟨.inr (.inl rfl), fun h0 => by simp [qv] at h0, fun h0 => by simp [qv] at h0,
        fun _ => .inl (by simp [qv, keptQ]), fun h0 => by simp [qv] at h0, fun _ => ⟨?_, .inr (.inr (.inl ?_))⟩⟩
      · simpa [qv] using hb
      · simp [qv, keptQ]
    · have hE := QOK.empty (qv is) fun hs => (hok.bl hs).1
      have h2 := hk0.modIssue (fun is => { is with op := {} }) (fun _ => rfl) (fun j hj => by rw [← hj]; rfl) hE
      split
      · exact (h2.of_qvl (qvl_emit_ _ _)).1
      · exact h2.1

theorem QC.releaseKept {c : Ctx} (h : QC c) (ev : ReleaseKept) : QC (c.releaseKept ev) := by
  unfold Ctx.releaseKept
  split
  · exact h
  · rename_i is hfind
    split
    · exact h
    · rename_i hkv
      have hkv' : keepsVolume is = true := by revert hkv; cases keepsVolume is <;> simp
      simp only [keepsVolume, Bool.and_eq_true, bne_iff_ne] at hkv'
      have hk0 := QK.of_find h hfind
      have hok := hk0.ok
      have hkept : keptQ (qv is).phase := keptQ_of_before hkv'.2
      have hkind : (qv is).kind = OpPark ∨ (qv is).kind = OpReplace := by
        rcases hok.kinds with h0 | h0 | h0
        · exact absurd h0 hkv'.1.1.1
        · exact .inl h0
        · exact .inr h0
      have hk1 : is.key = ev.issue := (State.issue?_mem hfind).2
      dsimp only
      rw [hk1]
      have h2 := (hk0.modOp (fun o => { o with target := { volume := is.volume }, phase := PhaseReleasing })
        (fun j hj => by rw [← hj]; rfl) (hok.kept PhaseReleasing hkind hkept (by simp [keptQ]))).of_qvl
        (qvl_emitPhase _ ev.issue)
      exact (h2.of_qvl (qvl_tellUnsaved _ ev.issue _)).1

/-! ## The handlers of the issues' facts and admissions -/

theorem QC.admitted {c : Ctx} (h : QC c) (ev : Admitted) : QC (c.admitted ev) := by
  unfold Ctx.admitted
  split
  · exact h.of_qvl (qvl_emit_ _ _)
  · rename_i is hfind
    split
    · exact h.of_qvl (qvl_emit_ _ _)
    · rename_i hw
      have hst : is.status = Workflow := by simpa using hw
      have hk0 := QK.of_find h hfind
      have hok := hk0.ok
      have hk1 : is.key = ev.issue := (State.issue?_mem hfind).2
      have hns : (qv is).status ≠ Backlog := by simp [qv, hst]
      have hA := hok.admit hns ev.admission
      try dsimp only
      rw [hk1]
      have h1 := hk0.modIssue (fun is => { is with admission := ev.admission }) (fun _ => rfl)
        (fun j hj => by rw [← hj]; rfl) hA
      have hns1 : ({ qv is with admission := ev.admission } : QV).status = Backlog →
          keptQ ({ qv is with admission := ev.admission } : QV).phase := fun h0 => absurd h0 hns
      split
      · exact h1.1
      · rename_i hpark
        have hp1 : ({ qv is with admission := ev.admission } : QV).kind = OpPark := by simpa [qv] using hpark
        have hR := hA.move PhaseRestoring ({ qv is with admission := ev.admission } : QV).back (.inl hp1) id
          (fun _ => .inr (.inr (.inl rfl))) (fun hp => by rw [hp1] at hp; simp at hp) fun h0 => absurd h0 hns
        have hB := hA.setBack hp1
        split
        · exact ((h1.modOp _ (fun j hj => by rw [← hj]; rfl) hR).of_qvl (qvl_emitPhase _ ev.issue)).1
        · split
          · exact h1.endParkEarly (.inl hp1) hns1
          · split
            · simp only [Ctx.cancel_eq]
              split
              · split
                · exact (h1.keep (k' := ev.issue) (fun o => { o with effect := 0 }) (by qvop)).endParkEarly
                    (.inl hp1) hns1
                · exact (h1.modOp _ (fun j hj => by rw [← hj]; rfl) hB).1
              · have h2 := h1.of_rf (Ctx.rf_cancelC _ is.op.effect)
                split
                · exact (h2.keep (k' := ev.issue) (fun o => { o with effect := 0 }) (by qvop)).endParkEarly
                    (.inl hp1) hns1
                · exact (h2.modOp _ (fun j hj => by rw [← hj]; rfl) hB).1
            · split
              · exact (h1.modOp _ (fun j hj => by rw [← hj]; rfl) hB).1
              · exact h1.1

theorem QC.issueOrNew {c : Ctx} (h : QC c) (k : String) : QC (c.issueOrNew k) := by
  unfold Ctx.issueOrNew
  split
  · exact h
  · rename_i hany
    have hput : putBy (·.key) ({ key := k } : Issue) c.s.issues =
        insertBy (fun a b => decide (a.key < b.key)) { key := k } c.s.issues := by
      unfold putBy; simp only [hany, Bool.false_eq_true, ↓reduceIte]
    have hnot : k ∉ c.s.issues.map (·.key) := by
      intro hk; apply hany; obtain ⟨i, hi, rfl⟩ := List.mem_map.1 hk; exact List.any_eq_true.2 ⟨i, hi, by simp⟩
    refine ⟨?_, ?_⟩
    · simp only [Ctx.setS_s]; rw [hput]; exact nodup_insertBy hnot h.1
    · intro i hi
      simp only [Ctx.setS_s] at hi; rw [hput, mem_insertBy] at hi
      rcases hi with rfl | hi
      · exact ⟨.inl rfl, fun _ => ⟨rfl, rfl, rfl⟩, fun h0 => by simp [qv] at h0, fun h0 => by simp [qv] at h0,
          fun h0 => by simp [qv] at h0, fun h0 => by simp [qv] at h0⟩
      · exact h.2 i hi

def jst (v : QV) : Prop := v.oadm = 0 ∨ v.phase = PhaseReleased ∨ (v.kind = OpPark ∧ keptQ v.phase) ∨ v.thn = OpPark

theorem QC.issueFactsSet {c : Ctx} (h : QC c) (ev : IssueFacts) : QC (c.issueFactsSet ev) := by
  unfold Ctx.issueFactsSet
  dsimp only
  have h1 : QC ((c.issueOrNew ev.issue).modIssue ev.issue fun is => { is with
      rank := ev.rank, owners := ev.owners, pod := ev.pod }) :=
    (QC.issueOrNew h ev.issue).of_qvl (qvl_modIssue _ _ _ (fun _ => rfl) (fun _ => rfl))
  generalize ((c.issueOrNew ev.issue).modIssue ev.issue fun is => { is with
    rank := ev.rank, owners := ev.owners, pod := ev.pod }) = c1 at h1 ⊢
  split
  · exact h1
  · rename_i is hfind
    have hk0 := QK.of_find h1 hfind
    have hok := hk0.ok
    have hfinal : ∀ {D : Ctx} {v2 : QV}, QK D ev.issue v2 → QOK { v2 with status := ev.status } →
        QC (D.modIssue ev.issue fun i => { i with status := ev.status }) := fun hD hq =>
      (hD.modIssue (fun i => { i with status := ev.status }) (fun _ => rfl) (fun j hj => by rw [← hj]; rfl) hq).1
    try dsimp only
    split
    · rename_i hent
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at hent
      obtain ⟨hnb, heb⟩ := hent
      have hin : ∀ {D : Ctx}, (∃ vI, QK D ev.issue vI ∧ vI.status = is.status ∧ jst vI) →
          QC ((D.modIssue ev.issue fun i => { i with epoch := is.epoch + 1, admission := 0 }).modIssue ev.issue
            fun i => { i with status := ev.status }) := by
        rintro D ⟨vI, hD, hs, hj⟩
        have hokI := hD.ok
        have hsI : vI.status ≠ Backlog := by rw [hs]; exact hnb
        have h2 := hD.modIssue (fun i => { i with epoch := is.epoch + 1, admission := 0 }) (fun _ => rfl)
          (fun j hj => by rw [← hj]; rfl) (hokI.admit hsI 0)
        refine hfinal h2 ⟨hokI.kinds, hokI.none, hokI.back, hokI.park, hokI.repl, fun _ => ⟨rfl, hj⟩⟩
      apply hin
      split
      · rename_i hc
        simp only [Bool.and_eq_true, beq_iff_eq] at hc
        refine ⟨⟨is.status, is.admission, OpPark, PhaseDraining, is.admission, "", false⟩,
          hk0.modIssue _ (fun _ => rfl) (fun j hj => by
            simp only [qv, QV.mk.injEq] at hj ⊢; simp only [hj, and_self]) ⟨.inr (.inl rfl),
            fun h0 => by simp at h0, fun h0 => by simp at h0, fun _ => .inl (by simp [keptQ]),
            fun h0 => by simp at h0, fun h0 => absurd h0 hnb⟩, rfl, .inr (.inr (.inl ⟨rfl, by simp [keptQ]⟩))⟩
      · rename_i hc0
        split
        · rename_i hc
          have hph : (qv is).phase = PhaseRestoring ∨ (qv is).phase = PhaseDropping := by simpa [qv] using hc
          have hnn : (qv is).kind ≠ OpNone := fun h0 => by
            have := (hok.none h0).2.2; rcases hph with h1 | h1 <;> rw [h1] at this <;> simp at this
          refine ⟨{ qv is with oadm := is.admission, thn := OpPark },
            hk0.modOp _ (fun j hj => by rw [← hj]; rfl) ⟨hok.kinds, fun h0 => absurd h0 hnn, hok.back, hok.park,
              hok.repl, fun h0 => absurd h0 hnb⟩, rfl, .inr (.inr (.inr rfl))⟩
        · rename_i hc1
          have hnp : ¬((qv is).phase = PhaseRestoring ∨ (qv is).phase = PhaseDropping) := by simpa [qv] using hc1
          split
          · rename_i hc
            have hrep : (qv is).kind = OpReplace := by simpa [qv] using hc
            have hkept : keptQ (qv is).phase := by
              rcases hok.repl hrep with h0 | h0 | h0
              · exact h0
              · exact absurd (.inl h0) hnp
              · exact absurd (.inr h0) hnp
            refine ⟨{ qv is with kind := OpPark, oadm := is.admission },
              hk0.modOp _ (fun j hj => by rw [← hj]; rfl) ⟨.inr (.inl rfl), fun h0 => by simp at h0,
                fun h0 => rfl, fun _ => .inl hkept, fun h0 => by simp at h0, fun h0 => absurd h0 hnb⟩, rfl,
              .inr (.inr (.inl ⟨rfl, hkept⟩))⟩
          · rename_i hc2
            split
            · rename_i hb
              have hpark : (qv is).kind = OpPark := hok.back hb
              have hkr : keptQ (qv is).phase ∨ (qv is).phase = PhaseReleased := by
                rcases hok.park hpark with h0 | h0 | h0 | h0
                · exact .inl h0
                · exact .inr h0
                · exact absurd (.inl h0) hnp
                · exact absurd (.inr h0) hnp
              have hq : QOK { qv is with oadm := is.admission, back := false } :=
                ⟨hok.kinds, fun h0 => by rw [hpark] at h0; simp at h0, fun h0 => by simp at h0, hok.park, hok.repl,
                  fun h0 => absurd h0 hnb⟩
              have hj : jst { qv is with oadm := is.admission, back := false } := by
                rcases hkr with h0 | h0
                · exact .inr (.inr (.inl ⟨hpark, h0⟩))
                · exact .inr (.inl h0)
              split
              · exact ⟨_, (hk0.of_qvl (qvl_emit_ _ _)).modOp _ (fun j hj => by rw [← hj]; rfl) hq, rfl, hj⟩
              · exact ⟨_, hk0.modOp _ (fun j hj => by rw [← hj]; rfl) hq, rfl, hj⟩
            · rename_i hb
              refine ⟨qv is, hk0, rfl, ?_⟩
              have hnr : (qv is).kind ≠ OpReplace := by simpa [qv] using hc2
              have hbf : (qv is).back = false := by simpa [qv] using hb
              rcases hok.kinds with h0 | h0 | h0
              · exact .inl (hok.none h0).1
              · rcases hok.park h0 with h2 | h2 | h2 | h2
                · exact .inr (.inr (.inl ⟨h0, h2⟩))
                · exact .inr (.inl h2)
                · exact absurd (.inl h2) hnp
                · exact absurd (.inr h2) hnp
              · exact absurd h0 hnr
    · rename_i hent
      split
      · rename_i hleave
        simp only [Bool.and_eq_true, beq_iff_eq] at hleave
        exact hfinal (hk0.same (fun i => { i with epoch := i.epoch + 1 }) (fun _ => rfl) (fun _ => rfl))
          (hok.status _ fun h0 => by rw [hleave.2] at h0; simp at h0)
      · refine hfinal hk0 (hok.status _ fun h0 => ?_)
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq, not_and, Decidable.not_not] at hent
        exact Classical.byContradiction fun hn => hent hn h0

theorem QC.issueFacts {c : Ctx} (h : QC c) (ev : IssueFacts) : QC (c.issueFacts ev) := by
  unfold Ctx.issueFacts
  have h1 := h.issueFactsSet ev
  try dsimp only
  split
  · exact h1.of_rf (Ctx.rf_mootWaits _ _ _)
  · split
    · exact h1.of_rf (Ctx.rf_reopenWaits _ _)
    · split
      · exact h1.of_rf (Ctx.rf_endWaitsAtClose _ _)
      · exact h1

/-! ## An event's handler -/

theorem QC.dite {c₁ c₂ : Ctx} {p : Prop} [Decidable p] (h₁ : p → QC c₁) (h₂ : ¬p → QC c₂) :
    QC (if p then c₁ else c₂) := by
  split
  · exact h₁ ‹_›
  · exact h₂ ‹_›

theorem QC.podSeen {c : Ctx} (h : QC c) (ev : PodSeen) : QC (c.podSeen ev) :=
  (h.issueOrNew ev.issue).of_qvl (qvl_setPod _ _ _ _ _)

theorem QC.replacePod {c : Ctx} (h : QC c) (ev : ReplacePod) : QC (c.replacePod ev) :=
  h.of_qvl (qvl_modIssue _ _ _ (fun _ => rfl) (fun _ => rfl))

theorem QC.drift {c : Ctx} (h : QC c) (ev : Drift) : QC (c.drift ev) :=
  h.of_qvl (qvl_modIssue _ _ _ (fun i => by (try dsimp only); split <;> rfl)
    (fun i => by (try dsimp only); split <;> rfl))

theorem QC.result {c : Ctx} (h : QC c) (ev : Event) : QC (c.result ev) := by
  unfold Ctx.result
  dsimp only
  simp only [Ctx.takePending_eq]
  generalize (if ev.kind == EventSpawned then ev.spawned.effect else _) = id
  have h1 := h.of_rf (Ctx.rf_takePendingC c id)
  refine QC.dite (fun _ => h1) fun _ => ?_
  refine QC.dite (fun _ => h1.of_rf (Ctx.rf_spawned _ _)) fun _ => ?_
  refine QC.dite (fun _ => h1.of_rf (Ctx.rf_startRefused _ _)) fun _ => ?_
  refine QC.dite (fun _ => h1.of_rf (Ctx.rf_stopped _ _)) fun _ => ?_
  refine QC.dite (fun _ => h1.frozen _) fun _ => ?_
  refine QC.dite (fun _ => h1.thawed _) fun _ => ?_
  refine QC.dite (fun _ => h1.saved _) fun _ => ?_
  refine QC.dite (fun _ => h1.released _) fun _ => ?_
  refine QC.dite (fun _ => h1.restored _) fun _ => ?_
  refine QC.dite (fun _ => h1.dropped _) fun _ => ?_
  exact h1

theorem QC.apply {c : Ctx} (h : QC c) (e : Event) : QC (c.apply e) := by
  unfold Ctx.apply
  dsimp only
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_desired _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.issueFacts _) fun _ => ?_
  refine QC.dite (fun _ => h.admitted _) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_pauseSet _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.replacePod _) fun _ => ?_
  refine QC.dite (fun _ => h.drift _) fun _ => ?_
  refine QC.dite (fun _ => h.podSeen _) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_need _ _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_need _ _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_retry _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_waitDeclared _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_waitEnded _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_workPoint _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_forget _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_stopAsked _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_ended _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (rf_foldl _ (fun c b => Ctx.rf_ended c b) _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_inventory _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_stale _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_registered _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_registerRefused _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_ready _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_begin _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.result e) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_replace _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_fail _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_progress _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.of_rf (Ctx.rf_work _ _ _)) fun _ => ?_
  refine QC.dite (fun _ => h.releaseKept _) fun _ => ?_
  exact h

/-! ## The settle loop -/

theorem QC.opStep {c : Ctx} (h : QC c) (k : String) : QC (c.opStep k) := by
  unfold Ctx.opStep
  split
  · exact h
  · rename_i is hfind
    have hk0 := QK.of_find h hfind
    have hok := hk0.ok
    dsimp only
    split
    · rename_i hd
      have hph : (qv is).phase = PhaseDraining := by simpa [qv] using hd
      have hkind := hok.kind_of_phase (by rw [hph]; decide)
      have hkept : keptQ (qv is).phase := by rw [hph]; simp [keptQ]
      split
      · exact ((hk0.modOp _ (fun j hj => by rw [← hj]; rfl)
          (hok.kept (if (c.s.agentsOf k fun x => live x.proc) = true then PhaseFreezing else PhaseSaving) hkind hkept
            (by split <;> simp [keptQ]))).of_qvl (qvl_emitPhase _ k)).1
      · exact h
    · split
      · split
        · exact h.of_qvl (qvl_emitPhase _ k)
        · exact h
      · split
        · rename_i hst
          have hph : (qv is).phase = PhaseStopping := by simpa [qv] using hst
          have hkind := hok.kind_of_phase (by rw [hph]; decide)
          have hkept : keptQ (qv is).phase := by rw [hph]; simp [keptQ]
          generalize (if is.op.kind == OpPark then "backlog" else "pod replacement") = why
          split
          · split
            · exact hk0.endParkEarly hkind fun _ => hkept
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
            have hk1 := hk0.of_rf (hrf (c.s.agents.map (·.key)) c)
            split
            · exact ((hk1.modOp _ (fun j hj => by rw [← hj]; rfl)
                (hok.kept PhaseReleasing hkind hkept (by simp [keptQ]))).of_qvl (qvl_emitPhase _ k)).1
            · exact hk1.1
        · split
          · rename_i hrel
            have hph : (qv is).phase = PhaseReleased := by simpa [qv] using hrel
            have hpark : (qv is).kind = OpPark := by
              rcases hok.kind_of_phase (by rw [hph]; decide) with h0 | h0
              · exact h0
              · rcases hok.repl h0 with h1 | h1 | h1 <;> rw [hph] at h1 <;> simp [keptQ] at h1
            split
            · rename_i hcl
              have hclosed : (qv is).status = Closed := by
                simp only [Bool.and_eq_true, beq_iff_eq] at hcl; simpa [qv] using hcl.1
              have hq := hok.move PhaseRestoring (qv is).back (.inl hpark) id (fun _ => .inr (.inr (.inl rfl)))
                (fun hp => by rw [hpark] at hp; simp at hp) fun hs => by rw [hclosed] at hs; simp at hs
              exact ((hk0.modOp _ (fun j hj => by rw [← hj]; rfl) hq).of_qvl (qvl_emitPhase _ k)).1
            · exact h
          · exact h

theorem QC.openReplacements {c : Ctx} (h : QC c) : QC c.openReplacements := by
  unfold Ctx.openReplacements
  refine foldl_inv (P := QC) (fun d k hd => ?_) _ c h
  try dsimp only
  split
  · exact hd
  · rename_i is hfind
    split
    · exact hd
    · rename_i hw
      simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not,
        Bool.not_eq_false] at hw
      have hst : is.status = Workflow := by
        have h2 := hw.2
        unfold State.wantReplace at h2
        split at h2
        · simp at h2
        · rename_i hc
          simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, beq_iff_eq, not_or, Decidable.not_not] at hc
          exact hc.1
      simp only [Ctx.replaceGate_eq]
      have hk1 := (QK.of_find hd hfind).of_rf (Ctx.rf_replaceGateC d)
      split
      · exact hk1.1
      · refine hk1.modIssueQC _ (fun _ => rfl) fun j hj => ?_
        have hs : j.status = Workflow := by
          have := congrArg QV.status hj; simp only [qv] at this; rw [this, hst]
        exact ⟨.inr (.inr rfl), fun h0 => by simp [qv] at h0, fun h0 => by simp [qv] at h0,
          fun h0 => by simp [qv] at h0, fun _ => .inl (by simp [qv, keptQ]), fun h0 => by simp [qv, hs] at h0⟩

theorem QC.reconcile {c : Ctx} (h : QC c) : QC c.reconcile := by
  unfold Ctx.reconcile
  dsimp only
  refine QC.of_rf (Ctx.rf_wakeDue _) (QC.of_rf (Ctx.rf_line _) ?_)
  refine QC.of_rf (rf_foldl _ (fun c k => by simp only [Ctx.rf_agentRule, Ctx.rf_markOwed]) _ _) ?_
  exact QC.openReplacements (foldl_inv (P := QC) (fun d k hd => QC.opStep hd k) _ c h)

theorem QC.settle : ∀ (n : Nat) (c : Ctx), QC c → QC (Ctx.settle n c)
  | 0, _, h => h
  | n + 1, c, h => by
    unfold Ctx.settle
    dsimp only
    split
    · exact h.reconcile
    · exact QC.settle n _ h.reconcile

/-! ## Every reachable state -/

def QCs (s : State) : Prop := (s.issues.map (·.key)).Nodup ∧ ∀ i ∈ s.issues, QOK (qv i)

theorem qcs_step (l : Limits) (s : State) (e : Event) (hs : QCs s) : QCs (step l s e).1 := by
  rw [step_fst]
  have h0 : QC ({ l, s := { s with now := max s.now e.at } } : Ctx) := hs
  have h1 : QC (startC l s e) := (h0.of_rf (Ctx.rf_expire _)).apply e
  unfold stepC
  exact ((QC.settle _ _ h1).of_rf (Ctx.rf_tellFacts _)).of_rf (Ctx.rf_updateAlarm _)

theorem qcs_of_reach (l : Limits) : ∀ {s : State}, Reach step l s → QCs s
  | _, .init => ⟨by simp, by simp⟩
  | _, @Reach.step _ _ s e h => qcs_step l s e (qcs_of_reach l h)

theorem backlog_slots_justified : ∀ l s e, Reach step l s →
    ∀ i ∈ (step l s e).1.issues, i.status = Backlog → backlogSlotJustified i = true := by
  intro l s e hr i hi hs
  exact justified_of ((qcs_of_reach l (Reach.step e hr)).2 i hi) hs

end Sessions
