import Engine.AdmissionV19
import Engine.TerminalV7
import Engine.WorkExchangeV7

namespace Engine.V7.Fleet

open Engine.V6

inductive Release where
  | ready (last : Nat) | active (episode : Nat)
  deriving DecidableEq, Repr

structure State where
  engine : V7.State
  eligibility : Table IssueId Admission.Eligibility := fun _ => none
  occupied : List Admission.Reservation := []
  grants : Table Nat Admission.Reservation := fun _ => none
  grantReplies : Table Nat Admission.Reply := fun _ => none
  workRequests : Table Nat DispatchDuty := fun _ => none
  workReplies : Table Nat WorkReply := fun _ => none
  finalRequests : Table Nat TerminalRequest := fun _ => none
  finalReplies : Table Nat TerminalReply := fun _ => none
  refusalActs : Table Nat IssueId := fun _ => none
  release : Release := .ready 0

def State.admission (s : State) : Admission.State :=
  ⟨s.engine.world, s.engine.capacity, s.eligibility, s.occupied, s.grants, s.grantReplies⟩

def State.work (s : State) : WorkState := ⟨s.engine, s.workRequests, s.workReplies⟩

def State.terminal (s : State) : TerminalState :=
  ⟨s.engine, s.finalRequests, s.finalReplies, s.refusalActs⟩

def State.applyAdmission (s : State) (next : Admission.State) : State :=
  { s with
    engine := { s.engine with world := next.world }
    eligibility := next.eligibility
    occupied := next.occupied
    grants := next.requests
    grantReplies := next.replies }

def State.applyWork (s : State) (next : WorkState) : State :=
  { s with engine := next.engine, workRequests := next.requests, workReplies := next.replies }

def State.applyTerminal (s : State) (next : TerminalState) : State :=
  { s with
    engine := next.engine
    finalRequests := next.outbox
    finalReplies := next.replies
    refusalActs := next.architectNext }

inductive Action where
  | engine (event : V7.Action) | admission (event : Admission.Action)
  | work (event : WorkAction) | terminal (event : TerminalAction)
  | releaseBegan (episode : Nat) | releaseFinished (episode : Nat)
  | clock
  deriving DecidableEq, Repr

def allowCore : V7.Action → Prop
  | .reserveV7 _ => False
  | .engine (.reserve _) | .engine (.admit _) | .engine (.release _) | .engine (.close _)
  | .engine (.stop _) | .engine (.stopByParent _) | .engine (.reportRecorded _) | .engine (.workCommitted ..) => False
  | _ => True

def allowAdmission : Admission.Action → Prop
  | .external | .world _ => False
  | _ => True

def allowWork : WorkAction → Prop
  | .engine _ | .external => False
  | _ => True

def allowTerminal : TerminalAction → Prop
  | .engine _ | .external => False
  | _ => True

def State.startsOpen (s : State) : Prop := ∃ last, s.release = .ready last

def State.hasAdmittedSlot (s : State) (key : EscalationKey) : Prop :=
  ∃ r ∈ s.occupied, r.key = key ∧
    (r.route = .alreadyWorking ∨ ∃ grant, s.grantReplies r.id = some (.committed grant))

/-- R64: "Only `active` pauses starts for that project." A start is the
architect or worker intent and its send; an active release blocks only those.
Accepting the ready frame of an already-sent start and reserving a slot are
not starts. -/
def State.engineGate (s : State) : V7.Action → Prop
  | .retryArchitect key _ | .workerIntent key _ | .retryWorker key _ _ => s.startsOpen ∧ s.hasAdmittedSlot key
  | .engine (.sendStart _) => s.startsOpen
  | _ => True

