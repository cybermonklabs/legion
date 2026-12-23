import Engine.FleetNoStranding

namespace Engine.V7.TimedFleet.AdmissionControls

open Engine.V6

private def withWorld (s : State) (world : World) : State :=
  { s with fleet := { s.fleet with engine := { s.fleet.engine with world } } }

private def withIssue (s : State) (i : IssueId) (x : Issue) : State :=
  let w := s.fleet.engine.world
  withWorld s { w with dispatch := { w.dispatch with issues := put w.dispatch.issues i (some x) } }

private def publish (s : State) (i : IssueId) (x : Issue) (holds : Bool) : State :=
  { s with fleet := { s.fleet with eligibility := put s.fleet.eligibility i (some ⟨x.row.basis, holds⟩) } }

private theorem publishStep (s : State) (i : IssueId) (x : Issue) (holds : Bool)
    (found : s.fleet.engine.world.dispatch.issues i = some x) :
    Step s .dispatch (.base (.admission (.eligibility i))) (publish s i x holds) :=
  .base _ _ _ _ (.admission _ _ _ _ (.eligibility _ i x holds found) trivial trivial) trivial trivial

private def toWorking (x : Issue) : Issue := { x with row := x.row.edit .in_progress false }

/-- Dispatch inputs at the boundary the fleet leaves opaque. The blocker list
is an input to Dispatch only; the daemon sees only the native eligibility bit. -/
inductive DispatchObservation : State → Event → State → Prop where
  | directWorking (s : State) (i : IssueId) (x : Issue) (actor : Nat)
      (found : s.fleet.engine.world.dispatch.issues i = some x)
      (todo : x.row.status = .todo) (person : actor = x.custody.person) :
      DispatchObservation s (.base (.admission .external)) (withIssue s i (toWorking x))
  | protectedEligibility (s : State) (i blocker pr : Nat) (x b : Issue)
      (blockers : IssueId → List IssueId) (only : blockers i = [blocker])
      (distinct : i ≠ blocker)
      (found : s.fleet.engine.world.dispatch.issues i = some x)
      (blocked : s.fleet.eligibility i = some ⟨x.row.basis, false⟩)
      (blockerFound : s.fleet.engine.world.dispatch.issues blocker = some b)
      (notClosed : b.row.status ≠ .done)
      (basisCurrent : b.closeBasis.issueRevision = b.row.basis.revision)
      (delivered : b.closeBasis.deliveryResults pr = some .mergedIntoProtectedBase) :
      DispatchObservation s (.base (.admission (.eligibility i))) (publish s i x true)

theorem protectedEligibilityProjects {s t : State} {i : IssueId}
    (observation : DispatchObservation s (.base (.admission (.eligibility i))) t) :
    Step s .dispatch (.base (.admission (.eligibility i))) t := by
  cases observation
  exact publishStep _ _ _ _ (by assumption)

private def answerAs (s : State) (id : Nat) (r : Admission.Reservation) : State :=
  let (reply, world) := s.fleet.admission.answer r
  { withWorld s world with fleet := { (withWorld s world).fleet with
    grantReplies := put s.fleet.grantReplies id (some reply) } }

private def stage (s : State) (key : EscalationKey) (id : SessionId) : State :=
  let w := s.fleet.engine.world
  { withWorld s { w with daemon := { w.daemon with
      attempts := put w.daemon.attempts id (some ⟨key, .architect, .pending⟩) } } with
    starts := put s.starts id (some ⟨key, .architect, s.now + s.startLimit⟩) }

inductive Variant where
  | original | missesProtectedVerdict | ignoresGrantRevision | startsWithoutReservation | usesStaleBlockerVerdict
  | dropsStoppedSlotRelease
  | commitsStoppedGrant
  deriving DecidableEq, Repr

