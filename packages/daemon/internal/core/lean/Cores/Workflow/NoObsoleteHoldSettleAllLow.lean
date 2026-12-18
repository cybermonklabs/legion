import Cores.Workflow.LackingOnce

/-!
# No obsolete hold: a lowered task makes nothing finishable, rejoinable or movable (INFRA-6532)

The settle's passes after the attestation settle (`endOverRuns`, `joinCarried`, `returnLacking`, `Step.lean`) change a
task only by lowering it (`LackingOnce.Lowered`: the same id, needs, line and passed head, its steps not passed): the
carried join clears a running task's mark, the return and the rejoin move a task back to running. `LackingOnce` shows
that the return pass's own cases read a lowered task as they read it before. This module shows the same of the readers
the attestation settle decides by, as `RejoinMono` shows it of a rejoin: where the tasks `b` are the tasks `a` with
some tasks lowered, the plan and the evidence kept (`Lower`), each of these readers that holds on `b` holds on `a`: a
ready join (`joinReady_low`), a stale join that rejoins (`rejoinsIdle_low`), an attestation complete (`complete_low`)
and an open gate (`gateOpen_low`). `NoObsoleteHoldSettleAll.lean` reads them from the settle's output back to the
attestation settle's fixpoint.

The readers of an attester read of it only its id, needs and line (`attesterOf`), which a lowered task keeps, so a
lowered attester covers its inputs exactly where it did (`attesterCovered_lowered`).
-/

namespace Workflow.NoObsoleteHold.SettleAll

open Workflow SettleAttest RejoinMono LackingOnce

set_option linter.unusedSimpArgs false

/-! ## Lowered tasks, in a chain -/

theorem lowered_trans {X Y Z : Task} (h1 : Lowered X Y) (h2 : Lowered Y Z) : Lowered X Z :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, h2.2.2.1.trans h1.2.2.1, h2.2.2.2.1.trans h1.2.2.2.1, h2.2.2.2.2⟩

theorem lowerLe_refl (a : List Task) : LowerLe a a := ⟨rfl, fun _ => Or.inl rfl⟩

theorem lowerLe_trans {a b c : List Task} (h1 : LowerLe a b) (h2 : LowerLe b c) : LowerLe a c := by
  refine ⟨h1.1.trans h2.1, fun i => ?_⟩
  rcases h2.2 i with e2 | l2
  · rw [e2]; exact h1.2 i
  · rcases h1.2 i with e1 | l1
    · rw [e1] at l2; exact Or.inr l2
    · exact Or.inr (lowered_trans l1 l2)

/-- `sb` is `sa` with some tasks lowered, as the attestation readers read it: the same plan and evidence. -/
structure Lower (sa sb : State) : Prop where
  tasks : LowerLe sa.tasks sb.tasks
  attests : sb.attests = sa.attests
  evidence : sb.evidence = sa.evidence

theorem Lower.refl (s : State) : Lower s s := ⟨lowerLe_refl _, rfl, rfl⟩

theorem Lower.trans {a b c : State} (h1 : Lower a b) (h2 : Lower b c) : Lower a c :=
  ⟨lowerLe_trans h1.tasks h2.tasks, h2.attests.trans h1.attests, h2.evidence.trans h1.evidence⟩

/-! ## What the readers read of an attester -/

/-- The fields of an attester its readers read: its id, needs and line. -/
def attesterOf (u : Task) : Task := { (default : Task) with id := u.id, needs := u.needs, line := u.line }

theorem attesterCovered_of (s : State) (u : Task) : attesterCovered s (attesterOf u) = attesterCovered s u := rfl

theorem implementationInputs_of (tasks : List Task) (u : Task) :
    implementationInputs tasks (attesterOf u) = implementationInputs tasks u := rfl

theorem attesterOf_lowered {X Y : Task} (h : Lowered X Y) : attesterOf Y = attesterOf X := by
  unfold attesterOf
  rw [h.1, h.2.1, h.2.2.1]

/-- A lowered attester covers its inputs exactly where it did. -/
theorem attesterCovered_lowered (s : State) {X Y : Task} (h : Lowered X Y) :
    attesterCovered s Y = attesterCovered s X := by
  rw [← attesterCovered_of s Y, attesterOf_lowered h, attesterCovered_of]

theorem implementationInputs_lowered (tasks : List Task) {X Y : Task} (h : Lowered X Y) :
    implementationInputs tasks Y = implementationInputs tasks X := by
  rw [← implementationInputs_of tasks Y, attesterOf_lowered h, implementationInputs_of]

/-! ## The readers of the attestations -/

