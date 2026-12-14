import Cores.Sessions.Proofs.Relaunch

/-!
# A waiting agent stays waiting through the deadlines and the event

`pk c` lists each agent's key and whether it waits. The deadlines and the handlers never set an
agent waiting and take no waiting agent out of the line: each change of `proc` they make is guarded
by the agent's own `proc`, so it leaves `pk` as it was. Only `desired` adds an agent, a down one.
-/

namespace Sessions

attribute [local simp] ProcDown ProcWaiting ProcLaunching ProcBooting ProcRegistered ProcReady ProcStopping ProcFailed

def pk (c : Ctx) : List (String × Bool) := c.s.agents.map fun a => (a.key, a.proc == ProcWaiting)

/-- No agent of key `k` waits. -/
def NW (c : Ctx) (k : String) : Prop := (k, true) ∉ pk c

/-- Every agent that waits in `c` waits in `d`. -/
def WP (c d : Ctx) : Prop := ∀ k, (k, true) ∈ pk c → (k, true) ∈ pk d

theorem WP.of_pk {c d : Ctx} (h : pk d = pk c) : WP c d := fun _ hk => h ▸ hk
theorem WP.trans {c d e : Ctx} (h₁ : WP c d) (h₂ : WP d e) : WP c e := fun k hk => h₂ k (h₁ k hk)

theorem pk_agents {c d : Ctx} (h : d.s.agents = c.s.agents) : pk d = pk c := by unfold pk; rw [h]

theorem NW.of_pk {c d : Ctx} {k : String} (h : pk d = pk c) (hn : NW c k) : NW d k := by
  unfold NW; rw [h]; exact hn

theorem NW.of_find {c : Ctx} {k : String} {a0 : Agent} (hnd : (c.s.agents.map (·.key)).Nodup)
    (h : c.s.agent? k = some a0) (hp : a0.proc ≠ ProcWaiting) : NW c k := by
  intro hk
  obtain ⟨a, ha, he⟩ := List.mem_map.1 hk
  simp only [Prod.mk.injEq, beq_iff_eq] at he
  rw [State.agent?_unique hnd h ha he.1] at he
  exact hp he.2

theorem NW.of_mem {c : Ctx} {a0 : Agent} (hnd : (c.s.agents.map (·.key)).Nodup) (ha0 : a0 ∈ c.s.agents)
    (hp : a0.proc ≠ ProcWaiting) : NW c a0.key :=
  NW.of_find hnd (State.agent?_of_mem hnd ha0) hp

theorem NW.proc {c : Ctx} {k : String} (hn : NW c k) {a : Agent} (ha : a ∈ c.s.agents) (hk : a.key = k) :
    a.proc ≠ ProcWaiting := fun hw => hn (List.mem_map.2 ⟨a, ha, by simp [hk, hw]⟩)

theorem pk_modAgent_gen (c : Ctx) (k : String) (f : Agent → Agent)
    (h : ∀ a ∈ c.s.agents, a.key = k → (f a).key = a.key ∧ ((f a).proc == ProcWaiting) = (a.proc == ProcWaiting)) :
    pk (c.modAgent k f) = pk c := by
  unfold pk
  simp only [Ctx.modAgent, Ctx.setS_s, List.map_map]
  apply List.map_congr_left
  intro a ha
  simp only [Function.comp]
  split
  · rename_i hk
    have := h a ha (by simpa using hk)
    rw [this.1, this.2]
  · rfl

theorem pk_modAgent (c : Ctx) (k : String) (f : Agent → Agent)
    (hf : ∀ a, (f a).key = a.key ∧ ((f a).proc == ProcWaiting) = (a.proc == ProcWaiting)) :
    pk (c.modAgent k f) = pk c :=
  pk_modAgent_gen c k f fun a _ _ => hf a

theorem pk_modAgent_NW (c : Ctx) (k : String) (f : Agent → Agent) (hn : NW c k)
    (hf : ∀ a, (f a).key = a.key ∧ (a.proc ≠ ProcWaiting → (f a).proc ≠ ProcWaiting)) :
    pk (c.modAgent k f) = pk c :=
  pk_modAgent_gen c k f fun a ha hk => by
    have h1 := hn.proc ha hk
    refine ⟨(hf a).1, ?_⟩
    rw [beq_false_of_ne ((hf a).2 h1), beq_false_of_ne h1]

