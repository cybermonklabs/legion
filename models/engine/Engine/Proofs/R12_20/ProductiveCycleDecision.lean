import Engine.Proofs.R12_20.ProductiveCycleCapture

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet

set_option maxHeartbeats 2000000

theorem cycleNormal {m faulty c p}
    (h : NativeShape faulty c p (tailState m faulty c p).native) :
    (rulesOf faulty).allowsNormal (tailState m faulty c p).native := by
  unfold RuleRunner.Rules.allowsNormal
  rw [h.unbuffered]
  trivial

theorem cycleKeeps (faulty : Bool) (e : TimedFleet.Event)
    (kept : ¬ ParentCapacityControls.removedRule e) : (rulesOf faulty).parent.keeps e := by
  cases faulty
  · exact Or.inl rfl
  · exact Or.inr kept

theorem cycleDrain {m faulty c p q e}
    (h : NativeShape faulty c p (tailState m faulty c p).native)
    (queue : ∀ i a effect, NativeDrain.captureQueue (tailState m faulty c p).native.drain
      (fleetAt faulty c p) (fleetAt faulty c q) e i a = some effect →
      NativeDrain.address effect = a ∧ ((tailState m faulty c p).native.drain.rows i).effects a = none ∧
      ∃ x, (NativeDrain.world (fleetAt faulty c p)).dispatch.issues i = some x ∧
        ((tailState m faulty c p).native.drain.ledger (fleetAt faulty c p) i).activeAt x effect)
    (commit : ∀ i a, NativeDrain.captureCommit (fleetAt faulty c p) (fleetAt faulty c q) e i a = true →
      ∃ effect x, ((tailState m faulty c p).native.drain.rows i).effects a = some effect ∧
        (NativeDrain.world (fleetAt faulty c p)).dispatch.issues i = some x ∧
        ((tailState m faulty c p).native.drain.ledger (fleetAt faulty c p) i).activeAt x effect ∧
        ((tailState m faulty c p).native.drain.rows i).receipts a = none ∧
        (match e with | .send _ | .connected _ => x.stepless = true | _ => True)) :
    (rulesOf faulty).permitsDrainFleet (tailState m faulty c p) e (fleetAt faulty c q) := by
  unfold RuleRunner.Rules.permitsDrainFleet
  rw [h.limits]
  refine ⟨fun _ row seen => ⟨row, seen, rfl, rfl⟩, ?_, ?_⟩
  · intro i a effect seen
    obtain ⟨addr, empty, x, found, active⟩ := queue i a effect seen
    exact ⟨addr, empty, x, found, active⟩
  · intro i a wrote
    obtain ⟨effect, x, found, row, active, receipt, stepless⟩ := commit i a wrote
    refine ⟨?_, fun _ => h.uncontrolled i⟩
    intro other held
    have eq := Option.some.inj (found.symm.trans held)
    subst other
    refine ⟨x, row, Or.inl active, receipt, h.undisposed i a, ?_⟩
    cases e <;> exact stepless

theorem cycleActiveAt {m faulty c p}
    (h : NativeShape faulty c p (tailState m faulty c p).native) (id : Nat) (kind : OpaqueModeDrain.Kind) :
    ((tailState m faulty c p).native.drain.ledger (fleetAt faulty c p) 2).activeAt
      activeIssue ⟨id, kind, .a2, 0⟩ := by
  have empty := h.uncontrolled 2
  unfold NativeDrain.Ledger.activeAt NativeDrain.State.ledger
  rw [empty]
  exact ⟨(by intro bad; cases bad), rfl, rfl, rfl, rfl⟩

private theorem cycleOwed (faulty : Bool) (c p : Nat) (hp : p < 9) :
    (NativeDrain.world (fleetAt faulty c p)).dispatch.obligations (owed c) = some (owedRecord c) := by
  have no : ¬ 9 ≤ p := by omega
  change obligationsAt c p (owed c) = _
  simp [obligationsAt, no, obligationsBase, owed]

private theorem workFresh (c : Nat) : workBase c 2 (request c) = none := by
  simp [workBase, request]

private theorem workUnclaimed (c : Nat) :
    ∀ i r item, workBase c i r = some item → item.worker ≠ worker c := by
  intro i r item found
  unfold workBase at found
  split at found
  · rename_i hr
    have eq := Option.some.inj found
    subst item
    intro same
    change 10 + (r.report - 1) = 10 + c at same
    omega
  · cases found

