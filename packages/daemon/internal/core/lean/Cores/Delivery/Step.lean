import Cores.Delivery.Types

/-!
# `Delivery.Step`: the exact copy of `delivery.Step`

A step copies the state, moves `now` to the event's time, expires each deadline that has come,
applies the event, dispatches to a fixpoint, tells the sessions core the work that changed, and
asks for its next alarm. Each function copies the Go function of its name
(`internal/core/delivery/{step,tasks,stream,notices}.go`), and every one is structural, so `decide`
evaluates a concrete sequence.
-/

namespace Delivery

/-! ## Lists in the order the Go keeps them -/

def strLt (a b : String) : Bool := decide (a < b)

/-- Inserts `x` before the first element `lt` does not put before it, as `slices.Insert` at the
index `slices.BinarySearch` gives. -/
def insertBy (lt : α → α → Bool) (x : α) : List α → List α
  | [] => [x]
  | y :: ys => if lt y x then y :: insertBy lt x ys else x :: y :: ys

def modifyFirst (p : α → Bool) (f : α → α) : List α → List α
  | [] => []
  | y :: ys => if p y then f y :: ys else y :: modifyFirst p f ys

def removeFirst (p : α → Bool) : List α → List α
  | [] => []
  | y :: ys => if p y then ys else y :: removeFirst p ys
/-- The first element `p` takes, with its index in the list from `i`. -/
def firstIdx (p : α → Bool) : List α → Nat → Option (Nat × α)
  | [], _ => none
  | y :: ys, i => if p y then some (i, y) else firstIdx p ys (i + 1)

def modifyIdx (i : Nat) (f : α → α) : List α → List α
  | [] => []
  | y :: ys => match i with
    | 0 => f y :: ys
    | n + 1 => y :: modifyIdx n f ys

/-- A string in a sorted list of strings, as `Needs` keeps them. -/
def insertStr (x : String) (xs : List String) : List String := insertBy strLt x xs

/-! ## The effects, each built as the Go builds it -/

def effect (kind : EffectKind) : Effect := { (default : Effect) with kind := kind }

def openEffect (o : Core.Open) : Effect := { effect EffectOpen with «open» := o }
def closeEffect (c : Core.Close) : Effect := { effect EffectClose with close := c }
def mootEffect (m : Core.Moot) : Effect := { effect EffectMoot with moot := m }
def renderEffect (t : TaskInvocation) : Effect := { effect EffectRender with render := t }
def prepareEffect (p : Prepare) : Effect := { effect EffectPrepare with prepare := p }
def promptEffect (p : Prompt) : Effect := { effect EffectPrompt with prompt := p }
def askStateEffect (a : AgentLaunch) : Effect := { effect EffectAskState with askState := a }
def compactEffect (c : Compact) : Effect := { effect EffectCompact with compact := c }
def publishEffect (p : Publish) : Effect := { effect EffectPublish with publish := p }
def taskStartedEffect (t : TaskInvocation) : Effect := { effect EffectTaskStarted with task := t }
def taskEndedEffect (t : TaskEnded) : Effect := { effect EffectTaskEnded with taskEnded := t }
def invalidateEffect (t : TaskInvocation) : Effect := { effect EffectInvalidateWork with task := t }
def noticeCarriedEffect (n : NoticeCarried) : Effect := { effect EffectNoticeCarried with noticeCarried := n }
def needEffect (n : Need) : Effect := { effect EffectNeed with need := n }
def noNeedEffect (n : Need) : Effect := { effect EffectNoNeed with need := n }
def replaceEffect (r : ReplaceAsked) : Effect := { effect EffectReplace with replace := r }
def failEffect (f : Fail) : Effect := { effect EffectFail with fail := f }
def progressEffect (agent : String) : Effect := { effect EffectProgress with agent := agent }
def workEffect (agent : String) (w : Work) : Effect := { effect EffectWork with agent := agent, work := w }
def waitEndedEffect (w : WaitEnded) : Effect := { effect EffectWaitEnded with waitEnded := w }
def alarmEffect (time : Core.Time) : Effect := { effect EffectAlarm with «at» := time }

/-! ## One step under way -/

/-- `stepping`: the state the step writes and the effects it emitted, in order. -/
structure Stepping where
  l : Limits
  s : State
  effects : List Effect
  deriving DecidableEq

abbrev St := Stepping

def St.setState (st : St) (s : State) : St := { st with s := s }
def St.setSessions (st : St) (xs : List Session) : St := st.setState { st.s with sessions := xs }
def St.setTasks (st : St) (us : List Task) : St := st.setState { st.s with tasks := us }
def St.setNotices (st : St) (ns : List Notice) : St := st.setState { st.s with notices := ns }
def St.setOwed (st : St) (os : List Owed) : St := st.setState { st.s with owed := os }
def St.setPending (st : St) (ps : List Pending) : St := st.setState { st.s with pending := ps }

def St.emitId (st : St) (e : Effect) : St × Core.EffectID :=
  let id := st.s.lastEffect + 1
  let st := st.setState { st.s with lastEffect := id }
  ({ st with effects := st.effects ++ [{ e with id := id }] }, id)

def St.emit (st : St) (e : Effect) : St := (st.emitId e).1

/-- `emitAwaited`: an effect whose result comes back as an event naming it stays in `pending`. -/
def St.emitAwaited (st : St) (e : Effect) : St × Core.EffectID :=
  let (st, id) := st.emitId e
  (st.setPending (st.s.pending ++ [⟨id, e.kind, false, false⟩]), id)

/-- `takePending`: removes the effect from `pending` and says whether it was there. -/
def St.takePending (st : St) (id : Core.EffectID) : St × Bool :=
  if st.s.pending.any (·.id == id) then
    (st.setPending (removeFirst (·.id == id) st.s.pending), true)
  else (st, false)

def St.pendingOf (st : St) (id : Core.EffectID) : Option Pending := st.s.pending.find? (·.id == id)

/-- `cancel`: the core no longer wants the effect. One its executor has not begun leaves `pending`
and settles here; a begun one is marked, and its result is applied when it comes. -/
def St.cancel (st : St) (id : Core.EffectID) : St × Bool :=
  match st.pendingOf id with
  | none => (st, true)
  | some p =>
    if p.begun then
      (st.setPending (modifyFirst (·.id == id) (fun q => { q with cancel := true }) st.s.pending), false)
    else (st.setPending (removeFirst (·.id == id) st.s.pending), true)

def St.begin (st : St) (id : Core.EffectID) : St :=
  st.setPending (modifyFirst (·.id == id) (fun p => { p with begun := true }) st.s.pending)

/-! ## Sessions -/

def sessionLt (a b : Session) : Bool := strLt a.agent b.agent

def St.session (st : St) (agent : String) : Option Session := st.s.sessions.find? (·.agent == agent)

/-- `ensureSession`: the agent's session, added unknown and down where there is none. -/
def St.ensureSession (st : St) (agent : String) : St :=
  if (st.session agent).isSome then st else
  let x : Session := { (default : Session) with agent := agent, activity := ActivityUnknown }
  st.setSessions (insertBy sessionLt x st.s.sessions)

def St.onSession (st : St) (agent : String) (f : Session → Session) : St :=
  st.setSessions (modifyFirst (·.agent == agent) f st.s.sessions)

/-- The agent's session, or a down one with nothing known, which no row of the Go reaches. -/
def St.sess (st : St) (agent : String) : Session := (st.session agent).getD (default : Session)

def obsAfter (a b : Obs) : Bool := a.conn > b.conn || (a.conn == b.conn && a.frame > b.frame)

/-- `observe`: records `obs` as the session's newest and says whether it was newer. -/
def St.observe (st : St) (agent : String) (obs : Obs) : St × Bool :=
  if obsAfter obs (st.sess agent).seen then
    (st.onSession agent fun x => { x with seen := obs }, true)
  else (st, false)

/-! ## Tasks -/

