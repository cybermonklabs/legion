import Engine.FleetRuleControls
import Engine.OpaqueMerge
import Engine.OpaqueModeDrain

namespace Engine.V7.RuleRunner

open TimedFleet

-- The runner interleaves the fleet with the two opaque observations called out
-- by R12. Neither observation gives the daemon a Git tree or an A1 cursor.
structure State where
  fleet : TimedFleet.State
  merge : OpaqueMerge.State
  mode : OpaqueModeDrain.State

structure Rules where
  fleet : Audit.Variant := .original
  merge : OpaqueMerge.Variant := .original
  mode : OpaqueModeDrain.Variant := .original

inductive Event where
  | fleet (event : TimedFleet.Event)
  | merge (event : OpaqueMerge.Event)
  | mode (event : OpaqueModeDrain.Event)

inductive Step (rules : Rules) : State → Part → Event → State → Prop where
  | fleet (s : State) {p e t} (move : Audit.MoveWith rules.fleet s.fleet p e t) :
      Step rules s p (.fleet e) { s with fleet := t }
  | merge (s : State) {p e t} (move : OpaqueMerge.Step rules.merge s.merge p e t) :
      Step rules s p (.merge e) { s with merge := t }
  | mode (s : State) {p e t} (move : OpaqueModeDrain.Step rules.mode s.mode p e t) :
      Step rules s p (.mode e) { s with mode := t }

abbrev Path (rules : Rules) := Fleet.Path (Step rules)

/-- The opaque transitions stutter in the fleet engine and vice versa, so
    the certificate names the actual subtrace in the composed runner. -/
theorem mergeTraceEmbeds {rules : Rules} {a b : OpaqueMerge.State}
    (trace : OpaqueMerge.Trace rules.merge a b) (fleet : TimedFleet.State) (mode : OpaqueModeDrain.State) :
    Path rules ⟨fleet, a, mode⟩ ⟨fleet, b, mode⟩ := by
  induction trace with
  | initial => exact .initial
  | next _ move ih => exact .next ih (.merge _ move)

theorem modeTraceEmbeds {rules : Rules} {a b : OpaqueModeDrain.State}
    (trace : OpaqueModeDrain.Path rules.mode a b) (fleet : TimedFleet.State) (merge : OpaqueMerge.State) :
    Path rules ⟨fleet, merge, a⟩ ⟨fleet, merge, b⟩ := by
  induction trace with
  | initial => exact .initial
  | next _ move ih => exact .next ih (.mode _ move)

theorem mergeTraceProjects {rules : Rules} {a b : State} (trace : Path rules a b) :
    OpaqueMerge.Trace rules.merge a.merge b.merge := by
  induction trace with
  | initial => exact .initial
  | next _ move ih =>
    cases move
    · exact ih
    · exact .next ih (by assumption)
    · exact ih

theorem modeTraceProjects {rules : Rules} {a b : State} (trace : Path rules a b) :
    OpaqueModeDrain.Path rules.mode a.mode b.mode := by
  induction trace with
  | initial => exact .initial
  | next _ move ih =>
    cases move
    · exact ih
    · exact ih
    · exact .next ih (by assumption)

theorem protectedMergeSafe {a b : State} {base : OpaqueMerge.Base} {policy : OpaqueMerge.Policy}
    {landing : OpaqueMerge.Landing} (initial : a.merge = OpaqueMerge.initial base policy)
    (trace : Path {} a b) (landed : b.merge.phase = .landed landing) : landing.safe := by
  have seen := mergeTraceProjects trace
  rw [initial] at seen
  exact OpaqueMerge.mergeSafety seen landed

theorem modeStepSafe {a b c : State} {mode : OpaqueModeDrain.Mode} {owner : Part} {event : OpaqueModeDrain.Event}
    (initial : a.mode = OpaqueModeDrain.initial mode) (trace : Path {} a b)
    (step : Step {} b owner (.mode event) c) : OpaqueModeDrain.OneDeciderStep b.mode event c.mode := by
  have seen := modeTraceProjects trace
  rw [initial] at seen
  cases step
  exact OpaqueModeDrain.original_step_safe seen (by assumption)

structure Run (rules : Rules) where
  state : Nat → State
  owner : Nat → Part
  event : Nat → Event
  valid : ∀ n, Step rules (state n) (owner n) (event n) (state (n + 1))

def embedFleetRun {rules : Rules} (run : Audit.Run rules.fleet) (merge : OpaqueMerge.State)
    (mode : OpaqueModeDrain.State) : Run rules where
  state n := ⟨run.state n, merge, mode⟩
  owner := run.owner
  event n := .fleet (run.event n)
  valid n := .fleet _ (run.valid n)

