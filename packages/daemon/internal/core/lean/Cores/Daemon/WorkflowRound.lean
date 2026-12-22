import Cores.Daemon.WorkflowRun
import Cores.Workflow.RoundObligation

/-!
# The round obligation in the composed table

LEGION's decision of 2026-12-19 07:21:25Z on INFRA-6532 spec R7's row "A reviewer's completion leaves a review round
that answers nothing: no task moves, the task runs, waits for nothing and is owed to no one ... | s + 1 minute, the
start limit | the round is answered by a decision at the head, or it comes to wait on GitHub's merge state, which
closes the obligation (a moot close) | the issue's architect". Since c2101c3a the workflow core itself opens, closes
and moots the round obligation, and the composed route gives the table each of them as it gives every Open, Close and
Moot of the core, in the order the core emitted them (Go `core/daemon/workflow.go:86-113` at c2101c3a; the copy's
`core` and `coreEffect`). The core opens it (`Workflow.openRound`, Go `core/workflow/review.go:540-550`: kind `round`,
subject `<issue>/<task>/reviewer/round`, episode the Open's own id, which the task keeps as its `round`, owed by the
issue's owner, its architect, with the start limit); closes it `answered` as the last effect of the reviewer's next
accepted report, after the next round's Open (Go `core/workflow/step.go:293-299`; test
`TestStepRoundObligationReopensBeforeClosing`); and moots it where the round ends (`endRound` at the wait on GitHub or
a decision at the head, `rejoinAttester`). The route's own `roundOpen`, `answerRound` and its scan of the issue state
before and after the step are gone.

This line's table has the alert point (R7, version of 2026-12-19; #10082's head 878283a5, "the alert point replaces the
controller point"): the entry's owner, the architect, is told at its work point, its issue is alerted, to no recipient,
at its alert point, and the entry joins the outage item at its outage point (`Table.lean`, `newEntry`;
P = s/2 + n + 4r). Under the default limits the round's work point is 15 minutes after the completion
(`Limits.workStart`; R7 proposes s + 1 minute) and its deadline 46 min 40 s after it.

- `workflow_round_opens`: an Open of kind `round` of the core's answer, its key above its Highest and the only Open of
  its kind and subject in the answer, opens exactly one entry of its key, made by that step (`MadeBy`), unless the same
  step ends it.
- `workflow_round_ends`: a round entry is gone after a step if and only if the core's answer closes or moots it
  (`RoundEnded`). `workflow_round_report`: every Close of kind `round` of the core's answer is `answered`, at a report
  of the issue's core, of an episode that is not 0 and the round subject of one of the issue's tasks, and its entry is
  gone. With the core's (c) of `RoundObligation.lean`: `workflow_round_github` (the wait on GitHub, a decision at the
  head) and `workflow_round_settle` (a rejoin): where the core's round ends, the entry is gone.
- Its points: `workflow_deadline_met`, `workflow_acts_once`, `workflow_owner_told_at_check`, `workflow_alerted` and
  `workflow_outage_item_holds` read no kind, so they cover kind `round`; `reviewer_gone_told` is a run of it, and
  `next_round_opens_before_outage_ends` the run of the Go test "the next round opens before the prior outage ends"
  (`workflow_round_test.go` at c2101c3a).
-/

namespace Daemon

open Core

/-! ## The statements -/

