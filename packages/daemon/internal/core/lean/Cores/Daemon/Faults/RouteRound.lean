import Cores.Daemon.WorkflowRound

/-!
Planted faults of the round obligation's route (LEGION 2026-12-19 07:21:25Z; since c2101c3a the core opens, closes and
moots the round obligation itself, Go `core/daemon/workflow.go:86-113`), each the copy of the routed step at a workflow
core's event but for one rule, and each refuted with a control on the same run:

- `dropRound` (Go `wfRoundDropped(workflow.EffectOpen)`, `workflow_round_test.go` at c2101c3a; 7ae3028a's route passed
  the round effect on, which is the same loss): the core's round Open does not reach the table. A round that answers
  nothing, the reviewer gone, makes no entry and tells nobody. `workflow_round_opens` and `workflow_obligation_created`
  refute it; the control: the copy makes the entry and tells the architect at its work point.
- `keepAnswered` (Go `wfRoundDropped(workflow.EffectClose)`): the core's `answered` close of a round does not reach the
  table: the reviewer's next report leaves the first entry open. `workflow_round_ends` refutes it; the control: the
  copy closes it.
- `roundMootPassed` (Go `wfRoundDropped(workflow.EffectMoot)`): the core's round Moot does not reach the table: an
  approval at the head ends the round in the core and leaves its entry open. `workflow_round_ends` refutes it; the
  control: the copy ends it.
- `oldRoute`, the route before c2101c3a (`core/daemon/workflow.go` at 896d456b): the copy's route, then at a report the
  route's own `answered` close (`answerRound`) of each task of the issue state before the step whose episode the core's
  step cleared (`cleared`), read from the issue states and not from the core's answer. Its other rule, the Open of a
  round effect (`roundOpen`), reads an effect kind the core no longer has (`EffectRound`, deleted with c2101c3a), so
  only this rule is left of it. Where the issue's task ids are distinct, as the loader gives them, the core closes or
  moots every episode it clears in the same step, and the old close comes late and changes nothing. The statements
  quantify over every issue state: where two tasks share an id, the old rule reads the second task's episode against
  the first task of that id after the step, and closes an entry the core's answer does not end.
  `workflow_obligation_kept` and `workflow_round_ends` refute it; the control: the copy keeps that entry.
-/

namespace Daemon.Faults.RouteRound

open Daemon Daemon.RoundWitness Workflow

/-- The kind of the obligation an Open, Close or Moot `f` names. -/
def obligationKind (f : Workflow.Effect) : String :=
  if f.kind = EffectOpen then f.open.kind else if f.kind = EffectClose then f.close.kind else f.moot.kind

/-- The copy's `coreEffect`, but an effect of kind `k` of the round obligation reaches neither the table nor the step's
effects (Go `wfRoundDropped(k)`). -/
def coreEffectDropping (k : Workflow.EffectKind) (l : Limits) (issue : String) (at_ : Core.Time) (st : WorkflowRouting)
    (f : Workflow.Effect) : WorkflowRouting :=
  if f.kind = k ∧ obligationKind f = ObligationRound then st else coreEffect l issue at_ st f

/-- The routed step with `ce` for the copy's `coreEffect` at an event of the workflow core. -/
def routeWith (ce : Limits → String → Core.Time → WorkflowRouting → Workflow.Effect → WorkflowRouting) (l : Limits)
    (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.part = partWorkflow then
    let st : WorkflowRouting := { s, effects := [] }
    let (i, found) := issueIndex st.s.issues e.issue
    if !found then (s, [])
    else
      let r := Workflow.step (st.s.issues.getD i default) e.workflow
      let st := r.2.foldl (ce l e.issue e.workflow.«at») { st with s := { st.s with issues := st.s.issues.set i r.1 } }
      (st.s, st.effects)
  else stepWorkflow l s e

/-- The core's round Open dropped. -/
def dropRound : RouteFn := routeWith (coreEffectDropping EffectOpen)

/-- The core's round Close dropped. -/
def keepAnswered : RouteFn := routeWith (coreEffectDropping EffectClose)

/-- The core's round Moot dropped. -/
def roundMootPassed : RouteFn := routeWith (coreEffectDropping EffectMoot)

/-- 896d456b's `cleared` (`core/daemon/workflow.go`, `answerRound`'s test): task `t` held an open round episode, and
the core's step, which left `next`, ended it: `next` holds no task of `t`'s id, or the first task of that id holds
another episode or none. -/
def cleared (next : Workflow.State) (t : Workflow.Task) : Bool :=
  t.round != 0 && (next.tasks.find? (·.id == t.id)).all (·.round != t.round)

