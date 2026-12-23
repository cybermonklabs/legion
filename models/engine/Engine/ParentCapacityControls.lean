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
  | original | dropsOverdueChildDuty
  deriving DecidableEq, Repr

/-- The removed rule: the daemon opening a decision 5 obligation for an overdue
    child. The repeated-failure obligation uses the other cause and is kept. -/
def removedRule : Event → Prop
  | .base (.engine (.enqueue key)) => key.cause = .childOverdue
  | _ => False

/-- The gate a shared runner applies to native fleet steps: the mutant keeps
    every native event except the removed rule. -/
def Variant.keeps (variant : Variant) (e : Event) : Prop :=
  variant = .original ∨ ¬ removedRule e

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
  case commitDuty k duty sent _ _ _ =>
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

/-! ## One control, stated once for every fixture -/

/-- Both variants reach `due` from `init`. At `due` the child of `key` is
    overdue and no slot is free. The original then records the duty, which the
    parent's current architect can decide. The mutant takes the same enqueue
    under the same guard, records nothing on any path from `init`, and has an
    infinite run that takes that enqueue forever with the premise still holding
    and the occupied slots unchanged. -/
structure Control (init due : State) (key : ParentDutyKey) (limit : Nat) : Prop where
  original : Fleet.Path (MoveWith .original) init due
  mutant : Fleet.Path (MoveWith .dropsOverdueChildDuty) init due
  overdue : overdueAt due key limit
  full : due.fleet.engine.capacity ≤ due.fleet.occupied.length
  durable : ∃ owing, Fleet.Path (MoveWith .original) due owing ∧
    (∃ duty, owing.fleet.engine.owed key = some duty) ∧
    ∃ decided, Step owing .agent (.base (.engine (.decide key))) decided
  exercised : (∃ t, Step due .daemon (enqueueEvent key) t) ∧
    MoveWith .dropsOverdueChildDuty due .daemon (enqueueEvent key) due
  neverOwed : ∀ t, Fleet.Path (MoveWith .dropsOverdueChildDuty) init t → t.fleet.engine.owed key = none
  stuck : ∃ run : Run .dropsOverdueChildDuty, run.state 0 = due ∧
    (∀ n, ∃ m ≥ n, run.event m = enqueueEvent key) ∧
    ∀ n, overdueAt (run.state n) key limit ∧ (run.state n).fleet.occupied = due.fleet.occupied ∧
      (run.state n).fleet.engine.owed key = none

/-! ## Native steps used by the fixtures -/

private def KeptStep (s : State) (p : Part) (e : Event) (t : State) : Prop := Step s p e t ∧ ¬ removedRule e

private theorem liftPath {v : Variant} {a b : State} (trace : Fleet.Path KeptStep a b) :
    Fleet.Path (MoveWith v) a b := by
  induction trace with
  | initial => exact .initial
  | next _ move ih => exact .next ih (.native move.1 (Or.inr move.2))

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
    (ordinary : regular (.engine (.engine e))) (guard : s.baseGuard (.engine (.engine e))) :
    Step s p (.base (.engine (.engine e))) (withWorld s w) := by
  cases e <;> exact .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ move current) allowed gate) ordinary guard

private theorem engineStep {s : State} {engine : V7.State} {owner : Part} {action : V7.Action}
    (step : V7.Step s.fleet.engine owner action engine)
    (allowed : Fleet.allowCore action) (gate : s.fleet.engineGate action)
    (ordinary : regular (.engine action)) (guard : s.baseGuard (.engine action)) :
    Step s owner (.base (.engine action)) (withEngine s engine) := by
  cases action <;> exact .base _ _ _ _ (.engine _ _ _ _ step allowed gate) ordinary guard

private def create (s : State) (i : IssueId) (parent : Option IssueId) : State :=
  let w := s.fleet.engine.world
  withWorld s { w with dispatch := { w.dispatch with
    issues := put w.dispatch.issues i (some todo), parents := put w.dispatch.parents i parent } }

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

