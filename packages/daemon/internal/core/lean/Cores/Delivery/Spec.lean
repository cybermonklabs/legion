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

Another claim's turn or report does not hold a send (v51 R39), and a send is the effect that begins
it, not only a task's phase. Two clauses over every step. First, over the state the step leaves: an
agent that is up on the launch its facts name, may be sent to, and is in no turn of its own, and that
holds a task ready to send (queued, not withdrawn, due), has a send under way: one of its own tasks
is past the queue. Second, a task that the step takes out of the queue has its send begun by an effect
of that step naming it: a render, a prepare or a prompt of its open invocation, the effect it waits
for. So every send under way began with its effect, in the step that took its task out of the queue.
Nothing in the statement names another agent: no turn, background report or state of another
agent's session excuses a held send. -/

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

/-- The step's effects `fx` begin the send of `u`: an effect awaited by `u` (`u.effect`) that renders,
prepares or prompts `u`'s open invocation, as `u`'s phase says. -/
def SendBegun (fx : List Effect) (u : Task) : Prop :=
  ∃ x ∈ fx, x.id = u.effect ∧
    ((u.phase = TaskRendering ∧ x.kind = EffectRender ∧ x.render = ⟨u.agent, u.id, u.inv.id⟩) ∨
     (u.phase = TaskPreparing ∧ x.kind = EffectPrepare ∧ x.prepare.agent = u.agent ∧
        x.prepare.task = u.id ∧ x.prepare.invocation = u.inv.id) ∨
     (u.phase = TaskPrompting ∧ x.kind = EffectPrompt ∧ x.prompt.agent = u.agent ∧
        x.prompt.task = u.id ∧ x.prompt.invocation = u.inv.id ∧ x.prompt.send = u.sends))

/-- `u` is past the queue, and no task of its number was past the queue in `s`: the step from `s`
took it out of the queue. -/
def LeftQueue (s : State) (u : Task) : Prop :=
  u.phase ≠ TaskQueued ∧ ∀ v ∈ s.tasks, v.seq = u.seq → v.phase = TaskQueued

