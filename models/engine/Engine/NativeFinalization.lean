import Engine.TimedFleet

namespace Engine.V7.NativeFinalization

/-- The revision is an opaque pull request subject, not an issue or mode epoch. -/
structure DeliveryKey where
  issue : IssueId
  pr : Nat
  revision : Nat
  deriving DecidableEq, Repr

structure TaskKey where
  delivery : DeliveryKey
  task : Nat
  deriving DecidableEq, Repr

inductive Result where
  | landedProtected | landedOutsideProtected | rejected
  deriving DecidableEq, Repr

def Result.delivery : Result → Option DeliveryResult
  | .landedProtected => some .mergedIntoProtectedBase
  | .landedOutsideProtected => some .mergedOutsideProtectedBase
  | .rejected => none

/-- Dispatch owns the evidence, approval, selected delivery and finalization
rows. `outcomes` holds the receipts from the external merge train. -/
structure State where
  implementers : Table TaskKey (List Nat) := fun _ => none
  passes : Table (TaskKey × Nat) Unit := fun _ => none
  candidates : Table DeliveryKey Nat := fun _ => none
  selected : Table (IssueId × Nat) Nat := fun _ => none
  approvals : Table DeliveryKey Nat := fun _ => none
  outcomes : Table DeliveryKey Result := fun _ => none
  recorded : Table DeliveryKey Result := fun _ => none
  published : Table DeliveryKey Result := fun _ => none
  openObserved : Table DeliveryKey Unit := fun _ => none

def State.Selected (s : State) (key : DeliveryKey) : Prop :=
  s.selected (key.issue, key.pr) = some key.revision

def State.isImplementer (s : State) (key : DeliveryKey) (task author : Nat) : Prop :=
  author ∈ (s.implementers ⟨key, task⟩).getD []

def State.required (s : State) (key : DeliveryKey) (task : Nat) : Prop :=
  ∃ author, s.isImplementer key task author

def State.hasPass (s : State) (key : DeliveryKey) (task verifier : Nat) : Prop :=
  s.passes (⟨key, task⟩, verifier) = some ()

def State.independentEvidence (s : State) (key : DeliveryKey) : Prop :=
  (∃ task, s.required key task) ∧
    ∀ task, s.required key task → ∃ verifier, s.hasPass key task verifier ∧
      ¬ s.isImplementer key task verifier

def State.approvalEvidence (s : State) (key : DeliveryKey) (allowSelfPass : Bool) : Prop :=
  (∃ task, s.required key task) ∧
    ∀ task, s.required key task → ∃ verifier, s.hasPass key task verifier ∧
      (allowSelfPass = true ∨ ¬ s.isImplementer key task verifier)

@[simp] theorem State.originalApprovalEvidence (s : State) (key : DeliveryKey) :
    s.approvalEvidence key false ↔ s.independentEvidence key := by
  simp [State.approvalEvidence, State.independentEvidence]
abbrev issueAt (fleet : TimedFleet.State) (issue : IssueId) : Option V6.Issue :=
  fleet.fleet.engine.world.dispatch.issues issue

private def withBasis (fleet : TimedFleet.State) (issue : IssueId) (x : V6.Issue)
    (basis : CloseBasis) : TimedFleet.State :=
  let w := fleet.fleet.engine.world
  let d := { w.dispatch with issues := put w.dispatch.issues issue (some { x with closeBasis := basis }) }
  { fleet with fleet := { fleet.fleet with engine := { fleet.fleet.engine with world := { w with dispatch := d } } } }

private theorem withBasis_at (fleet : TimedFleet.State) (issue : IssueId) (x : V6.Issue)
    (basis : CloseBasis) (queried : IssueId) :
    issueAt (withBasis fleet issue x basis) queried =
      if queried = issue then some { x with closeBasis := basis } else issueAt fleet queried := rfl

def approveFleet (fleet : TimedFleet.State) (key : DeliveryKey) (x : V6.Issue)
    (check : Nat) : TimedFleet.State :=
  withBasis fleet key.issue x { x.closeBasis with
    results := put x.closeBasis.results ⟨check, key.revision⟩ (some .holds) }

private def withDeliveryStatus (fleet : TimedFleet.State) (key : DeliveryKey) (x : V6.Issue)
    (status : Option DeliveryResult) : TimedFleet.State :=
  withBasis fleet key.issue x { x.closeBasis with
    deliveryResults := put x.closeBasis.deliveryResults key.pr status }

def withDelivery (fleet : TimedFleet.State) (key : DeliveryKey) (x : V6.Issue)
    (result : Option Result) : TimedFleet.State :=
  withDeliveryStatus fleet key x (result.bind Result.delivery)

/-- Neither selecting work nor missing a finalization says that a pull
request is open. Only Dispatch's exact observation establishes that status. -/
def State.selectedStatus (s : State) (key : DeliveryKey) : Option DeliveryResult :=
  match s.recorded key with
  | some result => result.delivery
  | none => if s.openObserved key = some () ∧ s.outcomes key = none then some .open else none

def selectFleet (s : State) (fleet : TimedFleet.State) (key : DeliveryKey)
    (x : V6.Issue) : TimedFleet.State :=
  withDeliveryStatus fleet key x (s.selectedStatus key)

