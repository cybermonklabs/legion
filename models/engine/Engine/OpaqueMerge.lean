import Engine.FleetV19

namespace Engine.V7.OpaqueMerge

-- Design v7 §1.3 and decision 10: one attempted candidate on one protected
-- base. The train is represented by `.agent`. A base move represents a different
-- attempt's completed update; this attempt cannot authorize that update.
-- IDs are compared only for equality. No Git operations or evidence validity
-- beyond Dispatch's recorded observations are modeled.
structure BaseRevision where
  id : Nat
  deriving DecidableEq, Repr

structure TreeId where
  id : Nat
  deriving DecidableEq, Repr

structure CandidateId where
  id : Nat
  deriving DecidableEq, Repr

structure ResultId where
  id : Nat
  deriving DecidableEq, Repr

structure PolicyRevision where
  id : Nat
  deriving DecidableEq, Repr

structure Base where
  revision : BaseRevision
  tree : TreeId

structure Candidate where
  id : CandidateId
  testedBase : BaseRevision
  testedTree : TreeId

structure Policy where
  revision : PolicyRevision
  -- The current before_merge requirements for all issues this candidate carries.
  required : List ResultId

structure Result where
  holds : Bool
  retracted : Bool

structure Authorization where
  candidate : Candidate
  authorizedBase : BaseRevision
  policy : Policy
  resultsAtAnswer : Table ResultId Result

structure Landing where
  authorization : Authorization
  baseBeforeUpdate : BaseRevision
  landedTree : TreeId

inductive Refusal where
  | authorization | compareAndSet

inductive Phase where
  | awaitingTest
  | tested (candidate : Candidate)
  | authorized (answer : Authorization)
  | refused (reason : Refusal)
  | landed (record : Landing)

structure State where
  base : Base
  policy : Policy
  results : Table ResultId Result := fun _ => none
  phase : Phase := .awaitingTest

inductive Event where
  | tested (candidate : CandidateId) (tree : TreeId)
  | resultRecorded (candidate : CandidateId) (result : ResultId) (holds : Bool)
  | resultRetracted (result : ResultId)
  | policyChanged (revision : PolicyRevision)
  | baseMoved (revision : BaseRevision)
  | authorize (candidate : CandidateId) (policy : PolicyRevision)
  | update (candidate : CandidateId) (nextRevision : BaseRevision)
  deriving DecidableEq, Repr

inductive Variant where
  | original | ignoresTestedBase | skipsCompareAndSet | ignoresRetraction
  deriving DecidableEq, Repr

def initial (base : Base) (policy : Policy) : State := { base, policy }

def State.answer (s : State) (c : Candidate) : Authorization :=
  ⟨c, s.base.revision, s.policy, s.results⟩

def State.landing (s : State) (a : Authorization) : Landing :=
  ⟨a, s.base.revision, a.candidate.testedTree⟩

def State.updated (s : State) (a : Authorization) (next : BaseRevision) : State :=
  let record := s.landing a
  { s with base := ⟨next, record.landedTree⟩, phase := .landed record }

def CanAuthorize (v : Variant) (s : State) (c : Candidate) (policy : PolicyRevision) : Prop :=
  policy = s.policy.revision ∧
  (v = .ignoresTestedBase ∨ c.testedBase = s.base.revision) ∧
  ∀ id ∈ s.policy.required, ∃ result, s.results id = some result ∧ result.holds = true ∧
    (v = .ignoresRetraction ∨ result.retracted = false)

def CanUpdate (v : Variant) (s : State) (a : Authorization) : Prop :=
  v = .skipsCompareAndSet ∨ a.authorizedBase = s.base.revision

