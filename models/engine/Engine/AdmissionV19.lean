import Engine.ProgressV7

namespace Engine.V7.Admission

open Engine.V6

inductive Route where
  | needsGrant | alreadyWorking
  deriving DecidableEq, Repr

structure Eligibility where
  basis : V3.Basis
  blockersHold : Bool
  deriving DecidableEq, Repr

structure Reservation where
  id : Nat
  key : EscalationKey
  basis : V3.Basis
  route : Route
  deriving DecidableEq, Repr

inductive Refusal where
  | noCurrentEligibility | staleRevisionOrStatus
  deriving DecidableEq, Repr

inductive Reply where
  | committed (grant : V3.Grant)
  | refused (why : Refusal)
  deriving DecidableEq, Repr

structure State where
  world : World
  capacity : Nat
  eligibility : Table IssueId Eligibility := fun _ => none
  occupied : List Reservation := []
  requests : Table Nat Reservation := fun _ => none
  replies : Table Nat Reply := fun _ => none

-- Dispatch publishes the revision and its opaque blocker result. The daemon
-- never reconstructs eligibility from a list of blocker issues.
def State.current (s : State) (i : IssueId) (x : Issue) : Prop :=
  s.world.dispatch.issues i = some x ∧ x.row.managed = true ∧
    s.eligibility i = some ⟨x.row.basis, true⟩

def Issue.route (x : Issue) : Route → Prop
  | .needsGrant => x.row.status = .todo
  | .alreadyWorking => x.active

def State.candidate (s : State) (i : IssueId) (x : Issue) (route : Route) : Prop :=
  s.current i x ∧ Issue.route x route ∧ ∀ r ∈ s.occupied, r.key.issue ≠ i

def Route.tie : Route → Nat
  | .alreadyWorking => 0
  | .needsGrant => 1

def State.precedesOrTies (s : State) (i : IssueId) (route : Route) (j : IssueId) (other : Route) : Prop :=
  let d := s.world.dispatch
  match d.rank i, d.rank j with
  | some rank, some competing => rank < competing ∨ (rank = competing ∧
      (route.tie < other.tie ∨ route.tie = other.tie ∧ d.creationOrdinal i ≤ d.creationOrdinal j))
  | some _, none => True
  | none, some _ => False
  | none, none => d.creationOrdinal i ≤ d.creationOrdinal j

theorem State.precedesSelf (s : State) (i : IssueId) (route : Route) :
    s.precedesOrTies i route i route := by
  cases h : s.world.dispatch.rank i <;> simp [State.precedesOrTies, h]

/-- The older unranked issue has the higher numeric ID and is on the
grant route. Neither the ID nor the other issue's route can outrank it. -/
theorem creationOrderComparison :
    let row : V3.IssueRow := ⟨.todo, true, ⟨1, 0⟩⟩
    let first := ({} : Dispatch).createIssue 40 none row
    let both := first.createIssue 2 none row
    let unranked : State := { world := { dispatch := both }, capacity := 1 }
    let one : State := { unranked with world := { dispatch := { both with rank := put both.rank 2 (some 99) } } }
    let tied : State := { one with world := { dispatch := { one.world.dispatch with
      rank := put one.world.dispatch.rank 40 (some 99) } } }
    both.creationOrdinals 40 = some 0 ∧ both.creationOrdinals 2 = some 1 ∧
    unranked.precedesOrTies 40 .needsGrant 2 .alreadyWorking ∧
    ¬ unranked.precedesOrTies 2 .alreadyWorking 40 .needsGrant ∧
    one.precedesOrTies 2 .needsGrant 40 .alreadyWorking ∧
    ¬ one.precedesOrTies 40 .alreadyWorking 2 .needsGrant ∧
    tied.precedesOrTies 2 .alreadyWorking 40 .needsGrant := by
  refine ⟨rfl, rfl, ?_, ?_, trivial, ?_, ?_⟩
  · exact Nat.zero_le 1
  · exact (by decide : ¬ 1 ≤ 0)
  · exact id
  · exact Or.inr ⟨rfl, Or.inl (by decide : 0 < 1)⟩

def State.wanted (s : State) (key : EscalationKey) : Prop :=
  ∃ x r, r ∈ s.occupied ∧ r.key = key ∧
    s.world.dispatch.issues key.issue = some x ∧ x.key key.issue = key ∧ x.active ∧
    ¬ s.world.openPersonWait key ∧
    (r.route = .alreadyWorking ∨ ∃ grant, s.replies r.id = some (.committed grant))