/-- Each task's send time after the step is one a rule set (doc.go): none (0), the time the task
already had, the retry ladder of its provider errors, or the probe interval of a refused start, each
counted from the step's time. -/
def SendWaitsByRule (l : Limits) (s s' : State) : Prop :=
  ∀ u ∈ s'.tasks, u.sendAt = 0 ∨ (∃ v ∈ s.tasks, v.seq = u.seq ∧ v.sendAt = u.sendAt) ∨
    u.sendAt = s'.now + ladder l u.providerErrors ∨ u.sendAt = s'.now + l.probeInterval

/-- What the sessions core told of an agent changes only by its `facts` event for that agent. -/
def FactsAsTold (s : State) (e : Event) (s' : State) : Prop :=
  ∀ a, (e.kind = EventFacts → e.facts.agent ≠ a) → (s'.sessOf a).facts = (s.sessOf a).facts

/-- `send_not_held_by_other_claim`: after every step an agent that may be sent to and holds a ready
task has a send under way, every task the step took out of the queue had its send begun by the
step's effects, no task waits to be sent but by a rule's time, and no agent's told facts change but
by its sessions core: so a send can be neither held behind another claim nor hidden from these
clauses by parking the task or rewriting the facts. -/
def SendNotHeld (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    (∀ a, Free (f l s e).1 a → ReadyTask (f l s e).1 a → InFlight (f l s e).1 a) ∧
    (∀ u ∈ (f l s e).1.tasks, LeftQueue s u → SendBegun (f l s e).2 u) ∧
    SendWaitsByRule l s (f l s e).1 ∧ FactsAsTold s e (f l s e).1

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

/-- The step's effects `fx` open an obligation of `kind` and `subject`, owed by `owner` under `limit`,
with no `until` of its own. Its episode is the step's next, as `OpensShaped` numbers the Opens. -/
def OpensOne (fx : List Effect) (kind subject owner : String) (limit : Core.Bound) : Prop :=
  ∃ x ∈ opens fx, x.«open».kind = kind ∧ x.«open».subject = subject ∧ x.«open».owner = owner ∧
    x.«open».workLimit = limit ∧ x.«open».«until» = 0

/-- No other agent's task can carry a subject of a task of `ev`'s agent: the subject `agent/task`
names one agent. `subjectOwn_of_named` proves it where every agent is `AgentNamed`;
`subject_collision_breaks_open` is a `task_ready` that opens no record under its agent's bound where
two agents' subjects meet. -/
def SubjectOwn (s : State) (ev : TaskReady) : Prop :=
  ∀ x ∈ s.sessions, x.agent ≠ ev.agent → ∀ id id', deliverSubject x.agent id ≠ deliverSubject ev.agent id'

/-- `a` is an agent key `<issue>/<role>` with no '/' in either part. An issue key holds none:
Dispatch's key validation makes it `PROJECT-number` (`Cores/Workflow/README.md`). A role matches
`[a-z][a-z0-9-]{0,31}` (`packages/daemon/internal/plan/validate.go:49`, the role grammar of
`packages/daemon/internal/claim/token.go:15`). -/
def AgentNamed (a : String) : Prop := ∃ i r, a = i ++ "/" ++ r ∧ '/' ∉ i.toList ∧ '/' ∉ r.toList

/-- `delivery_opens_at_trigger`. The triggering events: a `task_ready` for an agent the sessions
core told of, not blocked and not waiting, holding no task and no obligation of that subject, opens
the task's deliver obligation, owed by the agent's owner, under the deliver bound when the agent's
session is up and the start bound when it is not; a `notice_ready` of a new notice that tells no
obligation opens the notice's obligation, owed by its recipient, under the notice bound; and a
`notice_ready` of a notice the state holds, or of a telling notice, opens no notice obligation, so a
repeated `notice_ready` opens nothing twice. The step's expiry may open obligations of other tasks
before the event's row (a started task owed again), so the trigger's Open need not be the first. -/
def OpensAtTrigger (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    (e.kind = EventTaskReady → (∀ u ∈ s.tasks, u.agent ≠ e.taskReady.agent) →
      (∀ o ∈ s.owed, o.kind = KindDeliver → o.subject ≠ deliverSubject e.taskReady.agent e.taskReady.task) →
      SubjectOwn s e.taskReady →
      (s.sessOf e.taskReady.agent).known = true → (s.sessOf e.taskReady.agent).facts.blocked = "" →
      (s.sessOf e.taskReady.agent).facts.waiting = false → e.taskReady.entry ≤ 0 →
      OpensOne (f l s e).2 KindDeliver (deliverSubject e.taskReady.agent e.taskReady.task)
        (s.sessOf e.taskReady.agent).facts.owner
        (if (s.sessOf e.taskReady.agent).up then Core.DeliverBound else Core.StartBound)) ∧
    (e.kind = EventNoticeReady → e.noticeReady.telling = false →
      (∀ n ∈ s.notices, n.id ≠ e.noticeReady.notice) →
      OpensOne (f l s e).2 KindNotice (Core.deliveryNoticeSubject e.noticeReady.to e.noticeReady.notice)
        e.noticeReady.to Core.NoticeBound) ∧
    (e.kind = EventNoticeReady → (e.noticeReady.telling = true ∨ ∃ n ∈ s.notices, n.id = e.noticeReady.notice) →
      ∀ x ∈ (f l s e).2, x.kind = EffectOpen → x.«open».kind ≠ KindNotice)

/-! ### Every case of a `task_ready`

`OpensAtTrigger` covers a `task_ready` for an agent that holds no task. `TaskReadyCases` states what
the core does with every `task_ready` (doc.go): it ignores a repeated one, an entry of a role it gave
already, news while the agent holds work, and a resend while the agent waits; else it takes the task.
A task it takes supersedes the agent's queued news and earlier entries of the same run and role: their
records pass to it, under their subjects and episodes, and it opens no record of its own. Where none
passes, it opens the task's deliver obligation once the sessions core told of the agent, while the
agent is not blocked and no record of that subject is open. The step's expiry runs before the row: it
drops withdrawn tasks, and it puts a started task whose turn ended owed back in the queue with a new
record (R7), which passes on like any other where the event supersedes that task. So a record the
step opened for a superseded task counts as one the task carried. -/

/-- The entry of `role` that `a`'s session was given last, 0 for none. -/
def State.givenOf (s : State) (a role : String) : Int64 :=
  (((s.sessOf a).entries.find? (·.role == role)).map (·.given)).getD 0

/-- `u` is a task the `task_ready` `ev` supersedes while it waits in the queue: a task of the same
agent that is news only, or an earlier entry of the same run and role. -/
def Supersedes (ev : TaskReady) (u : Task) : Prop :=
  u.agent = ev.agent ∧
    (u.newsOnly = true ∨ (u.run = ev.run ∧ u.role = ev.role ∧ 0 < u.entry ∧ u.entry < ev.entry))

/-- The core ignores `ev` at `s`: the agent holds the task already (a repeated event), its entry of
the role was given already, it is news while the agent holds a task that is not, or it is a resend
while the agent's facts say it waits. -/
def IgnoredReady (s : State) (ev : TaskReady) : Prop :=
  (∃ u ∈ s.tasks, u.agent = ev.agent ∧ u.id = ev.task ∧ u.withdrawn = "") ∨
  (0 < ev.entry ∧ ev.resend = false ∧ ev.entry ≤ s.givenOf ev.agent ev.role) ∨
  (ev.newsOnly = true ∧ ∃ u ∈ s.tasks, u.agent = ev.agent ∧ u.newsOnly = false ∧ u.withdrawn = "") ∨
  (ev.resend = true ∧ (s.sessOf ev.agent).facts.waiting = true)

/-- The core takes `ev` at `s`: the agent holds no task of its id, the entry is new for the role (or
the event is a resend, or names no entry), news comes only while the agent holds nothing but news,
and no resend comes while the agent waits. -/
def TakenReady (s : State) (ev : TaskReady) : Prop :=
  (∀ u ∈ s.tasks, u.agent = ev.agent → u.id ≠ ev.task) ∧
  (ev.entry ≤ 0 ∨ ev.resend = true ∨ s.givenOf ev.agent ev.role < ev.entry) ∧
  (ev.newsOnly = true → ∀ u ∈ s.tasks, u.agent = ev.agent → u.newsOnly = true) ∧
  (ev.resend = true → (s.sessOf ev.agent).facts.waiting = false)

/-- No task `ev` would supersede carries a deliver record. -/
def NoneCarried (s : State) (ev : TaskReady) : Prop :=
  ∀ u ∈ s.tasks, Supersedes ev u → ∀ o ∈ s.owed, o.kind = KindDeliver → o.carrier ≠ deliverSubject u.agent u.id

/-- The step's effects `fx` open a deliver record of `u`'s subject. -/
def OpenedFor (fx : List Effect) (u : Task) : Prop :=
  ∃ y ∈ opens fx, y.«open».kind = KindDeliver ∧ y.«open».subject = deliverSubject u.agent u.id

/-- `u` is a task `ev` supersedes, not withdrawn, that waits in the queue in `s` or for which the
step's effects `fx` open a record. -/
def PassesOver (s : State) (fx : List Effect) (ev : TaskReady) (u : Task) : Prop :=
  u ∈ s.tasks ∧ Supersedes ev u ∧ u.withdrawn = "" ∧ (u.phase = TaskQueued ∨ OpenedFor fx u)

/-- `u` carries in `s` the deliver record of subject `sub` and episode `ep`. -/
def HeldBy (s : State) (u : Task) (sub : String) (ep : Int64) : Prop :=
  ∃ o ∈ s.owed, o.kind = KindDeliver ∧ o.carrier = deliverSubject u.agent u.id ∧ o.subject = sub ∧ o.episode = ep

/-- `u` carries in `s` the deliver record of subject `sub` and episode `ep`, or the step's effects
`fx` open that record for `u`. -/
def CarriedOrOpened (s : State) (fx : List Effect) (u : Task) (sub : String) (ep : Int64) : Prop :=
  HeldBy s u sub ep ∨
    ∃ y ∈ opens fx, y.«open».kind = KindDeliver ∧ y.«open».subject = deliverSubject u.agent u.id ∧
      y.«open».subject = sub ∧ y.«open».episode = ep

/-- A `tick` at `t`: an event no row applies. -/
def tickAt (t : Core.Time) : Event := { (default : Event) with kind := EventTick, «at» := t }

/-- `delivery_task_ready_cases`: an ignored `task_ready` does what a `tick` at its time does, so it
opens nothing. A taken one whose superseded tasks carry no record and had none opened by the step
opens the task's deliver obligation, owed by the agent's owner, under the deliver bound when the
agent's session is up and the start bound when it is not. A taken one keeps each record a
superseded task carried, or had opened by the step, under its subject and episode, carried by the new
task; where that task was not queued or the record was opened by the step, this holds while no other
agent's subject is one of the agent's. And where some superseded task carried a record or had one
opened, the new task carries no record but one the state held or the step opened for a superseded
task. -/
def TaskReadyCases (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s → e.kind = EventTaskReady →
    (IgnoredReady s e.taskReady → f l s e = f l s (tickAt e.«at»)) ∧
    (TakenReady s e.taskReady → NoneCarried s e.taskReady →
      (s.sessOf e.taskReady.agent).known = true → (s.sessOf e.taskReady.agent).facts.blocked = "" →
      (∀ o ∈ s.owed, o.kind = KindDeliver → o.subject ≠ deliverSubject e.taskReady.agent e.taskReady.task) →
      SubjectOwn s e.taskReady →
      (∀ u ∈ s.tasks, Supersedes e.taskReady u → ¬ OpenedFor (f l s e).2 u) →
      OpensOne (f l s e).2 KindDeliver (deliverSubject e.taskReady.agent e.taskReady.task)
        (s.sessOf e.taskReady.agent).facts.owner
        (if (s.sessOf e.taskReady.agent).up then Core.DeliverBound else Core.StartBound)) ∧
    (TakenReady s e.taskReady → ∀ u sub ep, PassesOver s (f l s e).2 e.taskReady u →
      CarriedOrOpened s (f l s e).2 u sub ep →
      ((u.phase = TaskQueued ∧ HeldBy s u sub ep) ∨ SubjectOwn s e.taskReady) →
      ∃ o' ∈ (f l s e).1.owed, o'.kind = KindDeliver ∧ o'.subject = sub ∧ o'.episode = ep ∧
        o'.carrier = deliverSubject e.taskReady.agent e.taskReady.task) ∧
    (TakenReady s e.taskReady →
      (∃ u sub ep, PassesOver s (f l s e).2 e.taskReady u ∧ CarriedOrOpened s (f l s e).2 u sub ep) →
      SubjectOwn s e.taskReady →
      ∀ o' ∈ (f l s e).1.owed, o'.carrier = deliverSubject e.taskReady.agent e.taskReady.task →
        (∃ o ∈ s.owed, o.kind = o'.kind ∧ o.subject = o'.subject ∧ o.episode = o'.episode) ∨
        ∃ u ∈ s.tasks, Supersedes e.taskReady u ∧ ∃ y ∈ opens (f l s e).2, y.«open».kind = o'.kind ∧
          y.«open».subject = deliverSubject u.agent u.id ∧ y.«open».subject = o'.subject ∧
          y.«open».episode = o'.episode)

/-- `delivery_opens_shaped`: every Open the step emits has the shape of `OpenShape`, and the Opens
name the next episodes, one after another from the state's last, so no episode is opened twice. -/
def OpensShaped (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    (∀ x ∈ (f l s e).2, x.kind = EffectOpen → OpenShape x.«open») ∧
    Consecutive s.lastEpisode ((opens (f l s e).2).map (·.«open».episode)) (f l s e).1.lastEpisode

/-! ### Task numbers below `Int64`'s maximum

The copy finds a task by its number (`St.taskBySeq`) where the Go uses the index its agent-and-id
lookup found; the two agree while numbers are distinct. Each task and notice takes `lastSeq + 1`, so
numbers stay distinct while `lastSeq` does not wrap. `SeqRoom` gives a step room below the maximum
for every number it can mint, and `ReachBelow` reaches a state by steps that each had that room
(`Witnesses/SeqWrap.lean` shows the wrong Close a wrap makes). -/

/-- The most numbers one step from `s` mints: one for the event's row, and one for each session in
each round of the dispatch, which runs at most `3·sessions + 3·notices + 2` rounds over at most one
session and one notice more than `s` holds. -/
def mintBound (s : State) : Nat :=
  1 + (3 * (s.sessions.length + 1) + 3 * (s.notices.length + 1) + 2) * (s.sessions.length + 1)

/-- A step from `s` mints every number below `Int64`'s maximum. -/
def SeqRoom (s : State) : Prop := s.lastSeq.toInt + mintBound s ≤ 2 ^ 63 - 1

/-- The states a step reaches from the empty state under `l` by steps that each had `SeqRoom`. -/
inductive ReachBelow (f : StepFn) (l : Limits) : State → Prop
  | init : ReachBelow f l default
  | step {s : State} (e : Event) : ReachBelow f l s → SeqRoom s → ReachBelow f l (f l s e).1

instance (s : State) : Decidable (SeqRoom s) := by unfold SeqRoom; infer_instance

/-- Every state along the events `es` from `s` has `SeqRoom`. -/
def roomAlong (f : StepFn) (l : Limits) : State → List Event → Bool
  | _, [] => true
  | s, e :: es => decide (SeqRoom s) && roomAlong f l (f l s e).1 es

theorem reachBelow_runOf (f : StepFn) (l : Limits) :
    ∀ (es : List Event) (s : State), ReachBelow f l s → roomAlong f l s es = true →
      ReachBelow f l (runOf f l s es)
  | [], _, h, _ => h
  | e :: es, _, h, hr => by
    simp only [roomAlong, Bool.and_eq_true, decide_eq_true_eq] at hr
    exact reachBelow_runOf f l es _ (ReachBelow.step e h hr.1) hr.2

/-- Every task's number is its own and at most `lastSeq`. -/
def SeqsBelow (s : State) : Prop :=
  (s.tasks.map (·.seq)).Nodup ∧ ∀ u ∈ s.tasks, u.seq.toInt ≤ s.lastSeq.toInt

/-! ### Every deliver Open names its task, its owner and its bound -/

/-- `e` changes what the step reads of `a`'s session to open an obligation: `a`'s `up`, `down` or
`facts`. -/
def ChangesSession (e : Event) (a : String) : Prop :=
  (e.kind = EventUp ∧ e.up.agent = a) ∨ (e.kind = EventDown ∧ e.down.agent = a) ∨
    (e.kind = EventFacts ∧ e.facts.agent = a)

/-- The owner and the bound an obligation of `a`'s task opens with, read from session `x`. -/
def openedBy (x : Session) : String × Core.Bound :=
  (x.facts.owner, if x.up then Core.DeliverBound else Core.StartBound)

/-- `delivery_opens_bound` (doc.go): every deliver Open the step emits is the obligation of a task
the core holds before or after the step (subject `<agent>/<task id>`), owed by that agent's owner,
under the deliver bound while the agent's session is up and the start bound while it is not, at
whatever event it opens: a `task_ready`, the agent's first facts or its unblock, a requeue, the
expiry of a started task, or a relaunch record. The session is read after the step; only the agent's
`up`, `down` or `facts` changes it, and an obligation the step's expiry opened before that event reads
it as it was before. -/
def DeliverOpensBound (f : StepFn) : Prop :=
  ∀ l s e, ReachBelow f l s → ∀ x ∈ (f l s e).2, x.kind = EffectOpen → x.«open».kind = KindDeliver →
    ∃ u ∈ s.tasks ++ (f l s e).1.tasks, x.«open».subject = deliverSubject u.agent u.id ∧
      ((x.«open».owner, x.«open».workLimit) = openedBy ((f l s e).1.sessOf u.agent) ∨
        ChangesSession e u.agent ∧ (x.«open».owner, x.«open».workLimit) = openedBy (s.sessOf u.agent))

/-- `delivery_facts_open` (doc.go): "the unblock, and the agent's first facts when they say no block,
open one for each task of the agent that is not withdrawn, not running and carries none". -/
def FactsOpens (f : StepFn) : Prop :=
  ∀ l s e, ReachBelow f l s → e.kind = EventFacts → e.facts.facts.blocked = "" →
    ((s.sessOf e.facts.agent).known = false ∨ (s.sessOf e.facts.agent).facts.blocked ≠ "") →
    ∀ u ∈ s.tasks, u.agent = e.facts.agent → u.withdrawn = "" → u.phase ≠ TaskRunning →
      (∀ o ∈ s.owed, o.kind = KindDeliver →
        o.carrier ≠ deliverSubject u.agent u.id ∧ o.subject ≠ deliverSubject u.agent u.id) →
      ∃ x ∈ (f l s e).2, x.kind = EffectOpen ∧ x.«open».kind = KindDeliver ∧
        x.«open».subject = deliverSubject u.agent u.id

/-! ### A Close at, and only at, a work outcome of the work it names -/

/-- `u` is the task whose turn `e` starts, by what each event names: a `turn_started` names the
agent and the launch of `u`'s open invocation (a replayed one names `u` too); an accepting
`prompt_answer` names the prompt effect `u` waits on; a `prompt_result` of a turn the agent ran names
the agent, `u`, and a send of `u`'s open invocation on its launch. -/
def StartedBy (e : Event) (u : Task) : Prop :=
  (e.kind = EventTurnStarted ∧ u.agent = e.turn.agent ∧ u.inv.id ≠ 0 ∧ u.inv.launch = e.turn.launch ∧
    (e.turn.replay = true → u.id = e.turn.task)) ∨
  (e.kind = EventPromptAnswer ∧ e.promptAnswer.outcome = AnswerAccepted ∧ u.effect = e.promptAnswer.effect) ∨
  (e.kind = EventPromptResult ∧ e.promptResult.agentInvoked = true ∧ u.agent = e.promptResult.agent ∧
    u.id = e.promptResult.task ∧ u.inv.id ≠ 0 ∧ u.inv.launch = e.promptResult.launch ∧
    u.inv.id ≤ e.promptResult.send ∧ e.promptResult.send ≤ u.inv.lastSend)

/-- The deliver obligation `(subject, episode)` is one the core held in `s`, carried by `carrier`, or
one the step's own effects `fx` open for the task whose subject is `carrier` (the step's expiry owes a
started task again, and its row may then end that task's new record). -/
def DeliverHeld (s : State) (fx : List Effect) (subject : String) (episode : Int64) (carrier : String) : Prop :=
  (∃ o ∈ s.owed, o.kind = KindDeliver ∧ o.subject = subject ∧ o.episode = episode ∧ o.carrier = carrier) ∨
  (∃ y ∈ opens fx, y.«open».kind = KindDeliver ∧ y.«open».subject = subject ∧ y.«open».episode = episode ∧
    subject = carrier)

/-- A Close the step from `s` may emit at `e`, among its effects `fx`: of a deliver obligation that a
task whose turn `e` starts carries (a superseded task's record keeps its subject and passes its
carrier on, so the carrier names the task, not the subject); or of a notice obligation `s` held of the
notice whose show `e` reports. The step reports a notice's carriage with `notice_carried`, so it emits
no notice Close. -/
def CloseAt (s : State) (e : Event) (fx : List Effect) (c : Core.Close) : Prop :=
  (c.kind = KindDeliver ∧ c.outcome = "started" ∧
    ∃ u ∈ s.tasks, StartedBy e u ∧ DeliverHeld s fx c.subject c.episode (deliverSubject u.agent u.id)) ∨
  (c.kind = KindNotice ∧ c.outcome = "carried" ∧ e.kind = EventNoticeShown ∧
    ∃ o ∈ s.owed, o.kind = KindNotice ∧ o.subject = c.subject ∧ o.episode = c.episode ∧
      ∃ n ∈ s.notices, n.id = e.noticeShown.notice ∧ n.attempt.recipient = e.noticeShown.agent ∧
        o.subject = Core.deliveryNoticeSubject n.to n.id)

/-- `e` is a work outcome of `u` from `s` (doc.go: "confirm … end every record the task carries"):
a `prompt_result` of a turn the agent ran, for the agent's one task of that id, not withdrawn, of a
send of its open invocation on its launch; the start of a turn, newer than the session saw, on the
session's up launch, of the agent's one task past the queue, which accepted its prompt on that launch
and is neither in doubt nor due back to the queue; or an accepting answer, awaited by the core, to the
prompt of the one task awaiting it, prompting and not in doubt, whose turn's start was seen. -/
def WorkOutcome (s : State) (e : Event) (u : Task) : Prop :=
  (e.kind = EventPromptResult ∧ e.promptResult.agentInvoked = true ∧ u.agent = e.promptResult.agent ∧
    u.id = e.promptResult.task ∧ u.withdrawn = "" ∧ (∀ v ∈ s.tasks, v.agent = u.agent → v.id = u.id → v = u) ∧
    u.inv.id ≠ 0 ∧ u.inv.launch = e.promptResult.launch ∧
    u.inv.id ≤ e.promptResult.send ∧ e.promptResult.send ≤ u.inv.lastSend) ∨
  (e.kind = EventTurnStarted ∧ e.turn.replay = false ∧ u.agent = e.turn.agent ∧
    (s.sessOf u.agent).up = true ∧ (s.sessOf u.agent).launch = e.turn.launch ∧
    obsAfter e.turn.obs (s.sessOf u.agent).seen = true ∧
    u.phase = TaskAccepted ∧ u.inv.accepted = true ∧ u.inv.id ≠ 0 ∧ u.inv.launch = e.turn.launch ∧
    u.doubt = false ∧ isDue u.deadline (max s.now e.«at») = false ∧
    ∀ v ∈ s.tasks, v.agent = u.agent → v.phase ≠ TaskQueued → v = u) ∨
  (e.kind = EventPromptAnswer ∧ e.promptAnswer.outcome = AnswerAccepted ∧ u.effect = e.promptAnswer.effect ∧
    (∃ p ∈ s.pending, p.id = e.promptAnswer.effect) ∧ u.phase = TaskPrompting ∧ u.inv.sawStart = true ∧
    u.doubt = false ∧ ∀ v ∈ s.tasks, v.effect = u.effect → v = u)

/-- `delivery_close_at_outcome`: every Close the step emits ends an obligation the core held at the
work outcome of the work that obligation stands for, and at a work outcome of a task the step closes
every deliver obligation that task carries, as started. -/
def CloseAtOutcome (f : StepFn) : Prop :=
  ∀ l s e, ReachBelow f l s →
    (∀ x ∈ (f l s e).2, x.kind = EffectClose → CloseAt s e (f l s e).2 x.close) ∧
    ∀ u ∈ s.tasks, WorkOutcome s e u → ∀ o ∈ s.owed, o.kind = KindDeliver →
      o.carrier = deliverSubject u.agent u.id →
        ∃ x ∈ (f l s e).2, x.kind = EffectClose ∧ x.close = ⟨o.kind, o.subject, o.episode, "started"⟩

/-! ### A Moot at, and only at, the withdrawing event of the work it names -/

/-- The eight words of `core.Withdrawal`: the only `By` the composed step ends an entry by. -/
def withdrawals : List Core.Withdrawal :=
  [Core.TaskStopped, Core.EntrySuperseded, Core.TaskWithdrawn, Core.NoLongerWanted, Core.Backlog,
   Core.ProjectPause, Core.RunEnd, Core.NothingToTell]

/-- A Moot the step from `s` may emit at `e`, among its effects `fx`, by the word of `core.Withdrawal`
its withdrawing event gives (doc.go): a `task_withdrawn` moots the records the withdrawn task (the
event's agent and id) carries; a `notice_withdrawn` the obligation `s` held of the withdrawn notice; a
block, on the edge from unblocked, the records the agent's tasks carry, by the block's word
(`backlog`, `project_pause`, else `task_stopped`); a render with nothing left to say the records the
rendered task (the task awaiting that render) carries. -/
def MootAt (s : State) (e : Event) (fx : List Effect) (m : Core.Moot) : Prop :=
  (m.kind = KindDeliver ∧ e.kind = EventTaskWithdrawn ∧ m.by_ = Core.TaskWithdrawn ∧
    DeliverHeld s fx m.subject m.episode (deliverSubject e.withdrawn.agent e.withdrawn.id)) ∨
  (m.kind = KindNotice ∧ e.kind = EventNoticeWithdrawn ∧ m.by_ = Core.TaskWithdrawn ∧
    ∃ o ∈ s.owed, o.kind = KindNotice ∧ o.subject = m.subject ∧ o.episode = m.episode ∧
      ∃ n ∈ s.notices, n.id = e.withdrawn.id ∧ o.subject = Core.deliveryNoticeSubject n.to n.id) ∨
  (m.kind = KindDeliver ∧ e.kind = EventFacts ∧ e.facts.facts.blocked ≠ "" ∧
    m.by_ = blockWithdrawal e.facts.facts.blocked ∧
    (s.sessOf e.facts.agent).known = true ∧ (s.sessOf e.facts.agent).facts.blocked = "" ∧
    ∃ u ∈ s.tasks, u.agent = e.facts.agent ∧ DeliverHeld s fx m.subject m.episode (deliverSubject u.agent u.id)) ∨
  (m.kind = KindDeliver ∧ e.kind = EventRendered ∧ e.rendered.nothing = true ∧ m.by_ = Core.NothingToTell ∧
    ∃ u ∈ s.tasks, u.effect = e.rendered.effect ∧ DeliverHeld s fx m.subject m.episode (deliverSubject u.agent u.id))

/-- Every Moot at a withdrawing event names one of the eight words. -/
theorem mootAt_by_mem {s : State} {e : Event} {fx : List Effect} {m : Core.Moot} (h : MootAt s e fx m) :
    m.by_ ∈ withdrawals := by
  rcases h with ⟨-, -, h, -⟩ | ⟨-, -, h, -⟩ | ⟨-, -, -, h, -⟩ | ⟨-, -, -, h, -⟩ <;> rw [h]
  · decide
  · decide
  · unfold blockWithdrawal; split
    · decide
    · split <;> decide
  · decide

/-- The step from `s` at `e` withdraws the obligation `o`, by the word `by_` (doc.go): a
`task_withdrawn` of a task the agent holds (not withdrawn) withdraws the records that task carries; a
`notice_withdrawn` of the one notice of that id the core holds withdraws its obligation; a block, on
the edge from a told and unblocked agent, withdraws the records that the agent's tasks carry (a task
not withdrawn carries it, and no task of another agent has that carrier); a render with nothing left
to say, of the one task awaiting that render (not withdrawn), withdraws the records it carries. -/
def Withdrawing (s : State) (e : Event) (o : Owed) (by_ : Core.Withdrawal) : Prop :=
  (e.kind = EventTaskWithdrawn ∧ o.kind = KindDeliver ∧ by_ = Core.TaskWithdrawn ∧
    o.carrier = deliverSubject e.withdrawn.agent e.withdrawn.id ∧
    ∃ u ∈ s.tasks, u.agent = e.withdrawn.agent ∧ u.id = e.withdrawn.id ∧ u.withdrawn = "") ∨
  (e.kind = EventNoticeWithdrawn ∧ o.kind = KindNotice ∧ by_ = Core.TaskWithdrawn ∧
    ∃ n ∈ s.notices, n.id = e.withdrawn.id ∧ o.subject = Core.deliveryNoticeSubject n.to n.id ∧
      ∀ m ∈ s.notices, m.id = n.id → m = n) ∨
  (e.kind = EventFacts ∧ e.facts.facts.blocked ≠ "" ∧ (s.sessOf e.facts.agent).known = true ∧
    (s.sessOf e.facts.agent).facts.blocked = "" ∧ o.kind = KindDeliver ∧
    by_ = blockWithdrawal e.facts.facts.blocked ∧
    (∃ u ∈ s.tasks, u.agent = e.facts.agent ∧ u.withdrawn = "" ∧ o.carrier = deliverSubject u.agent u.id) ∧
    ∀ v ∈ s.tasks, deliverSubject v.agent v.id = o.carrier → v.agent = e.facts.agent) ∨
  (e.kind = EventRendered ∧ e.rendered.nothing = true ∧ o.kind = KindDeliver ∧ by_ = Core.NothingToTell ∧
    (∃ p ∈ s.pending, p.id = e.rendered.effect) ∧
    ∃ u ∈ s.tasks, u.effect = e.rendered.effect ∧ u.withdrawn = "" ∧ o.carrier = deliverSubject u.agent u.id ∧
      ∀ v ∈ s.tasks, v.effect = u.effect → v = u)

/-- `delivery_moot_at_withdrawing`: every Moot the step emits ends an obligation the core held at
the withdrawing event of the work that obligation stands for, and the step moots every obligation
its event withdraws, by the event's word. -/
def MootAtWithdrawing (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    (∀ x ∈ (f l s e).2, x.kind = EffectMoot → MootAt s e (f l s e).2 x.moot) ∧
    ∀ o ∈ s.owed, ∀ by_, Withdrawing s e o by_ →
      ∃ x ∈ (f l s e).2, x.kind = EffectMoot ∧ x.moot = ⟨o.kind, o.subject, o.episode, by_⟩

/-- The obligation a `notice_carried` `x` ends, by its subject and episode (doc.go): the obligation of
the shown notice `n` the core held, or none (`""` and 0) for a notice that tells no obligation. -/
def CarriedNames (s : State) (n : Notice) (x : NoticeCarried) : Prop :=
  (∃ o ∈ s.owed, o.kind = KindNotice ∧ o.subject = Core.deliveryNoticeSubject n.to n.id ∧
    x.subject = o.subject ∧ x.episode = o.episode) ∨
  ((∀ o ∈ s.owed, o.kind = KindNotice → o.subject ≠ Core.deliveryNoticeSubject n.to n.id) ∧
    x.subject = "" ∧ x.episode = 0)

/-- `delivery_carried_only_at_show`: the step emits `notice_carried` only for a recipient's report
that a turn showed the notice, naming that notice, agent and launch, and the notice's obligation. -/
def CarriedOnlyAtShow (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    ∀ x ∈ (f l s e).2, x.kind = EffectNoticeCarried →
      e.kind = EventNoticeShown ∧ x.noticeCarried.notice = e.noticeShown.notice ∧
        x.noticeCarried.agent = e.noticeShown.agent ∧ x.noticeCarried.launch = e.noticeShown.launch ∧
        ∃ n ∈ s.notices, n.id = e.noticeShown.notice ∧ CarriedNames s n x.noticeCarried

def CarriedMatchesAttempt (f : StepFn) : Prop :=
  ∀ l s e x, x ∈ (f l s e).2 → x.kind = EffectNoticeCarried →
    e.kind = EventNoticeShown ∧
    (∃ n, s.notices.find? (·.id == e.noticeShown.notice) = some n ∧
      n.phase ≠ NoticeWaiting ∧ n.attempt.n = e.noticeShown.attempt ∧
      n.attempt.recipient = e.noticeShown.agent ∧ n.attempt.launch = e.noticeShown.launch) ∧
    x.noticeCarried.notice = e.noticeShown.notice ∧
    x.noticeCarried.agent = e.noticeShown.agent ∧ x.noticeCarried.launch = e.noticeShown.launch ∧
    ∀ n, s.notices.find? (·.id == e.noticeShown.notice) = some n → CarriedNames s n x.noticeCarried

/-- `delivery_show_carries`: a `notice_shown` of the attempt that a notice's recipient was sent,
by that recipient's launch, emits `notice_carried` for it, naming its obligation, whatever phase past
waiting the notice is in (an accepted or a still publishing attempt). -/
def ShowCarries (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s →
    e.kind = EventNoticeShown → ∀ n, s.notices.find? (·.id == e.noticeShown.notice) = some n →
      n.phase ≠ NoticeWaiting → n.attempt.n = e.noticeShown.attempt →
      n.attempt.recipient = e.noticeShown.agent → n.attempt.launch = e.noticeShown.launch →
      ∃ x ∈ (f l s e).2, x.kind = EffectNoticeCarried ∧
        x.noticeCarried.notice = n.id ∧ x.noticeCarried.agent = e.noticeShown.agent ∧
          x.noticeCarried.launch = e.noticeShown.launch ∧ CarriedNames s n x.noticeCarried

/-- `delivery_work_point_keeps`: at a `work_point` the core may send again, but ends no obligation:
the step emits no Close and no Moot, and every obligation the core held, by its kind, subject and
episode, stays held. -/
def WorkPointKeeps (f : StepFn) : Prop :=
  ∀ l s e, Reach f l s → e.kind = EventWorkPoint →
    (∀ x ∈ (f l s e).2, x.kind ≠ EffectClose ∧ x.kind ≠ EffectMoot) ∧
    ∀ o ∈ s.owed, ∃ o' ∈ (f l s e).1.owed, o'.kind = o.kind ∧ o'.subject = o.subject ∧ o'.episode = o.episode

end Delivery
