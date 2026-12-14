import Cores.Sessions.Proofs.WaitKeys

/-!
# Every pod hold belongs to an agent of an issue

`HI s`: each hold's agent is the key of an agent whose issue is not empty. Holds are made only by
`grant`, for an agent of an issue, and an agent keeps its key and issue: no handler removes an agent
or changes its issue. `HR c d` says `d` keeps the agents of `c` and holds only agents `c` held or
agents of an issue.
-/

namespace Sessions

attribute [local simp] ProcDown ProcWaiting ProcLaunching ProcBooting ProcRegistered ProcReady ProcStopping ProcFailed

def hag (s : State) : List String := s.holds.map (·.agent)

def HI (s : State) : Prop := ∀ k ∈ hag s, ∃ y ∈ s.agents, y.key = k ∧ y.issue ≠ ""

def ahq (c : Ctx) := (agIss c.s, hag c.s)

structure HR (c d : Ctx) : Prop where
  ag : ∀ p ∈ agIss c.s, p ∈ agIss d.s
  ho : ∀ k ∈ hag d.s, k ∈ hag c.s ∨ ∃ y ∈ d.s.agents, y.key = k ∧ y.issue ≠ ""

theorem HR.refl (c : Ctx) : HR c c := ⟨fun _ h => h, fun _ h => .inl h⟩

theorem HR.of_eq {c d : Ctx} (h : ahq d = ahq c) : HR c d where
  ag := fun p hp => by rw [show agIss d.s = agIss c.s from congrArg (·.1) h]; exact hp
  ho := fun k hk => .inl (by rw [show hag d.s = hag c.s from congrArg (·.2) h] at hk; exact hk)

theorem mem_agIss {s : State} {k i : String} : (k, i) ∈ agIss s ↔ ∃ y ∈ s.agents, y.key = k ∧ y.issue = i := by
  simp [agIss]

theorem HR.trans {c d e : Ctx} (h₁ : HR c d) (h₂ : HR d e) : HR c e where
  ag := fun p hp => h₂.ag p (h₁.ag p hp)
  ho := fun k hk => by
    rcases h₂.ho k hk with hk | hk
    · rcases h₁.ho k hk with hk | ⟨y, hy, hyk, hyi⟩
      · exact .inl hk
      · obtain ⟨y', hy', hk', hi'⟩ := mem_agIss.1 (h₂.ag (y.key, y.issue) (mem_agIss.2 ⟨y, hy, rfl, rfl⟩))
        exact .inr ⟨y', hy', hk'.trans hyk, hi' ▸ hyi⟩
    · exact .inr hk

theorem HI.of_HR {c d : Ctx} (hc : HI c.s) (h : HR c d) : HI d.s := fun k hk => by
  rcases h.ho k hk with hk | hk
  · obtain ⟨y, hy, hyk, hyi⟩ := hc k hk
    obtain ⟨y', hy', hk', hi'⟩ := mem_agIss.1 (h.ag (y.key, y.issue) (mem_agIss.2 ⟨y, hy, rfl, rfl⟩))
    exact ⟨y', hy', hk'.trans hyk, hi' ▸ hyi⟩
  · exact hk

theorem HR.foldl {β : Type} (g : Ctx → β → Ctx) (h : ∀ c b, HR c (g c b)) :
    ∀ (xs : List β) (c : Ctx), HR c (xs.foldl g c)
  | [], c => HR.refl c
  | x :: xs, c => (h c x).trans (HR.foldl g h xs (g c x))

theorem HR.ite {c c₁ c₂ : Ctx} {p : Prop} [Decidable p] (h₁ : p → HR c c₁) (h₂ : ¬p → HR c c₂) :
    HR c (if p then c₁ else c₂) := by
  split
  · exact h₁ ‹_›
  · exact h₂ ‹_›

/-! ## Frame: functions that keep the agents' keys and issues and the holds' agents -/

theorem ahq_modAgent (c : Ctx) (k : String) (f : Agent → Agent)
    (hf : ∀ a, (f a).key = a.key ∧ (f a).issue = a.issue) : ahq (c.modAgent k f) = ahq c := by
  simp only [ahq, Ctx.modAgent, Ctx.setS_s, agIss, hag, Prod.mk.injEq, and_true]
  exact map_map_self (fun a => by split <;> simp [(hf a).1, (hf a).2]) _
@[simp] theorem ahq_emit_ (c : Ctx) (e : Effect) : ahq (c.emit_ e) = ahq c := rfl
@[simp] theorem ahq_modIssue (c : Ctx) k f : ahq (c.modIssue k f) = ahq c := rfl
@[simp] theorem ahq_modOp (c : Ctx) k f : ahq (c.modOp k f) = ahq c := rfl
theorem ahq_setS (c : Ctx) (s : State) (h1 : s.agents = c.s.agents) (h2 : s.holds = c.s.holds) :
    ahq (c.setS s) = ahq c := by simp [ahq, agIss, hag, h1, h2]