inductive MoveWith (variant : Variant) : State → Part → Event → State → Prop where
  | native {s t p e} : Step s p e t → MoveWith variant s p e t
  | observed {s t e} : DispatchObservation s e t → MoveWith variant s .dispatch e t
  | missesProtectedVerdict (s t : State) (i : IssueId) (mutant : variant = .missesProtectedVerdict)
      (observation : DispatchObservation s (.base (.admission (.eligibility i))) t) :
      MoveWith variant s .dispatch (.base (.admission (.eligibility i))) s
  | ignoresGrantRevision (s : State) (id : Nat) (r : Admission.Reservation) (x : Issue)
      (mutant : variant = .ignoresGrantRevision)
      (sent : s.fleet.grants id = some r) (route : r.route = .needsGrant)
      (unanswered : s.fleet.grantReplies id = none)
      (found : s.fleet.engine.world.dispatch.issues r.key.issue = some x)
      (different : r.basis.revision ≠ x.row.basis.revision) :
      MoveWith variant s .dispatch (.base (.admission (.reply id)))
        (answerAs s id { r with basis := { r.basis with revision := x.row.basis.revision } })
  | commitsStoppedGrant (s : State) (id : Nat) (r : Admission.Reservation) (x : Issue) (stop : StopReceipt)
      (mutant : variant = .commitsStoppedGrant)
      (sent : s.fleet.grants id = some r) (sameId : r.id = id) (held : r ∈ s.fleet.occupied)
      (route : r.route = .needsGrant) (unanswered : s.fleet.grantReplies id = none)
      (found : s.fleet.engine.world.dispatch.issues r.key.issue = some x)
      (stopped : x.stopped = some stop) (sameRun : stop.stopped = r.key)
      (newRun : r.key.epoch < x.row.basis.epoch) :
      MoveWith variant s .dispatch (.base (.admission (.reply id)))
        (answerAs s id { r with basis := x.row.basis })
  | startsWithoutReservation (s : State) (key : EscalationKey) (id : SessionId) (x : Issue)
      (mutant : variant = .startsWithoutReservation)
      (found : s.fleet.engine.world.dispatch.issues key.issue = some x)
      (current : key = x.key key.issue) (active : x.active)
      (noGrant : ∀ r ∈ s.fleet.occupied, r.key.issue ≠ key.issue)
      (openRelease : s.fleet.startsOpen) (unused : s.fleet.engine.world.daemon.attempts id = none)
      (noWait : ¬ s.fleet.engine.world.openPersonWait key)
      (due : ((s.fleet.engine.retries key).getD {}).nextAt ≤ s.now)
      (unique : ¬ LiveOrReplacing s.fleet.engine.world key) (fresh : s.starts id = none)
      (unanswered : s.results id = none) :
      MoveWith variant s .daemon (.start key id) (stage s key id)

private def snapshot (fleet : Fleet.State) : State := { fleet }
private def todo : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def root : EscalationKey := ⟨0, 0⟩

private theorem worldStep {s : State} {p : Part} {e : V6.Event} {w : World}
    (move : Move s.fleet.engine.world p e w) (current : V7.Event.currentV7 e = true)
    (allowed : Fleet.allowCore (.engine e)) (gate : s.fleet.engineGate (.engine e))
    (ordinary : regular (.engine (.engine e))) (guard : s.baseGuard (.engine (.engine e)))
    (notReboot : e ≠ .reboot := by intro h; cases h) :
    Step s p (.base (.engine (.engine e))) (withWorld s w) := by
  cases e <;> first
  | exact .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ move current) allowed gate) ordinary guard
  | exact (notReboot rfl).elim

private def create (s : State) (i : IssueId) : State :=
  let w := s.fleet.engine.world
  withWorld s { w with dispatch := w.dispatch.createIssue i none todo.row }

private theorem createStep (s : State) (i : IssueId)
    (fresh : s.fleet.engine.world.dispatch.issues i = none) :
    Step s .dispatch (.base (.engine (.engine (.create i)))) (create s i) :=
  worldStep (.create _ i none todo.row fresh rfl) rfl trivial trivial trivial trivial

private def proposeRank (s : State) (i priority : Nat) : State :=
  let w := s.fleet.engine.world
  withWorld s { w with controller := { w.controller with
    proposedRank := put w.controller.proposedRank i (some priority) } }

private def commitRank (s : State) (i priority : Nat) : State :=
  let w := s.fleet.engine.world
  withWorld s { w with dispatch := { w.dispatch with rank := put w.dispatch.rank i (some priority) } }

private theorem rankSteps (s : State) (i priority : Nat) :
    Step s .controller (.base (.engine (.engine (.rankProposed i)))) (proposeRank s i priority) ∧
    Step (proposeRank s i priority) .dispatch (.base (.engine (.engine (.rankCommitted i))))
      (commitRank (proposeRank s i priority) i priority) :=
  ⟨worldStep (.proposeRank _ i priority) rfl trivial trivial trivial trivial,
    worldStep (.commitRank _ i priority (by simp [proposeRank, withWorld, put]))
      rfl trivial trivial trivial trivial⟩

