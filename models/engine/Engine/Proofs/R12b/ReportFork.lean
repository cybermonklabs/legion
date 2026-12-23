import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

def orphanReportRules : Rules := { fleet := .dropsReportObligation }

private def answer (id : Nat) : TimedFleet.Event := .base (.work (.answer id))

def reportAnswerState (s : RuleRunner.State) (id : Nat) (t : TimedFleet.State) : RuleRunner.State :=
  { s with
    fleet := t
    native := s.native.captureFleet s.fleet (answer id) t }

private theorem answerCaptureUnaffected {s : RuleRunner.State} {t : TimedFleet.State} {id : Nat}
    (guard : Original.permitsDrainFleet s (answer id) t) :
    orphanReportRules.permitsDrainFleet s (answer id) (Audit.restoreObligations s.fleet t) := by
  cases configured : s.native.limits <;>
    simp only [RuleRunner.Rules.permitsDrainFleet, configured] at guard ⊢
  · rcases guard with ⟨frames, _, commits⟩
    refine ⟨frames, ?_, ?_⟩
    · rintro i ⟨kind, rid⟩ effect new
      cases kind <;> cases new
    · rintro i ⟨kind, rid⟩ applied
      cases kind <;> first | cases applied | exact commits _ _ applied

/-- On one real report-answer edge, the original admits the report with
its obligation and the selected fault admits only the report. The same
configured queue and consume guards still apply in both arms. -/
theorem nativeReportAnswerSteps {s : RuleRunner.State} {t : TimedFleet.State}
    (w : ReportProbe) (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none)
    (queued : (fleet s).workRequests w.request = some (.deliver w.id))
    (fresh : (world s).dispatch.obligations w.report.obligation = none)
    (stored : t.fleet.engine.world.dispatch.recordedReports w.id = some w.report)
    (commit : TimedFleet.Step s.fleet .dispatch (answer w.request) t)
    (guard : Original.permitsDrainFleet s (answer w.request) t) :
    RuleRunner.Step Original s .dispatch (.fleet (answer w.request)) (reportAnswerState s w.request t) ∧
    RuleRunner.Step orphanReportRules s .dispatch (.fleet (answer w.request))
      (reportAnswerState s w.request (Audit.restoreObligations s.fleet t)) := by
  have mode (next : TimedFleet.State) : s.keepsMode next := by
    intro _ h
    rw [unattached] at h
    cases h
  have native (rules : Rules) (next : TimedFleet.State) : rules.permitsNativeFleet s (answer w.request) next := by
    cases state : s.native.limits <;>
      simp [RuleRunner.Rules.permitsNativeFleet, state, answer, RuleRunner.Rules.allowsNormal, unbuffered]
  let dropped := Audit.restoreObligations s.fleet t
  have faulty : Audit.MoveWith orphanReportRules.fleet s.fleet .dispatch (answer w.request) dropped :=
    .dropsReportObligation s.fleet t w.request w.id w.report rfl queued fresh stored commit
  constructor
  · exact .fleet s (.native commit) (RuleRunner.State.keepsModeAtOfKeepsMode (mode _))
      ungapped trivial (Or.inl rfl) (native _ _) guard
  · exact .fleet s faulty (RuleRunner.State.keepsModeAtOfKeepsMode (mode _))
      ungapped trivial (Or.inl rfl) (native _ _) (answerCaptureUnaffected guard)

