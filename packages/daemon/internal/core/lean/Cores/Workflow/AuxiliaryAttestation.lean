import Cores.Workflow.Step

/-!
# The auxiliary attestation of a finished attester whose work is on main: the typed carrier

INFRA-6532 (INFRA-3570's several merging tasks). A merging task's gate can wait on an input's attestation that a
finished attester `T` reported at an old head of that input. Where `T`'s own work is on main, the settle's last pass
does not rejoin `T` (that would move merged work back). It asks for an auxiliary start of the stale step instead:
`Step.lean`'s `staleAttesterMoves` names it as `.oweOnMain i p head inputs`, and `settleWithAuxiliaryAttester` hands it
to a callback of the fixed type `Stepping → Nat → Int64 → String → List Input → Stepping`.

SMImpl's settled boundary (relayed by Main to SeveralMergesLean, 2026-12-21) is the contract this module models:

- A scoped auxiliary request names an existing task, the actual step ordinal, the immutable tested head and the sorted
  input heads (`AuxRequest`, `AuxRequest.valid`). The inputs must also be inputs that the step at that ordinal attests.
- `Run` and `Owe` gain `AuxiliaryRead { Head string, Inputs []Input }`. An empty `Head` means an ordinary run, so old
  rows and the ordinary place cannot satisfy it (`AuxRead`, `AuxRead.ordinary`).
- The run identity is (Task, Place, Role, Claim, Entry). The entry is fresh and `MovedBack` is false (`giveSt`,
  `givenEntry_fresh`).
- An entry is queued, waiting, given or running (`AuxStage`). The runner decides whether a new request is given now,
  waits for its ordinal's agent, or queues behind another request that shares the agent (D15). That is undisclosed wire,
  so the carrier takes it as the parameter `AuxAdmit`. After release, the start is `owe_task` and then `open` with the
  fresh entry. It is never a join (`giveSt_effects`).
- While an entry is queued, waiting, given or running, the task keeps At, State, Wait, PassedHead, JoinedHead, Pass,
  JoinAttempt and PassedHeadOnMain (`runMoves_keeps_task`).
- A pending or active entry blocks its own task's merge. Every other task's gate is the core gate (`merge_blocked`,
  `sibling_gate`).
- Only a report for the exact entry, with a pass or fail verdict, the tested head as its commit and the exact typed
  read, answers the entry (`answers`, `answers_exact`, `ordinary_never_answers`, `old_run_never_answers`). Only a real
  failed verdict starts the ordinary return of the failed inputs (`completeAux`, `completeAux_tasks`).

## What is not wire yet

`AuxCarrier` holds the core's stepping and the auxiliary entries beside it. The carrier reads
both when it schedules a new entry. Giving one reserves its entry in the core's existing
role counter but does not put an auxiliary run in the ordinary run list. The runner supplies
the ordinal's agent admission decision until its concrete wire and queue are available.
-/

namespace Workflow

namespace AuxiliaryAttestation

/-! ## The typed request and entry -/

/-- The proposed `AuxiliaryRead { Head string, Inputs []Input }` that `Run` and `Owe` gain: the immutable tested head and
the sorted input heads of an auxiliary entry. The default, an empty head, is an ordinary run: every run written before
the wire reads so. -/
structure AuxRead where
  head : String := ""
  inputs : List Input := []
  deriving DecidableEq, Repr, Inhabited

/-- An empty head denotes an ordinary run. -/
def AuxRead.ordinary (r : AuxRead) : Bool := r.head == ""

/-- A scoped auxiliary-step request: the task, the step ordinal, the immutable tested head and the input heads. -/
structure AuxRequest where
  task : String
  place : Int64
  head : String
  inputs : List Input
  deriving DecidableEq, Repr, Inhabited

/-- The request that the arguments of `settleWithAuxiliaryAttester`'s callback name: the task at index `i`, ordinal
`place`, tested head `head` (the task's passed head, `staleAttesterMovesAt`) and input heads `inputs`. -/
def requestOf (st : Stepping) (i : Nat) (place : Int64) (head : String) (inputs : List Input) : AuxRequest :=
  { task := (st.s.tasks.getD i default).id, place, head, inputs }

/-- The input keys strictly ascend under the order that `putInput` keeps (`compare` of the keys): sorted, and no key
twice. -/
def keysAscending (inputs : List Input) : Bool :=
  (inputs.zip inputs.tail).all fun p => compare p.1.key p.2.key == .lt

/-- A request names an existing task and an actual step ordinal of its line, a nonempty tested head, and at least one
input. Each input has a nonempty head and is an input that the step at that ordinal attests. The input keys strictly
ascend. -/
def AuxRequest.valid (s : State) (r : AuxRequest) : Bool :=
  (taskOf s.tasks r.task).2 && isStepPlace (taskOf s.tasks r.task).1 r.place && r.head != "" &&
    !r.inputs.isEmpty &&
    r.inputs.all (fun i => i.head != "" && (attestedInputs s (taskOf s.tasks r.task).1 r.place).contains i.key) &&
    keysAscending r.inputs

/-- The stages of an auxiliary entry. `completed` is the stage after the exact completion. -/
inductive AuxStage where
  | queued
  | waiting
  | given
  | running
  | completed
  | mooted
  deriving DecidableEq, Repr, Inhabited

/-- Queued, waiting, given or running: pending or active. -/
def AuxStage.active : AuxStage → Bool
  | .completed | .mooted => false
  | _ => true

/-- One auxiliary entry: its run (the identity Task, Place, Role, Claim, Entry, with entry 0 until it is given), its read
and its stage. -/
structure AuxEntry where
  run : Run
  read : AuxRead
  stage : AuxStage
  deriving DecidableEq, Repr, Inhabited

/-- The typed carrier: the core's stepping, and beside it the auxiliary entries that the wire will carry. -/
structure AuxCarrier where
  st : Stepping
  entries : List AuxEntry

/-- The runner's decision for a new request (D15): give it now, wait for its ordinal's agent, or queue it behind a
request that shares that agent. -/
inductive AuxAdmission where
  | give
  | wait
  | queue
  deriving DecidableEq, Repr, Inhabited

/-- The runner's admission rule. It is the runner's, not the carrier's: the agent and its serialization are not wire. -/
abbrev AuxAdmit := State → List AuxEntry → AuxRequest → AuxAdmission

/-! ## Giving an entry -/

/-- The entry that a request asks for: the identity of the step at its ordinal, with entry 0 and `MovedBack` false, the
request's read, queued. -/
def entryOf (s : State) (r : AuxRequest) : AuxEntry :=
  { run := { (default : Run) with
      task := r.task, place := r.place, role := (stepAt (taskOf s.tasks r.task).1 r.place).1.role,
      claim := claimOf s (taskOf s.tasks r.task).1 r.place, entry := 0, movedBack := false },
    read := { head := r.head, inputs := r.inputs }, stage := .queued }

/-- The next entry of `role`, the one that `enterReady` gives. -/
def nextEntry (s : State) (role : String) : Int64 :=
  max (highestEntry s.runs role) (roleEntry s.entries role) + 1

/-- The entry's run once given: its fresh entry, `MovedBack` false, given. -/
def givenRun (s : State) (e : AuxEntry) : Run :=
  { e.run with entry := nextEntry s e.run.role, movedBack := false, given := true }

/-- The entry once given. -/
def givenEntry (s : State) (e : AuxEntry) : AuxEntry :=
  { e with run := givenRun s e, stage := .given }

/-- The start that the given entry is owed: its identity, its step's phase, the fresh entry, `MovedBack` false. -/
def oweOf (s : State) (e : AuxEntry) : Owe :=
  { (default : Owe) with
    claim := e.run.claim, role := e.run.role, task := e.run.task, place := e.run.place,
    phase := (stepAt (taskOf s.tasks e.run.task).1 e.run.place).1.phase, entry := nextEntry s e.run.role,
    movedBack := false }

/-- Giving an entry reserves its number for the role and emits `owe_task`, then `open`.
The auxiliary run stays in `AuxCarrier.entries`; an ordinary report cannot find it. -/
def giveSt (st : Stepping) (e : AuxEntry) : Stepping :=
  let start := oweOf st.s e
  let entries := put st.s.entries { role := start.role, entry := start.entry } fun a b => compare a.role b.role
  owe { st with s.entries := entries } EffectOweTask start

/-! ## Requests and the runner's moves -/

/-- An entry of `task` at `place` is queued, waiting, given or running. -/
def isOpenAt (entries : List AuxEntry) (task : String) (place : Int64) : Bool :=
  entries.any fun e => e.stage.active && e.run.task == task && e.run.place == place

/-- The carrier accepts a valid request where no entry is open at its task and place. -/
def accepts (c : AuxCarrier) (r : AuxRequest) : Bool :=
  r.valid c.st.s && !isOpenAt c.entries r.task r.place

/-- A request: accepted, it adds one entry, given, waiting or queued as the runner admits it. Refused, it changes
nothing. -/
def requestAux (admit : AuxAdmit) (c : AuxCarrier) (r : AuxRequest) : AuxCarrier :=
  if accepts c r then
    match admit c.st.s c.entries r with
    | .give => { st := giveSt c.st (entryOf c.st.s r), entries := c.entries ++ [givenEntry c.st.s (entryOf c.st.s r)] }
    | .wait => { c with entries := c.entries ++ [{ entryOf c.st.s r with stage := .waiting }] }
    | .queue => { c with entries := c.entries ++ [entryOf c.st.s r] }
  else c

/-- Apply one gate repair without moving an on-main attester back. -/
def applyRepairMove (admit : AuxAdmit) (c : AuxCarrier) (move : StaleAttesterMove) : AuxCarrier :=
  match move with
  | .rejoin i => { c with st := rejoinFinishedAt c.st i }
  | .oweOnMain i p head inputs => requestAux admit c (requestOf c.st i p head inputs)

/-- Use the same selector as ordinary settle, adding the typed auxiliary starts to the carrier. -/
def repairAux (admit : AuxAdmit) (c : AuxCarrier) : AuxCarrier :=
  (staleAttesterMoves c.st.s).foldl (applyRepairMove admit) c

/-- The repair runs after the last ordinary settle pass; existing auxiliary entries
remain visible to the carrier so the next settle cannot allocate a duplicate. -/
def settleAux (admit : AuxAdmit) (c : AuxCarrier) : AuxCarrier :=
  let before := returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations c.st) none)))
  repairAux admit { c with st := before }

