import Cores.Workflow.OwnHeadRead
import Cores.Workflow.Rows.Inputs
import Cores.Workflow.GateNotice

/-!
# The stall at the merge's gate, and what the settle's last pass keeps beside the tasks

The settle's last pass (`returnLacking`, whose rule `LackingRules.lean` states task by task) rejoins a task of its
rejoin case (`rejoinsUnread`) unless the task stalls at its merge's gate (`stallsAtGate`): it runs, and the snapshot its
last join carried is the one its gate reads now (`gateSnapshotSame`). A new join would carry that same snapshot, so it
would bring in nothing new; where no task verifies, the pass tells the architect the stall instead (`tellGateStalled`)
and leaves the task as it was, then asks the task's due forward read (`readForward`), which writes no task. The told
record of that stall (`gateStalledTold`, one per issue, generation, task and join attempt) keeps a later pass from
telling it again, so this file reads what each move of the pass keeps of the told records, the issue and the generation
(`ToldKept`):

- `tellGateStalled_spec`: where the stall's told record stands, the tell changes nothing; else it puts the record and
  emits the architect's notice (`gateStalledNotice`) as its one effect. It writes no task. It is the one reading of the
  tell both stall notices share (`GateNotice.tellGateNotice_spec`), with the stall's notice.
- `toldKept_lackingStep`: one pass of the loop removes no told record and keeps the issue and the generation, whichever
  of its branches it takes: the return (`returnMoved_told`), the hold while a task verifies (`waitVerifying_told`), the
  stall's tell and the forward read after it, the rejoin (`rejoin_keeps`), a forward read (`toldKept_readForward`), or
  none. `rejoin_tasks` is what a rejoin writes of the tasks.
-/

namespace Workflow

namespace LackingRules

open Rows OwnHeadRead SettleAttest

set_option linter.unusedSimpArgs false

/-! ## The stall at the merge's gate -/

/-- The settle's last pass tells task `t` of `s` stalled at its merge's gate instead of rejoining it (`returnLacking`,
`tellGateStalled`): `t` runs, its pass has not moved, and the snapshot its last join carried is the one its gate reads
now (`gateSnapshotSame`), so a new join would bring in nothing new. The pass tells it only where no task of `s` verifies;
while one does, it holds `t` as it holds every task it would rejoin (`rejoinAttester`). -/
def stallsAtGate (s : State) (t : Task) : Bool :=
  t.state == TaskRunning && !passMoved s t && gateSnapshotSame s t

/-- A passed task never stalls at the gate. -/
theorem stallsAtGate_passed {s : State} {t : Task} (h : t.state = TaskPassed) : stallsAtGate s t = false := by
  have hr : (t.state == TaskRunning) = false := by rw [h]; decide
  simp only [stallsAtGate, hr, Bool.false_and]

/-- A running task stalls exactly where its pass has not moved and the captured snapshot is unchanged. -/
theorem stallsAtGate_running {s : State} {t : Task} (h : t.state = TaskRunning) :
    stallsAtGate s t = (!passMoved s t && gateSnapshotSame s t) := by
  have hr : (t.state == TaskRunning) = true := by simp [h]
  unfold stallsAtGate
  rw [hr, Bool.true_and]

/-- The told record of the stall of `t` in `s` (`tellGateStalled`): the record both stall notices share
(`SettleAttest.stallTold`), one per issue, generation, task and join attempt. -/
def gateStalledTold (s : State) (t : Task) : Told := stallTold s t

theorem gateStalledTold_congr {a b : State} (t : Task) (h1 : a.issue = b.issue) (h2 : a.generation = b.generation) :
    gateStalledTold a t = gateStalledTold b t := by
  unfold gateStalledTold stallTold
  rw [h1, h2]

/-- `y` keeps every told record of `x`, and `x`'s issue and generation, so a told record of `x` names the same stall
in `y`. -/
def ToldKept (x y : Stepping) : Prop :=
  (∀ m ∈ x.s.told, m ∈ y.s.told) ∧ y.s.issue = x.s.issue ∧ y.s.generation = x.s.generation

theorem ToldKept.refl (x : Stepping) : ToldKept x x := ⟨fun _ h => h, rfl, rfl⟩

theorem ToldKept.trans {x y z : Stepping} (h1 : ToldKept x y) (h2 : ToldKept y z) : ToldKept x z :=
  ⟨fun m hm => h2.1 m (h1.1 m hm), h2.2.1.trans h1.2.1, h2.2.2.trans h1.2.2⟩

