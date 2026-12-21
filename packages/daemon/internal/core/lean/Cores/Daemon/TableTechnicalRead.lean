import Cores.Daemon.Table

namespace Daemon

open Core

/-- A fresh technical read with the technical bound asks for just its work point. The entry
has neither a deadline nor escalation points. -/
theorem technical_read_opens (l : Limits) (t : Table) (at_ : Time) (o : Core.Open)
    (kind : o.kind = "technical_read") (bound : o.workLimit = "technical_read") (noUntil : o.until = 0)
    (fresh : above t.highest (openID o) = true) :
    let next := stepTable l t (openEvent at_ o)
    let entry : Entry :=
      { id := openID o, owner := o.owner, created := at_, workPoint := at_ + 1800000,
        alertPoint := 0, outagePoint := 0, deadline := 0, workDue := false, ownerTold := false,
        alerted := false, outage := 0 }
    next.1.entries = t.entries ++ [entry] ∧
      next.1.highest = setHighest o.kind o.subject o.episode t.highest ∧
      next.2 = [{ id := t.lastEffect + 1, kind := "ask_point", ref := openID o, point := pointWork, at_ := at_ + 1800000 }] := by
  simp [stepTable, openEvent, stepOpen, fresh, newEntry, emit, Limits.work, kind, bound, noUntil,
    StartBound, DeliverBound, TechnicalReadBound]

/-- The live, due episode keeps its identity and original point; only its pending delivery moves. -/
theorem technical_read_retries (l : Limits) (t : Table) (at_ : Time) (id : ID) (e : Entry)
    (kind : id.kind = "technical_read") (held : find? id t.entries = some e) (due : e.workDue = true) :
    stepTable l t (retryWorkEvent at_ id) =
      ({ t with entries := put id { e with workDue := false, retryPoint := at_ + 60000 } t.entries,
                lastEffect := t.lastEffect + 1 },
        [{ id := t.lastEffect + 1, kind := "ask_point", ref := id, point := pointWork,
           at_ := at_ + 60000 }]) := by
  simp [stepTable, retryWorkEvent, stepRetryWork, kind, TechnicalReadBound, held, due, emit]

/-- An alert or outage point, or an owner check, cannot act on a technical read. -/
theorem technical_read_never_escalates (l : Limits) (t : Table) (at_ : Time) (id : ID)
    (kind : id.kind = "technical_read") :
    stepTable l t (pointEvent at_ id pointAlert) = (t, []) ∧
    stepTable l t (pointEvent at_ id pointOutage) = (t, []) ∧
    stepTable l t (ownerCheckEvent at_ id) = (t, []) := by
  cases h : find? id t.entries <;>
    simp [stepTable, pointEvent, ownerCheckEvent, stepPoint, stepOwnerCheck, kind, TechnicalReadBound,
      pointWork, pointAlert, pointOutage, h]

/-- At the scheduled time (not at the original point on a retry), the table tells the workflow. -/
theorem technical_read_work_point (l : Limits) (t : Table) (at_ : Time) (id : ID) (e : Entry)
    (held : find? id t.entries = some e) (notDue : e.workDue = false)
    (arrived : e.deliveryPoint ≤ at_) :
    stepTable l t (pointEvent at_ id pointWork) =
      ({ t with entries := put id { e with workDue := true } t.entries, lastEffect := t.lastEffect + 1 },
       [{ id := t.lastEffect + 1, kind := "work_point", ref := id }]) := by
  simp [stepTable, pointEvent, stepPoint, held, notDue, arrived, emit]

private theorem find_put_other {id ref : ID} {e : Entry} (different : id ≠ ref) (key : e.id = ref) :
    ∀ es, find? id (put ref e es) = find? id es
  | [] => rfl
  | x :: xs => by
    by_cases same : x.id = ref
    · have neq : x.id ≠ id := fun eq => different (eq.symm.trans same)
      simp only [put, same, ↓reduceIte]
      simp [find?, key, neq, Ne.symm different]
    · simp only [put, same, ↓reduceIte]
      by_cases found : x.id = id
      · simp [find?, found]
      · simp [find?, found, find_put_other different key xs]

