import Cores.Workflow.ProgressCloseCx3
import Cores.Workflow.DoneOnly

/-!
# A passed task that implements holds its own current pass at each of its attesting places (`SelfCovered`, INFRA-6532)

`SelfCovered s`: each task of `s` that implements and passed holds, at each attesting place of its line and for each
input its step there reads (for a task that implements, itself: `attestedInputs`, `Attest.lean:118-125`), its own
evidence as `attesterCovered` reads it (`Attest.lean:650-661`): found by `evidenceOf`, of that input's current passed
head (`taskOf`), a pass. The read head is `PassReadHead`'s (`ProgressPassHead.lean`). `ProgressCloseCx.selfStale` and
`ProgressCloseCx3.selfFail` fail it (`selfStale_selfFail_fail`); a current pass keeps it (`selfCovered_control`).

What is proved here:

* every engine write the copy models keeps `SelfCovered`, whatever the write (`write_selfCovered`, over
  `ModelledWrite`: every constructor of `EngineWrite` but the engine's review writes `reviewHandler` and
  `roundSettle`, and `unlisted`, which admits any state); the contract's distinct task ids are all it reads;
* `SelfCovered` is not kept by today's copy and contract: five routes, each from a state that keeps `Inv` and
  `SelfCovered`, by facts that meet `FactActs`, to a state that keeps `Inv`, fails `SelfCovered` and has an open task
  with no next move (`r1_route` … `r5_route`, kernel-checked). Each uses an act or a state the Go never makes, and the
  contract that excludes it is stated below, cited to the Go at daemon-cutover 1f57adef, with the theorem that the route
  breaks it (`rN_excluded`):
  - R1 (the re-admission route of `ProgressCloseCx.cx_ownAttestationStale`'s docstring) and R2 (an own pass of an entry
    above every run of its role): a report whose run is in no run row, or older than the task's own pass: `ReportFresh`.
    On #10082's copy the route's task needs the read of its own head standing at its passed head (main's #9982
    `readStands`), else `returnLacking` returns it as unreadable or its read is due.
  - R3 (an attesting planning step): `AttestingShape`.
  - R4 (the engine's move writes a new passed head): `EngineMoveFields`, the narrowing of `EngineWrite.engineMove` to
    what `record.MoveTask` writes. R4' (the same jump with every field kept) keeps that narrowing: no Go move jumps a
    task forward over a step, and `EngineMovePlace` is the place half of the narrowing that excludes it.
  - R5 (evidence not in key order): `EvidenceSorted`.
* R6: the engine's review handler (`EngineWrite.reviewHandler`, `ReviewHandler.lean`): its approval of a task that
  implements, running at its last step with no own pass at its test place behind it, passes it at its line's end as the
  core's report does (`engineMoveOn`, as the copy's `moveOn`) (`r6_route`), so `write_selfCovered` needs its premise
  that the write is one `ModelledWrite` lists (`round_write_breaks`). No contract excludes R6; the self-cover walk over
  the review writes is t-g1-tb's (INFRA-6532 plan).

What is not proved here: that every core event keeps `SelfCovered` under these contracts. `SelfCovered` alone is not
inductive over the events: a task running past an attesting place carries no obligation, and passes later
(`moveOn`, `Step.lean:290-294`) with whatever its evidence holds. The inductive form needs, for every task that
implements and does not merge, its own current pass at each attesting place behind it, and its proof walks every
function of the step with a per-task frame (as `DoneOnlyWalk.lean` does for `KeepsDone`); the report's evidence write
must be shown accepted by `putAttestation` (`ReportFresh`) and found by `evidenceOf` (`EvidenceSorted`).
-/

namespace Workflow
namespace Progress

open Close.Cx
open Stalls (implStep testStep reviewPlain no_move_all)

/-- **The invariant.** Each task that implements and passed holds, at each attesting place of its line and for each
input its step there reads, its own evidence as the coverage reads it: found, of the input's current passed head, a
pass. -/
def SelfCovered (s : State) : Prop :=
  ∀ t ∈ s.tasks, implements t = true → t.state = TaskPassed →
    ∀ k < t.line.length, isStepPlace t (Int64.ofNat (k + 1)) = true →
      ∀ id ∈ attestedInputs s t (Int64.ofNat (k + 1)),
        (evidenceOf s.evidence id t.id (Int64.ofNat (k + 1))).2 = true ∧
          (evidenceOf s.evidence id t.id (Int64.ofNat (k + 1))).1.sourceHead = (taskOf s.tasks id).1.passedHead ∧
          (evidenceOf s.evidence id t.id (Int64.ofNat (k + 1))).1.verdict = VerdictPass

instance (s : State) : Decidable (SelfCovered s) := by unfold SelfCovered; infer_instance

/-! ## The controls -/

/-- `selfStale` (own pass of `a` at `h0`, `a` passed at `h1`) and `selfFail` (own fail of `a` at `h1`) fail it. -/
theorem selfStale_selfFail_fail : ¬ SelfCovered selfStale ∧ ¬ SelfCovered selfFail := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-- The same task with its own current pass keeps it: the check can pass. -/
theorem selfCovered_control :
    SelfCovered { selfStale with evidence := selfStale.evidence.map fun a => { a with sourceHead := "h1" } } := by
  decide +kernel

/-! ## Every engine write keeps it -/

/-- What `SelfCovered` reads of a task. -/
def selfView (t : Task) : String × List String × List LineStep × TaskState × String × Option (List String) :=
  (t.id, t.needs, t.line, t.state, t.passedHead, t.attestationTargets)

theorem shape_of_view {a b : List Task} (h : a.map selfView = b.map selfView) :
    a.map DoneOnly.shape = b.map DoneOnly.shape := by
  have := congrArg (List.map fun v : String × List String × List LineStep × TaskState × String × Option (List String) =>
    (v.1, v.2.1, v.2.2.1, v.2.2.2.2.2)) h
  have e : DoneOnly.shape = fun x : Task => (x.id, x.needs, x.line, x.attestationTargets) := rfl
  rw [e]
  simpa [List.map_map, Function.comp_def, selfView] using this

theorem getD_view {a b : List Task} (h : a.map selfView = b.map selfView) (i : Nat) :
    selfView (a.getD i default) = selfView (b.getD i default) := by
  have h' := congrArg (fun l => l[i]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  rcases ha : a[i]? with _ | x <;> rcases hb : b[i]? with _ | y <;> simp_all

theorem taskOf_view {a b : List Task} (h : a.map selfView = b.map selfView) (id : String) :
    (taskOf a id).1.passedHead = (taskOf b id).1.passedHead := by
  unfold taskOf
  rw [SettleAttest.taskIndex_ids (DoneOnly.ids_of_shape (shape_of_view h)) id]
  generalize taskIndex b id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · rfl
  · have := getD_view h i
    simp only [selfView, Prod.mk.injEq] at this
    exact this.2.2.2.2.1

