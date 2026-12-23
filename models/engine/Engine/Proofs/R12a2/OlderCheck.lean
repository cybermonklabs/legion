import Engine.Proofs.FairContinuation.All
import Engine.Proofs.FairContinuation.Script
import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12a2.ReadyFork
import Engine.Proofs.R12a2.SettledTail

import Engine.Proofs.R12a2.OriginalClose
noncomputable section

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

private theorem checkedIssueElsewhere (merge : OpaqueMerge.State) {i : IssueId} (different : i ≠ 0) :
    (world (submittedBoth merge)).dispatch.issues i = none := by
  change put (put (put (put (fun _ : IssueId => none) 0 (some _)) 0 (some active))
    0 (some unchecked)) 0 (some checked) i = none
  simp [put, different]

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
  capture s stopAnswer (s.fleet.afterBase (.terminal (.answer 8)) f)

private theorem stopAfterRefusal (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (originalAfterClose merge) .dispatch (.fleet stopAnswer) (stopGood merge) := by
  let s := originalAfterClose merge
  let t := (stopGood merge).fleet
  have commit : TerminalCommit stop (world s) (world (stopGood merge)) :=
    .stop _ _ _ _ _ checked rfl rfl (.inl rfl) rfl rfl (by intro _ impossible; cases impossible)
  have move : TimedFleet.Step s.fleet .dispatch stopAnswer t :=
    .base s.fleet .dispatch (.terminal (.answer 8)) _
      (.terminal s.fleet.fleet .dispatch (.answer 8) _
        (.accept s.fleet.fleet.terminal 8 stop _ rfl rfl commit) trivial) trivial trivial
  refine .fleet _ (.native move) (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, trivial⟩ ⟨?_, ?_, ?_⟩
  · intro i x found
    by_cases atIssue : i = 0
    · subst i
      have same : checked = x := Option.some.inj found
      subst x
      exact ⟨stopped, rfl, rfl, rfl⟩
    · change (world (submittedBoth merge)).dispatch.issues i = some x at found
      rw [checkedIssueElsewhere merge atIssue] at found
      cases found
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
    .base s.fleet .dispatch (.terminal (.answer 8)) _
      (.terminal s.fleet.fleet .dispatch (.answer 8) _
        (.refuse s.fleet.fleet.terminal 8 stop rfl rfl notReady) trivial) trivial trivial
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
  .retireOlder _ 3 oldArchitect stopped rfl rfl (.inl (Nat.zero_lt_succ _)) (by intro impossible; cases impossible)

private theorem retireBad (merge : OpaqueMerge.State) :
    RuleRunner.Step mutant (stopBad merge) .daemon (.retireOlder 3) (retirement (stopBad merge)) :=
  .retireOlder _ 3 oldArchitect closed rfl rfl (.inl (Nat.zero_lt_succ _)) (by intro impossible; cases impossible)

private def reservation : Admission.Reservation := ⟨3, close.key, ⟨1, 0⟩, .needsGrant⟩
private def slotRelease : TimedFleet.Event := .base (.admission (.release 3))
private def slotReleasedFleet (s : RuleRunner.State) : TimedFleet.State :=
  let f := s.fleet.fleet
  let w := world s
  let empty := { w with daemon := { w.daemon with slots := [] } }
  { s.fleet with fleet := { f with engine := { f.engine with world := empty }, occupied := [] } }
private def slotReleased (s : RuleRunner.State) : RuleRunner.State := capture s slotRelease (slotReleasedFleet s)

private theorem releaseObsolete {rules : Rules} {s : RuleRunner.State} {row : Issue}
    (parent : rules.parent = .original)
    (cfg : s.native.limits = some {}) (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (found : (world s).dispatch.issues 0 = some row)
    (stale : row.key 0 ≠ close.key) (held : (fleet s).occupied = [reservation])
    (onlySlot : (world s).daemon.slots = [0])
    (keepsRelease : rules.admission ≠ .dropsStoppedSlotRelease := by decide) :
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
    ungapped trivial (.inl parent) ?_ ?_
  · simp only [Rules.permitsNativeFleet, cfg, slotRelease, ite_eq_right keepsRelease]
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
    releaseObsolete (row := stopped) rfl rfl rfl rfl rfl rfl (by intro impossible; cases impossible) rfl rfl
  have db : RuleRunner.Step mutant b .daemon (.fleet slotRelease) (slotReleased b) :=
    releaseObsolete (row := closed) rfl rfl rfl rfl rfl rfl (by intro impossible; cases impossible) rfl rfl
  exact ⟨slotReleased g, slotReleased b, .next (.next (.next .initial (stopAfterRefusal merge)) (retireGood merge)) dg,
    .next (.next (.next .initial (staleStopAfterWrongClose merge)) (retireBad merge)) db,
    rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

private def closePolicy (wrong : Bool) : Rules := if wrong then mutant else Original
private def closeResult (merge : OpaqueMerge.State) (wrong : Bool) : RuleRunner.State :=
  if wrong then mutantAfterClose merge else originalAfterClose merge
private def stopResult (merge : OpaqueMerge.State) (wrong : Bool) : RuleRunner.State :=
  if wrong then stopBad merge else stopGood merge
private def cleaned (merge : OpaqueMerge.State) (wrong : Bool) : RuleRunner.State :=
  slotReleased (retirement (stopResult merge wrong))

private def sharedState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 6 then grantLaunchState merge n else
  match n with
  | 7 => configuredReadyBuffer merge
  | 8 => accepted merge
  | 9 => based merge
  | 10 => withOldMark merge
  | 11 => submitted merge
  | _ => submittedBoth merge

private def prefixState (merge : OpaqueMerge.State) (wrong : Bool) (n : Nat) : RuleRunner.State :=
  if n ≤ 12 then sharedState merge n else
  match n with
  | 13 => closeResult merge wrong
  | 14 => stopResult merge wrong
  | 15 => retirement (stopResult merge wrong)
  | _ => cleaned merge wrong

private def prefixOwner (n : Nat) : Part :=
  if n < 6 then grantLaunchOwner n else
  match n with
  | 8 | 9 | 12 | 13 | 16 | 19 | 22 => .dispatch
  | 10 | 11 | 20 | 21 | 23 | 24 => .agent
  | _ => .daemon

private def prefixSenderEvent : Nat → Option SenderAction
  | 16 => some (.offer (.grant 3))
  | 17 => some (.arrive (.grant 3))
  | 18 => some (.receive (.grant 3))
  | 19 => some (.offer (.terminal 7))
  | 20 => some (.arrive (.terminal 7))
  | 21 => some (.receive (.terminal 7))
  | 22 => some (.offer (.terminal 8))
  | 23 => some (.arrive (.terminal 8))
  | 24 => some (.receive (.terminal 8))
  | _ => none

private def prefixEvent (n : Nat) : RuleRunner.Event :=
  if n < 6 then grantLaunchEvent n else
  match n with
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => .fleet recordBasis
  | 9 => .duties (.check close.key oldCheck (some .holds) 10)
  | 10 => .fleet submit
  | 11 => .fleet stopSubmission
  | 12 => .fleet answer
  | 13 => .fleet stopAnswer
  | 14 => .retireOlder 3
  | 15 => .fleet slotRelease
  | _ => .sender ((prefixSenderEvent n).getD (.offer (.grant 3)))

private def grantReply : ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def closeReply (wrong : Bool) : ReplyPayload := .terminal (if wrong then .committed else .refused)
private def stopReply (wrong : Bool) : ReplyPayload := .terminal (if wrong then .refused else .committed)
private def grantRead : SenderState := CloseMail.received {} (.grant 3) grantReply
private def closeRead (wrong : Bool) : SenderState :=
  CloseMail.received grantRead (.terminal 7) (closeReply wrong)
private def allRead (wrong : Bool) : SenderState :=
  CloseMail.received (closeRead wrong) (.terminal 8) (stopReply wrong)

private def prefixSender (wrong : Bool) (n : Nat) : SenderState :=
  if n ≤ 16 then {} else
  match n with
  | 17 => CloseMail.offered {} (.grant 3)
  | 18 => CloseMail.arrived {} (.grant 3)
  | 19 => grantRead
  | 20 => CloseMail.offered grantRead (.terminal 7)
  | 21 => CloseMail.arrived grantRead (.terminal 7)
  | 22 => closeRead wrong
  | 23 => CloseMail.offered (closeRead wrong) (.terminal 8)
  | 24 => CloseMail.arrived (closeRead wrong) (.terminal 8)
  | _ => allRead wrong

private theorem normalComposed {rules : Rules} {s t : RuleRunner.State} {p e mailbox}
    (move : RuleRunner.Step rules s p e t) (quiet : s.native.pendingInput = none) :
    ComposedStep rules s mailbox p e none t mailbox :=
  CloseMail.normalLocalStep move (by simp [Rules.allowsNormal, quiet])

private theorem closeMutantFleet {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p (.fleet e) t)
    (timing : ∀ f, Original.permitsNativeFleet s e f → mutant.permitsNativeFleet s e f) :
    RuleRunner.Step mutant s p (.fleet e) t := by
  cases move with
  | fleet raw mode gap permit parent native drain =>
    exact .fleet _ (.native (Audit.originalStep raw)) mode gap permit parent (timing _ native) drain
  | admission raw mode gap permit parent native drain =>
    exact .admission _ raw mode gap permit parent (timing _ native) drain
  | parent raw mode gap permit native drain =>
    exact .parent _ raw mode gap permit (timing _ native) drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem closeMutantGrant (merge : OpaqueMerge.State) (n : Nat) (within : n < 6) :
    RuleRunner.Step mutant (grantLaunchState merge n) (grantLaunchOwner n) (grantLaunchEvent n)
      (grantLaunchState merge (n + 1)) := by
  have move := grantLaunchStep merge n within
  rcases n with _ | _ | _ | _ | _ | _ | n
  · exact closeMutantFleet move (fun _ h => h)
  · cases move
    exact .eligibility _ _ (by assumption) (.native (Audit.originalStep (by assumption)))
      (by assumption) (by assumption) (by assumption) (by assumption)
  · exact closeMutantFleet move (fun _ h => h)
  · exact closeMutantFleet move (fun _ h => h)
  · exact closeMutantFleet move (fun _ h => h)
  · apply closeMutantFleet move
    intro f allowed
    have cfg : (grantLaunchState merge 5).native.limits = some {} := rfl
    simp only [Rules.permitsNativeFleet, cfg] at allowed ⊢
    refine ⟨allowed.1, allowed.2.1, ?_⟩
    intro attempt found
    exact ⟨.inl (by
      have same : (⟨close.key, .architect, .pending⟩ : Attempt) = attempt := Option.some.inj found
      subst attempt
      exact ⟨active, rfl, rfl, .inl rfl⟩), (allowed.2.2 attempt found).2⟩
  · omega

private theorem sharedGrantEdges (merge : OpaqueMerge.State) (wrong : Bool) (n : Nat) (within : n < 6) :
    ComposedStep (closePolicy wrong) (prefixState merge wrong n) (prefixSender wrong n) (prefixOwner n)
      (prefixEvent n) (prefixSenderEvent n) (prefixState merge wrong (n + 1)) (prefixSender wrong (n + 1)) := by
  have quiet : (grantLaunchState merge n).native.pendingInput = none := by
    rcases n with _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega
  have tag : prefixSenderEvent n = none := by
    rcases n with _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega
  have a : n ≤ 6 := by omega
  have b : n + 1 ≤ 6 := by omega
  have c : n ≤ 16 := by omega
  have d : n + 1 ≤ 16 := by omega
  have pre : n ≤ 12 := by omega
  have post : n + 1 ≤ 12 := by omega
  simp only [prefixState, sharedState, a, b, pre, post, prefixOwner, prefixEvent, within, ite_true,
    prefixSender, c, d, tag]
  cases wrong
  · exact normalComposed (grantLaunchStep merge n within) quiet
  · exact normalComposed (closeMutantGrant merge n within) quiet

private theorem allMailEdges (merge : OpaqueMerge.State) (wrong : Bool) :
    let s := cleaned merge wrong
    let rules := closePolicy wrong
    (ComposedStep rules s {} .dispatch (.sender (.offer (.grant 3))) (some (.offer (.grant 3))) s
      (CloseMail.offered {} (.grant 3)) ∧
    ComposedStep rules s (CloseMail.offered {} (.grant 3)) .daemon (.sender (.arrive (.grant 3)))
      (some (.arrive (.grant 3))) s (CloseMail.arrived {} (.grant 3)) ∧
    ComposedStep rules s (CloseMail.arrived {} (.grant 3)) .daemon (.sender (.receive (.grant 3)))
      (some (.receive (.grant 3))) s grantRead) ∧
    (ComposedStep rules s grantRead .dispatch (.sender (.offer (.terminal 7))) (some (.offer (.terminal 7))) s
      (CloseMail.offered grantRead (.terminal 7)) ∧
    ComposedStep rules s (CloseMail.offered grantRead (.terminal 7)) .agent (.sender (.arrive (.terminal 7)))
      (some (.arrive (.terminal 7))) s (CloseMail.arrived grantRead (.terminal 7)) ∧
    ComposedStep rules s (CloseMail.arrived grantRead (.terminal 7)) .agent (.sender (.receive (.terminal 7)))
      (some (.receive (.terminal 7))) s (closeRead wrong)) ∧
    (ComposedStep rules s (closeRead wrong) .dispatch (.sender (.offer (.terminal 8))) (some (.offer (.terminal 8))) s
      (CloseMail.offered (closeRead wrong) (.terminal 8)) ∧
    ComposedStep rules s (CloseMail.offered (closeRead wrong) (.terminal 8)) .agent (.sender (.arrive (.terminal 8)))
      (some (.arrive (.terminal 8))) s (CloseMail.arrived (closeRead wrong) (.terminal 8)) ∧
    ComposedStep rules s (CloseMail.arrived (closeRead wrong) (.terminal 8)) .agent (.sender (.receive (.terminal 8)))
      (some (.receive (.terminal 8))) s (allRead wrong)) := by
  have grant : ∀ id, RequestRef.grant 3 ≠ .work id := by intro _ impossible; cases impossible
  have terminal (request : Nat) : ∀ id, RequestRef.terminal request ≠ .work id := by intro _ impossible; cases impossible
  have recorded {req : RequestRef} (present : req = .grant 3 ∨ req = .terminal 7 ∨ req = .terminal 8) :
      RequestRecorded (cleaned merge wrong) req := by
    rcases present with rfl | rfl | rfl <;> cases wrong <;> intro impossible <;> cases impossible
  have quiet : (cleaned merge wrong).native.pendingInput = none := by cases wrong <;> rfl
  refine ⟨CloseMail.exchange grant (recorded (.inl rfl)) (by cases wrong <;> rfl)
      (CloseMail.vacantEmpty _) quiet,
    CloseMail.exchange (terminal 7) (recorded (.inr (.inl rfl))) (by cases wrong <;> rfl)
      ⟨rfl, rfl, rfl⟩ quiet,
    CloseMail.exchange (terminal 8) (recorded (.inr (.inr rfl))) (by cases wrong <;> rfl)
      ⟨rfl, rfl, rfl⟩ quiet⟩

private theorem closePrefixStep (merge : OpaqueMerge.State) (wrong : Bool) (n : Nat) (bound : n < 25) :
    ComposedStep (closePolicy wrong) (prefixState merge wrong n) (prefixSender wrong n) (prefixOwner n)
      (prefixEvent n) (prefixSenderEvent n) (prefixState merge wrong (n + 1)) (prefixSender wrong (n + 1)) := by
  by_cases boot : n < 6
  · exact sharedGrantEdges merge wrong n boot
  have phases : n = 6 ∨ n = 7 ∨ n = 8 ∨ n = 9 ∨ n = 10 ∨ n = 11 ∨ n = 12 ∨ n = 13 ∨
      n = 14 ∨ n = 15 ∨ n = 16 ∨ n = 17 ∨ n = 18 ∨ n = 19 ∨ n = 20 ∨ n = 21 ∨
      n = 22 ∨ n = 23 ∨ n = 24 := by omega
  rcases phases with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl |
    rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl
  · exact normalComposed (configuredReadyIngress merge _) rfl
  · exact CloseMail.acceptReadyLocalStep (configuredReadyHandler merge _ (by cases wrong <;> rfl)) rfl
  · cases wrong
    · exact normalComposed (basisStep merge) rfl
    · exact normalComposed (closeMutantFleet (basisStep merge) (fun _ h => h)) rfl
  · cases wrong
    · exact normalComposed (markOld merge) rfl
    · have move := markOld merge
      cases move
      exact normalComposed (.duties _ (by assumption) (by assumption) (by assumption)) rfl
  · cases wrong
    · exact normalComposed (submitClose merge) rfl
    · exact normalComposed (closeMutantFleet (submitClose merge) (fun _ h => h)) rfl
  · cases wrong
    · exact normalComposed (submitStop merge) rfl
    · exact normalComposed (closeMutantFleet (submitStop merge) (fun _ h => h)) rfl
  · cases wrong
    · exact normalComposed (forkClose merge).1 rfl
    · exact normalComposed (forkClose merge).2 rfl
  · cases wrong
    · exact normalComposed (stopAfterRefusal merge) rfl
    · exact normalComposed (staleStopAfterWrongClose merge) rfl
  · cases wrong
    · exact normalComposed (retireGood merge) rfl
    · exact normalComposed (retireBad merge) rfl
  · cases wrong
    · exact normalComposed (releaseObsolete (row := stopped) rfl rfl rfl rfl rfl rfl
        (by intro impossible; cases impossible) rfl rfl) rfl
    · exact normalComposed (releaseObsolete (row := closed) rfl rfl rfl rfl rfl rfl
        (by intro impossible; cases impossible) rfl rfl) rfl
  · exact (allMailEdges merge wrong).1.1
  · exact (allMailEdges merge wrong).1.2.1
  · exact (allMailEdges merge wrong).1.2.2
  · exact (allMailEdges merge wrong).2.1.1
  · exact (allMailEdges merge wrong).2.1.2.1
  · exact (allMailEdges merge wrong).2.1.2.2
  · exact (allMailEdges merge wrong).2.2.1
  · exact (allMailEdges merge wrong).2.2.2.1
  · exact (allMailEdges merge wrong).2.2.2.2

/-- The same composed tape is shared through the close answer. The
independent mailbox records agree on request and arrival in both arms. -/
def olderCheckPrefix (merge : OpaqueMerge.State) (wrong : Bool) :
    FairContinuation.Prefix (closePolicy wrong) 25 where
  state := prefixState merge wrong
  sender := prefixSender wrong
  owner := prefixOwner
  event := prefixEvent
  senderEvent := prefixSenderEvent
  valid := closePrefixStep merge wrong

private def cleanedRow (wrong : Bool) : Issue := if wrong then closed else stopped

private theorem cleanedIssue (merge : OpaqueMerge.State) (wrong : Bool) (i : IssueId) :
    (world (cleaned merge wrong)).dispatch.issues i = if i = 0 then some (cleanedRow wrong) else none := by
  by_cases same : i = 0
  · subst i
    cases wrong <;> rfl
  · rw [ite_eq_right same]
    have absent := checkedIssueElsewhere merge same
    cases wrong
    · change ((world (submittedBoth merge)).stopFamily close.key checked (.person 0)).dispatch.issues i = none
      simp [World.stopFamily, put, close, same, absent]
    · change put (world (submittedBoth merge)).dispatch.issues 0 (some closed) i = none
      simpa [put, same] using absent

private theorem cleanedAttempt (merge : OpaqueMerge.State) (wrong : Bool) (id : SessionId) :
    (world (cleaned merge wrong)).daemon.attempts id =
      if id = 3 then some { oldArchitect with phase := .ended } else none := by
  by_cases same : id = 3
  · subst id
    cases wrong <;> rfl
  · rw [ite_eq_right same]
    cases wrong <;>
      change put (put (put (fun _ : SessionId => none) 3 (some _)) 3 (some oldArchitect))
        3 (some { oldArchitect with phase := .ended }) id = none <;>
      simp [put, same]

private theorem noCandidateAtCloseCut (merge : OpaqueMerge.State) (wrong : Bool) (i : IssueId)
    (x : Issue) (route : Admission.Route) : ¬ (fleet (cleaned merge wrong)).admission.candidate i x route := by
  rintro ⟨⟨found, _, _⟩, launch, _⟩
  change (world (cleaned merge wrong)).dispatch.issues i = some x at found
  rw [cleanedIssue] at found
  by_cases same : i = 0
  · subst i
    have known : cleanedRow wrong = x := Option.some.inj found
    subst x
    cases route with
    | needsGrant => cases wrong <;> cases launch
    | alreadyWorking => rcases launch with h | h | h | h <;> cases wrong <;> cases h
  · rw [ite_eq_right same] at found
    cases found

private theorem cleanedGrant (merge : OpaqueMerge.State) (wrong : Bool) (id : Nat) :
    (fleet (cleaned merge wrong)).grants id = put (fun _ : Nat => none) 3 (some reservation) id ∧
    (fleet (cleaned merge wrong)).grantReplies id =
      put (fun _ : Nat => none) 3 (some (.committed ⟨0, 2⟩)) id := by
  cases wrong <;> exact ⟨rfl, rfl⟩

private theorem cleanedTerminal (merge : OpaqueMerge.State) (wrong : Bool) (id : Nat) :
    (fleet (cleaned merge wrong)).finalRequests id =
      put (put (fun _ : Nat => none) 7 (some close.payload)) 8 (some stop) id ∧
    (fleet (cleaned merge wrong)).finalReplies id =
      put (put (fun _ : Nat => none) 7 (some (if wrong then .committed else .refused)))
        8 (some (if wrong then .refused else .committed)) id := by
  cases wrong <;> exact ⟨rfl, rfl⟩

private theorem closeMailIsSettled (merge : OpaqueMerge.State) (wrong : Bool) (req : RequestRef)
    (durable : DurableReply (cleaned merge wrong) req ≠ none) : (allRead wrong).reply req ≠ none := by
  cases req with
  | work id => cases wrong <;> exact (durable rfl).elim
  | parent key => cases wrong <;> exact (durable rfl).elim
  | grant id =>
    by_cases same : id = 3
    · subst id; cases wrong <;> intro missing <;> cases missing
    · change ((fleet (cleaned merge wrong)).grantReplies id).map ReplyPayload.grant ≠ none at durable
      rw [(cleanedGrant merge wrong id).2] at durable
      exact (durable (by simp [put, same])).elim
  | terminal id =>
    by_cases atClose : id = 7
    · subst id; cases wrong <;> intro missing <;> cases missing
    · by_cases atStop : id = 8
      · subst id; cases wrong <;> intro missing <;> cases missing
      · change ((fleet (cleaned merge wrong)).finalReplies id).map ReplyPayload.terminal ≠ none at durable
        rw [(cleanedTerminal merge wrong id).2] at durable
        exact (durable (by simp [put, atClose, atStop])).elim

private theorem cleanCutHasNoOutstandingHandlers (merge : OpaqueMerge.State) (wrong : Bool) :
    SettledTail.Settled (cleaned merge wrong) (allRead wrong) := by
  refine {
    unattached := ?_, ungapped := ?_, untracked := ?_, unbuffered := ?_, unqueued := ?_
    noReleaseActor := ?_, ready := ?_, attemptsEnded := ?_
    noCandidates := noCandidateAtCloseCut merge wrong
    noSlots := ?_, noEligibleAge := ?_, noRetry := (by intro; cases wrong <;> exact .inl rfl), noPersonWait := ?_
    noAskIntent := ?_, noReport := ?_, noWorkChoice := ?_, noWorkRequests := ?_
    noParentPending := ?_, noParentOwed := ?_, noParentChoice := ?_, noParentDecision := ?_
    noWorkerFailure := ?_, noWorkerDue := ?_, finalizationRecorded := ?_, finalizationPublished := ?_
    noSavedReady := (by intro; cases wrong <;> rfl)
    drainControlEmpty := (by intro; cases wrong <;> rfl)
    noWorkerCancellation := (by intro; cases wrong <;> rfl)
    grantAnswered := ?_, terminalAnswered := ?_
    mailReceived := closeMailIsSettled merge wrong, mailNotOffered := ?_, mailNotExpired := ?_ }
  · cases wrong <;> rfl
  · cases wrong <;> rfl
  · cases wrong <;> rfl
  · cases wrong <;> rfl
  · cases wrong <;> rfl
  · cases wrong <;> rfl
  · exact ⟨0, by cases wrong <;> rfl⟩
  · intro id a found
    rw [cleanedAttempt] at found
    by_cases same : id = 3
    · subst id
      have fixed := Option.some.inj found
      subst a
      rfl
    · rw [ite_eq_right same] at found
      cases found
  · cases wrong <;> rfl
  · intro _; cases wrong <;> rfl
  · intro _; cases wrong <;> rfl
  · intro _; cases wrong <;> rfl
  · intro _; cases wrong <;> rfl
  · intro _; cases wrong <;> rfl
  · intro _; cases wrong <;> rfl
  · intro _; cases wrong <;> rfl
  · intro _; cases wrong <;> rfl
  · intro _; cases wrong <;> rfl
  · intro _; cases wrong <;> rfl
  · intro _; cases wrong <;> rfl
  · intro _ _; cases wrong <;> rfl
  · intro key result found; cases wrong <;> cases found
  · intro key result found; cases wrong <;> cases found
  · intro id res recorded _ none
    obtain ⟨requests, replies⟩ := cleanedGrant merge wrong id
    rw [requests] at recorded
    rw [replies] at none
    by_cases same : id = 3
    · subst id; cases none
    · simp [put, same] at recorded
  · intro id req recorded none
    obtain ⟨requests, replies⟩ := cleanedTerminal merge wrong id
    rw [requests] at recorded
    rw [replies] at none
    by_cases atClose : id = 7
    · subst id; cases wrong <;> cases none
    · by_cases atStop : id = 8
      · subst id; cases wrong <;> cases none
      · simp [put, atClose, atStop] at recorded
  · exact CloseMail.receivedClearsOffers
      (CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl)))
  · exact CloseMail.receivedClearsExpirations
      (CloseMail.receivedClearsExpirations (CloseMail.receivedClearsExpirations (fun _ => rfl)))

#print axioms cleanCutHasNoOutstandingHandlers

private def olderCheckTail (merge : OpaqueMerge.State) (wrong : Bool) : Runner (closePolicy wrong) := by
  cases wrong
  · exact SettledTail.quietRun (cleanCutHasNoOutstandingHandlers merge false) .original
  · exact SettledTail.quietRun (cleanCutHasNoOutstandingHandlers merge true) .olderCheck

private theorem olderCheckCarry (merge : OpaqueMerge.State) (wrong : Bool) :
    (olderCheckPrefix merge wrong).ReleaseCarry := by
  intro n before episode active _
  have ready : (fleet (prefixState merge wrong n)).release = .ready 0 := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
    all_goals cases wrong <;> rfl
  change (fleet (prefixState merge wrong n)).release = .active episode at active
  rw [ready] at active
  cases active

private theorem oldestTailInitial (merge : OpaqueMerge.State) (wrong : Bool) :
    (olderCheckTail merge wrong).originalUntil = 0 ∧
    (olderCheckTail merge wrong).state 0 = (olderCheckPrefix merge wrong).state 25 ∧
    (olderCheckTail merge wrong).sender 0 = (olderCheckPrefix merge wrong).sender 25 := by
  cases wrong <;> exact ⟨rfl, rfl, rfl⟩

private def olderCheckRun (merge : OpaqueMerge.State) (wrong : Bool) : Runner (closePolicy wrong) :=
  let initial := oldestTailInitial merge wrong
  (olderCheckPrefix merge wrong).join (olderCheckTail merge wrong) initial.1 initial.2.1 initial.2.2

private theorem olderCheckFair (merge : OpaqueMerge.State) (wrong : Bool) :
    Temporal (olderCheckRun merge wrong) := by
  let initial := oldestTailInitial merge wrong
  have fair : Temporal (olderCheckTail merge wrong) := by
    cases wrong
    · exact SettledTail.quietRunTemporal (cleanCutHasNoOutstandingHandlers merge false) .original
    · exact SettledTail.quietRunTemporal (cleanCutHasNoOutstandingHandlers merge true) .olderCheck
  exact (olderCheckPrefix merge wrong).temporalJoin (olderCheckTail merge wrong) initial.1 initial.2.1 initial.2.2
    (olderCheckCarry merge wrong) fair

private theorem olderCheckBefore (merge : OpaqueMerge.State) (wrong : Bool) :
    (∀ n ≤ 25, (olderCheckRun merge wrong).state n = prefixState merge wrong n ∧
      (olderCheckRun merge wrong).sender n = prefixSender wrong n) ∧
    (∀ n < 25, (olderCheckRun merge wrong).owner n = prefixOwner n ∧
      (olderCheckRun merge wrong).event n = prefixEvent n ∧
      (olderCheckRun merge wrong).senderEvent n = prefixSenderEvent n) := by
  let initial := oldestTailInitial merge wrong
  exact (olderCheckPrefix merge wrong).joinBefore (olderCheckTail merge wrong)
    initial.1 initial.2.1 initial.2.2

private theorem olderCheckMetadata (merge : OpaqueMerge.State) (wrong : Bool) (n : Nat) :
    (olderCheckRun merge wrong).owner n = (if n < 25 then prefixOwner n else .daemon) ∧
    (olderCheckRun merge wrong).event n = (if n < 25 then prefixEvent n else .fleet .tick) ∧
    (olderCheckRun merge wrong).senderEvent n = prefixSenderEvent n := by
  by_cases before : n < 25
  · simpa only [before, ite_true] using (olderCheckBefore merge wrong).2 n before
  · let k := n - 25
    have shift : n = 25 + k := by dsimp [k]; omega
    have noTag : prefixSenderEvent n = none := by
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
        _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega
    have defEq (owner : Part) (event : RuleRunner.Event) (tag : Option SenderAction)
        (joined : (olderCheckRun merge wrong).owner (25 + k) = owner ∧
          (olderCheckRun merge wrong).event (25 + k) = event ∧
          (olderCheckRun merge wrong).senderEvent (25 + k) = tag) :
        (olderCheckRun merge wrong).owner n = owner ∧ (olderCheckRun merge wrong).event n = event ∧
          (olderCheckRun merge wrong).senderEvent n = tag := by rw [shift]; exact joined
    rw [ite_eq_right before, ite_eq_right before, noTag]
    apply defEq
    let initial := oldestTailInitial merge wrong
    refine ⟨?_, ?_, ?_⟩
    · exact (olderCheckPrefix merge wrong).joinOwnerAtTail (olderCheckTail merge wrong)
        initial.1 initial.2.1 initial.2.2 k |>.trans (by cases wrong <;> rfl)
    · exact (olderCheckPrefix merge wrong).joinEventAtTail (olderCheckTail merge wrong)
        initial.1 initial.2.1 initial.2.2 k |>.trans (by cases wrong <;> rfl)
    · exact (olderCheckPrefix merge wrong).joinSenderEventAtTail (olderCheckTail merge wrong)
        initial.1 initial.2.1 initial.2.2 k |>.trans (by cases wrong <;> rfl)

private theorem olderCheckBoot (merge : OpaqueMerge.State) (wrong : Bool) : Boots (olderCheckRun merge wrong) := by
  have ⟨state, sender⟩ := (olderCheckBefore merge wrong).1 0 (Nat.zero_le _)
  unfold Boots
  dsimp only
  rw [state, sender]
  exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ impossible; cases impossible),
    (by intro _ impossible; cases impossible), rfl, rfl⟩