private theorem todoRoute {route : Admission.Route} (h : Admission.Issue.route todo route) :
    route = .needsGrant := by
  cases route with
  | needsGrant => rfl
  | alreadyWorking => rcases h with h | h | h | h <;> cases h

/-- With no committed rank, the lowest-numbered candidate goes first. -/
private theorem firstUnranked {a : Admission.State} {i : IssueId}
    (unranked : ∀ j, a.world.dispatch.rank j = none)
    (self : a.world.dispatch.issues i = some todo)
    (later : ∀ j y other, a.candidate j y other → j ≠ i → i < j) :
    ∀ j y other, a.candidate j y other → a.precedesOrTies i .needsGrant j other := by
  intro j y other c
  by_cases same : j = i
  · subst same
    have eq : todo = y := Option.some.inj (self.symm.trans c.1.1)
    subst eq
    have route := todoRoute c.2.1
    subst route
    exact Or.inr ⟨rfl, Or.inr ⟨rfl, Nat.le_refl _⟩⟩
  · refine Or.inl ?_
    show (a.world.dispatch.rank i).getD i < (a.world.dispatch.rank j).getD j
    rw [unranked, unranked]
    exact later j y other c same

private theorem reserveStep (s : State) (i id : Nat)
    (found : s.fleet.engine.world.dispatch.issues i = some todo)
    (published : s.fleet.eligibility i = some ⟨todo.row.basis, true⟩)
    (unheld : ∀ r ∈ s.fleet.occupied, r.key.issue ≠ i)
    (free : s.fleet.occupied.length < s.fleet.engine.capacity) (fresh : s.fleet.grants id = none)
    (unranked : ∀ j, s.fleet.engine.world.dispatch.rank j = none)
    (later : ∀ j y other, s.fleet.admission.candidate j y other → j ≠ i → i < j)
    (openRelease : s.fleet.startsOpen) :
    KeptStep s .daemon (.base (.admission (.reserve id))) (reserve s i id) :=
  kept (.base _ _ _ _ (.admission _ _ _ _ (.reserve _ i id todo .needsGrant ⟨⟨found, rfl, published⟩, rfl, unheld⟩
    free fresh (firstUnranked unranked found later)) trivial openRelease) trivial trivial) (fun h => h)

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

/-! ## Control 1: a parent waiting on its child with one slot -/

namespace OneSlot

private def parentKey : EscalationKey := ⟨0, 0⟩
private def childKey : EscalationKey := ⟨1, 0⟩
/-- The parent's architect declares a wait on its child with deadline 2. -/
def childWait : WaitDeclaration := ⟨0, 8, parentKey, 1, 2⟩
def duty : ParentDutyKey := ⟨parentKey, childKey, .childOverdue, 0⟩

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
    (fun j _ _ _ different => Nat.pos_of_ne_zero different) ⟨0, rfl⟩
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
  ⟨rfl, working, todo, rfl, rfl, rfl, rfl, Or.inl rfl, fun _ => unadmitted k⟩

private theorem enabled (k : Nat) : ∃ t, Step (at_ due k) .daemon (enqueueEvent duty) t :=
  ⟨_, enqueueStep (at_ due k) duty 0 2 rfl (current k) rfl (unadmitted k)
    (by show 0 + 2 ≤ 2 + k; omega) rfl rfl⟩

private def queued : State := enqueue due duty ⟨due.now, due.now + 2⟩
private def owing : State := commitOwed queued duty ⟨due.now, due.now + 2⟩

theorem control : Control init due duty 2 where
  original := liftPath prefixPath
  mutant := liftPath prefixPath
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
  stuck := ⟨waitingRun due duty rfl enabled, rfl, waitingRunFiresForever due duty rfl enabled,
    fun n => ⟨⟨rfl, current (n / 2), 0, rfl, by show 0 + 2 ≤ 2 + n / 2; omega⟩, rfl, rfl⟩⟩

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

end Engine.V7.TimedFleet.ParentCapacityControls
