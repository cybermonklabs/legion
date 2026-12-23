import Engine.Proofs.R9A.LaunchStampFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def Clean (s : NativeDrain.State) (i id : Nat) : Prop :=
  (s.rows i).receipts (.start, id) = none ∧ (s.rows i).dispositions (.start, id) = none

private def UnsentCoordinate (f : TimedFleet.State) (i id : Nat) : Prop :=
  f.sent id = none ∧ (f.starts id = none ∨ ∃ ticket, f.pending id ticket ∧ ticket.key.issue = i)

private theorem cleanIfSame {s t : NativeDrain.State} {i id} (same : (t.rows i) = (s.rows i))
    (before : Clean s i id) : Clean t i id := by simpa only [Clean, same] using before

private theorem noCaptureWithoutSend (f g : TimedFleet.State) (e : TimedFleet.Event) (i id : Nat)
    (unsent : g.sent id = none) : NativeDrain.captureCommit f g e i (.start, id) = false := by
  cases e <;> try rfl
  case send other => simp [NativeDrain.captureCommit, unsent]
  case base action =>
    cases action <;> try rfl
    case engine a => cases a <;> first | rfl | cases ‹Engine.V6.Event› <;> rfl
    case admission a => cases a <;> rfl
    case work a => cases a <;> rfl
    case terminal a => cases a <;> rfl

private theorem fleetClean (s : NativeDrain.State) (f g : TimedFleet.State) (e : TimedFleet.Event) (i id : Nat)
    (unsent : g.sent id = none) (before : Clean s i id) : Clean (s.afterFleet f e g) i id := by
  refine ⟨?_, before.2⟩
  change (if NativeDrain.captureCommit f g e i (.start, id) then _ else _) = none
  rw [noCaptureWithoutSend f g e i id unsent]
  exact before.1

private theorem captureClean (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : TimedFleet.Event) (i id : Nat)
    (unsent : g.sent id = none) (before : Clean s.drain i id) : Clean (s.captureFleet f e g).drain i id := by
  unfold RuleRunner.NativeState.captureFleet
  split
  · exact fleetClean s.drain f g e i id unsent before
  · exact before

private theorem gapCaptureClean (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : GapControls.Event) (i id : Nat)
    (unsent : g.sent id = none) (before : Clean s.drain i id) : Clean (s.captureGap f e g).drain i id := by
  unfold RuleRunner.NativeState.captureGap
  split
  · exact before
  · cases e <;> first | exact before | exact captureClean s f g _ i id unsent before

private theorem grantHandoverClean (s : NativeDrain.State) (f : TimedFleet.State) (j i id : Nat)
    (target : OpaqueModeDrain.Mode) (epoch : Nat) (before : Clean s i id) :
    Clean (s.handoverGrants f j target epoch) i id := by
  by_cases same : i = j
  · subst j
    have different : (.start, id) ≠ s.oldGrantAddr f i id := by intro h; cases congrArg Prod.fst h
    exact ⟨by simpa only [NativeDrain.State.handoverGrantKeepsReceipts] using before.1,
      by simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, different] using before.2⟩
  · exact cleanIfSame (by simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same]) before

private theorem attachedClean (s : RuleRunner.NativeState) (f : TimedFleet.State) (j i id : Nat)
    (t : OpaqueModeDrain.State) (e : OpaqueModeDrain.Event) (before : Clean s.drain i id) :
    Clean (s.afterAttachedMode f j t e).drain i id := by
  have switched : Clean (s.drain.switchAttachedGrants f j t e) i id := by
    cases e <;> try exact before
    case finishSwitch => exact grantHandoverClean _ _ _ _ _ _ _ before
    case abortSwitch =>
      unfold NativeDrain.State.switchAttachedGrants
      cases t.phase <;> first | exact before | exact grantHandoverClean _ _ _ _ _ _ _ before
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    split <;> exact switched
  · exact before

private theorem otherDisposeClean {s : NativeDrain.State} {i id j a disposition}
    (elsewhere : j ≠ i ∨ a ≠ (.start, id)) (before : Clean s i id) :
    Clean (s.setRows j ((s.rows j).dispose a disposition)) i id := by
  by_cases same : i = j
  · subst j
    have diff := elsewhere.resolve_left (fun h => h rfl)
    exact ⟨by simpa [NativeDrain.State.setRows, NativeDrain.Rows.dispose] using before.1,
      by simpa [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, Ne.symm diff] using before.2⟩
  · exact cleanIfSame (by simp [NativeDrain.State.setRows, same]) before

