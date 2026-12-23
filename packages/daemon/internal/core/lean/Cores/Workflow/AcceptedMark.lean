import Cores.Workflow.Step

/-!
# The mark of the accepted place: what it keeps (INFRA-6532 S4)

`markAccepted` (`Step.lean`) writes `Owe.accepted` on the starts of one task among the effects from an index on, and
changes nothing else. These lemmas say so in the forms the proofs of the passes read: the effects without the field
(`unaccepted`) are the same list (`markAccepted_unaccepted`), so every read of an effect but its accepted place is
the same; its length and its prefix are kept; and an effect of the marked list is one of the list, or one of the list
with the place written.
-/

namespace Workflow

/-- An effect with no accepted place. -/
def unaccepted (f : Effect) : Effect := { f with owe.accepted := 0 }

theorem acceptedMark_cases (id : String) (a : Int64) (f : Effect) :
    acceptedMark id a f = f ∨
      (acceptedMark id a f = { f with owe.accepted := a } ∧
        (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = id) := by
  unfold acceptedMark
  split
  · rename_i h
    simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at h
    exact Or.inr ⟨rfl, h.1, h.2⟩
  · exact Or.inl rfl

theorem unaccepted_acceptedMark (id : String) (a : Int64) (f : Effect) :
    unaccepted (acceptedMark id a f) = unaccepted f := by
  rcases acceptedMark_cases id a f with h | ⟨h, -⟩ <;> rw [h] <;> rfl

/-- A start of task `id` the mark leaves is one it marked: it carries `a`. -/
theorem acceptedMark_start (id : String) (a : Int64) (f : Effect)
    (hk : (acceptedMark id a f).kind = EffectOweTask ∨ (acceptedMark id a f).kind = EffectAwaitAgent)
    (ht : (acceptedMark id a f).owe.task = id) : (acceptedMark id a f).owe.accepted = a := by
  by_cases hc : ((f.kind == EffectOweTask || f.kind == EffectAwaitAgent) && f.owe.task == id) = true
  · simp only [acceptedMark, hc, ↓reduceIte]
  · simp only [acceptedMark, hc, Bool.false_eq_true, ↓reduceIte] at hk ht ⊢
    exfalso
    apply hc
    simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq]
    exact ⟨hk, ht⟩

/-- Any read of an effect that does not read its accepted place reads a marked effect as it was. -/
theorem acceptedMark_read {β : Type} (p : Effect → β) (hp : ∀ f, p (unaccepted f) = p f) (id : String) (a : Int64)
    (f : Effect) : p (acceptedMark id a f) = p f := by
  rw [← hp (acceptedMark id a f), unaccepted_acceptedMark, hp]

theorem acceptedMark_kind (id : String) (a : Int64) (f : Effect) : (acceptedMark id a f).kind = f.kind :=
  acceptedMark_read (·.kind) (fun _ => rfl) id a f

theorem acceptedMark_id (id : String) (a : Int64) (f : Effect) : (acceptedMark id a f).id = f.id :=
  acceptedMark_read (·.id) (fun _ => rfl) id a f

theorem markAccepted_unaccepted (l : List Effect) (n : Nat) (id : String) (a : Int64) :
    (markAccepted l n id a).map unaccepted = l.map unaccepted := by
  unfold markAccepted
  rw [List.map_append, List.map_map]
  conv => rhs; rw [← List.take_append_drop n l, List.map_append]
  congr 1
  exact List.map_congr_left fun f _ => unaccepted_acceptedMark id a f

/-- Any read of an effect that does not read its accepted place reads the marked list as the list. -/
theorem markAccepted_map {β : Type} (p : Effect → β) (hp : ∀ f, p (unaccepted f) = p f) (l : List Effect) (n : Nat)
    (id : String) (a : Int64) : (markAccepted l n id a).map p = l.map p := by
  have h := congrArg (List.map p) (markAccepted_unaccepted l n id a)
  simp only [List.map_map] at h
  have e : ∀ m : List Effect, m.map (p ∘ unaccepted) = m.map p := fun m =>
    List.map_congr_left fun f _ => hp f
  rw [e, e] at h
  exact h

