import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem nativeCancellationSticks {d d' : NativeDrain.State} {f g : TimedFleet.State} {p e}
    (move : NativeDrain.Step d f p e d' g) (attempt : Nat) (record : NativeDrain.WorkerCancellation)
    (present : d.workerCancellations attempt = some record) : d'.workerCancellations attempt = some record := by
  cases move <;> try exact present
  case cancelWorkerReservation =>
    expose_names
    by_cases same : attempt = attempt_1
    · subst attempt
      have fresh := allowed.2.2.2.2.2.2.2.1
      rw [present] at fresh
      cases fresh
    · simpa [put, same] using present

private theorem capturedCancellationTable (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : TimedFleet.Event) :
    (s.captureFleet f e g).drain.workerCancellations = s.drain.workerCancellations := by
  unfold RuleRunner.NativeState.captureFleet
  change (if s.limits.isSome then s.drain.afterFleet f e g else s.drain).workerCancellations = _
  split <;> rfl

private theorem attachedCancellationTable (s : RuleRunner.NativeState) (f : TimedFleet.State)
    (issue : Nat) (next : OpaqueModeDrain.State) (e : OpaqueModeDrain.Event) :
    (s.afterAttachedMode f issue next e).drain.workerCancellations = s.drain.workerCancellations := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    split <;> cases e <;> try rfl
    all_goals unfold NativeDrain.State.switchAttachedGrants; cases next.phase <;> rfl
  · rfl

private theorem cancellationSticksAcrossStep {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) (attempt : Nat) (record : NativeDrain.WorkerCancellation)
    (present : s.native.drain.workerCancellations attempt = some record) :
    t.native.drain.workerCancellations attempt = some record := by
  cases move <;> try exact present
  case fleet | admission | parent | acceptReady | recoverReady | eligibility =>
    exact (congrFun (capturedCancellationTable _ _ _ _) attempt).trans present
  case mode => exact (congrFun (attachedCancellationTable _ _ _ _ _) attempt).trans present
  case gap =>
    unfold RuleRunner.NativeState.captureGap
    split
    · exact present
    · cases ‹GapControls.Event› <;> first | exact present |
        exact (congrFun (capturedCancellationTable _ _ _ _) attempt).trans present
  case drain => exact nativeCancellationSticks (by assumption) attempt record present
  case ingress => cases ‹RuleRunner.Ingress› <;> exact present
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact present

/-- A selected pre-ticket cancellation is the only writer of its durable
record, and the guard prevents another cancellation from replacing it. -/
theorem recordedWorkerCancellationPersists (r : Runner Original) (n attempt : Nat)
    (record : NativeDrain.WorkerCancellation)
    (present : (r.state n).native.drain.workerCancellations attempt = some record) :
    ∀ m ≥ n, (r.state m).native.drain.workerCancellations attempt = some record := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact present
  | succ j prior =>
    change (r.state (n+j+1)).native.drain.workerCancellations attempt = some record
    cases sender : r.senderEvent (n+j) with
    | some a => rwa [((r.senderMoveAt (n+j) a).mp sender).2.1]
    | none =>
      have valid := r.valid (n+j)
      rw [sender] at valid
      have move : RuleRunner.Step Original (r.state (n+j)) (r.owner (n+j))
          (r.event (n+j)) (r.state (n+j+1)) := by simpa only [Runner.policy, ite_self] using valid.1
      exact cancellationSticksAcrossStep move attempt record prior

private theorem recordsExactCancellation {d d' : NativeDrain.State} {f g : TimedFleet.State} {p issue attempt source successor}
    (move : NativeDrain.Step d f p (.cancelWorkerReservation issue attempt source successor) d' g) :
    d'.workerCancellations attempt = some ⟨source, (d.ledger f issue).epoch, successor⟩ := by
  cases move
  simp [put]

/-- Under the scoped Dispatch service, the same frozen worker reservation
is eventually cancelled, on the same issue and generation, or was already
cancelled there. A later action cannot overwrite the exact receipt. -/
theorem frozenWorkerEventuallyCancelled (r : Runner Original) (service : DrainDispositionService r)
    (n issue epoch : Nat) (worker : NativeDrain.CommittedWorker)
    (generation : ∀ m ≥ n, ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = epoch)
    (opportunities :
      (∀ m ≥ n, ∀ successor, (r.state m).native.drain.workerCancellations worker.decision.work.worker ≠
        some ⟨worker, epoch, successor⟩) →
      ∀ k ≥ n, ∃ m ≥ k, ∃ successor,
        (r.state m).native.drain.workerCancellationEnabled (timed (r.state m)) issue worker.decision.work.worker worker successor ∧
        (r.state m).keepsMode (timed (r.state m)) ∧ (r.state m).native.pendingInput = none) :
    ∃ k ≥ n, ∃ successor, ∀ m ≥ k,
      (r.state m).native.drain.workerCancellations worker.decision.work.worker = some ⟨worker, epoch, successor⟩ := by
  classical
  let attempt := worker.decision.work.worker
  have written : ∃ k ≥ n, ∃ successor,
      (r.state k).native.drain.workerCancellations attempt = some ⟨worker, epoch, successor⟩ := by
    apply Classical.byContradiction
    intro absent
    obtain ⟨m, later, chosen, successor, label, _⟩ := service.2.2.2 issue attempt worker n (by
      intro k lower
      obtain ⟨m, after, succId, enabled, mode, quiet⟩ := opportunities
        (fun j since successor found => absent ⟨j, since, successor, found⟩) k lower
      let event := NativeDrain.Event.cancelWorkerReservation issue attempt worker succId
      have keeps : (r.state m).keepsMode (NativeDrain.writeWorkerRedecision (timed (r.state m)) worker succId) := by
        cases succId <;> exact mode
      have step := RuleRunner.Step.drain (rules := Original) (r.state m) (e := event) rfl
        (.cancelWorkerReservation _ _ issue attempt worker succId enabled) keeps (Or.inr (Or.inl rfl)) trivial
      have offered : ∃ next, RuleRunner.Step Original (r.state m) .dispatch (.drain event) next := ⟨_, step⟩
      obtain ⟨next, actual⟩ := offered
      have pinned : r.policy m = Original := by simp [Runner.policy]
      refine ⟨m, after, .drain event, next, ?_⟩
      constructor
      · exact ⟨succId, rfl, enabled⟩
      · constructor
        · rw [pinned]; exact actual
        · rw [pinned]; exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet])))
    have actual := (r.nativeStepAt m _ label (by intro _ impossible; cases impossible)).drainEffect
    have wrote := recordsExactCancellation actual
    rw [generation m later] at wrote
    exact absent ⟨m+1, Nat.le_trans later (Nat.le_succ _), successor, wrote⟩
  obtain ⟨k, later, successor, receipt⟩ := written
  exact ⟨k, later, successor, recordedWorkerCancellationPersists r k attempt _ receipt⟩

/-- All workers in one finite frozen cut settle after the largest of their
individual service cuts. The list comes from the durable fence table. -/
theorem finiteFrozenWorkersCovered (r : Runner Original) (service : DrainDispositionService r)
    (n issue epoch : Nat) (cut : List NativeDrain.CommittedWorker)
    (generation : ∀ m ≥ n, ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = epoch)
    (frozen : ∀ m ≥ n, ((r.state m).native.drain.workerCuts (issue, epoch)).getD [] = cut)
    (opportunities : ∀ worker ∈ cut,
      (∀ m ≥ n, ∀ successor, (r.state m).native.drain.workerCancellations worker.decision.work.worker ≠
        some ⟨worker, epoch, successor⟩) →
      ∀ k ≥ n, ∃ m ≥ k, ∃ successor,
        (r.state m).native.drain.workerCancellationEnabled (timed (r.state m)) issue worker.decision.work.worker worker successor ∧
        (r.state m).keepsMode (timed (r.state m)) ∧ (r.state m).native.pendingInput = none) :
    ∃ k ≥ n, ∀ m ≥ k, (r.state m).native.drain.workerCovered (timed (r.state m)) issue := by
  have each : ∀ worker ∈ cut, ∃ k ≥ n, ∃ successor,
      ∀ m ≥ k, (r.state m).native.drain.workerCancellations worker.decision.work.worker = some ⟨worker, epoch, successor⟩ :=
    fun worker member => frozenWorkerEventuallyCancelled r service n issue epoch worker generation (opportunities worker member)
  have all : ∃ k ≥ n, ∀ m ≥ k, ∀ worker ∈ cut, ∃ successor,
      (r.state m).native.drain.workerCancellations worker.decision.work.worker = some ⟨worker, epoch, successor⟩ := by
    clear frozen opportunities
    induction cut with
    | nil => exact ⟨n, Nat.le_refl _, fun _ _ _ impossible => by cases impossible⟩
    | cons worker tail ih =>
      obtain ⟨k, lower, result, settled⟩ := each worker (List.mem_cons_self ..)
      obtain ⟨j, _, others⟩ := ih (fun w member => each w (List.mem_cons_of_mem _ member))
      refine ⟨max k j, Nat.le_trans lower (Nat.le_max_left ..), fun m after w member => ?_⟩
      rcases List.mem_cons.mp member with rfl | tailMember
      · exact ⟨result, settled m (Nat.le_trans (Nat.le_max_left ..) after)⟩
      · exact others m (Nat.le_trans (Nat.le_max_right ..) after) w tailMember
  obtain ⟨k, lower, final⟩ := all
  refine ⟨k, lower, fun m later => ?_⟩
  have after := Nat.le_trans lower later
  unfold NativeDrain.State.workerCovered
  dsimp only
  rw [generation m after, frozen m after]
  exact final m later

#print axioms recordedWorkerCancellationPersists
#print axioms frozenWorkerEventuallyCancelled
#print axioms finiteFrozenWorkersCovered

end Engine.V7.Contracts.Proofs.R9BSilent
