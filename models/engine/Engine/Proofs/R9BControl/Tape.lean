import Engine.Proofs.FairContinuation.RecurrentPair

namespace Engine.V7.Contracts.Proofs.R9BControl

open Engine.V6 TimedFleet FairContinuation

/-- Both arms take the same numbered sample. The projections may perform
 different internal moves there, but their inputs are checked separately. -/
def tapeSchedule : Schedule Nat Nat where
  legal s a t := a = s ∧ t = s + 1
  serves _ _ _ _ := False
  next s := ⟨s, s + 1, rfl, rfl⟩

def tapeProjection {rules : Rules} (r : Runner rules) (uniform : r.originalUntil = 0) :
    tapeSchedule.Projection rules where
  view s := ⟨r.state s, r.sender s⟩
  choice a := ⟨r.owner a, r.event a, r.senderEvent a, none⟩
  sound s a t legal := by
    change a = s ∧ t = s + 1 at legal
    obtain ⟨label, after⟩ := legal
    subst a
    subst t
    simpa only [Runner.policy, uniform, Nat.not_lt_zero, ite_false] using r.valid s

private theorem tapeSteps {states actions} (legal : tapeSchedule.TraceLegal states actions)
    (first : states 0 = 0) : states = id ∧ actions = id := by
  have position (n : Nat) : states n = n := by
    induction n with
    | zero => exact first
    | succ n ih => exact (legal n).2.trans (congrArg (· + 1) ih)
  exact ⟨funext position, funext fun n => (legal n).1.trans (position n)⟩

/-- Every exact service may be offered initially. Beyond a finite cut none
of these fixed selectors can still recur. Finite-prefix work must have its
own actual edges; this does not invent a service for an enabled selector. -/
structure DrainsQuietly {rules : Rules} (r : Runner rules) : Prop where
  native : ∀ {p selects}, NativeNeed p selects → ∀ n,
    ¬ Recurs (fun k => NativeOffer (r.policy k) ⟨r.state k, r.sender k⟩ p selects) n
  scopedOffers : ∀ {selects}, ScopedNeed selects → ∀ n,
    ¬ Recurs (fun k => NativeOffer (r.policy k) ⟨r.state k, r.sender k⟩ .dispatch (selects (r.state k))) n
  sender : ∀ {p action}, SenderNeed p action → ∀ n,
    ¬ Recurs (fun k => SenderOffer (r.policy k) ⟨r.state k, r.sender k⟩ p action) n
  duty : ∀ duty attempt n, ¬ Recurs (fun k => DutyDeliveryEnabled r k duty attempt) n
  clock : ClockRuns r
  operator : ReleaseOperatorService r

private theorem tapeCoverage {rules : Rules} (r : Runner rules) (uniform : r.originalUntil = 0)
    (quiet : DrainsQuietly r) (states actions) (legal : tapeSchedule.TraceLegal states actions)
    (first : states 0 = 0) : tapeSchedule.RecurrentCoverage states actions ((tapeProjection r uniform).runner legal) := by
  obtain ⟨rfl, rfl⟩ := tapeSteps legal first
  have identical : (tapeProjection r uniform).runner legal = r := by
    cases r
    cases uniform
    rfl
  rw [identical]
  exact ⟨fun h n recurring => False.elim (quiet.native h n recurring),
    fun h n recurring => False.elim (quiet.scopedOffers h n recurring),
    fun h n recurring => False.elim (quiet.sender h n recurring),
    fun duty attempt n recurring => False.elim (quiet.duty duty attempt n recurring), quiet.clock, quiet.operator⟩

theorem pairTapes {left right : Rules} (a : Runner left) (b : Runner right)
    (goodUniform : a.originalUntil = 0) (badUniform : b.originalUntil = 0)
    (goodQuiet : DrainsQuietly a) (badQuiet : DrainsQuietly b) :
    Temporal a ∧ Temporal b := by
  obtain ⟨good, bad, states, actions, first, legal, _, goodFollows, badFollows, goodFair, badFair⟩ :=
    tapeSchedule.pairedRecurrentFairRun (tapeProjection a goodUniform) (tapeProjection b badUniform) 0
      (fun s e lawful initial _ => tapeCoverage a goodUniform goodQuiet s e lawful initial)
      (fun s e lawful initial _ => tapeCoverage b badUniform badQuiet s e lawful initial)
  obtain ⟨rfl, rfl⟩ := tapeSteps legal first
  have identify {rules : Rules} (p q : Runner rules) (uniform : q.originalUntil = 0)
      (follows : (tapeProjection q uniform).Follows p id id) : p = q := by
    obtain ⟨policy, exactAt⟩ := follows
    have state : p.state = q.state := funext fun n => (exactAt n).1
    have sender : p.sender = q.sender := funext fun n => (exactAt n).2.1
    have owner : p.owner = q.owner := funext fun n => (exactAt n).2.2.1
    have event : p.event = q.event := funext fun n => (exactAt n).2.2.2.1
    have sends : p.senderEvent = q.senderEvent := funext fun n => (exactAt n).2.2.2.2
    have first : p.originalUntil = q.originalUntil := policy.trans uniform.symm
    cases p
    cases q
    cases state
    cases sender
    cases owner
    cases event
    cases sends
    cases first
    rfl
  exact ⟨identify good a goodUniform goodFollows ▸ goodFair, identify bad b badUniform badFollows ▸ badFair⟩

#print axioms pairTapes

end Engine.V7.Contracts.Proofs.R9BControl
