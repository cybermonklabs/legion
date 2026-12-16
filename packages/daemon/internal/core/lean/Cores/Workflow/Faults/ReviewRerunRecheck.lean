import Cores.Workflow.Rows.RerunFrame

/-!
# Re-check of rule 4 at c356b520: wrong steps that meet the whole rule

The whole rule is `RerunRule returnWork`, `RerunFrame step`, `RerunHeadFailed step`, `RejoinRule rejoinAttester` and
the theorems on `moveOn`, `returnInput`, `waitAgent` and `agentAvailable`. Each step below changes only what one
event does after the copy's own handler, so every function those theorems name is the copy's, and the step meets
`RerunFrame` and `RerunHeadFailed` (`*_whole`). Each control runs it beside the copy's `step`.

- `launderStep`: a settle marks every stored agent wait fresh. `RerunFrame` reads no agent wait, and its
  `FreshCause` admits any `owe_task` an `agent_available` makes from a stored fresh wait, so the next
  `agent_available` starts task `a` fresh at the count 1 of the limit 2 (`launder_control`).
- `zeroStep`: a settle writes the count of every task `SettleTakes` names to 0, though the copy's settle moves none
  of them (the issue attests nothing). `LeavesBy` admits it ("may take the task off its place"), so `a`'s next run
  again at the limit starts no fresh agent (`zero_control`).
- `retryCounts`: the retry of a failure report that was already applied counts a run again. The copy changes
  nothing for it; `FailsStep` reads only the event, so `CountKept` admits the extra count, and `a` reaches the limit
  without running again and gets no fresh agent on its next real run again (`retry_control`).
- `noticeStep`: a settle tells a worker role a `rerun-fresh` notice. `RerunFrame` reads no notice
  (`notice_control`).
-/

namespace Workflow.Faults.ReviewRerunRecheck

open Workflow Workflow.Rows Workflow.Rows.Rerun Workflow.Rows.Fixtures
open Workflow.Rows.RerunFrame (RerunFrame rerun_frame CountKept LeavesBy SettleTakes FailsStep settleNow)
open Workflow.Rows.RerunHeadFailed (RerunHeadFailed rerun_head_failed)

/-! ## Shared -/

/-- A step that answers a `head_failed` as the copy does meets `RerunHeadFailed`. -/
theorem headFailed_of {f : State → Event → State × List Effect}
    (h : ∀ s at_ hf, f s (NewHeadFailed at_ hf) = step s (NewHeadFailed at_ hf)) : RerunHeadFailed f := by
  intro s at_ hf hc
  have := rerun_head_failed s at_ hf hc
  rw [h s at_ hf]
  exact this

theorem headFailed_kind (at_ : Core.Time) (hf : HeadFailed) : (NewHeadFailed at_ hf).kind = EventHeadFailed := rfl

theorem not_settle (at_ : Core.Time) (hf : HeadFailed) : ¬ (NewHeadFailed at_ hf).kind = EventSettle := by
  rw [headFailed_kind]; decide

theorem getD_mapIdx (l : List Task) (f : Nat → Task → Task) (j : Nat) (hj : j < l.length) :
    (l.mapIdx f).getD j default = f j (l.getD j default) := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_mapIdx, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj]
  rfl

theorem getD_map (l : List Task) (f : Task → Task) (j : Nat) (hj : j < l.length) :
    (l.map f).getD j default = f (l.getD j default) := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_map, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj]
  rfl

/-- The outliner's step, worked by agent `worker`. -/
def work : LineStep := { outliner with agent := "worker" }

/-- Task `a` at the outliner, no run again counted, the limit 2, while task `b` holds agent `worker`. -/
def busy0 : State :=
  { issue [planTask [work, implementer] 0, task "b" [work] 1] [run "a" 1 "outliner" 1] with
    rerunFreshAfter := 2, runningAgentsKnown := true,
    runningAgents := [{ task := "b", agent := "worker", claimAgent := "LEG-7/outliner", childrenHeld := false }] }

/-- `a`'s outliner failed: the count is 1 and the run again waits for the busy agent, its start not fresh. -/
def waited : State := (step busy0 fails).1

/-- The agent is free. -/
def freed (s : State) : State := { s with runningAgents := [] }

/-- An `agent_available` at generation 3. -/
def avail : Event := NewAgentAvailable 201 3

/-! ## 1. A settle marks a stored wait fresh -/

/-- Every stored agent wait holds a start that begins a new session. -/
def markAll (s : State) : State := { s with agentWaiters := s.agentWaiters.map fun w => { w with start.fresh := true } }

