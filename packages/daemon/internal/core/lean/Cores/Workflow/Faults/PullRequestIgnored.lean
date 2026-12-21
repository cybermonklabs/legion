import Cores.Workflow.PullRequestRules

/-!
# Planted fault: a step that ignores pull request events

`broken` is `Workflow.step` with its pull request arm taken away: a pull request event changes nothing, so the pull
request is not recorded and a held implementation's pass never moves on (doc.go:533-536, 667-674). It is written as the
copy at every other event, so it differs from the copy only where it means to, whatever arms the copy gains.
`broken_other`: at any other event it is the copy. `control`: at task `a`'s own pull
request event at the held pass's head, the copy moves task `a` on to testing and `broken` changes nothing.
`refutes`: `broken` does not meet `PullRequestEventRule`.

`unreconciled` is `Workflow.step` without S3b's technical suffix (the copy's `stepEvent`: no `reconcileTechnicalReads`
after a fact). `control_unreconciled`: at `PullRequestRules.plainFact`, the implementing gate's own event (no cause) in a
state whose table holds a `technical_read` episode no row holds, the copy moots that episode and `unreconciled` emits
nothing. `refutes_unreconciled`: `unreconciled` does not meet `PullRequestEventRule`, whose technical suffix the copy
meets.
-/

namespace Workflow.Faults.PullRequestIgnored

open PullRequestRules

/-- `Workflow.step`, but a pull request event changes nothing. -/
def broken (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventPullRequest then (s, []) else step s e

/-- At every event that is not a pull request event, `broken` is the copy. -/
theorem broken_other (s : State) (e : Event) (hk : ¬ e.kind = EventPullRequest) : broken s e = step s e := by
  simp [broken, hk]

/-- Task `a`'s own pull request event at `h9`, the head of the held pass. -/
def synced : Event := prEvent "a" "h9" false

/-- On the same input, the copy moves task `a` from implementing (2) to testing (3) and owes the tester, and `broken`
leaves the state as it was and emits nothing. -/
theorem control :
    (step held synced).1.tasks.map (·.«at») = [3] ∧
    (step held synced).2.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    broken held synced = (held, []) ∧ step held synced ≠ broken held synced := by
  decide +kernel

/-- `broken` does not meet doc.go:667-674: the copy meets it, the rule fixes the whole output, and the two differ at
`synced`. -/
theorem refutes : ¬ PullRequestEventRule broken := fun h =>
  control.2.2.2 (rule_determines pull_request_event_rule h held synced rfl rfl)

/-- `Workflow.step` without S3b's technical suffix: each fact's own step, with no reconciliation of the technical
reads. -/
def unreconciled (s : State) (e : Event) : State × List Effect := stepEvent s e

/-- At `plainFact` the copy moots the episode no row holds; `unreconciled` emits nothing. -/
theorem control_unreconciled :
    (unreconciled orphaned plainFact).2 = [] ∧
    (step orphaned plainFact).2.map (fun f => (f.kind, f.moot.episode)) = [(EffectMoot, 7)] ∧
    step orphaned plainFact ≠ unreconciled orphaned plainFact := by
  decide +kernel

/-- `unreconciled` does not meet doc.go:667-674 with S3b's technical suffix: the copy meets it, the rule fixes the whole
output of a pull request event with no cause, and the two differ at `plainFact`. -/
theorem refutes_unreconciled : ¬ PullRequestEventRule unreconciled := fun h =>
  control_unreconciled.2.2 (rule_determines pull_request_event_rule h orphaned plainFact rfl rfl)

/-- info: 'Workflow.Faults.PullRequestIgnored.broken_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms broken_other
/-- info: 'Workflow.Faults.PullRequestIgnored.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.PullRequestIgnored.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.PullRequestIgnored
