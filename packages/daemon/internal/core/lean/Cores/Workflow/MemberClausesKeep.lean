import Cores.Workflow.AgentWaitRules
import Cores.Workflow.HandGroupFacts
import Cores.Workflow.SettleRules
import Cores.Workflow.StartAgentExclusive
set_option maxErrors 100000

namespace Workflow.HeldRelease

private theorem valid_wait_frame {a b : State} (ht : b.tasks = a.tasks)
    (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect) (w : AgentWaiter) :
    invalidAgentWait b w = invalidAgentWait a w := by
  simp only [← staleWait_eq, staleWait, taskWithId, ht, hg, WantsWait, claimOf, ho]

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
  intro w hm hv t htask hs o hom hkey hp
  have hlook : taskWithId b w.task = taskWithId a w.task := by simp only [taskWithId, ht]
  rw [hlook] at htask
  exact h w (hws w hm) ((valid_wait_frame ht hg ho w).symm.trans hv) t htask hs o (hos o hom) hkey hp

private theorem removeAgentWait_keeps {q : Stepping} (i : Nat) (h : MemberWaitsUnowed q.s) :
    MemberWaitsUnowed (removeAgentWait q i).s := by
  refine memberWaits_frame h rfl rfl rfl (fun w hw => ?_) (fun _ ho => ho)
  change w ∈ q.s.agentWaiters.take i ++ q.s.agentWaiters.drop (i + 1) at hw
  exact (List.mem_append.mp hw).elim List.mem_of_mem_take List.mem_of_mem_drop

private theorem mootAgentWait_keeps {q : Stepping} (i : Nat) (cause : Core.Withdrawal)
    (ha : MemberAgentsMatch q.s) (hw : MemberWaitsUnowed q.s) :
    MemberAgentsMatch (mootAgentWait q i cause).s ∧
    MemberWaitsUnowed (mootAgentWait q i cause).s := by
  unfold mootAgentWait
  exact ⟨ha, removeAgentWait_keeps i hw⟩

private theorem rememberRunningAgent_keeps {q : Stepping} {t : Task} (stp : LineStep) (claim : String)
    (ha : MemberAgentsMatch q.s) (hs : q.s.runningAgents.Pairwise StartAgent.OccBefore)
    (hstep : ∀ u ∈ (taskWithId q.s t.id).toList,
      memberStanding u t.«at» = true → stp.agent = (stepAt u t.«at»).1.agent) :
    MemberAgentsMatch (rememberRunningAgent q t stp claim).s ∧
      (rememberRunningAgent q t stp claim).s.runningAgents.Pairwise StartAgent.OccBefore := by
  unfold rememberRunningAgent
  split
  · exact ⟨ha, hs⟩
  · let agent := startIdentity q.s t stp claim
    let occ : AgentOccupant := { task := t.id, place := t.«at», agent := agent.planned,
      claimAgent := agent.claim, childrenHeld := false }
    change MemberAgentsMatch { q.s with runningAgents := put q.s.runningAgents occ StartAgent.byTaskPlace } ∧
      (put q.s.runningAgents occ StartAgent.byTaskPlace).Pairwise StartAgent.OccBefore
    refine ⟨?_, StartAgent.put_pairwise_occ hs occ⟩
    intro o ho u hu hm
    rcases (Rows.EnterExact.mem_put _ _ _).2 o ho with h | rfl
    · exact ha o h u hu hm
    · change (startIdentity q.s t stp claim).planned = _
      rw [StartAgent.startIdentity_planned]
      exact hstep u hu hm

private theorem closeOwed_keeps {q : Stepping} (f : Owed → Bool) (why : String)
    (ha : MemberAgentsMatch q.s) (hw : MemberWaitsUnowed q.s) :
    MemberAgentsMatch (closeOwed q f why).s ∧ MemberWaitsUnowed (closeOwed q f why).s := by
  rw [closeOwed_eq]
  exact ⟨ha, memberWaits_frame hw rfl rfl rfl (fun _ h => h) (fun _ h => (List.mem_filter.mp h).1)⟩

