import Engine.AdmissionRuleControls

/-!
# Decision 5 controls: the overdue child is owed by its parent's architect

Approved design v7 (Dispatch document version 19), decision 5: a slot belongs
to its issue until the issue leaves the working set, and when a child of a
running issue has waited for a slot past the admission limit, the daemon opens
one obligation of the parent's architect.

The rule taken out here is that daemon enqueue (`V7.Step.overdueChild`, cause
`childOverdue`). `MoveWith .dropsOverdueChildDuty` is the timed fleet relation
with that one rule removed: the native enqueue of a `childOverdue` key is not a
step, and the same event is still taken, under the native guard, with no
effect. Every other native step, and the Dispatch boundary observations of
`AdmissionControls`, are kept unchanged in both variants.

Each control starts from the empty fleet, reaches one concrete state `due` in
both variants, and shows: the original reaches a durable duty of the parent's
architect (Dispatch's `owed` record) that its live architect can decide; the
mutant fires the same enqueue with its guard holding, never records that duty on
any run from the empty fleet, and has an infinite run that fires the enqueue
forever while the child stays overdue and the slots stay held.
-/

namespace Engine.V7.TimedFleet.ParentCapacityControls

open Engine.V6

inductive Variant where
  | original | dropsOverdueChildDuty | dropsRefusedParentRearm | dropsChildFailureDuty
  deriving DecidableEq, Repr

/-- The removed rule: the daemon opening a decision 5 obligation for an overdue
    child. The repeated-failure obligation uses the other cause and is kept. -/
def removedRule : Event → Prop
  | .base (.engine (.enqueue key)) => key.cause = .childOverdue
  | _ => False

/-- The repeated-failure notice is separate from an overdue-child notice. -/
@[simp] def childFailureEnqueue : Event → Prop
  | .base (.engine (.enqueue key)) => key.cause = .childArchitectFailed
  | _ => False

/-- The gate a shared runner applies to native fleet steps: the mutant keeps
    every native event except the removed rule. -/
def Variant.keeps (variant : Variant) (e : Event) : Prop :=
  variant = .original ∨
    match variant, e with
    | .dropsRefusedParentRearm, .base (.engine (.rearmDuty _)) => False
    | .dropsRefusedParentRearm, _ => True
    | .dropsChildFailureDuty, e => ¬ childFailureEnqueue e
    | _, e => ¬ removedRule e

theorem childFailureKeepsExactlyOtherEvents (e : Event) :
    Variant.dropsChildFailureDuty.keeps e ↔ ¬ childFailureEnqueue e := by
  simp [Variant.keeps]

#print axioms childFailureKeepsExactlyOtherEvents

theorem originalKeeps (e : Event) : Variant.original.keeps e := Or.inl rfl

abbrev enqueueEvent (key : ParentDutyKey) : Event := .base (.engine (.enqueue key))

inductive MoveWith (variant : Variant) : State → Part → Event → State → Prop where
  | native {s t p e} (move : Step s p e t) (kept : variant.keeps e) : MoveWith variant s p e t
  | observed {s t e} (observation : AdmissionControls.DispatchObservation s e t) :
      MoveWith variant s .dispatch e t
  | dropsOverdueChildDuty (s t : State) (key : ParentDutyKey)
      (mutant : variant = .dropsOverdueChildDuty) (cause : key.cause = .childOverdue)
      (actual : Step s .daemon (enqueueEvent key) t) :
      MoveWith variant s .daemon (enqueueEvent key) s

theorem originalMoves {s t : State} {p : Part} {e : Event} (move : MoveWith .original s p e t) :
    Step s p e t ∨ (p = .dispatch ∧ AdmissionControls.DispatchObservation s e t) := by
  cases move with
  | native step _ => exact Or.inl step
  | observed observation => exact Or.inr ⟨rfl, observation⟩
  | dropsOverdueChildDuty _ _ mutant => cases mutant

structure Run (variant : Variant) where
  state : Nat → State
  owner : Nat → Part
  event : Nat → Event
  valid : ∀ n, MoveWith variant (state n) (owner n) (event n) (state (n + 1))

/-- Decision 5's premise on the timed clock: the parent is current and active,
    the child is still its child and unadmitted, and the child has been
    eligible for at least `limit`. -/
def overdueAt (s : State) (key : ParentDutyKey) (limit : Nat) : Prop :=
  key.cause = .childOverdue ∧ key.current s.fleet.engine.world ∧
    ∃ since, s.fleet.engine.eligibleSince key.child = some since ∧ since + limit ≤ s.now

def dutyAbsent (s : State) (key : ParentDutyKey) : Prop :=
  s.fleet.engine.pending key = none ∧ s.fleet.engine.owed key = none

abbrev commitEvent (key : ParentDutyKey) : Event := .base (.engine (.commit key))

/-- Weak fairness of decision 5's two handlers: the daemon's enqueue and
    Dispatch's commit, each taken if it stays enabled. -/
def Run.dutyFair {v : Variant} (run : Run v) (key : ParentDutyKey) : Prop :=
  (∀ n, (∀ m ≥ n, ∃ p t, MoveWith v (run.state m) p (enqueueEvent key) t) →
      ∃ m ≥ n, run.event m = enqueueEvent key) ∧
    (∀ n, (∀ m ≥ n, ∃ p t, MoveWith v (run.state m) p (commitEvent key) t) →
      ∃ m ≥ n, run.event m = commitEvent key)

/-- Decision 5 as a liveness property of a variant: on every run fair to its
    two handlers, a child that stays overdue from `n` on, whose obligation was
    not refused, gets a durable duty of its parent's architect. -/
def OwesUnderFairness (v : Variant) : Prop :=
  ∀ (run : Run v) (key : ParentDutyKey) (limit n : Nat), run.dutyFair key →
    (run.state n).fleet.engine.refused key = none → (∀ m ≥ n, overdueAt (run.state m) key limit) →
    key.episode = 0 → ∃ m ≥ n, ∃ duty, (run.state m).fleet.engine.owed key = some duty

/-! ## Without the rule, no decision 5 duty is ever recorded -/

private theorem coreKeepsAbsent {s t : V7.State} {p : Part} {a : V7.Action} (step : V7.Step s p a t)
    {key : ParentDutyKey} (cause : key.cause = .childOverdue)
    (kept : ∀ k, a = .enqueue k → k.cause ≠ .childOverdue)
    (absent : s.pending key = none ∧ s.owed key = none) :
    t.pending key = none ∧ t.owed key = none := by
  cases step <;> try exact absent
  case overdueChild k _ _ _ _ overdue _ _ _ _ _ _ => exact absurd overdue (kept k rfl)
  case reportRepeatedFailure k _ _ _ _ failed _ _ _ _ =>
    have different : key ≠ k := by
      intro same
      subst same
      rw [cause] at failed
      cases failed
    exact ⟨by simp [put, different, absent.1], absent.2⟩
  case commitDuty k _ sent _ _ _ | rearmDuty k _ sent _ _ _ =>
    have different : key ≠ k := by
      intro same
      subst same
      rw [absent.1] at sent
      cases sent
    exact ⟨absent.1, by simp [put, different, absent.2]⟩

private theorem fleetKeepsAbsent {s t : Fleet.State} {p : Part} {e : Fleet.Action}
    (move : Fleet.Step s p e t) {key : ParentDutyKey} (cause : key.cause = .childOverdue)
    (kept : ∀ k, e = .engine (.enqueue k) → k.cause ≠ .childOverdue)
    (absent : s.engine.pending key = none ∧ s.engine.owed key = none) :
    t.engine.pending key = none ∧ t.engine.owed key = none := by
  cases move with
  | engine _ _ _ step _ _ =>
    exact coreKeepsAbsent step cause (fun k same => kept k (congrArg Fleet.Action.engine same)) absent
  | admission => exact absent
  | work _ _ _ step allowed => cases step <;> first | exact absent | contradiction
  | terminal _ _ _ step allowed => cases step <;> first | exact absent | contradiction
  | releaseBegan | releaseFinished | clock => exact absent

private theorem projectKeeps {e : Event} (kept : ¬ removedRule e) :
    ∀ k, e.project = .engine (.enqueue k) → k.cause ≠ .childOverdue := by
  intro k projected
  cases e with
  | base a =>
    change a = _ at projected
    subst projected
    exact kept
  | _ => simp [Event.project] at projected

theorem keptStepKeepsAbsent {s t : State} {p : Part} {e : Event} (step : Step s p e t)
    (kept : ¬ removedRule e) {key : ParentDutyKey} (cause : key.cause = .childOverdue)
    (absent : dutyAbsent s key) : dutyAbsent t key :=
  fleetKeepsAbsent (projectsFleet step) cause (projectKeeps kept) absent

theorem mutantKeepsAbsent {s t : State} {p : Part} {e : Event}
    (move : MoveWith .dropsOverdueChildDuty s p e t) {key : ParentDutyKey}
    (cause : key.cause = .childOverdue) (absent : dutyAbsent s key) : dutyAbsent t key := by
  cases move with
  | native step kept => exact keptStepKeepsAbsent step (kept.resolve_left (by decide)) cause absent
  | observed observation => cases observation <;> exact absent
  | dropsOverdueChildDuty => exact absent

/-- With the rule taken out, no path from a state without the record ever
    records a decision 5 duty for that key, whatever the schedule. -/
theorem mutantNeverOwes {a b : State} (trace : Fleet.Path (MoveWith .dropsOverdueChildDuty) a b)
    {key : ParentDutyKey} (cause : key.cause = .childOverdue) (absent : dutyAbsent a key) :
    dutyAbsent b key := by
  induction trace with
  | initial => exact absent
  | next _ move ih => exact mutantKeepsAbsent move cause ih

/-- In the mutant the native enqueue is not a step: the event leaves the state
    unchanged. -/
theorem mutantEnqueueRecordsNothing {s t : State} {key : ParentDutyKey} (cause : key.cause = .childOverdue)
    (move : MoveWith .dropsOverdueChildDuty s .daemon (enqueueEvent key) t) : t = s := by
  cases move with
  | native _ kept => exact absurd cause (kept.resolve_left (by decide))
  | dropsOverdueChildDuty => rfl

/-- Lifting interface for a shared runner: a relation that admits every kept
    native step, the Dispatch boundary observations and the mutant's no-op
    enqueue admits every move of either variant. -/
theorem MoveWith.lift {v : Variant} {R : State → Part → Event → State → Prop}
    (native : ∀ {s t p e}, Step s p e t → v.keeps e → R s p e t)
    (observed : ∀ {s t e}, AdmissionControls.DispatchObservation s e t → R s .dispatch e t)
    (dropped : ∀ {s t} (key : ParentDutyKey), v = .dropsOverdueChildDuty → key.cause = .childOverdue →
      Step s .daemon (enqueueEvent key) t → R s .daemon (enqueueEvent key) s)
    {s t : State} {p : Part} {e : Event} (move : MoveWith v s p e t) : R s p e t := by
  cases move with
  | native step kept => exact native step kept
  | observed observation => exact observed observation
  | dropsOverdueChildDuty _ key mutant cause actual => exact dropped key mutant cause actual

theorem runNeverOwes (run : Run .dropsOverdueChildDuty) {key : ParentDutyKey} (cause : key.cause = .childOverdue)
    (absent : dutyAbsent (run.state 0) key) : ∀ n, dutyAbsent (run.state n) key := by
  intro n
  induction n with
  | zero => exact absent
  | succ n ih => exact mutantKeepsAbsent (run.valid n) cause ih

/-! ## With the rule, decision 5's liveness holds -/

private theorem putFresh {K V : Type} [DecidableEq K] {tab : Table K V} {i j : K} {v w : V}
    (present : tab i = some v) (fresh : tab j = none) : put tab j (some w) i = some v := by
  by_cases same : i = j
  · subst same
    rw [fresh] at present
    cases present
  · simpa [put, same] using present

private theorem movePendingPersists {v : Variant} {s t : State} {p : Part} {e : Event}
    (move : MoveWith v s p e t) {key : ParentDutyKey} {duty : ParentDuty}
    (pending : s.fleet.engine.pending key = some duty) : t.fleet.engine.pending key = some duty := by
  have core {a b : V7.State} {owner : Part} {act : V7.Action} (step : V7.Step a owner act b)
      (pending : a.pending key = some duty) : b.pending key = some duty := by
    cases step <;> first | exact pending | exact putFresh pending (by assumption)
  have fleet {a b : Fleet.State} {owner : Part} {act : Fleet.Action} (step : Fleet.Step a owner act b)
      (pending : a.engine.pending key = some duty) : b.engine.pending key = some duty := by
    cases step with
    | engine _ _ _ step _ _ => exact core step pending
    | admission => exact pending
    | work _ _ _ step _ => cases step <;> first | exact pending | contradiction
    | terminal _ _ _ step _ => cases step <;> first | exact pending | contradiction
    | releaseBegan | releaseFinished | clock => exact pending
  cases move with
  | native step _ => exact fleet (projectsFleet step) pending
  | observed observation => cases observation <;> exact pending
  | dropsOverdueChildDuty => exact pending

/-- Dispatch refuses a decision 5 request only for a stale key. -/
private theorem moveRefusedStays {v : Variant} {s t : State} {p : Part} {e : Event}
    (move : MoveWith v s p e t) {key : ParentDutyKey} (current : key.current s.fleet.engine.world)
    (unrefused : s.fleet.engine.refused key = none) : t.fleet.engine.refused key = none := by
  have core {a b : V7.State} {owner : Part} {act : V7.Action} (step : V7.Step a owner act b)
      (current : key.current a.world) (unrefused : a.refused key = none) : b.refused key = none := by
    cases step <;> try exact unrefused
    case refuseStaleDuty k _ _ stale _ _ =>
      have different : key ≠ k := by
        intro same
        subst same
        exact stale current
      simp [put, different, unrefused]
  have fleet {a b : Fleet.State} {owner : Part} {act : Fleet.Action} (step : Fleet.Step a owner act b)
      (current : key.current a.engine.world) (unrefused : a.engine.refused key = none) :
      b.engine.refused key = none := by
    cases step with
    | engine _ _ _ step _ _ => exact core step current unrefused
    | admission => exact unrefused
    | work _ _ _ step _ => cases step <;> first | exact unrefused | contradiction
    | terminal _ _ _ step _ => cases step <;> first | exact unrefused | contradiction
    | releaseBegan | releaseFinished | clock => exact unrefused
  cases move with
  | native step _ => exact fleet (projectsFleet step) current unrefused
  | observed observation => cases observation <;> exact unrefused
  | dropsOverdueChildDuty => exact unrefused

private theorem enqueueRecords {s t : State} {p : Part} {key : ParentDutyKey} (cause : key.cause = .childOverdue)
    (move : MoveWith .original s p (enqueueEvent key) t) : ∃ duty, t.fleet.engine.pending key = some duty := by
  have core {a b : V7.State} {owner : Part} (step : V7.Step a owner (.enqueue key) b) :
      (b.pending key).isSome := by
    cases step
    case overdueChild => simp [put]
    case reportRepeatedFailure =>
      exact absurd (cause.symm.trans ‹key.cause = .childArchitectFailed›) (by decide)
  cases move with
  | native step _ =>
    have projected : Fleet.Step s.fleet _ (.engine (.enqueue key)) t.fleet := projectsFleet step
    generalize t.fleet = after at projected ⊢
    cases projected with
    | engine _ _ _ step _ _ => exact Option.isSome_iff_exists.mp (core step)
  | observed observation => cases observation
  | dropsOverdueChildDuty _ _ mutant => cases mutant

private theorem commitRecords {s t : State} {p : Part} {key : ParentDutyKey}
    (move : MoveWith .original s p (commitEvent key) t) : ∃ duty, t.fleet.engine.owed key = some duty := by
  have core {a b : V7.State} {owner : Part} (step : V7.Step a owner (.commit key) b) : (b.owed key).isSome := by
    cases step
    simp [put]
  cases move with
  | native step _ =>
    have projected : Fleet.Step s.fleet _ (.engine (.commit key)) t.fleet := projectsFleet step
    generalize t.fleet = after at projected ⊢
    cases projected with
    | engine _ _ _ step _ _ => exact Option.isSome_iff_exists.mp (core step)
  | observed observation => cases observation

/-- In either variant Dispatch commits a decision 5 duty only from a recorded request. -/
private theorem commitNeedsRequest {v : Variant} {s t : State} {p : Part} {key : ParentDutyKey}
    (move : MoveWith v s p (commitEvent key) t) : (s.fleet.engine.pending key).isSome := by
  have core {a b : V7.State} {owner : Part} (step : V7.Step a owner (.commit key) b) : (a.pending key).isSome := by
    cases step
    exact Option.isSome_iff_exists.mpr ⟨_, ‹_›⟩
  cases move with
  | native step _ =>
    have projected : Fleet.Step s.fleet _ (.engine (.commit key)) t.fleet := projectsFleet step
    generalize t.fleet = after at projected
    cases projected with
    | engine _ _ _ step _ _ => exact core step
  | observed observation => cases observation

private theorem enqueueNeedsNoRequest {s t : State} {p : Part} {key : ParentDutyKey}
    (move : MoveWith .original s p (enqueueEvent key) t) : s.fleet.engine.pending key = none := by
  have core {a b : V7.State} {owner : Part} (step : V7.Step a owner (.enqueue key) b) : a.pending key = none := by
    cases step <;> assumption
  cases move with
  | native step _ =>
    have projected : Fleet.Step s.fleet _ (.engine (.enqueue key)) t.fleet := projectsFleet step
    generalize t.fleet = after at projected
    cases projected with
    | engine _ _ _ step _ _ => exact core step
  | observed observation => cases observation
  | dropsOverdueChildDuty _ _ mutant => cases mutant

private theorem commitNeedsUnowed {s t : State} {p : Part} {key : ParentDutyKey}
    (move : MoveWith .original s p (commitEvent key) t) : s.fleet.engine.owed key = none := by
  have core {a b : V7.State} {owner : Part} (step : V7.Step a owner (.commit key) b) : a.owed key = none := by
    cases step
    assumption
  cases move with
  | native step _ =>
    have projected : Fleet.Step s.fleet _ (.engine (.commit key)) t.fleet := projectsFleet step
    generalize t.fleet = after at projected
    cases projected with
    | engine _ _ _ step _ _ => exact core step
  | observed observation => cases observation

private theorem enqueueEnabled {s : State} {key : ParentDutyKey} {limit : Nat} (overdue : overdueAt s key limit)
    (new : s.fleet.engine.pending key = none) (episode : key.episode = 0) :
    ∃ p t, MoveWith .original s p (enqueueEvent key) t := by
  obtain ⟨cause, current, since, queued, late⟩ := overdue
  obtain ⟨_, _, _, _, _, _, _, _, guard, _⟩ := id current
  exact ⟨_, _, .native (.base _ _ _ _ (.engine _ _ _ _ (.overdueChild _ key since s.now limit (s.now + limit) cause
    current queued (guard cause) late (Or.inl episode) new) trivial trivial) trivial trivial) (Or.inl rfl)⟩

private theorem commitEnabled {s : State} {key : ParentDutyKey} {duty : ParentDuty}
    (requested : s.fleet.engine.pending key = some duty) (current : key.current s.fleet.engine.world)
    (fresh : s.fleet.engine.owed key = none) (unrefused : s.fleet.engine.refused key = none) :
    ∃ p t, MoveWith .original s p (commitEvent key) t :=
  ⟨_, _, .native (.base _ _ _ _ (.engine _ _ _ _ (.commitDuty _ key duty requested current fresh unrefused)
    trivial trivial) trivial trivial) (Or.inl rfl)⟩

private theorem fromOffset {P : Nat → Prop} {n : Nat} (all : ∀ k, P (n + k)) : ∀ m ≥ n, P m := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  exact all k

/-- The theorem decision 5's rule serves: with the rule, every fair run that
    keeps a child overdue gives its parent's architect a durable duty. -/
theorem originalOwesUnderFairness : OwesUnderFairness .original := by
  intro run key limit n fair unrefused overdue episode
  apply Classical.byContradiction
  intro never
  have notOwed : ∀ m ≥ n, (run.state m).fleet.engine.owed key = none := by
    intro m later
    cases owed : (run.state m).fleet.engine.owed key with
    | none => rfl
    | some duty => exact absurd ⟨m, later, duty, owed⟩ never
  have refusedNone : ∀ m ≥ n, (run.state m).fleet.engine.refused key = none := by
    apply fromOffset
    intro k
    induction k with
    | zero => exact unrefused
    | succ k ih => exact moveRefusedStays (run.valid (n + k)) (overdue (n + k) (by omega)).2.1 ih
  by_cases requested : ∃ j ≥ n, ∃ duty, (run.state j).fleet.engine.pending key = some duty
  · obtain ⟨j, later, duty, pending⟩ := requested
    have stays : ∀ m ≥ j, (run.state m).fleet.engine.pending key = some duty := by
      apply fromOffset
      intro k
      induction k with
      | zero => exact pending
      | succ k ih => exact movePendingPersists (run.valid (j + k)) ih
    obtain ⟨m, after, fired⟩ := fair.2 j (fun m after =>
      commitEnabled (stays m after) (overdue m (by omega)).2.1 (notOwed m (by omega)) (refusedNone m (by omega)))
    have step := run.valid m
    rw [fired] at step
    obtain ⟨_, owed⟩ := commitRecords step
    rw [notOwed (m + 1) (by omega)] at owed
    cases owed
  · have unrequested : ∀ m ≥ n, (run.state m).fleet.engine.pending key = none := by
      intro m later
      cases pending : (run.state m).fleet.engine.pending key with
      | none => rfl
      | some duty => exact absurd ⟨m, later, duty, pending⟩ requested
    obtain ⟨m, after, fired⟩ := fair.1 n (fun m after =>
      enqueueEnabled (overdue m after) (unrequested m after) episode)
    have step := run.valid m
    rw [fired] at step
    obtain ⟨_, pending⟩ := enqueueRecords (overdue m after).1 step
    rw [unrequested (m + 1) (by omega)] at pending
    cases pending

/-- A mutant run that takes the enqueue infinitely often is fair to both
    handlers: the commit is never enabled, since no request is ever recorded. -/
private theorem fairOf (run : Run .dropsOverdueChildDuty) {key : ParentDutyKey} (cause : key.cause = .childOverdue)
    (absent : dutyAbsent (run.state 0) key) (fires : ∀ n, ∃ m ≥ n, run.event m = enqueueEvent key) :
    run.dutyFair key := by
  refine ⟨fun n _ => fires n, fun n enabled => ?_⟩
  obtain ⟨_, _, move⟩ := enabled n (Nat.le_refl n)
  have requested := commitNeedsRequest move
  rw [(runNeverOwes run cause absent n).1] at requested
  cases requested

/-! ## One control, stated once for every fixture -/

/-- Both variants reach `due` from `init`. At `due` the child of `key` is
    overdue and no slot is free. The original then records the duty, which the
    parent's current architect can decide. The mutant takes the same enqueue
    under the same guard, records nothing on any path from `init`, and has an
    infinite run, fair to both decision 5 handlers, that takes that enqueue
    forever with the premise still holding and the occupied slots unchanged. -/
structure Control (init due : State) (key : ParentDutyKey) (limit : Nat) : Prop where
  original : Fleet.Path (MoveWith .original) init due
  mutant : Fleet.Path (MoveWith .dropsOverdueChildDuty) init due
  first : key.episode = 0
  overdue : overdueAt due key limit
  full : due.fleet.engine.capacity ≤ due.fleet.occupied.length
  durable : ∃ owing, Fleet.Path (MoveWith .original) due owing ∧
    (∃ duty, owing.fleet.engine.owed key = some duty) ∧
    ∃ decided, Step owing .agent (.base (.engine (.decide key))) decided
  exercised : (∃ t, Step due .daemon (enqueueEvent key) t) ∧
    MoveWith .dropsOverdueChildDuty due .daemon (enqueueEvent key) due
  neverOwed : ∀ t, Fleet.Path (MoveWith .dropsOverdueChildDuty) init t → t.fleet.engine.owed key = none
  stuck : ∃ run : Run .dropsOverdueChildDuty, run.state 0 = due ∧ run.dutyFair key ∧
    (∀ n, ∃ m ≥ n, run.event m = enqueueEvent key) ∧
    ∀ n, overdueAt (run.state n) key limit ∧ (run.state n).fleet.occupied = due.fleet.occupied ∧
      (run.state n).fleet.engine.refused key = none ∧ (run.state n).fleet.engine.owed key = none

/-- Each control's run satisfies every premise of `OwesUnderFairness` and
    never records the duty: the mutant breaks the theorem the rule serves. -/
theorem Control.breaksFairOwing {init due : State} {key : ParentDutyKey} {limit : Nat}
    (control : Control init due key limit) : ¬ OwesUnderFairness .dropsOverdueChildDuty := by
  intro holds
  obtain ⟨run, _, fair, _, invariant⟩ := control.stuck
  obtain ⟨m, _, _, owed⟩ := holds run key limit 0 fair (invariant 0).2.2.1 (fun m _ => (invariant m).1) control.first
  rw [(invariant m).2.2.2] at owed
  cases owed

/-! ## Native steps used by the fixtures -/

private def KeptStep (s : State) (p : Part) (e : Event) (t : State) : Prop := Step s p e t ∧ ¬ removedRule e

private theorem liftPath {v : Variant} {a b : State} (trace : Fleet.Path KeptStep a b)
    (supported : v = .original ∨ v = .dropsOverdueChildDuty := by decide) :
    Fleet.Path (MoveWith v) a b := by
  induction trace with
  | initial => exact .initial
  | next _ move ih =>
    refine .next ih (.native move.1 ?_)
    rcases supported with rfl | rfl
    · exact .inl rfl
    · exact .inr move.2

private theorem reachablePath {a b : State} (start : Reachable a) (trace : Fleet.Path KeptStep a b) :
    Reachable b := by
  induction trace with
  | initial => exact start
  | next _ move ih => exact .next ih move.1

private theorem append {S E : Type} {step : S → Part → E → S → Prop} {a b c : S}
    (first : Fleet.Path step a b) (rest : Fleet.Path step b c) : Fleet.Path step a c := by
  induction rest with
  | initial => exact first
  | next _ move ih => exact .next ih move

/-- The headline of each control: from the same initial state, the original
    reaches the durable duty and the mutant never does. -/
theorem Control.distinguishes {init due : State} {key : ParentDutyKey} {limit : Nat}
    (control : Control init due key limit) :
    (∃ t, Fleet.Path (MoveWith .original) init t ∧ ∃ duty, t.fleet.engine.owed key = some duty) ∧
      ∀ t, Fleet.Path (MoveWith .dropsOverdueChildDuty) init t → t.fleet.engine.owed key = none := by
  obtain ⟨owing, path, owed, _⟩ := control.durable
  exact ⟨⟨owing, append control.original path, owed⟩, control.neverOwed⟩

private theorem kept {s t : State} {p : Part} {e : Event} (step : Step s p e t) (other : ¬ removedRule e) :
    KeptStep s p e t := ⟨step, other⟩

private def empty (capacity : Nat) : State := { fleet := { engine := { world := {}, capacity } } }

private def todo : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def working : Issue := { todo with row := todo.row.edit .in_progress false }

private def withWorld (s : State) (world : World) : State :=
  { s with fleet := { s.fleet with engine := { s.fleet.engine with world } } }

private def withEngine (s : State) (engine : V7.State) : State :=
  { s with fleet := { s.fleet with engine } }

private theorem worldStep {s : State} {p : Part} {e : V6.Event} {w : World}
    (move : Move s.fleet.engine.world p e w) (current : V7.Event.currentV7 e = true)
    (allowed : Fleet.allowCore (.engine e)) (gate : s.fleet.engineGate (.engine e))
    (ordinary : regular (.engine (.engine e))) (guard : s.baseGuard (.engine (.engine e)))
    (notReboot : e ≠ .reboot := by intro h; cases h) :
    Step s p (.base (.engine (.engine e))) (withWorld s w) := by
  cases e <;> first
  | exact .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ move current) allowed gate) ordinary guard
  | exact (notReboot rfl).elim