def observeOpenFleet (s : State) (fleet : TimedFleet.State) (key : DeliveryKey)
    (x : V6.Issue) : TimedFleet.State :=
  if s.selected (key.issue, key.pr) = some key.revision then
    withDeliveryStatus fleet key x (some .open)
  else fleet

def recordFleet (s : State) (fleet : TimedFleet.State) (key : DeliveryKey) (x : V6.Issue)
    (result : Result) : TimedFleet.State :=
  if s.selected (key.issue, key.pr) = some key.revision then
    withDelivery fleet key x (some result)
  else fleet

def State.addImplementer (s : State) (key : DeliveryKey) (task author : Nat) : State :=
  let id : TaskKey := ⟨key, task⟩
  { s with implementers := put s.implementers id (some (author :: (s.implementers id).getD [])) }

def State.setPass (s : State) (key : DeliveryKey) (task verifier : Nat) (pass : Option Unit) : State :=
  { s with passes := put s.passes (⟨key, task⟩, verifier) pass }

inductive Event where
  | implementation (key : DeliveryKey) (task author : Nat)
  | pass (key : DeliveryKey) (task verifier : Nat)
  | retract (key : DeliveryKey) (task verifier : Nat)
  | candidate (key : DeliveryKey) (check : Nat)
  | select (key : DeliveryKey)
  | observeOpen (key : DeliveryKey)
  | outcome (key : DeliveryKey) (result : Result)
  | approve (key : DeliveryKey) (check : Nat)
  | record (key : DeliveryKey) (result : Result)
  | publish (key : DeliveryKey) (result : Result)
  deriving DecidableEq, Repr

/-- `CONTRACTS.md`, row 05: Dispatch accepts exact task evidence; it does not
    authorize the external train. A durable record is owed publication even
    when the outcome does not deliver the selected revision. -/
inductive StepWith (allowSelfPass : Bool) :
    State → TimedFleet.State → Part → Event → State → TimedFleet.State → Prop where
  | implementation (s : State) (fleet : TimedFleet.State) (key : DeliveryKey) (task author : Nat)
      (unsealed : s.approvals key = none) (fresh : ¬ s.isImplementer key task author) :
      StepWith allowSelfPass s fleet .dispatch (.implementation key task author) (s.addImplementer key task author) fleet
  | pass (s : State) (fleet : TimedFleet.State) (key : DeliveryKey) (task verifier : Nat)
      (required : s.required key task) (fresh : ¬ s.hasPass key task verifier) :
      StepWith allowSelfPass s fleet .dispatch (.pass key task verifier) (s.setPass key task verifier (some ())) fleet
  | retract (s : State) (fleet : TimedFleet.State) (key : DeliveryKey) (task verifier : Nat)
      (live : s.hasPass key task verifier) :
      StepWith allowSelfPass s fleet .dispatch (.retract key task verifier) (s.setPass key task verifier none) fleet
  | candidate (s : State) (fleet : TimedFleet.State) (key : DeliveryKey) (check : Nat)
      (fresh : s.candidates key = none) :
      StepWith allowSelfPass s fleet .dispatch (.candidate key check)
        { s with candidates := put s.candidates key (some check) } fleet
  | select (s : State) (fleet : TimedFleet.State) (key : DeliveryKey) (x : V6.Issue)
      (found : issueAt fleet key.issue = some x) (changed : ¬ s.Selected key) :
      StepWith allowSelfPass s fleet .dispatch (.select key)
        { s with selected := put s.selected (key.issue, key.pr) (some key.revision) }
        (selectFleet s fleet key x)
  | observeOpen (s : State) (fleet : TimedFleet.State) (key : DeliveryKey) (x : V6.Issue)
      (found : issueAt fleet key.issue = some x) (beforeOutcome : s.outcomes key = none)
      (beforeRecord : s.recorded key = none) (fresh : s.openObserved key = none) :
      StepWith allowSelfPass s fleet .dispatch (.observeOpen key)
        { s with openObserved := put s.openObserved key (some ()) } (observeOpenFleet s fleet key x)
  | outcome (s : State) (fleet : TimedFleet.State) (key : DeliveryKey) (result : Result)
      (fresh : s.outcomes key = none) :
      StepWith allowSelfPass s fleet .agent (.outcome key result)
        { s with outcomes := put s.outcomes key (some result) } fleet
  | approve (s : State) (fleet : TimedFleet.State) (key : DeliveryKey) (check : Nat) (x : V6.Issue)
      (found : issueAt fleet key.issue = some x) (candidate : s.candidates key = some check)
      (fresh : s.approvals key = none) (pending : s.outcomes key = none)
      (unchecked : x.closeBasis.results ⟨check, key.revision⟩ ≠ some .holds)
      (evidence : s.approvalEvidence key allowSelfPass) :
      StepWith allowSelfPass s fleet .dispatch (.approve key check)
        { s with approvals := put s.approvals key (some check) } (approveFleet fleet key x check)
  | record (s : State) (fleet : TimedFleet.State) (key : DeliveryKey) (result : Result) (x : V6.Issue)
      (found : issueAt fleet key.issue = some x) (outcome : s.outcomes key = some result)
      (fresh : s.recorded key = none) :
      StepWith allowSelfPass s fleet .dispatch (.record key result)
        { s with recorded := put s.recorded key (some result) } (recordFleet s fleet key x result)
  | publish (s : State) (fleet : TimedFleet.State) (key : DeliveryKey) (result : Result)
      (recorded : s.recorded key = some result) (fresh : s.published key = none) :
      StepWith allowSelfPass s fleet .dispatch (.publish key result)
        { s with published := put s.published key (some result) } fleet

