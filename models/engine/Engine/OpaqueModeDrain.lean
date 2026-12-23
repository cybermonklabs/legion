import Engine.FleetV19

namespace Engine.V7.OpaqueModeDrain

-- Approved engine design §11: one issue's durable cutover ledger. Request
-- identifiers stand for opaque effects, not cursor positions or Git data.
inductive Mode where
  | a1 | a2
  deriving DecidableEq, Repr

inductive Phase where
  | active (mode : Mode)
  | draining (old target : Mode)
  deriving DecidableEq, Repr

inductive Process where
  | running | crashed | recovered
  deriving DecidableEq, Repr

inductive Kind where
  | start | admissionGrant (generation : Nat) | executionGrant | reportAcceptance | request | mergeAuthorization
  | workDecision | personAsk | terminalRequest
  | wait (deadline : Nat)
  deriving DecidableEq, Repr

def Kind.consumer : Kind → Part
  | .start | .executionGrant | .wait _ => .daemon
  | .admissionGrant _ | .reportAcceptance | .request | .mergeAuthorization
  | .workDecision | .personAsk | .terminalRequest => .dispatch

def Kind.producer : Kind → Part
  | .admissionGrant _ => .daemon
  | .workDecision | .personAsk | .terminalRequest => .agent
  | kind => kind.consumer

structure Effect where
  id : Nat
  kind : Kind
  mode : Mode
  epoch : Nat
  deriving DecidableEq, Repr

inductive Disposition where
  | completed | cancelled | transferred (deadline : Option Nat) | grantHandedOver (generation : Nat)
  deriving DecidableEq, Repr

def Kind.deadline : Kind → Option Nat
  | .wait deadline => some deadline
  | _ => none

structure State where
  phase : Phase
  epoch : Nat := 0
  effects : Table Nat Effect := fun _ => none
  receipts : Table Nat Nat := fun _ => none
  dispositions : Table Nat Disposition := fun _ => none
  landed : Table Nat Unit := fun _ => none
  process : Process := .running

def initial (mode : Mode) : State := { phase := .active mode }

def State.available (s : State) : Prop := s.process ≠ .crashed

def State.enqueue (s : State) (effect : Effect) : State :=
  { s with effects := put s.effects effect.id (some effect) }

def State.fence (s : State) (old target : Mode) : State :=
  { s with phase := .draining old target, epoch := s.epoch + 1, process := .running }

def State.recordCommit (s : State) (effect : Effect) : State :=
  { s with receipts := put s.receipts effect.id (some s.epoch) }

def State.recordDisposition (s : State) (id : Nat) (d : Disposition) : State :=
  { s with dispositions := put s.dispositions id (some d) }

def State.covered (s : State) : Prop :=
  ∀ id effect, s.effects id = some effect → ∃ d, s.dispositions id = some d

-- A receipt stores the effective epoch at the commit, not the stamp on the
-- request. During drain, only a pre-fence receipt warrants `completed`.
def State.mayDispose (s : State) (effect : Effect) : Disposition → Prop
  | .completed => ∃ committedAt, s.receipts effect.id = some committedAt ∧ committedAt < s.epoch
  | .cancelled => s.receipts effect.id = none
  | .transferred deadline => s.receipts effect.id = none ∧ deadline = effect.kind.deadline
  | .grantHandedOver _ => False

inductive Event where
  | queue (effect : Effect)
  | fence (target : Mode)
  | commit (effect : Effect)
  | dispose (id : Nat) (disposition : Disposition)
  | finishSwitch (epoch : Nat) (target : Mode)
  | abortSwitch (epoch : Nat)
  | crash | boot
  | landAuthorizedMerge (id : Nat)
  deriving DecidableEq, Repr

inductive Variant where
  | original | uncheckedEpoch | uncheckedRecoveryDrain
  deriving DecidableEq, Repr

