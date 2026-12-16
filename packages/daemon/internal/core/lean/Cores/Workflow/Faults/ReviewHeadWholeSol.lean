import Cores.Workflow.Faults.ReviewHeadFailedRefused

/-! Whole head-failure re-check: allowed alternatives must be tied to the input conditions. -/
namespace Workflow.Faults.ReviewHeadWholeSol

open Workflow Workflow.Rows Workflow.Rows.HeadFailed Workflow.Rows.ChangeGuard
open Workflow.Faults.HeadFailedIgnored

/-- The reviewed statement's selection of the run a failed head ends: `T` runs its step with no wait, and a run of it
stands among the entry runs. -/
def HasOpenRun (s : State) (T : Task) : Prop :=
  T.state = TaskRunning ∧ T.wait = "" ∧ (stepAt T T.«at»).2 = true ∧
    (entryRun s.runs T.id T.«at» (stepAt T T.«at»).1.role).2 = true

/-- The `end_step` of `T`'s open run in `s`, failed, returning to `target`, as the reviewed statement names it. -/
def endOf (s : State) (T : Task) (target : Int64) : StepRecord :=
  { (default : StepRecord) with
    task := T.id, place := T.«at», role := (stepAt T T.«at»).1.role,
    claim := (entryRun s.runs T.id T.«at» (stepAt T T.«at»).1.role).1.claim,
    entry := (entryRun s.runs T.id T.«at» (stepAt T T.«at»).1.role).1.entry,
    result := ResultFailed, returnedTo := target }

/-- The `end_step` effect of id `i` recording `r`. -/
def endEffect (i : Core.EffectID) (r : StepRecord) : Effect :=
  { (default : Effect) with id := i, kind := EffectEndStep, step := r }

/-- `HeadFailedWhole` as this re-check read it (`8a5ec4fb`), words of `head_failed` passed as the event. -/
def ReviewedWhole (step : StepFn) : Prop :=
  ∀ (s : State) (at_ : Core.Time) (hf : HeadFailed), PlanContract s →
    let out := step s (NewHeadFailed at_ hf)
    let ti := (taskIndex s.tasks hf.task).1
    let T := named s hf
    let T' := out.1.tasks.getD ti default
    let inputs := implementationInputs s.tasks T
    let target := (returnPlace T 0).1
    let why := headFailedWords s.issue T.id hf
    (¬ CurrentHead s hf → out = (s, [])) ∧
    (CurrentHead s hf →
      (HasOpenRun s T → ∃ i, out.2.getLast? = some (endEffect i (endOf s T (if implements T = true then target else 0)))) ∧
      (implements T = true →
        out.1.tasks.length = s.tasks.length ∧ T'.«at» = target ∧ T'.pass = T.pass + 1 ∧ T'.rounds = T.rounds + 1 ∧
        T'.passedHead = "" ∧ (T'.state = TaskRunning ∨ T'.state = TaskAwaitingChildren) ∧
        (T'.wait = "" ∨ T'.wait = WaitAgent) ∧
        (∀ i, countStarts i out.2 = one T.id i) ∧
        out.2.countP (wrongStart (specOf s { T with «at» := target } default why)) = 0 ∧ OpensAfter out.2 ∧
        countDefects out.2 = 0 ∧ ∀ j, j ≠ ti → out.1.tasks.getD j default = s.tasks.getD j default) ∧
      (implements T = false → (∀ x ∈ inputs, OnMain (taskOf s.tasks x).1) →
        out.1.tasks.length = s.tasks.length ∧ countDefects out.2 = 1 ∧
        (∃ e ∈ out.2, e.kind = EffectRecordDefect ∧ e.defect = cancelDefect s hf) ∧
        (∃ e ∈ out.2, e.kind = EffectCancelTask ∧ e.defect = cancelDefect s hf) ∧
        out.2.countP (fun e => e.kind == EffectCancelTask) = 1 ∧
        T'.state = TaskCancelled ∧ T'.wait = "" ∧ T'.passedHead = "" ∧ T'.joinedHead = "" ∧ T'.joinedInputs = [] ∧
        (∀ i, countStarts i out.2 = 0) ∧ ∀ j, j ≠ ti → out.1.tasks.getD j default = s.tasks.getD j default) ∧
      (implements T = false → ¬ (∀ x ∈ inputs, OnMain (taskOf s.tasks x).1) →
        out.1.tasks.length = s.tasks.length ∧
        countDefects out.2 = 0 ∧ T'.state = TaskPassed ∧ T'.wait = "" ∧ T'.joinedHead = "" ∧ T'.joinedInputs = [] ∧
        (∀ j < s.tasks.length, j ≠ ti →
          (Goes inputs (s.tasks.getD j default) →
            Returned true (s.tasks.getD j default) (out.1.tasks.getD j default) ∧
            InputEntered (s.tasks.getD j default) (out.1.tasks.getD j default) ∧
            0 < countStarts (s.tasks.getD j default).id out.2) ∧
          (¬ Goes inputs (s.tasks.getD j default) → out.1.tasks.getD j default = s.tasks.getD j default)) ∧
        ∃ x ∈ inputs, ¬ OnMain (taskOf s.tasks x).1 ∧
          (Goes inputs (taskOf s.tasks x).1 ∨
            ((taskOf s.tasks x).1.state ≠ TaskPassed ∧ isDone (taskOf s.tasks x).1 = false))))