/-- The first entry of `task` at `place` whose stage `from_` takes. -/
def findAt (c : AuxCarrier) (task : String) (place : Int64) (from_ : AuxStage → Bool) : Option AuxEntry :=
  c.entries.find? fun e => from_ e.stage && e.run.task == task && e.run.place == place

/-- The entries with `old` replaced by `new`. -/
def replace (entries : List AuxEntry) (old new : AuxEntry) : List AuxEntry :=
  entries.map fun x => if x == old then new else x

/-- The runner holds a queued entry for its ordinal's agent. -/
def awaitAux (c : AuxCarrier) (task : String) (place : Int64) : AuxCarrier :=
  match findAt c task place (fun s => s == AuxStage.queued) with
  | some e => { c with entries := replace c.entries e { e with stage := .waiting } }
  | none => c

/-- The runner releases a queued or waiting entry: it is given (`giveSt`). -/
def releaseAux (c : AuxCarrier) (task : String) (place : Int64) : AuxCarrier :=
  match findAt c task place (fun s => s == AuxStage.queued || s == AuxStage.waiting) with
  | some e => { st := giveSt c.st e, entries := replace c.entries e (givenEntry c.st.s e) }
  | none => c

/-- The runner starts the agent of a given entry. -/
def startAux (c : AuxCarrier) (task : String) (place : Int64) : AuxCarrier :=
  match findAt c task place (fun s => s == AuxStage.given) with
  | some e => { c with entries := replace c.entries e { e with stage := .running } }
  | none => c

/-- The moves through which an entry is queued, waiting, given and running. -/
inductive AuxMove where
  | request (r : AuxRequest)
  | await (task : String) (place : Int64)
  | release (task : String) (place : Int64)
  | start (task : String) (place : Int64)

def AuxMove.apply (admit : AuxAdmit) (c : AuxCarrier) : AuxMove → AuxCarrier
  | .request r => requestAux admit c r
  | .await task place => awaitAux c task place
  | .release task place => releaseAux c task place
  | .start task place => startAux c task place

/-- The carrier after the moves `ms`, in order. -/
def runMoves (admit : AuxAdmit) (c : AuxCarrier) (ms : List AuxMove) : AuxCarrier :=
  ms.foldl (fun x m => m.apply admit x) c

/-! ## The merge's gate -/

/-- An entry of `task` is queued, waiting, given or running. -/
def pendingFor (c : AuxCarrier) (task : String) : Bool :=
  c.entries.any fun e => e.stage.active && e.run.task == task

/-- The merge's gate of the task at `ti`: the core gate (`mergeAttested`), shut while an auxiliary entry of that task is
queued, waiting, given or running. -/
def mergeOpen (c : AuxCarrier) (ti : Nat) : Bool :=
  !pendingFor c (c.st.s.tasks.getD ti default).id && (mergeAttested c.st ti).1

/-! ## The exact completion -/