private theorem mootAgentMember_keeps {q : Stepping} (task : String) (place : Int64) (why : Core.Withdrawal)
    (ha : MemberAgentsMatch q.s) (hw : MemberWaitsUnowed q.s) :
    MemberAgentsMatch (mootAgentMember q task place why).s ∧ MemberWaitsUnowed (mootAgentMember q task place why).s := by
  rw [Rows.EnterExact.mootAgentMember_spec]
  exact ⟨ha, memberWaits_frame hw rfl rfl rfl (fun _ h => (List.mem_filter.mp h).1) (fun _ h => h)⟩

private theorem mootAgentTask_keeps {q : Stepping} (task : String) (why : Core.Withdrawal)
    (ha : MemberAgentsMatch q.s) (hw : MemberWaitsUnowed q.s) :
    MemberAgentsMatch (mootAgentTask q task why).s ∧ MemberWaitsUnowed (mootAgentTask q task why).s := by
  rw [Rows.EnterExact.mootAgentTask_spec]
  exact ⟨ha, memberWaits_frame hw rfl rfl rfl (fun _ h => (List.mem_filter.mp h).1) (fun _ h => h)⟩

private theorem waitMember_keeps {q : Stepping} {t : Task} {p : Int64} {stp : LineStep}
    (start : Owe) (since : Core.Time) (ha : MemberAgentsMatch q.s) (hw : MemberWaitsUnowed q.s)
    (hfree : ∀ o ∈ q.s.owed, o.task = t.id → o.place = p → o.role ≠ stp.role) :
    MemberAgentsMatch (waitMember q t p stp start since).s ∧
      MemberWaitsUnowed (waitMember q t p stp start since).s := by
  let b := waitMember q t p stp start since
  obtain ⟨hg, ht, ha'⟩ := HandGroup.waitMember_fields q t p stp start since
  have hrs := HandGroup.waitMember_agents q t p stp start since
  have how := HandGroup.waitMember_owed q t p stp start since
  obtain ⟨_, _, _, w, cmp, -, -, -, -, -, hq, -, -, -, hwt, hwp, hwr, -⟩ :=
    Rows.EnterExact.waitMember_shape q t p stp start since
  refine ⟨memberAgents_frame ha ht (fun _ h => by simpa only [hrs] using h), ?_⟩
  change MemberWaitsUnowed b.s
  intro y hy hv u hu hm o ho hot hop
  have ho' : o ∈ q.s.owed := how ▸ ho
  rw [hq] at hy
  rcases (Rows.EnterExact.mem_put _ _ _).2 y hy with hy | rfl
  · have hv' := (valid_wait_frame ht hg ha' y).symm.trans hv
    have hx : taskWithId b.s y.task = taskWithId q.s y.task := by simp only [taskWithId, ht]
    rw [hx] at hu
    exact hw y (List.mem_filter.mp hy).1 hv' u hu hm o ho' hot hop
  · rw [hwr]
    exact hfree o ho' (hot.trans hwt) (hop.trans hwp)

private theorem owe_keeps {q : Stepping} (kind : EffectKind) (o : Owe) (hw : MemberWaitsUnowed q.s)
    (hf : ∀ w ∈ q.s.agentWaiters, invalidAgentWait q.s w = "" →
      ∀ t ∈ (taskWithId q.s w.task).toList, memberStanding t w.place = true →
        o.task = w.task → o.place = w.place → o.role ≠ w.role) :
    MemberWaitsUnowed (owe q kind o).s := by
  rw [owe_eq]
  intro w hm hv t htask hs z hz hkey hp
  change z ∈ q.s.owed ++ [_] at hz
  rcases List.mem_append.mp hz with hz | hz
  · exact hw w hm hv t htask hs z hz hkey hp
  · obtain rfl := List.mem_singleton.mp hz
    exact hf w hm hv t htask hs hkey hp

