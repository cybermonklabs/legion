import Cores.Daemon.DeliveryC5
import Cores.Sessions.Proofs.C5
import Cores.Delivery.C5Triggers

/-!
# What a declared wait's wake needs of the cores, whatever routes their requests

R7 lets a declared wait end when its time comes by opening a task row; R8 has the composed step
apply each request of one core to the other in the same commit. A route theorem that the wake passes
into the delivery core's deliver obligation rests on three facts of the cores, proved here for every
limits, state and event, so they hold however the composed step routes the requests:

- `wake_first`: the sessions core closes a wait as `woken` only after the `wake` of the same wait,
  earlier in the same step's effects, unless its event is itself a `wait_ended` of cause `woken`;
- `task_cause` and `place_task_cause`: the delivery core, and its place in the composed step, end a
  wait only with cause `task`, so no request of the delivery core closes a wait as `woken`;
- `ready_opens`: a `task_ready` of entry 0, neither news-only nor a resend, for an agent the delivery
  core is ready for (`ReadyForTask`), emits the Open of the task's deliver obligation.
-/

namespace Daemon.Wake

/-! ## Lists: each element of one kind comes after one that serves it -/

/-- Every element `p` takes has, earlier in the list, an element that serves it by `q`. -/
def Before {α : Type} (p : α → Prop) (q : α → α → Prop) (l : List α) : Prop :=
  ∀ l1 x l2, l = l1 ++ x :: l2 → p x → ∃ y ∈ l1, q y x

section
variable {α : Type} {p : α → Prop} {q : α → α → Prop}

theorem Before.nil : Before p q [] := fun l1 x l2 h => by
  cases l1 <;> simp at h

theorem Before.append {a b : List α} (ha : Before p q a) (hb : Before p q b) : Before p q (a ++ b) := by
  intro l1 x l2 h hp
  rcases List.append_eq_append_iff.1 h with ⟨a', rfl, hb'⟩ | ⟨c', rfl, hc⟩
  · obtain ⟨y, hy, hq⟩ := hb a' x l2 hb' hp
    exact ⟨y, List.mem_append_right _ hy, hq⟩
  · rcases List.cons_eq_append_iff.1 hc with ⟨rfl, rfl⟩ | ⟨a'', rfl, rfl⟩
    · obtain ⟨y, hy, -⟩ := hb [] x l2 rfl hp
      exact absurd hy List.not_mem_nil
    · obtain ⟨y, hy, hq⟩ := ha l1 x a'' rfl hp
      exact ⟨y, hy, hq⟩

theorem Before.single {x : α} (hx : ¬ p x) : Before p q [x] := by
  intro l1 z l2 h hp
  rcases l1 with _ | ⟨a, l1⟩
  · simp only [List.nil_append, List.cons.injEq] at h
    exact absurd (h.1 ▸ hp) hx
  · simp only [List.cons_append, List.cons.injEq] at h
    cases l1 <;> simp at h

theorem Before.snoc {l : List α} {x : α} (h : Before p q l) (hx : p x → ∃ y ∈ l, q y x) :
    Before p q (l ++ [x]) := by
  intro l1 z l2 he hp
  rcases List.append_eq_append_iff.1 he with ⟨a', rfl, hb⟩ | ⟨c', rfl, hc⟩
  · rcases List.cons_eq_append_iff.1 hb with ⟨rfl, hz⟩ | ⟨a'', rfl, hn⟩
    · simp only [List.cons.injEq] at hz
      obtain ⟨rfl, -⟩ := hz
      obtain ⟨y, hy, hq⟩ := hx hp
      exact ⟨y, by simpa using hy, hq⟩
    · cases a'' <;> simp at hn
  · rcases List.cons_eq_append_iff.1 hc with ⟨rfl, hz⟩ | ⟨a'', rfl, rfl⟩
    · simp only [List.cons.injEq] at hz
      obtain ⟨rfl, -⟩ := hz
      obtain ⟨y, hy, hq⟩ := hx hp
      exact ⟨y, by simpa using hy, hq⟩
    · exact h l1 z a'' rfl hp

theorem Before.of_filter {l : List α} (f : α → Bool) (hf : ∀ x, p x → f x = true)
    (h : Before p q (l.filter f)) : Before p q l := by
  intro l1 x l2 he hp
  have : l.filter f = l1.filter f ++ x :: l2.filter f := by
    rw [he, List.filter_append, List.filter_cons_of_pos (hf x hp)]
  obtain ⟨y, hy, hq⟩ := h _ x _ this hp
  exact ⟨y, (List.mem_filter.1 hy).1, hq⟩

