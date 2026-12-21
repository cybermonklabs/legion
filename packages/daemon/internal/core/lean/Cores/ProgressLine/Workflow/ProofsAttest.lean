import Cores.ProgressLine.Workflow.ProofsBase

namespace ProgressLine
open _root_.Workflow

/-!
# What the attestation group writes: `rejectedAttestation`, `returnAttested` and `settleAttestations`

The shapes `Proofs.lean` needs for the clauses of a valid report on an attesting plan (INFRA-6532
R9): what a round's rejection writes, what a return of failed inputs writes and tells, and what the
settle of the attestations does to each task. `ProofsBase.lean` holds the readings and the words
(`EvidenceOnly`, `forIn_invariant`, `bind_forIn_opt`) these use.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-! ## A round's rejection -/

/-- What `rejectedAttestation` writes: only evidence; nothing where it returns no work; and, where `t`'s own pull
request has not merged to main (LEGION 2026-12-17 22:52Z: no rejection returns a task whose own pull request merged to
main), no evidence and a return for a task that implements or a step that attests nothing. -/
theorem rejectedAttestation_shape (st : Stepping) (t : Task) (row : Row) :
    EvidenceOnly st (rejectedAttestation st t row).2 ∧
    ((rejectedAttestation st t row).1 = false → (rejectedAttestation st t row).2 = st) ∧
    (onMain t = false → (implements t = true ∨ attestedInputs st.s t t.«at» = []) →
      rejectedAttestation st t row = (true, st)) := by sorry

/-- What LEGION's rejection that returns nothing tells (2026-12-17 22:48Z (i)(b), (iii), (iv)): at most one role
message, to the reviewer's role. -/
def ReviewerTells (l : List Effect) : Prop :=
  l.length ≤ 1 ∧ ∀ f ∈ l, f.kind = EffectRoleMessage ∧ f.message.role = Reviewer

/-- A step that writes only the state's told records and its effect allocator, and appends only the reviewer's tell
(`ReviewerTells`). -/
def TellsOnly (st p : Stepping) : Prop :=
  (∃ told last, p.s = { st.s with told, lastEffect := last }) ∧
  (∃ msgs, p.effects = st.effects ++ msgs ∧ ReviewerTells msgs) ∧ p.«at» = st.«at»

theorem TellsOnly.refl (st : Stepping) : TellsOnly st st := by sorry

theorem TellsOnly.tasks {st p : Stepping} (h : TellsOnly st p) : p.s.tasks = st.s.tasks := by sorry

/-- `tellReviewerOnce` writes its told record and tells the reviewer by a role message, or does nothing. -/
theorem tellReviewerOnce_shape (st : Stepping) (t : Task) (row : Row) (other : Nat) (kind : String)
    (words : String → String → String) : TellsOnly st (tellReviewerOnce st t row other kind words) := by sorry

/-- `tellRejection` tells only (`TellsOnly`). -/
theorem tellRejection_shape (st : Stepping) (t : Task) (row : Row) (other : Nat) :
    TellsOnly st (tellRejection st t row other) := by sorry

theorem tellRejection_tasks (st : Stepping) (t : Task) (row : Row) (other : Nat) :
    (tellRejection st t row other).s.tasks = st.s.tasks := by sorry

/-- The round (`openRound`, LEGION 2026-12-17 23:07Z) writes only the effect allocator and appends its effect. -/
theorem openRound_state (st : Stepping) (ti : Nat) (w : StepRecord) :
    ∃ last, (openRound st ti w).s = { st.s with lastEffect := last } := by sorry

theorem openRound_tasks (st : Stepping) (ti : Nat) (w : StepRecord) : (openRound st ti w).s.tasks = st.s.tasks := by sorry

theorem openRound_owed (st : Stepping) (ti : Nat) (w : StepRecord) : (openRound st ti w).s.owed = st.s.owed := by sorry

/-! ## A return of failed inputs -/

