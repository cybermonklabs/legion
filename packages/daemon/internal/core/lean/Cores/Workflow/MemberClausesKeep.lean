import Cores.Workflow.AgentWaitRules
import Cores.Workflow.HandGroupFacts
import Cores.Workflow.C5Reach
import Cores.Workflow.C5Frames

namespace Workflow

def OccBefore (a b : AgentOccupant) : Prop := a.task < b.task ∨ a.task = b.task ∧ a.place < b.place

instance (a b : AgentOccupant) : Decidable (OccBefore a b) := by unfold OccBefore; infer_instance

theorem taskIndex_loop_proof (id : String) : ∀ (l : List Task) (k : Nat),
    (Id.run (forIn l ((none : Option (Nat × Bool)), k) fun t (p : Option (Nat × Bool) × Nat) =>
      if (t.id == id) = true then pure (ForInStep.done (some (p.2, true), p.2))
      else pure (ForInStep.yield (none, p.2 + 1)))).1 =
      (l.findIdx? (fun t => t.id == id)).map (fun j => (k + j, true))
  | [], k => rfl
  | a :: l, k => by
    rw [List.forIn_cons]
    by_cases ha : (a.id == id) = true
    · simp [ha, List.findIdx?_cons]
    · have := taskIndex_loop_proof id l (k + 1)
      simp only [ha, Bool.false_eq_true, ↓reduceIte] at this ⊢
      simp only [List.findIdx?_cons, ha, Bool.false_eq_true, ↓reduceIte, Option.map_map]
      refine this.trans ?_
      congr 1
      funext j
      simp only [Function.comp, Prod.mk.injEq, and_true]
      omega

theorem taskIndex_eq_proof (l : List Task) (id : String) :
    taskIndex l id = match l.findIdx? (fun t => t.id == id) with
      | some j => (j, true)
      | none => (0, false) := by
  have h := taskIndex_loop_proof id l 0
  unfold taskIndex
  simp only [Id.run_bind] at h ⊢
  rw [h]
  cases l.findIdx? (fun t => t.id == id) <;> simp

theorem taskIndex_found_proof {l : List Task} {id : String} (h : (taskIndex l id).2 = true) :
    (taskIndex l id).1 < l.length ∧ (l.getD (taskIndex l id).1 default).id = id := by
  rw [taskIndex_eq_proof] at h ⊢
  rcases hf : l.findIdx? (fun t => t.id == id) with _ | j
  · simp [hf] at h
  · obtain ⟨hj, hp, -⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    simp only [hf]
    refine ⟨hj, ?_⟩
    simpa [List.getD_eq_getElem?_getD, hj] using hp

theorem taskIndex_map {l l' : List Task} (h : l.map (·.id) = l'.map (·.id)) (id : String) :
    taskIndex l id = taskIndex l' id := by
  have e : ∀ m : List Task, m.findIdx? (fun t => t.id == id) = (m.map (·.id)).findIdx? (· == id) := by
    intro m
    rw [List.findIdx?_map]
    rfl
  rw [taskIndex_eq_proof, taskIndex_eq_proof, e l, e l', h]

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

private theorem lookup_found_fields {s : State} {x : String} {t : Task} (h : taskWithId s x = some t) :
    (taskIndex s.tasks x).2 = true ∧ s.tasks.getD (taskIndex s.tasks x).1 default = t := by
  rw [taskWithId_eq] at h
  split at h
  · rename_i hf
    exact ⟨hf, Option.some.inj h⟩
  · cases h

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

private theorem Task.memberStanding_congr {a b : Task} (hl : b.line = a.line) (hp : b.«at» = a.«at»)
    (hs : b.state = a.state) (hw : b.wait = a.wait) (p : Int64) :
    memberStanding b p = memberStanding a p := by
  simp only [memberStanding, hs, hw, grouped_congr hl hp, groupOf_congr hl hp]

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
    refine ⟨t, by rw [taskWithId_eq, hf]; rfl, ?_, stepAt_congr hl p, ?_⟩
    · rwa [Task.memberStanding_congr hl ha hs hw] at hp
    · unfold claimOf
      rw [stepAt_congr hl, hr, hF.architect]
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


#print axioms MemberInv.join_read
end Workflow.HeldRelease