/-- A verdict that counts: pass or fail. -/
def relevantVerdict (v : String) : Bool := v == VerdictPass || v == VerdictFail

/-- The report `r` answers the entry `e`. The entry is given or running and not ordinary. The verdict counts. The report
names the entry's exact identity (task, role, claim, entry). Its commit is the tested head. Its read names the task,
the ordinal, the entry, the tested head and the exact input heads. -/
def answers (e : AuxEntry) (r : Report) : Bool :=
  (e.stage == AuxStage.given || e.stage == AuxStage.running) && !e.read.ordinary && relevantVerdict r.verdict &&
    r.task == e.run.task && r.role == e.run.role && r.claim == e.run.claim && r.entry == e.run.entry &&
    r.commit == e.read.head && r.read.task == e.run.task && r.read.position == e.run.place &&
    r.read.entry == e.run.entry && r.read.head == e.read.head && r.read.inputs == e.read.inputs

/-- What a completion does. -/
inductive AuxOutcome where
  | ignored
  | mooted
  | refused (code : String)
  | passed
  | failed (inputs : List String)
  deriving DecidableEq, Repr, Inhabited

/-- The failed inputs of an answering report and the code of its refusal, by the ordinary rule (`attestationReport`). -/
def judged (e : AuxEntry) (r : Report) : List String × String × String :=
  attestationReport e.run.task (e.read.inputs.map (·.key)) r.failedTasks (r.verdict == VerdictFail)

/-- The evidence of the exact completion: for each input, at its head in the read, read at the tested head, of the
entry's ordinal and fresh entry and of the task's join attempt. `fail` for each failed input, else `pass`. -/
def keptOf (t : Task) (e : AuxEntry) (r : Report) (failed : List String) : List Attestation :=
  e.read.inputs.map fun i =>
    { task := i.key, attester := e.run.task, position := e.run.place, entry := e.run.entry, attempt := t.joinAttempt,
      sourceHead := i.head, readHead := r.commit,
      verdict := if failed.contains i.key then VerdictFail else VerdictPass, report := r.record }

/-- The evidence kept, one attestation after the other (`putAttestation`). -/
def keepAll (st : Stepping) (kept : List Attestation) : Stepping :=
  kept.foldl (fun x a => { x with s.evidence := putAttestation x.s.evidence a }) st

/-- The answered entry's evidence kept and the entry completed. -/
def recorded (c : AuxCarrier) (e : AuxEntry) (r : Report) : AuxCarrier :=
  { st := keepAll c.st (keptOf (taskOf c.st.s.tasks e.run.task).1 e r (judged e r).1),
    entries := replace c.entries e { e with stage := .completed } }

/-- Entry identity does not make an old input head current. -/
def auxInputsCurrent (s : State) (e : AuxEntry) : Bool :=
  e.read.inputs.all fun input =>
    let (t, found) := taskOf s.tasks input.key
    found && t.passedHead == input.head

/-- A report must answer the exact entry. When an input head has moved, moot the entry
before recording evidence or returning any task. The next settle can request a new read.
An ordinary refusal leaves the current entry active. A valid failure returns its inputs. -/
def completeAux (c : AuxCarrier) (r : Report) : AuxOutcome × AuxCarrier :=
  match c.entries.find? (answers · r) with
  | none => (.ignored, c)
  | some e =>
    if !auxInputsCurrent c.st.s e then
      (.mooted, { c with entries := replace c.entries e { e with stage := .mooted } })
    else if (judged e r).2.1 != "" then (.refused (judged e r).2.1, c)
    else if onMainFailure c.st.s (judged e r).1 then (.refused "FAILED_INPUTS_ON_MAIN", c)
    else if r.verdict == VerdictFail then
      (.failed (judged e r).1,
        { recorded c e r with
          st := returnInputs (recorded c e r).st (judged e r).1
            { (default : FailedInput) with task := e.run.task, place := e.run.place } default })
    else (.passed, recorded c e r)

/-! ## The bridge to the settle's callback -/

/-- The callback of `settleWithAuxiliaryAttester` for a runner that gives each valid request at once. It is the
stepping part of `requestAux` where no entry is open at the place (`requestAux_now`). It cannot see an open entry
itself: that needs the wire. -/
def oweOnMainNow (st : Stepping) (i : Nat) (place : Int64) (head : String) (inputs : List Input) : Stepping :=
  if (requestOf st i place head inputs).valid st.s then giveSt st (entryOf st.s (requestOf st i place head inputs))
  else st

/-! ## Int64 and entry facts (copies of `ProgressEntry.lean`'s, which this module does not import) -/

theorem aux_succ_not_le {M x : Int64} (hx : 0 < x) (h1 : x ≤ M) (h2 : x = M + 1) : False := by
  subst h2
  rw [Int64.lt_iff_toInt_lt] at hx
  rw [Int64.le_iff_toInt_le] at h1
  rw [Int64.toInt_add] at hx h1
  simp only [Int64.toInt_zero, Int64.toInt_one] at hx h1
  have := Int64.toInt_le M
  have := Int64.le_toInt M
  have hmax : Int64.maxValue.toInt = 9223372036854775807 := by decide
  have hmin : Int64.minValue.toInt = -9223372036854775808 := by decide
  simp only [Int.bmod] at hx h1
  split at hx <;> split at h1 <;> omega

theorem aux_le_max_left (a b : Int64) : a ≤ max a b := by
  show a ≤ (if a ≤ b then b else a)
  split
  · assumption
  · exact Int64.le_refl _

theorem aux_highestEntry_loop (role : String) :
    ∀ (l : List Run) (h0 : Int64),
      let r := (forIn (m := Id) l h0 fun run high =>
        if (run.role == role && decide (run.entry > high)) = true then pure (ForInStep.yield run.entry)
        else pure (ForInStep.yield high))
      h0 ≤ r ∧ (∀ x ∈ l, x.role = role → x.entry ≤ r) ∧ (r = h0 ∨ ∃ x ∈ l, x.role = role ∧ r = x.entry)
  | [], h0 => ⟨Int64.le_refl _, by simp, Or.inl rfl⟩
  | x :: l, h0 => by
    simp only [List.forIn_cons]
    by_cases hx : (x.role == role && decide (x.entry > h0)) = true
    · simp only [hx, ↓reduceIte, pure_bind]
      obtain ⟨h1, h2, h3⟩ := aux_highestEntry_loop role l x.entry
      simp only [Bool.and_eq_true, beq_iff_eq, decide_eq_true_eq] at hx
      refine ⟨Int64.le_trans (Int64.le_of_lt hx.2) h1, ?_, ?_⟩
      · intro y hy hr
        rcases List.mem_cons.mp hy with rfl | hy
        · exact h1
        · exact h2 y hy hr
      · rcases h3 with h3 | ⟨y, hy, hr, he⟩
        · exact Or.inr ⟨x, List.mem_cons_self, hx.1, h3⟩
        · exact Or.inr ⟨y, List.mem_cons_of_mem _ hy, hr, he⟩
    · simp only [hx, Bool.false_eq_true, ↓reduceIte, pure_bind]
      obtain ⟨h1, h2, h3⟩ := aux_highestEntry_loop role l h0
      refine ⟨h1, ?_, ?_⟩
      · intro y hy hr
        rcases List.mem_cons.mp hy with rfl | hy
        · simp only [Bool.and_eq_true, beq_iff_eq, decide_eq_true_eq, not_and, hr, true_implies] at hx
          exact Int64.le_trans (Int64.not_lt.mp hx) h1
        · exact h2 y hy hr
      · rcases h3 with h3 | ⟨y, hy, hr, he⟩
        · exact Or.inl h3
        · exact Or.inr ⟨y, List.mem_cons_of_mem _ hy, hr, he⟩