/-- 896d456b's `answerRound`: the route's own `answered` close of task `t`'s round obligation of `issue`, where the
core's step cleared its episode. -/
def answerRound (l : Limits) (issue : String) (at_ : Core.Time) (next : Workflow.State) (st : WorkflowRouting)
    (t : Workflow.Task) : WorkflowRouting :=
  if cleared next t then
    give l st (closeEvent at_ { kind := ObligationRound, subject := roundSubject issue t.id, episode := t.round,
      outcome := Core.Answered })
  else st

/-- The route before c2101c3a: the copy's route, then at a report `answerRound` of each task of the issue state before
the step (896d456b `core`: "At a report, the round obligation of each task whose episode the core's step cleared then
closes answered"). -/
def oldRoute (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.part = partWorkflow then
    let st : WorkflowRouting := { s, effects := [] }
    let (i, found) := issueIndex st.s.issues e.issue
    if !found then (s, [])
    else
      let si := st.s.issues.getD i default
      let r := Workflow.step si e.workflow
      let st := r.2.foldl (coreEffect l e.issue e.workflow.«at»)
        { st with s := { st.s with issues := st.s.issues.set i r.1 } }
      let st := if e.workflow.kind = EventReport then si.tasks.foldl (answerRound l e.issue e.workflow.«at» r.1) st
        else st
      (st.s, st.effects)
  else stepWorkflow l s e

/-! ## `dropRound`: a round that answers nothing, the reviewer gone -/

/-- On the reviewer's completion the core opens the round obligation, above the empty table's Highest and the only Open
of its kind and subject in its answer; `dropRound` makes no entry of it, and nothing of the same step ends it. -/
theorem drop_fires :
    ∃ f ∈ answer start completed, f.kind = EffectOpen ∧ f.open.kind = ObligationRound ∧
      above start.table.highest (openID f.open) = true ∧
      (answer start completed).countP (opensOf f.open.kind f.open.subject) = 1 ∧
      find? (openID f.open) (dropRound defaultLimits start completed).1.table.entries = none ∧
      ¬ EndedByCore start completed (openID f.open) := by
  decide +kernel

theorem drop_breaks_workflow_round_opens : ¬ WorkflowRoundOpens dropRound := by
  intro h
  obtain ⟨f, hf, hk, hr, habove, hone, hnone, hnot⟩ := drop_fires
  rcases h defaultLimits start completed inv_empty f hf hk hr habove hone with ⟨x, hx, -⟩ | hend
  · rw [hnone] at hx; cases hx
  · exact hnot hend

theorem drop_breaks_workflow_obligation_created : ¬ WorkflowCreated dropRound := by
  intro h
  obtain ⟨f, hf, hk, -, habove, hone, hnone, hnot⟩ := drop_fires
  rcases (h defaultLimits start completed).2.2.2.1 inv_empty f hf hk habove hone with ⟨x, hx, -⟩ | hend
  · rw [hnone] at hx; cases hx
  · exact hnot hend

/-- The control on the same run: the copy makes the round entry at the completion, and at its work point tells the
architect; `dropRound` makes none, and at that point tells nobody. -/
theorem drop_control :
    opened.table.entries.map (·.id) = [roundRef] ∧
      (dropRound defaultLimits start completed).1.table.entries = [] ∧
      tableActs stepWorkflow goneRun 1 = [("owner_notice", "LEG-7/architect")] ∧
      tableActs dropRound goneRun 1 = [] := by
  decide +kernel

/-! ## `keepAnswered`: the reviewer answers in time -/

/-- At the reviewer's next report the core closes the episode the task held, and `keepAnswered` keeps its entry. -/
theorem keep_fires :
    (∃ x, find? roundRef opened.table.entries = some x) ∧ roundRef.kind = "round" ∧
      RoundEnded opened answeredAgain roundRef ∧
      (find? roundRef (keepAnswered defaultLimits opened answeredAgain).1.table.entries).isSome = true :=
  ⟨Option.isSome_iff_exists.mp (by decide +kernel), by decide +kernel, by decide +kernel, by decide +kernel⟩

theorem keep_answered_breaks_workflow_round_ends : ¬ WorkflowRoundEnds keepAnswered := by
  intro h
  obtain ⟨⟨x, hx⟩, hk, hend, hsome⟩ := keep_fires
  have hinv : Inv opened.table := workflow_keeps_inv defaultLimits start completed inv_empty
  have hgone := (h defaultLimits opened answeredAgain hinv roundRef x hx hk).2 hend
  rw [hgone.1] at hsome
  cases hsome

/-- The control on the same run: the copy closes the first entry at the reviewer's next report; `keepAnswered`
keeps it. -/
theorem keep_answered_control :
    (find? roundRef (stepWorkflow defaultLimits opened answeredAgain).1.table.entries).isNone = true ∧
      (find? roundRef (keepAnswered defaultLimits opened answeredAgain).1.table.entries).isSome = true := by
  decide +kernel

/-! ## `roundMootPassed`: an approval at the head -/

/-- At the approval the core moots the round's episode, and `roundMootPassed` keeps its entry. -/
theorem moot_fires :
    (∃ x, find? roundRef opened.table.entries = some x) ∧ roundRef.kind = "round" ∧
      RoundEnded opened approved roundRef ∧
      (find? roundRef (roundMootPassed defaultLimits opened approved).1.table.entries).isSome = true :=
  ⟨Option.isSome_iff_exists.mp (by decide +kernel), by decide +kernel, by decide +kernel, by decide +kernel⟩

theorem moot_passed_breaks_workflow_round_ends : ¬ WorkflowRoundEnds roundMootPassed := by
  intro h
  obtain ⟨⟨x, hx⟩, hk, hend, hsome⟩ := moot_fires
  have hinv : Inv opened.table := workflow_keeps_inv defaultLimits start completed inv_empty
  have hgone := (h defaultLimits opened approved hinv roundRef x hx hk).2 hend
  rw [hgone.1] at hsome
  cases hsome

/-- The control on the same run: the copy ends the entry by the core's round Moot; `roundMootPassed` keeps it. -/
theorem moot_passed_control :
    (find? roundRef (stepWorkflow defaultLimits opened approved).1.table.entries).isNone = true ∧
      (find? roundRef (roundMootPassed defaultLimits opened approved).1.table.entries).isSome = true := by
  decide +kernel

/-! ## `oldRoute`: the route's own close, read from the issue states -/

/-- The episode of a second task of id `a`, far above every episode the issue's core numbers in these runs. -/
def twinEpisode : Int64 := roundRef.episode + 1000

/-- The round obligation of the second task of id `a`. -/
def twinRef : ID := ⟨"round", "LEG-7/a/reviewer/round", twinEpisode⟩

/-- `opened` with a second task of id `a` holding `twinEpisode`, its round entry open: the table opens it at 250 as the
core opens a round (`Workflow.roundEffect`: kind `round`, the issue's owner, the start limit). -/
def twins : WorkflowState :=
  { table := (stepTable defaultLimits opened.table (openEvent 250
      { kind := ObligationRound, subject := "LEG-7/a/reviewer/round", episode := twinEpisode,
        owner := "LEG-7/architect", workLimit := Core.StartBound, «until» := 0 })).1,
    issues := opened.issues.map fun si =>
      { si with tasks := si.tasks ++ [{ si.tasks.headD default with round := twinEpisode }] } }

theorem twins_inv : Inv twins.table := by
  show Inv (stepTable defaultLimits opened.table _).1
  exact inv_step _ _ _ (workflow_keeps_inv defaultLimits start completed inv_empty)

/-- At the reviewer's next report the first task of id `a` holds another episode after the core's step, so the old
rule closes the second task's entry: it is gone, at or below its Highest, though the core's answer neither closes nor
moots it. -/
theorem old_fires :
    (find? twinRef twins.table.entries).isSome = true ∧
      find? twinRef (oldRoute defaultLimits twins answeredAgain).1.table.entries = none ∧
      highestOf twinRef.kind twinRef.subject (oldRoute defaultLimits twins answeredAgain).1.table.highest =
        some twinEpisode ∧ twinRef.episode ≤ twinEpisode ∧
      ¬ EndedByCore twins answeredAgain twinRef ∧ ¬ RoundEnded twins answeredAgain twinRef := by
  decide +kernel

theorem old_breaks_workflow_obligation_kept : ¬ WorkflowKept oldRoute := by
  intro h
  obtain ⟨hsome, hnone, -, -, hnot, -⟩ := old_fires
  obtain ⟨x, hx⟩ := Option.isSome_iff_exists.mp hsome
  rcases (h defaultLimits twins answeredAgain twins_inv twinRef x hx).2 with ⟨x', hx', -⟩ | hend
  · rw [hnone] at hx'; cases hx'
  · exact hnot hend

theorem old_breaks_workflow_round_ends : ¬ WorkflowRoundEnds oldRoute := by
  intro h
  obtain ⟨hsome, hnone, hh, hle, -, hnot⟩ := old_fires
  obtain ⟨x, hx⟩ := Option.isSome_iff_exists.mp hsome
  exact hnot ((h defaultLimits twins answeredAgain twins_inv twinRef x hx rfl).1 ⟨hnone, twinEpisode, hh, hle⟩)

/-- The control on the same run: the copy keeps the second task's entry, which the core's answer does not end;
`oldRoute` closes it. -/
theorem old_control :
    (find? twinRef (stepWorkflow defaultLimits twins answeredAgain).1.table.entries).isSome = true ∧
      find? twinRef (oldRoute defaultLimits twins answeredAgain).1.table.entries = none := by
  decide +kernel

/-- info: 'Daemon.Faults.RouteRound.drop_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms drop_fires
/--
info: 'Daemon.Faults.RouteRound.drop_breaks_workflow_round_opens' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms drop_breaks_workflow_round_opens
/--
info: 'Daemon.Faults.RouteRound.drop_breaks_workflow_obligation_created' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms drop_breaks_workflow_obligation_created
/-- info: 'Daemon.Faults.RouteRound.drop_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms drop_control
/-- info: 'Daemon.Faults.RouteRound.keep_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keep_fires
/--
info: 'Daemon.Faults.RouteRound.keep_answered_breaks_workflow_round_ends' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms keep_answered_breaks_workflow_round_ends
/-- info: 'Daemon.Faults.RouteRound.keep_answered_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keep_answered_control
/-- info: 'Daemon.Faults.RouteRound.moot_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moot_fires
/--
info: 'Daemon.Faults.RouteRound.moot_passed_breaks_workflow_round_ends' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms moot_passed_breaks_workflow_round_ends
/-- info: 'Daemon.Faults.RouteRound.moot_passed_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moot_passed_control
/-- info: 'Daemon.Faults.RouteRound.twins_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms twins_inv
/-- info: 'Daemon.Faults.RouteRound.old_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_fires
/--
info: 'Daemon.Faults.RouteRound.old_breaks_workflow_obligation_kept' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms old_breaks_workflow_obligation_kept
/-- info: 'Daemon.Faults.RouteRound.old_breaks_workflow_round_ends' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_breaks_workflow_round_ends
/-- info: 'Daemon.Faults.RouteRound.old_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_control

end Daemon.Faults.RouteRound
