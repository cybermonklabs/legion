import Cores.Workflow.C5Answers
import Cores.Workflow.StartAgentExclusive
import Cores.Workflow.StartOneDecider

/-!
# A free hand-off ends its task's wait (LEGION 2026-12-18 08:34Z, #10082)

LEGION's rule for the progress proof's exclusion `HandOffNotStale` (ProgressProof's sheet `progress-open-exclusions`,
Part 2 §1): the free branch of `awaitAgent` (`Step.lean`) ends the task's wait, as the release of its held start does
(`agentAvailable`). The coordinator widened it the same morning to the whole branch: where the core owes the start
already, the hand-off also ends the wait, and changes nothing else.

Before the rule, a hand-off of a task that waits for its agent on no held start of the generation (a carried wait
whose generation a re-admission ended, or a legacy wait the release before #10082 wrote) left the task waiting for its
agent with its start owed; the close withdrew the old held start, and the task had no next move (`Faults/
HandOffKeepsWait.lean` plants it, with the sheet's trace and the owed trace).

- `HandOffEndsWait`: over every state of distinct task ids and every hand-off whose guard passes, no valid held start of
  the generation stands and the agent is free, the task waits for nothing after it, and its start is owed (owed now,
  or the owe that stood). `handOff_ends_wait`: the copy meets it.
- `HandOffBacked`: what the progress proof reads of a hand-off. After a hand-off whose task runs at the start's place on
  the start's step (`StartMatches`), from a state of the loader's contract (distinct ids, the running steps known, the
  id allocator's bound), that task waits for its agent only on a held start of the generation: the core's own (an
  episode above 0), at its place, and not stale. `handOff_backed`: the copy meets it, for every such hand-off, with no
  exclusion.
- The sheet's trace (`stale0`, the re-admission into generation 3, the hand-off of `a`'s test start, the close) now
  ends with `a` running, waiting for nothing, its start owed: M1 (`stale_moves`). So does the same trace with the start
  owed before the hand-off (`owedStale0`, `owed_moves`), which the decided placement alone (the wait ended just before
  `enterReady`) left stalled.
-/

namespace Workflow

namespace HandOffEndsWait

open AwaitAgentRepeat StartAgent

/-- The rule (LEGION 2026-12-18 08:34Z, the whole free branch): a hand-off whose guard passes, where no valid held start
of the task's place and generation stands and no claim or earlier waiter holds the agent, leaves the task waiting for
nothing (the tasks are the input's, but that the task's wait is ended) and its start owed at its place, role and claim:
owed now, or the owe that stood. -/
def HandOffEndsWait (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent → C5Frames.DistinctTasks s →
    ∀ t ∈ s.tasks, t.id = e.agentStart.task → t.«at» = e.agentStart.place → t.state = TaskRunning →
      (stepAt t t.«at»).2 = true → (stepAt t t.«at»).1.role = e.agentStart.role →
      (stepAt t t.«at»).1.phase = e.agentStart.phase → claimOf s t t.«at» = e.agentStart.claim →
      (stepAt t t.«at»).1.phase ≠ Merging →
      (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = t.id → w.place = t.«at» →
        w.episode = 0 ∨ staleWait s w ≠ "") →
      startBusy s t (stepAt t t.«at»).1 e.agentStart.claim = false →
      (stepFn s e).1.tasks = s.tasks.set (taskIndex s.tasks t.id).1 { t with wait := "" } ∧
      ∃ o ∈ (stepFn s e).1.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = e.agentStart.role ∧
        o.claim = e.agentStart.claim

/-- What the progress proof reads of a hand-off: after a hand-off whose task runs at the start's place on the start's
step, no merge (the engine hands no merge's start: `Progress.StartMatches`), from a state of distinct ids whose running
steps are known and whose id allocator does not wrap, the task waits for its agent only on a held start of the
generation: the core's own (an episode above 0), at its place, not stale. -/
def HandOffBacked (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent → C5Frames.DistinctTasks s → s.runningAgentsKnown = true →
    0 ≤ s.lastEffect.toInt ∧ s.lastEffect.toInt + s.owed.length + s.agentWaiters.length < 2 ^ 63 - 1 →
    ∀ t ∈ s.tasks, t.id = e.agentStart.task → t.«at» = e.agentStart.place → t.state = TaskRunning →
      (stepAt t t.«at»).2 = true → (stepAt t t.«at»).1.role = e.agentStart.role →
      (stepAt t t.«at»).1.phase = e.agentStart.phase → claimOf s t t.«at» = e.agentStart.claim →
      (stepAt t t.«at»).1.phase ≠ Merging →
      ∀ u ∈ (stepFn s e).1.tasks, u.id = t.id → u.wait = WaitAgent →
        ∃ w ∈ (stepFn s e).1.agentWaiters, w.task = u.id ∧ w.place = u.«at» ∧ w.episode ≠ 0 ∧
          w.generation = (stepFn s e).1.generation ∧ staleWait (stepFn s e).1 w = ""

/-- In a list of distinct ids, a task of the list with the task at `n` set to `T`, of the id of the task that stood
at `n`, is `T`. -/
theorem mem_set_id {l : List Task} (hd : (l.map (·.id)).Nodup) {n : Nat} (hn : n < l.length) {T u : Task}
    (hu : u ∈ l.set n T) (hid : u.id = (l.getD n default).id) : u = T := by
  obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 hu
  rw [List.length_set] at hj
  by_cases hjn : n = j
  · subst hjn
    simp
  · exfalso
    rw [List.getElem_set_ne hjn] at hid
    have h1 := C5Frames.taskIndex_nodup hd hj
    have h2 := C5Frames.taskIndex_nodup hd hn
    have hgj : l.getD j default = l[j] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
    rw [hgj, hid, h2] at h1
    exact hjn (Prod.mk.inj h1).1

/-- The guard of a hand-off whose task, the one of its id, runs at the start's place on the start's step. -/
theorem takes_of {s : State} {e : Event} (hd : C5Frames.DistinctTasks s) {t : Task} {n : Nat} (hn : n < s.tasks.length)
    (hgetD : s.tasks.getD n default = t) (hid : t.id = e.agentStart.task) (hat : t.«at» = e.agentStart.place)
    (hrun : t.state = TaskRunning) (hok : (stepAt t t.«at»).2 = true) (hrole : (stepAt t t.«at»).1.role = e.agentStart.role)
    (hphase : (stepAt t t.«at»).1.phase = e.agentStart.phase) (hclaim : claimOf s t t.«at» = e.agentStart.claim) :
    taskIndex s.tasks e.agentStart.task = (n, true) ∧ AwaitAgentRepeat.Takes s e.agentStart n (stepAt t t.«at»).1 := by
  have hti : taskIndex s.tasks e.agentStart.task = (n, true) := by
    have hx := C5Frames.taskIndex_nodup hd hn
    rw [hgetD, hid] at hx
    exact hx
  refine ⟨hti, hti, ?_, ?_, ?_, hrole, hphase, ?_⟩
  · rw [hgetD, ← hat, ← hok]
  · rw [hgetD]; exact hat
  · rw [hgetD]; exact hrun
  · rw [hgetD, ← hat]; exact hclaim

theorem handOff_ends_wait : HandOffEndsWait step := by
  intro s e he hd t ht hid hat hrun hok hrole hphase hclaim hmerge hfree hbusy
  obtain ⟨n, hn, htn⟩ := List.getElem_of_mem ht
  have hgetD : s.tasks.getD n default = t := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, htn]
    rfl
  obtain ⟨hti, hT⟩ := takes_of hd hn hgetD hid hat hrun hok hrole hphase hclaim
  by_cases hO : AwaitAgentRepeat.Owing s e.agentStart n (stepAt t t.«at»).1
  · -- The core owes the start already: the hand-off only ends the task's wait.
    have hF : AwaitAgentRepeat.Free s e.agentStart n (stepAt t t.«at»).1 := by
      unfold AwaitAgentRepeat.Free
      rw [hgetD]
      exact hbusy
    have hwaits : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = e.agentStart.task →
        w.place = e.agentStart.place → w.episode ≠ 0 → invalidAgentWait s w ≠ "" := by
      intro w hw hg htask hplace hep
      rcases hfree w hw hg (htask.trans hid.symm) (hplace.trans hat.symm) with h0 | hs
      · exact absurd h0 hep
      · rw [staleWait_eq] at hs
        exact hs
    rw [step_awaitAgent_eq he, awaitAgent_owing s e.«at» e.agentStart n _ hT hF hO hwaits]
    refine ⟨?_, ?_⟩
    · have hti' : taskIndex s.tasks t.id = (n, true) := by rw [hid]; exact hti
      show putTask s.tasks n { s.tasks.getD n default with wait := "" } = _
      rw [hgetD, hti']
      rfl
    · obtain ⟨o, ho, hp⟩ := List.any_eq_true.1 hO
      simp only [Bool.and_eq_true, beq_iff_eq] at hp
      rw [hgetD] at hp
      exact ⟨o, ho, hp.1.1.1, hp.1.1.2, hp.1.2.trans hrole, hp.2⟩
  · -- The core owes no start there: the hand-off ends the wait and owes the start (`await_agent_owes_free_start`).
    have hno : ∀ o ∈ s.owed, ¬ (o.task = t.id ∧ o.place = t.«at» ∧ o.role = e.agentStart.role ∧
        o.claim = e.agentStart.claim) := by
      rintro o ho ⟨h1, h2, h3, h4⟩
      apply hO
      unfold Owing
      rw [hgetD]
      exact List.any_eq_true.2 ⟨o, ho, by simp [h1, h2, h3, hrole, h4]⟩
    obtain ⟨-, -, htasks, -, -, -, -, o, ho, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hot, hop, hor, hoc⟩ :=
      await_agent_owes_free_start s e he hd t ht hid hat hrun hok hrole hphase hclaim hmerge hfree hbusy hno
    exact ⟨htasks, o, ho, hot, hop, hor, hoc⟩

theorem handOff_backed : HandOffBacked step := by
  intro s e he hd hk hId t ht hid hat hrun hok hrole hphase hclaim hm u hu hut hwu
  obtain ⟨n, hn, htn⟩ := List.getElem_of_mem ht
  have hgetD : s.tasks.getD n default = t := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, htn]
    rfl
  obtain ⟨hti, hT⟩ := takes_of hd hn hgetD hid hat hrun hok hrole hphase hclaim
  by_cases hv : ∃ w ∈ s.agentWaiters, w.episode ≠ 0 ∧ w.generation = s.generation ∧ w.task = e.agentStart.task ∧
      w.place = e.agentStart.place ∧ staleWait s w = ""
  · -- A valid held start stands: the hand-off changes nothing, and that held start backs the wait.
    have h0 := await_agent_held_changes_nothing s e he hv
    rw [h0] at hu ⊢
    obtain ⟨w, hw, hep, hg, htask, hplace, hst⟩ := hv
    have hu' : u = t := by
      have := same_task hd hn hu (by rw [hgetD]; exact hut)
      rw [this, hgetD]
    subst hu'
    exact ⟨w, hw, htask.trans hid.symm, hplace.trans hat.symm, hep, hg, hst⟩
  have hwaits : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = e.agentStart.task →
      w.place = e.agentStart.place → w.episode ≠ 0 → invalidAgentWait s w ≠ "" := by
    intro w hw hg htask hplace hep hinv
    exact hv ⟨w, hw, hep, hg, htask, hplace, by rw [staleWait_eq]; exact hinv⟩
  have hid' : u.id = (s.tasks.getD n default).id := by rw [hgetD]; exact hut
  rw [step_awaitAgent_eq he] at hu ⊢
  by_cases hF : AwaitAgentRepeat.Free s e.agentStart n (stepAt t t.«at»).1
  · -- The agent is free: the task's wait is ended, owed or not, so it waits for no agent.
    exfalso
    have hset : u ∈ s.tasks.set n { s.tasks.getD n default with wait := "" } → False := fun h => by
      rw [mem_set_id hd hn h hid'] at hwu
      exact absurd hwu (by dsimp only; decide)
    by_cases hO : AwaitAgentRepeat.Owing s e.agentStart n (stepAt t t.«at»).1
    · rw [awaitAgent_owing s e.«at» e.agentStart n _ hT hF hO hwaits] at hu
      exact hset hu
    · rw [awaitAgent_owes s e.«at» e.agentStart n _ hT hF hO hwaits] at hu
      rw [(owes_fields s e.«at» e.agentStart n _ hm).1] at hu
      exact hset hu
  · -- The agent is busy: the hand-off holds the start in a held start of the generation, at the task's place.
    obtain ⟨since, h2⟩ := awaitAgent_takes s e.«at» e.agentStart n _ hT hF hwaits
    rw [h2] at hu ⊢
    dsimp only at hu ⊢
    obtain ⟨w, hw, hg, htask, hplace, hst, -, -, -, ⟨k, hkn, hep⟩, -⟩ := held_holds s e.«at» e.agentStart n _ since hT
    rw [(held_fields s e.«at» e.agentStart n _ since hT hk).1] at hu
    have hu' := mem_set_id hd hn hu hid'
    subst hu'
    refine ⟨w, hw, ?_, ?_, ?_, hg, hst⟩
    · show w.task = (s.tasks.getD n default).id
      rw [hgetD, htask, hid]
    · show w.place = (s.tasks.getD n default).«at»
      rw [hgetD, hplace, hat]
    · rw [hep]
      exact id_ne_zero _ _ hId.1 (by omega)

/-! ## The sheet's trace, and the same trace with the start owed before the hand-off

The states are ProgressProof's (`ProgressEventsFindings.lean` on `infra-6532/progress` 248b4b43, `implStep` to
`stale1`), ported word for word. The close is `Fact.lean`'s `closeFact` with no act of the engine inside it: the core's
`Settle`, then `AgentAvailable` at the generation the settle leaves. M1 reads `Fact.lean`'s `Idle` and `StartOwed`,
ported word for word. -/

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", type := TypeTesting }

def base : State :=
  { (default : State) with
    issue := "L-7", generation := 2, owner := "L-1/architect", runningAgentsKnown := true, lastEffect := 10 }

/-- The start of task `a`'s test step, as the engine hands it. -/
def startA : Owe := { (default : Owe) with claim := "t", role := Tester, task := "a", place := 2, phase := Testing }

def hand : Event := NewAwaitAgent 100 startA

def staleTask : Task :=
  { (default : Task) with id := "a", line := [implStep, testStep], «at» := 2, state := TaskRunning, wait := WaitAgent }

/-- The core's wait for `a`'s agent, of generation 2. -/
def staleWaiter : AgentWaiter :=
  { generation := 2, task := "a", place := 2, role := Tester, claim := "t", agent := "", claimAgent := "t",
    since := 50, episode := 7, childrenHeld := false, start := startA }

def stale0 : State := { base with tasks := [staleTask], agentWaiters := [staleWaiter] }

/-- The re-admission into generation 3. -/
def stale1 : State := { stale0 with generation := 3 }

/-- `stale0` with `a`'s test start owed (effect 5, entry 1, the tester's highest entry). -/
def owedStale0 : State :=
  { stale0 with
    owed := [{ effect := 5, claim := "t", task := "a", place := 2, role := Tester, entry := 1 }],
    entries := [{ role := Tester, entry := 1 }] }

/-- The re-admission into generation 3, which keeps the owe (`Fact.lean`'s `Readmitted`). -/
def owedStale1 : State := { owedStale0 with generation := 3 }

/-- `Fact.lean`'s `closeFact` with no act inside it: the core's `Settle`, then `AgentAvailable` at the generation the
settle leaves. -/
def closeOf (s : State) («at» : Core.Time) : State :=
  let s1 := (step s (NewSettle «at»)).1
  (step s1 (NewAgentAvailable «at» s1.generation)).1

/-- `Fact.lean:40`: the task runs and waits for nothing. -/
def Idle (t : Task) : Prop := t.state = TaskRunning ∧ t.wait = ""

instance (t : Task) : Decidable (Idle t) := by unfold Idle; infer_instance

/-- `Fact.lean:49`: the core owes the start of the task's step at its place. -/
def StartOwed (s : State) (t : Task) : Prop := ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at»

instance (s : State) (t : Task) : Decidable (StartOwed s t) := by unfold StartOwed; infer_instance

/-- The sheet's fact now: the hand-off ends `a`'s wait and owes its start, and after the close `a` runs, waits for
nothing, and its start is owed: M1 (`Progress.NextMove.owed`). No held start is left. -/
theorem stale_moves :
    (closeOf (step stale1 hand).1 101).tasks = [{ staleTask with wait := "" }] ∧
      (closeOf (step stale1 hand).1 101).agentWaiters = [] ∧
      Idle ({ staleTask with wait := "" }) ∧ StartOwed (closeOf (step stale1 hand).1 101) { staleTask with wait := "" } := by
  decide +kernel

/-- The same fact with the start owed before the hand-off: the hand-off changes nothing but `a`'s wait, which it ends,
and after the close `a` runs, waits for nothing, and its start is owed: M1. -/
theorem owed_moves :
    step owedStale1 hand = ({ owedStale1 with tasks := [{ staleTask with wait := "" }] }, []) ∧
      (closeOf (step owedStale1 hand).1 101).tasks = [{ staleTask with wait := "" }] ∧
      (closeOf (step owedStale1 hand).1 101).agentWaiters = [] ∧
      StartOwed (closeOf (step owedStale1 hand).1 101) { staleTask with wait := "" } := by
  decide +kernel

/-- info: 'Workflow.HandOffEndsWait.mem_set_id' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mem_set_id
/-- info: 'Workflow.HandOffEndsWait.handOff_ends_wait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handOff_ends_wait
/-- info: 'Workflow.HandOffEndsWait.handOff_backed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handOff_backed
/-- info: 'Workflow.HandOffEndsWait.stale_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_moves
/-- info: 'Workflow.HandOffEndsWait.owed_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_moves

end HandOffEndsWait

end Workflow
