import Cores.Workflow.AgentWaitRules
import Cores.Workflow.ProofsBase

/-!
# The rules of a group of joined steps (R25), in the small design

R25: "Steps of one task that the plan joins run together on one head. When the step before them passed, Legion starts
each of them at that head, and a step whose agent does another step starts at that head when its agent is free (R6).
When one of them failed, Legion returns the task once, after each of them reported on that head, to the earliest step
that the reports name (R7), and the return carries every report."

Four rules of the copy's group of joined steps. Each is a theorem over every state, and each keeps beside it a witness
with a control or a planted fault, so that each check is one that can fail.

1. **A member's wait for its busy agent is the core's own agent wait, and a reload gives it back** (`waitMember_queue`,
   `waitMember_reloads`, `waitMember_valid`). The waiter `waitMember` puts in the agent queue is the one its
   `await_agent` effect opens (`waiterOfAwait`), with its start whole, and the loader reads a member's waiter back from
   that kept effect. `waitMember_reloads` holds for a queue of member waits, each the image of a kept `await_agent`; a
   step of its own waits on the record's row instead, which the loader reads apart. The wait is valid
   (`invalidAgentWait` is "") while its member stands and has not reported, with any queue beside it.
2. **One return, to the earliest step the reports name, carrying every report** (`settleGroup_stale`,
   `rerunsOf_namesReturn`, `rerunTask_clears`, `settleGroup_return`, `returnGroup_once`, `groupReturnTarget_least`,
   `groupReturnTarget_named`). Where a report is stale, the settle runs again every stale member and, where a stale one
   failed as no reviewer, every member whose failure the group keeps one step for, and clears that step. Where every
   report is of the group's head and one failed, the settle returns the task once, to `groupReturnTarget`: the least of
   the steps the failed members name, each the group's kept step for a member that is no reviewer, `returnPlace`'s step
   for a reviewer; and the return carries every member's report. The fault `rerunKeeps` (only the stale member runs
   again, and the group keeps its step) is refuted by a witness.
3. **A report that serves no run changes nothing** (`report_noRun_refused`, `report_lateMember_refused`). A report
   naming no run (`serving = 0`) is refused `HANDOFF_NO_RUN`, its key unspent, for a task that stands at a group as
   for any other. The settle after a group's decision ends every member's run, but the route's `claimServes` still
   names that run's generation for the member's claim, so a member's report sent after the settle carries
   `serving = generation`: while its task waits, that claim still names the ended run. The reviewer may report on
   the rejected head after the rejection has returned the inputs (`JoinedLateReview.tellsAndSpends`); other ended
   members' reports are refused without spending their keys.
4. **A completion with no fail passes for the group** (`readMember_passed`): a member that is no reviewer passes exactly
   where its row completed with no fail (`rowPasses`), so a group holding the planner or the implementer moves on when
   every member passed.
-/

namespace Workflow.JoinRules

open Workflow

/-! ## Lemmas of lists -/

theorem mem_put_cases {α : Type} [Inhabited α] {l : List α} {v y : α} {cmp : α → α → Ordering}
    (h : y ∈ put l v cmp) : y ∈ l ∨ y = v := by
  unfold put at h
  generalize binarySearchFunc l v cmp = r at h
  obtain ⟨i, found⟩ := r
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.mem_append, List.mem_cons] at h
    rcases h with h | h | h
    · exact Or.inl (List.mem_of_mem_take h)
    · exact Or.inr h
    · exact Or.inl (List.mem_of_mem_drop h)
  · simp only [↓reduceIte] at h
    exact List.mem_or_eq_of_mem_set h

theorem taskIndex_loop (id : String) : ∀ (l : List Task) (k : Nat),
    (Id.run (forIn l ((none : Option (Nat × Bool)), k) fun t (p : Option (Nat × Bool) × Nat) =>
      if (t.id == id) = true then pure (ForInStep.done (some (p.2, true), p.2))
      else pure (ForInStep.yield (none, p.2 + 1)))).1 =
      (l.findIdx? (fun t => t.id == id)).map (fun j => (k + j, true))
  | [], k => rfl
  | a :: l, k => by
    rw [List.forIn_cons]
    by_cases ha : (a.id == id) = true
    · simp [ha, List.findIdx?_cons]
    · have := taskIndex_loop id l (k + 1)
      simp only [ha, Bool.false_eq_true, ↓reduceIte] at this ⊢
      simp only [List.findIdx?_cons, ha, Bool.false_eq_true, ↓reduceIte, Option.map_map]
      refine this.trans ?_
      congr 1
      funext j
      simp only [Function.comp, Prod.mk.injEq, and_true]
      omega

theorem taskIndex_eq (l : List Task) (id : String) :
    taskIndex l id = match l.findIdx? (fun t => t.id == id) with
      | some j => (j, true)
      | none => (0, false) := by
  have h := taskIndex_loop id l 0
  unfold taskIndex
  simp only [Id.run_bind] at h ⊢
  rw [h]
  cases l.findIdx? (fun t => t.id == id) <;> simp