theorem nativeReportObligationFork {s : RuleRunner.State} {t : TimedFleet.State}
    (w : ReportProbe) (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (configured : s.native.limits.isSome = true)
    (queued : (fleet s).workRequests w.request = some (.deliver w.id))
    (untaken : (world s).dispatch.recordedReports w.id = none)
    (fresh : (world s).dispatch.obligations w.report.obligation = none)
    (stored : t.fleet.engine.world.dispatch.recordedReports w.id = some w.report)
    (duty : ∃ d, t.fleet.engine.world.dispatch.obligations w.report.obligation = some d ∧ d.key = w.report.key)
    (commit : TimedFleet.Step s.fleet .dispatch (answer w.request) t)
    (guard : Original.permitsDrainFleet s (answer w.request) t) :
    ∃ good bad,
      RuleRunner.Step Original s .dispatch (.fleet (answer w.request)) good ∧
      RuleRunner.Step orphanReportRules s .dispatch (.fleet (answer w.request)) bad ∧
      (world good).dispatch.recordedReports w.id = some w.report ∧
      (∃ d, (world good).dispatch.obligations w.report.obligation = some d ∧ d.key = w.report.key) ∧
      (world s).dispatch.recordedReports w.id = none ∧
      (world bad).dispatch.recordedReports w.id = some w.report ∧
      (world bad).dispatch.obligations w.report.obligation = none ∧ s.native.limits.isSome = true := by
  obtain ⟨good, bad⟩ := nativeReportAnswerSteps w unattached ungapped unbuffered queued fresh
    stored commit guard
  exact ⟨_, _, good, bad, stored, duty, untaken, stored, fresh, configured⟩

#print axioms nativeReportAnswerSteps

private def reportRecord (s : RuleRunner.State) (w : ReportProbe) (deadline : Nat) : World :=
  { (world s) with dispatch := { (world s).dispatch with
    recordedReports := put (world s).dispatch.recordedReports w.id (some w.report)
    obligations := put (world s).dispatch.obligations w.report.obligation
      (some ⟨w.report.key, s.fleet.now, deadline⟩) } }

private def reportAnswerWork (s : RuleRunner.State) (w : ReportProbe) (deadline : Nat) : WorkState :=
  { (fleet s).work with
    engine := { (fleet s).engine with world := reportRecord s w deadline }
    replies := put (fleet s).workReplies w.request (some .committed) }

/-- The actual work request answer records its durable reply and the
report's obligation at the configured clock sample. -/
def reportAnswerFleet (s : RuleRunner.State) (w : ReportProbe) (deadline : Nat) : TimedFleet.State :=
  s.fleet.afterBase (.work (.answer w.request)) ((fleet s).applyWork (reportAnswerWork s w deadline))

theorem reportAnswerRecordsExactObligation (s : RuleRunner.State) (w : ReportProbe) (deadline : Nat)
    (row : Issue) (authored : (world s).agents.reports w.id = some w.report)
    (found : (world s).dispatch.issues w.report.key.issue = some row)
    (epoch : w.report.key = row.key w.report.key.issue)
    (fresh : (world s).dispatch.recordedReports w.id = none)
    (newDuty : (world s).dispatch.obligations w.report.obligation = none)
    (allowed : (world s).reportMayCommit w.id w.report row)
    (queued : (fleet s).workRequests w.request = some (.deliver w.id))
    (unanswered : (fleet s).workReplies w.request = none) :
    TimedFleet.Step s.fleet .dispatch (answer w.request) (reportAnswerFleet s w deadline) ∧
    (reportAnswerFleet s w deadline).fleet.workReplies w.request = some .committed ∧
    (reportAnswerFleet s w deadline).fleet.engine.world.dispatch.recordedReports w.id = some w.report ∧
    (reportAnswerFleet s w deadline).fleet.engine.world.dispatch.obligations w.report.obligation =
      some ⟨w.report.key, s.fleet.now, deadline⟩ := by
  have record : Move (world s) .dispatch (.reportRecorded w.id) (reportRecord s w deadline) :=
    .recordReport _ w.id s.fleet.now deadline w.report row authored found epoch fresh newDuty allowed
  have execute : WorkStep (fleet s).work .dispatch (.answer w.request) (reportAnswerWork s w deadline) :=
    .execute _ w.request (.deliver w.id) _ queued unanswered record
  refine ⟨.base _ _ _ _ (.work _ _ _ _ execute trivial) trivial trivial, ?_, ?_, ?_⟩
  all_goals rw [show (reportAnswerFleet s w deadline).fleet =
    (fleet s).applyWork (reportAnswerWork s w deadline) from afterBaseFleet _ _ _]
  · change put (fleet s).workReplies w.request (some .committed) w.request = _
    simp [put]
  · change put (world s).dispatch.recordedReports w.id (some w.report) w.id = _
    simp [put]
  · change put (world s).dispatch.obligations w.report.obligation
      (some ⟨w.report.key, s.fleet.now, deadline⟩) w.report.obligation = _
    simp [put]

#print axioms reportAnswerRecordsExactObligation

#print axioms nativeReportObligationFork

end Engine.V7.Proofs.R12b
