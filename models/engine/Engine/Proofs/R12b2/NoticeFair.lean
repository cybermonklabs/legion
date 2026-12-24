import Engine.Proofs.R12b2.Notice
import Engine.Proofs.FairContinuation.All
import Engine.Proofs.Ownership.Release
import Engine.Proofs.R12b2.WorkStop
import Engine.Proofs.R12b2.EmptyFleetServices
import Engine.Proofs.R12b2.ModeDutyFrame
import Engine.Proofs.R12b2.R9BOriginal

namespace Engine.V7.Contracts.Proofs.R12b2

open Engine.V6 FairContinuation Engine.V7.Proofs.R12b2

abbrev WrongRecipient : Rules := { fleet := .sendsIssueNoticeToController }

def noticeGoodPrefix (merge : OpaqueMerge.State) : Prefix Original 8 where
  state := noticeState false merge
  sender := fun _ => {}
  owner := noticeOwner
  event := noticeEvent
  senderEvent := fun _ => none
  valid n inside := (noticePrefix merge n (by omega)).1

def noticeBadPrefix (merge : OpaqueMerge.State) : Prefix WrongRecipient 8 where
  state := noticeState true merge
  sender := fun _ => {}
  owner := noticeOwner
  event := noticeEvent
  senderEvent := fun _ => none
  valid n inside := (noticePrefix merge n (by omega)).2

private theorem unchangedRelease (merge : OpaqueMerge.State) (fault : Bool) (n : Nat) (inside : n < 8) :
    (fleet (noticeState fault merge n)).release = .ready 0 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega

private theorem goodCarry (merge : OpaqueMerge.State) : (noticeGoodPrefix merge).ReleaseCarry := by
  intro n inside ep active _
  change (fleet (noticeState false merge n)).release = .active ep at active
  rw [unchangedRelease merge false n inside] at active
  cases active

private theorem badCarry (merge : OpaqueMerge.State) : (noticeBadPrefix merge).ReleaseCarry := by
  intro n inside ep active _
  change (fleet (noticeState true merge n)).release = .active ep at active
  rw [unchangedRelease merge true n inside] at active
  cases active

/-- One common continuation schedule, not two independently chosen fair runs.
The policy supplying this splice still has to cover every live service at the
concrete notice cuts, and the actual schedule inputs still have to be fitted. -/
theorem noticePairFromPolicy {Node Label : Type} (merge : OpaqueMerge.State)
    (good : Policy Original Node Label) (bad : Policy WrongRecipient Node Label)
    (schedule : bad.scheduler = good.scheduler) (initial : Node)
    (leftState : (good.view initial).state = noticeState false merge 8)
    (rightState : (bad.view initial).state = noticeState true merge 8)
    (leftSender : (good.view initial).sender = {}) (rightSender : (bad.view initial).sender = {}) :
    ∃ (a : Runner Original) (b : Runner WrongRecipient),
      Temporal a ∧ Temporal b ∧ a.originalUntil = 0 ∧ b.originalUntil = 0 ∧
      (∀ n ≤ 8, a.state n = noticeState false merge n ∧ b.state n = noticeState true merge n) ∧
      (∀ n ≤ 8, a.sender n = b.sender n) ∧
      (∀ n < 8, a.owner n = b.owner n ∧ a.event n = noticeEvent n ∧ b.event n = noticeEvent n ∧
        a.senderEvent n = b.senderEvent n) ∧
      ∀ i j, ∃ duty,
        ParentDue (a.state 7) (project a i) duty ∧ ParentDue (b.state 7) (project b j) duty ∧
        NoticeAt a 7 duty .agent (some duty.parent.issue) ∧ NoticeAt b 7 duty .controller none ∧
        RouteNotice a ∧ ¬ (r9B b (project b j) ∧ RouteNotice b) := by
  obtain ⟨ta, tb, states, actions, first, fa, fb, fairA, fairB⟩ := good.pairedFairRun bad schedule initial
  have aState := (fa.2 0).1.trans ((congrArg (fun s => (good.view s).state) first).trans leftState)
  have bState := (fb.2 0).1.trans ((congrArg (fun s => (bad.view s).state) first).trans rightState)
  have aSender := (fa.2 0).2.1.trans ((congrArg (fun s => (good.view s).sender) first).trans leftSender)
  have bSender := (fb.2 0).2.1.trans ((congrArg (fun s => (bad.view s).sender) first).trans rightSender)
  let pa := noticeGoodPrefix merge
  let pb := noticeBadPrefix merge
  let a := pa.join ta fa.1 aState aSender
  let b := pb.join tb fb.1 bState bSender
  have keepA := pa.joinBefore ta fa.1 aState aSender
  have keepB := pb.joinBefore tb fb.1 bState bSender
  refine ⟨a, b, pa.temporalJoin ta fa.1 aState aSender (goodCarry merge) fairA,
    pb.temporalJoin tb fb.1 bState bSender (badCarry merge) fairB, rfl, rfl, ?_, ?_, ?_, ?_⟩
  · exact fun n early => ⟨(keepA.1 n early).1, (keepB.1 n early).1⟩
  · exact fun n early => (keepA.1 n early).2.trans (keepB.1 n early).2.symm
  · intro n early
    obtain ⟨ownerA, eventA, inputA⟩ := keepA.2 n early
    obtain ⟨ownerB, eventB, inputB⟩ := keepB.2 n early
    exact ⟨ownerA.trans ownerB.symm, eventA, eventB, inputA.trans inputB.symm⟩
  · intro i j
    obtain ⟨duty, dueA, dueB, routeA, routeB, fails⟩ := noticeForkRefutesRoute merge a b i j
      (fun n early => (keepA.1 n early).1) (fun n early => (keepB.1 n early).1)
      (keepA.2 7 (by decide)).2.1 (keepB.2 7 (by decide)).2.1
    exact ⟨duty, dueA, dueB, routeA, routeB, Ownership.routeNotice a, fails⟩

