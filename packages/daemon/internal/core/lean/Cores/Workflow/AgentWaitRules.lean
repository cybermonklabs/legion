import Cores.Workflow.Step

/-!
# The rules of a held start: busy, ready and stale

doc.go's rules for an agent that is busy at an entry (lines 597-603, and 86-89 for the places that wait), a held start
that may start (333-336, 341-343) and a held start that is stale (339-340), stated from the rules and proved equal to
the copy's readings `agentBusy`, `agentWaitReady` and `invalidAgentWait`. Where a rule names "the task"
of a held start, it is the first task with the start's id (`taskWithId`), as the copy finds it.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-- The task with id `id`: the first one in `s.tasks`. -/
def taskWithId (s : State) (id : String) : Option Task := s.tasks.find? (·.id == id)

/-- `t` still waits for an agent at `place`, in a state that keeps a held start. -/
def KeepsWaitAt (t : Task) (place : Int64) : Prop :=
  t.wait = WaitAgent ∧ t.«at» = place ∧
    (t.state = TaskRunning ∨ t.state = TaskAwaitingChildren ∨ t.state = TaskHeldForChildren ∨ t.state = TaskHeld)

instance (t : Task) (place : Int64) : Decidable (KeepsWaitAt t place) := by unfold KeepsWaitAt; infer_instance

/-- `t`'s step at `w`'s place still wants `w`: its role and claim, and for a held start the agents and the start
`w` records. -/
def WantsWait (s : State) (t : Task) (w : AgentWaiter) : Prop :=
  (stepAt t w.place).2 = true ∧ (stepAt t w.place).1.role = w.role ∧ claimOf s t w.place = w.claim ∧
    (w.episode ≠ 0 → w.agent = (agentOfStep (stepAt t w.place).1 w.claim).planned ∧
      w.claimAgent = (agentOfStep (stepAt t w.place).1 w.claim).claim ∧ w.start.task = w.task ∧
      w.start.place = w.place ∧ w.start.role = w.role ∧ w.start.claim = w.claim ∧
      w.start.phase = (stepAt t w.place).1.phase)

instance (s : State) (t : Task) (w : AgentWaiter) : Decidable (WantsWait s t w) := by
  unfold WantsWait; infer_instance

/-- The word the held start `w` is stale by in `s` (doc.go 382-383), `""` where it is not stale: a prior
generation's by `RunEnd`; else, of the task with its id, none by `TaskWithdrawn`, one that no longer waits for an
agent at its place by `EntrySuperseded`, and one whose step there no longer wants it by `NoLongerWanted`. -/
def staleWait (s : State) (w : AgentWaiter) : Core.Withdrawal :=
  if w.generation ≠ s.generation then Core.RunEnd
  else match taskWithId s w.task with
    | none => Core.TaskWithdrawn
    | some t =>
      if let some read := w.start.auxiliaryRead then
        if auxiliaryWaitCurrent s w read then "" else Core.NoLongerWanted
      else
        if ¬ KeepsWaitAt t w.place then Core.EntrySuperseded
        else if ¬ WantsWait s t w then Core.NoLongerWanted
        else ""

/-- `a` and `b` are one agent: the same logical agent or the same claim agent, not empty. -/
def SameAgent (a b : AgentIdentity) : Prop :=
  a.planned ≠ "" ∧ a.planned = b.planned ∨ a.claim ≠ "" ∧ a.claim = b.claim

instance (a b : AgentIdentity) : Decidable (SameAgent a b) := by unfold SameAgent; infer_instance

/-- The place whose step `u` runs: its own, or, for a task held for its children at the merge outside its owner's
retro, its last implementing place. -/
def runPlace (u : Task) : Int64 :=
  if (stepAt u u.«at»).2 = true ∧ u.state = TaskHeldForChildren ∧ (stepAt u u.«at»).1.phase = Merging ∧
      u.ownersRetro = false then lastImplementation u
  else u.«at»

/-- A task other than `except` runs a step under the agent `a`: one of the running agents, where `s` knows them;
else a task running, held or held for its children, waiting for nothing, at a step that is neither the owner's
nor the merge. -/
def RunsUnder (s : State) (except : String) (a : AgentIdentity) : Prop :=
  if s.runningAgentsKnown = true then
    ∃ o ∈ s.runningAgents, o.task ≠ except ∧ SameAgent a ⟨o.agent, o.claimAgent⟩
  else
    ∃ u ∈ s.tasks, (stepAt u (runPlace u)).2 = true ∧ u.id ≠ except ∧
      (u.state = TaskRunning ∨ u.state = TaskHeld ∨ u.state = TaskHeldForChildren) ∧ u.wait = "" ∧
      (stepAt u (runPlace u)).1.owner = false ∧
      (stepAt u (runPlace u)).1.phase ≠ Merging ∧
      SameAgent a (agentOfStep (stepAt u (runPlace u)).1 (claimOf s u (runPlace u)))

instance (s : State) (except : String) (a : AgentIdentity) : Decidable (RunsUnder s except a) := by
  unfold RunsUnder; infer_instance

