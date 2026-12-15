import Cores.Delivery.SendProofs
import Cores.Delivery.C5Proofs

/-! These deliberately wrong steps satisfy the registered delivery predicates for every input.
Concrete executions are in ReviewJoinRefutations; no production definition is changed. -/
namespace ReviewJoin
open Delivery

attribute [local irreducible] Delivery.step

/-- Marks work in flight without issuing its render. -/
def dropRender (l : Limits) (s : State) (e : Event) : State × List Effect :=
  let r := step l s e
  (r.1, r.2.filter (fun x => x.kind != EffectRender))

theorem no_render_still_satisfies_send_not_held : SendNotHeld dropRender := by
  intro l s e a _ hf ht
  change Free (step l s e).1 a at hf
  change ReadyTask (step l s e).1 a at ht
  change InFlight (step l s e).1 a
  exact Classical.byContradiction fun hn => send_not_held_by_any_state l s e a ⟨hf, ht, hn⟩

/-- A worker's first task obligation, after the shared fault fixture's oneTask prefix. -/
def victim : Owed :=
  let subject := deliverSubject "LEG-7/implementer" "T1"
  ⟨KindDeliver, subject, 1, subject⟩

def spuriousClose : Effect :=
  { (default : Effect) with
    kind := EffectClose
    close := ⟨victim.kind, victim.subject, victim.episode, "started"⟩ }

def closeOnUnrelatedTurn (l : Limits) (s : State) (e : Event) : State × List Effect :=
  let r := step l s e
  if e.kind = EventTurnStarted ∧ victim ∈ s.owed then
    ({ r.1 with lastEffect := r.1.lastEffect + 1 },
      r.2 ++ [{ spuriousClose with id := r.1.lastEffect + 1 }])
  else r

theorem unrelated_turn_still_satisfies_close_at_outcome : CloseAtOutcome closeOnUnrelatedTurn := by
  intro l s e _ x hx hk
  unfold closeOnUnrelatedTurn at hx
  split at hx
  next h =>
    rcases List.mem_append.mp hx with hx | hx
    · exact ((step_new l s e).1 x hx).2.1 hk
    · have hxe := List.mem_singleton.mp hx
      subst x
      exact ⟨Or.inl ⟨rfl, rfl, Or.inl h.1⟩, victim, h.2, rfl, rfl, rfl⟩
  next h => exact ((step_new l s e).1 x hx).2.1 hk

def spuriousMoot : Effect :=
  { (default : Effect) with
    kind := EffectMoot
    moot := ⟨victim.kind, victim.subject, victim.episode, Core.TaskWithdrawn⟩ }

def mootOnUnrelatedWithdrawal (l : Limits) (s : State) (e : Event) : State × List Effect :=
  let r := step l s e
  if e.kind = EventTaskWithdrawn ∧ victim ∈ s.owed then
    ({ r.1 with lastEffect := r.1.lastEffect + 1 },
      r.2 ++ [{ spuriousMoot with id := r.1.lastEffect + 1 }])
  else r

theorem unrelated_withdrawal_still_satisfies_moot_at_withdrawing : MootAtWithdrawing mootOnUnrelatedWithdrawal := by
  intro l s e _ x hx hk
  unfold mootOnUnrelatedWithdrawal at hx
  split at hx
  next h =>
    rcases List.mem_append.mp hx with hx | hx
    · exact ((step_new l s e).1 x hx).2.2.1 hk
    · have hxe := List.mem_singleton.mp hx
      subst x
      exact ⟨Or.inl ⟨rfl, h.1, rfl⟩, victim, h.2, rfl, rfl, rfl⟩
  next h => exact ((step_new l s e).1 x hx).2.2.1 hk

#print axioms no_render_still_satisfies_send_not_held
#print axioms unrelated_turn_still_satisfies_close_at_outcome
#print axioms unrelated_withdrawal_still_satisfies_moot_at_withdrawing
end ReviewJoin
