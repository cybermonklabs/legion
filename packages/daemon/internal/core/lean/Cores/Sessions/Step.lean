import Cores.Sessions.Types

/-!
# `Sessions.Step`: the copy of `sessions.Step`

`step l s e` is the next state and the effects of `internal/core/sessions`' `Step`. Each Go function
has the Lean function of the same name. Go reaches a row by its index, found by binary search over a
list sorted by key; the copy reaches it by its key, the first row whose key matches: the two agree
on every state whose lists are sorted by key with no key twice, which is every state a step returns.
The copy is written by structural recursion over lists and a count of rounds, so `decide` evaluates
a concrete sequence.
-/

namespace Sessions

/-! ## Lists -/

/-- `x` placed before the first element that does not sort before it, as Go's binary search and
insert place it in a sorted list. -/
def insertBy (lt : α → α → Bool) (x : α) : List α → List α
  | [] => [x]
  | y :: ys => if lt y x then y :: insertBy lt x ys else x :: y :: ys

/-- A stable insertion sort: of two equal elements, the earlier stays first. -/
def sortBy (lt : α → α → Bool) : List α → List α
  | [] => []
  | x :: xs => insertBy lt x (sortBy lt xs)

/-- Go's `put`: `x` in the place its key sorts to, replacing the element of the same key. -/
def putBy (key : α → String) (x : α) (xs : List α) : List α :=
  if xs.any (key · == key x) then xs.map fun y => if key y == key x then x else y
  else insertBy (fun a b => decide (key a < key b)) x xs

def compactAfter (eq : α → α → Bool) (last : α) : List α → List α
  | [] => []
  | y :: ys => if eq last y then compactAfter eq last ys else y :: compactAfter eq y ys

/-- `slices.CompactFunc` for an equivalence `eq`: each run of equal elements kept as its first. -/
def compactBy (eq : α → α → Bool) : List α → List α
  | [] => []
  | x :: xs => x :: compactAfter eq x xs

/-- Go's `x << k` for `0 ≤ k`: a shift by 64 or more is 0, where `Int64`'s `<<<` takes `k mod 64`. -/
def shl (x k : Int64) : Int64 := if k >= 64 then 0 else x <<< k

/-- `shift`: `min(k, limit)`, never below 0. -/
def shift (k limit : Int64) : Int64 := max (min k limit) 0

/-! ## A step under way: the state it writes and the effects it has emitted -/

structure Ctx where
  l : Limits
  s : State
  out : List Effect := []

def awaitsResult (k : EffectKind) : Bool :=
  [EffectStartSession, EffectStopSession, EffectFreezePod, EffectThawPod, EffectSaveWork, EffectReleasePod,
    EffectRestoreWork, EffectDropSaved].contains k

/-- `emit`: the effect with the next id, kept in `Pending` when its result comes back. -/
def Ctx.emit (c : Ctx) (e : Effect) : Ctx × Core.EffectID :=
  let id := c.s.lastEffect + 1
  let e := { e with id }
  let pending := if awaitsResult e.kind then c.s.pending ++ [{ id, kind := e.kind }] else c.s.pending
  ({ c with s := { c.s with lastEffect := id, pending }, out := c.out ++ [e] }, id)

def Ctx.emit_ (c : Ctx) (e : Effect) : Ctx := (c.emit e).1

def Ctx.isDue (c : Ctx) (t : Core.Time) : Bool := t != 0 && c.s.now >= t

def Ctx.setS (c : Ctx) (s : State) : Ctx := { c with s }

/-! ## Rows by key -/

def State.agent? (s : State) (k : String) : Option Agent := s.agents.find? (·.key == k)
def State.issue? (s : State) (k : String) : Option Issue := s.issues.find? (·.key == k)

def Ctx.modAgent (c : Ctx) (k : String) (f : Agent → Agent) : Ctx :=
  c.setS { c.s with agents := c.s.agents.map fun a => if a.key == k then f a else a }

def Ctx.modIssue (c : Ctx) (k : String) (f : Issue → Issue) : Ctx :=
  c.setS { c.s with issues := c.s.issues.map fun i => if i.key == k then f i else i }

def Ctx.modOp (c : Ctx) (k : String) (f : Op → Op) : Ctx := c.modIssue k fun i => { i with op := f i.op }

/-! ## Predicates (`facts.go`) -/

def ownerOperator : String := "operator"

/-- `issueOf`: the agent's issue, the zero issue for the controller or an issue with no facts. -/
def State.issueOf (s : State) (a : Agent) : Issue := if a.issue == "" then {} else (s.issue? a.issue).getD {}

/-- `controller`: the first agent, in key order, with no issue. -/
def State.controller (s : State) : String := ((s.agents.find? (·.issue == "")).map (·.key)).getD ""

def starting (p : Proc) : Bool := p == ProcLaunching || p == ProcBooting || p == ProcRegistered

def live (p : Proc) : Bool := starting p || p == ProcReady

def State.blocked (s : State) (a : Agent) : String :=
  if a.issue == "" then ""
  else if (s.issueOf a).status == Backlog then BlockedBacklog
  else if s.paused then BlockedPaused
  else if a.taskStopped then BlockedTaskStopped
  else ""

def State.recipient (s : State) (a : Agent) : Bool :=
  if a.proc == ProcFailed || s.blocked a != "" then false
  else
    let i := s.issueOf a
    a.issue == "" || (i.status == Workflow && i.admission != 0 && i.op.kind != OpPark)

/-- `eligible`: whether `w` wants a session of `a` now. A desired session is the agent of an open
step, the retro, the merger, the production check or a notice's recipient (R9), so a want of reason
architect is none of them; a stopped task wants no agent (v51 R42); and an issue's agent is wanted
only while its issue is in the workflow, where the retro and the production check run too. -/
def State.eligible (s : State) (w : Want) (a : Agent) : Bool :=
  let i := s.issueOf a
  if w.reason == ReasonController then a.issue == ""
  else if w.reason == ReasonStep || w.reason == ReasonMerger then
    i.status == Workflow && i.admission != 0 && !s.paused && !a.taskStopped
  else if w.reason == ReasonRetro || w.reason == ReasonCheck then
    i.status == Workflow && !s.paused && !a.taskStopped
  else if w.reason == ReasonNotice then s.recipient a
  else false

def State.wanted (s : State) (a : Agent) : Bool := a.wants.any (s.eligible · a)

def State.workWanted (s : State) (a : Agent) : Bool := a.wants.any fun w => w.reason != ReasonNotice && s.eligible w a

def assigned (a : Agent) : Bool := a.wants.any (·.reason != ReasonNotice)

def State.held (s : State) (a : Agent) : Bool :=
  let op := (s.issueOf a).op
  a.issue != "" && op.kind != OpNone && op.phase != PhaseDropping

def State.frozenAgent (s : State) (a : Agent) : Bool := a.issue != "" && (s.issueOf a).op.frozen

def State.gated (s : State) (a : Agent) : Bool := a.issue != "" && (s.issueOf a).pod != ""

def State.wantHead (s : State) (a : Agent) : String :=
  ((a.wants.find? fun w => w.head != "" && s.eligible w a).map (·.head)).getD ""

def State.wantPlanAgent (s : State) (a : Agent) : String :=
  ((a.wants.find? fun w => w.planAgent != "" && s.eligible w a).map (·.planAgent)).getD ""

def stalePlugin (l : Limits) (a : Agent) : Bool := !a.noPlugin && a.plugin < l.pluginFloor

def State.headMoved (s : State) (a : Agent) : Bool :=
  let head := s.wantHead a
  head != "" && head != a.launchHead

def State.beforeTask (l : Limits) (s : State) (a : Agent) : Bool :=
  a.proc == ProcReady && ((stalePlugin l a && a.issue != "") || s.headMoved a)

def State.sendable (l : Limits) (s : State) (a : Agent) : Bool :=
  a.proc == ProcReady && s.wanted a && !s.held a && a.replace.when != ReplaceNow && !s.beforeTask l a

def State.owners (s : State) (a : Agent) : List String :=
  if a.issue == "" then [] else (s.issueOf a).owners.filter (· != a.key)

def State.ownerOf (s : State) (a : Agent) : String :=
  if a.issue == "" then ownerOperator
  else match s.owners a with
    | o :: _ => o
    | [] => if s.controller != "" then s.controller else ownerOperator

def State.ownerOfIssue (s : State) (k : String) : String :=
  match (s.issue? k).map (·.owners) with
  | some (o :: _) => o
  | _ => if s.controller != "" then s.controller else ownerOperator

def State.hasWait (s : State) (k : String) : Bool := s.waits.any (·.agent == k)

def State.factsOf (l : Limits) (s : State) (a : Agent) : Facts :=
  {
    launch := a.launch, ready := a.proc == ProcReady, sendable := s.sendable l a, recipient := s.recipient a,
    blocked := s.blocked a, frozen := s.frozenAgent a, controller := a.issue == "", owner := s.ownerOf a,
    owners := s.owners a, waiting := s.hasWait a.key, role := a.role }

