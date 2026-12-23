import Engine.Proofs.R9.Terminal

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

inductive StoredOutbox where
  | work (id : Nat) (duty : DispatchDuty)
  | grant (id : Nat) (reservation : Admission.Reservation)

def StoredOutbox.atCut (req : StoredOutbox) (s : RuleRunner.State) : Prop :=
  match req with
  | .work id duty => (fleet s).workRequests id = some duty
  | .grant id reservation => (fleet s).grants id = some reservation

private theorem outboxEstablishesMode {s t : RuleRunner.State} {p event} (req : StoredOutbox)
    (step : RuleRunner.Step Original s p event t) (prior : req.atCut s → s.keepsMode s.fleet)
    (stored : req.atCut t) : t.keepsMode t.fleet := by
  have carried := step.preservesModeAttachment.2
  cases req <;> cases step <;> first | assumption | exact carried (prior stored) | skip
  all_goals
    first
    | (expose_names;
        cases e <;> try exact keepsMode;
        cases Audit.originalStep move;
        exact carried (prior stored))
    | (expose_names;
        cases e <;> try exact keepsMode;
        rename_i label;
        cases label <;> try exact keepsMode;
        cases move;
        cases ‹TimedFleet.Step _ _ _ _›;
        exact carried (prior stored))

/-- From a booted composed run, a durable request justifies the attached
mode frame. This doesn't require a live transport cursor at that cut. -/
theorem bootedOutboxMode (r : Runner Original) (boot : Boots r) (req : StoredOutbox) (n : Nat) :
    req.atCut (r.state n) → (r.state n).keepsMode (timed (r.state n)) := by
  induction n with
  | zero =>
    intro impossible
    obtain ⟨⟨_, _, _, initial⟩, _⟩ := boot
    cases req with
    | work id duty =>
      change (r.state 0).fleet.fleet.workRequests id = some duty at impossible
      rw [initial] at impossible
      cases impossible
    | grant id reservation =>
      change (r.state 0).fleet.fleet.grants id = some reservation at impossible
      rw [initial] at impossible
      cases impossible
  | succ n prior =>
    intro stored
    cases sender : r.senderEvent n with
    | none =>
      have valid := r.valid n
      rw [sender] at valid
      have move := valid.1
      change RuleRunner.Step (r.policy n) _ _ _ _ at move
      have pinned : r.policy n = Original := by simp [Runner.policy]
      rw [pinned] at move
      exact outboxEstablishesMode req move prior stored
    | some action =>
      have same := ((r.senderMoveAt n action).mp sender).2.1
      rw [same] at stored ⊢
      exact prior stored

#print axioms StoredOutbox.atCut
#print axioms bootedOutboxMode

end Engine.V7.Contracts.Proofs.R9
