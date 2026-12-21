import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep6

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: the engine's review handler and round settle (INFRA-6532)

The engine's moves (`ReviewHandler.lean`) keep the frame `KS`: its finish makes passed tasks done
(`KF.engineFinishPass`) and keeps each task's id, line, place and passed head (`fk`); its move on (`engineMoveOn`, read
through `engineMoveOn_eq`) records the pass's head only at the last implementation or of a task that implements nothing
(`emHead_spec`), waits at the merge's gate only at the line's last step place (`NoAttAfter`), and moves the task on
where its own current pass stands at its place; its returns go back to an earlier place or a last implementation. So
the settle of a review round (`engineSettleReview`) keeps `SelfFrame` where the round's task is open in it and, where
it implements and its attestation reads its place, the evidence's own row there is no newer than its reviewer's run
(`RoundFreshAt`): its approval then writes that task's own current pass (`approve_own`).
-/

namespace Workflow

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false

/-! ## Results of moves that may err (`Option`; as `ProgressPassHead.lean:977-1023`) -/

namespace PassHead

/-- Every result of an `Option` computation meets `I`. -/
def Opt {α : Type} (I : α → Prop) (o : Option α) : Prop := ∀ x, o = some x → I x

theorem opt_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (pure a) := by
  intro x hx
  cases hx
  exact h

theorem opt_failure {α : Type} {I : α → Prop} : Opt I (failure : Option α) := by
  intro x hx
  cases hx

theorem opt_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Option α} {k : α → Option β}
    (hm : Opt J m) (hk : ∀ a, J a → Opt I (k a)) : Opt I (m >>= k) := by
  intro x hx
  cases hm' : m with
  | none => rw [hm'] at hx; cases hx
  | some a => rw [hm'] at hx; exact hk a (hm a hm') x hx

theorem opt_ite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : Opt I a)
    (hb : Opt I b) : Opt I (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem opt_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Option (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → Opt (fun r => I r.value) (f a b)) : Opt I (forIn l init f) := by
  induction l generalizing init with
  | nil => exact opt_pure h0
  | cons a l ih =>
    rw [List.forIn_cons]
    refine opt_bind (hf a List.mem_cons_self init h0) fun r hr => ?_
    cases r with
    | done b => exact opt_pure hr
    | yield b => exact ih b hr fun a' ha' => hf a' (List.mem_cons_of_mem _ ha')

theorem opt_mono {α : Type} {I J : α → Prop} {o : Option α} (h : Opt I o) (hIJ : ∀ x, I x → J x) : Opt J o :=
  fun x hx => hIJ x (h x hx)

theorem opt_failure_bind {α β : Type} {I : β → Prop} {k : α → Option β} : Opt I ((failure : Option α) >>= k) :=
  opt_bind (J := fun _ => False) opt_failure fun _ hf => hf.elim

end PassHead
/-! ## The engine's functions that write no task, or one -/

theorem KS.keepCore {a b x : Stepping} (h : KS a x) : KS a (keepCore b x) := KS.mk h rfl rfl rfl

theorem KS.arrived {a x : Stepping} (h : KS a x) : KS a (arrived x) := KS.mk h rfl rfl rfl

theorem KS.seeReview {a x : Stepping} {v : ReviewFact} (h : KS a x) : KS a (seeReview x v) := by
  unfold _root_.ProgressLine.Workflow.seeReview
  split
  · exact KS.mk h rfl rfl rfl
  · exact h

theorem KS.engineEnter {a x : Stepping} {ti : Nat} (h : KS a x) : KS a (engineEnter x ti) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineEnter]
  repeat' ks_step

/-- A wait for attestation of the task at `ti` keeps the clause where it holds its own current pass at its place and no
place its attestation reads comes after it. -/
theorem TaskOK.waitAtt {a x : Stepping} {ti : Nat} (h : KS a x) (hm : MoveOK a x ti) (hn : NoAttAfter a x ti) :
    TaskOK a.s ti { x.s.tasks.getD ti default with wait := WaitAttestation } := by
  have hT := h.task ti
  refine ⟨hT.1, hT.2.1, fun himp => ⟨fun k hk ha hB => ?_, fun hs => (hT.2.2 himp).2 hs⟩⟩
  rcases hB with hB | hB | ⟨-, hB⟩
  · exact (hT.2.2 himp).1 k hk ha (Or.inl hB)
  · exact (hT.2.2 himp).1 k hk ha (Or.inr (Or.inl hB))
  · rcases le_cases hB with hlt | heq
    · exact absurd ha (hn himp _ hlt)
    · have := hm himp (by rw [heq]; exact ha)
      rw [← heq]
      exact this

