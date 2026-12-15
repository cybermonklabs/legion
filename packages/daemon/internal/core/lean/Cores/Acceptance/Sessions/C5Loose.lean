import Cores.Sessions.Proofs
import Cores.Sessions.Faults.Common

/-!
# Acceptance: `c5_waits` accepts a Close and a Moot of the wrong obligation

`C5Waits` ties each `Close` and `Moot` to the kind of the event and to some stored wait, never to
the wait the event names. `addFx extra` is the copy's step with `extra s e` appended to its
effects and the state unchanged. With `extra` the planted
- `closeAll`: at a work point of one wait, every other open wait is closed `woken`;
- `mootAll`: at a move of one issue to backlog, every open wait of every other issue's agents is
  mooted by `Backlog`;
`C5Waits (addFx extra)` holds (`planted_c5_waits`). The concrete runs show each wrong effect from
the empty state, and the unchanged step's effects on the same events (the controls).
-/

namespace Sessions.Acceptance.C5Loose

open Sessions Sessions.Faults

def addFx (extra : State → Event → List Effect) : StepFn :=
  fun l s e => ((step l s e).1, (step l s e).2 ++ extra s e)

theorem addFx_fst (extra : State → Event → List Effect) (l : Limits) (s : State) (e : Event) :
    (addFx extra l s e).1 = (step l s e).1 := by
  simp only [addFx]

theorem reach_addFx {extra : State → Event → List Effect} {l : Limits} {s : State}
    (h : Reach (addFx extra) l s) : Reach step l s := by
  induction h with
  | init => exact .init
  | step e _ ih => rw [addFx_fst]; exact .step e ih

/-- What `C5Waits` asks of a Close at a work point, or of a Moot at a move to backlog. -/
def Lawful (s : State) (e : Event) (x : Effect) : Prop :=
  (x.kind = EffectClose ∧ x.close.kind = KindWait ∧ storedWait s x.close.subject x.close.episode ∧
     x.close.outcome = "woken" ∧ e.kind = EventWorkPoint) ∨
  (x.kind = EffectMoot ∧ x.moot.kind = KindWait ∧ storedWait s x.moot.subject x.moot.episode ∧
     e.kind = EventIssueFacts ∧ e.issueFacts.status = Backlog ∧ x.moot.by_ = Core.Backlog)

theorem opens_append (fx extra : List Effect) (h : ∀ x ∈ extra, x.kind ≠ EffectOpen) :
    opens (fx ++ extra) = opens fx := by
  have h0 : extra.filter (·.kind == EffectOpen) = [] :=
    List.filter_eq_nil_iff.2 (fun x hx => by simpa using h x hx)
  simp only [opens, List.filter_append, h0, List.append_nil]

theorem c5_addFx (extra : State → Event → List Effect) (hl : ∀ s e, ∀ x ∈ extra s e, Lawful s e x) :
    C5Waits (addFx extra) := by
  intro l s e hr
  have h5 := c5_waits l s e (reach_addFx hr)
  have hno : ∀ x ∈ extra s e, x.kind ≠ EffectOpen := by
    intro x hx
    rcases hl s e x hx with ⟨h, -⟩ | ⟨h, -⟩ <;> rw [h] <;> decide
  have hop := opens_append (step l s e).2 (extra s e) hno
  dsimp only [addFx] at h5 ⊢
  rw [hop]
  obtain ⟨ha, hb, hc, hd, he, hf⟩ := h5
  refine ⟨?_, hb, hc, ?_, ?_, hf⟩
  · intro x hx hk
    rcases List.mem_append.1 hx with hx | hx
    · exact ha x hx hk
    · exact absurd hk (hno x hx)
  · intro x hx hk
    rcases List.mem_append.1 hx with hx | hx
    · exact hd x hx hk
    · rcases hl s e x hx with ⟨-, h1, h2, h3, h4⟩ | ⟨h0, -⟩
      · exact ⟨h1, .inl h2, .inr (.inr ⟨h3, .inl h4⟩)⟩
      · rw [h0] at hk; exact absurd hk (by decide)
  · intro x hx hk
    rcases List.mem_append.1 hx with hx | hx
    · exact he x hx hk
    · rcases hl s e x hx with ⟨h0, -⟩ | ⟨-, h1, h2, h3, h4, h5⟩
      · rw [h0] at hk; exact absurd hk (by decide)
      · exact ⟨h1, h2, .inl ⟨h3, h4, h5⟩⟩

/-- At a work point, every other open wait closed `woken`. -/
def closeAll (s : State) (e : Event) : List Effect :=
  if e.kind == EventWorkPoint then
    (s.waits.filter fun w => w.episode != 0 && waitSubject w != e.workPoint.subject).map fun w =>
      { kind := EffectClose, close := { kind := KindWait, subject := waitSubject w, episode := w.episode, outcome := "woken" } }
  else []

