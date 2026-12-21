import Cores.ProgressLine.Workflow.ProgressSettle
import Cores.ProgressLine.Workflow.C5

namespace ProgressLine
open _root_.Workflow

/-!
# A delivery, a hand-off and a pull request keep the invariant within a fact

INFRA-6532. `EventKeeps step k` (`Progress.lean`) for three kinds of core event, each reduced to what a move keeps
(`ProgressEntry`); `ProgressEventsWhole.lean` instantiates them.

- `EventDelivered` (`Step.lean:973-975`): the delivered owe closes; its task's run is open (`EventOK`), so an idle task
  it covered keeps its open run (`eventKeeps_delivered`).
- `EventAwaitAgent` (`awaitAgent`, `Step.lean:783-810`): the hand-off names a task that stands at its place running,
  waiting for nothing or for its agent, at a step that is no merge (`StartMatches`). Where the loop meets a valid held
  start of the task at its place in the generation, nothing changes, and that held start is the task's own: its
  validity reads the task waiting for its agent there, and no children hold it (`NoHolds`). Otherwise, where the agent
  is free, the hand-off ends the task's wait (LEGION's rule of 2026-12-18 08:34Z for #10082, which fixed the finding
  this proof made, planted as `Faults/HandOffKeepsWait.lean` and `Faults/OwedKeepsWait.lean`): an owe of the start
  stands (only the wait ends, the owe carried) or the start is entered as the release of a wait enters it
  (`enterReady`); where the agent is busy, the task waits for it on the held start `waitAgent` puts. Its start is
  dropped from the starts the fact owes (`awaitAgent_keeps_of`). No exclusion is read.
- `EventPullRequest` (`pullRequestEvent`, `Step.lean`): the event carries the pull request the fact's write left
  (`EventOK`), so only what it moves changes what the invariant reads; at a task that stands at its merge it may carry
  rule 2's answer instead, a new own pull request (open) or one merged into the issue's base. At a task that stands at
  its merge, rule 2 (`atMergePull`, LEGION 2026-12-18 23:44Z): the end of its open merge run where its pull request
  merged into the issue's base drops that run, and the task, idle there, is carried by that merge
  (`endMergeRun_keeps`); the tell of its merger; or the start of the merger on it, entered as any entry
  (`atMergePull_keeps`). A new pull request touches only the history of the one task that merges (`OneMerge`), which
  `atMergePull` leaves carried, entered or not idle (`atMergePull_keeps_new`). At a task that stands implementing, the
  move on (`moveOn`) and the tell of another head (`eventKeeps_pullRequest_of`).
-/

namespace Workflow.ProgressEvents

open Workflow Progress ProgressEntry ProgressSettle

set_option linter.unusedSimpArgs false

/-! ## A delivery -/

theorem step_delivered {s : State} {e : Event} (hk : e.kind = EventDelivered) :
    step s e = ((closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered).s,
      (closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered).effects) := by sorry

/-- **A delivery keeps the invariant within a fact**: the owe it closes is of a task whose run is open (`EventOK`). -/
theorem eventKeeps_delivered : EventKeeps step EventDelivered := by sorry

/-! ## A hand-off -/

/-- With distinct ids, the task of an id `taskIndex` finds is every task of that id. -/
theorem task_of_id {s : State} (hN : (s.tasks.map (·.id)).Nodup) {id : String} {ti : Nat}
    (hti : taskIndex s.tasks id = (ti, true)) {u : Task} (hu : u ∈ s.tasks) (hid : u.id = id) :
    u = s.tasks.getD ti default := by sorry

/-- The state is unchanged: the invariant holds with the handed start dropped from the exemptions, where each task the
hand-off names at its place carries what it must. -/
theorem still_keeps {P : List (String × Int64)} {s : State} {start : Owe} (h : InvAt P s)
    (hc : ∀ t ∈ s.tasks, t.id = start.task → t.«at» = start.place → Carried s t) :
    InvAt (P.filter fun p => !(p.1 == start.task && p.2 == start.place)) s := by sorry

theorem running_ne_passed : TaskRunning ≠ TaskPassed := by sorry

theorem agent_ne_attestation : WaitAgent ≠ WaitAttestation := by sorry

theorem empty_ne_attestation : ("" : String) ≠ WaitAttestation := by sorry

