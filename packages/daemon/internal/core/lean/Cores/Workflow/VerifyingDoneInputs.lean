import Cores.Workflow.VerifyingStillReach
import Cores.Workflow.GateRules

namespace Workflow.VerifyingDoneInputs

open Workflow Workflow.Progress Workflow.VerifyingStill

set_option maxRecDepth 8192
set_option maxHeartbeats 4000000

def VerifyingDoneInputs (s : State) : Prop :=
  ∀ v ∈ s.tasks, v.state = TaskVerifying → ∀ k ∈ s.tasks, k.state = TaskDone → implements k = false →
    ∀ x ∈ attesterInputs s k, inputDone (taskOf s.tasks x).1 = true

instance (s : State) : Decidable (VerifyingDoneInputs s) := by unfold VerifyingDoneInputs; infer_instance

def NoRunWhileVerifying (s : State) : Prop :=
  ∀ v ∈ s.tasks, v.state = TaskVerifying → ∀ u ∈ s.tasks, u.state ≠ TaskRunning

instance (s : State) : Decidable (NoRunWhileVerifying s) := by unfold NoRunWhileVerifying; infer_instance

/-- `k` attests `a` and is done; its pass of `a` at `a1`, read at `k1`, is current. -/
def vdK : Task :=
  { (default : Task) with
    id := "k", line := [vsAttest], «at» := 2, state := TaskDone, needs := ["a"], passedHead := "k1",
    joinedHead := "k1", joinedInputs := [{ key := "a", head := "a1" }] }

def kPass : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "k", position := 1, verdict := VerdictPass, sourceHead := "a1", readHead := "k1" }

def vdRank (id : String) : Nat := if id == "m" || id == "k" then 2 else if id == "a" then 1 else 0

def cx1 : State :=
  { vsIssue true [vsI, vsM 2, vsAPassed, vdK] [vsRun 1 1, vsRun 2 2] [vsOpen 2 2] with evidence := [kPass] }

theorem cx1_inv : Inv cx1 := by
  refine ⟨⟨?_, ?_, ?_, ⟨vdRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem cx1_ok : EventOK cx1 retroDone := by decide +kernel

theorem retro_take_breaks :
    cx1.attests = true ∧ Inv cx1 ∧ EventOK cx1 retroDone ∧ NoRunWhileVerifying cx1 ∧ VerifyingDoneInputs cx1 ∧
      ((step cx1 retroDone).1.tasks.getD 1 default).state = TaskVerifying ∧
      ((step cx1 retroDone).1.tasks.getD 2 default).state = TaskPassed ∧
      onMain ((step cx1 retroDone).1.tasks.getD 2 default) = false ∧
      ((step cx1 retroDone).1.tasks.getD 3 default).state = TaskDone ∧
      ownEvidenceStale (step cx1 retroDone).1 ((step cx1 retroDone).1.tasks.getD 3 default) = false ∧
      ¬ VerifyingDoneInputs (step cx1 retroDone).1 :=
  ⟨rfl, cx1_inv, cx1_ok, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

def VerifyingAllFinished (s : State) : Prop :=
  ∀ v ∈ s.tasks, v.state = TaskVerifying → ∀ u ∈ s.tasks, u.id ≠ v.id → u.state = TaskDone ∨ u.state = TaskPassed

instance (s : State) : Decidable (VerifyingAllFinished s) := by unfold VerifyingAllFinished; infer_instance

def VerifyingAttestersFresh (s : State) : Prop :=
  ∀ v ∈ s.tasks, v.state = TaskVerifying → ∀ k ∈ s.tasks, (k.state = TaskDone ∨ k.state = TaskPassed) →
    implements k = false → ownEvidenceStale s k = false

instance (s : State) : Decidable (VerifyingAttestersFresh s) := by unfold VerifyingAttestersFresh; infer_instance

def RerunsUnguarded (s : State) (t : Task) : Prop :=
  t.state = TaskDone ∧ implements t = false ∧ (joinInputs s.tasks t).2 = true ∧ (stepAt t (firstAttesting t)).2 = true ∧
    ownEvidenceStale s t = true ∧ s.outOfWorkflow = false

