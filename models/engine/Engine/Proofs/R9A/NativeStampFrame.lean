import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private structure KeepsAddress (s t : NativeDrain.State) (i : IssueId) (a : NativeDrain.Addr) : Prop where
  effect : ∀ effect, (s.rows i).effects a = some effect → (t.rows i).effects a = some effect
  receipt : ∀ effect stamp, (s.rows i).effects a = some effect → (s.rows i).receipts a = some stamp →
    (t.rows i).receipts a = some stamp
  unresolved : (t.rows i).dispositions a = none → (s.rows i).dispositions a = none

private theorem KeepsAddress.thenKeep {s t u : NativeDrain.State} {i a}
    (first : KeepsAddress s t i a) (second : KeepsAddress t u i a) : KeepsAddress s u i a :=
  ⟨fun e known => second.effect e (first.effect e known),
    fun e stamp found recorded => second.receipt e stamp (first.effect e found) (first.receipt e stamp found recorded),
    fun absent => first.unresolved (second.unresolved absent)⟩

private theorem sameAddress {s t : NativeDrain.State} {i a} (row : t.rows i = s.rows i) : KeepsAddress s t i a := by
  constructor <;> simp only [row] <;> intros <;> assumption

private theorem fleetKeepsAddress {s : NativeDrain.State} {f t : TimedFleet.State} {e : TimedFleet.Event} {i a}
    (permits : s.permitsFleet f e t .original) : KeepsAddress s (s.afterFleet f e t) i a := by
  constructor
  · intro effect found
    have noQueue : NativeDrain.captureQueue s f t e i a = none := by
      cases wrote : NativeDrain.captureQueue s f t e i a with
      | none => rfl
      | some actual => cases found.symm.trans (permits.2.1 i a actual wrote).2.1
    change (NativeDrain.captureQueue s f t e i a).orElse _ = _
    rw [noQueue]
    exact found
  · intro effect stamp found receipt
    change (if NativeDrain.captureCommit f t e i a then _ else _) = _
    split
    · rename_i consumed
      obtain ⟨_, _, _, absent, _⟩ := (permits.2.2 i a consumed).1 effect found
      cases receipt.symm.trans absent
    · exact receipt
  · exact fun absent => absent

private theorem captureFleetKeepsAddress {s t : RuleRunner.State} {f : TimedFleet.State} {e i a}
    (allowed : Original.permitsDrainFleet s e f) (next : t.native.drain = (s.native.captureFleet s.fleet e f).drain) :
    KeepsAddress s.native.drain t.native.drain i a := by
  rw [next]
  cases config : s.native.limits with
  | none => exact sameAddress (by simp [RuleRunner.NativeState.captureFleet, config] <;> rfl)
  | some limits =>
    have permission : s.native.drain.permitsFleet s.fleet e f .original := by
      simpa only [RuleRunner.Rules.permitsDrainFleet, config] using allowed
    simpa only [RuleRunner.NativeState.captureFleet, config, Option.isSome_some, ite_true] using
      (fleetKeepsAddress (i := i) (a := a) permission)

private theorem rowEditKeepsAddress {s : NativeDrain.State} {j i : IssueId} {a : NativeDrain.Addr} {r : NativeDrain.Rows}
    (keepsEffect : r.effects = (s.rows j).effects) (keepsReceipt : r.receipts = (s.rows j).receipts)
    (keepsDisposition : r.dispositions a = none → (s.rows j).dispositions a = none) :
    KeepsAddress s (s.setRows j r) i a := by
  by_cases same : i = j
  · subst i
    constructor
    · intro effect found; simpa [NativeDrain.State.setRows, keepsEffect] using found
    · intro effect stamp found read; simpa [NativeDrain.State.setRows, keepsReceipt] using read
    · intro absent; exact keepsDisposition (by simpa [NativeDrain.State.setRows] using absent)
  · exact sameAddress (by simp [NativeDrain.State.setRows, same])

