import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a2.WaitRegistration

open Engine.V6 TimedFleet RuleRunner

private abbrev action (event : V6.Event) : TimedFleet.Event := .base (.engine (.engine event))

private def replaceWorld (s : RuleRunner.State) (event : TimedFleet.Event) (w : World) : RuleRunner.State :=
  let t := { s.fleet with fleet := { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := w } } }
  { s with fleet := t, native := s.native.captureFleet s.fleet event t }

private def askWritten (s : RuleRunner.State) (ask : PersonAsk) (id : Nat) (attempt : SessionId) :=
  let w := world s
  replaceWorld s (action (.authorAsk id attempt)) { w with agents := { w.agents with
    personAskIntents := put w.agents.personAskIntents id (some ask) } }

private def askCommitted (s : RuleRunner.State) (ask : PersonAsk) (id : Nat) :=
  let w := world s
  replaceWorld s (action (.commitAsk id)) { w with dispatch := { w.dispatch with
    personAsks := put w.dispatch.personAsks id (some ask) } }

private def waitingDeclared (s : RuleRunner.State) (key : EscalationKey) (id : Nat) (attempt : SessionId) :=
  let w := world s
  replaceWorld s (action (.declarePersonWait key.issue id attempt)) { w with agents := { w.agents with
    personWaitIntents := put w.agents.personWaitIntents key.issue (some id) } }

private def waitingAccepted (s : RuleRunner.State) (key : EscalationKey) (id : Nat) :=
  let w := world s
  replaceWorld s (action (.acceptPersonWait key.issue)) { w with daemon := { w.daemon with
    personWaits := put w.daemon.personWaits key.issue (some id) } }

def registered (s : RuleRunner.State) (ask : PersonAsk) (id : Nat) (attempt : SessionId) : RuleRunner.State :=
  waitingAccepted (waitingDeclared (askCommitted (askWritten s ask id attempt) ask id) ask.key id attempt) ask.key id

private inductive WaitEdge : TimedFleet.Event → Prop where
  | author (id attempt) : WaitEdge (action (.authorAsk id attempt))
  | commit (id) : WaitEdge (action (.commitAsk id))
  | declare (i id attempt) : WaitEdge (action (.declarePersonWait i id attempt))
  | accept (i) : WaitEdge (action (.acceptPersonWait i))

private theorem lift {s : RuleRunner.State} {owner event w}
    (edge : TimedFleet.Step s.fleet owner event (replaceWorld s event w).fleet)
    (kind : WaitEdge event) (cfg : s.native.limits = some {})
    (noGap : s.gap = none) (unattached : s.modeIssue = none)
    (permit : Original.permitsNativeFleet s event (replaceWorld s event w).fleet)
    (drain : s.native.drain.permitsFleet s.fleet event (replaceWorld s event w).fleet .original) :
    RuleRunner.Step Original s owner (.fleet event) (replaceWorld s event w) := by
  refine .fleet _ (.native edge) (by intro i tracked; rw [unattached] at tracked; cases tracked) noGap
    (by cases kind <;> trivial) (.inl rfl) permit ?_
  rw [Rules.permitsDrainFleet, cfg]
  exact drain

private theorem unchangedRows (s : RuleRunner.State) {e : TimedFleet.Event} {t : TimedFleet.State}
    (rows : (NativeDrain.world t).dispatch.issues = (world s).dispatch.issues)
    (queue : ∀ i addr, NativeDrain.captureQueue s.native.drain s.fleet t e i addr = none)
    (commit : ∀ i addr, NativeDrain.captureCommit s.fleet t e i addr = false) :
    s.native.drain.permitsFleet s.fleet e t .original := by
  refine ⟨fun i x found => ⟨x, (congrFun rows i).trans found, rfl, rfl⟩, ?_, ?_⟩
  · intro i addr effect offered
    rw [queue] at offered
    cases offered
  · intro i addr recorded
    rw [commit] at recorded
    cases recorded