inductive Step (v : Variant) : State → Part → Event → State → Prop where
  | test (s : State) (id : CandidateId) (tree : TreeId) (pending : s.phase = .awaitingTest) :
      Step v s .agent (.tested id tree) { s with phase := .tested ⟨id, s.base.revision, tree⟩ }
  | recordResult (s : State) (c : Candidate) (id : ResultId) (holds : Bool)
      (tested : s.phase = .tested c) (fresh : s.results id = none) :
      Step v s .dispatch (.resultRecorded c.id id holds)
        { s with results := put s.results id (some ⟨holds, false⟩) }
  | retractResult (s : State) (id : ResultId) (result : Result) (found : s.results id = some result) :
      Step v s .dispatch (.resultRetracted id)
        { s with results := put s.results id (some { result with retracted := true }) }
  | changePolicy (s : State) (policy : Policy) (changed : policy.revision ≠ s.policy.revision) :
      Step v s .dispatch (.policyChanged policy.revision) { s with policy := policy }
  | moveBase (s : State) (base : Base) (changed : base.revision ≠ s.base.revision) :
      Step v s .agent (.baseMoved base.revision) { s with base := base }
  | authorize (s : State) (c : Candidate) (policy : PolicyRevision)
      (tested : s.phase = .tested c) (allowed : CanAuthorize v s c policy) :
      Step v s .dispatch (.authorize c.id policy) { s with phase := .authorized (s.answer c) }
  | refuseAuthorization (s : State) (c : Candidate) (policy : PolicyRevision)
      (tested : s.phase = .tested c) (denied : ¬ CanAuthorize v s c policy) :
      Step v s .dispatch (.authorize c.id policy) { s with phase := .refused .authorization }
  | land (s : State) (a : Authorization) (next : BaseRevision)
      (authorized : s.phase = .authorized a) (changed : next ≠ s.base.revision)
      (allowed : CanUpdate v s a) :
      Step v s .agent (.update a.candidate.id next) (s.updated a next)
  | refuseUpdate (s : State) (a : Authorization) (next : BaseRevision)
      (authorized : s.phase = .authorized a) (denied : ¬ CanUpdate v s a) :
      Step v s .agent (.update a.candidate.id next) { s with phase := .refused .compareAndSet }

abbrev Trace (v : Variant) := Fleet.Path (Step v)

def Authorization.safe (a : Authorization) : Prop :=
  a.candidate.testedBase = a.authorizedBase ∧
  ∀ id ∈ a.policy.required, ∃ result, a.resultsAtAnswer id = some result ∧
    result.holds = true ∧ result.retracted = false

def Landing.safe (record : Landing) : Prop :=
  record.authorization.safe ∧
  record.authorization.authorizedBase = record.baseBeforeUpdate ∧
  record.landedTree = record.authorization.candidate.testedTree

private def State.safe (s : State) : Prop :=
  match s.phase with
  | .authorized a => a.safe
  | .landed record => record.safe
  | _ => True

private theorem stepPreservesSafety {s t : State} {p : Part} {e : Event}
    (move : Step .original s p e t) (before : s.safe) : t.safe := by
  cases move <;> try first | exact before | exact True.intro
  case authorize =>
    rename_i c policy tested allowed
    refine ⟨allowed.2.1.resolve_left (by decide), ?_⟩
    intro id member
    obtain ⟨result, found, holds, live⟩ := allowed.2.2 id member
    exact ⟨result, found, holds, live.resolve_left (by decide)⟩
  case land =>
    rename_i a next authorized changed allowed
    have safeAnswer : a.safe := by simpa only [State.safe, authorized] using before
    exact ⟨safeAnswer, allowed.resolve_left (by decide), rfl⟩

/-- Every protected update reached by the original protocol agrees on all three
    base revisions, the exact candidate tree, and the evidence at answer time. -/
theorem mergeSafety {base : Base} {policy : Policy} {s : State} {record : Landing}
    (trace : Trace .original (initial base policy) s) (landed : s.phase = .landed record) :
    record.safe := by
  have safe : s.safe := by
    clear landed
    induction trace with
    | initial => exact True.intro
    | next _ move ih => exact stepPreservesSafety move ih
  simpa only [State.safe, landed] using safe

/-- At the actual update, the landing record names the prior base revision and
    the tree written to the protected base, not a later observation of it. -/
