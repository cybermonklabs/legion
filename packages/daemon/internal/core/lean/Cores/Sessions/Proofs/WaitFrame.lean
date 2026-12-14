import Cores.Sessions.Proofs.Issues

/-!
# Frame lemmas for the declared waits

`wq c` is what the waits' obligations read of a step under way: the waits, the episode counter, the
time, the `open`, `close` and `moot` effects emitted so far, each agent's key and issue, and each
issue's key and owners. Every function below other than the waits' own, `desired`, the issue
facts and the pod facts keeps it; `grant` keeps it while agent keys are distinct.
-/

namespace Sessions

def isW (x : Effect) : Bool := x.kind == EffectOpen || x.kind == EffectClose || x.kind == EffectMoot

def agIss (s : State) : List (String × String) := s.agents.map fun a => (a.key, a.issue)
def isOwn (s : State) : List (String × List String) := s.issues.map fun i => (i.key, i.owners)

def wq (c : Ctx) := (c.s.waits, c.s.lastEpisode, c.s.now, c.out.filter isW, agIss c.s, isOwn c.s)

theorem map_map_self {α β : Type} {f : α → β} {g : α → α} (h : ∀ a, f (g a) = f a) :
    ∀ l : List α, (l.map g).map f = l.map f
  | [] => rfl
  | a :: l => by simp [h a, map_map_self h l]

@[simp] theorem Agent.key_ite (p : Prop) [Decidable p] (a b : Agent) :
    (if p then a else b).key = if p then a.key else b.key := by split <;> rfl
@[simp] theorem Agent.issue_ite (p : Prop) [Decidable p] (a b : Agent) :
    (if p then a else b).issue = if p then a.issue else b.issue := by split <;> rfl
@[simp] theorem Issue.key_ite (p : Prop) [Decidable p] (a b : Issue) :
    (if p then a else b).key = if p then a.key else b.key := by split <;> rfl
@[simp] theorem Issue.owners_ite (p : Prop) [Decidable p] (a b : Issue) :
    (if p then a else b).owners = if p then a.owners else b.owners := by split <;> rfl
@[simp] theorem askReplace_key (a : Agent) (w y : String) : (askReplace a w y).key = a.key := by
  unfold askReplace; split <;> rfl
@[simp] theorem askReplace_issue (a : Agent) (w y : String) : (askReplace a w y).issue = a.issue := by
  unfold askReplace; split <;> rfl

theorem wq_emit_ (c : Ctx) (e : Effect) (h : isW e = false) : wq (c.emit_ e) = wq c := by
  simp only [wq, Ctx.emit__out, Ctx.emit__s, List.filter_append]
  have : isW { e with id := c.s.lastEffect + 1 } = false := h
  simp [this, agIss, isOwn]

theorem wq_setS (c : Ctx) (s : State) (h1 : s.waits = c.s.waits) (h2 : s.lastEpisode = c.s.lastEpisode)
    (h3 : s.now = c.s.now) (h4 : agIss s = agIss c.s) (h5 : isOwn s = isOwn c.s) : wq (c.setS s) = wq c := by
  simp [wq, h1, h2, h3, h4, h5]

theorem wq_setS_plain (c : Ctx) (s : State) (h1 : s.waits = c.s.waits) (h2 : s.lastEpisode = c.s.lastEpisode)
    (h3 : s.now = c.s.now) (h4 : s.agents = c.s.agents) (h5 : s.issues = c.s.issues) : wq (c.setS s) = wq c :=
  wq_setS c s h1 h2 h3 (by simp [agIss, h4]) (by simp [isOwn, h5])

theorem wq_setS_agents (c : Ctx) (g : Agent → Agent) (hg : ∀ a, (g a).key = a.key ∧ (g a).issue = a.issue) :
    wq (c.setS { c.s with agents := c.s.agents.map g }) = wq c := by
  refine wq_setS _ _ rfl rfl rfl ?_ rfl
  simp only [agIss]
  exact map_map_self (fun a => by simp [(hg a).1, (hg a).2]) _

theorem wq_modAgent (c : Ctx) (k : String) (f : Agent → Agent) (hf : ∀ a, (f a).key = a.key ∧ (f a).issue = a.issue) :
    wq (c.modAgent k f) = wq c := by
  unfold Ctx.modAgent
  refine wq_setS _ _ rfl rfl rfl ?_ rfl
  simp only [agIss]
  apply map_map_self
  intro a; split
  · simp [(hf a).1, (hf a).2]
  · rfl