/--
What `returnAttested` answers. The three readings `Proofs.lean` needs of its answer: it returns
nothing on a plan that does not attest, on an implementing task, or where the step attests no input;
it returns on an attesting plan's non-implementing task that attests inputs wherever some input failed,
whatever state each failed input is in (LEGION's decision of 2026-12-16 16:46Z: no failure of inputs
falls to `returnPlace`, so the task never runs again at the same failing head); and where no input
failed it returns nothing and leaves the step as it was, so the failure falls to `returnPlace`
(LEGION's decision of 2026-12-16 11:25Z).
-/
theorem returnAttested_answers (st : Stepping) (ti : Nat) (c : Handoff) :
    let T := st.s.tasks.getD ti default
    let failed := failedInputs st.s T T.«at»
      (entryRun st.s.runs T.id T.«at» (stepAt T T.«at»).1.role).1.entry
    ((st.s.attests = false ∨ implements T = true ∨ attestedInputs st.s T T.«at» = []) →
      returnAttested st ti c = (false, st)) ∧
    (st.s.attests = true → implements T = false → attestedInputs st.s T T.«at» ≠ [] → failed ≠ [] →
      (returnAttested st ti c).1 = true) ∧
    (st.s.attests = true → implements T = false → attestedInputs st.s T T.«at» ≠ [] → failed = [] →
      returnAttested st ti c = (false, st)) := by sorry

/-! ## The failed input an `owe_task` carries -/

theorem take_set_ge {α : Type} [Inhabited α] : ∀ (l : List α) (n i : Nat) (x : α), n ≤ i →
    (l.set i x).take n = l.take n
  := by sorry

/-- `oweFailedFrom` rewrites one effect at an index at or after `from`, so it keeps what came before
and the list's length. -/
theorem oweFailedFrom_prefix (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput) :
    ∃ m, oweFailedFrom effects from_ id why = effects.take from_ ++ m := by sorry

/-! ## Telling the head of a failed input -/

/-- What `tellInputHead` writes: nothing but the told set, and `EffectTell`s of the input it names. -/
def TellShape (st p : Stepping) (input source verdict head : String) : Prop :=
  p.s.tasks = st.s.tasks ∧ p.s.applied = st.s.applied ∧ p.s.issue = st.s.issue ∧ p.s.runs = st.s.runs ∧
    p.s.movedAt = st.s.movedAt ∧ p.s.evidence = st.s.evidence ∧
    ∃ m, p.effects = st.effects ++ m ∧
      ∀ f ∈ m, f.kind = EffectTell ∧
        f.tell.why = inputHeadWords input st.s.issue verdict head source f.tell.task

theorem tellShape_emit {st p : Stepping} {e : Effect} {input source verdict head : String} {told : Told}
    (h : TellShape st p input source verdict head) (hk : e.kind = EffectTell)
    (hw : e.tell.why = inputHeadWords input p.s.issue verdict head source e.tell.task) :
    TellShape st (emit { p with s.told := putTold p.s.told told } e).2 input source verdict head := by sorry

theorem tellInputHead_shape (st : Stepping) (input source verdict head : String) :
    TellShape st (tellInputHead st input source verdict head) input source verdict head := by sorry

/-! ## The tells of a return -/

/-- `forIn_invariant`, where the step may read that the element is one of the list's. -/
theorem forIn_invariant_mem {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β)) (P : β → Prop)
    (h0 : P init) (hs : ∀ a ∈ l, ∀ b, P b → P (ForInStep.run (f a b))) :
    P (forIn l init f) := by sorry

