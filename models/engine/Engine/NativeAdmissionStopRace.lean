import Engine.NativeDrainControls

namespace Engine.V7.RuleRunner.StopRaceControl

open Engine.V6 TimedFleet

noncomputable section

private def key : EscalationKey := ⟨0, 0⟩
private def waiting : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def stopped := waiting.withStop key .controller
private def resumed : Issue := { stopped with row := stopped.row.edit .todo false }
def reservation : Admission.Reservation := ⟨3, key, waiting.row.basis, .needsGrant⟩
def stop : StopReceipt := ⟨key, .controller, 1⟩
private def stopLabel : TimedFleet.Event := .base (.admission (.stopWaiting 0))
private def resumeLabel : TimedFleet.Event := .base (.engine (.engine (.resumed 0)))
private def replyLabel : TimedFleet.Event := .base (.admission (.reply 3))
private def verdict : EligibilityVerdict :=
  { issue := 0, eligibility := ⟨resumed.row.basis, true⟩, source := .other, ordinal := 2 }

def rules (faulty : Bool) : Rules := if faulty then { admission := .commitsStoppedGrant } else {}

private def world (s : State) := s.fleet.fleet.engine.world
private def installWorld (s : State) (w : World) : TimedFleet.State :=
  { s.fleet with fleet := { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := w } } }

private def capture (s : State) (e : TimedFleet.Event) (f : TimedFleet.State) : State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def afterStop (merge : OpaqueMerge.State) : State :=
  let s := grantLaunchState merge 3
  capture s stopLabel (installWorld s ((world s).stopFamily key waiting .controller))

private def afterResume (merge : OpaqueMerge.State) : State :=
  let s := afterStop merge
  capture s resumeLabel (installWorld s ((world s).resume 0 stopped))

