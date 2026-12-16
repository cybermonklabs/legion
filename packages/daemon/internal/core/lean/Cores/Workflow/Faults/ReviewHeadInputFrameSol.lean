import Cores.Workflow.Faults.ReviewHeadWholeSol

/-! The otherwise arm preserves non-inputs, but leaves unrelated fields of returned inputs free. -/
namespace Workflow.Faults.ReviewHeadInputFrameSol

open Workflow Workflow.Rows Workflow.Rows.HeadFailed
open Workflow.Faults.HeadFailedIgnored Workflow.Faults.ReviewHeadWholeSol

def source : State := integration aThroughF
def failure : HeadFailed := ciAt "f" "f1"
def event : Event := NewHeadFailed 200 failure
def original := step source event

def bad :=
  ({ original.1 with tasks := putTask original.1.tasks 0 { original.1.tasks.getD 0 default with needs := ["unrelated"] } }, original.2)

noncomputable def forgetInputFrame : StepFn := by
  classical
  exact fun s ev => if s = source ∧ ev = event then bad else step s ev

theorem source_contract : PlanContract source := by
  unfold PlanContract Contract ImplementsAtSteps ImplFirst
  decide

theorem selected_case : forgetInputFrame source event = bad := by
  classical
  simp [forgetInputFrame]

theorem other_case (s : State) (ev : Event) (h : ¬ (s = source ∧ ev = event)) : forgetInputFrame s ev = step s ev := by
  classical
  unfold forgetInputFrame
  rw [ite_eq_right h]

theorem forgotten_input_frame_satisfies_whole (hstep : ReviewedWhole step) : ReviewedWhole forgetInputFrame := by
  intro s at_ hf hc
  classical
  by_cases h : s = source ∧ NewHeadFailed at_ hf = event
  · obtain ⟨rfl, hev⟩ := h
    have hat : at_ = 200 := congrArg Event.«at» hev
    have hhf : hf = failure := congrArg Event.headFailed hev
    subst at_
    subst hf
    have hselected : forgetInputFrame source (NewHeadFailed 200 failure) = bad := selected_case
    rw [hselected]
    have hcur : CurrentHead source failure := by decide
    have himp : implements (named source failure) = false := by decide
    have hnot : ¬ ∀ x ∈ implementationInputs source.tasks (named source failure), OnMain (taskOf source.tasks x).1 := by decide
    obtain ⟨hend, himpl, hcancel, hwait⟩ := (hstep source 200 failure hc).2 hcur
    refine ⟨fun hn => False.elim (hn hcur), fun _ => ⟨hend, ?_, ?_, ?_⟩⟩
    · intro hi
      exact False.elim (Bool.noConfusion (himp.symm.trans hi))
    · intro _ hall
      exact False.elim (hnot hall)
    · intro hi hall
      obtain ⟨hlen, hd, hst, hw, hj, hji, hframe, hex⟩ := hwait hi hall
      have hlenOriginal : original.1.tasks.length = source.tasks.length := hlen
      have hk : 0 < original.1.tasks.length := by
        rw [hlenOriginal]
        decide
      refine ⟨by simpa [bad, putTask] using hlenOriginal, hd, ?_, ?_, ?_, ?_, ?_, hex⟩
      · change ((putTask original.1.tasks 0 _).getD 1 default).state = _
        rw [putTask_getD_ne (by decide : 1 ≠ 0)]
        exact hst
      · change ((putTask original.1.tasks 0 _).getD 1 default).wait = _
        rw [putTask_getD_ne (by decide : 1 ≠ 0)]
        exact hw
      · change ((putTask original.1.tasks 0 _).getD 1 default).joinedHead = _
        rw [putTask_getD_ne (by decide : 1 ≠ 0)]
        exact hj
      · change ((putTask original.1.tasks 0 _).getD 1 default).joinedInputs = _
        rw [putTask_getD_ne (by decide : 1 ≠ 0)]
        exact hji
      · intro j hlt hne
        by_cases hz : j = 0
        · subst j
          have hold := hframe 0 (by decide) (by decide)
          constructor
          · intro hg
            obtain ⟨hr, he, hs⟩ := hold.1 hg
            refine ⟨?_, ?_, hs⟩
            · change Returned true _ ((putTask original.1.tasks 0 _).getD 0 default)
              rw [putTask_getD_self hk]
              exact hr
            · change InputEntered _ ((putTask original.1.tasks 0 _).getD 0 default)
              rw [putTask_getD_self hk]
              exact he
          · intro hng
            exact False.elim (hng (by decide))
        · change ((Goes _ _ → Returned true _ ((putTask original.1.tasks 0 _).getD j default) ∧
              InputEntered _ ((putTask original.1.tasks 0 _).getD j default) ∧ _) ∧
              (¬ Goes _ _ → (putTask original.1.tasks 0 _).getD j default = _))
          rw [putTask_getD_ne hz]
          exact hframe j hlt hne
  · rw [other_case s (NewHeadFailed at_ hf) h]
    exact hstep s at_ hf hc

theorem returned_input_dependencies_changed :
    (original.1.tasks.getD 0 default).needs = [] ∧
    ((forgetInputFrame source event).1.tasks.getD 0 default).needs = ["unrelated"] := by
  rw [selected_case]
  decide

def changeNonInput : StepFn := fun s ev =>
  let out := step s ev
  ({ out.1 with tasks := putTask out.1.tasks 2 { out.1.tasks.getD 2 default with needs := ["unrelated"] } }, out.2)

theorem non_input_frame_is_enforced : ¬ HeadFailedWhole changeNonInput := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, hwait⟩ := (h source 200 failure source_contract).2.1 (by decide) (by decide)
  obtain ⟨_, _, _, hframe, _⟩ := hwait (by decide) (by decide)
  have hf := (hframe 2 (by decide) (by decide)).1 (by decide)
  exact absurd hf (by decide)

/-- A weaker consequence of validation, not an exact encoding of every validator refusal. -/
def widerTask : Task :=
  { (Workflow.Rows.Fixtures.task "w" [Workflow.Rows.Fixtures.coder,
    { (default : LineStep) with phase := Accepting, role := "acceptance", owner := true },
    Workflow.Rows.Fixtures.implementer] 1) with pullHead := "h" }

theorem impl_first_is_a_weaker_domain : PlanContract (Workflow.Rows.Fixtures.issue [widerTask] []) := by
  unfold PlanContract Contract ImplementsAtSteps ImplFirst
  decide

#print axioms forgotten_input_frame_satisfies_whole
#print axioms returned_input_dependencies_changed
#print axioms non_input_frame_is_enforced
#print axioms impl_first_is_a_weaker_domain

end Workflow.Faults.ReviewHeadInputFrameSol
