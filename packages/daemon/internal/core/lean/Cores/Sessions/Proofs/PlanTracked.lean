import Cores.Sessions.Proofs.Keys
import Cores.Sessions.Proofs.Apply

/-!
# `plan_tracked`

A step is its deadlines, the event's handler and the settle loop, then the facts and the alarm. Only
the handler of a plan event writes a plan fact: `desired` and `need` an agent's wants and stopped
task, `issue_facts` an issue's status and admission, `admitted` an admission, `pause_set` the pause,
`replace_pod` an ask, `drift` and the pod facts a drift. Every other function keeps each plan fact,
clears an ask or a drift at most, and never writes `then := park`; `SF` is that relation, with the
`stop_session` effects that release a pod, and `AP` is what a handler does.
-/

namespace Sessions

theorem step_spec (l : Limits) (s : State) (e : Event) (hinv : Inv s) :
    ∃ c0 c : Ctx, step l s e = (c.s, c.out) ∧ AFin l s e c0 ∧ SInv l c0 c := by
  let ci : Ctx := { l, s := { s with now := max s.now e.at } }
  have hrf : rf ci.expire = rf ci := Ctx.rf_expire ci
  have hs : ci.expire.s.issues = s.issues := rf_issues hrf
  have hA : AInv l s e ci.expire := {
    lim := rf_l hrf
    inv := by unfold Inv; rw [hs]; exact hinv
    nil := rf_out hrf
    pa := by rw [hs]; exact PA.base e hinv.1 }
  have hF := AFin.apply hs hA
  have hS := SInv.settle (3 * (ci.expire.apply e).s.agents.length + 2 * (ci.expire.apply e).s.issues.length + 2)
    (ci.expire.apply e) ⟨hF.lim, hF.inv, hF.j, Rel2.refl (RS.refl l) _⟩
  exact ⟨_, _, rfl, hF, SInv.of_rf ((Ctx.rf_updateAlarm _).trans (Ctx.rf_tellFacts _)) hS⟩

theorem inv_of_reach (l : Limits) : ∀ {s : State}, Reach step l s → Inv s
  | _, .init => Inv.empty
  | _, .step e h => by
    obtain ⟨c0, c, heq, -, hS⟩ := step_spec l _ e (inv_of_reach l h)
    rw [heq]
    exact hS.inv

namespace PlanT

/-! ## Lists -/

theorem mem_sortBy {α : Type} {lt : α → α → Bool} : ∀ {l : List α} {y : α}, y ∈ sortBy lt l ↔ y ∈ l
  | [], _ => by simp [sortBy]
  | x :: xs, y => by rw [sortBy, mem_insertBy, mem_sortBy, List.mem_cons]

theorem mem_compactAfter {α : Type} {eq : α → α → Bool} :
    ∀ {last : α} {l : List α} {y : α}, y ∈ compactAfter eq last l → y ∈ l
  | _, [], _, h => by simp [compactAfter] at h
  | last, z :: zs, y, h => by
    unfold compactAfter at h
    split at h
    · exact List.mem_cons_of_mem _ (mem_compactAfter h)
    · rcases List.mem_cons.1 h with rfl | h
      · exact List.mem_cons_self ..
      · exact List.mem_cons_of_mem _ (mem_compactAfter h)

theorem mem_compactBy {α : Type} {eq : α → α → Bool} {l : List α} {y : α} (h : y ∈ compactBy eq l) : y ∈ l := by
  cases l with
  | nil => simp [compactBy] at h
  | cons x xs =>
    unfold compactBy at h
    rcases List.mem_cons.1 h with rfl | h
    · exact List.mem_cons_self ..
    · exact List.mem_cons_of_mem _ (mem_compactAfter h)

theorem compactAfter_cover {α : Type} {eq : α → α → Bool} (hr : ∀ x, eq x x = true) :
    ∀ {last : α} {l : List α} {y : α}, y ∈ l → eq last y = true ∨ ∃ x ∈ compactAfter eq last l, eq x y = true
  | _, [], _, h => by simp at h
  | last, z :: zs, y, h => by
    unfold compactAfter
    split
    · rename_i hz
      rcases List.mem_cons.1 h with rfl | h
      · exact .inl hz
      · exact compactAfter_cover hr h
    · rcases List.mem_cons.1 h with rfl | h
      · exact .inr ⟨y, List.mem_cons_self .., hr y⟩
      · rcases compactAfter_cover hr (last := z) h with h | ⟨x, hx, he⟩
        · exact .inr ⟨z, List.mem_cons_self .., h⟩
        · exact .inr ⟨x, List.mem_cons_of_mem _ hx, he⟩

theorem compactBy_cover {α : Type} {eq : α → α → Bool} (hr : ∀ x, eq x x = true) {l : List α} {y : α}
    (h : y ∈ l) : ∃ x ∈ compactBy eq l, eq x y = true := by
  cases l with
  | nil => simp at h
  | cons z zs =>
    unfold compactBy
    rcases List.mem_cons.1 h with rfl | h
    · exact ⟨y, List.mem_cons_self .., hr y⟩
    · rcases compactAfter_cover hr (last := z) h with h | ⟨x, hx, he⟩
      · exact ⟨z, List.mem_cons_self .., h⟩
      · exact ⟨x, List.mem_cons_of_mem _ hx, he⟩

/-! ## Wants counted by (reason, ref) -/

theorem wantEq_iff {x y : Want} : wantEq x y = true ↔ x.reason = y.reason ∧ x.ref = y.ref := by
  simp [wantEq]

theorem wantEq_refl (x : Want) : wantEq x x = true := wantEq_iff.2 ⟨rfl, rfl⟩

theorem wantEq_symm {x y : Want} (h : wantEq x y = true) : wantEq y x = true := by
  rw [wantEq_iff] at *; exact ⟨h.1.symm, h.2.symm⟩

theorem same_of_mem {xs ys : List Want} (h : ∀ w, w ∈ xs ↔ w ∈ ys) : SameWants xs ys :=
  ⟨fun w hw => List.any_eq_true.2 ⟨w, (h w).1 hw, wantEq_refl w⟩,
    fun w hw => List.any_eq_true.2 ⟨w, (h w).2 hw, wantEq_refl w⟩⟩

theorem same_refl (xs : List Want) : SameWants xs xs := same_of_mem fun _ => Iff.rfl

/-- The wants `desired` keeps, filtered by a test of the reason, name the pairs the test passes. -/
theorem same_compact {p : Want → Bool} (hp : ∀ x y, wantEq x y = true → p x = p y) {xs ys : List Want}
    (h1 : ∀ w ∈ xs, p w = true → w ∈ ys) (h2 : ∀ w ∈ ys, w ∈ xs ∧ p w = true) :
    SameWants ((compactBy wantEq (sortBy wantLt xs)).filter p) ys := by
  refine ⟨fun w hw => ?_, fun w hw => ?_⟩
  · obtain ⟨hw, hpw⟩ := List.mem_filter.1 hw
    exact List.any_eq_true.2 ⟨w, h1 w (mem_sortBy.1 (mem_compactBy hw)) hpw, wantEq_refl w⟩
  · obtain ⟨hx, hpw⟩ := h2 w hw
    obtain ⟨x, hxc, hxw⟩ := compactBy_cover wantEq_refl (mem_sortBy.2 hx)
    exact List.any_eq_true.2 ⟨x, List.mem_filter.2 ⟨hxc, (hp x w hxw).trans hpw⟩, wantEq_symm hxw⟩

theorem reason_eq {x y : Want} (h : wantEq x y = true) : x.reason = y.reason := (wantEq_iff.1 h).1

/-! ## The frame: the pause, each agent's plan fields, the releasing stops -/