def compareTasksLt (a b : Task) : Bool := strLt a.agent b.agent || (a.agent == b.agent && a.seq < b.seq)

def beyondQueued (u : Task) : Bool := u.phase != TaskQueued

/-- `taskOfID`: the first task of `agent` with `id`; a task id is unique per agent only. -/
def St.taskOfID (st : St) (agent id : String) : Option Task :=
  st.s.tasks.find? fun u => u.agent == agent && u.id == id

/-- `taskBySeq`: the task numbered `seq`. Each task's number is its own, so a write by it is the
Go's write at the index its lookup found. -/
def St.taskBySeq (st : St) (seq : Int64) : Option Task := st.s.tasks.find? (·.seq == seq)

def St.taskOf (st : St) (agent : String) (seq : Int64) : Option Task :=
  st.s.tasks.find? fun u => u.agent == agent && u.seq == seq

def St.taskByEffect (st : St) (id : Core.EffectID) : Option Task := st.s.tasks.find? (·.effect == id)

def St.addTask (st : St) (u : Task) : St := st.setTasks (insertBy compareTasksLt u st.s.tasks)

def St.removeTask (st : St) (seq : Int64) : St := st.setTasks (removeFirst (·.seq == seq) st.s.tasks)

def St.onTask (st : St) (seq : Int64) (f : Task → Task) : St :=
  st.setTasks (modifyFirst (·.seq == seq) f st.s.tasks)

/-- `closeInvocation`: every result of the task's open invocation is stale from now on. -/
def closeInvocation (u : Task) : Task := { u with closed := max u.closed u.inv.lastSend, inv := default }

/-- `staleResult`: a result of `send` of `launch` is no result of `u`'s open invocation. -/
def staleResult (u : Task) (launch send : Int64) : Bool :=
  launch != u.inv.launch || u.inv.id == 0 || send < u.inv.id || send > u.inv.lastSend

/-! ## Notices -/

def St.noticeOf (st : St) (id : String) : Option Notice := st.s.notices.find? (·.id == id)

def St.onNotice (st : St) (id : String) (f : Notice → Notice) : St :=
  st.setNotices (modifyFirst (·.id == id) f st.s.notices)

def St.onNoticeIdx (st : St) (i : Nat) (f : Notice → Notice) : St :=
  st.setNotices (modifyIdx i f st.s.notices)

def St.removeNotice (st : St) (id : String) : St := st.setNotices (removeFirst (·.id == id) st.s.notices)

/-! ## What the sessions core told -/

def St.knownFacts (st : St) (agent : String) : Option Facts :=
  match st.session agent with
  | some x => if x.known then some x.facts else none
  | none => none

def St.blockedAgent (st : St) (agent : String) : Bool :=
  match st.knownFacts agent with
  | some f => f.blocked != ""
  | none => false

def St.recipientAgent (st : St) (agent : String) : Bool :=
  match st.knownFacts agent with
  | some f => f.recipient
  | none => false

def St.launchOf (st : St) (agent : String) : Int64 :=
  match st.knownFacts agent with
  | some f => f.launch
  | none => 0

/-- `reachable`: a publish to the agent reaches a session that takes notices now: one the core saw
come up, on the launch its facts name, ready, and not blocked. -/
def St.reachable (st : St) (agent : String) : Bool :=
  match st.session agent with
  | some x => x.known && x.up && x.launch == x.facts.launch && x.facts.ready && x.facts.recipient &&
      x.facts.blocked == ""
  | none => false

def St.needs (st : St) (agent id : String) : Bool := (st.sess agent).needs.contains id

/-- `unneed`: takes back the need the notice's route was told of. -/
def St.unneed (st : St) (n : Notice) : St :=
  if !st.needs n.route n.id then st else
  let st := st.onSession n.route fun x => { x with needs := removeFirst (· == n.id) x.needs }
  st.emit (noNeedEffect ⟨n.route, n.id⟩)

/-- `operator`: the route of a notice for a person, the word the sessions core gives as the owner of
what no agent owns. A notice routed there is never published or needed. -/
def operator : String := "operator"

/-- `controllerKey`: the project's controller; `operator` where no known session says Controller, or
where the controller itself is blocked: a blocked controller takes no notice, so a notice routed to
it would be published and cancelled again in every dispatch round. -/
def St.controllerKey (st : St) : String :=
  match st.s.sessions.find? fun x => x.known && x.facts.controller with
  | some x => if x.facts.blocked != "" then operator else x.agent
  | none => operator

/-- `route`: where a notice to `to` goes: operator for a notice to operator; the controller where
`to` is blocked or unknown; else the first of `to` and its owners that takes notices, else the
controller. -/
def St.route (st : St) (to : String) : String :=
  if to == operator then operator else
  match st.knownFacts to with
  | none => st.controllerKey
  | some f =>
    if f.blocked != "" then st.controllerKey
    else ((to :: f.owners).find? st.recipientAgent).getD st.controllerKey

/-! ## Obligations -/

def owedLt (a b : Owed) : Bool := strLt a.kind b.kind || (a.kind == b.kind && strLt a.subject b.subject)

def St.owedOf (st : St) (kind subject : String) : Option Owed :=
  st.s.owed.find? fun o => o.kind == kind && o.subject == subject

def St.owe (st : St) (o : Owed) : St := st.setOwed (insertBy owedLt o st.s.owed)

/-- `endOwed`: ends each obligation `p` takes, in `owed`'s order, with the effect `mk` makes. -/
def St.endOwed (st : St) (p : Owed → Bool) (mk : Owed → Effect) : St :=
  let st := st.s.owed.foldl (fun st o => if p o then st.emit (mk o) else st) st
  st.setOwed (st.s.owed.filter fun o => !p o)

def closing (outcome : String) (o : Owed) : Effect := closeEffect ⟨o.kind, o.subject, o.episode, outcome⟩

def mooting (by_ : String) (o : Owed) : Effect := mootEffect ⟨o.kind, o.subject, o.episode, by_⟩

/-- `deliverSubject`: the subject of the deliver obligation of `agent`'s task `task`, and the
carrier of each record that task carries. Two agents' tasks may share an id; the agent keeps one
agent's task from ending another's record. -/
def deliverSubject (agent task : String) : String := agent ++ "/" ++ task

def carriedBy (u : Task) (o : Owed) : Bool := o.kind == KindDeliver && o.carrier == deliverSubject u.agent u.id

def St.closeCarried (st : St) (u : Task) (outcome : String) : St := st.endOwed (carriedBy u) (closing outcome)

def St.mootCarried (st : St) (u : Task) (by_ : String) : St := st.endOwed (carriedBy u) (mooting by_)

/-- `carrierTask`: the first task whose deliver subject is `carrier`. -/
def St.carrierTask (st : St) (carrier : String) : Option Task :=
  st.s.tasks.find? fun u => deliverSubject u.agent u.id == carrier

/-- `mootAgent`: moots each deliver obligation a task of the agent carries. -/
def St.mootAgent (st : St) (agent by_ : String) : St :=
  let mine (o : Owed) : Bool := o.kind == KindDeliver &&
    (match st.carrierTask o.carrier with | some u => u.agent == agent | none => false)
  st.endOwed mine (mooting by_)

def St.carries (st : St) (u : Task) : Bool := st.s.owed.any (carriedBy u)

/-- `openDeliver`: the deliver obligation `agent`'s task `id` carries, once the sessions core told
of its agent, unless the agent is blocked or one of that subject is open. The Go reads only the
agent and the id of the task at the index its caller found. -/
def St.openDeliver (st : St) (agent id : String) : St :=
  let x := st.sess agent
  let subject := deliverSubject agent id
  if !x.known || x.facts.blocked != "" || (st.owedOf KindDeliver subject).isSome then st else
  let ep := st.s.lastEpisode + 1
  let st := st.setState { st.s with lastEpisode := ep }
  let limit := if x.up then Core.DeliverBound else Core.StartBound
  let st := st.emit (openEffect ⟨KindDeliver, subject, ep, x.facts.owner, limit, 0⟩)
  st.owe ⟨KindDeliver, subject, ep, subject⟩