abbrev Step := StepWith false

private def Added (rows next : Table K V) (key : K) (value : V) : Prop :=
  rows key = none ∧ next key = some value

@[simp] private theorem notAdded (rows : Table K V) (key : K) (value : V) :
    ¬ Added rows rows key value := by
  rintro ⟨missing, present⟩
  rw [missing] at present
  cases present

private theorem added_put_iff [DecidableEq K] (rows : Table K V) (atKey key : K) (actual value : V)
    (fresh : rows atKey = none) :
    Added rows (put rows atKey (some actual)) key value ↔ key = atKey ∧ value = actual := by
  by_cases same : key = atKey
  · subst key
    simp [Added, put, fresh, eq_comm]
  · unfold Added
    rw [put, ite_eq_right same]
    refine ⟨?_, fun h => (same h.1).elim⟩
    rintro ⟨missing, present⟩
    rw [missing] at present
    cases present

def ApprovalAt (s t : State) (key : DeliveryKey) (check : Nat) : Prop :=
  Added s.approvals t.approvals key check

def OutcomeAt (s t : State) (key : DeliveryKey) (result : Result) : Prop :=
  Added s.outcomes t.outcomes key result

def RecordedAt (s t : State) (key : DeliveryKey) (result : Result) : Prop :=
  Added s.recorded t.recorded key result

def PublishedAt (s t : State) (key : DeliveryKey) (result : Result) : Prop :=
  Added s.published t.published key result

variable {s t : State} {fleet next : TimedFleet.State} {p : Part} {e : Event}

/-- These projections describe new effects, not the later presence of a row. -/
theorem StepWith.approvalAt_iff {allowSelfPass : Bool} (move : StepWith allowSelfPass s fleet p e t next)
    (key : DeliveryKey) (check : Nat) :
    ApprovalAt s t key check ↔ Event.approve key check = e := by
  cases move <;> simp_all [ApprovalAt, State.addImplementer, State.setPass, added_put_iff]

theorem Step.outcomeAt_iff (move : Step s fleet p e t next) (key : DeliveryKey) (result : Result) :
    OutcomeAt s t key result ↔ Event.outcome key result = e := by
  cases move <;> simp_all [OutcomeAt, State.addImplementer, State.setPass, added_put_iff]

theorem Step.recordedAt_iff (move : Step s fleet p e t next) (key : DeliveryKey) (result : Result) :
    RecordedAt s t key result ↔ Event.record key result = e := by
  cases move <;> simp_all [RecordedAt, State.addImplementer, State.setPass, added_put_iff]

theorem StepWith.publishedAt_iff {allowSelfPass : Bool} (move : StepWith allowSelfPass s fleet p e t next)
    (key : DeliveryKey) (result : Result) :
    PublishedAt s t key result ↔ Event.publish key result = e := by
  cases move <;> simp_all [PublishedAt, State.addImplementer, State.setPass, added_put_iff]

theorem Step.approveEffects {key : DeliveryKey} {check : Nat}
    (move : Step s fleet p (.approve key check) t next) :
    p = .dispatch ∧ s.candidates key = some check ∧ s.independentEvidence key ∧
      ∃ before after, issueAt fleet key.issue = some before ∧ issueAt next key.issue = some after ∧
        before.closeBasis.results ⟨check, key.revision⟩ ≠ some .holds ∧
        after.closeBasis.results ⟨check, key.revision⟩ = some .holds := by
  cases move with
  | approve =>
    rename_i x found fresh pending evidence candidate unchecked
    refine ⟨rfl, candidate, (State.originalApprovalEvidence _ _).mp evidence, x,
      { x with closeBasis := { x.closeBasis with
      results := put x.closeBasis.results ⟨check, key.revision⟩ (some .holds) } },
      found, ?_, unchecked, ?_⟩
    · rw [approveFleet, withBasis_at, ite_eq_left (rfl : key.issue = key.issue)]
    · simp [put]

theorem Step.approvedEvidenceAt (move : Step s fleet p e t next) {key : DeliveryKey} {check : Nat}
    (approval : ApprovalAt s t key check) : t.independentEvidence key := by
  have label := (move.approvalAt_iff key check).mp approval
  subst e
  cases move with
  | approve =>
    change s.independentEvidence key
    exact (State.originalApprovalEvidence _ _).mp (by assumption)

/-- Adding a task or implementer after approval cannot change its evidence set. -/
theorem Step.approvedImplementersFixed (move : Step s fleet p e t next) (key : DeliveryKey)
    (check : Nat) (approved : s.approvals key = some check) (task : Nat) :
    t.implementers ⟨key, task⟩ = s.implementers ⟨key, task⟩ := by
  cases move <;> try rfl
  case implementation newKey newTask author unsealed fresh =>
    have different : key ≠ newKey := by
      intro eq
      subst newKey
      rw [approved] at unsealed
      cases unsealed
    have distinct : (⟨key, task⟩ : TaskKey) ≠ ⟨newKey, newTask⟩ :=
      fun eq => different (congrArg TaskKey.delivery eq)
    simp [State.addImplementer, put, distinct]