/-- What the tells of a list of failed inputs write. -/
def TellsShape (st p : Stepping) (t : Task) (l : List String) : Prop :=
  p.s.tasks = st.s.tasks ∧ p.s.applied = st.s.applied ∧ p.s.issue = st.s.issue ∧ p.s.runs = st.s.runs ∧
    p.s.movedAt = st.s.movedAt ∧ p.s.evidence = st.s.evidence ∧
    ∃ m, p.effects = st.effects ++ m ∧
      ∀ f ∈ m, f.kind = EffectTell ∧ ∃ id ∈ l,
        f.tell.why = inputHeadWords id st.s.issue "failed"
          (evidenceOf st.s.evidence id t.id t.«at»).1.readHead
          (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead f.tell.task

theorem tellsShape_step {st p : Stepping} {t : Task} {l : List String} {id : String} (hid : id ∈ l)
    (h : TellsShape st p t l) :
    TellsShape st (tellInputHead p id (evidenceOf p.s.evidence id t.id t.«at»).1.sourceHead "failed"
      (evidenceOf p.s.evidence id t.id t.«at»).1.readHead) t l := by sorry

theorem returnAttested_tells (st : Stepping) (t : Task) (l : List String) :
    TellsShape st (Id.run (forIn l st fun id p =>
      pure (ForInStep.yield (tellInputHead p id
        (evidenceOf p.s.evidence id t.id t.«at»).1.sourceHead "failed"
        (evidenceOf p.s.evidence id t.id t.«at»).1.readHead)))) t l := by sorry

/-! ## The running agents and the agent waits -/

/-- `forgetRunningAgent` changes only the running agents. -/
theorem forgetRunningAgent_eq (q : Stepping) (task : String) :
    ∃ ra, forgetRunningAgent q task = { q with s.runningAgents := ra } := by sorry

/-- The starts `waitAttestation` withdraws: those owed at the task's place and role. -/
abbrev waitMatch (t : Task) : Owed → Bool :=
  fun o => o.task == t.id && o.place == t.«at» && o.role == (stepAt t t.«at»).1.role

/-- `waitAttestation` whole: where the task does not yet wait for its attestation, the starts owed at its place and
role are withdrawn (their moots emitted, entry superseded), its occupant is forgotten and it waits; else nothing
changes. -/
theorem waitAttestation_spec (st : Stepping) (ti : Nat) :
    ∃ ra, waitAttestation st ti =
      if ((st.s.tasks.getD ti default).wait != WaitAttestation) = true then
        { s := { st.s with
            owed := st.s.owed.filter (fun o => !waitMatch (st.s.tasks.getD ti default) o),
            lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter (waitMatch (st.s.tasks.getD ti default))),
            runningAgents := ra,
            tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with wait := WaitAttestation } },
          effects := st.effects ++ emitted (mootOf st.s.issue Core.EntrySuperseded) st.s.lastEffect
            (st.s.owed.filter (waitMatch (st.s.tasks.getD ti default))),
          «at» := st.«at» }
      else st := by sorry

