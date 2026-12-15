import Cores.Workflow.C5

namespace Workflow.Faults.MootUnentered

open C5Witness

def auditTask : Task :=
  { (default : Task) with
    id := "a"
    «at» := 1
    line := [{ (default : LineStep) with phase := Merging, role := Merger, claim := "m" }] }

def auditOwed : Owed := owedAt 1 Merger "m" "a"

def auditState : State :=
  { auditing with
    tasks := auditing.tasks ++ [auditTask]
    owed := [auditOwed]
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, mergedIntoIssueBase := true } }

def auditEvent : Event := NewReport 200 auditorFail

def fabricated (s : State) (o : Owed) (id : Core.EffectID) : Effect :=
  { (default : Effect) with
    id
    kind := EffectMoot
    moot := { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
              episode := o.effect, by_ := Core.EntrySuperseded } }

def step (s : State) (e : Event) : State × List Effect :=
  let (s', effects) := Workflow.step s e
  match s.owed.find? (fun o => o.task != e.report.task) with
  | none => (s', effects)
  | some o => (s', effects ++ [fabricated s o (s'.lastEffect + 1)])

def auditMoot : Effect := fabricated auditState auditOwed ((Workflow.step auditState auditEvent).1.lastEffect + 1)

def auditStateTake : State :=
  { auditState with pullRequest.mergedIntoIssueBase := false }

def fabricatedTake (o : Owed) (id : Core.EffectID) : Effect :=
  { (default : Effect) with
    id
    kind := EffectTakeMerge
    step := { (default : StepRecord) with task := o.task, place := o.place, role := o.role } }

