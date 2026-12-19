import Cores.Daemon.WorkflowRun
import Cores.Workflow.RoundObligation

/-!
# The round obligation in the composed table

LEGION's decision of 2026-12-19 07:21:25Z on INFRA-6532 spec R7's row "A reviewer's completion leaves a review round
that answers nothing: no task moves, the task runs, waits for nothing and is owed to no one ... | s + 1 minute, the
start limit | the round is answered by a decision at the head, or it comes to wait on GitHub's merge state, which
closes the obligation (a moot close) | the issue's architect": the composed route opens a table entry from the core's
round effect (`roundOpen`: kind `round`, subject `<issue>/<task>/reviewer/round`, episode the round effect's id, which
the task keeps as its `round`, owed by the issue's owner, its architect, with the start limit), closes it `answered` at
the next report of that task by that role (`answerRound`: the report whose step cleared the episode, `clearRound`),
and ends it at the core's round Moot (`endRound` at the wait on GitHub or a decision at the head, `rejoinAttester`).

This line's table has the alert point (R7, version of 2026-12-19; #10082's head 878283a5, "the alert point replaces the
controller point"): the entry's owner, the architect, is told at its work point, its issue is alerted, to no recipient,
at its alert point, and the entry joins the outage item at its outage point (`Table.lean`, `newEntry`;
P = s/2 + n + 4r). Under the default limits the round's work point is 15 minutes after the completion
(`Limits.workStart`; R7 proposes s + 1 minute) and its deadline 46 min 40 s after it.

- `workflow_round_opens`: a round effect, its key above its Highest and the only Open of it the route takes, opens
  exactly one entry keyed `roundID`, made by that step (`MadeBy`), unless the same step ends it.
- `workflow_round_ends`: a round entry is gone after a step if and only if the step's report cleared its episode or the
  core mooted it (`RoundEnded`). With the core's (c) of `RoundObligation.lean`: `workflow_round_report` (the reviewer's
  next report), `workflow_round_github` (the wait on GitHub, a decision at the head) and `workflow_round_settle` (a
  rejoin): where the core's round ends, the entry is gone.
- Its points: `workflow_deadline_met`, `workflow_acts_once`, `workflow_owner_told_at_check`, `workflow_alerted` and
  `workflow_outage_item_holds` read no kind, so they cover kind `round`; `reviewer_gone_told` is a run of it.
-/

namespace Daemon

open Core

/-! ## The statements -/

/-- The key of the round obligation the route opens on the round effect `f` of `issue`'s core (`roundOpen`): kind
`round`, subject `<issue>/<task>/reviewer/round`, episode the effect's id. -/
def roundID (issue : String) (f : Workflow.Effect) : ID :=
  ⟨"round", Workflow.roundSubject issue f.owe.task, f.id⟩

/-- LEGION 2026-12-19 07:21:25Z, INFRA-6532 spec R7's row "A reviewer's completion leaves a review round that answers
nothing": a round effect of the core's answer, its key above the Highest of its kind and subject and the only Open of
them the route takes, opens exactly one entry keyed `roundID`: made by that step (`MadeBy`: created at the core's
step's runner time, owed by its issue's owner, the architect, its work point that time plus the start limit, R7's
deadline and points), the only entry of its key; unless the same step ends it (`EndedByCore`). -/
def WorkflowRoundOpens (R : RouteFn) : Prop :=
  ∀ l s e, Inv s.table → ∀ f ∈ answer s e, f.kind = Workflow.EffectRound →
    above s.table.highest (roundID (answeredIssue e) f) = true →
    (taken s e).countP (opensOf "round" (Workflow.roundSubject (answeredIssue e) f.owe.task)) = 1 →
    (∃ x, find? (roundID (answeredIssue e) f) (R l s e).1.table.entries = some x ∧
        MadeBy l s e (roundID (answeredIssue e) f) x ∧
        (R l s e).1.table.entries.countP (·.id == roundID (answeredIssue e) f) = 1) ∨
      EndedByCore s e (roundID (answeredIssue e) f)

