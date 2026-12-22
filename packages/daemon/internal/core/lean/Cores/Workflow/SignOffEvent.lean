import Cores.Workflow.SignOffRules
import Cores.Workflow.SettlePasses
import Cores.Workflow.C5Frames

/-!
# The owner's sign-off, an event of the workflow core (INFRA-6532 S4)

Written in the copy first. Today the engine judges the owner's sign-off (`signOffRefusal`,
`workflow/engine.go:3935-3960`) and moves its task (`signOff`, 3809-3851, through `transition` on `TriggerSignOff`).
The copy makes both the core's: the event `sign_off` (`EventSignOff`, the task it names in `Event.signOffTask`, "" for
none, and the commit the owner read in `Event.signOffCommit`) is judged by `signOffReadJudged` (Go's
`signOffReadJudged`: the judgement of the task and its holds, `signOffJudged`, then the head check,
`signOffHeadJudged`) and, where nothing refuses it, writes the acceptance's row with that commit and runs the settle of
the attestations (`settleAttestations`), each of whose rounds runs the owner's sign-off pass. The route calls the same
`step` on a State loaded read-only for its refusal before it writes in Dispatch: one rule, called twice (LEGION's plan,
row 4).

Two statements, over every state whose tasks' ids are distinct:

- `SignOffRefusal`: the refusal, each code exactly when its condition holds, the first in Go's order (`Refused`).
  First the judgement of the task and its holds (`JudgedRefused`): the issue's wait on its open children
  (WAITING_ON_CHILDREN); then the task (`TaskRefused`: a named task of a run with no plan rows, one the plan does not
  hold, one that stands elsewhere, TASK_NOT_AT_PHASE; no named task and none at the acceptance,
  SIGNOFF_OUTSIDE_ACCEPTING naming the issue's standing; no named task and two or more there, TASK_REQUIRED); then
  the task's step waiting for the join of its needs (`JoinRefused`: SIGNOFF_JOIN_WAITING); then the first hold on the
  acceptance (`HoldRefused`: an issue beneath still in the workflow, a root resting on its approval, an open Dispatch
  child). Then, of a task that judgement accepts, the head check (`HeadRefused`): an acceptance that passes no head
  (`signOffHeadOf`), or one that passes a head other than the commit the owner read, SIGNOFF_HEAD_MISMATCH with Go's
  words. A refused sign-off changes nothing but the effect counter and emits its refusal alone: nothing moves.
- `SignOffApplied`: a sign-off nothing refuses (`Accepted`: the judgement accepts its task, and its acceptance passes a
  head, the commit the owner read) writes the acceptance's row with that commit (`signedOffRow`) and is then the
  settle of the attestations (`SettlePasses.AttestationsRepeated`: its round, the owner's sign-off pass and the pass of
  the attestation settle, repeated until a round changes nothing), the rule a `Settle` runs; an acceptance that is the
  task's first step included (Go's `signOff` has no early return).

`judged_of_refused`, `refused_of_judged`, `judged_of_accepted` and `accepted_of_judged` read the judgement as the
statement does, through the readings of `signOffJudged` (`judged_of_judgedRefused`, `judgedRefused_of_judged`,
`judged_of_judgedAccepted`, `judgedAccepted_of_judged`) and of the head check (`headJudged_refused`, `headJudged_none`,
`headJudged_mismatch`, `headJudged_match`); `signOff_refusal` and `signOff_applied` prove the copy's `step` meets both
statements.
-/

namespace Workflow

namespace SignOffEvent

open SignOffRules

/-! ## The judgement, as the statement reads it -/

/-- The tasks that stand at their owner's acceptance (`taskStandingOf`), in task order. -/
def AtAcceptance (s : State) : List Task := s.tasks.filter fun T => taskStandingOf s T == Accepting

/-- A run with no plan rows, as the loader presents it: one task with no id. -/
def NoPlan (s : State) : Prop := ∃ T, s.tasks = [T] ∧ T.id = ""

/-- The refusals of the task (`actScope`, `workflow/scope.go:752-798`), in its order: a named task of a run with no
plan rows; a named task the plan does not hold; a named task that stands elsewhere; no named task and none at the
acceptance (engine.go:3948-3949); no named task and two or more there. -/
def TaskRefused (s : State) (task code words : String) : Prop :=
  task ≠ "" ∧ NoPlan s ∧ code = "TASK_NOT_AT_PHASE" ∧ words = taskOfNoPlanWords s.issue task ∨
  task ≠ "" ∧ ¬ NoPlan s ∧ (∀ T ∈ s.tasks, T.id ≠ task) ∧ code = "TASK_NOT_AT_PHASE" ∧
    words = taskNotAtPhaseWords s.issue task "" Accepting ∨
  task ≠ "" ∧ ¬ NoPlan s ∧ (∃ T ∈ s.tasks, T.id = task ∧ taskStandingOf s T ≠ Accepting ∧
    code = "TASK_NOT_AT_PHASE" ∧ words = taskNotAtPhaseWords s.issue task (taskStandingOf s T) Accepting) ∨
  task = "" ∧ AtAcceptance s = [] ∧ code = "SIGNOFF_OUTSIDE_ACCEPTING" ∧
    words = signOffOutsideWords s.issue (issueStanding s) ∨
  task = "" ∧ 2 ≤ (AtAcceptance s).length ∧ code = "TASK_REQUIRED" ∧
    words = taskRequiredWords s.issue ((AtAcceptance s).map (·.id)) Accepting

/-- The task the sign-off of `task` acts on: a task of the plan at its owner's acceptance, the named one, or, where the
call names none, the one task there. -/
def TaskFound (s : State) (task : String) (T : Task) : Prop :=
  T ∈ s.tasks ∧ taskStandingOf s T = Accepting ∧
    (task ≠ "" ∧ ¬ NoPlan s ∧ T.id = task ∨ task = "" ∧ AtAcceptance s = [T])

/-- The first hold on the acceptance refuses the sign-off of `T` (`acceptanceHeld`, engine.go:3704-3731, in R8's
order), its words naming the issues it holds by and the start a held acceptance goes back to. -/
def HoldRefused (s : State) (T : Task) (code words : String) : Prop :=
  s.beneath ≠ [] ∧ code = signOffChildInWorkflow ∧
    words = signOffHoldWords code s.issue (", ".intercalate s.beneath) (heldAcceptanceBack T) ∨
  s.beneath = [] ∧ s.resting ≠ [] ∧ code = signOffRestingRoot ∧
    words = signOffHoldWords code s.issue (restingNames s.resting) (heldAcceptanceBack T) ∨
  s.beneath = [] ∧ s.resting = [] ∧ s.openChildren ≠ [] ∧ code = signOffChildOpen ∧
    words = signOffHoldWords code s.issue (openChildNames s.openChildren) (heldAcceptanceBack T)

