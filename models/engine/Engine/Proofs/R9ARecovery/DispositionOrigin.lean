import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- Native writes at an ordinary address are distinct from slot handover
and from updating a reservation's separate pre-ticket record. -/
def OrdinaryDispositionEvent (issue : Nat) (address : NativeDrain.Addr) : RuleRunner.Event → Prop
  | .drain (.cancel i a) | .drain (.complete i a) | .drain (.transfer i a _) => i = issue ∧ a = address
  | .drain (.cancelStart i id) => i = issue ∧ (.start, id) = address
  | _ => False

private theorem handoverKeepsOrdinaryDisposition (s : NativeDrain.State) (f : TimedFleet.State)
    (issue owner : Nat) (target : OpaqueModeDrain.Mode) (epoch : Nat) (address : NativeDrain.Addr)
    (ordinary : ∀ gen, address.1 ≠ .admissionGrant gen) :
    ((s.handoverGrants f owner target epoch).rows issue).dispositions address =
      (s.rows issue).dispositions address := by
  have other : address ≠ s.oldGrantAddr f owner address.2 := by
    intro same
    exact ordinary _ (congrArg Prod.fst same)
  by_cases same : issue = owner
  · simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same, other]
  · simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same]

private theorem afterAttachedKeepsOrdinaryDisposition (s : RuleRunner.NativeState) (f : TimedFleet.State)
    (issue owner : Nat) (mode : OpaqueModeDrain.State) (e : OpaqueModeDrain.Event) (address : NativeDrain.Addr)
    (ordinary : ∀ gen, address.1 ≠ .admissionGrant gen) :
    ((s.afterAttachedMode f owner mode e).drain.rows issue).dispositions address = (s.drain.rows issue).dispositions address := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    have same : ((s.drain.switchAttachedGrants f owner mode e).rows issue).dispositions address =
        (s.drain.rows issue).dispositions address := by
      cases e <;> try rfl
      case finishSwitch => exact handoverKeepsOrdinaryDisposition _ _ _ _ _ _ _ ordinary
      case abortSwitch =>
        unfold NativeDrain.State.switchAttachedGrants
        cases mode.phase <;> first | rfl | exact handoverKeepsOrdinaryDisposition _ _ _ _ _ _ _ ordinary
    split <;> exact same
  · rfl

private theorem setDispositionOnlyExact {s : NativeDrain.State} {i addr}
    (result : OpaqueModeDrain.Disposition) (issue : Nat) (address : NativeDrain.Addr)
    (fresh : (s.rows issue).dispositions address = none)
    (wrote : ((s.setRows i ((s.rows i).dispose addr result)).rows issue).dispositions address ≠ none) :
    i = issue ∧ addr = address := by
  by_cases sameIssue : issue = i
  · subst issue
    by_cases sameAddr : address = addr
    · exact ⟨rfl, sameAddr.symm⟩
    · exact (wrote (by simpa [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, sameAddr] using fresh)).elim
  · exact (wrote (by simpa [NativeDrain.State.setRows, put, sameIssue] using fresh)).elim

private theorem nativeOrdinaryDispositionLabel {s t : NativeDrain.State} {f g p e}
    (move : NativeDrain.Step s f p e t g) (issue : Nat) (address : NativeDrain.Addr)
    (ordinary : ∀ gen, address.1 ≠ .admissionGrant gen)
    (fresh : (s.rows issue).dispositions address = none) (wrote : (t.rows issue).dispositions address ≠ none) :
    OrdinaryDispositionEvent issue address (.drain e) := by
  cases move <;> try exact (wrote fresh).elim
  case authorizeStartCancellation =>
    expose_names
    apply False.elim
    apply wrote
    by_cases same : issue = i
    · simp only [NativeDrain.State.setRows, ite_eq_left same]
      exact same ▸ fresh
    · simpa only [NativeDrain.State.setRows, ite_eq_right same] using fresh
  case cancelStart => exact setDispositionOnlyExact .cancelled issue address fresh wrote
  case cancel => exact setDispositionOnlyExact .cancelled issue address fresh wrote
  case complete => exact setDispositionOnlyExact .completed issue address fresh wrote
  case transfer =>
    expose_names
    apply setDispositionOnlyExact (.transferred (s.transferTime f (x.key i) effect).clock) issue address fresh
    intro absent
    apply wrote
    by_cases same : issue = i <;> simpa [NativeDrain.State.setRows, put, same] using absent
  all_goals exact (wrote ((handoverKeepsOrdinaryDisposition _ _ _ _ _ _ _ ordinary).trans fresh)).elim

