import Cores.Daemon.TableProofs
import Cores.Daemon.TableWitnesses

/-!
# Acceptance: `outage_item_holds` alone does not keep an obligation in its outage item

R9 lists `outage_item_holds` among the theorems that need no assumption: "each obligation that is
open at its outage point is in its project's outage item, and an outage ends only when no obligation
of it is open". `forgetOnRestart` is `stepTable`, except that a restart takes every entry out of
its outage item and closes the item, as if the item lived only in memory.

`forget_outage_holds` proves that it satisfies `OutageHolds`: the statement checks membership only in
the step of the outage point event, and its item-end clause reads the membership the step itself
rewrote. Only `deadline_met`, which assumes the runner allowance, rejects it
(`forget_breaks_deadline_met`); on a run past the allowance no registered table statement keeps
the entry in its item.
-/

namespace AcceptDaemon.OutageForgotOnRestart

open Daemon Core Daemon.Witness

def clearOutage (t : Table) : Table :=
  { t with outage := 0, entries := t.entries.map fun x => { x with outage := 0 } }

def forgetOnRestart (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "restart" then (clearOutage t, []) else stepTable l t e

theorem clear_inv (t : Table) : OutageInv (clearOutage t) := by
  intro x hx h0
  simp only [clearOutage, List.mem_map] at hx
  obtain ⟨y, -, rfl⟩ := hx
  exact absurd rfl h0

theorem forget_inv_step (l : Limits) (t : Table) (e : TableEvent) (h : OutageInv t) :
    OutageInv (forgetOnRestart l t e).1 := by
  unfold forgetOnRestart
  split
  · exact clear_inv t
  · exact outage_inv_step l t e h

theorem forget_inv_run (l : Limits) : ∀ (evs : List TableEvent) (t : Table), OutageInv t →
    OutageInv (runOf forgetOnRestart l t evs)
  | [], _, h => h
  | e :: es, t, h => forget_inv_run l es _ (forget_inv_step l t e h)

theorem forget_outage_holds : OutageHolds forgetOnRestart := by
  have h0 : OutageInv Table.empty := by simp [OutageInv, Table.empty]
  refine ⟨fun l evs => forget_inv_run l evs Table.empty h0, ?_, ?_⟩
  · intro l evs e x hk hp hx hat
    have hne : ¬ e.kind = "restart" := by rw [hk]; decide
    simp only [forgetOnRestart, hne, ite_false]
    exact joins_at_outage_point l _ e x (forget_inv_run l evs Table.empty h0) hk hp hx hat
  · intro l t e ht hne
    unfold forgetOnRestart at hne ⊢
    split
    · intro y hy
      simp only [clearOutage, List.mem_map] at hy
      obtain ⟨z, -, rfl⟩ := hy
      exact fun h => ht h.symm
    · rename_i hr
      simp only [hr, ite_false] at hne
      exact item_ends_when_none_left l t e ht hne

/-- The outage point event comes on time, the entry joins item 1, then a restart. -/
def forgetRun : List TableEvent :=
  [openEvent 1000 (deliver task), pointEvent 3881000 task pointOutage, restartEvent 3881500]

def askedOutage : TableEffect :=
  { id := 3, kind := "ask_point", ref := task, point := pointOutage, at_ := 3881000 }

theorem forget_breaks_deadline_met : ¬ DeadlineMet forgetOnRestart := by
  intro h
  obtain ⟨x, -, -, hall⟩ := h defaultLimits forgetRun 0 1 askedOutage
    (pointEvent 3881000 task pointOutage) (by decide) rfl rfl (by decide) rfl rfl rfl rfl
    (by decide) (by decide)
  have hafter : (find? askedOutage.ref (stateAt forgetOnRestart defaultLimits forgetRun 3).entries).map
      (·.outage) = some 0 := by decide
  rcases hall 3 (by decide) with hnone | ⟨x', hx', -, hne⟩
  · rw [hnone] at hafter
    cases hafter
  · rw [hx'] at hafter
    exact hne (Option.some.inj hafter)

#print axioms forget_outage_holds
#print axioms forget_breaks_deadline_met

end AcceptDaemon.OutageForgotOnRestart