theorem KS.engineWait {a x : Stepping} {ti : Nat} (h : KS a x) (hm : MoveOK a x ti) (hn : NoAttAfter a x ti) :
    KS a (engineWait x ti) := by
  unfold _root_.ProgressLine.Workflow.engineWait
  dsimp only
  split
  · exact h
  · exact KS.put h rfl rfl rfl (TaskOK.waitAtt h hm hn)

/-! ## The engine's finish keeps each task's id, line, place and passed head -/

/-- The fields of a task `MoveOK` and `NoAttAfter` read. -/
def fk (t : Task) : String × List LineStep × Int64 × String := (t.id, t.line, t.«at», t.passedHead)

theorem fk_getD {l m : List Task} (h : l.map fk = m.map fk) (i : Nat) :
    fk (l.getD i default) = fk (m.getD i default) := by
  have h' := congrArg (fun l => l[i]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  rcases hl : l[i]? with _ | x <;> rcases hm : m[i]? with _ | y <;> simp_all

theorem fk_fields {T U : Task} (h : fk T = fk U) :
    T.id = U.id ∧ T.line = U.line ∧ T.«at» = U.«at» ∧ T.passedHead = U.passedHead := by
  simp only [fk, Prod.mk.injEq] at h
  exact h

theorem MoveOK.of_fk {a x y : Stepping} {ti : Nat} (hm : MoveOK a x ti) (h : y.s.tasks.map fk = x.s.tasks.map fk) :
    MoveOK a y ti := by
  obtain ⟨h1, h2, h3, h4⟩ := fk_fields (fk_getD h ti)
  exact MoveOK.transfer hm h1 h2 h3 (fun _ _ => h4)

theorem NoAttAfter.of_fk {a x y : Stepping} {ti : Nat} (hn : NoAttAfter a x ti)
    (h : y.s.tasks.map fk = x.s.tasks.map fk) : NoAttAfter a y ti := by
  obtain ⟨-, h2, h3, -⟩ := fk_fields (fk_getD h ti)
  exact hn.transfer h2 h3