private theorem cycleReadiness (faulty : Bool) (c p : Nat) (lo : 1 ≤ p) (hi : p < 3) :
    (commitDuty c).effect.ready (NativeDrain.world (fleetAt faulty c p)) := by
  have nq : ¬ 3 ≤ p := by omega
  have na : ¬ 6 ≤ p := by omega
  have ne : ¬ 8 ≤ p := by omega
  have empty : (NativeDrain.world (fleetAt faulty c p)).dispatch.work 2 (request c) = none := by
    change workAt c p 2 (request c) = none
    simpa only [workAt, ite_eq_right nq] using workFresh c
  have attempt : (NativeDrain.world (fleetAt faulty c p)).daemon.attempts (worker c) = none := by
    change attemptsAt c p (worker c) = none
    simpa only [attemptsAt, ite_eq_right ne, ite_eq_right na] using cycleAttemptFresh c
  have authored : (NativeDrain.world (fleetAt faulty c p)).agents.decisions (owed c) = some (decision c) := by
    change decisionsAt c p (owed c) = _
    simp [decisionsAt, lo, put]
  have undecided : (NativeDrain.world (fleetAt faulty c p)).dispatch.decided (owed c) = none := by
    change decidedAt c p (owed c) = none
    simpa only [decidedAt, ite_eq_right nq] using cycleUndecided c
  refine ⟨owedRecord c, activeIssue, put (workBase c 2) (request c) (some (work c)),
    cycleOwed faulty c p (by omega), rfl, rfl, authored, ?_, undecided, ?_⟩
  · refine ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, empty, attempt, ?_⟩
    intro i r item found
    change workAt c p i r = some item at found
    rw [workAt, ite_eq_right nq] at found
    exact workUnclaimed c i r item found
  · change V3.writeWork activeIssue.row 4 4 (request c) (work c) (workAt c p 2) = _
    simp only [workAt, ite_eq_right nq]
    unfold V3.writeWork
    rw [workFresh] <;> simp [activeIssue, request, work]

private theorem uniqueCycleTransport (faulty : Bool) (c : Nat) :
    (fleetAt faulty c 1).fleet.work.uniqueDecisionTransport (commitDuty c) := by
  intro q found
  change requestsBase c q = some (commitDuty c) at found
  unfold requestsBase at found
  split at found
  · rename_i earlier
    have eq := Option.some.inj found
    have moved : owed q = owed c := by simpa [commitDuty] using congrArg (fun d => match d with
      | .commit obligation _ => obligation | .deliver _ => 0) eq
    unfold owed at moved
    omega
  · cases found

theorem cycleAuthorStep {m faulty c}
    (h : NativeShape faulty c 0 (tailState m faulty c 0).native) :
    RuleRunner.Step (rulesOf faulty) (tailState m faulty c 0) .agent (.fleet (decideLabel c)) (tailState m faulty c 1) := by
  have edge : TimedFleet.Step (fleetAt faulty c 0) .agent (decideLabel c) (fleetAt faulty c 1) :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.decideWork _ (owed c) (owedRecord c) activeIssue (decision c)
        (cycleOwed faulty c 0 (by decide)) rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩ (cycleDecisionFresh c)) rfl)
      trivial trivial) trivial trivial
  refine .fleet _ (.native edge) (by intro _ h; cases h) rfl trivial (cycleKeeps faulty _ id) ?_ ?_
  · unfold RuleRunner.Rules.permitsNativeFleet
    rw [h.limits]
    exact ⟨cycleNormal h, trivial⟩
  · refine cycleDrain h ?_ ?_
    · intro i a effect wrote
      rw [cycleAuthorCapture] at wrote
      split at wrote
      · rename_i atAddr
        obtain ⟨rfl, rfl⟩ := atAddr
        have eq := Option.some.inj wrote
        subst effect
        exact ⟨rfl, by simpa using h.decisionEffect c, activeIssue, rfl, cycleActiveAt h _ _⟩
      · cases wrote
    · rintro _ ⟨kind, _⟩ wrote
      cases kind <;> cases wrote

theorem cycleEnqueueStep {m faulty c}
    (h : NativeShape faulty c 1 (tailState m faulty c 1).native) :
    RuleRunner.Step (rulesOf faulty) (tailState m faulty c 1) .daemon (.fleet (requestLabel c)) (tailState m faulty c 2) := by
  have requestFresh : requestsBase c (transport c) = none := by simp [requestsBase, transport]
  have replyFresh : repliesBase c (transport c) = none := by simp [repliesBase, transport]
  let s := fleetAt faulty c 1
  let t := fleetAt faulty c 2
  have edge : TimedFleet.Step s .daemon (requestLabel c) t :=
    .base s .daemon (.work (.enqueue (transport c) (commitDuty c))) t.fleet
      (.work s.fleet .daemon (.enqueue (transport c) (commitDuty c)) _
        (.enqueue s.fleet.work (transport c) (commitDuty c) (cycleReadiness faulty c 1 (by decide) (by decide))
          requestFresh replyFresh (uniqueCycleTransport faulty c)) trivial) trivial trivial
  refine .fleet _ (.native edge) (by intro _ h; cases h) rfl trivial (cycleKeeps faulty _ id) ?_ ?_
  · unfold RuleRunner.Rules.permitsNativeFleet
    rw [h.limits]
    exact ⟨cycleNormal h, trivial⟩
  · refine cycleDrain h ?_ ?_
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote

