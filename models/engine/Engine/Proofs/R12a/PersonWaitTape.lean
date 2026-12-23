import Engine.Proofs.R12a.GrantTape
import Engine.Proofs.R12a.StopClock
import Engine.Proofs.R12a.SenderReceipt
import Engine.Proofs.FairContinuation.All

namespace Engine.V7.Contracts.Proofs.R12a.PersonWaitTape

open Engine.V6 TimedFleet RuleRunner

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def ask : PersonAsk := ⟨key, 4, .workDecision 7⟩
private def e (label : V6.Event) : TimedFleet.Event := .base (.engine (.engine label))

private def update (s : RuleRunner.State) (label : V6.Event) (w : World) : RuleRunner.State :=
  let f := { s.fleet with fleet := { fleet s with engine := { (fleet s).engine with world := w } } }
  { s with fleet := f, native := s.native.captureFleet s.fleet (e label) f }

private def authored (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := architectRunning merge
  let w := world s
  update s (.authorAsk 3 3) { w with agents := { w.agents with personAskIntents := put w.agents.personAskIntents 3 (some ask) } }

private def committed (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := authored merge
  let w := world s
  update s (.commitAsk 3) { w with dispatch := { w.dispatch with personAsks := put w.dispatch.personAsks 3 (some ask) } }

private def declared (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := committed merge
  let w := world s
  update s (.declarePersonWait 0 3 3) { w with
    agents := { w.agents with personWaitIntents := put w.agents.personWaitIntents 0 (some 3) } }

def registered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := declared merge
  let w := world s
  update s (.acceptPersonWait 0) { w with daemon := { w.daemon with personWaits := put w.daemon.personWaits 0 (some 3) } }

def unattended (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := registered merge
  let w := world s
  update s (.attemptEnded 3) { w with
    daemon := { w.daemon with attempts := put w.daemon.attempts 3 (some ⟨key, .architect, .ended⟩) } }

private def wire (s : RuleRunner.State) (label : V6.Event) (w : World) : TimedFleet.State := (update s label w).fleet

private theorem lift {s : RuleRunner.State} {p label w}
    (move : Move (world s) p label w) (current : Engine.V7.Event.currentV7 label = true)
    (allowed : Fleet.allowCore (.engine label)) (gate : (fleet s).engineGate (.engine label))
    (ordinary : regular (.engine (.engine label))) (guard : s.fleet.baseGuard (.engine (.engine label)))
    (unattached : s.modeIssue = none) (untracked : s.gap = none)
    (permits : Original.permitsNativeFleet s (e label) (wire s label w))
    (drain : Original.permitsDrainFleet s (e label) (wire s label w)) :
    RuleRunner.Step Original s p (.fleet (e label)) (update s label w) := by
  exact .fleet s (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ move current)
    allowed gate) ordinary guard)) (by intro _ h; rw [unattached] at h; cases h) untracked trivial
    (Or.inl rfl) permits drain

private theorem openSlot (merge : OpaqueMerge.State) : (fleet (architectRunning merge)).hasAdmittedSlot key :=
  ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩

private theorem authoredEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (architectRunning merge) .agent (.fleet (e (.authorAsk 3 3))) (authored merge) := by
  let s := architectRunning merge
  let t := authored merge
  have move : Move (world s) .agent (.authorAsk 3 3) (world t) :=
    .authorAsk _ 3 0 3 ask row rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..)
  refine lift move rfl trivial trivial trivial trivial rfl rfl
    ⟨trivial, ask, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩, openSlot merge, (architectReadyFromSent merge).2.2,
      Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩ ?_
  change s.native.drain.permitsFleet s.fleet (e (.authorAsk 3 3)) t.fleet .original
  refine ⟨fun _ x stored => ⟨x, stored, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    have found : (decide (3 = id ∧ (world s).agents.personAskIntents id = none) &&
        ((world t).agents.personAskIntents id).any (fun a => decide (a.key.issue = i))) = true := by
      change (if (decide (3 = id ∧ (world s).agents.personAskIntents id = none) &&
        ((world t).agents.personAskIntents id).any (fun a => decide (a.key.issue = i))) then _ else none) = some effect at queued
      split at queued
      · assumption
      · cases queued
    have sameId : 3 = id := (of_decide_eq_true (Bool.and_eq_true_iff.mp found).1).1
    subst id
    have sameIssue : i = 0 := (of_decide_eq_true (Bool.and_eq_true_iff.mp found).2).symm
    subst i
    cases Option.some.inj queued
    exact ⟨rfl, rfl, row, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
  · rintro _ ⟨kind, _⟩ absent
    cases kind <;> cases absent