/-- What a task that implements attests at a place: itself, at an attesting step place not before its last
implementation, on a plan that attests (`Attest.lean:118-125`). -/
theorem attested_impl {s : State} {u : Task} {p : Int64} (himp : implements u = true) :
    attestedInputs s u p = (if !s.attests then [] else if !(stepAt u p).2 || !(stepAt u p).1.attests then []
      else if p < lastImplementation u then [] else [u.id]) := by
  unfold attestedInputs
  rcases stepAt u p with ⟨step, ok⟩
  simp [himp]

/-- `SelfCovered` reads the plan's attests, the evidence and each task's id, needs, line, state and passed head. -/
theorem selfCovered_congr {s s' : State} (ha : s'.attests = s.attests) (he : s'.evidence = s.evidence)
    (hv : s'.tasks.map selfView = s.tasks.map selfView) (h : SelfCovered s) : SelfCovered s' := by
  intro t' ht' himp hp k hk hpl id hid
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem ht'
  have hlen : s'.tasks.length = s.tasks.length := by simpa using congrArg List.length hv
  have hj' : j < s.tasks.length := hlen ▸ hj
  have hvj : selfView s'.tasks[j] = selfView s.tasks[j] := by
    have := getD_view hv j
    simpa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, List.getElem?_eq_getElem hj'] using this
  simp only [selfView, Prod.mk.injEq] at hvj
  obtain ⟨hid', -, hline, hst, -⟩ := hvj
  have hstep : ∀ p, stepAt s'.tasks[j] p = stepAt s.tasks[j] p := fun p => by unfold stepAt; rw [hline]
  have himp' : implements s.tasks[j] = true := by unfold implements at himp ⊢; rw [← hline]; exact himp
  have hpl' : isStepPlace s.tasks[j] (Int64.ofNat (k + 1)) = true := by
    unfold isStepPlace at hpl ⊢; rw [← hstep]; exact hpl
  have hlast : lastImplementation s'.tasks[j] = lastImplementation s.tasks[j] := by
    unfold lastImplementation; rw [hline]
  have hai : attestedInputs s' s'.tasks[j] (Int64.ofNat (k + 1)) =
      attestedInputs s s.tasks[j] (Int64.ofNat (k + 1)) := by
    rw [attested_impl himp, attested_impl himp', ha, hstep, hlast, hid']
  rw [hai] at hid
  obtain ⟨h1, h2, h3⟩ := h s.tasks[j] (List.getElem_mem hj') himp' (hst ▸ hp) k (hline ▸ hk) hpl' id hid
  rw [he, hid', taskOf_view hv id]
  exact ⟨h1, h2, h3⟩

theorem view_set {l : List Task} {i : Nat} {t : Task} (h : selfView t = selfView (l.getD i default)) :
    (l.set i t).map selfView = l.map selfView := by
  refine List.ext_getElem (by simp) fun j h1 h2 => ?_
  simp only [List.getElem_map, List.getElem_set]
  split
  · rename_i hij
    subst hij
    have : l.getD i default = l[i]'(by simpa using h2) := by
      simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (show i < l.length by simpa using h2)]
    rw [h, this]
  · rfl

theorem mem_attested_impl {s : State} {u : Task} {p : Int64} {id : String} (himp : implements u = true)
    (h : id ∈ attestedInputs s u p) : id = u.id := by
  rw [attested_impl himp] at h
  split at h
  · simp at h
  split at h
  · simp at h
  split at h
  · simp at h
  simpa using h

/-- With distinct ids, `taskOf` finds the task of an id at its index. -/
theorem taskOf_self {l : List Task} (hN : (l.map (·.id)).Nodup) {j : Nat} (hj : j < l.length) :
    taskOf l l[j].id = (l[j], true) := by
  have h1 := Rows.taskIndex_nodup hN hj
  have hg : l.getD j default = l[j] := by simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj]
  rw [hg] at h1
  have h2 : (taskIndex l l[j].id).2 = true := by
    rw [C5Frames.taskIndex_eq]
    have : (l.findIdx? fun t => t.id == l[j].id).isSome := by
      rw [List.findIdx?_isSome]
      exact List.any_eq_true.mpr ⟨l[j], List.getElem_mem hj, by simp⟩
    rcases hf : l.findIdx? (fun t => t.id == l[j].id) with _ | k
    · simp [hf] at this
    · simp [hf]
  unfold taskOf
  generalize taskIndex l l[j].id = p at h1 h2
  obtain ⟨a, b⟩ := p
  simp only at h1 h2
  subst h1 h2
  simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj]

/-- A write of one task that keeps its id and is not passed keeps `SelfCovered` where the written state's task ids are
distinct: every other task is kept, and a task that implements attests only itself (`mem_attested_impl`). -/
theorem selfCovered_unpassed {s : State} {i : Nat} {t : Task} (hid : t.id = (s.tasks.getD i default).id)
    (hnp : t.state ≠ TaskPassed) (hN : ((withTask s i t).tasks.map (·.id)).Nodup) (h : SelfCovered s) :
    SelfCovered (withTask s i t) := by
  intro u hu himp hp k hk hpl id hid'
  have hu' : u ∈ (s.tasks.set i t) := hu
  obtain ⟨j, hj, hju⟩ := List.getElem_of_mem hu'
  have hlen : (s.tasks.set i t).length = s.tasks.length := List.length_set ..
  by_cases hij : i = j
  · subst hij
    simp only [List.getElem_set_self] at hju
    exact absurd (hju ▸ hp) hnp
  · have hsj : (s.tasks.set i t)[j] = s.tasks[j]'(hlen ▸ hj) := by
      simp [hij]
    rw [hsj] at hju
    subst hju
    have hidsEq : (s.tasks.set i t).map (·.id) = s.tasks.map (·.id) := by
      refine List.ext_getElem (by simp) fun m h1 h2 => ?_
      simp only [List.getElem_map, List.getElem_set]
      split
      · rename_i him
        subst him
        rw [hid]
        simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h2)]
      · rfl
    have hNs : (s.tasks.map (·.id)).Nodup := hidsEq ▸ hN
    have hj' : j < s.tasks.length := hlen ▸ hj
    have hai : attestedInputs (withTask s i t) s.tasks[j] (Int64.ofNat (k + 1)) =
        attestedInputs s s.tasks[j] (Int64.ofNat (k + 1)) := by
      rw [attested_impl himp, attested_impl himp]
      rfl
    rw [hai] at hid'
    obtain ⟨h1, h2, h3⟩ := h s.tasks[j] (List.getElem_mem hj') himp hp k hk hpl id hid'
    have hidu : id = s.tasks[j].id := mem_attested_impl himp hid'
    subst hidu
    have ht1 : taskOf (s.tasks.set i t) s.tasks[j].id = (s.tasks[j], true) := by
      have := taskOf_self (l := s.tasks.set i t) hN hj
      rw [hsj] at this
      exact this
    have ht2 : taskOf s.tasks s.tasks[j].id = (s.tasks[j], true) := taskOf_self hNs hj'
    refine ⟨h1, ?_, h3⟩
    show (evidenceOf s.evidence _ _ _).1.sourceHead = (taskOf (s.tasks.set i t) _).1.passedHead
    rw [ht1, h2, ht2]

/-- The engine writes the copy models (`Fact.lean`) whose proof of `SelfCovered` is here: every constructor of
`EngineWrite` but the engine's review writes (`reviewHandler`, `roundSettle`: R6, `round_write_breaks`) and `unlisted`
(the writes no constructor models), which admits any state. Each is an engine write (`ModelledWrite.write`). -/
inductive ModelledWrite : State → State → Prop
  | readAnswer (s : State) (i : Nat) (inputs : List Input) (digest compared : String) : i < s.tasks.length →
      Attesting (s.tasks.getD i default) → ReadDue s (s.tasks.getD i default) → ReadAnswerOK s i inputs →
      ModelledWrite s (withTask s i (answeredTask s (s.tasks.getD i default) inputs digest compared))
  | joinAnswer (s : State) (i : Nat) (head : String) (inputs : List Input) :
      (s.tasks.getD i default).wait = WaitJoin →
      ModelledWrite s
        (withTask s i { (s.tasks.getD i default) with wait := "", joinedHead := head, joinedInputs := inputs })
  | startRun (s : State) (r : OpenRun) : r.generation = s.generation →
      (∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place →
        t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
          (phaseAt t = Merging → t.pullState = PullRequestMerged →
            t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true)) →
      ModelledWrite s { s with openRuns := s.openRuns ++ [r] }
  | runEnd (s : State) (r : OpenRun) : r ∈ s.openRuns → RunOver s r →
      ModelledWrite s { s with openRuns := s.openRuns.erase r }
  | gitHub (s : State) (pr : PullRequest) (linked : List PullRequest) (rows : List Row) (tasks : List Task) :
      GitHubWrite s pr rows tasks → ModelledWrite s { s with pullRequest := pr, linked, rows, tasks }
  | snapshot (s : State) (ra : List AgentOccupant) : SnapshotOf s ra →
      ModelledWrite s { s with runningAgents := ra }
  | readmit (s s' : State) : Readmitted s s' → ModelledWrite s s'
  | readmitFresh (s s' : State) : ReadmittedFresh s s' → ModelledWrite s s'
  | firstPlan (s s' : State) : FirstPlan s s' → ModelledWrite s s'
  | runStarted (s s' : State) : RunStarted s s' → ModelledWrite s s'
  | ancestry (s : State) (tasks : List Task) : AncestryWrite s tasks → ModelledWrite s { s with tasks }
  | engineMove (s : State) (i : Nat) (t : Task) : i < s.tasks.length →
      t.id = (s.tasks.getD i default).id → t.line = (s.tasks.getD i default).line →
      (isDone t = true ∧ t.wait = "" ∨ t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true) →
      ModelledWrite s (withTask s i t)
  | wanted (s : State) (out : Bool) : ModelledWrite s { s with outOfWorkflow := out }
  | readyJoin (s : State) (i : Nat) : i < s.tasks.length → Unstarted (s.tasks.getD i default) →
      (∀ n ∈ (s.tasks.getD i default).needs, ∃ u ∈ s.tasks, u.id = n ∧ NeedDone s u) →
      (stepAt (s.tasks.getD i default) 1).2 = true →
      ModelledWrite s (withTask s i (joinWaiting (s.tasks.getD i default)))
  | moved (s : State) (m : Core.Time) : s.movedAt ≤ m → ModelledWrite s { s with movedAt := m }
  | clearHandoff (s : State) (id : String) (rows : List Row) (linked : List PullRequest) :
      HandoffCleared s id rows linked → ModelledWrite s { s with rows, linked }
  | stopTask (s : State) (i : Nat) : i < s.tasks.length → Unstarted (s.tasks.getD i default) →
      ModelledWrite s (withTask s i { (s.tasks.getD i default) with state := TaskHeld, wait := "" })
  | childrenHold (s : State) (i : Nat) (cw : ChildrenWait) (since : Core.Time) (mf : MergeForward) :
      i < s.tasks.length → Unstarted (s.tasks.getD i default) →
      ModelledWrite s (childrenHeld s i cw since mf)

/-- Each modelled write is an engine write. -/
theorem ModelledWrite.write {s s' : State} (h : ModelledWrite s s') : ∃ Q R, EngineWrite s s' Q R := by
  cases h with
  | readAnswer i inputs digest compared h1 h2 h3 h4 => exact ⟨_, _, .readAnswer s i inputs digest compared h1 h2 h3 h4⟩
  | joinAnswer i head inputs h1 => exact ⟨_, _, .joinAnswer s i head inputs h1⟩
  | startRun r h1 h2 => exact ⟨_, _, .startRun s r h1 h2⟩
  | runEnd r h1 h2 => exact ⟨_, _, .runEnd s r h1 h2⟩
  | gitHub pr linked rows tasks h1 => exact ⟨_, _, .gitHub s pr linked rows tasks h1⟩
  | snapshot ra h1 => exact ⟨_, _, .snapshot s ra h1⟩
  | readmit s' h1 => exact ⟨_, _, .readmit s s' h1⟩
  | readmitFresh s' h1 => exact ⟨_, _, .readmitFresh s s' h1⟩
  | firstPlan s' h1 => exact ⟨_, _, .firstPlan s s' h1⟩
  | runStarted s' h1 => exact ⟨_, _, .runStarted s s' h1⟩
  | ancestry tasks h1 => exact ⟨_, _, .ancestry s tasks h1⟩
  | engineMove i t h1 h2 h3 h4 => exact ⟨_, _, .engineMove s i t h1 h2 h3 h4⟩
  | wanted out => exact ⟨_, _, .wanted s out⟩
  | readyJoin i h1 h2 h3 h4 => exact ⟨_, _, .readyJoin s i h1 h2 h3 h4⟩
  | moved m h1 => exact ⟨_, _, .moved s m h1⟩
  | clearHandoff id rows linked h1 => exact ⟨_, _, .clearHandoff s id rows linked h1⟩
  | stopTask i h1 h2 => exact ⟨_, _, .stopTask s i h1 h2⟩
  | childrenHold i cw since mf h1 h2 => exact ⟨_, _, .childrenHold s i cw since mf h1 h2⟩

/-- **Every engine write the copy models keeps `SelfCovered`**, wherever the written state has distinct task ids
(`Contract`): the writes but six keep what it reads (`selfCovered_congr`); a re-admission that does not carry the
plan, the first step's plan and the run's row a first start writes leave no task passed; the engine's move, the stop of
a lost role and the hold on the issue's children each write a task that keeps its id and is not passed (verifying,
done, running, held or awaiting its children), and keep every other task (`selfCovered_unpassed`). The engine's review
writes are outside `ModelledWrite` (`round_write_breaks`), and the unmodelled writes (`unlisted`) admit any state. -/
theorem write_selfCovered {s s' : State} (hw : ModelledWrite s s') (hN : (s'.tasks.map (·.id)).Nodup)
    (h : SelfCovered s) : SelfCovered s' := by
  cases hw with
  | readAnswer i inputs => exact selfCovered_congr (s := s) rfl rfl (view_set (l := s.tasks) (i := i) rfl) h
  | joinAnswer i head inputs => exact selfCovered_congr (s := s) rfl rfl (view_set (l := s.tasks) (i := i) rfl) h
  | startRun => exact h
  | runEnd => exact h
  | gitHub pr linked rows tasks hg =>
    obtain ⟨-, -, -, hl, hk⟩ := hg
    refine selfCovered_congr (s := s) rfl rfl ?_ h
    refine List.ext_getElem (by simp [hl]) fun j h1 h2 => ?_
    have hj : j < tasks.length := by simpa using h1
    have := (hk j hj).1
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj,
      List.getElem?_eq_getElem (show j < s.tasks.length by omega), Option.getD_some] at this
    rw [List.getElem_map, List.getElem_map, this]
    rfl
  | snapshot => exact h
  | readmit s' hr =>
    obtain ⟨-, -, hl, hk, -, he⟩ := hr
    refine selfCovered_congr (s := s) (by rw [he]) (by rw [he]) ?_ h
    refine List.ext_getElem (by simp [hl]) fun j h1 h2 => ?_
    have hj : j < s.tasks.length := by simpa using h2
    have := (hk j hj).1
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj,
      List.getElem?_eq_getElem (show j < s'.tasks.length by omega), Option.getD_some] at this
    rw [List.getElem_map, List.getElem_map, this]
    rfl
  | readmitFresh s' hr =>
    intro t ht _ hp
    rw [(hr.2.2.1 t ht).unstarted.1] at hp
    exact absurd hp (by decide)
  | firstPlan s' hr =>
    intro t ht _ hp
    rw [(hr.2.1 t ht).1.1] at hp
    exact absurd hp (by decide)
  | runStarted s' hr =>
    intro t ht _ hp
    rw [(Writes.runStarted_unstarted hr t ht).1] at hp
    exact absurd hp (by decide)
  | ancestry tasks ha =>
    obtain ⟨hl, hk⟩ := ha
    refine selfCovered_congr (s := s) rfl rfl ?_ h
    refine List.ext_getElem (by simp [hl]) fun j h1 h2 => ?_
    have hj : j < tasks.length := by simpa using h1
    have := (hk j hj).1
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj,
      List.getElem?_eq_getElem (show j < s.tasks.length by omega), Option.getD_some] at this
    rw [List.getElem_map, List.getElem_map, this]
    rfl
  | engineMove i t hi hid hline hst =>
    have hnp : t.state ≠ TaskPassed := by
      rcases hst with ⟨hd, -⟩ | ⟨hr, -⟩
      · intro hp
        simp [isDone, hp, TaskPassed, TaskVerifying, TaskDone] at hd
      · rw [hr]; decide
    exact selfCovered_unpassed hid hnp hN h
  | wanted => exact h
  | readyJoin i => exact selfCovered_congr (s := s) rfl rfl (view_set (l := s.tasks) (i := i) rfl) h
  | moved => exact h
  | clearHandoff => exact h
  | stopTask i => exact selfCovered_unpassed rfl (show TaskHeld ≠ TaskPassed by decide) hN h
  | childrenHold i cw since mf =>
    have hw : SelfCovered (withTask s i { (s.tasks.getD i default) with
        «at» := 1, state := TaskAwaitingChildren, pullMergeForward := mf }) :=
      selfCovered_unpassed rfl (show TaskAwaitingChildren ≠ TaskPassed by decide) hN h
    refine selfCovered_congr ?_ ?_ ?_ hw <;> rfl

/-- A modeled write keeps each waiter's phase. On readmission, a prospective waiter can have
no known phase, or it keeps a phase recorded before the readmission (`WaitersReadAgain`). -/
def WaiterPhaseFromPrior (s s' : State) : Prop :=
  ∀ w ∈ s'.agentWaiters, (∃ v ∈ s.agentWaiters, v.start.phase = w.start.phase) ∨ w.start.phase = ""

theorem write_waiterPhaseFromPrior {s s' : State} (hw : ModelledWrite s s') : WaiterPhaseFromPrior s s' := by
  have hread : WaitersReadAgain s s' → WaiterPhaseFromPrior s s' := fun hr w hw' => (hr w hw').2
  have hs : s'.agentWaiters = s.agentWaiters → WaiterPhaseFromPrior s s' := fun he w hm =>
    Or.inl ⟨w, he ▸ hm, rfl⟩
  cases hw
  case readmit hr =>
    obtain ⟨-, -, -, -, hw', -⟩ := hr
    exact hread hw'
  case readmitFresh hr =>
    obtain ⟨-, -, -, -, -, -, -, -, -, -, hw', -⟩ := hr
    exact hread hw'
  case firstPlan hr =>
    obtain ⟨-, -, he⟩ := hr
    exact hs (congrArg State.agentWaiters he)
  case runStarted hr =>
    obtain ⟨-, -, -, he⟩ := hr
    exact hs (congrArg State.agentWaiters he)
  all_goals exact hs rfl

/-- A real write keeps a merge wait. A planted write that changes the phase does not. -/
theorem write_waiterPhaseFromPrior_merge_control :
    let w : AgentWaiter := { (default : AgentWaiter) with start := { (default : Owe) with phase := Merging } }
    let s : State := { (default : State) with agentWaiters := [w] }
    let next := { s with outOfWorkflow := true }
    let planted := { next with agentWaiters := [{ w with start.phase := Testing }] }
    WaiterPhaseFromPrior s next ∧ ¬ WaiterPhaseFromPrior s planted := by
  refine ⟨write_waiterPhaseFromPrior (ModelledWrite.wanted _ _), ?_⟩
  intro h
  rcases h _ List.mem_cons_self with ⟨v, hv, hp⟩ | hp
  · rw [List.mem_singleton.mp hv] at hp
    exact absurd hp (by decide)
  · exact absurd hp (by decide)

/-! ## The contracts the routes break, each kept by the Go (daemon-cutover 1f57adef, `packages/daemon/internal/`) -/

/-- **Loader contract (the plan's lines), kept by the Go.** A step that attests implements nothing and is a tester's
testing step, a reviewer's reviewing step, or a step of a role that is not Legion's. The loader sets a step's
`Attests` from `record.AttestingStep` (`corerun/workflowcore/line.go:160-178`), which holds only of a step whose role's
type is testing or review and is not the owner's acceptance (`record/attestations.go:17-20`); its `Implements` is the
type implementation (`line.go:174`), so the two exclude each other; a step's phase is its role's (`plan.RunsAs`,
`plan/plan.go:561-568`, through `record.Line`, `record/plan.go:739-741`, and `line.go:172`), and a step's type is its
role's (`record.PlanStep.Type`, `record/plan.go:397-399`): Legion's roles of type testing and review are the tester
(testing), the reviewer (reviewing) and the acceptance (`plan/plan.go:513-519`), and every other role runs as step
and is no name of Legion's (`plan.IsLegionName`, `plan/plan.go:526`). -/
def AttestingShape (s : State) : Prop :=
  ∀ t ∈ s.tasks, ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
    (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
      step.phase = StepPhase ∧ isLegionRole step.role = false)

instance (s : State) : Decidable (AttestingShape s) := by unfold AttestingShape; infer_instance

/-- **Loader contract (the evidence's order), kept by the Go.** The evidence stands in strictly ascending order of its
key (task, attester, position): the loader sorts it so (`corerun/workflowcore/load.go:374-388`), from
`task_attestations`, one row per key, and the core's `putAttestation` keeps the order (`Attest.lean:177-181`). -/
def EvidenceSorted (s : State) : Prop :=
  s.evidence.Pairwise fun a b =>
    ((compare a.task b.task).then ((compare a.attester b.attester).then (compare a.position b.position))) = .lt

instance (s : State) : Decidable (EvidenceSorted s) := by unfold EvidenceSorted; infer_instance

/-- `ReportFresh`'s reading of the task `t` of the state. -/
def ReportFreshAt (s : State) (r : Report) (t : Task) : Prop :=
  t.id = scopeTask s r → t.state = TaskRunning → (stepAt t t.«at»).1.role = r.role →
    (entryRun s.runs t.id t.«at» r.role).2 = true ∧
      ((evidenceOf s.evidence t.id t.id t.«at»).2 = true →
        (evidenceOf s.evidence t.id t.id t.«at»).1.attempt < t.joinAttempt ∨
          (evidenceOf s.evidence t.id t.id t.«at»).1.attempt = t.joinAttempt ∧
            (evidenceOf s.evidence t.id t.id t.«at»).1.entry ≤ (entryRun s.runs t.id t.«at» r.role).1.entry)

instance (s : State) (r : Report) (t : Task) : Decidable (ReportFreshAt s r t) := by
  unfold ReportFreshAt; infer_instance

/-- **Event contract (a report), kept by the Go.** A report of a run (`serving ≠ 0`) whose role is the role of its
task's current step names that step's run: a run row of the generation, no older than the task's own evidence at that
place. Go applies a completion with `serving ≠ 0` only where the claim serves a run of the issue's generation at the
phase its task stands at, for the role of the run the claim works (`api/handoff.go:393-411`, `claimServes`
`:772-798`, the fact `:576-579`), a run the loader reads into `runs` (`corerun/workflowcore/load.go:524-545`). Each
run's entry is raised above every entry of its role (`core/workflow/step.go:434`), whose highest the loader reads over
every run of every generation (`load.go:566-596`); an attestation carries its run's entry and the task's join attempt
(`core/workflow/attest.go:617`), and the attempt only grows (`record/plan.go:1736-1741`). So the task's own evidence at
its place is of an earlier attempt, or of an entry no later than the run that reports now. -/
def ReportFresh (s : State) (r : Report) : Prop :=
  r.serving ≠ 0 → ∀ t ∈ s.tasks, ReportFreshAt s r t

instance (s : State) (r : Report) : Decidable (ReportFresh s r) := by unfold ReportFresh; infer_instance

/-- **The engine's move writes the place, the state and the wait alone (kept by the Go).** Every move of the engine
goes through `Engine.moveTask` (`workflow/line.go:515-540`), which writes the task through `record.MoveTask`
(`record/plan.go:1673-1712`: the place, the state, the stop and hold reasons, `endsStepWait` `:1742-1744`, `endsJoin`
`:1750`) and sets `w.Place, w.State, …, w.Wait = place, state, …, StepWaitNone` (`line.go:533-535`). No Lean task
field mirrors `join_reported` or `join_return_to`; `joinUnqueued` is the loader's reading of a running task waiting for
a join (`corerun/workflowcore/load.go:242-248`), so false once the wait ends; `joinBlocked` is read from the join's
conflicts (`load.go:241`), which no move writes. The narrowing of `EngineWrite.engineMove` this states is the
integrator's (`Fact.lean`). A start from waiting that joins its needs (`line.go:536-544`) leaves a join wait, which
today's `engineMove` already excludes (`t.wait = ""`). -/
def EngineMoveFields (s : State) (i : Nat) (t : Task) : Prop :=
  t = { s.tasks.getD i default with «at» := t.«at», state := t.state, wait := "", joinUnqueued := false }

instance (s : State) (i : Nat) (t : Task) : Decidable (EngineMoveFields s i t) := by
  unfold EngineMoveFields; infer_instance

/-- **The engine's move goes back, or one place on from a step that does not attest (kept by the Go).** The callers of
`Engine.moveTask` that leave a task running at a step: a worker's or architect's move back to an earlier place
(`workflow/engine_backward.go:226`, from `api/architect.go:1670`), the owner's sign-off one place on from its accepting
step (`workflow/engine_acceptance.go:320`), the gate's opening (`workflow/engine_phase_start.go:436`), the start of a
task its needs made ready, from place 0 to its first step (`workflow/tasks.go:96`), and the review's approval one
place on from the reviewing step (`workflow/review.go:1775`), which in Go follows the engine's `approveAttestation`
writing the task's own pass (`review.go:1767-1770`). The engine's review write (`EngineWrite.reviewHandler`,
`roundSettle`) writes that evidence with the move, so the review's approval is not an `engineMove`. -/
def EngineMovePlace (s : State) (i : Nat) (t : Task) : Prop :=
  t.state = TaskRunning → t.«at» ≤ (s.tasks.getD i default).«at» ∨
    t.«at» = (s.tasks.getD i default).«at» + 1 ∧
      (stepAt (s.tasks.getD i default) (s.tasks.getD i default).«at»).1.attests = false

instance (s : State) (i : Nat) (t : Task) : Decidable (EngineMovePlace s i t) := by
  unfold EngineMovePlace; infer_instance

namespace SelfCov

instance (s s' : State) : Decidable (Readmitted s s') := by unfold Readmitted; infer_instance

def rank (_ : String) : Nat := 0

def planStep : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p", attests := true }
def lintStep : LineStep := { (default : LineStep) with phase := StepPhase, role := "lint", claim := "l" }

def testerAt (gen entry : Int64) : Report :=
  { (default : Report) with
    key := s!"test-{entry}", claim := "t", role := Tester, task := "a", generation := gen, serving := gen, entry,
    commit := "h1", verdict := VerdictPass, summary := "pass", body := "{\"test\":2}",
    record := "rec-t2", version := 1, session := "s-t" }

/-! ### R1: the re-admission (a report whose run is in no run row) -/

/-- `a` at its test step again at `h1`, its start owed, its earlier pass at `h0` (entry 1) on record; the read of its
own head `h1` stands (it needs nothing). -/
def r1Task : Task :=
  { (default : Task) with
    id := "a", line := [implStep, testStep], «at» := 2, state := TaskRunning, pass := 1, passedHead := "h1",
    joinedHead := "h1", joinedInputs := [{ key := "head:a", head := "h1" }], readComparedKnown := true }

def r1Old : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "a", position := 2, entry := 1, sourceHead := "h0", readHead := "r0", verdict := VerdictPass,
    report := "rec-t1" }

def r1Pre : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 5, tasks := [r1Task], evidence := [r1Old],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 2, given := true },
             { (default : Run) with task := "a", place := 2, role := Tester, claim := "t", entry := 1, given := true },
             { (default : Run) with task := "a", place := 2, role := Tester, claim := "t", entry := 2, given := true }],
    entries := [{ role := Implementer, entry := 2 }, { role := Tester, entry := 2 }],
    owed := [{ effect := 5, claim := "t", task := "a", place := 2, role := Tester, entry := 2 }] }

def r1Readmitted : State := { r1Pre with generation := 4, runs := [] }

def r1Start : Owe :=
  { (default : Owe) with claim := "t", role := Tester, task := "a", place := 2, phase := Testing, entry := 2 }

def r1Run : OpenRun :=
  { (default : OpenRun) with generation := 4, task := "a", place := 2, role := Tester, claim := "t", entry := 2 }

def r1Acts0 : List Act :=
  [.write r1Readmitted, .event (NewAwaitAgent 150 r1Start), .write { r1Readmitted with openRuns := [r1Run] }]

def r1Mid : State := factOf step r1Pre r1Acts0 160 [] []

def r1Acts1 : List Act := [.event (NewDelivered 200 5), .event (NewReport 210 (testerAt 4 2))]

def r1Out : State := factOf step r1Mid r1Acts1 300 [] []

theorem r1_handOff_noop : step r1Readmitted (NewAwaitAgent 150 r1Start) = (r1Readmitted, []) := by decide +kernel

/-- **R1** (`ProgressCloseCx.cx_ownAttestationStale`'s route): a re-admission drops the runs; the engine opens `a`'s
test run in the new generation with no run row; the tester's report finds no run of its place, so its pass is of
entry 0 and `putAttestation` keeps the older pass at `h0`; `a` passes at `h1` and is stuck. -/
theorem r1_route :
    Inv r1Pre ∧ SelfCovered r1Pre ∧ FactActs step 160 [] [] r1Pre [] r1Acts0 ∧ Inv r1Mid ∧
      FactActs step 300 [] [] r1Mid [] r1Acts1 ∧ Inv r1Out ∧ ¬ SelfCovered r1Out ∧
      ¬ Progressing (fun _ => True) r1Out := by
  refine ⟨by inv_dec rank, by decide +kernel, ?_, by inv_dec rank, ?_, by inv_dec rank, by decide +kernel, ?_⟩
  · refine ⟨trivial, [], [], .readmit _ _ (by decide +kernel), by contract_dec rank,
      by decide +kernel, by decide +kernel, ?_⟩
    refine ⟨trivial, by decide +kernel, by decide +kernel, ?_⟩
    rw [r1_handOff_noop]
    refine ⟨trivial, [], [(r1Run.task, r1Run.place)], .startRun _ r1Run (by decide +kernel) (by decide +kernel),
      by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
    exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩
  · refine ⟨trivial, by decide +kernel, by decide +kernel, trivial, by decide +kernel, by decide +kernel, ?_⟩
    exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩
  · exact not_progressing_of (t := r1Out.tasks.getD 0 default) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (fun hn => no_move_all (s := r1Out) (by decide +kernel) _ hn (by decide +kernel))

/-- R1's report is one the Go never applies: its run is in no run row (`ReportFresh`). -/
theorem r1_excluded : ¬ ReportFresh (step r1Mid (NewDelivered 200 5)).1 (testerAt 4 2) := by decide +kernel

/-! ### R2: an own pass of an entry above every run of its role -/

def r2Old : Attestation := { r1Old with entry := 9 }

def r2Pre : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 5, tasks := [r1Task], evidence := [r2Old],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 2, given := true },
             { (default : Run) with task := "a", place := 2, role := Tester, claim := "t", entry := 2, given := true }],
    entries := [{ role := Implementer, entry := 2 }, { role := Tester, entry := 2 }],
    openRuns := [{ (default : OpenRun) with
      generation := 3, task := "a", place := 2, role := Tester, claim := "t", entry := 2 }] }

def r2Acts : List Act := [.event (NewReport 210 (testerAt 3 2))]

def r2Out : State := factOf step r2Pre r2Acts 300 [] []

/-- **R2**: `a`'s own pass at `h0` is of entry 9, above every run and entry of the tester (2); the tester's pass at
`h1` (entry 2) is lower, so `putAttestation` keeps the old one; `a` passes at `h1` and is stuck. -/
theorem r2_route :
    Inv r2Pre ∧ SelfCovered r2Pre ∧ FactActs step 300 [] [] r2Pre [] r2Acts ∧ Inv r2Out ∧ ¬ SelfCovered r2Out ∧
      ¬ Progressing (fun _ => True) r2Out := by
  refine ⟨by inv_dec rank, by decide +kernel, ?_, by inv_dec rank, by decide +kernel, ?_⟩
  · refine ⟨trivial, by decide +kernel, by decide +kernel, ?_⟩
    exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩
  · exact not_progressing_of (t := r2Out.tasks.getD 0 default) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (fun hn => no_move_all (s := r2Out) (by decide +kernel) _ hn (by decide +kernel))

/-- R2's report is one the Go never applies: its run (entry 2) is older than the task's own pass (entry 9). -/
theorem r2_excluded : ¬ ReportFresh r2Pre (testerAt 3 2) := by decide +kernel

/-- R2's control: where the old pass is of entry 1 the report's pass replaces it. -/
theorem r2_control : ReportFresh { r2Pre with evidence := [r1Old] } (testerAt 3 2) ∧
    SelfCovered (factOf step { r2Pre with evidence := [r1Old] } r2Acts 300 [] []) := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-! ### R3: an attesting planning step -/

def r3Task : Task := { r1Task with line := [implStep, planStep] }

def r3Pre : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 5, tasks := [r3Task],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 2, given := true },
             { (default : Run) with task := "a", place := 2, role := Planner, claim := "p", entry := 2, given := true }],
    entries := [{ role := Implementer, entry := 2 }, { role := Planner, entry := 2 }],
    openRuns := [{ (default : OpenRun) with
      generation := 3, task := "a", place := 2, role := Planner, claim := "p", entry := 2 }] }