theorem wq_modIssue (c : Ctx) (k : String) (f : Issue → Issue) (hf : ∀ i, (f i).key = i.key ∧ (f i).owners = i.owners) :
    wq (c.modIssue k f) = wq c := by
  unfold Ctx.modIssue
  refine wq_setS _ _ rfl rfl rfl rfl ?_
  simp only [isOwn]
  apply map_map_self
  intro i; split
  · simp [(hf i).1, (hf i).2]
  · rfl

theorem wq_modOp (c : Ctx) (k : String) (f : Op → Op) : wq (c.modOp k f) = wq c :=
  wq_modIssue c k _ fun _ => ⟨rfl, rfl⟩

theorem wq_ite (p : Prop) [Decidable p] (a b : Ctx) : wq (if p then a else b) = if p then wq a else wq b := by
  split <;> rfl

theorem wq_foldl {β : Type} (g : Ctx → β → Ctx) (h : ∀ c b, wq (g c b) = wq c) :
    ∀ (xs : List β) (c : Ctx), wq (xs.foldl g c) = wq c
  | [], _ => rfl
  | x :: xs, c => by rw [List.foldl_cons, wq_foldl g h xs, h]

attribute [local simp] wq_emit_ wq_setS_plain wq_setS_agents wq_modAgent wq_modIssue wq_modOp wq_ite isW

@[simp] theorem Ctx.wq_removeHold (c : Ctx) k n : wq (c.removeHold k n) = wq c := by unfold Ctx.removeHold; frame
@[simp] theorem Ctx.wq_tellFailed (c : Ctx) k w : wq (c.tellFailed k w) = wq c := by unfold Ctx.tellFailed; frame
@[simp] theorem Ctx.wq_stop (c : Ctx) k w : wq (c.stop k w) = wq c := by unfold Ctx.stop; frame
@[simp] theorem Ctx.wq_settleDown (c : Ctx) k : wq (c.settleDown k) = wq c := by unfold Ctx.settleDown; frame
@[simp] theorem Ctx.wq_chargeLaunch (c : Ctx) k w : wq (c.chargeLaunch k w) = wq c := by
  unfold Ctx.chargeLaunch; frame
@[simp] theorem Ctx.wq_failAgent (c : Ctx) k w t : wq (c.failAgent k w t) = wq c := by unfold Ctx.failAgent; frame
@[simp] theorem Ctx.wq_need (c : Ctx) ev b : wq (c.need ev b) = wq c := by unfold Ctx.need; frame
@[simp] theorem Ctx.wq_retry (c : Ctx) ev : wq (c.retry ev) = wq c := by unfold Ctx.retry; frame
@[simp] theorem Ctx.wq_forget (c : Ctx) ev : wq (c.forget ev) = wq c := by unfold Ctx.forget; frame
@[simp] theorem Ctx.wq_stopAsked (c : Ctx) ev : wq (c.stopAsked ev) = wq c := by unfold Ctx.stopAsked; frame
@[simp] theorem Ctx.wq_modHold (c : Ctx) k n f : wq (c.modHold k n f) = wq c := by unfold Ctx.modHold; frame
@[simp] theorem Ctx.wq_spawned (c : Ctx) ev : wq (c.spawned ev) = wq c := by unfold Ctx.spawned; frame
@[simp] theorem Ctx.wq_startRefused (c : Ctx) ev : wq (c.startRefused ev) = wq c := by
  unfold Ctx.startRefused; frame
@[simp] theorem Ctx.wq_registered (c : Ctx) ev : wq (c.registered ev) = wq c := by unfold Ctx.registered; frame
@[simp] theorem Ctx.wq_registerRefused (c : Ctx) ev : wq (c.registerRefused ev) = wq c := by
  unfold Ctx.registerRefused; frame
