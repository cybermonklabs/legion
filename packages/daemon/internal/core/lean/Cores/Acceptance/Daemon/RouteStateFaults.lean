import Cores.Daemon.WorkflowProofs
import Cores.Daemon.Faults.RouteForget
import Cores.Daemon.Faults.RouteShift
import Cores.Daemon.Faults.RouteCarryAny

/-!
# Acceptance defect: three wrong routed tables that every routed statement accepted

At the head under review each route below satisfied all six registered routed statements
(`WorkflowCreated`, `WorkflowKept`, `WorkflowOwnerTold`, `WorkflowOutageHolds`, `WorkflowNoticeKept`,
`WorkflowNoticeCarried`), and each has a concrete sequence where it breaks R7 or R14.

- `forgetRoute`: a restart takes every entry out of its outage item and closes the item.
  `forget_route_loses_item`: the delivering obligation joins item 1 at its outage point, and after
  a restart it is open in no item.
- `shiftRoute`: an entry the step makes gets its deadline, controller point and outage point
  1,000,000 ms later than R7's. `shift_route_misses_outage`: the planner's pass makes the
  implementer's entry with deadline 4890200 in place of 3890200, and the outage point event the step
  asked for leaves it in no outage item.
- `carryAny`: a runner's `notice_carried` removes the entry it names, told or not.
  `carry_any_removes_untold`: the delivering obligation, whose owner and controller were never
  told, leaves the table.

Each claim the strengthened statements no longer accept is restated as its negation:
`forgetRoute_rejected` (by `WorkflowOutageHolds`; `WorkflowKept` too), `shiftRoute_rejected` (by
`WorkflowCreated`'s deadline and points), `carryAny_rejected` (by `WorkflowKept`'s carry rule),
`mapped_not_kept` and `shift_not_mapped`. Each route is the registered planted fault of
`Faults/RouteForget.lean`, `Faults/RouteShift.lean` or `Faults/RouteCarryAny.lean`. The claims that
still hold keep their statements: `madeBy_of`, `mapped_created`, `mapped_owner_told`,
`forget_mapped` and `shift_outage_holds` (a shifted deadline breaks no outage rule;
`WorkflowCreated` rejects it). The decision of 2026-12-15 replaced `WorkflowNoticeKept` and
`WorkflowNoticeCarried` by `WorkflowNoNotice` (the route opens no notice obligation), so
`mapped_notice_kept` and `mapped_notice_carried` became `mapped_no_notice`, and the conjunctions
below read `WorkflowNoNotice` where the two stood.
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
  simp only [Entry.fixed, Prod.mk.injEq] at hf
  obtain ⟨-, ho, hc, hw, hcp, hop, hd⟩ := hf
  obtain ⟨ha, hc', ho', hk, hd', hcp', hop'⟩ := h
  refine ⟨ha, hc.trans hc', ho.trans ho', by rw [hw]; exact hk, ?_, ?_, ?_⟩
  · rw [hd, hw]; exact hd'
  · rw [hcp, hd]; exact hcp'
  · rw [hop, hd]; exact hop'

/-- Two entries made by the same step for the same identity have the same points. -/
theorem madeBy_points {l : Limits} {s : WorkflowState} {e : WorkflowEvent} {id : ID} {x y : Entry}
    (hx : MadeBy l s e id x) (hy : MadeBy l s e id y) :
    y.workPoint = x.workPoint ∧ y.controllerPoint = x.controllerPoint ∧
      y.outagePoint = x.outagePoint := by
  obtain ⟨-, -, -, kx, dx, cx, ox⟩ := hx
  obtain ⟨-, -, -, ky, dy, cy, oy⟩ := hy
  have hw : y.workPoint = x.workPoint := by
    rcases kx with h1 | h1 <;> rcases ky with h2 | h2
    · rw [h1.2, h2.2]
    · exact absurd (h1.1.symm.trans h2.1) (by decide)
    · exact absurd (h1.1.symm.trans h2.1) (by decide)
    · rw [h1.2, h2.2]
  have hd : y.deadline = x.deadline := by rw [dx, dy, hw]
  exact ⟨hw, by rw [cx, cy, hd], by rw [ox, oy, hd]⟩

