import Engine.Proofs.R12b2.SilenceRestart
import Engine.Proofs.R12b2.Violations

namespace Engine.V7.Proofs.R12b2.ArchitectSilence

open Engine.V6 Contracts TimedFleet FairContinuation
open Contracts.Proofs.R12b2

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def grant : RuleRunner.RequestRef := .grant 3
private def terminal : RuleRunner.RequestRef := .terminal 21
private def replacementReceipt : StopReceipt := WorkStop.stop replacementStop

private noncomputable def paddedMutant (merge : OpaqueMerge.State) : Prefix silentRules 30 := by
  let p : Prefix silentRules 17 := silenceReceiptedPrefix true merge
  let v := mutantView merge
  let state := fun n => if n ≤ 17 then p.state n else (v (n - 17)).state
  let sender := fun n => if n ≤ 17 then p.sender n else (v (n - 17)).sender
  refine ⟨state, sender,
    (fun n => if n < 17 then p.owner n else .daemon), (fun n => if n < 17 then p.event n else .fleet .tick),
    (fun n => if n < 17 then p.senderEvent n else none), ?_⟩
  intro n _
  by_cases early : n < 17
  · simpa only [state, sender, ite_eq_left early, ite_eq_left (Nat.le_of_lt early), ite_eq_left (Nat.succ_le_of_lt early)]
      using p.valid n early
  · have late : 17 ≤ n := by omega
    have following : ¬ n + 1 ≤ 17 := by omega
    have atState : state n = (v (n - 17)).state := by
      by_cases atCut : n = 17
      · subst n; rfl
      · exact ite_eq_right (by omega)
    have atSender : sender n = (v (n - 17)).sender := by
      by_cases atCut : n = 17
      · subst n; rfl
      · exact ite_eq_right (by omega)
    have arithmetic : n + 1 - 17 = n - 17 + 1 := by omega
    rw [atState, atSender]
    simpa only [state, sender, ite_eq_right early, ite_eq_right following, arithmetic]
      using (silentMutantTail merge).tick (n - 17)

private def shiftedMutant (merge : OpaqueMerge.State) (n : Nat) : Cut := mutantView merge (13 + n)

private theorem shiftedMutantTail (merge : OpaqueMerge.State) : SettledCuts silentRules (shiftedMutant merge) := by
  let tail := silentMutantTail merge
  exact ⟨(fun n => tail.tick (13 + n)), (fun n => tail.increases (13 + n)),
    (fun n => tail.noNative (13 + n)), (fun n => tail.noScoped (13 + n)),
    (fun n => tail.noSender (13 + n)), (fun n => tail.noDuty (13 + n)), (fun n => tail.noRelease (13 + n))⟩

private noncomputable def samplePrefix (fault : Bool) (merge : OpaqueMerge.State) : Prefix { fleet := silenceVariant fault } 30 :=
  match fault with
  | false => silenceOriginalSettledPrefix merge
  | true => paddedMutant merge

