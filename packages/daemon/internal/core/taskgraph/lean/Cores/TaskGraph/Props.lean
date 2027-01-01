import Cores.TaskGraph.Decide

/-!
# `TaskGraph.Props`: what `Decide` promises

Each property takes the function it holds of, so a planted fault (`Faults/`) can state that its
faulted function breaks it, and `Proofs` that the copy holds it.
-/

namespace TaskGraph

def launch (s : Slot) : Action := ⟨.launch, s.key, s.attempt⟩
def release (s : Slot) : Action := ⟨.release, s.key, s.attempt⟩
def selectDefault : Action := { kind := .selectDefault }
def requestClose : Action := { kind := .requestClose }

/-- No two slots share a key. The daemon finds an action's slot by its key alone. -/
abbrev Distinct (i : Issue) : Prop := (i.slots.map (·.key)).Nodup

/-- The issue's own team run holds the slot. -/
abbrev Holds (i : Issue) (s : Slot) : Prop := s.teamRun ≠ "" ∧ s.teamRun = i.teamRun

/-- The slot's work goes on after its issue closed. -/
abbrev GoesOn (i : Issue) (s : Slot) : Prop :=
  i.closed = true ∧ (s.role = "retro" ∨ s.continueAfterClose = true)

/-- The slot's work is over, so a team that holds it gives it back. A closed issue keeps the slot of
work that goes on, and the slot whose agent works an open retro. -/
abbrev Ended (i : Issue) (s : Slot) : Prop :=
  s.cancelled = true ∨ s.releasing = true ∨ i.stopped = true ∨
    i.closed = true ∧ ¬ GoesOn i s ∧ s.retroWorker = false

/-- The issue selects its default plan, and does nothing else before it has one. -/
abbrev SelectsDefault (i : Issue) : Prop :=
  i.runnable = true ∧ i.admitted = true ∧ i.selected = false ∧ i.defaultBlocked = false

/-- Each action is a default selection, a close request, or the launch or release of one of the
issue's slots with that slot's attempt. -/
def ActionsNameSlots (dec : Issue → List Action) : Prop :=
  ∀ i, ∀ a ∈ dec i, a = selectDefault ∨ a = requestClose ∨ ∃ s ∈ i.slots, a = launch s ∨ a = release s

/-- No launch of a slot whose work is over or that is not ready. A slot is ready to take, or ready to
launch for the team that holds it. -/
def LaunchOnlyWhenDue (dec : Issue → List Action) : Prop :=
  ∀ i, Distinct i → ∀ s ∈ i.slots, launch s ∈ dec i →
    ¬ Ended i s ∧ (s.ready = true ∨ Holds i s ∧ s.launchReady = true)

/-- No launch of a slot that another team run holds, and no release of one the issue's own team run
does not hold. -/
def NeverAnotherTeams (dec : Issue → List Action) : Prop :=
  ∀ i, Distinct i → ∀ s ∈ i.slots,
    (launch s ∈ dec i → s.teamRun = "" ∨ Holds i s) ∧ (release s ∈ dec i → Holds i s)

/-- Nothing launches on a stopped issue. A launch needs the issue runnable and admitted, or closed with
work that goes on and that the issue's own team run holds. The daemon calls no closed issue
runnable, so a closed one starts nothing on a slot that it keeps only for a retro's agent. A
default selection needs a runnable and admitted issue. -/
def LaunchNeedsTheIssue (dec : Issue → List Action) : Prop :=
  ∀ i, (selectDefault ∈ dec i → SelectsDefault i) ∧
    (Distinct i → ∀ s ∈ i.slots, launch s ∈ dec i →
      i.stopped = false ∧
      (i.runnable = true ∧ i.admitted = true ∨ GoesOn i s ∧ Holds i s))

/-- A release only of a slot whose work is over, so no running work is taken from its agent. -/
def ReleaseOnlyWhenEnded (dec : Issue → List Action) : Prop :=
  ∀ i, Distinct i → ∀ s ∈ i.slots, release s ∈ dec i → Ended i s

/-- A close request only for a runnable issue with a selected plan, and only when a selected task
finished and none is unfinished, or when the caller says that the plan cancelled every task. -/
def CloseOnlyWhenSettled (dec : Issue → List Action) : Prop :=
  ∀ i, requestClose ∈ dec i →
    i.runnable = true ∧ i.selected = true ∧
      (i.allTasksCancelled = true ∨
        (∀ t ∈ i.selectedWork, t.cancelled = true ∨ t.finished = true) ∧
          ∃ t ∈ i.selectedWork, t.cancelled = false ∧ t.finished = true)

/-- At most one action for each slot, and at most one default selection or close request. -/
def OneActionEach (dec : Issue → List Action) : Prop :=
  ∀ i, Distinct i → ((dec i).map (·.task)).Nodup

/-- Why a slot gets no action. Each constructor names the fields that hold it. -/
inductive SlotWaits (i : Issue) (s : Slot) : Prop where
  | noKey : s.key = "" → SlotWaits i s
  | anotherTeams : s.teamRun ≠ "" → s.teamRun ≠ i.teamRun → SlotWaits i s
  | endedAndUnheld : Ended i s → s.teamRun = "" → SlotWaits i s
  | issueNotRunnable : ¬ Ended i s → ¬ (GoesOn i s ∧ Holds i s) → i.runnable = false → SlotWaits i s
  | issueNotAdmitted : ¬ Ended i s → ¬ (GoesOn i s ∧ Holds i s) → i.admitted = false → SlotWaits i s
  | notReady : ¬ Ended i s → s.ready = false → ¬ (Holds i s ∧ s.launchReady = true) → SlotWaits i s

/-- Why an issue asks for no close. -/
inductive CloseWaits (i : Issue) : Prop where
  | notRunnable : i.runnable = false → CloseWaits i
  | notSelected : i.selected = false → CloseWaits i
  | taskUnfinished : i.allTasksCancelled = false →
      (∃ t ∈ i.selectedWork, t.cancelled = false ∧ t.finished = false) → CloseWaits i
  | noTaskFinished : i.allTasksCancelled = false →
      (∀ t ∈ i.selectedWork, t.cancelled = true) → CloseWaits i

/-- No slot is passed over in silence: unless the issue selects its default plan, each slot is
launched, is released, or waits for a stated reason. -/
def SlotActsOrWaits (dec : Issue → List Action) : Prop :=
  ∀ i, ¬ SelectsDefault i → ∀ s ∈ i.slots, launch s ∈ dec i ∨ release s ∈ dec i ∨ SlotWaits i s

/-- No due close is passed over in silence: unless the issue selects its default plan, the pass asks
for the close, whatever else it does, or the close waits for a stated reason. -/
def CloseAskedOrWaits (dec : Issue → List Action) : Prop :=
  ∀ i, ¬ SelectsDefault i → requestClose ∈ dec i ∨ CloseWaits i

/-- An issue that selects its default plan does that, and does nothing else in the same pass. -/
def DefaultSelectedAlone (dec : Issue → List Action) : Prop :=
  ∀ i, SelectsDefault i → dec i = [selectDefault]

/-- No action exactly when the default selection, each slot and the close each wait for a stated
reason. -/
def SilenceHasReasons (dec : Issue → List Action) : Prop :=
  ∀ i, dec i = [] ↔ ¬ SelectsDefault i ∧ (∀ s ∈ i.slots, SlotWaits i s) ∧ CloseWaits i

end TaskGraph