/-- The index form: each element `p` takes at index `i` has one that serves it at some `j < i`. -/
theorem Before.getElem {l : List α} (h : Before p q l) :
    ∀ i (hi : i < l.length), p l[i] → ∃ j, ∃ hj : j < i, q (l[j]'(Nat.lt_trans hj hi)) l[i] := by
  intro i hi hp
  have he : l = l.take i ++ l[i] :: l.drop (i + 1) := by
    simp [List.take_append_drop]
  obtain ⟨y, hy, hq⟩ := h _ _ _ he hp
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hy
  have hj' : j < i := by simpa using (Nat.lt_of_lt_of_le hj (List.length_take_le _ _))
  exact ⟨j, hj', by simpa [List.getElem_take] using hq⟩

end

/-! ## The sessions core: a Close as `woken` comes after its wait's `wake` -/

section Sessions
open Sessions

/-- A Close of a wait as `woken`. -/
def WokenClose (x : Sessions.Effect) : Prop :=
  x.kind = EffectClose ∧ x.close.kind = KindWait ∧ x.close.outcome = "woken"

/-- `y` is the `wake` of the wait `x` closes: its task is `wait:` and the subject, and its agent and
wait form the subject. -/
def WakeOf (y x : Sessions.Effect) : Prop :=
  y.kind = EffectWake ∧ y.wake.task = "wait:" ++ x.close.subject ∧
    x.close.subject = y.wake.agent ++ "/" ++ y.wake.wait

/-- The sessions core's effects in which every Close as `woken` comes after its wait's `wake`. -/
abbrev WakeFirst (fx : List Sessions.Effect) : Prop := Before WokenClose WakeOf fx

/-- The effects `WakeFirst` reads: wakes and Closes as `woken`. -/
def wakeOrWoken (x : Sessions.Effect) : Bool :=
  x.kind == EffectWake || (x.kind == EffectClose && x.close.outcome == "woken")

def wk (c : Ctx) : List Sessions.Effect := c.out.filter wakeOrWoken

theorem wk_emit_ (c : Ctx) (x : Sessions.Effect) (h : wakeOrWoken x = false) : wk (c.emit_ x) = wk c := by
  simp only [wk, Ctx.emit__out, List.filter_append]
  have : wakeOrWoken { x with id := c.s.lastEffect + 1 } = false := h
  simp [this]

theorem wk_emit_snoc (c : Ctx) (x : Sessions.Effect) :
    wk (c.emit_ x) = wk c ++ (if wakeOrWoken x then [{ x with id := c.s.lastEffect + 1 }] else []) := by
  simp only [wk, Ctx.emit__out, List.filter_append]
  have : wakeOrWoken { x with id := c.s.lastEffect + 1 } = wakeOrWoken x := rfl
  cases h : wakeOrWoken x <;> simp [this, h]

theorem wk_setS (c : Ctx) (s : State) : wk (c.setS s) = wk c := rfl
theorem wk_modAgent (c : Ctx) k f : wk (c.modAgent k f) = wk c := rfl
theorem wk_modIssue (c : Ctx) k f : wk (c.modIssue k f) = wk c := rfl
theorem wk_modOp (c : Ctx) k f : wk (c.modOp k f) = wk c := rfl
theorem wk_ite (p : Prop) [Decidable p] (a b : Ctx) : wk (if p then a else b) = if p then wk a else wk b := by
  split <;> rfl

theorem wk_foldl {β : Type} (g : Ctx → β → Ctx) (h : ∀ c b, wk (g c b) = wk c) :
    ∀ (xs : List β) (c : Ctx), wk (xs.foldl g c) = wk c
  | [], _ => rfl
  | x :: xs, c => by rw [List.foldl_cons, wk_foldl g h xs, h]

theorem wk_foldl2 {β : Type} (g : Ctx × Bool → β → Ctx × Bool) (h : ∀ cb b, wk (g cb b).1 = wk cb.1) :
    ∀ (xs : List β) (cb : Ctx × Bool), wk (xs.foldl g cb).1 = wk cb.1
  | [], _ => rfl
  | x :: xs, cb => by rw [List.foldl_cons, wk_foldl2 g h xs, h]

attribute [local simp] wk_emit_ wk_setS wk_modAgent wk_modIssue wk_modOp wk_ite wakeOrWoken

theorem Ctx.wk_removeHold (c : Ctx) k n : wk (c.removeHold k n) = wk c := by unfold Ctx.removeHold; frame
theorem Ctx.wk_tellFailed (c : Ctx) k w : wk (c.tellFailed k w) = wk c := by unfold Ctx.tellFailed; frame
attribute [local simp] Ctx.wk_removeHold Ctx.wk_tellFailed
theorem Ctx.wk_stop (c : Ctx) k w : wk (c.stop k w) = wk c := by unfold Ctx.stop; frame
theorem Ctx.wk_settleDown (c : Ctx) k : wk (c.settleDown k) = wk c := by unfold Ctx.settleDown; frame
theorem Ctx.wk_chargeLaunch (c : Ctx) k w : wk (c.chargeLaunch k w) = wk c := by unfold Ctx.chargeLaunch; frame
attribute [local simp] Ctx.wk_stop Ctx.wk_settleDown Ctx.wk_chargeLaunch
theorem Ctx.wk_failAgent (c : Ctx) k w t : wk (c.failAgent k w t) = wk c := by unfold Ctx.failAgent; frame
theorem Ctx.wk_need (c : Ctx) ev b : wk (c.need ev b) = wk c := by unfold Ctx.need; frame
theorem Ctx.wk_retry (c : Ctx) ev : wk (c.retry ev) = wk c := by unfold Ctx.retry; frame
theorem Ctx.wk_forget (c : Ctx) ev : wk (c.forget ev) = wk c := by unfold Ctx.forget; frame
theorem Ctx.wk_stopAsked (c : Ctx) ev : wk (c.stopAsked ev) = wk c := by unfold Ctx.stopAsked; frame
theorem Ctx.wk_modHold (c : Ctx) k n f : wk (c.modHold k n f) = wk c := by unfold Ctx.modHold; frame
attribute [local simp] Ctx.wk_failAgent Ctx.wk_modHold
theorem Ctx.wk_spawned (c : Ctx) ev : wk (c.spawned ev) = wk c := by unfold Ctx.spawned; frame
theorem Ctx.wk_startRefused (c : Ctx) ev : wk (c.startRefused ev) = wk c := by unfold Ctx.startRefused; frame
theorem Ctx.wk_registered (c : Ctx) ev : wk (c.registered ev) = wk c := by unfold Ctx.registered; frame
theorem Ctx.wk_registerRefused (c : Ctx) ev : wk (c.registerRefused ev) = wk c := by
  unfold Ctx.registerRefused; frame
theorem Ctx.wk_ready (c : Ctx) ev : wk (c.ready ev) = wk c := by unfold Ctx.ready; frame
theorem Ctx.wk_ended (c : Ctx) ev : wk (c.ended ev) = wk c := by unfold Ctx.ended; frame
attribute [local simp] Ctx.wk_ended
theorem Ctx.wk_inventory (c : Ctx) ev : wk (c.inventory ev) = wk c := by
  unfold Ctx.inventory
  rw [wk_foldl, wk_foldl] <;> intro c a <;> frame
theorem Ctx.wk_stale (c : Ctx) ev : wk (c.stale ev) = wk c := by unfold Ctx.stale; frame
theorem Ctx.wk_stopped (c : Ctx) ev : wk (c.stopped ev) = wk c := by unfold Ctx.stopped; frame
theorem Ctx.wk_replace (c : Ctx) ev : wk (c.replace ev) = wk c := by unfold Ctx.replace; frame
theorem Ctx.wk_fail (c : Ctx) ev : wk (c.fail ev) = wk c := by unfold Ctx.fail; frame
theorem Ctx.wk_progress (c : Ctx) k : wk (c.progress k) = wk c := by unfold Ctx.progress; frame
theorem Ctx.wk_work (c : Ctx) k w : wk (c.work k w) = wk c := by unfold Ctx.work; frame
theorem Ctx.wk_registrationDue (c : Ctx) k : wk (c.registrationDue k) = wk c := by
  unfold Ctx.registrationDue; frame
theorem Ctx.wk_restopDue (c : Ctx) k : wk (c.restopDue k) = wk c := by unfold Ctx.restopDue; frame
theorem Ctx.wk_holdDue (c : Ctx) k : wk (c.holdDue k) = wk c := by unfold Ctx.holdDue; frame
attribute [local simp] Ctx.wk_registrationDue Ctx.wk_restopDue Ctx.wk_holdDue
theorem Ctx.wk_takePendingC (c : Ctx) id : wk (c.takePendingC id) = wk c := by
  unfold Ctx.takePendingC Ctx.takePending; frame
theorem Ctx.wk_begin (c : Ctx) id : wk (c.begin id) = wk c := by unfold Ctx.begin; frame
theorem Ctx.wk_cancelC (c : Ctx) id : wk (c.cancelC id) = wk c := by unfold Ctx.cancelC Ctx.cancel; frame
theorem Ctx.wk_markOwed (c : Ctx) k : wk (c.markOwed k) = wk c := by unfold Ctx.markOwed; frame
theorem Ctx.wk_agentRule (c : Ctx) k : wk (c.agentRule k) = wk c := by unfold Ctx.agentRule; frame
attribute [local simp] Ctx.wk_takePendingC Ctx.wk_cancelC Ctx.wk_markOwed Ctx.wk_agentRule
theorem Ctx.wk_tellFacts (c : Ctx) : wk c.tellFacts = wk c := by
  unfold Ctx.tellFacts
  rw [wk_foldl] <;> intro c a <;> frame
theorem Ctx.wk_updateAlarm (c : Ctx) : wk c.updateAlarm = wk c := by unfold Ctx.updateAlarm; frame
theorem Ctx.wk_expire (c : Ctx) : wk c.expire = wk c := by
  unfold Ctx.expire
  dsimp only
  rw [wk_foldl] <;> intro c a <;> frame
theorem Ctx.wk_replaceGateC (c : Ctx) : wk c.replaceGateC = wk c := by
  unfold Ctx.replaceGateC Ctx.replaceGate; frame
attribute [local simp] Ctx.wk_replaceGateC

theorem phaseEffect_wk {is : Issue} {e : Sessions.Effect} (h : phaseEffect is = some e) : wakeOrWoken e = false := by
  revert h
  unfold phaseEffect
  dsimp only
  repeat' split
  all_goals intro h
  all_goals first
    | (simp at h; done)
    | (cases h; simp)

theorem Ctx.wk_emitPhase (c : Ctx) k : wk (c.emitPhase k) = wk c := by
  rw [Ctx.emitPhase_eq]
  split
  · rfl
  · split
    · rfl
    · rename_i he
      rw [wk_modOp, wk_emit_ _ _ (phaseEffect_wk he)]
attribute [local simp] Ctx.wk_emitPhase

theorem Ctx.wk_endParkEarly (c : Ctx) k : wk (c.endParkEarly k) = wk c := by unfold Ctx.endParkEarly; frame
theorem Ctx.wk_failedTry (c : Ctx) k : wk (c.failedTry k) = wk c := by unfold Ctx.failedTry; frame
theorem Ctx.wk_setPod (c : Ctx) k p u v : wk (c.setPod k p u v) = wk c := by unfold Ctx.setPod; frame
theorem Ctx.wk_tellSave (c : Ctx) k w : wk (c.tellSave k w) = wk c := by unfold Ctx.tellSave; frame
theorem Ctx.wk_tellUnsaved (c : Ctx) k w : wk (c.tellUnsaved k w) = wk c := by unfold Ctx.tellUnsaved; frame
attribute [local simp] Ctx.wk_endParkEarly Ctx.wk_failedTry Ctx.wk_setPod Ctx.wk_tellSave Ctx.wk_tellUnsaved
theorem Ctx.wk_movedTo (c : Ctx) k t : wk (c.movedTo k t) = wk c := by unfold Ctx.movedTo; simp
attribute [local simp] Ctx.wk_movedTo
theorem Ctx.wk_recapture (c : Ctx) k t : wk (c.recapture k t) = wk c := by unfold Ctx.recapture; frame
attribute [local simp] Ctx.wk_recapture
theorem Ctx.wk_admitted (c : Ctx) ev : wk (c.admitted ev) = wk c := by unfold Ctx.admitted; frame
theorem Ctx.wk_replacePod (c : Ctx) ev : wk (c.replacePod ev) = wk c := by unfold Ctx.replacePod; frame
theorem Ctx.wk_drift (c : Ctx) ev : wk (c.drift ev) = wk c := by unfold Ctx.drift; frame
theorem Ctx.wk_releaseKept (c : Ctx) ev : wk (c.releaseKept ev) = wk c := by unfold Ctx.releaseKept; frame
theorem Ctx.wk_frozen (c : Ctx) ev : wk (c.frozen ev) = wk c := by unfold Ctx.frozen; frame
theorem Ctx.wk_thawed (c : Ctx) ev : wk (c.thawed ev) = wk c := by unfold Ctx.thawed; frame
theorem Ctx.wk_saved (c : Ctx) ev : wk (c.saved ev) = wk c := by unfold Ctx.saved; frame
theorem Ctx.wk_released (c : Ctx) ev : wk (c.released ev) = wk c := by unfold Ctx.released; frame
theorem Ctx.wk_restored (c : Ctx) ev : wk (c.restored ev) = wk c := by unfold Ctx.restored; frame
theorem Ctx.wk_dropped (c : Ctx) id : wk (c.dropped id) = wk c := by unfold Ctx.dropped; frame
attribute [local simp] Ctx.wk_frozen Ctx.wk_thawed Ctx.wk_saved Ctx.wk_released Ctx.wk_restored Ctx.wk_dropped
  Ctx.wk_spawned Ctx.wk_startRefused Ctx.wk_stopped
theorem Ctx.wk_result (c : Ctx) e : wk (c.result e) = wk c := by unfold Ctx.result; frame
theorem Ctx.wk_opStep (c : Ctx) k : wk (c.opStep k) = wk c := by
  unfold Ctx.opStep
  split
  · rfl
  · dsimp only
    repeat' split
    all_goals first
      | rfl
      | (simp; done)
      | (rw [Ctx.wk_emitPhase, wk_modOp, wk_foldl]
         intro c a; frame)
      | (rw [wk_foldl]
         intro c a; frame)
theorem Ctx.wk_openReplacements (c : Ctx) : wk c.openReplacements = wk c := by
  unfold Ctx.openReplacements
  rw [wk_foldl] <;> intro c a <;> frame
theorem Ctx.wk_grant (c : Ctx) k : wk (c.grant k) = wk c := by unfold Ctx.grant; frame
attribute [local simp] Ctx.wk_grant
theorem Ctx.wk_line (c : Ctx) : wk c.line = wk c := by
  unfold Ctx.line
  rw [wk_foldl2]
  rintro ⟨c, hb⟩ k
  frame


/-! ### The waits' functions: only a wake closes a wait as `woken` -/

theorem Ctx.wk_removeWait (c : Ctx) w : wk (c.removeWait w) = wk c := rfl
theorem Ctx.wk_modWait (c : Ctx) w f : wk (c.modWait w f) = wk c := rfl
attribute [local simp] Ctx.wk_removeWait Ctx.wk_modWait

theorem Ctx.wk_endWait (c : Ctx) (w : Wait) (o : String) (ho : o ≠ "woken") : wk (c.endWait w o) = wk c := by
  unfold Ctx.endWait
  dsimp only
  split
  · rw [wk_emit_ _ _ (by simp [ho])]; rfl
  · rfl

theorem Ctx.wk_openWaitC (c : Ctx) w : wk (c.openWaitC w) = wk c := by
  unfold Ctx.openWaitC Ctx.openWait; frame
theorem Ctx.wk_moot (c : Ctx) w b : wk (c.moot w b) = wk c := by unfold Ctx.moot; frame
attribute [local simp] Ctx.wk_openWaitC Ctx.wk_moot

theorem Ctx.wk_waitDeclared (c : Ctx) ev : wk (c.waitDeclared ev) = wk c := by
  unfold Ctx.waitDeclared
  pairs
  repeat' split
  all_goals first
    | rfl
    | simp [Ctx.wk_endWait _ _ _ (show waitNewWait ≠ "woken" by decide)]

theorem Ctx.wk_waitEnded (c : Ctx) (ev : WaitEnded) (h : ev.cause ≠ "woken") :
    wk (c.waitEnded ev) = wk c := by
  unfold Ctx.waitEnded
  dsimp only
  split
  · rfl
  · split
    · rfl
    · split
      · simp
      · exact Ctx.wk_endWait _ _ _ h

theorem Ctx.wk_mootWaits (c : Ctx) p b : wk (c.mootWaits p b) = wk c := by
  unfold Ctx.mootWaits
  rw [wk_foldl] <;> intro c a <;> frame
theorem Ctx.wk_reopenWaits (c : Ctx) p : wk (c.reopenWaits p) = wk c := by
  unfold Ctx.reopenWaits
  rw [wk_foldl] <;> intro c a <;> frame
attribute [local simp] Ctx.wk_mootWaits Ctx.wk_reopenWaits
theorem Ctx.wk_pauseSet (c : Ctx) p : wk (c.pauseSet p) = wk c := by unfold Ctx.pauseSet; frame
theorem Ctx.wk_issueOrNew (c : Ctx) k : wk (c.issueOrNew k) = wk c := by unfold Ctx.issueOrNew; frame
attribute [local simp] Ctx.wk_issueOrNew
theorem Ctx.wk_issueFactsSet (c : Ctx) ev : wk (c.issueFactsSet ev) = wk c := by
  unfold Ctx.issueFactsSet; frame
attribute [local simp] Ctx.wk_issueFactsSet
theorem Ctx.wk_issueFacts (c : Ctx) ev : wk (c.issueFacts ev) = wk c := by unfold Ctx.issueFacts; frame
theorem Ctx.wk_podSeen (c : Ctx) ev : wk (c.podSeen ev) = wk c := by unfold Ctx.podSeen; frame
theorem Ctx.wk_desired (c : Ctx) ev : wk (c.desired ev) = wk c := by
  unfold wk; rw [(Ctx.desired_frame c ev).2.1]

theorem not_wokenClose_of_kind {x : Sessions.Effect} (h : x.kind ≠ EffectClose) : ¬ WokenClose x :=
  fun hx => h hx.1

/-- A wake keeps the order: its `wake` comes before its Close as `woken`. -/
theorem WakeFirst.wakeC {c : Ctx} (h : WakeFirst (wk c)) (w : Wait) : WakeFirst (wk (c.wakeC w)) := by
  unfold Ctx.wakeC Ctx.wake
  split
  · dsimp only
    unfold Ctx.endWait
    dsimp only
    have h1 := h.snoc (x := { ({ kind := EffectWake, wake := {
        task := "wait:" ++ waitSubject w, agent := w.agent, run := w.run, wait := w.id } } : Sessions.Effect) with
        id := c.s.lastEffect + 1 })
      (fun hp => absurd hp (not_wokenClose_of_kind (show (EffectWake : String) ≠ EffectClose by decide)))
    split
    · rw [wk_emit_snoc, Ctx.wk_removeWait, wk_emit_snoc]
      simp only [wakeOrWoken, waitWoken, beq_self_eq_true, Bool.true_or, Bool.or_true, Bool.and_self,
        ↓reduceIte]
      refine h1.snoc fun _ => ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl, rfl⟩
    · rw [Ctx.wk_removeWait, wk_emit_snoc]
      simp only [wakeOrWoken, beq_self_eq_true, Bool.true_or, ↓reduceIte]
      exact h1
  · exact h

theorem WakeFirst.workPoint {c : Ctx} (h : WakeFirst (wk c)) (ev : WorkPoint) :
    WakeFirst (wk (c.workPoint ev)) := by
  unfold Ctx.workPoint
  split
  · exact h
  · split
    · exact h
    · simp only [Ctx.wake_eq]
      split
      · exact h.wakeC _
      · rw [Ctx.wk_modWait]; exact h.wakeC _

theorem WakeFirst.wakeDue {c : Ctx} (h : WakeFirst (wk c)) : WakeFirst (wk c.wakeDue) := by
  unfold Ctx.wakeDue
  suffices hf : ∀ (ws : List Wait) (c : Ctx), WakeFirst (wk c) →
      WakeFirst (wk (ws.foldl (fun c w => if w.due = true then (c.wake w).1 else c) c)) from hf _ _ h
  intro ws
  induction ws with
  | nil => intro c h; exact h
  | cons w ws ih =>
    intro c h
    simp only [List.foldl_cons]
    refine ih _ ?_
    split
    · exact h.wakeC w
    · exact h

theorem WakeFirst.reconcile {c : Ctx} (h : WakeFirst (wk c)) : WakeFirst (wk c.reconcile) := by
  unfold Ctx.reconcile
  dsimp only
  refine WakeFirst.wakeDue ?_
  rw [Ctx.wk_line, wk_foldl _ (fun c k => by rw [Ctx.wk_agentRule, Ctx.wk_markOwed]), Ctx.wk_openReplacements,
    wk_foldl _ (fun c k => Ctx.wk_opStep c k)]
  exact h

theorem WakeFirst.settle : ∀ (n : Nat) {c : Ctx}, WakeFirst (wk c) → WakeFirst (wk (Ctx.settle n c))
  | 0, _, h => h
  | n + 1, c, h => by
    unfold Ctx.settle
    dsimp only
    split
    · exact h.reconcile
    · exact WakeFirst.settle n h.reconcile

/-- The handler of every event but a `wait_ended` of cause `woken` keeps the order. -/
theorem WakeFirst.apply {c : Ctx} {e : Event} (h : WakeFirst (wk c))
    (he : ¬ (e.kind = EventWaitEnded ∧ e.waitEnded.cause = "woken")) : WakeFirst (wk (c.apply e)) := by
  have hd : ∀ {c₁ c₂ : Ctx} {p : Prop} [Decidable p], (p → WakeFirst (wk c₁)) → (¬p → WakeFirst (wk c₂)) →
      WakeFirst (wk (if p then c₁ else c₂)) := by
    intro c₁ c₂ p _ h₁ h₂; split
    · exact h₁ ‹_›
    · exact h₂ ‹_›
  have hw : ∀ {c' : Ctx}, wk c' = wk c → WakeFirst (wk c') := fun h' => h' ▸ h
  unfold Ctx.apply
  dsimp only
  refine hd (fun _ => hw (Ctx.wk_desired ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_issueFacts ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_admitted ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_pauseSet ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_replacePod ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_drift ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_podSeen ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_need ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_need ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_retry ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_waitDeclared ..)) fun _ => ?_
  refine hd (fun hk => hw (Ctx.wk_waitEnded _ _ fun hc => he ⟨by simpa using hk, hc⟩)) fun _ => ?_
  refine hd (fun _ => h.workPoint _) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_forget ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_stopAsked ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_ended ..)) fun _ => ?_
  refine hd (fun _ => hw (wk_foldl _ (fun c b => Ctx.wk_ended c b) _ _)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_inventory ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_stale ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_registered ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_registerRefused ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_ready ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_begin ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_result ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_replace ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_fail ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_progress ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_work ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.wk_releaseKept ..)) fun _ => ?_
  exact h

