import Engine.Proofs.FairContinuation.All
import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12a2.ReadyFork

namespace Engine.V7.Contracts.Proofs.R12a2

open Engine.V6 TimedFleet RuleRunner

private def close : CloseProbe := ⟨7, ⟨0, 0⟩, 0, 0, 3, 0⟩
private def currentCheck : CheckSubject := ⟨11, 2⟩
private def oldCheck : CheckSubject := ⟨11, 1⟩
private def verification : ApprovedVerification := ⟨1, [currentCheck], .noRepository currentCheck⟩
private def basis : CloseBasis := { issueRevision := 2, verification := some verification }
private def active : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def unchecked : Issue := { active with closeBasis := basis }
private def checked : Issue := { unchecked with closeBasis := { basis with
    results := put basis.results oldCheck (some .holds) } }
private def mutant : Rules := { fleet := .creditsOldCheck }
private def submit : TimedFleet.Event := .base (.terminal (.submit 7))
private def answer : TimedFleet.Event := .base (.terminal (.answer 7))
private def recordBasis : TimedFleet.Event := .base (.engine (.engine (.basisRecorded 0)))
private def stop : TerminalRequest := .stop close.key (.person 0) 0 3
private def stopSubmission : TimedFleet.Event := .base (.terminal (.submit 8))
private def stopAnswer : TimedFleet.Event := .base (.terminal (.answer 8))

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }
private def withIssue (s : TimedFleet.State) (row : Issue) : TimedFleet.State :=
  let f := s.fleet
  let w := f.engine.world
  let d := { w.dispatch with issues := put w.dispatch.issues 0 (some row) }
  { s with fleet := { f with engine := { f.engine with world := { w with dispatch := d } } } }
