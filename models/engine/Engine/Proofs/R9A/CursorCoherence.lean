import Engine.Proofs.R9A.ActiveEpoch
import Engine.Proofs.R9A.ReleaseService
import Engine.Proofs.Ownership.Frames

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private abbrev snapshots (f : TimedFleet.State) := (GapControls.Snapshot.read f).issues

private def CursorOK (f : TimedFleet.State) (c : GapControls.Cursor) : Prop :=
  c.acknowledged ≤ c.published ∧
  (c.acknowledged = c.published → c.observed.issues = snapshots f) ∧
  (c.acknowledged + 1 = c.published → ∀ key, f.current key →
    ∃ status, c.observed.issues key.issue = some (status, key.epoch))

/-- Replay agrees exactly at the acknowledged publication. If there is just
one unread publication, the run key of every currently active issue is
still known; a create, stop or close cannot introduce an active new key. -/
def RunViewCoherent (s : RuleRunner.State) : Prop :=
  ∀ c, s.gap = some c → CursorOK s.fleet c

def CursorKnowsKey (s : RuleRunner.State) (key : EscalationKey) : Prop :=
  ∀ c, s.gap = some c → ∃ status, c.observed.issues key.issue = some (status, key.epoch)

private def published (c : GapControls.Cursor) : GapControls.Cursor :=
  { c with published := c.published + 1 }

private inductive CursorUpdate (s t : RuleRunner.State) : Prop where
  | absent (noneAfter : t.gap = none)
  | held (same : t.gap = s.gap) (rows : snapshots t.fleet = snapshots s.fleet)
  | disconnected (before : s.gap = some c) (after : t.gap = some { c with connected := false })
      (rows : snapshots t.fleet = snapshots s.fleet)
  | publish (after : t.gap = s.gap.map published)
      (back : ActiveEpochBack (world s).dispatch.issues (world t).dispatch.issues)
  | refresh (sync : ∀ c, t.gap = some c → c.acknowledged = c.published ∧ c.observed.issues = snapshots t.fleet)

private theorem freshViewsCurrent {f : TimedFleet.State} {c : GapControls.Cursor} {key : EscalationKey}
    (seen : c.observed.issues = snapshots f) (current : f.current key) :
    ∃ status, c.observed.issues key.issue = some (status, key.epoch) := by
  obtain ⟨row, found, keyed, _⟩ := current
  have epoch : key.epoch = row.row.basis.epoch := congrArg EscalationKey.epoch keyed
  refine ⟨row.row.status, ?_⟩
  rw [seen, epoch]
  change (Option.map (fun x : Issue => (x.row.status, x.row.basis.epoch))
    (f.fleet.engine.world.dispatch.issues key.issue)) = _
  rw [found] <;> rfl

private theorem sameRowsTransfer {s t : TimedFleet.State} (same : snapshots t = snapshots s)
    {key : EscalationKey} (current : t.current key) : s.current key := by
  obtain ⟨row, found, exactKey, active⟩ := current
  have obs := congrFun same key.issue
  change (Option.map (fun x : Issue => (x.row.status, x.row.basis.epoch))
    (t.fleet.engine.world.dispatch.issues key.issue)) =
      Option.map (fun x : Issue => (x.row.status, x.row.basis.epoch))
        (s.fleet.engine.world.dispatch.issues key.issue) at obs
  rw [found] at obs
  cases prior : s.fleet.engine.world.dispatch.issues key.issue with
  | none => rw [prior] at obs; cases obs
  | some old =>
    rw [prior] at obs
    have stamp : (row.row.status, row.row.basis.epoch) = (old.row.status, old.row.basis.epoch) := Option.some.inj obs
    have status : row.row.status = old.row.status := congrArg Prod.fst stamp
    have epoch : row.row.basis.epoch = old.row.basis.epoch := congrArg Prod.snd stamp
    refine ⟨old, prior, exactKey.trans ?_, ?_⟩
    · exact congrArg (EscalationKey.mk key.issue) epoch
    · simpa only [Issue.active, ← status] using active