def av (a : Agent) : String × String × List Want × Bool := (a.key, a.issue, a.wants, a.taskStopped)

def isRS (x : Effect) : Bool := x.kind == EffectStopSession && x.stopSession.release

def pf (c : Ctx) := (c.s.paused, c.s.agents.map av, c.out.filter isRS)

def af (c : Ctx) := (c.s.paused, c.s.agents.map av)

theorem af_of_pf {c d : Ctx} (h : pf d = pf c) : af d = af c := by
  simp only [pf, af, Prod.mk.injEq] at h ⊢; exact ⟨h.1, h.2.1⟩

theorem sf_of_pf {c d : Ctx} (h : pf d = pf c) : d.out.filter isRS = c.out.filter isRS := congrArg (·.2.2) h

theorem wants_ite (p : Prop) [Decidable p] (a b : Agent) :
    (if p then a else b).wants = if p then a.wants else b.wants := by split <;> rfl
theorem taskStopped_ite (p : Prop) [Decidable p] (a b : Agent) :
    (if p then a else b).taskStopped = if p then a.taskStopped else b.taskStopped := by split <;> rfl
theorem askReplace_wants (a : Agent) (w y : String) : (askReplace a w y).wants = a.wants := by
  unfold askReplace; split <;> rfl
theorem askReplace_taskStopped (a : Agent) (w y : String) : (askReplace a w y).taskStopped = a.taskStopped := by
  unfold askReplace; split <;> rfl

abbrev Keeps (f : Agent → Agent) : Prop :=
  ∀ a, (f a).key = a.key ∧ (f a).issue = a.issue ∧ (f a).wants = a.wants ∧ (f a).taskStopped = a.taskStopped

theorem av_keeps {f : Agent → Agent} (hf : Keeps f) (a : Agent) : av (f a) = av a := by
  simp [av, (hf a).1, (hf a).2.1, (hf a).2.2.1, (hf a).2.2.2]

theorem pf_emit_ (c : Ctx) (e : Effect) (h : isRS e = false) : pf (c.emit_ e) = pf c := by
  simp only [pf, Ctx.emit__out, Ctx.emit__s, List.filter_append]
  have : isRS { e with id := c.s.lastEffect + 1 } = false := h
  simp [this]

theorem pf_setS_plain (c : Ctx) (s : State) (h1 : s.paused = c.s.paused) (h2 : s.agents = c.s.agents) :
    pf (c.setS s) = pf c := by simp [pf, h1, h2]

theorem pf_setS_agents (c : Ctx) (g : Agent → Agent)
    (hg : ∀ a, (g a).key = a.key ∧ (g a).issue = a.issue ∧ (g a).wants = a.wants ∧ (g a).taskStopped = a.taskStopped) :
    pf (c.setS { c.s with agents := c.s.agents.map g }) = pf c := by
  simp only [pf, Ctx.setS_s, Ctx.setS_out, Prod.mk.injEq, true_and, and_true]
  exact map_map_self (av_keeps hg) _

theorem pf_modAgent (c : Ctx) (k : String) (f : Agent → Agent)
    (hf : ∀ a, (f a).key = a.key ∧ (f a).issue = a.issue ∧ (f a).wants = a.wants ∧ (f a).taskStopped = a.taskStopped) :
    pf (c.modAgent k f) = pf c := by
  unfold Ctx.modAgent
  apply pf_setS_agents
  intro a; (try dsimp only); split
  · exact hf a
  · exact ⟨rfl, rfl, rfl, rfl⟩

theorem pf_modIssue (c : Ctx) (k : String) (f : Issue → Issue) : pf (c.modIssue k f) = pf c := rfl
theorem pf_modOp (c : Ctx) (k : String) (f : Op → Op) : pf (c.modOp k f) = pf c := rfl
theorem pf_ite (p : Prop) [Decidable p] (a b : Ctx) : pf (if p then a else b) = if p then pf a else pf b := by
  split <;> rfl
theorem pf_foldl {β : Type} (g : Ctx → β → Ctx) (h : ∀ c b, pf (g c b) = pf c) :
    ∀ (xs : List β) (c : Ctx), pf (xs.foldl g c) = pf c
  | [], _ => rfl
  | x :: xs, c => by rw [List.foldl_cons, pf_foldl g h xs, h]

attribute [local simp] pf_emit_ pf_setS_plain pf_setS_agents pf_modAgent pf_modIssue pf_modOp pf_ite isRS
  wants_ite taskStopped_ite askReplace_wants askReplace_taskStopped rf_modAgent rf_emit_ rf_setS rf_ite

@[local simp] theorem pf_removeHold (c : Ctx) k n : pf (c.removeHold k n) = pf c := by unfold Ctx.removeHold; frame
@[local simp] theorem pf_tellFailed (c : Ctx) k w : pf (c.tellFailed k w) = pf c := by unfold Ctx.tellFailed; frame
@[local simp] theorem pf_settleDown (c : Ctx) k : pf (c.settleDown k) = pf c := by
  unfold Ctx.settleDown; frame
@[local simp] theorem pf_chargeLaunch (c : Ctx) k w : pf (c.chargeLaunch k w) = pf c := by unfold Ctx.chargeLaunch; frame
@[local simp] theorem pf_retry (c : Ctx) ev : pf (c.retry ev) = pf c := by unfold Ctx.retry; frame
@[local simp] theorem pf_forget (c : Ctx) ev : pf (c.forget ev) = pf c := by unfold Ctx.forget; frame
@[local simp] theorem pf_modHold (c : Ctx) k n f : pf (c.modHold k n f) = pf c := by unfold Ctx.modHold; frame
@[local simp] theorem pf_spawned (c : Ctx) ev : pf (c.spawned ev) = pf c := by unfold Ctx.spawned; frame
@[local simp] theorem pf_ready (c : Ctx) ev : pf (c.ready ev) = pf c := by unfold Ctx.ready; frame
@[local simp] theorem pf_ended (c : Ctx) ev : pf (c.ended ev) = pf c := by unfold Ctx.ended; frame
@[local simp] theorem pf_inventory (c : Ctx) ev : pf (c.inventory ev) = pf c := by
  unfold Ctx.inventory
  rw [pf_foldl, pf_foldl] <;> intro c a <;> frame
@[local simp] theorem pf_stopped (c : Ctx) ev : pf (c.stopped ev) = pf c := by unfold Ctx.stopped; frame
@[local simp] theorem pf_replace (c : Ctx) ev : pf (c.replace ev) = pf c := by unfold Ctx.replace; frame
@[local simp] theorem pf_progress (c : Ctx) k : pf (c.progress k) = pf c := by unfold Ctx.progress; frame
@[local simp] theorem pf_work (c : Ctx) k w : pf (c.work k w) = pf c := by unfold Ctx.work; frame
@[local simp] theorem pf_holdDue (c : Ctx) k : pf (c.holdDue k) = pf c := by unfold Ctx.holdDue; frame
@[local simp] theorem pf_takePendingC (c : Ctx) id : pf (c.takePendingC id) = pf c := by
  unfold Ctx.takePendingC Ctx.takePending; frame
