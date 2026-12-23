import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev grantEvent (id : Nat) : TimedFleet.Event := .base (.admission (.reply id))
private abbrev workEvent (id : Nat) : TimedFleet.Event := .base (.work (.answer id))

private inductive ReplyEvent : TimedFleet.Event → Prop where
  | grant (id : Nat) : ReplyEvent (grantEvent id)
  | work (id : Nat) : ReplyEvent (workEvent id)

private def KeepsModes (before after : World) : Prop :=
  ∀ i x, before.dispatch.issues i = some x →
    ∃ y, after.dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless

private def CanConsume (s : RuleRunner.State) (f : TimedFleet.State) (e : TimedFleet.Event) : Prop :=
  ∀ i a, NativeDrain.captureCommit s.fleet f e i a = true →
    (∀ effect, (s.native.drain.rows i).effects a = some effect →
      ∃ x, (world s).dispatch.issues i = some x ∧ (s.native.drain.ledger s.fleet i).activeAt x effect ∧
        (s.native.drain.rows i).receipts a = none ∧ (s.native.drain.rows i).dispositions a = none) ∧
    ((s.native.drain.rows i).effects a = none → s.native.drain.control i = none)

private theorem liftReply (s : RuleRunner.State) (t : TimedFleet.State) {e : TimedFleet.Event}
    (kind : ReplyEvent e) (step : TimedFleet.Step s.fleet .dispatch e t)
    (quiet : s.native.pendingInput = none) (kept : s.keepsMode s.fleet)
    (modes : KeepsModes (world s) t.fleet.engine.world) (consumes : CanConsume s t e) :
    ∃ event after, timedEvent event = some e ∧ RuleRunner.Step Original s .dispatch event after ∧
      RuleRunner.NativeUrgency.permits Original s event ∧ after.fleet = t := by
  have normal : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, quiet]
  have keep : s.keepsMode t := by
    intro i attached
    obtain ⟨x, found, epoch, mode⟩ := kept i attached
    obtain ⟨y, after, sameEpoch, sameMode⟩ := modes i x found
    exact ⟨y, after, sameEpoch.trans epoch, sameMode.trans mode⟩
  have native : Original.permitsNativeFleet s e t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · cases kind <;> exact ⟨normal, trivial⟩
  have drain : Original.permitsDrainFleet s e t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨modes, ?_, ?_⟩
      · rintro i ⟨tag, id⟩ effect captured
        cases kind <;> cases tag <;> cases captured
      · intro i addr captured
        obtain ⟨known, missing⟩ := consumes i addr captured
        refine ⟨?_, missing⟩
        intro effect saved
        obtain ⟨row, found, active, receipt, disposal⟩ := known effect saved
        refine ⟨row, found, Or.inl active, receipt, disposal, ?_⟩
        cases kind <;> trivial
  cases gap : s.gap with
  | none =>
    exact ⟨.fleet e, _, rfl, .fleet s (.native step) (RuleRunner.State.keepsModeAtOfKeepsMode keep)
      gap (by cases kind <;> trivial) (Or.inl rfl) native drain, Or.inr (Or.inl normal), rfl⟩
  | some cursor =>
    have routed : GapControls.Step .original (cursor.withFleet s.fleet) .dispatch (.fleet e)
        ((cursor.withFleet s.fleet).afterFleet .dispatch t) :=
      .native _ step (Or.inl (by decide)) (Or.inl (by cases kind <;> trivial))
    have nativeGap : Original.permitsNativeGap s (.fleet e) t := by
      unfold RuleRunner.Rules.permitsNativeGap
      split
      · trivial
      · exact native
    have drainGap : Original.permitsDrainGap s (.fleet e) t := by
      unfold RuleRunner.Rules.permitsDrainGap
      split
      · trivial
      · exact drain
    exact ⟨.gap (.fleet e), _, rfl, .gap s gap routed (RuleRunner.State.keepsModeAtOfKeepsMode keep)
      (Or.inl rfl) nativeGap drainGap, Or.inr (Or.inl normal), rfl⟩

