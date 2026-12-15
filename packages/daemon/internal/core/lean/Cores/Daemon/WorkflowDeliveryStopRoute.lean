import Cores.Daemon.WorkflowDeliveryReach

/-!
# The stops a routed workflow step makes

A notice obligation the routed workflow step makes is the obligation of a Stop the step routes,
named with the issue whose core answers (`new_notice_stop`), by workflow C5's pairing of each Open
with the effect that expects it. The core answers an event of its own or, at a runner's point event,
the work point it reaches.
-/
namespace Daemon.WorkflowDeliveryWitness

open Core

/-- Each Open of a paired list follows an effect that expects it. -/
theorem paired_open_prev {si : Workflow.State} :
    ∀ (effs : List Workflow.Effect), Workflow.Paired si effs → ∀ g ∈ effs, g.kind = Workflow.EffectOpen →
      ∃ f ∈ effs, Workflow.expects si f = some g.open
  | [], _, g, hg, _ => by simp at hg
  | [f], ⟨hf, _⟩, g, hg, hk => by
    simp only [List.mem_singleton] at hg
    subst hg
    exact absurd hk hf
  | f :: g' :: rest, ⟨hf, hm⟩, g, hg, hk => by
    rcases List.mem_cons.1 hg with rfl | hg'
    · exact absurd hk hf
    cases he : Workflow.expects si f with
    | none =>
      rw [he] at hm
      obtain ⟨f', hf', hexp⟩ := paired_open_prev (g' :: rest) hm g hg' hk
      exact ⟨f', List.mem_cons_of_mem _ hf', hexp⟩
    | some o =>
      rw [he] at hm
      obtain ⟨hgk, hgo, hr⟩ := hm
      rcases List.mem_cons.1 hg' with rfl | hg''
      · exact ⟨f, List.mem_cons_self .., by rw [he, hgo]⟩
      · obtain ⟨f', hf', hexp⟩ := paired_open_prev rest hr g hg'' hk
        exact ⟨f', List.mem_cons_of_mem _ (List.mem_cons_of_mem _ hf'), hexp⟩

/-- An expected Open of a notice comes from a task-stopped Stop of the same task and identity. -/
theorem expects_notice {si : Workflow.State} {f : Workflow.Effect} {o : Core.Open}
    (h : Workflow.expects si f = some o) (hk : o.kind = Workflow.ObligationNotice) :
    f.kind = Workflow.EffectStop ∧
      openID o = ⟨Workflow.ObligationNotice, Core.workflowNoticeSubject si.issue f.notice.task, f.id⟩ := by
  unfold Workflow.expects at h
  split at h
  · simp only [Option.some.injEq] at h
    subst h
    exact absurd hk (show ¬ (Workflow.ObligationStep = Workflow.ObligationNotice) by decide)
  · split at h
    · simp only [Option.some.injEq] at h
      subst h
      exact absurd hk (show ¬ ("start" = Workflow.ObligationNotice) by decide)
    · split at h
      · rename_i hs
        simp only [Option.some.injEq] at h
        subst h
        exact ⟨hs.1, rfl⟩
      · simp at h

theorem coreEffect_effects (l : Limits) (issue : String) (at_ : Time) (st : WorkflowRouting)
    (f : Workflow.Effect) : ∃ tail, (coreEffect l issue at_ st f).effects = st.effects ++ tail ∧
      (f.kind ≠ Workflow.EffectOpen → f.kind ≠ Workflow.EffectClose → f.kind ≠ Workflow.EffectMoot →
        ⟨partWorkflow, issue, f, default⟩ ∈ tail) := by
  unfold coreEffect
  split
  · exact ⟨_, rfl, fun h => absurd ‹_› h⟩
  · split
    · exact ⟨_, rfl, fun _ h => absurd ‹_› h⟩
    · split
      · exact ⟨_, rfl, fun _ _ h => absurd ‹_› h⟩
      · exact ⟨_, rfl, fun _ _ _ => List.mem_singleton_self _⟩

