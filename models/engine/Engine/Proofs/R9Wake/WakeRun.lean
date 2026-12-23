import Engine.Proofs.R9Wake.WakeTail
import Engine.Proofs.FairContinuation.All

namespace Engine.V7.Contracts.Proofs.R9.WakeRun

open Engine.V6 TimedFleet WakeFirstDrain WakeTail
open RuleRunner (SenderAction)

noncomputable def run (merge : OpaqueMerge.State) : Runner Original :=
  (tape merge).join (tail merge) rfl rfl rfl

theorem prefixStates (merge : OpaqueMerge.State) (n : Nat) (earlier : n ≤ 24) :
    (run merge).state n = (tape merge).state n ∧ (run merge).sender n = (tape merge).sender n :=
  ((tape merge).joinBefore (tail merge) rfl rfl rfl).1 n earlier

theorem suffixState (merge : OpaqueMerge.State) (n : Nat) :
    (run merge).state (24 + n) = (tail merge).state n :=
  (tape merge).joinStateAtTail (tail merge) rfl rfl rfl n

def tapeEvent : Nat → RuleRunner.Event
  | 0 => .gap (.fleet (.base (.engine (.engine (.create 0)))))
  | 1 => .eligibility RuleRunner.grantLaunchVerdict
  | 2 => .gap (.fleet (.base (.admission (.reserve 3))))
  | 3 => .gap (.fleet (.base (.admission (.reply 3))))
  | 4 => .gap (.reconnect 3)
  | 5 => .gap (.fleet (.start key 3))
  | 6 => .gap (.fleet (.send 3))
  | 7 => .ingress (.ready 3)
  | 8 => .acceptReady 3
  | 9 => .gap (.fleet (.base (.engine (.engine (.authorAsk 2 3)))))
  | 10 => .gap (.fleet (.base (.engine (.engine (.commitAsk 2)))))
  | 11 => .gap (.fleet (.base (.engine (.engine (.declarePersonWait 0 2 3)))))
  | 12 => .duties (.answer 2 4)
  | 13 => .gap (.fleet (.base (.engine (.engine (.acceptPersonWait 0)))))
  | 14 => .gap (.fleet (.base (.engine (.engine (.attemptEnded 3)))))
  | 15 => .gap .disconnect
  | 16 => .sender (.offer (.grant 3))
  | 17 => .sender (.arrive (.grant 3))
  | 18 => .sender (.receive (.grant 3))
  | 19 => .drain (.fence 0 .a1)
  | 20 => .drain (.complete 0 (.admissionGrant 0, 3))
  | 21 => .drain (.complete 0 (.start, 3))
  | 22 => .drain (.complete 0 (.executionGrant, 3))
  | _ => .drain (.complete 0 (.personAsk, 2))

def tapeOwner : Nat → Part
  | 9 | 11 => .agent
  | 0 | 1 | 3 | 10 | 12 | 16 | 19 | 20 | 21 | 22 | 23 => .dispatch
  | _ => .daemon

def tapeTag : Nat → Option SenderAction
  | 16 => some (.offer (.grant 3))
  | 17 => some (.arrive (.grant 3))
  | 18 => some (.receive (.grant 3))
  | _ => none

local macro "tape_index " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

theorem prefixLabels (merge : OpaqueMerge.State) (n : Nat) (earlier : n < 24) :
    (run merge).owner n = tapeOwner n ∧ (run merge).event n = tapeEvent n ∧
      (run merge).senderEvent n = tapeTag n := by
  obtain ⟨p, e, a⟩ := ((tape merge).joinBefore (tail merge) rfl rfl rfl).2 n earlier
  unfold run
  rw [p, e, a]
  tape_index n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

theorem suffixLabels (merge : OpaqueMerge.State) (n : Nat) :
    (run merge).owner (24 + n) = WakeCycle.owner (n % 6) ∧
    (run merge).event (24 + n) = (tail merge).event n ∧ (run merge).senderEvent (24 + n) = none :=
  ⟨(tape merge).joinOwnerAtTail (tail merge) rfl rfl rfl n,
    (tape merge).joinEventAtTail (tail merge) rfl rfl rfl n,
    (tape merge).joinSenderEventAtTail (tail merge) rfl rfl rfl n⟩

theorem boots (merge : OpaqueMerge.State) : Boots (run merge) := by
  have ⟨state, sender⟩ := prefixStates merge 0 (by decide)
  unfold Boots
  dsimp only
  rw [state, sender]
  refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro c observed
    exact (Option.some.inj observed).symm
  · intro c tracked
    cases tracked

private theorem noPrefixRelease (merge : OpaqueMerge.State) : (tape merge).ReleaseCarry := by
  intro n bound episode active
  tape_index n <;> first | cases active | omega

theorem temporal (merge : OpaqueMerge.State) (recurrent : Temporal (tail merge)) : Temporal (run merge) :=
  (tape merge).temporalJoin (tail merge) rfl rfl rfl (noPrefixRelease merge) recurrent

#print axioms run
#print axioms prefixStates
#print axioms suffixState
#print axioms tapeEvent
#print axioms tapeOwner
#print axioms tapeTag
#print axioms prefixLabels
#print axioms suffixLabels
#print axioms boots
#print axioms temporal

end Engine.V7.Contracts.Proofs.R9.WakeRun
