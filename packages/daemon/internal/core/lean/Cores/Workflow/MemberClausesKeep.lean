import Cores.Workflow.AgentWaitRules
import Cores.Workflow.HandGroupFacts
import Cores.Workflow.SettleRules
import Cores.Workflow.StartAgentExclusive
import Cores.Workflow.StartAgentReport

open Workflow.AwaitAgentRepeat Workflow.StartAgentMove

namespace Workflow.HeldRelease

private theorem valid_wait_frame {a b : State} (ht : b.tasks = a.tasks)
    (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect) (w : AgentWaiter) :
    invalidAgentWait b w = invalidAgentWait a w := by
  have frame (s : State) : invalidAgentWait s w =
      invalidAgentWait { (default : State) with
        tasks := s.tasks, generation := s.generation, ownArchitect := s.ownArchitect } w := rfl
  rw [frame b, frame a, ht, hg, ho]

/- The proof walkers can count even a zero episode. With the loaded ownership premise
this has exactly the same filter as `CurrentOwnedKeysUnique`, and writer preservation
does not need to know the minted episode before traversing the writer. -/
private abbrev CurrentWaitKeysUnique (s : State) : Prop :=
  (s.agentWaiters.filter fun w => w.generation == s.generation).Pairwise
    (fun w v => ¬ (w.task = v.task ∧ w.place = v.place))

theorem currentWaitKeysUnique_of_owned {s : State} (h : CurrentOwnedKeysUnique s)
    (hown : HeldStartsOwned s) : CurrentWaitKeysUnique s := by
  have he : s.agentWaiters.filter (fun w => w.generation == s.generation && w.episode != 0) =
      s.agentWaiters.filter (fun w => w.generation == s.generation) :=
    List.filter_congr fun w hw => by simp [hown w hw]
  simpa only [CurrentOwnedKeysUnique, he] using h

private theorem CurrentWaitKeysUnique.owned {s : State} (h : CurrentWaitKeysUnique s) :
    CurrentOwnedKeysUnique s := by
  unfold CurrentWaitKeysUnique at h
  unfold CurrentOwnedKeysUnique
  rw [pairwise_filter_iff] at h ⊢
  exact h.imp (fun {_ _} hp hw hv => hp ((Bool.and_eq_true _ _).mp hw).1 ((Bool.and_eq_true _ _).mp hv).1)

private theorem CurrentWaitKeysUnique.sublist {a b : State} (h : CurrentWaitKeysUnique a)
    (hg : b.generation = a.generation) (hw : b.agentWaiters.Sublist a.agentWaiters) :
    CurrentWaitKeysUnique b := by
  unfold CurrentWaitKeysUnique at h ⊢
  rw [hg]
  exact h.sublist (hw.filter _)

private theorem CurrentWaitKeysUnique.eraseIdx {s : State} (h : CurrentWaitKeysUnique s)
    {i : Nat} (hi : i < s.agentWaiters.length) (hGen : s.agentWaiters[i].generation = s.generation) :
    ∀ w ∈ s.agentWaiters.eraseIdx i, w.generation = s.generation →
      ¬ (w.task = s.agentWaiters[i].task ∧ w.place = s.agentWaiters[i].place) := by
  intro w hw hg hk
  obtain ⟨j, hj, hji, rfl⟩ := List.mem_eraseIdx_iff_getElem.mp hw
  unfold CurrentWaitKeysUnique at h
  rw [pairwise_filter_iff] at h
  have hRel := List.pairwise_iff_getElem.mp h
  rcases Nat.lt_or_gt_of_ne hji with hlt | hlt
  · exact hRel j i hj hi hlt (beq_iff_eq.mpr hg) (beq_iff_eq.mpr hGen) hk
  · exact hRel i j hi hj hlt (beq_iff_eq.mpr hGen) (beq_iff_eq.mpr hg) ⟨hk.1.symm, hk.2.symm⟩

private theorem invalidAgentWait_current {s : State} {w : AgentWaiter}
    (h : invalidAgentWait s w = "") : w.generation = s.generation := by
  by_contra hn
  rw [← staleWait_eq] at h
  simp [staleWait, hn, Core.RunEnd] at h

private abbrev MemberClearInv (s : State) : Prop :=
  MemberWaitsUnowedOnClear s ∧ OccupantTasksWaitEmpty s ∧ ChildrenHeldTaskAwaits s ∧ ChildrenWaitOwnerAwaits s

private theorem revivable_frame {a b : State} (ht : b.tasks = a.tasks)
    (hg : b.generation = a.generation) (ha : b.ownArchitect = a.ownArchitect) (w : AgentWaiter) :
    RevivableAfterTaskWaitClear b w ↔ RevivableAfterTaskWaitClear a w := by
  have he : taskWithId b w.task = taskWithId a w.task := by simp only [taskWithId, ht]
  cases hlook : taskWithId a w.task with
  | none => simp [RevivableAfterTaskWaitClear, he, hlook]
  | some t =>
    rw [revivableAfterTaskWaitClear_iff (he.trans hlook), revivableAfterTaskWaitClear_iff hlook]
    simp only [hg, WantsWait, claimOf, ha]

private theorem dormant_unowed_frame {a b : State}
    (hRev : ∀ w, RevivableAfterTaskWaitClear b w → RevivableAfterTaskWaitClear a w)
    (hwait : b.agentWaiters.Sublist a.agentWaiters) (howe : ∀ o ∈ b.owed, o ∈ a.owed)
    (hUnowed : MemberWaitsUnowedOnClear a) : MemberWaitsUnowedOnClear b := by
  intro w hmem hr o ho hkey
  exact hUnowed w (hwait.subset hmem) (hRev w hr) o (howe o ho) hkey

private theorem ChildrenWaitOwnerAwaits.frame {a b : State} (h : ChildrenWaitOwnerAwaits a)
    (ht : b.tasks = a.tasks) (ho : b.childrenWait.owner = a.childrenWait.owner) :
    ChildrenWaitOwnerAwaits b := by
  intro t hm hne he
  exact h t (ht ▸ hm) (ho ▸ hne) (ho ▸ he)

private theorem MemberClearInv.frame {a b : State} (h : MemberClearInv a) (ht : b.tasks = a.tasks)
    (hg : b.generation = a.generation) (ha : b.ownArchitect = a.ownArchitect)
    (hwait : b.agentWaiters.Sublist a.agentWaiters) (howe : ∀ o ∈ b.owed, o ∈ a.owed)
    (hocc : ∀ o ∈ b.runningAgents, o ∈ a.runningAgents)
    (hOwner : b.childrenWait.owner = a.childrenWait.owner) : MemberClearInv b := by
  refine ⟨dormant_unowed_frame (fun w => (revivable_frame ht hg ha w).mp) hwait howe h.1,
    ?_, ?_, h.2.2.2.frame ht hOwner⟩
  · intro o ho t hlook
    exact h.2.1 o (hocc o ho) t (by simpa only [taskWithId, ht] using hlook)
  · intro t hm
    exact h.2.2.1 t (ht ▸ hm)

