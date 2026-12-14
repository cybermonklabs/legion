import Cores.Sessions.Proofs.Apply
import Cores.Sessions.Proofs.Settle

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

end Sessions