theorem agent_ne_empty : WaitAgent ≠ "" := by sorry

/-- A running task at a step, waiting for its agent on a held start, carries what it must. -/
theorem carried_held {s : State} {t : Task} (hr : t.state = TaskRunning) (hw : t.wait = WaitAgent)
    (hs : (stepAt t t.«at»).2 = true) (hh : ∃ i, HeldStart s t i) : Carried s t := by sorry

/-- A running task at a step that is no merge, waiting for nothing and owed its start, carries what it must. -/
theorem carried_owed {s : State} {t : Task} (hr : t.state = TaskRunning) (hw : t.wait = "")
    (hs : (stepAt t t.«at»).2 = true) (hm : phaseAt t ≠ Merging) (ho : StartOwed s t) : Carried s t := by sorry

/-- A loop with an early return none of whose passes over the list returns hands back nothing. -/
theorem forIn_none {α β γ : Type} (l : List α) (b0 : β) (f : α → Option γ × β → Id (ForInStep (Option γ × β)))
    (hf : ∀ a ∈ l, ∀ b, ∃ b', f a (none, b) = ForInStep.yield (none, b')) :
    (forIn (m := Id) l ((none : Option γ), b0) f).1 = none := by sorry

/-- The stale word of a wait of a task that waits for nothing. -/
theorem invalid_of_idle {s : State} (hN : (s.tasks.map (·.id)).Nodup) {t : Task} (ht : t ∈ s.tasks)
    (hw : t.wait = "") {w : AgentWaiter} (hwt : w.task = t.id) : invalidAgentWait s w ≠ "" := by sorry

/-- **A hand-off keeps the invariant within a fact**, given what the entry of a free start keeps (`enterReady`, after
the hand-off ends the task's wait) and what the wait of a busy one keeps (`waitAgent`). The task may wait for its agent
on no held start of the generation (a wait a re-admission carried): the free branch ends that wait, the busy branch
puts the task's held start, so no exclusion is read. -/
theorem awaitAgent_keeps_of {P : List (String × Int64)} {s : State} {at_ : Core.Time} {start : Owe}
    (h : InvAt P s) (hSM : StartMatches s start)
    (hfree : ∀ (ti : Nat) (step : LineStep), ti < s.tasks.length → (s.tasks.getD ti default).id = start.task →
      (s.tasks.getD ti default).«at» = start.place → (s.tasks.getD ti default).state = TaskRunning →
      stepAt (s.tasks.getD ti default) start.place = (step, true) →
      claimOf s (s.tasks.getD ti default) start.place = start.claim → step.phase ≠ Merging →
      ProgressEntry.Keeps (P.filter fun p => !(p.1 == start.task && p.2 == start.place))
        (enterReady
          { s := { s with tasks := putTask s.tasks ti { s.tasks.getD ti default with wait := "" } }, effects := [],
            «at» := at_ }
          { s.tasks.getD ti default with wait := "" } step start.claim start.movedBack start.report start.reason
          default true start.failed))
    (hbusy : ∀ (ti : Nat) (step : LineStep) (since : Core.Time), ti < s.tasks.length →
      (s.tasks.getD ti default).id = start.task → (s.tasks.getD ti default).«at» = start.place →
      (s.tasks.getD ti default).state = TaskRunning → stepAt (s.tasks.getD ti default) start.place = (step, true) →
      claimOf s (s.tasks.getD ti default) start.place = start.claim → step.phase ≠ Merging →
      ProgressEntry.Keeps (P.filter fun p => !(p.1 == start.task && p.2 == start.place))
        (waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ }
            (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
              o.role == step.role) Core.EntrySuperseded) (s.tasks.getD ti default).id)
          (s.tasks.getD ti default) step start since)) :
    ∃ st : Stepping, awaitAgent s at_ start = (st.s, st.effects) ∧
      ProgressEntry.Keeps (P.filter fun p => !(p.1 == start.task && p.2 == start.place)) st := by sorry

/-- The busy hand-off's withdrawal of the owes and of the occupant keeps the tasks and what `claimOf` reads. -/
theorem moot_forget_fields (st : Stepping) (m : Owed → Bool) (b : Core.Withdrawal) (id : String) :
    (forgetRunningAgent (mootOwed st m b) id).s.tasks = st.s.tasks ∧
      (forgetRunningAgent (mootOwed st m b) id).s.ownArchitect = st.s.ownArchitect ∧
      (mootOwed st m b).s.runningAgents = st.s.runningAgents ∧
      (mootOwed st m b).s.runningAgentsKnown = st.s.runningAgentsKnown := by sorry