private theorem workAnswerKeepsIssues {s t : WorkState} {part id} (step : WorkStep s part (.answer id) t) :
    t.engine.world.dispatch.issues = s.engine.world.dispatch.issues := by
  cases step <;> try rfl
  case execute =>
    expose_names
    cases duty <;> cases commit <;> rfl

/-- Terminally invalid and already-committed work can reply without a new
native commit. A fresh commit uses its actual typed effect stamp. -/
theorem workReplyEnabledAtOwnedStamp (s : RuleRunner.State) (id : Nat) (duty : DispatchDuty)
    (sent : (fleet s).workRequests id = some duty) (pending : (fleet s).workReplies id = none)
    (quiet : s.native.pendingInput = none) (mode : s.keepsMode s.fleet)
    (allStamps : ∀ w, WorkStep (fleet s).work .dispatch (.answer id) w →
      CanConsume s (s.fleet.afterBase (.work (.answer id)) ((fleet s).applyWork w)) (workEvent id)) :
    ∃ e after, timedEvent e = some (workEvent id) ∧ RuleRunner.Step Original s .dispatch e after ∧
      RuleRunner.NativeUrgency.permits Original s e ∧ (fleet after).workReplies id ≠ none := by
  obtain ⟨w, step⟩ := durableWorkRequestIsReadyForAnswer (fleet s).work id duty sent pending
  let t := s.fleet.afterBase (.work (.answer id)) ((fleet s).applyWork w)
  have move : TimedFleet.Step s.fleet .dispatch (workEvent id) t :=
    .base s.fleet .dispatch (.work (.answer id)) ((fleet s).applyWork w)
      (.work (fleet s) .dispatch (.answer id) w step trivial) trivial trivial
  have rows : KeepsModes (world s) t.fleet.engine.world := by
    intro i old present
    refine ⟨old, ?_, rfl, rfl⟩
    rw [show t = s.fleet.afterBase (.work (.answer id)) ((fleet s).applyWork w) from rfl,
      TimedFleet.afterBaseFleet]
    exact (congrFun (workAnswerKeepsIssues step) i).trans present
  obtain ⟨e, after, label, actual, urgency, stored⟩ := liftReply s t (.work id) move quiet mode rows (allStamps w step)
  refine ⟨e, after, label, actual, urgency, ?_⟩
  change after.fleet.fleet.workReplies id ≠ none
  rw [stored, TimedFleet.afterBaseFleet]
  cases step <;> simp [Fleet.State.applyWork, WorkState.refuse, put]

private theorem answerKeepsModes (s : Admission.State) (res : Admission.Reservation) :
    KeepsModes s.world (s.answer res).2 := by
  unfold Admission.State.answer
  split <;> try exact fun _ x known => ⟨x, known, rfl, rfl⟩
  split <;> try exact fun _ x known => ⟨x, known, rfl, rfl⟩
  split <;> try exact fun _ x known => ⟨x, known, rfl, rfl⟩
  expose_names
  intro i row found
  by_cases owns : i = res.key.issue
  · subst i
    have same := Option.some.inj (found.symm.trans heq)
    subst row
    exact ⟨{ x_1 with row }, by simp [put], rfl, rfl⟩
  · exact ⟨row, by simpa [put, owns] using found, rfl, rfl⟩