/-- What all three proofs needed of a route: its effects, its Highest and, up to a map that keeps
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
  obtain ⟨c1, c2, c3, c4, c5, c6⟩ := workflow_obligation_created l s e
  refine ⟨by rw [hsnd]; exact c1, by rw [hhi]; exact c2, ?_, ?_, by rw [hsnd]; exact c5, ?_⟩
  · intro hinv id x hx hn
    rw [hfind] at hx
    cases hy : find? id (stepWorkflow l s e).1.table.entries with
    | none => rw [hy] at hx; cases hx
    | some y =>
      rw [hy] at hx
      simp only [Option.map_some, Option.some.injEq] at hx
      subst hx
      obtain ⟨hm, hask⟩ := c3 hinv id y hy hn
      have hm' := hmade id y hn hy hm
      refine ⟨hm', ?_⟩
      rw [hsnd]
      obtain ⟨hw, hc, ho⟩ := madeBy_points hm hm'
      intro p hp
      have hp' : p ∈ [(pointWork, y.workPoint), (pointController, y.controllerPoint),
          (pointOutage, y.outagePoint)] := by
        rw [← hw, ← hc, ← ho]; exact hp
      obtain ⟨f, hf, h1, h2, h3, h4, h5⟩ := hask p hp'
      exact ⟨f, hf, h1, h2, h3.trans (hgid y).symm, h4, h5⟩
  · intro hinv f hf hk hn ha hone
    rcases c4 hinv f hf hk hn ha hone with ⟨y, hy, hm⟩ | hend
    · refine Or.inl ⟨g y, by rw [hfind, hy]; rfl, ?_⟩
      exact hmade _ y (not_held_of_above s.table hinv _ ha) hy hm
    · exact Or.inr hend
  · intro f hf hk hn
    obtain ⟨hh, hnone⟩ := c6 f hf hk hn
    refine ⟨by rw [hhi]; exact hh, fun hs => ?_⟩
    rw [hfind, hnone hs]
    rfl

theorem mapped_owner_told (R : RouteFn) (h : ∀ l s e, Mapped R l s e) : WorkflowOwnerTold R := by
  intro l s e
  rw [(h l s e).snd]
  exact workflow_owner_told_at_check l s e

theorem mapped_no_notice (R : RouteFn) (h : ∀ l s e, Mapped R l s e) : WorkflowNoNotice R := by
  intro l s e
  obtain ⟨-, -, g, hgid, -, -, hfind⟩ := h l s e
  obtain ⟨n1, n2⟩ := workflow_opens_no_notice l s e
  refine ⟨fun id x hx hn => ?_, fun hs x hx => ?_⟩
  · rw [hfind] at hx
    cases hy : find? id (stepWorkflow l s e).1.table.entries with
    | none => rw [hy] at hx; cases hx
    | some y =>
      rw [hy] at hx
      simp only [Option.map_some, Option.some.injEq] at hx
      subst hx
      rw [hgid]
      exact n1 id y hy hn
  · have hsome : find? x.id (R l s e).1.table.entries ≠ none := fun hn =>
      (find?_none_iff.mp hn) (List.mem_map.mpr ⟨x, hx, rfl⟩)
    rw [hfind] at hsome
    cases hy : find? x.id (stepWorkflow l s e).1.table.entries with
    | none => rw [hy] at hsome; exact absurd rfl hsome
    | some y =>
      rw [← find?_id hy]
      exact n2 hs y (find?_mem hy)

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

theorem forgetRoute_eq : forgetRoute = Daemon.Faults.RouteForget.forgetRoute := rfl

/-- The claim `forget_outage_holds`, negated. -/
theorem forget_outage_rejected : ¬ WorkflowOutageHolds forgetRoute := by
  rw [forgetRoute_eq]
  exact Daemon.Faults.RouteForget.forget_route_breaks_workflow_outage_item_holds

theorem forgetRoute_rejected :
    ¬ (WorkflowCreated forgetRoute ∧ WorkflowKept forgetRoute ∧ WorkflowOwnerTold forgetRoute ∧
      WorkflowOutageHolds forgetRoute ∧ WorkflowNoNotice forgetRoute) :=
  fun h => forget_outage_rejected h.2.2.2.1

/-- The claim `mapped_kept`, negated: `forgetRoute` keeps each entry's fixed fields and is rejected
by `WorkflowKept`, which keeps its outage item too. -/
theorem mapped_not_kept : ¬ ∀ R : RouteFn, (∀ l s e, Mapped R l s e) → WorkflowKept R := by
  intro h
  have hk := h forgetRoute forget_mapped
  rw [forgetRoute_eq] at hk
  exact Daemon.Faults.RouteForget.forget_route_breaks_workflow_obligation_kept hk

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

def newRef : ID := ((stepWorkflow defaultLimits opening passed).1.table.entries.headD default).id

