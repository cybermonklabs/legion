import Cores.Sessions.Proofs.Issues

/-!
# Which functions start a session

`sq c` is the `start_session` effects emitted so far. Only `grant`, and so `line` and the settle loop,
add to it.
-/

namespace Sessions

def isStart (x : Effect) : Bool := x.kind == EffectStartSession

def sq (c : Ctx) : List Effect := c.out.filter isStart

theorem sq_emit_ (c : Ctx) (e : Effect) (h : e.kind ≠ EffectStartSession) : sq (c.emit_ e) = sq c := by
  simp [sq, isStart, h]
theorem sq_setS (c : Ctx) (s : State) : sq (c.setS s) = sq c := rfl
theorem sq_modAgent (c : Ctx) k f : sq (c.modAgent k f) = sq c := rfl
theorem sq_modIssue (c : Ctx) k f : sq (c.modIssue k f) = sq c := rfl
theorem sq_modOp (c : Ctx) k f : sq (c.modOp k f) = sq c := rfl
theorem sq_ite (p : Prop) [Decidable p] (a b : Ctx) : sq (if p then a else b) = if p then sq a else sq b := by
  split <;> rfl
theorem sq_foldl {β : Type} (g : Ctx → β → Ctx) (h : ∀ c b, sq (g c b) = sq c) :
    ∀ (xs : List β) (c : Ctx), sq (xs.foldl g c) = sq c
  | [], _ => rfl
  | x :: xs, c => by rw [List.foldl_cons, sq_foldl g h xs, h]

attribute [local simp] sq_emit_ sq_setS sq_modAgent sq_modIssue sq_modOp sq_ite

@[simp] theorem Ctx.sq_removeHold (c : Ctx) k n : sq (c.removeHold k n) = sq c := by unfold Ctx.removeHold; frame
@[simp] theorem Ctx.sq_tellFailed (c : Ctx) k w : sq (c.tellFailed k w) = sq c := by unfold Ctx.tellFailed; frame
@[simp] theorem Ctx.sq_stop (c : Ctx) k w : sq (c.stop k w) = sq c := by unfold Ctx.stop; frame
@[simp] theorem Ctx.sq_settleDown (c : Ctx) k : sq (c.settleDown k) = sq c := by unfold Ctx.settleDown; frame
@[simp] theorem Ctx.sq_chargeLaunch (c : Ctx) k w : sq (c.chargeLaunch k w) = sq c := by
  unfold Ctx.chargeLaunch; frame
@[simp] theorem Ctx.sq_failAgent (c : Ctx) k w t : sq (c.failAgent k w t) = sq c := by unfold Ctx.failAgent; frame
@[simp] theorem Ctx.sq_desired (c : Ctx) ev : sq (c.desired ev) = sq c := by unfold Ctx.desired; frame
@[simp] theorem Ctx.sq_need (c : Ctx) ev b : sq (c.need ev b) = sq c := by unfold Ctx.need; frame
@[simp] theorem Ctx.sq_retry (c : Ctx) ev : sq (c.retry ev) = sq c := by unfold Ctx.retry; frame
@[simp] theorem Ctx.sq_forget (c : Ctx) ev : sq (c.forget ev) = sq c := by unfold Ctx.forget; frame
@[simp] theorem Ctx.sq_stopAsked (c : Ctx) ev : sq (c.stopAsked ev) = sq c := by unfold Ctx.stopAsked; frame
@[simp] theorem Ctx.sq_modHold (c : Ctx) k n f : sq (c.modHold k n f) = sq c := by unfold Ctx.modHold; frame
@[simp] theorem Ctx.sq_spawned (c : Ctx) ev : sq (c.spawned ev) = sq c := by unfold Ctx.spawned; frame
@[simp] theorem Ctx.sq_startRefused (c : Ctx) ev : sq (c.startRefused ev) = sq c := by
  unfold Ctx.startRefused; frame
@[simp] theorem Ctx.sq_registered (c : Ctx) ev : sq (c.registered ev) = sq c := by unfold Ctx.registered; frame
@[simp] theorem Ctx.sq_registerRefused (c : Ctx) ev : sq (c.registerRefused ev) = sq c := by
  unfold Ctx.registerRefused; frame
