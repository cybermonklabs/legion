import Cores.Notice.Cases

/-!
# H1: a publish answered 200 `holder` read as a session having taken the notice

Today: the daemon reads a publish the listener answers 200 with a holder, and does not keep, as
`reached` (`noticeOutcome`, `internal/daemon/notice_core.go:366-367` on `origin/infra-3570/notice-core`
`53fce86d`: `case err == nil: return notice.Outcome{Kind: notice.Reached}`), and the core ends the
notice. That answer says only that the stream stored the publish on the holder's agent subject. The
holder can lose the role before its session acknowledges the frame. Envoy's takeover then copies the
frame onto the role's kept lane, and if no session takes that copy, it expires and goes back as a
dead letter. LEGION decided for #10420 (2026-12-18 15:35Z and 15:58Z) that the answer is `held` with
its receipt owed, and that only Envoy's take receipt says a session took the notice.

The plant: the model with a publish answered 200 `holder` (`stored`) ending the notice, as today's
daemon and core do together. It breaks `NoNoticeDropped` clause 1 (`refutes`): at that answer the
plant removes the notice, with no receipt, no issue write and no alert. It breaks
`NoticeReachesSomeone` clause 6, G6 (`refutes_reach`): in the run where the holder loses the role
before it acknowledges and the takeover's copy dead-letters at 12, every publish answered within
1 ms, the notice reaches no one by 16, the raise's time plus the bound plus 1. `control` and
`control_reach` prove that the model meets the same instances: it holds the notice at the answer,
and writes it on its issue with one alert at the dead letter.

Restated for the owner's answer of 2026-12-19
(dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39, with LEGION's rulings of 00:49Z
and 00:52-00:59Z): a notice that reached no session goes onto its issue page with one alert, and no
longer to the controller, so `control_reach` now has the model write the notice on its issue with
its alert at the dead letter, where before it published the notice to the controller there. The
plant and the witnesses are as before; the witness's notice lost its `escalated` field with the
controller stage.
-/

namespace Notice.Faults.H1HolderReached

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    result := fun l s x o => if o = .stored then (none, []) else onResult l s x o }

def step : StepFn := rules.step

def before : State := after [ctlUp, role1 up, .raise 1 r1 .plain 0]
def storedAnswer : Event := .result 1 1 .stored 1

/-- The notice `before` holds: published once to role 1, at 0, awaiting the answer. -/
def waiting : Notice := ⟨1, r1, .plain, 0, 1, 0, true⟩

/-- Clause 1 fails for the plant at the 200 `holder` answer: it removes the held notice with no
receipt, no issue write and no alert. -/
theorem refutes : ¬ NoNoticeDropped step := by
  intro h
  exact absurd (h.1 l before storedAnswer 1 waiting (by decide) (by decide)) (by decide)

/--
info: 'Notice.Faults.H1HolderReached.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 1: it keeps the notice at role 1, its publish
answered and its receipt owed. The plant removes it and writes nothing. -/
theorem control : find 1 before.notices = some waiting ∧
    find 1 (Notice.step l before storedAnswer).1.notices = some { waiting with awaiting := false } ∧
    (Notice.step l before storedAnswer).2 = [] ∧
    find 1 (step l before storedAnswer).1.notices = none ∧ (step l before storedAnswer).2 = [] := by
  decide

/--
info: 'Notice.Faults.H1HolderReached.control' does not depend on any axioms
-/
#guard_msgs in #print axioms control

/-- Published to role 1 at 0 and answered 200 `holder` at 1; the holder lost the role before its
session acknowledged the frame, and the takeover's copy on role 1's kept lane dead-letters at 12;
a tick at 16. -/
def evs : List Event :=
  [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .stored 1, .expired 1 r1 12, .tick 16]

/-- Clause 6 fails for the plant in `evs`, whose every publish is answered within 1 ms: from the
raise (event 2, at 0) to event 5 (at 16, the raise's time plus the bound plus 1), no receipt comes
and the plant never writes the notice on its issue. -/
theorem refutes_reach : ¬ NoticeReachesSomeone step := by
  intro h
  obtain ⟨m, hi, hj, hm⟩ := h.2.2.2.2.2.1 l evs 1 2 1 r1 .plain 0 5 (.tick 16)
    (monotone_of_pairwise (by decide)) (by decide) (by decide) (by decide) (by decide) (by decide)
    (by decide)
  obtain rfl | rfl | rfl | rfl : m = 2 ∨ m = 3 ∨ m = 4 ∨ m = 5 := by omega
  all_goals exact absurd hm (by decide)

/--
info: 'Notice.Faults.H1HolderReached.refutes_reach' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes_reach

/-- The model meets the same instance of clause 6: it writes the notice on its issue with one alert
at the dead letter (event 4). The plant drops it at the answer and does nothing at the dead
letter. -/
theorem control_reach : MovesOn 1 (effectsAt Notice.step l evs 4) ∧
    effectsAt Notice.step l evs 4 = [.issue 1, .alert 1] ∧
    effectsAt step l evs 3 = [] ∧ (stateAt step l evs 4).notices = [] ∧
    effectsAt step l evs 4 = [] ∧ effectsAt step l evs 5 = [] := by
  decide

/--
info: 'Notice.Faults.H1HolderReached.control_reach' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control_reach

end Notice.Faults.H1HolderReached