instance (s : State) (t : Task) : Decidable (RerunsUnguarded s t) := by unfold RerunsUnguarded; infer_instance

def GuardIdle (s : State) : Prop :=
  ∀ t ∈ s.tasks, ¬ SettleAttest.RejoinsIdle s t ∧ ¬ SettleAttest.RejoinsWaiting s t ∧ rejoinsUnread s t = false ∧
    ¬ RerunsUnguarded s t

instance (s : State) : Decidable (GuardIdle s) := by unfold GuardIdle; infer_instance

def VerifyingGuardIdle (s : State) : Prop := s.tasks.any (fun t => t.state == TaskVerifying) = true → GuardIdle s

instance (s : State) : Decidable (VerifyingGuardIdle s) := by unfold VerifyingGuardIdle; infer_instance

def passOf (task attester head read : String) : Attestation :=
  { (default : Attestation) with
    task, attester, position := 1, verdict := VerdictPass, sourceHead := head, readHead := read }

def vdVerifying (needs : List String) : Task := { vsM 3 with state := TaskVerifying, needs }

def settleEv : Event := NewSettle 400

/-! ## CX2 -/

def c2Y : Task :=
  { (default : Task) with
    id := "y", line := [vsImpl "LEG-7/impl-y"], «at» := 1, state := TaskPassed, passedHead := "y1", joinedHead := "y1" }

def c2N : Task :=
  { (default : Task) with
    id := "n", line := [{ vsAttest with claim := "LEG-7/reviewer-n" }], «at» := 2, state := TaskPassed,
    needs := ["y"], passedHead := "n1", joinedHead := "n1", joinedInputs := [{ key := "y", head := "y1" }],
    passedHeadOnMain := true }

def c2K : Task :=
  { (default : Task) with
    id := "k", line := [vsAttest], «at» := 2, state := TaskPassed, needs := ["n"], passedHead := "k1",
    joinedHead := "k1",
    joinedInputs := [{ key := "attestation:y:n:1", head := "n1" }, { key := "head:k", head := "k1" },
      { key := "n", head := "n1" }, { key := "y", head := "y1" }],
    readComparedKnown := true,
    readCompared := [{ key := "attestation:y:n:1", head := "n1" }, { key := "n", head := "n1" },
      { key := "y", head := "y1" }] }

def c2Run : Run :=
  { (default : Run) with task := "y", place := 1, role := Implementer, claim := "LEG-7/impl-y", entry := 1, given := true }

def cx2 : State :=
  { vsIssue true [c2Y, c2N, c2K, vdVerifying ["k"]] [c2Run] [] with
    evidence := [passOf "y" "k" "y1" "k1", passOf "y" "n" "y1" "n1"] }

def c2Rank (id : String) : Nat :=
  if id == "m" then 3 else if id == "k" then 2 else if id == "n" then 1 else 0

theorem cx2_inv : Inv cx2 := by
  refine ⟨⟨?_, ?_, ?_, ⟨c2Rank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

def post2 : State := (step cx2 settleEv).1

theorem finish_breaks :
    Inv cx2 ∧ EventOK cx2 settleEv ∧ NoRunWhileVerifying cx2 ∧ VerifyingAllFinished cx2 ∧ VerifyingDoneInputs cx2 ∧
      (post2.tasks.getD 3 default).state = TaskVerifying ∧ (post2.tasks.getD 2 default).state = TaskDone ∧
      (post2.tasks.getD 0 default).state = TaskPassed ∧ onMain (post2.tasks.getD 0 default) = false ∧
      NoRunWhileVerifying post2 ∧ VerifyingAllFinished post2 ∧ ¬ VerifyingDoneInputs post2 :=
  ⟨cx2_inv, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-! ## CX3 -/

def c3X : Task :=
  { (default : Task) with
    id := "x", line := [vsImpl "LEG-7/impl-x"], «at» := 1, state := TaskPassed, passedHead := "x1", joinedHead := "x1" }

def c3K : Task :=
  { (default : Task) with
    id := "k", line := [vsAttest], «at» := 2, state := TaskDone, needs := ["x"], passedHead := "k1",
    joinedHead := "k1", joinedInputs := [{ key := "x", head := "x1" }] }

