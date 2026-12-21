import Cores.Workflow.AgentWaitRules
import Cores.Workflow.HandGroupFacts
import Cores.Workflow.SettleRules
import Cores.Workflow.C5Queue
import Cores.Workflow.Fact
import Cores.Workflow.Proofs

namespace Workflow

theorem invalidAgentWait_waits {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "")
    (hm : memberStanding (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = false) :
    (s.tasks.getD (taskIndex s.tasks w.task).1 default).wait = WaitAgent := by
  unfold invalidAgentWait at h
  rcases hti : taskIndex s.tasks w.task with ⟨ti, ok⟩
  simp only [hti] at hm
  simp only [Id.run, hti] at h ⊢
  split at h
  · exact absurd h (by decide)
  split at h
  · exact absurd h (by decide)
  split at h
  · exact absurd h (by decide)
  · next hc =>
    rw [hm] at hc
    simp only [Bool.not_false, Bool.true_and, Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hc
    exact hc.1

namespace StartAgent

abbrev byTaskPlace : AgentOccupant → AgentOccupant → Ordering :=
  fun a b => (compare a.task b.task).then (compare a.place b.place)

theorem int64_compare_lt (a b : Int64) : compare a b = .lt ↔ a < b := compareOfLessAndEq_eq_lt

theorem int64_compare_gt (a b : Int64) : compare a b = .gt ↔ b < a := by
  rw [Std.OrientedCmp.gt_iff_lt]
  exact compareOfLessAndEq_eq_lt

theorem byTaskPlace_eq {a b : AgentOccupant} : byTaskPlace a b = .eq ↔ a.task = b.task ∧ a.place = b.place := by
  simp only [byTaskPlace, Ordering.then_eq_eq, Std.compare_eq_iff_eq]

theorem OccBefore.trans {a b c : AgentOccupant} (h1 : OccBefore a b) (h2 : OccBefore b c) : OccBefore a c := by
  unfold OccBefore at *
  rcases h1 with h1 | ⟨e1, h1⟩ <;> rcases h2 with h2 | ⟨e2, h2⟩
  · exact Or.inl (String.lt_trans h1 h2)
  · exact Or.inl (e2 ▸ h1)
  · exact Or.inl (by rw [e1]; exact h2)
  · exact Or.inr ⟨e1.trans e2, Int64.lt_trans h1 h2⟩

theorem OccBefore.irrefl (a : AgentOccupant) : ¬ OccBefore a a := by
  unfold OccBefore
  rintro (h | ⟨-, h⟩)
  · exact String.lt_irrefl _ h
  · exact Int64.lt_irrefl h

/-- In a list in the copy's order, an occupant is named by its task and place. -/
theorem unique_of_pairwise {l : List AgentOccupant} (hl : l.Pairwise OccBefore)
    {x y : AgentOccupant} (hx : x ∈ l) (hy : y ∈ l) (ht : x.task = y.task) (hp : x.place = y.place) : x = y := by
  induction l with
  | nil => simp at hx
  | cons c l ih =>
    rw [List.pairwise_cons] at hl
    rcases List.mem_cons.1 hx with rfl | hx' <;> rcases List.mem_cons.1 hy with rfl | hy'
    · rfl
    · have h := hl.1 y hy'
      unfold OccBefore at h
      rw [ht, hp] at h
      exact absurd h (OccBefore.irrefl y)
    · have h := hl.1 x hx'
      unfold OccBefore at h
      rw [← ht, ← hp] at h
      exact absurd h (OccBefore.irrefl x)
    · exact ih hl.2 hx' hy'

/-- The copy's insert of an occupant keeps the occupants in order by task, then place. -/
theorem put_pairwise_occ {l : List AgentOccupant} (hl : l.Pairwise OccBefore) (v : AgentOccupant) :
    (put l v byTaskPlace).Pairwise OccBefore := by
  refine put_pairwise (R := OccBefore) ?_ (fun a b c => OccBefore.trans) ?_ ?_ hl v
  · intro a b
    simp only [byTaskPlace, Ordering.then_eq_lt, string_compare_lt, Std.compare_eq_iff_eq, int64_compare_lt,
      OccBefore]
  · intro a b hlt hne
    have hgt : byTaskPlace a b = .gt := by
      cases h : byTaskPlace a b
      · exact absurd h hlt
      · exact absurd h hne
      · rfl
    simp only [byTaskPlace, Ordering.then_eq_gt, string_compare_gt, Std.compare_eq_iff_eq, int64_compare_gt] at hgt
    unfold OccBefore
    rcases hgt with h | ⟨e1, h⟩
    · exact Or.inl h
    · exact Or.inr ⟨e1.symm, h⟩
  · intro a b h c
    obtain ⟨h1, h2⟩ := byTaskPlace_eq.1 h
    unfold OccBefore
    rw [h1, h2]
    exact ⟨id, id⟩

theorem startIdentity_planned (s : State) (t : Task) (step : LineStep) (claim : String) :
    (startIdentity s t step claim).planned = (agentOfStep step claim).planned := by
  unfold startIdentity
  split
  · rfl
  · split <;> rfl

def forgotten (l : List AgentOccupant) (task : String) : List AgentOccupant :=
  l.filter fun a => a.task != task

theorem forget_runningAgents (q : Stepping) (task : String) (hk : q.s.runningAgentsKnown = true) :
    (forgetRunningAgent q task).s.runningAgents = forgotten q.s.runningAgents task := by
  unfold forgetRunningAgent forgotten
  simp only [hk, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  split
  · rfl
  · rename_i h
    symm
    rw [List.filter_eq_self]
    intro a ha
    cases h' : (a.task == task)
    · simp [bne, h']
    · exact absurd (List.any_eq_true.2 ⟨a, ha, h'⟩) h

theorem forgotten_sublist (l : List AgentOccupant) (task : String) : (forgotten l task).Sublist l :=
  List.filter_sublist

theorem mem_forgotten {l : List AgentOccupant} {task : String} {x : AgentOccupant} (h : x ∈ forgotten l task) :
    x ∈ l := (forgotten_sublist l task).subset h

/-- `forgotten` holds no occupant of the task. -/
theorem forgotten_none {L : List AgentOccupant} {x : String} : ∀ y ∈ forgotten L x, y.task ≠ x := by
  intro y hy
  have := (List.mem_filter.1 hy).2
  simpa using this

end StartAgent
end Workflow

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
    have hx : taskWithId b.s y.task = taskWithId q.s y.task := by
      unfold taskWithId
      rw [show b.s.tasks = q.s.tasks from ht]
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
    (hf : OweAllowed q.s t.id t.«at» stp.role) :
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
      (hf : OweAllowed a.s t.id t.«at» stp.role) :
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
    (hf : fa = true → OweAllowed q.s t.id t.«at» stp.role) :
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
        exact ⟨fun b hb => ha b (List.mem_filter.mp hb).1 trivial (List.mem_filter.mp hb).2, hs⟩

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
  simp only [validMemberWait, Bool.and_eq_true] at hw
  obtain ⟨hv, hm⟩ := hw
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
    simp only [validMemberWait, taskWithId,
      valid_wait_frame (a := q.s) (b := b.s) ht hg ho v, show b.s.tasks = q.s.tasks from ht]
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
    (hn : NoGroupedTaskAgentWait q.s) (hs : q.s.runningAgents.Pairwise OccBefore)
    (hlookup : taskWithId q.s q.s.agentWaiters[i].task = some (q.s.tasks.getD ti default))
    (hm : memberStanding (q.s.tasks.getD ti default) q.s.agentWaiters[i].place = true)
    (hv : invalidAgentWait q.s q.s.agentWaiters[i] = "") :
    let b := (startMemberWait q ti i).s
    MemberAgentsMatch b ∧ MemberWaitsUnowed b ∧ MemberWaitsUnique b ∧ NoGroupedTaskAgentWait b ∧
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
  have hr : stp.role = w.role := ((standing_wait_valid hlookup hm).mp hv).2.2.1
  have hg := (memberStanding_parts hm).2.2
  have hsp := mem_groupOf_isStepPlace (isStepPlace_of_grouped hg.1) hg.2
  have hnmerge := (isStepPlace_eq_true hsp).2.2
  have hsel : validMemberWait q.s w = true := by
    simp only [validMemberWait, show invalidAgentWait q.s w = "" from hv,
      show taskWithId q.s w.task = some t from hlookup, Option.any_some, beq_self_eq_true, Bool.true_and]
    exact hm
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
  have hu' := memberWaitsUnique_frame (a := q.s) (b := b.s) hu hb' hfield.1 hfield.2 hsub
  have hn' : NoGroupedTaskAgentWait b.s := by
    unfold NoGroupedTaskAgentWait at hn ⊢
    rw [hb']
    exact hn
  have h : MemberAgentsMatch b.s ∧ MemberWaitsUnowed b.s ∧ MemberWaitsUnique b.s ∧ NoGroupedTaskAgentWait b.s ∧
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
  MemberFacts (MemberAgentsMatch s) (MemberWaitsUnowed s) (MemberWaitsUnique s) (NoGroupedTaskAgentWait s)
    (s.runningAgents.Pairwise OccBefore)

private theorem replace_ungrouped_keeps {a b : State} {x : String} {X : Task}
    (hI : MemberInv a) (hf : (taskIndex a.tasks x).2 = true) (hX : X.id = x)
    (ht : b.tasks = a.tasks.set (taskIndex a.tasks x).1 X) (hg : grouped X = false)
    (hgen : b.generation = a.generation) (harch : b.ownArchitect = a.ownArchitect)
    (hws : (b.agentWaiters.filter fun w => w.task != x).Sublist a.agentWaiters)
    (hra : ∀ o ∈ b.runningAgents, o ∈ a.runningAgents ∨ o.task = x)
    (hos : ∀ o ∈ b.owed, o ∈ a.owed ∨ o.task = x)
    (hs : b.runningAgents.Pairwise OccBefore) : MemberInv b := by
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
    (hfree : ∀ o ∈ q.s.owed, o.task = t.id → o.place = p → o.role ≠ stp.role) :
    MemberInv (waitMember q t p stp start since).s := by
  obtain ⟨ha, hw⟩ := waitMember_keeps (q := q) (t := t) (p := p) (stp := stp) start since h.agents h.unowed hfree
  refine ⟨ha, hw, waitMember_keeps_unique t p stp start since h.unique, ?_, ?_⟩
  · unfold NoGroupedTaskAgentWait
    rw [(HandGroup.waitMember_fields q t p stp start since).2.1]
    exact h.taskWait
  · rw [HandGroup.waitMember_agents]
    exact h.order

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
    all_goals constructor <;> first | rfl | trivial
  exact ⟨ha, hw, memberWaitsUnique_frame h.unique hT hfields.1 hfields.2 hSub,
    by unfold NoGroupedTaskAgentWait; rw [hT]; exact h.taskWait, hs⟩

theorem enterMember_keeps_members (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff)
    (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput) (h : MemberInv q.s)
    (ht : taskWithId q.s t.id = some t) (hp : isStepPlace t p = true)
    (hf : fa = true → OweAllowed q.s t.id p (stepAt t p).1.role) :
    MemberInv (enterMember q t p mb c reason told fa fd).s := by
  rw [Rows.EnterExact.enterMember_cases]
  split
  · dsimp only
    split <;> rw [tellEnded_spec] <;> exact h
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
      exact (ha.waitMember t p (stepAt t p).1 (Rows.EnterExact.memberWaitOwe q t p mb c reason fd a.carry)
        a.«at» hfree).tellEnded told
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
      have hfree : OweAllowed q.s t.id p (stepAt t p).1.role := by
        intro w hw _ _ _ _ hkey hplace
        have he := howned p List.mem_cons_self w hw hkey.symm hplace.symm
        exact (hs (HandGroup.memberStarted_of_wait hw hkey.symm hplace.symm he)).elim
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
  all_goals
    rw [waitAgent_eq] <;> first | rfl | (intro o ho; exact Or.inl ho) | exact hI.order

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

private theorem validMemberWait_without {s : State} {x : String} (w : AgentWaiter) (h : w.task ≠ x) :
    validMemberWait (withoutMember s x) w = validMemberWait s w := by
  have hl : taskWithId (withoutMember s x) w.task = taskWithId s w.task := by
    rw [withoutMember_lookup, if_neg h]
  simp only [validMemberWait, hl, invalidAgentWait_lookup_frame w hl rfl rfl]

private structure MemberExceptFacts (otherMembers orderedAgents plainTaskWait : Prop) : Prop where
  others : otherMembers
  order : orderedAgents
  taskWait : plainTaskWait

private abbrev MemberExcept (s : State) (x : String) : Prop :=
  MemberExceptFacts (MemberInv (withoutMember s x)) (s.runningAgents.Pairwise OccBefore)
    (NoGroupedTaskAgentWait s)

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
        s.agentWaiters.filter (fun w => validMemberWait (withoutMember s x) w && w.task != x) := by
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

private theorem MemberExcept.mootAgentTask {q : Stepping} {x : String} (h : MemberExcept q.s x)
    (why : Core.Withdrawal) : MemberExcept (mootAgentTask q x why).s x := by
  rw [Rows.EnterExact.mootAgentTask_spec]
  refine ⟨h.others.frame rfl rfl rfl (List.Sublist.refl _) ?_ (fun _ ho => ho), h.order, h.taskWait⟩
  simpa only [withoutMember, List.filter_filter, Bool.and_self] using
    (List.Sublist.refl (q.s.agentWaiters.filter (·.task != x)))

private theorem MemberExcept.forget {q : Stepping} {x : String} (h : MemberExcept q.s x) :
    MemberExcept (forgetRunningAgent q x).s x := by
  have hs := forgetRunningAgent_sublist q x
  have hmasked : (withoutMember (forgetRunningAgent q x).s x).runningAgents.Sublist
      (withoutMember q.s x).runningAgents :=
    hs.filter (fun o : AgentOccupant => o.task != x)
  rw [forgetRunningAgent_spec] at hmasked ⊢
  exact ⟨h.others.frame rfl rfl rfl hmasked (List.Sublist.refl _) (fun _ ho => ho), h.order.sublist hs, h.taskWait⟩

private theorem MemberExcept.mootOwed {q : Stepping} {x : String} (h : MemberExcept q.s x)
    (m : Owed → Bool) (why : Core.Withdrawal) : MemberExcept (mootOwed q m why).s x := by
  rw [Workflow.mootOwed_eq]
  exact ⟨h.others.frame rfl rfl rfl (List.Sublist.refl _) (List.Sublist.refl _)
    (fun _ ho => (List.mem_filter.mp ho).1), h.order, h.taskWait⟩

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
  refine ⟨h.others.frame (by simp only [withoutMember, ht]) hg hc ?_ ?_ ho, ?_, ?_⟩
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
        (List.filter_sublist.trans hSub) hA ?_ hI.order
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
    (h : MemberExcept q.s t.id) (hf : (taskIndex q.s.tasks t.id).2 = true)
    (hw : t.wait = WaitAgent → grouped t = false) :
    MemberInv (holdRetro q (taskIndex q.s.tasks t.id).1 t hold n).s := by
  let fresh := !t.retroHeldTold.contains hold.code
  let T := { t with
    state := TaskHeldForChildren
    retroHeldTold := if fresh = true then sortStrings (t.retroHeldTold ++ [hold.code]) else t.retroHeldTold }
  let b := { q with s.tasks := q.s.tasks.set (taskIndex q.s.tasks t.id).1 T }
  have hKeep : MemberInv b.s := by
    refine replace_nonstanding_keeps (t := T) h hf rfl rfl rfl rfl rfl rfl (fun _ ho => ho) ?_ ?_
    · exact fun he => (grouped_congr (u := T) (t := t) rfl rfl).trans (hw he)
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
    exact rememberHeldRetroAgent_keeps_members _ _ (holdRetro_keeps_members_except F t _ _ hF hf hw)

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

#print axioms enter_keeps_members_except
#print axioms enter_after_task_write
end Workflow.HeldRelease
