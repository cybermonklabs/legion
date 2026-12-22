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
  decide

theorem take_mutant_appends :
    (stepWithTake auditStateTake auditEvent).2 =
      (Workflow.step auditStateTake auditEvent).2 ++ [auditMootTake, auditTake] := by
  decide

/-- The take-merge cause the statement accepted alone before it asked the event to enter the task: a take-merge of
`a`'s merging step, of that step's role. -/
theorem old_accepts_take : MergeTakeCause auditStateTake (stepWithTake auditStateTake auditEvent).2 auditOwed := by
  refine ⟨⟨auditTake, ?_, ?_, ?_, ?_, ?_⟩, { auditTask with pullMergedIntoIssueBase := false }, ?_, ?_, ?_, ?_⟩ <;>
    decide

theorem unchanged_emits_no_moot :
    (Workflow.step auditState auditEvent).2.all (fun f => f.kind != EffectMoot) = true := by
  decide

theorem mutant_appends :
    (step auditState auditEvent).2 = (Workflow.step auditState auditEvent).2 ++ [auditMoot] := by
  decide

/-- The merged-into-base cause the statement accepted alone before it asked the event to enter the task. -/
theorem old_accepts_fabricated : MergeBaseCause auditState auditEvent auditOwed :=
  ⟨auditTask, by decide, by decide, by decide, by decide, by decide, by decide⟩

/-- The auditor's report enters only its own task `b`: not task `a` at its merge place. -/
theorem not_entered (s : State) (ha : s.attests = false) (hb : (Case.task s auditEvent.report).id ≠ "a")
    (place : Int64 := 1) : ¬ C5Frames.EnteredByEvent s auditEvent "a" place := by
  rintro (⟨-, -, ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩)
  · exact hb h.symm
  · rw [ha] at h; contradiction
  · rw [ha] at h; contradiction
  · exact absurd hk (by decide)
  · rcases hk with hk | ⟨hk, -⟩ <;> exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)