private def reserve (s : State) (i id : Nat) (x : Issue) (route : Admission.Route) : State :=
  let w := s.fleet.engine.world
  let r : Admission.Reservation := ⟨id, x.key i, x.row.basis, route⟩
  { s with fleet := { s.fleet with
    engine := { s.fleet.engine with world := { w with daemon := { w.daemon with slots := i :: w.daemon.slots } } }
    occupied := r :: s.fleet.occupied
    grants := put s.fleet.grants id (some r) } }

private theorem reserveStep (s : State) (i id : Nat) (x : Issue) (route : Admission.Route)
    (eligible : s.fleet.admission.candidate i x route) (free : s.fleet.occupied.length < s.fleet.engine.capacity)
    (fresh : s.fleet.grants id = none)
    (first : ∀ j y other, s.fleet.admission.candidate j y other → s.fleet.admission.precedesOrTies i route j other)
    (openRelease : s.fleet.startsOpen) :
    Step s .daemon (.base (.admission (.reserve id))) (reserve s i id x route) :=
  .base _ _ _ _ (.admission _ _ _ _ (.reserve _ i id x route eligible free fresh first) trivial openRelease)
    trivial trivial

private theorem selfRank (s : State) (i : Nat) (route : Admission.Route) :
    s.fleet.admission.precedesOrTies i route i route :=
  Admission.State.precedesSelf _ _ _

private theorem todoRoute {route : Admission.Route} (h : Admission.Issue.route todo route) :
    route = .needsGrant := by
  cases route with
  | needsGrant => rfl
  | alreadyWorking => rcases h with h | h | h | h <;> cases h

private theorem workingRoute {route : Admission.Route} (h : Admission.Issue.route (toWorking todo) route) :
    route = .alreadyWorking := by
  cases route with
  | needsGrant => cases h
  | alreadyWorking => rfl

private def deliveryBasis (x : Issue) : CloseBasis :=
  { issueRevision := x.row.basis.revision
    deliveryResults := put x.closeBasis.deliveryResults 7 (some .mergedIntoProtectedBase) }