/-- The task's step waits for the join of its needs, which refuses its sign-off (SIGNOFF_JOIN_WAITING, Go's
`signOffJudged`, `core/workflow/signoff.go`; LEGION, 2026-12-19 11:10:53Z), with Go's words. -/
def JoinRefused (s : State) (T : Task) (code words : String) : Prop :=
  T.wait = WaitJoin ∧ code = "SIGNOFF_JOIN_WAITING" ∧ words = signOffJoinWaitingWords T.id s.issue

/-- The judgement of the task and its holds (`signOffJudged`) refuses the owner's sign-off of `task` with `code` and
`words`, the first refusal in Go's order: the issue's wait on its open children, where it stands in awaiting_children
(the start the wait holds is the first task awaiting its children, `waitOwner`); then the task; then the task's wait
for its join; then the hold. -/
def JudgedRefused (s : State) (task code words : String) : Prop :=
  issueStanding s = AwaitingChildren ∧ code = waitingOnChildren ∧
      words = signOffWaitingWords s.issue (waitOwner s) s.openChildren ∨
    issueStanding s ≠ AwaitingChildren ∧
      (TaskRefused s task code words ∨
        ∃ T, TaskFound s task T ∧ (JoinRefused s T code words ∨ T.wait ≠ WaitJoin ∧ HoldRefused s T code words))

/-- Nothing in the judgement of the task and its holds (`signOffJudged`) refuses the owner's sign-off of `task`, which
acts on `T`. -/
def JudgedAccepted (s : State) (task : String) (T : Task) : Prop :=
  issueStanding s ≠ AwaitingChildren ∧ TaskFound s task T ∧ T.wait ≠ WaitJoin ∧ s.beneath = [] ∧ s.resting = [] ∧
    s.openChildren = []

