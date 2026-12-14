import Cores.Daemon.DeliveryC5
import Cores.Sessions.Proofs.WaitFrame
import Cores.Delivery.C5Triggers
import Cores.Daemon.TableProofs
import Cores.Daemon.SessionsTrace

/-!
# What a declared wait's wake needs of the cores, whatever routes their requests

R7 lets a declared wait end when its time comes by opening a task row; R8 has the composed step
apply each request of one core to the other in the same commit. A route theorem that the wake passes
into the delivery core's deliver obligation rests on these facts of the cores, proved here for every
limits, state and event, so they hold however the composed step routes the requests:

- `wake_first`: among the sessions core's wakes and Closes as `woken`, each Close comes right after
  the `wake` of the wait whose episode it closes (`wakeTask`), so each has its own wake, in order;
- `wake_run`: each wake names, by agent, wait and run, a wait of the state the step started from;
- `task_cause` and `place_task_cause`: the delivery core, and its place in the composed step, end a
  wait only with cause `task`, so no request of the delivery core closes a wait as `woken`;
- `ready_records`: a `task_ready` of entry 0, neither news-only nor a resend, for an agent the
  delivery core is ready for (`ReadyForTask`), leaves the core owing a deliver obligation the task
  carries: one it opened in the step, or one it owed before, carried over from a news-only task;
- `place_records`: the place's step on it leaves the place's table holding that obligation's entry,
  where the table held the entries of the obligations the core owed and opened none of the task's
  subject at or above the core's next episode.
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

/-- Every element `p` takes comes right after an element that serves it by `q`. -/
def Adjacent (p : α → Prop) (q : α → α → Prop) (l : List α) : Prop :=
  ∀ l1 x l2, l = l1 ++ x :: l2 → p x → ∃ l0 y, l1 = l0 ++ [y] ∧ q y x

theorem Adjacent.nil : Adjacent p q [] := fun l1 x l2 h => by
  cases l1 <;> simp at h

theorem Adjacent.snoc {l : List α} {x : α} (h : Adjacent p q l) (hx : p x → ∃ l0 y, l = l0 ++ [y] ∧ q y x) :
    Adjacent p q (l ++ [x]) := by
  intro l1 z l2 he hp
  rcases List.append_eq_append_iff.1 he with ⟨a', h1, h2⟩ | ⟨c', h1, h2⟩
  · rcases a' with _ | ⟨b, a'⟩
    · simp only [List.nil_append, List.cons.injEq] at h2
      obtain ⟨rfl, -⟩ := h2
      simp only [List.append_nil] at h1
      subst h1
      exact hx hp
    · simp at h2
  · rcases c' with _ | ⟨b, c'⟩
    · simp only [List.nil_append, List.cons.injEq] at h2
      obtain ⟨rfl, -⟩ := h2
      simp only [List.append_nil] at h1
      subst h1
      exact hx hp
    · simp only [List.cons_append, List.cons.injEq] at h2
      obtain ⟨rfl, -⟩ := h2
      exact h l1 z c' h1 hp

theorem Adjacent.before {l : List α} (h : Adjacent p q l) : Before p q l := by
  intro l1 x l2 he hp
  obtain ⟨l0, y, rfl, hq⟩ := h l1 x l2 he hp
  exact ⟨y, List.mem_append_right _ (List.mem_singleton_self _), hq⟩

end

/-! ## The sessions core: a Close as `woken` comes after its wait's `wake` -/

section Sessions
open Sessions

/-- A Close of a wait as `woken`. -/
def WokenClose (x : Sessions.Effect) : Prop :=
  x.kind = EffectClose ∧ x.close.kind = KindWait ∧ x.close.outcome = "woken"

/-- `y` is the `wake` of the episode `x` closes: its task is `wakeTask` of the wait and that episode
(`wait:`, the subject, `:` and the episode), and its agent and wait form the subject. -/
def WakeOf (y x : Sessions.Effect) : Prop :=
  y.kind = EffectWake ∧ y.wake.task = "wait:" ++ x.close.subject ++ ":" ++ toString x.close.episode ∧
    x.close.subject = y.wake.agent ++ "/" ++ y.wake.wait

/-- The sessions core's wakes and Closes as `woken`, in which each Close comes right after the
`wake` of the episode it closes: one wake for each such Close, in order. -/
abbrev WakeFirst (fx : List Sessions.Effect) : Prop := Adjacent WokenClose WakeOf fx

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

/-- An outside `wait_ended` ends a wait only with cause task or news; any other cause is refused. -/
theorem Ctx.wk_waitEnded (c : Ctx) (ev : WaitEnded) : wk (c.waitEnded ev) = wk c := by
  unfold Ctx.waitEnded
  dsimp only
  split
  · exact wk_emit_ _ _ (by simp [wakeOrWoken, EffectRefused, EffectWake, EffectClose])
  · rename_i hal
    split
    · rfl
    · split
      · rfl
      · split
        · simp
        · apply Ctx.wk_endWait
          intro hw
          simp [hw, WaitEndedTask, WaitEndedNews, WaitEndedFresh, WaitEndedRunEnd] at hal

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
theorem Ctx.wk_endWaitsAtClose (c : Ctx) p : wk (c.endWaitsAtClose p) = wk c := by
  unfold Ctx.endWaitsAtClose
  dsimp only
  rw [wk_setS, wk_foldl _ (fun c w => Ctx.wk_moot c w _)]
theorem Ctx.wk_issueFacts (c : Ctx) ev : wk (c.issueFacts ev) = wk c := by
  unfold Ctx.issueFacts
  dsimp only
  repeat' split
  all_goals simp only [Ctx.wk_mootWaits, Ctx.wk_reopenWaits, Ctx.wk_endWaitsAtClose, Ctx.wk_issueFactsSet]
theorem Ctx.wk_podSeen (c : Ctx) ev : wk (c.podSeen ev) = wk c := by unfold Ctx.podSeen; frame
theorem Ctx.wk_desired (c : Ctx) ev : wk (c.desired ev) = wk c := by unfold Ctx.desired; frame

theorem not_wokenClose_of_kind {x : Sessions.Effect} (h : x.kind ≠ EffectClose) : ¬ WokenClose x :=
  fun hx => h hx.1

/-- A wake keeps the order: its `wake` comes right before its Close as `woken`, and names the
episode the Close ends. -/
theorem WakeFirst.wakeC {c : Ctx} (h : WakeFirst (wk c)) (w : Wait) : WakeFirst (wk (c.wakeC w)) := by
  have hW : ∀ (c1 : Ctx) (n : Int64), wk c1 = wk c → (w.episode ≠ 0 → n = w.episode) →
      WakeFirst (wk ((c1.emit_ { kind := EffectWake, wake := {
        task := wakeTask w n, agent := w.agent, run := w.run, wait := w.id } }).endWait w waitWoken)) := by
    intro c1 n hc1 hn
    have h1 := (hc1 ▸ h).snoc (x := { ({ kind := EffectWake, wake := {
        task := wakeTask w n, agent := w.agent, run := w.run, wait := w.id } } : Sessions.Effect) with
        id := c1.s.lastEffect + 1 })
      (fun hp => absurd hp (not_wokenClose_of_kind (show (EffectWake : String) ≠ EffectClose by decide)))
    unfold Ctx.endWait
    dsimp only
    split
    · rename_i hep
      have hn' := hn (by simpa using hep)
      subst hn'
      rw [wk_emit_snoc, Ctx.wk_removeWait, wk_emit_snoc]
      simp only [wakeOrWoken, waitWoken, beq_self_eq_true, Bool.true_or, Bool.or_true, Bool.and_self,
        ↓reduceIte]
      refine h1.snoc fun _ => ⟨_, _, rfl, rfl, rfl, rfl⟩
    · rw [Ctx.wk_removeWait, wk_emit_snoc]
      simp only [wakeOrWoken, beq_self_eq_true, Bool.true_or, ↓reduceIte]
      exact h1
  unfold Ctx.wakeC Ctx.wake
  split
  · cases hep : (w.episode == 0)
    · simp only [Bool.false_eq_true, ↓reduceIte]
      exact hW c w.episode rfl fun _ => rfl
    · simp only [↓reduceIte]
      exact hW _ _ rfl fun h0 => absurd (by simpa using hep) h0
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

/-- Every event's handler keeps the order. -/
theorem WakeFirst.apply {c : Ctx} {e : Event} (h : WakeFirst (wk c)) : WakeFirst (wk (c.apply e)) := by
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
  refine hd (fun _ => hw (Ctx.wk_waitEnded ..)) fun _ => ?_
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

/-- `wake_first`: among the wakes and Closes as `woken` of the sessions core's step, each Close comes
right after the `wake` of the episode it closes, so each has its own wake, in order. -/
theorem wake_first (l : Sessions.Limits) (s : Sessions.State) (e : Sessions.Event) :
    WakeFirst ((Sessions.step l s e).2.filter wakeOrWoken) := by
  unfold Sessions.step
  dsimp only
  show WakeFirst (wk _)
  rw [Ctx.wk_updateAlarm, Ctx.wk_tellFacts]
  refine WakeFirst.settle _ (WakeFirst.apply ?_)
  rw [Ctx.wk_expire]
  exact Adjacent.nil