/-- Dispatch records a protected delivery on issue 1 without closing it.
The same eligibility observation is then handled in both branches; dropping
it causes the reservation of rank 5 instead of the eligible rank 2. -/
theorem protectedDeliveryRankBypassControl :
    ∃ created working ranked delivered current winner loser : State,
      Reachable created ∧
      DispatchObservation created (.base (.admission .external)) working ∧
      Fleet.Path Step working ranked ∧
      Step ranked .dispatch (.base (.engine (.engine (.basisRecorded 1)))) delivered ∧
      (∃ x, delivered.fleet.engine.world.dispatch.issues 1 = some x ∧ x.active ∧
        x.closeBasis.deliveryResults 7 = some .mergedIntoProtectedBase) ∧
      MoveWith .original delivered .dispatch (.base (.admission (.eligibility 0))) current ∧
      MoveWith .missesProtectedVerdict delivered .dispatch (.base (.admission (.eligibility 0))) delivered ∧
      current.fleet.admission.candidate 0 todo .needsGrant ∧
      ¬ current.fleet.admission.precedesOrTies 1 .alreadyWorking 0 .needsGrant ∧
      MoveWith .original current .daemon (.base (.admission (.reserve 3))) winner ∧
      MoveWith .missesProtectedVerdict delivered .daemon (.base (.admission (.reserve 3))) loser ∧
      winner.fleet.engine.world.daemon.slots = [0] ∧ loser.fleet.engine.world.daemon.slots = [1] ∧
      winner.fleet.grants 3 = some ⟨3, root, todo.row.basis, .needsGrant⟩ ∧
      loser.fleet.grants 3 = some ⟨3, ⟨1, 0⟩, (toWorking todo).row.basis, .alreadyWorking⟩ := by
  let initial := snapshot Fleet.AdmissionFixture.created
  let created := create initial 1
  let active := toWorking todo
  let working := withIssue created 1 active
  let r0 := commitRank (proposeRank working 0 2) 0 2
  let r1 := commitRank (proposeRank r0 1 5) 1 5
  let blocked := publish r1 0 todo false
  let ranked := publish blocked 1 active true
  let basis := deliveryBasis active
  let deliveredIssue : Issue := { active with closeBasis := basis }
  let delivered := withIssue ranked 1 deliveredIssue
  let current := publish delivered 0 todo true
  have reached : Reachable created := by
    exact .next (.next (.initial 1) (.base _ _ _ _ Fleet.AdmissionFixture.createStep trivial trivial))
      (createStep initial 1 rfl)
  have externalMove : DispatchObservation created (.base (.admission .external)) working :=
    .directWorking _ 1 todo 0 rfl rfl rfl
  have rank0 := rankSteps working 0 2
  have rank1 := rankSteps r0 1 5
  have path : Fleet.Path Step working ranked :=
    .next (.next (.next (.next (.next (.next .initial rank0.1) rank0.2) rank1.1) rank1.2)
      (publishStep r1 0 todo false rfl)) (publishStep blocked 1 active true rfl)
  have delivery : Step ranked .dispatch (.base (.engine (.engine (.basisRecorded 1)))) delivered :=
    worldStep (.recordBasis _ 1 active basis rfl rfl) rfl trivial trivial trivial trivial
  have observe : DispatchObservation delivered (.base (.admission (.eligibility 0))) current :=
    .protectedEligibility _ 0 1 7 todo deliveredIssue (fun i => if i = 0 then [1] else [])
      rfl (by decide) rfl rfl rfl (by decide) rfl rfl
  have high : current.fleet.admission.candidate 0 todo .needsGrant :=
    ⟨⟨rfl, rfl, rfl⟩, rfl, fun _ h => by cases h⟩
  have low : delivered.fleet.admission.candidate 1 deliveredIssue .alreadyWorking :=
    ⟨⟨rfl, rfl, rfl⟩, Or.inl rfl, fun _ h => by cases h⟩
  have issues (j : Nat) : delivered.fleet.engine.world.dispatch.issues j =
      if j = 1 then some deliveredIssue else if j = 0 then some todo else none := by
    by_cases one : j = 1
    · subst j; rfl
    · by_cases zero : j = 0
      · subst j; rfl
      · simp [delivered, ranked, blocked, r1, r0, working, created, initial, snapshot, withIssue,
          withWorld, publish, commitRank, proposeRank, create, Fleet.AdmissionFixture.created,
          Fleet.AdmissionFixture.empty, Dispatch.createIssue, put, one, zero]
  have firstHigh : ∀ j x route, current.fleet.admission.candidate j x route →
      current.fleet.admission.precedesOrTies 0 .needsGrant j route := by
    intro j x route candidate
    have found := candidate.1.1
    change delivered.fleet.engine.world.dispatch.issues j = some x at found
    rw [issues] at found
    by_cases one : j = 1
    · subst j
      exact Or.inl (by decide : 2 < 5)
    · by_cases zero : j = 0
      · subst j
        have same : todo = x := Option.some.inj found
        subst x
        have routeEq := todoRoute candidate.2.1
        subst route
        exact selfRank _ _ _
      · simp [one, zero] at found
  have firstLow : ∀ j x route, delivered.fleet.admission.candidate j x route →
      delivered.fleet.admission.precedesOrTies 1 .alreadyWorking j route := by
    intro j x route candidate
    have found := candidate.1.1
    change delivered.fleet.engine.world.dispatch.issues j = some x at found
    rw [issues] at found
    by_cases one : j = 1
    · subst j
      have same : deliveredIssue = x := Option.some.inj found
      subst x
      have routeOk : Admission.Issue.route (toWorking todo) route := by
        cases route <;> exact candidate.2.1
      have routeEq := workingRoute routeOk
      subst route
      exact selfRank _ _ _
    · by_cases zero : j = 0
      · subst j
        have same : todo = x := Option.some.inj found
        subst x
        cases candidate.1.2.2
      · simp [one, zero] at found
  refine ⟨created, working, ranked, delivered, current, _, _, reached, externalMove, path, delivery,
    ⟨deliveredIssue, rfl, Or.inl rfl, rfl⟩, .observed observe, .missesProtectedVerdict _ _ 0 rfl observe,
    high, ?_, .native (reserveStep current 0 3 todo .needsGrant high (by decide) rfl firstHigh ⟨0, rfl⟩),
    .native (reserveStep delivered 1 3 deliveredIssue .alreadyWorking low (by decide) rfl firstLow ⟨0, rfl⟩),
    rfl, rfl, rfl, rfl⟩
  change ¬ ((5 : Nat) < 2 ∨ (5 = 2 ∧ _))
  simp

private def oldGrant : Admission.Reservation := ⟨3, root, todo.row.basis, .needsGrant⟩