/-! ## A pull request -/

theorem step_pullRequest {s : State} {e : Event} (hk : e.kind = EventPullRequest) :
    step s e = pullRequestEvent s e.«at» e.pullRequest := by sorry

/-- A task that stands implementing runs or passed, at a step of its line. -/
theorem standing_implementing {t : Task} (h : standing t = Implementing) :
    (t.state = TaskRunning ∨ t.state = TaskPassed) ∧ (stepAt t t.«at»).2 = true := by sorry

/-- A task that stands at its merge runs or passed, at a merge step of its line. -/
theorem standing_merging {t : Task} (h : standing t = Merging) :
    (t.state = TaskRunning ∨ t.state = TaskPassed) ∧ (stepAt t t.«at»).2 = true ∧
      (stepAt t t.«at»).1.phase = Merging := by sorry

/-- A change of the open runs alone, to a part of them: each idle task outside `P` that an open run carried is carried
in `b` (`IdleCarried`). The contract reads the open runs only through bounds that every open run meets. -/
theorem core_openRuns {P : List (String × Int64)} {a b : State} (h : ProgressEntry.Core P a)
    (hS : ProgressEntry.Same a { b with openRuns := a.openRuns }) (hsub : ∀ r ∈ b.openRuns, r ∈ a.openRuns)
    (htk : b.tasks = a.tasks)
    (hrun : ∀ u ∈ a.tasks, Idle u → (u.id, u.«at») ∉ P → OpenRunAt a u → IdleCarried b u) :
    ProgressEntry.Core P b := by sorry

/-- The drop of the open run `r` keeps the invariant where each idle task of `r`'s task stands at a merge whose pull
request merged into the issue's base (`IdleCarried`'s merge case). -/
theorem dropRun_keeps {P : List (String × Int64)} {E : Stepping} (h : ProgressEntry.Keeps P E) (r : OpenRun)
    (hc : (E.s.tasks.map (·.id)).Nodup → ∀ u ∈ E.s.tasks, Idle u → u.id = r.task →
      phaseAt u = Merging ∧ u.pullState = PullRequestMerged ∧ u.pullMergedIntoIssueBase = true) :
    ProgressEntry.Keeps P { E with s.openRuns := E.s.openRuns.filter (· != r) } := by sorry

theorem grows_endMergeRun (st : Stepping) (r : OpenRun) : ProgressEntry.Grows st (endMergeRun st r) := by sorry

/-- A scalar merged pull request need not be the idle merge task's own pull request. -/
def scalarMergeTask : Task :=
  { (default : Task) with
    id := "merge", state := TaskRunning, «at» := 1,
    line := [{ (default : LineStep) with phase := Merging, role := Merger }],
    pullState := PullRequestOpen }

def scalarMergeState : State :=
  { (default : State) with
    tasks := [scalarMergeTask],
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, mergedIntoIssueBase := true } }

/-- The scalar facts read by the old caller do not imply the merge task's own pull-request facts. -/
theorem endMergeRun_scalar_not_task_cx :
    scalarMergeTask ∈ scalarMergeState.tasks ∧ Idle scalarMergeTask ∧ phaseAt scalarMergeTask = Merging ∧
      scalarMergeState.pullRequest.state = PullRequestMerged ∧
      scalarMergeState.pullRequest.mergedIntoIssueBase = true ∧
      (scalarMergeTask.pullState ≠ PullRequestMerged ∨ scalarMergeTask.pullMergedIntoIssueBase = false) := by sorry

/-- The end of the merge run `r` of the task `T` keeps the invariant where `T`, idle, stands at a merge whose pull
request merged into the issue's base: the owes it withdraws are of `r`'s task, role and entry, whose run is open
(`OwesApart`), and its drop of `r` leaves `T` carried by the merge (`dropRun_keeps`). -/
theorem endMergeRun_keeps {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) {T : Task}
    {r : OpenRun} (hr : openMergeRun st.s T = some r) (hTm : T ∈ st.s.tasks)
    (hT : Idle T → phaseAt T = Merging ∧ T.pullState = PullRequestMerged ∧
      T.pullMergedIntoIssueBase = true) :
    ProgressEntry.Keeps P (endMergeRun st r) := by sorry