/-- LEGION 2026-12-19 07:21:25Z, INFRA-6532 spec R7's row "A reviewer's completion leaves a review round that answers
nothing": an Open of kind `round` of the core's answer (since c2101c3a the core's own, `Workflow.openRound`), its key
above the Highest of its kind and subject and the only Open of them in the answer, opens exactly one entry of its key:
made by that step (`MadeBy`: created at the core's step's runner time, owed by its issue's owner, the architect, its work
point that time plus the start limit, R7's deadline and points), the only entry of its key; unless the same step ends
it (`EndedByCore`). Old form, before c2101c3a: over a round effect `f` (`f.kind = EffectRound`) and the key the route
made of it (`roundID`), with the Opens the route took (`taken`). -/
def WorkflowRoundOpens (R : RouteFn) : Prop :=
  ∀ l s e, Inv s.table → ∀ f ∈ answer s e, f.kind = Workflow.EffectOpen → f.open.kind = Workflow.ObligationRound →
    above s.table.highest (openID f.open) = true →
    (answer s e).countP (opensOf f.open.kind f.open.subject) = 1 →
    (∃ x, find? (openID f.open) (R l s e).1.table.entries = some x ∧ MadeBy l s e (openID f.open) x ∧
        (R l s e).1.table.entries.countP (·.id == openID f.open) = 1) ∨
      EndedByCore s e (openID f.open)

/-- How the core's step ends obligation `id` in the route of `e`: a Close of it in the core's answer (for a round, its
`answered` close at the reviewer's next report, c2101c3a `step.go:293-299`), or a Moot of it (the round comes to wait
on GitHub, a decision at the head moves the task out of its round, a rejoin). Old form, before c2101c3a: its first
disjunct was the round close the route made itself at a report whose step cleared the episode (`answeredCloses`). -/
def RoundEnded (s : WorkflowState) (e : WorkflowEvent) (id : ID) : Prop :=
  (∃ f ∈ answer s e, f.kind = Workflow.EffectClose ∧ closeID f.close = id) ∨
    (∃ f ∈ answer s e, f.kind = Workflow.EffectMoot ∧ mootID f.moot = id)

instance (s : WorkflowState) (e : WorkflowEvent) (id : ID) : Decidable (RoundEnded s e id) := by
  unfold RoundEnded; infer_instance

/-- LEGION 2026-12-19 07:21:25Z: a round entry is closed or mooted exactly when the core's step ends its round: it is
gone after the step if and only if the core's answer closes or moots it (`RoundEnded`). -/
def WorkflowRoundEnds (R : RouteFn) : Prop :=
  ∀ l s e, Inv s.table → ∀ id x, find? id s.table.entries = some x → id.kind = "round" →
    (Gone (R l s e).1.table id ↔ RoundEnded s e id)

/-! ## The proofs for `stepWorkflow` -/

/-- A table with `Inv` holds one entry of each identity it holds. -/
theorem countP_id_one {t : Table} (hinv : Inv t) {id : ID} {x : Entry} (hx : find? id t.entries = some x) :
    t.entries.countP (·.id == id) = 1 := by
  have hmem : id ∈ t.entries.map Entry.id := List.mem_map.mpr ⟨x, find?_mem hx, find?_id hx⟩
  have h := List.Nodup.count_of_mem hinv.1 hmem
  rw [List.count_eq_countP, List.countP_map] at h
  exact h

theorem workflow_round_opens : WorkflowRoundOpens stepWorkflow := by
  intro l s e hinv f hf hk _ habove hone
  rcases (workflow_obligation_created l s e).2.2.2.1 hinv f hf hk habove hone with ⟨x, hx, hm⟩ | hend
  · exact Or.inl ⟨x, hx, hm, countP_id_one (workflow_keeps_inv l s e hinv) hx⟩
  · exact Or.inr hend

theorem workflow_round_ends : WorkflowRoundEnds stepWorkflow := by
  intro l s e hinv id x hx _
  constructor
  · intro hgone
    rcases (workflow_obligation_kept l s e hinv id x hx).2 with ⟨x', hx', -⟩ |
        ⟨f, hf, ⟨hfk, hid, -⟩ | ⟨hfk, hid, -⟩⟩
    · rw [hgone.1] at hx'; cases hx'
    · exact Or.inl ⟨f, hf, hfk, hid⟩
    · exact Or.inr ⟨f, hf, hfk, hid⟩
  · intro hend
    refine ended_gone l s e hinv id x hx (coreEnds_ended ?_)
    rcases hend with ⟨f, hf, hfk, hid⟩ | ⟨f, hf, hfk, hid⟩
    · exact ⟨f, hf, Or.inl ⟨hfk, hid⟩⟩
    · exact ⟨f, hf, Or.inr ⟨hfk, hid⟩⟩

/-- The reviewer's next report (LEGION 2026-12-19 07:21:25Z: "closes it on the next report of that task by that
role"), since c2101c3a the core's own close (Go `core/workflow/step.go:293-299`; C5 (b)'s `Workflow.RoundCloseOK`):
every Close of kind `round` of the core's answer is `answered`, at a report of the issue's core (no work point closes a
round), of an episode that is not 0 and the round subject of one of the issue's tasks, and the entry it names is gone
after the step. Old form, before c2101c3a: at a report of an issue `s` holds, for a task `t` of the issue whose episode
the core's step cleared (`cleared`), the route's own round close (`roundClose`) left the entry of `t`'s episode gone;
that the reviewer's accepted report closes the episode its task held is now the core's (`step.go:293-299`), stated with
the core's round obligation (`RoundObligation.lean`). -/
theorem workflow_round_report (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table)
    (f : Workflow.Effect) (hf : f ∈ answer s e) (hk : f.kind = Workflow.EffectClose)
    (hkind : f.close.kind = Workflow.ObligationRound) (x : Entry)
    (hx : find? (closeID f.close) s.table.entries = some x) :
    e.part = partWorkflow ∧ e.workflow.kind = Workflow.EventReport ∧ f.close.outcome = Answered ∧
      f.close.episode ≠ 0 ∧
      (∃ t ∈ (s.issues.getD (issueIndex s.issues e.issue).1 default).tasks,
        f.close.subject = Workflow.roundSubject (s.issues.getD (issueIndex s.issues e.issue).1 default).issue t.id) ∧
      Gone (stepWorkflow l s e).1.table (closeID f.close) := by
  have hstep := (mem_answer hf).2
  rcases Workflow.close_only_at_outcome _ _ f hstep hk with ⟨o, -, hc, -⟩ | ⟨hs, -⟩ |
      ⟨-, hout, hrep, hep, t, ht, hsub⟩
  · have h1 : f.close.kind = Workflow.ObligationStep := by rw [hc]
    rw [hkind] at h1
    exact absurd h1 (by decide)
  · rw [hkind] at hs
    exact absurd hs (by decide)
  · by_cases hp : e.part = partWorkflow
    · have hev : answeredEvent e = e.workflow := by simp [answeredEvent, hp]
      have hiss : answeredIssue e = e.issue := by simp [answeredIssue, hp]
      rw [hev] at hrep
      rw [hiss] at ht hsub
      refine ⟨hp, hrep, hout, hep, ⟨t, ht, hsub⟩, ?_⟩
      exact (workflow_round_ends l s e hinv _ x hx (by show f.close.kind = "round"; exact hkind)).2
        (Or.inl ⟨f, hf, hk, rfl⟩)
    · exfalso
      have hev : answeredEvent e =
          Workflow.NewWorkPoint e.table.at_ e.table.ref.kind e.table.ref.subject e.table.ref.episode := by
        simp [answeredEvent, hp]
      rw [hev, show (Workflow.NewWorkPoint e.table.at_ e.table.ref.kind e.table.ref.subject
        e.table.ref.episode).kind = Workflow.EventWorkPoint from rfl] at hrep
      exact absurd hrep (by decide)

/-- The wait on GitHub and a decision at the head: at a pull request event that settles a round
(`RoundObligation.SettlesRound`, from issue state `si` whose task ids are distinct), where the round of the event's task
`u` no longer runs unanswered after the core's step (`Unanswered`: it waits on GitHub, a decision at the head moved or
returned the task), the round entry of the episode `u` held is gone (`step_round_open_only_while_unanswered`, the
moot). -/
theorem workflow_round_github (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table)
    (si : Workflow.State) (hp : e.part = partWorkflow) (hf : (issueIndex s.issues e.issue).2 = true)
    (hsi : s.issues.getD (issueIndex s.issues e.issue).1 default = si)
    (hk : e.workflow.kind = Workflow.EventPullRequest) (hN : (si.tasks.map (·.id)).Nodup)
    (hS : Workflow.RoundObligation.SettlesRound si e.workflow.pullRequest)
    (hr : (si.tasks.getD (Workflow.taskIndex si.tasks e.workflow.pullRequest.task).1 default).round ≠ 0)
    (hu : Workflow.RoundObligation.Unanswered (Workflow.step si e.workflow).1
      (Workflow.taskIndex si.tasks e.workflow.pullRequest.task).1 = false)
    (x : Entry)
    (hx : find? (mootID (Workflow.RoundObligation.roundMoot si.issue
      (si.tasks.getD (Workflow.taskIndex si.tasks e.workflow.pullRequest.task).1 default))) s.table.entries = some x) :
    Gone (stepWorkflow l s e).1.table (mootID (Workflow.RoundObligation.roundMoot si.issue
      (si.tasks.getD (Workflow.taskIndex si.tasks e.workflow.pullRequest.task).1 default))) := by
  obtain ⟨-, h2, -⟩ := Workflow.RoundObligation.step_round_open_only_while_unanswered.1 si e.workflow hk hN hS
  obtain ⟨f, hf', hfk, hfm⟩ := h2 hr hu
  have hfa : f ∈ answer s e := by
    rw [(answer_workflow (s := s) hp).1]
    unfold coreAnswer
    rw [ite_eq_left ⟨hp, hf⟩, hsi]
    exact hf'
  exact (workflow_round_ends l s e hinv _ x hx rfl).2 (Or.inr ⟨f, hfa, hfk, by rw [hfm]⟩)

