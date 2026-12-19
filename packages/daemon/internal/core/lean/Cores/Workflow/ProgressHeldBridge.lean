import Cores.Workflow.HeldRelease
import Cores.Workflow.ProgressCloseWhole
import Cores.Workflow.ProgressHeldChain

/-!
# Guarantee 1's close is HeldReleaseFix's close (INFRA-6532)

HeldReleaseFix 216cc20f models the close of a fact as `HeldRelease.closeFact s at mid hs` (`HeldRelease.lean:58-77`):
the core's `Settle`, the engine's writes `mid : State → State`, each start the fact handed the core given
(`SettleStartAgain` of its place with entry 0 and no role, then `AwaitAgent`), then the hand-on (`AgentAvailable` at
the generation the hand-offs leave). Guarantee 1's close (`Progress.closeFact step s at mid post`, `Fact.lean`) is the
same up to its `AgentAvailable`, then that apply's own end (`AvailAct`: the start of each held start it released, which
Go writes in that apply, `corerun/workflowcore/carry.go:1051-1079` and `:341-372` at 216cc20f). Its contract
(`CloseOK`) asks Go's order of the acts before the `AgentAvailable` (`HandOrder`: the engine's writes, then the
hand-offs, none interleaved).

- `close_eq_heldRelease`: under `CloseOK`, the acts before the `AgentAvailable` are writes, then the hand-offs `hs`,
  and the close is `HeldRelease.closeFact` with those writes (`fun x => runActs step x writes`) and those hand-offs,
  then the acts `post`.
- **The loader's contracts `HeldRelease.LoadContract` reads.** `WaitersRunNothing` holds in every state `Inv` admits
  (`waitersRunNothing_of_inv`: `Occupants` names, for each running step, a task that waits for nothing at a step or for
  its join, and the ids are distinct). `OneHeldStartPerTask` does not: `Inv` admits a task with two held starts of its
  generation, neither stale (`Twin.inv_two_held_starts`). `agentAvailable_blocked`
  (`ProgressHeldBlocked.lean`), the release Guarantee 1 reads, does not need it: two valid held starts of one task
  record the same agent (`WantsWait`), and the later one is never ready while the earlier stands (its proof's
  `not_ready_of_twin`). So Guarantee 1's close does not rest on `OneHeldStartPerTask`; HeldReleaseFix's
  `close_releases_held` does, as a premise the loader discharges (`settle_inputs.go:105-160`).
-/

namespace Workflow
namespace Progress
namespace HeldBridge

open Close

/-- `HeldRelease.gives` leaves the state the hand-off acts leave. -/
theorem gives_fst («at» : Core.Time) : ∀ (o : State × List Effect) (hs : List Owe),
    (HeldRelease.gives o «at» hs).1 = runActs step o.1 (handActs «at» hs)
  | o, [] => rfl
  | o, h :: hs => by
    rw [HeldRelease.gives, gives_fst «at» _ hs]
    simp only [handActs, List.flatMap_cons, runActs, List.foldl_append]
    rfl

/-- **Guarantee 1's close is HeldReleaseFix's close, then the `AgentAvailable` apply's own end.** Under the close's
contract the acts before the `AgentAvailable` are the engine's writes, with no hand-off among them, then the hand-offs
`hs`; the state the close leaves before `post` is `HeldRelease.closeFact` of the same writes and hand-offs (the
generation the hand-on reads is the settle's: the acts keep it, `MidKeeps.generation`). -/
theorem close_eq_heldRelease (s : State) («at» : Core.Time) (mid post : List Act)
    (hM : CloseOK step «at» mid post s) :
    ∃ writes hs, mid = writes ++ handActs «at» hs ∧ (∀ a ∈ writes, NotHandOff a) ∧
      closeFact step s «at» mid post =
        runActs step (HeldRelease.closeFact s «at» (fun x => runActs step x writes) hs).1 post := by
  have h2 := hM.2
  obtain ⟨-, hpost⟩ := acts_final mid _ [] h2
  have hO : HandOrder «at» mid := acts_final post _ [] hpost
  obtain ⟨writes, hs, he, hw⟩ := hO.split
  refine ⟨writes, hs, he, hw, ?_⟩
  have hgen := (mid_keeps (fun _ _ h => h) _ mid _ [] h2).generation
  have hg : (HeldRelease.gives (HeldRelease.settled s «at» fun x => runActs step x writes) «at» hs).1 =
      runActs step (step s (NewSettle «at»)).1 mid := by
    rw [gives_fst, he]
    simp only [HeldRelease.settled, runActs, List.foldl_append]
  simp only [HeldRelease.closeFact, HeldRelease.handOn, HeldRelease.handed]
  rw [hg, hgen]
  rfl

/-- **`WaitersRunNothing` holds in every state `Inv` admits**: each running step names a task that waits for nothing at
a step or for its join (`Occupants`), and the first task of that id is it (the ids are distinct). -/
theorem waitersRunNothing_of_inv {s : State} (hI : Inv s) : HeldRelease.WaitersRunNothing s := by
  intro o ho
  obtain ⟨t, ht, hid, hst⟩ := hI.2.2.2.2 o ho
  cases hf : taskWithId s o.task with
  | none => rfl
  | some u =>
    have hu : u ∈ s.tasks := List.mem_of_find?_eq_some hf
    have huid : u.id = o.task := HeldRelease.taskWithId_id hf
    have : u = t := C5Frames.eq_of_ids_nodup (nodup_of_inv hI) hu ht (huid.trans hid.symm)
    subst this
    have hw : u.wait ≠ WaitAgent := by
      rcases hst with ⟨hi, -⟩ | ⟨-, hj⟩
      · rw [hi.2]; decide
      · rw [hj]; decide
    simp [Option.all, hw]

namespace Twin

open HeldChain.EH

/-- `EH.s` with a second held start of `t` (episode 3), at the same place: neither stale. -/
def s2 : State := { s with agentWaiters := s.agentWaiters ++ [waitOf t stepT 3] }

/-- **`Inv` admits a task with two held starts of its generation, neither stale**, so it does not imply HeldReleaseFix's
`OneHeldStartPerTask`; it implies `WaitersRunNothing` (`waitersRunNothing_of_inv`). -/
theorem inv_two_held_starts : Inv s2 ∧ ¬ HeldRelease.OneHeldStartPerTask s2 ∧ HeldRelease.WaitersRunNothing s2 := by
  have hI : Inv s2 := by inv_dec (fun _ => 0)
  exact ⟨hI, by decide +kernel, waitersRunNothing_of_inv hI⟩

end Twin

/-- info: 'Workflow.Progress.HeldBridge.close_eq_heldRelease' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_eq_heldRelease
/-- info: 'Workflow.Progress.HeldBridge.waitersRunNothing_of_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitersRunNothing_of_inv
/-- info: 'Workflow.Progress.HeldBridge.Twin.inv_two_held_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Twin.inv_two_held_starts

end HeldBridge
end Progress
end Workflow