/-- `Y` is `X` told stalled at its merge's gate by the settle's last pass, which left `out`: as it was, not rejoined,
and `out` holds the told record of that stall. While that record stands, a later tell of the stall at the same issue,
generation and join attempt changes nothing (`tellGateStalled_spec`). -/
def StalledBy (s : State) (out : Stepping) (X Y : Task) : Prop :=
  Y = X ∧ gateStalledTold s X ∈ out.s.told

theorem StalledBy.step {s : State} {x y : Stepping} {X : Task} {j : Nat}
    (h : StalledBy s x X (x.s.tasks.getD j default)) (ht : y.s.tasks.getD j default = x.s.tasks.getD j default)
    (hk : ToldKept x y) : StalledBy s y X (y.s.tasks.getD j default) :=
  ⟨ht.trans h.1, hk.1 _ h.2⟩

theorem mem_putTold_here (l : List Told) (v : Told) : v ∈ putTold l v := mem_put_self _ _ _

/-- `tellGateStalled` writes no task and tells the stall of `t` once: where its told record stands, it changes
nothing; else it puts the record and emits the architect's notice (`gateStalledNotice`) as its one effect. It removes
no told record and keeps the issue and the generation. It is the tell both stall notices share, handed the stall's
notice (`GateNotice.tellGateNotice_spec`). -/
theorem tellGateStalled_spec (x : Stepping) (t : Task) :
    (tellGateStalled x t).s.tasks = x.s.tasks ∧
    (∀ m ∈ x.s.told, m ∈ (tellGateStalled x t).s.told) ∧
    gateStalledTold x.s t ∈ (tellGateStalled x t).s.told ∧
    (tellGateStalled x t).s.issue = x.s.issue ∧ (tellGateStalled x t).s.generation = x.s.generation ∧
    (∃ l, (tellGateStalled x t).effects = x.effects ++ l) ∧
    (gateStalledTold x.s t ∈ x.s.told → tellGateStalled x t = x) ∧
    (gateStalledTold x.s t ∉ x.s.told → ∃ f, (tellGateStalled x t).effects = x.effects ++ [f] ∧
      f.kind = EffectNotice ∧ f.notice = gateStalledNotice x.s t) :=
  GateNotice.tellGateNotice_spec x t (gateStalledNotice x.s t)

theorem toldKept_tellGateStalled (x : Stepping) (t : Task) : ToldKept x (tellGateStalled x t) := by
  obtain ⟨-, h2, -, h4, h5, -, -, -⟩ := tellGateStalled_spec x t
  exact ⟨h2, h4, h5⟩

/-! ## What a rejoin and a return write beside the tasks -/

