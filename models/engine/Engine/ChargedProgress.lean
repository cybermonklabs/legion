import Engine.RulesV4

namespace Engine.Charged

inductive ChargeKey where
  | answer (id : Nat) | wait (id : Nat) | outcome (id : Nat) | sessionStart (id : SessionId)
  deriving DecidableEq, Repr

inductive Activity where
  | answer (id : Nat) (reply : StatusReply)
  | acceptedWait (id : Nat) | outcome (id : Nat) | sessionStart (id : SessionId)
  | output | stillWorking | tick
  deriving Repr

def Activity.charge : Activity → Option ChargeKey
  | .answer id _ => some (.answer id)
  | .acceptedWait id => some (.wait id)
  | .outcome id => some (.outcome id)
  | .sessionStart id => some (.sessionStart id)
  | _ => none

structure Window where
  epoch : Nat := 0
  charged : List ChargeKey := []
  quietAge : Nat := 0
  deriving Repr

-- A reset occurs only on a new charge in the current epoch. A replay of the
-- same answer can't charge or reset age. A person's answer opens a new window.
def Window.observe (w : Window) (epoch : Nat) (activity : Activity) : Window :=
  let aged := { w with quietAge := w.quietAge + 1 }
  if epoch ≠ w.epoch then aged else
    match activity.charge with
    | none => aged
    | some key =>
      if key ∈ w.charged then aged else { w with charged := key :: w.charged, quietAge := 0 }

def Window.personAnswered (w : Window) : Window := { epoch := w.epoch }

theorem observationPreservesCharging (w : Window) (epoch : Nat) (event : Activity) :
    w.charged.length ≤ (w.observe epoch event).charged.length ∧
    ((w.observe epoch event).charged.length = w.charged.length →
      (w.observe epoch event).quietAge = w.quietAge + 1) := by
  unfold Window.observe
  split
  · exact ⟨Nat.le_refl _, fun _ => rfl⟩
  · split
    · exact ⟨Nat.le_refl _, fun _ => rfl⟩
    · split
      · exact ⟨Nat.le_refl _, fun _ => rfl⟩
      · exact ⟨Nat.le_succ _, fun impossible => (Nat.succ_ne_self _ impossible).elim⟩

theorem replayAndRefusalControls :
    let w := ({} : Window).observe 0 (.answer 0 (.refused .checksNotHolding))
    w.charged.length = 1 ∧ (w.observe 0 (.answer 0 (.refused .checksNotHolding))).charged.length = 1 ∧
    (w.observe 0 (.answer 0 (.refused .checksNotHolding))).quietAge = 1 ∧
    (w.observe 0 (.answer 1 (.refused .checksNotHolding))).charged.length = 2 ∧
    (w.observe 1 (.sessionStart 1)).charged.length = 1 ∧ w.personAnswered.charged = [] :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- The counter and age expose the issue-level interface of the engine. `Due`
    means the threshold or the last issue-level quiet deadline has been reached.
    `Resolved` is P1's `done`, an open Dispatch ask, or a recorded person/controller stop. -/
structure Monitor where
  window : Nat → Window
  status : Nat → IssueStatus
  openToldAsk : Nat → Bool
  recordedStop : Nat → Bool

def Monitor.resolved (m : Monitor) (n : Nat) : Prop :=
  m.status n = .done ∨ m.openToldAsk n = true ∨ m.recordedStop n = true

def P1 (m : Monitor) : Prop := ∃ n, m.resolved n

def Due (m : Monitor) (budget deadline t : Nat) : Prop :=
  budget ≤ (m.window t).charged.length ∨ deadline ≤ (m.window t).quietAge

/-- Before the first P1 outcome, there is no person-answer reset or epoch stop.
    Every logical clock tick either charges a new event or increases quiet age. -/
def Charging (m : Monitor) : Prop :=
  ∀ n, (∀ k ≤ n + 1, ¬ m.resolved k) →
    (m.window n).charged.length ≤ (m.window (n + 1)).charged.length ∧
    ((m.window (n + 1)).charged.length = (m.window n).charged.length →
      (m.window (n + 1)).quietAge = (m.window n).quietAge + 1)

/-- Once due, the daemon and Dispatch eventually deliver the issue's ask
    unless a terminal status or recorded stop already resolves the issue.
    This is a service obligation; mere per-session fairness does not imply it. -/
def DueEscalationDelivered (m : Monitor) (budget deadline : Nat) : Prop :=
  ∀ t, Due m budget deadline t → ∃ u ≥ t, m.resolved u

