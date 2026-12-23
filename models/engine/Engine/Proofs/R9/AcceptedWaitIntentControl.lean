import Engine.DeparturePrefix

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def oldAsk : PersonAsk := ⟨key, 4, .workDecision 4⟩
private def newAsk : PersonAsk := ⟨key, 4, .issueProgress⟩
private abbrev label (e : V6.Event) : TimedFleet.Event := .base (.engine (.engine e))
private abbrev stamp (id : Nat) : OpaqueModeDrain.Effect := ⟨id, .personAsk, .a2, 0⟩

private def update (s : RuleRunner.State) (event : TimedFleet.Event) (w : World) : RuleRunner.State :=
  let f := { s.fleet with fleet := { fleet s with engine := { (fleet s).engine with world := w } } }
  { s with fleet := f, native := s.native.captureFleet s.fleet event f }

private theorem nativeCore {s : RuleRunner.State} {w : World} {p e}
    (move : Move (world s) p e w) (current : V7.Event.currentV7 e = true)
    (regular : TimedFleet.regular (.engine (.engine e))) (sample : s.fleet.baseGuard (.engine (.engine e)))
    (allowed : Fleet.allowCore (.engine e)) (gate : (fleet s).engineGate (.engine e))
    (untracked : s.gap = none) (free : s.modeIssue = none)
    (native : Original.permitsNativeFleet s (label e) (update s (label e) w).fleet)
    (drain : Original.permitsDrainFleet s (label e) (update s (label e) w).fleet) :
    RuleRunner.Step Original s p (.fleet (label e)) (update s (label e) w) :=
  .fleet s (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ move current) allowed gate) regular sample))
    (by intro i h; rw [free] at h; cases h) untracked trivial (Or.inl rfl) native drain

private theorem blankCapture {s t : RuleRunner.State} {event : TimedFleet.Event}
    (rows : (world t).dispatch.issues = (world s).dispatch.issues)
    (queued : ∀ i a, NativeDrain.captureQueue s.native.drain s.fleet t.fleet event i a = none)
    (consumed : ∀ i a, NativeDrain.captureCommit s.fleet t.fleet event i a = false) :
    Original.permitsDrainFleet s event t.fleet := by
  unfold RuleRunner.Rules.permitsDrainFleet
  split
  · trivial
  · refine ⟨fun i row known => ⟨row, (congrFun rows i).trans known, rfl, rfl⟩, ?_, ?_⟩
    · intro i a effect wrote
      rw [queued i a] at wrote
      cases wrote
    · intro i a wrote
      rw [consumed i a] at wrote
      cases wrote

private structure WriterAt (s : RuleRunner.State) (row : Issue) : Prop where
  rowAt : (world s).dispatch.issues 0 = some row
  keyAt : key = row.key 0
  active : row.active
  owned : RuleRunner.nativeDeciderOwns s.native.drain s.fleet key
  author : (world s).currentArchitect key 3
  actor : row.custody.architect = 0
  slot : (fleet s).hasAdmittedSlot key
  within : 0 ∈ (world s).daemon.slots
  free : s.modeIssue = none
  untracked : s.gap = none
  quiet : s.native.pendingInput = none
  config : s.native.limits = some {}
  start : (s.native.drain.rows 0).effects (.start, 3) = some ⟨3, .start, .a2, 0⟩
  phase : (s.native.drain.ledger s.fleet 0).phase = .active .a2
  epoch : (s.native.drain.ledger s.fleet 0).epoch = 0
  rowEpoch : row.modeEpoch = 0
  stepless : row.stepless = true
  process : (s.native.drain.ledger s.fleet 0).process ≠ .crashed