theorem Step.approvalPreserved (move : Step s fleet p e t next) (key : DeliveryKey)
    (check : Nat) (approved : s.approvals key = some check) : t.approvals key = some check := by
  cases move <;> try exact approved
  case approve other check' x found candidate fresh pending unchecked evidence =>
    have different : key ≠ other := by
      intro eq
      subst other
      rw [approved] at fresh
      cases fresh
    simp [put, different, approved]

theorem Step.passAt_iff (move : Step s fleet p e t next) (key : DeliveryKey) (task verifier : Nat) :
    t.hasPass key task verifier ↔ Event.pass key task verifier = e ∨
      s.hasPass key task verifier ∧ Event.retract key task verifier ≠ e := by
  cases move <;>
    simp [State.hasPass, State.addImplementer, State.setPass, put, Prod.mk.injEq, TaskKey.mk.injEq, and_assoc] <;>
    grind

theorem Step.recordEffects {key : DeliveryKey} {result : Result}
    (move : Step s fleet p (.record key result) t next) :
    p = .dispatch ∧ s.outcomes key = some result ∧ s.published key = t.published key ∧
      ∃ x, issueAt fleet key.issue = some x ∧ next = recordFleet s fleet key x result := by
  cases move with
  | record =>
    exact ⟨rfl, by assumption, rfl, _, by assumption, rfl⟩

theorem Step.publishEffects {key : DeliveryKey} {result : Result}
    (move : Step s fleet p (.publish key result) t next) :
    p = .dispatch ∧ s.recorded key = some result ∧ next = fleet := by
  cases move with
  | publish =>
    exact ⟨rfl, by assumption, rfl⟩

theorem Step.selectEffects {key : DeliveryKey} (move : Step s fleet p (.select key) t next) :
    p = .dispatch ∧ t.Selected key ∧
      ∃ x, issueAt fleet key.issue = some x ∧ next = selectFleet s fleet key x := by
  cases move with
  | select =>
    rename_i x found changed
    exact ⟨rfl, by simp [State.Selected, put], x, found, rfl⟩

private theorem withDeliveryStatus_at (fleet : TimedFleet.State) (key : DeliveryKey) (x : V6.Issue)
    (status : Option DeliveryResult) :
    ∃ after, issueAt (withDeliveryStatus fleet key x status) key.issue = some after ∧
      after.closeBasis.deliveryResults key.pr = status := by
  refine ⟨{ x with closeBasis := { x.closeBasis with
    deliveryResults := put x.closeBasis.deliveryResults key.pr status } }, ?_, ?_⟩
  · rw [withDeliveryStatus, withBasis_at, ite_eq_left (rfl : key.issue = key.issue)]
  · simp [put]

theorem withDelivery_at (fleet : TimedFleet.State) (key : DeliveryKey) (x : V6.Issue)
    (result : Option Result) :
    ∃ after, issueAt (withDelivery fleet key x result) key.issue = some after ∧
      after.closeBasis.deliveryResults key.pr = result.bind Result.delivery :=
  withDeliveryStatus_at fleet key x (result.bind Result.delivery)

theorem Step.recordUnselected {key : DeliveryKey} {result : Result}
    (move : Step s fleet p (.record key result) t next) (unselected : ¬ s.Selected key) : next = fleet := by
  obtain ⟨_, _, _, x, _, rfl⟩ := move.recordEffects
  change ¬ (s.selected (key.issue, key.pr) = some key.revision) at unselected
  simp [recordFleet, unselected]

theorem Step.recordSelected {key : DeliveryKey} {result : Result}
    (move : Step s fleet p (.record key result) t next) (selected : s.Selected key) :
    ∃ x, issueAt next key.issue = some x ∧ x.closeBasis.deliveryResults key.pr = result.delivery := by
  obtain ⟨_, _, _, x, _, rfl⟩ := move.recordEffects
  change s.selected (key.issue, key.pr) = some key.revision at selected
  simpa only [recordFleet, ite_eq_left selected, Option.bind] using withDelivery_at fleet key x (some result)

theorem Step.recordEnabled (s : State) (fleet : TimedFleet.State) (key : DeliveryKey) (result : Result)
    (known : s.outcomes key = some result) (unrecorded : s.recorded key = none)
    (found : ∃ x, issueAt fleet key.issue = some x) :
    ∃ t next, Step s fleet .dispatch (.record key result) t next := by
  obtain ⟨x, atIssue⟩ := found
  exact ⟨_, _, .record s fleet key result x atIssue known unrecorded⟩

theorem Step.publishEnabled (s : State) (fleet : TimedFleet.State) (key : DeliveryKey) (result : Result)
    (recorded : s.recorded key = some result) (unpublished : s.published key = none) :
    ∃ t, Step s fleet .dispatch (.publish key result) t fleet :=
  ⟨_, .publish s fleet key result recorded unpublished⟩

