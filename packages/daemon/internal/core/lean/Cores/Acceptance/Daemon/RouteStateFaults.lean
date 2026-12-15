import Cores.Daemon.WorkflowProofs

/-!
# Acceptance defect: three wrong routed tables that every routed statement accepts

Each route below satisfies all six registered routed statements (`WorkflowCreated`, `WorkflowKept`,
`WorkflowOwnerTold`, `WorkflowOutageHolds`, `WorkflowNoticeKept`, `WorkflowNoticeCarried`), and each
has a concrete sequence where it breaks R7 or R14.

- `forgetRoute`: a restart takes every entry out of its outage item and closes the item.
  `WorkflowOutageHolds` checks membership only in the step of the outage point and has no item-end
  clause; the routed step has no `deadline_met`. `forget_route_loses_item`: the delivering obligation
  joins item 1 at its outage point, and after a restart it is open in no item.
- `shiftRoute`: an entry the step makes gets its deadline, controller point and outage point
  1,000,000 ms later than R7's. `WorkflowCreated`'s `MadeBy` fixes only the creation time, the owner
  and the work point. `shift_route_misses_outage`: the planner's pass makes the implementer's entry
  with deadline 4890200 in place of 3890200, and the outage point event the step asked for leaves it
  in no outage item.
- `carryAny`: a runner's `notice_carried` removes the entry it names, told or not. `WorkflowKept`
  allows any `notice_carried` of an entry to remove it, where the table's `PermittedEnd` requires a
  notice kind or a sent owner or controller notice. `carry_any_removes_untold`: the delivering
  obligation, whose owner and controller were never told, leaves the table.
-/

namespace AcceptDaemon.RouteState

open Daemon Core Daemon.WorkflowWitness

theorem find?_map (g : Entry → Entry) (hg : ∀ x, (g x).id = x.id) (id : ID) :
    ∀ es : List Entry, find? id (es.map g) = (find? id es).map g
  | [] => rfl
  | e :: es => by
    simp only [List.map_cons, find?, hg]
    split
    · rfl
    · exact find?_map g hg id es

theorem fixed_parts {x y : Entry} (h : y.fixed = x.fixed) :
    y.id = x.id ∧ y.owner = x.owner ∧ y.created = x.created ∧ y.workPoint = x.workPoint := by
  simp only [Entry.fixed, Prod.mk.injEq] at h
  exact ⟨h.1, h.2.1, h.2.2.1, h.2.2.2.1⟩

theorem madeBy_of {l : Limits} {s : WorkflowState} {e : WorkflowEvent} {id : ID} {x y : Entry}
    (h : MadeBy l s e id x) (hf : y.fixed = x.fixed) : MadeBy l s e id y := by
  obtain ⟨-, ho, hc, hw⟩ := fixed_parts hf
  obtain ⟨ha, hc', ho', hk⟩ := h
  refine ⟨ha, hc ▸ hc', ho ▸ ho', ?_⟩
  rw [hw]
  exact hk