/-- A step moot of `auditOwed`'s entry that the mutant appends is no `MootOK`: the event enters no task `a`. -/
theorem fabricated_not_ok (st : State) (effs : List Effect) (f : Effect) (hs : st.owed = [auditOwed])
    (ha : st.attests = false) (hb : (Case.task st auditEvent.report).id ≠ "a")
    (hep : f.moot.episode = auditOwed.effect) (hby : f.moot.by_ = Core.EntrySuperseded)
    (hkind : f.moot.kind = ObligationStep) (hd : C5Frames.DistinctTasks st)
    (hown : ∀ g ∈ effs, (g.kind = EffectOweTask ∨ g.kind = EffectOweEntry) → g.id ≠ auditOwed.effect)
    (hnone : ∀ g ∈ effs, ¬ (((g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = "a" ∧
      g.owe.place = 1 ∧ g.owe.role = Merger) ∨ g.kind = EffectJoin ∧ g.join.task = "a")) :
    ¬ MootOK st auditEvent effs f := by
  rintro (⟨o, ho, hm, hc⟩ | ⟨hk, -⟩)
  · have hoe : o.effect = auditOwed.effect := (congrArg Core.Moot.episode hm).symm.trans hep
    have ho' : o = auditOwed := by
      rcases ho with ho | ⟨g, hg, hk, -, hid, -⟩
      · rw [hs] at ho; exact List.mem_singleton.mp ho
      · exact absurd (hid.trans hoe) (hown g hg hk)
    subst ho'
    rcases hc with ⟨-, ⟨g, hg, hr⟩ | ⟨-, hen⟩ | ⟨-, hen⟩ | ⟨hen, -⟩⟩ | ⟨h1, -⟩ | ⟨h1, -⟩
    · exact hnone g hg (hr.imp (fun h => ⟨h.1, h.2.1, h.2.2.1, h.2.2.2.1⟩) (fun h => ⟨h.1, h.2.1⟩))
    · exact not_entered st ha hb _ (hen hd)
    · exact not_entered st ha hb _ (hen hd)
    · exact not_entered st ha hb _ (hen hd)
    · rw [hby] at h1; exact absurd h1 (by decide)
    · rw [hby] at h1; exact absurd h1 (by decide)
  · rw [hkind] at hk; exact absurd hk (by decide)

/-- The mutant that moots task `a`'s merger entry after the pull request merged into the issue base,
which the auditor's report does not enter. -/
theorem refutes : ¬ MootOnlyAtWithdrawal step := by
  intro h
  have hf : auditMoot ∈ (step auditState auditEvent).2 := by rw [mutant_appends]; simp
  obtain ⟨-, hok⟩ := h auditState auditEvent auditMoot hf (by decide)
  refine fabricated_not_ok auditState _ auditMoot rfl (by decide) (by decide) rfl rfl rfl ?_ (by decide)
    (by decide) hok
  unfold C5Frames.DistinctTasks
  decide

/-- The mutant that moots task `a`'s merger entry beside a take-merge effect it fabricates. -/
theorem refutes_take : ¬ MootOnlyAtWithdrawal stepWithTake := by
  intro h
  have hf : auditMootTake ∈ (stepWithTake auditStateTake auditEvent).2 := by rw [take_mutant_appends]; simp
  obtain ⟨-, hok⟩ := h auditStateTake auditEvent auditMootTake hf (by decide)
  refine fabricated_not_ok auditStateTake _ auditMootTake rfl (by decide) (by decide) rfl rfl rfl ?_ (by decide)
    (by decide) hok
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
  refine ⟨by decide, ?_, by decide⟩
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

/-! ## The causes the testing decision and its settle answer for

`C5Frames` once let a `testing` event rejoin a task where no decision moved one (`oldJoinedByEvent`), let the testing
decision enter a task at any testing step of its line where no tester's report of it stood (`oldTestingEntry`), and
let a report's own task at testing enter any earlier place, though the report stated no check states serial
(`oldReportEntry`). Each plant below moots an owed step by a cause the earlier definition accepts;
`MootOnlyAtWithdrawal` refutes each. -/

/-- `C5Frames.JoinedByEvent` before it asked that a `testing` event's decision move a task. -/
def oldJoinedByEvent (s : State) (e : Event) (task : String) : Prop :=
  (e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle ∨ e.kind = EventTesting) ∧ s.attests = true ∧
    s.lingers = false ∧ ∃ t ∈ s.tasks, t.id = task ∧ implements t = false ∧ (stepAt t (firstAttesting t)).2 = true

/-- `C5Frames.TestingEntry` before it asked that a tester's report of the task stand. -/
def oldTestingEntry (s : State) (task : String) (place : Int64) : Prop :=
  ∃ t ∈ s.tasks, t.id = task ∧ ∃ p, (stepAt t p).2 = true ∧ (stepAt t p).1.phase = Testing ∧
    (place = p + 1 ∨ 0 < place ∧ place < p ∨ place = returnTarget { t with «at» := p } ∨ place = p)

/-- `C5Frames.ReportEntry` before it asked a return at testing to come from a report that states a check states
serial, to a place the walk takes back from the task's place. -/
def oldReportEntry (s : State) (r : Report) (task : String) (place : Int64) : Prop :=
  let source := Case.task s r
  task = source.id ∧
    (place = source.«at» + 1 ∨ place = r.returnTo ∨ place = returnTarget source ∨ place = source.«at» ∨
      (stepAt source source.«at»).1.phase = Testing ∧ 0 < place ∧ place < source.«at»)

def stepMoot (o : Owed) (by_ : Core.Withdrawal) : Effect :=
  { (default : Effect) with
    kind := EffectMoot
    moot := { kind := ObligationStep, subject := subjectOf "L-7" o.task o.place o.role o.entry, episode := o.effect,
              by_ } }

/-- The end of a read, of no report's wait. -/
def readEnd : Event := NewTesting 300 CauseHeadUnread default

/-! ### A join at a `testing` event that moves no task -/

def attestStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true }

def inertOwed : Owed := owedAt 1 Tester "t"

/-- Task `a` at its one step, a testing step that attests, owed there. No tester has reported, so no report stands
and no decision of `readEnd` moves a task. -/
def inertState : State :=
  { at_ 1 with
    attests := true
    tasks := [{ (default : Task) with id := "a", «at» := 1, state := TaskRunning, line := [attestStep] }]
    runs := [run 1 Tester "t" 1]
    owed := [inertOwed]
    lastEffect := 9 }

