import Engine.Proofs.Outbox.WorkAuthorStamp
import Engine.Proofs.R9ARecovery.AskService
import Engine.Proofs.R9ARecovery.AuthorSlot
import Engine.Proofs.R9ARecovery.FirstFence

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private abbrev askAuthor (id actor : Nat) : TimedFleet.Event := .base (.engine (.engine (.authorAsk id actor)))

private theorem askAuthorRoute {event : RuleRunner.Event} {id actor : Nat}
    (label : event.capturedFleet = some (askAuthor id actor)) :
    event = .fleet (askAuthor id actor) ∨ event = .gap (.fleet (askAuthor id actor)) := by
  cases event <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj label))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun e => RuleRunner.Event.gap (.fleet e)) (Option.some.inj label))
  case acceptReady => cases label
  case recoverReady => cases label
  case dutyInput duty _ => cases duty <;> cases label
  case duties e => cases e <;> try cases label; cases ‹NativeDuties.Duty› <;> cases label
  case eligibility => simp [RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event, askAuthor] at label

private theorem askAuthorMove {s t : RuleRunner.State} {part event id actor}
    (move : RuleRunner.Step Original s part event t) (label : event.capturedFleet = some (askAuthor id actor)) :
    TimedFleet.Step s.fleet part (askAuthor id actor) t.fleet := by
  rcases askAuthorRoute label with rfl | rfl
  · cases move with
    | fleet => exact Audit.originalStep (by assumption)
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
      | native actual => exact actual
      | observed actual => cases actual
      | _ => contradiction
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
      · exact actual
      · cases observed
  · cases move
    cases ‹GapControls.Step _ _ _ _ _›
    assumption

private theorem observedAskAuthor {s t : TimedFleet.State} {part id actor}
    (step : TimedFleet.Step s part (askAuthor id actor) t) :
    ∃ ask row attempt, (NativeDrain.world t).agents.personAskIntents id = some ask ∧
      (NativeDrain.world s).dispatch.issues ask.key.issue = some row ∧ row.key ask.key.issue = ask.key ∧
      (NativeDrain.world s).currentArchitect ask.key attempt ∧
      (NativeDrain.world t).dispatch.issues ask.key.issue = some row := by
  cases step
  simp only [NativeDrain.world, TimedFleet.afterBaseFleet]
  cases ‹Fleet.Step _ _ _ _›
  cases ‹Engine.V7.Step _ _ _ _›
  cases ‹Move _ _ _ _›
  expose_names
  exact ⟨ask, x, attempt, by simp [put], found, epoch.symm, current, found⟩

/-- The exact ask intent starts an active native window on the same
admitted run as its actual author, regardless of the actor's later fate. -/
theorem askOpensExactActiveWindow (r : Runner Original) (input : InputTrace) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat)
    (intent : (project r input).actionIntent n issue (.ask id)) :
    ∃ ask row stamp, (world (r.state (n+1))).agents.personAskIntents id = some ask ∧ ask.key.issue = issue ∧
      (world (r.state (n+1))).dispatch.issues issue = some row ∧ row.key issue = ask.key ∧
      stamp = ⟨id, .personAsk, NativeDrain.issueMode row, row.modeEpoch⟩ ∧
      ActiveStampWindow (r.state (n+1)) issue stamp.epoch stamp.mode ∧
      ((r.state (n+1)).native.drain.rows issue).effects (.personAsk, id) = some stamp ∧
      ((r.state (n+1)).native.drain.rows issue).dispositions (.personAsk, id) = none ∧
      (timed (r.state (n+1))).current ask.key ∧ (fleet (r.state (n+1))).hasAdmittedSlot ask.key := by
  have exactIntent := intent
  change (world (r.state n)).agents.personAskIntents id = none ∧
    ∃ ask, (world (r.state (n+1))).agents.personAskIntents id = some ask ∧ ask.key.issue = issue at exactIntent
  obtain ⟨absent, ask, authored, scope⟩ := exactIntent
  obtain ⟨birth, earlier, actor, _, label, _, _, signed⟩ := Ownership.askHistory r boot (n+1) id ask authored
  have exactBirth : birth = n := by
    apply Classical.byContradiction
    intro other
    have impossible := authoredAskPersists r (birth+1) n id (by omega) ask signed
    rw [absent] at impossible
    cases impossible
  subst birth
  have edge := r.nativeStepAt n _ rfl (by intro action impossible; rw [impossible] at label; cases label)
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy] at edge
  obtain ⟨actual, row, attempt, wrote, known, key, reader, retained⟩ := observedAskAuthor (askAuthorMove edge label)
  have same := Option.some.inj (wrote.symm.trans authored)
  subst actual
  let stamp : OpaqueModeDrain.Effect := ⟨id, .personAsk, NativeDrain.issueMode row, row.modeEpoch⟩
  have before : (world (r.state n)).dispatch.issues issue = some row := by simpa only [scope] using known
  have captured : NativeDrain.captureQueue (r.state n).native.drain (timed (r.state n)) (timed (r.state (n+1)))
      (askAuthor id actor) issue (.personAsk, id) = some stamp := by
    change (if decide (id = id ∧ (world (r.state n)).agents.personAskIntents id = none) &&
      ((world (r.state (n+1))).agents.personAskIntents id).any (fun a => decide (a.key.issue = issue)) then
        ((world (r.state n)).dispatch.issues issue).map
          (fun x => (⟨id, .personAsk, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect))
      else none) = _
    simp [absent, authored, scope, before, stamp]
  obtain ⟨next, present, opened⟩ := Outbox.authorOpensWindow r boot limits configured n issue (.personAsk, id) stamp _ label captured
  have sameRow := Option.some.inj (present.symm.trans (show (world (r.state (n+1))).dispatch.issues issue = some row by
    simpa only [scope] using retained))
  subst next
  obtain ⟨current, admitted⟩ := authorHasCurrentAdmittedRun r boot n attempt ask.key row known key reader
  have wasActive : row.active := by
    obtain ⟨atAuthor, ready, _, active⟩ := current
    have equal := Option.some.inj (ready.symm.trans known)
    subst atAuthor
    exact active
  exact ⟨ask, row, stamp, authored, scope, present, by simpa only [scope] using key, rfl,
    ⟨opened.active, opened.epoch, row, present, opened.rowEpoch, opened.mode⟩, opened.queued, opened.undisposed,
    ⟨row, retained, key.symm, wasActive⟩,
    R9A.currentAdmittedSlotPersists r boot n ask.key current admitted⟩

#print axioms askOpensExactActiveWindow

end Engine.V7.Contracts.Proofs.R9ARecovery