private theorem fleetDispositionFrame (s : RuleRunner.NativeState) (f t : TimedFleet.State) (e : TimedFleet.Event)
    (issue : Nat) (address : NativeDrain.Addr) :
    ((s.captureFleet f e t).drain.rows issue).dispositions address = (s.drain.rows issue).dispositions address := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem gapDispositionFrame (s : RuleRunner.NativeState) (f t : TimedFleet.State) (e : GapControls.Event)
    (issue : Nat) (address : NativeDrain.Addr) :
    ((s.captureGap f e t).drain.rows issue).dispositions address = (s.drain.rows issue).dispositions address := by
  cases cfg : s.limits <;> cases e <;> simp only [RuleRunner.NativeState.captureGap, cfg] <;>
    first | rfl | exact fleetDispositionFrame _ _ _ _ _ _

private theorem dispositionLabel {rules s t p e} (move : RuleRunner.Step rules s p e t)
    (issue : Nat) (address : NativeDrain.Addr) (ordinary : ∀ gen, address.1 ≠ .admissionGrant gen)
    (fresh : (s.native.drain.rows issue).dispositions address = none)
    (recorded : (t.native.drain.rows issue).dispositions address ≠ none) :
    OrdinaryDispositionEvent issue address e := by
  cases move <;> first
  | exact (recorded fresh).elim
  | exact (recorded ((fleetDispositionFrame _ _ _ _ issue address).trans fresh)).elim
  | exact (recorded ((gapDispositionFrame _ _ _ _ issue address).trans fresh)).elim
  | exact (recorded ((afterAttachedKeepsOrdinaryDisposition _ _ issue _ _ _ address ordinary).trans fresh)).elim
  | exact nativeOrdinaryDispositionLabel (by assumption) issue address ordinary fresh recorded
  | (cases ‹RuleRunner.Ingress› <;> exact (recorded fresh).elim)
  | (unfold RuleRunner.NativeState.recordReleaseEnd at recorded; split at recorded <;> exact (recorded fresh).elim)

/-- An ordinary disposition already present at a later query has an actual
first write at its original address. No later tick or different typed kind
can act as this handler. -/
theorem ordinaryDispositionHasFirstEdge {rules : Rules} (r : Runner rules) (boot : Boots r)
    (n issue : Nat) (address : NativeDrain.Addr) (ordinary : ∀ gen, address.1 ≠ .admissionGrant gen)
    (recorded : ((r.state n).native.drain.rows issue).dispositions address ≠ none) :
    ∃ m < n, ((r.state m).native.drain.rows issue).dispositions address = none ∧
      ((r.state (m+1)).native.drain.rows issue).dispositions address ≠ none ∧
      OrdinaryDispositionEvent issue address (r.event m) := by
  induction n with
  | zero => exact (recorded (congrArg (fun s : RuleRunner.NativeState => (s.drain.rows issue).dispositions address)
      boot.2.2.2.2.2)).elim
  | succ n ih =>
    by_cases fresh : ((r.state n).native.drain.rows issue).dispositions address = none
    · have step := r.valid n
      cases sender : r.senderEvent n with
      | some action => exact (recorded (by rw [((r.senderMoveAt n action).mp sender).2.1]; exact fresh)).elim
      | none =>
        rw [sender] at step
        exact ⟨n, Nat.lt_succ_self n, fresh, recorded, dispositionLabel step.1 issue address ordinary fresh recorded⟩
    · obtain ⟨m, before, first, after, event⟩ := ih fresh
      exact ⟨m, Nat.lt_trans before (Nat.lt_succ_self n), first, after, event⟩

#print axioms ordinaryDispositionHasFirstEdge

end Engine.V7.Contracts.Proofs.R9ARecovery