private theorem captureKeepsControl (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) :
    (s.native.captureFleet s.fleet e t).drain.control = s.native.drain.control := by
  unfold NativeState.captureFleet
  split <;> rfl

private theorem captureKeepsStart (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State)
    (kind : WaitEdge e) (i id : Nat) :
    ((s.native.captureFleet s.fleet e t).drain.rows i).effects (.start, id) =
      (s.native.drain.rows i).effects (.start, id) := by
  have untouched : NativeDrain.captureQueue s.native.drain s.fleet t e i (.start, id) = none := by
    cases kind <;> rfl
  unfold NativeState.captureFleet
  split <;> simp [NativeDrain.State.afterFleet, untouched]

structure Cut (s : RuleRunner.State) (ask : PersonAsk) (id : Nat) (attempt : SessionId) : Prop where
  config : s.native.limits = some {}
  noGap : s.gap = none
  detached : s.modeIssue = none
  quiet : s.native.pendingInput = none
  row : ∃ x, (world s).dispatch.issues ask.key.issue = some x ∧ ask.key = x.key ask.key.issue ∧ x.active
  priorIntent : (world s).agents.personAskIntents id = none
  noAsk : (world s).dispatch.personAsks id = none
  noAnswer : (world s).dispatch.personAnswers id = none
  noWait : (world s).daemon.personWaits ask.key.issue = none
  reader : (world s).currentArchitect ask.key attempt
  writtenSlot : ask.key.issue ∈ (world s).daemon.slots
  held : (fleet s).hasAdmittedSlot ask.key
  writer : Original.permitsWaitWriter s ask.key attempt
  askBlank : (s.native.drain.rows ask.key.issue).effects (.personAsk, id) = none
  receiptBlank : (s.native.drain.rows ask.key.issue).receipts (.personAsk, id) = none
  dispositionBlank : (s.native.drain.rows ask.key.issue).dispositions (.personAsk, id) = none
  noControl : s.native.drain.control ask.key.issue = none

private theorem acceptOpenWait {s : RuleRunner.State} {ask : PersonAsk} {id : Nat}
    (sent : (world s).agents.personWaitIntents ask.key.issue = some id)
    (openAsk : (world s).dispatch.personAsks id = some ask)
    (fresh : (world s).daemon.personWaits ask.key.issue = none)
    (current : s.fleet.current ask.key) (held : (fleet s).hasAdmittedSlot ask.key)
    (config : s.native.limits = some {}) (unbuffered : s.native.pendingInput = none)
    (noGap : s.gap = none) (detached : s.modeIssue = none) :
    RuleRunner.Step Original s .daemon (.fleet (action (.acceptPersonWait ask.key.issue)))
      (waitingAccepted s ask.key id) := by
  let t := waitingAccepted s ask.key id
  have accepted : (world t).daemon.personWaits ask.key.issue = some id := by
    change put (world s).daemon.personWaits ask.key.issue (some id) ask.key.issue = _
    simp [put]
  have step : TimedFleet.Step s.fleet .daemon (action (.acceptPersonWait ask.key.issue)) t.fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.acceptPersonWait _ ask.key.issue id sent fresh) rfl) trivial trivial) trivial trivial
  refine lift step (.accept ask.key.issue) config noGap detached ?_ ?_
  · simp only [Rules.permitsNativeFleet, config, action]
    exact ⟨by simp [Rules.allowsNormal, unbuffered], id, ask, sent, openAsk, rfl, accepted, current, held⟩
  · exact unchangedRows s rfl (by rintro _ ⟨kind, _⟩; cases kind <;> rfl)
      (by rintro _ ⟨kind, _⟩; cases kind <;> rfl)