private theorem withDeliveryStatus_protected {fleet : TimedFleet.State} {key : DeliveryKey}
    {x before after : V6.Issue} {status : Option DeliveryResult} {issue : IssueId} {pr : Nat}
    (found : issueAt fleet key.issue = some x) (old : issueAt fleet issue = some before)
    (new : issueAt (withDeliveryStatus fleet key x status) issue = some after)
    (uncounted : before.closeBasis.deliveryResults pr ≠ some .mergedIntoProtectedBase)
    (counted : after.closeBasis.deliveryResults pr = some .mergedIntoProtectedBase) :
    issue = key.issue ∧ pr = key.pr ∧ status = some .mergedIntoProtectedBase := by
  have sameIssue : issue = key.issue := by
    by_cases h : issue = key.issue
    · exact h
    · have same : before = after := Option.some.inj
        (old.symm.trans (by simpa [withDeliveryStatus, withBasis_at, h] using new))
      exact False.elim (uncounted (by simpa only [same] using counted))
  subst issue
  have beforeX : before = x := Option.some.inj (old.symm.trans found)
  subst before
  rw [withDeliveryStatus, withBasis_at, ite_eq_left (rfl : key.issue = key.issue)] at new
  rw [← Option.some.inj new] at counted
  have samePr : pr = key.pr := by
    by_cases h : pr = key.pr
    · exact h
    · exact False.elim (uncounted (by simpa [put, h] using counted))
  subst pr
  exact ⟨rfl, rfl, by simpa [put] using counted⟩

private theorem withDelivery_protected {fleet : TimedFleet.State} {key : DeliveryKey}
    {x before after : V6.Issue} {result : Option Result} {issue : IssueId} {pr : Nat}
    (found : issueAt fleet key.issue = some x) (old : issueAt fleet issue = some before)
    (new : issueAt (withDelivery fleet key x result) issue = some after)
    (uncounted : before.closeBasis.deliveryResults pr ≠ some .mergedIntoProtectedBase)
    (counted : after.closeBasis.deliveryResults pr = some .mergedIntoProtectedBase) :
    issue = key.issue ∧ pr = key.pr ∧ result = some .landedProtected := by
  obtain ⟨atIssue, atPr, credit⟩ :=
    withDeliveryStatus_protected (status := result.bind Result.delivery) found old new uncounted counted
  refine ⟨atIssue, atPr, ?_⟩
  cases result with
  | none => cases credit
  | some result => cases result <;> simp_all [Result.delivery]

private theorem State.selectedProtectedHasRecord (s : State) (key : DeliveryKey)
    (credited : s.selectedStatus key = some .mergedIntoProtectedBase) :
    s.recorded key = some .landedProtected := by
  cases known : s.recorded key with
  | none =>
    simp only [State.selectedStatus, known] at credited
    split at credited <;> cases credited
  | some result => cases result <;> simp_all [State.selectedStatus, Result.delivery]

/-- A new protected delivery is sourced either by the same Dispatch commit or
by an already durable receipt for the revision Dispatch has just selected. -/
theorem Step.protectedDeliverySource (move : Step s fleet p e t next) {issue : IssueId} {pr : Nat}
    {before after : V6.Issue} (old : issueAt fleet issue = some before)
    (new : issueAt next issue = some after)
    (uncounted : before.closeBasis.deliveryResults pr ≠ some .mergedIntoProtectedBase)
    (counted : after.closeBasis.deliveryResults pr = some .mergedIntoProtectedBase) :
    ∃ key : DeliveryKey, key.issue = issue ∧ key.pr = pr ∧ t.Selected key ∧
      t.recorded key = some .landedProtected ∧
        (RecordedAt s t key .landedProtected ∨ s.recorded key = some .landedProtected) := by
  have impossible (same : next = fleet) : False := by
    rw [same] at new
    have eq := Option.some.inj (old.symm.trans new)
    exact uncounted (by simpa only [eq] using counted)
  cases move <;> try exact (impossible rfl).elim
  case select key x found changed =>
    obtain ⟨atIssue, atPr, credit⟩ :=
      withDeliveryStatus_protected (status := s.selectedStatus key) found old new uncounted counted
    have receipt := s.selectedProtectedHasRecord key credit
    exact ⟨key, atIssue.symm, atPr.symm, by simp [State.Selected, put], receipt, .inr receipt⟩
  case observeOpen key x found pending beforeRecord fresh =>
    by_cases selected : s.selected (key.issue, key.pr) = some key.revision
    · have updated : issueAt (withDeliveryStatus fleet key x (some .open)) issue = some after :=
        by simpa [observeOpenFleet, selected] using new
      have credit := (withDeliveryStatus_protected found old updated uncounted counted).2.2
      cases credit
    · exact (impossible (by simp [observeOpenFleet, selected])).elim
  case approve key check x found candidate fresh pending unchecked evidence =>
    by_cases same : issue = key.issue
    · subst issue
      have oldX : before = x := Option.some.inj (old.symm.trans found)
      subst before
      rw [approveFleet, withBasis_at, ite_eq_left (rfl : key.issue = key.issue)] at new
      rw [← Option.some.inj new] at counted
      exact (uncounted counted).elim
    · have eq : before = after := Option.some.inj
        (old.symm.trans (by simpa [approveFleet, withBasis_at, same] using new))
      exact (uncounted (by simpa only [eq] using counted)).elim
  case record key result x found outcome fresh =>
    by_cases selected : s.selected (key.issue, key.pr) = some key.revision
    · have delivery : issueAt (withDelivery fleet key x (some result)) issue = some after := by
        simpa only [recordFleet, ite_eq_left selected] using new
      obtain ⟨atIssue, atPr, same⟩ := withDelivery_protected found old delivery uncounted counted
      have resultEq : result = .landedProtected := Option.some.inj same
      subst result
      have written : put s.recorded key (some .landedProtected) key = some .landedProtected := by simp [put]
      exact ⟨key, atIssue.symm, atPr.symm, selected, written, .inl ⟨fresh, written⟩⟩
    · exact (impossible (by simp [recordFleet, selected])).elim