private theorem writerPreserved (s : RuleRunner.State) (row : Issue) (e : TimedFleet.Event) (w : World)
    (writer : WriterAt s row)
    (issues : w.dispatch.issues = (world s).dispatch.issues)
    (attempts : w.daemon.attempts = (world s).daemon.attempts)
    (authority : w.daemon.architectAuthority = (world s).daemon.architectAuthority)
    (slots : w.daemon.slots = (world s).daemon.slots)
    (noNewStart : NativeDrain.captureQueue s.native.drain s.fleet (update s e w).fleet e 0 (.start, 3) = none) :
    WriterAt (update s e w) row := by
  let t := update s e w
  have control : t.native.drain.control = s.native.drain.control := by
    simp [t, update, RuleRunner.NativeState.captureFleet, NativeDrain.State.afterFleet, writer.config]
  have rows : (NativeDrain.world t.fleet).dispatch.issues = (NativeDrain.world s.fleet).dispatch.issues := issues
  have ledger : (t.native.drain.ledger t.fleet 0).toControl = (s.native.drain.ledger s.fleet 0).toControl := by
    simp only [NativeDrain.State.ledger, control, rows]
  have rowAt : (world t).dispatch.issues 0 = some row := (congrFun issues 0).trans writer.rowAt
  have phase := (congrArg NativeDrain.Control.phase ledger).trans writer.phase
  have epoch := (congrArg NativeDrain.Control.epoch ledger).trans writer.epoch
  have reader : (world t).currentArchitect key 3 := by
    change w.currentArchitect key 3
    simpa only [World.currentArchitect, authority, attempts] using writer.author
  have within : 0 ∈ (world t).daemon.slots := by
    change 0 ∈ w.daemon.slots
    rw [slots]
    exact writer.within
  have unchanged : (t.native.drain.rows 0).effects (.start, 3) = (s.native.drain.rows 0).effects (.start, 3) := by
    change ((if s.native.limits.isSome then s.native.drain.afterFleet s.fleet e t.fleet
      else s.native.drain).rows 0).effects (.start, 3) = _
    simp only [writer.config, Option.isSome_some, ite_true]
    change (NativeDrain.captureQueue s.native.drain s.fleet t.fleet e 0 (.start, 3)).orElse
      (fun _ => (s.native.drain.rows 0).effects (.start, 3)) = _
    rw [noNewStart]
    rfl
  exact ⟨rowAt, writer.keyAt, writer.active, ⟨row, rowAt, writer.keyAt, writer.stepless, phase,
      epoch.trans writer.rowEpoch.symm⟩, reader, writer.actor, writer.slot, within, writer.free, writer.untracked,
    writer.quiet, writer.config, unchanged.trans writer.start, phase, epoch, writer.rowEpoch, writer.stepless,
    fun impossible => writer.process ((congrArg NativeDrain.Control.process ledger).symm.trans impossible)⟩

private def authorState (s : RuleRunner.State) (id : Nat) (ask : PersonAsk) : RuleRunner.State :=
  let w := world s
  update s (label (.authorAsk id 3)) { w with agents := { w.agents with
    personAskIntents := put w.agents.personAskIntents id (some ask) } }