-- The world and session tables are stored once, in `engine`. The three
-- protocol views borrow them. Standalone observation steps are never enabled
-- as fleet actions: only the owning transition can supply an observation.
inductive Step : State → Part → Action → State → Prop where
  | engine (s : State) (p : Part) (e : V7.Action) (next : V7.State)
      (move : V7.Step s.engine p e next) (allowed : allowCore e) (gate : s.engineGate e) :
      Step s p (.engine e) { s with engine := next }
  | admission (s : State) (p : Part) (e : Admission.Action) (next : Admission.State)
      (move : Admission.Step s.admission p e next) (allowed : allowAdmission e) :
      Step s p (.admission e) (s.applyAdmission next)
  | work (s : State) (p : Part) (e : WorkAction) (next : WorkState)
      (move : WorkStep s.work p e next) (allowed : allowWork e) :
      Step s p (.work e) (s.applyWork next)
  | terminal (s : State) (p : Part) (e : TerminalAction) (next : TerminalState)
      (move : TerminalStep s.terminal p e next) (allowed : allowTerminal e) :
      Step s p (.terminal e) (s.applyTerminal next)
  | releaseBegan (s : State) (last episode : Nat) (ready : s.release = .ready last) (fresh : last < episode) :
      Step s .daemon (.releaseBegan episode) { s with release := .active episode }
  | releaseFinished (s : State) (episode : Nat) (current : s.release = .active episode) :
      Step s .daemon (.releaseFinished episode) { s with release := .ready episode }
  | clock (s : State) : Step s .daemon .clock s

private theorem admissionCapacityStable {s t : Admission.State} {p : Part} {e : Admission.Action}
    (move : Admission.Step s p e t) : t.capacity = s.capacity := by
  cases move <;> rfl

def Action.admissionView : Action → Admission.Action
  | .admission e => e
  | _ => .external

def Action.workView : Action → WorkAction
  | .work e => e
  | .engine e => .engine e
  | _ => .external

def Action.terminalView : Action → TerminalAction
  | .terminal e => e
  | .engine e => .engine e
  | _ => .external

private theorem nativeWorkFrames {s t : WorkState} {p : Part} {e : WorkAction}
    (move : WorkStep s p e t) (allowed : allowWork e) :
    ∀ f : Fact, p ≠ f.owner → t.engine.world.read f = s.engine.world.read f := by
  cases move <;> intro f other
  all_goals first
  | rfl
  | exact everyWriteUsesFactOwner (by assumption) f other
  | contradiction
  | (cases f <;> first | rfl | exact (other rfl).elim)

private theorem nativeTerminalFrames {s t : TerminalState} {p : Part} {e : TerminalAction}
    (move : TerminalStep s p e t) (allowed : allowTerminal e) :
    ∀ f : Fact, p ≠ f.owner → t.engine.world.read f = s.engine.world.read f := by
  cases move <;> intro f other <;> first
  | rfl
  | exact everyWriteUsesFactOwner (by assumption) f other
  | exact everyWriteUsesFactOwner (TerminalCommit.worldMove (by assumption)) f other
  | contradiction

private theorem engineCapacity {s t : V7.State} {p : Part} {e : V7.Action}
    (move : V7.Step s p e t) : t.capacity = s.capacity := by
  cases move <;> rfl

private theorem workCapacity {s t : WorkState} {p : Part} {e : WorkAction}
    (move : WorkStep s p e t) (ok : allowWork e) : t.engine.capacity = s.engine.capacity := by
  cases move <;> first | rfl | contradiction

private theorem terminalCapacity {s t : TerminalState} {p : Part} {e : TerminalAction}
    (move : TerminalStep s p e t) (ok : allowTerminal e) : t.engine.capacity = s.engine.capacity := by
  cases move <;> first | rfl | contradiction

private theorem projectsExternalAdmission (s : State) (next : V7.State) (p : Part)
    (capacity : next.capacity = s.engine.capacity)
    (frame : ∀ f : Fact, p ≠ f.owner → next.world.read f = s.engine.world.read f) :
    Admission.Step s.admission p .external ({ s with engine := next } : State).admission := by
  simpa only [State.admission, capacity] using Admission.Step.external s.admission p next.world frame

