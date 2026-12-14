import Cores.Sessions.Proofs.Issues

/-!
# Which functions give an allocation back

`rq c` is the `return_slot` effects emitted so far. The functions below emit none.
-/

namespace Sessions

def isRet (x : Effect) : Bool := x.kind == EffectReturnSlot

def rq (c : Ctx) : List Effect := c.out.filter isRet

theorem rq_emit_ (c : Ctx) (e : Effect) (h : e.kind ≠ EffectReturnSlot) : rq (c.emit_ e) = rq c := by
  simp [rq, isRet, h]
theorem rq_setS (c : Ctx) (s : State) : rq (c.setS s) = rq c := rfl
theorem rq_modAgent (c : Ctx) k f : rq (c.modAgent k f) = rq c := rfl
theorem rq_modIssue (c : Ctx) k f : rq (c.modIssue k f) = rq c := rfl
theorem rq_modOp (c : Ctx) k f : rq (c.modOp k f) = rq c := rfl
theorem rq_ite (p : Prop) [Decidable p] (a b : Ctx) : rq (if p then a else b) = if p then rq a else rq b := by
  split <;> rfl
theorem rq_foldl {β : Type} (g : Ctx → β → Ctx) (h : ∀ c b, rq (g c b) = rq c) :
    ∀ (xs : List β) (c : Ctx), rq (xs.foldl g c) = rq c
  | [], _ => rfl
  | x :: xs, c => by rw [List.foldl_cons, rq_foldl g h xs, h]

attribute [local simp] rq_emit_ rq_setS rq_modAgent rq_modIssue rq_modOp rq_ite

@[simp] theorem Ctx.rq_removeHold (c : Ctx) k n : rq (c.removeHold k n) = rq c := by unfold Ctx.removeHold; frame
@[simp] theorem Ctx.rq_tellFailed (c : Ctx) k w : rq (c.tellFailed k w) = rq c := by unfold Ctx.tellFailed; frame
@[simp] theorem Ctx.rq_stop (c : Ctx) k w : rq (c.stop k w) = rq c := by unfold Ctx.stop; frame
@[simp] theorem Ctx.rq_settleDown (c : Ctx) k : rq (c.settleDown k) = rq c := by unfold Ctx.settleDown; frame
@[simp] theorem Ctx.rq_chargeLaunch (c : Ctx) k w : rq (c.chargeLaunch k w) = rq c := by
  unfold Ctx.chargeLaunch; frame
@[simp] theorem Ctx.rq_failAgent (c : Ctx) k w t : rq (c.failAgent k w t) = rq c := by unfold Ctx.failAgent; frame
@[simp] theorem Ctx.rq_desired (c : Ctx) ev : rq (c.desired ev) = rq c := by unfold Ctx.desired; frame
@[simp] theorem Ctx.rq_need (c : Ctx) ev b : rq (c.need ev b) = rq c := by unfold Ctx.need; frame
@[simp] theorem Ctx.rq_retry (c : Ctx) ev : rq (c.retry ev) = rq c := by unfold Ctx.retry; frame
@[simp] theorem Ctx.rq_forget (c : Ctx) ev : rq (c.forget ev) = rq c := by unfold Ctx.forget; frame
@[simp] theorem Ctx.rq_stopAsked (c : Ctx) ev : rq (c.stopAsked ev) = rq c := by unfold Ctx.stopAsked; frame
@[simp] theorem Ctx.rq_modHold (c : Ctx) k n f : rq (c.modHold k n f) = rq c := by unfold Ctx.modHold; frame
@[simp] theorem Ctx.rq_spawned (c : Ctx) ev : rq (c.spawned ev) = rq c := by unfold Ctx.spawned; frame
@[simp] theorem Ctx.rq_startRefused (c : Ctx) ev : rq (c.startRefused ev) = rq c := by
  unfold Ctx.startRefused; frame
@[simp] theorem Ctx.rq_registered (c : Ctx) ev : rq (c.registered ev) = rq c := by unfold Ctx.registered; frame
@[simp] theorem Ctx.rq_registerRefused (c : Ctx) ev : rq (c.registerRefused ev) = rq c := by
  unfold Ctx.registerRefused; frame