def r3Report : Report :=
  { (default : Report) with
    key := "plan-2", claim := "p", role := Planner, task := "a", generation := 3, serving := 3, entry := 2,
    commit := "h1", verdict := VerdictFail, summary := "plan fails", body := "{\"plan\":2}",
    record := "rec-p2", version := 1, session := "s-p" }

def r3Acts : List Act := [.event (NewReport 210 r3Report)]

def r3Out : State := factOf step r3Pre r3Acts 300 [] []

/-- **R3** (`selfFail`'s configuration, with no re-admission): the planner's step attests `a`; its failing report keeps
a fail of `a` at `h1`, and the planning step moves on whatever the verdict (`Step.lean:700-701`); `a` passes at `h1`
holding its own fail, and is stuck. -/
theorem r3_route :
    Inv r3Pre ∧ SelfCovered r3Pre ∧ FactActs step 300 [] [] r3Pre [] r3Acts ∧ Inv r3Out ∧ ¬ SelfCovered r3Out ∧
      ¬ Progressing (fun _ => True) r3Out := by
  refine ⟨by inv_dec rank, by decide +kernel, ?_, by inv_dec rank, by decide +kernel, ?_⟩
  · refine ⟨trivial, by decide +kernel, by decide +kernel, ?_⟩
    exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩
  · exact not_progressing_of (t := r3Out.tasks.getD 0 default) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (fun hn => no_move_all (s := r3Out) (by decide +kernel) _ hn (by decide +kernel))

/-- R3's plan is one the Go never loads: an attesting planning step (`AttestingShape`). -/
theorem r3_excluded : ¬ AttestingShape r3Pre := by decide +kernel

/-! ### R4 and R4': the engine's move of an implementing task past its test -/

def r4Task : Task :=
  { (default : Task) with
    id := "a", line := [implStep, testStep, lintStep], «at» := 1, state := TaskRunning, passedHead := "h0",
    joinedHead := "h0", joinedInputs := [{ key := "head:a", head := "h0" }], readComparedKnown := true }

def r4Pre : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 5, tasks := [r4Task],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 2, given := true }],
    entries := [{ role := Implementer, entry := 2 }, { role := "lint", entry := 3 }],
    openRuns := [{ (default : OpenRun) with
      generation := 3, task := "a", place := 1, role := Implementer, claim := "i", entry := 2 }] }

def lintRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "a", place := 3, role := "lint", claim := "l", entry := 3 }

/-- The lint step's pass at the commit `c`. -/
def lintAt (c : String) : Report :=
  { (default : Report) with
    key := "lint-3", claim := "l", role := "lint", task := "a", generation := 3, serving := 3, entry := 3,
    commit := c, verdict := VerdictPass, summary := "lint passes",
    record := "rec-l3", version := 1, session := "s-l" }

/-- The engine's move of `a` to place 3, its fields `moved` writes; the lint step then passes at `a`'s passed head. -/
def moveActs (moved : Task) : List Act :=
  [.write (withTask r4Pre 0 moved), .write { withTask r4Pre 0 moved with openRuns := r4Pre.openRuns ++ [lintRun] },
   .event (NewReport 210 (lintAt moved.passedHead))]

/-- R4's move: to place 3 at a new passed head `h1`, its own head read at `h1`. -/
def r4Moved : Task :=
  { r4Task with «at» := 3, passedHead := "h1", joinedHead := "h1", joinedInputs := [{ key := "head:a", head := "h1" }] }

/-- R4''s move: to place 3, every field but the place kept. -/
def r4'Moved : Task := { r4Task with «at» := 3 }

theorem moveActs_ok (moved : Task) (hm : EngineWrite r4Pre (withTask r4Pre 0 moved) [("a", 3)] [])
    (hc : Contract (withTask r4Pre 0 moved)) (hc' : Contract { withTask r4Pre 0 moved with
      openRuns := r4Pre.openRuns ++ [lintRun] })
    (hn : NoHolds (withTask r4Pre 0 moved)) (ho : Occupants (withTask r4Pre 0 moved))
    (hl : (lintRun.task, lintRun.place) = ("a", (3 : Int64)))
    (hrun : EngineWrite (withTask r4Pre 0 moved) { withTask r4Pre 0 moved with
      openRuns := r4Pre.openRuns ++ [lintRun] } [] [(lintRun.task, lintRun.place)])
    (hrest : ActsOK step (fun _ _ => True) (CloseOK step 300 [] [])
      { withTask r4Pre 0 moved with openRuns := r4Pre.openRuns ++ [lintRun] } []
      [.event (NewReport 210 (lintAt moved.passedHead))]) :
    FactActs step 300 [] [] r4Pre [] (moveActs moved) := by
  refine ⟨trivial, [("a", 3)], [], hm, hc, hn, ho, ?_⟩
  refine ⟨trivial, [], [(lintRun.task, lintRun.place)], hrun, hc', hn, ho, ?_⟩
  rw [hl]
  exact hrest