private theorem find_id {ref : ID} {e : Entry} :
    ∀ {es}, find? ref es = some e → e.id = ref
  | [], held => by simp [find?] at held
  | x :: xs, held => by
    by_cases same : x.id = ref
    · simpa [find?, same] using congrArg (Option.map Entry.id) held.symm
    · exact find_id (by simpa [find?, same] using held : find? ref xs = some e)

/-- A work-only retry keeps every normal entry, including its delivery marks. -/
theorem technical_read_retry_keeps_normal (t : Table) (at_ : Time) (ref id : ID)
    (normal : id.kind ≠ "technical_read") :
    find? id (stepRetryWork t at_ ref).1.entries = find? id t.entries := by
  by_cases kind : ref.kind = TechnicalReadBound
  · have different : id ≠ ref := fun same => normal ((congrArg ID.kind same).trans kind)
    cases held : find? ref t.entries with
    | none => simp [stepRetryWork, kind, held]
    | some e =>
      by_cases due : e.workDue = true
      · have key : ({ e with workDue := false, retryPoint := at_ + 60000 } : Entry).id = ref :=
          find_id (e := e) held
        simpa [stepRetryWork, kind, held, due, emit] using
          find_put_other (e := { e with workDue := false, retryPoint := at_ + 60000 }) different key t.entries
      · simp [stepRetryWork, kind, held, due]
  · simp [stepRetryWork, kind]

/-- Normal entries, including standalone kinds with an explicit until or recognized bound, never retry. -/
def NormalRetryPoints (t : Table) : Prop :=
  ∀ e ∈ t.entries, e.id.kind ≠ TechnicalReadBound → e.retryPoint = 0

private theorem mem_put' {id : ID} {e x : Entry} : ∀ {es}, x ∈ put id e es → x = e ∨ x ∈ es
  | [], hx => by simp [put] at hx
  | y :: ys, hx => by
    by_cases key : y.id = id
    · simp only [put, ite_eq_left key, List.mem_cons] at hx
      rcases hx with rfl | hx
      · exact .inl rfl
      · exact .inr (List.mem_cons_of_mem _ hx)
    · simp only [put, ite_eq_right key, List.mem_cons] at hx
      rcases hx with rfl | hx
      · exact .inr (List.mem_cons_self)
      · rcases mem_put' hx with rfl | hx
        · exact .inl rfl
        · exact .inr (List.mem_cons_of_mem _ hx)

private theorem normalRetryPoints_put {t : Table} {e : Entry} {id : ID}
    (h : NormalRetryPoints t) (he : e.id.kind ≠ TechnicalReadBound → e.retryPoint = 0) :
    NormalRetryPoints { t with entries := put id e t.entries } := by
  intro x hx hk
  rcases mem_put' hx with rfl | hx
  · exact he hk
  · exact h x hx hk

