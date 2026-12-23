import Engine.Proofs.R12b2.Notice
import Engine.Proofs.FairContinuation.All
import Engine.Proofs.Ownership.Release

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

#print axioms noticeGoodPrefix
#print axioms noticeBadPrefix
#print axioms noticePairFromPolicy
#print axioms matchedNoticeScripts

end Engine.V7.Contracts.Proofs.R12b2
