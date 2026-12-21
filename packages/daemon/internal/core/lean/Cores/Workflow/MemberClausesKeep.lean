import Cores.Workflow.AgentWaitRules
import Cores.Workflow.HandGroupFacts
import Cores.Workflow.C5Frames
import Cores.Workflow.C5Queue
import Cores.Workflow.ProofsAttest
import Cores.Workflow.ProofsSettle
import Cores.Workflow.Rows.Inputs

namespace Workflow

def OccBefore (a b : AgentOccupant) : Prop := a.task < b.task ∨ a.task = b.task ∧ a.place < b.place

instance (a b : AgentOccupant) : Decidable (OccBefore a b) := by unfold OccBefore; infer_instance

def noticeOf (n : Notice) : Effect := { (default : Effect) with kind := EffectNotice, notice := n }

/-- The phase-finished notice an entry tells, numbered `id`: none when the notice has no kind. -/
def toldAt (n : Notice) (id : Core.EffectID) : List Effect := if n.kind = "" then [] else [{ noticeOf n with id }]

/-- The phase-finished notice an entry tells, unnumbered. -/
def told (n : Notice) : List Effect := if n.kind = "" then [] else [noticeOf n]

/-- The last effect id after the phase-finished notice is told from `x`. -/
def afterTold (n : Notice) (x : Core.EffectID) : Core.EffectID := if n.kind = "" then x else x + 1

theorem tellEnded_spec (st : Stepping) (n : Notice) :
    tellEnded st n =
      { st with s.lastEffect := afterTold n st.s.lastEffect, effects := st.effects ++ toldAt n (st.s.lastEffect + 1) } := by
  unfold tellEnded afterTold toldAt
  by_cases hk : n.kind = ""
  · simp [hk]
  · simp only [bne_iff_ne, ne_eq, hk, not_false_eq_true, ↓reduceIte, emit_eq]
    rfl

theorem rememberRunningAgent_spec (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    rememberRunningAgent q t step claim =
      { q with s.runningAgents := (rememberRunningAgent q t step claim).s.runningAgents } := by
  obtain ⟨ra, h⟩ := rememberRunningAgent_eq q t step claim
  rw [h]

theorem forgetRunningAgent_spec (q : Stepping) (task : String) :
    forgetRunningAgent q task = { q with s.runningAgents := (forgetRunningAgent q task).s.runningAgents } := by
  obtain ⟨ra, h⟩ := forgetRunningAgent_eq q task
  rw [h]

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

theorem set_getD_self {α : Type} [Inhabited α] : ∀ (l : List α) (i : Nat), l.set i (l.getD i default) = l
  | [], _ => rfl
  | a :: l, 0 => by simp
  | a :: l, i + 1 => by
    show (a :: l).set (i + 1) ((a :: l).getD (i + 1) default) = a :: l
    rw [List.getD_cons_succ, List.set_cons_succ, set_getD_self l i]

theorem getD_set_self_proof {α : Type} [Inhabited α] {l : List α} {i : Nat} {a : α} (h : i < l.length) :
    (l.set i a).getD i default = a := by
  simp [List.getD_eq_getElem?_getD, h]

theorem forIn_yields {α β : Type} (I : β → Prop) (f : α → β → Id (ForInStep β))
    (hf : ∀ a x, I x → ∃ y, f a x = pure (ForInStep.yield y) ∧ I y) :
    ∀ (xs : List α) (b : β), I b → I (forIn xs b f).run
  | [], _, hb => hb
  | a :: xs, b, hb => by
    obtain ⟨y, hy, hI⟩ := hf a b hb
    rw [List.forIn_cons, hy]
    exact forIn_yields I f hf xs y hI

def DoneAt (a b : List Task) (i : Nat) : Prop :=
  b.getD i default = a.getD i default ∨ b.getD i default = { a.getD i default with state := TaskDone, wait := "" }

theorem DoneAt.refl (a : List Task) (i : Nat) : DoneAt a a i := Or.inl rfl

theorem DoneAt.trans {a b c : List Task} {i : Nat} (h1 : DoneAt a b i) (h2 : DoneAt b c i) : DoneAt a c i := by
  rcases h1 with h1 | h1 <;> rcases h2 with h2 | h2
  · exact Or.inl (h2.trans h1)
  · exact Or.inr (by rw [h2, h1])
  · exact Or.inr (h2.trans h1)
  · exact Or.inr (by rw [h2, h1])

/-- Every task of `b` is that of `a` or made done, and the tasks keep their ids and number. -/
def DoneEvery (a b : List Task) : Prop :=
  b.length = a.length ∧ b.map (·.id) = a.map (·.id) ∧ ∀ i, DoneAt a b i

theorem DoneEvery.refl (a : List Task) : DoneEvery a a := ⟨rfl, rfl, fun i => DoneAt.refl a i⟩

theorem DoneEvery.trans {a b c : List Task} (h1 : DoneEvery a b) (h2 : DoneEvery b c) : DoneEvery a c :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, fun i => (h1.2.2 i).trans (h2.2.2 i)⟩

theorem getD_set_ne_proof {α : Type} [Inhabited α] {l : List α} {i j : Nat} {x : α} (h : i ≠ j) :
    (l.set j x).getD i default = l.getD i default := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm h)]