private theorem committedEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (authored merge) .dispatch (.fleet (e (.commitAsk 3))) (committed merge) := by
  let s := authored merge
  let t := committed merge
  have move : Move (world s) .dispatch (.commitAsk 3) (world t) := .commitAsk _ 3 ask row rfl rfl rfl rfl
  refine lift move rfl trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩ ?_
  change s.native.drain.permitsFleet s.fleet (e (.commitAsk 3)) t.fleet .original
  refine ⟨fun _ x stored => ⟨x, stored, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ absent
    cases kind <;> cases absent
  · rintro i ⟨kind, id⟩ taken
    cases kind <;> try cases taken
    have sameId : 3 = id := by
      by_cases same : 3 = id
      · exact same
      · simp [NativeDrain.captureCommit, e, same] at taken
    subst id
    have sameIssue : i = 0 := by
      change decide (0 = i) = true at taken
      exact (of_decide_eq_true taken).symm
    subst i
    refine ⟨?_, fun _ => rfl⟩
    intro effect stored
    cases Option.some.inj stored
    exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩

private inductive NoWaitWrites : V6.Event → Prop where
  | declare : NoWaitWrites (.declarePersonWait 0 3 3)
  | register : NoWaitWrites (.acceptPersonWait 0)
  | end : NoWaitWrites (.attemptEnded 3)
  | wake : NoWaitWrites (.wakePersonWait 0)

private theorem noCapture {s t : TimedFleet.State} {label : V6.Event} (quiet : NoWaitWrites label)
    (native : NativeDrain.State) (same : (NativeDrain.world s).dispatch.issues = (NativeDrain.world t).dispatch.issues) :
    native.permitsFleet s (e label) t .original := by
  refine ⟨fun i x found => ⟨x, (congrArg (fun rows => rows i) same.symm).trans found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ absent
    cases quiet <;> cases kind <;> cases absent
  · rintro _ ⟨kind, _⟩ absent
    cases quiet <;> cases kind <;> cases absent

private theorem declaredEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (committed merge) .agent (.fleet (e (.declarePersonWait 0 3 3))) (declared merge) := by
  have move : Move (world (committed merge)) .agent (.declarePersonWait 0 3 3) (world (declared merge)) :=
    .declarePersonWait _ 3 0 3 ask row rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..)
  exact lift move rfl trivial trivial trivial trivial rfl rfl
    ⟨trivial, ask, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩, openSlot merge, (architectReadyFromSent merge).2.2,
      Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩
    (noCapture .declare _ rfl)

private theorem registeredEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (declared merge) .daemon (.fleet (e (.acceptPersonWait 0))) (registered merge) := by
  have move : Move (world (declared merge)) .daemon (.acceptPersonWait 0) (world (registered merge)) :=
    .acceptPersonWait _ 0 3 rfl rfl
  exact lift move rfl trivial trivial trivial trivial rfl rfl
    ⟨trivial, 3, ask, rfl, rfl, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩, openSlot merge⟩
    (noCapture .register _ rfl)

private theorem unattendedEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (registered merge) .daemon (.fleet (e (.attemptEnded 3))) (unattended merge) := by
  let live : Attempt := ⟨key, .architect, .running⟩
  have move : Move (world (registered merge)) .daemon (.attemptEnded 3) (world (unattended merge)) :=
    .endAttempt _ 3 live rfl (by intro impossible; cases impossible)
  exact lift move rfl trivial trivial trivial ⟨live, rfl, rfl⟩ rfl rfl ⟨trivial, trivial⟩ (noCapture .end _ rfl)

theorem nativeRegisteredWait (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (architectRunning merge) .agent (.fleet (e (.authorAsk 3 3))) (authored merge) ∧
    RuleRunner.Step Original (authored merge) .dispatch (.fleet (e (.commitAsk 3))) (committed merge) ∧
    RuleRunner.Step Original (committed merge) .agent (.fleet (e (.declarePersonWait 0 3 3))) (declared merge) ∧
    RuleRunner.Step Original (declared merge) .daemon (.fleet (e (.acceptPersonWait 0))) (registered merge) ∧
    RuleRunner.Step Original (registered merge) .daemon (.fleet (e (.attemptEnded 3))) (unattended merge) ∧
    CurrentWait (unattended merge) key 3 ∧ (fleet (unattended merge)).hasAdmittedSlot key ∧
    (world (unattended merge)).dispatch.personAnswers 3 = none :=
  ⟨authoredEdge merge, committedEdge merge, declaredEdge merge, registeredEdge merge, unattendedEdge merge,
    ⟨ask, rfl, rfl, rfl, rfl, rfl, row, rfl, rfl, Or.inl rfl⟩, openSlot merge, rfl⟩

#print axioms nativeRegisteredWait

def answered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := unattended merge
  let f := NativeDuties.recordAnswer s.fleet 3 7 ask
  { s with fleet := f
           native := { s.native with duties := s.native.duties.markSource (.answer 3) key 7
                                     choice := s.native.captureChoice s.fleet f } }

theorem personAnswerEdge (rules : Rules) (merge : OpaqueMerge.State) :
    RuleRunner.Step rules (unattended merge) .dispatch (.duties (.answer 3 7)) (answered merge) :=
  .duties _ trivial (.answer _ _ _ 3 7 ask rfl rfl ⟨rfl, rfl⟩) (by intro _ missing; cases missing)

private def woke (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := answered merge
  let w := world s
  update s (.wakePersonWait 0) { w with daemon := { w.daemon with personWaits := put w.daemon.personWaits 0 none } }

private def wakeStutter (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := answered merge
  { s with native := s.native.captureFleet s.fleet (e (.wakePersonWait 0)) s.fleet }

private theorem actualWake (merge : OpaqueMerge.State) :
    TimedFleet.Step (answered merge).fleet .daemon (e (.wakePersonWait 0)) (woke merge).fleet :=
  .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.wakePersonWait _ 0 3 rfl rfl) rfl) trivial trivial)
    trivial ⟨3, ask, row, rfl, rfl, rfl, rfl, rfl, Or.inl rfl⟩

