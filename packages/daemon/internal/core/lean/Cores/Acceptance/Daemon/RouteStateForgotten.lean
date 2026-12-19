import Cores.Daemon.WorkflowRun
import Cores.Daemon.WorkflowFrame

/-! The independent review at 4426a10b6bae: the route `forgetIssues` computes the same table and the
same effects as `stepWorkflow`, and discards every workflow-state write. The seven per-step routed
statements and `workflow_deadline_met` hold of it (`created` … `deadline`), since none of them reads
the issues a step writes. R8's state frame `workflow_state_frame` refuses it (`forgetIssues_rejected`);
`control` shows the copy advances the issue on the same event. -/
namespace AcceptDaemon.RouteStateForgotten
open Daemon Core

def forgetIssues (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  let out := stepWorkflow l s e
  ({ out.1 with issues := s.issues }, out.2)

theorem created : WorkflowCreated forgetIssues := by
  simpa only [WorkflowCreated, forgetIssues] using workflow_obligation_created

theorem kept : WorkflowKept forgetIssues := by
  simpa only [WorkflowKept, forgetIssues] using workflow_obligation_kept

theorem owner : WorkflowOwnerTold forgetIssues := by
  simpa only [WorkflowOwnerTold, forgetIssues] using workflow_owner_told_at_check

theorem alerted : WorkflowAlerted forgetIssues := by
  simpa only [WorkflowAlerted, forgetIssues] using workflow_alerted

theorem outage : WorkflowOutageHolds forgetIssues := by
  simpa only [WorkflowOutageHolds, forgetIssues] using workflow_outage_item_holds

theorem noNotice : WorkflowNoNotice forgetIssues := by
  simpa only [WorkflowNoNotice, forgetIssues] using workflow_opens_no_notice

theorem forwards : WorkflowForwards forgetIssues := by
  simpa only [WorkflowForwards, forgetIssues] using workflow_forwards

theorem inv (l : Limits) (s0 : WorkflowState) (h0 : s0.table.issuePart = Table.empty.issuePart)
    (evs : List (OutageRow × WorkflowEvent)) : ∀ k, Inv (wfStateAt forgetIssues l s0 evs k).table
  | 0 => inv_of_issuePart h0
  | k + 1 => by
    cases hk : evs[k]? with
    | none => rw [wfStateAt_none _ _ _ _ _ hk]; exact inv l s0 h0 evs k
    | some p =>
      obtain ⟨o, e⟩ := p
      rw [wfStateAt_succ _ _ _ _ _ o e hk]
      exact workflow_keeps_inv l ((wfStateAt forgetIssues l s0 evs k).withOutage o) e
        (inv_withOutage o (inv l s0 h0 evs k))

theorem gone_from (l : Limits) (s0 : WorkflowState) (evs : List (OutageRow × WorkflowEvent))
    (id : ID) (m : Nat) (hg : Gone (wfStateAt forgetIssues l s0 evs m).table id) :
    ∀ n, Gone (wfStateAt forgetIssues l s0 evs (m + n)).table id
  | 0 => hg
  | n + 1 => by
    rw [← Nat.add_assoc]
    cases hk : evs[m + n]? with
    | none => rw [wfStateAt_none _ _ _ _ _ hk]; exact gone_from l s0 evs id m hg n
    | some p =>
      obtain ⟨o, e⟩ := p
      rw [wfStateAt_succ _ _ _ _ _ o e hk]
      exact route_gone l ((wfStateAt forgetIssues l s0 evs (m + n)).withOutage o) e id
        (gone_withOutage o (gone_from l s0 evs id m hg n))

theorem track (l : Limits) (s0 : WorkflowState) (h0 : s0.table.issuePart = Table.empty.issuePart)
    (evs : List (OutageRow × WorkflowEvent)) (id : ID) (x : Entry) (m : Nat) (P : Entry → Prop)
    (hP : ∀ y y', y'.fixed = y.fixed → (y.outage ≠ 0 → y'.outage = y.outage) → P y → P y')
    (hstart : Gone (wfStateAt forgetIssues l s0 evs m).table id ∨
      ∃ y, find? id (wfStateAt forgetIssues l s0 evs m).table.entries = some y ∧
        y.fixed = x.fixed ∧ P y) :
    ∀ n, Gone (wfStateAt forgetIssues l s0 evs (m + n)).table id ∨
      ∃ y, find? id (wfStateAt forgetIssues l s0 evs (m + n)).table.entries = some y ∧
        y.fixed = x.fixed ∧ P y
  | 0 => hstart
  | n + 1 => by
    rw [← Nat.add_assoc]
    cases hk : evs[m + n]? with
    | none => rw [wfStateAt_none _ _ _ _ _ hk]; exact track l s0 h0 evs id x m P hP hstart n
    | some p =>
      obtain ⟨o, e⟩ := p
      rw [wfStateAt_succ _ _ _ _ _ o e hk]
      rcases track l s0 h0 evs id x m P hP hstart n with hg | ⟨y, hy, hfix, hPy⟩
      · exact Or.inl (route_gone l ((wfStateAt forgetIssues l s0 evs (m + n)).withOutage o) e id
          (gone_withOutage o hg))
      · rcases route_persist l ((wfStateAt forgetIssues l s0 evs (m + n)).withOutage o) e
          (inv_withOutage o (inv l s0 h0 evs (m + n))) id y hy with
          ⟨y', hy', hfix', hout⟩ | hg
        · exact Or.inr ⟨y', hy', hfix'.trans hfix, hP y y' hfix' hout hPy⟩
        · exact Or.inl hg

/-- The registered run-level deadline law is also blind to discarded workflow state. -/
theorem deadline : WorkflowDeadlineMet forgetIssues := by
  intro l s0 evs i j a o ev h0 ha hp hk hpt hij hj hevp hevk hevref hevpt hlo hhi
  unfold wfEffectsAt at ha
  split at ha
  · rename_i oi ei hei
    rcases route_ask_outage l ((wfStateAt forgetIssues l s0 evs i).withOutage oi) ei
        (inv_withOutage oi (inv l s0 h0 evs i)) a ha hp hk hpt with hg | ⟨x0, hx0, hpt0, hdl⟩
    · left
      intro k hk'
      change Gone (forgetIssues l ((wfStateAt forgetIssues l s0 evs i).withOutage oi) ei).1.table
        a.table.ref at hg
      rw [← wfStateAt_succ _ _ _ _ _ oi ei hei] at hg
      have := gone_from l s0 evs a.table.ref (i + 1) hg (k - (i + 1))
      rw [show i + 1 + (k - (i + 1)) = k by omega] at this
      exact this.1
    · right
      change find? a.table.ref
        (forgetIssues l ((wfStateAt forgetIssues l s0 evs i).withOutage oi) ei).1.table.entries =
        some x0 at hx0
      rw [← wfStateAt_succ _ _ _ _ _ oi ei hei] at hx0
      refine ⟨x0, hx0, ?_, ?_⟩
      · rw [← Int64.sub_add_cancel x0.deadline l.runner, ← hdl, hpt0]
        exact hhi
      · have htoj := track l s0 h0 evs a.table.ref x0 (i + 1) (fun _ => True)
          (fun _ _ _ _ _ => trivial) (Or.inr ⟨x0, hx0, rfl, trivial⟩) (j - (i + 1))
        rw [show i + 1 + (j - (i + 1)) = j by omega] at htoj
        have hj1 : Gone (wfStateAt forgetIssues l s0 evs (j + 1)).table a.table.ref ∨
            ∃ y, find? a.table.ref (wfStateAt forgetIssues l s0 evs (j + 1)).table.entries = some y ∧
              y.fixed = x0.fixed ∧ y.outage ≠ 0 := by
          rw [wfStateAt_succ _ _ _ _ _ o ev hj]
          rcases htoj with hg | ⟨y, hy, hfix, -⟩
          · exact Or.inl (route_gone l ((wfStateAt forgetIssues l s0 evs j).withOutage o) ev
              a.table.ref (gone_withOutage o hg))
          · have hat : y.outagePoint ≤ ev.table.at_ := by
              have hop : y.outagePoint = x0.outagePoint := congrArg (fun f => f.2.2.2.2.2.1) hfix
              rw [hop, hpt0]; exact hlo
            rw [← hevref] at hy ⊢
            obtain ⟨y', hy', hfix', hout⟩ := route_outage_lands l
              ((wfStateAt forgetIssues l s0 evs j).withOutage o) ev y hevp hevk hevpt hy hat
            exact Or.inr ⟨y', hy', hfix'.trans hfix, hout⟩
        intro k hk'
        have htok := track l s0 h0 evs a.table.ref x0 (j + 1) (fun y => y.outage ≠ 0)
          (fun y y' _ hout hy => by show y'.outage ≠ 0; rw [hout hy]; exact hy) hj1 (k - (j + 1))
        rw [show j + 1 + (k - (j + 1)) = k by omega] at htok
        rcases htok with ⟨hn, -⟩ | ⟨y, hy, hfix, hout⟩
        · exact Or.inl hn
        · exact Or.inr ⟨y, hy, hfix, hout⟩
  · simp at ha

-- The production route accepts the report and moves its task; the planted route does neither
-- state write, while emitting exactly the same effects and leaving exactly the same table.
theorem control :
    (stepWorkflow defaultLimits WorkflowWitness.opening WorkflowWitness.passed).1.issues ≠
      WorkflowWitness.opening.issues ∧
    (forgetIssues defaultLimits WorkflowWitness.opening WorkflowWitness.passed).1.issues =
      WorkflowWitness.opening.issues ∧
    (forgetIssues defaultLimits WorkflowWitness.opening WorkflowWitness.passed).2 =
      (stepWorkflow defaultLimits WorkflowWitness.opening WorkflowWitness.passed).2 ∧
    (forgetIssues defaultLimits WorkflowWitness.opening WorkflowWitness.passed).1.table =
      (stepWorkflow defaultLimits WorkflowWitness.opening WorkflowWitness.passed).1.table := by
  decide +kernel

/-- R8's state frame refuses the route that discards the state writes: on the planner's pass of the
one issue at planning, the frame asks for the issue's next state, which `control` shows differs from
the state the route keeps. -/
theorem forgetIssues_rejected : ¬ WorkflowStateFrame forgetIssues := by
  intro h
  have hsorted : IssuesSorted WorkflowWitness.opening.issues := by
    simp [IssuesSorted, WorkflowWitness.opening]
  have hforget := h defaultLimits WorkflowWitness.opening WorkflowWitness.passed hsorted
  have hstep := workflow_state_frame defaultLimits WorkflowWitness.opening WorkflowWitness.passed hsorted
  obtain ⟨hmoves, hkeeps, -, -⟩ := control
  exact hmoves (hstep.trans (hforget.symm.trans hkeeps))

/-- info: 'AcceptDaemon.RouteStateForgotten.created' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms created
/-- info: 'AcceptDaemon.RouteStateForgotten.kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms kept
/-- info: 'AcceptDaemon.RouteStateForgotten.owner' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owner
/-- info: 'AcceptDaemon.RouteStateForgotten.alerted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms alerted
/-- info: 'AcceptDaemon.RouteStateForgotten.outage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms outage
/-- info: 'AcceptDaemon.RouteStateForgotten.noNotice' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noNotice
/-- info: 'AcceptDaemon.RouteStateForgotten.forwards' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms forwards
/-- info: 'AcceptDaemon.RouteStateForgotten.deadline' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms deadline
/-- info: 'AcceptDaemon.RouteStateForgotten.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'AcceptDaemon.RouteStateForgotten.forgetIssues_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms forgetIssues_rejected

end AcceptDaemon.RouteStateForgotten