/-- What a rejoin writes of the tasks where no task verifies: the task at `n` rejoined where it implements nothing and
its first attesting place is a step; else nothing. The gate's head and snapshot ride on the join the rejoin asks, so no
field of the task holds them; a carried join (`c`) writes the task the same way. -/
theorem rejoin_tasks (x : Stepping) (n : Nat) (hv : aTaskVerifies x.s.tasks = false) (c : Bool := false) :
    (rejoinAttester x n c).s.tasks =
      if implements (x.s.tasks.getD n default) = false ∧
          (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true
      then x.s.tasks.set n (Rejoined (x.s.tasks.getD n default)) else x.s.tasks := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  generalize hT : x.s.tasks.getD n default = T
  generalize hS : stepAt T (firstAttesting T) = p
  obtain ⟨step, ok⟩ := p
  dsimp only
  by_cases hi : implements T = true
  · simp [hi]
  · have hi' : implements T = false := by simpa using hi
    cases ok
    · simp [hi']
    · simp only [hi', hv, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte, and_self,
        emit, clearRejoinedRound_eq]
      show (putTask (mootOwed x (fun o => o.task == T.id) Core.EntrySuperseded).s.tasks n _) = _
      rw [SettleFrame.mootOwed_tasks]
      rfl

/-- The wait for a verifying writes one task's wait alone: it keeps the told records, the issue and the generation, and
adds no effect. -/
theorem waitVerifying_told (x : Stepping) (n : Nat) :
    (waitVerifying x n).s.told = x.s.told ∧ (waitVerifying x n).s.issue = x.s.issue ∧
      (waitVerifying x n).s.generation = x.s.generation ∧ ∃ l, (waitVerifying x n).effects = x.effects ++ l := by
  rcases waitVerifying_cases x n with e | ⟨-, e⟩ <;> rw [e] <;> exact ⟨rfl, rfl, rfl, [], (List.append_nil _).symm⟩

theorem toldKept_waitVerifying (x : Stepping) (n : Nat) : ToldKept x (waitVerifying x n) := by
  obtain ⟨w1, w2, w3, -⟩ := waitVerifying_told x n
  exact ⟨fun m hm => by rw [w1]; exact hm, w2, w3⟩

/-- A rejoin, carried (`c`) or not, removes no told record, keeps the issue and the generation, and only adds effects;
while a task verifies it is the wait for that verifying (`waitVerifying_told`), or nothing. -/
theorem rejoin_keeps (x : Stepping) (n : Nat) (c : Bool := false) :
    (rejoinAttester x n c).s.told = x.s.told ∧ (rejoinAttester x n c).s.issue = x.s.issue ∧
      (rejoinAttester x n c).s.generation = x.s.generation ∧
      ∃ l, (rejoinAttester x n c).effects = x.effects ++ l := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  generalize x.s.tasks.getD n default = T
  generalize stepAt T (firstAttesting T) = p
  obtain ⟨step, ok⟩ := p
  dsimp only
  -- the task implements or has no attesting step, the hold while a task verifies, or the rejoin
  split
  all_goals (try split)
  all_goals first
    | (rw [emit_eq, clearRejoinedRound_eq, mootOwed_eq]; exact ⟨rfl, rfl, rfl, _, List.append_assoc _ _ _⟩)
    | exact waitVerifying_told x n
    | exact ⟨rfl, rfl, rfl, [], (List.append_nil _).symm⟩

theorem toldKept_rejoin (x : Stepping) (n : Nat) (c : Bool := false) : ToldKept x (rejoinAttester x n c) := by
  obtain ⟨k1, k2, k3, -⟩ := rejoin_keeps x n c
  exact ⟨fun m hm => by rw [k1]; exact hm, k2, k3⟩

/-- An entry keeps the told records, the issue and the generation: each case of `Entry` states its whole output from
`B`'s state and writes none of them. -/
theorem entry_told {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    s'.told = B.s.told ∧ s'.issue = B.s.issue ∧ s'.generation = B.s.generation := by
  have fin : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → next.told = B.s.told → next.issue = B.s.issue →
      next.generation = B.s.generation →
      s'.told = B.s.told ∧ s'.issue = B.s.issue ∧ s'.generation = B.s.generation := by
    intro next last ra pre suf ho h1 h2 h3
    rw [ho.1]
    exact ⟨h1, h2, h3⟩
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact fin (h3 hh hc ha) rfl rfl rfl
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => fin ho rfl rfl rfl) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => fin ho rfl rfl rfl) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => fin ho rfl rfl rfl) (fun ho => fin ho rfl rfl rfl)
    · exact fin (h2 hh hc) rfl rfl rfl
  · exact fin (h1 hh) rfl rfl rfl