def noticeWait (n : Notice) (o : Owed) : Bool :=
  o.kind == KindNotice && o.subject == Core.deliveryNoticeSubject n.to n.id

/-- `addNotice`: owes the notice to `to`, unless one of that id is owed already. A telling notice,
which the composed step made to tell an owner, opens no wait of its own. -/
def St.addNotice (st : St) (id to issue cause : String) (telling : Bool) : St :=
  if (st.noticeOf id).isSome then st else
  let seq := st.s.lastSeq + 1
  let n : Notice := { (default : Notice) with
    id := id, to := to, issue := issue, seq := seq, phase := NoticeWaiting, telling := telling,
    cause := cause }
  let st := st.setState { st.s with lastSeq := seq, notices := st.s.notices ++ [n] }
  if telling then st else
  let ep := st.s.lastEpisode + 1
  let st := st.setState { st.s with lastEpisode := ep }
  let subject := Core.deliveryNoticeSubject to id
  let st := st.emit (openEffect ⟨KindNotice, subject, ep, to, Core.NoticeBound, 0⟩)
  st.owe ⟨KindNotice, subject, ep, ""⟩

/-! ## The tasks' rows -/

def St.given (st : St) (agent role : String) : Int64 :=
  (((st.sess agent).entries.find? (·.role == role)).map (·.given)).getD 0

/-- `entry`: the session's record of the role's entries, added where there is none. -/
def St.entry (st : St) (agent role : String) (f : RoleEntry → RoleEntry) : St :=
  let x := st.sess agent
  if (x.entries.find? (·.role == role)).isSome then
    st.onSession agent fun y => { y with entries := modifyFirst (·.role == role) f y.entries }
  else
    let e := f { role := role, given := 0, served := 0 }
    let lt := fun (p q : RoleEntry) => strLt p.role q.role
    st.onSession agent fun y => { y with entries := insertBy lt e y.entries }

def St.holdsNonNews (st : St) (agent : String) : Bool :=
  st.s.tasks.any fun u => u.agent == agent && !u.newsOnly

/-- `dropWithdrawn`: a task back in the queue and withdrawn goes; nothing sends it again. -/
def St.dropWithdrawn (st : St) (seq : Int64) : St × Bool :=
  match st.taskBySeq seq with
  | some u => if u.phase == TaskQueued && u.withdrawn != "" then (st.removeTask seq, true) else (st, false)
  | none => (st, false)

def St.taskReady (st : St) (ev : TaskReady) : St :=
  if (st.taskOfID ev.agent ev.task).isSome then st else
  let st := st.ensureSession ev.agent
  let waiting := (st.sess ev.agent).facts.waiting
  if (ev.entry > 0 && !ev.resend && ev.entry <= st.given ev.agent ev.role) ||
      (ev.newsOnly && st.holdsNonNews ev.agent) || (ev.resend && waiting) then st else
  let st := if waiting then st.emit (waitEndedEffect ⟨ev.agent, "task", ev.task⟩) else st
  let superseded := st.s.tasks.filter fun u => u.agent == ev.agent && u.phase == TaskQueued &&
    (u.newsOnly || (u.run == ev.run && u.role == ev.role && u.entry > 0 && u.entry < ev.entry))
  let take := fun (acc : St × Bool) (u : Task) =>
    let (st, carried) := acc
    let st := if u.effect != 0 then (st.cancel u.effect).1 else st
    let carried := carried || st.s.owed.any (carriedBy u)
    let moved := st.s.owed.map fun o =>
      if carriedBy u o then { o with carrier := deliverSubject ev.agent ev.task } else o
    ((st.setOwed moved).removeTask u.seq, carried)
  let (st, carried) := superseded.foldl take (st, false)
  let seq := st.s.lastSeq + 1
  let st := st.setState { st.s with lastSeq := seq }
  let u : Task := { (default : Task) with
    id := ev.task, agent := ev.agent, seq := seq, run := ev.run, role := ev.role, entry := ev.entry,
    newsOnly := ev.newsOnly, wait := ev.wait, assignment := ev.assignment, phase := TaskQueued }
  let st := st.addTask u
  let st := if ev.entry > 0 then
      st.entry ev.agent ev.role fun e => { e with given := max e.given ev.entry }
    else st
  if carried then st else st.openDeliver ev.agent ev.task

def St.taskWithdrawn (st : St) (w : Withdrawn) : St :=
  match st.taskOfID w.agent w.id with
  | none => st
  | some u =>
    let st := st.onTask u.seq fun v => { v with withdrawn := Core.TaskWithdrawn }
    let st := st.mootCarried u Core.TaskWithdrawn
    if u.phase == TaskQueued then st.removeTask u.seq
    else if u.phase == TaskRendering || u.phase == TaskPreparing || u.phase == TaskPrompting then
      let (st, settled) := st.cancel u.effect
      if settled then
        let st := st.onTask u.seq fun v => { v with effect := 0, phase := TaskQueued }
        st.removeTask u.seq
      else st
    else st

/-- `confirm`: a turn of the task started for the prompt it was sent, so every wait it carries ends
and the session was told how its last launch ended. The record hears of its first start only. -/
def St.confirm (st : St) (seq : Int64) : St :=
  match st.taskBySeq seq with
  | none => st
  | some u =>
    let st := st.closeCarried u "started"
    let st := st.onSession u.agent fun x => { x with endToTell := "", endOOM := false, abandoned := "" }
    if u.started then st else
    let st := st.onTask seq fun v => { v with started := true }
    let st := st.emit (taskStartedEffect ⟨u.agent, u.id, u.inv.id⟩)
    if u.entry > 0 then st.entry u.agent u.role (fun e => { e with served := max e.served u.entry }) else st

/-- `requeued`: a task that started once and waits again owes a new deliver episode, unless it is
withdrawn or carries an open one. -/
def St.requeued (st : St) (seq : Int64) : St :=
  match st.taskBySeq seq with
  | none => st
  | some u => if !u.started || u.withdrawn != "" || st.carries u then st else st.openDeliver u.agent u.id

/-- `chargePrompt`: a prompt the agent did not take; at the limit its session is replaced, and past
the retire limit the agent fails. -/
def St.chargePrompt (st : St) (agent : String) : St :=
  let x := st.sess agent
  let failures := x.promptFailures + 1
  let st := st.onSession agent fun y => { y with promptFailures := failures }
  if failures < st.l.promptFailureLimit then st else
  let retires := x.promptRetires + 1
  let st := st.onSession agent fun y => { y with promptFailures := 0, promptRetires := retires }
  if retires >= st.l.promptRetireLimit then
    st.emit (failEffect ⟨agent, x.launch, "prompt_retires_exhausted"⟩)
  else st.emit (replaceEffect ⟨agent, x.launch, "now", "its prompts failed"⟩)

def St.rendered (st : St) (ev : Rendered) : St :=
  let (st, took) := st.takePending ev.effect
  if !took then st else
  match st.taskByEffect ev.effect with
  | none => st
  | some u =>
    let st := st.onTask u.seq fun v => { v with effect := 0, phase := TaskQueued }
    if ev.nothing then
      let st := st.onTask u.seq fun v => { v with withdrawn := Core.NothingToTell }
      (st.mootCarried u Core.NothingToTell).removeTask u.seq
    else
      let st := st.onTask u.seq fun v => { v with inv := { v.inv with rendered := true, digest := ev.digest } }
      (st.dropWithdrawn u.seq).1

