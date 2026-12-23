import Engine.Proofs.FairContinuation.All
import Engine.NativeDrainControls

namespace Engine.V7.Contracts.Proofs.R12a.FiniteInputs

open Engine.V6 TimedFleet

/-- Fit wire labels without reducing the state carried by a prefix. Person
answers additionally supply the registered ask at that sample. -/
structure WirePoint (script : Nat → Option Input) (n : Nat) (part : Part) (label : RuleRunner.Event)
    (sender : Option RuleRunner.SenderAction) (person : Nat → Prop := fun _ => False) : Prop where
  intake : ∀ entry, nativeInputAt label = some entry → script n = some entry
  raw : ∀ entry, entry.isNativeIntake → script n = some entry → nativeInputAt label = some entry
  ready : ∀ id, script n = some (.ready id) ↔ label = .ingress (.ready id)
  stop : ∀ stop, script n = some (.stopFeed stop) ↔ label = .ingress (.stopFeed stop)
  connected : ∀ id, timedEvent label = some (.connected id) → ∃ k ≤ n, script k = some (.ready id)
  noPerson : ∀ ask, timedEvent label = some (.base (.engine (.engine (.answerAsk ask)))) → person ask
  noBegin : ∀ episode, timedEvent label ≠ some (.beginRelease episode)
  releaseEnd : ∀ episode, script n = some (.releaseEnd episode) ↔ label = .releaseEndInput episode
  workLoss : ∀ id, label = .request (.lose id) → script n = some (.wireLoss id)
  disconnect : label = .gap .disconnect → script n = some .disconnect
  agent : ∀ e, sender = none → part = .agent → timedEvent label = some e → script n = some (.agent e)
  arrival : ∀ req, sender = some (.arrive req) → script n = some (.senderAccepted req)
  replyLoss : ∀ req, sender = some (.lose req) → script n = some (.replyLoss req)
  silence : ∀ req, sender = some (.silence req) → script n = some (.silence req)
  controller : ∀ e, part = .controller → timedEvent label = some e → script n = some (.controller e)
  dispatch : ∀ e, part = .dispatch → timedEvent label = some e → DispatchCommand e → script n = some (.dispatch e)

def input (script : Nat → Option Input) (limits : Limits) : InputTrace :=
  FairContinuation.sampleScript script (fun _ => true) limits

theorem atInput (script : Nat → Option Input) (limits : Limits) (n : Nat) : (input script limits).at n = script n := by
  simpa only [input, ite_true] using FairContinuation.atSampleScript script (fun _ => true) limits n

theorem launchEventEq (n : Nat) : RuleRunner.grantLaunchEvent n =
    match n with
    | 0 => .fleet (.base (.engine (.engine (.create 0))))
    | 1 => .eligibility RuleRunner.grantLaunchVerdict
    | 2 => .fleet (.base (.admission (.reserve 3)))
    | 3 => .fleet (.base (.admission (.reply 3)))
    | 4 => .fleet (.start ⟨0, 0⟩ 3)
    | _ => .fleet (.send 3) := by
  rcases n with _ | _ | _ | _ | _ | n <;> rfl

theorem launchVerdictLabel :
    RuleRunner.grantLaunchVerdict.event = .base (.admission (.eligibility 0)) := rfl

#print axioms launchEventEq
#print axioms launchVerdictLabel

theorem tickPoint (script : Nat → Option Input) {n : Nat} (silent : script n = none) :
    WirePoint script n .daemon (.fleet .tick) none := by
  constructor <;> simp [silent, nativeInputAt, timedEvent, RuleRunner.Event.capturedFleet]

