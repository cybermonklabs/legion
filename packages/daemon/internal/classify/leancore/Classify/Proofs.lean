import Classify.Run

/-!
Theorems about the Lean implementation the leanclassify Go build runs.

**Stamped fences.** Every check run and every commit status a pull request's fence holds was
reported on the head the fence stands at (`CheckedHead`), and the same holds for every fence the
record remembers (`SettledHeads`) and for the fence and memory a head run is anchored with. Each
step function of the fold keeps this, so it holds after every sequence of facts, in every order,
with every repetition (`stamped_after_every_sequence`). It is what lets `HeadRuns`,
`ChecksConcludedOnHead` and the roles' texts read a run's head as the head its fence stands at.
-/
namespace Classify

/-! ### The invariant -/

def FenceStamped (head : String) (runs : Slice AttemptRun) (statuses : Slice CommitStatus) : Prop :=
  (∀ r ∈ items runs, r.head = head) ∧ (∀ s ∈ items statuses, s.head = head)

def EntryStamped (e : Settlement) : Prop := FenceStamped e.head e.checkRuns e.statuses

def MemoryStamped (settled : Slice Settlement) : Prop := ∀ e ∈ items settled, EntryStamped e

def RunStamped (run : HeadRun) : Prop :=
  FenceStamped run.anchor.checkedHead run.anchor.checkRuns run.anchor.statuses ∧ MemoryStamped run.settled

def Stamped (pr : PR) : Prop :=
  FenceStamped pr.checkedHead pr.checkRuns pr.statuses ∧ MemoryStamped pr.settledHeads ∧
    ∀ run, pr.run = some run → RunStamped run

/-! ### Folds, slices and association lists -/

theorem foldl_inv {α β : Type} (f : β → α → β) (P : β → Prop) :
    ∀ (xs : List α) (b : β), P b → (∀ b x, x ∈ xs → P b → P (f b x)) → P (xs.foldl f b)
  | [], _, hb, _ => hb
  | x :: xs, b, hb, hf => by
    simp only [List.foldl_cons]
    exact foldl_inv f P xs (f b x) (hf b x (by simp) hb) (fun b' y hy hb' => hf b' y (by simp [hy]) hb')

theorem mem_amapSet {κ ν : Type} [BEq κ] {m : List (κ × ν)} {k : κ} {v : ν} {e : κ × ν}
    (h : e ∈ amapSet m k v) : e ∈ m ∨ e = (k, v) := by
  unfold amapSet at h
  split at h
  · simp only [List.mem_map] at h
    obtain ⟨e', he', rfl⟩ := h
    split
    · exact Or.inr rfl
    · exact Or.inl he'
  · simp only [List.mem_append, List.mem_singleton] at h
    exact h

@[simp] theorem items_some {α : Type} (xs : List α) : items (some xs) = xs := rfl
@[simp] theorem items_none {α : Type} : items (none : Slice α) = [] := rfl

theorem items_grown {α : Type} (xs : List α) : items (grown xs) = xs := by
  cases xs <;> simp [grown, items]

theorem items_sappend {α : Type} (s : Slice α) (xs : List α) : items (sappend s xs) = items s ++ xs := by
  cases s <;> cases xs <;> simp [sappend, items]

/-! ### The settlement half -/

theorem mergeAttemptSets_mem {a b : Slice AttemptRun} {r : AttemptRun}
    (h : r ∈ items (mergeAttemptSets a b)) : r ∈ items a ∨ r ∈ items b := by
  unfold mergeAttemptSets at h
  simp only [items_some, List.mem_mergeSort, List.mem_map] at h
  obtain ⟨e, he, rfl⟩ := h
  have key := foldl_inv (P := fun (m : List (String × AttemptRun)) => ∀ e ∈ m, e.2 ∈ items a ++ items b)
    (fun (m : List (String × AttemptRun)) run =>
      match m.lookup run.name with
      | some known => if run.id ≥ known.id then amapSet m run.name run else m
      | none => amapSet m run.name run) (items a ++ items b) [] (by simp) (by
        intro m x hx hm e he
        split at he
        · split at he
          · rcases mem_amapSet he with h | h
            · exact hm e h
            · subst h; exact hx
          · exact hm e he
        · rcases mem_amapSet he with h | h
          · exact hm e h
          · subst h; exact hx)
  simpa using key e he