inductive Step (v : Variant) : State → Part → Event → State → Prop where
  | queue (s : State) (effect : Effect) (live : s.available)
      (active : s.phase = .active effect.mode) (epoch : effect.epoch = s.epoch)
      (fresh : s.effects effect.id = none) :
      Step v s effect.kind.producer (.queue effect) (s.enqueue effect)
  | fence (s : State) (old target : Mode) (live : s.available)
      (active : s.phase = .active old) (different : target ≠ old) :
      Step v s .dispatch (.fence target) (s.fence old target)
  | commit (s : State) (effect : Effect) (live : s.available)
      (sent : s.effects effect.id = some effect) (uncommitted : s.receipts effect.id = none)
      (current : effect.epoch = s.epoch ∨ v = .uncheckedEpoch) :
      Step v s effect.kind.consumer (.commit effect) (s.recordCommit effect)
  | dispose (s : State) (old target : Mode) (effect : Effect) (d : Disposition)
      (live : s.available) (draining : s.phase = .draining old target)
      (queued : s.effects effect.id = some effect) (unrecorded : s.dispositions effect.id = none)
      (allowed : s.mayDispose effect d) :
      Step v s .dispatch (.dispose effect.id d) (s.recordDisposition effect.id d)
  | finishSwitch (s : State) (old target : Mode) (epoch : Nat)
      (live : s.available) (draining : s.phase = .draining old target) (current : epoch = s.epoch)
      (covered : s.covered ∨ (v = .uncheckedRecoveryDrain ∧ s.process = .recovered)) :
      Step v s .dispatch (.finishSwitch epoch target) { s with phase := .active target }
  | abortSwitch (s : State) (old target : Mode) (epoch : Nat)
      (live : s.available) (draining : s.phase = .draining old target) (current : epoch = s.epoch) :
      Step v s .dispatch (.abortSwitch epoch) { s with phase := .active old, epoch := s.epoch + 1 }
  | crash (s : State) (live : s.available) :
      Step v s .dispatch .crash { s with process := .crashed }
  | boot (s : State) (down : s.process = .crashed) :
      Step v s .dispatch .boot { s with process := .recovered }
  -- The merge train consumes Dispatch's prior authorization. This is not an
  -- effect commit and does not check the mode. Merge safety is separate.
  | landAuthorizedMerge (s : State) (effect : Effect) (authorizedAt : Nat)
      (recorded : s.effects effect.id = some effect) (kind : effect.kind = .mergeAuthorization)
      (authorized : s.receipts effect.id = some authorizedAt) (fresh : s.landed effect.id = none) :
      Step v s .agent (.landAuthorizedMerge effect.id) { s with landed := put s.landed effect.id (some ()) }

abbrev Path (v : Variant) := Fleet.Path (Step v)

-- Safety at the effect or mode commit, not whether a later snapshot happens
-- to contain a disposition. A duplicate disposition fails even if unchanged.
def OneDeciderStep (s : State) (event : Event) (t : State) : Prop :=
  match event with
  | .commit effect => effect.epoch = s.epoch ∧ s.phase = .active effect.mode ∧
      t.receipts effect.id = some s.epoch
  | .finishSwitch _ _ => ∀ id effect, s.effects id = some effect →
      ∃ d, s.dispositions id = some d ∧ t.dispositions id = some d
  | .dispose id d => s.dispositions id = none ∧ t.dispositions id = some d
  | _ => True

-- The single current epoch identifies one active decider. In particular,
-- the fence increments the epoch before the next decider becomes active.
def State.epochLedger (s : State) : Prop :=
  ∀ id effect, s.effects id = some effect →
    effect.epoch ≤ s.epoch ∧ (effect.epoch = s.epoch → s.phase = .active effect.mode)

private theorem epochLedger_step {v s t p e} (step : Step v s p e t)
    (before : s.epochLedger) : t.epochLedger := by
  cases step <;> try exact before
  case queue effect _ active epoch _ =>
    intro id other found
    by_cases same : id = effect.id
    · have eq : effect = other := Option.some.inj (by simpa [State.enqueue, put, same] using found)
      subst other
      change effect.epoch ≤ s.epoch ∧ (effect.epoch = s.epoch → s.phase = .active effect.mode)
      exact ⟨by omega, fun _ => active⟩
    · exact before id other (by simpa [State.enqueue, put, same] using found)
  case fence old target _ _ _ =>
    intro id effect found
    have le := (before id effect found).1
    change effect.epoch ≤ s.epoch + 1 ∧
      (effect.epoch = s.epoch + 1 → Phase.draining old target = .active effect.mode)
    exact ⟨by omega, fun eq => by omega⟩
  case finishSwitch old target _ _ draining _ _ =>
    intro id effect found
    obtain ⟨le, current⟩ := before id effect found
    refine ⟨le, fun eq => ?_⟩
    have impossible := current eq
    rw [draining] at impossible
    cases impossible
  case abortSwitch old _ _ _ _ _ =>
    intro id effect found
    have le := (before id effect found).1
    change effect.epoch ≤ s.epoch + 1 ∧
      (effect.epoch = s.epoch + 1 → Phase.active old = .active effect.mode)
    exact ⟨by omega, fun eq => by omega⟩

