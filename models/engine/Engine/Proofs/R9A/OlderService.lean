import Engine.Proofs.R9A.OlderSupport
import Engine.Proofs.R9A.EndedFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem receiveKeepsKey {s t : World} {selected id : SessionId} {a : Attempt}
    (step : Move s .daemon (.receiveRunning selected) t) (known : s.daemon.attempts id = some a) :
    ∃ b, t.daemon.attempts id = some b ∧ b.key = a.key := by
  cases step
  expose_names
  by_cases same : id = selected
  · subst id
    have found := Option.some.inj (intent.symm.trans known)
    exact ⟨{ a with phase := .running }, by simp [put, found], rfl⟩
  · exact ⟨a, by simpa [put, same] using known, rfl⟩

private theorem urgentKeepsAttempt {s t : RuleRunner.State} {p e buffer id} {a : Attempt}
    (step : RuleRunner.Step Original s p e t) (handles : RuleRunner.NativeUrgency.handles buffer e)
    (known : (world s).daemon.attempts id = some a) :
    t.native.pendingInput = none ∧ ∃ b, (world t).daemon.attempts id = some b ∧ b.key = a.key := by
  cases buffer with
  | ready selected =>
    rcases handles with rfl | rfl | rfl <;> cases step <;> try exact ⟨rfl, a, known, rfl⟩
    expose_names
    obtain ⟨b, found, key⟩ := receiveKeepsKey receives known
    refine ⟨rfl, b, ?_, key⟩
    change (NativeTiming.acceptReady _ _ _ _).fleet.engine.world.daemon.attempts id = _
    unfold NativeTiming.acceptReady
    split <;> exact found
  | stopFeed receipt =>
    change e = .applyStop receipt at handles
    subst e
    cases step
    refine ⟨rfl, _, NativeTiming.applyStopExactly _ _ id a known, ?_⟩
    split <;> rfl

private theorem quietAttemptSample (r : Runner Original) {limits : Limits} (n id : Nat) (a : Attempt)
    (configured : (r.state n).native.limits = some limits) (known : (world (r.state n)).daemon.attempts id = some a) :
    ∃ m ≥ n, (r.state m).native.pendingInput = none ∧
      ∃ b, (world (r.state m)).daemon.attempts id = some b ∧ b.key = a.key := by
  cases waiting : (r.state n).native.pendingInput with
  | none => exact ⟨n, Nat.le_refl _, waiting, a, known, rfl⟩
  | some buffer =>
    have handling := r.originalHandlesBuffered n configured waiting
    have step := r.nativeStepAt n (r.event n) rfl (by
      intro action bad
      rw [bad] at handling
      cases buffer with
      | ready i => rcases handling with impossible | impossible | impossible <;> cases impossible
      | stopFeed receipt => cases handling)
    have original : r.policy n = Original := by simp [Runner.policy]
    rw [original] at step
    exact ⟨n + 1, Nat.le_succ _, urgentKeepsAttempt step handling known⟩

private theorem eventuallyAbsent {p : Nat → Prop} {lower : Nat}
    (notOften : ¬ ∀ k ≥ lower, ∃ m ≥ k, p m) : ∃ last ≥ lower, ∀ m ≥ last, ¬ p m := by
  apply Classical.byContradiction
  intro missing
  apply notOften
  intro k after
  apply Classical.byContradiction
  intro no
  exact missing ⟨k, after, fun m hm hit => no ⟨m, hm, hit⟩⟩

private theorem finitelyManyRecurring (p : Nat → Nat → Prop) (cutoff lower : Nat)
    (often : ∀ k ≥ lower, ∃ m ≥ k, ∃ id < cutoff, p id m) :
    ∃ id < cutoff, ∀ k ≥ lower, ∃ m ≥ k, p id m := by
  induction cutoff with
  | zero =>
    obtain ⟨_, _, id, small, _⟩ := often lower (Nat.le_refl _)
    exact (Nat.not_lt_zero id small).elim
  | succ bound ih =>
    by_cases recurs : ∀ k ≥ lower, ∃ m ≥ k, p bound m
    · exact ⟨bound, Nat.lt_succ_self _, recurs⟩
    · obtain ⟨last, _, never⟩ := eventuallyAbsent recurs
      obtain ⟨id, small, service⟩ := ih (by
        intro k later
        obtain ⟨m, past, id, small, holds⟩ := often (max last k)
          (Nat.le_trans later (Nat.le_max_right _ _))
        have different : id ≠ bound := by
          intro same
          subst id
          exact never m (Nat.le_trans (Nat.le_max_left _ _) past) holds
        exact ⟨m, Nat.le_trans (Nat.le_max_right _ _) past, id, by omega, holds⟩)
      exact ⟨id, Nat.lt_trans small (Nat.lt_succ_self _), service⟩

