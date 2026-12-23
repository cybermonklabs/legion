import Engine.Proofs.R12b.EarlyAnswerHistory
import Engine.Proofs.R9Wake.WakeReplayRound

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open Engine.V7.Proofs.R12b

private def cursorAtWait (merge : OpaqueMerge.State) (n : Nat) : GapControls.Cursor :=
  let ready := ReplayTrace.caughtUp merge
  if n < 2 then ready else { ready with published := ready.published + 1 }

private def waited (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  ReplayTrace.track (EarlyAnswerTrace.sample merge n) (cursorAtWait merge n)

private def trackedWaitEvent : Nat → RuleRunner.Event
  | 0 => .gap (.fleet (.base (.engine (.engine (.authorAsk 2 3)))))
  | 1 => .gap (.fleet (.base (.engine (.engine (.commitAsk 2)))))
  | 2 => .gap (.fleet (.base (.engine (.engine (.declarePersonWait 0 2 3)))))
  | 3 => .duties (.answer 2 4)
  | _ => .gap (.fleet (.base (.engine (.engine (.acceptPersonWait 0)))))

private theorem waitSteps (merge : OpaqueMerge.State) (n : Nat) (h : n < 5) :
    RuleRunner.Step Original (waited merge n) (EarlyAnswerTrace.owner n) (trackedWaitEvent n)
      (waited merge (n + 1)) := by
  have actual := EarlyAnswerTrace.authoredAskStep merge false n h
  rcases n with _ | _ | _ | _ | _ | later
  · exact ReplayTrace.originalFleetCanTrack actual (by intro bad; cases bad) rfl .original _
      (Or.inl (by decide)) trivial
  · exact ReplayTrace.originalFleetCanTrack actual (by intro bad; cases bad) rfl .original _
      (Or.inl (by decide)) trivial
  · exact ReplayTrace.originalFleetCanTrack actual (by intro bad; cases bad) rfl .original _
      (Or.inl (by decide)) trivial
  · cases actual with
    | duties internal move keeps => exact .duties _ internal move keeps
  · exact ReplayTrace.originalFleetCanTrack actual (by intro bad; cases bad) rfl .original _ (Or.inr rfl) trivial
  · omega

private abbrev endEvent : TimedFleet.Event := .base (.engine (.engine (.attemptEnded 3)))

private def departed (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := waited merge 5
  let w := world s
  let after := { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 3 (some ⟨ReplayTrace.key, .architect, .ended⟩) } }
  let f := { s.fleet with fleet := { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := after } } }
  { s with fleet := f, native := s.native.captureFleet s.fleet endEvent f }

private theorem departStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (waited merge 5) .daemon (.gap (.fleet endEvent)) (departed merge) := by
  let s := waited merge 5
  let f := (departed merge).fleet
  have core : TimedFleet.Step s.fleet .daemon endEvent f :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.endAttempt _ 3 ⟨ReplayTrace.key, .architect, .running⟩ rfl (by decide)) rfl) trivial trivial)
      trivial ⟨_, rfl, rfl⟩
  have gate : Original.permitsDrainGap s (.fleet endEvent) f := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued
      cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ committed
      cases kind <;> cases committed
  exact .gap s rfl (.native _ core (Or.inr rfl) (Or.inl trivial)) (by intro i h; cases h)
    (Or.inl rfl) ⟨trivial, trivial⟩ gate

private def disconnected (merge : OpaqueMerge.State) : RuleRunner.State :=
  offlineAgain (departed merge) (cursorAtWait merge 5)

private theorem disconnectStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (departed merge) .daemon (.gap .disconnect) (disconnected merge) :=
  disconnectsInsideDrain _ _ rfl rfl rfl {} rfl

private noncomputable def baseline (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 14 :=
  ReplayTrace.stopResumePrefix merge false

private noncomputable def state (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n < 9 then (baseline merge).state n else
    if n < 14 then waited merge (n - 9) else if n = 14 then waited merge 5 else
      if n = 15 then departed merge else disconnected merge

private noncomputable def owner (merge : OpaqueMerge.State) (n : Nat) : Part :=
  if n < 9 then (baseline merge).owner n else
    if n < 14 then EarlyAnswerTrace.owner (n - 9) else .daemon

private noncomputable def event (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.Event :=
  if n < 9 then (baseline merge).event n else
    if n < 14 then trackedWaitEvent (n - 9) else
      if n = 14 then .gap (.fleet endEvent) else .gap .disconnect

/-- A prefix from configured tracked boot to an answered registration whose
reader has actually departed. Its last step disconnects the bus before
any attempt to fence the still-active A2 run. -/
noncomputable def trackedAnsweredBoot (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 16 where
  state := state merge
  owner := owner merge
  event := event merge
  sender _ := {}
  senderEvent _ := none
  valid n bound := by
    change ComposedStep Original (state merge n) {} (owner merge n) (event merge n) none (state merge (n + 1)) {}
    by_cases early : n < 9
    · have step := (baseline merge).valid n (by omega)
      change ComposedStep Original ((baseline merge).state n) {} ((baseline merge).owner n)
        ((baseline merge).event n) none ((baseline merge).state (n + 1)) {} at step
      have next : state merge (n + 1) = (baseline merge).state (n + 1) := by
        by_cases strictly : n + 1 < 9
        · simp [state, strictly]
        · have atBoundary : n + 1 = 9 := by omega
          rw [atBoundary]
          rfl
      rw [next]
      simpa only [state, owner, event, ite_eq_left early] using step
    · have nLower : 9 ≤ n := by omega
      by_cases wait : n < 14
      · have step := waitSteps merge (n - 9) (by omega)
        have next : state merge (n + 1) = waited merge ((n - 9) + 1) := by
          by_cases strict : n + 1 < 14
          · simp [state, show ¬ n + 1 < 9 by omega, strict, show n + 1 - 9 = n - 9 + 1 by omega]
          · have endOfWait : n = 13 := by omega
            subst n
            rfl
        rw [next]
        simp only [state, owner, event, ite_eq_right early, ite_eq_left wait]
        refine ⟨step, rfl, Or.inr (Or.inl ?_)⟩
        change Original.allowsNormal (waited merge (n - 9)).native
        generalize hn : n - 9 = k
        have bounded : k < 5 := by omega
        rcases k with _ | _ | _ | _ | _ | k <;> first | trivial | omega
      · have endOrGap : n = 14 ∨ n = 15 := by omega
        rcases endOrGap with rfl | rfl
        · exact ⟨departStep merge, rfl, Or.inr (Or.inl trivial)⟩
        · exact ⟨disconnectStep merge, rfl, Or.inr (Or.inl trivial)⟩

/-- The answered registration at the disconnected cut belongs to the
same working run and reservation; it was not seeded in the start state. -/
theorem trackedAnsweredBootCut (merge : OpaqueMerge.State) :
    let s := (trackedAnsweredBoot merge).state 16
    CurrentWait s ReplayTrace.key 2 ∧ (world s).dispatch.personAnswers 2 = some () ∧
      (fleet s).hasAdmittedSlot ReplayTrace.key ∧
      (world s).daemon.attempts 3 = some ⟨ReplayTrace.key, .architect, .ended⟩ ∧
      ∃ c, s.gap = some c ∧ c.connected = false := by
  exact ⟨⟨_, rfl, rfl, rfl, rfl, rfl, _, rfl, rfl, Or.inl rfl⟩, rfl,
    ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, rfl, _, rfl, rfl⟩

#print axioms trackedAnsweredBoot
#print axioms trackedAnsweredBootCut

end Engine.V7.Contracts.Proofs.R9