/-- Another task's merger holds `a` while the task stands at its merge, running or held and not
waiting, if the merge needs a merger. The running-agent snapshot does not record this hold. -/
def MergerHeld (s : State) (except : String) (a : AgentIdentity) : Prop :=
  ∃ u ∈ s.tasks, u.id ≠ except ∧ (stepAt u u.«at»).2 = true ∧
    (stepAt u u.«at»).1.phase = Merging ∧ (u.state = TaskRunning ∨ u.state = TaskHeld) ∧
    u.wait = "" ∧ startsNoMerger s u = false ∧
    SameAgent a (agentOfStep (stepAt u u.«at»).1 (claimOf s u u.«at»))

instance (s : State) (except : String) (a : AgentIdentity) : Decidable (MergerHeld s except a) := by
  unfold MergerHeld; infer_instance

/-- An auxiliary run can hold the agent of any step. Otherwise a merge checks other merges and
an ordinary step checks the running agents. -/
def HoldsForStep (s : State) (except : String) (step : LineStep) (a : AgentIdentity) : Prop :=
  auxiliaryAgentHeld s a = true ∨ (if step.phase = Merging then MergerHeld s except a else RunsUnder s except a)

instance (s : State) (except : String) (step : LineStep) (a : AgentIdentity) :
    Decidable (HoldsForStep s except step a) := by unfold HoldsForStep; infer_instance

/-- A current, non-stale waiter reserves its agent unless its task owns the child wait.
A task's own auxiliary waiter counts; an ordinary waiter for that same task does not. -/
def WaitsFor (s : State) (except : String) (a : AgentIdentity) : Prop :=
  if s.runningAgentsKnown = true then
    ∃ w ∈ s.agentWaiters, (w.task ≠ except ∨ w.start.auxiliaryRead.isSome = true) ∧
      w.generation = s.generation ∧ s.childrenWait.owner ≠ w.task ∧ staleWait s w = "" ∧ SameAgent a ⟨w.agent, w.claimAgent⟩
  else
    ∃ u ∈ s.tasks, u.id ≠ except ∧ (stepAt u u.«at»).2 = true ∧ u.state = TaskRunning ∧ u.wait = WaitAgent ∧
      SameAgent a (agentOfStep (stepAt u u.«at»).1 (claimOf s u u.«at»))

instance (s : State) (except : String) (a : AgentIdentity) : Decidable (WaitsFor s except a) := by
  unfold WaitsFor; infer_instance

/-- A step of a task with an id and a claim waits for its agent when another task holds it or already waits for it
(doc.go 597-603, 86-89). Owner steps and merges that start no merger do not wait. A merge that needs a merger
checks the holds of other merges (D4); other steps, including the implementer's retro (R13), check the holds of
the running agents. -/
def AgentBusyUnder (s : State) (t : Task) (step : LineStep) (claim : String) (a : AgentIdentity) : Prop :=
  t.id ≠ "" ∧ claim ≠ "" ∧ ¬ (step.phase = Merging ∧ startsNoMerger s t = true) ∧ step.owner = false ∧
    (HoldsForStep s t.id step a ∨ WaitsFor s t.id a)

instance (s : State) (t : Task) (step : LineStep) (claim : String) (a : AgentIdentity) :
    Decidable (AgentBusyUnder s t step claim a) := by unfold AgentBusyUnder; infer_instance

/-- The rule a move's own entry reads: the agents the line gives the step, since `enter` forgets the task's running
agent before it asks. -/
def AgentBusy (s : State) (t : Task) (step : LineStep) (claim : String) : Prop :=
  AgentBusyUnder s t step claim (agentOfStep step claim)

/-- The rule a start handed to the core reads: the agent that start runs as (`startIdentity`).
A merge uses the line's agent; for other steps the task's own open run can supply the stored claim agent. -/
def StartBusy (s : State) (t : Task) (step : LineStep) (claim : String) : Prop :=
  AgentBusyUnder s t step claim (startIdentity s t step claim)

instance (s : State) (t : Task) (step : LineStep) (claim : String) : Decidable (AgentBusy s t step claim) := by
  unfold AgentBusy; infer_instance

instance (s : State) (t : Task) (step : LineStep) (claim : String) : Decidable (StartBusy s t step claim) := by
  unfold StartBusy; infer_instance

/-- The agent the held start `w` waits for: the one a start of its task at its place runs as now
(`startIdentity`, as `StartBusy` reads it), and the names the wait recorded where the state holds no such task or
no step at that place. -/
def WaitAgentOf (s : State) (w : AgentWaiter) : AgentIdentity :=
  match taskWithId s w.task with
  | some t => if (!w.start.auxiliaryRead.isSome && (stepAt t w.place).2) = true then
                startIdentity s t (stepAt t w.place).1 w.claim
              else ⟨w.agent, w.claimAgent⟩
  | none => ⟨w.agent, w.claimAgent⟩

/-- The step at the wait's recorded place, or the empty step if the task is gone. -/
def WaitStepOf (s : State) (w : AgentWaiter) : LineStep :=
  (stepAt ((taskWithId s w.task).getD default) w.place).1