private def closeCommands : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 10 => some (.agent submit)
  | 11 => some (.agent stopSubmission)
  | 17 => some (.senderAccepted (.grant 3))
  | 20 => some (.senderAccepted (.terminal 7))
  | 23 => some (.senderAccepted (.terminal 8))
  | _ => none

private def closeInputs : InputTrace := FairContinuation.sampleScript closeCommands (fun _ => true) {}

@[local simp] private theorem closeInputAt (n : Nat) : closeInputs.at n = closeCommands n := by
  simp [closeInputs]

@[local simp] private theorem oldOwner (merge : OpaqueMerge.State) (wrong : Bool) (n : Nat) :
    (olderCheckRun merge wrong).owner n = (if n < 25 then prefixOwner n else .daemon) :=
  (olderCheckMetadata merge wrong n).1

@[local simp] private theorem oldEvent (merge : OpaqueMerge.State) (wrong : Bool) (n : Nat) :
    (olderCheckRun merge wrong).event n = (if n < 25 then prefixEvent n else .fleet .tick) :=
  (olderCheckMetadata merge wrong n).2.1

@[local simp] private theorem oldSenderEvent (merge : OpaqueMerge.State) (wrong : Bool) (n : Nat) :
    (olderCheckRun merge wrong).senderEvent n = prefixSenderEvent n :=
  (olderCheckMetadata merge wrong n).2.2