theorem aux_highestEntry_spec (l : List Run) (role : String) :
    0 ≤ highestEntry l role ∧ (∀ x ∈ l, x.role = role → x.entry ≤ highestEntry l role) ∧
      (highestEntry l role = 0 ∨ ∃ x ∈ l, x.role = role ∧ highestEntry l role = x.entry) := by
  have := aux_highestEntry_loop role l 0
  unfold highestEntry
  simp only [Id.run_bind] at this ⊢
  exact this

/-! ## What a move writes of the stepping -/

/-- `b` keeps `a`'s tasks, evidence and plan flag: everything the merge's gate reads. -/
def AuxFrame (a b : Stepping) : Prop :=
  b.s.tasks = a.s.tasks ∧ b.s.evidence = a.s.evidence ∧ b.s.attests = a.s.attests

theorem AuxFrame.refl (a : Stepping) : AuxFrame a a := ⟨rfl, rfl, rfl⟩

theorem AuxFrame.trans {a b c : Stepping} (h1 : AuxFrame a b) (h2 : AuxFrame b c) : AuxFrame a c :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, h2.2.2.trans h1.2.2⟩

/-- Giving an entry writes no task, evidence or plan flag. -/
theorem giveSt_keeps (st : Stepping) (e : AuxEntry) : AuxFrame st (giveSt st e) := ⟨rfl, rfl, rfl⟩

/-- Giving an entry emits `owe_task` with the entry's start, then `open`, and nothing else: no join. -/
theorem giveSt_effects (st : Stepping) (e : AuxEntry) :
    ∃ a b, (giveSt st e).effects = st.effects ++ [a] ++ [b] ∧ a.kind = EffectOweTask ∧ a.owe = oweOf st.s e ∧
      b.kind = EffectOpen :=
  ⟨_, _, rfl, rfl, rfl, rfl⟩

/-- The start owed carries the given run's identity, its fresh entry and `MovedBack` false. -/
theorem oweOf_given (s : State) (e : AuxEntry) :
    (oweOf s e).task = (givenEntry s e).run.task ∧ (oweOf s e).place = (givenEntry s e).run.place ∧
      (oweOf s e).role = (givenEntry s e).run.role ∧ (oweOf s e).claim = (givenEntry s e).run.claim ∧
      (oweOf s e).entry = (givenEntry s e).run.entry ∧ (oweOf s e).movedBack = false ∧
      (givenEntry s e).run.movedBack = false :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- An auxiliary entry is fresh relative to every ordinary run of its role whose entry is
above zero. Allocation also reads the role counter reserved by earlier auxiliary starts. -/
theorem givenEntry_fresh (s : State) (e : AuxEntry) (x : Run) (hx : x ∈ s.runs) (hr : x.role = e.run.role)
    (hp : 0 < x.entry) : x.entry ≠ (givenEntry s e).run.entry := by
  intro he
  exact aux_succ_not_le hp (Int64.le_trans ((aux_highestEntry_spec s.runs e.run.role).2.1 x hx hr)
    (aux_le_max_left (highestEntry s.runs e.run.role) (roleEntry s.entries e.run.role))) he

theorem requestAux_keeps (admit : AuxAdmit) (c : AuxCarrier) (r : AuxRequest) :
    AuxFrame c.st (requestAux admit c r).st := by
  unfold requestAux
  split
  · split
    · exact giveSt_keeps _ _
    · exact AuxFrame.refl _
    · exact AuxFrame.refl _
  · exact AuxFrame.refl _

/-- A request that the runner does not give writes nothing of the stepping. -/
theorem requestAux_held (admit : AuxAdmit) (c : AuxCarrier) (r : AuxRequest)
    (h : admit c.st.s c.entries r ≠ .give) : (requestAux admit c r).st = c.st := by
  unfold requestAux
  split
  · split
    · rename_i hg
      exact absurd hg h
    · rfl
    · rfl
  · rfl

theorem awaitAux_st (c : AuxCarrier) (task : String) (place : Int64) : (awaitAux c task place).st = c.st := by
  unfold awaitAux
  split <;> rfl

theorem startAux_st (c : AuxCarrier) (task : String) (place : Int64) : (startAux c task place).st = c.st := by
  unfold startAux
  split <;> rfl

theorem releaseAux_keeps (c : AuxCarrier) (task : String) (place : Int64) :
    AuxFrame c.st (releaseAux c task place).st := by
  unfold releaseAux
  split
  · exact giveSt_keeps _ _
  · exact AuxFrame.refl _

theorem apply_keeps (admit : AuxAdmit) (c : AuxCarrier) (m : AuxMove) : AuxFrame c.st (m.apply admit c).st := by
  cases m with
  | request r => exact requestAux_keeps admit c r
  | await task place =>
    show AuxFrame c.st (awaitAux c task place).st
    rw [awaitAux_st]
    exact AuxFrame.refl _
  | release task place => exact releaseAux_keeps c task place
  | start task place =>
    show AuxFrame c.st (startAux c task place).st
    rw [startAux_st]
    exact AuxFrame.refl _

theorem runMoves_keeps (admit : AuxAdmit) :
    ∀ (ms : List AuxMove) (c : AuxCarrier), AuxFrame c.st (runMoves admit c ms).st
  | [], c => AuxFrame.refl c.st
  | m :: ms, c => (apply_keeps admit c m).trans (runMoves_keeps admit ms (m.apply admit c))

/-! ## The task fields the contract keeps -/

