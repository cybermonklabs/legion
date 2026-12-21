import Cores.Workflow.AgentWaitRules
import Cores.Workflow.HandGroupFacts
import Cores.Workflow.SettleRules
import Cores.Workflow.StartAgentExclusive
set_option maxErrors 100000

namespace Workflow.HeldRelease

private theorem valid_wait_frame {a b : State} (ht : b.tasks = a.tasks)
    (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect) (w : AgentWaiter) :
    invalidAgentWait b w = invalidAgentWait a w := by
  have frame (s : State) : invalidAgentWait s w =
      invalidAgentWait { (default : State) with
        tasks := s.tasks, generation := s.generation, ownArchitect := s.ownArchitect } w := rfl
  rw [frame b, frame a, ht, hg, ho]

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
    let occ : AgentOccupant := {
      task := t.id, place := t.«at», agent := agent.planned, claimAgent := agent.claim, childrenHeld := false }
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

private theorem runsFreeAt_oweAllowed {s : State} {id : String} {p : Int64} (r : String)
    (h : runsFreeAt s id p = true) : OweAllowed s id p r := by
  intro w hw hv _ _ _ htask hplace
  have hready := List.any_eq_true.mpr (l := s.agentWaiters) (p := fun z =>
    z.task == id && z.place == p && invalidAgentWait s z == "") ⟨w, hw, by simp [← htask, ← hplace, hv]⟩
  simp [runsFreeAt, hready] at h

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
      change w ∈ (HandGroup.readyHead q t stp fa).s.agentWaiters at hm
      have hm' : w ∈ (HandGroup.readyHead q t stp false).s.agentWaiters := by simpa only [hb] using hm
      exact False.elim (HandGroup.readyHead_false_waiters q t stp w hm' ⟨hkey.symm, hplace.symm⟩)
  simp only
  rw [HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ hn]
  rw [Workflow.mootOwed_eq]
  refine readyRest_keeps _ t stp claim mb c reason ended fa fd ?_ ?_ ?_ ?_ hfree
  · exact memberAgents_frame ha hT (fun _ ho => by simpa only [hR] using ho)
  · exact memberWaits_frame hw hT hG hA hW (fun z hz => by simpa only [hO] using (List.mem_filter.mp hz).1)
  · simpa only [hR] using hs
  · intro u hu hm
    exact ht u (by simpa only [hframe] using hu) hm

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

private def validMemberWait (s : State) (w : AgentWaiter) : Bool :=
  invalidAgentWait s w == "" && (taskWithId s w.task).any (fun t => memberStanding t w.place)

private def SameWaitKey (a b : AgentWaiter) : Prop :=
  a.task = b.task ∧ a.place = b.place ∧ a.role = b.role

private theorem pairwise_filter_iff {α : Type} (p : α → Bool) (R : α → α → Prop) (xs : List α) :
    (xs.filter p).Pairwise R ↔ xs.Pairwise (fun a b => p a = true → p b = true → R a b) := by
  induction xs with
  | nil => simp
  | cons a as ih =>
    cases hp : p a
    · simp [List.filter_cons, hp, List.pairwise_cons, ih]
    · simp only [List.filter_cons, hp, ↓reduceIte, List.pairwise_cons, ih]
      constructor
      · rintro ⟨ha, hs⟩
        exact ⟨fun b hb _ hpb => ha b (List.mem_filter.mpr ⟨hb, hpb⟩), hs⟩
      · rintro ⟨ha, hs⟩
        exact ⟨fun b hb => ha b (List.mem_filter.mp hb).1 rfl (List.mem_filter.mp hb).2, hs⟩

private theorem memberWaitsUnique_iff (s : State) :
    MemberWaitsUnique s ↔ s.agentWaiters.Pairwise (fun a b =>
      validMemberWait s a = true → validMemberWait s b = true → ¬ SameWaitKey a b) :=
  pairwise_filter_iff (validMemberWait s) (fun a b => ¬ SameWaitKey a b) s.agentWaiters

private theorem memberWaitsUnique_frame {a b : State} (h : MemberWaitsUnique a)
    (ht : b.tasks = a.tasks) (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (hw : b.agentWaiters.Sublist a.agentWaiters) : MemberWaitsUnique b := by
  have hf (w : AgentWaiter) : validMemberWait b w = validMemberWait a w := by
    simp only [validMemberWait, valid_wait_frame ht hg ho, taskWithId, ht]
  apply (memberWaitsUnique_iff b).mpr
  refine (((memberWaitsUnique_iff a).mp h).sublist hw).imp ?_
  intro x y hxy hx hy
  exact hxy (by simpa only [hf] using hx) (by simpa only [hf] using hy)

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
      stepAt u p = stepAt t p ∧ claimOf b u p = claimOf a t p

private theorem MemberReads.valid {a b : State} (h : MemberReads a b) {w : AgentWaiter} {t : Task}
    (ht : taskWithId b w.task = some t) (hs : memberStanding t w.place = true)
    (hv : invalidAgentWait b w = "") :
    ∃ u, taskWithId a w.task = some u ∧ memberStanding u w.place = true ∧ invalidAgentWait a w = "" := by
  obtain ⟨u, hu, hst, hp, hc⟩ := h.old ht hs
  obtain ⟨hg, hr⟩ := (standing_wait_valid ht hs).mp hv
  exact ⟨u, hu, hst, (standing_wait_valid hu hst).mpr
    ⟨hg.trans h.generation, by simpa only [WantsWait, hp, hc] using hr⟩⟩

private theorem MemberReads.waitKey {a b : State} (h : MemberReads a b) {w : AgentWaiter}
    (hw : validMemberWait b w = true) : validMemberWait a w = true := by
  obtain ⟨hv, hm⟩ := Bool.and_eq_true.mp hw
  have ht : ∃ t, taskWithId b w.task = some t ∧ memberStanding t w.place = true := by
    cases he : taskWithId b w.task with
    | none => simp [he] at hm
    | some t => exact ⟨t, rfl, by simpa only [he, Option.any_some] using hm⟩
  obtain ⟨t, ht, hs⟩ := ht
  obtain ⟨u, hu, hst, hval⟩ := h.valid ht hs (beq_iff_eq.mp hv)
  simp [validMemberWait, hu, hst, hval]

private theorem MemberReads.keeps {a b : State} (h : MemberReads a b)
    (ha : MemberAgentsMatch a) (hw : MemberWaitsUnowed a) (hu : MemberWaitsUnique a)
    (hr : ∀ x ∈ b.runningAgents, x ∈ a.runningAgents)
    (hs : b.agentWaiters.Sublist a.agentWaiters) (hos : ∀ o ∈ b.owed, o ∈ a.owed) :
    MemberAgentsMatch b ∧ MemberWaitsUnowed b ∧ MemberWaitsUnique b := by
  refine ⟨?_, ?_, (memberWaitsUnique_iff b).mpr ?_⟩
  · intro o ho u hlook hm
    obtain ⟨t, ht, hst, hstep, _⟩ := h.old (lookup_of_mem hlook) hm
    rw [hstep]
    exact ha o (hr o ho) t (by simp [ht]) hst
  · intro w hm hv t hlook hst o ho hk hp
    obtain ⟨u, hu, hst, hv⟩ := h.valid (lookup_of_mem hlook) hst hv
    exact hw w (hs.subset hm) hv u (by simp [hu]) hst o (hos o ho) hk hp
  · refine (((memberWaitsUnique_iff a).mp hu).sublist hs).imp ?_
    intro x y hxy hx hy
    exact hxy (h.waitKey hx) (h.waitKey hy)

private theorem put_pairwise_fresh {α : Type} [Inhabited α] {R : α → α → Prop} {xs : List α}
    {v : α} (cmp : α → α → Ordering) (h : xs.Pairwise R)
    (hv : ∀ w ∈ xs, R w v ∧ R v w) : (put xs v cmp).Pairwise R := by
  unfold put
  rcases binarySearchFunc xs v cmp with ⟨i, found⟩
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte]
    have hp : (xs.take i ++ xs.drop i).Pairwise R := by simpa only [List.take_append_drop] using h
    obtain ⟨ht, hd, htd⟩ := List.pairwise_append.mp hp
    rw [List.pairwise_append, List.pairwise_cons]
    refine ⟨ht, ⟨fun a ha => (hv a (List.mem_of_mem_drop ha)).2, hd⟩, ?_⟩
    intro a ha b hb
    rcases List.mem_cons.mp hb with rfl | hb
    · exact (hv a (List.mem_of_mem_take ha)).1
    · exact htd a ha b hb
  · simp only [↓reduceIte]
    rw [List.pairwise_iff_getElem]
    intro j k hj hk hjk
    simp only [List.length_set] at hj hk
    rw [List.getElem_set, List.getElem_set]
    split <;> split
    · omega
    · exact (hv _ (List.getElem_mem hk)).2
    · exact (hv _ (List.getElem_mem hj)).1
    · exact List.pairwise_iff_getElem.mp h j k hj hk hjk

private theorem waitMember_keeps_unique {q : Stepping} (t : Task) (p : Int64) (stp : LineStep)
    (start : Owe) (since : Core.Time) (hu : MemberWaitsUnique q.s) :
    MemberWaitsUnique (waitMember q t p stp start since).s := by
  let b := waitMember q t p stp start since
  obtain ⟨hg, ht, ho⟩ := HandGroup.waitMember_fields q t p stp start since
  obtain ⟨_, _, _, w, cmp, -, -, -, -, -, hq, -, -, -, hwt, hwp, _, -⟩ :=
    Rows.EnterExact.waitMember_shape q t p stp start since
  have hf (v : AgentWaiter) : validMemberWait b.s v = validMemberWait q.s v := by
    simp only [validMemberWait, valid_wait_frame ht hg ho, taskWithId, ht]
  apply (memberWaitsUnique_iff b.s).mpr
  simp only [hf]
  rw [hq]
  apply put_pairwise_fresh cmp (((memberWaitsUnique_iff q.s).mp hu).filter _)
  intro v hv
  have hnot := (List.mem_filter.mp hv).2
  constructor
  · intro _ _ hk
    simpa [SameWaitKey, hk.1.trans hwt, hk.2.1.trans hwp] using hnot
  · intro _ _ hk
    simpa [SameWaitKey, hk.1.symm.trans hwt, hk.2.1.symm.trans hwp] using hnot

private theorem setAgentWaitFailure_keeps (q : Stepping) (ep : Core.EffectID) (f : FailedInput)
    (ha : MemberAgentsMatch q.s) (hw : MemberWaitsUnowed q.s)
    (hu : MemberWaitsUnique q.s) (hn : NoGroupedTaskAgentWait q.s) :
    let b := (setAgentWaitFailure q ep f).s
    MemberAgentsMatch b ∧ MemberWaitsUnowed b ∧ MemberWaitsUnique b ∧ NoGroupedTaskAgentWait b := by
  rcases Rows.EnterExact.setAgentWaitFailure_cases q ep f with ⟨_, he⟩ | ⟨j, hj, _, he⟩
  · simp only [he]
    exact ⟨ha, hw, hu, hn⟩
  · simp only [he]
    refine ⟨ha, ?_, ?_, hn⟩
    · intro w hm hv t hlook hs o ho hk hp
      rcases List.mem_or_eq_of_mem_set hm with hm | rfl
      · exact hw w hm hv t hlook hs o ho hk hp
      · exact hw q.s.agentWaiters[j] (List.getElem_mem hj) hv t hlook hs o ho hk hp
    · rw [memberWaitsUnique_iff, List.pairwise_iff_getElem]
      intro k l hk hl hkl
      simp only [List.length_set] at hk hl
      have hpair := List.pairwise_iff_getElem.mp ((memberWaitsUnique_iff q.s).mp hu) k l hk hl hkl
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

private theorem startMemberWait_keeps (q : Stepping) (ti i : Nat)
    (hi : i < q.s.agentWaiters.length) (ha : MemberAgentsMatch q.s)
    (hw : MemberWaitsUnowed q.s) (hu : MemberWaitsUnique q.s)
    (hn : NoGroupedTaskAgentWait q.s) (hs : q.s.runningAgents.Pairwise StartAgent.OccBefore)
    (hlookup : taskWithId q.s q.s.agentWaiters[i].task = some (q.s.tasks.getD ti default))
    (hm : memberStanding (q.s.tasks.getD ti default) q.s.agentWaiters[i].place = true)
    (hv : invalidAgentWait q.s q.s.agentWaiters[i] = "") :
    let b := (startMemberWait q ti i).s
    MemberAgentsMatch b ∧ MemberWaitsUnowed b ∧ MemberWaitsUnique b ∧ NoGroupedTaskAgentWait b ∧
      b.runningAgents.Pairwise StartAgent.OccBefore ∧ b.tasks = q.s.tasks := by
  let w := q.s.agentWaiters[i]
  let t := q.s.tasks.getD ti default
  let stp := (stepAt t w.place).1
  let c : Core.Close := {
    kind := "start", subject := agentWaitSubject q.s.issue w, episode := w.episode, outcome := Core.Started }
  let afterClose := removeAgentWait (emit q { (default : Effect) with kind := EffectClose, close := c }).2 i
  let a := { afterClose with carry := w.start.groupReports }
  let b := enterReady a (memberView t w.place) stp w.claim w.start.movedBack w.start.report w.start.reason
    default true w.start.failed
  have hid : t.id = w.task := by
    have ht := hlookup
    unfold taskWithId at ht
    exact beq_iff_eq.mp (List.find?_some ht)
  have hr : stp.role = w.role := ((standing_wait_valid hlookup hm).mp hv).2.2.1
  have hg := (C5Frames.memberStanding_parts hm).2.2
  have hsp := mem_groupOf_isStepPlace (C5Frames.isStepPlace_of_grouped hg.1) hg.2
  have hnmerge := (isStepPlace_eq_true hsp).2.2
  have hsel : validMemberWait q.s w = true := by simp [validMemberWait, hv, hlookup, hm, w]
  have hkey := remove_unique_wait (q := q) hi (fun u => validMemberWait q.s u = true)
    ((memberWaitsUnique_iff q.s).mp hu) hsel
  have hfree : OweAllowed a.s t.id w.place stp.role := by
    intro u hu' hv' v hlook' hm' ht' hp' hr'
    change v ∈ (taskWithId q.s u.task).toList at hlook'
    change invalidAgentWait q.s u = "" at hv'
    cases hfind : taskWithId q.s u.task with
    | none => simp [hfind] at hlook'
    | some task =>
      have he : v = task := by simpa [hfind] using hlook'
      subst v
      have hvalid : validMemberWait q.s u = true := by simp [validMemberWait, hv', hfind, hm']
      exact hkey u hu' hvalid ⟨ht'.symm.trans hid, hp'.symm, hr'.symm.trans hr⟩
  have hstep (u : Task) (hlu : u ∈ (taskWithId a.s t.id).toList)
      (_ : memberStanding u w.place = true) : stp.agent = (stepAt u w.place).1.agent := by
    change u ∈ (taskWithId q.s t.id).toList at hlu
    rw [hid, hlookup] at hlu
    have he : u = t := by simpa using hlu
    subst u
    rfl
  have hwa : MemberWaitsUnowed a.s := removeAgentWait_keeps (q := (emit q _).2) i hw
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
  have hu' := memberWaitsUnique_frame hu hb' hfield.1 hfield.2 hsub
  have hn' : NoGroupedTaskAgentWait b.s := by
    unfold NoGroupedTaskAgentWait at hn ⊢
    rw [hb']
    exact hn
  have h : MemberAgentsMatch b.s ∧ MemberWaitsUnowed b.s ∧ MemberWaitsUnique b.s ∧ NoGroupedTaskAgentWait b.s ∧
      b.s.runningAgents.Pairwise StartAgent.OccBefore ∧ b.s.tasks = q.s.tasks :=
    ⟨ha', hw', hu', hn', hs', hb'⟩
  simpa only [startMemberWait, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some,
    w, t, stp, c, afterClose, a, b] using h

structure MemberInv (s : State) : Prop where
  agents : MemberAgentsMatch s
  unowed : MemberWaitsUnowed s
  unique : MemberWaitsUnique s
  taskWait : NoGroupedTaskAgentWait s
  order : s.runningAgents.Pairwise StartAgent.OccBefore

theorem startFromMember_keeps {q : Stepping} {i : Nat} {out : State} {effs : List Effect}
    (hr : StartReady q.s i) (hm : memberStanding
      (q.s.tasks.getD (taskIndex q.s.tasks (q.s.agentWaiters.getD i default).task).1 default)
      (q.s.agentWaiters.getD i default).place = true)
    (h : StartFromMember q i out effs) (hI : MemberInv q.s) : MemberInv out := by
  let ti := (taskIndex q.s.tasks (q.s.agentWaiters.getD i default).task).1
  have iLt : i < q.s.agentWaiters.length := by
    by_contra hi
    have h := hr.1
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)] at h
    exact h rfl
  have hv : invalidAgentWait q.s (q.s.agentWaiters.getD i default) = "" :=
    (staleWait_eq _ _).symm.trans hr.2.2.1
  have ht : taskWithId q.s (q.s.agentWaiters.getD i default).task = some (q.s.tasks.getD ti default) := by
    rw [taskWithId_eq, invalidAgentWait_found hv, if_pos rfl]
  obtain ⟨_, _, hg, hp⟩ := C5Frames.memberStanding_parts hm
  have hn := (isStepPlace_eq_true (mem_groupOf_isStepPlace (C5Frames.isStepPlace_of_grouped hg) hp)).2.2
  have hn' : (((stepAt (q.s.tasks.getD ti default) (q.s.agentWaiters.getD i default).place).1.phase) ==
      Merging) = false := by simpa using hn
  have hactual := startsMember q i
  unfold StartFromMember at h hactual
  dsimp only at h hactual
  have he := (h.2.2 (by rw [hn']; rfl) (by rw [hn']; rfl)).1
  have ha := (hactual.2.2 (by rw [hn']; rfl) (by rw [hn']; rfl)).1
  rw [he.trans ha.symm]
  have hget : q.s.agentWaiters.getD i default = q.s.agentWaiters[i] := by
    simp [List.getD_eq_getElem?_getD, iLt]
  rw [hget] at ht hm hv
  obtain ⟨hA, hW, hU, hN, hS, _⟩ :=
    startMemberWait_keeps q ti i iLt hI.agents hI.unowed hI.unique hI.taskWait hI.order ht hm hv
  exact ⟨hA, hW, hU, hN, hS⟩