/-- A held start must have a task, an available agent, and no eligible earlier start
for that agent. Ordinary starts require a running task; auxiliary starts instead wait for
any verifying task to finish (`workflow/step.go`, `agentWaitReady`). -/
def WaitReady (s : State) (j : Nat) : Prop :=
  let w := s.agentWaiters.getD j default
  let auxiliary := w.start.auxiliaryRead.isSome
  let step := WaitStepOf s w
  let agent := if auxiliary then ⟨w.agent, w.claimAgent⟩ else WaitAgentOf s w
  (taskWithId s w.task).any
      (fun t => if auxiliary then !aTaskVerifies s.tasks else t.state == TaskRunning) = true ∧
    ¬ (if auxiliary then HoldsForStep s "" step agent ∨ MergerHeld s "" agent
       else HoldsForStep s w.task step agent) ∧
    ∀ e ∈ s.agentWaiters.take j, e.generation = s.generation → staleWait s e = "" →
      (taskWithId s e.task).any (fun u => u.state == TaskRunning || e.start.auxiliaryRead.isSome) = true →
        ¬ SameAgent agent ⟨e.agent, e.claimAgent⟩

instance (s : State) (j : Nat) : Decidable (WaitReady s j) := by unfold WaitReady; infer_instance

/-! ## Each rule is the copy's reading -/

namespace AgentWaitRules

theorem findIdx_loop (id : String) : ∀ (l : List Task) (k : Nat),
    (Id.run (forIn l ((none : Option (Nat × Bool)), k) fun t (p : Option (Nat × Bool) × Nat) =>
      if (t.id == id) = true then pure (ForInStep.done (some (p.2, true), p.2))
      else pure (ForInStep.yield (none, p.2 + 1)))).1 =
      (l.findIdx? (fun t => t.id == id)).map (fun j => (k + j, true))
  | [], k => rfl
  | a :: l, k => by
    rw [List.forIn_cons]
    by_cases ha : (a.id == id) = true
    · simp [ha, List.findIdx?_cons]
    · have := findIdx_loop id l (k + 1)
      simp only [ha, Bool.false_eq_true, ↓reduceIte] at this ⊢
      simp only [List.findIdx?_cons, ha, Bool.false_eq_true, ↓reduceIte, Option.map_map]
      refine this.trans ?_
      congr 1
      funext j
      simp only [Function.comp, Prod.mk.injEq, and_true]
      omega

theorem find?_findIdx? (id : String) : ∀ l : List Task,
    l.find? (·.id == id) = (l.findIdx? (fun t => t.id == id)).map (fun j => l.getD j default)
  | [] => rfl
  | a :: l => by
    by_cases ha : (a.id == id) = true
    · simp [List.findIdx?_cons, ha]
    · simp only [List.find?_cons, List.findIdx?_cons, ha, Bool.false_eq_true, ↓reduceIte, Option.map_map]
      rw [find?_findIdx? id l]
      congr 1

theorem forIn_any {α : Type} (c : α → Bool) (r : Bool) : ∀ l : List α,
    (forIn (m := Id) l ((none : Option Bool), ()) fun a _ =>
      if c a = true then pure (ForInStep.done (some r, ())) else pure (ForInStep.yield (none, ()))) =
      if l.any c = true then (some r, ()) else (none, ())
  | [] => rfl
  | a :: l => by
    rw [List.forIn_cons]
    by_cases h : c a = true
    · simp [h]; rfl
    · simp only [h, Bool.false_eq_true, ↓reduceIte, pure_bind, List.any_cons, Bool.false_or]
      exact forIn_any c r l

theorem forIn_congr {α β : Type} (l : List α) (init : β) {f g : α → β → Id (ForInStep β)}
    (h : ∀ a b, f a b = g a b) : forIn l init f = forIn l init g := by
  have hfg : f = g := funext fun a => funext fun b => h a b
  rw [hfg]

end AgentWaitRules

open AgentWaitRules

theorem taskWithId_eq (s : State) (id : String) :
    taskWithId s id = if (taskIndex s.tasks id).2 = true then some (s.tasks.getD (taskIndex s.tasks id).1 default)
      else none := by
  have h := findIdx_loop id s.tasks 0
  have hi : taskIndex s.tasks id = match s.tasks.findIdx? (fun t => t.id == id) with
      | some j => (j, true)
      | none => (0, false) := by
    unfold taskIndex
    simp only [Id.run_bind] at h ⊢
    rw [h]
    cases s.tasks.findIdx? (fun t => t.id == id) <;> simp
  unfold taskWithId
  rw [find?_findIdx?, hi]
  cases s.tasks.findIdx? (fun t => t.id == id) <;> simp

theorem sameAgent_iff (a b : AgentIdentity) : SameAgent a b ↔ agentsMatch a b = true := by
  unfold SameAgent agentsMatch
  simp [bne_iff_ne]

