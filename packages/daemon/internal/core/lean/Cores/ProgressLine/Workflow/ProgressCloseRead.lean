import Cores.ProgressLine.Workflow.ProgressCloseLacking

namespace ProgressLine
open _root_.Workflow

/-!
# The attestation's readers, read on two states whose tasks differ only where none of them reads (INFRA-6532)

The close of a fact changes, after the settle's last pass reads its state, only the state, wait, place, count of
returns or joins and retro notices of a task (`returnLacking`, `agentAvailable`). The readers of the attestation
(`implementationInputs`, `reads`, `containsAttestationHeads`, `joinInputs`, `joinedCurrent`, `inputsDone`) read of the
other tasks their ids, lines, needs and heads (`SameView`), and their states only through `stepsPassed` and `inputDone`.
This file gives each reader's value on one state from its value on the other, and the readers' own facts the close's
proof uses: when `joinInputs` is ready, and what `taskAttested` false names.
-/

namespace Workflow
namespace Progress
namespace Close

/-! ## Two tasks of one view -/

/-- The fields of a task the readers of the attestation read of it, but its state: with the mark of a task carried from
an ended change whose work did not merge (`endedUnmerged`), which the join (`joinIds`) and the attesters
(`attestedInputs`) read (LEGION 2026-12-19 06:25:46Z and 07:25:55Z). -/
def SameView (x y : Task) : Prop :=
  y.id = x.id ∧ y.line = x.line ∧ y.needs = x.needs ∧ y.passedHead = x.passedHead ∧ y.joinedHead = x.joinedHead ∧
    y.joinedInputs = x.joinedInputs ∧ y.pullState = x.pullState ∧ y.pullHead = x.pullHead ∧
    y.pullMergedIntoIssueBase = x.pullMergedIntoIssueBase ∧ y.passedHeadOnMain = x.passedHeadOnMain ∧
    y.endedUnmerged = x.endedUnmerged

theorem SameView.refl (x : Task) : SameView x x := by sorry

/-- Two lists of tasks of one view at each index. -/
def ViewsAgree (a b : List Task) : Prop := b.length = a.length ∧ ∀ j, SameView (a.getD j default) (b.getD j default)

theorem ViewsAgree.ids {a b : List Task} (h : ViewsAgree a b) : b.map (·.id) = a.map (·.id) := by sorry

theorem ViewsAgree.index {a b : List Task} (h : ViewsAgree a b) (id : String) :
    Workflow.taskIndex b id = Workflow.taskIndex a id := by sorry

/-- The task of an id on each list: found on both or neither, of one view. -/
theorem ViewsAgree.find {a b : List Task} (h : ViewsAgree a b) (id : String) :
    (Workflow.taskOf b id).2 = (Workflow.taskOf a id).2 ∧
      SameView (Workflow.taskOf a id).1 (Workflow.taskOf b id).1 := by sorry

theorem implements_of_view {x y : Task} (h : SameView x y) : implements y = implements x := by sorry

theorem merges_of_view {x y : Task} (h : SameView x y) : merges y = merges x := by sorry

/-! ## The readers that read views alone -/

theorem visitInputs_agree {a b : List Task} (h : ViewsAgree a b) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String),
      visitInputs b fuel id acc = visitInputs a fuel id acc
  := by sorry

theorem needsFuel_agree {a b : List Task} (h : ViewsAgree a b) (t : Task) : needsFuel b t = needsFuel a t := by sorry

theorem implementationInputs_agree {a b : List Task} (h : ViewsAgree a b) (t : Task) :
    implementationInputs b t = implementationInputs a t := by sorry

theorem visitReads_agree {a b : List Task} (h : ViewsAgree a b) («to» : String) :
    ∀ (fuel : Nat) (id : String) (seen : List String),
      visitReads b «to» fuel id seen = visitReads a «to» fuel id seen
  := by sorry

theorem reads_agree {a b : List Task} (h : ViewsAgree a b) («from» «to» : String) :
    reads b «from» «to» = reads a «from» «to» := by sorry

/-- `containsAttestationHeads` reads of the tasks only their views. -/
theorem containsAttestationHeads_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (he : b.evidence = a.evidence)
    (t : Task) : containsAttestationHeads b t = containsAttestationHeads a t := by sorry

/-- A loop's value reads its body only on the list's elements. -/
theorem forIn_congr_mem {α β : Type} (l : List α) (init : β) {f g : α → β → Id (ForInStep β)}
    (h : ∀ a ∈ l, ∀ b, f a b = g a b) : forIn l init f = forIn l init g := by sorry

/-- `joinInputs` reads the task of each id it joins (`joinIds`, a part of the needs and implementation inputs), and the
implementation inputs. -/
theorem joinInputs_congr {a b : List Task} {t : Task} (h1 : implementationInputs a t = implementationInputs b t)
    (h2 : ∀ id ∈ t.needs ++ implementationInputs b t, Workflow.taskOf a id = Workflow.taskOf b id) :
    joinInputs a t = joinInputs b t := by sorry