/-- Sample IDs follow actual arrival positions; optional responses may differ
only after the selected notice. -/
theorem matchedNoticeScripts {entries : Nat → Option Input} {good bad : Nat → Bool} {limits : Limits}
    (earlier : ∀ n ≤ 7, good n = bad n)
    (required : ∀ n entry, entries n = some entry → ¬ ResponseInput entry → good n = bad n) :
    MatchedArrivals (sampleScript entries good limits) (sampleScript entries bad limits) 7 true :=
  sampleScriptMatches earlier required

private def noticeExitVariant (fault : Bool) : TimedFleet.Audit.Variant :=
  if fault then .sendsIssueNoticeToController else .original

private def noticeCut (fault : Bool) (merge : OpaqueMerge.State) :
    Prefix { fleet := noticeExitVariant fault } 8 :=
  match fault with
  | false => noticeGoodPrefix merge
  | true => noticeBadPrefix merge

private noncomputable def afterNoticeStop (fault : Bool) (merge : OpaqueMerge.State) :
    Prefix { fleet := noticeExitVariant fault } 12 :=
  WorkStop.appendStop (noticeExitVariant fault) (noticeCut fault merge)
    (by
      cases fault <;>
        exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩)
    (by
      cases fault <;>
        exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
          ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩)

/-- The same person stop closes the parent and its child after either notice;
the common grant and terminal replies use the real sender transport. -/
noncomputable def noticeAfterShutdown (fault : Bool) (merge : OpaqueMerge.State) :
    Prefix { fleet := noticeExitVariant fault } 19 :=
  WorkStop.appendExit (noticeExitVariant fault) (afterNoticeStop fault merge) 21
    (by cases fault <;> exact ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., ⟨_, rfl, rfl⟩⟩)
    (by cases fault <;> exact ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩)
    (by cases fault <;> rfl)

private def overdue : ParentDutyKey := ⟨⟨0, 0⟩, ⟨1, 0⟩, .childOverdue, 0⟩
private def refusalLabel : TimedFleet.Event := .base (.engine (.refuseStaleDuty overdue))

private def refusedNotice (s : RuleRunner.State) : RuleRunner.State :=
  let e := s.fleet.fleet.engine
  let f := s.fleet.afterBase (.engine (.refuseStaleDuty overdue))
    { s.fleet.fleet with engine := { e with refused := put e.refused overdue (some ()) } }
  { s with fleet := f, native := s.native.captureFleet s.fleet refusalLabel f }

private theorem refusalStep (merge : OpaqueMerge.State) :
    let s := (noticeAfterShutdown false merge).state 19
    RuleRunner.Step Original s .dispatch (.fleet refusalLabel) (refusedNotice s) := by
  let s := (noticeAfterShutdown false merge).state 19
  let target := (refusedNotice s).fleet
  have stale : ¬ overdue.current (world s) := by
    rintro ⟨_, parent, _, found, _, epoch, _⟩
    let root : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
    have row : root.withStop ⟨0, 0⟩ (.person 0) = parent := Option.some.inj found
    subst parent
    cases epoch
  have move : TimedFleet.Step s.fleet .dispatch refusalLabel target :=
    .base _ _ _ _ (.engine _ _ _ _ (.refuseStaleDuty _ overdue ⟨1, 2⟩ rfl stale rfl rfl)
      trivial trivial) trivial trivial
  have scope : Original.permitsDrainFleet s refusalLabel target := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet _ (.native move) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ scope

private noncomputable def noticeRefusalPrefix (merge : OpaqueMerge.State) : Prefix Original 20 :=
  let base := noticeAfterShutdown false merge
  appendNative base .dispatch (.fleet refusalLabel) (refusedNotice (base.state 19))
    (refusalStep merge) (Or.inr (Or.inl trivial))

noncomputable def noticeOriginalSettledPrefix (merge : OpaqueMerge.State) : Prefix Original 23 :=
  let stop := noticeRefusalPrefix merge
  WorkStop.appendReceipt .original stop (.parent overdue) .parentRefused (by intro id h; cases h)
    (by intro h; cases h) rfl rfl rfl rfl rfl

private def noticeTickState (s : RuleRunner.State) : RuleRunner.State :=
  let f := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := f, native := s.native.captureFleet s.fleet .tick f }

private theorem noticeTick (fault : Bool) (s : RuleRunner.State) (limits : s.native.limits = some {})
    (gap : s.gap = none) (unattached : s.modeIssue = none) (empty : s.native.pendingInput = none) :
    RuleRunner.Step { fleet := noticeExitVariant fault } s .daemon (.fleet .tick) (noticeTickState s) := by
  have native : ({ fleet := noticeExitVariant fault } : Rules).permitsNativeFleet s .tick (noticeTickState s).fleet := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [limits]
    exact ⟨by unfold RuleRunner.Rules.allowsNormal; rw [empty]; trivial, trivial⟩
  have drain : ({ fleet := noticeExitVariant fault } : Rules).permitsDrainFleet s .tick (noticeTickState s).fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [limits]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet _ (.native (.tick _)) (by intro _ h; rw [unattached] at h; cases h) gap trivial
    (Or.inl rfl) native drain