/-- A reservation's current generation authorizes the real canonical reply;
this creates only the reply prescribed by admission's current preconditions. -/
theorem grantReplyEnabledAtOwnedStamp (s : RuleRunner.State) (id : Nat) (res : Admission.Reservation)
    (sent : (fleet s).grants id = some res) (route : res.route = .needsGrant)
    (pending : (fleet s).grantReplies id = none) (quiet : s.native.pendingInput = none)
    (mode : s.keepsMode s.fleet)
    (stamp : let a := (fleet s).admission
      let next := (fleet s).applyAdmission { a with
        world := (a.answer res).2
        replies := put a.replies id (some (a.answer res).1) }
      CanConsume s (s.fleet.afterBase (.admission (.reply id)) next) (grantEvent id)) :
    ∃ e after, timedEvent e = some (grantEvent id) ∧ RuleRunner.Step Original s .dispatch e after ∧
      RuleRunner.NativeUrgency.permits Original s e ∧
        (fleet after).grantReplies id = some ((fleet s).admission.answer res).1 := by
  let a := (fleet s).admission
  let target := { a with world := (a.answer res).2, replies := put a.replies id (some (a.answer res).1) }
  let f := (fleet s).applyAdmission target
  let t := s.fleet.afterBase (.admission (.reply id)) f
  have move : TimedFleet.Step s.fleet .dispatch (grantEvent id) t :=
    .base s.fleet .dispatch (.admission (.reply id)) f
      (.admission (fleet s) .dispatch (.reply id) target (.answer a id res sent route pending) trivial trivial)
      trivial trivial
  have rows : KeepsModes (world s) t.fleet.engine.world := by
    rw [show t = s.fleet.afterBase (.admission (.reply id)) f from rfl, TimedFleet.afterBaseFleet]
    exact answerKeepsModes a res
  obtain ⟨e, after, label, actual, urgency, stored⟩ := liftReply s t (.grant id) move quiet mode rows stamp
  refine ⟨e, after, label, actual, urgency, ?_⟩
  change after.fleet.fleet.grantReplies id = _
  rw [stored, TimedFleet.afterBaseFleet]
  simp [a, f, target, Fleet.State.applyAdmission, put]

private theorem grantCaptureMatches {s : RuleRunner.State} {t : TimedFleet.State} {id issue : Nat}
    {res : Admission.Reservation} {addr : NativeDrain.Addr}
    (sent : (fleet s).grants id = some res)
    (seen : NativeDrain.captureCommit s.fleet t (grantEvent id) issue addr = true) :
    ∃ row, (world s).dispatch.issues issue = some row ∧
      addr = (.admissionGrant row.modeEpoch, id) ∧ issue = res.key.issue := by
  obtain ⟨kind, number⟩ := addr
  cases kind <;> try cases seen
  rename_i generation
  have marked := (Bool.and_eq_true_iff.mp seen)
  have earlier := Bool.and_eq_true_iff.mp marked.1
  have numberIsId : id = number := (of_decide_eq_true (Bool.and_eq_true_iff.mp earlier.1).1).1
  subst number
  have owner : res.key.issue = issue := by
    have owned := earlier.2
    change ((fleet s).grants id).any (fun row => decide (row.key.issue = issue)) = true at owned
    simpa [sent] using owned
  have stamped := marked.2
  change ((world s).dispatch.issues issue).any (fun row => decide (row.modeEpoch = generation)) = true at stamped
  cases saved : (world s).dispatch.issues issue with
  | none => simp [saved] at stamped
  | some row =>
    have activeGen : row.modeEpoch = generation := by simpa [saved] using stamped
    exact ⟨row, rfl, by rw [activeGen], owner.symm⟩

/-- A stale or otherwise rejected grant needs no fresh effect in the
current mode. Dispatch still writes the canonical result to the same ID. -/
theorem refusedGrantReplyEnabled (s : RuleRunner.State) (id : Nat) (res : Admission.Reservation)
    (sent : (fleet s).grants id = some res) (route : res.route = .needsGrant)
    (pending : (fleet s).grantReplies id = none) (quiet : s.native.pendingInput = none)
    (mode : s.keepsMode s.fleet) (reason : Admission.Refusal)
    (refusal : ((fleet s).admission.answer res).1 = .refused reason) :
    ∃ e after, timedEvent e = some (grantEvent id) ∧ RuleRunner.Step Original s .dispatch e after ∧
      RuleRunner.NativeUrgency.permits Original s e ∧
      (fleet after).grantReplies id = some (.refused reason) := by
  obtain ⟨e, after, label, taken, urgency, recorded⟩ :=
    grantReplyEnabledAtOwnedStamp s id res sent route pending quiet mode (by
      dsimp only
      intro issue addr captured
      obtain ⟨_, _, address, _⟩ := grantCaptureMatches sent captured
      rw [address] at captured
      have committed := (Bool.and_eq_true_iff.mp (Bool.and_eq_true_iff.mp
        (Bool.and_eq_true_iff.mp captured).1).1).2
      change (match put (fleet s).grantReplies id (some ((fleet s).admission.answer res).1) id with
        | some (.committed _) => true | _ => false) = true at committed
      simp [put, refusal] at committed)
  exact ⟨e, after, label, taken, urgency, recorded.trans (congrArg some refusal)⟩