local macro "older_index " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | tail)

@[local simp] private theorem oldCreate :
    grantLaunchEvent 0 = .fleet (.base (.engine (.engine (.create 0)))) := rfl
@[local simp] private theorem oldEligibility :
    grantLaunchEvent 1 = .eligibility grantLaunchVerdict := rfl
@[local simp] private theorem oldReserve :
    grantLaunchEvent 2 = .fleet (.base (.admission (.reserve 3))) := rfl
@[local simp] private theorem oldGrant :
    grantLaunchEvent 3 = .fleet (.base (.admission (.reply 3))) := rfl
@[local simp] private theorem oldIntent :
    grantLaunchEvent 4 = .fleet (.start close.key 3) := rfl
@[local simp] private theorem oldSend : grantLaunchEvent 5 = .fleet (.send 3) := rfl

attribute [local simp] prefixOwner prefixEvent prefixSenderEvent grantLaunchOwner
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent
attribute [local simp] nativeInputAt Input.isNativeIntake DispatchCommand closeCommands
attribute [local simp] submit stopSubmission answer stopAnswer slotRelease recordBasis


@[local simp] private theorem olderTailNotTape (n : Nat) :
    ¬ (n + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 +
      1 + 1 + 1 + 1 + 1) < 25 := by omega

attribute [local simp] RuleRunner.EligibilityVerdict.event

