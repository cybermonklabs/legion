import Cores.Workflow.PullRequestRules
-- import Cores.Workflow.Proofs
-- import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance at 4426a10b6bae: no statement says what a pull request event must do

doc.go rule 17 (lines 532-535): an implementer's completion "where GitHubUnread and it is open at another head than
r.Commit, T is held: notice (pull-request-missing) to Owner, and a pull request event moves it on"; doc.go:663-669: a
PullRequest event that is T's own, at p's Head equal to the row's Commit, "T moves on as a report's move does".
R9's `valid_report_advances` asks that a valid passing report open the next step's task; for a held implementation the
report itself only holds T (`clause_held`, `Stays` with the missing notice), and only the pull request event opens
the next step. No registered statement reads a pull request event's output: `ValidReportAdvances` reads reports, and
the fifteen C5-side statements only bound what the step may emit (`OpenOnce`, `CloseOnlyAtOutcome`,
`MootOnlyAtWithdrawal`) or read other events.

`silentPR` is `Workflow.step` except that a pull request event changes nothing and emits nothing. At 4426a10b6bae
`satisfies_all` proved it satisfies `ValidReportAdvances` and all fifteen statements of `AccWf.Transport.AllC5`
(every step-function statement the entry registers). `held_pass_never_moves`: on `Witness.at_ 2`, the implementer's
valid pass at head `h9`, which GitHub's pull request does not hold yet, is held by both steps alike; then the pull
request's event at `h9` moves task `a` on to testing and owes the tester (`owe_task`, `open`) under the copy, and does
nothing under `silentPR`: the valid passing report never opens its next step (L15's stall, through the held path).

## Restated at 57f5eba35f98

`PullRequestEventRule` (`Cores/Workflow/PullRequestRules.lean`) states doc.go:667-674 over a step function, with
the whole output of each case, and the copy meets it (`pull_request_event_rule`). `refutes`, in place of
`satisfies_all`, proves that `silentPR` does not meet it: at `synced` the rule moves task `a` on, and `silentPR`
changes nothing (`silent_differs`).

`Cores.Workflow.Proofs` and `Cores.Workflow.C5` do not build at 57f5eba35f98. The import of
`Cores.Acceptance.Workflow.Transport` is dropped: its `AllC5` served only `satisfies_all`. The import of
`Cores.Workflow.Proofs` is commented out: the fixtures `at_` and `implementer` come from
`Workflow.PullRequestRules.Witness`, a copy of `Workflow.Witness`, and `held_pass_never_moves` reads Proofs'
`Valid` and `HeldImplementation`, so its text stays below in a comment until Proofs builds again.
-/

namespace AccCoreWf.PullRequestSilent

-- At 4426a10b6bae: `open Workflow Workflow.Witness`.
open Workflow Workflow.PullRequestRules.Witness

/-- The copy, but a pull request event changes nothing. -/
def silentPR (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventPullRequest then (s, []) else step s e

theorem silent_other {s : State} {e : Event} (h : ¬ e.kind = EventPullRequest) : silentPR s e = step s e := by
  simp only [silentPR, h, ↓reduceIte]

theorem silent_pr {s : State} {e : Event} (h : e.kind = EventPullRequest) : silentPR s e = (s, []) := by
  simp only [silentPR, h, ↓reduceIte]

/-- The implementer's valid pass at `h9`, a head GitHub's pull request does not hold yet. -/
def implHeld : Report := { implementer with gitHubUnread := true, commit := "h9" }

/-- The state the held implementation leaves. -/
def held : State := (step (at_ 2) (NewReport 200 implHeld)).1

/-- Task `a`'s own pull request, synchronized to `h9`. -/
def synced : Event := NewPullRequest 300
  { task := "a", own := true, tells := false, pullRequest := { held.pullRequest with head := "h9" } }

/- Waits on `Cores.Workflow.Proofs` (`Valid`, `HeldImplementation`), which does not build at 57f5eba35f98:

/-- The pass is valid and held (clause 15's case), both steps hold it alike; then at the pull request's event the copy
moves `a` from implementing (2) to testing (3) and owes the tester, and `silentPR` does nothing. -/
theorem held_pass_never_moves :
    Valid (at_ 2) implHeld ∧ HeldImplementation (at_ 2) implHeld ∧
    silentPR (at_ 2) (NewReport 200 implHeld) = step (at_ 2) (NewReport 200 implHeld) ∧
    (held.tasks.map (·.«at»)) = [2] ∧
    (step held synced).2.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    ((step held synced).1.tasks.map (·.«at»)) = [3] ∧
    silentPR held synced = (held, []) := by
  decide +kernel

/--
info: 'AccCoreWf.PullRequestSilent.held_pass_never_moves' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms held_pass_never_moves
-/

/-- At `synced`, task `a`'s own pull request event at the head of the held pass, `silentPR` changes nothing, where the
copy moves `a` on. -/
theorem silent_differs : silentPR held synced = (held, []) ∧ silentPR held synced ≠ step held synced := by
  decide +kernel

/-- `silentPR` does not meet doc.go:667-674 (`PullRequestEventRule`): the copy meets it, the rule fixes the whole
output of a pull request event, and the two differ at `synced`. -/
theorem refutes : ¬ PullRequestEventRule silentPR := fun h =>
  silent_differs.2 (rule_determines h pull_request_event_rule held synced rfl)

/-- info: 'AccCoreWf.PullRequestSilent.silent_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms silent_other
/-- info: 'AccCoreWf.PullRequestSilent.silent_pr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms silent_pr
/-- info: 'AccCoreWf.PullRequestSilent.silent_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms silent_differs
/-- info: 'AccCoreWf.PullRequestSilent.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end AccCoreWf.PullRequestSilent