theorem landingObservations {v : Variant} {s t : State} {p : Part} {id : CandidateId}
    {next : BaseRevision} {record : Landing}
    (move : Step v s p (.update id next) t) (landed : t.phase = .landed record) :
    record.baseBeforeUpdate = s.base.revision ∧ record.landedTree = t.base.tree ∧
    record.authorization.candidate.id = id := by
  cases move with
  | land =>
    simp only [State.updated] at landed
    cases landed
    exact ⟨rfl, rfl, rfl⟩
  | refuseUpdate => cases landed

private def b1 : BaseRevision := ⟨1⟩
private def b2 : BaseRevision := ⟨2⟩
private def b3 : BaseRevision := ⟨3⟩
private def tree : TreeId := ⟨13⟩
private def c : Candidate := ⟨⟨21⟩, b1, tree⟩
private def check : ResultId := ⟨34⟩
private def rules : Policy := ⟨⟨1⟩, [check]⟩
private def passing : Result := ⟨true, false⟩
private def revoked : Result := ⟨true, true⟩
private def newer : Base := ⟨b2, ⟨12⟩⟩
private def start : State := initial ⟨b1, ⟨11⟩⟩ rules
private def tested : State := { start with phase := .tested c }
private def green : State := { tested with results := put tested.results check (some passing) }
private def stale : State := { green with base := newer }
private def answered : State := { green with phase := .authorized (green.answer c) }
private def moved : State := { answered with base := newer }
private def retracted (s : State) : State := { s with results := put s.results check (some revoked) }

private theorem greenTrace (v : Variant) : Trace v start green :=
  .next (.next .initial (Step.test start c.id tree rfl))
    (Step.recordResult tested c check true rfl rfl)

private theorem authorizeWith (v : Variant) (s : State) (atRules : s.policy = rules)
    (baseOK : v = .ignoresTestedBase ∨ c.testedBase = s.base.revision)
    {result : Result} (recorded : s.results check = some result) (holds : result.holds = true)
    (live : v = .ignoresRetraction ∨ result.retracted = false) : CanAuthorize v s c rules.revision := by
  refine ⟨by rw [atRules], baseOK, ?_⟩
  rw [atRules]
  intro id member
  have same : id = check := by simpa only [rules, List.mem_singleton] using member
  subst id
  exact ⟨result, recorded, holds, live⟩

private theorem greenAllowed (v : Variant) : CanAuthorize v green c rules.revision :=
  authorizeWith v green rfl (.inr rfl) (result := passing) rfl rfl (.inr rfl)

private theorem authorizedTrace (v : Variant) : Trace v start answered :=
  .next (greenTrace v) (Step.authorize green c rules.revision rfl (greenAllowed v))

/-- Same tested and green candidate, then the base moves before the answer.
    Only the mutant answers and writes the candidate against the newer base. -/
theorem staleTestedBaseControl :
    Trace .original start { stale with phase := .refused .authorization } ∧
    Trace .ignoresTestedBase start
      (({ stale with phase := .authorized (stale.answer c) } : State).updated (stale.answer c) b3) ∧
    c.testedBase ≠ (stale.answer c).authorizedBase ∧
    (stale.answer c).authorizedBase = (stale.landing (stale.answer c)).baseBeforeUpdate ∧
    ¬ (stale.landing (stale.answer c)).safe := by
  have shared (v : Variant) : Trace v start stale :=
    .next (greenTrace v) (Step.moveBase green newer (by decide))
  have mismatch : c.testedBase ≠ (stale.answer c).authorizedBase := by decide
  refine ⟨.next (shared .original) (Step.refuseAuthorization stale c rules.revision rfl ?_),
    .next (.next (shared .ignoresTestedBase) (Step.authorize stale c rules.revision rfl ?_))
      (Step.land _ (stale.answer c) b3 rfl (by decide) (.inr rfl)), mismatch, rfl, ?_⟩
  · intro allowed
    exact mismatch (allowed.2.1.resolve_left (by decide))
  · exact authorizeWith _ stale rfl (.inl rfl) (result := passing) rfl rfl (.inr rfl)
  · exact fun safe => mismatch safe.1.1