private theorem freshPutPreserves [DecidableEq K] {rows : Table K V} {key other : K} {v w : V}
    (present : rows key = some v) (fresh : rows other = none) :
    put rows other (some w) key = some v := by
  have different : key ≠ other := by
    intro eq
    subst other
    rw [present] at fresh
    cases fresh
  simp [put, different, present]

theorem Step.recordedPreserved (move : Step s fleet p e t next) {key : DeliveryKey} {result : Result}
    (present : s.recorded key = some result) : t.recorded key = some result := by
  cases move <;> try exact present
  exact freshPutPreserves present (by assumption)

theorem Step.outcomePreserved (move : Step s fleet p e t next) {key : DeliveryKey} {result : Result}
    (present : s.outcomes key = some result) : t.outcomes key = some result := by
  cases move <;> try exact present
  exact freshPutPreserves present (by assumption)

theorem Step.rejectsApprovalWithoutEvidence {key : DeliveryKey} {check : Nat}
    (missing : ¬ s.independentEvidence key) : ¬ Step s fleet p (.approve key check) t next :=
  fun move => missing move.approveEffects.2.2.1

theorem Step.rejectsUncorrelatedPublication {key : DeliveryKey} {result : Result}
    (missing : s.recorded key ≠ some result) : ¬ Step s fleet p (.publish key result) t next :=
  fun move => missing move.publishEffects.2.1

section Controls

private def firstKey : DeliveryKey := ⟨0, 7, 11⟩
private def otherRevision : DeliveryKey := ⟨0, 7, 12⟩
private def firstIssue : V6.Issue := { row := ⟨.todo, true, ⟨0, 0⟩⟩ }
private def firstFleet : TimedFleet.State :=
  { fleet := { Fleet.AdmissionFixture.empty with engine := {
      Fleet.AdmissionFixture.empty.engine with
        world := { dispatch := { issues := put (fun _ => none) 0 (some firstIssue) } } } } }

private def boot : State := {}
private def authored : State := boot.addImplementer firstKey 3 4
private def declared : State := { authored with candidates := put authored.candidates firstKey (some 13) }
private def selfPassed : State := declared.setPass firstKey 3 4 (some ())
private def passed : State := selfPassed.setPass firstKey 3 5 (some ())
private def withdrawn : State := passed.setPass firstKey 3 5 none
private def accepted : State := { passed with approvals := put passed.approvals firstKey (some 13) }

private theorem missingIndependent (s : State) (requires : s.required firstKey 3)
    (onlySelf : ∀ who, s.hasPass firstKey 3 who → s.isImplementer firstKey 3 who) :
    ¬ s.independentEvidence firstKey := by
  intro evidence
  obtain ⟨who, live, independent⟩ := evidence.2 3 requires
  exact independent (onlySelf who live)

private theorem selfPassedOnlySelf (who : Nat) (live : selfPassed.hasPass firstKey 3 who) :
    selfPassed.isImplementer firstKey 3 who := by
  by_cases same : who = 4
  · subst who
    simp [State.isImplementer, State.setPass, State.addImplementer, selfPassed, declared, authored, put]
  · simp [State.hasPass, State.setPass, State.addImplementer, selfPassed, declared, authored, boot, put,
      Prod.mk.injEq, same] at live

private theorem passedIndependent : passed.independentEvidence firstKey := by
  refine ⟨⟨3, 4, by simp [State.isImplementer, passed, selfPassed, declared, authored,
    State.setPass, State.addImplementer, put]⟩, ?_⟩
  intro task required
  obtain ⟨who, member⟩ := required
  have same : task = 3 := by
    by_cases eq : task = 3
    · exact eq
    · simp [State.isImplementer, passed, selfPassed, declared, authored, State.setPass,
        State.addImplementer, boot, put, TaskKey.mk.injEq, eq] at member
  subst task
  exact ⟨5, rfl, by simp [State.isImplementer, passed, selfPassed, declared, authored,
    State.setPass, State.addImplementer, boot, put]⟩

