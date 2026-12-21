import Cores.Workflow.Proofs

/-!
# Rule 14a's words for a custom review role

The merge forward's refusal (rule 14a, `mergedForwardRefusal`) gives the review text, "end this turn with no review:
the daemon starts your process again at head ...", where the reporting role is `Reviewer` or the step the task stands
at is of the type review; any other role gets the generic text (LEGION's decision of 2026-12-16 08:25Z). The Go
comparison checks the refusal's words (`leancopy/codec.go`, `Refusal.Words`).

- `custom_review_role_gets_review_text`: the auditor, a role that is not `Reviewer`, reports at a step of the type
  review with no head after a merge forward landed; the report is fenced and refused with the review text.
- `custom_role_gets_generic_text`, the control: the same report at a step of the type testing gets the generic text.
-/

namespace Workflow.Witnesses.MergedForwardReview

open Workflow Workflow.Witness

/-- Task `b` at its auditor's step of the given type, before its implementation; its pull request open at `h2`, where
a merge of `main` forward landed at `h3`. -/
def fenced (type : String) : State :=
  { at_ 1 with
    pullRequest := { (at_ 1).pullRequest with
      number := 12, mergeForward := { (default : MergeForward) with head := "h2", base := "main", landed := "h3" } },
    tasks := [{ (default : Task) with
      id := "b", «at» := 1, state := TaskRunning,
      line := [{ (stepOf StepPhase "auditor" "x") with type }, stepOf Implementing Implementer "i" true] }],
    runs := [{ (run 1 "auditor" "x" 1) with task := "b" }] }

/-- The auditor's pass, naming no head. -/
def auditorReport : Report := { auditor VerdictPass with commit := "" }

def reviewText : String :=
  "the auditor's completion of phase step of L-7 names no head, so it says nothing about which head its work " ++
  "judged, and a merge of main forward landed at head h3. Pull request #12 stands at head h2. Your verdict must " ++
  "name the recorded launch head in `LEGION_REVIEW_HEAD`. If that is not head h2, save staged and unstaged tracked " ++
  "edits (`git diff --binary HEAD`), untracked files and evidence under `$TMPDIR` before a merge or relaunch. " ++
  "Before the shared write, tell the implementer which paths you changed and where you saved them through its " ++
  "role topic. If pod or disk replacement would delete `$TMPDIR`, attach the saved diff, files and evidence to " ++
  "Dispatch. Then end this turn with no review: the daemon starts your process again at head h2. A kept session " ++
  "does not preserve uncommitted files. At recorded head h2, use ordinary tools to check the full pull request " ++
  "with `git diff \"$LEGION_REVIEW_BASE...$LEGION_REVIEW_HEAD\"` and the merge with " ++
  "`git show --remerge-diff h3`. Name the recorded base, head and range, and distinguish recorded reads from " ++
  "edited builds, tests and debugging. Record the source commit and local edits for each run, then complete " ++
  "again at that head. This completion changed nothing"

def genericText : String :=
  "the auditor's completion of phase step of L-7 names no head, so it says nothing about which head its work " ++
  "judged, and a merge of main forward landed at head h3. Pull request #12 stands at head h2 now. Read what the " ++
  "merge changed with `git show --remerge-diff h3`, do the phase's work at head h2, then complete again at that " ++
  "head; this completion changed nothing"

/-- A custom role at a step of the type review gets the review text. -/
theorem custom_review_role_gets_review_text :
    Fenced (fenced TypeReview) auditorReport ∧ auditorReport.role ≠ Reviewer ∧
    (stepAt ((fenced TypeReview).tasks.getD 0 default) 1).1.type = TypeReview ∧
    (step (fenced TypeReview) (NewReport 200 auditorReport)).2.map (fun f => (f.kind, f.refuse.code, f.refuse.words)) =
      [(EffectRefuse, "HANDOFF_HEAD_MERGED_FORWARD", reviewText)] := by
  decide +kernel

/-- The control: the same role at a step of the type testing gets the generic text. -/
theorem custom_role_gets_generic_text :
    Fenced (fenced TypeTesting) auditorReport ∧
    (stepAt ((fenced TypeTesting).tasks.getD 0 default) 1).1.type ≠ TypeReview ∧
    (step (fenced TypeTesting) (NewReport 200 auditorReport)).2.map (fun f => (f.kind, f.refuse.code, f.refuse.words)) =
      [(EffectRefuse, "HANDOFF_HEAD_MERGED_FORWARD", genericText)] ∧
    genericText ≠ reviewText := by
  decide +kernel

/--
info: 'Workflow.Witnesses.MergedForwardReview.custom_review_role_gets_review_text' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms custom_review_role_gets_review_text
/--
info: 'Workflow.Witnesses.MergedForwardReview.custom_role_gets_generic_text' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms custom_role_gets_generic_text

end Workflow.Witnesses.MergedForwardReview
