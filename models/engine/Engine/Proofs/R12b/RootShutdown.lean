import Engine.Proofs.R12b.BlockerFork

namespace Engine.V7.Proofs.R12b.RootShutdown

open Engine.V6 Contracts TimedFleet

noncomputable section

def key : EscalationKey := ⟨0, 0⟩
def working : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
def parked : Issue := working.withStop key (.person 0)
def request : TerminalRequest := .stop key (.person 0) 0 3
def receipt : StopReceipt := ⟨key, .person 0, 1⟩
def res : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩
def submit : TimedFleet.Event := .base (.terminal (.submit 4))
def answer : TimedFleet.Event := .base (.terminal (.answer 4))
def release : TimedFleet.Event := .base (.admission (.release 3))
private def stamp : OpaqueModeDrain.Effect := ⟨4, .terminalRequest, .a2, 0⟩

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

def submitted (s : RuleRunner.State) :=
  capture s submit { s.fleet with fleet := { (fleet s) with
    finalRequests := put (fleet s).finalRequests 4 (some request) } }

def stopped (s : RuleRunner.State) :=
  let a := submitted s
  capture a answer { a.fleet with fleet := { (fleet a) with
    finalReplies := put (fleet a).finalReplies 4 (some .committed)
    engine := { (fleet a).engine with world := (world a).stopFamily key working (.person 0) } } }

def buffered (s : RuleRunner.State) :=
  let a := stopped s
  { a with native := a.native.ingest a.fleet.now (.stopFeed receipt) }

def retired (s : RuleRunner.State) :=
  let a := buffered s
  { a with fleet := NativeTiming.applyStop a.fleet receipt, native := { a.native with pendingInput := none } }

def released (s : RuleRunner.State) := releasedState (retired s) res

structure Context (rules : Rules) (s : RuleRunner.State) : Prop where
  limits : s.native.limits = some {}
  mode : rules.mode = .original
  parent : rules.parent = .original
  ordinaryRelease : rules.admission ≠ .dropsStoppedSlotRelease
  unattached : s.modeIssue = none
  ungapped : s.gap = none
  unbuffered : s.native.pendingInput = none
  row : (world s).dispatch.issues 0 = some working
  active : (s.native.drain.ledger s.fleet 0).activeAt working stamp
  vacant : (s.native.drain.rows 0).effects (.terminalRequest, 4) = none
  noRequest : (fleet s).finalRequests 4 = none
  noReply : (fleet s).finalReplies 4 = none
  effectAt : ((submitted s).native.drain.rows 0).effects (.terminalRequest, 4) = some stamp
  activeAfter : ((submitted s).native.drain.ledger (submitted s).fleet 0).activeAt working stamp
  noDisposition : ((submitted s).native.drain.rows 0).dispositions (.terminalRequest, 4) = none
  noReceipt : ((submitted s).native.drain.rows 0).receipts (.terminalRequest, 4) = none

private theorem lift {rules s p e f} (edge : TimedFleet.Step s.fleet p e f)
    (mode : s.modeIssue = none) (gap : s.gap = none) (config : s.native.limits = some {})
    (original : rules.mode = .original) (parent : rules.parent.keeps e)
    (guard : rules.permitsFleetEvent s e) (native : rules.permitsNativeFleet s e f)
    (drain : s.native.drain.permitsFleet s.fleet e f .original) :
    RuleRunner.Step rules s p (.fleet e) (capture s e f) := by
  have captured : rules.permitsDrainFleet s e f := by rw [RuleRunner.Rules.permitsDrainFleet, config, original]; exact drain
  exact .fleet _ (.native edge)
    (RuleRunner.State.keepsModeAtOfKeepsMode (by intro _ h; rw [mode] at h; cases h))
    gap guard parent native captured

theorem submitStop {rules s} (ctx : Context rules s) :
    RuleRunner.Step rules s .agent (.fleet submit) (submitted s) := by
  let f := (submitted s).fleet
  have authorized : request.submittable (world s) := ⟨working, ctx.row, rfl, rfl, rfl, fun _ h => by cases h⟩
  have actual : TimedFleet.Step s.fleet .agent submit f :=
    .base _ _ _ _ (.terminal _ _ _ _ (.submit _ 4 request ctx.noRequest authorized) trivial) trivial trivial
  apply lift actual ctx.unattached ctx.ungapped ctx.limits ctx.mode (.inl ctx.parent) trivial
  · simp [RuleRunner.Rules.permitsNativeFleet, ctx.limits, submit, RuleRunner.Rules.allowsNormal, ctx.unbuffered]
  · refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      change (if decide (4 = id ∧ (fleet s).finalRequests id = none) &&
        (f.fleet.finalRequests id).any (fun req => decide (req.key.issue = i)) then _ else none) = some effect at queued
      by_cases atId : id = 4
      · subst id
        have pending : f.fleet.finalRequests 4 = some request := rfl
        rw [ctx.noRequest, pending] at queued
        by_cases atIssue : i = 0
        · subst i
          rw [show (NativeDrain.world s.fleet).dispatch.issues 0 = some working from ctx.row] at queued
          have exactEffect : stamp = effect := Option.some.inj queued
          subst effect
          exact ⟨rfl, ctx.vacant, working, ctx.row, ctx.active⟩
        · simp [request, TerminalRequest.key, key, Ne.symm atIssue] at queued
      · simp [Ne.symm atId] at queued
    · rintro _ ⟨kind, _⟩ written; cases kind <;> cases written