theorem attestedInputs_low {sa sb : State} (h : Lower sa sb) (t : Task) (p : Int64) :
    attestedInputs sb t p = attestedInputs sa t p := by
  unfold attestedInputs
  rw [h.attests, implementationInputs_low h.tasks t]

/-- Where an attester covers its inputs on `sb`, it covers them on `sa`: an input it reads passed on `sb` passed on
`sa`, at the same head. -/
theorem attesterCovered_low {sa sb : State} (h : Lower sa sb) (t : Task) (hc : attesterCovered sb t = true) :
    attesterCovered sa t = true := by
  unfold attesterCovered at hc ⊢
  simp only [Id.run_bind, attestedInputs_low h, h.evidence] at hc ⊢
  split at hc
  · rename_i r heq
    have hr := forIn_some_val false _ (fun x acc => by
      dsimp only
      split
      · simp only [Rows.id_bind]
        split
        · rename_i r' heq'
          have := forIn_some_val false _ (fun id u => by
            try dsimp only
            split
            · exact Or.inr ⟨(), rfl⟩
            · exact Or.inl ⟨(), rfl⟩) _ () r' heq'
          subst this
          exact Or.inr ⟨acc, rfl⟩
        · exact Or.inl ⟨_, rfl⟩
      · exact Or.inl ⟨_, rfl⟩) t.line 1 r heq
    rw [hr] at hc
    exact absurd hc (by decide)
  · rename_i heq
    rw [← forIn_rel (· = ·) _ _ ?hh ?hy t.line t.line (all2_self _) 1 heq, heq]
    · rfl
    case hh =>
      intro u v acc huv
      subst huv
      dsimp only
      by_cases hsp : isStepPlace t acc = true
      · simp only [hsp, ↓reduceIte, Rows.id_bind]
        split
        · rename_i r heq'
          exact Or.inr ⟨r, acc, rfl⟩
        · rename_i heq'
          left
          rw [← forIn_rel (· = ·) _ _ ?ih ?iy _ _ (all2_self _) () heq', heq']
          case ih =>
            intro id id' w hid
            subst hid
            try dsimp only
            obtain ⟨hok, hv⟩ := h.tasks.taskOf id
            generalize Workflow.taskOf sb.tasks id = p at hok hv
            generalize Workflow.taskOf sa.tasks id = q at hok hv
            obtain ⟨tb, ok⟩ := p
            obtain ⟨ta, ok'⟩ := q
            dsimp only at hok hv ⊢
            subst hok
            rcases hv with rfl | hl
            · exact Or.inl rfl
            · rw [hl.2.2.2.1, hl.2.2.2.2]
              by_cases hcb : ((!(evidenceOf sa.evidence id t.id acc).2 || ta.passedHead == "" ||
                  id != t.id && !false ||
                  (evidenceOf sa.evidence id t.id acc).1.sourceHead != ta.passedHead ||
                  (evidenceOf sa.evidence id t.id acc).1.verdict != VerdictPass ||
                  (evidenceOf sa.evidence id t.id acc).1.readHead == "") = true)
              · right
                exact ⟨false, (), by rw [ite_eq_left hcb]; rfl⟩
              · left
                have hca : ¬ ((!(evidenceOf sa.evidence id t.id acc).2 || ta.passedHead == "" ||
                    id != t.id && !stepsPassed ta ||
                    (evidenceOf sa.evidence id t.id acc).1.sourceHead != ta.passedHead ||
                    (evidenceOf sa.evidence id t.id acc).1.verdict != VerdictPass ||
                    (evidenceOf sa.evidence id t.id acc).1.readHead == "") = true) := by
                  intro hca
                  apply hcb
                  simp only [Bool.not_false, Bool.and_true] at hcb ⊢
                  simp only [Bool.or_eq_true, Bool.and_eq_true] at hca ⊢
                  rcases hca with ((((h1 | h1) | ⟨h1, -⟩) | h1) | h1) | h1
                  · exact Or.inl (Or.inl (Or.inl (Or.inl (Or.inl h1))))
                  · exact Or.inl (Or.inl (Or.inl (Or.inl (Or.inr h1))))
                  · exact Or.inl (Or.inl (Or.inl (Or.inr h1)))
                  · exact Or.inl (Or.inl (Or.inr h1))
                  · exact Or.inl (Or.inr h1)
                  · exact Or.inr h1
                simp only [hcb, hca, ↓reduceIte]
          case iy =>
            intro id w s' hy
            try dsimp only at hy
            split at hy
            · cases hy
            · cases hy; rfl
      · simp only [hsp, Bool.false_eq_true, ↓reduceIte]
        first | exact Or.inl rfl | exact Or.inl trivial | simp
    case hy =>
      intro v acc s' hy
      try dsimp only at hy
      split at hy
      · simp only [Rows.id_bind] at hy
        split at hy
        · cases hy
        · cases hy; rfl
      · cases hy; rfl