def stepWithTake (s : State) (e : Event) : State × List Effect :=
  let (s', effects) := Workflow.step s e
  match s.owed.find? (fun o => o.task != e.report.task) with
  | none => (s', effects)
  | some o =>
    (s', effects ++ [fabricated s o (s'.lastEffect + 1), fabricatedTake o (s'.lastEffect + 2)])

def auditMootTake : Effect :=
  fabricated auditStateTake auditOwed ((Workflow.step auditStateTake auditEvent).1.lastEffect + 1)

def auditTake : Effect :=
  fabricatedTake auditOwed ((Workflow.step auditStateTake auditEvent).1.lastEffect + 2)

theorem valid_input :
    Taken auditState auditEvent.report ∧ (auditState.tasks.map (·.id)).Nodup ∧
    auditEvent.report.task = "b" ∧ auditOwed.task = "a" := by
  decide

theorem take_valid_input :
    Taken auditStateTake auditEvent.report ∧ (auditStateTake.tasks.map (·.id)).Nodup ∧
    auditEvent.report.task = "b" ∧ auditOwed.task = "a" := by
  decide

theorem unrelated_to_direct_report :
    ¬ C5Frames.DirectReportPlaceCandidate auditState auditEvent.report auditOwed.task auditOwed.place := by
  intro h
  have hne : auditOwed.task ≠ (Case.task auditState auditEvent.report).id := by decide
  exact hne h.1

theorem take_unrelated_to_direct_report :
    ¬ C5Frames.DirectReportPlaceCandidate auditStateTake auditEvent.report auditOwed.task auditOwed.place := by
  intro h
  have hne : auditOwed.task ≠ (Case.task auditStateTake auditEvent.report).id := by decide
  exact hne h.1

theorem no_failed_without_attests (s : State) (r : Report) (task : String) (place : Int64)
    (ha : s.attests = false) : ¬ C5Frames.ExistingFailedAttestedPlaceCandidate s r task place := by
  intro h
  have hempty :
      failedInputs { s with evidence := C5Frames.reportEvidence s r } (Case.task s r) (Case.task s r).«at»
        (entryRun s.runs (Case.task s r).id (Case.task s r).«at»
          (stepAt (Case.task s r) (Case.task s r).«at»).1.role).1.entry = [] := by
    simp [failedInputs, attestedInputs, ha]
  have hmem := h.1
  rw [hempty] at hmem
  exact List.not_mem_nil hmem

theorem unrelated_to_attested_return :
    ¬ C5Frames.ExistingFailedAttestedPlaceCandidate auditState auditEvent.report auditOwed.task auditOwed.place := by
  exact no_failed_without_attests _ _ _ _ (by decide)

theorem unrelated_to_rejected_attestation :
    ¬ C5Frames.RejectedAttestationPlaceCandidate auditState auditEvent.report auditOwed.task auditOwed.place := by
  intro h
  have hf : auditState.attests = false := by decide
  have ht : auditState.attests = true := h.1
  rw [hf] at ht
  contradiction

theorem unrelated_to_waiting_settle :
    ¬ C5Frames.WaitingAttestationPlaceCandidate auditState auditOwed.task auditOwed.place := by
  intro h
  have hf : auditState.attests = false := by decide
  have ht : auditState.attests = true := h.1
  rw [hf] at ht
  contradiction

theorem take_unrelated_to_attested_return :
    ¬ C5Frames.ExistingFailedAttestedPlaceCandidate auditStateTake auditEvent.report auditOwed.task auditOwed.place := by
  exact no_failed_without_attests _ _ _ _ (by decide)

theorem take_unrelated_to_rejected_attestation :
    ¬ C5Frames.RejectedAttestationPlaceCandidate auditStateTake auditEvent.report auditOwed.task auditOwed.place := by
  intro h
  have hf : auditStateTake.attests = false := by decide
  have ht : auditStateTake.attests = true := h.1
  rw [hf] at ht
  contradiction

theorem take_unrelated_to_waiting_settle :
    ¬ C5Frames.WaitingAttestationPlaceCandidate auditStateTake auditOwed.task auditOwed.place := by
  intro h
  have hf : auditStateTake.attests = false := by decide
  have ht : auditStateTake.attests = true := h.1
  rw [hf] at ht
  contradiction

theorem unchanged_take_emits_no_moot :
    (Workflow.step auditStateTake auditEvent).2.all (fun f => f.kind != EffectMoot) = true := by
  decide

theorem take_mutant_appends :
    (stepWithTake auditStateTake auditEvent).2 =
      (Workflow.step auditStateTake auditEvent).2 ++ [auditMootTake, auditTake] := by
  decide

theorem old_accepts_take :
    MootOK auditStateTake auditEvent (stepWithTake auditStateTake auditEvent).2 auditMootTake := by
  refine Or.inl ⟨auditOwed, Or.inl (by decide), rfl, Or.inr ⟨rfl, Or.inr (Or.inl ?_)⟩⟩
  exact ⟨auditTake, by decide, by decide, by decide, by decide, by decide⟩

theorem unchanged_emits_no_moot :
    (Workflow.step auditState auditEvent).2.all (fun f => f.kind != EffectMoot) = true := by
  decide

theorem mutant_appends :
    (step auditState auditEvent).2 = (Workflow.step auditState auditEvent).2 ++ [auditMoot] := by
  decide

theorem old_accepts_fabricated :
    MootOK auditState auditEvent (step auditState auditEvent).2 auditMoot := by
  refine Or.inl ⟨auditOwed, Or.inl (by decide), rfl, Or.inr ⟨rfl, Or.inr (Or.inr ?_)⟩⟩
  exact ⟨by decide, by decide, auditTask, by decide, by decide, by decide, by decide⟩

def settleSource : Task :=
  { (default : Task) with
    id := "a"
    «at» := 1
    state := TaskRunning
    joinedHead := "h2"
    joinedInputs := [{ key := "head:a", head := "h2" }]
    line := [{ (default : LineStep) with phase := Planning, role := Planner, claim := "p" }] }

def settleWaiting : Task :=
  { (default : Task) with
    id := "b"
    «at» := 1
    state := TaskRunning
    wait := WaitAttestation
    passedHead := "h2"
    joinedHead := "h2"
    joinedInputs := [{ key := "head:b", head := "h2" }]
    line := [{ (default : LineStep) with phase := StepPhase, role := "auditor", claim := "x" },
             { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }] }

def settleState : State :=
  { (default : State) with
    issue := "L-7"
    generation := 3
    attests := true
    tasks := [settleSource, settleWaiting]
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, mergedIntoIssueBase := true }
    runs := [{ (default : Run) with task := "a", place := 1, role := Planner, claim := "p", entry := 1, given := true }]
    owed := [{ effect := 9, claim := "m", task := "b", place := 2, role := Merger, entry := 1 }]
    lastEffect := 9 }

def settleReport : Report :=
  { (default : Report) with
    key := "p-1", claim := "p", role := Planner, task := "a", generation := 3, serving := 3, entry := 1,
    commit := "h2", body := "{}", write := WriteWritten, record := "rec", version := 1, session := "s" }

theorem settlement_entry_coverage :
    Taken settleState settleReport ∧ C5Frames.DistinctTasks settleState ∧
    (Workflow.step settleState (NewReport 200 settleReport)).2.any
      (fun f => f.kind == EffectMoot && f.moot.subject == "L-7/b/2/merger/1" &&
        f.moot.by_ == Core.EntrySuperseded) = true := by
  refine ⟨by decide, ?_, by decide⟩
  unfold C5Frames.DistinctTasks
  decide

theorem settlement_waiting_candidate :
    C5Frames.WaitingAttestationPlaceCandidate settleState "b" 2 := by
  refine ⟨by decide, by decide, settleWaiting, by decide, by decide, by decide, by decide, by decide⟩

end Workflow.Faults.MootUnentered