def r4Out : State := factOf step r4Pre (moveActs r4Moved) 300 [] []
def r4'Out : State := factOf step r4Pre (moveActs r4'Moved) 300 [] []

/-- **R4**: the engine moves `a` from its implementation step to place 3, past its test step, at a new passed head;
the lint step passes and `a` passes holding no own pass at its test place, and is stuck. -/
theorem r4_route :
    Inv r4Pre ∧ SelfCovered r4Pre ∧ FactActs step 300 [] [] r4Pre [] (moveActs r4Moved) ∧ Inv r4Out ∧
      ¬ SelfCovered r4Out ∧ ¬ Progressing (fun _ => True) r4Out := by
  refine ⟨by inv_dec rank, by decide +kernel, ?_, by inv_dec rank, by decide +kernel, ?_⟩
  · refine moveActs_ok _ (.engineMove r4Pre 0 r4Moved (by decide) rfl rfl (Or.inr ⟨rfl, rfl, by decide +kernel⟩))
      (by contract_dec rank) (by contract_dec rank) (by decide +kernel) (by decide +kernel) rfl
      (.startRun _ lintRun rfl (by decide +kernel)) ?_
    refine ⟨trivial, by decide +kernel, by decide +kernel, ?_⟩
    exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩
  · exact not_progressing_of (t := r4Out.tasks.getD 0 default) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (fun hn => no_move_all (s := r4Out) (by decide +kernel) _ hn (by decide +kernel))