/-- A rejoin at a settle event: where the settle (from issue state `si` whose task ids are distinct) leaves task `k`
another episode than it held, the round entry of the episode it held is gone (`SettleRoundOK`: it holds none, and the
one it held is mooted). -/
theorem workflow_round_settle (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table)
    (si : Workflow.State) (hp : e.part = partWorkflow) (hf : (issueIndex s.issues e.issue).2 = true)
    (hsi : s.issues.getD (issueIndex s.issues e.issue).1 default = si)
    (hk : e.workflow.kind = Workflow.EventSettle) (hN : (si.tasks.map (·.id)).Nodup) (k : Nat)
    (hr : (si.tasks.getD k default).round ≠ 0)
    (hch : ((Workflow.step si e.workflow).1.tasks.getD k default).round ≠ (si.tasks.getD k default).round)
    (x : Entry)
    (hx : find? (mootID (Workflow.RoundObligation.roundMoot si.issue (si.tasks.getD k default))) s.table.entries =
      some x) :
    Gone (stepWorkflow l s e).1.table
      (mootID (Workflow.RoundObligation.roundMoot si.issue (si.tasks.getD k default))) := by
  obtain ⟨-, hks, -⟩ := Workflow.RoundObligation.step_round_open_only_while_unanswered.2.2 si e.workflow hk hN
  rcases (hks k).2 with h | ⟨-, hm⟩
  · exact absurd h hch
  · obtain ⟨f, hf', hfk, hfm⟩ := hm hr
    have hfa : f ∈ answer s e := by
      rw [(answer_workflow (s := s) hp).1]
      unfold coreAnswer
      rw [ite_eq_left ⟨hp, hf⟩, hsi]
      exact hf'
    exact (workflow_round_ends l s e hinv _ x hx rfl).2 (Or.inr ⟨f, hfa, hfk, by rw [hfm]⟩)