theorem commitStop {rules s} (ctx : Context rules s) :
    RuleRunner.Step rules (submitted s) .dispatch (.fleet answer) (stopped s) := by
  let a := submitted s
  let f := (stopped s).fleet
  have found : (world a).dispatch.issues 0 = some working := ctx.row
  have pending : (fleet a).finalRequests 4 = some request := rfl
  have fresh : (fleet a).finalReplies 4 = none := ctx.noReply
  have accepted : TerminalCommit request (world a) (world (stopped s)) :=
    .stop _ key (.person 0) 0 3 working found rfl (Or.inl rfl) rfl rfl (fun _ h => by cases h)
  have actual : TimedFleet.Step a.fleet .dispatch answer f :=
    .base a.fleet .dispatch (.terminal (.answer 4)) f.fleet
      (.terminal a.fleet.fleet .dispatch (.answer 4) f.fleet
        (.accept a.fleet.fleet.terminal 4 request (world (stopped s)) pending fresh accepted) trivial)
      trivial trivial
  have limits : a.native.limits = some {} := ctx.limits
  have quiet : a.native.pendingInput = none := ctx.unbuffered
  apply lift actual ctx.unattached ctx.ungapped limits ctx.mode (.inl ctx.parent) trivial
  · simp [RuleRunner.Rules.permitsNativeFleet, limits, answer, RuleRunner.Rules.allowsNormal, quiet]
  · refine ⟨fun _ _ other => stopFamilyKeepsMode (actor := .person 0) found other, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ captured; cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ recorded
      cases kind <;> try cases recorded
      by_cases atId : id = 4
      · subst id
        have written : f.fleet.finalReplies 4 = some .committed := rfl
        have atIssue : i = 0 := by
          simp only [NativeDrain.captureCommit, answer, fresh, pending, written, Option.any_some] at recorded
          simpa [request, TerminalRequest.key, key, eq_comm] using recorded
        subst i
        refine ⟨?_, fun absent => by rw [ctx.effectAt] at absent; cases absent⟩
        intro effect atEffect
        have exactEffect : stamp = effect := Option.some.inj (ctx.effectAt.symm.trans atEffect)
        subst effect
        exact ⟨working, found, Or.inl ctx.activeAfter, ctx.noReceipt, ctx.noDisposition, trivial⟩
      · simp [NativeDrain.captureCommit, answer, Ne.symm atId] at recorded

theorem takeStop {rules s} (ctx : Context rules s) :
    RuleRunner.Step rules (stopped s) .daemon (.ingress (.stopFeed receipt)) (buffered s) :=
  .ingress _ _ ctx.unbuffered

theorem applyStop {rules s} (ctx : Context rules s) :
    RuleRunner.Step rules (buffered s) .daemon (.applyStop receipt) (retired s) := by
  have noGap : (buffered s).gap = none := ctx.ungapped
  have gap : rules.stopGap (buffered s) = none := by simp [RuleRunner.Rules.stopGap, noGap]
  have view : rules.stopFromView (buffered s) receipt = receipt := by
    simp [RuleRunner.Rules.stopFromView, gap]
  have move := RuleRunner.Step.applyStop (rules := rules) (buffered s) receipt rfl
  simpa only [retired, view, gap, noGap] using move

theorem stoppedRow (s : RuleRunner.State) : (world (stopped s)).dispatch.issues 0 = some parked := by
  simp [stopped, capture, World.stopFamily, put, key, parked]

theorem releasesObsoleteSlot {rules s} (ctx : Context rules s) (held : res ∈ (fleet (retired s)).occupied) :
    RuleRunner.Step rules (retired s) .daemon (.fleet release) (released s) := by
  let old := retired s
  let next := (released s).fleet
  have stopped : (world old).dispatch.issues 0 = some parked := stoppedRow s
  have obsolete : parked.key 0 ≠ key := by decide
  have actual : TimedFleet.Step old.fleet .daemon release next :=
    .base old.fleet .daemon (.admission (.release 3)) next.fleet
      (.admission old.fleet.fleet .daemon (.release 3) next.fleet
        (.release old.fleet.fleet.admission res held (Or.inr ⟨parked, stopped, Or.inl obsolete⟩)) trivial trivial)
      trivial trivial
  have config : old.native.limits = some {} := ctx.limits
  have quiet : old.native.pendingInput = none := rfl
  apply lift actual ctx.unattached ctx.ungapped config ctx.mode (.inl ctx.parent) trivial
  · simp [RuleRunner.Rules.permitsNativeFleet, config, release, RuleRunner.Rules.allowsNormal,
      quiet, ctx.ordinaryRelease]
  · refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote

#print axioms stoppedRow
#print axioms releasesObsoleteSlot
#print axioms Context
#print axioms submitStop
#print axioms commitStop
#print axioms takeStop
#print axioms applyStop

end

end Engine.V7.Proofs.R12b.RootShutdown