/-- The architect authors the ask, Dispatch commits it, and only the
actual daemon acceptance starts the unanswered wait. -/
theorem registers {s : RuleRunner.State} {ask : PersonAsk} {id : Nat} {attempt : SessionId}
    (cut : Cut s ask id attempt) :
    let a := askWritten s ask id attempt
    let c := askCommitted a ask id
    let d := waitingDeclared c ask.key id attempt
    let w := registered s ask id attempt
    RuleRunner.Step Original s .agent (.fleet (action (.authorAsk id attempt))) a ∧
    RuleRunner.Step Original a .dispatch (.fleet (action (.commitAsk id))) c ∧
    RuleRunner.Step Original c .agent (.fleet (action (.declarePersonWait ask.key.issue id attempt))) d ∧
    RuleRunner.Step Original d .daemon (.fleet (action (.acceptPersonWait ask.key.issue))) w ∧
    (world w).openPersonWait ask.key := by
  let key := ask.key
  let a := askWritten s ask id attempt
  let c := askCommitted a ask id
  let d := waitingDeclared c key id attempt
  let w := registered s ask id attempt
  obtain ⟨row, found, current, isActive⟩ := cut.row
  have currentKey : s.fleet.current key := ⟨row, found, current, isActive⟩
  have normal : Original.allowsNormal s.native := by simp [Rules.allowsNormal, cut.quiet]
  have wrote : (world a).agents.personAskIntents id = some ask := by
    change put (world s).agents.personAskIntents id (some ask) id = _
    simp [put]
  have committed : (world c).dispatch.personAsks id = some ask := by
    change put (world s).dispatch.personAsks id (some ask) id = _
    simp [put]
  have declared : (world d).agents.personWaitIntents key.issue = some id := by
    change put (world s).agents.personWaitIntents key.issue (some id) key.issue = _
    simp [put]
  have accepted : (world w).daemon.personWaits key.issue = some id := by
    change put (world s).daemon.personWaits key.issue (some id) key.issue = _
    simp [put]
  have stepAuthor : TimedFleet.Step s.fleet .agent (action (.authorAsk id attempt)) a.fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.authorAsk _ id row.custody.architect attempt ask row found rfl current cut.priorIntent cut.reader cut.writtenSlot)
      rfl) trivial trivial) trivial trivial
  have stepCommit : TimedFleet.Step a.fleet .dispatch (action (.commitAsk id)) c.fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.commitAsk _ id ask row wrote found current cut.noAsk) rfl)
      trivial trivial) trivial trivial
  have stepDeclare : TimedFleet.Step c.fleet .agent (action (.declarePersonWait key.issue id attempt)) d.fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.declarePersonWait _ id row.custody.architect attempt ask row committed found rfl current cut.reader cut.writtenSlot)
      rfl) trivial trivial) trivial trivial
  have acceptedEdge : RuleRunner.Step Original d .daemon (.fleet (action (.acceptPersonWait key.issue))) w :=
    acceptOpenWait (s := d) (ask := ask) declared committed cut.noWait currentKey cut.held
      cut.config cut.quiet cut.noGap cut.detached
  let stamp : OpaqueModeDrain.Effect := ⟨id, .personAsk, NativeDrain.issueMode row, row.modeEpoch⟩
  have stampAt : ∀ i j, NativeDrain.captureQueue s.native.drain s.fleet a.fleet
      (action (.authorAsk id attempt)) i (.personAsk, j) =
      if j = id ∧ i = key.issue then some stamp else none := by
    intro i j
    change (if decide (id = j ∧ (world s).agents.personAskIntents j = none) &&
        ((world a).agents.personAskIntents j).any (fun x => decide (x.key.issue = i)) then
      ((world s).dispatch.issues i).map (fun x => (⟨j, .personAsk, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect))
      else none) = _
    by_cases request : j = id
    · subst j
      by_cases issue : i = key.issue
      · subst i
        simp [cut.priorIntent, wrote, found, stamp, key]
      · simp [cut.priorIntent, wrote, issue, Ne.symm issue, key]
    · simp [request, Ne.symm request]
  have authorDrain : s.native.drain.permitsFleet s.fleet (action (.authorAsk id attempt)) a.fleet .original := by
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, j⟩ effect queued
      cases kind <;> try cases queued
      rw [stampAt] at queued
      split at queued
      · rename_i matched
        obtain ⟨rfl, rfl⟩ := matched
        have same := Option.some.inj queued
        subst effect
        refine ⟨rfl, cut.askBlank, row, found, ?_⟩
        change (s.native.drain.ledger s.fleet key.issue).activeAt row stamp
        have rowAt : (NativeDrain.world s.fleet).dispatch.issues key.issue = some row := found
        unfold NativeDrain.Ledger.activeAt NativeDrain.State.ledger
        rw [cut.noControl, rowAt]
        exact ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
      · cases queued
    · rintro _ ⟨kind, _⟩ wrote
      cases kind <;> cases wrote
  have aControl : a.native.drain.control = s.native.drain.control := captureKeepsControl s _ _
  have cControl : c.native.drain.control = s.native.drain.control :=
    (captureKeepsControl a _ _).trans aControl
  have aStamp : (a.native.drain.rows key.issue).effects (.personAsk, id) = some stamp := by
    have cfg := cut.config
    change ((s.native.captureFleet s.fleet (action (.authorAsk id attempt)) a.fleet).drain.rows key.issue).effects
      (.personAsk, id) = _
    unfold NativeState.captureFleet
    rw [cfg]
    change (NativeDrain.captureQueue s.native.drain s.fleet a.fleet (action (.authorAsk id attempt))
      key.issue (.personAsk, id)).orElse _ = _
    rw [stampAt]
    simp
  have receiptBefore : (a.native.drain.rows key.issue).receipts (.personAsk, id) = none := by
    change ((s.native.captureFleet s.fleet (action (.authorAsk id attempt)) a.fleet).drain.rows
      key.issue).receipts (.personAsk, id) = none
    unfold NativeState.captureFleet
    rw [cut.config]
    exact cut.receiptBlank
  have dispositionBefore : (a.native.drain.rows key.issue).dispositions (.personAsk, id) = none := by
    change ((s.native.captureFleet s.fleet (action (.authorAsk id attempt)) a.fleet).drain.rows
      key.issue).dispositions (.personAsk, id) = none
    unfold NativeState.captureFleet
    rw [cut.config]
    exact cut.dispositionBlank
  have commitDrain : a.native.drain.permitsFleet a.fleet (action (.commitAsk id)) c.fleet .original := by
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued
      cases kind <;> cases queued
    · rintro i ⟨kind, j⟩ observed
      cases kind <;> try cases observed
      change (decide (id = j ∧ (world s).dispatch.personAsks j = none) &&
        ((world c).dispatch.personAsks j).any (fun x => decide (x.key.issue = i))) = true at observed
      simp only [Bool.and_eq_true] at observed
      have atId := (of_decide_eq_true observed.1).1
      subst j
      have marked := observed.2
      rw [committed] at marked
      have atIssue : i = key.issue := (of_decide_eq_true marked).symm
      subst i
      refine ⟨?_, ?_⟩
      · intro effect present
        have same := Option.some.inj (aStamp.symm.trans present)
        subst effect
        refine ⟨row, found, .inl ?_, receiptBefore, dispositionBefore, trivial⟩
        unfold NativeDrain.Ledger.activeAt NativeDrain.State.ledger
        have atRow : (NativeDrain.world a.fleet).dispatch.issues key.issue = some row := found
        rw [aControl, cut.noControl, atRow]
        exact ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
      · intro missing
        rw [aStamp] at missing
        cases missing
  have declareWriter : Original.permitsWaitWriter c key attempt := by
    have stampFrame : (c.native.drain.rows key.issue).effects (.start, attempt) =
        (s.native.drain.rows key.issue).effects (.start, attempt) :=
      (captureKeepsStart a _ _ (.commit id) key.issue attempt).trans
        (captureKeepsStart s _ _ (.author id attempt) key.issue attempt)
    have controlFrame :
        (c.native.drain.ledger c.fleet key.issue).toControl = (s.native.drain.ledger s.fleet key.issue).toControl := by
      unfold NativeDrain.State.ledger
      rw [cControl]
      rfl
    rcases cut.writer with ⟨decider, authorized⟩ | fault
    · left
      constructor
      · obtain ⟨x, seen, same, stepless, phase, mode⟩ := decider
        exact ⟨x, seen, same, stepless, (congrArg NativeDrain.Control.phase controlFrame).trans phase,
          (congrArg NativeDrain.Control.epoch controlFrame).trans mode⟩
      · rw [stampFrame, congrArg NativeDrain.Control.epoch controlFrame]
        exact authorized
    · cases fault
  have aCfg : a.native.limits = some {} := cut.config
  have cCfg : c.native.limits = some {} := cut.config
  refine ⟨lift stepAuthor (.author id attempt) cut.config cut.noGap cut.detached ?_ authorDrain,
    lift stepCommit (.commit id) aCfg cut.noGap cut.detached ?_ commitDrain,
    lift stepDeclare (.declare key.issue id attempt) cCfg cut.noGap cut.detached ?_ ?_,
    acceptedEdge,
    ⟨id, ask, accepted, committed, rfl, cut.noAnswer⟩⟩
  · simp only [Rules.permitsNativeFleet, action, cut.config]
    exact ⟨normal, ask, wrote, currentKey, cut.held, cut.reader, cut.writer⟩
  · change Original.permitsNativeFleet a (action (.commitAsk id)) c.fleet
    unfold Rules.permitsNativeFleet
    rw [aCfg]
    exact ⟨normal, trivial⟩
  · change Original.permitsNativeFleet c (action (.declarePersonWait key.issue id attempt)) d.fleet
    unfold Rules.permitsNativeFleet
    rw [cCfg]
    exact ⟨normal, ask, committed, rfl, currentKey, cut.held, cut.reader, declareWriter⟩
  · exact unchangedRows c rfl (by rintro _ ⟨kind, _⟩; cases kind <;> rfl)
      (by rintro _ ⟨kind, _⟩; cases kind <;> rfl)

