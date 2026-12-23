import Engine.NativeDuties

namespace Engine.V7.NativeChoice

open Engine.V6 TimedFleet

abbrev world := NativeDuties.world

def idleScope (f : TimedFleet.State) (key : EscalationKey) : Prop :=
  f.current key ∧ f.fleet.hasAdmittedSlot key ∧
    (∀ id ask, (world f).daemon.personWaits key.issue = some id →
      (world f).dispatch.personAsks id = some ask → ask.key ≠ key) ∧
    (∀ id req, f.fleet.finalRequests id = some req → req.key = key → f.fleet.finalReplies id ≠ none) ∧
    ∀ duty, ¬ NativeDuties.Open f key duty

def ready (f : TimedFleet.State) (key : EscalationKey) : Prop :=
  idleScope f key ∧ ∃ attempt, (world f).currentArchitect key attempt

structure State where
  candidate : EscalationKey → Nat → Prop := fun _ _ => False
  superseded : EscalationKey → Nat → Prop := fun _ _ => False
  opened : Table EscalationKey Nat := fun _ => none

/-- A source records when idle choice became owed, not when a handler later
opens the obligation. A lost session alone does not end the debt. -/
def State.capture (s : State) (before after : TimedFleet.State) : State :=
  { s with
    candidate := fun key since =>
      (s.candidate key since ∧ idleScope after key) ∨
      (ready after key ∧ ¬ ready before key ∧ (∀ old, ¬ s.candidate key old) ∧ since = after.now)
    superseded := fun key since => s.superseded key since ∨
      (s.candidate key since ∧ ¬ idleScope after key) }

def State.openChoice (s : State) (key : EscalationKey) (owed : Nat) : State :=
  { s with
    candidate := fun k since => k ≠ key ∧ s.candidate k since
    opened := put s.opened key (some owed) }

def openOwed (f : TimedFleet.State) (key : EscalationKey) (owed since limit : Nat) : TimedFleet.State :=
  let w := world f
  let updated := { w.dispatch with obligations := put w.dispatch.obligations owed (some ⟨key, since, since + limit⟩) }
  { f with fleet := { f.fleet with engine := { f.fleet.engine with world := { w with dispatch := updated } } } }

def observesFleet : TimedFleet.Event → Bool
  | .connected _ | .refusalDecided _ => true
  | .base (.engine (.engine .reboot)) => false
  | .base (.engine _) | .base (.admission _) | .base (.work _) | .base (.terminal _) => true
  | _ => false

/-- A committed terminal transition supplies the authoritative next row for
each affected issue. A candidate removed by that row change keeps its source
timestamp in the supersession record. -/
theorem State.captureInvalidatedCandidate (s : State) (before after : TimedFleet.State)
    (key : EscalationKey) (since : Nat) (owed : s.candidate key since)
    (invalidated : ¬ idleScope after key) :
    ¬ (s.capture before after).candidate key since ∧ (s.capture before after).superseded key since := by
  refine ⟨?_, Or.inr ⟨owed, invalidated⟩⟩
  rintro (⟨_, idle⟩ | ⟨readyAfter, _, _, _⟩)
  · exact invalidated idle
  · exact invalidated readyAfter.1

#print axioms State.captureInvalidatedCandidate

theorem State.captureKeepsUnique {s : State} {before after : TimedFleet.State} (key : EscalationKey)
    (prior : ∀ a b, s.candidate key a → s.candidate key b → a = b) :
    ∀ a b, (s.capture before after).candidate key a → (s.capture before after).candidate key b → a = b := by
  intro a b ha hb
  rcases ha with ⟨oldA, _⟩ | ⟨_, _, noneA, foundA⟩ <;>
    rcases hb with ⟨oldB, _⟩ | ⟨_, _, noneB, foundB⟩
  · exact prior a b oldA oldB
  · exact (noneB a oldA).elim
  · exact (noneA b oldB).elim
  · exact foundA.trans foundB.symm

/-- An opened choice uses the canonical Dispatch work-obligation row. -/
theorem openOwedRecordsChoice (f : TimedFleet.State) (key : EscalationKey) (owed since limit : Nat) :
    (world (openOwed f key owed since limit)).dispatch.obligations owed = some ⟨key, since, since + limit⟩ := by
  simp [openOwed, put]

end Engine.V7.NativeChoice