/-- The copy's step, where a settle then marks every stored wait fresh. -/
def launderStep (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventSettle then (markAll (step s e).1, (step s e).2) else step s e

theorem launder_frame : RerunFrame launderStep := by
  intro s e hN
  by_cases he : e.kind = EventSettle
  · rw [show launderStep s e = (markAll (step s e).1, (step s e).2) from ite_eq_left he]
    exact rerun_frame s e hN
  · rw [show launderStep s e = step s e from ite_eq_right he]
    exact rerun_frame s e hN

theorem launder_whole : RerunFrame launderStep ∧ RerunHeadFailed launderStep ∧ RerunRule returnWork ∧
    RejoinRule rejoinAttester :=
  ⟨launder_frame, headFailed_of fun _ at_ hf => ite_eq_right (not_settle at_ hf), rerun_rule, rejoin_rule⟩

/-- info: 'Workflow.Faults.ReviewRerunRecheck.launder_whole' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms launder_whole

/-- The control: after `a`'s first failure its wait holds a start that is not fresh. After a settle and the free
agent, the copy starts `a` not fresh; after `launderStep`'s settle, the copy's own `agent_available` starts `a` fresh,
at the count 1 of the limit 2. -/
theorem launder_control :
    (waited.tasks.getD 0 default).reruns = 1 ∧
    waited.agentWaiters.map (fun w => (w.task, w.start.fresh)) = [("a", false)] ∧
    (step (freed (step waited settleNow).1) avail).2.countP (freshStart "a") = 0 ∧
    (step (freed (step waited settleNow).1) avail).2.countP (staleStart "a") = 1 ∧
    (step (freed (launderStep waited settleNow).1) avail).2.countP (freshStart "a") = 1 ∧
    ((step (freed (launderStep waited settleNow).1) avail).1.tasks.getD 0 default).reruns = 1 := by
  decide +kernel

/-! ## 2. A settle writes a count to 0 that it does not move -/

instance (t : Task) : Decidable (SettleTakes t) := by unfold SettleTakes; infer_instance

/-- The count of every task `SettleTakes` names in `s` written to 0. -/
def zeroTakes (s : State) (l : List Task) : List Task :=
  l.mapIdx fun j u => if SettleTakes (s.tasks.getD j default) then { u with reruns := 0 } else u

/-- The copy's step, where a settle then writes those counts to 0. -/
def zeroStep (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventSettle then ({ (step s e).1 with tasks := zeroTakes s (step s e).1.tasks }, (step s e).2)
  else step s e

theorem zero_frame : RerunFrame zeroStep := by
  intro s e hN
  obtain ⟨hlen, hc, hf⟩ := rerun_frame s e hN
  by_cases he : e.kind = EventSettle
  · rw [show zeroStep s e = ({ (step s e).1 with tasks := zeroTakes s (step s e).1.tasks }, (step s e).2) from
      ite_eq_left he]
    refine ⟨by simp [zeroTakes, hlen], fun j hj => ?_, hf⟩
    show CountKept s e (s.tasks.getD j default) ((zeroTakes s (step s e).1.tasks).getD j default)
    rw [zeroTakes, getD_mapIdx _ _ _ (by rw [hlen]; exact hj)]
    obtain ⟨hid, hk⟩ := hc j hj
    split
    · exact ⟨hid, Or.inr (Or.inr ⟨rfl, Or.inr (Or.inl ⟨he, by assumption⟩)⟩)⟩
    · exact ⟨hid, hk⟩
  · rw [show zeroStep s e = step s e from ite_eq_right he]
    exact ⟨hlen, hc, hf⟩

theorem zero_whole : RerunFrame zeroStep ∧ RerunHeadFailed zeroStep ∧ RerunRule returnWork ∧
    RejoinRule rejoinAttester :=
  ⟨zero_frame, headFailed_of fun _ at_ hf => ite_eq_right (not_settle at_ hf), rerun_rule, rejoin_rule⟩

/-- info: 'Workflow.Faults.ReviewRerunRecheck.zero_whole' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms zero_whole

/-- Task `a` of the outliner and the tester, at the outliner with one run again counted toward the limit 2; the
issue attests nothing, so the settle rejoins no task. -/
def counting : State := planState [outliner, tester] 1 2

/-- The control: the copy's settle keeps `a` at place 1 with its count 1, and its next run again reaches the limit
and starts fresh; `zeroStep`'s settle leaves `a` at place 1 with the count 0, and the next run again starts no fresh
agent. -/
theorem zero_control :
    SettleTakes (counting.tasks.getD 0 default) ∧
    ((step counting settleNow).1.tasks.getD 0 default).«at» = 1 ∧
    ((step counting settleNow).1.tasks.getD 0 default).reruns = 1 ∧
    ((zeroStep counting settleNow).1.tasks.getD 0 default).«at» = 1 ∧
    ((zeroStep counting settleNow).1.tasks.getD 0 default).reruns = 0 ∧
    (step (step counting settleNow).1 fails).2.countP (freshStart "a") = 1 ∧
    (step (zeroStep counting settleNow).1 fails).2.countP (freshStart "a") = 0 := by
  decide +kernel

/-! ## 3. The retry of an applied failure report counts a run again -/

/-- Task `id`'s count of runs again one more. -/
def bump (id : String) (l : List Task) : List Task :=
  l.map fun u => if u.id = id then { u with reruns := u.reruns + 1 } else u

/-- The copy's step, where a failure report whose key is already applied counts one more run again of its task. -/
def retryCounts (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventReport ∧ e.report.verdict = VerdictFail ∧ (appliedOf s.applied e.report.key).2 = true then
    ({ s with tasks := bump (scopeTask s e.report) s.tasks }, (step s e).2)
  else step s e

theorem retry_frame : RerunFrame retryCounts := by
  intro s e hN
  obtain ⟨hlen, hc, hf⟩ := rerun_frame s e hN
  by_cases he : e.kind = EventReport ∧ e.report.verdict = VerdictFail ∧ (appliedOf s.applied e.report.key).2 = true
  · rw [show retryCounts s e = ({ s with tasks := bump (scopeTask s e.report) s.tasks }, (step s e).2) from
      ite_eq_left he]
    refine ⟨by simp [bump], fun j hj => ?_, hf⟩
    show CountKept s e (s.tasks.getD j default) ((bump (scopeTask s e.report) s.tasks).getD j default)
    rw [bump, getD_map _ _ _ hj]
    split
    · rename_i hid
      exact ⟨rfl, Or.inr (Or.inl ⟨rfl, rfl, Or.inl ⟨he.1, hid, Or.inl he.2.1⟩⟩)⟩
    · exact ⟨rfl, Or.inl rfl⟩
  · rw [show retryCounts s e = step s e from ite_eq_right he]
    exact ⟨hlen, hc, hf⟩

theorem retry_whole : RerunFrame retryCounts ∧ RerunHeadFailed retryCounts ∧ RerunRule returnWork ∧
    RejoinRule rejoinAttester :=
  ⟨retry_frame, headFailed_of fun _ at_ hf => ite_eq_right fun h => absurd h.1 (by rw [headFailed_kind]; decide),
    rerun_rule, rejoin_rule⟩

/-- info: 'Workflow.Faults.ReviewRerunRecheck.retry_whole' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retry_whole

/-- `a`'s outliner failed once, the limit 2: the count is 1 and the report's key is applied. -/
def retried : State := (step (planState [outliner, implementer] 0 2) fails).1

/-- The outliner's report on the run again (entry 2): its step failed. -/
def failsAgain : Event := NewReport 201 (reportOf "fail2" "outliner" "a" 2 VerdictFail "retry")

/-- The control: the copy answers the retry with nothing, so the next real failure brings the count to the limit
and starts fresh; after `retryCounts`'s retry the count is already 2, and the real run again counts 3 and starts no
fresh agent. -/
theorem retry_control :
    (retried.tasks.getD 0 default).reruns = 1 ∧
    ((step retried fails).1.tasks.getD 0 default).reruns = 1 ∧ (step retried fails).2 = [] ∧
    ((retryCounts retried fails).1.tasks.getD 0 default).reruns = 2 ∧
    ((step (step retried fails).1 failsAgain).1.tasks.getD 0 default).reruns = 2 ∧
    (step (step retried fails).1 failsAgain).2.countP (freshStart "a") = 1 ∧
    ((step (retryCounts retried fails).1 failsAgain).1.tasks.getD 0 default).reruns = 3 ∧
    (step (retryCounts retried fails).1 failsAgain).2.countP (freshStart "a") = 0 := by
  decide

/-! ## 4. A settle tells a worker a rerun notice -/

/-- A `rerun-fresh` notice to the implementer's claim, naming task `a` at place 1. -/
def wrongNotice : Effect :=
  { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := "LEG-7/implementer", kind := NoticeRerunFresh, task := "a", place := 1 } }

/-- The copy's step, where a settle also emits `wrongNotice`. -/
def noticeStep (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventSettle then ((step s e).1, (step s e).2 ++ [wrongNotice]) else step s e

theorem notice_frame : RerunFrame noticeStep := by
  intro s e hN
  obtain ⟨hlen, hc, hf⟩ := rerun_frame s e hN
  by_cases he : e.kind = EventSettle
  · rw [show noticeStep s e = ((step s e).1, (step s e).2 ++ [wrongNotice]) from ite_eq_left he]
    refine ⟨hlen, hc, fun x hx hs => ?_⟩
    rcases List.mem_append.mp hx with hx | hx
    · exact hf x hx hs
    · rw [List.mem_singleton.mp hx] at hs
      exact absurd hs (by decide)
  · rw [show noticeStep s e = step s e from ite_eq_right he]
    exact ⟨hlen, hc, hf⟩

theorem notice_whole : RerunFrame noticeStep ∧ RerunHeadFailed noticeStep ∧ RerunRule returnWork ∧
    RejoinRule rejoinAttester :=
  ⟨notice_frame, headFailed_of fun _ at_ hf => ite_eq_right (not_settle at_ hf), rerun_rule, rejoin_rule⟩

/-- info: 'Workflow.Faults.ReviewRerunRecheck.notice_whole' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms notice_whole

/-- The control: the copy's settle tells no rerun notice; `noticeStep`'s tells the implementer one. -/
theorem notice_control :
    (step counting settleNow).2.countP isRerunNotice = 0 ∧
    (noticeStep counting settleNow).2.countP (fun e => isNoticeOf NoticeRerunFresh e && e.notice.to == "LEG-7/implementer")
      = 1 := by
  decide +kernel

end Workflow.Faults.ReviewRerunRecheck