/-! ## Runs: the round obligation through the routed step

Issue `LEG-7` of `RoundObligation.lean`'s witnesses: task `a` at its review (place 2 of implement, review, merge), its
own pull request `acme/app#7` open at `h2`, GitHub's merge state of it clean, the issue's owner `LEG-7/architect`. -/

namespace RoundWitness

open Workflow Workflow.RoundObligation.Witness

/-- The issue before the reviewer's completion, its task holding no episode, the table empty. -/
def start : WorkflowState := ⟨Table.empty, [state 0 (pull "clean") []]⟩

/-- The reviewer's completion at 200, with no decision: the round answers nothing. -/
def completed : WorkflowEvent := workflowCoreEvent "LEG-7" (NewReport 200 reviewerReport)

/-- After the completion. -/
def opened : WorkflowState := (stepWorkflow defaultLimits start completed).1

/-- The round obligation the completion opens. -/
def roundRef : ID := (opened.table.entries.headD default).id

/-- The reviewer's next report at `at_`: a later completion of the same run's entry 1, its own handoff key
`reviewer-2`. The core takes it as the round's next completion (it refuses only another entry than the run's, a lower
one as stale and a higher one as unraised), clears the episode the task held, settles the round again and, the round
answering nothing again, opens a new episode (`settleRound`'s exits through `roundOpens`; Go `review.go:397-457` at
c2101c3a), then closes the cleared episode `answered` as its last effect (Go `step.go:293-299`). -/
def reportedAt (at_ : Time) : WorkflowEvent :=
  workflowCoreEvent "LEG-7" (NewReport at_ { reviewerReport with key := "reviewer-2", record := "rec-2" })