/-- `wake_first`: in the sessions core's effects, every Close of a wait as `woken` comes after the
`wake` of that wait, unless the event is itself a `wait_ended` of cause `woken`. -/
theorem wake_first (l : Sessions.Limits) (s : Sessions.State) (e : Sessions.Event)
    (he : ¬ (e.kind = EventWaitEnded ∧ e.waitEnded.cause = "woken")) : WakeFirst (Sessions.step l s e).2 := by
  unfold Sessions.step
  dsimp only
  refine Before.of_filter wakeOrWoken (fun x hx => by simp [wakeOrWoken, hx.1, hx.2.2]) ?_
  show WakeFirst (wk _)
  rw [Ctx.wk_updateAlarm, Ctx.wk_tellFacts]
  refine WakeFirst.settle _ (WakeFirst.apply ?_ he)
  rw [Ctx.wk_expire]
  exact Before.nil

end Sessions

/-! ## The delivery core ends a wait only with cause `task`

Every function of the copy only appends effects (`Delivery.Ext`); `WE st st'` says each it appended
that ends a wait names the cause `task`. Only `taskReady` emits one. One lemma `we.<function>` for
each function, which `we_peel` finds by name, as `Delivery.ext_peel` finds `<function>_ext`. -/

section DeliveryCore
open Delivery