/-- The same self-pass is insufficient before and after the only independent
pass is retracted. While that pass stands, approval writes the Dispatch check. -/
theorem independentPassControl :
    Step boot firstFleet .dispatch (.implementation firstKey 3 4) authored firstFleet ∧
    Step authored firstFleet .dispatch (.candidate firstKey 13) declared firstFleet ∧
    Step declared firstFleet .dispatch (.pass firstKey 3 4) selfPassed firstFleet ∧
    (∀ p t next, ¬ Step selfPassed firstFleet p (.approve firstKey 13) t next) ∧
    Step selfPassed firstFleet .dispatch (.pass firstKey 3 5) passed firstFleet ∧
    Step passed firstFleet .dispatch (.approve firstKey 13) accepted
      (approveFleet firstFleet firstKey firstIssue 13) ∧
    Step passed firstFleet .dispatch (.retract firstKey 3 5) withdrawn firstFleet ∧
    (∀ p t next, ¬ Step withdrawn firstFleet p (.approve firstKey 13) t next) := by
  refine ⟨.implementation _ _ _ _ _ rfl ?_, .candidate _ _ _ _ rfl,
    .pass _ _ _ _ _ ⟨4, ?_⟩ ?_, ?_, .pass _ _ _ _ _ ⟨4, ?_⟩ ?_,
    .approve _ _ _ _ _ rfl rfl rfl rfl (by decide) ((State.originalApprovalEvidence _ _).mpr passedIndependent),
    .retract _ _ _ _ _ rfl, ?_⟩
  · simp [State.isImplementer, boot]
  · simp [State.isImplementer, declared, authored, State.addImplementer, put]
  · simp [State.hasPass, declared, authored, State.addImplementer, boot]
  · intro p t next
    exact Step.rejectsApprovalWithoutEvidence
      (missingIndependent _ ⟨4, by simp [State.isImplementer, selfPassed, declared, authored,
        State.setPass, State.addImplementer, put]⟩ selfPassedOnlySelf)
  · simp [State.isImplementer, selfPassed, declared, authored, State.setPass, State.addImplementer, put]
  · simp [State.hasPass, selfPassed, declared, authored, State.setPass, State.addImplementer, boot, put,
      Prod.mk.injEq]
  · intro p t next
    apply Step.rejectsApprovalWithoutEvidence
    refine missingIndependent _ ⟨4, by simp [State.isImplementer, withdrawn, passed, selfPassed,
      declared, authored, State.setPass, State.addImplementer, put]⟩ ?_
    intro who live
    apply selfPassedOnlySelf who
    have other : who ≠ 5 := by
      intro eq
      subst who
      simp [State.hasPass, withdrawn, State.setPass, put] at live
    simpa [State.hasPass, withdrawn, passed, State.setPass, put, Prod.mk.injEq, other] using live

theorem selfPassOnlyUnderFault :
    (∀ next fleet, ¬ Step selfPassed firstFleet .dispatch (.approve firstKey 13) next fleet) ∧
    ∃ next fleet, StepWith true selfPassed firstFleet .dispatch (.approve firstKey 13) next fleet ∧
      ApprovalAt selfPassed next firstKey 13 ∧ ¬ next.independentEvidence firstKey := by
  have author : selfPassed.isImplementer firstKey 3 4 := by
    simp [State.isImplementer, selfPassed, declared, authored, State.setPass, State.addImplementer, put]
  have onlyTask : ∀ task, selfPassed.required firstKey task → task = 3 := by
    rintro task ⟨who, member⟩
    by_cases same : task = 3
    · exact same
    · simp [State.isImplementer, selfPassed, declared, authored, State.setPass, State.addImplementer,
        boot, put, TaskKey.mk.injEq, same] at member
  have missing := missingIndependent selfPassed ⟨4, author⟩ selfPassedOnlySelf
  refine ⟨fun _ _ => Step.rejectsApprovalWithoutEvidence missing,
    { selfPassed with approvals := put selfPassed.approvals firstKey (some 13) },
    approveFleet firstFleet firstKey firstIssue 13, ?_, ?_, ?_⟩
  · refine .approve _ _ _ _ _ rfl rfl rfl rfl (by decide) ⟨⟨3, 4, author⟩, ?_⟩
    intro task required
    rw [onlyTask task required]
    exact ⟨4, rfl, Or.inl rfl⟩
  · exact ⟨rfl, by simp [put]⟩
  · exact missing

private def selected : State :=
  { boot with selected := put boot.selected (firstKey.issue, firstKey.pr) (some firstKey.revision) }
private def selectedFleet : TimedFleet.State := withDelivery firstFleet firstKey firstIssue none
private def receiptIssue : V6.Issue := { firstIssue with closeBasis := { firstIssue.closeBasis with
  deliveryResults := put firstIssue.closeBasis.deliveryResults firstKey.pr none } }

private def observedOpen : State := { boot with openObserved := put boot.openObserved firstKey (some ()) }
private def selectedOpen : State := { selected with openObserved := observedOpen.openObserved }
private def openBeforeSelect := selectFleet observedOpen firstFleet firstKey firstIssue
private def openAfterSelect := observeOpenFleet selected selectedFleet firstKey receiptIssue
private def rejectedOpen : State := { selectedOpen with
  outcomes := put selectedOpen.outcomes firstKey (some .rejected)
  recorded := put selectedOpen.recorded firstKey (some .rejected) }

theorem observedOpenSelectionControl :
    boot.selectedStatus firstKey = none ∧ observedOpen.selectedStatus otherRevision = none ∧
    Step boot firstFleet .dispatch (.observeOpen firstKey) observedOpen firstFleet ∧
    Step observedOpen firstFleet .dispatch (.select firstKey) selectedOpen openBeforeSelect ∧
    (∃ row, issueAt openBeforeSelect firstKey.issue = some row ∧
      row.closeBasis.deliveryResults firstKey.pr = some .open) ∧
    Step selected selectedFleet .dispatch (.observeOpen firstKey) selectedOpen openAfterSelect ∧
    (∃ row, issueAt openAfterSelect firstKey.issue = some row ∧
      row.closeBasis.deliveryResults firstKey.pr = some .open) ∧
    rejectedOpen.recorded firstKey = some .rejected ∧ rejectedOpen.selectedStatus firstKey = none ∧
    (∀ fleet next after, ¬ Step rejectedOpen fleet .dispatch (.observeOpen firstKey) next after) := by
  refine ⟨rfl, rfl, .observeOpen _ _ _ _ rfl rfl rfl rfl, .select _ _ _ _ rfl ?_, ?_,
    .observeOpen _ _ _ _ ?_ rfl rfl rfl, ?_, rfl, rfl, ?_⟩
  · simp [State.Selected, observedOpen, boot]
  · exact withDeliveryStatus_at firstFleet firstKey firstIssue (some .open)
  · change issueAt (withDeliveryStatus firstFleet firstKey firstIssue none) firstKey.issue = some receiptIssue
    rw [withDeliveryStatus, withBasis_at, ite_eq_left (rfl : firstKey.issue = firstKey.issue)]
    rfl
  · exact withDeliveryStatus_at selectedFleet firstKey receiptIssue (some .open)
  · intro fleet next after move
    cases move
    have late : rejectedOpen.outcomes firstKey = none := by assumption
    cases late

