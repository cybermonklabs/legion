import Lean
import Cores.Workflow.CrossNeeds

namespace Workflow.CrossNeeds

private def buildA : TaskRef := ⟨"PARENT", "plan#build@1"⟩
private def buildB : TaskRef := ⟨"CHILD", "plan#build@1"⟩
private def selection : Selection := ⟨"plan", 13, 2⟩
private def needB : SelectedRef := ⟨buildB, selection⟩
private def source : TaskFacts :=
  { selected := needB, availability := .active, repository := "owner/lib",
    workRevision := "b-new", finalAttempt := 9, lastPass := some ⟨"b-new", 9⟩,
    ownMerge := true }
private def consumer : Task :=
  { selected := ⟨buildA, selection⟩, repository := "owner/lib", needs := [needB],
    attests := [buildB] }
private def snapshot (row : TaskFacts) : State := [row]

private def proofB : InputProof := ⟨needB, "owner/lib", .lastPass ⟨"b-new", 9⟩⟩

/-- An implementation head, a last pass from an older attempt, and a pass from a different revision
cannot start a dependent. A new attempt at the same revision still needs its own last pass. -/
theorem stale_pass_control :
    needsDone (snapshot { source with lastPass := some ⟨"b-new", 8⟩ }) consumer = none ∧
    needsDone (snapshot { source with lastPass := some ⟨"b-old", 9⟩ }) consumer = none ∧
    needsDone (snapshot { source with lastPass := none }) consumer = none ∧
    needsDone (snapshot source) consumer = some [proofB] := by decide

/-- The planted loader substitutes the current attempt for the recorded attempt. -/
theorem stale_attempt_plant :
    needsDone (snapshot { source with lastPass := some ⟨"b-new", 9⟩ }) consumer ≠
    needsDone (snapshot { source with lastPass := some ⟨"b-new", 8⟩ }) consumer := by decide

private def wrongIssue : TaskFacts := { source with selected := ⟨buildA, selection⟩ }

theorem wrong_issue_control :
    needsDone [wrongIssue] consumer = none ∧ needsDone [wrongIssue, source] consumer = some [proofB] :=
  by decide

/-- The plant resolves the same slug in the wrong issue. -/
theorem slug_lookup_plant :
    needsDone [wrongIssue] { consumer with needs := [wrongIssue.selected], attests := [buildA] } ≠
    needsDone [wrongIssue] consumer := by decide

private def ordinary : Task := { consumer with attests := [] }
private def foreignConsumer : Task := { ordinary with repository := "owner/app" }
private def merged : TaskFacts :=
  { source with mainMerge := some ⟨"b-new", "main-merge"⟩ }

theorem attester_control :
    needsDone [source] consumer = some [proofB] ∧ needsDone [source] ordinary = none ∧
    needsDone [merged] ordinary = some [⟨needB, "owner/lib", .ownMain ⟨"b-new", "main-merge"⟩⟩] ∧
    needsDone [{ merged with workRevision := "b-later" }] ordinary = none := by decide

/-- The plant applies the own-merge branch to the attester as well. -/
theorem attester_exception_plant : needsDone [source] ordinary ≠ needsDone [source] consumer := by decide

theorem foreign_repo_control :
    needsDone [{ source with ownMerge := false }] foreignConsumer = some [proofB] ∧
    sameRepositoryInputs foreignConsumer.repository [proofB] = [] ∧
    otherRepositoryInputs foreignConsumer.repository [proofB] = [proofB] ∧
    sameRepositoryInputs "owner/lib" [proofB] = [proofB] := by decide

/-- The plant drops the repository qualifier before the same-repository join. -/
theorem unqualified_join_plant : [proofB] ≠ sameRepositoryInputs foreignConsumer.repository [proofB] := by decide

private def gate : LocalGates := ⟨true, true⟩

theorem fence_control :
    firstStart [source] consumer gate (enqueue [source] consumer gate |>.getD default) ∧
    ¬ firstStart [{ source with lastPass := some ⟨"b-new", 8⟩ }] consumer gate
      (enqueue [source] consumer gate |>.getD default) ∧
    ¬ firstStart [source] consumer { gate with firstStartOpen := false }
      (enqueue [source] consumer gate |>.getD default) := by decide

private def planA : PlanTask :=
  { selected := ordinary.selected, repository := ordinary.repository, needs := ordinary.needs,
    groups := [[⟨"build", []⟩]], explicitMerge := true }
private def checkC : TaskRef := ⟨"SIBLING", "check"⟩
private def planB : PlanTask :=
  { selected := needB, repository := "owner/lib", groups := [[⟨"build", []⟩]],
    explicitMerge := true }
private def planC : PlanTask :=
  { selected := ⟨checkC, selection⟩, repository := "owner/lib",
    needs := [planA.selected, needB], groups := [[⟨"check", [buildB]⟩]] }

/-- C needs A and B and attests B. C can use B's pass but cannot report until A starts;
A cannot start until B merges, which in turn waits for C's report. -/
theorem implicit_cycle_control :
    (validate [planA, planB, planC]).isCycle ∧ validate [planA, planB] = .accepted := by decide

