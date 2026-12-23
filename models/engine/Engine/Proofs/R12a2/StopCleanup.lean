import Engine.Proofs.R12a2.CloseCleanup

namespace Engine.V7.Contracts.Proofs.R12a2.StopCleanup

open Engine.V6 TimedFleet RuleRunner

private def actor : StopActor := .person 0
def request : TerminalRequest := .stop CloseCleanup.root actor 0 3
def submit : TimedFleet.Event := .base (.terminal (.submit 8))
def answer : TimedFleet.Event := .base (.terminal (.answer 8))
private def effect : OpaqueModeDrain.Effect := ⟨8, .terminalRequest, .a2, 0⟩

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }

def submitted (s : RuleRunner.State) : RuleRunner.State :=
  let next := { s.fleet.fleet.terminal with outbox := put s.fleet.fleet.finalRequests 8 (some request) }
  capture s submit (s.fleet.afterBase (.terminal (.submit 8)) (s.fleet.fleet.applyTerminal next))

noncomputable def stopped (s : RuleRunner.State) (x : Issue) : RuleRunner.State :=
  let old := s.fleet.fleet.terminal
  let next := { old with
    engine := { old.engine with world := (world s).stopFamily CloseCleanup.root x actor }
    replies := put old.replies 8 (some .committed) }
  capture s answer (s.fleet.afterBase (.terminal (.answer 8)) (s.fleet.fleet.applyTerminal next))

structure Context (rules : Rules) (s : RuleRunner.State) : Prop where
  parent : rules.parent = .original
  mode : rules.mode = .original
  cfg : s.native.limits = some {}
  unattached : s.modeIssue = none
  ungapped : s.gap = none
  quiet : s.native.pendingInput = none

private theorem noAttachment {s : RuleRunner.State} (missing : s.modeIssue = none) (f : TimedFleet.State) :
    s.keepsMode f := by
  intro i impossible
  rw [missing] at impossible
  cases impossible

private theorem nativeAllowed {rules : Rules} {s : RuleRunner.State} (ctx : Context rules s) (f : TimedFleet.State) :
    rules.permitsNativeFleet s submit f ∧ rules.permitsNativeFleet s answer f := by
  have quiet : rules.allowsNormal s.native := by simp [Rules.allowsNormal, ctx.quiet]
  constructor <;> rw [Rules.permitsNativeFleet, ctx.cfg] <;> exact ⟨quiet, trivial⟩

/-- Authoring queues an epoch-zero terminal request on the real issue row. -/
theorem submitStop {rules : Rules} {s : RuleRunner.State} {x : Issue}
    (ctx : Context rules s) (authorized : request.submittable (world s))
    (found : (world s).dispatch.issues 0 = some x) (sameMode : NativeDrain.issueMode x = .a2)
    (vacant : (s.native.drain.rows 0).effects (.terminalRequest, 8) = none)
    (active : (s.native.drain.ledger s.fleet 0).activeAt x effect)
    (fresh : (fleet s).finalRequests 8 = none) :
    RuleRunner.Step rules s .agent (.fleet submit) (submitted s) := by
  let t := (submitted s).fleet
  have raw : TimedFleet.Step s.fleet .agent submit t :=
    .base s.fleet .agent (.terminal (.submit 8)) _ (.terminal _ _ _ _
      (.submit s.fleet.fleet.terminal 8 request fresh authorized) trivial) trivial trivial
  refine .fleet s (.native raw) (noAttachment ctx.unattached _) ctx.ungapped trivial (.inl ctx.parent)
    (nativeAllowed ctx t).1 ?_
  rw [Rules.permitsDrainFleet, ctx.cfg, ctx.mode]
  refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ e queue
    cases kind <;> try cases queue
    change (if decide (8 = id ∧ (fleet s).finalRequests id = none) &&
        (t.fleet.finalRequests id).any (fun req => decide (req.key.issue = i))
      then ((world s).dispatch.issues i).map fun x => ⟨id, .terminalRequest, NativeDrain.issueMode x,
        ((t.fleet.finalRequests id).map fun
          | .close _ _ epoch _ | .stop _ _ epoch _ => epoch).getD x.modeEpoch⟩
      else none) = some e at queue
    have fixed : id = 8 := by
      by_cases same : id = 8
      · exact same
      · simp [Ne.symm same] at queue
    subst id
    have recorded : t.fleet.finalRequests 8 = some request := by
      change put (fleet s).finalRequests 8 (some request) 8 = some request
      simp [put]
    rw [fresh, recorded] at queue
    by_cases atIssue : i = 0
    · subst i
      change ((world s).dispatch.issues 0).map (fun x => ⟨8, .terminalRequest, NativeDrain.issueMode x, 0⟩) =
        some e at queue
      rw [found] at queue
      change some (⟨8, .terminalRequest, NativeDrain.issueMode x, 0⟩ : OpaqueModeDrain.Effect) = some e at queue
      rw [sameMode] at queue
      have eq : effect = e := Option.some.inj queue
      subst e
      exact ⟨rfl, vacant, x, found, active⟩
    · have wrongIssue : request.key.issue ≠ i := Ne.symm atIssue
      simp [wrongIssue] at queue
  · rintro _ ⟨kind, _⟩ impossible
    cases kind <;> cases impossible

