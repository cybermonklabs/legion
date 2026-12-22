import Cores.Workflow.RejoinMono

/-!
# The finish of a pass leaves its state finished

The settle of the attestations repeats its pass, whose first part is the finish (`finishAttested`): rounds that make
done each passed task the finish reads ready (`FinishReady`), tell an input's head where a task calls for it, and ask
the ancestry reads it calls for. This module proves that the finish leaves its state *finished* (`Finished`): no passed
task read ready (`Stable`), every tell of an input's head that state calls for told (`TellsDone`), and every ancestry
read it calls for asked (`ReadsDone`: of each passed task that passed at a commit, as a task that passed at no commit has
no head of its own to read), so the rounds on a finished state change nothing (`rounds_finished`); and that a rejoin
keeps a state finished, and so does, while a task verifies, the hold of a passed task, or of one that runs and waits for
its attestation, waiting for that verifying (`waitVerifying`), since each only lowers what the readers read or leaves it
(`RejoinMono`). `SettleStill` builds the pass that moves no task on over these facts.
-/

namespace Workflow

namespace SettleStill

open SettleFrame SettleAttest RejoinMono

set_option linter.unusedSimpArgs false

/-! ## Loops whose every pass leaves a mark later passes keep -/

theorem forIn_after {α β : Type} (I : β → Prop) (Q : α → β → Prop) (f : α → β → Id (ForInStep β))
    (hstep : ∀ a b, I b → ∃ b', f a b = .yield b' ∧ I b' ∧ Q a b' ∧ ∀ c, Q c b → Q c b') :
    ∀ (L : List α) (init : β), I init →
      I (forIn L init f) ∧ (∀ a ∈ L, Q a (forIn L init f)) ∧ ∀ c, Q c init → Q c (forIn L init f)
  | [], _, h => ⟨h, fun _ h => by simp at h, fun _ h => h⟩
  | a :: L, init, h => by
    rw [List.forIn_cons]
    obtain ⟨b', hb, hI, hQ, hkeep⟩ := hstep a init h
    rw [hb]
    obtain ⟨h1, h2, h3⟩ := forIn_after I Q f hstep L b' hI
    refine ⟨h1, fun c hc => ?_, fun c hc => h3 c (hkeep c hc)⟩
    rcases List.mem_cons.mp hc with rfl | hc
    · exact h3 c hQ
    · exact h2 c hc

theorem foldl_after {α β : Type} (I : β → Prop) (Q : α → β → Prop) (f : β → α → β)
    (hstep : ∀ a b, I b → I (f b a) ∧ Q a (f b a) ∧ ∀ c, Q c b → Q c (f b a)) :
    ∀ (L : List α) (init : β), I init →
      I (L.foldl f init) ∧ (∀ a ∈ L, Q a (L.foldl f init)) ∧ ∀ c, Q c init → Q c (L.foldl f init)
  | [], _, h => ⟨h, fun _ h => by simp at h, fun _ h => h⟩
  | a :: L, init, h => by
    obtain ⟨hI, hQ, hkeep⟩ := hstep a init h
    obtain ⟨h1, h2, h3⟩ := foldl_after I Q f hstep L (f init a) hI
    refine ⟨h1, fun c hc => ?_, fun c hc => h3 c (hkeep c hc)⟩
    rcases List.mem_cons.mp hc with rfl | hc
    · exact h3 c hQ
    · exact h2 c hc

theorem foldl_fixed {α β : Type} (f : β → α → β) (b : β) :
    ∀ (L : List α), (∀ a ∈ L, f b a = b) → L.foldl f b = b
  | [], _ => rfl
  | a :: L, h => by
    show L.foldl f (f b a) = b
    rw [h a List.mem_cons_self]
    exact foldl_fixed f b L fun c hc => h c (List.mem_cons_of_mem _ hc)

/-! ## Tasks with some rejoined that implement nothing and are not done, or held -/

/-- `b` is `a` with some tasks rejoined, each implementing nothing and not done, or held waiting for a verifying, each
implementing nothing and holdable: passed, or running and waiting for its attestation (`waitVerifying`). -/
def RejoinI (a b : List Task) : Prop :=
  a.length = b.length ∧ ∀ i, b.getD i default = a.getD i default ∨
    (implements (a.getD i default) = false ∧ isDone (a.getD i default) = false ∧
      b.getD i default = Rejoined (a.getD i default)) ∨
    (implements (a.getD i default) = false ∧ holdable (a.getD i default) = true ∧
      b.getD i default = Waited (a.getD i default))

theorem RejoinI.le {a b : List Task} (h : RejoinI a b) : RejoinLe a b :=
  ⟨h.1, fun i => (h.2 i).imp id fun h => h.imp (fun h => h.2.2) fun h => h.2.2⟩

theorem RejoinI.refl (a : List Task) : RejoinI a a := ⟨rfl, fun _ => Or.inl rfl⟩

theorem rejoinI_of_eq {a b : List Task} (h : b = a) : RejoinI a b := h ▸ RejoinI.refl a

/-- An element of `b` that is not rejoined or held is `a`'s at its index. -/
theorem RejoinI.mem {a b : List Task} (h : RejoinI a b) {u : Task} (hu : u ∈ b) :
    ∃ i, i < a.length ∧ (u = a.getD i default ∨
      implements (a.getD i default) = false ∧ isDone (a.getD i default) = false ∧ u = Rejoined (a.getD i default) ∨
      implements (a.getD i default) = false ∧ holdable (a.getD i default) = true ∧
        u = Waited (a.getD i default)) := by
  obtain ⟨i, hi, hiu⟩ := List.getElem_of_mem hu
  have hb : b.getD i default = u := by simp [List.getD_eq_getElem?_getD, hi, hiu]
  refine ⟨i, by rw [h.1]; exact hi, ?_⟩
  rw [← hb]
  exact h.2 i

theorem getD_mem {l : List Task} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by
  simp [List.getD_eq_getElem?_getD, h]

theorem RejoinI.taskOf {a b : List Task} (h : RejoinI a b) (id : String) :
    (Workflow.taskOf b id).2 = (Workflow.taskOf a id).2 ∧
      ((Workflow.taskOf b id).1 = (Workflow.taskOf a id).1 ∨
        implements (Workflow.taskOf a id).1 = false ∧ isDone (Workflow.taskOf a id).1 = false ∧
          (Workflow.taskOf b id).1 = Rejoined (Workflow.taskOf a id).1 ∨
        implements (Workflow.taskOf a id).1 = false ∧ holdable (Workflow.taskOf a id).1 = true ∧
          (Workflow.taskOf b id).1 = Waited (Workflow.taskOf a id).1) := by
  unfold Workflow.taskOf
  rw [taskIndex_ids h.le.ids id]
  generalize taskIndex a id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · exact ⟨rfl, Or.inl rfl⟩
  · exact ⟨rfl, h.2 i⟩

/-- A held task reads its attestation as the task does: the hold changes only its wait. -/
theorem complete_waited (s : State) (t : Task) : AttestationComplete s (Waited t) ↔ AttestationComplete s t := Iff.rfl

/-- A held task is read ready as the task is: the hold changes only its wait, which the finish does not read. -/
theorem finishReady_waited (s : State) (t : Task) : FinishReady s (Waited t) ↔ FinishReady s t := Iff.rfl

/-- The hold writes the wait alone, so it keeps the task's state. -/
theorem held_state (t : Task) : (verifyingHeld t).state = t.state := by
  unfold verifyingHeld; split <;> rfl

/-- A verifying task is not holdable: the hold leaves it as it was. -/
theorem held_verifying {t : Task} (h : t.state = TaskVerifying) : verifyingHeld t = t := by
  have h1 : (TaskVerifying == TaskPassed) = false := by decide
  have h2 : (TaskVerifying == TaskRunning) = false := by decide
  have hnh : holdable t = false := by
    unfold holdable
    rw [h, h1, h2]
    simp
  unfold verifyingHeld
  rw [if_neg (by rw [hnh]; exact Bool.false_ne_true)]

/-- The hold writes the tasks alone: every other field of the stepping stays. -/
theorem held_rec (st : Stepping) (ti : Nat) :
    waitVerifying st ti = { st with s.tasks := (waitVerifying st ti).s.tasks } := by
  rcases waitVerifying_cases st ti with h | ⟨-, h⟩ <;> rw [h]

/-- The hold leaves every task but the one at its index. -/
theorem held_getD_ne (st : Stepping) (ti j : Nat) (hj : j ≠ ti) :
    (waitVerifying st ti).s.tasks.getD j default = st.s.tasks.getD j default := by
  rcases waitVerifying_getD st ti j with h | ⟨h, -⟩
  · exact h
  · exact absurd h hj

/-! ## A state whose passed tasks are none of them read ready -/

/-- No passed task of `s` is read ready by the finish (`FinishReady`): a round makes none done. -/
def Stable (s : State) : Prop := ∀ T ∈ s.tasks, T.state = TaskPassed → ¬ FinishReady s T

theorem roundOf_stable {s : State} (h : Stable s) : SettleAttest.roundOf s s.tasks = s.tasks := by
  unfold SettleAttest.roundOf
  have hs : ({ s with tasks := s.tasks } : State) = s := rfl
  rw [hs]
  conv => rhs; rw [← List.map_id s.tasks]
  apply List.map_congr_left
  intro T hT
  unfold finished
  rw [if_neg]
  · rfl
  · exact fun ⟨hp, hc⟩ => h T hT hp hc

theorem stable_of_roundOf {s : State} (h : SettleAttest.roundOf s s.tasks = s.tasks) : Stable s := by
  intro T hT hp hc
  unfold SettleAttest.roundOf at h
  have hs : ({ s with tasks := s.tasks } : State) = s := rfl
  rw [hs] at h
  have hfix : finished s T = T := by
    obtain ⟨i, hi, hiT⟩ := List.getElem_of_mem hT
    have := congrArg (fun l => l[i]?) h
    simp only [List.getElem?_map, List.getElem?_eq_getElem hi, hiT, Option.map_some] at this
    exact Option.some.inj this
  unfold finished at hfix
  rw [if_pos ⟨hp, hc⟩] at hfix
  have := congrArg Task.state hfix
  simp only at this
  rw [hp] at this
  exact absurd this (by decide)

/-- A rejoin or a hold keeps a state stable. -/
theorem stable_rej {sa sb : State} (h : Rej sa sb) (hs : Stable sa) : Stable sb := by
  intro T hT hp hc
  obtain ⟨i, hi, hiT⟩ := List.getElem_of_mem hT
  have hb : sb.tasks.getD i default = T := by simp [List.getD_eq_getElem?_getD, hi, hiT]
  have hil : i < sa.tasks.length := by rw [h.tasks.1]; exact hi
  rcases h.tasks.2 i with he | he | he
  · rw [hb] at he
    exact hs T (by rw [he]; exact getD_mem hil) hp (finishReady_rej h T hc)
  · rw [hb] at he
    rw [he] at hp
    exact absurd (show TaskRunning = TaskPassed from hp) (by decide)
  · rw [hb] at he
    subst he
    exact hs _ (getD_mem hil) hp ((finishReady_waited _ _).mp (finishReady_rej h _ hc))

/-- Two states whose tasks, evidence and plan agree read every task's attestation alike. -/
theorem complete_congr {sa sb : State} (ht : sb.tasks = sa.tasks) (he : sb.evidence = sa.evidence)
    (ha : sb.attests = sa.attests) (t : Task) : AttestationComplete sb t ↔ AttestationComplete sa t :=
  ⟨complete_rej ⟨rejoinI_of_eq ht |>.le, ha, he⟩ t,
   complete_rej ⟨rejoinI_of_eq ht.symm |>.le, ha.symm, he.symm⟩ t⟩

/-- Two states whose tasks, evidence and plan agree read every task ready alike. -/
theorem finishReady_congr {sa sb : State} (ht : sb.tasks = sa.tasks) (he : sb.evidence = sa.evidence)
    (ha : sb.attests = sa.attests) (t : Task) : FinishReady sb t ↔ FinishReady sa t :=
  ⟨finishReady_rej ⟨rejoinI_of_eq ht |>.le, ha, he⟩ t,
   finishReady_rej ⟨rejoinI_of_eq ht.symm |>.le, ha.symm, he.symm⟩ t⟩

theorem stable_congr {sa sb : State} (ht : sb.tasks = sa.tasks) (he : sb.evidence = sa.evidence)
    (ha : sb.attests = sa.attests) (h : Stable sa) : Stable sb :=
  stable_rej ⟨rejoinI_of_eq ht |>.le, ha, he⟩ h

theorem gateOpen_congr {sa sb : State} (ht : sb.tasks = sa.tasks) (he : sb.evidence = sa.evidence)
    (ha : sb.attests = sa.attests) (t : Task) : GateOpen sb t ↔ GateOpen sa t :=
  ⟨gateOpen_rej ⟨rejoinI_of_eq ht |>.le, ha, he⟩ t,
   gateOpen_rej ⟨rejoinI_of_eq ht.symm |>.le, ha.symm, he.symm⟩ t⟩

/-! ## What a tell and a read write -/

/-- `b` is `a` but for more told messages, its last effect id and more effects. -/
def Told3 (a b : Stepping) : Prop :=
  b.s = { a.s with told := b.s.told, lastEffect := b.s.lastEffect } ∧ (∀ T ∈ a.s.told, T ∈ b.s.told) ∧
    ∃ l, b.effects = a.effects ++ l

theorem Told3.refl (a : Stepping) : Told3 a a := ⟨rfl, fun _ h => h, [], by simp⟩

theorem Told3.trans {a b c : Stepping} (h1 : Told3 a b) (h2 : Told3 b c) : Told3 a c := by
  obtain ⟨s1, t1, l1, e1⟩ := h1
  obtain ⟨s2, t2, l2, e2⟩ := h2
  refine ⟨?_, fun T h => t2 T (t1 T h), l1 ++ l2, by rw [e2, e1, List.append_assoc]⟩
  rw [s2, s1]

theorem Told3.tasks {a b : Stepping} (h : Told3 a b) : b.s.tasks = a.s.tasks := by rw [h.1]
theorem Told3.runs {a b : Stepping} (h : Told3 a b) : b.s.runs = a.s.runs := by rw [h.1]
theorem Told3.evidence {a b : Stepping} (h : Told3 a b) : b.s.evidence = a.s.evidence := by rw [h.1]
theorem Told3.attests {a b : Stepping} (h : Told3 a b) : b.s.attests = a.s.attests := by rw [h.1]
theorem Told3.issue {a b : Stepping} (h : Told3 a b) : b.s.issue = a.s.issue := by rw [h.1]
theorem Told3.generation {a b : Stepping} (h : Told3 a b) : b.s.generation = a.s.generation := by rw [h.1]

theorem told3_emit (a : Stepping) (e : Effect) : Told3 a (emit a e).2 :=
  ⟨rfl, fun _ h => h, [_], rfl⟩

theorem told3_queue (st : Stepping) (s : State) (t : Task) : Told3 st (queueAttestationRead st s t) := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first
    | exact Told3.refl _
    | exact told3_emit _ _

theorem told3_queueIf (st : Stepping) (s : State) (t : Task) : Told3 st (queueIf st s t) := by
  unfold queueIf
  split
  · exact Told3.refl _
  · exact told3_queue st s t

/-! ## The tells -/

/-- The place whose run's worker hears an input's head, for the waiting task `t`. -/
def tellPlace (t : Task) : Int64 :=
  if (t.state == TaskPassed || t.wait == WaitAttestation) = true then lastImplementation t else t.«at»

/-- The told record of an input's head for the waiting task `id`. -/
def toldOf (s : State) (id input source verdict head : String) : Told :=
  { kind := ToldInputHead, key := s!"{s.issue}:{s.generation}:{id}:{input}:{source}:{verdict}:{head}" }

/-- The waiting task `t` hears input heads: it implements, stands at a place, runs or passed, and a run of its place
was given. -/
def Hears (runs : List Run) (t : Task) : Prop :=
  (!implements t || t.«at» == 0 || !(t.state == TaskRunning || t.state == TaskPassed)) = false ∧
    (inputHeadRecipient runs t (tellPlace t)).2 = true

/-- `told` holds every tell of the input `input`'s head that `s` calls for. -/
def TellsIn (s : State) (told : List Told) (input source verdict head : String) : Prop :=
  ∀ id ∈ tasksWaitingOn s.tasks input, Hears s.runs (Workflow.taskOf s.tasks id).1 →
    toldOf s id input source verdict head ∈ told

theorem TellsIn.congr {s s' : State} {told told' : List Told} {input source verdict head : String}
    (h : TellsIn s told input source verdict head) (ht : s'.tasks = s.tasks) (hr : s'.runs = s.runs)
    (hi : s'.issue = s.issue) (hg : s'.generation = s.generation) (hT : ∀ T ∈ told, T ∈ told') :
    TellsIn s' told' input source verdict head := by
  intro id hid hh
  rw [ht] at hid
  rw [ht, hr] at hh
  have := h id hid hh
  unfold toldOf at this ⊢
  rw [hi, hg]
  exact hT _ this

/-- Where every tell is told already, `tellInputHead` changes nothing. -/
theorem tell_noop (z : Stepping) (input source verdict head : String)
    (h : TellsIn z.s z.s.told input source verdict head) : tellInputHead z input source verdict head = z := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant_mem _ z _ (fun st => st = z) rfl ?_
  intro id hid st hst
  subst hst
  have hA := h id hid
  unfold Hears tellPlace at hA
  unfold toldOf at hA
  revert hA
  generalize Workflow.taskOf st.s.tasks id = p
  obtain ⟨t, b⟩ := p
  intro hA
  dsimp only at hA ⊢
  split
  · rfl
  · rename_i hc
    have hc1 : (!implements t || t.«at» == 0 || !(t.state == TaskRunning || t.state == TaskPassed)) = false := by
      simpa using hc
    split
    · rename_i hc2
      rw [if_pos hc2] at hA
      split
      · rfl
      · rename_i hok
        have hm := hA ⟨hc1, by simpa using hok⟩
        rw [if_pos (by simpa using hm)]
        rfl
    · rename_i hc2
      rw [if_neg hc2] at hA
      split
      · rfl
      · rename_i hok
        have hm := hA ⟨hc1, by simpa using hok⟩
        rw [if_pos (by simpa using hm)]
        rfl

/-! ## The reads -/

/-- The ancestry read of `t`'s head on `s`, naming the entry of its run at its place. -/
def readOf (s : State) (t : Task) : ReadInputs :=
  { task := t.id, attempt := t.joinAttempt, position := t.«at», entry := (latestRunAt s.runs t.id t.«at»).1.entry }

/-- The read of `t`'s head on `s` is asked in `effects` where it is due: its needs done, no read of its own head
standing for the inputs it needs now (`readStands`, main's `ReadStands`), a run of it at its place. -/
def ReadAsked (effects : List Effect) (s : State) (t : Task) : Prop :=
  inputsDone s.tasks t = true → readStands s t = false → (latestRunAt s.runs t.id t.«at»).2 = true →
    effects.any (fun e => e.kind == EffectReadInputs && e.inputs == readOf s t) = true

theorem queue_noop {st : Stepping} {s : State} {t : Task} (h : ReadAsked st.effects s t) :
    queueAttestationRead st s t = st := by
  unfold queueAttestationRead
  by_cases h1 : (!inputsDone s.tasks t || readStands s t) = true
  · rw [if_pos h1]
  · rw [if_neg h1]
    have hd : inputsDone s.tasks t = true := by
      cases hh : inputsDone s.tasks t <;> simp_all
    have ho : readStands s t = false := by
      cases hh : readStands s t <;> simp_all
    dsimp only
    by_cases h2 : (latestRunAt s.runs t.id t.«at»).2 = true
    · have ha := h hd ho h2
      unfold readOf at ha
      generalize latestRunAt s.runs t.id t.«at» = p at h2 ha ⊢
      obtain ⟨run, ok⟩ := p
      dsimp only at h2 ha ⊢
      subst h2
      simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, ha]
    · generalize latestRunAt s.runs t.id t.«at» = p at h2 ⊢
      obtain ⟨run, ok⟩ := p
      dsimp only at h2 ⊢
      have : ok = false := by simpa using h2
      subst this
      rfl

theorem queue_asks (st : Stepping) (s : State) (t : Task) : ReadAsked (queueAttestationRead st s t).effects s t := by
  intro hd ho hr
  unfold queueAttestationRead
  rw [if_neg (by simp [hd, ho])]
  unfold readOf
  generalize latestRunAt s.runs t.id t.«at» = p at hr ⊢
  obtain ⟨run, ok⟩ := p
  dsimp only at hr ⊢
  subst hr
  simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  split
  · assumption
  · simp [emit]

/-- The read the finish asks of a passed task (`queueIf`): none where it passed at no commit. -/
theorem queueIf_noop {st : Stepping} {s : State} {t : Task} (h : t.passedHead ≠ "" → ReadAsked st.effects s t) :
    queueIf st s t = st := by
  unfold queueIf
  split
  · rfl
  · rename_i hne
    exact queue_noop (h fun he => hne (by simp [he]))

theorem queueIf_asks (st : Stepping) (s : State) (t : Task) (hne : t.passedHead ≠ "") :
    ReadAsked (queueIf st s t).effects s t := by
  unfold queueIf
  rw [if_neg (by simpa using hne)]
  exact queue_asks st s t

/-- A read stands on states that agree on their tasks and evidence. -/
theorem readStands_congr {s s' : State} {t : Task} (ht : s'.tasks = s.tasks) (he : s'.evidence = s.evidence) :
    readStands s' t = readStands s t := by
  unfold readStands readInputs neededAttestationHeads
  rw [ht, he]

theorem ReadAsked.mono {e e' : List Effect} {s s' : State} {t : Task} (h : ReadAsked e s t) (he : ∃ l, e' = e ++ l)
    (hr : s'.runs = s.runs) (hd : inputsDone s'.tasks t = true → inputsDone s.tasks t = true)
    (hs : inputsDone s'.tasks t = true → readStands s' t = false → readStands s t = false) : ReadAsked e' s' t := by
  intro h1 h2 h3
  rw [hr] at h3
  have := h (hd h1) (hs h1 h2) h3
  obtain ⟨l, rfl⟩ := he
  unfold readOf
  rw [hr]
  unfold readOf at this
  simp only [List.any_append, this, Bool.true_or]

/-! ## A finished state -/

/-- Every tell of an input's head that `c` calls for is told. -/
def TellsDone (c : Stepping) : Prop :=
  ∀ t ∈ c.s.tasks, implements t = true → stepsPassed t = true → ∀ a ∈ c.s.evidence,
    a.task = t.id → a.sourceHead = t.passedHead → a.verdict = VerdictPass →
      TellsIn c.s c.s.told t.id t.passedHead "passed" a.readHead

/-- Every ancestry read of a passed task that `c` calls for is asked: of each passed task that passed at a commit. -/
def ReadsDone (c : Stepping) : Prop :=
  ∀ t ∈ c.s.tasks, t.state = TaskPassed → t.passedHead ≠ "" → ReadAsked c.effects c.s t

/-- `c` is finished: a round on it makes no task done, tells nothing and reads nothing. -/
def Finished (c : Stepping) : Prop := Stable c.s ∧ TellsDone c ∧ ReadsDone c

theorem roundTells_finished {c : Stepping} (h : TellsDone c) : roundTells c = c := by
  unfold roundTells
  apply foldl_fixed
  intro t ht
  split
  · rfl
  · rename_i hc
    have hi : implements t = true := by cases hh : implements t <;> simp_all
    have hp : stepsPassed t = true := by cases hh : stepsPassed t <;> simp_all
    apply foldl_fixed
    intro a ha
    split
    · rename_i hm
      simp only [Bool.and_eq_true, beq_iff_eq] at hm
      exact tell_noop c _ _ _ _ (h t ht hi hp a ha hm.1.1 hm.1.2 hm.2)
    · rfl

theorem roundReads_finished {c : Stepping} (h : ReadsDone c) : roundReads c.s c = c := by
  unfold roundReads
  apply foldl_fixed
  intro t ht
  split
  · rfl
  · rename_i hc
    have hp : t.state = TaskPassed := by simpa using hc
    exact queueIf_noop (h t ht hp)

/-- **The rounds on a finished state change nothing.** -/
theorem rounds_finished {c : Stepping} (h : Finished c) (m : Nat) : roundsWritten (m + 1) c = c := by
  have hr := roundOf_stable h.1
  unfold roundsWritten
  rw [hr, if_pos rfl]
  unfold roundWritten
  rw [roundTells_finished h.2.1, roundReads_finished h.2.2, hr]

theorem finish_finished {c : Stepping} (h : Finished c) : finishAttested c = c := by
  rw [finishAttested_eq]
  exact rounds_finished h _

/-! ## Effects only grow -/

/-- `b` holds `a`'s effects and more after them. -/
def Ext (a b : Stepping) : Prop := ∃ l, b.effects = a.effects ++ l

theorem Ext.refl (a : Stepping) : Ext a a := ⟨[], by simp⟩

theorem Ext.trans {a b c : Stepping} (h1 : Ext a b) (h2 : Ext b c) : Ext a c := by
  obtain ⟨l1, e1⟩ := h1
  obtain ⟨l2, e2⟩ := h2
  exact ⟨l1 ++ l2, by rw [e2, e1, List.append_assoc]⟩

theorem Ext.le {a b : Stepping} (h : Ext a b) : a.effects.length ≤ b.effects.length := by
  obtain ⟨l, e⟩ := h
  rw [e, List.length_append]
  omega

/-! ## The rounds' count of done tasks -/

theorem doneCount_cons (t : Task) (ts : List Task) :
    doneCount (t :: ts) = (if t.state == TaskDone then 1 else 0) + doneCount ts := by
  unfold doneCount
  rw [List.filter_cons]
  split <;> simp [*] <;> omega

/-- A map that makes some tasks done that were not, and leaves the others, raises the count of done tasks by as many,
and leaves the list as it was where the count stays. -/
theorem doneCount_map (f : Task → Task) (hf : ∀ T, f T = T ∨ T.state ≠ TaskDone ∧ (f T).state = TaskDone) :
    ∀ ts : List Task, doneCount ts ≤ doneCount (ts.map f) ∧ (doneCount (ts.map f) = doneCount ts → ts.map f = ts)
  | [] => ⟨by simp [doneCount], fun _ => rfl⟩
  | t :: ts => by
    obtain ⟨ih1, ih2⟩ := doneCount_map f hf ts
    rw [List.map_cons, doneCount_cons, doneCount_cons]
    rcases hf t with h | ⟨hn, hd⟩
    · rw [h]
      refine ⟨by omega, fun he => ?_⟩
      rw [ih2 (by omega)]
    · have h1 : (if (f t).state == TaskDone then 1 else 0) = 1 := by simp [hd]
      have h2 : (if t.state == TaskDone then 1 else 0) = 0 := by simp [hn]
      rw [h1, h2]
      exact ⟨by omega, fun he => by omega⟩

theorem finished_cases (s : State) (T : Task) :
    finished s T = T ∨ T.state ≠ TaskDone ∧ (finished s T).state = TaskDone := by
  unfold finished
  split
  · rename_i h
    refine Or.inr ⟨?_, rfl⟩
    rw [h.1]
    decide
  · exact Or.inl rfl

theorem roundOf_count (s : State) (ts : List Task) :
    doneCount ts ≤ doneCount (SettleAttest.roundOf s ts) ∧
      (doneCount (SettleAttest.roundOf s ts) = doneCount ts → SettleAttest.roundOf s ts = ts) :=
  doneCount_map _ (finished_cases _) ts

theorem roundWritten_tasks (X : Stepping) : (roundWritten X).s.tasks = SettleAttest.roundOf X.s X.s.tasks := rfl

/-! ## The pass's steppings -/

theorem settleAt_zero (st : Stepping) : settleAt st 0 = finishAttested st := by
  unfold settleAt
  simp

theorem ext_settleAt_succ (st : Stepping) {k : Nat} (hk : k < (finishAttested st).s.tasks.length) :
    Ext (settleAt st k) (settleAt st (k + 1)) := by
  rw [settleAt_succ st hk]
  exact settleBody_grows _ _ _ _ (settleBody_yield _ _ _)

theorem ext_settleAt (st : Stepping) {i j : Nat} (hij : i ≤ j) (hj : j ≤ (finishAttested st).s.tasks.length) :
    Ext (settleAt st i) (settleAt st j) := by
  induction j with
  | zero =>
    rw [Nat.le_zero.mp hij]
    exact Ext.refl _
  | succ j ih =>
    rcases Nat.lt_or_eq_of_le hij with h | h
    · exact (ih (by omega) (by omega)).trans (ext_settleAt_succ st (by omega))
    · rw [h]; exact Ext.refl _

theorem waitAttestation_waiting (X : Stepping) (k : Nat) (hw : (X.s.tasks.getD k default).wait = WaitAttestation) :
    waitAttestation X k = X := by
  unfold waitAttestation
  simp only [hw, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte]

/-! ## What the rounds tell and read -/

theorem told_emit_tell (b : Stepping) (T : Told) (e : Effect) :
    (emit { b with s.told := putTold b.s.told T } e).2.s.told = putTold b.s.told T := rfl

theorem told3_tellStep (b : Stepping) (T : Told) (e : Effect) :
    Told3 b (emit { b with s.told := putTold b.s.told T } e).2 :=
  ⟨rfl, fun _ h => mem_putTold_of_mem h, [_], rfl⟩

/-- `tellInputHead` tells every tell it calls for, and keeps the rest. -/
theorem tell_marks (st : Stepping) (input source verdict head : String) :
    Told3 st (tellInputHead st input source verdict head) ∧
      TellsIn st.s (tellInputHead st input source verdict head).s.told input source verdict head := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine (fun H => ⟨H.1, fun id hid hh => H.2.1 id hid hh⟩) (forIn_after (fun b => Told3 st b)
    (fun id b => Hears st.s.runs (Workflow.taskOf st.s.tasks id).1 → toldOf st.s id input source verdict head ∈ b.s.told)
    _ ?step (tasksWaitingOn st.s.tasks input) st (Told3.refl st))
  case step =>
    intro id b hb
    try dsimp only
    rw [show Workflow.taskOf b.s.tasks id = Workflow.taskOf st.s.tasks id by rw [hb.tasks]]
    unfold Hears tellPlace
    generalize Workflow.taskOf st.s.tasks id = p
    obtain ⟨t, x⟩ := p
    try dsimp only
    have hK : ∀ T : List Told, toldOf b.s id input source verdict head ∈ T →
        toldOf st.s id input source verdict head ∈ T := by
      intro T h
      unfold toldOf at h ⊢
      rw [hb.issue, hb.generation] at h
      exact h
    split
    · rename_i hc
      exact ⟨b, rfl, hb, fun hh => by rw [hh.1] at hc; exact absurd hc (by decide), fun c hc => hc⟩
    · split
      all_goals
        split
        · rename_i hok
          refine ⟨b, rfl, hb, fun hh => ?_, fun c hc => hc⟩
          rw [hb.runs, hh.2] at hok
          exact absurd hok (by decide)
        · split
          · rename_i hm
            exact ⟨b, rfl, hb, fun _ => hK _ (by unfold toldOf; simpa using hm), fun c hc => hc⟩
          · refine ⟨_, rfl, hb.trans (told3_tellStep _ _ _), fun _ => hK _ ?_, fun c hc hh => ?_⟩
            · rw [told_emit_tell]
              unfold toldOf
              exact mem_put_self _ _ _
            · rw [told_emit_tell]
              exact mem_putTold_of_mem (hc hh)

/-- The tells of a round from `X` tell every tell `X` calls for. -/
theorem roundTells_marks (X : Stepping) :
    Told3 X (roundTells X) ∧ ∀ t ∈ X.s.tasks, implements t = true → stepsPassed t = true → ∀ a ∈ X.s.evidence,
      a.task = t.id → a.sourceHead = t.passedHead → a.verdict = VerdictPass →
        TellsIn X.s (roundTells X).s.told t.id t.passedHead "passed" a.readHead := by
  unfold roundTells
  refine (fun H => ⟨H.1, H.2.1⟩) (foldl_after (fun b => Told3 X b)
    (fun t b => implements t = true → stepsPassed t = true → ∀ a ∈ X.s.evidence,
      a.task = t.id → a.sourceHead = t.passedHead → a.verdict = VerdictPass →
        TellsIn X.s b.s.told t.id t.passedHead "passed" a.readHead) _ ?step X.s.tasks X (Told3.refl X))
  case step =>
    intro t b hb
    split
    · rename_i hc
      refine ⟨hb, fun hi hp => ?_, fun _ h => h⟩
      simp [hi, hp] at hc
    · refine (fun G => ⟨hb.trans G.1, fun _ _ a ha h1 h2 h3 => G.2.1 a ha h1 h2 h3,
        fun c hc hi hp a ha h1 h2 h3 => TellsIn.congr (hc hi hp a ha h1 h2 h3) rfl rfl rfl rfl G.1.2.1⟩)
        (foldl_after (fun b' => Told3 b b')
        (fun a b' => a.task = t.id → a.sourceHead = t.passedHead → a.verdict = VerdictPass →
          TellsIn X.s b'.s.told t.id t.passedHead "passed" a.readHead) _ ?inner X.s.evidence b (Told3.refl b))
      case inner =>
        intro a b' hb'
        split
        · obtain ⟨hT, hTi⟩ := tell_marks b' t.id t.passedHead "passed" a.readHead
          have hbb : Told3 X b' := hb.trans hb'
          refine ⟨hb'.trans hT, fun _ _ _ => ?_, fun c hc h1 h2 h3 =>
            TellsIn.congr (hc h1 h2 h3) rfl rfl rfl rfl hT.2.1⟩
          exact TellsIn.congr hTi hbb.tasks.symm hbb.runs.symm hbb.issue.symm hbb.generation.symm (fun _ h => h)
        · rename_i hm
          refine ⟨hb', fun h1 h2 h3 => absurd (by simp [h1, h2, h3]) hm, fun _ h => h⟩

/-- The reads of a round on `s` ask every read `s` calls for. -/
theorem roundReads_marks (s : State) (Y : Stepping) :
    Told3 Y (roundReads s Y) ∧ ∀ t ∈ s.tasks, t.state = TaskPassed → t.passedHead ≠ "" →
      ReadAsked (roundReads s Y).effects s t := by
  unfold roundReads
  refine (fun H => ⟨H.1, H.2.1⟩) (foldl_after (fun b => Told3 Y b)
    (fun t b => t.state = TaskPassed → t.passedHead ≠ "" → ReadAsked b.effects s t) _ ?step s.tasks Y (Told3.refl Y))
  case step =>
    intro t b hb
    split
    · rename_i hc
      exact ⟨hb, fun hp => absurd hp (by simpa using hc), fun _ h => h⟩
    · have hq := told3_queueIf b s t
      exact ⟨hb.trans hq, fun _ hne => queueIf_asks b s t hne, fun c hc hp hne =>
        (hc hp hne).mono hq.2.2 rfl id (fun _ h => h)⟩

/-- Where `b` is `a` but for told messages and effects, `b` is finished where `a` is. -/
theorem finished_told3 {a b : Stepping} (h : Finished a) (h3 : Told3 a b) : Finished b := by
  refine ⟨stable_congr h3.tasks h3.evidence h3.attests h.1, fun t ht hi hp x hx h1 h2 h4 => ?_,
    fun t ht hp hne => ?_⟩
  · rw [h3.tasks] at ht
    rw [h3.evidence] at hx
    exact TellsIn.congr (h.2.1 t ht hi hp x hx h1 h2 h4) h3.tasks h3.runs h3.issue h3.generation h3.2.1
  · rw [h3.tasks] at ht
    exact (h.2.2 t ht hp hne).mono h3.2.2 h3.runs (by rw [h3.tasks]; exact id)
      (fun _ h => by rw [← readStands_congr h3.tasks h3.evidence]; exact h)

/-- A round that makes no task done leaves a finished state. -/
theorem finished_roundWritten (X : Stepping) (hX : SettleAttest.roundOf X.s X.s.tasks = X.s.tasks) :
    Finished (roundWritten X) := by
  obtain ⟨hM, hT⟩ := roundTells_marks X
  obtain ⟨hP, hR⟩ := roundReads_marks X.s (roundTells X)
  have hXP : Told3 X (roundReads X.s (roundTells X)) := hM.trans hP
  have hW : roundWritten X = roundReads X.s (roundTells X) := by
    unfold roundWritten
    rw [hX, ← hXP.tasks]
  rw [hW]
  refine ⟨stable_congr hXP.tasks hXP.evidence hXP.attests (stable_of_roundOf hX),
    fun t ht hi hp a ha h1 h2 h4 => ?_, fun t ht hp hne => ?_⟩
  · rw [hXP.tasks] at ht
    rw [hXP.evidence] at ha
    exact TellsIn.congr (hT t ht hi hp a ha h1 h2 h4) hXP.tasks hXP.runs hXP.issue hXP.generation hP.2.1
  · rw [hXP.tasks] at ht
    exact (hR t ht hp hne).mono ⟨[], by simp⟩ hXP.runs (by rw [hXP.tasks]; exact id)
      (fun _ h => by rw [← readStands_congr hXP.tasks hXP.evidence]; exact h)

theorem doneCount_le (ts : List Task) : doneCount ts ≤ ts.length := List.length_filter_le _ _

theorem roundOf_length (s : State) (ts : List Task) : (SettleAttest.roundOf s ts).length = ts.length := by
  unfold SettleAttest.roundOf
  simp

/-- **The rounds leave a finished state** where they have fuel for every task not yet done. -/
theorem finished_rounds : ∀ (n : Nat) (X : Stepping), X.s.tasks.length ≤ n + doneCount X.s.tasks →
    Finished (roundsWritten (n + 1) X)
  | n, X, h => by
    unfold roundsWritten
    split
    · rename_i hc
      exact finished_roundWritten X ((roundOf_count X.s X.s.tasks).2 hc)
    · rename_i hc
      have hge := (roundOf_count X.s X.s.tasks).1
      have hle := doneCount_le (SettleAttest.roundOf X.s X.s.tasks)
      rw [roundOf_length] at hle
      cases n with
      | zero => exact absurd (by omega) hc
      | succ m =>
        refine finished_rounds m (roundWritten X) ?_
        rw [roundWritten_tasks, roundOf_length]
        omega

/-- **The finish leaves a finished state.** -/
theorem finished_finish (X : Stepping) : Finished (finishAttested X) := by
  rw [finishAttested_eq]
  exact finished_rounds _ X (by omega)

/-! ## A rejoin keeps a state finished -/

theorem forIn_congr_map {α β : Type} (g : Task → α) {a b : List Task} (h : a.map g = b.map g) (init : β)
    (f : Task → β → Id (ForInStep β)) (hf : ∀ u v r, g u = g v → f u r = f v r) :
    forIn a init f = forIn b init f := by
  induction a generalizing b init with
  | nil =>
    cases b with
    | nil => rfl
    | cons _ _ => simp at h
  | cons u a ih =>
    cases b with
    | nil => simp at h
    | cons v b =>
      simp only [List.map_cons, List.cons.injEq] at h
      rw [List.forIn_cons, List.forIn_cons, hf u v init h.1]
      congr 1
      funext r
      cases r with
      | done _ => rfl
      | yield r => exact ih h.2 r

theorem RejoinI.needs {a b : List Task} (h : RejoinI a b) :
    b.map (fun u => (u.id, u.needs)) = a.map (fun u => (u.id, u.needs)) :=
  h.le.map _ (fun _ => rfl)

theorem needingPass_rej {a b : List Task} (h : RejoinI a b) (needing : List String) :
    needingPass b needing = needingPass a needing := by
  unfold needingPass
  simp only [Id.run_bind]
  congr 1
  exact forIn_congr_map (fun u => (u.id, u.needs)) h.needs _ _ fun u v r huv => by
    simp only [Prod.mk.injEq] at huv
    simp only [huv.1, huv.2]

theorem growNeeding_rej {a b : List Task} (h : RejoinI a b) :
    ∀ (n : Nat) (needing : List String), growNeeding b n needing = growNeeding a n needing
  | 0, _ => rfl
  | n + 1, needing => by
    simp only [growNeeding, needingPass_rej h needing, growNeeding_rej h n]

/-- The ids `tasksWaitingOn` lists are those of the tasks that satisfy its test, in order. -/
theorem waitingLoop (needing : List String) (task : String) :
    ∀ (ts : List Task) (acc : List String),
      (forIn ts acc fun (t : Task) (r : List String) =>
        if (t.id != task && needing.contains t.id && !isDone t) = true then
          (pure (ForInStep.yield (r ++ [t.id])) : Id (ForInStep (List String)))
        else pure (ForInStep.yield r)) =
      acc ++ (ts.filter fun t => t.id != task && needing.contains t.id && !isDone t).map (·.id)
  | [], acc => by simp; rfl
  | t :: ts, acc => by
    rw [List.forIn_cons]
    by_cases hc : (t.id != task && needing.contains t.id && !isDone t) = true
    · simp only [hc, ↓reduceIte, List.filter_cons, List.map_cons, pure_bind]
      rw [waitingLoop needing task ts (acc ++ [t.id])]
      simp
    · simp only [hc, Bool.false_eq_true, ↓reduceIte, List.filter_cons, pure_bind]
      exact waitingLoop needing task ts acc

theorem tasksWaitingOn_eq (ts : List Task) (task : String) :
    tasksWaitingOn ts task =
      (ts.filter fun t => t.id != task && (growNeeding ts (ts.length + 1) [task]).contains t.id && !isDone t).map
        (·.id) := by
  unfold tasksWaitingOn
  simp only [Id.run, bind_pure]
  exact (waitingLoop _ task ts []).trans (List.nil_append _)

theorem mem_tasksWaitingOn {ts : List Task} {task id : String} :
    id ∈ tasksWaitingOn ts task ↔ ∃ t ∈ ts, t.id = id ∧
      (t.id != task && (growNeeding ts (ts.length + 1) [task]).contains t.id && !isDone t) = true := by
  rw [tasksWaitingOn_eq]
  simp only [List.mem_map, List.mem_filter]
  constructor
  · rintro ⟨t, ⟨ht, hc⟩, rfl⟩
    exact ⟨t, ht, rfl, hc⟩
  · rintro ⟨t, ht, rfl, hc⟩
    exact ⟨t, ⟨ht, hc⟩, rfl⟩

theorem waitingOn_rej {a b : List Task} (h : RejoinI a b) {task id : String}
    (hid : id ∈ tasksWaitingOn b task) : id ∈ tasksWaitingOn a task := by
  rw [mem_tasksWaitingOn] at hid ⊢
  obtain ⟨u, hu, rfl, hc⟩ := hid
  rw [← h.1, growNeeding_rej h] at hc
  obtain ⟨i, hi, hv⟩ := h.mem hu
  refine ⟨a.getD i default, getD_mem hi, ?_, ?_⟩
  · rcases hv with rfl | ⟨-, -, rfl⟩ | ⟨-, -, rfl⟩ <;> rfl
  · rcases hv with rfl | ⟨-, hd, rfl⟩ | ⟨-, -, rfl⟩
    · exact hc
    · simp only [Bool.and_eq_true] at hc ⊢
      exact ⟨hc.1, by rw [hd]; rfl⟩
    · exact hc

theorem TellsIn.rejoin {s s' : State} {told told' : List Told} {input source verdict head : String}
    (h : TellsIn s told input source verdict head) (ht : RejoinI s.tasks s'.tasks) (hr : s'.runs = s.runs)
    (hi : s'.issue = s.issue) (hg : s'.generation = s.generation) (hT : ∀ T ∈ told, T ∈ told') :
    TellsIn s' told' input source verdict head := by
  intro id hid hh
  have hid' := waitingOn_rej ht hid
  obtain ⟨-, hv⟩ := ht.taskOf id
  rcases hv with hv | ⟨hni, -, hv⟩ | ⟨hni, -, hv⟩
  · rw [hv, hr] at hh
    have := h id hid' hh
    unfold toldOf at this ⊢
    rw [hi, hg]
    exact hT _ this
  · rw [hv] at hh
    have h1 := hh.1
    simp only [Bool.or_eq_false_iff, Bool.not_eq_false'] at h1
    exact absurd (h1.1.1.symm.trans hni) (by decide)
  · rw [hv] at hh
    have h1 := hh.1
    simp only [Bool.or_eq_false_iff, Bool.not_eq_false'] at h1
    exact absurd (h1.1.1.symm.trans hni) (by decide)

/-- Where no task verifies, `rejoinedFrom` rejoins task `k` in place: it writes the tasks, the owed starts, the last
effect, the rows and the linked pull requests, and only adds effects. -/
theorem rejoinedFrom_quiet (X : Stepping) (k : Nat) {carried : Bool} (hv : aTaskVerifies X.s.tasks = false) :
    (rejoinedFrom X k carried).s =
      { X.s with
        tasks := X.s.tasks.set k (Rejoined (X.s.tasks.getD k default)), owed := (rejoinedFrom X k carried).s.owed,
        lastEffect := (rejoinedFrom X k carried).s.lastEffect, rows := (rejoinedFrom X k carried).s.rows,
        linked := (rejoinedFrom X k carried).s.linked } ∧
    ∃ l, (rejoinedFrom X k carried).effects = X.effects ++ l := by
  unfold rejoinedFrom
  rw [if_neg (by rw [hv]; exact Bool.false_ne_true)]
  exact ⟨rfl, _, List.append_assoc _ _ _⟩

theorem rejoinedFrom_tasks {X : Stepping} {k : Nat} {carried : Bool} (hv : aTaskVerifies X.s.tasks = false) :
    (rejoinedFrom X k carried).s.tasks = X.s.tasks.set k (Rejoined (X.s.tasks.getD k default)) := by
  rw [(rejoinedFrom_quiet X k (carried := carried) hv).1]

/-- The hold of a holdable task that implements nothing, waiting for a verifying (`waitVerifying`), keeps a state
finished: it changes only that task's wait, which no reader reads. -/
theorem finished_waitVerifying {c : Stepping} {k : Nat} (h : Finished c)
    (hi : implements (c.s.tasks.getD k default) = false) : Finished (waitVerifying c k) := by
  have hs := congrArg Stepping.s (held_rec c k)
  have he : (waitVerifying c k).effects = c.effects := by
    have := congrArg Stepping.effects (held_rec c k)
    exact this
  have hR : RejoinI c.s.tasks (waitVerifying c k).s.tasks := by
    refine ⟨(waitVerifying_tasks c k).1.symm, fun i => ?_⟩
    rcases waitVerifying_getD c k i with hg | ⟨rfl, -, hh, hg⟩
    · exact Or.inl hg
    · exact Or.inr (Or.inr ⟨hi, hh, hg⟩)
  have hrej : Rej c.s (waitVerifying c k).s := ⟨hR.le, by rw [hs], by rw [hs]⟩
  have himp : ∀ j, (waitVerifying c k).s.tasks.getD j default ≠ c.s.tasks.getD j default →
      implements (c.s.tasks.getD j default) = false := fun j hne => by
    rcases waitVerifying_getD c k j with hg | ⟨rfl, -, -, -⟩
    · exact absurd hg hne
    · exact hi
  have hev : (waitVerifying c k).s.evidence = c.s.evidence := by rw [hs]
  refine ⟨stable_rej hrej h.1, fun t ht hit hp a ha h1 h2 h4 => ?_, fun t ht hp hne => ?_⟩
  · obtain ⟨i, hi', hv⟩ := hR.mem ht
    rcases hv with rfl | ⟨-, -, rfl⟩ | ⟨hni, -, rfl⟩
    · rw [hev] at ha
      exact TellsIn.rejoin (h.2.1 _ (getD_mem hi') hit hp a ha h1 h2 h4) hR (by rw [hs]) (by rw [hs])
        (by rw [hs]) (fun _ h => by rw [hs]; exact h)
    · rw [rejoined_stepsPassed] at hp
      exact absurd hp (by decide)
    · exact absurd (hit.symm.trans hni) (by decide)
  · obtain ⟨i, hi', hv⟩ := hR.mem ht
    rcases hv with rfl | ⟨-, -, rfl⟩ | ⟨-, -, rfl⟩
    · exact (h.2.2 _ (getD_mem hi') hp hne).mono ⟨[], by rw [he, List.append_nil]⟩ (by rw [hs])
        (inputsDone_rej hR.le _) (fun hd' h' => by rw [← readStands_rej_done hrej himp _ hd']; exact h')
    · exact absurd (show TaskRunning = TaskPassed from hp) (by decide)
    · have hA : ReadAsked (waitVerifying c k).effects (waitVerifying c k).s (c.s.tasks.getD i default) :=
        (h.2.2 _ (getD_mem hi') hp hne).mono ⟨[], by rw [he, List.append_nil]⟩ (by rw [hs])
        (inputsDone_rej hR.le _) (fun hd' h' => by rw [← readStands_rej_done hrej himp _ hd']; exact h')
      exact hA

/-- A rejoin of a task that implements nothing and is not done keeps a state finished, including when it only holds
the task while another task verifies. -/
theorem finished_rejoin {c : Stepping} {k : Nat} {carried : Bool} (h : Finished c) (hk : k < c.s.tasks.length)
    (hi : implements (c.s.tasks.getD k default) = false) (hd : isDone (c.s.tasks.getD k default) = false) :
    Finished (rejoinedFrom c k carried) := by
  cases hv : aTaskVerifies c.s.tasks
  case true =>
    rw [rejoinedFrom_verifying c k hv]
    exact finished_waitVerifying h hi
  obtain ⟨hS, l, hl⟩ := rejoinedFrom_quiet c k (carried := carried) hv
  have hR : RejoinI c.s.tasks (rejoinedFrom c k carried).s.tasks := by
    rw [rejoinedFrom_tasks hv]
    refine ⟨by simp, fun i => ?_⟩
    by_cases hik : i = k
    · subst hik
      right; left
      exact ⟨hi, hd, by simp [List.getD_eq_getElem?_getD, hk]⟩
    · left
      simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hik)]
  have hrej : Rej c.s (rejoinedFrom c k carried).s := ⟨hR.le, by rw [hS], by rw [hS]⟩
  have himp : ∀ j, (rejoinedFrom c k carried).s.tasks.getD j default ≠ c.s.tasks.getD j default →
      implements (c.s.tasks.getD j default) = false := fun j hne => by
    by_cases hjk : j = k
    · subst hjk; exact hi
    · exact absurd (by rw [rejoinedFrom_tasks hv]; simp [List.getD_eq_getElem?_getD,
        List.getElem?_set_ne (Ne.symm hjk)]) hne
  have hev : (rejoinedFrom c k carried).s.evidence = c.s.evidence := by rw [hS]
  refine ⟨stable_rej hrej h.1, fun t ht hit hp a ha h1 h2 h4 => ?_, fun t ht hp hne => ?_⟩
  · obtain ⟨i, hi', hv'⟩ := hR.mem ht
    rcases hv' with rfl | ⟨-, -, rfl⟩ | ⟨hni, -, rfl⟩
    · rw [hev] at ha
      exact TellsIn.rejoin (h.2.1 _ (getD_mem hi') hit hp a ha h1 h2 h4) hR (by rw [hS]) (by rw [hS])
        (by rw [hS]) (fun _ h => by rw [hS]; exact h)
    · rw [rejoined_stepsPassed] at hp
      exact absurd hp (by decide)
    · exact absurd (hit.symm.trans hni) (by decide)
  · obtain ⟨i, hi', hv'⟩ := hR.mem ht
    rcases hv' with rfl | ⟨-, -, rfl⟩ | ⟨-, -, rfl⟩
    · exact (h.2.2 _ (getD_mem hi') hp hne).mono ⟨l, hl⟩ (by rw [hS])
        (inputsDone_rej hR.le _) (fun hd' h' => by rw [← readStands_rej_done hrej himp _ hd']; exact h')
    · exact absurd (show TaskRunning = TaskPassed from hp) (by decide)
    · have hA : ReadAsked (rejoinedFrom c k carried).effects (rejoinedFrom c k carried).s (c.s.tasks.getD i default) :=
        (h.2.2 _ (getD_mem hi') hp hne).mono ⟨l, hl⟩ (by rw [hS])
        (inputsDone_rej hR.le _) (fun hd' h' => by rw [← readStands_rej_done hrej himp _ hd']; exact h')
      exact hA

end SettleStill

end Workflow