/-- The stale rule is the copy's `invalidAgentWait`. -/
theorem staleWait_eq (s : State) (w : AgentWaiter) : staleWait s w = invalidAgentWait s w := by
  unfold staleWait invalidAgentWait
  simp only [Id.run, taskWithId_eq]
  generalize taskIndex s.tasks w.task = p
  rcases p with ⟨ti, found⟩
  generalize s.tasks.getD ti default = t
  simp only [beq_iff_eq, bne_iff_ne, Bool.or_eq_true, Bool.and_eq_true, ne_eq, pure, Bool.not_eq_eq_eq_not,
    Bool.not_true]
  by_cases hg : w.generation = s.generation
  · cases found
    · simp [hg]
    · cases haux : w.start.auxiliaryRead
      all_goals try (simp [hg, haux]; done)
      simp only [haux]
      by_cases hk : KeepsWaitAt t w.place
      · obtain ⟨hk1, hk2, hk3⟩ := hk
        have hs : ¬ (((¬t.state = TaskRunning ∧ ¬t.state = TaskAwaitingChildren) ∧ ¬t.state = TaskHeldForChildren) ∧
            ¬t.state = TaskHeld) := by
          rcases hk3 with h | h | h | h <;> simp [h]
        by_cases hw : WantsWait s t w
        · obtain ⟨hw1, hw2, hw3, hw4⟩ := hw
          simp only [hg, hk1, hk2, hk3, hs, hw1, hw2, hw3, KeepsWaitAt, WantsWait, ne_eq, not_true_eq_false,
            ↓reduceIte, not_false_eq_true, true_and, and_self, or_self, Bool.true_eq_false, false_or, or_false]
          by_cases he : w.episode = 0
          · simp [he]
          · obtain ⟨a1, a2, a3, a4, a5, a6, a7⟩ := hw4 he
            simp [he, a1, a2, a3, a4, a5, a6, a7]
        · have hkk : KeepsWaitAt t w.place := ⟨hk1, hk2, hk3⟩
          simp only [hg, hkk, hw, hk1, hk2, hs, ne_eq, not_true_eq_false, ↓reduceIte, not_false_eq_true,
            Bool.true_eq_false, not_true, or_self, false_or]
          unfold WantsWait at hw
          by_cases hA : (stepAt t w.place).snd = true
          · by_cases hB : (stepAt t w.place).fst.role = w.role
            · by_cases hC : claimOf s t w.place = w.claim
              · by_cases he : w.episode = 0
                · exact absurd ⟨hA, hB, hC, fun h => absurd he h⟩ hw
                · have hn := fun h => hw ⟨hA, hB, hC, fun _ => h⟩
                  simp only [hA, hB, hC, he, Bool.true_eq_false, not_true_eq_false, or_self, ↓reduceIte,
                    not_false_eq_true]
                  split
                  · rfl
                  · rename_i hx
                    simp only [not_or, Classical.not_not] at hx
                    exact absurd ⟨hx.1.1.1.1.1.1, hx.1.1.1.1.1.2, hx.1.1.1.1.2, hx.1.1.1.2, hx.1.1.2, hx.1.2,
                      hx.2⟩ hn
              · simp [hC]
            · simp [hB]
          · simp [hA]
      · have hkk := hk
        simp only [hg, hkk, ne_eq, not_true_eq_false, ↓reduceIte, not_false_eq_true]
        unfold KeepsWaitAt at hk
        by_cases hw1 : t.wait = WaitAgent
        · by_cases ha : t.«at» = w.place
          · have hs : ¬ (t.state = TaskRunning ∨ t.state = TaskAwaitingChildren ∨ t.state = TaskHeldForChildren ∨
                t.state = TaskHeld) := fun h => hk ⟨hw1, ha, h⟩
            simp only [not_or] at hs
            simp [hw1, ha, hs]
          · simp [ha]
        · simp [hw1]
  · simp [hg]

theorem taskWithId_any (s : State) (id : String) (f : Task → Bool) :
    (taskWithId s id).any f = ((taskIndex s.tasks id).2 && f (s.tasks.getD (taskIndex s.tasks id).1 default)) := by
  rw [taskWithId_eq]
  cases (taskIndex s.tasks id).2 <;> rfl

theorem skip_or_done {β : Type} (k m : Bool) (y d : β) :
    (if k = true then pure (ForInStep.yield y) else if m = true then pure (ForInStep.done d)
      else pure (ForInStep.yield y) : Id (ForInStep β)) =
      if (!k && m) = true then pure (ForInStep.done d) else pure (ForInStep.yield y) := by
  cases k <;> cases m <;> rfl