theorem stampedRuns_head (c : Candidate) : ∀ r ∈ items (stampedRuns c), r.head = c.head := by
  intro r hr
  unfold stampedRuns at hr
  simp only [items_some, List.mem_map] at hr
  obtain ⟨run, _, rfl⟩ := hr
  split
  · rfl
  · split
    · rfl
    · split <;> rfl

theorem mergedStatuses_head (pr : PR) (c : Candidate) (cl : Classification) :
    ∀ s ∈ items (mergedStatuses pr c cl), s.head = c.head := by
  intro s hs
  unfold mergedStatuses at hs
  simp only [items_some, List.mem_mergeSort, List.mem_map] at hs
  obtain ⟨e, he, rfl⟩ := hs
  let P := fun (m : List (String × CommitStatus)) => ∀ e ∈ m, e.2.head = c.head
  have inner : P ((items pr.statuses).foldl (fun m s => if stampedWith s c.head then amapSet m s.context s else m) []) := by
    apply foldl_inv _ P _ _ (by simp [P])
    intro m x _ hm e he
    split at he
    · rcases mem_amapSet he with h | h
      · exact hm e h
      · subst h
        rename_i hs
        simp only [stampedWith, Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at hs
        exact hs.2
    · exact hm e he
  refine foldl_inv _ P _ _ inner ?_ e he
  intro m x _ hm e he
  split at he
  · split at he
    · exact hm e he
    · rcases mem_amapSet he with h | h
      · exact hm e h
      · subst h; rfl
  · rcases mem_amapSet he with h | h
    · exact hm e h
    · subst h; rfl

theorem remembered_stamped {pr : PR} {c : Candidate} (h : MemoryStamped pr.settledHeads) :
    EntryStamped ((items pr.settledHeads).foldl (fun acc s => if s.head == c.head then s else acc)
      ({ head := c.head } : Settlement)) ∧
    ((items pr.settledHeads).foldl (fun acc s => if s.head == c.head then s else acc)
      ({ head := c.head } : Settlement)).head = c.head := by
  apply foldl_inv _ (fun (acc : Settlement) => EntryStamped acc ∧ acc.head = c.head)
  · exact ⟨⟨by simp, by simp⟩, rfl⟩
  · intro acc s hs hacc
    split
    · rename_i heq
      exact ⟨h s hs, by simpa using heq⟩
    · exact hacc

theorem settlementFor_stamped {pr : PR} {c : Candidate} (h : Stamped pr) :
    Stamped (settlementFor pr c).1 ∧ ((settlementFor pr c).2 = true → (settlementFor pr c).1.checkedHead = c.head) ∧
      (settlementFor pr c).1.headSHA = pr.headSHA ∧ (settlementFor pr c).1.run = pr.run ∧
      (settlementFor pr c).1.settledHeads = pr.settledHeads := by
  unfold settlementFor
  split
  · exact ⟨h, by simp, rfl, rfl, rfl⟩
  · split
    · rename_i h2
      exact ⟨h, fun _ => by simp_all, rfl, rfl, rfl⟩
    · obtain ⟨hs, hhead⟩ := remembered_stamped (c := c) h.2.1
      exact ⟨⟨hs, h.2.1, h.2.2⟩, fun _ => hhead, rfl, rfl, rfl⟩

theorem applySettlement_fields (pr : PR) (c : Candidate) :
    (applySettlement pr c).1.settledHeads = pr.settledHeads ∧ (applySettlement pr c).1.run = pr.run ∧
      (applySettlement pr c).1.checkedHead = pr.checkedHead ∧ (applySettlement pr c).1.headSHA = pr.headSHA := by
  unfold applySettlement
  simp only
  split
  · exact ⟨rfl, rfl, rfl, rfl⟩
  · split
    · exact ⟨rfl, rfl, rfl, rfl⟩
    · split <;> exact ⟨rfl, rfl, rfl, rfl⟩

theorem applySettlement_fence {pr : PR} {c : Candidate} (h : FenceStamped pr.checkedHead pr.checkRuns pr.statuses)
    (hc : pr.checkedHead = c.head) :
    FenceStamped pr.checkedHead (applySettlement pr c).1.checkRuns (applySettlement pr c).1.statuses := by
  unfold applySettlement
  simp only
  split
  · exact ⟨h.1, fun s hs => (mergedStatuses_head pr c _ s hs).trans hc.symm⟩
  · split
    · exact h
    · constructor
      · split
        · intro r hr
          rcases mergeAttemptSets_mem hr with h1 | h1
          · exact h.1 r h1
          · rw [hc]; exact stampedRuns_head c r h1
        · intro r hr
          rcases mergeAttemptSets_mem hr with h1 | h1
          · exact h.1 r h1
          · rw [hc]; exact stampedRuns_head c r h1
      · split
        · intro s hs
          rw [hc]
          exact mergedStatuses_head _ c _ s hs
        · exact h.2

theorem applySettlement_stamped {pr : PR} {c : Candidate} (h : Stamped pr) (hc : pr.checkedHead = c.head) :
    Stamped (applySettlement pr c).1 := by
  obtain ⟨hs, hr, hch, _⟩ := applySettlement_fields pr c
  refine ⟨?_, ?_, ?_⟩
  · rw [hch]; exact applySettlement_fence h.1 hc
  · rw [hs]; exact h.2.1
  · rw [hr]; exact h.2.2

/-- `Stamped` reads five fields; a record that agrees with a stamped one on them is stamped. -/
theorem stamped_of_view {pr q : PR} (h : Stamped pr) (e1 : q.checkedHead = pr.checkedHead) (e2 : q.checkRuns = pr.checkRuns)
    (e3 : q.statuses = pr.statuses) (e4 : q.settledHeads = pr.settledHeads) (e5 : q.run = pr.run) : Stamped q := by
  unfold Stamped
  rw [e1, e2, e3, e4, e5]
  exact h

theorem settle_stamped {pr : PR} {c : Candidate} (h : Stamped pr) :
    Stamped (settle pr c).1 ∧ (settle pr c).1.run = pr.run := by
  obtain ⟨hs, hhead, _, hrun, _⟩ := settlementFor_stamped (c := c) h
  unfold settle
  simp only
  split
  · exact ⟨h, rfl⟩
  · rename_i hstand
    have hc : (settlementFor pr c).1.checkedHead = c.head := hhead (by simpa using hstand)
    have hA := applySettlement_stamped hs hc
    obtain ⟨_, hr2, _, _⟩ := applySettlement_fields (settlementFor pr c).1 c
    split
    · refine ⟨⟨hA.1, ?_, hA.2.2⟩, ?_⟩
      · intro e he
        unfold rememberSettled at he
        simp only [items_some, List.mem_append, List.mem_singleton] at he
        rcases he with he | rfl
        · exact hA.2.1 e (List.mem_filter.mp (List.mem_of_mem_drop he)).1
        · exact hA.1
      · show (applySettlement (settlementFor pr c).1 c).1.run = pr.run
        rw [hr2, hrun]
    · split
      · exact ⟨hs, hrun⟩
      · exact ⟨h, rfl⟩

theorem advance_view (pr : PR) (a : Arrival) (head : String) (names : Slice Named) :
    (advance pr a head names).1.checkedHead = pr.checkedHead ∧ (advance pr a head names).1.checkRuns = pr.checkRuns ∧
      (advance pr a head names).1.statuses = pr.statuses ∧ (advance pr a head names).1.settledHeads = pr.settledHeads ∧
      (advance pr a head names).1.run = pr.run := by
  unfold advance
  simp only
  split <;> split <;> exact ⟨rfl, rfl, rfl, rfl, rfl⟩

theorem advance_stamped {pr : PR} {a : Arrival} {head : String} {names : Slice Named} (h : Stamped pr) :
    Stamped (advance pr a head names).1 ∧ (advance pr a head names).1.run = pr.run := by
  obtain ⟨e1, e2, e3, e4, e5⟩ := advance_view pr a head names
  exact ⟨stamped_of_view h e1 e2 e3 e4 e5, e5⟩

theorem applyStep_stamped {pr : PR} {step : RunStep} {names : Slice Named} {since : Time} (h : Stamped pr) :
    Stamped (applyStep pr step names since).1 ∧ (applyStep pr step names since).1.run = pr.run := by
  unfold applyStep
  split
  · exact advance_stamped h
  · split
    · exact settle_stamped h
    · split
      · exact ⟨⟨⟨by simp, by simp⟩, h.2.1, h.2.2⟩, rfl⟩
      · exact ⟨h, rfl⟩

/-! ### The head run -/

def BeforeStamped (b : ReplayState) : Prop :=
  FenceStamped b.judgement.checkedHead b.judgement.checkRuns b.judgement.statuses ∧ MemoryStamped b.settled

theorem replaySteps_stamped (st : PR × Slice Named × Time × List ReplayState × List Nat) (steps : List (Nat × RunStep))
    (h : Stamped st.1 ∧ ∀ b ∈ st.2.2.2.1, BeforeStamped b) :
    Stamped (replaySteps st steps).1 ∧ (replaySteps st steps).1.run = st.1.run ∧
      ∀ b ∈ (replaySteps st steps).2.2.2.1, BeforeStamped b := by
  unfold replaySteps
  apply foldl_inv _ (fun (acc : PR × Slice Named × Time × List ReplayState × List Nat) =>
    Stamped acc.1 ∧ acc.1.run = st.1.run ∧ ∀ b ∈ acc.2.2.2.1, BeforeStamped b)
  · exact ⟨h.1, rfl, h.2⟩
  · intro acc e _ hacc
    obtain ⟨cur, names, since, befores, unchained⟩ := acc
    obtain ⟨hs, hrun, hb⟩ := hacc
    have hstep := applyStep_stamped (step := e.2) (names := names) (since := since) hs
    have hnew : ∀ b ∈ befores ++ [beforeOf cur names since], BeforeStamped b := by
      intro b hbm
      simp only [List.mem_append, List.mem_singleton] at hbm
      rcases hbm with hbm | rfl
      · exact hb b hbm
      · exact ⟨hs.1, hs.2.1⟩
    simp only
    split
    · exact ⟨hstep.1, hstep.2.trans hrun, hnew⟩
    · exact ⟨hstep.1, hstep.2.trans hrun, hnew⟩

theorem replayStart_stamped {pr : PR} {run : HeadRun} (hr : RunStamped run) : Stamped (replayStart pr run) := by
  unfold replayStart
  refine ⟨?_, hr.2, by simp⟩
  show FenceStamped (withJudgement pr run.anchor).checkedHead (withJudgement pr run.anchor).checkRuns
    (withJudgement pr run.anchor).statuses
  unfold withJudgement
  dsimp only
  split <;> exact hr.1

theorem replayRun_stamped {pr : PR} (h : Stamped pr) : Stamped (replayRun pr) := by
  unfold replayRun
  split
  · exact h
  · rename_i run hrun
    have hr := h.2.2 run hrun
    have hst := replaySteps_stamped (replayStart pr run, run.names, run.since, [], []) (withIdx (items run.steps))
      ⟨replayStart_stamped hr, by simp⟩
    simp only
    generalize replaySteps (replayStart pr run, run.names, run.since, [], []) (withIdx (items run.steps)) = res at hst ⊢
    obtain ⟨cur, names, since, befores, unchained⟩ := res
    obtain ⟨hcur, _, hbs⟩ := hst
    simp only at hcur hbs
    have hcur' : Stamped (if pr.verdict.mergeState != "" && cur.headSHA == pr.headSHA then { cur with verdict := pr.verdict } else cur) := by
      split
      · exact stamped_of_view hcur rfl rfl rfl rfl rfl
      · exact hcur
    generalize (if pr.verdict.mergeState != "" && cur.headSHA == pr.headSHA then { cur with verdict := pr.verdict } else cur) = cur2 at hcur' ⊢
    split
    · split
      · rename_i b hb
        have hbm : b ∈ befores := List.mem_of_getElem? hb
        refine ⟨hcur'.1, hcur'.2.1, ?_⟩
        intro run' hrun'
        simp only [Option.some.injEq] at hrun'
        subst hrun'
        exact hbs b hbm
      · exact stamped_of_view hcur' rfl rfl rfl rfl rfl
    · exact stamped_of_view hcur' rfl rfl rfl rfl rfl

theorem runStep_stamped {pr : PR} {step : RunStep} (h : Stamped pr) : Stamped (runStep pr step) := by
  unfold runStep
  split
  · exact h
  · rename_i run hrun
    apply replayRun_stamped
    refine ⟨h.1, h.2.1, ?_⟩
    intro run' hrun'
    simp only [Option.some.injEq] at hrun'
    subst hrun'
    exact h.2.2 run hrun

theorem withStep_stamped {pr : PR} {s : RunStep} (h : Stamped pr) : Stamped (withStep pr s) := by
  unfold withStep
  split
  · exact runStep_stamped h
  · exact (applyStep_stamped h).1

/-! ### The step functions the workflow calls -/

theorem openRun_stamped {pr : PR} {a : Arrival} {head : String} (h : Stamped pr) (q : PR)
    (hq : openRun pr a head = .inl q ∨ openRun pr a head = .inr q) : Stamped q := by
  unfold openRun at hq
  split at hq
  · dsimp only at hq
    split at hq
    · rcases hq with hq | hq
      · cases hq; exact (advance_stamped h).1
      · cases hq
    · rcases hq with hq | hq
      · cases hq
      · cases hq
        refine ⟨h.1, h.2.1, ?_⟩
        intro run hrun
        simp only [Option.some.injEq] at hrun
        subst hrun
        exact ⟨h.1, h.2.1⟩
  · rcases hq with hq | hq
    · cases hq
    · cases hq; exact h

theorem advancePullRequestHead_stamped {pr : PR} {a : Arrival} {head : String} (h : Stamped pr) :
    Stamped (advancePullRequestHead pr a head) := by
  unfold advancePullRequestHead
  split
  · rename_i done hdone
    exact openRun_stamped h done (Or.inl hdone)
  · rename_i q hq
    exact stamped_of_view (runStep_stamped (openRun_stamped h q (Or.inr hq))) rfl rfl rfl rfl rfl

theorem reopen_stamped {pr : PR} {head : String} (h : Stamped pr) : Stamped (reopen pr head) := by
  unfold reopen
  simp only
  apply withStep_stamped
  split
  · exact advancePullRequestHead_stamped h
  · exact h

theorem nameMoveChange_stamped {pr : PR} {n : Named} (h : Stamped pr) :
    ∀ q, nameMoveChange pr n = some q → Stamped q := by
  intro q hq
  unfold nameMoveChange at hq
  split at hq
  · contradiction
  · rename_i run hrun
    split at hq
    · contradiction
    · simp only [Option.some.injEq] at hq
      subst hq
      apply replayRun_stamped
      refine ⟨h.1, h.2.1, ?_⟩
      intro run' hrun'
      simp only [Option.some.injEq] at hrun'
      subst hrun'
      exact h.2.2 run hrun

theorem nameMove_stamped {pr : PR} {n : Named} (h : Stamped pr) : Stamped (nameMove pr n) := by
  unfold nameMove
  cases hq : nameMoveChange pr n with
  | none => exact h
  | some q => exact nameMoveChange_stamped h q hq

theorem applyPushDropping_stamped {pr : PR} {p : Push} (h : Stamped pr) : Stamped (applyPushDropping pr p).1 := by
  unfold applyPushDropping
  simp only
  split
  · exact stamped_of_view h rfl rfl rfl rfl rfl
  · rename_i run hrun
    apply replayRun_stamped
    refine ⟨h.1, h.2.1, ?_⟩
    intro run' hrun'
    simp only [Option.some.injEq] at hrun'
    subst hrun'
    exact h.2.2 run hrun

theorem applyCheckSettlementChange_stamped {pr : PR} {c : Candidate} (h : Stamped pr) :
    ∀ r, applyCheckSettlementChange pr c = some r → Stamped r.1 := by
  intro r hr
  unfold applyCheckSettlementChange at hr
  split at hr
  · simp only [Option.some.injEq] at hr
    subst hr
    exact (settle_stamped h).1
  · simp only at hr
    split at hr
    · contradiction
    · simp only [Option.some.injEq] at hr
      subst hr
      exact runStep_stamped h

theorem applyCheckSettlement_stamped {pr : PR} {c : Candidate} (h : Stamped pr) :
    Stamped (applyCheckSettlement pr c).1 := by
  unfold applyCheckSettlement
  cases hr : applyCheckSettlementChange pr c with
  | none => exact h
  | some r => exact applyCheckSettlementChange_stamped h r hr

/-! ### Every sequence of facts -/

/-- A fact the workflow applies to a pull request's record through the fold. -/
inductive Fact where
  /-- A push webhook (workflow's push: `ApplyPushDropping`). -/
  | push (p : Push)
  /-- A synchronize naming the move from `before` by `sender` at GitHub's clock `clock`
  (workflow's pullRequestSynchronized). -/
  | synchronize (before head sender : String) (clock : Time)
  /-- The daemon's own read of the head, or a close at another head (`AdvancePullRequestHead`
  with an arrival naming no move). -/
  | arrive (head : String)
  /-- A CI settlement (workflow's checks: `ApplyCheckSettlement`). -/
  | settle (c : Candidate)
  /-- A reopen at a head (`Reopen`). -/
  | reopen (head : String)
  /-- A read of GitHub's merge verdict for the head (workflow's mergeability). -/
  | read (v : Verdict)

/-- What the workflow does with each fact. A synchronize GitHub's clock puts before the newest one
applied only names its move (`NameMove`); any other moves the head when it is a move of the
recorded head (`MovesBy`, `AdvancePullRequestHead`) and names its move otherwise, and then the
record keeps the later clock (`LatestClock`). -/
def Fact.apply (pr : PR) : Fact → PR
  | .push p => (applyPushDropping pr p).1
  | .synchronize before head sender clock =>
    let named : Named := { before := before, sha := head, sender := sender, clock := clock }
    if lateLifecycle clock pr.headUpdatedAt then nameMove pr named
    else
      let pr := if movesBy pr head then advancePullRequestHead pr { before := before, sender := sender, clock := clock } head
        else nameMove pr named
      { pr with headUpdatedAt := latestClock pr.headUpdatedAt clock }
  | .arrive head => advancePullRequestHead pr {} head
  | .settle c => (applyCheckSettlement pr c).1
  | .reopen head => Classify.reopen pr head
  | .read v => { pr with verdict := v }

theorem Fact.apply_stamped {pr : PR} (h : Stamped pr) : ∀ f : Fact, Stamped (f.apply pr)
  | .push _ => applyPushDropping_stamped h
  | .synchronize before head sender clock => by
    unfold Fact.apply
    simp only
    split
    · exact nameMove_stamped h
    · have : Stamped (if movesBy pr head then advancePullRequestHead pr { before := before, sender := sender, clock := clock } head
          else nameMove pr { before := before, sha := head, sender := sender, clock := clock }) := by
        split
        · exact advancePullRequestHead_stamped h
        · exact nameMove_stamped h
      exact stamped_of_view this rfl rfl rfl rfl rfl
  | .arrive _ => advancePullRequestHead_stamped h
  | .settle _ => applyCheckSettlement_stamped h
  | .reopen _ => reopen_stamped h
  | .read _ => stamped_of_view h rfl rfl rfl rfl rfl

/-- **Stamped fences, over every sequence.** From a record whose fences are stamped (a new pull
request's empty record is), every sequence of pushes, synchronizes, reads of the head,
settlements, reopens and merge-state reads - in any order, any of them late, repeated or never
delivered - leaves every check run and commit status of the fence, of every remembered head and
of an open head run's anchor stamped with the head that fence stands at. -/
theorem stamped_after_every_sequence (pr : PR) (facts : List Fact) (h : Stamped pr) :
    Stamped (facts.foldl Fact.apply pr) :=
  foldl_inv Fact.apply Stamped facts pr h (fun _ f _ hq => Fact.apply_stamped hq f)

/-- A new pull request's record, with nothing settled, is stamped. -/
theorem empty_stamped (head : String) : Stamped ({ headSHA := head } : PR) :=
  ⟨⟨by simp, by simp⟩, by simp [MemoryStamped], by simp⟩

end Classify