/-! ## Pending effects (`step.go`) -/

/-- `takePending`: removes `id` from `Pending` and says whether it was there. -/
def Ctx.takePending (c : Ctx) (id : Core.EffectID) : Ctx × Bool :=
  if c.s.pending.any (·.id == id) then (c.setS { c.s with pending := c.s.pending.filter (·.id != id) }, true)
  else (c, false)

def Ctx.begin (c : Ctx) (id : Core.EffectID) : Ctx :=
  c.setS { c.s with pending := c.s.pending.map fun p => if p.id == id then { p with begun := true } else p }

/-- `cancel`: settled when the effect was not pending or had not begun; a begun one is marked. -/
def Ctx.cancel (c : Ctx) (id : Core.EffectID) : Ctx × Bool :=
  match c.s.pending.find? (·.id == id) with
  | none => (c, true)
  | some p =>
    if !p.begun then (c.setS { c.s with pending := c.s.pending.filter (·.id != id) }, true)
    else (c.setS { c.s with pending := c.s.pending.map fun q => if q.id == id then { q with cancel := true } else q }, false)

/-! ## Agents' lifecycle (`lifecycle.go`) -/

def wantLt (x y : Want) : Bool := decide (x.reason < y.reason) || (x.reason == y.reason && decide (x.ref < y.ref))
def wantEq (x y : Want) : Bool := x.reason == y.reason && x.ref == y.ref

def Ctx.removeHold (c : Ctx) (k : String) (launch : Int64) : Ctx :=
  match c.s.holds.find? fun h => h.agent == k && h.launch == launch with
  | none => c
  | some h => c.setS { c.s with holds := c.s.holds.filter fun x => !(x.pod == h.pod && x.agent == k && x.launch == launch) }

/-- `askReplace`: the replacement at `when`, unless one is asked for now already. -/
def askReplace (a : Agent) (whenR why : String) : Agent :=
  if whenR == ReplaceNow || a.replace.when != ReplaceNow then { a with replace := { when := whenR, reason := why } } else a

def Ctx.tellFailed (c : Ctx) (k cause : String) : Ctx :=
  match c.s.agent? k with
  | none => c
  | some a => c.emit_ { kind := EffectTell, tell := {
      notice := "failed:" ++ a.key ++ ":" ++ toString a.launch, to := c.s.ownerOf a, issue := a.issue, cause } }

def Ctx.backoff (c : Ctx) (n : Int64) : Core.Time :=
  min (shl c.l.launchBackoff (shift (n - 1) c.l.launchBackoffDoublings)) c.l.launchBackoffMax

/-- `stop`: the stop of the agent's launch, and the delivery core told its session is cut; a busy
agent's down carries why. -/
def Ctx.stop (c : Ctx) (k why : String) : Ctx :=
  match c.s.agent? k with
  | none => c
  | some a =>
    let (c, id) := c.emit { kind := EffectStopSession, stopSession := {
      agent := a.key, launch := a.launch, why, release := (c.s.issueOf a).status == Closed } }
    let c := c.modAgent k fun p => { p with
      proc := ProcStopping, effect := id, deadline := c.s.now + c.l.stopBound, stopWhy := why, replace := {} }
    let c := c.removeHold a.key a.launch
    c.emit_ { kind := EffectDown, down := {
      agent := a.key, launch := a.launch, cause := if a.work.busy then why else "", cut := true } }

def Ctx.settleDown (c : Ctx) (k : String) : Ctx :=
  match c.s.agent? k with
  | none => c
  | some a =>
    let c := c.modAgent k fun a => { a with
      proc := if a.failure != "" then ProcFailed else ProcDown, effect := 0, deadline := 0, stopWhy := "" }
    c.removeHold a.key a.launch

/-- `chargeLaunch`: the failed launch counted in the window; the count at the limit fails the agent. -/
def Ctx.chargeLaunch (c : Ctx) (k cause : String) : Ctx :=
  match c.s.agent? k with
  | none => c
  | some a =>
    let now := c.s.now
    let failures := (a.failures.filter fun t => now - t < c.l.launchWindow) ++ [now]
    let n := failures.length.toInt64
    let failures := if n > c.l.launchFailureLimit && c.l.launchFailureLimit > 0 then
      failures.drop (n - c.l.launchFailureLimit).toNatClampNeg else failures
    let c := c.modAgent k fun a => { a with failures }
    if failures.length.toInt64 >= c.l.launchFailureLimit then
      let c := c.modAgent k fun a => { a with failure := cause }
      let c := c.tellFailed k cause
      c.modAgent k fun a => if a.proc == ProcDown then { a with proc := ProcFailed } else a
    else c.modAgent k fun a => { a with retryAt := now + c.backoff failures.length.toInt64 }

def Ctx.failAgent (c : Ctx) (k cause text : String) : Ctx :=
  let c := c.modAgent k fun a => { a with failure := cause, failureText := text }
  let c := c.tellFailed k cause
  match c.s.agent? k with
  | none => c
  | some a => if live a.proc then c.stop k "failed" else c.modAgent k fun a => { a with proc := ProcFailed }

def Ctx.desired (c : Ctx) (ev : Desired) : Ctx :=
  let found := c.s.agent? ev.agent
  if found.any (·.issue != ev.issue) then c
  else
    let c := if found.isSome then c
      else
        let a : Agent := { key := ev.agent, issue := ev.issue, proc := ProcDown, conversation := ev.kept }
        c.setS { c.s with agents := putBy (·.key) a c.s.agents }
    let c := c.modAgent ev.agent fun a =>
      let wants := (ev.wants.filter (·.reason != ReasonNotice)) ++ a.wants.filter (·.reason == ReasonNotice)
      { a with
        wants := compactBy wantEq (sortBy wantLt wants), role := ev.role, backend := ev.backend,
        profile := ev.profile, noPlugin := ev.noPlugin, taskStopped := ev.taskStopped }
    match c.s.agent? ev.agent with
    | none => c
    | some a =>
      let p := c.s.wantPlanAgent a
      if p != "" && a.conversation.planAgent != "" && p != a.conversation.planAgent then
        c.modAgent ev.agent fun a =>
          let a := { a with fresh := true, freshWhy := "another agent's step" }
          if live a.proc then askReplace a ReplaceTurnEnd "another agent's step" else a
      else c

def Ctx.need (c : Ctx) (ev : Need) (add : Bool) : Ctx :=
  c.modAgent ev.agent fun a =>
    let w : Want := { reason := ReasonNotice, ref := ev.ref }
    let found := a.wants.any (wantEq · w)
    if add && !found then { a with wants := insertBy wantLt w a.wants }
    else if !add && found then
      { a with wants := a.wants.filter fun x => !wantEq x w }
    else a

def Ctx.retry (c : Ctx) (ev : Retry) : Ctx :=
  match c.s.agent? ev.agent with
  | none => c
  | some a =>
    if a.proc == ProcFailed then
      c.modAgent ev.agent fun a =>
        let a := { a with
          proc := ProcDown, failure := "", failureText := "", failures := [], deaths := 0,
          retryAt := 0, retries := 0 }
        if ev.fresh then { a with fresh := true, freshWhy := "retry by " ++ ev.by } else a
    else if ev.force && a.proc == ProcStopping then c.settleDown ev.agent
    else c

def Ctx.forget (c : Ctx) (ev : Asked) : Ctx :=
  c.modAgent ev.agent fun a =>
    let a := { a with fresh := true, freshWhy := "fresh session asked by " ++ ev.by }
    if live a.proc then askReplace a ReplaceTurnEnd "fresh session" else a

def Ctx.stopAsked (c : Ctx) (ev : Asked) : Ctx :=
  match c.s.agent? ev.agent with
  | some a => if live a.proc then c.stop ev.agent ("stopped by " ++ ev.by) else c
  | none => c

/-- `launchOf`: the agent, when `launch` is its current launch. -/
def State.launchOf (s : State) (k : String) (launch : Int64) : Option Agent :=
  (s.agent? k).filter (·.launch == launch)

/-- `effectOf`: the agent whose start or stop in flight is `effect`. -/
def State.effectOf (s : State) (effect : Core.EffectID) : Option Agent := s.agents.find? (·.effect == effect)

def Ctx.modHold (c : Ctx) (k : String) (launch : Int64) (f : PodHold → PodHold) : Ctx :=
  match c.s.holds.find? fun h => h.agent == k && h.launch == launch with
  | none => c
  | some h => c.setS { c.s with holds := c.s.holds.map fun x => if x.pod == h.pod then f x else x }