/-- How the core's step ends round obligation `id` in the route of `e`: a report whose step cleared its episode (the
round close the route takes, `answeredCloses`), or the core's round Moot of it (the round comes to wait on GitHub, a
decision at the head moves the task out of its round, a rejoin). -/
def RoundEnded (s : WorkflowState) (e : WorkflowEvent) (id : ID) : Prop :=
  (∃ c ∈ answeredCloses s e, closeID c = id) ∨ (∃ f ∈ answer s e, f.kind = Workflow.EffectMoot ∧ mootID f.moot = id)

/-- LEGION 2026-12-19 07:21:25Z: a round entry is closed or mooted exactly when the core's step ends its round: it is
gone after the step if and only if the step's report cleared its episode or the core mooted it (`RoundEnded`). -/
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
  intro l s e hinv f hf hk habove hone
  have hg := take_mem_taken hf
  rw [takeEffect_round hk] at hg
  rcases (workflow_obligation_created l s e).2.2.2.1 hinv _ hg rfl habove hone with ⟨x, hx, hm⟩ | hend
  · exact Or.inl ⟨x, hx, hm, countP_id_one (workflow_keeps_inv l s e hinv) hx⟩
  · exact Or.inr hend

theorem workflow_round_ends : WorkflowRoundEnds stepWorkflow := by
  intro l s e hinv id x hx hk
  constructor
  · intro hgone
    rcases (workflow_obligation_kept l s e hinv id x hx).2 with ⟨x', hx', -⟩ | hend
    · rw [hgone.1] at hx'; cases hx'
    · obtain ⟨f, hf, ⟨hfk, hid, -⟩ | ⟨hfk, hid, -⟩⟩ := hend
      · rcases mem_taken hf with ⟨g, hg, rfl⟩ | ⟨c, hc, rfl⟩
        · exfalso
          by_cases hr : g.kind = Workflow.EffectRound
          · exact absurd ((takeEffect_kind_round hr).symm.trans hfk) (by decide)
          · rw [takeEffect_of_ne hr] at hfk hid
            rcases Workflow.close_only_at_outcome _ _ g (mem_answer hg).2 hfk with ⟨o, _, hc, _⟩ | ⟨hkind, -⟩
            · have h1 : g.close.kind = Workflow.ObligationStep := by rw [hc]
              have h2 : id.kind = Workflow.ObligationStep := (congrArg ID.kind hid).symm.trans h1
              rw [hk] at h2
              exact absurd h2 (by decide)
            · have h2 : id.kind = "start" := (congrArg ID.kind hid).symm.trans hkind
              rw [hk] at h2
              exact absurd h2 (by decide)
        · exact Or.inl ⟨c, hc, hid⟩
      · exact Or.inr ⟨f, taken_moot hf hfk, hfk, hid⟩
  · intro hend
    apply ended_gone l s e hinv id x hx
    rcases hend with ⟨c, hc, hid⟩ | ⟨f, hf, hfk, hid⟩
    · obtain ⟨-, -, hco⟩ := answeredCloses_shape hc
      refine ⟨closeEffect c, close_mem_taken hc, Or.inl ⟨rfl, hid, ?_⟩⟩
      rw [hk]
      exact Or.inr (Or.inr ⟨rfl, hco⟩)
    · have hr : f.kind ≠ Workflow.EffectRound := by rw [hfk]; decide
      have hft : f ∈ taken s e := by
        have h := take_mem_taken hf
        rwa [takeEffect_of_ne hr] at h
      refine ⟨f, hft, Or.inr ⟨hfk, hid, ?_⟩⟩
      obtain ⟨-, -, hround⟩ := Workflow.workflow_moot_reason _ _ f (mem_answer hf).2 hfk
      have hmk : f.moot.kind = "round" := (congrArg ID.kind hid).trans hk
      rw [hround hmk]
      decide

