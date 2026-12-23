import Engine.NativeWorker

namespace Engine.V7.WorkerDueSource

open Engine.V6

abbrev Episode := SessionId × Nat

structure State where
  sources : Table Nat (Episode × EscalationKey) := fun _ => none

def State.sourceFor (s : State) (owed : Nat) : Option Episode :=
  (s.sources owed).map Prod.fst

abbrev world (f : TimedFleet.State) : World := f.fleet.engine.world

def State.record (s : State) (episode : Episode) (key : EscalationKey) (owed : Nat) : State :=
  { s with sources := put s.sources owed (some (episode, key)) }

def openOwed (f : TimedFleet.State) (key : EscalationKey) (owed : Nat) : TimedFleet.State :=
  let w := world f
  let d := w.dispatch
  { f with fleet := { f.fleet with engine := { f.fleet.engine with world := { w with dispatch := {
    d with obligations := put d.obligations owed (some ⟨key, f.now, f.now + f.startLimit⟩) } } } } }

inductive Event where
  | commit (attempt : SessionId) (since owed : Nat)
  deriving DecidableEq, Repr

/-- The daemon emits `.due` at the progress limit. Dispatch accepts that exact
    notice once and records provenance and the obligation in the same edge. -/
inductive Step (worker : NativeWorker.State) :
    State → TimedFleet.State → Part → Event → State → TimedFleet.State → Prop where
  | commit (s : State) (f : TimedFleet.State) (attempt : SessionId) (since owed : Nat)
      (key : EscalationKey) (emitted : worker.due (attempt, since) = some key)
      (running : (world f).daemon.attempts attempt = some ⟨key, .worker, .running⟩)
      (current : f.current key)
      (unconsumed : ∀ prior, s.sourceFor prior ≠ some (attempt, since))
      (freshSource : s.sources owed = none)
      (freshOwed : (world f).dispatch.obligations owed = none)
      (undecided : (world f).dispatch.decided owed = none) :
      Step worker s f .dispatch (.commit attempt since owed)
        (s.record (attempt, since) key owed) (openOwed f key owed)

def sourceCommit (e : Event) (t : State) : Option (Episode × EscalationKey × Nat) :=
  match e with
  | .commit attempt since owed =>
    match t.sources owed with
    | some (episode, key) => if episode = (attempt, since) then some (episode, key, owed) else none
    | none => none

theorem Step.commitExactly {worker s f p attempt since owed next t}
    (step : Step worker s f p (.commit attempt since owed) next t) :
    p = .dispatch ∧ ∃ key,
      worker.due (attempt, since) = some key ∧
      (world f).daemon.attempts attempt = some ⟨key, .worker, .running⟩ ∧ f.current key ∧
      (∀ prior, s.sourceFor prior ≠ some (attempt, since)) ∧ s.sources owed = none ∧
      (world f).dispatch.obligations owed = none ∧ (world f).dispatch.decided owed = none ∧
      next = s.record (attempt, since) key owed ∧ t = openOwed f key owed := by
  cases step
  exact ⟨rfl, _, by assumption, by assumption, by assumption, by assumption, by assumption,
    by assumption, by assumption, rfl, rfl⟩

theorem Step.committed {worker s f p attempt since owed next t}
    (step : Step worker s f p (.commit attempt since owed) next t) :
    ∃ key, worker.due (attempt, since) = some key ∧
      sourceCommit (.commit attempt since owed) next = some ((attempt, since), key, owed) ∧
      next.sourceFor owed = some (attempt, since) ∧
      (world t).dispatch.obligations owed = some ⟨key, f.now, f.now + f.startLimit⟩ ∧
      (world t).dispatch.decided owed = none := by
  obtain ⟨_, key, emitted, _, _, _, _, _, undecided, rfl, rfl⟩ := step.commitExactly
  exact ⟨key, emitted, by simp [sourceCommit, State.record, put],
    by simp [State.sourceFor, State.record, put], by simp [openOwed, put], undecided⟩

theorem Step.sourceAtomic {worker s f p e next t episode key owed}
    (step : Step worker s f p e next t)
    (source : sourceCommit e next = some (episode, key, owed)) :
    ∃ d, (world t).dispatch.obligations owed = some d ∧ d.key = key := by
  cases e with
  | commit attempt since id =>
    obtain ⟨actual, _, committed, _, obligation, _⟩ := step.committed
    rw [committed] at source
    have same := Option.some.inj source
    simp only [Prod.mk.injEq] at same
    obtain ⟨_, rfl, rfl⟩ := same
    exact ⟨_, obligation, rfl⟩