/-- The claim `shift_mapped`, negated: a shifted new entry is not made with R7's deadline, so the
map no longer keeps `MadeBy`. -/
theorem shift_not_mapped : ¬ ∀ l s e, Mapped shiftRoute l s e := by
  intro h
  obtain ⟨-, -, g, -, -, hmade, hfind⟩ := h defaultLimits opening passed
  cases hy : find? newRef (stepWorkflow defaultLimits opening passed).1.table.entries with
  | none => exact absurd hy (by decide)
  | some y =>
    have hn : find? newRef opening.table.entries = none := by decide
    have hm := ((workflow_obligation_created defaultLimits opening passed).2.2.1 inv_empty newRef y hy hn).1
    obtain ⟨-, -, -, -, hd, -⟩ := hmade newRef y hn hy hm
    have hb : (find? newRef (shiftRoute defaultLimits opening passed).1.table.entries).map
        (fun x => (x.deadline, x.workPoint)) = some (4890200, 120200) := by decide
    rw [hfind, hy] at hb
    simp only [Option.map_some, Option.some.injEq, Prod.mk.injEq] at hb
    rw [hb.1, hb.2] at hd
    exact absurd hd (by decide)

theorem shift_outage_holds : WorkflowOutageHolds shiftRoute := by
  intro l s e hinv hoinv
  obtain ⟨o1, o2, o3, o4, o5, o6⟩ := workflow_outage_item_holds l s e hinv hoinv
  have hent : (shiftRoute l s e).1.table.entries =
      (stepWorkflow l s e).1.table.entries.map (shift s) := rfl
  have hout : (shiftRoute l s e).1.table.outage = (stepWorkflow l s e).1.table.outage := rfl
  have heff : (shiftRoute l s e).2 = (stepWorkflow l s e).2 := rfl
  have hfind : ∀ id, find? id (shiftRoute l s e).1.table.entries =
      (find? id (stepWorkflow l s e).1.table.entries).map (shift s) := fun id => by
    rw [hent]; exact find?_map (shift s) (shift_id s) id _
  have hmem : ∀ y ∈ (shiftRoute l s e).1.table.entries,
      ∃ z ∈ (stepWorkflow l s e).1.table.entries, y.outage = z.outage := by
    intro y hy
    rw [hent] at hy
    obtain ⟨z, hz, rfl⟩ := List.mem_map.mp hy
    exact ⟨z, hz, (shift_parts s z).2.2.2⟩
  refine ⟨?_, fun x hp hk hpo hx hat => ?_, fun f hf hfp hfk => ?_, fun id x hx h0 => ?_,
    fun f hf hfp hfk => ?_, fun h0 hin hnone => ?_⟩
  · intro y hy h0
    obtain ⟨z, hz, hyz⟩ := hmem y hy
    rw [hout, hyz]
    exact o1 z hz (hyz ▸ h0)
  · obtain ⟨⟨y, hy, hyf, hy0, hyo⟩, hj⟩ := o2 x hp hk hpo hx hat
    refine ⟨⟨y, ?_, hyf, hy0, by rw [hout]; exact hyo⟩, fun hx0 => ?_⟩
    · rw [hfind, hy]
      simp only [Option.map_some, shift_held s e.table.ref x y hx (find?_id hy)]
    · rw [heff, hout]; exact hj hx0
  · rw [heff] at hf; rw [hout]; exact o3 f hf hfp hfk
  · rcases o4 id x hx h0 with hn | ⟨x', hx', hxo⟩
    · exact Or.inl (by rw [hfind, hn]; rfl)
    · exact Or.inr ⟨shift s x', by rw [hfind, hx']; rfl, by rw [(shift_parts s x').2.2.2]; exact hxo⟩
  · rw [heff] at hf
    obtain ⟨h1, h2, h3, h4⟩ := o5 f hf hfp hfk
    refine ⟨h1, h2, by rw [hout]; exact h3, fun y hy => ?_⟩
    obtain ⟨z, hz, hyz⟩ := hmem y hy
    rw [hyz]; exact h4 z hz
  · rw [heff]
    refine o6 h0 hin fun z hz => ?_
    have := hnone (shift s z) (by rw [hent]; exact List.mem_map_of_mem hz)
    rwa [(shift_parts s z).2.2.2] at this

theorem shiftRoute_eq : shiftRoute = Daemon.Faults.RouteShift.shiftRoute := rfl

theorem shiftRoute_rejected :
    ¬ (WorkflowCreated shiftRoute ∧ WorkflowKept shiftRoute ∧ WorkflowOwnerTold shiftRoute ∧
      WorkflowOutageHolds shiftRoute ∧ WorkflowNoNotice shiftRoute) := by
  rintro ⟨h, -⟩
  rw [shiftRoute_eq] at h
  exact Daemon.Faults.RouteShift.shift_route_breaks_workflow_obligation_created h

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

theorem carryAny_eq : carryAny = Daemon.Faults.RouteCarryAny.carryAny := rfl

theorem carryAny_rejected :
    ¬ (WorkflowCreated carryAny ∧ WorkflowKept carryAny ∧ WorkflowOwnerTold carryAny ∧
      WorkflowOutageHolds carryAny ∧ WorkflowNoNotice carryAny) := by
  rintro ⟨-, h, -⟩
  rw [carryAny_eq] at h
  exact Daemon.Faults.RouteCarryAny.carry_any_breaks_workflow_obligation_kept h

def untoldCarry : WorkflowEvent := workflowTableEvent (noticeCarriedEvent 130000 owedID)

theorem carry_any_removes_untold :
    owedID.kind ≠ noticeKind ∧
    (find? owedID delivering.table.entries).map (fun x => (x.ownerTold, x.controllerTold)) =
      some (false, false) ∧
    (find? owedID (stepWorkflow defaultLimits delivering untoldCarry).1.table.entries).isSome = true ∧
    find? owedID (carryAny defaultLimits delivering untoldCarry).1.table.entries = none := by
  decide

/-- info: 'AcceptDaemon.RouteState.mapped_created' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mapped_created
/--
info: 'AcceptDaemon.RouteState.forgetRoute_rejected' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms forgetRoute_rejected
/-- info: 'AcceptDaemon.RouteState.mapped_not_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mapped_not_kept
/--
info: 'AcceptDaemon.RouteState.forget_route_loses_item' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms forget_route_loses_item
/-- info: 'AcceptDaemon.RouteState.shift_not_mapped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms shift_not_mapped
/--
info: 'AcceptDaemon.RouteState.shift_outage_holds' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms shift_outage_holds
/--
info: 'AcceptDaemon.RouteState.shiftRoute_rejected' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms shiftRoute_rejected
/--
info: 'AcceptDaemon.RouteState.shift_route_misses_outage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms shift_route_misses_outage
/--
info: 'AcceptDaemon.RouteState.carryAny_rejected' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms carryAny_rejected
/--
info: 'AcceptDaemon.RouteState.carry_any_removes_untold' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms carry_any_removes_untold
/-- info: 'AcceptDaemon.RouteState.find?_map' does not depend on any axioms -/
#guard_msgs in #print axioms find?_map
/-- info: 'AcceptDaemon.RouteState.fixed_parts' depends on axioms: [propext] -/
#guard_msgs in #print axioms fixed_parts
/-- info: 'AcceptDaemon.RouteState.madeBy_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms madeBy_of
/--
info: 'AcceptDaemon.RouteState.madeBy_points' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms madeBy_points
/--
info: 'AcceptDaemon.RouteState.mapped_owner_told' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms mapped_owner_told
/--
info: 'AcceptDaemon.RouteState.mapped_no_notice' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms mapped_no_notice
/--
info: 'AcceptDaemon.RouteState.forget_mapped' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms forget_mapped
/--
info: 'AcceptDaemon.RouteState.forgetRoute_eq' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms forgetRoute_eq
/--
info: 'AcceptDaemon.RouteState.forget_outage_rejected' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms forget_outage_rejected
/-- info: 'AcceptDaemon.RouteState.shift_id' does not depend on any axioms -/
#guard_msgs in #print axioms shift_id
/-- info: 'AcceptDaemon.RouteState.shift_parts' does not depend on any axioms -/
#guard_msgs in #print axioms shift_parts
/-- info: 'AcceptDaemon.RouteState.shift_held' depends on axioms: [propext] -/
#guard_msgs in #print axioms shift_held
/--
info: 'AcceptDaemon.RouteState.shiftRoute_eq' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms shiftRoute_eq
/--
info: 'AcceptDaemon.RouteState.answer_carry' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms answer_carry
/-- info: 'AcceptDaemon.RouteState.prune_inv' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms prune_inv
/--
info: 'AcceptDaemon.RouteState.carryAny_eq' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms carryAny_eq

end AcceptDaemon.RouteState