theorem joinedCurrent_congr {a b : List Task} {t : Task} (h : joinInputs a t = joinInputs b t) :
    joinedCurrent a t = joinedCurrent b t := by sorry

theorem inputsDone_congr {a b : List Task} {t : Task}
    (h : ∀ id ∈ t.needs, Workflow.taskOf a id = Workflow.taskOf b id) : inputsDone a t = inputsDone b t := by sorry

/-- `joinInputs` is ready where every id it joins (`joinIds`: a need or implementation input but one carried from an
ended change whose work did not merge) names a task that passed at a head. Restated 2026-12-19 (kind: copy change by a
decided rule, LEGION 06:25:46Z): it read every need and implementation input before the carried case. -/
theorem joinInputs_ready {tasks : List Task} {t : Task}
    (h : ∀ id ∈ joinIds tasks t, (Workflow.taskOf tasks id).2 = true ∧
      stepsPassed (Workflow.taskOf tasks id).1 = true ∧ (Workflow.taskOf tasks id).1.passedHead ≠ "") :
    (joinInputs tasks t).2 = true := by sorry

/-! ## What `taskAttested` false names -/

/-- The inner loop of `attestedPass`: the ids `l` added to the required ones. -/
def addInputs (l : List String) (init : List String × Bool) : List String × Bool :=
  Id.run (forIn l init fun id (r : List String × Bool) =>
    if (!r.fst.contains id) = true then pure (ForInStep.yield (r.fst ++ [id], true))
    else pure (ForInStep.yield (r.fst, r.snd)))

/-- One step of `attestedPass`'s loop over the attesters. -/
def passBody (s : State) (attester : Task) (r : Option (Option (List String × Bool)) × List String × Bool) :
    Id (ForInStep (Option (Option (List String × Bool)) × List String × Bool)) :=
  if (!attester.line.any fun step => step.attests) = true then
    pure (ForInStep.yield (none, r.snd.fst, r.snd.snd))
  else if (!(attesterInputs s attester).any fun id => r.snd.fst.contains id) = true then
    pure (ForInStep.yield (none, r.snd.fst, r.snd.snd))
  else if (!attesterCovered s attester) = true then
    pure (ForInStep.done (some none, r.snd.fst, r.snd.snd))
  else
    let q := addInputs (attesterInputs s attester) (r.snd.fst, r.snd.snd)
    pure (ForInStep.yield (none, q.fst, q.snd))

theorem attestedPass_eq (s : State) (required : List String) :
    attestedPass s required =
      match (Id.run (forIn s.tasks ((none : Option (Option (List String × Bool))), required, false)
          (passBody s))).fst with
      | some r => r
      | none => some ((Id.run (forIn s.tasks ((none : Option (Option (List String × Bool))), required, false)
          (passBody s))).snd.fst, (Id.run (forIn s.tasks ((none : Option (Option (List String × Bool))), required, false)
          (passBody s))).snd.snd) := by sorry

theorem addInputs_reach (s : State) (a : String) {v : Task} (hv : v ∈ s.tasks)
    (hatt : v.line.any (fun step => step.attests) = true) (hcov : attesterCovered s v = true) {y : String}
    (hy : AttestReach s a y) (hyi : y ∈ attesterInputs s v) :
    ∀ (l : List String), (∀ x ∈ l, x ∈ attesterInputs s v) → ∀ (init : List String × Bool),
      (∀ x ∈ init.1, AttestReach s a x) → ∀ x ∈ (addInputs l init).1, AttestReach s a x := by sorry

/-- One pass of `growAttested` keeps every id it requires reached by the attestation of `a`, and where it answers
`none`, an attester that reads a reached id is not covered. -/
theorem attestedPass_reach (s : State) (a : String) (required : List String)
    (hr : ∀ x ∈ required, AttestReach s a x) :
    (attestedPass s required = none → ∃ u ∈ s.tasks, u.line.any (fun step => step.attests) = true ∧
        ∃ x, AttestReach s a x ∧ x ∈ attesterInputs s u ∧ attesterCovered s u = false) ∧
      ∀ r g, attestedPass s required = some (r, g) → ∀ x ∈ r, AttestReach s a x := by sorry

/-- **What `taskAttested` false names**: an attester that reads an id the attestation of `a` reaches, and does not
cover its inputs. -/
theorem uncovered_of_taskAttested {s : State} {a : String} (h : taskAttested s a = false) :
    ∃ u ∈ s.tasks, u.line.any (fun step => step.attests) = true ∧
      ∃ x, AttestReach s a x ∧ x ∈ attesterInputs s u ∧ attesterCovered s u = false := by sorry

end Close
end Progress
end Workflow


end ProgressLine