/-- R4's move is one the Go never makes: `record.MoveTask` writes no passed head (`EngineMoveFields`). -/
theorem r4_excluded : ¬ EngineMoveFields r4Pre 0 r4Moved := by decide +kernel

/-- **R4'**: the same jump with every field kept: it keeps `EngineMoveFields`, and still reaches a passed task with no
own pass at its test place, stuck. -/
theorem r4'_route :
    EngineMoveFields r4Pre 0 r4'Moved ∧ FactActs step 300 [] [] r4Pre [] (moveActs r4'Moved) ∧ Inv r4'Out ∧
      ¬ SelfCovered r4'Out ∧ ¬ Progressing (fun _ => True) r4'Out := by
  refine ⟨by decide +kernel, ?_, by inv_dec rank, by decide +kernel, ?_⟩
  · refine moveActs_ok _ (.engineMove r4Pre 0 r4'Moved (by decide) rfl rfl (Or.inr ⟨rfl, rfl, by decide +kernel⟩))
      (by contract_dec rank) (by contract_dec rank) (by decide +kernel) (by decide +kernel) rfl
      (.startRun _ lintRun rfl (by decide +kernel)) ?_
    refine ⟨trivial, by decide +kernel, by decide +kernel, ?_⟩
    exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩
  · exact not_progressing_of (t := r4'Out.tasks.getD 0 default) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (fun hn => no_move_all (s := r4'Out) (by decide +kernel) _ hn (by decide +kernel))