private theorem find_mem' {id : ID} {e : Entry} : ∀ {es}, find? id es = some e → e ∈ es
  | [], hx => by simp [find?] at hx
  | x :: xs, hx => by
    by_cases key : x.id = id
    · have eq : x = e := by simpa [find?, key] using hx
      exact List.mem_cons.mpr (.inl eq.symm)
    · exact List.mem_cons_of_mem _ (find_mem' (by simpa [find?, key] using hx : find? id xs = some e))

private theorem removeAll_mem' (id : ID) {e : Entry} :
    ∀ {es}, e ∈ removeAll id es → e ∈ es
  | [], hx => by simp [removeAll] at hx
  | x :: xs, hx => by
    by_cases key : x.id = id
    · exact List.mem_cons_of_mem _ (removeAll_mem' id (by simpa [removeAll, key] using hx))
    · simp only [removeAll, ite_eq_right key, List.mem_cons] at hx
      rcases hx with rfl | hx
      · exact List.mem_cons_self
      · exact List.mem_cons_of_mem _ (removeAll_mem' id hx)

private theorem normalRetryPoints_prune (t : Table) (id : ID) (h : NormalRetryPoints t) :
    NormalRetryPoints (prune t id).1 := by
  unfold prune
  dsimp only
  split <;> exact fun x hx hk => h x (removeAll_mem' id hx) hk

private theorem normalRetryPoints_open (l : Limits) (t : Table) (at_ : Time) (o : Core.Open)
    (h : NormalRetryPoints t) : NormalRetryPoints (stepOpen l t at_ o).1 := by
  unfold stepOpen
  split
  · dsimp only
    split
    · exact h
    · have added : NormalRetryPoints { t with entries :=
        t.entries ++ [newEntry l at_ (if o.until = 0 then at_ + (l.work o.workLimit).1 else o.until) o] } := by
        intro x hx hk
        rcases List.mem_append.mp hx with hx | hx
        · exact h x hx hk
        · simp only [List.mem_singleton] at hx
          subst x
          rfl
      split <;> exact added
  · exact h

private theorem normalRetryPoints_point (t : Table) (at_ : Time) (id : ID) (p : String)
    (h : NormalRetryPoints t) : NormalRetryPoints (stepPoint t at_ id p).1 := by
  unfold stepPoint
  split
  · rename_i e he
    have hold := h e (find_mem' he)
    split
    · exact h
    · split
      · exact normalRetryPoints_put h hold
      · split
        · exact normalRetryPoints_put h hold
        · split
          · have next : NormalRetryPoints (nextOutage t) := by
              unfold nextOutage
              split <;> exact h
            exact normalRetryPoints_put next hold
          · exact h
  · exact h

/-- Every event preserves the zero retry point of a normal entry. -/
theorem normal_retry_points_step (l : Limits) (t : Table) (e : TableEvent)
    (h : NormalRetryPoints t) : NormalRetryPoints (stepTable l t e).1 := by
  unfold stepTable
  split
  · exact normalRetryPoints_open l t _ _ h
  · split
    · unfold stepClose stepUnheld
      split
      · exact h
      · split
        · exact normalRetryPoints_prune t _ h
        · split <;> exact h
    · split
      · unfold stepMoot stepUnheld
        split
        · split
          · exact normalRetryPoints_prune t _ h
          · split <;> exact h
        · exact h
      · split
        · exact normalRetryPoints_point t _ _ _ h
        · split
          · unfold stepOwnerCheck
            split
            · exact h
            · split
              · rename_i x hx
                split
                · exact normalRetryPoints_put h (h x (find_mem' hx))
                · exact h
              · exact h
          · split
            · unfold stepRetryWork
              split
              · exact h
              · rename_i kind
                split
                · rename_i x hx
                  split
                  · apply normalRetryPoints_put h
                    intro normal
                    have eq : e.ref.kind = TechnicalReadBound := Classical.byContradiction kind
                    exact (normal ((congrArg ID.kind (find_id hx)).trans eq)).elim
                  · exact h
                · exact h
            · exact h

theorem normal_retry_points_reachable (l : Limits) (events : List TableEvent) :
    NormalRetryPoints (events.foldl (fun t e => (stepTable l t e).1) Table.empty) := by
  suffices ∀ t, NormalRetryPoints t →
      NormalRetryPoints (events.foldl (fun t e => (stepTable l t e).1) t) from
    this Table.empty (by simp [NormalRetryPoints, Table.empty])
  induction events with
  | nil => exact fun _ h => h
  | cons e es ih => exact fun t h => ih _ (normal_retry_points_step l t e h)

namespace TechnicalReadWitness

private def fabricated : Entry :=
  { (default : Entry) with id := ⟨"step", "LEG-7/a/2/reviewer/1", 1⟩, workPoint := 1, retryPoint := 2 }

/-- A normal entry with a forged retry point is not reachable and may miss its original work point. -/
theorem fabricated_retry_point_is_excluded :
    let t := { Table.empty with entries := [fabricated] }
    ¬ NormalRetryPoints t ∧ (stepPoint t 1 fabricated.id pointWork).2 = [] := by
  constructor
  · intro h
    have bad := h fabricated (by simp) (by decide)
    exact (by decide : (2 : Int64) ≠ 0) bad
  · decide

/-- Unrecognized kinds are still normal when the standalone table accepts their open. -/
theorem standalone_unknown_kind_is_normal :
    let e := openEvent 200 ⟨"external", "LEG-7/example", 1, "owner", DeliverBound, 0⟩
    let out := stepTable defaultLimits Table.empty e
    out.2.map (·.point) = [pointWork, pointAlert, pointOutage] ∧
    out.1.entries.map (·.retryPoint) = [0] := by
  decide +kernel

end TechnicalReadWitness

end Daemon
