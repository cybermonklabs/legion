import Cores.Sessions.Proofs
import Cores.Sessions.Faults.Common

/-!
# Acceptance: `c5_waits` does not require the `Open` at a wait's re-open trigger

R7: "The return to `todo` or the resume creates them again as new episodes." `C5Waits` asks for
exactly one `Open` only at a `wait_declared`; at a return to the workflow or a resume it only
shapes whatever `Open` comes. `noReopen` is the copy's step that treats each return to the workflow
and each resume as a tick: it reopens no withdrawn wait. `noReopen_c5_waits` proves
`C5Waits noReopen`; `resume_opens_nothing` shows a withdrawn wait that the copy reopens at the
resume and the planted step does not.
-/

namespace Sessions.Acceptance.C5Reopen

open Sessions Sessions.Faults

def asTick (e : Event) : Event := { kind := EventTick, «at» := e.at }

def isReopen (e : Event) : Bool :=
  (e.kind == EventIssueFacts && e.issueFacts.status == Workflow) || (e.kind == EventPauseSet && e.paused == false)

def noReopen : StepFn := fun l s e => if isReopen e then step l s (asTick e) else step l s e

theorem noReopen_true {l : Limits} {s : State} {e : Event} (h : isReopen e = true) :
    noReopen l s e = step l s (asTick e) := by
  simp only [noReopen, h, ↓reduceIte]

theorem noReopen_false {l : Limits} {s : State} {e : Event} (h : isReopen e = false) :
    noReopen l s e = step l s e := by
  simp only [noReopen, h, Bool.false_eq_true, ↓reduceIte]

theorem reach_noReopen {l : Limits} {s : State} (h : Reach noReopen l s) : Reach step l s := by
  induction h with
  | init => exact .init
  | step e _ ih =>
    cases hre : isReopen e
    · rw [noReopen_false hre]; exact .step e ih
    · rw [noReopen_true hre]; exact .step _ ih

theorem asTick_kind (e : Event) : (asTick e).kind = EventTick := rfl

theorem noReopen_c5_waits : C5Waits noReopen := by
  intro l s e hr
  have hr' := reach_noReopen hr
  cases hre : isReopen e
  · have h := c5_waits l s e hr'
    dsimp only at h ⊢
    rw [noReopen_false hre]
    exact h
  · have h := c5_waits l s (asTick e) hr'
    dsimp only at h ⊢
    rw [noReopen_true hre]
    generalize step l s (asTick e) = R at h ⊢
    obtain ⟨ha, -, hc, hd, he, hf⟩ := h
    rw [asTick_kind] at ha hd he
    have hk : e.kind = EventIssueFacts ∨ e.kind = EventPauseSet := by
      simp only [isReopen, Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at hre
      rcases hre with ⟨h, -⟩ | ⟨h, -⟩
      · exact .inl h
      · exact .inr h
    refine ⟨?_, ?_, hc, ?_, ?_, hf⟩
    · intro x hx hx'
      rcases (ha x hx hx').2.2 with ⟨h1, -⟩ | ⟨h1, -⟩
      · exact absurd h1 (by decide)
      · simp only [reopening, asTick_kind] at h1
        rcases h1 with ⟨h1, -⟩ | ⟨h1, -⟩ <;> exact absurd h1 (by decide)
    · intro hw
      rcases hk with h | h <;> rw [h] at hw <;> exact absurd hw (by decide)
    · intro x hx hx'
      obtain ⟨h1, h2, h3⟩ := hd x hx hx'
      refine ⟨h1, h2, ?_⟩
      rcases h3 with ⟨h, -⟩ | ⟨h, -⟩ | ⟨ho, h | ⟨h, -⟩ | h⟩
      · exact absurd h (by decide)
      · exact absurd h (by decide)
      · exact absurd h (by decide)
      · exact absurd h (by decide)
      · exact .inr (.inr ⟨ho, .inr (.inr h)⟩)
    · intro x hx hx'
      rcases (he x hx hx').2.2 with ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ <;> exact absurd h (by decide)

/-! ## The concrete run: a wait declared under a pause, then the resume -/

def paused : List Event := [want 1 "w" "I" stepWant, { kind := EventPauseSet, «at» := 2, paused := true },
  { kind := EventWaitDeclared, «at» := 3, waitDeclared := { wait := "remind", agent := "w", run := "r", «for» := 900000 } }]

def resume : Event := { kind := EventPauseSet, «at» := 4, paused := false }

/-- The copy opens the withdrawn wait at the resume; the planted step opens nothing. -/
theorem resume_opens_nothing :
    (opens (step lf (runState step lf {} paused) resume).2).length = 1 ∧
    (opens (noReopen lf (runState noReopen lf {} paused) resume).2).length = 0 := by
  decide +kernel

#print axioms noReopen_c5_waits
#print axioms resume_opens_nothing

end Sessions.Acceptance.C5Reopen