theorem ahq_ite (p : Prop) [Decidable p] (a b : Ctx) : ahq (if p then a else b) = if p then ahq a else ahq b := by
  split <;> rfl
theorem ahq_foldl {β : Type} (g : Ctx → β → Ctx) (h : ∀ c b, ahq (g c b) = ahq c) :
    ∀ (xs : List β) (c : Ctx), ahq (xs.foldl g c) = ahq c
  | [], _ => rfl
  | x :: xs, c => by rw [List.foldl_cons, ahq_foldl g h xs, h]
theorem ahq_mapAgents (c : Ctx) (g : Agent → Agent) (hg : ∀ a, (g a).key = a.key ∧ (g a).issue = a.issue) :
    ahq (c.setS { c.s with agents := c.s.agents.map g }) = ahq c := by
  simp only [ahq, Ctx.setS_s, agIss, hag, Prod.mk.injEq, and_true]
  exact map_map_self (fun a => by simp [(hg a).1, (hg a).2]) _

attribute [local simp] ahq_modAgent ahq_setS ahq_ite

@[simp] theorem Ctx.ahq_tellFailed (c : Ctx) k w : ahq (c.tellFailed k w) = ahq c := by
  unfold Ctx.tellFailed; split <;> rfl
theorem Ctx.ahq_modHold (c : Ctx) k n (f : PodHold → PodHold) (hf : ∀ x, (f x).agent = x.agent) :
    ahq (c.modHold k n f) = ahq c := by
  unfold Ctx.modHold; split
  · rfl
  · simp only [ahq, hag, Ctx.setS_s]
    refine Prod.ext rfl ?_
    simp only [List.map_map]
    apply List.map_congr_left
    intro x _
    simp only [Function.comp]
    split <;> simp [hf]
@[simp] theorem Ctx.ahq_need (c : Ctx) ev b : ahq (c.need ev b) = ahq c := by
  unfold Ctx.need; apply ahq_modAgent; pks
@[simp] theorem Ctx.ahq_forget (c : Ctx) ev : ahq (c.forget ev) = ahq c := by
  unfold Ctx.forget; apply ahq_modAgent; pks
@[simp] theorem Ctx.ahq_replace (c : Ctx) ev : ahq (c.replace ev) = ahq c := by
  unfold Ctx.replace; split
  · rfl
  · split
    · apply ahq_modAgent; pks
    · rfl
@[simp] theorem Ctx.ahq_progress (c : Ctx) k : ahq (c.progress k) = ahq c := by
  unfold Ctx.progress; apply ahq_modAgent; pks
@[simp] theorem Ctx.ahq_work (c : Ctx) k w : ahq (c.work k w) = ahq c := by
  unfold Ctx.work; apply ahq_modAgent; pks
@[simp] theorem Ctx.ahq_restopDue (c : Ctx) k : ahq (c.restopDue k) = ahq c := by
  unfold Ctx.restopDue; split
  · rfl
  · split
    · rfl
    · simp only [Ctx.emit_eq]; apply ahq_modAgent; pks
@[simp] theorem Ctx.ahq_takePendingC (c : Ctx) id : ahq (c.takePendingC id) = ahq c := by
  unfold Ctx.takePendingC Ctx.takePending; frame
@[simp] theorem Ctx.ahq_begin (c : Ctx) id : ahq (c.begin id) = ahq c := by unfold Ctx.begin; frame
@[simp] theorem Ctx.ahq_cancelC (c : Ctx) id : ahq (c.cancelC id) = ahq c := by
  unfold Ctx.cancelC Ctx.cancel; frame
@[simp] theorem Ctx.ahq_removeWait (c : Ctx) w : ahq (c.removeWait w) = ahq c := rfl
@[simp] theorem Ctx.ahq_modWait (c : Ctx) w f : ahq (c.modWait w f) = ahq c := rfl
@[simp] theorem Ctx.ahq_openWaitC (c : Ctx) w : ahq (c.openWaitC w) = ahq c := rfl
@[simp] theorem Ctx.ahq_endWait (c : Ctx) w o : ahq (c.endWait w o) = ahq c := by
  unfold Ctx.endWait; split <;> rfl
@[simp] theorem Ctx.ahq_moot (c : Ctx) w o : ahq (c.moot w o) = ahq c := by unfold Ctx.moot; split <;> rfl
@[simp] theorem Ctx.ahq_waitDeclared (c : Ctx) ev : ahq (c.waitDeclared ev) = ahq c := by
  unfold Ctx.waitDeclared; frame