def Ctx.spawned (c : Ctx) (ev : Spawned) : Ctx :=
  match c.s.effectOf ev.effect with
  | none => c
  | some a =>
    if a.proc != ProcLaunching && a.proc != ProcRegistered then c
    else
      let c := c.modAgent a.key fun a => { a with
        proc := if a.proc == ProcLaunching then ProcBooting else a.proc,
        pod := ev.pod }
      c.modHold a.key a.launch fun h =>
        if h.phase == HoldStarting then { h with phase := HoldLoading, «until» := c.s.now + c.l.podLoadBound } else h

def Ctx.startRefused (c : Ctx) (ev : StartRefused) : Ctx :=
  match c.s.effectOf ev.effect with
  | none => c
  | some a =>
    if a.proc != ProcLaunching then c
    else
      let k := a.key
      let c := c.removeHold a.key a.launch
      let c := c.modAgent k fun a => { a with proc := ProcDown, effect := 0, deadline := 0, recover := true }
      let f := ev.fact
      if f == FactSessionMissing then c.modAgent k fun a => { a with fresh := true, freshWhy := "gone" }
      else if f == FactResumeDirectoryUnknown then
        c.modAgent k fun a => { a with fresh := true, freshWhy := "resume_directory_unknown", inPlaceOfResume := true }
      else if f == FactLookupUnavailable then c.modAgent k fun a => { a with lookupUnavailable := true }
      else if f == FactNamesHeld then c.failAgent k "session_conflict" ev.text
      else if f == FactPromptTooLarge then c.failAgent k "launch_refused" ev.text
      else if f == FactStoreUnavailable || f == FactLifecycleClosed || f == FactPodAwaitsReplacement then
        c.modAgent k fun a => { a with retryAt := c.s.now + c.l.probeInterval }
      else c.chargeLaunch k "launch_refused"

def Ctx.registered (c : Ctx) (ev : Registered) : Ctx :=
  match c.s.launchOf ev.agent ev.launch with
  | none => c
  | some a =>
    if a.proc != ProcLaunching && a.proc != ProcBooting then c
    else if !a.noPlugin && ev.plugin < c.l.pluginFloor then
      (c.stop a.key "plugin below the floor").chargeLaunch a.key "stale_plugin"
    else
      let old := a.conversation.session
      let c := c.modAgent a.key fun a => { a with
        proc := ProcRegistered, deadline := c.s.now + c.l.readyBound, plugin := ev.plugin,
        conversation := {
          session := ev.session, file := ev.file, planAgent := c.s.wantPlanAgent a,
          profile := ev.profile, born := ev.born },
        byAgentLaunch := if a.byAgentLaunch == a.launch && ev.session == old then 0 else a.byAgentLaunch }
      c.modHold a.key a.launch fun h => { h with phase := HoldSettling, «until» := c.s.now + c.l.podLoadSettle }

def Ctx.registerRefused (c : Ctx) (ev : RegisterRefused) : Ctx :=
  match c.s.launchOf ev.agent ev.launch with
  | none => c
  | some a =>
    if !starting a.proc then c
    else if ev.cause == RefusedAnotherSession then
      if a.byAgentLaunch == a.launch then
        (c.stop a.key "resume by id gave another session").modAgent a.key fun a =>
          { a with fresh := true, freshWhy := "not_resumed_by_id" }
      else c
    else if ev.cause == RefusedNamesHeld then c.failAgent a.key "session_conflict" ""
    else c.failAgent a.key "launch_refused" ""

def Ctx.ready (c : Ctx) (ev : AgentLaunch) : Ctx :=
  match c.s.launchOf ev.agent ev.launch with
  | none => c
  | some a =>
    if a.proc != ProcRegistered then c
    else
      let c := c.modAgent a.key fun a => { a with
        proc := ProcReady, deadline := 0, failures := [], recover := false,
        retries := 0, inPlaceOfResume := false, owedSince := 0, abandonedWhy := "" }
      let c := c.emit_ { kind := EffectUp, up := { agent := a.key, launch := a.launch, abandoned := a.abandonedWhy } }
      c.emit_ { kind := EffectTellReady, launch := { agent := ev.agent, launch := ev.launch } }

def Ctx.ended (c : Ctx) (ev : Ended) : Ctx :=
  match c.s.launchOf ev.agent ev.launch with
  | none => c
  | some a =>
    if a.proc == ProcStopping then c.settleDown a.key
    else if !live a.proc then c
    else
      let k := a.key
      let prev := a.proc
      let c := c.removeHold a.key a.launch
      let c := c.emit_ { kind := EffectDown, down := {
        agent := a.key, launch := a.launch, cause := ev.cause, oom := ev.oom, cut := true } }
      let c := if a.issue == "" then c.modAgent k fun a => { a with ends := a.ends + 1 } else c
      let c := if prev != ProcReady && !ev.outside then c.chargeLaunch k "died" else c
      let c :=
        if prev == ProcReady && !ev.outside && a.work.owes then
          let c := c.modAgent k fun a => { a with deaths := a.deaths + 1 }
          match c.s.agent? k with
          | none => c
          | some a =>
            if a.deaths >= c.l.launchFailureLimit then (c.modAgent k fun a => { a with failure := "died" }).tellFailed k "died"
            else c.modAgent k fun a => { a with retryAt := c.s.now + c.backoff a.deaths }
        else c
      c.modAgent k fun a => { a with
        recover := true, effect := 0, deadline := 0, replace := {},
        proc := if a.failure != "" then ProcFailed else ProcDown }

def Ctx.inventory (c : Ctx) (ev : Inventory) : Ctx :=
  let listedIn (list : List Process) (a : Agent) : Bool := list.any fun p => p.agent == a.key && p.launch == a.launch
  let c := c.s.agents.foldl (fun c a =>
    if a.proc != ProcBooting && a.proc != ProcRegistered && a.proc != ProcReady && a.proc != ProcStopping then c
    else if (ev.complete && !listedIn ev.live a) || (!ev.complete && listedIn ev.gone a) then
      c.ended { agent := a.key, launch := a.launch, cause := "gone across the daemon's restart", outside := true }
    else c) c
  ev.live.foldl (fun c p =>
    match c.s.launchOf p.agent p.launch with
    | some a => if live a.proc || a.proc == ProcStopping then c
      else c.emit_ { kind := EffectStopSession, stopSession := { agent := p.agent, launch := p.launch, why := "orphan" } }
    | none => c.emit_ { kind := EffectStopSession, stopSession := { agent := p.agent, launch := p.launch, why := "orphan" } }) c

def Ctx.stale (c : Ctx) (ev : Stale) : Ctx :=
  match c.s.launchOf ev.agent ev.launch with
  | none => c
  | some a =>
    if a.proc == ProcReady && ev.what == StaleAddress then
      c.modAgent a.key fun a => { a with replace := { when := ReplaceNow, reason := "stale address" } }
    else if a.proc == ProcReady && ev.what == StaleProfile then
      c.modAgent a.key fun a => askReplace a ReplaceTurnEnd "stale role profile"
    else if (a.proc == ProcBooting || a.proc == ProcRegistered) && ev.what == StaleAddress then
      (c.stop a.key "stale address").modAgent a.key fun a => { a with recover := true }
    else c

def Ctx.stopped (c : Ctx) (ev : Stopped) : Ctx :=
  match c.s.effectOf ev.effect with
  | none => c
  | some a =>
    if a.proc != ProcStopping then c
    else if ev.outcome == StopStopped || ev.outcome == StopAbsent then c.settleDown a.key
    else c.modAgent a.key fun a => { a with effect := 0, deadline := c.s.now + c.l.stopRetry }

def Ctx.replace (c : Ctx) (ev : ReplaceAsked) : Ctx :=
  match c.s.launchOf ev.agent ev.launch with
  | none => c
  | some a =>
    if a.proc == ProcReady && (ev.when == ReplaceNow || a.replace.when == "") then
      c.modAgent a.key fun a => { a with replace := { when := ev.when, reason := ev.reason } }
    else c

def Ctx.fail (c : Ctx) (ev : Fail) : Ctx :=
  match c.s.launchOf ev.agent ev.launch with
  | some a => if live a.proc then c.failAgent a.key ev.cause "" else c
  | none => c

def Ctx.progress (c : Ctx) (k : String) : Ctx :=
  c.modAgent k fun a => { a with deaths := 0, ends := if a.issue == "" then 0 else a.ends }

def Ctx.work (c : Ctx) (k : String) (w : Work) : Ctx := c.modAgent k fun a => { a with work := w }

def Ctx.registrationDue (c : Ctx) (k : String) : Ctx :=
  match c.s.agent? k with
  | none => c
  | some a =>
    if !starting a.proc || !c.isDue a.deadline then c
    else
      let c := (c.stop k "never registered").chargeLaunch k "never_registered"
      c.modAgent k fun a => if a.mode == ModeByAgent then { a with fresh := true, freshWhy := "not_resumed_by_id" } else a