private theorem permitsAnsweredWake (rules : Rules) (merge : OpaqueMerge.State) :
    rules.permitsWake (answered merge) 0 :=
  ⟨3, ask, rfl, rfl, rfl, rfl, openSlot merge, Or.inl ⟨row, rfl, rfl, rfl, rfl, rfl⟩⟩

theorem nativeWakeFork (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (answered merge) .daemon (.fleet (e (.wakePersonWait 0))) (woke merge) ∧
    RuleRunner.Step { fleet := .dropsWake } (answered merge) .daemon (.fleet (e (.wakePersonWait 0))) (wakeStutter merge) ∧
    (world (woke merge)).daemon.personWaits 0 = none ∧
    (fleet (woke merge)).hasAdmittedSlot key ∧
    (world (wakeStutter merge)).daemon.personWaits 0 = some 3 := by
  let s := answered merge
  refine ⟨?_, ?_, rfl, openSlot merge, rfl⟩
  · exact .fleet s (.native (actualWake merge)) (by intro _ missing; cases missing)
      rfl trivial (Or.inl rfl) ⟨trivial, permitsAnsweredWake _ merge⟩ (noCapture .wake _ rfl)
  · exact .fleet s (.dropsWake _ _ 0 rfl (actualWake merge)) (by intro _ missing; cases missing)
      rfl trivial (Or.inl rfl) ⟨trivial, permitsAnsweredWake _ merge⟩ (noCapture .wake _ rfl)

private def reservation : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩

private def releasedWaitSlot (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := unattended merge
  let f := Audit.releaseRegisteredSlot s.fleet reservation
  { s with fleet := f, native := s.native.captureFleet s.fleet (.base (.admission (.release 3))) f }

private theorem openWait (merge : OpaqueMerge.State) : (world (unattended merge)).openPersonWait key :=
  ⟨3, ask, rfl, rfl, rfl, rfl⟩

theorem registeredWaitSlotRemoved (merge : OpaqueMerge.State) :
    RuleRunner.Step { fleet := .releasesSlotOnRegisteredWait } (unattended merge) .daemon
      (.fleet (.base (.admission (.release 3)))) (releasedWaitSlot merge) ∧
    (timed (releasedWaitSlot merge)).current key ∧ ¬ (fleet (releasedWaitSlot merge)).hasAdmittedSlot key := by
  let s := unattended merge
  let t := releasedWaitSlot merge
  let label : TimedFleet.Event := .base (.admission (.release 3))
  have current : s.fleet.current key := ⟨row, rfl, rfl, Or.inl rfl⟩
  have unique : ∀ other ∈ (fleet s).occupied, other.key.issue = reservation.key.issue → other = reservation :=
    fun _ held _ => List.mem_singleton.mp held
  have typed : Audit.MoveWith .releasesSlotOnRegisteredWait s.fleet .daemon label t.fleet :=
    .releasesSlotOnRegisteredWait _ reservation rfl (openWait merge) ⟨3, ask, rfl, rfl, rfl, rfl⟩
      current (List.mem_cons_self ..) (Or.inr ⟨_, rfl⟩) unique
  have drain : ({ fleet := .releasesSlotOnRegisteredWait } : Rules).permitsDrainFleet s label t.fleet := by
    change s.native.drain.permitsFleet s.fleet label t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ absent
      cases kind <;> cases absent
    · rintro _ ⟨kind, _⟩ absent
      cases kind <;> cases absent
  refine ⟨.fleet s typed (by intro _ missing; cases missing) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drain, current, ?_⟩
  exact Audit.releasedRegisteredSlotNotAdmitted s.fleet reservation unique

#print axioms personAnswerEdge
#print axioms nativeWakeFork
#print axioms registeredWaitSlotRemoved

private theorem noWaitingArchitect (merge : OpaqueMerge.State) : ¬ LiveOrReplacing (world (unattended merge)) key := by
  rintro ⟨id, a, found, _, _, live⟩
  change (if id = 3 then some (⟨key, .architect, .ended⟩ : Attempt)
    else if id = 3 then some ⟨key, .architect, .running⟩
    else if id = 3 then some ⟨key, .architect, .pending⟩ else none) = some a at found
  by_cases same : id = 3
  · have known : (⟨key, .architect, .ended⟩ : Attempt) = a :=
      Option.some.inj (by simpa only [same, ite_true] using found)
    subst a
    rcases live with h | h <;> cases h
  · simp [same] at found

private def replacementStarted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := unattended merge
  let w := world s
  let f := { s.fleet with
    fleet := { fleet s with engine := { (fleet s).engine with world := { w with
      daemon := { w.daemon with attempts := put w.daemon.attempts 4 (some ⟨key, .architect, .pending⟩) } } } }
    starts := put s.fleet.starts 4 (some ⟨key, .architect, s.fleet.now + s.fleet.startLimit⟩) }
  { s with fleet := f, native := s.native.captureFleet s.fleet (.start key 4) f }

theorem registeredWaitReplaced (merge : OpaqueMerge.State) :
    RuleRunner.Step { fleet := .replacesPersonWait } (unattended merge) .daemon
      (.fleet (.start key 4)) (replacementStarted merge) ∧
    (timed (replacementStarted merge)).starts 4 = some ⟨key, .architect, 1⟩ ∧
    (world (replacementStarted merge)).daemon.personWaits 0 = some 3 := by
  let s := unattended merge
  let t := replacementStarted merge
  let rules : Rules := { fleet := .replacesPersonWait }
  have move : Audit.MoveWith rules.fleet s.fleet .daemon (.start key 4) t.fleet :=
    .replacesPersonWait _ key 4 rfl (openWait merge) ⟨row, rfl, rfl, Or.inl rfl⟩ (openSlot merge)
      ⟨0, rfl⟩ (noWaitingArchitect merge) rfl (Nat.le_refl 0) rfl rfl
  have drain : rules.permitsDrainFleet s (.start key 4) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.start key 4) t.fleet .original
    refine ⟨fun _ x stored => ⟨x, stored, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      have stamped : (decide (4 = id ∧ 0 = i ∧ s.fleet.starts id = none) &&
          (t.fleet.starts id).any (fun q => decide (q.key = key))) = true := by
        change (if decide (4 = id ∧ 0 = i ∧ s.fleet.starts id = none) &&
          (t.fleet.starts id).any (fun q => decide (q.key = key)) then _ else none) = some effect at queued
        split at queued
        · assumption
        · cases queued
      have evidence := of_decide_eq_true (Bool.and_eq_true_iff.mp stamped).1
      obtain ⟨rfl, rfl, _⟩ := evidence
      cases Option.some.inj queued
      exact ⟨rfl, rfl, row, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
    · rintro _ ⟨kind, _⟩ absent
      cases kind <;> cases absent
  exact ⟨.fleet s move (by intro _ missing; cases missing) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, Rules.permitsEpochZero _ _ _ rfl, Or.inl ⟨row, rfl, rfl, rfl, rfl, rfl⟩,
      fun _ _ _ known => by cases known⟩ drain, rfl, rfl⟩

#print axioms registeredWaitReplaced

def waitState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 8 then architectTapeState merge n else
    match n with
    | 9 => authored merge
    | 10 => committed merge
    | 11 => declared merge
    | 12 => registered merge
    | 13 => unattended merge
    | 14 => answered merge
    | _ => woke merge

def waitEvent (n : Nat) : RuleRunner.Event :=
  if n < 8 then architectTapeEvent n else
    match n with
    | 8 => .fleet (e (.authorAsk 3 3))
    | 9 => .fleet (e (.commitAsk 3))
    | 10 => .fleet (e (.declarePersonWait 0 3 3))
    | 11 => .fleet (e (.acceptPersonWait 0))
    | 12 => .fleet (e (.attemptEnded 3))
    | 13 => .duties (.answer 3 7)
    | _ => .fleet (e (.wakePersonWait 0))

def waitOwner (n : Nat) : Part :=
  if n < 8 then architectTapeOwner n else
    match n with
    | 8 | 10 => .agent
    | 9 | 13 => .dispatch
    | _ => .daemon

private theorem waitAfterRegistration (merge : OpaqueMerge.State) (n : Nat) (later : 8 ≤ n) (before : n < 15) :
    ComposedStep Original (waitState merge n) {} (waitOwner n) (waitEvent n)
      none (waitState merge (n + 1)) {} := by
  have sample : n = 8 ∨ n = 9 ∨ n = 10 ∨ n = 11 ∨ n = 12 ∨ n = 13 ∨ n = 14 := by omega
  rcases sample with k | k | k | k | k | k | k <;> subst n
  · exact ⟨authoredEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨committedEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨declaredEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨registeredEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨unattendedEdge merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨personAnswerEdge Original merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨(nativeWakeFork merge).1, rfl, Or.inr (Or.inl trivial)⟩

def waitOriginalPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 15 where
  state := waitState merge
  sender _ := {}
  owner := waitOwner
  event := waitEvent
  senderEvent _ := none
  valid n before := by
    by_cases early : n < 8
    · have schedule : LaunchProfile.original.rules = Original := rfl
      have first : n ≤ 8 := by omega
      have next : n + 1 ≤ 8 := by omega
      simpa only [waitState, waitEvent, waitOwner, first, next, early, ite_true, schedule]
        using architectTapeStep merge .original n early
    · exact waitAfterRegistration merge n (by omega) before

theorem waitOriginalCut (merge : OpaqueMerge.State) :
    CurrentWait ((waitOriginalPrefix merge).state 13) key 3 ∧
      (fleet ((waitOriginalPrefix merge).state 13)).hasAdmittedSlot key ∧
      (world ((waitOriginalPrefix merge).state 13)).dispatch.personAnswers 3 = none :=
  (nativeRegisteredWait merge).2.2.2.2.2

#print axioms waitOriginalPrefix
#print axioms waitOriginalCut

private inductive WaitPrefixLabel : TimedFleet.Event → Prop where
  | author : WaitPrefixLabel (e (.authorAsk 3 3))
  | commit : WaitPrefixLabel (e (.commitAsk 3))
  | declare : WaitPrefixLabel (e (.declarePersonWait 0 3 3))
  | register : WaitPrefixLabel (e (.acceptPersonWait 0))
  | departed : WaitPrefixLabel (e (.attemptEnded 3))

private theorem waitPrefixGate (profile : LaunchProfile) {s : RuleRunner.State} {next label}
    (typed : WaitPrefixLabel label) (empty : s.native.pendingInput = none)
    (allowed : Original.permitsNativeFleet s label next) : profile.rules.permitsNativeFleet s label next := by
  cases cfg : s.native.limits with
  | none =>
    cases profile <;> simp [Rules.permitsNativeFleet, cfg, LaunchProfile.rules, LaunchProfile.fleet]
  | some _ =>
    simp only [Rules.permitsNativeFleet, cfg] at allowed ⊢
    refine ⟨by simp [Rules.allowsNormal, empty], ?_⟩
    cases typed <;> exact allowed.2

private theorem waitPrefixRetag (profile : LaunchProfile) {s t : RuleRunner.State} {p label}
    (typed : WaitPrefixLabel label) (empty : s.native.pendingInput = none)
    (move : RuleRunner.Step Original s p (.fleet label) t) :
    RuleRunner.Step profile.rules s p (.fleet label) t := by
  cases move
  case fleet =>
    exact .fleet _ (.native (Audit.originalStep (by assumption))) (by assumption) (by assumption)
      (by cases typed <;> trivial) (by assumption)
      (waitPrefixGate profile typed empty (by assumption)) (by assumption)
  case admission =>
    exact .admission _ (by assumption) (by assumption) (by assumption) (by cases typed <;> trivial)
      (by assumption) (waitPrefixGate profile typed empty (by assumption)) (by assumption)
  case parent =>
    exact .parent _ (by assumption) (by assumption) (by assumption) (by cases typed <;> trivial)
      (waitPrefixGate profile typed empty (by assumption)) (by assumption)
  case dropChildFailureDuty =>
    cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem waitPrefixUrgency (profile : LaunchProfile) {s : RuleRunner.State} {event : RuleRunner.Event}
    (empty : s.native.pendingInput = none) : RuleRunner.NativeUrgency.permits profile.rules s event := by
  have ordinary : profile.rules.allowsNormal s.native := by simp [Rules.allowsNormal, empty]
  unfold RuleRunner.NativeUrgency.permits
  cases profile <;> exact Or.inr (Or.inl ordinary)

/-- Both wait controls take the same real author, commit, registration,
and architect departure before any waiting fault can be selected. -/
theorem waitSharedStep (merge : OpaqueMerge.State) (profile : LaunchProfile) (n : Nat) (early : n < 14) :
    ComposedStep profile.rules (waitState merge n) {} (waitOwner n) (waitEvent n) none
      (waitState merge (n + 1)) {} := by
  by_cases launch : n < 8
  · simpa only [waitState, waitOwner, waitEvent, launch, show n ≤ 8 by omega,
      show n + 1 ≤ 8 by omega, ite_true] using architectTapeStep merge profile n launch
  · have sample : n = 8 ∨ n = 9 ∨ n = 10 ∨ n = 11 ∨ n = 12 ∨ n = 13 := by omega
    rcases sample with k | k | k | k | k | k <;> subst n
    · exact ⟨waitPrefixRetag profile .author rfl (authoredEdge merge), rfl, waitPrefixUrgency profile rfl⟩
    · exact ⟨waitPrefixRetag profile .commit rfl (committedEdge merge), rfl, waitPrefixUrgency profile rfl⟩
    · exact ⟨waitPrefixRetag profile .declare rfl (declaredEdge merge), rfl, waitPrefixUrgency profile rfl⟩
    · exact ⟨waitPrefixRetag profile .register rfl (registeredEdge merge), rfl, waitPrefixUrgency profile rfl⟩
    · exact ⟨waitPrefixRetag profile .departed rfl (unattendedEdge merge), rfl, waitPrefixUrgency profile rfl⟩
    · exact ⟨personAnswerEdge _ merge, rfl, waitPrefixUrgency profile rfl⟩

def waitSharedPrefix (merge : OpaqueMerge.State) (profile : LaunchProfile) :
    FairContinuation.Prefix profile.rules 14 where
  state := waitState merge
  sender _ := {}
  owner := waitOwner
  event := waitEvent
  senderEvent _ := none
  valid := waitSharedStep merge profile

#print axioms waitSharedStep
#print axioms waitSharedPrefix

inductive UnansweredChoice where
  | keeps | forcesReplacement | dropsSlot

def UnansweredChoice.profile : UnansweredChoice → LaunchProfile
  | .keeps => .original
  | .forcesReplacement => .replacedWait
  | .dropsSlot => .releasedWait

private def UnansweredChoice.event : UnansweredChoice → RuleRunner.Event
  | .keeps => .fleet .tick
  | .forcesReplacement => .fleet (.start key 4)
  | .dropsSlot => .fleet (.base (.admission (.release 3)))

private def UnansweredChoice.after (choice : UnansweredChoice) (merge : OpaqueMerge.State) : RuleRunner.State :=
  match choice with
  | .keeps => StopContinuation.clockSample (unattended merge) 1
  | .forcesReplacement => replacementStarted merge
  | .dropsSlot => releasedWaitSlot merge

private theorem waitingClockTick (merge : OpaqueMerge.State) :
    ComposedStep Original (unattended merge) {} .daemon (.fleet .tick) none
      (UnansweredChoice.keeps.after merge) {} := by
  apply StopContinuation.unstampedClockTick Original (unattended merge) 0 rfl rfl rfl {} rfl rfl rfl
  intro id attempt stored worker _
  change (if id = 3 then some (⟨key, .architect, .ended⟩ : Attempt)
    else if id = 3 then some ⟨key, .architect, .running⟩
    else if id = 3 then some ⟨key, .architect, .pending⟩ else none) = some attempt at stored
  by_cases same : id = 3
  · have exactAttempt : (⟨key, .architect, .ended⟩ : Attempt) = attempt :=
      Option.some.inj (by simpa only [same, ite_true] using stored)
    subst attempt
    cases worker
  · simp [same] at stored

private theorem unansweredEdge (choice : UnansweredChoice) (merge : OpaqueMerge.State) :
    ComposedStep choice.profile.rules (unattended merge) {} .daemon choice.event none (choice.after merge) {} := by
  cases choice
  · exact waitingClockTick merge
  · exact ⟨(registeredWaitReplaced merge).1, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨(registeredWaitSlotRemoved merge).1, rfl, Or.inr (Or.inl trivial)⟩

def unansweredPrefix (choice : UnansweredChoice) (merge : OpaqueMerge.State) :
    FairContinuation.Prefix choice.profile.rules 14 where
  state n := if n ≤ 13 then waitState merge n else choice.after merge
  sender _ := {}
  owner n := if n < 13 then waitOwner n else .daemon
  event n := if n < 13 then waitEvent n else choice.event
  senderEvent _ := none
  valid n within := by
    by_cases waiting : n < 13
    · simpa only [waiting, show n ≤ 13 by omega, show n + 1 ≤ 13 by omega, ite_true]
        using waitSharedStep merge choice.profile n (by omega)
    · have fork : n = 13 := by omega
      subst n
      exact unansweredEdge choice merge

theorem unansweredOutcomes (merge : OpaqueMerge.State) :
    (fleet ((unansweredPrefix .keeps merge).state 14)).hasAdmittedSlot key ∧
    (unansweredPrefix .forcesReplacement merge).event 13 = .fleet (.start key 4) ∧
    (timed ((unansweredPrefix .dropsSlot merge).state 14)).current key ∧
    ¬ (fleet ((unansweredPrefix .dropsSlot merge).state 14)).hasAdmittedSlot key :=
  ⟨openSlot merge, rfl, (registeredWaitSlotRemoved merge).2⟩

#print axioms unansweredPrefix
#print axioms unansweredOutcomes

private def waitGrantReply : ReplyPayload := .grant (.committed ⟨0, 2⟩)

private def settledUnansweredState (choice : UnansweredChoice) (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n < 14 then (unansweredPrefix choice merge).state n else choice.after merge

private def settledUnansweredEvent (choice : UnansweredChoice) (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.Event :=
  if n < 14 then (unansweredPrefix choice merge).event n else settleOneEvent (.grant 3) (n - 14)

private def settledUnansweredOwner (choice : UnansweredChoice) (merge : OpaqueMerge.State) (n : Nat) : Part :=
  if n < 14 then (unansweredPrefix choice merge).owner n else settleOnePart (.grant 3) (n - 14)

private def settledUnansweredTag (n : Nat) : Option SenderAction :=
  if n < 14 then none else settleOneTag (.grant 3) (n - 14)

def settledUnansweredPrefix (choice : UnansweredChoice) (merge : OpaqueMerge.State) :
    FairContinuation.Prefix choice.profile.rules 17 where
  state := settledUnansweredState choice merge
  sender n := settleOne {} (.grant 3) waitGrantReply (n - 14)
  owner := settledUnansweredOwner choice merge
  event := settledUnansweredEvent choice merge
  senderEvent := settledUnansweredTag
  valid n within := by
    by_cases early : n < 14
    · have stateBound : settledUnansweredState choice merge (n + 1) = (unansweredPrefix choice merge).state (n + 1) := by
        by_cases last : n + 1 = 14
        · rw [last]; rfl
        · simp only [settledUnansweredState, show n + 1 < 14 by omega, ite_true]
      rw [stateBound]
      simpa only [unansweredPrefix, settledUnansweredState, settledUnansweredOwner, settledUnansweredEvent, settledUnansweredTag,
        early, ite_true, show n - 14 = 0 by omega, show n + 1 - 14 = 0 by omega, settleOne]
        using (unansweredPrefix choice merge).valid n early
    · have recorded : RequestRecorded (choice.after merge) (.grant 3) := by
        intro absent
        cases choice <;> cases absent
      have durable : DurableReply (choice.after merge) (.grant 3) = some waitGrantReply := by
        cases choice <;> rfl
      have actual := settleOneEdge choice.profile.rules (choice.after merge) {} (.grant 3) waitGrantReply
        (by cases choice <;> rfl) (by intro _ impossible; cases impossible)
        recorded durable rfl rfl rfl (n - 14) (by omega)
      simpa only [settledUnansweredState, settledUnansweredOwner, settledUnansweredEvent, settledUnansweredTag,
        early, show ¬ n + 1 < 14 by omega, ite_false, show n + 1 - 14 = n - 14 + 1 by omega] using actual

#print axioms settledUnansweredPrefix

private def waitingAttempts : Table SessionId Attempt :=
  put (put (put (fun _ => none) 3 (some ⟨key, .architect, .pending⟩))
    3 (some ⟨key, .architect, .running⟩)) 3 (some ⟨key, .architect, .ended⟩)

private theorem baseWaitNoWorker {choice : UnansweredChoice} {merge : OpaqueMerge.State} {id : SessionId}
    {a : Attempt} (found : (world (choice.after merge)).daemon.attempts id = some a) : a.role ≠ .worker := by
  have fromWaiting (stored : waitingAttempts id = some a) : a.role ≠ .worker := by
    by_cases old : id = 3
    · subst id
      have equal : (⟨key, .architect, .ended⟩ : Attempt) = a := Option.some.inj stored
      subst a
      decide
    · simp [waitingAttempts, put, old] at stored
  cases choice
  · exact fromWaiting found
  · change put waitingAttempts 4 (some ⟨key, .architect, .pending⟩) id = some a at found
    by_cases new : id = 4
    · subst id
      have equal : (⟨key, .architect, .pending⟩ : Attempt) = a := Option.some.inj found
      subst a
      decide
    · exact fromWaiting (by simpa only [put, ite_eq_right new] using found)
  · exact fromWaiting found

private def sentGrantReceipt : SenderState := settleOne {} (.grant 3) waitGrantReply 3

private def postGrantClock (choice : UnansweredChoice) (merge : OpaqueMerge.State) : RuleRunner.State :=
  StopContinuation.clockSample (choice.after merge) ((choice.after merge).fleet.now + 1)

private theorem stepPostGrantClock (choice : UnansweredChoice) (merge : OpaqueMerge.State) :
    ComposedStep choice.profile.rules (choice.after merge) sentGrantReceipt .daemon (.fleet .tick) none
      (postGrantClock choice merge) sentGrantReceipt := by
  exact StopContinuation.unstampedClockTick choice.profile.rules (choice.after merge)
    (choice.after merge).fleet.now (by cases choice <;> rfl) (by cases choice <;> rfl) rfl {}
    (by cases choice <;> rfl) (by cases choice <;> rfl) (by cases choice <;> rfl)
    (fun _ _ stored worker _ => baseWaitNoWorker (choice := choice) (merge := merge) stored worker) sentGrantReceipt

private def replacementTicket : StartClock := ⟨key, .architect, 1⟩

private def replacementPending : Attempt := ⟨key, .architect, .pending⟩

private def replacementSent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := replacementStarted merge
  let f := fleet s
  let w := world s
  let delivered := { w with daemon := { w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox 4 (some key) } }
  let next := { s.fleet with
    fleet := { f with engine := { f.engine with world := delivered } }
    sent := put s.fleet.sent 4 (some ()) }
  { s with fleet := next, native := s.native.captureFleet s.fleet (.send 4) next }

theorem replacementSendStep (merge : OpaqueMerge.State) :
    RuleRunner.Step LaunchProfile.replacedWait.rules (replacementStarted merge) .daemon
      (.fleet (.send 4)) (replacementSent merge) := by
  let s := replacementStarted merge
  let t := replacementSent merge
  have send : TimedFleet.Step s.fleet .daemon (.send 4) t.fleet :=
    .send _ _ replacementTicket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 4 replacementPending row rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  have drain : LaunchProfile.replacedWait.rules.permitsDrainFleet s (.send 4) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.send 4) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      by_cases atId : id = 4
      · subst id
        by_cases atIssue : i = 0
        · subst i
          cases Option.some.inj queued
          exact ⟨rfl, rfl, row, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
        · have prior : (NativeDrain.world s.fleet).daemon.attempts 4 = some replacementPending := rfl
          cases saved : (s.native.drain.rows i).effects (.start, 4) with
          | none => simp [NativeDrain.captureQueue, prior, saved] at queued
          | some _ => simp [NativeDrain.captureQueue, prior, saved, replacementPending, key, Ne.symm atIssue] at queued
      · simp [NativeDrain.captureQueue, atId] at queued
    · rintro i ⟨kind, id⟩ taken
      cases kind <;> try cases taken
      have atId : id = 4 := by
        by_cases same : id = 4
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at taken
      subst id
      have atIssue : i = 0 := by
        change decide (0 = i ∧ some key = some key) = true at taken
        exact (of_decide_eq_true taken).1.symm
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect stored
      cases Option.some.inj stored
      exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
  have native : LaunchProfile.replacedWait.rules.permitsNativeFleet s (.send 4) t.fleet := by
    refine ⟨trivial, trivial, fun attempt found => ?_⟩
    cases Option.some.inj found
    exact ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Rules.permitsEpochZero _ _ _ rfl⟩
  exact .fleet s (.native send) (by intro _ impossible; cases impossible) rfl (Or.inl rfl)
    (Or.inl rfl) native drain

private def replacementBuffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := replacementSent merge
  { s with native := s.native.ingest s.fleet.now (.ready 4) }

private def replacementRuntime (s : RuleRunner.State) : World :=
  let w := world s
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 4 (some { replacementPending with phase := .running })
    architectAuthority := put w.daemon.architectAuthority key (some 4) } }

