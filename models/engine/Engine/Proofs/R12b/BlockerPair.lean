import Engine.Proofs.R12b.BlockerScript

namespace Engine.V7.Proofs.R12b.BlockerTrace

open Engine.V6 Contracts TimedFleet FairContinuation

private theorem noReleaseCarry (faulty : Bool) : (blockerPrefix faulty).ReleaseCarry := by
  intro n before episode active _
  cases faulty <;>
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;>
    first | cases active | omega

private theorem joinedBoots {faulty} (tail : Runner (rules faulty)) (uniform initial mail) :
    Boots ((blockerPrefix faulty).join tail uniform initial mail) := by
  have boot := ((blockerPrefix faulty).joinBefore tail uniform initial mail).1 0 (by decide)
  unfold Boots
  rw [boot.1, boot.2]
  refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro cursor absent; cases absent
  · intro cursor absent; cases absent

private theorem occupiedAtGoodPrefix (n : Nat) (within : n ≤ 11) : (fleet (sample false n)).occupied = [] := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;> first | rfl | omega

private theorem noGoodReservation (tail : Runner (rules false)) (uniform initial mail)
    (keepsSlots : ∀ k, (fleet (tail.state k)).occupied = []) :
    ∀ n res, ¬ NewReservation ((blockerPrefix false).join tail uniform initial mail) n res := by
  intro n res grew
  have empty : (fleet (((blockerPrefix false).join tail uniform initial mail).state (n + 1))).occupied = [] := by
    by_cases pre : n + 1 ≤ 11
    · rw [((blockerPrefix false).joinBefore tail uniform initial mail).1 (n + 1) pre |>.1]
      exact occupiedAtGoodPrefix _ pre
    · obtain ⟨k, atTail⟩ := Nat.exists_eq_add_of_le (show 11 ≤ n + 1 by omega)
      rw [atTail, (blockerPrefix false).joinStateAtTail tail uniform initial mail k]
      exact keepsSlots k
  have added := grew.1
  rw [empty] at added
  cases added

private def Triggered {rRules} (r : Runner rRules) (i : InputTrace) : Prop :=
  let res := probe.1
  let verdict := probe.2
  let b := project r i
  r.event 3 = .eligibility verdict ∧ verdict.issue = res.key.issue ∧
  verdict.eligibility = ⟨res.basis, false⟩ ∧
  ∃ x earlier blocker, earlier < 3 ∧
    verdict.source = .blockerEdit blocker ∧ verdict.edit = some .add ∧
    (world (r.state 3)).dispatch.issues res.key.issue = some x ∧
    b.verdictSource 3 res.key.issue = some (.blockerEdit blocker) ∧
    PublishedVerdict (r.state 3) res.key.issue x ∧ ¬ CurrentVerdict (r.state 3) b 3 res.key.issue x ∧
    (world (r.state earlier)).dispatch.issues res.key.issue = some x ∧
    CurrentVerdict (r.state earlier) b earlier res.key.issue x

private theorem triggered {faulty} (tail : Runner (rules faulty)) (uniform initial mail) :
    Triggered ((blockerPrefix faulty).join tail uniform initial mail) (input faulty) := by
  let p := blockerPrefix faulty
  let r := p.join tail uniform initial mail
  have states := (p.joinBefore tail uniform initial mail).1
  have events := (p.joinBefore tail uniform initial mail).2
  have e3 : r.event 3 = .eligibility probe.2 := (events 3 (by decide)).2.1.trans rfl
  refine ⟨e3, rfl, rfl, ?_⟩
  have h2 : r.state 2 = sample faulty 2 := (states 2 (by decide)).1
  have h3 : r.state 3 = sample faulty 3 := (states 3 (by decide)).1
  refine ⟨{ row := ⟨.todo, true, ⟨1, 0⟩⟩ }, 2, 1, (by decide), rfl, rfl, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · rw [h3]; rfl
  · cases faulty <;> rfl
  · unfold PublishedVerdict; rw [h3]; rfl
  · intro correct
    have falseNow := correct.2.2
    cases faulty <;> cases falseNow
  · rw [h2]; rfl
  · unfold CurrentVerdict
    rw [h2]
    cases faulty <;> exact ⟨rfl, rfl, rfl⟩