theorem epochLedger_on_path {v mode s} (path : Path v (initial mode) s) : s.epochLedger := by
  induction path with
  | initial =>
    intro id effect found
    cases found
  | next _ step ih => exact epochLedger_step step ih

theorem original_step_safe {mode s t p e} (reached : Path .original (initial mode) s)
    (step : Step .original s p e t) : OneDeciderStep s e t := by
  have ledger := epochLedger_on_path reached
  cases step <;> try exact True.intro
  case commit effect _ sent _ guard =>
    have epoch := guard.resolve_right (by intro impossible; cases impossible)
    exact ⟨epoch, (ledger effect.id effect sent).2 epoch, by simp [State.recordCommit, put]⟩
  case dispose _ _ effect d _ _ _ unrecorded _ =>
    exact ⟨unrecorded, by simp [State.recordDisposition, put]⟩
  case finishSwitch _ _ _ _ _ _ guard =>
    have covered := guard.resolve_right (by intro impossible; cases impossible.1)
    intro id effect found
    obtain ⟨d, disposition⟩ := covered id effect found
    exact ⟨d, disposition, disposition⟩

-- Explicit embedding of any finite original trace in the same transition
-- system with the independent observation checked at every step.
theorem original_path_safe {mode s} (path : Path .original (initial mode) s) :
    Fleet.Path (fun before p e after => Step .original before p e after ∧
      OneDeciderStep before e after) (initial mode) s := by
  induction path with
  | initial => exact .initial
  | next reached step ih => exact .next ih ⟨step, original_step_safe reached step⟩

private theorem keepsPriorRecord {T : Type} {rows : Table Nat T} {id key : Nat} {value new : T}
    (recorded : rows id = some value) (fresh : rows key = none) :
    put rows key (some new) id = some value := by
  by_cases same : id = key
  · rw [same, fresh] at recorded
    cases recorded
  · simpa [put, same] using recorded

theorem queuedEffectPersists {v s t p e id effect} (step : Step v s p e t)
    (queued : s.effects id = some effect) : t.effects id = some effect := by
  cases step <;> first | exact queued | exact keepsPriorRecord queued (by assumption)

private theorem queuedEffectPersistsAlongPath {v s t id effect} (path : Path v s t)
    (queued : s.effects id = some effect) : t.effects id = some effect := by
  induction path with
  | initial => exact queued
  | next _ step ih => exact queuedEffectPersists step ih

theorem Path.append {v a b c} (first : Path v a b) (rest : Path v b c) : Path v a c := by
  induction rest with
  | initial => exact first
  | next _ step ih => exact .next ih step

theorem dispositionPersists {v s t p e id d} (step : Step v s p e t)
    (recorded : s.dispositions id = some d) : t.dispositions id = some d := by
  cases step <;> first | exact recorded | exact keepsPriorRecord recorded (by assumption)

theorem dispositionPersistsAlongPath {v s t id d} (path : Path v s t)
    (recorded : s.dispositions id = some d) : t.dispositions id = some d := by
  induction path with
  | initial => exact recorded
  | next _ step ih => exact dispositionPersists step ih

-- An effect known at any earlier point (including the fence) cannot be
-- forgotten by a crash or by later ledger writes before the switch commits.
theorem outstandingEffectHasDispositionBeforeSwitch {mode first s t oldEpoch target id effect}
    (reached : Path .original (initial mode) first) (since : Path .original first s)
    (queued : first.effects id = some effect)
    (switch : Step .original s .dispatch (.finishSwitch oldEpoch target) t) :
    ∃ d, s.dispositions id = some d ∧ t.dispositions id = some d := by
  exact original_step_safe (Path.append reached since) switch id effect
    (queuedEffectPersistsAlongPath since queued)

