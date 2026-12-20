import Cores.Workflow.HeldRelease
import Cores.Workflow.ProgressCloseWhole
import Cores.Workflow.ProgressHeldChain

/-!
# Guarantee 1's close is HeldReleaseFix's close (INFRA-6532)

HeldReleaseFix 216cc20f models the close of a fact as `HeldRelease.closeFact s at mid hs` (`HeldRelease.lean`): the
core's `Settle`, the engine's writes `mid : State → State`, each start the fact handed the core given (`SettleStartAgain`
of its place with entry 0 and no role, then `AwaitAgent`), then the hand-on (`AgentAvailable` at the generation the
hand-offs leave). Guarantee 1's close (`Progress.closeFact step s at mid post`, `Fact.lean`) is the same, then the acts
after the hand-on (`post`, `AvailAct`: that apply's own end, which `HeldRelease.closeFact` does not model), where its
acts before the `AgentAvailable` come in Go's order (`HandOrder`: the engine's writes, then the hand-offs, none
interleaved). Ported from G1On10082's copy (`origin/infra-6532/g1-on-head` 545f354d, `ProgressHeldBridge.lean`) onto
this copy's close; `HandOrder` (with `handActs`, `handOffsOf`, `NotHandOff`, defined here, where G1On10082's `Fact.lean`
holds them) is the bridge's premise, not a part of `CloseOK`, so guarantee 1 still covers every order of the close's
acts.

- `close_eq_heldRelease`: under `CloseOK` and `HandOrder`, the acts before the `AgentAvailable` are writes, then the
  hand-offs `hs`; the state the hand-on leaves (`availOf`) is `HeldRelease.closeFact`'s with those writes
  (`fun x => runActs step x writes`) and those hand-offs (the generation the hand-on reads is the settle's: the acts
  keep it, `Close.mid_generation`), and the close is that state with the acts after it.