theorem stepProjectsAdmission {s t : State} {p : Part} {e : Action} (step : Step s p e t) :
    Admission.Step s.admission p e.admissionView t.admission := by
  cases step with
  | engine _ _ next move _ _ =>
    exact projectsExternalAdmission s next p (engineCapacity move) (v7PreservesOtherOwners move).1
  | admission _ _ next move _ =>
    have same : (s.applyAdmission next).admission = next := by
      have capacity := admissionCapacityStable move
      cases next
      simp only [State.applyAdmission, State.admission] at capacity ⊢
      simp [capacity]
    rw [same]
    exact move
  | work _ _ next move ok =>
    exact projectsExternalAdmission s next.engine p (workCapacity move ok) (nativeWorkFrames move ok)
  | terminal _ _ next move ok =>
    exact projectsExternalAdmission s next.engine p (terminalCapacity move ok) (nativeTerminalFrames move ok)
  | releaseBegan => exact .external _ _ _ (fun _ _ => rfl)
  | releaseFinished => exact .external _ _ _ (fun _ _ => rfl)
  | clock => exact .external _ _ _ (fun _ _ => rfl)

theorem stepProjectsWork {s t : State} {p : Part} {e : Action} (step : Step s p e t) :
    WorkStep s.work p e.workView t.work := by
  cases step <;> first | assumption | exact .engine _ _ _ _ (by assumption) | exact .external _ _ _

theorem stepProjectsTerminal {s t : State} {p : Part} {e : Action} (step : Step s p e t) :
    TerminalStep s.terminal p e.terminalView t.terminal := by
  cases step <;> first | assumption | exact .engine _ _ _ _ (by assumption) | exact .external _ _ _

structure Run where
  state : Nat → State
  owner : Nat → Part
  event : Nat → Action
  valid : ∀ n, Step (state n) (owner n) (event n) (state (n + 1))

def Run.admission (run : Run) : Admission.Run where
  state n := (run.state n).admission
  owner := run.owner
  event n := (run.event n).admissionView
  valid n := stepProjectsAdmission (run.valid n)

def Run.work (run : Run) : WorkRun where
  state n := (run.state n).work
  owner := run.owner
  action n := (run.event n).workView
  valid n := stepProjectsWork (run.valid n)

def Run.terminal (run : Run) : TerminalRun where
  state n := (run.state n).terminal
  owner := run.owner
  action n := (run.event n).terminalView
  valid n := stepProjectsTerminal (run.valid n)

inductive Reachable : State → Prop where
  | initial (capacity : Nat) : Reachable { engine := { world := {}, capacity } }
  | next {s t : State} {p : Part} {e : Action} : Reachable s → Step s p e t → Reachable t

theorem runPreservesReachability (run : Run) (initial : Reachable (run.state 0)) :
    ∀ n, Reachable (run.state n) := by
  intro n
  induction n with
  | zero => exact initial
  | succ n ih => exact .next ih (run.valid n)

inductive Path {S E : Type} (step : S → Part → E → S → Prop) (start : S) : S → Prop where
  | initial : Path step start start
  | next {s t : S} {p : Part} {e : E} : Path step start s → step s p e t → Path step start t

theorem reachabilityProjects {s : State} (reached : Reachable s) :
    ∃ capacity : Nat,
      let initial : State := { engine := { world := {}, capacity } }
      Path Admission.Step initial.admission s.admission ∧
      Path WorkStep initial.work s.work ∧ Path TerminalStep initial.terminal s.terminal := by
  induction reached with
  | initial capacity => exact ⟨capacity, .initial, .initial, .initial⟩
  | next _ step ih =>
    obtain ⟨capacity, admission, work, terminal⟩ := ih
    exact ⟨capacity, .next admission (stepProjectsAdmission step),
      .next work (stepProjectsWork step), .next terminal (stepProjectsTerminal step)⟩

def State.slotsAgree (s : State) : Prop :=
  s.engine.world.daemon.slots = s.occupied.map (·.key.issue)

private theorem coreSlotsStable {s t : V7.State} {p : Part} {e : V7.Action}
    (step : V7.Step s p e t) (allowed : allowCore e) : t.world.daemon.slots = s.world.daemon.slots := by
  have policy {s t : World} {p : Part} {e : Event} (move : Move s p e t)
      (ok : allowCore (.engine e)) : t.daemon.slots = s.daemon.slots := by
    cases move <;> first | rfl | contradiction
  cases step <;> first | rfl | exact policy (by assumption) (by assumption) | contradiction

private theorem dispatchSlotsStable {s : Admission.State} (r : Admission.Reservation) :
    (s.answer r).2.daemon.slots = s.world.daemon.slots := by
  unfold Admission.State.answer
  split
  · rfl
  · split
    · split <;> rfl
    · rfl