/-- The reviewer's next report at 300, before the round's work point. -/
def answeredAgain : WorkflowEvent := reportedAt 300

/-- A review of the head approving it, at 300. -/
def approved : WorkflowEvent := workflowCoreEvent "LEG-7" (reviewEvent (review DecisionApproved))

/-- The round's point events at their points: work 900200, alert 2780200, outage 2790200. -/
def workDue : WorkflowEvent := workflowTableEvent (pointEvent 900200 roundRef pointWork)
def alertDue : WorkflowEvent := workflowTableEvent (pointEvent 2780200 roundRef pointAlert)
def outageDue : WorkflowEvent := workflowTableEvent (pointEvent 2790200 roundRef pointOutage)

/-- The reviewer gone: the completion, then nothing but the round's three point events. -/
def goneRun : List WorkflowEvent := [completed, workDue, alertDue, outageDue]

/-- The reviewer answering in time: the completion, its next report at 300, then the first round's work point. -/
def answeredRun : List WorkflowEvent := [completed, answeredAgain, workDue]

/-- The round coming to wait on GitHub: the completion, an approval at the head, then the round's work point. -/
def githubRun : List WorkflowEvent := [completed, approved, workDue]

/-- The Go test "the next round opens before the prior outage ends" (`workflow_round_test.go`,
`wfRoundOutageAnswered`, at c2101c3a): the completion, the first episode's outage point, where it joins outage item 1,
then the reviewer's next report 1 ms after it. -/
def outageAnsweredRun : List WorkflowEvent := [completed, outageDue, reportedAt 2790201]

/-- Each step's table effects as kinds and the owner they tell. -/
def tableActs (R : RouteFn) (evs : List WorkflowEvent) (i : Nat) : List (String × String) :=
  ((wfEffectsAt R defaultLimits start evs i).filter (·.part == partTable)).map fun f => (f.table.kind, f.table.to)

end RoundWitness

open RoundWitness Workflow in
/-- The completion opens one round entry: kind `round`, subject `LEG-7/a/reviewer/round`, episode the task's `round`
(the id of the core's round Open), owed by `LEG-7/architect`, created at 200, its work point 15 minutes later (the start
limit), its alert point 2r before its deadline, its outage point r before it, and its deadline 46 min 40 s after the
completion (P = s/2 + n + 4r = 31 min 40 s); the step asks for its three points, and passes on no round Open (Go
`wfRoundOpened`: "the route passed the round effect on"). -/
theorem round_opens_entry :
    roundRef.kind = "round" ∧ roundRef.subject = "LEG-7/a/reviewer/round" ∧
      roundRef.episode = ((opened.issues.headD default).tasks.headD default).round ∧ roundRef.episode ≠ 0 ∧
      opened.table.entries.map (fun x => (x.owner, x.created, x.workPoint, x.alertPoint, x.outagePoint,
        x.deadline)) = [("LEG-7/architect", 200, 900200, 2780200, 2790200, 2800200)] ∧
      tableActs stepWorkflow goneRun 0 = [("ask_point", ""), ("ask_point", ""), ("ask_point", "")] ∧
      ((stepWorkflow defaultLimits start completed).2.filter
        (fun f => f.part == partWorkflow && f.workflow.kind == EffectOpen)) = [] := by
  decide +kernel