@[local simp] theorem pf_begin (c : Ctx) id : pf (c.begin id) = pf c := by unfold Ctx.begin; frame
@[local simp] theorem pf_cancelC (c : Ctx) id : pf (c.cancelC id) = pf c := by unfold Ctx.cancelC Ctx.cancel; frame
@[local simp] theorem pf_removeWait (c : Ctx) w : pf (c.removeWait w) = pf c := by unfold Ctx.removeWait; frame
@[local simp] theorem pf_modWait (c : Ctx) w f : pf (c.modWait w f) = pf c := by unfold Ctx.modWait; frame
@[local simp] theorem pf_openWaitC (c : Ctx) w : pf (c.openWaitC w) = pf c := by unfold Ctx.openWaitC Ctx.openWait; frame
@[local simp] theorem pf_endWait (c : Ctx) w o : pf (c.endWait w o) = pf c := by unfold Ctx.endWait; frame
@[local simp] theorem pf_moot (c : Ctx) w o : pf (c.moot w o) = pf c := by unfold Ctx.moot; frame
@[local simp] theorem pf_waitDeclared (c : Ctx) ev : pf (c.waitDeclared ev) = pf c := by unfold Ctx.waitDeclared; frame
@[local simp] theorem pf_waitEnded (c : Ctx) ev : pf (c.waitEnded ev) = pf c := by unfold Ctx.waitEnded; frame
@[local simp] theorem pf_wakeC (c : Ctx) w : pf (c.wakeC w) = pf c := by unfold Ctx.wakeC Ctx.wake; frame
@[local simp] theorem pf_workPoint (c : Ctx) ev : pf (c.workPoint ev) = pf c := by unfold Ctx.workPoint; frame
@[local simp] theorem pf_wakeDue (c : Ctx) : pf c.wakeDue = pf c := by
  unfold Ctx.wakeDue
  rw [pf_foldl] <;> intro c a <;> frame
@[local simp] theorem pf_mootWaits (c : Ctx) p b : pf (c.mootWaits p b) = pf c := by
  unfold Ctx.mootWaits
  rw [pf_foldl] <;> intro c a <;> frame
@[local simp] theorem pf_reopenWaits (c : Ctx) p : pf (c.reopenWaits p) = pf c := by
  unfold Ctx.reopenWaits
  rw [pf_foldl] <;> intro c a <;> frame
@[local simp] theorem pf_endWaitsAtClose (c : Ctx) p : pf (c.endWaitsAtClose p) = pf c := by
  unfold Ctx.endWaitsAtClose
  dsimp only
  exact pf_foldl (fun c w => c.moot w Core.RunEnd) (fun c w => pf_moot c w _) _ c
@[local simp] theorem pf_markOwed (c : Ctx) k : pf (c.markOwed k) = pf c := by unfold Ctx.markOwed; frame
@[local simp] theorem pf_tellFacts (c : Ctx) : pf c.tellFacts = pf c := by
  unfold Ctx.tellFacts
  rw [pf_foldl] <;> intro c a <;> frame
@[local simp] theorem pf_updateAlarm (c : Ctx) : pf c.updateAlarm = pf c := by unfold Ctx.updateAlarm; frame
@[local simp] theorem pf_replaceGateC (c : Ctx) : pf c.replaceGateC = pf c := by
  unfold Ctx.replaceGateC Ctx.replaceGate; frame

theorem phaseEffect_isRS {is : Issue} {e : Effect} (h : phaseEffect is = some e) : isRS e = false := by
  revert h
  unfold phaseEffect
  dsimp only
  repeat' split
  all_goals intro h
  all_goals first
    | (simp at h; done)
    | (cases h; simp)

@[local simp] theorem pf_emitPhase (c : Ctx) k : pf (c.emitPhase k) = pf c := by
  rw [Ctx.emitPhase_eq]
  split
  · rfl
  · split
    · rfl
    · rename_i he
      rw [pf_modOp, pf_emit_ _ _ (phaseEffect_isRS he)]
@[local simp] theorem pf_endParkEarly (c : Ctx) k : pf (c.endParkEarly k) = pf c := by unfold Ctx.endParkEarly; frame
@[local simp] theorem pf_failedTry (c : Ctx) k : pf (c.failedTry k) = pf c := by unfold Ctx.failedTry; frame
@[local simp] theorem pf_admitted (c : Ctx) ev : pf (c.admitted ev) = pf c := by unfold Ctx.admitted; frame
@[local simp] theorem pf_issueOrNew (c : Ctx) k : pf (c.issueOrNew k) = pf c := by unfold Ctx.issueOrNew; frame
@[local simp] theorem pf_issueFactsSet (c : Ctx) ev : pf (c.issueFactsSet ev) = pf c := by unfold Ctx.issueFactsSet; frame
@[local simp] theorem pf_issueFacts (c : Ctx) ev : pf (c.issueFacts ev) = pf c := by unfold Ctx.issueFacts; frame
@[local simp] theorem pf_setPod (c : Ctx) k p u v : pf (c.setPod k p u v) = pf c := by unfold Ctx.setPod; frame
@[local simp] theorem pf_podSeen (c : Ctx) ev : pf (c.podSeen ev) = pf c := by unfold Ctx.podSeen; simp
@[local simp] theorem pf_tellSave (c : Ctx) k w : pf (c.tellSave k w) = pf c := by unfold Ctx.tellSave; frame
@[local simp] theorem pf_tellUnsaved (c : Ctx) k w : pf (c.tellUnsaved k w) = pf c := by unfold Ctx.tellUnsaved; frame
@[local simp] theorem pf_movedTo (c : Ctx) k t : pf (c.movedTo k t) = pf c := by unfold Ctx.movedTo; simp
@[local simp] theorem pf_recapture (c : Ctx) k t : pf (c.recapture k t) = pf c := by unfold Ctx.recapture; frame
@[local simp] theorem pf_releaseKept (c : Ctx) ev : pf (c.releaseKept ev) = pf c := by unfold Ctx.releaseKept; frame
@[local simp] theorem pf_frozen (c : Ctx) ev : pf (c.frozen ev) = pf c := by unfold Ctx.frozen; frame
@[local simp] theorem pf_thawed (c : Ctx) ev : pf (c.thawed ev) = pf c := by unfold Ctx.thawed; frame
@[local simp] theorem pf_saved (c : Ctx) ev : pf (c.saved ev) = pf c := by unfold Ctx.saved; frame
@[local simp] theorem pf_released (c : Ctx) ev : pf (c.released ev) = pf c := by unfold Ctx.released; frame
@[local simp] theorem pf_restored (c : Ctx) ev : pf (c.restored ev) = pf c := by unfold Ctx.restored; frame
@[local simp] theorem pf_dropped (c : Ctx) id : pf (c.dropped id) = pf c := by unfold Ctx.dropped; frame

theorem pf_setS_holds (c : Ctx) (hs : List PodHold) : pf (c.setS { c.s with holds := hs }) = pf c := rfl

theorem keys_of_av {c d : Ctx} (h : d.s.agents.map av = c.s.agents.map av) :
    d.s.agents.map (·.key) = c.s.agents.map (·.key) := by
  have := congrArg (List.map Prod.fst) h
  simpa [av, List.map_map, Function.comp_def] using this

theorem pf_grant_core (c : Ctx) (k : String) (a0 A : Agent) (hnd : (c.s.agents.map (·.key)).Nodup)
    (hfind : c.s.agent? k = some a0) (h : av A = av a0) :
    pf (c.setS { c.s with agents := c.s.agents.map fun b => if b.key == k then A else b }) = pf c := by
  simp only [pf, Ctx.setS_s, Ctx.setS_out, Prod.mk.injEq, true_and, and_true]
  apply map_map_self_mem
  intro b hb
  try dsimp only
  split
  · rename_i hbk
    rw [State.agent?_unique hnd hfind hb (by simpa using hbk)]
    exact h
  · rfl