theorem markAccepted_length (l : List Effect) (n : Nat) (id : String) (a : Int64) :
    (markAccepted l n id a).length = l.length := by
  simpa using congrArg List.length (markAccepted_unaccepted l n id a)

/-- The mark from the end of `pre` on leaves `pre` and marks the effects after it. -/
theorem markAccepted_append (pre m : List Effect) (id : String) (a : Int64) :
    markAccepted (pre ++ m) pre.length id a = pre ++ m.map (acceptedMark id a) := by
  unfold markAccepted
  simp

/-- The mark from an index at or after the end of `pre` leaves `pre`. -/
theorem markAccepted_append_le (pre m : List Effect) (n : Nat) (h : pre.length ≤ n) (id : String) (a : Int64) :
    markAccepted (pre ++ m) n id a = pre ++ markAccepted m (n - pre.length) id a := by
  unfold markAccepted
  have ht : List.take n (pre ++ m) = pre ++ List.take (n - pre.length) m := by
    rw [List.take_append, List.take_of_length_le h]
  have hd : List.drop n (pre ++ m) = List.drop (n - pre.length) m := by
    rw [List.drop_append, List.drop_of_length_le h, List.nil_append]
  rw [ht, hd, List.append_assoc]

theorem mem_markAccepted {l : List Effect} {n : Nat} {id : String} {a : Int64} {f : Effect}
    (h : f ∈ markAccepted l n id a) :
    f ∈ l ∨ ∃ g ∈ l, f = { g with owe.accepted := a } ∧ (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧
      g.owe.task = id := by
  unfold markAccepted at h
  rcases List.mem_append.mp h with h | h
  · exact Or.inl (List.mem_of_mem_take h)
  · obtain ⟨g, hg, rfl⟩ := List.mem_map.mp h
    have hg' := List.mem_of_mem_drop hg
    rcases acceptedMark_cases id a g with he | ⟨he, hk, ht⟩
    · rw [he]; exact Or.inl hg'
    · rw [he]; exact Or.inr ⟨g, hg', rfl, hk, ht⟩

/-- Each effect of the list stands in the marked list, as it was or with the place written. -/
theorem mem_of_markAccepted {l : List Effect} {n : Nat} {id : String} {a : Int64} {g : Effect} (h : g ∈ l) :
    ∃ f ∈ markAccepted l n id a, unaccepted f = unaccepted g := by
  have : unaccepted g ∈ (markAccepted l n id a).map unaccepted := by
    rw [markAccepted_unaccepted]; exact List.mem_map_of_mem h
  obtain ⟨f, hf, he⟩ := List.mem_map.mp this
  exact ⟨f, hf, he⟩

/-- An effect of the marked list reads, but for its accepted place, as an effect of the list. -/
theorem markAccepted_mem {l : List Effect} {n : Nat} {id : String} {a : Int64} {f : Effect}
    (h : f ∈ markAccepted l n id a) : ∃ g ∈ l, unaccepted g = unaccepted f := by
  have : unaccepted f ∈ l.map unaccepted := by
    rw [← markAccepted_unaccepted l n id a]; exact List.mem_map_of_mem h
  obtain ⟨g, hg, he⟩ := List.mem_map.mp this
  exact ⟨g, hg, he⟩

/-- Two effects that read the same but for the accepted place are of one kind, id, step, join, notice and owe's
task, place, role, claim, entry and failed input. -/
theorem unaccepted_fields {f g : Effect} (h : unaccepted g = unaccepted f) :
    g.kind = f.kind ∧ g.id = f.id ∧ g.step = f.step ∧ g.join = f.join ∧ g.notice = f.notice ∧
      g.owe.task = f.owe.task ∧ g.owe.place = f.owe.place ∧ g.owe.role = f.owe.role ∧ g.owe.claim = f.owe.claim ∧
      g.owe.entry = f.owe.entry ∧ g.owe.resent = f.owe.resent ∧ g.owe.failed = f.owe.failed ∧
      g.owe.movedBack = f.owe.movedBack ∧ g.owe.fromAgentWait = f.owe.fromAgentWait ∧ g.owe.report = f.owe.report ∧
      g.owe.phase = f.owe.phase ∧ g.owe.reason = f.owe.reason := by
  exact ⟨congrArg (·.kind) h, congrArg (·.id) h, congrArg (·.step) h, congrArg (·.join) h, congrArg (·.notice) h,
    congrArg (·.owe.task) h, congrArg (·.owe.place) h, congrArg (·.owe.role) h, congrArg (·.owe.claim) h,
    congrArg (·.owe.entry) h, congrArg (·.owe.resent) h, congrArg (·.owe.failed) h, congrArg (·.owe.movedBack) h,
    congrArg (·.owe.fromAgentWait) h, congrArg (·.owe.report) h, congrArg (·.owe.phase) h, congrArg (·.owe.reason) h⟩

/-! ## The sign-off's move (`acceptedMove`) -/

theorem acceptedMove_cases (p : Phase) (t : Task) (n : Nat) (x : Stepping) :
    acceptedMove p t n x = x ∨
      (p = Accepting ∧ acceptedMove p t n x = { x with effects := markAccepted x.effects n t.id (t.«at» - 1) }) := by
  unfold acceptedMove
  split
  · rename_i h
    exact Or.inr ⟨by simpa using h, rfl⟩
  · exact Or.inl rfl

theorem acceptedMove_accepting {p : Phase} (h : p = Accepting) (t : Task) (n : Nat) (x : Stepping) :
    acceptedMove p t n x = { x with effects := markAccepted x.effects n t.id (t.«at» - 1) } := by
  subst h
  unfold acceptedMove
  simp

theorem acceptedMove_other {p : Phase} (h : p ≠ Accepting) (t : Task) (n : Nat) (x : Stepping) :
    acceptedMove p t n x = x := by
  unfold acceptedMove
  simp [h]

theorem acceptedMove_s (p : Phase) (t : Task) (n : Nat) (x : Stepping) : (acceptedMove p t n x).s = x.s := by
  rcases acceptedMove_cases p t n x with h | ⟨-, h⟩ <;> rw [h]

theorem acceptedMove_at (p : Phase) (t : Task) (n : Nat) (x : Stepping) :
    (acceptedMove p t n x).«at» = x.«at» := by
  rcases acceptedMove_cases p t n x with h | ⟨-, h⟩ <;> rw [h]

/-- Any read of a stepping's effects that does not read their accepted place reads the move's as the move's own. -/
theorem acceptedMove_map {β : Type} (q : Effect → β) (hq : ∀ f, q (unaccepted f) = q f) (p : Phase) (t : Task)
    (n : Nat) (x : Stepping) : (acceptedMove p t n x).effects.map q = x.effects.map q := by
  rcases acceptedMove_cases p t n x with h | ⟨-, h⟩ <;> rw [h]
  exact markAccepted_map q hq x.effects n t.id _

theorem acceptedMove_length (p : Phase) (t : Task) (n : Nat) (x : Stepping) :
    (acceptedMove p t n x).effects.length = x.effects.length := by
  rcases acceptedMove_cases p t n x with h | ⟨-, h⟩ <;> rw [h]
  exact markAccepted_length x.effects n t.id _

/-- The move's effects after `pre`, where its own go on from `pre`: `pre`, then its own marked or not. -/
theorem acceptedMove_append {p : Phase} {t : Task} {x : Stepping} {pre m : List Effect} (he : x.effects = pre ++ m)
    {n : Nat} (hn : pre.length ≤ n) :
    ∃ m', (acceptedMove p t n x).effects = pre ++ m' ∧ m'.map unaccepted = m.map unaccepted := by
  rcases acceptedMove_cases p t n x with h | ⟨-, h⟩ <;> rw [h]
  · exact ⟨m, he, rfl⟩
  · refine ⟨markAccepted m (n - pre.length) t.id (t.«at» - 1), ?_, markAccepted_unaccepted _ _ _ _⟩
    show markAccepted x.effects n t.id (t.«at» - 1) = _
    rw [he, markAccepted_append_le _ _ _ hn]

/-- An effect of a list that reads as another's but for the accepted place stands among that other list's. -/
theorem mem_of_unaccepted {l l' : List Effect} (hm : l'.map unaccepted = l.map unaccepted) {f : Effect}
    (hf : f ∈ l) : ∃ g ∈ l', unaccepted g = unaccepted f := by
  have : unaccepted f ∈ l'.map unaccepted := by rw [hm]; exact List.mem_map_of_mem hf
  obtain ⟨g, hg, he⟩ := List.mem_map.mp this
  exact ⟨g, hg, he⟩

/-- The effects of a move from the step of phase `p` of task `t`, its own from `n` on: from the owner's acceptance a
sign-off's, whose starts of `t` name the place before the acceptance (`markAccepted`); any other move's as they are.
`acceptedMove` writes them (`acceptedMove_effects`). -/
def acceptedEffects (p : Phase) (t : Task) (n : Nat) (effs : List Effect) : List Effect :=
  if p == Accepting then markAccepted effs n t.id (t.«at» - 1) else effs

theorem acceptedMove_effects (p : Phase) (t : Task) (n : Nat) (x : Stepping) :
    (acceptedMove p t n x).effects = acceptedEffects p t n x.effects := by
  unfold acceptedMove acceptedEffects
  split <;> rfl

/-- The move as a stepping: its state and time, and its effects marked. -/
theorem acceptedMove_eq (p : Phase) (t : Task) (n : Nat) (x : Stepping) :
    acceptedMove p t n x = { x with effects := acceptedEffects p t n x.effects } := by
  unfold acceptedMove acceptedEffects
  split <;> rfl

/-- A move from a step that is no owner's acceptance names no accepted place. -/
theorem acceptedEffects_other {p : Phase} (h : p ≠ Accepting) (t : Task) (n : Nat) (l : List Effect) :
    acceptedEffects p t n l = l := by
  unfold acceptedEffects
  simp [h]

/-- A list with no start after its prefix is left by the mark from the end of that prefix. -/
theorem markAccepted_quiet (pre l : List Effect) (id : String) (a : Int64)
    (h : ∀ f ∈ l, f.kind ≠ EffectOweTask ∧ f.kind ≠ EffectAwaitAgent) :
    markAccepted (pre ++ l) pre.length id a = pre ++ l := by
  rw [markAccepted_append]
  congr 1
  conv => rhs; rw [← List.map_id l]
  refine List.map_congr_left fun f hf => ?_
  rcases acceptedMark_cases id a f with e | ⟨-, hk, -⟩
  · exact e
  · rcases hk with hk | hk
    · exact absurd hk (h f hf).1
    · exact absurd hk (h f hf).2

theorem acceptedEffects_quiet (p : Phase) (t : Task) (pre l : List Effect)
    (h : ∀ f ∈ l, f.kind ≠ EffectOweTask ∧ f.kind ≠ EffectAwaitAgent) :
    acceptedEffects p t pre.length (pre ++ l) = pre ++ l := by
  unfold acceptedEffects
  split
  · exact markAccepted_quiet pre l t.id _ h
  · rfl

/-- The marked effects after a prefix `pre` the mark starts at: `pre`, then the effects after it marked. -/
theorem acceptedEffects_append (p : Phase) (t : Task) (pre l : List Effect) :
    acceptedEffects p t pre.length (pre ++ l) = pre ++ acceptedEffects p t 0 l := by
  unfold acceptedEffects
  split
  · rw [markAccepted_append]
    unfold markAccepted
    simp
  · rfl

end Workflow