/-- Rule 2 at a pull request of a task that stands at its merge (`atMergePull`) keeps the invariant: the end of its open
merge run where the pull request merged into the issue's base (the task, idle, then carried by that merge), the tell
of its merger, or the start of the merger on it, entered as any entry (`enter_keeps`). -/
theorem atMergePull_keeps {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hstand : standing (st.s.tasks.getD ti default) = Merging) (pr : PullRequest)
    (hpr : st.s.pullRequest = pr) :
    ProgressEntry.Keeps P (atMergePull st (st.s.tasks.getD ti default) pr) := by sorry

/-- A task at a merge step merges (`merges`): the step it stands at is a step of its line. -/
theorem merges_of_phaseAt {u : Task} (h : phaseAt u = Merging) : merges u = true := by sorry

/-- `Carried` in a state `b` that keeps the plan's attesting and the held starts, where an idle task meets the merge's
clause and stays carried. -/
theorem carried_with {a b : State} {u : Task} (h : Carried a u) (hat : b.attests = a.attests)
    (hheld : (∃ i, HeldStart a u i) → ∃ i, HeldStart b u i)
    (hidle : Idle u → IdleCarried a u →
      (phaseAt u = Merging → u.pullState = PullRequestMerged →
        u.pullMergedIntoIssueBase = true ∨ b.closeHeld = true) ∧ IdleCarried b u) : Carried b u := by sorry

/-- A write of the state's pull request keeps the invariant where every task at a merge step is exempt: no other task's
history reads the pull request. -/
theorem core_pr {P Q : List (String × Int64)} {a : State} (h : ProgressEntry.Core P a) (pr : PullRequest)
    (hPQ : ∀ x ∈ P, x ∈ Q) (hm : ∀ u ∈ a.tasks, phaseAt u = Merging → (u.id, u.«at») ∈ Q) :
    ProgressEntry.Core Q { a with pullRequest := pr } := by sorry

/-- The end of a merge run writes the owed starts, the counter and the open runs alone. -/
theorem endMergeRun_s (st : Stepping) (r : OpenRun) :
    ∃ ow L ors, (endMergeRun st r).s = { st.s with owed := ow, lastEffect := L, openRuns := ors } := by sorry

/-- Rule 2 at a task that stands at its merge keeps the invariant also where the event carries a pull request the state
does not hold (LEGION 2026-12-18 23:44Z): a new own pull request (open), or one merged into the issue's base. The
write of the pull request touches only the history of the task at its merge, the one task that merges (`OneMerge`);
exempt while `atMergePull` runs, it is then carried: by its open merge run where the tell leaves it, by the merge into
the base where the run ends or no run stands, or it is entered (`enter_keeps`), or it is not idle. -/
theorem atMergePull_keeps_new {P : List (String × Int64)} {s : State} (hI : InvAt P s) {ti : Nat}
    (hi : ti < s.tasks.length) (hstand : standing (s.tasks.getD ti default) = Merging) (pr : PullRequest)
    (hpr : pr.state = PullRequestOpen ∨ pr.state = PullRequestMerged ∧ pr.mergedIntoIssueBase = true)
    (at_ : Core.Time) :
    ProgressEntry.Keeps P
      (atMergePull { s := { s with pullRequest := pr }, effects := [], «at» := at_ } (s.tasks.getD ti default) pr) := by sorry

/-- **A pull request keeps the invariant within a fact**, given what the move on of a task that stands implementing
keeps. The event carries the pull request the fact's write left (`EventOK`), so the state's pull request reads as
before, but at a task that stands at its merge, where it may carry rule 2's answer, a new own pull request or one merged
into the issue's base. At a task at its merge, rule 2 (`atMergePull_keeps`, `atMergePull_keeps_new`); else the move on
(`moveOn`) and the tell of another head (`tellPullRequestAtAnotherHead`) do the rest. -/
theorem eventKeeps_pullRequest_of
    (hmove : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ProgressEntry.Keeps P st → ti < st.s.tasks.length → standing (st.s.tasks.getD ti default) = Implementing →
      ProgressEntry.Keeps P (moveOn st ti c n w)) :
    EventKeeps step EventPullRequest := by sorry

end Workflow.ProgressEvents

end ProgressLine