private theorem disposeRecordsFresh {v s t p id d} (step : Step v s p (.dispose id d) t) :
    s.dispositions id = none ∧ t.dispositions id = some d := by
  cases step
  exact ⟨by assumption, by simp [State.recordDisposition, put]⟩

-- This is temporal at-most-once: even after a nonempty intervening trace, the
-- same identifier cannot get a second disposition, not even the same value.
theorem dispositionCannotBeRecordedTwice {v s a b t id d next}
    (record : Step v s .dispatch (.dispose id d) a) (between : Path v a b) :
    ¬ Step v b .dispatch (.dispose id next) t := by
  have written := (disposeRecordsFresh record).2
  have persists := dispositionPersistsAlongPath between written
  intro duplicate
  have empty := (disposeRecordsFresh duplicate).1
  rw [empty] at persists
  cases persists

private def queuedStart : Effect := ⟨0, .start, .a1, 0⟩
private def startQueued := (initial .a1).enqueue queuedStart
private def startFenced := startQueued.fence .a1 .a2
private def startCancelled := startFenced.recordDisposition queuedStart.id .cancelled
private def switched : State := { startCancelled with phase := .active .a2 }
private def lateStart := switched.recordCommit queuedStart
private def crashed : State := { startFenced with process := .crashed }
private def rebooted : State := { crashed with process := .recovered }
private def lostDisposition : State := { rebooted with phase := .active .a2 }

private theorem availableRunning {s : State} (h : s.process = .running) : s.available := by
  intro down
  rw [h] at down
  cases down

private theorem availableRecovered {s : State} (h : s.process = .recovered) : s.available := by
  intro down
  rw [h] at down
  cases down

private theorem fencedPrefix (v : Variant) : Path v (initial .a1) startFenced := by
  have queue : Step v (initial .a1) .daemon (.queue queuedStart) startQueued :=
    .queue (initial .a1) queuedStart (availableRunning rfl) rfl rfl rfl
  exact .next (.next .initial queue)
    (.fence startQueued .a1 .a2 (availableRunning rfl) rfl (by decide))

private theorem oneEffectCovered {s : State} (entry : Effect) (d : Disposition)
    (effects : s.effects = put (fun _ => none) entry.id (some entry))
    (recorded : s.dispositions entry.id = some d) : s.covered := by
  intro id effect found
  by_cases same : id = entry.id
  · rw [same]
    exact ⟨d, recorded⟩
  · simp [effects, put, same] at found

private theorem switchedPrefix (v : Variant) : Path v (initial .a1) switched := by
  have dispose : Step v startFenced .dispatch (.dispose queuedStart.id .cancelled) startCancelled :=
    .dispose startFenced .a1 .a2 queuedStart .cancelled (availableRunning rfl) rfl rfl rfl rfl
  exact .next (.next (fencedPrefix v) dispose)
    (.finishSwitch startCancelled .a1 .a2 1 (availableRunning rfl) rfl rfl
      (Or.inl (oneEffectCovered queuedStart .cancelled rfl rfl)))

private theorem rebootedPrefix (v : Variant) : Path v (initial .a1) rebooted :=
  .next (.next (fencedPrefix v) (.crash startFenced (availableRunning rfl))) (.boot crashed rfl)

-- Both variants take the same valid original setup steps. Cancelling the
-- request leaves a packet already sent to the consumer; only the commit fence
-- makes that stale packet harmless. The bad step actually records the start.
theorem uncheckedEpoch_lateA1Start :
    Path .original (initial .a1) switched ∧ Path .uncheckedEpoch (initial .a1) lateStart ∧
    Step .uncheckedEpoch switched .daemon (.commit queuedStart) lateStart ∧
    ¬ OneDeciderStep switched (.commit queuedStart) lateStart := by
  have commit : Step .uncheckedEpoch switched .daemon (.commit queuedStart) lateStart :=
    .commit switched queuedStart (availableRunning rfl) rfl rfl (Or.inr rfl)
  refine ⟨switchedPrefix _, .next (switchedPrefix _) commit, commit, ?_⟩
  intro safe
  have stale : (0 : Nat) = 1 := safe.1
  cases stale