/-- Wrong: invent both a children hold and an agent wait for every implementing return. -/
def inventedHold : StepFn := fun s ev =>
  let out := step s ev
  if CurrentHead s ev.headFailed ∧ implements (named s ev.headFailed) = true then
    let ti := (taskIndex s.tasks ev.headFailed.task).1
    let t := out.1.tasks.getD ti default
    ({ out.1 with tasks := putTask out.1.tasks ti { t with state := TaskAwaitingChildren, wait := WaitAgent } }, out.2)
  else out

theorem invented_hold_satisfies_whole (hstep : ReviewedWhole step) : ReviewedWhole inventedHold := by
  intro s at_ hf hc
  have hrule := hstep s at_ hf hc
  by_cases hcur : CurrentHead s hf
  · by_cases hi : implements (named s hf) = true
    · let out := step s (NewHeadFailed at_ hf)
      let ti := (taskIndex s.tasks hf.task).1
      let t := out.1.tasks.getD ti default
      let bad := ({ out.1 with tasks := putTask out.1.tasks ti { t with state := TaskAwaitingChildren, wait := WaitAgent } }, out.2)
      have heq : inventedHold s (NewHeadFailed at_ hf) = bad := by
        unfold inventedHold
        rw [ite_eq_left ⟨hcur, hi⟩]
        rfl
      rw [heq]
      obtain ⟨hend, himpl, hcancel, hwait⟩ := hrule.2 hcur
      refine ⟨fun hn => False.elim (hn hcur), fun _ => ⟨hend, ?_, ?_, ?_⟩⟩
      · intro _
        obtain ⟨hlen, hat, hp, hr, hhead, hstate, hwait, hstarts, hwrong, hopen, hdef, hframe⟩ := himpl hi
        have hk : ti < out.1.tasks.length := by
          rw [hlen]
          exact (taskIndex_mem hcur.1).1
        refine ⟨by simpa [bad, putTask] using hlen, ?_, ?_, ?_, ?_, ?_, ?_, hstarts, hwrong, hopen, hdef, ?_⟩
        · change ((putTask out.1.tasks ti _).getD ti default).«at» = _
          rw [putTask_getD_self hk]; exact hat
        · change ((putTask out.1.tasks ti _).getD ti default).pass = _
          rw [putTask_getD_self hk]; exact hp
        · change ((putTask out.1.tasks ti _).getD ti default).rounds = _
          rw [putTask_getD_self hk]; exact hr
        · change ((putTask out.1.tasks ti _).getD ti default).passedHead = _
          rw [putTask_getD_self hk]; exact hhead
        · right
          change ((putTask out.1.tasks ti _).getD ti default).state = TaskAwaitingChildren
          rw [putTask_getD_self hk]
        · right
          change ((putTask out.1.tasks ti _).getD ti default).wait = WaitAgent
          rw [putTask_getD_self hk]
        · intro j hj
          change (putTask out.1.tasks ti _).getD j default = _
          rw [putTask_getD_ne hj]
          exact hframe j hj
      · intro hn
        exact False.elim (Bool.noConfusion (hi.symm.trans hn))
      · intro hn
        exact False.elim (Bool.noConfusion (hi.symm.trans hn))
    · have heq : inventedHold s (NewHeadFailed at_ hf) = step s (NewHeadFailed at_ hf) := by
        unfold inventedHold
        rw [ite_eq_right (fun h => hi h.2)]
      rw [heq]
      exact hrule
  · have heq : inventedHold s (NewHeadFailed at_ hf) = step s (NewHeadFailed at_ hf) := by
      unfold inventedHold
      rw [ite_eq_right (fun h => hcur h.1)]
    rw [heq]
    exact hrule