/-- A reparent changes Dispatch's row revision after reservation. Even with a
new positive verdict, Dispatch must not commit the old request. Both runs
answer the same request; only the mutant admits the issue on its old slot. -/
theorem staleEligibleAdmissionControl :
    ∃ reserved revised ready refused admitted : State,
      Reachable reserved ∧ reserved.fleet.grants 3 = some oldGrant ∧
      Step reserved .dispatch (.base (.engine (.engine (.reparented 0)))) revised ∧
      Step revised .dispatch (.base (.admission (.eligibility 0))) ready ∧
      ready.fleet.eligibility 0 = some ⟨⟨2, 0⟩, true⟩ ∧
      MoveWith .original ready .dispatch (.base (.admission (.reply 3))) refused ∧
      MoveWith .ignoresGrantRevision ready .dispatch (.base (.admission (.reply 3))) admitted ∧
      refused.fleet.grantReplies 3 = some (.refused .staleRevisionOrStatus) ∧
      ¬ refused.fleet.hasAdmittedSlot root ∧
      admitted.fleet.grants 3 = some oldGrant ∧
      admitted.fleet.grantReplies 3 = some (.committed ⟨0, 3⟩) ∧
      admitted.fleet.hasAdmittedSlot root ∧
      (admitted.fleet.engine.world.dispatch.issues 0).map (·.row.status) = some .in_progress ∧
      ∃ free, Step refused .daemon (.base (.admission (.release 3))) free ∧ free.fleet.occupied = [] := by
  let first := snapshot Fleet.AdmissionFixture.reserved
  let reserved := create first 1
  let moved : Issue := { todo with row := todo.row.edit .todo false }
  let w := reserved.fleet.engine.world
  let revised := withWorld reserved { w with dispatch := { w.dispatch with
    parents := put w.dispatch.parents 0 (some 1), issues := put w.dispatch.issues 0 (some moved) } }
  let ready := publish revised 0 moved true
  let refused := answerAs ready 3 oldGrant
  let admitted := answerAs ready 3 { oldGrant with basis := moved.row.basis }
  have reachedFirst : Reachable first :=
    .next (.next (.next (.initial 1)
      (.base _ .dispatch (.engine (.engine (.create 0))) _ Fleet.AdmissionFixture.createStep trivial trivial))
      (.base _ .dispatch (.admission (.eligibility 0)) _ Fleet.AdmissionFixture.eligibilityStep trivial trivial))
      (.base _ .daemon (.admission (.reserve 3)) _ Fleet.AdmissionFixture.reserveStep trivial trivial)
  have reparent : Step reserved .dispatch (.base (.engine (.engine (.reparented 0)))) revised :=
    worldStep (.reparent _ 0 1 todo todo 0 rfl rfl (by decide) rfl) rfl trivial trivial trivial trivial
  have reply : Step ready .dispatch (.base (.admission (.reply 3))) refused :=
    .base _ _ _ _ (.admission _ _ _ _ (.answer _ 3 oldGrant rfl rfl rfl) trivial trivial) trivial trivial
  refine ⟨reserved, revised, ready, refused, admitted, .next reachedFirst (createStep first 1 rfl), rfl,
    reparent, publishStep revised 0 moved true rfl, rfl, .native reply,
    .ignoresGrantRevision _ 3 oldGrant moved rfl rfl rfl rfl rfl (by decide), rfl, ?_,
    rfl, rfl, ⟨oldGrant, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 3⟩, rfl⟩⟩, rfl, ?_⟩
  · rintro ⟨r, held, _, usable⟩
    change r ∈ [oldGrant] at held
    simp only [List.mem_singleton] at held
    subst r
    rcases usable with noGrant | ⟨_, committed⟩ <;> first | cases noGrant | cases committed
  · exact ⟨_, .base _ _ _ _ (.admission _ _ _ _
      (.release _ oldGrant (List.mem_cons_self ..) (Or.inl ⟨.staleRevisionOrStatus, rfl⟩)) trivial trivial)
      trivial trivial, rfl⟩

private def stoppedGrantRow := todo.withStop root .controller
private def resumedGrantRow : Issue := { stoppedGrantRow with row := stoppedGrantRow.row.edit .todo false }