set_option maxHeartbeats 600000 in
private theorem olderCheckScriptFits (merge : OpaqueMerge.State) (wrong : Bool) :
    FitsInputs (olderCheckRun merge wrong) closeInputs := by
  unfold FitsInputs NativeInputsFit
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_,
    ?_, ?_, ?_, ?_,
    ?_, ?_, ?_, ?_, ?_, ?_,
    ?_, ?_, ?_, ?_⟩
  · intro n entry
    older_index n <;> simp (disch := omega)
  · intro n entry
    older_index n <;> simp (disch := omega) <;> (intro _ same; cases same <;> simp_all)
  · intro n id
    older_index n <;> simp (disch := omega)
  · intro n stop
    older_index n <;> simp (disch := omega)
  · intro n id
    older_index n <;> simp (disch := omega) [Seen]
    intro same
    subst id
    exact ⟨6, by decide, rfl⟩
  · intro n ask
    older_index n <;> simp (disch := omega) [Seen]
  · intro n episode
    older_index n <;> simp (disch := omega) [Seen]
  · intro n episode
    older_index n <;> simp (disch := omega)
  · intro n id
    older_index n <;> simp (disch := omega)
  · intro n
    older_index n <;> simp (disch := omega)
  · intro n e
    older_index n <;> simp (disch := omega)
  · intro n req
    older_index n <;> simp_all
  · intro n req
    older_index n <;> simp_all
  · intro n req
    older_index n <;> simp_all
  · intro n e
    older_index n <;> simp (disch := omega)
  · intro n e
    older_index n <;> simp (disch := omega) [Seen] <;> (intro same; cases same; trivial)
  · exact FairContinuation.sampleScriptDelivers (fun _ _ _ _ => rfl)
  · exact FairContinuation.sampleScriptListed
  · exact FairContinuation.sampleScriptOrdered
  · cases wrong <;> rfl