/-- `grant` rewrites the granted agent in place: its plan fields stay. -/
theorem pf_grant (c : Ctx) (k : String) (hnd : (c.s.agents.map (·.key)).Nodup) : pf (c.grant k) = pf c := by
  unfold Ctx.grant
  split
  · rfl
  · rename_i a0 hfind
    extract_lets now a1
    split
    rename_i mode why _
    extract_lets a2 a3 a4 head a5 a6 iss c1
    have h1 : av a1 = av a0 := by
      simp only [a1]
      split
      · split
        · rfl
        · split <;> rfl
      · rfl
    have h2 : av a2 = av a1 := by simp only [a2]; cases why <;> rfl
    have h3 : av a3 = av a2 := by simp only [a3]; split <;> rfl
    have h6 : av a6 = av a4 := by simp only [a6]; split <;> rfl
    simp only [Ctx.emit_eq]
    try dsimp only
    rw [pf_ite, pf_setS_holds, ite_self, pf_modAgent, pf_emit_]
    all_goals first
      | (intro a; exact ⟨rfl, rfl, rfl, rfl⟩)
      | (simp [isRS]; done)
      | exact pf_grant_core c k a0 a6 hnd hfind (h6.trans (h3.trans (h2.trans h1)))

theorem pf_foldl2_nd {β : Type} (g : Ctx × Bool → β → Ctx × Bool)
    (h : ∀ cb b, (cb.1.s.agents.map (·.key)).Nodup → pf (g cb b).1 = pf cb.1) :
    ∀ (xs : List β) (cb : Ctx × Bool), (cb.1.s.agents.map (·.key)).Nodup → pf (xs.foldl g cb).1 = pf cb.1
  | [], _, _ => rfl
  | x :: xs, cb, hnd => by
    have h1 := h cb x hnd
    rw [List.foldl_cons, pf_foldl2_nd g h xs _ (by rw [keys_of_av (congrArg (·.2.1) h1)]; exact hnd), h1]

theorem pf_line (c : Ctx) (hnd : (c.s.agents.map (·.key)).Nodup) : pf c.line = pf c := by
  unfold Ctx.line
  refine pf_foldl2_nd _ ?_ _ (c, false) hnd
  rintro ⟨c, hb⟩ k hnd
  try dsimp only at hnd ⊢
  split
  · rfl
  · try dsimp only
    repeat' split
    all_goals first
      | rfl
      | (simp [pf_grant, hnd]; done)
      | (rw [pf_grant] <;> simp_all)

/-! ## The stops that release a pod

`StopOK P c`: each `stop_session` emitted so far that releases its pod names an agent of `c` whose
issue `P` holds of. `SK c d`: `d` keeps every issue's status, and keeps `StopOK P` for each `P` that the
closed issues of `c` meet. -/

def StopOK (P : String → Prop) (c : Ctx) : Prop :=
  ∀ x ∈ c.out, isRS x = true → ∃ a ∈ c.s.agents, a.key = x.stopSession.agent ∧ a.issue ≠ "" ∧ P a.issue

structure SK (c d : Ctx) : Prop where
  st : ∀ k, d.s.statusOf k = c.s.statusOf k
  ok : ∀ P : String → Prop, (∀ k, c.s.statusOf k = Closed → P k) → StopOK P c → StopOK P d

theorem SK.refl (c : Ctx) : SK c c := ⟨fun _ => rfl, fun _ _ h => h⟩

theorem SK.trans {c d e : Ctx} (h₁ : SK c d) (h₂ : SK d e) : SK c e :=
  ⟨fun k => (h₂.st k).trans (h₁.st k),
    fun P hP h => h₂.ok P (fun k hk => hP k (by rw [← h₁.st k]; exact hk)) (h₁.ok P hP h)⟩

theorem StopOK.mono {P Q : String → Prop} {c : Ctx} (h : ∀ k, P k → Q k) (hc : StopOK P c) : StopOK Q c :=
  fun x hx hr => by
    obtain ⟨a, ha, h1, h2, h3⟩ := hc x hx hr
    exact ⟨a, ha, h1, h2, h _ h3⟩

