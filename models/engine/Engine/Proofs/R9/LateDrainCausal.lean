import Engine.Proofs.R9.LateDrainGrantPrefix
import Engine.Proofs.FairContinuation.Script

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open FairContinuation

private def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 9 => some (.senderAccepted (.grant 3))
  | _ => none

private def input : InputTrace := sampleScript entries (fun _ => true) {}

private def prefixOwner (n : Nat) : Part :=
  if n < 8 then growingPrefixOwner n else if n = 8 then .dispatch else .daemon
private def prefixEvent (n : Nat) : RuleRunner.Event :=
  if n < 8 then growingPrefixEvent n else
    if n = 8 then .sender (.offer (.grant 3)) else
    if n = 9 then .sender (.arrive (.grant 3)) else .sender (.receive (.grant 3))
private def prefixSender (n : Nat) : Option RuleRunner.SenderAction :=
  if n < 8 then none else
    if n = 8 then some (.offer (.grant 3)) else
    if n = 9 then some (.arrive (.grant 3)) else some (.receive (.grant 3))

private structure FitsSample (n : Nat) (owner : Part) (event : RuleRunner.Event)
    (sender : Option RuleRunner.SenderAction) : Prop where
  native : ∀ item, nativeInputAt event = some item → entries n = some item
  nativeConverse : ∀ item, item.isNativeIntake → entries n = some item → nativeInputAt event = some item
  noReady : ∀ id, entries n ≠ some (.ready id) ∧ event ≠ .ingress (.ready id)
  noStop : ∀ stop, entries n ≠ some (.stopFeed stop) ∧ event ≠ .ingress (.stopFeed stop)
  noConnected : ∀ id, timedEvent event ≠ some (.connected id)
  noAnswer : ∀ id, timedEvent event ≠ some (.base (.engine (.engine (.answerAsk id))))
  noBeginRelease : ∀ episode, timedEvent event ≠ some (.beginRelease episode)
  noEndRelease : ∀ episode, entries n ≠ some (.releaseEnd episode) ∧ event ≠ .releaseEndInput episode
  noWireLoss : ∀ id, event ≠ .request (.lose id)
  noDisconnect : event ≠ .gap .disconnect
  noAgent : owner ≠ .agent
  arrive : ∀ request, sender = some (.arrive request) → entries n = some (.senderAccepted request)
  noLoss : ∀ request, sender ≠ some (.lose request)
  noSilence : ∀ request, sender ≠ some (.silence request)
  noController : owner ≠ .controller
  command : ∀ action, owner = .dispatch → timedEvent event = some action → DispatchCommand action →
    entries n = some (.dispatch action)

private theorem prefixFitsSample (n : Nat) (before : n < 11) :
    FitsSample n (prefixOwner n) (prefixEvent n) (prefixSender n) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;> try omega <;>
    constructor <;> simp [entries, prefixOwner, prefixEvent, prefixSender, growingPrefixOwner, growingPrefixEvent,
      RuleRunner.grantLaunchOwner, RuleRunner.grantLaunchEvent, nativeInputAt, Input.isNativeIntake,
      DispatchCommand, timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent]

private theorem tailFitsSample (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) (k : Nat) :
    let r := growingLateTail merge sender
    FitsSample (11 + k) (r.owner k) (r.event k) (r.senderEvent k) := by
  obtain ⟨owner, noSender, step⟩ := growingLateTailEventCases merge sender k
  dsimp only
  have empty : entries (11 + k) = none := by
    have hn : 11 + k ≠ 0 ∧ 11 + k ≠ 1 ∧ 11 + k ≠ 9 := by omega
    unfold entries
    split <;> simp_all
  rcases owner with dispatch | daemon <;> rcases step with ⟨key, subject, value, owed, check⟩ | ⟨duty, accepted, carry⟩ | tick
  all_goals
    constructor <;> simp [empty, noSender, *, nativeInputAt, timedEvent, RuleRunner.Event.capturedFleet,
      NativeDuties.Event.timedEvent, DispatchCommand]

