import Cores.Notice.Spec

/-!
# The notice core's cases: what the step does with each holder, result and keep

Each example runs the step from the empty state under a keep of 10 ms, an Envoy expiry lag of 5 ms
and a grain of 1 ms (`l`), so the bound is 15 ms and flooring to the grain changes nothing, and is
checked by `decide`, so the Go core's table test can copy the events and the expected effects from
here. Role 1 is the recipient. `up` is a running, eligible holder; `ctlUp` tells the core the
controller runs, which changes nothing for a notice addressed to a role: no agent carries it, so
where its recipient cannot take it, it goes onto its issue page with one alert whether or not the
controller runs (the owner's answer of 2026-12-19). The planted faults (`Cores/Notice/Faults`) take
their witnesses from these states, and `Cores/Notice/ExpiryRows` holds the cases of Envoy's dead
letter, of its take receipt and of the grain, under the deployed limits.
-/

namespace Notice.Cases

open Notice

def l : Limits := ⟨10, 5, 1⟩

def up : Holder := ⟨.running, true, false⟩
def startable : Holder := ⟨.startable, true, false⟩
def held (st : HolderState) : Holder := ⟨st, true, false⟩

def r1 : Target := .role 1
def ctlUp : Event := .holder .controller up 0
def role1 (h : Holder) : Event := .holder r1 h 0

/-- The state after `es` under the model, from the empty state. -/
def after (es : List Event) : State := runOf step l State.init es

/-- The effects of the last event of `es` under the model. -/
def lastEffects (es : List Event) : List Effect :=
  match es.reverse with
  | [] => []
  | e :: rest => (step l (after rest.reverse) e).2

/-- A run whose events' times rise pairwise keeps runner time from going back: the run-level
statements' premise, for a concrete run, by `decide` on the pairwise check. -/
theorem monotone_of_pairwise {evs : List Event} (h : evs.Pairwise fun a b => a.time ≤ b.time) :
    Monotone evs := by
  intro a b ea eb hab ha hb
  obtain ⟨ha', rfl⟩ := List.getElem?_eq_some_iff.mp ha
  obtain ⟨hb', rfl⟩ := List.getElem?_eq_some_iff.mp hb
  rcases Nat.lt_or_eq_of_le hab with hlt | rfl
  · exact List.pairwise_iff_getElem.mp h a b ha' hb' hlt
  · exact Nat.le_refl _

/-- info: 'Notice.Cases.monotone_of_pairwise' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms monotone_of_pairwise

/-! ## A raise, by the recipient's holder -/

/-- A running, eligible recipient: the notice is delivered, and nothing starts. -/
example : lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0] = [.deliver 1 1 1 10] := by decide

/-- A startable recipient: the notice is delivered, and a session is wanted for it. -/
example : lastEffects [ctlUp, role1 startable, .raise 1 r1 .plain 0] =
    [.deliver 1 1 1 10, .start 1 r1] := by decide

/-- A running role outside the workflow takes only the live-only notice. -/
example :
    lastEffects [role1 ⟨.running, false, true⟩, .raise 1 r1 .plain 0] = [.issue 1, .alert 1] ∧
    lastEffects [role1 ⟨.running, false, true⟩, .raise 1 r1 .livePlain 0] = [.deliver 1 1 1 10] := by
  decide

/-- A holder becoming startable starts only for the ordinary notice at the same role. -/
example :
    lastEffects [role1 ⟨.running, true, true⟩, .raise 1 r1 .plain 0, .raise 2 r1 .liveUpgrade 0,
      .holder r1 startable 1] = [.start 1 r1] ∧
    lastEffects [role1 startable, .raise 2 r1 .livePlain 0] = [.issue 2, .alert 2] ∧
    lastEffects [role1 ⟨.running, false, false⟩, .raise 2 r1 .livePlain 0] = [.issue 2, .alert 2] := by
  decide