private def based (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := accepted merge
  capture s recordBasis (withIssue s.fleet unchecked)
private def withOldMark (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := based merge
  let f := NativeDuties.recordCheck s.fleet close.key unchecked oldCheck (some .holds) 10
  { s with fleet := f, native := { s.native with
    duties := s.native.duties.markSource (.check oldCheck) close.key 10
    choice := s.native.captureChoice s.fleet f } }
private def submitted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := withOldMark merge
  let f := { s.fleet.fleet with finalRequests := put s.fleet.fleet.finalRequests 7 (some close.payload) }
  capture s submit { s.fleet with fleet := f }

private def submittedBoth (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := submitted merge
  let f := { s.fleet.fleet with finalRequests := put s.fleet.fleet.finalRequests 8 (some stop) }
  capture s stopSubmission { s.fleet with fleet := f }

private def closed : Issue := { checked with row := checked.row.edit .done true, closed := some close.key }
private def deniedAfter (s : RuleRunner.State) : TimedFleet.State :=
  let rejection : TerminalState := { s.fleet.fleet.terminal with
    replies := put s.fleet.fleet.finalReplies 7 (some .refused)
    architectNext := put s.fleet.fleet.refusalActs 7 (some 0) }
  s.fleet.afterBase (.terminal (.answer 7)) (s.fleet.fleet.applyTerminal rejection)

private def creditedAfter (s : RuleRunner.State) : TimedFleet.State :=
  let f := withIssue s.fleet closed
  { f with fleet := { f.fleet with finalReplies := put f.fleet.finalReplies 7 (some .committed) } }

private def originalAfterClose (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := submittedBoth merge
  capture s answer (deniedAfter s)

private def mutantAfterClose (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := submittedBoth merge
  capture s answer (creditedAfter s)

private theorem modesAfterIssue {s : TimedFleet.State} {old row : Issue}
    (prior : (NativeDrain.world s).dispatch.issues 0 = some old)
    (stamp : row.modeEpoch = old.modeEpoch) (mode : row.stepless = old.stepless) :
    ∀ i x, (NativeDrain.world s).dispatch.issues i = some x →
      ∃ y, (NativeDrain.world (withIssue s row)).dispatch.issues i = some y ∧
        y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless := by
  intro i x found
  by_cases atIssue : i = 0
  · subst i
    have same := Option.some.inj (prior.symm.trans found)
    subst x
    exact ⟨row, rfl, stamp, mode⟩
  · refine ⟨x, ?_, rfl, rfl⟩
    change put (NativeDrain.world s).dispatch.issues 0 (some row) i = some x
    simpa [put, atIssue] using found

private theorem basisStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (accepted merge) .dispatch (.fleet recordBasis) (based merge) := by
  let s := accepted merge
  let f := withIssue s.fleet unchecked
  have move : TimedFleet.Step s.fleet .dispatch recordBasis f :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.recordBasis _ 0 active basis rfl rfl) rfl) trivial trivial)
      trivial trivial
  refine .fleet _ (.native move) (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, ?_⟩ ⟨modesAfterIssue (old := active) rfl rfl rfl, ?_, ?_⟩
  · intro x y before after
    have first : active = x := Option.some.inj before
    have second : unchecked = y := Option.some.inj after
    subst x
    subst y
    exact ⟨rfl, rfl⟩
  · rintro _ ⟨kind, _⟩ _ impossible
    cases kind <;> cases impossible
  · rintro _ ⟨kind, _⟩ impossible
    cases kind <;> cases impossible

private theorem markOld (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (based merge) .dispatch (.duties (.check close.key oldCheck (some .holds) 10))
      (withOldMark merge) :=
  .duties _ trivial (.check _ _ _ _ _ _ _ unchecked rfl rfl rfl (by intro impossible; cases impossible) ⟨rfl, rfl⟩)
    (by intro _ impossible; cases impossible)

private theorem submitClose (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (withOldMark merge) .agent (.fleet submit) (submitted merge) := by
  let s := withOldMark merge
  have launch : TimedFleet.Step s.fleet .agent submit (submitted merge).fleet :=
    .base _ _ _ _ (.terminal _ _ _ _ (.submit _ 7 close.payload rfl ⟨checked, rfl, rfl, rfl, rfl, ⟨rfl, rfl⟩⟩)
      trivial) trivial trivial
  refine .fleet _ (.native launch) (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, trivial⟩ ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    change (if decide (7 = id ∧ s.fleet.fleet.finalRequests id = none) &&
        ((submitted merge).fleet.fleet.finalRequests id).any (fun req => decide (req.key.issue = i))
      then ((world s).dispatch.issues i).map
        (fun x => ⟨id, .terminalRequest, NativeDrain.issueMode x,
          (((submitted merge).fleet.fleet.finalRequests id).map fun
            | .close _ _ epoch _ | .stop _ _ epoch _ => epoch).getD x.modeEpoch⟩)
      else none) = some effect at captured
    have sameId : id = 7 := by
      by_cases same : id = 7
      · exact same
      · simp [Ne.symm same] at captured
    subst id
    by_cases atIssue : i = 0
    · subst i
      have same : (⟨7, .terminalRequest, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
      subst effect
      exact ⟨rfl, rfl, checked, rfl, (by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
    · change (if decide (0 = i) then _ else none) = some effect at captured
      simp [Ne.symm atIssue] at captured
  · rintro _ ⟨kind, _⟩ impossible
    cases kind <;> cases impossible

private theorem submitStop (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (submitted merge) .agent (.fleet stopSubmission) (submittedBoth merge) := by
  let s := submitted merge
  let t := (submittedBoth merge).fleet
  have startStop : TimedFleet.Step s.fleet .agent stopSubmission t :=
    .base _ _ _ _ (.terminal _ _ _ _ (.submit _ 8 stop rfl
      ⟨checked, rfl, rfl, rfl, rfl, (by intro _ impossible; cases impossible)⟩) trivial) trivial trivial
  refine .fleet _ (.native startStop) (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, trivial⟩ ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    change (if decide (8 = id ∧ s.fleet.fleet.finalRequests id = none) &&
        (t.fleet.finalRequests id).any (fun req => decide (req.key.issue = i))
      then ((world s).dispatch.issues i).map
        (fun x => ⟨id, .terminalRequest, NativeDrain.issueMode x,
          ((t.fleet.finalRequests id).map fun
            | .close _ _ epoch _ | .stop _ _ epoch _ => epoch).getD x.modeEpoch⟩)
      else none) = some effect at captured
    have atId : id = 8 := by
      by_cases same : id = 8
      · exact same
      · simp [Ne.symm same] at captured
    subst id
    by_cases atIssue : i = 0
    · subst i
      have same : (⟨8, .terminalRequest, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect :=
        Option.some.inj captured
      subst effect
      exact ⟨rfl, rfl, checked, rfl, (by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
    · change (if decide (0 = i) then _ else none) = some effect at captured
      simp [Ne.symm atIssue] at captured
  · rintro _ ⟨kind, _⟩ impossible
    cases kind <;> cases impossible

private theorem missingCurrent (merge : OpaqueMerge.State) : ¬ close.payload.ready (world (submittedBoth merge)) := by
  rintro ⟨x, found, _, _, _, holds, _⟩
  have same : checked = x := Option.some.inj found
  subst x
  obtain ⟨_, v, found, checkedAll, _⟩ := holds
  have same : verification = v := Option.some.inj found
  subst v
  cases checkedAll currentCheck (List.mem_cons_self ..)

private theorem forkClose (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (submittedBoth merge) .dispatch (.fleet answer) (originalAfterClose merge) ∧
    RuleRunner.Step mutant (submittedBoth merge) .dispatch (.fleet answer) (mutantAfterClose merge) := by
  let s := submittedBoth merge
  let refusal : TerminalState := { s.fleet.fleet.terminal with
    replies := put s.fleet.fleet.finalReplies 7 (some .refused)
    architectNext := put s.fleet.fleet.refusalActs 7 (some 0) }
  have good : TimedFleet.Step s.fleet .dispatch answer (deniedAfter s) :=
    .base _ _ _ _ (.terminal _ _ _ refusal (.refuse _ 7 close.payload rfl rfl (missingCurrent merge)) trivial)
      trivial trivial
  let credited : CloseBasis := { checked.closeBasis with
    results := put checked.closeBasis.results currentCheck (some .holds) }
  have credit : Audit.CloseEvidenceWith mutant.fleet checked.closeBasis credited :=
    .creditsOldSubject _ oldCheck currentCheck rfl (by decide) rfl rfl
  have holds : credited.holds checked.row.basis.revision := by
    refine ⟨rfl, verification, rfl, ?_, rfl, rfl, rfl⟩
    intro c member
    change c ∈ [currentCheck] at member
    rw [List.mem_singleton] at member
    subst c
    rfl
  have bad := Audit.MoveWith.acceptsWrongCloseEvidence s.fleet 7 0 0 close.key 3 checked credited
    rfl rfl rfl rfl rfl (.inl rfl) rfl rfl ⟨rfl, rfl⟩ credit holds
  refine ⟨.fleet _ (.native good) (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, trivial⟩ ?_, .fleet _ bad (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, trivial⟩ ?_⟩
  · refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ impossible
      cases kind <;> try cases impossible
      by_cases atId : id = 7
      · subst id
        cases impossible
      · simp [NativeDrain.captureCommit, answer, Ne.symm atId] at impossible
  · refine ⟨modesAfterIssue (old := checked) (row := closed) rfl rfl rfl, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ recorded
      cases kind <;> try cases recorded
      have atId : id = 7 := by
        by_cases same : id = 7
        · exact same
        · simp [NativeDrain.captureCommit, answer, Ne.symm same] at recorded
      subst id
      have atIssue : i = 0 := by
        change decide (0 = i) = true at recorded
        simpa [eq_comm] using recorded
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have same : (⟨7, .terminalRequest, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
      subst effect
      exact ⟨checked, rfl, .inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩

/-- The configured run reaches a live architect, records the old result on
its actual check subject, and then submits an authenticated close. Both
Dispatch handlers use the same request at the fork. -/
theorem configuredOlderCheckFork (merge : OpaqueMerge.State) :
    ∃ before good bad : RuleRunner.State,
      RuleRunner.Path Original (grantLaunchState merge 0) before ∧
      (fleet before).finalRequests 7 = some close.payload ∧ (fleet before).finalReplies 7 = none ∧
      (world before).dispatch.issues 0 = some checked ∧
      currentCheck ∈ verification.agreed ∧ currentCheck.check = oldCheck.check ∧
      currentCheck.subject ≠ oldCheck.subject ∧ checked.closeBasis.results oldCheck = some .holds ∧
      checked.closeBasis.results currentCheck ≠ some .holds ∧
      RuleRunner.Step Original before .dispatch (.fleet answer) good ∧
      RuleRunner.Step mutant before .dispatch (.fleet answer) bad ∧
      (fleet good).finalReplies 7 = some .refused ∧ (fleet bad).finalReplies 7 = some .committed ∧
      TerminalEffect close.payload (world bad) := by
  obtain ⟨s, r, reaches, ingress, ready, _⟩ := configuredReadyPrefix merge
  obtain ⟨refuses, commits⟩ := forkClose merge
  refine ⟨submittedBoth merge, originalAfterClose merge, mutantAfterClose merge, ?_, rfl, rfl, rfl,
    List.mem_cons_self .., rfl, by decide, rfl, (by intro impossible; cases impossible), refuses, commits,
    rfl, rfl, ⟨closed, rfl, rfl, rfl⟩⟩
  exact .next (.next (.next (.next (.next (.next reaches ingress) ready) (basisStep merge))
    (markOld merge)) (submitClose merge)) (submitStop merge)

private def stopped : Issue := checked.withStop close.key (.person 0)

private def stopGood (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := originalAfterClose merge
  let world := (world s).stopFamily close.key checked (.person 0)
  let f := { s.fleet.fleet with
    engine := { s.fleet.fleet.engine with world }
    finalReplies := put s.fleet.fleet.finalReplies 8 (some .committed) }
  capture s stopAnswer { s.fleet with fleet := f }

private def stopBad (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := mutantAfterClose merge
  let f := { s.fleet.fleet with
    finalReplies := put s.fleet.fleet.finalReplies 8 (some .refused)
    refusalActs := put s.fleet.fleet.refusalActs 8 (some 0) }
  capture s stopAnswer { s.fleet with fleet := f }

private theorem stopAfterRefusal (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (originalAfterClose merge) .dispatch (.fleet stopAnswer) (stopGood merge) := by
  let s := originalAfterClose merge
  let t := (stopGood merge).fleet
  have commit : TerminalCommit stop (world s) (world (stopGood merge)) :=
    .stop _ _ _ _ _ checked rfl rfl (.inl rfl) rfl rfl (by intro _ impossible; cases impossible)
  have move : TimedFleet.Step s.fleet .dispatch stopAnswer t :=
    .base _ _ _ _ (.terminal _ _ _ _ (.accept _ _ stop _ rfl rfl commit) trivial) trivial trivial
  refine .fleet _ (.native move) (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, trivial⟩ ⟨?_, ?_, ?_⟩
  · intro i x found
    by_cases atIssue : i = 0
    · subst i
      have same : checked = x := Option.some.inj found
      subst x
      exact ⟨stopped, rfl, rfl, rfl⟩
    · change put (put (put (fun _ : IssueId => none) 0 (some _)) 0 (some active)) 0 (some checked) i = some x at found
      simp [put, atIssue] at found
  · rintro _ ⟨kind, _⟩ _ impossible
    cases kind <;> cases impossible
  · rintro i ⟨kind, id⟩ recorded
    cases kind <;> try cases recorded
    have atId : id = 8 := by
      by_cases same : id = 8
      · exact same
      · simp [NativeDrain.captureCommit, stopAnswer, Ne.symm same] at recorded
    subst id
    have atIssue : i = 0 := by
      change decide (0 = i) = true at recorded
      exact (of_decide_eq_true recorded).symm
    subst i
    refine ⟨?_, fun _ => rfl⟩
    intro effect found
    have same : (⟨8, .terminalRequest, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
    subst effect
    exact ⟨checked, rfl, .inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩

private theorem staleStopAfterWrongClose (merge : OpaqueMerge.State) :
    RuleRunner.Step mutant (mutantAfterClose merge) .dispatch (.fleet stopAnswer) (stopBad merge) := by
  let s := mutantAfterClose merge
  let t := (stopBad merge).fleet
  have notReady : ¬ stop.ready (world s) := by
    rintro ⟨row, found, epoch, _⟩
    have same : closed = row := Option.some.inj found
    subst row
    cases epoch
  have move : TimedFleet.Step s.fleet .dispatch stopAnswer t :=
    .base _ _ _ _ (.terminal _ _ _ _ (.refuse _ 8 stop rfl rfl notReady) trivial) trivial trivial
  refine .fleet _ (.native move) (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, trivial⟩ ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ impossible
    cases kind <;> cases impossible
  · rintro i ⟨kind, id⟩ recorded
    cases kind <;> try cases recorded
    by_cases same : id = 8
    · subst id
      cases recorded
    · simp [NativeDrain.captureCommit, stopAnswer, Ne.symm same] at recorded

private def oldArchitect : Attempt := ⟨close.key, .architect, .running⟩

private def retirement (s : RuleRunner.State) : RuleRunner.State :=
  { s with fleet := NativeTiming.retireOlder s.fleet 3 oldArchitect }

private theorem retireGood (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (stopGood merge) .daemon (.retireOlder 3) (retirement (stopGood merge)) :=
  .retireOlder _ 3 oldArchitect stopped rfl rfl (Nat.zero_lt_succ _) (by intro impossible; cases impossible)

private theorem retireBad (merge : OpaqueMerge.State) :
    RuleRunner.Step mutant (stopBad merge) .daemon (.retireOlder 3) (retirement (stopBad merge)) :=
  .retireOlder _ 3 oldArchitect closed rfl rfl (Nat.zero_lt_succ _) (by intro impossible; cases impossible)

private def reservation : Admission.Reservation := ⟨3, close.key, ⟨1, 0⟩, .needsGrant⟩
private def slotRelease : TimedFleet.Event := .base (.admission (.release 3))
private def slotReleasedFleet (s : RuleRunner.State) : TimedFleet.State :=
  let f := s.fleet.fleet
  let w := world s
  let empty := { w with daemon := { w.daemon with slots := [] } }
  { s.fleet with fleet := { f with engine := { f.engine with world := empty }, occupied := [] } }
private def slotReleased (s : RuleRunner.State) : RuleRunner.State := capture s slotRelease (slotReleasedFleet s)

private theorem releaseObsolete {rules : Rules} {s : RuleRunner.State} {row : Issue}
    (cfg : s.native.limits = some {}) (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (found : (world s).dispatch.issues 0 = some row)
    (stale : row.key 0 ≠ close.key) (held : (fleet s).occupied = [reservation])
    (onlySlot : (world s).daemon.slots = [0]) :
    RuleRunner.Step rules s .daemon (.fleet slotRelease) (slotReleased s) := by
  have edge : Admission.Step (fleet s).admission .daemon (.release 3)
      { (fleet s).admission with world := (world (slotReleased s)), occupied := [] } := by
    have released := Admission.Step.release (fleet s).admission reservation
      (by change reservation ∈ (fleet s).occupied; rw [held]; exact List.mem_cons_self ..)
      (.inr ⟨row, found, .inl stale⟩)
    simpa [slotReleased, slotReleasedFleet, capture, Fleet.State.admission, held, onlySlot, reservation, close] using released
  have move : TimedFleet.Step s.fleet .daemon slotRelease (slotReleasedFleet s) :=
    .base _ _ _ _ (.admission _ _ _ _ edge trivial trivial) trivial trivial
  refine .fleet _ (.native move) (by intro i attached; rw [unattached] at attached; cases attached)
    ungapped trivial (.inl rfl) ?_ ?_
  · rw [Rules.permitsNativeFleet, cfg]
    exact ⟨by simp [Rules.allowsNormal, unbuffered], trivial⟩
  · rw [Rules.permitsDrainFleet, cfg]
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible

/-- Both arms can consume the same already-authored stop and retire the old
architect. The stop commits only in the arm where close was refused.
No extra agent input is introduced after the divergent close answer. -/
theorem configuredOlderCheckClearsBothSlots (merge : OpaqueMerge.State) :
    ∃ good bad : RuleRunner.State,
      RuleRunner.Path Original (originalAfterClose merge) good ∧
      RuleRunner.Path mutant (mutantAfterClose merge) bad ∧
      (fleet good).finalReplies 7 = some .refused ∧ (fleet good).finalReplies 8 = some .committed ∧
      (fleet bad).finalReplies 7 = some .committed ∧ (fleet bad).finalReplies 8 = some .refused ∧
      (fleet good).occupied = [] ∧ (fleet bad).occupied = [] ∧
      (world good).daemon.attempts 3 = some { oldArchitect with phase := .ended } ∧
      (world bad).daemon.attempts 3 = some { oldArchitect with phase := .ended } := by
  let g := retirement (stopGood merge)
  let b := retirement (stopBad merge)
  have dg : RuleRunner.Step Original g .daemon (.fleet slotRelease) (slotReleased g) :=
    releaseObsolete (row := stopped) rfl rfl rfl rfl rfl (by intro impossible; cases impossible) rfl rfl
  have db : RuleRunner.Step mutant b .daemon (.fleet slotRelease) (slotReleased b) :=
    releaseObsolete (row := closed) rfl rfl rfl rfl rfl (by intro impossible; cases impossible) rfl rfl
  exact ⟨slotReleased g, slotReleased b, .next (.next (.next .initial (stopAfterRefusal merge)) (retireGood merge)) dg,
    .next (.next (.next .initial (staleStopAfterWrongClose merge)) (retireBad merge)) db,
    rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

#print axioms configuredOlderCheckClearsBothSlots

#print axioms configuredOlderCheckFork

end Engine.V7.Contracts.Proofs.R12a2
