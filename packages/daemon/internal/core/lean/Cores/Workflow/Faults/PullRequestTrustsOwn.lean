import Cores.Workflow.PullRequestOwn

/-!
# Planted fault: the core trusts the engine's Own

Today's core (`held.go:16-78` at daemon-cutover `878283a50af5`) acts on a pull request event wherever the engine's flag
`p.Own` says the pull request is the task's own (`if !p.Own { return s, nil }`), and compares nothing itself.
`trustedPullRequestEvent` is that function on an event the engine flagged own: the copy's `pullRequestEvent` (its
`gatePull`, its tell of the merger off implementing, its guard on work on main, its end of the hold at a pull request
that can change no more) without the derived gate. `trusting` is the copy at every other event, so it differs from the
copy only where it means to.

`control`: at `foreignNumber`, another pull request of the repository (`acme/widgets#8`) at the held completion's head,
flagged own, the copy changes nothing (S3b's technical suffix finds no technical read there, so it adds nothing) and
`trusting` moves task `a` on to testing; at the task's own pull request at the same head, `trusting` is the copy.
`refutes`: `trusting` does not meet `OwnOnly`, which the copy meets (`PullRequestOwn.own_only`); `refutes_rule`: nor
`PullRequestEventRule`.
-/

namespace Workflow.Faults.PullRequestTrustsOwn

open PullRequestRules PullRequestOwn

/-- Today's `pullRequestEvent` on an event the engine flagged own: the copy's, with no gate of its own. -/
def trustedPullRequestEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := gatePull s.pullRequest p }
  let (ti, found) := taskIndex s.tasks p.task
  if !found then
    return (st.s, [])
  if standing (s.tasks.getD ti default) != Implementing then
    st := tellMerger st ti
    return (st.s, st.effects)
  let t := s.tasks.getD ti default
  if stepsPassed t then
    return (st.s, [])
  let row := rowAt s.rows t.id (rolePlace t Implementer) Implementer
  if row.commit == "" && row.record == "" then
    return (st.s, [])
  let pr := p.pullRequest
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !s.lingers then
      if onMain t || mergedToMain pr then
        let (word, _) := handoffOf Implementing
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1
        st := applyOnMain st «at» ti { word, version := row.version, role := row.role, session := row.session,
                                       head := row.commit, verdict := row.verdict, summary := row.summary,
                                       body := row.report } ended worked (mainHead t pr)
      else
        st := endHold st ti (settledPullRequestWords t.id row.commit pr)
          (endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1).2
  else if row.commit == pr.head then
    if !s.lingers && appliesImplementation pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id row.place Implementer
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                           verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

/-- `Workflow.step`, but a pull request event is taken as the engine flagged it: own. -/
def trusting (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventPullRequest then trustedPullRequestEvent s e.«at» e.pullRequest else step s e

/-- At every event that is not a pull request event, `trusting` is the copy. -/
theorem trusting_other (s : State) (e : Event) (hk : ¬ e.kind = EventPullRequest) : trusting s e = step s e := by
  simp [trusting, hk]

/-- At `foreignNumber`, not task `a`'s own, the copy changes nothing, which is the technical suffix of no output there
(`technicalAfter`); `trusting` moves `a` from implementing (2) to testing (3), owes the tester and ends the implementer's
run. At the task's own pull request at the same head, `trusting` is the copy. -/
theorem control :
    ¬ Own ownHeld foreignNumber.pullRequest ∧ step ownHeld foreignNumber = (ownHeld, []) ∧
    (trusting ownHeld foreignNumber).1.tasks.map (·.«at») = [3] ∧
    (trusting ownHeld foreignNumber).2.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    trusting ownHeld foreignNumber ≠ step ownHeld foreignNumber ∧
    trusting ownHeld (pullOf (ownAt "h9") true) = step ownHeld (pullOf (ownAt "h9") true) ∧
    technicalAfter ownHeld foreignNumber (ownHeld, []) = (ownHeld, []) := by
  decide +kernel

/-- `trusting` does not meet `OwnOnly`: `foreignNumber`, an implementing gate's own event (no `cause`, S1's domain),
is not task `a`'s own, and `trusting` changes the state. -/
theorem refutes : ¬ OwnOnly trusting := fun h =>
  control.2.2.2.2.1 (((h ownHeld foreignNumber rfl control.1).1 rfl).trans
    (control.2.2.2.2.2.2.trans control.2.1.symm))

/-- `trusting` does not meet `PullRequestEventRule`: the copy meets it, the rule fixes the whole output, and the two
differ at `foreignNumber`. -/
theorem refutes_rule : ¬ PullRequestEventRule trusting := fun h =>
  control.2.2.2.2.1 (rule_determines h pull_request_event_rule ownHeld foreignNumber rfl rfl)

/-- info: 'Workflow.Faults.PullRequestTrustsOwn.trusting_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms trusting_other
/-- info: 'Workflow.Faults.PullRequestTrustsOwn.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.PullRequestTrustsOwn.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.PullRequestTrustsOwn.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule

end Workflow.Faults.PullRequestTrustsOwn