/-- The fields of a task that the carrier keeps: At, State, Wait, PassedHead, JoinedHead, Pass, JoinAttempt and
PassedHeadOnMain. -/
def KeepsTask (T T' : Task) : Prop :=
  T'.«at» = T.«at» ∧ T'.state = T.state ∧ T'.wait = T.wait ∧ T'.passedHead = T.passedHead ∧
    T'.joinedHead = T.joinedHead ∧ T'.pass = T.pass ∧ T'.joinAttempt = T.joinAttempt ∧
    T'.passedHeadOnMain = T.passedHeadOnMain

/-- **Preserved task fields.** Through every sequence of requests and runner moves (queued, waiting, given, running),
every task, on main or not, keeps the fields of `KeepsTask`. So a request returns no merged task and moves no task. -/
theorem runMoves_keeps_task (admit : AuxAdmit) (c : AuxCarrier) (ms : List AuxMove) (j : Nat) :
    KeepsTask (c.st.s.tasks.getD j default) ((runMoves admit c ms).st.s.tasks.getD j default) := by
  rw [(runMoves_keeps admit ms c).1]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- The callback writes no task, evidence or plan flag: it meets `repairStaleFinishedAttesters_keeps`'s `keepStart` for
every invariant of those fields. -/
theorem oweOnMainNow_keeps (st : Stepping) (i : Nat) (place : Int64) (head : String) (inputs : List Input) :
    AuxFrame st (oweOnMainNow st i place head inputs) := by
  unfold oweOnMainNow
  split
  · exact giveSt_keeps _ _
  · exact AuxFrame.refl _

/-- **The bridge.** Where no entry is open at the place, the callback `oweOnMainNow` is the stepping part of a request
that the runner gives at once. -/
theorem requestAux_now (c : AuxCarrier) (i : Nat) (place : Int64) (head : String) (inputs : List Input)
    (hopen : isOpenAt c.entries (requestOf c.st i place head inputs).task
      (requestOf c.st i place head inputs).place = false) :
    (requestAux (fun _ _ _ => .give) c (requestOf c.st i place head inputs)).st =
      oweOnMainNow c.st i place head inputs := by
  unfold requestAux oweOnMainNow accepts
  rw [hopen]
  cases (requestOf c.st i place head inputs).valid c.st.s <;> rfl

/-! ## The entries a request adds -/

/-- A request adds nothing, or it was accepted and adds one entry. The entry names the request's task and ordinal and
holds its read, has `MovedBack` false, and is queued, waiting or given. A given entry is the entry given
(`givenEntry`), so its entry is fresh (`givenEntry_fresh`). -/
theorem requestAux_entries (admit : AuxAdmit) (c : AuxCarrier) (r : AuxRequest) :
    (requestAux admit c r).entries = c.entries ∨
      accepts c r = true ∧ ∃ e, (requestAux admit c r).entries = c.entries ++ [e] ∧
        e.run.task = r.task ∧ e.run.place = r.place ∧ e.read = { head := r.head, inputs := r.inputs } ∧
        e.run.movedBack = false ∧ e.stage.active = true ∧
        (e = givenEntry c.st.s (entryOf c.st.s r) ∨ e.run.entry = 0) := by
  unfold requestAux
  split
  · rename_i ha
    refine Or.inr ⟨ha, ?_⟩
    split
    · exact ⟨givenEntry c.st.s (entryOf c.st.s r), rfl, rfl, rfl, rfl, rfl, rfl, Or.inl rfl⟩
    · exact ⟨{ entryOf c.st.s r with stage := .waiting }, rfl, rfl, rfl, rfl, rfl, rfl, Or.inr rfl⟩
    · exact ⟨entryOf c.st.s r, rfl, rfl, rfl, rfl, rfl, rfl, Or.inr rfl⟩
  · exact Or.inl rfl

/-- Progress in the abstract carrier: an accepted on-main repair adds a pending or active
entry for that exact ordinal and read, and leaves every task in place. This result is not a
`NextMove` statement about the operational state before the carrier is wired. -/
theorem abstractCarrier_onMainMove (admit : AuxAdmit) (c : AuxCarrier)
    (i : Nat) (p : Int64) (head : String) (inputs : List Input)
    (h : accepts c (requestOf c.st i p head inputs) = true) :
    let r := requestOf c.st i p head inputs
    let out := applyRepairMove admit c (.oweOnMain i p head inputs)
    out.st.s.tasks = c.st.s.tasks ∧
      ∃ e, out.entries = c.entries ++ [e] ∧ e.run.task = r.task ∧ e.run.place = p ∧
        e.read = { head, inputs } ∧ e.run.movedBack = false ∧ e.stage.active = true := by
  refine ⟨(requestAux_keeps admit c _).1, ?_⟩
  dsimp only [applyRepairMove]
  unfold requestAux
  rw [if_pos h]
  split
  · exact ⟨_, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · exact ⟨_, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · exact ⟨_, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- **Exact nonempty tested head and sorted relevant input heads.** An accepted request names an existing task and an
actual step ordinal of it. Its tested head is not empty. It names at least one input. Each input head is not empty and
is an input that the step at that ordinal attests. The keys strictly ascend. No other entry is open at that task and
ordinal. -/
theorem accepts_valid {c : AuxCarrier} {r : AuxRequest} (h : accepts c r = true) :
    (taskOf c.st.s.tasks r.task).2 = true ∧ isStepPlace (taskOf c.st.s.tasks r.task).1 r.place = true ∧
      r.head ≠ "" ∧ r.inputs ≠ [] ∧
      (∀ i ∈ r.inputs, i.head ≠ "" ∧ i.key ∈ attestedInputs c.st.s (taskOf c.st.s.tasks r.task).1 r.place) ∧
      keysAscending r.inputs = true ∧ isOpenAt c.entries r.task r.place = false := by
  simp only [accepts, AuxRequest.valid, Bool.and_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq,
    List.isEmpty_eq_false_iff, List.all_eq_true, List.contains_iff_mem, and_assoc] at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  exact ⟨h1, h2, h3, h4, h5, h6, h7⟩

/-! ## The gate -/

/-- **A pending or active entry blocks its task's merge.** -/
theorem merge_blocked (c : AuxCarrier) (ti : Nat) (e : AuxEntry) (he : e ∈ c.entries) (ha : e.stage.active = true)
    (ht : e.run.task = (c.st.s.tasks.getD ti default).id) : mergeOpen c ti = false := by
  have hp : pendingFor c (c.st.s.tasks.getD ti default).id = true :=
    List.any_eq_true.mpr ⟨e, he, by simp only [ha, ht, beq_self_eq_true, Bool.true_and]⟩
  simp only [mergeOpen, hp, Bool.not_true, Bool.false_and]

/-- **A sibling is unaffected.** The gate of a task with no pending or active entry is the core gate. -/
theorem sibling_gate (c : AuxCarrier) (ui : Nat) (h : pendingFor c (c.st.s.tasks.getD ui default).id = false) :
    mergeOpen c ui = (mergeAttested c.st ui).1 := by
  simp only [mergeOpen, h, Bool.not_false, Bool.true_and]

/-- A request leaves every other task's pending flag as it was. -/
theorem requestAux_pending_other (admit : AuxAdmit) (c : AuxCarrier) (r : AuxRequest) (id : String)
    (hne : r.task ≠ id) : pendingFor (requestAux admit c r) id = pendingFor c id := by
  rcases requestAux_entries admit c r with h | ⟨-, e, h, ht, -⟩
  · unfold pendingFor
    rw [h]
  · have hf : (e.run.task == id) = false := beq_eq_false_iff_ne.mpr (by rw [ht]; exact hne)
    unfold pendingFor
    rw [h, List.any_append]
    simp [hf]

/-- **Queued or waiting: the sibling's gate is unchanged.** A request that the runner does not give leaves the
stepping as it was, and the gate of every other task as it was. -/
theorem held_request_sibling_gate (admit : AuxAdmit) (c : AuxCarrier) (r : AuxRequest)
    (h : admit c.st.s c.entries r ≠ .give) (ui : Nat) (hne : r.task ≠ (c.st.s.tasks.getD ui default).id) :
    mergeOpen (requestAux admit c r) ui = mergeOpen c ui := by
  have hs := requestAux_held admit c r h
  have hp := requestAux_pending_other admit c r (c.st.s.tasks.getD ui default).id hne
  unfold mergeOpen
  rw [hs]
  rw [hp]

/-! ## The exact report -/

/-- **Exact report verdict and head.** A report that answers an entry has a pass or fail verdict. It names the entry's
exact identity. Its commit is the entry's tested head. Its read names the entry's task, ordinal, entry, tested head
and exact input heads. The entry is given or running, and not ordinary. -/
theorem answers_exact {e : AuxEntry} {r : Report} (h : answers e r = true) :
    (e.stage = .given ∨ e.stage = .running) ∧ e.read.head ≠ "" ∧
      (r.verdict = VerdictPass ∨ r.verdict = VerdictFail) ∧
      r.task = e.run.task ∧ r.role = e.run.role ∧ r.claim = e.run.claim ∧ r.entry = e.run.entry ∧
      r.commit = e.read.head ∧ r.read.task = e.run.task ∧ r.read.position = e.run.place ∧
      r.read.entry = e.run.entry ∧ r.read.head = e.read.head ∧ r.read.inputs = e.read.inputs := by
  simp only [answers, AuxRead.ordinary, relevantVerdict, Bool.and_eq_true, Bool.or_eq_true, Bool.not_eq_true',
    beq_iff_eq, beq_eq_false_iff_ne, and_assoc] at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12, h13⟩ := h
  exact ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12, h13⟩

/-- **Empty auxiliary head denotes ordinary.** No report answers an entry whose head is empty. -/
theorem ordinary_never_answers (e : AuxEntry) (r : Report) (h : e.read.head = "") : answers e r = false := by
  cases ha : answers e r
  · rfl
  · exact absurd h (answers_exact ha).2.1

/-- **An ordinary run cannot satisfy.** A report that names a run which the stepping held when the entry was given (an
ordinary run, an old row's run, or an earlier auxiliary run, each with its entry above 0) by its role and entry does not
answer the given entry. -/
theorem old_run_never_answers (s : State) (e : AuxEntry) (x : Run) (hx : x ∈ s.runs) (hp : 0 < x.entry)
    (r : Report) (hr : r.role = x.role) (he : r.entry = x.entry) : answers (givenEntry s e) r = false := by
  cases h : answers (givenEntry s e) r
  · rfl
  · obtain ⟨-, -, -, -, hrole, -, hentry, -⟩ := answers_exact h
    exact absurd (he.symm.trans hentry) (givenEntry_fresh s e x hx (hr.symm.trans hrole) hp)

theorem keepAll_frame (kept : List Attestation) :
    ∀ st : Stepping, (keepAll st kept).s.tasks = st.s.tasks ∧ (keepAll st kept).s.attests = st.s.attests := by
  induction kept with
  | nil => exact fun _ => ⟨rfl, rfl⟩
  | cons a rest ih => exact fun st => ih { st with s.evidence := putAttestation st.s.evidence a }

/-- A report that no entry answers changes nothing. -/
theorem completeAux_ignored (c : AuxCarrier) (r : Report) (h : ∀ e ∈ c.entries, answers e r = false) :
    (completeAux c r).1 = .ignored ∧ (completeAux c r).2 = c := by
  have hn : c.entries.find? (answers · r) = none :=
    List.find?_eq_none.mpr fun x hx => by simp [h x hx]
  refine ⟨?_, ?_⟩ <;> simp only [completeAux, hn]

/-- Only an answering report is not ignored. -/
theorem completeAux_answers (c : AuxCarrier) (r : Report) (h : (completeAux c r).1 ≠ .ignored) :
    ∃ e ∈ c.entries, answers e r = true := by
  cases hf : c.entries.find? (answers · r) with
  | none =>
    have hi : (completeAux c r).1 = .ignored := by simp only [completeAux, hf]
    exact absurd hi h
  | some e =>
    have hit := List.find?_some (p := fun x => answers x r) hf
    exact ⟨e, List.mem_of_find?_eq_some hf, hit⟩

/-- **Only a real failed verdict returns.** A completion writes no task unless its verdict is fail. -/
theorem completeAux_tasks (c : AuxCarrier) (r : Report) :
    (completeAux c r).2.st.s.tasks = c.st.s.tasks ∨ r.verdict = VerdictFail := by
  unfold completeAux
  split
  · exact Or.inl rfl
  · split
    · exact Or.inl rfl
    · split
      · exact Or.inl rfl
      · split
        · exact Or.inl rfl
        · split
          · rename_i hf
            exact Or.inr (beq_iff_eq.mp hf)
          · exact Or.inl ((keepAll_frame _ _).1)

/-- Mooting an exact stale result writes no stepping state or effect. -/
theorem completeAux_moots_stale {c : AuxCarrier} {r : Report} {e : AuxEntry}
    (answer : c.entries.find? (answers · r) = some e) (stale : auxInputsCurrent c.st.s e = false) :
    completeAux c r =
      (.mooted, { c with entries := replace c.entries e { e with stage := .mooted } }) := by
  simp only [completeAux, answer, stale, Bool.not_false, ↓reduceIte]

/-! ## Witnesses -/

namespace Witness

set_option maxRecDepth 100000

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "impl", implements := true }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "tester", attests := true }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- B: an implementation input, done at `hb`. -/
def inputB : Task :=
  { (default : Task) with id := "b", line := [implStep], «at» := 1, state := TaskDone, passedHead := "hb" }