private theorem engineStep {s : State} {engine : V7.State} {owner : Part} {action : V7.Action}
    (step : V7.Step s.fleet.engine owner action engine)
    (allowed : Fleet.allowCore action) (gate : s.fleet.engineGate action)
    (ordinary : regular (.engine action)) (guard : s.baseGuard (.engine action))
    (notReboot : action ≠ .engine .reboot := by intro h; cases h) :
    Step s owner (.base (.engine action)) (withEngine s engine) := by
  let next := (withEngine s engine).fleet
  have actual : Step s owner (.base (.engine action)) (s.afterBase (.engine action) next) :=
    .base s owner (.engine action) next (.engine _ _ _ _ step allowed gate) ordinary guard
  simpa only [afterBaseEngine _ _ _ notReboot, next, withEngine] using actual

private def create (s : State) (i : IssueId) (parent : Option IssueId) : State :=
  let w := s.fleet.engine.world
  withWorld s { w with dispatch := w.dispatch.createIssue i parent todo.row }

private theorem createStep (s : State) (i : IssueId) (parent : Option IssueId)
    (fresh : s.fleet.engine.world.dispatch.issues i = none) :
    KeptStep s .dispatch (.base (.engine (.engine (.create i)))) (create s i parent) :=
  kept (worldStep (.create _ i parent todo.row fresh rfl) rfl trivial trivial trivial trivial) (fun h => h)

