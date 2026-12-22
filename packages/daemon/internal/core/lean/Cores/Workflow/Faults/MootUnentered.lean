import Cores.Workflow.C5

namespace Workflow.Faults.MootUnentered

open C5Witness

/-- Task `a`, at its merge, its own pull request merged into another issue's branch (the move into its merge reads
the task's own pull request, LEGION's decision of 2026-12-18 01:51Z). -/
def auditTask : Task :=
  { (default : Task) with
    id := "a"
    «at» := 1
    line := [{ (default : LineStep) with phase := Merging, role := Merger, claim := "m" }]
    pullState := PullRequestMerged
    pullMergedIntoIssueBase := true }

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
  { auditState with
    tasks := auditing.tasks ++ [{ auditTask with pullMergedIntoIssueBase := false }]
    pullRequest.mergedIntoIssueBase := false }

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
  decide +kernel

theorem take_mutant_appends :
    (stepWithTake auditStateTake auditEvent).2 =
      (Workflow.step auditStateTake auditEvent).2 ++ [auditMootTake, auditTake] := by
  decide +kernel

/-- The take-merge cause the statement accepted alone before it asked the event to enter the task: a take-merge of
`a`'s merging step, of that step's role. -/
theorem old_accepts_take : MergeTakeCause auditStateTake (stepWithTake auditStateTake auditEvent).2 auditOwed := by
  refine ⟨⟨auditTake, ?_, ?_, ?_, ?_, ?_⟩, { auditTask with pullMergedIntoIssueBase := false }, ?_, ?_, ?_, ?_⟩ <;>
    decide +kernel

theorem unchanged_emits_no_moot :
    (Workflow.step auditState auditEvent).2.all (fun f => f.kind != EffectMoot) = true := by
  decide +kernel

theorem mutant_appends :
    (step auditState auditEvent).2 = (Workflow.step auditState auditEvent).2 ++ [auditMoot] := by
  decide +kernel

/-- The merged-into-base cause the statement accepted alone before it asked the event to enter the task. -/
theorem old_accepts_fabricated : MergeBaseCause auditState auditEvent auditOwed :=
  ⟨auditTask, by decide, by decide, by decide, by decide, by decide, by decide⟩

/-- The auditor's report enters only its own task `b`, and the tasks its settle signs off: not task `a` at its merge
place, where `a` is at no place after an acceptance (INFRA-6532 S4: a report's settle runs the sign-off pass). -/
theorem not_entered (s : State) (ha : s.attests = false) (hb : (Case.task s auditEvent.report).id ≠ "a")
    (place : Int64 := 1) (hso : ¬ C5Frames.SignOffEntry s "a" place) :
    ¬ C5Frames.EnteredByEvent s auditEvent "a" place := by
  rintro (⟨-, -, ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | h⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ |
    ⟨hk, -⟩)
  · exact hb h.symm
  · rw [ha] at h; contradiction
  · rw [ha] at h; contradiction
  · exact hso h
  · exact absurd hk (by decide)
  · rcases hk with hk | ⟨hk, -⟩ <;> exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)