private theorem authorStep (s : RuleRunner.State) (row : Issue) (writer : WriterAt s row)
    (id : Nat) (ask : PersonAsk) (same : ask.key = key)
    (fresh : (world s).agents.personAskIntents id = none)
    (freshStamp : (s.native.drain.rows 0).effects (.personAsk, id) = none) :
    RuleRunner.Step Original s .agent (.fleet (label (.authorAsk id 3))) (authorState s id ask) := by
  let t := authorState s id ask
  have issueKey : ask.key.issue = 0 := congrArg EscalationKey.issue same
  have authored : (world t).agents.personAskIntents id = some ask := by
    change put (world s).agents.personAskIntents id (some ask) id = _
    simp [put]
  have known : (world s).dispatch.issues ask.key.issue = some row := issueKey.symm ▸ writer.rowAt
  have askCurrent : s.fleet.current ask.key := by rw [same]; exact ⟨row, writer.rowAt, writer.keyAt, writer.active⟩
  have ownerGuard : Original.permitsWaitWriter s ask.key 3 := by
    rw [same]
    exact Or.inl ⟨writer.owned, by rw [show key.issue = 0 from rfl, writer.epoch]; exact writer.start⟩
  have trackedNative : Original.permitsNativeFleet s (label (.authorAsk id 3)) t.fleet := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [writer.config]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, writer.quiet], ask, authored, askCurrent,
      same.symm ▸ writer.slot, same.symm ▸ writer.author, ownerGuard⟩
  have trackedDrain : Original.permitsDrainFleet s (label (.authorAsk id 3)) t.fleet := by
    rw [RuleRunner.Rules.permitsDrainFleet, writer.config]
    refine ⟨fun _ current found => ⟨current, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, number⟩ effect captured
      cases kind <;> try cases captured
      change (if decide (id = number ∧ (world s).agents.personAskIntents number = none) &&
        ((world t).agents.personAskIntents number).any (fun a => decide (a.key.issue = i)) then _ else none) = some effect at captured
      by_cases exactId : number = id
      · subst number
        simp only [authored, Option.any, issueKey] at captured
        by_cases exactIssue : i = 0
        · subst i
          have actual : stamp id = effect := by
            have read : (NativeDrain.world s.fleet).dispatch.issues 0 = some row := writer.rowAt
            rw [read] at captured
            simp [fresh, NativeDrain.issueMode, writer.stepless] at captured
            change (⟨id, .personAsk, .a2, row.modeEpoch⟩ : OpaqueModeDrain.Effect) = effect at captured
            rwa [writer.rowEpoch] at captured
          subst effect
          exact ⟨rfl, freshStamp, row, writer.rowAt,
            writer.process, writer.phase, writer.epoch, writer.rowEpoch, by simp [NativeDrain.issueMode, writer.stepless]⟩
        · simp [fresh, Ne.symm exactIssue] at captured
      · simp [Ne.symm exactId] at captured
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote
  have epoch : ask.key = row.key ask.key.issue := by rw [issueKey]; exact same.trans writer.keyAt
  exact nativeCore (.authorAsk _ id 0 3 ask row known writer.actor.symm epoch fresh (same.symm ▸ writer.author)
    (by rw [issueKey]; exact writer.within)) rfl trivial trivial trivial trivial writer.untracked writer.free trackedNative trackedDrain

private def commitState (s : RuleRunner.State) (id : Nat) (ask : PersonAsk) : RuleRunner.State :=
  let w := world s
  update s (label (.commitAsk id)) { w with dispatch := { w.dispatch with
    personAsks := put w.dispatch.personAsks id (some ask) } }

private theorem commitStep (s : RuleRunner.State) (row : Issue) (writer : WriterAt s row)
    (id : Nat) (ask : PersonAsk) (same : ask.key = key)
    (intent : (world s).agents.personAskIntents id = some ask) (fresh : (world s).dispatch.personAsks id = none)
    (cached : (s.native.drain.rows 0).effects (.personAsk, id) = some (stamp id))
    (uncommitted : (s.native.drain.rows 0).receipts (.personAsk, id) = none)
    (undisposed : (s.native.drain.rows 0).dispositions (.personAsk, id) = none) :
    RuleRunner.Step Original s .dispatch (.fleet (label (.commitAsk id))) (commitState s id ask) := by
  let t := commitState s id ask
  have issueKey : ask.key.issue = 0 := congrArg EscalationKey.issue same
  have committed : (world t).dispatch.personAsks id = some ask := by
    change put (world s).dispatch.personAsks id (some ask) id = _
    simp [put]
  have native : Original.permitsNativeFleet s (label (.commitAsk id)) t.fleet := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [writer.config]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, writer.quiet], trivial⟩
  have drain : Original.permitsDrainFleet s (label (.commitAsk id)) t.fleet := by
    rw [RuleRunner.Rules.permitsDrainFleet, writer.config]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro i ⟨kind, number⟩ wrote
      cases kind <;> try cases wrote
      change (decide (id = number ∧ (world s).dispatch.personAsks number = none) &&
        ((world t).dispatch.personAsks number).any (fun payload => decide (payload.key.issue = i))) = true at wrote
      obtain rfl := (of_decide_eq_true (Bool.and_eq_true_iff.mp wrote).1).1
      have consumed := (Bool.and_eq_true_iff.mp wrote).2
      rw [committed] at consumed
      have exactIssue : i = 0 := (of_decide_eq_true consumed).symm.trans issueKey
      subst i
      refine ⟨?_, fun empty => by rw [cached] at empty; cases empty⟩
      intro effect found
      have actual := Option.some.inj (cached.symm.trans found)
      subst effect
      exact ⟨row, writer.rowAt, Or.inl ⟨writer.process, writer.phase, writer.epoch,
        writer.rowEpoch, by simp [NativeDrain.issueMode, writer.stepless]⟩, uncommitted, undisposed, trivial⟩
  have found : (world s).dispatch.issues ask.key.issue = some row := issueKey.symm ▸ writer.rowAt
  have epoch : ask.key = row.key ask.key.issue := by rw [issueKey]; exact same.trans writer.keyAt
  exact nativeCore (.commitAsk _ id ask row intent found epoch fresh) rfl trivial trivial trivial trivial
    writer.untracked writer.free native drain