theorem taskIndex_of_map {l l' : List Task} (h : l.map (·.id) = l'.map (·.id)) (id : String) :
    taskIndex l id = taskIndex l' id := by
  have e : ∀ m : List Task, m.findIdx? (fun t => t.id == id) = (m.map (·.id)).findIdx? (· == id) := by
    intro m
    rw [List.findIdx?_map]
    rfl
  rw [taskIndex_eq, taskIndex_eq, e l, e l', h]

/-- Reading a task at a member's place keeps every task's id. -/
theorem map_id_view : ∀ (l : List Task) (i : Nat) (m : Int64),
    (putTask l i (memberView (l.getD i default) m)).map (·.id) = l.map (·.id)
  | [], _, _ => rfl
  | _ :: _, 0, _ => rfl
  | a :: l, i + 1, m => by
    exact congrArg (a.id :: ·) (map_id_view l i m)

/-- Reading a task at a member's place, then putting back its own place, gives the tasks back. -/
theorem view_restore : ∀ (l : List Task) (i : Nat) (m : Int64),
    putTask (putTask l i (memberView (l.getD i default) m)) i
      { (putTask l i (memberView (l.getD i default) m)).getD i default with «at» := (l.getD i default).«at» } = l
  | [], _, _ => rfl
  | a :: l, 0, _ => by
    cases a
    rfl
  | a :: l, i + 1, m => by
    exact congrArg (a :: ·) (view_restore l i m)

/-! ## 1. A member's wait for its busy agent -/

/-- The order the agent queue keeps its waits in (`waitAgent`, `waitMember`). -/
def waiterOrder (a b : AgentWaiter) : Ordering :=
  (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)

/-- The `await_agent` `waitMember` emits for the member of `t` at `place`, after `q`, the stepping its withdrawal of
the member's earlier wait left. -/
def memberAwait (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe) (since : Core.Time) :
    Effect :=
  { (default : Effect) with
    id := q.s.lastEffect + 1
    kind := EffectAwaitAgent
    owe := { (default : Owe) with
      claim := start.claim, role := step.role, task := t.id, place, phase := step.phase,
      movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed,
      groupReports := start.groupReports }
    agentWait := { generation := q.s.generation, since, agent := (agentOfStep step start.claim).planned,
                   claimAgent := (agentOfStep step start.claim).claim } }

/-- The queue after `waitMember`: the queue its withdrawal left, with the waiter its `await_agent` opens. -/
theorem waitMember_queue (st : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) :
    (waitMember st t place step start since).s.agentWaiters =
      put (mootAgentMember st t.id place Core.EntrySuperseded).s.agentWaiters
        (waiterOfAwait (memberAwait (mootAgentMember st t.id place Core.EntrySuperseded) t place step start since))
        waiterOrder := rfl

/-- The effects of `waitMember`: those of its withdrawal, then its `await_agent`, then the start obligation's open. -/
theorem waitMember_effects (st : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) :
    ∃ g, (waitMember st t place step start since).effects =
      ((mootAgentMember st t.id place Core.EntrySuperseded).effects ++
        [memberAwait (mootAgentMember st t.id place Core.EntrySuperseded) t place step start since]) ++ [g] :=
  ⟨_, rfl⟩

theorem waitMember_tasks (st : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) :
    (waitMember st t place step start since).s.tasks = (mootAgentMember st t.id place Core.EntrySuperseded).s.tasks ∧
    (waitMember st t place step start since).s.generation =
      (mootAgentMember st t.id place Core.EntrySuperseded).s.generation ∧
    (waitMember st t place step start since).s.ownArchitect =
      (mootAgentMember st t.id place Core.EntrySuperseded).s.ownArchitect :=
  ⟨rfl, rfl, rfl⟩

/-- What a withdrawal of waits keeps: the state but for its queue, which it only shortens, and its allocator; the effects
it appends to. -/
def Withdraws (q p : Stepping) : Prop :=
  ∃ ws L m, p.s = { q.s with agentWaiters := ws, lastEffect := L } ∧ p.effects = q.effects ++ m ∧
    ∀ w ∈ ws, w ∈ q.s.agentWaiters

theorem mootAgentWaits_withdraws (q : Stepping) (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    Withdraws q (mootAgentWaits q of by_) := by
  unfold mootAgentWaits
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_invariant (β := Stepping × Nat) _ _ _ (fun p => Withdraws q p.1) ?_ ?_
  · exact ⟨q.s.agentWaiters, q.s.lastEffect, [], rfl, by simp, fun _ h => h⟩
  intro _ b hb
  obtain ⟨ws, L, m, hs, he, hw⟩ := hb
  have hws : b.1.s.agentWaiters = ws := by rw [hs]
  have hsub : ∀ w ∈ b.1.s.agentWaiters.take b.2 ++ b.1.s.agentWaiters.drop (b.2 + 1), w ∈ q.s.agentWaiters := by
    intro w hw'
    rcases List.mem_append.mp hw' with h | h
    · exact hw w (hws ▸ List.mem_of_mem_take h)
    · exact hw w (hws ▸ List.mem_of_mem_drop h)
  split
  · exact ⟨ws, L, m, hs, he, hw⟩
  · split
    · refine ⟨_, L, m, ?_, he, hsub⟩
      simp only [ForInStep.run, removeAgentWait, hs]
      try rfl
    · refine ⟨_, ?L, ?m, ?hs, ?he, hsub⟩
      case hs =>
        simp only [ForInStep.run, mootAgentWait, removeAgentWait, emit, hs]
        try rfl
      case he =>
        simp only [ForInStep.run, mootAgentWait, removeAgentWait, emit, he, List.append_assoc]
        try rfl

theorem mootAgentMember_withdraws (q : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) :
    Withdraws q (mootAgentMember q task place by_) :=
  mootAgentWaits_withdraws q _ by_

/-- The loader's round trip: the waits of a queue each the image (`waiterOfAwait`) of an `await_agent` that `kept`
holds. -/
def Reloads (kept : List Effect) (ws : List AgentWaiter) : Prop :=
  ∀ w ∈ ws, ∃ f ∈ kept, f.kind = EffectAwaitAgent ∧ w = waiterOfAwait f

/-- Rule 1, the reload: for every state whose queue the kept effects give back, the queue after `waitMember` is one
the kept effects with its own give back. -/
theorem waitMember_reloads (kept : List Effect) (st : Stepping) (t : Task) (place : Int64) (step : LineStep)
    (start : Owe) (since : Core.Time) (h : Reloads (kept ++ st.effects) st.s.agentWaiters) :
    Reloads (kept ++ (waitMember st t place step start since).effects)
      (waitMember st t place step start since).s.agentWaiters := by
  obtain ⟨ws, L, m, hs, he, hw⟩ := mootAgentMember_withdraws st t.id place Core.EntrySuperseded
  obtain ⟨g, hg⟩ := waitMember_effects st t place step start since
  intro w hw'
  rw [waitMember_queue] at hw'
  rcases mem_put_cases hw' with hin | heq
  · have hq : (mootAgentMember st t.id place Core.EntrySuperseded).s.agentWaiters = ws := by rw [hs]
    rw [hq] at hin
    obtain ⟨f, hf, hk, hwf⟩ := h w (hw w hin)
    refine ⟨f, ?_, hk, hwf⟩
    rw [hg, he]
    rcases List.mem_append.mp hf with hf | hf
    · exact List.mem_append_left _ hf
    · exact List.mem_append_right _ (by simp [hf])
  · refine ⟨_, ?_, rfl, heq⟩
    rw [hg]
    simp

/-- `invalidAgentWait` reads of the state its generation, its tasks and its own architect alone, so a state that agrees
on those, whatever its queue, answers it the same. -/
theorem invalidAgentWait_fields {s s' : State} (h1 : s.generation = s'.generation) (h2 : s.tasks = s'.tasks)
    (h3 : s.ownArchitect = s'.ownArchitect) (w : AgentWaiter) : invalidAgentWait s w = invalidAgentWait s' w := by
  unfold invalidAgentWait claimOf
  rw [h1, h2, h3]

/-- A wait of a member is valid where its task, found by the wait's task, stands at a group with the wait's place an
active member (`memberStanding`) whose report has not been taken, runs, and works that place with the wait's role
and claim, and the wait names its agents and its start as that step does. -/
theorem memberWait_valid (s : State) (w : AgentWaiter) (step : LineStep) {j : Nat}
    (hgen : w.generation = s.generation) (hti : taskIndex s.tasks w.task = (j, true))
    (hstand : memberStanding (s.tasks.getD j default) w.place = true)
    (hnotTaken : tookReport (s.tasks.getD j default) w.place = false)
    (hrun : (s.tasks.getD j default).state = TaskRunning)
    (hstep : stepAt (s.tasks.getD j default) w.place = (step, true)) (hrole : step.role = w.role)
    (hclaim : claimOf s (s.tasks.getD j default) w.place = w.claim)
    (hagent : w.agent = (agentOfStep step w.claim).planned) (hca : w.claimAgent = (agentOfStep step w.claim).claim)
    (hst : w.start.task = w.task) (hsp : w.start.place = w.place) (hsr : w.start.role = w.role)
    (hsc : w.start.claim = w.claim) (hsph : w.start.phase = step.phase) :
    invalidAgentWait s w = "" := by
  unfold invalidAgentWait
  simp only [hgen, hti, hstand, hnotTaken, hrun, hstep, hrole, hclaim, hagent, hca, hst, hsp, hsr, hsc, hsph,
    bne_self_eq_false, Bool.not_true, Bool.not_false, Bool.false_and, Bool.and_false, Bool.false_or, Bool.or_false,
    Bool.or_self, Bool.false_eq_true, ↓reduceIte, ite_self, Id.run_pure, Id.run_bind] <;> rfl

/-- Rule 1, the wait's validity: where `t` is found running at a group of more than one step, waiting for nothing, with
`place` an active member whose report has not been taken and whose step and claim the start names, the wait
`waitMember` opens is valid in the state it leaves with any queue beside it, as a reload of that state shows. -/
theorem waitMember_valid (st : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) (ws : List AgentWaiter) {j : Nat} (hti : taskIndex st.s.tasks t.id = (j, true))
    (hrun : (st.s.tasks.getD j default).state = TaskRunning) (hwait : (st.s.tasks.getD j default).wait = "")
    (hgrp : grouped (st.s.tasks.getD j default) = true)
    (hmem : (groupOf (st.s.tasks.getD j default)).contains place = true)
    (hnotTaken : tookReport (st.s.tasks.getD j default) place = false)
    (hstep : stepAt (st.s.tasks.getD j default) place = (step, true))
    (hclaim : claimOf st.s (st.s.tasks.getD j default) place = start.claim) :
    invalidAgentWait { (waitMember st t place step start since).s with agentWaiters := ws }
      (waiterOfAwait (memberAwait (mootAgentMember st t.id place Core.EntrySuperseded) t place step start since)) =
      "" := by
  obtain ⟨ws', L, m, hs, -, -⟩ := mootAgentMember_withdraws st t.id place Core.EntrySuperseded
  obtain ⟨ht, hg, ho⟩ := waitMember_tasks st t place step start since
  have hq1 : (mootAgentMember st t.id place Core.EntrySuperseded).s.tasks = st.s.tasks := by rw [hs]
  have hq2 : (mootAgentMember st t.id place Core.EntrySuperseded).s.generation = st.s.generation := by rw [hs]
  have hq3 : (mootAgentMember st t.id place Core.EntrySuperseded).s.ownArchitect = st.s.ownArchitect := by rw [hs]
  have hstand : memberStanding (st.s.tasks.getD j default) place = true := by
    simp only [memberStanding, hrun, hwait, hgrp, hmem, beq_self_eq_true, Bool.true_or, Bool.true_and, Bool.and_true,
      Bool.and_self]
  rw [invalidAgentWait_fields (s := { (waitMember st t place step start since).s with agentWaiters := ws })
    (s' := st.s) (hg.trans hq2) (ht.trans hq1) (ho.trans hq3)]
  exact memberWait_valid st.s _ step (hgen := hq2) (hti := hti) (hstand := hstand) (hnotTaken := hnotTaken)
    (hrun := hrun) (hstep := hstep) (hrole := rfl) (hclaim := hclaim) (hagent := rfl) (hca := rfl) (hst := rfl)
    (hsp := rfl) (hsr := rfl) (hsc := rfl) (hsph := rfl)

/-! ## 2. One return, to the earliest step the reports name -/

/-- The reports `settleGroup` reads of the group the task at `ti` stands at. -/
def reportsAt (st : Stepping) (ti : Nat) : List MemberReport :=
  (groupOf (st.s.tasks.getD ti default)).map (readMember st (st.s.tasks.getD ti default))

/-- The head `settleGroup` reads the group's reports against. -/
def headAt (st : Stepping) (ti : Nat) : String := groupHead st.s (st.s.tasks.getD ti default)

/-- The reports of another head than the group's, or of a review round that no longer ends. -/
def staleAt (st : Stepping) (ti : Nat) : List MemberReport :=
  (reportsAt st ti).filter fun m => headAt st ti != "" && (m.head != headAt st ti || m.invalidated)

/-- The group the task at `ti` stands at is decided: the task runs, waits for nothing, stands at a group whose every
active member's report the group took, and no report is on its way. -/
structure Decided (st : Stepping) (ti : Nat) : Prop where
  running : (st.s.tasks.getD ti default).state = TaskRunning
  free : (st.s.tasks.getD ti default).wait = ""
  inGroup : Workflow.grouped (st.s.tasks.getD ti default) = true
  taken : ∀ p ∈ groupOf (st.s.tasks.getD ti default), tookReport (st.s.tasks.getD ti default) p = true
  arrived : ∀ m ∈ reportsAt st ti, m.onItsWay = false

theorem Decided.bools {st : Stepping} {ti : Nat} (h : Decided st ti) :
    ((st.s.tasks.getD ti default).state != TaskRunning || (st.s.tasks.getD ti default).wait != "" ||
      !grouped (st.s.tasks.getD ti default)) = false ∧
    (groupOf (st.s.tasks.getD ti default)).any (fun p => !tookReport (st.s.tasks.getD ti default) p) = false ∧
    ((groupOf (st.s.tasks.getD ti default)).map (readMember st (st.s.tasks.getD ti default))).any (·.onItsWay) =
      false := by
  refine ⟨?_, ?_, ?_⟩
  · simp only [h.running, h.free, h.inGroup, bne_self_eq_false, Bool.not_true, Bool.or_self, Bool.or_false,
      Bool.false_or]
  · rw [List.any_eq_false]
    intro p hp
    simp only [h.taken p hp, Bool.not_true, Bool.false_eq_true, not_false_eq_true]
  · rw [List.any_eq_false]
    intro m hm
    simp only [h.arrived m hm, Bool.false_eq_true, not_false_eq_true]

/-- Rule 2, a stale report: the decided group's settle is the rerun of its stale members (`rerunMembers`). -/
theorem settleGroup_stale {st : Stepping} {ti : Nat} {inputWaiters : List AgentWaiter}
    (h : Decided st ti) (hs : staleAt st ti ≠ []) :
    settleGroup st ti inputWaiters = rerunMembers st ti (reportsAt st ti) (staleAt st ti) (headAt st ti) := by
  obtain ⟨c1, c2, c3⟩ := h.bools
  have c4 : (staleAt st ti).isEmpty = false := by
    cases hx : staleAt st ti with
    | nil => exact absurd hx hs
    | cons _ _ => rfl
  simp only [staleAt, reportsAt, headAt] at c4 ⊢
  unfold settleGroup
  simp only [Id.run, c1, c2, c3, c4, Bool.false_eq_true, ↓reduceIte, Bool.not_false, Bool.not_true]
  try rfl

/-- The rerun is each rerun member's entry again on the group's head, from the task the group writes for them
(`rerunTask`), after each such member's reported run ended (`endRerunRuns`). -/
theorem rerunMembers_eq (st : Stepping) (ti : Nat) (reports stale : List MemberReport) (head : String) :
    ∃ reason again, rerunMembers st ti reports stale head =
      let reruns := rerunsOf reports stale reason again
      let t := rerunTask (st.s.tasks.getD ti default) reruns (stale.any namesReturn)
      rerunEach (endRerunRuns { st with s.tasks := putTask st.s.tasks ti t } t.id reruns) ti reruns :=
  ⟨_, _, rfl⟩

/-- A rerun member's run is over: every run `endRerunRuns` keeps open is of another task, or at a place no member that
runs again stands at, so a run of a member that reported holds its agent no more (`groupAgentRunning` reads
`openRuns`). -/
theorem endRerunRuns_openRuns (st : Stepping) (task : String) (reruns : List (MemberReport × String)) :
    ∀ r ∈ (endRerunRuns st task reruns).s.openRuns,
      (!(r.task == task && reruns.any (·.1.place == r.place))) = true := by
  intro r hr
  simp only [endRerunRuns, List.mem_filter] at hr
  exact hr.2

/-- Rule 2, the members that run again: where a stale member failed as no reviewer, every member that failed as no
reviewer runs again with it. -/
theorem rerunsOf_namesReturn (reports stale : List MemberReport) (reason again : String)
    (hc : stale.any namesReturn = true) :
    ∀ m ∈ reports, namesReturn m = true → m ∈ (rerunsOf reports stale reason again).map (·.1) := by
  intro m hm hn
  rw [List.mem_map]
  unfold rerunsOf
  by_cases hs : stale.any (·.place == m.place) = true
  · exact ⟨(m, reason), List.mem_filterMap.mpr ⟨m, hm, by simp [hs]⟩, rfl⟩
  · exact ⟨(m, again), List.mem_filterMap.mpr ⟨m, hm, by simp [hs, hc, hn]⟩, rfl⟩

/-- Every stale member runs again. -/
theorem rerunsOf_stale (reports stale : List MemberReport) (reason again : String) :
    ∀ m ∈ reports, stale.any (·.place == m.place) = true → (m, reason) ∈ rerunsOf reports stale reason again := by
  intro m hm hs
  unfold rerunsOf
  exact List.mem_filterMap.mpr ⟨m, hm, by simp [hs]⟩

/-- Rule 2, the stale failure clears the step the group keeps, and the group takes back each rerun member's report. -/
theorem rerunTask_clears (t : Task) (reruns : List (MemberReport × String)) :
    (rerunTask t reruns true).groupReturnTo = 0 ∧
    ∀ x ∈ reruns, x.1.place ∉ (rerunTask t reruns true).groupTaken := by
  refine ⟨rfl, ?_⟩
  intro x hx hin
  simp only [rerunTask, List.mem_filter] at hin
  have : reruns.any (·.1.place == x.1.place) = true := List.any_eq_true.mpr ⟨x, hx, by simp⟩
  simp [this] at hin

/-- Rule 2, a decided failure: where every report is of the group's head, no earlier member of the group lacks a pass
of it, and one report failed, the settle is the group's return (`returnGroup`). -/
theorem settleGroup_return {st : Stepping} {ti : Nat} (h : Decided st ti) (hs : staleAt st ti = [])
    (he : unreadyEarlier st.s (st.s.tasks.getD ti default) (headAt st ti) = 0)
    (hf : (reportsAt st ti).any (!·.passed) = true) :
    ∀ inputWaiters, settleGroup st ti inputWaiters = returnGroup st ti (reportsAt st ti) := by
  intro inputWaiters
  obtain ⟨c1, c2, c3⟩ := h.bools
  have c4 : (staleAt st ti).isEmpty = true := by rw [hs]; rfl
  have c5 : (unreadyEarlier st.s (st.s.tasks.getD ti default) (headAt st ti) != 0) = false := by
    rw [he]
    decide
  simp only [staleAt, reportsAt, headAt] at c4 c5 hf ⊢
  unfold settleGroup
  simp only [Id.run, c1, c2, c3, c4, c5, hf, Bool.false_eq_true, ↓reduceIte, Bool.not_false, Bool.not_true]
  try rfl

/-- Rule 2: off main, where the attestation gate holds nothing, the group returns the task once to
`groupReturnTarget`, carrying every member's report. The run ended as failed belongs to `failedOwn`. -/
theorem returnGroup_once {st : Stepping} {ti : Nat} {reports : List MemberReport}
    (hm : onMain (st.s.tasks.getD ti default) = false) (h : (returnGroupAttested st ti reports).1 = false) :
    returnGroup st ti reports =
      let t := st.s.tasks.getD ti default
      let target := groupReturnTarget t (returnPlace (memberView t t.«at») 0) reports
      let ended := endGroupRuns st t reports (failedOwn reports (carriedOf reports true)) target
      { returnWork
          { { ended.1 with s.tasks := putTask ended.1.s.tasks ti { t with groupTaken := [], groupReturnTo := 0 } } with
            carry := groupReportsOf reports }
          ti target (carriedReport (carriedOf reports true)) (rejectionOf reports) ended.2.1 ended.2.2 with
        carry := [] } := by
  unfold returnGroup
  simp only [hm, h, Bool.false_eq_true, ↓reduceIte]

/-- Rule 2: where the task's work is on main, the group tells the failing members and does not return the task. -/
theorem returnGroup_onMain {st : Stepping} {ti : Nat} {reports : List MemberReport}
    (hm : onMain (st.s.tasks.getD ti default) = true) :
    returnGroup st ti reports = tellGroupFailuresOnMain st (st.s.tasks.getD ti default) reports := by
  unfold returnGroup
  dsimp only
  exact ite_eq_left hm

/-- Rule 2, each run ends with its own report: where a member failed, the member whose run the return ends failed as
its own (`failedOwn`) failed, whatever report the return carries. -/
theorem failedOwn_failed (reports : List MemberReport) (carried : MemberReport)
    (hf : reports.any (!·.passed) = true) : (failedOwn reports carried).passed = false := by
  unfold failedOwn
  cases hc : carried.passed
  · simp [hc]
  · simp only [hc, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    cases hfind : reports.find? (fun m => !m.passed) with
    | some m =>
      have := List.find?_some hfind
      simpa using this
    | none =>
      obtain ⟨m, hm, hmf⟩ := List.any_eq_true.mp hf
      exact absurd hmf (by simpa using List.find?_eq_none.mp hfind m hm)

/-- The step a failed member `m` names for the group's return: the step the group keeps for a member that is no
reviewer where it keeps one, `fallback` for every other (`groupReturnTarget`). -/
def returnNamed (t : Task) (fallback : Int64) (m : MemberReport) : Int64 :=
  if !m.reviewer && t.groupReturnTo > 0 then t.groupReturnTo else fallback

/-- `groupReturnTarget`'s step over one report. -/
def targetStep (t : Task) (fallback : Int64) (earliest : Int64) (m : MemberReport) : Int64 :=
  if m.passed then earliest
  else if earliest == 0 || returnNamed t fallback m < earliest then returnNamed t fallback m else earliest

theorem groupReturnTarget_fold (t : Task) (fallback : Int64) (reports : List MemberReport) :
    groupReturnTarget t fallback reports = reports.foldl (targetStep t fallback) 0 := rfl

theorem returnNamed_pos (t : Task) {fallback : Int64} (hfb : 0 < fallback) (m : MemberReport) :
    0 < returnNamed t fallback m := by
  unfold returnNamed
  split
  · rename_i hc
    simp only [Bool.and_eq_true, decide_eq_true_eq] at hc
    exact hc.2
  · exact hfb

theorem returnNamed_toInt_pos (t : Task) {fallback : Int64} (hfb : 0 < fallback) (m : MemberReport) :
    0 < (returnNamed t fallback m).toInt := by
  have h := Int64.lt_iff_toInt_lt.mp (returnNamed_pos t hfb m)
  rwa [Int64.toInt_zero] at h

theorem ne_zero_of_toInt_pos {a : Int64} (h : 0 < a.toInt) : a ≠ 0 := by
  intro ha
  rw [ha, Int64.toInt_zero] at h
  exact Int.lt_irrefl 0 h

theorem targetStep_passed {t : Task} {fallback acc : Int64} {m : MemberReport} (hp : m.passed = true) :
    targetStep t fallback acc m = acc := by
  unfold targetStep
  rw [if_pos hp]

theorem targetStep_failed {t : Task} {fallback acc : Int64} {m : MemberReport} (hp : m.passed = false) :
    targetStep t fallback acc m =
      if (acc == 0 || returnNamed t fallback m < acc) = true then returnNamed t fallback m else acc := by
  unfold targetStep
  rw [if_neg (by rw [hp]; exact Bool.false_ne_true)]

/-- `groupReturnTarget`'s step over one report, from a start at or above 0: it stays at or above 0, goes no higher than
a start that is not 0, and, where the member failed, goes above 0 and to no step after the one it names; and it is the
start or the step the failed member names. -/
theorem targetStep_bounds (t : Task) {fallback : Int64} (hfb : 0 < fallback) (acc : Int64) (m : MemberReport)
    (h0 : 0 ≤ acc.toInt) :
    0 ≤ (targetStep t fallback acc m).toInt ∧
    (acc ≠ 0 → (targetStep t fallback acc m).toInt ≤ acc.toInt) ∧
    (m.passed = false → 0 < (targetStep t fallback acc m).toInt ∧
      (targetStep t fallback acc m).toInt ≤ (returnNamed t fallback m).toInt) ∧
    (targetStep t fallback acc m = acc ∨
      m.passed = false ∧ targetStep t fallback acc m = returnNamed t fallback m) := by
  have hn := returnNamed_toInt_pos t hfb m
  cases hp : m.passed
  · rw [targetStep_failed hp]
    by_cases ha : acc = 0
    · have hc : (acc == 0 || returnNamed t fallback m < acc) = true := by simp [ha]
      rw [if_pos hc]
      exact ⟨Int.le_of_lt hn, fun h => absurd ha h, fun _ => ⟨hn, Int.le_refl _⟩, Or.inr ⟨rfl, rfl⟩⟩
    · by_cases hl : returnNamed t fallback m < acc
      · have hc : (acc == 0 || returnNamed t fallback m < acc) = true := by simp [hl]
        rw [if_pos hc]
        exact ⟨Int.le_of_lt hn, fun _ => Int.le_of_lt (Int64.lt_iff_toInt_lt.mp hl), fun _ => ⟨hn, Int.le_refl _⟩,
          Or.inr ⟨rfl, rfl⟩⟩
      · have hc : (acc == 0 || returnNamed t fallback m < acc) = false := by simp [ha, hl]
        rw [if_neg (by rw [hc]; exact Bool.false_ne_true)]
        have hle : acc.toInt ≤ (returnNamed t fallback m).toInt :=
          Int64.le_iff_toInt_le.mp (Int64.not_lt.mp hl)
        have hne : acc.toInt ≠ 0 := fun h => ha (Int64.toInt_inj.mp (by rw [h, Int64.toInt_zero]))
        exact ⟨h0, fun _ => Int.le_refl _, fun _ => ⟨by omega, hle⟩, Or.inl rfl⟩
  · rw [targetStep_passed hp]
    exact ⟨h0, fun _ => Int.le_refl _, fun h => absurd h (by decide), Or.inl rfl⟩

/-- `groupReturnTarget`'s fold from a start at or above 0: it ends at or above 0, at no step after a start that is not 0
nor after any step a failed member names; it ends at its start or at a step a failed member names; and above 0 where
its start is or a member failed. -/
theorem targetFold (t : Task) {fallback : Int64} (hfb : 0 < fallback) :
    ∀ (l : List MemberReport) (acc : Int64), 0 ≤ acc.toInt →
      0 ≤ (l.foldl (targetStep t fallback) acc).toInt ∧
      (acc ≠ 0 → (l.foldl (targetStep t fallback) acc).toInt ≤ acc.toInt) ∧
      (∀ m ∈ l, m.passed = false → (l.foldl (targetStep t fallback) acc).toInt ≤ (returnNamed t fallback m).toInt) ∧
      (l.foldl (targetStep t fallback) acc = acc ∨
        ∃ m ∈ l, m.passed = false ∧ l.foldl (targetStep t fallback) acc = returnNamed t fallback m) ∧
      (0 < acc.toInt ∨ (∃ m ∈ l, m.passed = false) → 0 < (l.foldl (targetStep t fallback) acc).toInt)
  | [], acc, h0 => by
    refine ⟨h0, fun _ => Int.le_refl _, fun _ hm => by simp at hm, Or.inl rfl, fun h => ?_⟩
    rcases h with h | ⟨_, hm, _⟩
    · exact h
    · simp at hm
  | m :: l, acc, h0 => by
    obtain ⟨s0, s1, s2, s3⟩ := targetStep_bounds t hfb acc m h0
    obtain ⟨i0, i1, i2, i3, i4⟩ := targetFold t hfb l (targetStep t fallback acc m) s0
    simp only [List.foldl_cons]
    refine ⟨i0, ?_, ?_, ?_, ?_⟩
    · intro ha
      have hne : targetStep t fallback acc m ≠ 0 := by
        rcases s3 with e | ⟨_, e⟩
        · rw [e]; exact ha
        · rw [e]; exact ne_zero_of_toInt_pos (returnNamed_toInt_pos t hfb m)
      exact Int.le_trans (i1 hne) (s1 ha)
    · intro m' hm' hf'
      rcases List.mem_cons.mp hm' with he | hm'
      · rw [he] at hf' ⊢
        obtain ⟨hpos, hle⟩ := s2 hf'
        exact Int.le_trans (i1 (ne_zero_of_toInt_pos hpos)) hle
      · exact i2 m' hm' hf'
    · rcases i3 with i3 | ⟨m', hm', hf', i3⟩
      · rcases s3 with s3 | ⟨hf', s3⟩
        · exact Or.inl (i3.trans s3)
        · exact Or.inr ⟨m, by simp, hf', i3.trans s3⟩
      · exact Or.inr ⟨m', by simp [hm'], hf', i3⟩
    · intro hc
      apply i4
      cases hp : m.passed
      · exact Or.inl (s2 hp).1
      · rcases hc with hc | ⟨m', hm', hf'⟩
        · left
          rcases s3 with s3 | ⟨hf', _⟩
          · rw [s3]; exact hc
          · rw [hp] at hf'; exact absurd hf' (by decide)
        · rcases List.mem_cons.mp hm' with he | hm'
          · rw [he, hp] at hf'; exact absurd hf' (by decide)
          · exact Or.inr ⟨m', hm', hf'⟩

theorem zero_toInt_le : 0 ≤ (0 : Int64).toInt := by
  rw [Int64.toInt_zero]
  exact Int.le_refl 0

/-- Rule 2, the earliest: the return goes to no step after any step a failed member names (`returnNamed`). -/
theorem groupReturnTarget_least (t : Task) {fallback : Int64} (hfb : 0 < fallback) (reports : List MemberReport) :
    ∀ m ∈ reports, m.passed = false → groupReturnTarget t fallback reports ≤ returnNamed t fallback m := by
  intro m hm hf
  rw [groupReturnTarget_fold, Int64.le_iff_toInt_le]
  exact (targetFold t hfb reports 0 zero_toInt_le).2.2.1 m hm hf

/-- Rule 2, named: where a member failed, the return goes to the step a failed member names. -/
theorem groupReturnTarget_named (t : Task) {fallback : Int64} (hfb : 0 < fallback) (reports : List MemberReport)
    (hf : ∃ m ∈ reports, m.passed = false) :
    ∃ m ∈ reports, m.passed = false ∧ groupReturnTarget t fallback reports = returnNamed t fallback m := by
  rw [groupReturnTarget_fold]
  obtain ⟨-, -, -, h4, h5⟩ := targetFold t hfb reports 0 zero_toInt_le
  rcases h4 with h4 | h4
  · have hpos := h5 (Or.inr hf)
    rw [h4, Int64.toInt_zero] at hpos
    exact absurd hpos (Int.lt_irrefl 0)
  · exact h4

/-! ## 3. A report that serves no run -/

theorem recovers_other {s : State} {r : Report} (hm : r.role ≠ Merger) : recoversByReceipt s r = false := by
  have hb : (r.role == Merger) = false := beq_eq_false_iff_ne.mpr hm
  unfold recoversByReceipt
  generalize taskIndex s.tasks r.task = p
  cases p
  simp [hb]

theorem servesNoRun_other {st : Stepping} {T : Task} {r : Report} (hm : r.role ≠ Merger) :
    servesNoRun st T r =
      refuse st 409 "HANDOFF_NO_RUN" (noRunWords st.s.issue st.s.generation (standing T) r.claimHolds) := by
  have hb : (r.role == Merger) = false := beq_eq_false_iff_ne.mpr hm
  unfold servesNoRun
  simp [recovers_other hm, hb]

theorem id_pure {α : Type} (x : α) : (pure x : Id α) = x := rfl

theorem id_run {α : Type} (x : Id α) : Id.run x = x := rfl

/-- Rule 3's answer, a merger's report included: where the report repeats no completion a receipt of this generation
says was taken (`recoversByReceipt`, answered 409 `HANDOFF_ALREADY_RECORDED`), it is refused 409 `HANDOFF_NO_RUN`. -/
theorem servesNoRun_noRun {st : Stepping} {T : Task} {r : Report} (hr : recoversByReceipt st.s r = false) :
    ∃ w, servesNoRun st T r = refuse st 409 "HANDOFF_NO_RUN" w := by
  unfold servesNoRun
  simp only [Id.run_pure, Id.run_bind, id_pure, id_run]
  split
  · rename_i hc
    rw [hr] at hc
    exact absurd hc Bool.false_ne_true
  · split
    · exact ⟨_, rfl⟩
    · exact ⟨_, rfl⟩

/-- `reportOn`'s rule 3 on any stepping a report starts from: the stepping its refusal leaves, its group kept. -/
theorem reportOn_noRun_fin {s : State} {t : Core.Time} {g : Option GroupTake} {r : Report} (h : NoRun s r) :
    reportOn { s, effects := [], «at» := t, group := g } r =
      reportOn.fin { s, effects := [], «at» := t, group := g }
        (servesNoRun { s, effects := [], «at» := t, group := g } (s.tasks.getD (taskIndex s.tasks r.task).1 default)
          r) := by
  obtain ⟨hF, h0, hf⟩ := h
  have f0 := Fresh.bools hF
  navigate [f0, beq_iff_eq.mpr h0, hf]

/-- Rule 3: a report no run serves is refused 409 `HANDOFF_NO_RUN` by one effect, and nothing else changes: the state
is the input's but for the allocator, so the key stays unspent (`applied`). This holds whether or not its task stands
at a group: a member's report is read at its place (`report`'s member branch), and the refusal puts the task back
where it stood. A merger's report is included where it repeats no completion a receipt of this generation says was
taken (`recoversByReceipt`, which Go's `servesNoRun`, `merger.go:33-41`, answers `HANDOFF_ALREADY_RECORDED`, also
unspent); a merger is no step of a plan's line, so no member of a group. -/
theorem report_noRun_refused {s : State} {t : Core.Time} {r : Report} (h : NoRun s r)
    (hm : r.role ≠ Merger ∨ (reportMember s r).2 = 0 ∧ recoversByReceipt s r = false) :
    (report s t r).1 = { s with lastEffect := s.lastEffect + 1 } ∧ (report s t r).1.applied = s.applied ∧
      (report s t r).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "HANDOFF_NO_RUN")] := by
  suffices hs : (report s t r).1 = { s with lastEffect := s.lastEffect + 1 } ∧
      (report s t r).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "HANDOFF_NO_RUN")] from ⟨hs.1, by rw [hs.1], hs.2⟩
  rcases hrm : reportMember s r with ⟨ti, m⟩
  by_cases hm0 : m = 0
  · have hser : report s t r = (reportOn { s, effects := [], «at» := t } r).out := by
      unfold report
      simp only [hrm, hm0, beq_self_eq_true, ↓reduceIte]
    have hrec : recoversByReceipt s r = false := by
      rcases hm with hm | ⟨_, hr⟩
      · exact recovers_other hm
      · exact hr
    obtain ⟨w, hw⟩ := servesNoRun_noRun (st := { s, effects := [], «at» := t })
      (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) hrec
    rw [hser, reportOn_noRun h, hw]
    exact ⟨rfl, rfl⟩
  · have hm : r.role ≠ Merger := by
      rcases hm with hm | ⟨h0, _⟩
      · exact hm
      · rw [hrm] at h0
        exact absurd h0 hm0
    cases hst : memberStanding (s.tasks.getD ti default) m
    · -- The member's task waits: `lateMember` reads rule 3 as `reportOn` does.
      have h0 : (r.serving == 0) = true := beq_iff_eq.mpr h.2.1
      rw [report_late hrm hm0 hst]
      unfold lateMember
      simp only [h0, Bool.or_true, Bool.true_or, ↓reduceIte]
      rw [reportOn_noRun h, servesNoRun_other hm]
      exact ⟨rfl, rfl⟩
    rw [report_member hrm hm0 hst]
    unfold memberStart
    have hS : NoRun { s with tasks := putTask s.tasks ti (memberView (s.tasks.getD ti default) m) } r := by
      obtain ⟨hF, h0, hf⟩ := h
      refine ⟨hF, h0, ?_⟩
      show (taskIndex (putTask s.tasks ti (memberView (s.tasks.getD ti default) m)) r.task).2 = true
      rw [taskIndex_of_map (map_id_view s.tasks ti m)]
      exact hf
    rw [reportOn_noRun_fin hS, servesNoRun_other hm]
    refine ⟨?_, rfl⟩
    have hr := view_restore s.tasks ti m
    show { s with
      tasks := putTask (putTask s.tasks ti (memberView (s.tasks.getD ti default) m)) ti
        { (putTask s.tasks ti (memberView (s.tasks.getD ti default) m)).getD ti default with
          «at» := (s.tasks.getD ti default).«at» },
      lastEffect := s.lastEffect + 1 } = _
    rw [hr]

/-- Outside the late-review case, an ended group's run no longer supplies a reportable member. -/
theorem report_lateMember_refused {s : State} {t : Core.Time} {r : Report} {ti : Nat} {m : Int64} (hF : Fresh s r)
    (hg : r.serving = s.generation) (hg' : r.generation = s.generation) (h0 : r.serving ≠ 0)
    (hrm : reportMember s r = (ti, m)) (hm0 : m ≠ 0) (hst : memberStanding (s.tasks.getD ti default) m = false)
    (hreview : lateMemberReview s (s.tasks.getD ti default) m r = false) :
    (report s t r).1 = { s with lastEffect := s.lastEffect + 1 } ∧ (report s t r).1.applied = s.applied ∧
      (report s t r).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code, f.refuse.words)) =
        [(EffectRefuse, 409, "HANDOFF_NO_RUN", lateMemberRefusedWords s.issue (s.tasks.getD ti default).id r.role)] := by
  suffices hs : (report s t r).1 = { s with lastEffect := s.lastEffect + 1 } ∧
      (report s t r).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code, f.refuse.words)) =
        [(EffectRefuse, 409, "HANDOFF_NO_RUN", lateMemberRefusedWords s.issue (s.tasks.getD ti default).id r.role)] from
    ⟨hs.1, by rw [hs.1], hs.2⟩
  have c1 : decide (r.returnTo < 0) = false := decide_eq_false (Fresh.bools hF)
  have c2 : (r.serving == 0) = false := beq_eq_false_iff_ne.mpr h0
  have c3 : (r.serving != s.generation) = false := by simp [hg]
  have c4 : (r.generation != s.generation) = false := by simp [hg']
  rw [report_late hrm hm0 hst]
  unfold lateMember
  simp only [c1, c2, c3, c4, Bool.or_false, Bool.false_eq_true, ↓reduceIte, reportMember_place hrm hm0, hreview]
  exact ⟨rfl, rfl⟩

/-! ## 4. A completion with no fail passes for the group -/

/-- Rule 4: a member that is no reviewer passes exactly where its row completed with no fail. -/
theorem readMember_passed {st : Stepping} {t : Task} {p : Int64}
    (hp : ((stepAt t p).1.phase != Reviewing) = true) :
    (readMember st t p).passed = rowPasses (rowAt st.s.rows t.id p (stepAt t p).1.role) := by
  unfold readMember
  simp only [hp, ↓reduceIte]

/-! ## Witnesses, each with its control or planted fault -/

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

def planStep : LineStep :=
  { (default : LineStep) with
    phase := Planning, role := Planner, claim := "p", type := TypePlanning }

/-- A step of a role of the deployment's, of the type review, at the step phase. -/
def roleStep (role claim : String) : LineStep :=
  { (default : LineStep) with
    phase := StepPhase, role, claim, type := TypeReview }

/-- Task `a`: its implementation, then its tester and its reviewer joined, both of agent `k`. It stands at its group. -/
def waitTask : Task :=
  { (default : Task) with
    id := "a", «at» := 2, state := TaskRunning,
    line := [implStep,
      { (default : LineStep) with
        phase := Testing, role := Tester, claim := "t", agent := "k" },
      { (default : LineStep) with
        phase := Reviewing, role := Reviewer, claim := "v", agent := "k", together := true }] }

def waitState : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 1, owner := "L-1/architect", tasks := [waitTask] }

