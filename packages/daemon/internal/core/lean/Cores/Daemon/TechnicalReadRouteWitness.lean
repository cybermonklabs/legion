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

namespace Daemon

open Core

/-- The composed step must give the targeted episode to its workflow before asking for a retry. -/
theorem technical_read_routes_before_retry (l : Limits) (st : WorkflowRouting) (at_ : Time)
    (ref : ID) (issue : String) (kind : ref.kind = "technical_read") (subject : cut ref.subject = (issue, true)) :
    workPoint l st at_ ref =
      give l (core l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode)) (retryWorkEvent at_ ref) := by
  simp [workPoint, Workflow.ObligationTechnicalRead, TechnicalReadBound, kind, subject]

namespace TechnicalReadWitness

open Workflow

private def ref : ID := ⟨"technical_read", "LEG-7/a/2/technical-read", 1⟩

private def pr : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, repo := "acme/widgets", number := 42, head := "h2" }

private def heldReview : State :=
  { (default : State) with
    issue := "LEG-7", lastEffect := 1, pullRequest := pr, technicalReadPull := pr,
    tasks := [{ (default : Task) with
      id := "a", «at» := 2, state := TaskHeld,
      line := [{ (default : LineStep) with phase := Testing, role := Tester },
               { (default : LineStep) with phase := Reviewing, role := Reviewer }] }],
    rows := [{ (default : Row) with
      task := "a", place := 2, role := Reviewer, record := "review", version := 1, completed := 200,
      decision.deferred := ⟨"acme/widgets", 42, "h2", "review", 1, 1⟩ }] }

private def initial : WorkflowState :=
  let (table, _) := stepOpen defaultLimits Table.empty 200 ⟨ref.kind, ref.subject, ref.episode, "", TechnicalReadBound, 0⟩
  { table, issues := [heldReview] }

private def deliverWork (s : WorkflowState) (when_ : Time) :=
  stepWorkflow defaultLimits s (workflowTableEvent (pointEvent when_ ref pointWork))

/-- Holding a review keeps the work point; a replay before the retry is silent. -/
theorem held_review_retries_same_episode :
    let first := deliverWork initial 1800200
    let second := deliverWork first.1 1860200
    first.2 = [ofTable { id := 3, kind := "ask_point", ref, point := pointWork, at_ := 1860200 }] ∧
    deliverWork first.1 1800200 = (first.1, []) ∧
    second.2 = [ofTable { id := 5, kind := "ask_point", ref, point := pointWork, at_ := 1920200 }] ∧
    (find? ref second.1.table.entries).map (fun e => (e.workPoint, e.retryPoint)) = some (1800200, 1920200) := by
  decide +kernel

/-- The resumed review expires the original episode, tells the reviewer place once, and does not retry. -/
theorem resumed_review_expires_same_episode :
    let held := (deliverWork initial 1800200).1
    let running := { heldReview with tasks := heldReview.tasks.map fun t => { t with state := TaskRunning } }
    let after := deliverWork { held with issues := [running] } 1860200
    find? ref after.1.table.entries = none ∧
    after.2.map (fun f => (f.part, f.workflow.notice.kind, f.workflow.notice.role, f.workflow.notice.place)) =
      [(partWorkflow, NoticeReviewStuck, Reviewer, 2)] ∧
    deliverWork after.1 1920200 = (after.1, []) := by
  decide +kernel

private def expiryNoticeEvenOnClean (r : WorkflowState × List WorkflowEffect) :
    WorkflowState × List WorkflowEffect :=
  if r.2.isEmpty then
    let notice : Notice := { (default : Notice) with kind := NoticeReviewStuck }
    let workflow : Effect := { (default : Effect) with kind := EffectNotice, notice }
    (r.1, [{ part := partWorkflow, issue := "LEG-7", table := default, workflow }])
  else r

/-- A clean approval withdraws the wait silently. The same expiry on an undecided review tells. -/
theorem clean_expiry_notice_plant :
    let held := (deliverWork initial 1800200).1
    let running := { heldReview with tasks := heldReview.tasks.map fun t => { t with state := TaskRunning } }
    let clean := { pr with mergeState := MergeStateClean }
    let approved := { running with
      pullRequest := clean, technicalReadPull := clean,
      rows := running.rows.map fun r => { r with decision.state := DecisionApproved, decision.head := "h2" } }
    let quiet := deliverWork { held with issues := [approved] } 1860200
    let stuck := deliverWork { held with issues := [running] } 1860200
    find? ref quiet.1.table.entries = none ∧ quiet.2 = [] ∧
    expiryNoticeEvenOnClean quiet ≠ quiet ∧ expiryNoticeEvenOnClean stuck = stuck := by
  decide +kernel

private def forgetRetry (s : WorkflowState) (when_ : Time) : WorkflowState × List WorkflowEffect :=
  let r := deliverWork s when_
  (r.1, r.2.filter fun f => !(f.part == partTable && f.table.kind == "ask_point" && f.table.ref == ref))

/-- Omitting the retry request leaves a held review without a next work point. The early delivery
control is silent with or without the plant. -/
theorem retry_request_dropped_plant :
    (deliverWork initial 1800200).2 ≠ (forgetRetry initial 1800200).2 ∧
    deliverWork initial 1800199 = forgetRetry initial 1800199 := by
  decide +kernel

end TechnicalReadWitness

end Daemon