/-- U: B's tester, done at `hu`, its work on main. -/
def testerU : Task :=
  { (default : Task) with id := "u", line := [testStep], «at» := 1, state := TaskDone, needs := ["b"],
                          passedHead := "hu", passedHeadOnMain := true }

/-- A: merges, needs U, waits at its merge's gate. -/
def mergerA : Task :=
  { (default : Task) with id := "a", line := [implStep, mergeStep], «at» := 1, state := TaskRunning,
                          wait := WaitAttestation, needs := ["u"], passedHead := "ha", joinedHead := "ha",
                          joinedInputs := [{ key := "b", head := "hb" }, { key := "head:a", head := "ha" },
                            { key := "u", head := "hu" }],
                          readCompared := [{ key := "b", head := "hb" }, { key := "u", head := "hu" }],
                          readComparedKnown := true }

/-- U's pass of B covers B's old head `old-hb`, so A's gate needs a new read of B by U, which cannot rejoin. U's
ordinary run is entry 1. -/
def stale : State :=
  { (default : State) with
    issue := "I", owner := "arch", attests := true, tasks := [mergerA, inputB, testerU],
    runs := [
      { (default : Run) with task := "a", place := 1, role := Implementer, claim := "impl", entry := 1, given := true },
      { (default : Run) with task := "u", place := 1, role := Tester, claim := "tester", entry := 1, given := true }],
    rows := [{ (default : Row) with
      task := "a", place := 1, role := Implementer, claim := "impl", commit := "ha", completed := 5 }],
    evidence := [{ (default : Attestation) with
      task := "b", attester := "u", position := 1, entry := 1,
      sourceHead := "old-hb", readHead := "hu", verdict := VerdictPass }] }

