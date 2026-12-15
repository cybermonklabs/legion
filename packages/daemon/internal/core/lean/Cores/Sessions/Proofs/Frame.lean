import Cores.Sessions.Properties

/-!
# Frame lemmas: what each part of a step leaves alone

`rf c` is the part of a step under way that only the operations on issues change: the limits, the
issues and the `release_pod` effects emitted so far. Every function below keeps it.
-/

namespace Sessions

def isRel (x : Effect) : Bool := x.kind == EffectReleasePod

def rf (c : Ctx) : Limits × List Issue × List Effect := (c.l, c.s.issues, c.out.filter isRel)

/-! The functions that return a pair, split into two functions so `simp` can take the pair apart. -/

abbrev Ctx.takePendingC (c : Ctx) (id : Core.EffectID) : Ctx := (c.takePending id).1
abbrev Ctx.takePendingB (c : Ctx) (id : Core.EffectID) : Bool := (c.takePending id).2
abbrev Ctx.cancelC (c : Ctx) (id : Core.EffectID) : Ctx := (c.cancel id).1
abbrev Ctx.cancelB (c : Ctx) (id : Core.EffectID) : Bool := (c.cancel id).2
abbrev Ctx.openWaitC (c : Ctx) (w : Wait) : Ctx := (c.openWait w).1
abbrev Ctx.openWaitE (c : Ctx) (w : Wait) : Int64 := (c.openWait w).2
abbrev Ctx.wakeC (c : Ctx) (w : Wait) : Ctx := (c.wake w).1
abbrev Ctx.wakeB (c : Ctx) (w : Wait) : Bool := (c.wake w).2
abbrev Ctx.replaceGateC (c : Ctx) : Ctx := c.replaceGate.1
abbrev Ctx.replaceGateB (c : Ctx) : Bool := c.replaceGate.2

theorem Ctx.emit_eq (c : Ctx) (e : Effect) : c.emit e = (c.emit_ e, c.s.lastEffect + 1) := rfl
theorem Ctx.takePending_eq (c : Ctx) id : c.takePending id = (c.takePendingC id, c.takePendingB id) := rfl
theorem Ctx.cancel_eq (c : Ctx) id : c.cancel id = (c.cancelC id, c.cancelB id) := rfl
theorem Ctx.openWait_eq (c : Ctx) w : c.openWait w = (c.openWaitC w, c.openWaitE w) := rfl
theorem Ctx.wake_eq (c : Ctx) w : c.wake w = (c.wakeC w, c.wakeB w) := rfl
theorem Ctx.replaceGate_eq (c : Ctx) : c.replaceGate = (c.replaceGateC, c.replaceGateB) := rfl

@[simp] theorem Ctx.emit__out (c : Ctx) (e : Effect) :
    (c.emit_ e).out = c.out ++ [{ e with id := c.s.lastEffect + 1 }] := rfl
@[simp] theorem Ctx.emit__l (c : Ctx) (e : Effect) : (c.emit_ e).l = c.l := rfl
@[simp] theorem Ctx.emit__s (c : Ctx) (e : Effect) : (c.emit_ e).s = { c.s with
    lastEffect := c.s.lastEffect + 1,
    pending := if awaitsResult e.kind then c.s.pending ++ [{ id := c.s.lastEffect + 1, kind := e.kind }]
      else c.s.pending } := rfl
@[simp] theorem Ctx.setS_l (c : Ctx) s : (c.setS s).l = c.l := rfl
@[simp] theorem Ctx.setS_s (c : Ctx) s : (c.setS s).s = s := rfl
@[simp] theorem Ctx.setS_out (c : Ctx) s : (c.setS s).out = c.out := rfl

theorem rf_emit_ (c : Ctx) (e : Effect) (h : e.kind ≠ EffectReleasePod) : rf (c.emit_ e) = rf c := by
  simp [rf, isRel, h]
theorem rf_setS (c : Ctx) (s : State) (h : s.issues = c.s.issues) : rf (c.setS s) = rf c := by
  simp [rf, h]