/-- The head check refuses the owner's sign-off of `T` naming the commit `commit` (Go's `signOffReadJudged`): its
acceptance passes no head (`signOffHeadOf`: the acceptance row's commit, else the accepted step's commit or approved
head, else the pull request's head, else, for a task that implements nothing, its joined head), or passes a head that
is not `commit`: SIGNOFF_HEAD_MISMATCH, with Go's words for each. -/
def HeadRefused (s : State) (T : Task) (commit code words : String) : Prop :=
  signOffHeadOf s T = "" ∧ code = signOffHeadMismatch ∧ words = signOffNoHeadWords s.issue ∨
  signOffHeadOf s T ≠ "" ∧ commit ≠ signOffHeadOf s T ∧ code = signOffHeadMismatch ∧
    words = signOffMismatchWords s.issue (signOffHeadOf s T) commit

/-- The owner's sign-off of `task` naming the commit `commit` is refused with `code` and `words`, the first refusal in
Go's order (`signOffReadJudged`): the judgement of the task and its holds (`JudgedRefused`), else, of the task that
judgement accepts, the head check (`HeadRefused`). -/
def Refused (s : State) (task commit code words : String) : Prop :=
  JudgedRefused s task code words ∨ ∃ T, JudgedAccepted s task T ∧ HeadRefused s T commit code words

/-- Nothing refuses the owner's sign-off of `task` naming the commit `commit`, which acts on `T`: the judgement of the
task and its holds accepts `T`, and `T`'s acceptance passes a head, `commit`. -/
def Accepted (s : State) (task commit : String) (T : Task) : Prop :=
  JudgedAccepted s task T ∧ signOffHeadOf s T ≠ "" ∧ commit = signOffHeadOf s T

/-! ## The statements -/

/-- The refusal statement over a step function `f`: at every state whose tasks' ids are distinct and every event of
kind `sign_off`, whatever its other fields, a sign-off `Refused` with `code` and `words` changes nothing but the effect
counter and emits its refusal alone, 409. -/
def SignOffRefusal (f : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event) (code words : String), e.kind = EventSignOff → (s.tasks.map (·.id)).Nodup →
    Refused s e.signOffTask e.signOffCommit code words →
    f s e = ({ s with lastEffect := s.lastEffect + 1 },
      [{ (default : Effect) with id := s.lastEffect + 1, kind := EffectRefuse,
                                 refuse := { status := 409, code, words } }])

/-- The apply statement over a step function `f`: at every state whose tasks' ids are distinct and every event of kind
`sign_off`, a sign-off nothing refuses, of the task `T`, is the settle of the attestations (`AttestationsRepeated`,
whose every round runs the owner's sign-off pass) on the state with the acceptance's row written (`signedOffRow`:
completed at the event's time with the commit the owner read, keeping a completion it holds); an acceptance that is
the task's first step included (Go's `signOff` has no early return). -/
def SignOffApplied (f : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event) (T : Task), e.kind = EventSignOff → (s.tasks.map (·.id)).Nodup →
    Accepted s e.signOffTask e.signOffCommit T →
      ∃ out : Stepping,
        SettlePasses.AttestationsRepeated
          { s := { s with rows := putRow s.rows (signedOffRow s T e.«at» e.signOffCommit) }, effects := [],
            «at» := e.«at» } out ∧
          f s e = (out.s, out.effects)

/-! ## Lists -/

theorem range_filter_map {α : Type} [Inhabited α] (p : α → Bool) :
    ∀ l : List α, ((List.range l.length).filter fun i => p (l.getD i default)).map (fun i => l.getD i default) =
      l.filter p
  | [] => rfl
  | a :: l => by
    have ih := range_filter_map p l
    rw [List.length_cons, List.range_succ_eq_map, List.filter_cons, List.filter_map]
    simp only [List.getD_cons_zero, List.getD_cons_succ, Function.comp_def]
    by_cases hp : p a = true
    · simp only [hp, ↓reduceIte, List.map_cons, List.getD_cons_zero, List.map_map, Function.comp_def,
        List.getD_cons_succ, List.filter_cons_of_pos hp, ih]
    · simp only [hp, Bool.false_eq_true, ↓reduceIte, List.map_map, Function.comp_def, List.getD_cons_succ,
        List.filter_cons_of_neg hp, ih]

theorem range_filter_lt {α : Type} [Inhabited α] (p : α → Bool) (l : List α) {i : Nat}
    (h : i ∈ (List.range l.length).filter fun i => p (l.getD i default)) :
    i < l.length ∧ p (l.getD i default) = true := by
  simp only [List.mem_filter, List.mem_range] at h
  exact h

theorem acceptingTasks_map (s : State) :
    (acceptingTasks s).map (fun i => s.tasks.getD i default) = AtAcceptance s := by
  unfold acceptingTasks AtAcceptance
  exact range_filter_map (fun T => taskStandingOf s T == Accepting) s.tasks

theorem acceptingTasks_mem {s : State} {i : Nat} (h : i ∈ acceptingTasks s) :
    i < s.tasks.length ∧ taskStandingOf s (s.tasks.getD i default) = Accepting := by
  have := range_filter_lt (fun T => taskStandingOf s T == Accepting) s.tasks h
  exact ⟨this.1, beq_iff_eq.mp this.2⟩

theorem getD_mem {l : List Task} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]
  exact List.getElem_mem h

theorem noPlan_iff (s : State) :
    NoPlan s ↔ (s.tasks.length == 1 && (s.tasks.getD 0 default).id == "") = true := by
  unfold NoPlan
  constructor
  · rintro ⟨T, hT, hid⟩
    simp [hT, hid]
  · intro h
    simp only [Bool.and_eq_true, beq_iff_eq] at h
    obtain ⟨T, hT⟩ := List.length_eq_one_iff.mp h.1
    refine ⟨T, hT, ?_⟩
    have := h.2
    rw [hT] at this
    simpa using this

/-- With distinct ids, a task of the list is found by its id, at its own index. -/
theorem taskIndex_mem {l : List Task} (hN : (l.map (·.id)).Nodup) {T : Task} (hT : T ∈ l) :
    (taskIndex l T.id).2 = true ∧ (taskIndex l T.id).1 < l.length ∧ l.getD (taskIndex l T.id).1 default = T := by
  obtain ⟨n, hn, rfl⟩ := List.mem_iff_getElem.mp hT
  have hg : l.getD n default = l[n] := by simp [List.getD_eq_getElem?_getD, hn]
  rw [← hg, C5Frames.taskIndex_nodup hN hn]
  exact ⟨rfl, hn, rfl⟩

/-! ## The task -/

theorem taskOf_named {s : State} {task : String} (ht : task ≠ "") :
    signOffTaskOf s task =
      if (s.tasks.length == 1 && (s.tasks.getD 0 default).id == "") = true then
        .error ("TASK_NOT_AT_PHASE", taskOfNoPlanWords s.issue task)
      else if !(taskIndex s.tasks task).2 then
        .error ("TASK_NOT_AT_PHASE", taskNotAtPhaseWords s.issue task "" Accepting)
      else if taskStandingOf s (s.tasks.getD (taskIndex s.tasks task).1 default) != Accepting then
        .error ("TASK_NOT_AT_PHASE",
          taskNotAtPhaseWords s.issue task (taskStandingOf s (s.tasks.getD (taskIndex s.tasks task).1 default)) Accepting)
      else .ok (taskIndex s.tasks task).1 := by
  have hne : (task != "") = true := by simpa using ht
  simp only [signOffTaskOf, hne, ↓reduceIte]

theorem taskOf_none {s : State} (h : acceptingTasks s = []) :
    signOffTaskOf s "" = .error ("SIGNOFF_OUTSIDE_ACCEPTING", signOffOutsideWords s.issue (issueStanding s)) := by
  simp only [signOffTaskOf, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, h]

theorem taskOf_one {s : State} {i : Nat} (h : acceptingTasks s = [i]) : signOffTaskOf s "" = .ok i := by
  simp only [signOffTaskOf, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, h]

theorem taskOf_many {s : State} {i j : Nat} {rest : List Nat} (h : acceptingTasks s = i :: j :: rest) :
    signOffTaskOf s "" = .error ("TASK_REQUIRED",
      taskRequiredWords s.issue ((i :: j :: rest).map fun i => (s.tasks.getD i default).id) Accepting) := by
  simp only [signOffTaskOf, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, h]

theorem noPlan_bool {s : State} (h : ¬ NoPlan s) :
    (s.tasks.length == 1 && (s.tasks.getD 0 default).id == "") = false :=
  Bool.eq_false_iff.mpr fun e => h ((noPlan_iff s).mpr e)

/-- Every refusal of the task is the copy's: `signOffTaskOf` answers it. -/
theorem taskOf_of_refused {s : State} {task code words : String} (hN : (s.tasks.map (·.id)).Nodup)
    (h : TaskRefused s task code words) : signOffTaskOf s task = .error (code, words) := by
  rcases h with ⟨ht, hnp, rfl, rfl⟩ | ⟨ht, hnp, habs, rfl, rfl⟩ | ⟨ht, hnp, T, hT, hid, hs, rfl, rfl⟩ |
      ⟨rfl, hA, rfl, rfl⟩ | ⟨rfl, hl, rfl, rfl⟩
  · rw [taskOf_named ht]
    simp only [(noPlan_iff s).mp hnp, ↓reduceIte]
  · have hf : (taskIndex s.tasks task).2 = false := by
      cases hc : (taskIndex s.tasks task).2
      · rfl
      · obtain ⟨-, hm, hid⟩ := C5Frames.taskIndex_found hc
        exact absurd hid (habs _ hm)
    rw [taskOf_named ht]
    simp only [noPlan_bool hnp, hf, Bool.not_false, Bool.false_eq_true, ↓reduceIte]
  · obtain ⟨hf, -, hg⟩ := taskIndex_mem hN hT
    rw [hid] at hf hg
    have hs' : (taskStandingOf s T != Accepting) = true := by simpa using hs
    rw [taskOf_named ht]
    simp only [noPlan_bool hnp, hf, Bool.not_true, Bool.false_eq_true, ↓reduceIte, hg, hs']
  · have hA' : acceptingTasks s = [] := by
      rw [← acceptingTasks_map] at hA
      exact List.map_eq_nil_iff.mp hA
    rw [taskOf_none hA']
  · rw [← acceptingTasks_map, List.length_map] at hl
    rcases hA : acceptingTasks s with _ | ⟨i, _ | ⟨j, rest⟩⟩
    · rw [hA] at hl; simp at hl
    · rw [hA] at hl; simp at hl
    · rw [taskOf_many hA, ← acceptingTasks_map, hA, List.map_map]
      rfl

/-- Every task the sign-off acts on is the copy's: `signOffTaskOf` finds it. -/
theorem taskOf_of_found {s : State} {task : String} {T : Task} (hN : (s.tasks.map (·.id)).Nodup)
    (h : TaskFound s task T) :
    ∃ ti, signOffTaskOf s task = .ok ti ∧ ti < s.tasks.length ∧ s.tasks.getD ti default = T := by
  obtain ⟨hT, hs, ⟨ht, hnp, hid⟩ | ⟨rfl, hA⟩⟩ := h
  · obtain ⟨hf, hl, hg⟩ := taskIndex_mem hN hT
    rw [hid] at hf hl hg
    have hs' : (taskStandingOf s T != Accepting) = false := by simp [hs]
    refine ⟨(taskIndex s.tasks task).1, ?_, hl, hg⟩
    rw [taskOf_named ht]
    simp only [noPlan_bool hnp, hf, Bool.not_true, Bool.false_eq_true, ↓reduceIte, hg, hs']
  · rw [← acceptingTasks_map] at hA
    obtain ⟨i, hi, hgi⟩ : ∃ i, acceptingTasks s = [i] ∧ s.tasks.getD i default = T := by
      rcases hc : acceptingTasks s with _ | ⟨i, _ | ⟨j, rest⟩⟩
      · rw [hc] at hA; simp at hA
      · rw [hc] at hA
        simp only [List.map_cons, List.map_nil, List.cons.injEq, and_true] at hA
        exact ⟨i, rfl, hA⟩
      · rw [hc] at hA; simp at hA
    have hm := acceptingTasks_mem (show i ∈ acceptingTasks s by rw [hi]; exact List.mem_singleton_self i)
    exact ⟨i, taskOf_one hi, hm.1, hgi⟩

/-- Whatever `signOffTaskOf` answers, the statement reads it so: a refusal of the task, or the task found. -/
theorem taskOf_cases (s : State) (task : String) :
    (∃ code words, signOffTaskOf s task = .error (code, words) ∧ TaskRefused s task code words) ∨
    (∃ ti, signOffTaskOf s task = .ok ti ∧ ti < s.tasks.length ∧ TaskFound s task (s.tasks.getD ti default)) := by
  by_cases ht : task = ""
  · subst ht
    rcases hA : acceptingTasks s with _ | ⟨i, _ | ⟨j, rest⟩⟩
    · refine Or.inl ⟨_, _, taskOf_none hA, Or.inr (Or.inr (Or.inr (Or.inl ⟨rfl, ?_, rfl, rfl⟩)))⟩
      rw [← acceptingTasks_map, hA, List.map_nil]
    · have hm := acceptingTasks_mem (show i ∈ acceptingTasks s by rw [hA]; exact List.mem_singleton_self i)
      refine Or.inr ⟨i, taskOf_one hA, hm.1, getD_mem hm.1, hm.2, Or.inr ⟨rfl, ?_⟩⟩
      rw [← acceptingTasks_map, hA, List.map_cons, List.map_nil]
    · refine Or.inl ⟨_, _, taskOf_many hA, Or.inr (Or.inr (Or.inr (Or.inr ⟨rfl, ?_, rfl, ?_⟩)))⟩
      · rw [← acceptingTasks_map, hA]
        simp
      · rw [← acceptingTasks_map, hA, List.map_map]
        rfl
  · rw [taskOf_named ht]
    by_cases hnp : NoPlan s
    · simp only [(noPlan_iff s).mp hnp, ↓reduceIte]
      exact Or.inl ⟨_, _, rfl, Or.inl ⟨ht, hnp, rfl, rfl⟩⟩
    simp only [noPlan_bool hnp, Bool.false_eq_true, ↓reduceIte]
    cases hf : (taskIndex s.tasks task).2
    · simp only [Bool.not_false, ↓reduceIte]
      exact Or.inl ⟨_, _, rfl, Or.inr (Or.inl ⟨ht, hnp, C5Frames.taskIndex_absent hf, rfl, rfl⟩)⟩
    · obtain ⟨hl, hm, hid⟩ := C5Frames.taskIndex_found hf
      simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      by_cases hs : taskStandingOf s (s.tasks.getD (taskIndex s.tasks task).1 default) = Accepting
      · have hs' : (taskStandingOf s (s.tasks.getD (taskIndex s.tasks task).1 default) != Accepting) = false := by
          rw [hs]; decide
        simp only [hs', Bool.false_eq_true, ↓reduceIte]
        exact Or.inr ⟨_, rfl, hl, hm, hs, Or.inl ⟨ht, hnp, hid⟩⟩
      · have hs' : (taskStandingOf s (s.tasks.getD (taskIndex s.tasks task).1 default) != Accepting) = true := by
          simpa using hs
        simp only [hs', ↓reduceIte]
        exact Or.inl ⟨_, _, rfl, Or.inr (Or.inr (Or.inl ⟨ht, hnp, _, hm, hid, hs, rfl, rfl⟩))⟩

/-! ## The hold -/

theorem ne_nil_of_isEmpty {α : Type} {l : List α} (h : l.isEmpty = false) : l ≠ [] := fun e => by simp [e] at h

theorem holdOf_cases (s : State) :
    s.beneath ≠ [] ∧ acceptanceHoldOf s = (signOffChildInWorkflow, ", ".intercalate s.beneath, true) ∨
    s.beneath = [] ∧ s.resting ≠ [] ∧ acceptanceHoldOf s = (signOffRestingRoot, restingNames s.resting, true) ∨
    s.beneath = [] ∧ s.resting = [] ∧ s.openChildren ≠ [] ∧
      acceptanceHoldOf s = (signOffChildOpen, openChildNames s.openChildren, true) ∨
    s.beneath = [] ∧ s.resting = [] ∧ s.openChildren = [] ∧ acceptanceHoldOf s = ("", "", false) := by
  unfold acceptanceHoldOf
  cases e1 : s.beneath.isEmpty
  · simp only [Bool.not_false, ↓reduceIte]
    exact Or.inl ⟨ne_nil_of_isEmpty e1, by trivial⟩
  · have h1 := List.isEmpty_iff.mp e1
    cases e2 : s.resting.isEmpty
    · simp only [Bool.not_true, Bool.not_false, Bool.false_eq_true, ↓reduceIte]
      exact Or.inr (Or.inl ⟨h1, ne_nil_of_isEmpty e2, by trivial⟩)
    · have h2 := List.isEmpty_iff.mp e2
      cases e3 : s.openChildren.isEmpty
      · simp only [Bool.not_true, Bool.not_false, Bool.false_eq_true, ↓reduceIte]
        exact Or.inr (Or.inr (Or.inl ⟨h1, h2, ne_nil_of_isEmpty e3, by trivial⟩))
      · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
        exact Or.inr (Or.inr (Or.inr ⟨h1, h2, List.isEmpty_iff.mp e3, by trivial⟩))

theorem holdRefused_of {s : State} {T : Task} (h : (acceptanceHoldOf s).2.2 = true) :
    HoldRefused s T (acceptanceHoldOf s).1
      (signOffHoldWords (acceptanceHoldOf s).1 s.issue (acceptanceHoldOf s).2.1 (heldAcceptanceBack T)) := by
  rcases holdOf_cases s with ⟨h1, he⟩ | ⟨h1, h2, he⟩ | ⟨h1, h2, h3, he⟩ | ⟨-, -, -, he⟩
  · rw [he]; exact Or.inl ⟨h1, rfl, rfl⟩
  · rw [he]; exact Or.inr (Or.inl ⟨h1, h2, rfl, rfl⟩)
  · rw [he]; exact Or.inr (Or.inr ⟨h1, h2, h3, rfl, rfl⟩)
  · rw [he] at h; exact absurd h (by decide)

theorem holdOf_of_refused {s : State} {T : Task} {code words : String} (h : HoldRefused s T code words) :
    (acceptanceHoldOf s).2.2 = true ∧ (acceptanceHoldOf s).1 = code ∧
      signOffHoldWords (acceptanceHoldOf s).1 s.issue (acceptanceHoldOf s).2.1 (heldAcceptanceBack T) = words := by
  rcases holdOf_cases s with ⟨g1, he⟩ | ⟨g1, g2, he⟩ | ⟨g1, g2, g3, he⟩ | ⟨g1, g2, g3, he⟩ <;> rw [he]
  · rcases h with ⟨-, rfl, rfl⟩ | ⟨h1, -⟩ | ⟨h1, -⟩
    · exact ⟨rfl, rfl, rfl⟩
    · exact absurd h1 g1
    · exact absurd h1 g1
  · rcases h with ⟨h1, -⟩ | ⟨-, -, rfl, rfl⟩ | ⟨-, h2, -⟩
    · exact absurd g1 h1
    · exact ⟨rfl, rfl, rfl⟩
    · exact absurd h2 g2
  · rcases h with ⟨h1, -⟩ | ⟨-, h2, -⟩ | ⟨-, -, -, rfl, rfl⟩
    · exact absurd g1 h1
    · exact absurd g2 h2
    · exact ⟨rfl, rfl, rfl⟩
  · rcases h with ⟨h1, -⟩ | ⟨-, h2, -⟩ | ⟨-, -, h3, -⟩
    · exact absurd g1 h1
    · exact absurd g2 h2
    · exact absurd g3 h3

theorem holdOf_free {s : State} (h : (acceptanceHoldOf s).2.2 = false) :
    s.beneath = [] ∧ s.resting = [] ∧ s.openChildren = [] := by
  rcases holdOf_cases s with ⟨-, he⟩ | ⟨-, -, he⟩ | ⟨-, -, -, he⟩ | ⟨g1, g2, g3, -⟩
  · rw [he] at h; exact absurd h (show ¬ (true = false) by decide)
  · rw [he] at h; exact absurd h (show ¬ (true = false) by decide)
  · rw [he] at h; exact absurd h (show ¬ (true = false) by decide)
  · exact ⟨g1, g2, g3⟩

theorem holdOf_none {s : State} (h : s.beneath = [] ∧ s.resting = [] ∧ s.openChildren = []) :
    (acceptanceHoldOf s).2.2 = false := by
  rcases holdOf_cases s with ⟨g1, -⟩ | ⟨-, g2, -⟩ | ⟨-, -, g3, -⟩ | ⟨-, -, -, he⟩
  · exact absurd h.1 g1
  · exact absurd h.2.1 g2
  · exact absurd h.2.2 g3
  · rw [he]

/-! ## The judgement -/

theorem judged_wait {s : State} {task : String} (h : issueStanding s = AwaitingChildren) :
    signOffJudged s task = (waitingOnChildren, signOffWaitingWords s.issue (waitOwner s) s.openChildren, 0) := by
  have h' : (issueStanding s == AwaitingChildren) = true := by simp [h]
  simp only [signOffJudged, h', ↓reduceIte]

theorem judged_error {s : State} {task code words : String} (hw : issueStanding s ≠ AwaitingChildren)
    (h : signOffTaskOf s task = .error (code, words)) : signOffJudged s task = (code, words, 0) := by
  have h' : (issueStanding s == AwaitingChildren) = false := by simpa using hw
  simp only [signOffJudged, h', h, Bool.false_eq_true, ↓reduceIte]

theorem judged_join {s : State} {task : String} {ti : Nat} (hw : issueStanding s ≠ AwaitingChildren)
    (h : signOffTaskOf s task = .ok ti) (hj : (s.tasks.getD ti default).wait = WaitJoin) :
    signOffJudged s task =
      ("SIGNOFF_JOIN_WAITING", signOffJoinWaitingWords (s.tasks.getD ti default).id s.issue, ti) := by
  have h' : (issueStanding s == AwaitingChildren) = false := by simpa using hw
  have hj' : ((s.tasks.getD ti default).wait == WaitJoin) = true := beq_iff_eq.mpr hj
  simp only [signOffJudged, h', h, hj', Bool.false_eq_true, ↓reduceIte]

theorem judged_held {s : State} {task : String} {ti : Nat} (hw : issueStanding s ≠ AwaitingChildren)
    (h : signOffTaskOf s task = .ok ti) (hj : (s.tasks.getD ti default).wait ≠ WaitJoin)
    (hh : (acceptanceHoldOf s).2.2 = true) :
    signOffJudged s task =
      ((acceptanceHoldOf s).1,
        signOffHoldWords (acceptanceHoldOf s).1 s.issue (acceptanceHoldOf s).2.1 (heldAcceptanceBack (s.tasks.getD ti default)),
        ti) := by
  have h' : (issueStanding s == AwaitingChildren) = false := by simpa using hw
  have hj' : ((s.tasks.getD ti default).wait == WaitJoin) = false := by simpa using hj
  simp only [signOffJudged, h', h, hj', hh, Bool.false_eq_true, ↓reduceIte]

theorem judged_free {s : State} {task : String} {ti : Nat} (hw : issueStanding s ≠ AwaitingChildren)
    (h : signOffTaskOf s task = .ok ti) (hj : (s.tasks.getD ti default).wait ≠ WaitJoin)
    (hh : (acceptanceHoldOf s).2.2 = false) :
    signOffJudged s task = ("", "", ti) := by
  have h' : (issueStanding s == AwaitingChildren) = false := by simpa using hw
  have hj' : ((s.tasks.getD ti default).wait == WaitJoin) = false := by simpa using hj
  simp only [signOffJudged, h', h, hj', hh, Bool.false_eq_true, ↓reduceIte]

theorem taskRefused_code {s : State} {task code words : String} (h : TaskRefused s task code words) : code ≠ "" := by
  rcases h with ⟨-, -, rfl, -⟩ | ⟨-, -, -, rfl, -⟩ | ⟨-, -, -, -, -, -, rfl, -⟩ | ⟨-, -, rfl, -⟩ | ⟨-, -, rfl, -⟩ <;>
    decide

theorem holdRefused_code {s : State} {T : Task} {code words : String} (h : HoldRefused s T code words) : code ≠ "" := by
  rcases h with ⟨-, rfl, -⟩ | ⟨-, -, rfl, -⟩ | ⟨-, -, -, rfl, -⟩ <;> decide

theorem judgedRefused_code {s : State} {task code words : String} (h : JudgedRefused s task code words) :
    code ≠ "" := by
  rcases h with ⟨-, rfl, -⟩ | ⟨-, hr | ⟨T, -, ⟨-, rfl, -⟩ | ⟨-, hh⟩⟩⟩
  · decide
  · exact taskRefused_code hr
  · decide
  · exact holdRefused_code hh

/-- A refusal of the judgement of the task and its holds is `signOffJudged`'s: its code and words. -/
theorem judged_of_judgedRefused {s : State} {task code words : String} (hN : (s.tasks.map (·.id)).Nodup)
    (h : JudgedRefused s task code words) :
    (signOffJudged s task).1 = code ∧ (signOffJudged s task).2.1 = words := by
  rcases h with ⟨hw, rfl, rfl⟩ | ⟨hw, hr | ⟨T, hT, ⟨hj, rfl, rfl⟩ | ⟨hj, hh⟩⟩⟩
  · rw [judged_wait hw]
    exact ⟨rfl, rfl⟩
  · rw [judged_error hw (taskOf_of_refused hN hr)]
    exact ⟨rfl, rfl⟩
  · obtain ⟨ti, hti, -, hg⟩ := taskOf_of_found hN hT
    rw [judged_join hw hti (by rw [hg]; exact hj), hg]
    exact ⟨rfl, rfl⟩
  · obtain ⟨ti, hti, -, hg⟩ := taskOf_of_found hN hT
    obtain ⟨h1, h2, h3⟩ := holdOf_of_refused hh
    rw [judged_held hw hti (by rw [hg]; exact hj) h1, hg]
    exact ⟨h2, h3⟩

/-- A sign-off the judgement of the task and its holds accepts is accepted by `signOffJudged`, of its task. -/
theorem judged_of_judgedAccepted {s : State} {task : String} {T : Task} (hN : (s.tasks.map (·.id)).Nodup)
    (h : JudgedAccepted s task T) :
    (signOffJudged s task).1 = "" ∧ (signOffJudged s task).2.2 < s.tasks.length ∧
      s.tasks.getD (signOffJudged s task).2.2 default = T := by
  obtain ⟨hw, hT, hj, h1, h2, h3⟩ := h
  obtain ⟨ti, hti, hl, hg⟩ := taskOf_of_found hN hT
  rw [judged_free hw hti (by rw [hg]; exact hj) (holdOf_none ⟨h1, h2, h3⟩)]
  exact ⟨rfl, hl, hg⟩

/-- A refusal of `signOffJudged` is one the judgement of the task and its holds names. -/
theorem judgedRefused_of_judged {s : State} {task : String} (h : (signOffJudged s task).1 ≠ "") :
    JudgedRefused s task (signOffJudged s task).1 (signOffJudged s task).2.1 := by
  by_cases hw : issueStanding s = AwaitingChildren
  · rw [judged_wait hw]
    exact Or.inl ⟨hw, rfl, rfl⟩
  · rcases taskOf_cases s task with ⟨code, words, he, hr⟩ | ⟨ti, he, -, hf⟩
    · rw [judged_error hw he]
      exact Or.inr ⟨hw, Or.inl hr⟩
    · by_cases hj : (s.tasks.getD ti default).wait = WaitJoin
      · rw [judged_join hw he hj]
        exact Or.inr ⟨hw, Or.inr ⟨_, hf, Or.inl ⟨hj, rfl, rfl⟩⟩⟩
      · cases hh : (acceptanceHoldOf s).2.2
        · rw [judged_free hw he hj hh] at h
          exact absurd rfl h
        · rw [judged_held hw he hj hh]
          exact Or.inr ⟨hw, Or.inr ⟨_, hf, Or.inr ⟨hj, holdRefused_of hh⟩⟩⟩

/-- A `signOffJudged` that refuses nothing accepts a task the judgement of the task and its holds accepts. -/
theorem judgedAccepted_of_judged {s : State} {task : String} (h : (signOffJudged s task).1 = "") :
    (signOffJudged s task).2.2 < s.tasks.length ∧
      JudgedAccepted s task (s.tasks.getD (signOffJudged s task).2.2 default) := by
  by_cases hw : issueStanding s = AwaitingChildren
  · rw [judged_wait hw] at h
    exact absurd h (show waitingOnChildren ≠ "" by decide)
  · rcases taskOf_cases s task with ⟨code, words, he, hr⟩ | ⟨ti, he, hl, hf⟩
    · rw [judged_error hw he] at h
      exact absurd h (taskRefused_code hr)
    · by_cases hj : (s.tasks.getD ti default).wait = WaitJoin
      · rw [judged_join hw he hj] at h
        exact absurd (show ("SIGNOFF_JOIN_WAITING" : String) = "" from h) (by decide)
      · cases hh : (acceptanceHoldOf s).2.2
        · rw [judged_free hw he hj hh]
          obtain ⟨h1, h2, h3⟩ := holdOf_free hh
          exact ⟨hl, hw, hf, hj, h1, h2, h3⟩
        · rw [judged_held hw he hj hh] at h
          exact absurd h (holdRefused_code (holdRefused_of (T := s.tasks.getD ti default) hh))

/-! ## The head check -/

theorem headMismatch_ne : signOffHeadMismatch ≠ "" := by decide

/-- The judgement of a sign-off naming `commit`: the head check after the judgement of the task and its holds. -/
theorem readJudged_eq (s : State) (task commit : String) :
    signOffReadJudged s task commit = signOffHeadJudged s commit (signOffJudged s task) := rfl

/-- A refusal of the judgement of the task and its holds stands: the head check reads nothing. -/
theorem headJudged_refused {s : State} {commit : String} {j : String × String × Nat} (h : j.1 ≠ "") :
    signOffHeadJudged s commit j = j := by
  have h' : (j.1 != "") = true := by simpa using h
  simp only [signOffHeadJudged, h', ↓reduceIte]

/-- An accepted task whose acceptance passes no head: SIGNOFF_HEAD_MISMATCH with the no-head words. -/
theorem headJudged_none {s : State} {commit : String} {j : String × String × Nat} (hj : j.1 = "")
    (hh : signOffHeadOf s (s.tasks.getD j.2.2 default) = "") :
    signOffHeadJudged s commit j = (signOffHeadMismatch, signOffNoHeadWords s.issue, j.2.2) := by
  have h' : (j.1 != "") = false := by simp [hj]
  simp only [signOffHeadJudged, h', hh, Bool.false_eq_true, ↓reduceIte, beq_self_eq_true]

/-- An accepted task whose acceptance passes a head other than `commit`: SIGNOFF_HEAD_MISMATCH with the mismatch
words, naming that head and `commit`. -/
theorem headJudged_mismatch {s : State} {commit : String} {j : String × String × Nat} (hj : j.1 = "")
    (hh : signOffHeadOf s (s.tasks.getD j.2.2 default) ≠ "")
    (hc : commit ≠ signOffHeadOf s (s.tasks.getD j.2.2 default)) :
    signOffHeadJudged s commit j =
      (signOffHeadMismatch, signOffMismatchWords s.issue (signOffHeadOf s (s.tasks.getD j.2.2 default)) commit,
        j.2.2) := by
  have h' : (j.1 != "") = false := by simp [hj]
  have hh' : (signOffHeadOf s (s.tasks.getD j.2.2 default) == "") = false := by simpa using hh
  have hc' : (commit != signOffHeadOf s (s.tasks.getD j.2.2 default)) = true := by simpa using hc
  simp only [signOffHeadJudged, h', hh', hc', Bool.false_eq_true, ↓reduceIte]

/-- An accepted task whose acceptance passes `commit`: accepted, of the same task. -/
theorem headJudged_match {s : State} {commit : String} {j : String × String × Nat} (hj : j.1 = "")
    (hh : signOffHeadOf s (s.tasks.getD j.2.2 default) ≠ "")
    (hc : commit = signOffHeadOf s (s.tasks.getD j.2.2 default)) :
    signOffHeadJudged s commit j = ("", "", j.2.2) := by
  have h' : (j.1 != "") = false := by simp [hj]
  have hh' : (signOffHeadOf s (s.tasks.getD j.2.2 default) == "") = false := by simpa using hh
  have hc' : (commit != signOffHeadOf s (s.tasks.getD j.2.2 default)) = false := by simp [hc]
  simp only [signOffHeadJudged, h', hh', hc', Bool.false_eq_true, ↓reduceIte]

/-! ## The judgement with its head check, as the statement reads it -/

theorem refused_code {s : State} {task commit code words : String} (h : Refused s task commit code words) :
    code ≠ "" := by
  rcases h with hr | ⟨T, -, ⟨-, rfl, -⟩ | ⟨-, -, rfl, -⟩⟩
  · exact judgedRefused_code hr
  · exact headMismatch_ne
  · exact headMismatch_ne

/-- A refusal the statement names is the judgement's: its code and words. -/
theorem judged_of_refused {s : State} {task commit code words : String} (hN : (s.tasks.map (·.id)).Nodup)
    (h : Refused s task commit code words) :
    (signOffReadJudged s task commit).1 = code ∧ (signOffReadJudged s task commit).2.1 = words := by
  rw [readJudged_eq]
  rcases h with hr | ⟨T, hA, hh⟩
  · obtain ⟨h1, h2⟩ := judged_of_judgedRefused hN hr
    have hne : (signOffJudged s task).1 ≠ "" := by rw [h1]; exact judgedRefused_code hr
    rw [headJudged_refused hne]
    exact ⟨h1, h2⟩
  · obtain ⟨h1, -, hg⟩ := judged_of_judgedAccepted hN hA
    rcases hh with ⟨he, rfl, rfl⟩ | ⟨he, hc, rfl, rfl⟩
    · have he' : signOffHeadOf s (s.tasks.getD (signOffJudged s task).2.2 default) = "" := by
        rw [hg]; exact he
      rw [headJudged_none h1 he']
      exact ⟨rfl, rfl⟩
    · have he' : signOffHeadOf s (s.tasks.getD (signOffJudged s task).2.2 default) ≠ "" := by
        rw [hg]; exact he
      have hc' : commit ≠ signOffHeadOf s (s.tasks.getD (signOffJudged s task).2.2 default) := by
        rw [hg]; exact hc
      rw [headJudged_mismatch h1 he' hc', hg]
      exact ⟨rfl, rfl⟩

/-- A sign-off the statement accepts is accepted by the judgement, of its task. -/
theorem judged_of_accepted {s : State} {task commit : String} {T : Task} (hN : (s.tasks.map (·.id)).Nodup)
    (h : Accepted s task commit T) :
    (signOffReadJudged s task commit).1 = "" ∧ (signOffReadJudged s task commit).2.2 < s.tasks.length ∧
      s.tasks.getD (signOffReadJudged s task commit).2.2 default = T := by
  obtain ⟨hA, hh, hc⟩ := h
  obtain ⟨h1, hl, hg⟩ := judged_of_judgedAccepted hN hA
  have hh' : signOffHeadOf s (s.tasks.getD (signOffJudged s task).2.2 default) ≠ "" := by
    rw [hg]; exact hh
  have hc' : commit = signOffHeadOf s (s.tasks.getD (signOffJudged s task).2.2 default) := by
    rw [hg]; exact hc
  rw [readJudged_eq, headJudged_match h1 hh' hc']
  exact ⟨rfl, hl, hg⟩

/-- A refusal of the judgement is one the statement names. -/
theorem refused_of_judged {s : State} {task commit : String} (h : (signOffReadJudged s task commit).1 ≠ "") :
    Refused s task commit (signOffReadJudged s task commit).1 (signOffReadJudged s task commit).2.1 := by
  rw [readJudged_eq] at h ⊢
  by_cases hj : (signOffJudged s task).1 = ""
  · obtain ⟨-, hA⟩ := judgedAccepted_of_judged hj
    by_cases hh : signOffHeadOf s (s.tasks.getD (signOffJudged s task).2.2 default) = ""
    · rw [headJudged_none hj hh]
      exact Or.inr ⟨_, hA, Or.inl ⟨hh, rfl, rfl⟩⟩
    · by_cases hc : commit = signOffHeadOf s (s.tasks.getD (signOffJudged s task).2.2 default)
      · rw [headJudged_match hj hh hc] at h
        exact absurd rfl h
      · rw [headJudged_mismatch hj hh hc]
        exact Or.inr ⟨_, hA, Or.inr ⟨hh, hc, rfl, rfl⟩⟩
  · rw [headJudged_refused hj]
    exact Or.inl (judgedRefused_of_judged hj)

/-- A judgement that refuses nothing accepts a task the statement accepts. -/
theorem accepted_of_judged {s : State} {task commit : String} (h : (signOffReadJudged s task commit).1 = "") :
    (signOffReadJudged s task commit).2.2 < s.tasks.length ∧
      Accepted s task commit (s.tasks.getD (signOffReadJudged s task commit).2.2 default) := by
  rw [readJudged_eq] at h ⊢
  by_cases hj : (signOffJudged s task).1 = ""
  · obtain ⟨hl, hA⟩ := judgedAccepted_of_judged hj
    by_cases hh : signOffHeadOf s (s.tasks.getD (signOffJudged s task).2.2 default) = ""
    · rw [headJudged_none hj hh] at h
      exact absurd h headMismatch_ne
    · by_cases hc : commit = signOffHeadOf s (s.tasks.getD (signOffJudged s task).2.2 default)
      · rw [headJudged_match hj hh hc]
        exact ⟨hl, hA, hh, hc⟩
      · rw [headJudged_mismatch hj hh hc] at h
        exact absurd h headMismatch_ne
  · rw [headJudged_refused hj] at h
    exact absurd h hj

/-- Each refusal names one code and one set of words. -/
theorem refused_unique {s : State} {task commit c w c' w' : String} (hN : (s.tasks.map (·.id)).Nodup)
    (h1 : Refused s task commit c w) (h2 : Refused s task commit c' w') : c = c' ∧ w = w' := by
  obtain ⟨a1, b1⟩ := judged_of_refused hN h1
  obtain ⟨a2, b2⟩ := judged_of_refused hN h2
  exact ⟨a1.symm.trans a2, b1.symm.trans b2⟩

/-- A refused sign-off is not accepted. -/
theorem refused_not_accepted {s : State} {task commit c w : String} {T : Task} (hN : (s.tasks.map (·.id)).Nodup)
    (h1 : Refused s task commit c w) (h2 : Accepted s task commit T) : False := by
  obtain ⟨a1, -⟩ := judged_of_refused hN h1
  obtain ⟨a2, -, -⟩ := judged_of_accepted hN h2
  exact refused_code h1 (a1.symm.trans a2)

/-- Every sign-off is refused or accepted. -/
theorem refused_or_accepted (s : State) (task commit : String) :
    (∃ code words, Refused s task commit code words) ∨ ∃ T, Accepted s task commit T := by
  by_cases h : (signOffReadJudged s task commit).1 = ""
  · exact Or.inr ⟨_, (accepted_of_judged h).2⟩
  · exact Or.inl ⟨_, _, refused_of_judged h⟩

/-! ## The copy meets the statements -/

theorem step_signOff_kind {s : State} {e : Event} (he : e.kind = EventSignOff) :
    step s e = signOff s e.«at» e.signOffTask e.signOffCommit := by
  simp [step, he, EventSignOff, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable,
    EventAwaitAgent, EventSettle, EventSettleStart, EventWorkPoint]

theorem refuse_init (s : State) (t : Core.Time) (status : Int64) (code words : String) :
    refuse { s, effects := [], «at» := t } status code words =
      ({ s with lastEffect := s.lastEffect + 1 },
        [{ (default : Effect) with id := s.lastEffect + 1, kind := EffectRefuse, refuse := { status, code, words } }]) :=
  rfl

/-- The copy's `step` meets the refusal statement. -/
theorem signOff_refusal : SignOffRefusal step := by
  intro s e code words he hN h
  obtain ⟨h1, h2⟩ := judged_of_refused hN h
  have hc' : (code != "") = true := by simpa using refused_code h
  rw [step_signOff_kind he]
  unfold signOff
  simp only [h1, h2, hc', ↓reduceIte]
  exact refuse_init s e.«at» 409 code words

/-- The copy's `step` meets the apply statement. -/
theorem signOff_applied : SignOffApplied step := by
  intro s e T he hN h
  obtain ⟨h1, -, hg⟩ := judged_of_accepted hN h
  rw [step_signOff_kind he]
  unfold signOff
  simp only [h1, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte]
  rw [hg]
  exact ⟨_, SettlePasses.copy_repeated _ hN, rfl⟩

/-- info: 'Workflow.SignOffEvent.judged_of_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms judged_of_refused
/-- info: 'Workflow.SignOffEvent.judged_of_accepted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms judged_of_accepted
/-- info: 'Workflow.SignOffEvent.refused_of_judged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused_of_judged
/-- info: 'Workflow.SignOffEvent.accepted_of_judged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms accepted_of_judged
/-- info: 'Workflow.SignOffEvent.refused_unique' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused_unique
/-- info: 'Workflow.SignOffEvent.refused_not_accepted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused_not_accepted
/-- info: 'Workflow.SignOffEvent.refused_or_accepted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused_or_accepted
/-- info: 'Workflow.SignOffEvent.signOff_refusal' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOff_refusal
/-- info: 'Workflow.SignOffEvent.signOff_applied' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOff_applied

end SignOffEvent

end Workflow