theorem pk_ite (p : Prop) [Decidable p] (a b : Ctx) : pk (if p then a else b) = if p then pk a else pk b := by
  split <;> rfl
@[simp] theorem pk_emit_ (c : Ctx) (e : Effect) : pk (c.emit_ e) = pk c := rfl
theorem pk_setS (c : Ctx) (s : State) (h : s.agents = c.s.agents) : pk (c.setS s) = pk c := pk_agents h
@[simp] theorem pk_modIssue (c : Ctx) k f : pk (c.modIssue k f) = pk c := rfl
@[simp] theorem pk_modOp (c : Ctx) k f : pk (c.modOp k f) = pk c := rfl
theorem pk_foldl {β : Type} (g : Ctx → β → Ctx) (h : ∀ c b, pk (g c b) = pk c) :
    ∀ (xs : List β) (c : Ctx), pk (xs.foldl g c) = pk c
  | [], _ => rfl
  | x :: xs, c => by rw [List.foldl_cons, pk_foldl g h xs, h]

@[simp] theorem askReplace_proc (a : Agent) (w y : String) : (askReplace a w y).proc = a.proc := by
  unfold askReplace; split <;> rfl

/-- Closes the side goal of `pk_modAgent` or `pk_modAgent_NW` for a concrete update. -/
macro "pks" : tactic => `(tactic| (intro a; (try dsimp only); refine ⟨?_, ?_⟩ <;> (try intro) <;> (repeat' split) <;>
  simp_all))

theorem pk_mapAgents (c : Ctx) (g : Agent → Agent) (hg : ∀ a, (g a).key = a.key ∧ (g a).proc = a.proc) :
    pk (c.setS { c.s with agents := c.s.agents.map g }) = pk c := by
  unfold pk
  simp only [Ctx.setS_s, List.map_map]
  apply List.map_congr_left
  intro a _
  simp [Function.comp, (hg a).1, (hg a).2]

attribute [local simp] pk_modAgent pk_setS pk_ite

@[simp] theorem Ctx.pk_removeHold (c : Ctx) k n : pk (c.removeHold k n) = pk c := by
  unfold Ctx.removeHold; split <;> rfl
@[simp] theorem Ctx.pk_tellFailed (c : Ctx) k w : pk (c.tellFailed k w) = pk c := by
  unfold Ctx.tellFailed; split <;> rfl
@[simp] theorem Ctx.pk_modHold (c : Ctx) k n f : pk (c.modHold k n f) = pk c := by
  unfold Ctx.modHold; split <;> rfl
@[simp] theorem Ctx.pk_need (c : Ctx) ev b : pk (c.need ev b) = pk c := by
  unfold Ctx.need; apply pk_modAgent; pks
@[simp] theorem Ctx.pk_forget (c : Ctx) ev : pk (c.forget ev) = pk c := by
  unfold Ctx.forget; apply pk_modAgent; pks
@[simp] theorem Ctx.pk_replace (c : Ctx) ev : pk (c.replace ev) = pk c := by
  unfold Ctx.replace; split
  · rfl
  · split
    · apply pk_modAgent; pks
    · rfl
@[simp] theorem Ctx.pk_progress (c : Ctx) k : pk (c.progress k) = pk c := by
  unfold Ctx.progress; apply pk_modAgent; pks
@[simp] theorem Ctx.pk_work (c : Ctx) k w : pk (c.work k w) = pk c := by
  unfold Ctx.work; apply pk_modAgent; pks
@[simp] theorem Ctx.pk_restopDue (c : Ctx) k : pk (c.restopDue k) = pk c := by
  unfold Ctx.restopDue; split
  · rfl
  · split
    · rfl
    · simp only [Ctx.emit_eq]; apply pk_modAgent; pks
@[simp] theorem Ctx.pk_holdDue (c : Ctx) k : pk (c.holdDue k) = pk c := by
  unfold Ctx.holdDue; split
  · split <;> rfl
  · rfl
@[simp] theorem Ctx.pk_takePendingC (c : Ctx) id : pk (c.takePendingC id) = pk c := by
  unfold Ctx.takePendingC Ctx.takePending; frame
@[simp] theorem Ctx.pk_begin (c : Ctx) id : pk (c.begin id) = pk c := by unfold Ctx.begin; frame
@[simp] theorem Ctx.pk_cancelC (c : Ctx) id : pk (c.cancelC id) = pk c := by unfold Ctx.cancelC Ctx.cancel; frame
@[simp] theorem Ctx.pk_removeWait (c : Ctx) w : pk (c.removeWait w) = pk c := rfl
@[simp] theorem Ctx.pk_modWait (c : Ctx) w f : pk (c.modWait w f) = pk c := rfl
@[simp] theorem Ctx.pk_openWaitC (c : Ctx) w : pk (c.openWaitC w) = pk c := rfl
@[simp] theorem Ctx.pk_endWait (c : Ctx) w o : pk (c.endWait w o) = pk c := by
  unfold Ctx.endWait; split <;> rfl
@[simp] theorem Ctx.pk_moot (c : Ctx) w o : pk (c.moot w o) = pk c := by unfold Ctx.moot; split <;> rfl
@[simp] theorem Ctx.pk_waitDeclared (c : Ctx) ev : pk (c.waitDeclared ev) = pk c := by
  unfold Ctx.waitDeclared; frame
@[simp] theorem Ctx.pk_waitEnded (c : Ctx) ev : pk (c.waitEnded ev) = pk c := by unfold Ctx.waitEnded; frame
@[simp] theorem Ctx.pk_wakeC (c : Ctx) w : pk (c.wakeC w) = pk c := by unfold Ctx.wakeC Ctx.wake; frame
@[simp] theorem Ctx.pk_workPoint (c : Ctx) ev : pk (c.workPoint ev) = pk c := by unfold Ctx.workPoint; frame
@[simp] theorem Ctx.pk_mootWaits (c : Ctx) p b : pk (c.mootWaits p b) = pk c := by
  unfold Ctx.mootWaits
  rw [pk_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.pk_reopenWaits (c : Ctx) p : pk (c.reopenWaits p) = pk c := by
  unfold Ctx.reopenWaits
  rw [pk_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.pk_pauseSet (c : Ctx) p : pk (c.pauseSet p) = pk c := by unfold Ctx.pauseSet; frame
@[simp] theorem Ctx.pk_emitPhase (c : Ctx) k : pk (c.emitPhase k) = pk c := by
  rw [Ctx.emitPhase_eq]; split
  · rfl
  · split <;> rfl
@[simp] theorem Ctx.pk_endParkEarly (c : Ctx) k : pk (c.endParkEarly k) = pk c := by unfold Ctx.endParkEarly; frame
@[simp] theorem Ctx.pk_failedTry (c : Ctx) k : pk (c.failedTry k) = pk c := rfl
@[simp] theorem Ctx.pk_admitted (c : Ctx) ev : pk (c.admitted ev) = pk c := by unfold Ctx.admitted; frame
@[simp] theorem Ctx.pk_issueOrNew (c : Ctx) k : pk (c.issueOrNew k) = pk c := by
  unfold Ctx.issueOrNew; split <;> rfl
@[simp] theorem Ctx.pk_issueFactsSet (c : Ctx) ev : pk (c.issueFactsSet ev) = pk c := by
  unfold Ctx.issueFactsSet; frame
@[simp] theorem Ctx.pk_endWaitsAtClose (c : Ctx) p : pk (c.endWaitsAtClose p) = pk c := by
  unfold Ctx.endWaitsAtClose
  dsimp only
  exact pk_foldl (fun c w => c.moot w Core.RunEnd) (fun c w => Ctx.pk_moot c w _) _ c
@[simp] theorem Ctx.pk_issueFacts (c : Ctx) ev : pk (c.issueFacts ev) = pk c := by unfold Ctx.issueFacts; frame
@[simp] theorem Ctx.pk_replacePod (c : Ctx) ev : pk (c.replacePod ev) = pk c := rfl
@[simp] theorem Ctx.pk_drift (c : Ctx) ev : pk (c.drift ev) = pk c := rfl
@[simp] theorem Ctx.pk_setPod (c : Ctx) k p u v : pk (c.setPod k p u v) = pk c := by
  unfold Ctx.setPod; split
  · rfl
  · dsimp only; split
    · rfl
    · refine (pk_mapAgents _ _ ?_).trans rfl
      intro a; split <;> exact ⟨rfl, rfl⟩
@[simp] theorem Ctx.pk_podSeen (c : Ctx) ev : pk (c.podSeen ev) = pk c := by
  unfold Ctx.podSeen; rw [Ctx.pk_setPod, Ctx.pk_issueOrNew]
@[simp] theorem Ctx.pk_tellSave (c : Ctx) k w : pk (c.tellSave k w) = pk c := by unfold Ctx.tellSave; frame
@[simp] theorem Ctx.pk_tellUnsaved (c : Ctx) k w : pk (c.tellUnsaved k w) = pk c := by unfold Ctx.tellUnsaved; frame
@[simp] theorem Ctx.pk_movedTo (c : Ctx) k t : pk (c.movedTo k t) = pk c := by unfold Ctx.movedTo; simp
@[simp] theorem Ctx.pk_recapture (c : Ctx) k t : pk (c.recapture k t) = pk c := by unfold Ctx.recapture; frame
@[simp] theorem Ctx.pk_releaseKept (c : Ctx) ev : pk (c.releaseKept ev) = pk c := by unfold Ctx.releaseKept; frame
@[simp] theorem Ctx.pk_frozen (c : Ctx) ev : pk (c.frozen ev) = pk c := by unfold Ctx.frozen; frame
@[simp] theorem Ctx.pk_thawed (c : Ctx) ev : pk (c.thawed ev) = pk c := by unfold Ctx.thawed; frame
@[simp] theorem Ctx.pk_saved (c : Ctx) ev : pk (c.saved ev) = pk c := by unfold Ctx.saved; frame
@[simp] theorem Ctx.pk_released (c : Ctx) ev : pk (c.released ev) = pk c := by unfold Ctx.released; frame
@[simp] theorem Ctx.pk_restored (c : Ctx) ev : pk (c.restored ev) = pk c := by unfold Ctx.restored; frame
@[simp] theorem Ctx.pk_dropped (c : Ctx) id : pk (c.dropped id) = pk c := by unfold Ctx.dropped; frame

theorem Ctx.pk_chargeLaunch (c : Ctx) (k w : String) : pk (c.chargeLaunch k w) = pk c := by
  unfold Ctx.chargeLaunch
  split
  · rfl
  · dsimp only
    repeat' split
    all_goals
      repeat (first | rw [Ctx.pk_tellFailed] | rw [pk_modAgent])
      all_goals (try pks)

/-! ## Guarded changes of `proc` -/

theorem pk_modAgent_NW' {c d : Ctx} {k : String} {f : Agent → Agent} (hd : pk d = pk c) (hn : NW c k)
    (hf : ∀ a, (f a).key = a.key ∧ (a.proc ≠ ProcWaiting → (f a).proc ≠ ProcWaiting)) :
    pk (d.modAgent k f) = pk c :=
  (pk_modAgent_NW d k f (hn.of_pk hd) hf).trans hd

theorem pk_modAgent' {c d : Ctx} {k : String} {f : Agent → Agent} (hd : pk d = pk c)
    (hf : ∀ a, (f a).key = a.key ∧ ((f a).proc == ProcWaiting) = (a.proc == ProcWaiting)) :
    pk (d.modAgent k f) = pk c :=
  (pk_modAgent d k f hf).trans hd

theorem NW.modAgent {c : Ctx} {k : String} (hn : NW c k) (f : Agent → Agent)
    (hf : ∀ a, (f a).key = a.key ∧ (a.proc ≠ ProcWaiting → (f a).proc ≠ ProcWaiting)) : NW (c.modAgent k f) k :=
  hn.of_pk (pk_modAgent_NW c k f hn hf)

theorem Ctx.pk_stop' {c d : Ctx} {k : String} (w : String) (hd : pk d = pk c) (hn : NW c k) :
    pk (d.stop k w) = pk c := by
  unfold Ctx.stop
  split
  · exact hd
  · simp only [Ctx.emit_eq]
    rw [pk_emit_, Ctx.pk_removeHold]
    refine pk_modAgent_NW' hd hn ?_
    pks

theorem Ctx.pk_stop (c : Ctx) (k w : String) (hn : NW c k) : pk (c.stop k w) = pk c := Ctx.pk_stop' w rfl hn

theorem Ctx.pk_settleDown' {c d : Ctx} {k : String} (hd : pk d = pk c) (hn : NW c k) :
    pk (d.settleDown k) = pk c := by
  unfold Ctx.settleDown
  split
  · exact hd
  · rw [Ctx.pk_removeHold]
    refine pk_modAgent_NW' hd hn ?_
    pks

theorem Ctx.pk_failAgent' {c d : Ctx} {k : String} (w t : String) (hd : pk d = pk c) (hn : NW c k) :
    pk (d.failAgent k w t) = pk c := by
  unfold Ctx.failAgent
  have h2 : pk ((d.modAgent k fun a => { a with failure := w, failureText := t }).tellFailed k w) = pk c := by
    rw [Ctx.pk_tellFailed]
    refine pk_modAgent' hd ?_
    pks
  dsimp only
  split
  · exact h2
  · split
    · exact Ctx.pk_stop' _ h2 hn
    · refine pk_modAgent_NW' h2 hn ?_
      pks

theorem Ctx.keys_pk {c d : Ctx} (h : pk d = pk c) : d.s.agents.map (·.key) = c.s.agents.map (·.key) := by
  have := congrArg (List.map Prod.fst) h
  simpa [pk, List.map_map, Function.comp_def] using this

theorem State.launchOf_some {s : State} {k : String} {n : Int64} {a : Agent} (h : s.launchOf k n = some a) :
    s.agent? k = some a := by
  unfold State.launchOf at h
  cases hk : s.agent? k with
  | none => rw [hk] at h; cases h
  | some b =>
    rw [hk] at h
    simp only [Option.filter] at h
    split at h
    · exact h ▸ rfl
    · cases h

theorem State.effectOf_mem {s : State} {id : Core.EffectID} {a : Agent} (h : s.effectOf id = some a) :
    a ∈ s.agents := List.mem_of_find?_eq_some h

abbrev ND (c : Ctx) : Prop := (c.s.agents.map (·.key)).Nodup

theorem ND.of_pk {c d : Ctx} (h : pk d = pk c) (hnd : ND c) : ND d := by
  unfold ND; rw [Ctx.keys_pk h]; exact hnd

theorem Ctx.pk_retry (c : Ctx) (ev : Retry) (hnd : ND c) : pk (c.retry ev) = pk c := by
  unfold Ctx.retry
  split
  · rfl
  · rename_i a ha
    split
    · rename_i hf
      refine pk_modAgent_NW' rfl (NW.of_find hnd ha fun hw => by simp [hw] at hf) ?_
      pks
    · split
      · rename_i _ hs
        exact Ctx.pk_settleDown' rfl (NW.of_find hnd ha fun hw => by simp [hw] at hs)
      · rfl

theorem Ctx.pk_stopAsked (c : Ctx) (ev : Asked) (hnd : ND c) : pk (c.stopAsked ev) = pk c := by
  unfold Ctx.stopAsked
  split
  · rename_i a ha
    split
    · rename_i hl
      exact Ctx.pk_stop _ _ _ (NW.of_find hnd ha fun hw => by simp [hw, live, starting] at hl)
    · rfl
  · rfl

theorem Ctx.pk_ended (c : Ctx) (ev : Ended) (hnd : ND c) : pk (c.ended ev) = pk c := by
  unfold Ctx.ended
  split
  · rfl
  · rename_i a ha
    have hfind := State.launchOf_some ha
    have hk : a.key = ev.agent := (State.agent?_mem hfind).2
    split
    · rename_i hs
      exact Ctx.pk_settleDown' rfl (hk ▸ NW.of_find hnd hfind fun hw => by simp [hw] at hs)
    · split
      · rfl
      · rename_i _ hl
        have hn : NW c a.key := hk ▸ NW.of_find hnd hfind fun hw => by simp [hw, live, starting] at hl
        have h1 : pk ((c.removeHold a.key a.launch).emit_ { kind := EffectDown, down := {
            agent := a.key, launch := a.launch, cause := ev.cause, oom := ev.oom, cut := true } }) = pk c := by
          rw [pk_emit_, Ctx.pk_removeHold]
        dsimp only
        refine pk_modAgent_NW' ?_ hn ?_
        · repeat' split
          all_goals
            repeat (first | rw [Ctx.pk_tellFailed] | rw [Ctx.pk_chargeLaunch] | rw [pk_modAgent])
            all_goals (first | exact h1 | pks)
        · pks

theorem pk_foldl_nd {β : Type} (g : Ctx → β → Ctx) (h : ∀ c b, ND c → pk (g c b) = pk c) :
    ∀ (xs : List β) (c : Ctx), ND c → pk (xs.foldl g c) = pk c
  | [], _, _ => rfl
  | x :: xs, c, hnd => by
    have h1 := h c x hnd
    rw [List.foldl_cons, pk_foldl_nd g h xs _ (hnd.of_pk h1), h1]

theorem Ctx.pk_endedFold (xs : List Ended) (c : Ctx) (hnd : ND c) : pk (xs.foldl Ctx.ended c) = pk c :=
  pk_foldl_nd _ (fun c x hc => Ctx.pk_ended c x hc) xs c hnd

theorem Ctx.pk_inventory (c : Ctx) (ev : Inventory) (hnd : ND c) : pk (c.inventory ev) = pk c := by
  unfold Ctx.inventory
  rw [pk_foldl]
  · refine pk_foldl_nd _ (fun c a hc => ?_) _ c hnd
    split
    · rfl
    · split
      · exact Ctx.pk_ended _ _ hc
      · rfl
  · intro c p
    split
    · split <;> rfl
    · rfl

theorem Ctx.pk_stale (c : Ctx) (ev : Stale) (hnd : ND c) : pk (c.stale ev) = pk c := by
  unfold Ctx.stale
  split
  · rfl
  · rename_i a ha
    have hfind := State.launchOf_some ha
    have hk : a.key = ev.agent := (State.agent?_mem hfind).2
    split
    · apply pk_modAgent; pks
    · split
      · apply pk_modAgent; pks
      · split
        · rename_i _ _ hb
          have hn : NW c a.key := hk ▸ NW.of_find hnd hfind fun hw => by simp [hw] at hb
          refine pk_modAgent' (Ctx.pk_stop _ _ _ hn) ?_
          pks
        · rfl

theorem Ctx.pk_registered (c : Ctx) (ev : Registered) (hnd : ND c) : pk (c.registered ev) = pk c := by
  unfold Ctx.registered
  split
  · rfl
  · rename_i a ha
    have hfind := State.launchOf_some ha
    have hk : a.key = ev.agent := (State.agent?_mem hfind).2
    split
    · rfl
    · rename_i hp
      have hn : NW c a.key := hk ▸ NW.of_find hnd hfind fun hw => by simp [hw] at hp
      split
      · rw [Ctx.pk_chargeLaunch, Ctx.pk_stop _ _ _ hn]
      · dsimp only
        rw [Ctx.pk_modHold]
        refine pk_modAgent_NW' rfl hn ?_
        pks

theorem Ctx.pk_registerRefused (c : Ctx) (ev : RegisterRefused) (hnd : ND c) :
    pk (c.registerRefused ev) = pk c := by
  unfold Ctx.registerRefused
  split
  · rfl
  · rename_i a ha
    have hfind := State.launchOf_some ha
    have hk : a.key = ev.agent := (State.agent?_mem hfind).2
    split
    · rfl
    · rename_i hp
      have hn : NW c a.key := hk ▸ NW.of_find hnd hfind fun hw => by simp [hw, starting] at hp
      split
      · split
        · refine pk_modAgent' (Ctx.pk_stop _ _ _ hn) ?_
          pks
        · rfl
      · split
        · exact Ctx.pk_failAgent' _ _ rfl hn
        · exact Ctx.pk_failAgent' _ _ rfl hn

theorem Ctx.pk_ready (c : Ctx) (ev : AgentLaunch) (hnd : ND c) : pk (c.ready ev) = pk c := by
  unfold Ctx.ready
  split
  · rfl
  · rename_i a ha
    have hfind := State.launchOf_some ha
    have hk : a.key = ev.agent := (State.agent?_mem hfind).2
    split
    · rfl
    · rename_i hp
      have hn : NW c a.key := hk ▸ NW.of_find hnd hfind fun hw => by simp [hw] at hp
      dsimp only
      rw [pk_emit_, pk_emit_]
      refine pk_modAgent_NW' rfl hn ?_
      pks

theorem Ctx.pk_spawned (c : Ctx) (ev : Spawned) (hnd : ND c) : pk (c.spawned ev) = pk c := by
  unfold Ctx.spawned
  split
  · rfl
  · rename_i a ha
    have hmem := State.effectOf_mem ha
    split
    · rfl
    · rename_i hp
      have hn : NW c a.key := NW.of_mem hnd hmem fun hw => by simp [hw] at hp
      rw [Ctx.pk_modHold]
      refine pk_modAgent_NW' rfl hn ?_
      pks

theorem Ctx.pk_startRefused (c : Ctx) (ev : StartRefused) (hnd : ND c) : pk (c.startRefused ev) = pk c := by
  unfold Ctx.startRefused
  split
  · rfl
  · rename_i a ha
    have hmem := State.effectOf_mem ha
    split
    · rfl
    · rename_i hp
      have hn : NW c a.key := NW.of_mem hnd hmem fun hw => by simp [hw] at hp
      have h2 : pk ((c.removeHold a.key a.launch).modAgent a.key fun a =>
          { a with proc := ProcDown, effect := 0, deadline := 0, recover := true }) = pk c := by
        refine pk_modAgent_NW' (Ctx.pk_removeHold c a.key a.launch) hn ?_
        pks
      dsimp only
      repeat' split
      · refine pk_modAgent' h2 ?_; pks
      · refine pk_modAgent' h2 ?_; pks
      · refine pk_modAgent' h2 ?_; pks
      · exact Ctx.pk_failAgent' _ _ h2 hn
      · exact Ctx.pk_failAgent' _ _ h2 hn
      · refine pk_modAgent' h2 ?_; pks
      · exact (Ctx.pk_chargeLaunch _ _ _).trans h2

theorem Ctx.pk_stopped (c : Ctx) (ev : Stopped) (hnd : ND c) : pk (c.stopped ev) = pk c := by
  unfold Ctx.stopped
  split
  · rfl
  · rename_i a ha
    have hmem := State.effectOf_mem ha
    split
    · rfl
    · rename_i hp
      have hn : NW c a.key := NW.of_mem hnd hmem fun hw => by simp [hw] at hp
      split
      · exact Ctx.pk_settleDown' rfl hn
      · apply pk_modAgent; pks

theorem Ctx.pk_result (c : Ctx) (e : Event) (hnd : ND c) : pk (c.result e) = pk c := by
  unfold Ctx.result
  dsimp only
  simp only [Ctx.takePending_eq]
  generalize hid : (if e.kind == EventSpawned then e.spawned.effect else _) = id
  have h0 := Ctx.pk_takePendingC c id
  have hnd0 : ND (c.takePendingC id) := hnd.of_pk h0
  repeat' split
  all_goals first
    | exact h0
    | exact (Ctx.pk_spawned _ _ hnd0).trans h0
    | exact (Ctx.pk_startRefused _ _ hnd0).trans h0
    | exact (Ctx.pk_stopped _ _ hnd0).trans h0
    | (simp only [Ctx.pk_frozen, Ctx.pk_thawed, Ctx.pk_saved, Ctx.pk_released, Ctx.pk_restored,
        Ctx.pk_dropped]; exact h0)

theorem Ctx.pk_fail (c : Ctx) (ev : Fail) (hnd : ND c) : pk (c.fail ev) = pk c := by
  unfold Ctx.fail
  split
  · rename_i a ha
    have hfind := State.launchOf_some ha
    split
    · rename_i hl
      have hn : NW c a.key :=
        NW.of_mem hnd (State.agent?_mem hfind).1 fun hw => by simp [hw, live, starting] at hl
      exact Ctx.pk_failAgent' _ _ rfl hn
    · rfl
  · rfl

theorem Ctx.pk_registrationDue (c : Ctx) (k : String) (hnd : ND c) : pk (c.registrationDue k) = pk c := by
  unfold Ctx.registrationDue
  split
  · rfl
  · rename_i a ha
    split
    · rfl
    · rename_i hp
      have hn : NW c k := NW.of_find hnd ha fun hw => by simp [hw, starting] at hp
      try dsimp only
      refine pk_modAgent' ((Ctx.pk_chargeLaunch _ _ _).trans (Ctx.pk_stop _ _ _ hn)) ?_
      pks

theorem Ctx.pk_expire (c : Ctx) (hnd : ND c) : pk c.expire = pk c := by
  unfold Ctx.expire
  refine pk_foldl_nd _ (fun c d hc => ?_) _ c hnd
  split
  · exact Ctx.pk_registrationDue _ _ hc
  · split
    · exact Ctx.pk_restopDue _ _
    · exact Ctx.pk_holdDue _ _

theorem WP.ite {c c₁ c₂ : Ctx} {p : Prop} [Decidable p] (h₁ : p → WP c c₁) (h₂ : ¬p → WP c c₂) :
    WP c (if p then c₁ else c₂) := by
  split
  · exact h₁ ‹_›
  · exact h₂ ‹_›

theorem WP.desired (c : Ctx) (ev : Desired) : WP c (c.desired ev) := by
  have hm : ∀ {d : Ctx} (k : String) (f : Agent → Agent), WP c d →
      (∀ a, (f a).key = a.key ∧ ((f a).proc == ProcWaiting) = (a.proc == ProcWaiting)) → WP c (d.modAgent k f) :=
    fun k f hd hf => hd.trans (WP.of_pk (pk_modAgent _ _ _ hf))
  have hput : ∀ (A : Agent), ¬ ((c.s.agent? A.key).isSome = true) →
      WP c (c.setS { c.s with agents := putBy (·.key) A c.s.agents }) := by
    intro A hnone k hk
    obtain ⟨a, ha, he⟩ := List.mem_map.1 hk
    refine List.mem_map.2 ⟨a, ?_, he⟩
    simp only [Ctx.setS_s]
    unfold putBy
    split
    · rename_i hany
      exfalso
      apply hnone
      obtain ⟨x, hx, hxk⟩ := List.any_eq_true.1 hany
      have : (c.s.agents.find? (·.key == A.key)).isSome := List.find?_isSome.2 ⟨x, hx, hxk⟩
      simpa [State.agent?] using this
    · exact mem_insertBy.2 (.inr ha)
  unfold Ctx.desired
  try dsimp only
  split
  · exact fun _ h => h
  · try dsimp only
    have h1 : ∀ (A : Agent), A.key = ev.agent → WP c (if (c.s.agent? ev.agent).isSome = true then c else
        c.setS { c.s with agents := putBy (·.key) A c.s.agents }) := by
      intro A hA
      split
      · exact fun _ h => h
      · rename_i hn
        exact hput A (hA ▸ hn)
    split
    · refine hm _ _ (h1 _ ?_) ?_
      · rfl
      · pks
    · refine WP.ite (fun _ => ?_) (fun _ => ?_)
      · refine hm _ _ (hm _ _ (h1 _ ?_) ?_) ?_
        · rfl
        · pks
        · pks
      · refine hm _ _ (h1 _ ?_) ?_
        · rfl
        · pks

theorem WP.apply (c : Ctx) (e : Event) (hnd : ND c) : WP c (c.apply e) := by
  unfold Ctx.apply
  dsimp only
  refine WP.ite (fun _ => WP.desired _ _) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_issueFacts _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_admitted _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_pauseSet _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_replacePod _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_drift _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_podSeen _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_need _ _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_need _ _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_retry _ _ hnd)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_waitDeclared _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_waitEnded _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_workPoint _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_forget _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_stopAsked _ _ hnd)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_ended _ _ hnd)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_endedFold _ _ hnd)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_inventory _ _ hnd)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_stale _ _ hnd)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_registered _ _ hnd)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_registerRefused _ _ hnd)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_ready _ _ hnd)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_begin _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_result _ _ hnd)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_replace _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_fail _ _ hnd)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_progress _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_work _ _ _)) fun _ => ?_
  refine WP.ite (fun _ => WP.of_pk (Ctx.pk_releaseKept _ _)) fun _ => ?_
  exact fun _ h => h

/-- An agent waiting before a step waits when the settle loop starts. -/
theorem waiting_after_events (l : Limits) (s : State) (e : Event) (hnd : (s.agents.map (·.key)).Nodup) :
    ∀ a ∈ s.agents, a.proc = ProcWaiting →
      ∃ a' ∈ (({ l, s := { s with now := max s.now e.at } } : Ctx).expire.apply e).s.agents,
        a'.key = a.key ∧ a'.proc = ProcWaiting := by
  intro a ha hw
  have hnd0 : ND ({ l, s := { s with now := max s.now e.at } } : Ctx) := hnd
  have h1 := Ctx.pk_expire _ hnd0
  have hw2 := WP.apply _ e (hnd0.of_pk h1) a.key (by rw [h1]; exact List.mem_map.2 ⟨a, ha, by simp [hw]⟩)
  obtain ⟨a', ha', he⟩ := List.mem_map.1 hw2
  simp only [Prod.mk.injEq, beq_iff_eq] at he
  exact ⟨a', ha', he.1, he.2⟩

end Sessions