def Ctx.restopDue (c : Ctx) (k : String) : Ctx :=
  match c.s.agent? k with
  | none => c
  | some a =>
    if a.proc != ProcStopping || a.effect != 0 || !c.isDue a.deadline then c
    else
      let (c, id) := c.emit { kind := EffectStopSession, stopSession := {
        agent := a.key, launch := a.launch, why := a.stopWhy, release := (c.s.issueOf a).status == Closed } }
      c.modAgent k fun a => { a with effect := id, deadline := c.s.now + c.l.stopRetry }

def Ctx.holdDue (c : Ctx) (pod : String) : Ctx :=
  match c.s.holds.find? (·.pod == pod) with
  | some h => if c.isDue h.until then c.setS { c.s with holds := c.s.holds.filter (·.pod != pod) } else c
  | none => c

/-! ## Issues and their operations (`ops.go`) -/

def Ctx.issueOrNew (c : Ctx) (k : String) : Ctx :=
  if c.s.issues.any (·.key == k) then c else c.setS { c.s with issues := putBy (·.key) { key := k } c.s.issues }

def beforeStopping (p : OpPhase) : Bool :=
  p == PhaseDraining || p == PhaseFreezing || p == PhaseSaving || p == PhaseThawing

def State.agentsOf (s : State) (k : String) (p : Agent → Bool) : Bool := s.agents.any fun a => a.issue == k && p a

/-- `parkable`: a park of the issue would have something to do: an allocation to give back, a pod
to save and release, or an agent whose work to save. -/
def State.parkable (s : State) (is : Issue) : Bool :=
  is.admission != 0 || is.pod != "" || s.agentsOf is.key fun a => live a.proc || a.proc == ProcStopping

def Ctx.issueFactsSet (c : Ctx) (ev : IssueFacts) : Ctx :=
  let c := c.issueOrNew ev.issue
  let c := c.modIssue ev.issue fun is => { is with rank := ev.rank, owners := ev.owners, pod := ev.pod }
  match c.s.issue? ev.issue with
  | none => c
  | some is =>
    let now := c.s.now
    let drain := c.l.drainBound
    let op := is.op
    let c :=
      if is.status != Backlog && ev.status == Backlog then
        let epoch := is.epoch + 1
        let c :=
          if op.kind == OpNone && c.s.parkable is then
            c.modIssue ev.issue fun i => { i with op := {
              kind := OpPark, phase := PhaseDraining, epoch, admission := is.admission, drainBy := now + drain } }
          else if op.phase == PhaseRestoring || op.phase == PhaseDropping then
            -- The park to come keeps the allocation it holds, counted until its work is safe; the
            -- allocation of a run admitted since is given back.
            if op.«then» == OpPark && op.admission != 0 then
              if is.admission != 0 && is.admission != op.admission then
                c.emit_ { kind := EffectReturnSlot, returnSlot := { issue := is.key, admission := is.admission } }
              else c
            else c.modOp ev.issue fun o => { o with «then» := OpPark, admission := is.admission }
          else if op.kind == OpReplace then c.modOp ev.issue fun o => { o with kind := OpPark, admission := is.admission }
          else if op.back then
            let c := if op.admission != 0 && op.admission != is.admission then
              c.emit_ { kind := EffectReturnSlot, returnSlot := { issue := is.key, admission := op.admission } } else c
            c.modOp ev.issue fun o => { o with admission := is.admission, back := false }
          else c
        c.modIssue ev.issue fun i => { i with epoch, admission := 0 }
      else if is.status == Backlog && ev.status == Workflow then c.modIssue ev.issue fun i => { i with epoch := i.epoch + 1 }
      else c
    c.modIssue ev.issue fun i => { i with status := ev.status }

/-- `emitPhase`: the effect of the operation's phase, recorded as the one in flight. -/
def Ctx.emitPhase (c : Ctx) (k : String) : Ctx :=
  match c.s.issue? k with
  | none => c
  | some is =>
    let op := is.op
    let pw : PodWork := { issue := is.key, epoch := op.epoch, target := op.target }
    let e? : Option Effect :=
      if op.phase == PhaseFreezing then some { kind := EffectFreezePod, podWork := pw }
      else if op.phase == PhaseThawing then some { kind := EffectThawPod, podWork := pw }
      else if op.phase == PhaseSaving then some { kind := EffectSaveWork, podWork := { pw with final := op.final } }
      else if op.phase == PhaseReleasing then some { kind := EffectReleasePod, podWork := pw }
      else if op.phase == PhaseRestoring || op.phase == PhaseDropping then
        some {
          kind := if op.phase == PhaseDropping then EffectDropSaved else EffectRestoreWork,
          savedWork := { issue := is.key, epoch := op.epoch, manifest := op.manifest } }
      else none
    match e? with
    | none => c
    | some e =>
      let (c, id) := c.emit e
      c.modOp k fun o => { o with effect := id }

/-- `endParkEarly`: a frozen pod is thawed first, and an allocation the admission core replaced is
given back. -/
def Ctx.endParkEarly (c : Ctx) (k : String) : Ctx :=
  match c.s.issue? k with
  | none => c
  | some is =>
    if is.op.frozen then (c.modOp k fun o => { o with phase := PhaseThawing }).emitPhase k
    else
      let c := if is.op.admission != 0 && is.op.admission != is.admission then
        c.emit_ { kind := EffectReturnSlot, returnSlot := { issue := is.key, admission := is.op.admission } } else c
      c.modOp k fun _ => {}

/-- `admitted`: an admission of an issue outside the workflow, or of one with no facts, came late
and is given back. -/
def Ctx.admitted (c : Ctx) (ev : Admitted) : Ctx :=
  match c.s.issue? ev.issue with
  | none => c.emit_ { kind := EffectReturnSlot, returnSlot := ev }
  | some is =>
    if is.status != Workflow then c.emit_ { kind := EffectReturnSlot, returnSlot := ev }
    else
      let k := is.key
      let c := c.modIssue k fun is => { is with admission := ev.admission }
      let op := is.op
      if op.kind != OpPark then c
      else if op.phase == PhaseReleased then (c.modOp k fun o => { o with phase := PhaseRestoring }).emitPhase k
      else if op.phase == PhaseDraining then c.endParkEarly k
      else if op.phase == PhaseFreezing || op.phase == PhaseSaving || op.phase == PhaseThawing ||
          op.phase == PhaseReleasing then
        let (c, settled) := if op.effect == 0 then (c, true) else c.cancel op.effect
        if settled then (c.modOp k fun o => { o with effect := 0 }).endParkEarly k
        else c.modOp k fun o => { o with back := true }
      else if op.phase == PhaseStopping then c.modOp k fun o => { o with back := true }
      else c

def Ctx.replacePod (c : Ctx) (ev : ReplacePod) : Ctx :=
  c.modIssue ev.issue fun is => { is with replaceAsked := ev.reason }

def Ctx.drift (c : Ctx) (ev : Drift) : Ctx :=
  c.modIssue ev.issue fun is =>
    if is.podUID != ev.podUID then is
    else { is with drift := compactBy (· == ·) (sortBy (fun a b => decide (a < b)) ev.kinds) }

/-- `setPod`: a pod of another UID drifts from nothing yet, and its launcher may look a session up
again. -/
def Ctx.setPod (c : Ctx) (k pod uid volume : String) : Ctx :=
  match c.s.issue? k with
  | none => c
  | some is =>
    let changed := is.podUID != uid
    let c := c.modIssue k fun is => { is with pod, podUID := uid, volume, drift := if changed then [] else is.drift }
    if !changed then c
    else c.setS { c.s with agents := c.s.agents.map fun a => if a.issue == k then { a with lookupUnavailable := false } else a }

def Ctx.podSeen (c : Ctx) (ev : PodSeen) : Ctx := (c.issueOrNew ev.issue).setPod ev.issue ev.pod ev.podUID ev.volume

def State.wantReplace (l : Limits) (s : State) (is : Issue) : Bool :=
  if is.status != Workflow || is.pod == "" then false
  else if is.replaceAsked != "" then true
  else
    let waits := s.agentsOf is.key (·.proc == ProcWaiting)
    is.drift.any fun k => l.breakingDrift.contains k || (waits && l.startWaitDrift.contains k)

def State.replacementWaits (l : Limits) (s : State) : Bool :=
  s.issues.any fun is => is.op.kind == OpNone && s.wantReplace l is

/-- `replaceGate`: whether the gate allows one more replacement, taking its token when it does. -/
def Ctx.replaceGate (c : Ctx) : Ctx × Bool :=
  if c.l.replaceMaxOpen > 0 && (c.s.issues.filter (·.op.kind == OpReplace)).length.toInt64 >= c.l.replaceMaxOpen then
    (c, false)
  else if c.l.replacePerMinute > 0 then
    let iv := 60000 / c.l.replacePerMinute
    let t := max c.s.replaceTAT c.s.now
    if t - c.s.now > (c.l.replacePerMinute - 1) * iv then (c, false)
    else (c.setS { c.s with replaceTAT := t + iv }, true)
  else (c, true)