@[simp] theorem Ctx.wq_ready (c : Ctx) ev : wq (c.ready ev) = wq c := by unfold Ctx.ready; frame
@[simp] theorem Ctx.wq_ended (c : Ctx) ev : wq (c.ended ev) = wq c := by unfold Ctx.ended; frame
@[simp] theorem Ctx.wq_inventory (c : Ctx) ev : wq (c.inventory ev) = wq c := by
  unfold Ctx.inventory
  rw [wq_foldl, wq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.wq_stale (c : Ctx) ev : wq (c.stale ev) = wq c := by unfold Ctx.stale; frame
@[simp] theorem Ctx.wq_stopped (c : Ctx) ev : wq (c.stopped ev) = wq c := by unfold Ctx.stopped; frame
@[simp] theorem Ctx.wq_replace (c : Ctx) ev : wq (c.replace ev) = wq c := by unfold Ctx.replace; frame
@[simp] theorem Ctx.wq_fail (c : Ctx) ev : wq (c.fail ev) = wq c := by unfold Ctx.fail; frame
@[simp] theorem Ctx.wq_progress (c : Ctx) k : wq (c.progress k) = wq c := by unfold Ctx.progress; frame
@[simp] theorem Ctx.wq_work (c : Ctx) k w : wq (c.work k w) = wq c := by unfold Ctx.work; frame
@[simp] theorem Ctx.wq_registrationDue (c : Ctx) k : wq (c.registrationDue k) = wq c := by
  unfold Ctx.registrationDue; frame
@[simp] theorem Ctx.wq_restopDue (c : Ctx) k : wq (c.restopDue k) = wq c := by unfold Ctx.restopDue; frame
@[simp] theorem Ctx.wq_holdDue (c : Ctx) k : wq (c.holdDue k) = wq c := by unfold Ctx.holdDue; frame
@[simp] theorem Ctx.wq_takePendingC (c : Ctx) id : wq (c.takePendingC id) = wq c := by
  unfold Ctx.takePendingC Ctx.takePending; frame
@[simp] theorem Ctx.wq_begin (c : Ctx) id : wq (c.begin id) = wq c := by unfold Ctx.begin; frame
@[simp] theorem Ctx.wq_cancelC (c : Ctx) id : wq (c.cancelC id) = wq c := by unfold Ctx.cancelC Ctx.cancel; frame
@[simp] theorem Ctx.wq_markOwed (c : Ctx) k : wq (c.markOwed k) = wq c := by unfold Ctx.markOwed; frame
@[simp] theorem Ctx.wq_agentRule (c : Ctx) k : wq (c.agentRule k) = wq c := by unfold Ctx.agentRule; frame
@[simp] theorem Ctx.wq_tellFacts (c : Ctx) : wq c.tellFacts = wq c := by
  unfold Ctx.tellFacts
  rw [wq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.wq_updateAlarm (c : Ctx) : wq c.updateAlarm = wq c := by unfold Ctx.updateAlarm; frame
@[simp] theorem Ctx.wq_expire (c : Ctx) : wq c.expire = wq c := by
  unfold Ctx.expire
  dsimp only
  rw [wq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.wq_replaceGateC (c : Ctx) : wq c.replaceGateC = wq c := by
  unfold Ctx.replaceGateC Ctx.replaceGate; frame

theorem phaseEffect_isW {is : Issue} {e : Effect} (h : phaseEffect is = some e) : isW e = false := by
  revert h
  unfold phaseEffect
  dsimp only
  repeat' split
  all_goals intro h
  all_goals first
    | (simp at h; done)
    | (cases h; simp)

@[simp] theorem Ctx.wq_emitPhase (c : Ctx) k : wq (c.emitPhase k) = wq c := by
  rw [Ctx.emitPhase_eq]
  split
  · rfl
  · split
    · rfl
    · rename_i he
      rw [wq_modOp, wq_emit_ _ _ (phaseEffect_isW he)]

@[simp] theorem Ctx.wq_endParkEarly (c : Ctx) k : wq (c.endParkEarly k) = wq c := by unfold Ctx.endParkEarly; frame
@[simp] theorem Ctx.wq_failedTry (c : Ctx) k : wq (c.failedTry k) = wq c := by unfold Ctx.failedTry; frame
@[simp] theorem Ctx.wq_admitted (c : Ctx) ev : wq (c.admitted ev) = wq c := by unfold Ctx.admitted; frame
@[simp] theorem Ctx.wq_replacePod (c : Ctx) ev : wq (c.replacePod ev) = wq c := by unfold Ctx.replacePod; frame
@[simp] theorem Ctx.wq_drift (c : Ctx) ev : wq (c.drift ev) = wq c := by unfold Ctx.drift; frame
@[simp] theorem Ctx.wq_setPod (c : Ctx) k p u v : wq (c.setPod k p u v) = wq c := by unfold Ctx.setPod; frame
@[simp] theorem Ctx.wq_tellSave (c : Ctx) k w : wq (c.tellSave k w) = wq c := by unfold Ctx.tellSave; frame
@[simp] theorem Ctx.wq_tellUnsaved (c : Ctx) k w : wq (c.tellUnsaved k w) = wq c := by unfold Ctx.tellUnsaved; frame
@[simp] theorem Ctx.wq_movedTo (c : Ctx) k t : wq (c.movedTo k t) = wq c := by unfold Ctx.movedTo; simp
@[simp] theorem Ctx.wq_recapture (c : Ctx) k t : wq (c.recapture k t) = wq c := by unfold Ctx.recapture; frame
@[simp] theorem Ctx.wq_releaseKept (c : Ctx) ev : wq (c.releaseKept ev) = wq c := by unfold Ctx.releaseKept; frame
@[simp] theorem Ctx.wq_frozen (c : Ctx) ev : wq (c.frozen ev) = wq c := by unfold Ctx.frozen; frame
@[simp] theorem Ctx.wq_thawed (c : Ctx) ev : wq (c.thawed ev) = wq c := by unfold Ctx.thawed; frame
@[simp] theorem Ctx.wq_saved (c : Ctx) ev : wq (c.saved ev) = wq c := by unfold Ctx.saved; frame
@[simp] theorem Ctx.wq_released (c : Ctx) ev : wq (c.released ev) = wq c := by unfold Ctx.released; frame
@[simp] theorem Ctx.wq_restored (c : Ctx) ev : wq (c.restored ev) = wq c := by unfold Ctx.restored; frame
@[simp] theorem Ctx.wq_dropped (c : Ctx) id : wq (c.dropped id) = wq c := by unfold Ctx.dropped; frame
@[simp] theorem Ctx.wq_result (c : Ctx) e : wq (c.result e) = wq c := by unfold Ctx.result; frame
@[simp] theorem Ctx.wq_opStep (c : Ctx) k : wq (c.opStep k) = wq c := by
  unfold Ctx.opStep
  split
  · rfl
  · dsimp only
    repeat' split
    all_goals first
      | rfl
      | (simp; done)
      | (rw [wq_emitPhase, wq_modOp, wq_foldl]
         intro c a; frame)
      | (rw [wq_foldl]
         intro c a; frame)
@[simp] theorem Ctx.wq_openReplacements (c : Ctx) : wq c.openReplacements = wq c := by
  unfold Ctx.openReplacements
  rw [wq_foldl] <;> intro c a <;> frame

theorem State.agent?_mem {s : State} {k : String} {a : Agent} (h : s.agent? k = some a) :
    a ∈ s.agents ∧ a.key = k :=
  ⟨List.mem_of_find?_eq_some h, by simpa using List.find?_some h⟩

theorem State.agent?_unique {s : State} {k : String} {a b : Agent} (hnd : (s.agents.map (·.key)).Nodup)
    (h : s.agent? k = some a) (hb : b ∈ s.agents) (hk : b.key = k) : b = a := by
  have := find?_key (key := Agent.key) hnd hb
  simp only [State.agent?] at h
  rw [hk, h] at this
  exact (Option.some.inj this).symm

theorem map_map_self_mem {α β : Type} {f : α → β} {g : α → α} :
    ∀ (l : List α), (∀ a ∈ l, f (g a) = f a) → (l.map g).map f = l.map f
  | [], _ => rfl
  | a :: l, h => by
    simp only [List.map_cons, h a (List.mem_cons_self ..),
      map_map_self_mem l fun b hb => h b (List.mem_cons_of_mem _ hb)]

theorem wq_setS_agents_mem (c : Ctx) (g : Agent → Agent)
    (hg : ∀ a ∈ c.s.agents, (g a).key = a.key ∧ (g a).issue = a.issue) :
    wq (c.setS { c.s with agents := c.s.agents.map g }) = wq c := by
  refine wq_setS _ _ rfl rfl rfl ?_ rfl
  simp only [agIss]
  exact map_map_self_mem _ fun a ha => by simp [(hg a ha).1, (hg a ha).2]

theorem keys_of_agIss {s s' : State} (h : agIss s' = agIss s) : s'.agents.map (·.key) = s.agents.map (·.key) := by
  have := congrArg (List.map Prod.fst) h
  simpa [agIss, List.map_map, Function.comp_def] using this

theorem keys_of_wq {c c' : Ctx} (h : wq c' = wq c) : c'.s.agents.map (·.key) = c.s.agents.map (·.key) :=
  keys_of_agIss (congrArg (fun p => p.2.2.2.2.1) h)

/-- `grant` rewrites the granted agent in place: its key and issue stay. -/
theorem wq_grant_core (c : Ctx) (k : String) (a0 A : Agent) (hnd : (c.s.agents.map (·.key)).Nodup)
    (hfind : c.s.agent? k = some a0) (hk : A.key = a0.key) (hi : A.issue = a0.issue) :
    wq (c.setS { c.s with agents := c.s.agents.map fun b => if b.key == k then A else b }) = wq c := by
  apply wq_setS_agents_mem
  intro b hb
  split
  · rename_i hbk
    rw [State.agent?_unique hnd hfind hb (by simpa using hbk)]
    exact ⟨hk, hi⟩
  · exact ⟨rfl, rfl⟩

theorem wq_setS_holds (c : Ctx) (hs : List PodHold) : wq (c.setS { c.s with holds := hs }) = wq c :=
  wq_setS_plain _ _ rfl rfl rfl rfl rfl

theorem Ctx.wq_grant (c : Ctx) (k : String) (hnd : (c.s.agents.map (·.key)).Nodup) : wq (c.grant k) = wq c := by
  unfold Ctx.grant
  split
  · rfl
  · rename_i a0 hfind
    extract_lets now a1
    split
    rename_i mode why _
    extract_lets a2 a3 a4 head a5 a6 iss c1
    have h1 : a1.key = a0.key ∧ a1.issue = a0.issue := by
      simp only [a1]
      split
      · split
        · exact ⟨rfl, rfl⟩
        · split <;> exact ⟨rfl, rfl⟩
      · exact ⟨rfl, rfl⟩
    have h2 : a2.key = a1.key ∧ a2.issue = a1.issue := by
      simp only [a2]; cases why <;> exact ⟨rfl, rfl⟩
    have h3 : a3.key = a2.key ∧ a3.issue = a2.issue := by
      simp only [a3]; split <;> exact ⟨rfl, rfl⟩
    have h6 : a6.key = a4.key ∧ a6.issue = a4.issue := by
      simp only [a6]; split <;> exact ⟨rfl, rfl⟩
    simp only [Ctx.emit_eq]
    try dsimp only
    rw [wq_ite, wq_setS_holds, ite_self, wq_modAgent, wq_emit_]
    have hk := h6.1.trans (h3.1.trans (h2.1.trans h1.1))
    have hi := h6.2.trans (h3.2.trans (h2.2.trans h1.2))
    all_goals first
      | (intro a; exact ⟨rfl, rfl⟩)
      | (simp [isW]; done)
      | exact wq_grant_core c k a0 a6 hnd hfind hk hi

theorem wq_foldl2_nd {β : Type} (g : Ctx × Bool → β → Ctx × Bool)
    (h : ∀ cb b, (cb.1.s.agents.map (·.key)).Nodup → wq (g cb b).1 = wq cb.1) :
    ∀ (xs : List β) (cb : Ctx × Bool), (cb.1.s.agents.map (·.key)).Nodup → wq (xs.foldl g cb).1 = wq cb.1
  | [], _, _ => rfl
  | x :: xs, cb, hnd => by
    have h1 := h cb x hnd
    rw [List.foldl_cons, wq_foldl2_nd g h xs _ (by rw [keys_of_wq h1]; exact hnd), h1]

theorem Ctx.wq_line (c : Ctx) (hnd : (c.s.agents.map (·.key)).Nodup) : wq c.line = wq c := by
  unfold Ctx.line
  refine wq_foldl2_nd _ ?_ _ (c, false) hnd
  rintro ⟨c, hb⟩ k hnd
  try dsimp only at hnd ⊢
  split
  · rfl
  · try dsimp only
    repeat' split
    all_goals first
      | rfl
      | (simp [Ctx.wq_grant, hnd]; done)
      | (rw [Ctx.wq_grant] <;> simp_all)

end Sessions