/-- The running rule is the copy's `agentRunning`. -/
theorem runsUnder_iff (s : State) (except : String) (a : AgentIdentity) :
    RunsUnder s except a ↔ agentRunning s except a = true := by
  unfold RunsUnder agentRunning
  by_cases hk : s.runningAgentsKnown = true
  · simp only [hk, ↓reduceIte, Id.run_bind]
    rw [forIn_any]
    by_cases hany : (s.runningAgents.any fun o =>
        o.task != except && agentsMatch a { planned := o.agent, claim := o.claimAgent }) = true
    · simp only [hany, ↓reduceIte]
      simp only [List.any_eq_true, Bool.and_eq_true, bne_iff_ne] at hany
      obtain ⟨o, ho, h1, h2⟩ := hany
      exact iff_of_true ⟨o, ho, h1, (sameAgent_iff _ _).2 h2⟩ rfl
    · simp only [hany, Bool.false_eq_true, ↓reduceIte]
      refine iff_of_false ?_ (by intro h; cases h)
      rintro ⟨o, ho, h1, h2⟩
      exact hany (List.any_eq_true.2 ⟨o, ho, by simp [h1, (sameAgent_iff _ _).1 h2]⟩)
  · have hk' : s.runningAgentsKnown = false := by simpa using hk
    simp only [hk', Bool.false_eq_true, ↓reduceIte, Id.run_bind]
    let P := fun u : Task => (stepAt u (runPlace u)).2 = true ∧ u.id ≠ except ∧
      (u.state = TaskRunning ∨ u.state = TaskHeld ∨ u.state = TaskHeldForChildren) ∧ u.wait = "" ∧
      (stepAt u (runPlace u)).1.owner = false ∧
      (stepAt u (runPlace u)).1.phase ≠ Merging ∧
      SameAgent a (agentOfStep (stepAt u (runPlace u)).1 (claimOf s u (runPlace u)))
    rw [forIn_congr _ _ (g := fun u _ => if decide (P u) = true then pure (ForInStep.done (some true, ()))
      else pure (ForInStep.yield (none, ()))) ?_, forIn_any]
    · by_cases hany : (s.tasks.any fun u => decide (P u)) = true
      · simp only [hany, ↓reduceIte]
        obtain ⟨u, hu, hp⟩ := List.any_eq_true.1 hany
        exact iff_of_true ⟨u, hu, of_decide_eq_true hp⟩ rfl
      · simp only [hany, Bool.false_eq_true, ↓reduceIte]
        refine iff_of_false ?_ (by intro h; cases h)
        rintro ⟨u, hu, hp⟩
        exact hany (List.any_eq_true.2 ⟨u, hu, decide_eq_true hp⟩)
    · intro u b
      by_cases hm : ((stepAt u u.«at»).snd && u.state == TaskHeldForChildren &&
          (stepAt u u.«at»).fst.phase == Merging && !u.ownersRetro) = true
      · have hr : runPlace u = lastImplementation u := by
          unfold runPlace
          simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at hm
          simp [hm]
        simp only [hm, ↓reduceIte, P, hr]
        rw [skip_or_done]
        split <;> split <;> first | rfl | (exfalso; simp_all [sameAgent_iff, bne_iff_ne]; done)
      · have hr : runPlace u = u.«at» := by
          unfold runPlace
          rw [ite_eq_right]
          rintro ⟨h1, h2, h3, h4⟩
          exact hm (by simp [h1, h2, h3, h4])
        simp only [hm, Bool.false_eq_true, ↓reduceIte, P, hr]
        rw [skip_or_done]
        split <;> split <;> first | rfl | (exfalso; simp_all [sameAgent_iff, bne_iff_ne]; done)

/-- The merger hold rule is the copy's `mergerHeld`. -/
theorem mergerHeld_iff (s : State) (except : String) (a : AgentIdentity) :
    MergerHeld s except a ↔ mergerHeld s except a = true := by
  rw [mergerHeld, List.any_eq_true]
  unfold MergerHeld
  refine exists_congr fun u => and_congr Iff.rfl ?_
  cases h : stepAt u u.«at» with
  | mk step found =>
    simp only [mergerHolds, h, Bool.and_eq_true, Bool.or_eq_true, Bool.not_eq_true',
      bne_iff_ne, beq_iff_eq, ← sameAgent_iff, and_assoc]

/-- The hold rule for the step is the copy's `agentHeld`. -/
theorem holdsForStep_iff (s : State) (except : String) (step : LineStep) (a : AgentIdentity) :
    HoldsForStep s except step a ↔ agentHeld s except step a = true := by
  by_cases h : step.phase = Merging
  · simp [HoldsForStep, agentHeld, Bool.or_eq_true, beq_iff_eq, h, ← mergerHeld_iff]
  · simp [HoldsForStep, agentHeld, Bool.or_eq_true, beq_iff_eq, h, ← runsUnder_iff]

/-- A fresh or queued auxiliary start sees the ordinary hold and the merger hold. Both request
and wake call this same predicate (`auxiliary.go`, `agent_wait.go`, `8165d029`). -/
theorem auxiliaryStartHeld_iff (s : State) (step : LineStep) (a : AgentIdentity) :
    HoldsForStep s "" step a ∨ MergerHeld s "" a ↔ auxiliaryStartHeld s step a = true := by
  simp only [auxiliaryStartHeld, Bool.or_eq_true, holdsForStep_iff, mergerHeld_iff]

/-- The busy rule under one agent is the copy's `agentBusyUnder`. -/
theorem agentBusyUnder_iff (s : State) (t : Task) (step : LineStep) (claim : String) (a : AgentIdentity) :
    AgentBusyUnder s t step claim a ↔ agentBusyUnder s t step claim a = true := by
  unfold AgentBusyUnder agentBusyUnder
  by_cases hg : (t.id == "" || claim == "" || step.owner || (step.phase == Merging && startsNoMerger s t)) = true
  · simp only [hg, ↓reduceIte]
    refine iff_of_false ?_ (by intro h; cases h)
    rintro ⟨h1, h2, h3, h4, -⟩
    exact h3 (by simpa [h1, h2, h4] using hg)
  · have hg' := hg
    simp only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq, not_or, Bool.not_eq_true] at hg'
    obtain ⟨⟨⟨h1, h2⟩, h4⟩, h3⟩ := hg'
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    by_cases hr : agentHeld s t.id step a = true
    · simp only [hr, ↓reduceIte]
      exact iff_of_true ⟨h1, h2, h3, h4, Or.inl ((holdsForStep_iff _ _ _ _).2 hr)⟩ rfl
    · have hnr : ¬ HoldsForStep s t.id step a := fun h => hr ((holdsForStep_iff _ _ _ _).1 h)
      simp only [hr, Bool.false_eq_true, ↓reduceIte, h1, h2, h3, h4, hnr, false_or, true_and, ne_eq,
        not_false_eq_true]
      unfold WaitsFor
      by_cases hk : s.runningAgentsKnown = true
      · simp only [hk, ↓reduceIte, Id.run_bind]
        rw [forIn_any]
        by_cases hany : (s.agentWaiters.any fun w => (w.task != t.id || w.start.auxiliaryRead.isSome) &&
            s.childrenWait.owner != w.task && invalidAgentWait s w == "" &&
            agentsMatch a { planned := w.agent, claim := w.claimAgent }) = true
        · simp only [hany, ↓reduceIte]
          obtain ⟨w, hw, hc⟩ := List.any_eq_true.1 hany
          simp only [Bool.and_eq_true, Bool.or_eq_true, bne_iff_ne, beq_iff_eq] at hc
          have hg : w.generation = s.generation := by
            by_cases h : w.generation = s.generation
            · exact h
            · have hs := hc.1.2
              simp [invalidAgentWait, h, Core.RunEnd] at hs
          exact iff_of_true ⟨w, hw, hc.1.1.1, hg, hc.1.1.2, by rw [staleWait_eq]; exact hc.1.2,
            (sameAgent_iff _ _).2 hc.2⟩ rfl
        · simp only [hany, Bool.false_eq_true, ↓reduceIte]
          refine iff_of_false ?_ (by intro h; cases h)
          rintro ⟨w, hw, c1, c2, c3, c4, c5⟩
          rw [staleWait_eq] at c4
          exact hany (List.any_eq_true.2 ⟨w, hw, by
            rcases c1 with c1 | c1 <;> simp [c1, c2, c3, c4, (sameAgent_iff _ _).1 c5]⟩)
      · have hk' : s.runningAgentsKnown = false := by simpa using hk
        simp only [hk', Bool.false_eq_true, ↓reduceIte, Id.run_bind]
        let Q := fun u : Task => u.id ≠ t.id ∧ (stepAt u u.«at»).2 = true ∧ u.state = TaskRunning ∧
          u.wait = WaitAgent ∧
          SameAgent a (agentOfStep (stepAt u u.«at»).1 (claimOf s u u.«at»))
        rw [forIn_congr _ _ (g := fun u _ => if decide (Q u) = true then pure (ForInStep.done (some true, ()))
          else pure (ForInStep.yield (none, ()))) ?_, forIn_any]
        · by_cases hany : (s.tasks.any fun u => decide (Q u)) = true
          · simp only [hany, ↓reduceIte]
            obtain ⟨u, hu, hp⟩ := List.any_eq_true.1 hany
            exact iff_of_true ⟨u, hu, of_decide_eq_true hp⟩ rfl
          · simp only [hany, Bool.false_eq_true, ↓reduceIte]
            refine iff_of_false ?_ (by intro h; cases h)
            rintro ⟨u, hu, hp⟩
            exact hany (List.any_eq_true.2 ⟨u, hu, decide_eq_true hp⟩)
        · intro u b
          simp only [Q]
          split <;> split <;> first | rfl | (exfalso; simp_all [sameAgent_iff, bne_iff_ne]; done)

/-- The busy rule of a move's own entry is the copy's `agentBusy`. -/
theorem agentBusy_iff (s : State) (t : Task) (step : LineStep) (claim : String) :
    AgentBusy s t step claim ↔ agentBusy s t step claim = true :=
  agentBusyUnder_iff s t step claim (agentOfStep step claim)

/-- The busy rule of a start handed to the core is the copy's `startBusy`. -/
theorem startBusy_iff (s : State) (t : Task) (step : LineStep) (claim : String) :
    StartBusy s t step claim ↔ startBusy s t step claim = true :=
  agentBusyUnder_iff s t step claim (startIdentity s t step claim)

private theorem waitGuard_iff (ok aux running child held verifying : Bool) :
    (!ok || !aux && !running || child || held || aux && verifying) = false ↔
      (ok && ((running || aux) && !held)) = true ∧ (child || aux && verifying) = false := by
  cases ok <;> cases aux <;> cases running <;> cases child <;> cases held <;> cases verifying <;> decide

/-- The ready rule is the copy's `agentWaitReady`. -/
theorem waitReady_iff (s : State) (j : Nat) : WaitReady s j ↔ agentWaitReady s j = true := by
  unfold WaitReady agentWaitReady WaitAgentOf WaitStepOf
  simp only [taskWithId_any]
  generalize s.agentWaiters.getD j default = w
  cases hti : taskIndex s.tasks w.task with
  | mk ti ok =>
  dsimp only
  let t := s.tasks.getD ti default
  let aux := w.start.auxiliaryRead.isSome
  let Q := fun e : AgentWaiter => e.generation = s.generation ∧ staleWait s e = "" ∧
    ((taskIndex s.tasks e.task).2 &&
      ((s.tasks.getD (taskIndex s.tasks e.task).1 default).state == TaskRunning || e.start.auxiliaryRead.isSome)) = true
  by_cases hg : (!ok || !aux && t.state != TaskRunning || aux && aTaskVerifies s.tasks) = true
  · simp (config := { zetaDelta := true }) only [hg, ↓reduceIte, Id.run_pure]
    refine iff_of_false ?_ (by intro h; cases h)
    rintro ⟨he, -, -⟩
    cases ha : aux <;>
      simp_all [ha, aux, t, Bool.and_eq_true, Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq]
  have valid : ok = true := by cases ok <;> simp_all
  have he : (ok && (if aux then !aTaskVerifies s.tasks else t.state == TaskRunning)) = true := by
    cases ha : aux <;> simp_all [ha, Bool.or_eq_true, Bool.and_eq_true, Bool.not_eq_true',
      beq_iff_eq, not_or, Classical.not_not]
  have hguard : (!true || !aux && t.state != TaskRunning || aux && aTaskVerifies s.tasks) = false := by
    rw [← valid]
    exact Bool.eq_false_iff.mpr hg
  have he' : (if aux then !aTaskVerifies s.tasks else t.state == TaskRunning) = true := by
    simpa only [valid, Bool.true_and] using he
  simp (config := { zetaDelta := true }) only
    [taskWithId_eq, hti, valid, he', hguard, Bool.true_and, Bool.false_eq_true, ↓reduceIte, Option.getD_some]
  let step := (stepAt t w.place).1
  let agent : AgentIdentity := if !aux && (stepAt t w.place).2 then startIdentity s t step w.claim
    else ⟨w.agent, w.claimAgent⟩
  let heldAgent := if aux then auxiliaryStartHeld s step agent else agentHeld s w.task step agent
  have hagent : (if aux then ({ planned := w.agent, claim := w.claimAgent } : AgentIdentity)
      else if !aux && (stepAt t w.place).2 then startIdentity s t step w.claim else ⟨w.agent, w.claimAgent⟩) = agent := by
    cases h : aux <;> simp [agent, h]
  simp (config := { zetaDelta := true }) only [hagent]
  have hold_iff :
      (if aux then HoldsForStep s "" step agent ∨ MergerHeld s "" agent
       else HoldsForStep s w.task step agent) ↔ heldAgent = true := by
    cases hb : aux <;>
      simp [heldAgent, hb, auxiliaryStartHeld, Bool.or_eq_true, holdsForStep_iff, mergerHeld_iff]
  by_cases hheld : heldAgent = true
  · simp (config := { zetaDelta := true }) only
      [hold_iff, hheld, ↓reduceIte, Id.run_pure, Bool.false_eq_true, not_true_eq_false, false_and, true_and]
  simp (config := { zetaDelta := true }) only
    [hold_iff, hheld, ↓reduceIte, Bool.false_eq_true, not_false_eq_true, not_false, true_and, Id.run_bind]
  let E := fun e : AgentWaiter => Q e ∧ SameAgent agent ⟨e.agent, e.claimAgent⟩
  rw [forIn_congr _ _ (g := fun e _ =>
    if decide (E e) = true then pure (ForInStep.done (some false, ())) else pure (ForInStep.yield (none, ()))) ?_,
    forIn_any]
  · by_cases earlier : ((s.agentWaiters.take j).any fun e => decide (E e)) = true
    · simp only [earlier, ↓reduceIte]
      refine iff_of_false ?_ (by intro h; cases h)
      intro ready
      obtain ⟨e, hm, hp⟩ := List.any_eq_true.1 earlier
      obtain ⟨⟨h1, h2, h3⟩, h4⟩ := of_decide_eq_true hp
      exact ready e hm h1 h2 h3 h4
    · simp only [earlier, Bool.false_eq_true, ↓reduceIte]
      refine iff_of_true (fun e hm h1 h2 h3 h4 => earlier ?_) rfl
      exact List.any_eq_true.2 ⟨e, hm, decide_eq_true ⟨⟨h1, h2, h3⟩, h4⟩⟩
  · intro e b
    simp only [E, Q, staleWait_eq]
    split
    · rename_i hk
      rw [ite_eq_right]
      rintro hp
      obtain ⟨⟨h1, h2, -⟩, -⟩ := of_decide_eq_true hp
      simp [h1, h2] at hk
    · rename_i hk
      simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Classical.not_not] at hk
      obtain ⟨h1, h2⟩ := hk
      cases hi : taskIndex s.tasks e.task with
      | mk i ok =>
        simp only [hi, h1, h2, true_and, decide_eq_true_eq, sameAgent_iff, Bool.and_eq_true, Prod.fst, Prod.snd,
          and_assoc, agent, aux, t, step]

/-- A completed tester can resume a valid auxiliary wait, but not an ordinary wait. -/
example :
    let step : LineStep :=
      { (default : LineStep) with phase := Testing, role := Tester, claim := "tester", attests := true }
    let tester : Task :=
      { (default : Task) with
        id := "t", state := TaskDone, line := [step], needs := ["a"], attestationTargets := some ["a"] }
    let a := { (default : Task) with
      id := "a", state := TaskPassed, passedHead := "ha"
      line := [{ (default : LineStep) with phase := Implementing, implements := true }] }
    let read : AuxiliaryRead := ⟨"ht", some [{ key := "a", head := "ha" }], by decide⟩
    let w : AgentWaiter :=
      { (default : AgentWaiter) with
        generation := 1, task := "t", place := 1, role := Tester, claim := "tester", episode := 1,
        agent := "tester"
        start := { (default : Owe) with auxiliaryRead := some read } }
    let s : State := { (default : State) with
      tasks := [a, tester], attests := true, generation := 1, agentWaiters := [w], runningAgentsKnown := true }
    let agent : AgentIdentity := ⟨"tester", ""⟩
    (invalidAgentWait s w = "" ∧ WaitReady s 0) ∧
      ¬ WaitReady { s with agentWaiters := [{ w with start.auxiliaryRead := none }] } 0 ∧
      ¬ WaitsFor { s with childrenWait.owner := "t" } "m" agent ∧
      WaitsFor { s with childrenWait.owner := "other" } "m" agent := by
  simp only [waitReady_iff]
  decide +kernel

/-- info: 'Workflow.staleWait_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms staleWait_eq
/-- info: 'Workflow.runsUnder_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runsUnder_iff
/-- info: 'Workflow.agentBusyUnder_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agentBusyUnder_iff
/-- info: 'Workflow.agentBusy_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agentBusy_iff
/-- info: 'Workflow.startBusy_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms startBusy_iff
/-- info: 'Workflow.waitReady_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitReady_iff

namespace RetroWait

def impl : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-7/implementer", implements := true }
def retro : LineStep := { (default : LineStep) with phase := Retro, role := Implementer, claim := "LEG-7/implementer" }
def review : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "LEG-7/reviewer" }