private theorem disposeKeepsAddress {s : NativeDrain.State} {j i : IssueId} {a chosen : NativeDrain.Addr}
    {d : OpaqueModeDrain.Disposition} : KeepsAddress s (s.setRows j ((s.rows j).dispose chosen d)) i a := by
  refine rowEditKeepsAddress ?_ ?_ ?_
  · rfl
  · rfl
  ·
    intro absent
    by_cases atAddr : a = chosen
    · subst chosen
      simp [NativeDrain.Rows.dispose, put] at absent
    · simpa [NativeDrain.Rows.dispose, put, atAddr] using absent

private theorem handoverKeepsAddress (s : NativeDrain.State) (f : TimedFleet.State) (j i : IssueId)
    (target : OpaqueModeDrain.Mode) (generation : Nat) (a : NativeDrain.Addr)
    (ordinary : ∀ g, a.1 ≠ .admissionGrant g) : KeepsAddress s (s.handoverGrants f j target generation) i a := by
  by_cases same : i = j
  · subst i
    constructor
    · intro effect found
      simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, ordinary] using found
    · intro effect stamp found receipt
      simpa only [NativeDrain.State.handoverGrantKeepsReceipts] using receipt
    · intro absent
      have notOld : a ≠ s.oldGrantAddr f j a.2 := fun exact => ordinary _ (congrArg Prod.fst exact)
      simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, notOld] using absent
  · exact sameAddress (by simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same])

private theorem attachedKeepsAddress (s : RuleRunner.State) (issue : IssueId) (mode : OpaqueModeDrain.State)
    (event : OpaqueModeDrain.Event) (i : IssueId) (a : NativeDrain.Addr) (ordinary : ∀ g, a.1 ≠ .admissionGrant g) :
    KeepsAddress s.native.drain (s.native.afterAttachedMode s.fleet issue mode event).drain i a := by
  have switch : KeepsAddress s.native.drain (s.native.drain.switchAttachedGrants s.fleet issue mode event) i a := by
    cases event <;> try exact sameAddress rfl
    case finishSwitch => exact handoverKeepsAddress _ _ _ _ _ _ _ ordinary
    case abortSwitch =>
      unfold NativeDrain.State.switchAttachedGrants
      cases mode.phase <;> first | exact sameAddress rfl | exact handoverKeepsAddress _ _ _ _ _ _ _ ordinary
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · apply switch.thenKeep
    unfold NativeDrain.State.followAttached
    split <;> exact sameAddress rfl
  · exact sameAddress rfl

private theorem handoverControlKeepsAddress {s : NativeDrain.State} {f : TimedFleet.State} {j i : IssueId}
    {target : OpaqueModeDrain.Mode} {generation : Nat} {control : NativeDrain.Control} {a : NativeDrain.Addr}
    (ordinary : ∀ g, a.1 ≠ .admissionGrant g) :
    KeepsAddress s ((s.handoverGrants f j target generation).setControl j control) i a :=
  (handoverKeepsAddress s f j i target generation a ordinary).thenKeep (sameAddress rfl)

private theorem drainKeepsAddress {s t : NativeDrain.State} {f g p e i a}
    (move : NativeDrain.Step s f p e t g) (cutover : e.cutoverIssue.isSome = true)
    (ordinary : ∀ n, a.1 ≠ .admissionGrant n) : KeepsAddress s t i a := by
  cases move <;> first
  | exact sameAddress rfl
  | exact disposeKeepsAddress
  | contradiction
  | skip
  case authorizeStartCancellation => exact rowEditKeepsAddress rfl rfl (fun no => no)
  case transfer =>
    refine rowEditKeepsAddress ?_ ?_ ?_
    · rfl
    · rfl
    · intro absent
      simp only [NativeDrain.Rows.dispose, put] at absent
      split at absent <;> first | exact absent | cases absent
  case finishSwitch => exact handoverControlKeepsAddress ordinary
  case abortSwitch => exact handoverControlKeepsAddress ordinary