theorem invented_hold_without_a_cause :
    implementing.openChildren = [] ∧ implementing.agentWaiters = [] ∧
    let good := step implementing (NewHeadFailed 200 (ciAt "a" "a1"))
    let bad := inventedHold implementing (NewHeadFailed 200 (ciAt "a" "a1"))
    (good.1.tasks.getD 0 default).state = TaskRunning ∧ (good.1.tasks.getD 0 default).wait = "" ∧
    (bad.1.tasks.getD 0 default).state = TaskAwaitingChildren ∧ (bad.1.tasks.getD 0 default).wait = WaitAgent ∧
    bad.2.any (fun e => e.kind == EffectAwaitAgent || e.kind == EffectAwaitChildren) = false := by
  decide

/-- Only start fields are changed; end records and cancellation payloads stay whole. -/
def wrongInputEffect (e : Effect) : Effect :=
  if isStart e.owe.task e then
    { e with owe := { e.owe with place := 99, role := "wrong-role", claim := "wrong-claim", entry := 99 } }
  else e

theorem input_kind (e : Effect) : (wrongInputEffect e).kind = e.kind := by unfold wrongInputEffect; split <;> rfl

theorem input_defect (e : Effect) : (wrongInputEffect e).defect = e.defect := by unfold wrongInputEffect; split <;> rfl

theorem input_start (i : String) (e : Effect) : isStart i (wrongInputEffect e) = isStart i e := by
  unfold wrongInputEffect
  split <;> rfl

theorem input_counts (l : List Effect) :
    countDefects (l.map wrongInputEffect) = countDefects l ∧
    (∀ i, countStarts i (l.map wrongInputEffect) = countStarts i l) ∧
    (l.map wrongInputEffect).countP (fun e => e.kind == EffectCancelTask) = l.countP (fun e => e.kind == EffectCancelTask) := by
  refine ⟨?_, fun i => ?_, ?_⟩
  · simp only [countDefects, List.countP_map]
    congr 1
    funext e
    exact congrArg (fun k => k == EffectRecordDefect) (input_kind e)
  · simp only [countStarts, List.countP_map]
    congr 1
    funext e
    exact input_start i e
  · rw [List.countP_map]
    congr 1
    funext e
    exact congrArg (fun k => k == EffectCancelTask) (input_kind e)

theorem input_end_identity {e : Effect} (h : e.kind = EffectEndStep) : wrongInputEffect e = e := by
  simp [wrongInputEffect, isStart, h, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]

def wrongInputStarts : StepFn := fun s ev =>
  let out := step s ev
  if implements (named s ev.headFailed) = false then (out.1, out.2.map wrongInputEffect) else out