theorem maskedWireFitsWithPerson {rules : Rules} (r : Runner rules) (script : Nat → Option Input)
    (takes : Nat → Bool) (limits : Limits) (configured : (r.state 0).native.limits = some limits)
    (mandatory : ∀ n entry, script n = some entry → ¬ ResponseInput entry → takes n = true)
    (point : ∀ n, WirePoint (fun j => if takes j then script j else none)
      n (r.owner n) (r.event n) (r.senderEvent n) (fun ask =>
        ∃ a, (world (r.state n)).dispatch.personAsks ask = some a ∧
          (if takes n then script n else none) = some (.personAnswer ask a.recipient))) :
    FitsInputs r (FairContinuation.sampleScript script takes limits) := by
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers mandatory, FairContinuation.sampleScriptListed,
    FairContinuation.sampleScriptOrdered, configured⟩
  · intro n; simpa only [FairContinuation.atSampleScript] using (point n).intake
  · intro n; simpa only [FairContinuation.atSampleScript] using (point n).raw
  · intro n; simpa only [FairContinuation.atSampleScript] using (point n).ready
  · intro n; simpa only [FairContinuation.atSampleScript] using (point n).stop
  · intro n; simpa only [FairContinuation.atSampleScript, Seen] using (point n).connected
  · intro n ask observed
    simpa only [FairContinuation.atSampleScript] using (point n).noPerson ask observed
  · exact fun n episode observed => ((point n).noBegin episode observed).elim
  · intro n; simpa only [FairContinuation.atSampleScript] using (point n).releaseEnd
  · intro n; simpa only [FairContinuation.atSampleScript] using (point n).workLoss
  · intro n; simpa only [FairContinuation.atSampleScript] using (point n).disconnect
  · intro n; simpa only [FairContinuation.atSampleScript] using (point n).agent
  · intro n; simpa only [FairContinuation.atSampleScript] using (point n).arrival
  · intro n; simpa only [FairContinuation.atSampleScript] using (point n).replyLoss
  · intro n; simpa only [FairContinuation.atSampleScript] using (point n).silence
  · intro n; simpa only [FairContinuation.atSampleScript] using (point n).controller
  · intro n; simpa only [FairContinuation.atSampleScript, Seen] using (point n).dispatch

theorem maskedWireFits {rules : Rules} (r : Runner rules) (script : Nat → Option Input)
    (takes : Nat → Bool) (limits : Limits) (configured : (r.state 0).native.limits = some limits)
    (mandatory : ∀ n entry, script n = some entry → ¬ ResponseInput entry → takes n = true)
    (point : ∀ n, WirePoint (fun j => if takes j then script j else none)
      n (r.owner n) (r.event n) (r.senderEvent n)) :
    FitsInputs r (FairContinuation.sampleScript script takes limits) := by
  apply maskedWireFitsWithPerson r script takes limits configured mandatory
  intro n
  rcases point n with ⟨intake, raw, ready, stop, connected, noPerson, noBegin, releaseEnd,
    workLoss, disconnect, agent, arrival, replyLoss, silence, controller, dispatch⟩
  exact ⟨intake, raw, ready, stop, connected, fun _ seen => (noPerson _ seen).elim, noBegin, releaseEnd,
    workLoss, disconnect, agent, arrival, replyLoss, silence, controller, dispatch⟩

#print axioms maskedWireFitsWithPerson

theorem wireFits {rules : Rules} (r : Runner rules) (script : Nat → Option Input) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits)
    (point : ∀ n, WirePoint script n (r.owner n) (r.event n) (r.senderEvent n)) :
    FitsInputs r (input script limits) := by
  apply maskedWireFits r script (fun _ => true) limits configured (by intros; rfl)
  intro n
  simpa only [ite_true] using point n

theorem sameWireArrivals {left right : Rules} (a : Runner left) (b : Runner right)
    (script : Nat → Option Input) (limits : Limits) (n : Nat) (optional : Bool) :
    MatchedArrivals (input script limits) (input script limits) n optional ∧
    CausalArrivals a b (input script limits) (input script limits) := by
  constructor
  · apply FairContinuation.sampleScriptMatches <;> intros <;> rfl
  · exact ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩

#print axioms atInput
#print axioms tickPoint
#print axioms wireFits
#print axioms maskedWireFits
#print axioms sameWireArrivals

end Engine.V7.Contracts.Proofs.R12a.FiniteInputs