@[simp] theorem Ctx.ahq_waitEnded (c : Ctx) ev : ahq (c.waitEnded ev) = ahq c := by
  unfold Ctx.waitEnded; frame
@[simp] theorem Ctx.ahq_wakeC (c : Ctx) w : ahq (c.wakeC w) = ahq c := by unfold Ctx.wakeC Ctx.wake; frame
@[simp] theorem Ctx.ahq_workPoint (c : Ctx) ev : ahq (c.workPoint ev) = ahq c := by
  unfold Ctx.workPoint; frame
@[simp] theorem Ctx.ahq_wakeDue (c : Ctx) : ahq c.wakeDue = ahq c := by
  unfold Ctx.wakeDue
  rw [ahq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.ahq_mootWaits (c : Ctx) p b : ahq (c.mootWaits p b) = ahq c := by
  unfold Ctx.mootWaits
  rw [ahq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.ahq_reopenWaits (c : Ctx) p : ahq (c.reopenWaits p) = ahq c := by
  unfold Ctx.reopenWaits
  rw [ahq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.ahq_pauseSet (c : Ctx) p : ahq (c.pauseSet p) = ahq c := by unfold Ctx.pauseSet; frame
@[simp] theorem Ctx.ahq_emitPhase (c : Ctx) k : ahq (c.emitPhase k) = ahq c := by
  rw [Ctx.emitPhase_eq]; split
  · rfl
  · split <;> rfl
@[simp] theorem Ctx.ahq_endParkEarly (c : Ctx) k : ahq (c.endParkEarly k) = ahq c := by
  unfold Ctx.endParkEarly; frame
@[simp] theorem Ctx.ahq_failedTry (c : Ctx) k : ahq (c.failedTry k) = ahq c := rfl
@[simp] theorem Ctx.ahq_admitted (c : Ctx) ev : ahq (c.admitted ev) = ahq c := by unfold Ctx.admitted; frame
@[simp] theorem Ctx.ahq_issueOrNew (c : Ctx) k : ahq (c.issueOrNew k) = ahq c := by
  unfold Ctx.issueOrNew; split <;> rfl
@[simp] theorem Ctx.ahq_issueFactsSet (c : Ctx) ev : ahq (c.issueFactsSet ev) = ahq c := by
  unfold Ctx.issueFactsSet; frame
@[simp] theorem Ctx.ahq_endWaitsAtClose (c : Ctx) p : ahq (c.endWaitsAtClose p) = ahq c := by
  unfold Ctx.endWaitsAtClose
  dsimp only
  exact ahq_foldl (fun c w => c.moot w Core.RunEnd) (fun c w => Ctx.ahq_moot c w _) _ c
@[simp] theorem Ctx.ahq_issueFacts (c : Ctx) ev : ahq (c.issueFacts ev) = ahq c := by
  unfold Ctx.issueFacts; frame
@[simp] theorem Ctx.ahq_replacePod (c : Ctx) ev : ahq (c.replacePod ev) = ahq c := rfl
@[simp] theorem Ctx.ahq_drift (c : Ctx) ev : ahq (c.drift ev) = ahq c := rfl
@[simp] theorem Ctx.ahq_setPod (c : Ctx) k p u v : ahq (c.setPod k p u v) = ahq c := by
  unfold Ctx.setPod; split
  · rfl
  · dsimp only; split
    · rfl
    · refine (ahq_mapAgents _ _ ?_).trans rfl
      intro a; split <;> exact ⟨rfl, rfl⟩
@[simp] theorem Ctx.ahq_podSeen (c : Ctx) ev : ahq (c.podSeen ev) = ahq c := by
  unfold Ctx.podSeen; rw [Ctx.ahq_setPod, Ctx.ahq_issueOrNew]
@[simp] theorem Ctx.ahq_tellSave (c : Ctx) k w : ahq (c.tellSave k w) = ahq c := by unfold Ctx.tellSave; frame
@[simp] theorem Ctx.ahq_tellUnsaved (c : Ctx) k w : ahq (c.tellUnsaved k w) = ahq c := by
  unfold Ctx.tellUnsaved; frame
@[simp] theorem Ctx.ahq_movedTo (c : Ctx) k t : ahq (c.movedTo k t) = ahq c := by unfold Ctx.movedTo; simp
@[simp] theorem Ctx.ahq_recapture (c : Ctx) k t : ahq (c.recapture k t) = ahq c := by unfold Ctx.recapture; frame
@[simp] theorem Ctx.ahq_releaseKept (c : Ctx) ev : ahq (c.releaseKept ev) = ahq c := by
  unfold Ctx.releaseKept; frame
@[simp] theorem Ctx.ahq_frozen (c : Ctx) ev : ahq (c.frozen ev) = ahq c := by unfold Ctx.frozen; frame
@[simp] theorem Ctx.ahq_thawed (c : Ctx) ev : ahq (c.thawed ev) = ahq c := by unfold Ctx.thawed; frame
@[simp] theorem Ctx.ahq_saved (c : Ctx) ev : ahq (c.saved ev) = ahq c := by unfold Ctx.saved; frame
@[simp] theorem Ctx.ahq_released (c : Ctx) ev : ahq (c.released ev) = ahq c := by unfold Ctx.released; frame
@[simp] theorem Ctx.ahq_restored (c : Ctx) ev : ahq (c.restored ev) = ahq c := by unfold Ctx.restored; frame
@[simp] theorem Ctx.ahq_dropped (c : Ctx) id : ahq (c.dropped id) = ahq c := by unfold Ctx.dropped; frame
@[simp] theorem Ctx.ahq_chargeLaunch (c : Ctx) (k w : String) : ahq (c.chargeLaunch k w) = ahq c := by
  unfold Ctx.chargeLaunch
  split
  · rfl
  · dsimp only
    repeat' split
    all_goals
      repeat (first | rw [Ctx.ahq_tellFailed] | rw [ahq_modAgent])
      all_goals (try pks)
@[simp] theorem Ctx.ahq_markOwed (c : Ctx) k : ahq (c.markOwed k) = ahq c := by
  unfold Ctx.markOwed; apply ahq_modAgent; pks
@[simp] theorem Ctx.ahq_tellFacts (c : Ctx) : ahq c.tellFacts = ahq c := by
  unfold Ctx.tellFacts
  rw [ahq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.ahq_updateAlarm (c : Ctx) : ahq c.updateAlarm = ahq c := by unfold Ctx.updateAlarm; frame
@[simp] theorem Ctx.ahq_replaceGateC (c : Ctx) : ahq c.replaceGateC = ahq c := by
  unfold Ctx.replaceGateC Ctx.replaceGate; frame
@[simp] theorem Ctx.ahq_openReplacements (c : Ctx) : ahq c.openReplacements = ahq c := by
  unfold Ctx.openReplacements
  rw [ahq_foldl] <;> intro c a <;> frame
@[simp] theorem Ctx.ahq_ready (c : Ctx) ev : ahq (c.ready ev) = ahq c := by
  unfold Ctx.ready; split
  · rfl
  · split
    · rfl
    · dsimp only; rw [ahq_emit_, ahq_emit_]; apply ahq_modAgent; pks
@[simp] theorem Ctx.ahq_spawned (c : Ctx) ev : ahq (c.spawned ev) = ahq c := by
  unfold Ctx.spawned; split
  · rfl
  · split
    · rfl
    · refine (Ctx.ahq_modHold _ _ _ _ ?_).trans (ahq_modAgent _ _ _ ?_)
      · intro x; split <;> rfl
      · pks

/-! ## Functions that drop holds or add agents -/

theorem HR.removeHold (c : Ctx) (k : String) (n : Int64) : HR c (c.removeHold k n) := by
  unfold Ctx.removeHold
  split
  · exact HR.refl c
  · refine ⟨fun _ h => h, fun k' hk => .inl ?_⟩
    simp only [hag, Ctx.setS_s, List.mem_map, List.mem_filter] at hk ⊢
    obtain ⟨x, hx, rfl⟩ := hk
    exact ⟨x, hx.1, rfl⟩

theorem HR.holdDue (c : Ctx) (p : String) : HR c (c.holdDue p) := by
  unfold Ctx.holdDue
  split
  · split
    · refine ⟨fun _ h => h, fun k' hk => .inl ?_⟩
      simp only [hag, Ctx.setS_s, List.mem_map, List.mem_filter] at hk ⊢
      obtain ⟨x, hx, rfl⟩ := hk
      exact ⟨x, hx.1, rfl⟩
    · exact HR.refl c
  · exact HR.refl c

theorem HR.eq_trans {c d e : Ctx} (h₁ : ahq d = ahq c) (h₂ : HR d e) : HR c e := (HR.of_eq h₁).trans h₂
theorem HR.trans_eq {c d e : Ctx} (h₁ : HR c d) (h₂ : ahq e = ahq d) : HR c e := h₁.trans (HR.of_eq h₂)

theorem HR.stop (c : Ctx) (k w : String) : HR c (c.stop k w) := by
  unfold Ctx.stop
  split
  · exact HR.refl c
  · simp only [Ctx.emit_eq]
    refine HR.trans_eq (HR.eq_trans ?_ (HR.removeHold _ _ _)) (ahq_emit_ _ _)
    rw [ahq_modAgent _ _ _ (by pks), ahq_emit_]

theorem HR.settleDown (c : Ctx) (k : String) : HR c (c.settleDown k) := by
  unfold Ctx.settleDown
  split
  · exact HR.refl c
  · exact HR.eq_trans (ahq_modAgent _ _ _ (by pks)) (HR.removeHold _ _ _)

theorem HR.failAgent (c : Ctx) (k w t : String) : HR c (c.failAgent k w t) := by
  unfold Ctx.failAgent
  have h1 : ahq ((c.modAgent k fun a => { a with failure := w, failureText := t }).tellFailed k w) = ahq c := by
    rw [Ctx.ahq_tellFailed, ahq_modAgent _ _ _ (by pks)]
  dsimp only
  split
  · exact HR.of_eq h1
  · split
    · exact HR.eq_trans h1 (HR.stop _ _ _)
    · exact HR.of_eq ((ahq_modAgent _ _ _ (by pks)).trans h1)

theorem HR.retry (c : Ctx) (ev : Retry) : HR c (c.retry ev) := by
  unfold Ctx.retry
  split
  · exact HR.refl c
  · split
    · exact HR.of_eq (ahq_modAgent _ _ _ (by pks))
    · split
      · exact HR.settleDown _ _
      · exact HR.refl c

theorem HR.stopAsked (c : Ctx) (ev : Asked) : HR c (c.stopAsked ev) := by
  unfold Ctx.stopAsked
  split
  · split
    · exact HR.stop _ _ _
    · exact HR.refl c
  · exact HR.refl c

theorem HR.ended (c : Ctx) (ev : Ended) : HR c (c.ended ev) := by
  unfold Ctx.ended
  split
  · exact HR.refl c
  · rename_i a ha
    split
    · exact HR.settleDown _ _
    · split
      · exact HR.refl c
      · dsimp only
        refine HR.trans_eq ?_ (ahq_modAgent _ _ _ (by pks))
        refine (HR.removeHold c a.key a.launch).trans (HR.of_eq ?_)
        repeat' split
        all_goals
          repeat (first | rw [Ctx.ahq_tellFailed] | rw [Ctx.ahq_chargeLaunch] | rw [ahq_modAgent] | rw [ahq_emit_])
          all_goals (try pks)

theorem HR.inventory (c : Ctx) (ev : Inventory) : HR c (c.inventory ev) := by
  unfold Ctx.inventory
  refine HR.trans (HR.foldl _ (fun c a => ?_) _ c) (HR.foldl _ (fun c p => ?_) _ _)
  · split
    · exact HR.refl c
    · split
      · exact HR.ended _ _
      · exact HR.refl c
  · split
    · split
      · exact HR.refl c
      · exact HR.of_eq (ahq_emit_ _ _)
    · exact HR.of_eq (ahq_emit_ _ _)

theorem HR.stale (c : Ctx) (ev : Stale) : HR c (c.stale ev) := by
  unfold Ctx.stale
  split
  · exact HR.refl c
  · split
    · exact HR.of_eq (ahq_modAgent _ _ _ (by pks))
    · split
      · exact HR.of_eq (ahq_modAgent _ _ _ (by pks))
      · split
        · exact HR.trans_eq (HR.stop _ _ _) (ahq_modAgent _ _ _ (by pks))
        · exact HR.refl c

theorem HR.registered (c : Ctx) (ev : Registered) : HR c (c.registered ev) := by
  unfold Ctx.registered
  split
  · exact HR.refl c
  · split
    · exact HR.refl c
    · split
      · exact HR.trans_eq (HR.stop _ _ _) (Ctx.ahq_chargeLaunch _ _ _)
      · dsimp only
        refine HR.of_eq ((Ctx.ahq_modHold _ _ _ _ ?_).trans (ahq_modAgent _ _ _ ?_))
        · intro x; rfl
        · pks

theorem HR.registerRefused (c : Ctx) (ev : RegisterRefused) : HR c (c.registerRefused ev) := by
  unfold Ctx.registerRefused
  split
  · exact HR.refl c
  · split
    · exact HR.refl c
    · split
      · split
        · exact HR.trans_eq (HR.stop _ _ _) (ahq_modAgent _ _ _ (by pks))
        · exact HR.refl c
      · split
        · exact HR.failAgent _ _ _ _
        · exact HR.failAgent _ _ _ _

theorem HR.startRefused (c : Ctx) (ev : StartRefused) : HR c (c.startRefused ev) := by
  unfold Ctx.startRefused
  split
  · exact HR.refl c
  · rename_i a ha
    split
    · exact HR.refl c
    · dsimp only
      have h2 := (HR.removeHold c a.key a.launch).trans_eq (ahq_modAgent _ a.key
        (fun a => { a with proc := ProcDown, effect := 0, deadline := 0, recover := true }) (by pks))
      repeat' split
      · exact h2.trans_eq (ahq_modAgent _ _ _ (by pks))
      · exact h2.trans_eq (ahq_modAgent _ _ _ (by pks))
      · exact h2.trans_eq (ahq_modAgent _ _ _ (by pks))
      · exact h2.trans (HR.failAgent _ _ _ _)
      · exact h2.trans (HR.failAgent _ _ _ _)
      · exact h2.trans_eq (ahq_modAgent _ _ _ (by pks))
      · exact h2.trans_eq (Ctx.ahq_chargeLaunch _ _ _)

theorem HR.stopped (c : Ctx) (ev : Stopped) : HR c (c.stopped ev) := by
  unfold Ctx.stopped
  split
  · exact HR.refl c
  · split
    · exact HR.refl c
    · split
      · exact HR.settleDown _ _
      · exact HR.of_eq (ahq_modAgent _ _ _ (by pks))

theorem HR.result (c : Ctx) (e : Event) : HR c (c.result e) := by
  unfold Ctx.result
  dsimp only
  simp only [Ctx.takePending_eq]
  generalize (if e.kind == EventSpawned then e.spawned.effect else _) = id
  have h0 := HR.of_eq (Ctx.ahq_takePendingC c id)
  repeat' split
  all_goals first
    | exact h0
    | exact h0.trans_eq (Ctx.ahq_spawned _ _)
    | exact h0.trans (HR.startRefused _ _)
    | exact h0.trans (HR.stopped _ _)
    | exact h0.trans_eq (by simp only [Ctx.ahq_frozen, Ctx.ahq_thawed, Ctx.ahq_saved, Ctx.ahq_released,
        Ctx.ahq_restored, Ctx.ahq_dropped])

theorem HR.fail (c : Ctx) (ev : Fail) : HR c (c.fail ev) := by
  unfold Ctx.fail
  split
  · split
    · exact HR.failAgent _ _ _ _
    · exact HR.refl c
  · exact HR.refl c

theorem HR.registrationDue (c : Ctx) (k : String) : HR c (c.registrationDue k) := by
  unfold Ctx.registrationDue
  split
  · exact HR.refl c
  · split
    · exact HR.refl c
    · dsimp only
      exact ((HR.stop _ _ _).trans_eq (Ctx.ahq_chargeLaunch _ _ _)).trans_eq (ahq_modAgent _ _ _ (by pks))

theorem HR.expire (c : Ctx) : HR c c.expire := by
  unfold Ctx.expire
  refine HR.foldl _ (fun c d => ?_) _ c
  split
  · exact HR.registrationDue _ _
  · split
    · exact HR.of_eq (Ctx.ahq_restopDue _ _)
    · exact HR.holdDue _ _

theorem HR.desired (c : Ctx) (ev : Desired) : HR c (c.desired ev) := by
  have hm : ∀ {d : Ctx} (k : String) (f : Agent → Agent), HR c d →
      (∀ a, (f a).key = a.key ∧ (f a).issue = a.issue) → HR c (d.modAgent k f) :=
    fun k f hd hf => hd.trans_eq (ahq_modAgent _ _ _ hf)
  have hput : ∀ (A : Agent), ¬ ((c.s.agent? A.key).isSome = true) →
      HR c (c.setS { c.s with agents := putBy (·.key) A c.s.agents }) := by
    intro A hnone
    refine ⟨fun p hp => ?_, fun k hk => .inl hk⟩
    obtain ⟨a, ha, he⟩ := List.mem_map.1 hp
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
  · exact HR.refl c
  · try dsimp only
    have h1 : ∀ (A : Agent), A.key = ev.agent → HR c (if (c.s.agent? ev.agent).isSome = true then c else
        c.setS { c.s with agents := putBy (·.key) A c.s.agents }) := by
      intro A hA
      split
      · exact HR.refl c
      · rename_i hn
        exact hput A (hA ▸ hn)
    split
    · refine hm _ _ (h1 _ ?_) ?_
      · rfl
      · pks
    · refine HR.ite (fun _ => ?_) (fun _ => ?_)
      · refine hm _ _ (hm _ _ (h1 _ ?_) ?_) ?_
        · rfl
        · pks
        · pks
      · refine hm _ _ (h1 _ ?_) ?_
        · rfl
        · pks

theorem HR.apply (c : Ctx) (e : Event) : HR c (c.apply e) := by
  unfold Ctx.apply
  dsimp only
  refine HR.ite (fun _ => HR.desired _ _) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_issueFacts _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_admitted _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_pauseSet _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_replacePod _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_drift _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_podSeen _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_need _ _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_need _ _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.retry _ _) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_waitDeclared _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_waitEnded _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_workPoint _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_forget _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.stopAsked _ _) fun _ => ?_
  refine HR.ite (fun _ => HR.ended _ _) fun _ => ?_
  refine HR.ite (fun _ => HR.foldl _ (fun c b => HR.ended c b) _ _) fun _ => ?_
  refine HR.ite (fun _ => HR.inventory _ _) fun _ => ?_
  refine HR.ite (fun _ => HR.stale _ _) fun _ => ?_
  refine HR.ite (fun _ => HR.registered _ _) fun _ => ?_
  refine HR.ite (fun _ => HR.registerRefused _ _) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_ready _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_begin _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.result _ _) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_replace _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.fail _ _) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_progress _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_work _ _ _)) fun _ => ?_
  refine HR.ite (fun _ => HR.of_eq (Ctx.ahq_releaseKept _ _)) fun _ => ?_
  exact HR.refl c