private theorem unchangedWorkTablesDoNotCommit {s : RuleRunner.State} {t : TimedFleet.State} {id : Nat}
    (reports : (NativeDrain.world t).dispatch.recordedReports = (world s).dispatch.recordedReports)
    (decisions : (NativeDrain.world t).dispatch.decided = (world s).dispatch.decided) :
    CanConsume s t (workEvent id) := by
  rintro i ⟨kind, number⟩ capture
  cases kind <;> try cases capture
  case reportAcceptance =>
    have report := Bool.and_eq_true_iff.mp capture
    have missing : (world s).dispatch.recordedReports number = none :=
      of_decide_eq_true (Bool.and_eq_true_iff.mp report.1).2
    have appeared := report.2
    change ((NativeDrain.world t).dispatch.recordedReports number).any _ = true at appeared
    rw [reports, missing] at appeared
    cases appeared
  case workDecision =>
    change (match (fleet s).workRequests id with
      | some (.commit obligation d) =>
        decide (obligation = number ∧ d.key.issue = i ∧ (world s).agents.decisions number = some d ∧
          (world s).dispatch.decided number = none ∧ (NativeDrain.world t).dispatch.decided number = some d.work)
      | _ => false) = true at capture
    rw [decisions] at capture
    split at capture
    · have facts := of_decide_eq_true capture
      cases facts.2.2.2.1.symm.trans facts.2.2.2.2
    · cases capture

/-- A retained work result can be replayed, and invalid work can be
refused, without consuming an obsolete author stamp. Neither path
modifies the Dispatch decision or report tables. -/
theorem settledWorkReplyEnabled (s : RuleRunner.State) (id : Nat) (duty : DispatchDuty)
    (sent : (fleet s).workRequests id = some duty) (pending : (fleet s).workReplies id = none)
    (quiet : s.native.pendingInput = none) (mode : s.keepsMode s.fleet)
    (settled : duty.effect.completed (world s) ∨
      (¬ duty.effect.ready (world s) ∧ ¬ duty.effect.completed (world s))) :
    ∃ e after reply, timedEvent e = some (workEvent id) ∧ RuleRunner.Step Original s .dispatch e after ∧
      RuleRunner.NativeUrgency.permits Original s e ∧ (fleet after).workReplies id = some reply ∧
      WorkReplyValid (world s) (world after) duty reply := by
  classical
  let a := (fleet s).work
  let result := if duty.effect.completed (world s) then WorkReply.committed else .preconditionFailed
  let answered := if duty.effect.completed (world s) then { a with replies := put a.replies id (some .committed) }
    else a.refuse id duty
  have execute : WorkStep a .dispatch (.answer id) answered := by
    by_cases done : duty.effect.completed (world s)
    · simpa [answered, done] using WorkStep.replay a id duty sent pending done
    · have invalid := settled.resolve_left done
      simpa [answered, done] using WorkStep.refuse a id duty sent pending invalid.1 invalid.2
  let target := (fleet s).applyWork answered
  let t := s.fleet.afterBase (.work (.answer id)) target
  have move : TimedFleet.Step s.fleet .dispatch (workEvent id) t :=
    .base s.fleet .dispatch (.work (.answer id)) target
      (.work (fleet s) .dispatch (.answer id) _ execute trivial) trivial trivial
  have tf : t.fleet = target := TimedFleet.afterBaseFleet ..
  have unchanged : target.engine.world.dispatch.recordedReports = (world s).dispatch.recordedReports ∧
      target.engine.world.dispatch.decided = (world s).dispatch.decided ∧
      target.engine.world.dispatch.issues = (world s).dispatch.issues := by
    by_cases done : duty.effect.completed (world s)
    · simp only [target, answered, ite_eq_left done]
      exact ⟨rfl, rfl, rfl⟩
    · simp only [target, answered, ite_eq_right done]
      exact ⟨rfl, rfl, rfl⟩
  have reports : (NativeDrain.world t).dispatch.recordedReports = (world s).dispatch.recordedReports :=
    (congrArg (fun f : Fleet.State => f.engine.world.dispatch.recordedReports) tf).trans unchanged.1
  have decisions : (NativeDrain.world t).dispatch.decided = (world s).dispatch.decided :=
    (congrArg (fun f : Fleet.State => f.engine.world.dispatch.decided) tf).trans unchanged.2.1
  have issues : t.fleet.engine.world.dispatch.issues = (world s).dispatch.issues :=
    (congrArg (fun f : Fleet.State => f.engine.world.dispatch.issues) tf).trans unchanged.2.2
  have rows : KeepsModes (world s) t.fleet.engine.world :=
    fun i old found => ⟨old, (congrFun issues i).trans found, rfl, rfl⟩
  obtain ⟨e, after, label, taken, urgency, fleetEq⟩ :=
    liftReply s t (.work id) move quiet mode rows (unchangedWorkTablesDoNotCommit reports decisions)
  have found : (fleet after).workReplies id = some result := by
    change after.fleet.fleet.workReplies id = some result
    rw [fleetEq, TimedFleet.afterBaseFleet]
    by_cases done : duty.effect.completed (world s) <;>
      simp [target, answered, result, Fleet.State.applyWork, WorkState.refuse, put, done]
  refine ⟨e, after, result, label, taken, urgency, found, ?_⟩
  by_cases done : duty.effect.completed (world s)
  · have same : world after = world s := by
      have worldAt : world after = target.engine.world :=
        congrArg (fun t : TimedFleet.State => t.fleet.engine.world) fleetEq |>.trans
          (congrArg (fun f : Fleet.State => f.engine.world) tf)
      rw [worldAt]
      simp only [target, answered, ite_eq_left done]
      rfl
    rw [same, show result = .committed from ite_eq_left done]
    exact done
  · rw [show result = .preconditionFailed from ite_eq_right done]
    exact settled.resolve_left done