private theorem gapKeepsAddress {s t : RuleRunner.State} {p e i a}
    (step : RuleRunner.Step Original s p (.gap e) t) : KeepsAddress s.native.drain t.native.drain i a := by
  cases step
  cases ‹GapControls.Step _ _ _ _ _› <;> try exact sameAddress rfl
  case native =>
    expose_names
    cases config : s.native.limits with
    | none => exact sameAddress (by simp only [RuleRunner.NativeState.captureGap, config])
    | some limits =>
      have gate : Original.permitsDrainFleet s e ((cursor.withFleet s.fleet).afterFleet p t).fleet := by
        simpa only [RuleRunner.Rules.permitsDrainGap, config] using drain
      exact captureFleetKeepsAddress gate (by simp only [RuleRunner.NativeState.captureGap, config])
  case gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
  all_goals
    unfold RuleRunner.NativeState.captureGap
    split <;> exact sameAddress rfl

private theorem nativeKeepsAddress {s t : RuleRunner.State} {p e i a} (move : RuleRunner.Step Original s p e t)
    (ordinary : ∀ n, a.1 ≠ .admissionGrant n) : KeepsAddress s.native.drain t.native.drain i a := by
  cases move <;> first
  | exact sameAddress rfl
  | exact captureFleetKeepsAddress (by assumption) rfl
  | skip
  case mode => exact attachedKeepsAddress _ _ _ _ i a ordinary
  case gap =>
    expose_names
    exact gapKeepsAddress (.gap s tracked move keepsMode parent native drain)
  case drain =>
    expose_names
    exact drainKeepsAddress move (by rw [identified]; rfl) ordinary
  case ingress => cases ‹RuleRunner.Ingress› <;> exact sameAddress rfl
  case releaseEndInput =>
    unfold RuleRunner.NativeState.recordReleaseEnd
    split <;> exact sameAddress rfl
  all_goals cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem rowAddressAt (r : Runner Original) (n : Nat) (i : IssueId) (a : NativeDrain.Addr)
    (ordinary : ∀ g, a.1 ≠ .admissionGrant g) : KeepsAddress (r.state n).native.drain (r.state (n + 1)).native.drain i a := by
  cases tag : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp tag).2.1]; exact sameAddress rfl
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact nativeKeepsAddress (by simpa only [Runner.policy, ite_self] using valid.1) ordinary

private theorem rowAddressBetween (r : Runner Original) (n m : Nat) (i : IssueId) (a : NativeDrain.Addr)
    (later : n ≤ m) (ordinary : ∀ g, a.1 ≠ .admissionGrant g) : KeepsAddress (r.state n).native.drain (r.state m).native.drain i a := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact sameAddress rfl
  | succ d prior => exact prior.thenKeep (rowAddressAt r (n + d) i a ordinary)

/-- The active frame is decided separately. Existing native decision and
execution stamps and their receipts are immutable, and an ordinary
recorded disposition is not reset by boot or mode switching. -/
theorem nativeAddressPersists (r : Runner Original) (n m : Nat) (i : IssueId) (a : NativeDrain.Addr)
    (later : n ≤ m) (ordinary : ∀ g, a.1 ≠ .admissionGrant g) :
    (∀ e, ((r.state n).native.drain.rows i).effects a = some e → ((r.state m).native.drain.rows i).effects a = some e) ∧
    (∀ e stamp, ((r.state n).native.drain.rows i).effects a = some e →
      ((r.state n).native.drain.rows i).receipts a = some stamp → ((r.state m).native.drain.rows i).receipts a = some stamp) ∧
    (((r.state m).native.drain.rows i).dispositions a = none → ((r.state n).native.drain.rows i).dispositions a = none) :=
  let frame := rowAddressBetween r n m i a later ordinary
  ⟨frame.effect, frame.receipt, frame.unresolved⟩

#print axioms nativeAddressPersists

end Engine.V7.Contracts.Proofs.R9A