/-! ### Each wake names a wait the step started with, by agent, id and run -/

/-- `w` is, by id, agent and run, a wait of `s`. -/
def Stored (s : State) (w : Wait) : Prop := ∃ w0 ∈ s.waits, w0.id = w.id ∧ w0.agent = w.agent ∧ w0.run = w.run

/-- Each wake among `fx` names, by agent, wait and run, a wait of `s`. -/
def WakesStored (s : State) (fx : List Sessions.Effect) : Prop :=
  ∀ y ∈ fx, y.kind = EffectWake → ∃ w0 ∈ s.waits, w0.agent = y.wake.agent ∧ w0.id = y.wake.wait ∧ w0.run = y.wake.run

/-- The waits of a step under way. -/
def ws (c : Ctx) : List Wait := c.s.waits

theorem ws_of_wq {c c' : Ctx} (h : wq c' = wq c) : ws c' = ws c := congrArg (·.1) h
theorem ws_emit_ (c : Ctx) (e : Sessions.Effect) : ws (c.emit_ e) = ws c := rfl
theorem ws_setS (c : Ctx) (s : State) (h : s.waits = c.s.waits) : ws (c.setS s) = ws c := h
theorem ws_modAgent (c : Ctx) k f : ws (c.modAgent k f) = ws c := rfl
theorem ws_modIssue (c : Ctx) k f : ws (c.modIssue k f) = ws c := rfl
theorem ws_modOp (c : Ctx) k f : ws (c.modOp k f) = ws c := rfl
theorem ws_ite (p : Prop) [Decidable p] (a b : Ctx) : ws (if p then a else b) = if p then ws a else ws b := by
  split <;> rfl

theorem ws_foldl {β : Type} (g : Ctx → β → Ctx) (h : ∀ c b, ws (g c b) = ws c) :
    ∀ (xs : List β) (c : Ctx), ws (xs.foldl g c) = ws c
  | [], _ => rfl
  | x :: xs, c => by rw [List.foldl_cons, ws_foldl g h xs, h]

theorem ws_foldl2 {β : Type} (g : Ctx × Bool → β → Ctx × Bool) (h : ∀ cb b, ws (g cb b).1 = ws cb.1) :
    ∀ (xs : List β) (cb : Ctx × Bool), ws (xs.foldl g cb).1 = ws cb.1
  | [], _ => rfl
  | x :: xs, cb => by rw [List.foldl_cons, ws_foldl2 g h xs, h]

theorem Ctx.ws_stop (c : Ctx) k w : ws (c.stop k w) = ws c := ws_of_wq (Ctx.wq_stop ..)
theorem Ctx.ws_settleDown (c : Ctx) k : ws (c.settleDown k) = ws c := ws_of_wq (Ctx.wq_settleDown ..)
theorem Ctx.ws_chargeLaunch (c : Ctx) k w : ws (c.chargeLaunch k w) = ws c := ws_of_wq (Ctx.wq_chargeLaunch ..)
theorem Ctx.ws_failAgent (c : Ctx) k w t : ws (c.failAgent k w t) = ws c := ws_of_wq (Ctx.wq_failAgent ..)
theorem Ctx.ws_removeHold (c : Ctx) k n : ws (c.removeHold k n) = ws c := ws_of_wq (Ctx.wq_removeHold ..)
theorem Ctx.ws_tellFailed (c : Ctx) k w : ws (c.tellFailed k w) = ws c := ws_of_wq (Ctx.wq_tellFailed ..)
theorem Ctx.ws_modHold (c : Ctx) k n f : ws (c.modHold k n f) = ws c := ws_of_wq (Ctx.wq_modHold ..)
theorem Ctx.ws_takePendingC (c : Ctx) id : ws (c.takePendingC id) = ws c := ws_of_wq (Ctx.wq_takePendingC ..)
theorem Ctx.ws_cancelC (c : Ctx) id : ws (c.cancelC id) = ws c := ws_of_wq (Ctx.wq_cancelC ..)
theorem Ctx.ws_markOwed (c : Ctx) k : ws (c.markOwed k) = ws c := ws_of_wq (Ctx.wq_markOwed ..)
theorem Ctx.ws_agentRule (c : Ctx) k : ws (c.agentRule k) = ws c := ws_of_wq (Ctx.wq_agentRule ..)
theorem Ctx.ws_registrationDue (c : Ctx) k : ws (c.registrationDue k) = ws c :=
  ws_of_wq (Ctx.wq_registrationDue ..)
theorem Ctx.ws_restopDue (c : Ctx) k : ws (c.restopDue k) = ws c := ws_of_wq (Ctx.wq_restopDue ..)
theorem Ctx.ws_holdDue (c : Ctx) k : ws (c.holdDue k) = ws c := ws_of_wq (Ctx.wq_holdDue ..)
theorem Ctx.ws_emitPhase (c : Ctx) k : ws (c.emitPhase k) = ws c := ws_of_wq (Ctx.wq_emitPhase ..)
theorem Ctx.ws_endParkEarly (c : Ctx) k : ws (c.endParkEarly k) = ws c := ws_of_wq (Ctx.wq_endParkEarly ..)
theorem Ctx.ws_failedTry (c : Ctx) k : ws (c.failedTry k) = ws c := ws_of_wq (Ctx.wq_failedTry ..)
theorem Ctx.ws_setPod (c : Ctx) k p u v : ws (c.setPod k p u v) = ws c := ws_of_wq (Ctx.wq_setPod ..)
theorem Ctx.ws_tellSave (c : Ctx) k w : ws (c.tellSave k w) = ws c := ws_of_wq (Ctx.wq_tellSave ..)
theorem Ctx.ws_tellUnsaved (c : Ctx) k w : ws (c.tellUnsaved k w) = ws c := ws_of_wq (Ctx.wq_tellUnsaved ..)
theorem Ctx.ws_movedTo (c : Ctx) k t : ws (c.movedTo k t) = ws c := ws_of_wq (Ctx.wq_movedTo ..)
theorem Ctx.ws_recapture (c : Ctx) k t : ws (c.recapture k t) = ws c := ws_of_wq (Ctx.wq_recapture ..)
theorem Ctx.ws_replaceGateC (c : Ctx) : ws c.replaceGateC = ws c := ws_of_wq (Ctx.wq_replaceGateC ..)
theorem Ctx.ws_moot (c : Ctx) w b : ws (c.moot w b) = ws c := by unfold Ctx.moot; split <;> rfl
theorem Ctx.ws_openWaitC (c : Ctx) w : ws (c.openWaitC w) = ws c := rfl
theorem Ctx.ws_removeWait (c : Ctx) w : ws (c.removeWait w) = (ws c).filter fun x => !(x.agent == w.agent && x.id == w.id) := rfl

attribute [local simp] ws_emit_ ws_setS ws_modAgent ws_modIssue ws_modOp ws_ite Ctx.ws_stop Ctx.ws_settleDown
  Ctx.ws_chargeLaunch Ctx.ws_failAgent Ctx.ws_removeHold Ctx.ws_tellFailed Ctx.ws_modHold Ctx.ws_takePendingC
  Ctx.ws_cancelC Ctx.ws_markOwed Ctx.ws_agentRule Ctx.ws_registrationDue Ctx.ws_restopDue Ctx.ws_holdDue
  Ctx.ws_emitPhase Ctx.ws_endParkEarly Ctx.ws_failedTry Ctx.ws_setPod Ctx.ws_tellSave Ctx.ws_tellUnsaved
  Ctx.ws_movedTo Ctx.ws_recapture Ctx.ws_replaceGateC Ctx.ws_moot Ctx.ws_openWaitC

theorem Ctx.ws_grant (c : Ctx) k : ws (c.grant k) = ws c := by unfold Ctx.grant; frame
attribute [local simp] Ctx.ws_grant
theorem Ctx.ws_line (c : Ctx) : ws c.line = ws c := by
  unfold Ctx.line
  rw [ws_foldl2]
  rintro ⟨c, hb⟩ k
  frame
theorem Ctx.ws_desired (c : Ctx) ev : ws (c.desired ev) = ws c := by unfold Ctx.desired; frame
theorem Ctx.ws_issueOrNew (c : Ctx) k : ws (c.issueOrNew k) = ws c := by unfold Ctx.issueOrNew; frame
attribute [local simp] Ctx.ws_issueOrNew
theorem Ctx.ws_podSeen (c : Ctx) ev : ws (c.podSeen ev) = ws c := by unfold Ctx.podSeen; frame
theorem Ctx.ws_issueFactsSet (c : Ctx) ev : ws (c.issueFactsSet ev) = ws c := by
  unfold Ctx.issueFactsSet; frame