/-- Both variants authorize at the tested base. A later competing update makes
    the original compare-and-set refuse, but the mutant writes anyway. -/
theorem skippedCompareAndSetControl :
    Trace .original start { moved with phase := .refused .compareAndSet } ∧
    Trace .skipsCompareAndSet start (moved.updated (green.answer c) b3) ∧
    c.testedBase = (green.answer c).authorizedBase ∧
    (green.answer c).authorizedBase ≠ (moved.landing (green.answer c)).baseBeforeUpdate ∧
    ¬ (moved.landing (green.answer c)).safe := by
  have shared (v : Variant) : Trace v start moved :=
    .next (authorizedTrace v) (Step.moveBase answered newer (by decide))
  have mismatch : (green.answer c).authorizedBase ≠ moved.base.revision := by decide
  refine ⟨.next (shared .original) (Step.refuseUpdate moved (green.answer c) b3 rfl ?_),
    .next (shared .skipsCompareAndSet) (Step.land moved (green.answer c) b3 rfl (by decide) (.inl rfl)),
    rfl, mismatch, fun safe => mismatch safe.2.1⟩
  exact fun allowed => mismatch (allowed.resolve_left (by decide))

/-- The same once-passing result is retracted before the answer. The original
    refuses, but the mutant lands with the revoked result in its answer record. -/
theorem retractedBeforeAuthorizationControl :
    let s := retracted green
    let a := s.answer c
    Trace .original start { s with phase := .refused .authorization } ∧
    Trace .ignoresRetraction start (({ s with phase := .authorized a } : State).updated a b3) ∧
    a.resultsAtAnswer check = some revoked ∧ ¬ (s.landing a).safe := by
  dsimp only
  have shared (v : Variant) : Trace v start (retracted green) :=
    .next (greenTrace v) (Step.retractResult green check passing rfl)
  have notLive : ¬ ∃ result, (retracted green).results check = some result ∧ result.holds = true ∧
      result.retracted = false := by
    rintro ⟨result, found, _, live⟩
    have same : revoked = result := Option.some.inj found
    subst result
    cases live
  have required : check ∈ rules.required := by simp [rules]
  refine ⟨.next (shared .original) (Step.refuseAuthorization _ c rules.revision rfl ?_),
    .next (.next (shared .ignoresRetraction) (Step.authorize _ c rules.revision rfl ?_))
      (Step.land _ _ b3 rfl (by decide) (.inr rfl)), rfl, ?_⟩
  · intro allowed
    obtain ⟨result, found, holds, live⟩ := allowed.2.2 check required
    exact notLive ⟨result, found, holds, live.resolve_left (by decide)⟩
  · exact authorizeWith _ (retracted green) rfl (.inr rfl) (result := revoked) rfl rfl (.inl rfl)
  · intro safe
    exact notLive (safe.1.2 check required)

/-- The cutoff is the answer, not the update: a later retraction does not
    invalidate this authorization. This also witnesses a safe original land. -/
theorem retractedAfterAuthorizationCanLand :
    let s := retracted answered
    let a := green.answer c
    Trace .original start (s.updated a b3) ∧
    (s.updated a b3).results check = some revoked ∧
    a.resultsAtAnswer check = some passing ∧ (s.landing a).safe := by
  dsimp only
  have retractedTrace : Trace .original start (retracted answered) :=
    .next (authorizedTrace .original) (Step.retractResult answered check passing rfl)
  have landed : Trace .original start ((retracted answered).updated (green.answer c) b3) :=
    .next retractedTrace (Step.land _ (green.answer c) b3 rfl (by decide) (.inr rfl))
  exact ⟨landed, rfl, rfl, mergeSafety landed rfl⟩

end Engine.V7.OpaqueMerge
