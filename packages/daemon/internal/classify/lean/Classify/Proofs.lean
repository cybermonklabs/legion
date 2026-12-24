import Classify.Glue

/-!
# What the fold promises, proved over every reachable state

Each theorem is about the exact copy (`Classify.Model`) and the workflow's use of it
(`Classify.Glue`), which the comparison holds to the Go after every fact. Every one rests only on
Lean's three standard axioms (`Axioms.lean`, `axioms.sh`).

The CI judgement of a pull request is its `CI` part (head, fence, remembered fences); a head run
replays it, and `ciStep` is what one step of a head run does to it.
-/

namespace Classify

/-- One step of a head run, on the CI part alone. -/
def ciStep (ci : CI) (s : RunStep) : CI :=
  if s.head != "" then { ci with head := s.head }
  else match s.settlement with
    | some c => (settle ci (candidateOf c)).1
    | none => if s.reopened then { ci with fence := reopenedFence } else ci

/-- The CI part a head run starts its replay from. -/
def anchorCI (r : HeadRun) : CI := { head := r.anchor.head, fence := r.anchor.fence, settled := r.settled }

def snapCI (s : Snap) : CI := { head := s.j.head, fence := s.j.fence, settled := s.settled }

theorem candidateOf_eq (s : Settlement) : candidateOf s = s := rfl

theorem items_some {α : Type} (l : List α) : items (some l) = l := rfl

theorem items_none {α : Type} : items (none : Slice α) = [] := rfl

theorem items_grown {α : Type} (xs : List α) : items (grown xs) = xs := by
  cases xs <;> rfl

theorem items_pathFrom (pushes : Slice Push) (head : String) (unplaced : Bool) :
    items (pathFrom pushes head unplaced) =
      pathLoop unplaced (items pushes) ((items pushes).length + 1) [] [head] ((items pushes).map (fun _ => false)) := by
  unfold pathFrom
  exact items_grown _

/-! ## The CI part of each step function -/

theorem advance_ci (pr : PR) (a : Arrival) (h : String) (n : Slice Named) :
    (advance pr a h n).1.ci = { pr.ci with head := h } := rfl

theorem advance_run (pr : PR) (a : Arrival) (h : String) (n : Slice Named) :
    (advance pr a h n).1.run = pr.run := rfl

theorem advance_clock (pr : PR) (a : Arrival) (h : String) (n : Slice Named) :
    (advance pr a h n).1.headUpdatedAt = pr.headUpdatedAt := rfl

theorem advance_state (pr : PR) (a : Arrival) (h : String) (n : Slice Named) :
    (advance pr a h n).1.state = pr.state := rfl

theorem applyStep_ci (pr : PR) (s : RunStep) (n : Slice Named) (t : Time) :
    (applyStep pr s n t).1.ci = ciStep pr.ci s := by
  unfold applyStep ciStep
  by_cases hh : (s.head != "") = true
  · simp only [hh, ite_true]; rfl
  · simp only [hh]
    cases hs : s.settlement with
    | some c => rfl
    | none =>
      by_cases hr : s.reopened = true
      · simp [hr]
      · simp [hr]

theorem applyStep_clock (pr : PR) (s : RunStep) (n : Slice Named) (t : Time) :
    (applyStep pr s n t).1.headUpdatedAt = pr.headUpdatedAt := by
  unfold applyStep
  split
  · rfl
  · split
    · rfl
    · split <;> rfl

theorem applyStep_state (pr : PR) (s : RunStep) (n : Slice Named) (t : Time) :
    (applyStep pr s n t).1.state = pr.state := by
  unfold applyStep
  split
  · rfl
  · split
    · rfl
    · split <;> rfl

theorem applyStep_run (pr : PR) (s : RunStep) (n : Slice Named) (t : Time) :
    (applyStep pr s n t).1.run = pr.run := by
  unfold applyStep
  split
  · rfl
  · split
    · rfl
    · split <;> rfl

/-! ## The replay -/

theorem replaySteps_ci (steps : List RunStep) :
    ∀ (cur : PR) (names : Slice Named) (since : Time) (i : Nat),
      (replaySteps cur names since i steps).1.ci = steps.foldl ciStep cur.ci := by
  induction steps with
  | nil => intro cur names since i; rfl
  | cons s rest ih =>
    intro cur names since i
    simp only [replaySteps, List.foldl_cons]
    rw [← applyStep_ci cur s names since]
    exact ih _ _ _ _

theorem replaySteps_clock (steps : List RunStep) :
    ∀ (cur : PR) (names : Slice Named) (since : Time) (i : Nat),
      (replaySteps cur names since i steps).1.headUpdatedAt = cur.headUpdatedAt := by
  induction steps with
  | nil => intro cur names since i; rfl
  | cons s rest ih =>
    intro cur names since i
    simp only [replaySteps]
    rw [ih, applyStep_clock]

theorem replaySteps_state (steps : List RunStep) :
    ∀ (cur : PR) (names : Slice Named) (since : Time) (i : Nat),
      (replaySteps cur names since i steps).1.state = cur.state := by
  induction steps with
  | nil => intro cur names since i; rfl
  | cons s rest ih =>
    intro cur names since i
    simp only [replaySteps]
    rw [ih, applyStep_state]

theorem replaySteps_run (steps : List RunStep) :
    ∀ (cur : PR) (names : Slice Named) (since : Time) (i : Nat),
      (replaySteps cur names since i steps).1.run = cur.run := by
  induction steps with
  | nil => intro cur names since i; rfl
  | cons s rest ih =>
    intro cur names since i
    simp only [replaySteps]
    rw [ih, applyStep_run]

theorem replaySteps_snaps (steps : List RunStep) :
    ∀ (cur : PR) (names : Slice Named) (since : Time) (i k : Nat) (s : Snap),
      (replaySteps cur names since i steps).2.1[k]? = some s →
      snapCI s = (steps.take k).foldl ciStep cur.ci := by
  induction steps with
  | nil => intro cur names since i k s h; simp [replaySteps] at h
  | cons st rest ih =>
    intro cur names since i k s h
    simp only [replaySteps] at h
    cases k with
    | zero =>
      simp at h
      subst h
      rfl
    | succ k =>
      simp only [List.getElem?_cons_succ] at h
      have := ih _ _ _ _ k s h
      rw [this, applyStep_ci]
      simp [List.take_succ_cons, List.foldl_cons]

