import Cores.Workflow.LegacyWaitsTable

/-!
# LegacyWaitSkipped: the boot converts no legacy wait, or holds one at no step

LEGION's decision of 2026-12-18 03:49Z, into #10082: the boot converts each wait for an agent the release before #10082
left on its row alone (`step_wait = 'agent'`, `agent_wait_effect = 0`) with the core event `adoptLegacyAgentWaits`.

`stepSkip` is today's `infra-3570/daemon-cutover` 3e5132c7: `daemon/workflow_boot.go` sends no such event, so the step
answers it with nothing. The hand-on releases only held starts (`handOn_inert`), so `skip_never_releases` shows a state
with legacy waits and no held start stays as it is over every run of boots, agent-available facts and start work points.
`refutes_skip` refutes `AdoptBacks` against it at the table's `free` state.

`stepHoldAll` is the event before Main's decision of 2026-12-18: it held the start of every legacy wait, at no step of
its line too. A retro's legacy wait the loader reads at place 0 (`corerun/workflowcore/line.go:76-90`) gets a hold that
is stale at once, which no fact releases; `refutes_hold_all` refutes `AdoptBacks` against it at the table's `retro`
state.

`controls`: the copy backs both states at the boot (`AdoptBacks step` is `adopt_backs`), releases `free`'s wait at the
next agent-available fact, and leaves `retro`'s task unstarted; each plant is the copy on every other event.
-/

namespace Workflow.Faults.LegacyWaitSkipped

open Workflow Workflow.LegacyWaits Workflow.LegacyWaitsTable

/-- Today's skip: the boot sends no conversion, so the step answers its event with nothing. -/
def stepSkip (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAdoptLegacyAgentWaits then (s, []) else step s e

/-- The event before Main's decision of 2026-12-18: every legacy wait has its start held, at no step of its line too. -/
def adoptHoldAll (s : State) (at_ : Core.Time) : State × List Effect := Id.run do
  let mut st : Stepping := { s, effects := [], «at» := at_ }
  for t in s.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if legacyAgentWait st.s u then
      st := holdForAgent st u (stepAt u u.«at»).1 { (default : Owe) with claim := claimOf st.s u u.«at» }
  return (st.s, st.effects)

def stepHoldAll (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAdoptLegacyAgentWaits then adoptHoldAll s e.«at» else step s e

theorem stepSkip_other {s : State} {e : Event} (h : e.kind ≠ EventAdoptLegacyAgentWaits) : stepSkip s e = step s e := by
  simp [stepSkip, h]

theorem stepHoldAll_other {s : State} {e : Event} (h : e.kind ≠ EventAdoptLegacyAgentWaits) :
    stepHoldAll s e = step s e := by
  simp [stepHoldAll, h]

/-! ## The hand-on releases only held starts -/

/-- With no held start, the hand-on (`agentAvailable`) changes nothing and emits nothing. -/
theorem handOn_inert (s : State) (h : s.agentWaiters = []) (at_ : Core.Time) (g : Int64) (p : Option WorkPoint) :
    agentAvailable s at_ g p = (s, []) := by
  unfold agentAvailable
  simp only [h]
  split <;> simp_all

/-- An agent-available fact, or a held start's work point. -/
def HandOn (e : Event) : Prop := e.kind = EventAgentAvailable ∨ e.kind = EventWorkPoint ∧ e.point.kind = "start"

theorem step_handOn_inert (s : State) (h : s.agentWaiters = []) (e : Event) (he : HandOn e) : step s e = (s, []) := by
  rcases he with hk | ⟨hk, hp⟩
  · simp [step, hk, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, handOn_inert s h]
  · simp [step, hk, hp, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent,
      EventSettle, EventSettleStart, EventWorkPoint, handOn_inert s h]

/-- A run of events from `s`: the state it leaves and every effect, in order. -/
def run (f : State → Event → State × List Effect) : State → List Event → State × List Effect
  | s, [] => (s, [])
  | s, e :: es => ((run f (f s e).1 es).1, (f s e).2 ++ (run f (f s e).1 es).2)

/-- Today's skip never releases a legacy wait: from a state with no held start, every run of boots, agent-available facts
and start work points leaves it as it is and emits nothing. -/
theorem skip_never_releases (s : State) (h : s.agentWaiters = []) :
    ∀ es : List Event, (∀ e ∈ es, e.kind = EventAdoptLegacyAgentWaits ∨ HandOn e) → run stepSkip s es = (s, [])
  | [], _ => rfl
  | e :: es, hes => by
    have he1 : stepSkip s e = (s, []) := by
      rcases hes e List.mem_cons_self with hk | hho
      · simp [stepSkip, hk]
      · have hne : e.kind ≠ EventAdoptLegacyAgentWaits := by
          rcases hho with hk | ⟨hk, -⟩ <;> rw [hk] <;> decide
        rw [stepSkip_other hne]
        exact step_handOn_inert s h e hho
    have ih := skip_never_releases s h es fun e' he' => hes e' (List.mem_cons_of_mem _ he')
    simp only [run, he1, ih, List.append_nil]

/-! ## The facts, the controls and the refutations -/

theorem facts :
    free.agentWaiters = [] ∧ (free.tasks.map (·.id)).Nodup ∧ ¬ Backed free ∧
      (retro.tasks.map (·.id)).Nodup ∧ IdsNonZero (stepHoldAll retro boot).2 ∧
      waits (stepHoldAll retro boot).1 = [("r", 0, 41)] ∧ ¬ Backed (stepHoldAll retro boot).1 := by
  decide +kernel

/-- The controls: the copy backs `free` and `retro` at the boot, releases `free`'s wait at the next agent-available
fact, and leaves `retro`'s task unstarted, where today's skip leaves `free` unbacked over that run and the held-all event
leaves `retro` unbacked. -/
theorem controls :
    IdsNonZero (step free boot).2 ∧ Backed (step free boot).1 ∧
      kinds (run step free [boot, avail]) = LegacyWaitsTable.held ++ LegacyWaitsTable.released ∧
      run stepSkip free [boot, avail] = (free, []) ∧
      Backed (step retro boot).1 ∧ taskWaits (step retro boot).1 = [("x", "done", ""), ("r", "running", "")] ∧
      taskWaits (stepHoldAll retro boot).1 = [("x", "done", ""), ("r", "running", "agent")] := by
  decide +kernel

theorem refutes_skip : ¬ AdoptBacks stepSkip := by
  intro h
  have hb := h free 500 facts.2.1 (by simp [stepSkip, boot, NewAdoptLegacyAgentWaits, IdsNonZero])
  have he : stepSkip free (NewAdoptLegacyAgentWaits 500) = (free, []) := by
    simp [stepSkip, NewAdoptLegacyAgentWaits]
  rw [he] at hb
  exact facts.2.2.1 hb

theorem refutes_hold_all : ¬ AdoptBacks stepHoldAll := by
  intro h
  exact facts.2.2.2.2.2.2 (h retro 500 facts.2.2.2.1 facts.2.2.2.2.1)

/-- The copy keeps the rule the plants break. -/
theorem copy_backs : AdoptBacks step := adopt_backs

/-- info: 'Workflow.Faults.LegacyWaitSkipped.skip_never_releases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms skip_never_releases
/-- info: 'Workflow.Faults.LegacyWaitSkipped.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.LegacyWaitSkipped.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.LegacyWaitSkipped.refutes_skip' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_skip
/-- info: 'Workflow.Faults.LegacyWaitSkipped.refutes_hold_all' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_hold_all

end Workflow.Faults.LegacyWaitSkipped