private def event (fault : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 6 then RuleRunner.grantLaunchEvent n else
  match n with
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => .openChoice key 9
  | 10 => .fleet nudgeLabel
  | 11 => .dutyInput (.work 9) 3
  | 13 => if fault then .fleet .tick else .replaceSilent 9 3
  | 14 => .sender (.offer grant)
  | 15 => .sender (.arrive grant)
  | 16 => .sender (.receive grant)
  | 18 => if fault then .fleet .tick else .fleet (.start key 8)
  | 19 => if fault then .fleet .tick else .fleet (.send 8)
  | 20 => if fault then .fleet .tick else .ingress (.ready 8)
  | 21 => if fault then .fleet .tick else .acceptReady 8
  | 22 => if fault then .fleet .tick else .fleet WorkStop.submit
  | 23 => if fault then .fleet .tick else .fleet WorkStop.answer
  | 24 => if fault then .fleet .tick else .ingress (.stopFeed replacementReceipt)
  | 25 => if fault then .fleet .tick else .applyStop replacementReceipt
  | 26 => if fault then .fleet .tick else .fleet WorkStop.release
  | 27 => if fault then .fleet .tick else .sender (.offer terminal)
  | 28 => if fault then .fleet .tick else .sender (.arrive terminal)
  | 29 => if fault then .fleet .tick else .sender (.receive terminal)
  | _ => .fleet .tick

private def owner (fault : Bool) : Nat → Part
  | 0 | 1 | 3 | 8 | 14 => .dispatch
  | 23 | 27 => if fault then .daemon else .dispatch
  | 22 | 28 | 29 => if fault then .daemon else .agent
  | _ => .daemon

private def senderEvent (fault : Bool) : Nat → Option RuleRunner.SenderAction
  | 14 => some (.offer grant)
  | 15 => some (.arrive grant)
  | 16 => some (.receive grant)
  | 27 => if fault then none else some (.offer terminal)
  | 28 => if fault then none else some (.arrive terminal)
  | 29 => if fault then none else some (.receive terminal)
  | _ => none

private def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 11 => some (.dutyTaken (.work 9) 3)
  | 15 => some (.senderAccepted grant)
  | 20 => some (.ready 8)
  | 22 => some (.agent WorkStop.submit)
  | 24 => some (.stopFeed replacementReceipt)
  | 28 => some (.senderAccepted terminal)
  | _ => none

private def takes (fault : Bool) : Nat → Bool
  | 20 | 24 | 28 => !fault
  | _ => true

def silenceScript (fault : Bool) : InputTrace := sampleScript entries (takes fault) {}

local macro "split_silence_sample " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest)

private theorem onlyRepliesOmitted (fault : Bool) (n : Nat) (entry : Input) (listed : entries n = some entry)
    (required : ¬ ResponseInput entry) : takes fault n = true := by
  split_silence_sample n <;> cases fault <;> first | rfl | (cases listed; exact (required trivial).elim)