/-- The implementer's report the group's work follows. -/
def work : Handoff :=
  { (default : Handoff) with
    word := "implementation", role := Implementer, head := "h1", body := "{\"impl\":1}" }

/-- The group's entry from the implementer's pass. -/
def entered : Stepping := enterGroup { s := waitState, effects := [], «at» := 100 } waitTask false work "" default

/-- The `await_agent` effects a stepping emitted, in order. -/
def awaits (st : Stepping) : List Effect := st.effects.filter (·.kind == EffectAwaitAgent)

/-- The state a reload gives: the agent queue read back from the kept `await_agent` effects alone. -/
def reloaded (st : Stepping) : State := { st.s with agentWaiters := (awaits st).map waiterOfAwait }

/-- The tester's start was given and its report taken: its start owed no more and the group holding its report. -/
def testerDone (s : State) : State :=
  { s with owed := [], tasks := s.tasks.map fun t => { t with groupTaken := [2] } }

/-- The start the reviewer gets once its agent is free, from the reloaded queue. -/
def freed : Stepping :=
  let s := testerDone (reloaded entered)
  startWaitingMembers { s, effects := [], «at» := 300 } 0 s.agentWaiters

#eval ((awaits entered).map (·.owe.place), entered.s.agentWaiters.length, (entered.s.tasks.getD 0 default).wait,
  entered.effects.map (·.kind), invalidAgentWait entered.s (entered.s.agentWaiters.getD 0 default),
  freed.effects.map (·.kind), (freed.effects.filter (·.kind == EffectOweTask)).map (·.owe.place),
  freed.s.agentWaiters.length)