theorem StopOK.frame {P : String → Prop} {c d : Ctx}
    (hag : ∀ a ∈ c.s.agents, ∃ a' ∈ d.s.agents, a'.key = a.key ∧ a'.issue = a.issue)
    (hs : ∀ x ∈ d.out, isRS x = true → x ∈ c.out) (h : StopOK P c) : StopOK P d := fun x hx hr => by
  obtain ⟨a, ha, h1, h2, h3⟩ := h x (hs x hx hr) hr
  obtain ⟨a', ha', h1', h2'⟩ := hag a ha
  exact ⟨a', ha', h1'.trans h1, by rw [h2']; exact h2, by rw [h2']; exact h3⟩

theorem out_of_sf {c d : Ctx} (h : d.out.filter isRS = c.out.filter isRS) :
    ∀ x ∈ d.out, isRS x = true → x ∈ c.out := fun x hx hr => by
  have : x ∈ d.out.filter isRS := List.mem_filter.2 ⟨hx, hr⟩
  rw [h] at this
  exact (List.mem_filter.1 this).1

theorem ag_of_map {c d : Ctx} (h : d.s.agents.map av = c.s.agents.map av) :
    ∀ a ∈ c.s.agents, ∃ a' ∈ d.s.agents, a'.key = a.key ∧ a'.issue = a.issue := by
  intro a ha
  have : av a ∈ d.s.agents.map av := by rw [h]; exact List.mem_map_of_mem ha
  obtain ⟨a', ha', he⟩ := List.mem_map.1 this
  simp only [av, Prod.mk.injEq] at he
  exact ⟨a', ha', he.1, he.2.1⟩

theorem agents_of_af {c d : Ctx} (h : af d = af c) : d.s.agents.map av = c.s.agents.map av := congrArg (·.2) h
theorem paused_of_af {c d : Ctx} (h : af d = af c) : d.s.paused = c.s.paused := congrArg (·.1) h

theorem SK.frame {c d : Ctx} (hst : ∀ k, d.s.statusOf k = c.s.statusOf k)
    (hag : ∀ a ∈ c.s.agents, ∃ a' ∈ d.s.agents, a'.key = a.key ∧ a'.issue = a.issue)
    (hs : ∀ x ∈ d.out, isRS x = true → x ∈ c.out) : SK c d :=
  ⟨hst, fun _ _ h => h.frame hag hs⟩

theorem SK.of_pf {c d : Ctx} (hst : ∀ k, d.s.statusOf k = c.s.statusOf k) (h : pf d = pf c) : SK c d :=
  SK.frame hst (ag_of_map (agents_of_af (af_of_pf h))) (out_of_sf (sf_of_pf h))

theorem st_of_issues {c d : Ctx} (h : d.s.issues = c.s.issues) (k : String) : d.s.statusOf k = c.s.statusOf k := by
  simp [State.statusOf, State.issue?, h]

theorem closed_of_issueOf {s : State} {a : Agent} (h : (s.issueOf a).status = Closed) :
    a.issue ≠ "" ∧ s.statusOf a.issue = Closed := by
  unfold State.issueOf at h
  by_cases ha : a.issue = ""
  · simp [ha] at h
  · rw [if_neg (by simpa using ha)] at h
    refine ⟨ha, ?_⟩
    unfold State.statusOf
    cases hi : s.issue? a.issue with
    | none => rw [hi] at h; simp at h
    | some i => rw [hi] at h; simpa using h

theorem SK.emitStop (c : Ctx) (a : Agent) (ha : a ∈ c.s.agents) (x : Effect) (hag : x.stopSession.agent = a.key)
    (hrel : x.stopSession.release = true → (c.s.issueOf a).status = Closed) : SK c (c.emit_ x) := by
  refine ⟨fun _ => rfl, fun P hP h y hy hr => ?_⟩
  simp only [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
  rcases hy with hy | rfl
  · exact h y hy hr
  · have hrl : x.stopSession.release = true := by simp [isRS] at hr; exact hr.2
    obtain ⟨h1, h2⟩ := closed_of_issueOf (hrel hrl)
    exact ⟨a, ha, hag.symm, h1, hP _ h2⟩

/-! ## What a function makes of an issue

`AX Z i i'`: the key, status and admission stay, an ask stays or is cleared, a drift kind is never
new, no `then := park` is new, and the pod stays unless `Z` names the issue. -/

structure AX (Z : String → Prop) (i i' : Issue) : Prop where
  key : i'.key = i.key
  status : i'.status = i.status
  adm : i'.admission = i.admission
  ask : i'.replaceAsked = i.replaceAsked ∨ i'.replaceAsked = ""
  drift : ∀ k ∈ i'.drift, k ∈ i.drift
  thn : i'.op.then = OpPark → i.op.then = OpPark
  pod : ¬ Z i.key → i'.pod = i.pod ∧ i'.podUID = i.podUID

theorem AX.refl (Z : String → Prop) (i : Issue) : AX Z i i :=
  ⟨rfl, rfl, rfl, .inl rfl, fun _ h => h, id, fun _ => ⟨rfl, rfl⟩⟩

theorem AX.trans {Z : String → Prop} {a b c : Issue} (h₁ : AX Z a b) (h₂ : AX Z b c) : AX Z a c where
  key := h₂.key.trans h₁.key
  status := h₂.status.trans h₁.status
  adm := h₂.adm.trans h₁.adm
  ask := by
    rcases h₂.ask with h | h
    · rcases h₁.ask with h' | h'
      · exact .inl (h.trans h')
      · exact .inr (h.trans h')
    · exact .inr h
  drift := fun k hk => h₁.drift k (h₂.drift k hk)
  thn := fun h => h₁.thn (h₂.thn h)
  pod := fun hz => by
    obtain ⟨p1, u1⟩ := h₁.pod hz
    obtain ⟨p2, u2⟩ := h₂.pod (by rw [h₁.key]; exact hz)
    exact ⟨p2.trans p1, u2.trans u1⟩

theorem AX.op {Z : String → Prop} (i : Issue) (o : Op) (h : o.then = OpPark → i.op.then = OpPark) :
    AX Z i { i with op := o } :=
  ⟨rfl, rfl, rfl, .inl rfl, fun _ h => h, h, fun _ => ⟨rfl, rfl⟩⟩

theorem rel2_eq {Z : String → Prop} {c d : Ctx} (h : d.s.issues = c.s.issues) :
    Rel2 (AX Z) c.s.issues d.s.issues := by
  rw [h]; exact Rel2.refl (AX.refl Z) _

theorem st_of_rel2 {Z : String → Prop} {c d : Ctx} (hr : Rel2 (AX Z) c.s.issues d.s.issues) (k : String) :
    d.s.statusOf k = c.s.statusOf k := by
  unfold State.statusOf State.issue?
  rcases find?_rel2 (key := Issue.key) (fun _ _ h => h.key) k hr with ⟨h1, h2⟩ | ⟨i, i', h1, h2, h⟩
  · rw [h1, h2]
  · rw [h1, h2]; simp [h.status]

theorem nd_of_rel2 {Z : String → Prop} {c d : Ctx} (hr : Rel2 (AX Z) c.s.issues d.s.issues)
    (hnd : (c.s.issues.map (·.key)).Nodup) : (d.s.issues.map (·.key)).Nodup := by
  rw [Rel2.map_eq (f := Issue.key) (fun _ _ h => h.key) hr]; exact hnd

/-! ## `SF`: what every function but a plan event's handler does -/

structure SF (Z : String → Prop) (c d : Ctx) : Prop where
  is : Rel2 (AX Z) c.s.issues d.s.issues
  ag : af d = af c
  sk : SK c d

theorem SF.refl (Z : String → Prop) (c : Ctx) : SF Z c c := ⟨Rel2.refl (AX.refl Z) _, rfl, SK.refl c⟩

theorem SF.trans {Z : String → Prop} {c d e : Ctx} (h₁ : SF Z c d) (h₂ : SF Z d e) : SF Z c e :=
  ⟨Rel2.trans (R := AX Z) (fun _ _ _ h h' => AX.trans h h') h₁.is h₂.is, h₂.ag.trans h₁.ag, h₁.sk.trans h₂.sk⟩

theorem SF.nd {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (hnd : (c.s.issues.map (·.key)).Nodup) :
    (d.s.issues.map (·.key)).Nodup := nd_of_rel2 h.is hnd

theorem SF.nda {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (hnd : ND c) : ND d := by
  unfold ND; rw [keys_of_av (agents_of_af h.ag)]; exact hnd

/-- A function that keeps `pf` and relates each issue by `AX`. -/
theorem SF.ax {Z : String → Prop} {c d d' : Ctx} (h : SF Z c d) (hr : Rel2 (AX Z) d.s.issues d'.s.issues)
    (hp : pf d' = pf d) : SF Z c d' :=
  h.trans ⟨hr, af_of_pf hp, SK.of_pf (st_of_rel2 hr) hp⟩

/-- A function that keeps `pf` and every issue. -/
theorem SF.pf {Z : String → Prop} {c d d' : Ctx} (h : SF Z c d) (hr : rf d' = rf d) (hp : pf d' = pf d) :
    SF Z c d' :=
  h.ax (rel2_eq (rf_issues hr)) hp

theorem SF.emitN {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (x : Effect) (hx : isRS x = false) :
    SF Z c (d.emit_ x) :=
  h.ax (rel2_eq rfl) (pf_emit_ d x hx)

theorem SF.modIssue {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k : String) (f : Issue → Issue)
    (hf : ∀ i ∈ d.s.issues, i.key = k → AX Z i (f i)) : SF Z c (d.modIssue k f) :=
  h.ax (rel2_modIssue (AX.refl Z) d k f hf) rfl

theorem SF.modOp {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k : String) (f : Op → Op)
    (hf : ∀ o, (f o).then = OpPark → o.then = OpPark) : SF Z c (d.modOp k f) :=
  h.modIssue k _ (by intro i _ _; exact AX.op i _ (hf i.op))

theorem SF.emitStop {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (a : Agent) (ha : a ∈ d.s.agents) (x : Effect)
    (hag : x.stopSession.agent = a.key) (hrel : x.stopSession.release = true → (d.s.issueOf a).status = Closed) :
    SF Z c (d.emit_ x) :=
  h.trans ⟨rel2_eq rfl, rfl, SK.emitStop d a ha x hag hrel⟩

theorem SF.modAgent {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k : String) (f : Agent → Agent)
    (hf : ∀ a, (f a).key = a.key ∧ (f a).issue = a.issue ∧ (f a).wants = a.wants ∧ (f a).taskStopped = a.taskStopped) :
    SF Z c (d.modAgent k f) :=
  SF.pf h rfl (pf_modAgent d k f hf)

theorem SF.chargeLaunch {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k w : String) :
    SF Z c (d.chargeLaunch k w) :=
  SF.pf h (Ctx.rf_chargeLaunch d k w) (pf_chargeLaunch d k w)

theorem SF.removeHold {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k : String) (n : Int64) :
    SF Z c (d.removeHold k n) :=
  SF.pf h (Ctx.rf_removeHold d k n) (pf_removeHold d k n)

theorem SF.stop {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k w : String) : SF Z c (d.stop k w) := by
  unfold Ctx.stop
  split
  · exact h
  · rename_i a ha
    simp only [Ctx.emit_eq]
    exact SF.emitN (SF.removeHold (SF.modAgent (SF.emitStop h a (State.agent?_mem ha).1 _ (by rfl)
      (by intro h; simpa using h)) _ _ (by intro b; exact ⟨rfl, rfl, rfl, rfl⟩)) _ _) _ (by simp)

theorem SF.emitPhase {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k : String) : SF Z c (d.emitPhase k) := by
  refine h.ax ?_ (pf_emitPhase d k)
  rw [Ctx.emitPhase_eq]
  split
  · exact Rel2.refl (AX.refl Z) _
  · split
    · exact Rel2.refl (AX.refl Z) _
    · exact rel2_modIssue (AX.refl Z) (d.emit_ _) k _ fun i _ _ => AX.op i _ id

theorem SF.endParkEarly {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k : String) :
    SF Z c (d.endParkEarly k) := by
  unfold Ctx.endParkEarly
  split
  · exact h
  · dsimp only
    split
    · exact SF.emitPhase (SF.modOp h k _ (by intro _ h; exact h)) k
    · split
      · exact SF.modOp (SF.emitN h _ (by simp)) k _ (by intro _ h; simp at h)
      · exact SF.modOp h k _ (by intro _ h; simp at h)

theorem SF.failedTry {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k : String) : SF Z c (d.failedTry k) := by
  unfold Ctx.failedTry
  exact SF.modOp h k _ (by intro _ h; exact h)

theorem SF.tellSave {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k w : String) : SF Z c (d.tellSave k w) := by
  unfold Ctx.tellSave
  split
  · exact h
  · split
    · exact h
    · dsimp only
      exact SF.emitN (SF.modOp h k _ (by intro _ h; exact h)) _ (by simp)

theorem SF.tellUnsaved {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k w : String) :
    SF Z c (d.tellUnsaved k w) := by
  unfold Ctx.tellUnsaved
  split
  · exact h
  · split
    · exact h
    · dsimp only
      exact SF.emitN (SF.modOp h k _ (by intro _ h; exact h)) _ (by simp)

theorem SF.setAgents {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (g : Agent → Agent)
    (hg : ∀ a, (g a).key = a.key ∧ (g a).issue = a.issue ∧ (g a).wants = a.wants ∧ (g a).taskStopped = a.taskStopped) :
    SF Z c (d.setS { d.s with agents := d.s.agents.map g }) :=
  SF.pf h (rf_setS _ _ rfl) (pf_setS_agents d g hg)

/-- What `setPod` makes of the issue it names. -/
def podSet (p u v : String) (b : Bool) (i : Issue) : Issue :=
  { i with pod := p, podUID := u, volume := v, drift := if b then [] else i.drift }

theorem SF.setPod {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k p u v : String) (hz : Z k) :
    SF Z c (d.setPod k p u v) := by
  have hf : ∀ (b : Bool), ∀ i ∈ d.s.issues, i.key = k → AX Z i (podSet p u v b i) := fun b i _ hk =>
    ⟨rfl, rfl, rfl, .inl rfl, fun x hx => by cases b <;> simp_all [podSet], id, fun h => absurd (hk ▸ hz) h⟩
  unfold Ctx.setPod
  split
  · exact h
  · dsimp only
    split
    · exact h.modIssue k _ (hf _)
    · exact SF.setAgents (h.modIssue k _ (hf _)) _ (by intro a; (try split) <;> exact ⟨rfl, rfl, rfl, rfl⟩)

theorem SF.movedTo {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k : String) (t : Target) (hz : Z k) :
    SF Z c (d.movedTo k t) :=
  SF.modOp (h.setPod k _ _ _ hz) k _ (by intro _ h; exact h)

theorem SF.recapture {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k : String) (t : Target) (hz : Z k) :
    SF Z c (d.recapture k t) := by
  unfold Ctx.recapture
  dsimp only
  have h1 := h.movedTo k t hz
  split
  · exact SF.modOp h1 k _ (by intro _ h; exact h)
  · split
    · exact SF.modOp ((h1.failedTry k).tellSave k _) k _ (by intro _ h; exact h)
    · have h2 := (SF.modOp h1 k (fun o => { o with target := t, phase := PhaseReleasing })
        (by intro _ h; exact h)).emitPhase k
      split
      · exact h2.tellUnsaved k _
      · exact h2

theorem SF.foldl {Z : String → Prop} {β : Type} {c : Ctx} (g : Ctx → β → Ctx)
    (h : ∀ d b, SF Z c d → SF Z c (g d b)) : ∀ (xs : List β) (d : Ctx), SF Z c d → SF Z c (xs.foldl g d)
  | [], _, hd => hd
  | x :: xs, d, hd => SF.foldl g h xs (g d x) (h d x hd)

/-! ### The functions that stop a session -/

theorem SF.failAgent {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k w t : String) :
    SF Z c (d.failAgent k w t) := by
  unfold Ctx.failAgent
  dsimp only
  have h1 : SF Z c ((d.modAgent k fun a => { a with failure := w, failureText := t }).tellFailed k w) :=
    SF.pf h (by simp) (by simp)
  split
  · exact h1
  · split
    · exact h1.stop _ _
    · exact SF.pf h1 (by simp) (by simp)

theorem SF.stopAsked {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (ev : Asked) : SF Z c (d.stopAsked ev) := by
  unfold Ctx.stopAsked
  split
  · split
    · exact h.stop _ _
    · exact h
  · exact h

theorem SF.registered {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (ev : Registered) :
    SF Z c (d.registered ev) := by
  unfold Ctx.registered
  split
  · exact h
  · dsimp only
    split
    · exact h
    · split
      · exact (h.stop _ _).chargeLaunch _ _
      · exact SF.pf h (by simp) (by simp)

theorem SF.registerRefused {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (ev : RegisterRefused) :
    SF Z c (d.registerRefused ev) := by
  unfold Ctx.registerRefused
  split
  · exact h
  · repeat' split
    all_goals first
      | exact h
      | exact SF.modAgent (h.stop _ _) _ _ (by intro b; exact ⟨rfl, rfl, rfl, rfl⟩)
      | exact h.failAgent _ _ _

theorem SF.stale {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (ev : Stale) : SF Z c (d.stale ev) := by
  unfold Ctx.stale
  split
  · exact h
  · repeat' split
    all_goals first
      | exact h
      | exact SF.modAgent (h.stop _ _) _ _ (by intro b; exact ⟨rfl, rfl, rfl, rfl⟩)
      | exact SF.pf h (by simp; done) (by simp; done)

theorem SF.fail {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (ev : Fail) : SF Z c (d.fail ev) := by
  unfold Ctx.fail
  split
  · split
    · exact h.failAgent _ _ _
    · exact h
  · exact h

theorem SF.startRefused {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (ev : StartRefused) :
    SF Z c (d.startRefused ev) := by
  unfold Ctx.startRefused
  split
  · exact h
  · dsimp only
    split
    · exact h
    · repeat' split
      all_goals first
        | exact (SF.pf h (by simp; done) (by simp; done)).failAgent _ _ _
        | exact SF.pf h (by simp; done) (by simp; done)

theorem SF.registrationDue {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k : String) :
    SF Z c (d.registrationDue k) := by
  unfold Ctx.registrationDue
  split
  · exact h
  · dsimp only
    split
    · exact h
    · exact SF.modAgent ((h.stop _ _).chargeLaunch _ _) _ _
        (by intro b; (try split) <;> exact ⟨rfl, rfl, rfl, rfl⟩)

theorem SF.restopDue {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k : String) : SF Z c (d.restopDue k) := by
  unfold Ctx.restopDue
  split
  · exact h
  · rename_i a ha
    split
    · exact h
    · simp only [Ctx.emit_eq]
      exact SF.modAgent (SF.emitStop h a (State.agent?_mem ha).1 _ (by rfl) (by intro h; simpa using h)) _ _
        (by intro b; exact ⟨rfl, rfl, rfl, rfl⟩)

theorem SF.agentRule {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k : String) : SF Z c (d.agentRule k) := by
  unfold Ctx.agentRule
  split
  · exact h
  · dsimp only
    repeat' split
    all_goals first
      | exact h
      | exact h.stop _ _
      | exact SF.modAgent (h.stop _ _) _ _ (by intro b; exact ⟨rfl, rfl, rfl, rfl⟩)
      | exact SF.pf h (by simp; done) (by simp; done)

theorem SF.opStep {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k : String) : SF Z c (d.opStep k) := by
  unfold Ctx.opStep
  split
  · exact h
  · rename_i is _
    dsimp only
    generalize (if is.op.kind == OpPark then "backlog" else "pod replacement") = why
    have hfold : ∀ (xs : List String) (d' : Ctx), SF Z c d' → SF Z c (xs.foldl (fun c j =>
        match c.s.agent? j with
        | some a => if a.issue == k && live a.proc then c.stop j why else c
        | none => c) d') := by
      intro xs
      induction xs with
      | nil => intro d' h'; exact h'
      | cons j js ih =>
        intro d' h'
        apply ih
        dsimp only
        split
        · split
          · exact h'.stop _ _
          · exact h'
        · exact h'
    repeat' split
    all_goals first
      | exact h
      | exact SF.emitPhase (SF.modOp h _ _ (by intro _ h; exact h)) _
      | exact SF.emitPhase h _
      | exact SF.endParkEarly h _
      | exact SF.emitPhase (SF.modOp (hfold _ _ h) _ _ (by intro _ h; exact h)) _
      | exact hfold _ _ h

theorem SF.openReplacements {Z : String → Prop} {c d : Ctx} (h : SF Z c d) : SF Z c d.openReplacements := by
  unfold Ctx.openReplacements
  refine foldl_inv (P := SF Z c) (fun d' k h' => ?_) _ d h
  try dsimp only
  split
  · exact h'
  · split
    · exact h'
    · simp only [Ctx.replaceGate_eq]
      have h1 : SF Z c d'.replaceGateC := SF.pf h' (Ctx.rf_replaceGateC d') (pf_replaceGateC d')
      split
      · exact h1
      · exact SF.modIssue h1 _ _ (by
          intro i _ _
          exact ⟨rfl, rfl, rfl, .inr rfl, fun _ h => h, fun h => by simp at h, fun _ => ⟨rfl, rfl⟩⟩)

theorem SF.reconcile {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (hnd : ND c) : SF Z c d.reconcile := by
  unfold Ctx.reconcile
  dsimp only
  have h1 := foldl_inv (P := SF Z c) (fun d' k h' => SF.opStep h' k) (d.s.issues.map (·.key)) d h
  generalize (d.s.issues.map (·.key)).foldl Ctx.opStep d = d1 at h1 ⊢
  have h2 := SF.openReplacements h1
  generalize d1.openReplacements = d2 at h2 ⊢
  have h3 := foldl_inv (P := SF Z c) (g := fun c k => (c.markOwed k).agentRule k)
    (fun d' k h' => SF.agentRule (SF.pf h' (Ctx.rf_markOwed d' k) (pf_markOwed d' k)) k) (d2.s.agents.map (·.key)) d2 h2
  generalize (d2.s.agents.map (·.key)).foldl (fun c k => (c.markOwed k).agentRule k) d2 = d3 at h3 ⊢
  exact SF.pf (SF.pf h3 (by simp) (pf_line d3 (h3.nda hnd))) (by simp) (by simp)

theorem SF.settle {Z : String → Prop} : ∀ (n : Nat) {c d : Ctx}, SF Z c d → ND c → SF Z c (Ctx.settle n d)
  | 0, _, _, h, _ => h
  | n + 1, c, d, h, hnd => by
    unfold Ctx.settle
    dsimp only
    split
    · exact SF.reconcile h hnd
    · exact SF.settle n (SF.reconcile h hnd) hnd

theorem SF.expire {Z : String → Prop} (c : Ctx) : SF Z c c.expire := by
  unfold Ctx.expire
  dsimp only
  refine foldl_inv (P := SF Z c) (fun d x h => ?_) _ c (SF.refl Z c)
  split
  · exact h.registrationDue _
  · split
    · exact h.restopDue _
    · exact SF.pf h (by simp) (by simp)

/-! ### The results of an operation's effects, which may move the operation's pod -/

/-- `Z` names only issues with an operation. -/
def OpZ (c : Ctx) (Z : String → Prop) : Prop := ∀ k, Z k → ∃ i ∈ c.s.issues, i.key = k ∧ i.op.kind ≠ OpNone

theorem opZ_of {c : Ctx} {is : Issue} (hinv : Inv c.s) (hmem : is ∈ c.s.issues) (hph : is.op.phase ≠ PhaseNone) :
    OpZ c (· = is.key) := fun k hk => ⟨is, hmem, hk.symm, by
  rcases (hinv.2 is hmem).kind_of_phase hph with h | h <;> rw [h] <;> decide⟩

theorem opZ_none (c : Ctx) : OpZ c (fun _ => False) := fun _ h => h.elim

theorem SF.frozen (c : Ctx) (ev : Frozen) (hinv : Inv c.s) : ∃ Z, OpZ c Z ∧ SF Z c (c.frozen ev) := by
  unfold Ctx.frozen
  split
  · exact ⟨_, opZ_none c, SF.refl _ c⟩
  · rename_i is hop
    obtain ⟨hmem, hph⟩ := State.opOf_spec hop
    refine ⟨_, opZ_of hinv hmem (by rw [hph]; decide), ?_⟩
    dsimp only
    have h1 := SF.modOp (SF.refl (· = is.key) c) is.key (fun o => { o with effect := 0 }) (by intro _ h; exact h)
    split
    · split
      · exact (h1.movedTo _ _ rfl).endParkEarly _
      · exact (SF.modOp h1 _ _ (by intro _ h; exact h)).endParkEarly _
    · split
      · exact h1.recapture _ _ rfl
      · split
        · exact (SF.modOp h1 _ _ (by intro _ h; exact h)).emitPhase _
        · exact (SF.modOp h1 _ _ (by intro _ h; exact h)).failedTry _

theorem SF.thawed (c : Ctx) (ev : Thawed) (hinv : Inv c.s) : ∃ Z, OpZ c Z ∧ SF Z c (c.thawed ev) := by
  unfold Ctx.thawed
  split
  · exact ⟨_, opZ_none c, SF.refl _ c⟩
  · rename_i is hop
    obtain ⟨hmem, hph⟩ := State.opOf_spec hop
    refine ⟨_, opZ_of hinv hmem (by rw [hph]; decide), ?_⟩
    dsimp only
    have h1 := SF.modOp (SF.refl (· = is.key) c) is.key (fun o => { o with frozen := false, effect := 0 })
      (by intro _ h; exact h)
    split
    · split
      · exact (h1.movedTo _ _ rfl).endParkEarly _
      · exact h1.endParkEarly _
    · split
      · exact h1.recapture _ _ rfl
      · exact SF.modOp h1 _ _ (by intro _ h; exact h)

theorem SF.thawTell {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (k w : String) (b1 b2 : Bool) :
    SF Z c (if b2 = true then
        ((if b1 = true then d.tellUnsaved k w else d).modOp k fun o => { o with phase := PhaseThawing }).emitPhase k
      else if b1 = true then d.tellUnsaved k w else d) := by
  cases b1 <;> cases b2 <;> simp only [Bool.false_eq_true, ↓reduceIte]
  · exact h
  · exact (SF.modOp h _ _ (by intro _ h; exact h)).emitPhase _
  · exact h.tellUnsaved _ _
  · exact (SF.modOp (h.tellUnsaved _ _) _ _ (by intro _ h; exact h)).emitPhase _

theorem SF.saved (c : Ctx) (ev : Saved) (hinv : Inv c.s) : ∃ Z, OpZ c Z ∧ SF Z c (c.saved ev) := by
  unfold Ctx.saved
  split
  · exact ⟨_, opZ_none c, SF.refl _ c⟩
  · rename_i is hop
    obtain ⟨hmem, hph⟩ := State.opOf_spec hop
    refine ⟨_, opZ_of hinv hmem (by rw [hph]; decide), ?_⟩
    dsimp only
    have h1 := SF.modOp (SF.refl (· = is.key) c) is.key (fun o => { o with effect := 0 }) (by intro _ h; exact h)
    split
    · split
      · exact (h1.movedTo _ _ rfl).endParkEarly _
      · exact h1.endParkEarly _
    · split
      · exact h1.recapture _ _ rfl
      · split
        · have h2 := SF.modOp h1 is.key (fun o => { o with
            manifest := sortBy copyLt ev.manifest, attempts := 0, cause := "",
            phase := if o.final then PhaseReleasing else PhaseStopping }) (by intro _ h; exact h)
          split
          · exact h2.emitPhase _
          · exact h2
        · exact SF.thawTell (((SF.modOp h1 is.key (fun o => { o with cause := ev.cause })
            (by intro _ h; exact h)).failedTry is.key).tellSave is.key ev.cause) _ _ _ _

theorem SF.released (c : Ctx) (ev : Released) (hinv : Inv c.s) : ∃ Z, OpZ c Z ∧ SF Z c (c.released ev) := by
  unfold Ctx.released
  split
  · exact ⟨_, opZ_none c, SF.refl _ c⟩
  · rename_i is hop
    obtain ⟨hmem, hph⟩ := State.opOf_spec hop
    refine ⟨_, opZ_of hinv hmem (by rw [hph]; decide), ?_⟩
    dsimp only
    have h1 := SF.modOp (SF.refl (· = is.key) c) is.key (fun o => { o with effect := 0 }) (by intro _ h; exact h)
    split
    · have h2 := SF.modIssue h1 is.key (fun i => { i with
          pod := "", podUID := "", volume := "", drift := [], op := { i.op with frozen := false } })
        (by intro i _ hk; exact ⟨rfl, rfl, rfl, .inl rfl, fun _ h => by simp at h, id, fun h => absurd hk h⟩)
      split
      · exact (SF.modOp h2 _ _ (by intro _ h; exact h)).emitPhase _
      · repeat' split
        all_goals first
          | exact (SF.modOp (SF.emitN h2 _ (by simp)) _ _ (by intro _ h; exact h)).emitPhase _
          | exact (SF.modOp h2 _ _ (by intro _ h; exact h)).emitPhase _
          | exact SF.modOp (SF.emitN h2 _ (by simp)) _ _ (by intro _ h; exact h)
          | exact SF.modOp h2 _ _ (by intro _ h; exact h)
    · split
      · split
        · exact (h1.movedTo _ _ rfl).endParkEarly _
        · exact h1.endParkEarly _
      · split
        · exact h1.recapture _ _ rfl
        · split
          · exact (SF.modOp h1 _ _ (by intro _ h; exact h)).emitPhase _
          · exact h1.failedTry _

theorem SF.restored (c : Ctx) (ev : Restored) (hinv : Inv c.s) : ∃ Z, OpZ c Z ∧ SF Z c (c.restored ev) := by
  unfold Ctx.restored
  split
  · exact ⟨_, opZ_none c, SF.refl _ c⟩
  · rename_i is hop
    obtain ⟨hmem, hph⟩ := State.opOf_spec hop
    refine ⟨_, opZ_of hinv hmem (by rw [hph]; decide), ?_⟩
    dsimp only
    have h1 := SF.modOp (SF.refl (· = is.key) c) is.key (fun o => { o with effect := 0 }) (by intro _ h; exact h)
    split
    · exact h1.failedTry _
    · exact (SF.modOp (SF.modIssue (h1.setPod _ _ _ _ rfl) _ _ (by
        intro i _ _
        exact ⟨rfl, rfl, rfl, .inl rfl, fun _ h => by simp at h, id, fun _ => ⟨rfl, rfl⟩⟩)) _ _
        (by intro _ h; exact h)).emitPhase _

theorem SF.dropped {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (id : Core.EffectID) : SF Z c (d.dropped id) := by
  unfold Ctx.dropped
  split
  · exact h
  · rename_i is _
    dsimp only
    split
    · exact SF.modIssue h _ _ (by intro i _ _; exact AX.op i _ fun h => by simp at h)
    · have h1 := SF.modIssue h is.key (fun i => { i with op := {} })
        (by intro i _ _; exact AX.op i _ fun h => by simp at h)
      split
      · exact SF.emitN h1 _ (by simp)
      · exact h1

theorem SF.releaseKept {Z : String → Prop} {c d : Ctx} (h : SF Z c d) (ev : ReleaseKept) :
    SF Z c (d.releaseKept ev) := by
  unfold Ctx.releaseKept
  split
  · exact h
  · split
    · exact h
    · exact ((SF.modOp h _ _ (by intro _ h; exact h)).emitPhase _).tellUnsaved _ _

theorem SF.result (c : Ctx) (e : Event) (hinv : Inv c.s) : ∃ Z, OpZ c Z ∧ SF Z c (c.result e) := by
  unfold Ctx.result
  dsimp only
  simp only [Ctx.takePending_eq]
  generalize hid : (if e.kind == EventSpawned then e.spawned.effect else _) = id
  have hi : (c.takePendingC id).s.issues = c.s.issues := rf_issues (Ctx.rf_takePendingC c id)
  have hinv' : Inv (c.takePendingC id).s := by unfold Inv; rw [hi]; exact hinv
  have h0 : ∀ Z, SF Z c (c.takePendingC id) := fun Z => SF.pf (SF.refl Z c) (by simp) (by simp)
  have lift : ∀ {d : Ctx}, (∃ Z, OpZ (c.takePendingC id) Z ∧ SF Z (c.takePendingC id) d) →
      ∃ Z, OpZ c Z ∧ SF Z c d := fun ⟨Z, hZ, h⟩ =>
    ⟨Z, fun k hk => by rw [← hi]; exact hZ k hk, (h0 Z).trans h⟩
  have triv : ∀ {d : Ctx}, SF (fun _ => False) (c.takePendingC id) d → ∃ Z, OpZ c Z ∧ SF Z c d :=
    fun h => lift ⟨_, opZ_none _, h⟩
  split
  · exact triv (SF.refl _ _)
  · split
    · exact triv (SF.pf (SF.refl _ _) (by simp) (by simp))
    · split
      · exact triv ((SF.refl _ _).startRefused _)
      · split
        · exact triv (SF.pf (SF.refl _ _) (by simp) (by simp))
        · split
          · exact lift (SF.frozen _ _ hinv')
          · split
            · exact lift (SF.thawed _ _ hinv')
            · split
              · exact lift (SF.saved _ _ hinv')
              · split
                · exact lift (SF.released _ _ hinv')
                · split
                  · exact lift (SF.restored _ _ hinv')
                  · split
                    · exact triv ((SF.refl _ _).dropped _)
                    · exact triv (SF.refl _ _)

end PlanT

end Sessions