theorem lowerLe_all2 : ∀ (a b : List Task), LowerLe a b → All2 (fun u v => u = v ∨ Lowered v u) b a
  | [], [], _ => All2.nil
  | [], _ :: _, h => absurd h.1 (by simp)
  | _ :: _, [], h => absurd h.1 (by simp)
  | x :: a, y :: b, h => by
    refine All2.cons (by simpa using h.2 0) (lowerLe_all2 a b ⟨by simpa using h.1, fun i => ?_⟩)
    simpa using h.2 (i + 1)

/-- Where the attesters reachable from `required` cover their inputs on `sb`, they do on `sa`, and the required ids
grow alike. -/
theorem attestedPass_low {sa sb : State} (h : Lower sa sb) (required : List String) (x : List String × Bool)
    (hp : attestedPass sb required = some x) : attestedPass sa required = some x := by
  unfold attestedPass at hp ⊢
  simp only [Id.run_bind] at hp ⊢
  split at hp
  · rename_i r heq
    have hr := forIn_some_val none _ (fun u acc => by
      try dsimp only
      split
      · exact Or.inl ⟨_, rfl⟩
      · split <;> (try dsimp only) <;> split
        all_goals first
          | exact Or.inl ⟨_, rfl⟩
          | (split
             · exact Or.inr ⟨_, rfl⟩
             · exact Or.inl ⟨_, rfl⟩)) sb.tasks _ r heq
    subst hr
    cases hp
  · rename_i heq
    rw [← forIn_rel (fun u v => u = v ∨ Lowered v u) _ _ ?hh ?hy sb.tasks sa.tasks
      (lowerLe_all2 _ _ h.tasks) _ heq, heq]
    · exact hp
    case hh =>
      intro u v acc huv
      try dsimp only
      have hl : u.line = v.line := by
        rcases huv with rfl | h'
        · rfl
        · exact h'.2.2.1
      have hi : implements u = implements v := by
        rcases huv with rfl | h'
        · rfl
        · exact lowered_implements h'
      have hid : u.id = v.id := by
        rcases huv with rfl | h'
        · rfl
        · exact h'.1
      have hcov : attesterCovered sb u = attesterCovered sb v := by
        rcases huv with rfl | h'
        · rfl
        · exact attesterCovered_lowered sb h'
      have himpl : implementationInputs sb.tasks u = implementationInputs sa.tasks v := by
        rcases huv with rfl | h'
        · exact implementationInputs_low h.tasks u
        · rw [implementationInputs_lowered _ h']; exact implementationInputs_low h.tasks v
      simp only [hl, hi, hid, hcov, himpl]
      by_cases hc : attesterCovered sb v = true
      · simp only [hc, attesterCovered_low h v hc]
        exact Or.inl trivial
      · have hcf : attesterCovered sb v = false := by simpa using hc
        simp only [hcf, Bool.not_false, ↓reduceIte]
        by_cases h1 : (!v.line.any fun step => step.attests) = true
        · simp only [h1, ↓reduceIte]
          exact Or.inl trivial
        · simp only [h1, Bool.false_eq_true, ↓reduceIte]
          by_cases h2 : (!implements v) = true
          · simp only [h2, ↓reduceIte]
            by_cases h3 : (!(implementationInputs sa.tasks v).any fun id => acc.fst.contains id) = true
            · simp only [h3, ↓reduceIte]
              exact Or.inl trivial
            · simp only [h3, Bool.false_eq_true, ↓reduceIte]
              exact Or.inr ⟨_, _, rfl⟩
          · simp only [h2, Bool.false_eq_true, ↓reduceIte]
            by_cases h3 : (![v.id].any fun id => acc.fst.contains id) = true
            · simp only [h3, ↓reduceIte]
              exact Or.inl trivial
            · simp only [h3, Bool.false_eq_true, ↓reduceIte]
              exact Or.inr ⟨_, _, rfl⟩
    case hy =>
      intro v acc s' hy
      try dsimp only at hy
      split at hy
      · cases hy; rfl
      · split at hy <;> (try dsimp only at hy) <;> split at hy
        all_goals first
          | (cases hy; rfl)
          | (split at hy
             · cases hy
             · cases hy; rfl)

theorem growAttested_low {sa sb : State} (h : Lower sa sb) :
    ∀ (fuel : Nat) (r : List String), growAttested sb fuel r = true → growAttested sa fuel r = true
  | 0, _, _ => rfl
  | fuel + 1, r, hg => by
    unfold growAttested at hg ⊢
    cases hp : attestedPass sb r with
    | none => rw [hp] at hg; cases hg
    | some x =>
      rw [hp] at hg
      rw [attestedPass_low h r x hp]
      obtain ⟨r', g⟩ := x
      dsimp only at hg ⊢
      split at hg
      · rename_i hgt
        rw [ite_eq_left hgt]
        exact growAttested_low h fuel r' hg
      · rename_i hgt
        rw [ite_eq_right hgt]

theorem taskAttested_low {sa sb : State} (h : Lower sa sb) (task : String) (ht : taskAttested sb task = true) :
    taskAttested sa task = true := by
  unfold taskAttested at ht ⊢
  rw [h.tasks.1]
  exact growAttested_low h _ _ ht

/-- **An attestation complete on `sb` is complete on `sa`**: lowering a task makes no task's attestation complete. -/
theorem complete_low {sa sb : State} (h : Lower sa sb) (t : Task) (hc : AttestationComplete sb t) :
    AttestationComplete sa t := by
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := hc
  have hr := joinedCurrent_ready _ _ h2
  refine ⟨inputsDone_low h.tasks t h1, ?_, taskAttested_low h t.id h3, attesterCovered_low h t h4, ?_, h6⟩
  · rw [← joinedCurrent_low h.tasks t hr]; exact h2
  · rw [← containsAttestationHeads_low h.tasks h.evidence t]; exact h5

/-- **A gate open on `sb` is open on `sa`**: a lowered task holds the gate shut on both. -/
theorem gateOpen_low {sa sb : State} (h : Lower sa sb) (t : Task) (hg : GateOpen sb t) : GateOpen sa t := by
  obtain ⟨h1, h2⟩ := hg
  refine ⟨fun u hu hne => ?_, h2.imp id (complete_low h t)⟩
  obtain ⟨i, hi, hiu⟩ := List.getElem_of_mem hu
  have hib : i < sb.tasks.length := by rw [← h.tasks.1]; exact hi
  have hga : sa.tasks.getD i default = u := by simp [List.getD_eq_getElem?_getD, hi, hiu]
  have hmem : sb.tasks.getD i default ∈ sb.tasks := by
    simp [List.getD_eq_getElem?_getD, hib]
  rcases h.tasks.2 i with he | he
  · rw [hga] at he
    rw [he] at hmem
    exact h1 u hmem hne
  · rw [hga] at he
    have hd := h1 _ hmem (by rw [he.1]; exact hne)
    rw [lowered_inputDone he] at hd
    exact absurd hd (by decide)

/-- A join ready on `sb` is ready on `sa`. -/
theorem joinReady_low {sa sb : State} (h : Lower sa sb) {t : Task} (hr : JoinReady sb t) : JoinReady sa t := by
  unfold JoinReady at hr ⊢
  rw [← joinInputs_low h.tasks t hr]
  exact hr

/-- A stale join that rejoins on `sb` rejoins on `sa`. -/
theorem rejoinsIdle_low {sa sb : State} (h : Lower sa sb) {t : Task} (hi : RejoinsIdle sb t) : RejoinsIdle sa t :=
  ⟨hi.1, hi.2.1, joinReady_low h hi.2.2.1, by rw [← joinedCurrent_low h.tasks t hi.2.2.1]; exact hi.2.2.2.1,
    hi.2.2.2.2⟩

/-- info: 'Workflow.NoObsoleteHold.SettleAll.lowerLe_trans' depends on axioms: [propext] -/
#guard_msgs in #print axioms lowerLe_trans
/--
info: 'Workflow.NoObsoleteHold.SettleAll.attesterCovered_lowered' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms attesterCovered_lowered
/--
info: 'Workflow.NoObsoleteHold.SettleAll.attesterCovered_low' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms attesterCovered_low
/-- info: 'Workflow.NoObsoleteHold.SettleAll.attestedPass_low' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestedPass_low
/-- info: 'Workflow.NoObsoleteHold.SettleAll.taskAttested_low' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms taskAttested_low
/-- info: 'Workflow.NoObsoleteHold.SettleAll.complete_low' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms complete_low
/-- info: 'Workflow.NoObsoleteHold.SettleAll.gateOpen_low' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gateOpen_low
/-- info: 'Workflow.NoObsoleteHold.SettleAll.joinReady_low' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms joinReady_low
/-- info: 'Workflow.NoObsoleteHold.SettleAll.rejoinsIdle_low' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoinsIdle_low

end Workflow.NoObsoleteHold.SettleAll