/-- Rule 1's witness. The reviewer, whose agent the tester holds, waits for it at its own place 3 with its start whole
(the implementer's report); the task waits for nothing; the queue is the one its `await_agent` opens, so a reload gives
it back; the wait is valid while its member stands; and once the agent is free, the reviewer's start is owed from that
wait, at place 3, with the implementer's report. -/
theorem member_wait_reloads :
    (awaits entered).map (·.owe.place) = [3] ∧
    (awaits entered).map (·.owe.report) = [work] ∧
    (entered.s.tasks.getD 0 default).wait = "" ∧
    entered.s.agentWaiters = (awaits entered).map waiterOfAwait ∧
    reloaded entered = entered.s ∧
    invalidAgentWait entered.s (entered.s.agentWaiters.getD 0 default) = "" ∧
    ((freed.effects.filter (·.kind == EffectOweTask)).map fun f => (f.owe.place, f.owe.report, f.owe.fromAgentWait)) =
      [(3, work, true)] ∧
    freed.s.agentWaiters = [] := by
  decide +kernel

/-- The task of the control: the reviewer's agent is its own (`m`). -/
def freeTask : Task :=
  { waitTask with
    line := waitTask.line.set 2 { (waitTask.line.getD 2 default) with agent := "m" } }

/-- Rule 1's control: where the reviewer's agent is its own, it starts with the tester at the group's entry and waits
for nothing. -/
theorem member_free_starts :
    awaits (enterGroup { s := { waitState with tasks := [freeTask] }, effects := [], «at» := 100 } freeTask false work
      "" default) = [] := by
  decide +kernel

/-- Task `a`: planner, implementer, then a checker and a critic joined. It stands at its group, whose two reports the
group took, and keeps `returnTo` as the step its failures of members that are no reviewers return to. -/
def groupTask (returnTo : Int64) : Task :=
  { (default : Task) with
    id := "a", «at» := 3, state := TaskRunning, groupTaken := [3, 4], groupReturnTo := returnTo,
    line := [planStep, implStep, roleStep "checker" "c", { roleStep "critic" "r" with together := true }] }

def failRow (place : Int64) (role claim head : String) (completed : Core.Time) : Row :=
  { (default : Row) with
    task := "a", place, role, claim, commit := head, verdict := VerdictFail, summary := "fails", completed }

def passRow (place : Int64) (role claim head : String) (completed : Core.Time) : Row :=
  { (default : Row) with
    task := "a", place, role, claim, commit := head, verdict := VerdictPass, summary := "passes", completed }

def groupState (returnTo : Int64) (rows : List Row) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 1, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", number := 12, task := "a" },
    tasks := [groupTask returnTo], rows }