private theorem mapFilterSlots (rs : List Admission.Reservation) (i : IssueId) :
    (rs.filter (fun r => r.key.issue != i)).map (·.key.issue) =
    (rs.map (·.key.issue)).filter (· != i) := by
  induction rs with
  | nil => rfl
  | cons r rest ih =>
    by_cases same : r.key.issue = i <;> simp [same, ih]

private theorem admissionSlotsAgree {s t : Admission.State} {p : Part} {e : Admission.Action}
    (step : Admission.Step s p e t) (allowed : allowAdmission e)
    (before : s.world.daemon.slots = s.occupied.map (·.key.issue)) :
    t.world.daemon.slots = t.occupied.map (·.key.issue) := by
  cases step <;> try exact before
  · simp [before, Issue.key]
  · exact (dispatchSlotsStable _).trans before
  · rw [mapFilterSlots, ← before]
  · contradiction
  · contradiction

private theorem workSlotsStable {s t : WorkState} {p : Part} {e : WorkAction}
    (move : WorkStep s p e t) (ok : allowWork e) :
    t.engine.world.daemon.slots = s.engine.world.daemon.slots := by
  cases move <;> try solve | rfl | contradiction
  exact everyWriteUsesFactOwner (by assumption) .slot (by decide : Part.dispatch ≠ .daemon)

private theorem terminalSlotsStable {s t : TerminalState} {p : Part} {e : TerminalAction}
    (move : TerminalStep s p e t) (ok : allowTerminal e) :
    t.engine.world.daemon.slots = s.engine.world.daemon.slots := by
  cases move <;> try solve | rfl | contradiction
  exact everyWriteUsesFactOwner (TerminalCommit.worldMove (by assumption)) .slot (by decide : Part.dispatch ≠ .daemon)

theorem slotsAgreePreserved {s t : State} {p : Part} {e : Action} (step : Step s p e t)
    (before : s.slotsAgree) : t.slotsAgree := by
  cases step with
  | engine _ _ _ move ok _ => exact (coreSlotsStable move ok).trans before
  | admission _ _ _ move ok => exact admissionSlotsAgree move ok before
  | work _ _ _ move ok => exact (workSlotsStable move ok).trans before
  | terminal _ _ _ move ok => exact (terminalSlotsStable move ok).trans before
  | releaseBegan | releaseFinished | clock => exact before

theorem reachableSlotsAgree {s : State} (reached : Reachable s) : s.slotsAgree := by
  induction reached with
  | initial => rfl
  | next _ step ih => exact slotsAgreePreserved step ih

theorem admittedArchitectCanRecordAttempt (s : State) (key : EscalationKey) (id : SessionId)
    (reached : Reachable s) (wanted : s.admission.wanted key) (openRelease : s.startsOpen)
    (unused : s.engine.world.daemon.attempts id = none) :
    ∃ t, Step s .daemon (.engine (.retryArchitect key id)) t ∧
      t.engine.world.daemon.attempts id = some ⟨key, .architect, .pending⟩ := by
  obtain ⟨x, r, held, reservationKey, found, epoch, active, noWait, granted⟩ := wanted
  have slot : key.issue ∈ s.engine.world.daemon.slots := by
    rw [reachableSlotsAgree reached]
    exact List.mem_map.mpr ⟨r, held, congrArg EscalationKey.issue reservationKey⟩
  have start := V7.Step.retryArchitect s.engine key id x ((s.engine.retries key).getD {}).nextAt
    found epoch.symm active slot unused noWait (Nat.le_refl _)
  exact ⟨_, .engine s .daemon (.retryArchitect key id) _ start trivial
    ⟨openRelease, r, held, reservationKey, granted⟩, by simp [put]⟩

-- Fairness talks about the actually enabled fleet handler and event, not the
-- completion of any request. A disjoint action projects to no reply.
def Run.dispatchAvailable (run : Run) : Prop :=
  ∀ e n, (∀ m ≥ n, ∃ t, Step (run.state m) .dispatch e t) → ∃ m ≥ n, run.event m = e