/-! ## The settle loop -/

theorem HR.grant (c : Ctx) (k : String) (hnd : ND c) : HR c (c.grant k) := by
  have hag_eq : agIss (c.grant k).s = agIss c.s := congrArg (fun p => p.2.2.2.2.1) (Ctx.wq_grant c k hnd)
  refine ⟨fun p hp => by rw [hag_eq]; exact hp, fun k' hk => ?_⟩
  revert hk
  unfold Ctx.grant
  split
  · exact fun hk => .inl hk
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
    have hk6 : a6.key = k := h6.1.trans (h3.1.trans (h2.1.trans (h1.1.trans (State.agent?_mem hfind).2)))
    have hi6 : a6.issue = a0.issue := h6.2.trans (h3.2.trans (h2.2.trans h1.2))
    simp only [Ctx.emit_eq]
    split
    · rename_i hcond
      intro hk
      simp only [hag, Ctx.setS_s, List.mem_map] at hk
      obtain ⟨x, hx, rfl⟩ := hk
      rcases mem_putBy hx with rfl | hx
      · right
        have ha0 := State.agent?_mem hfind
        have hi : a0.issue ≠ "" := by
          rw [← hi6]; simp only [Bool.and_eq_true, bne_iff_ne] at hcond; exact hcond.1
        have hm1 : a6 ∈ c1.s.agents := List.mem_map.2 ⟨a0, ha0.1, by simp [ha0.2]⟩
        refine ⟨_, List.mem_map.2 ⟨a6, hm1, rfl⟩, ?_, ?_⟩
        · first | (simp [hk6]; done) | (simp [hk6]; exact hk6.symm)
        · simp [hk6, hi6, hi]
      · exact .inl (List.mem_map.2 ⟨x, hx, rfl⟩)
    · intro hk
      exact .inl hk