def c3Row : Row :=
  { (default : Row) with
    task := "x", place := 1, role := Implementer, claim := "LEG-7/impl-x", commit := "x2", record := "rec-x2",
    completed := 150 }

def cx3 : State :=
  { vsIssue true [c3X, c3K, vdVerifying ["k"]] [] [] with evidence := [passOf "x" "k" "x1" "k1"], rows := [c3Row] }

def c3Event : Event :=
  NewPullRequest 400
    { task := "x", own := true, tells := false,
      pullRequest := { (default : PullRequest) with
        state := PullRequestMerged, head := "x2", repo := "o/r", number := 33, task := "x" } }

def c3Rank (id : String) : Nat := if id == "m" then 2 else if id == "k" then 1 else 0

theorem cx3_inv : Inv cx3 := by
  refine ⟨⟨?_, ?_, ?_, ⟨c3Rank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

def post3 : State := (step cx3 c3Event).1

theorem pull_repass_breaks :
    Inv cx3 ∧ EventOK cx3 c3Event ∧ VerifyingAllFinished cx3 ∧ VerifyingAttestersFresh cx3 ∧
      (settlePassDone { s := cx3, effects := [], «at» := 0 }).s = cx3 ∧
      (settlePassDone { s := cx3, effects := [], «at» := 0 }).effects.length = 0 ∧
      (post3.tasks.getD 0 default).state = TaskPassed ∧ (post3.tasks.getD 0 default).passedHead = "x2" ∧
      (post3.tasks.getD 2 default).state = TaskVerifying ∧ VerifyingAllFinished post3 ∧
      ownEvidenceStale post3 (post3.tasks.getD 1 default) = true ∧ (joinInputs post3.tasks (post3.tasks.getD 1 default)).2 = true ∧
      ¬ VerifyingAttestersFresh post3 ∧ VerifyingGuardIdle cx3 ∧ ¬ VerifyingGuardIdle post3 :=
  ⟨cx3_inv, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel⟩

/-! ## CX4 -/

def c4X : Task := { c3X with passedHead := "x2", joinedHead := "x2" }

def c4Z : Task :=
  { (default : Task) with
    id := "z", line := [vsImpl "LEG-7/impl-z"], «at» := 1, state := TaskRunning, passedHead := "z1", joinedHead := "z1" }

def c4K : Task :=
  { (default : Task) with
    id := "k", line := [vsAttest], «at» := 2, state := TaskDone, needs := ["x", "z"], passedHead := "k1",
    joinedHead := "k1", joinedInputs := [{ key := "x", head := "x1" }, { key := "z", head := "z1" }] }

def c4ZRun : Run :=
  { (default : Run) with task := "z", place := 1, role := Implementer, claim := "LEG-7/impl-z", entry := 3, given := true }

def c4ZOpen : OpenRun :=
  { (default : OpenRun) with
    generation := 3, task := "z", place := 1, role := Implementer, claim := "LEG-7/impl-z", entry := 3 }

def cx4 : State :=
  { vsIssue true [c4X, c4Z, c4K, { vsM 2 with needs := ["k"] }] [vsRun 1 1, vsRun 2 2, c4ZRun] [vsOpen 2 2, c4ZOpen] with
    evidence := [passOf "x" "k" "x1" "k1", passOf "z" "k" "z1" "k1"] }

theorem cx4_inv : Inv cx4 := by
  refine ⟨⟨?_, ?_, ?_, ⟨c3Rank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

def post4 : State := (step cx4 retroDone).1

theorem retro_beside_running :
    Inv cx4 ∧ EventOK cx4 retroDone ∧ VerifyingAttestersFresh cx4 ∧
      (settlePassDone { s := cx4, effects := [], «at» := 0 }).s = cx4 ∧
      (settlePassDone { s := cx4, effects := [], «at» := 0 }).effects.length = 0 ∧
      (post4.tasks.getD 3 default).state = TaskVerifying ∧ (post4.tasks.getD 1 default).state = TaskRunning ∧
      ownEvidenceStale post4 (post4.tasks.getD 2 default) = true ∧ ¬ VerifyingAttestersFresh post4 ∧
      ¬ VerifyingAllFinished post4 :=
  ⟨cx4_inv, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-! ## CX5: the pull request event, then the retro -/