def replacementRunning (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := replacementBuffered merge
  let next := NativeTiming.acceptReady s.fleet 4 replacementTicket (replacementRuntime s)
  { s with fleet := next, native := { s.native.captureFleet s.fleet (.connected 4) next with pendingInput := none } }

theorem replacementReadySteps (merge : OpaqueMerge.State) :
    RuleRunner.Step LaunchProfile.replacedWait.rules (replacementSent merge) .daemon
      (.ingress (.ready 4)) (replacementBuffered merge) ∧
    RuleRunner.Step LaunchProfile.replacedWait.rules (replacementBuffered merge) .daemon
      (.acceptReady 4) (replacementRunning merge) ∧
    (world (replacementRunning merge)).currentArchitect key 4 ∧ CurrentWait (replacementRunning merge) key 3 := by
  let s := replacementBuffered merge
  let t := replacementRunning merge
  have received : Move (world s) .daemon (.receiveRunning 4) (replacementRuntime s) :=
    .receiveRunning _ 4 replacementPending row rfl rfl rfl rfl rfl
  have drain : LaunchProfile.replacedWait.rules.permitsDrainFleet s (.connected 4) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.connected 4) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ absent
      cases kind <;> cases absent
    · rintro i ⟨kind, id⟩ taken
      cases kind <;> try cases taken
      have atId : id = 4 := by
        by_cases same : id = 4
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at taken
      subst id
      have atIssue : i = 0 := by
        change decide (0 = i ∧ some ({ replacementPending with phase := .running }) =
          some ({ replacementPending with phase := .running })) = true at taken
        simpa [eq_comm] using taken
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect stored
      cases Option.some.inj stored
      exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
  refine ⟨.ingress _ _ rfl, ?_, ⟨rfl, rfl⟩, (nativeRegisteredWait merge).2.2.2.2.2.1⟩
  exact .acceptReady _ 4 replacementTicket (replacementRuntime s) rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Or.inr (Rules.permitsEpochZero _ _ _ rfl)⟩
    (by decide) received (by intro _ missing; cases missing) drain

#print axioms stepPostGrantClock
#print axioms replacementSendStep
#print axioms replacementReadySteps

end Engine.V7.Contracts.Proofs.R12a.PersonWaitTape