private def publish (s : State) (i : IssueId) (x : Issue) : State :=
  { s with fleet := { s.fleet with eligibility := put s.fleet.eligibility i (some ⟨x.row.basis, true⟩) } }

private theorem publishStep (s : State) (i : IssueId) (x : Issue)
    (found : s.fleet.engine.world.dispatch.issues i = some x) :
    KeptStep s .dispatch (.base (.admission (.eligibility i))) (publish s i x) :=
  kept (.base _ _ _ _ (.admission _ _ _ _ (.eligibility _ i x true found) trivial trivial) trivial trivial)
    (fun h => h)

private def slot (i id : Nat) : Admission.Reservation := ⟨id, todo.key i, todo.row.basis, .needsGrant⟩

private def reserve (s : State) (i id : Nat) : State :=
  let w := s.fleet.engine.world
  { s with fleet := { s.fleet with
    engine := { s.fleet.engine with world := { w with daemon := { w.daemon with slots := i :: w.daemon.slots } } }
    occupied := slot i id :: s.fleet.occupied
    grants := put s.fleet.grants id (some (slot i id)) } }

/-- With no committed rank, compete only on Dispatch's stored creation order. -/
private theorem firstUnranked {a : Admission.State} {i : IssueId}
    (unranked : ∀ j, a.world.dispatch.rank j = none)
    (first : ∀ j y other, a.candidate j y other →
      a.world.dispatch.creationOrdinal i ≤ a.world.dispatch.creationOrdinal j) :
    ∀ j y other, a.candidate j y other → a.precedesOrTies i .needsGrant j other := by
  intro j y other candidate
  simpa [Admission.State.precedesOrTies, unranked] using first j y other candidate

private theorem reserveStep (s : State) (i id : Nat)
    (found : s.fleet.engine.world.dispatch.issues i = some todo)
    (published : s.fleet.eligibility i = some ⟨todo.row.basis, true⟩)
    (unheld : ∀ r ∈ s.fleet.occupied, r.key.issue ≠ i)
    (free : s.fleet.occupied.length < s.fleet.engine.capacity) (fresh : s.fleet.grants id = none)
    (unranked : ∀ j, s.fleet.engine.world.dispatch.rank j = none)
    (first : ∀ j y other, s.fleet.admission.candidate j y other →
      s.fleet.engine.world.dispatch.creationOrdinal i ≤ s.fleet.engine.world.dispatch.creationOrdinal j)
    (openRelease : s.fleet.startsOpen) :
    KeptStep s .daemon (.base (.admission (.reserve id))) (reserve s i id) :=
  kept (.base _ _ _ _ (.admission _ _ _ _ (.reserve _ i id todo .needsGrant ⟨⟨found, rfl, published⟩, rfl, unheld⟩
    free fresh (firstUnranked unranked first)) trivial openRelease) trivial trivial) (fun h => h)

private def grant (s : State) (r : Admission.Reservation) : State :=
  { s with fleet := { s.fleet with
    engine := { s.fleet.engine with world := (s.fleet.admission.answer r).2 }
    grantReplies := put s.fleet.grantReplies r.id (some (s.fleet.admission.answer r).1) } }

private theorem grantStep (s : State) (r : Admission.Reservation) (sent : s.fleet.grants r.id = some r)
    (route : r.route = .needsGrant) (unanswered : s.fleet.grantReplies r.id = none) :
    KeptStep s .dispatch (.base (.admission (.reply r.id))) (grant s r) :=
  kept (.base _ _ _ _ (.admission _ _ _ _ (.answer _ r.id r sent route unanswered) trivial trivial) trivial trivial)
    (fun h => h)

