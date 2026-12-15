import Cores.Delivery.Spec

/-!
# `Delivery.Witnesses`: reachable sequences of the delivery copy

Each sequence starts from the empty state under `defaults` (the Go's `Defaults()`) and is evaluated
by `decide +kernel`. They show that the hypotheses of each theorem are met by a reachable state, so
no theorem holds for want of a case. The planted faults (`Cores.Delivery.Faults`) reuse these
events. Each sequence holds at most two agents' sessions: the kernel's evaluation of a step grows
fast with the sessions it walks, and two are enough for every case here (the owner, `ctl`, needs no
session to own an obligation).
-/

namespace Delivery.Witness

open Delivery

instance (s : State) (a : String) : Decidable (Free s a) := by unfold Free; infer_instance
instance (s : State) (a : String) : Decidable (ReadyTask s a) := by unfold ReadyTask; infer_instance
instance (s : State) (a : String) : Decidable (InFlight s a) := by unfold InFlight; infer_instance

/-- `delivery.Defaults()`. -/
def defaults : Limits :=
  { startBound := 900000, deliverBound := 120000, noticeBound := 900000, turnBound := 120000,
    resultBound := 5000, probeInterval := 30000, publishRetry := 30000, promptFailureLimit := 3,
    promptRetireLimit := 2, providerRetryFirst := 30000, providerRetryMax := 600000, stallBounds := [],
    controllerTurnBound := 5400000 }

def worker : String := "LEG-7/implementer"
def other : String := "LEG-7/reviewer"
def ctl : String := "ctl"

/-- What the sessions core tells of a worker that is ready at its launch 1, owned by `ctl`. -/
def readyFacts : Facts :=
  { (default : Facts) with
    launch := 1, ready := true, sendable := true, recipient := true, owner := ctl, owners := [ctl] }

def factsOf (at_ : Core.Time) (agent : String) (f : Facts) : Event :=
  { (default : Event) with kind := EventFacts, «at» := at_, facts := ⟨agent, f⟩ }

def upOf (at_ : Core.Time) (agent : String) : Event :=
  { (default : Event) with kind := EventUp, «at» := at_, up := ⟨agent, 1, ""⟩ }

def taskReadyOf (at_ : Core.Time) (task agent : String) : Event :=
  { (default : Event) with
    kind := EventTaskReady, «at» := at_, taskReady := { (default : TaskReady) with task := task, agent := agent } }

def turnStartedOf (at_ : Core.Time) (agent : String) (frame : Int64) : Event :=
  { (default : Event) with kind := EventTurnStarted, «at» := at_, turn := ⟨agent, 1, ⟨1, frame⟩, false, ""⟩ }

def backgroundOf (at_ : Core.Time) (agent : String) : Event :=
  { (default : Event) with kind := EventActivityReported, «at» := at_, background := ⟨agent, 1, true⟩ }

def connectedOf (at_ : Core.Time) (agent : String) : Event :=
  { (default : Event) with kind := EventConnected, «at» := at_, connected := ⟨agent, 1, 1⟩ }

/-- Both claims of the issue are up and told; the reviewer is in a turn of its own, and its
background job reports running. -/
def otherBusy : List Event :=
  [factsOf 1000 worker readyFacts, upOf 1000 worker, factsOf 1000 other readyFacts, upOf 1000 other,
   connectedOf 1000 other, turnStartedOf 2000 other 1, backgroundOf 2000 other]

/-- The worker's two tasks become ready while the reviewer's turn and report run. -/
def firstTask : Event := taskReadyOf 3000 "T1" worker
def secondTask : Event := taskReadyOf 3000 "T2" worker

def busyState : State := runOf step defaults default otherBusy

set_option maxRecDepth 100000 in
/-- L14's case is reachable: the reviewer is in a turn and its background job reports running. -/
theorem otherBusy_reached :
    (busyState.sessOf other).activity = ActivityTurn ∧ (busyState.sessOf other).background = true ∧
      Free busyState worker := by
  decide +kernel

set_option maxRecDepth 100000 in
/-- The step that makes the worker's task ready renders it, whatever the reviewer does. -/
theorem otherBusy_sends :
    ((step defaults busyState firstTask).2.filter (·.kind == EffectRender)).map (·.render) =
      [⟨worker, "T1", 1⟩] := by
  decide +kernel

set_option maxRecDepth 100000 in
/-- The theorem's hypotheses hold in a reachable state: with a second task ready, the worker may
be sent to and holds a ready task (and the copy has its send under way). -/
theorem otherBusy_ready :
    let s := (step defaults (step defaults busyState firstTask).1 secondTask).1
    Free s worker ∧ ReadyTask s worker ∧ InFlight s worker := by
  decide +kernel

/-- An arbitrary state with two matching notice rows tests that carriage removes only the first. -/
def duplicateNoticeState : St :=
  ⟨defaults,
    { (default : State) with
      notices := [{ (default : Notice) with
        id := "N1"
        to := worker
        phase := NoticeAccepted
        attempt := ⟨1, worker, 1, 0, 0⟩ }]
      owed := [⟨KindNotice, Core.deliveryNoticeSubject worker "N1", 1, ""⟩,
        ⟨KindNotice, Core.deliveryNoticeSubject worker "N1", 2, ""⟩,
        ⟨KindNotice, Core.deliveryNoticeSubject worker "N2", 3, ""⟩] }, []⟩

set_option maxRecDepth 100000 in
/-- The old keep-or-Close-or-Moot invariant is false: the first row disappears and carriage,
not a Close or Moot, reports the end. The later duplicate and unrelated row remain. -/
theorem shown_removes_first_and_reports_carriage :
    let r := duplicateNoticeState.noticeShown ⟨worker, 1, "N1", 1⟩
    r.s.owed = [⟨KindNotice, Core.deliveryNoticeSubject worker "N1", 2, ""⟩,
      ⟨KindNotice, Core.deliveryNoticeSubject worker "N2", 3, ""⟩] ∧
    r.effects.map (·.kind) = [EffectNoticeCarried] ∧
    r.effects.map (·.noticeCarried) = [⟨"N1", worker, 1, Core.deliveryNoticeSubject worker "N1", 1⟩] := by
  decide +kernel

set_option maxRecDepth 100000 in
/-- The same counterexample at the public step boundary, including dispatch and alarm handling. -/
theorem shown_step_removes_first_and_reports_carriage :
    let ev : Event := { (default : Event) with
      kind := EventNoticeShown
      noticeShown := ⟨worker, 1, "N1", 1⟩ }
    let r := step defaults duplicateNoticeState.s ev
    r.1.owed = [⟨KindNotice, Core.deliveryNoticeSubject worker "N1", 2, ""⟩,
      ⟨KindNotice, Core.deliveryNoticeSubject worker "N2", 3, ""⟩] ∧
    r.2.map (·.kind) = [EffectNoticeCarried] ∧
    r.2.map (·.noticeCarried) = [⟨"N1", worker, 1, Core.deliveryNoticeSubject worker "N1", 1⟩] := by
  decide +kernel

/-- info: 'Delivery.Witness.shown_step_removes_first_and_reports_carriage' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms shown_step_removes_first_and_reports_carriage

/-- info: 'Delivery.Witness.shown_removes_first_and_reports_carriage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms shown_removes_first_and_reports_carriage

/-- info: 'Delivery.Witness.otherBusy_reached' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms otherBusy_reached
/-- info: 'Delivery.Witness.otherBusy_sends' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms otherBusy_sends
/-- info: 'Delivery.Witness.otherBusy_ready' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms otherBusy_ready

end Delivery.Witness