def sample (s : RuleRunner.State) (ask : PersonAsk) (id : Nat) (attempt : SessionId) : Nat → RuleRunner.State
  | 0 => s
  | 1 => askWritten s ask id attempt
  | 2 => askCommitted (askWritten s ask id attempt) ask id
  | 3 => waitingDeclared (askCommitted (askWritten s ask id attempt) ask id) ask.key id attempt
  | _ => registered s ask id attempt

def event (ask : PersonAsk) (id : Nat) (attempt : SessionId) : Nat → RuleRunner.Event
  | 0 => .fleet (action (.authorAsk id attempt))
  | 1 => .fleet (action (.commitAsk id))
  | 2 => .fleet (action (.declarePersonWait ask.key.issue id attempt))
  | _ => .fleet (action (.acceptPersonWait ask.key.issue))

def owner : Nat → Part
  | 0 | 2 => .agent
  | 1 => .dispatch
  | _ => .daemon

theorem sampleStep {s : RuleRunner.State} {ask : PersonAsk} {id : Nat} {attempt : SessionId}
    (cut : Cut s ask id attempt) (n : Nat) (within : n < 4) :
    RuleRunner.Step Original (sample s ask id attempt n) (owner n) (event ask id attempt n)
      (sample s ask id attempt (n + 1)) := by
  rcases n with _ | _ | _ | _ | n
  · exact (registers cut).1
  · exact (registers cut).2.1
  · exact (registers cut).2.2.1
  · exact (registers cut).2.2.2.1
  · omega

#print axioms sample
#print axioms event
#print axioms owner
#print axioms sampleStep

#print axioms Cut
#print axioms registered
#print axioms registers

end Engine.V7.Contracts.Proofs.R12a2.WaitRegistration
