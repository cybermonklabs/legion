import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

def orphanReportRules : Rules := { fleet := .dropsReportObligation }

private def answer (id : Nat) : TimedFleet.Event := .base (.work (.answer id))

private def accepted (s : RuleRunner.State) (id : Nat) (t : TimedFleet.State) : RuleRunner.State :=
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
  refine ⟨accepted s w.request t, accepted s w.request dropped, ?_, ?_, stored, duty, untaken,
    stored, fresh, configured⟩
  · exact .fleet s (.native commit) (RuleRunner.State.keepsModeAtOfKeepsMode (mode _))
      ungapped trivial (Or.inl rfl) (native _ _) guard
  · exact .fleet s faulty (RuleRunner.State.keepsModeAtOfKeepsMode (mode _))
      ungapped trivial (Or.inl rfl) (native _ _) (answerCaptureUnaffected guard)

#print axioms nativeReportObligationFork

end Engine.V7.Proofs.R12b