def St.prepared (st : St) (ev : Prepared) : St :=
  let (st, took) := st.takePending ev.effect
  if !took then st else
  match st.taskByEffect ev.effect with
  | none => st
  | some u =>
    let st := st.onTask u.seq fun v => { v with effect := 0, phase := TaskQueued }
    let (st, newer) := st.observe u.agent ev.obs
    let now := st.s.now
    let st :=
      if ev.outcome == PrepareOK then st.onTask u.seq fun v => { v with inv := { v.inv with prepared := true } }
      else if ev.outcome == PrepareBusy then
        let st := st.onTask u.seq closeInvocation
        if newer then st.onSession u.agent (fun x => { x with activity := ActivityTurn }) else st
      else if ev.outcome == PrepareRefused then
        let st := st.onTask u.seq fun v => { v with sendAt := now + st.l.probeInterval }
        let id := "refused:" ++ deliverSubject u.agent u.id ++ ":" ++ toString u.inv.id
        let cause := "the working copy holds work; its start at the branch was refused"
        if u.inv.refusalTold then st else
        let st := st.addNotice id (st.sess u.agent).facts.owner "" cause false
        st.onTask u.seq fun v => { v with inv := { v.inv with refusalTold := true } }
      else st
    (st.dropWithdrawn u.seq).1

/-- `busy`: the agent answers that it is in a turn of its own, so a turn the task started is not
the task's. -/
def St.busy (st : St) (agent task : String) (newer : Bool) : St :=
  let st := st.onSession agent fun x => { x with turnBy := if x.turnBy == task then "" else x.turnBy }
  if newer then st.onSession agent (fun x => { x with activity := ActivityTurn }) else st

/-- A busy, refused or lost answer to the prompt of `u`: the state, and whether the task went. -/
def St.answerRejected (st : St) (u : Task) (ev : PromptAnswer) (newer : Bool) : St × Bool :=
  if ev.outcome == AnswerBusy then
    let st := st.onTask u.seq fun v => { closeInvocation v with phase := TaskQueued }
    (st.busy u.agent u.id newer, false)
  else if ev.outcome == AnswerRefused then
    let st := st.onTask u.seq fun v => { closeInvocation v with phase := TaskQueued }
    let (st, dropped) := st.dropWithdrawn u.seq
    if dropped then (st, true) else (st.chargePrompt u.agent, false)
  else if ev.outcome == AnswerLost then
    let st := st.onTask u.seq fun v => { v with phase := TaskQueued }
    if newer || ev.obs == (default : Obs) then
      (st.onSession u.agent fun x => { x with activity := ActivityUnknown }, false)
    else (st, false)
  else (st, false)

/-- The answer to the prompt of `u`, once its effect is cleared and its observation read. -/
def St.answerOutcome (st : St) (u : Task) (ev : PromptAnswer) (newer : Bool) : St :=
  let now := st.s.now
  if ev.outcome == AnswerAccepted then
    let st := st.onTask u.seq fun v => { v with inv := { v.inv with accepted := true } }
    if u.phase != TaskPrompting then st
    else if u.inv.sawStart then
      let st := st.onTask u.seq fun v => { v with phase := TaskRunning, deadline := now + st.l.resultBound }
      st.confirm u.seq
    else st.onTask u.seq fun v => { v with phase := TaskAccepted, deadline := now + st.l.turnBound }
  else
    let r := st.answerRejected u ev newer
    if r.2 then r.1 else (r.1.dropWithdrawn u.seq).1

def St.promptAnswer (st : St) (ev : PromptAnswer) : St :=
  let (st, took) := st.takePending ev.effect
  if !took then st else
  match st.taskByEffect ev.effect with
  | none => st
  | some u =>
    let st := st.onTask u.seq fun v => { v with effect := 0 }
    let (st, newer) := st.observe u.agent ev.obs
    st.answerOutcome u ev newer

inductive ErrorClass | clears | fails
  deriving DecidableEq

/-- `classifyError`: whether a provider's error clears by itself or fails every retry of the same
request. -/
def classifyError (status : Int64) (code : String) : ErrorClass :=
  if code == "cyber_policy" || status >= 500 || status == 408 || status == 429 || status == 401 ||
      status == 403 then ErrorClass.clears
  else if status >= 400 && status <= 499 then ErrorClass.fails
  else ErrorClass.clears

inductive ResultClass | ran | busy | noTurn | clears | fails
  deriving DecidableEq

def resultClass (ev : PromptResult) : ResultClass :=
  if !ev.agentInvoked && ev.code == "session_busy" then ResultClass.busy
  else if !ev.agentInvoked then ResultClass.noTurn
  else if !ev.failed then ResultClass.ran
  else match classifyError ev.httpStatus ev.code with
    | ErrorClass.clears => ResultClass.clears
    | ErrorClass.fails => ResultClass.fails

/-- `ladder`: the wait before the `m`-th retry after a provider error. -/
def ladder (l : Limits) (m : Int64) : Core.Time :=
  min (l.providerRetryFirst <<< (min (m - 1) 5)) l.providerRetryMax

/-- A task back in the queue after a result: a withdrawn one goes, any other owes again. -/
def St.requeueOrDrop (st : St) (seq : Int64) : St :=
  let (st, dropped) := st.dropWithdrawn seq
  if dropped then st else st.requeued seq

/-- A result that a turn ran with a provider's error: the task waits out its retry ladder. -/
def St.resultError (st : St) (u : Task) (ev : PromptResult) (cls : ResultClass) (now : Core.Time) : St :=
  match st.taskBySeq u.seq with
  | none => st
  | some v =>
    let errors := v.providerErrors + 1
    let note := ev.code ++ ":" ++ toString ev.httpStatus
    let st := st.onTask v.seq fun w => { closeInvocation w with
      phase := TaskQueued, providerErrors := errors, sendAt := now + ladder st.l errors,
      note := note }
    let st := if cls == ResultClass.fails then
        st.emit (failEffect ⟨v.agent, ev.launch, "provider_error"⟩)
      else st
    st.requeueOrDrop v.seq

/-- The result of the prompt of `u` by its class, once its effect is cleared and its observation
read. -/
def St.resultOutcome (st : St) (u : Task) (ev : PromptResult) (newer : Bool) : St :=
  let now := st.s.now
  match resultClass ev with
  | ResultClass.ran =>
    let st := st.confirm u.seq
    match st.taskBySeq u.seq with
    | none => st
    | some v =>
      let st := st.emit (taskEndedEffect ⟨v.agent, v.id, v.inv.id, ev.completed, v.assignment⟩)
      st.removeTask v.seq
  | ResultClass.busy =>
    let st := st.onTask u.seq fun v => { closeInvocation v with phase := TaskQueued }
    let st := st.busy u.agent u.id newer
    st.requeueOrDrop u.seq
  | ResultClass.noTurn =>
    let st := st.onTask u.seq fun v => { closeInvocation v with phase := TaskQueued }
    let (st, dropped) := st.dropWithdrawn u.seq
    if dropped then st else (st.chargePrompt u.agent).requeueOrDrop u.seq
  | cls => (st.confirm u.seq).resultError u ev cls now

def St.promptResult (st : St) (ev : PromptResult) : St :=
  match st.taskOfID ev.agent ev.task with
  | none => st
  | some u =>
    if staleResult u ev.launch ev.send then st else
    let st := if u.effect != 0 then (st.takePending u.effect).1 else st
    let st := st.onTask u.seq fun v => { v with effect := 0 }
    let st := st.onSession u.agent fun x => { x with turnBy := if x.turnBy == u.id then "" else x.turnBy }
    let (st, newer) :=
      if (st.sess u.agent).launch == ev.launch then st.observe u.agent ev.obs else (st, false)
    st.resultOutcome u ev newer