theorem HR.foldl2_nd {β : Type} (g : Ctx × Bool → β → Ctx × Bool)
    (h : ∀ cb b, ND cb.1 → HR cb.1 (g cb b).1 ∧ (g cb b).1.s.agents.map (·.key) = cb.1.s.agents.map (·.key)) :
    ∀ (xs : List β) (cb : Ctx × Bool), ND cb.1 → HR cb.1 (xs.foldl g cb).1
  | [], cb, _ => HR.refl cb.1
  | x :: xs, cb, hnd => by
    have h1 := h cb x hnd
    rw [List.foldl_cons]
    exact h1.1.trans (HR.foldl2_nd g h xs _ (by unfold ND; rw [h1.2]; exact hnd))

theorem HR.line (c : Ctx) (hnd : ND c) : HR c c.line := by
  unfold Ctx.line
  refine HR.foldl2_nd _ ?_ _ (c, false) hnd
  rintro ⟨c, hb⟩ k hnd
  try dsimp only at hnd ⊢
  split
  · exact ⟨HR.refl c, rfl⟩
  · try dsimp only
    repeat' split
    all_goals first
      | exact ⟨HR.refl _, rfl⟩
      | exact ⟨HR.grant _ _ hnd, keys_of_wq (Ctx.wq_grant _ _ hnd)⟩
      | (refine ⟨(HR.of_eq ?_).trans (HR.grant _ _ ?_), keys_of_wq (Ctx.wq_grant _ _ ?_)⟩ <;>
          first | rfl | exact hnd)

