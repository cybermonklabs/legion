import Engine.Proofs.R12a.GrantTape
import Engine.Proofs.R12a.StopClock
import Engine.Proofs.R12a.SenderReceipt
import Engine.Proofs.R12a.FiniteInputs
import Engine.Proofs.FairContinuation.All

namespace Engine.V7.Contracts.Proofs.R12a.PersonWaitTape

open Engine.V6 TimedFleet RuleRunner

def key : EscalationKey := ⟨0, 0⟩
def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
def ask : PersonAsk := ⟨key, 4, .workDecision 7⟩
private def e (label : V6.Event) : TimedFleet.Event := .base (.engine (.engine label))

theorem waitCoreEvent (label : V6.Event) : e label = .base (.engine (.engine label)) := rfl

#print axioms waitCoreEvent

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

def reservation : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩

def releasedWaitSlot (merge : OpaqueMerge.State) : RuleRunner.State :=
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

private def architectPendingFrom (s : RuleRunner.State) (id : SessionId) : RuleRunner.State :=
  let w := world s
  let f := { s.fleet with
    fleet := { fleet s with engine := { (fleet s).engine with world := { w with
      daemon := { w.daemon with attempts := put w.daemon.attempts id (some ⟨key, .architect, .pending⟩) } } } }
    starts := put s.fleet.starts id (some ⟨key, .architect, s.fleet.now + s.fleet.startLimit⟩) }
  { s with fleet := f, native := s.native.captureFleet s.fleet (.start key id) f }

private def replacementStarted (merge : OpaqueMerge.State) : RuleRunner.State :=
  architectPendingFrom (unattended merge) 4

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

def waitGrantReply : ReplyPayload := .grant (.committed ⟨0, 2⟩)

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

def sentGrantReceipt : SenderState := settleOne {} (.grant 3) waitGrantReply 3

private theorem stepWaitClock (choice : UnansweredChoice) (merge : OpaqueMerge.State) (clock : Nat) :
    ComposedStep choice.profile.rules (StopContinuation.clockSample (choice.after merge) clock)
      sentGrantReceipt .daemon (.fleet .tick) none (StopContinuation.clockSample (choice.after merge) (clock + 1))
      sentGrantReceipt :=
  StopContinuation.unstampedClockTick choice.profile.rules (choice.after merge) clock
    (by cases choice <;> rfl) (by cases choice <;> rfl) rfl {}
    (by cases choice <;> rfl) (by cases choice <;> rfl) (by cases choice <;> rfl)
    (fun _ _ stored worker _ => baseWaitNoWorker (choice := choice) (merge := merge) stored worker) sentGrantReceipt

private def replacementTicket : StartClock := ⟨key, .architect, 1⟩

private def replacementPending : Attempt := ⟨key, .architect, .pending⟩

private def architectSentFrom (s : RuleRunner.State) (id : SessionId) : RuleRunner.State :=
  let f := fleet s
  let w := world s
  let delivered := { w with daemon := { w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox id (some key) } }
  let next := { s.fleet with
    fleet := { f with engine := { f.engine with world := delivered } }
    sent := put s.fleet.sent id (some ()) }
  { s with fleet := next, native := s.native.captureFleet s.fleet (.send id) next }

private def replacementSent (merge : OpaqueMerge.State) : RuleRunner.State :=
  architectSentFrom (replacementStarted merge) 4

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

private def architectRuntime (s : RuleRunner.State) (id : SessionId) : World :=
  let w := world s
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts id (some { replacementPending with phase := .running })
    architectAuthority := put w.daemon.architectAuthority key (some id) } }

private def replacementRuntime (s : RuleRunner.State) : World :=
  architectRuntime s 4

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
    (by change 0 < 1; decide) received (by intro _ missing; cases missing) drain

#print axioms stepWaitClock
#print axioms replacementSendStep
#print axioms replacementReadySteps