/-- `enter` of the task `T'` put at its index keeps the told records, the issue and the generation (`enters`). -/
theorem enter_told {B : Stepping} {i : Nat} {T' : Task} (hidB : (B.s.tasks.getD i default).id = T'.id)
    (hti : (taskIndex B.s.tasks T'.id).1 = i) (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) :
    (enter { B with s.tasks := putTask B.s.tasks i T' } T' mb c reason ended).s.told = B.s.told ∧
      (enter { B with s.tasks := putTask B.s.tasks i T' } T' mb c reason ended).s.issue = B.s.issue ∧
      (enter { B with s.tasks := putTask B.s.tasks i T' } T' mb c reason ended).s.generation =
        B.s.generation := by
  obtain ⟨-, -, -, hE⟩ := enters hidB hti hlt mb c reason ended
  exact entry_told hE

/-- Leaving a place writes the owed starts and the effect counter alone. -/
theorem leftFrom_told (x : Stepping) (t : Task) (d : Int64) :
    (leftFrom x t d).s.told = x.s.told ∧ (leftFrom x t d).s.issue = x.s.issue ∧
      (leftFrom x t d).s.generation = x.s.generation ∧ (leftFrom x t d).s.tasks = x.s.tasks := by
  unfold leftFrom
  split
  · rw [mootOwed_eq]
    exact ⟨rfl, rfl, rfl, rfl⟩
  · exact ⟨rfl, rfl, rfl, rfl⟩

/-- The return of the input `id` by the settle's last pass (`returnMoved`) keeps the told records, the issue and the
generation: it leaves the input's place, enters it, and marks its held start. -/
theorem returnMoved_told (x : Stepping) (id : String) (why : FailedInput)
    (hlt : (taskIndex x.s.tasks id).1 < x.s.tasks.length) :
    (returnMoved x id why).s.told = x.s.told ∧ (returnMoved x id why).s.issue = x.s.issue ∧
      (returnMoved x id why).s.generation = x.s.generation := by
  have key : ∀ (q : Stepping) (i : Nat) (T' : Task) (k : Nat), (q.s.tasks.getD i default).id = T'.id →
      (taskIndex q.s.tasks T'.id).1 = i → i < q.s.tasks.length →
      ∀ p : Stepping, p = enter { q with s.tasks := putTask q.s.tasks i T' } T' true default "" default →
        (markAgentWait { p with effects := oweFailedFrom p.effects k id why } k id why).s.told = q.s.told ∧
        (markAgentWait { p with effects := oweFailedFrom p.effects k id why } k id why).s.issue = q.s.issue ∧
        (markAgentWait { p with effects := oweFailedFrom p.effects k id why } k id why).s.generation =
          q.s.generation := by
    intro q i T' k hidB hti hi p hp
    obtain ⟨ws, hw⟩ := markAgentWait_eq { p with effects := oweFailedFrom p.effects k id why } k id why
    rw [hw, hp]
    dsimp only
    exact enter_told hidB hti hi true default "" default
  have hX : (returnedInput x.s id).id = (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id := rfl
  obtain ⟨q1, q2, q3, q4⟩ := leftFrom_told x (x.s.tasks.getD (taskIndex x.s.tasks id).1 default)
    (lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks id).1 default))
  obtain ⟨k1, k2, k3⟩ := key (leftFrom x (x.s.tasks.getD (taskIndex x.s.tasks id).1 default)
      (lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks id).1 default)))
    (taskIndex x.s.tasks id).1 (returnedInput x.s id)
    (leftFrom x (x.s.tasks.getD (taskIndex x.s.tasks id).1 default)
      (lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks id).1 default))).effects.length
    (by rw [q4, hX]) (by rw [q4, hX]; exact Rows.taskIndex_getD_self x.s.tasks id) (by rw [q4]; exact hlt) _ rfl
  unfold returnMoved
  exact ⟨k1.trans q1, k2.trans q2, k3.trans q3⟩

theorem toldKept_returnMoved (x : Stepping) (id : String) (why : FailedInput)
    (hlt : (taskIndex x.s.tasks id).1 < x.s.tasks.length) : ToldKept x (returnMoved x id why) := by
  obtain ⟨k1, k2, k3⟩ := returnMoved_told x id why hlt
  exact ⟨fun m hm => by rw [k1]; exact hm, k2, k3⟩

theorem toldKept_readForward (x : Stepping) (t : Task) (head : String) :
    ToldKept x (readForward x t head) :=
  readForward_of (P := ToldKept x) (ToldKept.refl x) (fun _ _ => ⟨fun _ h => h, rfl, rfl⟩) t head

/-- One pass of `returnLacking`'s loop removes no told record and keeps the issue and the generation, whichever of its
branches it takes: the return, the hold while a task verifies, the stall's tell with or without the forward read after
it, the rejoin, a forward read, or none. -/
theorem toldKept_lackingStep (s0 : State) (t : Task) (x : Stepping)
    (hlt : (taskIndex x.s.tasks t.id).1 < x.s.tasks.length) : ToldKept x (lackingStep s0 t x) := by
  unfold lackingStep
  repeat' split
  all_goals first
    | with_reducible exact toldKept_returnMoved x _ _ hlt
    | with_reducible exact toldKept_waitVerifying x _
    | with_reducible exact toldKept_tellGateStalled x t
    | with_reducible exact (toldKept_tellGateStalled x t).trans (toldKept_readForward (tellGateStalled x t) t _)
    | with_reducible exact toldKept_rejoin x _
    | with_reducible exact toldKept_readForward x t _
    | with_reducible exact ToldKept.refl x

theorem starts_le_of_prefix {x y : Stepping} (h : ∃ l, y.effects = x.effects ++ l) (i : String) :
    Rows.starts i x ≤ Rows.starts i y := by
  obtain ⟨l, hl⟩ := h
  simp only [Rows.starts, Rows.count, hl, List.countP_append]
  omega

end LackingRules

end Workflow
