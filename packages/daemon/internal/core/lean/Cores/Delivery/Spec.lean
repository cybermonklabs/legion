import Cores.Delivery.Step

/-!
# `Delivery.Spec`: what the delivery core's theorems state

Each property is a predicate over a step function of `Delivery.step`'s shape, so the copy's proof
(`Cores.Delivery.SendProofs`, `Cores.Delivery.C5Proofs`) and a planted fault's refutation
(`Cores.Delivery.Faults`) state the same thing. Each quantifies over every `Limits`, every state the
step reaches from the empty state by any events in any order, and every event.
-/

namespace Delivery

abbrev StepFn := Limits → State → Event → State × List Effect

/-- The states a step reaches from the empty state under `l`, by any events in any order. -/
inductive Reach (f : StepFn) (l : Limits) : State → Prop
  | init : Reach f l default
  | step {s : State} (e : Event) : Reach f l s → Reach f l (f l s e).1

/-- The state after each event of a sequence, in turn. -/
def runOf (f : StepFn) (l : Limits) : State → List Event → State
  | s, [] => s
  | s, e :: es => runOf f l (f l s e).1 es

theorem reach_runOf (f : StepFn) (l : Limits) :
    ∀ (es : List Event) (s : State), Reach f l s → Reach f l (runOf f l s es)
  | [], _, h => h
  | e :: es, _, h => reach_runOf f l es _ (Reach.step e h)

/-- The session the step reads for `a`: the first of `a`, or a down one that knows nothing. -/
def State.sessOf (s : State) (a : String) : Session := (s.sessions.find? (·.agent == a)).getD default

/-! ## `send_not_held_by_other_claim` (L14)

Another claim's turn or report does not hold a send (v51 R39). Stated over the state every step
leaves: an agent that is up on the launch its facts name, may be sent to, and is in no turn of its
own, and that holds a task ready to send (queued, not withdrawn, due), has a send under way: one of
its own tasks is past the queue. The step that makes a task ready, and the step that ends the
agent's own turn, are such steps, so the task goes in that step. Nothing in the statement names
another agent: no turn, background report or state of another agent's session excuses a held send. -/

/-- `a`'s session is up on the launch its facts name, may be sent to, and is idle: in no turn of
its own, not compacting, and not lost track of. -/
def Free (s : State) (a : String) : Prop :=
  (s.sessOf a).facts.sendable = true ∧ (s.sessOf a).up = true ∧
    (s.sessOf a).launch = (s.sessOf a).facts.launch ∧ (s.sessOf a).activity = ActivityIdle

/-- `a` holds a task ready to send: queued, not withdrawn, and due. -/
def ReadyTask (s : State) (a : String) : Prop :=
  ∃ u ∈ s.tasks, u.agent = a ∧ u.phase = TaskQueued ∧ u.withdrawn = "" ∧ (u.sendAt = 0 ∨ u.sendAt ≤ s.now)

/-- A send of `a`'s is under way: one of its own tasks is past the queue. -/
def InFlight (s : State) (a : String) : Prop :=
  ∃ u ∈ s.tasks, u.agent = a ∧ u.phase ≠ TaskQueued

def SendNotHeld (f : StepFn) : Prop :=
  ∀ l s e a, Reach f l s → Free (f l s e).1 a → ReadyTask (f l s e).1 a → InFlight (f l s e).1 a

/-! ## The delivery core's part of contract C5

The core tells the composed step about its obligations only through `Open`, `Close` and `Moot`, and
`notice_carried` for every notice a turn carried. -/

/-- The Opens of an effect list, in order. -/
def opens (fx : List Effect) : List Effect := fx.filter (·.kind == EffectOpen)

/-- `eps` are the episodes `n + 1, n + 2, …`, one after another, ending at `m`; none when `m = n`. -/
def Consecutive : Int64 → List Int64 → Int64 → Prop
  | n, [], m => m = n
  | n, e :: es, m => e = n + 1 ∧ Consecutive (n + 1) es m

/-- An Open of the delivery core: a deliver obligation under the start or the deliver bound, or a
notice obligation under the notice bound, never with an `until` of its own. -/
def OpenShape (o : Core.Open) : Prop :=
  o.«until» = 0 ∧
    ((o.kind = KindDeliver ∧ (o.workLimit = Core.DeliverBound ∨ o.workLimit = Core.StartBound)) ∨
      (o.kind = KindNotice ∧ o.workLimit = Core.NoticeBound))