@[simp] theorem Ctx.rq_ready (c : Ctx) ev : rq (c.ready ev) = rq c := by unfold Ctx.ready; frame
@[simp] theorem Ctx.rq_ended (c : Ctx) ev : rq (c.ended ev) = rq c := by unfold Ctx.ended; frame
@[simp] theorem Ctx.rq_inventory (c : Ctx) ev : rq (c.inventory ev) = rq c := by
  unfold Ctx.inventory
  rw [rq_foldl, rq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.rq_stale (c : Ctx) ev : rq (c.stale ev) = rq c := by unfold Ctx.stale; frame
@[simp] theorem Ctx.rq_stopped (c : Ctx) ev : rq (c.stopped ev) = rq c := by unfold Ctx.stopped; frame
@[simp] theorem Ctx.rq_replace (c : Ctx) ev : rq (c.replace ev) = rq c := by unfold Ctx.replace; frame
@[simp] theorem Ctx.rq_fail (c : Ctx) ev : rq (c.fail ev) = rq c := by unfold Ctx.fail; frame
@[simp] theorem Ctx.rq_progress (c : Ctx) k : rq (c.progress k) = rq c := by unfold Ctx.progress; frame
@[simp] theorem Ctx.rq_work (c : Ctx) k w : rq (c.work k w) = rq c := by unfold Ctx.work; frame
@[simp] theorem Ctx.rq_registrationDue (c : Ctx) k : rq (c.registrationDue k) = rq c := by
  unfold Ctx.registrationDue; frame
@[simp] theorem Ctx.rq_restopDue (c : Ctx) k : rq (c.restopDue k) = rq c := by unfold Ctx.restopDue; frame
@[simp] theorem Ctx.rq_holdDue (c : Ctx) k : rq (c.holdDue k) = rq c := by unfold Ctx.holdDue; frame
@[simp] theorem Ctx.rq_takePendingC (c : Ctx) id : rq (c.takePendingC id) = rq c := by
  unfold Ctx.takePendingC Ctx.takePending; frame
@[simp] theorem Ctx.rq_begin (c : Ctx) id : rq (c.begin id) = rq c := by unfold Ctx.begin; frame
@[simp] theorem Ctx.rq_cancelC (c : Ctx) id : rq (c.cancelC id) = rq c := by unfold Ctx.cancelC Ctx.cancel; frame
@[simp] theorem Ctx.rq_removeWait (c : Ctx) w : rq (c.removeWait w) = rq c := by unfold Ctx.removeWait; frame
@[simp] theorem Ctx.rq_modWait (c : Ctx) w f : rq (c.modWait w f) = rq c := by unfold Ctx.modWait; frame
@[simp] theorem Ctx.rq_openWaitC (c : Ctx) w : rq (c.openWaitC w) = rq c := by
  unfold Ctx.openWaitC Ctx.openWait; frame
@[simp] theorem Ctx.rq_endWait (c : Ctx) w o : rq (c.endWait w o) = rq c := by unfold Ctx.endWait; frame
@[simp] theorem Ctx.rq_moot (c : Ctx) w o : rq (c.moot w o) = rq c := by unfold Ctx.moot; frame
@[simp] theorem Ctx.rq_waitDeclared (c : Ctx) ev : rq (c.waitDeclared ev) = rq c := by
  unfold Ctx.waitDeclared; frame
@[simp] theorem Ctx.rq_waitEnded (c : Ctx) ev : rq (c.waitEnded ev) = rq c := by unfold Ctx.waitEnded; frame
@[simp] theorem Ctx.rq_wakeC (c : Ctx) w : rq (c.wakeC w) = rq c := by unfold Ctx.wakeC Ctx.wake; frame
@[simp] theorem Ctx.rq_workPoint (c : Ctx) ev : rq (c.workPoint ev) = rq c := by unfold Ctx.workPoint; frame
@[simp] theorem Ctx.rq_wakeDue (c : Ctx) : rq c.wakeDue = rq c := by
  unfold Ctx.wakeDue
  rw [rq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.rq_mootWaits (c : Ctx) p b : rq (c.mootWaits p b) = rq c := by
  unfold Ctx.mootWaits
  rw [rq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.rq_reopenWaits (c : Ctx) p : rq (c.reopenWaits p) = rq c := by
  unfold Ctx.reopenWaits
  rw [rq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.rq_endWaitsAtClose (c : Ctx) p : rq (c.endWaitsAtClose p) = rq c := by
  unfold Ctx.endWaitsAtClose
  dsimp only
  exact rq_foldl (fun c w => c.moot w Core.RunEnd) (fun c w => Ctx.rq_moot c w _) _ c
@[simp] theorem Ctx.rq_pauseSet (c : Ctx) p : rq (c.pauseSet p) = rq c := by unfold Ctx.pauseSet; frame
@[simp] theorem Ctx.rq_markOwed (c : Ctx) k : rq (c.markOwed k) = rq c := by unfold Ctx.markOwed; frame
@[simp] theorem Ctx.rq_agentRule (c : Ctx) k : rq (c.agentRule k) = rq c := by unfold Ctx.agentRule; frame
@[simp] theorem Ctx.rq_tellFacts (c : Ctx) : rq c.tellFacts = rq c := by
  unfold Ctx.tellFacts
  rw [rq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.rq_updateAlarm (c : Ctx) : rq c.updateAlarm = rq c := by unfold Ctx.updateAlarm; frame
@[simp] theorem Ctx.rq_expire (c : Ctx) : rq c.expire = rq c := by
  unfold Ctx.expire
  dsimp only
  rw [rq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.rq_replaceGateC (c : Ctx) : rq c.replaceGateC = rq c := by
  unfold Ctx.replaceGateC Ctx.replaceGate; frame
@[simp] theorem Ctx.rq_failedTry (c : Ctx) k : rq (c.failedTry k) = rq c := by unfold Ctx.failedTry; frame
@[simp] theorem Ctx.rq_tellSave (c : Ctx) k w : rq (c.tellSave k w) = rq c := by unfold Ctx.tellSave; frame
@[simp] theorem Ctx.rq_tellUnsaved (c : Ctx) k w : rq (c.tellUnsaved k w) = rq c := by unfold Ctx.tellUnsaved; frame
@[simp] theorem Ctx.rq_setPod (c : Ctx) k p u v : rq (c.setPod k p u v) = rq c := by unfold Ctx.setPod; frame
@[simp] theorem Ctx.rq_movedTo (c : Ctx) k t : rq (c.movedTo k t) = rq c := by unfold Ctx.movedTo; simp
@[simp] theorem Ctx.rq_issueOrNew (c : Ctx) k : rq (c.issueOrNew k) = rq c := by unfold Ctx.issueOrNew; frame
@[simp] theorem Ctx.rq_replacePod (c : Ctx) ev : rq (c.replacePod ev) = rq c := by unfold Ctx.replacePod; frame
@[simp] theorem Ctx.rq_drift (c : Ctx) ev : rq (c.drift ev) = rq c := by unfold Ctx.drift; frame
@[simp] theorem Ctx.rq_podSeen (c : Ctx) ev : rq (c.podSeen ev) = rq c := by unfold Ctx.podSeen; simp

theorem phaseEffect_notRet {is : Issue} {e : Effect} (h : phaseEffect is = some e) : e.kind ≠ EffectReturnSlot := by
  revert h
  unfold phaseEffect
  dsimp only
  repeat' split
  all_goals intro h
  all_goals first
    | (simp at h; done)
    | (cases h; simp)

@[simp] theorem Ctx.rq_emitPhase (c : Ctx) k : rq (c.emitPhase k) = rq c := by
  rw [Ctx.emitPhase_eq]
  split
  · rfl
  · split
    · rfl
    · rename_i he
      rw [rq_modOp, rq_emit_ _ _ (phaseEffect_notRet he)]

@[simp] theorem Ctx.rq_recapture (c : Ctx) k t : rq (c.recapture k t) = rq c := by unfold Ctx.recapture; frame
@[simp] theorem Ctx.rq_releaseKept (c : Ctx) ev : rq (c.releaseKept ev) = rq c := by unfold Ctx.releaseKept; frame
@[simp] theorem Ctx.rq_restored (c : Ctx) ev : rq (c.restored ev) = rq c := by unfold Ctx.restored; frame
@[simp] theorem Ctx.rq_openReplacements (c : Ctx) : rq c.openReplacements = rq c := by
  unfold Ctx.openReplacements
  rw [rq_foldl] <;> intro c a <;> frame

theorem Ctx.rq_grant (c : Ctx) (k : String) : rq (c.grant k) = rq c := by
  unfold Ctx.grant
  split
  · rfl
  · extract_lets now a1
    split
    extract_lets a2 a3 a4 head a5 a6 iss c1
    simp only [Ctx.emit_eq]
    split
    · rw [rq_setS, rq_modAgent, rq_emit_ _ _ (by simp)]; rfl
    · rw [rq_modAgent, rq_emit_ _ _ (by simp)]; rfl

theorem rq_foldl2 {β : Type} (g : Ctx × Bool → β → Ctx × Bool) (h : ∀ cb b, rq (g cb b).1 = rq cb.1) :
    ∀ (xs : List β) (cb : Ctx × Bool), rq (xs.foldl g cb).1 = rq cb.1
  | [], _ => rfl
  | x :: xs, cb => by rw [List.foldl_cons, rq_foldl2 g h xs, h]

@[simp] theorem Ctx.rq_line (c : Ctx) : rq c.line = rq c := by
  unfold Ctx.line
  rw [rq_foldl2]
  rintro ⟨c, hb⟩ k
  try dsimp only
  split
  · rfl
  · try dsimp only
    repeat' split
    all_goals first
      | rfl
      | (rw [Ctx.rq_grant]; try rfl)

end Sessions