private def declareState (s : RuleRunner.State) (id : Nat) : RuleRunner.State :=
  let w := world s
  update s (label (.declarePersonWait 0 id 3)) { w with agents := { w.agents with
    personWaitIntents := put w.agents.personWaitIntents 0 (some id) } }

private theorem declareStep (s : RuleRunner.State) (row : Issue) (writer : WriterAt s row)
    (id : Nat) (ask : PersonAsk) (same : ask.key = key) (committed : (world s).dispatch.personAsks id = some ask) :
    RuleRunner.Step Original s .agent (.fleet (label (.declarePersonWait 0 id 3))) (declareState s id) := by
  have issueKey : ask.key.issue = 0 := congrArg EscalationKey.issue same
  have found : (world s).dispatch.issues ask.key.issue = some row := issueKey.symm ▸ writer.rowAt
  have epoch : ask.key = row.key ask.key.issue := by rw [issueKey]; exact same.trans writer.keyAt
  have move := Move.declarePersonWait (world s) id 0 3 ask row committed found writer.actor.symm epoch
    (same.symm ▸ writer.author) (by rw [issueKey]; exact writer.within)
  rw [show ask.key.issue = 0 from issueKey] at move
  have allowed : Original.permitsNativeFleet s (label (.declarePersonWait 0 id 3)) (declareState s id).fleet := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [writer.config]
    refine ⟨by simp [RuleRunner.Rules.allowsNormal, writer.quiet], ask, committed, issueKey, ?_,
      same.symm ▸ writer.slot, same.symm ▸ writer.author, ?_⟩
    · rw [same]; exact ⟨row, writer.rowAt, writer.keyAt, writer.active⟩
    · rw [same]
      exact Or.inl ⟨writer.owned, by rw [show key.issue = 0 from rfl, writer.epoch]; exact writer.start⟩
  exact nativeCore move rfl trivial trivial trivial trivial writer.untracked writer.free allowed
    (blankCapture rfl (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl))

private def acceptState (s : RuleRunner.State) (id : Nat) : RuleRunner.State :=
  let w := world s
  update s (label (.acceptPersonWait 0)) { w with daemon := { w.daemon with
    personWaits := put w.daemon.personWaits 0 (some id) } }