/-- A real stop and resume leave the original request unanswered. Even
with a current eligible todo row, the old request must not admit it. -/
theorem stoppedGrantRaceControl :
    ∃ reserved stopped resumed ready refused admitted : State,
      Reachable reserved ∧
      Step reserved .dispatch (.base (.admission (.stopWaiting 0))) stopped ∧
      Step stopped .dispatch (.base (.engine (.engine (.resumed 0)))) resumed ∧
      Step resumed .dispatch (.base (.admission (.eligibility 0))) ready ∧
      ready.fleet.grants 3 = some oldGrant ∧ ready.fleet.grantReplies 3 = none ∧
      oldGrant ∈ ready.fleet.occupied ∧ ready.fleet.eligibility 0 = some ⟨⟨3, 1⟩, true⟩ ∧
      ready.fleet.engine.world.dispatch.issues 0 = some resumedGrantRow ∧
      resumedGrantRow.stopped = some ⟨root, .controller, 1⟩ ∧ resumedGrantRow.key 0 ≠ oldGrant.key ∧
      MoveWith .original ready .dispatch (.base (.admission (.reply 3))) refused ∧
      MoveWith .ignoresGrantRevision ready .dispatch (.base (.admission (.reply 3))) refused ∧
      MoveWith .commitsStoppedGrant ready .dispatch (.base (.admission (.reply 3))) admitted ∧
      refused.fleet.grantReplies 3 = some (.refused .staleRevisionOrStatus) ∧
      admitted.fleet.grants 3 = some oldGrant ∧ admitted.fleet.occupied = ready.fleet.occupied ∧
      admitted.fleet.grantReplies 3 = some (.committed ⟨1, 4⟩) := by
  let reserved := snapshot Fleet.AdmissionFixture.reserved
  let stopped := withWorld reserved (reserved.fleet.engine.world.stopFamily root todo .controller)
  let resumed := withWorld stopped (stopped.fleet.engine.world.resume 0 stoppedGrantRow)
  let ready := publish resumed 0 resumedGrantRow true
  let refused := answerAs ready 3 oldGrant
  let revised := answerAs ready 3 { oldGrant with basis := { oldGrant.basis with revision := resumedGrantRow.row.basis.revision } }
  let admitted := answerAs ready 3 { oldGrant with basis := resumedGrantRow.row.basis }
  have reached : Reachable reserved :=
    .next (.next (.next (.initial 1)
      (.base _ .dispatch (.engine (.engine (.create 0))) _ Fleet.AdmissionFixture.createStep trivial trivial))
      (.base _ .dispatch (.admission (.eligibility 0)) _ Fleet.AdmissionFixture.eligibilityStep trivial trivial))
      (.base _ .daemon (.admission (.reserve 3)) _ Fleet.AdmissionFixture.reserveStep trivial trivial)
  have takeStop : Step reserved .dispatch (.base (.admission (.stopWaiting 0))) stopped :=
    .base reserved .dispatch (.admission (.stopWaiting 0)) stopped.fleet
      (.admission reserved.fleet .dispatch (.stopWaiting 0) _
        (.stopWaiting _ 0 todo .controller rfl rfl trivial) trivial trivial) trivial trivial
  have takeResume : Step stopped .dispatch (.base (.engine (.engine (.resumed 0)))) resumed :=
    worldStep (.resume _ 0 stoppedGrantRow .controller rfl rfl trivial) rfl trivial trivial trivial trivial
  have reply : Step ready .dispatch (.base (.admission (.reply 3))) refused :=
    .base _ _ _ _ (.admission _ _ _ _ (.answer _ 3 oldGrant rfl rfl rfl) trivial trivial) trivial trivial
  have noRevisionBypass : MoveWith .ignoresGrantRevision ready .dispatch (.base (.admission (.reply 3))) revised :=
    .ignoresGrantRevision _ 3 oldGrant resumedGrantRow rfl rfl rfl rfl rfl (by decide)
  have corrupted : MoveWith .commitsStoppedGrant ready .dispatch (.base (.admission (.reply 3))) admitted :=
    .commitsStoppedGrant _ 3 oldGrant resumedGrantRow ⟨root, .controller, 1⟩ rfl
      rfl rfl (List.mem_cons_self ..) rfl rfl rfl rfl rfl (by decide)
  exact ⟨reserved, stopped, resumed, ready, refused, admitted, reached, takeStop, takeResume,
    publishStep _ 0 resumedGrantRow true rfl, rfl, rfl, List.mem_cons_self .., rfl, rfl, rfl, by decide,
    .native reply, noRevisionBypass, corrupted, rfl, rfl, rfl, rfl⟩

#print axioms stoppedGrantRaceControl

