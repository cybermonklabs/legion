import Cores.Sessions.Properties

/-! Scratch: random sequences through the copy, checking each statement's step predicate. Not committed. -/

namespace Sessions.ScratchCheck
open Sessions


structure G where
  seed : UInt64

def G.next (g : G) : G × Nat :=
  let s := g.seed * 6364136223846793005 + 1442695040888963407
  (⟨s⟩, (s >>> 33).toNat)

def G.pick (g : G) (n : Nat) : G × Nat := let (g, x) := g.next; (g, x % n)

def G.of {α} [Inhabited α] (g : G) (xs : List α) : G × α := let (g, i) := g.pick xs.length; (g, xs.getD i default)

def G.bool (g : G) : G × Bool := let (g, i) := g.pick 2; (g, i == 0)

def reasons : List String :=
  [ReasonStep, ReasonMerger, ReasonArchitect, ReasonRetro, ReasonCheck, ReasonController, ReasonNotice]

def G.wants (g : G) : G × List Want := Id.run do
  let mut g := g
  let mut ws : List Want := []
  for r in reasons do
    let (g', b) := g.pick 3
    g := g'
    if b == 0 then ws := ws ++ [{ reason := r, ref := "T1" }]
  return (g, ws)

def agentIssue (a : String) : String := if a == "a" then "I1" else if a == "b" then "I2" else ""

def launchOf (s : State) (a : String) : Int64 := ((s.agent? a).map (·.launch)).getD 0

def target (g : G) : G × Target :=
  let (g, p) := g.of ["", "p1", "p2"]
  let (g, u) := g.of ["", "u1", "u2"]
  let (g, v) := g.of ["", "v1"]
  (g, { pod := p, podUID := u, volume := v })

def gen (g : G) (s : State) : G × Event := Id.run do
  let (g, k) := g.pick 26
  let (g, dt) := g.of [0, 0, 1, 1000, 60000, 600000, 1800001, 3600000]
  let at_ := s.now + dt
  let (g, iss) := g.of ["I1", "I2"]
  let (g, ag) := g.of ["a", "b", "c"]
  let (g, b1) := g.bool
  let (g, b2) := g.bool
  match k with
  | 0 | 1 =>
    let (g, st) := g.of [Workflow, Workflow, Backlog, Closed]
    let (g, pod) := g.of ["", "p1"]
    return (g, { kind := EventIssueFacts, «at» := at_, issueFacts := { issue := iss, status := st, rank := 1, owners := ["a"], pod } })
  | 2 =>
    let (g, n) := g.pick 4
    return (g, { kind := EventAdmitted, «at» := at_, admitted := { issue := iss, admission := n.toInt64 } })
  | 3 | 4 =>
    let (g, ws) := g.wants
    let i := if b1 && ag == "b" then "I1" else agentIssue ag
    let d : Desired := { agent := ag, issue := i, noPlugin := true, wants := ws, taskStopped := b2 && b1 }
    return (g, { kind := EventDesired, «at» := at_, desired := d })
  | 5 =>
    let (g, t) := target g
    return (g, { kind := EventPodSeen, «at» := at_, podSeen := { issue := iss, pod := t.pod, podUID := t.podUID, volume := t.volume } })
  | 6 =>
    let ended : List Ended := (["a", "b", "c"].filter fun a => a != ag).map fun a =>
      { agent := a, launch := launchOf s a, cause := "gone" }
    return (g, { kind := EventPodEnded, «at» := at_, podEnded := { pod := "p1", ended } })
  | 7 => return (g, { kind := EventRegistered, «at» := at_, registered := { agent := ag, launch := launchOf s ag, session := "s" } })
  | 8 => return (g, { kind := EventReady, «at» := at_, ready := { agent := ag, launch := launchOf s ag } })
  | 9 => return (g, { kind := EventEnded, «at» := at_, ended := { agent := ag, launch := launchOf s ag, cause := "died", outside := b1 } })
  | 10 => return (g, { kind := if b1 then EventNeed else EventNoNeed, «at» := at_, need := { agent := ag, ref := "N1" } })
  | 11 => return (g, { kind := EventReplacePod, «at» := at_, replacePod := { issue := iss, reason := if b1 then "ask" else "" } })
  | 12 =>
    let uid := ((s.issue? iss).map (·.podUID)).getD ""
    let (g, ks) := g.of [["floor"], ["roles"], ["minor"], [], ["floor", "minor"]]
    return (g, { kind := EventDrift, «at» := at_, drift := { issue := iss, podUID := if b1 then uid else "u9", kinds := ks } })
  | 13 => return (g, { kind := EventPauseSet, «at» := at_, paused := b1 })
  | 14 | 15 =>
    let (g, w) := g.of ["w1", "w2", "x/y"]
    let (g, f) := g.of [0, 60000, 600000]
    return (g, { kind := EventWaitDeclared, «at» := at_, waitDeclared := { wait := w, agent := ag, run := "r", «for» := f } })
  | 16 =>
    let (g, c) := g.of [WaitEndedTask, WaitEndedNews, WaitEndedFresh, WaitEndedRunEnd, "bogus"]
    let (g, w) := g.of ["", "w1", "w2"]
    return (g, { kind := EventWaitEnded, «at» := at_, waitEnded := { agent := if b2 then "" else ag, wait := w, cause := c } })
  | 17 =>
    let (g, w) := g.of (s.waits ++ [{ agent := ag, id := "w1", episode := 1 }])
    return (g, { kind := EventWorkPoint, «at» := max at_ w.until, workPoint := { kind := KindWait, subject := waitSubject w, episode := w.episode } })
  | 18 | 19 | 20 =>
    let (g, p) := g.of (s.pending ++ [{ id := 99, kind := EffectStartSession }])
    let (g, t) := target g
    let (g, o) := g.of [true, true, false]
    let id := p.id
    let k := p.kind
    if k == EffectStartSession then
      if b1 then return (g, { kind := EventSpawned, «at» := at_, spawned := { effect := id, pod := "p1", podUID := "u1" } })
      else
        let (g, fct) := g.of [FactRefused, FactStoreUnavailable, FactLookupUnavailable, FactSessionMissing]
        return (g, { kind := EventStartRefused, «at» := at_, startRefused := { effect := id, fact := fct } })
    else if k == EffectStopSession then
      let (g, out) := g.of [StopStopped, StopAbsent, StopRefused]
      return (g, { kind := EventStopped, «at» := at_, stopped := { effect := id, outcome := out } })
    else if k == EffectFreezePod then
      return (g, { kind := EventFrozen, «at» := at_, frozen := { effect := id, ok := o, moved := b2 && b1, live := t } })
    else if k == EffectThawPod then
      return (g, { kind := EventThawed, «at» := at_, thawed := { effect := id, moved := b2 && b1, live := t } })
    else if k == EffectSaveWork then
      return (g, { kind := EventSaved, «at» := at_, saved := { effect := id, ok := o, moved := b2 && b1, live := t } })
    else if k == EffectReleasePod then
      let (g, out) := g.of [ReleaseReleased, ReleaseReleased, ReleaseUnsaved, ReleaseFailed, ReleaseMoved]
      return (g, { kind := EventReleased, «at» := at_, released := { effect := id, outcome := out, live := t } })
    else if k == EffectRestoreWork then
      return (g, { kind := EventRestored, «at» := at_, restored := { effect := id, ok := o, pod := "p2", podUID := "u2", volume := "v1" } })
    else return (g, { kind := EventDropped, «at» := at_, effect := id })
  | 21 => return (g, { kind := EventWork, «at» := at_, agent := ag, work := { busy := b1, owes := b2, quiet := !b1 } })
  | 22 => return (g, { kind := EventStopAsked, «at» := at_, asked := { agent := ag, «by» := "p" } })
  | 23 => return (g, { kind := EventReleaseKept, «at» := at_, releaseKept := { issue := iss, «by» := "p" } })
  | 24 =>
    let (g, p) := g.of (s.pending ++ [{ id := 99 }])
    return (g, { kind := EventBegin, «at» := at_, effect := p.id })
  | _ => return (g, { kind := EventTick, «at» := at_ })

def lim (g : G) : G × Limits :=
  let (g, r) := g.of [0, 0, 1]
  (g, {
    registerBound := 360000, readyBound := 360000, stopBound := 10000, stopRetry := 30000, probeInterval := 30000,
    launchFailureLimit := 3, launchWindow := 3600000, launchBackoff := 2000, launchBackoffDoublings := 5,
    launchBackoffMax := 64000, controllerRetryFirst := 60000, controllerRetryMax := 1800000,
    controllerSessionEnds := 2, podLoadBound := 120000, podLoadSettle := 30000, rateBurst := 1, ratePerMinute := r,
    rateExemptAfter := 600000, drainBound := 1800000, opRetryFirst := 60000, opRetryMax := 600000,
    breakingDrift := ["floor"], startWaitDrift := ["roles"] })

/-- The first failing clause of each statement on one seed: (seed, event index, statement). -/
def checkSeed (seed : Nat) (n : Nat) : List (Nat × Nat × String) := Id.run do
  let mut g : G := ⟨seed.toUInt64 * 7919 + 13⟩
  let (g', l) := lim g
  g := g'
  let mut s : State := {}
  let mut out : List (Nat × Nat × String) := []
  let mut seen : List String := []
  for i in [0:n] do
    let (g', e) := gen g s
    g := g'
    let r := step l s e
    let checks : List (String × Bool) :=
      [("plan", decide (PlanTrackedStep s e r)), ("nips", decide (NoIdlePodStopStep l s e r)),
       ("relaunch", decide (RelaunchOnlyDesiredStep l s e r)), ("slot", decide (SlotHoldersJustifiedStep s e r)),
       ("c5", decide (C5WaitsStep s e r))]
    for (name, ok) in checks do
      if !ok && !seen.contains name then
        out := out ++ [(seed, i, name)]
        seen := seen ++ [name]
    s := r.1
  return out

end Sessions.ScratchCheck