def St.lateRefusal (st : St) (ev : LateRefusal) : St :=
  match st.taskOfID ev.agent ev.task with
  | none => st
  | some u =>
    if staleResult u ev.launch ev.send ||
        (u.phase != TaskAccepted && u.phase != TaskRunning) then st else
    let (st, newer) :=
      if (st.sess u.agent).launch == ev.launch then st.observe u.agent ev.obs else (st, false)
    let st := st.onTask u.seq fun v => { closeInvocation v with phase := TaskQueued }
    if ev.code == "session_busy" then (st.busy u.agent u.id newer).requeueOrDrop u.seq
    else
      let st := st.onSession u.agent fun x => { x with turnBy := if x.turnBy == u.id then "" else x.turnBy }
      let (st, dropped) := st.dropWithdrawn u.seq
      if dropped then st else (st.chargePrompt u.agent).requeueOrDrop u.seq

def St.turnOutcome (st : St) (ev : TurnOutcome) : St :=
  match st.session ev.agent with
  | none => st
  | some x =>
    if x.launch != ev.launch then st else
    let (st, _) := st.observe ev.agent ev.obs
    if ev.refused && classifyError ev.httpStatus ev.code == ErrorClass.fails then
      st.emit (failEffect ⟨ev.agent, ev.launch, "provider_error"⟩)
    else st

def St.up (st : St) (ev : Up) : St :=
  let st := st.ensureSession ev.agent
  st.onSession ev.agent fun x => { x with
    launch := ev.launch, up := true, activity := ActivityIdle, turnBy := "", turn := 0,
    seen := default, background := false, abandoned := ev.abandoned }

/-- `downNotices`: each attempt to the launch that ended is void, so the notice goes again. -/
def St.downNotices (st : St) (agent : String) (launch : Int64) : St :=
  let one := fun (st : St) (id : String) =>
    match st.noticeOf id with
    | none => st
    | some n =>
      if n.attempt.recipient != agent || n.attempt.launch != launch then st
      else if n.phase == NoticePublishing then
        let (st, settled) := st.cancel n.attempt.effect
        if settled then st.onNotice id (fun m => { m with phase := NoticeWaiting, attempt := default }) else st
      else if n.phase == NoticeAccepted then
        st.onNotice id fun m => { m with phase := NoticeWaiting, attempt := default }
      else st
  (st.s.notices.map (·.id)).foldl one st

def St.down (st : St) (ev : Down) : St :=
  match st.session ev.agent with
  | none => st
  | some x =>
    let st := if x.launch == ev.launch then
        st.onSession ev.agent fun y => { y with up := false, activity := ActivityUnknown, turnBy := "" }
      else st
    let one := fun (st : St) (seq : Int64) =>
      match st.taskBySeq seq with
      | none => st
      | some u =>
        if u.agent != ev.agent then st else
        if u.phase == TaskQueued then
          if u.inv.id != 0 && u.inv.launch == ev.launch then st.onTask seq closeInvocation else st
        else
        let st := if u.phase == TaskRunning && ev.cut then
            let st := st.onTask seq fun v => { v with interrupted := true }
            st.emit (invalidateEffect ⟨u.agent, u.id, u.inv.id⟩)
          else st
        let st := st.onTask seq fun v => { closeInvocation v with phase := TaskQueued, doubt := false, effect := 0 }
        st.requeueOrDrop seq
    let st := (st.s.tasks.map (·.seq)).foldl one st
    -- The record a relaunch is sent depends on this launch having ended, never on its cause: an
    -- idle stop's down carries no cause, and is told as "stopped".
    let cause := if ev.cause == "" then "stopped" else ev.cause
    let st := st.onSession ev.agent fun y => { y with endToTell := cause, endOOM := ev.oom }
    st.downNotices ev.agent ev.launch

/-- `blockWithdrawal`: the word a block moots the agent's deliver obligations by; `task_stopped`
takes every word but the first two. -/
def blockWithdrawal (blocked : String) : Core.Withdrawal :=
  if blocked == BlockedBacklog then Core.Backlog
  else if blocked == BlockedPaused then Core.ProjectPause
  else Core.TaskStopped

/-- `facts`: what the sessions core told. A block ends the agent's deliver waits; the unblock, and
the agent's first facts when it is not blocked, owe again each task still waiting, in new
episodes. -/
def St.facts (st : St) (ev : AgentFacts) : St :=
  let st := st.ensureSession ev.agent
  let known := (st.sess ev.agent).known
  let was := (st.sess ev.agent).facts.blocked
  let st := st.onSession ev.agent fun x => { x with facts := ev.facts, known := true }
  if known && was == "" && ev.facts.blocked != "" then st.mootAgent ev.agent (blockWithdrawal ev.facts.blocked)
  else if (!known || was != "") && ev.facts.blocked == "" then
    let one := fun (st : St) (seq : Int64) =>
      match st.taskBySeq seq with
      | none => st
      | some u =>
        if u.agent == ev.agent && u.withdrawn == "" && u.phase != TaskRunning && !st.carries u then
          st.openDeliver u.agent u.id
        else st
    (st.s.tasks.map (·.seq)).foldl one st
  else st

/-! ## The stream's rows -/

/-- `replayedStart`: the shim's replay of the start of a turn that already ran, answering a resend
from its record. The replayed turn is over, so the result bound runs from it. -/
def St.replayedStart (st : St) (ev : Turn) : St :=
  let (st, newer) := st.observe ev.agent ev.obs
  if !newer then st else
  match st.taskOfID ev.agent ev.task with
  | none => st
  | some u =>
    if u.inv.id == 0 || u.inv.launch != ev.launch ||
        (u.phase != TaskPrompting && u.phase != TaskAccepted && u.phase != TaskRunning) then st else
    let now := st.s.now
    let st := st.onTask u.seq fun v => { v with deadline := now + st.l.resultBound, phase := TaskRunning }
    st.confirm u.seq

def St.turnStarted (st : St) (ev : Turn) : St :=
  match st.session ev.agent with
  | none => st
  | some x =>
    if x.launch != ev.launch then st else
    if ev.replay then st.replayedStart ev else
    if !x.up then st else
    let (st, newer) := st.observe ev.agent ev.obs
    if !newer then st else
    let now := st.s.now
    let st := st.onSession ev.agent fun y => { y with
      turn := y.turn + 1, activity := ActivityTurn, turnAt := now, lastStep := now,
      promptFailures := 0, promptRetires := 0, turnBy := "" }
    let prompted := st.s.tasks.find? fun u => u.agent == ev.agent &&
      (u.phase == TaskPrompting || u.phase == TaskAccepted) && u.inv.id != 0 && u.inv.launch == ev.launch
    match prompted with
    | none => st
    | some u =>
      let st := st.onSession ev.agent fun y => { y with turnBy := u.id }
      if u.inv.accepted then
        let st := st.onTask u.seq fun v => { v with phase := TaskRunning }
        st.confirm u.seq
      else st.onTask u.seq fun v => { v with inv := { v.inv with sawStart := true } }

/-- `carryShown`: carries, in `seq` order, each notice whose attempt a turn of `agent`'s launch
showed; the `turn_ended` of that launch ends its obligation. A carried notice whose publish is still
in flight leaves the publish's result to find no notice, so that result only leaves Pending. -/
def St.carryShown (st : St) (agent : String) (launch : Int64) : St :=
  (st.s.notices.filter fun n =>
    n.attempt.shown && n.attempt.recipient == agent && n.attempt.launch == launch).foldl
    (fun st n =>
      let st := st.unneed n
      let (st, subject, episode) :=
        match st.owedOf KindNotice (Core.deliveryNoticeSubject n.to n.id) with
        | none => (st, "", 0)
        | some o => (st.setOwed (removeFirst (noticeWait n) st.s.owed), o.subject, o.episode)
      let st := st.emit (noticeCarriedEffect ⟨n.id, agent, launch, subject, episode⟩)
      st.removeNotice n.id) st