theorem p1WithCharging (m : Monitor) (budget deadline : Nat)
    (charging : Charging m) (delivery : DueEscalationDelivered m budget deadline) : P1 m := by
  apply Classical.byContradiction
  intro noResolution
  have never (n : Nat) : ¬ m.resolved n := fun h => noResolution ⟨n, h⟩
  let count := fun n => (m.window n).charged.length
  let age := fun n => (m.window n).quietAge
  have next (n : Nat) := charging n (fun k _ => never k)
  have mono {n m : Nat} (later : n ≤ m) : count n ≤ count m := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    clear later
    induction k with
    | zero => exact Nat.le_refl _
    | succ k ih => exact Nat.le_trans ih (next (n + k)).1
  have noDue (t : Nat) : ¬ Due m budget deadline t := by
    intro due
    obtain ⟨u, _, resolved⟩ := delivery t due
    exact never u resolved
  have stable : ∃ n, ∀ t ≥ n, count t = count n := by
    apply Classical.byContradiction
    intro notStable
    have rises (n : Nat) : ∃ t ≥ n, count n < count t := by
      apply Classical.byContradiction
      intro noRise
      apply notStable
      refine ⟨n, fun t later => Nat.le_antisymm ?_ (mono later)⟩
      exact Nat.le_of_not_gt (fun h => noRise ⟨t, later, h⟩)
    have enough (k : Nat) : ∃ n, k ≤ count n := by
      induction k with
      | zero => exact ⟨0, Nat.zero_le _⟩
      | succ k ih =>
        obtain ⟨n, bound⟩ := ih
        obtain ⟨t, _, bigger⟩ := rises n
        exact ⟨t, by omega⟩
    obtain ⟨t, enoughCharges⟩ := enough budget
    exact noDue t (Or.inl enoughCharges)
  obtain ⟨n, tail⟩ := stable
  have elapsed (k : Nat) : age (n + k) = age n + k := by
    induction k with
    | zero => rfl
    | succ k ih =>
      have eq : count (n + k + 1) = count (n + k) :=
        (tail (n + k + 1) (by omega)).trans (tail (n + k) (by omega)).symm
      have grows : age (n + k + 1) = age (n + k) + 1 := (next (n + k)).2 eq
      exact grows.trans (congrArg (· + 1) ih)
  apply noDue (n + deadline)
  right
  change deadline ≤ age (n + deadline)
  rw [elapsed]
  omega

/-- The unresolved prefix follows the concrete event counter. A reset by a
    person answer is only possible after the prefix already contains an ask. -/
def ObservedBeforeResolution (m : Monitor) : Prop :=
  ∀ n, (∀ k ≤ n + 1, ¬ m.resolved k) →
    ∃ epoch event, m.window (n + 1) = (m.window n).observe epoch event

theorem p1ForObservedWindow (m : Monitor) (budget deadline : Nat)
    (observed : ObservedBeforeResolution m)
    (delivery : DueEscalationDelivered m budget deadline) : P1 m := by
  apply p1WithCharging m budget deadline ?_ delivery
  intro n unresolved
  obtain ⟨epoch, event, updated⟩ := observed n unresolved
  rw [updated]
  exact observationPreservesCharging _ _ _

/-- Control: a reset that is not charged can repeat forever without either
    threshold becoming due. `uncharged` stands for misclassified accepted waits
    or outcome reports, not output that the real clock ignores. -/
private def uncharged : Monitor := ⟨fun _ => {}, fun _ => .in_progress, fun _ => false, fun _ => false⟩

private theorem unchargedNeverResolves (t : Nat) : ¬ uncharged.resolved t := by
  intro h
  rcases h with done | ask | stop <;> contradiction

theorem unchargedResetControl : ¬ Charging uncharged ∧
    (∀ t, ¬ Due uncharged 1 1 t) ∧ ¬ P1 uncharged := by
  refine ⟨?_, ?_, ?_⟩
  · intro charges
    exact (by decide : ¬ 0 = 1) ((charges 0 (fun k _ => unchargedNeverResolves k)).2 rfl)
  · intro t due
    rcases due with low | low <;> exact (by decide : ¬ 1 ≤ 0) low
  · rintro ⟨_, impossible⟩
    exact unchargedNeverResolves _ impossible

/-- A failed close check makes every matching close request refuse, even though
    the receiver is available. Fresh ids grow the amended counter but not a
    committed-only counter. -/
theorem refusedCloseCounterControl (id : Nat) :
    let d : DispatchFacts := {
      status := put (fun _ => none) 0 (some .retro)
      checks := put (fun _ => none) (0, 0) (some .failed) }
    let req : StatusRequest := ⟨0, .retro, .done⟩
    d.validReply req (.refused .checksNotHolding) ∧
      (d.answer ⟨.architect, 0, id⟩ req (.refused .checksNotHolding)).status 0 = some .retro ∧
      (({} : Window).observe 0 (.answer id (.refused .checksNotHolding))).charged.length = 1 := by
  refine ⟨⟨rfl, ?_⟩, rfl, rfl⟩
  intro holds
  have impossible := holds 0 .failed rfl
  cases impossible

end Engine.Charged