@[simp] theorem Ctx.sq_ready (c : Ctx) ev : sq (c.ready ev) = sq c := by unfold Ctx.ready; frame
@[simp] theorem Ctx.sq_ended (c : Ctx) ev : sq (c.ended ev) = sq c := by unfold Ctx.ended; frame
@[simp] theorem Ctx.sq_inventory (c : Ctx) ev : sq (c.inventory ev) = sq c := by
  unfold Ctx.inventory
  rw [sq_foldl, sq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.sq_stale (c : Ctx) ev : sq (c.stale ev) = sq c := by unfold Ctx.stale; frame
@[simp] theorem Ctx.sq_stopped (c : Ctx) ev : sq (c.stopped ev) = sq c := by unfold Ctx.stopped; frame
@[simp] theorem Ctx.sq_replace (c : Ctx) ev : sq (c.replace ev) = sq c := by unfold Ctx.replace; frame
@[simp] theorem Ctx.sq_fail (c : Ctx) ev : sq (c.fail ev) = sq c := by unfold Ctx.fail; frame
@[simp] theorem Ctx.sq_progress (c : Ctx) k : sq (c.progress k) = sq c := by unfold Ctx.progress; frame
@[simp] theorem Ctx.sq_work (c : Ctx) k w : sq (c.work k w) = sq c := by unfold Ctx.work; frame
@[simp] theorem Ctx.sq_registrationDue (c : Ctx) k : sq (c.registrationDue k) = sq c := by
  unfold Ctx.registrationDue; frame
@[simp] theorem Ctx.sq_restopDue (c : Ctx) k : sq (c.restopDue k) = sq c := by unfold Ctx.restopDue; frame
@[simp] theorem Ctx.sq_holdDue (c : Ctx) k : sq (c.holdDue k) = sq c := by unfold Ctx.holdDue; frame
@[simp] theorem Ctx.sq_takePendingC (c : Ctx) id : sq (c.takePendingC id) = sq c := by
  unfold Ctx.takePendingC Ctx.takePending; frame
@[simp] theorem Ctx.sq_begin (c : Ctx) id : sq (c.begin id) = sq c := by unfold Ctx.begin; frame
@[simp] theorem Ctx.sq_cancelC (c : Ctx) id : sq (c.cancelC id) = sq c := by unfold Ctx.cancelC Ctx.cancel; frame
@[simp] theorem Ctx.sq_removeWait (c : Ctx) w : sq (c.removeWait w) = sq c := by unfold Ctx.removeWait; frame
@[simp] theorem Ctx.sq_modWait (c : Ctx) w f : sq (c.modWait w f) = sq c := by unfold Ctx.modWait; frame
@[simp] theorem Ctx.sq_openWaitC (c : Ctx) w : sq (c.openWaitC w) = sq c := by
  unfold Ctx.openWaitC Ctx.openWait; frame
@[simp] theorem Ctx.sq_endWait (c : Ctx) w o : sq (c.endWait w o) = sq c := by unfold Ctx.endWait; frame
@[simp] theorem Ctx.sq_moot (c : Ctx) w o : sq (c.moot w o) = sq c := by unfold Ctx.moot; frame
@[simp] theorem Ctx.sq_waitDeclared (c : Ctx) ev : sq (c.waitDeclared ev) = sq c := by
  unfold Ctx.waitDeclared; frame
@[simp] theorem Ctx.sq_waitEnded (c : Ctx) ev : sq (c.waitEnded ev) = sq c := by unfold Ctx.waitEnded; frame
@[simp] theorem Ctx.sq_wakeC (c : Ctx) w : sq (c.wakeC w) = sq c := by unfold Ctx.wakeC Ctx.wake; frame
@[simp] theorem Ctx.sq_workPoint (c : Ctx) ev : sq (c.workPoint ev) = sq c := by unfold Ctx.workPoint; frame
@[simp] theorem Ctx.sq_wakeDue (c : Ctx) : sq c.wakeDue = sq c := by
  unfold Ctx.wakeDue
  rw [sq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.sq_mootWaits (c : Ctx) p b : sq (c.mootWaits p b) = sq c := by
  unfold Ctx.mootWaits
  rw [sq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.sq_reopenWaits (c : Ctx) p : sq (c.reopenWaits p) = sq c := by
  unfold Ctx.reopenWaits
  rw [sq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.sq_pauseSet (c : Ctx) p : sq (c.pauseSet p) = sq c := by unfold Ctx.pauseSet; frame
@[simp] theorem Ctx.sq_markOwed (c : Ctx) k : sq (c.markOwed k) = sq c := by unfold Ctx.markOwed; frame
@[simp] theorem Ctx.sq_agentRule (c : Ctx) k : sq (c.agentRule k) = sq c := by unfold Ctx.agentRule; frame
@[simp] theorem Ctx.sq_tellFacts (c : Ctx) : sq c.tellFacts = sq c := by
  unfold Ctx.tellFacts
  rw [sq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.sq_updateAlarm (c : Ctx) : sq c.updateAlarm = sq c := by unfold Ctx.updateAlarm; frame
@[simp] theorem Ctx.sq_expire (c : Ctx) : sq c.expire = sq c := by
  unfold Ctx.expire
  dsimp only
  rw [sq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.sq_replaceGateC (c : Ctx) : sq c.replaceGateC = sq c := by
  unfold Ctx.replaceGateC Ctx.replaceGate; frame

theorem phaseEffect_notStart {is : Issue} {e : Effect} (h : phaseEffect is = some e) : e.kind ≠ EffectStartSession := by
  revert h
  unfold phaseEffect
  dsimp only
  repeat' split
  all_goals intro h
  all_goals first
    | (simp at h; done)
    | (cases h; simp)

@[simp] theorem Ctx.sq_emitPhase (c : Ctx) k : sq (c.emitPhase k) = sq c := by
  rw [Ctx.emitPhase_eq]
  split
  · rfl
  · split
    · rfl
    · rename_i he
      rw [sq_modOp, sq_emit_ _ _ (phaseEffect_notStart he)]

@[simp] theorem Ctx.sq_endParkEarly (c : Ctx) k : sq (c.endParkEarly k) = sq c := by unfold Ctx.endParkEarly; frame
@[simp] theorem Ctx.sq_failedTry (c : Ctx) k : sq (c.failedTry k) = sq c := by unfold Ctx.failedTry; frame
@[simp] theorem Ctx.sq_admitted (c : Ctx) ev : sq (c.admitted ev) = sq c := by unfold Ctx.admitted; frame
@[simp] theorem Ctx.sq_issueOrNew (c : Ctx) k : sq (c.issueOrNew k) = sq c := by unfold Ctx.issueOrNew; frame
@[simp] theorem Ctx.sq_issueFactsSet (c : Ctx) ev : sq (c.issueFactsSet ev) = sq c := by
  unfold Ctx.issueFactsSet; frame
@[simp] theorem Ctx.sq_endWaitsAtClose (c : Ctx) p : sq (c.endWaitsAtClose p) = sq c := by
  unfold Ctx.endWaitsAtClose
  dsimp only
  exact sq_foldl (fun c w => c.moot w Core.RunEnd) (fun c w => Ctx.sq_moot c w _) _ c
@[simp] theorem Ctx.sq_issueFacts (c : Ctx) ev : sq (c.issueFacts ev) = sq c := by unfold Ctx.issueFacts; frame
@[simp] theorem Ctx.sq_replacePod (c : Ctx) ev : sq (c.replacePod ev) = sq c := by unfold Ctx.replacePod; frame
@[simp] theorem Ctx.sq_drift (c : Ctx) ev : sq (c.drift ev) = sq c := by unfold Ctx.drift; frame
@[simp] theorem Ctx.sq_setPod (c : Ctx) k p u v : sq (c.setPod k p u v) = sq c := by unfold Ctx.setPod; frame
@[simp] theorem Ctx.sq_podSeen (c : Ctx) ev : sq (c.podSeen ev) = sq c := by unfold Ctx.podSeen; frame
@[simp] theorem Ctx.sq_tellSave (c : Ctx) k w : sq (c.tellSave k w) = sq c := by unfold Ctx.tellSave; frame
@[simp] theorem Ctx.sq_tellUnsaved (c : Ctx) k w : sq (c.tellUnsaved k w) = sq c := by unfold Ctx.tellUnsaved; frame
@[simp] theorem Ctx.sq_movedTo (c : Ctx) k t : sq (c.movedTo k t) = sq c := by unfold Ctx.movedTo; simp
@[simp] theorem Ctx.sq_recapture (c : Ctx) k t : sq (c.recapture k t) = sq c := by unfold Ctx.recapture; frame
@[simp] theorem Ctx.sq_releaseKept (c : Ctx) ev : sq (c.releaseKept ev) = sq c := by unfold Ctx.releaseKept; frame
@[simp] theorem Ctx.sq_frozen (c : Ctx) ev : sq (c.frozen ev) = sq c := by unfold Ctx.frozen; frame
@[simp] theorem Ctx.sq_thawed (c : Ctx) ev : sq (c.thawed ev) = sq c := by unfold Ctx.thawed; frame
@[simp] theorem Ctx.sq_saved (c : Ctx) ev : sq (c.saved ev) = sq c := by unfold Ctx.saved; frame
@[simp] theorem Ctx.sq_released (c : Ctx) ev : sq (c.released ev) = sq c := by unfold Ctx.released; frame
@[simp] theorem Ctx.sq_restored (c : Ctx) ev : sq (c.restored ev) = sq c := by unfold Ctx.restored; frame
@[simp] theorem Ctx.sq_dropped (c : Ctx) id : sq (c.dropped id) = sq c := by unfold Ctx.dropped; frame
@[simp] theorem Ctx.sq_result (c : Ctx) e : sq (c.result e) = sq c := by unfold Ctx.result; frame
@[simp] theorem Ctx.sq_apply (c : Ctx) e : sq (c.apply e) = sq c := by
  have hf : ∀ (xs : List Ended) (c : Ctx), sq (xs.foldl Ctx.ended c) = sq c :=
    sq_foldl _ fun c b => Ctx.sq_ended c b
  unfold Ctx.apply
  simp [hf]
@[simp] theorem Ctx.sq_opStep (c : Ctx) k : sq (c.opStep k) = sq c := by
  unfold Ctx.opStep
  split
  · rfl
  · dsimp only
    repeat' split
    all_goals first
      | rfl
      | (simp; done)
      | (rw [sq_emitPhase, sq_modOp, sq_foldl]
         intro c a; frame)
      | (rw [sq_foldl]
         intro c a; frame)
@[simp] theorem Ctx.sq_openReplacements (c : Ctx) : sq c.openReplacements = sq c := by
  unfold Ctx.openReplacements
  rw [sq_foldl] <;> intro c a <;> frame

end Sessions