private theorem CursorUpdate.keepsCoherent {s t : RuleRunner.State} (step : CursorUpdate s t)
    (okay : RunViewCoherent s) : RunViewCoherent t := by
  intro after found
  cases step with
  | absent noneAfter => cases noneAfter.symm.trans found
  | held same rows =>
    have old := okay after (same.symm.trans found)
    exact ⟨old.1, fun atHead => (old.2.1 atHead).trans rows.symm,
      fun behind key current => old.2.2 behind key (sameRowsTransfer rows current)⟩
  | disconnected previous changed rows =>
    cases Option.some.inj (changed.symm.trans found)
    have old := okay _ previous
    exact ⟨old.1, fun atHead => (old.2.1 atHead).trans rows.symm,
      fun behind key current => old.2.2 behind key (sameRowsTransfer rows current)⟩
  | publish equality back =>
    cases prior : s.gap with
    | none => simp [equality, prior] at found
    | some before =>
      have same : published before = after := Option.some.inj ((by simpa only [equality, prior, Option.map_some] using found))
      subst after
      have old := okay before prior
      refine ⟨Nat.le_succ_of_le old.1, ?_, ?_⟩
      · intro impossible
        change before.acknowledged = before.published + 1 at impossible
        have bound := old.1
        omega
      · intro behind key current
        obtain ⟨row, found, keyed, active⟩ := current
        obtain ⟨previous, stored, epoch⟩ := back key.issue row found active
        have previousRead := old.2.1 (Nat.succ.inj behind)
        have keyEpoch : key.epoch = row.row.basis.epoch := congrArg EscalationKey.epoch keyed
        refine ⟨previous.row.status, ?_⟩
        change before.observed.issues key.issue = _
        rw [previousRead, keyEpoch, ← epoch]
        change (Option.map (fun x : Issue => (x.row.status, x.row.basis.epoch))
          ((world s).dispatch.issues key.issue)) = _
        rw [stored] <;> rfl
  | refresh sync =>
    obtain ⟨head, exactView⟩ := sync after found
    refine ⟨Nat.le_of_eq head, fun _ => exactView, ?_⟩
    intro impossible
    omega

private theorem CursorUpdate.keepsKey {s t : RuleRunner.State} (step : CursorUpdate s t)
    {key : EscalationKey} (current : t.fleet.current key) (known : CursorKnowsKey s key) : CursorKnowsKey t key := by
  intro after found
  cases step with
  | absent noneAfter => cases noneAfter.symm.trans found
  | held same _ => exact known after (same.symm.trans found)
  | disconnected previous changed _ =>
    cases Option.some.inj (changed.symm.trans found)
    have seen := known _ previous
    exact seen
  | publish equality _ =>
    cases prior : s.gap with
    | none => simp [equality, prior] at found
    | some before =>
      have same : published before = after := Option.some.inj ((by simpa only [equality, prior, Option.map_some] using found))
      subst after
      exact known before prior
  | refresh sync => exact freshViewsCurrent (sync after found).2 current

private theorem rowsOwned {f g : TimedFleet.State} {p e} (actual : TimedFleet.Step f p e g)
    (notDispatch : p ≠ .dispatch) : snapshots g = snapshots f := by
  have frame : g.fleet.engine.world.dispatch.issues = f.fleet.engine.world.dispatch.issues :=
    writesOnlyOwnedFacts actual (.core .issue) notDispatch
  funext issue
  change Option.map _ (g.fleet.engine.world.dispatch.issues issue) =
    Option.map _ (f.fleet.engine.world.dispatch.issues issue)
  rw [frame]

private theorem rowsToBack {s t : RuleRunner.State} (same : snapshots t.fleet = snapshots s.fleet) :
    ActiveEpochBack (world s).dispatch.issues (world t).dispatch.issues := by
  intro i row found active
  let key := row.key i
  obtain ⟨previous, stored, equal, _⟩ := sameRowsTransfer same (key := key) ⟨row, found, rfl, active⟩
  exact ⟨previous, stored, congrArg EscalationKey.epoch equal.symm⟩

private theorem maybePublished {s t : RuleRunner.State} (p : Part)
    (after : t.gap = s.gap.map fun c => { c with published := if p = .dispatch then c.published + 1 else c.published })
    (rows : snapshots t.fleet = snapshots s.fleet) : CursorUpdate s t := by
  by_cases dispatch : p = .dispatch
  · exact .publish (by rw [after]; simp only [ite_eq_left dispatch] <;> rfl) (rowsToBack rows)
  · exact .held (by simp [after, dispatch]) rows

