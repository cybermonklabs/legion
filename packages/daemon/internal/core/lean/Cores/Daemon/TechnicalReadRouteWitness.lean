import Cores.Daemon.Workflow

namespace Daemon.TechnicalReadRouteWitness

open Core Workflow

private def ref (task : String) : ID := ⟨"technical_read", "LEG-7/" ++ task ++ "/3/technical-read", 1⟩
private def due : Time := 1800200

private def pull : PullRequest :=
  { (default : PullRequest) with repo := "acme/widgets", number := 42, head := "h2", state := PullRequestOpen }

private def reviewer (task state : String) : Task :=
  { (default : Task) with
    id := task, state, «at» := 3, line :=
      [{ (default : LineStep) with role := Tester, phase := Testing },
       { (default : LineStep) with role := Tester, phase := Testing },
       { (default : LineStep) with role := Reviewer, phase := Reviewing, claim := "rev-" ++ task }] }

private def row (task : String) : Row :=
  { (default : Row) with
    task, place := 3, role := Reviewer, claim := "legacy-reviewer", record := "review", version := 1,
    commit := "h2", completed := 200, decision.deferred := ⟨"acme/widgets", 42, "h2", "review", 1, 1⟩ }

private def issue (task state : String) : State :=
  { (default : State) with
    issue := "LEG-7", owner := "architect", pullRequest := pull, technicalReadPull := pull,
    tasks := [reviewer task state], rows := [row task], lastEffect := 1 }

private def openWait (table : Table) (id : ID) : Table :=
  (stepOpen defaultLimits table 200 ⟨id.kind, id.subject, id.episode, "architect", TechnicalReadBound, 0⟩).1

private def start (s : State) : WorkflowState := ⟨openWait Table.empty (ref "a"), [s]⟩

private def delivery (s : WorkflowState) (id : ID) : WorkflowState × List WorkflowEffect :=
  stepWorkflow defaultLimits s (workflowTableEvent (pointEvent due id pointWork))

private def held : State := issue "a" TaskHeld
private def active : State := issue "a" TaskRunning

private def retryWithoutCore (s : WorkflowState) : List WorkflowEffect :=
  let t := (stepPoint s.table due (ref "a") pointWork).1
  (give defaultLimits ⟨{ s with table := t }, []⟩ (retryWorkEvent due (ref "a"))).effects

/-- Without routing, the table retries a resumed review that should have expired. A held review
needs the same retry with or without its core step. -/
theorem route_omission_plant :
    let live := delivery (start active) (ref "a")
    let heldPoint := delivery (start held) (ref "a")
    find? (ref "a") live.1.table.entries = none ∧
    live.2.map (·.workflow.notice.kind) = [NoticeReviewStuck] ∧
    retryWithoutCore (start active) ≠ live.2 ∧ retryWithoutCore (start held) = heldPoint.2 := by
  decide +kernel

private def checkOwnerInstead (s : WorkflowState) : List WorkflowEffect :=
  let id := ref "a"
  let t := (stepPoint s.table due id pointWork).1
  let routed := core defaultLimits ⟨{ s with table := t }, []⟩ "LEG-7"
    (NewWorkPoint due id.kind id.subject id.episode)
  (give defaultLimits routed (ownerCheckEvent due id)).effects

/-- Checking the owner leaves no retry for a held technical read; the resumed control expires. -/
theorem owner_check_instead_of_retry_plant :
    let waiting := delivery (start held) (ref "a")
    waiting.2.map (fun f => (f.table.kind, f.table.at_)) = [("ask_point", due + 60000)] ∧
    checkOwnerInstead (start held) = [] ∧
    checkOwnerInstead (start active) = (delivery (start active) (ref "a")).2 := by
  decide +kernel

/-- An unrelated issue supplies no pull request to this work point. Supplying its matching row by
mistake instead keeps the episode. The owning issue supplies the same matching row legitimately.
The loader's issue lookup itself is outside the copy. -/
theorem foreign_pull_loader_plant :
    let absent := delivery (start { held with technicalReadPull := default }) (ref "a")
    let matched := delivery (start held) (ref "a")
    find? (ref "a") absent.1.table.entries = none ∧ absent.2 = [] ∧
    (find? (ref "a") matched.1.table.entries).isSome = true ∧ matched.2.length = 1 := by
  decide +kernel

/-- SQL picks the stored site before the event. Reversing the task tie changes that event's key;
when both wait at the same time the Lean route keeps the other task's episode unchanged. -/
theorem reversed_migration_site_plant :
    let s := { active with tasks := [reviewer "a" TaskRunning, reviewer "b" TaskRunning], rows := [row "a", row "b"] }
    let t := openWait (openWait Table.empty (ref "a")) (ref "b")
    let first := delivery ⟨t, [s]⟩ (ref "a")
    let reversed := delivery ⟨t, [s]⟩ (ref "b")
    find? (ref "a") first.1.table.entries = none ∧ find? (ref "b") first.1.table.entries = find? (ref "b") t.entries ∧
    find? (ref "b") reversed.1.table.entries = none ∧ find? (ref "a") reversed.1.table.entries = find? (ref "a") t.entries ∧
    first.2.map (·.workflow.notice.task) = ["a"] ∧ reversed.2.map (·.workflow.notice.task) = ["b"] := by
  decide +kernel

private def useLegacyReviewerTopic (s : State) (effects : List WorkflowEffect) : List WorkflowEffect :=
  effects.map fun f =>
    if f.part == partWorkflow && f.workflow.notice.kind == NoticeReviewStuck then
      { f with workflow.notice.topic := roleTopicPrefix ++ (s.rows.headD default).claim }
    else f

/-- A carried phase row may still name the legacy reviewer. An expiry addresses the reviewer
of the resolved task's line, not the claim the old row stored. -/
theorem generic_reviewer_topic_plant :
    let effects := (delivery (start active) (ref "a")).2
    let waiting := (delivery (start held) (ref "a")).2
    effects.map (·.workflow.notice.topic) = ["notifications.role.rev-a"] ∧
    (useLegacyReviewerTopic active effects).map (·.workflow.notice.topic) = ["notifications.role.legacy-reviewer"] ∧
    useLegacyReviewerTopic active effects ≠ effects ∧ useLegacyReviewerTopic held waiting = waiting := by
  decide +kernel

end Daemon.TechnicalReadRouteWitness