/-- For a stable current run, original service eventually retires every
live older attempt. Only finitely many old IDs can recur; one real end
closes that exact ID permanently. -/
theorem stableCurrentEventuallyPassesEpochGate (r : Runner Original) (boot : Boots r)
    (daemon : DaemonService r) {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (n : Nat) (key : EscalationKey) (stable : ∀ k ≥ n, (timed (r.state k)).current key) :
    ∃ begin ≥ n, ∀ k ≥ begin, Original.permitsEpoch (timed (r.state k)) key := by
  classical
  apply Classical.byContradiction
  intro neverStable
  let older : SessionId → Nat → Prop := fun id m =>
    ∃ a, (world (r.state m)).daemon.attempts id = some a ∧
      a.key.issue = key.issue ∧ a.key.epoch < key.epoch ∧ a.phase ≠ .ended
  obtain ⟨cutoff, bounded⟩ := olderAttemptsBoundedAtStableCurrent r boot n key stable
  have often : ∀ k ≥ n, ∃ m ≥ k, ∃ id < cutoff, older id m := by
    intro k later
    apply Classical.byContradiction
    intro no
    apply neverStable
    refine ⟨k, later, fun m after => Or.inl ?_⟩
    intro id a found issue epoch
    apply Classical.byContradiction
    intro live
    exact no ⟨m, after, id, bounded m (Nat.le_trans later after) id a found issue epoch, a, found, issue, epoch, live⟩
  obtain ⟨id, _, recurs⟩ := finitelyManyRecurring older cutoff n often
  have noEnd (k : Nat) (after : n ≤ k) (a : Attempt) (found : (world (r.state k)).daemon.attempts id = some a) :
      a.phase ≠ .ended := by
    intro ended
    obtain ⟨m, past, b, known, _, _, live⟩ := recurs k after
    have same := Option.some.inj ((endedAttemptPersists r k id a found ended m past).symm.trans known)
    subst b
    exact live ended
  obtain ⟨m, after, _, a, _, ended⟩ := r.retireOlderWhenRecurring n id daemon (by
    intro k later
    obtain ⟨j, jAfter, a, known, issue, epoch, _⟩ := recurs k later
    obtain ⟨m, mAfter, quiet, b, found, same⟩ := quietAttemptSample r j id a
      ((r.configurationIsImmutable j).trans configured) known
    have total := Nat.le_trans jAfter mAfter
    have low := Nat.le_trans later total
    obtain ⟨row, stored, exactKey, _⟩ := stable m low
    have scope : b.key.issue = key.issue := (congrArg EscalationKey.issue same).trans issue
    refine ⟨m, total, b, row, found, ?_, ?_, noEnd m low b found, ?_⟩
    · simpa only [scope] using stored
    · have rowEpoch : key.epoch = row.row.basis.epoch := congrArg EscalationKey.epoch exactKey
      rw [same, ← rowEpoch]
      exact epoch
    · have original : r.policy m = Original := by simp [Runner.policy]
      rw [original]
      exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet])))
  exact noEnd (m + 1) (Nat.le_trans after (Nat.le_succ _)) _ ended rfl

/-- The launch's current view and the native epoch gate together imply
the exact reconnect guard; neither an arbitrary snapshot nor the absence
of a running reader alone suffices. -/
theorem viewedKeyPassesNewAct (s : TimedFleet.State) (cursor : GapControls.Cursor) (key : EscalationKey)
    (seen : ∃ status, cursor.observed.issues key.issue = some (status, key.epoch))
    (noOlder : Original.permitsEpoch s key) : (cursor.withFleet s).beforeNewAct key := by
  refine ⟨seen, ?_⟩
  rintro ⟨id, attempt, status, epoch, found, sameIssue, running, viewed, smaller⟩
  obtain ⟨currentStatus, currentView⟩ := seen
  have sameEpoch : epoch = key.epoch :=
    congrArg Prod.snd (Option.some.inj (viewed.symm.trans currentView))
  have valid := noOlder.resolve_right (by intro impossible; cases impossible)
  have ended := valid id attempt found sameIssue (sameEpoch ▸ smaller)
  cases running.symm.trans ended

#print axioms viewedKeyPassesNewAct
#print axioms stableCurrentEventuallyPassesEpochGate

end Engine.V7.Contracts.Proofs.R9A