private def OweAllowed (s : State) (task : String) (place : Int64) (role : String) : Prop :=
  ∀ w ∈ s.agentWaiters, invalidAgentWait s w = "" →
    ∀ t ∈ (taskWithId s w.task).toList, memberStanding t w.place = true →
      task = w.task → place = w.place → role ≠ w.role

private theorem readyRest_keeps (q : Stepping) (t : Task) (stp : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (fa : Bool) (fd : FailedInput)
    (ha : MemberAgentsMatch q.s) (hw : MemberWaitsUnowed q.s)
    (hs : q.s.runningAgents.Pairwise StartAgent.OccBefore)
    (ht : ∀ u ∈ (taskWithId q.s t.id).toList,
      memberStanding u t.«at» = true → stp.agent = (stepAt u t.«at»).1.agent)
    (hf : OweAllowed q.s t.id t.«at» stp.role) :
    let b := HandGroup.readyRest q t stp claim mb c reason ended fa fd
    MemberAgentsMatch b.s ∧ MemberWaitsUnowed b.s ∧ b.s.runningAgents.Pairwise StartAgent.OccBefore := by
  let entry := max (highestEntry q.s.runs stp.role) (roleEntry q.s.entries stp.role) + 1
  let o : Owe := { (default : Owe) with
    claim, role := stp.role, task := t.id, place := t.«at», phase := stp.phase, entry, movedBack := mb,
    report := c, reason, failed := fd, fromAgentWait := fa, groupReports := q.carry }
  have keep (a : Stepping) (ha : MemberAgentsMatch a.s) (hw : MemberWaitsUnowed a.s)
      (hs : a.s.runningAgents.Pairwise StartAgent.OccBefore)
      (ht : ∀ u ∈ (taskWithId a.s t.id).toList,
        memberStanding u t.«at» = true → stp.agent = (stepAt u t.«at»).1.agent)
      (hf : OweAllowed a.s t.id t.«at» stp.role) :
      let b := tellEnded (rememberRunningAgent (owe a EffectOweTask o) t stp claim) ended
      MemberAgentsMatch b.s ∧ MemberWaitsUnowed b.s ∧ b.s.runningAgents.Pairwise StartAgent.OccBefore := by
    let owed := owe a EffectOweTask o
    have hA : MemberAgentsMatch owed.s := by rw [owe_eq]; exact ha
    have hS : owed.s.runningAgents.Pairwise StartAgent.OccBefore := by rw [owe_eq]; exact hs
    have hT : ∀ u ∈ (taskWithId owed.s t.id).toList,
        memberStanding u t.«at» = true → stp.agent = (stepAt u t.«at»).1.agent := by
      rw [owe_eq]
      exact ht
    have hW := owe_keeps EffectOweTask o hw hf
    obtain ⟨hA', hS'⟩ := rememberRunningAgent_keeps stp claim hA hS hT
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
    (hs : q.s.runningAgents.Pairwise StartAgent.OccBefore)
    (ht : ∀ u ∈ (taskWithId q.s t.id).toList,
      memberStanding u t.«at» = true → stp.agent = (stepAt u t.«at»).1.agent)
    (hf : fa = true → OweAllowed q.s t.id t.«at» stp.role) :
    let b := enterReady q t stp claim mb c reason ended fa fd
    MemberAgentsMatch b.s ∧ MemberWaitsUnowed b.s ∧ b.s.runningAgents.Pairwise StartAgent.OccBefore := by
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
  have hfree : OweAllowed a.s t.id t.«at» stp.role := by
    intro w hm hv u hu hst hkey hplace
    by_cases hfa : fa = true
    · rw [hframe] at hu
      exact hf hfa w (hW w hm) ((valid_wait_frame hT hG hA w).symm.trans hv) u hu hst hkey hplace
    · have hb : fa = false := Bool.eq_false_iff.mpr hfa
      have hm' : w ∈ (HandGroup.readyHead q t stp false).s.agentWaiters := by rwa [hb] at hm
      exact False.elim (HandGroup.readyHead_false_waiters q t stp w hm' ⟨hkey.symm, hplace.symm⟩)
  simp only
  rw [HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ hn]
  change _ (mootOwed a _ _) |>.s ∧ _ ∧ _
    at *
  rw [Workflow.mootOwed_eq]
  refine readyRest_keeps _ t stp claim mb c reason ended fa fd ?_ ?_ ?_ ?_ hfree
  · exact memberAgents_frame ha hT (fun _ ho => hR ▸ ho)
  · exact memberWaits_frame hw hT hG hA hW (fun z hz => hO ▸ (List.mem_filter.mp hz).1)
  · simpa only [hR] using hs
  · intro u hu hm
    exact ht u ((hframe _).symm ▸ hu) hm

private theorem endOverRuns_keeps (q : Stepping) (starting : Option StartPlace)
    (ha : MemberAgentsMatch q.s) (hw : MemberWaitsUnowed q.s) :
    MemberAgentsMatch (endOverRuns q starting).s ∧ MemberWaitsUnowed (endOverRuns q starting).s := by
  obtain ⟨_, _, _, how, _⟩ := endOverRuns_pass q starting
  have hf := SettleRules.runsEnded_endOverRuns q starting
  unfold SettleRules.RunsEnded at hf
  rw [hf] at how ⊢
  exact ⟨ha, memberWaits_frame hw rfl rfl rfl (fun _ h => h) how⟩

private theorem standing_wait_valid {s : State} {w : AgentWaiter} {t : Task}
    (ht : taskWithId s w.task = some t) (hm : memberStanding t w.place = true) :
    invalidAgentWait s w = "" ↔ w.generation = s.generation ∧ WantsWait s t w := by
  rw [← staleWait_eq]
  unfold staleWait
  by_cases hg : w.generation = s.generation
  · simp [hg, ht, hm, Core.NoLongerWanted]
  · simp [hg, Core.RunEnd]

private theorem remove_unique_wait {q : Stepping} {i : Nat} (hi : i < q.s.agentWaiters.length)
    (P : AgentWaiter → Prop)
    (hkeys : q.s.agentWaiters.Pairwise (fun a b =>
      P a → P b → ¬ (a.task = b.task ∧ a.place = b.place ∧ a.role = b.role)))
    (hsel : P q.s.agentWaiters[i]) :
    ∀ w ∈ (removeAgentWait q i).s.agentWaiters, P w →
      ¬ (w.task = q.s.agentWaiters[i].task ∧ w.place = q.s.agentWaiters[i].place ∧
        w.role = q.s.agentWaiters[i].role) := by
  intro w hw hp hk
  change w ∈ q.s.agentWaiters.take i ++ q.s.agentWaiters.drop (i + 1) at hw
  rw [← List.eraseIdx_eq_take_drop_succ, List.mem_eraseIdx_iff_getElem] at hw
  obtain ⟨j, hj, hji, rfl⟩ := hw
  have hrel := List.pairwise_iff_getElem.mp hkeys
  rcases Nat.lt_or_gt_of_ne hji with h | h
  · exact hrel _ _ hj hi h hp hsel hk
  · exact hrel _ _ hi hj h hsel hp ⟨hk.1.symm, hk.2.1.symm, hk.2.2.symm⟩

namespace DuplicateMemberWait

private def tester : LineStep :=
  { (default : LineStep) with role := Tester, phase := Testing, claim := "I/tester", agent := "tester" }

private def reviewer (joined : Bool) : LineStep :=
  { (default : LineStep) with role := Reviewer, phase := Reviewing, claim := "I/reviewer", agent := "reviewer",
    together := joined }

private def waiting (joined : Bool) : Task :=
  { (default : Task) with id := "t", «at» := 1, line := [tester, reviewer joined], state := TaskRunning,
    wait := if joined then "" else WaitAgent }

private def waiter (episode : Core.EffectID) : AgentWaiter :=
  { generation := 1, task := "t", place := 1, role := Tester, claim := "I/tester", agent := "tester",
    claimAgent := "I/tester", since := 1, episode, childrenHeld := false,
    start := { (default : Owe) with task := "t", place := 1, role := Tester, claim := "I/tester", phase := Testing } }

private def beforePoint (joined duplicate : Bool) : State :=
  { (default : State) with issue := "I", generation := 1, tasks := [waiting joined], runningAgentsKnown := true,
    agentWaiters := if duplicate then [waiter 1, waiter 2] else [waiter 1], lastEffect := 2 }

private def point : Event := NewWorkPoint 2 "start" "I/t/1/tester/agent-wait" 1

private def input : State := beforePoint true true

/-- A work point names only one episode. The second wait at its key stays valid after the first one owes the start. -/
theorem duplicate_member_wait_refutes :
    MemberAgentsMatch input ∧ MemberWaitsUnowed input ∧
    (input.tasks.map (·.id)).Nodup ∧ input.runningAgents.isEmpty = true ∧
    (∀ w ∈ input.agentWaiters, 0 < w.episode ∧ w.episode ≤ input.lastEffect ∧ invalidAgentWait input w = "") ∧
    0 ≤ input.lastEffect ∧ (∀ f ∈ (step input point).2, 0 < f.id) ∧
    ((step input point).1.agentWaiters.map (·.episode)) = [2] ∧
    ((step input point).1.owed.map (·.place)) = [1] ∧ ¬ MemberWaitsUnowed (step input point).1 := by
  decide +kernel

/-- With one wait at the key the same release leaves none; without a join the selected wait still starts. -/
theorem duplicate_member_wait_control :
    MemberWaitsUnowed (step (beforePoint true false) point).1 ∧
    (step (beforePoint true false) point).1.agentWaiters.isEmpty = true ∧
    (step (beforePoint true false) point).1.owed.map (·.place) = [1] ∧
    MemberWaitsUnowed (step (beforePoint false true) point).1 ∧
    (step (beforePoint false true) point).1.owed.map (·.place) = [1] := by
  decide +kernel

#print axioms duplicate_member_wait_refutes
#print axioms duplicate_member_wait_control

private def mixedWaits (joined : Bool) : State :=
  let head := { waiting joined with wait := WaitAgent }
  let tail : AgentWaiter := {
    waiter 2 with place := 2, role := Reviewer, claim := "I/reviewer", agent := "reviewer", claimAgent := "I/reviewer",
    start := { (waiter 2).start with place := 2, role := Reviewer, claim := "I/reviewer", phase := Reviewing } }
  { beforePoint joined true with tasks := [head], agentWaiters := [waiter 1, tail],
    runningAgents := [{ (default : AgentOccupant) with task := "t", place := 2, agent := "obsolete" }],
    owed := [{ (default : Owed) with task := "t", place := 2, role := Reviewer, claim := "I/reviewer", effect := 2 }] }

/-- Releasing an ordinary wait at a group's head makes the rest of the group stand without entering it. -/
theorem ordinary_wait_at_group_refutes :
    MemberAgentsMatch (mixedWaits true) ∧ MemberWaitsUnowed (mixedWaits true) ∧
    ((mixedWaits true).agentWaiters.map (·.place)).Nodup ∧
    (∀ w ∈ (mixedWaits true).agentWaiters, 0 < w.episode ∧ w.episode ≤ (mixedWaits true).lastEffect) ∧
    (∀ f ∈ (step (mixedWaits true) point).2, 0 < f.id) ∧
    invalidAgentWait (mixedWaits true) ((mixedWaits true).agentWaiters.getD 1 default) ≠ "" ∧
    ¬ MemberAgentsMatch (step (mixedWaits true) point).1 ∧
    ¬ MemberWaitsUnowed (step (mixedWaits true) point).1 := by
  decide +kernel

theorem ordinary_wait_at_group_control :
    MemberAgentsMatch (step (mixedWaits false) point).1 ∧
    MemberWaitsUnowed (step (mixedWaits false) point).1 ∧
    (step (mixedWaits false) point).1.owed.map (·.place) = [2, 1] := by
  decide +kernel

#print axioms ordinary_wait_at_group_refutes
#print axioms ordinary_wait_at_group_control

end DuplicateMemberWait

end Workflow.HeldRelease