theorem Stored.of_keys {s : State} {w w' : Wait} (h : Stored s w) (h1 : w'.id = w.id) (h2 : w'.agent = w.agent)
    (h3 : w'.run = w.run) : Stored s w' := by
  obtain ⟨w0, hw0, e1, e2, e3⟩ := h
  exact ⟨w0, hw0, e1.trans h1.symm, e2.trans h2.symm, e3.trans h3.symm⟩

/-- Every wait under way is one of `s`. -/
def AllS (s : State) (c : Ctx) : Prop := ∀ w ∈ c.s.waits, Stored s w

/-- Every due wait under way is one of `s`. -/
def DueS (s : State) (c : Ctx) : Prop := ∀ w ∈ c.s.waits, w.due = true → Stored s w

/-- Every wake emitted so far names a wait of `s`. -/
def WR (s : State) (c : Ctx) : Prop := WakesStored s (wk c)

theorem AllS.of_ws {s : State} {c c' : Ctx} (h : AllS s c) (he : ws c' = ws c) : AllS s c' := fun w hw =>
  h w (by have : c'.s.waits = c.s.waits := he; rwa [this] at hw)
theorem DueS.of_ws {s : State} {c c' : Ctx} (h : DueS s c) (he : ws c' = ws c) : DueS s c' := fun w hw =>
  h w (by have : c'.s.waits = c.s.waits := he; rwa [this] at hw)
theorem WR.of_wk {s : State} {c c' : Ctx} (h : WR s c) (he : wk c' = wk c) : WR s c' := by
  unfold WR; rw [he]; exact h
theorem AllS.dueS {s : State} {c : Ctx} (h : AllS s c) : DueS s c := fun w hw _ => h w hw

theorem AllS.removeWait {s : State} {c : Ctx} (h : AllS s c) (w : Wait) : AllS s (c.removeWait w) :=
  fun x hx => h x (List.mem_filter.1 hx).1
theorem DueS.removeWait {s : State} {c : Ctx} (h : DueS s c) (w : Wait) : DueS s (c.removeWait w) :=
  fun x hx => h x (List.mem_filter.1 hx).1

theorem AllS.modWait {s : State} {c : Ctx} (h : AllS s c) (w : Wait) (f : Wait → Wait)
    (hf : ∀ x, (f x).id = x.id ∧ (f x).agent = x.agent ∧ (f x).run = x.run) : AllS s (c.modWait w f) := by
  intro y hy
  obtain ⟨x, hx, rfl⟩ := List.mem_map.1 hy
  split
  · exact (h x hx).of_keys (hf x).1 (hf x).2.1 (hf x).2.2
  · exact h x hx

theorem AllS.endWait {s : State} {c : Ctx} (h : AllS s c) (w : Wait) (o : String) : AllS s (c.endWait w o) := by
  unfold Ctx.endWait
  dsimp only
  split
  · exact (h.removeWait w).of_ws rfl
  · exact h.removeWait w
theorem DueS.endWait {s : State} {c : Ctx} (h : DueS s c) (w : Wait) (o : String) : DueS s (c.endWait w o) := by
  unfold Ctx.endWait
  dsimp only
  split
  · exact (h.removeWait w).of_ws rfl
  · exact h.removeWait w

theorem AllS.wakeC {s : State} {c : Ctx} (h : AllS s c) (w : Wait) : AllS s (c.wakeC w) := by
  rw [Ctx.wakeC_eq]
  split
  · refine AllS.endWait (AllS.of_ws h ?_) _ _
    unfold Ctx.wakeFrom; split <;> rfl
  · exact h
theorem DueS.wakeC {s : State} {c : Ctx} (h : DueS s c) (w : Wait) : DueS s (c.wakeC w) := by
  rw [Ctx.wakeC_eq]
  split
  · refine DueS.endWait (DueS.of_ws h ?_) _ _
    unfold Ctx.wakeFrom; split <;> rfl
  · exact h

theorem wk_endWait_sub (c : Ctx) (w : Wait) (o : String) :
    ∀ y ∈ wk (c.endWait w o), y ∈ wk c ∨ y.kind = EffectClose := by
  intro y hy
  unfold Ctx.endWait at hy
  dsimp only at hy
  split at hy
  · rw [wk_emit_snoc] at hy
    rcases List.mem_append.1 hy with h | h
    · exact Or.inl h
    · split at h
      · simp only [List.mem_singleton] at h
        subst h
        exact Or.inr rfl
      · simp at h
  · exact Or.inl hy

theorem WR.wakeC {s : State} {c : Ctx} (h : WR s c) (w : Wait) (hw : Stored s w) : WR s (c.wakeC w) := by
  rw [Ctx.wakeC_eq]
  split
  · intro y hy hk
    rcases wk_endWait_sub _ w waitWoken y hy with h1 | h1
    · rw [wk_emit_snoc] at h1
      rcases List.mem_append.1 h1 with h2 | h2
      · have h3 : wk (c.wakeFrom w) = wk c := by unfold Ctx.wakeFrom; split <;> rfl
        rw [h3] at h2
        exact h y h2 hk
      · split at h2
        · simp only [List.mem_singleton] at h2
          subst h2
          obtain ⟨w0, hw0, e1, e2, e3⟩ := hw
          exact ⟨w0, hw0, e2, e1, e3⟩
        · simp at h2
    · rw [h1] at hk; exact absurd hk (by decide)
  · exact h

theorem AllS.foldl {β : Type} {s : State} (g : Ctx → β → Ctx) (hg : ∀ c b, AllS s c → AllS s (g c b)) :
    ∀ (xs : List β) (c : Ctx), AllS s c → AllS s (xs.foldl g c)
  | [], _, h => h
  | x :: xs, c, h => AllS.foldl g hg xs _ (hg c x h)

theorem AllS.mootWaits {s : State} {c : Ctx} (h : AllS s c) p b : AllS s (c.mootWaits p b) := by
  unfold Ctx.mootWaits
  refine AllS.foldl _ (fun c w hc => ?_) _ _ h
  split
  · split
    · exact hc
    · exact (hc.of_ws (Ctx.ws_moot ..)).modWait _ _ fun _ => ⟨rfl, rfl, rfl⟩
  · exact hc

theorem AllS.reopenWaits {s : State} {c : Ctx} (h : AllS s c) p : AllS s (c.reopenWaits p) := by
  unfold Ctx.reopenWaits
  refine AllS.foldl _ (fun c w hc => ?_) _ _ h
  split
  · split
    · exact hc
    · dsimp only
      split
      · exact hc
      · simp only [Ctx.openWait_eq]
        exact (hc.of_ws (Ctx.ws_openWaitC ..)).modWait _ _ fun _ => ⟨rfl, rfl, rfl⟩
  · exact hc

theorem AllS.endWaitsAtClose {s : State} {c : Ctx} (h : AllS s c) p : AllS s (c.endWaitsAtClose p) := by
  unfold Ctx.endWaitsAtClose
  dsimp only
  generalize hL : List.filter _ c.s.waits = L
  have hf : ws (L.foldl (fun c w => c.moot w Core.RunEnd) c) = ws c :=
    ws_foldl _ (fun c w => Ctx.ws_moot c w _) _ _
  intro w hw
  have hw' := (List.mem_filter.1 hw).1
  have : (L.foldl (fun c w => c.moot w Core.RunEnd) c).s.waits = c.s.waits := hf
  rw [this] at hw'
  exact h w hw'

theorem AllS.issueFacts {s : State} {c : Ctx} (h : AllS s c) ev : AllS s (c.issueFacts ev) := by
  unfold Ctx.issueFacts
  dsimp only
  have h0 := h.of_ws (Ctx.ws_issueFactsSet c ev)
  repeat' split
  all_goals first
    | exact h0.mootWaits _ _
    | exact h0.reopenWaits _
    | exact h0.endWaitsAtClose _
    | exact h0

theorem AllS.pauseSet {s : State} {c : Ctx} (h : AllS s c) p : AllS s (c.pauseSet p) := by
  unfold Ctx.pauseSet
  dsimp only
  have h0 : AllS s (c.setS { c.s with paused := p }) := h.of_ws rfl
  repeat' split
  all_goals first
    | exact h0.mootWaits _ _
    | exact h0.reopenWaits _
    | exact h0

theorem AllS.waitEnded {s : State} {c : Ctx} (h : AllS s c) ev : AllS s (c.waitEnded ev) := by
  unfold Ctx.waitEnded
  dsimp only
  split
  · exact h.of_ws rfl
  · split
    · exact h
    · split
      · exact h.modWait _ _ fun _ => ⟨rfl, rfl, rfl⟩
      · split
        · exact (h.removeWait _).of_ws (Ctx.ws_moot ..)
        · exact h.endWait _ _

theorem waitDeclared_dueS {s : State} {c : Ctx} (h : AllS s c) ev : DueS s (c.waitDeclared ev) := by
  unfold Ctx.waitDeclared
  dsimp only
  split
  · exact h.dueS
  · split
    · exact h.dueS
    · simp only [Ctx.openWait_eq]
      intro y hy hd
      rcases mem_putBy hy with rfl | hy'
      · simp at hd
      · revert hy'
        split
        all_goals try split
        all_goals intro hy'
        all_goals first
          | exact (h.endWait _ _) y hy'
          | exact h y hy'
          | exact ((h.endWait _ _).of_ws (Ctx.ws_openWaitC ..)) y hy'
          | exact (h.of_ws (Ctx.ws_openWaitC ..)) y hy'

theorem AllS.workPoint {s : State} {c : Ctx} (h : AllS s c) (hr : WR s c) ev :
    AllS s (c.workPoint ev) ∧ WR s (c.workPoint ev) := by
  unfold Ctx.workPoint
  split
  · exact ⟨h, hr⟩
  · split
    · exact ⟨h, hr⟩
    · rename_i w hw
      have hs : Stored s w := h w (List.mem_of_find?_eq_some hw)
      simp only [Ctx.wake_eq]
      split
      · exact ⟨h.wakeC w, hr.wakeC w hs⟩
      · exact ⟨(h.wakeC w).modWait _ _ fun _ => ⟨rfl, rfl, rfl⟩, (hr.wakeC w hs).of_wk (Ctx.wk_modWait ..)⟩

theorem DueS.wakeDue {s : State} {c : Ctx} (h : DueS s c) (hr : WR s c) : DueS s c.wakeDue ∧ WR s c.wakeDue := by
  unfold Ctx.wakeDue
  suffices hf : ∀ (L : List Wait), (∀ w ∈ L, w.due = true → Stored s w) → ∀ (c : Ctx), DueS s c → WR s c →
      DueS s (L.foldl (fun c w => if w.due = true then (c.wake w).1 else c) c) ∧
      WR s (L.foldl (fun c w => if w.due = true then (c.wake w).1 else c) c) from hf _ h _ h hr
  intro L
  induction L with
  | nil => intro _ c h hr; exact ⟨h, hr⟩
  | cons w L ih =>
    intro hL c h hr
    simp only [List.foldl_cons]
    refine ih (fun x hx => hL x (List.mem_cons_of_mem _ hx)) _ ?_ ?_
    · split
      · exact h.wakeC w
      · exact h
    · split
      · exact hr.wakeC w (hL w (List.mem_cons_self ..) ‹_›)
      · exact hr

theorem DueS.reconcile {s : State} {c : Ctx} (h : DueS s c) (hr : WR s c) :
    DueS s c.reconcile ∧ WR s c.reconcile := by
  unfold Ctx.reconcile
  dsimp only
  refine DueS.wakeDue ?_ ?_
  · refine h.of_ws ?_
    rw [Ctx.ws_line, ws_foldl _ (fun c k => by rw [Ctx.ws_agentRule, Ctx.ws_markOwed]),
      ws_of_wq (Ctx.wq_openReplacements _), ws_foldl _ (fun c k => ws_of_wq (Ctx.wq_opStep c k))]
  · refine hr.of_wk ?_
    rw [Ctx.wk_line, wk_foldl _ (fun c k => by rw [Ctx.wk_agentRule, Ctx.wk_markOwed]), Ctx.wk_openReplacements,
      wk_foldl _ (fun c k => Ctx.wk_opStep c k)]

theorem DueS.settle {s : State} : ∀ (n : Nat) {c : Ctx}, DueS s c → WR s c →
    DueS s (Ctx.settle n c) ∧ WR s (Ctx.settle n c)
  | 0, _, h, hr => ⟨h, hr⟩
  | n + 1, c, h, hr => by
    unfold Ctx.settle
    dsimp only
    obtain ⟨h1, h2⟩ := h.reconcile hr
    split
    · exact ⟨h1, h2⟩
    · exact DueS.settle n h1 h2

/-- Every event's handler leaves the due waits of `s` and the wakes naming waits of `s`. -/
theorem AllS.apply {s : State} {c : Ctx} {e : Event} (h : AllS s c) (hr : WR s c) :
    DueS s (c.apply e) ∧ WR s (c.apply e) := by
  have hd : ∀ {c₁ c₂ : Ctx} {p : Prop} [Decidable p], (p → DueS s c₁ ∧ WR s c₁) → (¬p → DueS s c₂ ∧ WR s c₂) →
      DueS s (if p then c₁ else c₂) ∧ WR s (if p then c₁ else c₂) := by
    intro c₁ c₂ p _ h₁ h₂; split
    · exact h₁ ‹_›
    · exact h₂ ‹_›
  have hw : ∀ {c' : Ctx}, ws c' = ws c → wk c' = wk c → DueS s c' ∧ WR s c' :=
    fun h1 h2 => ⟨h.dueS.of_ws h1, hr.of_wk h2⟩
  have hq : ∀ {c' : Ctx}, wq c' = wq c → wk c' = wk c → DueS s c' ∧ WR s c' :=
    fun h1 h2 => hw (ws_of_wq h1) h2
  have ha : ∀ {c' : Ctx}, AllS s c' → wk c' = wk c → DueS s c' ∧ WR s c' :=
    fun h1 h2 => ⟨h1.dueS, hr.of_wk h2⟩
  unfold Ctx.apply
  dsimp only
  refine hd (fun _ => hw (Ctx.ws_desired ..) (Ctx.wk_desired ..)) fun _ => ?_
  refine hd (fun _ => ha (h.issueFacts _) (Ctx.wk_issueFacts ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_admitted ..) (Ctx.wk_admitted ..)) fun _ => ?_
  refine hd (fun _ => ha (h.pauseSet _) (Ctx.wk_pauseSet ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_replacePod ..) (Ctx.wk_replacePod ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_drift ..) (Ctx.wk_drift ..)) fun _ => ?_
  refine hd (fun _ => hw (Ctx.ws_podSeen ..) (Ctx.wk_podSeen ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_need ..) (Ctx.wk_need ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_need ..) (Ctx.wk_need ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_retry ..) (Ctx.wk_retry ..)) fun _ => ?_
  refine hd (fun _ => ⟨waitDeclared_dueS h _, hr.of_wk (Ctx.wk_waitDeclared ..)⟩) fun _ => ?_
  refine hd (fun _ => ha (h.waitEnded _) (Ctx.wk_waitEnded ..)) fun _ => ?_
  refine hd (fun _ => (fun p => ⟨p.1.dueS, p.2⟩) (h.workPoint hr _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_forget ..) (Ctx.wk_forget ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_stopAsked ..) (Ctx.wk_stopAsked ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_ended ..) (Ctx.wk_ended ..)) fun _ => ?_
  refine hd (fun _ => hq (wq_foldl _ (fun c b => Ctx.wq_ended c b) _ _)
    (wk_foldl _ (fun c b => Ctx.wk_ended c b) _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_inventory ..) (Ctx.wk_inventory ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_stale ..) (Ctx.wk_stale ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_registered ..) (Ctx.wk_registered ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_registerRefused ..) (Ctx.wk_registerRefused ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_ready ..) (Ctx.wk_ready ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_begin ..) (Ctx.wk_begin ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_result ..) (Ctx.wk_result ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_replace ..) (Ctx.wk_replace ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_fail ..) (Ctx.wk_fail ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_progress ..) (Ctx.wk_progress ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_work ..) (Ctx.wk_work ..)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_releaseKept ..) (Ctx.wk_releaseKept ..)) fun _ => ?_
  exact ⟨h.dueS, hr⟩

/-- `wake_run`: each wake of the sessions core's step names, by agent, wait and run, a wait of the
state the step started from. -/
theorem wake_run (l : Sessions.Limits) (s : Sessions.State) (e : Sessions.Event) :
    WakesStored s (Sessions.step l s e).2 := by
  have h0 : AllS s (({ l, s := { s with now := max s.now e.at } } : Ctx).expire) := by
    intro w hw
    have : ws (({ l, s := { s with now := max s.now e.at } } : Ctx).expire) = s.waits := ws_of_wq (Ctx.wq_expire _)
    exact ⟨w, by rw [← this]; exact hw, rfl, rfl, rfl⟩
  have hr0 : WR s (({ l, s := { s with now := max s.now e.at } } : Ctx).expire) := by
    intro y hy
    rw [Ctx.wk_expire] at hy
    exact absurd hy List.not_mem_nil
  obtain ⟨h1, h2⟩ := h0.apply (e := e) hr0
  unfold Sessions.step
  dsimp only
  generalize (({ l, s := { s with now := max s.now e.at } } : Ctx).expire.apply e) = c1 at h1 h2
  obtain ⟨-, h3⟩ := DueS.settle (3 * c1.s.agents.length + 2 * c1.s.issues.length + 2) h1 h2
  generalize Ctx.settle _ c1 = c2 at h3
  have h4 : WR s c2.tellFacts.updateAlarm := h3.of_wk (by rw [Ctx.wk_updateAlarm, Ctx.wk_tellFacts])
  intro y hy hk
  exact h4 y (List.mem_filter.2 ⟨hy, by simp [wakeOrWoken, hk]⟩) hk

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

/-! ### The core keeps what it owes while it dispatches -/

/-- `st'` owes every obligation `st` owes, carrier and all. -/
def OW (st st' : St) : Prop := ∀ o ∈ st.s.owed, o ∈ st'.s.owed

theorem OW.refl (st : St) : OW st st := fun _ h => h
theorem OW.trans {a b c : St} (h1 : OW a b) (h2 : OW b c) : OW a c := fun o h => h2 o (h1 o h)
theorem OW.of_eq {st st' : St} (h : st'.s.owed = st.s.owed) : OW st st' := fun _ ho => h ▸ ho

namespace ow
variable (st : St)
theorem emit (x : Effect) : OW st (st.emit x) := OW.refl st
theorem emitAwaited (x : Effect) : OW st (st.emitAwaited x).1 := OW.refl st
theorem setState (s : State) (h : ∀ o ∈ st.s.owed, o ∈ s.owed) : OW st (st.setState s) := h
theorem setSessions (xs : List Session) : OW st (st.setSessions xs) := OW.refl st
theorem setTasks (us : List Task) : OW st (st.setTasks us) := OW.refl st
theorem setNotices (ns : List Notice) : OW st (st.setNotices ns) := OW.refl st
theorem setPending (ps : List Pending) : OW st (st.setPending ps) := OW.refl st
theorem onSession (a : String) (f : Session → Session) : OW st (st.onSession a f) := OW.refl st
theorem onTask (seq : Int64) (f : Task → Task) : OW st (st.onTask seq f) := OW.refl st
theorem onNotice (id : String) (f : Notice → Notice) : OW st (st.onNotice id f) := OW.refl st
theorem onNoticeIdx (i : Nat) (f : Notice → Notice) : OW st (st.onNoticeIdx i f) := OW.refl st
theorem addTask (u : Task) : OW st (st.addTask u) := OW.refl st
theorem removeTask (seq : Int64) : OW st (st.removeTask seq) := OW.refl st
theorem removeNotice (id : String) : OW st (st.removeNotice id) := OW.refl st
theorem begin (id : Core.EffectID) : OW st (st.begin id) := OW.refl st
theorem ensureSession (a : String) : OW st (st.ensureSession a) := OW.of_eq (by simp)
theorem takePending (id : Core.EffectID) : OW st (st.takePending id).1 := OW.of_eq (by simp)
theorem cancel (id : Core.EffectID) : OW st (st.cancel id).1 := OW.of_eq (by simp)
theorem observe (a : String) (obs : Obs) : OW st (st.observe a obs).1 := OW.of_eq (by simp)
theorem entry (a role : String) (f : RoleEntry → RoleEntry) : OW st (st.entry a role f) := OW.of_eq (by simp)
theorem dropWithdrawn (seq : Int64) : OW st (st.dropWithdrawn seq).1 := OW.of_eq (by simp)
theorem owe (o : Owed) : OW st (st.owe o) := fun _ h => Delivery.mem_insertBy_of_mem _ _ _ h
end ow

/-- The functions `ow_peel` peels, each by its lemma `ow.<function>`. -/
def owPeelable : List Lean.Name :=
  [``St.requeueOrDrop, ``St.requeued, ``St.addNotice, ``St.openDeliver, ``St.chargePrompt, ``St.busy,
   ``St.unneed, ``St.dropWithdrawn, ``St.entry, ``St.observe, ``St.cancel, ``St.takePending,
   ``St.ensureSession, ``St.begin, ``St.removeNotice, ``St.removeTask, ``St.addTask, ``St.onSession,
   ``St.onTask, ``St.onNotice, ``St.onNoticeIdx, ``St.setSessions, ``St.setTasks, ``St.setNotices,
   ``St.setPending, ``St.setState, ``St.emit, ``St.emitAwaited, ``St.owe, ``St.round, ``St.roundSessions,
   ``St.roundNotices, ``St.dispatchNotice, ``St.noticeRoute, ``St.noticeVoid, ``St.noticeSend,
   ``St.voidPublishing, ``St.ask, ``St.relaunchRecord, ``St.send, ``St.tellWork, ``St.updateAlarm]

theorem ow_foldl_st {α : Type} (g : St → α → St) (hg : ∀ st a, OW st (g st a)) :
    ∀ (L : List α) (st : St), OW st (L.foldl g st)
  | [], _ => OW.refl _
  | a :: as, st => (hg st a).trans (ow_foldl_st g hg as _)

theorem ow_foldl_pair {α : Type} (g : St × Bool → α → St × Bool) (hg : ∀ acc a, OW acc.1 (g acc a).1) :
    ∀ (L : List α) (acc : St × Bool), OW acc.1 (L.foldl g acc).1
  | [], _ => OW.refl _
  | a :: as, acc => (hg acc a).trans (ow_foldl_pair g hg as _)

open Lean Elab Tactic Meta in
/-- Puts the goals that are `OW` first, the side conditions after them. -/
def owFirst : TacticM Unit := do
  let gs ← getGoals
  let isOW := fun (g : MVarId) => do return (← instantiateMVars (← g.getType)).isAppOf ``OW
  let ows ← gs.filterM isOW
  let others ← gs.filterM fun g => do return !(← isOW g)
  setGoals (ows ++ others)

open Lean Elab Tactic Meta in
/-- Peels the outermost call of the chain on the right of an `OW` goal, as `we_peel` does for `WE`. -/
elab "ow_peel" : tactic => withMainContext do
  let g ← getMainGoal
  let ty := (← instantiateMVars (← g.getType)).consumeMData
  unless ty.isAppOf ``OW do throwError "ow_peel: not an OW goal"
  let args := ty.getAppArgs
  let st := args[0]!
  let t := args[1]!.consumeMData.headBeta
  if t == st then
    evalTactic (← `(tactic| exact OW.refl _))
    return
  if t.isAppOfArity ``Prod.fst 3 && t.appArg!.consumeMData.isAppOfArity ``Prod.mk 4 then
    evalTactic (← `(tactic| dsimp only))
    return
  let call := if t.isAppOfArity ``Prod.fst 3 then t.appArg!.consumeMData.headBeta else t
  if call.isAppOfArity ``List.foldl 5 then
    if t.isAppOfArity ``Prod.fst 3 then
      evalTactic (← `(tactic| refine OW.trans ?_ (ow_foldl_pair _ ?_ _ _)))
    else
      evalTactic (← `(tactic| refine OW.trans ?_ (ow_foldl_st _ ?_ _ _)))
    owFirst
    return
  let some h := call.getAppFn.constName? | throwError "ow_peel: no call in {call}"
  unless owPeelable.contains h do throwError "ow_peel: {h} is not peeled"
  let some x := call.getAppArgs[0]? | throwError "ow_peel: no argument"
  let xs ← Term.exprToSyntax x
  let lem := mkIdent (Name.mkStr `Daemon.Wake.ow h.getString!)
  evalTactic (← `(tactic| refine OW.trans (b := $xs) ?_ ?_))
  evalTactic (← `(tactic| rotate_left))
  evalTactic (← `(tactic| apply $lem:ident))
  if h == ``St.setState then evalTactic (← `(tactic| try exact fun _ h => h))
  owFirst

macro "ow_body" : tactic => `(tactic| repeat' (first | ow_peel | dsimp only | split))
macro "ow_fold" : tactic => `(tactic| (intro _ _; ow_body))

namespace ow
variable (st : St)
theorem unneed (n : Notice) : OW st (st.unneed n) := by unfold St.unneed; ow_body
theorem busy (a task : String) (newer : Bool) : OW st (st.busy a task newer) := by unfold St.busy; ow_body
theorem chargePrompt (a : String) : OW st (st.chargePrompt a) := by unfold St.chargePrompt; ow_body
theorem openDeliver (a id : String) : OW st (st.openDeliver a id) := by unfold St.openDeliver; ow_body
theorem addNotice (id to issue cause : String) (telling : Bool) :
    OW st (st.addNotice id to issue cause telling) := by unfold St.addNotice; ow_body
theorem requeued (seq : Int64) : OW st (st.requeued seq) := by unfold St.requeued; ow_body
theorem requeueOrDrop (seq : Int64) : OW st (st.requeueOrDrop seq) := by unfold St.requeueOrDrop; ow_body
theorem ask (b : String) : OW st (st.ask b).1 := by unfold St.ask; ow_body
theorem relaunchRecord (b : String) : OW st (st.relaunchRecord b).1 := by unfold St.relaunchRecord; ow_body
theorem send (b : String) : OW st (st.send b).1 := by unfold St.send; ow_body
theorem voidPublishing (i : Nat) (n : Notice) : OW st (st.voidPublishing i n).1 := by
  unfold St.voidPublishing; ow_body
theorem noticeRoute (i : Nat) (n : Notice) : OW st (st.noticeRoute i n).1 := by unfold St.noticeRoute; ow_body
theorem noticeVoid (i : Nat) : OW st (st.noticeVoid i).1 := by unfold St.noticeVoid; ow_body
theorem noticeSend (i : Nat) : OW st (st.noticeSend i).1 := by unfold St.noticeSend; ow_body
theorem dispatchNotice (i : Nat) : OW st (st.dispatchNotice i).1 := by unfold St.dispatchNotice; ow_body
theorem roundSessions (ch : Bool) : OW st (st.roundSessions ch).1 := by
  unfold St.roundSessions; ow_body
  all_goals ow_fold
theorem roundNotices (ch : Bool) : OW st (st.roundNotices ch).1 := by
  unfold St.roundNotices; ow_body
  all_goals ow_fold
theorem round : OW st st.round.1 := by unfold St.round; ow_body
theorem tellWork : OW st st.tellWork := by
  unfold St.tellWork; ow_body
  all_goals ow_fold
theorem updateAlarm : OW st st.updateAlarm := by unfold St.updateAlarm; ow_body

theorem dispatchN : ∀ (n : Nat) (st : St), OW st (Delivery.dispatchN n st)
  | 0, _ => OW.refl _
  | n + 1, st => by
    unfold Delivery.dispatchN; dsimp only; split
    · exact (round st).trans (dispatchN n _)
    · exact round st

theorem dispatch : OW st st.dispatch := dispatchN _ _
end ow

/-- The delivery core owes, in `d'`, a deliver obligation that `a`'s task `id` carries: one an Open
among `fx` opened, or one `d` owed already, carried over to the task. -/
def CarriesRecord (d d' : Delivery.State) (fx : List Delivery.Effect) (a id : String) : Prop :=
  ∃ o ∈ d'.owed, o.kind = KindDeliver ∧ o.carrier = deliverSubject a id ∧
    ((∃ x ∈ fx, x.kind = EffectOpen ∧ x.«open».kind = KindDeliver ∧ x.«open».subject = o.subject ∧
        x.«open».episode = o.episode) ∨
      ∃ o0 ∈ d.owed, o0.kind = o.kind ∧ o0.subject = o.subject ∧ o0.episode = o.episode)

theorem deliverSubject_inj {a x y : String} (h : deliverSubject a x = deliverSubject a y) : x = y := by
  unfold deliverSubject at h
  have h2 := congrArg String.toList h
  simp only [String.toList_append] at h2
  exact String.ext (List.append_cancel_left h2)

/-- `openDeliver` of an agent the core knows and holds unblocked, with no obligation of the subject,
emits one Open last, of the next episode, and owes that obligation, carried by its own subject. -/
theorem openDeliver_record (st : St) (a id : String) (hk : (st.sess a).known = true)
    (hb : (st.sess a).facts.blocked = "") (ho : (st.owedOf KindDeliver (deliverSubject a id)).isSome = false) :
    ∃ x, (st.openDeliver a id).effects = st.effects ++ [x] ∧ x.kind = EffectOpen ∧ x.«open».kind = KindDeliver ∧
      x.«open».subject = deliverSubject a id ∧ x.«open».episode = st.s.lastEpisode + 1 ∧
      (⟨KindDeliver, deliverSubject a id, st.s.lastEpisode + 1, deliverSubject a id⟩ : Owed) ∈
        (st.openDeliver a id).s.owed := by
  refine ⟨_, openDeliver_effects st a id hk hb ho, rfl, rfl, rfl, rfl, ?_⟩
  unfold St.openDeliver
  dsimp only
  rw [ite_eq_right (by simp [hk, hb, ho])]
  exact Delivery.mem_insertBy _ _ _

/-- What a `task_ready` row from `st` leaves in `st'`: an obligation of subject or carrier `X` the
task carries, opened by the row's one Open, last, of the next episode, or carried over from one `st`
owed. -/
def RowRecord (st st' : St) (X : String) : Prop :=
  ∃ o ∈ st'.s.owed, o.kind = KindDeliver ∧ o.carrier = X ∧
    ((∃ pre x, st'.effects = pre ++ [x] ∧ opens pre = opens st.effects ∧ x.kind = EffectOpen ∧
        x.«open».kind = KindDeliver ∧ x.«open».subject = o.subject ∧ x.«open».episode = o.episode ∧
        o.subject = X ∧ o.episode = st.s.lastEpisode + 1) ∨
      ∃ o0 ∈ st.s.owed, o0.kind = o.kind ∧ o0.subject = o.subject ∧ o0.episode = o.episode)

/-- The tail of a `task_ready` row that carried nothing over: its task added, then its deliver
obligation opened. -/
theorem tail_record (st Z : St) (u : Task) (a id : String) (hk : (Z.sess a).known = true)
    (hb : (Z.sess a).facts.blocked = "") (ho : (Z.owedOf KindDeliver (deliverSubject a id)).isSome = false)
    (he : opens Z.effects = opens st.effects) (hl : Z.s.lastEpisode = st.s.lastEpisode) :
    RowRecord st (((Z.setState { Z.s with lastSeq := Z.s.lastSeq + 1 }).addTask u).openDeliver a id)
      (deliverSubject a id) := by
  obtain ⟨x, hx, hxk, hxo, hxs, hxe, hmem⟩ :=
    openDeliver_record ((Z.setState { Z.s with lastSeq := Z.s.lastSeq + 1 }).addTask u) a id hk hb ho
  refine ⟨_, hmem, rfl, rfl, Or.inl ⟨_, x, hx, he, hxk, hxo, hxs, hxe, rfl, ?_⟩⟩
  show Z.s.lastEpisode + 1 = st.s.lastEpisode + 1
  rw [hl]

theorem opens_emit_waitEnded (fx : List Effect) (id : Core.EffectID) (w : WaitEnded) :
    opens (fx ++ [{ waitEndedEffect w with id := id }]) = opens fx := by
  simp [opens, waitEndedEffect, effect, EffectWaitEnded, EffectOpen]

/-- The row of a `task_ready` of entry 0, neither news-only nor a resend, for an agent the core knows
and holds unblocked, with no task of that id and no obligation of its subject, leaves the core owing
a deliver obligation the task carries: it opens one, or moves to the task the records its agent's
superseded news-only tasks carried. -/
theorem taskReady_record (st : St) (ev : TaskReady)
    (hsome : (st.session ev.agent).isSome = true) (hknown : (st.sess ev.agent).known = true)
    (hblocked : (st.sess ev.agent).facts.blocked = "")
    (hnt : ∀ u ∈ st.s.tasks, u.agent = ev.agent → u.id ≠ ev.task)
    (howe : ∀ o ∈ st.s.owed, o.kind = KindDeliver → o.subject ≠ deliverSubject ev.agent ev.task)
    (hent : ev.entry = 0) (hno : ev.newsOnly = false) (hre : ev.resend = false) :
    RowRecord st (st.taskReady ev) (deliverSubject ev.agent ev.task) := by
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
  have h2 : st2.s.tasks = st.s.tasks ∧ st2.s.owed = st.s.owed ∧ st2.s.sessions = st.s.sessions ∧
      opens st2.effects = opens st.effects ∧ st2.s.lastEpisode = st.s.lastEpisode := by
    rw [← hst2]; split
    · exact ⟨rfl, rfl, rfl, opens_emit_waitEnded _ _ _, rfl⟩
    · exact ⟨rfl, rfl, rfl, rfl, rfl⟩
  generalize hF : List.foldl _ (st2, false) _ = F
  refine (fun key => ?_) (foldl_inv_eq
    (P := fun acc : St × Bool => acc.1.s.sessions = st.s.sessions ∧ opens acc.1.effects = opens st.effects ∧
      acc.1.s.lastEpisode = st.s.lastEpisode ∧
      ((acc.2 = false ∧ acc.1.s.owed = st.s.owed) ∨
        (acc.2 = true ∧ ∃ o ∈ acc.1.s.owed, o.kind = KindDeliver ∧ o.carrier = deliverSubject ev.agent ev.task ∧
          ∃ o0 ∈ st.s.owed, o0.kind = o.kind ∧ o0.subject = o.subject ∧ o0.episode = o.episode)))
    (a := (st2, false)) (fun acc u hu hP => ?_) ⟨h2.2.2.1, h2.2.2.2.1, h2.2.2.2.2, Or.inl ⟨rfl, h2.2.1⟩⟩ hF)
  · obtain ⟨hs3, he3, hl3, hc⟩ := key
    rcases hc with ⟨hc, ho3⟩ | ⟨hc, o, ho, hok, hoc, hold⟩
    · simp only [hc, Bool.false_eq_true, ↓reduceIte]
      refine tail_record st F.1 _ _ _ ?_ ?_ ?_ he3 hl3
      · simpa [St.sess, St.session, hs3] using hknown
      · simpa [St.sess, St.session, hs3] using hblocked
      · simp only [St.owedOf, Option.isSome_eq_false_iff, Option.isNone_iff_eq_none, List.find?_eq_none,
          Bool.and_eq_true, beq_iff_eq, not_and]
        intro o ho hk
        exact howe o (by rw [← ho3]; exact ho) hk
    · simp only [hc, ↓reduceIte]
      exact ⟨o, ho, hok, hoc, Or.inr hold⟩
  · obtain ⟨st', c'⟩ := acc
    dsimp only at hP ⊢
    obtain ⟨hs', he', hl', hc'⟩ := hP
    simp only [List.mem_filter, Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true, decide_eq_true_eq] at hu
    obtain ⟨hu, ⟨hua, -⟩, -⟩ := hu
    have hu0 : u ∈ st.s.tasks := h2.1 ▸ hu
    have hux : ∀ o, o.carrier = deliverSubject ev.agent ev.task → carriedBy u o = false := by
      intro o ho
      simp only [carriedBy, Bool.and_eq_false_iff, beq_eq_false_iff_ne, ne_eq]
      right
      intro h
      rw [ho, hua] at h
      exact hnt u hu0 hua (deliverSubject_inj h).symm
    generalize hst'' : (if (u.effect != 0) = true then (st'.cancel u.effect).1 else st') = st''
    have hO : st''.s.owed = st'.s.owed := by
      rw [← hst'']; split
      · rw [St.cancel_owed]
      · rfl
    have hS : st''.s.sessions = st'.s.sessions ∧ st''.effects = st'.effects ∧
        st''.s.lastEpisode = st'.s.lastEpisode := by
      rw [← hst'']; split
      · unfold St.cancel; split
        · exact ⟨rfl, rfl, rfl⟩
        · split <;> exact ⟨rfl, rfl, rfl⟩
      · exact ⟨rfl, rfl, rfl⟩
    refine ⟨hS.1.trans hs', by rw [← he']; exact congrArg opens hS.2.1, hS.2.2.trans hl', ?_⟩
    show (c' || st''.s.owed.any (carriedBy u)) = false ∧ (st''.s.owed.map _) = st.s.owed ∨
      (c' || st''.s.owed.any (carriedBy u)) = true ∧ ∃ o ∈ st''.s.owed.map _, _
    rcases hc' with ⟨hc', ho'⟩ | ⟨hc', o, ho, hok, hoc, hold⟩
    · rw [hO, ho', hc']
      cases hany : st.s.owed.any (carriedBy u)
      · refine Or.inl ⟨rfl, ?_⟩
        rw [List.any_eq_false] at hany
        exact (List.map_congr_left (g := fun a => a) fun o ho => by simp [hany o ho]).trans (List.map_id' _)
      · refine Or.inr ⟨rfl, ?_⟩
        obtain ⟨o0, ho0, hc0⟩ := List.any_eq_true.1 hany
        refine ⟨{ o0 with carrier := deliverSubject ev.agent ev.task },
          List.mem_map.2 ⟨o0, ho0, by simp [hc0]⟩, ?_, rfl, o0, ho0, rfl, rfl, rfl⟩
        simp only [carriedBy, Bool.and_eq_true, beq_iff_eq] at hc0
        exact hc0.1
    · rw [hc']
      refine Or.inr ⟨by simp, o, List.mem_map.2 ⟨o, hO ▸ ho, by simp [hux o hoc]⟩, hok, hoc, hold⟩

/-- What the delivery core needs to take on a new task `id` of `a`: it knows `a` and holds it
unblocked, and holds no task `id` of `a` and no obligation of its subject. -/
def ReadyForTask (d : Delivery.State) (a id : String) : Prop :=
  (d.sessOf a).known = true ∧ (d.sessOf a).facts.blocked = "" ∧
  (∀ u ∈ d.tasks, u.agent = a → u.id ≠ id) ∧
  (∀ o ∈ d.owed, o.kind = KindDeliver → o.subject ≠ deliverSubject a id)

/-- The delivery core's step on a ready agent's `task_ready`: it owes an obligation the task carries,
opened by the step's first Open, of the next episode, or carried over from one it owed. -/
theorem step_record (l : Delivery.Limits) (d : Delivery.State) (te : Delivery.Event)
    (hk : te.kind = EventTaskReady) (hent : te.taskReady.entry = 0) (hno : te.taskReady.newsOnly = false)
    (hre : te.taskReady.resend = false) (hr : ReadyForTask d te.taskReady.agent te.taskReady.task) :
    ∃ o ∈ (Delivery.step l d te).1.owed, o.kind = KindDeliver ∧
      o.carrier = deliverSubject te.taskReady.agent te.taskReady.task ∧
      ((∃ pre x post, (Delivery.step l d te).2 = pre ++ x :: post ∧ opens pre = [] ∧ x.kind = EffectOpen ∧
          x.«open».kind = KindDeliver ∧ x.«open».subject = o.subject ∧ x.«open».episode = o.episode ∧
          o.subject = deliverSubject te.taskReady.agent te.taskReady.task ∧ o.episode = d.lastEpisode + 1) ∨
        ∃ o0 ∈ d.owed, o0.kind = o.kind ∧ o0.subject = o.subject ∧ o0.episode = o.episode) := by
  obtain ⟨hknown, hblocked, hnt, howe⟩ := hr
  have hkeep := TrigKeeps.expire (⟨l, { d with now := max d.now te.at }, []⟩ : St)
  have htk := tk.expire (⟨l, { d with now := max d.now te.at }, []⟩ : St)
  unfold Delivery.step
  dsimp only
  rw [apply_taskReady _ _ hk]
  generalize St.expire (⟨l, { d with now := max d.now te.at }, []⟩ : St) = st1 at hkeep htk ⊢
  obtain ⟨-, ho1, hl1, hop1, hs, -⟩ := hkeep
  have hsess := sessOf_eq_of_keys (st := st1) (hs te.taskReady.agent) hknown
  have hk1 : (st1.sess te.taskReady.agent).known = true := hsess.1.trans hknown
  have hb1 : (st1.sess te.taskReady.agent).facts.blocked = "" := by rw [hsess.2.1]; exact hblocked
  have hnt1 : ∀ u ∈ st1.s.tasks, u.agent = te.taskReady.agent → u.id ≠ te.taskReady.task := by
    intro u hu ha
    obtain ⟨v, hv, hva, hvi, -⟩ := htk u hu
    rw [← hvi]; exact hnt v hv (hva.trans ha)
  have ho1' : st1.s.owed = d.owed := ho1
  obtain ⟨o, ho, hok, hoc, hwhy⟩ := taskReady_record st1 te.taskReady hsess.2.2.2 hk1 hb1 hnt1
    (by rw [ho1']; exact howe) hent hno hre
  have hext := (St.dispatch_ext (O := (st1.taskReady te.taskReady).s.owed) (e := te) (st1.taskReady te.taskReady)).trans
    ((St.tellWork_ext _).trans (St.updateAlarm_ext _))
  obtain ⟨new, heff, -⟩ := hext
  have how := (ow.dispatch (st1.taskReady te.taskReady)).trans ((ow.tellWork _).trans (ow.updateAlarm _))
  refine ⟨o, how o ho, hok, hoc, ?_⟩
  rcases hwhy with ⟨pre, x, hx, hpre, hxk, hxo, hxs, hxe, hos, hoe⟩ | ⟨o0, ho0, hk0⟩
  · refine Or.inl ⟨pre, x, new, by rw [heff, hx]; simp, by rw [hpre, hop1]; rfl, hxk, hxo, hxs, hxe, hos, ?_⟩
    rw [hoe, hl1]
  · exact Or.inr ⟨o0, ho1' ▸ ho0, hk0⟩

/-- `ready_records`: the delivery core's step on a `task_ready` of entry 0, neither news-only nor a
resend, of an agent it is ready for, leaves it owing a deliver obligation the task carries: one it
opened in the step, or one it owed before, carried over from a news-only task. -/
theorem ready_records (l : Delivery.Limits) (d : Delivery.State) (te : Delivery.Event)
    (hk : te.kind = EventTaskReady) (hent : te.taskReady.entry = 0) (hno : te.taskReady.newsOnly = false)
    (hre : te.taskReady.resend = false) (hr : ReadyForTask d te.taskReady.agent te.taskReady.task) :
    CarriesRecord d (Delivery.step l d te).1 (Delivery.step l d te).2 te.taskReady.agent te.taskReady.task := by
  obtain ⟨o, ho, hok, hoc, hwhy⟩ := step_record l d te hk hent hno hre hr
  refine ⟨o, ho, hok, hoc, ?_⟩
  rcases hwhy with ⟨pre, x, post, hx, -, hxk, hxo, hxs, hxe, -, -⟩ | h
  · exact Or.inl ⟨x, by rw [hx]; simp, hxk, hxo, hxs, hxe⟩
  · exact Or.inr h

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

/-! ## The place takes the record: its table holds the obligation's entry

At a `task_ready` the delivery core ends no obligation (`Delivery.step_new`: a Close, a Moot or a
`notice_carried` is allowed only at the events that report a work outcome or a withdrawal), so the
only events the place gives its table are Opens, which keep every entry (`obligation_kept`). The
task's own Open is the step's first, of the core's next episode, and the table takes it where it has
opened no episode of that subject at or above it (`obligation_created`). -/

section Record
open Delivery

/-- The table holds an entry of `id`. -/
def InTable (t : Table) (id : ID) : Prop := find? id t.entries ≠ none

/-- An effect the place gives its table as no end. -/
def NoEnd (f : Delivery.Effect) : Prop :=
  f.kind ≠ EffectClose ∧ f.kind ≠ EffectMoot ∧ f.kind ≠ EffectNoticeCarried

theorem noEnd_of_allowed {O : List Owed} {e : Event} {x : Effect} (hk : e.kind = EventTaskReady)
    (h : Allowed O e x) : NoEnd x := by
  obtain ⟨-, hc, hm, hn, -⟩ := h
  refine ⟨fun hx => ?_, fun hx => ?_, fun hx => ?_⟩
  · have := (hc hx).1
    simp [CloseAt, hk, EventTaskReady, EventTurnStarted, EventPromptAnswer, EventPromptResult,
      EventNoticeShown] at this
  · have := (hm hx).1
    simp [MootAt, hk, EventTaskReady, EventTaskWithdrawn, EventNoticeWithdrawn, EventFacts, EventRendered]
      at this
  · have := (hn hx).1
    rw [hk] at this
    exact absurd this (by decide)

theorem routing_table_table (l : DeliveryLimits) (r : Routing) (e : TableEvent) :
    (r.table l e).s.table = (stepTable l.table r.s.table e).1 := by
  unfold Routing.table
  cases stepTable l.table r.s.table e
  rfl

theorem route_delivery (l : DeliveryLimits) (at_ : Core.Time) (r : Routing) (f : Delivery.Effect) :
    (r.route l at_ f).s.delivery = r.s.delivery := by
  unfold Routing.route Routing.table
  repeat' split
  all_goals first | rfl | (rename_i h; cases h; rfl)

theorem fold_delivery (l : DeliveryLimits) (at_ : Core.Time) :
    ∀ (L : List Delivery.Effect) (r : Routing), (L.foldl (Routing.route l at_) r).s.delivery = r.s.delivery
  | [], _ => rfl
  | f :: L, r => by rw [List.foldl_cons, fold_delivery l at_ L, route_delivery]

theorem route_keeps (l : DeliveryLimits) (at_ : Core.Time) (r : Routing) (f : Delivery.Effect) (hf : NoEnd f)
    (id : ID) (h : InTable r.s.table id) : InTable (r.route l at_ f).s.table id := by
  unfold Routing.route
  split
  · unfold InTable at h ⊢
    rw [routing_table_table]
    cases hx : find? id r.s.table.entries with
    | none => exact absurd hx h
    | some x =>
      rcases (obligation_kept.1 l.table r.s.table (openEvent at_ f.«open») id x hx).1 with ⟨x', hx', -⟩ | ⟨-, hp⟩
      · rw [hx']; exact Option.some_ne_none _
      · exfalso; simp [PermittedEnd, openEvent] at hp
  · split
    · exact absurd ‹_› hf.1
    · split
      · exact absurd ‹_› hf.2.1
      · split
        · exact absurd ‹_› hf.2.2
        · exact h

theorem fold_keeps (l : DeliveryLimits) (at_ : Core.Time) :
    ∀ (L : List Delivery.Effect) (r : Routing), (∀ f ∈ L, NoEnd f) → ∀ id, InTable r.s.table id →
      InTable (L.foldl (Routing.route l at_) r).s.table id
  | [], _, _, _, h => h
  | f :: L, r, hL, id, h => fold_keeps l at_ L _ (fun g hg => hL g (List.mem_cons_of_mem _ hg)) id
      (route_keeps l at_ r f (hL f (List.mem_cons_self ..)) id h)

theorem route_quiet (l : DeliveryLimits) (at_ : Core.Time) (r : Routing) (f : Delivery.Effect) (hf : NoEnd f)
    (ho : f.kind ≠ EffectOpen) : (r.route l at_ f).s.table = r.s.table := by
  unfold Routing.route
  rw [ite_eq_right ho, ite_eq_right hf.1, ite_eq_right hf.2.1, ite_eq_right hf.2.2]

theorem fold_quiet (l : DeliveryLimits) (at_ : Core.Time) :
    ∀ (L : List Delivery.Effect) (r : Routing), (∀ f ∈ L, NoEnd f) → opens L = [] →
      (L.foldl (Routing.route l at_) r).s.table = r.s.table
  | [], _, _, _ => rfl
  | f :: L, r, hL, ho => by
    have hf : f.kind ≠ EffectOpen := by
      intro h
      have : f ∈ opens (f :: L) := List.mem_filter.2 ⟨List.mem_cons_self .., by simp [h]⟩
      rw [ho] at this
      exact absurd this List.not_mem_nil
    have hL' : opens L = [] := by
      unfold opens at ho ⊢
      rw [List.filter_cons, ite_eq_right (by simpa using hf)] at ho
      exact ho
    rw [List.foldl_cons, fold_quiet l at_ L _ (fun g hg => hL g (List.mem_cons_of_mem _ hg)) hL',
      route_quiet l at_ r f (hL f (List.mem_cons_self ..)) hf]

theorem find?_snoc_ne_none {id : ID} {x : Entry} (h : x.id = id) : ∀ L : List Entry, find? id (L ++ [x]) ≠ none
  | [] => by simp [find?, h]
  | e :: L => by
    show (if e.id = id then some e else find? id (L ++ [x])) ≠ none
    split
    · exact Option.some_ne_none _
    · exact find?_snoc_ne_none h L

theorem route_takes (l : DeliveryLimits) (at_ : Core.Time) (r : Routing) (f : Delivery.Effect)
    (hk : f.kind = EffectOpen) (habove : above r.s.table.highest (openID f.«open») = true)
    (hv : OpenValid l.table f.«open») : InTable (r.route l at_ f).s.table (openID f.«open») := by
  unfold Routing.route
  rw [ite_eq_left hk, routing_table_table]
  obtain ⟨x, hx, hid, -⟩ := obligation_created.1 l.table r.s.table (openEvent at_ f.«open») rfl habove hv
  unfold InTable
  rw [hx]
  exact find?_snoc_ne_none hid _

/-- `place_records`: the place's step on a `task_ready` of entry 0, neither news-only nor a resend,
of an agent its delivery core is ready for, leaves the core owing a deliver obligation the task
carries, and the place's table holding that obligation's entry, given that the table holds the
entry of each deliver obligation the core owes and has opened no deliver episode of the task's
subject at or above the core's next one. -/
theorem place_records (l : DeliveryLimits) (d : DeliveryState) (te : Delivery.Event)
    (hk : te.kind = EventTaskReady) (hent : te.taskReady.entry = 0) (hno : te.taskReady.newsOnly = false)
    (hre : te.taskReady.resend = false) (hr : ReadyForTask d.delivery te.taskReady.agent te.taskReady.task)
    (hheld : ∀ o ∈ d.delivery.owed, o.kind = KindDeliver → InTable d.table ⟨o.kind, o.subject, o.episode⟩)
    (hfresh : above d.table.highest
      ⟨KindDeliver, deliverSubject te.taskReady.agent te.taskReady.task, d.delivery.lastEpisode + 1⟩ = true) :
    ∃ o ∈ (stepDelivery l d (deliveryCoreEvent te)).1.delivery.owed, o.kind = KindDeliver ∧
      o.carrier = deliverSubject te.taskReady.agent te.taskReady.task ∧
      InTable (stepDelivery l d (deliveryCoreEvent te)).1.table ⟨o.kind, o.subject, o.episode⟩ := by
  have hd : te.kind ≠ Delivery.EventRestart := by rw [hk]; decide
  rw [stepDelivery_core _ _ _ hd]
  obtain ⟨o, ho, hok, hoc, hwhy⟩ := step_record l.delivery d.delivery te hk hent hno hre hr
  have hall := (step_new l.delivery d.delivery te).1
  have hval := delivery_opens_valid l.table l.delivery d.delivery te
  unfold Routing.deliver
  generalize Delivery.step l.delivery d.delivery te = p at ho hwhy hall hval ⊢
  obtain ⟨core', out⟩ := p
  dsimp only at ho hwhy hall hval ⊢
  have hne : ∀ f ∈ out, NoEnd f := fun f hf => noEnd_of_allowed hk (hall f hf)
  refine ⟨o, by rw [fold_delivery]; exact ho, hok, hoc, ?_⟩
  rcases hwhy with ⟨pre, x, post, hx, hpre, hxk, hxo, hxs, hxe, hos, hoe⟩ | ⟨o0, ho0, hk0, hs0, he0⟩
  · subst hx
    rw [List.foldl_append, List.foldl_cons]
    refine fold_keeps l core'.now post _ (fun f hf => hne f (by simp [hf])) _ ?_
    have hq := fold_quiet l core'.now pre ⟨{ d with delivery := core' }, []⟩
      (fun f hf => hne f (by simp [hf])) hpre
    have hid : openID x.«open» = ⟨o.kind, o.subject, o.episode⟩ := by
      unfold openID; rw [hxo, hxs, hxe, hok]
    rw [← hid]
    refine route_takes l core'.now _ x hxk ?_ (hval x (by simp) hxk)
    rw [hq, hid, hok, hos, hoe]
    exact hfresh
  · have h0 := hheld o0 ho0 (by rw [hk0]; exact hok)
    have := fold_keeps l core'.now out ⟨{ d with delivery := core' }, []⟩ hne _ h0
    rw [hk0, hs0, he0] at this
    exact this

end Record

/-- info: 'Daemon.Wake.wake_first' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wake_first
/-- info: 'Daemon.Wake.wake_run' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wake_run
/-- info: 'Daemon.Wake.task_cause' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms task_cause
/-- info: 'Daemon.Wake.place_task_cause' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms place_task_cause
/-- info: 'Daemon.Wake.ready_records' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ready_records
/-- info: 'Daemon.Wake.place_records' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms place_records

end Daemon.Wake