def bAt (head : String) : List Input := [{ key := "b", head }]

def staleSt : Stepping := { s := stale, effects := [], «at» := 10 }

/-- The actual final settle pass selects U's fresh auxiliary request. -/
def scheduled : AuxCarrier :=
  settleAux (fun _ _ _ => .give) { st := staleSt, entries := [] }

/-- U's report of entry `entry` at `commit`, its read of B at `inputs`. -/
def reportU (entry : Int64) (commit : String) (inputs : List Input) (verdict : String) : Report :=
  { (default : Report) with
    task := "u", role := Tester, claim := "tester", entry, commit, verdict,
    read := { task := "u", position := 1, entry, attempt := 0, head := commit, inputs } }

/-- Scheduling U moves no task and returns none: U is unchanged, and the stepping gains only `owe_task` and `open`, of
the fresh entry 2 (U's ordinary run holds entry 1), with `MovedBack` false. U is pending, and A's gate is its core
gate. -/
theorem on_main_attester_scheduled :
    scheduled.st.s.tasks = stale.tasks ∧
      scheduled.st.s.runs = stale.runs ∧ nextEntry scheduled.st.s Tester = 3 ∧
      scheduled.st.effects.map (·.kind) = [EffectOweTask, EffectOpen] ∧
      (scheduled.st.effects.getD 0 default).owe =
        { (default : Owe) with claim := "tester", role := Tester, task := "u", place := 1, phase := Testing,
                               entry := 2, movedBack := false } ∧
      scheduled.entries.map (·.stage) = [.given] ∧
      scheduled.entries.map (·.run.entry) = [2] ∧
      scheduled.entries.map (·.read) = [{ head := "hu", inputs := bAt "hb" }] ∧
      mergeOpen scheduled 2 = false ∧ mergeOpen scheduled 0 = (mergeAttested scheduled.st 0).1 := by
  decide +kernel

/-- A second settle keeps the same outstanding entry even though the gate still lacks its report. -/
theorem pending_repair_not_duplicated :
    let again := settleAux (fun _ _ _ => .give) { scheduled with st.effects := [] }
    again.entries = scheduled.entries ∧ again.st.effects = [] := by
  decide +kernel

/-- Only the exact entry, with a pass or fail verdict, the tested head and the exact typed read, answers. The ordinary
run's entry 1, another entry, another commit, B's old head, a `read` verdict, a queued entry and an ordinary entry do
not. -/
theorem only_the_exact_entry_answers :
    answers (scheduled.entries.getD 0 default) (reportU 2 "hu" (bAt "hb") VerdictPass) = true ∧
      answers (scheduled.entries.getD 0 default) (reportU 2 "hu" (bAt "hb") VerdictFail) = true ∧
      answers (scheduled.entries.getD 0 default) (reportU 1 "hu" (bAt "hb") VerdictPass) = false ∧
      answers (scheduled.entries.getD 0 default) (reportU 3 "hu" (bAt "hb") VerdictPass) = false ∧
      answers (scheduled.entries.getD 0 default) (reportU 2 "hu2" (bAt "hb") VerdictPass) = false ∧
      answers (scheduled.entries.getD 0 default) (reportU 2 "hu" (bAt "old-hb") VerdictPass) = false ∧
      answers (scheduled.entries.getD 0 default) (reportU 2 "hu" (bAt "hb") VerdictRead) = false ∧
      answers { scheduled.entries.getD 0 default with stage := .queued } (reportU 2 "hu" (bAt "hb") VerdictPass) =
        false ∧
      answers { scheduled.entries.getD 0 default with read := {} } (reportU 2 "" (bAt "hb") VerdictPass) = false := by
  decide +kernel

/-- The exact pass covers the gate's input: A's gate reads B at its current head from U at ordinal 1, which it did
not before. The entry is no longer pending, and no task is written. The ordinary run's report changes nothing. -/
theorem exact_pass_covers_the_gate_input :
    gateInputCovered scheduled.st.s mergerA testerU 1 "b" = false ∧
      (completeAux scheduled (reportU 2 "hu" (bAt "hb") VerdictPass)).1 = .passed ∧
      gateInputCovered (completeAux scheduled (reportU 2 "hu" (bAt "hb") VerdictPass)).2.st.s mergerA testerU 1 "b" =
        true ∧
      pendingFor (completeAux scheduled (reportU 2 "hu" (bAt "hb") VerdictPass)).2 "u" = false ∧
      (completeAux scheduled (reportU 2 "hu" (bAt "hb") VerdictPass)).2.st.s.tasks = stale.tasks ∧
      (completeAux scheduled (reportU 1 "hu" (bAt "hb") VerdictPass)).1 = .ignored ∧
      gateInputCovered (completeAux scheduled (reportU 1 "hu" (bAt "hb") VerdictPass)).2.st.s mergerA testerU 1 "b" =
        false := by
  decide +kernel

/-- A covered input whose head then moves is no longer covered: the evidence is of the old source head. -/
theorem moved_source_head_uncovers :
    let s := (completeAux scheduled (reportU 2 "hu" (bAt "hb") VerdictPass)).2.st.s
    gateInputCovered { s with tasks := s.tasks.set 1 { inputB with passedHead := "hb2" } } mergerA testerU 1 "b" =
      false := by
  decide +kernel

/-- The exact fail returns B by the ordinary return (its count raised) and leaves U as it was. -/
theorem exact_fail_returns_the_input :
    (completeAux scheduled (reportU 2 "hu" (bAt "hb") VerdictFail)).1 = .failed ["b"] ∧
      ((completeAux scheduled (reportU 2 "hu" (bAt "hb") VerdictFail)).2.st.s.tasks.getD 1 default).pass = 1 ∧
      (completeAux scheduled (reportU 2 "hu" (bAt "hb") VerdictFail)).2.st.s.tasks.getD 2 default = testerU := by
  decide +kernel

/-- A previously given entry still identifies its old read after B moves. The completion
carrier must distinguish entry identity from eligibility to return B at its new head. -/
def bMovedAfterGive : AuxCarrier :=
  { scheduled with st.s.tasks := scheduled.st.s.tasks.set 1 { inputB with passedHead := "hb2" } }

theorem earlier_entry_does_not_describe_current_b :
    (bMovedAfterGive.st.s.tasks.getD 1 default).passedHead = "hb2" ∧
    (bMovedAfterGive.entries.getD 0 default).read.inputs = bAt "hb" ∧
    answers (bMovedAfterGive.entries.getD 0 default) (reportU 2 "hu" (bAt "hb") VerdictFail) = true := by
  decide +kernel

#guard
  let after := (completeAux bMovedAfterGive (reportU 2 "hu" (bAt "hb") VerdictFail)).2
  (after.st.s.tasks.getD 1 default).pass == 0

/-- The old head's result must not increment the input's return counter. -/
theorem stale_failure_keeps_return_count :
    let before := bMovedAfterGive
    let after := (completeAux before (reportU 2 "hu" (bAt "hb") VerdictFail)).2
    (after.st.s.tasks.getD 1 default).pass = (before.st.s.tasks.getD 1 default).pass := by
  decide +kernel

-- A failure at B's old head leaves B alone and gives a fresh entry for its current head.
#guard
  let before := bMovedAfterGive
  let (outcome, after) := completeAux before (reportU 2 "hu" (bAt "hb") VerdictFail)
  let again := settleAux (fun _ _ _ => .give) { after with st.effects := [] }
  (decide (outcome = .mooted)) && (after.st.s.tasks == before.st.s.tasks) &&
    (after.st.s.evidence == before.st.s.evidence) && after.entries.all (fun e => !e.stage.active) &&
    again.entries.any (fun e => e.run.entry == 3 && e.read.inputs == bAt "hb2" && e.stage.active) &&
    (again.st.effects.map (·.kind) == [EffectReadInputs, EffectOweTask, EffectOpen])

/-- M merges at its gate with its work on main, so its core gate is open. N does the same. -/
def onMainMerger (id head : String) : Task :=
  { (default : Task) with
    id, line := [testStep, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
    needs := ["b"], passedHead := head, passedHeadOnMain := true }

def twoMerges : State :=
  { (default : State) with attests := true, tasks := [onMainMerger "m" "hm", inputB, onMainMerger "n" "hn"] }

def twoSt : Stepping := { s := twoMerges, effects := [], «at» := 10 }

def queuedOwn : AuxCarrier :=
  requestAux (fun _ _ _ => .queue) { st := twoSt, entries := [] } (requestOf twoSt 0 1 "hm" (bAt "hb"))

def waitingOwn : AuxCarrier := awaitAux queuedOwn "m" 1

def givenOwn : AuxCarrier := releaseAux waitingOwn "m" 1

def runningOwn : AuxCarrier := startAux givenOwn "m" 1

def reportM (verdict : String) : Report :=
  { (default : Report) with
    task := "m", role := Tester, claim := "tester", entry := 1, commit := "hm", verdict,
    read := { task := "m", position := 1, entry := 1, attempt := 0, head := "hm", inputs := bAt "hb" } }

def doneOwn : AuxCarrier := (completeAux runningOwn (reportM VerdictPass)).2

/-- **Queued own pending versus sibling unaffected.** M's own merge stays shut while its entry is queued, waiting,
given and running, though its core gate is open. N's gate stays its open core gate. No stage writes a task. The queued
request writes nothing of the stepping. The release owes the fresh entry 1 with `owe_task` and `open`. The exact pass
opens M's gate again. -/
theorem own_merge_waits_through_every_stage :
    queuedOwn.entries.map (·.stage) = [.queued] ∧ queuedOwn.st.s = twoMerges ∧ queuedOwn.st.effects = [] ∧
      waitingOwn.entries.map (·.stage) = [.waiting] ∧ givenOwn.entries.map (·.stage) = [.given] ∧
      runningOwn.entries.map (·.stage) = [.running] ∧ doneOwn.entries.map (·.stage) = [.completed] ∧
      (mergeAttested twoSt 0).1 = true ∧ (mergeAttested twoSt 2).1 = true ∧
      [queuedOwn, waitingOwn, givenOwn, runningOwn].all (fun c => !mergeOpen c 0 && mergeOpen c 2) = true ∧
      mergeOpen doneOwn 0 = true ∧ mergeOpen doneOwn 2 = true ∧
      [queuedOwn, waitingOwn, givenOwn, runningOwn, doneOwn].all (fun c => c.st.s.tasks == twoMerges.tasks) = true ∧
      givenOwn.st.effects.map (·.kind) = [EffectOweTask, EffectOpen] ∧
      givenOwn.entries.map (·.run.entry) = [1] ∧
      (givenOwn.st.effects.getD 0 default).owe.entry = 1 ∧
      (givenOwn.st.effects.getD 0 default).owe.movedBack = false := by
  decide +kernel

end Witness

/-- info: 'Workflow.AuxiliaryAttestation.runMoves_keeps_task' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms runMoves_keeps_task
/-- info: 'Workflow.AuxiliaryAttestation.old_run_never_answers' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms old_run_never_answers
/-- info: 'Workflow.AuxiliaryAttestation.merge_blocked' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms merge_blocked
/-- info: 'Workflow.AuxiliaryAttestation.answers_exact' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms answers_exact
/-- info: 'Workflow.AuxiliaryAttestation.Witness.on_main_attester_scheduled' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms Witness.on_main_attester_scheduled
/-- info: 'Workflow.AuxiliaryAttestation.abstractCarrier_onMainMove' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms abstractCarrier_onMainMove
/-- info: 'Workflow.AuxiliaryAttestation.completeAux_moots_stale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms completeAux_moots_stale

end AuxiliaryAttestation

end Workflow