private def stage (s : State) (key : EscalationKey) (id : SessionId) : State :=
  let w := s.fleet.engine.world
  { withWorld s { w with daemon := { w.daemon with
      attempts := put w.daemon.attempts id (some ⟨key, .architect, .pending⟩) } } with
    starts := put s.starts id (some ⟨key, .architect, s.now + s.startLimit⟩) }

private theorem startStep (s : State) (key : EscalationKey) (id : SessionId) (x : Issue)
    (found : s.fleet.engine.world.dispatch.issues key.issue = some x) (current : key = x.key key.issue)
    (active : x.active) (held : key.issue ∈ s.fleet.engine.world.daemon.slots)
    (available : s.fleet.engine.world.daemon.attempts id = none)
    (noWait : ¬ s.fleet.engine.world.openPersonWait key)
    (due : ((s.fleet.engine.retries key).getD {}).nextAt ≤ s.now)
    (admitted : s.fleet.hasAdmittedSlot key) (openRelease : s.fleet.startsOpen)
    (noLive : ¬ LiveOrReplacing s.fleet.engine.world key)
    (fresh : s.starts id = none) (unanswered : s.results id = none) :
    KeptStep s .daemon (.start key id) (stage s key id) :=
  kept (.start _ _ _ _ (.engine _ _ _ _
    (.retryArchitect _ key id x s.now found current active held available noWait due)
    trivial ⟨openRelease, admitted⟩) due noLive fresh unanswered) (fun h => h)

private def sent (s : State) (key : EscalationKey) (id : SessionId) : State :=
  let w := s.fleet.engine.world
  { withWorld s { w with daemon := { w.daemon with
      runtimeOutbox := put w.daemon.runtimeOutbox id (some key) } } with
    sent := put s.sent id (some ()) }

private theorem sendStep (s : State) (key : EscalationKey) (id : SessionId) (x : Issue) (dueAt : Nat)
    (started : s.starts id = some ⟨key, .architect, dueAt⟩) (unanswered : s.results id = none)
    (intent : s.fleet.engine.world.daemon.attempts id = some ⟨key, .architect, .pending⟩)
    (found : s.fleet.engine.world.dispatch.issues key.issue = some x) (current : key = x.key key.issue)
    (openRelease : s.fleet.startsOpen) :
    KeptStep s .daemon (.send id) (sent s key id) :=
  kept (.send _ _ ⟨key, .architect, dueAt⟩ _ ⟨started, unanswered, intent⟩
    (.engine _ _ _ _ (.engine _ _ _ _ (.sendStart _ id ⟨key, .architect, .pending⟩ x intent rfl found current) rfl)
      trivial openRelease)) (fun h => h)

private def connect (s : State) (key : EscalationKey) (id : SessionId) : State :=
  let w := s.fleet.engine.world
  let live := withWorld s { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts id (some ⟨key, .architect, .running⟩)
    architectAuthority := put w.daemon.architectAuthority key (some id) } }
  { live with
    results := put s.results id (some (.running s.now))
    deliveries := fun (k, reader) => if reader = id ∧ Role.architect = .architect ∧ k.parent = key ∧
      (s.fleet.engine.owed k).isSome then some () else s.deliveries (k, reader) }

private theorem connectStep (s : State) (key : EscalationKey) (id : SessionId) (x : Issue) (dueAt : Nat)
    (started : s.starts id = some ⟨key, .architect, dueAt⟩) (unanswered : s.results id = none)
    (intent : s.fleet.engine.world.daemon.attempts id = some ⟨key, .architect, .pending⟩)
    (requested : s.sent id = some ()) (outbox : s.fleet.engine.world.daemon.runtimeOutbox id = some key)
    (found : s.fleet.engine.world.dispatch.issues key.issue = some x) (current : key = x.key key.issue)
    (openRelease : s.fleet.startsOpen) :
    KeptStep s .daemon (.connected id) (connect s key id) :=
  kept (.connected _ _ ⟨key, .architect, dueAt⟩ _ ⟨started, unanswered, intent⟩ requested
    (.engine _ _ _ _ (.engine _ _ _ _
      (.receiveRunning _ id ⟨key, .architect, .pending⟩ x intent rfl outbox found current) rfl)
      trivial openRelease)) (fun h => h)

private def declare (s : State) (w : WaitDeclaration) : State :=
  let world := s.fleet.engine.world
  withWorld s { world with agents := { world.agents with
    waitRequests := put world.agents.waitRequests w.key.issue (some w) } }

private theorem declareStep (s : State) (w : WaitDeclaration)
    (running : s.fleet.engine.world.daemon.attempts w.attempt = some ⟨w.key, .architect, .running⟩) :
    KeptStep s .agent (.base (.engine (.engine (.waitDeclared w.key.issue)))) (declare s w) :=
  kept (worldStep (.declareWait _ w ⟨_, running, rfl, rfl⟩) rfl trivial trivial trivial trivial) (fun h => h)

private def accept (s : State) (w : WaitDeclaration) (now : Nat) : State :=
  let world := s.fleet.engine.world
  withWorld s { world with daemon := { world.daemon with
    acceptedWaits := put world.daemon.acceptedWaits w.key.issue (some w)
    clocks := put world.daemon.clocks w.attempt (some now) } }

private theorem acceptStep (s : State) (w : WaitDeclaration) (x : Issue) (now : Nat)
    (requested : s.fleet.engine.world.agents.waitRequests w.key.issue = some w)
    (found : s.fleet.engine.world.dispatch.issues w.key.issue = some x)
    (current : w.key = x.key w.key.issue)
    (fresh : s.fleet.engine.world.daemon.acceptedWaits w.key.issue ≠ some w) :
    KeptStep s .daemon (.base (.engine (.engine (.waitAccepted w.key.issue)))) (accept s w now) :=
  kept (worldStep (.acceptWait _ w x now requested found current fresh) rfl trivial trivial trivial trivial)
    (fun h => h)

private def markEligible (s : State) (key : EscalationKey) (now : Nat) : State :=
  withEngine s { s.fleet.engine with eligibleSince := put s.fleet.engine.eligibleSince key (some now) }

private theorem markEligibleStep (s : State) (key : EscalationKey) (now : Nat)
    (found : s.fleet.engine.world.dispatch.issues key.issue = some todo) (current : key = todo.key key.issue)
    (fresh : s.fleet.engine.eligibleSince key = none) :
    KeptStep s .daemon (.base (.engine (.eligibleChild key))) (markEligible s key now) :=
  kept (engineStep (.eligibleChild _ key now todo found current rfl rfl fresh) trivial trivial trivial trivial)
    (fun h => h)

private def tick (s : State) : State := { s with now := s.now + 1 }

private theorem tickStep (s : State) : KeptStep s .daemon .tick (tick s) := kept (.tick s) (fun h => h)

private def enqueue (s : State) (key : ParentDutyKey) (duty : ParentDuty) : State :=
  withEngine s { s.fleet.engine with pending := put s.fleet.engine.pending key (some duty) }

/-- The rule itself, on the timed clock: at the deadline the daemon records the
    request to open the parent's obligation. -/
private theorem enqueueStep (s : State) (key : ParentDutyKey) (eligibleAt limit : Nat)
    (cause : key.cause = .childOverdue) (current : key.current s.fleet.engine.world)
    (queued : s.fleet.engine.eligibleSince key.child = some eligibleAt)
    (unadmitted : key.child.issue ∉ s.fleet.engine.world.daemon.slots)
    (due : eligibleAt + limit ≤ s.now) (episode : key.episode = 0)
    (new : s.fleet.engine.pending key = none) :
    Step s .daemon (enqueueEvent key) (enqueue s key ⟨s.now, s.now + limit⟩) :=
  engineStep (.overdueChild _ key eligibleAt s.now limit (s.now + limit) cause current queued unadmitted due
    (Or.inl episode) new) trivial trivial trivial trivial

private def commitOwed (s : State) (key : ParentDutyKey) (duty : ParentDuty) : State :=
  withEngine s { s.fleet.engine with owed := put s.fleet.engine.owed key (some duty) }

private theorem commitStep (s : State) (key : ParentDutyKey) (duty : ParentDuty)
    (requested : s.fleet.engine.pending key = some duty) (current : key.current s.fleet.engine.world)
    (fresh : s.fleet.engine.owed key = none) (unanswered : s.fleet.engine.refused key = none) :
    Step s .dispatch (.base (.engine (.commit key))) (commitOwed s key duty) :=
  engineStep (.commitDuty _ key duty requested current fresh unanswered) trivial trivial trivial trivial

private def at_ (s : State) (k : Nat) : State := { s with now := s.now + k }

/-- The mutant's run with time passing: the enqueue at every even index and a
    clock tick at every odd index. -/
private def waitingRun (due : State) (key : ParentDutyKey) (cause : key.cause = .childOverdue)
    (enabled : ∀ k, ∃ t, Step (at_ due k) .daemon (enqueueEvent key) t) : Run .dropsOverdueChildDuty where
  state n := at_ due (n / 2)
  owner _ := .daemon
  event n := if n % 2 = 0 then enqueueEvent key else .tick
  valid n := by
    by_cases even : n % 2 = 0
    · have same : (n + 1) / 2 = n / 2 := by omega
      show MoveWith _ (at_ due (n / 2)) .daemon (if n % 2 = 0 then enqueueEvent key else .tick)
        (at_ due ((n + 1) / 2))
      simp only [even, ↓reduceIte]
      rw [same]
      obtain ⟨t, actual⟩ := enabled (n / 2)
      exact .dropsOverdueChildDuty _ t key rfl cause actual
    · have next : (n + 1) / 2 = n / 2 + 1 := by omega
      show MoveWith _ (at_ due (n / 2)) .daemon (if n % 2 = 0 then enqueueEvent key else .tick)
        (at_ due ((n + 1) / 2))
      simp only [even, ↓reduceIte]
      rw [next]
      have move := tickStep (at_ due (n / 2))
      exact .native move.1 (Or.inr move.2)

private theorem waitingRunFiresForever (due : State) (key : ParentDutyKey) (cause : key.cause = .childOverdue)
    (enabled : ∀ k, ∃ t, Step (at_ due k) .daemon (enqueueEvent key) t) :
    ∀ n, ∃ m ≥ n, (waitingRun due key cause enabled).event m = enqueueEvent key := by
  intro n
  refine ⟨2 * n, by omega, ?_⟩
  show (if 2 * n % 2 = 0 then enqueueEvent key else .tick) = enqueueEvent key
  simp only [show 2 * n % 2 = 0 by omega, ↓reduceIte]

/-- The original rule at `due`: the exercised enqueue and Dispatch's commit
    record the duty, and the parent's current architect can record its choice. -/