def St.turnEnded (st : St) (ev : Turn) : St :=
  match st.session ev.agent with
  | none => st
  | some x =>
    if x.launch != ev.launch then st else
    let (st, newer) := st.observe ev.agent ev.obs
    if !newer || ev.replay then st else
    let now := st.s.now
    let st := st.onSession ev.agent fun y => { y with activity := ActivityIdle }
    let st := match st.taskOfID ev.agent x.turnBy with
      | some u =>
        if u.phase == TaskRunning then
          st.onTask u.seq fun v => { v with deadline := now + st.l.resultBound }
        else st
      | none => st
    let st := st.onSession ev.agent fun y => { y with turnBy := "" }
    let st := st.emit (progressEffect ev.agent)
    st.carryShown ev.agent ev.launch

def St.stepSeen (st : St) (ev : Turn) : St :=
  match st.session ev.agent with
  | none => st
  | some x =>
    if x.launch != ev.launch || x.activity != ActivityTurn then st else
    let (st, newer) := st.observe ev.agent ev.obs
    if !newer then st else
    let now := st.s.now
    st.onSession ev.agent fun y => { y with lastStep := now }

def St.connected (st : St) (ev : Connected) : St :=
  match st.session ev.agent with
  | none => st
  | some x =>
    if x.launch != ev.launch || ev.conn <= x.seen.conn then st else
    st.onSession ev.agent fun y => { y with seen := ⟨ev.conn, 0⟩, activity := ActivityUnknown }

def St.agentState (st : St) (ev : AgentState) : St :=
  let (st, took) := st.takePending ev.effect
  if !took then st else
  match st.s.sessions.find? (·.asked == ev.effect) with
  | none => st
  | some x =>
    let st := st.onSession x.agent fun y => { y with asked := 0 }
    let (st, newer) := st.observe x.agent ev.obs
    if newer then
      let a := if ev.streaming then ActivityTurn else ActivityIdle
      st.onSession x.agent fun y => { y with activity := a }
    else st

def St.restart (st : St) : St :=
  let now := st.s.now
  let bound := st.l.resultBound
  let st := st.setSessions (st.s.sessions.map fun x =>
    { x with activity := ActivityUnknown, turnBy := "", seen := default })
  st.setTasks (st.s.tasks.map fun u =>
    if u.phase == TaskAccepted || u.phase == TaskRunning then { u with doubt := true, deadline := now + bound }
    else u)

def St.activityReported (st : St) (ev : Background) : St :=
  match st.session ev.agent with
  | some x => if x.launch == ev.launch then st.onSession ev.agent (fun y => { y with background := ev.running }) else st
  | none => st

/-- `compactAsked`: compacts the conversation of a ready, idle session with no task beyond the
queue. -/
def St.compactAsked (st : St) (ev : CompactAsked) : St :=
  match st.session ev.agent with
  | none => st
  | some x =>
    if !x.facts.ready || !x.up || x.activity != ActivityIdle then st else
    if st.s.tasks.any (fun u => u.agent == ev.agent && u.phase != TaskQueued) then st else
    let (st, id) := st.emitAwaited (compactEffect ⟨ev.agent, x.launch, ev.request⟩)
    st.onSession ev.agent fun y => { y with compact := id, activity := ActivityCompacting }

/-- `compactEnded`: a good compaction is a fresh context, so a task waiting out its provider-error
ladder goes at once. -/
def St.compactEnded (st : St) (id : Core.EffectID) (ok : Bool) : St :=
  let (st, took) := st.takePending id
  if !took then st else
  match st.s.sessions.find? (·.compact == id) with
  | none => st
  | some x =>
    let st := st.onSession x.agent fun y => { y with compact := 0, activity := ActivityIdle }
    if !ok then st else
    st.setTasks (st.s.tasks.map fun u =>
      if u.agent == x.agent && u.phase == TaskQueued then { u with sendAt := 0, providerErrors := 0 } else u)

/-! ## The notices' rows -/

def St.noticeWithdrawn (st : St) (w : Withdrawn) : St :=
  match st.noticeOf w.id with
  | none => st
  | some n =>
    let st := st.unneed n
    let st := st.endOwed (noticeWait n) (mooting Core.TaskWithdrawn)
    let st := if n.phase == NoticePublishing then (st.cancel n.attempt.effect).1 else st
    st.removeNotice n.id

def St.published (st : St) (ev : Published) : St :=
  let (st, took) := st.takePending ev.effect
  if !took then st else
  match st.s.notices.find? (·.attempt.effect == ev.effect) with
  | none => st
  | some n =>
    let now := st.s.now
    if ev.outcome == PublishAccepted then
      st.onNotice n.id fun m => { m with
        phase := NoticeAccepted, attempt := { m.attempt with effect := 0, acceptedAt := now } }
    else
      st.onNotice n.id fun m => { m with
        phase := NoticeWaiting, attempt := default, retryAt := now + st.l.publishRetry }

/-- `noticeShown`: the recipient's report that a turn of its launch showed the attempt: it records
the show, and only the `turn_ended` of that launch carries the notice (`carryShown`). It may come
before the publish's result. -/
def St.noticeShown (st : St) (ev : NoticeShown) : St :=
  match st.noticeOf ev.notice with
  | none => st
  | some n =>
    if n.phase == NoticeWaiting || n.attempt.n != ev.attempt || n.attempt.recipient != ev.agent ||
        n.attempt.launch != ev.launch then st else
    st.onNotice n.id fun m => { m with attempt := { m.attempt with shown := true } }

/-- `workPoint`: a deliver obligation's carrier that was accepted and never started is sent again
in the same invocation, and a notice waiting out a failed publish goes at once. It ends no
obligation. -/
def St.workPoint (st : St) (ev : WorkPoint) : St :=
  match st.owedOf ev.kind ev.subject with
  | none => st
  | some o =>
    if o.episode != ev.episode then st else
    if ev.kind == KindDeliver then
      match st.carrierTask o.carrier with
      | none => st
      | some u =>
        if (u.phase == TaskAccepted || u.phase == TaskRunning) && !u.started then
          st.onTask u.seq fun v => { v with phase := TaskQueued, doubt := false }
        else st
    else if ev.kind == KindNotice then
      match firstIdx (fun n => Core.deliveryNoticeSubject n.to n.id == ev.subject) st.s.notices 0 with
      | none => st
      | some (i, n) =>
        if n.phase == NoticeWaiting && n.retryAt > st.s.now then
          st.onNoticeIdx i fun m => { m with retryAt := 0 }
        else st
    else st

def St.apply (st : St) (e : Event) : St :=
  if e.kind == EventTaskReady then st.taskReady e.taskReady
  else if e.kind == EventTaskWithdrawn then st.taskWithdrawn e.withdrawn
  else if e.kind == EventNoticeReady then
    let n := e.noticeReady
    st.addNotice n.notice n.to n.issue n.cause n.telling
  else if e.kind == EventNoticeWithdrawn then st.noticeWithdrawn e.withdrawn
  else if e.kind == EventCompactAsked then st.compactAsked e.compactAsked
  else if e.kind == EventBegin then st.begin e.effect
  else if e.kind == EventWorkPoint then st.workPoint e.workPoint
  else if e.kind == EventConnected then st.connected e.connected
  else if e.kind == EventTurnStarted then st.turnStarted e.turn
  else if e.kind == EventTurnEnded then st.turnEnded e.turn
  else if e.kind == EventStepSeen then st.stepSeen e.turn
  else if e.kind == EventActivityReported then st.activityReported e.background
  else if e.kind == EventPromptResult then st.promptResult e.promptResult
  else if e.kind == EventLateRefusal then st.lateRefusal e.lateRefusal
  else if e.kind == EventTurnOutcome then st.turnOutcome e.turnOutcome
  else if e.kind == EventNoticeShown then st.noticeShown e.noticeShown
  else if e.kind == EventRendered then st.rendered e.rendered
  else if e.kind == EventPrepared then st.prepared e.prepared
  else if e.kind == EventPromptAnswer then st.promptAnswer e.promptAnswer
  else if e.kind == EventAgentState then st.agentState e.agentState
  else if e.kind == EventPublished then st.published e.published
  else if e.kind == EventCompactEnded then st.compactEnded e.effect e.compactOK
  else if e.kind == EventUp then st.up e.up
  else if e.kind == EventDown then st.down e.down
  else if e.kind == EventFacts then st.facts e.facts
  else if e.kind == EventRestart then st.restart
  else st