/-- An effect that ends a wait names the cause `task`. -/
def TaskCause (x : Delivery.Effect) : Prop := x.kind = EffectWaitEnded → x.waitEnded.cause = "task"

/-- `st'` appended to `st`'s effects only effects of `TaskCause`. -/
def WE (st st' : St) : Prop := ∃ new, st'.effects = st.effects ++ new ∧ ∀ x ∈ new, TaskCause x

theorem WE.refl (st : St) : WE st st := ⟨[], by simp, by simp⟩

theorem WE.trans {a b c : St} (h1 : WE a b) (h2 : WE b c) : WE a c := by
  obtain ⟨n1, e1, p1⟩ := h1
  obtain ⟨n2, e2, p2⟩ := h2
  refine ⟨n1 ++ n2, by rw [e2, e1, List.append_assoc], fun x hx => ?_⟩
  rcases List.mem_append.1 hx with hx | hx
  · exact p1 x hx
  · exact p2 x hx

theorem WE.of_same {st st' : St} (he : st'.effects = st.effects) : WE st st' := ⟨[], by simp [he], by simp⟩

namespace we
variable (st : St)

theorem emit (x : Effect) (hx : TaskCause x) : WE st (st.emit x) :=
  ⟨[{ x with id := st.s.lastEffect + 1 }], rfl, fun y hy => by
    rw [List.mem_singleton] at hy; subst hy; exact hx⟩
theorem emitAwaited (x : Effect) (hx : TaskCause x) : WE st (st.emitAwaited x).1 :=
  ⟨[{ x with id := st.s.lastEffect + 1 }], rfl, fun y hy => by
    rw [List.mem_singleton] at hy; subst hy; exact hx⟩
theorem setState (s : State) : WE st (st.setState s) := WE.of_same rfl
theorem setSessions (xs : List Session) : WE st (st.setSessions xs) := WE.of_same rfl
theorem setTasks (us : List Task) : WE st (st.setTasks us) := WE.of_same rfl
theorem setNotices (ns : List Notice) : WE st (st.setNotices ns) := WE.of_same rfl
theorem setPending (ps : List Pending) : WE st (st.setPending ps) := WE.of_same rfl
theorem setOwed (os : List Owed) : WE st (st.setOwed os) := WE.of_same rfl
theorem owe (o : Owed) : WE st (st.owe o) := WE.of_same rfl
theorem onSession (a : String) (f : Session → Session) : WE st (st.onSession a f) := WE.of_same rfl
theorem onTask (seq : Int64) (f : Task → Task) : WE st (st.onTask seq f) := WE.of_same rfl
theorem onNotice (id : String) (f : Notice → Notice) : WE st (st.onNotice id f) := WE.of_same rfl
theorem onNoticeIdx (i : Nat) (f : Notice → Notice) : WE st (st.onNoticeIdx i f) := WE.of_same rfl
theorem addTask (u : Task) : WE st (st.addTask u) := WE.of_same rfl
theorem removeTask (seq : Int64) : WE st (st.removeTask seq) := WE.of_same rfl
theorem removeNotice (id : String) : WE st (st.removeNotice id) := WE.of_same rfl
theorem begin (id : Core.EffectID) : WE st (st.begin id) := WE.of_same rfl
theorem ensureSession (a : String) : WE st (st.ensureSession a) := by
  unfold St.ensureSession; split
  · exact WE.refl _
  · exact WE.of_same rfl
theorem takePending (id : Core.EffectID) : WE st (st.takePending id).1 := by
  unfold St.takePending; split
  · exact WE.of_same rfl
  · exact WE.refl _
theorem cancel (id : Core.EffectID) : WE st (st.cancel id).1 := by
  unfold St.cancel; split
  · exact WE.refl _
  · split <;> exact WE.of_same rfl
theorem observe (a : String) (obs : Obs) : WE st (st.observe a obs).1 := by
  unfold St.observe; split
  · exact WE.of_same rfl
  · exact WE.refl _
theorem entry (a role : String) (f : RoleEntry → RoleEntry) : WE st (st.entry a role f) := by
  unfold St.entry; dsimp only; split <;> exact WE.of_same rfl
theorem dropWithdrawn (seq : Int64) : WE st (st.dropWithdrawn seq).1 := by
  unfold St.dropWithdrawn; split
  · split
    · exact WE.of_same rfl
    · exact WE.refl _
  · exact WE.refl _
theorem endOwed (p : Owed → Bool) (mk : Owed → Effect) (hmk : ∀ o, TaskCause (mk o)) :
    WE st (st.endOwed p mk) := by
  unfold St.endOwed
  dsimp only
  suffices h : ∀ (L : List Owed) (st0 : St),
      WE st0 (L.foldl (fun st o => if p o then st.emit (mk o) else st) st0) from
    (h _ _).trans (setOwed _ _)
  intro L
  induction L with
  | nil => intro st0; exact WE.refl _
  | cons o os ih =>
    intro st0
    simp only [List.foldl_cons]
    split
    · exact (emit _ _ (hmk o)).trans (ih _)
    · exact ih _

end we

theorem taskCause_closing (outcome : String) (o : Owed) : TaskCause (closing outcome o) := by
  intro h; simp [closing, closeEffect, effect, EffectClose, EffectWaitEnded] at h
theorem taskCause_mooting (by_ : String) (o : Owed) : TaskCause (mooting by_ o) := by
  intro h; simp [mooting, mootEffect, effect, EffectMoot, EffectWaitEnded] at h

/-- Proves an effect constructor's `TaskCause`: it ends no wait, or it ends one with cause `task`. -/
macro "causes" : tactic => `(tactic| (intro h; first
  | rfl
  | (exfalso; revert h; simp only [effect, openEffect, closeEffect, mootEffect, renderEffect, prepareEffect,
      promptEffect, askStateEffect, compactEffect, publishEffect, taskStartedEffect, taskEndedEffect,
      invalidateEffect, noticeCarriedEffect, needEffect, noNeedEffect, replaceEffect, failEffect, progressEffect,
      workEffect, waitEndedEffect, alarmEffect, EffectOpen, EffectClose, EffectMoot, EffectRender, EffectPrepare,
      EffectPrompt, EffectAskState, EffectCompact, EffectPublish, EffectTaskStarted, EffectTaskEnded,
      EffectInvalidateWork, EffectNoticeCarried, EffectAlarm, EffectNeed, EffectNoNeed, EffectReplace, EffectFail,
      EffectProgress, EffectWork, EffectWaitEnded] <;> decide)))

/-- The functions `we_peel` peels, each by its lemma `we.<function>`. -/
def wePeelable : List Lean.Name :=
  [``St.requeueOrDrop, ``St.requeued, ``St.addNotice, ``St.openDeliver, ``St.chargePrompt, ``St.busy,
   ``St.unneed, ``St.dropWithdrawn, ``St.entry, ``St.observe, ``St.cancel, ``St.takePending,
   ``St.ensureSession, ``St.begin, ``St.removeNotice, ``St.removeTask, ``St.addTask, ``St.onSession,
   ``St.onTask, ``St.onNotice, ``St.onNoticeIdx, ``St.setSessions, ``St.setTasks, ``St.setNotices,
   ``St.setPending, ``St.setState, ``St.emit, ``St.emitAwaited, ``St.confirm, ``St.closeCarried,
   ``St.mootCarried, ``St.mootAgent, ``St.answerRejected, ``St.answerOutcome, ``St.resultError,
   ``St.resultOutcome, ``St.replayedStart, ``St.endOwed, ``St.setOwed, ``St.downNotices, ``St.round,
   ``St.roundSessions, ``St.roundNotices, ``St.dispatchNotice, ``St.noticeRoute, ``St.noticeVoid,
   ``St.noticeSend, ``St.voidPublishing, ``St.ask, ``St.relaunchRecord, ``St.send, ``St.expireOne,
   ``St.tellWork, ``St.updateAlarm, ``St.owe]

theorem we_foldl_st {α : Type} (g : St → α → St) (hg : ∀ st a, WE st (g st a)) :
    ∀ (L : List α) (st : St), WE st (L.foldl g st)
  | [], _ => WE.refl _
  | a :: as, st => (hg st a).trans (we_foldl_st g hg as _)

theorem we_foldl_pair {α : Type} (g : St × Bool → α → St × Bool) (hg : ∀ acc a, WE acc.1 (g acc a).1) :
    ∀ (L : List α) (acc : St × Bool), WE acc.1 (L.foldl g acc).1
  | [], _ => WE.refl _
  | a :: as, acc => (hg acc a).trans (we_foldl_pair g hg as _)

open Lean Elab Tactic Meta in
/-- Puts the goals that are `WE` first, the side conditions after them. -/
def weFirst : TacticM Unit := do
  let gs ← getGoals
  let isWE := fun (g : MVarId) => do return (← instantiateMVars (← g.getType)).isAppOf ``WE
  let wes ← gs.filterM isWE
  let others ← gs.filterM fun g => do return !(← isWE g)
  setGoals (wes ++ others)

open Lean Elab Tactic Meta in
/-- Peels the outermost call of the chain on the right of a `WE` goal, as `Delivery.ext_peel` peels
an `Ext` goal: `WE st (f X …)` becomes `WE st X`, and `WE X (f X …)` is closed by `we.f`. -/
elab "we_peel" : tactic => withMainContext do
  let g ← getMainGoal
  let ty := (← instantiateMVars (← g.getType)).consumeMData
  unless ty.isAppOf ``WE do throwError "we_peel: not a WE goal"
  let args := ty.getAppArgs
  let st := args[0]!
  let t := args[1]!.consumeMData.headBeta
  if t == st then
    evalTactic (← `(tactic| exact WE.refl _))
    return
  if t.isAppOfArity ``Prod.fst 3 && t.appArg!.consumeMData.isAppOfArity ``Prod.mk 4 then
    evalTactic (← `(tactic| dsimp only))
    return
  let call := if t.isAppOfArity ``Prod.fst 3 then t.appArg!.consumeMData.headBeta else t
  if call.isAppOfArity ``List.foldl 5 then
    if t.isAppOfArity ``Prod.fst 3 then
      evalTactic (← `(tactic| refine WE.trans ?_ (we_foldl_pair _ ?_ _ _)))
    else
      evalTactic (← `(tactic| refine WE.trans ?_ (we_foldl_st _ ?_ _ _)))
    weFirst
    return
  let some h := call.getAppFn.constName? | throwError "we_peel: no call in {call}"
  unless wePeelable.contains h do throwError "we_peel: {h} is not peeled"
  let some x := call.getAppArgs[0]? | throwError "we_peel: no argument"
  let xs ← Term.exprToSyntax x
  let lem := mkIdent (Name.mkStr `Daemon.Wake.we h.getString!)
  evalTactic (← `(tactic| refine WE.trans (b := $xs) ?_ ?_))
  evalTactic (← `(tactic| rotate_left))
  evalTactic (← `(tactic| apply $lem:ident))
  if h == ``St.emit || h == ``St.emitAwaited then evalTactic (← `(tactic| causes))
  weFirst

