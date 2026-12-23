import Engine.Proofs.R12b.AdmissionOrigin

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

private def ledger (s : TimedFleet.State) : Admission.State := s.fleet.admission

private def LedgerFrame (s t : Admission.State) : Prop :=
  t.capacity = s.capacity ∧ t.occupied = s.occupied ∧ t.requests = s.requests ∧ t.replies = s.replies

private def LedgerEdge (s t : TimedFleet.State) (p : Part) : Prop :=
  LedgerFrame (ledger s) (ledger t) ∨ ∃ a, Admission.Step (ledger s) p a (ledger t)

private theorem ledgerTimed {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) : LedgerEdge s t p := by
  cases e <;> try exact Or.inr ⟨_, Fleet.stepProjectsAdmission (TimedFleet.projectsFleet step)⟩
  case refusalDecided =>
    cases step
    exact Or.inl ⟨rfl, rfl, rfl, rfl⟩

private theorem ledgerObserved {s t : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation s e t) : LedgerEdge s t .dispatch := by
  cases step <;> exact Or.inl ⟨rfl, rfl, rfl, rfl⟩

private theorem ledgerTrain {allow s f p e next t} (step : NativeFinalization.StepWith allow s f p e next t) :
    LedgerFrame (ledger f) (ledger t) := by
  cases step <;> try exact ⟨rfl, rfl, rfl, rfl⟩
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact ⟨rfl, rfl, rfl, rfl⟩
  case record => unfold NativeFinalization.recordFleet; split <;> exact ⟨rfl, rfl, rfl, rfl⟩

private theorem ledgerDuty {s f z p e next t z'} (step : NativeDuties.Step s f z p e next t z') :
    LedgerFrame (ledger f) (ledger t) := by
  cases step <;> try exact ⟨rfl, rfl, rfl, rfl⟩
  case delivery => cases ‹NativeDuties.Duty› <;> exact ⟨rfl, rfl, rfl, rfl⟩
  case finalized =>
    have recorded := ‹NativeFinalization.Step _ _ _ _ _ _›
    have kept := ledgerTrain recorded
    exact kept

