import Cores.Sessions.Proofs.Issues

/-!
# Wanted agents stay wanted

`RW a a'` and `IR i i'` relate an agent and an issue to what a later point of the settle loop makes
of them: the fields `wanted` reads stay, a failure is never new, and a park is never new. Under both,
an agent wanted before is wanted after.
-/

namespace Sessions

def RW (a a' : Agent) : Prop :=
  a'.key = a.key ∧ a'.wants = a.wants ∧ a'.issue = a.issue ∧ a'.taskStopped = a.taskStopped ∧
    (a'.proc = ProcFailed → a.proc = ProcFailed)

def IR (i i' : Issue) : Prop :=
  i'.key = i.key ∧ i'.status = i.status ∧ i'.admission = i.admission ∧ (i'.op.kind = OpPark → i.op.kind = OpPark)

theorem RW.refl (a : Agent) : RW a a := ⟨rfl, rfl, rfl, rfl, id⟩
theorem RW.trans {a b c : Agent} (h₁ : RW a b) (h₂ : RW b c) : RW a c :=
  ⟨h₂.1.trans h₁.1, h₂.2.1.trans h₁.2.1, h₂.2.2.1.trans h₁.2.2.1, h₂.2.2.2.1.trans h₁.2.2.2.1,
    h₁.2.2.2.2 ∘ h₂.2.2.2.2⟩
theorem IR.refl (i : Issue) : IR i i := ⟨rfl, rfl, rfl, id⟩
theorem IR.trans {a b c : Issue} (h₁ : IR a b) (h₂ : IR b c) : IR a c :=
  ⟨h₂.1.trans h₁.1, h₂.2.1.trans h₁.2.1, h₂.2.2.1.trans h₁.2.2.1, h₁.2.2.2 ∘ h₂.2.2.2⟩

theorem find?_rel2 {α : Type} {R : α → α → Prop} {key : α → String} (hk : ∀ a b, R a b → key b = key a)
    (k : String) : ∀ {l l' : List α}, Rel2 R l l' →
      (l.find? (fun x => key x == k) = none ∧ l'.find? (fun x => key x == k) = none) ∨
      ∃ a b, l.find? (fun x => key x == k) = some a ∧ l'.find? (fun x => key x == k) = some b ∧ R a b
  | _, _, .nil => .inl ⟨rfl, rfl⟩
  | _, _, .cons (a := a) (b := b) h t => by
    simp only [List.find?_cons, hk a b h]
    cases hka : key a == k
    · exact find?_rel2 hk k t
    · exact .inr ⟨a, b, rfl, rfl, h⟩

theorem issueOf_IR {s s' : State} (hr : Rel2 IR s.issues s'.issues) {a a' : Agent} (hi : a'.issue = a.issue) :
    IR (s.issueOf a) (s'.issueOf a') := by
  unfold State.issueOf State.issue?
  rw [hi]
  split
  · exact IR.refl _
  · rcases find?_rel2 (key := Issue.key) (fun _ _ h => h.1) a.issue hr with ⟨h1, h2⟩ | ⟨i, i', h1, h2, h⟩
    · rw [h1, h2]; exact IR.refl _
    · rw [h1, h2]; exact h

theorem eligible_mono {s s' : State} {a a' : Agent} (w : Want) (ha : RW a a') (hp : s'.paused = s.paused)
    (hi : IR (s.issueOf a) (s'.issueOf a')) (h : s.eligible w a = true) : s'.eligible w a' = true := by
  obtain ⟨-, -, hiss, hts, hf⟩ := ha
  obtain ⟨-, hst, had, hpk⟩ := hi
  unfold State.eligible State.recipient State.blocked at *
  simp only [hst, had, hp, hiss, hts] at *
  revert h
  repeat' split
  all_goals first
    | (simp_all [BlockedPaused, BlockedBacklog, BlockedTaskStopped, ReasonController, ReasonStep, ReasonMerger,
        ReasonArchitect, ReasonRetro, ReasonCheck, ReasonNotice]; done)
    | (simp_all [BlockedPaused, BlockedBacklog, BlockedTaskStopped, ReasonController, ReasonStep, ReasonMerger,
        ReasonArchitect, ReasonRetro, ReasonCheck, ReasonNotice]
       intro _ _ hk h'
       exact hk (hpk h'))

theorem wanted_mono {s s' : State} {a a' : Agent} (ha : RW a a') (hp : s'.paused = s.paused)
    (hi : IR (s.issueOf a) (s'.issueOf a')) (h : s.wanted a = true) : s'.wanted a' = true := by
  unfold State.wanted at *
  rw [ha.2.1]
  obtain ⟨w, hw, he⟩ := List.any_eq_true.1 h
  exact List.any_eq_true.2 ⟨w, hw, eligible_mono w ha hp hi he⟩

end Sessions