/-- A body: peel where it is a call; else inline the `let`s, or split the outermost `if` or `match`. -/
macro "we_body" : tactic => `(tactic| repeat' (first | we_peel | dsimp only | split))

/-- A fold's step: its body for every accumulator and element. -/
macro "we_fold" : tactic => `(tactic| (intro _ _; we_body))

namespace we
variable (st : St)

theorem unneed (n : Notice) : WE st (st.unneed n) := by unfold St.unneed; we_body
theorem busy (a task : String) (newer : Bool) : WE st (st.busy a task newer) := by unfold St.busy; we_body
theorem chargePrompt (a : String) : WE st (st.chargePrompt a) := by unfold St.chargePrompt; we_body
theorem openDeliver (a id : String) : WE st (st.openDeliver a id) := by unfold St.openDeliver; we_body
theorem addNotice (id to issue cause : String) (telling : Bool) :
    WE st (st.addNotice id to issue cause telling) := by unfold St.addNotice; we_body
theorem closeCarried (u : Task) (o : String) : WE st (st.closeCarried u o) :=
  endOwed _ _ _ (taskCause_closing o)
theorem mootCarried (u : Task) (b : String) : WE st (st.mootCarried u b) :=
  endOwed _ _ _ (taskCause_mooting b)
theorem mootAgent (a b : String) : WE st (st.mootAgent a b) := by
  unfold St.mootAgent; exact endOwed _ _ _ (taskCause_mooting b)
theorem requeued (seq : Int64) : WE st (st.requeued seq) := by unfold St.requeued; we_body
theorem requeueOrDrop (seq : Int64) : WE st (st.requeueOrDrop seq) := by unfold St.requeueOrDrop; we_body
theorem confirm (seq : Int64) : WE st (st.confirm seq) := by unfold St.confirm; we_body
theorem answerRejected (u : Task) (ev : PromptAnswer) (newer : Bool) : WE st (st.answerRejected u ev newer).1 := by
  unfold St.answerRejected; we_body
theorem answerOutcome (u : Task) (ev : PromptAnswer) (newer : Bool) : WE st (st.answerOutcome u ev newer) := by
  unfold St.answerOutcome; we_body
theorem resultError (u : Task) (ev : PromptResult) (cls : ResultClass) (now : Core.Time) :
    WE st (st.resultError u ev cls now) := by unfold St.resultError; we_body
theorem resultOutcome (u : Task) (ev : PromptResult) (newer : Bool) : WE st (st.resultOutcome u ev newer) := by
  unfold St.resultOutcome; we_body
theorem replayedStart (ev : Turn) : WE st (st.replayedStart ev) := by unfold St.replayedStart; we_body
theorem downNotices (agent : String) (launch : Int64) : WE st (st.downNotices agent launch) := by
  unfold St.downNotices; we_body
  all_goals we_fold
theorem expireOne (d : Due) : WE st (st.expireOne d) := by unfold St.expireOne; we_body
theorem ask (b : String) : WE st (st.ask b).1 := by unfold St.ask; we_body
theorem relaunchRecord (b : String) : WE st (st.relaunchRecord b).1 := by unfold St.relaunchRecord; we_body
theorem send (b : String) : WE st (st.send b).1 := by unfold St.send; we_body
theorem voidPublishing (i : Nat) (n : Notice) : WE st (st.voidPublishing i n).1 := by
  unfold St.voidPublishing; we_body
theorem noticeRoute (i : Nat) (n : Notice) : WE st (st.noticeRoute i n).1 := by unfold St.noticeRoute; we_body
theorem noticeVoid (i : Nat) : WE st (st.noticeVoid i).1 := by unfold St.noticeVoid; we_body
theorem noticeSend (i : Nat) : WE st (st.noticeSend i).1 := by unfold St.noticeSend; we_body
theorem dispatchNotice (i : Nat) : WE st (st.dispatchNotice i).1 := by unfold St.dispatchNotice; we_body
theorem roundSessions (ch : Bool) : WE st (st.roundSessions ch).1 := by
  unfold St.roundSessions; we_body
  all_goals we_fold