theorem doneEvery_set_done (l : List Task) (k : Nat) :
    DoneEvery l (l.set k { l.getD k default with state := TaskDone, wait := "" }) := by
  refine ⟨by simp, ?_, fun i => ?_⟩
  · rw [List.map_set]
    conv => rhs; rw [← set_getD_self l k, List.map_set]
  · by_cases h : i = k
    · subst h
      by_cases hl : i < l.length
      · exact Or.inr (getD_set_self_proof hl)
      · left
        simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by simpa using hl), hl]
    · exact Or.inl (getD_set_ne_proof h)

theorem queueAttestationRead_tasks (st : Stepping) (s : State) (T : Task) :
    (queueAttestationRead st s T).s.tasks = st.s.tasks := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals rfl

theorem tellInputHead_tasks (st : Stepping) (input source verdict head : String) :
    (tellInputHead st input source verdict head).s.tasks = st.s.tasks := by
  unfold tellInputHead
  show (Id.run (forIn (m := Id) _ st _)).s.tasks = _
  refine forIn_yields (fun x : Stepping => x.s.tasks = st.s.tasks) _ ?_ _ st rfl
  intro _ x hx
  dsimp only
  repeat' split
  all_goals exact ⟨_, rfl, hx⟩

theorem DoneEvery.of_eq {a b : List Task} (h : b = a) : DoneEvery a b := by
  subst h; exact DoneEvery.refl _

theorem finishPass_tasks (st : Stepping) : DoneEvery st.s.tasks (finishPass st).s.tasks := by
  unfold finishPass
  show DoneEvery st.s.tasks (Id.run (forIn (m := Id) st.s.tasks (Id.run (forIn (m := Id) st.s.tasks st _), 0) _)).1.s.tasks
  refine forIn_yields (fun x : Stepping × Nat => DoneEvery st.s.tasks x.1.s.tasks) _ ?_ _ _ ?_
  · intro _ x hx
    dsimp only
    split
    · exact ⟨_, rfl, hx⟩
    · split
      · refine ⟨_, rfl, ?_⟩
        show DoneEvery st.s.tasks (queueAttestationRead x.1 st.s _).s.tasks
        rw [queueAttestationRead_tasks]; exact hx
      · refine ⟨_, rfl, hx.trans ?_⟩
        show DoneEvery x.1.s.tasks (putTask (queueAttestationRead x.1 st.s _).s.tasks x.2 _)
        rw [queueAttestationRead_tasks]
        exact doneEvery_set_done _ _
  · show DoneEvery st.s.tasks (Id.run (forIn (m := Id) st.s.tasks st _)).s.tasks
    refine forIn_yields (fun x : Stepping => DoneEvery st.s.tasks x.s.tasks) _ ?_ _ _ (DoneEvery.refl _)
    intro _ x hx
    dsimp only
    split
    · exact ⟨_, rfl, hx⟩
    · refine ⟨_, rfl, ?_⟩
      show DoneEvery st.s.tasks (Id.run (forIn (m := Id) st.s.evidence x _)).s.tasks
      refine forIn_yields (fun y : Stepping => DoneEvery st.s.tasks y.s.tasks) _ ?_ _ _ hx
      intro _ y hy
      split
      · exact ⟨_, rfl, by rw [tellInputHead_tasks]; exact hy⟩
      · exact ⟨_, rfl, hy⟩