def issueLt (x y : Issue) : Bool := decide (x.rank < y.rank) || (x.rank == y.rank && decide (x.key < y.key))

/-- `openReplacements`: the replacements the gate allows, the issues taken by `(Rank, Key)`. -/
def Ctx.openReplacements (c : Ctx) : Ctx :=
  (sortBy issueLt c.s.issues |>.map (·.key)).foldl (fun c k =>
    match c.s.issue? k with
    | none => c
    | some is =>
      if is.op.kind != OpNone || !c.s.wantReplace c.l is then c
      else
        let (c, ok) := c.replaceGate
        if !ok then c
        else
          let now := c.s.now
          let drain := c.l.drainBound
          c.modIssue k fun is =>
            let epoch := is.epoch + 1
            { is with
              epoch, replaceAsked := "",
              op := {
                kind := OpReplace, phase := PhaseDraining, epoch, drainBy := now + drain,
                cause := if is.replaceAsked == "" then "drift" else is.replaceAsked } }) c

/-- `quiet`: no agent of the issue can write to its pod now: each that is live or stopping has quiet
work. -/
def State.quiet (s : State) (k : String) : Bool :=
  !s.agentsOf k fun a => (live a.proc || a.proc == ProcStopping) && !a.work.quiet

def Ctx.opStep (c : Ctx) (k : String) : Ctx :=
  match c.s.issue? k with
  | none => c
  | some is =>
    let op := is.op
    if op.phase == PhaseDraining then
      if (c.isDue op.drainBy || c.s.quiet k) && (op.retryAt == 0 || op.retryAt <= c.s.now) then
        let freezing := c.s.agentsOf k (live ·.proc)
        (c.modOp k fun o => { o with
          target := { pod := is.pod, podUID := is.podUID, volume := is.volume },
          phase := if freezing then PhaseFreezing else PhaseSaving }).emitPhase k
      else c
    else if op.phase == PhaseFreezing || op.phase == PhaseSaving || op.phase == PhaseReleasing ||
        op.phase == PhaseRestoring || op.phase == PhaseDropping then
      if op.effect == 0 && op.retryAt <= c.s.now then c.emitPhase k else c
    else if op.phase == PhaseStopping then
      if op.back then
        if !c.s.agentsOf k (·.proc == ProcStopping) then c.endParkEarly k else c
      else
        let why := if op.kind == OpPark then "backlog" else "pod replacement"
        let c := (c.s.agents.map (·.key)).foldl (fun c j =>
          match c.s.agent? j with
          | some a => if a.issue == k && live a.proc then c.stop j why else c
          | none => c) c
        if !c.s.agentsOf k fun a => live a.proc || a.proc == ProcStopping then
          (c.modOp k fun o => { o with phase := PhaseReleasing }).emitPhase k
        else c
    else c

/-- `opOf`: the issue whose operation awaits `effect` in `phase`. -/
def State.opOf (s : State) (effect : Core.EffectID) (phase : OpPhase) : Option Issue :=
  s.issues.find? fun is => is.op.effect == effect && is.op.phase == phase

def Ctx.opBackoff (c : Ctx) (n : Int64) : Core.Time := min (shl c.l.opRetryFirst (shift (n - 1) 20)) c.l.opRetryMax

/-- `failedTry`: a failed try of the phase, tried again after its backoff. -/
def Ctx.failedTry (c : Ctx) (k : String) : Ctx :=
  let now := c.s.now
  c.modOp k fun o => let n := o.attempts + 1; { o with attempts := n, retryAt := now + c.opBackoff n }

/-- `tellSave`: the issue's owner told, once in its operation, that a save of its work failed. -/
def Ctx.tellSave (c : Ctx) (k cause : String) : Ctx :=
  match c.s.issue? k with
  | none => c
  | some is =>
    if is.op.saveTold then c
    else
      let c := c.modOp k fun o => { o with saveTold := true }
      c.emit_ { kind := EffectTell, tell := {
        notice := "save:" ++ k ++ ":" ++ toString is.op.epoch, to := c.s.ownerOfIssue k,
        issue := k, cause := "save failed: " ++ cause } }

/-- `tellUnsaved`: the issue's owner told, once in its operation, that work of it is lost unsaved. -/
def Ctx.tellUnsaved (c : Ctx) (k cause : String) : Ctx :=
  match c.s.issue? k with
  | none => c
  | some is =>
    if is.op.unsavedTold then c
    else
      let c := c.modOp k fun o => { o with unsavedTold := true }
      c.emit_ { kind := EffectTell, tell := {
        notice := "unsaved:" ++ k ++ ":" ++ toString is.op.epoch, to := c.s.ownerOfIssue k, issue := k, cause } }

/-- `movedTo`: `t` recorded as the issue's pod; the writers a freeze held went with the target, and
no effect of the operation is in flight. -/
def Ctx.movedTo (c : Ctx) (k : String) (t : Target) : Ctx :=
  (c.setPod k t.pod t.podUID t.volume).modOp k fun o => { o with frozen := false, effect := 0 }

/-- `recapture`: the operation moved on from a fenced result that found `t` in place of its target.
A releasing operation's cover is its target's volume alone; a volume kept with no pod and no such
cover may hold work nothing else has, so it is not released: the owner is told and the operation
drains again. -/
def Ctx.recapture (c : Ctx) (k : String) (t : Target) : Ctx :=
  let op := ((c.s.issue? k).map (·.op)).getD {}
  let unsaved := beforeStopping op.phase
  let covered := !unsaved && t.volume == op.target.volume
  let c := c.movedTo k t
  if t.pod != "" then c.modOp k fun o => { o with phase := PhaseDraining }
  else if t.volume != "" && !covered then
    ((c.failedTry k).tellSave k "no live pod holds its volume").modOp k fun o => { o with phase := PhaseDraining }
  else
    let c := (c.modOp k fun o => { o with target := t, phase := PhaseReleasing }).emitPhase k
    if unsaved then c.tellUnsaved k "its pod and volume went before a save" else c

/-- `keepsVolume`: the issue's operation keeps a volume no live pod holds, before a good save of its
work. A pod's UID says it is live: `issue_facts` names a pod without one. -/
def keepsVolume (is : Issue) : Bool :=
  is.op.kind != OpNone && is.podUID == "" && is.volume != "" && beforeStopping is.op.phase

/-- `releaseKept`: the kept volume released on `By`'s word once no effect of the operation is in
flight; whatever an older save left in `Manifest`, the volume's work is told lost. -/
def Ctx.releaseKept (c : Ctx) (ev : ReleaseKept) : Ctx :=
  match c.s.issue? ev.issue with
  | none => c
  | some is =>
    if !keepsVolume is || is.op.effect != 0 then c
    else
      let k := is.key
      let c := (c.modOp k fun o => { o with target := { volume := is.volume }, phase := PhaseReleasing }).emitPhase k
      c.tellUnsaved k ("work on the kept volume released unsaved by " ++ ev.«by»)

def Ctx.frozen (c : Ctx) (ev : Frozen) : Ctx :=
  match c.s.opOf ev.effect PhaseFreezing with
  | none => c
  | some is =>
    let k := is.key
    let c := c.modOp k fun o => { o with effect := 0 }
    if is.op.back then
      let c := if ev.moved then c.movedTo k ev.live else c.modOp k fun o => { o with frozen := o.frozen || ev.ok }
      c.endParkEarly k
    else if ev.moved then c.recapture k ev.live
    else if ev.ok then (c.modOp k fun o => { o with frozen := true, phase := PhaseSaving }).emitPhase k
    else (c.modOp k fun o => { o with cause := ev.cause }).failedTry k

def Ctx.thawed (c : Ctx) (ev : Thawed) : Ctx :=
  match c.s.opOf ev.effect PhaseThawing with
  | none => c
  | some is =>
    let k := is.key
    let c := c.modOp k fun o => { o with frozen := false, effect := 0 }
    if is.op.back || (is.op.kind == OpPark && is.status == Workflow && is.admission != 0) then
      (if ev.moved then c.movedTo k ev.live else c).endParkEarly k
    else if ev.moved then c.recapture k ev.live
    else c.modOp k fun o => { o with phase := PhaseDraining }

def copyLt (x y : SavedCopy) : Bool := decide (x.copy < y.copy)

def Ctx.saved (c : Ctx) (ev : Saved) : Ctx :=
  match c.s.opOf ev.effect PhaseSaving with
  | none => c
  | some is =>
    let k := is.key
    let c := c.modOp k fun o => { o with effect := 0 }
    if is.op.back then (if ev.moved then c.movedTo k ev.live else c).endParkEarly k
    else if ev.moved then c.recapture k ev.live
    else if ev.ok then
      let c := c.modOp k fun o => { o with
        manifest := sortBy copyLt ev.manifest, attempts := 0, cause := "",
        phase := if o.final then PhaseReleasing else PhaseStopping }
      if is.op.final then c.emitPhase k else c
    else
      let c := (c.modOp k fun o => { o with cause := ev.cause }).failedTry k
      let c := c.tellSave k ev.cause
      let op := ((c.s.issue? k).getD is).op
      let c := if op.final then c.tellUnsaved k "work written after the freeze is unsaved" else c
      if op.frozen then (c.modOp k fun o => { o with phase := PhaseThawing }).emitPhase k else c