private theorem durableDuty (due : State) (key : ParentDutyKey) (eligibleAt limit : Nat) (parent : Issue)
    (authority : SessionId) (cause : key.cause = .childOverdue) (current : key.current due.fleet.engine.world)
    (queued : due.fleet.engine.eligibleSince key.child = some eligibleAt)
    (unadmitted : key.child.issue ∉ due.fleet.engine.world.daemon.slots) (late : eligibleAt + limit ≤ due.now)
    (episode : key.episode = 0) (new : due.fleet.engine.pending key = none)
    (fresh : due.fleet.engine.owed key = none) (unanswered : due.fleet.engine.refused key = none)
    (found : due.fleet.engine.world.dispatch.issues key.parent.issue = some parent)
    (session : due.fleet.engine.world.currentArchitect key.parent authority)
    (undecided : due.fleet.engine.parentChoices key = none) :
    ∃ owing, Fleet.Path (MoveWith .original) due owing ∧ (∃ duty, owing.fleet.engine.owed key = some duty) ∧
      ∃ decided, Step owing .agent (.base (.engine (.decide key))) decided := by
  let duty : ParentDuty := ⟨due.now, due.now + limit⟩
  have queue := enqueueStep due key eligibleAt limit cause current queued unadmitted late episode new
  have commit := commitStep (enqueue due key duty) key duty (by simp [enqueue, withEngine, put]) current fresh
    unanswered
  have owed : (commitOwed (enqueue due key duty) key duty).fleet.engine.owed key = some duty := by
    simp [commitOwed, enqueue, withEngine, put]
  refine ⟨_, .next (.next .initial (.native queue (Or.inl rfl))) (.native commit (Or.inl rfl)), ⟨duty, owed⟩, ?_⟩
  exact ⟨_, engineStep (.parentDecides _ key duty parent
    ⟨parent.custody.architect, authority, parent.modeEpoch, .takeWork⟩ owed current found rfl rfl session undecided)
    trivial trivial trivial trivial⟩

private theorem exercisedAt {due : State} {key : ParentDutyKey} (cause : key.cause = .childOverdue)
    (enabled : ∃ t, Step due .daemon (enqueueEvent key) t) :
    (∃ t, Step due .daemon (enqueueEvent key) t) ∧
      MoveWith .dropsOverdueChildDuty due .daemon (enqueueEvent key) due := by
  obtain ⟨t, actual⟩ := enabled
  exact ⟨⟨t, actual⟩, .dropsOverdueChildDuty _ t key rfl cause actual⟩

/-- An issue that holds no admitted slot gets no architect turn (§5.1, §5.2). -/
private theorem noSlotNoStart {s t : State} {key : EscalationKey} {id : SessionId}
    (unadmitted : ¬ s.fleet.hasAdmittedSlot key) : ¬ Step s .daemon (.start key id) t := by
  intro step
  cases step
  have core : ∃ next, Fleet.Step s.fleet .daemon (.engine (.retryArchitect key id)) next := ⟨_, by assumption⟩
  obtain ⟨_, move⟩ := core
  cases move
  exact unadmitted (by assumption : s.fleet.engineGate (.retryArchitect key id)).2

/-! ## Control 1: a parent waiting on its child with one slot -/

namespace OneSlot

private def parentKey : EscalationKey := ⟨0, 0⟩
private def childKey : EscalationKey := ⟨1, 0⟩
/-- The parent's architect declares a wait on its child with deadline 2. -/
def childWait : WaitDeclaration := ⟨0, 8, parentKey, 1, 2⟩
def duty : ParentDutyKey := ⟨parentKey, childKey, .childOverdue, 0, 0⟩

def init : State := empty 1
private def created : State := create (create init 0 none) 1 (some 0)
private def published : State := publish (publish created 0 todo) 1 todo
private def reserved : State := reserve published 0 3
private def granted : State := grant reserved (slot 0 3)
private def staged : State := stage granted parentKey 8
private def requested : State := sent staged parentKey 8
private def running : State := connect requested parentKey 8
private def waiting : State := accept (declare running childWait) childWait 0
private def eligible : State := markEligible waiting childKey 0
/-- Two ticks later: the child has been eligible for the limit of 2. -/
def due : State := tick (tick eligible)

private theorem noLiveParent : ¬ LiveOrReplacing granted.fleet.engine.world parentKey := by
  rintro ⟨_, _, impossible, _⟩
  cases impossible

private theorem noPersonWait : ¬ granted.fleet.engine.world.openPersonWait parentKey := by
  rintro ⟨_, _, impossible, _⟩
  cases impossible

private theorem prefixPath : Fleet.Path KeptStep init due := by
  have c1 := createStep init 0 none rfl
  have c2 := createStep (create init 0 none) 1 (some 0) rfl
  have p1 := publishStep created 0 todo rfl
  have p2 := publishStep (publish created 0 todo) 1 todo rfl
  have r := reserveStep published 0 3 rfl rfl (fun _ h => by cases h) (by decide) rfl (fun _ => rfl)
    (fun _ _ _ _ => Nat.zero_le _) ⟨0, rfl⟩
  have g := grantStep reserved (slot 0 3) rfl rfl rfl
  have st := startStep granted parentKey 8 working rfl rfl (Or.inl rfl) (by decide) rfl noPersonWait
    (Nat.zero_le _) ⟨slot 0 3, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩ ⟨0, rfl⟩ noLiveParent rfl rfl
  have se := sendStep staged parentKey 8 working _ rfl rfl rfl rfl rfl ⟨0, rfl⟩
  have co := connectStep requested parentKey 8 working _ rfl rfl rfl rfl rfl rfl rfl ⟨0, rfl⟩
  have de := declareStep running childWait rfl
  have ac := acceptStep (declare running childWait) childWait working 0 rfl rfl rfl (fun h => by cases h)
  have el := markEligibleStep waiting childKey 0 rfl rfl rfl
  have t1 := tickStep eligible
  have t2 := tickStep (tick eligible)
  exact .next (.next (.next (.next (.next (.next (.next (.next (.next (.next (.next (.next (.next
    (.next .initial c1) c2) p1) p2) r) g) st) se) co) de) ac) el) t1) t2

private theorem dueSlots : due.fleet.engine.world.daemon.slots = [0] := by decide

private theorem unadmitted (k : Nat) : duty.child.issue ∉ (at_ due k).fleet.engine.world.daemon.slots := by
  show 1 ∉ due.fleet.engine.world.daemon.slots
  rw [dueSlots]
  decide

private theorem current (k : Nat) : duty.current (at_ due k).fleet.engine.world :=
  ⟨rfl, working, todo, rfl, rfl, rfl, rfl, Or.inl rfl, (fun _ => unadmitted k), rfl⟩

private theorem enabled (k : Nat) : ∃ t, Step (at_ due k) .daemon (enqueueEvent duty) t :=
  ⟨_, enqueueStep (at_ due k) duty 0 2 rfl (current k) rfl (unadmitted k)
    (by show 0 + 2 ≤ 2 + k; omega) rfl rfl⟩

private def queued : State := enqueue due duty ⟨due.now, due.now + 2⟩
private def owing : State := commitOwed queued duty ⟨due.now, due.now + 2⟩

theorem control : Control init due duty 2 where
  original := liftPath prefixPath
  mutant := liftPath prefixPath
  first := rfl
  overdue := ⟨rfl, current 0, 0, rfl, by decide⟩
  full := by decide
  durable := by
    have queue := enqueueStep due duty 0 2 rfl (current 0) rfl (by decide) (by decide) rfl rfl
    have commit := commitStep queued duty ⟨due.now, due.now + 2⟩ rfl (current 0) rfl rfl
    refine ⟨owing, .next (.next .initial (.native queue (Or.inl rfl))) (.native commit (Or.inl rfl)),
      ⟨_, rfl⟩, ?_⟩
    exact ⟨_, engineStep (.parentDecides _ duty ⟨due.now, due.now + 2⟩ working ⟨0, 8, 0, .takeWork⟩
      rfl (current 0) rfl rfl rfl ⟨rfl, rfl⟩ rfl) trivial trivial trivial trivial⟩
  exercised := by
    obtain ⟨t, actual⟩ := enabled 0
    exact ⟨⟨t, actual⟩, .dropsOverdueChildDuty _ t duty rfl rfl actual⟩
  neverOwed := fun _ trace => (mutantNeverOwes trace rfl ⟨rfl, rfl⟩).2
  stuck := ⟨waitingRun due duty rfl enabled, rfl,
    fairOf _ rfl ⟨rfl, rfl⟩ (waitingRunFiresForever due duty rfl enabled), waitingRunFiresForever due duty rfl enabled,
    fun n => ⟨⟨rfl, current (n / 2), 0, rfl, by show 0 + 2 ≤ 2 + n / 2; omega⟩, rfl, rfl, rfl⟩⟩

/-- The original from `due`: enqueue, commit, then the clock forever. -/
private def settledRun : Run .original where
  state | 0 => due | 1 => queued | k + 2 => at_ owing k
  owner | 0 => .daemon | 1 => .dispatch | _ + 2 => .daemon
  event | 0 => enqueueEvent duty | 1 => commitEvent duty | _ + 2 => .tick
  valid n := by
    match n with
    | 0 => exact .native (enqueueStep due duty 0 2 rfl (current 0) rfl (unadmitted 0) (by decide) rfl rfl) (Or.inl rfl)
    | 1 => exact .native (commitStep queued duty ⟨due.now, due.now + 2⟩ rfl (current 0) rfl rfl) (Or.inl rfl)
    | k + 2 => exact .native (tickStep (at_ owing k)).1 (Or.inl rfl)

/-- Coverage witness for `originalOwesUnderFairness`: an original run from
    this control's `due` meets every premise and records the duty. -/
theorem originalWitness : ∃ run : Run .original, run.state 0 = due ∧ run.dutyFair duty ∧
    (run.state 0).fleet.engine.refused duty = none ∧ (∀ m, overdueAt (run.state m) duty 2) ∧
    ∃ m duty', (run.state m).fleet.engine.owed duty = some duty' := by
  refine ⟨settledRun, rfl, ⟨?_, ?_⟩, rfl, fun m => ?_, 2, _, rfl⟩
  · intro n enabled
    rcases n with _ | n
    · exact ⟨0, Nat.le_refl _, rfl⟩
    · obtain ⟨_, _, move⟩ := enabled (n + 1) (Nat.le_refl _)
      have unrequested := enqueueNeedsNoRequest move
      rcases n with _ | k
      · exact absurd unrequested (by decide)
      · change owing.fleet.engine.pending duty = none at unrequested
        exact absurd unrequested (by decide)
  · intro n enabled
    rcases n with _ | _ | k
    · exact ⟨1, by omega, rfl⟩
    · exact ⟨1, Nat.le_refl _, rfl⟩
    · obtain ⟨_, _, move⟩ := enabled (k + 2) (Nat.le_refl _)
      have unowed := commitNeedsUnowed move
      change owing.fleet.engine.owed duty = none at unowed
      exact absurd unowed (by decide)
  · rcases m with _ | _ | k
    · exact ⟨rfl, current 0, 0, rfl, by decide⟩
    · exact ⟨rfl, current 0, 0, rfl, by decide⟩
    · exact ⟨rfl, current 0, 0, rfl, by show 0 + 2 ≤ 2 + k; omega⟩