#print axioms refusedGrantReplyEnabled
#print axioms settledWorkReplyEnabled

/-- A successful canonical grant can use only the exact address at the
current Dispatch epoch. A generation handover supplies this authorization
without replacing the reservation or changing its reply identity. -/
theorem activeGrantReplyEnabled (s : RuleRunner.State) (id : Nat) (res : Admission.Reservation)
    (sent : (fleet s).grants id = some res) (route : res.route = .needsGrant)
    (pending : (fleet s).grantReplies id = none) (quiet : s.native.pendingInput = none)
    (mode : s.keepsMode s.fleet) (row : Issue) (effect : OpaqueModeDrain.Effect)
    (seen : (world s).dispatch.issues res.key.issue = some row)
    (saved : (s.native.drain.rows res.key.issue).effects (.admissionGrant row.modeEpoch, id) = some effect)
    (active : (s.native.drain.ledger s.fleet res.key.issue).activeAt row effect)
    (unused : (s.native.drain.rows res.key.issue).receipts (.admissionGrant row.modeEpoch, id) = none)
    (undisposed : (s.native.drain.rows res.key.issue).dispositions (.admissionGrant row.modeEpoch, id) = none) :
    ∃ e after, timedEvent e = some (grantEvent id) ∧ RuleRunner.Step Original s .dispatch e after ∧
      RuleRunner.NativeUrgency.permits Original s e ∧
      (fleet after).grantReplies id = some ((fleet s).admission.answer res).1 := by
  apply grantReplyEnabledAtOwnedStamp s id res sent route pending quiet mode
  dsimp only
  intro i address written
  obtain ⟨source, found, addressEq, owner⟩ := grantCaptureMatches sent written
  subst i
  have same := Option.some.inj (found.symm.trans seen)
  subst source
  subst address
  refine ⟨?_, fun missing => by rw [saved] at missing; cases missing⟩
  intro stored known
  have linked := Option.some.inj (known.symm.trans saved)
  subst stored
  exact ⟨row, seen, active, unused, undisposed⟩

#print axioms activeGrantReplyEnabled

#print axioms workReplyEnabledAtOwnedStamp
#print axioms grantReplyEnabledAtOwnedStamp

end Engine.V7.Contracts.Proofs.R9