theorem wrong_input_starts_satisfy_whole (hstep : ReviewedWhole step) : ReviewedWhole wrongInputStarts := by
  intro s at_ hf hc
  have hrule := hstep s at_ hf hc
  by_cases hi : implements (named s hf) = false
  · let out := step s (NewHeadFailed at_ hf)
    have heq : wrongInputStarts s (NewHeadFailed at_ hf) = (out.1, out.2.map wrongInputEffect) := by
      change (if implements (named s hf) = false then (out.1, out.2.map wrongInputEffect) else out) = _
      rw [ite_eq_left hi]
    rw [heq]
    refine ⟨fun hstale => ?_, fun hcur => ?_⟩
    · simp only [out, hrule.1 hstale, List.map_nil]
    · obtain ⟨hend, himpl, hcancel, hwait⟩ := hrule.2 hcur
      refine ⟨fun hrun => ?_, fun hn => ?_, fun hn hall => ?_, fun hn hall => ?_⟩
      · obtain ⟨i, he⟩ := hend hrun
        refine ⟨i, ?_⟩
        change (out.2.map wrongInputEffect).getLast? = _
        rw [List.getLast?_map, he, Option.map_some, input_end_identity (by rfl)]
      · exact False.elim (Bool.noConfusion (hi.symm.trans hn))
      · obtain ⟨hlen, hd, ⟨e, he, hek, hed⟩, ⟨q, hq, hqk, hqd⟩, hcc, hst, hw, hp, hj, hji, hs, hf⟩ := hcancel hn hall
        refine ⟨hlen, ?_, ⟨wrongInputEffect e, List.mem_map.mpr ⟨e, he, rfl⟩, ?_, ?_⟩,
          ⟨wrongInputEffect q, List.mem_map.mpr ⟨q, hq, rfl⟩, ?_, ?_⟩, ?_, hst, hw, hp, hj, hji, ?_, hf⟩
        · change countDefects (out.2.map wrongInputEffect) = _
          rw [(input_counts _).1]
          exact hd
        · rw [input_kind]; exact hek
        · rw [input_defect]; exact hed
        · rw [input_kind]; exact hqk
        · rw [input_defect]; exact hqd
        · change (out.2.map wrongInputEffect).countP _ = _
          rw [(input_counts _).2.2]
          exact hcc
        · intro id
          change countStarts id (out.2.map wrongInputEffect) = _
          rw [(input_counts _).2.1]
          exact hs id
      · obtain ⟨hlen, hd, hst, hw, hj, hji, hframe, hex⟩ := hwait hn hall
        refine ⟨hlen, ?_, hst, hw, hj, hji, ?_, hex⟩
        · change countDefects (out.2.map wrongInputEffect) = _
          rw [(input_counts _).1]
          exact hd
        · intro j hlt hne
          obtain ⟨hgo, hkeep⟩ := hframe j hlt hne
          refine ⟨fun hg => ⟨(hgo hg).1, (hgo hg).2.1, ?_⟩, hkeep⟩
          change 0 < countStarts _ (out.2.map wrongInputEffect)
          rw [(input_counts _).2.1]
          exact (hgo hg).2.2
  · let out := step s (NewHeadFailed at_ hf)
    have heq : wrongInputStarts s (NewHeadFailed at_ hf) = step s (NewHeadFailed at_ hf) := by
      change (if implements (named s hf) = false then (out.1, out.2.map wrongInputEffect) else out) = out
      rw [ite_eq_right hi]
    rw [heq]
    exact hrule

theorem wrong_returned_input_start :
    let out := wrongInputStarts (integration aThroughF) (NewHeadFailed 200 (ciAt "f" "f1"))
    (out.1.tasks.getD 0 default).«at» = 1 ∧
    out.2.any (fun e => isStart "a" e && e.owe.place == 99 && e.owe.claim == "wrong-claim") = true ∧
    out.2.any (fun e => isStart "a" e && e.owe.place == 1) = false := by
  decide

/-- EntryRuns excludes these entry-zero runs; OpenRuns explicitly includes them. -/
def uncountedRun : OpenRun := { fRun with entry := 0 }

def unindexedOpen : State := { integration aOnMain with runs := [], openRuns := [uncountedRun] }

theorem actual_open_without_selected_run :
    PlanContract unindexedOpen ∧ CurrentHead unindexedOpen (ciAt "f" "f1") ∧ unindexedOpen.openRuns = [uncountedRun] ∧
    ¬ HasOpenRun unindexedOpen (named unindexedOpen (ciAt "f" "f1")) := by
  unfold PlanContract Contract ImplementsAtSteps ImplFirst HasOpenRun
  decide

#print axioms invented_hold_satisfies_whole
#print axioms wrong_input_starts_satisfy_whole
#print axioms actual_open_without_selected_run

end Workflow.Faults.ReviewHeadWholeSol
