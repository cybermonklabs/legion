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
generation's by `RunEnd`; else, of the task with its id, none by `TaskWithdrawn`; one that neither waits for an agent at
its place nor stands at a group of joined steps with that place an active member (`memberStanding`), or whose
report at that place was already taken, by `EntrySuperseded`; and one whose step there no longer wants it by
`NoLongerWanted`. -/
def staleWait (s : State) (w : AgentWaiter) : Core.Withdrawal :=
  if w.generation ≠ s.generation then Core.RunEnd
  else match taskWithId s w.task with
    | none => Core.TaskWithdrawn
    | some t =>
      if tookReport t w.place = true ∨ ¬ (KeepsWaitAt t w.place ∨ memberStanding t w.place = true) then
        Core.EntrySuperseded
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

/-- A task other than `except` runs a step under the agent `a`: one of the running agents, where `s` knows them, not
held by children; else a task running, held or held for its children, waiting for nothing and not held by its
children, at a step that is neither the owner's nor the merge. -/
def RunsUnder (s : State) (except : String) (a : AgentIdentity) : Prop :=
  if s.runningAgentsKnown = true then
    ∃ o ∈ s.runningAgents, o.task ≠ except ∧ o.childrenHeld = false ∧ SameAgent a ⟨o.agent, o.claimAgent⟩
  else
    ∃ u ∈ s.tasks, (stepAt u (runPlace u)).2 = true ∧ u.id ≠ except ∧
      (u.state = TaskRunning ∨ u.state = TaskHeld ∨ u.state = TaskHeldForChildren) ∧ u.wait = "" ∧
      u.agentHeldByChildren = false ∧ (stepAt u (runPlace u)).1.owner = false ∧
      (stepAt u (runPlace u)).1.phase ≠ Merging ∧
      SameAgent a (agentOfStep (stepAt u (runPlace u)).1 (claimOf s u (runPlace u)))

instance (s : State) (except : String) (a : AgentIdentity) : Decidable (RunsUnder s except a) := by
  unfold RunsUnder; infer_instance

/-- A task other than `except` already waits for the agent `a`: where `s` knows its running agents, a held start of
the current generation, not held by children and not stale; else a running task waiting for its agent, not held by
its children. -/
def WaitsFor (s : State) (except : String) (a : AgentIdentity) : Prop :=
  if s.runningAgentsKnown = true then
    ∃ w ∈ s.agentWaiters, w.task ≠ except ∧ w.generation = s.generation ∧ w.childrenHeld = false ∧
      staleWait s w = "" ∧ SameAgent a ⟨w.agent, w.claimAgent⟩
  else
    ∃ u ∈ s.tasks, u.id ≠ except ∧ (stepAt u u.«at»).2 = true ∧ u.state = TaskRunning ∧ u.wait = WaitAgent ∧
      u.agentHeldByChildren = false ∧ SameAgent a (agentOfStep (stepAt u u.«at»).1 (claimOf s u u.«at»))

instance (s : State) (except : String) (a : AgentIdentity) : Decidable (WaitsFor s except a) := by
  unfold WaitsFor; infer_instance

/-- The agent `a` is busy for `t`'s step `step` under `claim` (doc.go 597-603, 86-89): a step or retro place, not
the owner's and not the merge, of a task with an id and a claim, waits for its agent where another task runs under
the same logical or claim agent, or already waits for one; never for another agent of the issue. A retro's agent is
the implementer (R13), who does one step at a time, so a retro waits like a step
(`retro_place_waits_for_its_own_busy_agent`). -/
def AgentBusyUnder (s : State) (t : Task) (step : LineStep) (claim : String) (a : AgentIdentity) : Prop :=
  t.id ≠ "" ∧ claim ≠ "" ∧ step.phase ≠ Merging ∧ step.owner = false ∧
    (RunsUnder s t.id a ∨ WaitsFor s t.id a)

instance (s : State) (t : Task) (step : LineStep) (claim : String) (a : AgentIdentity) :
    Decidable (AgentBusyUnder s t step claim a) := by unfold AgentBusyUnder; infer_instance

/-- The rule a move's own entry reads: the agents the line gives the step, since `enter` forgets the task's running
agent before it asks. -/
def AgentBusy (s : State) (t : Task) (step : LineStep) (claim : String) : Prop :=
  AgentBusyUnder s t step claim (agentOfStep step claim)

/-- The rule a start handed to the core reads: the agent that start runs as (`startIdentity`), the stored claim of
the task's own open run at that place where the record holds one, since a run admitted before the upgrade that
moved a cross-role step onto its own role's claim keeps the agent-named claim it was stored with. -/
def StartBusy (s : State) (t : Task) (step : LineStep) (claim : String) : Prop :=
  AgentBusyUnder s t step claim (startIdentity s t step claim)

instance (s : State) (t : Task) (step : LineStep) (claim : String) : Decidable (AgentBusy s t step claim) := by
  unfold AgentBusy; infer_instance

instance (s : State) (t : Task) (step : LineStep) (claim : String) : Decidable (StartBusy s t step claim) := by
  unfold StartBusy; infer_instance

