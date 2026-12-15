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
  have h1 := (h.2 lf _ podLoss (reach_of_events stepOwed lf owedPrefix)).1
  revert h1
  decide +kernel

theorem owed_valid : ((step lf (runState step lf {} owedPrefix) podLoss).2.filter
    (·.kind == EffectStartSession)).length = 0 := by
  decide +kernel

def owedReadyPrefix : List Event :=
  owedPrefix.take 3 ++ boot 2 "w" 1 ++
    [work 3 "w" { busy := true, owes := true }] ++ owedPrefix.drop 3

private def owedReadyState : State := {
  now := 4, lastEffect := 9, lastSeq := 1,
  issues := [{ key := "I", status := Workflow, admission := 7, rank := 1, owners := ["arch"] }],
  agents := [{ key := "w", issue := "I", noPlugin := true, proc := ProcReady, launch := 1, effect := 1,
               conversation := { session := "s-w" }, mode := "spawn", work := { busy := true, owes := true },
               told := { launch := 1, ready := true, recipient := true, owner := "arch", owners := ["arch"] } }],
  pending := [{ id := 1, kind := EffectStartSession }]
}

private theorem owedReadyFaultState : runState stepOwed lf {} owedReadyPrefix = owedReadyState := by decide +kernel
private theorem owedReadyGoodState : runState step lf {} owedReadyPrefix = owedReadyState := by decide +kernel

theorem owed_ready_refutes : ¬ RelaunchOnlyDesired stepOwed := by
  intro h
  have h1 := (h.2 lf _ podLoss (reach_of_events stepOwed lf owedReadyPrefix)).1
  rw [owedReadyFaultState] at h1
  revert h1
  decide +kernel

theorem owed_ready_valid : ((step lf (runState step lf {} owedReadyPrefix) podLoss).2.filter
    (·.kind == EffectStartSession)).length = 0 := by
  rw [owedReadyGoodState]
  decide +kernel

/-- info: 'Sessions.Faults.L12.owed_ready_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_ready_refutes

/-- info: 'Sessions.Faults.L12.owed_ready_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_ready_valid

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
  have h1 := (h.2 lr _ nextToken (reach_of_events stepQueue lr queuePrefix)).2.1
  revert h1
  decide +kernel

/-- The unchanged step gives the token to the rank-1 issue's displaced agent. -/
theorem queue_valid : ((step lr (runState step lr {} queuePrefix) nextToken).2.filter
    (·.kind == EffectStartSession)).map (·.startSession.agent) = ["b"] := by
  decide +kernel

private def queueReadyFirst : List Event :=
  [issueIn 1 "I1" Workflow 1, issueIn 1 "I2" Workflow 2, admit 1 "I1" 7, admit 1 "I2" 8,
   want 1 "b" "I1" stepWant]

private def queueReadyRest : List Event :=
  boot 2 "b" 1 ++ [want 3 "a" "I2" stepWant,
    { kind := EventEnded, «at» := 4, ended := { agent := "b", launch := 1, cause := "gone" } }]

private def queueReadyMid : State := {
  now := 1, alarm := 360001, lastEffect := 3, lastSeq := 1,
  issues := [{ key := "I1", status := Workflow, admission := 7, rank := 1, owners := ["arch"] },
             { key := "I2", status := Workflow, admission := 8, rank := 2, owners := ["arch"] }],
  agents := [{ key := "b", issue := "I1", noPlugin := true, wants := [{ reason := ReasonStep, ref := "T1" }],
               proc := ProcLaunching, launch := 1, effect := 1, deadline := 360001, owedSince := 1,
               mode := "spawn", told := { launch := 1, recipient := true, owner := "arch", owners := ["arch"] } }],
  rateTAT := 60001, pending := [{ id := 1, kind := EffectStartSession }]
}

private def queueReadyState : State := {
  now := 4, alarm := 60001, lastEffect := 12, lastSeq := 3,
  issues := [{ key := "I1", status := Workflow, admission := 7, rank := 1, owners := ["arch"] },
             { key := "I2", status := Workflow, admission := 8, rank := 2, owners := ["arch"] }],
  agents := [{ key := "a", issue := "I2", noPlugin := true, wants := [{ reason := ReasonStep, ref := "T1" }],
               proc := ProcWaiting, line := 2, owedSince := 3,
               told := { recipient := true, owner := "arch", owners := ["arch"] } },
             { key := "b", issue := "I1", noPlugin := true, wants := [{ reason := ReasonStep, ref := "T1" }],
               proc := ProcWaiting, launch := 1, line := 3, recover := true, owedSince := 4,
               conversation := { session := "s-b" }, mode := "spawn",
               told := { launch := 1, recipient := true, owner := "arch", owners := ["arch"] } }],
  rateTAT := 60001, pending := [{ id := 1, kind := EffectStartSession }]
}

private theorem queueFaultMid : runState stepQueue lr {} queueReadyFirst = queueReadyMid := by decide +kernel
private theorem queueGoodMid : runState step lr {} queueReadyFirst = queueReadyMid := by decide +kernel
private theorem queueFaultEnd : runState stepQueue lr queueReadyMid queueReadyRest = queueReadyState := by decide +kernel
private theorem queueGoodEnd : runState step lr queueReadyMid queueReadyRest = queueReadyState := by decide +kernel

private theorem runState_append (f : StepFn) (l : Limits) (s : State) (a b : List Event) :
    runState f l s (a ++ b) = runState f l (runState f l s a) b := by
  induction a generalizing s with
  | nil => rfl
  | cons e es ih => simp only [List.cons_append, runState]; exact ih _

theorem queue_ready_refutes : ¬ RelaunchOnlyDesired stepQueue := by
  intro h
  have h1 := (h.2 lr _ nextToken (reach_of_events stepQueue lr (queueReadyFirst ++ queueReadyRest))).2.1
  rw [runState_append, queueFaultMid, queueFaultEnd] at h1
  revert h1
  decide +kernel

theorem queue_ready_valid :
    ((step lr (runState step lr {} (queueReadyFirst ++ queueReadyRest)) nextToken).2.filter
      (·.kind == EffectStartSession)).map (·.startSession.agent) = ["b"] := by
  rw [runState_append, queueGoodMid, queueGoodEnd]
  decide +kernel

/-- info: 'Sessions.Faults.L12.queue_ready_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms queue_ready_refutes

/-- info: 'Sessions.Faults.L12.queue_ready_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms queue_ready_valid

/-- info: 'Sessions.Faults.L12.owed_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_refutes

/-- info: 'Sessions.Faults.L12.owed_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_valid

/-- info: 'Sessions.Faults.L12.queue_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms queue_refutes

/-- info: 'Sessions.Faults.L12.queue_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms queue_valid

end Sessions.Faults.L12