theorem map_put_fk {l : List Task} {i : Nat} {T : Task} (hk : fk T = fk (l.getD i default)) :
    (putTask l i T).map fk = l.map fk := by
  unfold putTask
  rw [List.map_set]
  by_cases hi : i < l.length
  · have e : (l.map fk)[i]'(by simpa using hi) = fk T := by
      rw [List.getElem_map, hk, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
    rw [← e, List.set_getElem_self]
  · exact List.set_eq_of_length_le (by simpa using hi)

/-- `y` keeps the frame of `a`, and each task's id, line, place and passed head of `x`. -/
def KF (a x y : Stepping) : Prop := KS a y ∧ y.s.tasks.map fk = x.s.tasks.map fk

theorem KF.put {a x y : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KF a x y) (ht : S.tasks = putTask y.s.tasks i T) (he : S.evidence = y.s.evidence)
    (hat : S.attests = y.s.attests) (hT : TaskOK a.s i T) (hk : fk T = fk (y.s.tasks.getD i default)) :
    KF a x { s := S, effects := E, «at» := t } :=
  ⟨KS.put h.1 ht he hat hT, by show S.tasks.map fk = _; rw [ht, map_put_fk hk]; exact h.2⟩

theorem keepCore_tasks (b x : Stepping) : (keepCore b x).s.tasks = x.s.tasks := rfl

/-- **The engine's finish keeps each task's id, line, place and passed head**: it tells the attested heads, which write
no task, and makes a passed task done, which writes its state and its wait. -/
theorem KF.engineFinishPass {a x st : Stepping} (h : KF a x st) : KF a x (engineFinishPass st) := by
  unfold _root_.ProgressLine.Workflow.engineFinishPass
  dsimp only [Id.run, bind, pure]
  refine forIn_inv (fun p : Stepping × Nat => KF a x p.1) ?_ ?_
  · refine forIn_inv (KF a x) ?_ ?_
    · exact h
    · intro t _ b hb
      split
      · exact hb
      · refine forIn_inv (KF a x) hb ?_
        intro e _ c hc
        split
        · refine ⟨KS.keepCore (KS.tellInputHead hc.1), ?_⟩
          show (tellInputHead c _ _ _ _).s.tasks.map fk = _
          rw [tellInputHead_tasks]
          exact hc.2
        · exact hc
  · intro t _ p hp
    split
    · exact hp
    · split
      · exact hp
      · exact KF.put hp rfl rfl rfl
          (TaskOK.notPassed (KS.task hp.1 _) rfl rfl rfl (by dsimp only; decide) rfl (Or.inr (by dsimp only; decide)))
          rfl

theorem KF.engineFinishRounds {a x : Stepping} : ∀ {n : Nat} {st : Stepping}, KF a x st →
    KF a x (engineFinishRounds n st)
  | 0, _, h => h
  | n + 1, st, h => by
    unfold _root_.ProgressLine.Workflow.engineFinishRounds
    dsimp only
    split
    · exact KF.engineFinishPass h
    · exact KF.engineFinishRounds (KF.engineFinishPass h)

theorem KF.engineFinishAttested {a x st : Stepping} (h : KF a x st) : KF a x (engineFinishAttested st) :=
  KF.engineFinishRounds h

/-- **The engine's gate keeps each task's id, line, place and passed head**: it finishes and reads. -/
theorem KF.engineMergeAttested {a x : Stepping} {ti : Nat} (h : KS a x) :
    KF a x (engineMergeAttested x ti).2 := by
  have hfin : KF a x (_root_.ProgressLine.Workflow.engineFinishAttested x) := KF.engineFinishAttested ⟨h, rfl⟩
  unfold _root_.ProgressLine.Workflow.engineMergeAttested
  dsimp only [Id.run, bind, pure]
  split
  · exact ⟨h, rfl⟩
  · split
    · rename_i r hr
      refine forIn_inv (fun p : Option (Bool × Stepping) × Unit => ∀ q, p.1 = some q → KF a x q.2)
        (fun q hq => by cases hq) ?_ r hr
      intro u _ p hp
      split
      · intro q hq
        cases hq
        exact hfin
      · intro q hq
        cases hq
    · split
      · exact hfin
      · exact hfin

/-! ## The engine's move on -/

/-- Whether the head `engineMoveOn` records is the task's pull request's (`ReviewHandler.lean:357-359`). -/
def emHeadCond (row : Row) (u : Task) : Bool :=
  ((if decisionHeld row.decision = true then row.decision.head else row.commit) == "" && u.pullState != "")

/-- Whether `engineMoveOn` records the pass's head as the task's passed head (`ReviewHandler.lean:360-361`). -/
def emImplCond (u : Task) : Bool := (u.«at» == lastImplementation u || !implements u)

/-- Where `engineMoveOn` records the pass's head (`ReviewHandler.lean:356`). -/
def emRecordCond (x : Stepping) (u : Task) : Bool :=
  x.s.attests && isStepPlace u u.«at» && u.wait != WaitAttestation &&
    (u.«at» == lastImplementation u || isStepPlace u u.«at» && !isStepPlace u (u.«at» + 1))

/-- `engineMoveOn`'s move after the gate (`ReviewHandler.lean:369-374`). -/
def emTail (y : Stepping) (ti : Nat) : Option Stepping :=
  if (y.s.tasks.getD ti default).«at» + 1 > Int64.ofNat (y.s.tasks.getD ti default).line.length then
    pure (arrived { y with s.tasks := putTask y.s.tasks ti { y.s.tasks.getD ti default with
      state := doneState y.s (y.s.tasks.getD ti default), wait := "" } })
  else pure (engineEnter (arrived { y with s.tasks := putTask y.s.tasks ti { y.s.tasks.getD ti default with
      «at» := (y.s.tasks.getD ti default).«at» + 1, wait := "" } }) ti)

/-- `engineMoveOn`'s gate and move (`ReviewHandler.lean:452-462`), its task `t` as recorded, `u` as it stood: the
engine's gate answers a pair, so the move reads it and goes on. -/
def emGate (y : Stepping) (t u : Task) (ti : Nat) : Option Stepping :=
  if (y.s.attests && merges t && (isStepPlace u u.«at» && !isStepPlace u (u.«at» + 1)) &&
      decide (t.«at» < Int64.ofNat t.line.length)) = true then
    (if (!(engineMergeAttested y ti).1) = true then pure (engineWait (engineMergeAttested y ti).2 ti)
      else emTail (engineMergeAttested y ti).2 ti)
  else emTail y ti

/-- The task whose fields `TaskOK` reads are another's, its passed head the same or written where the other waits for no
attestation and stands at its last implementation or implements nothing, keeps `TaskOK`. -/
theorem TaskOK.headSet {a : State} {i : Nat} {u T : Task} (hF : SelfFrame a) (hT : TaskOK a i u)
    (hid : T.id = u.id) (hl : T.line = u.line) (hn : T.needs = u.needs) (hst : T.state = u.state)
    (hat : T.«at» = u.«at») (hw : T.wait = u.wait) (hj : T.joinedInputs = u.joinedInputs)
    (he : T.endedUnmerged = u.endedUnmerged)
    (hp : T.passedHead = u.passedHead ∨
      (u.wait ≠ WaitAttestation ∧ (u.«at» = lastImplementation u ∨ implements u = false))) : TaskOK a i T := by
  have hsh : shape T = shape u := by simp only [shape, hid, hn, hl, he]
  refine ⟨hsh.trans hT.1, hj ▸ hT.2.1, ?_⟩
  rcases hp with hp | ⟨hw', hc⟩
  · exact clause_congr hT.2.2 hl hid hst hat hw hp
  · rcases hc with hc | hc
    · intro himp
      have himp' : implements u = true := by rw [← implements_line hl]; exact himp
      have hpass : T.state = TaskPassed → Int64.ofNat T.line.length < T.«at» + 1 := by
        intro hs
        rw [hl, hat]
        exact (hT.2.2 himp').2 (hst ▸ hs)
      obtain ⟨hN, hA⟩ := TaskOK.lineOf hF hT
      refine ⟨fun k hk ha hB => absurd hB (not_behind_last (by rw [hl]; exact hN)
        (fun step hs ha => (hA step (hl ▸ hs) ha).1) (by rw [hat, lastImpl_line hl]; exact hc) (hw ▸ hw') hpass hk ha),
        hpass⟩
    · exact clause_nonImpl (by rw [implements_line hl]; exact hc)

/-- The task a move on makes passed or done, waiting for nothing, keeps the clause. -/
theorem TaskOK.doneW {a s' : State} {ti : Nat} {u : Task} (hF : SelfFrame a) (hT : TaskOK a ti u)
    (hm : implements u = true → AttAt a.attests u u.«at» → OwnAt a.evidence u u.«at»)
    (hgt : u.«at» + 1 > Int64.ofNat u.line.length) :
    TaskOK a ti { u with state := Workflow.doneState s' u, wait := "" } := by
  refine ⟨hT.1, hT.2.1, ?_⟩
  unfold Workflow.doneState
  split
  · intro himp
    have hN := (TaskOK.lineOf hF hT).1
    refine ⟨fun k hk ha _ => ?_, fun _ => hgt⟩
    rcases lt_of_end hN hk hgt with h1 | h1
    · exact (hT.2.2 himp).1 k hk ha (Or.inr (Or.inl h1))
    · rw [h1] at ha ⊢
      exact hm himp ha
  · exact clause_notPassed hT.2.2 rfl rfl rfl (by dsimp only; decide) rfl (Or.inr (by dsimp only; decide))

/-- The task a move on moves to its next place, waiting for nothing, keeps the clause. -/
theorem TaskOK.succW {a : State} {ti : Nat} {u : Task} (hF : SelfFrame a) (hT : TaskOK a ti u)
    (hm : implements u = true → AttAt a.attests u u.«at» → OwnAt a.evidence u u.«at»)
    (hle : ¬ (u.«at» + 1 > Int64.ofNat u.line.length)) :
    TaskOK a ti { u with «at» := u.«at» + 1, wait := "" } := by
  refine ⟨hT.1, hT.2.1, fun himp => ⟨fun k hk ha hB => ?_, fun hs => absurd ((hT.2.2 himp).2 hs) hle⟩⟩
  rcases hB with hB | hB | ⟨hB, -⟩
  · exact absurd ((hT.2.2 himp).2 hB) hle
  · rcases lt_succ_cases (show k + 1 < 2 ^ 63 by have : k < u.line.length := hk; have := (TaskOK.lineOf hF hT).1; omega)
      hB with h1 | h1
    · exact (hT.2.2 himp).1 k hk ha (Or.inr (Or.inl h1))
    · rw [h1] at ha ⊢
      exact hm himp ha
  · exact absurd hB (by dsimp only; decide)

theorem KS.emTail {a y : Stepping} {ti : Nat} (hF : SelfFrame a.s) (h : KS a y) (hm : MoveOK a y ti) :
    PassHead.Opt (KS a) (emTail y ti) := by
  unfold SelfCovStep.emTail
  split
  · exact PassHead.opt_pure (KS.arrived (KS.put h rfl rfl rfl (TaskOK.doneW hF (h.task ti) hm ‹_›)))
  · exact PassHead.opt_pure (KS.engineEnter (KS.arrived (KS.put h rfl rfl rfl (TaskOK.succW hF (h.task ti) hm ‹_›))))

theorem KS.emGate {a y : Stepping} {t u : Task} {ti : Nat} (hF : SelfFrame a.s) (h : KS a y) (hm : MoveOK a y ti)
    (hn : (isStepPlace u u.«at» && !isStepPlace u (u.«at» + 1)) = true → NoAttAfter a y ti) :
    PassHead.Opt (KS a) (emGate y t u ti) := by
  unfold SelfCovStep.emGate
  split
  · rename_i hg
    have hls : (isStepPlace u u.«at» && !isStepPlace u (u.«at» + 1)) = true := by
      simp only [Bool.and_eq_true] at hg ⊢
      exact hg.1.2
    have hg' : KF a y (engineMergeAttested y ti).2 := KF.engineMergeAttested h
    split
    · exact PassHead.opt_pure (KS.engineWait hg'.1 (MoveOK.of_fk hm hg'.2) ((hn hls).of_fk hg'.2))
    · exact KS.emTail hF hg'.1 (MoveOK.of_fk hm hg'.2)
  · exact KS.emTail hF h hm

/-- The engine's gate and move after it records the pass's head on the task at `ti` (any task `T` whose fields the
walk reads are the task's, its passed head the same or written where it waits for no attestation and stands at its
last implementation or implements nothing). -/
theorem KS.recordGate {a x : Stepping} {ti : Nat} {T : Task} (hF : SelfFrame a.s) (h : KS a x)
    (hm : MoveOK a x ti)
    (hnX : (isStepPlace (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» &&
      !isStepPlace (x.s.tasks.getD ti default) ((x.s.tasks.getD ti default).«at» + 1)) = true → NoAttAfter a x ti)
    (hid : T.id = (x.s.tasks.getD ti default).id) (hl : T.line = (x.s.tasks.getD ti default).line)
    (hn : T.needs = (x.s.tasks.getD ti default).needs) (hst : T.state = (x.s.tasks.getD ti default).state)
    (hat : T.«at» = (x.s.tasks.getD ti default).«at») (hw : T.wait = (x.s.tasks.getD ti default).wait)
    (hj : T.joinedInputs = (x.s.tasks.getD ti default).joinedInputs)
    (he : T.endedUnmerged = (x.s.tasks.getD ti default).endedUnmerged)
    (hp : T.passedHead = (x.s.tasks.getD ti default).passedHead ∨
      ((x.s.tasks.getD ti default).wait ≠ WaitAttestation ∧
        ((x.s.tasks.getD ti default).«at» = lastImplementation (x.s.tasks.getD ti default) ∨
          implements (x.s.tasks.getD ti default) = false))) :
    PassHead.Opt (KS a)
      (SelfCovStep.emGate { x with s.tasks := putTask x.s.tasks ti T } T (x.s.tasks.getD ti default) ti) := by
  have hT : TaskOK a.s ti T := TaskOK.headSet hF (h.task ti) hid hl hn hst hat hw hj he hp
  have hpT : implements (x.s.tasks.getD ti default) = true →
      AttAt a.s.attests (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» →
      T.passedHead = (x.s.tasks.getD ti default).passedHead := by
    intro himp ha
    rcases hp with hp | ⟨-, hp | hp⟩
    · exact hp
    · rw [hp] at ha
      exact absurd ha (not_att_lastImpl (KS.line hF h ti).1 (fun step hs hsa => ((KS.line hF h ti).2 step hs hsa).1))
    · rw [hp] at himp; exact absurd himp (by decide)
  refine KS.emGate hF (KS.put h rfl rfl rfl hT) (MoveOK.transfer_set hm hid hl hat hpT) fun hls => ?_
  by_cases hti : ti < x.s.tasks.length
  · have hg : ({ x with s.tasks := putTask x.s.tasks ti T } : Stepping).s.tasks.getD ti default = T := by
      show (x.s.tasks.set ti _).getD ti default = _
      rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hti, Option.getD_some]
    exact (hnX hls).transfer (by rw [hg]; exact hl) (by rw [hg]; exact hat)
  · have hg : ({ x with s.tasks := putTask x.s.tasks ti T } : Stepping).s.tasks.getD ti default =
        x.s.tasks.getD ti default := by
      show (x.s.tasks.set ti _).getD ti default = _
      rw [List.set_eq_of_length_le (by omega)]
    exact (hnX hls).transfer (by rw [hg]) (by rw [hg])

/-- **The engine's move on keeps the frame** where the task holds its own current pass at its place where its
attestation reads it there (`MoveOK`): each of its branches is a gate and move (`emGate`) on the task as it stood or as
its head was recorded (`KS.recordGate`). -/
theorem KS.engineMoveOn {a x : Stepping} {ti : Nat} {row : Row} (hF : SelfFrame a.s) (h : KS a x)
    (hm : MoveOK a x ti) : PassHead.Opt (KS a) (engineMoveOn x ti row) := by
  have hnX : (isStepPlace (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» &&
      !isStepPlace (x.s.tasks.getD ti default) ((x.s.tasks.getD ti default).«at» + 1)) = true → NoAttAfter a x ti :=
    fun hls => noAttAfter_of_last hF h hls
  unfold _root_.ProgressLine.Workflow.engineMoveOn
  dsimp only
  cases hc : emRecordCond x (x.s.tasks.getD ti default)
  · unfold emRecordCond at hc
    simp only [hc, Bool.false_eq_true, ↓reduceIte]
    exact KS.emGate (t := x.s.tasks.getD ti default) (u := x.s.tasks.getD ti default) hF h hm hnX
  · have hw : (x.s.tasks.getD ti default).wait ≠ WaitAttestation := by
      have hc' := hc
      unfold emRecordCond at hc'
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hc'
      exact hc'.1.2
    unfold emRecordCond at hc
    simp only [hc, ↓reduceIte]
    cases hh : emHeadCond row (x.s.tasks.getD ti default) <;> unfold emHeadCond at hh <;>
      simp only [hh, Bool.false_eq_true, ↓reduceIte] <;>
      cases hi : emImplCond (x.s.tasks.getD ti default) <;>
      (have hi' := hi; unfold emImplCond at hi') <;>
      simp only [hi', Bool.false_eq_true, ↓reduceIte]
    all_goals first
      | exact KS.recordGate hF h hm hnX rfl rfl rfl rfl rfl rfl rfl rfl (Or.inl rfl)
      | exact KS.recordGate hF h hm hnX rfl rfl rfl rfl rfl rfl rfl rfl
          (Or.inr ⟨hw, by simpa [emImplCond] using hi⟩)

/-! ## The engine's returns -/

/-- Two steppings of one walk hold each task's line: both keep the reference's shapes. -/
theorem KS.line_eq {a x z : Stepping} (hx : KS a x) (hz : KS a z) (i : Nat) :
    (z.s.tasks.getD i default).line = (x.s.tasks.getD i default).line := by
  have h : z.s.tasks.map shape = x.s.tasks.map shape := hz.shapes.trans hx.shapes.symm
  have hs : shape (z.s.tasks.getD i default) = shape (x.s.tasks.getD i default) := by
    have h' := congrArg (fun l => l[i]?) h
    simp only [List.getElem?_map] at h'
    simp only [List.getD_eq_getElem?_getD]
    rcases hz' : z.s.tasks[i]? with _ | u <;> rcases hx' : x.s.tasks[i]? with _ | v <;> simp_all
  exact (shape_eq hs).2.2

/-- A rejoin of an attester that implements nothing moves a task that implements nothing, or waits at its place. -/
theorem KS.engineRejoinAttester {a x : Stepping} {ti : Nat} (h : KS a x)
    (himp : implements (x.s.tasks.getD ti default) = false) : KS a (engineRejoinAttester x ti) := by
  unfold _root_.ProgressLine.Workflow.engineRejoinAttester
  dsimp only [Id.run, bind, pure]
  split
  · exact KS.engineWait h (MoveOK.nonImpl himp) (NoAttAfter.nonImpl himp)
  · rw [_root_.ProgressLine.Workflow.clearRejoinedRound_frame]
    exact KS.arrived (KS.engineTell (KS.put h rfl rfl rfl
      (TaskOK.nonImpl (KS.task h ti) rfl rfl himp)))

theorem KS.engineReturnAttested {a x : Stepping} {ti : Nat} {row : Row} (h : KS a x)
    (himp : implements (x.s.tasks.getD ti default) = false) : PassHead.Opt (KS a) (engineReturnAttested x ti row) := by
  unfold _root_.ProgressLine.Workflow.engineReturnAttested
  dsimp only
  split
  · exact PassHead.opt_failure_bind
  have hinit : KS a (if (onMain (x.s.tasks.getD ti default) && !implements (x.s.tasks.getD ti default)) = true
      then x else _root_.ProgressLine.Workflow.engineWait x ti) := by
    split
    · exact h
    · exact KS.engineWait h (MoveOK.nonImpl himp) (NoAttAfter.nonImpl himp)
  refine PassHead.opt_bind (J := KS a) (PassHead.opt_forIn _ _ _ (KS a) hinit fun id _ b hb =>
      PassHead.opt_pure (KS.keepCore (KS.tellInputHead hb))) fun y hy => ?_
  refine PassHead.opt_bind (J := KS a) (PassHead.opt_forIn _ _ _ (KS a) hy fun id _ b hb => ?_)
    fun z hz => ?_
  · repeat' (first
      | exact PassHead.opt_failure
      | exact PassHead.opt_failure_bind
      | with_reducible apply PassHead.opt_ite
      | with_reducible apply PassHead.opt_pure
      | split)
    all_goals (try dsimp only [ForInStep.value])
    all_goals first
      | exact hb
      | exact KS.engineEnter (KS.arrived (KS.put hb rfl rfl rfl
          (TaskOK.atLast (KS.task hb _) rfl rfl rfl rfl (lastImpl_line rfl).symm)))
  · split
    · exact PassHead.opt_pure (KS.engineRejoinAttester hz
        (by rw [implements_line (KS.line_eq h hz ti)]; exact himp))
    · exact PassHead.opt_pure hz

theorem KS.engineReturnWork {a x : Stepping} {ti : Nat} {row : Row} (hF : SelfFrame a.s) (h : KS a x)
    (hnp : (x.s.tasks.getD ti default).state ≠ TaskPassed) : PassHead.Opt (KS a) (engineReturnWork x ti row) := by
  unfold _root_.ProgressLine.Workflow.engineReturnWork
  dsimp only
  split
  · rename_i hc
    have himp : implements (x.s.tasks.getD ti default) = false := by
      simp only [Bool.and_eq_true, Bool.not_eq_true'] at hc
      exact hc.1.2
    exact KS.engineReturnAttested h himp
  · exact PassHead.opt_pure (KS.engineEnter (KS.arrived (KS.put h rfl rfl rfl
      (TaskOK.backTo (h.task ti) rfl rfl rfl rfl hnp rfl
        (returnPlace_le (KS.line hF h ti).1 (fun h0 => absurd h0 Int64.lt_irrefl))))))

/-- The engine's words on a failure that is main's write a told mark and a message, and no task or evidence. -/
theorem engineRejectionReturnsWork_frame {x : Stepping} {t : Task} {row : Row} {failed : List String} {other : Nat}
    (hF : SelfFrame x.s) : RP x (engineRejectionReturnsWork x t row failed other) := by
  unfold _root_.ProgressLine.Workflow.engineRejectionReturnsWork
  dsimp only [Id.run, bind, pure]
  repeat' split
  all_goals exact ⟨frame_congr hF rfl rfl rfl, rfl, rfl⟩

/-- **The engine's rejection keeps the frame**: it writes a told mark, a message, and at most one row of evidence, a
fail of an attester that implements nothing (`ReviewHandler.lean:367-398`). -/
theorem engineRejected_frame {x : Stepping} {t : Task} {row : Row} {other : Nat} (hF : SelfFrame x.s)
    (ht : t ∈ x.s.tasks) : RP x (engineRejectedAttestation x t row other) := by
  unfold _root_.ProgressLine.Workflow.engineRejectedAttestation
  dsimp only [Id.run, bind, pure]
  split
  · split
    · exact ⟨hF, rfl, rfl⟩
    · exact engineRejectionReturnsWork_frame hF
  rename_i hi
  have himp : implements t = false := by simpa using hi
  split
  · exact ⟨hF, rfl, rfl⟩
  split
  · split
    · rename_i r hr
      refine forIn_inv (fun p : Option (Bool × Stepping) × Unit => ∀ q, p.1 = some q → RP x q)
        (fun q hq => by cases hq) ?_ r hr
      intro id _ b hb
      split
      · intro q hq
        cases hq
        exact ⟨hF, rfl, rfl⟩
      · intro q hq
        have hq' : (none : Option (Bool × Stepping)) = some q := hq
        exact nomatch hq'
    · exact engineRejectionReturnsWork_frame hF
  split
  · exact ⟨hF, rfl, rfl⟩
  split
  · exact ⟨hF, rfl, rfl⟩
  obtain ⟨hRF, hRT, hRA⟩ := engineRejectionReturnsWork_frame (x := x) (t := t) (row := row)
    (failed := [(taskOf x.s.tasks ((attestedInputs x.s t t.«at»).headD "")).1.id]) (other := other) hF
  generalize engineRejectionReturnsWork x t row
    [(taskOf x.s.tasks ((attestedInputs x.s t t.«at»).headD "")).1.id] other = R at hRF hRT hRA ⊢
  obtain ⟨returns, Y⟩ := R
  dsimp only at hRF hRT hRA ⊢
  split
  · exact ⟨hRF, hRT, hRA⟩
  · refine ⟨frame_put hRF ?_, hRT, hRA⟩
    rw [hRT, hRA]
    exact rowOK_of_attester hF.nodup ht himp rfl

/-! ## The settle of a review round -/

/-- A round the engine judges (any outcome but open) is of a task whose round is open (`ReviewHandler.lean:158-160`). -/
theorem open_of_round {s : State} {t : Task} {row : Row} {at' : Core.Time}
    (h : (engineReviewRound s t row at').outcome ≠ .roundOpen) : reviewRoundOpen t = true := by
  cases hr : reviewRoundOpen t
  · exfalso
    apply h
    unfold engineReviewRound
    simp only [hr, Bool.not_false, ↓reduceIte, Id.run_pure]
    rfl
  · rfl

/-- A task whose round is open has not passed: a passed task stands in done for the engine (`enginePhaseAt`), and no
reviewer runs at a passed task (`engineReviewerRunsAt`). -/
theorem notPassed_of_open {t : Task} (h : reviewRoundOpen t = true) : t.state ≠ TaskPassed := by
  intro hp
  unfold reviewRoundOpen engineStanding enginePhaseAt engineReviewerRunsAt at h
  rw [hp] at h
  revert h
  rcases stepAt t t.«at» with ⟨step, ok⟩
  simp [TaskPassed, TaskHeldForChildren, TaskHeld, TaskAwaitingChildren, TaskVerifying, TaskDone, TaskRunning, Done,
    Reviewing]

/-- The freshness the engine's approval of the task at `ti` reads: where it implements and its attestation reads its
place, the evidence's own row of it there is no newer than its reviewer's run. -/
def RoundFreshAt (s : State) (ti : Nat) : Prop :=
  implements (s.tasks.getD ti default) = true →
    AttAt s.attests (s.tasks.getD ti default) (s.tasks.getD ti default).«at» →
    FreshAt s.evidence (s.tasks.getD ti default) (s.tasks.getD ti default).«at»
      (entryRun s.runs (s.tasks.getD ti default).id (rolePlace (s.tasks.getD ti default) Reviewer) Reviewer).1.entry

/-- **The engine's settle of a review round keeps the frame** (`engineSettleReview`), where its task stands in the
list and its round is fresh (`RoundFreshAt`): a rejection writes a told mark, a message and at most one fail of an
attester that implements nothing, then returns the work of a task that has not passed; an approval writes passes at
their inputs' passed heads, its task's own where it implements and its place is attested (`approve_own`), then moves
on (`KS.engineMoveOn`). -/
theorem engineSettleReview_frame {x : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (hF : SelfFrame x.s) (hti : ti < x.s.tasks.length) (hfr : RoundFreshAt x.s ti) :
    PassHead.Opt (fun y => SelfFrame y.s) (engineSettleReview x ti row before said answered) := by
  have ht : x.s.tasks.getD ti default ∈ x.s.tasks := getD_mem' hti
  have hR := KS.refl x hF
  unfold _root_.ProgressLine.Workflow.engineSettleReview
  dsimp only
  split
  · rename_i hrej
    have hnp : (x.s.tasks.getD ti default).state ≠ TaskPassed :=
      notPassed_of_open (open_of_round (by rw [beq_iff_eq.mp hrej]; decide))
    split
    · obtain ⟨hRF, hRT, hRA⟩ :=
        engineRejected_frame (row := row) (other := (engineReviewRound x.s (x.s.tasks.getD ti default) row x.«at»).other)
          hF ht
      generalize engineRejectedAttestation x (x.s.tasks.getD ti default) row
        (engineReviewRound x.s (x.s.tasks.getD ti default) row x.«at»).other = Rj at hRF hRT hRA ⊢
      obtain ⟨ready, Y⟩ := Rj
      dsimp only at hRF hRT hRA ⊢
      split
      · exact PassHead.opt_pure hRF
      · have hY := KS.refl Y hRF
        exact PassHead.opt_mono (KS.engineReturnWork hRF hY (by rw [hRT]; exact hnp)) fun z hz => KS.frame hRF hz
    · exact PassHead.opt_mono (KS.engineReturnWork hF hR hnp) fun z hz => KS.frame hF hz
  · split
    · obtain ⟨hAF, hAT, hAA⟩ := approve_frame (t := x.s.tasks.getD ti default) (row := row) hF
      have hApO := fun himp ha h1 => approve_own (row := row) hF ht himp ha (hfr himp ha) h1
      generalize approveAttestation x (x.s.tasks.getD ti default) row = Ap at hAF hAT hAA hApO ⊢
      obtain ⟨ready, Y⟩ := Ap
      dsimp only at hAF hAT hAA hApO ⊢
      split
      · exact PassHead.opt_pure hAF
      · rename_i hready
        have h1 : ready = true := by simpa using hready
        have hY := KS.refl Y hAF
        have hm : MoveOK Y Y ti := by
          intro himp ha
          rw [hAT] at himp ha ⊢
          rw [hAA] at ha
          exact hApO himp ha h1
        exact PassHead.opt_mono (KS.engineMoveOn hAF hY hm) fun z hz => KS.frame hAF hz
    · split
      · split
        · exact PassHead.opt_pure (KS.frame hF (KS.engineTellStuckMergeState hR))
        · exact PassHead.opt_pure (KS.frame hF (KS.engineStuckRound hR))
      · exact PassHead.opt_pure hF

end SelfCovStep

end Workflow

end ProgressLine