def Ctx.released (c : Ctx) (ev : Released) : Ctx :=
  match c.s.opOf ev.effect PhaseReleasing with
  | none => c
  | some is =>
    let k := is.key
    let op := is.op
    let c := c.modOp k fun o => { o with effect := 0 }
    if ev.outcome == ReleaseReleased then
      let c := c.modIssue k fun is => { is with
        pod := "", podUID := "", volume := "", drift := [], op := { is.op with frozen := false } }
      if op.kind == OpReplace then (c.modOp k fun o => { o with phase := PhaseRestoring }).emitPhase k
      else
        let c := if !(op.back && is.admission == op.admission) && op.admission != 0 then
          c.emit_ { kind := EffectReturnSlot, returnSlot := { issue := k, admission := op.admission } } else c
        let restore := op.back && is.admission != 0
        let c := c.modOp k fun o => { o with back := false, phase := if restore then PhaseRestoring else PhaseReleased }
        if restore then c.emitPhase k else c
    else if op.back then (if ev.outcome == ReleaseMoved then c.movedTo k ev.live else c).endParkEarly k
    else if ev.outcome == ReleaseMoved then c.recapture k ev.live
    else if ev.outcome == ReleaseUnsaved then (c.modOp k fun o => { o with phase := PhaseSaving, final := true }).emitPhase k
    else c.failedTry k

def Ctx.restored (c : Ctx) (ev : Restored) : Ctx :=
  match c.s.opOf ev.effect PhaseRestoring with
  | none => c
  | some is =>
    let k := is.key
    let c := c.modOp k fun o => { o with effect := 0 }
    if !ev.ok then c.failedTry k
    else
      let c := (c.setPod k ev.pod ev.podUID ev.volume).modIssue k fun is => { is with drift := [] }
      (c.modOp k fun o => { o with phase := PhaseDropping }).emitPhase k

def Ctx.dropped (c : Ctx) (effect : Core.EffectID) : Ctx :=
  match c.s.opOf effect PhaseDropping with
  | none => c
  | some is =>
    let now := c.s.now
    let drain := c.l.drainBound
    let adm := is.op.admission
    if is.op.then == OpPark && is.status == Backlog then
      c.modIssue is.key fun is => { is with op := {
        kind := OpPark, phase := PhaseDraining, epoch := is.epoch, admission := adm, drainBy := now + drain } }
    else
      let c := c.modIssue is.key fun is => { is with op := {} }
      if is.op.then == OpPark && adm != 0 && adm != is.admission then
        c.emit_ { kind := EffectReturnSlot, returnSlot := { issue := is.key, admission := adm } }
      else c

/-! ## Declared waits (`waits.go`) -/

def waitNewWait : String := "new_wait"
def waitWoken : String := "woken"

/-- `waitSubject`: the subject of the wait's obligation and the key of its wake task, since two
agents may declare one wait id. -/
def waitSubject (w : Wait) : String := w.agent ++ "/" ++ w.id

def Ctx.removeWait (c : Ctx) (w : Wait) : Ctx :=
  c.setS { c.s with waits := c.s.waits.filter fun x => !(x.agent == w.agent && x.id == w.id) }

def Ctx.modWait (c : Ctx) (w : Wait) (f : Wait → Wait) : Ctx :=
  c.setS { c.s with waits := c.s.waits.map fun x => if x.agent == w.agent && x.id == w.id then f x else x }

/-- `openWait`: an obligation of the wait until its `Until`, owed to its issue's first owner; the
episode it opens. -/
def Ctx.openWait (c : Ctx) (w : Wait) : Ctx × Int64 :=
  let owner := match c.s.agent? w.agent with
    | some a => if a.issue != "" then c.s.ownerOfIssue a.issue else ownerOperator
    | none => ownerOperator
  let episode := c.s.lastEpisode + 1
  let c := c.setS { c.s with lastEpisode := episode }
  (c.emit_ { kind := EffectOpen, «open» := {
    kind := KindWait, subject := waitSubject w, episode, owner, workLimit := "", «until» := w.until } }, episode)

/-- `endWait`: the wait removed, and its obligation, where one is open, closed with `outcome`. -/
def Ctx.endWait (c : Ctx) (w : Wait) (outcome : String) : Ctx :=
  let c := c.removeWait w
  if w.episode != 0 then
    c.emit_ { kind := EffectClose, close := { kind := KindWait, subject := waitSubject w, episode := w.episode, outcome } }
  else c

def Ctx.moot (c : Ctx) (w : Wait) (by_ : Core.Withdrawal) : Ctx :=
  if w.episode != 0 then
    c.emit_ { kind := EffectMoot, moot := { kind := KindWait, subject := waitSubject w, episode := w.episode, by_ } }
  else c

/-- `waitDeclared`: a wait id holds no `/`, so the last `/` of a subject splits agent key from id.
The test reads the id's characters, which `decide` evaluates. The wait opens no obligation while a
backlog or a pause holds its agent: it is kept withdrawn, episode 0. -/
def Ctx.waitDeclared (c : Ctx) (ev : WaitDeclared) : Ctx :=
  if ev.for <= 0 || ev.wait.toList.contains '/' then c
  else if (c.s.agent? ev.agent).isNone then c
  else
    let c := match c.s.waits.find? (·.agent == ev.agent) with
      | some old => c.endWait old waitNewWait
      | none => c
    let w : Wait := { id := ev.wait, agent := ev.agent, run := ev.run, «until» := c.s.now + ev.for }
    let opens := (c.s.agent? ev.agent).any fun a =>
      c.s.blocked a != BlockedBacklog && c.s.blocked a != BlockedPaused
    let (c, episode) := if opens then c.openWait w else (c, 0)
    c.setS { c.s with waits := putBy (·.agent) { w with episode } c.s.waits }

/-- `waitEnded`: an outside cause other than task, news, fresh or run_end is refused as received, the
wait and its obligation kept: an outside woken would end the work with no wake to carry it. -/
def Ctx.waitEnded (c : Ctx) (ev : WaitEnded) : Ctx :=
  if !(ev.cause == WaitEndedTask || ev.cause == WaitEndedNews || ev.cause == WaitEndedFresh ||
      ev.cause == WaitEndedRunEnd) then
    c.emit_ { kind := EffectRefused,
              refused := { event := EventWaitEnded, agent := ev.agent, wait := ev.wait, cause := ev.cause } }
  else
  let w? := if ev.wait != "" then c.s.waits.find? fun w => w.id == ev.wait && (ev.agent == "" || w.agent == ev.agent)
    else c.s.waits.find? (·.agent == ev.agent)
  match w? with
  | none => c
  | some w =>
    if ev.cause == WaitEndedFresh then
      let now := c.s.now
      c.modWait w fun x => { x with due := x.due || x.until <= now }
    else if ev.cause == WaitEndedRunEnd then (c.removeWait w).moot w Core.RunEnd
    else c.endWait w ev.cause

/-- `wakeTask`: the task a wake of `w` names, its subject and number `n`. -/
def wakeTask (w : Wait) (n : Int64) : String := "wait:" ++ waitSubject w ++ ":" ++ toString n

/-- `wake`: the wait ended with a wake task when its agent is wanted and not blocked; whether it was.
The wake's number is the episode it closes, or, with none open, `lastEpisode + 1`. -/
def Ctx.wake (c : Ctx) (w : Wait) : Ctx × Bool :=
  if (c.s.agent? w.agent).any (fun a => c.s.wanted a && c.s.blocked a == "") then
    let (c, n) := if w.episode == 0 then
        (c.setS { c.s with lastEpisode := c.s.lastEpisode + 1 }, c.s.lastEpisode + 1)
      else (c, w.episode)
    let c := c.emit_ { kind := EffectWake, wake := {
      task := wakeTask w n, agent := w.agent, run := w.run, wait := w.id } }
    (c.endWait w waitWoken, true)
  else (c, false)

def Ctx.workPoint (c : Ctx) (ev : WorkPoint) : Ctx :=
  if ev.kind != KindWait || ev.episode == 0 then c
  else match c.s.waits.find? fun w => waitSubject w == ev.subject && w.episode == ev.episode with
  | none => c
  | some w =>
    let (c, woke) := c.wake w
    if woke then c else c.modWait w fun x => { x with due := true }

/-- `wakeDue`: each due wait whose agent is wanted again woken, in agent order. -/
def Ctx.wakeDue (c : Ctx) : Ctx :=
  c.s.waits.foldl (fun c w => if w.due then (c.wake w).1 else c) c