def c5X : Task :=
  { c4Z with
    id := "x", line := [vsImpl "LEG-7/impl-x"], passedHead := "x1", joinedHead := "x1",
    pullState := PullRequestMerged, pullHead := "x9", pullRepo := "o/r", pullNumber := 33 }

def c5Run : Run := { c4ZRun with task := "x", claim := "LEG-7/impl-x" }

def c5Open : OpenRun := { c4ZOpen with task := "x", claim := "LEG-7/impl-x" }

def cx5 : State :=
  { vsIssue true [c5X, c3K, { vsM 2 with needs := ["k"] }] [vsRun 1 1, vsRun 2 2, c5Run] [vsOpen 2 2, c5Open] with
    evidence := [passOf "x" "k" "x1" "k1"], rows := [c3Row] }

def c5Event : Event :=
  NewPullRequest 300
    { task := "x", own := true, tells := false,
      pullRequest := { (default : PullRequest) with
        state := PullRequestMerged, head := "x9", repo := "o/r", number := 33, task := "x" } }

theorem cx5_inv : Inv cx5 := by
  refine ⟨⟨?_, ?_, ?_, ⟨c3Rank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

def mid5 : State := (step cx5 c5Event).1

theorem mid5_inv : Inv mid5 := by
  refine ⟨⟨?_, ?_, ?_, ⟨c3Rank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

def post5 : State := (step mid5 retroDone).1

theorem pull_then_retro :
    Inv cx5 ∧ EventOK cx5 c5Event ∧
      (settlePassDone { s := cx5, effects := [], «at» := 0 }).s = cx5 ∧
      (settlePassDone { s := cx5, effects := [], «at» := 0 }).effects.length = 0 ∧
      Inv mid5 ∧ EventOK mid5 retroDone ∧ (mid5.tasks.getD 0 default).state = TaskPassed ∧
      (mid5.tasks.getD 0 default).passedHead = "x9" ∧ rerunsDone mid5 (mid5.tasks.getD 1 default) = true ∧
      (post5.tasks.getD 2 default).state = TaskVerifying ∧ (post5.tasks.getD 1 default).state = TaskDone ∧
      VerifyingAllFinished post5 ∧ ¬ VerifyingAttestersFresh post5 ∧ GuardIdle cx5 ∧ ¬ GuardIdle mid5 ∧
      ¬ VerifyingGuardIdle post5 :=
  ⟨cx5_inv, by decide +kernel, by decide +kernel, by decide +kernel, mid5_inv, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel⟩

/-! ## CX6: the finish leaves an unread passed attester while a task verifies -/

def c6X : Task :=
  { c3X with joinedInputs := [{ key := "head:x", head := "x1" }], readComparedKnown := true, readCompared := [] }

def c6T : Task :=
  { (default : Task) with
    id := "t", line := [vsAttest], «at» := 2, state := TaskPassed, needs := ["x"], passedHead := "t1",
    joinedHead := "t1", joinedInputs := [{ key := "x", head := "x1" }] }

def cx6 : State := { vsIssue true [c6X, c6T, vdVerifying ["t"]] [] [] with evidence := [passOf "x" "t" "x1" "t1"] }

def c6Rank (id : String) : Nat := if id == "m" then 2 else if id == "t" then 1 else 0

theorem cx6_inv : Inv cx6 := by
  refine ⟨⟨?_, ?_, ?_, ⟨c6Rank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

def post6 : State := (step cx6 settleEv).1

