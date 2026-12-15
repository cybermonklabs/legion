import Cores.Workflow.C5

/-!
# B4, ported: the earlier acceptance's `RestartMoot.lean` step against today's C5 statements

`broken` is the earlier acceptance's step (16c6d286), unchanged: on a restart of the state that owes the
implementer's task, it drops the owed task and answers a `moot` by `entry superseded` beside an unasked `join`.
Two registered statements now reject it: `RestartChangesNothing` (`C5.lean:3817-3818`) and `MootOnlyAtWithdrawal`,
whose `Withdrawing` (`C5.lean:3789-3792`) excludes a restart.
-/

namespace AccWf.B4Closed

open Workflow

def initial : State := C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i")

def moot : Effect :=
  { (default : Effect) with
    kind := EffectMoot
    moot := { kind := ObligationStep, subject := subjectOf "L-7" "a" 2 Implementer 1,
              episode := 9, by_ := Core.EntrySuperseded } }

def join : Effect := { (default : Effect) with kind := EffectJoin, join.task := "a" }

def broken (s : State) (e : Event) : State × List Effect :=
  if s = initial ∧ e.kind = EventRestart then ({ s with owed := [] }, [moot, join]) else step s e

theorem restart_closed : ¬ RestartChangesNothing broken := by
  intro h
  have hr := h initial (NewRestart 300) rfl
  have he : broken initial (NewRestart 300) = ({ initial with owed := [] }, [moot, join]) := by
    simp only [broken, NewRestart, and_self, ↓reduceIte]
  rw [he] at hr
  exact absurd (congrArg Prod.snd hr) (by decide)

theorem moot_closed : ¬ MootOnlyAtWithdrawal broken := by
  intro h
  have he : broken initial (NewRestart 300) = ({ initial with owed := [] }, [moot, join]) := by
    simp only [broken, NewRestart, and_self, ↓reduceIte]
  have hf : moot ∈ (broken initial (NewRestart 300)).2 := by rw [he]; exact List.mem_cons_self
  obtain ⟨hk, -⟩ := h initial (NewRestart 300) moot hf rfl
  unfold Withdrawing at hk
  simp only [NewRestart] at hk
  revert hk
  decide

#print axioms restart_closed
#print axioms moot_closed

end AccWf.B4Closed