/-! ## Expirations -/

/-- The orders of the expiry table. -/
def expireNoTurn : Int64 := 6
def expireNoResult : Int64 := 7
def expireDoubt : Int64 := 8
def expireStall : Int64 := 10
def expireControllerTurn : Int64 := 11

def isDue (d now : Core.Time) : Bool := d != 0 && now >= d

/-- `due`: one deadline that has come, with its order and its row's key. -/
structure Due where
  time : Core.Time
  order : Int64
  agent : String
  seq : Int64
  deriving DecidableEq

def dueLt (a b : Due) : Bool :=
  a.time < b.time || (a.time == b.time && (a.order < b.order ||
    (a.order == b.order && (strLt a.agent b.agent || (a.agent == b.agent && a.seq < b.seq)))))

/-- `stallBound`: how long a turn of the role may go with no step; 0 for no bound. -/
def stallBound (l : Limits) (role : String) : Core.Time :=
  ((l.stallBounds.find? (·.role == role)).map (·.bound)).getD 0

/-- `sessionDeadline`: the session's deadline of the order; 0 where its bound is off. -/
def sessionDeadline (l : Limits) (x : Session) (order : Int64) : Core.Time :=
  if order == expireStall then
    let b := stallBound l x.facts.role
    if b > 0 then x.lastStep + b else 0
  else if x.facts.controller && l.controllerTurnBound > 0 then x.turnAt + l.controllerTurnBound
  else 0

/-- `expiring`: the row still has that deadline due and meets its order's condition. -/
def St.expiring (st : St) (d : Due) : Bool :=
  if d.order == expireStall || d.order == expireControllerTurn then
    match st.session d.agent with
    | none => false
    | some x =>
      let bound := sessionDeadline st.l x d.order
      if bound != d.time || !isDue bound st.s.now || x.activity != ActivityTurn then false
      else d.order == expireControllerTurn || !x.facts.frozen
  else
    match st.taskOf d.agent d.seq with
    | none => false
    | some u =>
      if u.deadline != d.time || !isDue u.deadline st.s.now then false
      else if d.order == expireNoTurn then u.phase == TaskAccepted && !u.doubt
      else if d.order == expireNoResult then
        u.phase == TaskRunning && !u.doubt && (st.sess u.agent).activity != ActivityTurn
      else if d.order == expireDoubt then u.doubt
      else false

/-- One deadline that has come: the session's bound asks for a replacement, and a task's returns it
to the queue. -/
def St.expireOne (st : St) (d : Due) : St :=
  if !st.expiring d then st else
  if d.order == expireStall || d.order == expireControllerTurn then
    let x := st.sess d.agent
    let now := st.s.now
    let st := if d.order == expireStall then st.onSession d.agent (fun y => { y with lastStep := now })
      else st.onSession d.agent (fun y => { y with turnAt := now })
    let reason := if d.order == expireStall then "its turn showed no step"
      else "its turn stayed open past its bound"
    st.emit (replaceEffect ⟨x.agent, x.launch, "now", reason⟩)
  else
    match st.taskOf d.agent d.seq with
    | none => st
    | some u =>
      if d.order == expireNoTurn then
        let st := st.onTask u.seq fun v => { v with phase := TaskQueued }
        let (st, dropped) := st.dropWithdrawn u.seq
        if dropped then st else st.chargePrompt u.agent
      else if d.order == expireNoResult then
        -- The worker's turn ended with the task still owed: it is owed again (R7), so the deliver
        -- obligation opens, as a session's down opens it (`requeued`).
        let st := st.onTask u.seq fun v => { v with phase := TaskQueued }
        st.requeueOrDrop u.seq
      else
        let st := st.onTask u.seq fun v => { v with doubt := false, phase := TaskQueued }
        st.requeueOrDrop u.seq

/-- `expire`: each deadline that has come, in ascending (time, order, key), each handler reading
its row again. -/
def St.expire (st : St) : St :=
  let taskDue := fun (u : Task) => [expireNoTurn, expireNoResult, expireDoubt].filterMap fun order =>
    let d : Due := ⟨u.deadline, order, u.agent, u.seq⟩
    if st.expiring d then some d else none
  let sessionDue := fun (x : Session) => [expireStall, expireControllerTurn].filterMap fun order =>
    let d : Due := ⟨sessionDeadline st.l x order, order, x.agent, 0⟩
    if st.expiring d then some d else none
  let dues := st.s.tasks.flatMap taskDue ++ st.s.sessions.flatMap sessionDue
  let sorted := dues.foldl (fun acc d => insertBy dueLt d acc) []
  sorted.foldl St.expireOne st

/-! ## Dispatch -/

/-- `ask`: asks a ready session the core lost track of whether it is in a turn. -/
def St.ask (st : St) (agent : String) : St × Bool :=
  let x := st.sess agent
  if !x.up || x.activity != ActivityUnknown || x.asked != 0 || !x.facts.ready then (st, false) else
  let (st, id) := st.emitAwaited (askStateEffect ⟨agent, x.launch⟩)
  (st.onSession agent fun y => { y with asked := id }, true)

/-- `relaunchRecord`: a worker whose last session ended holding nothing gets the record's task,
which tells its new session how the last one ended. -/
def St.relaunchRecord (st : St) (agent : String) : St × Bool :=
  let x := st.sess agent
  if !x.up || x.endToTell == "" || x.facts.controller then (st, false) else
  if st.s.tasks.any (·.agent == agent) then (st, false) else
  let id := "relaunch:" ++ agent ++ ":" ++ toString x.launch
  let seq := st.s.lastSeq + 1
  let st := st.setState { st.s with lastSeq := seq }
  let u : Task := { (default : Task) with id := id, agent := agent, seq := seq, phase := TaskQueued }
  let st := st.addTask u
  (st.openDeliver agent id, true)


/-- `send`: the next step of the session's lowest queued task, when the session may be sent to. The
task is the one at the index the Go's loop finds (`ui`), so a task of another agent that carries
the same id is never the one written. -/
def St.send (st : St) (agent : String) : St × Bool :=
  let x := st.sess agent
  if !x.facts.sendable || !x.up || x.launch != x.facts.launch || x.activity != ActivityIdle then (st, false) else
  let mine := st.s.tasks.filter (·.agent == agent)
  if mine.any beyondQueued then (st, false) else
  let due := fun (u : Task) => u.agent == agent && u.withdrawn == "" && (u.sendAt == 0 || u.sendAt <= st.s.now)
  match firstIdx due st.s.tasks 0 with
  | none => (st, false)
  | some (i, u0) =>
    let u := if u0.inv.id == 0 then
        { u0 with inv := { (default : Invocation) with id := u0.sends + 1, lastSend := u0.sends, launch := x.launch } }
      else u0
    let write := fun (st : St) (v : Task) => st.setTasks (modifyIdx i (fun _ => v) st.s.tasks)
    if !u.inv.rendered then
      let (st, id) := st.emitAwaited (renderEffect ⟨u.agent, u.id, u.inv.id⟩)
      (write st { u with effect := id, phase := TaskRendering }, true)
    else if (u.assignment.startAt || u.assignment.adopts) && !u.inv.prepared then
      let (st, id) := st.emitAwaited (prepareEffect ⟨u.agent, x.launch, u.id, u.inv.id⟩)
      (write st { u with effect := id, phase := TaskPreparing }, true)
    else
      let sends := u.sends + 1
      let p : Prompt := ⟨u.agent, x.launch, u.id, u.inv.id, sends, u.inv.digest, u.interrupted, u.note,
        x.endToTell, x.endOOM, x.abandoned⟩
      let (st, id) := st.emitAwaited (promptEffect p)
      let v : Task := { u with
        sends := sends, inv := { u.inv with lastSend := sends }, effect := id,
        phase := TaskPrompting, doubt := false }
      (write st v, true)