/-- The mutant tape's only external inputs are root creation, the eligibility
verdict and arrival of the real grant reply. Late Dispatch checks are native
steps, not fabricated sender or runtime inputs. -/
theorem growingLateBootedCausal (merge : OpaqueMerge.State) :
    ∃ r : Runner growing, ∃ script : InputTrace, ∃ sender : RuleRunner.SenderState,
      Boots r ∧ CausalInputs r script ∧
      (∀ n, r.state (11 + n) = (growingLateTail merge sender).state n ∧
        r.event (11 + n) = (growingLateTail merge sender).event n) ∧
      sender.reply (.grant 3) ≠ none ∧
      ∀ req, sender.offered req = none ∧ sender.arrived req = none ∧ sender.expired req = none := by
  obtain ⟨p, sender, joinState, joinSender, boot, bootSender, _, owner, event, sends, _, durable, stored, wires⟩ :=
    growingLateReceiptPrefix merge
  let tail := growingLateTail merge sender
  let r := p.join tail rfl joinState.symm joinSender.symm
  have prefix := p.joinBefore tail rfl joinState.symm joinSender.symm
  have start : r.state 0 = RuleRunner.grantLaunchState merge 0 := (prefix.1 0 (by decide)).1.trans boot
  have startSender : r.sender 0 = {} := (prefix.1 0 (by decide)).2.trans bootSender
  have audit (n : Nat) : FitsSample n (r.owner n) (r.event n) (r.senderEvent n) := by
    by_cases early : n < 11
    · obtain ⟨who, label, send⟩ := prefix.2 n early
      rw [who, label, send, owner, event, sends]
      exact prefixFitsSample n early
    · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.ge_of_not_lt early)
      simpa only [r, Prefix.joinOwnerAtTail, Prefix.joinEventAtTail, Prefix.joinSenderEventAtTail] using tailFitsSample merge sender k
  have entry (n : Nat) : input.at n = entries n := by simp [input]
  refine ⟨r, input, sender, ?_, ⟨?_, ?_, ?_, ?_⟩, ?_, stored, wires⟩
  · unfold Boots
    rw [start, startSender]
    exact ⟨⟨_, _, _, rfl⟩, ⟨_, rfl⟩, (by intro c absent; cases absent), (by intro c absent; cases absent), rfl, rfl⟩
  · refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
      sampleScriptDelivers (by intros; rfl), sampleScriptListed, sampleScriptOrdered, ?_⟩
    · intro n item eventFound
      rw [entry]
      exact (audit n).native item eventFound
    · intro n item native itemFound
      rw [entry] at itemFound
      exact (audit n).nativeConverse item native itemFound
    · intro n id
      rw [entry]
      exact ⟨fun h => ((audit n).noReady id).1 h |>.elim, fun h => ((audit n).noReady id).2 h |>.elim⟩
    · intro n stop
      rw [entry]
      exact ⟨fun h => ((audit n).noStop stop).1 h |>.elim, fun h => ((audit n).noStop stop).2 h |>.elim⟩
    · intro n id seen
      exact ((audit n).noConnected id seen).elim
    · intro n ask seen
      exact ((audit n).noAnswer ask seen).elim
    · intro n episode seen
      exact ((audit n).noBeginRelease episode seen).elim
    · intro n episode
      rw [entry]
      exact ⟨fun h => ((audit n).noEndRelease episode).1 h |>.elim, fun h => ((audit n).noEndRelease episode).2 h |>.elim⟩
    · intro n id seen
      exact ((audit n).noWireLoss id seen).elim
    · intro n seen
      exact ((audit n).noDisconnect seen).elim
    · intro n e _ owner _
      exact ((audit n).noAgent owner).elim
    · intro n req arrival
      rw [entry]
      exact (audit n).arrive req arrival
    · intro n req lost
      exact ((audit n).noLoss req lost).elim
    · intro n req missed
      exact ((audit n).noSilence req missed).elim
    · intro n e owner _
      exact ((audit n).noController owner).elim
    · intro n e owner seen command
      rw [entry]
      exact (audit n).command e owner seen command
    · rw [start]
      rfl
  · intro n id received
    exact ((audit n).noReady id).2 received |>.elim
  · intro n stop received
    exact ((audit n).noStop stop).2 received |>.elim
  · intro n req received
    rw [entry] at received
    have identity : n = 9 ∧ req = .grant 3 := by
      unfold entries at received
      split at received <;> try cases received
      exact ⟨rfl, rfl⟩
    obtain ⟨rfl, rfl⟩ := identity
    exact ⟨9, Nat.le_refl _, by simpa only [(prefix.1 9 (by decide)).1] using durable⟩
  · intro n
    exact ⟨p.joinStateAtTail tail rfl joinState.symm joinSender.symm n,
      p.joinEventAtTail tail rfl joinState.symm joinSender.symm n⟩

#print axioms growingLateBootedCausal

end Engine.V7.Contracts.Proofs.R9