theorem finish_unread :
    Inv cx6 ∧ EventOK cx6 settleEv ∧ (∀ a ∈ cx6.evidence, a.verdict = VerdictPass → a.readHead ≠ "") ∧
      VerifyingAllFinished cx6 ∧ VerifyingAttestersFresh cx6 ∧
      rejoinsUnread cx6 (cx6.tasks.getD 1 default) = false ∧ joinedCurrent cx6.tasks (cx6.tasks.getD 1 default) = true ∧
      (post6.tasks.getD 0 default).state = TaskDone ∧ (post6.tasks.getD 1 default).state = TaskPassed ∧
      (post6.tasks.getD 2 default).state = TaskVerifying ∧ VerifyingAllFinished post6 ∧
      rejoinsUnread post6 (post6.tasks.getD 1 default) = true ∧ VerifyingGuardIdle cx6 ∧ ¬ VerifyingGuardIdle post6 :=
  ⟨cx6_inv, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

/-! ## The fact-level statement -/

instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance

/-- CX6 as a whole fact with no acts: its close's `Settle` finishes `x`, and `t` stands unread. -/
theorem cx6_fact : FactActs step 400 [] [] cx6 [] [] := by
  refine (show [] = [] ∧ CloseOK step 400 [] [] cx6 from ⟨rfl, ?_⟩)
  unfold CloseOK
  refine ⟨by decide +kernel, ?_⟩
  refine (show [] = [] ∧ _ from ⟨rfl, ?_⟩)
  refine ⟨by decide +kernel, ?_⟩
  exact (show [] = [] ∧ HandOrder 400 [] from ⟨rfl, trivial⟩)

theorem fact_finish_unread :
    Inv cx6 ∧ (∀ a ∈ cx6.evidence, a.verdict = VerdictPass → a.readHead ≠ "") ∧ VerifyingAllFinished cx6 ∧
      VerifyingGuardIdle cx6 ∧ FactActs step 400 [] [] cx6 [] [] ∧
      VerifyingAllFinished (factOf step cx6 [] 400 [] []) ∧ ¬ VerifyingGuardIdle (factOf step cx6 [] 400 [] []) :=
  ⟨cx6_inv, by decide +kernel, by decide +kernel, by decide +kernel, cx6_fact, by decide +kernel, by decide +kernel⟩

def acts5 : List Act := [.event c5Event, .event retroDone]

/-- CX5 as one fact whose acts are the pull request event and the retro report. -/
theorem cx5_fact : FactActs step 500 [] [] cx5 [] acts5 := by
  refine (show True ∧ EventOK cx5 c5Event ∧ IdsPositive (step cx5 c5Event).2 ∧
      ActsOK step (fun _ _ => True) (CloseOK step 500 [] []) mid5 (pendAfter [] c5Event) [.event retroDone] from
    ⟨trivial, by decide +kernel, by decide +kernel, ?_⟩)
  rw [show pendAfter [] c5Event = [] by decide]
  refine (show True ∧ EventOK mid5 retroDone ∧ IdsPositive (step mid5 retroDone).2 ∧
      ActsOK step (fun _ _ => True) (CloseOK step 500 [] []) post5 (pendAfter [] retroDone) [] from
    ⟨trivial, by decide +kernel, by decide +kernel, ?_⟩)
  rw [show pendAfter [] retroDone = [] by decide]
  refine (show [] = [] ∧ CloseOK step 500 [] [] post5 from ⟨rfl, ?_⟩)
  unfold CloseOK
  refine ⟨by decide +kernel, ?_⟩
  refine (show [] = [] ∧ _ from ⟨rfl, ?_⟩)
  refine ⟨by decide +kernel, ?_⟩
  exact (show [] = [] ∧ HandOrder 500 [] from ⟨rfl, trivial⟩)

theorem fact_pull_then_retro :
    Inv cx5 ∧ (∀ a ∈ cx5.evidence, a.verdict = VerdictPass → a.readHead ≠ "") ∧ GuardIdle cx5 ∧
      (settlePassDone { s := cx5, effects := [], «at» := 0 }).s = cx5 ∧ FactActs step 500 [] [] cx5 [] acts5 ∧
      VerifyingAllFinished (factOf step cx5 acts5 500 [] []) ∧ ¬ VerifyingGuardIdle (factOf step cx5 acts5 500 [] []) :=
  ⟨cx5_inv, by decide +kernel, by decide +kernel, by decide +kernel, cx5_fact, by decide +kernel, by decide +kernel⟩

end Workflow.VerifyingDoneInputs