/-- The attempt of a publishing notice whose recipient no longer takes it. -/
def St.voidPublishing (st : St) (i : Nat) (n : Notice) : St × Bool :=
  let r := n.attempt.recipient
  if !st.blockedAgent r && st.recipientAgent r then (st, false) else
  match st.pendingOf n.attempt.effect with
  | some p => if p.cancel then (st, false) else
    let (st, settled) := st.cancel n.attempt.effect
    (if settled then st.onNoticeIdx i (fun m => { m with phase := NoticeWaiting, attempt := default }) else st, true)
  | none =>
    let (st, settled) := st.cancel n.attempt.effect
    (if settled then st.onNoticeIdx i (fun m => { m with phase := NoticeWaiting, attempt := default }) else st, true)

/-- The first part of `dispatchNotice`: a waiting notice takes its route again, and the need its
old route was told of is taken back. -/
def St.noticeRoute (st : St) (i : Nat) (n0 : Notice) : St × Bool :=
  if n0.phase == NoticeWaiting then
    let r := st.route n0.to
    if r != n0.route then ((st.unneed n0).onNoticeIdx i fun m => { m with route := r }, true)
    else (st, false)
  else (st, false)

/-- The second part of `dispatchNotice`: the attempt of the notice at `i` whose recipient no longer
takes it is void. -/
def St.noticeVoid (st : St) (i : Nat) : St × Bool :=
  match st.s.notices[i]? with
  | none => (st, false)
  | some n1 =>
    if n1.phase == NoticePublishing then st.voidPublishing i n1
    else if n1.phase == NoticeAccepted then
      let r := n1.attempt.recipient
      if st.blockedAgent r || !st.recipientAgent r || st.launchOf r != n1.attempt.launch then
        (st.onNoticeIdx i (fun m => { m with phase := NoticeWaiting, attempt := default }), true)
      else (st, false)
    else (st, false)

/-- The third part of `dispatchNotice`: a waiting notice first of its route, past its retry time,
is published to a session that takes notices, or the sessions core is told its route's session is
needed. -/
def St.noticeSend (st : St) (i : Nat) : St × Bool :=
  match st.s.notices[i]? with
  | none => (st, false)
  | some n =>
    if n.phase != NoticeWaiting || n.route == operator then (st, false) else
    let earlier := (st.s.notices.take i).any fun m =>
      m.route == n.route && (m.phase == NoticeWaiting || m.phase == NoticePublishing)
    if earlier then (st, false) else
    if n.retryAt != 0 && n.retryAt > st.s.now then (st, false) else
    if st.reachable n.route then
      let attempts := n.attempts + 1
      let launch := st.launchOf n.route
      let (st, eff) := st.emitAwaited (publishEffect ⟨n.id, attempts, n.route, launch, n.telling, n.cause⟩)
      let set := fun (m : Notice) => { m with
        attempts := attempts, phase := NoticePublishing,
        attempt := ⟨attempts, n.route, launch, eff, 0, false⟩ }
      (st.onNoticeIdx i set, true)
    else if st.recipientAgent n.route && !st.needs n.route n.id then
      let st := st.onSession n.route fun x => { x with needs := insertStr n.id x.needs }
      (st.emit (needEffect ⟨n.route, n.id⟩), true)
    else (st, false)

/-- `dispatchNotice`: the next step of the notice at `i`: its route, the attempt its recipient no
longer takes, its publish, or the need of its route's session. The Go writes the three parts in one
function, each reading the notice at `i` again; it changed something when any part did. -/
def St.dispatchNotice (st : St) (i : Nat) : St × Bool :=
  match st.s.notices[i]? with
  | none => (st, false)
  | some n0 =>
    let r1 := st.noticeRoute i n0
    let r2 := r1.1.noticeVoid i
    let r3 := r2.1.noticeSend i
    (r3.1, r1.2 || r2.2 || r3.2)

def St.roundSessions (st : St) (changed : Bool) : St × Bool :=
  let one := fun (acc : St × Bool) (agent : String) =>
    let (st, changed) := acc
    let (st, a) := st.ask agent
    let (st, r) := st.relaunchRecord agent
    let (st, s) := st.send agent
    (st, changed || a || r || s)
  (st.s.sessions.map (·.agent)).foldl one (st, changed)

def St.roundNotices (st : St) (changed : Bool) : St × Bool :=
  let one := fun (acc : St × Bool) (i : Nat) =>
    let (st, changed) := acc
    let (st, c) := st.dispatchNotice i
    (st, changed || c)
  (List.range st.s.notices.length).foldl one (st, changed)

def St.round (st : St) : St × Bool :=
  let (st, changed) := st.roundSessions false
  st.roundNotices changed

/-- `dispatch`: rounds until one changes nothing, at most a bound the moves of a round never
reach. -/
def dispatchN : Nat → St → St
  | 0, st => st
  | n + 1, st =>
    let (st, changed) := st.round
    if changed then dispatchN n st else st

def St.dispatch (st : St) : St :=
  dispatchN (3 * st.s.sessions.length + 3 * st.s.notices.length + 2) st

/-! ## Work and the alarm -/

/-- `workOf`: what the sessions core is told of the session's agent. -/
def St.workOf (st : St) (x : Session) : Work :=
  let mine := st.s.tasks.filter (·.agent == x.agent)
  let busy := x.activity == ActivityUnknown || x.activity == ActivityTurn ||
    x.activity == ActivityCompacting || mine.any beyondQueued
  let owes := x.activity == ActivityTurn || mine.any (·.withdrawn == "")
  let queued := mine.any fun u => u.withdrawn == "" && u.phase == TaskQueued &&
    (u.sendAt == 0 || u.sendAt <= st.s.now)
  let inFlight := x.compact != 0 || mine.any (·.effect != 0)
  { busy := busy, owes := owes, queued := queued, quiet := !busy && !x.background && !inFlight }

/-- `tellWork`: each agent's work that changed since the sessions core was last told. -/
def St.tellWork (st : St) : St :=
  let one := fun (st : St) (agent : String) =>
    let x := st.sess agent
    let w := st.workOf x
    if w == x.told then st else
    let st := st.emit (workEffect agent w)
    st.onSession agent fun y => { y with told := w }
  (st.s.sessions.map (·.agent)).foldl one st

def consider (now next t : Core.Time) : Core.Time :=
  if t > now && (next == 0 || t < next) then t else next

/-- `updateAlarm`: the least deadline of the state after `now`, 0 for none, when it changed. -/
def St.updateAlarm (st : St) : St :=
  let now := st.s.now
  let next := st.s.tasks.foldl (fun next u =>
    let next := consider now next u.deadline
    if u.phase == TaskQueued then consider now next u.sendAt else next) 0
  let next := st.s.notices.foldl (fun next n => consider now next n.retryAt) next
  let next := st.s.sessions.foldl (fun next x =>
    if x.activity != ActivityTurn then next else
    let next := consider now next (sessionDeadline st.l x expireStall)
    consider now next (sessionDeadline st.l x expireControllerTurn)) next
  if next == st.s.alarm then st else
  let st := st.setState { st.s with alarm := next }
  st.emit (alarmEffect next)

/-! ## The step -/

/-- `Step`: one event applied to the delivery state. -/
def step (l : Limits) (s : State) (e : Event) : State × List Effect :=
  let st : St := ⟨l, { s with now := max s.now e.at }, []⟩
  let st := st.expire
  let st := st.apply e
  let st := st.dispatch
  let st := st.tellWork
  let st := st.updateAlarm
  (st.s, st.effects)

/-- The state after each event of a sequence, from `s`. -/
def run (l : Limits) (s : State) : List Event → State
  | [] => s
  | e :: es => run l (step l s e).1 es

end Delivery