/-- The critic failed at `h1`, before a push, naming the planner (1); the checker failed at `h2`, naming none, which
returns to the implementer (2): the group keeps the earliest, 1. -/
def staleNamed : State :=
  groupState 1 [failRow 3 "checker" "c" "h2" 300, failRow 4 "critic" "r" "h1" 200]

def settled (s : State) : Stepping := settleGroup { s, effects := [], «at» := 400 } 0 s.agentWaiters

/-- The members a stepping starts again: the place of each task it owes. -/
def owedPlaces (st : Stepping) : List Int64 :=
  (st.effects.filter (·.kind == EffectOweTask)).map (·.owe.place)

/-- The planted fault, `rerunMembers` before the one-step rule: only the stale members run again, and the group keeps
the step it holds. -/
def rerunKeeps (st : Stepping) (ti : Nat) (stale : List MemberReport) (reason : String) : Stepping :=
  let t := st.s.tasks.getD ti default
  let t := { t with groupTaken := t.groupTaken.filter (fun p => !stale.any (·.place == p)) }
  rerunEach { st with s.tasks := putTask st.s.tasks ti t } ti (stale.map fun m => (m, reason))

#eval (owedPlaces (settled staleNamed), ((settled staleNamed).s.tasks.getD 0 default).groupTaken,
  ((settled staleNamed).s.tasks.getD 0 default).groupReturnTo)

