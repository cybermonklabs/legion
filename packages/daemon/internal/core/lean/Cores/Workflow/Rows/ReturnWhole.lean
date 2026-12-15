import Cores.Workflow.Rows.ReturnRule
import Cores.Workflow.Rows.StartsExact
import Cores.Workflow.Rows.CapTells
import Cores.Workflow.Rows.OpenSpec
import Cores.Workflow.Rows.CapDoc

/-!
# Row 5, whole: the return's start exactly, the open of its obligation, and the cap's effects in order

The re-checks of `ReturnRule` (`Faults/ReviewReturnSol.lean`, `Faults/ReviewReturnRecipientsSol.lean`) and of the
first `ReturnWhole` (`Faults/ReviewReturnWholeSol.lean`, `Faults/ReviewReturnOrderSol.lean`) built step functions
that meet them while owing a start at the wrong place, role, claim or entry, owing it twice, changing the cap's roles
or text, telling one more agent, opening the start's obligation with the wrong kind, subject, owner, bound or
deadline, or putting the cap's effects in another order. `ReturnWhole` adds to `ReturnRule`:

- the return owes exactly one start of the task and none of any other task;
- that start carries every field the rule names (`specOf`: place, role, claim and phase of the destination's
  step, moved back, the carried report, the move's reason, an `owe_task`'s next entry of the role);
- the return keeps every effect before it, and each `owe_task` or `await_agent` it adds is followed at once by
  the open doc.go words for it (`OpensRight`, `Rows/OpenSpec.lean`): kind, subject, episode, owner, bound, until;
- the effects of the cap's kinds it adds are, in order and up to their ids, the ones doc.go names
  (`capTellsDoc`): where the round is counted at the cap, the post of the cap's message where the cap is first
  told, the owner's notice, then a tell to each agent the cap prompts; otherwise none.

`return_whole` proves it of the copy's `returnWork`. `ReturnExactR2` is the statement the second re-check read;
`returnExact_r2` proves `ReturnExact` implies it, so every step function that statement refused stays refused.
-/

namespace Workflow.Rows.ReturnRule

open Workflow Workflow.Rows Workflow.Rows.FailedFix Workflow.Rows.HeadFailed

set_option linter.unusedSimpArgs false

/-- The round the return counts reaches the cap: the rule counts it, no merge-forward is open for the head,
and the rounds counted less the conflict rounds reach a positive cap. -/
def CapDue (st : Stepping) (T : Task) (rt : Int64) (round : Bool) : Prop :=
  Counts T rt round ∧ openMergeForHead st.s.pullRequest = false ∧
    (st.s.roundCap > 0 && T.rounds + 1 - T.conflictRounds >= st.s.roundCap) = true

/-! ## The cap's effects, from doc.go -/

/-- The texts of the cap's effects for a round of `T` that prompts `agents`: the post's body, the notice's why and
the tell's why. doc.go says what they name (the cap reached, the rounds counted and not, the agents prompted) but
gives no words, so these are the copy's word functions, which the Go comparison test holds equal to Go's
`words_review.go`. -/
def capWords (s : State) (T : Task) (agents : List CapAgent) : String × String × String :=
  let counted := T.rounds + 1 - T.conflictRounds
  let message := capReachedWords s.roundCap counted T.conflictRounds ++ capPromptedWords T agents
  (message ++ taskSentence T, taskLabel T ++ message ++ " " ++ stalledWorkWords,
    capPromptWords s.issue T s.roundCap counted agents)