private def StaleReservation (r : Runner (rules true)) (i : InputTrace) : Prop :=
  let res := probe.1
  let verdict := probe.2
  let b := project r i
  ∃ m > 3,
    ((∀ k, 3 ≤ k → k ≤ m → b.blockers k verdict.issue = some (verdict.eligibility.basis.revision, false) ∧
      ∃ row, (world (r.state k)).dispatch.issues verdict.issue = some row ∧ row.row.basis = verdict.eligibility.basis) ∧
      (r.state m).native.lastVerdict verdict.issue = some verdict.ordinal ∧
      ∀ k, 3 < k → k ≤ m → ∀ other : RuleRunner.EligibilityVerdict,
        r.event k = .eligibility other → other.issue ≠ verdict.issue) ∧
    (fleet (r.state m)).occupied.length < (fleet (r.state m)).engine.capacity ∧
    (fleet (r.state m)).eligibility res.key.issue = some ⟨res.basis, true⟩ ∧ NewReservation r m res

private theorem capturesStaleReservation (tail : Runner (rules true)) (uniform initial mail) :
    StaleReservation ((blockerPrefix true).join tail uniform initial mail) (input true) := by
  let p := blockerPrefix true
  let r := p.join tail uniform initial mail
  have states := (p.joinBefore tail uniform initial mail).1
  have events := (p.joinBefore tail uniform initial mail).2
  have h3 : r.state 3 = sample true 3 := (states 3 (by decide)).1
  have h4 : r.state 4 = sample true 4 := (states 4 (by decide)).1
  have h5 : r.state 5 = sample true 5 := (states 5 (by decide)).1
  refine ⟨4, (by decide), ⟨?_, ?_, ?_⟩, ?_, ?_, ?_⟩
  · intro k first last
    have which : k = 3 ∨ k = 4 := by omega
    rcases which with rfl | rfl
    · exact ⟨rfl, _, (by rw [h3]; rfl), rfl⟩
    · exact ⟨rfl, _, (by rw [h4]; rfl), rfl⟩
  · rw [h4]; rfl
  · intro k first last other label
    have same : k = 4 := by omega
    subst k
    rw [(events 4 (by decide)).2.1] at label
    cases label
  · rw [h4]; decide
  · rw [h4]; rfl
  · change probe.1 ∈ (fleet (r.state 5)).occupied ∧ probe.1 ∉ (fleet (r.state 4)).occupied
    rw [h4, h5]
    exact ⟨List.mem_cons_self .., by intro absent; cases absent⟩