private theorem acceptStep (s : RuleRunner.State) (row : Issue) (writer : WriterAt s row)
    (id : Nat) (ask : PersonAsk) (same : ask.key = key) (committed : (world s).dispatch.personAsks id = some ask)
    (intent : (world s).agents.personWaitIntents 0 = some id) (empty : (world s).daemon.personWaits 0 = none) :
    RuleRunner.Step Original s .daemon (.fleet (label (.acceptPersonWait 0))) (acceptState s id) := by
  have accepted : (world (acceptState s id)).daemon.personWaits 0 = some id := by simp [acceptState, update, put]
  have native : Original.permitsNativeFleet s (label (.acceptPersonWait 0)) (acceptState s id).fleet := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [writer.config]
    refine ⟨by simp [RuleRunner.Rules.allowsNormal, writer.quiet], id, ask, intent, committed,
      congrArg EscalationKey.issue same, accepted, ?_, same.symm ▸ writer.slot⟩
    rw [same]; exact ⟨row, writer.rowAt, writer.keyAt, writer.active⟩
  exact nativeCore (.acceptPersonWait _ 0 id intent empty) rfl trivial trivial trivial trivial writer.untracked writer.free native
    (blankCapture rfl (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl))

private def dueRow : Issue :=
  { row := ⟨.in_progress, true, ⟨2, 0⟩⟩
    closeBasis := { issueRevision := 2, results := put (fun _ => none) ⟨0, 2⟩ (some .holds) } }

private def beforeNudge (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := dutyDepartureState merge 10
  let f := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := f, native := s.native.captureFleet s.fleet .tick f }

private theorem tickStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (dutyDepartureState merge 10) .daemon (.fleet .tick) (beforeNudge merge) :=
  .fleet _ (.native (.tick _)) (by intro _ attached; cases attached) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ (blankCapture (s := dutyDepartureState merge 10) (t := beforeNudge merge) (event := .tick)
      rfl (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl))