private def startClock (s : State) (key : EscalationKey) : StartClock :=
  ⟨key, .architect, s.now + s.startLimit⟩

private def sent (s : State) (key : EscalationKey) (id : SessionId) : State :=
  let w := s.fleet.engine.world
  { withWorld s { w with daemon := { w.daemon with
      runtimeOutbox := put w.daemon.runtimeOutbox id (some key) } } with
    sent := put s.sent id (some ()) }

private theorem sends (s : State) (key : EscalationKey) (id : SessionId) (x : Issue)
    (found : s.fleet.engine.world.dispatch.issues key.issue = some x)
    (current : key = x.key key.issue) (unanswered : s.results id = none)
    (openRelease : s.fleet.startsOpen) :
    Step (stage s key id) .daemon (.send id) (sent (stage s key id) key id) := by
  refine .send _ _ (startClock s key) _ ⟨?_, unanswered, ?_⟩
    (.engine _ _ _ _ (.engine _ _ _ _ (.sendStart _ id ⟨key, .architect, .pending⟩ x ?_ rfl found current) rfl)
      trivial openRelease)
  all_goals simp [stage, startClock, withWorld, put]

private theorem connects (s : State) (key : EscalationKey) (id : SessionId) (x : Issue)
    (found : s.fleet.engine.world.dispatch.issues key.issue = some x)
    (current : key = x.key key.issue) (unanswered : s.results id = none)
    (openRelease : s.fleet.startsOpen) :
    ∃ t, Step (sent (stage s key id) key id) .daemon (.connected id) t ∧
      t.results id = some (.running s.now) ∧ t.fleet.occupied = s.fleet.occupied ∧
      t.fleet.grantReplies = s.fleet.grantReplies := by
  have pending : (sent (stage s key id) key id).pending id (startClock s key) :=
    ⟨by simp [sent, stage, startClock, withWorld, put], unanswered, by simp [sent, stage, startClock, withWorld, put]⟩
  have received := Move.receiveRunning (sent (stage s key id) key id).fleet.engine.world
    id ⟨key, .architect, .pending⟩ x pending.2.2 rfl
    (by simp [sent, withWorld, put]) found current
  exact ⟨_, .connected _ _ (startClock s key) _ pending (by simp [sent, put])
    (.engine _ _ _ _ (.engine _ _ _ _ received rfl) trivial openRelease),
    by simp [put, sent, stage, withWorld], rfl, rfl⟩