/-- The reviewer's next report (LEGION 2026-12-19 07:21:25Z: "closes it on the next report of that task by that
role"): at a report of an issue `s` holds, the round entry of a task whose episode the core's step cleared is gone. -/
theorem workflow_round_report (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table)
    (hp : e.part = partWorkflow) (hr : e.workflow.kind = Workflow.EventReport)
    (hf : (issueIndex s.issues e.issue).2 = true) (t : Workflow.Task)
    (ht : t ∈ (s.issues.getD (issueIndex s.issues e.issue).1 default).tasks)
    (hc : cleared (Workflow.step (s.issues.getD (issueIndex s.issues e.issue).1 default) e.workflow).1 t = true)
    (x : Entry) (hx : find? (closeID (roundClose e.issue t)) s.table.entries = some x) :
    Gone (stepWorkflow l s e).1.table (closeID (roundClose e.issue t)) := by
  refine (workflow_round_ends l s e hinv _ x hx rfl).2 (Or.inl ⟨roundClose e.issue t, ?_, rfl⟩)
  unfold answeredCloses roundCloses
  rw [ite_eq_left ⟨hp, hf⟩, ite_eq_left hr]
  exact List.mem_map.mpr ⟨t, List.mem_filter.mpr ⟨ht, hc⟩, rfl⟩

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

/-- The reviewer's next report at 300, before the round's work point: a later completion of the same run's entry 1, its
own handoff key `reviewer-2`. The round's words ask the reviewer for it (`roundWords`, the round effect's `message`), and
the core takes it as the round's next completion: `report` (Step.lean) refuses only another entry than the run's, a
lower one as stale and a higher one as unraised (Step.lean:1131-1135; Go step.go:135-136), takes the report as current
at the review (Step.lean:1149-1156), and clears the episode, settles the round again and asks its wait (1258-1261), so
the round, answering nothing again, opens a new episode (`settleRound`'s exits through `roundOpens`; Go review.go
`settleRound`, each exit that moves nothing calls `openRound`). -/
def answeredAgain : WorkflowEvent :=
  workflowCoreEvent "LEG-7" (NewReport 300 { reviewerReport with key := "reviewer-2", record := "rec-2" })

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

/-- Each step's table effects as kinds and the owner they tell. -/
def tableActs (R : RouteFn) (evs : List WorkflowEvent) (i : Nat) : List (String × String) :=
  ((wfEffectsAt R defaultLimits start evs i).filter (·.part == partTable)).map fun f => (f.table.kind, f.table.to)

end RoundWitness

open RoundWitness Workflow in
/-- The completion opens one round entry: kind `round`, subject `LEG-7/a/reviewer/round`, episode the task's `round`
(the round effect's id), owed by `LEG-7/architect`, created at 200, its work point 15 minutes later (the start limit),
its alert point 2r before its deadline, its outage point r before it, and its deadline 46 min 40 s after the completion
(P = s/2 + n + 4r = 31 min 40 s); the step asks for its three points, and passes on no round effect. -/
theorem round_opens_entry :
    roundRef.kind = "round" ∧ roundRef.subject = "LEG-7/a/reviewer/round" ∧
      roundRef.episode = ((opened.issues.headD default).tasks.headD default).round ∧ roundRef.episode ≠ 0 ∧
      opened.table.entries.map (fun x => (x.owner, x.created, x.workPoint, x.alertPoint, x.outagePoint,
        x.deadline)) = [("LEG-7/architect", 200, 900200, 2780200, 2790200, 2800200)] ∧
      tableActs stepWorkflow goneRun 0 = [("ask_point", ""), ("ask_point", ""), ("ask_point", "")] ∧
      ((stepWorkflow defaultLimits start completed).2.filter
        (fun f => f.part == partWorkflow && f.workflow.kind == EffectRound)) = [] := by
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
/-- The control: the reviewer reports again at 300, before the work point. The core clears the episode the task held
and asks a new round, so the route closes the first entry `answered` and opens the second; at the first entry's work
point no entry is left of it and nobody is told. -/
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

end Daemon