/-- A step moot of `auditOwed`'s entry that the mutant appends is no `MootOK`: the event enters no task `a`. -/
theorem fabricated_not_ok (st : State) (effs : List Effect) (f : Effect) (hs : st.owed = [auditOwed])
    (ha : st.attests = false) (hb : (Case.task st auditEvent.report).id ≠ "a")
    (hep : f.moot.episode = auditOwed.effect) (hby : f.moot.by_ = Core.EntrySuperseded)
    (hkind : f.moot.kind = ObligationStep) (hd : C5Frames.DistinctTasks st)
    (hj : ∀ t ∈ st.tasks, ∀ step ∈ t.line, step.together = false)
    (hown : ∀ g ∈ effs, (g.kind = EffectOweTask ∨ g.kind = EffectOweEntry) → g.id ≠ auditOwed.effect)
    (hnone : ∀ g ∈ effs, ¬ (((g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = "a" ∧
      g.owe.place = 1 ∧ g.owe.role = Merger) ∨ g.kind = EffectJoin ∧ g.join.task = "a"))
    (hso : ¬ C5Frames.SignOffEntry st "a" auditOwed.place ∧ ¬ C5Frames.SignOffEntry st "a" (auditOwed.place + 1)) :
    ¬ MootOK st auditEvent effs f := by
  rintro (⟨o, ho, hm, hc⟩ | ⟨hk, -⟩)
  · have hoe : o.effect = auditOwed.effect := (congrArg Core.Moot.episode hm).symm.trans hep
    have ho' : o = auditOwed := by
      rcases ho with ho | ⟨g, hg, hk, -, hid, -⟩
      · rw [hs] at ho; exact List.mem_singleton.mp ho
      · exact absurd (hid.trans hoe) (hown g hg hk)
    subst ho'
    rcases hc with
      ⟨-, ⟨g, hg, hr⟩ | ⟨-, hen⟩ | ⟨-, hen⟩ | ⟨hen, -⟩ |
        ⟨-, -, -, -, -, -, -, t, ht, -, hg⟩ | ⟨t, ht, -, hg, -⟩⟩ | ⟨h1, -⟩ | ⟨h1, -⟩
    · exact hnone g hg (hr.imp (fun h => ⟨h.1, h.2.1, h.2.2.1, h.2.2.2.1⟩) (fun h => ⟨h.1, h.2.1⟩))
    · exact not_entered st ha hb _ hso.1 (C5Frames.entered_of_no_joins hj (hen hd))
    · exact not_entered st ha hb _ hso.1 (C5Frames.entered_of_no_joins hj (hen hd))
    · exact not_entered st ha hb _ hso.2 (C5Frames.entered_of_no_joins hj (hen hd))
    · exact Bool.false_ne_true ((grouped_no_joins (memberView t auditOwed.place) (hj t ht)).symm.trans hg)
    · exact Bool.false_ne_true ((grouped_no_joins (memberView t auditOwed.place) (hj t ht)).symm.trans hg)
    · rw [hby] at h1; exact absurd h1 (by decide)
    · rw [hby] at h1; exact absurd h1 (by decide)
  · rw [hkind] at hk; exact absurd hk (by decide)

/-- The mutant that moots task `a`'s merger entry after the pull request merged into the issue base,
which the auditor's report does not enter. -/
theorem refutes : ¬ MootOnlyAtWithdrawal step := by
  intro h
  have hf : auditMoot ∈ (step auditState auditEvent).2 := by rw [mutant_appends]; simp
  obtain ⟨-, hok⟩ := h auditState auditEvent (by rintro (hk | hk) <;> exact absurd hk (by decide))
    auditMoot hf (by decide)
  refine fabricated_not_ok auditState _ auditMoot rfl (by decide) (by decide) rfl rfl rfl ?_ (by decide +kernel)
    (by decide +kernel) (by decide +kernel)
    ⟨by unfold C5Frames.SignOffEntry; decide +kernel, by unfold C5Frames.SignOffEntry; decide +kernel⟩ hok
  unfold C5Frames.DistinctTasks
  decide

/-- The mutant that moots task `a`'s merger entry beside a take-merge effect it fabricates. -/
theorem refutes_take : ¬ MootOnlyAtWithdrawal stepWithTake := by
  intro h
  have hf : auditMootTake ∈ (stepWithTake auditStateTake auditEvent).2 := by rw [take_mutant_appends]; simp
  obtain ⟨-, hok⟩ := h auditStateTake auditEvent (by rintro (hk | hk) <;> exact absurd hk (by decide))
    auditMootTake hf (by decide)
  refine fabricated_not_ok auditStateTake _ auditMootTake rfl (by decide) (by decide) rfl rfl rfl ?_ (by decide +kernel)
    (by decide +kernel) (by decide +kernel)
    ⟨by unfold C5Frames.SignOffEntry; decide +kernel, by unfold C5Frames.SignOffEntry; decide +kernel⟩ hok
  unfold C5Frames.DistinctTasks
  decide

def settleSource : Task :=
  { (default : Task) with
    id := "a"
    «at» := 1
    state := TaskRunning
    joinedHead := "h2"
    joinedInputs := [{ key := "head:a", head := "h2" }]
    -- The read of `h2` compared the inputs `a` needs now: none (main's `read:a`, 22fa0ba1).
    readComparedKnown := true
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
    -- The read of `h2` compared the inputs `b` needs now: none (main's `read:b`, 22fa0ba1).
    readComparedKnown := true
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
    -- Task `b`'s auditor step completed, so its work stands and the settle moves `b` on (doc.go; LEGION 81211bb4).
    rows := [{ (default : Row) with task := "b", place := 1, role := "auditor", completed := 1 }]
    owed := [{ effect := 9, claim := "m", task := "b", place := 2, role := Merger, entry := 1 }]
    lastEffect := 9 }

def settleReport : Report :=
  { (default : Report) with
    key := "p-1", claim := "p", role := Planner, task := "a", generation := 3, serving := 3, entry := 1,
    commit := "h2", body := "{}", record := "rec", version := 1, session := "s" }

theorem settlement_entry_coverage :
    Taken settleState settleReport ∧ C5Frames.DistinctTasks settleState ∧
    (Workflow.step settleState (NewReport 200 settleReport)).2.any
      (fun f => f.kind == EffectMoot && f.moot.subject == "L-7/b/2/merger/1" &&
        f.moot.by_ == Core.EntrySuperseded) = true := by
  refine ⟨by decide, ?_, by decide +kernel⟩
  unfold C5Frames.DistinctTasks
  decide

theorem settlement_waiting_candidate :
    C5Frames.WaitingAttestationPlaceCandidate settleState "b" 2 := by
  refine ⟨by decide, by decide, settleWaiting, by decide, by decide, by decide, Or.inl (by decide), by decide⟩

/-- info: 'Workflow.Faults.MootUnentered.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.MootUnentered.refutes_take' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_take

end Workflow.Faults.MootUnentered