private theorem replace_ungrouped_keeps {a b : State} {x : String} {X : Task}
    (hI : MemberInv a) (hf : (taskIndex a.tasks x).2 = true) (hX : X.id = x)
    (ht : b.tasks = a.tasks.set (taskIndex a.tasks x).1 X) (hg : grouped X = false)
    (hgen : b.generation = a.generation) (harch : b.ownArchitect = a.ownArchitect)
    (hws : (b.agentWaiters.filter fun w => w.task != x).Sublist a.agentWaiters)
    (hra : ∀ o ∈ b.runningAgents, o ∈ a.runningAgents ∨ o.task = x)
    (hos : ∀ o ∈ b.owed, o ∈ a.owed ∨ o.task = x)
    (hs : b.runningAgents.Pairwise StartAgent.OccBefore) : MemberInv b := by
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
    · exact ⟨U, (hother id hx).symm.trans hu, hst, rfl, by simp [claimOf, harch]⟩
  have hNo (w : AgentWaiter) (hp : validMemberWait b w = true) : w.task ≠ x := by
    intro he
    simp [validMemberWait, he, hself, hn] at hp
  have hUniq : MemberWaitsUnique b := by
    have hfilt : b.agentWaiters.filter (validMemberWait b) =
        (b.agentWaiters.filter fun w => w.task != x).filter (validMemberWait b) := by
      rw [List.filter_filter]
      apply List.filter_congr
      intro w _
      cases hval : validMemberWait b w
      · simp [hval]
      · simp [hval, hNo w hval]
    change (b.agentWaiters.filter (validMemberWait b)).Pairwise (fun a b => ¬ SameWaitKey a b)
    rw [hfilt, pairwise_filter_iff]
    refine (((memberWaitsUnique_iff a).mp hI.unique).sublist hws).imp ?_
    intro u v huv hu hv
    exact huv (hread.waitKey hu) (hread.waitKey hv)
  refine ⟨?_, ?_, hUniq, ?_, hs⟩
  · intro o ho T hlook hst
    rcases hra o ho with ho | hx
    · obtain ⟨U, hu, hst, hstp, _⟩ := hread.old (lookup_of_mem hlook) hst
      rw [hstp]
      exact hI.agents o ho U (by simp [hu]) hst
    · rw [hx, hself] at hlook
      have he : T = X := by simpa using hlook
      subst T
      simp [hn] at hst
  · intro w hwm hv T hlook hst o ho hk hp
    rcases hos o ho with ho | hx
    · obtain ⟨U, hu, hst, hv⟩ := hread.valid (lookup_of_mem hlook) hst hv
      have hne : w.task ≠ x := by
        intro he
        rw [he, hself] at hlook
        have hT : T = X := by simpa using hlook
        subst T
        simp [hn] at hst
      exact hI.unowed w (hws.subset (List.mem_filter.mpr ⟨hwm, by simpa using hne⟩)) hv U
        (by simp [hu]) hst o ho hk hp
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
    (hs : s.runningAgents.Pairwise StartAgent.OccBefore) :
    (startedAgents s t stp claim).Pairwise StartAgent.OccBefore ∧
      ∀ o ∈ startedAgents s t stp claim, o ∈ s.runningAgents ∨ o.task = t.id := by
  unfold startedAgents
  split
  · exact ⟨StartAgent.put_pairwise_occ hs _, fun o ho =>
      ((Rows.EnterExact.mem_put _ _ _).2 o ho).imp id (fun h => congrArg AgentOccupant.task h)⟩
  · exact ⟨hs, fun _ h => Or.inl h⟩