noncomputable def noticeMutantSettledPrefix (merge : OpaqueMerge.State) : Prefix WrongRecipient 23 :=
  let base := noticeAfterShutdown true merge
  let s := base.state 19
  let s1 := noticeTickState s
  let s2 := noticeTickState s1
  let s3 := noticeTickState s2
  let p20 := appendNative base .daemon (.fleet .tick) s1
    (noticeTick true s rfl rfl rfl rfl) (Or.inr (Or.inl trivial))
  let p21 := appendNative p20 .daemon (.fleet .tick) s2
    (noticeTick true s1 rfl rfl rfl rfl) (Or.inr (Or.inl trivial))
  let p22 := appendNative p21 .daemon (.fleet .tick) s3
    (noticeTick true s2 rfl rfl rfl rfl) (Or.inr (Or.inl trivial))
  appendNative p22 .daemon (.fleet .tick) (noticeTickState s3)
    (noticeTick true s3 rfl rfl rfl rfl) (Or.inr (Or.inl trivial))

private noncomputable def settledNotice (fault : Bool) (merge : OpaqueMerge.State) :
    Prefix { fleet := noticeExitVariant fault } 23 :=
  match fault with
  | false => noticeOriginalSettledPrefix merge
  | true => noticeMutantSettledPrefix merge

private noncomputable def noticeTail (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) : Cut :=
  let p := settledNotice fault merge
  let s := p.state 23
  ⟨{ s with fleet := { s.fleet with now := s.fleet.now + n } }, p.sender 23⟩

private def noticeRoot : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def noticeChild : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def stoppedRoot : Issue := noticeRoot.withStop ⟨0, 0⟩ (.person 0)
private def stoppedChild : Issue := noticeChild.withStop ⟨1, 0⟩ (.person 0)

private theorem noticeIssues (fault : Bool) (merge : OpaqueMerge.State) (n i : Nat) :
    (world (noticeTail fault merge n).state).dispatch.issues i =
      put (put (fun _ => none) 0 (some stoppedRoot)) 1 (some stoppedChild) i := by
  by_cases root : i = 0
  · subst i; cases fault <;> rfl
  · by_cases child : i = 1
    · subst i; cases fault <;> rfl
    · let s := noticeState fault merge 8
      have absent : (world s).dispatch.issues i = none := by
        cases fault <;>
          change put (put (put (fun _ => none) 0 (some noticeChild)) 0 (some noticeRoot))
            1 (some noticeChild) i = none <;> simp [put, root, child]
      have equals : (world (noticeTail fault merge n).state).dispatch.issues =
          ((world s).stopFamily ⟨0, 0⟩ noticeRoot (.person 0)).dispatch.issues := by cases fault <;> rfl
      rw [equals]
      simp [World.stopFamily, put, root, child, absent]