private theorem startAddressCannotUseGenericDispose {s : NativeDrain.State} {f : TimedFleet.State} {i id j a e}
    (coordinate : UnsentCoordinate f i id) (noEffect : f.starts id = none → (s.rows i).effects (.start, id) = none)
    (openRow : NativeDrain.Open s j a e) (noLive : NativeDrain.NoLiveStart f j a) : j ≠ i ∨ a ≠ (.start, id) := by
  by_cases atIssue : j = i
  · subst j
    right
    intro atAddress
    subst a
    rcases coordinate.2 with unused | ⟨ticket, pending, belongs⟩
    · cases (noEffect unused).symm.trans openRow.1
    · exact noLive (Or.inl rfl) ticket pending belongs
  · exact Or.inl atIssue

private theorem drainClean {s t : NativeDrain.State} {f g p e i id}
    (step : NativeDrain.Step s f p e t g) (prior : UnsentCoordinate f i id) (after : UnsentCoordinate g i id)
    (noEffect : f.starts id = none → (s.rows i).effects (.start, id) = none) (before : Clean s i id) :
    Clean t i id := by
  cases step <;> try exact before
  case fleet => exact fleetClean _ _ _ _ _ _ after.1 before
  case authorizeStartCancellation =>
    expose_names
    by_cases same : i = i_1 <;> simpa [Clean, NativeDrain.State.setRows, same] using before
  case cancelStart =>
    expose_names
    apply otherDisposeClean _ before
    by_cases atIssue : i_1 = i
    · subst i
      right
      intro addr
      have same : id_1 = id := congrArg Prod.snd addr
      subst id
      rcases after.2 with unused | ⟨other, still, _⟩
      · cases unused.symm.trans pending.1
      · have retired : (put f.results id_1 (some (StartResult.obsolete f.now))) id_1 = none := still.2.1
        simp [put] at retired
    · exact Or.inl atIssue
  case cancel =>
    expose_names
    exact otherDisposeClean (startAddressCannotUseGenericDispose prior noEffect openRow.1 noLiveStart) before
  case complete =>
    expose_names
    apply otherDisposeClean _ before
    by_cases atIssue : i_1 = i
    · subst i_1
      right
      intro atAddr
      subst a
      cases before.1.symm.trans receipt
    · exact Or.inl atIssue
  case transfer =>
    expose_names
    have elsewhere := startAddressCannotUseGenericDispose prior noEffect openRow.1 noLiveStart
    by_cases same : i = i_1
    · subst i
      have other := elsewhere.resolve_left (fun unequal => unequal rfl)
      exact ⟨by simpa [Clean, NativeDrain.State.setRows, NativeDrain.Rows.dispose] using before.1,
        by simpa [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, Ne.symm other] using before.2⟩
    · exact cleanIfSame (by simp [NativeDrain.State.setRows, same]) before
  case finishSwitch => exact grantHandoverClean _ _ _ _ _ _ _ before
  case abortSwitch => exact grantHandoverClean _ _ _ _ _ _ _ before

private theorem stepClean {s t : RuleRunner.State} {p e i id}
    (move : RuleRunner.Step Original s p e t) (prior : UnsentCoordinate s.fleet i id) (after : UnsentCoordinate t.fleet i id)
    (noEffect : s.fleet.starts id = none → (s.native.drain.rows i).effects (.start, id) = none)
    (before : Clean s.native.drain i id) : Clean t.native.drain i id := by
  cases move <;> first
  | exact before
  | exact captureClean _ _ _ _ i id after.1 before
  | exact gapCaptureClean _ _ _ _ i id after.1 before
  | skip
  case mode => exact attachedClean _ _ _ i id _ _ before
  case drain => exact drainClean (by assumption) prior after noEffect before
  case ingress => cases ‹RuleRunner.Ingress› <;> exact before
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact before
  all_goals cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

/-- Before any send or exact pending exit the start address has no receipt
or disposition. At other numeric addresses the drain may continue editing
its own rows. -/
theorem unsentStartAddressRemainsOpen (r : Runner Original) (boot : Boots r) (n i id : Nat)
    (alive : ∀ m ≤ n, (timed (r.state m)).sent id = none ∧
      ((timed (r.state m)).starts id = none ∨ ∃ ticket, (timed (r.state m)).pending id ticket ∧ ticket.key.issue = i)) :
    ((r.state n).native.drain.rows i).receipts (.start, id) = none ∧
      ((r.state n).native.drain.rows i).dispositions (.start, id) = none := by
  change Clean (r.state n).native.drain i id
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank]
    exact ⟨rfl, rfl⟩
  | succ n old =>
    have prior := old (fun m earlier => alive m (Nat.le_trans earlier (Nat.le_succ _)))
    cases tag : r.senderEvent n with
    | some action => rwa [((r.senderMoveAt n action).mp tag).2.1]
    | none =>
      have valid := r.valid n
      rw [tag] at valid
      exact stepClean (by simpa only [Runner.policy, ite_self] using valid.1)
        (alive n (Nat.le_succ _)) (alive (n+1) (Nat.le_refl _)) (unusedLaunchAddresses r boot n i id).1 prior

#print axioms unsentStartAddressRemainsOpen

end Engine.V7.Contracts.Proofs.R9A