private def afterSettlement (choice : UnansweredChoice) (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  match choice with
  | .forcesReplacement =>
    match n with
    | 0 => replacementStarted merge
    | 1 => replacementSent merge
    | 2 => replacementBuffered merge
    | _ => replacementRunning merge
  | _ => StopContinuation.clockSample (choice.after merge) ((choice.after merge).fleet.now + n)

private def afterSettlementEvent (choice : UnansweredChoice) (n : Nat) : RuleRunner.Event :=
  match choice, n with
  | .forcesReplacement, 0 => .fleet (.send 4)
  | .forcesReplacement, 1 => .ingress (.ready 4)
  | .forcesReplacement, 2 => .acceptReady 4
  | _, _ => .fleet .tick

private theorem afterSettlementStep (choice : UnansweredChoice) (merge : OpaqueMerge.State) (n : Nat)
    (within : n < 3) :
    ComposedStep choice.profile.rules (afterSettlement choice merge n) sentGrantReceipt .daemon
      (afterSettlementEvent choice n) none (afterSettlement choice merge (n + 1)) sentGrantReceipt := by
  cases choice
  case keeps => exact stepWaitClock .keeps merge _
  case dropsSlot => exact stepWaitClock .dropsSlot merge _
  case forcesReplacement =>
    rcases n with _ | _ | _ | n
    · exact ⟨replacementSendStep merge, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨(replacementReadySteps merge).1, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨(replacementReadySteps merge).2.1, rfl, Or.inr (Or.inr ⟨.ready 4, rfl, Or.inl rfl⟩)⟩
    · omega

private def completedWaitState (choice : UnansweredChoice) (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n < 17 then (settledUnansweredPrefix choice merge).state n else afterSettlement choice merge (n - 17)

def completedWaitPrefix (choice : UnansweredChoice) (merge : OpaqueMerge.State) :
    FairContinuation.Prefix choice.profile.rules 20 where
  state := completedWaitState choice merge
  sender n := if n < 17 then (settledUnansweredPrefix choice merge).sender n else sentGrantReceipt
  owner n := if n < 17 then (settledUnansweredPrefix choice merge).owner n else .daemon
  event n := if n < 17 then (settledUnansweredPrefix choice merge).event n else afterSettlementEvent choice (n - 17)
  senderEvent n := if n < 17 then (settledUnansweredPrefix choice merge).senderEvent n else none
  valid n within := by
    by_cases early : n < 17
    · have stateBound : completedWaitState choice merge (n + 1) = (settledUnansweredPrefix choice merge).state (n + 1) := by
        by_cases last : n + 1 = 17
        · rw [last]; cases choice <;> rfl
        · simp only [completedWaitState, show n + 1 < 17 by omega, ite_true]
      have senderBound : (if n + 1 < 17 then (settledUnansweredPrefix choice merge).sender (n + 1)
          else sentGrantReceipt) = (settledUnansweredPrefix choice merge).sender (n + 1) := by
        by_cases last : n + 1 = 17
        · rw [last] <;> rfl
        · simp only [show n + 1 < 17 by omega, ite_true]
      rw [stateBound, senderBound]
      simpa only [completedWaitState, early, ite_true] using (settledUnansweredPrefix choice merge).valid n early
    · simpa only [completedWaitState, early, show ¬ n + 1 < 17 by omega, ite_false, show n + 1 - 17 = n - 17 + 1 by omega]
        using afterSettlementStep choice merge (n - 17) (by omega)

def completedWait (choice : UnansweredChoice) (merge : OpaqueMerge.State) : RuleRunner.State :=
  afterSettlement choice merge 3

private theorem completedWaitNoWorker (choice : UnansweredChoice) (merge : OpaqueMerge.State) (id : SessionId)
    (attempt : Attempt) (stored : (world (completedWait choice merge)).daemon.attempts id = some attempt) :
    attempt.role ≠ .worker := by
  cases choice
  case keeps => exact baseWaitNoWorker (choice := .keeps) (merge := merge) stored
  case dropsSlot => exact baseWaitNoWorker (choice := .dropsSlot) (merge := merge) stored
  case forcesReplacement =>
    change put (put waitingAttempts 4 (some replacementPending)) 4
      (some ⟨key, .architect, .running⟩) id = some attempt at stored
    by_cases same : id = 4
    · subst id
      have exactAttempt : (⟨key, .architect, .running⟩ : Attempt) = attempt := Option.some.inj stored
      subst attempt
      decide
    · apply baseWaitNoWorker (choice := .keeps) (merge := merge)
      change waitingAttempts id = some attempt
      simpa only [put, ite_eq_right same] using stored

def unansweredTail (choice : UnansweredChoice) (merge : OpaqueMerge.State) : Runner choice.profile.rules where
  state n := StopContinuation.clockSample (completedWait choice merge) ((completedWait choice merge).fleet.now + n)
  sender _ := sentGrantReceipt
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n := by
    simpa only [Nat.not_lt_zero, ite_false, ← Nat.add_assoc] using
      StopContinuation.unstampedClockTick choice.profile.rules (completedWait choice merge) _
        (by cases choice <;> rfl) (by cases choice <;> rfl) rfl {} (by cases choice <;> rfl)
        (by cases choice <;> rfl) (by cases choice <;> rfl)
        (fun id a stored role _ => completedWaitNoWorker choice merge id a stored role) sentGrantReceipt

def unansweredRun (choice : UnansweredChoice) (merge : OpaqueMerge.State) : Runner choice.profile.rules :=
  (completedWaitPrefix choice merge).join (unansweredTail choice merge) rfl (by cases choice <;> rfl) rfl

#print axioms completedWaitPrefix
#print axioms unansweredTail
#print axioms unansweredRun

def unansweredScript : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.agent (e (.authorAsk 3 3)))
  | 10 => some (.agent (e (.declarePersonWait 0 3 3)))
  | 15 => some (.senderAccepted (.grant 3))
  | 18 => some (.ready 4)
  | _ => none

def UnansweredChoice.takes (choice : UnansweredChoice) (n : Nat) : Bool :=
  if n = 18 then
    match choice with
    | .forcesReplacement => true
    | _ => false
  else true

private def unansweredAt (choice : UnansweredChoice) (n : Nat) : Option Input :=
  if choice.takes n then unansweredScript n else none

def unansweredInput (choice : UnansweredChoice) : InputTrace :=
  FairContinuation.sampleScript unansweredScript choice.takes {}

private theorem unansweredKeepsCommands (choice : UnansweredChoice) (n : Nat) (entry : Input)
    (listed : unansweredScript n = some entry) (command : ¬ ResponseInput entry) : choice.takes n = true := by
  by_cases phase : n = 18
  · subst n; cases listed; exact (command trivial).elim
  · simp [UnansweredChoice.takes, phase]

private def UnansweredPoint (choice : UnansweredChoice) (merge : OpaqueMerge.State) (n : Nat) : Prop :=
  FiniteInputs.WirePoint (unansweredAt choice) n ((completedWaitPrefix choice merge).owner n)
    ((completedWaitPrefix choice merge).event n) ((completedWaitPrefix choice merge).senderEvent n)

local macro "normalize_wait_wire" : tactic =>
  `(tactic| simp [UnansweredPoint, completedWaitPrefix, settledUnansweredPrefix, settledUnansweredOwner,
    settledUnansweredEvent, settledUnansweredTag, unansweredPrefix, waitOwner, waitEvent, architectTapeOwner,
    architectTapeEvent, grantLaunchOwner, FiniteInputs.launchEventEq, settleOnePart, settleOneEvent, settleOneTag,
    SenderOwner, afterSettlementEvent, UnansweredChoice.event])

local macro "check_wait_wire" : tactic =>
  `(tactic| simp [unansweredAt, UnansweredChoice.takes, unansweredScript, nativeInputAt, Input.isNativeIntake,
    timedEvent, RuleRunner.Event.capturedFleet, DispatchCommand, e, FiniteInputs.launchVerdictLabel] <;>
    first
    | (intro entry typed same; subst entry <;> exact typed)
    | (refine ⟨6, ?_, ?_⟩ <;> first | omega | rfl | (constructor <;> first | omega | rfl))
    | (refine ⟨18, ?_, ?_⟩ <;> first | omega | rfl | (constructor <;> first | omega | rfl)))

local macro "prove_wait_wire" : tactic =>
  `(tactic| (normalize_wait_wire; constructor <;> check_wait_wire))

set_option linter.unusedSimpArgs false in
private theorem waitLaunchWire (choice : UnansweredChoice) (merge : OpaqueMerge.State) (n : Nat)
    (early : n < 8) : UnansweredPoint choice merge n := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals cases choice <;> prove_wait_wire

set_option linter.unusedSimpArgs false in
private theorem waitRegisterWire (choice : UnansweredChoice) (merge : OpaqueMerge.State) (n : Nat)
    (early : n < 5) : UnansweredPoint choice merge (n + 8) := by
  rcases n with _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals prove_wait_wire

set_option linter.unusedSimpArgs false in
private theorem waitAfterForkWire (choice : UnansweredChoice) (merge : OpaqueMerge.State) (n : Nat)
    (early : n < 7) : UnansweredPoint choice merge (n + 13) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals cases choice <;> prove_wait_wire

private theorem unansweredWire (choice : UnansweredChoice) (merge : OpaqueMerge.State) (n : Nat)
    (early : n < 20) : UnansweredPoint choice merge n := by
  by_cases launch : n < 8
  · exact waitLaunchWire choice merge n launch
  by_cases register : n < 13
  · rw [show n = (n - 8) + 8 by omega]
    exact waitRegisterWire choice merge _ (by omega)
  · rw [show n = (n - 13) + 13 by omega]
    exact waitAfterForkWire choice merge _ (by omega)

private theorem unansweredScriptLate {n : Nat} (late : 20 ≤ n) : unansweredScript n = none := by
  rw [show n = (n - 20) + 20 by omega]
  rfl

theorem unansweredFits (choice : UnansweredChoice) (merge : OpaqueMerge.State) :
    FitsInputs (unansweredRun choice merge) (unansweredInput choice) := by
  apply FiniteInputs.maskedWireFits _ _ _ _ (by cases choice <;> rfl) (unansweredKeepsCommands choice)
  intro n
  change FiniteInputs.WirePoint (unansweredAt choice) _ _ _ _
  have stateAgrees : (unansweredTail choice merge).state 0 = (completedWaitPrefix choice merge).state 20 := by
    cases choice <;> rfl
  by_cases early : n < 20
  · obtain ⟨part, label, tag⟩ :=
      ((completedWaitPrefix choice merge).joinBefore (unansweredTail choice merge) rfl stateAgrees rfl).2 n early
    unfold unansweredRun
    rw [part, label, tag]
    exact unansweredWire choice merge n early
  · obtain ⟨k, rfl⟩ : ∃ k, n = 20 + k := ⟨n - 20, by omega⟩
    have silent : unansweredAt choice (20 + k) = none := by
      simp [unansweredAt, unansweredScriptLate (n := 20 + k) (by omega)]
    simpa [unansweredRun, unansweredTail] using FiniteInputs.tickPoint (unansweredAt choice) silent

#print axioms unansweredFits

private theorem unansweredInputAt (choice : UnansweredChoice) (n : Nat) :
    (unansweredInput choice).at n = unansweredAt choice n :=
  FairContinuation.atSampleScript _ _ _ _

private theorem unansweredReadScript {choice : UnansweredChoice} {n : Nat} {entry : Input}
    (arrived : (unansweredInput choice).at n = some entry) : unansweredScript n = some entry := by
  rw [unansweredInputAt] at arrived
  unfold unansweredAt at arrived
  split at arrived
  · exact arrived
  · cases arrived

private theorem unansweredReadyAt {n id : Nat} (listed : unansweredScript n = some (.ready id)) :
    (n = 6 ∧ id = 3) ∨ (n = 18 ∧ id = 4) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    cases listed <;> first | exact Or.inl ⟨rfl, rfl⟩ | exact Or.inr ⟨rfl, rfl⟩

private theorem unansweredReplyAt {n : Nat} {req : RequestRef}
    (listed : unansweredScript n = some (.senderAccepted req)) : n = 15 ∧ req = .grant 3 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    cases listed <;> exact ⟨rfl, rfl⟩

private theorem unansweredNoStop {n : Nat} {stop : StopReceipt} : unansweredScript n ≠ some (.stopFeed stop) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    intro listed <;> cases listed

private theorem unansweredNoDuty {n : Nat} {duty : DutyId} {id : SessionId} :
    unansweredScript n ≠ some (.dutyTaken duty id) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    intro listed <;> cases listed

theorem unansweredCausal (choice : UnansweredChoice) (merge : OpaqueMerge.State) :
    CausalInputs (unansweredRun choice merge) (unansweredInput choice) := by
  have fit := unansweredFits choice merge
  refine ⟨fit, ?_, ?_, ?_⟩
  · intro n id received
    have arrived := (fit.2.1 n id).mpr received
    rcases unansweredReadyAt (unansweredReadScript arrived) with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · cases choice <;> exact ⟨5, by decide, key, rfl, rfl, rfl⟩
    · cases choice
      case keeps => cases arrived
      case dropsSlot => cases arrived
      case forcesReplacement => exact ⟨17, by decide, key, rfl, rfl, rfl⟩
  · intro n stop received
    exact (unansweredNoStop (unansweredReadScript ((fit.2.2.1 n stop).mpr received))).elim
  · intro n req arrived
    obtain ⟨rfl, rfl⟩ := unansweredReplyAt (unansweredReadScript arrived)
    cases choice <;> exact ⟨4, by decide, by intro absent; cases absent⟩

theorem unansweredMatchedArrivals (choice : UnansweredChoice) :
    MatchedArrivals (unansweredInput .keeps) (unansweredInput choice) 13 true := by
  apply FairContinuation.sampleScriptMatches
  · intro n early
    simp [UnansweredChoice.takes, show n ≠ 18 by omega]
  · intro n entry listed command
    rw [unansweredKeepsCommands .keeps n entry listed command, unansweredKeepsCommands choice n entry listed command]

private theorem neverSentReplacement (merge : OpaqueMerge.State) (n : Nat) (before : n < 18)
    (k : EscalationKey) (sent : StartSent (unansweredRun .keeps merge) n 4 k) : False := by
  have label := sent.1
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    first | omega | cases label

theorem unansweredCausalArrivals (choice : UnansweredChoice) (merge : OpaqueMerge.State) :
    CausalArrivals (unansweredRun .keeps merge) (unansweredRun choice merge)
      (unansweredInput .keeps) (unansweredInput choice) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro n id arrived _
    rcases unansweredReadyAt (unansweredReadScript arrived) with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · cases choice <;> rfl
    · cases arrived
  · rintro n id arrived ⟨m, before, k, sent⟩
    rcases unansweredReadyAt (unansweredReadScript arrived) with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · cases choice <;> rfl
    · exact (neverSentReplacement merge m before k sent).elim
  · intro n req arrived _
    obtain ⟨rfl, rfl⟩ := unansweredReplyAt (unansweredReadScript arrived)
    cases choice <;> rfl
  · intro n req arrived _
    obtain ⟨rfl, rfl⟩ := unansweredReplyAt (unansweredReadScript arrived)
    cases choice <;> rfl
  · exact fun _ _ arrived _ => (unansweredNoStop (unansweredReadScript arrived)).elim
  · exact fun _ _ arrived _ => (unansweredNoStop (unansweredReadScript arrived)).elim
  · exact fun _ _ _ arrived _ => (unansweredNoDuty (unansweredReadScript arrived)).elim
  · exact fun _ _ _ arrived _ => (unansweredNoDuty (unansweredReadScript arrived)).elim

theorem unansweredMatchedPrefix (choice : UnansweredChoice) (merge : OpaqueMerge.State) :
    (∀ n ≤ 13, (unansweredRun .keeps merge).state n = (unansweredRun choice merge).state n ∧
      (unansweredRun .keeps merge).sender n = (unansweredRun choice merge).sender n) ∧
    (∀ n < 13, (unansweredRun .keeps merge).owner n = (unansweredRun choice merge).owner n ∧
      (unansweredRun .keeps merge).event n = (unansweredRun choice merge).event n ∧
      (unansweredRun .keeps merge).senderEvent n = (unansweredRun choice merge).senderEvent n) := by
  have boundary (c : UnansweredChoice) :
      (unansweredTail c merge).state 0 = (completedWaitPrefix c merge).state 20 := by cases c <;> rfl
  have beforeJoin (c : UnansweredChoice) :=
    (completedWaitPrefix c merge).joinBefore (unansweredTail c merge) rfl (boundary c) rfl
  constructor
  · intro n early
    obtain ⟨good, goodSender⟩ := (beforeJoin .keeps).1 n (by omega)
    obtain ⟨bad, badSender⟩ := (beforeJoin choice).1 n (by omega)
    unfold unansweredRun
    rw [good, goodSender, bad, badSender]
    have before : n < 17 := by omega
    have shared : n < 14 := by omega
    simp only [completedWaitPrefix, completedWaitState, settledUnansweredPrefix,
      settledUnansweredState, unansweredPrefix, before, shared, early, ite_true, and_self]
  · intro n early
    obtain ⟨good, goodEvent, goodSender⟩ := (beforeJoin .keeps).2 n (by omega)
    obtain ⟨bad, badEvent, badSender⟩ := (beforeJoin choice).2 n (by omega)
    unfold unansweredRun
    rw [good, goodEvent, goodSender, bad, badEvent, badSender]
    have before : n < 17 := by omega
    have shared : n < 14 := by omega
    simp only [completedWaitPrefix, settledUnansweredPrefix, settledUnansweredOwner, settledUnansweredEvent,
      settledUnansweredTag, unansweredPrefix, before, shared, early, ite_true, and_self]

#print axioms unansweredCausal
#print axioms unansweredMatchedArrivals
#print axioms unansweredCausalArrivals
#print axioms unansweredMatchedPrefix

theorem completedWaitRow (choice : UnansweredChoice) (merge : OpaqueMerge.State) (i : IssueId) :
    (world (completedWait choice merge)).dispatch.issues i =
      if i = 0 then some row else none := by
  cases choice <;> change put (put (fun _ => none) 0 _) 0 (some row) i = _
  all_goals by_cases same : i = 0 <;> simp [put, same]

theorem completedWaitRegistration (choice : UnansweredChoice) (merge : OpaqueMerge.State) :
    CurrentWait (completedWait choice merge) key 3 ∧
      (world (completedWait choice merge)).openPersonWait key := by
  cases choice <;> exact ⟨(nativeRegisteredWait merge).2.2.2.2.2.1, openWait merge⟩

theorem completedWaitSlots (choice : UnansweredChoice) (merge : OpaqueMerge.State) :
    (fleet (completedWait choice merge)).occupied =
      match choice with | .dropsSlot => [] | _ => [reservation] := by
  cases choice <;> rfl

theorem completedWaitAttempts (choice : UnansweredChoice) (merge : OpaqueMerge.State) (id : SessionId) :
    (world (completedWait choice merge)).daemon.attempts id =
      if id = 4 then
        match choice with | .forcesReplacement => some ⟨key, .architect, .running⟩ | _ => none
      else if id = 3 then some ⟨key, .architect, .ended⟩ else none := by
  cases choice
  case keeps | dropsSlot =>
    change waitingAttempts id = _
    by_cases new : id = 4 <;> by_cases old : id = 3 <;> simp_all [waitingAttempts, put]
  case forcesReplacement =>
    change put (put waitingAttempts 4 (some replacementPending)) 4 (some ⟨key, .architect, .running⟩) id = _
    by_cases new : id = 4 <;> by_cases old : id = 3 <;> simp_all [waitingAttempts, put]

theorem completedReplacementLive (merge : OpaqueMerge.State) :
    LiveOrReplacing (world (completedWait .forcesReplacement merge)) key :=
  ⟨4, ⟨key, .architect, .running⟩, rfl, rfl, rfl, Or.inl rfl⟩

def waitProbe : EscalationKey × Nat := (key, 3)

theorem unansweredBoots (choice : UnansweredChoice) (merge : OpaqueMerge.State) : Boots (unansweredRun choice merge) := by
  refine ⟨⟨1, 1, _, by cases choice <;> rfl⟩, ⟨.a2, by cases choice <;> rfl⟩, ?_, ?_,
    by cases choice <;> rfl, by cases choice <;> rfl⟩
  · intro _ absent; cases choice <;> cases absent
  · intro _ absent; cases choice <;> cases absent

theorem unansweredTrigger (choice : UnansweredChoice) (merge : OpaqueMerge.State) :
    PersonCase (unansweredRun choice merge) 13 waitProbe false := by
  cases choice <;> exact waitOriginalCut merge

theorem keepsNoStart (merge : OpaqueMerge.State) : ¬ ∃ id, Seen (unansweredRun .keeps merge) 13 (.start key id) := by
  rintro ⟨_, impossible⟩
  cases impossible

theorem keepsSlot (merge : OpaqueMerge.State) : (fleet ((unansweredRun .keeps merge).state 14)).hasAdmittedSlot key :=
  (unansweredOutcomes merge).1

theorem unsolicitedStart (merge : OpaqueMerge.State) :
    ∃ id, Seen (unansweredRun .forcesReplacement merge) 13 (.start key id) :=
  ⟨4, rfl⟩

theorem removedSlot (merge : OpaqueMerge.State) :
    (timed ((unansweredRun .dropsSlot merge).state 14)).current key ∧
      ¬ (fleet ((unansweredRun .dropsSlot merge).state 14)).hasAdmittedSlot key :=
  (unansweredOutcomes merge).2.2

theorem unsolicitedStartBreaksR9B (merge : OpaqueMerge.State) (b : Boundary) :
    ¬ r9B (unansweredRun .forcesReplacement merge) b := by
  intro stranded
  have registered : RegisteredWait ((unansweredRun .forcesReplacement merge).state 13) key 3 := by
    obtain ⟨a, found, same, intended, accepted, _, current⟩ := (unansweredTrigger .forcesReplacement merge).1
    exact ⟨a, found, same, intended, accepted, current⟩
  have atWait := unansweredTrigger .forcesReplacement merge
  exact (stranded.2.1 13 key 3 registered atWait.2.2 atWait.2.1).1 (unsolicitedStart merge)

theorem removedSlotBreaksR9B (merge : OpaqueMerge.State) (b : Boundary) :
    ¬ r9B (unansweredRun .dropsSlot merge) b := by
  intro stranded
  have atWait := unansweredTrigger .dropsSlot merge
  have rowStillCurrent := (removedSlot merge).1
  have registered : RegisteredWait ((unansweredRun .dropsSlot merge).state 13) key 3 := by
    obtain ⟨a, found, same, intended, accepted, _, current⟩ := atWait.1
    exact ⟨a, found, same, intended, accepted, current⟩
  exact (removedSlot merge).2 ((stranded.2.1 13 key 3 registered atWait.2.2 atWait.2.1).2.2.1 rowStillCurrent).1

#print axioms completedWaitRegistration
#print axioms completedWaitAttempts
#print axioms unansweredBoots
#print axioms unansweredTrigger
#print axioms unsolicitedStartBreaksR9B
#print axioms removedSlotBreaksR9B

theorem completedWaitNoChoice (choice : UnansweredChoice) (merge : OpaqueMerge.State) (k : EscalationKey) (since : Nat) :
    ¬ (completedWait choice merge).native.choice.candidate k since := by
  have noIdle : ¬ NativeChoice.idleScope (completedWait choice merge).fleet k := by
    rintro ⟨_, ⟨res, held, reservedKey, _⟩, noWait, _⟩
    rw [completedWaitSlots] at held
    cases choice
    case dropsSlot => exact List.not_mem_nil held
    case keeps | forcesReplacement =>
      have same : res = reservation := List.mem_singleton.mp held
      subst res
      have root : k = key := reservedKey.symm
      subst k
      exact noWait 3 ask rfl rfl rfl
  intro candidate
  cases choice
  case keeps =>
    change (NativeChoice.State.capture _ _ (unattended merge).fleet).candidate k since at candidate
    rcases candidate with ⟨_, idle⟩ | ⟨ready, _, _, _⟩
    · exact noIdle idle
    · exact noIdle ready.1
  case dropsSlot =>
    change (NativeChoice.State.capture _ _ (releasedWaitSlot merge).fleet).candidate k since at candidate
    rcases candidate with ⟨_, idle⟩ | ⟨ready, _, _, _⟩
    · exact noIdle idle
    · exact noIdle ready.1
  case forcesReplacement =>
    change (NativeChoice.State.capture _ _ (replacementRunning merge).fleet).candidate k since at candidate
    rcases candidate with ⟨_, idle⟩ | ⟨ready, _, _, _⟩
    · exact noIdle idle
    · exact noIdle ready.1

theorem completedWaitCarry (choice : UnansweredChoice) (merge : OpaqueMerge.State) :
    (completedWaitPrefix choice merge).ReleaseCarry := by
  intro n bound episode active _
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals first | omega | (cases choice <;> cases active)

#print axioms completedWaitNoChoice
#print axioms completedWaitCarry

def answeredProfile (bad : Bool) : LaunchProfile := if bad then .droppedWake else .original

private def afterAnsweredWake (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  if bad then wakeStutter merge else woke merge

def answeredPrefix (merge : OpaqueMerge.State) (bad : Bool) : FairContinuation.Prefix (answeredProfile bad).rules 15 where
  state n := if n ≤ 14 then waitState merge n else afterAnsweredWake merge bad
  sender _ := {}
  owner := waitOwner
  event := waitEvent
  senderEvent _ := none
  valid n within := by
    by_cases early : n < 14
    · simpa only [show n ≤ 14 by omega, show n + 1 ≤ 14 by omega, ite_true]
        using waitSharedStep merge (answeredProfile bad) n early
    · have last : n = 14 := by omega
      subst n
      cases bad
      · exact ⟨(nativeWakeFork merge).1, rfl, Or.inr (Or.inl trivial)⟩
      · exact ⟨(nativeWakeFork merge).2.1, rfl, Or.inr (Or.inl trivial)⟩

theorem answeredCut (merge : OpaqueMerge.State) (bad : Bool) :
    CurrentWait ((answeredPrefix merge bad).state 14) key 3 ∧
    (fleet ((answeredPrefix merge bad).state 14)).hasAdmittedSlot key ∧
    (world ((answeredPrefix merge bad).state 14)).dispatch.personAnswers 3 = some () ∧
    ¬ LiveOrReplacing (world ((answeredPrefix merge bad).state 14)) key := by
  have original := (nativeRegisteredWait merge).2.2.2.2.2
  exact ⟨original.1, original.2.1, rfl, noWaitingArchitect merge⟩

theorem answeredForkOutcome (merge : OpaqueMerge.State) :
    (world ((answeredPrefix merge false).state 15)).daemon.personWaits 0 = none ∧
    (fleet ((answeredPrefix merge false).state 15)).hasAdmittedSlot key ∧
    (world ((answeredPrefix merge true).state 15)).daemon.personWaits 0 = some 3 :=
  (nativeWakeFork merge).2.2

theorem answeredPrefixMatched (merge : OpaqueMerge.State) :
    (∀ n ≤ 14, (answeredPrefix merge false).state n = (answeredPrefix merge true).state n ∧
      (answeredPrefix merge false).sender n = (answeredPrefix merge true).sender n) ∧
    (∀ n < 14, (answeredPrefix merge false).owner n = (answeredPrefix merge true).owner n ∧
      (answeredPrefix merge false).event n = (answeredPrefix merge true).event n ∧
      (answeredPrefix merge false).senderEvent n = (answeredPrefix merge true).senderEvent n) := by
  constructor
  · intro n early
    simp [answeredPrefix, early]
  · intro _ _
    exact ⟨rfl, rfl, rfl⟩

#print axioms answeredPrefix
#print axioms answeredCut
#print axioms answeredForkOutcome
#print axioms answeredPrefixMatched

def answeredRelaunchId (bad : Bool) : SessionId := if bad then 5 else 4

def answeredRelaunch (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  architectPendingFrom (afterAnsweredWake merge bad) (answeredRelaunchId bad)

theorem answeredRelaunchStep (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (answeredProfile bad).rules (afterAnsweredWake merge bad) .daemon
      (.fleet (.start key (answeredRelaunchId bad))) (answeredRelaunch merge bad) := by
  let s := afterAnsweredWake merge bad
  let id := answeredRelaunchId bad
  let t := answeredRelaunch merge bad
  have unblocked : ¬ (world s).openPersonWait key := by
    rintro ⟨askId, payload, accepted, _, _, unanswered⟩
    cases bad
    · cases accepted
    · have same : 3 = askId := Option.some.inj accepted
      subst askId
      cases unanswered
  have absent : (world s).daemon.attempts id = none := by cases bad <;> rfl
  have noIncumbent : ¬ LiveOrReplacing (world s) key := by
    cases bad <;> exact noWaitingArchitect merge
  have slot : (fleet s).hasAdmittedSlot key := by cases bad <;> exact openSlot merge
  have nowReady : ((s.fleet.fleet.engine.retries key).getD {}).nextAt ≤ s.fleet.now := by
    cases bad <;> exact Nat.zero_le _
  have ready : TimedFleet.Step s.fleet .daemon (.start key id) t.fleet := by
    refine .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ key id row 0 ?_ rfl (Or.inl rfl)
      (by cases bad <;> exact List.mem_cons_self ..) absent unblocked
      (by cases bad <;> (change 0 ≤ 0; exact Nat.le_refl _))) trivial
      ⟨⟨0, by cases bad <;> rfl⟩, slot⟩) nowReady noIncumbent ?_ ?_
    all_goals cases bad <;> rfl
  have drain : (answeredProfile bad).rules.permitsDrainFleet s (.start key id) t.fleet := by
    rw [Rules.permitsDrainFleet, show s.native.limits = some {} by cases bad <;> rfl,
      show (answeredProfile bad).rules.mode = .original by cases bad <;> rfl]
    change s.native.drain.permitsFleet s.fleet (.start key id) t.fleet .original
    refine ⟨fun _ issue stored => ⟨issue, stored, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, target⟩ stamp queued
      cases kind <;> try cases queued
      have selected : (decide (id = target ∧ key.issue = i ∧ s.fleet.starts target = none) &&
          (t.fleet.starts target).any (fun ticket => decide (ticket.key = key))) = true := by
        change (if decide (id = target ∧ key.issue = i ∧ s.fleet.starts target = none) &&
          (t.fleet.starts target).any (fun ticket => decide (ticket.key = key)) then _ else none) = some stamp at queued
        split at queued
        · assumption
        · cases queued
      have ⟨sameId, sameIssue, _⟩ := of_decide_eq_true (Bool.and_eq_true_iff.mp selected).1
      subst target
      change 0 = i at sameIssue
      subst i
      cases bad <;> cases Option.some.inj queued <;>
        exact ⟨rfl, rfl, row, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
    · rintro _ ⟨kind, _⟩ absent
      cases kind <;> cases absent
  have permits : (answeredProfile bad).rules.permitsNativeFleet s (.start key id) t.fleet := by
    cases bad <;> exact ⟨trivial, trivial, Rules.permitsEpochZero _ _ _ rfl,
      Or.inl ⟨row, rfl, rfl, rfl, rfl, rfl⟩, fun _ _ _ known => by cases known⟩
  exact .fleet s (.native ready) (by intro _ missing; cases bad <;> cases missing)
    (by cases bad <;> rfl) trivial (Or.inl (by cases bad <;> rfl)) permits drain

#print axioms answeredRelaunchStep

def answeredRelaunchSent (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  architectSentFrom (answeredRelaunch merge bad) (answeredRelaunchId bad)

theorem answeredRelaunchSendStep (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (answeredProfile bad).rules (answeredRelaunch merge bad) .daemon
      (.fleet (.send (answeredRelaunchId bad))) (answeredRelaunchSent merge bad) := by
  let s := answeredRelaunch merge bad
  let id := answeredRelaunchId bad
  let t := answeredRelaunchSent merge bad
  have pending : s.fleet.pending id replacementTicket := by cases bad <;> exact ⟨rfl, rfl, rfl⟩
  have send : TimedFleet.Step s.fleet .daemon (.send id) t.fleet :=
    .send _ _ replacementTicket _ pending (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ id replacementPending row (by cases bad <;> rfl) rfl (by cases bad <;> rfl)
        (by cases bad <;> rfl)) rfl) trivial ⟨0, by cases bad <;> rfl⟩)
  have drain : (answeredProfile bad).rules.permitsDrainFleet s (.send id) t.fleet := by
    rw [Rules.permitsDrainFleet, show s.native.limits = some {} by cases bad <;> rfl,
      show (answeredProfile bad).rules.mode = .original by cases bad <;> rfl]
    change s.native.drain.permitsFleet s.fleet (.send id) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, by cases bad <;> rfl, by cases bad <;> rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, target⟩ stamp queued
      cases kind <;> try cases queued
      by_cases atId : target = id
      · subst target
        by_cases atIssue : i = 0
        · subst i
          cases bad <;> cases Option.some.inj queued <;>
            exact ⟨rfl, rfl, row, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
        · have prior : (NativeDrain.world s.fleet).daemon.attempts id = some replacementPending := by cases bad <;> rfl
          cases saved : (s.native.drain.rows i).effects (.start, id) with
          | none => simp [NativeDrain.captureQueue, prior, saved] at queued
          | some _ => simp [NativeDrain.captureQueue, prior, saved, replacementPending, key, Ne.symm atIssue] at queued
      · simp [NativeDrain.captureQueue, atId] at queued
    · rintro i ⟨kind, target⟩ taken
      cases kind <;> try cases taken
      have atId : target = id := by
        by_cases same : target = id
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at taken
      subst target
      have atIssue : i = 0 := by
        cases bad <;> change decide (0 = i ∧ some key = some key) = true at taken
        all_goals exact (of_decide_eq_true taken).1.symm
      subst i
      refine ⟨?_, fun _ => by cases bad <;> rfl⟩
      intro effect stored
      cases bad <;> cases Option.some.inj stored <;>
        exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
  have native : (answeredProfile bad).rules.permitsNativeFleet s (.send id) t.fleet := by
    cases bad <;> refine ⟨trivial, trivial, fun attempt found => ?_⟩
    all_goals cases Option.some.inj found
    all_goals exact ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Rules.permitsEpochZero _ _ _ rfl⟩
  exact .fleet s (.native send) (by intro _ impossible; cases bad <;> cases impossible)
    (by cases bad <;> rfl) (Or.inl (by cases bad <;> rfl)) (Or.inl (by cases bad <;> rfl)) native drain

private def answeredRelaunchBuffered (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := answeredRelaunchSent merge bad
  { s with native := s.native.ingest s.fleet.now (.ready (answeredRelaunchId bad)) }

def answeredArchitectRunning (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := answeredRelaunchBuffered merge bad
  let id := answeredRelaunchId bad
  let next := NativeTiming.acceptReady s.fleet id replacementTicket (architectRuntime s id)
  { s with fleet := next, native := { s.native.captureFleet s.fleet (.connected id) next with pendingInput := none } }

theorem answeredRelaunchReadySteps (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (answeredProfile bad).rules (answeredRelaunchSent merge bad) .daemon
      (.ingress (.ready (answeredRelaunchId bad))) (answeredRelaunchBuffered merge bad) ∧
    RuleRunner.Step (answeredProfile bad).rules (answeredRelaunchBuffered merge bad) .daemon
      (.acceptReady (answeredRelaunchId bad)) (answeredArchitectRunning merge bad) ∧
    (world (answeredArchitectRunning merge bad)).currentArchitect key (answeredRelaunchId bad) := by
  let s := answeredRelaunchBuffered merge bad
  let id := answeredRelaunchId bad
  let t := answeredArchitectRunning merge bad
  have received : Move (world s) .daemon (.receiveRunning id) (architectRuntime s id) :=
    .receiveRunning _ id replacementPending row (by cases bad <;> rfl) rfl
      (by cases bad <;> rfl) (by cases bad <;> rfl) (by cases bad <;> rfl)
  have drain : (answeredProfile bad).rules.permitsDrainFleet s (.connected id) t.fleet := by
    rw [Rules.permitsDrainFleet, show s.native.limits = some {} by cases bad <;> rfl,
      show (answeredProfile bad).rules.mode = .original by cases bad <;> rfl]
    change s.native.drain.permitsFleet s.fleet (.connected id) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, by cases bad <;> rfl, by cases bad <;> rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ absent
      cases kind <;> cases absent
    · rintro i ⟨kind, target⟩ taken
      cases kind <;> try cases taken
      have atId : target = id := by
        by_cases same : target = id
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at taken
      subst target
      have atIssue : i = 0 := by
        cases bad <;> change decide (0 = i ∧ some ({ replacementPending with phase := .running }) =
          some ({ replacementPending with phase := .running })) = true at taken
        all_goals simpa [eq_comm] using taken
      subst i
      refine ⟨?_, fun _ => by cases bad <;> rfl⟩
      intro effect stored
      cases bad <;> cases Option.some.inj stored <;>
        exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
  refine ⟨.ingress _ _ (by cases bad <;> rfl), ?_, ?_⟩
  · refine .acceptReady _ id replacementTicket (architectRuntime s id) (by cases bad <;> rfl)
      (by cases bad <;> exact ⟨rfl, rfl, rfl⟩) (by cases bad <;> rfl) ?_
      (by cases bad <;> (change 0 < 1; decide)) received (by intro _ missing; cases bad <;> cases missing) drain
    cases bad <;> exact ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Or.inr (Rules.permitsEpochZero _ _ _ rfl)⟩
  · cases bad <;> exact ⟨rfl, rfl⟩

#print axioms answeredRelaunchSendStep
#print axioms answeredRelaunchReadySteps

def answeredDutyTaken (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := answeredArchitectRunning merge bad
  let actor := answeredRelaunchId bad
  let duties := { s.native.duties with reads := put s.native.duties.reads (.work 7, actor) (some key) }
  { s with native := s.native.captureDutyInput duties s.native.finalization (.work 7) actor s.fleet.now }

private def answeredOwed : OwedRecord := ⟨key, 0, 1⟩

theorem answeredDutyTakeStep (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (answeredProfile bad).rules (answeredArchitectRunning merge bad) .daemon
      (.dutyInput (.work 7) (answeredRelaunchId bad)) (answeredDutyTaken merge bad) := by
  let s := answeredArchitectRunning merge bad
  let t := answeredDutyTaken merge bad
  let actor := answeredRelaunchId bad
  have delivered : NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon
      (.delivery (.work 7) actor) t.native.duties t.fleet t.native.finalization :=
    .delivery _ _ _ _ _ key ⟨answeredOwed, by cases bad <;> rfl, rfl, by cases bad <;> rfl⟩
      ⟨row, by cases bad <;> rfl, rfl, Or.inl rfl⟩
      (answeredRelaunchReadySteps merge bad).2.2 ⟨by cases bad <;> rfl, trivial⟩
  have reader : s.nativeDutyReader key (.work 7) actor := by
    cases bad <;> exact Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩
  exact .dutyInput _ (.deliver delivered) (by intro _ impossible; cases bad <;> cases impossible)
    (s.intakeOfReader _ _ _ reader)

private def answeredRequest : V3.RequestKey := ⟨0, 0⟩
private def answeredWork : V3.WorkRequest := ⟨0, 6⟩
private def answeredDecision (bad : Bool) : AuthoredDecision :=
  ⟨0, answeredRelaunchId bad, key, 0, answeredRequest, answeredWork⟩

def answeredDecisionAuthored (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := answeredDutyTaken merge bad
  let w := world s
  update s (.workDecided 7) { w with agents := {
    w.agents with decisions := put w.agents.decisions 7 (some (answeredDecision bad)) } }

theorem answeredDecisionStep (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (answeredProfile bad).rules (answeredDutyTaken merge bad) .agent
      (.fleet (e (.workDecided 7))) (answeredDecisionAuthored merge bad) := by
  let s := answeredDutyTaken merge bad
  let t := answeredDecisionAuthored merge bad
  let act : Fleet.Action := .engine (.engine (.workDecided 7))
  have auth : (world s).decisionMayCommit (answeredDecision bad) row :=
    ⟨rfl, rfl, rfl, rfl, (answeredRelaunchReadySteps merge bad).2.2⟩
  have core : Move (world s) .agent (.workDecided 7) (world t) :=
    .decideWork _ 7 answeredOwed row (answeredDecision bad)
      (by cases bad <;> rfl) (by cases bad <;> rfl) (by cases bad <;> rfl) auth (by cases bad <;> rfl)
  have fstep : Fleet.Step s.fleet.fleet .agent act t.fleet.fleet :=
    .engine _ _ _ _ (.engine _ _ _ _ core rfl) trivial trivial
  have guard : (answeredProfile bad).rules.permitsDrainFleet s (.base act) t.fleet := by
    rw [Rules.permitsDrainFleet, show s.native.limits = some {} by cases bad <;> rfl,
      show (answeredProfile bad).rules.mode = .original by cases bad <;> rfl]
    change s.native.drain.permitsFleet s.fleet (.base act) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ stamp captured
      cases kind <;> try cases captured
      have authoredHere : (decide (7 = id ∧ (world s).agents.decisions id = none) &&
          ((world t).agents.decisions id).any (fun d => decide (d.key.issue = i))) = true := by
        change (if (decide (7 = id ∧ (world s).agents.decisions id = none) &&
          ((world t).agents.decisions id).any (fun d => decide (d.key.issue = i))) then _ else none) =
          some stamp at captured
        split at captured
        · assumption
        · cases captured
      have numbered : 7 = id := by
        by_cases same : 7 = id
        · exact same
        · simp [same] at authoredHere
      subst id
      have here : i = 0 := by
        cases bad <;> change decide (0 = i) = true at authoredHere
        all_goals exact (of_decide_eq_true authoredHere).symm
      subst i
      cases bad <;> cases Option.some.inj captured <;>
        exact ⟨rfl, rfl, row, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ fstep trivial trivial))
    (by intro _ impossible; cases bad <;> cases impossible) (by cases bad <;> rfl)
    trivial (Or.inl (by cases bad <;> rfl)) (by cases bad <;> exact ⟨trivial, trivial⟩) guard

#print axioms answeredDutyTakeStep
#print axioms answeredDecisionStep

private def answeredCommitDuty (bad : Bool) : DispatchDuty := .commit 7 (answeredDecision bad)

def answeredDecisionQueued (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := answeredDecisionAuthored merge bad
  let f := fleet s
  let act := Fleet.Action.work (.enqueue 8 (answeredCommitDuty bad))
  let next := s.fleet.afterBase act (f.applyWork
    { f.work with requests := put f.work.requests 8 (some (answeredCommitDuty bad)) })
  { s with fleet := next, native := s.native.captureFleet s.fleet (.base act) next }

theorem answeredDecisionQueueStep (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (answeredProfile bad).rules (answeredDecisionAuthored merge bad) .daemon
      (.fleet (.base (.work (.enqueue 8 (answeredCommitDuty bad))))) (answeredDecisionQueued merge bad) := by
  let s := answeredDecisionAuthored merge bad
  let t := answeredDecisionQueued merge bad
  let act : Fleet.Action := .work (.enqueue 8 (answeredCommitDuty bad))
  have ready : (answeredCommitDuty bad).effect.ready (world s) := by
    cases bad <;>
      exact ⟨answeredOwed, row, put (fun _ => none) answeredRequest (some answeredWork), rfl, rfl, rfl, rfl,
        ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ known => by cases known⟩, rfl, rfl⟩
  have moves : Fleet.Step s.fleet.fleet .daemon act t.fleet.fleet :=
    .work _ _ _ _ (.enqueue _ 8 (answeredCommitDuty bad) ready (by cases bad <;> rfl) (by cases bad <;> rfl)
      (by intro _ existsRequest; cases bad <;> cases existsRequest)) trivial
  have drain : (answeredProfile bad).rules.permitsDrainFleet s (.base act) t.fleet := by
    rw [Rules.permitsDrainFleet, show s.native.limits = some {} by cases bad <;> rfl,
      show (answeredProfile bad).rules.mode = .original by cases bad <;> rfl]
    change s.native.drain.permitsFleet s.fleet (.base act) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ moves trivial trivial))
    (by intro _ impossible; cases bad <;> cases impossible) (by cases bad <;> rfl)
    trivial (Or.inl (by cases bad <;> rfl)) (by cases bad <;> exact ⟨trivial, trivial⟩) drain

def answeredDecisionCommitted (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := answeredDecisionQueued merge bad
  let f := fleet s
  let w := world s
  let updated := put (w.dispatch.work 0) answeredRequest (some answeredWork)
  let next := { w with dispatch := { w.dispatch with
    work := fun i => if i = 0 then updated else w.dispatch.work i
    decided := put w.dispatch.decided 7 (some answeredWork) } }
  let act := Fleet.Action.work (.answer 8)
  let timed := s.fleet.afterBase act (f.applyWork
    { f.work with engine := { f.engine with world := next }, replies := put f.work.replies 8 (some .committed) })
  { s with fleet := timed, native := s.native.captureFleet s.fleet (.base act) timed }

theorem answeredDecisionCommitStep (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (answeredProfile bad).rules (answeredDecisionQueued merge bad) .dispatch
      (.fleet (.base (.work (.answer 8)))) (answeredDecisionCommitted merge bad) := by
  let s := answeredDecisionQueued merge bad
  let t := answeredDecisionCommitted merge bad
  let act : Fleet.Action := .work (.answer 8)
  let updated : V3.WorkRecord := put ((world s).dispatch.work 0) answeredRequest (some answeredWork)
  have core : Move (world s) .dispatch (.workCommitted 7 (answeredDecision bad)) (world t) := by
    cases bad <;> exact .commitWork _ 7 _ answeredOwed row updated rfl rfl rfl rfl
      ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ known => by cases known⟩ rfl rfl
  have moves : Fleet.Step s.fleet.fleet .dispatch act t.fleet.fleet :=
    .work _ _ _ _ (.execute _ 8 (answeredCommitDuty bad) _ (by cases bad <;> rfl) (by cases bad <;> rfl) core) trivial
  have drain : (answeredProfile bad).rules.permitsDrainFleet s (.base act) t.fleet := by
    rw [Rules.permitsDrainFleet, show s.native.limits = some {} by cases bad <;> rfl,
      show (answeredProfile bad).rules.mode = .original by cases bad <;> rfl]
    change s.native.drain.permitsFleet s.fleet (.base act) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ taken
      cases kind <;> try cases taken
      by_cases numbered : id = 7
      · subst id
        have here : i = 0 := by
          change decide (7 = 7 ∧ 0 = i ∧ (world s).agents.decisions 7 = some (answeredDecision bad) ∧
            (world s).dispatch.decided 7 = none ∧ (world t).dispatch.decided 7 = some answeredWork) = true at taken
          exact (of_decide_eq_true taken).2.1.symm
        subst i
        refine ⟨?_, fun _ => by cases bad <;> rfl⟩
        intro stamp recorded
        cases bad <;> cases Option.some.inj recorded <;>
          exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩,
            rfl, rfl, trivial⟩
      · have request : s.fleet.fleet.workRequests 8 = some (answeredCommitDuty bad) := by cases bad <;> rfl
        simp [NativeDrain.captureCommit, act, request, answeredCommitDuty, Ne.symm numbered] at taken
  exact .fleet s (.native (.base _ _ _ _ moves trivial trivial))
    (by intro _ impossible; cases bad <;> cases impossible) (by cases bad <;> rfl)
    trivial (Or.inl (by cases bad <;> rfl)) (by cases bad <;> exact ⟨trivial, trivial⟩) drain

#print axioms answeredDecisionQueueStep
#print axioms answeredDecisionCommitStep

private def answeredServiceState (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  match n with
  | 0 => afterAnsweredWake merge bad
  | 1 => answeredRelaunch merge bad
  | 2 => answeredRelaunchSent merge bad
  | 3 => answeredRelaunchBuffered merge bad
  | 4 => answeredArchitectRunning merge bad
  | 5 => answeredDutyTaken merge bad
  | 6 => answeredDecisionAuthored merge bad
  | 7 => answeredDecisionQueued merge bad
  | _ => answeredDecisionCommitted merge bad

private def answeredServiceEvent (bad : Bool) (n : Nat) : RuleRunner.Event :=
  let actor := answeredRelaunchId bad
  match n with
  | 0 => .fleet (.start key actor)
  | 1 => .fleet (.send actor)
  | 2 => .ingress (.ready actor)
  | 3 => .acceptReady actor
  | 4 => .dutyInput (.work 7) actor
  | 5 => .fleet (e (.workDecided 7))
  | 6 => .fleet (.base (.work (.enqueue 8 (answeredCommitDuty bad))))
  | _ => .fleet (.base (.work (.answer 8)))

private def answeredServiceOwner (n : Nat) : Part :=
  match n with
  | 5 => .agent
  | 7 => .dispatch
  | _ => .daemon

private theorem answeredServiceEdge (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (early : n < 8) :
    ComposedStep (answeredProfile bad).rules (answeredServiceState merge bad n) {} (answeredServiceOwner n)
      (answeredServiceEvent bad n) none (answeredServiceState merge bad (n + 1)) {} := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  · exact ⟨answeredRelaunchStep merge bad, rfl, waitPrefixUrgency _ (by cases bad <;> rfl)⟩
  · exact ⟨answeredRelaunchSendStep merge bad, rfl, waitPrefixUrgency _ (by cases bad <;> rfl)⟩
  · exact ⟨(answeredRelaunchReadySteps merge bad).1, rfl, waitPrefixUrgency _ (by cases bad <;> rfl)⟩
  · cases bad <;> exact ⟨(answeredRelaunchReadySteps merge _).2.1, rfl,
      Or.inr (Or.inr ⟨.ready _, rfl, Or.inl rfl⟩)⟩
  · exact ⟨answeredDutyTakeStep merge bad, rfl, waitPrefixUrgency _ (by cases bad <;> rfl)⟩
  · exact ⟨answeredDecisionStep merge bad, rfl, waitPrefixUrgency _ (by cases bad <;> rfl)⟩
  · exact ⟨answeredDecisionQueueStep merge bad, rfl, waitPrefixUrgency _ (by cases bad <;> rfl)⟩
  · exact ⟨answeredDecisionCommitStep merge bad, rfl, waitPrefixUrgency _ (by cases bad <;> rfl)⟩
  · omega

def servicedAnswerPrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (answeredProfile bad).rules 23 where
  state n := if n < 15 then (answeredPrefix merge bad).state n else answeredServiceState merge bad (n - 15)
  sender _ := {}
  owner n := if n < 15 then waitOwner n else answeredServiceOwner (n - 15)
  event n := if n < 15 then waitEvent n else answeredServiceEvent bad (n - 15)
  senderEvent _ := none
  valid n within := by
    by_cases early : n < 15
    · have lastState : (if n + 1 < 15 then (answeredPrefix merge bad).state (n + 1)
          else answeredServiceState merge bad (n + 1 - 15)) = (answeredPrefix merge bad).state (n + 1) := by
        by_cases last : n + 1 = 15
        · rw [last] <;> rfl
        · simp only [show n + 1 < 15 by omega, ite_true]
      rw [lastState]
      simpa only [early, ite_true, answeredPrefix] using (answeredPrefix merge bad).valid n early
    · simpa only [early, show ¬ n + 1 < 15 by omega, ite_false, show n + 1 - 15 = n - 15 + 1 by omega]
        using answeredServiceEdge merge bad (n - 15) (by omega)

#print axioms servicedAnswerPrefix

private def settledAnswerState (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  if n < 23 then (servicedAnswerPrefix merge bad).state n else answeredDecisionCommitted merge bad

def settledAnswerPrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (answeredProfile bad).rules 26 where
  state := settledAnswerState merge bad
  sender n := settleOne {} (.grant 3) waitGrantReply (n - 23)
  owner n := if n < 23 then (servicedAnswerPrefix merge bad).owner n else settleOnePart (.grant 3) (n - 23)
  event n := if n < 23 then (servicedAnswerPrefix merge bad).event n else settleOneEvent (.grant 3) (n - 23)
  senderEvent n := if n < 23 then none else settleOneTag (.grant 3) (n - 23)
  valid n within := by
    by_cases early : n < 23
    · have successor : settledAnswerState merge bad (n + 1) = (servicedAnswerPrefix merge bad).state (n + 1) := by
        by_cases last : n + 1 = 23
        · rw [last] <;> rfl
        · simp only [settledAnswerState, show n + 1 < 23 by omega, ite_true]
      rw [successor]
      simpa only [servicedAnswerPrefix, settledAnswerState, early, ite_true,
        show n - 23 = 0 by omega, show n + 1 - 23 = 0 by omega, settleOne]
        using (servicedAnswerPrefix merge bad).valid n early
    · let s := answeredDecisionCommitted merge bad
      have recorded : RequestRecorded s (.grant 3) := by
        intro absent
        cases bad <;> cases absent
      have durable : DurableReply s (.grant 3) = some waitGrantReply := by cases bad <;> rfl
      have actual := settleOneEdge (answeredProfile bad).rules s {} (.grant 3) waitGrantReply
        (by cases bad <;> rfl) (by intro _ impossible; cases impossible)
        recorded durable rfl rfl rfl (n - 23) (by omega)
      simpa only [settledAnswerState, early, show ¬ n + 1 < 23 by omega, ite_false,
        show n + 1 - 23 = n - 23 + 1 by omega] using actual

#print axioms settledAnswerPrefix

end Engine.V7.Contracts.Proofs.R12a.PersonWaitTape
