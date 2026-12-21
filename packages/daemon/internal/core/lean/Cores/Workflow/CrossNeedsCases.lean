import Cores.Workflow.CrossNeeds

namespace Workflow.CrossNeeds

private def buildA : TaskRef := ⟨"PARENT", "build"⟩
private def buildB : TaskRef := ⟨"CHILD", "build"⟩
private def selection : Selection := ⟨"plan", 13, 2⟩
private def needB : SelectedRef := ⟨buildB, selection⟩
private def source : TaskFacts :=
  { selected := needB, availability := .active, repository := "owner/lib",
    workRevision := "b-new", finalAttempt := 9, lastPass := some ⟨"b-new", 9⟩,
    ownMerge := true }
private def consumer : Task :=
  { selected := ⟨buildA, selection⟩, repository := "owner/app", needs := [needB],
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
private def merged : TaskFacts :=
  { source with mainMerge := some ⟨"b-new", "main-merge"⟩ }

theorem attester_control :
    needsDone [source] consumer = some [proofB] ∧ needsDone [source] ordinary = none ∧
    needsDone [merged] ordinary = some [⟨needB, "owner/lib", .ownMain ⟨"b-new", "main-merge"⟩⟩] ∧
    needsDone [{ merged with workRevision := "b-later" }] ordinary = none := by decide

/-- The plant applies the own-merge branch to the attester as well. -/
theorem attester_exception_plant : needsDone [source] ordinary ≠ needsDone [source] consumer := by decide

theorem foreign_repo_control :
    sameRepositoryInputs consumer.repository [proofB] = [] ∧
    otherRepositoryInputs consumer.repository [proofB] = [proofB] ∧
    sameRepositoryInputs "owner/lib" [proofB] = [proofB] := by decide

/-- The plant drops the repository qualifier before the same-repository join. -/
theorem unqualified_join_plant : [proofB] ≠ sameRepositoryInputs consumer.repository [proofB] := by decide

private def gate : LocalGates := ⟨true, true⟩

theorem fence_control :
    firstStart [source] consumer gate (enqueue [source] consumer gate |>.getD default) ∧
    ¬ firstStart [{ source with lastPass := some ⟨"b-new", 8⟩ }] consumer gate
      (enqueue [source] consumer gate |>.getD default) ∧
    ¬ firstStart [source] consumer { gate with firstStartOpen := false }
      (enqueue [source] consumer gate |>.getD default) := by decide

private def planA : PlanTask :=
  { task := { ordinary with repository := "owner/lib" }, groups := [["build"]], explicitMerge := true }
private def planB : PlanTask :=
  { task := { selected := needB, repository := "owner/lib" }, groups := [["build"]],
    explicitMerge := true, attesterReports := [⟨buildA, "build"⟩] }

/-- Each need list itself is acyclic. The qualified cycle runs through an implicit merge and
attester-report wait. Removing that wait admits the same pair of tasks. -/
theorem implicit_cycle_control :
    (validate [planA, planB]).isCycle ∧
    validate [planA, { planB with attesterReports := [] }] = .accepted := by decide

/-- The plant omits the attester-report wait. -/
theorem implicit_cycle_plant :
    validate [planA, { planB with attesterReports := [] }] ≠ validate [planA, planB] := by decide

private def defaultB : PlanTask := { planB with explicitMerge := false, attesterReports := [] }

theorem qualified_inbound_control :
    mergesByItself [defaultB] defaultB = true ∧
    mergesByItself [planA, defaultB] defaultB = false ∧
    mergesByItself [planA, planB] planB = true := by decide

/-- The plant counts only inbound references from the source's issue. -/
theorem local_only_inbound_plant :
    mergesByItself [defaultB] defaultB ≠ mergesByItself [planA, defaultB] defaultB := by decide

/-- Removing the selected child while a parent still needs it cannot change graph or starts. -/
theorem removal_control :
    validate [planA] = .invalidReference buildA buildB ∧
    activate { selected := [planA, defaultB], starts := [buildA] } [planA] =
      { selected := [planA, defaultB], starts := [buildA] } := by decide

theorem inaccessible_source_control :
    needsDone [{ source with availability := .inactive }] consumer = none ∧
    needsDone [{ source with availability := .inaccessible }] consumer = none ∧
    needsDone [{ source with availability := .otherDaemon }] consumer = none ∧
    needsDone [{ source with selected := { needB with selection := { selection with version := 1 } } }]
      consumer = none ∧
    validate [planA, { planB with availability := .otherDaemon }] = .invalidReference buildA buildB := by
  decide

#print axioms dependency_readiness_exact
#print axioms ready_noninterference
#print axioms first_start_requires_every_need
#print axioms proving_identity
#print axioms repository_partition
#print axioms default_merge_exact
#print axioms accepted_acyclic
#print axioms refused_cycle_real
#print axioms refused_activation_unchanged
#print axioms implicit_cycle_plant

end Workflow.CrossNeeds