def inertJoin : Effect := { (default : Effect) with kind := EffectJoin, join.task := "a" }

/-- The plant: at `readEnd` on `inertState` it moots `a`'s owed step beside a join of `a`. -/
def joinsInert (s : State) (e : Event) : State × List Effect :=
  if s = inertState ∧ e = readEnd then ({ s with owed := [] }, [stepMoot inertOwed Core.EntrySuperseded, inertJoin])
  else Workflow.step s e

theorem joinsInert_planted :
    joinsInert inertState readEnd =
      ({ inertState with owed := [] }, [stepMoot inertOwed Core.EntrySuperseded, inertJoin]) := by
  simp only [joinsInert, and_self, ↓reduceIte]

/-- The copy emits nothing at the event. -/
theorem inert_copy : (Workflow.step inertState readEnd).2 = [] := by
  decide +kernel

/-- The join cause the earlier definition accepted: a `testing` event, attesting, of a task that implements nothing,
at its first attesting step. -/
theorem old_joins_inert : oldJoinedByEvent inertState readEnd "a" :=
  ⟨Or.inr (Or.inr rfl), rfl, rfl, _, List.mem_singleton_self _, rfl, by decide, by decide⟩

theorem inert_none_stands : ∀ t ∈ inertState.tasks, (standingTester inertState t).2.2 = false := by
  decide +kernel

theorem inert_not_moved : ¬ C5Frames.TestingMoved inertState readEnd := by
  rintro ⟨t, ht, ⟨⟨hs, -⟩, -⟩, -⟩
  have hs' : (standingTester inertState t).2.2 = true := hs
  rw [inert_none_stands t ht] at hs'
  exact absurd hs' (by decide)

/-- `readEnd` moves no task, so it runs no settle pass and rejoins nothing. -/
theorem inert_not_joined (task : String) : ¬ C5Frames.JoinedByEvent inertState readEnd task := by
  rintro ⟨⟨hk, -⟩ | hk | ⟨-, hm⟩, -⟩
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · exact inert_not_moved hm

/-- No decision of `readEnd` enters `a`, and an input return enters it only at 0, its last implementation. -/
theorem inert_not_entered (place : Int64) (hp : place ≠ 0) :
    ¬ C5Frames.EnteredByEvent inertState readEnd "a" place := by
  rintro (⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨-, hT | hI | ⟨hm, -⟩⟩)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · rcases hk with hk | ⟨hk, -⟩ <;> exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · rcases hT with ⟨t, ht, -, ⟨⟨hs, -⟩, -⟩ | ⟨⟨t', ht', hs, -⟩, -⟩⟩
    · rw [inert_none_stands t ht] at hs; exact absurd hs (by decide)
    · rw [inert_none_stands t' ht'] at hs; exact absurd hs (by decide)
  · obtain ⟨-, input, hin, -, hpl⟩ := hI
    exact hp (hpl.trans ((by decide +kernel : ∀ t ∈ inertState.tasks, lastImplementation t = 0) input hin))
  · exact inert_not_moved hm