private theorem gapUpdate {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p (.gap e) t) :
    CursorUpdate s t := by
  cases step
  cases ‹GapControls.Step _ _ _ _ _›
  case native =>
    expose_names
    by_cases dispatch : p = .dispatch
    · exact .publish (by simp only [tracked, Option.map_some, GapControls.State.afterFleet,
        GapControls.Cursor.withFleet, GapControls.State.cursor, ite_eq_left dispatch, published]) (timedActiveEpochBack actual)
    · exact .held (by simp only [tracked, GapControls.State.afterFleet, GapControls.Cursor.withFleet,
        GapControls.State.cursor, ite_eq_right dispatch]) (rowsOwned actual dispatch)
  case disconnect => exact .disconnected (by assumption) rfl rfl
  case receive =>
    refine .refresh (fun c found => ?_)
    cases Option.some.inj found
    exact ⟨rfl, rfl⟩
  case reconnect =>
    refine .refresh (fun c found => ?_)
    cases Option.some.inj found
    exact ⟨rfl, rfl⟩
  case skipSnapshot => contradiction
  case retire => exact .held (by rw [show s.gap = some _ from by assumption]; rfl) (rowsOwned (by assumption) (by decide))
  case gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem changeRunRows {f g : TimedFleet.State} {i : IssueId} {x y : Issue}
    (found : (NativeDrain.world f).dispatch.issues i = some x)
    (written : (NativeDrain.world g).dispatch.issues = put (NativeDrain.world f).dispatch.issues i (some y))
    (status : y.row.status = x.row.status) (epoch : y.row.basis.epoch = x.row.basis.epoch) :
    snapshots g = snapshots f := by
  funext j
  change Option.map _ ((NativeDrain.world g).dispatch.issues j) = Option.map _ ((NativeDrain.world f).dispatch.issues j)
  rw [written]
  by_cases same : j = i
  · subst j; simp [put, found, status, epoch]
  · simp [put, same]

private theorem concludedRows {flag s t f next p event}
    (step : NativeFinalization.StepWith flag s f p event t next) : snapshots next = snapshots f := by
  cases step <;> try rfl
  case select =>
    expose_names
    exact changeRunRows found rfl rfl rfl
  case observeOpen =>
    expose_names
    unfold NativeFinalization.observeOpenFleet
    split <;> first | rfl | exact changeRunRows found rfl rfl rfl
  case approve =>
    expose_names
    exact changeRunRows found rfl rfl rfl
  case record =>
    expose_names
    unfold NativeFinalization.recordFleet
    split <;> first | rfl | exact changeRunRows found rfl rfl rfl