/-- R4''s move is one the Go never makes: no engine move jumps a task forward over a step (`EngineMovePlace`). -/
theorem r4'_excluded : ¬ EngineMovePlace r4Pre 0 r4'Moved := by decide +kernel

/-! ### R5: evidence out of key order -/

/-- A row of a smaller key after `a`'s own pass. -/
def r5Other : Attestation := { (default : Attestation) with task := "0", attester := "0", verdict := VerdictFail }

def r5Pre : State := { r2Pre with evidence := [r1Old, r5Other] }

def r5Out : State := factOf step r5Pre r2Acts 300 [] []

/-- **R5**: the evidence is not in key order; the tester's pass of entry 2 is accepted, but `put`'s binary search
inserts it after the old row, which `evidenceOf`'s first match still finds; `a` passes at `h1` and is stuck. -/
theorem r5_route :
    Inv r5Pre ∧ SelfCovered r5Pre ∧ ReportFresh r5Pre (testerAt 3 2) ∧ FactActs step 300 [] [] r5Pre [] r2Acts ∧
      Inv r5Out ∧ ¬ SelfCovered r5Out ∧ ¬ Progressing (fun _ => True) r5Out := by
  refine ⟨by inv_dec rank, by decide +kernel, by decide +kernel, ?_, by inv_dec rank, by decide +kernel, ?_⟩
  · refine ⟨trivial, by decide +kernel, by decide +kernel, ?_⟩
    exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩
  · exact not_progressing_of (t := r5Out.tasks.getD 0 default) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (fun hn => no_move_all (s := r5Out) (by decide +kernel) _ hn (by decide +kernel))

