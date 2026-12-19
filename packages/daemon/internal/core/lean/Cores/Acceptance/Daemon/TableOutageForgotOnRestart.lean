import Cores.Daemon.TableProofs
import Cores.Daemon.TableWitnesses
import Cores.Daemon.Faults.OutageForgotOnRestart

/-!
# Acceptance defect D2, converted: a restart may not take an obligation out of its outage item

R9 lists `outage_item_holds` among the theorems that need no assumption: "each obligation that is
open at its outage point is in its project's outage item, and an outage ends only when no obligation
of it is open". `forgetOnRestart` is `stepTable`, except that a restart takes every entry out of
its outage item and closes the item, as if the item lived only in memory.

At the acceptance (`origin/infra-6532/accept-join` 406e842f) it satisfied `OutageHolds`
(`forget_outage_holds`): the statement checked membership only in the step of the outage point
event, and its item-end clause read the membership the step itself rewrote; only `deadline_met`,
which assumes the runner allowance, rejected it. `OutageHolds` now keeps an entry in its item at
every later state from its outage point event on (clause (c)) and at every event (clause (d)), and
`Kept` said a restart changes no entry. `forget_rejected` is the old `forget_outage_holds` negated,
and `forget_rejected_by_kept` the same step against `Kept`; `forgetOnRestart` is the registered
fault `stepForgetOnRestart` (`forget_eq`). `forget_breaks_deadline_met` stays as the control that
`deadline_met` rejects it too.

Since then the table takes no restart (`table.go:33-34`: "no field lives only in memory, so the
runner's restart gives it nothing"), so `forgetOnRestart` forgets the item at an event of the
restart's word, which the table does not take, and `Kept` rejects it by its clause that such an
event changes no entry.

Since the table split per issue (INFRA-3570 plan v155, p-tree-core) the outage row is the project's
and `OutageInv` relates it to one issue's table; over one step the fault still keeps `OutageInv`
(`forget_inv_step`, with the hypotheses of the copy's `outage_inv_step`). An issue's run now gives
each event its outage row, so no statement of an issue's run reads `OutageInv` any more, and the
run form of that lemma is gone; clause (c) of `OutageHolds` and `Kept` still reject the fault.
-/

namespace AcceptDaemon.OutageForgotOnRestart

open Daemon Core Daemon.Witness

def clearOutage (t : Table) : Table :=
  { t with outage := { t.outage with item := 0, members := [] },
           entries := t.entries.map fun x => { x with outage := 0 } }

def forgetOnRestart (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "restart" then (clearOutage t, []) else stepTable l t e

theorem forget_eq : forgetOnRestart = Daemon.Faults.stepForgetOnRestart := rfl

theorem clear_inv (t : Table) : OutageInv (clearOutage t) := by
  refine ⟨fun x hx h0 => ?_, fun x _ hm => by simp [clearOutage] at hm, List.nodup_nil,
    by simp [clearOutage]⟩
  simp only [clearOutage, List.mem_map] at hx
  obtain ⟨y, -, rfl⟩ := hx
  exact absurd rfl h0

theorem forget_inv_step (l : Limits) (t : Table) (e : TableEvent) (hinv : Inv t)
    (h : OutageInv t)
    (hfresh : e.kind = "open" → above t.highest (openID e.open_) = true →
      openID e.open_ ∉ t.outage.members) :
    OutageInv (forgetOnRestart l t e).1 := by
  unfold forgetOnRestart
  split
  · exact clear_inv t
  · exact outage_inv_step l t e hinv h hfresh

/-- The acceptance's `forget_outage_holds`, negated. -/
theorem forget_rejected : ¬ OutageHolds forgetOnRestart := by
  rw [forget_eq]
  exact Daemon.Faults.forgot_on_restart_breaks_outage_item_holds

theorem forget_rejected_by_kept : ¬ Kept forgetOnRestart := by
  rw [forget_eq]
  exact Daemon.Faults.forgot_on_restart_breaks_obligation_kept

/-- The outage point event comes on time, the entry joins item 1, then an event of the restart's
word. -/
def forgetRun : List TableEvent :=
  [openEvent 1000 (deliver task), pointEvent 2011000 task pointOutage, restartWord 2011500]

def askedOutage : TableEffect :=
  { id := 3, kind := "ask_point", ref := task, point := pointOutage, at_ := 2011000 }

theorem forget_breaks_deadline_met : ¬ DeadlineMet forgetOnRestart := by
  intro h
  obtain ⟨x, -, -, hall⟩ := h defaultLimits (alone forgetOnRestart defaultLimits forgetRun) 0 1
    askedOutage OutageRow.empty (pointEvent 2011000 task pointOutage) (by decide) rfl rfl
    (by decide) (by decide) rfl rfl rfl (by decide) (by decide)
  have hafter : (find? askedOutage.ref (stateAt forgetOnRestart defaultLimits
      (alone forgetOnRestart defaultLimits forgetRun) 3).entries).map (·.outage) = some 0 := by
    decide
  rcases hall 3 (by decide) with hnone | ⟨x', hx', -, hne⟩
  · rw [hnone] at hafter
    cases hafter
  · rw [hx'] at hafter
    exact hne (Option.some.inj hafter)

/--
info: 'AcceptDaemon.OutageForgotOnRestart.forget_rejected' depends on axioms: [propext]
-/
#guard_msgs in #print axioms forget_rejected
/--
info: 'AcceptDaemon.OutageForgotOnRestart.forget_rejected_by_kept' depends on axioms: [propext]
-/
#guard_msgs in #print axioms forget_rejected_by_kept
/--
info: 'AcceptDaemon.OutageForgotOnRestart.forget_breaks_deadline_met' depends on axioms: [propext]
-/
#guard_msgs in #print axioms forget_breaks_deadline_met

end AcceptDaemon.OutageForgotOnRestart
