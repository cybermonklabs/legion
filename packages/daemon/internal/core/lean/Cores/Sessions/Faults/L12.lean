import Cores.Sessions.Faults.Common

/-!
# Planted faults L12: a relaunch of a claim that owes no work, and one out of rank order

Today's rules: `displaced` (`supervise/repoint.go`) relaunches every claim a gone pod displaced,
with no test for owed work; `WakeQueue` (`supervise/wake_place.go`) puts an ordinary displacement in
the second queue, behind every other start. `stepOwed` puts the first back after the copy's step;
`stepQueue` is the copy's step with the line ordered by displacement first. Each sequence refutes
`relaunch_only_desired`; the unchanged step keeps it on the same sequence.
-/

namespace Sessions.Faults.L12

/-- Each agent the pod loss ended that the step left down is launched again. -/
def displaced (e : Event) (r : State × List Effect) : State × List Effect :=
  if e.kind != EventPodEnded then r
  else e.podEnded.ended.foldl (fun (r : State × List Effect) x =>
    match r.1.agent? x.agent with
    | some a =>
      if a.proc != ProcDown then r
      else
        let id := r.1.lastEffect + 1
        ({ r.1 with lastEffect := id, agents := r.1.agents.map fun b =>
            if b.key == a.key then { b with proc := ProcLaunching, launch := b.launch + 1, effect := id } else b },
          r.2 ++ [{
            id, kind := EffectStartSession,
            startSession := { agent := a.key, launch := a.launch + 1, issue := a.issue } }])
    | none => r) r

def stepOwed : StepFn := fun l s e => displaced e (step l s e)

/-- The worker's step ends while its launch is in progress; then its pod goes. -/
def owedPrefix : List Event :=
  [issueIn 1 "I" Workflow 1, admit 1 "I" 7, want 1 "w" "I" stepWant,
   want 4 "w" "I" []]

def podLoss : Event :=
  { kind := EventPodEnded, «at» := 5, podEnded := { pod := "p", ended := [{ agent := "w", launch := 1, cause := "gone" }] } }

theorem owed_refutes : ¬ RelaunchOnlyDesired stepOwed := by
  intro h
  have h1 := (h lf _ podLoss (reach_of_events stepOwed lf owedPrefix)).1
  revert h1
  decide +kernel

theorem owed_valid : ((step lf (runState step lf {} owedPrefix) podLoss).2.filter
    (·.kind == EffectStartSession)).length = 0 := by
  decide +kernel

/-! ## The second queue: displacement before rank -/

def queueLt (s : State) (x y : Agent) : Bool :=
  decide (flag x.recover < flag y.recover) || (flag x.recover == flag y.recover && s.lineLt x y)

def _root_.Sessions.Ctx.lineQ (c : Ctx) : Ctx :=
  let waiting := sortBy (queueLt c.s) (c.s.agents.filter (·.proc == ProcWaiting)) |>.map (·.key)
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

def _root_.Sessions.Ctx.reconcileQ (c : Ctx) : Ctx :=
  let c := (c.s.issues.map (·.key)).foldl Ctx.opStep c
  let c := c.openReplacements
  let c := (c.s.agents.map (·.key)).foldl (fun c k => (c.markOwed k).agentRule k) c
  c.lineQ.wakeDue

def _root_.Sessions.Ctx.settleQ : Nat → Ctx → Ctx
  | 0, c => c
  | n + 1, c =>
    let c' := c.reconcileQ
    if c'.s == c.s then c' else Ctx.settleQ n c'

def stepQueue : StepFn := fun l s e =>
  let c : Ctx := { l, s := { s with now := max s.now e.at } }
  let c := c.expire.apply e
  let c := Ctx.settleQ (3 * c.s.agents.length + 2 * c.s.issues.length + 2) c
  let c := c.tellFacts.updateAlarm
  (c.s, c.out)

/-- One start a minute. -/
def lr : Limits := { lf with ratePerMinute := 1 }

/-- One launch ends on the rank-1 issue; both issues then wait for the next token. -/
def queuePrefix : List Event :=
  [issueIn 1 "I1" Workflow 1, issueIn 1 "I2" Workflow 2, admit 1 "I1" 7, admit 1 "I2" 8,
   want 1 "b" "I1" stepWant, want 3 "a" "I2" stepWant,
   { kind := EventEnded, «at» := 4, ended := { agent := "b", launch := 1, cause := "gone", outside := true } }]

def nextToken : Event := { kind := EventTick, «at» := 60001 }

theorem queue_refutes : ¬ RelaunchOnlyDesired stepQueue := by
  intro h
  have h1 := (h lr _ nextToken (reach_of_events stepQueue lr queuePrefix)).2
  revert h1
  decide +kernel

/-- The unchanged step gives the token to the rank-1 issue's displaced agent. -/
theorem queue_valid : ((step lr (runState step lr {} queuePrefix) nextToken).2.filter
    (·.kind == EffectStartSession)).map (·.startSession.agent) = ["b"] := by
  decide +kernel

/-- info: 'Sessions.Faults.L12.owed_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_refutes

/-- info: 'Sessions.Faults.L12.owed_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_valid

/-- info: 'Sessions.Faults.L12.queue_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms queue_refutes

/-- info: 'Sessions.Faults.L12.queue_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms queue_valid

end Sessions.Faults.L12