theorem coreFold_has (l : Limits) (issue : String) (at_ : Time) :
    ∀ (fs : List Workflow.Effect) (st : WorkflowRouting),
      (∃ tail, (fs.foldl (coreEffect l issue at_) st).effects = st.effects ++ tail) ∧
      ∀ f ∈ fs, f.kind ≠ Workflow.EffectOpen → f.kind ≠ Workflow.EffectClose →
        f.kind ≠ Workflow.EffectMoot →
        ⟨partWorkflow, issue, f, default⟩ ∈ (fs.foldl (coreEffect l issue at_) st).effects
  | [], st => ⟨⟨[], (List.append_nil _).symm⟩, fun f hf => by simp at hf⟩
  | f :: fs, st => by
    rw [List.foldl_cons]
    obtain ⟨tail, ht, hin⟩ := coreEffect_effects l issue at_ st f
    obtain ⟨⟨tail', ht'⟩, hall⟩ := coreFold_has l issue at_ fs (coreEffect l issue at_ st f)
    refine ⟨⟨tail ++ tail', by rw [ht', ht, List.append_assoc]⟩, ?_⟩
    intro g hg h1 h2 h3
    rcases List.mem_cons.1 hg with rfl | hg'
    · rw [ht', ht]
      exact List.mem_append_left _ (List.mem_append_right _ (hin h1 h2 h3))
    · exact hall g hg' h1 h2 h3

/-- The core's Stop reaches the routed step's effects, named with the issue whose core answers. -/
theorem stop_routed (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (f : Workflow.Effect)
    (hf : f ∈ answer s e) (hk : f.kind = Workflow.EffectStop) :
    ⟨partWorkflow, answeredIssue e, f, default⟩ ∈ (stepWorkflow l s e).2 := by
  by_cases hp : e.part = partWorkflow
  · rw [(answer_workflow hp).1] at hf
    unfold coreAnswer at hf
    split at hf
    · rename_i h
      obtain ⟨-, hfound⟩ := h
      simp only [stepWorkflow, hp, ↓reduceIte, answeredIssue]
      unfold core
      simp only [hfound, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      exact (coreFold_has l e.issue e.workflow.«at» _ _).2 f hf
        (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide)
    · simp at hf
  · by_cases hr : e.part = partTable ∧ reachesWork s.table e.table = true
    · rw [(answer_point hr.1 hr.2).1] at hf
      rw [route_table l s e hr.1]
      rcases table_cases l ⟨s, []⟩ e.table with ⟨hn, _⟩ | ⟨-, hw, _⟩ | ⟨x, -, -, -, -, -, -, he⟩
      · exact absurd (Or.inl ((reachesWork_iff _ _).1 hr.2).1) hn
      · obtain ⟨a, ha, hka⟩ := reaches_work_point l s.table e.table hr.2
        exact absurd hka (hw a ha)
      · rw [he]
        simp only [give]
        apply List.mem_append_left
        unfold pointAnswer at hf
        unfold pointRoute
        cases hpi : pointIssue e.table.ref with
        | none => rw [hpi] at hf; simp at hf
        | some issue =>
          rw [hpi] at hf
          have hai : answeredIssue e = issue := by simp [answeredIssue, hp, hpi]
          rw [hai]
          by_cases hfound : (issueIndex s.issues issue).2 = true
          · simp only [hfound, ↓reduceIte] at hf
            unfold core
            simp only [hfound, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
            exact (coreFold_has l issue _ _ _).2 f hf
              (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide)
          · simp [hfound] at hf
    · rw [answer_none hp hr] at hf; simp at hf

theorem issue_found (s : WorkflowState) (issue : String) (h : (issueIndex s.issues issue).2 = true) :
    (s.issues.getD (issueIndex s.issues issue).1 default).issue = issue := by
  have := (Workflow.binarySearchFunc_found h).2
  exact Std.LawfulEqOrd.eq_of_compare this

/-- A notice obligation the routed workflow step makes is the obligation of a Stop the step routes. -/
theorem new_notice_stop (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table)
    (id : ID) (hid : id.kind = Workflow.ObligationNotice) (x : Entry)
    (hx : find? id (stepWorkflow l s e).1.table.entries = some x) (hn : find? id s.table.entries = none) :
    ∃ g ∈ (stepWorkflow l s e).2, isStop g = true ∧ stopRef g = id := by
  obtain ⟨evs, hF, hev⟩ := route_follows l s e
  have ht := hF.1
  simp only at ht
  rw [ht] at hx
  obtain ⟨ev, hmem, hk, hoid, -⟩ := run_made l id evs _ x hinv hx hn
  rcases hev ev hmem with ⟨-, g, hg, hcg⟩ | ⟨-, rfl, hs⟩ | ⟨-, hoc⟩
  · rcases c5Event_some hcg with ⟨hgk, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩
    · have hgo : openID g.open = id := by simpa [openEvent] using hoid
      obtain ⟨-, hfound, heqa⟩ := answer_eq hg
      have hstep := (mem_answer hg).2
      obtain ⟨f, hf, hexp⟩ := paired_open_prev _ (Workflow.step_good _ _).1 g hstep hgk
      have hokind : g.open.kind = Workflow.ObligationNotice := by
        have := congrArg ID.kind hgo
        simpa [openID] using this.trans hid
      obtain ⟨hfk, hfo⟩ := expects_notice hexp hokind
      have hfa : f ∈ answer s e := by rw [heqa]; exact hf
      refine ⟨⟨partWorkflow, answeredIssue e, f, default⟩, stop_routed l s e f hfa hfk, ?_, ?_⟩
      · simp [isStop, hfk]
      · rw [← hgo, hfo, issue_found s (answeredIssue e) hfound]
        rfl
    · simp [closeEvent] at hk
    · simp [mootEvent] at hk
  · rcases hs with h | h | h <;> rw [hk] at h <;> exact absurd h (by decide)
  · rw [hk] at hoc; exact absurd hoc (by decide)

/-- info: 'Daemon.WorkflowDeliveryWitness.paired_open_prev' depends on axioms: [propext] -/
#guard_msgs in #print axioms paired_open_prev
/-- info: 'Daemon.WorkflowDeliveryWitness.expects_notice' depends on axioms: [propext] -/
#guard_msgs in #print axioms expects_notice
/--
info: 'Daemon.WorkflowDeliveryWitness.stop_routed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stop_routed
/--
info: 'Daemon.WorkflowDeliveryWitness.issue_found' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms issue_found
/--
info: 'Daemon.WorkflowDeliveryWitness.new_notice_stop' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms new_notice_stop
end Daemon.WorkflowDeliveryWitness
