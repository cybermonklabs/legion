import Cores.Daemon.WorkflowProofs

/-!
Planted fault: a route that opens a notice obligation beside each Open the workflow core answers, of
the Open's subject, episode and bound. Before 2026-12-15 the route this fault planted
gave the table the core's Open of a stop's notice; with no stopped task the core answers no notice
Open (C5's `Workflow.expects`), so that route is the copy, and this one plants a notice entry of the
same class where the copy's `coreEffect` opens only the core's own (`workflow.go:103-114`).
`workflow_opens_no_notice` refutes it: from the empty table the planner's pass makes a notice entry.
`workflow_obligation_created` refutes it too: that entry has no work point of R7's for a kind the
workflow core opens (`MadeBy`, `WorkPointOf`).
-/

namespace Daemon.Faults.RouteOpenNotice

open Daemon Daemon.WorkflowWitness

def coreEffect (l : Limits) (issue owner : String) (at_ : Core.Time) (st : WorkflowRouting) (f : Workflow.Effect) :
    WorkflowRouting :=
  if f.kind = Workflow.EffectOpen then
    give l (give l st (openEvent at_ f.open))
      (openEvent at_ { f.open with kind := "notice" })
  else if f.kind = Workflow.EffectClose then give l st (closeEvent at_ f.close)
  else if f.kind = Workflow.EffectMoot then give l st (mootEvent at_ f.moot)
  else if f.kind = Workflow.EffectRound then give l st (openEvent at_ (roundOpen issue owner f))
  else { st with effects := st.effects ++ [{ part := partWorkflow, issue, workflow := f, table := default }] }

def core (l : Limits) (st : WorkflowRouting) (issue : String) (e : Workflow.Event) : WorkflowRouting :=
  let (i, found) := issueIndex st.s.issues issue
  if !found then st
  else
    let si := st.s.issues.getD i default
    let r := Workflow.step si e
    let st := r.2.foldl (coreEffect l issue si.owner e.«at»)
      { st with s := { st.s with issues := st.s.issues.set i r.1 } }
    if e.kind = Workflow.EventReport then si.tasks.foldl (answerRound l issue e.«at» r.1) st else st

def workPoint (l : Limits) (st : WorkflowRouting) (at_ : Core.Time) (ref : ID) : WorkflowRouting :=
  let st :=
    if ref.kind = Workflow.ObligationStep ∨ ref.kind = "start" then
      let (issue, cut) := Daemon.cut ref.subject
      if cut then core l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode) else st
    else st
  give l st (ownerCheckEvent at_ ref)

def tableEffect (l : Limits) (at_ : Core.Time) (st : WorkflowRouting) (f : TableEffect) : WorkflowRouting :=
  if f.kind = "work_point" then workPoint l st at_ f.ref
  else { st with effects := st.effects ++ [ofTable f] }

def table (l : Limits) (st : WorkflowRouting) (e : TableEvent) : WorkflowRouting :=
  if e.kind = "point" then
    let r := stepTable l st.s.table e
    r.2.foldl (tableEffect l e.at_) { st with s := { st.s with table := r.1 } }
  else st

def openNotice (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  let st : WorkflowRouting := { s, effects := [] }
  let st :=
    if e.part = partWorkflow then core l st e.issue e.workflow
    else if e.part = partTable then table l st e.table
    else st
  (st.s, st.effects)

/-- The Open of the planner's pass, and the notice `openNotice` opens beside it. -/
def passOpen : Core.Open :=
  (((coreAnswer opening passed).filter (·.kind == Workflow.EffectOpen)).headD default).open
def passNotice : ID := ⟨"notice", passOpen.subject, passOpen.episode⟩

theorem pass_notice_made :
    (find? passNotice (openNotice defaultLimits opening passed).1.table.entries).isSome = true := by
  decide +kernel

theorem open_notice_breaks_workflow_opens_no_notice : ¬ WorkflowNoNotice openNotice := by
  intro h
  obtain ⟨x, hx⟩ := Option.isSome_iff_exists.mp pass_notice_made
  have hk := (h defaultLimits opening passed).2.1 passNotice x hx rfl
  rw [find?_id hx] at hk
  exact absurd hk (by decide)

theorem open_notice_breaks_workflow_obligation_created : ¬ WorkflowCreated openNotice := by
  intro h
  obtain ⟨x, hx⟩ := Option.isSome_iff_exists.mp pass_notice_made
  obtain ⟨⟨-, -, -, hw, -⟩, -⟩ := (h defaultLimits opening passed).2.2.1 inv_empty passNotice x hx rfl
  rcases hw with ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ <;> exact absurd hk (by decide)

/-- Control: on the planner's pass the copy makes the implementer's step entry alone, and
`openNotice` makes it and the notice entry beside it. -/
theorem open_notice_control :
    (stepWorkflow defaultLimits opening passed).1.table.entries.map (·.id.kind) = ["step"] ∧
    (openNotice defaultLimits opening passed).1.table.entries.map (·.id) =
      [openID passOpen, passNotice] := by
  decide +kernel

/-- info: 'Daemon.Faults.RouteOpenNotice.pass_notice_made' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_notice_made
/--
info: 'Daemon.Faults.RouteOpenNotice.open_notice_breaks_workflow_opens_no_notice' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms open_notice_breaks_workflow_opens_no_notice
/--
info: 'Daemon.Faults.RouteOpenNotice.open_notice_breaks_workflow_obligation_created' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms open_notice_breaks_workflow_obligation_created
/-- info: 'Daemon.Faults.RouteOpenNotice.open_notice_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_notice_control

end Daemon.Faults.RouteOpenNotice
