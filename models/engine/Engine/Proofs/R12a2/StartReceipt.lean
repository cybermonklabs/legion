import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a2.StartReceipt

open Engine.V6 TimedFleet RuleRunner

private def intent : OpaqueModeDrain.Effect := ⟨3, .start, .a2, 0⟩
private def execution : OpaqueModeDrain.Effect := ⟨3, .executionGrant, .a2, 0⟩

structure Common (s : RuleRunner.State) (t : TimedFleet.State) (x : Issue) : Prop where
  found : (world s).dispatch.issues 0 = some x
  sameIssues : (NativeDrain.world t).dispatch.issues = (world s).dispatch.issues
  stepless : x.stepless = true

private theorem modes {s : RuleRunner.State} {t : TimedFleet.State} {x : Issue} (h : Common s t x) :
    ∀ i y, (NativeDrain.world s.fleet).dispatch.issues i = some y →
      ∃ z, (NativeDrain.world t).dispatch.issues i = some z ∧ z.modeEpoch = y.modeEpoch ∧ z.stepless = y.stepless :=
  fun i y found => ⟨y, (congrFun h.sameIssues i).trans found, rfl, rfl⟩

/-- Receipt checks depend on the typed start effect, the real outbox, and
unchanged mode rows, not on which release episode just completed. -/
theorem send {s : RuleRunner.State} {t : TimedFleet.State} {x : Issue} {key : EscalationKey}
    (h : Common s t x) (root : key.issue = 0)
    (prior : (world s).daemon.attempts 3 = some ⟨key, .architect, .pending⟩)
    (sent : t.sent 3 = some ())
    (authored : (s.native.drain.rows 0).effects (.start, 3) = some intent)
    (notQueued : (s.native.drain.rows 0).effects (.executionGrant, 3) = none)
    (startActive : (s.native.drain.ledger s.fleet 0).activeAt x intent)
    (grantActive : (s.native.drain.ledger s.fleet 0).activeAt x execution)
    (noReceipt : (s.native.drain.rows 0).receipts (.start, 3) = none)
    (notDisposed : (s.native.drain.rows 0).dispositions (.start, 3) = none) :
    s.native.drain.permitsFleet s.fleet (.send 3) t .original := by
  refine ⟨modes h, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ e captured
    cases kind <;> try cases captured
    have idEq : id = 3 := by
      by_cases same : id = 3
      · exact same
      · simp [NativeDrain.captureQueue, same] at captured
    subst id
    change (match (world s).daemon.attempts 3, (s.native.drain.rows i).effects (.start, 3) with
      | some a, some pending => if a.key.issue = i ∧ t.sent 3 = some () then
          some { pending with kind := .executionGrant } else none
      | _, _ => none) = some e at captured
    rw [prior] at captured
    by_cases atIssue : i = 0
    · subst i
      rw [authored] at captured
      have equal : execution = e := by simpa [root, sent, intent, execution] using captured
      subst e
      exact ⟨rfl, notQueued, x, h.found, grantActive⟩
    · cases seen : (s.native.drain.rows i).effects (.start, 3) with
      | none => rw [seen] at captured; cases captured
      | some pending =>
        rw [seen] at captured
        change (if key.issue = i ∧ t.sent 3 = some () then some { pending with kind := .executionGrant }
          else none) = some e at captured
        rw [ite_eq_right (fun hit => atIssue (hit.1.symm.trans root))] at captured
        cases captured
  · rintro i ⟨kind, id⟩ recorded
    cases kind <;> try cases recorded
    have idEq : id = 3 := by
      by_cases same : id = 3
      · exact same
      · simp [NativeDrain.captureCommit, Ne.symm same] at recorded
    subst id
    have atIssue : i = 0 := by
      change (decide (3 = 3 ∧ t.sent 3 = some ()) && ((world s).daemon.attempts 3).any
        (fun a => decide (a.key.issue = i ∧ (NativeDrain.world t).daemon.runtimeOutbox 3 = some a.key))) = true at recorded
      simp only [Bool.and_eq_true] at recorded
      have matchKey := recorded.2
      rw [prior] at matchKey
      change decide (key.issue = i ∧ (NativeDrain.world t).daemon.runtimeOutbox 3 = some key) = true at matchKey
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
theorem ready {s : RuleRunner.State} {t : TimedFleet.State} {x : Issue} {key : EscalationKey}
    (h : Common s t x) (root : key.issue = 0)
    (prior : (world s).daemon.attempts 3 = some ⟨key, .architect, .pending⟩)
    (authored : (s.native.drain.rows 0).effects (.executionGrant, 3) = some execution)
    (active : (s.native.drain.ledger s.fleet 0).activeAt x execution)
    (noReceipt : (s.native.drain.rows 0).receipts (.executionGrant, 3) = none)
    (notDisposed : (s.native.drain.rows 0).dispositions (.executionGrant, 3) = none) :
    s.native.drain.permitsFleet s.fleet (.connected 3) t .original := by
  refine ⟨modes h, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ impossible
    cases kind <;> cases impossible
  · rintro i ⟨kind, id⟩ recorded
    cases kind <;> try cases recorded
    have idEq : id = 3 := by
      by_cases same : id = 3
      · exact same
      · simp [NativeDrain.captureCommit, Ne.symm same] at recorded
    subst id
    have known : i = 0 := by
      change (decide (3 = 3 ∧ t.results 3 = some (.running s.fleet.now)) &&
        ((world s).daemon.attempts 3).any (fun a => decide (a.key.issue = i ∧
          (NativeDrain.world t).daemon.attempts 3 = some { a with phase := .running }))) = true at recorded
      simp only [Bool.and_eq_true] at recorded
      have matchKey := recorded.2
      rw [prior] at matchKey
      change decide (key.issue = i ∧ (NativeDrain.world t).daemon.attempts 3 =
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