private def nudged (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := beforeNudge merge
  let w := world s
  update s (label (.nudgeArchitect 4)) { w with daemon := { w.daemon with
    nudged := put w.daemon.nudged 4 (some s.fleet.now) } }

private theorem nudgeStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (beforeNudge merge) .daemon (.fleet (label (.nudgeArchitect 4))) (nudged merge) :=
  nativeCore (.nudgeArchitect _ 4 1 ⟨key, 0, 1⟩ 3 rfl rfl (Nat.le_refl 1) rfl rfl)
    rfl trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩
    (blankCapture rfl (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl))

private def firstAuthor (merge : OpaqueMerge.State) := authorState (nudged merge) 5 oldAsk
private def firstCommit (merge : OpaqueMerge.State) := commitState (firstAuthor merge) 5 oldAsk
private def firstDeclare (merge : OpaqueMerge.State) := declareState (firstCommit merge) 5
private def firstAccept (merge : OpaqueMerge.State) := acceptState (firstDeclare merge) 5
private def secondAuthor (merge : OpaqueMerge.State) := authorState (firstAccept merge) 6 newAsk
private def secondCommit (merge : OpaqueMerge.State) := commitState (secondAuthor merge) 6 newAsk
private def secondDeclare (merge : OpaqueMerge.State) := declareState (secondCommit merge) 6

private theorem initialWriter (merge : OpaqueMerge.State) : WriterAt (nudged merge) dueRow := by
  exact ⟨rfl, rfl, Or.inl rfl, ⟨dueRow, rfl, rfl, rfl, rfl, rfl⟩, ⟨rfl, rfl⟩, rfl,
    ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, List.mem_cons_self .., rfl, rfl, rfl, rfl,
    rfl, rfl, rfl, rfl, rfl, by intro impossible; cases impossible⟩

private theorem writerSteps (merge : OpaqueMerge.State) :
    WriterAt (firstAuthor merge) dueRow ∧ WriterAt (firstCommit merge) dueRow ∧
    WriterAt (firstDeclare merge) dueRow ∧ WriterAt (firstAccept merge) dueRow ∧
    WriterAt (secondAuthor merge) dueRow ∧ WriterAt (secondCommit merge) dueRow := by
  have a : WriterAt (firstAuthor merge) dueRow :=
    writerPreserved (nudged merge) dueRow (label (.authorAsk 5 3)) (world (firstAuthor merge))
      (initialWriter merge) rfl rfl rfl rfl rfl
  have c : WriterAt (firstCommit merge) dueRow :=
    writerPreserved (firstAuthor merge) dueRow (label (.commitAsk 5)) (world (firstCommit merge))
      a rfl rfl rfl rfl rfl
  have d : WriterAt (firstDeclare merge) dueRow :=
    writerPreserved (firstCommit merge) dueRow (label (.declarePersonWait 0 5 3)) (world (firstDeclare merge))
      c rfl rfl rfl rfl rfl
  have accepted : WriterAt (firstAccept merge) dueRow :=
    writerPreserved (firstDeclare merge) dueRow (label (.acceptPersonWait 0)) (world (firstAccept merge))
      d rfl rfl rfl rfl rfl
  have later : WriterAt (secondAuthor merge) dueRow :=
    writerPreserved (firstAccept merge) dueRow (label (.authorAsk 6 3)) (world (secondAuthor merge))
      accepted rfl rfl rfl rfl rfl
  have committed : WriterAt (secondCommit merge) dueRow :=
    writerPreserved (secondAuthor merge) dueRow (label (.commitAsk 6)) (world (secondCommit merge))
      later rfl rfl rfl rfl rfl
  exact ⟨a, c, d, accepted, later, committed⟩

private theorem bootToReaderWithDebt (merge : OpaqueMerge.State) (n : Nat) (bound : n ≤ 10) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (dutyDepartureState merge n) := by
  induction n with
  | zero => exact .initial
  | succ n ih => exact .next (ih (by omega)) (dutyDeparturePrefixEdge merge n (by omega)).1

/-- A second authored, committed and declared intent does not un-register
an earlier unanswered ask. The same slot, obligation clock and prior nudge
remain recorded. The old pointer-based test loses the real wait. -/
theorem newerIntentKeepsAcceptedWait (merge : OpaqueMerge.State) :
    let old := firstAccept merge
    let newer := secondDeclare merge
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) old ∧
    RuleRunner.Path Original old newer ∧
    CurrentWait old key 5 ∧ RegisteredWait newer key 5 ∧ ¬ CurrentWait newer key 5 ∧
    (world newer).agents.personWaitIntents 0 = some 6 ∧
    (world newer).dispatch.personAnswers 5 = none ∧ (world newer).openPersonWait key ∧
    (fleet newer).occupied = (fleet old).occupied ∧ (fleet newer).hasAdmittedSlot key ∧
    DutyClock newer (.work 4) = DutyClock old (.work 4) ∧
    (world newer).daemon.nudged 4 = some 1 ∧ (world newer).daemon.nudged 4 = (world old).daemon.nudged 4 := by
  obtain ⟨a, c, d, accepted, a₂, c₂⟩ := writerSteps merge
  have first : RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (firstAccept merge) :=
    .next (.next (.next (.next (.next (.next (bootToReaderWithDebt merge 10 (by decide)) (tickStep merge)) (nudgeStep merge))
      (authorStep _ _ (initialWriter merge) 5 oldAsk rfl rfl rfl))
      (commitStep _ _ a 5 oldAsk rfl rfl rfl rfl rfl rfl)) (declareStep _ _ c 5 oldAsk rfl rfl))
      (acceptStep _ _ d 5 oldAsk rfl rfl rfl rfl)
  have later : RuleRunner.Path Original (firstAccept merge) (secondDeclare merge) :=
    .next (.next (.next .initial (authorStep _ _ accepted 6 newAsk rfl rfl rfl))
      (commitStep _ _ a₂ 6 newAsk rfl rfl rfl rfl rfl rfl)) (declareStep _ _ c₂ 6 newAsk rfl rfl)
  have current : (secondDeclare merge).fleet.current key := ⟨dueRow, rfl, rfl, Or.inl rfl⟩
  refine ⟨first, later, ⟨oldAsk, rfl, rfl, rfl, rfl, rfl, ⟨dueRow, rfl, rfl, Or.inl rfl⟩⟩,
    ⟨oldAsk, rfl, rfl, rfl, rfl, current⟩, ?_, rfl, rfl, ⟨5, oldAsk, rfl, rfl, rfl, rfl⟩,
    rfl, accepted.slot, rfl, rfl, rfl⟩
  rintro ⟨_, _, _, _, _, no, _⟩
  cases no