open RoundWitness in
/-- The reviewer gone: no report comes, and the round's points act. At its work point the architect is told, at its
alert point its issue is alerted, to no recipient, and at its outage point the entry joins outage item 1, by its
deadline. -/
theorem reviewer_gone_told :
    tableActs stepWorkflow goneRun 1 = [("owner_notice", "LEG-7/architect")] ∧
      tableActs stepWorkflow goneRun 2 = [("issue_alert", "")] ∧
      tableActs stepWorkflow goneRun 3 = [("outage_join", "")] := by
  decide +kernel

open RoundWitness in
/-- The control: the reviewer reports again at 300, before the work point. The core clears the episode the task held,
opens a new round and closes the first episode `answered`, so the table holds the second entry alone; at the first
entry's work point no entry is left of it and nobody is told. -/
theorem reviewer_answers_in_time :
    (find? roundRef (wfStateAt stepWorkflow defaultLimits start answeredRun 2).table.entries).isNone = true ∧
      (wfStateAt stepWorkflow defaultLimits start answeredRun 2).table.entries.map (·.id.kind) = ["round"] ∧
      tableActs stepWorkflow answeredRun 2 = [] := by
  decide +kernel

open RoundWitness in
/-- A round that comes to wait on GitHub, or that a decision at the head answers: the approval at the head ends the
round, the core moots its episode, and the route ends the entry by that Moot; at its work point nobody is told. -/
theorem github_ends_by_moot :
    (answer opened approved).any (fun f => f.kind == Workflow.EffectMoot && mootID f.moot == roundRef) = true ∧
      (find? roundRef (wfStateAt stepWorkflow defaultLimits start githubRun 2).table.entries).isNone = true ∧
      tableActs stepWorkflow githubRun 2 = [] := by
  decide +kernel

open RoundWitness in
/-- The Go test "the next round opens before the prior outage ends" (`wfRoundOutageAnswered` at c2101c3a): the first
episode joins outage item 1 at its outage point; at the reviewer's next report the core opens the next round before it
closes the first episode (`step.go:293-299`), so the step asks the next round's three points and only then ends the
outage item the first episode leaves. -/
theorem next_round_opens_before_outage_ends :
    tableActs stepWorkflow outageAnsweredRun 1 = [("outage_join", "")] ∧
      (wfStateAt stepWorkflow defaultLimits start outageAnsweredRun 2).table.outage ≠ 0 ∧
      ((wfEffectsAt stepWorkflow defaultLimits start outageAnsweredRun 2).filter (·.part == partTable)).map
        (·.table.kind) = ["ask_point", "ask_point", "ask_point", "outage_end"] := by
  decide +kernel

/-- info: 'Daemon.countP_id_one' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms countP_id_one
/-- info: 'Daemon.workflow_round_opens' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_round_opens
/-- info: 'Daemon.workflow_round_ends' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_round_ends
/-- info: 'Daemon.workflow_round_report' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_round_report
/-- info: 'Daemon.workflow_round_github' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_round_github
/-- info: 'Daemon.workflow_round_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_round_settle
/-- info: 'Daemon.round_opens_entry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms round_opens_entry
/-- info: 'Daemon.reviewer_gone_told' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewer_gone_told
/-- info: 'Daemon.reviewer_answers_in_time' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewer_answers_in_time
/-- info: 'Daemon.github_ends_by_moot' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms github_ends_by_moot
/-- info: 'Daemon.next_round_opens_before_outage_ends' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms next_round_opens_before_outage_ends

end Daemon