/-- The planted moot is no `MootOK`: its only cause is the join, which `readEnd` does not answer for. -/
theorem inert_moot_refused :
    ¬ MootOK inertState readEnd [stepMoot inertOwed Core.EntrySuperseded, inertJoin]
      (stepMoot inertOwed Core.EntrySuperseded) := by
  have hno : ∀ g ∈ [stepMoot inertOwed Core.EntrySuperseded, inertJoin],
      ¬ ((g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∨ g.kind = EffectTakeMerge) := by
    decide
  have hnoOwe : ∀ g ∈ [stepMoot inertOwed Core.EntrySuperseded, inertJoin],
      ¬ (g.kind = EffectOweTask ∨ g.kind = EffectOweEntry) := by
    decide
  rintro (⟨o, ho, hm, hc⟩ | ⟨hk, -⟩)
  · have ho' : o = inertOwed := by
      have hs : inertState.owed = [inertOwed] := rfl
      rcases ho with ho | ⟨g, hg, hk, -⟩
      · rw [hs] at ho; exact List.mem_singleton.mp ho
      · exact absurd hk (hnoOwe g hg)
    subst ho'
    rcases hc with ⟨-, ⟨g, hg, ⟨hk, -⟩ | ⟨-, -, hj⟩⟩ | ⟨⟨⟨g, hg, hk, -⟩, -⟩, -⟩ |
      ⟨⟨t, ht, -, hb, -⟩, -⟩ | ⟨hen, -⟩⟩ | ⟨h1, -⟩ | ⟨h1, -⟩
    · exact hno g hg (Or.inl hk)
    · exact inert_not_joined _ hj
    · exact hno g hg (Or.inr hk)
    · exact (by decide : ∀ t ∈ inertState.tasks, t.pullState ≠ PullRequestMerged) t ht hb
    · exact inert_not_entered _ (by decide) (hen (by unfold C5Frames.DistinctTasks; decide))
    · exact absurd h1 (by decide)
    · exact absurd h1 (by decide)
  · exact absurd hk (by decide)

/-- `joinsInert` does not meet `MootOnlyAtWithdrawal`, though the earlier join cause accepted its moot
(`old_joins_inert`). -/
theorem refutes_inert_join : ¬ MootOnlyAtWithdrawal joinsInert := fun h => by
  have hf : stepMoot inertOwed Core.EntrySuperseded ∈ (joinsInert inertState readEnd).2 := by
    rw [joinsInert_planted]; simp
  have hok := (h inertState readEnd _ hf rfl).2
  simp only [joinsInert_planted] at hok
  exact inert_moot_refused hok

/-! ### A testing entry of a task whose tester's report does not stand -/

def planStep : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }
def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

def planOwed : Owed := owedAt 1 Planner "p"

/-- Task `a` at its planning step, owed there; its line tests at place 2, where it does not stand. -/
def planState : State :=
  { at_ 1 with
    tasks := [{ (default : Task) with id := "a", «at» := 1, state := TaskRunning, line := [planStep, testStep] }]
    runs := [run 1 Planner "p" 1]
    owed := [planOwed]
    lastEffect := 9 }

/-- The plant: at `readEnd` on `planState` it moots `a`'s owed planning step as no longer wanted, as if a decision moved
`a` on from a testing step. -/
def leavesUntested (s : State) (e : Event) : State × List Effect :=
  if s = planState ∧ e = readEnd then ({ s with owed := [] }, [stepMoot planOwed Core.NoLongerWanted])
  else Workflow.step s e

theorem leavesUntested_planted :
    leavesUntested planState readEnd = ({ planState with owed := [] }, [stepMoot planOwed Core.NoLongerWanted]) := by
  simp only [leavesUntested, and_self, ↓reduceIte]

theorem untested_copy : (Workflow.step planState readEnd).2 = [] := by
  decide +kernel

/-- The leave cause the earlier definition accepted: a decision's move of `a` on from its testing step at 2, to 3. -/
theorem old_enters_untested : oldTestingEntry planState "a" 3 ∧ (3 : Int64) ≠ planOwed.place :=
  ⟨⟨_, List.mem_singleton_self _, rfl, 2, by decide, by decide, Or.inl (by decide)⟩, by decide⟩

theorem untested_none_stands : ∀ t ∈ planState.tasks, (standingTester planState t).2.2 = false := by
  decide +kernel

/-- No tester's report of `a` stands and the plan does not attest, so `readEnd` enters `a` nowhere. -/
theorem untested_not_entered (place : Int64) : ¬ C5Frames.EnteredByEvent planState readEnd "a" place := by
  rintro (⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨-, hT | ⟨ha, -⟩ | ⟨-, ha, -⟩⟩)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · rcases hk with hk | ⟨hk, -⟩ <;> exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · rcases hT with ⟨t, ht, -, ⟨⟨hs, -⟩, -⟩ | ⟨⟨t', ht', hs, -⟩, -⟩⟩
    · rw [untested_none_stands t ht] at hs; exact absurd hs (by decide)
    · rw [untested_none_stands t' ht'] at hs; exact absurd hs (by decide)
  · exact absurd ha (by decide)
  · exact absurd ha (by decide)