/-- R5's state is one the Go never loads (`EvidenceSorted`); R1-R4 keep it. -/
theorem r5_excluded : ¬ EvidenceSorted r5Pre ∧ EvidenceSorted r2Pre := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-! ### R6: the review handler's approval passes a task with no own pass behind it -/

/-- `a` implements; it runs at its review, its last step, after its test, at `h1`, with no own pass at its test place;
its review's run is open. -/
def r6Task : Task :=
  { (default : Task) with
    id := "a", line := [implStep, testStep, reviewPlain], «at» := 3, state := TaskRunning, passedHead := "h1",
    joinedHead := "h1", joinedInputs := [{ key := "head:a", head := "h1" }] }

def r6Pre : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 5, tasks := [r6Task],
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, head := "h1", task := "a" },
    runs := [{ (default : Run) with task := "a", place := 3, role := Reviewer, claim := "r", entry := 2, given := true }],
    entries := [{ role := Reviewer, entry := 2 }],
    openRuns := [{ (default : OpenRun) with
      generation := 3, task := "a", place := 3, role := Reviewer, claim := "r", entry := 2 }] }

/-- The reviewer's own approval of `a`'s pull request at `h1`, fresh, deciding, not refused. -/
def r6Approval : ReviewFact :=
  { task := "a", pull := 0, state := DecisionApproved, decides := true, head := "h1", body := "", byApp := true,
    byReviewer := true, answered := true, earlierByTime := false, hasId := true, fresh := true, refusal := "",
    refusalLasts := false, inRound := true, entryStands := true }

/-- The state the engine's review handler leaves (`Workflow.reviewHandler`): its review attests nothing, so the
approval writes no evidence, and the engine's `transition` (`engineMoveOn`) passes `a` at its line's end and marks the
issue moved. -/
def r6Out : State := (Workflow.reviewHandler r6Pre 300 r6Approval).1

/-- **R6**: from `r6Pre`, which keeps the invariant and `SelfCovered` (no task passed), the review handler's write
(`EngineWrite.reviewHandler`, `a` loaded, its review attesting nothing) passes `a`, holding no own pass at its test
place. -/
theorem r6_route :
    Inv r6Pre ∧ SelfCovered r6Pre ∧ EngineWrite r6Pre r6Out (handedOff r6Pre r6Out) [] ∧
      (r6Out.tasks.map (·.id)).Nodup ∧ (r6Out.tasks.getD 0 default).state = TaskPassed ∧ ¬ SelfCovered r6Out :=
  ⟨by inv_dec rank, by decide +kernel,
    .reviewHandler _ _ _ (by decide +kernel),
    by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- Without its premise that the write is one the copy models, `write_selfCovered` is false: R6. -/
theorem round_write_breaks :
    ¬ ∀ (s s' : State) (Q R : List (String × Int64)), EngineWrite s s' Q R → (s'.tasks.map (·.id)).Nodup →
      SelfCovered s → SelfCovered s' := by
  intro h
  obtain ⟨-, hS, hw, hN, -, hn⟩ := r6_route
  exact hn (h _ _ _ _ hw hN hS)

end SelfCov

end Progress
end Workflow

/-- info: 'Workflow.Progress.write_selfCovered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.write_selfCovered
/-- info: 'Workflow.Progress.write_waiterPhaseFromPrior' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.write_waiterPhaseFromPrior
/-- info: 'Workflow.Progress.selfStale_selfFail_fail' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.selfStale_selfFail_fail
/-- info: 'Workflow.Progress.selfCovered_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.selfCovered_control
/-- info: 'Workflow.Progress.SelfCov.r1_route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r1_route
/-- info: 'Workflow.Progress.SelfCov.r1_excluded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r1_excluded
/-- info: 'Workflow.Progress.SelfCov.r2_route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r2_route
/-- info: 'Workflow.Progress.SelfCov.r2_excluded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r2_excluded
/-- info: 'Workflow.Progress.SelfCov.r2_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r2_control
/-- info: 'Workflow.Progress.SelfCov.r3_route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r3_route
/-- info: 'Workflow.Progress.SelfCov.r3_excluded' does not depend on any axioms -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r3_excluded
/-- info: 'Workflow.Progress.SelfCov.r4_route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r4_route
/-- info: 'Workflow.Progress.SelfCov.r4_excluded' depends on axioms: [propext] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r4_excluded
/-- info: 'Workflow.Progress.SelfCov.r4'_route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r4'_route
/-- info: 'Workflow.Progress.SelfCov.r4'_excluded' depends on axioms: [propext] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r4'_excluded
/-- info: 'Workflow.Progress.SelfCov.r5_route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r5_route
/-- info: 'Workflow.Progress.SelfCov.r5_excluded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r5_excluded
/-- info: 'Workflow.Progress.SelfCov.r6_route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r6_route
/-- info: 'Workflow.Progress.SelfCov.round_write_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.round_write_breaks