/-- A suspended, not admitted, not startable, absent, or ineligible recipient: the notice goes onto
its issue page with one alert at once, and the controller gets nothing, though it runs (F1, F3, F4,
F5, F6, R3). -/
example : lastEffects [ctlUp, role1 (held .suspended), .raise 1 r1 .plain 0] = [.issue 1, .alert 1] ∧
    lastEffects [ctlUp, role1 (held .notAdmitted), .raise 1 r1 .plain 0] = [.issue 1, .alert 1] ∧
    lastEffects [ctlUp, role1 (held .notStartable), .raise 1 r1 .plain 0] = [.issue 1, .alert 1] ∧
    lastEffects [ctlUp, role1 (held .none), .raise 1 r1 .plain 0] = [.issue 1, .alert 1] ∧
    lastEffects [ctlUp, .raise 1 r1 .plain 0] = [.issue 1, .alert 1] ∧
    lastEffects [ctlUp, role1 ⟨.running, false, false⟩, .raise 1 r1 .plain 0] = [.issue 1, .alert 1] := by
  decide

/-- A recipient that cannot take the notice, with no controller: the same, and the core holds
nothing. -/
example : lastEffects [role1 (held .suspended), .raise 1 r1 .plain 0] = [.issue 1, .alert 1] ∧
    (after [role1 (held .suspended), .raise 1 r1 .plain 0]).notices = [] := by decide

/-- A notice addressed to the controller publishes if the controller is running and eligible.
Otherwise it goes to its issue and alert; the notice cannot launch the controller. -/
example : lastEffects [ctlUp, .raise 1 .controller .plain 0] = [.escalate 1 1 10] ∧
    (after [.holder .controller startable 0]).controller.state = .notStartable ∧
    lastEffects [.holder .controller startable 0, .raise 1 .controller .plain 0] =
      [.issue 1, .alert 1] ∧
    lastEffects [.raise 1 .controller .plain 0] = [.issue 1, .alert 1] := by decide

/-- An upgrade notice its recipient cannot take: written on the issue with one alert, never sent to
the controller (U1); one addressed to the controller is too. One its recipient takes is delivered.
These are as before the owner's answer, which gave every notice the upgrade notice's way. -/
example : lastEffects [ctlUp, role1 (held .notStartable), .raise 1 r1 .upgrade 0] =
      [.issue 1, .alert 1] ∧
    lastEffects [ctlUp, .raise 1 .controller .upgrade 0] = [.issue 1, .alert 1] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .upgrade 0] = [.deliver 1 1 1 10] := by decide

/-- A raise of an id the core holds changes nothing. -/
example : lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .raise 1 r1 .plain 1] = [] := by decide

/-! ## The bound, and the answer a publish awaits -/

/-- The notice reached no session of its recipient and no dead letter came (Envoy down): Envoy
kept it (`held`, at 1), and it goes onto its issue page with one alert at the first event at or
past the keep plus the lag (R2), after which the core holds nothing. A notice addressed to the
controller does the same at its bound, and so does an upgrade notice. -/
example : lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .tick 14] = [] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .tick 15] =
      [.issue 1, .alert 1] ∧
    (after [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .tick 15]).notices = [] ∧
    lastEffects [ctlUp, .raise 1 .controller .plain 0, .result 1 1 .held 1, .tick 14] = [] ∧
    lastEffects [ctlUp, .raise 1 .controller .plain 0, .result 1 1 .held 1, .tick 15] =
      [.issue 1, .alert 1] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .upgrade 0, .result 1 1 .held 1, .tick 15] =
      [.issue 1, .alert 1] := by
  decide

/-- A notice whose publish has no answer stays put (#10368): at the bound, and when its recipient
stops taking it, nothing moves it; the answer's step moves it on at once. -/
example : lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .tick 15] = [] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .tick 15, .result 1 1 .held 16] =
      [.issue 1, .alert 1] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .holder r1 ⟨.running, false, false⟩ 1] = [] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .holder r1 ⟨.running, false, false⟩ 1,
      .result 1 1 .held 2] = [.issue 1, .alert 1] := by
  decide

/-- A later notice to the same recipient is delivered at once and has its own bound: no fence (F2). -/
example : lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .raise 2 r1 .plain 1] =
      [.deliver 2 1 1 10] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .raise 2 r1 .plain 1, .result 1 1 .held 1,
      .result 2 1 .held 2, .tick 15, .tick 16] = [.issue 2, .alert 2] := by decide