/-- `mootWaits`: the open waits of the agents `inA` names withdrawn by `by_` and kept to open again;
one whose time has passed is due. -/
def Ctx.mootWaits (c : Ctx) (inA : Agent → Bool) (by_ : Core.Withdrawal) : Ctx :=
  c.s.waits.foldl (fun c w =>
    match c.s.agent? w.agent with
    | some a =>
      if a.issue == "" || !inA a || w.episode == 0 then c
      else
        let now := c.s.now
        (c.moot w by_).modWait w fun x => { x with episode := 0, due := x.due || x.until <= now }
    | none => c) c

/-- `reopenWaits`: the kept waits of the agents `inA` names opened again until the same time, unless
a backlog or a pause still holds them. -/
def Ctx.reopenWaits (c : Ctx) (inA : Agent → Bool) : Ctx :=
  c.s.waits.foldl (fun c w =>
    match c.s.agent? w.agent with
    | some a =>
      if a.issue == "" || !inA a || w.episode != 0 then c
      else
        let b := c.s.blocked a
        if b == BlockedBacklog || b == BlockedPaused then c
        else
          let (c, episode) := c.openWait w
          c.modWait w fun x => { x with episode }
    | none => c) c

def Ctx.pauseSet (c : Ctx) (paused : Bool) : Ctx :=
  let was := c.s.paused
  let c := c.setS { c.s with paused }
  if paused && !was then c.mootWaits (fun _ => true) Core.ProjectPause
  else if !paused && was then c.reopenWaits (fun _ => true)
  else c

/-- `endWaitsAtClose`: every wait of the agents `inA` names ends, in wait order: an open one is
withdrawn by `run_end`, a withdrawn one is only dropped. -/
def Ctx.endWaitsAtClose (c : Ctx) (inA : Agent → Bool) : Ctx :=
  let ofThem (w : Wait) : Bool := (c.s.agent? w.agent).any inA
  let c := (c.s.waits.filter ofThem).foldl (fun c w => c.moot w Core.RunEnd) c
  c.setS { c.s with waits := c.s.waits.filter fun w => !ofThem w }

/-- `issueFacts`: the issue's facts, then its agents' waits withdrawn at a move to backlog, opened
again at its return to the workflow, and ended at any move to closed. -/
def Ctx.issueFacts (c : Ctx) (ev : IssueFacts) : Ctx :=
  let prev := ((c.s.issue? ev.issue).map (·.status)).getD ""
  let c := c.issueFactsSet ev
  let ofIssue (a : Agent) : Bool := a.issue == ev.issue
  if prev != Backlog && ev.status == Backlog then c.mootWaits ofIssue Core.Backlog
  else if prev == Backlog && ev.status == Workflow then c.reopenWaits ofIssue
  else if prev != Closed && ev.status == Closed then c.endWaitsAtClose ofIssue
  else c

/-! ## The settle loop and the launch line (`line.go`) -/

def Ctx.markOwed (c : Ctx) (k : String) : Ctx :=
  let s := c.s
  c.modAgent k fun a =>
    if !s.workWanted a then { a with owedSince := 0 }
    else if a.proc != ProcReady && a.owedSince == 0 then { a with owedSince := s.now }
    else a

/-- `replaceWhy`: why R2 replaces the ready, wanted agent, `""` where it does not. -/
def State.replaceWhy (l : Limits) (s : State) (a : Agent) : String :=
  let busy := a.work.busy
  if a.replace.when == ReplaceNow || (a.replace.when == ReplaceTurnEnd && !busy) then a.replace.reason
  else if a.issue == "" && stalePlugin l a && !busy then "plugin below the floor"
  else if s.beforeTask l a && a.work.queued && !busy then
    if stalePlugin l a && a.issue != "" then "plugin below the floor" else "the head moved"
  else ""

/-- `agentRule`: the first of R0 to R5 whose condition holds for the agent. -/
def Ctx.agentRule (c : Ctx) (k : String) : Ctx :=
  match c.s.agent? k with
  | none => c
  | some a =>
    let s := c.s
    let ctl := a.issue == ""
    let wanted := s.wanted a
    if ctl && a.proc == ProcFailed then
      if a.retryAt == 0 then
        c.modAgent k fun p => { p with retryAt := s.now + min (shl c.l.controllerRetryFirst (shift p.retries 20)) c.l.controllerRetryMax }
      else if c.isDue a.retryAt then
        c.modAgent k fun p => { p with
          retries := p.retries + 1, proc := ProcDown, failure := "", failureText := "",
          failures := [], deaths := 0, retryAt := 0 }
      else c
    else if live a.proc && !wanted && !beforeStopping (s.issueOf a).op.phase then
      if a.proc != ProcReady || !a.work.busy then c.stop k "unwanted" else c
    else if a.proc == ProcReady && wanted && !s.frozenAgent a then
      let why := s.replaceWhy c.l a
      if why != "" then (c.stop k why).modAgent k fun a => { a with recover := true } else c
    else if a.proc == ProcWaiting && (!wanted || s.held a) then
      c.modAgent k fun a => { a with proc := ProcDown, line := 0 }
    else if a.proc == ProcDown && wanted && !s.held a && (a.retryAt == 0 || a.retryAt <= s.now) then
      let seq := s.lastSeq + 1
      (c.setS { c.s with lastSeq := seq }).modAgent k fun a => { a with proc := ProcWaiting, line := seq, retryAt := 0 }
    else if !ctl && a.proc == ProcFailed && !assigned a then
      c.modAgent k fun p => { p with proc := ProcDown, failure := "", failureText := "", failures := [], deaths := 0 }
    else c

def State.rank (s : State) (a : Agent) : Int64 := if a.issue == "" then -1 else (s.issueOf a).rank

def State.hasStep (s : State) (a : Agent) : Bool := a.wants.any fun w => w.reason == ReasonStep && s.eligible w a

def flag (b : Bool) : Int64 := if b then 1 else 0

/-- The line's order: `(rank, Recover, no step, Line, Key)`. -/
def State.lineLt (s : State) (x y : Agent) : Bool :=
  let kx := (s.rank x, flag x.recover, flag !(s.hasStep x), x.line)
  let ky := (s.rank y, flag y.recover, flag !(s.hasStep y), y.line)
  decide (kx.1 < ky.1) || (kx.1 == ky.1 && (decide (kx.2.1 < ky.2.1) || (kx.2.1 == ky.2.1 &&
    (decide (kx.2.2.1 < ky.2.2.1) || (kx.2.2.1 == ky.2.2.1 &&
      (decide (kx.2.2.2 < ky.2.2.2) || (kx.2.2.2 == ky.2.2.2 && decide (x.key < y.key))))))))

def State.exempt (l : Limits) (s : State) (a : Agent) : Bool :=
  a.owedSince != 0 && s.now >= a.owedSince + l.rateExemptAfter

/-- `launchMode`: how the next launch starts its conversation, and the reason a fresh mode it
chooses for a reason of its own gives. -/
def launchMode (a : Agent) : String × Option String :=
  let c := a.conversation
  if a.fresh then (ModeFresh, none)
  else if c.session == "" && c.file == "" then (ModeSpawn, none)
  else if c.file == "" then
    if a.backend == "claude" then (ModeFresh, some "claude_no_file")
    else if a.lookupUnavailable && a.byAgentLaunch != 0 then (ModeFresh, some "not_resumed_by_id")
    else if a.lookupUnavailable then (ModeByAgent, none)
    else (ModeByID, none)
  else if a.backend == "claude" && a.profile != c.profile then (ModeFresh, some "profile_changed")
  else (ModeFile, none)

/-- `grant`: launch `Launch + 1` of the agent in the mode `launchMode` chooses. -/
def Ctx.grant (c : Ctx) (k : String) : Ctx :=
  match c.s.agent? k with
  | none => c
  | some a =>
    let now := c.s.now
    let a :=
      if a.issue == "" then
        if a.ends >= c.l.controllerSessionEnds then { a with fresh := true, freshWhy := "session_ends", ends := 0 }
        else if c.l.controllerSessionMaxAge > 0 && a.conversation.born != 0 &&
            now - a.conversation.born >= c.l.controllerSessionMaxAge then
          { a with fresh := true, freshWhy := "session_max_age", ends := 0 }
        else a
      else a
    let (mode, why) := launchMode a
    let a := match why with | some w => { a with freshWhy := w } | none => a
    let a := if mode == ModeFresh && (a.conversation.session != "" || a.conversation.file != "") then
      { a with abandoned := a.conversation, abandonedWhy := a.freshWhy, conversation := {} } else a
    let a := { a with fresh := false, launch := a.launch + 1 }
    let head := c.s.wantHead a
    let a := { a with mode, proc := ProcLaunching, line := 0, deadline := now + c.l.registerBound, launchHead := head }
    let a := if mode == ModeByAgent then { a with byAgentLaunch := a.launch } else a
    let issue := c.s.issueOf a
    let c := c.setS { c.s with agents := c.s.agents.map fun b => if b.key == k then a else b }
    let (c, id) := c.emit { kind := EffectStartSession, startSession := {
      agent := a.key, launch := a.launch, issue := a.issue, role := a.role, pod := issue.pod, mode,
      resume := a.conversation, freshWhy := a.freshWhy, inPlaceOfResume := a.inPlaceOfResume, head := a.launchHead } }
    let c := c.modAgent k fun a => { a with effect := id, freshWhy := "" }
    if a.issue != "" && issue.pod != "" then
      let h : PodHold := { pod := issue.pod, agent := a.key, launch := a.launch, phase := HoldStarting }
      c.setS { c.s with holds := putBy (·.pod) h c.s.holds }
    else c