/-- The fixture as a native timed-fleet execution: the same shared relation
    that `r9B_noStranding` quantifies over reaches `due`, where the parent holds
    the project's only slot and its live architect waits on the unadmitted
    child past the wait's deadline. -/
theorem fixture :
    Reachable due ∧ due.fleet.engine.capacity = 1 ∧ due.fleet.engine.world.daemon.slots = [0] ∧
      due.fleet.engine.world.dispatch.parents 1 = some 0 ∧
      due.fleet.engine.world.daemon.attempts 8 = some ⟨parentKey, .architect, .running⟩ ∧
      due.fleet.engine.world.daemon.acceptedWaits 0 = some childWait ∧ childWait.deadline ≤ due.now ∧
      due.fleet.admission.candidate 1 todo .needsGrant :=
  ⟨reachablePath (.initial 1) prefixPath, rfl, by decide, rfl, rfl, rfl, by decide,
    ⟨⟨rfl, rfl, rfl⟩, rfl, fun r member => by
      change r ∈ [slot 0 3] at member
      simp only [List.mem_singleton] at member
      subst member
      decide⟩⟩

end OneSlot

/-! ## Control 2: two parents and their fresh child with one slot

Under v19 a parent keeps its slot through a wait, so with one slot two parents
cannot both hold a slot and a wait. The second parent `P2` (issue 2) is the
parent of the holder `P1` (issue 0) and entered the working set by a status move
that is not the daemon's grant. It is an eligible contender with no reservation
and therefore no architect turn. `P1` holds the only slot; its live architect's
wait on its fresh child `C` (issue 1) has passed its deadline. `C` and `P2` both
contend for the slot that `P1` holds. -/

namespace WakingParents

private def holderKey : EscalationKey := ⟨0, 0⟩
private def childKey : EscalationKey := ⟨1, 0⟩
def childWait : WaitDeclaration := ⟨0, 8, holderKey, 1, 2⟩
def duty : ParentDutyKey := ⟨holderKey, childKey, .childOverdue, 0, 0⟩

private def direct (s : State) (i : IssueId) : State :=
  let w := s.fleet.engine.world
  withWorld s { w with dispatch := { w.dispatch with issues := put w.dispatch.issues i (some working) } }

def init : State := empty 1
private def created : State := create (create (create init 2 none) 0 (some 2)) 1 (some 0)
private def moved : State := direct created 2
private def published : State := publish (publish moved 0 todo) 1 todo
private def reserved : State := reserve published 0 3
private def granted : State := grant reserved (slot 0 3)
-- The older direct-working issue becomes eligible only after the holder
-- reserves its slot. Both are competitors by the time the child is overdue.
private def competing : State := publish granted 2 working
private def staged : State := stage competing holderKey 8
private def requested : State := sent staged holderKey 8
private def running : State := connect requested holderKey 8
private def waiting : State := accept (declare running childWait) childWait 0
private def eligible : State := markEligible waiting childKey 0
def due : State := tick (tick eligible)

/-- A person's direct move of `P2` to `in_progress`: a Dispatch boundary input,
    the same observation `AdmissionControls` uses. -/
private theorem directed : AdmissionControls.DispatchObservation created (.base (.admission .external)) moved :=
  .directWorking _ 2 todo 0 rfl rfl rfl

private theorem noLiveHolder : ¬ LiveOrReplacing granted.fleet.engine.world holderKey := by
  rintro ⟨_, _, impossible, _⟩
  cases impossible

private theorem noPersonWait : ¬ granted.fleet.engine.world.openPersonWait holderKey := by
  rintro ⟨_, _, impossible, _⟩
  cases impossible

private theorem front : Fleet.Path KeptStep init created :=
  .next (.next (.next .initial (createStep init 2 none rfl)) (createStep (create init 2 none) 0 (some 2) rfl))
    (createStep (create (create init 2 none) 0 (some 2)) 1 (some 0) rfl)

private theorem back : Fleet.Path KeptStep moved due := by
  have p0 := publishStep moved 0 todo rfl
  have p1 := publishStep (publish moved 0 todo) 1 todo rfl
  have r := reserveStep published 0 3 rfl rfl (fun _ h => by cases h) (by decide) rfl (fun _ => rfl)
    (fun j _ _ candidate => by
      rcases j with _ | _ | j
      · decide
      · decide
      · have present := candidate.1.2.2
        cases present) ⟨0, rfl⟩
  have g := grantStep reserved (slot 0 3) rfl rfl rfl
  have p2 := publishStep granted 2 working rfl
  have st := startStep competing holderKey 8 working rfl rfl (Or.inl rfl) (by decide) rfl noPersonWait
    (Nat.zero_le _) ⟨slot 0 3, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩ ⟨0, rfl⟩ noLiveHolder rfl rfl
  have se := sendStep staged holderKey 8 working _ rfl rfl rfl rfl rfl ⟨0, rfl⟩
  have co := connectStep requested holderKey 8 working _ rfl rfl rfl rfl rfl rfl rfl ⟨0, rfl⟩
  have de := declareStep running childWait rfl
  have ac := acceptStep (declare running childWait) childWait working 0 rfl rfl rfl (fun h => by cases h)
  have el := markEligibleStep waiting childKey 0 rfl rfl rfl
  exact .next (.next (.next (.next (.next (.next (.next (.next (.next (.next (.next (.next
    (.next .initial p0) p1) r) g) p2) st) se) co) de) ac) el) (tickStep eligible)) (tickStep (tick eligible))

private theorem prefixPath (v : Variant)
    (supported : v = .original ∨ v = .dropsOverdueChildDuty := by decide) :
    Fleet.Path (MoveWith v) init due :=
  append (.next (liftPath front supported) (.observed directed)) (liftPath back supported)

private theorem dueSlots : due.fleet.engine.world.daemon.slots = [0] := by decide

private theorem unadmitted (k : Nat) : duty.child.issue ∉ (at_ due k).fleet.engine.world.daemon.slots := by
  show 1 ∉ due.fleet.engine.world.daemon.slots
  rw [dueSlots]
  decide

private theorem current (k : Nat) : duty.current (at_ due k).fleet.engine.world :=
  ⟨rfl, working, todo, rfl, rfl, rfl, rfl, Or.inl rfl, (fun _ => unadmitted k), rfl⟩

private theorem enabled (k : Nat) : ∃ t, Step (at_ due k) .daemon (enqueueEvent duty) t :=
  ⟨_, enqueueStep (at_ due k) duty 0 2 rfl (current k) rfl (unadmitted k)
    (by show 0 + 2 ≤ 2 + k; omega) rfl rfl⟩

theorem control : Control init due duty 2 where
  original := prefixPath _
  mutant := prefixPath _
  first := rfl
  overdue := ⟨rfl, current 0, 0, rfl, by decide⟩
  full := by decide
  durable := durableDuty due duty 0 2 working 8 rfl (current 0) rfl (unadmitted 0) (by decide) rfl rfl rfl rfl rfl
    ⟨rfl, rfl⟩ rfl
  exercised := exercisedAt rfl (enabled 0)
  neverOwed := fun _ trace => (mutantNeverOwes trace rfl ⟨rfl, rfl⟩).2
  stuck := ⟨waitingRun due duty rfl enabled, rfl,
    fairOf _ rfl ⟨rfl, rfl⟩ (waitingRunFiresForever due duty rfl enabled), waitingRunFiresForever due duty rfl enabled,
    fun n => ⟨⟨rfl, current (n / 2), 0, rfl, by show 0 + 2 ≤ 2 + n / 2; omega⟩, rfl, rfl, rfl⟩⟩

private theorem secondUnadmitted : ¬ due.fleet.hasAdmittedSlot ⟨2, 0⟩ := by
  rintro ⟨r, member, same, _⟩
  change r ∈ [slot 0 3] at member
  simp only [List.mem_singleton] at member
  subst member
  exact absurd same (by decide)

/-- One physical slot, held by `P1`; `P2` is working, eligible, unreserved and
    gets no turn; `P1`'s live architect waits on `C` past the wait's deadline;
    `C` and `P2` are both admission candidates. -/
theorem fixture :
    due.fleet.engine.capacity = 1 ∧ due.fleet.engine.world.daemon.slots = [0] ∧
      due.fleet.engine.world.dispatch.parents 0 = some 2 ∧ due.fleet.engine.world.dispatch.parents 1 = some 0 ∧
      (due.fleet.engine.world.dispatch.issues 2).map (·.row.status) = some .in_progress ∧
      due.fleet.engine.world.daemon.attempts 8 = some ⟨holderKey, .architect, .running⟩ ∧
      due.fleet.engine.world.daemon.acceptedWaits 0 = some childWait ∧ childWait.deadline ≤ due.now ∧
      (∃ x, due.fleet.admission.candidate 2 x .alreadyWorking) ∧
      (∃ x, due.fleet.admission.candidate 1 x .needsGrant) ∧
      ¬ due.fleet.hasAdmittedSlot ⟨2, 0⟩ ∧ (∀ id t, ¬ Step due .daemon (.start ⟨2, 0⟩ id) t) := by
  have unheld (i : IssueId) (other : i ≠ 0) : ∀ r ∈ due.fleet.occupied, r.key.issue ≠ i := by
    intro r member
    change r ∈ [slot 0 3] at member
    simp only [List.mem_singleton] at member
    subst member
    exact Ne.symm other
  exact ⟨rfl, dueSlots, rfl, rfl, rfl, rfl, rfl, by decide,
    ⟨working, ⟨rfl, rfl, rfl⟩, Or.inl rfl, unheld 2 (by decide)⟩,
    ⟨todo, ⟨rfl, rfl, rfl⟩, rfl, unheld 1 (by decide)⟩,
    secondUnadmitted, fun _ _ => noSlotNoStart secondUnadmitted⟩

end WakingParents

/-! ## Control 3: a productive holder that never frees its slot

Two slots. `P` (issue 0) holds one and its live architect waits on its child
`C` (issue 2). `Q` (issue 1) holds the other, and its live architect authors a
new outcome report at every odd step of the mutant's run, forever. -/

namespace ProductiveHolder

private def parentKey : EscalationKey := ⟨0, 0⟩
private def holderKey : EscalationKey := ⟨1, 0⟩
private def childKey : EscalationKey := ⟨2, 0⟩
def childWait : WaitDeclaration := ⟨0, 8, parentKey, 2, 2⟩
def duty : ParentDutyKey := ⟨parentKey, childKey, .childOverdue, 0, 0⟩

def init : State := empty 2
private def created : State := create (create (create init 0 none) 1 none) 2 (some 0)
private def published : State := publish (publish (publish created 0 todo) 1 todo) 2 todo
private def parentReserved : State := reserve published 0 3
private def parentGranted : State := grant parentReserved (slot 0 3)
private def holderReserved : State := reserve parentGranted 1 4
private def holderGranted : State := grant holderReserved (slot 1 4)
private def parentStaged : State := stage holderGranted parentKey 8
private def parentRequested : State := sent parentStaged parentKey 8
private def parentRunning : State := connect parentRequested parentKey 8
private def parentWaiting : State := accept (declare parentRunning childWait) childWait 0
private def holderStaged : State := stage parentWaiting holderKey 9
private def holderRequested : State := sent holderStaged holderKey 9
private def holderRunning : State := connect holderRequested holderKey 9
private def eligible : State := markEligible holderRunning childKey 0
def due : State := tick (tick eligible)