private theorem heldRetroAgents_adds (s : State) (t : Task)
    (hs : s.runningAgents.Pairwise StartAgent.OccBefore) :
    (heldRetroAgents s t).Pairwise StartAgent.OccBefore ∧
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
  have hg' : grouped waiting = false := by unfold waiting; split <;> exact hg
  have hi' : waiting.id = w.task := by unfold waiting; split <;> exact hid
  have hsub : (q.s.agentWaiters.take i ++ q.s.agentWaiters.drop (i + 1)).Sublist q.s.agentWaiters := by
    rw [← List.eraseIdx_eq_take_drop_succ]
    exact List.eraseIdx_sublist _ _
  unfold StartFromOwn at h
  dsimp only at h
  by_cases hheld : held.2 = true
  · rw [(h.1 hheld).1]
    obtain ⟨hord, hA⟩ := heldRetroAgents_adds q.s t hI.order
    exact replace_ungrouped_keeps hI hfound hid rfl hg rfl rfl (List.filter_sublist.trans hsub)
      (fun o ho => (hA o ho).imp id (fun h => h.trans hid)) (fun _ ho => Or.inl ho) hord
  · have hheld' : held.2 = false := Bool.eq_false_iff.mpr hheld
    by_cases htake : take = true
    · rw [(h.2.1 hheld' htake).1]
      exact replace_ungrouped_keeps hI hfound hi' rfl hg' rfl rfl (List.filter_sublist.trans hsub)
        (fun _ ho => Or.inl ho) (fun _ ho => Or.inl (List.mem_filter.mp ho).1) hI.order
    · have htake' : take = false := Bool.eq_false_iff.mpr htake
      by_cases hbase : base = true
      · rw [(h.2.2.1 hheld' htake' hbase).1]
        exact replace_ungrouped_keeps hI hfound hi' rfl hg' rfl rfl (List.filter_sublist.trans hsub)
          (fun _ ho => Or.inl ho) (fun _ ho => Or.inl (List.mem_filter.mp ho).1) hI.order
      · have hbase' : base = false := Bool.eq_false_iff.mpr hbase
        rw [(h.2.2.2 hheld' htake' hbase').1]
        obtain ⟨hord, hA⟩ := startedAgents_adds q.s t stp w.claim hI.order
        refine replace_ungrouped_keeps hI hfound hi' rfl hg' rfl rfl (List.filter_sublist.trans hsub)
          (fun o ho => (hA o ho).imp id (fun h => h.trans hid)) ?_ hord
        intro o ho
        rcases List.mem_append.mp ho with ho | ho
        · exact Or.inl (List.mem_filter.mp ho).1
        · obtain rfl := List.mem_singleton.mp ho
          exact Or.inr hid

private theorem startPass_keeps {point : Option WorkPoint} :
    ∀ n i q out, StartPass point n i q out → MemberInv q.s → MemberInv out.s
  | 0, _, _, _, he, hI => he ▸ hI
  | n + 1, i, q, out, hp, hI => by
    by_cases hr : StartReady q.s i ∧ Names point q.s i
    · obtain ⟨b, effs, h, hp'⟩ := hp.1 hr
      refine startPass_keeps n i _ out hp' ?_
      cases hm : memberStanding (q.s.tasks.getD (taskIndex q.s.tasks (q.s.agentWaiters.getD i default).task).1 default)
          (q.s.agentWaiters.getD i default).place
      · exact startFromOwn_keeps hr.1 hm (h.1 hm) hI
      · exact startFromMember_keeps hr.1 hm (h.2 hm) hI
    · exact startPass_keeps n (i + 1) q out (hp.2 hr) hI

theorem reconciled_keeps (s : State) (at_ : Core.Time) (h : MemberInv s) :
    MemberInv (reconciled s at_).s := by
  have hsub : (reconciled s at_).s.agentWaiters.Sublist s.agentWaiters := List.filter_sublist
  exact ⟨h.agents, memberWaits_frame h.unowed rfl rfl rfl hsub.subset (fun _ ho => ho),
    memberWaitsUnique_frame h.unique rfl rfl rfl hsub, h.taskWait, h.order⟩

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
    memberWaitsUnique_frame h.unique ht hg hc hw, by unfold NoGroupedTaskAgentWait; rw [ht]; exact h.taskWait,
    h.order.sublist hr⟩

private theorem MemberInv.tellEnded {q : Stepping} (h : MemberInv q.s) (n : Notice) :
    MemberInv (tellEnded q n).s := by
  rw [tellEnded_spec]
  exact h.frame rfl rfl rfl (List.Sublist.refl _) (List.Sublist.refl _) (fun _ ho => ho)

private theorem MemberInv.mootOwed {q : Stepping} (h : MemberInv q.s) (m : Owed → Bool) (why : Core.Withdrawal) :
    MemberInv (mootOwed q m why).s := by
  rw [Workflow.mootOwed_eq]
  exact h.frame rfl rfl rfl (List.Sublist.refl _) (List.Sublist.refl _) (fun _ ho => (List.mem_filter.mp ho).1)

private theorem MemberInv.mootAgentTask {q : Stepping} (h : MemberInv q.s) (x : String) (why : Core.Withdrawal) :
    MemberInv (mootAgentTask q x why).s := by
  rw [Rows.EnterExact.mootAgentTask_spec]
  exact h.frame rfl rfl rfl (List.Sublist.refl _) List.filter_sublist (fun _ ho => ho)

private theorem MemberInv.removeAgentWait {q : Stepping} (h : MemberInv q.s) (i : Nat) :
    MemberInv (removeAgentWait q i).s := by
  have hs : (removeAgentWait q i).s.agentWaiters.Sublist q.s.agentWaiters := by
    unfold removeAgentWait
    rw [← List.eraseIdx_eq_take_drop_succ]
    exact List.eraseIdx_sublist _ _
  exact h.frame rfl rfl rfl (List.Sublist.refl _) hs (fun _ ho => ho)

private theorem MemberInv.forgetRunningAgent {q : Stepping} (h : MemberInv q.s) (x : String) :
    MemberInv (forgetRunningAgent q x).s := by
  unfold forgetRunningAgent
  split
  · exact h
  · exact h.frame rfl rfl rfl List.filter_sublist (List.Sublist.refl _) (fun _ ho => ho)

private theorem MemberInv.forgetMember {q : Stepping} (h : MemberInv q.s) (x : String) (p : Int64) :
    MemberInv (forgetMember q x p).s := by
  unfold forgetMember
  split
  · exact h
  · exact h.frame rfl rfl rfl List.filter_sublist (List.Sublist.refl _) (fun _ ho => ho)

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
    (hf : fa = true → OweAllowed q.s t.id t.«at» stp.role) :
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
    all_goals exact ⟨rfl, rfl⟩
  exact ⟨ha, hw, memberWaitsUnique_frame h.unique hT hfields.1 hfields.2 hSub,
    by unfold NoGroupedTaskAgentWait; rw [hT]; exact h.taskWait, hs⟩

theorem enterMember_keeps_members (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff)
    (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput) (h : MemberInv q.s)
    (ht : taskWithId q.s t.id = some t) (hp : isStepPlace t p = true)
    (hf : fa = true → OweAllowed q.s t.id p (stepAt t p).1.role) :
    MemberInv (enterMember q t p mb c reason told fa fd).s := by
  rw [Rows.EnterExact.enterMember_cases]
  split
  · exact MemberInv.tellEnded h _
  · split
    · unfold Rows.EnterExact.memberBusyBlock
      let m := fun o : Owed => o.task == t.id && o.place == p && o.role == (stepAt t p).1.role
      let rows := Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1
      let a := mootOwed rows m Core.EntrySuperseded
      obtain ⟨r, hr⟩ := Rows.EnterExact.rowsIf_eq q (memberView t p) (stepAt t p).1
      have hrows : MemberInv rows.s := by unfold rows; rw [hr]; exact h
      have ha := hrows.mootOwed m Core.EntrySuperseded
      have hfree : ∀ o ∈ a.s.owed, o.task = t.id → o.place = p → o.role ≠ (stepAt t p).1.role := by
        intro o ho ht hp hr
        unfold a at ho
        rw [Workflow.mootOwed_eq] at ho
        have hno := (List.mem_filter.mp ho).2
        simp [m, ht, hp, hr] at hno
      let b := waitMember a t p (stepAt t p).1 (Rows.EnterExact.memberWaitOwe q t p mb c reason fd a.carry) a.«at»
      obtain ⟨hb1, hb2⟩ := waitMember_keeps (q := a) _ _ ha.agents ha.unowed hfree
      have hB : MemberInv b.s :=
        ⟨hb1, hb2, waitMember_keeps_unique _ _ _ _ _ ha.unique,
          by unfold NoGroupedTaskAgentWait; rw [(HandGroup.waitMember_fields _ _ _ _ _ _).2.1]; exact ha.taskWait,
          by rw [HandGroup.waitMember_agents]; exact ha.order⟩
      exact hB.tellEnded told
    · refine enterReady_keeps_members _ _ _ _ _ _ _ _ _ _ (isStepPlace_eq_true hp).2.2 h ?_ hf
      intro u hu _
      change u ∈ (taskWithId q.s t.id).toList at hu
      rw [ht] at hu
      have he : u = t := by simpa using hu
      subst u
      rfl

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
      (enterMember_keeps_members _ _ _ _ _ _ _ _ _ h ht hp (by decide)) hread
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
      rw [hs', Bool.false_eq_true, if_false]
      let a := enterMember q t p start.movedBack start.report start.reason default true start.failed
      have hf : taskWithId q.s t.id = some t := by
        rw [taskWithId_eq, C5Frames.taskIndex_nodup hd hi]
        rfl
      have hfree : OweAllowed q.s t.id p (stepAt t p).1.role := by
        intro w hw _ _ _ _ hkey hplace
        have he := howned p List.mem_cons_self w hw hkey.symm hplace.symm
        exact (hs (HandGroup.memberStarted_of_wait hw hkey.symm hplace.symm he)).elim
      have ht : a.s.tasks = q.s.tasks := Rows.enterMember_tasks _ _ _ _ _ _ _ _ _ hpp
      have ha := enterMember_keeps_members _ _ _ _ _ _ _ _ _ h hf hpp (fun _ => hfree)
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
    (fun _ hp => mem_groupOf_isStepPlace (C5Frames.isStepPlace_of_grouped hg) hp)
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
        · simpa [hx] using (ih i).cons₂ x
  unfold put
  rcases binarySearchFunc l v cmp with ⟨i, b⟩
  cases b
  · simpa only [Bool.false_eq_true, ↓reduceIte, List.filter_append, List.filter_cons, hv,
      ← List.filter_append, List.take_append_drop] using (List.filter_sublist (p := f) (l := l))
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
  refine replace_ungrouped_keeps hI hf (X := { t with wait := WaitAgent }) rfl ?_ hg ?_ ?_ hW ?_ ?_ ?_
  · rw [waitAgent_eq]
    rfl
  all_goals rw [waitAgent_eq]
  · rfl
  · rfl
  · exact fun _ ho => Or.inl ho
  · exact fun _ ho => Or.inl ho
  · exact hI.order

private theorem ordinaryReady_keeps_members (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (stp : LineStep)
    (hT : AwaitAgentRepeat.Takes s start ti stp) (hg : grouped (s.tasks.getD ti default) = false)
    (hI : MemberInv s) : MemberInv (AwaitAgentRepeat.owes s at_ start ti stp).s := by
  let t := s.tasks.getD ti default
  let a := AwaitAgentRepeat.owes s at_ start ti stp
  have hf : (taskIndex s.tasks start.task).2 = true := by rw [hT.1]
  obtain ⟨hi, _, hid⟩ := C5Frames.taskIndex_found hf
  rw [hT.1] at hi hid
  have hIDX : taskIndex s.tasks t.id = (ti, true) := by rw [hid, hT.1]
  have hl : taskWithId s t.id = some t := by rw [taskWithId_eq, hIDX]; rfl
  by_cases hm : stp.phase = Merging
  · obtain ⟨_, hr, hc, ht, how, hg'⟩ := StartAgent.owes_merge_fields s at_ start ti stp hm
    have hW : a.s.agentWaiters = s.agentWaiters := enterReady_agentWaiters _ _ _ _ _ _ _ _ _
    have hwSub : (a.s.agentWaiters.filter fun u => u.task != t.id).Sublist s.agentWaiters := by
      rw [hW]
      exact List.filter_sublist
    have hf' : (taskIndex s.tasks t.id).2 = true := by rw [hIDX]
    have hO : ∀ o ∈ a.s.owed, o ∈ s.owed ∨ o.task = t.id := fun o ho =>
      if he : o.task = t.id then Or.inr he else Or.inl (how o ho he)
    have hA : ∀ o ∈ a.s.runningAgents, o ∈ s.runningAgents ∨ o.task = t.id := by
      rw [hr]
      exact fun _ ho => Or.inl ho
    have hS : a.s.runningAgents.Pairwise StartAgent.OccBefore := by rw [hr]; exact hI.order
    rcases ht with ht | ht
    · refine replace_ungrouped_keeps hI hf' (X := t) rfl ?_ hg hg' hc hwSub hA hO hS
      rw [ht, hIDX]
      simp [t, List.getD_eq_getElem?_getD, hi]
    · exact replace_ungrouped_keeps hI hf' (X := { t with state := TaskVerifying }) rfl ht hg
        hg' hc hwSub hA hO hS
  · have hfree : OweAllowed s t.id t.«at» stp.role := by
      intro w _ _ u hlook hst hkey _
      rw [← hkey, hl] at hlook
      have he : u = t := by simpa using hlook
      subst u
      simp [memberStanding, hg] at hst
    refine enterReady_keeps_members _ _ _ _ _ _ _ _ _ _ hm hI ?_ (fun _ => hfree)
    intro u hu _
    rw [hl] at hu
    have he : u = t := by simpa using hu
    subst u
    have hs := hT.2.1
    rw [← hT.2.2.1] at hs
    exact congrArg (fun xs : LineStep × Bool => xs.1.agent) hs.symm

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
    have hTasks : x.s.tasks = s.tasks := by unfold x; rw [forgetRunningAgent_spec, Workflow.mootOwed_eq]; rfl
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
        simpa [List.find?_cons, ha, hid, hn] using ih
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

private theorem validMemberWait_without {s : State} {x : String} (w : AgentWaiter) (h : w.task ≠ x) :
    validMemberWait (withoutMember s x) w = validMemberWait s w := by
  have hl : taskWithId (withoutMember s x) w.task = taskWithId s w.task := by
    rw [withoutMember_lookup, if_neg h]
  simp only [validMemberWait, hl, invalidAgentWait_lookup_frame w hl rfl rfl]

private structure MemberExcept (s : State) (x : String) : Prop where
  others : MemberInv (withoutMember s x)
  order : s.runningAgents.Pairwise StartAgent.OccBefore
  taskWait : NoGroupedTaskAgentWait s

private theorem MemberInv.except {s : State} (h : MemberInv s) (x : String) : MemberExcept s x := by
  have hread : MemberReads s (withoutMember s x) := by
    refine ⟨rfl, ?_⟩
    intro id p u hu hp
    rw [withoutMember_lookup] at hu
    split at hu
    · cases hu
    · exact ⟨u, hu, hp, rfl, rfl⟩
  obtain ⟨hA, hW, hU⟩ := hread.keeps h.agents h.unowed h.unique
    List.filter_sublist.subset List.filter_sublist (fun _ ho => ho)
  exact ⟨⟨hA, hW, hU, fun t ht => h.taskWait t (List.mem_filter.mp ht).1,
    h.order.filter _⟩, h.order, h.taskWait⟩

private theorem MemberExcept.restore {s : State} {x : String} (h : MemberExcept s x)
    (ha : ∀ o ∈ s.runningAgents, o.task = x → ∀ t ∈ (taskWithId s x).toList, memberStanding t o.place = false)
    (hw : ∀ w ∈ s.agentWaiters, w.task = x → validMemberWait s w = false) : MemberInv s := by
  have hlookup (id : String) (hid : id ≠ x) : taskWithId (withoutMember s x) id = taskWithId s id := by
    rw [withoutMember_lookup, if_neg hid]
  refine ⟨?_, ?_, ?_, h.taskWait, h.order⟩
  · intro o ho t ht hp
    by_cases he : o.task = x
    · rw [he] at ht
      rw [ha o ho he t ht] at hp
      contradiction
    · exact h.others.agents o (List.mem_filter.mpr ⟨ho, by simp [he]⟩) t
        (by rw [hlookup o.task he]; exact ht) hp
  · intro w hm hv t htask hst o ho hk hp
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
      (by rw [hlookup _ hne]; exact htask) hst o ho hk hp
  · have hU := h.others.unique
    change ((s.agentWaiters.filter (·.task != x)).filter (validMemberWait (withoutMember s x))).Pairwise _ at hU
    change (s.agentWaiters.filter (validMemberWait s)).Pairwise _
    rw [List.filter_filter] at hU
    have heq : s.agentWaiters.filter (validMemberWait s) =
        s.agentWaiters.filter (fun w => (w.task != x) && validMemberWait (withoutMember s x) w) := by
      refine List.filter_congr fun w hm => ?_
      by_cases he : w.task = x
      · simp [he, hw w hm he]
      · simp [he, validMemberWait_without w he]
    rw [heq]
    exact hU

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
  refine ⟨h.others.frame hTasks rfl rfl (List.Sublist.refl _) (List.Sublist.refl _) (fun _ ho => ho), h.order, ?_⟩
  intro T hmem hwait
  rcases List.mem_or_eq_of_mem_set hmem with hmem | rfl
  · exact h.taskWait T hmem hwait
  · exact hw hwait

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

end DuplicateMemberWait

end Workflow.HeldRelease