/-- The task a held start's agent is read at: a standing member of a group of joined steps reads at its own place
(`memberView`), as a member runs at its own; any other held start reads its task as it stands. -/
def waitView (t : Task) (place : Int64) : Task :=
  if memberStanding t place = true then memberView t place else t

/-- The agent the held start `w` waits for: the one a start of its task at its place runs as now
(`startIdentity`, as `AgentBusy` reads it, read at the member's place for a standing member, `waitView`), and the names
the wait recorded where the state holds no such task or no step at that place. -/
def WaitAgentOf (s : State) (w : AgentWaiter) : AgentIdentity :=
  match taskWithId s w.task with
  | some t => if (stepAt (waitView t w.place) w.place).2 = true then
                startIdentity s (waitView t w.place) (stepAt (waitView t w.place) w.place).1 w.claim
              else ⟨w.agent, w.claimAgent⟩
  | none => ⟨w.agent, w.claimAgent⟩

/-- Another member of the group of joined steps the held start `w`'s task stands at holds `w`'s agent (R25: "a step
whose agent does another step starts at that head when its agent is free"): `w` is a standing member's own wait, and
a member of its task's whole group other than `w`'s place, whose report the group has not taken, has an open run of
the generation or an owed start under that agent (`groupAgentRunning`). -/
def MemberHolds (s : State) (w : AgentWaiter) : Prop :=
  match taskWithId s w.task with
  | some t => memberStanding t w.place = true ∧
      groupAgentRunning s (waitView t w.place) w.place (WaitAgentOf s w) = true
  | none => False

instance (s : State) (w : AgentWaiter) : Decidable (MemberHolds s w) := by
  unfold MemberHolds; split <;> infer_instance

/-- The held start `j` of `s` may start (doc.go 333-336, 341-343): the task with its id is running and not held by
its children, the start is not held by children, no other task runs under either of the agents its start runs as
(`WaitAgentOf`), no other member of its group holds that agent (`MemberHolds`), and no earlier held start of the
current generation, not held by children and not stale, whose task is running and not held by its children, shares
either of them by the names it recorded. -/
def WaitReady (s : State) (j : Nat) : Prop :=
  (taskWithId s (s.agentWaiters.getD j default).task).any
      (fun t => t.state == TaskRunning && !t.agentHeldByChildren) = true ∧
    (s.agentWaiters.getD j default).childrenHeld = false ∧
    ¬ RunsUnder s (s.agentWaiters.getD j default).task (WaitAgentOf s (s.agentWaiters.getD j default)) ∧
    ¬ MemberHolds s (s.agentWaiters.getD j default) ∧
    ∀ e ∈ s.agentWaiters.take j, e.generation = s.generation → e.childrenHeld = false → staleWait s e = "" →
      (taskWithId s e.task).any (fun u => u.state == TaskRunning && !u.agentHeldByChildren) = true →
        ¬ SameAgent (WaitAgentOf s (s.agentWaiters.getD j default)) ⟨e.agent, e.claimAgent⟩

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
  unfold staleWait invalidAgentWait invalidAgentWaitAt
  simp only [Id.run, taskWithId_eq]
  generalize taskIndex s.tasks w.task = p
  rcases p with ⟨ti, found⟩
  generalize s.tasks.getD ti default = t
  simp only [beq_iff_eq, bne_iff_ne, Bool.or_eq_true, Bool.and_eq_true, ne_eq, pure, Bool.not_eq_eq_eq_not,
    Bool.not_true]
  by_cases hg : w.generation = s.generation
  · cases found
    · simp [hg]
    · by_cases hTaken : tookReport t w.place = true
      · simp [hg, hTaken]
      have hUntaken := Bool.eq_false_iff.mpr hTaken
      simp only [hg, hTaken, hUntaken, Bool.false_eq_true, Bool.false_or, false_or, not_true_eq_false, ↓reduceIte]
      by_cases hm : memberStanding t w.place = true
      · -- A member's own wait (R25): the copy's place test passes for a standing member, as the rule's does.
        have hst : t.state = TaskRunning ∨ t.state = TaskHeld := by
          have h := hm
          unfold memberStanding at h
          simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at h
          exact h.1.1.1
        have hs : ¬ (((¬t.state = TaskRunning ∧ ¬t.state = TaskAwaitingChildren) ∧ ¬t.state = TaskHeldForChildren) ∧
            ¬t.state = TaskHeld) := by
          rcases hst with h | h <;> simp [h]
        simp only [hg, hm, hs, eq_self_iff_true, or_true, not_true_eq_false, ↓reduceIte, Bool.true_eq_false,
          false_and, not_false_eq_true]
        by_cases hw : WantsWait s t w
        · obtain ⟨hw1, hw2, hw3, hw4⟩ := hw
          simp only [hw1, hw2, hw3, WantsWait, ne_eq, not_true_eq_false, ↓reduceIte, not_false_eq_true, true_and,
            and_self, or_self, Bool.true_eq_false, false_or, or_false]
          by_cases he : w.episode = 0
          · simp [he]
          · obtain ⟨a1, a2, a3, a4, a5, a6, a7⟩ := hw4 he
            simp [he, a1, a2, a3, a4, a5, a6, a7]
        · simp only [hw, not_false_eq_true, ↓reduceIte]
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
      have hm' : memberStanding t w.place = false := by simpa using hm
      simp only [hm, hm', Bool.false_eq_true, or_false, eq_self_iff_true, true_and]
      by_cases hk : KeepsWaitAt t w.place
      · obtain ⟨hk1, hk2, hk3⟩ := hk
        have hs : ¬ (((¬t.state = TaskRunning ∧ ¬t.state = TaskAwaitingChildren) ∧ ¬t.state = TaskHeldForChildren) ∧
            ¬t.state = TaskHeld) := by
          rcases hk3 with h | h | h | h <;> simp [h]
        by_cases hw : WantsWait s t w
        · obtain ⟨hw1, hw2, hw3, hw4⟩ := hw
          simp only [hg, hm, hk1, hk2, hk3, hs, hw1, hw2, hw3, KeepsWaitAt, WantsWait, ne_eq, not_true_eq_false,
            ↓reduceIte, not_false_eq_true, true_and, and_self, or_self, Bool.true_eq_false, Bool.false_eq_true,
            true_or, false_or, or_false]
          by_cases he : w.episode = 0
          · simp [he, hm]
          · obtain ⟨a1, a2, a3, a4, a5, a6, a7⟩ := hw4 he
            simp [he, hm, a1, a2, a3, a4, a5, a6, a7]
        · have hkk : KeepsWaitAt t w.place := ⟨hk1, hk2, hk3⟩
          simp only [hg, hm, hkk, hw, hk1, hk2, hs, ne_eq, not_true_eq_false, ↓reduceIte, not_false_eq_true,
            Bool.true_eq_false, Bool.false_eq_true, not_true, true_or, or_self, false_or, or_false]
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
        simp only [hg, hm, hkk, ne_eq, not_true_eq_false, ↓reduceIte, not_false_eq_true, or_false]
        unfold KeepsWaitAt at hk
        by_cases hw1 : t.wait = WaitAgent
        · by_cases ha : t.«at» = w.place
          · have hs : ¬ (t.state = TaskRunning ∨ t.state = TaskAwaitingChildren ∨ t.state = TaskHeldForChildren ∨
                t.state = TaskHeld) := fun h => hk ⟨hw1, ha, h⟩
            simp only [not_or] at hs
            simp [hw1, ha, hs, hm]
          · simp [ha, hm]
        · simp [hw1, hm]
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
        o.task != except && !o.childrenHeld && agentsMatch a { planned := o.agent, claim := o.claimAgent }) = true
    · simp only [hany, ↓reduceIte]
      simp only [List.any_eq_true, Bool.and_eq_true, bne_iff_ne, Bool.not_eq_true'] at hany
      obtain ⟨o, ho, ⟨h1, h2⟩, h3⟩ := hany
      exact iff_of_true ⟨o, ho, h1, h2, (sameAgent_iff _ _).2 h3⟩ rfl
    · simp only [hany, Bool.false_eq_true, ↓reduceIte]
      refine iff_of_false ?_ (by intro h; cases h)
      rintro ⟨o, ho, h1, h2, h3⟩
      exact hany (List.any_eq_true.2 ⟨o, ho, by simp [h1, h2, (sameAgent_iff _ _).1 h3]⟩)
  · have hk' : s.runningAgentsKnown = false := by simpa using hk
    simp only [hk', Bool.false_eq_true, ↓reduceIte, Id.run_bind]
    let P := fun u : Task => (stepAt u (runPlace u)).2 = true ∧ u.id ≠ except ∧
      (u.state = TaskRunning ∨ u.state = TaskHeld ∨ u.state = TaskHeldForChildren) ∧ u.wait = "" ∧
      u.agentHeldByChildren = false ∧ (stepAt u (runPlace u)).1.owner = false ∧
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

/-- The busy rule under one agent is the copy's `agentBusyUnder`. -/
theorem agentBusyUnder_iff (s : State) (t : Task) (step : LineStep) (claim : String) (a : AgentIdentity) :
    AgentBusyUnder s t step claim a ↔ agentBusyUnder s t step claim a = true := by
  unfold AgentBusyUnder agentBusyUnder
  by_cases hg : (t.id == "" || claim == "" || step.phase == Merging || step.owner) = true
  · simp only [hg, ↓reduceIte]
    refine iff_of_false ?_ (by intro h; cases h)
    rintro ⟨h1, h2, h3, h4, -⟩
    simp [h1, h2, h3, h4] at hg
  · have hg' := hg
    simp only [Bool.or_eq_true, beq_iff_eq, not_or, Bool.not_eq_true] at hg'
    obtain ⟨⟨⟨h1, h2⟩, h3⟩, h4⟩ := hg'
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    by_cases hr : agentRunning s t.id a = true
    · simp only [hr, ↓reduceIte]
      exact iff_of_true ⟨h1, h2, h3, h4, Or.inl ((runsUnder_iff _ _ _).2 hr)⟩ rfl
    · have hnr : ¬ RunsUnder s t.id a := fun h => hr ((runsUnder_iff _ _ _).1 h)
      simp only [hr, Bool.false_eq_true, ↓reduceIte, h1, h2, h3, h4, hnr, false_or, true_and, ne_eq,
        not_false_eq_true]
      unfold WaitsFor
      by_cases hk : s.runningAgentsKnown = true
      · simp only [hk, ↓reduceIte, Id.run_bind]
        rw [forIn_any]
        by_cases hany : (s.agentWaiters.any fun w => w.task != t.id && w.generation == s.generation &&
            !w.childrenHeld && invalidAgentWait s w == "" &&
            agentsMatch a { planned := w.agent, claim := w.claimAgent }) = true
        · simp only [hany, ↓reduceIte]
          obtain ⟨w, hw, hc⟩ := List.any_eq_true.1 hany
          simp only [Bool.and_eq_true, bne_iff_ne, beq_iff_eq, Bool.not_eq_true'] at hc
          exact iff_of_true ⟨w, hw, hc.1.1.1.1, hc.1.1.1.2, hc.1.1.2, by rw [staleWait_eq]; exact hc.1.2,
            (sameAgent_iff _ _).2 hc.2⟩ rfl
        · simp only [hany, Bool.false_eq_true, ↓reduceIte]
          refine iff_of_false ?_ (by intro h; cases h)
          rintro ⟨w, hw, c1, c2, c3, c4, c5⟩
          rw [staleWait_eq] at c4
          exact hany (List.any_eq_true.2 ⟨w, hw, by simp [c1, c2, c3, c4, (sameAgent_iff _ _).1 c5]⟩)
      · have hk' : s.runningAgentsKnown = false := by simpa using hk
        simp only [hk', Bool.false_eq_true, ↓reduceIte, Id.run_bind]
        let Q := fun u : Task => u.id ≠ t.id ∧ (stepAt u u.«at»).2 = true ∧ u.state = TaskRunning ∧
          u.wait = WaitAgent ∧ u.agentHeldByChildren = false ∧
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

/-- The ready rule is the copy's `agentWaitReady`. -/
theorem waitReady_iff (s : State) (j : Nat) : WaitReady s j ↔ agentWaitReady s j = true := by
  unfold WaitReady agentWaitReady MemberHolds WaitAgentOf waitView
  simp only [taskWithId_any]
  generalize s.agentWaiters.getD j default = w
  cases hti : taskIndex s.tasks w.task with
  | mk ti ok =>
  dsimp only
  by_cases hg : (!ok || (s.tasks.getD ti default).state != TaskRunning || w.childrenHeld ||
      (s.tasks.getD ti default).agentHeldByChildren) = true
  · simp only [hg, ↓reduceIte]
    refine iff_of_false ?_ (by intro h; cases h)
    rintro ⟨h1, h2, -, -, -⟩
    simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at h1
    rw [h1.1, h1.2.1, h1.2.2, h2] at hg
    exact absurd hg (by decide)
  · have hg' := hg
    simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, not_or, ne_eq, Classical.not_not,
      Bool.not_eq_true] at hg'
    obtain ⟨⟨⟨hok, hst⟩, hch⟩, hah⟩ := hg'
    have hok2 : ok = true := by simpa using hok
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [taskWithId_eq, hti, hok2, ↓reduceIte]
    generalize hv : (if memberStanding (s.tasks.getD ti default) w.place = true then
      memberView (s.tasks.getD ti default) w.place else s.tasks.getD ti default) = V
    generalize hid : (if (stepAt V w.place).2 = true then startIdentity s V (stepAt V w.place).1 w.claim
      else ({ planned := w.agent, claim := w.claimAgent } : AgentIdentity)) = I
    by_cases hr : (agentRunning s w.task I || (memberStanding (s.tasks.getD ti default) w.place &&
        groupAgentRunning s V w.place I)) = true
    · simp only [hr, ↓reduceIte]
      refine iff_of_false ?_ (by intro h; cases h)
      rintro ⟨-, -, h3, h3m, -⟩
      simp only [Bool.or_eq_true, Bool.and_eq_true] at hr
      rcases hr with hr | hr
      · exact h3 ((runsUnder_iff _ _ _).2 hr)
      · exact h3m hr
    · have hr' := hr
      simp only [Bool.or_eq_true, Bool.and_eq_true, not_or] at hr'
      obtain ⟨hr1, hr2⟩ := hr'
      simp only [hr, Bool.false_eq_true, ↓reduceIte, Id.run_bind]
      let E := fun e : AgentWaiter => e.generation = s.generation ∧ e.childrenHeld = false ∧ staleWait s e = "" ∧
        ((taskIndex s.tasks e.task).2 && ((s.tasks.getD (taskIndex s.tasks e.task).1 default).state == TaskRunning &&
          !(s.tasks.getD (taskIndex s.tasks e.task).1 default).agentHeldByChildren)) = true ∧
        SameAgent I { planned := e.agent, claim := e.claimAgent }
      rw [forIn_congr _ _ (g := fun e _ => if decide (E e) = true then pure (ForInStep.done (some false, ()))
        else pure (ForInStep.yield (none, ()))) ?_, forIn_any]
      · have hpre : (true && ((s.tasks.getD ti default).state == TaskRunning &&
            !(s.tasks.getD ti default).agentHeldByChildren)) = true := by
          rw [hst, hah]
          decide
        have hnr : ¬ RunsUnder s w.task I :=
          fun h => hr1 ((runsUnder_iff _ _ _).1 h)
        by_cases hany : ((s.agentWaiters.take j).any fun e => decide (E e)) = true
        · simp only [hany, ↓reduceIte]
          refine iff_of_false ?_ (by intro h; cases h)
          rintro ⟨-, -, -, -, h4⟩
          obtain ⟨e, he, hp⟩ := List.any_eq_true.1 hany
          obtain ⟨e1, e2, e3, e4, e5⟩ := of_decide_eq_true hp
          exact h4 e he e1 e2 e3 e4 e5
        · simp only [hany, Bool.false_eq_true, ↓reduceIte]
          refine iff_of_true ⟨hpre, hch, hnr, hr2, fun e he e1 e2 e3 e4 e5 => ?_⟩ rfl
          exact hany (List.any_eq_true.2 ⟨e, he, decide_eq_true ⟨e1, e2, e3, e4, e5⟩⟩)
      · intro e b
        simp only [E, staleWait_eq]
        split
        · rename_i hk
          rw [ite_eq_right]
          rintro hp
          obtain ⟨e1, e2, e3, -, -⟩ := of_decide_eq_true hp
          simp [e1, e2, e3] at hk
        · rename_i hk
          simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Classical.not_not] at hk
          obtain ⟨⟨k1, k2⟩, k3⟩ := hk
          have k2' : e.childrenHeld = false := by simpa using k2
          simp only [k1, k2', k3, true_and, decide_eq_true_eq]
          split <;> (try split) <;> first | rfl | (exfalso; simp_all [sameAgent_iff]; done)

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

end Workflow

namespace Workflow.HeldRelease

/-- Both the running projection and the task's line read the logical agent of the same planned member
(`pods/pods.go:468–484`, `record/record_running.go:155–173,181–199`, `workflowcore/line.go:187–205`).
The core's only insertion also takes the member's planned agent (`core/workflow/agent_wait.go:93–101`). -/
def MemberAgentsMatch (s : State) : Prop :=
  ∀ o ∈ s.runningAgents, ∀ t ∈ (taskWithId s o.task).toList,
    memberStanding t o.place = true → o.agent = (stepAt t o.place).1.agent

instance (s : State) : Decidable (MemberAgentsMatch s) := by unfold MemberAgentsMatch; infer_instance

/-- Planned running rows require an empty `step_wait` (`pods/pods.go:388–398`, `record/store.go:631,644–649`).
`RunningOf` preserves the row's task; its unplanned branch uses the default task (`record/record_running.go:109–133,155–173`).
The attestation, join and ordinary agent wait writers remove the old occupants before setting the wait
(`core/workflow/attest.go:829–837,1194–1198`, `core/workflow/step.go:444–470`, `agent_wait.go:397–400`).
The workflow loader copies those task ids and reads `step_wait` only for planned tasks (`workflowcore/load.go:105–112,267–276`). -/
def OccupantTasksWaitEmpty (s : State) : Prop :=
  ∀ o ∈ s.runningAgents, ∀ t ∈ (taskWithId s o.task).toList, t.wait = ""

instance (s : State) : Decidable (OccupantTasksWaitEmpty s) := by unfold OccupantTasksWaitEmpty; infer_instance

/-- A children wait that holds a planned task's start also changes the task's projected state.
The flag and the state read the same `WaitHolds` test (`workflowcore/load.go:91–100`,
`record/record_holds.go:162–165`, `workflowcore/line.go:231–252`). -/
def ChildrenHeldTaskAwaits (s : State) : Prop :=
  ∀ t ∈ s.tasks, t.agentHeldByChildren = true → t.state = TaskAwaitingChildren

instance (s : State) : Decidable (ChildrenHeldTaskAwaits s) := by unfold ChildrenHeldTaskAwaits; infer_instance

/-- The loader reads the children-wait owner from the record and projects its held task as awaiting children
(`workflowcore/load.go:86–87,793–800`, `workflowcore/line.go:249–252`). -/
def ChildrenWaitOwnerAwaits (s : State) : Prop :=
  ∀ t ∈ s.tasks, s.childrenWait.owner ≠ "" → s.childrenWait.owner = t.id → t.state = TaskAwaitingChildren

instance (s : State) : Decidable (ChildrenWaitOwnerAwaits s) := by unfold ChildrenWaitOwnerAwaits; infer_instance

/-- An open retro is read at its appended retro place, or at zero, never at a numbered step.
`workflowcore/settle_inputs.go:68–84` reads the stored retro kind; `workflowcore/line.go:82–105,121–143,193–211`
projects it outside the steps of the plan, as `core/workflow/step.go:695–697` requires.
`TestALoadedRetroRunNeverStandsAtANumberedStepPlace` checks both projections in `workflowcore/take_keeps_move_test.go`. -/
def RetroOpenOffStepPlaces (s : State) : Prop :=
  ∀ r ∈ s.openRuns, r.retroOpen = true → ∀ t ∈ s.tasks, t.id = r.task →
    isStepPlace t r.place = false

instance (s : State) : Decidable (RetroOpenOffStepPlaces s) := by unfold RetroOpenOffStepPlaces; infer_instance

/-- Busy entry withdraws owes by task and place before queueing, and release removes the wait before owing
(`core/workflow/group.go:232–243,286–296`). A ready move also withdraws the member's wait before owing
(`core/workflow/step.go:480–486,499–519`).
Grouped hand-off skips a current owned wait or an owed start at the same key (`group.go:307–322,387–398`).
Rule 8c checks for an existing wait before re-owing (`step.go:169–181,1102–1113`).
Stopping a task ends its unrun owes (`workflow/plan_stop.go:74–78`, `corerun/workflowcore/events.go:148–188`).
The composed runner retires older abandoned owes before applying the incoming event
(`corerun/workflowcore/owed.go:65–100`, `load.go:150–156`, `composed.go:145–155`). -/
def MemberWaitsUnowed (s : State) : Prop :=
  ∀ w ∈ s.agentWaiters, invalidAgentWait s w = "" →
    ∀ t ∈ (taskWithId s w.task).toList, memberStanding t w.place = true →
      ∀ o ∈ s.owed, o.task = w.task → o.place ≠ w.place

instance (s : State) : Decidable (MemberWaitsUnowed s) := by unfold MemberWaitsUnowed; infer_instance

def validMemberWait (s : State) (w : AgentWaiter) : Bool :=
  invalidAgentWait s w == "" && (taskWithId s w.task).any (fun t => memberStanding t w.place)

def SameWaitKey (a b : AgentWaiter) : Prop :=
  a.task = b.task ∧ a.place = b.place ∧ a.role = b.role

theorem pairwise_filter_iff {α : Type} (p : α → Bool) (R : α → α → Prop) (xs : List α) :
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

/-- A start point removes one episode, so another valid wait at that member's key cannot remain to start again.
`waitMember` withdraws previous waits by task and place before inserting one (`core/workflow/group.go:252–267`);
`waitAgent` does the same by task (`agent_wait.go:131–148,207–209`).
The loader reconstructs the waits from open start obligations and keeps their episodes
(`corerun/workflowcore/settle_inputs.go:147–178,228–240`). -/
def MemberWaitsUnique (s : State) : Prop :=
  (s.agentWaiters.filter (validMemberWait s)).Pairwise (fun a b => ¬ SameWaitKey a b)

instance (s : State) : Decidable (MemberWaitsUnique s) := by unfold MemberWaitsUnique SameWaitKey; infer_instance

theorem memberWaitsUnique_iff (s : State) :
    MemberWaitsUnique s ↔ s.agentWaiters.Pairwise (fun a b =>
      validMemberWait s a = true → validMemberWait s b = true → ¬ SameWaitKey a b) :=
  pairwise_filter_iff (validMemberWait s) (fun a b => ¬ SameWaitKey a b) s.agentWaiters

/-- Removing the selected index leaves no second valid wait for the same step. -/
theorem removeUniqueMemberWait {s : State} {i : Nat} (hi : i < s.agentWaiters.length)
    (hU : MemberWaitsUnique s) (hSel : validMemberWait s (s.agentWaiters.getD i default) = true) :
    ∀ w ∈ s.agentWaiters.eraseIdx i, validMemberWait s w = true →
      ¬ SameWaitKey w (s.agentWaiters.getD i default) := by
  have he : s.agentWaiters.getD i default = s.agentWaiters[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  rw [he] at hSel ⊢
  intro w hw hv hk
  obtain ⟨j, hj, hji, rfl⟩ := List.mem_eraseIdx_iff_getElem.1 hw
  have hRel := List.pairwise_iff_getElem.1 ((memberWaitsUnique_iff s).1 hU)
  rcases Nat.lt_or_gt_of_ne hji with h | h
  · exact hRel _ _ hj hi h hv hSel hk
  · exact hRel _ _ hi hj h hSel hv ⟨hk.1.symm, hk.2.1.symm, hk.2.2.symm⟩

/-- A task-wide wait can hide a current member start from the queue's validity check. -/
def RevivableAfterTaskWaitClear (s : State) (w : AgentWaiter) : Prop :=
  w.generation = s.generation ∧ w.episode ≠ 0 ∧
    ∃ t ∈ (taskWithId s w.task).toList, t.wait ≠ "" ∧
      invalidAgentWait { s with tasks := putTask s.tasks (taskIndex s.tasks w.task).1 { t with wait := "" } } w = ""

instance (s : State) (w : AgentWaiter) : Decidable (RevivableAfterTaskWaitClear s w) := by
  unfold RevivableAfterTaskWaitClear
  infer_instance

theorem revivableAfterTaskWaitClear_iff {s : State} {w : AgentWaiter} {t : Task}
    (hLookup : taskWithId s w.task = some t) :
    RevivableAfterTaskWaitClear s w ↔
      w.generation = s.generation ∧ w.episode ≠ 0 ∧ t.wait ≠ "" ∧ tookReport t w.place = false ∧
        memberStanding { t with wait := "" } w.place = true ∧ WantsWait s t w := by
  let i := (taskIndex s.tasks w.task).1
  let u : Task := { t with wait := "" }
  let cleared := { s with tasks := putTask s.tasks i u }
  have index (l : List Task) : taskIndex l w.task =
      match l.findIdx? (fun v => v.id == w.task) with
      | some j => (j, true)
      | none => (0, false) := by
    have h := AgentWaitRules.findIdx_loop w.task l 0
    unfold taskIndex
    simp only [Id.run_bind] at h ⊢
    rw [h]
    cases l.findIdx? (fun v => v.id == w.task) <;> simp
  have hFound : (taskIndex s.tasks w.task).2 = true := by
    rw [taskWithId_eq] at hLookup
    split at hLookup
    · assumption
    · contradiction
  have hIdx : s.tasks.findIdx? (fun v => v.id == w.task) = some i := by
    cases he : s.tasks.findIdx? (fun v => v.id == w.task) with
    | none => simp [index s.tasks, he] at hFound
    | some j => simp [i, index s.tasks, he]
  obtain ⟨hi, hKey, hEarlier⟩ := List.findIdx?_eq_some_iff_getElem.1 hIdx
  have he : s.tasks[i] = t := by
    rw [taskWithId_eq, if_pos hFound] at hLookup
    have he := Option.some.inj hLookup
    rwa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] at he
  have hNewIdx : cleared.tasks.findIdx? (fun v => v.id == w.task) = some i := by
    rw [List.findIdx?_eq_some_iff_getElem]
    have hj : i < cleared.tasks.length := by simpa only [cleared, putTask, List.length_set] using hi
    refine ⟨hj, ?_, ?_⟩
    · simpa only [cleared, putTask, List.getElem_set_self, u, he] using hKey
    · intro j hj' hp
      have hn : j ≠ i := Nat.ne_of_lt hj'
      have hSame : (s.tasks.set i u)[j]'(by rw [List.length_set]; exact Nat.lt_trans hj' hi) =
          s.tasks[j]'(Nat.lt_trans hj' hi) := by simp [hn, Ne.symm hn]
      apply hEarlier j hj'
      change (((s.tasks.set i u)[j]'(by rw [List.length_set]; exact Nat.lt_trans hj' hi)).id == w.task) = true at hp
      rwa [hSame] at hp
  have hCleared : taskWithId cleared w.task = some u := by
    rw [taskWithId_eq, index cleared.tasks, hNewIdx]
    simp [cleared, putTask, List.getD_eq_getElem?_getD, hi]
  have hValid (hg : w.generation = s.generation) :
      invalidAgentWait cleared w = "" ↔
        tookReport t w.place = false ∧ memberStanding u w.place = true ∧ WantsWait s t w := by
    have hgen : w.generation = cleared.generation := hg
    have hNo : ¬ KeepsWaitAt u w.place := by simp [u, KeepsWaitAt, WaitAgent]
    have hWant : WantsWait cleared u w ↔ WantsWait s t w := Iff.rfl
    have hReport : tookReport u w.place = tookReport t w.place := rfl
    rw [← staleWait_eq]
    unfold staleWait
    rw [if_neg (not_not_intro hgen), hCleared]
    cases hr : tookReport t w.place <;> by_cases hs : memberStanding u w.place = true <;>
      by_cases hw : WantsWait s t w <;>
      simp [hReport, hr, hNo, hWant, hs, hw, Core.EntrySuperseded, Core.NoLongerWanted]
  constructor
  · rintro ⟨hg, he, v, hV, hw, hvalid⟩
    rw [hLookup, Option.toList_some, List.mem_singleton] at hV
    subst v
    exact ⟨hg, he, hw, (hValid hg).1 hvalid⟩
  · rintro ⟨hg, he, hw, hs⟩
    exact ⟨hg, he, t, by simp [hLookup], hw, (hValid hg).2 hs⟩

/-- The same key cannot be owed while a task-wide wait hides its member's held start. Entering an
attestation wait adds neither a wait nor an owe (`core/workflow/attest.go:829–837`), and the grouped
hand-off skips even a dormant owned wait at that key (`core/workflow/group.go:307–322,387–398`). -/
def MemberWaitsUnowedOnClear (s : State) : Prop :=
  ∀ w ∈ s.agentWaiters, RevivableAfterTaskWaitClear s w →
    ∀ o ∈ s.owed, o.task = w.task → o.place ≠ w.place

instance (s : State) : Decidable (MemberWaitsUnowedOnClear s) := by
  unfold MemberWaitsUnowedOnClear
  infer_instance

/-- Clearing a task wait adds no queue element (`core/workflow/agent_wait.go:404–412`).
The only two queue writers withdraw older waits before inserting a new one, by task or by task and
place (`agent_wait.go:131–148,207–215`, `core/workflow/group.go:252–267`). -/
def MemberWaitsUniqueOnClear (s : State) : Prop :=
  (s.agentWaiters.filter fun w => decide (RevivableAfterTaskWaitClear s w)).Pairwise
    (fun a b => ¬ (a.task = b.task ∧ a.place = b.place))

instance (s : State) : Decidable (MemberWaitsUniqueOnClear s) := by
  unfold MemberWaitsUniqueOnClear
  infer_instance

/-- The ordinary queue writer replaces earlier waits for the task; the member writer replaces
earlier waits at the same task and place (`core/workflow/agent_wait.go:131–148,207–215`,
`core/workflow/group.go:252–267`). The key stays unique even when a task wait hides an episode. -/
def CurrentOwnedKeysUnique (s : State) : Prop :=
  (s.agentWaiters.filter fun w => w.generation == s.generation && w.episode != 0).Pairwise
    (fun w v => ¬ (w.task = v.task ∧ w.place = v.place))

instance (s : State) : Decidable (CurrentOwnedKeysUnique s) := by
  unfold CurrentOwnedKeysUnique
  infer_instance

theorem CurrentOwnedKeysUnique.sublist {s u : State} (h : CurrentOwnedKeysUnique s)
    (hg : u.generation = s.generation) (hw : u.agentWaiters.Sublist s.agentWaiters) :
    CurrentOwnedKeysUnique u := by
  unfold CurrentOwnedKeysUnique at h ⊢
  rw [hg]
  exact h.sublist (hw.filter _)

theorem CurrentOwnedKeysUnique.memberWaitsUnique {s : State} (h : CurrentOwnedKeysUnique s)
    (hown : ∀ w ∈ s.agentWaiters, w.episode ≠ 0) : MemberWaitsUnique s := by
  have hLive (w : AgentWaiter) (hw : w ∈ s.agentWaiters) (hv : validMemberWait s w = true) :
      (w.generation == s.generation && w.episode != 0) = true := by
    have hV := ((Bool.and_eq_true _ _).mp hv).1
    have he : invalidAgentWait s w = "" := beq_iff_eq.mp hV
    have hg : w.generation = s.generation := by
      by_cases hn : w.generation = s.generation
      · exact hn
      · rw [← staleWait_eq] at he
        simp [staleWait, hn, Core.RunEnd] at he
    simp [hg, hown w hw]
  unfold CurrentOwnedKeysUnique at h
  rw [pairwise_filter_iff] at h
  apply (memberWaitsUnique_iff s).2
  refine h.imp_of_mem ?_
  intro w v hw hv hRel hValidW hValidV hKey
  exact hRel (hLive w hw hValidW) (hLive v hv hValidV) ⟨hKey.1, hKey.2.1⟩

theorem CurrentOwnedKeysUnique.memberWaitsUniqueOnClear {s : State} (h : CurrentOwnedKeysUnique s) :
    MemberWaitsUniqueOnClear s := by
  have hClear (w : AgentWaiter) (hv : decide (RevivableAfterTaskWaitClear s w) = true) :
      (w.generation == s.generation && w.episode != 0) = true := by
    obtain ⟨hg, he, _⟩ := of_decide_eq_true hv
    simp [hg, he]
  unfold CurrentOwnedKeysUnique at h
  unfold MemberWaitsUniqueOnClear
  rw [pairwise_filter_iff] at h ⊢
  exact h.imp (fun {w v} hr hw hv => hr (hClear w hw) (hClear v hv))

/-- info: 'Workflow.HeldRelease.CurrentOwnedKeysUnique.sublist' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CurrentOwnedKeysUnique.sublist
/--
info: 'Workflow.HeldRelease.CurrentOwnedKeysUnique.memberWaitsUnique' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms CurrentOwnedKeysUnique.memberWaitsUnique
/--
info: 'Workflow.HeldRelease.CurrentOwnedKeysUnique.memberWaitsUniqueOnClear' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms CurrentOwnedKeysUnique.memberWaitsUniqueOnClear

/-- A joined task uses member waits: the group branch runs before the ordinary `waitAgent` can set a task-wide wait
(`core/workflow/step.go:444–474`, `agent_wait.go:380–400`).
The carrier does not set `step_wait = agent` for a member (`corerun/workflowcore/carry.go:128–149,526–536`).
Running edits preserve the task's line; a stop, a change of place, or a new generation does not carry an ordinary wait
(`record/plan.go:1622–1625,1732–1737,1765–1786`). -/
def NoGroupedTaskAgentWait (s : State) : Prop :=
  ∀ t ∈ s.tasks, t.wait = WaitAgent → grouped t = false

instance (s : State) : Decidable (NoGroupedTaskAgentWait s) := by unfold NoGroupedTaskAgentWait; infer_instance

end Workflow.HeldRelease
