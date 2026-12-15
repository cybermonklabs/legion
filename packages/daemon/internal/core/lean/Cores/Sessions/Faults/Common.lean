import Cores.Sessions.Properties

/-! The limits and the events the planted faults' sequences share. -/

namespace Sessions.Faults

/-- `sessions.Defaults()` with no plugin floor and no drift lists. -/
def lf : Limits :=
  {
    registerBound := 360000, readyBound := 360000, stopBound := 10000, stopRetry := 30000, probeInterval := 30000,
    launchFailureLimit := 3, launchWindow := 3600000, launchBackoff := 2000, launchBackoffDoublings := 5,
    launchBackoffMax := 64000, controllerRetryFirst := 60000, controllerRetryMax := 1800000,
    controllerSessionEnds := 2, podLoadBound := 120000, podLoadSettle := 30000, rateBurst := 1,
    rateExemptAfter := 600000, drainBound := 1800000, opRetryFirst := 60000, opRetryMax := 600000 }

def issueIn (at_ : Core.Time) (k : String) (status : Status) (rank : Int64) (pod : String := "") : Event :=
  { kind := EventIssueFacts, «at» := at_, issueFacts := { issue := k, status, rank, owners := ["arch"], pod } }

def admit (at_ : Core.Time) (k : String) (n : Int64) : Event :=
  { kind := EventAdmitted, «at» := at_, admitted := { issue := k, admission := n } }

def want (at_ : Core.Time) (a k : String) (wants : List Want) : Event :=
  { kind := EventDesired, «at» := at_, desired := { agent := a, issue := k, noPlugin := true, wants } }

def boot (at_ : Core.Time) (a : String) (launch : Int64) : List Event :=
  [{ kind := EventRegistered, «at» := at_, registered := { agent := a, launch, session := "s-" ++ a } },
   { kind := EventReady, «at» := at_, ready := { agent := a, launch } }]

def work (at_ : Core.Time) (a : String) (w : Work) : Event := { kind := EventWork, «at» := at_, agent := a, work := w }

def stepWant : List Want := [{ reason := ReasonStep, ref := "T1" }]

def podSeen (at_ : Core.Time) (k pod uid volume : String) : Event :=
  { kind := EventPodSeen, «at» := at_, podSeen := { issue := k, pod, podUID := uid, volume } }

/-- The copy's `step` with `apply` in place of `Ctx.apply`, so a fault puts today's rule for one
event back. -/
def stepWith (apply : Ctx → Event → Ctx) : StepFn := fun l s e =>
  let c : Ctx := { l, s := { s with now := max s.now e.at } }
  let c := apply c.expire e
  let c := Ctx.settle (3 * c.s.agents.length + 2 * c.s.issues.length + 2) c
  let c := c.tellFacts.updateAlarm
  (c.s, c.out)

/-- `saved` with `recapture` in place of `Ctx.recapture`. -/
def savedWith (recapture : Ctx → String → Target → Ctx) (c : Ctx) (ev : Saved) : Ctx :=
  match c.s.opOf ev.effect PhaseSaving with
  | some is =>
    if !is.op.back && ev.moved then recapture (c.modOp is.key fun o => { o with effect := 0 }) is.key ev.live
    else c.saved ev
  | none => c

/-- `released` with `recapture` in place of `Ctx.recapture`. -/
def releasedWith (recapture : Ctx → String → Target → Ctx) (c : Ctx) (ev : Released) : Ctx :=
  match c.s.opOf ev.effect PhaseReleasing with
  | some is =>
    if !is.op.back && ev.outcome == ReleaseMoved then
      recapture (c.modOp is.key fun o => { o with effect := 0 }) is.key ev.live
    else c.released ev
  | none => c

/-- `apply` with `saved` and `released` results taken by `savedWith` and `releasedWith`. -/
def applyRecapture (recapture : Ctx → String → Target → Ctx) (c : Ctx) (e : Event) : Ctx :=
  if e.kind == EventSaved then
    let (c, ok) := c.takePending e.saved.effect
    if ok then savedWith recapture c e.saved else c
  else if e.kind == EventReleased then
    let (c, ok) := c.takePending e.released.effect
    if ok then releasedWith recapture c e.released else c
  else c.apply e

/-- Issue `I`, admitted with its pod `p` and volume `v`, moves to backlog; no agent works, so its
park saves the pod at once. -/
def keptPrefix : List Event :=
  [issueIn 1 "I" Workflow 1 "p", podSeen 1 "I" "p" "u" "v", admit 2 "I" 7, issueIn 3 "I" Backlog 1 "p"]

end Sessions.Faults