def State.engineView (s : State) : V7.State :=
  { capacity := s.capacity
    world := { s.world with daemon := { s.world.daemon with
      slots := s.occupied.map (·.key.issue) } } }

theorem wantedProjectsAdmittedSlot (s : State) (key : EscalationKey) (wanted : s.wanted key) :
    s.engineView.wantedArchitect key ∧ key.issue ∈ s.engineView.world.daemon.slots := by
  obtain ⟨x, r, held, same, found, epoch, active, noWait, _⟩ := wanted
  refine ⟨⟨x, found, epoch, active, noWait⟩, List.mem_map.mpr ?_⟩
  exact ⟨r, held, congrArg EscalationKey.issue same⟩

def State.answer (s : State) (r : Reservation) : Reply × World :=
  match s.world.dispatch.issues r.key.issue with
  | none => (.refused .noCurrentEligibility, s.world)
  | some x =>
    if s.eligibility r.key.issue = some ⟨x.row.basis, true⟩ then
      match V3.grantAdmission x.row r.basis true with
      | none => (.refused .staleRevisionOrStatus, s.world)
      | some (row, grant) =>
        (.committed grant, { s.world with dispatch := { s.world.dispatch with
          issues := put s.world.dispatch.issues r.key.issue (some { x with row }) } })
    else (.refused .noCurrentEligibility, s.world)

inductive Action where
  | eligibility (issue : IssueId) | reserve (id : Nat) | reply (id : Nat) | release (id : Nat)
  | stopWaiting (issue : IssueId) | world (event : Event) | external | reboot
  deriving DecidableEq, Repr

inductive Step : State → Part → Action → State → Prop where
  | eligibility (s : State) (i : IssueId) (x : Issue) (blockersHold : Bool)
      (found : s.world.dispatch.issues i = some x) :
      Step s .dispatch (.eligibility i) { s with eligibility := put s.eligibility i (some ⟨x.row.basis, blockersHold⟩) }
  | reserve (s : State) (i id : Nat) (x : Issue) (route : Route)
      (eligible : s.candidate i x route) (free : s.occupied.length < s.capacity)
      (fresh : s.requests id = none)
      (rank : ∀ j y other, s.candidate j y other → s.precedesOrTies i route j other) :
      Step s .daemon (.reserve id) { s with
        world := { s.world with daemon := { s.world.daemon with slots := i :: s.world.daemon.slots } }
        occupied := ⟨id, x.key i, x.row.basis, route⟩ :: s.occupied
        requests := put s.requests id (some ⟨id, x.key i, x.row.basis, route⟩) }
  | answer (s : State) (id : Nat) (r : Reservation)
      (sent : s.requests id = some r) (route : r.route = .needsGrant) (unanswered : s.replies id = none) :
      Step s .dispatch (.reply id) { s with
        world := (s.answer r).2
        replies := put s.replies id (some (s.answer r).1) }
  | release (s : State) (r : Reservation) (held : r ∈ s.occupied)
      (reason : (∃ why, s.replies r.id = some (.refused why)) ∨
        ∃ x, s.world.dispatch.issues r.key.issue = some x ∧
          (x.key r.key.issue ≠ r.key ∨ x.row.status = .done ∨ x.row.status = .backlog ∨
            x.row.status = .icebox ∨ x.row.status = .triage)) :
      Step s .daemon (.release r.id) { s with
        world := { s.world with daemon := { s.world.daemon with
          slots := s.world.daemon.slots.filter (· != r.key.issue) } }
        occupied := s.occupied.filter (fun q => q.key.issue != r.key.issue) }
  | stopWaiting (s : State) (i : IssueId) (x : Issue) (actor : StopActor)
      (found : s.world.dispatch.issues i = some x) (todo : x.row.status = .todo)
      (authorized : x.custody.authorizesStop actor) :
      Step s .dispatch (.stopWaiting i) { s with world := s.world.stopFamily (x.key i) x actor }
  | worldEvent (s : State) (act : Event) (after : World) (p : Part)
      (move : Move s.world p act after)
      (allowed : match act with | .admit _ | .reserve _ | .release _ | .intent .. => False | _ => True) :
      Step s p (.world act) { s with world := after }
  | external (s : State) (p : Part) (after : World)
      (frame : ∀ f : Fact, p ≠ f.owner → after.read f = s.world.read f) :
      Step s p .external { s with world := after }
  | reboot (s : State) : Step s .daemon .reboot s