/-- Task `a` stands at its retro, place 2. -/
def a : Task := { (default : Task) with id := "a", line := [impl, retro], «at» := 2, state := TaskRunning }

/-- Another task running one step. -/
def b (step : LineStep) : Task := { (default : Task) with id := "b", line := [step], «at» := 1, state := TaskRunning }

/-- The implementer works task `b`. -/
def busy : State := { (default : State) with issue := "LEG-7", generation := 3, tasks := [a, b impl] }
/-- No other task runs. -/
def idle : State := { (default : State) with issue := "LEG-7", generation := 3, tasks := [a] }
/-- Only the reviewer, another agent of the issue, works. -/
def other : State := { (default : State) with issue := "LEG-7", generation := 3, tasks := [a, b review] }

end RetroWait

/-- doc.go 86-89 and 597-603 (`TestARetroPlaceWaitsForItsOwnBusyAgent`): a retro waits for its own agent while the
implementer works another task, goes at once where no task runs, and goes at once while only another agent of the
issue works. -/
theorem retro_place_waits_for_its_own_busy_agent :
    AgentBusy RetroWait.busy RetroWait.a RetroWait.retro "LEG-7/implementer" ∧
      ¬ AgentBusy RetroWait.idle RetroWait.a RetroWait.retro "LEG-7/implementer" ∧
      ¬ AgentBusy RetroWait.other RetroWait.a RetroWait.retro "LEG-7/implementer" := by
  decide +kernel