- **The loader's contracts `HeldRelease.LoadContract` reads**, both of which `Inv` gives (`loadContract_of_inv`):
  `WaitersRunNothing` (`waitersRunNothing_of_inv`: `Occupants` names, for each running step, a task that waits for
  nothing at a step or for its join, and the ids are distinct), and `HeldStartsOwned`, every held start the core's own
  (`Contract`'s `∀ w ∈ s.agentWaiters, w.episode ≠ 0`). Neither says the tasks of two held starts differ: `Inv` admits
  a task with two held starts of its generation, neither stale, and HeldReleaseFix's close still releases every held
  start there (`Twin.inv_two_held_starts`), since two held starts of one task record one agent and the later never
  starts while the earlier stands (`HeldRelease.waitAgentOf_twin`, `not_ready_of_twin`; the same argument
  `agentAvailable_blocked` makes in `ProgressHeldBlocked.lean`). Review10082Lean's ruling of 2026-12-19, G1On10082's
  e8bc023e.
-/

namespace Workflow
namespace Progress

/-! ## Go's order of the close's acts (`HeldRelease.closeFact`) -/

/-- The hand-off of each start in `hs`, as `HeldRelease.give` makes it (`HeldRelease.lean`, from 216cc20f;
`giveStarts`, `workflow/run_end.go:345-352` at #10082's head 0d2156a2): the `SettleStart` of its place, entry 0 and no
role, then the start, the core's `AwaitAgent`. -/
def handActs («at» : Core.Time) (hs : List Owe) : List Act :=
  hs.flatMap fun h => [.event (NewSettleStartAgain «at» h.task h.place 0 ""), .event (NewAwaitAgent «at» h)]

/-- The starts a list of acts hands off, where the list is the hand-offs `handActs at hs` of the starts `hs`. -/
def handOffsOf («at» : Core.Time) : List Act → Option (List Owe)
  | [] => some []
  | .event a :: .event b :: rest =>
    if a = NewSettleStartAgain «at» b.agentStart.task b.agentStart.place 0 "" ∧ b = NewAwaitAgent «at» b.agentStart then
      (handOffsOf «at» rest).map (b.agentStart :: ·)
    else none
  | _ => none

/-- An act that is no hand-off: no `AwaitAgent`. -/
def NotHandOff : Act → Prop
  | .event e => e.kind ≠ EventAwaitAgent
  | .write _ => True

instance (a : Act) : Decidable (NotHandOff a) := by cases a <;> unfold NotHandOff <;> infer_instance

/-- The engine's acts before the close's `AgentAvailable` in Go's order (`HeldRelease.closeFact`; Main's decision of
2026-12-19): the engine's writes, with no hand-off among them, then the hand-off of each start the fact queued, none
interleaved with the writes. The close's contract (`CloseOK`) admits its acts in any order; this is the bridge's
premise. -/
def HandOrder («at» : Core.Time) : List Act → Prop
  | [] => True
  | a :: rest => (NotHandOff a ∧ HandOrder «at» rest) ∨ (handOffsOf «at» (a :: rest)).isSome = true

instance handOrderDec («at» : Core.Time) : (mid : List Act) → Decidable (HandOrder «at» mid)
  | [] => inferInstanceAs (Decidable True)
  | a :: rest =>
    have := handOrderDec «at» rest
    inferInstanceAs (Decidable ((NotHandOff a ∧ HandOrder «at» rest) ∨ (handOffsOf «at» (a :: rest)).isSome = true))

/-- The list a `handOffsOf` reads is the hand-offs of the starts it reads. -/
theorem handOffsOf_spec («at» : Core.Time) : ∀ (l : List Act) (hs : List Owe), handOffsOf «at» l = some hs →
    l = handActs «at» hs
  | [], hs, h => by simp only [handOffsOf, Option.some.injEq] at h; subst h; rfl
  | [.event _], _, h => by simp [handOffsOf] at h
  | [.write _], _, h => by simp [handOffsOf] at h
  | .write _ :: _ :: _, _, h => by simp [handOffsOf] at h
  | .event _ :: .write _ :: _, _, h => by simp [handOffsOf] at h
  | .event a :: .event b :: rest, hs, h => by
    simp only [handOffsOf] at h
    split at h
    · next hab =>
      obtain ⟨ha, hb⟩ := hab
      cases hr : handOffsOf «at» rest with
      | none => rw [hr] at h; simp at h
      | some hs' =>
        rw [hr] at h
        simp only [Option.map_some, Option.some.injEq] at h
        subst h
        rw [handOffsOf_spec «at» rest hs' hr]
        simp only [handActs, List.flatMap_cons]
        rw [← ha, ← hb]
        rfl
    · simp at h

/-- A list in Go's order is its writes, then the hand-offs of the starts it queued. -/
theorem HandOrder.split {«at» : Core.Time} : ∀ {mid : List Act}, HandOrder «at» mid →
    ∃ writes hs, mid = writes ++ handActs «at» hs ∧ ∀ a ∈ writes, NotHandOff a
  | [], _ => ⟨[], [], rfl, fun _ h => absurd h List.not_mem_nil⟩
  | a :: rest, h => by
    rcases h with ⟨ha, hr⟩ | hsome
    · obtain ⟨writes, hs, he, hw⟩ := HandOrder.split hr
      refine ⟨a :: writes, hs, by rw [he]; rfl, fun b hb => ?_⟩
      rcases List.mem_cons.mp hb with rfl | hb
      · exact ha
      · exact hw b hb
    · cases hh : handOffsOf «at» (a :: rest) with
      | none => rw [hh] at hsome; simp at hsome
      | some hs => exact ⟨[], hs, handOffsOf_spec «at» _ hs hh, fun _ h => absurd h List.not_mem_nil⟩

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

/-- **Guarantee 1's close is HeldReleaseFix's close, then the acts after the hand-on.** Under the close's contract and
Go's order of its acts (`HandOrder`), the acts before the `AgentAvailable` are the engine's writes, with no hand-off
among them, then the hand-offs `hs`; the state the hand-on leaves is `HeldRelease.closeFact`'s of the same writes and
hand-offs, and the close is that state with the acts after it (`post`). -/
theorem close_eq_heldRelease (s : State) («at» : Core.Time) (mid post : List Act)
    (hM : CloseOK step «at» mid post s) (hO : HandOrder «at» mid) :
    ∃ writes hs, mid = writes ++ handActs «at» hs ∧ (∀ a ∈ writes, NotHandOff a) ∧
      availOf step s «at» mid = (HeldRelease.closeFact s «at» (fun x => runActs step x writes) hs).1 ∧
      closeFact step s «at» mid post =
        runActs step (HeldRelease.closeFact s «at» (fun x => runActs step x writes) hs).1 post := by
  obtain ⟨writes, hs, he, hw⟩ := hO.split
  have hgen := mid_generation mid _ [] hM.2
  have hg : (HeldRelease.gives (HeldRelease.settled s «at» fun x => runActs step x writes) «at» hs).1 =
      runActs step (step s (NewSettle «at»)).1 mid := by
    rw [gives_fst, he]
    simp only [HeldRelease.settled, runActs, List.foldl_append]
  have hA : availOf step s «at» mid = (HeldRelease.closeFact s «at» (fun x => runActs step x writes) hs).1 := by
    simp only [HeldRelease.closeFact, HeldRelease.handOn, HeldRelease.handed]
    rw [hg, hgen]
    rfl
  refine ⟨writes, hs, he, hw, hA, ?_⟩
  show runActs step (availOf step s «at» mid) post = _
  rw [hA]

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

/-- **`Inv` gives both of the loader's contracts the hand-on reads**: no running step is of a task that waits for its
agent, and every held start is the core's own. -/
theorem loadContract_of_inv {s : State} (hI : Inv s) : HeldRelease.LoadContract s :=
  ⟨waitersRunNothing_of_inv hI, fun w hw => hI.1.2.2.2.2.2.1 w hw⟩

namespace Twin

open HeldChain.EH

/-- `EH.s` with a second held start of `t` (episode 3), at the same place: neither stale. -/
def s2 : State := { s with agentWaiters := s.agentWaiters ++ [waitOf t stepT 3] }

/-- **The premise really dropped**: `Inv` admits a task with two held starts of its generation, neither stale, and the
restated `close_releases_held` still applies there, for `Inv` gives the loader's contracts (`loadContract_of_inv`):
at the close of a fact over `s2` no held start is left that may start. -/
theorem inv_two_held_starts :
    Inv s2 ∧ (∃ w ∈ s2.agentWaiters, ∃ u ∈ s2.agentWaiters, w ≠ u ∧ w.task = u.task ∧
      Workflow.staleWait s2 w = "" ∧ Workflow.staleWait s2 u = "") ∧
      HeldRelease.LoadContract s2 ∧
      ∀ («at» : Core.Time) (mid : State → State) (hs : List Owe),
        (HeldRelease.handed s2 «at» mid hs).1.lingers = false →
        HeldRelease.LoadContract (HeldRelease.handed s2 «at» mid hs).1 →
        ∀ j, ¬ StartReady (HeldRelease.closeFact s2 «at» mid hs).1 j := by
  have hI : Inv s2 := by inv_dec
  exact ⟨hI, ⟨s2.agentWaiters.getD 1 default, by decide +kernel, s2.agentWaiters.getD 2 default, by decide +kernel,
      by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩,
    loadContract_of_inv hI, fun «at» mid hs => HeldRelease.close_releases_held s2 «at» mid hs⟩

end Twin

/-- info: 'Workflow.Progress.HeldBridge.close_eq_heldRelease' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_eq_heldRelease
/-- info: 'Workflow.Progress.HeldBridge.waitersRunNothing_of_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitersRunNothing_of_inv
/-- info: 'Workflow.Progress.HeldBridge.Twin.inv_two_held_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Twin.inv_two_held_starts
/-- info: 'Workflow.Progress.HeldBridge.loadContract_of_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms loadContract_of_inv

end HeldBridge
end Progress
end Workflow