/-- The planted moot is no `MootOK`: its only cause is a move off `a`'s place, which `readEnd` does not make. -/
theorem untested_moot_refused :
    ¬ MootOK planState readEnd [stepMoot planOwed Core.NoLongerWanted] (stepMoot planOwed Core.NoLongerWanted) := by
  rintro (⟨o, ho, hm, hc⟩ | ⟨hk, -⟩)
  · have ho' : o = planOwed := by
      have hs : planState.owed = [planOwed] := rfl
      rcases ho with ho | ⟨g, hg, hk, -⟩
      · rw [hs] at ho; exact List.mem_singleton.mp ho
      · rw [List.mem_singleton] at hg; subst hg; rcases hk with hk | hk <;> exact absurd hk (by decide)
    subst ho'
    rcases hc with ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨-, hl⟩
    · exact absurd h1 (by decide)
    · exact absurd h1 (by decide)
    · obtain ⟨p, -, hen⟩ := hl (by unfold C5Frames.DistinctTasks; decide)
      exact untested_not_entered p hen
  · exact absurd hk (by decide)

/-- `leavesUntested` does not meet `MootOnlyAtWithdrawal`, though the earlier testing entry accepted its moot
(`old_enters_untested`). -/
theorem refutes_untested : ¬ MootOnlyAtWithdrawal leavesUntested := fun h => by
  have hf : stepMoot planOwed Core.NoLongerWanted ∈ (leavesUntested planState readEnd).2 := by
    rw [leavesUntested_planted]; simp
  have hok := (h planState readEnd _ hf rfl).2
  simp only [leavesUntested_planted] at hok
  exact untested_moot_refused hok

/-! ### A verdict's entry of an earlier place than its returns -/

def lineR : List LineStep :=
  [ planStep,
    { (default : LineStep) with phase := Planning, role := "reader", claim := "r" },
    { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true },
    testStep ]

def staleOwed : Owed := owedAt 1 Planner "p"

/-- Task `a` at its testing step, 4, still owed its planning step at 1. -/
def testingState : State :=
  { at_ 4 with
    tasks := [{ (default : Task) with id := "a", line := lineR, «at» := 4, state := TaskRunning }]
    runs := [run 1 Planner "p" 1, run 2 "reader" "r" 1, run 3 Implementer "i" 1, run 4 Tester "t" 1]
    owed := [staleOwed]
    lastEffect := 9 }

/-- The tester's failing verdict, which states no check states serial: the copy returns `a` to its return target, 3. -/
def testerFail : Report := by_ Tester "t" 1 "{}" VerdictFail

def failEvent : Event := NewReport 200 testerFail

def owePlanning : Effect :=
  { (default : Effect) with
    kind := EffectOweTask
    owe := { (default : Owe) with task := "a", place := 1, role := Planner } }

/-- The plant: at `failEvent` on `testingState` it adds to the copy's effects a moot of `a`'s owed planning step beside
an owe of it again, as if the verdict returned `a` to place 1. -/
def returnsEarlier (s : State) (e : Event) : State × List Effect :=
  if s = testingState ∧ e = failEvent then
    ((Workflow.step s e).1, (Workflow.step s e).2 ++ [stepMoot staleOwed Core.EntrySuperseded, owePlanning])
  else Workflow.step s e

theorem returnsEarlier_planted :
    (returnsEarlier testingState failEvent).2 =
      (Workflow.step testingState failEvent).2 ++ [stepMoot staleOwed Core.EntrySuperseded, owePlanning] := by
  simp only [returnsEarlier, and_self, ↓reduceIte]

theorem fail_taken :
    Taken testingState testerFail ∧ statesDecide testerFail = false ∧
      returnTarget (Case.task testingState testerFail) = 3 := by
  decide +kernel

/-- The entry the earlier definition accepted: a report's own task at testing, to a place after 0 before its own. -/
theorem old_enters_earlier : oldReportEntry testingState testerFail "a" 1 :=
  ⟨by decide +kernel, Or.inr (Or.inr (Or.inr (Or.inr ⟨by decide +kernel, by decide, by decide +kernel⟩)))⟩