theorem roundNotices (ch : Bool) : WE st (st.roundNotices ch).1 := by
  unfold St.roundNotices; we_body
  all_goals we_fold
theorem round : WE st st.round.1 := by unfold St.round; we_body
theorem tellWork : WE st st.tellWork := by
  unfold St.tellWork; we_body
  all_goals we_fold
theorem updateAlarm : WE st st.updateAlarm := by unfold St.updateAlarm; we_body
theorem expire : WE st st.expire := by
  unfold St.expire; we_body
  all_goals we_fold

theorem dispatchN : ∀ (n : Nat) (st : St), WE st (Delivery.dispatchN n st)
  | 0, _ => WE.refl _
  | n + 1, st => by
    unfold Delivery.dispatchN; dsimp only; split
    · exact (round st).trans (dispatchN n _)
    · exact round st

theorem dispatch : WE st st.dispatch := dispatchN _ _

theorem taskReady (ev : TaskReady) : WE st (st.taskReady ev) := by
  unfold St.taskReady; we_body
  all_goals we_fold
theorem taskWithdrawn (w : Withdrawn) : WE st (st.taskWithdrawn w) := by unfold St.taskWithdrawn; we_body
theorem rendered (ev : Rendered) : WE st (st.rendered ev) := by unfold St.rendered; we_body
theorem prepared (ev : Prepared) : WE st (st.prepared ev) := by unfold St.prepared; we_body
theorem promptAnswer (ev : PromptAnswer) : WE st (st.promptAnswer ev) := by unfold St.promptAnswer; we_body
theorem promptResult (ev : PromptResult) : WE st (st.promptResult ev) := by unfold St.promptResult; we_body
theorem lateRefusal (ev : LateRefusal) : WE st (st.lateRefusal ev) := by unfold St.lateRefusal; we_body
theorem turnOutcome (ev : TurnOutcome) : WE st (st.turnOutcome ev) := by unfold St.turnOutcome; we_body
theorem up (ev : Up) : WE st (st.up ev) := by unfold St.up; we_body
theorem down (ev : Down) : WE st (st.down ev) := by
  unfold St.down; we_body
  all_goals we_fold
theorem facts (ev : AgentFacts) : WE st (st.facts ev) := by
  unfold St.facts; we_body
  all_goals we_fold
theorem turnStarted (ev : Turn) : WE st (st.turnStarted ev) := by unfold St.turnStarted; we_body
theorem turnEnded (ev : Turn) : WE st (st.turnEnded ev) := by unfold St.turnEnded; we_body
theorem stepSeen (ev : Turn) : WE st (st.stepSeen ev) := by unfold St.stepSeen; we_body
theorem connected (ev : Connected) : WE st (st.connected ev) := by unfold St.connected; we_body
theorem agentState (ev : AgentState) : WE st (st.agentState ev) := by unfold St.agentState; we_body
theorem restart : WE st st.restart := by unfold St.restart; we_body
theorem activityReported (ev : Background) : WE st (st.activityReported ev) := by
  unfold St.activityReported; we_body
theorem compactAsked (ev : CompactAsked) : WE st (st.compactAsked ev) := by unfold St.compactAsked; we_body
theorem compactEnded (id : Core.EffectID) (ok : Bool) : WE st (st.compactEnded id ok) := by
  unfold St.compactEnded; we_body
theorem noticeWithdrawn (w : Withdrawn) : WE st (st.noticeWithdrawn w) := by
  unfold St.noticeWithdrawn; we_body
  all_goals exact taskCause_mooting _
theorem published (ev : Published) : WE st (st.published ev) := by unfold St.published; we_body
theorem noticeShown (ev : NoticeShown) : WE st (st.noticeShown ev) := by
  unfold St.noticeShown; we_body
  all_goals exact taskCause_closing _
theorem workPoint (ev : WorkPoint) : WE st (st.workPoint ev) := by unfold St.workPoint; we_body

theorem ite {a b : St} {c : Prop} [Decidable c] (ha : c → WE st a) (hb : ¬ c → WE st b) :
    WE st (if c then a else b) := by
  split
  · rename_i h; exact ha h
  · rename_i h; exact hb h

theorem apply (e : Event) : WE st (st.apply e) := by
  unfold St.apply
  repeat' with_reducible refine ite _ (fun _ => ?_) (fun _ => ?_)
  all_goals try dsimp only
  all_goals first
    | exact WE.refl _
    | exact taskReady _ _
    | exact taskWithdrawn _ _
    | exact addNotice _ _ _ _ _ _
    | exact noticeWithdrawn _ _
    | exact compactAsked _ _
    | exact begin _ _
    | exact workPoint _ _
    | exact connected _ _
    | exact turnStarted _ _
    | exact turnEnded _ _
    | exact stepSeen _ _
    | exact activityReported _ _
    | exact promptResult _ _
    | exact lateRefusal _ _
    | exact turnOutcome _ _
    | exact noticeShown _ _
    | exact rendered _ _
    | exact prepared _ _
    | exact promptAnswer _ _
    | exact agentState _ _
    | exact published _ _
    | exact compactEnded _ _ _
    | exact up _ _
    | exact down _ _
    | exact facts _ _
    | exact restart _

end we

/-- `task_cause`: every `wait_ended` of the delivery core's step names the cause `task`. -/
theorem task_cause (l : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event) :
    ∀ x ∈ (Delivery.step l s e).2, TaskCause x := by
  intro x hx
  obtain ⟨new, he, hall⟩ := (we.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St)).trans
    ((we.apply _ e).trans ((we.dispatch _).trans ((we.tellWork _).trans (we.updateAlarm _))))
  refine hall x ?_
  unfold Delivery.step at hx
  dsimp only at hx
  rw [he] at hx
  simpa using hx

end DeliveryCore

theorem foldl_inv {α β : Type} {P : α → Prop} {g : α → β → α} :
    ∀ (L : List β), (∀ a b, b ∈ L → P a → P (g a b)) → ∀ a, P a → P (L.foldl g a)
  | [], _, _, ha => ha
  | b :: bs, h, a, ha =>
    foldl_inv bs (fun a b' hb => h a b' (List.mem_cons_of_mem _ hb)) (g a b) (h a b (List.mem_cons_self ..) ha)

theorem foldl_inv_eq {α β : Type} {P : α → Prop} {g : α → β → α} {L : List β} {a r : α}
    (h : ∀ a b, b ∈ L → P a → P (g a b)) (ha : P a) (hr : L.foldl g a = r) : P r :=
  hr ▸ foldl_inv L h a ha

/-! ## A `task_ready` of an agent the delivery core is ready for opens its deliver obligation

`Delivery.delivery_opens_at_trigger` assumes the agent holds no task at all and is not waiting; the
wake's `task_ready` meets an agent that may wait (the core then ends the wait first) and may hold
other tasks. The core's expiry before the row adds no task and changes no task's agent, id or
news-only mark (`TK`), and keeps what the row reads of the session and the obligations
(`Delivery.TrigKeeps`). -/

section Ready
open Delivery