private theorem noLiveParent : ¬ LiveOrReplacing holderGranted.fleet.engine.world parentKey := by
  rintro ⟨_, _, impossible, _⟩
  cases impossible

private theorem noLiveHolder : ¬ LiveOrReplacing parentWaiting.fleet.engine.world holderKey := by
  rintro ⟨id, a, found, same, _⟩
  by_cases eight : id = 8
  · subst eight
    have known : parentWaiting.fleet.engine.world.daemon.attempts 8 = some ⟨parentKey, .architect, .running⟩ := rfl
    have eq := Option.some.inj (known.symm.trans found)
    subst eq
    exact absurd same (by decide)
  · have other : parentWaiting.fleet.engine.world.daemon.attempts id = none := by
      show put (put (fun _ => none : Table SessionId Attempt) 8 (some ⟨parentKey, .architect, .pending⟩)) 8
        (some ⟨parentKey, .architect, .running⟩) id = none
      simp [put, eight]
    rw [other] at found
    cases found

private theorem noPersonWait (s : State) (key : EscalationKey)
    (none : s.fleet.engine.world.daemon.personWaits key.issue = none) : ¬ s.fleet.engine.world.openPersonWait key := by
  rintro ⟨_, _, waiting, _⟩
  rw [none] at waiting
  cases waiting

private theorem prefixPath : Fleet.Path KeptStep init due := by
  have c1 := createStep init 0 none rfl
  have c2 := createStep (create init 0 none) 1 none rfl
  have c3 := createStep (create (create init 0 none) 1 none) 2 (some 0) rfl
  have p0 := publishStep created 0 todo rfl
  have p1 := publishStep (publish created 0 todo) 1 todo rfl
  have p2 := publishStep (publish (publish created 0 todo) 1 todo) 2 todo rfl
  have r0 := reserveStep published 0 3 rfl rfl (fun _ h => by cases h) (by decide) rfl (fun _ => rfl)
    (fun _ _ _ _ => Nat.zero_le _) ⟨0, rfl⟩
  have g0 := grantStep parentReserved (slot 0 3) rfl rfl rfl
  have r1 := reserveStep parentGranted 1 4 rfl rfl
    (fun r member => by
      change r ∈ [slot 0 3] at member
      simp only [List.mem_singleton] at member
      subst member
      decide)
    (by decide) rfl (fun _ => rfl)
    (fun j _ _ c => by
      rcases j with _ | _ | _ | j
      · exact (c.2.2 _ (List.mem_cons_self ..) rfl).elim
      · decide
      · decide
      · have present := c.1.2.2
        cases present)
    ⟨0, rfl⟩
  have g1 := grantStep holderReserved (slot 1 4) rfl rfl rfl
  have ps := startStep holderGranted parentKey 8 working rfl rfl (Or.inl rfl) (by decide) rfl
    (noPersonWait _ _ rfl) (Nat.zero_le _)
    ⟨slot 0 3, List.mem_cons_of_mem _ (List.mem_cons_self ..), rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩ ⟨0, rfl⟩ noLiveParent rfl rfl
  have pse := sendStep parentStaged parentKey 8 working _ rfl rfl rfl rfl rfl ⟨0, rfl⟩
  have pco := connectStep parentRequested parentKey 8 working _ rfl rfl rfl rfl rfl rfl rfl ⟨0, rfl⟩
  have de := declareStep parentRunning childWait rfl
  have ac := acceptStep (declare parentRunning childWait) childWait working 0 rfl rfl rfl (fun h => by cases h)
  have hs := startStep parentWaiting holderKey 9 working rfl rfl (Or.inl rfl) (by decide) rfl
    (noPersonWait _ _ rfl) (Nat.zero_le _) ⟨slot 1 4, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
    ⟨0, rfl⟩ noLiveHolder rfl rfl
  have hse := sendStep holderStaged holderKey 9 working _ rfl rfl rfl rfl rfl ⟨0, rfl⟩
  have hco := connectStep holderRequested holderKey 9 working _ rfl rfl rfl rfl rfl rfl rfl ⟨0, rfl⟩
  have el := markEligibleStep holderRunning childKey 0 rfl rfl rfl
  exact .next (.next (.next (.next (.next (.next (.next (.next (.next (.next (.next (.next (.next
    (.next (.next (.next (.next (.next (.next (.next (.next .initial c1) c2) c3) p0) p1) p2) r0) g0) r1) g1)
    ps) pse) pco) de) ac) hs) hse) hco) el) (tickStep eligible)) (tickStep (tick eligible))

private theorem dueSlots : due.fleet.engine.world.daemon.slots = [1, 0] := by decide

/-- `Q`'s outcome reports: one fresh report id per productive step. -/
private def report (i : Nat) : AuthoredReport := ⟨holderKey, 9, i, .workReady, 0, ⟨0, i⟩, i⟩
private def reportsBefore (k : Nat) : Table Nat AuthoredReport := fun i => if i < k then some (report i) else none
private def withReports (reports : Table Nat AuthoredReport) : State :=
  let w := due.fleet.engine.world
  withWorld due { w with agents := { w.agents with reports } }

private theorem reportsNext (k : Nat) :
    reportsBefore (k + 1) = put (reportsBefore k) k (some (report k)) := by
  funext i
  by_cases same : i = k
  · subst same
    simp [reportsBefore, put]
  · by_cases lower : i < k
    · simp [reportsBefore, put, same, lower, Nat.lt_succ_of_lt lower]
    · have above : ¬ i < k + 1 := by omega
      simp [reportsBefore, put, same, lower, above]

private theorem startsAtDue : withReports (reportsBefore 0) = due := by
  have empty : reportsBefore 0 = due.fleet.engine.world.agents.reports := by
    funext i
    show (if i < 0 then some (report i) else none) = none
    simp
  rw [empty]
  rfl

private theorem authorStep (reports : Table Nat AuthoredReport) (k : Nat) (fresh : reports k = none) :
    KeptStep (withReports reports) .agent (.base (.engine (.engine (.reportAuthored k))))
      (withReports (put reports k (some (report k)))) :=
  kept (worldStep (.authorReport _ k (report k) ⟨_, rfl, rfl, rfl⟩ working rfl rfl rfl rfl fresh)
    rfl trivial trivial trivial trivial) (fun h => h)

private theorem unadmitted (reports : Table Nat AuthoredReport) :
    duty.child.issue ∉ (withReports reports).fleet.engine.world.daemon.slots := by
  show 2 ∉ due.fleet.engine.world.daemon.slots
  rw [dueSlots]
  decide

private theorem current (reports : Table Nat AuthoredReport) : duty.current (withReports reports).fleet.engine.world :=
  ⟨rfl, working, todo, rfl, rfl, rfl, rfl, Or.inl rfl, (fun _ => unadmitted reports), rfl⟩

private theorem enabled (reports : Table Nat AuthoredReport) :
    ∃ t, Step (withReports reports) .daemon (enqueueEvent duty) t :=
  ⟨_, enqueueStep (withReports reports) duty 0 2 rfl (current reports) rfl (unadmitted reports)
    (by show 0 + 2 ≤ 2; decide) rfl rfl⟩

/-- The mutant's run: the enqueue at every even index and `Q`'s next report at
    every odd index. -/
private def productiveRun : Run .dropsOverdueChildDuty where
  state n := withReports (reportsBefore (n / 2))
  owner n := if n % 2 = 0 then .daemon else .agent
  event n := if n % 2 = 0 then enqueueEvent duty else .base (.engine (.engine (.reportAuthored (n / 2))))
  valid n := by
    show MoveWith _ (withReports (reportsBefore (n / 2))) (if n % 2 = 0 then .daemon else .agent)
      (if n % 2 = 0 then enqueueEvent duty else .base (.engine (.engine (.reportAuthored (n / 2)))))
      (withReports (reportsBefore ((n + 1) / 2)))
    by_cases even : n % 2 = 0
    · have same : (n + 1) / 2 = n / 2 := by omega
      simp only [even, ↓reduceIte]
      rw [same]
      obtain ⟨t, actual⟩ := enabled (reportsBefore (n / 2))
      exact .dropsOverdueChildDuty _ t duty rfl rfl actual
    · have next : (n + 1) / 2 = n / 2 + 1 := by omega
      simp only [even, ↓reduceIte]
      rw [next, reportsNext]
      have move := authorStep (reportsBefore (n / 2)) (n / 2) (by simp [reportsBefore])
      exact .native move.1 (Or.inr move.2)

private theorem firesForever : ∀ n, ∃ m ≥ n, productiveRun.event m = enqueueEvent duty := by
  intro n
  refine ⟨2 * n, by omega, ?_⟩
  show (if 2 * n % 2 = 0 then enqueueEvent duty else .base (.engine (.engine (.reportAuthored (2 * n / 2))))) =
    enqueueEvent duty
  simp only [show 2 * n % 2 = 0 by omega, ↓reduceIte]

theorem control : Control init due duty 2 where
  original := liftPath prefixPath
  mutant := liftPath prefixPath
  first := rfl
  overdue := ⟨rfl, startsAtDue ▸ current _, 0, rfl, by decide⟩
  full := by decide
  durable := durableDuty due duty 0 2 working 8 rfl (startsAtDue ▸ current _) rfl (by rw [dueSlots]; decide)
    (by decide) rfl rfl rfl rfl rfl ⟨rfl, rfl⟩ rfl
  exercised := exercisedAt rfl (startsAtDue ▸ enabled _)
  neverOwed := fun _ trace => (mutantNeverOwes trace rfl ⟨rfl, rfl⟩).2
  stuck := ⟨productiveRun, startsAtDue, fairOf _ rfl ⟨rfl, rfl⟩ firesForever, firesForever,
    fun n => ⟨⟨rfl, current _, 0, rfl, by show 0 + 2 ≤ 2; decide⟩, rfl, rfl, rfl⟩⟩

/-- The same mutant run is productive forever: `Q`'s live architect authors a
    new report at every odd index, `Q` keeps its admitted slot, both slots stay
    occupied, and the duty of `P`'s architect is never recorded. -/