/-- Rule 2's witness of a stale report. The critic's report is of `h1`, not the group's head `h2`, and it is a failure
the group keeps one step for: both members run again on `h2`, and the group keeps no step and no report. The planted
fault keeps the planner (1) the stale failure named. -/
theorem stale_failure_reruns_both :
    owedPlaces (settled staleNamed) = [3, 4] ∧
    ((settled staleNamed).s.tasks.getD 0 default).groupTaken = [] ∧
    ((settled staleNamed).s.tasks.getD 0 default).groupReturnTo = 0 ∧
    ((rerunKeeps { s := staleNamed, effects := [], «at» := 400 } 0
      [readMember { s := staleNamed, effects := [], «at» := 400 } (groupTask 1) 4] "").s.tasks.getD 0
        default).groupReturnTo = 1 := by
  decide +kernel

/-- The group after both members reported again on `h2`: the critic passed, and the checker failed, its failure
returning to `returnTo`, the step the group keeps. -/
def reported (returnTo : Int64) : State :=
  groupState returnTo [failRow 3 "checker" "c" "h2" 500, passRow 4 "critic" "r" "h2" 450]

#eval (((settled (reported 1)).s.tasks.getD 0 default).«at», ((settled (reported 1)).s.tasks.getD 0 default).pass,
  ((settled (reported 2)).s.tasks.getD 0 default).«at», owedPlaces (settled (reported 2)))

/-- Rule 2's witness of the return. Every report is of `h2`: the task returns once (its count of returns raised by one)
to the step the group keeps, the planner (1) or the implementer (2), owing that step's start, carrying both members'
reports. Under the fault, which kept the planner the stale failure named, the second case returns to the planner. -/
theorem return_to_earliest_named :
    ((settled (reported 1)).s.tasks.getD 0 default).«at» = 1 ∧
    ((settled (reported 1)).s.tasks.getD 0 default).pass = 1 ∧
    ((settled (reported 2)).s.tasks.getD 0 default).«at» = 2 ∧
    ((settled (reported 2)).s.tasks.getD 0 default).pass = 1 ∧
    owedPlaces (settled (reported 2)) = [2] ∧
    ((settled (reported 2)).effects.filter (·.kind == EffectOweTask)).map (fun f => f.owe.groupReports.map (·.place))
      = [[3, 4]] := by
  decide +kernel

/-- `a`'s group decided a return held at the gate, its settle run: `a` waits for its attestation at the group's first
member and no member's run is open. -/
def heldState : State :=
  { (groupState 0 [passRow 3 "checker" "c" "h2" 300, failRow 4 "critic" "r" "h2" 310]) with
    tasks := [{ groupTask 0 with «at» := 3, groupTaken := [], wait := WaitAttestation }],
    runs := [{ (default : Run) with task := "a", place := 3, role := "checker", claim := "c", entry := 1, given := true },
             { (default : Run) with task := "a", place := 4, role := "critic", claim := "r", entry := 1, given := true }],
    applied := [{ key := "earlier", report := "{}" }] }

/-- The checker's report sent again after the settle, naming `serving`: 0, or the generation of the run the settle
ended, as the route's `claimServes` gives it. -/
def resent (serving : Int64) : Report :=
  { (default : Report) with
    key := "checker-again", claim := "c", role := "checker", task := "a", generation := 1, serving, entry := 1,
    commit := "h2", verdict := VerdictPass, summary := "passes" }