/-- info: 'Workflow.retro_place_waits_for_its_own_busy_agent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retro_place_waits_for_its_own_busy_agent

namespace MergeWait

private def merge : LineStep :=
  { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-7/merger" }

private def a : Task :=
  { (default : Task) with id := "a", line := [merge], «at» := 1, state := TaskRunning }

private def b : Task := { a with id := "b", wait := WaitAgent }

private def waiter : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := b.id, place := b.«at», role := merge.role
    claim := merge.claim, claimAgent := merge.claim, episode := 1
    start := { (default : Owe) with
      task := b.id, place := b.«at», role := merge.role, claim := merge.claim, phase := merge.phase } }

private def waiting (known : Bool) : State :=
  { (default : State) with
    issue := "LEG-7", generation := 3, tasks := [a, b]
    runningAgentsKnown := known, agentWaiters := [waiter] }

private def freed (known : Bool) : State :=
  { waiting known with tasks := [{ a with state := TaskDone }, b] }

/-- D4: while `a`'s merger works, `b`'s start waits for the same merger even if the record knows the
running agents. Once `a` finishes, `b` is ready. No running-agent row supplies the merger's identity. -/
theorem shared_merger_waits_until_free (known : Bool) :
    staleWait (waiting known) waiter = "" ∧
      AgentBusy (waiting known) b merge merge.claim ∧ StartBusy (waiting known) b merge merge.claim ∧
      ¬ WaitReady (waiting known) 0 ∧ WaitReady (freed known) 0 := by
  cases known <;> decide +kernel

private def missingStep (running : List AgentOccupant) : State :=
  { waiting true with agentWaiters := [{ waiter with place := 2 }], runningAgents := running }

/-- If `b`'s held place is missing, readiness checks its recorded claim against running agents,
not against the merger `a` still holds. `staleWait` separately rejects this outdated start. -/
theorem missing_step_uses_recorded_agent :
    ¬ WaitReady (missingStep [{ task := "c", place := 1, agent := "", claimAgent := merge.claim }]) 0 ∧
      WaitReady (missingStep []) 0 := by
  decide +kernel

end MergeWait

end Workflow