theorem Step.stopWaitingAlsoStopsDescendant {s t : State} {i : IssueId}
    (move : Step s .dispatch (.stopWaiting i) t) (j : IssueId) (child : Issue)
    (different : j ≠ i) (linked : Descendant s.world.dispatch.parents j i)
    (found : s.world.dispatch.issues j = some child) (openChild : child.row.status ≠ .done) :
    ∃ actor, t.world.dispatch.issues j = some (child.withStop (child.key j) actor) := by
  cases move
  exact ⟨_, World.stopFamilyCommitsDescendant _ _ _ _ _ _ different linked found openChild⟩

private theorem answerFramesWorld (s : State) (r : Reservation) (f : Fact)
    (other : .dispatch ≠ f.owner) : (s.answer r).2.read f = s.world.read f := by
  unfold State.answer
  split
  · rfl
  · split
    · split <;> cases f <;> first | rfl | exact (other rfl).elim
    · rfl

theorem admissionPreservesOtherOwners {s t : State} {p : Part} {e : Action}
    (move : Step s p e t) :
    (∀ f : Fact, p ≠ f.owner → t.world.read f = s.world.read f) ∧
    (p ≠ .daemon → t.requests = s.requests ∧ t.occupied = s.occupied) ∧
    (p ≠ .dispatch → t.eligibility = s.eligibility ∧ t.replies = s.replies) := by
  cases move <;> refine ⟨?_, ?_, ?_⟩
  all_goals first
  | intro f other; exact everyWriteUsesFactOwner (by assumption) f other
  | intro f other; solve | exact (by apply_assumption; exact other)
  | intro f other; exact answerFramesWorld _ _ f other
  | intro f other; cases f <;> first | rfl | exact (other rfl).elim
  | intro other; exact (other rfl).elim
  | intro; exact ⟨rfl, rfl⟩

structure Run where
  state : Nat → State
  owner : Nat → Part
  event : Nat → Action
  valid : ∀ n, Step (state n) (owner n) (event n) (state (n + 1))

def Run.dispatchAvailable (run : Run) : Prop :=
  ∀ id n, (∀ m ≥ n, ∃ t, Step (run.state m) .dispatch (.reply id) t) →
    ∃ m ≥ n, run.event m = .reply id

private theorem holdsRequest {s t : State} {p : Part} {e : Action} {id : Nat} {r : Reservation}
    (move : Step s p e t) (sent : s.requests id = some r) : t.requests id = some r := by
  cases move <;> try exact sent
  case reserve i other x route eligible free fresh rank =>
    by_cases same : id = other
    · subst other
      rw [fresh] at sent
      cases sent
    · simpa [put, same] using sent

private theorem replyRecorded {s t : State} {p : Part} {id : Nat} (step : Step s p (.reply id) t) :
    ∃ reply, t.replies id = some reply := by
  cases step
  simp [put]

/-- A reserved todo grant is an in-flight engine duty. Its reply is enabled
    even after stop or a blocker change: those cases compute a refusal. -/
theorem r9A_admissionGrantAnswered (run : Run) (id n : Nat) (r : Reservation)
    (sent : (run.state n).requests id = some r) (todoRoute : r.route = .needsGrant)
    (pending : (run.state n).replies id = none) (service : run.dispatchAvailable) :
    ∃ m > n, ∃ reply, (run.state m).replies id = some reply := by
  apply Classical.byContradiction
  intro never
  have request (k : Nat) : (run.state (n + k)).requests id = some r := by
    induction k with
    | zero => exact sent
    | succ k ih => exact holdsRequest (run.valid (n + k)) ih
  obtain ⟨m, later, fired⟩ := service id n (fun m later => by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    refine ⟨_, .answer _ id r (request k) todoRoute ?_⟩
    cases k with
    | zero => exact pending
    | succ k =>
      cases h : (run.state (n + (k + 1))).replies id with
      | none => rfl
      | some reply => exact (never ⟨_, by omega, reply, h⟩).elim)
  have step := run.valid m
  rw [fired] at step
  exact never ⟨m + 1, by omega, replyRecorded step⟩

private def todo : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def active : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def key : EscalationKey := ⟨0, 0⟩
private def hold (route : Route) (testIssue : Issue) : Reservation :=
  ⟨4, testIssue.key 0, testIssue.row.basis, route⟩
private def single (testIssue : Issue) (eligible : Bool) : State := {
  world := { dispatch := { issues := put (fun _ => none) 0 (some testIssue) } }
  capacity := 1
  eligibility := put (fun _ => none) 0 (some ⟨testIssue.row.basis, eligible⟩) }
private def reserved (route : Route) (testIssue : Issue) (eligible : Bool) : State :=
  { single testIssue eligible with
    world := { (single testIssue eligible).world with daemon := { slots := [0] } }
    occupied := [hold route testIssue]
    requests := put (fun _ => none) 4 (some (hold route testIssue)) }