private theorem olderCheckScriptCausal (merge : OpaqueMerge.State) (wrong : Bool) :
    CausalInputs (olderCheckRun merge wrong) closeInputs := by
  refine ⟨olderCheckScriptFits merge wrong, ?_, ?_, ?_⟩
  · intro n id
    older_index n <;> simp (disch := omega)
    intro same
    subst id
    refine ⟨5, by decide, close.key, ?_⟩
    cases wrong <;> exact ⟨rfl, rfl, rfl⟩
  · intro n stop
    older_index n <;> simp (disch := omega)
  · intro n req
    older_index n <;> simp_all
    · intro same
      subst req
      exact ⟨17, Nat.le_refl _, by cases wrong <;> intro impossible <;> cases impossible⟩
    · intro same
      subst req
      exact ⟨20, Nat.le_refl _, by cases wrong <;> intro impossible <;> cases impossible⟩
    · intro same
      subst req
      exact ⟨23, Nat.le_refl _, by cases wrong <;> intro impossible <;> cases impossible⟩

private theorem olderCheckSingleFault : SingleFault mutant := by
  unfold SingleFault
  left
  refine ⟨by decide, ?_⟩
  intro property member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with h | h | h | h | h | h | h | h | h | h | h | h | h | h | h <;>
    subst property <;> exact fun mismatch => mismatch rfl