theorem rf_foldl {β : Type} (g : Ctx → β → Ctx) (h : ∀ c b, rf (g c b) = rf c) :
    ∀ (xs : List β) (c : Ctx), rf (xs.foldl g c) = rf c
  | [], _ => rfl
  | x :: xs, c => by rw [List.foldl_cons, rf_foldl g h xs, h]

theorem rf_modAgent (c : Ctx) k f : rf (c.modAgent k f) = rf c := rfl
theorem rf_ite (p : Prop) [Decidable p] (a b : Ctx) : rf (if p then a else b) = if p then rf a else rf b := by
  split <;> rfl

attribute [local simp] rf_modAgent rf_emit_ rf_setS rf_ite
attribute [simp] EffectStartSession EffectStopSession EffectFreezePod EffectThawPod EffectSaveWork
  EffectReleasePod EffectRestoreWork EffectDropSaved EffectReturnSlot EffectTellReady EffectAlarm EffectOpen
  EffectClose EffectMoot EffectUp EffectDown EffectFacts EffectTell EffectWake EffectRefused
attribute [simp] OpNone OpPark OpReplace PhaseNone PhaseDraining PhaseFreezing PhaseSaving PhaseThawing
  PhaseStopping PhaseReleasing PhaseReleased PhaseRestoring PhaseDropping Workflow Backlog Closed
attribute [simp] EventDesired EventIssueFacts EventAdmitted EventPauseSet EventReplacePod EventDrift
  EventPodSeen EventNeed EventNoNeed EventRetry EventWaitDeclared EventWaitEnded EventForget EventStopAsked
  EventEnded EventPodEnded EventInventory EventStale EventRegistered EventRegisterRefused EventReady
  EventBegin EventSpawned EventStartRefused EventStopped EventFrozen EventThawed EventSaved EventReleased
  EventRestored EventDropped EventReplace EventFail EventProgress EventWork EventTick EventWorkPoint
  EventRestart