private theorem ledgerNative {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    LedgerEdge s.fleet t.fleet p := by
  cases step <;> try exact Or.inl ⟨rfl, rfl, rfl, rfl⟩
  case fleet => exact ledgerTimed (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact ledgerTimed (by assumption)
      | exact ledgerObserved (by assumption)
      | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨rfl, observed⟩
    · exact ledgerTimed actual
    · exact ledgerObserved observed
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
      | exact Or.inl ⟨rfl, rfl, rfl, rfl⟩
      | exact ledgerTimed (by assumption)
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact Or.inl ⟨rfl, rfl, rfl, rfl⟩
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact Or.inl ⟨rfl, rfl, rfl, rfl⟩
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try first
      | exact Or.inl ⟨rfl, rfl, rfl, rfl⟩
      | exact ledgerTimed (by assumption)
    case cancelWorkerReservation => cases ‹Option Nat› <;> exact Or.inl ⟨rfl, rfl, rfl, rfl⟩
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first
      | exact Or.inl ⟨rfl, rfl, rfl, rfl⟩
      | exact Or.inl (ledgerDuty (by assumption))
  case trainInput =>
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> first
      | exact Or.inl ⟨rfl, rfl, rfl, rfl⟩
      | exact Or.inl (ledgerTrain ‹NativeFinalization.Step _ _ _ _ _ _›)
  case duties => exact Or.inl (ledgerDuty (by assumption))
  case finalization => exact Or.inl (ledgerTrain (by assumption))
  case eligibility =>
    rcases ‹(_ ∧ _ = _) ∨ (_ ∧ _ = _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact ledgerTimed (Audit.originalStep (by assumption))
    · exact Or.inl ⟨rfl, rfl, rfl, rfl⟩
  case creditWrongDelivery =>
    have wrong := ‹Original.creditsWrongDelivery _ _ _›
    simp [RuleRunner.Rules.creditsWrongDelivery] at wrong

private theorem ledgerAt (r : Runner Original) (n : Nat) : LedgerEdge (r.state n).fleet (r.state (n + 1)).fleet (r.owner n) := by
  have h := r.valid n
  cases sender : r.senderEvent n with
  | none =>
    rw [sender] at h
    have original : r.policy n = Original := by simp [Runner.policy]
    have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := h.1
    rw [original] at move
    exact ledgerNative move
  | some _ =>
    rw [sender] at h
    rw [h.2.1.1]
    exact Or.inl ⟨rfl, rfl, rfl, rfl⟩

private def UniqueIssue (s : Admission.State) : Prop :=
  ∀ a ∈ s.occupied, ∀ b ∈ s.occupied, a.key.issue = b.key.issue → a = b

private theorem admissionUnique {s t : Admission.State} {p a} (step : Admission.Step s p a t)
    (prior : UniqueIssue s) : UniqueIssue t := by
  cases step <;> try exact prior
  case reserve =>
    expose_names
    intro a aMem b bMem sameIssue
    rcases List.mem_cons.mp aMem with rfl | aOld <;> rcases List.mem_cons.mp bMem with rfl | bOld
    · rfl
    · exact ((eligible.2.2 b bOld) sameIssue.symm).elim
    · exact ((eligible.2.2 a aOld) sameIssue).elim
    · exact prior a aOld b bOld sameIssue
  case release =>
    intro a aMem b bMem eq
    exact prior a (List.mem_filter.mp aMem).1 b (List.mem_filter.mp bMem).1 eq

private theorem keepsReply {s t : Admission.State} {p a} (step : Admission.Step s p a t)
    {target : Nat} {reply : Admission.Reply} (present : s.replies target = some reply) : t.replies target = some reply := by
  cases step <;> try exact present
  case answer =>
    expose_names
    by_cases same : target = id
    · subst target
      rw [unanswered] at present
      cases present
    · simpa [put, same] using present

private def Indexed (s : Admission.State) : Prop :=
  ∀ id res, s.requests id = some res → res.id = id

private theorem admissionIndex {s t : Admission.State} {p e} (step : Admission.Step s p e t)
    (prior : Indexed s) : Indexed t := by
  cases step <;> try exact prior
  case reserve =>
    expose_names
    intro query res found
    by_cases atNew : query = id
    · subst query
      simp [put] at found
      subst res
      rfl
    · exact prior query res (by simpa [put, atNew] using found)

private def Accounted (s : Admission.State) : Prop :=
  s.occupied.length ≤ s.capacity ∧ (∀ res ∈ s.occupied, s.requests res.id = some res) ∧
    UniqueIssue s ∧ Indexed s

private theorem accountedFrame {s t : Admission.State} (frame : LedgerFrame s t) (prior : Accounted s) : Accounted t := by
  obtain ⟨cap, occ, requests, _⟩ := frame
  simpa only [Accounted, UniqueIssue, Indexed, cap, occ, requests] using prior

private theorem accountedAt (r : Runner Original) (boot : Boots r) (n : Nat) : Accounted (ledger (r.state n).fleet) := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    rw [empty]
    exact ⟨Nat.zero_le _, (fun _ absent => by cases absent), (fun _ absent => by cases absent),
      fun _ _ absent => by cases absent⟩
  | succ n prior =>
    rcases ledgerAt r n with frame | ⟨_, step⟩
    · exact accountedFrame frame prior
    · have keep := nativeAdmissionKeepsHistory step prior.1 prior.2.1
      exact ⟨keep.1, keep.2.1, admissionUnique step prior.2.2.1, admissionIndex step prior.2.2.2⟩

/-- Every occupied slot comes from its immutable request, and the composed
runner never exceeds capacity or reserves the same issue twice. -/
theorem originalAdmissionLedger (r : Runner Original) (boot : Boots r) (n : Nat) :
    (fleet (r.state n)).occupied.length ≤ (fleet (r.state n)).engine.capacity ∧
    (∀ res ∈ (fleet (r.state n)).occupied, (fleet (r.state n)).grants res.id = some res) ∧
    (∀ a ∈ (fleet (r.state n)).occupied, ∀ b ∈ (fleet (r.state n)).occupied, a.key.issue = b.key.issue → a = b) :=
  let accounted := accountedAt r boot n
  ⟨accounted.1, accounted.2.1, accounted.2.2.1⟩

/-- The durable reply cannot be reset by a read, clock, or cutover. -/
theorem originalGrantRepliesPersist (r : Runner Original) {n m id : Nat} {reply : Admission.Reply}
    (later : n ≤ m) (recorded : (fleet (r.state n)).grantReplies id = some reply) :
    (fleet (r.state m)).grantReplies id = some reply := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact recorded
  | succ k prior =>
    rcases ledgerAt r (n + k) with frame | ⟨_, step⟩
    · exact (congrFun frame.2.2.2 id).trans prior
    · exact keepsReply step prior

private theorem replyHasSource {s t : Admission.State} {p e target reply}
    (step : Admission.Step s p e t) (prior : s.replies target = none)
    (received : t.replies target = some reply) :
    p = .dispatch ∧ ∃ res, s.requests target = some res ∧ res.route = .needsGrant ∧
      (s.answer res).1 = reply := by
  cases step <;> try (rw [prior] at received; cases received)
  case answer =>
    expose_names
    by_cases same : target = id
    · subst target
      exact ⟨rfl, r, sent, route, Option.some.inj (by simpa [put] using received)⟩
    · have after : s.replies target = some reply := by simpa [put, same] using received
      rw [prior] at after
      cases after

/-- A new commitment comes from the Dispatch answer for the same issued
request, with today's complete eligibility basis and the required status. -/
theorem originalGrantCommitHasBasis (r : Runner Original) (boot : Boots r) {n id grant}
    (unanswered : (fleet (r.state n)).grantReplies id = none)
    (received : (fleet (r.state (n + 1))).grantReplies id = some (.committed grant)) :
    r.owner n = .dispatch ∧ ∃ res row,
      (fleet (r.state n)).grants id = some res ∧ res.id = id ∧ res.route = .needsGrant ∧
      (world (r.state n)).dispatch.issues res.key.issue = some row ∧ row.row.status = .todo ∧
      res.basis = row.row.basis ∧ row.row.managed = true ∧ PublishedVerdict (r.state n) res.key.issue row := by
  rcases ledgerAt r n with frame | ⟨_, step⟩
  · have before := (congrFun frame.2.2.2 id).symm.trans received
    change (fleet (r.state n)).grantReplies id = _ at before
    rw [unanswered] at before
    cases before
  · obtain ⟨owner, res, sent, route, check⟩ := replyHasSource step unanswered received
    obtain ⟨row, found, todo, current, managed, eligible⟩ := nativeGrantChecksCurrentBasis check
    exact ⟨owner, res, row, sent, (accountedAt r boot n).2.2.2 id res sent, route,
      found, todo, current.symm, managed, eligible⟩

private theorem releaseReason {s t : Admission.State} {p e} (step : Admission.Step s p e t)
    (unique : UniqueIssue s) (res : Admission.Reservation) (held : res ∈ s.occupied)
    (released : res ∉ t.occupied) :
    (∃ why, s.replies res.id = some (.refused why)) ∨
      ∃ x, s.world.dispatch.issues res.key.issue = some x ∧
        (x.key res.key.issue ≠ res.key ∨ x.row.status = .done ∨ x.row.status = .backlog ∨
          x.row.status = .icebox ∨ x.row.status = .triage) := by
  cases step <;> try exact (released held).elim
  case reserve => exact (released (List.mem_cons_of_mem _ held)).elim
  case release =>
    expose_names
    have sameIssue : res.key.issue = r.key.issue := by
      apply Classical.byContradiction
      intro unequal
      exact released (List.mem_filter.mpr ⟨held, by simp [unequal]⟩)
    have same := unique res held r (by assumption) sameIssue
    subst res
    assumption

theorem originalReleaseHasNativeReason (r : Runner Original) (boot : Boots r) (n : Nat)
    (res : Admission.Reservation) (held : res ∈ (fleet (r.state n)).occupied)
    (released : res ∉ (fleet (r.state (n + 1))).occupied) :
    (∃ why, (fleet (r.state n)).grantReplies res.id = some (.refused why)) ∨
      ∃ x, (world (r.state n)).dispatch.issues res.key.issue = some x ∧
        (x.key res.key.issue ≠ res.key ∨ x.row.status = .done ∨ x.row.status = .backlog ∨
          x.row.status = .icebox ∨ x.row.status = .triage) := by
  rcases ledgerAt r n with frame | ⟨_, step⟩
  · have after : res ∈ (ledger (r.state (n + 1)).fleet).occupied := by
      rw [frame.2.1]
      exact held
    exact (released after).elim
  · exact releaseReason step (accountedAt r boot n).2.2.1 res held released

private theorem insertedRequestWasHeld {s t : Admission.State} {p e target res}
    (step : Admission.Step s p e t) (fresh : s.requests target = none) (recorded : t.requests target = some res) :
    res ∈ t.occupied ∧ ∃ row, t.world.dispatch.issues res.key.issue = some row ∧
      row.key res.key.issue = res.key ∧ res.basis = row.row.basis := by
  cases step <;> try (rw [fresh] at recorded; cases recorded)
  case reserve =>
    expose_names
    by_cases exactId : target = id
    · subst target
      simp [put] at recorded
      subst res
      exact ⟨List.mem_cons_self .., x, eligible.1.1, rfl, rfl⟩
    · have old : s.requests target = some res := by simpa [put, exactId] using recorded
      rw [fresh] at old
      cases old

theorem originalRequestBornHeld (r : Runner Original) (boot : Boots r) (n id : Nat) (res : Admission.Reservation)
    (recorded : (fleet (r.state n)).grants id = some res) :
    ∃ m ≤ n, res ∈ (fleet (r.state m)).occupied ∧
      ∃ row, (world (r.state m)).dispatch.issues res.key.issue = some row ∧
        row.key res.key.issue = res.key ∧ res.basis = row.row.basis := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.grants id = some res at recorded
    rw [empty] at recorded
    cases recorded
  | succ n prior =>
    rcases ledgerAt r n with frame | ⟨_, step⟩
    · have before := (congrFun frame.2.2.1 id).symm.trans recorded
      obtain ⟨m, earlier, held, found⟩ := prior before
      exact ⟨m, Nat.le_trans earlier (Nat.le_succ n), held, found⟩
    · cases previous : (fleet (r.state n)).grants id with
      | none => exact ⟨n + 1, Nat.le_refl _, insertedRequestWasHeld step previous recorded⟩
      | some old =>
        have ledgerBefore := accountedAt r boot n
        have keep := nativeAdmissionKeepsHistory step ledgerBefore.1 ledgerBefore.2.1
        have same := Option.some.inj ((keep.2.2 id old previous).symm.trans recorded)
        subst old
        obtain ⟨m, earlier, held, found⟩ := prior previous
        exact ⟨m, Nat.le_trans earlier (Nat.le_succ n), held, found⟩

#print axioms originalRequestBornHeld

theorem originalGrantReplyWasRequested (r : Runner Original) (boot : Boots r) (n id : Nat) {reply : Admission.Reply}
    (recorded : (fleet (r.state n)).grantReplies id = some reply) :
    ∃ res, (fleet (r.state n)).grants id = some res ∧ res.route = .needsGrant := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.grantReplies id = some reply at recorded
    rw [empty] at recorded
    cases recorded
  | succ n prior =>
    rcases ledgerAt r n with frame | ⟨_, edge⟩
    · obtain ⟨res, sent, route⟩ := prior ((congrFun frame.2.2.2 id).symm.trans recorded)
      exact ⟨res, (congrFun frame.2.2.1 id).trans sent, route⟩
    · have accounted := accountedAt r boot n
      have keeps := (nativeAdmissionKeepsHistory edge accounted.1 accounted.2.1).2.2
      cases previous : (fleet (r.state n)).grantReplies id with
      | none =>
        obtain ⟨_, res, sent, route, _⟩ := replyHasSource edge previous recorded
        exact ⟨res, keeps id res sent, route⟩
      | some old =>
        have stable := keepsReply edge previous
        have same := Option.some.inj (stable.symm.trans recorded)
        subst old
        obtain ⟨res, sent, route⟩ := prior previous
        exact ⟨res, keeps id res sent, route⟩

#print axioms originalGrantReplyWasRequested

#print axioms originalGrantCommitHasBasis
#print axioms originalReleaseHasNativeReason

#print axioms originalAdmissionLedger
#print axioms originalGrantRepliesPersist

end Engine.V7.Proofs.R12b
