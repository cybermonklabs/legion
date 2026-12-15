import Cores.Sessions.Step

/-!
# `Sessions.Properties`: what the theorems of the sessions core state

Each property is a predicate over a step function, so the copy's `step` proves it and a planted
fault (a step with today's rule put back, `Cores/Sessions/Faults/`) refutes it with a concrete
sequence. Each quantifies over every `Limits`, every state reachable from the empty state by that
step, and every event.
-/

namespace Sessions

abbrev StepFn := Limits → State → Event → State × List Effect

/-- The states a step reaches from the empty state under `l`, by any events in any order. -/
inductive Reach (f : StepFn) (l : Limits) : State → Prop
  | init : Reach f l {}
  | step {s : State} (e : Event) : Reach f l s → Reach f l (f l s e).1

/-- The state and the effects of a sequence of events. -/
def run (f : StepFn) (l : Limits) (s : State) : List Event → State × List Effect
  | [] => (s, [])
  | e :: es =>
    let r := f l s e
    let r' := run f l r.1 es
    (r'.1, r.2 ++ r'.2)

/-- The last state of a sequence, one event at a time. -/
def runState (f : StepFn) (l : Limits) (s : State) : List Event → State
  | [] => s
  | e :: es => runState f l (f l s e).1 es

theorem reach_runState (f : StepFn) (l : Limits) (s : State) (h : Reach f l s) :
    ∀ es, Reach f l (runState f l s es)
  | [] => h
  | e :: es => reach_runState f l _ (Reach.step e h) es

theorem reach_of_events (f : StepFn) (l : Limits) (es : List Event) : Reach f l (runState f l {} es) :=
  reach_runState f l {} Reach.init es

/-! ## `no_idle_pod_stop`

The step stops the pod of an admitted issue only for a failure, a replacement, or an act of a
person or the controller (v51 R36). A pod is stopped only by `release_pod`, which only an operation
on the pod sends: a park, which only a move of the issue to backlog opens, or a replacement, which
only a person's or the controller's ask (`replace_pod`) or a drift the limits name breaking or
start-waiting opens. Nothing opens either for a quiet pod. -/

def State.opKind? (s : State) (k : String) : Option OpKind := (s.issue? k).map (·.op.kind)

/-- Why issue `i` of the next state may hold a park: it held one, the event moved it to backlog, or
a replacement that the backlog move asked to end in a park ended. -/
abbrev parkCause (s : State) (e : Event) (i : Issue) : Prop :=
  s.opKind? i.key = some OpPark ∨
  (e.kind = EventIssueFacts ∧ e.issueFacts.issue = i.key ∧ e.issueFacts.status = Backlog) ∨
  (s.issue? i.key).any (·.op.then == OpPark)

/-- Why issue `i` of the next state may hold a replacement: it held one, a person or the controller
asked for it, or its pod drifted in a way the limits name. -/
abbrev replaceCause (l : Limits) (s : State) (e : Event) (i : Issue) : Prop :=
  s.opKind? i.key = some OpReplace ∨
  (s.issue? i.key).any (·.replaceAsked != "") ∨
  (e.kind = EventReplacePod ∧ e.replacePod.issue = i.key) ∨
  i.drift.any (fun k => l.breakingDrift.contains k || l.startWaitDrift.contains k)

def NoIdlePodStop (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    let r := f l s e
    (∀ x ∈ r.2, x.kind = EffectReleasePod →
      ∃ i ∈ r.1.issues, i.key = x.podWork.issue ∧ (i.op.kind = OpPark ∨ i.op.kind = OpReplace)) ∧
    (∀ i ∈ r.1.issues, i.op.kind = OpPark → parkCause s e i) ∧
    (∀ i ∈ r.1.issues, i.op.kind = OpReplace → replaceCause l s e i)

/-! ## `relaunch_only_desired`

After a pod loss, the step starts only a desired session: the agent of an open step, the retro,
the merger, the production check (v51 R42), or a notice's recipient (R14). The copy's statement is
for every step, a pod loss's included: each `start_session` names an agent that a want of an
eligible reason wants in the next state, and no agent that was already waiting before the event and
is ahead of it in the line's order (rank, then relaunch, then step, then line place) is left waiting, unless its pod's hold belongs to
another agent or the start bucket held it back and let only an exempt start through. A started
agent's line place is 0, so the clause reads a waiting agent's place only while it is positive: the
line's counter has not wrapped past `Int64` (design 1.2 bounds every counter at 2^50 − 2^20). -/

abbrev State.startedWanted (s : State) (k : String) : Prop :=
  ∃ a ∈ s.agents, a.key = k ∧ s.wanted a = true

/-- Why the waiting agent `a` may stay behind the started agent `b`. -/
abbrev passedOver (l : Limits) (s : State) (a b : Agent) : Prop :=
  (s.gated a = true ∧ (s.holds.find? (·.pod == (s.issueOf a).pod)).any (·.agent != a.key) = true) ∨
  (l.ratePerMinute > 0 ∧ s.exempt l a = false ∧ s.exempt l b = true)

def RelaunchOnlyDesired (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    let r := f l s e
    (∀ x ∈ r.2, x.kind = EffectStartSession → r.1.startedWanted x.startSession.agent) ∧
    (∀ x ∈ r.2, x.kind = EffectStartSession → ∀ b ∈ r.1.agents, b.key = x.startSession.agent →
      ∀ a ∈ r.1.agents, a.proc = ProcWaiting → (s.agent? a.key).any (·.proc == ProcWaiting) → 0 < a.line →
        r.1.lineLt a b = true → passedOver l r.1 a b)

/-! ## `slot_holders_justified`, the sessions core's part

A slot holder has a desired session that is starting or running, or an open task obligation, or
a backlog allocation whose save failed and whose work is not safe (v51 R36), also after a pod loss.
The sessions core's part: an issue in backlog holds no allocation of its own; the only allocation
kept for it is its park's, while the park's work is not yet saved (draining to thawing, a failed
save among them) or saved and its sessions stopping and its pod releasing, until the release gives
it back, or an operation in flight (a replacement, or a re-admitted park's restore) that ends in a
new park, which gives it back. An allocation admitted to an issue
outside the workflow, an answer that came late, is given back in the same step. The agents of an
issue in backlog start nothing. The workflow issue's slot (a desired session, an open task) is the
admission core's part. -/

def keptPhases : List OpPhase :=
  [PhaseDraining, PhaseFreezing, PhaseSaving, PhaseThawing, PhaseStopping, PhaseReleasing]

/-- The allocation an issue in backlog may keep: its park's, until the release gives it back. -/
def backlogSlotJustified (i : Issue) : Bool :=
  i.admission == 0 &&
    (i.op.admission == 0 || i.op.phase == PhaseReleased ||
      (i.op.kind == OpPark && keptPhases.contains i.op.phase) || i.op.then == OpPark)

def SlotHoldersJustified (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    let r := f l s e
    (∀ i ∈ r.1.issues, i.status = Backlog → backlogSlotJustified i = true) ∧
    (e.kind = EventAdmitted → e.admitted.admission ≠ 0 → (s.issue? e.admitted.issue).any (·.status != Workflow) →
      ∃ x ∈ r.2, x.kind = EffectReturnSlot ∧ x.returnSlot = e.admitted) ∧
    (∀ x ∈ r.2, x.kind = EffectStartSession → x.startSession.issue ≠ "" →
      ∀ i ∈ r.1.issues, i.key = x.startSession.issue → i.status ≠ Backlog)

/-! ## The sessions core's part of contract C5

Each triggering event emits `Open` once: a `wait_declared` with `For > 0` of a known agent that no
backlog or pause holds, whose wait id holds no `/`, opens one obligation of kind `wait` and subject
`<agent key>/<wait id>`, owned by the issue's architect (the issue's first owner, else the
controller, else the operator; the controller's own wait: the operator), with no bound and its
`Until` the declared end, under the next episode; a wait declared while a backlog or a pause holds
its agent is kept withdrawn, and the return to the workflow or the resume opens a withdrawn wait again
under a new episode with the same `Until`. The step's Opens take the episodes after `lastEpisode` in
order, and the next state's counter has moved past all of them: by the number of Opens, and one more
for each wake of a wait with no open episode, which takes a number of its own. `Close` comes only at a
work outcome of a stored wait (a new wait, `wait_ended` with its cause, the wake of a wanted agent at
or after the work point), and `Moot` only at a withdrawing event, named by its `core.Withdrawal`: a
move to backlog (`Backlog`), a project pause (`ProjectPause`), or the end of the wait's run
(`RunEnd`: its `wait_ended`, or the move of its issue to closed). A work point never moots. -/

def State.waitOwner (s : State) (k : String) : String :=
  match s.agent? k with
  | some a => if a.issue != "" then s.ownerOfIssue a.issue else ownerOperator
  | none => ownerOperator

def opens (fx : List Effect) : List Effect := fx.filter (·.kind == EffectOpen)

abbrev storedWait (s : State) (subject : String) (episode : Int64) : Prop :=
  ∃ w ∈ s.waits, waitSubject w = subject ∧ w.episode = episode

/-- The event that opens a withdrawn wait again: the return of an issue to the workflow, the resume. -/
abbrev reopening (e : Event) : Prop :=
  (e.kind = EventIssueFacts ∧ e.issueFacts.status = Workflow) ∨ (e.kind = EventPauseSet ∧ e.paused = false)

def C5Waits (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    let r := f l s e
    (∀ x ∈ r.2, x.kind = EffectOpen →
      x.open.kind = KindWait ∧ x.open.workLimit = "" ∧
      ((e.kind = EventWaitDeclared ∧ e.waitDeclared.for > 0 ∧ e.waitDeclared.wait.toList.contains '/' = false ∧
          x.open.subject = e.waitDeclared.agent ++ "/" ++ e.waitDeclared.wait ∧
          x.open.episode = s.lastEpisode + 1 ∧ x.open.owner = r.1.waitOwner e.waitDeclared.agent ∧
          x.open.until = max s.now e.at + e.waitDeclared.for) ∨
       (reopening e ∧ ∃ w ∈ s.waits, waitSubject w = x.open.subject ∧ w.episode = 0 ∧ x.open.until = w.until ∧
          x.open.owner = r.1.waitOwner w.agent))) ∧
    (e.kind = EventWaitDeclared → e.waitDeclared.for > 0 → e.waitDeclared.wait.toList.contains '/' = false →
      (s.agent? e.waitDeclared.agent).any (fun a => s.blocked a != BlockedBacklog && s.blocked a != BlockedPaused) →
      (opens r.2).length = 1) ∧
    (opens r.2).map (·.open.episode) = (List.range (opens r.2).length).map (fun n => s.lastEpisode + 1 + n.toInt64) ∧
    (∀ x ∈ r.2, x.kind = EffectClose → x.close.kind = KindWait ∧
      (storedWait s x.close.subject x.close.episode ∨
        ∃ y ∈ opens r.2, y.open.subject = x.close.subject ∧ y.open.episode = x.close.episode) ∧
      ((e.kind = EventWaitDeclared ∧ x.close.outcome = "new_wait") ∨
       (e.kind = EventWaitEnded ∧ x.close.outcome = e.waitEnded.cause) ∨
       (x.close.outcome = "woken" ∧
         (e.kind = EventWorkPoint ∨ (e.kind = EventWaitEnded ∧ e.waitEnded.cause = WaitEndedFresh) ∨
           ∃ w ∈ s.waits, waitSubject w = x.close.subject ∧ w.due = true)))) ∧
    (∀ x ∈ r.2, x.kind = EffectMoot → x.moot.kind = KindWait ∧ storedWait s x.moot.subject x.moot.episode ∧
      ((e.kind = EventIssueFacts ∧ e.issueFacts.status = Backlog ∧ x.moot.by_ = Core.Backlog) ∨
       (e.kind = EventPauseSet ∧ e.paused = true ∧ x.moot.by_ = Core.ProjectPause) ∨
       (e.kind = EventWaitEnded ∧ e.waitEnded.cause = WaitEndedRunEnd ∧ x.moot.by_ = Core.RunEnd) ∨
       (e.kind = EventIssueFacts ∧ e.issueFacts.status = Closed ∧ x.moot.by_ = Core.RunEnd))) ∧
    ∃ n : Nat, (opens r.2).length ≤ n ∧ r.1.lastEpisode = s.lastEpisode + n.toInt64

/-! ## The waits of an issue's agents end with the issue; a held agent's wait opens nothing -/

/-- The status issue `k` has in `s`; an issue `s` does not hold has `""`. -/
def State.statusOf (s : State) (k : String) : Status := ((s.issue? k).map (·.status)).getD ""

/-- `no_wait_outlives_its_issue`: at a move of an issue to closed, each wait of one of its agents that
holds an open obligation is mooted by `run_end` in that step, and after the step no agent of the issue
holds a wait. -/
def NoWaitOutlivesItsIssue (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s → e.kind = EventIssueFacts → e.issueFacts.status = Closed →
    s.statusOf e.issueFacts.issue ≠ Closed →
    let r := f l s e
    (∀ w ∈ s.waits, w.episode ≠ 0 → (s.agent? w.agent).any (·.issue == e.issueFacts.issue) →
      ∃ x ∈ r.2, x.kind = EffectMoot ∧
        x.moot = { kind := KindWait, subject := waitSubject w, episode := w.episode, by_ := Core.RunEnd }) ∧
    ∀ a ∈ r.1.agents, a.issue = e.issueFacts.issue → ∀ w ∈ r.1.waits, w.agent ≠ a.key

/-- `blocked_declare_opens_nothing`: a `wait_declared` while a backlog or a pause holds its agent
emits no `Open` and stores the wait withdrawn, with episode 0; and a step emits an `Open` only at a
`wait_declared`, at a move of an issue from backlog to the workflow, or at the resume, so a wait
stored withdrawn opens only there or when a new declaration replaces it. -/
def BlockedDeclareOpensNothing (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    let r := f l s e
    (e.kind = EventWaitDeclared → e.waitDeclared.for > 0 → e.waitDeclared.wait.toList.contains '/' = false →
      (s.agent? e.waitDeclared.agent).any (fun a => s.blocked a == BlockedBacklog || s.blocked a == BlockedPaused) →
      opens r.2 = [] ∧
        ∃ w ∈ r.1.waits, w.agent = e.waitDeclared.agent ∧ w.id = e.waitDeclared.wait ∧ w.episode = 0) ∧
    ∀ x ∈ r.2, x.kind = EffectOpen →
      e.kind = EventWaitDeclared ∨
      (e.kind = EventIssueFacts ∧ s.statusOf e.issueFacts.issue = Backlog ∧ e.issueFacts.status = Workflow) ∨
      (e.kind = EventPauseSet ∧ s.paused = true ∧ e.paused = false)

/-! ## `kept_volume_kept` (B9)

A fenced result may find no live pod but a volume of the issue's work (`Moved`, or the outcome
`moved`, with `Live`). Until a good save of that volume covers its work, the volume may hold the only
copy of the work, so a `release_pod` of a volume `V` (its `Target.Volume`) comes only after a good
save of `V`, in the step of that good save, or in a step whose event is `release_kept` for the
issue; a fenced result whose `Live` is the empty `Target` releases no volume. While the operation
keeps a volume with work no good save of it covers, no `return_slot` gives back the operation's
allocation, and a park's allocation stays the one it held, unless the issue's move to backlog
replaced it.

The state fields are the Go's: the issue's `PodUID` (a live pod has one) and `Volume`, and the
operation's `Kind`, `Phase`, `Target` and `Effect`. Only a good save of the operation's `Target`
moves it to stopping and on to releasing; otherwise only `release_kept` on the volume or a fenced
result moves it to releasing. So the copy reads "a good save of `V` covers the work" as the
operation past stopping with `V` its `Target.Volume`; before stopping no good save covers its work,
as `recapture` reads it. A good save of one volume covers no other volume. -/

/-- The operation of issue `i` has saved volume `v`: it is past stopping with `v` its target's. -/
def savedVolume (i : Issue) (v : String) : Bool :=
  i.op.kind != OpNone && !beforeStopping i.op.phase && i.op.target.volume == v

/-- The event is a good save of the effect issue `k`'s operation awaits. -/
abbrev goodSave (s : State) (e : Event) (k : String) : Prop :=
  e.kind = EventSaved ∧ e.saved.ok = true ∧ e.saved.moved = false ∧ (s.issue? k).any (·.op.effect == e.saved.effect) = true

/-- Why the step from `s` by `e` may release volume `v` of issue `k`. -/
abbrev volumeReleasable (s : State) (e : Event) (k v : String) : Prop :=
  (s.issue? k).any (savedVolume · v) = true ∨
  (goodSave s e k ∧ (s.issue? k).any (·.op.target.volume == v) = true) ∨
  (e.kind = EventReleaseKept ∧ e.releaseKept.issue = k)

/-- The operation of issue `i` keeps the issue's volume, no live pod holding it, with work no good
save of that volume covers. -/
def keptUncovered (i : Issue) : Bool :=
  i.op.kind != OpNone && i.podUID == "" && i.volume != "" && !savedVolume i i.volume

/-- Each `release_pod` of a volume releases one the step may release. -/
abbrev VolumeReleasesCovered (s : State) (e : Event) (r : State × List Effect) : Prop :=
  ∀ x ∈ r.2, x.kind = EffectReleasePod → x.podWork.target.volume ≠ "" →
    volumeReleasable s e x.podWork.issue x.podWork.target.volume

/-- An operation that keeps a volume with uncovered work keeps its allocation. -/
abbrev KeptSlotsHeld (s : State) (e : Event) (r : State × List Effect) : Prop :=
  ∀ i ∈ r.1.issues, keptUncovered i = true →
    (∀ x ∈ r.2, x.kind = EffectReturnSlot → x.returnSlot.issue = i.key →
      x.returnSlot.admission ≠ i.op.admission ∨ (e.kind = EventAdmitted ∧ x.returnSlot = e.admitted)) ∧
    (i.op.kind = OpPark → i.op.admission = ((s.issue? i.key).map (·.op.admission)).getD 0 ∨
      (e.kind = EventIssueFacts ∧ e.issueFacts.issue = i.key ∧ e.issueFacts.status = Backlog))

def KeptVolumeKeptStep (s : State) (e : Event) (r : State × List Effect) : Prop :=
  VolumeReleasesCovered s e r ∧ KeptSlotsHeld s e r

/-- Each clause's instance is found on its own: together they pass instance search's size bound. -/
instance (s : State) (e : Event) (r : State × List Effect) : Decidable (KeptVolumeKeptStep s e r) :=
  instDecidableAnd

def KeptVolumeKept (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s → KeptVolumeKeptStep s e (f l s e)

end Sessions