theorem HR.opStep (c : Ctx) (k : String) : HR c (c.opStep k) := by
  have hf : ∀ (why : String) (xs : List String) (c : Ctx), HR c (xs.foldl (fun c j =>
      match c.s.agent? j with
      | some a => if a.issue == k && live a.proc then c.stop j why else c
      | none => c) c) := by
    intro why
    apply HR.foldl
    intro c j
    split
    · split
      · exact HR.stop _ _ _
      · exact HR.refl _
    · exact HR.refl _
  unfold Ctx.opStep
  split
  · exact HR.refl c
  · rename_i is _
    dsimp only
    generalize (if is.op.kind == OpPark then "backlog" else "pod replacement") = why
    repeat' split
    all_goals first
      | exact HR.refl _
      | exact HR.of_eq ((Ctx.ahq_emitPhase _ _).trans (ahq_modOp _ _ _))
      | exact HR.of_eq (Ctx.ahq_emitPhase _ _)
      | exact HR.of_eq (Ctx.ahq_endParkEarly _ _)
      | exact (hf why _ _).trans_eq ((Ctx.ahq_emitPhase _ _).trans (ahq_modOp _ _ _))
      | exact hf why _ _

theorem HR.agentRule (c : Ctx) (k : String) : HR c (c.agentRule k) := by
  unfold Ctx.agentRule
  split
  · exact HR.refl c
  · dsimp only
    repeat' split
    all_goals first
      | exact HR.refl _
      | exact HR.of_eq (ahq_modAgent _ _ _ (by pks))
      | exact HR.stop _ _ _
      | exact (HR.stop _ _ _).trans_eq (ahq_modAgent _ _ _ (by pks))
      | exact HR.of_eq ((ahq_modAgent _ _ _ (by pks)).trans rfl)