-- The reboot leaves the queued effect and the still-absent disposition in
-- the durable ledger. Only the mutated switch step skips that missing record.
theorem uncheckedRecoveryDrain_switchesWithoutDisposition :
    Path .original (initial .a1) rebooted ∧
    Path .uncheckedRecoveryDrain (initial .a1) lostDisposition ∧
    Step .uncheckedRecoveryDrain rebooted .dispatch (.finishSwitch 1 .a2) lostDisposition ∧
    ¬ OneDeciderStep rebooted (.finishSwitch 1 .a2) lostDisposition := by
  have switch : Step .uncheckedRecoveryDrain rebooted .dispatch (.finishSwitch 1 .a2) lostDisposition :=
    .finishSwitch rebooted .a1 .a2 1 (availableRecovered rfl) rfl rfl (Or.inr ⟨rfl, rfl⟩)
  refine ⟨rebootedPrefix _, .next (rebootedPrefix _) switch, switch, ?_⟩
  intro safe
  obtain ⟨d, missing, _⟩ := safe queuedStart.id queuedStart rfl
  change (none : Option Disposition) = some d at missing
  cases missing

theorem original_resumesUnfinishedDrain :
    ∃ finished, Path .original (initial .a1) finished ∧ finished.phase = .active .a2 ∧
      finished.dispositions queuedStart.id = some .cancelled := by
  let recovered := rebooted.recordDisposition queuedStart.id .cancelled
  have dispose : Step .original rebooted .dispatch (.dispose queuedStart.id .cancelled) recovered :=
    .dispose _ .a1 .a2 queuedStart .cancelled (availableRecovered rfl) rfl rfl rfl rfl
  have switch : Step .original recovered .dispatch (.finishSwitch 1 .a2)
      { recovered with phase := .active .a2 } :=
    .finishSwitch recovered .a1 .a2 1 (availableRecovered rfl) rfl rfl
      (Or.inl (oneEffectCovered queuedStart .cancelled rfl rfl))
  exact ⟨_, .next (.next (rebootedPrefix _) dispose) switch, rfl, rfl⟩

private def authorization : Effect := ⟨0, .mergeAuthorization, .a1, 0⟩

theorem original_preFenceAuthorizationCanLandAfterSwitch :
    ∃ before after, Path .original (initial .a1) before ∧ before.phase = .active .a2 ∧
      before.epoch = 1 ∧ before.receipts authorization.id = some 0 ∧
      Step .original before .agent (.landAuthorizedMerge authorization.id) after ∧
      after.landed authorization.id = some () := by
  let queued := (initial .a1).enqueue authorization
  let allowed := queued.recordCommit authorization
  let fenced := allowed.fence .a1 .a2
  let recorded := fenced.recordDisposition authorization.id .completed
  let before : State := { recorded with phase := .active .a2 }
  have queue : Step .original (initial .a1) .dispatch (.queue authorization) queued :=
    .queue (initial .a1) authorization (availableRunning rfl) rfl rfl rfl
  have authorize : Step .original queued .dispatch (.commit authorization) allowed :=
    .commit queued authorization (availableRunning rfl) rfl rfl (Or.inl rfl)
  have fence : Step .original allowed .dispatch (.fence .a2) fenced :=
    .fence allowed .a1 .a2 (availableRunning rfl) rfl (by decide)
  have dispose : Step .original fenced .dispatch (.dispose authorization.id .completed) recorded :=
    .dispose fenced .a1 .a2 authorization .completed (availableRunning rfl) rfl rfl rfl
      ⟨0, rfl, show 0 < 1 from by decide⟩
  have switch : Step .original recorded .dispatch (.finishSwitch 1 .a2) before :=
    .finishSwitch recorded .a1 .a2 1 (availableRunning rfl) rfl rfl
      (Or.inl (oneEffectCovered authorization .completed rfl rfl))
  exact ⟨before, _, .next (.next (.next (.next (.next .initial queue) authorize) fence) dispose) switch,
    rfl, rfl, rfl, .landAuthorizedMerge before authorization 0 rfl rfl rfl rfl, rfl⟩

end Engine.V7.OpaqueModeDrain