/-- doc.go lines 754-762, in the order of lines 352-356 ("posts the cap's message, tells the owner pr-blocked and
prompts the agents"): what a round of `T`, ended at place `p` and counted at the cap of `s`, adds. Where `T`'s
CapTold is not `s`'s RoundCap, the cap's message is posted on the issue (`post`: Message.Body); at every such round,
notice pr-blocked of `T` at `p` to the Owner; and where CapTold changed, a tell of the cap's prompt to the claim of
each agent the cap prompts (`docCapAgents`), of its role, on `T`. No other field is set; the texts are `capWords`'. -/
def capTellsDoc (s : State) (T : Task) (p : Int64) : List Effect :=
  let first := T.capTold != s.roundCap
  let agents := if first then docCapAgents s T else []
  let words := capWords s T agents
  (if first then [{ (default : Effect) with kind := EffectPost, message := { (default : Message) with body := words.1 } }]
   else []) ++
  [{ (default : Effect) with
      kind := EffectNotice
      notice := { (default : Notice) with
        to := s.owner, kind := NoticePullRequestBlocked, task := T.id, place := p, why := words.2.1 } }] ++
  agents.map fun a => { (default : Effect) with
    kind := EffectTell, tell := { claim := a.claim, role := a.role, task := T.id, why := words.2.2 } }

/-! ## The statement -/

/-- What `ReturnRule` leaves free of the start, of its open and of the cap's effects. `added` is what the return
adds to the effects. -/
def ReturnExact (rw : ReturnFn) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (round : Bool) (ended : Notice)
    (worked : StepRecord),
    ti < st.s.tasks.length → (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti →
    implements (st.s.tasks.getD ti default) = true →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (st.s.tasks.getD ti default).line.length < 2 ^ 62 → ImplementsAtSteps (st.s.tasks.getD ti default) →
    Working (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» →
    (0 < rt → Working (st.s.tasks.getD ti default) rt) →
    let T := st.s.tasks.getD ti default
    let out := rw st ti rt c reason round ended worked
    let d := (out.s.tasks.getD ti default).«at»
    let added := out.effects.drop st.effects.length
    (∀ i, starts i out = starts i st + one T.id i) ∧
    count (wrongStart (specOf st.s { T with «at» := d } c reason)) out =
      count (wrongStart (specOf st.s { T with «at» := d } c reason)) st ∧
    st.effects <+: out.effects ∧
    OpensRight st.s.issue st.s.owner added ∧
    ((ended.kind == NoticePullRequestBlocked) = false →
      (CapDue st T rt round →
        (added.filter isCap).map (fun e => { e with id := 0 }) = capTellsDoc st.s T T.«at») ∧
      (¬ CapDue st T rt round → added.filter isCap = []))

/-- Row 5 and R7, whole. -/
def ReturnWhole (rw : ReturnFn) : Prop := ReturnRule rw ∧ ReturnExact rw

/-- The statement the second re-check read (`review-model-sol.md`, "Rule 1 re-check 2"): each owed start followed
by an open of its episode, and the cap's effects by their count and the copy's `capTells` each somewhere. -/
def ReturnExactR2 (rw : ReturnFn) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (round : Bool) (ended : Notice)
    (worked : StepRecord),
    ti < st.s.tasks.length → (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti →
    implements (st.s.tasks.getD ti default) = true →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (st.s.tasks.getD ti default).line.length < 2 ^ 62 → ImplementsAtSteps (st.s.tasks.getD ti default) →
    Working (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» →
    (0 < rt → Working (st.s.tasks.getD ti default) rt) →
    let T := st.s.tasks.getD ti default
    let out := rw st ti rt c reason round ended worked
    let d := (out.s.tasks.getD ti default).«at»
    (∀ i, starts i out = starts i st + one T.id i) ∧
    count (wrongStart (specOf st.s { T with «at» := d } c reason)) out =
      count (wrongStart (specOf st.s { T with «at» := d } c reason)) st ∧
    (OpensAfter st.effects → OpensAfter out.effects) ∧
    ((ended.kind == NoticePullRequestBlocked) = false →
      (CapDue st T rt round →
        count isCap out = count isCap st + (capTells st.s { T with wait := "", «at» := d, pass := T.pass + 1 } T.«at»).length ∧
        ∀ e ∈ capTells st.s { T with wait := "", «at» := d, pass := T.pass + 1 } T.«at», ∃ i, { e with id := i } ∈ out.effects) ∧
      (¬ CapDue st T rt round → count isCap out = count isCap st))

/-- Row 5 and R7 as the second re-check read them. -/
def ReturnWholeR2 (rw : ReturnFn) : Prop := ReturnRule rw ∧ ReturnExactR2 rw

/-! ## The copy's cap tells are doc.go's -/

theorem promptedFrom_congr (s : State) {t u : Task} (h : t.id = u.id) :
    ∀ j l, promptedFrom s t j l = promptedFrom s u j l
  | _, [] => rfl
  | j, step :: rest => by
    have hc : ∀ p, promptClaim s t p step = promptClaim s u p step := fun p => by
      unfold promptClaim; rw [h]
    simp only [promptedFrom, hc, promptedFrom_congr s h (j + 1) rest]

/-- The agents the cap prompts read only the task's id and line. -/
theorem docCapAgents_congr (s : State) {t u : Task} (h1 : t.id = u.id) (h2 : t.line = u.line) :
    docCapAgents s t = docCapAgents s u := by
  unfold docCapAgents
  rw [h2, promptedFrom_congr s h1]

/-- The cap's words read only the task's id and line. -/
theorem capWords_congr {t u : Task} (h1 : t.id = u.id) (h2 : t.line = u.line) (A : List CapAgent) :
    capPromptedWords t A = capPromptedWords u A ∧ taskSentence t = taskSentence u ∧ taskLabel t = taskLabel u ∧
      ∀ i v c, capPromptWords i t v c A = capPromptWords i u v c A := by
  refine ⟨by unfold capPromptedWords; rw [h1], by unfold taskSentence; rw [h1], by unfold taskLabel; rw [h1],
    fun i v c => ?_⟩
  unfold capPromptWords capRemedy isStepPlace stepAt
  simp only [h1, h2]

/-- The copy's list of the cap's tells for `U`, a task with `T`'s id, line and counts, is doc.go's for `T`, for a
line of fewer than `2 ^ 62` steps. -/
theorem capTells_doc (s : State) (T U : Task) (p : Int64) (hN : T.line.length < 2 ^ 62) (hid : U.id = T.id)
    (hl : U.line = T.line) (hr : U.rounds = T.rounds) (hc : U.conflictRounds = T.conflictRounds)
    (ht : U.capTold = T.capTold) : capTells s U p = capTellsDoc s T p := by
  have hA : capAgents s { U with rounds := U.rounds + 1, capTold := s.roundCap } = docCapAgents s T := by
    rw [capAgents_doc _ _ (by show U.line.length < _; rw [hl]; exact hN)]
    exact docCapAgents_congr s hid hl
  have hw := fun A => capWords_congr (t := { U with rounds := U.rounds + 1, capTold := s.roundCap }) (u := T) hid hl A
  have h1 := fun A => (hw A).1
  have h2 := (hw []).2.1
  have h3 := (hw []).2.2.1
  have h4 := fun A => (hw A).2.2.2
  have h0 : capPromptedWords T [] = "" := by simp [capPromptedWords]
  unfold capTells capTellsDoc capWords
  dsimp only
  rw [hA]
  simp only [h1, h2, h3, h4]
  rw [ht, hr, hc, hid]
  cases hf : (T.capTold != s.roundCap)
  · simp only [hf, Bool.false_eq_true, ↓reduceIte, h0]
  · simp only [hf, ↓reduceIte]

/-- info: 'Workflow.Rows.ReturnRule.capTells_doc' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms capTells_doc

theorem capTellsDoc_ids (s : State) (T : Task) (p : Int64) :
    (capTellsDoc s T p).map (fun e => { e with id := 0 }) = capTellsDoc s T p := by
  unfold capTellsDoc
  dsimp only
  split <;> simp <;> first | rfl | exact ⟨rfl, fun _ _ => rfl⟩

/-! ## The opens of what a return adds -/

/-- `l` is `pre` and more, each `owe_task` and `await_agent` among the more followed at once by its open as doc.go
words it. -/
def OpensPast (issue owner : String) (pre l : List Effect) : Prop :=
  ∃ m, l = pre ++ m ∧ OpensRight issue owner m

theorem opensPast_refl (issue owner : String) (pre : List Effect) : OpensPast issue owner pre pre :=
  ⟨[], (List.append_nil _).symm, fun _ _ he _ => by simp at he⟩

theorem opensPast_append {issue owner : String} {pre l : List Effect} (e : Effect) (h : OpensPast issue owner pre l)
    (hk : ¬(e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent)) : OpensPast issue owner pre (l ++ [e]) := by
  obtain ⟨m, rfl, hm⟩ := h
  exact ⟨m ++ [e], List.append_assoc _ _ _, opensRight_append _ _ _ _ hm hk⟩

theorem opensPast_append_open {issue owner : String} {pre l : List Effect} (e o : Effect)
    (h : OpensPast issue owner pre l) (ho : OpenRight issue owner e o) :
    OpensPast issue owner pre (l ++ [e] ++ [o]) := by
  obtain ⟨m, rfl, hm⟩ := h
  exact ⟨m ++ [e] ++ [o], by simp only [List.append_assoc], opensRight_append_open _ _ _ _ _ hm ho⟩

/-- `st` is of issue `issue` and Owner `owner`, and its effects are `pre` and more whose starts are opened as doc.go
says. -/
abbrev OpensSince (issue owner : String) (pre : List Effect) (st : Stepping) : Prop :=
  st.s.issue = issue ∧ st.s.owner = owner ∧ OpensPast issue owner pre st.effects

theorem opensSince_emit {issue owner : String} {pre : List Effect} (st : Stepping) (e : Effect)
    (hk : ¬(e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent)) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (emit st e).2 :=
  ⟨h.1, h.2.1, opensPast_append _ h.2.2 hk⟩

theorem opensSince_owe {issue owner : String} {pre : List Effect} (st : Stepping) (o : Owe)
    (h : OpensSince issue owner pre st) : OpensSince issue owner pre (owe st EffectOweTask o) := by
  obtain ⟨rfl, rfl, hr⟩ := h
  exact ⟨rfl, rfl, opensPast_append_open _ _ hr
    ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl, rfl⟩,
      fun hk => absurd hk (show EffectOweTask ≠ EffectAwaitAgent by decide)⟩⟩

theorem opensSince_tellEnded {issue owner : String} {pre : List Effect} (st : Stepping) (n : Notice)
    (h : OpensSince issue owner pre st) : OpensSince issue owner pre (tellEnded st n) := by
  unfold tellEnded
  split
  · exact opensSince_emit _ _ (by simp [EffectNotice, EffectOweTask, EffectAwaitAgent]) h
  · exact h

theorem opensSince_mootOwed {issue owner : String} {pre : List Effect} (st : Stepping) (m : Owed → Bool)
    (by_ : Core.Withdrawal) (h : OpensSince issue owner pre st) : OpensSince issue owner pre (mootOwed st m by_) := by
  unfold mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun q => OpensSince issue owner pre q.1) h
      (fun o q hq => by
        split
        · exact hq
        · exact opensSince_emit _ _ (by simp [EffectMoot, EffectOweTask, EffectAwaitAgent]) hq)

theorem opensSince_mootAgentTask {issue owner : String} {pre : List Effect} (st : Stepping) (task : String)
    (by_ : Core.Withdrawal) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (mootAgentTask st task by_) := by
  unfold mootAgentTask
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun q => OpensSince issue owner pre q.1) h ?_
  intro _ q hq
  split
  · exact hq
  · split
    · exact hq
    · show OpensSince issue owner pre (removeAgentWait (emit q.1 _).2 q.2)
      exact opensSince_emit _ _ (by simp [EffectMoot, EffectOweTask, EffectAwaitAgent]) hq

theorem opensSince_waitAgent {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task) (step : LineStep)
    (start : Owe) (since : Core.Time) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (waitAgent st t step start since) := by
  have h1 := opensSince_mootAgentTask st t.id Core.EntrySuperseded h
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize mootAgentTask st t.id Core.EntrySuperseded = q at h1 ⊢
  obtain ⟨rfl, rfl, hr⟩ := h1
  exact ⟨rfl, rfl, opensPast_append_open _ _ hr
    ⟨rfl, rfl, rfl, rfl, fun hk => absurd hk (show EffectAwaitAgent ≠ EffectOweTask by decide),
      fun _ => ⟨rfl, rfl, rfl⟩⟩⟩

theorem opensSince_forget {issue owner : String} {pre : List Effect} (st : Stepping) (task : String)
    (h : OpensSince issue owner pre st) : OpensSince issue owner pre (forgetRunningAgent st task) := by
  unfold forgetRunningAgent
  split
  · exact h
  · dsimp only
    split <;> exact h

theorem opensSince_remember {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task) (step : LineStep)
    (claim : String) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (rememberRunningAgent st t step claim) := by
  unfold rememberRunningAgent
  split <;> exact h

theorem opensSince_rememberHeld {issue owner : String} {pre : List Effect} (st : Stepping) (task : String)
    (h : OpensSince issue owner pre st) : OpensSince issue owner pre (rememberHeldRetroAgent st task) := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first | exact h | exact opensSince_remember _ _ _ _ h

theorem opensSince_ite {issue owner : String} {pre : List Effect} {c : Prop} [Decidable c] {a b : Stepping}
    (ha : OpensSince issue owner pre a) (hb : OpensSince issue owner pre b) :
    OpensSince issue owner pre (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- `opens_in` (`Rows/OpenSpec.lean`) for `OpensSince`. -/
macro "opens_since" : tactic =>
  `(tactic| repeat' (first
    | with_reducible assumption
    | with_reducible refine opensSince_ite ?_ ?_
    | with_reducible refine opensSince_emit _ _ (by simp [EffectNotice, EffectMoot, EffectTakeMerge,
        EffectTellCloseHolds, EffectAwaitChildren, EffectOweTask, EffectAwaitAgent]) ?_
    | with_reducible refine opensSince_tellEnded _ _ ?_
    | with_reducible refine opensSince_owe _ _ ?_
    | with_reducible refine opensSince_mootOwed _ _ _ ?_
    | with_reducible refine opensSince_mootAgentTask _ _ _ ?_
    | with_reducible refine opensSince_waitAgent _ _ _ _ _ ?_
    | with_reducible refine opensSince_remember _ _ _ _ ?_
    | with_reducible refine opensSince_rememberHeld _ _ ?_
    | dsimp only))

theorem opensSince_takeMerge {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task) (step : LineStep)
    (claim : String) (ended : Notice) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (takeMerge st t step claim ended) := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens_since

theorem opensSince_awaitChildren {issue owner : String} {pre : List Effect} (st : Stepping) (ti : Nat) (t : Task)
    (mb : Bool) (c : Handoff) (ended : Notice) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (awaitChildren st ti t mb c ended) := by
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens_since

theorem opensSince_holdRetro {issue owner : String} {pre : List Effect} (st : Stepping) (ti : Nat) (t : Task)
    (hold : RetroHold) (ended : Notice) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (holdRetro st ti t hold ended) := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens_since

theorem opensSince_holdsStart {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task) (mb : Bool)
    (c : Handoff) (ended : Notice) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (holdsStart st t mb c ended).2 := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first
    | exact h
    | exact opensSince_holdRetro _ _ _ _ _ h
    | exact opensSince_awaitChildren _ _ _ _ _ _ h

theorem opensSince_enterReady {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task) (step : LineStep)
    (claim : String) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool)
    (failed : FailedInput) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (enterReady st t step claim mb c reason ended fromAgent failed) := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens_since
  all_goals
    refine opensSince_takeMerge _ _ _ _ _ ?_
    opens_since

/-- Entering a task keeps the issue, its Owner and the effects before it, and opens each start it adds as doc.go
words it. -/
theorem opensSince_enter {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task) (mb : Bool)
    (c : Handoff) (reason : String) (ended : Notice) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (enter st t mb c reason ended) := by
  have h1 := opensSince_holdsStart (forgetRunningAgent st t.id) t mb c ended (opensSince_forget _ _ h)
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c ended = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  opens_since
  refine opensSince_enterReady _ _ _ _ _ _ _ _ _ _ ?_
  opens_since

/-- info: 'Workflow.Rows.ReturnRule.opensSince_enter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms opensSince_enter

/-! ## Marking the rerun's start fresh, and the tells' loop -/

theorem oweFreshFrom_at (l : List Effect) (fr : Nat) (id : String) :
    (oweFreshFrom l fr id).1 = l ∨
      ∃ j, fr ≤ j ∧ (oweFreshFrom l fr id).1 = l.set j { l.getD j default with owe.fresh := true } := by
  unfold oweFreshFrom
  simp only [Id.run_bind]
  split
  · exact Or.inl rfl
  · rename_i at_ heq
    have hge : fr ≤ at_ := by
      refine (forIn_inv l (none, 0) _ (fun q : Option Nat × Nat => ∀ i, q.1 = some i → fr ≤ i)
        (fun i h => by cases h) ?_) at_ heq
      intro e q hq
      split
      · rename_i hc
        intro i hi
        simp only [Bool.and_eq_true, decide_eq_true_eq] at hc
        simp only [ForInStep.val, pure, Option.some.injEq] at hi
        exact hi ▸ hc.1.1
      · exact hq
    exact Or.inr ⟨at_, hge, rfl⟩

/-- Marking the last start of `id` fresh from `pre.length` on keeps `pre` and, of what follows it, rewrites one
effect's `owe.fresh` alone. -/
theorem markFresh_past (x : Stepping) (pre m : List Effect) (id : String) (hx : x.effects = pre ++ m) :
    ∃ m', (markFresh x pre.length id).effects = pre ++ m' ∧
      (∀ issue owner, OpensRight issue owner m → OpensRight issue owner m') ∧
      (∀ p : Effect → Bool, (∀ e : Effect, p { e with owe.fresh := true } = p e) → m'.countP p = m.countP p) ∧
      (markFresh x pre.length id).s.issue = x.s.issue ∧ (markFresh x pre.length id).s.owner = x.s.owner := by
  obtain ⟨ws, cw, hm⟩ := markFresh_eq x pre.length id
  rw [hm]
  dsimp only
  rcases oweFreshFrom_at x.effects pre.length id with h | ⟨j, hj, h⟩
  · rw [h, hx]
    exact ⟨m, rfl, fun _ _ h => h, fun _ _ => rfl, rfl, rfl⟩
  · have hg : (pre ++ m).getD j default = m.getD (j - pre.length) default := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_append_right hj, ← List.getD_eq_getElem?_getD]
    rw [h, hx, List.set_append, ite_eq_right (by omega), hg]
    refine ⟨_, rfl, fun issue owner hr => ?_, fun p hp => countP_set_same p m _ _ (hp _), rfl, rfl⟩
    refine opensRight_set _ _ _ _ _ hr ?_
    intro y hy
    rw [List.getD_eq_getElem?_getD, hy]
    exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem opensSince_tellsLoop {issue owner : String} {pre : List Effect} (tells : List Effect) (hq : Quiet tells) :
    ∀ x, OpensSince issue owner pre x → OpensSince issue owner pre (tellsLoop tells x) := by
  induction tells with
  | nil => intro x h; exact h
  | cons e rest ih =>
    intro x h
    rw [tellsLoop_cons]
    refine ih (fun f hf => hq f (List.mem_cons_of_mem _ hf)) _ (opensSince_emit _ _ ?_ h)
    rcases hq e List.mem_cons_self with h1 | h1 | h1 <;>
      simp [h1, EffectPost, EffectNotice, EffectTell, EffectOweTask, EffectAwaitAgent]

/-- The tells' loop adds the tells in order, each with a new id. -/
theorem tellsLoop_added : ∀ (tells : List Effect) (x : Stepping),
    ∃ T, (tellsLoop tells x).effects = x.effects ++ T ∧
      T.map (fun e => { e with id := 0 }) = tells.map (fun e => { e with id := 0 })
  | [], x => ⟨[], by simp [tellsLoop, Id.run]; rfl, rfl⟩
  | e :: rest, x => by
    obtain ⟨T, hT, hm⟩ := tellsLoop_added rest (emit x e).2
    rw [tellsLoop_cons]
    refine ⟨{ e with id := x.s.lastEffect + 1 } :: T, by rw [hT]; simp [emit], ?_⟩
    rw [List.map_cons, List.map_cons, hm]

/-! ## Ids, quiet effects, and `OpensAfter` through a return's tail, which other rows read -/

theorem opensAfter_tellsLoop (tells : List Effect) (hq : Quiet tells) :
    ∀ (x : Stepping), OpensAfter x.effects → OpensAfter (tellsLoop tells x).effects := by
  induction tells with
  | nil => intro x h; exact h
  | cons e rest ih =>
    intro x h
    rw [tellsLoop_cons]
    refine ih (fun f hf => hq f (List.mem_cons_of_mem _ hf)) _ (opensAfter_emit _ _ ?_ h)
    rcases hq e List.mem_cons_self with h1 | h1 | h1 <;>
      simp [h1, EffectPost, EffectNotice, EffectTell, EffectOweTask, EffectAwaitAgent]

theorem isStart_id (i : String) (e : Effect) (k : Core.EffectID) : isStart i { e with id := k } = isStart i e := rfl

theorem wrongStart_id (sp : StartSpec) (e : Effect) (k : Core.EffectID) :
    wrongStart sp { e with id := k } = wrongStart sp e := rfl

theorem isCap_id (e : Effect) (k : Core.EffectID) : isCap { e with id := k } = isCap e := rfl

theorem quiet_wrong (sp : StartSpec) {e : Effect}
    (h : e.kind = EffectPost ∨ e.kind = EffectNotice ∨ e.kind = EffectTell) : wrongStart sp e = false := by
  simp [wrongStart, quiet_start sp.task h]

theorem opensAfter_markFresh (st : Stepping) (owed : Nat) (id : String) (h : OpensAfter st.effects) :
    OpensAfter (markFresh st owed id).effects := by
  obtain ⟨ws, cw, hm⟩ := markFresh_eq st owed id
  rw [hm]
  exact opensAfter_oweFreshFrom _ _ _ h

/-- What a return writes after its entry keeps every owed start followed at once by its obligation. -/
theorem opensAfter_rerunTail (E : Stepping) (owed : Nat) (id : String) (t : Task) (again : Bool)
    (tells : List Effect) (hq : Quiet tells) (h : OpensAfter E.effects) :
    OpensAfter (rerunTail E owed id t again tells).effects := by
  have hQ : Quiet (tells ++ (rerunTells E.s t again).2) := fun e he => by
    rcases List.mem_append.mp he with he | he
    · exact hq e he
    · exact rerunTells_quiet E.s t again e he
  unfold rerunTail
  refine opensAfter_tellsLoop _ hQ _ ?_
  split
  · exact opensAfter_markFresh E owed id h
  · exact h

/-! ## The theorem -/

theorem filter_cap_map (l : List Effect) :
    (l.filter isCap).map (fun e => { e with id := 0 }) = (l.map (fun e => { e with id := 0 })).filter isCap := by
  rw [List.filter_map]
  rfl

theorem return_exact : ReturnExact returnWork := by
  intro st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  simp only []
  generalize hTdef : st.s.tasks.getD ti default = T at himp hok hN hsteps hw hwrt hfirst
  obtain ⟨hspec, hne, -, -, -⟩ := returnPlace_spec T rt hok hN
  have heq := returnWork_eq st ti rt c reason round ended worked (by rw [hTdef]; exact defectOf_implements rt himp)
    (returnAttested_implements c round (by rw [hTdef]; exact himp)) (by rw [hTdef]; exact hne)
  rw [hTdef] at heq
  let P := returnPlace T rt
  let T2 : Task := { T with wait := "", «at» := P.1, pass := T.pass + 1,
                            reruns := if (P.1 == T.«at») = true then T.reruns + 1 else 0 }
  let ct := if (round || P.2) = true then countRound st.s T2 st.s.pullRequest T.«at» else (T2, [])
  let w : StepRecord := { worked with result := ResultFailed, returnedTo := P.1 }
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks ti ct.1 }
  let E := enter st1 ct.1 true c reason ended
  let R := rerunTells E.s ct.1 (P.1 == T.«at»)
  let M := if R.1 = true then markFresh E st.effects.length ct.1.id else E
  let L := rerunTail E st.effects.length ct.1.id ct.1 (P.1 == T.«at») ct.2
  have hL : L = tellsLoop (ct.2 ++ R.2) M := rfl
  let endE : Effect := { (default : Effect) with kind := EffectEndStep, step := w }
  have hout : returnWork st ti rt c reason round ended worked = (emit L endE).2 := heq
  rw [hout]
  have hct : ct.1.id = T.id ∧ ct.1.«at» = P.1 ∧ ct.1.line = T.line ∧ Quiet ct.2 := by
    by_cases hc : (round || P.2) = true
    · have hk := countRound_key st.s T2 st.s.pullRequest T.«at»
      have hct : ct = countRound st.s T2 st.s.pullRequest T.«at» := by simp only [ct, hc, ↓reduceIte]
      rw [hct]
      exact ⟨hk.1, hk.2.1, hk.2.2.2.2, countRound_tells st.s T2 st.s.pullRequest T.«at»⟩
    · have hct : ct = (T2, []) := by simp only [ct, hc, Bool.false_eq_true, ↓reduceIte]
      rw [hct]
      exact ⟨rfl, rfl, rfl, fun e he => by cases he⟩
  obtain ⟨hcid, hcat, hcline, hq⟩ := hct
  have hwd : Working T P.1 := working_dest T rt P.1 hsteps hN hw hwrt hspec
  have hs : stepAt ct.1 ct.1.«at» = stepAt T P.1 := by
    rw [hcat, stepAt_congr hcline]
  -- the task entered is the one written at its index
  have hids : st1.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put (by rw [hcid, hTdef])
  have hidx : (taskIndex st1.s.tasks ct.1.id).1 = ti := by rw [taskIndex_of_ids _ hids, hcid]; exact hfirst
  have hget : st1.s.tasks.getD ti default = ct.1 := by
    show (putTask st.s.tasks ti ct.1).getD ti default = ct.1
    simp [putTask, List.getD_eq_getElem?_getD, hti]
  have hk : key ct.1 = key (st1.s.tasks.getD (taskIndex st1.s.tasks ct.1.id).1 default) := by rw [hidx, hget]
  have ha : (stepAt ct.1 ct.1.«at»).1.phase ≠ Accepting := by rw [hs]; exact hwd.1
  have hr : (stepAt ct.1 ct.1.«at»).1.phase ≠ Retro := by rw [hs]; exact hwd.2.1
  have hm : (stepAt ct.1 ct.1.«at»).1.phase ≠ Merging := by rw [hs]; exact hwd.2.2
  -- the destination the output names
  have hframe := enter_frame st1 ct.1 true c reason ended hk
  rw [hidx] at hframe
  have hLt : L.s.tasks = E.s.tasks := rerunTail_tasks _ _ _ _ _ _
  have hd : ((emit L endE).2.s.tasks.getD ti default).«at» = P.1 := by
    have := hframe.key_eq ti
    rw [hget] at this
    simp only [key, Prod.mk.injEq] at this
    rw [emit_tasks, hLt]
    exact this.2.1.trans hcat
  rw [hd]
  have hspecEq : specOf st.s { T with «at» := P.1 } c reason = specOf st1.s ct.1 c reason := by
    unfold specOf nextEntry
    rw [hcid, hcat, stepAt_congr (show ct.1.line = ({ T with «at» := P.1 } : Task).line from hcline)]
  rw [hspecEq]
  have hendStart : ∀ i, isStart i { endE with id := L.s.lastEffect + 1 } = false := fun i => by
    simp [isStart, endE, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
  have hendCap : isCap { endE with id := L.s.lastEffect + 1 } = false := by
    simp [isCap, endE, EffectEndStep, EffectPost, EffectTell, EffectNotice]
  -- what the return adds: the entry's effects, the fresh mark, the tells and the end
  have hQ : Quiet (ct.2 ++ R.2) := fun e he => by
    rcases List.mem_append.mp he with he | he
    · exact hq e he
    · exact rerunTells_quiet E.s ct.1 (P.1 == T.«at») e he
  have hS0 : OpensSince st.s.issue st.s.owner st.effects st1 := ⟨rfl, rfl, opensPast_refl _ _ _⟩
  have hSE : OpensSince st.s.issue st.s.owner st.effects E := opensSince_enter st1 ct.1 true c reason ended hS0
  obtain ⟨hEi, hEo, mE, hmE, hrE⟩ := hSE
  have hMs : ∃ mM, M.effects = st.effects ++ mM ∧ OpensRight st.s.issue st.s.owner mM ∧
      mM.countP isCap = mE.countP isCap ∧ M.s.issue = st.s.issue ∧ M.s.owner = st.s.owner := by
    by_cases hR : R.1 = true
    · have hM : M = markFresh E st.effects.length ct.1.id := ite_eq_left hR
      rw [hM]
      obtain ⟨m', h1, h2, h3, h4, h5⟩ := markFresh_past E st.effects mE ct.1.id hmE
      exact ⟨m', h1, h2 _ _ hrE, h3 isCap (fun _ => rfl), h4.trans hEi, h5.trans hEo⟩
    · have hM : M = E := ite_eq_right hR
      rw [hM]
      exact ⟨mE, hmE, hrE, rfl, hEi, hEo⟩
  obtain ⟨mM, hmM, hrM, hcM, hMi, hMo⟩ := hMs
  have hSL : OpensSince st.s.issue st.s.owner st.effects L := by
    rw [hL]
    exact opensSince_tellsLoop (ct.2 ++ R.2) hQ M ⟨hMi, hMo, mM, hmM, hrM⟩
  have hSO : OpensSince st.s.issue st.s.owner st.effects (emit L endE).2 :=
    opensSince_emit L endE (by simp [endE, EffectEndStep, EffectOweTask, EffectAwaitAgent]) hSL
  obtain ⟨-, -, mO, hmO, hrO⟩ := hSO
  obtain ⟨TT, hTT, hTTm⟩ := tellsLoop_added (ct.2 ++ R.2) M
  refine ⟨fun i => ?_, ?_, ⟨mO, hmO.symm⟩, by rw [hmO, List.drop_left]; exact hrO, fun hn => ?_⟩
  · -- exactly one start of the task, none of another
    have h1 := starts_enter_exact i st1 ct.1 true c reason ended hk ha hr hm
    have h2 := (rerunTail_spec (isStart i) (fun e h => quiet_start i h) (isStart_fresh i) E st.effects.length ct.1.id
      ct.1 (P.1 == T.«at») ct.2 hq).2
    show count (isStart i) (emit L endE).2 = count (isStart i) st + one T.id i
    rw [count_emit, hendStart, ← hcid]
    simp only [Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
    exact h2.trans h1
  · -- the start carries the spec
    have h1 := wrong_enter st1 ct.1 c reason ended hk ha hr hm
    have h2 := (rerunTail_spec (wrongStart (specOf st1.s ct.1 c reason)) (fun e h => quiet_wrong _ h) (fun _ => rfl) E
      st.effects.length ct.1.id ct.1 (P.1 == T.«at») ct.2 hq).2
    rw [count_emit]
    have hw' : wrongStart (specOf st1.s ct.1 c reason) { endE with id := L.s.lastEffect + 1 } = false := by
      simp [wrongStart, hendStart]
    rw [hw']
    simp only [Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
    exact h2.trans h1
  · -- the cap's effects, in order
    have hE0 : mE.countP isCap = 0 := by
      have h := cap_enter ended hn st1 ct.1 true c reason
      simp only [count] at h
      rw [show (enter st1 ct.1 true c reason ended).effects = st.effects ++ mE from hmE, List.countP_append] at h
      exact Nat.add_left_cancel (h.trans (Nat.add_zero _).symm)
    have hadded : (emit L endE).2.effects.drop st.effects.length =
        mM ++ TT ++ [{ endE with id := L.s.lastEffect + 1 }] := by
      show (L.effects ++ [{ endE with id := L.s.lastEffect + 1 }]).drop st.effects.length = _
      rw [hL, hTT, hmM]
      simp
    have hRc : R.2.filter isCap = [] := List.filter_eq_nil_iff.mpr fun e he => by
      rw [rerunTells_cap E.s ct.1 (P.1 == T.«at») e he]; decide
    have hM0 : mM.filter isCap = [] := List.filter_eq_nil_iff.mpr (List.countP_eq_zero.mp (hcM.trans hE0))
    have hend0 : [{ endE with id := L.s.lastEffect + 1 }].filter isCap = [] := by simp [hendCap]
    have hcaps : (((emit L endE).2.effects.drop st.effects.length).filter isCap).map (fun e => { e with id := 0 }) =
        (ct.2.filter isCap).map (fun e => { e with id := 0 }) := by
      rw [hadded, List.filter_append, List.filter_append, hM0, hend0, List.nil_append, List.append_nil,
        filter_cap_map, hTTm, ← filter_cap_map, List.filter_append, hRc, List.append_nil]
    have hcounts := counts_iff T rt round hok hN
    refine ⟨fun ⟨hC, hmg, hcap⟩ => ?_, fun hnd => ?_⟩
    · have hc : (round || P.2) = true := hcounts.mp hC
      have hct' : ct = countRound st.s T2 st.s.pullRequest T.«at» := by simp only [ct, hc, ↓reduceIte]
      have htells : ct.2 = capTellsDoc st.s T T.«at» := by
        rw [hct', countRound_tells_exact st.s T2 st.s.pullRequest T.«at» hmg hcap]
        exact capTells_doc st.s T T2 T.«at» hN rfl rfl rfl rfl rfl
      rw [hcaps, List.filter_eq_self.mpr (fun e he => capTells_cap st.s T2 T.«at» e (by
        rw [← countRound_tells_exact st.s T2 st.s.pullRequest T.«at» hmg hcap, ← hct']; exact he)), htells,
        capTellsDoc_ids]
    · have hnil : ct.2 = [] := by
        by_cases hc : (round || P.2) = true
        · have hct' : ct = countRound st.s T2 st.s.pullRequest T.«at» := by simp only [ct, hc, ↓reduceIte]
          rw [hct']
          apply countRound_tells_none
          by_cases hmg : openMergeForHead st.s.pullRequest = true
          · exact Or.inl hmg
          · right
            cases hcap : (st.s.roundCap > 0 && T2.rounds + 1 - T2.conflictRounds >= st.s.roundCap)
            · rfl
            · exact absurd ⟨hcounts.mpr hc, by simpa using hmg, hcap⟩ hnd
        · have hct' : ct = (T2, []) := by simp only [ct, hc, Bool.false_eq_true, ↓reduceIte]
          rw [hct']
      rw [hnil] at hcaps
      exact List.map_eq_nil_iff.mp hcaps

theorem return_whole : ReturnWhole returnWork := ⟨return_rule, return_exact⟩

/-- info: 'Workflow.Rows.ReturnRule.return_whole' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms return_whole

/-! ## The statement the second re-check read follows -/

/-- Every start of `l` opened by an open of its episode, and each one `m` adds opened as doc.go words it: every start
of `l ++ m` is opened by an open of its episode. -/
theorem opensAfter_append_right {issue owner : String} {l m : List Effect} (hl : OpensAfter l)
    (hm : OpensRight issue owner m) : OpensAfter (l ++ m) := by
  intro k e he hk
  by_cases hlt : k < l.length
  · rw [List.getElem?_append_left hlt] at he
    obtain ⟨o, ho, h1, h2⟩ := hl k e he hk
    obtain ⟨hlt', -⟩ := List.getElem?_eq_some_iff.1 ho
    exact ⟨o, by rw [List.getElem?_append_left hlt']; exact ho, h1, h2⟩
  · obtain ⟨n, rfl⟩ : ∃ n, k = l.length + n := ⟨k - l.length, by omega⟩
    rw [List.getElem?_append_right (by omega), Nat.add_sub_cancel_left] at he
    obtain ⟨o, ho, hr⟩ := hm n e he hk
    refine ⟨o, ?_, hr.1, hr.2.1⟩
    rw [show l.length + n + 1 = l.length + (n + 1) by omega, List.getElem?_append_right (by omega),
      Nat.add_sub_cancel_left]
    exact ho

/-- `ReturnExact` implies the statement the second re-check read. -/
theorem returnExact_r2 {rw : ReturnFn} (h : ReturnExact rw) : ReturnExactR2 rw := by
  intro st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  have h' := h st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  simp only [] at h' ⊢
  generalize rw st ti rt c reason round ended worked = out at h' ⊢
  generalize st.s.tasks.getD ti default = T at h' hN ⊢
  obtain ⟨hs, hwr, ⟨m, hm⟩, ho, hcap⟩ := h'
  have hdrop : out.effects.drop st.effects.length = m := by rw [← hm, List.drop_left]
  rw [hdrop] at ho hcap
  have hcount : count isCap out = count isCap st + (m.filter isCap).length := by
    simp only [count, ← hm, List.countP_eq_length_filter, List.filter_append, List.length_append]
  refine ⟨hs, hwr, fun hA => by rw [← hm]; exact opensAfter_append_right hA ho, fun hn => ?_⟩
  obtain ⟨hy, hno⟩ := hcap hn
  have hdoc := capTells_doc st.s T { T with wait := "", «at» := (out.s.tasks.getD ti default).«at», pass := T.pass + 1 }
    T.«at» hN rfl rfl rfl rfl rfl
  rw [hdoc]
  refine ⟨fun hdc => ⟨?_, fun e he => ?_⟩, fun hdc => ?_⟩
  · rw [hcount, ← hy hdc, List.length_map]
  · rw [← hy hdc] at he
    obtain ⟨f, hf, rfl⟩ := List.mem_map.mp he
    exact ⟨f.id, by rw [← hm]; exact List.mem_append_right _ (List.mem_filter.mp hf).1⟩
  · rw [hcount, hno hdc]
    rfl

/-- info: 'Workflow.Rows.ReturnRule.returnExact_r2' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnExact_r2

end Workflow.Rows.ReturnRule