private theorem MemberClearInv.addsAtEmptyWait {a b : State} (h : MemberClearInv a) (task : String)
    (ht : b.tasks = a.tasks) (hg : b.generation = a.generation) (ha : b.ownArchitect = a.ownArchitect)
    (hwait : b.agentWaiters.Sublist a.agentWaiters)
    (howe : ∀ o ∈ b.owed, o ∈ a.owed ∨ o.task = task)
    (hocc : ∀ o ∈ b.runningAgents, o ∈ a.runningAgents ∨ o.task = task)
    (hEmpty : ∀ t ∈ (taskWithId a task).toList, t.wait = "")
    (hOwner : b.childrenWait.owner = a.childrenWait.owner) : MemberClearInv b := by
  have hRev (w : AgentWaiter) := (revivable_frame ht hg ha w).mp
  refine ⟨?_, ?_, ?_, h.2.2.2.frame ht hOwner⟩
  · intro w hw hv o ho hkey
    rcases howe o ho with hold | hnew
    · exact h.1 w (hwait.subset hw) (hRev w hv) o hold hkey
    · obtain ⟨_, _, t, ht', hne, _⟩ := hRev w hv
      rw [← hkey, hnew] at ht'
      exact (hne (hEmpty t ht')).elim
  · intro o ho t hlook
    have ht' : t ∈ (taskWithId a o.task).toList := by simpa only [taskWithId, ht] using hlook
    rcases hocc o ho with hold | hnew
    · exact h.2.1 o hold t ht'
    · rw [hnew] at ht'
      exact hEmpty t ht'
  · intro t hmem
    exact h.2.2.1 t (ht ▸ hmem)

private theorem ChildrenHeldTaskAwaits.setTask {s : State} (h : ChildrenHeldTaskAwaits s)
    (i : Nat) (t : Task) (ht : t.agentHeldByChildren = true → t.state = TaskAwaitingChildren) :
    ChildrenHeldTaskAwaits { s with tasks := s.tasks.set i t } := by
  intro u hu
  rcases List.mem_or_eq_of_mem_set hu with hu | rfl
  · exact h u hu
  · exact ht

private theorem ChildrenWaitOwnerAwaits.setTask {s : State} (h : ChildrenWaitOwnerAwaits s)
    (i : Nat) (t : Task) (ht : s.childrenWait.owner ≠ "" → s.childrenWait.owner = t.id →
      t.state = TaskAwaitingChildren) :
    ChildrenWaitOwnerAwaits { s with tasks := s.tasks.set i t } := by
  intro u hu
  rcases List.mem_or_eq_of_mem_set hu with hu | rfl
  · exact h u hu
  · exact ht

private theorem MemberClearInv.mootOwed {q : Stepping} (h : MemberClearInv q.s) (p : Owed → Bool)
    (why : Core.Withdrawal) : MemberClearInv (Workflow.mootOwed q p why).s := by
  rw [Workflow.mootOwed_eq]
  exact h.frame rfl rfl rfl (List.Sublist.refl _) (fun _ ho => (List.mem_filter.mp ho).1) (fun _ ho => ho) rfl

private theorem MemberClearInv.mootAgentMember {q : Stepping} (h : MemberClearInv q.s)
    (task : String) (p : Int64) (why : Core.Withdrawal) :
    MemberClearInv (Workflow.mootAgentMember q task p why).s := by
  rw [Rows.EnterExact.mootAgentMember_spec]
  exact h.frame rfl rfl rfl List.filter_sublist (fun _ ho => ho) (fun _ ho => ho) rfl

private theorem MemberClearInv.closeOwed {q : Stepping} (h : MemberClearInv q.s) (p : Owed → Bool)
    (outcome : Core.Outcome) : MemberClearInv (Workflow.closeOwed q p outcome).s := by
  rw [closeOwed_eq]
  exact h.frame rfl rfl rfl (List.Sublist.refl _) (fun _ ho => (List.mem_filter.mp ho).1) (fun _ ho => ho) rfl

private theorem delivered_keeps_clear (s : State) (e : Event) (he : e.kind = EventDelivered)
    (h : MemberClearInv s) : MemberClearInv (step s e).1 := by
  have hClose := MemberClearInv.closeOwed (q := { s, effects := [], «at» := 0 }) h
    (fun o => o.effect == e.effect) Core.Delivered
  simpa [step, he, EventReport, EventDelivered] using hClose

private theorem memberAgents_frame {a b : State} (h : MemberAgentsMatch a) (ht : b.tasks = a.tasks)
    (hrs : ∀ o ∈ b.runningAgents, o ∈ a.runningAgents) : MemberAgentsMatch b := by
  intro o hm t htask hs
  have hlook : taskWithId b o.task = taskWithId a o.task := by simp only [taskWithId, ht]
  rw [hlook] at htask
  exact h o (hrs o hm) t htask hs

private theorem memberWaits_frame {a b : State} (h : MemberWaitsUnowed a)
    (ht : b.tasks = a.tasks) (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (hws : ∀ w ∈ b.agentWaiters, w ∈ a.agentWaiters) (hos : ∀ o ∈ b.owed, o ∈ a.owed) :
    MemberWaitsUnowed b := by
  intro w hm hv t htask hs o hom hkey
  have hlook : taskWithId b w.task = taskWithId a w.task := by simp only [taskWithId, ht]
  rw [hlook] at htask
  exact h w (hws w hm) ((valid_wait_frame ht hg ho w).symm.trans hv) t htask hs o (hos o hom) hkey

private theorem removeAgentWait_keeps {q : Stepping} (i : Nat) (h : MemberWaitsUnowed q.s) :
    MemberWaitsUnowed (removeAgentWait q i).s := by
  refine memberWaits_frame h rfl rfl rfl (fun w hw => ?_) (fun _ ho => ho)
  change w ∈ q.s.agentWaiters.take i ++ q.s.agentWaiters.drop (i + 1) at hw
  exact (List.mem_append.mp hw).elim List.mem_of_mem_take List.mem_of_mem_drop

private theorem rememberRunningAgent_keeps {q : Stepping} {t : Task} (stp : LineStep) (claim : String)
    (ha : MemberAgentsMatch q.s) (hs : q.s.runningAgents.Pairwise OccBefore)
    (hstep : ∀ u ∈ (taskWithId q.s t.id).toList,
      memberStanding u t.«at» = true → stp.agent = (stepAt u t.«at»).1.agent) :
    MemberAgentsMatch (rememberRunningAgent q t stp claim).s ∧
      (rememberRunningAgent q t stp claim).s.runningAgents.Pairwise OccBefore := by
  unfold rememberRunningAgent
  split
  · exact ⟨ha, hs⟩
  · let agent := startIdentity q.s t stp claim
    let occ : AgentOccupant := {
      task := t.id, place := t.«at», agent := agent.planned, claimAgent := agent.claim, childrenHeld := false }
    change MemberAgentsMatch { q.s with runningAgents := put q.s.runningAgents occ StartAgent.byTaskPlace } ∧
      (put q.s.runningAgents occ StartAgent.byTaskPlace).Pairwise OccBefore
    refine ⟨?_, StartAgent.put_pairwise_occ hs occ⟩
    intro o ho u hu hm
    rcases (Rows.EnterExact.mem_put _ _ _).2 o ho with h | rfl
    · exact ha o h u hu hm
    · change (startIdentity q.s t stp claim).planned = _
      rw [StartAgent.startIdentity_planned]
      exact hstep u hu hm

private theorem waitMember_keeps {q : Stepping} {t : Task} {p : Int64} {stp : LineStep}
    (start : Owe) (since : Core.Time) (ha : MemberAgentsMatch q.s) (hw : MemberWaitsUnowed q.s)
    (hfree : ∀ o ∈ q.s.owed, o.task = t.id → o.place ≠ p) :
    MemberAgentsMatch (waitMember q t p stp start since).s ∧
      MemberWaitsUnowed (waitMember q t p stp start since).s := by
  let b := waitMember q t p stp start since
  obtain ⟨hg, ht, ha'⟩ := HandGroup.waitMember_fields q t p stp start since
  have hrs := HandGroup.waitMember_agents_sublist q t p stp start since
  have how := HandGroup.waitMember_owed q t p stp start since
  obtain ⟨_, _, _, w, cmp, -, -, -, -, -, hq, -, -, -, hwt, hwp, -, -⟩ :=
    Rows.EnterExact.waitMember_shape q t p stp start since
  refine ⟨memberAgents_frame ha ht hrs.subset, ?_⟩
  change MemberWaitsUnowed b.s
  intro y hy hv u hu hm o ho hot
  have ho' : o ∈ q.s.owed := how ▸ ho
  rw [hq] at hy
  rcases (Rows.EnterExact.mem_put _ _ _).2 y hy with hy | rfl
  · have hv' := (valid_wait_frame ht hg ha' y).symm.trans hv
    have hx : taskWithId b.s y.task = taskWithId q.s y.task := by
      unfold taskWithId
      rw [show b.s.tasks = q.s.tasks from ht]
    rw [hx] at hu
    exact hw y (List.mem_filter.mp hy).1 hv' u hu hm o ho' hot
  · rw [hwp]
    exact hfree o ho' (hot.trans hwt)

private theorem owe_keeps {q : Stepping} (kind : EffectKind) (o : Owe) (hw : MemberWaitsUnowed q.s)
    (hf : ∀ w ∈ q.s.agentWaiters, invalidAgentWait q.s w = "" →
      ∀ t ∈ (taskWithId q.s w.task).toList, memberStanding t w.place = true →
        o.task = w.task → o.place ≠ w.place) :
    MemberWaitsUnowed (owe q kind o).s := by
  rw [owe_eq]
  intro w hm hv t htask hs z hz hkey
  change z ∈ q.s.owed ++ [_] at hz
  rcases List.mem_append.mp hz with hz | hz
  · exact hw w hm hv t htask hs z hz hkey
  · obtain rfl := List.mem_singleton.mp hz
    exact hf w hm hv t htask hs hkey

private def OweAllowed (s : State) (task : String) (place : Int64) : Prop :=
  ∀ w ∈ s.agentWaiters, invalidAgentWait s w = "" →
    ∀ t ∈ (taskWithId s w.task).toList, memberStanding t w.place = true →
      task = w.task → place ≠ w.place

private theorem runsFreeAt_oweAllowed {s : State} {id : String} {p : Int64}
    (h : runsFreeAt s id p = true) : OweAllowed s id p := by
  intro w hw hv _ _ _ htask hplace
  have hready : (s.agentWaiters.any fun z =>
      z.task == id && z.place == p && invalidAgentWait s z == "") = true :=
    List.any_eq_true.mpr ⟨w, hw, by simp [htask, hplace, hv]⟩
  simp [runsFreeAt, hready] at h

private theorem readyRest_keeps (q : Stepping) (t : Task) (stp : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (fa : Bool) (fd : FailedInput)
    (ha : MemberAgentsMatch q.s) (hw : MemberWaitsUnowed q.s)
    (hs : q.s.runningAgents.Pairwise OccBefore)
    (ht : ∀ u ∈ (taskWithId q.s t.id).toList,
      memberStanding u t.«at» = true → stp.agent = (stepAt u t.«at»).1.agent)
    (hf : OweAllowed q.s t.id t.«at») :
    let b := HandGroup.readyRest q t stp claim mb c reason ended fa fd
    MemberAgentsMatch b.s ∧ MemberWaitsUnowed b.s ∧ b.s.runningAgents.Pairwise OccBefore := by
  let entry := max (highestEntry q.s.runs stp.role) (roleEntry q.s.entries stp.role) + 1
  let o : Owe := { (default : Owe) with
    claim, role := stp.role, task := t.id, place := t.«at», phase := stp.phase, entry, movedBack := mb,
    report := c, reason, failed := fd, fromAgentWait := fa, groupReports := q.carry }
  have keep (a : Stepping) (ha : MemberAgentsMatch a.s) (hw : MemberWaitsUnowed a.s)
      (hs : a.s.runningAgents.Pairwise OccBefore)
      (ht : ∀ u ∈ (taskWithId a.s t.id).toList,
        memberStanding u t.«at» = true → stp.agent = (stepAt u t.«at»).1.agent)
      (hf : OweAllowed a.s t.id t.«at») :
      let b := tellEnded (rememberRunningAgent (owe a EffectOweTask o) t stp claim) ended
      MemberAgentsMatch b.s ∧ MemberWaitsUnowed b.s ∧ b.s.runningAgents.Pairwise OccBefore := by
    let owed := owe a EffectOweTask o
    have hA : MemberAgentsMatch owed.s := by
      unfold owed
      rw [owe_eq]
      exact ha
    have hS : owed.s.runningAgents.Pairwise OccBefore := by
      unfold owed
      rw [owe_eq]
      exact hs
    have hT : ∀ u ∈ (taskWithId owed.s t.id).toList,
        memberStanding u t.«at» = true → stp.agent = (stepAt u t.«at»).1.agent := by
      unfold owed
      rw [owe_eq]
      exact ht
    have hW := owe_keeps (q := a) EffectOweTask o hw hf
    obtain ⟨hA', hS'⟩ := rememberRunningAgent_keeps (q := owed) (t := t) stp claim hA hS hT
    have hW' : MemberWaitsUnowed (rememberRunningAgent owed t stp claim).s := by
      unfold rememberRunningAgent
      split <;> exact hW
    simp only
    rw [tellEnded_spec]
    exact ⟨hA', hW', hS'⟩
  by_cases hrev : (stp.role == Reviewer) = true
  · simp only [HandGroup.readyRest, hrev, ↓reduceIte]
    exact keep _ ha hw hs ht hf
  · simp only [HandGroup.readyRest, hrev, ↓reduceIte]
    exact keep _ ha hw hs ht hf

private theorem enterReady_keeps (q : Stepping) (t : Task) (stp : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (fa : Bool) (fd : FailedInput)
    (hn : stp.phase ≠ Merging) (ha : MemberAgentsMatch q.s) (hw : MemberWaitsUnowed q.s)
    (hs : q.s.runningAgents.Pairwise OccBefore)
    (ht : ∀ u ∈ (taskWithId q.s t.id).toList,
      memberStanding u t.«at» = true → stp.agent = (stepAt u t.«at»).1.agent)
    (hf : fa = true → OweAllowed q.s t.id t.«at») :
    let b := enterReady q t stp claim mb c reason ended fa fd
    MemberAgentsMatch b.s ∧ MemberWaitsUnowed b.s ∧ b.s.runningAgents.Pairwise OccBefore := by
  let a := HandGroup.readyHead q t stp fa
  have hfields : a.s.tasks = q.s.tasks ∧ a.s.generation = q.s.generation ∧
      a.s.ownArchitect = q.s.ownArchitect ∧ a.s.owed = q.s.owed := by
    unfold a
    cases fa
    · simp only [HandGroup.readyHead]
      obtain ⟨rows, he⟩ := Rows.EnterExact.rowsIf_eq
        (if grouped t = true then mootAgentMember q t.id t.«at» Core.EntrySuperseded
          else mootAgentTask q t.id Core.EntrySuperseded) t stp
      rw [he]
      split
      · rw [Rows.EnterExact.mootAgentMember_spec]
        exact ⟨rfl, rfl, rfl, rfl⟩
      · rw [Rows.EnterExact.mootAgentTask_spec]
        exact ⟨rfl, rfl, rfl, rfl⟩
    · exact ⟨rfl, rfl, rfl, rfl⟩
  obtain ⟨hT, hG, hA, hO⟩ := hfields
  have hR : a.s.runningAgents = q.s.runningAgents := (HandGroup.readyHead_known_agents q t stp fa).2
  have hW : ∀ w ∈ a.s.agentWaiters, w ∈ q.s.agentWaiters := HandGroup.readyHead_waiters_sub q t stp fa
  have hframe : ∀ id, taskWithId a.s id = taskWithId q.s id := fun id => by simp only [taskWithId, hT]
  have hfree : OweAllowed a.s t.id t.«at» := by
    intro w hm hv u hu hst hkey hplace
    by_cases hfa : fa = true
    · rw [hframe] at hu
      exact hf hfa w (hW w hm) ((valid_wait_frame hT hG hA w).symm.trans hv) u hu hst hkey hplace
    · have hb : fa = false := Bool.eq_false_iff.mpr hfa
      change w ∈ (HandGroup.readyHead q t stp fa).s.agentWaiters at hm
      have hm' : w ∈ (HandGroup.readyHead q t stp false).s.agentWaiters := by simpa only [hb] using hm
      exact False.elim (HandGroup.readyHead_false_waiters q t stp w hm' ⟨hkey.symm, hplace.symm⟩)
  simp only
  rw [HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ hn]
  rw [Workflow.mootOwed_eq]
  refine readyRest_keeps _ t stp claim mb c reason ended fa fd ?_ ?_ ?_ ?_ hfree
  · refine memberAgents_frame ha hT (fun x ho => ?_)
    change x ∈ a.s.runningAgents at ho
    rwa [hR] at ho
  · refine memberWaits_frame hw hT hG hA hW (fun z hz => ?_)
    have ho : z ∈ a.s.owed := (List.mem_filter.mp hz).1
    rwa [hO] at ho
  · change a.s.runningAgents.Pairwise OccBefore
    rwa [hR]
  · intro u hu hm
    change u ∈ (taskWithId a.s t.id).toList at hu
    rw [hframe] at hu
    exact ht u hu hm

private theorem standing_wait_valid {s : State} {w : AgentWaiter} {t : Task}
    (ht : taskWithId s w.task = some t) (hm : memberStanding t w.place = true) :
    invalidAgentWait s w = "" ↔ w.generation = s.generation ∧ WantsWait s t w ∧ tookReport t w.place = false := by
  rw [← staleWait_eq]
  unfold staleWait
  by_cases hg : w.generation = s.generation
  · cases hTaken : tookReport t w.place <;>
      simp [hg, ht, hm, hTaken, Core.EntrySuperseded, Core.NoLongerWanted]
  · simp [hg, Core.RunEnd]

private theorem lookup_of_mem {s : State} {id : String} {t : Task}
    (h : t ∈ (taskWithId s id).toList) : taskWithId s id = some t := by
  cases he : taskWithId s id with
  | none => simp [he] at h
  | some u =>
    have hs : t = u := by simpa [he] using h
    subst u
    rfl

private structure MemberReads (a b : State) : Prop where
  generation : b.generation = a.generation
  old : ∀ {id p u}, taskWithId b id = some u → memberStanding u p = true →
    ∃ t, taskWithId a id = some t ∧ memberStanding t p = true ∧
      stepAt u p = stepAt t p ∧ claimOf b u p = claimOf a t p ∧
      (tookReport u p = false → tookReport t p = false)

private theorem MemberReads.valid {a b : State} (h : MemberReads a b) {w : AgentWaiter} {t : Task}
    (ht : taskWithId b w.task = some t) (hs : memberStanding t w.place = true)
    (hv : invalidAgentWait b w = "") :
    ∃ u, taskWithId a w.task = some u ∧ memberStanding u w.place = true ∧ invalidAgentWait a w = "" := by
  obtain ⟨u, hu, hst, hp, hc, hTaken⟩ := h.old ht hs
  obtain ⟨hg, hr, hUntaken⟩ := (standing_wait_valid ht hs).mp hv
  exact ⟨u, hu, hst, (standing_wait_valid hu hst).mpr
    ⟨hg.trans h.generation, by simpa only [WantsWait, hp, hc] using hr, hTaken hUntaken⟩⟩

private theorem MemberReads.keeps {a b : State} (h : MemberReads a b)
    (ha : MemberAgentsMatch a) (hw : MemberWaitsUnowed a) (hu : CurrentWaitKeysUnique a)
    (hr : ∀ x ∈ b.runningAgents, x ∈ a.runningAgents)
    (hs : b.agentWaiters.Sublist a.agentWaiters) (hos : ∀ o ∈ b.owed, o ∈ a.owed) :
    MemberAgentsMatch b ∧ MemberWaitsUnowed b ∧ CurrentWaitKeysUnique b := by
  refine ⟨?_, ?_, hu.sublist h.generation hs⟩
  · intro o ho u hlook hm
    obtain ⟨t, ht, hst, hstep, _, _⟩ := h.old (lookup_of_mem hlook) hm
    rw [hstep]
    exact ha o (hr o ho) t (by simp [ht]) hst
  · intro w hm hv t hlook hst o ho hk
    obtain ⟨u, hu, hst, hv⟩ := h.valid (lookup_of_mem hlook) hst hv
    exact hw w (hs.subset hm) hv u (by simp [hu]) hst o (hos o ho) hk
private theorem currentWaitKeys_put {a b : State} {l : List AgentWaiter} (w : AgentWaiter)
    (cmp : AgentWaiter → AgentWaiter → Ordering) (hu : CurrentWaitKeysUnique a)
    (hg : b.generation = a.generation) (hs : l.Sublist a.agentWaiters)
    (hq : b.agentWaiters = put l w cmp)
    (hf : ∀ v ∈ l, ¬ (v.task = w.task ∧ v.place = w.place)) : CurrentWaitKeysUnique b := by
  unfold CurrentWaitKeysUnique at hu ⊢
  rw [pairwise_filter_iff] at hu ⊢
  rw [hq, hg]
  apply put_pairwise_fresh cmp (hu.sublist hs)
  intro v hv
  exact ⟨fun _ _ => hf v hv, fun _ _ hk => hf v hv ⟨hk.1.symm, hk.2.symm⟩⟩

private theorem waitMember_keeps_unique {q : Stepping} (t : Task) (p : Int64) (stp : LineStep)
    (start : Owe) (since : Core.Time) (hu : CurrentWaitKeysUnique q.s) :
    CurrentWaitKeysUnique (waitMember q t p stp start since).s := by
  obtain ⟨hg, _, _⟩ := HandGroup.waitMember_fields q t p stp start since
  obtain ⟨_, _, _, w, cmp, -, -, -, -, -, hq, -, -, -, hwt, hwp, _, -⟩ :=
    Rows.EnterExact.waitMember_shape q t p stp start since
  refine currentWaitKeys_put w cmp hu hg List.filter_sublist hq ?_
  intro v hv hk
  simpa [hk.1.trans hwt, hk.2.trans hwp] using (List.mem_filter.mp hv).2

private theorem waitAgent_keeps_unique (q : Stepping) (t : Task) (stp : LineStep) (start : Owe)
    (since : Core.Time) (hu : CurrentWaitKeysUnique q.s) : CurrentWaitKeysUnique (waitAgent q t stp start since).s := by
  obtain ⟨_, _, _, w, cmp, -, -, -, -, -, hq, -, -, -, hwt, _⟩ :=
    Rows.EnterExact.waitAgent_shape q t stp start since
  refine currentWaitKeys_put w cmp hu ?_ List.filter_sublist hq ?_
  · rw [waitAgent_eq]
  · intro v hv hk
    simpa [hk.1.trans hwt] using (List.mem_filter.mp hv).2

private theorem setAgentWaitFailure_keeps (q : Stepping) (ep : Core.EffectID) (f : FailedInput)
    (ha : MemberAgentsMatch q.s) (hw : MemberWaitsUnowed q.s)
    (hu : CurrentWaitKeysUnique q.s) (hn : NoGroupedTaskAgentWait q.s) :
    let b := (setAgentWaitFailure q ep f).s
    MemberAgentsMatch b ∧ MemberWaitsUnowed b ∧ CurrentWaitKeysUnique b ∧ NoGroupedTaskAgentWait b := by
  rcases Rows.EnterExact.setAgentWaitFailure_cases q ep f with ⟨_, he⟩ | ⟨j, hj, _, he⟩
  · simp only [he]
    exact ⟨ha, hw, hu, hn⟩
  · simp only [he]
    refine ⟨ha, ?_, ?_, hn⟩
    · intro w hm hv t hlook hs o ho hk
      rcases List.mem_or_eq_of_mem_set hm with hm | rfl
      · exact hw w hm hv t hlook hs o ho hk
      · exact hw q.s.agentWaiters[j] (List.getElem_mem hj) hv t hlook hs o ho hk
    · unfold CurrentWaitKeysUnique at hu ⊢
      rw [pairwise_filter_iff, List.pairwise_iff_getElem] at hu ⊢
      intro k l hk hl hkl
      simp only [List.length_set] at hk hl
      have hpair := hu k l hk hl hkl
      rw [List.getElem_set, List.getElem_set]
      split <;> split
      · omega
      · rename_i heq _
        subst k
        exact hpair
      · rename_i _ heq
        subst l
        exact hpair
      · exact hpair

private theorem startMemberWait_keeps (q : Stepping) (ti i : Nat)
    (hi : i < q.s.agentWaiters.length) (ha : MemberAgentsMatch q.s)
    (hw : MemberWaitsUnowed q.s) (hu : CurrentWaitKeysUnique q.s)
    (hn : NoGroupedTaskAgentWait q.s) (hs : q.s.runningAgents.Pairwise OccBefore)
    (hlookup : taskWithId q.s q.s.agentWaiters[i].task = some (q.s.tasks.getD ti default))
    (hm : memberStanding (q.s.tasks.getD ti default) q.s.agentWaiters[i].place = true)
    (hv : invalidAgentWait q.s q.s.agentWaiters[i] = "") :
    let b := (startMemberWait q ti i).s
    MemberAgentsMatch b ∧ MemberWaitsUnowed b ∧ CurrentWaitKeysUnique b ∧ NoGroupedTaskAgentWait b ∧
      b.runningAgents.Pairwise OccBefore ∧ b.tasks = q.s.tasks := by
  let w := q.s.agentWaiters[i]
  let t := q.s.tasks.getD ti default
  let stp := (stepAt t w.place).1
  let c : Core.Close := {
    kind := "start", subject := agentWaitSubject q.s.issue w, episode := w.episode, outcome := Core.Started }
  let closed := (emit q { (default : Effect) with kind := EffectClose, close := c }).2
  let afterClose := removeAgentWait closed i
  let a := { afterClose with carry := w.start.groupReports }
  let b := enterReady a (memberView t w.place) stp w.claim w.start.movedBack w.start.report w.start.reason
    default true w.start.failed
  have hid : t.id = w.task := by
    have ht := hlookup
    unfold taskWithId at ht
    have hFound := List.find?_some ht
    change (t.id == w.task) = true at hFound
    exact beq_iff_eq.mp hFound
  have hg := (memberStanding_parts hm).2.2
  have hsp := mem_groupOf_isStepPlace (isStepPlace_of_grouped hg.1) hg.2
  have hnmerge := (isStepPlace_eq_true hsp).2.2
  have hkey := hu.eraseIdx hi (invalidAgentWait_current hv)
  have hfree : OweAllowed a.s t.id w.place := by
    intro u hu' hv' _ _ _ ht' hp'
    change u ∈ q.s.agentWaiters.take i ++ q.s.agentWaiters.drop (i + 1) at hu'
    rw [← List.eraseIdx_eq_take_drop_succ] at hu'
    change invalidAgentWait q.s u = "" at hv'
    exact hkey u hu' (invalidAgentWait_current hv') ⟨ht'.symm.trans hid, hp'.symm⟩
  have hstep (u : Task) (hlu : u ∈ (taskWithId a.s t.id).toList)
      (_ : memberStanding u w.place = true) : stp.agent = (stepAt u w.place).1.agent := by
    change u ∈ (taskWithId q.s t.id).toList at hlu
    rw [hid, hlookup] at hlu
    change u ∈ (some t).toList at hlu
    have he : u = t := by simpa only [Option.toList_some, List.mem_singleton] using hlu
    subst u
    rfl
  have hwa : MemberWaitsUnowed a.s := removeAgentWait_keeps (q := closed) i hw
  obtain ⟨ha', hw', hs'⟩ := enterReady_keeps a (memberView t w.place) stp w.claim w.start.movedBack
    w.start.report w.start.reason default true w.start.failed hnmerge ha hwa hs hstep (fun _ => hfree)
  have hb : b.s.tasks = a.s.tasks := Rows.enterReady_tasks_eq _ _ _ _ _ _ _ _ _ _ hnmerge
  have hsub : b.s.agentWaiters.Sublist q.s.agentWaiters := by
    dsimp only [b]
    rw [HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ hnmerge, HandGroup.readyRest_waiters, Workflow.mootOwed_eq]
    change (q.s.agentWaiters.take i ++ q.s.agentWaiters.drop (i + 1)).Sublist q.s.agentWaiters
    rw [← List.eraseIdx_eq_take_drop_succ]
    exact List.eraseIdx_sublist _ _
  have hfield : b.s.generation = q.s.generation ∧ b.s.ownArchitect = q.s.ownArchitect := by
    dsimp only [b]
    rw [HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ hnmerge, Workflow.mootOwed_eq]
    unfold HandGroup.readyRest
    rw [tellEnded_spec, rememberRunningAgent_spec]
    dsimp only
    rw [owe_eq]
    split <;> exact ⟨rfl, rfl⟩
  have hb' : b.s.tasks = q.s.tasks := hb
  have hu' := CurrentWaitKeysUnique.sublist (a := q.s) (b := b.s) hu hfield.1 hsub
  have hn' : NoGroupedTaskAgentWait b.s := by
    unfold NoGroupedTaskAgentWait at hn ⊢
    rw [hb']
    exact hn
  have h : MemberAgentsMatch b.s ∧ MemberWaitsUnowed b.s ∧ CurrentWaitKeysUnique b.s ∧ NoGroupedTaskAgentWait b.s ∧
      b.s.runningAgents.Pairwise OccBefore ∧ b.s.tasks = q.s.tasks :=
    ⟨ha', hw', hu', hn', hs', hb'⟩
  simpa only [startMemberWait, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some,
    w, t, stp, c, afterClose, a, b] using h

structure MemberFacts (agentMatch unowedWaits uniqueWaits plainTaskWait orderedAgents : Prop) : Prop where
  agents : agentMatch
  unowed : unowedWaits
  unique : uniqueWaits
  taskWait : plainTaskWait
  order : orderedAgents

/-- A change to notices, effects or other fields these predicates do not read leaves the bundle unchanged. -/
abbrev MemberInv (s : State) : Prop :=
  MemberFacts (MemberAgentsMatch s) (MemberWaitsUnowed s) (CurrentWaitKeysUnique s) (NoGroupedTaskAgentWait s)
    (s.runningAgents.Pairwise OccBefore)

theorem MemberInv.ownedKeysUnique {s : State} (h : MemberInv s) : CurrentOwnedKeysUnique s :=
  h.unique.owned

theorem startFromMember_keeps {q : Stepping} {i : Nat} {out : State} {effs : List Effect}
    (hr : StartReady q.s i) (hm : memberStanding
      (q.s.tasks.getD (taskIndex q.s.tasks (q.s.agentWaiters.getD i default).task).1 default)
      (q.s.agentWaiters.getD i default).place = true)
    (h : StartFromMember q i out effs) (hI : MemberInv q.s) : MemberInv out := by
  let ti := (taskIndex q.s.tasks (q.s.agentWaiters.getD i default).task).1
  have iLt : i < q.s.agentWaiters.length := by
    apply Nat.lt_of_not_le
    intro hi
    have h := hr.1
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hi] at h
    exact h rfl
  have hv : invalidAgentWait q.s (q.s.agentWaiters.getD i default) = "" :=
    (staleWait_eq _ _).symm.trans hr.2.2.1
  have ht : taskWithId q.s (q.s.agentWaiters.getD i default).task = some (q.s.tasks.getD ti default) := by
    rw [taskWithId_eq, invalidAgentWait_found hv, if_pos rfl]
  let w := q.s.agentWaiters.getD i default
  let T := q.s.tasks.getD ti default
  let M := memberView T w.place
  let stp := (stepAt T w.place).1
  obtain ⟨_, _, hg, hp⟩ := memberStanding_parts hm
  have hn : stp.phase ≠ Merging :=
    (isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp)).2.2
  have hn' : (stp.phase == Merging) = false := beq_eq_false_iff_ne.mpr hn
  have hTake : (stp.phase == Merging && takesMergeAtMove q.s M) = false := by
    simp only [hn', Bool.false_and]
  have hBase : (stp.phase == Merging && M.pullState == PullRequestMerged && M.pullMergedIntoIssueBase) = false := by
    simp only [hn', Bool.false_and]
  have hactual := startsMember q i
  unfold StartFromMember at h hactual
  dsimp only at h hactual
  have he := (h.2.2 hTake hBase).1
  have ha := (hactual.2.2 hTake hBase).1
  rw [he.trans ha.symm]
  have hget : q.s.agentWaiters.getD i default = q.s.agentWaiters[i] := by
    simp [List.getD_eq_getElem?_getD, iLt]
  change memberStanding (q.s.tasks.getD ti default) (q.s.agentWaiters.getD i default).place = true at hm
  rw [hget] at ht hm hv
  obtain ⟨hA, hW, hU, hN, hS, _⟩ :=
    startMemberWait_keeps q ti i iLt hI.agents hI.unowed hI.unique hI.taskWait hI.order ht hm hv
  exact ⟨hA, hW, hU, hN, hS⟩

private theorem startFromMember_keeps_clear {q : Stepping} {i : Nat} {out : State} {effs : List Effect}
    (hr : StartReady q.s i) (hm : memberStanding
      (q.s.tasks.getD (taskIndex q.s.tasks (q.s.agentWaiters.getD i default).task).1 default)
      (q.s.agentWaiters.getD i default).place = true)
    (h : StartFromMember q i out effs) (hI : MemberClearInv q.s) : MemberClearInv out := by
  let w := q.s.agentWaiters.getD i default
  let ti := (taskIndex q.s.tasks w.task).1
  let t := q.s.tasks.getD ti default
  let m := memberView t w.place
  let stp := (stepAt t w.place).1
  have hv : invalidAgentWait q.s w = "" := (staleWait_eq _ _).symm.trans hr.2.2.1
  have hf := invalidAgentWait_found hv
  have hid : t.id = w.task := (C5Frames.taskIndex_found hf).2.2
  have ht : taskWithId q.s w.task = some t := by rw [taskWithId_eq, hf, if_pos rfl]
  obtain ⟨_, hWait, hg, hp⟩ := memberStanding_parts hm
  have hn : stp.phase ≠ Merging :=
    (isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp)).2.2
  have hTake : (stp.phase == Merging && takesMergeAtMove q.s m) = false := by simp [hn]
  have hBase : (stp.phase == Merging && m.pullState == PullRequestMerged && m.pullMergedIntoIssueBase) = false := by
    simp [hn]
  unfold StartFromMember at h
  dsimp only at h
  rw [(h.2.2 hTake hBase).1]
  refine hI.addsAtEmptyWait t.id rfl rfl rfl ?_ ?_ ?_ ?_ rfl
  · rw [← List.eraseIdx_eq_take_drop_succ]
    exact List.eraseIdx_sublist _ _
  · intro o ho
    rcases List.mem_append.mp ho with ho | ho
    · exact Or.inl (List.mem_filter.mp ho).1
    · obtain rfl := List.mem_singleton.mp ho
      exact Or.inr rfl
  · intro o ho
    unfold startedAgents at ho
    split at ho
    · exact ((Rows.EnterExact.mem_put _ _ _).2 o ho).imp id (congrArg AgentOccupant.task)
    · exact Or.inl ho
  · intro v hv
    rw [hid, ht, Option.toList_some, List.mem_singleton] at hv
    subst v
    exact hWait

private theorem replace_ungrouped_keeps {a b : State} {x : String} {X : Task}
    (hI : MemberInv a) (hf : (taskIndex a.tasks x).2 = true) (hX : X.id = x)
    (ht : b.tasks = a.tasks.set (taskIndex a.tasks x).1 X) (hg : grouped X = false)
    (hgen : b.generation = a.generation) (harch : b.ownArchitect = a.ownArchitect)
    (hws : (b.agentWaiters.filter fun w => w.task != x).Sublist a.agentWaiters)
    (hra : ∀ o ∈ b.runningAgents, o ∈ a.runningAgents ∨ o.task = x)
    (hos : ∀ o ∈ b.owed, o ∈ a.owed ∨ o.task = x)
    (hs : b.runningAgents.Pairwise OccBefore) (hu : CurrentWaitKeysUnique b) : MemberInv b := by
  obtain ⟨hi, _, hid⟩ := C5Frames.taskIndex_found hf
  have hids : b.tasks.map (·.id) = a.tasks.map (·.id) := by
    rw [ht]
    exact C5Frames.map_id_set (by rw [hX, hid])
  have hself : taskWithId b x = some X := by
    rw [taskWithId_eq, taskIndex_map hids, hf, if_pos rfl, ht]
    simp [List.getD_eq_getElem?_getD, hi]
  have hother (id : String) (hx : id ≠ x) : taskWithId b id = taskWithId a id := by
    rw [taskWithId_eq, taskWithId_eq, taskIndex_map hids]
    split
    · rename_i hfound
      have hid' := (C5Frames.taskIndex_found hfound).2.2
      have hij : (taskIndex a.tasks x).1 ≠ (taskIndex a.tasks id).1 := by
        intro he
        rw [he, hid'] at hid
        exact hx hid
      simp only [ht, List.getD_eq_getElem?_getD, List.getElem?_set_ne hij]
    · rfl
  have hn : ∀ p, memberStanding X p = false := fun p => by simp [memberStanding, hg]
  have hread : MemberReads a b := by
    refine ⟨hgen, ?_⟩
    intro id p U hu hst
    by_cases hx : id = x
    · rw [hx, hself] at hu
      cases hu
      simp [hn] at hst
    · exact ⟨U, (hother id hx).symm.trans hu, hst, rfl, by simp [claimOf, harch], fun h => h⟩
  refine ⟨?_, ?_, hu, ?_, hs⟩
  · intro o ho T hlook hst
    rcases hra o ho with ho | hx
    · obtain ⟨U, hu, hst, hstp, _, _⟩ := hread.old (lookup_of_mem hlook) hst
      rw [hstp]
      exact hI.agents o ho U (by simp [hu]) hst
    · rw [hx, hself] at hlook
      have he : T = X := by simpa using hlook
      subst T
      simp [hn] at hst
  · intro w hwm hv T hlook hst o ho hk
    rcases hos o ho with ho | hx
    · obtain ⟨U, hu, hst, hv⟩ := hread.valid (lookup_of_mem hlook) hst hv
      have hne : w.task ≠ x := by
        intro he
        rw [he, hself] at hlook
        have hT : T = X := by simpa using hlook
        subst T
        simp [hn] at hst
      exact hI.unowed w (hws.subset (List.mem_filter.mpr ⟨hwm, by simpa using hne⟩)) hv U
        (by simp [hu]) hst o ho hk
    · rw [← hk, hx, hself] at hlook
      have he : T = X := by simpa using hlook
      subst T
      simp [hn] at hst
  · intro T hm hwait
    rw [ht] at hm
    rcases List.mem_or_eq_of_mem_set hm with hm | rfl
    · exact hI.taskWait T hm hwait
    · exact hg

private theorem startedAgents_adds (s : State) (t : Task) (stp : LineStep) (claim : String)
    (hs : s.runningAgents.Pairwise OccBefore) :
    (startedAgents s t stp claim).Pairwise OccBefore ∧
      ∀ o ∈ startedAgents s t stp claim, o ∈ s.runningAgents ∨ o.task = t.id := by
  unfold startedAgents
  split
  · exact ⟨StartAgent.put_pairwise_occ hs _, fun o ho =>
      ((Rows.EnterExact.mem_put _ _ _).2 o ho).imp id (fun h => congrArg AgentOccupant.task h)⟩
  · exact ⟨hs, fun _ h => Or.inl h⟩

private theorem heldRetroAgents_adds (s : State) (t : Task)
    (hs : s.runningAgents.Pairwise OccBefore) :
    (heldRetroAgents s t).Pairwise OccBefore ∧
      ∀ o ∈ heldRetroAgents s t, o ∈ s.runningAgents ∨ o.task = t.id := by
  unfold heldRetroAgents
  split
  · exact startedAgents_adds _ _ _ _ hs
  · exact ⟨hs, fun _ h => Or.inl h⟩

theorem startFromOwn_keeps {q : Stepping} {i : Nat} {out : State} {effs : List Effect}
    (hr : StartReady q.s i) (hm : memberStanding
      (q.s.tasks.getD (taskIndex q.s.tasks (q.s.agentWaiters.getD i default).task).1 default)
      (q.s.agentWaiters.getD i default).place = false)
    (h : StartFromOwn q i out effs) (hI : MemberInv q.s) : MemberInv out := by
  let w := q.s.agentWaiters.getD i default
  let ti := (taskIndex q.s.tasks w.task).1
  let t := q.s.tasks.getD ti default
  let stp := (stepAt t t.«at»).1
  let t₀ := { t with wait := "" }
  let held := retroHoldOf q.s t₀
  let waiting := if HoldPoint t₀ then { t₀ with retroHeldTold := [] } else t₀
  let take := stp.phase == Merging && takesMergeAtMove q.s waiting
  let base := stp.phase == Merging && waiting.pullState == PullRequestMerged && waiting.pullMergedIntoIssueBase
  have hv : invalidAgentWait q.s w = "" := (staleWait_eq _ _).symm.trans hr.2.2.1
  have hfound := invalidAgentWait_found hv
  obtain ⟨_, hmem, hid⟩ := C5Frames.taskIndex_found hfound
  have hg : grouped t = false := hI.taskWait _ hmem (invalidAgentWait_waits hv hm)
  have hWaitingLine : waiting.line = t.line := by unfold waiting; split <;> rfl
  have hWaitingPlace : waiting.«at» = t.«at» := by unfold waiting; split <;> rfl
  have hg' : grouped waiting = false := (grouped_congr hWaitingLine hWaitingPlace).trans hg
  have hi' : waiting.id = w.task := by unfold waiting; split <;> exact hid
  have hsub : (q.s.agentWaiters.take i ++ q.s.agentWaiters.drop (i + 1)).Sublist q.s.agentWaiters := by
    rw [← List.eraseIdx_eq_take_drop_succ]
    exact List.eraseIdx_sublist _ _
  unfold StartFromOwn at h
  dsimp only at h
  by_cases hheld : held.2 = true
  · rw [(h.1 hheld).1]
    obtain ⟨hord, hA⟩ := heldRetroAgents_adds q.s t hI.order
    let fresh := !t₀.retroHeldTold.contains held.1.code
    let X := { t₀ with
      state := TaskHeldForChildren
      retroHeldTold := if fresh = true then sortStrings (t₀.retroHeldTold ++ [held.1.code]) else t₀.retroHeldTold }
    exact replace_ungrouped_keeps (a := q.s) (X := X) hI hfound hid rfl
      ((grouped_congr (u := X) (t := t) rfl rfl).trans hg) rfl rfl (List.filter_sublist.trans hsub)
      (fun o ho => (hA o ho).imp id (fun h => h.trans hid)) (fun _ ho => Or.inl ho) hord (hI.unique.sublist rfl hsub)
  · have hheld' : held.2 = false := Bool.eq_false_iff.mpr hheld
    by_cases htake : take = true
    · rw [(h.2.1 hheld' htake).1]
      let X := { waiting with state := TaskVerifying }
      exact replace_ungrouped_keeps (a := q.s) (X := X) hI hfound hi' rfl
        ((grouped_congr (u := X) (t := t) hWaitingLine hWaitingPlace).trans hg)
        rfl rfl (List.filter_sublist.trans hsub)
        (fun _ ho => Or.inl ho) (fun _ ho => Or.inl (List.mem_filter.mp ho).1) hI.order (hI.unique.sublist rfl hsub)
    · have htake' : take = false := Bool.eq_false_iff.mpr htake
      by_cases hbase : base = true
      · rw [(h.2.2.1 hheld' htake' hbase).1]
        exact replace_ungrouped_keeps (a := q.s) (X := waiting) hI hfound hi' rfl hg' rfl rfl (List.filter_sublist.trans hsub)
          (fun _ ho => Or.inl ho) (fun _ ho => Or.inl (List.mem_filter.mp ho).1) hI.order (hI.unique.sublist rfl hsub)
      · have hbase' : base = false := Bool.eq_false_iff.mpr hbase
        rw [(h.2.2.2 hheld' htake' hbase').1]
        obtain ⟨hord, hA⟩ := startedAgents_adds q.s t stp w.claim hI.order
        refine replace_ungrouped_keeps (a := q.s) (X := waiting) hI hfound hi' rfl hg' rfl rfl (List.filter_sublist.trans hsub)
          (fun o ho => (hA o ho).imp id (fun h => h.trans hid)) ?_ hord (hI.unique.sublist rfl hsub)
        intro o ho
        rcases List.mem_append.mp ho with ho | ho
        · exact Or.inl (List.mem_filter.mp ho).1
        · obtain rfl := List.mem_singleton.mp ho
          exact Or.inr hid

private theorem startPass_preserves (P : State → Prop)
    (keep : ∀ {q : Stepping} {i out effs}, StartReady q.s i → StartFrom q i out effs → P q.s → P out)
    {point : Option WorkPoint} :
    ∀ n i q out, StartPass point n i q out → P q.s → P out.s
  | 0, _, q, out, he, h => by
    change out = q at he
    rwa [he]
  | n + 1, i, q, out, hp, h => by
    by_cases hr : StartReady q.s i ∧ Names point q.s i
    · obtain ⟨b, effs, hs, hp'⟩ := hp.1 hr
      exact startPass_preserves P keep n i _ out hp' (keep hr.1 hs h)
    · exact startPass_preserves P keep n (i + 1) q out (hp.2 hr) h

private theorem startPass_keeps {point : Option WorkPoint} :
    ∀ n i q out, StartPass point n i q out → MemberInv q.s → MemberInv out.s := by
  apply startPass_preserves MemberInv
  intro q i out effs hr h hI
  cases hm : memberStanding (q.s.tasks.getD (taskIndex q.s.tasks (q.s.agentWaiters.getD i default).task).1 default)
      (q.s.agentWaiters.getD i default).place
  · exact startFromOwn_keeps hr hm (h.1 hm) hI
  · exact startFromMember_keeps hr hm (h.2 hm) hI

theorem reconciled_keeps (s : State) (at_ : Core.Time) (h : MemberInv s) :
    MemberInv (reconciled s at_).s := by
  have hsub : (reconciled s at_).s.agentWaiters.Sublist s.agentWaiters := List.filter_sublist
  exact ⟨h.agents, memberWaits_frame h.unowed rfl rfl rfl hsub.subset (fun _ ho => ho),
    h.unique.sublist rfl hsub, h.taskWait, h.order⟩

private theorem agentAvailable_keeps_clauses (s : State) (e : Event) (he : e.kind = EventAgentAvailable)
    (hI : MemberInv s) : MemberInv (step s e).1 := by
  by_cases hg : e.agentGeneration = s.generation
  · obtain ⟨hlinger, hstart⟩ := agent_available s e he hg
    cases hl : s.lingers
    · exact startPass_keeps _ 0 _ _ (hstart hl) (reconciled_keeps s e.«at» hI)
    · rw [hlinger hl]
      exact reconciled_keeps s e.«at» hI
  · have hEq : step s e = (s, []) := by
      simp [step, he, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, agentAvailable, hg]
    rw [hEq]
    exact hI

private theorem workPoint_keeps_clauses (s : State) (e : Event) (he : e.kind = EventWorkPoint)
    (hp : e.point.kind = "start") (hI : MemberInv s) : MemberInv (step s e).1 := by
  obtain ⟨hlinger, hstart⟩ := start_point s e he hp
  cases hl : s.lingers
  · exact startPass_keeps _ 0 _ _ (hstart hl) hI
  · rw [hlinger hl]
    exact hI

private theorem MemberInv.frame {a b : State} (h : MemberInv a) (ht : b.tasks = a.tasks)
    (hg : b.generation = a.generation) (hc : b.ownArchitect = a.ownArchitect)
    (hr : b.runningAgents.Sublist a.runningAgents) (hw : b.agentWaiters.Sublist a.agentWaiters)
    (ho : ∀ o ∈ b.owed, o ∈ a.owed) : MemberInv b :=
  ⟨memberAgents_frame h.agents ht hr.subset, memberWaits_frame h.unowed ht hg hc hw.subset ho,
    h.unique.sublist hg hw, by unfold NoGroupedTaskAgentWait; rw [ht]; exact h.taskWait,
    h.order.sublist hr⟩

private theorem MemberInv.tellEnded {q : Stepping} (h : MemberInv q.s) (n : Notice) :
    MemberInv (tellEnded q n).s := by
  rw [tellEnded_spec]
  exact h.frame rfl rfl rfl (List.Sublist.refl _) (List.Sublist.refl _) (fun _ ho => ho)

private theorem MemberInv.mootOwed {q : Stepping} (h : MemberInv q.s) (m : Owed → Bool) (why : Core.Withdrawal) :
    MemberInv (mootOwed q m why).s := by
  rw [Workflow.mootOwed_eq]
  exact h.frame rfl rfl rfl (List.Sublist.refl _) (List.Sublist.refl _) (fun _ ho => (List.mem_filter.mp ho).1)

theorem MemberInv.closeOwed {q : Stepping} (h : MemberInv q.s) (m : Owed → Bool) (why : String) :
    MemberInv (closeOwed q m why).s := by
  rw [closeOwed_eq]
  exact h.frame rfl rfl rfl (List.Sublist.refl _) (List.Sublist.refl _) (fun _ ho => (List.mem_filter.mp ho).1)

theorem MemberInv.mootAgentMember {q : Stepping} (h : MemberInv q.s) (x : String) (p : Int64)
    (why : Core.Withdrawal) : MemberInv (mootAgentMember q x p why).s := by
  rw [Rows.EnterExact.mootAgentMember_spec]
  exact h.frame rfl rfl rfl (List.Sublist.refl _) List.filter_sublist (fun _ ho => ho)

theorem MemberInv.mootAgentTask {q : Stepping} (h : MemberInv q.s) (x : String) (why : Core.Withdrawal) :
    MemberInv (mootAgentTask q x why).s := by
  rw [Rows.EnterExact.mootAgentTask_spec]
  exact h.frame rfl rfl rfl (List.Sublist.refl _) List.filter_sublist (fun _ ho => ho)

theorem MemberInv.removeAgentWait {q : Stepping} (h : MemberInv q.s) (i : Nat) :
    MemberInv (Workflow.removeAgentWait q i).s := by
  have hs : (Workflow.removeAgentWait q i).s.agentWaiters.Sublist q.s.agentWaiters := by
    unfold Workflow.removeAgentWait
    rw [← List.eraseIdx_eq_take_drop_succ]
    exact List.eraseIdx_sublist _ _
  exact h.frame rfl rfl rfl (List.Sublist.refl _) hs (fun _ ho => ho)

private theorem forgetRunningAgent_sublist (q : Stepping) (x : String) :
    (Workflow.forgetRunningAgent q x).s.runningAgents.Sublist q.s.runningAgents := by
  unfold Workflow.forgetRunningAgent
  split
  · exact List.Sublist.refl _
  · split
    · exact List.filter_sublist
    · exact List.Sublist.refl _

private theorem forgetRunningAgent_absent (q : Stepping) (x : String) (hk : q.s.runningAgentsKnown = true)
    (o : AgentOccupant) (ho : o ∈ (forgetRunningAgent q x).s.runningAgents) : o.task ≠ x := by
  intro he
  unfold forgetRunningAgent at ho
  simp only [hk, Bool.not_true, Bool.false_eq_true, ↓reduceIte] at ho
  split at ho
  · simpa [he] using (List.mem_filter.mp ho).2
  · rename_i hn
    exact hn (List.any_eq_true.mpr ⟨o, ho, by simp [he]⟩)

private theorem MemberClearInv.forgetRunningAgent {q : Stepping} (h : MemberClearInv q.s) (x : String) :
    MemberClearInv (Workflow.forgetRunningAgent q x).s := by
  rw [forgetRunningAgent_spec]
  exact h.frame rfl rfl rfl (List.Sublist.refl _) (fun _ ho => ho) (forgetRunningAgent_sublist q x).subset rfl

theorem MemberInv.forgetRunningAgent {q : Stepping} (h : MemberInv q.s) (x : String) :
    MemberInv (Workflow.forgetRunningAgent q x).s := by
  rw [forgetRunningAgent_spec]
  exact h.frame rfl rfl rfl (forgetRunningAgent_sublist q x) (List.Sublist.refl _) (fun _ ho => ho)

theorem MemberInv.forgetMember {q : Stepping} (h : MemberInv q.s) (x : String) (p : Int64) :
    MemberInv (Workflow.forgetMember q x p).s := by
  unfold Workflow.forgetMember
  split
  · exact h
  · exact h.frame rfl rfl rfl List.filter_sublist (List.Sublist.refl _) (fun _ ho => ho)

theorem MemberInv.rememberRunningAgent {q : Stepping} {t : Task} (h : MemberInv q.s) (stp : LineStep) (claim : String)
    (hstep : ∀ u ∈ (taskWithId q.s t.id).toList,
      memberStanding u t.«at» = true → stp.agent = (stepAt u t.«at»).1.agent) :
    MemberInv (rememberRunningAgent q t stp claim).s := by
  obtain ⟨ha, hs⟩ := rememberRunningAgent_keeps (q := q) (t := t) stp claim h.agents h.order hstep
  rw [rememberRunningAgent_spec] at ha hs ⊢
  exact ⟨ha, h.unowed, h.unique, h.taskWait, hs⟩

theorem MemberInv.waitMember {q : Stepping} (h : MemberInv q.s) (t : Task) (p : Int64) (stp : LineStep)
    (start : Owe) (since : Core.Time)
    (hfree : ∀ o ∈ q.s.owed, o.task = t.id → o.place ≠ p) :
    MemberInv (waitMember q t p stp start since).s := by
  obtain ⟨ha, hw⟩ := waitMember_keeps (q := q) (t := t) (p := p) (stp := stp) start since h.agents h.unowed hfree
  refine ⟨ha, hw, waitMember_keeps_unique t p stp start since h.unique, ?_, ?_⟩
  · unfold NoGroupedTaskAgentWait
    rw [(HandGroup.waitMember_fields q t p stp start since).2.1]
    exact h.taskWait
  · exact h.order.sublist (HandGroup.waitMember_agents_sublist q t p stp start since)

private theorem readyHead_waiters_sublist (q : Stepping) (t : Task) (stp : LineStep) (fa : Bool) :
    (HandGroup.readyHead q t stp fa).s.agentWaiters.Sublist q.s.agentWaiters := by
  cases fa
  · simp only [HandGroup.readyHead]
    obtain ⟨rows, he⟩ := Rows.EnterExact.rowsIf_eq
      (if grouped t = true then mootAgentMember q t.id t.«at» Core.EntrySuperseded
        else mootAgentTask q t.id Core.EntrySuperseded) t stp
    rw [he]
    split
    · rw [Rows.EnterExact.mootAgentMember_spec]
      exact List.filter_sublist
    · rw [Rows.EnterExact.mootAgentTask_spec]
      exact List.filter_sublist
  · exact List.Sublist.refl _

theorem enterReady_keeps_members (q : Stepping) (t : Task) (stp : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (fa : Bool) (fd : FailedInput)
    (hn : stp.phase ≠ Merging) (h : MemberInv q.s)
    (ht : ∀ u ∈ (taskWithId q.s t.id).toList,
      memberStanding u t.«at» = true → stp.agent = (stepAt u t.«at»).1.agent)
    (hf : fa = true → OweAllowed q.s t.id t.«at») :
    MemberInv (enterReady q t stp claim mb c reason ended fa fd).s := by
  let b := enterReady q t stp claim mb c reason ended fa fd
  obtain ⟨ha, hw, hs⟩ :=
    enterReady_keeps q t stp claim mb c reason ended fa fd hn h.agents h.unowed h.order ht hf
  have hT : b.s.tasks = q.s.tasks := Rows.enterReady_tasks_eq _ _ _ _ _ _ _ _ _ _ hn
  have hSub : b.s.agentWaiters.Sublist q.s.agentWaiters := by
    unfold b
    rw [HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ hn, HandGroup.readyRest_waiters, Workflow.mootOwed_eq]
    exact readyHead_waiters_sublist q t stp fa
  have hfields : b.s.generation = q.s.generation ∧ b.s.ownArchitect = q.s.ownArchitect := by
    unfold b
    rw [HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ hn, Workflow.mootOwed_eq]
    unfold HandGroup.readyRest
    rw [tellEnded_spec, rememberRunningAgent_spec]
    dsimp only
    rw [owe_eq]
    split <;>
      cases fa <;> simp only [HandGroup.readyHead, Rows.EnterExact.rowsIf] <;>
      repeat' first | split | rw [Rows.EnterExact.mootAgentMember_spec] | rw [Rows.EnterExact.mootAgentTask_spec]
    all_goals constructor <;> first | rfl | trivial
  exact ⟨ha, hw, h.unique.sublist hfields.1 hSub,
    by unfold NoGroupedTaskAgentWait; rw [hT]; exact h.taskWait, hs⟩

theorem enterMember_keeps_members (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff)
    (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput) (h : MemberInv q.s)
    (ht : taskWithId q.s t.id = some t) (hp : isStepPlace t p = true)
    (hf : fa = true → OweAllowed q.s t.id p) :
    MemberInv (enterMember q t p mb c reason told fa fd).s := by
  rw [Rows.EnterExact.enterMember_cases]
  split
  · have hAccept := (h.mootAgentMember t.id p Core.EntrySuperseded).mootOwed
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
    dsimp only
    split <;> rw [tellEnded_spec] <;> exact hAccept
  · split
    · unfold Rows.EnterExact.memberBusyBlock
      let m := fun o : Owed => o.task == t.id && o.place == p
      let rows := Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1
      let a := mootOwed rows m Core.EntrySuperseded
      obtain ⟨r, hr⟩ := Rows.EnterExact.rowsIf_eq q (memberView t p) (stepAt t p).1
      have hrows : MemberInv rows.s := by unfold rows; rw [hr]; exact h
      have ha := hrows.mootOwed m Core.EntrySuperseded
      have hfree : ∀ o ∈ a.s.owed, o.task = t.id → o.place ≠ p := by
        intro o ho ht hp
        unfold a at ho
        rw [Workflow.mootOwed_eq] at ho
        have hno := (List.mem_filter.mp ho).2
        simp [m, ht, hp] at hno
      exact (ha.waitMember t p (stepAt t p).1 (Rows.EnterExact.memberWaitOwe q t p mb c reason fd a.carry)
        a.«at» hfree).tellEnded told
    · refine enterReady_keeps_members _ _ _ _ _ _ _ _ _ _ (isStepPlace_eq_true hp).2.2 h ?_ hf
      intro u hu _
      change u ∈ (taskWithId q.s t.id).toList at hu
      rw [ht] at hu
      have he : u = t := by simpa using hu
      subst u
      rfl

private theorem enterMember_accepting_keeps_clear (q : Stepping) (t : Task) (p : Int64) (mb : Bool)
    (c : Handoff) (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput)
    (ha : ((stepAt t p).1.phase == Accepting) = true) (h : MemberClearInv q.s) :
    MemberClearInv (enterMember q t p mb c reason told fa fd).s := by
  rw [Rows.EnterExact.enterMember_cases, if_pos ha]
  have hAccept := (h.mootAgentMember t.id p Core.EntrySuperseded).mootOwed
    (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
  dsimp only
  split <;> rw [tellEnded_spec] <;> exact hAccept

theorem enterMembers_keeps_members (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (q : Stepping) (ended : Notice), MemberInv q.s →
      taskWithId q.s t.id = some t → (∀ p ∈ ps, isStepPlace t p = true) →
      MemberInv (enterMembers q t mb c reason ps ended).s
  | [], _, _, h, _, _ => h
  | p :: ps, q, ended, h, ht, hP => by
    let a := enterMember q t p mb c reason ended false default
    have hp := hP p List.mem_cons_self
    have hread : taskWithId a.s t.id = some t := by
      unfold taskWithId
      rw [Rows.enterMember_tasks _ _ _ _ _ _ _ _ _ hp]
      exact ht
    exact enterMembers_keeps_members t mb c reason ps a default
      (enterMember_keeps_members _ _ _ _ _ _ _ _ _ h ht hp (by intro he; cases he)) hread
      (fun y hy => hP y (List.mem_cons_of_mem _ hy))

private theorem handMembers_keeps_members (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (q : Stepping), ti < q.s.tasks.length → C5Frames.DistinctTasks q.s →
      MemberInv q.s → ps.Nodup → (∀ p ∈ ps, isStepPlace (q.s.tasks.getD ti default) p = true) →
      (∀ p ∈ ps, ∀ w ∈ q.s.agentWaiters, w.task = (q.s.tasks.getD ti default).id →
        w.place = p → w.episode ≠ 0) → MemberInv (handMembers ti start ps q).s
  | [], _, _, _, h, _, _, _ => h
  | p :: ps, q, hi, hd, h, hnd, hp, howned => by
    let t := q.s.tasks.getD ti default
    have hpp := hp p List.mem_cons_self
    have hps : ∀ y ∈ ps, isStepPlace t y = true := fun y hy => hp y (List.mem_cons_of_mem _ hy)
    have hnd' := List.nodup_cons.mp hnd
    simp only [handMembers]
    by_cases hs : memberStarted q.s t p = true
    · simpa only [t, hs, ↓reduceIte] using handMembers_keeps_members ti start ps q hi hd h hnd'.2 hps
        (fun y hy => howned y (List.mem_cons_of_mem _ hy))
    · have hs' : memberStarted q.s (q.s.tasks.getD ti default) p = false := Bool.eq_false_iff.mpr hs
      simp only [hs', Bool.false_eq_true, ↓reduceIte]
      let a := enterMember q t p start.movedBack start.report start.reason default true start.failed
      have hf : taskWithId q.s t.id = some t := by
        rw [taskWithId_eq, C5Frames.taskIndex_nodup hd hi]
        rfl
      have hfree : OweAllowed q.s t.id p := by
        intro w hw hvalid u htask hstanding hkey hplace
        have hlookup : taskWithId q.s w.task = some u := by
          cases hread : taskWithId q.s w.task with
          | none => simp [hread] at htask
          | some v =>
            have hu : u = v := by simpa only [hread, Option.toList_some, List.mem_singleton] using htask
            exact congrArg some hu.symm
        have hg := ((standing_wait_valid hlookup hstanding).mp hvalid).1
        have he := howned p List.mem_cons_self w hw hkey.symm hplace.symm
        exact (hs (HandGroup.memberStarted_of_wait hw hkey.symm hplace.symm he hg)).elim
      have ht : a.s.tasks = q.s.tasks := Rows.enterMember_tasks _ _ _ _ _ _ _ _ _ hpp
      have ha : MemberInv a.s :=
        enterMember_keeps_members q t p start.movedBack start.report start.reason default true start.failed
          h hf hpp (fun _ => hfree)
      refine handMembers_keeps_members ti start ps a (by rwa [ht]) (by simpa [C5Frames.DistinctTasks, ht] using hd)
        ha hnd'.2 (by simpa only [ht] using hps) ?_
      intro y hy w hw hkey hplace
      rw [ht] at hkey
      rcases (HandGroup.enterMember_adds q t p _ _ _ _ _ _ hpp).2.2.1 w hw with hOld | ⟨_, hNew⟩
      · exact howned y (List.mem_cons_of_mem _ hy) w hOld hkey hplace
      · exact (hnd'.1 (hplace.symm.trans hNew ▸ hy)).elim

private theorem handGroup_keeps_members (q : Stepping) (ti : Nat) (start : Owe)
    (hi : ti < q.s.tasks.length) (hd : C5Frames.DistinctTasks q.s) (h : MemberInv q.s)
    (hg : grouped (q.s.tasks.getD ti default) = true) (hw : ∀ w ∈ q.s.agentWaiters, w.episode ≠ 0) :
    MemberInv (handGroup q ti start).s := by
  unfold handGroup
  exact handMembers_keeps_members ti _ _ _ hi hd h (groupOf_nodup _)
    (fun _ hp => mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp)
    (fun _ _ w hm _ _ => hw w hm)

private theorem filter_put_sublist {α : Type} [Inhabited α] (f : α → Bool) (l : List α) (v : α)
    (cmp : α → α → Ordering) (hv : f v = false) : ((put l v cmp).filter f).Sublist l := by
  have set_sub : ∀ (xs : List α) i, ((xs.set i v).filter f).Sublist xs := by
    intro xs
    induction xs with
    | nil => intro i; simp
    | cons x xs ih =>
      intro i
      cases i with
      | zero =>
        change ((v :: xs).filter f).Sublist (x :: xs)
        simpa [hv] using (List.filter_sublist (p := f) (l := xs)).cons x
      | succ i =>
        change ((x :: xs.set i v).filter f).Sublist (x :: xs)
        cases hx : f x
        · simpa [hx] using (ih i).cons x
        · simpa [hx] using (ih i).cons_cons x
  unfold put
  rcases binarySearchFunc l v cmp with ⟨i, b⟩
  cases b
  · simp only [Bool.false_eq_true, ↓reduceIte]
    have he : (v :: l.drop i).filter f = (l.drop i).filter f := by simp [hv]
    rw [List.filter_append, he, ← List.filter_append, List.take_append_drop]
    exact List.filter_sublist
  · exact set_sub l i

theorem waitAgent_keeps_members (q : Stepping) (t : Task) (stp : LineStep) (start : Owe) (since : Core.Time)
    (hI : MemberInv q.s) (hf : (taskIndex q.s.tasks t.id).2 = true) (hg : grouped t = false) :
    MemberInv (waitAgent q t stp start since).s := by
  obtain ⟨_, _, _, w, cmp, -, -, -, -, -, hq, -, -, -, hwt, _⟩ :=
    Rows.EnterExact.waitAgent_shape q t stp start since
  have hW : ((waitAgent q t stp start since).s.agentWaiters.filter fun u => u.task != t.id).Sublist
      q.s.agentWaiters := by
    rw [hq]
    exact (filter_put_sublist (fun u => u.task != t.id) _ w cmp (by simp [hwt])).trans List.filter_sublist
  let X := { t with wait := WaitAgent }
  refine replace_ungrouped_keeps hI hf (X := X) rfl ?_
    ((grouped_congr (u := X) (t := t) rfl rfl).trans hg) ?_ ?_ hW ?_ ?_ ?_
    (waitAgent_keeps_unique q t stp start since hI.unique)
  all_goals
    rw [waitAgent_eq] <;> first | rfl | (intro o ho; exact Or.inl ho) | exact hI.order

private theorem ordinaryReady_keeps_members (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (stp : LineStep)
    (hT : AwaitAgentRepeat.Takes s start ti stp) (hg : grouped (s.tasks.getD ti default) = false)
    (hI : MemberInv s) : MemberInv (AwaitAgentRepeat.owes s at_ start ti stp).s := by
  let t := s.tasks.getD ti default
  let a := AwaitAgentRepeat.owes s at_ start ti stp
  have hf : (taskIndex s.tasks start.task).2 = true := by rw [hT.1]
  obtain ⟨hi, _, hid⟩ := C5Frames.taskIndex_found hf
  rw [hT.1] at hi hid
  have hIDX : taskIndex s.tasks t.id = (ti, true) := by rw [hid, hT.1]
  have hf' : (taskIndex s.tasks t.id).2 = true := congrArg Prod.snd hIDX
  let r := enterReady { s, effects := [], «at» := at_, carry := start.groupReports } t stp start.claim
    start.movedBack start.report start.reason default true start.failed
  have hRaw : r.s.agentWaiters = s.agentWaiters := enterReady_agentWaiters _ _ _ _ _ _ _ _ _
  have hW : a.s.agentWaiters = s.agentWaiters := by
    change (clearOwedHandOffWait { r with carry := [] } ti 0).s.agentWaiters = s.agentWaiters
    unfold clearOwedHandOffWait
    split <;> exact hRaw
  have hwSub : (a.s.agentWaiters.filter fun u => u.task != t.id).Sublist s.agentWaiters := by
    rw [hW]
    exact List.filter_sublist
  by_cases hm : stp.phase = Merging
  · obtain ⟨_, hr, hc, ht, how, hg'⟩ := StartAgent.owes_merge_fields s at_ start ti stp hm
    have hO : ∀ o ∈ a.s.owed, o ∈ s.owed ∨ o.task = t.id := fun o ho =>
      if he : o.task = t.id then Or.inr he else Or.inl (how o ho he)
    have hSub : a.s.runningAgents.Sublist s.runningAgents := by
      rw [hr]
      split
      · exact forgetRunningAgent_sublist _ _
      · exact List.Sublist.refl _
    have hA : ∀ o ∈ a.s.runningAgents, o ∈ s.runningAgents ∨ o.task = t.id :=
      fun o ho => Or.inl (hSub.subset ho)
    have hS := hI.order.sublist hSub
    rcases ht with ht | ht
    · split at ht
      · let X := { t with wait := "" }
        refine replace_ungrouped_keeps hI hf' (X := X) rfl ?_
          ((grouped_congr (u := X) (t := t) rfl rfl).trans hg) hg' hc hwSub hA hO hS
          (hI.unique.sublist hg' (by rw [hW]))
        rw [hIDX]
        exact ht
      · refine replace_ungrouped_keeps hI hf' (X := t) rfl ?_ hg hg' hc hwSub hA hO hS
          (hI.unique.sublist hg' (by rw [hW]))
        rw [ht, hIDX]
        simp [t, List.getD_eq_getElem?_getD, hi]
    · let X := { t with state := TaskVerifying }
      exact replace_ungrouped_keeps hI hf' (X := X) rfl ht
        ((grouped_congr (u := X) (t := t) rfl rfl).trans hg) hg' hc hwSub hA hO hS
        (hI.unique.sublist hg' (by rw [hW]))
  · obtain ⟨ht, _, hc, ⟨n, hn, _, _, ho⟩, hr, hg'⟩ := StartAgent.owes_fields s at_ start ti stp hm
    have hO : ∀ o ∈ a.s.owed, o ∈ s.owed ∨ o.task = t.id := by
      intro o hmem
      rw [ho] at hmem
      rcases List.mem_append.mp hmem with hmem | hmem
      · exact Or.inl (List.mem_filter.mp hmem).1
      · obtain rfl := List.mem_singleton.mp hmem
        exact Or.inr hn
    have hAgents : a.s.runningAgents.Pairwise OccBefore ∧
        (∀ o ∈ a.s.runningAgents, o ∈ s.runningAgents ∨ o.task = t.id) := by
      rw [hr]
      split
      · exact ⟨hI.order, fun _ ho => Or.inl ho⟩
      · refine ⟨StartAgent.put_pairwise_occ hI.order _, ?_⟩
        intro o ho
        rcases (Rows.EnterExact.mem_put _ _ _).2 o ho with ho | rfl
        · exact Or.inl ho
        · exact Or.inr rfl
    let X := { t with wait := "" }
    refine replace_ungrouped_keeps hI hf' (X := X) rfl ?_
      ((grouped_congr (u := X) (t := t) rfl rfl).trans hg) hg' hc hwSub hAgents.2 hO hAgents.1
      (hI.unique.sublist hg' (by rw [hW]))
    rw [hIDX]
    exact ht

private theorem awaitAgent_keeps_members (s : State) (at_ : Core.Time) (start : Owe)
    (hI : MemberInv s) (hd : C5Frames.DistinctTasks s) (hOwn : ∀ w ∈ s.agentWaiters, w.episode ≠ 0) :
    MemberInv (awaitAgent s at_ start).1 := by
  rcases AwaitAgentRepeat.awaitAgent_cases s at_ start with he | ⟨ti, stp, hT, hg, _, _, he⟩ |
      ⟨ti, stp, since, hT, hg, _, he⟩ | ⟨ti, stp, hT, hg, he⟩
  · rw [he]
    exact hI
  · rw [he]
    exact ordinaryReady_keeps_members s at_ start ti stp hT hg hI
  · rw [he]
    let t := s.tasks.getD ti default
    let q : Stepping := { s, effects := [], «at» := at_ }
    let x := forgetRunningAgent (mootOwed q (fun o => o.task == t.id && o.place == t.«at» &&
      o.role == stp.role) Core.EntrySuperseded) t.id
    have hX : MemberInv x.s := (hI.mootOwed _ _).forgetRunningAgent _
    have hTasks : x.s.tasks = s.tasks := by unfold x; rw [forgetRunningAgent_spec, Workflow.mootOwed_eq]
    have hf : (taskIndex s.tasks start.task).2 = true := by rw [hT.1]
    have hid := (C5Frames.taskIndex_found hf).2.2
    rw [hT.1] at hid
    have hFound : (taskIndex x.s.tasks t.id).2 = true := by rw [hTasks, hid, hT.1]
    unfold AwaitAgentRepeat.held
    exact waitAgent_keeps_members x t stp _ since hX hFound hg
  · rw [he]
    have hf : (taskIndex s.tasks start.task).2 = true := by rw [hT.1]
    have hi := (C5Frames.taskIndex_found hf).1
    rw [hT.1] at hi
    exact handGroup_keeps_members _ ti start hi hd hI hg hOwn

private def withoutMember (s : State) (x : String) : State :=
  { s with
    tasks := s.tasks.filter (·.id != x),
    runningAgents := s.runningAgents.filter (·.task != x), agentWaiters := s.agentWaiters.filter (·.task != x) }

private theorem withoutMember_lookup (s : State) (x id : String) :
    taskWithId (withoutMember s x) id = if id = x then none else taskWithId s id := by
  unfold taskWithId withoutMember
  dsimp only
  induction s.tasks with
  | nil => split <;> rfl
  | cons a as ih =>
    by_cases ha : a.id = x
    · by_cases hid : id = x
      · simpa [List.find?_cons, ha, hid] using ih
      · have hn : a.id ≠ id := by rw [ha]; exact Ne.symm hid
        have hkey : (x == id) = false := beq_eq_false_iff_ne.mpr (Ne.symm hid)
        simpa [List.find?_cons, ha, hid, hn, hkey] using ih
    · by_cases hid : id = x
      · simpa [List.find?_cons, ha, hid] using ih
      · by_cases h : a.id = id
        · simp [List.find?_cons, ha, hid, h]
        · simpa [List.find?_cons, ha, hid, h] using ih

private theorem invalidAgentWait_lookup_frame {a b : State} (w : AgentWaiter)
    (ht : taskWithId b w.task = taskWithId a w.task)
    (hg : b.generation = a.generation) (hc : b.ownArchitect = a.ownArchitect) :
    invalidAgentWait b w = invalidAgentWait a w := by
  simp only [← staleWait_eq, staleWait, hg, ht]
  split
  · rfl
  · cases h : taskWithId a w.task with
    | none => rfl
    | some t =>
      have he : WantsWait b t w ↔ WantsWait a t w := by simp only [WantsWait, claimOf, hc]
      simp only [he]

private structure MemberExceptFacts (otherMembers orderedAgents plainTaskWait uniqueKeys : Prop) : Prop where
  others : otherMembers
  order : orderedAgents
  taskWait : plainTaskWait
  unique : uniqueKeys

private abbrev MemberExcept (s : State) (x : String) : Prop :=
  MemberExceptFacts (MemberInv (withoutMember s x)) (s.runningAgents.Pairwise OccBefore)
    (NoGroupedTaskAgentWait s) (CurrentWaitKeysUnique s)

private theorem MemberInv.except {s : State} (h : MemberInv s) (x : String) : MemberExcept s x := by
  have hread : MemberReads s (withoutMember s x) := by
    refine ⟨rfl, ?_⟩
    intro id p u hu hp
    rw [withoutMember_lookup] at hu
    split at hu
    · cases hu
    · exact ⟨u, hu, hp, rfl, rfl, fun h => h⟩
  obtain ⟨hA, hW, hU⟩ := hread.keeps h.agents h.unowed h.unique
    List.filter_sublist.subset List.filter_sublist (fun _ ho => ho)
  exact ⟨⟨hA, hW, hU, fun t ht => h.taskWait t (List.mem_filter.mp ht).1,
    h.order.filter _⟩, h.order, h.taskWait, h.unique⟩

private theorem MemberExcept.restore {s : State} {x : String} (h : MemberExcept s x)
    (ha : ∀ o ∈ s.runningAgents, o.task = x → ∀ t ∈ (taskWithId s x).toList, memberStanding t o.place = false)
    (hw : ∀ w ∈ s.agentWaiters, w.task = x → validMemberWait s w = false) : MemberInv s := by
  have hlookup (id : String) (hid : id ≠ x) : taskWithId (withoutMember s x) id = taskWithId s id := by
    rw [withoutMember_lookup, if_neg hid]
  refine ⟨?_, ?_, h.unique, h.taskWait, h.order⟩
  · intro o ho t ht hp
    by_cases he : o.task = x
    · rw [he] at ht
      rw [ha o ho he t ht] at hp
      contradiction
    · exact h.others.agents o (List.mem_filter.mpr ⟨ho, by simp [he]⟩) t
        (by rw [hlookup o.task he]; exact ht) hp
  · intro w hm hv t htask hst o ho hk
    have hvalid : validMemberWait s w = true := by
      have h := lookup_of_mem htask
      simp [validMemberWait, hv, h, hst]
    have hne : w.task ≠ x := by
      intro he
      rw [hw w hm he] at hvalid
      contradiction
    have hV : invalidAgentWait (withoutMember s x) w = "" :=
      (invalidAgentWait_lookup_frame w (hlookup _ hne) rfl rfl).trans hv
    exact h.others.unowed w (List.mem_filter.mpr ⟨hm, by simp [hne]⟩) hV t
      (by rw [hlookup _ hne]; exact htask) hst o ho hk

private theorem filter_set_excluded (x : String) (t : Task) (ht : t.id = x) :
    ∀ (l : List Task) (i : Nat), (l.getD i default).id = x →
      (l.set i t).filter (·.id != x) = l.filter (·.id != x)
  | [], _, _ => by simp
  | u :: _, 0, hu => by
    change u.id = x at hu
    simp [ht, hu]
  | u :: l, i + 1, hu => by
    change (l.getD i default).id = x at hu
    change ((u :: l.set i t).filter (·.id != x)) = (u :: l).filter (·.id != x)
    simp only [List.filter_cons, filter_set_excluded x t ht l i hu]

private theorem MemberExcept.setTask {q : Stepping} {x : String} {t : Task} (h : MemberExcept q.s x)
    (hf : (taskIndex q.s.tasks x).2 = true) (ht : t.id = x)
    (hw : t.wait = WaitAgent → grouped t = false) :
    MemberExcept { q.s with tasks := q.s.tasks.set (taskIndex q.s.tasks x).1 t } x := by
  have hTasks := filter_set_excluded x t ht q.s.tasks (taskIndex q.s.tasks x).1
    (C5Frames.taskIndex_found hf).2.2
  refine ⟨h.others.frame hTasks rfl rfl (List.Sublist.refl _) (List.Sublist.refl _) (fun _ ho => ho), h.order, ?_, h.unique⟩
  intro T hmem hwait
  rcases List.mem_or_eq_of_mem_set hmem with hmem | rfl
  · exact h.taskWait T hmem hwait
  · exact hw hwait

private theorem MemberExcept.mootAgentTask {q : Stepping} {x : String} (h : MemberExcept q.s x)
    (why : Core.Withdrawal) : MemberExcept (mootAgentTask q x why).s x := by
  rw [Rows.EnterExact.mootAgentTask_spec]
  refine ⟨h.others.frame rfl rfl rfl (List.Sublist.refl _) ?_ (fun _ ho => ho), h.order, h.taskWait,
    h.unique.sublist rfl List.filter_sublist⟩
  simpa only [withoutMember, List.filter_filter, Bool.and_self] using
    (List.Sublist.refl (q.s.agentWaiters.filter (·.task != x)))

private theorem MemberExcept.forget {q : Stepping} {x : String} (h : MemberExcept q.s x) :
    MemberExcept (forgetRunningAgent q x).s x := by
  have hs := forgetRunningAgent_sublist q x
  have hmasked : (withoutMember (forgetRunningAgent q x).s x).runningAgents.Sublist
      (withoutMember q.s x).runningAgents :=
    hs.filter (fun o : AgentOccupant => o.task != x)
  rw [forgetRunningAgent_spec] at hmasked ⊢
  exact ⟨h.others.frame rfl rfl rfl hmasked (List.Sublist.refl _) (fun _ ho => ho), h.order.sublist hs,
    h.taskWait, h.unique⟩

private theorem MemberExcept.mootOwed {q : Stepping} {x : String} (h : MemberExcept q.s x)
    (m : Owed → Bool) (why : Core.Withdrawal) : MemberExcept (mootOwed q m why).s x := by
  rw [Workflow.mootOwed_eq]
  exact ⟨h.others.frame rfl rfl rfl (List.Sublist.refl _) (List.Sublist.refl _)
    (fun _ ho => (List.mem_filter.mp ho).1), h.order, h.taskWait, h.unique⟩

private theorem MemberExcept.restore_without {s : State} {x : String} (h : MemberExcept s x)
    (hra : ∀ o ∈ s.runningAgents, o.task ≠ x) (hws : ∀ w ∈ s.agentWaiters, w.task ≠ x) : MemberInv s :=
  h.restore (fun o ho hx => (hra o ho hx).elim) (fun w hw hx => (hws w hw hx).elim)

private theorem MemberExcept.restore_nonstanding {s : State} {x : String} {t : Task} (h : MemberExcept s x)
    (ht : taskWithId s x = some t) (hN : ∀ p, memberStanding t p = false) : MemberInv s := by
  refine h.restore ?_ ?_
  · intro o ho he u hu
    rw [ht] at hu
    have hEq : u = t := by simpa using hu
    subst u
    exact hN o.place
  · intro w hw he
    simp [validMemberWait, he, ht, hN]

private theorem lookup_set_member {s : State} {u : Task} {x : String}
    (hf : (taskIndex s.tasks x).2 = true) (hx : u.id = x) :
    taskWithId { s with tasks := s.tasks.set (taskIndex s.tasks x).1 u } x = some u := by
  obtain ⟨ht, _, hid⟩ := C5Frames.taskIndex_found hf
  have hids : (s.tasks.set (taskIndex s.tasks x).1 u).map (·.id) = s.tasks.map (·.id) :=
    C5Frames.map_id_set (hid.trans hx.symm)
  rw [taskWithId_eq, taskIndex_map hids, hf, if_pos rfl]
  simp [List.getD_eq_getElem?_getD, ht]

private theorem enterGroup_keeps_members (q : Stepping) (t : Task) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (h : MemberExcept q.s t.id) (hf : (taskIndex q.s.tasks t.id).2 = true)
    (hg : grouped t = true) (hw : t.wait ≠ WaitAgent) (hra : ∀ o ∈ q.s.runningAgents, o.task ≠ t.id) :
    MemberInv (enterGroup q t mb c reason ended).s := by
  let T := { t with groupTaken := [], groupReturnTo := 0 }
  let a := { q with s.tasks := q.s.tasks.set (taskIndex q.s.tasks t.id).1 T }
  let b := mootAgentTask a t.id Core.EntrySuperseded
  have he : MemberExcept a.s t.id := h.setTask hf rfl (fun h' => (hw h').elim)
  have hb : MemberExcept b.s t.id := he.mootAgentTask Core.EntrySuperseded
  have hAgents : ∀ o ∈ b.s.runningAgents, o.task ≠ t.id := by
    unfold b
    rw [Rows.EnterExact.mootAgentTask_spec]
    exact hra
  have hWaiters : ∀ w ∈ b.s.agentWaiters, w.task ≠ t.id := by
    unfold b
    rw [Rows.EnterExact.mootAgentTask_spec]
    intro w hmem
    exact bne_iff_ne.mp (List.mem_filter.mp hmem).2
  have hClean : MemberInv b.s := hb.restore_without hAgents hWaiters
  have hT : taskWithId b.s t.id = some T := by
    unfold b
    rw [Rows.EnterExact.mootAgentTask_spec]
    exact lookup_set_member hf rfl
  have hsp : isStepPlace T T.«at» = true :=
    isStepPlace_of_grouped ((grouped_congr (u := T) (t := t) rfl rfl).trans hg)
  unfold enterGroup
  exact enterMembers_keeps_members T mb c reason (groupOf T) b ended hClean hT
    (fun p hp => mem_groupOf_isStepPlace hsp hp)

private theorem MemberExcept.same {a b : State} {x : String} (h : MemberExcept a x) (ht : b.tasks = a.tasks)
    (hg : b.generation = a.generation) (hc : b.ownArchitect = a.ownArchitect)
    (hr : b.runningAgents = a.runningAgents) (hw : b.agentWaiters = a.agentWaiters)
    (ho : ∀ o ∈ b.owed, o ∈ a.owed) : MemberExcept b x := by
  refine ⟨h.others.frame (by simp only [withoutMember, ht]) hg hc ?_ ?_ ho, ?_, ?_,
    h.unique.sublist hg (by rw [hw])⟩
  · simp only [withoutMember, hr]; exact List.Sublist.refl _
  · simp only [withoutMember, hw]; exact List.Sublist.refl _
  · rw [hr]; exact h.order
  · unfold NoGroupedTaskAgentWait; rw [ht]; exact h.taskWait

private theorem lookup_found_fields {s : State} {x : String} {t : Task} (h : taskWithId s x = some t) :
    (taskIndex s.tasks x).2 = true ∧ s.tasks.getD (taskIndex s.tasks x).1 default = t := by
  rw [taskWithId_eq] at h
  split at h
  · rename_i hf
    exact ⟨hf, Option.some.inj h⟩
  · cases h

theorem rememberHeldRetroAgent_keeps_members (q : Stepping) (x : String) (hI : MemberInv q.s) :
    MemberInv (rememberHeldRetroAgent q x).s := by
  let t := q.s.tasks.getD (taskIndex q.s.tasks x).1 default
  by_cases hs : t.state = TaskHeldForChildren
  · by_cases hf : (taskIndex q.s.tasks x).2 = true
    · have hid := (C5Frames.taskIndex_found hf).2.2
      have hl : taskWithId q.s x = some t := by rw [taskWithId_eq, hf]; rfl
      have hr := rememberHeldRetroAgent_agents q x t hf rfl hs
      obtain ⟨ra, he⟩ := rememberHeldRetroAgent_eq q x
      rw [he] at hr
      change ra = heldRetroAgents q.s t at hr
      rw [he, hr]
      obtain ⟨hOrder, hA⟩ := heldRetroAgents_adds q.s t hI.order
      refine ⟨?_, hI.unowed, hI.unique, hI.taskWait, hOrder⟩
      intro o ho u hu hm
      rcases hA o ho with ho | he
      · exact hI.agents o ho u hu hm
      · change u ∈ (taskWithId q.s o.task).toList at hu
        rw [he, hid, hl] at hu
        have hu' : u = t := by simpa using hu
        subst u
        simp [memberStanding, hs, TaskHeldForChildren, TaskRunning, TaskHeld] at hm
    · have hf' : (taskIndex q.s.tasks x).2 = false := Bool.eq_false_iff.mpr hf
      have h : rememberHeldRetroAgent q x = q := by
        unfold rememberHeldRetroAgent
        cases hk : q.s.runningAgentsKnown <;> simp [hk, hf']
      rw [h]
      exact hI
  · rw [rememberHeldRetroAgent_other q x hs]
    exact hI

private theorem rememberHeldRetroAgent_keeps_clear (q : Stepping) (x : String) (hI : MemberInv q.s)
    (hC : MemberClearInv q.s)
    (hEmpty : ∀ t ∈ (taskWithId q.s x).toList, t.state = TaskHeldForChildren → t.wait = "") :
    MemberClearInv (rememberHeldRetroAgent q x).s := by
  let t := q.s.tasks.getD (taskIndex q.s.tasks x).1 default
  by_cases hs : t.state = TaskHeldForChildren
  · by_cases hf : (taskIndex q.s.tasks x).2 = true
    · have hid : t.id = x := (C5Frames.taskIndex_found hf).2.2
      have hl : taskWithId q.s x = some t := by rw [taskWithId_eq, hf]; rfl
      have hr := rememberHeldRetroAgent_agents q x t hf rfl hs
      obtain ⟨ra, he⟩ := rememberHeldRetroAgent_eq q x
      rw [he] at hr
      change ra = heldRetroAgents q.s t at hr
      rw [he, hr]
      refine hC.addsAtEmptyWait x rfl rfl rfl (List.Sublist.refl _) (fun _ ho => Or.inl ho) ?_ ?_ rfl
      · intro o ho
        exact ((heldRetroAgents_adds q.s t hI.order).2 o ho).imp id (fun h => h.trans hid)
      · intro u hu
        rw [hl, Option.toList_some, List.mem_singleton] at hu
        subst u
        exact hEmpty t (by simp [hl]) hs
    · have hf' : (taskIndex q.s.tasks x).2 = false := Bool.eq_false_iff.mpr hf
      have he : rememberHeldRetroAgent q x = q := by
        unfold rememberHeldRetroAgent
        cases hk : q.s.runningAgentsKnown <;> simp [hk, hf']
      rwa [he]
  · rw [rememberHeldRetroAgent_other q x hs]
    exact hC

private theorem enterMerge_keeps_members (q : Stepping) (t : Task) (stp : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (hI : MemberInv q.s)
    (ht : taskWithId q.s t.id = some t) (hg : grouped t = false) (hm : stp.phase = Merging) :
    MemberInv (enterReady q t stp claim mb c reason ended false default).s := by
  obtain ⟨hf, hT⟩ := lookup_found_fields ht
  let ti := (taskIndex q.s.tasks t.id).1
  have hi := (C5Frames.taskIndex_found hf).1
  have hSet : q.s.tasks = q.s.tasks.set ti t := by
    rw [← hT]
    simp [ti, List.getD_eq_getElem?_getD, hi]
  have hSub : (readyEntryWaiters q.s t).Sublist q.s.agentWaiters := by
    unfold readyEntryWaiters
    split <;> exact List.filter_sublist
  have hA : ∀ o ∈ q.s.runningAgents, o ∈ q.s.runningAgents ∨ o.task = t.id := fun _ ho => Or.inl ho
  cases hk : (stp.phase == Merging && takesMergeAtMove q.s t)
  · cases hb : (stp.phase == Merging && t.pullState == PullRequestMerged && t.pullMergedIntoIssueBase)
    · rw [enterReady_owe _ _ _ _ _ _ _ _ hk hb]
      have hM : (stp.phase == Merging) = true := by simp [hm]
      have hR (a : Stepping) : rememberRunningAgent a t stp claim = a := by
        unfold rememberRunningAgent
        simp [hM]
      dsimp only
      rw [hR, tellEnded_spec]
      split <;> refine replace_ungrouped_keeps hI hf (X := t) rfl hSet hg rfl rfl
        (List.filter_sublist.trans hSub) hA ?_ hI.order (hI.unique.sublist rfl hSub)
      all_goals
        intro o ho
        rcases List.mem_append.mp ho with ho | ho
        · exact Or.inl (List.mem_filter.mp ho).1
        · obtain rfl := List.mem_singleton.mp ho
          exact Or.inr rfl
    · rw [enterReady_mergedBase _ _ _ _ _ _ _ _ hk hb, tellEnded_spec]
      exact hI.frame rfl rfl rfl (List.Sublist.refl _) hSub (fun _ ho => (List.mem_filter.mp ho).1)
  · rw [enterReady_take _ _ _ _ _ _ _ _ hk, takeMerge_eq, tellEnded_spec]
    let X := { t with state := TaskVerifying }
    exact replace_ungrouped_keeps hI hf (X := X) rfl rfl
      ((grouped_congr (u := X) (t := t) rfl rfl).trans hg) rfl rfl
      (List.filter_sublist.trans hSub) hA (fun _ ho => Or.inl (List.mem_filter.mp ho).1) hI.order
      (hI.unique.sublist rfl hSub)

private theorem enterRest_keeps_members (q : Stepping) (t : Task) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (hI : MemberExcept q.s t.id) (hT : taskWithId q.s t.id = some t)
    (hw : t.wait = WaitAgent → grouped t = false) (hra : ∀ o ∈ q.s.runningAgents, o.task ≠ t.id) :
    MemberInv (enterRest q t mb c reason ended).s := by
  have hF := (lookup_found_fields hT).1
  cases hg : grouped t
  · let stp := (stepAt t t.«at»).1
    have hguard : (grouped t && isStepPlace t t.«at») = false := by simp [hg]
    have hFull := hI.restore_nonstanding hT (fun p => by simp [memberStanding, hg])
    cases ha : stp.phase == Accepting
    · cases hb : agentBusy q.s t stp (claimOf q.s t t.«at»)
      · rw [enterRest_ready _ _ _ _ _ _ ha hb hguard]
        by_cases hm : stp.phase = Merging
        · exact enterMerge_keeps_members _ _ _ _ _ _ _ _ hFull hT hg hm
        · refine enterReady_keeps_members _ _ _ _ _ _ _ _ _ _ hm hFull ?_ (by intro he; cases he)
          intro u hu _
          rw [hT] at hu
          have h : u = t := by simpa using hu
          subst u
          rfl
      · rw [enterRest_busy _ _ _ _ _ _ ha hb hguard]
        apply MemberInv.tellEnded _ _
        refine waitAgent_keeps_members _ t _ _ _ ?_ hF hg
        exact hFull.frame rfl rfl rfl (List.Sublist.refl _) (List.Sublist.refl _) (fun _ ho => (List.mem_filter.mp ho).1)
    · rw [enterRest_accepting _ _ _ _ _ _ ha hguard]
      apply MemberInv.tellEnded _ _
      exact hFull.frame rfl rfl rfl (List.Sublist.refl _) (List.Sublist.refl _) (fun _ ho => ho)
  · rw [enterRest_group _ _ _ _ _ _ (Bool.and_eq_true_iff.mpr ⟨hg, isStepPlace_of_grouped hg⟩)]
    refine enterGroup_keeps_members _ _ _ _ _ _ hI hF hg ?_ hra
    intro he
    have hh := hg.symm.trans (hw he)
    cases hh

private theorem replace_nonstanding_keeps {q : Stepping} {x : String} {t : Task} {b : State}
    (h : MemberExcept q.s x) (hf : (taskIndex q.s.tasks x).2 = true) (hi : t.id = x)
    (ht : b.tasks = q.s.tasks.set (taskIndex q.s.tasks x).1 t)
    (hgen : b.generation = q.s.generation) (harch : b.ownArchitect = q.s.ownArchitect)
    (hra : b.runningAgents = q.s.runningAgents) (hws : b.agentWaiters = q.s.agentWaiters)
    (hos : ∀ o ∈ b.owed, o ∈ q.s.owed) (hwait : t.wait = WaitAgent → grouped t = false)
    (hn : ∀ p, memberStanding t p = false) : MemberInv b := by
  have hX := h.setTask hf hi hwait
  have hB := hX.same ht hgen harch hra hws hos
  have hb : taskWithId b x = some t := by
    have hl := lookup_set_member (u := t) hf hi
    unfold taskWithId at hl ⊢
    rwa [ht]
  exact hB.restore_nonstanding hb hn

private theorem holdRetro_keeps_members_except (q : Stepping) (t : Task) (hold : RetroHold) (n : Notice)
    (h : MemberExcept q.s t.id) (hf : (taskIndex q.s.tasks t.id).2 = true) :
    MemberInv (holdRetro q (taskIndex q.s.tasks t.id).1 t hold n).s := by
  let fresh := !t.retroHeldTold.contains hold.code
  let T := { t with
    state := TaskHeldForChildren, wait := ""
    retroHeldTold := if fresh = true then sortStrings (t.retroHeldTold ++ [hold.code]) else t.retroHeldTold }
  let b := { q with s.tasks := q.s.tasks.set (taskIndex q.s.tasks t.id).1 T }
  have hKeep : MemberInv b.s := by
    refine replace_nonstanding_keeps (t := T) h hf rfl rfl rfl rfl rfl rfl (fun _ ho => ho) ?_ ?_
    · exact fun he => ((by decide : ("" : String) ≠ WaitAgent) he).elim
    · intro p
      simp [memberStanding, T, TaskHeldForChildren, TaskRunning, TaskHeld]
  have hTell := hKeep.tellEnded n
  rw [holdRetro_eq]
  change MemberInv (if fresh = true then
    (emit (tellEnded b n) (retroHeldOf q.s T hold)).2 else tellEnded b n).s
  split <;> exact hTell

theorem enter_keeps_members_except (q : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (h : MemberExcept q.s t.id) (ht : taskWithId q.s t.id = some t)
    (hk : q.s.runningAgentsKnown = true) (hw : t.wait = WaitAgent → grouped t = false) :
    MemberInv (enter q t mb c reason ended).s := by
  let F := forgetRunningAgent q t.id
  have hF := h.forget
  have hTf : taskWithId F.s t.id = some t := by
    unfold F
    rw [forgetRunningAgent_spec]
    exact ht
  have hf := (lookup_found_fields hTf).1
  have hra : ∀ o ∈ F.s.runningAgents, o.task ≠ t.id := by
    unfold F
    rw [StartAgent.forget_runningAgents _ _ hk]
    exact StartAgent.forgotten_none
  rw [enter_eq]
  change MemberInv (if (holdsStart F t mb c reason ended).1 = true then
    rememberHeldRetroAgent (holdsStart F t mb c reason ended).2 t.id
    else enterRest (holdsStart F t mb c reason ended).2
      ((holdsStart F t mb c reason ended).2.s.tasks.getD
        (taskIndex (holdsStart F t mb c reason ended).2.s.tasks t.id).1 default) mb c reason ended).s
  cases hr : (retroHoldOf F.s t).2
  · cases hc : childrenHold F t ended.phase
    · rw [holdsStart_none rfl hr hc]
      simp only [Bool.false_eq_true, ↓reduceIte]
      split
      · let T := { t with retroHeldTold := [] }
        let B := { F with s.tasks := F.s.tasks.set (taskIndex F.s.tasks t.id).1 T }
        have hWait : T.wait = WaitAgent → grouped T = false :=
          fun hy => (grouped_congr (u := T) (t := t) rfl rfl).trans (hw hy)
        have hB : MemberExcept B.s t.id := hF.setTask hf rfl hWait
        have hl : taskWithId B.s t.id = some T := lookup_set_member hf rfl
        change MemberInv (enterRest B (B.s.tasks.getD (taskIndex B.s.tasks t.id).1 default)
          mb c reason ended).s
        rw [(lookup_found_fields hl).2]
        exact enterRest_keeps_members B T _ _ _ _ hB hl hWait hra
      · rw [(lookup_found_fields hTf).2]
        exact enterRest_keeps_members F t _ _ _ _ hF hTf hw hra
    · rw [holdsStart_children rfl hr hc]
      simp only [↓reduceIte]
      obtain ⟨cs, he⟩ := awaitChildren_eq F (taskIndex F.s.tasks t.id).1 t mb c reason ended
      rw [he]
      let T := { t with state := TaskAwaitingChildren }
      refine rememberHeldRetroAgent_keeps_members _ _
        (replace_nonstanding_keeps hF hf (t := T) rfl rfl rfl rfl rfl rfl (fun _ ho => ho) ?_ ?_)
      · exact fun hy => (grouped_congr (u := T) (t := t) rfl rfl).trans (hw hy)
      · intro p
        simp [memberStanding, T, TaskAwaitingChildren, TaskRunning, TaskHeld]
  · rw [holdsStart_retro rfl hr]
    simp only [↓reduceIte]
    exact rememberHeldRetroAgent_keeps_members _ _ (holdRetro_keeps_members_except F t _ _ hF hf)

private theorem enter_after_task_write {q : Stepping} {i : Nat} {t : Task}
    (h : MemberExcept q.s t.id) (hti : taskIndex q.s.tasks t.id = (i, true))
    (hk : q.s.runningAgentsKnown = true) (hw : t.wait = WaitAgent → grouped t = false)
    (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) :
    MemberInv (enter { q with s.tasks := q.s.tasks.set i t } t mb c reason ended).s := by
  have hf : (taskIndex q.s.tasks t.id).2 = true := by rw [hti]
  have hs := h.setTask (t := t) hf rfl hw
  have hl := lookup_set_member (u := t) hf rfl
  simp only [hti] at hs hl
  exact enter_keeps_members_except _ _ _ _ _ _ hs hl hk hw

private structure StableMemberFields (generationKept ownerKept snapshotKept agentsShrink waitsShrink owedShrink : Prop) :
    Prop where
  generation : generationKept
  architect : ownerKept
  known : snapshotKept
  running : agentsShrink
  waits : waitsShrink
  owed : owedShrink

private abbrev StableMembers (a b : State) : Prop :=
  StableMemberFields (b.generation = a.generation) (b.ownArchitect = a.ownArchitect)
    (b.runningAgentsKnown = a.runningAgentsKnown) (b.runningAgents.Sublist a.runningAgents)
    (b.agentWaiters.Sublist a.agentWaiters) (∀ o ∈ b.owed, o ∈ a.owed)

private theorem StableMembers.refl (a : State) : StableMembers a a :=
  ⟨rfl, rfl, rfl, List.Sublist.refl _, List.Sublist.refl _, fun _ ho => ho⟩

private theorem StableMembers.trans {a b c : State} (h1 : StableMembers a b) (h2 : StableMembers b c) :
    StableMembers a c :=
  ⟨h2.generation.trans h1.generation, h2.architect.trans h1.architect, h2.known.trans h1.known,
    h2.running.trans h1.running, h2.waits.trans h1.waits, fun o ho => h1.owed o (h2.owed o ho)⟩

private theorem StableMembers.except {a b : State} (h : StableMembers a b) (x : String) :
    StableMembers (withoutMember a x) (withoutMember b x) :=
  ⟨h.generation, h.architect, h.known, h.running.filter _, h.waits.filter _, h.owed⟩

private theorem StableMembers.emit (q : Stepping) (f : Effect) : StableMembers q.s (emit q f).2.s :=
  ⟨rfl, rfl, rfl, List.Sublist.refl _, List.Sublist.refl _, fun _ ho => ho⟩

private theorem StableMembers.tasks {a b : State} (h : StableMembers a b) (ts : List Task) :
    StableMembers a { b with tasks := ts } :=
  ⟨h.generation, h.architect, h.known, h.running, h.waits, h.owed⟩

private theorem done_lookup_keeps_member {a b : State} {id : String} {p : Int64} {u : Task}
    (hmap : b.tasks.map (·.id) = a.tasks.map (·.id)) (harch : b.ownArchitect = a.ownArchitect)
    (ht : taskWithId b id = some u) (hs : memberStanding u p = true)
    (hd : DoneAt a.tasks b.tasks (taskIndex a.tasks id).1) :
    ∃ t, taskWithId a id = some t ∧ memberStanding t p = true ∧ stepAt u p = stepAt t p ∧
      claimOf b u p = claimOf a t p ∧ (tookReport u p = false → tookReport t p = false) := by
  have ⟨hf, hU⟩ := lookup_found_fields ht
  rw [taskIndex_map hmap] at hf hU
  rcases hd with hSame | hDone
  · have hu := hU.symm.trans hSame
    let t := a.tasks.getD (taskIndex a.tasks id).1 default
    refine ⟨t, by simp only [taskWithId_eq, hf, ↓reduceIte, t], ?_, ?_, ?_, ?_⟩
    · rwa [hu] at hs
    · rw [hu]
    · have he : u = t := hu
      rw [he]
      change claimOf b t p = claimOf a t p
      simp only [claimOf, harch]
    · rw [hu]
      exact fun h => h
  · rw [hU.symm.trans hDone] at hs
    simp [memberStanding, TaskDone, TaskRunning, TaskHeld] at hs

private theorem MemberInv.done_changes {a b : State} (h : MemberInv a) (hf : StableMembers a b)
    (ht : DoneEvery a.tasks b.tasks) : MemberInv b := by
  have hA : MemberReads a b :=
    ⟨hf.generation, fun {id p u} ha hp => done_lookup_keeps_member ht.2.1 hf.architect ha hp (ht.2.2 _)⟩
  obtain ⟨hm, hw, hu⟩ := hA.keeps h.agents h.unowed h.unique hf.running.subset hf.waits hf.owed
  refine ⟨hm, hw, hu, ?_, h.order.sublist hf.running⟩
  intro t hmem hwait
  obtain ⟨i, hi, rfl⟩ := List.mem_iff_getElem.mp hmem
  have hia : i < a.tasks.length := by rwa [← ht.1]
  change b.tasks[i].wait = WaitAgent at hwait
  have h₀ : b.tasks.getD i default = b.tasks[i] := by simp [List.getD_eq_getElem?_getD, hi]
  rcases ht.2.2 i with he | he
  · rw [← h₀, he] at hwait ⊢
    exact h.taskWait _ (Rows.getD_mem hia) hwait
  · rw [← h₀, he] at hwait
    exact ((by decide : ("" : String) ≠ WaitAgent) hwait).elim

private theorem quietRead_fields (q : Stepping) (s : State) (T : Task) :
    StableMembers q.s (queueAttestationRead q s T).s ∧
      (queueAttestationRead q s T).s.tasks = q.s.tasks := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first
    | exact ⟨StableMembers.refl _, rfl⟩
    | exact ⟨StableMembers.emit _ _, rfl⟩

private theorem tellInputHead_fields (q : Stepping) (x source verdict head : String) :
    StableMembers q.s (tellInputHead q x source verdict head).s ∧
      (tellInputHead q x source verdict head).s.tasks = q.s.tasks := by
  obtain ⟨⟨told, L, he⟩, _⟩ := tellInputHead_state q x source verdict head
  rw [he]
  exact ⟨⟨rfl, rfl, rfl, List.Sublist.refl _, List.Sublist.refl _, fun _ ho => ho⟩, rfl⟩

private theorem finishPass_fields (q : Stepping) : StableMembers q.s (finishPass q).s := by
  unfold finishPass
  show StableMembers q.s (Id.run (forIn (m := Id) q.s.tasks (Id.run (forIn (m := Id) q.s.tasks q _), 0) _)).1.s
  refine forIn_yields (fun x : Stepping × Nat => StableMembers q.s x.1.s) _ ?_ _ _ ?_
  · intro _ x hx
    dsimp only
    split
    · exact ⟨_, rfl, hx⟩
    · split
      · exact ⟨_, rfl, hx.trans (quietRead_fields _ _ _).1⟩
      · exact ⟨_, rfl, (hx.trans (quietRead_fields _ _ _).1).tasks _⟩
  · show StableMembers q.s (Id.run (forIn (m := Id) q.s.tasks q _)).s
    refine forIn_yields (fun x : Stepping => StableMembers q.s x.s) _ ?_ _ _ (StableMembers.refl _)
    intro _ x hx
    dsimp only
    split
    · exact ⟨_, rfl, hx⟩
    · refine ⟨_, rfl, ?_⟩
      show StableMembers q.s (Id.run (forIn (m := Id) q.s.evidence x _)).s
      refine forIn_yields (fun x : Stepping => StableMembers q.s x.s) _ ?_ _ _ hx
      intro _ y hy
      split
      · exact ⟨_, rfl, hy.trans (tellInputHead_fields _ _ _ _ _).1⟩
      · exact ⟨_, rfl, hy⟩

private theorem finishRounds_fields : ∀ n q, StableMembers q.s (finishRounds n q).s
  | 0, q => StableMembers.refl _
  | n + 1, q => by
    unfold finishRounds
    dsimp only
    split
    · exact finishPass_fields q
    · exact (finishPass_fields q).trans (finishRounds_fields n _)

private theorem finishAttested_keeps_members (q : Stepping) (h : MemberInv q.s) :
    MemberInv (finishAttested q).s :=
  h.done_changes (finishRounds_fields _ _) (finishAttested_tasks q)

private theorem mergeAttested_fields (q : Stepping) (i : Nat) : StableMembers q.s (mergeAttested q i).2.s := by
  rw [SettleAttest.mergeAttested_reads]
  dsimp only
  split
  · exact finishRounds_fields _ _
  · exact (finishRounds_fields _ _).trans (quietRead_fields _ _ _).1

private theorem forgetRunningAgent_fields (q : Stepping) (x : String) :
    StableMembers q.s (forgetRunningAgent q x).s := by
  rw [forgetRunningAgent_spec]
  exact ⟨rfl, rfl, rfl, forgetRunningAgent_sublist q x, List.Sublist.refl _, fun _ ho => ho⟩

private theorem waitAttestation_fields (q : Stepping) (i : Nat) : StableMembers q.s (waitAttestation q i).s := by
  rw [waitAttestation_eq]
  split
  · have hm : StableMembers q.s (mootOwed q (fun o =>
        o.task == (q.s.tasks.getD i default).id && o.place == (q.s.tasks.getD i default).«at» &&
          o.role == (stepAt (q.s.tasks.getD i default) (q.s.tasks.getD i default).«at»).1.role) Core.EntrySuperseded).s := by
      rw [Workflow.mootOwed_eq]
      exact ⟨rfl, rfl, rfl, List.Sublist.refl _, List.Sublist.refl _, fun _ ho => (List.mem_filter.mp ho).1⟩
    exact (hm.trans (forgetRunningAgent_fields _ _)).tasks _
  · exact StableMembers.refl _

private theorem passAttested_fields (q : Stepping) (i : Nat) : StableMembers q.s (passAttested q i).2.s := by
  rw [passAttested_eq, recordThen_eq]
  unfold passGate
  dsimp only [Id.run, pure, bind]
  split
  · let a : Stepping := { q with s.tasks := putTask q.s.tasks i (passRecorded q i).1 }
    have hm := ((StableMembers.refl q.s).tasks a.s.tasks).trans (mergeAttested_fields a i)
    change StableMembers q.s (mergeAttested a i).2.s at hm
    generalize he : mergeAttested a i = p at hm ⊢
    rcases p with ⟨b, q'⟩
    dsimp only at hm ⊢
    split
    · exact hm.trans (waitAttestation_fields q' i)
    · split
      · exact hm.tasks _
      · exact hm
  · split
    · exact (StableMembers.refl q.s).tasks _
    · exact StableMembers.refl _

private theorem MemberExcept.of_doneAt {a b : State} {i : Nat} (hI : MemberExcept a (a.tasks.getD i default).id)
    (hF : StableMembers a b) (hmap : b.tasks.map (·.id) = a.tasks.map (·.id))
    (hOthers : ∀ j, j ≠ i → DoneAt a.tasks b.tasks j)
    (hw : (b.tasks.getD i default).wait ≠ WaitAgent) : MemberExcept b (a.tasks.getD i default).id := by
  let x := (a.tasks.getD i default).id
  have hRead : MemberReads (withoutMember a x) (withoutMember b x) := by
    refine ⟨hF.generation, ?_⟩
    intro id p u ht hs
    rw [withoutMember_lookup] at ht
    split at ht
    · cases ht
    · rename_i hn
      have hf := (lookup_found_fields ht).1
      rw [taskIndex_map hmap] at hf
      have hj : (taskIndex a.tasks id).1 ≠ i := by
        intro he
        have hid := (C5Frames.taskIndex_found hf).2.2
        rw [he] at hid
        exact hn hid.symm
      obtain ⟨t, hl, hm, hstep, hclaim, hTaken⟩ :=
        done_lookup_keeps_member hmap hF.architect ht hs (hOthers _ hj)
      exact ⟨t, by rw [withoutMember_lookup, if_neg hn]; exact hl, hm, hstep, hclaim, hTaken⟩
  have hMasked := hF.except x
  obtain ⟨hA, hW, hU⟩ := hRead.keeps hI.others.agents hI.others.unowed hI.others.unique
    hMasked.running.subset hMasked.waits hMasked.owed
  have hTask : NoGroupedTaskAgentWait b := by
    intro t hmem hwait
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.mp hmem
    have hGet : b.tasks.getD j default = b.tasks[j] := by simp [List.getD_eq_getElem?_getD, hj]
    rw [← hGet] at hwait ⊢
    by_cases hji : j = i
    · subst j
      exact (hw hwait).elim
    · have hja : j < a.tasks.length := by rwa [← SettleFrame.length_of_ids hmap]
      rcases hOthers j hji with he | he
      · rw [he] at hwait ⊢
        exact hI.taskWait _ (Rows.getD_mem hja) hwait
      · rw [he] at hwait
        exact ((by decide : ("" : String) ≠ WaitAgent) hwait).elim
  exact ⟨⟨hA, hW, hU, fun t ht => hTask t (List.mem_filter.mp ht).1,
    hI.others.order.sublist hMasked.running⟩, hI.order.sublist hF.running, hTask,
    hI.unique.sublist hF.generation hF.waits⟩

private theorem passAttested_members_except (q : Stepping) (i : Nat) (hi : i < q.s.tasks.length)
    (h : MemberExcept q.s (q.s.tasks.getD i default).id) :
    MemberExcept (passAttested q i).2.s (q.s.tasks.getD i default).id := by
  obtain ⟨hfr, -⟩ := SettleFrame.passAttested_frame q i
  refine h.of_doneAt (passAttested_fields q i) hfr.1.2.2.1 ?_ ?_
  · intro j hj
    rcases hfr.2 j hj with he | ⟨_, he⟩
    · exact Or.inl he
    · exact Or.inr he
  · cases hh : (passAttested q i).1
    · rw [(passAttested_through hi hh).2.1]
      decide
    · rw [passAttested_held_wait hi hh]
      decide

private theorem MemberInv.emit {q : Stepping} (h : MemberInv q.s) (f : Effect) : MemberInv (emit q f).2.s :=
  h.frame rfl rfl rfl (List.Sublist.refl _) (List.Sublist.refl _) (fun _ ho => ho)

theorem moveOn_keeps_members_except (q : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hi : i < q.s.tasks.length) (hd : C5Frames.DistinctTasks q.s) (hk : q.s.runningAgentsKnown = true)
    (h : MemberExcept q.s (q.s.tasks.getD i default).id) (hgroup : q.group ≠ none → MemberInv q.s) :
    MemberInv (moveOn q i c n w).s := by
  cases hG : q.group with
  | some g =>
    rw [moveOn_group _ _ _ _ _ hG]
    exact hgroup (by simp [hG])
  | none =>
    let B := (passAttested q i).2
    let T := B.s.tasks.getD i default
    have hMap := (SettleFrame.passAttested_frame q i).1.1.2.2.1
    have hLen := SettleFrame.length_of_ids hMap
    have hId : T.id = (q.s.tasks.getD i default).id := SettleFrame.getD_id hMap i
    have hN : (B.s.tasks.map (·.id)).Nodup := by rwa [hMap]
    have hIndex : taskIndex B.s.tasks T.id = (i, true) := C5Frames.taskIndex_nodup hN (by rwa [hLen])
    have hB : MemberExcept B.s T.id := by rw [hId]; exact passAttested_members_except q i hi h
    have hkB : B.s.runningAgentsKnown = true := (passAttested_fields q i).known.trans hk
    have hf : (taskIndex B.s.tasks T.id).2 = true := by rw [hIndex]
    have hT : taskWithId B.s T.id = some T := by rw [taskWithId_eq, hIndex]; rfl
    unfold moveOn
    simp only [hG, Id.run_bind, Id.run_pure, id_pure, id_run]
    cases hh : (passAttested q i).1 with
    | true =>
      have hw : T.wait = WaitAttestation := passAttested_held_wait (st := q) hi hh
      have hNone (p : Int64) : memberStanding T p = false := by simp [memberStanding, hw, WaitAttestation]
      have hDone := hB.restore_nonstanding hT hNone
      have he : passAttested q i = (true, B) := Prod.ext hh rfl
      simp only [he, ↓reduceIte, Id.run_pure, id_pure, id_run]
      split
      · exact MemberInv.emit (q := B) hDone _
      · exact hDone
    | false =>
      have hw : T.wait = "" := (passAttested_through (st := q) hi hh).2.1
      have he : passAttested q i = (false, B) := Prod.ext hh rfl
      simp only [he, Bool.false_eq_true, ↓reduceIte, Id.run_pure, id_pure, id_run]
      let a := mootOwed B (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
      have hAl : a.s.tasks = B.s.tasks := by unfold a; rw [Workflow.mootOwed_eq]
      have hAi : taskIndex a.s.tasks T.id = (i, true) := by rw [hAl, hIndex]
      have hkA : a.s.runningAgentsKnown = true := by unfold a; rw [Workflow.mootOwed_eq]; exact hkB
      have hA := hB.mootOwed (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
      split
      · let f := forgetRunningAgent a T.id
        have fTasks : f.s.tasks = B.s.tasks := by unfold f; rw [forgetRunningAgent_spec]; exact hAl
        have hf' : (taskIndex f.s.tasks T.id).2 = true := by rw [fTasks, hIndex]
        have hF : MemberExcept f.s T.id := hA.forget
        let T' := { T with state := doneState a.s T }
        let z := { f with s.tasks := f.s.tasks.set i T' }
        have hn : ∀ p, memberStanding T' p = false := by
          intro p
          unfold T' doneState
          split <;> simp [memberStanding, TaskPassed, TaskDone, TaskHeld, TaskRunning]
        have hTask : z.s.tasks = f.s.tasks.set (taskIndex f.s.tasks T.id).1 T' := by
          change f.s.tasks.set i T' = _
          rw [fTasks, hIndex]
        have hlast : MemberInv z.s :=
          replace_nonstanding_keeps (t := T') hF hf' rfl hTask rfl rfl rfl rfl (fun _ ho => ho)
            (fun he => ((by decide : ("" : String) ≠ WaitAgent) (hw.symm.trans he)).elim) hn
        exact (MemberInv.tellEnded (q := z) hlast n).emit _
      · let X := { T with «at» := T.«at» + 1 }
        let z := enter { a with s.tasks := putTask a.s.tasks i X } X false c "" n
        let worked := if w.result == "" then { w with result := ResultPassed } else w
        let f : Effect := { (default : Effect) with kind := EffectEndStep, step := worked }
        have hEnter : MemberInv z.s := enter_after_task_write (q := a) (t := X) hA hAi hkA
          (fun he => ((by decide : ("" : String) ≠ WaitAgent) (hw.symm.trans he)).elim) false c "" n
        simpa only [z, f, worked, X, a, putTask] using (MemberInv.emit (q := z) hEnter f)

theorem moveOn_keeps_members (q : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hi : i < q.s.tasks.length) (hd : C5Frames.DistinctTasks q.s) (hk : q.s.runningAgentsKnown = true)
    (h : MemberInv q.s) : MemberInv (moveOn q i c n w).s :=
  moveOn_keeps_members_except q i c n w hi hd hk (h.except _) (fun _ => h)

private theorem enterReady_move_known (q : Stepping) (t : Task) (p : LineStep) (claim : String) (mb : Bool)
    (c : Handoff) (reason : String) (ended : Notice) :
    (enterReady q t p claim mb c reason ended false default).s.runningAgentsKnown = q.s.runningAgentsKnown := by
  cases h : (p.phase == Merging && takesMergeAtMove q.s t)
  · cases hbase : (p.phase == Merging && t.pullState == PullRequestMerged && t.pullMergedIntoIssueBase)
    · rw [enterReady_owe _ _ _ _ _ _ _ _ h hbase]
      dsimp only
      rw [tellEnded_spec, rememberRunningAgent_spec]
      split <;> rfl
    · rw [enterReady_mergedBase _ _ _ _ _ _ _ _ h hbase, tellEnded_spec]
  · rw [enterReady_take _ _ _ _ _ _ _ _ h, takeMerge_eq, tellEnded_spec]
    rfl

private theorem enterMember_move_known (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) :
    (enterMember q t p mb c reason ended false default).s.runningAgentsKnown = q.s.runningAgentsKnown := by
  rw [Rows.EnterExact.enterMember_cases]
  split
  · let B := mootOwed (mootAgentMember q t.id p Core.EntrySuperseded)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
    have hB : B.s.runningAgentsKnown = q.s.runningAgentsKnown := by
      unfold B
      rw [Workflow.mootOwed_eq, Rows.EnterExact.mootAgentMember_spec]
    dsimp only
    split <;> rw [tellEnded_spec] <;> exact hB
  · split
    · unfold Rows.EnterExact.memberBusyBlock
      rw [tellEnded_spec]
      obtain ⟨_, _, _, _, _, _, he, _⟩ := HandGroup.waitMember_parts _ _ _ _ _ _
      rw [he, Workflow.mootOwed_eq]
      obtain ⟨_, hR⟩ := Rows.EnterExact.rowsIf_eq q (memberView t p) (stepAt t p).1
      rw [hR]
    · exact enterReady_move_known _ _ _ _ _ _ _ _

private theorem enterMembers_move_known (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (q : Stepping) (ended : Notice),
      (enterMembers q t mb c reason ps ended).s.runningAgentsKnown = q.s.runningAgentsKnown
  | [], _, _ => rfl
  | p :: ps, q, ended => (enterMembers_move_known t mb c reason ps _ default).trans
      (enterMember_move_known q t p mb c reason ended)

private theorem enterRest_known (q : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) : (enterRest q t mb c reason ended).s.runningAgentsKnown = q.s.runningAgentsKnown := by
  cases hg : (grouped t && isStepPlace t t.«at»)
  · cases ha : ((stepAt t t.«at»).1.phase == Accepting)
    · cases hb : agentBusy q.s t (stepAt t t.«at»).1 (claimOf q.s t t.«at»)
      · rw [enterRest_ready _ _ _ _ _ _ ha hb hg]
        exact enterReady_move_known _ _ _ _ _ _ _ _
      · rw [enterRest_busy _ _ _ _ _ _ ha hb hg, tellEnded_spec, waitAgent_eq]
    · rw [enterRest_accepting _ _ _ _ _ _ ha hg, tellEnded_spec]
  · rw [enterRest_group _ _ _ _ _ _ hg]
    unfold enterGroup
    rw [enterMembers_move_known, Rows.EnterExact.mootAgentTask_spec]

private theorem holdsStart_known (q : Stepping) (t : Task) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) :
    (holdsStart q t mb c reason ended).2.s.runningAgentsKnown = q.s.runningAgentsKnown := by
  cases hr : (retroHoldOf q.s t).2
  · cases hc : childrenHold q t ended.phase
    · rw [holdsStart_none rfl hr hc]
      split <;> rfl
    · rw [holdsStart_children rfl hr hc]
      obtain ⟨_, he⟩ := awaitChildren_eq q (taskIndex q.s.tasks t.id).1 t mb c reason ended
      rw [he]
  · rw [holdsStart_retro rfl hr, holdRetro_eq]
    dsimp only
    split <;> rw [tellEnded_spec] <;> rfl

private theorem enter_known (q : Stepping) (t : Task) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) : (enter q t mb c reason ended).s.runningAgentsKnown = q.s.runningAgentsKnown := by
  have h := (holdsStart_known (forgetRunningAgent q t.id) t mb c reason ended).trans
    (forgetRunningAgent_fields q t.id).known
  rw [enter_eq]
  dsimp only
  split
  · obtain ⟨_, he⟩ := rememberHeldRetroAgent_eq (holdsStart (forgetRunningAgent q t.id) t mb c reason ended).2 t.id
    rw [he]
    exact h
  · exact (enterRest_known _ _ _ _ _ _).trans h

private theorem moveOn_known (q : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord) :
    (moveOn q i c n w).s.runningAgentsKnown = q.s.runningAgentsKnown := by
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  · have h := (passAttested_fields q i).known
    generalize he : passAttested q i = pp at h ⊢
    obtain ⟨held, b⟩ := pp
    dsimp only at h ⊢
    split
    · split <;> exact h
    · split
      · rw [tellEnded_spec, forgetRunningAgent_spec, Workflow.mootOwed_eq]
        exact h
      · rw [emit_eq, enter_known, Workflow.mootOwed_eq]
        exact h

private structure CoreMemberFacts (memberClauses snapshotKnown distinctIds : Prop) : Prop where
  members : memberClauses
  known : snapshotKnown
  ids : distinctIds

private abbrev CoreMemberInv (s : State) : Prop :=
  CoreMemberFacts (MemberInv s) (s.runningAgentsKnown = true) (C5Frames.DistinctTasks s)

private theorem CoreMemberInv.of_members {a b : State} (h : CoreMemberInv a) (hm : MemberInv b)
    (hk : b.runningAgentsKnown = a.runningAgentsKnown) (hd : b.tasks.map (·.id) = a.tasks.map (·.id)) :
    CoreMemberInv b :=
  ⟨hm, hk.trans h.known, by unfold C5Frames.DistinctTasks; rw [hd]; exact h.ids⟩

private theorem CoreMemberInv.set_wait_nonstanding {q : Stepping} (h : CoreMemberInv q.s) (i : Nat)
    (wait : String) (hw : wait ≠ WaitAgent)
    (hstand : ∀ p, memberStanding { q.s.tasks.getD i default with wait } p = false) :
    CoreMemberInv { q.s with tasks := putTask q.s.tasks i { q.s.tasks.getD i default with wait } } := by
  let t := q.s.tasks.getD i default
  by_cases hi : i < q.s.tasks.length
  · have hidx : taskIndex q.s.tasks t.id = (i, true) := C5Frames.taskIndex_nodup h.ids hi
    have hm : MemberInv { q.s with tasks := putTask q.s.tasks i { t with wait } } :=
      replace_nonstanding_keeps (q := q) (t := { t with wait }) (h.members.except t.id)
        (congrArg Prod.snd hidx) rfl (by simp only [hidx, putTask]) rfl rfl rfl rfl
        (fun _ ho => ho) (fun he => (hw he).elim) hstand
    exact h.of_members hm rfl (C5Frames.map_id_set (x := { t with wait }) rfl)
  · change CoreMemberInv { q.s with tasks := q.s.tasks.set i { t with wait } }
    rw [List.set_eq_of_length_le (Nat.le_of_not_gt hi)]
    exact h

private theorem CoreMemberInv.waitVerifying {q : Stepping} (h : CoreMemberInv q.s) (i : Nat) :
    CoreMemberInv (Workflow.waitVerifying q i).s := by
  unfold Workflow.waitVerifying
  split
  · exact h
  · let t := q.s.tasks.getD i default
    let b := forgetRunningAgent q t.id
    have ht : b.s.tasks = q.s.tasks := by unfold b; rw [forgetRunningAgent_spec]
    have hk : b.s.runningAgentsKnown = q.s.runningAgentsKnown := by unfold b; rw [forgetRunningAgent_spec]
    have hb : CoreMemberInv b.s :=
      h.of_members (h.members.forgetRunningAgent t.id) hk (congrArg (List.map (·.id)) ht)
    change CoreMemberInv { b.s with tasks := putTask b.s.tasks i { t with wait := WaitVerifying } }
    simpa only [ht, t] using hb.set_wait_nonstanding i WaitVerifying (by decide)
      (fun p => by simp [memberStanding, WaitVerifying])

private theorem CoreMemberInv.holdInputs {q : Stepping} (h : CoreMemberInv q.s) (ids : List String) :
    CoreMemberInv (Workflow.holdInputs q ids).s := by
  induction ids generalizing q with
  | nil => exact h
  | cons id ids ih =>
    unfold Workflow.holdInputs
    apply ih
    split
    · exact h
    · exact h.waitVerifying _

private theorem CoreMemberInv.releaseVerifying {q : Stepping} (h : CoreMemberInv q.s) :
    CoreMemberInv (Workflow.releaseVerifying q).s := by
  unfold Workflow.releaseVerifying
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · refine forIn_range_inv (fun b : Stepping => CoreMemberInv b.s) h ?_
    intro i b hb
    dsimp only
    split
    · exact hb
    · by_cases hp : (b.s.tasks.getD i default).state = TaskPassed
      · simp only [beq_iff_eq, hp, ↓reduceIte]
        exact hb.set_wait_nonstanding i "" (by decide)
          (fun p => by simp [memberStanding, hp, TaskPassed, TaskRunning, TaskHeld])
      · simp only [beq_iff_eq, hp, ↓reduceIte]
        exact hb.set_wait_nonstanding i WaitAttestation (by decide)
          (fun p => by simp [memberStanding, WaitAttestation])

private theorem CoreMemberInv.mootAgentWaits {q : Stepping} (h : CoreMemberInv q.s) (f : AgentWaiter → Bool)
    (why : Core.Withdrawal) : CoreMemberInv (Workflow.mootAgentWaits q f why).s := by
  rw [Rows.EnterExact.mootAgentWaits_spec]
  exact h.of_members (h.members.frame rfl rfl rfl (List.Sublist.refl _) List.filter_sublist (fun _ ho => ho)) rfl rfl

private theorem CoreMemberInv.emit {q : Stepping} (h : CoreMemberInv q.s) (e : Effect) :
    CoreMemberInv (Workflow.emit q e).2.s := h.of_members (h.members.emit e) rfl rfl

private theorem CoreMemberInv.enter_written {q : Stepping} {i : Nat} {t : Task}
    (h : CoreMemberInv q.s) (hti : taskIndex q.s.tasks t.id = (i, true))
    (hw : t.wait = WaitAgent → grouped t = false)
    (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    CoreMemberInv (enter { q with s.tasks := q.s.tasks.set i t } t mb c reason n).s := by
  let b := { q with s.tasks := q.s.tasks.set i t }
  have hf : (taskIndex q.s.tasks t.id).2 = true := by rw [hti]
  have hid := (C5Frames.taskIndex_found hf).2.2
  rw [hti] at hid
  have hMap : b.s.tasks.map (·.id) = q.s.tasks.map (·.id) := C5Frames.map_id_set hid
  have hd : C5Frames.DistinctTasks b.s := by unfold C5Frames.DistinctTasks; rw [hMap]; exact h.ids
  have hf' : (taskIndex b.s.tasks t.id).2 = true := by rw [taskIndex_map hMap, hti]
  have hM : MemberInv (enter b t mb c reason n).s :=
    enter_after_task_write (h.members.except _) hti h.known hw mb c reason n
  have hNames := (SettleFrame.frame_enter b t mb c reason n hf' hd).1.2.2.1
  exact h.of_members hM (enter_known b t mb c reason n) (hNames.trans hMap)

private theorem CoreMemberInv.moveOn {q : Stepping} (h : CoreMemberInv q.s) {i : Nat} (hi : i < q.s.tasks.length)
    (c : Handoff) (n : Notice) (w : StepRecord) : CoreMemberInv (moveOn q i c n w).s :=
  h.of_members (moveOn_keeps_members _ _ _ _ _ hi h.ids h.known h.members) (moveOn_known _ _ _ _ _)
    (SettleFrame.moveOn_frame _ _ _ _ _ hi h.ids).1.1.2.2.1

private theorem CoreMemberInv.leftFrom {q : Stepping} (h : CoreMemberInv q.s) (t : Task) (p : Int64) :
    CoreMemberInv (Workflow.leftFrom q t p).s := by
  unfold Workflow.leftFrom
  split
  · refine h.of_members (h.members.mootOwed _ _) ?_ ?_ <;> rw [Workflow.mootOwed_eq]
  · exact h

private theorem CoreMemberInv.waitAttestation {q : Stepping} (h : CoreMemberInv q.s) {i : Nat}
    (hi : i < q.s.tasks.length) : CoreMemberInv (Workflow.waitAttestation q i).s := by
  let t := q.s.tasks.getD i default
  have hf := C5Frames.taskIndex_nodup h.ids hi
  rw [waitAttestation_eq]
  split
  · let Y := mootOwed q (waitMatch t) Core.EntrySuperseded
    let V := forgetRunningAgent Y t.id
    let T := { t with wait := WaitAttestation }
    let z := { V with s.tasks := V.s.tasks.set i T }
    have hp : V.s.tasks = q.s.tasks := by unfold V Y; rw [forgetRunningAgent_spec, Workflow.mootOwed_eq]
    have hiV : taskIndex V.s.tasks t.id = (i, true) := by rw [hp, hf]
    have hw : MemberInv V.s := (h.members.mootOwed (waitMatch t) Core.EntrySuperseded).forgetRunningAgent t.id
    have hn : V.s.runningAgentsKnown = q.s.runningAgentsKnown := by
      unfold V Y
      rw [forgetRunningAgent_spec, Workflow.mootOwed_eq]
    have hI := h.of_members hw hn (congrArg (List.map (·.id)) hp)
    have ht : z.s.tasks = V.s.tasks.set (taskIndex V.s.tasks t.id).1 T := by
      change V.s.tasks.set i T = _
      rw [hiV]
    have hM : MemberInv z.s := replace_nonstanding_keeps (t := T)
      (hw.except t.id) (congrArg Prod.snd hiV) rfl ht rfl rfl rfl rfl (fun _ ho => ho)
      (fun he => ((by decide : WaitAttestation ≠ WaitAgent) he).elim)
      (fun p => by simp [memberStanding, T, WaitAttestation])
    have hMap : z.s.tasks.map (·.id) = V.s.tasks.map (·.id) := by
      apply C5Frames.map_id_set
      change (V.s.tasks.getD i default).id = t.id
      rw [hp]
    exact hI.of_members hM rfl hMap
  · exact h

private theorem CoreMemberInv.setAgentWaitFailure {q : Stepping} (h : CoreMemberInv q.s)
    (ep : Core.EffectID) (why : FailedInput) : CoreMemberInv (Workflow.setAgentWaitFailure q ep why).s := by
  obtain ⟨_, he⟩ := setAgentWaitFailure_eq q ep why
  obtain ⟨ha, hw, hu, ht⟩ := setAgentWaitFailure_keeps q ep why h.members.agents h.members.unowed
    h.members.unique h.members.taskWait
  refine h.of_members ⟨ha, hw, hu, ht, ?_⟩ ?_ ?_ <;> rw [he]
  exact h.members.order

theorem returnInput_keeps_members (q : Stepping) (id : String) (dest : Int64) (why : FailedInput)
    (carried : Handoff) (hi : (taskIndex q.s.tasks id).1 < q.s.tasks.length) (h : CoreMemberInv q.s) :
    CoreMemberInv (returnInput q id dest why carried).s := by
  let i := (taskIndex q.s.tasks id).1
  let T := q.s.tasks.getD i default
  let X := { T with «at» := dest, state := TaskRunning, wait := "", pass := T.pass + 1 }
  let a := leftFrom q T dest
  have hA := h.leftFrom T dest
  have hAt : a.s.tasks = q.s.tasks := C5Reach.leftFrom_tasks _ _ _
  have hIdx : taskIndex a.s.tasks X.id = (i, true) := by
    rw [hAt]
    exact C5Frames.taskIndex_nodup h.ids hi
  let b : Stepping := { a with s.tasks := a.s.tasks.set i X }
  let z := enter b X true carried "" default
  have hz : MemberInv z.s := enter_after_task_write (q := a) (t := X) (hA.members.except _) hIdx
    hA.known (fun he => ((by decide : ("" : String) ≠ WaitAgent) he).elim) true carried "" default
  have hIds : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by
    apply C5Frames.map_id_set
    simp only [hAt, X, T]
  have hB : C5Frames.DistinctTasks b.s := by unfold C5Frames.DistinctTasks; rw [hIds]; exact hA.ids
  have hFound : (taskIndex b.s.tasks X.id).2 = true := by rw [taskIndex_map hIds, hIdx]
  have hZ : CoreMemberInv z.s := hA.of_members hz (enter_known _ _ _ _ _ _)
    ((SettleFrame.frame_enter b X true carried "" default hFound hB).1.2.2.1.trans hIds)
  rw [Rows.returnInput_eq]
  unfold Rows.inputTail
  dsimp only [Id.run, pure, bind]
  have hix : (taskIndex a.s.tasks id).1 = i := by rw [hAt]
  rw [hix]
  change CoreMemberInv (forIn (m := Id) _ { z with effects := oweFailedFrom z.effects a.effects.length id X.«at» why } _).s
  refine forIn_invariant _ _ _ (fun x : Stepping => CoreMemberInv x.s) hZ ?_
  intro f v hv
  repeat' split
  all_goals first | exact hv | exact hv.setAgentWaitFailure _ _

private theorem returnInputs_keeps_members (q : Stepping) (ids : List String) (why : FailedInput) (c : Handoff)
    (h : CoreMemberInv q.s) : CoreMemberInv (returnInputs q ids why c).s := by
  unfold returnInputs
  dsimp only [Id.run, pure, bind]
  refine forIn_invariant _ _ _ (fun x : Stepping => CoreMemberInv x.s) h ?_
  intro id v hv
  try dsimp only
  split
  · exact hv
  · rename_i hskip
    have hbound : (taskIndex v.s.tasks id).1 < v.s.tasks.length := by
      refine Nat.lt_of_not_le fun he => ?_
      have hget : v.s.tasks.getD (taskIndex v.s.tasks id).1 default = (default : Task) := by
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none he]
        rfl
      rw [hget] at hskip
      exact hskip (by decide)
    exact returnInput_keeps_members _ _ _ _ _ hbound hv

private theorem returnAttestedAt_keeps_members (q : Stepping) (i : Nat) (p : Int64) (c : Handoff)
    (hi : i < q.s.tasks.length) (h : CoreMemberInv q.s) : CoreMemberInv (returnAttestedAt q i p c).2.s := by
  unfold returnAttestedAt
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · split
    · exact h
    · split
      · apply CoreMemberInv.holdInputs
      · apply returnInputs_keeps_members
      all_goals
        refine forIn_invariant _ _ _ (fun x : Stepping => CoreMemberInv x.s) (h.waitAttestation hi) ?_
        intro id v hv
        obtain ⟨hf, ht⟩ := tellInputHead_fields v id _ _ _
        exact hv.of_members (hv.members.frame ht hf.generation hf.architect hf.running hf.waits hf.owed)
          hf.known (congrArg (List.map (·.id)) ht)

theorem returnWork_keeps_members (q : Stepping) (i : Nat) (rt : Int64) (c : Handoff)
    (reason : String) (n : Notice) (w : StepRecord) (hi : i < q.s.tasks.length)
    (h : CoreMemberInv q.s) : CoreMemberInv (returnWork q i rt c reason n w).s := by
  cases hg : q.group with
  | some g =>
    rw [returnWork_group _ _ _ _ _ _ _ hg]
    exact h
  | none =>
    let a := (returnAttested q i c).2
    cases hr : (returnAttested q i c).1 with
    | true =>
      have hA : CoreMemberInv a.s := returnAttestedAt_keeps_members q i (q.s.tasks.getD i default).«at» c hi h
      have he : returnAttested q i c = (true, a) := Prod.ext hr rfl
      simp only [returnWork, hg, he, ↓reduceIte, Id.run_bind, Id.run_pure, id_bind, id_pure, id_run]
      split
      · exact hA.of_members (MemberInv.emit (q := a) hA.members _) rfl rfl
      · exact hA
    | false =>
      have he : returnAttested q i c = (false, q) := Prod.ext hr (C5Reach.returnAttested_false hr)
      let t := q.s.tasks.getD i default
      let p := returnPlace t rt
      by_cases hz : p = 0
      · have hb : (returnPlace (q.s.tasks.getD i default) rt == 0) = true := beq_iff_eq.mpr hz
        simpa only [returnWork, hg, he, hb, Bool.false_eq_true, ↓reduceIte, Id.run_bind, Id.run_pure,
          id_bind, id_pure, id_run] using h
      · rw [Rows.returnWork_eq _ _ _ _ _ _ _ hg he hz]
        let b := leftFrom q t p
        let X := { t with wait := "", «at» := p, pass := t.pass + 1 }
        have hb : CoreMemberInv b.s := h.leftFrom t p
        have hBT : b.s.tasks = q.s.tasks := C5Reach.leftFrom_tasks _ _ _
        have hiB : i < b.s.tasks.length := by rwa [hBT]
        have hTask : X.id = (b.s.tasks.getD i default).id := by change t.id = _; rw [hBT]
        have hIdx : taskIndex b.s.tasks X.id = (i, true) := by
          rw [hTask]
          exact C5Frames.taskIndex_nodup hb.ids hiB
        have hw : X.wait = WaitAgent → grouped X = false :=
          fun he => ((by decide : ("" : String) ≠ WaitAgent) he).elim
        let written : Stepping := { b with s.tasks := putTask b.s.tasks i X }
        let work := { w with result := ResultFailed, returnedTo := p }
        let f : Effect := { (default : Effect) with kind := EffectEndStep, step := work }
        change CoreMemberInv (Rows.tailOf b i X c reason n work).s
        unfold Rows.tailOf
        dsimp only
        split
        · let before := (emit b f).2
          have hBefore : CoreMemberInv before.s := CoreMemberInv.emit (q := b) hb f
          have hBeforeIdx : taskIndex before.s.tasks X.id = (i, true) := hIdx
          change CoreMemberInv (enter (emit written f).2 X true c reason n).s
          have he : (emit written f).2 = { before with s.tasks := putTask before.s.tasks i X } := rfl
          rw [he]
          exact hBefore.enter_written hBeforeIdx hw true c reason n
        · let z := enter written X true c reason n
          change CoreMemberInv (emit z f).2.s
          have hE : CoreMemberInv z.s := hb.enter_written hIdx hw true c reason n
          exact CoreMemberInv.emit (q := z) hE f

private theorem Task.memberStanding_congr {a b : Task} (hl : b.line = a.line) (hp : b.«at» = a.«at»)
    (hs : b.state = a.state) (hw : b.wait = a.wait) (p : Int64) :
    memberStanding b p = memberStanding a p := by
  simp only [memberStanding, hs, hw, grouped_congr hl hp, groupOf_congr hl hp]

private theorem lookup_set_other {s : State} {u : Task} {x id : String}
    (hf : (taskIndex s.tasks x).2 = true) (hx : u.id = x) (hn : id ≠ x) :
    taskWithId { s with tasks := s.tasks.set (taskIndex s.tasks x).1 u } id = taskWithId s id := by
  have hid := (C5Frames.taskIndex_found hf).2.2
  have hm : (s.tasks.set (taskIndex s.tasks x).1 u).map (·.id) = s.tasks.map (·.id) :=
    C5Frames.map_id_set (hid.trans hx.symm)
  rw [taskWithId_eq, taskWithId_eq, taskIndex_map hm]
  split
  · rename_i hFound
    have hid' := (C5Frames.taskIndex_found hFound).2.2
    have hNe : (taskIndex s.tasks x).1 ≠ (taskIndex s.tasks id).1 := by
      intro he
      rw [he, hid'] at hid
      exact hn hid
    simp only [List.getD_eq_getElem?_getD, List.getElem?_set_ne hNe]
  · rfl

private theorem CoreMemberInv.setTask_reads {s : State} (hI : CoreMemberInv s) (i : Nat) (t : Task)
    (hid : t.id = (s.tasks.getD i default).id) (hl : t.line = (s.tasks.getD i default).line)
    (hp : t.«at» = (s.tasks.getD i default).«at») (hst : t.state = (s.tasks.getD i default).state)
    (hw : t.wait = (s.tasks.getD i default).wait) (hr : t.ownersRetro = (s.tasks.getD i default).ownersRetro)
    (hTaken : ∀ p, tookReport t p = false → tookReport (s.tasks.getD i default) p = false) :
    CoreMemberInv { s with tasks := s.tasks.set i t } := by
  by_cases hi : i < s.tasks.length
  · let old := s.tasks.getD i default
    let b := { s with tasks := s.tasks.set i t }
    have hIdx := C5Frames.taskIndex_nodup hI.ids hi
    have hf : (taskIndex s.tasks old.id).2 = true := by rw [hIdx]
    have hread : MemberReads s b := by
      refine ⟨rfl, ?_⟩
      intro id p u hu hstand
      by_cases he : id = old.id
      · subst id
        have hs := lookup_set_member (u := t) hf hid
        rw [hIdx] at hs
        change taskWithId b old.id = some t at hs
        have hu' := Option.some.inj (hu.symm.trans hs)
        subst u
        have oldLookup : taskWithId s old.id = some old := by rw [taskWithId_eq, hIdx]; rfl
        exact ⟨old, oldLookup, by rwa [Task.memberStanding_congr hl hp hst hw] at hstand,
          stepAt_congr hl _, by unfold claimOf; rw [stepAt_congr hl, hr], hTaken p⟩
      · have hother := lookup_set_other hf hid he
        rw [hIdx] at hother
        exact ⟨u, hother.symm.trans hu, hstand, rfl, rfl, fun h => h⟩
    obtain ⟨hA, hW, hU⟩ := hread.keeps hI.members.agents hI.members.unowed hI.members.unique
      (fun _ ho => ho) (List.Sublist.refl _) (fun _ ho => ho)
    refine hI.of_members ⟨hA, hW, hU, ?_, hI.members.order⟩ rfl (C5Frames.map_id_set hid.symm)
    intro u hu hua
    rcases List.mem_or_eq_of_mem_set hu with h | rfl
    · exact hI.members.taskWait u h hua
    · rw [hw] at hua
      rw [grouped_congr hl hp]
      exact hI.members.taskWait _ (Rows.getD_mem hi) hua
  · rw [List.set_eq_of_length_le (by omega : s.tasks.length ≤ i)]
    exact hI

private theorem revivable_of_task_reads {a b : State} {w : AgentWaiter} {old new : Task}
    (hOld : taskWithId a w.task = some old) (hNew : taskWithId b w.task = some new)
    (hg : b.generation = a.generation) (ha : b.ownArchitect = a.ownArchitect)
    (hl : new.line = old.line) (hp : new.«at» = old.«at») (hs : new.state = old.state)
    (hw : new.wait = old.wait) (hr : new.ownersRetro = old.ownersRetro)
    (hTaken : tookReport new w.place = false → tookReport old w.place = false) :
    RevivableAfterTaskWaitClear b w → RevivableAfterTaskWaitClear a w := by
  have hStep : stepAt new w.place = stepAt old w.place := stepAt_congr hl _
  have hClaim : claimOf b new w.place = claimOf a old w.place := by
    unfold claimOf
    rw [hStep, hr, ha]
  have hStanding : memberStanding { new with wait := "" } w.place =
      memberStanding { old with wait := "" } w.place :=
    Task.memberStanding_congr (a := { old with wait := "" }) (b := { new with wait := "" }) hl hp hs rfl _
  rw [revivableAfterTaskWaitClear_iff hNew, revivableAfterTaskWaitClear_iff hOld, hg, hw, hStanding]
  simp only [WantsWait, hStep, hClaim]
  rintro ⟨hgen, hepisode, hwait, huntaken, hstanding, hWant⟩
  exact ⟨hgen, hepisode, hwait, hTaken huntaken, hstanding, hWant⟩

private theorem MemberClearInv.setTask_reads {s : State} (h : MemberClearInv s) (hd : C5Frames.DistinctTasks s)
    (i : Nat) (t : Task)
    (hid : t.id = (s.tasks.getD i default).id) (hl : t.line = (s.tasks.getD i default).line)
    (hp : t.«at» = (s.tasks.getD i default).«at») (hst : t.state = (s.tasks.getD i default).state)
    (hw : t.wait = (s.tasks.getD i default).wait) (hr : t.ownersRetro = (s.tasks.getD i default).ownersRetro)
    (hTaken : ∀ p, tookReport t p = false → tookReport (s.tasks.getD i default) p = false)
    (hChildren : t.agentHeldByChildren = true → (s.tasks.getD i default).agentHeldByChildren = true) :
    MemberClearInv { s with tasks := s.tasks.set i t } := by
  by_cases hi : i < s.tasks.length
  · let old := s.tasks.getD i default
    let b := { s with tasks := s.tasks.set i t }
    have hIdx : taskIndex s.tasks old.id = (i, true) := C5Frames.taskIndex_nodup hd hi
    have hf : (taskIndex s.tasks old.id).2 = true := congrArg Prod.snd hIdx
    have oldLookup : taskWithId s old.id = some old := by rw [taskWithId_eq, hIdx]; rfl
    have newLookup : taskWithId b old.id = some t := by
      have he := lookup_set_member (u := t) hf hid
      rw [hIdx] at he
      exact he
    have otherLookup (id : String) (hne : id ≠ old.id) : taskWithId b id = taskWithId s id := by
      have he := lookup_set_other hf hid hne
      rw [hIdx] at he
      exact he
    have hRev (w : AgentWaiter) : RevivableAfterTaskWaitClear b w → RevivableAfterTaskWaitClear s w := by
      by_cases hk : w.task = old.id
      · have ha : taskWithId s w.task = some old := by rwa [hk]
        have hb : taskWithId b w.task = some t := by rwa [hk]
        exact revivable_of_task_reads ha hb rfl rfl hl hp hst hw hr (hTaken w.place)
      · have he := otherLookup w.task hk
        cases hlook : taskWithId s w.task with
        | none => simp [RevivableAfterTaskWaitClear, he, hlook]
        | some u => rw [revivableAfterTaskWaitClear_iff (he.trans hlook), revivableAfterTaskWaitClear_iff hlook]; exact fun h => h
    refine ⟨dormant_unowed_frame hRev (List.Sublist.refl _) (fun _ ho => ho) h.1,
      ?_, h.2.2.1.setTask i t ?_, h.2.2.2.setTask i t ?_⟩
    · intro o ho u hlook
      by_cases hk : o.task = old.id
      · rw [hk, newLookup, Option.toList_some, List.mem_singleton] at hlook
        subst u
        exact hw.trans (h.2.1 o ho old (by simp [hk, oldLookup]))
      · exact h.2.1 o ho u (by rwa [otherLookup _ hk] at hlook)
    · intro hheld
      exact hst.trans (h.2.2.1 old (Rows.getD_mem hi) (hChildren hheld))
    · intro hne he
      exact hst.trans (h.2.2.2 old (Rows.getD_mem hi) hne (he.trans hid))
  · rw [List.set_eq_of_length_le (Nat.le_of_not_gt hi)]
    exact h

private theorem clear_wait_keeps_live_queue {s : State} {t : Task}
    (hFound : (taskIndex s.tasks t.id).2 = true) (hLookup : taskWithId s t.id = some t)
    (hWait : t.wait ≠ "") (hOwned : ∀ w ∈ s.agentWaiters, w.episode ≠ 0)
    (hUnowed : MemberWaitsUnowed s) (hDormant : MemberWaitsUnowedOnClear s) :
    let b := { s with tasks := putTask s.tasks (taskIndex s.tasks t.id).1 { t with wait := "" } }
    MemberWaitsUnowed b := by
  let u := { t with wait := "" }
  let b := { s with tasks := putTask s.tasks (taskIndex s.tasks t.id).1 u }
  have hEqual (w : AgentWaiter) (hne : w.task ≠ t.id) :
      taskWithId b w.task = taskWithId s w.task := lookup_set_other (u := u) hFound rfl hne
  have hWoke (w : AgentWaiter) (hmem : w ∈ s.agentWaiters) (hkey : w.task = t.id)
      (hvalid : validMemberWait b w = true) :
      RevivableAfterTaskWaitClear s w := by
    have ht : taskWithId b t.id = some u := lookup_set_member hFound rfl
    have hfind : taskWithId b w.task = some u := by rwa [hkey]
    simp only [validMemberWait, Bool.and_eq_true, hfind, Option.any_some, beq_iff_eq] at hvalid
    have hg := ((standing_wait_valid hfind hvalid.2).mp hvalid.1).1
    refine ⟨hg, hOwned w hmem, t, ?_, hWait, ?_⟩
    · simp [hkey, hLookup]
    · simpa only [hkey] using hvalid.1
  intro w hmem hv v htask hstand owe howe hokey
  by_cases hkey : w.task = t.id
  · have hvalid : validMemberWait b w = true := by simp [validMemberWait, hv, lookup_of_mem htask, hstand]
    exact hDormant w hmem (hWoke w hmem hkey hvalid) owe howe hokey
  · have he := hEqual w hkey
    have hv' := (invalidAgentWait_lookup_frame w he rfl rfl).symm.trans hv
    exact hUnowed w hmem hv' v (by simpa only [he] using htask) hstand owe howe hokey

private theorem MemberInv.clearWait {s : State} {t : Task} (h : MemberInv s)
    (hFound : (taskIndex s.tasks t.id).2 = true) (hLookup : taskWithId s t.id = some t)
    (hWait : t.wait ≠ "") (hOwned : HeldStartsOwned s) (hDormant : MemberWaitsUnowedOnClear s)
    (hPlanned : ∀ o ∈ s.runningAgents, o.task = t.id → o.agent = (stepAt t o.place).1.agent) :
    MemberInv { s with tasks := putTask s.tasks (taskIndex s.tasks t.id).1 { t with wait := "" } } := by
  let u := { t with wait := "" }
  let b := { s with tasks := putTask s.tasks (taskIndex s.tasks t.id).1 u }
  have hThis : taskWithId b t.id = some u := lookup_set_member hFound rfl
  have hOther (id : String) (hne : id ≠ t.id) :
      taskWithId b id = taskWithId s id := lookup_set_other (u := u) hFound rfl hne
  change MemberInv b
  refine ⟨?_, clear_wait_keeps_live_queue hFound hLookup hWait hOwned h.unowed hDormant, h.unique, ?_, h.order⟩
  · intro o ho v hv hStand
    by_cases hk : o.task = t.id
    · rw [hk, hThis, Option.toList_some, List.mem_singleton] at hv
      subst v
      exact hPlanned o ho hk
    · exact h.agents o ho v (by rwa [hOther _ hk] at hv) hStand
  · intro v hv hAgent
    rcases List.mem_or_eq_of_mem_set hv with hv | rfl
    · exact h.taskWait v hv hAgent
    · exact ((by decide : ("" : String) ≠ WaitAgent) hAgent).elim

private theorem clear_wait_keeps_dormant_and_occupants {s : State} {t : Task}
    (hFound : (taskIndex s.tasks t.id).2 = true) (hLookup : taskWithId s t.id = some t)
    (hDormant : MemberWaitsUnowedOnClear s)
    (hEmpty : ∀ o ∈ s.runningAgents, o.task ≠ t.id →
      ∀ v ∈ (taskWithId s o.task).toList, v.wait = "")
    (hChildren : ChildrenHeldTaskAwaits s) (hOwner : ChildrenWaitOwnerAwaits s) :
    MemberClearInv { s with tasks := putTask s.tasks (taskIndex s.tasks t.id).1 { t with wait := "" } } := by
  let u := { t with wait := "" }
  let b := { s with tasks := putTask s.tasks (taskIndex s.tasks t.id).1 u }
  have hHere : taskWithId b t.id = some u := lookup_set_member hFound rfl
  have hOther (id : String) (hne : id ≠ t.id) :
      taskWithId b id = taskWithId s id := lookup_set_other (u := u) hFound rfl hne
  have hRev (w : AgentWaiter) : RevivableAfterTaskWaitClear b w → RevivableAfterTaskWaitClear s w := by
    by_cases hk : w.task = t.id
    · have hu : taskWithId b w.task = some u := by rwa [hk]
      rw [revivableAfterTaskWaitClear_iff hu]
      simp [u]
    · have he := hOther w.task hk
      cases hlook : taskWithId s w.task with
      | none => simp [RevivableAfterTaskWaitClear, he, hlook]
      | some v =>
        rw [revivableAfterTaskWaitClear_iff (he.trans hlook), revivableAfterTaskWaitClear_iff hlook]
        exact fun h => h
  have hMem : t ∈ s.tasks := by
    unfold taskWithId at hLookup
    exact List.mem_of_find?_eq_some hLookup
  refine ⟨dormant_unowed_frame hRev (List.Sublist.refl _) (fun _ ho => ho) hDormant, ?_,
    hChildren.setTask _ u (hChildren t hMem), hOwner.setTask _ u (hOwner t hMem)⟩
  · intro o ho v hv
    by_cases hk : o.task = t.id
    · rw [hk, hHere, Option.toList_some, List.mem_singleton] at hv
      subst v
      rfl
    · exact hEmpty o ho hk v (by rwa [hOther _ hk] at hv)

private theorem set_wait_keeps_dormant {s : State} {t : Task} (wait : String)
    (hFound : (taskIndex s.tasks t.id).2 = true) (hLookup : taskWithId s t.id = some t)
    (hLive : MemberWaitsUnowed s) (hDormant : MemberWaitsUnowedOnClear s) :
    let b := { s with tasks := putTask s.tasks (taskIndex s.tasks t.id).1 { t with wait } }
    MemberWaitsUnowedOnClear b := by
  let u := { t with wait }
  let b := { s with tasks := putTask s.tasks (taskIndex s.tasks t.id).1 u }
  have hHere (w : AgentWaiter) (hk : w.task = t.id) : taskWithId b w.task = some u := by
    rw [hk]
    exact lookup_set_member hFound rfl
  have hOther (w : AgentWaiter) (hk : w.task ≠ t.id) :
      RevivableAfterTaskWaitClear b w → RevivableAfterTaskWaitClear s w := by
    have he : taskWithId b w.task = taskWithId s w.task := lookup_set_other (u := u) hFound rfl hk
    cases hlook : taskWithId s w.task with
    | none => simp [RevivableAfterTaskWaitClear, he, hlook]
    | some v =>
      rw [revivableAfterTaskWaitClear_iff (he.trans hlook), revivableAfterTaskWaitClear_iff hlook]
      exact fun h => h
  have hNew (w : AgentWaiter) (hk : w.task = t.id) (hr : RevivableAfterTaskWaitClear b w) :
      w.generation = s.generation ∧ w.episode ≠ 0 ∧ tookReport t w.place = false ∧
        memberStanding { t with wait := "" } w.place = true ∧ WantsWait s t w := by
    obtain ⟨hgen, hep, _, hmark, hstand, hWant⟩ := (revivableAfterTaskWaitClear_iff (hHere w hk)).mp hr
    exact ⟨hgen, hep, hmark, hstand, hWant⟩
  intro w hw hr o ho hkey
  by_cases hk : w.task = t.id
  · have hRead : taskWithId s w.task = some t := by rwa [hk]
    obtain ⟨hgen, hep, hmark, hstand, hWant⟩ := hNew w hk hr
    by_cases he : t.wait = ""
    · have hStand : memberStanding t w.place = true := by simpa [← he] using hstand
      have hValid := (standing_wait_valid hRead hStand).mpr ⟨hgen, hWant, hmark⟩
      exact hLive w hw hValid t (by simp [hRead]) hStand o ho hkey
    · exact hDormant w hw ((revivableAfterTaskWaitClear_iff hRead).mpr
        ⟨hgen, hep, he, hmark, hstand, hWant⟩) o ho hkey
  · exact hDormant w hw (hOther w hk hr) o ho hkey

private theorem set_wait_keeps_clear {s : State} (hLive : MemberWaitsUnowed s) (h : MemberClearInv s)
    (hd : C5Frames.DistinctTasks s) (i : Nat) (wait : String)
    (hOcc : ∀ o ∈ s.runningAgents, o.task = (s.tasks.getD i default).id → wait = "") :
    MemberClearInv { s with tasks := putTask s.tasks i { s.tasks.getD i default with wait } } := by
  let t := s.tasks.getD i default
  let u := { t with wait }
  let b := { s with tasks := putTask s.tasks i u }
  change MemberClearInv b
  by_cases hi : i < s.tasks.length
  · have hIndex : taskIndex s.tasks t.id = (i, true) := C5Frames.taskIndex_nodup hd hi
    have hFound : (taskIndex s.tasks t.id).2 = true := congrArg Prod.snd hIndex
    have hLookup : taskWithId s t.id = some t := by rw [taskWithId_eq, hIndex]; rfl
    have hUnowed : MemberWaitsUnowedOnClear b := by
      have he := set_wait_keeps_dormant wait hFound hLookup hLive h.1
      dsimp only at he
      rwa [hIndex] at he
    have hMem : t ∈ s.tasks := Rows.getD_mem hi
    refine ⟨hUnowed, ?_, h.2.2.1.setTask i u (h.2.2.1 t hMem), h.2.2.2.setTask i u (h.2.2.2 t hMem)⟩
    intro o ho v hv
    by_cases hKey : o.task = t.id
    · have hHere := lookup_set_member (s := s) (u := u) hFound rfl
      rw [hIndex] at hHere
      change taskWithId b t.id = some u at hHere
      rw [hKey, hHere, Option.toList_some, List.mem_singleton] at hv
      subst v
      exact hOcc o ho hKey
    · have hOther := lookup_set_other (s := s) (u := u) hFound rfl hKey
      rw [hIndex] at hOther
      change taskWithId b o.task = taskWithId s o.task at hOther
      exact h.2.1 o ho v (by rwa [hOther] at hv)
  · have hb : b = s := by
      unfold b putTask
      rw [List.set_eq_of_length_le (Nat.le_of_not_gt hi)]
    rwa [hb]

private theorem forget_and_set_wait_keeps_clear (q : Stepping) (h : MemberClearInv q.s)
    (hCore : CoreMemberInv q.s) (i : Nat) (wait : String) :
    let t := q.s.tasks.getD i default
    let b := forgetRunningAgent q t.id
    MemberClearInv { b.s with tasks := putTask b.s.tasks i { t with wait } } := by
  let t := q.s.tasks.getD i default
  let b := forgetRunningAgent q t.id
  have ht : b.s.tasks = q.s.tasks := by unfold b; rw [forgetRunningAgent_spec]
  have hd : C5Frames.DistinctTasks b.s := by
    unfold C5Frames.DistinctTasks
    rw [ht]
    exact hCore.ids
  have hOcc (o : AgentOccupant) (ho : o ∈ b.s.runningAgents) :
      o.task = (b.s.tasks.getD i default).id → wait = "" := by
    rw [ht]
    exact fun he => (forgetRunningAgent_absent q t.id hCore.known o ho he).elim
  have hb : MemberClearInv b.s := h.forgetRunningAgent t.id
  have hLive : MemberWaitsUnowed b.s := (hCore.members.forgetRunningAgent t.id).unowed
  change MemberClearInv { b.s with tasks := putTask b.s.tasks i { t with wait } }
  simpa only [ht, t] using set_wait_keeps_clear hLive hb hd i wait hOcc

private theorem MemberClearInv.waitVerifying {q : Stepping} (h : MemberClearInv q.s)
    (hCore : CoreMemberInv q.s) (i : Nat) : MemberClearInv (Workflow.waitVerifying q i).s := by
  unfold Workflow.waitVerifying
  split
  · exact h
  · exact forget_and_set_wait_keeps_clear q h hCore i WaitVerifying

private theorem replace_nonstanding_keeps_clear {a b : State} {x : String} {t : Task} (h : MemberClearInv a)
    (hFound : (taskIndex a.tasks x).2 = true) (hid : t.id = x)
    (hStanding : ∀ p, memberStanding { t with wait := "" } p = false)
    (ht : b.tasks = a.tasks.set (taskIndex a.tasks x).1 t)
    (hgen : b.generation = a.generation) (harch : b.ownArchitect = a.ownArchitect)
    (hWaiters : b.agentWaiters.Sublist a.agentWaiters)
    (hOwed : ∀ o ∈ b.owed, o ∈ a.owed ∨ o.task = x)
    (hOcc : ∀ o ∈ b.runningAgents, (o.task = x → t.wait = "") ∧ (o.task ≠ x → o ∈ a.runningAgents))
    (hFlag : t.agentHeldByChildren = true → t.state = TaskAwaitingChildren)
    (hOwner : b.childrenWait.owner = a.childrenWait.owner)
    (hNewOwner : a.childrenWait.owner ≠ "" → a.childrenWait.owner = t.id → t.state = TaskAwaitingChildren) :
    MemberClearInv b := by
  have hHere : taskWithId b x = some t := by
    have hh := lookup_set_member (s := a) hFound hid
    simpa only [taskWithId, ht] using hh
  have hOther (id : String) (hne : id ≠ x) : taskWithId b id = taskWithId a id := by
    have hh := lookup_set_other (s := a) hFound hid hne
    simpa only [taskWithId, ht] using hh
  have hRev (w : AgentWaiter) (hw : RevivableAfterTaskWaitClear b w) :
      w.task ≠ x ∧ RevivableAfterTaskWaitClear a w := by
    have hKey : w.task ≠ x := by
      intro hk
      have hl : taskWithId b w.task = some t := by rwa [hk]
      have hs := ((revivableAfterTaskWaitClear_iff hl).mp hw).2.2.2.2.1
      rw [hStanding] at hs
      cases hs
    refine ⟨hKey, ?_⟩
    have he := hOther w.task hKey
    cases hl : taskWithId a w.task with
    | none =>
      have hNone := he.trans hl
      simp [RevivableAfterTaskWaitClear, hNone] at hw
    | some old =>
      rw [revivableAfterTaskWaitClear_iff (he.trans hl)] at hw
      rw [revivableAfterTaskWaitClear_iff hl]
      simpa only [hgen, WantsWait, claimOf, harch] using hw
  refine ⟨?_, ?_, ?_, ?_⟩
  · intro w hw hv o ho hok
    obtain ⟨hne, hOld⟩ := hRev w hv
    rcases hOwed o ho with ho | he
    · exact h.1 w (hWaiters.subset hw) hOld o ho hok
    · exact (hne (hok.symm.trans he)).elim
  · intro o ho u hl
    by_cases hk : o.task = x
    · rw [hk, hHere, Option.toList_some, List.mem_singleton] at hl
      subst u
      exact (hOcc o ho).1 hk
    · exact h.2.1 o ((hOcc o ho).2 hk) u (by rwa [hOther _ hk] at hl)
  · intro u hu
    rw [ht] at hu
    rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · exact h.2.2.1 u hu
    · exact hFlag
  · intro u hu hne he
    rw [ht] at hu
    rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · exact h.2.2.2 u hu (hOwner ▸ hne) (hOwner ▸ he)
    · exact hNewOwner (hOwner ▸ hne) (hOwner ▸ he)

private theorem replace_ungrouped_keeps_clear {a b : State} {x : String} {t : Task} (h : MemberClearInv a)
    (hFound : (taskIndex a.tasks x).2 = true) (hid : t.id = x) (hg : grouped t = false)
    (ht : b.tasks = a.tasks.set (taskIndex a.tasks x).1 t)
    (hgen : b.generation = a.generation) (harch : b.ownArchitect = a.ownArchitect)
    (hWaiters : b.agentWaiters.Sublist a.agentWaiters)
    (hOwed : ∀ o ∈ b.owed, o ∈ a.owed ∨ o.task = x)
    (hOcc : ∀ o ∈ b.runningAgents, (o.task = x → t.wait = "") ∧ (o.task ≠ x → o ∈ a.runningAgents))
    (hFlag : t.agentHeldByChildren = true → t.state = TaskAwaitingChildren)
    (hOwner : b.childrenWait.owner = a.childrenWait.owner)
    (hNewOwner : a.childrenWait.owner ≠ "" → a.childrenWait.owner = t.id → t.state = TaskAwaitingChildren) :
    MemberClearInv b := by
  have hc : grouped { t with wait := "" } = false := (grouped_congr rfl rfl).trans hg
  exact replace_nonstanding_keeps_clear h hFound hid (fun p => by simp [memberStanding, hc]) ht hgen harch
    hWaiters hOwed hOcc hFlag hOwner hNewOwner

private theorem MemberClearInv.unfilter_waiters {s : State} (keep : AgentWaiter → Bool)
    (h : MemberClearInv { s with agentWaiters := s.agentWaiters.filter keep })
    (hKeep : ∀ w ∈ s.agentWaiters, RevivableAfterTaskWaitClear s w → keep w = true) :
    MemberClearInv s := by
  let a := { s with agentWaiters := s.agentWaiters.filter keep }
  have hRev (w : AgentWaiter) : RevivableAfterTaskWaitClear a w ↔ RevivableAfterTaskWaitClear s w :=
    revivable_frame rfl rfl rfl w
  refine ⟨?_, h.2⟩
  intro w hw hr
  exact h.1 w (List.mem_filter.mpr ⟨hw, hKeep w hw hr⟩) ((hRev w).mpr hr)

private theorem waitAgent_keeps_clear (q : Stepping) (t : Task) (stp : LineStep) (start : Owe)
    (since : Core.Time) (h : MemberClearInv q.s) (hf : (taskIndex q.s.tasks t.id).2 = true)
    (ht : taskWithId q.s t.id = some t) (hg : grouped t = false)
    (hOcc : ∀ o ∈ q.s.runningAgents, o.task ≠ t.id) :
    MemberClearInv (waitAgent q t stp start since).s := by
  let u := { t with wait := WaitAgent }
  let b := (waitAgent q t stp start since).s
  let keep := fun w : AgentWaiter => w.task != t.id
  let a := { b with agentWaiters := b.agentWaiters.filter keep }
  obtain ⟨_, _, _, w, cmp, -, -, -, -, -, hq, -, -, -, hwt, _⟩ :=
    Rows.EnterExact.waitAgent_shape q t stp start since
  have hSub : a.agentWaiters.Sublist q.s.agentWaiters := by
    change (b.agentWaiters.filter keep).Sublist _
    rw [show b.agentWaiters = _ from hq]
    exact (filter_put_sublist keep _ w cmp (by simp [keep, hwt])).trans List.filter_sublist
  have hTasks : b.tasks = q.s.tasks.set (taskIndex q.s.tasks t.id).1 u := by
    unfold b
    rw [waitAgent_eq]
  have hMem : t ∈ q.s.tasks := List.mem_of_find?_eq_some ht
  have hA : MemberClearInv a := by
    refine replace_ungrouped_keeps_clear (t := u) h hf rfl hg hTasks ?_ ?_ hSub ?_ ?_ ?_ ?_ ?_
    · unfold a b; rw [waitAgent_eq]
    · unfold a b; rw [waitAgent_eq]
    · intro o ho
      refine Or.inl ?_
      change o ∈ (waitAgent q t stp start since).s.owed at ho
      rwa [waitAgent_eq] at ho
    · intro o ho
      change o ∈ (waitAgent q t stp start since).s.runningAgents at ho
      rw [waitAgent_eq] at ho
      exact ⟨fun he => (hOcc o ho he).elim, fun _ => ho⟩
    · exact h.2.2.1 t hMem
    · unfold a b; rw [waitAgent_eq]
    · exact h.2.2.2 t hMem
  refine MemberClearInv.unfilter_waiters (s := b) keep hA ?_
  intro w _ hv
  have hn : w.task ≠ t.id := by
    intro he
    have hlook : taskWithId b w.task = some u := by
      rw [he]
      simpa only [taskWithId, hTasks] using (lookup_set_member (u := u) hf rfl)
    have hStand := ((revivableAfterTaskWaitClear_iff hlook).mp hv).2.2.2.2.1
    have hg' : grouped { u with wait := "" } = false := hg
    simp [memberStanding, hg'] at hStand
  simp [keep, hn]

private theorem MemberClearInv.holdRetro {q : Stepping} {t : Task} (h : MemberClearInv q.s)
    (hf : (taskIndex q.s.tasks t.id).2 = true) (hNotHeld : t.agentHeldByChildren ≠ true)
    (hNotOwner : q.s.childrenWait.owner ≠ "" → q.s.childrenWait.owner ≠ t.id) (hold : RetroHold) (n : Notice) :
    MemberClearInv (Workflow.holdRetro q (taskIndex q.s.tasks t.id).1 t hold n).s := by
  let fresh := !t.retroHeldTold.contains hold.code
  let T := { t with
    state := TaskHeldForChildren, wait := ""
    retroHeldTold := if fresh = true then sortStrings (t.retroHeldTold ++ [hold.code]) else t.retroHeldTold }
  let b := { q with s.tasks := q.s.tasks.set (taskIndex q.s.tasks t.id).1 T }
  have hB : MemberClearInv b.s :=
    replace_nonstanding_keeps_clear (t := T) h hf rfl
      (fun p => by simp [memberStanding, T, TaskHeldForChildren, TaskRunning, TaskHeld]) rfl rfl rfl
      (List.Sublist.refl _) (fun _ ho => Or.inl ho) (fun _ ho => ⟨fun _ => rfl, fun _ => ho⟩)
      (fun hf => (hNotHeld hf).elim) rfl (fun hn he => (hNotOwner hn he).elim)
  have hTell : MemberClearInv (tellEnded b n).s := by
    rw [tellEnded_spec]
    exact hB.frame rfl rfl rfl (List.Sublist.refl _) (fun _ ho => ho) (fun _ ho => ho) rfl
  rw [holdRetro_eq]
  change MemberClearInv (if fresh = true then
    (emit (tellEnded b n) (retroHeldOf q.s T hold)).2 else tellEnded b n).s
  split
  · exact hTell.frame rfl rfl rfl (List.Sublist.refl _) (fun _ ho => ho) (fun _ ho => ho) rfl
  · exact hTell

private theorem awaitChildren_keeps_clear (q : Stepping) (i : Nat) (mb : Bool) (c : Handoff) (r : String)
    (n : Notice) (hi : i < q.s.tasks.length) (hd : C5Frames.DistinctTasks q.s) (h : MemberClearInv q.s)
    (hOcc : ∀ o ∈ q.s.runningAgents, o.task ≠ (q.s.tasks.getD i default).id) :
    MemberClearInv (awaitChildren q i (q.s.tasks.getD i default) mb c r n).s := by
  let t := q.s.tasks.getD i default
  let u := { t with state := TaskAwaitingChildren }
  let a := { q.s with tasks := q.s.tasks.set i u }
  have hIdx : taskIndex q.s.tasks t.id = (i, true) := C5Frames.taskIndex_nodup hd hi
  have hf : (taskIndex q.s.tasks t.id).2 = true := congrArg Prod.snd hIdx
  have hA : MemberClearInv a := by
    refine replace_nonstanding_keeps_clear (t := u) h hf rfl ?_ ?_ rfl rfl (List.Sublist.refl _)
      (fun _ ho => Or.inl ho) (fun o ho => ⟨fun he => (hOcc o ho he).elim, fun _ => ho⟩)
      (fun _ => rfl) rfl (fun _ _ => rfl)
    · intro p
      simp [memberStanding, u, TaskAwaitingChildren, TaskRunning, TaskHeld]
    · change q.s.tasks.set i u = q.s.tasks.set (taskIndex q.s.tasks t.id).1 u
      rw [hIdx]
  obtain ⟨cs, he⟩ := awaitChildren_eq q i t mb c r n
  rw [he]
  refine ⟨hA.1, hA.2.1, hA.2.2.1, ?_⟩
  intro v hv _ hOwner
  have ha : (a.tasks.map (·.id)).Nodup := by
    change ((q.s.tasks.set i u).map (·.id)).Nodup
    rw [C5Frames.map_id_set (x := u) rfl]
    exact hd
  have hu : u ∈ a.tasks := by
    have hLen : i < a.tasks.length := by change i < (q.s.tasks.set i u).length; rwa [List.length_set]
    have hGet : a.tasks.getD i default = u := C5Frames.getD_set_self hi
    rw [← hGet]
    exact Rows.getD_mem hLen
  have hEq : v = u := C5Frames.eq_of_ids_nodup ha hv hu hOwner.symm
  exact congrArg Task.state hEq

private theorem waitAttestation_keeps_clear (q : Stepping) (i : Nat)
    (hCore : CoreMemberInv q.s) (h : MemberClearInv q.s) : MemberClearInv (waitAttestation q i).s := by
  rw [waitAttestation_eq]
  split
  · let t := q.s.tasks.getD i default
    let m := waitMatch t
    let a := mootOwed q m Core.EntrySuperseded
    have ht : a.s.tasks = q.s.tasks := by unfold a; rw [Workflow.mootOwed_eq]
    have hk : a.s.runningAgentsKnown = q.s.runningAgentsKnown := by unfold a; rw [Workflow.mootOwed_eq]
    have ha : CoreMemberInv a.s :=
      hCore.of_members (hCore.members.mootOwed m Core.EntrySuperseded) hk (congrArg (List.map (·.id)) ht)
    have hClear : MemberClearInv a.s := h.mootOwed m Core.EntrySuperseded
    let b := forgetRunningAgent a t.id
    change MemberClearInv { b.s with tasks := putTask b.s.tasks i { t with wait := WaitAttestation } }
    simpa only [ht, b, t] using forget_and_set_wait_keeps_clear a hClear ha i WaitAttestation
  · exact h

private theorem awaitAgent_held_keeps_clear (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat)
    (stp : LineStep) (since : Core.Time) (hT : AwaitAgentRepeat.Takes s start ti stp)
    (hg : grouped (s.tasks.getD ti default) = false) (hk : s.runningAgentsKnown = true)
    (h : MemberClearInv s) : MemberClearInv (AwaitAgentRepeat.held s at_ start ti stp since).s := by
  let t := s.tasks.getD ti default
  let q : Stepping := { s, effects := [], «at» := at_ }
  let a := mootOwed q (fun o => o.task == t.id && o.place == t.«at» && o.role == stp.role) Core.EntrySuperseded
  let x := forgetRunningAgent a t.id
  have hQ : MemberClearInv q.s := h
  have hX : MemberClearInv x.s := (hQ.mootOwed _ _).forgetRunningAgent _
  have hTasks : x.s.tasks = s.tasks := by unfold x a q; rw [forgetRunningAgent_spec, Workflow.mootOwed_eq]
  have hf : (taskIndex s.tasks start.task).2 = true := by rw [hT.1]
  have hid := (C5Frames.taskIndex_found hf).2.2
  rw [hT.1] at hid
  have he : taskIndex x.s.tasks t.id = (ti, true) := by rw [hTasks, show t.id = start.task from hid, hT.1]
  have hl : taskWithId x.s t.id = some t := by
    rw [taskWithId_eq, he]
    simp only [↓reduceIte, hTasks, t]
  have hKnown : a.s.runningAgentsKnown = true := by unfold a q; rwa [Workflow.mootOwed_eq]
  exact waitAgent_keeps_clear x t stp start since hX (congrArg Prod.snd he) hl hg
    (forgetRunningAgent_absent a t.id hKnown)

private theorem startFromOwn_keeps_clear {q : Stepping} {i : Nat} {out : State} {effs : List Effect}
    (hr : StartReady q.s i) (hm : memberStanding
      (q.s.tasks.getD (taskIndex q.s.tasks (q.s.agentWaiters.getD i default).task).1 default)
      (q.s.agentWaiters.getD i default).place = false)
    (h : StartFromOwn q i out effs) (hI : MemberInv q.s) (hC : MemberClearInv q.s) : MemberClearInv out := by
  let w := q.s.agentWaiters.getD i default
  let ti := (taskIndex q.s.tasks w.task).1
  let t := q.s.tasks.getD ti default
  let stp := (stepAt t t.«at»).1
  let t₀ := { t with wait := "" }
  let held := retroHoldOf q.s t₀
  let waiting := if HoldPoint t₀ then { t₀ with retroHeldTold := [] } else t₀
  let take := stp.phase == Merging && takesMergeAtMove q.s waiting
  let base := stp.phase == Merging && waiting.pullState == PullRequestMerged && waiting.pullMergedIntoIssueBase
  have hv : invalidAgentWait q.s w = "" := (staleWait_eq _ _).symm.trans hr.2.2.1
  have hf := invalidAgentWait_found hv
  obtain ⟨_, hmem, hid⟩ := C5Frames.taskIndex_found hf
  have hState : t.state = TaskRunning := by
    have hReady := hr.2.2.2.1
    change (taskWithId q.s w.task).any (fun t => t.state == TaskRunning && !t.agentHeldByChildren) = true at hReady
    rw [show taskWithId q.s w.task = some t by rw [taskWithId_eq, hf, if_pos rfl], Option.any_some] at hReady
    exact beq_iff_eq.mp ((Bool.and_eq_true _ _).mp hReady).1
  have hNoAwait : t.state ≠ TaskAwaitingChildren := by rw [hState]; decide
  have hNotHeld : t.agentHeldByChildren ≠ true := fun hh => hNoAwait (hC.2.2.1 t hmem hh)
  have hNotOwner : q.s.childrenWait.owner ≠ "" → q.s.childrenWait.owner ≠ w.task :=
    fun hn he => hNoAwait (hC.2.2.2 t hmem hn (he.trans hid.symm))
  have hg : grouped t = false := hI.taskWait _ hmem (invalidAgentWait_waits hv hm)
  have hWaitingGroup : grouped waiting = false := by unfold waiting; split <;> exact hg
  have hWaitingId : waiting.id = w.task := by unfold waiting; split <;> exact hid
  have hWaitingWait : waiting.wait = "" := by unfold waiting; split <;> rfl
  have hFlag : waiting.agentHeldByChildren ≠ true := by unfold waiting; split <;> exact hNotHeld
  have hSub : (q.s.agentWaiters.take i ++ q.s.agentWaiters.drop (i + 1)).Sublist q.s.agentWaiters := by
    rw [← List.eraseIdx_eq_take_drop_succ]
    exact List.eraseIdx_sublist _ _
  unfold StartFromOwn at h
  dsimp only at h
  by_cases hHeld : held.2 = true
  · rw [(h.1 hHeld).1]
    let X := { t₀ with state := TaskHeldForChildren, retroHeldTold :=
      if !t₀.retroHeldTold.contains held.1.code then sortStrings (t₀.retroHeldTold ++ [held.1.code]) else t₀.retroHeldTold }
    refine replace_ungrouped_keeps_clear hC (t := X) hf hid hg rfl rfl rfl hSub (fun _ ho => Or.inl ho)
      ?_ (fun hh => (hNotHeld hh).elim) rfl (fun hn he => (hNotOwner hn (he.trans hid)).elim)
    intro o ho
    refine ⟨fun _ => rfl, fun hk => ?_⟩
    rcases (heldRetroAgents_adds q.s t hI.order).2 o ho with ho | he
    · exact ho
    · exact (hk (he.trans hid)).elim
  · have hHeld' := Bool.eq_false_iff.mpr hHeld
    by_cases hTake : take = true
    · rw [(h.2.1 hHeld' hTake).1]
      let X := { waiting with state := TaskVerifying }
      refine replace_ungrouped_keeps_clear hC (t := X) hf hWaitingId hWaitingGroup rfl rfl rfl hSub
        (fun _ ho => Or.inl (List.mem_filter.mp ho).1) ?_ (fun hh => (hFlag hh).elim) rfl
        (fun hn he => (hNotOwner hn (he.trans hWaitingId)).elim)
      intro o ho
      refine ⟨fun _ => hWaitingWait, fun _ => ?_⟩
      unfold leftAgents at ho
      split at ho
      · exact ho
      · split at ho
        · exact (List.mem_filter.mp ho).1
        · exact ho
    · have hTake' := Bool.eq_false_iff.mpr hTake
      by_cases hBase : base = true
      · rw [(h.2.2.1 hHeld' hTake' hBase).1]
        exact replace_ungrouped_keeps_clear hC hf hWaitingId hWaitingGroup rfl rfl rfl hSub
          (fun _ ho => Or.inl (List.mem_filter.mp ho).1) (fun _ ho => ⟨fun _ => hWaitingWait, fun _ => ho⟩)
          (fun hh => (hFlag hh).elim) rfl (fun hn he => (hNotOwner hn (he.trans hWaitingId)).elim)
      · have hBase' := Bool.eq_false_iff.mpr hBase
        rw [(h.2.2.2 hHeld' hTake' hBase').1]
        refine replace_ungrouped_keeps_clear hC hf hWaitingId hWaitingGroup rfl rfl rfl hSub
          ?_ ?_ (fun hh => (hFlag hh).elim) rfl (fun hn he => (hNotOwner hn (he.trans hWaitingId)).elim)
        · intro o ho
          rcases List.mem_append.mp ho with ho | ho
          · exact Or.inl (List.mem_filter.mp ho).1
          · obtain rfl := List.mem_singleton.mp ho
            exact Or.inr hid
        · intro o ho
          refine ⟨fun _ => hWaitingWait, fun hk => ?_⟩
          rcases (startedAgents_adds q.s t stp w.claim hI.order).2 o ho with ho | he
          · exact ho
          · exact (hk (he.trans hid)).elim

private theorem startPass_keeps_clear {point : Option WorkPoint} (n i : Nat) (q out : Stepping)
    (hp : StartPass point n i q out) (hI : MemberInv q.s) (hC : MemberClearInv q.s) :
    MemberClearInv out.s := by
  have keep {q : Stepping} {i out effs} (hr : StartReady q.s i) (h : StartFrom q i out effs)
      (hi : MemberInv q.s ∧ MemberClearInv q.s) : MemberInv out ∧ MemberClearInv out := by
    cases hm : memberStanding (q.s.tasks.getD (taskIndex q.s.tasks (q.s.agentWaiters.getD i default).task).1 default)
        (q.s.agentWaiters.getD i default).place
    · exact ⟨startFromOwn_keeps hr hm (h.1 hm) hi.1, startFromOwn_keeps_clear hr hm (h.1 hm) hi.1 hi.2⟩
    · exact ⟨startFromMember_keeps hr hm (h.2 hm) hi.1, startFromMember_keeps_clear hr hm (h.2 hm) hi.2⟩
  exact (startPass_preserves (fun s => MemberInv s ∧ MemberClearInv s) keep n i q out hp ⟨hI, hC⟩).2

private theorem reconciled_keeps_clear (s : State) (at_ : Core.Time) (h : MemberClearInv s) :
    MemberClearInv (reconciled s at_).s :=
  h.frame rfl rfl rfl List.filter_sublist (fun _ ho => ho) (fun _ ho => ho) rfl

private theorem agentAvailable_keeps_clear (s : State) (e : Event) (he : e.kind = EventAgentAvailable)
    (hI : MemberInv s) (hC : MemberClearInv s) : MemberClearInv (step s e).1 := by
  by_cases hg : e.agentGeneration = s.generation
  · obtain ⟨hlinger, hstart⟩ := agent_available s e he hg
    have h := reconciled_keeps_clear s e.«at» hC
    cases hl : s.lingers
    · exact startPass_keeps_clear _ 0 _ _ (hstart hl) (reconciled_keeps s e.«at» hI) h
    · rw [hlinger hl]
      exact h
  · have hEq : step s e = (s, []) := by
      simp [step, he, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, agentAvailable, hg]
    rwa [hEq]

private theorem workPoint_keeps_clear (s : State) (e : Event) (he : e.kind = EventWorkPoint)
    (hp : e.point.kind = "start") (hI : MemberInv s) (hC : MemberClearInv s) : MemberClearInv (step s e).1 := by
  obtain ⟨hlinger, hstart⟩ := start_point s e he hp
  cases hl : s.lingers
  · exact startPass_keeps_clear _ 0 _ _ (hstart hl) hI hC
  · rw [hlinger hl]
    exact hC

private theorem CoreMemberInv.tellEnded {q : Stepping} (h : CoreMemberInv q.s) (n : Notice) :
    CoreMemberInv (Workflow.tellEnded q n).s := by
  refine h.of_members (h.members.tellEnded n) ?_ ?_ <;> rw [tellEnded_spec]

private theorem CoreMemberInv.mootOwed {q : Stepping} (h : CoreMemberInv q.s) (m : Owed → Bool)
    (why : Core.Withdrawal) : CoreMemberInv (Workflow.mootOwed q m why).s := by
  refine h.of_members (h.members.mootOwed m why) ?_ ?_ <;> rw [Workflow.mootOwed_eq]

private theorem endGroupRunsLoop_keeps_members (t : Task) (c : MemberReport) (target : Int64) :
    ∀ (ms : List MemberReport) (a : Stepping × Notice × StepRecord), CoreMemberInv a.1.s →
      CoreMemberInv (endGroupRunsLoop t c target ms a).1.s ∧ (endGroupRunsLoop t c target ms a).1.s.tasks = a.1.s.tasks
  | [], a, h => ⟨h, rfl⟩
  | m :: ms, (q, n, w), h => by
    let ending := endingOf q.s (memberView t m.place) m.step.phase m.row m.entry
    let told := if ms.isEmpty then q else tellEnded q ending.1
    let notice := if ms.isEmpty then ending.1 else n
    have hTell : CoreMemberInv told.s := by
      unfold told
      split
      · exact h
      · exact h.tellEnded _
    have hTasks : told.s.tasks = q.s.tasks := by
      unfold told
      split
      · rfl
      · rw [tellEnded_spec]
    simp only [endGroupRunsLoop]
    split
    · obtain ⟨hInv, hr⟩ := endGroupRunsLoop_keeps_members t c target ms (told, notice, ending.2) hTell
      exact ⟨hInv, hr.trans hTasks⟩
    · let run := if m.passed then { ending.2 with result := ResultPassed }
        else { ending.2 with result := ResultFailed, returnedTo := target }
      let e : Effect := { (default : Effect) with kind := EffectEndStep, step := run }
      let next := (emit told e).2
      have hNext : CoreMemberInv next.s := CoreMemberInv.emit (q := told) hTell e
      obtain ⟨hInv, hr⟩ := endGroupRunsLoop_keeps_members t c target ms (next, notice, w) hNext
      exact ⟨hInv, hr.trans hTasks⟩

private theorem endRerunRuns_keeps_members (q : Stepping) (x : String) (rs : List (MemberReport × String))
    (h : CoreMemberInv q.s) : CoreMemberInv (endRerunRuns q x rs).s ∧ (endRerunRuns q x rs).s.tasks = q.s.tasks := by
  have walk : ∀ (xs : List OpenRun) (b : Stepping), CoreMemberInv b.s →
      CoreMemberInv (xs.foldl endRunStopped b).s ∧ (xs.foldl endRunStopped b).s.tasks = b.s.tasks := by
    intro xs
    induction xs with
    | nil => exact fun _ h => ⟨h, rfl⟩
    | cons r rs ih =>
      intro b h
      rw [List.foldl_cons]
      have hn : CoreMemberInv (endRunStopped b r).s := by
        unfold endRunStopped
        dsimp only
        split
        · exact (h.mootOwed _ _).emit _
        · exact h.emit _
      obtain ⟨h', ht⟩ := ih _ hn
      exact ⟨h', ht.trans (endRunStopped_tasks b r)⟩
  unfold endRerunRuns
  obtain ⟨hP, ht⟩ := walk _ _ h
  exact ⟨hP.of_members (hP.members.frame rfl rfl rfl (List.Sublist.refl _) (List.Sublist.refl _)
    (fun _ ho => ho)) rfl rfl, ht⟩

private theorem enterGroupAgain_keeps_members (q : Stepping) (i : Nat) (place : Int64) (hi : i < q.s.tasks.length)
    (h : CoreMemberInv q.s) (hw : (q.s.tasks.getD i default).wait ≠ WaitAgent) :
    CoreMemberInv (enterGroupAgain q i place).s := by
  let t := q.s.tasks.getD i default
  let a := mootOwed q (fun o => o.task == t.id && (groupOf t).contains o.place) Core.NoLongerWanted
  let T := { t with «at» := place }
  have ha := h.mootOwed (fun o => o.task == t.id && (groupOf t).contains o.place) Core.NoLongerWanted
  have hi' : taskIndex a.s.tasks T.id = (i, true) := by
    unfold a
    rw [Workflow.mootOwed_eq]
    exact C5Frames.taskIndex_nodup h.ids hi
  have hA : CoreMemberInv a.s := ha
  unfold enterGroupAgain
  exact hA.enter_written (t := T) hi' (fun he => (hw he).elim) _ _ _ _

private theorem startMemberWait_known (q : Stepping) (ti i : Nat)
    (h : (stepAt (q.s.tasks.getD ti default) (q.s.agentWaiters.getD i default).place).1.phase ≠ Merging) :
    (startMemberWait q ti i).s.runningAgentsKnown = q.s.runningAgentsKnown := by
  unfold startMemberWait
  dsimp only
  rw [HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ h, Workflow.mootOwed_eq]
  unfold HandGroup.readyRest
  rw [tellEnded_spec, rememberRunningAgent_spec]
  dsimp only
  rw [owe_eq]
  split <;> rfl

private theorem startWaitingMembers_keeps_members (q : Stepping) (ti : Nat) (inputWaiters : List AgentWaiter)
    (hi : ti < q.s.tasks.length) (h : CoreMemberInv q.s) : CoreMemberInv (startWaitingMembers q ti inputWaiters).s := by
  unfold startWaitingMembers
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact h
  · rename_i hs
    have hm : memberStanding (q.s.tasks.getD ti default) (q.s.tasks.getD ti default).«at» = true := by
      cases he : memberStanding (q.s.tasks.getD ti default) (q.s.tasks.getD ti default).«at»
      · exact (hs (by rw [he] <;> rfl)).elim
      · rfl
    obtain ⟨hstate, hwait, hgroup, _⟩ := memberStanding_parts hm
    refine (C5Reach.forIn_keep (fun b : Stepping => b.s.tasks = q.s.tasks ∧ CoreMemberInv b.s)
      (⟨rfl, h⟩ : q.s.tasks = q.s.tasks ∧ CoreMemberInv q.s) ?_).2
    intro p hp b hb
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
    split
    · exact hb
    · rename_i hlen
      split <;> try exact hb
      split
      · exact hb
      · rename_i hready
        let i := (b.s.agentWaiters.findIdx? fun w =>
          w.task == (q.s.tasks.getD ti default).id && w.place == p && w.episode != 0).getD b.s.agentWaiters.length
        have hi' : i < b.s.agentWaiters.length := Nat.lt_of_not_le hlen
        have hpr := findIdx_getD_pred hi'
        have hw : (b.s.agentWaiters.getD i default).task = (q.s.tasks.getD ti default).id ∧
            (b.s.agentWaiters.getD i default).place = p := by
          simp only [Bool.and_eq_true, beq_iff_eq] at hpr
          exact hpr.1
        have hidx : taskIndex b.s.tasks (b.s.agentWaiters.getD i default).task = (ti, true) := by
          rw [hb.1, hw.1]
          exact C5Frames.taskIndex_nodup h.ids hi
        change ¬ (invalidAgentWait b.s (b.s.agentWaiters.getD i default) != "" || !agentWaitReady b.s i) =
          true at hready
        have hv : invalidAgentWait b.s (b.s.agentWaiters.getD i default) = "" := by
          by_cases he : invalidAgentWait b.s (b.s.agentWaiters.getD i default) = ""
          · exact he
          · have hh : (invalidAgentWait b.s (b.s.agentWaiters.getD i default) != "") = true := bne_iff_ne.mpr he
            exact (hready (by rw [hh] <;> rfl)).elim
        have hmem : memberStanding (b.s.tasks.getD ti default) (b.s.agentWaiters.getD i default).place = true := by
          rw [hb.1, hw.2, SettleRules.memberStanding_iff]
          exact ⟨hstate, hwait, hgroup, hp⟩
        have ht : taskWithId b.s (b.s.agentWaiters.getD i default).task = some (b.s.tasks.getD ti default) := by
          rw [taskWithId_eq, hidx]
          rfl
        have hn : (stepAt (b.s.tasks.getD ti default) (b.s.agentWaiters.getD i default).place).1.phase ≠ Merging := by
          rw [hb.1, hw.2]
          exact (isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped hgroup) hp)).2.2
        have hget : b.s.agentWaiters.getD i default = b.s.agentWaiters[i] := by
          simp [List.getD_eq_getElem?_getD, hi']
        rw [hget] at hmem hv ht
        obtain ⟨hA, hW, hU, hN, hS, hT⟩ := startMemberWait_keeps b ti i hi' hb.2.members.agents
          hb.2.members.unowed hb.2.members.unique hb.2.members.taskWait hb.2.members.order ht hmem hv
        exact ⟨hT.trans hb.1, hb.2.of_members ⟨hA, hW, hU, hN, hS⟩
          (startMemberWait_known _ _ _ hn) (congrArg (List.map (·.id)) hT)⟩

private theorem rerunEach_keeps_members (ti : Nat) :
    ∀ (rs : List (MemberReport × String)) (q : Stepping) (hi : ti < q.s.tasks.length),
      CoreMemberInv q.s → (∀ m ∈ rs, isStepPlace (q.s.tasks.getD ti default) m.1.place = true) →
      CoreMemberInv (rerunEach q ti rs).s
  | [], _, _, h, _ => h
  | (m, reason) :: rs, q, hi, h, hp => by
    let t := q.s.tasks.getD ti default
    let a := enterMember q t m.place false default reason default false default
    have hsp := hp (m, reason) List.mem_cons_self
    have hIdx := C5Frames.taskIndex_nodup h.ids hi
    have ht : taskWithId q.s t.id = some t := by rw [taskWithId_eq, hIdx]; rfl
    have hT : a.s.tasks = q.s.tasks := Rows.enterMember_tasks _ _ _ _ _ _ _ _ _ hsp
    have hA : MemberInv a.s :=
      enterMember_keeps_members q t m.place false default reason default false default h.members ht hsp
        (by intro he; cases he)
    have hA' : CoreMemberInv a.s := h.of_members hA (enterMember_move_known _ _ _ _ _ _ _)
      (congrArg (List.map (·.id)) hT)
    refine rerunEach_keeps_members ti rs a (by rwa [hT]) hA' ?_
    intro z hz
    rw [hT]
    exact hp z (List.mem_cons_of_mem _ hz)

private theorem rerunsOf_mem {ms stale : List MemberReport} {reason again : String} {m : MemberReport × String}
    (h : m ∈ rerunsOf ms stale reason again) : m.1 ∈ ms := by
  unfold rerunsOf at h
  obtain ⟨t, ht, hm⟩ := List.mem_filterMap.mp h
  split at hm
  · cases hm
    exact ht
  · split at hm
    · cases hm
      exact ht
    · cases hm

private theorem rerunMembers_keeps_members (q : Stepping) (i : Nat) (ms stale : List MemberReport)
    (head : String) (hi : i < q.s.tasks.length) (h : CoreMemberInv q.s)
    (hp : ∀ m ∈ ms, isStepPlace (q.s.tasks.getD i default) m.place = true) :
    CoreMemberInv (rerunMembers q i ms stale head).s := by
  have step (rs : List (MemberReport × String)) (clears : Bool)
      (hSubset : ∀ m ∈ rs, m.1 ∈ ms) :
      CoreMemberInv (rerunEach (endRerunRuns
        { q with s.tasks := putTask q.s.tasks i (rerunTask (q.s.tasks.getD i default) rs clears) }
        (q.s.tasks.getD i default).id rs) i rs).s := by
    let t := rerunTask (q.s.tasks.getD i default) rs clears
    let a := { q with s.tasks := putTask q.s.tasks i t }
    have ha := h.setTask_reads i t rfl rfl rfl rfl rfl rfl
    obtain ⟨hb, hEq⟩ := endRerunRuns_keeps_members a t.id rs ha
    have hLen : i < a.s.tasks.length := by simpa [a, putTask] using hi
    have hAt : a.s.tasks.getD i default = t := C5Frames.getD_set_self hi
    let b := endRerunRuns a t.id rs
    have hi' : i < b.s.tasks.length := by change i < (endRerunRuns a t.id rs).s.tasks.length; rwa [hEq]
    refine rerunEach_keeps_members i rs b hi' hb ?_
    intro m hm
    change isStepPlace ((endRerunRuns a t.id rs).s.tasks.getD i default) m.1.place = true
    rw [hEq, hAt, isStepPlace_congr (u := t) (t := q.s.tasks.getD i default) rfl]
    exact hp m.1 (hSubset m hm)
  unfold rerunMembers
  exact step _ _ (fun _ hm => rerunsOf_mem hm)

private theorem holdAttestedAt_keeps_members (q : Stepping) (i : Nat) (place : Int64) (hi : i < q.s.tasks.length)
    (h : CoreMemberInv q.s) :
    CoreMemberInv (holdAttestedAt q i place).2.2.2.s ∧ (holdAttestedAt q i place).2.2.2.s.tasks.length = q.s.tasks.length := by
  unfold holdAttestedAt
  dsimp only [Id.run, pure, bind]
  split
  · exact ⟨h, rfl⟩
  · split
    · exact ⟨h, rfl⟩
    · refine forIn_invariant _ _ _ (fun b : Stepping =>
        CoreMemberInv b.s ∧ b.s.tasks.length = q.s.tasks.length)
        ⟨h.waitAttestation hi, (SettleFrame.frame_waitAttestation q i).1.length⟩ ?_
      intro id b hb
      obtain ⟨hf, ht⟩ := tellInputHead_fields b id _ _ _
      exact ⟨hb.1.of_members (hb.1.members.frame ht hf.generation hf.architect hf.running hf.waits hf.owed)
        hf.known (congrArg (List.map (·.id)) ht), (congrArg List.length ht).trans hb.2⟩

private theorem holdMembersAttested_keeps_members (i : Nat) :
    ∀ ms (a : Stepping × Bool × List GroupFailure), i < a.1.s.tasks.length → CoreMemberInv a.1.s →
      CoreMemberInv (holdMembersAttested i ms a).1.s
  | [], _, _, h => h
  | m :: ms, (q, held, fs), hi, h => by
    simp only [holdMembersAttested]
    split
    · obtain ⟨ha, hl⟩ := holdAttestedAt_keeps_members q i m.place hi h
      exact holdMembersAttested_keeps_members i ms _ (by rwa [hl]) ha
    · exact holdMembersAttested_keeps_members i ms _ hi h

private theorem returnFailedInput_keeps_members (q : Stepping) (task : String) (f : GroupFailure) (c : Handoff)
    (h : CoreMemberInv q.s) : CoreMemberInv (returnFailedInput q task f c).s := by
  unfold returnFailedInput
  dsimp only
  split
  · exact h
  · rename_i hskip
    have hi : (taskIndex q.s.tasks f.input).1 < q.s.tasks.length := by
      refine Nat.lt_of_not_le fun he => ?_
      have hget : q.s.tasks.getD (taskIndex q.s.tasks f.input).1 default = (default : Task) := by
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none he]
        rfl
      rw [hget] at hskip
      exact hskip (by decide)
    split
    · exact h.waitVerifying _
    · exact returnInput_keeps_members _ _ _ _ _ hi h

private theorem endMembersHeld_keeps_members (t : Task) :
    ∀ (ms : List MemberReport) (q : Stepping), CoreMemberInv q.s → CoreMemberInv (endMembersHeld t ms q).s
  | [], _, h => h
  | _ :: ms, q, h => endMembersHeld_keeps_members t ms _ (h.emit _)

private theorem reset_taken_members_keeps (q : Stepping) (i : Nat) (h : CoreMemberInv q.s) :
    let t := q.s.tasks.getD i default
    let b := mootAgentWaits q (fun w => w.task == t.id && w.generation == q.s.generation &&
      tookReport t w.place && q.s.owed.any (fun o => o.task == w.task && o.place == w.place)) Core.EntrySuperseded
    let c := { b.s with tasks := putTask b.s.tasks i { t with groupTaken := [], groupReturnTo := 0 } }
    CoreMemberInv c ∧ (MemberWaitsUnowedOnClear q.s → MemberWaitsUnowedOnClear c) := by
  let t := q.s.tasks.getD i default
  let u := { t with groupTaken := [], groupReturnTo := 0 }
  let mustRetire := fun w : AgentWaiter => w.task == t.id && w.generation == q.s.generation &&
    tookReport t w.place && q.s.owed.any (fun o => o.task == w.task && o.place == w.place)
  let b := mootAgentWaits q mustRetire Core.EntrySuperseded
  let c := { b.s with tasks := putTask b.s.tasks i u }
  have hB := h.mootAgentWaits mustRetire Core.EntrySuperseded
  have ht : b.s.tasks = q.s.tasks := by unfold b; rw [Rows.EnterExact.mootAgentWaits_spec]
  have hq : b.s.agentWaiters = q.s.agentWaiters.filter (fun w => !mustRetire w) := by
    unfold b; rw [Rows.EnterExact.mootAgentWaits_spec]
  have ho : b.s.owed = q.s.owed := by unfold b; rw [Rows.EnterExact.mootAgentWaits_spec]
  have hn : b.s.runningAgents = q.s.runningAgents := by unfold b; rw [Rows.EnterExact.mootAgentWaits_spec]
  have hg : b.s.generation = q.s.generation := by unfold b; rw [Rows.EnterExact.mootAgentWaits_spec]
  have ha : b.s.ownArchitect = q.s.ownArchitect := by unfold b; rw [Rows.EnterExact.mootAgentWaits_spec]
  change CoreMemberInv c ∧ (MemberWaitsUnowedOnClear q.s → MemberWaitsUnowedOnClear c)
  by_cases hi : i < q.s.tasks.length
  · have hIdx : taskIndex q.s.tasks t.id = (i, true) := C5Frames.taskIndex_nodup h.ids hi
    have hf : (taskIndex q.s.tasks t.id).2 = true := congrArg Prod.snd hIdx
    have hFound : taskWithId q.s t.id = some t := by rw [taskWithId_eq, hIdx]; rfl
    have hc : c.tasks = q.s.tasks.set (taskIndex q.s.tasks t.id).1 u := by
      change b.s.tasks.set i u = _
      rw [ht, hIdx]
    have hHere : taskWithId c t.id = some u := by
      simpa only [taskWithId, hc] using (lookup_set_member (s := q.s) (u := u) hf rfl)
    have hOther (id : String) (hKey : id ≠ t.id) : taskWithId c id = taskWithId q.s id := by
      simpa only [taskWithId, hc] using (lookup_set_other (s := q.s) (u := u) hf rfl hKey)
    have hWait (w : AgentWaiter) (hw : w ∈ c.agentWaiters) : w ∈ q.s.agentWaiters := by
      change w ∈ b.s.agentWaiters at hw
      rw [hq] at hw
      exact (List.mem_filter.mp hw).1
    have hUntaken (w : AgentWaiter) (hw : w ∈ c.agentWaiters) (hk : w.task = t.id)
        (hwg : w.generation = c.generation) (o : Owed) (hoe : o ∈ c.owed)
        (hok : o.task = w.task) (hop : o.place = w.place) : tookReport t w.place = false := by
      change w ∈ b.s.agentWaiters at hw
      change o ∈ b.s.owed at hoe
      change w.generation = b.s.generation at hwg
      rw [hq] at hw
      rw [ho] at hoe
      have hAny : q.s.owed.any (fun owed => owed.task == w.task && owed.place == w.place) = true :=
        List.any_eq_true.mpr ⟨o, hoe, by simp [hok, hop]⟩
      have hNot := (List.mem_filter.mp hw).2
      simpa [mustRetire, hk, hwg.trans hg, hAny] using hNot
    refine ⟨?_, ?_⟩
    · have hM : MemberInv c := by
        refine ⟨?_, ?_, hB.members.unique, ?_, hB.members.order⟩
        · intro o hoe v hlook hStand
          change o ∈ b.s.runningAgents at hoe
          rw [hn] at hoe
          by_cases hk : o.task = t.id
          · rw [hk, hHere, Option.toList_some, List.mem_singleton] at hlook
            subst v
            exact h.members.agents o hoe t (by simp [hk, hFound]) hStand
          · exact h.members.agents o hoe v (by rwa [hOther _ hk] at hlook) hStand
        · intro w hw hv v hlook hStand o hoe hok hop
          have hoe' : o ∈ q.s.owed := by change o ∈ b.s.owed at hoe; rwa [ho] at hoe
          by_cases hk : w.task = t.id
          · have hlook' : taskWithId c w.task = some u := by rwa [hk]
            rw [hlook', Option.toList_some, List.mem_singleton] at hlook
            subst v
            obtain ⟨hgen, hWants, _⟩ := (standing_wait_valid hlook' hStand).mp hv
            have hOld : taskWithId q.s w.task = some t := by rwa [hk]
            have hV := (standing_wait_valid hOld (show memberStanding t w.place = true from hStand)).mpr
              ⟨hgen.trans hg, by simpa only [c, u, WantsWait, claimOf, ha] using hWants,
                hUntaken w hw hk hgen o hoe hok hop⟩
            exact h.members.unowed w (hWait w hw) hV t (by simp [hOld]) hStand o hoe' hok hop
          · have he := hOther w.task hk
            have hV := (invalidAgentWait_lookup_frame w he hg ha).symm.trans hv
            exact h.members.unowed w (hWait w hw) hV v (by rwa [he] at hlook) hStand o hoe' hok hop
        · intro v hv
          rw [hc] at hv
          rcases List.mem_or_eq_of_mem_set hv with hv | rfl
          · exact h.members.taskWait v hv
          · exact h.members.taskWait t (Rows.getD_mem hi)
      apply hB.of_members hM rfl
      apply C5Frames.map_id_set
      change (b.s.tasks.getD i default).id = u.id
      rw [ht]
    · intro hDormant w hw hRev o hoe hok hop
      have hoe' : o ∈ q.s.owed := by change o ∈ b.s.owed at hoe; rwa [ho] at hoe
      by_cases hk : w.task = t.id
      · have hlook : taskWithId c w.task = some u := by rwa [hk]
        have hOld : taskWithId q.s w.task = some t := by rwa [hk]
        obtain ⟨hgen, he, hNonempty, _, hStand, hWants⟩ := (revivableAfterTaskWaitClear_iff hlook).mp hRev
        exact hDormant w (hWait w hw) ((revivableAfterTaskWaitClear_iff hOld).mpr
          ⟨hgen.trans hg, he, hNonempty, hUntaken w hw hk hgen o hoe hok hop,
            hStand, by simpa only [c, u, WantsWait, claimOf, ha] using hWants⟩) o hoe' hok hop
      · have he := hOther w.task hk
        have hr : RevivableAfterTaskWaitClear q.s w := by
          cases hl : taskWithId q.s w.task with
          | none => simp [RevivableAfterTaskWaitClear, he, hl] at hRev
          | some v =>
            rw [revivableAfterTaskWaitClear_iff (he.trans hl)] at hRev
            rw [revivableAfterTaskWaitClear_iff hl]
            simpa only [c, hg, WantsWait, claimOf, ha] using hRev
        exact hDormant w (hWait w hw) hr o hoe' hok hop
  · have he : c = b.s := by
      unfold c putTask
      rw [List.set_eq_of_length_le (by rw [ht]; exact Nat.le_of_not_gt hi)]
    rw [he]
    refine ⟨hB, fun hD => ?_⟩
    exact dormant_unowed_frame (fun w => (revivable_frame ht hg ha w).mp)
      (by rw [hq]; exact List.filter_sublist) (fun o hm => by rwa [ho] at hm) hD

private theorem returnGroupAttested_keeps_members (q : Stepping) (i : Nat) (ms : List MemberReport)
    (hi : i < q.s.tasks.length) (h : CoreMemberInv q.s) : CoreMemberInv (returnGroupAttested q i ms).2.s := by
  unfold returnGroupAttested
  dsimp only
  split
  · exact h
  · split
    · exact h
    · let a := (holdMembersAttested i ms (q, false, [])).1
      have ha : CoreMemberInv a.s := holdMembersAttested_keeps_members i ms _ hi h
      have walk (fs : List GroupFailure) (u : Stepping) (task : String) (c : Handoff) (hu : CoreMemberInv u.s) :
          CoreMemberInv (fs.foldl (fun a f => returnFailedInput a task f c) u).s := by
        induction fs generalizing u with
        | nil => exact hu
        | cons f fs ih => exact ih _ (returnFailedInput_keeps_members _ _ _ _ hu)
      have hb := walk (holdMembersAttested i ms (q, false, [])).2.2
        { a with carry := groupReportsOf ms } (q.s.tasks.getD i default).id
        (carriedReport (carriedOf ms true)) ha
      exact endMembersHeld_keeps_members _ _ _ (reset_taken_members_keeps _ _ hb).1

private theorem tellGroupFailuresOnMain_keeps_members (q : Stepping) (t : Task) (ms : List MemberReport)
    (h : CoreMemberInv q.s) : CoreMemberInv (tellGroupFailuresOnMain q t ms).s := by
  unfold tellGroupFailuresOnMain
  induction ms generalizing q with
  | nil => exact h
  | cons m ms ih =>
    rw [List.foldl_cons]
    apply ih
    split
    · exact h
    · unfold tellGroupFailureOnMain
      dsimp only
      repeat' split
      all_goals exact h

private theorem returnGroup_keeps_members (q : Stepping) (i : Nat) (ms : List MemberReport)
    (hi : i < q.s.tasks.length) (h : CoreMemberInv q.s) : CoreMemberInv (returnGroup q i ms).s := by
  unfold returnGroup
  dsimp only
  split
  · exact tellGroupFailuresOnMain_keeps_members _ _ _ h
  · split
    · exact returnGroupAttested_keeps_members _ _ _ hi h
    · let t := q.s.tasks.getD i default
      let c := carriedOf ms true
      let target := groupReturnTarget t (returnPlace (memberView t t.«at») 0) ms
      let ended := endGroupRuns q t ms (failedOwn ms c) target
      obtain ⟨hE, hT⟩ := endGroupRunsLoop_keeps_members t (failedOwn ms c) target ms (q, default, default) h
      change ended.1.s.tasks = q.s.tasks at hT
      let T := { t with groupTaken := [], groupReturnTo := 0 }
      have hE' : CoreMemberInv ended.1.s := hE
      have hR := hE'.setTask_reads i T (by rw [hT]) (by rw [hT]) (by rw [hT])
        (by rw [hT]) (by rw [hT]) (by rw [hT])
      let b := { ended.1 with carry := groupReportsOf ms, s.tasks := putTask ended.1.s.tasks i T }
      have hb : CoreMemberInv b.s := hR
      have hi' : i < b.s.tasks.length := by change i < (ended.1.s.tasks.set i T).length; rwa [List.length_set, hT]
      exact returnWork_keeps_members b i target (carriedReport c) (rejectionOf ms) ended.2.1 ended.2.2 hi' hb

private theorem endGroupRunsLoop_group (t : Task) (c : MemberReport) (target : Int64) :
    ∀ ms (a : Stepping × Notice × StepRecord), (endGroupRunsLoop t c target ms a).1.group = a.1.group
  | [], _ => rfl
  | m :: ms, (q, n, w) => by
    simp only [endGroupRunsLoop]
    have hTell : (if ms.isEmpty then q else tellEnded q (endingOf q.s (memberView t m.place)
        m.step.phase m.row m.entry).1).group = q.group := by
      split
      · rfl
      · rw [tellEnded_spec]
    split
    · exact (endGroupRunsLoop_group t c target ms _).trans hTell
    · exact (endGroupRunsLoop_group t c target ms _).trans hTell

private theorem moveOn_after_group_write (q : Stepping) (i : Nat) (T : Task) (carry : List GroupReport)
    (c : Handoff) (n : Notice) (w : StepRecord) (hi : i < q.s.tasks.length)
    (hid : T.id = (q.s.tasks.getD i default).id) (hw : T.wait ≠ WaitAgent)
    (hG : q.group = none) (h : CoreMemberInv q.s) :
    CoreMemberInv (moveOn { q with carry, s.tasks := q.s.tasks.set i T } i c n w).s := by
  let b : Stepping := { q with carry, s.tasks := q.s.tasks.set i T }
  have hIdx : taskIndex q.s.tasks T.id = (i, true) := by
    rw [hid]
    exact C5Frames.taskIndex_nodup h.ids hi
  have hf : (taskIndex q.s.tasks T.id).2 = true := congrArg Prod.snd hIdx
  have hEx := MemberExcept.setTask (q := q) (t := T) (h.members.except T.id) hf rfl (fun hn => (hw hn).elim)
  have hId : b.s.tasks.map (·.id) = q.s.tasks.map (·.id) := C5Frames.map_id_set hid.symm
  have hbD : C5Frames.DistinctTasks b.s := by unfold C5Frames.DistinctTasks; rw [hId]; exact h.ids
  have hB : MemberExcept b.s (b.s.tasks.getD i default).id := by
    rw [show b.s.tasks.getD i default = T from C5Frames.getD_set_self hi]
    have hWrite : b.s.tasks = q.s.tasks.set (taskIndex q.s.tasks T.id).1 T := by
      change q.s.tasks.set i T = _
      rw [hIdx]
    exact hEx.same hWrite rfl rfl rfl rfl (fun _ ho => ho)
  have hib : i < b.s.tasks.length := by
    change i < (q.s.tasks.set i T).length
    rwa [List.length_set]
  have hMove : MemberInv (moveOn b i c n w).s :=
    moveOn_keeps_members_except b i c n w hib hbD h.known hB (fun he => (he hG).elim)
  exact h.of_members hMove (moveOn_known b i c n w)
    ((SettleFrame.moveOn_frame b i c n w hib hbD).1.1.2.2.1.trans hId)

private theorem passGroup_keeps_members (q : Stepping) (i : Nat) (ms : List MemberReport)
    (hi : i < q.s.tasks.length) (hG : q.group = none) (hw : (q.s.tasks.getD i default).wait ≠ WaitAgent)
    (h : CoreMemberInv q.s) : CoreMemberInv (passGroup q i ms).s := by
  let t := q.s.tasks.getD i default
  let c := carriedOf ms false
  let ended := endGroupRuns q t ms c 0
  let T := { t with groupTaken := [], groupReturnTo := 0, «at» := (ms.getLastD default).place }
  obtain ⟨hE, hT⟩ := endGroupRunsLoop_keeps_members t c 0 ms (q, default, default) h
  change ended.1.s.tasks = q.s.tasks at hT
  have hl : i < ended.1.s.tasks.length := by rwa [hT]
  have hid : T.id = (ended.1.s.tasks.getD i default).id := by rw [hT]
  have hg : ended.1.group = none := (endGroupRunsLoop_group t c 0 ms (q, default, default)).trans hG
  let b : Stepping := { ended.1 with carry := groupReportsOf ms, s.tasks := putTask ended.1.s.tasks i T }
  have he : (passGroup q i ms).s = (moveOn b i (carriedReport c) ended.2.1 ended.2.2).s := rfl
  rw [he]
  exact moveOn_after_group_write ended.1 i T (groupReportsOf ms) (carriedReport c) ended.2.1 ended.2.2
    hl hid hw hg hE

theorem settleGroup_keeps_members (q : Stepping) (i : Nat) (inputWaiters : List AgentWaiter)
    (hi : i < q.s.tasks.length) (hG : q.group = none)
    (h : CoreMemberInv q.s) : CoreMemberInv (settleGroup q i inputWaiters).s := by
  let t := q.s.tasks.getD i default
  unfold settleGroup
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact h
  · rename_i hc
    change ¬ (t.state != TaskRunning || t.wait != "" || !grouped t) = true at hc
    have hw : t.wait = "" := by
      by_cases he : t.wait = ""
      · exact he
      · exact (hc (by simp [he])).elim
    have hgroup : grouped t = true := by
      cases he : grouped t
      · exact (hc (by simp [he])).elim
      · rfl
    have hwait : t.wait ≠ WaitAgent := by rw [hw]; decide
    have hsp := isStepPlace_of_grouped hgroup
    split
    · exact startWaitingMembers_keeps_members _ _ _ hi h
    · let ms := (groupOf t).map (readMember q t)
      have hMs : ∀ m ∈ ms, isStepPlace t m.place = true := by
        intro m hm
        obtain ⟨p, hp, rfl⟩ := List.mem_map.mp hm
        rw [readMember_place]
        exact mem_groupOf_isStepPlace hsp hp
      split
      · exact h
      split
      · exact rerunMembers_keeps_members _ _ _ _ _ hi h hMs
      split
      · exact enterGroupAgain_keeps_members _ _ _ hi h hwait
      split
      · exact returnGroup_keeps_members _ _ _ hi h
      split
      · exact h
      · exact passGroup_keeps_members _ _ _ hi hG hwait h

private theorem rejoinAttester_keeps_members (q : Stepping) (i : Nat) (h : CoreMemberInv q.s) :
    CoreMemberInv (rejoinAttester q i).s := by
  let t := q.s.tasks.getD i default
  by_cases hi : i < q.s.tasks.length
  · unfold rejoinAttester
    dsimp only [Id.run, pure, bind]
    split
    · exact h
    · split <;> try exact h.waitVerifying i
      let a := mootOwed q (fun o => o.task == t.id) Core.EntrySuperseded
      have ha := h.mootOwed (fun o => o.task == t.id) Core.EntrySuperseded
      have hTasks : a.s.tasks = q.s.tasks := by unfold a; rw [Workflow.mootOwed_eq]
      have hIdx : taskIndex a.s.tasks t.id = (i, true) := by
        rw [hTasks]
        exact C5Frames.taskIndex_nodup h.ids hi
      let p := firstAttesting t
      let T := { t with
        «at» := p, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1, joinAttempt := t.joinAttempt + 1 }
      let written := { a with s.tasks := a.s.tasks.set i T }
      let b := { written with s.runningAgents := (forgetRunningAgent a T.id).s.runningAgents }
      have hf : (taskIndex a.s.tasks t.id).2 = true := congrArg Prod.snd hIdx
      have ht : written.s.tasks = a.s.tasks.set (taskIndex a.s.tasks t.id).1 T := by
        change a.s.tasks.set i T = _
        rw [hIdx]
      have hM : MemberInv written.s :=
        replace_nonstanding_keeps (t := T) (ha.members.except t.id) hf rfl ht rfl rfl rfl rfl
          (fun _ ho => ho) (fun he => ((by decide : WaitJoin ≠ WaitAgent) he).elim)
          (fun p => by simp [memberStanding, T, WaitJoin])
      have hB : MemberInv b.s := hM.frame rfl rfl rfl (forgetRunningAgent_sublist a T.id)
        (List.Sublist.refl _) (fun _ ho => ho)
      have hid : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by
        apply C5Frames.map_id_set
        change (a.s.tasks.getD i default).id = t.id
        rw [hTasks]
      let z := clearRejoinedRound b T p (stepAt t p).1
      have hZ : CoreMemberInv z.s := by
        unfold z
        rw [clearRejoinedRound_eq]
        exact ha.of_members hB rfl hid
      exact CoreMemberInv.emit (q := z) hZ _
  · have he : q.s.tasks.getD i default = (default : Task) := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]
      rfl
    have he' : (stepAt (default : Task) (firstAttesting default)).2 = false := by decide +kernel
    simpa only [rejoinAttester, he, he', Bool.not_false, Bool.or_true, ↓reduceIte, Id.run_bind, Id.run_pure,
      id_bind, id_pure, id_run] using h

private theorem settlePass_keeps_members (q : Stepping) (h : CoreMemberInv q.s) :
    CoreMemberInv (settlePass q).s := by
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · let a := finishAttested q
    have hA := h.of_members (finishAttested_keeps_members q h.members) (finishRounds_fields _ _).known
      (finishAttested_tasks q).2.1
    refine (C5Reach.forIn_keep (fun b : Stepping => CoreMemberInv b.s ∧ b.s.tasks.map (·.id) = a.s.tasks.map (·.id))
      (⟨hA, rfl⟩ : CoreMemberInv a.s ∧ a.s.tasks.map (·.id) = a.s.tasks.map (·.id)) ?_).1
    intro t ht b hb
    let i := (taskIndex b.s.tasks t.id).1
    have hHas : t.id ∈ b.s.tasks.map (·.id) := by rw [hb.2]; exact List.mem_map_of_mem ht
    have hi := (Workflow.taskIndex_found hHas).2.1
    have hR : CoreMemberInv (rejoinAttester b i).s ∧
        (rejoinAttester b i).s.tasks.map (·.id) = a.s.tasks.map (·.id) :=
      ⟨rejoinAttester_keeps_members b i hb.1, (SettleFrame.rejoin_frame b i).1.1.2.2.1.trans hb.2⟩
    have hM (c : Handoff) (n : Notice) (w : StepRecord) :
        CoreMemberInv (moveOn b i c n w).s ∧ (moveOn b i c n w).s.tasks.map (·.id) = a.s.tasks.map (·.id) :=
      ⟨hb.1.moveOn hi c n w, (SettleFrame.moveOn_frame b i c n w hi hb.1.ids).1.1.2.2.1.trans hb.2⟩
    try dsimp only
    split
    · exact hR
    · split
      · exact hb
      · split
        · exact hb
        · split
          · exact hR
          · split
            · exact hb
            · let stp := (stepAt t t.«at»).1
              let row := rowAt b.s.rows t.id t.«at» stp.role
              let hand := handoffOf stp.phase
              let entry := (entryRun b.s.runs t.id t.«at» stp.role).1
              let ended := endingOf b.s t stp.phase row entry
              let carried : Handoff := {
                word := if hand.2 != row.role then "" else hand.1
                version := row.version, role := row.role, session := row.session, head := row.commit
                verdict := row.verdict, summary := row.summary, body := row.report }
              exact hM carried ended.1 ended.2

private theorem settleAttestations_keeps_members (q : Stepping) (h : CoreMemberInv q.s) :
    CoreMemberInv (settleAttestations q).s :=
  SettleRepeat.settle_inv (fun b : Stepping => CoreMemberInv b.s) settlePass_keeps_members q h

private theorem endOverRuns_keeps_core (q : Stepping) (starting : Option StartPlace) (h : CoreMemberInv q.s) :
    CoreMemberInv (endOverRuns q starting).s := by
  obtain ⟨_, _, _, ho, _⟩ := endOverRuns_pass q starting
  have hFrame := SettleRules.runsEnded_endOverRuns q starting
  unfold SettleRules.RunsEnded at hFrame
  rw [hFrame] at ho ⊢
  exact h.of_members (h.members.frame rfl rfl rfl (List.Sublist.refl _) (List.Sublist.refl _) ho) rfl rfl

private theorem MemberClearInv.endOverRuns {q : Stepping} (h : MemberClearInv q.s)
    (starting : Option StartPlace) : MemberClearInv (Workflow.endOverRuns q starting).s := by
  obtain ⟨_, _, _, ho, _⟩ := endOverRuns_pass q starting
  have hFrame := SettleRules.runsEnded_endOverRuns q starting
  unfold SettleRules.RunsEnded at hFrame
  rw [hFrame] at ho ⊢
  exact h.frame rfl rfl rfl (List.Sublist.refl _) ho (fun _ hp => hp) rfl

private theorem settleStart_keeps_clear (s : State) (e : Event) (he : e.kind = EventSettleStart)
    (h : MemberClearInv s) : MemberClearInv (step s e).1 := by
  rw [step_settleStart_kind he]
  exact MemberClearInv.endOverRuns (q := { s, effects := [], «at» := e.«at» }) h (some e.starting)

private theorem releaseHeldRetro_keeps_members (q : Stepping) (h : CoreMemberInv q.s) :
    CoreMemberInv (releaseHeldRetro q).s := by
  unfold releaseHeldRetro
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · refine forIn_range_inv (fun b : Stepping => CoreMemberInv b.s) h ?_
    intro i b hb
    try dsimp only
    split
    · exact hb
    · rename_i hStp
      split
      · exact hb
      · let t := b.s.tasks.getD i default
        have hi : i < b.s.tasks.length := by
          refine Nat.lt_of_not_le fun he => ?_
          have ht : t = default := by
            unfold t
            rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none he]
            rfl
          have hBad : (!(stepAt t t.«at»).2 || t.state != TaskHeldForChildren) = true := by
            rw [ht]
            decide +kernel
          exact hStp hBad
        have hIdx := C5Frames.taskIndex_nodup hb.ids hi
        have hf : (taskIndex b.s.tasks t.id).2 = true := by rw [hIdx]
        split
        · let hold := (retroHoldOf b.s t).1
          have hM := holdRetro_keeps_members_except b t hold default (hb.members.except t.id) hf
          rw [hIdx] at hM
          have hk : (holdRetro b i t hold default).s.runningAgentsKnown = b.s.runningAgentsKnown := by
            rw [holdRetro_eq]
            split <;> simp only [tellEnded_spec] <;> rfl
          exact hb.of_members hM hk (SettleFrame.frame_holdRetro b i t hold default rfl).1.2.2.1
        · let T := { t with state := TaskRunning, wait := "" }
          let a : Stepping := { b with s.movedAt := b.«at» }
          let moved : Stepping := { a with s.tasks := putTask a.s.tasks i T }
          have ha : CoreMemberInv a.s := hb.of_members hb.members rfl rfl
          have hw : T.wait = WaitAgent → grouped T = false :=
            fun he => ((by decide : ("" : String) ≠ WaitAgent) he).elim
          exact CoreMemberInv.enter_written (q := a) (t := T) ha hIdx hw false (lastReport moved.s T) "" default

private theorem joinCarried_keeps_members (q : Stepping) (h : CoreMemberInv q.s) :
    CoreMemberInv (joinCarried q).s := by
  unfold joinCarried
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · refine forIn_range_inv (fun b : Stepping => CoreMemberInv b.s) h ?_
    intro i b hb
    try dsimp only
    split
    · exact hb
    · let t := b.s.tasks.getD i default
      let T := { t with joinUnqueued := false }
      let a := { b with s.tasks := b.s.tasks.set i T }
      let stp := (stepAt t t.«at»).1
      let request : Join := { (default : Join) with
        task := T.id, attempt := T.joinAttempt, role := stp.role
        place := T.«at», phase := stp.phase, carried := true }
      let f : Effect := { (default : Effect) with kind := EffectJoin, join := request }
      change CoreMemberInv (emit a f).2.s
      have hA : CoreMemberInv a.s := hb.setTask_reads i T rfl rfl rfl rfl rfl rfl
        (fun _ h => h)
      exact CoreMemberInv.emit (q := a) hA f

private theorem returnLacking_keeps_members (q : Stepping) (h : CoreMemberInv q.s) :
    CoreMemberInv (returnLacking q).s := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine C5Reach.forIn_keep (fun b : Stepping => CoreMemberInv b.s) h ?_
    intro t _ b hb
    change CoreMemberInv (lackingStep q.s t b).s
    unfold lackingStep
    split
    · rename_i hret
      have hi : (taskIndex b.s.tasks t.id).1 < b.s.tasks.length := by
        refine Nat.lt_of_not_le fun he => ?_
        have ht : b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default = (default : Task) := by
          rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none he]
          rfl
        have hz : lastImplementation (lackingTask b t) = 0 := by
          change lastImplementation (b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default) = 0
          rw [ht]
          decide +kernel
        exact (bne_iff_ne.mp ((Bool.and_eq_true _ _).mp hret).2) hz
      split
      · exact hb.waitVerifying _
      · rw [← returnInput_moved]
        exact returnInput_keeps_members _ _ _ _ _ hi hb
    · split
      · exact rejoinAttester_keeps_members _ _ hb
      · exact hb

theorem settle_keeps_members (s : State) (at_ : Core.Time) (h : CoreMemberInv s) :
    MemberInv (settle s at_).1 := by
  unfold settle
  exact (returnLacking_keeps_members _ (joinCarried_keeps_members _ (releaseHeldRetro_keeps_members _
    (endOverRuns_keeps_core _ none (settleAttestations_keeps_members _ h.releaseVerifying))))).members

private theorem StableMembers.fixed {a b : State} (h : Fixed a b) : StableMembers a b :=
  ⟨h.generation, h.2.2.1, h.2.1,
    by rw [h.2.2.2.1]; exact List.Sublist.refl _,
    by rw [h.2.2.2.2.2.1]; exact List.Sublist.refl _, fun _ ho => h.2.2.2.2.1 ▸ ho⟩

private theorem CoreMemberInv.fixed {a b : State} (h : CoreMemberInv a) (hf : Fixed a b) : CoreMemberInv b :=
  let f := StableMembers.fixed hf
  h.of_members (h.members.frame hf.1 f.generation f.architect f.running f.waits f.owed)
    f.known (congrArg (List.map (·.id)) hf.1)

private theorem MemberInv.join_read {a b : State} (h : MemberInv a) (hF : StableMembers a b)
    (hJ : C5Reach.JoinFrame a.tasks b.tasks) : MemberInv b := by
  have hh := hJ.ids
  have hR : MemberReads a b := by
    refine ⟨hF.generation, ?_⟩
    intro id p u hu hp
    obtain ⟨hf, hU⟩ := lookup_found_fields hu
    rw [taskIndex_map hh] at hf hU
    let i := (taskIndex a.tasks id).1
    let t := a.tasks.getD i default
    have hstrip := hJ.getD i
    rw [hU] at hstrip
    have hl : u.line = t.line := by
      simpa only [C5Reach.strip, t] using congrArg Task.line hstrip
    have ha : u.«at» = t.«at» := by
      simpa only [C5Reach.strip, t] using congrArg Task.«at» hstrip
    have hs : u.state = t.state := by
      simpa only [C5Reach.strip, t] using congrArg Task.state hstrip
    have hw : u.wait = t.wait := by
      simpa only [C5Reach.strip, t] using congrArg Task.wait hstrip
    have hr : u.ownersRetro = t.ownersRetro := by
      simpa only [C5Reach.strip, t] using congrArg Task.ownersRetro hstrip
    have hTaken : u.groupTaken = t.groupTaken := by
      simpa only [C5Reach.strip, t] using congrArg Task.groupTaken hstrip
    refine ⟨t, by rw [taskWithId_eq, hf]; rfl, ?_, stepAt_congr hl p, ?_, ?_⟩
    · rwa [Task.memberStanding_congr hl ha hs hw] at hp
    · unfold claimOf
      rw [stepAt_congr hl, hr, hF.architect]
    · simpa only [tookReport, hTaken] using (fun h : tookReport t p = false => h)
  obtain ⟨hA, hW, hU⟩ := hR.keeps h.agents h.unowed h.unique hF.running.subset hF.waits hF.owed
  refine ⟨hA, hW, hU, ?_, h.order.sublist hF.running⟩
  intro t ht hw
  obtain ⟨i, hi, rfl⟩ := List.mem_iff_getElem.mp ht
  have ha : i < a.tasks.length := by rwa [← hJ.length]
  have he : b.tasks.getD i default = b.tasks[i] := by simp [List.getD_eq_getElem?_getD, hi]
  have hstrip := hJ.getD i
  rw [he] at hstrip
  let u := a.tasks.getD i default
  have hLine : b.tasks[i].line = u.line := by
    simpa only [C5Reach.strip, u] using congrArg Task.line hstrip
  have hPlace : b.tasks[i].«at» = u.«at» := by
    simpa only [C5Reach.strip, u] using congrArg Task.«at» hstrip
  have hWait : b.tasks[i].wait = u.wait := by
    simpa only [C5Reach.strip, u] using congrArg Task.wait hstrip
  rw [grouped_congr hLine hPlace]
  exact h.taskWait u (Rows.getD_mem ha) (hWait.symm ▸ hw)

private theorem keepAttestations_fields (q : Stepping) (i : Nat) (r : Report) (as : List Attestation) :
    StableMembers q.s (keepAttestations q i r as).s := by
  unfold keepAttestations
  simp only [Id.run_bind]
  have hv : StableMembers q.s (Id.run (forIn as q fun a x =>
      ForInStep.yield { x with s.evidence := putAttestation x.s.evidence a })).s :=
    C5Reach.forIn_keep (fun b : Stepping => StableMembers q.s b.s) (StableMembers.refl _) (fun _ _ _ hb => hb)
  split
  · exact hv
  · exact hv.tasks _

private theorem preG_members_fields {s : State} {at_ : Core.Time} {r : Report} {g : Option GroupTake} {q : Stepping}
    (hp : C5Reach.PreG s at_ r g q) : StableMembers s q.s := by
  induction hp with
  | base row he =>
    subst he
    unfold takenWith
    rw [closeOwed_eq]
    exact ⟨rfl, rfl, rfl, List.Sublist.refl _, List.Sublist.refl _, fun _ ho => (List.mem_filter.mp ho).1⟩
  | keep i as _ ih => exact ih.trans (keepAttestations_fields _ i r as)
  | merger _ _ ih => exact ih
  | plain _ _ _ ih => exact ih
  | rows _ _ ih => exact ih
  | lateReview i entry c row _ ih => exact ih.trans (StableMembers.fixed (StartAgentReport.fixed_tellLateReview _ i entry c row))
  | pullRequest _ _ _ _ ih => exact ih
  | ite _ _ ih1 ih2 => split <;> assumption

private theorem round_members_fields (q : Stepping) (i : Nat) (row : Row) (before : Round) (at_ : Core.Time)
    (c : Handoff) (n : Notice) (w : StepRecord) (h : CoreMemberInv q.s) (hi : i < q.s.tasks.length) :
    CoreMemberInv (settleRound q i row before at_ c n w).s := by
  have hR := (rejectedAttestation_shape q (q.s.tasks.getD i default) row).1
  have hA := (approveAttestation_shape q (q.s.tasks.getD i default) row).1
  have hrej := h.fixed (fixed_evidence hR)
  have happ := h.fixed (fixed_evidence hA)
  have hR' : i < (rejectedAttestation q (q.s.tasks.getD i default) row).2.s.tasks.length := by rw [hR.2]; exact hi
  have hA' : i < (approveAttestation q (q.s.tasks.getD i default) row).2.s.tasks.length := by rw [hA.2]; exact hi
  have hO (v : Stepping) (w : StepRecord) (hf : Fixed q.s v.s) : CoreMemberInv (openRound v i w).s := by
    obtain ⟨_, hv⟩ := openRound_state v i w
    rw [hv]
    exact h.fixed hf
  unfold settleRound
  dsimp only [Id.run, pure, bind]
  split
  · split
    · exact hO _ _ ((fixed_evidence hR).trans (fixed_tellRejection _ _ _ _))
    · exact returnWork_keeps_members _ _ _ _ _ _ _ hR' hrej
  · split
    · split
      · exact hO _ _ (fixed_evidence hA)
      · exact happ.moveOn hA' _ _ _
    · split
      · split
        · exact hO _ _ (fixed_tellStuckMergeState _ _ _ _)
        · exact hO _ _ (Workflow.fixed_stuckRound _ _ _ _ _)
      · exact hO _ _ (Fixed.refl _)

private theorem round_under_group_fields (q : Stepping) (i : Nat) (row : Row) (before : Round) (at_ : Core.Time)
    (c : Handoff) (n : Notice) (w : StepRecord) (g : GroupTake) (hg : q.group = some g) :
    StableMembers q.s (settleRound q i row before at_ c n w).s :=
  StableMembers.fixed (StartAgentReport.fixed_settleRound_member q i row before at_ c n w hg)

private theorem reachG_members_fields {s : State} {at_ : Core.Time} {r : Report} {g : GroupTake} {q : Stepping}
    (h : C5Reach.ReachG s at_ r (some g) q) : StableMembers s q.s := by
  induction h with
  | pre h => exact preG_members_fields h
  | moveOn c n w hp =>
    have h := preG_members_fields hp
    rw [moveOn_group _ _ _ _ _ hp.group]
    exact h
  | returnWork c reason n w hp =>
    have h := preG_members_fields hp
    rw [returnWork_group _ _ _ _ _ _ _ hp.group]
    exact h
  | settleRound row before t c n w hp =>
    exact (preG_members_fields hp).trans (round_under_group_fields _ _ row before t c n w g hp.group)
  | plain _ _ _ ih => exact ih
  | ite _ _ ih1 ih2 => split <;> assumption

private theorem reachAt_keeps_members {s : State} {at_ : Core.Time} {r : Report} {q : Stepping}
    (h : C5Reach.ReachAt s at_ r q) (hI : CoreMemberInv s) (hi : (Case.index s r) < s.tasks.length) :
    CoreMemberInv q.s := by
  have hp (b : Stepping) (hp : C5Reach.Pre s at_ r b) : CoreMemberInv b.s := by
    induction hp with
    | base row g he =>
      subst he
      unfold takenWith
      rw [closeOwed_eq]
      exact hI.of_members (hI.members.frame rfl rfl rfl (List.Sublist.refl _) (List.Sublist.refl _)
        (fun _ ho => (List.mem_filter.mp ho).1)) rfl rfl
    | @keep st i as _ ih =>
      have hf := keepAttestations_fields st i r as
      have hj := C5Reach.keepAttestations_join st i r as
      exact ih.of_members (ih.members.join_read hf hj) hf.known hj.ids
    | merger _ _ ih => exact ih
    | plain f _ _ ih => exact ih.emit f
    | rows _ _ ih => exact ih
    | lateReview i entry c row _ ih => exact ih.fixed (StartAgentReport.fixed_tellLateReview _ i entry c row)
    | pullRequest _ _ _ _ ih => exact ih
    | ite _ _ ih1 ih2 => split <;> assumption
  induction h with
  | pre h => exact hp _ h
  | moveOn c n w h _ => exact (hp _ h).moveOn (by rw [SettleFrame.length_of_ids h.kept.ids]; exact hi) c n w
  | returnWork c reason n w h _ =>
    exact returnWork_keeps_members _ _ _ c reason n w
      (by rw [SettleFrame.length_of_ids h.kept.ids]; exact hi) (hp _ h)
  | settleRound row before at' c n w h _ =>
    exact round_members_fields _ _ row before at' c n w
      (hp _ h) (by rw [SettleFrame.length_of_ids h.kept.ids]; exact hi)
  | plain f _ _ ih => exact ih.emit f
  | ite _ _ ih1 ih2 => split <;> assumption

private theorem CoreMemberInv.owe {q : Stepping} (h : CoreMemberInv q.s) (k : EffectKind) (o : Owe)
    (hf : OweAllowed q.s o.task o.place) : CoreMemberInv (Workflow.owe q k o).s := by
  have hw := owe_keeps (q := q) k o h.members.unowed hf
  rw [owe_eq] at hw ⊢
  exact h.of_members ⟨h.members.agents, hw, h.members.unique, h.members.taskWait, h.members.order⟩ rfl rfl

private theorem CoreMemberInv.refuse {q : Stepping} (h : CoreMemberInv q.s) (status : Int64)
    (code words : String) : CoreMemberInv (Workflow.refuse q status code words).1 :=
  h.of_members h.members rfl rfl

private theorem ordinaryReport_keeps_members (s : State) (at_ : Core.Time) (r : Report) (h : CoreMemberInv s) :
    CoreMemberInv (reportOn { s, effects := [], «at» := at_ } r).out.1 := by
  rcases report_cases s r with hc | hc | hc | hc | hc | hc | hc | hc | hc | ⟨hJ, hRL⟩ | hc
  · rw [reportOn_invalidReturnTo (g := none) hc]; exact h
  · rw [reportOn_noRun (g := none) hc]
    obtain ⟨code, w, he⟩ :=
      servesNoRun_shape (s := s) (t := at_) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [he]
    exact h
  · obtain ⟨w, hw⟩ := reportOn_stale (t := at_) (g := none) hc
    rw [hw]
    exact h
  · obtain ⟨code, w, hw⟩ := reportOn_noTask (t := at_) (g := none) hc
    rw [hw]
    exact h
  · obtain ⟨w, hw⟩ := reportOn_author (t := at_) (g := none) hc
    rw [hw]
    exact h
  · obtain ⟨w, hw⟩ := reportOn_superseded (t := at_) (g := none) hc
    rw [hw]
    exact h
  · obtain ⟨code, w, hw⟩ := reportOn_ahead (t := at_) (g := none) hc
    rw [hw]
    exact h
  · obtain ⟨w, hw⟩ := reportOn_behind (t := at_) (g := none) hc
    simp only [staleReoweAllowed, Option.isNone_none, Bool.true_or, Bool.and_true] at hw
    rw [hw]
    split
    · rename_i hfree
      split
      · exact h
      · let q : Stepping := { s, effects := [], «at» := at_ }
        let o := staleOwe s r
        have he : OweAllowed s o.task o.place := runsFreeAt_oweAllowed hfree
        have hO : CoreMemberInv (owe q EffectOweEntry o).s := CoreMemberInv.owe (q := q) h EffectOweEntry o he
        exact CoreMemberInv.refuse hO 409 "HANDOFF_STALE_ENTRY" w
    · exact h
  · obtain ⟨w, hw⟩ := reportOn_stalePlace (t := at_) (g := none) hc
    rw [hw]
    exact h
  · rcases reportOn_later (t := at_) (g := none) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact h
    · rw [hw]; exact h
  · obtain ⟨Q, hQ, hout⟩ := C5Reach.reportOn_takenAt (t := at_) hc
    rw [hout]
    have hi := (C5Frames.taskIndex_found (OfTask.bools hc.1.1.1).2.1).1
    exact settleAttestations_keeps_members Q (reachAt_keeps_members hQ h hi)

private theorem CoreMemberInv.forgetMember {q : Stepping} (h : CoreMemberInv q.s) (id : String) (p : Int64) :
    CoreMemberInv (Workflow.forgetMember q id p).s := by
  unfold Workflow.forgetMember
  split
  · exact h
  · exact h.of_members (h.members.frame rfl rfl rfl List.filter_sublist (List.Sublist.refl _) (fun _ ho => ho)) rfl rfl

private theorem memberTaskAfter_untaken (t : Task) (g : GroupTake) (first p : Int64) :
    tookReport (memberTaskAfter t g first) p = false → tookReport t p = false := by
  by_cases hr : g.reported = true
  · have hm : (memberTaskAfter t g first).groupTaken = put t.groupTaken g.place compare := by
      unfold memberTaskAfter
      simp only [hr, ↓reduceIte]
      repeat' split <;> rfl
    simp only [tookReport, hm]
    intro hnew
    apply Bool.eq_false_iff.mpr
    intro hold
    have hi : p ∈ t.groupTaken := List.contains_iff_mem.mp hold
    have hout : p ∈ put t.groupTaken g.place compare := by
      by_cases hp : p = g.place
      · subst p
        exact (Rows.EnterExact.mem_put _ _ _).1
      · exact Rows.EnterExact.mem_put_of_ne hi fun hcmp => hp (Std.LawfulEqOrd.eq_of_compare hcmp)
    have hb : (put t.groupTaken g.place compare).contains p = true := List.contains_iff_mem.mpr hout
    rw [hnew] at hb
    cases hb
  · simpa only [memberTaskAfter, hr, ↓reduceIte, tookReport] using (fun h : tookReport t p = false => h)

private theorem afterTake_keeps_member_reads {s : State} {at_ : Core.Time} {i : Nat} {m : Int64}
    {X : Stepping} (hj : C5Reach.JoinFrame (memberStart s at_ i m).s.tasks X.s.tasks)
    (hi : i < s.tasks.length) (hI : CoreMemberInv s) (hs : StableMembers s X.s) :
    let a := afterTake X i (s.tasks.getD i default).«at»
    CoreMemberInv a.s ∧ a.s.tasks.length = s.tasks.length := by
  let g := X.group.getD { place := 0 }
  let u := X.s.tasks.getD i default
  let p := (s.tasks.getD i default).«at»
  let B := { X.s with tasks := putTask X.s.tasks i (memberView u p) }
  let T := memberTaskAfter u g p
  have hJ : C5Reach.JoinFrame s.tasks B.tasks := StartAgentReport.restore_member_join (m := m) hj hi
  have hB : CoreMemberInv B :=
    hI.of_members (hI.members.join_read (hs.tasks _) hJ) hs.known hJ.ids
  have hx : i < X.s.tasks.length := by
    have hl := hj.length
    change X.s.tasks.length = (s.tasks.set i (memberView (s.tasks.getD i default) m)).length at hl
    rwa [hl, List.length_set]
  have hBase : B.tasks.getD i default = memberView u p := C5Frames.getD_set_self hx
  have hf := memberTaskAfter_fields u g p
  have hRetro : T.ownersRetro = u.ownersRetro := by
    unfold T memberTaskAfter
    dsimp only
    repeat' split
    all_goals rfl
  have hT : CoreMemberInv { B with tasks := B.tasks.set i T } := by
    refine hB.setTask_reads i T ?_ ?_ ?_ ?_ ?_ ?_ ?_ <;> rw [hBase]
    · exact hf.1
    · exact hf.2.1
    · exact hf.2.2.1
    · exact hf.2.2.2.1
    · exact hf.2.2.2.2.1
    · exact hRetro
    · exact memberTaskAfter_untaken u g p
  have he : (afterTake X i p).s = { B with tasks := B.tasks.set i T } := by
    change { X.s with tasks := X.s.tasks.set i T } =
      { X.s with tasks := (X.s.tasks.set i (memberView u p)).set i T }
    rw [List.set_set]
  change CoreMemberInv (afterTake X i p).s ∧ (afterTake X i p).s.tasks.length = s.tasks.length
  rw [he]
  exact ⟨hT, List.length_set.trans hJ.length⟩

private theorem takenGroupReport_keeps_members (s : State) (at_ : Core.Time) (r : Report) (i : Nat) (p : Int64)
    (hi : i < s.tasks.length) (hI : CoreMemberInv s) (hT : Taken (memberStart s at_ i p).s r) :
    CoreMemberInv
      (afterMemberReport (reportOn (memberStart s at_ i p) r) i (s.tasks.getD i default).«at» s.agentWaiters).s := by
  let V := memberStart s at_ i p
  let g : GroupTake := { place := p }
  obtain ⟨q, hq, hEq⟩ := C5Reach.reportOn_takenG (t := at_) g hT
  have hj := hq.tasks (show C5Reach.TakeOK r (some g) from ⟨g, rfl, Or.inl rfl⟩)
  have hs := reachG_members_fields hq
  let X := reportOn.settleOwed q
  let a := afterTake X i (s.tasks.getD i default).«at»
  have ⟨hA, hLen⟩ := afterTake_keeps_member_reads (at_ := at_) (m := p) (X := X) hj hi hI hs
  have hFinish (id : String) (p : Int64) : CoreMemberInv (settleGroup (forgetMember a id p) i s.agentWaiters).s := by
    refine settleGroup_keeps_members _ _ _ (by rw [forgetMember_tasks, hLen]; exact hi) ?_ (hA.forgetMember id p)
    unfold forgetMember
    split <;> rfl
  have heq : reportOn (memberStart s at_ i p) r = X := hEq
  rw [heq, afterMemberReport_eq]
  split
  · apply settleAttestations_keeps_members
    split
    · exact hFinish _ _
    · exact hA
  · split
    · exact hFinish _ _
    · exact hA

private theorem runsFreeAt_memberView_oweAllowed {s : State} {at_ : Core.Time} {i : Nat} {m : Int64}
    (hi : i < s.tasks.length) (hd : C5Frames.DistinctTasks s) (id : String) (p : Int64)
    (hf : runsFreeAt (memberStart s at_ i m).s id p = true) : OweAllowed s id p := by
  let t := s.tasks.getD i default
  let T := memberView t m
  let v := (memberStart s at_ i m).s
  change runsFreeAt v id p = true at hf
  have hh := C5Frames.taskIndex_nodup hd hi
  have hfound : (taskIndex s.tasks t.id).2 = true := by rw [hh]
  have hV : taskWithId v t.id = some T := by
    have h := lookup_set_member (u := T) hfound rfl
    rw [hh] at h
    exact h
  have ht : taskWithId s t.id = some t := by rw [taskWithId_eq, hh]; rfl
  have hs : ∀ x, x ≠ t.id → taskWithId v x = taskWithId s x := by
    intro x hx
    have he := lookup_set_other (u := T) hfound rfl hx
    rw [hh] at he
    exact he
  intro w hw hv u hu hm hkey hplace
  have hv' : invalidAgentWait v w = "" := by
    by_cases he : w.task = t.id
    · have hp : p = m := by
        have hindex := lookup_found_fields hV
        have hk := hf
        rw [hkey, he] at hk
        unfold runsFreeAt at hk
        simp only [hindex.1, hindex.2, Bool.and_eq_true, beq_iff_eq] at hk
        exact hk.1.2.symm
      rw [he, ht] at hu
      have hu' : u = t := by simpa using hu
      subst u
      have hWT : w.place = m := hplace.symm.trans hp
      have hm' : memberStanding T w.place = true := by
        obtain ⟨hstate, hwait, _, _⟩ := memberStanding_parts hm
        rw [hWT]
        have hHere : m ∈ groupOf T := by
          obtain ⟨tail, ht⟩ := groupOf_head T
          rw [ht]
          exact List.mem_cons_self
        have hStand : memberStanding t m = true := by rwa [← hWT]
        have hPart := memberStanding_parts hStand
        have hg : grouped T = true :=
          HandGroup.grouped_member (isStepPlace_of_grouped hPart.2.2.1) hPart.2.2.1 hPart.2.2.2
        have hState : T.state = t.state := rfl
        have hWait : T.wait = t.wait := rfl
        rcases hstate with hs | hs <;>
          simp [memberStanding, hState, hWait, hs, hwait, hg, List.contains_iff_mem, hHere]
      have hl : taskWithId s w.task = some t := he ▸ ht
      have hL : taskWithId v w.task = some T := he ▸ hV
      have ⟨hg, hW, hUntaken⟩ := (standing_wait_valid hl hm).mp hv
      have hStep : stepAt T w.place = stepAt t w.place := stepAt_congr rfl _
      have hClaim : claimOf v T w.place = claimOf s t w.place := by
        unfold claimOf
        rw [hStep, show T.ownersRetro = t.ownersRetro from rfl, show v.ownArchitect = s.ownArchitect from rfl]
      exact (standing_wait_valid hL hm').mpr ⟨hg, by simpa only [WantsWait, hStep, hClaim] using hW, hUntaken⟩
    · exact (invalidAgentWait_lookup_frame w (hs _ he) rfl rfl).trans hv
  have hAny : (v.agentWaiters.any fun w => w.task == id && w.place == p && invalidAgentWait v w == "") = true :=
    List.any_eq_true.mpr ⟨w, hw, by simp [hkey, hplace, hv']⟩
  simp [runsFreeAt, hAny] at hf

private theorem memberReport_refusal_frame {s : State} {at_ : Core.Time} {i : Nat} {p : Int64} {q : Stepping}
    {out : State × List Effect} (hg : q.group = some { place := p })
    (ht : out.1.tasks = (memberStart s at_ i p).s.tasks)
    (h : CoreMemberInv { out.1 with tasks := s.tasks }) :
    CoreMemberInv (afterMemberReport (reportOn.fin q out) i (s.tasks.getD i default).«at» s.agentWaiters).s := by
  have hG : (reportOn.fin q out).group = some { place := p } := hg
  let ts := putTask out.1.tasks i { out.1.tasks.getD i default with «at» := (s.tasks.getD i default).«at» }
  have hTasks : ts = s.tasks := by
    unfold ts
    rw [ht]
    exact putTask_restore s.tasks i p
  rw [afterMemberReport_quiet _ _ _ _ hG]
  change CoreMemberInv { out.1 with tasks := ts }
  rwa [hTasks]

private theorem refusedGroupReport_keeps_members (s : State) (at_ : Core.Time) (r : Report) (i : Nat) (p : Int64)
    (hi : i < s.tasks.length) (h : CoreMemberInv s) (hT : ¬ Taken (memberStart s at_ i p).s r) :
    CoreMemberInv
      (afterMemberReport (reportOn (memberStart s at_ i p) r) i (s.tasks.getD i default).«at» s.agentWaiters).s := by
  let V := memberStart s at_ i p
  let g : Option GroupTake := some { place := p }
  have hv : V = { s := V.s, effects := [], «at» := at_, group := g } := rfl
  have lift (x : State × List Effect) (ht : x.1.tasks = V.s.tasks)
      (hx : CoreMemberInv { x.1 with tasks := s.tasks }) :
      CoreMemberInv (afterMemberReport (reportOn.fin V x) i (s.tasks.getD i default).«at» s.agentWaiters).s :=
    memberReport_refusal_frame (s := s) (at_ := at_) (i := i) (p := p) (q := V) rfl ht hx
  have hquiet (k : Int64) (code words : String) :
      CoreMemberInv
        (afterMemberReport (reportOn.fin V (refuse V k code words)) i (s.tasks.getD i default).«at» s.agentWaiters).s :=
    lift (refuse V k code words) rfl (h.fixed ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩)
  have hspent (code words : String) :
      CoreMemberInv
        (afterMemberReport (reportOn.fin V (refuseSpent V r code words)) i (s.tasks.getD i default).«at» s.agentWaiters).s :=
    lift (refuseSpent V r code words) rfl (h.fixed ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩)
  change CoreMemberInv (afterMemberReport (reportOn V r) i (s.tasks.getD i default).«at» s.agentWaiters).s
  rcases report_cases V.s r with hc | hc | hc | hc | hc | hc | hc | hc | hc | ⟨hj, hrl⟩ | hc
  · rw [hv, reportOn_invalidReturnTo_fin (g := g) hc]
    exact hquiet _ _ _
  · rw [hv, reportOn_noRun_fin (g := g) hc]
    obtain ⟨code, w, he⟩ := servesNoRun_shape_on (s := V.s) (t := at_) (g := g)
      (T := V.s.tasks.getD (taskIndex V.s.tasks r.task).1 default) (r := r)
    rw [he]
    exact hquiet _ _ _
  · obtain ⟨w, hw⟩ := reportOn_stale_fin (t := at_) (g := g) hc
    rw [hv, hw]
    exact hspent _ _
  · obtain ⟨code, w, hw⟩ := reportOn_noTask_fin (t := at_) (g := g) hc
    rw [hv, hw]
    exact hspent _ _
  · obtain ⟨w, hw⟩ := reportOn_author_fin (t := at_) (g := g) hc
    rw [hv, hw]
    exact hquiet _ _ _
  · obtain ⟨w, hw⟩ := reportOn_superseded_fin (t := at_) (g := g) hc
    rw [hv, hw]
    exact hquiet _ _ _
  · obtain ⟨code, w, hw⟩ := reportOn_ahead_fin (t := at_) (g := g) hc
    rw [hv, hw]
    exact hquiet _ _ _
  · obtain ⟨w, hw⟩ := reportOn_behind_fin (t := at_) (g := g) hc
    rw [hv, hw]
    split
    · rename_i hr
      simp only [staleReoweAllowed, Bool.and_eq_true] at hr
      split
      · exact lift _ rfl (h.fixed ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩)
      · refine memberReport_refusal_frame (s := s) (at_ := at_) (i := i) (p := p)
          (by rw [owe_eq]) (by rw [owe_eq]; rfl) ?_
        have hAllowed := runsFreeAt_memberView_oweAllowed (at_ := at_) (m := p) hi h.ids
          (Case.entry V.s r).task (Case.entry V.s r).place hr.1
        have hW := CoreMemberInv.owe (q := { s, effects := [], «at» := at_, group := g }) h EffectOweEntry
          (staleOwe V.s r) hAllowed
        rw [owe_eq] at hW ⊢
        exact hW
    · exact hquiet _ _ _
  · obtain ⟨w, hw⟩ := reportOn_stalePlace_fin (t := at_) (g := g) hc
    rw [hv, hw]
    exact hquiet _ _ _
  · rcases reportOn_later_fin (t := at_) (g := g) hj hrl with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hv, hw]; exact hspent _ _
    · rw [hv, hw]; exact hquiet _ _ _
  · exact (hT hc).elim

private theorem report_keeps_members (s : State) (at_ : Core.Time) (r : Report) (h : CoreMemberInv s) :
    MemberInv (report s at_ r).1 := by
  have hScoped (i : Nat) (p : Int64) (hi : reportMember s r = (i, p)) (hn : p ≠ 0) :
      MemberInv
        (afterMemberReport (reportOn (memberStart s at_ i p) r) i (s.tasks.getD i default).«at» s.agentWaiters).s := by
    have hf := reportMember_found hi hn
    have hb : i < s.tasks.length := by
      have hh := C5Frames.taskIndex_found (show (taskIndex s.tasks (scopeTask s r)).2 = true by rw [hf])
      simpa only [hf] using hh.1
    by_cases hTaken : Taken (memberStart s at_ i p).s r
    · exact (takenGroupReport_keeps_members s at_ r i p hb h hTaken).members
    · exact (refusedGroupReport_keeps_members s at_ r i p hb h hTaken).members
  refine report_by_member (fun out => MemberInv out.1) (fun _ => (ordinaryReport_keeps_members s at_ r h).members)
    ?_ (fun i p hi hn _ => hScoped i p hi hn)
  intro i p hi hn _
  unfold lateMember
  split
  · exact (ordinaryReport_keeps_members s at_ r h).members
  · dsimp only
    rw [reportMember_place hi hn]
    split
    · exact hScoped i p hi hn
    · exact h.members

private theorem endHold_keeps_members (q : Stepping) (i : Nat) (reason : String) (worked : StepRecord)
    (hi : i < q.s.tasks.length) (hG : q.group = none) (h : CoreMemberInv q.s) : MemberInv (endHold q i reason worked).s := by
  let t := q.s.tasks.getD i default
  let T := { t with wait := "", pass := t.pass + 1 }
  have hI : taskIndex q.s.tasks T.id = (i, true) := C5Frames.taskIndex_nodup h.ids hi
  unfold endHold
  simp only [hG, Option.isSome_none, Bool.false_eq_true, ↓reduceIte, Id.run_bind, Id.run_pure, id_bind, id_pure, id_run]
  let b : Stepping := { q with group := none }
  let a := enter { b with s.tasks := putTask b.s.tasks i T } T true default reason default
  let f : Effect := { (default : Effect) with
    kind := EffectEndStep, step := { worked with result := ResultFailed, returnedTo := t.«at» } }
  change MemberInv (emit a f).2.s
  have hA : MemberInv a.s :=
    enter_after_task_write (q := b) (t := T) (h.members.except _) hI h.known
      (fun he => ((by decide : ("" : String) ≠ WaitAgent) he).elim) true default reason default
  exact MemberInv.emit (q := a) hA f

private theorem applyOnMain_keeps_members (q : Stepping) (at_ : Core.Time) (i : Nat) (c : Handoff)
    (n : Notice) (w : StepRecord) (head : String) (hi : i < q.s.tasks.length) (h : CoreMemberInv q.s) :
    MemberInv (applyOnMain q at_ i c n w head).s := by
  unfold applyOnMain
  have hq : CoreMemberInv ({ q with s.movedAt := at_ } : Stepping).s :=
    h.fixed ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  let b := moveOn { q with s.movedAt := at_ } i c n w
  let old := b.s.tasks.getD i default
  let T := { old with passedHead := head, passedHeadOnMain := old.passedHeadOnMain && head == old.passedHead }
  change MemberInv { b.s with tasks := b.s.tasks.set i T }
  have hB : CoreMemberInv b.s := hq.moveOn hi c n w
  exact (hB.setTask_reads i T rfl rfl rfl rfl rfl rfl (fun _ h => h)).members

private def retask (q : Stepping) (ts : List Task) : Stepping := { q with s.tasks := ts }

private theorem memberBusy_retask (q : Stepping) (ts : List Task) (t : Task) (step : LineStep) (claim : String)
    (hk : q.s.runningAgentsKnown = true) (hvalid : SameValidBut q.s (retask q ts).s t.id) :
    memberBusy (retask q ts).s t step claim = memberBusy q.s t step claim := by
  unfold memberBusy
  have hId : startIdentity (retask q ts).s t step claim = startIdentity q.s t step claim := rfl
  rw [hId]
  let id := startIdentity q.s t step claim
  have hg : groupAgentRunning (retask q ts).s t t.«at» id = groupAgentRunning q.s t t.«at» id := rfl
  have hr : RunsUnder (retask q ts).s t.id id ↔ RunsUnder q.s t.id id := by
    simp only [RunsUnder, retask, hk, ↓reduceIte]
  have hw : WaitsFor (retask q ts).s t.id id ↔ WaitsFor q.s t.id id := by
    unfold WaitsFor
    have hk' : (retask q ts).s.runningAgentsKnown = true := hk
    rw [if_pos hk', if_pos hk]
    change (∃ w ∈ q.s.agentWaiters, w.task ≠ t.id ∧ w.generation = q.s.generation ∧ w.childrenHeld = false ∧
        staleWait (retask q ts).s w = "" ∧ SameAgent id ⟨w.agent, w.claimAgent⟩) ↔
      (∃ w ∈ q.s.agentWaiters, w.task ≠ t.id ∧ w.generation = q.s.generation ∧ w.childrenHeld = false ∧
        staleWait q.s w = "" ∧ SameAgent id ⟨w.agent, w.claimAgent⟩)
    constructor
    · rintro ⟨w, hm, hn, hGen, hHeld, hStale, hMatch⟩
      exact ⟨w, hm, hn, hGen, hHeld, by rw [staleWait_eq, ← hvalid w hn, ← staleWait_eq]; exact hStale, hMatch⟩
    · rintro ⟨w, hm, hn, hGen, hHeld, hStale, hMatch⟩
      exact ⟨w, hm, hn, hGen, hHeld, by rw [staleWait_eq, hvalid w hn, ← staleWait_eq]; exact hStale, hMatch⟩
  have hb : agentBusyUnder (retask q ts).s t step claim id = agentBusyUnder q.s t step claim id := by
    rw [Bool.eq_iff_iff, ← agentBusyUnder_iff, ← agentBusyUnder_iff]
    simp only [AgentBusyUnder, hr, hw]
  dsimp only
  rw [show groupAgentRunning (retask q ts).s t t.«at» (startIdentity q.s t step claim) = _ from hg,
    show agentBusyUnder (retask q ts).s t step claim (startIdentity q.s t step claim) = _ from hb]

private theorem mootAgentTask_retask (q : Stepping) (ts : List Task) (id : String) (why : Core.Withdrawal) :
    retask (mootAgentTask q id why) ts = mootAgentTask (retask q ts) id why := by
  simp only [Rows.EnterExact.mootAgentTask_spec, retask]

private theorem mootAgentMember_retask (q : Stepping) (ts : List Task) (id : String) (p : Int64)
    (why : Core.Withdrawal) : retask (mootAgentMember q id p why) ts = mootAgentMember (retask q ts) id p why := by
  simp only [Rows.EnterExact.mootAgentMember_spec, retask]

private theorem waitMember_retask (q : Stepping) (ts : List Task) (t : Task) (p : Int64) (ls : LineStep)
    (start : Owe) (since : Core.Time) :
    retask (waitMember q t p ls start since) ts = waitMember (retask q ts) t p ls start since := by
  unfold waitMember
  dsimp only [Id.run, pure, bind]
  rw [← mootAgentMember_retask]
  generalize mootAgentMember q t.id p Core.EntrySuperseded = b
  cases hk : b.s.runningAgentsKnown <;>
    simp only [retask, emit, forgetMember, hk, Bool.not_true, Bool.not_false, Bool.false_eq_true, ↓reduceIte]

private theorem rowsIf_retask (q : Stepping) (ts : List Task) (t : Task) (ls : LineStep) :
    retask (Rows.EnterExact.rowsIf q t ls) ts = Rows.EnterExact.rowsIf (retask q ts) t ls := by
  unfold Rows.EnterExact.rowsIf
  have h : enteredRow (retask q ts).s t ls = enteredRow q.s t ls := rfl
  rw [h]
  dsimp only
  split <;> rfl

private theorem mootOwed_retask (q : Stepping) (ts : List Task) (fn : Owed → Bool) (why : Core.Withdrawal) :
    retask (mootOwed q fn why) ts = mootOwed (retask q ts) fn why := by
  simp only [Workflow.mootOwed_eq, retask]

private theorem enterReady_retask (q : Stepping) (ts : List Task) (t : Task) (ls : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (n : Notice) (hn : ls.phase ≠ Merging) :
    retask (enterReady q t ls claim mb c reason n false default) ts =
      enterReady (retask q ts) t ls claim mb c reason n false default := by
  simp only [HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ hn]
  let a := HandGroup.readyHead q t ls false
  have he : HandGroup.readyHead (retask q ts) t ls false = retask a ts := by
    simp only [a, HandGroup.readyHead]
    by_cases hg : grouped t = true
    · simp only [hg, ↓reduceIte, ← mootAgentMember_retask, ← rowsIf_retask]
    · simp only [hg, Bool.false_eq_true, ↓reduceIte, ← mootAgentTask_retask, ← rowsIf_retask]
  rw [he, ← mootOwed_retask]
  generalize mootOwed a (fun o => o.task == t.id && o.place == t.«at» && o.role == ls.role)
    Core.EntrySuperseded = b
  unfold HandGroup.readyRest
  simp only [tellEnded_spec, owe_eq]
  unfold rememberRunningAgent
  unfold retask
  repeat' split
  all_goals first | rfl | contradiction

private theorem tellEnded_retask (q : Stepping) (ts : List Task) (n : Notice) :
    retask (tellEnded q n) ts = tellEnded (retask q ts) n := by
  simp only [tellEnded_spec, retask]

private theorem enterMember_retask (q : Stepping) (ts : List Task) (t : Task) (p : Int64)
    (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (hk : q.s.runningAgentsKnown = true) (hp : isStepPlace t p = true)
    (hvalid : SameValidBut q.s (retask q ts).s t.id) :
    retask (enterMember q t p mb c reason n false default) ts =
      enterMember (retask q ts) t p mb c reason n false default := by
  simp only [Rows.EnterExact.enterMember_cases]
  have hb := memberBusy_retask q ts (memberView t p) (stepAt t p).1 (claimOf q.s (memberView t p) p) hk hvalid
  have hc : claimOf (retask q ts).s (memberView t p) p = claimOf q.s (memberView t p) p := rfl
  rw [hc]
  split
  · let m := fun o : Owed => o.task == t.id && o.place == p
    let B := mootOwed (mootAgentMember q t.id p Core.EntrySuperseded) m Core.EntrySuperseded
    let run : Run := { (default : Run) with task := t.id, place := p, role := (stepAt t p).1.role,
      claim := claimOf q.s (memberView t p) p }
    let finish := fun s : Stepping =>
      (emit (tellEnded { s with s.runs := putRun s.s.runs run } n)
        { (default : Effect) with kind := EffectNotice
          notice := { (default : Notice) with to := s.s.owner, kind := "owner-step-start", task := t.id,
            place := p, role := (stepAt t p).1.role, phase := (stepAt t p).1.phase, why := reason } }).2
    simp only [Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    change retask (finish B) ts = finish
      (mootOwed (mootAgentMember (retask q ts) t.id p Core.EntrySuperseded) m Core.EntrySuperseded)
    rw [← mootAgentMember_retask, ← mootOwed_retask]
    simp only [finish, tellEnded_spec, retask]
    repeat' split
    all_goals rfl
  · rw [hb]
    split
    · unfold Rows.EnterExact.memberBusyBlock
      rw [← rowsIf_retask, ← mootOwed_retask]
      dsimp only
      rw [← waitMember_retask, ← tellEnded_retask]
      have ho (b : Stepping) :
          Rows.EnterExact.memberWaitOwe (retask q ts) t p mb c reason default (retask b ts).carry =
            Rows.EnterExact.memberWaitOwe q t p mb c reason default b.carry := rfl
      rw [ho] <;> rfl
    · exact enterReady_retask _ _ _ _ _ _ _ _ _ (isStepPlace_eq_true hp).2.2

private def releaseRead (q : Stepping) (i : Nat) (p : Int64) : Stepping :=
  { q with s.tasks := putTask q.s.tasks i (memberView (q.s.tasks.getD i default) p), group := some { place := p } }

private theorem release_quiet_restore (q x : Stepping) (i : Nat) (p : Int64) (inputWaiters : List AgentWaiter)
    (ht : x.s.tasks = (releaseRead q i p).s.tasks) (hg : x.group = some { place := p }) :
    afterMemberReport x i (q.s.tasks.getD i default).«at» inputWaiters = { retask x q.s.tasks with group := none } := by
  rw [afterMemberReport_quiet _ _ _ _ hg]
  simp only [ht, releaseRead, putTask_restore, retask]

private theorem release_endHold_keeps_members (q : Stepping) (i : Nat) (p : Int64) (reason : String)
    (w : StepRecord) (ws : List AgentWaiter) (hi : i < q.s.tasks.length) (h : CoreMemberInv q.s)
    (hp : isStepPlace (q.s.tasks.getD i default) p = true) :
    let x := endHold (releaseRead q i p) i reason w
    let b := afterMemberReport x i (q.s.tasks.getD i default).«at» ws
    CoreMemberInv b.s ∧ b.group = none ∧ b.s.tasks = q.s.tasks := by
  let t := q.s.tasks.getD i default
  let view := memberView t p
  let a := releaseRead q i p
  let e : Effect := { (default : Effect) with
    kind := EffectEndStep, step := { w with result := ResultFailed, returnedTo := p } }
  let b := (emit a e).2
  let x := enterMember b view p true default reason default false default
  have he : endHold a i reason w = x := by
    unfold endHold
    dsimp only [Id.run, pure, bind]
    have hGet : a.s.tasks.getD i default = view := C5Frames.getD_set_self hi
    rw [hGet]
    rfl
  have hgroup : x.group = some { place := p } := Rows.enterMember_group _ _ _ _ _ _ _ false default
  have hsp : isStepPlace view p = true := by rw [isStepPlace_congr (u := view) (t := t) rfl]; exact hp
  have ht : x.s.tasks = a.s.tasks := Rows.enterMember_tasks _ _ _ _ _ _ _ _ _ hsp
  have hbusy : SameValidBut b.s (retask b q.s.tasks).s view.id := by
    intro y hy
    have he : SameValidBut q.s b.s view.id := SameValidBut.set rfl rfl rfl rfl
    exact (he y hy).symm
  have hComm := enterMember_retask b q.s.tasks view p true default reason default h.known hsp hbusy
  have hIdx : taskIndex q.s.tasks t.id = (i, true) := C5Frames.taskIndex_nodup h.ids hi
  have hlook : taskWithId (retask b q.s.tasks).s t.id = some t := by
    rw [taskWithId_eq, show (retask b q.s.tasks).s.tasks = q.s.tasks from rfl, hIdx]
    rfl
  have hEntry : enterMember (retask b q.s.tasks) view p true default reason default false default =
      enterMember (retask b q.s.tasks) t p true default reason default false default := by
    unfold enterMember
    rfl
  have hE := enterMember_keeps_members (retask b q.s.tasks) t p true default reason default false default
    h.members hlook hp (by intro he; cases he)
  have hFull : CoreMemberInv (retask x q.s.tasks).s := by
    rw [show retask x q.s.tasks = _ from hComm, hEntry]
    exact h.of_members hE (enterMember_move_known _ _ _ _ _ _ _)
      (congrArg (List.map (·.id)) (Rows.enterMember_tasks _ _ _ _ _ _ _ _ _ hp))
  rw [he]
  let restored := afterMemberReport x i (q.s.tasks.getD i default).«at» ws
  change CoreMemberInv restored.s ∧ restored.group = none ∧ restored.s.tasks = q.s.tasks
  unfold restored
  rw [release_quiet_restore q x i p ws ht hgroup]
  exact ⟨hFull, rfl, rfl⟩

private theorem release_completed_keeps_members (q x : Stepping) (i : Nat) (p : Int64) (u : Task)
    (ws : List AgentWaiter) (hi : i < q.s.tasks.length) (h : CoreMemberInv q.s)
    (hf : Fixed q.s (retask x q.s.tasks).s) (hG : x.group = some { place := p, reported := true })
    (ht : x.s.tasks = q.s.tasks.set i (memberView u p))
    (ha : u.«at» = (q.s.tasks.getD i default).«at») (hid : u.id = (q.s.tasks.getD i default).id)
    (hl : u.line = (q.s.tasks.getD i default).line) (hs : u.state = (q.s.tasks.getD i default).state)
    (hw : u.wait = (q.s.tasks.getD i default).wait) (hr : u.ownersRetro = (q.s.tasks.getD i default).ownersRetro)
    (hTaken : u.groupTaken = (q.s.tasks.getD i default).groupTaken) :
    CoreMemberInv (afterMemberReport x i (q.s.tasks.getD i default).«at» ws).s := by
  let first := (q.s.tasks.getD i default).«at»
  let g : GroupTake := { place := p, reported := true }
  let t := memberTaskAfter (memberView u p) g first
  let a := afterTake x i first
  have he : a.s.tasks = q.s.tasks.set i t := by
    unfold a afterTake putTask
    dsimp only
    rw [hG, ht, C5Frames.getD_set_self hi, List.set_set]
    rfl
  have hR := h.fixed hf
  have hf' := memberTaskAfter_fields (memberView u p) g first
  have hRetro : t.ownersRetro = u.ownersRetro := by
    unfold t memberTaskAfter
    dsimp only
    repeat' split
    all_goals rfl
  have hA : CoreMemberInv a.s := by
    have hKeep := hR.setTask_reads i t (hf'.1.trans hid) (hf'.2.1.trans hl)
      hf'.2.2.1 (hf'.2.2.2.1.trans hs) (hf'.2.2.2.2.1.trans hw) (hRetro.trans hr)
      (fun place hp => by
        have hu := memberTaskAfter_untaken (memberView u p) g first place hp
        change u.groupTaken.contains place = false at hu
        change (q.s.tasks.getD i default).groupTaken.contains place = false
        rwa [hTaken] at hu)
    have hEq : a.s = { (retask x q.s.tasks).s with tasks := q.s.tasks.set i t } := by
      change { x.s with tasks := a.s.tasks } = _
      rw [he]
      rfl
    rw [hEq]
    exact hKeep
  have hi' : i < a.s.tasks.length := by rw [he, List.length_set]; exact hi
  rw [afterMemberReport_eq, hG]
  simp only [Option.getD_some, Bool.false_eq_true, ↓reduceIte]
  have hSource : x.s.tasks.getD i default = memberView u p := by rw [ht]; exact C5Frames.getD_set_self hi
  rw [hSource]
  change CoreMemberInv (settleGroup (forgetMember a t.id p) i ws).s
  have hDel : CoreMemberInv (forgetMember a t.id p).s := hA.forgetMember t.id p
  have hNil : (forgetMember a t.id p).group = none := by unfold forgetMember; split <;> rfl
  exact settleGroup_keeps_members _ i ws (by rw [forgetMember_tasks]; exact hi') hNil hDel

private theorem release_by_writer (P : Stepping → Prop) (q : Stepping) (i : Nat) (tells : Bool)
    (quiet : P q)
    (notice : ∀ t commit pr, P (tellPullRequestAtAnotherHead q t commit pr))
    (main : ∀ c n w head, P (applyOnMain q q.«at» i c n w head))
    (ended : ∀ reason w, P (endHold q i reason w))
    (moved : ∀ c n w, P (moveOn { q with s.movedAt := q.«at» } i c n w)) :
    P (releaseImplementation q i tells) := by
  unfold releaseImplementation
  simp only [Id.run_bind, Id.run_pure, id_bind, id_pure, id_run]
  split
  · exact quiet
  · split
    · split
      · split
        · exact main _ _ _ _
        · exact ended _ _
      · exact quiet
    · split
      · split
        · exact moved _ _ _
        · exact quiet
      · split
        · exact notice _ _ _
        · exact quiet

private theorem release_one_keeps_members (q : Stepping) (i : Nat) (p : Int64) (tells : Bool)
    (ws : List AgentWaiter) (hi : i < q.s.tasks.length) (h : CoreMemberInv q.s)
    (hp : isStepPlace (q.s.tasks.getD i default) p = true) :
    let x := releaseImplementation (releaseRead q i p) i tells
    let out := afterMemberReport x i (q.s.tasks.getD i default).«at» ws
    CoreMemberInv out.s ∧ (¬ (x.group.getD { place := 0 }).reported = true →
      out.group = none ∧ out.s.tasks = q.s.tasks) := by
  let a := releaseRead q i p
  let t := q.s.tasks.getD i default
  let Q := fun x : Stepping =>
    let out := afterMemberReport x i t.«at» ws
    CoreMemberInv out.s ∧ (¬ (x.group.getD { place := 0 }).reported = true →
      out.group = none ∧ out.s.tasks = q.s.tasks)
  have hGet : a.s.tasks.getD i default = memberView t p := C5Frames.getD_set_self hi
  have hMove (at_ : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord) :
      moveOn { a with s.movedAt := at_ } i c n w =
        { a with s.movedAt := at_, group := some { place := p, reported := true } } :=
    moveOn_group { a with s.movedAt := at_ } i c n w (g := { place := p }) rfl
  have hQuiet (x : Stepping) (ht : x.s.tasks = a.s.tasks) (hg : x.group = some { place := p })
      (hf : Fixed q.s (retask x q.s.tasks).s) : Q x := by
    unfold Q
    dsimp only
    rw [release_quiet_restore q x i p ws ht hg]
    exact ⟨h.fixed hf, fun _ => ⟨rfl, rfl⟩⟩
  have hDone (at_ : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord) :
      Q (moveOn { a with s.movedAt := at_ } i c n w) := by
    rw [hMove]
    exact ⟨release_completed_keeps_members q _ i p t ws hi h ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
      rfl rfl rfl rfl rfl rfl rfl rfl rfl, fun hh => (hh rfl).elim⟩
  have hMain (at_ : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord) (head : String) :
      Q (applyOnMain a at_ i c n w head) := by
    unfold applyOnMain
    rw [hMove]
    dsimp only
    let t' := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    have hs : ({ a with s.movedAt := at_, group := some { place := p, reported := true } } : Stepping).s.tasks.getD
        i default = memberView t p := hGet
    rw [hs]
    refine ⟨release_completed_keeps_members q _ i p t' ws hi h ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
      rfl ?_ rfl rfl rfl rfl rfl rfl rfl, fun hh => (hh rfl).elim⟩
    simp only [a, releaseRead, putTask, List.set_set]
    try rfl
  have hEnd (reason : String) (w : StepRecord) : Q (endHold a i reason w) := by
    obtain ⟨hm, hg, ht⟩ := release_endHold_keeps_members q i p reason w ws hi h hp
    exact ⟨hm, fun _ => ⟨hg, ht⟩⟩
  have hSame : Q a := hQuiet a rfl rfl (Fixed.refl _)
  exact release_by_writer Q a i tells hSame
    (fun _ _ _ => hQuiet _ rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩)
    (hMain a.«at») hEnd (hDone a.«at»)

private theorem release_group_keeps_members (t : Task) (i : Nat) (tells : Bool) (ws : List AgentWaiter) :
    ∀ (ps : List Int64) (q : Stepping), i < q.s.tasks.length → q.s.tasks.getD i default = t →
      q.group = none → CoreMemberInv q.s → (∀ p ∈ ps, isStepPlace t p = true) →
      CoreMemberInv (releaseGroupMembers t i tells ws ps q).s
  | [], q, hi, _, hg, h, _ => settleGroup_keeps_members q i ws hi hg h
  | p :: ps, q, hi, ht, hg, h, hp => by
    have hp' : ∀ x ∈ ps, isStepPlace t x = true := fun x hx => hp x (List.mem_cons_of_mem _ hx)
    unfold releaseGroupMembers
    dsimp only
    split
    · have hHere : isStepPlace (q.s.tasks.getD i default) p = true := by
        rw [ht]
        exact hp p List.mem_cons_self
      obtain ⟨hI, hRest⟩ := release_one_keeps_members q i p tells ws hi h hHere
      rw [ht] at hI hRest
      split
      · exact hI
      · rename_i hFalse
        obtain ⟨hg', ht'⟩ := hRest hFalse
        let b := afterMemberReport (releaseImplementation (releaseRead q i p) i tells) i t.«at» ws
        have hLen : i < b.s.tasks.length := by rw [show b.s.tasks = q.s.tasks from ht']; exact hi
        have hRead : b.s.tasks.getD i default = t := by rw [show b.s.tasks = q.s.tasks from ht', ht]
        exact release_group_keeps_members t i tells ws ps b hLen hRead hg' hI hp'
    · exact release_group_keeps_members t i tells ws ps q hi ht hg h hp'

private theorem releaseGroupImplementation_keeps_members (q : Stepping) (i : Nat) (tells : Bool) (ws : List AgentWaiter)
    (hi : i < q.s.tasks.length) (hg : q.group = none) (ht : grouped (q.s.tasks.getD i default) = true)
    (h : CoreMemberInv q.s) : MemberInv (releaseGroupImplementation q i tells ws).s := by
  unfold releaseGroupImplementation
  dsimp only
  split
  · exact (release_group_keeps_members _ _ _ _ _ q hi rfl hg h
      (fun _ hp => mem_groupOf_isStepPlace (isStepPlace_of_grouped ht) hp)).members
  · exact (settleGroup_keeps_members q i ws hi hg h).members

private theorem releaseImplementation_keeps_members (q : Stepping) (i : Nat) (tells : Bool) (hi : i < q.s.tasks.length)
    (hg : q.group = none) (h : CoreMemberInv q.s) : MemberInv (releaseImplementation q i tells).s := by
  let b : Stepping := { q with s.movedAt := q.«at» }
  have hB : CoreMemberInv b.s := h.fixed ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  exact release_by_writer (fun x => MemberInv x.s) q i tells h.members
    (fun _ _ _ => h.members)
    (fun c n w head => applyOnMain_keeps_members q q.«at» i c n w head hi h)
    (fun reason w => endHold_keeps_members q i reason w hi hg h)
    (fun c n w => (CoreMemberInv.moveOn (q := b) hB hi c n w).members)

private theorem pullRequest_keeps_members (s : State) (at_ : Core.Time) (p : PullRequestEvent) (h : CoreMemberInv s) :
    MemberInv (pullRequestEvent s at_ p).1 := by
  let q : Stepping := { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := at_ }
  have hq : CoreMemberInv q.s := h.fixed ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  unfold pullRequestEvent
  simp only [↓pairMatch, Id.run_bind, Id.run_pure, id_bind, id_pure, id_run]
  by_cases hg : groupEvent s p = true
  · rw [if_pos hg]
    simp only [Stepping.out]
    split
    · have hh := hg
      simp only [groupEvent, Bool.and_eq_true] at hh
      exact releaseGroupImplementation_keeps_members q _ _ s.agentWaiters
        (C5Frames.taskIndex_found hh.1.1.1).1 rfl hh.2 hq
    · exact hq.members
  rw [if_neg hg]
  cases hOwn : p.own with
  | false => simpa only [hOwn, Bool.not_false, ↓reduceIte, Id.run_pure, id_pure, id_run] using h.members
  | true =>
    rcases hIdx : taskIndex s.tasks p.task with ⟨i, found⟩
    cases found with
    | false =>
      simpa only [hOwn, hIdx, Bool.not_true, Bool.not_false, Bool.false_eq_true, Bool.true_or, ↓reduceIte,
        ↓pairMatch, Id.run_pure, id_pure, id_run] using hq.members
    | true =>
      have hf : (taskIndex s.tasks p.task).2 = true := congrArg Prod.snd hIdx
      have hi : i < s.tasks.length := by simpa only [hIdx] using (C5Frames.taskIndex_found hf).1
      simp only [hOwn, hIdx, Bool.not_true, Bool.false_eq_true, Bool.false_or, ↓reduceIte, ↓pairMatch,
        Id.run_pure, id_pure, id_run, Stepping.out]
      split
      · exact hq.members
      · split
        · exact hq.members
        · exact releaseImplementation_keeps_members q i p.tells hi rfl hq

/-- Every event preserves both the running member's planned agent and the held member's sole start.
The queue and task-wait clauses rule out a second valid episode at that key and an ordinary wait at a group. -/
theorem step_keeps_member_clauses (s : State) (e : Event) (ha : MemberAgentsMatch s)
    (hw : MemberWaitsUnowed s) (hu : CurrentOwnedKeysUnique s) (hn : NoGroupedTaskAgentWait s)
    (hd : C5Frames.DistinctTasks s) (hk : s.runningAgentsKnown = true)
    (ho : s.runningAgents.Pairwise OccBefore) (hown : ∀ w ∈ s.agentWaiters, w.episode ≠ 0)
    (_hpos : Progress.IdsPositive (step s e).2) (_h0 : 0 ≤ s.lastEffect) :
    MemberAgentsMatch (step s e).1 ∧ MemberWaitsUnowed (step s e).1 ∧
      CurrentOwnedKeysUnique (step s e).1 ∧ NoGroupedTaskAgentWait (step s e).1 := by
  have hm : MemberInv s := ⟨ha, hw, currentWaitKeysUnique_of_owned hu hown, hn, ho⟩
  have hCore : CoreMemberInv s := ⟨hm, hk, hd⟩
  have out : MemberInv (step s e).1 := by
    by_cases hReport : e.kind = EventReport
    · rw [step_report_eq hReport]
      exact report_keeps_members s e.«at» e.report hCore
    by_cases hDelivery : e.kind = EventDelivered
    · have H := MemberInv.closeOwed (q := { s, effects := [], «at» := 0 }) hm (fun o => o.effect == e.effect)
        Core.Delivered
      simpa [step, hDelivery, EventReport, EventDelivered] using H
    by_cases hPR : e.kind = EventPullRequest
    · simpa [step, hPR, EventReport, EventDelivered, EventPullRequest] using
        pullRequest_keeps_members s e.«at» e.pullRequest hCore
    by_cases hAvail : e.kind = EventAgentAvailable
    · exact agentAvailable_keeps_clauses s e hAvail hm
    by_cases hAgent : e.kind = EventAwaitAgent
    · rw [step_awaitAgent_eq hAgent]
      exact awaitAgent_keeps_members s e.«at» e.agentStart hm hd hown
    by_cases hSettle : e.kind = EventSettle
    · simpa [step, hSettle, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent, EventSettle] using
        settle_keeps_members s e.«at» hCore
    by_cases hStart : e.kind = EventSettleStart
    · rw [step_settleStart_kind hStart]
      exact (endOverRuns_keeps_core { s, effects := [], «at» := e.«at» } (some e.starting) hCore).members
    by_cases hPoint : e.kind = EventWorkPoint ∧ e.point.kind = "start"
    · exact workPoint_keeps_clauses s e hPoint.1 hPoint.2 hm
    · rw [step_rest hReport hDelivery hPR hAvail hAgent hSettle hStart hPoint]
      exact hm
  exact ⟨out.agents, out.unowed, out.ownedKeysUnique, out.taskWait⟩

/-- info: 'Workflow.HeldRelease.step_keeps_member_clauses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_member_clauses

namespace DuplicateMemberWait

private def tester : LineStep :=
  { (default : LineStep) with role := Tester, phase := Testing, claim := "I/tester", agent := "tester" }

private def reviewer (joined : Bool) : LineStep :=
  { (default : LineStep) with
    role := Reviewer, phase := Reviewing, claim := "I/reviewer", agent := "reviewer", together := joined }

private def waiting (joined : Bool) : Task :=
  { (default : Task) with
    id := "t", «at» := 1, line := [tester, reviewer joined], state := TaskRunning,
    wait := if joined then "" else WaitAgent }

private def waiter (episode : Core.EffectID) : AgentWaiter :=
  {
    generation := 1, task := "t", place := 1, role := Tester, claim := "I/tester", agent := "tester",
    claimAgent := "I/tester", since := 1, episode, childrenHeld := false,
    start := { (default : Owe) with task := "t", place := 1, role := Tester, claim := "I/tester", phase := Testing } }

private def beforePoint (joined duplicate : Bool) : State :=
  { (default : State) with
    issue := "I", generation := 1, tasks := [waiting joined], runningAgentsKnown := true,
    agentWaiters := if duplicate then [waiter 1, waiter 2] else [waiter 1], lastEffect := 2 }

private def point : Event := NewWorkPoint 2 "start" "I/t/1/tester/agent-wait" 1

private def input : State := beforePoint true true

/-- A work point names only one episode. The second wait at its key stays valid after the first one owes the start. -/
theorem duplicate_member_wait_refutes :
    MemberAgentsMatch input ∧ MemberWaitsUnowed input ∧
    ¬ MemberWaitsUnique input ∧ NoGroupedTaskAgentWait input ∧
    (input.tasks.map (·.id)).Nodup ∧ input.runningAgents.isEmpty = true ∧
    (∀ w ∈ input.agentWaiters, 0 < w.episode ∧ w.episode ≤ input.lastEffect ∧ invalidAgentWait input w = "") ∧
    0 ≤ input.lastEffect ∧ (∀ f ∈ (step input point).2, 0 < f.id) ∧
    ((step input point).1.agentWaiters.map (·.episode)) = [2] ∧
    ((step input point).1.owed.map (·.place)) = [1] ∧ ¬ MemberWaitsUnowed (step input point).1 := by
  decide +kernel

/-- With one wait at the key the same release leaves none; without a join the selected wait still starts. -/
theorem duplicate_member_wait_control :
    MemberWaitsUnique (beforePoint true false) ∧
    MemberWaitsUnowed (step (beforePoint true false) point).1 ∧
    (step (beforePoint true false) point).1.agentWaiters.isEmpty = true ∧
    (step (beforePoint true false) point).1.owed.map (·.place) = [1] ∧
    MemberWaitsUnowed (step (beforePoint false true) point).1 ∧
    (step (beforePoint false true) point).1.owed.map (·.place) = [1] := by
  decide +kernel

/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.duplicate_member_wait_refutes' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms duplicate_member_wait_refutes
/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.duplicate_member_wait_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms duplicate_member_wait_control

private def mixedWaits (joined : Bool) : State :=
  let initial := waiting joined
  let head := { initial with wait := WaitAgent }
  let second := waiter 2
  let tail : AgentWaiter :=
    { second with
      place := 2, role := Reviewer, claim := "I/reviewer", agent := "reviewer", claimAgent := "I/reviewer",
      start := { second.start with place := 2, role := Reviewer, claim := "I/reviewer", phase := Reviewing } }
  let base := beforePoint joined true
  { base with
    tasks := [head], agentWaiters := [waiter 1, tail],
    runningAgents := [{ (default : AgentOccupant) with task := "t", place := 2, agent := "obsolete" }],
    owed := [{ (default : Owed) with task := "t", place := 2, role := Reviewer, claim := "I/reviewer", effect := 2 }] }

/-- Releasing an ordinary wait at a group's head makes the rest of the group stand without entering it. -/
theorem ordinary_wait_at_group_refutes :
    MemberAgentsMatch (mixedWaits true) ∧ MemberWaitsUnowed (mixedWaits true) ∧
    MemberWaitsUnique (mixedWaits true) ∧ ¬ NoGroupedTaskAgentWait (mixedWaits true) ∧
    ((mixedWaits true).agentWaiters.map (·.place)).Nodup ∧
    (∀ w ∈ (mixedWaits true).agentWaiters, 0 < w.episode ∧ w.episode ≤ (mixedWaits true).lastEffect) ∧
    (∀ f ∈ (step (mixedWaits true) point).2, 0 < f.id) ∧
    invalidAgentWait (mixedWaits true) ((mixedWaits true).agentWaiters.getD 1 default) ≠ "" ∧
    ¬ MemberAgentsMatch (step (mixedWaits true) point).1 ∧
    ¬ MemberWaitsUnowed (step (mixedWaits true) point).1 := by
  decide +kernel

theorem ordinary_wait_at_group_control :
    NoGroupedTaskAgentWait (mixedWaits false) ∧
    MemberAgentsMatch (step (mixedWaits false) point).1 ∧
    MemberWaitsUnowed (step (mixedWaits false) point).1 ∧
    (step (mixedWaits false) point).1.owed.map (·.place) = [2, 1] := by
  decide +kernel

/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.ordinary_wait_at_group_refutes' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms ordinary_wait_at_group_refutes
/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.ordinary_wait_at_group_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms ordinary_wait_at_group_control

private def lastWait (joined held : Bool) : State :=
  let task := waiting joined
  let original := (mixedWaits true).agentWaiters.getD 1 default
  let base := beforePoint joined false
  let other : Task := {
    (default : Task) with id := "b", «at» := 1, line := [reviewer false], state := TaskRunning }
  { base with
    tasks := [{ task with «at» := if joined then 1 else 2, wait := if held && !joined then WaitAgent else "" }, other],
    agentWaiters := if held then [original] else [],
    runningAgents := [{ task := "b", place := 1, agent := "reviewer", claimAgent := "I/reviewer", childrenHeld := false }],
    runs := [{ (default : Run) with task := "t", place := 2, role := Reviewer, claim := "I/reviewer", entry := 2 }] }

private def lastReport : Event := NewReport 3
  { (default : Report) with
    task := "t", role := Reviewer, claim := "I/reviewer", serving := 1, generation := 1, entry := 1 }

private def lastView (s : State) : State :=
  { s with tasks := s.tasks.set 0 (memberView (s.tasks.getD 0 default) 2) }

/-- A report of the last member sees its valid held start even in the last-member view. -/
theorem last_member_stale_reowe_refused :
    let s := lastWait true true
    MemberAgentsMatch s ∧ MemberWaitsUnowed s ∧ MemberWaitsUnique s ∧ NoGroupedTaskAgentWait s ∧
    (s.tasks.map (·.id)).Nodup ∧ s.runningAgentsKnown = true ∧ s.runningAgents.length = 1 ∧
    (∀ w ∈ s.agentWaiters, 0 < w.episode ∧ w.episode ≤ s.lastEffect ∧ invalidAgentWait s w = "") ∧
    reportMember s lastReport.report = (0, 2) ∧ runsFreeAt (lastView s) "t" 2 = false ∧
    0 ≤ s.lastEffect ∧ (∀ f ∈ (step s lastReport).2, 0 < f.id) ∧
    (step s lastReport).1.owed.isEmpty = true ∧
    MemberWaitsUnowed (step s lastReport).1 := by
  decide +kernel

/-- At the same place without the held start, the projected state permits a re-owe. -/
theorem last_member_stale_reowe_control :
    runsFreeAt (lastView (lastWait false true)) "t" 2 = false ∧
    runsFreeAt (lastView (lastWait true false)) "t" 2 = true := by
  decide +kernel

/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.last_member_stale_reowe_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms last_member_stale_reowe_refused
/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.last_member_stale_reowe_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms last_member_stale_reowe_control

private def roleSpecificUnowed (s : State) : Prop :=
  ∀ w ∈ s.agentWaiters, invalidAgentWait s w = "" →
    ∀ t ∈ (taskWithId s w.task).toList, memberStanding t w.place = true →
      ∀ o ∈ s.owed, o.task = w.task → o.place = w.place → o.role ≠ w.role

private instance (s : State) : Decidable (roleSpecificUnowed s) := by
  unfold roleSpecificUnowed
  infer_instance

private def beforeAttestation (joined : Bool) : State :=
  let first := waiting joined
  let old := waiter 1
  let start : Owe := { old.start with place := 2, role := Reviewer, claim := "I/reviewer", phase := Reviewing }
  let tail : AgentWaiter := { old with
    place := 2, role := Reviewer, claim := "I/reviewer", agent := "reviewer", claimAgent := "I/reviewer", start }
  { (beforePoint joined false) with
    tasks := [{ first with wait := "" }], agentWaiters := [tail]
    owed := [{ (default : Owed) with task := "t", place := 2, role := "old-role", claim := "I/reviewer", effect := 2 }] }

private def afterAttestation (joined : Bool) : State :=
  (waitAttestation { s := beforeAttestation joined, effects := [], «at» := 3 } 0).s

/-- A different-role owe at the same place becomes a dormant conflict when the task starts waiting. -/
theorem different_role_attestation_write :
    let s := beforeAttestation true
    roleSpecificUnowed s ∧ ¬ MemberWaitsUnowed s ∧ MemberWaitsUnowedOnClear s ∧
    ¬ MemberWaitsUnowedOnClear (afterAttestation true) ∧ MemberWaitsUnowedOnClear (afterAttestation false) := by
  decide +kernel

/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.different_role_attestation_write' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms different_role_attestation_write

end DuplicateMemberWait

namespace OccupantWaitBoundary

private def beforeClear (joined correct : Bool) : State :=
  let head : LineStep := {
    (default : LineStep) with role := Tester, phase := Testing, claim := "I/tester", agent := "tester" }
  let tail : LineStep := { (default : LineStep) with
    role := Reviewer, phase := Reviewing, claim := "I/reviewer", agent := "reviewer", together := joined }
  let t : Task := { (default : Task) with
    id := "t", «at» := 1, line := [head, tail], state := TaskRunning, wait := WaitAttestation }
  let o : AgentOccupant := { (default : AgentOccupant) with
    task := "t", place := 2, agent := if correct then "reviewer" else "obsolete", claimAgent := "I/reviewer" }
  { (default : State) with
    issue := "I", generation := 1, lastEffect := 2, runningAgentsKnown := true, tasks := [t], runningAgents := [o]
    owed := [{ (default : Owed) with task := "t", place := 2, role := Reviewer, claim := "I/reviewer", effect := 2 }] }

private def handoff : Event :=
  NewAwaitAgent 3 { (default : Owe) with task := "t", place := 1, role := Tester, claim := "I/tester", phase := Testing }

/-- Clearing the head's wait makes the skipped sibling's old agent visible to the standing-member check. -/
theorem dormant_occupant_counterexample :
    let s := beforeClear true false
    let out := step s handoff
    MemberAgentsMatch s ∧ MemberWaitsUnowed s ∧ MemberWaitsUnique s ∧ NoGroupedTaskAgentWait s ∧
    MemberWaitsUnowedOnClear s ∧ MemberWaitsUniqueOnClear s ∧ ¬ OccupantTasksWaitEmpty s ∧
    (out.2.filter (·.kind == EffectOweTask)).map (·.owe.place) = [1] ∧
    (out.1.tasks.getD 0 default).wait = "" ∧ ¬ MemberAgentsMatch out.1 := by
  decide +kernel

theorem dormant_occupant_controls :
    let waiting := beforeClear true false
    let matched := beforeClear true true
    let noOccupant := { waiting with runningAgents := [] }
    let alreadyClear := { matched with tasks := [{ matched.tasks.getD 0 default with wait := "" }] }
    OccupantTasksWaitEmpty noOccupant ∧ OccupantTasksWaitEmpty alreadyClear ∧
    MemberAgentsMatch (step noOccupant handoff).1 ∧ MemberAgentsMatch alreadyClear ∧
    OccupantTasksWaitEmpty (step (beforeClear false false) handoff).1 ∧
    OccupantTasksWaitEmpty (step matched handoff).1 := by
  decide +kernel

private def heldRetro (wait : String) : State :=
  let retro : LineStep := {
    (default : LineStep) with phase := Retro, role := Implementer, claim := "I/retro", agent := "retro" }
  let task : Task := { (default : Task) with
    id := "t", «at» := 1, state := TaskHeldForChildren, wait, line := [retro] }
  { (default : State) with issue := "I", generation := 1, runningAgentsKnown := true, tasks := [task] }

/-- Release sets the wait empty before a retro can acquire an occupant. -/
theorem released_retro_clears_wait :
    let before := heldRetro WaitAttestation
    let out := step before (NewSettle 3)
    OccupantTasksWaitEmpty before ∧ OccupantTasksWaitEmpty out.1 ∧
    (out.1.tasks.getD 0 default).wait = "" ∧ out.1.runningAgents.map (·.task) = ["t"] := by
  decide +kernel

/-- info: 'Workflow.HeldRelease.OccupantWaitBoundary.dormant_occupant_counterexample' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms dormant_occupant_counterexample
/-- info: 'Workflow.HeldRelease.OccupantWaitBoundary.dormant_occupant_controls' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms dormant_occupant_controls
/-- info: 'Workflow.HeldRelease.OccupantWaitBoundary.released_retro_clears_wait' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms released_retro_clears_wait

end OccupantWaitBoundary

namespace BusyMemberOweKey

private def implementation : LineStep := { (default : LineStep) with
  role := Implementer, phase := Implementing, claim := "I/impl", agent := "impl", implements := true }

private def input (joined : Bool) (oldRole : String) : State :=
  let test : LineStep := { (default : LineStep) with
    role := Tester, phase := Testing, claim := "I/tester", agent := "tester", together := joined }
  let t : Task := { (default : Task) with
    id := "t", «at» := 1, state := TaskRunning, line := [implementation, test] }
  let blocker : Task :=
    { (default : Task) with id := "u", «at» := 1, state := TaskRunning, line := [implementation] }
  { (default : State) with
    issue := "I", generation := 1, lastEffect := 2, runningAgentsKnown := true, tasks := [t, blocker]
    rows := [{ (default : Row) with task := "t", place := 1, role := Implementer, commit := "held", completed := 1 }]
    runningAgents := [{ (default : AgentOccupant) with task := "u", place := 1, agent := "impl", claimAgent := "I/impl" }]
    owed := [{ (default : Owed) with task := "t", place := 1, role := oldRole, claim := "I/old", effect := 2 }] }

private def closePull : Event :=
  NewPullRequest 3 { (default : PullRequestEvent) with
    task := "t", own := true, pullRequest := { (default : PullRequest) with state := PullRequestClosed } }

/-- The old role filter would leave an owe beside the member that now waits at its place. -/
theorem busy_member_withdraws_other_roles :
    let s := input true "old-role"
    let out := step s closePull
    MemberWaitsUnowed s ∧
    (s.owed.filter (fun o => !(o.task == "t" && o.place == 1 && o.role == Implementer))).length = 1 ∧
    out.1.agentWaiters.map (·.place) = [1] ∧ out.1.owed.isEmpty = true ∧ MemberWaitsUnowed out.1 := by
  decide +kernel

theorem busy_member_withdrawal_controls :
    let solo := step (input false "old-role") closePull
    let matching := step (input true Implementer) closePull
    solo.1.agentWaiters.map (·.place) = [1] ∧ MemberWaitsUnowed solo.1 ∧
    matching.1.agentWaiters.map (·.place) = [1] ∧ matching.1.owed.isEmpty = true ∧ MemberWaitsUnowed matching.1 := by
  decide +kernel

/-- info: 'Workflow.HeldRelease.BusyMemberOweKey.busy_member_withdraws_other_roles' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms busy_member_withdraws_other_roles
/-- info: 'Workflow.HeldRelease.BusyMemberOweKey.busy_member_withdrawal_controls' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms busy_member_withdrawal_controls

end BusyMemberOweKey

namespace OwnedWaitKeys

private def tester : LineStep := { (default : LineStep) with
  phase := Testing, role := Tester, agent := "tester", claim := "I/tester", attests := true }

private def reviewer (joined : Bool) : LineStep := { (default : LineStep) with
  phase := Reviewing, role := Reviewer, agent := "reviewer", claim := "I/reviewer", together := joined }

private def readyInput : Task := { (default : Task) with
  id := "b", «at» := 2, state := TaskDone, passedHead := "hb"
  line := [{ (default : LineStep) with phase := Implementing, role := Implementer, implements := true }] }

private def owned (episode : Int64) : AgentWaiter :=
  let start : Owe := { (default : Owe) with
    task := "a", place := 2, role := Reviewer, claim := "I/reviewer", phase := Reviewing }
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 2, role := Reviewer, claim := "I/reviewer"
    agent := "reviewer", claimAgent := "I/reviewer", since := 1, episode, start }

private def beforeRejoin (joined duplicate : Bool) : State :=
  let task : Task := { (default : Task) with
    id := "a", «at» := 3, state := TaskPassed, line := [tester, reviewer joined], needs := ["b"] }
  { (default : State) with
    issue := "I", generation := 3, lastEffect := 2, attests := true, runningAgentsKnown := true
    tasks := [task, readyInput], agentWaiters := if duplicate then [owned 1, owned 2] else [owned 1] }

/-- Before the rejoin neither wait is revivable. Rejoining discovers both at the same key. -/
theorem rejoin_excludes_duplicate_owned_waits :
    let s := beforeRejoin true true
    let out := (step s (NewSettle 4)).1
    MemberWaitsUnique s ∧ MemberWaitsUniqueOnClear s ∧ ¬ CurrentOwnedKeysUnique s ∧
    (out.tasks.getD 0 default).wait = WaitJoin ∧ out.agentWaiters.map (·.episode) = [1, 2] ∧
    ¬ MemberWaitsUniqueOnClear out := by
  decide +kernel

theorem rejoin_owned_wait_controls :
    let solo := (step (beforeRejoin false true) (NewSettle 4)).1
    let single := beforeRejoin true false
    let joined := (step single (NewSettle 4)).1
    (solo.tasks.getD 0 default).wait = WaitJoin ∧ MemberWaitsUniqueOnClear solo ∧
    CurrentOwnedKeysUnique single ∧ (joined.tasks.getD 0 default).wait = WaitJoin ∧
    CurrentOwnedKeysUnique joined ∧ MemberWaitsUniqueOnClear joined := by
  decide +kernel

/-- Removing the retirement in `waitMember` leaves the old episode beside the new one. -/
theorem member_wait_retires_owned_key :
    let t : Task := { (default : Task) with
      id := "a", «at» := 1, state := TaskRunning, line := [tester, reviewer true] }
    let s : State := { (default : State) with
      issue := "I", generation := 3, tasks := [t], lastEffect := 2, agentWaiters := [owned 1] }
    let q : Stepping := { s, effects := [], «at» := 4 }
    let out := (waitMember q t 2 (reviewer true) (owned 1).start 4).s
    CurrentOwnedKeysUnique q.s ∧ CurrentOwnedKeysUnique out ∧
    out.agentWaiters.map (fun w => (w.task, w.place)) = [("a", 2)] := by
  decide +kernel

/-- info: 'Workflow.HeldRelease.OwnedWaitKeys.rejoin_excludes_duplicate_owned_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms rejoin_excludes_duplicate_owned_waits
/-- info: 'Workflow.HeldRelease.OwnedWaitKeys.rejoin_owned_wait_controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms rejoin_owned_wait_controls
/-- info: 'Workflow.HeldRelease.OwnedWaitKeys.member_wait_retires_owned_key' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms member_wait_retires_owned_key

end OwnedWaitKeys

end Workflow.HeldRelease