/-- What all three proofs need of a route: its effects, its Highest and, up to a map that keeps
each entry's fixed fields, its entries are `stepWorkflow`'s. -/
structure Mapped (R : RouteFn) (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : Prop where
  snd : (R l s e).2 = (stepWorkflow l s e).2
  highest : (R l s e).1.table.highest = (stepWorkflow l s e).1.table.highest
  find : ∃ g : Entry → Entry, (∀ x, (g x).id = x.id) ∧
    (∀ id x, find? id s.table.entries = some x → ∀ y, find? id (stepWorkflow l s e).1.table.entries = some y →
      (g y).fixed = y.fixed) ∧
    (∀ id y, find? id s.table.entries = none → find? id (stepWorkflow l s e).1.table.entries = some y →
      MadeBy l s e id y → MadeBy l s e id (g y)) ∧
    ∀ id, find? id (R l s e).1.table.entries = (find? id (stepWorkflow l s e).1.table.entries).map g

theorem mapped_created (R : RouteFn) (h : ∀ l s e, Mapped R l s e) : WorkflowCreated R := by
  intro l s e
  obtain ⟨hsnd, hhi, g, hgid, -, hmade, hfind⟩ := h l s e
  obtain ⟨c1, c2, c3, c4⟩ := workflow_obligation_created l s e
  refine ⟨by rw [hsnd]; exact c1, by rw [hhi]; exact c2, ?_, ?_⟩
  · intro hinv id x hx hn
    rw [hfind] at hx
    cases hy : find? id (stepWorkflow l s e).1.table.entries with
    | none => rw [hy] at hx; cases hx
    | some y =>
      rw [hy] at hx
      simp only [Option.map_some, Option.some.injEq] at hx
      subst hx
      exact hmade id y hn hy (c3 hinv id y hy hn)
  · intro hinv f hf hk ha hone
    rcases c4 hinv f hf hk ha hone with ⟨y, hy, hm⟩ | hend
    · refine Or.inl ⟨g y, by rw [hfind, hy]; rfl, ?_⟩
      exact hmade _ y (not_held_of_above s.table hinv _ ha) hy hm
    · exact Or.inr hend

theorem mapped_kept (R : RouteFn) (h : ∀ l s e, Mapped R l s e) : WorkflowKept R := by
  intro l s e hinv id x hx
  obtain ⟨-, hhi, g, -, hfix, -, hfind⟩ := h l s e
  obtain ⟨k1, k2⟩ := workflow_obligation_kept l s e hinv id x hx
  refine ⟨?_, ?_⟩
  · intro hend
    obtain ⟨hn, hh⟩ := k1 hend
    refine ⟨by rw [hfind, hn]; rfl, ?_⟩
    rw [hhi]
    exact hh
  · rcases k2 with ⟨y, hy, hyf⟩ | hend | hc
    · refine Or.inl ⟨g y, by rw [hfind, hy]; rfl, ?_⟩
      rw [hfix id x hx y hy]
      exact hyf
    · exact Or.inr (Or.inl hend)
    · exact Or.inr (Or.inr hc)

theorem mapped_owner_told (R : RouteFn) (h : ∀ l s e, Mapped R l s e) : WorkflowOwnerTold R := by
  intro l s e
  rw [(h l s e).snd]
  exact workflow_owner_told_at_check l s e

theorem mapped_notice_kept (R : RouteFn) (h : ∀ l s e, Mapped R l s e) : WorkflowNoticeKept R := by
  intro l s e id x hinv hn hx
  obtain ⟨-, -, g, -, hfix, -, hfind⟩ := h l s e
  rcases workflow_notice_kept l s e id x hinv hn hx with ⟨y, hy, hyf⟩ | hc | hm
  · refine Or.inl ⟨g y, by rw [hfind, hy]; rfl, ?_⟩
    rw [hfix id x hx y hy]
    exact hyf
  · exact Or.inr (Or.inl hc)
  · exact Or.inr (Or.inr hm)

theorem mapped_notice_carried (R : RouteFn) (h : ∀ l s e, Mapped R l s e) : WorkflowNoticeCarried R := by
  intro l s at_ id x hn hx
  obtain ⟨-, -, g, -, -, -, hfind⟩ := h l s (workflowTableEvent (noticeCarriedEvent at_ id))
  rw [hfind, workflow_notice_carried l s at_ id x hn hx]
  rfl

/-! ## `forgetRoute`: a restart forgets the outage item -/

def clearEntry (x : Entry) : Entry := { x with outage := 0 }

def clearTable (t : Table) : Table := { t with outage := 0, entries := t.entries.map clearEntry }

def isRestart (e : WorkflowEvent) : Prop := e.part = partTable ∧ e.table.kind = "restart"

instance (e : WorkflowEvent) : Decidable (isRestart e) := by unfold isRestart; infer_instance

def forgetRoute (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if isRestart e then
    ({ (stepWorkflow l s e).1 with table := clearTable (stepWorkflow l s e).1.table }, (stepWorkflow l s e).2)
  else stepWorkflow l s e

theorem forget_mapped (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : Mapped forgetRoute l s e := by
  by_cases hr : isRestart e
  · refine ⟨by simp [forgetRoute, hr], by simp [forgetRoute, hr, clearTable], clearEntry, fun _ => rfl,
      fun _ _ _ _ _ => rfl, fun _ y _ _ hm => madeBy_of hm rfl, fun id => ?_⟩
    simp only [forgetRoute, hr, ite_true, clearTable]
    exact find?_map clearEntry (fun _ => rfl) id _
  · refine ⟨by simp [forgetRoute, hr], by simp [forgetRoute, hr], id, fun _ => rfl,
      fun _ _ _ _ _ => rfl, fun _ _ _ _ hm => hm, fun i => ?_⟩
    simp [forgetRoute, hr]

theorem forget_outage_holds : WorkflowOutageHolds forgetRoute := by
  intro l s e hinv
  by_cases hr : isRestart e
  · refine ⟨?_, ?_⟩
    · intro y hy h0
      simp only [forgetRoute, hr, ite_true, clearTable, List.mem_map] at hy
      obtain ⟨z, -, rfl⟩ := hy
      exact absurd rfl h0
    · intro x hp hk
      exact absurd hk (by rw [hr.2]; decide)
  · simp only [forgetRoute, hr, ite_false]
    exact workflow_outage_item_holds l s e hinv

theorem forgetRoute_satisfies_all :
    WorkflowCreated forgetRoute ∧ WorkflowKept forgetRoute ∧ WorkflowOwnerTold forgetRoute ∧
      WorkflowOutageHolds forgetRoute ∧ WorkflowNoticeKept forgetRoute ∧
      WorkflowNoticeCarried forgetRoute :=
  ⟨mapped_created _ forget_mapped, mapped_kept _ forget_mapped, mapped_owner_told _ forget_mapped,
   forget_outage_holds, mapped_notice_kept _ forget_mapped, mapped_notice_carried _ forget_mapped⟩

def restartAfter : WorkflowEvent := workflowTableEvent (restartEvent 3880200)

def joined : WorkflowState := (stepWorkflow defaultLimits delivering outageDue).1

theorem forget_route_loses_item :
    (find? owedID joined.table.entries).map (·.outage) = some 1 ∧
    (find? owedID (stepWorkflow defaultLimits joined restartAfter).1.table.entries).map (·.outage) =
      some 1 ∧
    (find? owedID (forgetRoute defaultLimits joined restartAfter).1.table.entries).map (·.outage) =
      some 0 := by
  decide

/-! ## `shiftRoute`: a new entry's deadline and points are not R7's -/

def shift (s : WorkflowState) (x : Entry) : Entry :=
  if (find? x.id s.table.entries).isSome then x
  else { x with deadline := x.deadline + 1000000, controllerPoint := x.controllerPoint + 1000000,
                outagePoint := x.outagePoint + 1000000 }

def shiftRoute (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  ({ (stepWorkflow l s e).1 with table := { (stepWorkflow l s e).1.table with
      entries := (stepWorkflow l s e).1.table.entries.map (shift s) } }, (stepWorkflow l s e).2)

theorem shift_id (s : WorkflowState) (x : Entry) : (shift s x).id = x.id := by
  unfold shift; split <;> rfl

theorem shift_parts (s : WorkflowState) (x : Entry) :
    (shift s x).owner = x.owner ∧ (shift s x).created = x.created ∧
      (shift s x).workPoint = x.workPoint ∧ (shift s x).outage = x.outage := by
  unfold shift; split <;> exact ⟨rfl, rfl, rfl, rfl⟩

theorem shift_held (s : WorkflowState) (id : ID) (x y : Entry) (hx : find? id s.table.entries = some x)
    (hy : y.id = id) : shift s y = y := by
  simp [shift, hy, hx]

theorem shift_mapped (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : Mapped shiftRoute l s e := by
  refine ⟨rfl, rfl, shift s, shift_id s, ?_, ?_, fun id => find?_map (shift s) (shift_id s) id _⟩
  · intro id x hx y hy
    rw [shift_held s id x y hx (find?_id hy)]
  · intro id y _ _ hm
    obtain ⟨ho, hc, hw, -⟩ := shift_parts s y
    obtain ⟨ha, hc', ho', hk⟩ := hm
    refine ⟨ha, hc.symm ▸ hc', ho.symm ▸ ho', ?_⟩
    rw [hw]
    exact hk

theorem shift_outage_holds : WorkflowOutageHolds shiftRoute := by
  intro l s e hinv
  obtain ⟨o1, o2⟩ := workflow_outage_item_holds l s e hinv
  refine ⟨?_, ?_⟩
  · intro y hy h0
    simp only [shiftRoute, List.mem_map] at hy
    obtain ⟨z, hz, rfl⟩ := hy
    rw [(shift_parts s z).2.2.2] at h0 ⊢
    exact o1 z hz h0
  · intro x hp hk hpo hx hat
    obtain ⟨y, hy, hyf, hy0, hyo⟩ := o2 x hp hk hpo hx hat
    refine ⟨y, ?_, hyf, hy0, hyo⟩
    simp only [shiftRoute]
    rw [find?_map (shift s) (shift_id s), hy]
    simp only [Option.map_some, shift_held s e.table.ref x y hx (find?_id hy)]

theorem shiftRoute_satisfies_all :
    WorkflowCreated shiftRoute ∧ WorkflowKept shiftRoute ∧ WorkflowOwnerTold shiftRoute ∧
      WorkflowOutageHolds shiftRoute ∧ WorkflowNoticeKept shiftRoute ∧
      WorkflowNoticeCarried shiftRoute :=
  ⟨mapped_created _ shift_mapped, mapped_kept _ shift_mapped, mapped_owner_told _ shift_mapped,
   shift_outage_holds, mapped_notice_kept _ shift_mapped, mapped_notice_carried _ shift_mapped⟩

def newRef : ID := ((stepWorkflow defaultLimits opening passed).1.table.entries.headD default).id

def shifted : WorkflowState := (shiftRoute defaultLimits opening passed).1

/-- The outage point the step asked for when it made the entry. -/
def askedOutageAt : Time :=
  (((stepWorkflow defaultLimits opening passed).2.filter fun f =>
    f.part == partTable && f.table.kind == "ask_point" && f.table.point == pointOutage).headD default).table.at_

def outageAsked : WorkflowEvent := workflowTableEvent (pointEvent askedOutageAt newRef pointOutage)

theorem shift_route_misses_outage :
    askedOutageAt = 3880200 ∧
    (find? newRef (stepWorkflow defaultLimits opening passed).1.table.entries).map (·.deadline) =
      some 3890200 ∧
    (find? newRef shifted.table.entries).map (·.deadline) = some 4890200 ∧
    (shiftRoute defaultLimits opening passed).2 = (stepWorkflow defaultLimits opening passed).2 ∧
    (find? newRef (shiftRoute defaultLimits shifted outageAsked).1.table.entries).map (·.outage) =
      some 0 ∧
    (find? newRef (stepWorkflow defaultLimits (stepWorkflow defaultLimits opening passed).1
      outageAsked).1.table.entries).map (·.outage) = some 1 := by
  decide

/-! ## `carryAny`: a runner's carry removes an untold entry -/

def isCarry (e : WorkflowEvent) : Prop := e.part = partTable ∧ e.table.kind = "notice_carried"

instance (e : WorkflowEvent) : Decidable (isCarry e) := by unfold isCarry; infer_instance

def carryAny (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if isCarry e then
    ({ s with table := (prune s.table e.table.ref).1 }, (prune s.table e.table.ref).2.map ofTable)
  else stepWorkflow l s e

theorem answer_carry (s : WorkflowState) (e : WorkflowEvent) (h : isCarry e) : answer s e = [] := by
  apply answer_none
  · rw [h.1]; exact partTable_ne
  · rintro ⟨-, hr⟩
    have := ((reachesWork_iff s.table e.table).1 hr).1
    rw [h.2] at this
    exact absurd this (by decide)

theorem prune_inv (t : Table) (id : ID) (hinv : OutageInv t) : OutageInv (prune t id).1 := by
  intro y hy h0
  rw [prune_entries] at hy
  have hy' := mem_removeAll hy
  rcases prune_outage t id with ho | ⟨-, hany⟩
  · rw [ho]
    exact hinv y hy' h0
  · exact absurd (hinv y hy' h0) (anyIn_false hany y hy)

theorem carryAny_satisfies_all :
    WorkflowCreated carryAny ∧ WorkflowKept carryAny ∧ WorkflowOwnerTold carryAny ∧
      WorkflowOutageHolds carryAny ∧ WorkflowNoticeKept carryAny ∧ WorkflowNoticeCarried carryAny := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro l s e
    by_cases hc : isCarry e
    · simp only [carryAny, hc, ite_true, answer_carry s e hc]
      refine ⟨?_, by simp, ?_, by simp⟩
      · intro f hf _
        obtain ⟨a, ha, rfl⟩ := List.mem_map.mp hf
        rw [show (ofTable a).table = a from rfl, prune_effects s.table e.table.ref a ha]
        decide
      · intro _ id x hx hn
        exfalso
        rw [prune_entries] at hx
        by_cases hid : e.table.ref = id
        · rw [hid, find?_removeAll_same] at hx; cases hx
        · rw [find?_removeAll_other hid, hn] at hx; cases hx
    · simp only [carryAny, hc, ite_false]
      exact workflow_obligation_created l s e
  · intro l s e hinv id x hx
    by_cases hc : isCarry e
    · simp only [carryAny, hc, ite_true]
      refine ⟨fun ⟨f, hf, _⟩ => (by rw [answer_carry s e hc] at hf; cases hf), ?_⟩
      by_cases hid : e.table.ref = id
      · exact Or.inr (Or.inr ⟨hc.1, hc.2, hid⟩)
      · refine Or.inl ⟨x, ?_, rfl⟩
        rw [prune_entries, find?_removeAll_other hid, hx]
    · simp only [carryAny, hc, ite_false]
      exact workflow_obligation_kept l s e hinv id x hx
  · intro l s e
    by_cases hc : isCarry e
    · simp only [carryAny, hc, ite_true]
      refine ⟨fun _ _ hk => absurd hk (by rw [hc.2]; decide), ?_⟩
      intro f hf _ hk
      obtain ⟨a, ha, rfl⟩ := List.mem_map.mp hf
      rw [show (ofTable a).table = a from rfl, prune_effects s.table e.table.ref a ha] at hk
      exact absurd hk (by decide)
    · simp only [carryAny, hc, ite_false]
      exact workflow_owner_told_at_check l s e
  · intro l s e hinv
    by_cases hc : isCarry e
    · simp only [carryAny, hc, ite_true]
      exact ⟨prune_inv s.table e.table.ref hinv, fun _ _ hk => absurd hk (by rw [hc.2]; decide)⟩
    · simp only [carryAny, hc, ite_false]
      exact workflow_outage_item_holds l s e hinv
  · intro l s e id x hinv hn hx
    by_cases hc : isCarry e
    · simp only [carryAny, hc, ite_true]
      by_cases hid : e.table.ref = id
      · exact Or.inr (Or.inl ⟨hc.1, hc.2, hid⟩)
      · refine Or.inl ⟨x, ?_, rfl⟩
        rw [prune_entries, find?_removeAll_other hid, hx]
    · simp only [carryAny, hc, ite_false]
      exact workflow_notice_kept l s e id x hinv hn hx
  · intro l s at_ id x _ _
    have hc : isCarry (workflowTableEvent (noticeCarriedEvent at_ id)) := ⟨rfl, rfl⟩
    simp only [carryAny, hc, ite_true, prune_entries]
    exact find?_removeAll_same id _

def untoldCarry : WorkflowEvent := workflowTableEvent (noticeCarriedEvent 130000 owedID)

theorem carry_any_removes_untold :
    owedID.kind ≠ noticeKind ∧
    (find? owedID delivering.table.entries).map (fun x => (x.ownerTold, x.controllerTold)) =
      some (false, false) ∧
    (find? owedID (stepWorkflow defaultLimits delivering untoldCarry).1.table.entries).isSome = true ∧
    find? owedID (carryAny defaultLimits delivering untoldCarry).1.table.entries = none := by
  decide

#print axioms forgetRoute_satisfies_all
#print axioms forget_route_loses_item
#print axioms shiftRoute_satisfies_all
#print axioms shift_route_misses_outage
#print axioms carryAny_satisfies_all
#print axioms carry_any_removes_untold

end AcceptDaemon.RouteState