/-- `line`: launches granted to the waiting agents in their order, past the pod holds and the start
bucket. -/
def Ctx.line (c : Ctx) : Ctx :=
  let waiting := sortBy c.s.lineLt (c.s.agents.filter (·.proc == ProcWaiting)) |>.map (·.key)
  (waiting.foldl (fun (cb : Ctx × Bool) k =>
    let (c, heldBack) := cb
    match c.s.agent? k with
    | none => (c, heldBack)
    | some a =>
      let pod := (c.s.issueOf a).pod
      if c.s.gated a && (c.s.holds.find? (·.pod == pod)).any (·.agent != a.key) then (c, heldBack)
      else if c.l.ratePerMinute > 0 && !c.s.exempt c.l a then
        if heldBack then (c, heldBack)
        else
          let iv := 60000 / c.l.ratePerMinute
          let t := max c.s.rateTAT c.s.now
          if t - c.s.now > (c.l.rateBurst - 1) * iv then (c, true)
          else ((c.setS { c.s with rateTAT := t + iv }).grant k, heldBack)
      else (c.grant k, heldBack)) (c, false)).1

/-- `reconcile`: one round: each issue's operation, the replacements, each agent's rule, the line,
then the due waits of agents wanted again. -/
def Ctx.reconcile (c : Ctx) : Ctx :=
  let c := (c.s.issues.map (·.key)).foldl Ctx.opStep c
  let c := c.openReplacements
  let c := (c.s.agents.map (·.key)).foldl (fun c k => (c.markOwed k).agentRule k) c
  c.line.wakeDue

/-- `settle`: rounds until one leaves the state as it found it, at most `n`. -/
def Ctx.settle : Nat → Ctx → Ctx
  | 0, c => c
  | n + 1, c =>
    let c' := c.reconcile
    if c'.s == c.s then c' else Ctx.settle n c'

/-! ## The step (`step.go`) -/

/-- `expire`: each deadline that has come, in ascending `(time, order, key)`. -/
def Ctx.expire (c : Ctx) : Ctx :=
  let ag := c.s.agents.filterMap fun a =>
    if !c.isDue a.deadline then none
    else if starting a.proc then some (a.deadline, (3 : Int64), a.key)
    else if a.proc == ProcStopping && a.effect == 0 then some (a.deadline, 4, a.key)
    else none
  let hs := c.s.holds.filterMap fun h => if c.isDue h.until then some (h.until, (5 : Int64), h.pod) else none
  let lt (x y : Core.Time × Int64 × String) : Bool :=
    decide (x.1 < y.1) || (x.1 == y.1 && (decide (x.2.1 < y.2.1) || (x.2.1 == y.2.1 && decide (x.2.2 < y.2.2))))
  (sortBy lt (ag ++ hs)).foldl (fun c d =>
    if d.2.1 == 3 then c.registrationDue d.2.2
    else if d.2.1 == 4 then c.restopDue d.2.2
    else c.holdDue d.2.2) c

/-- `result`: an effect's result, applied once. -/
def Ctx.result (c : Ctx) (e : Event) : Ctx :=
  let k := e.kind
  let id := if k == EventSpawned then e.spawned.effect
    else if k == EventStartRefused then e.startRefused.effect
    else if k == EventStopped then e.stopped.effect
    else if k == EventFrozen then e.frozen.effect
    else if k == EventThawed then e.thawed.effect
    else if k == EventSaved then e.saved.effect
    else if k == EventReleased then e.released.effect
    else if k == EventRestored then e.restored.effect
    else e.effect
  let (c, ok) := c.takePending id
  if !ok then c
  else if k == EventSpawned then c.spawned e.spawned
  else if k == EventStartRefused then c.startRefused e.startRefused
  else if k == EventStopped then c.stopped e.stopped
  else if k == EventFrozen then c.frozen e.frozen
  else if k == EventThawed then c.thawed e.thawed
  else if k == EventSaved then c.saved e.saved
  else if k == EventReleased then c.released e.released
  else if k == EventRestored then c.restored e.restored
  else if k == EventDropped then c.dropped id
  else c

def Ctx.apply (c : Ctx) (e : Event) : Ctx :=
  let k := e.kind
  if k == EventDesired then c.desired e.desired
  else if k == EventIssueFacts then c.issueFacts e.issueFacts
  else if k == EventAdmitted then c.admitted e.admitted
  else if k == EventPauseSet then c.pauseSet e.paused
  else if k == EventReplacePod then c.replacePod e.replacePod
  else if k == EventDrift then c.drift e.drift
  else if k == EventPodSeen then c.podSeen e.podSeen
  else if k == EventNeed then c.need e.need true
  else if k == EventNoNeed then c.need e.need false
  else if k == EventRetry then c.retry e.retry
  else if k == EventWaitDeclared then c.waitDeclared e.waitDeclared
  else if k == EventWaitEnded then c.waitEnded e.waitEnded
  else if k == EventWorkPoint then c.workPoint e.workPoint
  else if k == EventForget then c.forget e.asked
  else if k == EventStopAsked then c.stopAsked e.asked
  else if k == EventEnded then c.ended e.ended
  else if k == EventPodEnded then e.podEnded.ended.foldl Ctx.ended c
  else if k == EventInventory then c.inventory e.inventory
  else if k == EventStale then c.stale e.stale
  else if k == EventRegistered then c.registered e.registered
  else if k == EventRegisterRefused then c.registerRefused e.registerRefused
  else if k == EventReady then c.ready e.ready
  else if k == EventBegin then c.begin e.effect
  else if k == EventSpawned || k == EventStartRefused || k == EventStopped || k == EventFrozen || k == EventThawed ||
      k == EventSaved || k == EventReleased || k == EventRestored || k == EventDropped then c.result e
  else if k == EventReplace then c.replace e.replace
  else if k == EventFail then c.fail e.fail
  else if k == EventProgress then c.progress e.agent
  else if k == EventWork then c.work e.agent e.work
  else if k == EventReleaseKept then c.releaseKept e.releaseKept
  else c

def Ctx.tellFacts (c : Ctx) : Ctx :=
  (c.s.agents.map (·.key)).foldl (fun c k =>
    match c.s.agent? k with
    | none => c
    | some a =>
      let f := c.s.factsOf c.l a
      if f == a.told then c
      else (c.modAgent k fun a => { a with told := f }).emit_ { kind := EffectFacts, facts := { agent := k, facts := f } }) c

def Ctx.updateAlarm (c : Ctx) : Ctx :=
  let s := c.s
  let l := c.l
  let rated := s.agents.any fun a => a.proc == ProcWaiting && !s.exempt l a
  let times : List Core.Time :=
    s.agents.flatMap (fun a =>
      [a.deadline] ++ (if a.proc == ProcDown || a.proc == ProcFailed then [a.retryAt] else []) ++
        (if a.proc == ProcWaiting && l.ratePerMinute > 0 && a.owedSince != 0 then [a.owedSince + l.rateExemptAfter] else [])) ++
    s.holds.map (·.until) ++
    s.issues.flatMap (fun i =>
      (if i.op.phase == PhaseDraining then [i.op.drainBy] else []) ++
        (if i.op.phase != PhaseNone && i.op.effect == 0 then [i.op.retryAt] else [])) ++
    (if l.ratePerMinute > 0 && rated then [s.rateTAT - (l.rateBurst - 1) * (60000 / l.ratePerMinute)] else []) ++
    (if l.replacePerMinute > 0 && s.replacementWaits l then
      [s.replaceTAT - (l.replacePerMinute - 1) * (60000 / l.replacePerMinute)] else [])
  let next := times.foldl (fun n t => if t > s.now && (n == 0 || t < n) then t else n) 0
  if next == s.alarm then c
  else (c.setS { c.s with alarm := next }).emit_ { kind := EffectAlarm, «at» := next }

def step (l : Limits) (s : State) (e : Event) : State × List Effect :=
  let c : Ctx := { l, s := { s with now := max s.now e.at } }
  let c := c.expire.apply e
  let c := Ctx.settle (3 * c.s.agents.length + 2 * c.s.issues.length + 2) c
  let c := c.tellFacts.updateAlarm
  (c.s, c.out)

end Sessions
