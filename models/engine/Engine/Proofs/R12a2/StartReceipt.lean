import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a2.StartReceipt

open Engine.V6 TimedFleet RuleRunner


structure Common (s : RuleRunner.State) (t : TimedFleet.State) (x : Issue) (issue : IssueId) : Prop where
  found : (world s).dispatch.issues issue = some x
  sameIssues : (NativeDrain.world t).dispatch.issues = (world s).dispatch.issues
  stepless : x.stepless = true

private theorem modes {s : RuleRunner.State} {t : TimedFleet.State} {x : Issue} {issue : IssueId}
    (h : Common s t x issue) :
    ∀ i y, (NativeDrain.world s.fleet).dispatch.issues i = some y →
      ∃ z, (NativeDrain.world t).dispatch.issues i = some z ∧ z.modeEpoch = y.modeEpoch ∧ z.stepless = y.stepless :=
  fun i y found => ⟨y, (congrFun h.sameIssues i).trans found, rfl, rfl⟩

/-- Receipt checks depend on the typed start effect, the real outbox, and
unchanged mode rows, not on which release episode just completed. -/
theorem send {s : RuleRunner.State} {t : TimedFleet.State} {x : Issue} {key : EscalationKey} {id : SessionId}
    {issue : IssueId} (h : Common s t x issue) (root : key.issue = issue)
    (prior : (world s).daemon.attempts id = some ⟨key, .architect, .pending⟩)
    (sent : t.sent id = some ())
    (authored : (s.native.drain.rows issue).effects (.start, id) = some ⟨id, .start, .a2, 0⟩)
    (notQueued : (s.native.drain.rows issue).effects (.executionGrant, id) = none)
    (startActive : (s.native.drain.ledger s.fleet issue).activeAt x ⟨id, .start, .a2, 0⟩)
    (grantActive : (s.native.drain.ledger s.fleet issue).activeAt x ⟨id, .executionGrant, .a2, 0⟩)
    (noReceipt : (s.native.drain.rows issue).receipts (.start, id) = none)
    (notDisposed : (s.native.drain.rows issue).dispositions (.start, id) = none) :
    s.native.drain.permitsFleet s.fleet (.send id) t .original := by
  refine ⟨modes h, ?_, ?_⟩
  · rintro i ⟨kind, j⟩ e captured
    cases kind <;> try cases captured
    have idEq : j = id := by
      by_cases same : j = id
      · exact same
      · simp [NativeDrain.captureQueue, same] at captured
    subst j
    simp only [NativeDrain.captureQueue] at captured
    change (match (world s).daemon.attempts id, (s.native.drain.rows i).effects (.start, id) with
      | some a, some pending => if a.key.issue = i ∧ t.sent id = some () then
          some { pending with kind := .executionGrant } else none
      | _, _ => none) = some e at captured
    rw [prior] at captured
    by_cases atIssue : i = issue
    · subst i
      rw [authored] at captured
      have equal : (⟨id, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = e := by
        simpa [root, sent] using captured
      subst e
      exact ⟨rfl, notQueued, x, h.found, grantActive⟩
    · cases seen : (s.native.drain.rows i).effects (.start, id) with
      | none => rw [seen] at captured; cases captured
      | some pending =>
        rw [seen] at captured
        change (if key.issue = i ∧ t.sent id = some () then some { pending with kind := .executionGrant }
          else none) = some e at captured
        rw [ite_eq_right (fun hit => atIssue (hit.1.symm.trans root))] at captured
        cases captured
  · rintro i ⟨kind, j⟩ recorded
    cases kind <;> try cases recorded
    have idEq : j = id := by
      by_cases same : j = id
      · exact same
      · simp [NativeDrain.captureCommit, Ne.symm same] at recorded
    subst j
    have atIssue : i = issue := by
      change (decide (id = id ∧ t.sent id = some ()) && ((world s).daemon.attempts id).any
        (fun a => decide (a.key.issue = i ∧ (NativeDrain.world t).daemon.runtimeOutbox id = some a.key))) = true at recorded
      simp only [Bool.and_eq_true] at recorded
      have matchKey := recorded.2
      rw [prior] at matchKey
      change decide (key.issue = i ∧ (NativeDrain.world t).daemon.runtimeOutbox id = some key) = true at matchKey
      exact (of_decide_eq_true matchKey).1.symm.trans root
    subst i
    refine ⟨?_, ?_⟩
    · intro e found
      have same := Option.some.inj (authored.symm.trans found)
      subst e
      exact ⟨x, h.found, .inl startActive, noReceipt, notDisposed, h.stepless⟩
    · intro absent
      rw [authored] at absent
      cases absent

/-- The saved ready writes a receipt for the exact execution grant of the
same pending attempt; unrelated table entries are not used. -/
theorem ready {s : RuleRunner.State} {t : TimedFleet.State} {x : Issue} {key : EscalationKey} {id : SessionId}
    {issue : IssueId} (h : Common s t x issue) (root : key.issue = issue)
    (prior : (world s).daemon.attempts id = some ⟨key, .architect, .pending⟩)
    (authored : (s.native.drain.rows issue).effects (.executionGrant, id) = some ⟨id, .executionGrant, .a2, 0⟩)
    (active : (s.native.drain.ledger s.fleet issue).activeAt x ⟨id, .executionGrant, .a2, 0⟩)
    (noReceipt : (s.native.drain.rows issue).receipts (.executionGrant, id) = none)
    (notDisposed : (s.native.drain.rows issue).dispositions (.executionGrant, id) = none) :
    s.native.drain.permitsFleet s.fleet (.connected id) t .original := by
  refine ⟨modes h, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ impossible
    cases kind <;> cases impossible
  · rintro i ⟨kind, j⟩ recorded
    cases kind <;> try cases recorded
    have idEq : j = id := by
      by_cases same : j = id
      · exact same
      · simp [NativeDrain.captureCommit, Ne.symm same] at recorded
    subst j
    have known : i = issue := by
      change (decide (id = id ∧ t.results id = some (.running s.fleet.now)) &&
        ((world s).daemon.attempts id).any (fun a => decide (a.key.issue = i ∧
          (NativeDrain.world t).daemon.attempts id = some { a with phase := .running }))) = true at recorded
      simp only [Bool.and_eq_true] at recorded
      have matchKey := recorded.2
      rw [prior] at matchKey
      change decide (key.issue = i ∧ (NativeDrain.world t).daemon.attempts id =
        some ⟨key, .architect, .running⟩) = true at matchKey
      exact (of_decide_eq_true matchKey).1.symm.trans root
    subst i
    refine ⟨?_, ?_⟩
    · intro e found
      have same := Option.some.inj (authored.symm.trans found)
      subst e
      exact ⟨x, h.found, .inl active, noReceipt, notDisposed, h.stepless⟩
    · intro absent
      rw [authored] at absent
      cases absent

#print axioms send
#print axioms ready

end Engine.V7.Contracts.Proofs.R12a2.StartReceipt