def MergeControl (mutation : OpaqueMerge.Variant) (fleet : TimedFleet.State)
    (mode : OpaqueModeDrain.State) : Prop :=
  ∃ before good bad : State, ∃ reason : OpaqueMerge.Refusal, ∃ landing : OpaqueMerge.Landing,
    before.fleet = fleet ∧ before.mode = mode ∧
    Path {} before good ∧ Path { merge := mutation } before bad ∧
    good.merge.phase = .refused reason ∧ bad.merge.phase = .landed landing ∧ ¬ landing.safe

private theorem embedMergeControl {mutation : OpaqueMerge.Variant} {start good bad : OpaqueMerge.State}
    {reason : OpaqueMerge.Refusal} {landing : OpaqueMerge.Landing}
    (fleet : TimedFleet.State) (mode : OpaqueModeDrain.State)
    (original : OpaqueMerge.Trace .original start good) (mutant : OpaqueMerge.Trace mutation start bad)
    (refused : good.phase = .refused reason) (landed : bad.phase = .landed landing)
    (violation : ¬ landing.safe) : MergeControl mutation fleet mode :=
  ⟨_, _, _, reason, landing, rfl, rfl, mergeTraceEmbeds original fleet mode,
    mergeTraceEmbeds mutant fleet mode, refused, landed, violation⟩

theorem protectedMergeControls (fleet : TimedFleet.State) (mode : OpaqueModeDrain.State) :
    MergeControl .ignoresTestedBase fleet mode ∧
    MergeControl .skipsCompareAndSet fleet mode ∧ MergeControl .ignoresRetraction fleet mode := by
  obtain ⟨staleGood, staleBad, _, _, staleViolation⟩ := OpaqueMerge.staleTestedBaseControl
  obtain ⟨movedGood, movedBad, _, _, movedViolation⟩ := OpaqueMerge.skippedCompareAndSetControl
  obtain ⟨retractedGood, retractedBad, _, retractedViolation⟩ := OpaqueMerge.retractedBeforeAuthorizationControl
  exact ⟨embedMergeControl fleet mode staleGood staleBad rfl rfl staleViolation,
    embedMergeControl fleet mode movedGood movedBad rfl rfl movedViolation,
    embedMergeControl fleet mode retractedGood retractedBad rfl rfl retractedViolation⟩

def ModeControl (mutation : OpaqueModeDrain.Variant) (fleet : TimedFleet.State)
    (merge : OpaqueMerge.State) : Prop :=
  ∃ start before after : State, ∃ owner event,
    start.fleet = fleet ∧ start.merge = merge ∧
    Path {} start before ∧ Path { mode := mutation } start after ∧
    Step { mode := mutation } before owner (.mode event) after ∧
    ¬ OpaqueModeDrain.OneDeciderStep before.mode event after.mode

private theorem embedModeControl {mutation : OpaqueModeDrain.Variant} {start before after : OpaqueModeDrain.State}
    {owner : Part} {event : OpaqueModeDrain.Event}
    (fleet : TimedFleet.State) (merge : OpaqueMerge.State)
    (original : OpaqueModeDrain.Path .original start before)
    (mutant : OpaqueModeDrain.Path mutation start after)
    (step : OpaqueModeDrain.Step mutation before owner event after)
    (violation : ¬ OpaqueModeDrain.OneDeciderStep before event after) : ModeControl mutation fleet merge :=
  ⟨_, _, _, owner, event, rfl, rfl, modeTraceEmbeds original fleet merge,
    modeTraceEmbeds mutant fleet merge, .mode _ step, violation⟩

theorem opaqueModeControls (fleet : TimedFleet.State) (merge : OpaqueMerge.State) :
    ModeControl .uncheckedEpoch fleet merge ∧ ModeControl .uncheckedRecoveryDrain fleet merge := by
  obtain ⟨epochGood, epochBad, epochStep, epochViolation⟩ := OpaqueModeDrain.uncheckedEpoch_lateA1Start
  obtain ⟨drainGood, drainBad, drainStep, drainViolation⟩ :=
    OpaqueModeDrain.uncheckedRecoveryDrain_switchesWithoutDisposition
  exact ⟨embedModeControl fleet merge epochGood epochBad epochStep epochViolation,
    embedModeControl fleet merge drainGood drainBad drainStep drainViolation⟩

end Engine.V7.RuleRunner