private theorem prefixLabels (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (early : n < 30) :
    (samplePrefix fault merge).event n = event fault n ∧ (samplePrefix fault merge).owner n = owner fault n ∧
    (samplePrefix fault merge).senderEvent n = senderEvent fault n := by
  split_silence_sample n <;> cases fault <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

private theorem releaseCarry (fault : Bool) (merge : OpaqueMerge.State) : (samplePrefix fault merge).ReleaseCarry := by
  intro n early _ active _
  split_silence_sample n <;> cases fault <;> first | omega | cases active

private theorem causalFit {rules : Rules} (r : Runner rules) (fault : Bool) (merge : OpaqueMerge.State)
    (states : ∀ n ≤ 30, r.state n = (samplePrefix fault merge).state n)
    (initialSender : r.sender 0 = {})
    (events : ∀ n, r.event n = event fault n) (owners : ∀ n, r.owner n = owner fault n)
    (senders : ∀ n, r.senderEvent n = senderEvent fault n) : Boots r ∧ CausalInputs r (silenceScript fault) := by
  have boot : Boots r := by
    unfold Boots; rw [states 0 (by decide)]
    cases fault <;> exact ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩,
      (by intro c h; cases h), (by intro c h; cases h), initialSender, rfl⟩
  have cfg : (r.state 0).native.limits = some (silenceScript fault).limits := by
    rw [states 0 (by decide)]; cases fault <;> rfl
  have started : StartSent r 5 3 key := by
    unfold StartSent Seen; rw [events, states 6 (by decide)]
    cases fault <;> exact ⟨rfl, rfl, rfl⟩
  have restarted (good : fault = false) : StartSent r 19 8 key := by
    subst fault
    unfold StartSent Seen; rw [events, states 20 (by decide)]
    exact ⟨rfl, rfl, rfl⟩
  have committed (good : fault = false) : NewStop r 23 replacementReceipt := by
    subst fault
    unfold NewStop; rw [owners, states 23 (by decide), states 24 (by decide)]
    exact ⟨rfl, row, row.withStop key (.architect 0), rfl, rfl, rfl, (by intro h; cases h), rfl, rfl⟩
  have granted : RuleRunner.DurableReply (r.state 4) grant ≠ none := by
    rw [states 4 (by decide)]; cases fault <;> intro h <;> cases h
  have stopped (good : fault = false) : RuleRunner.DurableReply (r.state 24) terminal ≠ none := by
    subst fault; rw [states 24 (by decide)]; intro h; cases h
  have nativeFit : NativeInputsFit r (silenceScript fault) := by
    constructor
    · intro n entry found; rw [events] at found
      split_silence_sample n <;> cases fault <;> cases found <;> rfl
    · intro n entry typed found; rw [events]
      split_silence_sample n <;> cases fault <;> cases found <;> first | rfl | cases typed
  refine ⟨boot, ⟨⟨nativeFit, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    sampleScriptDelivers (onlyRepliesOmitted fault), sampleScriptListed, sampleScriptOrdered, cfg⟩, ?_, ?_, ?_⟩⟩
  · intro n id; rw [events]
    split_silence_sample n <;> cases fault <;> constructor <;> intro h <;> cases h <;> rfl
  · intro n stop; rw [events]
    split_silence_sample n <;> cases fault <;> constructor <;> intro h <;> cases h <;> rfl
  · intro n id seen; unfold Seen at seen; rw [events] at seen
    split_silence_sample n <;> cases fault <;> cases seen <;>
      first | exact ⟨6, by decide, rfl⟩ | exact ⟨20, by decide, rfl⟩
  · intro n id seen; unfold Seen at seen; rw [events] at seen
    split_silence_sample n <;> cases fault <;> cases seen
  · intro n ep seen; unfold Seen at seen; rw [events] at seen
    split_silence_sample n <;> cases fault <;> cases seen
  · intro n ep; rw [events]
    split_silence_sample n <;> cases fault <;> constructor <;> intro h <;> cases h
  · intro n id lost; rw [events] at lost
    split_silence_sample n <;> cases fault <;> cases lost
  · intro n disconnected; rw [events] at disconnected
    split_silence_sample n <;> cases fault <;> cases disconnected
  · intro n e sent who label; rw [senders] at sent; rw [owners] at who; rw [events] at label
    split_silence_sample n <;> cases fault <;> try cases sent <;> try cases who <;> cases label <;> rfl
  · intro n req arrival; rw [senders] at arrival
    split_silence_sample n <;> cases fault <;> cases arrival <;> rfl
  · intro n req lost; rw [senders] at lost
    split_silence_sample n <;> cases fault <;> cases lost
  · intro n req silent; rw [senders] at silent
    split_silence_sample n <;> cases fault <;> cases silent
  · intro n e controller _; rw [owners] at controller
    split_silence_sample n <;> cases fault <;> cases controller
  · intro n e dispatch seen command; unfold Seen at seen; rw [owners] at dispatch; rw [events] at seen
    split_silence_sample n <;> cases fault <;> try cases dispatch <;> cases seen <;> first | rfl | cases command
  · intro n id inbound; rw [events] at inbound
    split_silence_sample n <;> cases fault <;> cases inbound <;>
      first | exact ⟨5, by decide, _, started⟩ | exact ⟨19, by decide, _, restarted rfl⟩
  · intro n stop inbound; rw [events] at inbound
    split_silence_sample n <;> cases fault <;> cases inbound <;> exact ⟨23, by decide, committed rfl⟩
  · intro n req arrived
    split_silence_sample n <;> cases fault <;> cases arrived <;>
      first | exact ⟨4, by decide, granted⟩ | exact ⟨24, by decide, stopped rfl⟩

structure SilencePair (merge : OpaqueMerge.State) where
  good : Runner Original
  bad : Runner silentRules
  bootGood : Boots good
  bootBad : Boots bad
  inputGood : CausalInputs good (silenceScript false)
  inputBad : CausalInputs bad (silenceScript true)
  fairGood : Temporal good
  fairBad : Temporal bad
  fixedFault : bad.originalUntil = 0
  states : ∀ n ≤ 30, good.state n = (samplePrefix false merge).state n ∧
    bad.state n = (samplePrefix true merge).state n ∧
    good.sender n = (samplePrefix false merge).sender n ∧ bad.sender n = (samplePrefix true merge).sender n
  labels : ∀ n, good.event n = event false n ∧ bad.event n = event true n ∧ good.owner n = owner false n ∧
    bad.owner n = owner true n ∧ good.senderEvent n = senderEvent false n ∧ bad.senderEvent n = senderEvent true n
  badTail : ∀ n, bad.state (30 + n) = (shiftedMutant merge n).state

theorem silencePair (merge : OpaqueMerge.State) : Nonempty (SilencePair merge) := by
  obtain ⟨a, b, fa, fb, _, fixed, state, before, after, tailState⟩ :=
    joinSettledPair (samplePrefix false merge) (samplePrefix true merge) (silentOriginalTail merge) (shiftedMutantTail merge)
      ⟨rfl, rfl⟩ ⟨rfl, rfl⟩ (releaseCarry false merge) (releaseCarry true merge)
  have labels (n : Nat) : a.event n = event false n ∧ b.event n = event true n ∧ a.owner n = owner false n ∧
      b.owner n = owner true n ∧ a.senderEvent n = senderEvent false n ∧ b.senderEvent n = senderEvent true n := by
    by_cases early : n < 30
    · obtain ⟨ae, ao, at_⟩ := prefixLabels false merge n early
      obtain ⟨be, bo, bt⟩ := prefixLabels true merge n early
      obtain ⟨e, f, p, q, g, h⟩ := before n early
      exact ⟨e.trans ae, f.trans be, p.trans ao, q.trans bo, g.trans at_, h.trans bt⟩
    · have idx : n = 30 + (n - 30) := by omega
      have quiet : event false n = .fleet .tick ∧ event true n = .fleet .tick ∧ owner false n = .daemon ∧
          owner true n = .daemon ∧ senderEvent false n = none ∧ senderEvent true n = none := by
        split_silence_sample n <;> first | omega | exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
      rw [quiet.1, quiet.2.1, quiet.2.2.1, quiet.2.2.2.1, quiet.2.2.2.2.1, quiet.2.2.2.2.2]
      simpa only [← idx] using after (n - 30)
  obtain ⟨bootA, fitA⟩ := causalFit a false merge (fun n le => (state n le).1)
    ((state 0 (by decide)).2.2.1.trans rfl) (fun n => (labels n).1)
    (fun n => (labels n).2.2.1) (fun n => (labels n).2.2.2.2.1)
  obtain ⟨bootB, fitB⟩ := causalFit b true merge (fun n le => (state n le).2.1)
    ((state 0 (by decide)).2.2.2.trans rfl) (fun n => (labels n).2.1)
    (fun n => (labels n).2.2.2.1) (fun n => (labels n).2.2.2.2.2)
  exact ⟨⟨a, b, bootA, bootB, fitA, fitB, fa, fb, fixed, state, labels, fun n => (tailState n).2⟩⟩

private theorem keptTailAt {merge : OpaqueMerge.State} (pair : SilencePair merge) (n : Nat) (late : 30 ≤ n) :
    pair.bad.state n = (shiftedMutant merge (n - 30)).state := by
  have idx : 30 + (n - 30) = n := by omega
  simpa only [idx] using pair.badTail (n - 30)

private theorem noReplacementSend {merge : OpaqueMerge.State} (pair : SilencePair merge) (n : Nat) (k : EscalationKey) :
    ¬ StartSent pair.bad n 8 k := by
  intro sent
  have label := sent.1
  unfold Seen at label
  rw [(pair.labels n).2.1] at label
  split_silence_sample n <;> cases label

private theorem noStopRecorded {merge : OpaqueMerge.State} (pair : SilencePair merge) (n : Nat) :
    ((world (pair.bad.state n)).dispatch.issues 0).bind (fun x => x.stopped) = none := by
  by_cases early : n < 30
  · rw [(pair.states n (Nat.le_of_lt early)).2.1]
    split_silence_sample n <;> first | omega | rfl
  · rw [keptTailAt pair n (by omega)]; rfl

private theorem noReplacementReceipt {merge : OpaqueMerge.State} (pair : SilencePair merge) (n : Nat) :
    RuleRunner.DurableReply (pair.bad.state n) terminal = none := by
  by_cases early : n < 30
  · rw [(pair.states n (Nat.le_of_lt early)).2.1]
    split_silence_sample n <;> first | omega | rfl
  · rw [keptTailAt pair n (by omega)]; rfl

private theorem silenceCausalArrivals {merge : OpaqueMerge.State} (pair : SilencePair merge) :
    CausalArrivals pair.good pair.bad (silenceScript false) (silenceScript true) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro n id taken knows
    split_silence_sample n <;> cases taken
    · rfl
    · obtain ⟨m, _, k, sent⟩ := knows
      exact (noReplacementSend pair m k sent).elim
  · intro n id taken _
    split_silence_sample n <;> cases taken <;> rfl
  · intro n req taken knows
    split_silence_sample n <;> cases taken
    · rfl
    · obtain ⟨m, _, sent⟩ := knows
      exact (sent (noReplacementReceipt pair m)).elim
  · intro n req taken _
    split_silence_sample n <;> cases taken <;> rfl
  · intro n receipt taken knows
    split_silence_sample n <;> cases taken
    obtain ⟨m, _, _, _, after, _, found, _, _, stopped, _⟩ := knows
    have impossible := noStopRecorded pair (m + 1)
    change (world (pair.bad.state (m + 1))).dispatch.issues 0 = some after at found
    rw [found] at impossible
    change after.stopped = none at impossible
    rw [stopped] at impossible
    cases impossible
  · intro n receipt taken _
    split_silence_sample n <;> cases taken
  · intro n duty id taken _
    split_silence_sample n <;> cases taken <;> rfl
  · intro n duty id taken _
    split_silence_sample n <;> cases taken <;> rfl

theorem SilencePair.frame {merge : OpaqueMerge.State} (pair : SilencePair merge) :
    MatchedArrivals (silenceScript false) (silenceScript true) 10 true ∧
    CausalArrivals pair.good pair.bad (silenceScript false) (silenceScript true) ∧
    (∀ n ≤ 10, pair.good.state n = pair.bad.state n ∧ pair.good.sender n = pair.bad.sender n) ∧
    (∀ n < 10, pair.good.owner n = pair.bad.owner n ∧ pair.good.event n = pair.bad.event n ∧
      pair.good.senderEvent n = pair.bad.senderEvent n) := by
  refine ⟨sampleScriptMatches ?_ ?_, silenceCausalArrivals pair, ?_, ?_⟩
  · intro n early
    split_silence_sample n <;> first | rfl | omega
  · intro n entry listed required
    rw [onlyRepliesOmitted false n entry listed required, onlyRepliesOmitted true n entry listed required]
  · intro n early
    obtain ⟨good, bad, sa, sb⟩ := pair.states n (by omega)
    split_silence_sample n <;> first | omega | exact ⟨good.trans bad.symm, sa.trans sb.symm⟩
  · intro n early
    obtain ⟨good, bad, a, b, sa, sb⟩ := pair.labels n
    split_silence_sample n <;> first | omega | exact ⟨a.trans b.symm, good.trans bad.symm, sa.trans sb.symm⟩

private theorem noRetained {merge : OpaqueMerge.State} (pair : SilencePair merge) (n : Nat) :
    (project pair.bad (silenceScript true)).retained n 9 = none := by
  simp only [project, (pair.labels n).2.1]
  split_silence_sample n <;> rfl

private theorem stuckState {merge : OpaqueMerge.State} (pair : SilencePair merge) (n : Nat) (late : 9 ≤ n) :
    NativeSilentArchitect (pair.bad.state n) key 3 ∧
    (world (pair.bad.state n)).dispatch.issues 0 = some row ∧
    (world (pair.bad.state n)).dispatch.decided 9 = none ∧
    (world (pair.bad.state n)).daemon.personWaits 0 = none := by
  by_cases early : n < 30
  · rw [(pair.states n (Nat.le_of_lt early)).2.1]
    split_silence_sample n <;> first | omega |
      exact ⟨⟨⟨rfl, rfl⟩, ⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩, rfl, rfl, rfl⟩
  · rw [keptTailAt pair n (by omega)]
    exact ⟨⟨⟨rfl, rfl⟩, ⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩, rfl, rfl, rfl⟩

private theorem noSilentDischarge {merge : OpaqueMerge.State} (pair : SilencePair merge) (n : Nat) (late : 9 ≤ n) :
    NativeSilentArchitect (pair.bad.state n) key 3 ∧
    (world (pair.bad.state n)).dispatch.decided 9 = none ∧ ¬ IssueReplaced pair.bad n key ∧
    ¬ RetainedOn pair.bad (project pair.bad (silenceScript true)) n 9 owed 3 ∧
    ¬ PermittedSilentWait pair.bad (project pair.bad (silenceScript true)) n key 9 owed := by
  have saved := stuckState pair n late
  refine ⟨saved.1, saved.2.2.1, ?_, ?_, ?_⟩
  · rintro ⟨x, found, closed | ⟨stop, seen, _⟩ | changed⟩
    · cases saved.2.1.symm.trans found; cases closed
    · cases saved.2.1.symm.trans found; cases seen
    · cases saved.2.1.symm.trans found; exact changed rfl
  · rintro ⟨record, wrote, _⟩
    rw [noRetained pair] at wrote; cases wrote
  · rintro ⟨_, _, _, _, _, ask, registered, _, _⟩
    obtain ⟨_, _, _, _, seen, _⟩ := registered
    change (world (pair.bad.state n)).daemon.personWaits 0 = some ask at seen
    rw [saved.2.2.2] at seen; cases seen

theorem SilencePair.goodDeadlineTrigger {merge : OpaqueMerge.State} (pair : SilencePair merge) :
    (world (pair.good.state 10)).dispatch.obligations 9 = some owed ∧
    (world (pair.good.state 10)).currentArchitect owed.key 3 ∧
    owed.deadline ≤ (timed (pair.good.state 10)).now ∧
    (world (pair.good.state 10)).dispatch.decided 9 = none ∧
    ¬ AlreadyRetained pair.good (project pair.good (silenceScript false)) 10 9 owed := by
  have found := (pair.states 10 (by decide)).1
  refine ⟨(by rw [found]; rfl), (by rw [found]; exact ⟨rfl, rfl⟩),
    (by rw [found]; exact Nat.le_refl 1), (by rw [found]; rfl), ?_⟩
  rintro ⟨m, earlier, _, retained, _⟩
  simp only [project, (pair.labels m).1] at retained
  split_silence_sample m <;> first | omega | cases retained

theorem SilencePair.badDeadlineTrigger {merge : OpaqueMerge.State} (pair : SilencePair merge) :
    (world (pair.bad.state 10)).dispatch.obligations 9 = some owed ∧
    (world (pair.bad.state 10)).currentArchitect owed.key 3 ∧
    owed.deadline ≤ (timed (pair.bad.state 10)).now ∧
    (world (pair.bad.state 10)).dispatch.decided 9 = none ∧
    ¬ AlreadyRetained pair.bad (project pair.bad (silenceScript true)) 10 9 owed := by
  have found := (pair.states 10 (by decide)).2.1
  refine ⟨(by rw [found]; rfl), (by rw [found]; exact ⟨rfl, rfl⟩),
    (by rw [found]; exact Nat.le_refl 1), (by rw [found]; rfl), ?_⟩
  rintro ⟨m, _, _, retained, _⟩
  rw [noRetained pair] at retained
  cases retained

#print axioms SilencePair.goodDeadlineTrigger
#print axioms SilencePair.badDeadlineTrigger

/-- The original replaces the exact nudged architect; the mutant retains
that live owner forever without deciding, retaining work, or acquiring a wait. -/
theorem matchedSilentReplacement (merge : OpaqueMerge.State) :
    ∃ pair : SilencePair merge,
      (world (pair.good.state 10)).dispatch.obligations 9 = some owed ∧
      (world (pair.bad.state 10)).dispatch.obligations 9 = some owed ∧
      (world (pair.good.state 10)).currentArchitect key 3 ∧
      (world (pair.bad.state 10)).currentArchitect key 3 ∧
      owed.deadline ≤ (timed (pair.good.state 10)).now ∧
      Nudged pair.good 10 9 ∧
      (world (pair.good.state 11)).daemon.nudged 9 = some 1 ∧
      1 + (project pair.good (silenceScript false)).replaceLimit 0 ≤ (timed (pair.good.state 13)).now ∧
      (world (pair.good.state 14)).daemon.attempts 3 = some ⟨key, .architect, .ended⟩ ∧
      Nudged pair.bad 10 9 ∧
      (∀ m ≥ 10, (world (pair.bad.state m)).currentArchitect key 3 ∧
        (world (pair.bad.state m)).dispatch.decided 9 = none ∧
        ¬ RetainedOn pair.bad (project pair.bad (silenceScript true)) m 9 owed 3 ∧
        ¬ IssueReplaced pair.bad m key) ∧
      ¬ (WorkStop.request replacementStop).submittable (world (pair.bad.state 22)) ∧
      ¬ Deadlines pair.bad (project pair.bad (silenceScript true)) := by
  obtain ⟨pair⟩ := silencePair merge
  have good := (pair.states 10 (by decide)).1
  have bad := (pair.states 10 (by decide)).2.1
  have found : (world (pair.bad.state 10)).dispatch.obligations 9 = some owed := by rw [bad]; rfl
  refine ⟨pair, (by rw [good]; rfl), found, (by rw [good]; exact ⟨rfl, rfl⟩),
    (by rw [bad]; exact ⟨rfl, rfl⟩), (by rw [good]; exact Nat.le_refl 1),
    (by unfold Nudged Seen; rw [(pair.labels 10).1]; rfl),
    (by rw [(pair.states 11 (by decide)).1]; rfl), ?_,
    (by rw [(pair.states 14 (by decide)).1]; rfl),
    (by unfold Nudged Seen; rw [(pair.labels 10).2.1]; rfl), ?_, ?_, ?_⟩
  · change 1 + pair.good.limits.replace 0 ≤ (timed (pair.good.state 13)).now
    unfold Runner.limits
    rw [(pair.states 0 (by decide)).1, (pair.states 13 (by decide)).1]
    exact Nat.le_refl 2
  · intro m late
    have saved := noSilentDischarge pair m (Nat.le_trans (by decide : 9 ≤ 10) late)
    exact ⟨saved.1.1, saved.2.1, saved.2.2.2.1, saved.2.2.1⟩
  · rw [(pair.states 22 (by decide)).2.1]
    exact mutantRejectsReplacementStop merge 5
  · have foundDue : (world (pair.bad.state 10)).dispatch.obligations 9 = some owed := by
      rw [(pair.states 10 (by decide)).2.1]; rfl
    apply Engine.V7.Proofs.R12b2.unendingSilenceRefutesDeadlines (b := project pair.bad (silenceScript true))
      (attempt := 3) foundDue
    · rw [(pair.states 10 (by decide)).2.1]; exact Nat.le_refl 1
    · rintro ⟨m, _, record, previous, _⟩
      rw [noRetained pair] at previous; cases previous
    · intro m late
      exact noSilentDischarge pair m (by omega)

#print axioms SilencePair.frame
#print axioms matchedSilentReplacement

#print axioms causalFit

end Engine.V7.Proofs.R12b2.ArchitectSilence