/-- A keep of 0, a lag of 0 and a grain of 1: the publish waits for its answer, and the answer moves
the notice onto its issue page; a later answer finds nothing. -/
example : (step ⟨0, 0, 1⟩ (runOf step ⟨0, 0, 1⟩ State.init [ctlUp, role1 up])
      (.raise 1 r1 .plain 0)).2 = [.deliver 1 1 1 0] ∧
    (step ⟨0, 0, 1⟩ (runOf step ⟨0, 0, 1⟩ State.init [ctlUp, role1 up, .raise 1 r1 .plain 0])
      (.result 1 1 .held 0)).2 = [.issue 1, .alert 1] ∧
    (step ⟨0, 0, 1⟩ (runOf step ⟨0, 0, 1⟩ State.init [ctlUp, role1 up, .raise 1 r1 .plain 0,
      .result 1 1 .held 0]) (.result 1 2 .held 0)).2 = [] := by decide

/-! ## Envoy's answers -/

/-- The stream stored the publish on the holder's agent subject (200 `holder`): the notice waits
there, its receipt owed; Envoy's receipt, sent once the holder's session acknowledged the frame,
ends it with no effect (LEGION for #10420, 2026-12-18 15:35Z and 15:58Z). -/
example : lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .stored 1] = [] ∧
    ((after [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .stored 1]).notices.map
      (·.id)) = [1] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .stored 1, .taken 1 r1 2] = [] ∧
    (after [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .stored 1, .taken 1 r1 2]).notices =
      [] := by
  decide

/-- Envoy keeps it and no session took it yet: it waits (F11). -/
example : lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1] = [] ∧
    ((after [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1]).notices.map
      (·.id)) = [1] := by decide

/-- A refusal, for any reason, moves it onto its issue page at once, at a role (F7, F8, F9) and at
the controller. -/
example : lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 (.refused .mode) 1] =
      [.issue 1, .alert 1] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 (.refused .denied) 1] =
      [.issue 1, .alert 1] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 (.refused .message) 1] =
      [.issue 1, .alert 1] ∧
    lastEffects [ctlUp, .raise 1 .controller .plain 0, .result 1 1 (.refused .message) 1] =
      [.issue 1, .alert 1] := by decide

/-- A failed publish goes again, as often as it fails, and its bound stays: no copy limit (F10). A
failed answer at or past the bound moves it on instead. -/
example : lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 1,
      .result 1 2 .failed 2, .result 1 3 .failed 3, .result 1 4 .failed 4] = [.deliver 1 1 5 6] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 1,
      .result 1 2 .failed 2, .result 1 3 .failed 15] = [.issue 1, .alert 1] := by decide

/-- An answer to an earlier publish changes nothing. -/
example : lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 1,
    .result 1 1 .stored 2] = [] ∧
    ((after [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 1,
      .result 1 1 .stored 2]).notices.map (·.id)) = [1] := by decide

/-! ## The holder changes -/

/-- The recipient stops while the notice waits, its publish answered: Legion can start it, so a
session is wanted. It is suspended, its tree finishes, or its start fails: the notice goes onto its
issue page at once (F1, F5). -/
example : lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1,
      .holder r1 startable 2] = [.start 1 r1] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1,
      .holder r1 (held .suspended) 2] = [.issue 1, .alert 1] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1,
      .holder r1 ⟨.running, false, false⟩ 2] = [.issue 1, .alert 1] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1,
      .holder r1 (held .notStartable) 2] = [.issue 1, .alert 1] := by decide

/-- The controller stops taking notices while one addressed to it waits there, its publish
answered: onto its issue page at once. -/
example : lastEffects [ctlUp, .raise 1 .controller .plain 0, .result 1 1 .held 1,
    .holder .controller (held .none) 2] = [.issue 1, .alert 1] := by decide

/-- A proven-unsent notice can be withdrawn even when its failed publish left no time to retry. -/
example :
    let g : Limits := ⟨10, 5, 2⟩
    let es := [role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 9]
    let s := runOf step g State.init es
    let withdrawn := step g s (.withdrawUnsent 1 10)
    s.notices.map Notice.awaiting = [false] ∧ withdrawn.2 = [] ∧ withdrawn.1.notices = [] ∧
    (step g withdrawn.1 (.tick 15)).2 = [] := by decide

/-- A known-unsent withdrawal settles the pending request within the bound without an Envoy answer. -/
example :
    let es := [role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 1, .withdrawUnsent 1 2, .tick 16]
    AnswersWithin step l es 1 ∧ ¬ AnswerAt es 3 1 2 := by decide

end Notice.Cases