theorem Step.frame {worker s f p attempt since owed next t}
    (step : Step worker s f p (.commit attempt since owed) next t) :
    (world t).daemon = (world f).daemon ∧ (world t).agents = (world f).agents ∧
    (world t).dispatch.decided = (world f).dispatch.decided ∧ t.now = f.now ∧
    ∀ other, other ≠ owed → next.sources other = s.sources other ∧
      (world t).dispatch.obligations other = (world f).dispatch.obligations other := by
  obtain ⟨_, _, _, _, _, _, _, _, _, rfl, rfl⟩ := step.commitExactly
  refine ⟨rfl, rfl, rfl, rfl, ?_⟩
  intro other ne
  simp [State.record, openOwed, put, ne]

theorem Step.sourceUnique {worker s f p attempt since owed next t}
    (step : Step worker s f p (.commit attempt since owed) next t) {other : Nat}
    (source : next.sourceFor other = some (attempt, since)) : other = owed := by
  by_cases same : other = owed
  · exact same
  · have unchanged := (step.frame.2.2.2.2 other same).1
    have previous : s.sourceFor other = some (attempt, since) := by
      simpa only [State.sourceFor, unchanged] using source
    obtain ⟨_, _, _, _, _, unconsumed, _, _, _, _, _⟩ := step.commitExactly
    exact (unconsumed other previous).elim

theorem Step.noReplay {worker s f p attempt since owed next t}
    (step : Step worker s f p (.commit attempt since owed) next t)
    {worker' p' other last u} :
    ¬ Step worker' next t p' (.commit attempt since other) last u := by
  intro replay
  obtain ⟨_, _, _, stored, _, _⟩ := step.committed
  obtain ⟨_, _, _, _, _, unconsumed, _, _, _, _, _⟩ := replay.commitExactly
  exact unconsumed owed stored

private def exampleKey : EscalationKey := ⟨0, 0⟩
private def exampleIssue : Issue := { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }
private def exampleFleet : TimedFleet.State := {
  now := 7
  startLimit := 2
  fleet := { engine := { world := {
    dispatch := { issues := put (fun _ => none) 0 (some exampleIssue) }
    daemon := {
      attempts := put (fun _ => none) 5 (some ⟨exampleKey, .worker, .running⟩)
      clocks := put (fun _ => none) 5 (some 4) } } } } }

private def exampleLimits : NativeTiming.Limits := { worker := fun _ => 3 }

/-- Worker 5 last made progress at time 4. The daemon emits at time 7 under
    the worker limit of 3. Dispatch then opens obligation 9, due at time 9;
    that separate deadline neither restarts the worker clock nor relabels
    the worker's source as a start failure. -/
theorem runningDueWitness :
    ∃ emitted next t,
      NativeWorker.Step exampleLimits (fun _ => 0) (fun _ => none)
        {} exampleFleet .daemon (.due 5 4) emitted exampleFleet ∧
      Step emitted {} exampleFleet .dispatch (.commit 5 4 9) next t ∧
      sourceCommit (.commit 5 4 9) next = some ((5, 4), exampleKey, 9) ∧
      next.sourceFor 9 = some (5, 4) ∧
      (world t).dispatch.obligations 9 = some ⟨exampleKey, 7, 9⟩ ∧
      (world t).dispatch.decided 9 = none ∧ (world t).daemon.clocks 5 = some 4 := by
  refine ⟨{ due := put (fun _ => none) (5, 4) (some exampleKey) },
    ({} : State).record (5, 4) exampleKey 9, openOwed exampleFleet exampleKey 9, ?_, ?_,
    by simp [sourceCommit, State.record, put], by simp [State.sourceFor, State.record, put],
    by simp [openOwed, exampleFleet, put], rfl, rfl⟩
  · exact .due _ _ _ _ _ rfl rfl (by decide) rfl
  · refine .commit _ _ _ _ _ exampleKey rfl rfl ?_ ?_ rfl rfl rfl
    · exact ⟨exampleIssue, rfl, rfl, Or.inl rfl⟩
    · intro prior
      simp [State.sourceFor]

/-- A running worker and elapsed clock alone cannot create the Dispatch row. -/
theorem runningDueNeedsEmission {next t} :
    ¬ Step {} {} exampleFleet .dispatch (.commit 5 4 9) next t := by
  intro step
  obtain ⟨_, _, emitted, _, _, _, _, _, _, _, _⟩ := step.commitExactly
  cases emitted

end Engine.V7.WorkerDueSource