/-- `st'` holds only tasks whose agent, id and news-only mark a task of `st` has. -/
def TK (st st' : St) : Prop :=
  ∀ u ∈ st'.s.tasks, ∃ v ∈ st.s.tasks, v.agent = u.agent ∧ v.id = u.id ∧ v.newsOnly = u.newsOnly

theorem TK.refl (st : St) : TK st st := fun u hu => ⟨u, hu, rfl, rfl, rfl⟩

theorem TK.trans {a b c : St} (h1 : TK a b) (h2 : TK b c) : TK a c := fun u hu => by
  obtain ⟨v, hv, h1a, h1i, h1n⟩ := h2 u hu
  obtain ⟨w, hw, h2a, h2i, h2n⟩ := h1 v hv
  exact ⟨w, hw, h2a.trans h1a, h2i.trans h1i, h2n.trans h1n⟩

namespace tk
theorem onSession (st : St) (a : String) (f : Session → Session) : TK st (st.onSession a f) :=
  fun u hu => ⟨u, hu, rfl, rfl, rfl⟩
theorem emit (st : St) (x : Effect) : TK st (st.emit x) := fun u hu => ⟨u, hu, rfl, rfl, rfl⟩
theorem removeTask (st : St) (seq : Int64) : TK st (st.removeTask seq) := fun u hu =>
  ⟨u, mem_removeFirst _ st.s.tasks hu, rfl, rfl, rfl⟩
theorem onTask (st : St) (seq : Int64) (f : Task → Task)
    (hf : ∀ v, (f v).agent = v.agent ∧ (f v).id = v.id ∧ (f v).newsOnly = v.newsOnly) :
    TK st (st.onTask seq f) := by
  intro u hu
  rcases mem_modifyFirst_cases _ f st.s.tasks hu with h | ⟨v, hv, rfl⟩
  · exact ⟨u, h, rfl, rfl, rfl⟩
  · exact ⟨v, hv, (hf v).1.symm, (hf v).2.1.symm, (hf v).2.2.symm⟩
theorem dropWithdrawn (st : St) (seq : Int64) : TK st (st.dropWithdrawn seq).1 := by
  unfold St.dropWithdrawn
  split
  · split
    · exact removeTask st seq
    · exact TK.refl st
  · exact TK.refl st
end tk

/-- The functions `tk_peel` peels, each by its lemma `tk.<function>`. -/
def tkPeelable : List Lean.Name :=
  [``St.onSession, ``St.onTask, ``St.removeTask, ``St.emit, ``St.dropWithdrawn, ``St.chargePrompt]

open Lean Elab Tactic Meta in
/-- Peels the outermost call of the chain on the right of a `TK` goal, as `Delivery.trig_peel` peels
a `TrigKeeps` goal. -/
elab "tk_peel" : tactic => withMainContext do
  let g ← getMainGoal
  let ty := (← instantiateMVars (← g.getType)).consumeMData
  unless ty.isAppOf ``TK do throwError "tk_peel: not a TK goal"
  let args := ty.getAppArgs
  let st := args[0]!
  let t := args[1]!.consumeMData.headBeta
  if t == st then
    evalTactic (← `(tactic| exact TK.refl _))
    return
  if t.isAppOfArity ``Prod.fst 3 && t.appArg!.consumeMData.isAppOfArity ``Prod.mk 4 then
    evalTactic (← `(tactic| dsimp only))
    return
  let call := if t.isAppOfArity ``Prod.fst 3 then t.appArg!.consumeMData.headBeta else t
  let some h := call.getAppFn.constName? | throwError "tk_peel: no call"
  unless tkPeelable.contains h do throwError "tk_peel: {h} is not peeled"
  let some x := call.getAppArgs[0]? | throwError "tk_peel: no argument"
  let xs ← Term.exprToSyntax x
  let lem := mkIdent (Name.mkStr `Daemon.Wake.tk h.getString!)
  evalTactic (← `(tactic| refine TK.trans (b := $xs) ?_ ?_))
  evalTactic (← `(tactic| rotate_left))
  evalTactic (← `(tactic| apply $lem:ident <;> try (intro _; exact ⟨rfl, rfl, rfl⟩)))

/-- A body: peel where it is a call; else inline the `let`s, or split the outermost `if` or `match`. -/
macro "tk_body" : tactic => `(tactic| repeat' (first | tk_peel | dsimp only | split))

namespace tk
theorem chargePrompt (st : St) (a : String) : TK st (st.chargePrompt a) := by
  unfold St.chargePrompt; tk_body
theorem expireOne (st : St) (d : Due) : TK st (st.expireOne d) := by
  unfold St.expireOne; tk_body
theorem expire (st : St) : TK st st.expire := by
  unfold St.expire
  dsimp only
  suffices h : ∀ (L : List Due) (st' : St), TK st st' → TK st (L.foldl St.expireOne st') from h _ _ (TK.refl st)
  intro L
  induction L with
  | nil => intro st' h; exact h
  | cons d ds ih => intro st' h; exact ih _ (h.trans (expireOne _ _))
end tk

theorem not_pos_neg (x : Int64) (h1 : x > 0) (h2 : x < 0) : False :=
  Int64.lt_irrefl (Int64.lt_trans h1 h2)

/-- The row of a `task_ready` of entry 0, neither news-only nor a resend, for an agent the core
knows and holds unblocked, with no task of that id, no obligation of its subject and no news-only
task carrying a record, emits the Open of the task's deliver obligation. -/
theorem taskReady_opens_ready (st : St) (ev : TaskReady)
    (hsome : (st.session ev.agent).isSome = true) (hknown : (st.sess ev.agent).known = true)
    (hblocked : (st.sess ev.agent).facts.blocked = "")
    (hnt : ∀ u ∈ st.s.tasks, u.agent = ev.agent → u.id ≠ ev.task)
    (howe : ∀ o ∈ st.s.owed, o.kind = KindDeliver → o.subject ≠ deliverSubject ev.agent ev.task)
    (hnews : ∀ u ∈ st.s.tasks, u.agent = ev.agent → u.newsOnly = true → ∀ o ∈ st.s.owed, carriedBy u o = false)
    (hent : ev.entry = 0) (hno : ev.newsOnly = false) (hre : ev.resend = false) :
    ∃ x ∈ (st.taskReady ev).effects, x.kind = EffectOpen ∧ x.«open».kind = KindDeliver ∧
      x.«open».subject = deliverSubject ev.agent ev.task := by
  have hnone : st.taskOfID ev.agent ev.task = none := by
    unfold St.taskOfID
    rw [List.find?_eq_none]
    intro u hu h
    simp only [Bool.and_eq_true, beq_iff_eq] at h
    exact hnt u hu h.1 h.2
  have hens : st.ensureSession ev.agent = st := by
    unfold St.ensureSession; simp [hsome]
  have hg : (ev.entry > 0) = False := by
    rw [hent]; exact propext ⟨fun h => Int64.lt_irrefl h, False.elim⟩
  unfold St.taskReady
  simp only [hnone, Option.isSome_none, Bool.false_eq_true, ↓reduceIte, hens, hg, hno, hre, decide_false,
    Bool.false_and, Bool.or_self]
  generalize hst2 : (if (st.sess ev.agent).facts.waiting = true then
      st.emit (waitEndedEffect ⟨ev.agent, "task", ev.task⟩) else st) = st2
  have h2 : st2.s.tasks = st.s.tasks ∧ st2.s.owed = st.s.owed ∧ st2.s.sessions = st.s.sessions := by
    rw [← hst2]; split <;> exact ⟨rfl, rfl, rfl⟩
  generalize hF : List.foldl _ (st2, false) _ = F
  refine (fun key => ?_) (foldl_inv_eq
    (P := fun acc : St × Bool => acc.2 = false ∧ acc.1.s.owed = st.s.owed ∧ acc.1.s.sessions = st.s.sessions)
    (a := (st2, false)) (fun acc u hu hP => ?_) ⟨rfl, h2.2.1, h2.2.2⟩ hF)
  · obtain ⟨hc, ho3, hs3⟩ := key
    simp only [hc, Bool.false_eq_true, ↓reduceIte]
    rw [openDeliver_effects]
    · exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl, rfl⟩
    · simpa [St.sess, St.session, St.addTask, St.setTasks, St.setState, hs3] using hknown
    · simpa [St.sess, St.session, St.addTask, St.setTasks, St.setState, hs3] using hblocked
    · simp only [St.owedOf, Option.isSome_eq_false_iff, Option.isNone_iff_eq_none, List.find?_eq_none,
        Bool.and_eq_true, beq_iff_eq, not_and]
      intro o ho hk
      exact howe o (by simpa [St.addTask, St.setTasks, St.setState, ho3] using ho) hk
  · obtain ⟨st', c'⟩ := acc
    dsimp only at hP ⊢
    obtain ⟨hc', ho', hs'⟩ := hP
    simp only [List.mem_filter, Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true, decide_eq_true_eq] at hu
    obtain ⟨hu, ⟨hua, -⟩, hun⟩ := hu
    have hun' : u.newsOnly = true := by
      rcases hun with h | ⟨⟨⟨-, -⟩, h1⟩, h2⟩
      · exact h
      · exact (not_pos_neg _ h1 (hent ▸ h2)).elim
    have hu0 : u ∈ st.s.tasks := h2.1 ▸ hu
    have hcar : ∀ o ∈ st.s.owed, carriedBy u o = false := hnews u hu0 hua hun'
    generalize hst'' : (if (u.effect != 0) = true then (st'.cancel u.effect).1 else st') = st''
    have hO : st''.s.owed = st.s.owed := by
      rw [← hst'']; split
      · rw [St.cancel_owed]; exact ho'
      · exact ho'
    have hS : st''.s.sessions = st.s.sessions := by
      rw [← hst'']; split
      · unfold St.cancel; split
        · exact hs'
        · split <;> exact hs'
      · exact hs'
    refine ⟨?_, ?_, hS⟩
    · have : st''.s.owed.any (carriedBy u) = false := by
        rw [hO, List.any_eq_false]; intro o ho; simp [hcar o ho]
      simp [hc', this]
    · show (st''.s.owed.map _) = _
      rw [hO]
      exact (List.map_congr_left (g := fun a => a) fun o ho => by simp [hcar o ho]).trans (List.map_id' _)

/-- What the delivery core needs to open a deliver obligation of a new task `id` of `a` itself:
it knows `a` and holds it unblocked, and holds no task `id` of `a`, no obligation of its subject,
and no news-only task of `a` whose record the new task would carry instead. A queued one is
superseded at once, and so is one the core's expiry puts back in the queue in the same step, so the
condition names a news-only task in any phase. -/
def ReadyForTask (d : Delivery.State) (a id : String) : Prop :=
  (d.sessOf a).known = true ∧ (d.sessOf a).facts.blocked = "" ∧
  (∀ u ∈ d.tasks, u.agent = a → u.id ≠ id) ∧
  (∀ o ∈ d.owed, o.kind = KindDeliver → o.subject ≠ deliverSubject a id) ∧
  (∀ u ∈ d.tasks, u.agent = a → u.newsOnly = true → ∀ o ∈ d.owed, carriedBy u o = false)

/-- `ready_opens`: the delivery core's step on a `task_ready` of entry 0, neither news-only nor a
resend, of an agent it is ready for, emits the Open of the task's deliver obligation. -/
theorem ready_opens (l : Delivery.Limits) (d : Delivery.State) (te : Delivery.Event)
    (hk : te.kind = EventTaskReady) (hent : te.taskReady.entry = 0) (hno : te.taskReady.newsOnly = false)
    (hre : te.taskReady.resend = false) (hr : ReadyForTask d te.taskReady.agent te.taskReady.task) :
    ∃ x ∈ (Delivery.step l d te).2, x.kind = EffectOpen ∧ x.«open».kind = KindDeliver ∧
      x.«open».subject = te.taskReady.agent ++ "/" ++ te.taskReady.task := by
  obtain ⟨hknown, hblocked, hnt, howe, hnews⟩ := hr
  obtain ⟨new, hstep, -⟩ := step_after_row l d te
  have hkeep := TrigKeeps.expire (⟨l, { d with now := max d.now te.at }, []⟩ : St)
  have htk := tk.expire (⟨l, { d with now := max d.now te.at }, []⟩ : St)
  generalize St.expire (⟨l, { d with now := max d.now te.at }, []⟩ : St) = st1 at hstep hkeep htk
  obtain ⟨-, ho, -, -, hs, -⟩ := hkeep
  have hsess := sessOf_eq_of_keys (st := st1) (hs te.taskReady.agent) hknown
  have hk1 : (st1.sess te.taskReady.agent).known = true := hsess.1.trans hknown
  have hb1 : (st1.sess te.taskReady.agent).facts.blocked = "" := by rw [hsess.2.1]; exact hblocked
  have hnt1 : ∀ u ∈ st1.s.tasks, u.agent = te.taskReady.agent → u.id ≠ te.taskReady.task := by
    intro u hu ha
    obtain ⟨v, hv, hva, hvi, -⟩ := htk u hu
    rw [← hvi]; exact hnt v hv (hva.trans ha)
  have hnews1 : ∀ u ∈ st1.s.tasks, u.agent = te.taskReady.agent → u.newsOnly = true →
      ∀ o ∈ st1.s.owed, carriedBy u o = false := by
    intro u hu ha hn o hoo
    obtain ⟨v, hv, hva, hvi, hvn⟩ := htk u hu
    have := hnews v hv (hva.trans ha) (hvn.trans hn) o (by rw [ho] at hoo; exact hoo)
    simpa [carriedBy, hva, hvi] using this
  obtain ⟨x, hx, hxk⟩ := taskReady_opens_ready st1 te.taskReady hsess.2.2.2 hk1 hb1 hnt1
    (by rw [ho]; exact howe) hnews1 hent hno hre
  refine ⟨x, ?_, hxk⟩
  rw [hstep, apply_taskReady _ _ hk]
  exact List.mem_append_left _ hx

end Ready

/-! ## The delivery core's place passes on only waits ended with cause `task` -/

section Place

/-- Every effect of the delivery core that passed out of the place ends a wait only with cause `task`. -/
def RouteOK (r : Routing) : Prop := ∀ x ∈ r.out, x.core = "delivery" → TaskCause x.delivery

theorem RouteOK.table {r : Routing} (h : RouteOK r) (l : DeliveryLimits) (e : TableEvent) :
    RouteOK (r.table l e) := by
  unfold Routing.table
  generalize stepTable l.table r.s.table e = p
  obtain ⟨tb, o⟩ := p
  intro x hx hc
  simp only [List.mem_append, List.mem_map] at hx
  rcases hx with hx | ⟨g, -, rfl⟩
  · exact h x hx hc
  · simp [passTable] at hc

theorem RouteOK.pass {r : Routing} (h : RouteOK r) (g : TableEffect) : RouteOK (r.pass g) := by
  intro x hx hc
  simp only [Routing.pass, List.mem_append, List.mem_singleton] at hx
  rcases hx with hx | rfl
  · exact h x hx hc
  · simp [passTable] at hc

theorem RouteOK.route {r : Routing} (h : RouteOK r) (l : DeliveryLimits) (at_ : Core.Time)
    (f : Delivery.Effect) (hf : TaskCause f) : RouteOK (r.route l at_ f) := by
  unfold Routing.route
  split
  · exact RouteOK.table h l _
  · split
    · exact RouteOK.table h l _
    · split
      · exact RouteOK.table h l _
      · split
        · split
          · dsimp only
            refine RouteOK.table ?_ l _
            exact h
          · exact h
        · intro x hx hc
          simp only [List.mem_append, List.mem_singleton] at hx
          rcases hx with hx | rfl
          · exact h x hx hc
          · exact hf

theorem RouteOK.deliver {r : Routing} (h : RouteOK r) (l : DeliveryLimits) (e : Delivery.Event) :
    RouteOK (r.deliver l e).1 := by
  unfold Routing.deliver
  have hT := task_cause l.delivery r.s.delivery e
  generalize Delivery.step l.delivery r.s.delivery e = p at hT ⊢
  obtain ⟨d, out⟩ := p
  exact foldl_inv (P := RouteOK) out (fun r' f hf h' => RouteOK.route h' l _ f (hT f hf)) _ h

theorem RouteOK.tell {r : Routing} (h : RouteOK r) (l : DeliveryLimits) (at_ : Core.Time) (ref : ID)
    (who to : String) : RouteOK (r.tell l at_ ref who to) := by
  unfold Routing.tell
  dsimp only
  split
  · exact RouteOK.deliver h l _
  · refine RouteOK.deliver ?_ l _
    exact h

theorem RouteOK.atPoint {r : Routing} (h : RouteOK r) (l : DeliveryLimits) (at_ : Core.Time)
    (g : TableEffect) : RouteOK (r.atPoint l at_ g) := by
  unfold Routing.atPoint
  split
  · have h1 : RouteOK (if isDeliveryKind g.ref.kind = true then (r.deliver l (deliveryWorkPoint at_ g.ref)).1
        else r.pass g) := by
      split
      · exact RouteOK.deliver h l _
      · exact RouteOK.pass h g
    generalize (if isDeliveryKind g.ref.kind = true then (r.deliver l (deliveryWorkPoint at_ g.ref)).1
        else r.pass g) = r1 at h1
    dsimp only
    generalize stepTable l.table r1.s.table (ownerCheckEvent at_ g.ref) = p
    obtain ⟨tb, checks⟩ := p
    dsimp only
    refine foldl_inv (P := RouteOK) checks (fun r' c _ h' => ?_) _ h1
    unfold Routing.checked
    split
    · exact RouteOK.tell h' l _ _ _ _
    · exact RouteOK.pass h' c
  · split
    · exact RouteOK.tell h l _ _ _ _
    · split
      · exact RouteOK.tell h l _ _ _ _
      · exact RouteOK.pass h g

/-- `place_task_cause`: every effect of the delivery core the place's step passes out ends a wait
only with cause `task`. -/
theorem place_task_cause (l : DeliveryLimits) (s : DeliveryState) (e : DeliveryEvent) :
    ∀ x ∈ (stepDelivery l s e).2, x.core = "delivery" → TaskCause x.delivery := by
  unfold stepDelivery
  split
  · have hr0 := RouteOK.deliver (r := ⟨s, []⟩) (fun x hx => absurd hx List.not_mem_nil) l e.delivery
    generalize Routing.deliver l ⟨s, []⟩ e.delivery = p at hr0 ⊢
    obtain ⟨r, a⟩ := p
    dsimp only at hr0 ⊢
    split
    · exact RouteOK.table hr0 l _
    · exact hr0
  · split
    · split
      · generalize stepTable l.table s.table e.point = p
        obtain ⟨tb, out⟩ := p
        exact foldl_inv (P := RouteOK) out (fun r' g _ h' => RouteOK.atPoint h' l _ g) _
          (fun x hx => absurd hx List.not_mem_nil)
      · intro x hx; exact absurd hx List.not_mem_nil
    · intro x hx; exact absurd hx List.not_mem_nil

end Place

/-- info: 'Daemon.Wake.wake_first' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wake_first
/-- info: 'Daemon.Wake.task_cause' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms task_cause
/-- info: 'Daemon.Wake.place_task_cause' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms place_task_cause
/-- info: 'Daemon.Wake.ready_opens' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ready_opens

end Daemon.Wake