private def mergeBoot : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩

private def olderProbe := (close, currentCheck, oldCheck)
private def olderGood : Runner Original := olderCheckRun mergeBoot false
private def olderBad : Runner mutant := olderCheckRun mergeBoot true

private theorem olderSameStates :
    ∀ m ≤ 12, olderGood.state m = olderBad.state m ∧ olderGood.sender m = olderBad.sender m := by
  intro m before
  have mc : m ≤ 25 := by omega
  have left := (olderCheckBefore mergeBoot false).1 m mc
  have right := (olderCheckBefore mergeBoot true).1 m mc
  change (olderCheckRun mergeBoot false).state m = (olderCheckRun mergeBoot true).state m ∧
    (olderCheckRun mergeBoot false).sender m = (olderCheckRun mergeBoot true).sender m
  rw [left.1, left.2, right.1, right.2]
  have earlyMail : m ≤ 16 := by omega
  simp only [prefixState, before, prefixSender, earlyMail, ite_true, and_self]

private theorem olderSameEvents :
    ∀ m < 12, olderGood.owner m = olderBad.owner m ∧ olderGood.event m = olderBad.event m ∧
      olderGood.senderEvent m = olderBad.senderEvent m := by
  intro m before
  have mc : m < 25 := by omega
  have left := (olderCheckBefore mergeBoot false).2 m mc
  have right := (olderCheckBefore mergeBoot true).2 m mc
  exact ⟨left.1.trans right.1.symm, left.2.1.trans right.2.1.symm, left.2.2.trans right.2.2.symm⟩

