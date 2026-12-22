import Cores.Workflow.HandOffEndsWait

/-!
# The boot's adoption of the legacy waits and the stale hand-off

LegacyWaits' event (`infra-6532/legacy-agent-waits` 272041d9, LEGION's decision of 2026-12-18 03:49Z) is the boot's
one-time conversion of each task that runs and waits for its agent with no held start of its own (`legacyAgentWait`):
it holds that task's start as a busy entry holds it (`holdForAgent`), or clears a wait at no step of the line. Its
definitions are ported here word for word (`Step.lean:262-264`, `:793-818` at 272041d9), since that branch is not
below this one.

Does the boot reach the stale hand-off (a hand-off of a task that runs at the start's place and waits for its agent on
no held start of the generation, the progress proof's `HandOffNotStale`)? No: its output holds no such task
(LegacyWaits' `adopt_backs`: after the event every running task that waits for its agent has its held start), so the
hand-off after it finds a valid held start and changes nothing. Its input is exactly such a state (`stale_is_legacy`:
the sheet's `stale1` and the owed trace's `owedStale1` are legacy waits as the boot reads them), so a hand-off before
the boot would be the stale one. The rule covers that order: the hand-off ends the wait, and the boot after it finds
nothing to adopt.

- `boot_then_handoff`: on both traces the boot holds `a`'s start at generation 3 (withdrawing the owe that stood), and
  the hand-off after it changes nothing.
- `handoff_then_boot`: on both traces the hand-off ends `a`'s wait, and the boot after it changes nothing.
-/

namespace Workflow.Witnesses.HandOffLegacy

open Workflow Workflow.HandOffEndsWait

/-- LegacyWaits' `holdForAgent` (`Step.lean:262-264` at 272041d9). -/
def holdForAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) : Stepping :=
  let st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  waitAgent st t step start st.«at»

/-- LegacyWaits' `legacyAgentWait` (`Step.lean:793-796` at 272041d9). -/
def legacyAgentWait (s : State) (t : Task) : Bool :=
  t.state == TaskRunning && t.wait == WaitAgent &&
    !s.agentWaiters.any (fun w => w.task == t.id && w.place == t.«at» && w.episode != 0 &&
      w.generation == s.generation && invalidAgentWait s w == "")

/-- LegacyWaits' `adoptLegacyAgentWaits` (`Step.lean:808-818` at 272041d9). -/
def adoptLegacyAgentWaits (s : State) (at_ : Core.Time) : State × List Effect := Id.run do
  let mut st : Stepping := { s, effects := [], «at» := at_ }
  for t in s.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if legacyAgentWait st.s u then
      if (stepAt u u.«at»).2 then
        st := holdForAgent st u (stepAt u u.«at»).1 { (default : Owe) with claim := claimOf st.s u u.«at» }
      else
        st := { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks u.id).1 { u with wait := "" } }
  return (st.s, st.effects)

/-- The sheet's state and the owed trace's are legacy waits as the boot reads them: `a` runs and waits for its agent,
and its one held start is of generation 2. -/
theorem stale_is_legacy : legacyAgentWait stale1 staleTask = true ∧ legacyAgentWait owedStale1 staleTask = true := by
  decide +kernel

/-- The boot first: it holds `a`'s start at generation 3 (on the owed trace withdrawing the owe as entry superseded), so
`a` is no legacy wait after it, and the hand-off after it changes nothing. -/
theorem boot_then_handoff :
    (adoptLegacyAgentWaits stale1 100).1.agentWaiters.map (·.generation) = [3] ∧
      legacyAgentWait (adoptLegacyAgentWaits stale1 100).1 staleTask = false ∧
      step (adoptLegacyAgentWaits stale1 100).1 hand = ((adoptLegacyAgentWaits stale1 100).1, []) ∧
      (adoptLegacyAgentWaits owedStale1 100).1.agentWaiters.map (·.generation) = [3] ∧
      (adoptLegacyAgentWaits owedStale1 100).1.owed = [] ∧
      legacyAgentWait (adoptLegacyAgentWaits owedStale1 100).1 staleTask = false ∧
      step (adoptLegacyAgentWaits owedStale1 100).1 hand = ((adoptLegacyAgentWaits owedStale1 100).1, []) := by
  decide +kernel

/-- The hand-off first: the rule ends `a`'s wait (owing its start, or keeping the owe that stood), and the boot after it
finds no legacy wait and changes nothing. -/
theorem handoff_then_boot :
    adoptLegacyAgentWaits (step stale1 hand).1 101 = ((step stale1 hand).1, []) ∧
      adoptLegacyAgentWaits (step owedStale1 hand).1 101 = ((step owedStale1 hand).1, []) := by
  decide +kernel

/-- info: 'Workflow.Witnesses.HandOffLegacy.stale_is_legacy' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_is_legacy
/-- info: 'Workflow.Witnesses.HandOffLegacy.boot_then_handoff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms boot_then_handoff
/-- info: 'Workflow.Witnesses.HandOffLegacy.handoff_then_boot' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_then_boot

end Workflow.Witnesses.HandOffLegacy