/-- Rule 3's witness. The checker's report sent again after its group's settle, naming no run or the generation of the
run the settle ended, is refused `HANDOFF_NO_RUN`, its key unspent and no task changed. The control: the same report,
of the ended run's generation, to the group while it stands (its task waiting for nothing) is read as its member's,
not refused. -/
theorem late_report_no_run :
    (step heldState (NewReport 600 (resent 0))).2.map (·.refuse.code) = ["HANDOFF_NO_RUN"] ∧
    (step heldState (NewReport 600 (resent 0))).1.tasks = heldState.tasks ∧
    (step heldState (NewReport 600 (resent 0))).1.applied = heldState.applied ∧
    (step heldState (NewReport 600 (resent 1))).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "HANDOFF_NO_RUN")] ∧
    (step heldState (NewReport 600 (resent 1))).1.tasks = heldState.tasks ∧
    (step heldState (NewReport 600 (resent 1))).1.applied = heldState.applied ∧
    (step { heldState with tasks := heldState.tasks.map ({ · with wait := "" }) } (NewReport 600 (resent 1))).2.all
      (fun f => f.refuse.code != "HANDOFF_NO_RUN") = true := by
  decide +kernel

/-- Task `a`: its implementation, then a checker and a planner joined; both reported at `h2`, the checker its pass and
the planner its completion, which carries no verdict. -/
def passTask : Task :=
  { (default : Task) with
    id := "a", «at» := 2, state := TaskRunning, groupTaken := [2, 3],
    line := [implStep, roleStep "checker" "c", { planStep with together := true }] }

def plannedRow : Row :=
  { (default : Row) with
    task := "a", place := 3, role := Planner, claim := "p", commit := "h2", summary := "planned", completed := 310 }

def passState : State :=
  { (groupState 0 [passRow 2 "checker" "c" "h2" 300, plannedRow]) with
    tasks := [passTask] }

/-- Rule 4's witness. The planner's completion with no verdict passes (`rowPasses`), where the rule before
(`verdict == pass`) failed it; the group moves on past its last member, with no return. -/
theorem completion_passes :
    (readMember { s := passState, effects := [], «at» := 400 } passTask 3).passed = true ∧
    (plannedRow.verdict == VerdictPass) = false ∧
    ((settled passState).s.tasks.getD 0 default).pass = 0 ∧
    ((settled passState).s.tasks.getD 0 default).state ≠ TaskRunning := by
  decide +kernel

/-! ## The restated agent-wait rules: witnesses with their controls -/

/-- The state the reviewer's own wait starts from: `a` at its group (the tester at 2 taken), the reviewer, of the
tester's agent `k`, waiting in the agent queue at its own place 3, `a` waiting for nothing. -/
def memberWaiting : State := testerDone (reloaded entered)

/-- The reviewer's held start, as the queue holds it. -/
def reviewerWait : AgentWaiter := memberWaiting.agentWaiters.getD 0 default

/-- An agent-available fact of generation 1 on `memberWaiting`. -/
def availableOut : State × List Effect := agentAvailable memberWaiting 300 1 none

#eval (reviewerWait.place, (memberWaiting.tasks.getD 0 default).«at», (memberWaiting.tasks.getD 0 default).wait,
  staleWait memberWaiting reviewerWait, availableOut.2.map (·.kind),
  (availableOut.2.filter (·.kind == EffectOweTask)).map (·.owe.place))

/-- The restated `StartFrom`'s member case on a concrete state: the copy's agent-available fact starts the reviewer at
its own place 3, from its wait (`fromAgentWait`), with the implementer's report, while `a` stays at 2 waiting for
nothing; the old `StartFrom` stated the owe at the task's place 2, which the copy does not emit. -/
theorem available_starts_member :
    reviewerWait.place = 3 ∧ (memberWaiting.tasks.getD 0 default).«at» = 2 ∧
    memberStanding (memberWaiting.tasks.getD 0 default) 3 = true ∧
    (availableOut.2.filter (·.kind == EffectOweTask)).map (fun f => (f.owe.place, f.owe.report, f.owe.fromAgentWait)) =
      [(3, work, true)] ∧
    (availableOut.1.tasks.getD 0 default).«at» = 2 ∧ (availableOut.1.tasks.getD 0 default).wait = "" ∧
    availableOut.1.agentWaiters = [] := by
  decide +kernel

/-- The control: the same wait, but as `a`'s own wait at its place 2 (`a` waits for its agent there, so no member
stands at 3): the start owes at the task's place, as the old `StartFrom` stated for every start. -/
def ownWaiting : State :=
  { memberWaiting with
    tasks := memberWaiting.tasks.map ({ · with «at» := 3, wait := WaitAgent }) }

def ownOut : State × List Effect := agentAvailable ownWaiting 300 1 none

#eval (memberStanding (ownWaiting.tasks.getD 0 default) 3, staleWait ownWaiting reviewerWait, ownOut.2.map (·.kind),
  (ownOut.2.filter (·.kind == EffectOweTask)).map (·.owe.place))

theorem available_starts_own :
    memberStanding (ownWaiting.tasks.getD 0 default) 3 = false ∧
    (ownOut.2.filter (·.kind == EffectOweTask)).map (·.owe.place) = [(ownWaiting.tasks.getD 0 default).«at»] := by
  decide +kernel

/-- The restated `staleWait` on a concrete state: the reviewer's own wait is fresh while its member stands, where the
old rule (`KeepsWaitAt` alone: the task waits for its agent at the wait's place) called it superseded. The control:
once `a` waits for its attestation, the member no longer stands and the wait is superseded. -/
theorem staleWait_member :
    staleWait memberWaiting reviewerWait = "" ∧
    ¬ KeepsWaitAt (memberWaiting.tasks.getD 0 default) reviewerWait.place ∧
    staleWait { memberWaiting with tasks := memberWaiting.tasks.map (fun t => { t with wait := WaitAttestation }) }
      reviewerWait = Core.EntrySuperseded := by
  decide +kernel

/-! ## Two stale members of one agent -/

/-- Task `a` stands at its group of a tester and a reviewer joined, both of agent `k`; both reported at `h1`, the
group took both reports and both runs stand (a member's run stands while its group runs); the pull request is at
`h2`. -/
def twoStaleTask : Task := { waitTask with groupTaken := [2, 3] }

def twoStale : State :=
  { waitState with
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", number := 12, task := "a" },
    tasks := [twoStaleTask],
    rows := [{ (default : Row) with
               task := "a", place := 2, role := Tester, claim := "t", commit := "h1", verdict := VerdictPass,
               summary := "passes", completed := 200 },
             { (default : Row) with
               task := "a", place := 3, role := Reviewer, claim := "v", commit := "h1", completed := 210,
               decision := { (default : ReviewDecision) with state := DecisionApproved, head := "h1" } }],
    runs := [{ (default : Run) with task := "a", place := 2, role := Tester, claim := "t", entry := 1, given := true },
             { (default : Run) with task := "a", place := 3, role := Reviewer, claim := "v", entry := 1, given := true }],
    openRuns := [{ (default : OpenRun) with
                   task := "a", place := 2, role := Tester, claim := "t", entry := 1, generation := 1 },
                 { (default : OpenRun) with
                   task := "a", place := 3, role := Reviewer, claim := "v", entry := 1, generation := 1 }] }

/-- The settle of the pull request's move to `h2`: both reports are of another head, so both members run again. -/
def twoStaleSettled : Stepping := settled twoStale

/-- The agent-available fact after it. -/
def twoStaleAvailable : State × List Effect := agentAvailable twoStaleSettled.s 500 1 none

#eval (owedPlaces twoStaleSettled, twoStaleSettled.s.agentWaiters.map (·.place),
  twoStaleSettled.effects.map (·.kind), twoStaleAvailable.2.map (·.kind),
  (twoStaleAvailable.2.filter (·.kind == EffectOweTask)).map (·.owe.place))

/-- The planted fault, `rerunMembers` before `endRerunRuns`: the rerun members' reported runs stay open, so each
member reads the other's ended run as holding their one agent (`groupAgentRunning`). -/
def rerunNoEnd (st : Stepping) (ti : Nat) (reports stale : List MemberReport) (head : String) : Stepping :=
  let reruns := rerunsOf reports stale "r" "a"
  let t := rerunTask (st.s.tasks.getD ti default) reruns (stale.any namesReturn)
  rerunEach { st with s.tasks := putTask st.s.tasks ti t } ti reruns

def twoStaleStart : Stepping := { s := twoStale, effects := [], «at» := 400 }

def twoStaleFault : Stepping :=
  rerunNoEnd twoStaleStart 0 (reportsAt twoStaleStart 0) (staleAt twoStaleStart 0) (headAt twoStaleStart 0)

/-- Two stale members of one agent take turns (R25, "a step whose agent does another step starts at that head when its
agent is free"; Go's `TestTwoRerunMembersOfOneAgentTakeTurns`): the tester starts at once and the reviewer waits for
their agent. The control, the planted fault `rerunNoEnd`: both wait for each other's ended run, and the next
agent-available fact starts neither. -/
theorem twoStale_take_turns :
    owedPlaces twoStaleSettled = [2] ∧ twoStaleSettled.s.agentWaiters.map (·.place) = [3] ∧
    owedPlaces twoStaleFault = [] ∧ twoStaleFault.s.agentWaiters.map (·.place) = [2, 3] ∧
    ((agentAvailable twoStaleFault.s 500 1 none).2.filter (·.kind == EffectOweTask)).length = 0 := by
  decide +kernel

/-- info: 'Workflow.JoinRules.waitMember_reloads' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitMember_reloads

/-- info: 'Workflow.JoinRules.waitMember_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitMember_valid

/-- info: 'Workflow.JoinRules.settleGroup_stale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleGroup_stale

/-- info: 'Workflow.JoinRules.rerunsOf_namesReturn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerunsOf_namesReturn

/-- info: 'Workflow.JoinRules.settleGroup_return' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleGroup_return

/-- info: 'Workflow.JoinRules.groupReturnTarget_least' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms groupReturnTarget_least

/-- info: 'Workflow.JoinRules.groupReturnTarget_named' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms groupReturnTarget_named

/-- info: 'Workflow.JoinRules.report_noRun_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_noRun_refused

/-- info: 'Workflow.JoinRules.member_wait_reloads' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_wait_reloads

/-- info: 'Workflow.JoinRules.stale_failure_reruns_both' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_failure_reruns_both

/-- info: 'Workflow.JoinRules.return_to_earliest_named' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms return_to_earliest_named

/-- info: 'Workflow.JoinRules.late_report_no_run' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms late_report_no_run

/-- info: 'Workflow.JoinRules.completion_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms completion_passes

/-- info: 'Workflow.JoinRules.report_lateMember_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_lateMember_refused

/-- info: 'Workflow.JoinRules.readMember_passed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readMember_passed

/-- info: 'Workflow.JoinRules.returnGroup_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnGroup_once

/-- info: 'Workflow.JoinRules.returnGroup_onMain' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnGroup_onMain

/-- info: 'Workflow.JoinRules.rerunTask_clears' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerunTask_clears

/-- info: 'Workflow.JoinRules.rerunsOf_stale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerunsOf_stale

/-- info: 'Workflow.JoinRules.servesNoRun_noRun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms servesNoRun_noRun

/-- info: 'Workflow.JoinRules.member_free_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_free_starts

namespace JoinedLateReview

private def testing : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true, type := TypeTesting }

private def reviewing : LineStep :=
  { (default : LineStep) with
    phase := Reviewing, role := Reviewer, claim := "v", attests := true, type := TypeReview, together := true }

private def input : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskRunning, pass := 1,
    passedHead := "a1", joinedHead := "a1", pullState := PullRequestOpen, pullHead := "a1" }