private theorem originalCursorUpdate {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    CursorUpdate s t := by
  cases step <;> try exact CursorUpdate.held rfl rfl
  case fleet => exact .absent (by assumption)
  case admission => exact .absent (by assumption)
  case parent => exact .absent (by assumption)
  case gap => exact gapUpdate (RuleRunner.Step.gap _ (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption))
  case mode =>
    expose_names
    obtain ⟨row, found, _, _⟩ := observes
    let updated := { row with modeEpoch := t.epoch, stepless := RuleRunner.modeIsA2 t }
    refine maybePublished _ rfl (changeRunRows (y := updated) found ?_ rfl rfl)
    change put _ _ (((NativeDrain.world s.fleet).dispatch.issues issue).map _) = _
    have stored : (NativeDrain.world s.fleet).dispatch.issues issue = some row := found
    rw [stored] <;> rfl
  case acceptReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact .held rfl rfl
  case recoverReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact .held rfl rfl
  case applyStop =>
    cases prior : s.gap with
    | none => exact .absent (by simp [RuleRunner.Rules.stopGap, prior])
    | some cursor =>
      cases online : cursor.connected with
      | true => exact .held (by simp [RuleRunner.Rules.stopGap, prior, online]) rfl
      | false =>
        refine .refresh (fun c found => ?_)
        have same : (cursor.withFleet s.fleet).reconcile.cursor = c := Option.some.inj (by
          simpa [RuleRunner.Rules.stopGap, prior, online, Original] using found)
        subst c
        exact ⟨rfl, rfl⟩
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | contradiction
    | exact .held rfl rfl
    | exact .publish rfl (rowsToBack rfl)
    | skip
    case cancelStart => exact maybePublished .daemon rfl rfl
    case cancelWorkerReservation =>
      expose_names
      cases successor <;> exact .publish rfl (rowsToBack rfl)
    all_goals
      expose_names
      exact .publish rfl (rowsToBack (changeRunRows found rfl rfl rfl))
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> exact .held rfl rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact .held rfl rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact .held rfl rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact .held rfl rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with accepted | ⟨_, rfl⟩
    · exact .held rfl (concludedRows accepted)
    · exact .held rfl rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact .held rfl rfl
    case delivery => contradiction
    case check =>
      expose_names
      exact .held rfl (changeRunRows found rfl rfl rfl)
    case finalized =>
      expose_names
      have frames := concludedRows recorded
      exact .held rfl frames
  case finalization => exact .held rfl (concludedRows (by assumption))
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact .publish rfl (timedActiveEpochBack (Audit.originalStep (by assumption)))
    · exact .publish rfl (rowsToBack rfl)
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  all_goals cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem cursorUpdateAt (r : Runner Original) (n : Nat) : CursorUpdate (r.state n) (r.state (n + 1)) := by
  cases tag : r.senderEvent n with
  | some action =>
    rw [((r.senderMoveAt n action).mp tag).2.1]
    exact .held rfl rfl
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact originalCursorUpdate (by simpa only [Runner.policy, ite_self] using valid.1)

theorem bootedRunViewCoherent (r : Runner Original) (boot : Boots r) (n : Nat) : RunViewCoherent (r.state n) := by
  induction n with
  | zero =>
    obtain ⟨_, _, initial, _⟩ := boot
    intro c found
    have same := initial c found
    change c = (GapControls.initial (r.state 0).fleet).cursor at same
    subst c
    refine ⟨Nat.le_refl _, fun _ => rfl, ?_⟩
    intro no
    cases no
  | succ n old => exact (cursorUpdateAt r n).keepsCoherent old

theorem currentKeyViewPersists (r : Runner Original) (n m : Nat) (key : EscalationKey)
    (after : n ≤ m) (known : CursorKnowsKey (r.state n) key)
    (current : ∀ j, n ≤ j → j ≤ m → (timed (r.state j)).current key) : CursorKnowsKey (r.state m) key := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le after
  clear after
  induction d with
  | zero => exact known
  | succ d prior =>
    exact (cursorUpdateAt r (n + d)).keepsKey (current _ (by omega) (by omega))
      (prior (fun j lower upper => current j lower (by omega)))

theorem staleCurrentViewNeedsReconnect (r : Runner Original) (boot : Boots r) (n : Nat) (key : EscalationKey)
    (current : (timed (r.state n)).current key) (stale : ¬ CursorKnowsKey (r.state n) key) :
    ∃ c, (r.state n).gap = some c ∧ c.acknowledged + 1 < c.published := by
  classical
  cases attached : (r.state n).gap with
  | none => exact (stale (fun _ found => by rw [attached] at found; cases found)).elim
  | some c =>
    have incoherent : ¬ ∃ status, c.observed.issues key.issue = some (status, key.epoch) :=
      fun found => stale (fun other atCursor => Option.some.inj (attached.symm.trans atCursor) ▸ found)
    have ⟨bound, equal, next⟩ := bootedRunViewCoherent r boot n c attached
    have differs : c.acknowledged ≠ c.published := fun head => incoherent (freshViewsCurrent (equal head) current)
    have notNext : c.acknowledged + 1 ≠ c.published := fun one => incoherent (next one key current)
    exact ⟨c, rfl, by omega⟩

/-- A stable active run eventually has its exact key in the cursor.
Misreading an active run takes more than one unread publication, so the
real reconnect service applies without assuming ordinary-feed service. -/
theorem stableCurrentEventuallyVisible (r : Runner Original) (boot : Boots r) (envoy : EnvoyService r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits) (n : Nat) (key : EscalationKey)
    (current : ∀ m ≥ n, (timed (r.state m)).current key)
    (keeps : ∀ m ≥ n, (r.state m).keepsMode (timed (r.state m))) :
    ∃ begin ≥ n, ∀ m ≥ begin, CursorKnowsKey (r.state m) key := by
  have someView : ∃ begin ≥ n, CursorKnowsKey (r.state begin) key := by
    apply Classical.byContradiction
    intro never
    have atConfig (k : Nat) := (r.configurationIsImmutable k).trans configured
    obtain ⟨m, after, _, mark, event⟩ := envoy.2.2.1 n (by
      intro k lower
      obtain ⟨j, later, quiet⟩ := Proofs.R9.nextQuietSample r limits k atConfig
      have ge := Nat.le_trans lower later
      obtain ⟨c, found, behind⟩ := staleCurrentViewNeedsReconnect r boot j key (current j ge)
        (fun known => never ⟨j, ge, known⟩)
      obtain ⟨mark, after, step, urgent⟩ :=
        reconnectOrCatchupEnabled _ c found (Or.inr behind) (keeps j ge) quiet
      have plain : r.policy j = Original := by simp [Runner.policy]
      exact ⟨j, later, _, after, ⟨mark, rfl⟩, plain.symm ▸ step, plain.symm ▸ urgent⟩)
    obtain ⟨_, c, _, found, _, _, observed⟩ := Ownership.replaySnapshot r m mark event
    apply never
    refine ⟨m + 1, Nat.le_trans after (Nat.le_succ _), fun cursor known => ?_⟩
    have same : c = cursor := Option.some.inj (found.symm.trans known)
    subst cursor
    exact freshViewsCurrent (congrArg GapControls.Snapshot.issues observed) (current m after)
  obtain ⟨begin, after, seen⟩ := someView
  exact ⟨begin, after, fun m lower => currentKeyViewPersists r begin m key lower seen
    (fun j later _ => current j (Nat.le_trans after later))⟩

#print axioms stableCurrentEventuallyVisible

#print axioms RunViewCoherent
#print axioms CursorKnowsKey
#print axioms bootedRunViewCoherent
#print axioms currentKeyViewPersists
#print axioms staleCurrentViewNeedsReconnect

end Engine.V7.Contracts.Proofs.R9A