theorem productive : ∃ run : Run .dropsOverdueChildDuty, run.state 0 = due ∧
    (∀ n, ∃ m ≥ n, run.event m = enqueueEvent duty) ∧
    (∀ n, ∃ m ≥ n, ∃ i, run.owner m = .agent ∧ run.event m = .base (.engine (.engine (.reportAuthored i)))) ∧
    ∀ n, (run.state n).fleet.engine.world.daemon.attempts 9 = some ⟨⟨1, 0⟩, .architect, .running⟩ ∧
      (∀ i < n / 2, (run.state n).fleet.engine.world.agents.reports i = some ⟨⟨1, 0⟩, 9, i, .workReady, 0, ⟨0, i⟩, i⟩) ∧
      (run.state n).fleet.hasAdmittedSlot ⟨1, 0⟩ ∧
      (run.state n).fleet.engine.capacity ≤ (run.state n).fleet.occupied.length ∧
      (run.state n).fleet.engine.owed duty = none := by
  refine ⟨productiveRun, startsAtDue, firesForever, ?_, fun n => ⟨rfl, ?_, ?_,
    by show due.fleet.engine.capacity ≤ due.fleet.occupied.length; decide, rfl⟩⟩
  · intro n
    refine ⟨2 * n + 1, by omega, n, ?_, ?_⟩
    · show (if (2 * n + 1) % 2 = 0 then Part.daemon else .agent) = .agent
      simp only [show ¬ (2 * n + 1) % 2 = 0 by omega, ↓reduceIte]
    · show (if (2 * n + 1) % 2 = 0 then enqueueEvent duty
        else .base (.engine (.engine (.reportAuthored ((2 * n + 1) / 2))))) = _
      simp only [show ¬ (2 * n + 1) % 2 = 0 by omega, ↓reduceIte, show (2 * n + 1) / 2 = n by omega]
  · intro i lower
    show reportsBefore (n / 2) i = _
    simp [reportsBefore, lower, report, holderKey]
  · exact ⟨slot 1 4, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩

/-- Both slots are held: `P`'s live architect waits on `C` past the wait's
    deadline, `Q`'s architect is live, and `C` is an unadmitted candidate. -/
theorem fixture :
    Reachable due ∧ due.fleet.engine.capacity = 2 ∧ due.fleet.engine.world.daemon.slots = [1, 0] ∧
      due.fleet.engine.world.dispatch.parents 2 = some 0 ∧
      due.fleet.engine.world.daemon.attempts 8 = some ⟨parentKey, .architect, .running⟩ ∧
      due.fleet.engine.world.daemon.attempts 9 = some ⟨holderKey, .architect, .running⟩ ∧
      due.fleet.engine.world.daemon.acceptedWaits 0 = some childWait ∧ childWait.deadline ≤ due.now ∧
      due.fleet.admission.candidate 2 todo .needsGrant :=
  ⟨reachablePath (.initial 2) prefixPath, rfl, dueSlots, rfl, rfl, rfl, rfl, by decide,
    ⟨⟨rfl, rfl, rfl⟩, rfl, fun r member => by
      change r ∈ [slot 1 4, slot 0 3] at member
      simp only [List.mem_cons, List.not_mem_nil, or_false] at member
      rcases member with rfl | rfl <;> decide⟩⟩

end ProductiveHolder

/-! ## Separate witness: every slot held by a parent that waits on its child

Not the one-slot control. With two slots, both parents hold a slot and a wait:
the reachable form of "two waking parents" under v19. Starting from control 3's
`due`, Dispatch creates `Q`'s child `C2` (issue 3), `Q`'s architect declares a
wait on it, and its eligibility clock starts. Each parent's architect then owes
its own decision in the original, and neither duty is ever recorded without the
rule. -/

namespace BothWaiting

private def secondChildKey : EscalationKey := ⟨3, 0⟩
def secondWait : WaitDeclaration := ⟨1, 9, ⟨1, 0⟩, 3, 4⟩
def firstDuty : ParentDutyKey := ProductiveHolder.duty
def secondDuty : ParentDutyKey := ⟨⟨1, 0⟩, secondChildKey, .childOverdue, 0, 0⟩

def init : State := ProductiveHolder.init
private def created : State := create ProductiveHolder.due 3 (some 1)
private def published : State := publish created 3 todo
private def waiting : State := accept (declare published secondWait) secondWait 2
private def eligible : State := markEligible waiting secondChildKey 2
def due : State := tick (tick eligible)

private theorem tail : Fleet.Path KeptStep ProductiveHolder.due due := by
  have c := createStep ProductiveHolder.due 3 (some 1) rfl
  have p := publishStep created 3 todo rfl
  have de := declareStep published secondWait rfl
  have ac := acceptStep (declare published secondWait) secondWait working 2 rfl rfl rfl (fun h => by cases h)
  have el := markEligibleStep waiting secondChildKey 2 rfl rfl rfl
  exact .next (.next (.next (.next (.next (.next (.next .initial c) p) de) ac) el) (tickStep eligible))
    (tickStep (tick eligible))

private theorem prefixPath : Fleet.Path KeptStep init due := append ProductiveHolder.prefixPath tail

private theorem dueSlots : due.fleet.engine.world.daemon.slots = [1, 0] := by decide

private theorem firstUnadmitted (k : Nat) :
    firstDuty.child.issue ∉ (at_ due k).fleet.engine.world.daemon.slots := by
  show 2 ∉ due.fleet.engine.world.daemon.slots
  rw [dueSlots]
  decide

private theorem secondUnadmitted (k : Nat) :
    secondDuty.child.issue ∉ (at_ due k).fleet.engine.world.daemon.slots := by
  show 3 ∉ due.fleet.engine.world.daemon.slots
  rw [dueSlots]
  decide

private theorem firstCurrent (k : Nat) : firstDuty.current (at_ due k).fleet.engine.world :=
  ⟨rfl, working, todo, rfl, rfl, rfl, rfl, Or.inl rfl, (fun _ => firstUnadmitted k), rfl⟩

private theorem secondCurrent (k : Nat) : secondDuty.current (at_ due k).fleet.engine.world :=
  ⟨rfl, working, todo, rfl, rfl, rfl, rfl, Or.inl rfl, (fun _ => secondUnadmitted k), rfl⟩

private theorem firstEnabled (k : Nat) : ∃ t, Step (at_ due k) .daemon (enqueueEvent firstDuty) t :=
  ⟨_, enqueueStep (at_ due k) firstDuty 0 2 rfl (firstCurrent k) rfl (firstUnadmitted k)
    (by show 0 + 2 ≤ 4 + k; omega) rfl rfl⟩

private theorem secondEnabled (k : Nat) : ∃ t, Step (at_ due k) .daemon (enqueueEvent secondDuty) t :=
  ⟨_, enqueueStep (at_ due k) secondDuty 2 2 rfl (secondCurrent k) rfl (secondUnadmitted k)
    (by show 2 + 2 ≤ 4 + k; omega) rfl rfl⟩

theorem firstControl : Control init due firstDuty 2 where
  original := liftPath prefixPath
  mutant := liftPath prefixPath
  first := rfl
  overdue := ⟨rfl, firstCurrent 0, 0, rfl, by decide⟩
  full := by decide
  durable := durableDuty due firstDuty 0 2 working 8 rfl (firstCurrent 0) rfl (firstUnadmitted 0)
    (by decide) rfl rfl rfl rfl rfl ⟨rfl, rfl⟩ rfl
  exercised := exercisedAt rfl (firstEnabled 0)
  neverOwed := fun _ trace => (mutantNeverOwes trace rfl ⟨rfl, rfl⟩).2
  stuck := ⟨waitingRun due firstDuty rfl firstEnabled, rfl,
    fairOf _ rfl ⟨rfl, rfl⟩ (waitingRunFiresForever due firstDuty rfl firstEnabled),
    waitingRunFiresForever due firstDuty rfl firstEnabled,
    fun n => ⟨⟨rfl, firstCurrent (n / 2), 0, rfl, by show 0 + 2 ≤ 4 + n / 2; omega⟩, rfl, rfl, rfl⟩⟩

theorem secondControl : Control init due secondDuty 2 where
  original := liftPath prefixPath
  mutant := liftPath prefixPath
  first := rfl
  overdue := ⟨rfl, secondCurrent 0, 2, rfl, by decide⟩
  full := by decide
  durable := durableDuty due secondDuty 2 2 working 9 rfl (secondCurrent 0) rfl (secondUnadmitted 0)
    (by decide) rfl rfl rfl rfl rfl ⟨rfl, rfl⟩ rfl
  exercised := exercisedAt rfl (secondEnabled 0)
  neverOwed := fun _ trace => (mutantNeverOwes trace rfl ⟨rfl, rfl⟩).2
  stuck := ⟨waitingRun due secondDuty rfl secondEnabled, rfl,
    fairOf _ rfl ⟨rfl, rfl⟩ (waitingRunFiresForever due secondDuty rfl secondEnabled),
    waitingRunFiresForever due secondDuty rfl secondEnabled,
    fun n => ⟨⟨rfl, secondCurrent (n / 2), 2, rfl, by show 2 + 2 ≤ 4 + n / 2; omega⟩, rfl, rfl, rfl⟩⟩

/-- In the original both parents' architects owe a decision at once. -/
theorem bothOwed : ∃ owing, Fleet.Path (MoveWith .original) due owing ∧
    (∃ duty, owing.fleet.engine.owed firstDuty = some duty) ∧ (∃ duty, owing.fleet.engine.owed secondDuty = some duty) := by
  let d1 : ParentDuty := ⟨due.now, due.now + 2⟩
  let s1 := enqueue due firstDuty d1
  let s2 := commitOwed s1 firstDuty d1
  let d2 : ParentDuty := ⟨s2.now, s2.now + 2⟩
  let s3 := enqueue s2 secondDuty d2
  let s4 := commitOwed s3 secondDuty d2
  have q1 := enqueueStep due firstDuty 0 2 rfl (firstCurrent 0) rfl (firstUnadmitted 0) (by decide) rfl rfl
  have c1 := commitStep s1 firstDuty d1 rfl (firstCurrent 0) rfl rfl
  have q2 := enqueueStep s2 secondDuty 2 2 rfl (secondCurrent 0) rfl (secondUnadmitted 0) (by decide) rfl rfl
  have c2 := commitStep s3 secondDuty d2 rfl (secondCurrent 0) rfl rfl
  exact ⟨s4, .next (.next (.next (.next .initial (.native q1 (Or.inl rfl))) (.native c1 (Or.inl rfl)))
    (.native q2 (Or.inl rfl))) (.native c2 (Or.inl rfl)), ⟨d1, rfl⟩, ⟨d2, rfl⟩⟩

/-- Every slot is held by a parent whose live architect waits on an
    unadmitted child past the wait's deadline. -/
theorem fixture :
    Reachable due ∧ due.fleet.engine.capacity = 2 ∧ due.fleet.engine.world.daemon.slots = [1, 0] ∧
      due.fleet.engine.world.daemon.acceptedWaits 0 = some ProductiveHolder.childWait ∧
      due.fleet.engine.world.daemon.acceptedWaits 1 = some secondWait ∧
      ProductiveHolder.childWait.deadline ≤ due.now ∧ secondWait.deadline ≤ due.now ∧
      due.fleet.engine.world.daemon.attempts 8 = some ⟨⟨0, 0⟩, .architect, .running⟩ ∧
      due.fleet.engine.world.daemon.attempts 9 = some ⟨⟨1, 0⟩, .architect, .running⟩ :=
  ⟨reachablePath (.initial 2) prefixPath, rfl, dueSlots, rfl, rfl, by decide, by decide, rfl, rfl⟩

end BothWaiting

end Engine.V7.TimedFleet.ParentCapacityControls
