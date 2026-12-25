import Engine.Proofs.R12_20.ProductiveQuietDaemonTables
import Engine.Proofs.R12_20.ProductiveTemporal

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet DaemonTables

private theorem classifyDuty {m faulty c p which attempt next f z}
    (shape : NativeShape faulty c p (nativeAt (forkEnd m faulty).native faulty c p)) (hp : p < 10)
    (step : NativeDuties.Step (tailState m faulty c p).native.duties (tailState m faulty c p).fleet
      (tailState m faulty c p).native.finalization .daemon (.delivery which attempt) next f z) :
    p = 9 ∧ which = .work (owed (c + 1)) ∧ attempt = 4 := by
  cases step
  expose_names
  cases which with
  | refusal addr =>
    obtain ⟨_, found, _, _⟩ := openDuty
    cases found
  | parent childDuty =>
    obtain ⟨sameKey, _, ⟨entry, found⟩, _, _⟩ := openDuty
    change pendingAt faulty childDuty = some entry at found
    cases faulty
    · have same : childDuty = duty := by
        by_cases h : childDuty = duty
        · exact h
        · simp [pendingAt, put, h] at found
      subst childDuty
      rw [← sameKey] at reader
      have sameAttempt : (some 3 : Option SessionId) = some attempt := reader.1
      cases Option.some.inj sameAttempt
      have absent : deliveriesAt false (duty, 3) = none := fresh.2
      cases absent
    · cases found
  | work id =>
    obtain ⟨record, found, keyEq, openAct⟩ := openDuty
    change obligationsAt c p id = some record at found
    change decidedAt c p id = none at openAct
    rcases openObligation found openAct with ⟨rfl, _, rfl⟩ | ⟨rfl, late, rfl⟩
    · change holderKey = key at keyEq
      subst key
      have same : (some 4 : Option SessionId) = some attempt := reader.1
      cases Option.some.inj same
      have unread : (nativeAt (forkEnd m faulty).native faulty c p).duties.reads
          (.work (owed c), 4) = none := fresh.1
      rw [shape.reads] at unread
      simp [readsSpec, owed] at unread
    · change holderKey = key at keyEq
      subst key
      have same : (some 4 : Option SessionId) = some attempt := reader.1
      exact ⟨by omega, rfl, (Option.some.inj same).symm⟩

theorem tailDutyServed (m : OpaqueMerge.State) (faulty : Bool) (k : Nat)
    (shape : ∀ c p, p < 10 → NativeShape faulty c p (nativeAt (forkEnd m faulty).native faulty c p)) :
    ∀ duty attempt, DeliveryOpen (rulesOf faulty) (tailAt m faulty k) duty attempt →
      ∃ n ≥ k, tailOwner (n % 10) = .daemon ∧
        tailEvent faulty (n / 10) (n % 10) = .dutyInput duty attempt ∧
          DeliveryOpen (rulesOf faulty) (tailAt m faulty n) duty attempt := by
  intro which attempt opened
  obtain ⟨_, _, _, step, _, _⟩ := opened.1
  have hp : k % 10 < 10 := Nat.mod_lt _ (by decide)
  have sh := shape (k / 10) (k % 10) hp
  obtain ⟨pos, rfl, rfl⟩ := classifyDuty sh hp step
  exact ⟨k, Nat.le_refl _, by rw [pos]; rfl, by rw [pos]; rfl, opened⟩

#print axioms classifyDuty
#print axioms tailDutyServed

end Engine.V7.Proofs.R12_20.Productive