/-- A verdict enters `a` only at the place after its own (5), its `returnTo` (0), its return target (3) or its own
place (4); the plan does not attest. -/
theorem fail_not_entered (place : Int64) (hp : place = 1 ∨ place = 2) :
    ¬ C5Frames.EnteredByEvent testingState failEvent "a" place := by
  rintro (⟨-, -, ⟨-, h | h | h | h | ⟨hs, -⟩⟩ | ⟨ha, -⟩ | ⟨ha, -⟩⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩)
  all_goals first
    | (rcases hp with rfl | rfl <;> exact absurd h (by decide +kernel))
    | exact absurd hs (by decide)
    | exact absurd ha (by decide)
    | (rcases hk with hk | ⟨hk, -⟩ <;> exact absurd hk (by decide))
    | exact absurd hk (by decide)

theorem fail_effects :
    ∀ g ∈ (Workflow.step testingState failEvent).2 ++ [stepMoot staleOwed Core.EntrySuperseded, owePlanning],
      ((g.kind = EffectOweTask ∨ g.kind = EffectOweEntry) → g.id ≠ staleOwed.effect) ∧
      g.kind ≠ EffectTakeMerge ∧ g.kind ≠ EffectJoin := by
  decide +kernel

/-- The planted moot is no `MootOK`: its only cause is the owe of `a` at 1, where the verdict does not enter it. -/
theorem earlier_moot_refused :
    ¬ MootOK testingState failEvent
      ((Workflow.step testingState failEvent).2 ++ [stepMoot staleOwed Core.EntrySuperseded, owePlanning])
      (stepMoot staleOwed Core.EntrySuperseded) := by
  rintro (⟨o, ho, hm, hc⟩ | ⟨hk, -⟩)
  · have hoe : o.effect = staleOwed.effect := (congrArg Core.Moot.episode hm).symm
    have ho' : o = staleOwed := by
      have hs : testingState.owed = [staleOwed] := rfl
      rcases ho with ho | ⟨g, hg, hk, -, hid, -⟩
      · rw [hs] at ho; exact List.mem_singleton.mp ho
      · exact absurd (hid.trans hoe) ((fail_effects g hg).1 hk)
    subst ho'
    have hd : C5Frames.DistinctTasks testingState := by unfold C5Frames.DistinctTasks; decide
    rcases hc with ⟨-, ⟨g, hg, ⟨-, -, -, -, hen, -⟩ | ⟨hk, -⟩⟩ | ⟨⟨⟨g, hg, hk, -⟩, -⟩, -⟩ |
      ⟨⟨t, ht, -, hb, -⟩, -⟩ | ⟨hen, -⟩⟩ | ⟨h1, -⟩ | ⟨h1, -⟩
    · exact fail_not_entered _ (Or.inl rfl) (hen hd)
    · exact (fail_effects g hg).2.2 hk
    · exact (fail_effects g hg).2.1 hk
    · exact (by decide : ∀ t ∈ testingState.tasks, t.pullState ≠ PullRequestMerged) t ht hb
    · exact fail_not_entered _ (Or.inr (by decide)) (hen hd)
    · exact absurd h1 (by decide)
    · exact absurd h1 (by decide)
  · exact absurd hk (by decide)

/-- `returnsEarlier` does not meet `MootOnlyAtWithdrawal`, though the earlier report entry accepted its moot
(`old_enters_earlier`). -/
theorem refutes_earlier : ¬ MootOnlyAtWithdrawal returnsEarlier := fun h => by
  have hf : stepMoot staleOwed Core.EntrySuperseded ∈ (returnsEarlier testingState failEvent).2 := by
    rw [returnsEarlier_planted]; simp
  have hok := (h testingState failEvent _ hf rfl).2
  rw [returnsEarlier_planted] at hok
  exact earlier_moot_refused hok

/--
info: 'Workflow.Faults.MootUnentered.refutes_inert_join' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_inert_join
/--
info: 'Workflow.Faults.MootUnentered.refutes_untested' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_untested
/--
info: 'Workflow.Faults.MootUnentered.refutes_earlier' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_earlier

end Workflow.Faults.MootUnentered