theorem keys_reconcile (c : Ctx) (hnd : ND c) :
    c.reconcile.s.agents.map (·.key) = c.s.agents.map (·.key) := by
  unfold Ctx.reconcile
  dsimp only
  have s1 := foldl_inv (P := SR c) (fun d k h => SR.opStep h k) (c.s.issues.map (·.key)) c (SR.refl c)
  generalize (c.s.issues.map (·.key)).foldl Ctx.opStep c = c1 at s1
  have s2 := s1.openReplacements
  generalize c1.openReplacements = c2 at s2
  have s3 := foldl_inv (P := SR c) (fun d k h => SR.agentRule (SR.markOwed h k) k) (c2.s.agents.map (·.key)) c2 s2
  generalize (c2.s.agents.map (·.key)).foldl (fun c k => (c.markOwed k).agentRule k) c2 = c3 at s3
  have hnd3 : ND c3 := by unfold ND; rw [keys_of_SR s3]; exact hnd
  rw [keys_of_SR (SR.wakeDue (SR.refl c3.line)), keys_of_wq (Ctx.wq_line c3 hnd3), keys_of_SR s3]

theorem HR.reconcile (c : Ctx) (hnd : ND c) : HR c c.reconcile := by
  unfold Ctx.reconcile
  dsimp only
  have h1 := HR.foldl _ (fun c k => HR.opStep c k) (c.s.issues.map (·.key)) c
  have s1 := foldl_inv (P := SR c) (fun d k h => SR.opStep h k) (c.s.issues.map (·.key)) c (SR.refl c)
  generalize (c.s.issues.map (·.key)).foldl Ctx.opStep c = c1 at h1 s1
  have h2 := h1.trans_eq (Ctx.ahq_openReplacements c1)
  have s2 := s1.openReplacements
  generalize c1.openReplacements = c2 at h2 s2
  have h3 := h2.trans (HR.foldl (fun c k => (c.markOwed k).agentRule k)
    (fun d k => (HR.of_eq (Ctx.ahq_markOwed d k)).trans (HR.agentRule _ k)) (c2.s.agents.map (·.key)) c2)
  have s3 := foldl_inv (P := SR c) (fun d k h => SR.agentRule (SR.markOwed h k) k) (c2.s.agents.map (·.key)) c2 s2
  generalize (c2.s.agents.map (·.key)).foldl (fun c k => (c.markOwed k).agentRule k) c2 = c3 at h3 s3
  have hnd3 : ND c3 := by unfold ND; rw [keys_of_SR s3]; exact hnd
  exact (h3.trans (HR.line c3 hnd3)).trans_eq (Ctx.ahq_wakeDue _)

theorem HR.settle : ∀ (n : Nat) (c : Ctx), ND c → HR c (Ctx.settle n c)
  | 0, c, _ => HR.refl c
  | n + 1, c, hnd => by
    unfold Ctx.settle
    dsimp only
    have hr := HR.reconcile c hnd
    have hnd' : ND c.reconcile := by unfold ND; rw [keys_reconcile c hnd]; exact hnd
    split
    · exact hr
    · exact hr.trans (HR.settle n _ hnd')

end Sessions