private def published (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := afterResume merge
  { s.fleet with fleet := { s.fleet.fleet with eligibility := put s.fleet.fleet.eligibility 0 (some verdict.eligibility) } }

private def ready (merge : OpaqueMerge.State) : State :=
  let s := afterResume merge
  let t := published merge
  { s with fleet := t, native := { s.native.captureFleet s.fleet verdict.event t with
    blockers := fun i => if i = verdict.issue then verdict.nextBlockers s else s.native.blockers i
    lastVerdict := put s.native.lastVerdict 0 (some 2) } }

private def answeredFleet (merge : OpaqueMerge.State) (faulty : Bool) : TimedFleet.State :=
  let s := ready merge
  let candidate := if faulty then { reservation with basis := resumed.row.basis } else reservation
  let reply := s.fleet.fleet.admission.answer candidate
  let f := installWorld s reply.2
  { f with fleet := { f.fleet with grantReplies := put f.fleet.grantReplies 3 (some reply.1) } }

private def answered (merge : OpaqueMerge.State) (faulty : Bool) : State :=
  capture (ready merge) replyLabel (answeredFleet merge faulty)

private theorem noAttachments {s : State} (plain : s.modeIssue = none) (f : TimedFleet.State) : s.keepsMode f := by
  intro i attached
  rw [plain] at attached
  cases attached

private theorem beforeRows (merge : OpaqueMerge.State) (i : IssueId) (x : Issue)
    (found : (world (grantLaunchState merge 3)).dispatch.issues i = some x) : i = 0 ∧ x = waiting := by
  change put (fun _ : IssueId => (none : Option Issue)) 0 (some waiting) i = some x at found
  by_cases root : i = 0
  · subst i
    exact ⟨rfl, (Option.some.inj found).symm⟩
  · simp [put, root] at found

private theorem stoppedRows (merge : OpaqueMerge.State) (i : IssueId) (x : Issue)
    (found : (world (afterStop merge)).dispatch.issues i = some x) : i = 0 ∧ x = stopped := by
  classical
  by_cases root : i = 0
  · subst i
    exact ⟨rfl, (Option.some.inj found).symm⟩
  · have former : (world (grantLaunchState merge 3)).dispatch.issues i = none := by
      change put (fun _ : IssueId => (none : Option Issue)) 0 (some waiting) i = none
      simp [put, root]
    change ((world (grantLaunchState merge 3)).stopFamily key waiting .controller).dispatch.issues i = some x at found
    by_cases descendant : (world (grantLaunchState merge 3)).stopDescendant 0 i <;>
      simp [World.stopFamily, key, put, root, descendant, former] at found

private theorem takesStop (merge : OpaqueMerge.State) (faulty : Bool) :
    Step (rules faulty) (grantLaunchState merge 3) .dispatch (.fleet stopLabel) (afterStop merge) := by
  let s := grantLaunchState merge 3
  let t := (afterStop merge).fleet
  have actual : TimedFleet.Step s.fleet .dispatch stopLabel t :=
    .base s.fleet .dispatch (.admission (.stopWaiting 0)) t.fleet
      (.admission s.fleet.fleet .dispatch (.stopWaiting 0) _
        (.stopWaiting _ 0 waiting .controller rfl rfl trivial) trivial trivial) trivial trivial
  have drain : s.native.drain.permitsFleet s.fleet stopLabel t .original := by
    refine ⟨?_, ?_, ?_⟩
    · intro i x found
      obtain ⟨rfl, rfl⟩ := beforeRows merge i x found
      exact ⟨stopped, rfl, rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ committed; cases kind <;> cases committed
  cases faulty <;> exact .fleet s (.native actual) (noAttachments rfl _) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem takesResume (merge : OpaqueMerge.State) (faulty : Bool) :
    Step (rules faulty) (afterStop merge) .dispatch (.fleet resumeLabel) (afterResume merge) := by
  let s := afterStop merge
  let t := (afterResume merge).fleet
  have actual : TimedFleet.Step s.fleet .dispatch resumeLabel t :=
    .base s.fleet .dispatch (.engine (.engine (.resumed 0))) t.fleet
      (.engine s.fleet.fleet .dispatch (.engine (.resumed 0)) _
        (.engine _ _ _ _ (.resume _ 0 stopped .controller rfl rfl trivial) rfl) trivial trivial) trivial trivial
  have drain : s.native.drain.permitsFleet s.fleet resumeLabel t .original := by
    refine ⟨?_, ?_, ?_⟩
    · intro i x found
      obtain ⟨rfl, rfl⟩ := stoppedRows merge i x found
      exact ⟨resumed, rfl, rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ committed; cases kind <;> cases committed
  cases faulty <;> exact .fleet s (.native actual) (noAttachments rfl _) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem publishesCurrent (merge : OpaqueMerge.State) (faulty : Bool) :
    Step (rules faulty) (afterResume merge) .dispatch (.eligibility verdict) (ready merge) := by
  let s := afterResume merge
  let t := published merge
  have origin : verdict.authorized s := by
    refine ⟨rfl, ?_, resumed, rfl, rfl, trivial⟩
    change true = true ↔ ∀ i ∈ ([] : List IssueId), _
    simp
  have actual : TimedFleet.Step s.fleet .dispatch verdict.event t :=
    .base s.fleet .dispatch (.admission (.eligibility 0)) t.fleet
      (.admission s.fleet.fleet .dispatch (.eligibility 0) _
        (.eligibility _ 0 resumed true rfl) trivial trivial) trivial trivial
  have drain : s.native.drain.permitsFleet s.fleet verdict.event t .original := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ committed; cases kind <;> cases committed
  cases faulty <;> exact .eligibility s verdict origin (.native actual) rfl (Or.inl ⟨id, rfl⟩)
    (noAttachments rfl _) drain

private theorem replyKeepsMode (merge : OpaqueMerge.State) (faulty : Bool) (i : IssueId) (x : Issue)
    (found : (world (ready merge)).dispatch.issues i = some x) :
    ∃ y, (answeredFleet merge faulty).fleet.engine.world.dispatch.issues i = some y ∧
      y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless := by
  cases faulty
  · exact ⟨x, found, rfl, rfl⟩
  · by_cases root : i = 0
    · subst i
      have equal : resumed = x := Option.some.inj found
      subst x
      exact ⟨_, rfl, rfl, rfl⟩
    · refine ⟨x, ?_, rfl, rfl⟩
      change put (world (ready merge)).dispatch.issues 0 (some _) i = some x
      simpa [put, root] using found

private theorem replyDrain (merge : OpaqueMerge.State) (faulty : Bool) :
    (ready merge).native.drain.permitsFleet (ready merge).fleet replyLabel (answeredFleet merge faulty) .original := by
  refine ⟨replyKeepsMode merge faulty, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
  · rintro i ⟨kind, id⟩ written
    cases kind <;> try cases written
    rename_i generation
    by_cases atId : id = 3
    · subst id
      cases faulty
      · cases written
      · have atIssue : i = 0 := by
          change (decide (0 = i) && _) = true at written
          exact (of_decide_eq_true (Bool.and_eq_true_iff.mp written).1).symm
        subst i
        have atGeneration : generation = 0 := by
          change decide (0 = generation) = true at written
          exact (of_decide_eq_true written).symm
        subst generation
        refine ⟨?_, fun _ => rfl⟩
        intro effect found
        have raw : (⟨3, .admissionGrant 0, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
        subst effect
        exact ⟨resumed, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
    · simp [NativeDrain.captureCommit, replyLabel, Ne.symm atId] at written

private theorem takesReply (merge : OpaqueMerge.State) (faulty : Bool) :
    Step (rules faulty) (ready merge) .dispatch (.fleet replyLabel) (answered merge faulty) := by
  let s := ready merge
  cases faulty
  · have original : TimedFleet.Step s.fleet .dispatch replyLabel (answeredFleet merge false) :=
      .base _ _ _ _ (.admission _ _ _ _ (.answer _ 3 reservation rfl rfl rfl) trivial trivial) trivial trivial
    exact .fleet s (.native original) (noAttachments rfl _) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ (replyDrain merge false)
  · exact .admission s (.commitsStoppedGrant s.fleet 3 reservation resumed stop rfl rfl rfl
      (List.mem_cons_self ..) rfl rfl rfl rfl rfl (by decide))
      (noAttachments rfl _) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ (replyDrain merge true)

def raceState (merge : OpaqueMerge.State) (faulty : Bool) : Nat → State
  | 0 => grantLaunchState merge 3
  | 1 => afterStop merge
  | 2 => afterResume merge
  | 3 => ready merge
  | _ => answered merge faulty

def raceEvent : Nat → Event
  | 0 => .fleet stopLabel
  | 1 => .fleet resumeLabel
  | 2 => .eligibility verdict
  | _ => .fleet replyLabel

theorem raceStep (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (inside : n < 4) :
    Step (rules faulty) (raceState merge faulty n) .dispatch (raceEvent n) (raceState merge faulty (n + 1)) := by
  rcases n with _ | _ | _ | _ | later
  · exact takesStop merge faulty
  · exact takesResume merge faulty
  · exact publishesCurrent merge faulty
  · exact takesReply merge faulty
  · omega

#print axioms raceStep

/-- The configured runner executes both reply arms from the same resumed
cut. Dispatch's original mode guard and durable grant address remain live. -/
theorem nativeStoppedGrantRace (merge : OpaqueMerge.State) :
    ∃ s good bad,
      Path {} (grantLaunchState merge 0) s ∧ Path (rules true) (grantLaunchState merge 3) s ∧
      s.fleet.fleet.grants 3 = some reservation ∧ s.fleet.fleet.grantReplies 3 = none ∧
      reservation ∈ s.fleet.fleet.occupied ∧ s.fleet.fleet.eligibility 0 = some ⟨⟨3, 1⟩, true⟩ ∧
      s.fleet.fleet.engine.world.dispatch.issues 0 = some resumed ∧
      resumed.stopped = some stop ∧ resumed.key 0 ≠ reservation.key ∧
      Step {} s .dispatch (.fleet replyLabel) good ∧ Step (rules true) s .dispatch (.fleet replyLabel) bad ∧
      good.fleet.fleet.grantReplies 3 = some (.refused .staleRevisionOrStatus) ∧
      bad.fleet.fleet.grantReplies 3 = some (.committed ⟨1, 4⟩) ∧
      bad.fleet.fleet.grants 3 = some reservation ∧ bad.fleet.fleet.occupied = s.fleet.fleet.occupied := by
  let s := ready merge
  have good := takesReply merge false
  have wrong := takesReply merge true
  have start : Path {} (grantLaunchState merge 0) (grantLaunchState merge 3) :=
    .next (.next (.next .initial (grantLaunchStep merge 0 (by decide))) (grantLaunchStep merge 1 (by decide)))
      (grantLaunchStep merge 2 (by decide))
  exact ⟨s, _, _, .next (.next (.next start (takesStop merge false)) (takesResume merge false)) (publishesCurrent merge false),
    .next (.next (.next .initial (takesStop merge true)) (takesResume merge true)) (publishesCurrent merge true),
    rfl, rfl, List.mem_cons_self .., rfl, rfl, rfl, by decide, good, wrong, rfl, rfl, rfl, rfl⟩

#print axioms nativeStoppedGrantRace

end

end Engine.V7.RuleRunner.StopRaceControl