private theorem stopFamilyModes (w : World) (x : Issue) (root : w.dispatch.issues 0 = some x) :
    ∀ i y, w.dispatch.issues i = some y →
      ∃ z, (w.stopFamily CloseCleanup.root x actor).dispatch.issues i = some z ∧
        z.modeEpoch = y.modeEpoch ∧ z.stepless = y.stepless := by
  classical
  intro i y found
  by_cases atRoot : i = 0
  · subst i
    have same := Option.some.inj (root.symm.trans found)
    subst y
    exact ⟨x.withStop CloseCleanup.root actor, by simp [World.stopFamily, put], rfl, rfl⟩
  · unfold World.stopFamily
    simp only [CloseCleanup.root, put, ite_eq_right atRoot]
    split
    · rw [found]
      by_cases done : y.row.status = .done
      · exact ⟨y, by simp [done], rfl, rfl⟩
      · exact ⟨y.withStop (y.key i) actor, by simp [done], rfl, rfl⟩
    · exact ⟨y, found, rfl, rfl⟩

/-- Dispatch records the same stop and consumes only its typed request. -/
theorem commitStop {rules : Rules} {s : RuleRunner.State} {x : Issue}
    (ctx : Context rules s) (found : (world s).dispatch.issues 0 = some x)
    (current : CloseCleanup.root = x.key 0) (active : x.active)
    (authorized : x.custody.authorizesStop actor) (stamp : x.modeEpoch = 0)
    (queued : (fleet s).finalRequests 8 = some request) (pending : (fleet s).finalReplies 8 = none)
    (effectAt : (s.native.drain.rows 0).effects (.terminalRequest, 8) = some effect)
    (activeEffect : (s.native.drain.ledger s.fleet 0).activeAt x effect)
    (freshReceipt : (s.native.drain.rows 0).receipts (.terminalRequest, 8) = none)
    (disposition : (s.native.drain.rows 0).dispositions (.terminalRequest, 8) = none) :
    RuleRunner.Step rules s .dispatch (.fleet answer) (stopped s x) := by
  let t := (stopped s x).fleet
  have commit : TerminalCommit request (world s) (world (stopped s x)) :=
    .stop _ _ _ _ _ x found current active authorized stamp.symm (by intro _ impossible; cases impossible)
  have raw : TimedFleet.Step s.fleet .dispatch answer t :=
    .base s.fleet .dispatch (.terminal (.answer 8)) _ (.terminal _ _ _ _
      (.accept s.fleet.fleet.terminal 8 request _ queued pending commit) trivial) trivial trivial
  refine .fleet s (.native raw) (noAttachment ctx.unattached _) ctx.ungapped trivial (.inl ctx.parent)
    (nativeAllowed ctx t).2 ?_
  rw [Rules.permitsDrainFleet, ctx.cfg, ctx.mode]
  refine ⟨stopFamilyModes (world s) x found, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ impossible
    cases kind <;> cases impossible
  · rintro i ⟨kind, id⟩ seen
    cases kind <;> try cases seen
    have fixed : id = 8 := by
      by_cases same : id = 8
      · exact same
      · simp [NativeDrain.captureCommit, answer, Ne.symm same] at seen
    subst id
    change (decide (8 = 8 ∧ (fleet s).finalReplies 8 = none ∧ t.fleet.finalReplies 8 = some .committed) &&
      ((fleet s).finalRequests 8).any (fun req => decide (req.key.issue = i))) = true at seen
    have reply : t.fleet.finalReplies 8 = some .committed := by
      change put (fleet s).finalReplies 8 (some .committed) 8 = some .committed
      simp [put]
    rw [pending, reply, queued] at seen
    have same : i = 0 := by simpa only [request, CloseCleanup.root, TerminalRequest.key, Bool.and_eq_true,
      Option.any_some, decide_eq_true_eq, true_and, eq_comm] using seen
    subst i
    refine ⟨?_, ?_⟩
    · intro e present
      rw [effectAt] at present
      have eq := Option.some.inj present
      subst e
      exact ⟨x, found, .inl activeEffect, freshReceipt, disposition, trivial⟩
    · intro impossible
      rw [effectAt] at impossible
      cases impossible

#print axioms request
#print axioms submit
#print axioms answer
#print axioms submitted
#print axioms stopped
#print axioms submitStop
#print axioms commitStop

end Engine.V7.Contracts.Proofs.R12a2.StopCleanup