private theorem olderSameInput : CausalArrivals olderGood olderBad closeInputs closeInputs :=
  ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
    fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩

private theorem olderAtCut (wrong : Bool) :
    (olderCheckRun mergeBoot wrong).state 12 = submittedBoth mergeBoot :=
  ((olderCheckBefore mergeBoot wrong).1 12 (by decide)).1

private theorem olderAfterCut (wrong : Bool) :
    (olderCheckRun mergeBoot wrong).state 13 = closeResult mergeBoot wrong :=
  ((olderCheckBefore mergeBoot wrong).1 13 (by decide)).1

private theorem olderSubmitted (wrong : Bool) :
    (fleet ((olderCheckRun mergeBoot wrong).state 12)).finalRequests close.request = some close.payload := by
  rw [olderAtCut]
  rfl

private theorem olderUnanswered (wrong : Bool) :
    (fleet ((olderCheckRun mergeBoot wrong).state 12)).finalReplies close.request = none := by
  rw [olderAtCut]
  rfl

private theorem olderFound (wrong : Bool) :
    (world ((olderCheckRun mergeBoot wrong).state 12)).dispatch.issues close.key.issue = some checked := by
  rw [olderAtCut]
  rfl

private theorem olderLaunched (wrong : Bool) :
    Seen (olderCheckRun mergeBoot wrong) 12 (.base (.terminal (.answer close.request))) := by
  change timedEvent ((olderCheckRun mergeBoot wrong).event 12) = _
  rw [((olderCheckBefore mergeBoot wrong).2 12 (by decide)).2.1]
  rfl