/-- Plant the omission in the graph, leaving the selected plans and C's attestation intact. -/
private def withoutAttesterWaits (graph : WaitGraph.Graph Event) : WaitGraph.Graph Event :=
  graph.filter fun
    | (.finish _, .report _) => false
    | _ => true

theorem implicit_cycle_plant :
    (match WaitGraph.validate (withoutAttesterWaits (waitGraph [planA, planB, planC])) with
      | .acyclic _ => true
      | .cycle _ => false) = true := by decide

private def defaultB : PlanTask := { planB with explicitMerge := false }

theorem qualified_inbound_control :
    mergesByItself [defaultB] defaultB = true ∧
    mergesByItself [planA, defaultB] defaultB = false ∧
    mergesByItself [planA, planB] planB = true := by decide

/-- The plant counts only inbound references from the source's issue. -/
theorem local_only_inbound_plant :
    mergesByItself [defaultB] defaultB ≠ mergesByItself [planA, defaultB] defaultB := by decide

/-- Removing the selected child while a parent still needs it cannot change graph or starts. -/
theorem removal_control :
    validate [planA] = .invalid (.need buildA needB) ∧
    activate { selected := [planA, defaultB], starts := [buildA] } [planA] =
      { selected := [planA, defaultB], starts := [buildA] } := by decide

theorem inaccessible_source_control :
    needsDone [{ source with availability := .inactive }] consumer = none ∧
    needsDone [{ source with availability := .inaccessible }] consumer = none ∧
    needsDone [{ source with availability := .otherDaemon }] consumer = none ∧
    needsDone [{ source with selected := { needB with selection := { selection with version := 1 } } }]
      consumer = none ∧
    validate [planA, { defaultB with availability := .otherDaemon }] = .invalid (.need buildA needB) := by
  decide

theorem missing_fence_plant :
    let ticket := (enqueue [source] consumer gate).getD default
    let stale := { source with lastPass := some ⟨"b-new", 8⟩ }
    gate.firstStartOpen ≠ firstStart [stale] consumer gate ticket := by decide

theorem unchecked_removal_plant :
    let stored : StoredComposition := { selected := [planA, defaultB], starts := [buildA] }
    { stored with selected := [planA] } ≠ activate stored [planA] := by decide

/-- An edit changes selection but not occurrence; replacing a deleted block does both. -/
theorem block_occurrence_control :
    let edited := { needB with selection := { selection with version := 3 } }
    let replacement := { buildB with originalBlock := "plan#build@4" }
    let recreated := { task := replacement, selection := { selection with version := 4 } : SelectedRef }
    needsDone [{ source with selected := edited }] { consumer with needs := [edited] } =
      some [{ proofB with selected := edited }] ∧
    needsDone [{ source with selected := recreated }] { consumer with needs := [edited] } = none := by
  decide

private def ownerPart : PlanTask :=
  { selected := ⟨⟨"CHILD", "plan#owner@1"⟩, selection⟩, repository := "owner/lib",
    needs := [planA.selected], parts := some [buildB] }

/-- B cannot start before its sub-owner, which needs A; A needs B. No explicit needs cycle. -/
theorem implicit_part_cycle :
    (validate [planA, { planB with explicitMerge := false }, ownerPart]).isCycle := by decide

theorem omitted_part_start_plant :
    let graph := waitGraph [planA, { planB with explicitMerge := false }, ownerPart]
    let planted := graph.filter fun edge => decide (edge ≠ (.start buildB, .start ownerPart.selected.task))
    (match WaitGraph.validate planted with
      | .acyclic _ => true
      | .cycle _ => false) = true := by decide

open Lean in
run_cmd do
  let allowed := #[``propext, ``Classical.choice, ``Quot.sound]
  for theoremName in #[``needsDone_exact, ``dependency_readiness_exact, ``ready_noninterference,
      ``enqueue_exact, ``first_start_requires_every_need, ``proving_identity, ``repository_partition,
      ``foreign_proof_not_local, ``default_merge_exact, ``accepted_acyclic, ``refused_cycle_real,
      ``refused_activation_unchanged, ``stale_pass_control, ``stale_attempt_plant,
      ``wrong_issue_control, ``slug_lookup_plant, ``attester_control, ``attester_exception_plant,
      ``foreign_repo_control, ``unqualified_join_plant, ``fence_control, ``missing_fence_plant,
      ``implicit_cycle_control, ``implicit_cycle_plant, ``qualified_inbound_control,
      ``local_only_inbound_plant, ``removal_control, ``unchecked_removal_plant,
      ``inaccessible_source_control, ``block_occurrence_control, ``implicit_part_cycle,
      ``omitted_part_start_plant] do
    for ax in ← collectAxioms theoremName do
      unless allowed.contains ax do
        throwError "{theoremName} depends on unapproved axiom {ax}"

end Workflow.CrossNeeds