macro "pairs" : tactic => `(tactic| ((try dsimp only); try simp only [Ctx.emit_eq, Ctx.takePending_eq,
  Ctx.cancel_eq, Ctx.openWait_eq, Ctx.wake_eq, Ctx.replaceGate_eq]))
macro "frame" : tactic => `(tactic| (pairs; first | (simp; done) | ((repeat' split) <;> simp)))

@[simp] theorem Ctx.rf_removeHold (c : Ctx) k n : rf (c.removeHold k n) = rf c := by unfold Ctx.removeHold; frame
@[simp] theorem Ctx.rf_tellFailed (c : Ctx) k w : rf (c.tellFailed k w) = rf c := by unfold Ctx.tellFailed; frame
@[simp] theorem Ctx.rf_stop (c : Ctx) k w : rf (c.stop k w) = rf c := by unfold Ctx.stop; frame
@[simp] theorem Ctx.rf_settleDown (c : Ctx) k : rf (c.settleDown k) = rf c := by unfold Ctx.settleDown; frame
@[simp] theorem Ctx.rf_chargeLaunch (c : Ctx) k w : rf (c.chargeLaunch k w) = rf c := by
  unfold Ctx.chargeLaunch; frame
@[simp] theorem Ctx.rf_failAgent (c : Ctx) k w t : rf (c.failAgent k w t) = rf c := by unfold Ctx.failAgent; frame
@[simp] theorem Ctx.rf_desired (c : Ctx) ev : rf (c.desired ev) = rf c := by unfold Ctx.desired; frame
@[simp] theorem Ctx.rf_need (c : Ctx) ev b : rf (c.need ev b) = rf c := by unfold Ctx.need; frame
@[simp] theorem Ctx.rf_retry (c : Ctx) ev : rf (c.retry ev) = rf c := by unfold Ctx.retry; frame
@[simp] theorem Ctx.rf_forget (c : Ctx) ev : rf (c.forget ev) = rf c := by unfold Ctx.forget; frame
@[simp] theorem Ctx.rf_stopAsked (c : Ctx) ev : rf (c.stopAsked ev) = rf c := by unfold Ctx.stopAsked; frame
@[simp] theorem Ctx.rf_modHold (c : Ctx) k n f : rf (c.modHold k n f) = rf c := by unfold Ctx.modHold; frame
@[simp] theorem Ctx.rf_spawned (c : Ctx) ev : rf (c.spawned ev) = rf c := by unfold Ctx.spawned; frame
@[simp] theorem Ctx.rf_startRefused (c : Ctx) ev : rf (c.startRefused ev) = rf c := by
  unfold Ctx.startRefused; frame
@[simp] theorem Ctx.rf_registered (c : Ctx) ev : rf (c.registered ev) = rf c := by unfold Ctx.registered; frame
@[simp] theorem Ctx.rf_registerRefused (c : Ctx) ev : rf (c.registerRefused ev) = rf c := by
  unfold Ctx.registerRefused; frame
@[simp] theorem Ctx.rf_ready (c : Ctx) ev : rf (c.ready ev) = rf c := by unfold Ctx.ready; frame
@[simp] theorem Ctx.rf_ended (c : Ctx) ev : rf (c.ended ev) = rf c := by unfold Ctx.ended; frame
@[simp] theorem Ctx.rf_inventory (c : Ctx) ev : rf (c.inventory ev) = rf c := by
  unfold Ctx.inventory
  rw [rf_foldl, rf_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.rf_stale (c : Ctx) ev : rf (c.stale ev) = rf c := by unfold Ctx.stale; frame
@[simp] theorem Ctx.rf_stopped (c : Ctx) ev : rf (c.stopped ev) = rf c := by unfold Ctx.stopped; frame
@[simp] theorem Ctx.rf_replace (c : Ctx) ev : rf (c.replace ev) = rf c := by unfold Ctx.replace; frame
@[simp] theorem Ctx.rf_fail (c : Ctx) ev : rf (c.fail ev) = rf c := by unfold Ctx.fail; frame
@[simp] theorem Ctx.rf_progress (c : Ctx) k : rf (c.progress k) = rf c := by unfold Ctx.progress; frame
@[simp] theorem Ctx.rf_work (c : Ctx) k w : rf (c.work k w) = rf c := by unfold Ctx.work; frame
@[simp] theorem Ctx.rf_registrationDue (c : Ctx) k : rf (c.registrationDue k) = rf c := by
  unfold Ctx.registrationDue; frame
@[simp] theorem Ctx.rf_restopDue (c : Ctx) k : rf (c.restopDue k) = rf c := by unfold Ctx.restopDue; frame
@[simp] theorem Ctx.rf_holdDue (c : Ctx) k : rf (c.holdDue k) = rf c := by unfold Ctx.holdDue; frame
@[simp] theorem Ctx.rf_takePendingC (c : Ctx) id : rf (c.takePendingC id) = rf c := by
  unfold Ctx.takePendingC Ctx.takePending; frame
@[simp] theorem Ctx.rf_begin (c : Ctx) id : rf (c.begin id) = rf c := by unfold Ctx.begin; frame
@[simp] theorem Ctx.rf_cancelC (c : Ctx) id : rf (c.cancelC id) = rf c := by unfold Ctx.cancelC Ctx.cancel; frame
@[simp] theorem Ctx.rf_removeWait (c : Ctx) w : rf (c.removeWait w) = rf c := by unfold Ctx.removeWait; frame
@[simp] theorem Ctx.rf_modWait (c : Ctx) w f : rf (c.modWait w f) = rf c := by unfold Ctx.modWait; frame
@[simp] theorem Ctx.rf_openWaitC (c : Ctx) w : rf (c.openWaitC w) = rf c := by
  unfold Ctx.openWaitC Ctx.openWait; frame
@[simp] theorem Ctx.rf_endWait (c : Ctx) w o : rf (c.endWait w o) = rf c := by unfold Ctx.endWait; frame
@[simp] theorem Ctx.rf_moot (c : Ctx) w o : rf (c.moot w o) = rf c := by unfold Ctx.moot; frame
@[simp] theorem Ctx.rf_waitDeclared (c : Ctx) ev : rf (c.waitDeclared ev) = rf c := by
  unfold Ctx.waitDeclared; frame
@[simp] theorem Ctx.rf_waitEnded (c : Ctx) ev : rf (c.waitEnded ev) = rf c := by unfold Ctx.waitEnded; frame
@[simp] theorem Ctx.rf_wakeC (c : Ctx) w : rf (c.wakeC w) = rf c := by unfold Ctx.wakeC Ctx.wake; frame
@[simp] theorem Ctx.rf_workPoint (c : Ctx) ev : rf (c.workPoint ev) = rf c := by unfold Ctx.workPoint; frame
@[simp] theorem Ctx.rf_wakeDue (c : Ctx) : rf c.wakeDue = rf c := by
  unfold Ctx.wakeDue
  rw [rf_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.rf_mootWaits (c : Ctx) p b : rf (c.mootWaits p b) = rf c := by
  unfold Ctx.mootWaits
  rw [rf_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.rf_reopenWaits (c : Ctx) p : rf (c.reopenWaits p) = rf c := by
  unfold Ctx.reopenWaits
  rw [rf_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.rf_endWaitsAtClose (c : Ctx) p : rf (c.endWaitsAtClose p) = rf c := by
  unfold Ctx.endWaitsAtClose
  dsimp only
  exact rf_foldl (fun c w => c.moot w Core.RunEnd) (fun c w => Ctx.rf_moot c w _) _ c
@[simp] theorem Ctx.rf_pauseSet (c : Ctx) p : rf (c.pauseSet p) = rf c := by unfold Ctx.pauseSet; frame
@[simp] theorem Ctx.rf_markOwed (c : Ctx) k : rf (c.markOwed k) = rf c := by unfold Ctx.markOwed; frame
@[simp] theorem Ctx.rf_agentRule (c : Ctx) k : rf (c.agentRule k) = rf c := by unfold Ctx.agentRule; frame
@[simp] theorem Ctx.rf_grant (c : Ctx) k : rf (c.grant k) = rf c := by unfold Ctx.grant; frame

theorem rf_foldl2 {β : Type} (g : Ctx × Bool → β → Ctx × Bool) (h : ∀ cb b, rf (g cb b).1 = rf cb.1) :
    ∀ (xs : List β) (cb : Ctx × Bool), rf (xs.foldl g cb).1 = rf cb.1
  | [], _ => rfl
  | x :: xs, cb => by rw [List.foldl_cons, rf_foldl2 g h xs, h]

@[simp] theorem Ctx.rf_line (c : Ctx) : rf c.line = rf c := by
  unfold Ctx.line
  rw [rf_foldl2]
  rintro ⟨c, hb⟩ k
  frame
@[simp] theorem Ctx.rf_tellFacts (c : Ctx) : rf c.tellFacts = rf c := by
  unfold Ctx.tellFacts
  rw [rf_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.rf_updateAlarm (c : Ctx) : rf c.updateAlarm = rf c := by unfold Ctx.updateAlarm; frame
@[simp] theorem Ctx.rf_expire (c : Ctx) : rf c.expire = rf c := by
  unfold Ctx.expire
  dsimp only
  rw [rf_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.rf_replaceGateC (c : Ctx) : rf c.replaceGateC = rf c := by
  unfold Ctx.replaceGateC Ctx.replaceGate; frame

/-- The context a wake of `w` emits from: the counter moved where `w` has no open episode. -/
def Ctx.wakeFrom (c : Ctx) (w : Wait) : Ctx :=
  if w.episode == 0 then c.setS { c.s with lastEpisode := c.s.lastEpisode + 1 } else c

/-- The number a wake of `w` names: the episode it closes, or with none open the counter's next. -/
def Ctx.wakeNum (c : Ctx) (w : Wait) : Int64 := if w.episode == 0 then c.s.lastEpisode + 1 else w.episode

theorem Ctx.wakeC_eq (c : Ctx) (w : Wait) : c.wakeC w =
    if (c.s.agent? w.agent).any (fun a => c.s.wanted a && c.s.blocked a == "") then
      ((c.wakeFrom w).emit_ { kind := EffectWake, wake := {
        task := wakeTask w (c.wakeNum w), agent := w.agent, run := w.run, wait := w.id } }).endWait w waitWoken
    else c := by
  unfold Ctx.wakeC Ctx.wake Ctx.wakeFrom Ctx.wakeNum
  split
  · dsimp only
    split <;> rfl
  · rfl

end Sessions