private def integration : Task :=
  { (default : Task) with
    id := "c", line := [testing, reviewing], «at» := 1, state := TaskRunning, needs := ["a"],
    wait := WaitAttestation, joinedHead := "c1", joinedInputs := [{ key := "a", head := "a1" }],
    joinAttempt := 1, pullState := PullRequestOpen, pullHead := "c1" }

private def review : Report :=
  { (default : Report) with
    key := "late-review", claim := "v", role := Reviewer, task := "c", serving := 3, generation := 3, entry := 1,
    commit := "c1", body := "{\"review\":1}", record := "review-rec", version := 1, session := "reviewer" }

private def pull : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "c1", task := "c", mergeState := "clean" }

private def implementerRun : Run :=
  { (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true }

private def reviewerRun : Run :=
  { (default : Run) with task := "c", place := 2, role := Reviewer, claim := "v", entry := 1, given := true }

private def decision : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionChangesRequested, head := "c1", body := "fix a" }

private def reviewerRow : Row :=
  { (default : Row) with task := "c", place := 2, role := Reviewer, decision }

private def failedInput : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "c", position := 2, entry := 1, attempt := 1,
    sourceHead := "a1", readHead := "c1", verdict := VerdictFail }

private def afterReturn : State :=
  { (default : State) with
    issue := "L-7", generation := 3, attests := true, tasks := [input, integration], pullRequest := pull,
    runs := [implementerRun, reviewerRun], rows := [reviewerRow], evidence := [failedInput] }

private def serial : State :=
  { afterReturn with tasks := [input, { integration with «at» := 2, line := [testing, { reviewing with together := false }] }] }

private def taken : State × List Effect := report afterReturn 200 review

theorem tellsAndSpends :
    (taken.1.applied.map (·.key)) = ["late-review"] ∧ taken.2.map (·.kind) = [EffectLateReview, EffectReportStep] ∧
    (taken.2.headD default).late.task = "a" ∧ ((taken.1.tasks.getD 1 default).«at» = 1) := by
  decide +kernel

theorem refutesLateMemberRefused :
    Fresh afterReturn review ∧ review.serving = afterReturn.generation ∧ review.generation = afterReturn.generation ∧
    review.serving ≠ 0 ∧ reportMember afterReturn review = (1, 2) ∧ (2 : Int64) ≠ 0 ∧
    memberStanding integration 2 = false ∧ lateMemberReview afterReturn integration 2 review = true ∧
    taken.1.applied.map (·.key) ≠ afterReturn.applied.map (·.key) := by
  decide +kernel

theorem serialControl :
    (reportMember serial review).2 = 0 ∧ ((report serial 200 review).2.map (·.kind)) = [EffectLateReview, EffectReportStep] ∧
    ((report serial 200 review).2.headD default).late.task = "a" := by
  decide +kernel

/-- info: 'Workflow.JoinRules.JoinedLateReview.tellsAndSpends' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tellsAndSpends

/--
info: 'Workflow.JoinRules.JoinedLateReview.refutesLateMemberRefused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms refutesLateMemberRefused

/-- info: 'Workflow.JoinRules.JoinedLateReview.serialControl' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms serialControl

end JoinedLateReview

namespace TakenMemberWait

private def tester : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "test" }

private def reviewer : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r", agent := "review", together := true }

private def task (taken : Bool) : Task :=
  { (default : Task) with
    id := "a", «at» := 1, state := TaskRunning, line := [tester, reviewer]
    groupTaken := if taken then [2] else [] }

private def before (t : Task) : Stepping :=
  { s := { (default : State) with issue := "L-1", generation := 1, tasks := [t] }, effects := [], «at» := 100 }

private def start (s : State) (t : Task) (p : Int64) : Owe :=
  { (default : Owe) with claim := claimOf s t p }

private def held (taken : Bool) : Stepping :=
  let T := task taken
  let B := before T
  waitMember B T 2 reviewer (start B.s T 2) 100

private def loadedWait (taken : Bool) : AgentWaiter :=
  waiterOfAwait ((held taken).effects.getD 0 default)

set_option maxRecDepth 1024 in
/-- A standing member can already have a taken report. All the other validity premises still hold. -/
theorem taken_refutes :
    let T := task true
    let B := before T
    let w := loadedWait true
    let out := held true
    w = out.s.agentWaiters.getD 0 default ∧ out.effects.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    w.generation = B.s.generation ∧ taskIndex B.s.tasks w.task = (0, true) ∧
    memberStanding (B.s.tasks.getD 0 default) w.place = true ∧ (B.s.tasks.getD 0 default).state = TaskRunning ∧
    grouped (B.s.tasks.getD 0 default) = true ∧ (B.s.tasks.getD 0 default).wait = "" ∧
    (groupOf (B.s.tasks.getD 0 default)).contains 2 = true ∧ tookReport (B.s.tasks.getD 0 default) 2 = true ∧
    stepAt (B.s.tasks.getD 0 default) w.place = (reviewer, true) ∧ reviewer.role = w.role ∧
    claimOf B.s (B.s.tasks.getD 0 default) w.place = w.claim ∧
    w.agent = (agentOfStep reviewer w.claim).planned ∧ w.claimAgent = (agentOfStep reviewer w.claim).claim ∧
    w.start.task = w.task ∧ w.start.place = w.place ∧ w.start.role = w.role ∧ w.start.claim = w.claim ∧
    w.start.phase = reviewer.phase ∧ w.place = 2 ∧ w.episode ≠ 0 ∧
    invalidAgentWait B.s w = Core.EntrySuperseded ∧
    invalidAgentWait { out.s with agentWaiters := [] } w = Core.EntrySuperseded := by
  decide +kernel

/-- Removing only the taken report keeps the same member and makes the wait valid. -/
theorem untaken_control :
    let T := task false
    let out := held false
    let w := loadedWait false
    w = loadedWait true ∧ memberStanding T w.place = true ∧ tookReport T w.place = false ∧
    invalidAgentWait { out.s with agentWaiters := [] } w = "" := by
  decide +kernel

/-- A held start at a step outside a group remains valid. -/
theorem serial_control :
    let step := { reviewer with together := false }
    let T := { task false with line := [step] }
    let B := before T
    let out := waitAgent B T step (start B.s T 1) 100
    let w := out.s.agentWaiters.getD 0 default
    grouped T = false ∧ out.effects.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧ w.episode ≠ 0 ∧
    invalidAgentWait out.s w = "" := by
  decide +kernel

/-- info: 'Workflow.JoinRules.TakenMemberWait.taken_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms taken_refutes
/-- info: 'Workflow.JoinRules.TakenMemberWait.untaken_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms untaken_control
/-- info: 'Workflow.JoinRules.TakenMemberWait.serial_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms serial_control

end TakenMemberWait

end Workflow.JoinRules