/-- The same direct status edit leaves no slot in either run. Both runs
reserve and perform the native runtime handshake; only the mutant does the
handshake first. Neither run sends or receives a route-1 grant. -/
theorem directWorkingFirstTurnBeforeReservationControl :
    ∃ before working ready held pending requested running earlyPending earlyRequested earlyRunning lateHeld : State,
      Reachable before ∧
      DispatchObservation before (.base (.admission .external)) working ∧
      Step working .dispatch (.base (.admission (.eligibility 0))) ready ∧
      ready.fleet.occupied = [] ∧
      MoveWith .original ready .daemon (.base (.admission (.reserve 3))) held ∧
      MoveWith .original held .daemon (.start root 8) pending ∧
      MoveWith .original pending .daemon (.send 8) requested ∧
      MoveWith .original requested .daemon (.connected 8) running ∧
      running.results 8 = some (.running 0) ∧
      held.fleet.hasAdmittedSlot root ∧ running.fleet.occupied = held.fleet.occupied ∧
      running.fleet.grantReplies 3 = none ∧
      MoveWith .startsWithoutReservation ready .daemon (.start root 8) earlyPending ∧
      MoveWith .startsWithoutReservation earlyPending .daemon (.send 8) earlyRequested ∧
      MoveWith .startsWithoutReservation earlyRequested .daemon (.connected 8) earlyRunning ∧
      earlyRunning.results 8 = some (.running 0) ∧ earlyRunning.fleet.occupied = [] ∧
      earlyRunning.fleet.grantReplies 3 = none ∧
      MoveWith .startsWithoutReservation earlyRunning .daemon (.base (.admission (.reserve 3))) lateHeld ∧
      lateHeld.fleet.hasAdmittedSlot root := by
  let before := snapshot Fleet.AdmissionFixture.created
  let active := toWorking todo
  let working := withIssue before 0 active
  let ready := publish working 0 active true
  let held := reserve ready 0 3 active .alreadyWorking
  have reached : Reachable before :=
    .next (.initial 1) (.base _ .dispatch (.engine (.engine (.create 0))) _ Fleet.AdmissionFixture.createStep trivial trivial)
  have direct : DispatchObservation before (.base (.admission .external)) working :=
    .directWorking _ 0 todo 0 rfl rfl rfl
  have candidate : ready.fleet.admission.candidate 0 active .alreadyWorking :=
    ⟨⟨rfl, rfl, rfl⟩, Or.inl rfl, fun _ h => by cases h⟩
  have first : ∀ j x route, ready.fleet.admission.candidate j x route →
      ready.fleet.admission.precedesOrTies 0 .alreadyWorking j route := by
    intro j x route can
    have found := can.1.1
    change (if j = 0 then some active else if j = 0 then some todo else none) = some x at found
    by_cases same : j = 0
    · subst j
      have eq : active = x := Option.some.inj found
      subst x
      have routeEq := workingRoute can.2.1
      subst route
      exact selfRank _ _ _
    · simp [same] at found
  have reservedStep := reserveStep ready 0 3 active .alreadyWorking candidate (by decide) rfl first ⟨0, rfl⟩
  have heldSlot : held.fleet.hasAdmittedSlot root :=
    ⟨_, List.mem_cons_self .., rfl, Or.inl rfl⟩
  have noWait : ¬ ready.fleet.engine.world.openPersonWait root := by
    rintro ⟨_, _, impossible, _⟩
    cases impossible
  have noLive : ¬ LiveOrReplacing ready.fleet.engine.world root := by
    rintro ⟨_, _, impossible, _⟩
    cases impossible
  have start : Step held .daemon (.start root 8) (stage held root 8) :=
    .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ root 8 active 0 rfl rfl (Or.inl rfl)
      (List.mem_cons_self ..) rfl noWait (Nat.le_refl 0)) trivial ⟨⟨0, rfl⟩, heldSlot⟩)
      (Nat.le_refl 0) noLive rfl rfl
  have earlyStart : MoveWith .startsWithoutReservation ready .daemon (.start root 8) (stage ready root 8) :=
    .startsWithoutReservation _ root 8 active rfl rfl rfl (Or.inl rfl) (fun _ h => by cases h)
      ⟨0, rfl⟩ rfl noWait (Nat.le_refl 0) noLive rfl rfl
  obtain ⟨running, connected, runningReceipt, runningSlots, runningReplies⟩ :=
    connects held root 8 active rfl rfl rfl ⟨0, rfl⟩
  -- Keep the native receipt's Dispatch facts, so the same reservation remains
  -- available after the early receipt rather than being starved by the schedule.
  let earlySent := sent (stage ready root 8) root 8
  let ew := earlySent.fleet.engine.world
  let live := withWorld earlySent { ew with daemon := { ew.daemon with
    attempts := put ew.daemon.attempts 8 (some ⟨root, .architect, .running⟩)
    architectAuthority := put ew.daemon.architectAuthority root (some 8) } }
  let earlyRunning : State := { live with
    results := put earlySent.results 8 (some (.running 0))
    deliveries := fun (k, id) => if id = 8 ∧ Role.architect = .architect ∧ k.parent = root ∧
      (earlySent.fleet.engine.owed k).isSome then some () else earlySent.deliveries (k, id) }
  have earlyConnect : Step earlySent .daemon (.connected 8) earlyRunning :=
    .connected _ _ (startClock ready root) _ ⟨rfl, rfl, rfl⟩ rfl
      (.engine _ _ _ _ (.engine _ _ _ _ (.receiveRunning _ 8 ⟨root, .architect, .pending⟩ active
        rfl rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  have late := reserveStep earlyRunning 0 3 active .alreadyWorking
    candidate (by decide) rfl first ⟨0, rfl⟩
  exact ⟨before, working, ready, held, _, _, running, _, _, earlyRunning, _, reached, direct,
    publishStep working 0 active true rfl, rfl, .native reservedStep, .native start,
    .native (sends held root 8 active rfl rfl rfl ⟨0, rfl⟩), .native connected,
    runningReceipt, heldSlot, runningSlots, congrFun runningReplies 3, earlyStart,
    .native (sends ready root 8 active rfl rfl rfl ⟨0, rfl⟩), .native earlyConnect,
    rfl, rfl, rfl, .native late, ⟨_, List.mem_cons_self .., rfl, Or.inl rfl⟩⟩

end Engine.V7.TimedFleet.AdmissionControls
