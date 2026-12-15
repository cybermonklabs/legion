import Cores.Sessions.Step

/-!
# `Sessions.Properties`: what the theorems of the sessions core state

Each property is a predicate over a step function, so the copy's `step` proves it and a planted
fault (a step with today's rule put back, `Cores/Sessions/Faults/`) refutes it with a concrete
sequence. Each quantifies over every `Limits`, every state reachable from the empty state by that
step, and every event.

Each statement reads the plan from the state: an issue's status and admission, the project's pause,
an agent's issue, wants and stopped task, an issue's replacement ask and drift. Each therefore also
states `PlanTracked`: those fields are the events' facts (doc.go "State", "Events"), so a step that
writes one of them itself, or records nothing, meets no statement.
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

/-! ## The plan facts: `PlanTracked`

- An issue's status is its last `issue_facts`' status, "" for an issue first known otherwise, and an
  `issue_facts` records its issue.
- Its admission is that of its current run (doc.go:18-19): an `admitted` of it while it is in the
  workflow sets it, its move to backlog sets 0, and nothing else changes it; an `admitted` of an issue
  outside the workflow or with no record changes nothing (doc.go:59-61).
- The project's pause is its last `pause_set`'s.
- An agent comes only from a `desired` event and keeps the issue it came with; a `desired` naming
  another issue for it is not taken. Its plan wants (all but notices) and its stopped task are its
  last taken `desired` event's; its notice wants are those the delivery core's `need` added and
  `no_need` did not take back (doc.go:27-36, 55-56). Wants count by (reason, ref).
- An issue's replacement ask is a `replace_pod`'s reason, and each drift kind of it came in a `drift`
  of it. -/

/-- The status issue `k` has in `s`; an issue `s` does not hold has `""`. -/
def State.statusOf (s : State) (k : String) : Status := ((s.issue? k).map (·.status)).getD ""

/-- The admission issue `k` has in `s`; an issue `s` does not hold has 0. -/
def State.admissionOf (s : State) (k : String) : Int64 := ((s.issue? k).map (·.admission)).getD 0

def State.wantsOf (s : State) (k : String) : List Want := ((s.agent? k).map (·.wants)).getD []

def State.stoppedOf (s : State) (k : String) : Bool := ((s.agent? k).map (·.taskStopped)).getD false

def planWants (ws : List Want) : List Want := ws.filter (·.reason != ReasonNotice)

def noticeWants (ws : List Want) : List Want := ws.filter (·.reason == ReasonNotice)

/-- Two lists of wants name the same (reason, ref) pairs. -/
def SameWants (xs ys : List Want) : Prop :=
  (∀ w ∈ xs, ys.any (wantEq w) = true) ∧ ∀ w ∈ ys, xs.any (wantEq w) = true

/-- The event is a `desired` of agent `k` that the step takes: it names the issue `k` has, if any. -/
abbrev desiredTaken (s : State) (e : Event) (k : String) : Prop :=
  e.kind = EventDesired ∧ e.desired.agent = k ∧ (s.agent? k).all (·.issue == e.desired.issue) = true

/-- The admission of issue `k` after the event. -/
def admissionAfter (s : State) (e : Event) (k : String) : Int64 :=
  if e.kind = EventAdmitted ∧ e.admitted.issue = k ∧ s.statusOf k = Workflow then e.admitted.admission
  else if e.kind = EventIssueFacts ∧ e.issueFacts.issue = k ∧ e.issueFacts.status = Backlog ∧ s.statusOf k ≠ Backlog
  then 0
  else s.admissionOf k

/-- The plan wants of agent `k` after the event. -/
def planAfter (s : State) (e : Event) (k : String) : List Want :=
  if desiredTaken s e k then planWants e.desired.wants else planWants (s.wantsOf k)

/-- The notice wants of agent `k` after the event. -/
def noticeAfter (s : State) (e : Event) (k : String) : List Want :=
  if e.kind = EventNeed ∧ e.need.agent = k then
    noticeWants (s.wantsOf k) ++ [{ reason := ReasonNotice, ref := e.need.ref }]
  else if e.kind = EventNoNeed ∧ e.need.agent = k then (noticeWants (s.wantsOf k)).filter (·.ref != e.need.ref)
  else noticeWants (s.wantsOf k)

/-- Whether agent `k`'s task is stopped after the event. -/
def stoppedAfter (s : State) (e : Event) (k : String) : Bool :=
  if desiredTaken s e k then e.desired.taskStopped else s.stoppedOf k

/-- The plan facts of one step from `s` by `e` to `r`. -/
def PlanTrackedStep (s : State) (e : Event) (r : State × List Effect) : Prop :=
    (∀ i ∈ r.1.issues,
      i.status = (if e.kind = EventIssueFacts ∧ e.issueFacts.issue = i.key then e.issueFacts.status else s.statusOf i.key) ∧
      i.admission = admissionAfter s e i.key) ∧
    (e.kind = EventIssueFacts → ∃ i ∈ r.1.issues, i.key = e.issueFacts.issue) ∧
    r.1.paused = (if e.kind = EventPauseSet then e.paused else s.paused) ∧
    (∀ a ∈ r.1.agents,
      ((s.agent? a.key).any (·.issue == a.issue) = true ∨ (desiredTaken s e a.key ∧ a.issue = e.desired.issue)) ∧
      SameWants (planWants a.wants) (planAfter s e a.key) ∧ SameWants (noticeWants a.wants) (noticeAfter s e a.key) ∧
      a.taskStopped = stoppedAfter s e a.key) ∧
    (desiredTaken s e e.desired.agent → ∃ a ∈ r.1.agents, a.key = e.desired.agent) ∧
    (∀ i ∈ r.1.issues, i.replaceAsked ≠ "" →
      (s.issue? i.key).any (·.replaceAsked == i.replaceAsked) = true ∨
      (e.kind = EventReplacePod ∧ e.replacePod.issue = i.key ∧ e.replacePod.reason = i.replaceAsked)) ∧
    ∀ i ∈ r.1.issues, ∀ k ∈ i.drift,
      (s.issue? i.key).any (·.drift.contains k) = true ∨
      (e.kind = EventDrift ∧ e.drift.issue = i.key ∧ e.drift.kinds.contains k = true)

def PlanTracked (f : StepFn) : Prop := ∀ l s e, Reach f l s → PlanTrackedStep s e (f l s e)

/-! ## `no_idle_pod_stop`

The step stops the pod of an admitted issue only for a failure, a replacement, or an act of a
person or the controller (v51 R36). A pod is stopped by a `release_pod`, which only an operation on
the pod sends, a park or a replacement, and by a `stop_session` that releases its pod, which only an
agent of a closed issue gets. A park opens only at a move of its issue to backlog, a person's or the
controller's act (R36), or at the end of an operation that such a move scheduled; a replacement only
at a person's or the controller's `replace_pod`, kept as the issue's ask until the replacement opens,
or at a drift the limits name breaking or start-waiting. The pod of an issue with no operation stays
its pod, and a `pod_seen` records its pod. -/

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

/-- `no_idle_pod_stop`'s rule for one step from `s` by `e` to `r`. -/
def NoIdlePodStopStep (l : Limits) (s : State) (e : Event) (r : State × List Effect) : Prop :=
    (∀ x ∈ r.2, x.kind = EffectReleasePod →
      ∃ i ∈ r.1.issues, i.key = x.podWork.issue ∧ (i.op.kind = OpPark ∨ i.op.kind = OpReplace)) ∧
    (∀ x ∈ r.2, x.kind = EffectStopSession → x.stopSession.release = true →
      ∃ a ∈ r.1.agents, a.key = x.stopSession.agent ∧ a.issue ≠ "" ∧
        (s.statusOf a.issue = Closed ∨ r.1.statusOf a.issue = Closed)) ∧
    (∀ i ∈ r.1.issues, i.op.kind = OpPark → parkCause s e i) ∧
    (∀ i ∈ r.1.issues, i.op.kind = OpReplace → replaceCause l s e i) ∧
    (∀ i ∈ r.1.issues, i.op.then = OpPark →
      (s.issue? i.key).any (·.op.then == OpPark) = true ∨
      (e.kind = EventIssueFacts ∧ e.issueFacts.issue = i.key ∧ e.issueFacts.status = Backlog)) ∧
    (∀ i0 ∈ s.issues, i0.op.kind = OpNone → i0.podUID ≠ "" →
      ∃ i ∈ r.1.issues, i.key = i0.key ∧ (i.podUID = i0.podUID ∨ (e.kind = EventPodSeen ∧ e.podSeen.issue = i0.key))) ∧
    (e.kind = EventPodSeen →
      ∃ i ∈ r.1.issues, i.key = e.podSeen.issue ∧ i.pod = e.podSeen.pod ∧ i.podUID = e.podSeen.podUID)

def NoIdlePodStop (f : StepFn) : Prop := PlanTracked f ∧ ∀ l s e, Reach f l s → NoIdlePodStopStep l s e (f l s e)

/-! ## `relaunch_only_desired`

After a pod loss, the step starts only a desired session: the agent of an open step, the retro, the
merger, the production check (v51 R42), or a notice's recipient (R14). An agent of an issue is
desired only while the plan has its issue in the workflow and the project is not paused (R14, R36:
"an issue in backlog wants no agents"; INFRA-3570 plan item 7: "an issue's agent starts only while its
issue is in workflow, whoever wants it"), for a step of a task no person stopped (R42: "the stopped
task wants no agent"; R16: the stop ends the task's steps), the merger, the retro, the production
check, or a notice while its task is not stopped (R14). An `architect` want is none of these. The
project's controller, the agent with no issue, is desired for any want: it is the deployment's own
session and R14's recipient of last resort.

The statement holds for every step, a pod loss's included:
1. each `start_session` names a desired agent;
2. no agent that was waiting before the event and is ahead of the started one in the line's order is
   left waiting, unless its pod's hold belongs to another agent or the start bucket held it back and
   let only an exempt start through;
3. after a pod loss, each agent whose live launch the loss ended and that the step may start at once
   (desired, and its issue admitted with no operation holding its pod, or the controller for its own
   want or a notice) is started in that step, waits in the line, has failed, or waits out its backoff.

The copy fails clause 1 (`Cores/Acceptance/Sessions/Desired.lean`): its `eligible` (`facts.go:71-84`)
reads no stopped task and admits `architect`, so after a pod loss it starts a stopped task's agent and
an agent wanted only as architect. -/

/-- R42's and R14's desired session. A stopped task's agent is desired for nothing: "the stopped task
wants no agent" (R42), so neither its step nor a merger, retro, check or notice want of it starts it
(LEGION's reading in co-b 382ca925, `facts.go` `eligible`). -/
def State.desired (s : State) (a : Agent) : Bool :=
  if a.issue == "" then !a.wants.isEmpty
  else
    s.statusOf a.issue == Workflow && !s.paused && !a.taskStopped && a.wants.any fun w =>
      w.reason == ReasonStep || w.reason == ReasonMerger || w.reason == ReasonRetro ||
        w.reason == ReasonCheck || w.reason == ReasonNotice

/-- A desired agent the step can start at once: the controller for its own want or a notice; an agent
of an admitted issue whose pod no operation holds (an operation saves or replaces the pod, and its end
lets the agents start). -/
def State.startable (s : State) (a : Agent) : Bool :=
  s.desired a &&
    if a.issue == "" then a.wants.any fun w => w.reason == ReasonController || w.reason == ReasonNotice
    else (s.issue? a.issue).any fun i => i.admission != 0 && i.op.kind == OpNone

/-- Why the waiting agent `a` may stay behind the started agent `b`. -/
abbrev passedOver (l : Limits) (s : State) (a b : Agent) : Prop :=
  (s.gated a = true ∧ (s.holds.find? (·.pod == (s.issueOf a).pod)).any (·.agent != a.key) = true) ∨
  (l.ratePerMinute > 0 ∧ s.exempt l a = false ∧ s.exempt l b = true)

/-- Hypothesis of clause 2: the line's counter has not wrapped, so every waiting agent's place is
positive. A place is `LastSeq + 1` of a counter that starts at 0 and grows by one per place taken
(doc.go:13, line.go:62-64; `line_test.go:123-124` takes places 1 and 2), so the hypothesis says fewer
than 2^63 − 1 places were ever taken. A started agent's place is 0, so the clause reads a waiting
agent's place only through this hypothesis. -/
def LineUnwrapped (s : State) : Prop := ∀ a ∈ s.agents, a.proc = ProcWaiting → 0 < a.line

/-- `relaunch_only_desired`'s rule for one step from `s` by `e` to `r`. -/
def RelaunchOnlyDesiredStep (l : Limits) (s : State) (e : Event) (r : State × List Effect) : Prop :=
    (∀ x ∈ r.2, x.kind = EffectStartSession → ∃ a ∈ r.1.agents, a.key = x.startSession.agent ∧ r.1.desired a = true) ∧
    (LineUnwrapped s →
      ∀ x ∈ r.2, x.kind = EffectStartSession → ∀ b ∈ r.1.agents, b.key = x.startSession.agent →
        ∀ a ∈ r.1.agents, a.proc = ProcWaiting → (s.agent? a.key).any (·.proc == ProcWaiting) →
          r.1.lineLt a b = true → passedOver l r.1 a b) ∧
    (e.kind = EventPodEnded → ∀ x ∈ e.podEnded.ended, ∀ a0 ∈ s.agents, a0.key = x.agent → a0.launch = x.launch →
      live a0.proc = true → ∀ a ∈ r.1.agents, a.key = a0.key → r.1.startable a = true →
        (a.proc = ProcLaunching ∧ ∃ y ∈ r.2, y.kind = EffectStartSession ∧ y.startSession.agent = a.key ∧
            y.startSession.launch = a.launch) ∨
        a.proc = ProcWaiting ∨ a.proc = ProcFailed ∨ (a.proc = ProcDown ∧ r.1.now < a.retryAt))

def RelaunchOnlyDesired (f : StepFn) : Prop :=
  PlanTracked f ∧ ∀ l s e, Reach f l s → RelaunchOnlyDesiredStep l s e (f l s e)

/-! ## `slot_holders_justified`, the sessions core's part

A slot holder has a desired session that is starting or running, or an open task obligation, or a
backlog allocation whose save failed and whose work is not safe (v51 R36), also after a pod loss.
The sessions core's part is the backlog's: an issue in backlog holds no allocation of its own; at the
move to backlog the run's allocation passes to the park or is given back; a park keeps it while the
park's work is not yet safe (draining to thawing, a failed save among them) or saved and its
sessions stopping and its pod releasing, or while an operation in flight (a replacement, or a
re-admitted park's restore) is to end in a park; it leaves the park only by a `return_slot` or to the
issue's new run; each `return_slot` gives back an allocation the issue held or an admission that came
late. An allocation admitted to an issue outside the workflow, or with no record, is given back in the
same step (doc.go:59-61). The agents of an issue in backlog start nothing.

The workflow issue's slot (a desired session, an open task) is the admission core's part: the
spec's problem table gives L9 to admission ("A stopped task keeps a slot"), and the design's table of
cores gives `slot_holders_justified` to `step-admission`, which this head does not have. -/

def keptPhases : List OpPhase :=
  [PhaseDraining, PhaseFreezing, PhaseSaving, PhaseThawing, PhaseStopping, PhaseReleasing]

/-- The allocation an issue in backlog may keep: its park's, until the release gives it back. -/
def backlogSlotJustified (i : Issue) : Bool :=
  i.admission == 0 &&
    (i.op.admission == 0 || i.op.phase == PhaseReleased ||
      (i.op.kind == OpPark && keptPhases.contains i.op.phase) || i.op.then == OpPark)

/-- The issue's operation holds an allocation for a park: a park before its release gives it back, or
an operation to end in a park. -/
def parkHolds (i : Issue) : Bool :=
  i.op.admission != 0 && ((i.op.kind == OpPark && keptPhases.contains i.op.phase) || i.op.then == OpPark)

/-- The sessions part of `slot_holders_justified` for one step from `s` by `e` to `r`. -/
def SlotHoldersJustifiedStep (s : State) (e : Event) (r : State × List Effect) : Prop :=
    (∀ i ∈ r.1.issues, i.status = Backlog → backlogSlotJustified i = true) ∧
    (e.kind = EventAdmitted → e.admitted.admission ≠ 0 → s.statusOf e.admitted.issue ≠ Workflow →
      ∃ x ∈ r.2, x.kind = EffectReturnSlot ∧ x.returnSlot = e.admitted) ∧
    (∀ x ∈ r.2, x.kind = EffectStartSession → x.startSession.issue ≠ "" →
      ∀ i ∈ r.1.issues, i.key = x.startSession.issue → i.status ≠ Backlog) ∧
    (∀ i0 ∈ s.issues, parkHolds i0 = true →
      (∃ i ∈ r.1.issues, i.key = i0.key ∧
        ((parkHolds i = true ∧ i.op.admission = i0.op.admission) ∨ i.admission = i0.op.admission)) ∨
      ∃ x ∈ r.2, x.kind = EffectReturnSlot ∧ x.returnSlot = { issue := i0.key, admission := i0.op.admission }) ∧
    (e.kind = EventIssueFacts → e.issueFacts.status = Backlog → s.statusOf e.issueFacts.issue ≠ Backlog →
      s.admissionOf e.issueFacts.issue ≠ 0 →
      (∃ i ∈ r.1.issues, i.key = e.issueFacts.issue ∧ parkHolds i = true ∧
        i.op.admission = s.admissionOf e.issueFacts.issue) ∨
      ∃ x ∈ r.2, x.kind = EffectReturnSlot ∧
        x.returnSlot = { issue := e.issueFacts.issue, admission := s.admissionOf e.issueFacts.issue }) ∧
    ∀ x ∈ r.2, x.kind = EffectReturnSlot →
      (e.kind = EventAdmitted ∧ x.returnSlot = e.admitted) ∨
      ∃ i0 ∈ s.issues, i0.key = x.returnSlot.issue ∧
        (i0.admission = x.returnSlot.admission ∨ i0.op.admission = x.returnSlot.admission)

def SlotHoldersJustified (f : StepFn) : Prop :=
  PlanTracked f ∧ ∀ l s e, Reach f l s → SlotHoldersJustifiedStep s e (f l s e)

/-! ## The sessions core's part of contract C5

An `Open` comes only with a wait's obligation: a `wait_declared` with `For > 0` of a known agent that
no backlog or pause holds, whose wait id holds no `/`, opens exactly one, of kind `wait` and subject
`<agent key>/<wait id>`, owned by the issue's architect (the issue's first owner, else the
controller, else the operator; the controller's own wait: the operator), with no bound and its
`Until` the declared end, under the next episode; and the return of an issue to the workflow and the
resume open each wait they release, withdrawn by a backlog or a pause, again under a new episode with
its own `Until` (R7: "The return to `todo` or the resume creates them again as new episodes"). The
step's Opens take the episodes after `lastEpisode` in order. A stored open wait's identity and `Until`
are those its `Open` gave it, and a wait is due only once its `Until` has come or at its work point.

`Close` comes only at a work outcome of the wait the event names: the agent's previous wait at its
new declaration (`new_wait`, required for an open one), the wait a `wait_ended` names with its cause
(required for task and news when the event names the agent), and `woken` at the wait's own work point,
at a `fresh` `wait_ended` naming it, or for a due wait; at its work point an open wait is closed woken
or kept due. `Moot` comes only at a withdrawing event, of the waits it withdraws, named by its
`core.Withdrawal`, and is required for each open one: a move of the wait's agent's issue to backlog
(`Backlog`), a pause of an agent with an issue (`ProjectPause`), and the end of the wait's run
(`RunEnd`: the `wait_ended` run_end naming it, or the move of its issue to closed). A work point never
moots. -/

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

/-- Whether `wait_ended` `ev` names wait `w`: the agent's wait of the id the event names, or, with no
id, the agent's wait (doc.go:61-62, `WaitEnded`). -/
def namedBy (ev : WaitEnded) (w : Wait) : Bool :=
  if ev.wait != "" then w.id == ev.wait && (ev.agent == "" || w.agent == ev.agent) else w.agent == ev.agent

/-- Whether the event withdraws wait `w` by `by_` (doc.go:85-93). -/
def withdrawnBy (s : State) (e : Event) (w : Wait) (by_ : Core.Withdrawal) : Bool :=
  let ofIssue (k : String) : Bool := (s.agent? w.agent).any (·.issue == k)
  (e.kind == EventIssueFacts && e.issueFacts.status == Backlog && s.statusOf e.issueFacts.issue != Backlog &&
    e.issueFacts.issue != "" && ofIssue e.issueFacts.issue && by_ == Core.Backlog) ||
  (e.kind == EventPauseSet && e.paused && !s.paused && (s.agent? w.agent).any (·.issue != "") &&
    by_ == Core.ProjectPause) ||
  (e.kind == EventWaitEnded && e.waitEnded.cause == WaitEndedRunEnd && namedBy e.waitEnded w && by_ == Core.RunEnd) ||
  (e.kind == EventIssueFacts && e.issueFacts.status == Closed && s.statusOf e.issueFacts.issue != Closed &&
    ofIssue e.issueFacts.issue && by_ == Core.RunEnd)

/-- Whether the event opens the withdrawn wait `w` again: the return of its agent's issue from
backlog to the workflow while the project is not paused, or the resume while that issue is not in
backlog (doc.go:90-91). -/
def reopensAt (s : State) (e : Event) (w : Wait) : Bool :=
  w.episode == 0 && (s.agent? w.agent).any fun a => a.issue != "" &&
    ((e.kind == EventIssueFacts && e.issueFacts.issue == a.issue && s.statusOf a.issue == Backlog &&
        e.issueFacts.status == Workflow && !s.paused) ||
     (e.kind == EventPauseSet && !e.paused && s.paused && s.statusOf a.issue != Backlog))

/-- C5's rules for one step from `s` by `e` to `r`, but the episode counter's. -/
def C5WaitsStep (s : State) (e : Event) (r : State × List Effect) : Prop :=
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
      ((e.kind = EventWaitDeclared ∧ x.close.outcome = "new_wait" ∧
          ∃ w ∈ s.waits, w.agent = e.waitDeclared.agent ∧ waitSubject w = x.close.subject ∧ w.episode = x.close.episode) ∨
       (e.kind = EventWaitEnded ∧ x.close.outcome = e.waitEnded.cause ∧
          ∃ w ∈ s.waits, namedBy e.waitEnded w = true ∧ waitSubject w = x.close.subject ∧ w.episode = x.close.episode) ∨
       (x.close.outcome = "woken" ∧
         ((e.kind = EventWorkPoint ∧ e.workPoint.subject = x.close.subject ∧ e.workPoint.episode = x.close.episode) ∨
          (e.kind = EventWaitEnded ∧ e.waitEnded.cause = WaitEndedFresh ∧
            ∃ w ∈ s.waits, namedBy e.waitEnded w = true ∧ waitSubject w = x.close.subject) ∨
          ∃ w ∈ s.waits, waitSubject w = x.close.subject ∧ w.due = true)))) ∧
    (∀ x ∈ r.2, x.kind = EffectMoot → x.moot.kind = KindWait ∧
      ∃ w ∈ s.waits, waitSubject w = x.moot.subject ∧ w.episode = x.moot.episode ∧ w.episode ≠ 0 ∧
        withdrawnBy s e w x.moot.by_ = true) ∧
    (∀ w ∈ s.waits, reopensAt s e w = true →
      ∃ x ∈ opens r.2, x.open.subject = waitSubject w ∧ x.open.until = w.until) ∧
    (e.kind = EventWaitDeclared → e.waitDeclared.for > 0 → e.waitDeclared.wait.toList.contains '/' = false →
      ∀ w ∈ s.waits, w.agent = e.waitDeclared.agent → w.episode ≠ 0 →
        ∃ x ∈ r.2, x.kind = EffectClose ∧
          x.close = { kind := KindWait, subject := waitSubject w, episode := w.episode, outcome := "new_wait" }) ∧
    (e.kind = EventWaitEnded → (e.waitEnded.cause = WaitEndedTask ∨ e.waitEnded.cause = WaitEndedNews) →
      e.waitEnded.agent ≠ "" → ∀ w ∈ s.waits, namedBy e.waitEnded w = true → w.episode ≠ 0 →
        ∃ x ∈ r.2, x.kind = EffectClose ∧
          x.close = { kind := KindWait, subject := waitSubject w, episode := w.episode, outcome := e.waitEnded.cause }) ∧
    (∀ w ∈ s.waits, w.episode ≠ 0 →
      (withdrawnBy s e w Core.Backlog || withdrawnBy s e w Core.ProjectPause || withdrawnBy s e w Core.RunEnd) = true →
      (e.kind = EventWaitEnded → e.waitEnded.agent ≠ "") →
      ∃ x ∈ r.2, x.kind = EffectMoot ∧ x.moot.kind = KindWait ∧ x.moot.subject = waitSubject w ∧
        x.moot.episode = w.episode) ∧
    (e.kind = EventWorkPoint → e.workPoint.kind = KindWait → ∀ w ∈ s.waits, waitSubject w = e.workPoint.subject →
      w.episode = e.workPoint.episode → w.episode ≠ 0 →
      (∃ x ∈ r.2, x.kind = EffectClose ∧ x.close.subject = waitSubject w ∧ x.close.episode = w.episode) ∨
      ∃ w' ∈ r.1.waits, w'.agent = w.agent ∧ w'.id = w.id ∧ w'.episode = w.episode ∧ w'.due = true) ∧
    (∀ w ∈ r.1.waits, w.episode ≠ 0 →
      (∃ w0 ∈ s.waits, w0.agent = w.agent ∧ w0.id = w.id ∧ w0.episode = w.episode ∧ w0.until = w.until) ∨
      ∃ x ∈ opens r.2, x.open.subject = waitSubject w ∧ x.open.episode = w.episode ∧ x.open.until = w.until) ∧
    (∀ w ∈ r.1.waits, w.due = true →
      (∃ w0 ∈ s.waits, w0.agent = w.agent ∧ w0.id = w.id ∧ w0.due = true) ∨ w.until ≤ r.1.now ∨
      (e.kind = EventWorkPoint ∧ e.workPoint.subject = waitSubject w))

def C5Waits (f : StepFn) : Prop :=
  PlanTracked f ∧ ∀ l s e, Reach f l s →
    let r := f l s e
    C5WaitsStep s e r ∧ ∃ n : Nat, (opens r.2).length ≤ n ∧ r.1.lastEpisode = s.lastEpisode + n.toInt64

/-! ## The waits of an issue's agents end with the issue; a held agent's wait opens nothing -/

/-- `no_wait_outlives_its_issue`: at a move of an issue to closed, each wait of one of its agents that
holds an open obligation is mooted by `run_end` in that step, and after the step no agent of the issue
holds a wait. -/
def NoWaitOutlivesItsIssue (f : StepFn) : Prop :=
  PlanTracked f ∧ ∀ l s e, Reach f l s → e.kind = EventIssueFacts → e.issueFacts.status = Closed →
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
  PlanTracked f ∧ ∀ l s e, Reach f l s →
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
  PlanTracked f ∧ ∀ l s e, Reach f l s → KeptVolumeKeptStep s e (f l s e)

/-! ## Each step predicate is decidable, so a concrete sequence decides it

Instance search finds each conjunct on its own: whole, the conjunctions pass its size bound. -/

/-- Splits a conjunction into its conjuncts and finds each one's instance. -/
macro "decide_conj" : tactic =>
  `(tactic| repeat' (first | refine @instDecidableAnd _ _ ?_ ?_ | infer_instance))

instance (xs ys : List Want) : Decidable (SameWants xs ys) := by unfold SameWants; infer_instance
instance (s : State) : Decidable (LineUnwrapped s) := by unfold LineUnwrapped; infer_instance
instance (s : State) (e : Event) (r : State × List Effect) : Decidable (PlanTrackedStep s e r) := by
  unfold PlanTrackedStep; decide_conj
instance (l : Limits) (s : State) (e : Event) (r : State × List Effect) : Decidable (NoIdlePodStopStep l s e r) := by
  unfold NoIdlePodStopStep; decide_conj
instance (l : Limits) (s : State) (e : Event) (r : State × List Effect) :
    Decidable (RelaunchOnlyDesiredStep l s e r) := by
  unfold RelaunchOnlyDesiredStep; decide_conj
instance (s : State) (e : Event) (r : State × List Effect) : Decidable (SlotHoldersJustifiedStep s e r) := by
  unfold SlotHoldersJustifiedStep; decide_conj
instance (s : State) (e : Event) (r : State × List Effect) : Decidable (C5WaitsStep s e r) := by
  unfold C5WaitsStep; decide_conj

end Sessions