/-- The record the last step of a replay starts from: what the steps before it left. -/
theorem replaySteps_last (l : List RunStep) (s : RunStep) :
    ∀ (cur : PR) (names : Slice Named) (since : Time) (i : Nat),
      ∃ (cur' : PR) (names' : Slice Named) (since' : Time),
        (replaySteps cur names since i (l ++ [s])).1 = (applyStep cur' s names' since').1 ∧
        cur'.ci = l.foldl ciStep cur.ci := by
  induction l with
  | nil =>
    intro cur names since i
    refine ⟨cur, names, since, ?_, rfl⟩
    simp only [List.nil_append, replaySteps]
  | cons x rest ih =>
    intro cur names since i
    simp only [List.cons_append, replaySteps, List.foldl_cons]
    obtain ⟨cur', names', since', h1, h2⟩ := ih (applyStep cur x names since).1 (applyStep cur x names since).2.2
      (if x.head != "" then x.syncedAt else since) (i + 1)
    refine ⟨cur', names', since', h1, ?_⟩
    rw [h2, applyStep_ci]

/-- The record `replayRun` starts its steps from. -/
def replayAt0 (pr : PR) (run : HeadRun) : PR :=
  let at0 := withJudgement pr run.anchor
  let moves := (items run.pushes).foldl (fun ms p => (pushedMoves ms p).1) at0.moves
  { at0 with ci := { at0.ci with settled := clone run.settled }, run := none, moves := moves,
             pushes := unspentPushes (clone run.pushes) moves false }

/-- What `replayRun` does after its steps. -/
def replayFinish (pr : PR) (run : HeadRun) (live : Slice Push) : PR × List Snap × List Nat → PR
  | (cur, snaps, unch) =>
    let cur := if cur.ci.head == pr.ci.head && holdsRead pr then { cur with verdict := pr.verdict } else cur
    let n := (items run.steps).length
    let waiting := (unch.find? (fun i => i + maxRunSteps ≥ n)).getD n
    let cur := if waiting < n then
        match snaps[waiting]? with
        | some s =>
          let r : HeadRun := { anchor := s.j, pushes := s.pushes, names := clone s.names, since := s.since,
                               settled := clone s.settled, steps := some ((items run.steps).drop waiting) }
          { cur with run := some r }
        | none => cur
      else cur
    { cur with pushes := unspentPushes live cur.moves false }

theorem replayRun_eq (pr : PR) (run : HeadRun) (hr : pr.run = some run) :
    replayRun pr = replayFinish pr run pr.pushes
      (replaySteps (replayAt0 pr run) (clone run.names) run.since 0 (items run.steps)) := by
  unfold replayRun
  rw [hr]
  rfl

theorem replayAt0_ci (pr : PR) (run : HeadRun) : (replayAt0 pr run).ci = anchorCI run := rfl

theorem replayAt0_clock (pr : PR) (run : HeadRun) : (replayAt0 pr run).headUpdatedAt = pr.headUpdatedAt := rfl

theorem replayAt0_state (pr : PR) (run : HeadRun) : (replayAt0 pr run).state = pr.state := rfl

theorem replayFinish_shape (pr : PR) (run : HeadRun) (live : Slice Push) (cur : PR) (snaps : List Snap) (unch : List Nat) :
    (replayFinish pr run live (cur, snaps, unch)).ci = cur.ci ∧
    (replayFinish pr run live (cur, snaps, unch)).headUpdatedAt = cur.headUpdatedAt ∧
    (replayFinish pr run live (cur, snaps, unch)).state = cur.state ∧
    ((replayFinish pr run live (cur, snaps, unch)).run = cur.run ∨
      ∃ w s, w < (items run.steps).length ∧ snaps[w]? = some s ∧
        (replayFinish pr run live (cur, snaps, unch)).run =
          some { anchor := s.j, pushes := s.pushes, names := clone s.names, since := s.since, settled := clone s.settled,
                 steps := some ((items run.steps).drop w) }) := by
  unfold replayFinish
  simp only
  generalize hw : (unch.find? (fun i => i + maxRunSteps ≥ (items run.steps).length)).getD (items run.steps).length = w
  by_cases hlt : w < (items run.steps).length
  · simp only [hlt, ite_true]
    cases hs : snaps[w]? with
    | none =>
      simp only
      refine ⟨?_, ?_, ?_, Or.inl ?_⟩ <;> first | rfl | (split <;> rfl)
    | some s =>
      simp only
      refine ⟨?_, ?_, ?_, Or.inr ⟨w, s, hlt, hs, ?_⟩⟩ <;> first | rfl | (split <;> rfl)
  · simp only [hlt, ite_false]
    refine ⟨?_, ?_, ?_, Or.inl ?_⟩ <;> first | rfl | (split <;> rfl)

/-- What `replayRun` leaves of the run: none, or the run's steps from some index on, anchored at
the CI part the replay reached at that index. -/
theorem replayRun_shape (pr : PR) (r : HeadRun) (hr : pr.run = some r) :
    (replayRun pr).ci = (items r.steps).foldl ciStep (anchorCI r) ∧
    (replayRun pr).headUpdatedAt = pr.headUpdatedAt ∧
    (replayRun pr).state = pr.state ∧
    ((replayRun pr).run = none ∨
      ∃ w r', w < (items r.steps).length ∧ (replayRun pr).run = some r' ∧ items r'.steps = (items r.steps).drop w ∧
        anchorCI r' = ((items r.steps).take w).foldl ciStep (anchorCI r)) := by
  rw [replayRun_eq pr r hr]
  generalize hres : replaySteps (replayAt0 pr r) (clone r.names) r.since 0 (items r.steps) = res
  obtain ⟨fin, snaps, us⟩ := res
  have hci : fin.ci = (items r.steps).foldl ciStep (anchorCI r) := by
    have := replaySteps_ci (items r.steps) (replayAt0 pr r) (clone r.names) r.since 0
    rw [hres] at this
    rw [← replayAt0_ci pr r]
    exact this
  have hcl : fin.headUpdatedAt = pr.headUpdatedAt := by
    have := replaySteps_clock (items r.steps) (replayAt0 pr r) (clone r.names) r.since 0
    rw [hres] at this
    exact this
  have hst : fin.state = pr.state := by
    have := replaySteps_state (items r.steps) (replayAt0 pr r) (clone r.names) r.since 0
    rw [hres] at this
    exact this
  have hrun : fin.run = none := by
    have := replaySteps_run (items r.steps) (replayAt0 pr r) (clone r.names) r.since 0
    rw [hres] at this
    exact this
  obtain ⟨h1, h2, h3, h4⟩ := replayFinish_shape pr r pr.pushes fin snaps us
  refine ⟨h1.trans hci, h2.trans hcl, h3.trans hst, ?_⟩
  rcases h4 with h4 | ⟨w, s, hw, hs, h4⟩
  · exact Or.inl (h4.trans hrun)
  · refine Or.inr ⟨w, _, hw, h4, rfl, ?_⟩
    have := replaySteps_snaps (items r.steps) (replayAt0 pr r) (clone r.names) r.since 0 w s
    rw [hres] at this
    have := this hs
    rw [replayAt0_ci] at this
    exact this

theorem replayRun_inv1_core (pr : PR) (r : HeadRun) (hr : pr.run = some r) :
    ∀ r', (replayRun pr).run = some r' → (replayRun pr).ci = (items r'.steps).foldl ciStep (anchorCI r') := by
  intro r' h'
  obtain ⟨hci, _, _, hrun⟩ := replayRun_shape pr r hr
  rcases hrun with hn | ⟨w, r'', _, hs, hsteps, hanc⟩
  · rw [hn] at h'; cases h'
  · rw [hs] at h'
    cases h'
    rw [hci, hsteps, hanc, ← List.foldl_append, List.take_append_drop]

/-! ## Lists: what the helpers keep -/

theorem mem_insertByName {x r : AttemptRun} : ∀ {l : List AttemptRun}, x ∈ insertByName r l → x = r ∨ x ∈ l
  | [], h => by simp [insertByName] at h; exact Or.inl h
  | y :: ys, h => by
    unfold insertByName at h
    split at h
    · simpa using h
    · simp only [List.mem_cons] at h
      rcases h with h | h
      · exact Or.inr (by simp [h])
      · rcases mem_insertByName h with h | h
        · exact Or.inl h
        · exact Or.inr (by simp [h])

theorem mem_sortByName_aux {x : AttemptRun} : ∀ (l acc : List AttemptRun),
    x ∈ l.foldl (fun acc r => insertByName r acc) acc → x ∈ acc ∨ x ∈ l
  | [], acc, h => Or.inl h
  | r :: rs, acc, h => by
    simp only [List.foldl_cons] at h
    rcases mem_sortByName_aux rs _ h with h | h
    · rcases mem_insertByName h with h | h
      · exact Or.inr (by simp [h])
      · exact Or.inl h
    · exact Or.inr (by simp [h])

theorem mem_sortByName {x : AttemptRun} {l : List AttemptRun} (h : x ∈ sortByName l) : x ∈ l := by
  rcases mem_sortByName_aux l [] h with h | h
  · simp at h
  · exact h

theorem mem_upsertRunGe {x r : AttemptRun} {m : List AttemptRun} (h : x ∈ upsertRunGe m r) : x ∈ m ∨ x = r := by
  unfold upsertRunGe at h
  split at h
  · simp only [List.mem_append, List.mem_singleton] at h; exact h
  · split at h
    · simp only [List.mem_map] at h
      obtain ⟨y, hy, hx⟩ := h
      split at hx
      · exact Or.inr hx.symm
      · exact Or.inl (hx ▸ hy)
    · exact Or.inl h

theorem mem_foldl_upsert {x : AttemptRun} : ∀ (l acc : List AttemptRun),
    x ∈ l.foldl upsertRunGe acc → x ∈ acc ∨ x ∈ l
  | [], acc, h => Or.inl h
  | r :: rs, acc, h => by
    simp only [List.foldl_cons] at h
    rcases mem_foldl_upsert rs _ h with h | h
    · rcases mem_upsertRunGe h with h | h
      · exact Or.inl h
      · exact Or.inr (by simp [h])
    · exact Or.inr (by simp [h])

/-- A run of the fence a settlement builds is a run of one of its two sets, with the verdict
`mergeAttemptSets` gives it. -/
theorem mem_mergeAttemptSets {x : AttemptRun} {a b : Slice AttemptRun} (h : x ∈ items (mergeAttemptSets a b)) :
    ∃ y, (y ∈ items a ∨ y ∈ items b) ∧ x = { y with verdict := x.verdict } := by
  unfold mergeAttemptSets at h
  rw [items_some] at h
  have h1 := mem_sortByName h
  simp only [List.mem_map] at h1
  obtain ⟨y, hy, hx⟩ := h1
  rcases mem_foldl_upsert _ [] hy with hy | hy
  · simp at hy
  · refine ⟨y, by simpa using hy, ?_⟩
    subst hx
    rfl

/-- **The function's promise:** every run a settlement brings into the fence is stamped with the
commit the settlement is of. -/
theorem stampedRuns_head {x : AttemptRun} {c : Settlement} (h : x ∈ items (stampedRuns c)) : x.head = c.head := by
  unfold stampedRuns at h
  rw [items_some] at h
  simp only [List.mem_map] at h
  obtain ⟨r, _, hx⟩ := h
  subst hx
  show (stampedRun c r).head = c.head
  simp only [stampedRun]
  repeat' (first | rfl | split)

theorem mem_insertByContext {x s : CommitStatus} : ∀ {l : List CommitStatus}, x ∈ insertByContext s l → x = s ∨ x ∈ l
  | [], h => by simp [insertByContext] at h; exact Or.inl h
  | y :: ys, h => by
    unfold insertByContext at h
    split at h
    · simpa using h
    · simp only [List.mem_cons] at h
      rcases h with h | h
      · exact Or.inr (by simp [h])
      · rcases mem_insertByContext h with h | h
        · exact Or.inl h
        · exact Or.inr (by simp [h])

theorem mem_sortByContext_aux {x : CommitStatus} : ∀ (l acc : List CommitStatus),
    x ∈ l.foldl (fun acc s => insertByContext s acc) acc → x ∈ acc ∨ x ∈ l
  | [], acc, h => Or.inl h
  | r :: rs, acc, h => by
    simp only [List.foldl_cons] at h
    rcases mem_sortByContext_aux rs _ h with h | h
    · rcases mem_insertByContext h with h | h
      · exact Or.inr (by simp [h])
      · exact Or.inl h
    · exact Or.inr (by simp [h])

theorem mem_upsertStatus {x s : CommitStatus} {m : List CommitStatus} (h : x ∈ upsertStatus m s) : x ∈ m ∨ x = s := by
  unfold upsertStatus at h
  split at h
  · simp only [List.mem_map] at h
    obtain ⟨y, hy, hx⟩ := h
    split at hx
    · exact Or.inr hx.symm
    · exact Or.inl (hx ▸ hy)
  · simp only [List.mem_append, List.mem_singleton] at h; exact h

/-- Every status `mergedStatuses` keeps is stamped with the settlement's head. -/
theorem mergedStatuses_head (f : Fence) (c : Settlement) (cls : Classification) :
    ∀ x ∈ items (mergedStatuses f c cls), x.head = c.head := by
  unfold mergedStatuses
  intro x hx
  rw [items_some] at hx
  rcases mem_sortByContext_aux _ [] hx with h | h
  · simp at h
  · revert x
    have base : ∀ (l acc : List CommitStatus), (∀ y ∈ acc, y.head = c.head) →
        ∀ y ∈ l.foldl (fun m s => if stampedWith s c.head then upsertStatus m s else m) acc, y.head = c.head := by
      intro l
      induction l with
      | nil => intro acc hacc y hy; exact hacc y hy
      | cons s rest ih =>
        intro acc hacc y hy
        simp only [List.foldl_cons] at hy
        refine ih _ ?_ y hy
        intro z hz
        split at hz
        · rename_i hst
          rcases mem_upsertStatus hz with hz | hz
          · exact hacc z hz
          · subst hz
            unfold stampedWith at hst
            simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at hst
            exact hst.2
        · exact hacc z hz
    have merged : ∀ (l acc : List CommitStatus), (∀ y ∈ acc, y.head = c.head) →
        ∀ y ∈ l.foldl (fun m s =>
          match m.find? (fun x => x.context == s.context) with
          | some kept =>
            if decide (kept.createdAt > s.createdAt) || (cls == .statusesOnly && sameInstant kept.createdAt s.createdAt) then m
            else upsertStatus m { s with head := c.head }
          | none => upsertStatus m { s with head := c.head }) acc, y.head = c.head := by
      intro l
      induction l with
      | nil => intro acc hacc y hy; exact hacc y hy
      | cons s rest ih =>
        intro acc hacc y hy
        simp only [List.foldl_cons] at hy
        refine ih _ ?_ y hy
        intro z hz
        split at hz
        · split at hz
          · exact hacc z hz
          · rcases mem_upsertStatus hz with hz | hz
            · exact hacc z hz
            · subst hz; rfl
        · rcases mem_upsertStatus hz with hz | hz
          · exact hacc z hz
          · subst hz; rfl
    intro x _ h
    exact merged _ _ (base _ [] (by simp)) x h

/-! ## The fence holds only its own head's runs and statuses -/

def FenceStamped (f : Fence) : Prop :=
  (∀ x ∈ items f.checkRuns, x.head = f.checkedHead) ∧ ∀ s ∈ items f.statuses, s.head = f.checkedHead

def EntryStamped (e : Settlement) : Prop :=
  (∀ x ∈ items e.checkRuns, x.head = e.head) ∧ ∀ s ∈ items e.statuses, s.head = e.head

/-- The CI results a pull request holds belong only to their commit: its fence's check runs and
commit statuses to the head the fence stands at, and each remembered fence's to its head. -/
def Stamped (ci : CI) : Prop := FenceStamped ci.fence ∧ ∀ e ∈ items ci.settled, EntryStamped e

theorem remembered_head (settled : Slice Settlement) (h : String) : (remembered settled h).head = h := by
  unfold remembered
  have : ∀ (l : List Settlement) (acc : Settlement), acc.head = h →
      (l.foldl (fun acc e => if e.head == h then e else acc) acc).head = h := by
    intro l
    induction l with
    | nil => intro acc hacc; exact hacc
    | cons e rest ih =>
      intro acc hacc
      simp only [List.foldl_cons]
      apply ih
      split
      · rename_i he; simpa using he
      · exact hacc
  exact this (items settled) _ rfl

theorem remembered_stamped (settled : Slice Settlement) (h : String) (hs : ∀ e ∈ items settled, EntryStamped e) :
    EntryStamped (remembered settled h) := by
  unfold remembered
  have : ∀ (l : List Settlement) (acc : Settlement), (∀ e ∈ l, EntryStamped e) → EntryStamped acc →
      EntryStamped (l.foldl (fun acc e => if e.head == h then e else acc) acc) := by
    intro l
    induction l with
    | nil => intro acc _ hacc; exact hacc
    | cons e rest ih =>
      intro acc hl hacc
      simp only [List.foldl_cons]
      apply ih _ (fun e he => hl e (by simp [he]))
      split
      · exact hl e (by simp)
      · exact hacc
  exact this (items settled) _ hs ⟨by simp [emptySettlement, items], by simp [emptySettlement, items]⟩

theorem settlementFor_spec (ci : CI) (c : Settlement) (h : Stamped ci) :
    ((settlementFor ci c).2 = false → (settlementFor ci c).1 = ci) ∧
    ((settlementFor ci c).2 = true → Stamped (settlementFor ci c).1 ∧
      (settlementFor ci c).1.fence.checkedHead = c.head ∧ (settlementFor ci c).1.settled = ci.settled ∧
      (settlementFor ci c).1.head = ci.head) := by
  unfold settlementFor
  split
  · simp
  · split
    · rename_i _ heq
      simp only [beq_iff_eq] at heq
      simp [h, heq]
    · refine ⟨by simp, fun _ => ⟨⟨remembered_stamped ci.settled c.head h.2, h.2⟩, ?_, rfl, rfl⟩⟩
      simp only [withFence]
      exact remembered_head ci.settled c.head

theorem applySettlement_stamped (f : Fence) (c : Settlement) (hf : FenceStamped f) (hh : f.checkedHead = c.head) :
    FenceStamped (applySettlement f c).1 ∧ (applySettlement f c).1.checkedHead = f.checkedHead := by
  unfold applySettlement
  simp only
  split
  · refine ⟨⟨hf.1, ?_⟩, rfl⟩
    intro s hs
    rw [mergedStatuses_head f c _ s hs, hh]
  · split
    · exact ⟨hf, rfl⟩
    · have runs : ∀ x ∈ items (mergeAttemptSets f.checkRuns (stampedRuns c)), x.head = f.checkedHead := by
        intro x hx
        obtain ⟨y, hy, hxy⟩ := mem_mergeAttemptSets hx
        have hxh : x.head = y.head := by rw [hxy]
        rw [hxh]
        rcases hy with hy | hy
        · exact hf.1 y hy
        · rw [stampedRuns_head hy, hh]
      by_cases hc : (c.head == f.checkedHead) = true
      · rw [ite_eq_left hc]
        refine ⟨⟨runs, ?_⟩, rfl⟩
        intro s hs
        rw [mergedStatuses_head _ c _ s hs, hh]
      · rw [ite_eq_right hc]
        exact ⟨⟨runs, hf.2⟩, rfl⟩

theorem fenceEntry_stamped (f : Fence) (h : FenceStamped f) : EntryStamped (fenceEntry f) := h

theorem mem_rememberSettled {x : Settlement} {settled : Slice Settlement} {f : Fence}
    (h : x ∈ items (rememberSettled settled f)) : x ∈ items settled ∨ x = fenceEntry f := by
  unfold rememberSettled at h
  rw [items_some] at h
  simp only [List.mem_append, List.mem_singleton] at h
  rcases h with h | h
  · exact Or.inl (List.mem_filter.mp (List.mem_of_mem_drop h)).1
  · exact Or.inr h

theorem settle_stamped (ci : CI) (c : Settlement) (h : Stamped ci) : Stamped (settle ci c).1 := by
  obtain ⟨hf, ht⟩ := settlementFor_spec ci c h
  unfold settle
  split
  · exact h
  · rename_i stood heq
    rw [heq] at ht
    obtain ⟨hst, hhead, hset, _⟩ := ht rfl
    obtain ⟨happ, _⟩ := applySettlement_stamped stood.fence c hst.1 hhead
    split
    · rename_i f' heq2
      rw [heq2] at happ
      refine ⟨happ, ?_⟩
      intro e he
      rcases mem_rememberSettled he with he | he
      · exact hst.2 e he
      · subst he; exact fenceEntry_stamped f' happ
    · split
      · exact hst
      · exact h

/-- A settlement moves no head: `settle` changes the fence and the remembered fences alone. -/
theorem settle_head (ci : CI) (c : Settlement) : (settle ci c).1.head = ci.head := by
  have hsf : (settlementFor ci c).1.head = ci.head := by
    unfold settlementFor
    split
    · rfl
    · split <;> rfl
  unfold settle
  split
  · rfl
  · rename_i stood heq
    rw [heq] at hsf
    split
    · exact hsf
    · split
      · exact hsf
      · rfl

theorem reopenedFence_stamped : FenceStamped reopenedFence := ⟨by simp [reopenedFence, items], by simp [reopenedFence, items]⟩

theorem ciStep_stamped (ci : CI) (s : RunStep) (h : Stamped ci) : Stamped (ciStep ci s) := by
  unfold ciStep
  split
  · exact h
  · split
    · exact settle_stamped ci _ h
    · split
      · exact ⟨reopenedFence_stamped, h.2⟩
      · exact h

theorem foldl_stamped : ∀ (ss : List RunStep) (ci : CI), Stamped ci → Stamped (ss.foldl ciStep ci)
  | [], _, h => h
  | s :: rest, ci, h => foldl_stamped rest _ (ciStep_stamped ci s h)

/-! ## What each step function does to the CI part and the run -/

/-- The run a record replays from: its open run's anchor and steps, or the record itself and no
steps when no run is open (the run an arrival opens starts there). -/
def baseOf (pr : PR) : CI × List RunStep :=
  match pr.run with
  | some r => (anchorCI r, items r.steps)
  | none => (pr.ci, [])

/-- `res` leaves the CI part, the run, the clock and the state as they were. -/
def Same (pr res : PR) : Prop :=
  res.ci = pr.ci ∧ res.run = pr.run ∧ res.headUpdatedAt = pr.headUpdatedAt ∧ res.state = pr.state

/-- `res` is the replay of `pr`'s run, or of the run it opens, with `extra` steps appended: the
record `q` it replays holds `pr`'s head, verdict and merge-read fence, and the run `r` holds
`pr`'s anchor and steps and then `extra`. -/
def ReplayOf (pr res : PR) (extra : List RunStep) : Prop :=
  ∃ q r, q.run = some r ∧ res.ci = (replayRun q).ci ∧ res.run = (replayRun q).run ∧ res.verdict = (replayRun q).verdict ∧
    anchorCI r = (baseOf pr).1 ∧ items r.steps = (baseOf pr).2 ++ extra ∧ q.ci.head = pr.ci.head ∧ q.verdict = pr.verdict ∧
    res.headUpdatedAt = pr.headUpdatedAt ∧ res.state = pr.state ∧ q.mergeReadFence = pr.mergeReadFence

/-- With no run open, `res` changes the CI part by `f` and opens none. -/
def Direct (pr res : PR) (f : CI → CI) : Prop :=
  pr.run = none ∧ res.run = none ∧ res.ci = f pr.ci ∧ res.headUpdatedAt = pr.headUpdatedAt ∧ res.state = pr.state

def setHead (ci : CI) (h : String) : CI := { ci with head := h }

theorem ciStep_headStep (ci : CI) (h : String) (a : Arrival) (hh : h ≠ "") :
    ciStep ci (headStep h a) = setHead ci h := by
  simp [ciStep, headStep, hh, setHead]

theorem replayRun_clock (q : PR) (r : HeadRun) (hq : q.run = some r) : (replayRun q).headUpdatedAt = q.headUpdatedAt :=
  (replayRun_shape q r hq).2.1

theorem replayRun_state (q : PR) (r : HeadRun) (hq : q.run = some r) : (replayRun q).state = q.state :=
  (replayRun_shape q r hq).2.2.1

theorem applyPushDropping_kind (pr : PR) (p : Push) :
    (pr.run = none ∧ Same pr (applyPushDropping pr p).1) ∨ ReplayOf pr (applyPushDropping pr p).1 [] := by
  cases hr : pr.run with
  | none =>
    left
    refine ⟨rfl, ?_⟩
    simp only [applyPushDropping, hr]
    exact ⟨rfl, hr ▸ rfl, rfl, rfl⟩
  | some r =>
    right
    simp only [applyPushDropping, hr]
    refine ⟨_, _, rfl, rfl, rfl, rfl, ?_, ?_, rfl, rfl, ?_, ?_, rfl⟩
    · simp [baseOf, hr, anchorCI]
    · simp [baseOf, hr]
    · rw [replayRun_clock _ _ rfl]
    · rw [replayRun_state _ _ rfl]

theorem nameMove_kind (pr : PR) (n : Named) :
    Same pr (nameMove pr n) ∨ ReplayOf pr (nameMove pr n) [] := by
  unfold nameMove
  cases hr : pr.run with
  | none => left; exact ⟨rfl, rfl, rfl, rfl⟩
  | some r =>
    simp only
    split
    · left; exact ⟨rfl, rfl, rfl, rfl⟩
    · right
      refine ⟨_, _, rfl, rfl, rfl, rfl, ?_, ?_, rfl, rfl, ?_, ?_, rfl⟩
      · simp [baseOf, hr, anchorCI]
      · simp [baseOf, hr]
      · rw [replayRun_clock _ _ rfl]
      · rw [replayRun_state _ _ rfl]

theorem runStep_kind (pr : PR) (r : HeadRun) (hr : pr.run = some r) (s : RunStep) :
    ReplayOf pr (runStep pr s) [s] := by
  unfold runStep
  rw [hr]
  refine ⟨_, _, rfl, rfl, rfl, rfl, ?_, ?_, rfl, rfl, ?_, ?_, rfl⟩
  · simp [baseOf, hr, anchorCI]
  · simp [baseOf, hr, items_some]
  · rw [replayRun_clock _ _ rfl]
  · rw [replayRun_state _ _ rfl]

theorem advancePullRequestHead_kind (pr : PR) (a : Arrival) (h : String) :
    ReplayOf pr (advancePullRequestHead pr a h) [headStep h a] ∨
      (Direct pr (advancePullRequestHead pr a h) (fun ci => setHead ci h) ∧
        advancePullRequestHead pr a h = (advance pr a h none).1) := by
  unfold advancePullRequestHead
  cases hr : pr.run with
  | some r =>
    left
    simp only
    obtain ⟨q, r', hq, hci, hrun, hver, ha, hs, hh, hv, hcl, hst⟩ := runStep_kind pr r hr (headStep h a)
    exact ⟨q, r', hq, hci, hrun, hver, ha, hs, hh, hv, hcl, hst⟩
  | none =>
    simp only
    split
    · right
      refine ⟨⟨hr, ?_, rfl, rfl, rfl⟩, rfl⟩
      rw [advance_run]; exact hr
    · rename_i pr₀ heq
      left
      split at heq
      · cases heq
      · have hp := (Option.some.inj heq).symm
        obtain ⟨q, r', hq, hci, hrun, hver, ha, hs, hh, hv, hcl, hst, hfe⟩ := runStep_kind pr₀ _ (by rw [hp]) (headStep h a)
        refine ⟨q, r', hq, hci, hrun, hver, ?_, ?_, hh.trans (by rw [hp]), hv.trans (by rw [hp]),
          hcl.trans (by rw [hp]), hst.trans (by rw [hp]), hfe.trans (by rw [hp])⟩
        · rw [ha, hp]; simp [baseOf, hr, anchorCI, judgementOf]
        · rw [hs, hp]; simp [baseOf, hr, items_none]

theorem withStep_kind (pr : PR) (s : RunStep) :
    ReplayOf pr (withStep pr s) [s] ∨ Direct pr (withStep pr s) (fun ci => ciStep ci s) := by
  unfold withStep
  cases hr : pr.run with
  | some r => left; exact runStep_kind pr r hr s
  | none =>
    right
    refine ⟨hr, ?_, applyStep_ci pr s none zeroTime, applyStep_clock pr s none zeroTime, applyStep_state pr s none zeroTime⟩
    rw [applyStep_run]; exact hr

theorem applyCheckSettlement_kind (pr : PR) (c : Settlement) :
    Direct pr (applyCheckSettlement pr c).1 (fun ci => (settle ci c).1) ∨
      (∃ r, pr.run = some r ∧ redundantSettlement pr r (candidateOf c) = true ∧ Same pr (applyCheckSettlement pr c).1) ∨
      ReplayOf pr (applyCheckSettlement pr c).1 [settlementStep (candidateOf c)] := by
  unfold applyCheckSettlement
  cases hr : pr.run with
  | none =>
    left
    simp only
    exact ⟨hr, rfl, rfl, rfl, rfl⟩
  | some r =>
    simp only
    split
    · rename_i hred
      right; left
      exact ⟨r, rfl, hred, rfl, rfl, rfl, rfl⟩
    · right; right
      exact runStep_kind pr r hr _

/-! ## The two invariants and their preservation -/

/-- The record's CI part is its run's replay. -/
def Inv1 (pr : PR) : Prop := ∀ r, pr.run = some r → pr.ci = (items r.steps).foldl ciStep (anchorCI r)

/-- The fence, every remembered fence, and the run's anchor are stamped. -/
def Inv2 (pr : PR) : Prop := Stamped pr.ci ∧ ∀ r, pr.run = some r → Stamped (anchorCI r)

theorem inv1_base (pr : PR) (h : Inv1 pr) : (baseOf pr).2.foldl ciStep (baseOf pr).1 = pr.ci := by
  unfold baseOf
  cases hr : pr.run with
  | none => rfl
  | some r => exact (h r hr).symm

theorem inv2_base (pr : PR) (h : Inv2 pr) : Stamped (baseOf pr).1 := by
  unfold baseOf
  cases hr : pr.run with
  | none => exact h.1
  | some r => exact h.2 r hr

theorem same_inv1 {pr res : PR} (hs : Same pr res) (h : Inv1 pr) : Inv1 res := by
  intro r hr; rw [hs.1]; exact h r (hs.2.1 ▸ hr)

theorem same_inv2 {pr res : PR} (hs : Same pr res) (h : Inv2 pr) : Inv2 res :=
  ⟨hs.1 ▸ h.1, fun r hr => h.2 r (hs.2.1 ▸ hr)⟩

theorem replayOf_inv1 {pr res : PR} {extra : List RunStep} (hp : ReplayOf pr res extra) : Inv1 res := by
  obtain ⟨q, r, hq, hci, hrun, _, _, _, _, _, _, _⟩ := hp
  intro r' hr'
  rw [hci]
  exact replayRun_inv1_core q r hq r' (hrun ▸ hr')

theorem replayOf_ci {pr res : PR} {extra : List RunStep} (hp : ReplayOf pr res extra) (h : Inv1 pr) :
    res.ci = extra.foldl ciStep pr.ci := by
  obtain ⟨q, r, hq, hci, _, _, ha, hs, _, _, _, _⟩ := hp
  rw [hci, (replayRun_shape q r hq).1, hs, ha, List.foldl_append, inv1_base pr h]

theorem replayOf_inv2 {pr res : PR} {extra : List RunStep} (hp : ReplayOf pr res extra) (h : Inv2 pr) : Inv2 res := by
  obtain ⟨q, r, hq, hci, hrun, _, ha, _, _, _, _, _⟩ := hp
  obtain ⟨hc, _, _, hr⟩ := replayRun_shape q r hq
  have hb : Stamped (anchorCI r) := ha ▸ inv2_base pr h
  refine ⟨?_, ?_⟩
  · rw [hci, hc]; exact foldl_stamped _ _ hb
  · intro r' hr'
    rw [hrun] at hr'
    rcases hr with hn | ⟨w, r'', _, hs', _, hanc⟩
    · rw [hn] at hr'; cases hr'
    · rw [hs'] at hr'; cases hr'
      rw [hanc]; exact foldl_stamped _ _ hb

theorem direct_inv1 {pr res : PR} {f : CI → CI} (hd : Direct pr res f) : Inv1 res := by
  intro r hr; rw [hd.2.1] at hr; cases hr

theorem direct_inv2 {pr res : PR} {f : CI → CI} (hd : Direct pr res f) (h : Inv2 pr)
    (hf : ∀ ci, Stamped ci → Stamped (f ci)) : Inv2 res := by
  refine ⟨?_, ?_⟩
  · rw [hd.2.2.1]; exact hf _ h.1
  · intro r hr; rw [hd.2.1] at hr; cases hr

theorem setHead_stamped (ci : CI) (h : String) (hs : Stamped ci) : Stamped (setHead ci h) := hs

theorem replayOf_clock {pr res : PR} {extra : List RunStep} (hp : ReplayOf pr res extra) :
    res.headUpdatedAt = pr.headUpdatedAt := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, h, _⟩ := hp
  exact h

theorem replayOf_state {pr res : PR} {extra : List RunStep} (hp : ReplayOf pr res extra) :
    res.state = pr.state := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, h, _⟩ := hp
  exact h

/-! ### The step functions, one at a time -/

theorem adv_inv1 (pr : PR) (a : Arrival) (h : String) : Inv1 (advancePullRequestHead pr a h) := by
  rcases advancePullRequestHead_kind pr a h with hk | ⟨hk, _⟩
  · exact replayOf_inv1 hk
  · exact direct_inv1 hk

theorem adv_inv2 (pr : PR) (a : Arrival) (h : String) (hi : Inv2 pr) : Inv2 (advancePullRequestHead pr a h) := by
  rcases advancePullRequestHead_kind pr a h with hk | ⟨hk, _⟩
  · exact replayOf_inv2 hk hi
  · exact direct_inv2 hk hi (fun ci hs => setHead_stamped ci h hs)

theorem adv_clock (pr : PR) (a : Arrival) (h : String) :
    (advancePullRequestHead pr a h).headUpdatedAt = pr.headUpdatedAt := by
  rcases advancePullRequestHead_kind pr a h with hk | ⟨hk, _⟩
  · exact replayOf_clock hk
  · exact hk.2.2.2.1

theorem adv_state (pr : PR) (a : Arrival) (h : String) :
    (advancePullRequestHead pr a h).state = pr.state := by
  rcases advancePullRequestHead_kind pr a h with hk | ⟨hk, _⟩
  · exact replayOf_state hk
  · exact hk.2.2.2.2

theorem adv_ci (pr : PR) (a : Arrival) (h : String) (hi : Inv1 pr) (hh : h ≠ "") :
    (advancePullRequestHead pr a h).ci = setHead pr.ci h := by
  rcases advancePullRequestHead_kind pr a h with hk | ⟨hk, _⟩
  · rw [replayOf_ci hk hi]; exact ciStep_headStep pr.ci h a hh
  · exact hk.2.2.1

theorem nameMove_inv1 (pr : PR) (n : Named) (hi : Inv1 pr) : Inv1 (nameMove pr n) := by
  rcases nameMove_kind pr n with hk | hk
  · exact same_inv1 hk hi
  · exact replayOf_inv1 hk

theorem nameMove_inv2 (pr : PR) (n : Named) (hi : Inv2 pr) : Inv2 (nameMove pr n) := by
  rcases nameMove_kind pr n with hk | hk
  · exact same_inv2 hk hi
  · exact replayOf_inv2 hk hi

theorem nameMove_proj (pr : PR) (n : Named) (hi : Inv1 pr) :
    (nameMove pr n).ci = pr.ci ∧ (nameMove pr n).headUpdatedAt = pr.headUpdatedAt ∧ (nameMove pr n).state = pr.state := by
  rcases nameMove_kind pr n with hk | hk
  · exact ⟨hk.1, hk.2.2.1, hk.2.2.2⟩
  · exact ⟨by rw [replayOf_ci hk hi]; rfl, replayOf_clock hk, replayOf_state hk⟩

theorem push_inv (pr : PR) (p : Push) :
    (Inv1 pr → Inv1 (applyPush pr p)) ∧ (Inv2 pr → Inv2 (applyPush pr p)) ∧
    (Inv1 pr → (applyPush pr p).ci = pr.ci ∧ (applyPush pr p).headUpdatedAt = pr.headUpdatedAt ∧
      (applyPush pr p).state = pr.state) := by
  unfold applyPush
  rcases applyPushDropping_kind pr p with ⟨_, hk⟩ | hk
  · exact ⟨same_inv1 hk, same_inv2 hk, fun _ => ⟨hk.1, hk.2.2.1, hk.2.2.2⟩⟩
  · exact ⟨fun _ => replayOf_inv1 hk, replayOf_inv2 hk,
      fun h => ⟨by rw [replayOf_ci hk h]; rfl, replayOf_clock hk, replayOf_state hk⟩⟩

theorem withStep_inv (pr : PR) (s : RunStep) :
    (Inv1 (withStep pr s)) ∧ (Inv2 pr → Inv2 (withStep pr s)) ∧
    (Inv1 pr → (withStep pr s).ci = ciStep pr.ci s ∧ (withStep pr s).headUpdatedAt = pr.headUpdatedAt ∧
      (withStep pr s).state = pr.state) := by
  rcases withStep_kind pr s with hk | hk
  · exact ⟨replayOf_inv1 hk, replayOf_inv2 hk, fun h => ⟨by rw [replayOf_ci hk h]; rfl, replayOf_clock hk, replayOf_state hk⟩⟩
  · exact ⟨direct_inv1 hk, fun h => direct_inv2 hk h (fun ci hc => ciStep_stamped ci s hc),
      fun _ => ⟨hk.2.2.1, hk.2.2.2.1, hk.2.2.2.2⟩⟩

/-- A settlement `settle` says is not applied leaves the CI part as it was: every branch of
`settle` that answers false answers the CI part it was given. -/
theorem settle_unapplied (ci : CI) (c : Settlement) (h : (settle ci c).2 = false) : (settle ci c).1 = ci := by
  unfold settle at h ⊢
  split
  · rfl
  · rename_i stood heq
    rw [heq] at h
    simp only at h
    split
    · rename_i f' heq2
      rw [heq2] at h
      cases h
    · rename_i heq2
      rw [heq2] at h
      simp only at h ⊢
      split
      · rename_i hc
        simp only [hc, ite_true] at h
        cases h
      · rfl

/-- A settlement `redundantSettlement` drops changes nothing of the CI part: it is one `settle`
does not apply. -/
theorem redundant_unapplied (pr : PR) (r : HeadRun) (c : Settlement) (h : redundantSettlement pr r c = true) :
    (settle pr.ci (candidateOf c)).1 = pr.ci := by
  unfold redundantSettlement at h
  rw [Bool.and_eq_true] at h
  exact settle_unapplied pr.ci _ (by simpa using h.2)

theorem settle_step_inv (pr : PR) (c : Settlement) :
    (Inv1 pr → Inv1 (applyCheckSettlement pr c).1) ∧ (Inv2 pr → Inv2 (applyCheckSettlement pr c).1) ∧
    (Inv1 pr → (applyCheckSettlement pr c).1.ci = (settle pr.ci c).1 ∧
      (applyCheckSettlement pr c).1.headUpdatedAt = pr.headUpdatedAt ∧
      (applyCheckSettlement pr c).1.state = pr.state) := by
  rcases applyCheckSettlement_kind pr c with hk | ⟨r, _, hred, hk⟩ | hk
  · exact ⟨fun _ => direct_inv1 hk, fun h => direct_inv2 hk h (fun ci hs => settle_stamped ci c hs),
      fun _ => ⟨hk.2.2.1, hk.2.2.2.1, hk.2.2.2.2⟩⟩
  · refine ⟨same_inv1 hk, same_inv2 hk, fun _ => ⟨?_, hk.2.2.1, hk.2.2.2⟩⟩
    rw [hk.1]
    have := redundant_unapplied pr r (candidateOf c) hred
    rw [candidateOf_eq, candidateOf_eq] at this
    exact this.symm
  · exact ⟨fun _ => replayOf_inv1 hk, replayOf_inv2 hk,
      fun h1 => ⟨by rw [replayOf_ci hk h1]; rfl, replayOf_clock hk, replayOf_state hk⟩⟩

/-! ### One fact of the workflow -/

/-- The CI part, the clock and the state of a record. -/
def proj (pr : PR) : CI × Time × String := (pr.ci, pr.headUpdatedAt, pr.state)

/-- Whether a fact at head `h` moves the head of a record whose CI part is `ci` (`MovesBy`). -/
def movesCI (ci : CI) (h : String) : Bool := h != "" && h != ci.head

/-- `SynchronizeNeedsHeadRead` of a synchronize from `b` to `h` at `t`, read off the CI part, the
clock and the state. -/
def needsReadCI (w : CI × Time × String) (h b : String) (t : Time) : Bool :=
  w.2.2 == stateOpen && b != "" && h != "" && b != w.1.head && !isZero t && !decide (t < w.2.1)

theorem needsRead_proj (pr : PR) (h b s : String) (t : Time) :
    synchronizeNeedsHeadRead pr { before := b, sha := h, sender := s, time := t } = needsReadCI (proj pr) h b t := rfl

/-- What one fact does to the CI part, the clock and the state, read off the facts alone: pushes
and reads do nothing to them. -/
def ciEv (w : CI × Time × String) : Input → CI × Time × String
  | .push _ => w
  | .sync h b _ t =>
    if lateLifecycle t w.2.1 then w
    else if needsReadCI w h b t && sameInstant t w.2.1 then w
    else ((if movesCI w.1 h then setHead w.1 h else w.1), latestClock w.2.1 t, w.2.2)
  | .close h t =>
    if lateLifecycle t w.2.1 then w
    else ((if movesCI w.1 h then setHead w.1 h else w.1), latestClock w.2.1 t, stateClosed)
  | .settle c => ((settle w.1 c).1, w.2)
  | .reopen h t =>
    if lateLifecycle t w.2.1 || (w.2.2 == stateOpen && !decide (t > w.2.1)) then w
    else ({ (if movesCI w.1 h then setHead w.1 h else w.1) with fence := reopenedFence }, latestClock w.2.1 t, stateOpen)
  | .read _ => w

theorem movesBy_ci (pr : PR) (h : String) : movesBy pr h = movesCI pr.ci h := rfl

theorem movesCI_ne {ci : CI} {h : String} (hm : movesCI ci h = true) : h ≠ "" := by
  simp only [movesCI, Bool.and_eq_true, bne_iff_ne, ne_eq] at hm; exact hm.1

/-- What `Reopen` leaves, on a record whose CI part is its run's replay. -/
theorem reopen_proj (pr : PR) (h : String) (h1 : Inv1 pr) :
    Inv1 (reopen pr h) ∧ (Inv2 pr → Inv2 (reopen pr h)) ∧
    (reopen pr h).ci = { (if movesCI pr.ci h then setHead pr.ci h else pr.ci) with fence := reopenedFence } ∧
    (reopen pr h).headUpdatedAt = pr.headUpdatedAt ∧ (reopen pr h).state = pr.state := by
  unfold reopen
  generalize hp1 : (if movesBy pr h = true then advancePullRequestHead pr noArrival h else pr) = pr1
  have h1' : Inv1 pr1 := by
    rw [← hp1]; split
    · exact adv_inv1 _ _ _
    · exact h1
  have h2' : Inv2 pr → Inv2 pr1 := by
    intro h2
    rw [← hp1]; split
    · exact adv_inv2 _ _ _ h2
    · exact h2
  have hci1 : pr1.ci = (if movesCI pr.ci h = true then setHead pr.ci h else pr.ci) := by
    rw [← hp1, ← movesBy_ci]
    by_cases hm : movesBy pr h = true
    · simp only [hm, ite_true]
      exact adv_ci pr _ h h1 (movesCI_ne (by rwa [movesBy_ci] at hm))
    · simp only [hm, Bool.false_eq_true, ite_false]
  have hcl1 : pr1.headUpdatedAt = pr.headUpdatedAt := by
    rw [← hp1]; split
    · exact adv_clock _ _ _
    · rfl
  have hst1 : pr1.state = pr.state := by
    rw [← hp1]; split
    · exact adv_state _ _ _
    · rfl
  obtain ⟨hi1, hi2, hrest⟩ := withStep_inv pr1 reopenStep
  obtain ⟨hc, hk, hs⟩ := hrest h1'
  refine ⟨hi1, fun h2 => hi2 (h2' h2), ?_, hk.trans hcl1, hs.trans hst1⟩
  rw [hc, hci1]
  simp [ciStep, reopenStep]

theorem reopenAt_eq (pr : PR) (h : String) (t : Time)
    (hc : (lateLifecycle t pr.headUpdatedAt || (pr.state == stateOpen && !decide (t > pr.headUpdatedAt))) = false) :
    reopenAt pr h t =
      { reopen pr h with ci := { (reopen pr h).ci with fence := reopenedFence }, verdict := unreadVerdict, state := stateOpen,
                         headUpdatedAt := latestClock pr.headUpdatedAt t } := by
  unfold reopenAt
  rw [ite_eq_right (by simpa using hc)]

theorem reopenAt_stays (pr : PR) (h : String) (t : Time)
    (hc : (lateLifecycle t pr.headUpdatedAt || (pr.state == stateOpen && !decide (t > pr.headUpdatedAt))) = true) :
    reopenAt pr h t = pr := by
  unfold reopenAt
  rw [ite_eq_left (by simpa using hc)]

theorem step_inv (pr : PR) (x : Input) (h1 : Inv1 pr) :
    Inv1 (step pr x) ∧ (Inv2 pr → Inv2 (step pr x)) ∧ proj (step pr x) = ciEv (proj pr) x := by
  cases x with
  | push p =>
    obtain ⟨i1, i2, hp⟩ := push_inv pr p
    obtain ⟨hc, hk, hs⟩ := hp h1
    refine ⟨i1 h1, i2, ?_⟩
    simp only [proj, step, ciEv, hc, hk, hs]
  | sync h b s t =>
    show Inv1 (synchronize pr h b s t) ∧ (Inv2 pr → Inv2 (synchronize pr h b s t)) ∧
      proj (synchronize pr h b s t) = ciEv (pr.ci, pr.headUpdatedAt, pr.state) (.sync h b s t)
    unfold synchronize
    cases hl : lateLifecycle t pr.headUpdatedAt with
    | true =>
      simp only [ite_true]
      obtain ⟨hc, hk, hs⟩ := nameMove_proj pr { before := b, sha := h, sender := s, time := t } h1
      refine ⟨nameMove_inv1 pr _ h1, nameMove_inv2 pr _, ?_⟩
      simp only [proj, ciEv, hl, ite_true, hc, hk, hs]
    | false =>
      simp only [Bool.false_eq_true, ite_false]
      cases hn : (synchronizeNeedsHeadRead pr { before := b, sha := h, sender := s, time := t } &&
          sameInstant t pr.headUpdatedAt) with
      | true =>
        have hn' : (needsReadCI (pr.ci, pr.headUpdatedAt, pr.state) h b t && sameInstant t pr.headUpdatedAt) = true := hn
        simp only [ite_true]
        refine ⟨h1, id, ?_⟩
        simp only [proj, ciEv, hl, hn', Bool.false_eq_true, ite_false, ite_true]
      | false =>
        have hn' : (needsReadCI (pr.ci, pr.headUpdatedAt, pr.state) h b t && sameInstant t pr.headUpdatedAt) = false := hn
        simp only [Bool.false_eq_true, ite_false]
        cases hm : movesBy pr h with
        | true =>
          simp only [ite_true]
          have hh := movesCI_ne (by rwa [movesBy_ci] at hm)
          refine ⟨fun r hr => adv_inv1 pr _ h r hr, fun h2 => ⟨(adv_inv2 pr _ h h2).1, (adv_inv2 pr _ h h2).2⟩, ?_⟩
          rw [movesBy_ci] at hm
          simp only [proj, ciEv, hl, hn', hm, Bool.false_eq_true, ite_false, ite_true]
          rw [adv_ci pr _ h h1 hh, adv_clock, adv_state]
        | false =>
          simp only [Bool.false_eq_true, ite_false]
          obtain ⟨hc, hk, hs⟩ := nameMove_proj pr { before := b, sha := h, sender := s, time := t } h1
          refine ⟨fun r hr => nameMove_inv1 pr _ h1 r hr,
            fun h2 => ⟨(nameMove_inv2 pr _ h2).1, (nameMove_inv2 pr _ h2).2⟩, ?_⟩
          rw [movesBy_ci] at hm
          simp only [proj, ciEv, hl, hn', hm, Bool.false_eq_true, ite_false, hc, hk, hs]
  | close h t =>
    show Inv1 (closeAt pr h t) ∧ (Inv2 pr → Inv2 (closeAt pr h t)) ∧
      proj (closeAt pr h t) = ciEv (pr.ci, pr.headUpdatedAt, pr.state) (.close h t)
    unfold closeAt
    cases hl : lateLifecycle t pr.headUpdatedAt with
    | true =>
      simp only [ite_true]
      exact ⟨h1, id, by simp only [proj, ciEv, hl, ite_true]⟩
    | false =>
      simp only [Bool.false_eq_true, ite_false]
      cases hm : movesCI pr.ci h with
      | true =>
        have hh := movesCI_ne hm
        have hcond : (h != "" && h != pr.ci.head) = true := hm
        simp only [hcond, ite_true]
        refine ⟨fun r hr => adv_inv1 pr _ h r hr, fun h2 => ⟨(adv_inv2 pr _ h h2).1, (adv_inv2 pr _ h h2).2⟩, ?_⟩
        simp only [proj, ciEv, hl, hm, Bool.false_eq_true, ite_false, ite_true]
        rw [adv_ci pr _ h h1 hh, adv_clock]
      | false =>
        have hcond : (h != "" && h != pr.ci.head) = false := hm
        simp only [hcond, Bool.false_eq_true, ite_false]
        exact ⟨fun r hr => h1 r hr, fun h2 => ⟨h2.1, h2.2⟩, by simp only [proj, ciEv, hl, hm, Bool.false_eq_true, ite_false]⟩
  | settle c =>
    obtain ⟨i1, i2, hp⟩ := settle_step_inv pr c
    obtain ⟨hc, hk, hs⟩ := hp h1
    refine ⟨i1 h1, i2, ?_⟩
    simp only [proj, step, ciEv, hc, hk, hs]
  | reopen h t =>
    show Inv1 (reopenAt pr h t) ∧ (Inv2 pr → Inv2 (reopenAt pr h t)) ∧
      proj (reopenAt pr h t) = ciEv (pr.ci, pr.headUpdatedAt, pr.state) (.reopen h t)
    cases hc : (lateLifecycle t pr.headUpdatedAt || (pr.state == stateOpen && !decide (t > pr.headUpdatedAt))) with
    | true =>
      rw [reopenAt_stays pr h t hc]
      refine ⟨h1, id, ?_⟩
      simp only [proj, ciEv]
      rw [ite_eq_left (by simpa using hc)]
    | false =>
      rw [reopenAt_eq pr h t hc]
      obtain ⟨r1, r2, rci, _, _⟩ := reopen_proj pr h h1
      have hfence : (reopen pr h).ci.fence = reopenedFence := by rw [rci]
      have hsame : { (reopen pr h).ci with fence := reopenedFence } = (reopen pr h).ci := by
        rw [← hfence]
      refine ⟨?_, ?_, ?_⟩
      · intro r hr
        simp only at hr ⊢
        rw [hsame]
        exact r1 r hr
      · intro h2
        refine ⟨?_, fun r hr => (r2 h2).2 r hr⟩
        simp only
        rw [hsame]
        exact (r2 h2).1
      · simp only [proj, ciEv]
        rw [ite_eq_right (by simpa using hc), hsame, rci]
  | read v => exact ⟨h1, fun h2 => h2, rfl⟩

/-! ## The CI judgement does not depend on the pushes -/

theorem main_proj : ∀ (xs : List Input) (pr : PR), Inv1 pr → proj (runFrom pr xs) = xs.foldl ciEv (proj pr)
  | [], _, _ => rfl
  | x :: xs, pr, h1 => by
    simp only [runFrom, List.foldl_cons]
    rw [← (step_inv pr x h1).2.2]
    exact main_proj xs (step pr x) (step_inv pr x h1).1

theorem main_inv1 : ∀ (xs : List Input) (pr : PR), Inv1 pr → Inv1 (runFrom pr xs)
  | [], _, h => h
  | x :: xs, pr, h => by
    simp only [runFrom, List.foldl_cons]
    exact main_inv1 xs (step pr x) (step_inv pr x h).1

theorem openedPR_inv1 (h : String) (t : Time) : Inv1 (openedPR h t) := fun _ hr => by cases hr

theorem openedPR_inv2 (h : String) (t : Time) : Inv2 (openedPR h t) :=
  ⟨⟨⟨by simp [openedPR, emptyFence, items], by simp [openedPR, emptyFence, items]⟩, by simp [openedPR, items]⟩,
   fun _ hr => by cases hr⟩

/-- **The pushes decide no CI judgement** (#2379's promise, "every order of a pull request's
pushes gives the pushes-first judgement", for the CI judgement): from the record the workflow
opens, the CI part (head, fence, remembered fences), the clock and the state after any sequence of
facts are a function of its facts that are no push: every settlement delivered any number of
times, renumbered or not, a reopen at any head, the empty one too. -/
theorem ci_is_a_function_of_the_ci_inputs (h : String) (t : Time) (xs : List Input) :
    proj (runFrom (openedPR h t) xs) = xs.foldl ciEv (proj (openedPR h t)) :=
  main_proj xs (openedPR h t) (openedPR_inv1 h t)

/-- The facts the CI judgement reads: every fact but a push and a read of GitHub's verdict. -/
def ciInputs : List Input → List Input
  | [] => []
  | .push _ :: xs => ciInputs xs
  | .read _ :: xs => ciInputs xs
  | x :: xs => x :: ciInputs xs

theorem foldl_ciEv_ciInputs : ∀ (xs : List Input) (w : CI × Time × String), xs.foldl ciEv w = (ciInputs xs).foldl ciEv w
  | [], _ => rfl
  | x :: xs, w => by
    cases x <;> simp only [List.foldl_cons, ciInputs, ciEv] <;> exact foldl_ciEv_ciInputs xs _

/-- **Push order never changes the CI judgement**, with no condition: two sequences of facts
with the same facts that are no push, in the same order, give the same CI judgement, wherever
their pushes fall, in whatever order, delivered twice or lost. -/
theorem push_order_never_changes_the_ci_judgement (h : String) (t : Time) (xs ys : List Input)
    (hsame : ciInputs xs = ciInputs ys) :
    (runFrom (openedPR h t) xs).ci = (runFrom (openedPR h t) ys).ci := by
  have hx := ci_is_a_function_of_the_ci_inputs h t xs
  have hy := ci_is_a_function_of_the_ci_inputs h t ys
  rw [foldl_ciEv_ciInputs, hsame, ← foldl_ciEv_ciInputs] at hx
  have := hx.trans hy.symm
  exact congrArg Prod.fst this

/-! ## The CI results a pull request holds belong only to their commit -/

theorem main_inv2 : ∀ (xs : List Input) (pr : PR), Inv1 pr → Inv2 pr → Inv2 (runFrom pr xs)
  | [], _, _, h => h
  | x :: xs, pr, h1, h2 => by
    simp only [runFrom, List.foldl_cons]
    exact main_inv2 xs (step pr x) (step_inv pr x h1).1 ((step_inv pr x h1).2.1 h2)

/-- **CI results stored for a pull request belong only to their commit**: in every reachable
state, every check run the fence holds and every commit status it keeps is stamped with the head
the fence stands at (`CheckedHead`), every fence the pull request remembers for a settled head
holds only that head's, and so does the anchor of an open head run and what it remembers. -/
theorem fence_holds_only_its_heads_runs (h : String) (t : Time) (xs : List Input) :
    Stamped (runFrom (openedPR h t) xs).ci ∧
      ∀ r, (runFrom (openedPR h t) xs).run = some r → Stamped (anchorCI r) :=
  main_inv2 xs (openedPR h t) (openedPR_inv1 h t) (openedPR_inv2 h t)

/-- The runs the code reports as the current head's own (`HeadRuns`) are the fence's runs when
the fence stands for the current head (`Settled`), and none otherwise: no CI result of another
commit is ever read as the head's. -/
theorem headRuns_are_the_fence_iff_settled (h : String) (t : Time) (xs : List Input) :
    items (headRuns (runFrom (openedPR h t) xs)) =
      if settled (runFrom (openedPR h t) xs) then items (runFrom (openedPR h t) xs).ci.fence.checkRuns else [] := by
  have hs := (fence_holds_only_its_heads_runs h t xs).1.1.1
  generalize runFrom (openedPR h t) xs = pr at hs ⊢
  unfold headRuns
  rw [items_grown]
  by_cases hset : settled pr = true
  · rw [ite_eq_left hset]
    unfold settled at hset
    simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at hset
    apply List.filter_eq_self.mpr
    intro r hr
    have := hs r hr
    rw [this, hset.2]
    simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq, and_true]
    exact hset.2 ▸ hset.1
  · rw [ite_eq_right hset]
    unfold settled at hset
    apply List.filter_eq_nil_iff.mpr
    intro r hr
    have := hs r hr
    simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq, not_and] at hset
    simp only [this, Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq, not_and]
    exact hset

/-! ## A verdict cleared when the head moves (#5398) -/

/-- **The function's promise:** `advance` to another head leaves GitHub's verdict unread: any
push may change the code GitHub answered about, and the time it was read goes with it. -/
theorem advance_clears_the_verdict (pr : PR) (a : Arrival) (h : String) (n : Slice Named) (hh : h ≠ pr.ci.head) :
    (advance pr a h n).1.verdict = unreadVerdict := by
  simp [advance, hh]

/-- The last head step of a replay to a head its steps before it did not stand at leaves the
verdict unread, and what `replayRun` does after its steps never puts back a verdict of another
head. -/
theorem replay_to_another_head_clears_the_verdict (q : PR) (r : HeadRun) (hq : q.run = some r)
    (l : List RunStep) (h : String) (a : Arrival) (hsteps : items r.steps = l ++ [headStep h a]) (hh : h ≠ "")
    (hne : h ≠ (l.foldl ciStep (anchorCI r)).head) (hqh : h ≠ q.ci.head) :
    (replayRun q).verdict = unreadVerdict := by
  rw [replayRun_eq q r hq]
  generalize hres : replaySteps (replayAt0 q r) (clone r.names) r.since 0 (items r.steps) = res
  obtain ⟨fin, snaps, us⟩ := res
  have hfin : fin.verdict = unreadVerdict ∧ fin.ci.head = h := by
    obtain ⟨cur', names', since', h1, h2⟩ := replaySteps_last l (headStep h a) (replayAt0 q r) (clone r.names) r.since 0
    rw [← hsteps, hres] at h1
    simp only at h1
    rw [h1]
    have hhead : (headStep h a).head != "" := by simp [headStep, hh]
    unfold applyStep
    simp only [hhead, ite_true]
    rw [replayAt0_ci] at h2
    refine ⟨advance_clears_the_verdict _ _ _ _ (by rw [h2]; exact hne), ?_⟩
    rfl
  unfold replayFinish
  simp only
  have hkeep : (if (fin.ci.head == q.ci.head && holdsRead q) = true then { fin with verdict := q.verdict } else fin) = fin := by
    apply ite_eq_right
    rw [hfin.2]
    simp [hqh]
  rw [hkeep]
  split
  · split <;> exact hfin.1
  · exact hfin.1

/-- `AdvancePullRequestHead` to another head leaves GitHub's verdict unread, in every state whose
CI part is its run's replay, whether a run is open, opens, or no run is open. -/
theorem advancePullRequestHead_clears_the_verdict (pr : PR) (a : Arrival) (h : String) (h1 : Inv1 pr)
    (hh : h ≠ "") (hne : h ≠ pr.ci.head) :
    (advancePullRequestHead pr a h).verdict = unreadVerdict := by
  rcases advancePullRequestHead_kind pr a h with hk | ⟨_, heq⟩
  · obtain ⟨q, r, hq, _, _, hver, ha, hs, hqh, _, _, _⟩ := hk
    rw [hver]
    refine replay_to_another_head_clears_the_verdict q r hq (baseOf pr).2 h a hs hh ?_ (by rw [hqh]; exact hne)
    rw [ha, inv1_base pr h1]
    exact hne
  · rw [heq]
    exact advance_clears_the_verdict pr a h none hne

/-- **A verdict cleared when the head moves**: in every reachable state, a fact that moves the
pull request's head leaves GitHub's verdict on merging it unread - its mergeability, merge
state, review requests, head checks, null reads and the times they were read - so no verdict of
another head's code is ever read as the head's. -/
theorem a_move_clears_the_verdict (h : String) (t : Time) (xs : List Input) (x : Input)
    (hm : (step (runFrom (openedPR h t) xs) x).ci.head ≠ (runFrom (openedPR h t) xs).ci.head) :
    (step (runFrom (openedPR h t) xs) x).verdict = unreadVerdict := by
  have h1 := main_inv1 xs (openedPR h t) (openedPR_inv1 h t)
  generalize runFrom (openedPR h t) xs = pr at h1 hm ⊢
  have hp := (step_inv pr x h1).2.2
  cases x with
  | push p =>
    exfalso; apply hm
    simp only [proj, ciEv, Prod.mk.injEq] at hp
    rw [hp.1]
  | sync hd b s t' =>
    show (synchronize pr hd b s t').verdict = unreadVerdict
    have hci : (synchronize pr hd b s t').ci = (proj (synchronize pr hd b s t')).1 := rfl
    unfold synchronize
    cases hl : lateLifecycle t' pr.headUpdatedAt with
    | true =>
      exfalso; apply hm
      show (synchronize pr hd b s t').ci.head = pr.ci.head
      rw [hci, show proj (synchronize pr hd b s t') = proj (step pr (.sync hd b s t')) from rfl, hp]
      simp only [proj, ciEv, hl, ite_true]
    | false =>
      simp only [Bool.false_eq_true, ite_false]
      cases hn : (synchronizeNeedsHeadRead pr { before := b, sha := hd, sender := s, time := t' } &&
          sameInstant t' pr.headUpdatedAt) with
      | true =>
        have hn' : (needsReadCI (pr.ci, pr.headUpdatedAt, pr.state) hd b t' && sameInstant t' pr.headUpdatedAt) = true := hn
        exfalso; apply hm
        show (synchronize pr hd b s t').ci.head = pr.ci.head
        rw [hci, show proj (synchronize pr hd b s t') = proj (step pr (.sync hd b s t')) from rfl, hp]
        simp only [proj, ciEv, hl, hn', Bool.false_eq_true, ite_false, ite_true]
      | false =>
        have hn' : (needsReadCI (pr.ci, pr.headUpdatedAt, pr.state) hd b t' && sameInstant t' pr.headUpdatedAt) = false := hn
        simp only [Bool.false_eq_true, ite_false]
        cases hmv : movesBy pr hd with
        | true =>
          simp only [ite_true]
          have hmc : movesCI pr.ci hd = true := by rwa [movesBy_ci] at hmv
          have hne : hd ≠ pr.ci.head := by
            simp only [movesCI, Bool.and_eq_true, bne_iff_ne, ne_eq] at hmc; exact hmc.2
          exact advancePullRequestHead_clears_the_verdict pr _ hd h1 (movesCI_ne hmc) hne
        | false =>
          exfalso; apply hm
          show (synchronize pr hd b s t').ci.head = pr.ci.head
          rw [hci, show proj (synchronize pr hd b s t') = proj (step pr (.sync hd b s t')) from rfl, hp]
          have hmc : movesCI pr.ci hd = false := by rwa [movesBy_ci] at hmv
          simp only [proj, ciEv, hl, hn', hmc, Bool.false_eq_true, ite_false]
  | close hd t' =>
    show (closeAt pr hd t').verdict = unreadVerdict
    have hci : (closeAt pr hd t').ci = (proj (closeAt pr hd t')).1 := rfl
    unfold closeAt
    cases hl : lateLifecycle t' pr.headUpdatedAt with
    | true =>
      exfalso; apply hm
      show (closeAt pr hd t').ci.head = pr.ci.head
      rw [hci, show proj (closeAt pr hd t') = proj (step pr (.close hd t')) from rfl, hp]
      simp only [proj, ciEv, hl, ite_true]
    | false =>
      simp only [Bool.false_eq_true, ite_false]
      cases hmc : movesCI pr.ci hd with
      | true =>
        have hcond : (hd != "" && hd != pr.ci.head) = true := hmc
        simp only [hcond, ite_true]
        have hne : hd ≠ pr.ci.head := by
          simp only [movesCI, Bool.and_eq_true, bne_iff_ne, ne_eq] at hmc; exact hmc.2
        exact advancePullRequestHead_clears_the_verdict pr _ hd h1 (movesCI_ne hmc) hne
      | false =>
        exfalso; apply hm
        show (closeAt pr hd t').ci.head = pr.ci.head
        rw [hci, show proj (closeAt pr hd t') = proj (step pr (.close hd t')) from rfl, hp]
        simp only [proj, ciEv, hl, hmc, Bool.false_eq_true, ite_false]
  | settle c =>
    exfalso; apply hm
    simp only [proj, ciEv, Prod.mk.injEq] at hp
    rw [hp.1, settle_head]
  | reopen hd t' =>
    show (reopenAt pr hd t').verdict = unreadVerdict
    cases hc : (lateLifecycle t' pr.headUpdatedAt || (pr.state == stateOpen && !decide (t' > pr.headUpdatedAt))) with
    | true =>
      exfalso; apply hm
      show (reopenAt pr hd t').ci.head = pr.ci.head
      rw [reopenAt_stays pr hd t' hc]
    | false =>
      rw [reopenAt_eq pr hd t' hc]
  | read v =>
    exfalso; apply hm; rfl

/-! ## The conclusion of a skipped run (#4541) -/

/-- **The conclusion of a skipped run**: a run the listener's decoder took as skipped, whose
name neither the failing nor the cancelled list of its settlement gives, comes into the fence
skipped, stamped with the settlement's head, with the verdict of the older run its settlement
names (`inheritedVerdict`): it is never read as succeeded, and only a list puts a skipped run's
name among the failed or the cancelled. -/
theorem a_skipped_run_no_list_names_stays_skipped (c : Settlement) (r : AttemptRun)
    (hr : r ∈ items c.checkRuns) (hs : r.conclusion = runSkipped)
    (hf : r.name ∉ items c.failing) (hc : r.name ∉ items c.cancelled) :
    { r with head := c.head, verdict := inheritedVerdict c { r with head := c.head } } ∈ items (stampedRuns c) := by
  have hl : listedConclusion c r.name = none := by
    unfold listedConclusion
    simp [hf, hc]
  have hst : stampedRun c r = { r with head := c.head } := by
    simp only [stampedRun, hl, hs]
    simp [runSkipped]
  unfold stampedRuns
  rw [items_some]
  refine List.mem_map.mpr ⟨r, hr, ?_⟩
  simp only [hst]

/-- A run that did not run nothing keeps no older verdict. -/
theorem inheritedVerdict_ran (c : Settlement) (r : AttemptRun) (h : ranNothing r = false) :
    inheritedVerdict c r = noVerdict := by
  unfold inheritedVerdict
  split
  · simp [h]
  · rfl

/-- A run a list names comes into the fence as the list says, the failing list first, whatever
the decoder took it for, and keeps no older verdict. -/
theorem a_listed_run_concludes_as_its_list_says (c : Settlement) (r : AttemptRun) (hr : r ∈ items c.checkRuns) :
    (r.name ∈ items c.failing →
      { r with head := c.head, conclusion := runFailed, verdict := noVerdict } ∈ items (stampedRuns c)) ∧
    (r.name ∉ items c.failing → r.name ∈ items c.cancelled →
      { r with head := c.head, conclusion := runCancelled, verdict := noVerdict } ∈ items (stampedRuns c)) := by
  unfold stampedRuns
  rw [items_some]
  refine ⟨fun hf => ?_, fun hf hc => ?_⟩
  · refine List.mem_map.mpr ⟨r, hr, ?_⟩
    have hl : listedConclusion c r.name = some runFailed := by
      unfold listedConclusion; simp [hf]
    have hst : stampedRun c r = { r with head := c.head, conclusion := runFailed } := by
      simp only [stampedRun, hl]
    have hv : inheritedVerdict c { r with head := c.head, conclusion := runFailed } = noVerdict :=
      inheritedVerdict_ran c _ (by simp [ranNothing, runFailed])
    simp only [hst, hv]
  · refine List.mem_map.mpr ⟨r, hr, ?_⟩
    have hl : listedConclusion c r.name = some runCancelled := by
      unfold listedConclusion; simp [hf, hc]
    have hst : stampedRun c r = { r with head := c.head, conclusion := runCancelled } := by
      simp only [stampedRun, hl]
    have hv : inheritedVerdict c { r with head := c.head, conclusion := runCancelled } = noVerdict :=
      inheritedVerdict_ran c _ (by simp [ranNothing, runCancelled])
    simp only [hst, hv]

/-! ## A check whose newest run skipped keeps its older run's verdict (#9288) -/

/-- A run a settlement brings in keeps a verdict only when it ran nothing, and then the verdict of
an older run that concluded. -/
theorem stampedRuns_verdicts_are_older {x : AttemptRun} {c : Settlement} (h : x ∈ items (stampedRuns c)) :
    x.verdict = noVerdict ∨ (ranNothing x = true ∧ x.verdict.id < x.id ∧ x.verdict.conclusion ≠ "") := by
  unfold stampedRuns at h
  rw [items_some] at h
  simp only [List.mem_map] at h
  obtain ⟨r, _, hx⟩ := h
  subst hx
  generalize stampedRun c r = s
  unfold inheritedVerdict
  split
  · split
    · rename_i hc
      simp only [Bool.and_eq_true, decide_eq_true_eq, bne_iff_ne, ne_eq] at hc
      exact Or.inr ⟨hc.1.1, hc.1.2, hc.2⟩
    · exact Or.inl rfl
  · exact Or.inl rfl

/-- A run takes no verdict of itself or of a newer run: in the fence a settlement builds, a run
keeps a verdict only when it ran nothing, and then the verdict of an older run. -/
theorem mergeAttemptSets_verdicts_are_older {x : AttemptRun} {a b : Slice AttemptRun}
    (h : x ∈ items (mergeAttemptSets a b)) :
    x.verdict = noVerdict ∨ (ranNothing x = true ∧ x.verdict.id < x.id) := by
  unfold mergeAttemptSets at h
  rw [items_some] at h
  have h1 := mem_sortByName h
  simp only [List.mem_map] at h1
  obtain ⟨y, _, hx⟩ := h1
  subst hx
  simp only [withVerdict]
  split
  · rename_i hc
    simp only [Bool.and_eq_true, decide_eq_true_eq] at hc
    exact Or.inr ⟨hc.1, hc.2⟩
  · exact Or.inl rfl

theorem perm_insertByName (r : AttemptRun) : ∀ l : List AttemptRun, (insertByName r l).Perm (r :: l)
  | [] => by simp [insertByName]
  | y :: ys => by
    unfold insertByName
    split
    · exact List.Perm.refl _
    · exact ((perm_insertByName r ys).cons y).trans (List.Perm.swap r y ys)

theorem perm_sortByName_aux : ∀ (l acc : List AttemptRun),
    (l.foldl (fun acc r => insertByName r acc) acc).Perm (acc ++ l)
  | [], acc => by simp
  | r :: rs, acc => by
    rw [List.foldl_cons]
    refine (perm_sortByName_aux rs _).trans ?_
    refine ((perm_insertByName r acc).append_right rs).trans ?_
    exact List.perm_middle.symm

theorem nodup_names_upsertRunGe (m : List AttemptRun) (r : AttemptRun) (h : (m.map (·.name)).Nodup) :
    ((upsertRunGe m r).map (·.name)).Nodup := by
  unfold upsertRunGe
  split
  · rename_i hnone
    rw [List.find?_eq_none] at hnone
    rw [List.map_append]
    refine List.nodup_append.mpr ⟨h, by simp, ?_⟩
    intro a ha b hb hab
    simp only [List.map_cons, List.map_nil, List.mem_singleton] at hb
    obtain ⟨y, hy, rfl⟩ := List.mem_map.mp ha
    exact hnone y hy (by simp [hab, hb])
  · split
    · have hsame : (m.map (fun x => if x.name == r.name then r else x)).map (·.name) = m.map (·.name) := by
        rw [List.map_map]
        apply List.map_congr_left
        intro x _
        simp only [Function.comp]
        split
        · rename_i hx; exact (beq_iff_eq.mp hx).symm
        · rfl
      rw [hsame]; exact h
    · exact h

theorem nodup_names_foldl_upsert : ∀ (l acc : List AttemptRun), (acc.map (·.name)).Nodup →
    ((l.foldl upsertRunGe acc).map (·.name)).Nodup
  | [], _, h => h
  | r :: rs, acc, h => nodup_names_foldl_upsert rs _ (nodup_names_upsertRunGe acc r h)

/-- The fence a settlement builds holds one run of each check name. -/
theorem mergeAttemptSets_names_nodup (a b : Slice AttemptRun) :
    ((items (mergeAttemptSets a b)).map (·.name)).Nodup := by
  unfold mergeAttemptSets sortByName
  rw [items_some]
  refine ((perm_sortByName_aux _ []).map _).nodup_iff.mpr ?_
  rw [List.nil_append, List.map_map]
  have hname : ((·.name) ∘ withVerdict ((items a ++ items b).foldl upsertVerdict [])) = (·.name : AttemptRun → String) := by
    funext x; rfl
  rw [hname]
  exact nodup_names_foldl_upsert _ [] List.nodup_nil

theorem eq_of_nodup_names : ∀ (l : List AttemptRun), (l.map (·.name)).Nodup →
    ∀ x ∈ l, ∀ y ∈ l, x.name = y.name → x = y
  | [], _, x, hx, _, _, _ => by simp at hx
  | a :: t, h, x, hx, y, hy, hxy => by
    rw [List.map_cons, List.nodup_cons] at h
    rcases List.mem_cons.mp hx with hx | hx <;> rcases List.mem_cons.mp hy with hy | hy
    · rw [hx, hy]
    · exact absurd (List.mem_map.mpr ⟨y, hy, by rw [← hxy, hx]⟩) h.1
    · exact absurd (List.mem_map.mpr ⟨x, hx, by rw [hxy, hy]⟩) h.1
    · exact eq_of_nodup_names t h.2 x hx y hy hxy

theorem decideStep_other {n : String} {r : AttemptRun} (h : r.name ≠ n) (acc : Option String) :
    decideStep n acc r = acc := by
  simp [decideStep, h]

theorem foldl_decideStep_only (n k : String) (x : AttemptRun) (hn : x.name = n) (hk : ∀ acc, decideStep n acc x = some k) :
    ∀ (fence : List AttemptRun) (acc : Option String), (∀ y ∈ fence, y.name = n → y = x) →
      (x ∈ fence ∨ acc = some k) → fence.foldl (decideStep n) acc = some k
  | [], acc, _, h => by
    rcases h with h | h
    · simp at h
    · exact h
  | y :: ys, acc, honly, h => by
    rw [List.foldl_cons]
    apply foldl_decideStep_only n k x hn hk ys
    · exact fun z hz hzn => honly z (List.mem_cons_of_mem y hz) hzn
    · by_cases hy : y.name = n
      · have hyx := honly y (by simp) hy
        subst hyx
        exact Or.inr (hk acc)
      · rw [decideStep_other hy]
        rcases h with h | h
        · rcases List.mem_cons.mp h with h | h
          · exact absurd (h ▸ hn) hy
          · exact Or.inl h
        · exact Or.inr h

theorem decidedStep_keeps {fence : List AttemptRun} {k n : String} {kept : List String} {r : AttemptRun}
    (h : n ∈ kept) : n ∈ decidedStep fence k kept r := by
  unfold decidedStep
  split
  · exact List.mem_append_left _ h
  · exact h

theorem decidedStep_adds {fence : List AttemptRun} {k : String} {kept : List String} {r : AttemptRun}
    (h : decidedOf fence r.name = some k) : r.name ∈ decidedStep fence k kept r := by
  unfold decidedStep
  split
  · exact List.mem_append_right _ (List.mem_singleton_self _)
  · rename_i hc
    simpa [h] using hc

theorem decidedStep_sub {fence : List AttemptRun} {k n : String} {kept : List String} {r : AttemptRun}
    (h : n ∈ decidedStep fence k kept r) : n ∈ kept ∨ (n = r.name ∧ decidedOf fence r.name = some k) := by
  unfold decidedStep at h
  split at h
  · rename_i hc
    simp only [Bool.and_eq_true, beq_iff_eq] at hc
    rcases List.mem_append.mp h with h | h
    · exact Or.inl h
    · exact Or.inr ⟨List.mem_singleton.mp h, hc.1⟩
  · exact Or.inl h

theorem foldl_decidedStep_keeps (fence : List AttemptRun) (k : String) :
    ∀ (l : List AttemptRun) (kept : List String) (n : String), n ∈ kept → n ∈ l.foldl (decidedStep fence k) kept
  | [], _, _, h => h
  | _ :: rs, _, n, h => foldl_decidedStep_keeps fence k rs _ n (decidedStep_keeps h)

theorem foldl_decidedStep_adds (fence : List AttemptRun) (k : String) :
    ∀ (l : List AttemptRun) (kept : List String) (r : AttemptRun), r ∈ l → decidedOf fence r.name = some k →
      r.name ∈ l.foldl (decidedStep fence k) kept
  | [], _, _, h, _ => by simp at h
  | y :: ys, kept, r, h, hd => by
    rw [List.foldl_cons]
    rcases List.mem_cons.mp h with h | h
    · subst h; exact foldl_decidedStep_keeps fence k ys _ _ (decidedStep_adds hd)
    · exact foldl_decidedStep_adds fence k ys _ r h hd

/-- A name a list of `concludedBy` may hold: one the fence decides as that list says, or decides
nothing of. -/
def DecidedAs (fence : List AttemptRun) (k n : String) : Prop := decidedOf fence n = none ∨ decidedOf fence n = some k

theorem foldl_decidedStep_sub (fence : List AttemptRun) (k : String) :
    ∀ (l : List AttemptRun) (kept : List String), (∀ n ∈ kept, DecidedAs fence k n) →
      ∀ n ∈ l.foldl (decidedStep fence k) kept, DecidedAs fence k n
  | [], _, h => h
  | r :: rs, kept, h => by
    rw [List.foldl_cons]
    apply foldl_decidedStep_sub fence k rs
    intro n hn
    rcases decidedStep_sub hn with hn | ⟨hn, hd⟩
    · exact h n hn
    · subst hn; exact Or.inr hd

theorem listedStep_sub {fence : List AttemptRun} {k n m : String} {kept : List String}
    (h : m ∈ listedStep fence k kept n) : m ∈ kept ∨ (m = n ∧ DecidedAs fence k n) := by
  unfold listedStep at h
  split at h
  · rename_i got hgot
    split at h
    · exact Or.inl h
    · rename_i hne
      split at h
      · exact Or.inl h
      · rcases List.mem_append.mp h with h | h
        · exact Or.inl h
        · refine Or.inr ⟨List.mem_singleton.mp h, Or.inr ?_⟩
          rw [hgot]
          simpa using hne
  · rename_i hnone
    split at h
    · exact Or.inl h
    · rcases List.mem_append.mp h with h | h
      · exact Or.inl h
      · exact Or.inr ⟨List.mem_singleton.mp h, Or.inl hnone⟩

theorem foldl_listedStep_sub (fence : List AttemptRun) (k : String) :
    ∀ (l : List String) (kept : List String), (∀ n ∈ kept, DecidedAs fence k n) →
      ∀ n ∈ l.foldl (listedStep fence k) kept, DecidedAs fence k n
  | [], _, h => h
  | _ :: ms, kept, h => by
    rw [List.foldl_cons]
    apply foldl_listedStep_sub fence k ms
    intro n hn
    rcases listedStep_sub hn with hn | ⟨hn, hd⟩
    · exact h n hn
    · subst hn; exact hd

/-- **`concludedBy` reads the fence first**: every name it gives the failing or the cancelled list
is one the fence decides as that list says, or one the fence decides nothing of. -/
theorem concludedNames_decided (fence : List AttemptRun) (listed : Slice String) (k n : String)
    (h : n ∈ items (concludedNames fence listed k)) : DecidedAs fence k n := by
  unfold concludedNames at h
  rw [items_grown] at h
  exact foldl_decidedStep_sub fence k fence _ (foldl_listedStep_sub fence k _ [] (by simp)) n h

/-- Every run of the fence whose name the fence decides as a list says is in that list. -/
theorem concludedNames_has (fence : List AttemptRun) (listed : Slice String) (k : String) (x : AttemptRun)
    (hx : x ∈ fence) (hd : decidedOf fence x.name = some k) : x.name ∈ items (concludedNames fence listed k) := by
  unfold concludedNames
  rw [items_grown]
  exact foldl_decidedStep_adds fence k fence _ x hx hd

/-- **A check whose newest run skipped keeps its older run's failure** (#9288): in the outcome a
fence decides, a check whose one run there ran nothing and keeps the verdict of an older run that
failed is failing, and not cancelled, whatever lists the settlements gave. -/
theorem a_skipped_run_keeps_its_older_failure (fence : Slice AttemptRun) (o : CiOutcome) (x : AttemptRun)
    (hx : x ∈ items fence) (honly : ∀ y ∈ items fence, y.name = x.name → y = x)
    (hn : ranNothing x = true) (hv : x.verdict.id ≠ 0) (hf : x.verdict.conclusion = runFailed) :
    x.name ∈ items (concludedBy fence o).failing ∧ x.name ∉ items (concludedBy fence o).cancelled := by
  have hd : decidedOf (items fence) x.name = some runFailed := by
    refine foldl_decideStep_only x.name runFailed x rfl (fun acc => ?_) _ none honly (Or.inl hx)
    simp [decideStep, hn, hv, hf]
  refine ⟨concludedNames_has _ _ _ x hx hd, fun hc => ?_⟩
  rcases concludedNames_decided _ _ _ _ hc with h | h <;> rw [hd] at h
  · cases h
  · simp [runFailed, runCancelled] at h

/-- The fence a newer settlement leaves, and the lists it decides. -/
theorem applySettlement_newer (f : Fence) (c : Settlement) (hnew : classifySettlement f c = .newer) :
    (applySettlement f c).1.checkRuns = mergeAttemptSets f.checkRuns (stampedRuns c) ∧
    (applySettlement f c).1.failing =
      grown (items (concludedBy (mergeAttemptSets f.checkRuns (stampedRuns c)) (effectiveOutcome f c)).failing) ∧
    (applySettlement f c).1.cancelled =
      grown (items (concludedBy (mergeAttemptSets f.checkRuns (stampedRuns c)) (effectiveOutcome f c)).cancelled) := by
  unfold applySettlement
  simp only [hnew]
  have h1 : (Classification.newer == Classification.statusesOnly && c.head == f.checkedHead) = false := rfl
  have h2 : (Classification.newer != Classification.newer) = false := rfl
  simp only [h1, h2, Bool.false_eq_true, ite_false]
  split <;> (refine ⟨?_, ?_, ?_⟩ <;> first | trivial | rfl)

/-- **A check whose newest run skipped keeps its older run's failure** (#9288), in the fence a
newer settlement leaves: a check whose run there ran nothing and keeps the verdict of an older run
that failed is failing, and not cancelled. -/
theorem a_settlement_keeps_a_skipped_checks_older_failure (f : Fence) (c : Settlement) (x : AttemptRun)
    (hnew : classifySettlement f c = .newer) (hx : x ∈ items (applySettlement f c).1.checkRuns)
    (hn : ranNothing x = true) (hv : x.verdict.id ≠ 0) (hf : x.verdict.conclusion = runFailed) :
    x.name ∈ items (applySettlement f c).1.failing ∧ x.name ∉ items (applySettlement f c).1.cancelled := by
  obtain ⟨hruns, hfail, hcanc⟩ := applySettlement_newer f c hnew
  rw [hruns] at hx
  rw [hfail, hcanc, items_grown, items_grown]
  exact a_skipped_run_keeps_its_older_failure _ _ x hx
    (fun y hy hyx => eq_of_nodup_names _ (mergeAttemptSets_names_nodup _ _) y hy x hx hyx) hn hv hf

/-- The history #9288 fixed: check `A` fails on its first run, and its run again is skipped. -/
def failedA : AttemptRun :=
  { name := "A", id := 1, head := "", conclusion := "", githubConclusion := "failure", appId := 0, verdict := noVerdict }

def skippedA : AttemptRun :=
  { name := "A", id := 2, head := "", conclusion := runSkipped, githubConclusion := githubSkipped, appId := 0,
    verdict := noVerdict }

def settledFailing : Settlement :=
  { head := "h1", checkRuns := some [failedA], generation := 1, snapshot := "s1", failing := some ["A"],
    cancelled := some [], concluded := none, statuses := none }

def settledSkipped : Settlement :=
  { head := "h1", checkRuns := some [skippedA], generation := 2, snapshot := "s2", failing := some [],
    cancelled := some [], concluded := none, statuses := none }

/-- The verdict the skipped run of `A` keeps: its failed first run's. -/
def failedVerdict : RunVerdict := { id := 1, conclusion := runFailed, githubConclusion := "failure" }

/-- The skipped run keeps the failure of the run the fence holds: the fence holds it with that
run's verdict, and `A` stays failing. -/
theorem a_skipped_rerun_keeps_the_fences_failure :
    (runFrom (openedPR "h1" zeroTime) [.settle settledFailing, .settle settledSkipped]).ci.fence.checkRuns =
      some [{ skippedA with head := "h1", verdict := failedVerdict }] ∧
    (runFrom (openedPR "h1" zeroTime) [.settle settledFailing, .settle settledSkipped]).ci.fence.failing =
      some ["A"] := by decide

/-- The skipped run keeps the failure of the older run its settlement names (`Concluded`), on a
fence that holds none: the fence holds it with that run's verdict, and `A` is failing. -/
theorem a_skipped_rerun_keeps_a_named_failure :
    (runFrom (openedPR "h1" zeroTime)
      [.settle { settledSkipped with concluded := some [{ failedA with conclusion := runFailed }] }]).ci.fence.checkRuns =
      some [{ skippedA with head := "h1", verdict := failedVerdict }] ∧
    (runFrom (openedPR "h1" zeroTime)
      [.settle { settledSkipped with concluded := some [{ failedA with conclusion := runFailed }] }]).ci.fence.failing =
      some ["A"] := by decide

/-! ## An approval that does not stand while code is on its way (#4089) -/

/-- **No approval stands while code is on its way**, and none is set aside, regardless of the
forward observation. The round waits for the push's head to arrive. -/
theorem no_approval_stands_while_code_is_on_its_way (pr : PR) (reviewed : String) (h : codeOnItsWay pr = true) :
    approvalStands pr reviewed = false ∧ approvalSetAside pr reviewed = false := by
  simp [approvalStands, approvalSetAside, h]

theorem pathPass_first {unplaced : Bool} {head : String} :
    ∀ (ps : List Push) (inc : List Bool) (path : List Push) (reached : List String),
      head ∈ reached → inc.length = ps.length → (∀ b ∈ inc, b = false) →
      (∃ p ∈ ps, p.before = head) → (pathPass unplaced ps inc path reached).1 ≠ [] := by
  intro ps inc path reached hreach hlen hinc hp
  unfold pathPass
  have gen : ∀ (l : List (Push × Bool)) (st : List Push × List String × List Bool × Bool),
      st.1 ≠ [] → (l.foldl (fun (st : List Push × List String × List Bool × Bool) (pi : Push × Bool) =>
        let (path, reached, inc, grew) := st
        let (p, was) := pi
        if !was && ((unplaced && p.before == "") || reached.contains p.before) then
          (path ++ [p], reached ++ [p.sha], inc ++ [true], true)
        else (path, reached, inc ++ [was], grew)) st).1 ≠ [] := by
    intro l
    induction l with
    | nil => intro st h; exact h
    | cons e rest ih =>
      intro st h
      simp only [List.foldl_cons]
      apply ih
      obtain ⟨path, reached, inc, grew⟩ := st
      obtain ⟨p, was⟩ := e
      simp only at h ⊢
      split <;> simp_all
  have reach : ∀ (l : List (Push × Bool)) (st : List Push × List String × List Bool × Bool),
      head ∈ st.2.1 → (∀ e ∈ l, e.2 = false) → (∃ e ∈ l, e.1.before = head) →
      (l.foldl (fun (st : List Push × List String × List Bool × Bool) (pi : Push × Bool) =>
        let (path, reached, inc, grew) := st
        let (p, was) := pi
        if !was && ((unplaced && p.before == "") || reached.contains p.before) then
          (path ++ [p], reached ++ [p.sha], inc ++ [true], true)
        else (path, reached, inc ++ [was], grew)) st).1 ≠ [] := by
    intro l
    induction l with
    | nil => intro st _ _ hex; simp at hex
    | cons e rest ih =>
      intro st hst hall hex
      simp only [List.foldl_cons]
      obtain ⟨path, reached, inc, grew⟩ := st
      obtain ⟨p, was⟩ := e
      have hwas : was = false := hall (p, was) (by simp)
      simp only at hst ⊢
      by_cases hb : p.before = head
      · apply gen
        subst hwas
        simp [hb, hst]
      · apply ih
        · split <;> simp_all
        · exact fun e he => hall e (by simp [he])
        · obtain ⟨e, he, heb⟩ := hex
          simp only [List.mem_cons] at he
          rcases he with he | he
          · subst he; exact absurd heb hb
          · exact ⟨e, he, heb⟩
  apply reach
  · exact hreach
  · intro e he
    exact hinc e.2 (List.of_mem_zip he).2
  · obtain ⟨p, hp, hpb⟩ := hp
    obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hp
    refine ⟨(ps[i], inc[i]'(by omega)), ?_, hpb⟩
    rw [List.mem_iff_getElem]
    exact ⟨i, by simp [hlen, hi], by simp⟩

/-- A recorded push from the head, not a deletion of the branch (forty zeros or sixty-four), is
code on its way. -/
theorem a_push_from_the_head_is_code_on_its_way (pr : PR) (p : Push) (hp : p ∈ items pr.pushes)
    (hb : p.before = pr.ci.head) (hd : commitZero p.sha = false) : codeOnItsWay pr = true := by
  have hin : p ∈ items (withoutDeletions pr.pushes) := by
    unfold withoutDeletions
    split
    · rw [items_some]; exact List.mem_filter.mpr ⟨hp, by simp [hd]⟩
    · exact hp
  unfold codeOnItsWay
  rw [items_pathFrom]
  generalize items (withoutDeletions pr.pushes) = ps at hin
  have hne : pathLoop true ps (ps.length + 1) [] [pr.ci.head] (ps.map (fun _ => false)) ≠ [] := by
    unfold pathLoop
    simp only
    have hpass := pathPass_first (unplaced := true) (head := pr.ci.head) ps (ps.map (fun _ => false)) [] [pr.ci.head]
      (by simp) (by simp) (by simp) ⟨p, hin, hb⟩
    revert hpass
    generalize pathPass true ps (ps.map (fun _ => false)) [] [pr.ci.head] = res
    obtain ⟨path', reached', included', grew⟩ := res
    intro hpass
    simp only at hpass ⊢
    split
    · have grows : ∀ (fuel : Nat) (path : List Push) (reached : List String) (inc : List Bool),
          path ≠ [] → pathLoop true ps fuel path reached inc ≠ [] := by
        intro fuel
        induction fuel with
        | zero => intro path _ _ h; simpa [pathLoop] using h
        | succ fuel ih =>
          intro path reached inc h
          unfold pathLoop
          simp only
          have keep : (pathPass true ps inc path reached).1 ≠ [] := by
            unfold pathPass
            have gen : ∀ (l : List (Push × Bool)) (st : List Push × List String × List Bool × Bool),
                st.1 ≠ [] → (l.foldl (fun (st : List Push × List String × List Bool × Bool) (pi : Push × Bool) =>
                  let (path, reached, inc, grew) := st
                  let (p, was) := pi
                  if !was && ((true && p.before == "") || reached.contains p.before) then
                    (path ++ [p], reached ++ [p.sha], inc ++ [true], true)
                  else (path, reached, inc ++ [was], grew)) st).1 ≠ [] := by
              intro l
              induction l with
              | nil => intro st h; exact h
              | cons e rest ih =>
                intro st h
                simp only [List.foldl_cons]
                apply ih
                obtain ⟨path, reached, inc, grew⟩ := st
                obtain ⟨p, was⟩ := e
                simp only at h ⊢
                split <;> simp_all
            exact gen _ _ h
          revert keep
          generalize pathPass true ps inc path reached = res
          obtain ⟨path'', reached'', included'', grew'⟩ := res
          intro keep
          simp only at keep ⊢
          split
          · exact ih _ _ _ keep
          · exact keep
      exact grows _ _ _ _ hpass
    · exact hpass
  cases hl : pathLoop true ps (ps.length + 1) [] [pr.ci.head] (ps.map (fun _ => false)) with
  | nil => exact absurd hl hne
  | cons _ _ => rfl

/-- A deletion of the branch is no code on its way: a record whose every push is a deletion, of a
SHA-1 head or a SHA-256 one, holds no approval back. -/
theorem a_deletion_is_no_code_on_its_way (pr : PR) (hd : ∀ p ∈ items pr.pushes, commitZero p.sha = true) :
    codeOnItsWay pr = false := by
  have hw : items (withoutDeletions pr.pushes) = [] := by
    unfold withoutDeletions
    split
    · rw [items_some]
      apply List.filter_eq_nil_iff.mpr
      intro p hp
      simp [hd p hp]
    · rename_i hany
      cases hl : items pr.pushes with
      | nil => rfl
      | cons q rest =>
        exfalso; apply hany
        rw [hl]
        simp [hd q (by rw [hl]; simp)]
  unfold codeOnItsWay
  rw [items_pathFrom, hw]
  rfl

/-- `record.NoCommit`: GitHub's SHA-1 commit of no code. -/
def noCommit : String := "0000000000000000000000000000000000000000"

/-- GitHub's SHA-256 commit of no code. -/
def noCommit256 : String := "0000000000000000000000000000000000000000000000000000000000000000"

/-- **A deletion of either kind of branch is no code on its way** (#10251): a record whose every
push is GitHub's commit of no code, of a SHA-1 head or of a SHA-256 one, holds no approval back. -/
theorem a_zero_commit_push_is_no_code_on_its_way (pr : PR)
    (hd : ∀ p ∈ items pr.pushes, p.sha = noCommit ∨ p.sha = noCommit256) : codeOnItsWay pr = false :=
  a_deletion_is_no_code_on_its_way pr fun p hp => by
    rcases hd p hp with h | h <;> rw [h] <;> decide

/-! ## `provisional` decides nothing

The pushes `arrivalPushes` gives an arrival that waits (`provisional`'s answer) are read nowhere:
`advance` then makes no move, spends only the pushes of moves already made, and reports the
arrival unchained, whatever those pushes are. So every mutant of `provisional` is equivalent. -/

theorem advance_when_waiting (pr : PR) (a : Arrival) (h : String) (n : Slice Named)
    (hw : (arrivalPushes pr a h n).waits = true) :
    advance pr a h n =
      ({ pr with ci := { pr.ci with head := h },
                 verdict := if h != pr.ci.head then unreadVerdict else pr.verdict,
                 pushes := unspentPushes pr.pushes pr.moves true },
       false, (arrivalPushes pr a h n).names) := by
  unfold advance
  simp [hw]

/-! ## A replay keeps the record's own read (#9861)

A record holds a read of GitHub's verdict of its own when it holds a merge state, the time a read
was taken, or a merge-read fence (`holdsRead`): the fence is what marking the verdict unread
leaves. A replay that leaves the record at its head keeps that read, and never puts back the
verdict the run was anchored with, an older read or one taken before the record was marked
unread. -/

theorem replayFinish_verdict (pr : PR) (run : HeadRun) (live : Slice Push) (cur : PR) (snaps : List Snap)
    (unch : List Nat) :
    (replayFinish pr run live (cur, snaps, unch)).verdict =
      if (cur.ci.head == pr.ci.head && holdsRead pr) = true then pr.verdict else cur.verdict := by
  unfold replayFinish
  simp only
  generalize (unch.find? (fun i => i + maxRunSteps ≥ (items run.steps).length)).getD (items run.steps).length = w
  by_cases hc : (cur.ci.head == pr.ci.head && holdsRead pr) = true
  · by_cases hlt : w < (items run.steps).length
    · simp only [hc, hlt, ite_true]
      cases snaps[w]? <;> rfl
    · simp only [hc, hlt, ite_true, ite_false]
  · by_cases hlt : w < (items run.steps).length
    · simp only [hc, hlt, ite_true, ite_false, Bool.false_eq_true]
      cases snaps[w]? <;> rfl
    · simp only [hc, hlt, ite_false, Bool.false_eq_true]

/-- **The function's promise:** a replay that leaves the record at its head keeps the read the
record holds. -/
theorem replayRun_keeps_the_read (q : PR) (r : HeadRun) (hq : q.run = some r)
    (hh : (replayRun q).ci.head = q.ci.head) (hr : holdsRead q = true) : (replayRun q).verdict = q.verdict := by
  rw [replayRun_eq q r hq] at hh ⊢
  generalize replaySteps (replayAt0 q r) (clone r.names) r.since 0 (items r.steps) = res at hh ⊢
  obtain ⟨fin, snaps, us⟩ := res
  rw [replayFinish_verdict]
  rw [(replayFinish_shape q r q.pushes fin snaps us).1] at hh
  simp [hh, hr]

theorem replayOf_keeps_the_read {pr res : PR} {extra : List RunStep} (hp : ReplayOf pr res extra)
    (hh : res.ci.head = pr.ci.head) (hr : holdsRead pr = true) : res.verdict = pr.verdict := by
  obtain ⟨q, r, hq, hci, _, hver, _, _, hqh, hqv, _, _, hqf⟩ := hp
  have hrq : holdsRead q = true := by
    unfold holdsRead at hr ⊢
    rw [hqv, hqf]
    exact hr
  rw [hver, replayRun_keeps_the_read q r hq (by rw [← hci, hh, hqh]) hrq, hqv]

theorem nameMove_same_or_replay (pr : PR) (n : Named) : nameMove pr n = pr ∨ ReplayOf pr (nameMove pr n) [] := by
  unfold nameMove
  cases hr : pr.run with
  | none => exact Or.inl rfl
  | some r =>
    simp only
    split
    · exact Or.inl rfl
    · right
      refine ⟨_, _, rfl, rfl, rfl, rfl, ?_, ?_, rfl, rfl, ?_, ?_, rfl⟩
      · simp [baseOf, hr, anchorCI]
      · simp [baseOf, hr]
      · rw [replayRun_clock _ _ rfl]
      · rw [replayRun_state _ _ rfl]

theorem nameMove_keeps_the_read (pr : PR) (n : Named) (h1 : Inv1 pr) (hr : holdsRead pr = true) :
    (nameMove pr n).verdict = pr.verdict := by
  rcases nameMove_same_or_replay pr n with he | hk
  · rw [he]
  · exact replayOf_keeps_the_read hk (by rw [replayOf_ci hk h1]; rfl) hr

theorem applyPush_keeps_the_read (pr : PR) (p : Push) (h1 : Inv1 pr) (hr : holdsRead pr = true) :
    (applyPush pr p).verdict = pr.verdict := by
  unfold applyPush
  rcases applyPushDropping_kind pr p with ⟨hn, _⟩ | hk
  · simp only [applyPushDropping, hn] <;> rfl
  · exact replayOf_keeps_the_read hk (by rw [replayOf_ci hk h1]; rfl) hr

theorem applyCheckSettlement_keeps_the_read (pr : PR) (c : Settlement) (h1 : Inv1 pr) (hr : holdsRead pr = true) :
    (applyCheckSettlement pr c).1.verdict = pr.verdict := by
  cases hrun : pr.run with
  | none => simp only [applyCheckSettlement, hrun] <;> rfl
  | some r =>
    unfold applyCheckSettlement
    simp only [hrun]
    split
    · rfl
    · have hk := runStep_kind pr r hrun (settlementStep (candidateOf c))
      refine replayOf_keeps_the_read hk ?_ hr
      rw [replayOf_ci hk h1]
      simp [ciStep, settlementStep, settle_head]

/-- The facts that read GitHub's verdict afresh: a reopen, which builds the record with none, and
a read. -/
def Input.reads : Input → Bool
  | .reopen _ _ => true
  | .read _ => true
  | _ => false

theorem step_keeps_the_read (pr : PR) (x : Input) (h1 : Inv1 pr) (hx : x.reads = false)
    (hm : (step pr x).ci.head = pr.ci.head) (hr : holdsRead pr = true) : (step pr x).verdict = pr.verdict := by
  revert hm
  cases x with
  | push p => intro _; exact applyPush_keeps_the_read pr p h1 hr
  | settle c => intro _; exact applyCheckSettlement_keeps_the_read pr c h1 hr
  | reopen _ _ => cases hx
  | read _ => cases hx
  | sync hd b s t' =>
    show (synchronize pr hd b s t').ci.head = pr.ci.head → (synchronize pr hd b s t').verdict = pr.verdict
    unfold synchronize
    cases hl : lateLifecycle t' pr.headUpdatedAt with
    | true =>
      simp only [ite_true]
      intro _
      exact nameMove_keeps_the_read pr _ h1 hr
    | false =>
      simp only [Bool.false_eq_true, ite_false]
      cases hn : (synchronizeNeedsHeadRead pr { before := b, sha := hd, sender := s, time := t' } &&
          sameInstant t' pr.headUpdatedAt) with
      | true =>
        simp only [ite_true]
        intro _
        trivial
      | false =>
        simp only [Bool.false_eq_true, ite_false]
        cases hmv : movesBy pr hd with
        | true =>
          simp only [ite_true]
          intro hm
          exfalso
          have hmc : movesCI pr.ci hd = true := by rwa [movesBy_ci] at hmv
          rw [adv_ci pr _ hd h1 (movesCI_ne hmc)] at hm
          simp only [movesCI, Bool.and_eq_true, bne_iff_ne, ne_eq] at hmc
          exact hmc.2 hm
        | false =>
          simp only [Bool.false_eq_true, ite_false]
          intro _
          exact nameMove_keeps_the_read pr _ h1 hr
  | close hd t' =>
    show (closeAt pr hd t').ci.head = pr.ci.head → (closeAt pr hd t').verdict = pr.verdict
    unfold closeAt
    cases hl : lateLifecycle t' pr.headUpdatedAt with
    | true =>
      simp only [ite_true]
      intro _
      trivial
    | false =>
      simp only [Bool.false_eq_true, ite_false]
      cases hmc : movesCI pr.ci hd with
      | true =>
        have hcond : (hd != "" && hd != pr.ci.head) = true := hmc
        simp only [hcond, ite_true]
        intro hm
        exfalso
        rw [adv_ci pr _ hd h1 (movesCI_ne hmc)] at hm
        simp only [movesCI, Bool.and_eq_true, bne_iff_ne, ne_eq] at hmc
        exact hmc.2 hm
      | false =>
        have hcond : (hd != "" && hd != pr.ci.head) = false := hmc
        simp only [hcond, Bool.false_eq_true, ite_false]
        intro _
        trivial

/-- **A fact that moves no head keeps the record's read** (#9861): from any record with no head run
open (the one the workflow opens, or one the store marked unread, its merge-read fence set), after
any sequence of facts, a push, a synchronize, a close or a settlement that leaves the head where it
was leaves GitHub's verdict as the record holds it, whenever the record holds a merge state, a read
time or a merge-read fence, so no replay puts back an older verdict, nor one from before the
record was marked unread. -/
theorem a_fact_that_moves_no_head_keeps_the_read (start : PR) (hs : start.run = none) (xs : List Input) (x : Input)
    (hx : x.reads = false)
    (hm : (step (runFrom start xs) x).ci.head = (runFrom start xs).ci.head)
    (hr : ((runFrom start xs).verdict.mergeState != "" || !isZero (runFrom start xs).verdict.stateReadAt ||
      !isZero (runFrom start xs).mergeReadFence) = true) :
    (step (runFrom start xs) x).verdict = (runFrom start xs).verdict := by
  have h1 := main_inv1 xs start (fun r hr => by rw [hs] at hr; cases hr)
  generalize runFrom start xs = pr at h1 hm hr ⊢
  refine step_keeps_the_read pr x h1 hx hm ?_
  unfold holdsRead
  revert hr
  cases pr.verdict.mergeState != "" <;> cases isZero pr.verdict.stateReadAt <;> cases isZero pr.mergeReadFence <;> simp

/-! ## A synchronize that asks for a read of the head (#12784) -/

/-- **An ambiguous synchronize at the record's own clock changes nothing**: a move that starts
elsewhere than the head (`SynchronizeNeedsHeadRead`) at the very clock the record holds asks for a
read of the head and leaves the record as it was. -/
theorem a_same_clock_ambiguous_sync_changes_nothing (pr : PR) (h b s : String) (t : Time)
    (hn : synchronizeNeedsHeadRead pr { before := b, sha := h, sender := s, time := t } = true)
    (ht : sameInstant t pr.headUpdatedAt = true) : step pr (.sync h b s t) = pr := by
  have hlt : ¬ (t < pr.headUpdatedAt) := by
    simp only [sameInstant, beq_iff_eq] at ht
    show ¬ (t.ns < pr.headUpdatedAt.ns)
    omega
  have hl : lateLifecycle t pr.headUpdatedAt = false := by
    simp [lateLifecycle, hlt]
  show synchronize pr h b s t = pr
  unfold synchronize
  simp only [hl, hn, ht, Bool.false_eq_true, ite_false, Bool.and_self, ite_true]

end Classify

open Classify

/-!
# The two histories that made the CI judgement depend on where a push fell before #6418

**A settlement delivered again after a renumbered one.** A settlement `cA` of h2 (run A:1,
generation 5), then `cB` (A:1 and B:1, generation 3: a listener record the bucket's TTL removed
and wrote again numbers its settlements afresh), then `cA` again. With the push h1..h2 recorded
before h2 arrives no head run is open, and the second `cA` is applied (an equal attempt set at a
higher generation is newer): generation 5. With the push recorded after, a head run is open. The
fold before #6418 dropped the second `cA` there as a copy (`redundantSettlement`), and the
push then closed the run at generation 3. Now a copy is dropped only when it changes nothing
(`redundantSettlement`, `settle`), so the second `cA` is a step and the run closes at generation 5,
as with the push first. The comparison's seeds `redelivery-push-first` and `redelivery-push-last`
hold the Go to the same answers.

**A reopen that names no head.** With a push from h2 to "" (no head) recorded, a reopen at "" moved
the head to "" when that push came first (it chained, so no run opened), and left it at h2 when the
push came after (a run opened, and a step with no head replays as nothing in `applyStep`). Now a
reopen that names no head moves none (`reopen`, `movesBy`), so the head stays h2 in both orders
(seeds `empty-reopen-push-first` and `empty-reopen-push-last`).

Each pair is judged alike by `push_order_never_changes_the_ci_judgement`, which needs no
hypothesis to exclude either history; the values below are checked by `decide`.
-/

namespace Classify.PushOrderRegressions

def run1 (id : Int) (name : String) : AttemptRun :=
  { name := name, id := id, head := "", conclusion := "", githubConclusion := "", appId := 0, verdict := noVerdict }

def cA : Settlement :=
  { head := "h2", checkRuns := some [run1 1 "A"], generation := 5, snapshot := "s5", failing := some [],
    cancelled := some [], concluded := none, statuses := none }

def cB : Settlement :=
  { head := "h2", checkRuns := some [run1 1 "A", run1 1 "B"], generation := 3, snapshot := "s3", failing := some [],
    cancelled := some [], concluded := none, statuses := none }

def p : Push := { sha := "h2", before := "h1", byReviewApp := false, sender := "u" }

def pushFirst : List Input := [.push p, .close "h2" zeroTime, .settle cA, .settle cB, .settle cA]
def pushLast : List Input := [.close "h2" zeroTime, .settle cA, .settle cB, .settle cA, .push p]

theorem push_first_generation : (runFrom (openedPR "h1" zeroTime) pushFirst).ci.fence.generation = 5 := by decide
theorem push_last_generation : (runFrom (openedPR "h1" zeroTime) pushLast).ci.fence.generation = 5 := by decide
theorem push_last_closes_its_run : (runFrom (openedPR "h1" zeroTime) pushLast).run = none := by decide

/-- The settlement that stands does not depend on where the push fell. -/
theorem redelivery_judged_alike :
    (runFrom (openedPR "h1" zeroTime) pushFirst).ci = (runFrom (openedPR "h1" zeroTime) pushLast).ci :=
  push_order_never_changes_the_ci_judgement "h1" zeroTime pushFirst pushLast (by decide)

def q : Push := { sha := "", before := "h2", byReviewApp := false, sender := "u" }
def reopenFirst : List Input := [.push p, .close "h2" zeroTime, .push q, .reopen "" zeroTime]
def reopenLast : List Input := [.push p, .close "h2" zeroTime, .reopen "" zeroTime, .push q]

theorem reopen_push_first_head : (runFrom (openedPR "h1" zeroTime) reopenFirst).ci.head = "h2" := by decide
theorem reopen_push_last_head : (runFrom (openedPR "h1" zeroTime) reopenLast).ci.head = "h2" := by decide

/-- The head a reopen that names no head leaves does not depend on where the push fell. -/
theorem empty_reopen_judged_alike :
    (runFrom (openedPR "h1" zeroTime) reopenFirst).ci = (runFrom (openedPR "h1" zeroTime) reopenLast).ci :=
  push_order_never_changes_the_ci_judgement "h1" zeroTime reopenFirst reopenLast (by decide)

end Classify.PushOrderRegressions