private theorem noticeNoCurrent (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (key : ParentDutyKey) :
    ¬ key.current (world (noticeTail fault merge n).state) := by
  rintro ⟨_, parent, _, found, _, _, _, active, _⟩
  rw [noticeIssues] at found
  unfold put at found
  split at found
  · have same := (Option.some.inj found).symm
    have inactive : ¬ stoppedChild.active := by rintro (h | h | h | h) <;> cases h
    exact inactive (same ▸ active)
  · split at found
    · have same := (Option.some.inj found).symm
      have inactive : ¬ stoppedRoot.active := by rintro (h | h | h | h) <;> cases h
      exact inactive (same ▸ active)
    · cases found

private theorem noticeNoChoice (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (key : EscalationKey) (since : Nat) :
    ¬ (noticeTail fault merge n).state.native.choice.candidate key since := by
  let p := noticeAfterShutdown fault merge
  let before := if fault then p.state 12 else p.state 19
  let after := if fault then WorkStop.freed before else refusedNotice before
  have captured : (noticeTail fault merge n).state.native.choice = before.native.choice.capture before.fleet after.fleet := by
    cases fault <;> rfl
  have free : after.fleet.fleet.occupied = [] := by cases fault <;> rfl
  have notIdle : ¬ NativeChoice.idleScope after.fleet key := by
    rintro ⟨_, ⟨_, held, _⟩, _⟩
    rw [free] at held
    cases held
  rw [captured]
  rintro (⟨_, h⟩ | ⟨ready, _⟩)
  · exact notIdle h
  · exact notIdle ready.1

private theorem noticeMode (fault : Bool) (merge : OpaqueMerge.State) (n i : Nat) :
    let s := (noticeTail fault merge n).state
    let l := s.native.drain.ledger s.fleet i
    l.process ≠ .crashed ∧ ∀ old target, l.phase ≠ .draining old target := by
  dsimp only
  have absent : (noticeTail fault merge n).state.native.drain.control i = none := by cases fault <;> rfl
  unfold NativeDrain.State.ledger
  rw [absent]
  generalize (NativeDrain.world (noticeTail fault merge n).state.fleet).dispatch.issues i = row
  cases row <;> exact ⟨(by intro h; cases h), (by intro _ _ h; cases h)⟩

private theorem noNoticeCandidate (fault : Bool) (merge : OpaqueMerge.State) (n i : Nat) (row : Issue)
    (route : Admission.Route) : ¬ (fleet (noticeTail fault merge n).state).admission.candidate i row route := by
  rintro ⟨⟨found, _, _⟩, status, _⟩
  change (world (noticeTail fault merge n).state).dispatch.issues i = some row at found
  rw [noticeIssues] at found
  unfold put at found
  split at found
  · cases found
    cases route
    · cases status
    · rcases status with h | h | h | h <;> cases h
  · split at found
    · cases found
      cases route
      · cases status
      · rcases status with h | h | h | h <;> cases h
    · cases found

private theorem noticeFleetQuiet (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    NoQueuedNativeWork (noticeTail fault merge n).state := by
  let s := (noticeTail fault merge n).state
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, noticeNoChoice fault merge n, fun i => (noticeMode fault merge n i).1, ?_⟩
  · constructor
    case attemptsEnded => intro id a found; cases fault <;> cases found
    case noCandidate => exact noNoticeCandidate fault merge n
    case noWorkOffer =>
      exact noWorkReadyWithoutSources _ (by intro _; cases fault <;> rfl) (by intro _; cases fault <;> rfl)
    case noOverdue => exact fun key _ _ => noticeNoCurrent fault merge n key
    case noFailedChild => exact fun key _ _ => noticeNoCurrent fault merge n key
    case pendingSettled =>
      intro key duty sent
      refine ⟨?_, noticeNoCurrent fault merge n key⟩
      cases fault
      · by_cases hit : key = overdue
        · subst key; intro blank; cases blank
        · change put (fun _ => none) overdue (some ⟨1, 2⟩) key = some duty at sent
          simp [put, hit] at sent
      · cases sent
    case noRelease => intro r held; cases fault <;> cases held
    case grantsSettled =>
      intro id res sent blank
      by_cases hit : id = 3
      · subst id; cases fault <;> cases blank
      · cases fault <;>
          change put (fun _ => none) 3 (some (⟨3, ⟨0, 0⟩, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation)) id =
            some res at sent <;> simp [put, hit] at sent
    case workSettled => intro id req sent; cases fault <;> cases sent
    case terminalSettled =>
      intro id req sent blank
      by_cases hit : id = 21
      · subst id; cases fault <;> cases blank
      · cases fault <;>
          change put (fun _ => none) 21 (some (.stop ⟨0, 0⟩ (.person 0) 0 3 : TerminalRequest)) id = some req at sent <;>
          simp [put, hit] at sent
    all_goals cases fault <;> intros <;> rfl
  all_goals cases fault <;> first | (intros; rfl) | (intro h; cases h)

private theorem noticeClock (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    ComposedStep { fleet := noticeExitVariant fault } (noticeTail fault merge n).state (noticeTail fault merge n).sender
      .daemon (.fleet .tick) none (noticeTail fault merge (n + 1)).state (noticeTail fault merge (n + 1)).sender := by
  let s := (noticeTail fault merge n).state
  have limits : s.native.limits = some {} := by cases fault <;> rfl
  have empty : s.native.pendingInput = none := by cases fault <;> rfl
  have tick := noticeTick fault s limits (noticeFleetQuiet fault merge n).noGap (by cases fault <;> rfl) empty
  have frame : (noticeTickState s).native = s.native :=
    Engine.V7.Proofs.R12b2.clockNativeFrame s _ limits (by cases fault <;> rfl)
      (fun _ _ found => by cases fault <;> cases found)
  have next : noticeTickState s = (noticeTail fault merge (n + 1)).state := by
    change { s with fleet := (noticeTickState s).fleet, native := (noticeTickState s).native } = _
    rw [frame]
    rfl
  refine ⟨next ▸ tick, rfl, ?_⟩
  cases fault <;> exact Or.inr (Or.inl trivial)

private theorem noticeTransportQuiet (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    (∀ req, (noticeTail fault merge n).sender.offered req = none) ∧
    ∀ req, RuleRunner.RequestRecorded (noticeTail fault merge n).state req →
      (noticeTail fault merge n).sender.reply req ≠ none := by
  constructor
  · intro req
    by_cases grant : req = .grant 3
    · subst req; cases fault <;> rfl
    by_cases terminal : req = .terminal 21
    · subst req; cases fault <;> rfl
    by_cases parent : req = .parent overdue
    · subst req; cases fault <;> rfl
    cases fault
    · change put (put (put (put (put (put (fun _ => none) (.grant 3) (some ())) (.grant 3) none)
        (.terminal 21) (some ())) (.terminal 21) none) (.parent overdue) (some ())) (.parent overdue) none req = none
      simp [put, grant, terminal, parent]
    · change put (put (put (put (fun _ => none) (.grant 3) (some ())) (.grant 3) none)
        (.terminal 21) (some ())) (.terminal 21) none req = none
      simp [put, grant, terminal]
  · intro req sent blank
    cases req with
    | work id => cases fault <;> exact sent rfl
    | grant id =>
      by_cases hit : id = 3
      · subst id; cases fault <;> cases blank
      · cases fault <;> apply sent <;>
          change put (fun _ => none) 3 (some (⟨3, ⟨0, 0⟩, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation)) id = none <;>
          simp [put, hit]
    | terminal id =>
      by_cases hit : id = 21
      · subst id; cases fault <;> cases blank
      · cases fault <;> apply sent <;>
          change put (fun _ => none) 21 (some (.stop ⟨0, 0⟩ (.person 0) 0 3 : TerminalRequest)) id = none <;>
          simp [put, hit]
    | parent key =>
      cases fault
      · by_cases hit : key = overdue
        · subst key; cases blank
        · apply sent
          change put (fun _ => none) overdue (some (⟨1, 2⟩ : ParentDuty)) key = none
          simp [put, hit]
      · exact sent rfl

theorem settledNoticeCuts (fault : Bool) (merge : OpaqueMerge.State) :
    SettledCuts { fleet := noticeExitVariant fault } (noticeTail fault merge) := by
  refine ⟨noticeClock fault merge, fun n => Nat.lt_succ_self _, ?_, ?_, ?_, ?_, ?_⟩
  · intro n part selects need
    let frame := noticeFleetQuiet fault merge n
    have profile : SettledProfile { fleet := noticeExitVariant fault } := by
      cases fault
      · exact ⟨Or.inl rfl, rfl, rfl⟩
      · exact ⟨Or.inr (Or.inr (Or.inr (Or.inr (Or.inl rfl)))), rfl, rfl⟩
    have free : (fleet (noticeTail fault merge n).state).occupied = [] := by cases fault <;> rfl
    exact noNeededNativeWithProfile profile _ frame (noSettledLaunchWithNoSlot profile frame.toNoQueuedFleetWork free)
      (by intro id; cases fault <;> rfl) need _
  · intro n selects need
    exact noScopedHandlerOutsideDrain _ (fun i => (noticeMode fault merge n i).2)
      (by intro _ _ h; cases fault <;> cases h)
      (noRejectionWithoutDecision _ (by intro _; cases fault <;> rfl)) need
  · intro n part action _
    exact noSenderAfterSettlingRequests _ _ (noticeTransportQuiet fault merge n).1
      (noticeTransportQuiet fault merge n).2
  · intro n duty attempt
    apply noOfferingWithoutArchitect
    intro k id current
    cases fault <;> cases current.2
  · intro n ep h
    cases fault <;> cases h

#print axioms settledNoticeCuts

private def noticeContinuedEvent (fault : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 8 then noticeEvent n else
  match n with
  | 8 => .fleet WorkStop.submit
  | 9 => .fleet WorkStop.answer
  | 10 => .ingress (.stopFeed WorkStop.stop)
  | 11 => .applyStop WorkStop.stop
  | 12 => .fleet WorkStop.release
  | 13 => .sender (.offer (.grant 3))
  | 14 => .sender (.arrive (.grant 3))
  | 15 => .sender (.receive (.grant 3))
  | 16 => .sender (.offer (.terminal 21))
  | 17 => .sender (.arrive (.terminal 21))
  | 18 => .sender (.receive (.terminal 21))
  | 19 => if fault then .fleet .tick else .fleet refusalLabel
  | 20 => if fault then .fleet .tick else .sender (.offer (.parent overdue))
  | 21 => if fault then .fleet .tick else .sender (.arrive (.parent overdue))
  | 22 => if fault then .fleet .tick else .sender (.receive (.parent overdue))
  | _ => .fleet .tick

private def noticeContinuedOwner (fault : Bool) (n : Nat) : Part :=
  if n < 8 then noticeOwner n else
  match n with
  | 8 | 17 | 18 => .agent
  | 9 | 13 | 16 => .dispatch
  | 19 | 20 => if fault then .daemon else .dispatch
  | _ => .daemon

private def noticeContinuedSender (fault : Bool) : Nat → Option RuleRunner.SenderAction
  | 13 => some (.offer (.grant 3))
  | 14 => some (.arrive (.grant 3))
  | 15 => some (.receive (.grant 3))
  | 16 => some (.offer (.terminal 21))
  | 17 => some (.arrive (.terminal 21))
  | 18 => some (.receive (.terminal 21))
  | 20 => if fault then none else some (.offer (.parent overdue))
  | 21 => if fault then none else some (.arrive (.parent overdue))
  | 22 => if fault then none else some (.receive (.parent overdue))
  | _ => none

private def noticeEntries : Nat → Option Input
  | 0 => noticeInput.at 0
  | 1 => noticeInput.at 1
  | 4 => noticeInput.at 4
  | 8 => some (.agent WorkStop.submit)
  | 10 => some (.stopFeed WorkStop.stop)
  | 14 => some (.senderAccepted (.grant 3))
  | 17 => some (.senderAccepted (.terminal 21))
  | 21 => some (.senderAccepted (.parent overdue))
  | _ => none

private def noticeTakes (fault : Bool) (n : Nat) : Bool := !(fault && n == 21)
private def noticeScript (fault : Bool) : InputTrace := sampleScript noticeEntries (noticeTakes fault) {}

local macro "split_notice_sample " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest)

private theorem noticeMandatory (fault : Bool) (n : Nat) (entry : Input)
    (listed : noticeEntries n = some entry) (mandatory : ¬ ResponseInput entry) : noticeTakes fault n = true := by
  split_notice_sample n <;> cases fault <;> first | rfl | (cases listed; exact (mandatory trivial).elim)

private theorem noticePrefixLabels (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (early : n < 23) :
    (settledNotice fault merge).event n = noticeContinuedEvent fault n ∧
    (settledNotice fault merge).owner n = noticeContinuedOwner fault n ∧
    (settledNotice fault merge).senderEvent n = noticeContinuedSender fault n := by
  split_notice_sample n <;> cases fault <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

private theorem noticeCausal {rules : Rules} (r : Runner rules) (fault : Bool)
    (events : ∀ n, r.event n = noticeContinuedEvent fault n)
    (owners : ∀ n, r.owner n = noticeContinuedOwner fault n)
    (senders : ∀ n, r.senderEvent n = noticeContinuedSender fault n)
    (configured : (r.state 0).native.limits = some {})
    (stop : NewStop r 9 WorkStop.stop)
    (grant : RuleRunner.DurableReply (r.state 4) (.grant 3) ≠ none)
    (terminal : RuleRunner.DurableReply (r.state 10) (.terminal 21) ≠ none)
    (parent : fault = false → RuleRunner.DurableReply (r.state 20) (.parent overdue) ≠ none) :
    CausalInputs r (noticeScript fault) := by
  have native : NativeInputsFit r (noticeScript fault) := by
    constructor
    · intro n entry found
      rw [events] at found
      split_notice_sample n <;> cases fault <;> cases found <;> rfl
    · intro n entry typed found
      rw [events]
      split_notice_sample n <;> cases fault <;> cases found <;> first | rfl | cases typed
  refine ⟨⟨native, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    sampleScriptDelivers (noticeMandatory fault), sampleScriptListed, sampleScriptOrdered, configured⟩, ?_, ?_, ?_⟩
  · intro n id
    rw [events]
    split_notice_sample n <;> cases fault <;> constructor <;> intro h <;> cases h
  · intro n receipt
    rw [events]
    split_notice_sample n <;> cases fault <;> constructor <;> intro h <;> cases h <;> rfl
  · intro n id seen
    unfold Seen at seen
    rw [events] at seen
    split_notice_sample n <;> cases fault <;> cases seen
  · intro n id seen
    unfold Seen at seen
    rw [events] at seen
    split_notice_sample n <;> cases fault <;> cases seen
  · intro n ep seen
    unfold Seen at seen
    rw [events] at seen
    split_notice_sample n <;> cases fault <;> cases seen
  · intro n ep
    rw [events]
    split_notice_sample n <;> cases fault <;> constructor <;> intro h <;> cases h
  · intro n id lost
    rw [events] at lost
    split_notice_sample n <;> cases fault <;> cases lost
  · intro n disconnected
    rw [events] at disconnected
    split_notice_sample n <;> cases fault <;> cases disconnected
  · intro n e sender owner label
    rw [senders] at sender
    rw [owners] at owner
    rw [events] at label
    split_notice_sample n <;> cases fault <;> try cases sender <;> try cases owner <;> cases label <;> rfl
  · intro n req arrival
    rw [senders] at arrival
    split_notice_sample n <;> cases fault <;> cases arrival <;> rfl
  · intro n req lost
    rw [senders] at lost
    split_notice_sample n <;> cases fault <;> cases lost
  · intro n req silent
    rw [senders] at silent
    split_notice_sample n <;> cases fault <;> cases silent
  · intro n e controller _
    rw [owners] at controller
    split_notice_sample n <;> cases fault <;> cases controller
  · intro n e dispatch seen command
    unfold Seen at seen
    rw [owners] at dispatch
    rw [events] at seen
    split_notice_sample n <;> cases fault <;> try cases dispatch <;> cases seen <;> first | rfl | cases command
  · intro n id inbound
    rw [events] at inbound
    split_notice_sample n <;> cases fault <;> cases inbound
  · intro n receipt inbound
    rw [events] at inbound
    split_notice_sample n <;> cases fault <;> cases inbound <;> exact ⟨9, by decide, stop⟩
  · intro n req arrived
    split_notice_sample n <;> cases fault <;> cases arrived <;>
      first | exact ⟨4, by decide, grant⟩ | exact ⟨10, by decide, terminal⟩ | exact ⟨20, by decide, parent rfl⟩

private theorem noticeBootAndInputs {rules : Rules} (r : Runner rules) (fault : Bool) (merge : OpaqueMerge.State)
    (states : ∀ n ≤ 23, r.state n = (settledNotice fault merge).state n)
    (sender : r.sender 0 = {}) (events : ∀ n, r.event n = noticeContinuedEvent fault n)
    (owners : ∀ n, r.owner n = noticeContinuedOwner fault n)
    (transport : ∀ n, r.senderEvent n = noticeContinuedSender fault n) :
    Boots r ∧ CausalInputs r (noticeScript fault) := by
  have boot : Boots r := by
    unfold Boots
    rw [states 0 (by decide)]
    cases fault <;>
      exact ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), sender, rfl⟩
  have limits : (r.state 0).native.limits = some {} := by rw [states 0 (by decide)]; cases fault <;> rfl
  have stop : NewStop r 9 WorkStop.stop := by
    unfold NewStop
    rw [owners, states 9 (by decide), states 10 (by decide)]
    cases fault <;> exact ⟨rfl, noticeRoot, stoppedRoot, rfl, rfl, rfl, (by intro h; cases h), rfl, rfl⟩
  have grant : RuleRunner.DurableReply (r.state 4) (.grant 3) ≠ none := by
    rw [states 4 (by decide)]
    cases fault <;> intro h <;> cases h
  have terminal : RuleRunner.DurableReply (r.state 10) (.terminal 21) ≠ none := by
    rw [states 10 (by decide)]
    cases fault <;> intro h <;> cases h
  have parent (original : fault = false) : RuleRunner.DurableReply (r.state 20) (.parent overdue) ≠ none := by
    subst fault
    rw [states 20 (by decide)]
    intro h; cases h
  exact ⟨boot, noticeCausal r fault events owners transport limits stop grant terminal parent⟩

private theorem keepNoticePrefix (fault : Bool) (merge : OpaqueMerge.State) :
    (settledNotice fault merge).ReleaseCarry := by
  intro n before ep active _
  split_notice_sample n <;> cases fault <;> first | omega | cases active

private theorem noticeCausalMatches (a : Runner Original) (b : Runner WrongRecipient)
    (silent : ∀ n ≤ 21, RuleRunner.DurableReply (b.state n) (.parent overdue) = none) :
    CausalArrivals a b (noticeScript false) (noticeScript true) := by
  have same (n : Nat) (other : n ≠ 21) : (noticeScript false).at n = (noticeScript true).at n := by
    simp [noticeScript, noticeTakes, other]
  have except : (noticeScript false).at 21 = some (.senderAccepted (.parent overdue)) := rfl
  have blank : (noticeScript true).at 21 = none := rfl
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro n id atN _
    by_cases hit : n = 21
    · subst n; rw [except] at atN; cases atN
    · exact (same n hit).symm
  · intro n id atN _
    by_cases hit : n = 21
    · subst n; rw [blank] at atN; cases atN
    · exact same n hit
  · intro n req atN other
    by_cases hit : n = 21
    · subst n
      rw [except] at atN
      cases atN
      obtain ⟨m, early, durable⟩ := other
      exact (durable (silent m early)).elim
    · exact (same n hit).symm
  · intro n req atN _
    by_cases hit : n = 21
    · subst n; rw [blank] at atN; cases atN
    · exact same n hit
  · intro n stop atN _
    by_cases hit : n = 21
    · subst n; rw [except] at atN; cases atN
    · exact (same n hit).symm
  · intro n stop atN _
    by_cases hit : n = 21
    · subst n; rw [blank] at atN; cases atN
    · exact same n hit
  · intro n duty id atN _
    by_cases hit : n = 21
    · subst n; rw [except] at atN; cases atN
    · exact (same n hit).symm
  · intro n duty id atN _
    by_cases hit : n = 21
    · subst n; rw [blank] at atN; cases atN
    · exact same n hit

private theorem noticeSharedStates (merge : OpaqueMerge.State) (n : Nat) (early : n ≤ 7) :
    (settledNotice false merge).state n = (settledNotice true merge).state n ∧
      (settledNotice false merge).sender n = (settledNotice true merge).sender n := by
  have peel (fault : Bool) :
      (settledNotice fault merge).state n = (noticeAfterShutdown fault merge).state n ∧
        (settledNotice fault merge).sender n = (noticeAfterShutdown fault merge).sender n := by
    cases fault
    · have bound : n ≤ 20 := by omega
      have receipt := WorkStop.appendReceiptFrame .original (noticeRefusalPrefix merge) (.parent overdue)
        .parentRefused (by intro id h; cases h) (by intro h; cases h) rfl rfl rfl rfl rfl bound
      have frame : n ≤ 19 := by omega
      have allowed : RuleRunner.NativeUrgency.permits Original ((noticeAfterShutdown false merge).state 19)
          (.fleet refusalLabel) := Or.inr (Or.inl trivial)
      exact ⟨receipt.1.trans (appendNativeState (noticeAfterShutdown false merge) (refusalStep merge) allowed frame),
        receipt.2.trans (appendNativeSender (noticeAfterShutdown false merge) (refusalStep merge) allowed frame)⟩
    · unfold settledNotice noticeMutantSettledPrefix
      constructor
      · refine (appendNativeState _ _ _ (show n ≤ 22 from by omega)).trans ?_
        refine (appendNativeState _ _ _ (show n ≤ 21 from by omega)).trans ?_
        refine (appendNativeState _ _ _ (show n ≤ 20 from by omega)).trans ?_
        exact appendNativeState (noticeAfterShutdown true merge) _ _ (show n ≤ 19 from by omega)
      · refine (appendNativeSender _ _ _ (show n ≤ 22 from by omega)).trans ?_
        refine (appendNativeSender _ _ _ (show n ≤ 21 from by omega)).trans ?_
        refine (appendNativeSender _ _ _ (show n ≤ 20 from by omega)).trans ?_
        exact appendNativeSender (noticeAfterShutdown true merge) _ _ (show n ≤ 19 from by omega)
  have shutdown (fault : Bool) :
      (noticeAfterShutdown fault merge).state n = (noticeCut fault merge).state n ∧
        (noticeAfterShutdown fault merge).sender n = (noticeCut fault merge).sender n := by
    have exit : (noticeAfterShutdown fault merge).state n = (afterNoticeStop fault merge).state n ∧
        (noticeAfterShutdown fault merge).sender n = (afterNoticeStop fault merge).sender n :=
      WorkStop.appendExitFrame _ _ _ _ _ _ (show n ≤ 12 from by omega)
    have stop : (afterNoticeStop fault merge).state n = (noticeCut fault merge).state n ∧
        (afterNoticeStop fault merge).sender n = (noticeCut fault merge).sender n :=
      WorkStop.appendStopFrame _ _ _ _ (show n ≤ 8 from by omega)
    exact ⟨exit.1.trans stop.1, exit.2.trans stop.2⟩
  have shared : (noticeCut false merge).state n = (noticeCut true merge).state n ∧
      (noticeCut false merge).sender n = (noticeCut true merge).sender n := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | exact ⟨rfl, rfl⟩ | omega
  exact ⟨(peel false).1.trans ((shutdown false).1.trans (shared.1.trans
    ((peel true).1.trans (shutdown true).1).symm)),
    (peel false).2.trans ((shutdown false).2.trans (shared.2.trans
    ((peel true).2.trans (shutdown true).2).symm))⟩

/-- The only different input is acceptance of the real refusal of the
original notice request. The mutant never queued that request. -/
theorem matchedNoticeContinuation (merge : OpaqueMerge.State) :
    ∃ (a : Runner Original) (b : Runner WrongRecipient) (k : ParentDutyKey),
      Temporal a ∧ Temporal b ∧ Boots a ∧ Boots b ∧ b.originalUntil = 0 ∧
      CausalInputs a (noticeScript false) ∧ CausalInputs b (noticeScript true) ∧
      MatchedArrivals (noticeScript false) (noticeScript true) 7 true ∧
      CausalArrivals a b (noticeScript false) (noticeScript true) ∧
      (∀ n ≤ 7, a.state n = b.state n ∧ a.sender n = b.sender n) ∧
      (∀ n < 7, a.owner n = b.owner n ∧ a.event n = b.event n ∧ a.senderEvent n = b.senderEvent n) ∧
      ParentDue (a.state 7) (project a (noticeScript false)) k ∧
      ParentDue (b.state 7) (project b (noticeScript true)) k ∧
      NoticeAt a 7 k .agent (some k.parent.issue) ∧ NoticeAt b 7 k .controller none ∧
      ¬ (r9B b (project b (noticeScript true)) ∧ RouteNotice b) := by
  obtain ⟨a, b, fa, fb, _, fixed, states, before, after, _⟩ :=
    joinSettledPair (settledNotice false merge) (settledNotice true merge)
      (settledNoticeCuts false merge) (settledNoticeCuts true merge) ⟨rfl, rfl⟩ ⟨rfl, rfl⟩
      (keepNoticePrefix false merge) (keepNoticePrefix true merge)
  have labels (n : Nat) : a.event n = noticeContinuedEvent false n ∧ b.event n = noticeContinuedEvent true n ∧
      a.owner n = noticeContinuedOwner false n ∧ b.owner n = noticeContinuedOwner true n ∧
      a.senderEvent n = noticeContinuedSender false n ∧ b.senderEvent n = noticeContinuedSender true n := by
    by_cases early : n < 23
    · obtain ⟨ae, ao, as⟩ := noticePrefixLabels false merge n early
      obtain ⟨be, bo, bs⟩ := noticePrefixLabels true merge n early
      obtain ⟨al, bl, ap, bp, ad, bd⟩ := before n early
      exact ⟨al.trans ae, bl.trans be, ap.trans ao, bp.trans bo, ad.trans as, bd.trans bs⟩
    · have idx : n = 23 + (n - 23) := by omega
      have quiet : noticeContinuedEvent false n = .fleet .tick ∧ noticeContinuedEvent true n = .fleet .tick ∧
          noticeContinuedOwner false n = .daemon ∧ noticeContinuedOwner true n = .daemon ∧
          noticeContinuedSender false n = none ∧ noticeContinuedSender true n = none := by
        split_notice_sample n <;> first | omega | exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
      rw [quiet.1, quiet.2.1, quiet.2.2.1, quiet.2.2.2.1, quiet.2.2.2.2.1, quiet.2.2.2.2.2]
      simpa only [← idx] using after (n - 23)
  obtain ⟨bootA, inputA⟩ := noticeBootAndInputs a false merge (fun n h => (states n h).1)
    (states 0 (by decide)).2.2.1 (fun n => (labels n).1)
    (fun n => (labels n).2.2.1) (fun n => (labels n).2.2.2.2.1)
  obtain ⟨bootB, inputB⟩ := noticeBootAndInputs b true merge (fun n h => (states n h).2.1)
    (states 0 (by decide)).2.2.2 (fun n => (labels n).2.1)
    (fun n => (labels n).2.2.2.1) (fun n => (labels n).2.2.2.2.2)
  have silent (n : Nat) (early : n ≤ 21) : RuleRunner.DurableReply (b.state n) (.parent overdue) = none := by
    rw [(states n (by omega)).2.1]
    split_notice_sample n <;> first | rfl | omega
  have sameA (n : Nat) (early : n ≤ 8) : a.state n = noticeState false merge n := by
    rw [(states n (by omega)).1]
    split_notice_sample n <;> first | rfl | omega
  have sameB (n : Nat) (early : n ≤ 8) : b.state n = noticeState true merge n := by
    rw [(states n (by omega)).2.1]
    split_notice_sample n <;> first | rfl | omega
  obtain ⟨k, dueA, dueB, routedA, routedB, fails⟩ :=
    noticeForkRefutesRoute merge a b (noticeScript false) (noticeScript true) sameA sameB (labels 7).1 (labels 7).2.1
  refine ⟨a, b, k, fa, fb, bootA, bootB, fixed, inputA, inputB, ?_, noticeCausalMatches a b silent,
    ?_, ?_, dueA, dueB, routedA, routedB, fails⟩
  · apply sampleScriptMatches
    · intro n early
      have other : n ≠ 21 := by omega
      simp [noticeTakes, other]
    · intro n entry listed mandatory
      exact (noticeMandatory true n entry listed mandatory).symm
  · intro n early
    have s := states n (by omega)
    have same := noticeSharedStates merge n early
    exact ⟨s.1.trans (same.1.trans s.2.1.symm), s.2.2.1.trans (same.2.trans s.2.2.2.symm)⟩
  · intro n early
    have l := labels n
    split_notice_sample n <;> first | omega |
      exact ⟨l.2.2.1.trans l.2.2.2.1.symm, l.1.trans l.2.1.symm, l.2.2.2.2.1.trans l.2.2.2.2.2.symm⟩

private theorem originalNoticeScenario :
    CertifiedOriginal Temporal (fun r b => r9B r b ∧ RouteNotice r) := by
  intro r input boot fit fair
  exact ⟨originalR9B r input boot fit fair, Ownership.routeNotice r⟩

theorem exactNoticeRecipient (merge : OpaqueMerge.State) : r12_23_controllerInstead := by
  obtain ⟨good, bad, key, fairGood, fairBad, bootGood, bootBad, fixed, inputGood, inputBad,
    matched, causal, states, edges, dueGood, dueBad, routedGood, routedBad, fails⟩ :=
    matchedNoticeContinuation merge
  refine ⟨?_, originalNoticeScenario, good, bad, noticeScript false, noticeScript true, 7, key,
    bootGood, bootBad, inputGood, inputBad, fixed, matched, causal, states, edges, fairGood, fairBad,
    dueGood, dueBad, ⟨7, Nat.le_refl _, routedGood⟩, routedBad,
    originalNoticeScenario good _ bootGood inputGood fairGood, fails⟩
  exact fleetOnlyFault (by decide)

#print axioms originalNoticeScenario
#print axioms exactNoticeRecipient

#print axioms matchedNoticeContinuation

#print axioms noticeMutantSettledPrefix

#print axioms noticeAfterShutdown
#print axioms noticeOriginalSettledPrefix

#print axioms noticeGoodPrefix
#print axioms noticeBadPrefix
#print axioms noticePairFromPolicy
#print axioms matchedNoticeScripts

end Engine.V7.Contracts.Proofs.R12b2