/-- The actual sampled blocker edit drives the reservation fork. Both arms
complete their available services and take an infinite covered clock tail.
This gives the comparison, without assuming the original admission theorem. -/
theorem blockerMatchedRuns :
    ∃ (good : Runner Original) (bad : Runner (rules true)),
      Boots good ∧ Boots bad ∧ CausalInputs good (input false) ∧ CausalInputs bad (input true) ∧
      bad.originalUntil = 0 ∧ MatchedArrivals (input false) (input true) 3 false ∧
      CausalArrivals good bad (input false) (input true) ∧
      (∀ m ≤ 3, good.state m = bad.state m ∧ good.sender m = bad.sender m) ∧
      (∀ m < 3, good.owner m = bad.owner m ∧ good.event m = bad.event m ∧ good.senderEvent m = bad.senderEvent m) ∧
      Temporal good ∧ Temporal bad ∧ Triggered good (input false) ∧ Triggered bad (input true) ∧
      (∀ m res, ¬ NewReservation good m res) ∧ StaleReservation bad (input true) ∧ ¬ admission bad (project bad (input true)) := by
  obtain ⟨a, b, states, actions, start, aRuns, bRuns, aFair, bFair⟩ :=
    Policy.pairedFairRun (policy false) (policy true) rfl 0
  have aStarts : a.state 0 = (blockerPrefix false).state 11 := by
    have fromPolicy := (aRuns.2 0).1
    rw [start] at fromPolicy
    exact fromPolicy
  have bStarts : b.state 0 = (blockerPrefix true).state 11 := by
    have fromPolicy := (bRuns.2 0).1
    rw [start] at fromPolicy
    exact fromPolicy
  have aMail : a.sender 0 = (blockerPrefix false).sender 11 := (aRuns.2 0).2.1
  have bMail : b.sender 0 = (blockerPrefix true).sender 11 := (bRuns.2 0).2.1
  have aLabels (n : Nat) : a.owner n = .daemon ∧ a.event n = .fleet .tick ∧ a.senderEvent n = none := by
    obtain ⟨_, _, owner, event, sender, _⟩ := aRuns.2 n
    exact ⟨owner, event, sender⟩
  have bLabels (n : Nat) : b.owner n = .daemon ∧ b.event n = .fleet .tick ∧ b.senderEvent n = none := by
    obtain ⟨_, _, owner, event, sender, _⟩ := bRuns.2 n
    exact ⟨owner, event, sender⟩
  let good := (blockerPrefix false).join a aRuns.1 aStarts aMail
  let bad := (blockerPrefix true).join b bRuns.1 bStarts bMail
  have aFit := prefixCausalInputs a aRuns.1 aStarts aMail aLabels
  have bFit := prefixCausalInputs b bRuns.1 bStarts bMail bLabels
  have aSlots (n : Nat) : (fleet (a.state n)).occupied = [] := by
    rw [(aRuns.2 n).1]
    exact (settledAfterBlocker false).noSlot
  have stale : StaleReservation bad (input true) := capturesStaleReservation b bRuns.1 bStarts bMail
  refine ⟨good, bad, joinedBoots a aRuns.1 aStarts aMail, joinedBoots b bRuns.1 bStarts bMail,
    aFit, bFit, rfl, matchedScript, causalScript a b aRuns.1 aStarts aMail bRuns.1 bStarts bMail, ?_, ?_,
    (blockerPrefix false).temporalJoin a aRuns.1 aStarts aMail (noReleaseCarry false) aFair,
    (blockerPrefix true).temporalJoin b bRuns.1 bStarts bMail (noReleaseCarry true) bFair,
    triggered a aRuns.1 aStarts aMail, triggered b bRuns.1 bStarts bMail,
    noGoodReservation a aRuns.1 aStarts aMail aSlots, stale, ?_⟩
  · intro m earlier
    have ag := ((blockerPrefix false).joinBefore a aRuns.1 aStarts aMail).1 m (by omega)
    have bg := ((blockerPrefix true).joinBefore b bRuns.1 bStarts bMail).1 m (by omega)
    have same := sharedBeforeBlockerEdit m earlier
    exact ⟨ag.1.trans (same.1.trans bg.1.symm), ag.2.trans (same.2.trans bg.2.symm)⟩
  · intro m earlier
    have ag := ((blockerPrefix false).joinBefore a aRuns.1 aStarts aMail).2 m (by omega)
    have bg := ((blockerPrefix true).joinBefore b bRuns.1 bStarts bMail).2 m (by omega)
    rcases m with _ | _ | _ | excess
    all_goals first
      | exact ⟨ag.1.trans bg.1.symm, ag.2.1.trans bg.2.1.symm, ag.2.2.trans bg.2.2.symm⟩
      | omega
  · obtain ⟨m, after, ⟨blocked, _, _⟩, _, _, reserved⟩ := stale
    exact falseVerdictReservationRefutesAdmission (b := project bad (input true))
      (blocked m (by omega) (Nat.le_refl _)).1 reserved

#print axioms blockerMatchedRuns

end Engine.V7.Proofs.R12b.BlockerTrace