private def oldAnswered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := secondDeclare merge
  let f := NativeDuties.recordAnswer s.fleet 5 8 oldAsk
  { s with fleet := f, native := { s.native with
    duties := s.native.duties.markSource (.answer 5) key 8
    choice := s.native.captureChoice s.fleet f } }

private theorem oldAnswerStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (secondDeclare merge) .dispatch (.duties (.answer 5 8)) (oldAnswered merge) :=
  .duties _ trivial (.answer _ _ _ 5 8 oldAsk rfl rfl ⟨rfl, rfl⟩) (by intro i h; cases h)

private def oldWoken (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := oldAnswered merge
  let w := world s
  update s (label (.wakePersonWait 0)) { w with daemon := { w.daemon with
    personWaits := put w.daemon.personWaits 0 none } }

private theorem oldWakeStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (oldAnswered merge) .daemon (.fleet (label (.wakePersonWait 0))) (oldWoken merge) := by
  have held : (fleet (oldAnswered merge)).hasAdmittedSlot key :=
    ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩
  refine nativeCore (.wakePersonWait _ 0 5 rfl rfl) rfl trivial
    ⟨5, oldAsk, dueRow, rfl, rfl, rfl, rfl, rfl, Or.inl rfl⟩
    trivial trivial rfl rfl ⟨trivial, 5, oldAsk, rfl, rfl, rfl, rfl, held,
      Or.inl ⟨dueRow, rfl, rfl, rfl, rfl, rfl⟩⟩ ?_
  exact blankCapture rfl (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

/-- The old ask can first be answered after a separate new intent was
declared. Its actual wake clears only the accepted registration. -/
theorem answerAndWakeAfterNewerIntent (merge : OpaqueMerge.State) :
    let declared := secondDeclare merge
    let answered := oldAnswered merge
    let awake := oldWoken merge
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) declared ∧
    RuleRunner.Step Original declared .dispatch (.duties (.answer 5 8)) answered ∧
    RegisteredWait answered key 5 ∧ ¬ CurrentWait answered key 5 ∧
    (world answered).dispatch.personAnswers 5 = some () ∧
    RuleRunner.Step Original answered .daemon (.fleet (label (.wakePersonWait 0))) awake ∧
    (world awake).daemon.personWaits 0 = none ∧
    (world awake).agents.personWaitIntents 0 = some 6 ∧
    (world awake).dispatch.personAnswers 6 = none ∧
    (fleet awake).occupied = (fleet declared).occupied ∧
    DutyClock awake (.work 8) = DutyClock answered (.work 8) := by
  obtain ⟨first, later, _, _⟩ := newerIntentKeepsAcceptedWait merge
  have append {a b c : RuleRunner.State} (front : RuleRunner.Path Original a b)
      (back : RuleRunner.Path Original b c) : RuleRunner.Path Original a c := by
    induction back with
    | initial => exact front
    | next _ edge prior => exact .next prior edge
  have reached := append first later
  refine ⟨reached, oldAnswerStep merge, ⟨oldAsk, rfl, rfl, rfl, rfl, ⟨dueRow, rfl, rfl, Or.inl rfl⟩⟩,
    ?_, rfl, oldWakeStep merge, rfl, rfl, rfl, rfl, rfl⟩
  rintro ⟨_, _, _, _, _, incompatible, _⟩
  cases incompatible

#print axioms answerAndWakeAfterNewerIntent
#print axioms newerIntentKeepsAcceptedWait

end Engine.V7.Contracts.Proofs.R9
