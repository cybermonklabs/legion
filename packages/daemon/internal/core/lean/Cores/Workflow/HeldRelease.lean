import Cores.Workflow.LegacyWaits
import Cores.Workflow.StartAgentRelease

/-!
# A fact's close leaves no held start whose agent is free (INFRA-6532's held release)

The close of a fact is the engine's settle of each issue the fact touched (`SettleFact`,
`workflow/run_end.go`): the core's `Settle` of the issue, whose carriers write the engine's moves it decides, among
them the start of each task its settle made ready (`runReady` → `StartReady`, `corerun/workflowcore/carry.go`); then
each start the settle handed the core is given (`giveStarts`): the `SettleStart` of its place, then the `Start`, which
the core decides as an `AwaitAgent`; and the hand-on of the agents the fact freed, `AgentAvailable` at the issue's
generation.

At #10082's head 1b239bf6 the hand-on runs between the settle and the hand-offs: `Events.Settle`
(`corerun/workflowcore/events.go:65-81`) applies the settle (`:74`) and then `agent_available` (`:77`), and
`SettleFact` gives the starts the settle made after it (`run_end.go:187` the `Settle`, `:194` `giveStarts("")`). A task
the settle starts stands at its step running, waiting for nothing, until its start is given, so the next load reads its
step among the running steps (`pods/pods.go:390`): the hand-on finds its agent held, and keeps a held start of that
agent waiting. The start, given after it, finds that held start an earlier waiter of its agent and waits behind it
(`awaitAgent`, `core/workflow/agent_wait.go`), which frees the agent; no hand-on follows, so the held start waits for an
agent no running step holds until its own work point (G1On10082's `held_release_test.go:180` on #10082).
`Faults/HeldReleaseEarly.lean` plants that order and refutes it.

This step moves the hand-on after the hand-offs, as main's settle hands agents on after its starts (`handOnAgents`
after `settleAttestations`, `run_end.go:134-140` at main 6ad3bb3e): `closeFact` is the settle, the engine's writes,
each hand-off, then the hand-on. A start handed in the settle still waits behind every held start of its agent
(`startBusy` reads every wait of the current generation that is not stale, `Step.lean`'s `agentBusyUnder`), so it
overtakes none of them.

- `agent_available_none_ready`: an agent-available fact of the state's generation, over an issue that does not linger
  and a state that keeps the loader's contracts (`LoadContract`), leaves no held start that may start (`StartReady`):
  no held start waits for an agent that no running step holds while no earlier held start waits for it.
- `close_releases_held` (`ReleasesHeld closeFact`): at the close of every fact whose hand-offs leave such a record, no
  held start is left that may start.
- `close_starts_earliest`: the close starts the first held start that may start, in the queue of the record the
  hand-offs leave (`Close` `started` among the close's effects).
- `Witness.fixed_releases`, `Witness.fixed_starts_a`: the case of G1On10082's test, closed in this order: `a`'s held
  start for `x` starts, and `u`, which the settle started, waits behind it.

The contracts are the loader's (`corerun/workflowcore/load.go`, `settle_inputs.go`): every event loads the record
afresh, so the hand-on reads a loaded state. `WaitersRunNothing`: the running agents are the running steps that wait
for nothing (`load.go:101-109`, `pods.go:377-390`), so no task that waits for its agent occupies one.
`HeldStartsOwned`: every held start the state keeps is the core's own (`episode ≠ 0`), so it records the agents its
step gives (`WantsWait`); the loader reads the core's own start obligations, each with the episode that opened it
(`settle_inputs.go:105-160`). Two of one task, neither stale, stand at one place under one claim and record one agent
(`twin_place`, `waitAgentOf_twin`): the hand-on needs no contract that the tasks differ (INFRA-6532, Review10082Lean's
ruling of 2026-12-19; `Progress.HeldBridge.loadContract_of_inv` discharges both contracts from guarantee 1's invariant,
which admits two held starts of one task).

Since S3, the hand-on's start of a stale step at its own place (`rerunWaits`) puts its task's occupant in place of the
one the task held, and that task waits for nothing at its merge, so it may hold an agent: the start frees that agent
after the pass went past an earlier held start waiting for it. LEGION's ruling of 2026-12-19 11:23:24Z runs the pass
again while a pass freed an agent and started a held start (`startPasses`), and `Faults/StartPassOnce.lean` plants the
single pass and refutes it. The proof walks each pass (`pass_none_ready`): a pass that frees no agent the pass started
from leaves no held start that may start; a pass that freed one runs again (`passes_none_ready`), with fewer held
starts, so the fuel, the queue's length and one, is never spent. Along the passes it keeps the contracts and
`WaitingFresh`, which the reconciling pass leaves: a held start of a task that waits for its agent is not stale. A held
start that may start and an earlier one of its task, both not stale, are twins: where the earlier could not start, nor
could the later (`ready_of_twin`). Once a pass starts a task's held start, the rest of the pass puts in no other
occupant of that task: its twins put in the same one (`startIdentity_put_self`, `rest_rerun`), or none at its merge
(`rest_waited`).
-/

namespace Workflow.HeldRelease

open Workflow StartAgent StartAgentStep StartAgentRelease LegacyWaits

set_option linter.unusedSimpArgs false

/-! ## The close of a fact -/

/-- The core's `Settle` of the issue, then `mid`, the engine's writes the next event loads: the starts the settle's
carriers make of the tasks it made ready (`runReady`), and the start of the next change (`changeAfterRunEnds`). -/
def settled (s : State) («at» : Core.Time) (mid : State → State) : State × List Effect :=
  let a := step s (NewSettle «at»)
  (mid a.1, a.2)

/-- One start the fact handed the core, given (`giveStarts`): the settle of its place (`SettleStart`, entry 0 and no
role, `run_end.go:345`), then the start (`Start`, the core's `AwaitAgent`, `:351-352`). -/
def give (o : State × List Effect) («at» : Core.Time) (h : Owe) : State × List Effect :=
  let a := step o.1 (NewSettleStartAgain «at» h.task h.place 0 "")
  let b := step a.1 (NewAwaitAgent «at» h)
  (b.1, o.2 ++ a.2 ++ b.2)

/-- Each start the fact handed the core, given in the order the fact made them. -/
def gives (o : State × List Effect) («at» : Core.Time) : List Owe → State × List Effect
  | [] => o
  | h :: hs => gives (give o «at» h) «at» hs

/-- The hand-on of the agents the fact freed: `AgentAvailable` at the issue's generation as the record holds it. -/
def handOn (o : State × List Effect) («at» : Core.Time) : State × List Effect :=
  let a := step o.1 (NewAgentAvailable «at» o.1.generation)
  (a.1, o.2 ++ a.2)

/-- The record the fact's hand-offs leave: its settle, the engine's writes, then each start it handed, given. -/
def handed (s : State) («at» : Core.Time) (mid : State → State) (hs : List Owe) : State × List Effect :=
  gives (settled s «at» mid) «at» hs

/-- The close of a fact in this step's order: the settle, the engine's writes, each hand-off, then the hand-on. -/
def closeFact (s : State) («at» : Core.Time) (mid : State → State) (hs : List Owe) : State × List Effect :=
  handOn (handed s «at» mid hs) «at»

/-! ## The loader's contracts -/

/-- Every held start the state keeps is the core's own: its episode is the obligation that opened it. -/
def HeldStartsOwned (s : State) : Prop := ∀ w ∈ s.agentWaiters, w.episode ≠ 0

instance (s : State) : Decidable (HeldStartsOwned s) := by unfold HeldStartsOwned; infer_instance

/-- No running agent is of a task whose step waits for its agent. -/
def WaitersRunNothing (s : State) : Prop :=
  ∀ o ∈ s.runningAgents, (taskWithId s o.task).all (fun t => t.wait != WaitAgent) = true

instance (s : State) : Decidable (WaitersRunNothing s) := by unfold WaitersRunNothing; infer_instance

/-- The loader's contracts the hand-on reads. -/
def LoadContract (s : State) : Prop := WaitersRunNothing s ∧ HeldStartsOwned s

instance (s : State) : Decidable (LoadContract s) := by unfold LoadContract; infer_instance

/-- The guarantee over a close: at the close of every fact whose hand-offs leave a record of an issue that does not
linger and that keeps the loader's contracts, no held start is left that may start. -/
def ReleasesHeld (close : State → Core.Time → (State → State) → List Owe → State × List Effect) : Prop :=
  ∀ (s : State) («at» : Core.Time) (mid : State → State) (hs : List Owe),
    (handed s «at» mid hs).1.lingers = false → LoadContract (handed s «at» mid hs).1 →
      ∀ j, ¬ StartReady (close s «at» mid hs).1 j

/-! ## The tasks a start leaves -/

theorem taskWithId_id {s : State} {id : String} {t : Task} (h : taskWithId s id = some t) : t.id = id := by
  unfold taskWithId at h
  have hp := _root_.List.find?_some h
  exact beq_iff_eq.mp hp

theorem tasks_map_id {s s' : State} {x : String} {X : Task} (hf : (taskIndex s.tasks x).2 = true)
    (ht : s'.tasks = s.tasks.set (taskIndex s.tasks x).1 X) (hX : X.id = x) :
    s'.tasks.map (·.id) = s.tasks.map (·.id) := by
  obtain ⟨-, hid⟩ := taskIndex_found_proof hf
  rw [ht]
  exact map_id_set (by rw [hid, hX])

/-- The task put in at the index of the first task of id `x`, of that id, is the task of `x`. -/
theorem taskWithId_set_self {s s' : State} {x : String} {X : Task} (hf : (taskIndex s.tasks x).2 = true)
    (ht : s'.tasks = s.tasks.set (taskIndex s.tasks x).1 X) (hX : X.id = x) : taskWithId s' x = some X := by
  obtain ⟨hlt, -⟩ := taskIndex_found_proof hf
  rw [taskWithId_eq, taskIndex_map (tasks_map_id hf ht hX), hf, ite_eq_left rfl, ht]
  simp [List.getD_eq_getElem?_getD, hlt]

/-- The task of every other id is as it was. -/
theorem taskWithId_set_ne {s s' : State} {x id : String} {X : Task} (hf : (taskIndex s.tasks x).2 = true)
    (ht : s'.tasks = s.tasks.set (taskIndex s.tasks x).1 X) (hX : X.id = x) (hne : id ≠ x) :
    taskWithId s' id = taskWithId s id := by
  obtain ⟨-, hid⟩ := taskIndex_found_proof hf
  rw [taskWithId_eq, taskWithId_eq, taskIndex_map (tasks_map_id hf ht hX)]
  cases hg : (taskIndex s.tasks id).2
  · rfl
  · obtain ⟨-, hid'⟩ := taskIndex_found_proof hg
    have hne' : (taskIndex s.tasks x).1 ≠ (taskIndex s.tasks id).1 := by
      intro he
      rw [he, hid'] at hid
      exact hne hid
    simp only [ite_eq_left rfl, ht, List.getD_eq_getElem?_getD, List.getElem?_set_ne hne']

theorem mem_set_of_ne {l : List Task} {u X : Task} {ti : Nat} (hu : u ∈ l) (hne : u ≠ l.getD ti default) :
    u ∈ l.set ti X := by
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hu
  have hji : ti ≠ j := by
    intro he
    subst he
    exact hne (by simp [List.getD_eq_getElem?_getD, hj])
  exact List.mem_iff_getElem.mpr ⟨j, by simpa using hj, by simp [List.getElem_set_ne hji]⟩

/-! ## What a start reads, beside its own task -/

theorem wantsWait_congr {s s' : State} (ha : s'.ownArchitect = s.ownArchitect) (t : Task) (w : AgentWaiter) :
    WantsWait s' t w = WantsWait s t w := by
  unfold WantsWait claimOf
  rw [ha]

/-- A held start of a task whose step waits for nothing, or which the state does not hold, is stale. -/
theorem keepsWait_of_fresh {s : State} {w : AgentWaiter} {t : Task} (h : staleWait s w = "")
    (ht : taskWithId s w.task = some t) : KeepsWaitAt t w.place := by
  unfold staleWait at h
  rw [ht] at h
  by_cases hg : w.generation ≠ s.generation
  · rw [ite_eq_left hg] at h
    exact absurd h (by decide)
  · rw [ite_eq_right hg] at h
    by_cases hk : KeepsWaitAt t w.place
    · exact hk
    · simp only [hk, not_false_eq_true, ↓reduceIte] at h
      exact absurd h (by decide)

theorem staleWait_congr {s s' : State} {w : AgentWaiter} (hg : s'.generation = s.generation)
    (ht : taskWithId s' w.task = taskWithId s w.task) (ha : s'.ownArchitect = s.ownArchitect) :
    staleWait s' w = staleWait s w := by
  unfold staleWait
  rw [hg, ht]
  cases taskWithId s w.task with
  | none => rfl
  | some t => simp only [wantsWait_congr ha t w]

theorem waitAgentOf_congr {s s' : State} {x : String} {w : AgentWaiter}
    (ht : taskWithId s' w.task = taskWithId s w.task) (hk : s'.runningAgentsKnown = s.runningAgentsKnown)
    (hR : PutAgents s.runningAgents s'.runningAgents x) (hne : w.task ≠ x) : WaitAgentOf s' w = WaitAgentOf s w := by
  unfold WaitAgentOf
  rw [ht]
  cases hw : taskWithId s w.task with
  | none => rfl
  | some t =>
    have hid : t.id = w.task := taskWithId_id hw
    simp only
    unfold startIdentity
    rw [hk, hR.find? (p := fun o => o.task == t.id && o.place == t.«at» && o.claimAgent != "") (fun y hy => by
      simp [hy, hid, Ne.symm hne])]

/-- A start that frees no running agent (`hkeep`) keeps every task another task runs under: the started task, at index
`ti`, waited for its agent, so it ran no step, or it stands as it stood (a stale step's start at its own place, S3). -/
theorem runsUnder_mono {s s' : State} {except : String} {a : AgentIdentity} {ti : Nat} {X : Task}
    (hk : s'.runningAgentsKnown = s.runningAgentsKnown) (ha : s'.ownArchitect = s.ownArchitect)
    (ht : s'.tasks = s.tasks.set ti X)
    (hT : (s.tasks.getD ti default).wait = WaitAgent ∨ X = s.tasks.getD ti default)
    (hkeep : ∀ o ∈ s.runningAgents, o ∈ s'.runningAgents)
    (h : RunsUnder s except a) : RunsUnder s' except a := by
  have hc : ∀ (u : Task) (p : Int64), claimOf s' u p = claimOf s u p := by
    intro u p
    unfold claimOf
    rw [ha]
  unfold RunsUnder at h ⊢
  rw [hk]
  by_cases hkn : s.runningAgentsKnown = true
  · rw [ite_eq_left hkn] at h ⊢
    obtain ⟨o, ho, h1, h2, h3⟩ := h
    exact ⟨o, hkeep o ho, h1, h2, h3⟩
  · rw [ite_eq_right hkn] at h ⊢
    obtain ⟨u, hu, h1, h2, h3, h4, h5, h6, h7, h8⟩ := h
    refine ⟨u, ?_, h1, h2, h3, h4, h5, h6, h7, by rw [hc]; exact h8⟩
    rw [ht]
    rcases hT with hT | hX
    · refine mem_set_of_ne hu fun he => ?_
      rw [← he, h4] at hT
      exact absurd hT (by decide)
    · rw [hX, C5Frames.set_getD_self]
      exact hu

/-! ## A start keeps every held start before it from starting -/

/-- What a start of the held start `i` of `s` leaves (`StartFrom`): the waits but its own, the issue's generation, its
architect and snapshot flag as they were; the task of `x`, the start's, put in at its index with that id, place and
line and waiting for nothing, where the task waited for its agent or stands as it stood (`same`: a stale step's start
at its own place, S3); and the running agents with at most one occupant of `x` put in. A stale step's start keeps its
task and puts in the occupant of that step at its place (`rerun`); any other start is of a task that waits for its
agent (`waits`). -/
structure StartFrame (s s' : State) (i : Nat) (x : String) (X : Task) : Prop where
  gen : s'.generation = s.generation
  arch : s'.ownArchitect = s.ownArchitect
  known : s'.runningAgentsKnown = s.runningAgentsKnown
  waiters : s'.agentWaiters = s.agentWaiters.take i ++ s.agentWaiters.drop (i + 1)
  found : (taskIndex s.tasks x).2 = true
  tasks : s'.tasks = s.tasks.set (taskIndex s.tasks x).1 X
  id : X.id = x
  wait : X.wait = ""
  agents : PutAgents s.runningAgents s'.runningAgents x
  same : (s.tasks.getD (taskIndex s.tasks x).1 default).wait = WaitAgent ∨
    X = s.tasks.getD (taskIndex s.tasks x).1 default
  atLine : X.«at» = (s.tasks.getD (taskIndex s.tasks x).1 default).«at» ∧
    X.line = (s.tasks.getD (taskIndex s.tasks x).1 default).line
  rerun : RerunWaitsAt (s.tasks.getD (taskIndex s.tasks x).1 default) (s.agentWaiters.getD i default).place →
    X = s.tasks.getD (taskIndex s.tasks x).1 default ∧
    s'.runningAgents = startedAgents s
      { s.tasks.getD (taskIndex s.tasks x).1 default with «at» := (s.agentWaiters.getD i default).place }
      (stepAt (s.tasks.getD (taskIndex s.tasks x).1 default) (s.agentWaiters.getD i default).place).1
      (s.agentWaiters.getD i default).claim
  waits : ¬ RerunWaitsAt (s.tasks.getD (taskIndex s.tasks x).1 default) (s.agentWaiters.getD i default).place →
    (s.tasks.getD (taskIndex s.tasks x).1 default).wait = WaitAgent

theorem ready_lt {s : State} {i : Nat} (h : StartReady s i) : i < s.agentWaiters.length := by
  refine Nat.lt_of_not_le fun hge => h.1 ?_
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hge]
  rfl

theorem ready_found {s : State} {i : Nat} (h : StartReady s i) :
    (taskIndex s.tasks (s.agentWaiters.getD i default).task).2 = true :=
  invalidAgentWait_found ((staleWait_eq _ _).symm.trans h.2.2.1)

/-- A start of a merge's step puts in no occupant. -/
theorem startedAgents_merging {s : State} {t : Task} {step : LineStep} {claim : String} (h : step.phase = Merging) :
    startedAgents s t step claim = s.runningAgents := by
  unfold startedAgents
  rw [if_neg (fun hc => hc.2.2.2.2 h)]

set_option maxHeartbeats 4000000 in
/-- Each way a start ends leaves its frame. -/
theorem StartFrom.startFrame {B : Stepping} {i : Nat} {s' : State} {effs : List Effect} (h : StartFrom B i s' effs)
    (hi : StartReady B.s i) : ∃ X, StartFrame B.s s' i (B.s.agentWaiters.getD i default).task X := by
  have hf := ready_found hi
  obtain ⟨-, hid⟩ := taskIndex_found_proof hf
  have hK : KeepsWaitAt (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 default)
      (B.s.agentWaiters.getD i default).place :=
    keepsWait_of_fresh hi.2.2.1 (by rw [taskWithId_eq, ite_eq_left hf])
  unfold StartFrom at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  generalize hT : B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 default = T
    at h1 h2 h3 h4 h5 h6 h7 hid hK
  by_cases hrw : RerunWaitsAt T (B.s.agentWaiters.getD i default).place
  · -- A stale step's held start, started at its own place (S3, R2): every task stays as it stood, and its task, at its
    -- merge, waits for nothing.
    have hset : B.s.tasks = B.s.tasks.set (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 T := by
      rw [← hT, C5Frames.set_getD_self]
    have hwaits : ¬ RerunWaitsAt (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 default)
        (B.s.agentWaiters.getD i default).place →
        (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 default).wait = WaitAgent :=
      fun h => (h (by rw [hT]; exact hrw)).elim
    rcases hv : ((stepAt T (B.s.agentWaiters.getD i default).place).1.phase == Merging &&
        takesMergeNow B.s { T with «at» := (B.s.agentWaiters.getD i default).place }) with _ | _
    · rcases hb : ((stepAt T (B.s.agentWaiters.getD i default).place).1.phase == Merging &&
          ({ T with «at» := (B.s.agentWaiters.getD i default).place } : Task).pullState == PullRequestMerged &&
          ({ T with «at» := (B.s.agentWaiters.getD i default).place } : Task).pullMergedIntoIssueBase) with _ | _
      · obtain ⟨hs, -⟩ := h7 hrw hv hb
        subst hs
        refine ⟨T, rfl, rfl, rfl, rfl, hf, hset, hid, hrw.2.1, ?_, Or.inr hT.symm, ⟨by rw [hT], by rw [hT]⟩,
          fun _ => ⟨hT.symm, by rw [hT]⟩, hwaits⟩
        rcases startedAgents_cases B.s { T with «at» := (B.s.agentWaiters.getD i default).place }
            (stepAt T (B.s.agentWaiters.getD i default).place).1 (B.s.agentWaiters.getD i default).claim with
          he | ⟨v, hv, he⟩
        · exact Or.inl he
        · exact Or.inr ⟨v, hv.trans hid, he⟩
      · obtain ⟨hs, -⟩ := h6 hrw hv hb
        subst hs
        have hph : (stepAt T (B.s.agentWaiters.getD i default).place).1.phase = Merging := by
          simp only [Bool.and_eq_true, beq_iff_eq] at hb
          exact hb.1.1
        exact ⟨T, rfl, rfl, rfl, rfl, hf, hset, hid, hrw.2.1, Or.inl rfl, Or.inr hT.symm, ⟨by rw [hT], by rw [hT]⟩,
          fun _ => ⟨hT.symm, by rw [hT, startedAgents_merging hph]⟩, hwaits⟩
    · obtain ⟨hs, -⟩ := h5 hrw hv
      subst hs
      have hph : (stepAt T (B.s.agentWaiters.getD i default).place).1.phase = Merging := by
        simp only [Bool.and_eq_true, beq_iff_eq] at hv
        exact hv.1
      exact ⟨T, rfl, rfl, rfl, rfl, hf, hset, hid, hrw.2.1, Or.inl rfl, Or.inr hT.symm, ⟨by rw [hT], by rw [hT]⟩,
        fun _ => ⟨hT.symm, by rw [hT, startedAgents_merging hph]⟩, hwaits⟩
  -- Any other held start is of a task that waits for its agent at the start's place (`KeepsWaitAt`).
  have hwa : T.wait = WaitAgent := (hK.1.resolve_right hrw).1
  have hrr : RerunWaitsAt (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 default)
      (B.s.agentWaiters.getD i default).place → False := fun h => hrw (by rw [hT] at h; exact h)
  have hwaits : ¬ RerunWaitsAt (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 default)
      (B.s.agentWaiters.getD i default).place →
      (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 default).wait = WaitAgent :=
    fun _ => by rw [hT]; exact hwa
  rcases hr : (retroHoldOf B.s { T with wait := "" }).2 with _ | _
  · rcases ht : ((stepAt T T.«at»).1.phase == Merging && takesMergeNow B.s
        (if HoldPoint { T with wait := "" } then { T with wait := "", retroHeldTold := [] }
          else { T with wait := "" })) with _ | _
    · rcases hm : ((stepAt T T.«at»).1.phase == Merging &&
          (if HoldPoint { T with wait := "" } then { T with wait := "", retroHeldTold := [] }
            else { T with wait := "" }).pullState == PullRequestMerged &&
          (if HoldPoint { T with wait := "" } then { T with wait := "", retroHeldTold := [] }
            else { T with wait := "" }).pullMergedIntoIssueBase) with _ | _
      · obtain ⟨hs, -⟩ := h4 hrw hr ht hm
        subst hs
        refine ⟨_, rfl, rfl, rfl, rfl, hf, rfl, ?_, ?_, ?_, Or.inl (by rw [hT]; exact hwa),
          ⟨by rw [hT]; split <;> rfl, by rw [hT]; split <;> rfl⟩, fun h => (hrr h).elim, hwaits⟩
        · show (if _ then _ else _ : Task).id = _
          split <;> exact hid
        · show (if _ then _ else _ : Task).wait = _
          split <;> rfl
        · rcases startedAgents_cases B.s T (stepAt T T.«at»).1 (B.s.agentWaiters.getD i default).claim with
            he | ⟨v, hv, he⟩
          · exact Or.inl he
          · exact Or.inr ⟨v, hv.trans hid, he⟩
      · obtain ⟨hs, -⟩ := h3 hrw hr ht hm
        subst hs
        refine ⟨_, rfl, rfl, rfl, rfl, hf, rfl, ?_, ?_, Or.inl rfl, Or.inl (by rw [hT]; exact hwa),
          ⟨by rw [hT]; split <;> rfl, by rw [hT]; split <;> rfl⟩, fun h => (hrr h).elim, hwaits⟩
        · show (if _ then _ else _ : Task).id = _
          split <;> exact hid
        · show (if _ then _ else _ : Task).wait = _
          split <;> rfl
    · obtain ⟨hs, -⟩ := h2 hrw hr ht
      subst hs
      refine ⟨_, rfl, rfl, rfl, rfl, hf, rfl, ?_, ?_, Or.inl rfl, Or.inl (by rw [hT]; exact hwa),
        ⟨by rw [hT]; split <;> rfl, by rw [hT]; split <;> rfl⟩, fun h => (hrr h).elim, hwaits⟩
      · show (if _ then _ else _ : Task).id = _
        split <;> exact hid
      · show (if _ then _ else _ : Task).wait = _
        split <;> rfl
  · obtain ⟨hs, -⟩ := h1 hrw hr
    subst hs
    refine ⟨_, rfl, rfl, rfl, rfl, hf, rfl, hid, rfl, ?_, Or.inl (by rw [hT]; exact hwa), ⟨by rw [hT], by rw [hT]⟩,
      fun h => (hrr h).elim, hwaits⟩
    rcases heldRetroAgents_cases B.s T with he | ⟨v, hv, he⟩
    · exact Or.inl he
    · exact Or.inr ⟨v, hv.trans hid, he⟩

theorem getD_erase_lt {l : List AgentWaiter} {i k : Nat} (hk : k < i) (hi : i < l.length) :
    (l.take i ++ l.drop (i + 1)).getD k default = l.getD k default := by
  have hlt : k < (l.take i).length := by rw [List.length_take]; omega
  rw [List.getD_eq_getElem?_getD, List.getElem?_append_left hlt, List.getElem?_take_of_lt hk,
    ← List.getD_eq_getElem?_getD]

theorem take_erase_le {l : List AgentWaiter} {i k : Nat} (hk : k ≤ i) (hi : i < l.length) :
    (l.take i ++ l.drop (i + 1)).take k = l.take k := by
  rw [List.take_append_of_le_length (by rw [List.length_take]; omega), List.take_take, Nat.min_eq_left hk]

theorem getD_waiter_mem {l : List AgentWaiter} {k : Nat} (h : k < l.length) : l.getD k default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]
  exact List.getElem_mem h

theorem mem_of_erase {l : List AgentWaiter} {i : Nat} {e : AgentWaiter} (h : e ∈ l.take i ++ l.drop (i + 1)) :
    e ∈ l := by
  rcases List.mem_append.1 h with h | h
  · exact List.mem_of_mem_take h
  · exact List.mem_of_mem_drop h

/-! ## Two held starts of one task -/

/-- A held start that is not stale: the step of its task at its place still wants it. -/
theorem wantsWait_of_fresh {s : State} {w : AgentWaiter} {t : Task} (h : staleWait s w = "")
    (ht : taskWithId s w.task = some t) : WantsWait s t w := by
  unfold staleWait at h
  rw [ht] at h
  by_cases hg : w.generation ≠ s.generation
  · rw [ite_eq_left hg] at h
    exact absurd h (by decide)
  · rw [ite_eq_right hg] at h
    by_cases hk : KeepsWaitAt t w.place
    · simp only [hk, not_true_eq_false, ↓reduceIte] at h
      by_cases hu : WantsWait s t w
      · exact hu
      · simp only [hu, not_false_eq_true, ↓reduceIte] at h
        exact absurd h (by decide)
    · simp only [hk, not_false_eq_true, ↓reduceIte] at h
      exact absurd h (by decide)

/-- A held start that is not stale is of the state's generation. -/
theorem generation_of_fresh {s : State} {w : AgentWaiter} (h : staleWait s w = "") : w.generation = s.generation := by
  unfold staleWait at h
  by_cases hg : w.generation ≠ s.generation
  · rw [ite_eq_left hg] at h
    exact absurd h (by decide)
  · exact Classical.not_not.1 hg

/-- A held start that is not stale is of a task the state holds. -/
theorem task_of_fresh {s : State} {w : AgentWaiter} (h : staleWait s w = "") : ∃ t, taskWithId s w.task = some t := by
  cases ht : taskWithId s w.task with
  | some t => exact ⟨t, rfl⟩
  | none =>
    exfalso
    have hcase : staleWait s w = Core.RunEnd ∨ staleWait s w = Core.TaskWithdrawn := by
      unfold staleWait
      rw [ht]
      split
      · exact Or.inl rfl
      · exact Or.inr rfl
    rcases hcase with hc | hc <;> rw [hc] at h <;> exact absurd h (by decide)

/-- A task keeps its held starts at one place: its own, where it waits for its agent, or the first of its stale steps,
where it waits for nothing (S3). -/
theorem twin_place {t : Task} {p q : Int64} (hp : KeepsWaitAt t p) (hq : KeepsWaitAt t q) : p = q := by
  rcases hp.1 with ⟨hw, ha⟩ | ⟨-, hw, -, hh⟩ <;> rcases hq.1 with ⟨hw', ha'⟩ | ⟨-, hw', -, hh'⟩
  · exact ha.symm.trans ha'
  · rw [hw] at hw'
    exact absurd hw' (by decide)
  · rw [hw] at hw'
    exact absurd hw' (by decide)
  · exact Option.some.inj (hh.symm.trans hh')

/-- **Two held starts of one task, neither stale, record one agent**: both stand at one place under one claim
(`twin_place`), and the core's own records the agents its step gives (`WantsWait` at `episode ≠ 0`). Where no running
agent is of that task, the agent a held start waits for is its step's (`startIdentity_none`). -/
theorem waitAgentOf_twin {s : State} {w u : AgentWaiter} (hv : staleWait s w = "") (hu : staleWait s u = "")
    (hep : u.episode ≠ 0) (hsame : u.task = w.task) (hn : ∀ o ∈ s.runningAgents, o.task ≠ w.task) :
    WaitAgentOf s w = ⟨u.agent, u.claimAgent⟩ := by
  obtain ⟨t, ht⟩ := task_of_fresh hv
  have htu : taskWithId s u.task = some t := by rw [hsame]; exact ht
  have hid : t.id = w.task := taskWithId_id ht
  have hp : u.place = w.place := twin_place (keepsWait_of_fresh hu htu) (keepsWait_of_fresh hv ht)
  obtain ⟨hstw, -, hclw, -⟩ := wantsWait_of_fresh hv ht
  obtain ⟨-, -, hclu, hagu⟩ := wantsWait_of_fresh hu htu
  have hc : u.claim = w.claim := by rw [← hclu, ← hclw, hp]
  obtain ⟨h1, h2, -⟩ := hagu hep
  unfold WaitAgentOf
  rw [ht]
  simp only [hstw, ↓reduceIte, startIdentity_none (by rw [hid]; exact hn)]
  rw [h1, h2, hp, hc]

/-- One identity that is some identity's agent is its own agent. -/
theorem sameAgent_right_self {a b : AgentIdentity} (h : SameAgent a b) : SameAgent b b := by
  rcases h with ⟨h1, h2⟩ | ⟨h1, h2⟩
  · exact Or.inl ⟨h2 ▸ h1, rfl⟩
  · exact Or.inr ⟨h2 ▸ h1, rfl⟩

/-- No running agent is of a task that waits for its agent (`WaitersRunNothing`). -/
theorem free_of_waiting {s : State} {x : String} {t : Task} (hW : WaitersRunNothing s)
    (ht : taskWithId s x = some t) (hwa : t.wait = WaitAgent) : ∀ o ∈ s.runningAgents, o.task ≠ x := by
  intro o ho hox
  have := hW o ho
  rw [hox, ht] at this
  simp only [Option.all_some] at this
  rw [hwa] at this
  exact absurd this (by decide)

/-- **A held start that may start, of a task that waits for its agent, has no earlier held start of its task that
records an agent**: the two would record one agent (`waitAgentOf_twin`; no running agent is of the task,
`free_of_waiting`), which the ready one's rule refuses (`WaitReady`'s earlier-waiter clause). -/
theorem not_ready_of_twin {s : State} {i : Nat} {x : String} (hi : StartReady s i)
    (hx : (s.agentWaiters.getD i default).task = x) (hW : WaitersRunNothing s)
    (hwa : (s.tasks.getD (taskIndex s.tasks x).1 default).wait = WaitAgent) {e : AgentWaiter}
    (he : e ∈ s.agentWaiters.take i) (hgen : e.generation = s.generation) (hch : e.childrenHeld = false)
    (hfresh : staleWait s e = "")
    (hrun : (taskWithId s e.task).any (fun u => u.state == TaskRunning && !u.agentHeldByChildren) = true)
    (hep : e.episode ≠ 0) (hname : SameAgent ⟨e.agent, e.claimAgent⟩ ⟨e.agent, e.claimAgent⟩) : e.task ≠ x := by
  intro hex
  have hf : (taskIndex s.tasks x).2 = true := hx ▸ ready_found hi
  have hT : taskWithId s x = some (s.tasks.getD (taskIndex s.tasks x).1 default) := by
    rw [taskWithId_eq, ite_eq_left hf]
  have hfree : ∀ o ∈ s.runningAgents, o.task ≠ (s.agentWaiters.getD i default).task := by
    rw [hx]; exact free_of_waiting hW hT hwa
  have hw := waitAgentOf_twin hi.2.2.1 hfresh hep (hex.trans hx.symm) hfree
  have hne := hi.2.2.2.2.2.2 e he hgen hch hfresh hrun
  rw [hw] at hne
  exact hne hname

/-- **A held start that may start makes an earlier one of its task, not stale, of an episode and not held by children,
one that may start**: the two stand at one place under one claim (`twin_place`), so each waits for the agent the other
does, every held start before the earlier is before the later, and what lets the later start lets the earlier. -/
theorem ready_of_twin {s : State} {i k : Nat} (hi : StartReady s i) (hk : k < i)
    (htask : (s.agentWaiters.getD k default).task = (s.agentWaiters.getD i default).task)
    (hfresh : staleWait s (s.agentWaiters.getD k default) = "") (hep : (s.agentWaiters.getD k default).episode ≠ 0)
    (hch : (s.agentWaiters.getD k default).childrenHeld = false) : StartReady s k := by
  unfold StartReady WaitReady at hi ⊢
  obtain ⟨-, -, hst, hrun, -, hnr, hear⟩ := hi
  have htk : ∀ e ∈ s.agentWaiters.take k, e ∈ s.agentWaiters.take i :=
    fun e he => (List.take_prefix_take_left (Nat.le_of_lt hk)).subset he
  generalize s.agentWaiters.getD i default = w at htask hst hrun hnr hear
  generalize s.agentWaiters.getD k default = u at htask hfresh hep hch ⊢
  obtain ⟨t, ht⟩ := task_of_fresh hst
  have htu : taskWithId s u.task = some t := by rw [htask]; exact ht
  have hp : u.place = w.place := twin_place (keepsWait_of_fresh hfresh htu) (keepsWait_of_fresh hst ht)
  obtain ⟨hstw, -, hclw, -⟩ := wantsWait_of_fresh hst ht
  obtain ⟨-, -, hclu, -⟩ := wantsWait_of_fresh hfresh htu
  have hc : u.claim = w.claim := by rw [← hclu, ← hclw, hp]
  have hag : WaitAgentOf s u = WaitAgentOf s w := by
    unfold WaitAgentOf
    rw [htu, ht]
    simp only [hp, hc, hstw, ↓reduceIte]
  refine ⟨hep, generation_of_fresh hfresh, hfresh, by rw [htask]; exact hrun, hch, by rw [htask, hag]; exact hnr, ?_⟩
  intro e he hgen hche hfe hrune
  rw [hag]
  exact hear e (htk e he) hgen hche hfe hrune

/-! ## The passes' invariant

The loader's contracts hold of the state the fact loads; along its passes the hand-on keeps them and `WaitingFresh`,
which the reconciling pass leaves: a held start of a task that waits for its agent is not stale. A start writes only its
own task, which then waits for nothing, so no task comes to wait for its agent in a pass. -/

/-- Every held start of a task that waits for its agent is not stale. -/
def WaitingFresh (s : State) : Prop :=
  ∀ w ∈ s.agentWaiters, (taskWithId s w.task).any (fun t => t.wait == WaitAgent) = true → staleWait s w = ""

/-- What the passes keep: the loader's contracts and `WaitingFresh`. -/
def PassInv (s : State) : Prop := WaitersRunNothing s ∧ HeldStartsOwned s ∧ WaitingFresh s

/-- The start of the ready held start `i` leaves every held start before it that could not start unable to start,
where it frees no running agent (`hkeep`). One of the started task is a twin of `i`, not stale (`WaitingFresh`, or as
it stood), so it could have started (`ready_of_twin`); one of another task reads as it did, and of the held starts
before it, one of the started task is a twin of `i` that records `i`'s agent (`not_ready_of_twin`), or reads as it
did. -/
theorem notReady_before {s s' : State} {i k : Nat} {x : String} {X : Task}
    (hx : (s.agentWaiters.getD i default).task = x) (F : StartFrame s s' i x X) (hi : StartReady s i)
    (hQ : PassInv s) (hkeep : ∀ o ∈ s.runningAgents, o ∈ s'.runningAgents)
    (hk : k < i) (hn : ¬ StartReady s k) : ¬ StartReady s' k := by
  intro hr
  apply hn
  obtain ⟨hW, hO, hF⟩ := hQ
  have hlen := ready_lt hi
  have hwk : s'.agentWaiters.getD k default = s.agentWaiters.getD k default := by
    rw [F.waiters]; exact getD_erase_lt hk hlen
  have htask : ∀ id, id ≠ x → taskWithId s' id = taskWithId s id :=
    fun id hne => taskWithId_set_ne F.found F.tasks F.id hne
  have hT : taskWithId s x = some (s.tasks.getD (taskIndex s.tasks x).1 default) := by
    rw [taskWithId_eq, ite_eq_left F.found]
  have hself : taskWithId s' x = some X := taskWithId_set_self F.found F.tasks F.id
  have hkm : s.agentWaiters.getD k default ∈ s.agentWaiters := getD_waiter_mem (by omega)
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := hr
  rw [hwk] at h1 h2 h3 h4 h5 h6 h7
  by_cases hkx : (s.agentWaiters.getD k default).task = x
  · have hfk : staleWait s (s.agentWaiters.getD k default) = "" := by
      rcases F.same with hwa | hXT
      · refine hF _ hkm ?_
        rw [hkx, hT, Option.any_some, hwa]
        rfl
      · rw [← staleWait_congr F.gen (by rw [hkx, hself, hT, hXT]) F.arch]
        exact h3
    exact ready_of_twin hi hk (hkx.trans hx.symm) hfk h1 h5
  · have hst := staleWait_congr F.gen (htask _ hkx) F.arch
    have hag := waitAgentOf_congr (htask _ hkx) F.known F.agents hkx
    refine ⟨h1, h2.trans F.gen, hst.symm.trans h3, ?_, h5, fun hrun => h6 ?_, ?_⟩
    · rw [htask _ hkx] at h4; exact h4
    · rw [hag]
      exact runsUnder_mono F.known F.arch F.tasks F.same hkeep hrun
    · intro e he hgen hch hfresh hrun hsame
      have he' : e ∈ s'.agentWaiters.take k := by
        rw [F.waiters, take_erase_le (Nat.le_of_lt hk) hlen]; exact he
      have heI : e ∈ s.agentWaiters.take i := (List.take_prefix_take_left (Nat.le_of_lt hk)).subset he
      by_cases hex : e.task = x
      · rcases F.same with hwa | hXT
        · exact not_ready_of_twin hi hx hW hwa heI hgen hch hfresh hrun (hO e (List.mem_of_mem_take heI))
            (sameAgent_right_self hsame) hex
        · have hte : taskWithId s' e.task = taskWithId s e.task := by rw [hex, hself, hT, hXT]
          refine h7 e he' (hgen.trans F.gen.symm) hch ?_ ?_ ?_
          · rw [staleWait_congr F.gen hte F.arch]; exact hfresh
          · rw [hte]; exact hrun
          · rw [hag]; exact hsame
      · refine h7 e he' (hgen.trans F.gen.symm) hch ?_ ?_ ?_
        · rw [staleWait_congr F.gen (htask _ hex) F.arch]; exact hfresh
        · rw [htask _ hex]; exact hrun
        · rw [hag]; exact hsame

/-- A start keeps the passes' invariant. -/
theorem contract_after {s s' : State} {i : Nat} {x : String} {X : Task} (F : StartFrame s s' i x X)
    (hQ : PassInv s) : PassInv s' := by
  obtain ⟨hW, hO, hF⟩ := hQ
  have htask : ∀ id, id ≠ x → taskWithId s' id = taskWithId s id :=
    fun id hne => taskWithId_set_ne F.found F.tasks F.id hne
  have hself : taskWithId s' x = some X := taskWithId_set_self F.found F.tasks F.id
  have hmem : ∀ e ∈ s'.agentWaiters, e ∈ s.agentWaiters := fun e he => by
    rw [F.waiters] at he; exact mem_of_erase he
  refine ⟨?_, fun w hw => hO w (hmem w hw), ?_⟩
  · intro o ho
    by_cases hox : o.task = x
    · rw [hox, hself]
      simp [F.wait, WaitAgent]
    · rw [htask _ hox]
      exact hW o (F.agents.mem ho hox)
  · intro w hw hwa
    by_cases hwx : w.task = x
    · rw [hwx, hself] at hwa
      simp [F.wait, WaitAgent] at hwa
    · rw [staleWait_congr F.gen (htask _ hwx) F.arch]
      rw [htask _ hwx] at hwa
      exact hF w (hmem w hw) hwa

/-- A starting pass keeps the passes' invariant. -/
theorem pass_contract :
    ∀ (n i : Nat) (B R : Stepping), StartPass none n i B R → PassInv B.s → PassInv R.s
  | 0, _, B, R, h, hQ => by
    rw [show R = B from h]
    exact hQ
  | n + 1, i, B, R, h, hQ => by
    have hnames : Names none B.s i := fun _ p => absurd p (by simp)
    by_cases hr : StartReady B.s i
    · obtain ⟨s', effs, hs, hp⟩ := h.1 ⟨hr, hnames⟩
      obtain ⟨X, F⟩ := StartFrom.startFrame hs hr
      exact pass_contract n i { s := s', effects := effs, «at» := B.«at» } R hp (contract_after F hQ)
    · exact pass_contract n (i + 1) B R (h.2 fun h' => hr h'.1) hQ

/-- A starting pass starts nothing, or leaves fewer held starts. -/
theorem pass_short :
    ∀ (n i : Nat) (B R : Stepping), StartPass none n i B R →
      R = B ∨ R.s.agentWaiters.length < B.s.agentWaiters.length
  | 0, _, B, R, h => Or.inl h
  | n + 1, i, B, R, h => by
    have hnames : Names none B.s i := fun _ p => absurd p (by simp)
    by_cases hr : StartReady B.s i
    · obtain ⟨s', effs, hs, hp⟩ := h.1 ⟨hr, hnames⟩
      obtain ⟨X, F⟩ := StartFrom.startFrame hs hr
      have hlt := ready_lt hr
      have hshort : s'.agentWaiters.length < B.s.agentWaiters.length := by
        rw [F.waiters]
        simp only [List.length_append, List.length_take, List.length_drop]
        omega
      right
      rcases pass_short n i { s := s', effects := effs, «at» := B.«at» } R hp with he | hl
      · rw [he]; exact hshort
      · exact Nat.lt_trans hl hshort
    · exact pass_short n (i + 1) B R (h.2 fun h' => hr h'.1)

/-! ## What the rest of a pass does to the occupants of a task it started

A start of a task waiting for its agent leaves it waiting for nothing, and every held start of it not stale stands at
its own place, a merge (`WaitedAt`): a start of it puts in no occupant, since a merge's step holds none. A stale step's
start (S3) leaves its task as it stood (`RerunAt`): a start of one of its twins puts in the occupant the first start put
in (`startIdentity_put_self`). Every other start keeps the task and its occupants. -/

/-- `put` writes `v` after the first `i` elements of `l`, and keeps after it a part of what followed them. -/
theorem put_split_twin {α : Type} [Inhabited α] (l : List α) (v : α) (cmp : α → α → Ordering) :
    ∃ i rest, put l v cmp = l.take i ++ v :: rest ∧ ∀ y ∈ rest, y ∈ l.drop i := by
  unfold put
  have hb : (binarySearchFunc l v cmp).2 = true → (binarySearchFunc l v cmp).1 < l.length := by
    unfold binarySearchFunc
    dsimp only [Id.run, bind, pure]
    intro h
    simp only [Bool.and_eq_true, decide_eq_true_eq] at h
    exact h.1
  generalize binarySearchFunc l v cmp = r at hb
  obtain ⟨i, found⟩ := r
  cases found
  · exact ⟨i, l.drop i, by simp, fun y hy => hy⟩
  · refine ⟨i, l.drop (i + 1), by simp [List.set_eq_take_append_cons_drop, hb rfl], fun y hy => ?_⟩
    rw [List.drop_eq_getElem_cons (hb rfl)]
    exact List.mem_cons_of_mem _ hy

/-- The occupants `startIdentity` reads for task `x` at place `p`: one with a claim agent. -/
def occPred (x : String) (p : Int64) (o : AgentOccupant) : Bool := o.task == x && o.place == p && o.claimAgent != ""

/-- The agent `startIdentity` names from `a` and what it found among the occupants. -/
def occIdOf (a : AgentIdentity) : Option AgentOccupant → AgentIdentity
  | some o => { a with claim := o.claimAgent }
  | none => a

/-- The occupant a start of task `x` at place `p` puts in, under identity `i0`. -/
def twinOcc (x : String) (p : Int64) (i0 : AgentIdentity) : AgentOccupant :=
  { task := x, place := p, agent := i0.planned, claimAgent := i0.claim, childrenHeld := false }

theorem startIdentity_known {s : State} (t : Task) (step : LineStep) (claim : String)
    (hk : s.runningAgentsKnown = true) :
    startIdentity s t step claim = occIdOf (agentOfStep step claim) (s.runningAgents.find? (occPred t.id t.«at»)) := by
  unfold startIdentity occPred
  rw [hk]
  simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  generalize s.runningAgents.find? (fun o => o.task == t.id && o.place == t.«at» && o.claimAgent != "") = r
  cases r <;> rfl

/-- **Putting in the occupant a start reads leaves what the next start reads**: the occupant `startIdentity` finds
after it is the one it found before, or the occupant put in, which carries the claim agent found before. -/
theorem find_put_twin (l : List AgentOccupant) (x : String) (p : Int64) (a : AgentIdentity) :
    occIdOf a ((put l (twinOcc x p (occIdOf a (l.find? (occPred x p)))) byTask).find? (occPred x p)) =
      occIdOf a (l.find? (occPred x p)) := by
  generalize hr0 : l.find? (occPred x p) = r0
  obtain ⟨i, rest, hput, hrest⟩ := put_split_twin l (twinOcc x p (occIdOf a r0)) byTask
  rw [hput]
  have hr0' : r0 = ((l.take i).find? (occPred x p)).or ((l.drop i).find? (occPred x p)) := by
    rw [← hr0, ← List.find?_append, List.take_append_drop]
  rw [List.find?_append, List.find?_cons]
  cases hpre : (l.take i).find? (occPred x p) with
  | some m =>
    rw [hpre] at hr0'
    simp [hr0']
  | none =>
    rw [hpre] at hr0'
    simp only [Option.none_or] at hr0' ⊢
    by_cases hc : (occIdOf a r0).claim = ""
    · have hpv : occPred x p (twinOcc x p (occIdOf a r0)) = false := by
        simp [occPred, twinOcc, hc]
      rw [hpv]
      have hnone : r0 = none := by
        cases hr : r0 with
        | none => rfl
        | some m =>
          exfalso
          have hm := List.find?_some (hr0'.symm.trans hr)
          rw [hr] at hc
          simp only [occIdOf] at hc
          simp [occPred, hc] at hm
      have hrn : rest.find? (occPred x p) = none := by
        rw [List.find?_eq_none]
        intro y hy
        rw [hnone] at hr0'
        exact List.find?_eq_none.1 hr0'.symm y (hrest y hy)
      simp [hrn, hnone, occIdOf]
    · have hpv : occPred x p (twinOcc x p (occIdOf a r0)) = true := by
        simp [occPred, twinOcc, hc]
      rw [hpv]
      cases r0 with
      | none => cases a; rfl
      | some m => rfl

/-- A start's identity after the occupant it reads was put in is the identity before. -/
theorem startIdentity_put_self {s s' : State} (V : Task) (step : LineStep) (claim : String)
    (hk : s'.runningAgentsKnown = s.runningAgentsKnown)
    (hr : s'.runningAgents = put s.runningAgents (twinOcc V.id V.«at» (startIdentity s V step claim)) byTask) :
    startIdentity s' V step claim = startIdentity s V step claim := by
  by_cases hkn : s.runningAgentsKnown = true
  · rw [startIdentity_known V step claim (hk.trans hkn), hr, startIdentity_known V step claim hkn]
    exact find_put_twin _ _ _ _
  · unfold startIdentity
    rw [hk]
    simp [hkn]

/-- After a start of a held start of task `x` that waited for its agent: `x` waits for nothing, and every held start of
`x` not stale stands at `x`'s place, a merge. -/
def WaitedAt (x : String) (s : State) : Prop :=
  ∃ X, taskWithId s x = some X ∧ X.wait = "" ∧
    ∀ w ∈ s.agentWaiters, w.task = x → staleWait s w = "" → w.place = X.«at» ∧ (stepAt X X.«at»).1.phase = Merging

/-- A ready held start of task `x` whose task is `T`: `T` is the task at `x`'s index. -/
theorem start_task {s : State} {i : Nat} {x : String} {T : Task} (hi : StartReady s i)
    (hx : (s.agentWaiters.getD i default).task = x) (hT : taskWithId s x = some T) :
    s.tasks.getD (taskIndex s.tasks x).1 default = T := by
  have hf : (taskIndex s.tasks x).2 = true := hx ▸ ready_found hi
  rw [taskWithId_eq, ite_eq_left hf] at hT
  exact Option.some.inj hT

/-- **The rest of a pass after a waited task's start keeps its occupants.** -/
theorem rest_waited (x : String) :
    ∀ (n i : Nat) (C R : Stepping), StartPass none n i C R → WaitedAt x C.s →
      ∀ y : AgentOccupant, y.task = x → (y ∈ R.s.runningAgents ↔ y ∈ C.s.runningAgents)
  | 0, _, C, R, h, _, _, _ => by rw [show R = C from h]
  | n + 1, i, C, R, h, hw, y, hy => by
    have hnames : Names none C.s i := fun _ p => absurd p (by simp)
    by_cases hr : StartReady C.s i
    · obtain ⟨s', effs, hs, hp⟩ := h.1 ⟨hr, hnames⟩
      obtain ⟨X', F⟩ := StartFrom.startFrame hs hr
      obtain ⟨X, hX, hXw, hXat⟩ := hw
      have key : (∀ z : AgentOccupant, z.task = x → (z ∈ s'.runningAgents ↔ z ∈ C.s.runningAgents)) ∧
          WaitedAt x s' := by
        by_cases hix : (C.s.agentWaiters.getD i default).task = x
        · have hT := start_task hr hix hX
          have hfr := hr.2.2.1
          obtain ⟨hpl, hph⟩ := hXat _ (getD_waiter_mem (ready_lt hr)) hix hfr
          have hK := keepsWait_of_fresh hfr (by rw [hix]; exact hX)
          have hrw : RerunWaitsAt X (C.s.agentWaiters.getD i default).place := by
            rcases hK.1 with ⟨hwa, -⟩ | h
            · rw [hXw] at hwa; exact absurd hwa (by decide)
            · exact h
          rw [← hix] at hT
          obtain ⟨hXX, hrun⟩ := F.rerun (by rw [hT]; exact hrw)
          rw [hT] at hXX hrun
          rw [hpl, startedAgents_merging (by exact hph)] at hrun
          have htasks : s'.tasks = C.s.tasks := by
            rw [F.tasks, hXX, ← hT, C5Frames.set_getD_self]
          have hall : ∀ id, taskWithId s' id = taskWithId C.s id := fun id => by
            unfold taskWithId; rw [htasks]
          refine ⟨fun z _ => by rw [hrun], X, by rw [hall]; exact hX, hXw, fun w hw' hwx hwf => ?_⟩
          have hwC : w ∈ C.s.agentWaiters := by rw [F.waiters] at hw'; exact mem_of_erase hw'
          exact hXat w hwC hwx (by rw [← staleWait_congr F.gen (hall _) F.arch]; exact hwf)
        · have hne : x ≠ (C.s.agentWaiters.getD i default).task := fun h => hix h.symm
          have hxs : taskWithId s' x = taskWithId C.s x := taskWithId_set_ne F.found F.tasks F.id hne
          refine ⟨fun z hz => ⟨fun hm => F.agents.mem hm (by rw [hz]; exact hne),
            fun hm => F.agents.keep hm (by rw [hz]; exact hne)⟩, X, by rw [hxs]; exact hX, hXw,
            fun w hw' hwx hwf => ?_⟩
          have hwC : w ∈ C.s.agentWaiters := by rw [F.waiters] at hw'; exact mem_of_erase hw'
          exact hXat w hwC hwx (by rw [← staleWait_congr F.gen (by rw [hwx]; exact hxs) F.arch]; exact hwf)
      exact (rest_waited x n i { s := s', effects := effs, «at» := C.«at» } R hp key.2 y hy).trans (key.1 y hy)
    · exact rest_waited x n (i + 1) C R (h.2 fun h' => hr h'.1) hw y hy

/-- What a stale step's start of task `x` at place `p` reads, as `startedAgents` reads it: the start's task `T` at `p`,
its step there, and the claim of that step. -/
def rerunCond (T : Task) (p : Int64) (s : State) : Prop :=
  s.runningAgentsKnown = true ∧ T.id ≠ "" ∧ claimOf s T p ≠ "" ∧ (stepAt T p).1.owner = false ∧
    (stepAt T p).1.phase ≠ Merging

instance (T : Task) (p : Int64) (s : State) : Decidable (rerunCond T p s) := by unfold rerunCond; infer_instance

/-- After a stale step's start of task `x` at place `p` (S3): `x` stands as `T`, which holds that start, a start of it
reads the identity `i0`, and where it puts in an occupant, the state holds the one it puts in. -/
def RerunAt (x : String) (T : Task) (p : Int64) (i0 : AgentIdentity) (s : State) : Prop :=
  taskWithId s x = some T ∧ RerunWaitsAt T p ∧
    startIdentity s { T with «at» := p } (stepAt T p).1 (claimOf s T p) = i0 ∧
    (rerunCond T p s → twinOcc T.id p i0 ∈ s.runningAgents)

theorem rerunCond_congr {T : Task} {p : Int64} {s s' : State} (hk : s'.runningAgentsKnown = s.runningAgentsKnown)
    (ha : s'.ownArchitect = s.ownArchitect) : rerunCond T p s' ↔ rerunCond T p s := by
  have hc : claimOf s' T p = claimOf s T p := by unfold claimOf; rw [ha]
  unfold rerunCond
  rw [hk, hc]

theorem startedAgents_rerun {s : State} {T : Task} {p : Int64} :
    startedAgents s { T with «at» := p } (stepAt T p).1 (claimOf s T p) =
      if rerunCond T p s then
        put s.runningAgents (twinOcc T.id p (startIdentity s { T with «at» := p } (stepAt T p).1 (claimOf s T p))) byTask
      else s.runningAgents := by
  unfold startedAgents rerunCond twinOcc
  rfl

/-- **The rest of a pass after a stale step's start keeps the occupant it put in, and puts in no other of its task.** -/
theorem rest_rerun (x : String) (T : Task) (p : Int64) (i0 : AgentIdentity) :
    ∀ (n i : Nat) (C R : Stepping), StartPass none n i C R → RerunAt x T p i0 C.s →
      RerunAt x T p i0 R.s ∧ R.s.runningAgentsKnown = C.s.runningAgentsKnown ∧ R.s.ownArchitect = C.s.ownArchitect ∧
        ∀ y ∈ R.s.runningAgents, y.task = x → y ∈ C.s.runningAgents
  | 0, _, C, R, h, hw => by
    rw [show R = C from h]
    exact ⟨hw, rfl, rfl, fun y hy _ => hy⟩
  | n + 1, i, C, R, h, hw => by
    have hnames : Names none C.s i := fun _ p => absurd p (by simp)
    by_cases hr : StartReady C.s i
    · obtain ⟨s', effs, hs, hp⟩ := h.1 ⟨hr, hnames⟩
      obtain ⟨X', F⟩ := StartFrom.startFrame hs hr
      obtain ⟨hX, hrw, hid0, hin⟩ := hw
      have hidT : T.id = x := taskWithId_id hX
      have hcl : claimOf s' T p = claimOf C.s T p := by unfold claimOf; rw [F.arch]
      have hcond := rerunCond_congr (T := T) (p := p) F.known F.arch
      have key : RerunAt x T p i0 s' ∧ ∀ y ∈ s'.runningAgents, y.task = x → y ∈ C.s.runningAgents := by
        by_cases hix : (C.s.agentWaiters.getD i default).task = x
        · have hT := start_task hr hix hX
          have hfr := hr.2.2.1
          have htx : taskWithId C.s (C.s.agentWaiters.getD i default).task = some T := by rw [hix]; exact hX
          have hK := keepsWait_of_fresh hfr htx
          have hKp : KeepsWaitAt T p := ⟨Or.inr hrw, Or.inl hrw.1⟩
          have hpl : (C.s.agentWaiters.getD i default).place = p := twin_place hK hKp
          obtain ⟨-, -, hclw, -⟩ := wantsWait_of_fresh hfr htx
          rw [← hix] at hT
          obtain ⟨hXX, hrun⟩ := F.rerun (by rw [hT, hpl]; exact hrw)
          rw [hT, hpl, ← hclw, hpl] at hrun
          rw [hT] at hXX
          rw [startedAgents_rerun, hid0] at hrun
          have htasks : s'.tasks = C.s.tasks := by
            rw [F.tasks, hXX, ← hT, C5Frames.set_getD_self]
          have hall : ∀ id, taskWithId s' id = taskWithId C.s id := fun id => by
            unfold taskWithId; rw [htasks]
          by_cases hc : rerunCond T p C.s
          · rw [if_pos hc] at hrun
            refine ⟨⟨by rw [hall]; exact hX, hrw, ?_, fun _ => by rw [hrun]; exact mem_put_self _ _ _⟩, ?_⟩
            · rw [hcl, ← hid0]
              exact startIdentity_put_self _ _ _ F.known (by rw [hrun, hid0])
            · intro y hy hyx
              rw [hrun] at hy
              rcases mem_put_cases hy with hy | hy
              · rw [hy]; exact hin hc
              · exact hy
          · rw [if_neg hc] at hrun
            refine ⟨⟨by rw [hall]; exact hX, hrw, ?_, fun h => absurd (hcond.1 h) hc⟩, fun y hy _ => by
              rw [hrun] at hy; exact hy⟩
            rw [hcl, ← hid0]
            unfold startIdentity
            rw [F.known, hrun]
        · have hne : x ≠ (C.s.agentWaiters.getD i default).task := fun h => hix h.symm
          have hxs : taskWithId s' x = taskWithId C.s x := taskWithId_set_ne F.found F.tasks F.id hne
          refine ⟨⟨by rw [hxs]; exact hX, hrw, ?_, fun h => F.agents.keep (hin (hcond.1 h)) ?_⟩,
            fun y hy hyx => F.agents.mem hy (by rw [hyx]; exact hne)⟩
          · rw [hcl, ← hid0]
            unfold startIdentity
            rw [F.known, F.agents.find? (p := fun o => o.task == ({ T with «at» := p } : Task).id &&
              o.place == ({ T with «at» := p } : Task).«at» && o.claimAgent != "") (fun y hy => by
                have hyT : y.task ≠ T.id := fun h => hne (by rw [← hidT, ← h, hy])
                simp [hyT])]
          · show T.id ≠ _
            rw [hidT]; exact hne
      obtain ⟨h1, h2, h3, h4⟩ := rest_rerun x T p i0 n i { s := s', effects := effs, «at» := C.«at» } R hp key.1
      exact ⟨h1, h2.trans F.known, h3.trans F.arch, fun y hy hyx => key.2 y (h4 y hy hyx) hyx⟩
    · exact rest_rerun x T p i0 n (i + 1) C R (h.2 fun h' => hr h'.1) hw

/-- What the rest of a pass after a start of the held start `i` of `x` does to `x`'s occupants: it puts in none it did
not hold after that start, and keeps each it held then that the stepping before the start did not. -/
theorem rest_after_start {B R : Stepping} {s' : State} {effs : List Effect} {n i : Nat} {X : Task}
    (hQ : PassInv B.s) (hr : StartReady B.s i)
    (F : StartFrame B.s s' i (B.s.agentWaiters.getD i default).task X)
    (hp : StartPass none n i { s := s', effects := effs, «at» := B.«at» } R) :
    (∀ y ∈ R.s.runningAgents, y.task = (B.s.agentWaiters.getD i default).task → y ∈ s'.runningAgents) ∧
    (∀ y ∈ s'.runningAgents, y.task = (B.s.agentWaiters.getD i default).task → y ∉ B.s.runningAgents →
      y ∈ R.s.runningAgents) := by
  generalize hxdef : (B.s.agentWaiters.getD i default).task = x at F
  obtain ⟨-, -, hF⟩ := hQ
  have hT0 : taskWithId B.s x = some (B.s.tasks.getD (taskIndex B.s.tasks x).1 default) := by
    rw [taskWithId_eq, ite_eq_left F.found]
  have hrr := F.rerun
  have hwt := F.waits
  have hal := F.atLine
  have hidT : (B.s.tasks.getD (taskIndex B.s.tasks x).1 default).id = x := (taskIndex_found_proof F.found).2
  generalize hTdef : B.s.tasks.getD (taskIndex B.s.tasks x).1 default = T at hT0 hrr hwt hal hidT
  have hfr := hr.2.2.1
  by_cases hrw : RerunWaitsAt T (B.s.agentWaiters.getD i default).place
  · obtain ⟨hXT, hrun⟩ := hrr hrw
    have htx : taskWithId B.s (B.s.agentWaiters.getD i default).task = some T := by rw [hxdef]; exact hT0
    obtain ⟨-, -, hclw, -⟩ := wantsWait_of_fresh hfr htx
    rw [← hclw] at hrun
    generalize (B.s.agentWaiters.getD i default).place = p at hrw hrun
    rw [startedAgents_rerun] at hrun
    have hcl : claimOf s' T p = claimOf B.s T p := by unfold claimOf; rw [F.arch]
    have hcond := rerunCond_congr (T := T) (p := p) F.known F.arch
    have htasks : s'.tasks = B.s.tasks := by rw [F.tasks, hXT, ← hTdef, C5Frames.set_getD_self]
    have hall : ∀ id, taskWithId s' id = taskWithId B.s id := fun id => by unfold taskWithId; rw [htasks]
    have hstart : RerunAt x T p (startIdentity B.s { T with «at» := p } (stepAt T p).1 (claimOf B.s T p)) s' := by
      by_cases hc : rerunCond T p B.s
      · rw [if_pos hc] at hrun
        refine ⟨by rw [hall]; exact hT0, hrw, ?_, fun _ => by rw [hrun]; exact mem_put_self _ _ _⟩
        rw [hcl]
        exact startIdentity_put_self _ _ _ F.known hrun
      · rw [if_neg hc] at hrun
        refine ⟨by rw [hall]; exact hT0, hrw, ?_, fun h => absurd (hcond.1 h) hc⟩
        rw [hcl]
        unfold startIdentity
        rw [F.known, hrun]
    obtain ⟨⟨-, -, -, hinR⟩, hkR, haR, hsub⟩ := rest_rerun x T p _ n i _ R hp hstart
    refine ⟨fun y hy hyx => hsub y hy hyx, fun y hy hyx hyB => ?_⟩
    by_cases hc : rerunCond T p B.s
    · rw [if_pos hc] at hrun
      rw [hrun] at hy
      rcases mem_put_cases hy with hy' | hy'
      · rw [hy']
        exact hinR ((rerunCond_congr (T := T) (p := p) hkR haR).2 (hcond.2 hc))
      · exact absurd hy' hyB
    · rw [if_neg hc] at hrun
      rw [hrun] at hy
      exact absurd hy hyB
  · have hwa : T.wait = WaitAgent := hwt hrw
    have hXat := hal
    have hwait : WaitedAt x s' := by
      refine ⟨X, taskWithId_set_self F.found F.tasks F.id, F.wait, fun w hw hwx hwf => ?_⟩
      have hwB : w ∈ B.s.agentWaiters := by rw [F.waiters] at hw; exact mem_of_erase hw
      have hfB : staleWait B.s w = "" := hF w hwB (by rw [hwx, hT0]; simp [hwa])
      have hKB := keepsWait_of_fresh hfB (by rw [hwx]; exact hT0)
      have hpl : w.place = T.«at» := by
        rcases hKB.1 with ⟨-, ha⟩ | ⟨-, hw0, -, -⟩
        · exact ha.symm
        · rw [hwa] at hw0; exact absurd hw0 (by decide)
      have hKX := keepsWait_of_fresh hwf (by rw [hwx]; exact taskWithId_set_self F.found F.tasks F.id)
      rcases hKX.1 with ⟨hw0, -⟩ | ⟨-, -, hm, -⟩
      · rw [F.wait] at hw0; exact absurd hw0 (by decide)
      · exact ⟨hpl.trans hXat.1.symm, hm⟩
    have hrest := rest_waited x n i _ R hp hwait
    exact ⟨fun y hy hyx => (hrest y hyx).1 hy, fun y hy hyx _ => (hrest y hyx).2 hy⟩

/-- The starting pass of an agent-available fact, from index `i` with `n` passes left, over a queue it reaches the end
of, from a stepping none of whose held starts before `i` may start, leaves no held start that may start, or frees a
running agent the stepping held. A start frees an agent only where its task held one: a stale step's start at its own
place (S3), whose task waits for nothing. -/
theorem pass_none_ready :
    ∀ (n i : Nat) (B R : Stepping), StartPass none n i B R → B.s.agentWaiters.length ≤ i + n →
      (∀ k < i, ¬ StartReady B.s k) → PassInv B.s →
      (∀ j, ¬ StartReady R.s j) ∨ (∃ o ∈ B.s.runningAgents, o ∉ R.s.runningAgents)
  | 0, i, B, R, h, hlen, hk, _ => by
    have hR : R = B := h
    subst hR
    refine Or.inl fun j hj => ?_
    by_cases hji : j < i
    · exact hk j hji hj
    · exact absurd (ready_lt hj) (by omega)
  | n + 1, i, B, R, h, hlen, hk, hQ => by
    have hnames : Names none B.s i := fun _ p => absurd p (by simp)
    by_cases hr : StartReady B.s i
    · obtain ⟨s', effs, hs, hp⟩ := h.1 ⟨hr, hnames⟩
      obtain ⟨X, F⟩ := StartFrom.startFrame hs hr
      have hlt := ready_lt hr
      have hQ' := contract_after F hQ
      obtain ⟨hXR, hXK⟩ := rest_after_start hQ hr F hp
      by_cases hfr : ∀ o ∈ B.s.runningAgents, o ∈ s'.runningAgents
      · have ih := pass_none_ready n i { s := s', effects := effs, «at» := B.«at» } R hp
          (by
            show s'.agentWaiters.length ≤ i + n
            rw [F.waiters]
            simp only [List.length_append, List.length_take, List.length_drop]
            omega)
          (fun k hki => notReady_before rfl F hr hQ hfr hki (hk k hki)) hQ'
        rcases ih with ih | ⟨o, ho, hno⟩
        · exact Or.inl ih
        · by_cases hob : o ∈ B.s.runningAgents
          · exact Or.inr ⟨o, hob, hno⟩
          · by_cases hox : o.task = (B.s.agentWaiters.getD i default).task
            · exact absurd (hXK o ho hox hob) hno
            · exact absurd (F.agents.mem ho hox) hob
      · have hex : ∃ o ∈ B.s.runningAgents, o ∉ s'.runningAgents :=
          Classical.byContradiction fun hne =>
            hfr fun o ho => Classical.byContradiction fun hno => hne ⟨o, ho, hno⟩
        obtain ⟨o, ho, hno⟩ := hex
        have hox : o.task = (B.s.agentWaiters.getD i default).task :=
          Classical.byContradiction fun hne => hno (F.agents.keep ho hne)
        exact Or.inr ⟨o, ho, fun hm => hno (hXR o hm hox)⟩
    · refine pass_none_ready n (i + 1) B R (h.2 fun h' => hr h'.1) (by omega) ?_ hQ
      intro k hki
      by_cases hki' : k < i
      · exact hk k hki'
      · have : k = i := by omega
        subst this
        exact hr

/-- The passes of an agent-available fact (`startPasses`, LEGION's ruling of 2026-12-19 11:23:24Z), with more fuel than
held starts, leave no held start that may start: the last pass frees no agent the pass started from held, so it leaves
none that may start (`pass_none_ready`); each pass that runs again leaves fewer held starts (`pass_short`), so the fuel
is never spent. -/
theorem passes_none_ready (g : Int64) :
    ∀ (fuel : Nat) (B : Stepping), B.s.generation = g → B.s.agentWaiters.length < fuel → PassInv B.s →
      ∀ j, ¬ StartReady (startPasses g none fuel B).s j
  | 0, _, _, hlt, _ => absurd hlt (Nat.not_lt_zero _)
  | fuel + 1, B, hg, hlt, hQ => by
    have hsp := startPass_spec B g none hg
    have hres := pass_none_ready _ 0 _ _ hsp (by omega) (fun k hk => absurd hk (Nat.not_lt_zero k)) hQ
    have hQ' := pass_contract _ _ _ _ hsp hQ
    have hg' : (startPass B g none).s.generation = g := (startPass_generation _ _ _ _ hsp).trans hg
    rw [StartPasses.startPasses_succ]
    split
    · next hc =>
      simp only [Bool.and_eq_true, decide_eq_true_eq] at hc
      exact passes_none_ready g fuel _ hg' (by omega) hQ'
    · next hc =>
      simp only [Bool.and_eq_true, decide_eq_true_eq] at hc
      rcases hres with h | ⟨o, ho, hno⟩
      · exact h
      · refine absurd ⟨?_, ?_⟩ hc
        · unfold freesAgent
          exact List.any_eq_true.2 ⟨o, ho, by simpa using hno⟩
        · rcases pass_short _ _ _ _ hsp with he | hl
          · rw [he] at hno; exact absurd ho hno
          · exact hl

/-! ## The guarantee -/

/-- Technical reconciliation does not read or write any of the fields used by start readiness. -/
theorem technicalAfter_keeps_start_ready (s : State) (e : Event) (out : State × List Effect) (j : Nat) :
    StartReady (PullRequestRules.technicalAfter s e out).1 j ↔ StartReady out.1 j := by
  change StartReady (technicalReadFrame (PullRequestRules.technicalAfter s e out).1) j ↔
    StartReady (technicalReadFrame out.1) j
  rw [PullRequestRules.technicalAfter_state_frame]

/-- **An agent-available fact leaves no held start that may start.** Of the state's generation, over an issue that does
not linger and a state that keeps the loader's contracts: no held start waits for an agent that no running step
holds while no earlier held start of the generation waits for it. -/
theorem agent_available_none_ready (s : State) («at» : Core.Time) (hl : s.lingers = false) (hC : LoadContract s) :
    ∀ j, ¬ StartReady (step s (NewAgentAvailable «at» s.generation)).1 j := by
  have hp := (agent_available s (NewAgentAvailable «at» s.generation) rfl rfl).2 hl
  obtain ⟨hW, hO⟩ := hC
  rw [hp]
  simp only [technicalAfter_keeps_start_ready]
  refine passes_none_ready _ _ _ rfl (Nat.lt_succ_self _) ⟨hW, fun w hw => hO w (List.mem_filter.1 hw).1, ?_⟩
  intro w hw _
  have hk := (List.mem_filter.1 hw).2
  simp only [Bool.or_eq_true, beq_iff_eq] at hk
  exact hk.resolve_left (hO w (List.mem_filter.1 hw).1)

/-- **At a fact's close no held start is left that may start** (`ReleasesHeld`): the hand-on runs after every
hand-off of the close, over the record they leave. -/
theorem close_releases_held : ReleasesHeld closeFact := fun _ «at» _ _ hl hC =>
  agent_available_none_ready _ «at» hl hC

/-- The close starts the first held start that may start in the queue the hand-on reconciles from the record the
hand-offs leave: its `Close` `started` is among the close's effects (the first pass's, which the passes keep). -/
theorem close_starts_earliest (s : State) («at» : Core.Time) (mid : State → State) (hs : List Owe)
    (hl : (handed s «at» mid hs).1.lingers = false) (j : Nat)
    (hj : StartReady (reconciled (handed s «at» mid hs).1 «at»).s j)
    (hfirst : ∀ k < j, ¬ StartReady (reconciled (handed s «at» mid hs).1 «at»).s k) :
    startedClose (reconciled (handed s «at» mid hs).1 «at») j ∈ (closeFact s «at» mid hs).2 := by
  have hp := (agent_available (handed s «at» mid hs).1
    (NewAgentAvailable «at» (handed s «at» mid hs).1.generation) rfl rfl).2 hl
  refine List.mem_append_right _ ?_
  rw [hp]
  have hc := startPass_starts_first (reconciled (handed s «at» mid hs).1 «at»)
    (NewAgentAvailable «at» (handed s «at» mid hs).1.generation).agentGeneration rfl j (ready_lt hj)
    (fun k hk => hfirst k hk) hj
  let state := (handed s «at» mid hs).1
  let event := NewAgentAvailable «at» state.generation
  let before := reconciled state «at»
  let ordinary := startPasses event.agentGeneration none (before.s.agentWaiters.length + 1) before
  obtain ⟨suffix, hfx⟩ :=
    PullRequestRules.technicalAfter_effects_prefix state event (ordinary.s, ordinary.effects)
  rw [hfx]
  exact List.mem_append_left suffix (startPasses_first _ _ rfl hc)

/-! ## G1On10082's case, closed in this order -/

namespace Witness

/-- One implementer step, of logical agent `x`, under `claim`. -/
def xLine (claim : String) : List LineStep :=
  [{ (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true, agent := "x" }]

def xTask (id claim : String) (state : TaskState) («at» : Int64) : Task :=
  { (default : Task) with id, line := xLine claim, «at», state }

/-- The start of task `task`'s implementer step at place 1, under `claim`. -/
def startOf (task claim : String) : Owe :=
  { (default : Owe) with claim, role := Implementer, task, place := 1, phase := Implementing }

/-- `a` and `h` at their steps, `h`'s holding `x` in the loader's snapshot; `u` waits, not started. -/
def hHolds : State :=
  { (default : State) with
    issue := "L-208", tree := "L-208", generation := 3, owner := "L-208/architect", runningAgentsKnown := true,
    tasks := [xTask "a" "ia" TaskRunning 1, xTask "h" "ih" TaskRunning 1, xTask "u" "iu" "waiting" 0],
    runningAgents := [{ task := "h", place := 1, agent := "x", claimAgent := "ih", childrenHeld := false }] }

/-- `a`'s start, found busy at 100 while `h`'s step holds `x`: the core holds it (episode 1). -/
def heldA : State := (step hHolds (NewAwaitAgent 100 (startOf "a" "ia"))).1

/-- `h`'s step has left `x` with no fact of the issue: `h` done, and the snapshot holds no running step. -/
def before : State :=
  { heldA with
    tasks := heldA.tasks.map fun t => if t.id == "h" then { t with state := TaskDone } else t,
    runningAgents := [] }

/-- The start the settle makes of `u` (`runReady` → `StartReady`): `u` at its step, running, waiting for nothing, which
the next load reads among the running steps (`pods.go:390`). Its start is handed to the core (`uStart`). -/
def startU (s : State) : State :=
  { s with
    tasks := s.tasks.map fun t => if t.id == "u" then { t with state := TaskRunning, «at» := 1, wait := "" } else t,
    runningAgents := put s.runningAgents
      { task := "u", place := 1, agent := "x", claimAgent := "iu", childrenHeld := false } byTask }

/-- `u`'s start, as the settle hands it to the core. -/
def uStart : Owe := startOf "u" "iu"

/-- The control's write: `u` at its step waiting for the join of its needs, which the next load reads as no running
step, and which hands no start (`effects_starts.go:137-138`: a step that waits for its join waits before its
hand-off). -/
def joinU (s : State) : State :=
  { s with tasks := s.tasks.map fun t => if t.id == "u" then { t with state := TaskRunning, «at» := 1, wait := WaitJoin } else t }

/-- Whether `effs` close the held start of episode `episode` `started`. -/
def startsEpisode (effs : List Effect) (episode : Int64) : Bool :=
  effs.any fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.episode == episode &&
    f.close.outcome == Core.Started

end Witness

open Witness

/-- The case: `a` holds its start for `x` (episode 1) before the fact; the record the close's hand-off leaves holds
`a`'s and `u`'s held starts, `a` first, no running step, and keeps the loader's contracts. Closed in this order, the
close starts `a` (its `Close` `started`, its owe), and `u` waits behind it. -/
theorem fixed_starts_a :
    before.agentWaiters.map (fun w => (w.task, w.episode)) = [("a", 1)] ∧
    (handed before 300 startU [uStart]).1.agentWaiters.map (·.task) = ["a", "u"] ∧
    (handed before 300 startU [uStart]).1.runningAgents = [] ∧
    (handed before 300 startU [uStart]).1.lingers = false ∧ LoadContract (handed before 300 startU [uStart]).1 ∧
    startsEpisode (closeFact before 300 startU [uStart]).2 1 = true ∧
    ((closeFact before 300 startU [uStart]).2.filter (·.kind == EffectOweTask)).map (·.owe.task) = ["a"] ∧
    (closeFact before 300 startU [uStart]).1.agentWaiters.map (·.task) = ["u"] := by
  decide +kernel

/-- The same case by the theorem: no held start is left that may start. -/
theorem fixed_releases : ∀ j, ¬ StartReady (closeFact before 300 startU [uStart]).1 j :=
  close_releases_held before 300 startU [uStart] (by decide +kernel) (by decide +kernel)

/-! ## The axioms check -/

/-- info: 'Workflow.HeldRelease.agent_available_none_ready' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agent_available_none_ready
/-- info: 'Workflow.HeldRelease.close_releases_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_releases_held
/-- info: 'Workflow.HeldRelease.close_starts_earliest' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_starts_earliest
/-- info: 'Workflow.HeldRelease.fixed_starts_a' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fixed_starts_a
/-- info: 'Workflow.HeldRelease.fixed_releases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fixed_releases
/-- info: 'Workflow.HeldRelease.waitAgentOf_twin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitAgentOf_twin
/-- info: 'Workflow.HeldRelease.not_ready_of_twin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_ready_of_twin
/-- info: 'Workflow.HeldRelease.notReady_before' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms notReady_before
/-- info: 'Workflow.HeldRelease.contract_after' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms contract_after
/-- info: 'Workflow.HeldRelease.pass_none_ready' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_none_ready
/-- info: 'Workflow.HeldRelease.passes_none_ready' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passes_none_ready
/-- info: 'Workflow.HeldRelease.ready_of_twin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ready_of_twin
/-- info: 'Workflow.HeldRelease.find_put_twin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms find_put_twin
/-- info: 'Workflow.HeldRelease.rest_rerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rest_rerun
/-- info: 'Workflow.HeldRelease.rest_waited' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rest_waited

end Workflow.HeldRelease