theorem finishRounds_tasks : ∀ (fuel : Nat) (st : Stepping), DoneEvery st.s.tasks (finishRounds fuel st).s.tasks
  | 0, st => DoneEvery.refl _
  | fuel + 1, st => by
    unfold finishRounds
    dsimp only
    split
    · exact finishPass_tasks st
    · exact (finishPass_tasks st).trans (finishRounds_tasks fuel _)

theorem finishAttested_tasks (st : Stepping) : DoneEvery st.s.tasks (finishAttested st).s.tasks :=
  finishRounds_tasks _ st

theorem tellState_emit {st p : Stepping} {e : Effect} {told' : Told}
    (h : (∃ told L, p.s = { st.s with told, lastEffect := L }) ∧ p.«at» = st.«at») :
    (∃ told L, (emit { p with s.told := putTold p.s.told told' } e).2.s = { st.s with told, lastEffect := L }) ∧
      (emit { p with s.told := putTold p.s.told told' } e).2.«at» = st.«at» := by
  obtain ⟨⟨told, L, hp⟩, ha⟩ := h
  rcases p with ⟨ps, pe, pa⟩
  simp only at hp ha
  subst hp
  exact ⟨⟨_, _, rfl⟩, ha⟩

theorem tellInputHead_state (st : Stepping) (input source verdict head : String) :
    (∃ told L, (tellInputHead st input source verdict head).s = { st.s with told, lastEffect := L }) ∧
      (tellInputHead st input source verdict head).«at» = st.«at» := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant _ st _ (fun p : Stepping => (∃ told L, p.s = { st.s with told, lastEffect := L }) ∧
    p.«at» = st.«at») ⟨⟨st.s.told, st.s.lastEffect, rfl⟩, rfl⟩ ?_
  rintro id p h
  repeat' split
  all_goals first
    | exact h
    | exact tellState_emit h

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

private theorem MemberInv.frame {a b : State} (h : MemberInv a) (ht : b.tasks = a.tasks)
    (hg : b.generation = a.generation) (hc : b.ownArchitect = a.ownArchitect)
    (hr : b.runningAgents.Sublist a.runningAgents) (hw : b.agentWaiters.Sublist a.agentWaiters)
    (ho : ∀ o ∈ b.owed, o ∈ a.owed) : MemberInv b :=
  ⟨memberAgents_frame h.agents ht hr.subset, memberWaits_frame h.unowed ht hg hc hw.subset ho,
    memberWaitsUnique_frame h.unique ht hg hc hw, by unfold NoGroupedTaskAgentWait; rw [ht]; exact h.taskWait,
    h.order.sublist hr⟩

private theorem forgetRunningAgent_sublist (q : Stepping) (x : String) :
    (Workflow.forgetRunningAgent q x).s.runningAgents.Sublist q.s.runningAgents := by
  unfold Workflow.forgetRunningAgent
  split
  · exact List.Sublist.refl _
  · split
    · exact List.filter_sublist
    · exact List.Sublist.refl _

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

private theorem MemberExcept.same {a b : State} {x : String} (h : MemberExcept a x) (ht : b.tasks = a.tasks)
    (hg : b.generation = a.generation) (hc : b.ownArchitect = a.ownArchitect)
    (hr : b.runningAgents = a.runningAgents) (hw : b.agentWaiters = a.agentWaiters)
    (ho : ∀ o ∈ b.owed, o ∈ a.owed) : MemberExcept b x := by
  refine ⟨h.others.frame (by simp only [withoutMember, ht]) hg hc ?_ ?_ ho, ?_, ?_⟩
  · simp only [withoutMember, hr]; exact List.Sublist.refl _
  · simp only [withoutMember, hw]; exact List.Sublist.refl _
  · rw [hr]; exact h.order
  · unfold NoGroupedTaskAgentWait; rw [ht]; exact h.taskWait


#print axioms MemberExcept.setTask
#print axioms MemberExcept.restore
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


#print axioms finishAttested_keeps_members
end Workflow.HeldRelease