theorem cycleAnswerStep {m faulty c}
    (h : NativeShape faulty c 2 (tailState m faulty c 2).native) :
    RuleRunner.Step (rulesOf faulty) (tailState m faulty c 2) .dispatch (.fleet (answerLabel c)) (tailState m faulty c 3) := by
  let s := fleetAt faulty c 2
  let t := fleetAt faulty c 3
  have frame : s.afterBase (.work (.answer (transport c))) t.fleet = t := by
    have reply : t.fleet.workReplies (transport c) = some .committed := by simp [t, fleetAt, repliesAt, put]
    have noRefusal : newRefusal (.work (.answer (transport c))) t.fleet = none := by simp [reply]
    unfold TimedFleet.State.afterBase
    rw [noRefusal]
    rfl
  have obligation := cycleOwed faulty c 2 (by decide)
  have authored : (NativeDrain.world s).agents.decisions (owed c) = some (decision c) := by
    simp [s, NativeDrain.world, fleetAt, decisionsAt, put]
  have sent : s.fleet.workRequests (transport c) = some (commitDuty c) := by
    simp [s, fleetAt, requestsAt, put]
  have pending : s.fleet.workReplies (transport c) = none := by
    simp [s, fleetAt, repliesAt, repliesBase, transport]
  have authorization : (NativeDrain.world s).workDecisionMayApply (owed c) (decision c) activeIssue :=
    ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, workFresh c, cycleAttemptFresh c, workUnclaimed c⟩
  have written : V3.writeWork activeIssue.row 4 4 (request c) (work c) (workBase c 2) =
      some (put (workBase c 2) (request c) (some (work c))) := by
    unfold V3.writeWork
    rw [workFresh] <;> simp [activeIssue, request, work]
  have edge : TimedFleet.Step s .dispatch (answerLabel c) t := by
    rw [← frame]
    exact .base s .dispatch (.work (.answer (transport c))) t.fleet
      (.work s.fleet .dispatch (.answer (transport c)) _ (.execute s.fleet.work (transport c) (commitDuty c) _ sent pending
        (.commitWork (NativeDrain.world s) (owed c) (decision c) (owedRecord c) activeIssue _ obligation rfl rfl authored
          authorization (cycleUndecided c) written)) trivial) trivial trivial
  refine .fleet _ (.native edge) (by intro _ h; cases h) rfl trivial (cycleKeeps faulty _ id) ?_ ?_
  · unfold RuleRunner.Rules.permitsNativeFleet
    rw [h.limits]
    exact ⟨cycleNormal h, trivial⟩
  · refine cycleDrain h ?_ ?_
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · intro i a wrote
      rw [cycleAnswerCapture] at wrote
      obtain ⟨rfl, rfl⟩ := of_decide_eq_true wrote
      exact ⟨decisionStamp c, activeIssue, by simpa using h.decisionEffect c, rfl,
        cycleActiveAt h _ _, by simpa using h.decisionReceipt c, trivial⟩

theorem cycleTickStep {m faulty c}
    (h : NativeShape faulty c 3 (tailState m faulty c 3).native) :
    RuleRunner.Step (rulesOf faulty) (tailState m faulty c 3) .daemon (.fleet .tick) (tailState m faulty c 4) := by
  have edge : TimedFleet.Step (fleetAt faulty c 3) .daemon .tick (fleetAt faulty c 4) := .tick _
  refine .fleet _ (.native edge) (by intro _ h; cases h) rfl trivial (cycleKeeps faulty _ id) ?_ ?_
  · unfold RuleRunner.Rules.permitsNativeFleet
    rw [h.limits]
    exact ⟨cycleNormal h, trivial⟩
  · refine cycleDrain h ?_ ?_
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote

#print axioms cycleKeeps

#print axioms cycleNormal
#print axioms cycleDrain
#print axioms cycleActiveAt
#print axioms cycleOwed
#print axioms workFresh
#print axioms workUnclaimed
#print axioms cycleReadiness
#print axioms uniqueCycleTransport
#print axioms cycleAuthorStep
#print axioms cycleEnqueueStep
#print axioms cycleAnswerStep
#print axioms cycleTickStep

end Engine.V7.Proofs.R12_20.Productive