/-- `rememberRunningAgent` changes only the running agents. -/
theorem rememberRunningAgent_eq (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    ∃ ra, rememberRunningAgent q t step claim = { q with s.runningAgents := ra } := by sorry

/-- `rememberHeldRetroAgent` changes only the running agents. -/
theorem rememberHeldRetroAgent_eq (q : Stepping) (task : String) :
    ∃ ra, rememberHeldRetroAgent q task = { q with s.runningAgents := ra } := by sorry

/-- What `mootAgentTask` keeps: everything but the agent waits, the last effect's id and the effects it
appends. -/
def AgentMoots (q p : Stepping) : Prop :=
  ∃ ws L m, p.s = { q.s with agentWaiters := ws, lastEffect := L } ∧ p.effects = q.effects ++ m ∧ p.«at» = q.«at»

theorem agentMoots_eq_of {q p : Stepping} (h : AgentMoots q p) :
    ∃ ws L m, p = { q with s.agentWaiters := ws, s.lastEffect := L, effects := q.effects ++ m } := by sorry

theorem mootAgentTask_moots (q : Stepping) (task : String) (by_ : Core.Withdrawal) :
    AgentMoots q (mootAgentTask q task by_) := by sorry

theorem mootAgentTask_eq (q : Stepping) (task : String) (by_ : Core.Withdrawal) :
    ∃ ws L m, mootAgentTask q task by_ = { q with s.agentWaiters := ws, s.lastEffect := L, effects := q.effects ++ m } := by sorry

/-- The withdrawals of `task`'s held starts, numbered after `last`: one for each of its waits with an episode, in
order, by `by_`, or by `RunEnd` for a wait of another generation. -/
def startWithdrawals (issue : String) (generation : Int64) (task : String) (by_ : Core.Withdrawal) :
    Core.EffectID → List AgentWaiter → List Effect
  | _, [] => []
  | last, w :: ws =>
    if (w.task == task && w.episode != 0) = true then
      { (default : Effect) with
        id := last + 1, kind := EffectMoot,
        moot := { kind := "start", subject := agentWaitSubject issue w, episode := w.episode,
                  by_ := if w.generation != generation then Core.RunEnd else by_ } } ::
        startWithdrawals issue generation task by_ (last + 1) ws
    else startWithdrawals issue generation task by_ last ws

abbrev agentTaskStep (task : String) (by_ : Core.Withdrawal) (_ : AgentWaiter) (p : Stepping × Nat) :
    Id (ForInStep (Stepping × Nat)) :=
  let w := p.1.s.agentWaiters.getD p.2 default
  if (w.task != task) = true then pure (ForInStep.yield (p.1, p.2 + 1))
  else if (w.episode == 0) = true then pure (ForInStep.yield (removeAgentWait p.1 p.2, p.2))
  else pure (ForInStep.yield
    (mootAgentWait p.1 p.2 (if (w.generation != p.1.s.generation) = true then Core.RunEnd else by_), p.2))

/-- `mootAgentTask`'s loop runs once per wait of the list it started on, whatever it iterates, and the index it
carries is the number of waits it kept. -/
theorem mootAgentTask_loop (task : String) (by_ : Core.Withdrawal) :
    ∀ (rest xs pre : List AgentWaiter) (q : Stepping), xs.length = rest.length → q.s.agentWaiters = pre ++ rest →
      let ms := startWithdrawals q.s.issue q.s.generation task by_ q.s.lastEffect rest
      (forIn (m := Id) xs (q, pre.length) (agentTaskStep task by_)).1 =
        { q with
          s.agentWaiters := pre ++ rest.filter (·.task != task),
          s.lastEffect := q.s.lastEffect + Int64.ofNat ms.length,
          effects := q.effects ++ ms }
  := by sorry

/-- `mootAgentTask` drops every wait of `task` and withdraws, in order, the held start of each that has one. -/
theorem mootAgentTask_spec (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    let ms := startWithdrawals st.s.issue st.s.generation task by_ st.s.lastEffect st.s.agentWaiters
    mootAgentTask st task by_ = { st with
      s.agentWaiters := st.s.agentWaiters.filter (·.task != task),
      s.lastEffect := st.s.lastEffect + Int64.ofNat ms.length,
      effects := st.effects ++ ms } := by sorry

/-- `setAgentWaitFailure` changes only the agent waits. -/
theorem setAgentWaitFailure_eq (q : Stepping) (ep : Core.EffectID) (f : FailedInput) :
    ∃ ws, setAgentWaitFailure q ep f = { q with s.agentWaiters := ws } := by sorry

/-- One pass of the return's search, newest first, for the start of `id` it owed: a start that waits for
its agent carries `why` in its wait too, and the search stops at the first match. -/
abbrev markStep (id : String) (why : FailedInput) (e : Effect) (r : Stepping) : Id (ForInStep Stepping) :=
  if ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) = true then
    if (e.kind == EffectAwaitAgent) = true then pure (ForInStep.done (setAgentWaitFailure r e.id why))
    else pure (ForInStep.done r)
  else pure (ForInStep.yield r)

/-- The return's search of the effects after `from_`. -/
def markAgentWait (q : Stepping) (from_ : Nat) (id : String) (why : FailedInput) : Stepping :=
  Id.run (forIn (q.effects.drop from_).reverse q (markStep id why))

theorem markAgentWait_eq (q : Stepping) (from_ : Nat) (id : String) (why : FailedInput) :
    ∃ ws, markAgentWait q from_ id why = { q with s.agentWaiters := ws } := by sorry

end Workflow

end ProgressLine