theorem admissionFairnessProjects (run : Run) (fair : run.dispatchAvailable) :
    run.admission.dispatchAvailable := by
  intro id n enabled
  obtain ⟨m, later, fired⟩ := fair (.admission (.reply id)) n (fun m later => by
    obtain ⟨t, move⟩ := enabled m later
    exact ⟨_, .admission _ _ _ t move trivial⟩)
  exact ⟨m, later, by simp [Run.admission, fired, Action.admissionView]⟩

theorem workFairnessProjects (run : Run) (fair : run.dispatchAvailable) : run.work.dispatchAvailable := by
  intro id n enabled
  obtain ⟨m, later, fired⟩ := fair (.work (.answer id)) n (fun m later => by
    obtain ⟨t, move⟩ := enabled m later
    exact ⟨_, .work _ _ _ t move trivial⟩)
  exact ⟨m, later, by simp [Run.work, fired, Action.workView]⟩

theorem terminalFairnessProjects (run : Run) (fair : run.dispatchAvailable) : run.terminal.dispatchAvailable := by
  intro id n enabled
  obtain ⟨m, later, fired⟩ := fair (.terminal (.answer id)) n (fun m later => by
    obtain ⟨t, move⟩ := enabled m later
    exact ⟨_, .terminal _ _ _ t move trivial⟩)
  exact ⟨m, later, by simp [Run.terminal, fired, Action.terminalView]⟩

theorem r9A_fleetAdmissionAnswered (run : Run) (fair : run.dispatchAvailable) (id n : Nat)
    (r : Admission.Reservation) (sent : (run.state n).grants id = some r)
    (todo : r.route = .needsGrant) (pending : (run.state n).grantReplies id = none) :
    ∃ m > n, ∃ reply, (run.state m).grantReplies id = some reply :=
  Admission.r9A_admissionGrantAnswered run.admission id n r sent todo pending
    (admissionFairnessProjects run fair)

theorem r9A_fleetWorkAnswered (run : Run) (fair : run.dispatchAvailable) (id n : Nat)
    (duty : DispatchDuty) (sent : (run.state n).workRequests id = some duty)
    (pending : (run.state n).workReplies id = none) :
    ∃ m > n, ∃ reply, (run.state m).workReplies id = some reply :=
  r9A_durableWorkRequestAnswered run.work id n duty sent pending (workFairnessProjects run fair)

theorem r9A_fleetTerminalAnswered (run : Run) (fair : run.dispatchAvailable) (id n : Nat)
    (req : TerminalRequest) (sent : (run.state n).finalRequests id = some req)
    (pending : (run.state n).finalReplies id = none) :
    ∃ m > n, ∃ reply, (run.state m).finalReplies id = some reply :=
  r9A_terminalRequestAnswered run.terminal id n req sent pending (terminalFairnessProjects run fair)

theorem r9C_fleetFinalRequestHandled (run : Run) (fair : run.dispatchAvailable) (id n : Nat)
    (req : TerminalRequest) (sent : (run.state n).finalRequests id = some req)
    (pending : (run.state n).finalReplies id = none) :
    ∃ m ≥ n, run.event m = .terminal (.answer id) ∧
      (req.ready (run.state m).engine.world →
        (run.state (m + 1)).finalReplies id = some .committed ∧
        TerminalCommit req (run.state m).engine.world (run.state (m + 1)).engine.world) := by
  obtain ⟨m, later, projected, payload⟩ := r9C_correlatedTerminalAnswer run.terminal id n req sent pending
    (terminalFairnessProjects run fair)
  change (run.event m).terminalView = .answer id at projected
  have event : run.event m = .terminal (.answer id) := by
    cases h : run.event m <;> simp_all [Action.terminalView]
  refine ⟨m, later, event, fun ready => ?_⟩
  have step := stepProjectsTerminal (run.valid m)
  rw [event] at step
  exact authorizedTerminalAnswerCommitsExactPayload step payload ready

theorem staleReleaseCannotReopen {s t : State} {episode newer : Nat}
    (moved : s.release = .active newer) (stale : episode ≠ newer) :
    ¬ Step s .daemon (.releaseFinished episode) t := by
  intro step
  cases step
  exact stale (Release.active.inj ((by assumption : s.release = .active episode).symm.trans moved))

end Engine.V7.Fleet