private theorem activeHasNoPersonWait : ¬ (single active true).world.openPersonWait key := by
  rintro ⟨_, _, impossible, _⟩
  cases impossible

private theorem oneCandidate (x : Issue) (route : Route) (localRoute : Issue.route x route) :
    x.row.managed = true → Step (single x true) .daemon (.reserve 4) (reserved route x true) := by
  intro managed
  have only (j : Nat) (y : Issue) (other : Route) (c : (single x true).candidate j y other) :
      (single x true).precedesOrTies 0 route j other := by
    have current := c.1.1
    change (if j = 0 then some x else none) = some y at current
    by_cases equal : j = 0
    · subst j
      have same : x = y := Option.some.inj current
      subst y
      have routeEq : route = other := by
        cases route <;> cases other <;> try rfl
        all_goals
          have different := c.2.1
          simp [Issue.route, Issue.active] at localRoute different
          simp_all
      subst other
      exact State.precedesSelf _ _ _
    · simp [equal] at current
  exact .reserve (single x true) 0 4 x route ⟨⟨rfl, managed, rfl⟩, localRoute, by simp [single]⟩
    (by decide : 0 < 1) rfl only

theorem alreadyWorkingReservesWithoutStatusWrite :
    Step (single active true) .daemon (.reserve 4) (reserved .alreadyWorking active true) ∧
    (reserved .alreadyWorking active true).world.dispatch.issues = (single active true).world.dispatch.issues ∧
    (reserved .alreadyWorking active true).wanted key := by
  exact ⟨oneCandidate active .alreadyWorking (Or.inl rfl) rfl, rfl,
    active, hold .alreadyWorking active, by simp [reserved], rfl, rfl, rfl,
    Or.inl rfl, activeHasNoPersonWait, Or.inl rfl⟩

private def unanswered : State := reserved .needsGrant todo true
private def blocked : State := { unanswered with eligibility := put unanswered.eligibility 0 (some ⟨todo.row.basis, false⟩) }
private def refused : State := { blocked with replies := put blocked.replies 4 (some (.refused .noCurrentEligibility)) }
private def freed : State := { refused with
  world := { refused.world with daemon := { refused.world.daemon with slots := [] } }
  occupied := [] }

theorem todoReservationStaysHeldUntilGrantDisposition :
    Step (single todo true) .daemon (.reserve 4) unanswered ∧
    Step unanswered .daemon .reboot unanswered ∧ unanswered.occupied = [hold .needsGrant todo] ∧
    unanswered.replies 4 = none ∧
    (∃ t, Step unanswered .dispatch (.reply 4) t ∧ t.wanted key) ∧
    Step unanswered .dispatch (.eligibility 0) blocked ∧
    Step blocked .dispatch (.reply 4) refused ∧ Step refused .daemon (.release 4) freed := by
  refine ⟨oneCandidate todo .needsGrant rfl rfl, .reboot _, rfl, rfl, ?_, .eligibility _ 0 todo false rfl,
    .answer _ 4 (hold .needsGrant todo) rfl rfl rfl,
    .release _ (hold .needsGrant todo) (by simp [refused, blocked, unanswered, reserved]) (Or.inl ⟨_, rfl⟩)⟩
  refine ⟨_, .answer unanswered 4 (hold .needsGrant todo) rfl rfl rfl, active, hold .needsGrant todo,
    ?_, rfl, rfl, rfl, Or.inl rfl, ?_, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
  · exact List.mem_cons_self ..
  · exact activeHasNoPersonWait

private def stoppedTodo : Issue := { todo with
  row := todo.row.edit .backlog true
  stopped := some ⟨key, .controller, 1⟩ }

private noncomputable def stoppedBeforeReply : State :=
  { unanswered with world := unanswered.world.stopFamily key todo .controller }

theorem stopRacingGrantRefusesAndReleases :
    Step unanswered .dispatch (.stopWaiting 0) stoppedBeforeReply ∧
    (stoppedBeforeReply.answer (hold .needsGrant todo)).1 = .refused .noCurrentEligibility ∧
    ∃ t, Step stoppedBeforeReply .daemon (.release 4) t ∧ t.occupied = [] := by
  refine ⟨.stopWaiting unanswered 0 todo .controller rfl rfl trivial, rfl, ?_⟩
  exact ⟨_, .release stoppedBeforeReply (hold .needsGrant todo) (List.mem_cons_self ..)
    (Or.inr ⟨stoppedTodo, rfl, Or.inr (Or.inr (Or.inl rfl))⟩), rfl⟩

end Engine.V7.Admission
