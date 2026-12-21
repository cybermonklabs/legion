import Cores.Workflow.AgentWaitRules
import Cores.Workflow.HandGroupFacts
import Cores.Workflow.SettleRules
import Cores.Workflow.C5Queue
import Cores.Workflow.Fact
import Cores.Workflow.Proofs
import Cores.Workflow.GateRules
import Cores.Workflow.Rows.Inputs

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
      claimOf b u p = claimOf a t p := by
  have ⟨hf, hU⟩ := lookup_found_fields ht
  rw [taskIndex_map hmap] at hf hU
  rcases hd with hSame | hDone
  · have hu := hU.symm.trans hSame
    let t := a.tasks.getD (taskIndex a.tasks id).1 default
    refine ⟨t, by simp only [taskWithId_eq, hf, ↓reduceIte, t], ?_, ?_, ?_⟩
    · rwa [hu] at hs
    · rw [hu]
    · have he : u = t := hu
      rw [he]
      change claimOf b t p = claimOf a t p
      simp only [claimOf, harch]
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
  unfold waitAttestation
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
      obtain ⟨t, hl, hm, hstep, hclaim⟩ :=
        done_lookup_keeps_member hmap hF.architect ht hs (hOthers _ hj)
      exact ⟨t, by rw [withoutMember_lookup, if_neg hn]; exact hl, hm, hstep, hclaim⟩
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
    hI.others.order.sublist hMasked.running⟩, hI.order.sublist hF.running, hTask⟩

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
    simp only [hG, Id.run, pure, bind]
    generalize he : passAttested q i = r at *
    obtain ⟨held, b⟩ := r
    cases held with
    | true =>
      have hw := passAttested_held_wait (st := q) hi (by rw [he]; rfl)
      rw [he] at hw
      have hDone := hB.restore_nonstanding hT (fun p => by simp [memberStanding, hw, T, B, WaitAttestation])
      simp only [↓reduceIte]
      split
      · exact hDone
      · exact hDone.emit _
    | false =>
      have hw := (passAttested_through (st := q) hi (by rw [he]; rfl)).2.1
      rw [he] at hw
      simp only [Bool.false_eq_true, ↓reduceIte]
      let a := mootOwed B (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
      have hAl : a.s.tasks = B.s.tasks := by unfold a; rw [Workflow.mootOwed_eq]; rfl
      have hAi : taskIndex a.s.tasks T.id = (i, true) := by rw [hAl, hIndex]
      have hkA : a.s.runningAgentsKnown = true := by unfold a; rw [Workflow.mootOwed_eq]; exact hkB
      have hA := hB.mootOwed (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
      split
      · let f := forgetRunningAgent a T.id
        have fTasks : f.s.tasks = B.s.tasks := by unfold f; rw [forgetRunningAgent_spec]; exact hAl
        have hf' : (taskIndex f.s.tasks T.id).2 = true := by rw [fTasks, hIndex]
        have hF := hA.forget
        let T' := { T with state := doneState a.s T }
        have hn : ∀ p, memberStanding T' p = false := by
          intro p
          unfold T' doneState
          split <;> simp [memberStanding, TaskPassed, TaskDone, TaskHeld, TaskRunning]
        have hlast : MemberInv ({ f with s.tasks := B.s.tasks.set i T' } : Stepping).s := by
          refine replace_nonstanding_keeps hF hf' rfl ?_ rfl rfl rfl rfl (fun _ ho => ho) ?_ hn
          · rw [fTasks, hIndex]
          · intro he
            exact ((by decide : ("" : String) ≠ WaitAgent) (hw.symm.trans he)).elim
        exact (hlast.tellEnded n).emit _
      · exact (enter_after_task_write (t := { T with «at» := T.«at» + 1 }) hA hAi hkA
          (fun he => ((by decide : ("" : String) ≠ WaitAgent) (hw.symm.trans he)).elim) false c "" n).emit _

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
      rfl
  · rw [enterReady_take _ _ _ _ _ _ _ _ h, takeMerge_eq, tellEnded_spec]
    rfl

private theorem enterMember_move_known (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) :
    (enterMember q t p mb c reason ended false default).s.runningAgentsKnown = q.s.runningAgentsKnown := by
  rw [Rows.EnterExact.enterMember_cases]
  split
  · dsimp only
    split <;> rw [tellEnded_spec] <;> rfl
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
      rfl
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
      · rw [enter_known, Workflow.mootOwed_eq]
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
    (hi : i < q.s.tasks.length) : CoreMemberInv (waitAttestation q i).s := by
  let t := q.s.tasks.getD i default
  have hf := C5Frames.taskIndex_nodup h.ids hi
  unfold Workflow.waitAttestation
  split
  · let Y := mootOwed q (fun o => o.task == t.id && o.place == t.«at» &&
        o.role == (stepAt t t.«at»).1.role) Core.EntrySuperseded
    let V := forgetRunningAgent Y t.id
    have hp : V.s.tasks = q.s.tasks := by unfold V Y; rw [forgetRunningAgent_spec, Workflow.mootOwed_eq]; rfl
    have hiV : taskIndex V.s.tasks t.id = (i, true) := by rw [hp, hf]
    have hw := (h.members.mootOwed _ _).forgetRunningAgent t.id
    have hn : V.s.runningAgentsKnown = q.s.runningAgentsKnown := by
      unfold V Y
      rw [forgetRunningAgent_spec, Workflow.mootOwed_eq]
    have hI := h.of_members hw hn (by rw [hp])
    refine hI.of_members (replace_nonstanding_keeps (q := V) (x := t.id) (t := { t with wait := WaitAttestation })
      (hw.except _) (by rw [hiV]) rfl ?_ rfl rfl rfl rfl (fun _ ho => ho)
      (fun he => ((by decide : WaitAttestation ≠ WaitAgent) he).elim) ?_) rfl ?_
    · rw [hp, hiV]
      rfl
    · intro p
      simp [memberStanding, WaitAttestation]
    · rw [hp]
      exact C5Frames.map_id_set rfl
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
  change CoreMemberInv (forIn _ { z with effects := oweFailedFrom z.effects a.effects.length id X.«at» why } _).s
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
  dsimp only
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
    · refine returnInputs_keeps_members _ _ _ _ ?_
      refine forIn_invariant _ _ _ (fun x : Stepping => CoreMemberInv x.s) (h.waitAttestation hi) ?_
      intro id v hv
      obtain ⟨hf, ht⟩ := tellInputHead_fields v id _ _ _
      exact hv.of_members (hv.members.frame ht hf.generation hf.architect hf.running hf.waits hf.owed)
        hf.known (by rw [ht])

theorem returnWork_keeps_members (q : Stepping) (i : Nat) (rt : Int64) (c : Handoff)
    (reason : String) (n : Notice) (w : StepRecord) (hi : i < q.s.tasks.length)
    (h : CoreMemberInv q.s) : CoreMemberInv (returnWork q i rt c reason n w).s := by
  unfold returnWork
  simp only [Id.run_bind, Id.run_pure]
  split
  · exact h
  · have ha := returnAttestedAt_keeps_members q i (q.s.tasks.getD i default).«at» c hi h
    change CoreMemberInv (returnAttested q i c).2.s at ha
    generalize hret : returnAttested q i c = r at ha ⊢
    obtain ⟨ret, a⟩ := r
    dsimp only at ha ⊢
    cases ret with
    | true =>
      simp only [↓reduceIte]
      split
      · exact ha.of_members (ha.members.emit _) rfl rfl
      · exact ha
    | false =>
      simp only [Bool.false_eq_true, ↓reduceIte]
      have he : a = q := by
        have hr := C5Reach.returnAttested_false (st := q) (ti := i) (c := c) (by rw [hret]; rfl)
        rwa [hret] at hr
      subst a
      split
      · exact h
      · let a := q
        have ha := h
        let t := a.s.tasks.getD i default
        let p := returnPlace t rt
        let b := leftFrom a t p
        let X := { t with wait := "", «at» := p, pass := t.pass + 1 }
        have hb := ha.leftFrom t p
        have hBT : b.s.tasks = a.s.tasks := C5Reach.leftFrom_tasks _ _ _
        have hiB : i < b.s.tasks.length := by rwa [hBT]
        have hIdx : taskIndex b.s.tasks X.id = (i, true) := by
          have hd := C5Frames.taskIndex_nodup hb.ids hiB
          simpa only [X, t, hBT] using hd
        let d := { b with s.tasks := b.s.tasks.set i X }
        have hEnter := enter_after_task_write (q := b) (t := X) (hb.members.except _) hIdx hb.known
          (fun he => ((by decide : ("" : String) ≠ WaitAgent) he).elim) true c reason n
        have hIDs : d.s.tasks.map (·.id) = b.s.tasks.map (·.id) := by
          apply C5Frames.map_id_set
          simp only [X, t, hBT]
        have hD : C5Frames.DistinctTasks d.s := by unfold C5Frames.DistinctTasks; rw [hIDs]; exact hb.ids
        have hF : (taskIndex d.s.tasks X.id).2 = true := by rw [taskIndex_map hIDs, hIdx]
        have hE := hb.of_members hEnter (enter_known _ _ _ _ _ _)
          ((SettleFrame.frame_enter d X true c reason n hF hD).1.2.2.1.trans hIDs)
        exact hE.of_members (hE.members.emit _) rfl rfl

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
    (hw : t.wait = (s.tasks.getD i default).wait) (hr : t.ownersRetro = (s.tasks.getD i default).ownersRetro) :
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
          stepAt_congr hl _, by unfold claimOf; rw [stepAt_congr hl, hr]⟩
      · have hother := lookup_set_other hf hid he
        rw [hIdx] at hother
        exact ⟨u, hother.symm.trans hu, hstand, rfl, rfl⟩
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

private theorem CoreMemberInv.emit {q : Stepping} (h : CoreMemberInv q.s) (e : Effect) :
    CoreMemberInv (Workflow.emit q e).2.s := h.of_members (h.members.emit e) rfl rfl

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
    have hTell : CoreMemberInv (if ms.isEmpty then q else tellEnded q ending.1).s := by
      split
      · exact h
      · exact h.tellEnded _
    have hTasks : (if ms.isEmpty then q else tellEnded q ending.1).s.tasks = q.s.tasks := by
      split
      · rfl
      · rw [tellEnded_spec]
    simp only [endGroupRunsLoop]
    split
    · obtain ⟨hInv, hr⟩ := endGroupRunsLoop_keeps_members t c target ms _ hTell
      exact ⟨hInv, hr.trans hTasks⟩
    · obtain ⟨hInv, hr⟩ := endGroupRunsLoop_keeps_members t c target ms _ (hTell.emit _)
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
      unfold endRunStopped
      split
      · obtain ⟨h', ht⟩ := ih _ ((h.mootOwed _ _).emit _)
        exact ⟨h', ht.trans (by rw [Workflow.mootOwed_eq])⟩
      · exact ih _ (h.emit _)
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
  let b := { a with s.tasks := a.s.tasks.set i T }
  have hIds : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by
    apply C5Frames.map_id_set
    unfold a
    rw [Workflow.mootOwed_eq]
    rfl
  have hD : C5Frames.DistinctTasks b.s := by unfold C5Frames.DistinctTasks; rw [hIds]; exact ha.ids
  have hFound : (taskIndex b.s.tasks T.id).2 = true := by rw [taskIndex_map hIds, hi']
  unfold enterGroupAgain
  exact ha.of_members (enter_after_task_write (q := a) (t := T) (ha.members.except _) hi' ha.known
    (fun he => (hw he).elim) _ _ _ _) (enter_known _ _ _ _ _ _)
    ((SettleFrame.frame_enter b T _ _ _ _ hFound hD).1.2.2.1.trans hIds)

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
      · simp [he] at hs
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
        have hv : invalidAgentWait b.s (b.s.agentWaiters.getD i default) = "" := by
          by_cases he : invalidAgentWait b.s (b.s.agentWaiters.getD i default) = ""
          · exact he
          · exact (hready (by simp [i, he])).elim
        have hmem : memberStanding (b.s.tasks.getD ti default) (b.s.agentWaiters.getD i default).place = true := by
          rw [hb.1, hw.2]
          rcases hstate with hstate | hstate <;> simp [memberStanding, hstate, hwait, hgroup, List.contains_iff_mem, hp]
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
    have hA := enterMember_keeps_members _ _ _ _ _ _ _ _ _ h.members ht hsp (by intro he; cases he)
    have hA' := h.of_members hA (enterMember_move_known _ _ _ _ _ _ _) (congrArg (List.map (·.id)) hT)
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
    refine rerunEach_keeps_members _ _ _ (by rwa [hEq]) hb ?_
    intro m hm
    rw [hEq, hAt]
    simpa only [t, isStepPlace_congr (u := t) (t := q.s.tasks.getD i default) rfl m.1.place]
      using hp m.1 (hSubset m hm)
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
        hf.known (by rw [ht]), by rw [ht]; exact hb.2⟩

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
    exact returnInput_keeps_members _ _ _ _ _ hi h

private theorem endMembersHeld_keeps_members (t : Task) :
    ∀ (ms : List MemberReport) (q : Stepping), CoreMemberInv q.s → CoreMemberInv (endMembersHeld t ms q).s
  | [], _, h => h
  | _ :: ms, q, h => endMembersHeld_keeps_members t ms _ (h.emit _)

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
      exact endMembersHeld_keeps_members _ _ _ (hb.setTask_reads i _ rfl rfl rfl rfl rfl rfl)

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
      have hR := hE.setTask_reads i T (by rw [hT]) (by rw [hT]) (by rw [hT])
        (by rw [hT]) (by rw [hT]) (by rw [hT])
      exact returnWork_keeps_members _ _ _ _ _ _ _ (by simp [putTask, hT, hi]) hR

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

private theorem passGroup_keeps_members (q : Stepping) (i : Nat) (ms : List MemberReport)
    (hi : i < q.s.tasks.length) (hG : q.group = none) (hw : (q.s.tasks.getD i default).wait ≠ WaitAgent)
    (h : CoreMemberInv q.s) : CoreMemberInv (passGroup q i ms).s := by
  let t := q.s.tasks.getD i default
  let c := carriedOf ms false
  let ended := endGroupRuns q t ms c 0
  let T := { t with groupTaken := [], groupReturnTo := 0, «at» := (ms.getLastD default).place }
  let b := { ended.1 with carry := groupReportsOf ms, s.tasks := putTask ended.1.s.tasks i T }
  obtain ⟨hE, hT⟩ := endGroupRunsLoop_keeps_members t c 0 ms (q, default, default) h
  change ended.1.s.tasks = q.s.tasks at hT
  have hl : i < ended.1.s.tasks.length := by rwa [hT]
  have hIdx : taskIndex ended.1.s.tasks T.id = (i, true) := by
    rw [hT]
    exact C5Frames.taskIndex_nodup h.ids hi
  have hEx := (hE.members.except T.id).setTask (t := T) (by rw [hIdx]) rfl (fun hn => (hw hn).elim)
  have hId : b.s.tasks.map (·.id) = ended.1.s.tasks.map (·.id) := C5Frames.map_id_set (by rw [hT])
  have hbD : C5Frames.DistinctTasks b.s := by unfold C5Frames.DistinctTasks; rw [hId]; exact hE.ids
  have hBG : b.group = none := (endGroupRunsLoop_group t c 0 ms (q, default, default)).trans hG
  have hB : MemberExcept b.s (b.s.tasks.getD i default).id := by
    have hFull : b.s.tasks.getD i default = T := C5Frames.getD_set_self hl
    rw [hFull]
    simpa only [hIdx] using hEx
  have hib : i < b.s.tasks.length := by simpa [b, putTask] using hl
  have hMove := moveOn_keeps_members_except b i (carriedReport c) ended.2.1 ended.2.2 hib hbD hE.known hB
    (fun he => (he hBG).elim)
  exact hE.of_members hMove (moveOn_known _ _ _ _ _)
    ((SettleFrame.moveOn_frame _ _ _ _ _ hib hbD).1.1.2.2.1.trans hId)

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
    · let a := mootOwed q (fun o => o.task == t.id) Core.EntrySuperseded
      have ha := h.mootOwed (fun o => o.task == t.id) Core.EntrySuperseded
      have hTasks : a.s.tasks = q.s.tasks := by unfold a; rw [Workflow.mootOwed_eq]; rfl
      have hIdx : taskIndex a.s.tasks t.id = (i, true) := by
        rw [hTasks]
        exact C5Frames.taskIndex_nodup h.ids hi
      rw [clearRejoinedRound_eq]
      refine ha.of_members (replace_nonstanding_keeps (q := a)
        (ha.members.except t.id) (by rw [hIdx]) rfl ?_ rfl rfl rfl rfl (fun _ ho => ho)
        (fun he => ((by decide : WaitJoin ≠ WaitAgent) he).elim) ?_) rfl ?_
      · rw [hIdx, hTasks]
        rfl
      · intro p
        simp [memberStanding, WaitJoin]
      · rw [hTasks]
        exact C5Frames.map_id_set rfl
  · have he : q.s.tasks.getD i default = (default : Task) := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]
      rfl
    have he' : (stepAt (default : Task) (firstAttesting default)).2 = false := by decide +kernel
    simpa [rejoinAttester, he, he'] using h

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
    dsimp only
    repeat' split
    all_goals first | exact hb | exact hR | exact hM _ _ _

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

private theorem releaseHeldRetro_keeps_members (q : Stepping) (h : CoreMemberInv q.s) :
    CoreMemberInv (releaseHeldRetro q).s := by
  unfold releaseHeldRetro
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · refine forIn_range_inv (fun b : Stepping => CoreMemberInv b.s) h ?_
    intro i b hb
    dsimp only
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
          exact hStp (by simp [← show t = b.s.tasks.getD i default from rfl, ht, stepAt])
        have hIdx := C5Frames.taskIndex_nodup hb.ids hi
        have hWait : t.wait = WaitAgent → grouped t = false := hb.members.taskWait _ (Rows.getD_mem hi)
        have hf : (taskIndex b.s.tasks t.id).2 = true := by rw [hIdx]
        split
        · let hold := (retroHoldOf b.s t).1
          have hM := holdRetro_keeps_members_except b t hold default (hb.members.except t.id) hf hWait
          rw [hIdx] at hM
          have hk : (holdRetro b i t hold default).s.runningAgentsKnown = b.s.runningAgentsKnown := by
            rw [holdRetro_eq]
            split <;> simp only [tellEnded_spec] <;> rfl
          exact hb.of_members hM hk (SettleFrame.frame_holdRetro b i t hold default rfl).1.2.2.1
        · let T := { t with state := TaskRunning }
          let a := { b with s.movedAt := b.«at» }
          let moved := { a with s.tasks := a.s.tasks.set i T }
          have hIds : moved.s.tasks.map (·.id) = a.s.tasks.map (·.id) := C5Frames.map_id_set rfl
          have hD : C5Frames.DistinctTasks moved.s := by unfold C5Frames.DistinctTasks; rw [hIds]; exact hb.ids
          have hFound : (taskIndex moved.s.tasks T.id).2 = true := by rw [taskIndex_map hIds, hIdx]
          have ha : MemberExcept a.s T.id := (hb.members.except _).same rfl rfl rfl rfl rfl (fun _ ho => ho)
          have hM := enter_after_task_write (q := a) (t := T) ha hIdx hb.known
            (fun hy => (grouped_congr (u := T) (t := t) rfl rfl).trans (hWait hy)) false (lastReport moved.s T) "" default
          exact hb.of_members hM (enter_known _ _ _ _ _ _)
            ((SettleFrame.frame_enter moved T _ _ _ _ hFound hD).1.2.2.1.trans hIds)

private theorem joinCarried_keeps_members (q : Stepping) (h : CoreMemberInv q.s) :
    CoreMemberInv (joinCarried q).s := by
  unfold joinCarried
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · refine forIn_range_inv (fun b : Stepping => CoreMemberInv b.s) h ?_
    intro i b hb
    dsimp only
    split
    · exact hb
    · exact (hb.setTask_reads i _ rfl rfl rfl rfl rfl rfl).emit _

private theorem returnLacking_keeps_members (q : Stepping) (h : CoreMemberInv q.s) :
    CoreMemberInv (returnLacking q).s := by
  unfold returnLacking
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · refine forIn_invariant _ _ _ (fun b : Stepping => CoreMemberInv b.s) h ?_
    intro t b hb
    dsimp only
    split
    · rename_i hret
      have hi : (taskIndex b.s.tasks t.id).1 < b.s.tasks.length := by
        refine Nat.lt_of_not_le fun he => ?_
        have ht : b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default = (default : Task) := by
          rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none he]
          rfl
        simp [ht] at hret
      exact returnInput_keeps_members _ _ _ _ _ hi hb
    · split
      · exact rejoinAttester_keeps_members _ _ hb
      · exact hb

theorem settle_keeps_members (s : State) (at_ : Core.Time) (h : CoreMemberInv s) :
    MemberInv (settle s at_).1 := by
  unfold settle
  exact (returnLacking_keeps_members _ (joinCarried_keeps_members _ (releaseHeldRetro_keeps_members _
    (endOverRuns_keeps_core _ none (settleAttestations_keeps_members _ h))))).members

#print axioms settleGroup_keeps_members
#print axioms settle_keeps_members
end Workflow.HeldRelease