/-- At a move of an issue to backlog, every open wait of another issue's agent mooted by `Backlog`. -/
def mootAll (s : State) (e : Event) : List Effect :=
  if e.kind == EventIssueFacts && e.issueFacts.status == Backlog then
    (s.waits.filter fun w => w.episode != 0 && !(s.agent? w.agent).any (·.issue == e.issueFacts.issue)).map fun w =>
      { kind := EffectMoot, moot := { kind := KindWait, subject := waitSubject w, episode := w.episode, by_ := Core.Backlog } }
  else []

def planted : StepFn := addFx fun s e => closeAll s e ++ mootAll s e

theorem planted_c5_waits : C5Waits planted := by
  apply c5_addFx
  intro s e x hx
  rcases List.mem_append.1 hx with hx | hx
  · unfold closeAll at hx
    split at hx
    · rename_i hk
      obtain ⟨w, hw, rfl⟩ := List.mem_map.1 hx
      exact .inl ⟨rfl, rfl, ⟨w, (List.mem_filter.1 hw).1, rfl, rfl⟩, rfl, by simpa using hk⟩
    · simp at hx
  · unfold mootAll at hx
    split at hx
    · rename_i hk
      obtain ⟨w, hw, rfl⟩ := List.mem_map.1 hx
      simp only [Bool.and_eq_true, beq_iff_eq] at hk
      exact .inr ⟨rfl, rfl, ⟨w, (List.mem_filter.1 hw).1, rfl, rfl⟩, hk.1, hk.2, rfl⟩
    · simp at hx

/-! ## The concrete runs -/

def declare (at_ : Core.Time) (a w : String) (for_ : Int64) : Event :=
  { kind := EventWaitDeclared, «at» := at_, waitDeclared := { wait := w, agent := a, run := "r", «for» := for_ } }

/-- One admitted issue, two ready workers, each with a declared wait. -/
def twoWaits : List Event :=
  [issueIn 1 "I" Workflow 1, admit 2 "I" 7, want 3 "w1" "I" stepWant, want 3 "w2" "I" [{ reason := ReasonStep, ref := "T2" }]] ++
    boot 4 "w1" 1 ++ boot 4 "w2" 1 ++ [declare 5 "w1" "a" 60000, declare 5 "w2" "b" 600000]

def pointA : Event :=
  { kind := EventWorkPoint, «at» := 60005, workPoint := { kind := KindWait, subject := "w1/a", episode := 1 } }

def closes (fx : List Effect) : List (String × Int64 × String) :=
  (fx.filter (·.kind == EffectClose)).map fun x => (x.close.subject, x.close.episode, x.close.outcome)

/-- The planted step closes `w2/b` woken at `w1/a`'s work point; the copy closes only `w1/a`. -/
theorem close_wrong_wait :
    closes (planted lf (runState planted lf {} twoWaits) pointA).2 = [("w1/a", 1, "woken"), ("w2/b", 2, "woken")] ∧
    closes (step lf (runState step lf {} twoWaits) pointA).2 = [("w1/a", 1, "woken")] := by
  decide +kernel

/-- Two admitted issues, one ready worker each, each with a declared wait; then `I1` moves to backlog. -/
def twoIssues : List Event :=
  [issueIn 1 "I1" Workflow 1, issueIn 1 "I2" Workflow 2, admit 2 "I1" 7, admit 2 "I2" 8,
   want 3 "w1" "I1" stepWant, want 3 "w2" "I2" stepWant] ++
    boot 4 "w1" 1 ++ boot 4 "w2" 1 ++ [declare 5 "w1" "a" 600000, declare 5 "w2" "b" 600000]

def backlogI1 : Event := issueIn 6 "I1" Backlog 1

def moots (fx : List Effect) : List (String × Int64 × String) :=
  (fx.filter (·.kind == EffectMoot)).map fun x => (x.moot.subject, x.moot.episode, x.moot.by_)

/-- The planted step moots `I2`'s worker's wait by `Backlog` when `I1` moves to backlog; the copy
moots only `I1`'s. -/
theorem moot_wrong_wait :
    moots (planted lf (runState planted lf {} twoIssues) backlogI1).2 = [("w1/a", 1, "backlog"), ("w2/b", 2, "backlog")] ∧
    moots (step lf (runState step lf {} twoIssues) backlogI1).2 = [("w1/a", 1, "backlog")] := by
  decide +kernel

#print axioms planted_c5_waits
#print axioms close_wrong_wait
#print axioms moot_wrong_wait

end Sessions.Acceptance.C5Loose