/-- The external outcome requires no approval. Recording and publication use
the same exact payload and are separate commits. -/
theorem finalizationReceiptControl (key : DeliveryKey) (result : Result) :
    let arrived := { selected with outcomes := put selected.outcomes key (some result) }
    let saved := { arrived with recorded := put arrived.recorded key (some result) }
    let sent := { saved with published := put saved.published key (some result) }
    key.issue = firstKey.issue →
    Step boot firstFleet .dispatch (.select firstKey) selected selectedFleet ∧
    Step selected selectedFleet .agent (.outcome key result) arrived selectedFleet ∧
    Step arrived selectedFleet .dispatch (.record key result) saved
      (recordFleet arrived selectedFleet key receiptIssue result) ∧
    RecordedAt arrived saved key result ∧ saved.published key = none ∧
    Step saved (recordFleet arrived selectedFleet key receiptIssue result)
      .dispatch (.publish key result) sent (recordFleet arrived selectedFleet key receiptIssue result) ∧
    PublishedAt saved sent key result := by
  dsimp only
  intro same
  have found : issueAt selectedFleet key.issue = some receiptIssue := by
    rw [same, selectedFleet, withDelivery, withDeliveryStatus, withBasis_at,
      ite_eq_left (rfl : firstKey.issue = firstKey.issue), receiptIssue] <;> rfl
  have sel := StepWith.select (allowSelfPass := false) boot firstFleet firstKey firstIssue rfl
    (by simp [State.Selected, boot])
  refine ⟨sel, .outcome _ _ _ _ rfl, .record _ _ _ _ _ found (by simp [put]) rfl,
    ⟨rfl, by simp [put]⟩, rfl, .publish _ _ _ _ (by simp [put]) rfl, ⟨rfl, by simp [put]⟩⟩

/-- A rejected receipt has no delivery, an outside landing is not protected,
and a protected landing at another revision leaves the selected fleet row alone. -/
theorem rejectedAndWrongDeliveryControl :
    (∀ p s t next, Step s selectedFleet p (.record firstKey .rejected) t next →
      s.Selected firstKey → ∃ x, issueAt next firstKey.issue = some x ∧
        x.closeBasis.deliveryResults firstKey.pr = none) ∧
    (∀ p s t next, Step s selectedFleet p (.record firstKey .landedOutsideProtected) t next →
      s.Selected firstKey → ∃ x, issueAt next firstKey.issue = some x ∧
        x.closeBasis.deliveryResults firstKey.pr = some .mergedOutsideProtectedBase) ∧
    (∀ p t next,
      Step { selected with outcomes := put selected.outcomes otherRevision (some .landedProtected) }
        selectedFleet p (.record otherRevision .landedProtected) t next → next = selectedFleet) := by
  refine ⟨fun _ _ _ _ move chosen => move.recordSelected chosen,
    fun _ _ _ _ move chosen => move.recordSelected chosen, ?_⟩
  intro p t next move
  exact move.recordUnselected (by
    simp [State.Selected, selected, firstKey, otherRevision, put])

end Controls

/-- Evidence and train outcomes have an intake edge distinct from the
Dispatch handlers that approve, record and publish. A repeated or
inadmissible input can reach intake without writing a second result. -/
def Event.isInput : Event → Prop
  | .implementation .. | .pass .. | .retract .. | .candidate .. | .select _ | .observeOpen _ | .outcome .. => True
  | _ => False

def Event.inputOwner : Event → Part
  | .outcome .. => .agent
  | _ => .dispatch

inductive Intake : State → TimedFleet.State → Part → Event → State → TimedFleet.State → Prop where
  | accept {s f e t next} (authority : e.isInput)
      (move : Step s f e.inputOwner e t next) :
      Intake s f e.inputOwner e t next
  | reject (s : State) (f : TimedFleet.State) (e : Event) (authority : e.isInput)
      (disabled : ¬ ∃ t next, Step s f e.inputOwner e t next) :
      Intake s f e.inputOwner e s f

theorem Intake.effectOrUnchanged {s f p e t next} (move : Intake s f p e t next) :
    Step s f p e t next ∨ (t = s ∧ next = f) := by
  cases move
  · exact Or.inl (by assumption)
  · exact Or.inr ⟨rfl, rfl⟩

theorem repeatedOutcomeIntake {s : State} {f : TimedFleet.State} {key : DeliveryKey} {prior result : Result}
    (known : s.outcomes key = some prior) : Intake s f .agent (.outcome key result) s f := by
  refine .reject s f (.outcome key result) (by trivial) ?_
  rintro ⟨t, next, move⟩
  cases move
  have fresh : s.outcomes key = none := by assumption
  rw [known] at fresh
  cases fresh

end Engine.V7.NativeFinalization