private theorem olderOutcome (wrong : Bool) :
    (fleet ((olderCheckRun mergeBoot wrong).state 13)).finalReplies close.request =
      some (if wrong then .committed else .refused) := by
  rw [olderAfterCut]
  cases wrong <;> rfl

private theorem olderEffect : TerminalEffect close.payload (world (olderBad.state 13)) := by
  change TerminalEffect close.payload (world ((olderCheckRun mergeBoot true).state 13))
  rw [olderAfterCut]
  exact ⟨closed, rfl, rfl, rfl⟩

private theorem olderMissesCurrent : checked.closeBasis.results currentCheck ≠ some .holds := by
  intro impossible
  cases impossible

private theorem olderTrigger (wrong : Bool) :
    (fleet ((olderCheckRun mergeBoot wrong).state 12)).finalRequests olderProbe.1.request = some olderProbe.1.payload ∧
    (fleet ((olderCheckRun mergeBoot wrong).state 12)).finalReplies olderProbe.1.request = none ∧
    ∃ x v, (world ((olderCheckRun mergeBoot wrong).state 12)).dispatch.issues olderProbe.1.key.issue = some x ∧
      x.closeBasis.verification = some v ∧ olderProbe.2.1 ∈ v.agreed ∧
      olderProbe.2.1.check = olderProbe.2.2.check ∧ olderProbe.2.1.subject ≠ olderProbe.2.2.subject ∧
      x.closeBasis.results olderProbe.2.2 = some .holds ∧ x.closeBasis.results olderProbe.2.1 ≠ some .holds :=
  ⟨olderSubmitted wrong, olderUnanswered wrong, checked, verification, olderFound wrong, rfl,
    List.mem_cons_self .., rfl, by decide, rfl, olderMissesCurrent⟩

private theorem olderRefutes : ¬ r9C olderBad :=
  oldCheckBreaksR9C (n := 12) (w := close) (r := olderBad) (olderSubmitted true)
    (olderUnanswered true) (olderOutcome true) (olderFound true) rfl (List.mem_cons_self ..) olderMissesCurrent

/-- Exact row 12: older evidence does not authorize a close of the current
check subject, even when both composed runs continue fairly. -/
theorem olderCheckExactControl : r12_12_olderSubject := by
  have bootG : Boots olderGood := olderCheckBoot mergeBoot false
  have bootB : Boots olderBad := olderCheckBoot mergeBoot true
  have causalG : CausalInputs olderGood closeInputs := olderCheckScriptCausal mergeBoot false
  have causalB : CausalInputs olderBad closeInputs := olderCheckScriptCausal mergeBoot true
  have fairG : Temporal olderGood := olderCheckFair mergeBoot false
  have fairB : Temporal olderBad := olderCheckFair mergeBoot true
  exact ⟨olderCheckSingleFault, originalClose, olderGood, olderBad, closeInputs, closeInputs, 12, olderProbe,
    bootG, bootB, causalG, causalB, rfl,
    ⟨rfl, rfl, fun _ _ => rfl, fun _ _ _ _ _ _ => Iff.rfl⟩, olderSameInput, olderSameStates, olderSameEvents,
    fairG, fairB, olderTrigger false, olderTrigger true, ⟨olderLaunched false, olderOutcome false⟩,
    ⟨olderLaunched true, olderOutcome true, olderEffect⟩,
    originalClose olderGood closeInputs bootG causalG fairG, olderRefutes⟩

#print axioms olderCheckExactControl

#print axioms olderCheckFair
#print axioms olderCheckBoot

#print axioms olderCheckPrefix

#print axioms configuredOlderCheckClearsBothSlots

#print axioms configuredOlderCheckFork

end Engine.V7.Contracts.Proofs.R12a2