/-- `delivery_opens_at_trigger`. The triggering events: a `task_ready` for an agent the sessions
core told of, not blocked and not waiting, holding no task and no obligation of that subject, opens
first the task's deliver obligation, owed by the agent's owner, under the deliver bound when the
agent's session is up and the start bound when it is not; a `notice_ready` of a new notice that
tells no obligation opens first the notice's obligation, owed by its recipient, under the notice
bound; and a `notice_ready` of a notice the state holds, or of a telling notice, opens no notice
obligation, so a repeated `notice_ready` opens nothing twice. -/
def OpensAtTrigger (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    (e.kind = EventTaskReady → (∀ u ∈ s.tasks, u.agent ≠ e.taskReady.agent) →
      (∀ o ∈ s.owed, o.kind = KindDeliver → o.subject ≠ deliverSubject e.taskReady.agent e.taskReady.task) →
      (s.sessOf e.taskReady.agent).known = true → (s.sessOf e.taskReady.agent).facts.blocked = "" →
      (s.sessOf e.taskReady.agent).facts.waiting = false → e.taskReady.entry ≤ 0 →
      ((opens (f l s e).2).head?).map (·.«open») = some
        ⟨KindDeliver, deliverSubject e.taskReady.agent e.taskReady.task, s.lastEpisode + 1,
          (s.sessOf e.taskReady.agent).facts.owner,
          if (s.sessOf e.taskReady.agent).up then Core.DeliverBound else Core.StartBound, 0⟩) ∧
    (e.kind = EventNoticeReady → e.noticeReady.telling = false →
      (∀ n ∈ s.notices, n.id ≠ e.noticeReady.notice) →
      ((opens (f l s e).2).head?).map (·.«open») = some
        ⟨KindNotice, Core.deliveryNoticeSubject e.noticeReady.to e.noticeReady.notice,
          s.lastEpisode + 1, e.noticeReady.to, Core.NoticeBound, 0⟩) ∧
    (e.kind = EventNoticeReady → (e.noticeReady.telling = true ∨ ∃ n ∈ s.notices, n.id = e.noticeReady.notice) →
      ∀ x ∈ (f l s e).2, x.kind = EffectOpen → x.«open».kind ≠ KindNotice)

/-- `delivery_opens_shaped`: every Open the step emits has the shape of `OpenShape`, and the Opens
name the next episodes, one after another from the state's last, so no episode is opened twice. -/
def OpensShaped (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    (∀ x ∈ (f l s e).2, x.kind = EffectOpen → OpenShape x.«open») ∧
    Consecutive s.lastEpisode ((opens (f l s e).2).map (·.«open».episode)) (f l s e).1.lastEpisode

/-- The work outcomes accepted by this property: a deliver obligation when a turn of its task
starts, or a notice obligation when a turn of its recipient showed it. The current step reports
notice carriage with `notice_carried`, not a Close; the notice branch keeps this property unchanged. -/
def CloseAt (e : Event) (c : Core.Close) : Prop :=
  (c.kind = KindDeliver ∧ c.outcome = "started" ∧
    (e.kind = EventTurnStarted ∨ e.kind = EventPromptAnswer ∨ e.kind = EventPromptResult)) ∨
  (c.kind = KindNotice ∧ c.outcome = "carried" ∧ e.kind = EventNoticeShown ∧ c.subject = e.noticeShown.notice)

/-- `delivery_close_at_outcome`: the step emits a Close only at a work outcome, and each Close names
an obligation the core held. -/
def CloseAtOutcome (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    ∀ x ∈ (f l s e).2, x.kind = EffectClose → CloseAt e x.close ∧
      ∃ o ∈ s.owed, o.kind = x.close.kind ∧ o.subject = x.close.subject ∧ o.episode = x.close.episode

/-- The eight words of `core.Withdrawal`: the only `By` the composed step ends an entry by. -/
def withdrawals : List Core.Withdrawal :=
  [Core.TaskStopped, Core.EntrySuperseded, Core.TaskWithdrawn, Core.NoLongerWanted, Core.Backlog,
   Core.ProjectPause, Core.RunEnd, Core.NothingToTell]

/-- The withdrawing events of the delivery core, each with its word of `core.Withdrawal`: its producer
withdrew the task, or the notice (`task_withdrawn`); the sessions core blocked the agent, by its
block's word (`backlog`, `project_pause`, else `task_stopped`); or the task's render found nothing
left to say (`nothing_to_tell`). -/
def MootAt (e : Event) (m : Core.Moot) : Prop :=
  (m.kind = KindDeliver ∧ e.kind = EventTaskWithdrawn ∧ m.by_ = Core.TaskWithdrawn) ∨
  (m.kind = KindNotice ∧ e.kind = EventNoticeWithdrawn ∧
    (∃ to_, m.subject = Core.deliveryNoticeSubject to_ e.withdrawn.id) ∧ m.by_ = Core.TaskWithdrawn) ∨
  (m.kind = KindDeliver ∧ e.kind = EventFacts ∧ e.facts.facts.blocked ≠ "" ∧
    m.by_ = blockWithdrawal e.facts.facts.blocked) ∨
  (m.kind = KindDeliver ∧ e.kind = EventRendered ∧ e.rendered.nothing = true ∧ m.by_ = Core.NothingToTell)

/-- Every Moot at a withdrawing event names one of the eight words. -/
theorem mootAt_by_mem {e : Event} {m : Core.Moot} (h : MootAt e m) : m.by_ ∈ withdrawals := by
  rcases h with ⟨-, -, h⟩ | ⟨-, -, -, h⟩ | ⟨-, -, -, h⟩ | ⟨-, -, -, h⟩ <;> rw [h]
  · decide
  · decide
  · unfold blockWithdrawal; split
    · decide
    · split <;> decide
  · decide

/-- `delivery_moot_at_withdrawing`: the step emits a Moot only at a withdrawing event, naming it,
and each Moot names an obligation the core held. -/
def MootAtWithdrawing (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    ∀ x ∈ (f l s e).2, x.kind = EffectMoot → MootAt e x.moot ∧
      ∃ o ∈ s.owed, o.kind = x.moot.kind ∧ o.subject = x.moot.subject ∧ o.episode = x.moot.episode

/-- `delivery_carried_only_at_show`: the step emits `notice_carried` only for a recipient's report
that a turn showed the notice, naming that notice, agent and launch. -/
def CarriedOnlyAtShow (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    ∀ x ∈ (f l s e).2, x.kind = EffectNoticeCarried →
      e.kind = EventNoticeShown ∧ x.noticeCarried.notice = e.noticeShown.notice ∧
        x.noticeCarried.agent = e.noticeShown.agent ∧ x.noticeCarried.launch = e.noticeShown.launch

def CarriedMatchesAttempt (f : StepFn) : Prop :=
  ∀ l s e x, x ∈ (f l s e).2 → x.kind = EffectNoticeCarried →
    e.kind = EventNoticeShown ∧
    (∃ n, s.notices.find? (·.id == e.noticeShown.notice) = some n ∧
      n.phase ≠ NoticeWaiting ∧ n.attempt.n = e.noticeShown.attempt ∧
      n.attempt.recipient = e.noticeShown.agent ∧ n.attempt.launch = e.noticeShown.launch) ∧
    x.noticeCarried.notice = e.noticeShown.notice ∧
    x.noticeCarried.agent = e.noticeShown.agent ∧ x.noticeCarried.launch = e.noticeShown.launch

/-- `delivery_show_carries`: a `notice_shown` of the attempt that a notice's recipient was sent,
by that recipient's launch, emits `notice_carried` for it, whatever phase past waiting the notice
is in (an accepted or a still publishing attempt). -/
def ShowCarries (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    e.kind = EventNoticeShown → ∀ n, s.notices.find? (·.id == e.noticeShown.notice) = some n →
      n.phase ≠ NoticeWaiting → n.attempt.n = e.noticeShown.attempt →
      n.attempt.recipient = e.noticeShown.agent → n.attempt.launch = e.noticeShown.launch →
      ∃ x ∈ (f l s e).2, x.kind = EffectNoticeCarried ∧
        x.noticeCarried.notice = n.id ∧ x.noticeCarried.agent = e.noticeShown.agent ∧
          x.noticeCarried.launch = e.noticeShown.launch

/-- `delivery_work_point_keeps`: at a `work_point` the core may send again, but ends no obligation:
the step emits no Close and no Moot, and every obligation the core held, by its kind, subject and
episode, stays held. -/
def WorkPointKeeps (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s → e.kind = EventWorkPoint →
    (∀ x ∈ (f l s e).2, x.kind ≠ EffectClose ∧ x.kind ≠ EffectMoot) ∧
    ∀ o ∈ s.owed, ∃ o' ∈ (f l s e).1.owed, o'.kind = o.kind ∧ o'.subject = o.subject ∧ o'.episode = o.episode

end Delivery
