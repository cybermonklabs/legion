import Classify.Model

/-!
# What the fold promises, proved over every reachable state

The CI judgement of a pull request is its `CI` part (head, fence, settled heads); a head run
replays it. `ciStep` is what one step of a head run does to it.
-/

namespace Classify

/-- One step of a head run, on the CI part alone. -/
def ciStep (ci : CI) (s : RunStep) : CI :=
  if s.head != "" then { ci with head := s.head }
  else match s.settlement with
    | some c => (settle ci c).1
    | none => if s.reopened then { ci with fence := emptyFence } else ci

/-- The CI part a head run starts its replay from. -/
def anchorCI (r : HeadRun) : CI := { head := r.anchor.head, fence := r.anchor.fence, settled := r.settled }

def snapCI (s : Snap) : CI := { head := s.j.head, fence := s.j.fence, settled := s.settled }

/-! ## The CI part of each step function -/

theorem advance_ci (pr : PR) (a : Arrival) (h : String) (n : List Named) :
    (advance pr a h n).1.ci = { pr.ci with head := h } := rfl

theorem advance_run (pr : PR) (a : Arrival) (h : String) (n : List Named) :
    (advance pr a h n).1.run = pr.run := rfl

theorem advance_clock (pr : PR) (a : Arrival) (h : String) (n : List Named) :
    (advance pr a h n).1.headUpdatedAt = pr.headUpdatedAt := rfl

theorem applyStep_ci (pr : PR) (s : RunStep) (n : List Named) (t : Time) :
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

theorem applyStep_clock (pr : PR) (s : RunStep) (n : List Named) (t : Time) :
    (applyStep pr s n t).1.headUpdatedAt = pr.headUpdatedAt := by
  unfold applyStep
  split
  · rfl
  · split
    · rfl
    · split <;> rfl

theorem applyStep_run (pr : PR) (s : RunStep) (n : List Named) (t : Time) :
    (applyStep pr s n t).1.run = pr.run := by
  unfold applyStep
  split
  · rfl
  · split
    · rfl
    · split <;> rfl

/-! ## The replay -/

theorem replaySteps_ci (steps : List RunStep) :
    ∀ (cur : PR) (names : List Named) (since : Time) (i : Nat),
      (replaySteps cur names since i steps).1.ci = steps.foldl ciStep cur.ci := by
  induction steps with
  | nil => intro cur names since i; rfl
  | cons s rest ih =>
    intro cur names since i
    simp only [replaySteps, List.foldl_cons]
    rw [← applyStep_ci cur s names since]
    exact ih _ _ _ _

theorem replaySteps_clock (steps : List RunStep) :
    ∀ (cur : PR) (names : List Named) (since : Time) (i : Nat),
      (replaySteps cur names since i steps).1.headUpdatedAt = cur.headUpdatedAt := by
  induction steps with
  | nil => intro cur names since i; rfl
  | cons s rest ih =>
    intro cur names since i
    simp only [replaySteps]
    rw [ih, applyStep_clock]

theorem replaySteps_run (steps : List RunStep) :
    ∀ (cur : PR) (names : List Named) (since : Time) (i : Nat),
      (replaySteps cur names since i steps).1.run = cur.run := by
  induction steps with
  | nil => intro cur names since i; rfl
  | cons s rest ih =>
    intro cur names since i
    simp only [replaySteps]
    rw [ih, applyStep_run]

theorem replaySteps_snaps (steps : List RunStep) :
    ∀ (cur : PR) (names : List Named) (since : Time) (i k : Nat) (s : Snap),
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

/-- The record `replayRun` starts its steps from. -/
def replayAt0 (pr : PR) (run : HeadRun) : PR :=
  let at0 := withJudgement pr run.anchor
  let moves := run.pushes.foldl (fun ms p => (pushedMoves ms p).1) at0.moves
  { at0 with ci := { at0.ci with settled := run.settled }, run := none, moves := moves,
             pushes := unspentPushes run.pushes moves false }

/-- What `replayRun` does after its steps. -/
def replayFinish (pr : PR) (run : HeadRun) (live : List Push) : PR × List Snap × List Nat → PR
  | (cur, snaps, unch) =>
    let cur := if pr.verdict.mergeState != "" && cur.ci.head == pr.ci.head then { cur with verdict := pr.verdict } else cur
    let n := run.steps.length
    let waiting := (unch.find? (fun i => i + maxRunSteps ≥ n)).getD n
    let cur := if waiting < n then
        match snaps[waiting]? with
        | some s =>
          let r : HeadRun := { anchor := s.j, pushes := s.pushes, names := s.names, since := s.since,
                               settled := s.settled, steps := run.steps.drop waiting }
          { cur with run := some r }
        | none => cur
      else cur
    { cur with pushes := unspentPushes live cur.moves false }

theorem replayRun_eq (pr : PR) (run : HeadRun) (hr : pr.run = some run) :
    replayRun pr = replayFinish pr run pr.pushes (replaySteps (replayAt0 pr run) run.names run.since 0 run.steps) := by
  unfold replayRun
  rw [hr]
  rfl

theorem replayAt0_ci (pr : PR) (run : HeadRun) : (replayAt0 pr run).ci = anchorCI run := rfl

theorem replayAt0_clock (pr : PR) (run : HeadRun) : (replayAt0 pr run).headUpdatedAt = pr.headUpdatedAt := rfl

theorem replayFinish_shape (pr : PR) (run : HeadRun) (live : List Push) (cur : PR) (snaps : List Snap) (unch : List Nat) :
    (replayFinish pr run live (cur, snaps, unch)).ci = cur.ci ∧
    (replayFinish pr run live (cur, snaps, unch)).headUpdatedAt = cur.headUpdatedAt ∧
    ((replayFinish pr run live (cur, snaps, unch)).run = cur.run ∨
      ∃ w s, w < run.steps.length ∧ snaps[w]? = some s ∧
        (replayFinish pr run live (cur, snaps, unch)).run =
          some { anchor := s.j, pushes := s.pushes, names := s.names, since := s.since, settled := s.settled,
                 steps := run.steps.drop w }) := by
  unfold replayFinish
  simp only
  generalize hw : (unch.find? (fun i => i + maxRunSteps ≥ run.steps.length)).getD run.steps.length = w
  by_cases hlt : w < run.steps.length
  · simp only [hlt, ite_true]
    cases hs : snaps[w]? with
    | none =>
      simp only
      refine ⟨?_, ?_, Or.inl ?_⟩ <;> first | rfl | (split <;> rfl)
    | some s =>
      simp only
      refine ⟨?_, ?_, Or.inr ⟨w, s, hlt, hs, ?_⟩⟩ <;> first | rfl | (split <;> rfl)
  · simp only [hlt, ite_false]
    refine ⟨?_, ?_, Or.inl ?_⟩ <;> first | rfl | (split <;> rfl)

/-- What `replayRun` leaves of the run: none, or the run's steps from some index on, anchored at
the CI part the replay reached at that index. -/
theorem replayRun_shape (pr : PR) (r : HeadRun) (hr : pr.run = some r) :
    (replayRun pr).ci = r.steps.foldl ciStep (anchorCI r) ∧
    (replayRun pr).headUpdatedAt = pr.headUpdatedAt ∧
    ((replayRun pr).run = none ∨
      ∃ w r', w < r.steps.length ∧ (replayRun pr).run = some r' ∧ r'.steps = r.steps.drop w ∧
        anchorCI r' = (r.steps.take w).foldl ciStep (anchorCI r)) := by
  rw [replayRun_eq pr r hr]
  generalize hres : replaySteps (replayAt0 pr r) r.names r.since 0 r.steps = res
  obtain ⟨fin, snaps, us⟩ := res
  have hci : fin.ci = r.steps.foldl ciStep (anchorCI r) := by
    have := replaySteps_ci r.steps (replayAt0 pr r) r.names r.since 0
    rw [hres] at this
    rw [← replayAt0_ci pr r]
    exact this
  have hcl : fin.headUpdatedAt = pr.headUpdatedAt := by
    have := replaySteps_clock r.steps (replayAt0 pr r) r.names r.since 0
    rw [hres] at this
    exact this
  have hrun : fin.run = none := by
    have := replaySteps_run r.steps (replayAt0 pr r) r.names r.since 0
    rw [hres] at this
    exact this
  obtain ⟨h1, h2, h3⟩ := replayFinish_shape pr r pr.pushes fin snaps us
  refine ⟨h1.trans hci, h2.trans hcl, ?_⟩
  rcases h3 with h3 | ⟨w, s, hw, hs, h3⟩
  · exact Or.inl (h3.trans hrun)
  · refine Or.inr ⟨w, _, hw, h3, rfl, ?_⟩
    have := replaySteps_snaps r.steps (replayAt0 pr r) r.names r.since 0 w s
    rw [hres] at this
    have := this hs
    rw [replayAt0_ci] at this
    exact this

theorem replayRun_inv1_core (pr : PR) (r : HeadRun) (hr : pr.run = some r) :
    ∀ r', (replayRun pr).run = some r' → (replayRun pr).ci = r'.steps.foldl ciStep (anchorCI r') := by
  intro r' h'
  obtain ⟨hci, _, hrun⟩ := replayRun_shape pr r hr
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

theorem mem_mergeAttemptSets {x : AttemptRun} {a b : List AttemptRun} (h : x ∈ mergeAttemptSets a b) :
    x ∈ a ∨ x ∈ b := by
  unfold mergeAttemptSets at h
  rcases mem_foldl_upsert _ [] (mem_sortByName h) with h | h
  · simp at h
  · simpa using h

theorem stampedRuns_head {x : AttemptRun} {c : Settlement} (h : x ∈ stampedRuns c) : x.head = c.head := by
  unfold stampedRuns at h
  simp only [List.mem_map] at h
  obtain ⟨r, _, hx⟩ := h
  subst hx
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
    ∀ x ∈ mergedStatuses f c cls, x.head = c.head := by
  unfold mergedStatuses
  intro x hx
  rcases mem_sortByContext_aux _ [] hx with h | h
  · simp at h
  · revert x
    -- the merge over the settlement's statuses keeps the heads the base had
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
            if s.createdAt < kept.createdAt || (cls == .statusesOnly && kept.createdAt == s.createdAt) then m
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

/-! ## The fence holds only its own head's runs and statuses (theorem T2) -/

def FenceStamped (f : Fence) : Prop :=
  (∀ x ∈ f.checkRuns.getD [], x.head = f.checkedHead) ∧ ∀ s ∈ f.statuses, s.head = f.checkedHead

def EntryStamped (e : Settlement) : Prop :=
  (∀ x ∈ e.checkRuns.getD [], x.head = e.head) ∧ ∀ s ∈ e.statuses, s.head = e.head

def Stamped (ci : CI) : Prop := FenceStamped ci.fence ∧ ∀ e ∈ ci.settled, EntryStamped e

theorem remembered_head (settled : List Settlement) (h : String) : (remembered settled h).head = h := by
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
  exact this settled _ rfl

theorem remembered_stamped (settled : List Settlement) (h : String) (hs : ∀ e ∈ settled, EntryStamped e) :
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
  exact this settled _ hs ⟨by simp [emptySettlement], by simp [emptySettlement]⟩

theorem settlementFor_spec (ci : CI) (c : Settlement) (h : Stamped ci) :
    ((settlementFor ci c).2 = false → (settlementFor ci c).1 = ci) ∧
    ((settlementFor ci c).2 = true → Stamped (settlementFor ci c).1 ∧
      (settlementFor ci c).1.fence.checkedHead = c.head ∧ (settlementFor ci c).1.settled = ci.settled) := by
  unfold settlementFor
  split
  · simp
  · split
    · rename_i _ heq
      simp only [beq_iff_eq] at heq
      simp [h, heq]
    · refine ⟨by simp, fun _ => ⟨⟨remembered_stamped ci.settled c.head h.2, h.2⟩, ?_, rfl⟩⟩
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
    · have runs : ∀ x ∈ mergeAttemptSets (f.checkRuns.getD []) (stampedRuns c), x.head = f.checkedHead := by
        intro x hx
        rcases mem_mergeAttemptSets hx with hx | hx
        · exact hf.1 x hx
        · rw [stampedRuns_head hx, hh]
      by_cases hc : (c.head == f.checkedHead) = true
      · rw [if_pos hc]
        refine ⟨⟨runs, ?_⟩, rfl⟩
        intro s hs
        rw [mergedStatuses_head _ c _ s hs, hh]
      · rw [if_neg hc]
        exact ⟨⟨runs, hf.2⟩, rfl⟩

theorem fenceEntry_stamped (f : Fence) (h : FenceStamped f) : EntryStamped (fenceEntry f) := h

theorem mem_rememberSettled {x : Settlement} {settled : List Settlement} {f : Fence}
    (h : x ∈ rememberSettled settled f) : x ∈ settled ∨ x = fenceEntry f := by
  unfold rememberSettled at h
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
    obtain ⟨hst, hhead, hset⟩ := ht rfl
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

theorem ciStep_stamped (ci : CI) (s : RunStep) (h : Stamped ci) : Stamped (ciStep ci s) := by
  unfold ciStep
  split
  · exact h
  · split
    · exact settle_stamped ci _ h
    · split
      · exact ⟨⟨by simp [emptyFence], by simp [emptyFence]⟩, h.2⟩
      · exact h

theorem foldl_stamped : ∀ (ss : List RunStep) (ci : CI), Stamped ci → Stamped (ss.foldl ciStep ci)
  | [], _, h => h
  | s :: rest, ci, h => foldl_stamped rest _ (ciStep_stamped ci s h)


/-! ## What each step function does to the CI part and the run -/

/-- The run a record replays from: its open run's anchor and steps, or the record itself and no
steps when no run is open (the run an arrival opens starts there). -/
def baseOf (pr : PR) : CI × List RunStep :=
  match pr.run with
  | some r => (anchorCI r, r.steps)
  | none => (pr.ci, [])

/-- `res` leaves the CI part, the run and the clock as they were. -/
def Same (pr res : PR) : Prop := res.ci = pr.ci ∧ res.run = pr.run ∧ res.headUpdatedAt = pr.headUpdatedAt

/-- `res` is the replay of `pr`'s run, or of the run it opens, with `extra` steps appended. -/
def ReplayOf (pr res : PR) (extra : List RunStep) : Prop :=
  ∃ q r, q.run = some r ∧ anchorCI r = (baseOf pr).1 ∧ r.steps = (baseOf pr).2 ++ extra ∧
    res.ci = (replayRun q).ci ∧ res.run = (replayRun q).run ∧ res.headUpdatedAt = pr.headUpdatedAt

/-- With no run open, `res` changes the CI part by `f` and opens none. -/
def Direct (pr res : PR) (f : CI → CI) : Prop :=
  pr.run = none ∧ res.run = none ∧ res.ci = f pr.ci ∧ res.headUpdatedAt = pr.headUpdatedAt

def setHead (ci : CI) (h : String) : CI := { ci with head := h }

theorem ciStep_headStep (ci : CI) (h : String) (a : Arrival) (hh : h ≠ "") :
    ciStep ci (headStep h a) = setHead ci h := by
  simp [ciStep, headStep, hh, setHead]

theorem replayRun_clock (q : PR) (r : HeadRun) (hq : q.run = some r) : (replayRun q).headUpdatedAt = q.headUpdatedAt :=
  (replayRun_shape q r hq).2.1

theorem applyPushDropping_kind (pr : PR) (p : Push) :
    (pr.run = none ∧ Same pr (applyPushDropping pr p).1) ∨ ReplayOf pr (applyPushDropping pr p).1 [] := by
  cases hr : pr.run with
  | none =>
    left
    refine ⟨rfl, ?_⟩
    simp only [applyPushDropping, hr]
    exact ⟨rfl, hr ▸ rfl, rfl⟩
  | some r =>
    right
    simp only [applyPushDropping, hr]
    refine ⟨_, _, rfl, ?_, ?_, rfl, rfl, ?_⟩
    · simp [baseOf, hr, anchorCI]
    · simp [baseOf, hr]
    · rw [replayRun_clock _ _ rfl]

theorem nameMove_kind (pr : PR) (n : Named) :
    Same pr (nameMove pr n) ∨ ReplayOf pr (nameMove pr n) [] := by
  unfold nameMove
  cases hr : pr.run with
  | none => left; exact ⟨rfl, rfl, rfl⟩
  | some r =>
    simp only
    split
    · left; exact ⟨rfl, rfl, rfl⟩
    · right
      refine ⟨_, _, rfl, ?_, ?_, rfl, rfl, ?_⟩
      · simp [baseOf, hr, anchorCI]
      · simp [baseOf, hr]
      · rw [replayRun_clock _ _ rfl]

theorem runStep_kind (pr : PR) (r : HeadRun) (hr : pr.run = some r) (s : RunStep) :
    ReplayOf pr (runStep pr s) [s] := by
  unfold runStep
  rw [hr]
  refine ⟨_, _, rfl, ?_, ?_, rfl, rfl, ?_⟩
  · simp [baseOf, hr, anchorCI]
  · simp [baseOf, hr]
  · rw [replayRun_clock _ _ rfl]

theorem advancePullRequestHead_kind (pr : PR) (a : Arrival) (h : String) :
    ReplayOf pr (advancePullRequestHead pr a h) [headStep h a] ∨
      Direct pr (advancePullRequestHead pr a h) (fun ci => setHead ci h) := by
  unfold advancePullRequestHead
  cases hr : pr.run with
  | some r =>
    left
    simp only
    obtain ⟨q, r', hq, ha, hs, hci, hrun, hcl⟩ := runStep_kind pr r hr (headStep h a)
    exact ⟨q, r', hq, ha, hs, hci, hrun, hcl⟩
  | none =>
    simp only
    split
    · right
      refine ⟨hr, ?_, rfl, rfl⟩
      rw [advance_run]; exact hr
    · rename_i pr₀ heq
      left
      split at heq
      · cases heq
      · have hp := (Option.some.inj heq).symm
        obtain ⟨q, r', hq, ha, hs, hci, hrun, hcl⟩ := runStep_kind pr₀ _ (by rw [hp]) (headStep h a)
        refine ⟨q, r', hq, ?_, ?_, hci, hrun, hcl.trans (by rw [hp])⟩
        · rw [ha, hp]; simp [baseOf, hr, anchorCI, judgementOf]
        · rw [hs, hp]; simp [baseOf, hr]

theorem withStep_kind (pr : PR) (s : RunStep) :
    ReplayOf pr (withStep pr s) [s] ∨ Direct pr (withStep pr s) (fun ci => ciStep ci s) := by
  unfold withStep
  cases hr : pr.run with
  | some r => left; exact runStep_kind pr r hr s
  | none =>
    right
    refine ⟨hr, ?_, applyStep_ci pr s [] 0, applyStep_clock pr s [] 0⟩
    rw [applyStep_run]; exact hr

theorem applyCheckSettlement_kind (pr : PR) (c : Settlement) :
    Direct pr (applyCheckSettlement pr c).1 (fun ci => (settle ci c).1) ∨
      (∃ r, pr.run = some r ∧ redundantSettlement r.steps c = true ∧ Same pr (applyCheckSettlement pr c).1) ∨
      ReplayOf pr (applyCheckSettlement pr c).1 [settlementStep c] := by
  unfold applyCheckSettlement
  cases hr : pr.run with
  | none =>
    left
    simp only
    exact ⟨hr, rfl, rfl, rfl⟩
  | some r =>
    simp only
    split
    · rename_i hred
      right; left
      exact ⟨r, rfl, hred, rfl, rfl, rfl⟩
    · right; right
      exact runStep_kind pr r hr _

/-! ## The three invariants and their preservation -/

/-- The record's CI part is its run's replay. -/
def Inv1 (pr : PR) : Prop := ∀ r, pr.run = some r → pr.ci = r.steps.foldl ciStep (anchorCI r)

/-- The fence, every remembered fence, and the run's anchor are stamped. -/
def Inv2 (pr : PR) : Prop := Stamped pr.ci ∧ ∀ r, pr.run = some r → Stamped (anchorCI r)

/-- Every settlement step of the run is one of `past`. -/
def Inv3 (past : List Settlement) (pr : PR) : Prop :=
  ∀ r, pr.run = some r → ∀ st ∈ r.steps, ∀ x, st.settlement = some x → x ∈ past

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

theorem inv3_base (past : List Settlement) (pr : PR) (h : Inv3 past pr) :
    ∀ st ∈ (baseOf pr).2, ∀ x, st.settlement = some x → x ∈ past := by
  unfold baseOf
  cases hr : pr.run with
  | none => simp
  | some r => exact h r hr

theorem same_inv1 {pr res : PR} (hs : Same pr res) (h : Inv1 pr) : Inv1 res := by
  intro r hr; rw [hs.1]; exact h r (hs.2.1 ▸ hr)

theorem same_inv2 {pr res : PR} (hs : Same pr res) (h : Inv2 pr) : Inv2 res :=
  ⟨hs.1 ▸ h.1, fun r hr => h.2 r (hs.2.1 ▸ hr)⟩

theorem same_inv3 {past : List Settlement} {pr res : PR} (hs : Same pr res) (h : Inv3 past pr) : Inv3 past res :=
  fun r hr => h r (hs.2.1 ▸ hr)

theorem replayOf_inv1 {pr res : PR} {extra : List RunStep} (hp : ReplayOf pr res extra) : Inv1 res := by
  obtain ⟨q, r, hq, _, _, hci, hrun, _⟩ := hp
  intro r' hr'
  rw [hci]
  exact replayRun_inv1_core q r hq r' (hrun ▸ hr')

theorem replayOf_ci {pr res : PR} {extra : List RunStep} (hp : ReplayOf pr res extra) (h : Inv1 pr) :
    res.ci = extra.foldl ciStep pr.ci := by
  obtain ⟨q, r, hq, ha, hs, hci, _, _⟩ := hp
  rw [hci, (replayRun_shape q r hq).1, hs, ha, List.foldl_append, inv1_base pr h]

theorem replayOf_inv2 {pr res : PR} {extra : List RunStep} (hp : ReplayOf pr res extra) (h : Inv2 pr) : Inv2 res := by
  obtain ⟨q, r, hq, ha, _, hci, hrun, _⟩ := hp
  obtain ⟨hc, _, hr⟩ := replayRun_shape q r hq
  have hb : Stamped (anchorCI r) := ha ▸ inv2_base pr h
  refine ⟨?_, ?_⟩
  · rw [hci, hc]; exact foldl_stamped _ _ hb
  · intro r' hr'
    rw [hrun] at hr'
    rcases hr with hn | ⟨w, r'', _, hs', _, hanc⟩
    · rw [hn] at hr'; cases hr'
    · rw [hs'] at hr'; cases hr'
      rw [hanc]; exact foldl_stamped _ _ hb

theorem replayOf_inv3 {past : List Settlement} {pr res : PR} {extra : List RunStep} (hp : ReplayOf pr res extra)
    (h : Inv3 past pr) (hx : ∀ st ∈ extra, ∀ x, st.settlement = some x → x ∈ past) : Inv3 past res := by
  obtain ⟨q, r, hq, _, hs, _, hrun, _⟩ := hp
  obtain ⟨_, _, hr⟩ := replayRun_shape q r hq
  intro r' hr' st hst x hxs
  rw [hrun] at hr'
  rcases hr with hn | ⟨w, r'', _, hs', hsteps, _⟩
  · rw [hn] at hr'; cases hr'
  · rw [hs'] at hr'; cases hr'
    rw [hsteps] at hst
    have hst' := List.mem_of_mem_drop hst
    rw [hs, List.mem_append] at hst'
    rcases hst' with hb | he
    · exact inv3_base past pr h st hb x hxs
    · exact hx st he x hxs

theorem direct_inv1 {pr res : PR} {f : CI → CI} (hd : Direct pr res f) : Inv1 res := by
  intro r hr; rw [hd.2.1] at hr; cases hr

theorem direct_inv2 {pr res : PR} {f : CI → CI} (hd : Direct pr res f) (h : Inv2 pr)
    (hf : ∀ ci, Stamped ci → Stamped (f ci)) : Inv2 res := by
  refine ⟨?_, ?_⟩
  · rw [hd.2.2.1]; exact hf _ h.1
  · intro r hr; rw [hd.2.1] at hr; cases hr

theorem direct_inv3 {past : List Settlement} {pr res : PR} {f : CI → CI} (hd : Direct pr res f) : Inv3 past res := by
  intro r hr; rw [hd.2.1] at hr; cases hr

theorem setHead_stamped (ci : CI) (h : String) (hs : Stamped ci) : Stamped (setHead ci h) := hs


theorem replayOf_clock {pr res : PR} {extra : List RunStep} (hp : ReplayOf pr res extra) :
    res.headUpdatedAt = pr.headUpdatedAt := by
  obtain ⟨_, _, _, _, _, _, _, h⟩ := hp
  exact h

theorem inv3_mono {past past' : List Settlement} {pr : PR} (h : Inv3 past pr) (hs : ∀ x ∈ past, x ∈ past') :
    Inv3 past' pr :=
  fun r hr st hst x hx => hs x (h r hr st hst x hx)

/-! ### The step functions, one at a time -/

theorem adv_inv1 (pr : PR) (a : Arrival) (h : String) : Inv1 (advancePullRequestHead pr a h) := by
  rcases advancePullRequestHead_kind pr a h with hk | hk
  · exact replayOf_inv1 hk
  · exact direct_inv1 hk

theorem adv_inv2 (pr : PR) (a : Arrival) (h : String) (hi : Inv2 pr) : Inv2 (advancePullRequestHead pr a h) := by
  rcases advancePullRequestHead_kind pr a h with hk | hk
  · exact replayOf_inv2 hk hi
  · exact direct_inv2 hk hi (fun ci hs => setHead_stamped ci h hs)

theorem adv_inv3 (past : List Settlement) (pr : PR) (a : Arrival) (h : String) (hi : Inv3 past pr) :
    Inv3 past (advancePullRequestHead pr a h) := by
  rcases advancePullRequestHead_kind pr a h with hk | hk
  · exact replayOf_inv3 hk hi (by intro st hst x hx; simp [headStep] at hst; subst hst; simp at hx)
  · exact direct_inv3 hk

theorem adv_clock (pr : PR) (a : Arrival) (h : String) :
    (advancePullRequestHead pr a h).headUpdatedAt = pr.headUpdatedAt := by
  rcases advancePullRequestHead_kind pr a h with ⟨_, _, _, _, _, _, _, hk⟩ | ⟨_, _, _, hk⟩ <;> exact hk

theorem adv_ci (pr : PR) (a : Arrival) (h : String) (hi : Inv1 pr) (hh : h ≠ "") :
    (advancePullRequestHead pr a h).ci = setHead pr.ci h := by
  rcases advancePullRequestHead_kind pr a h with hk | hk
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

theorem nameMove_inv3 (past : List Settlement) (pr : PR) (n : Named) (hi : Inv3 past pr) :
    Inv3 past (nameMove pr n) := by
  rcases nameMove_kind pr n with hk | hk
  · exact same_inv3 hk hi
  · exact replayOf_inv3 hk hi (by simp)

theorem nameMove_proj (pr : PR) (n : Named) (hi : Inv1 pr) :
    (nameMove pr n).ci = pr.ci ∧ (nameMove pr n).headUpdatedAt = pr.headUpdatedAt := by
  rcases nameMove_kind pr n with hk | hk
  · exact ⟨hk.1, hk.2.2⟩
  · exact ⟨by rw [replayOf_ci hk hi]; rfl, replayOf_clock hk⟩

theorem push_inv (past : List Settlement) (pr : PR) (p : Push) :
    (Inv1 pr → Inv1 (applyPush pr p)) ∧ (Inv2 pr → Inv2 (applyPush pr p)) ∧
    (Inv3 past pr → Inv3 past (applyPush pr p)) ∧
    (Inv1 pr → (applyPush pr p).ci = pr.ci ∧ (applyPush pr p).headUpdatedAt = pr.headUpdatedAt) := by
  unfold applyPush
  rcases applyPushDropping_kind pr p with ⟨_, hk⟩ | hk
  · exact ⟨same_inv1 hk, same_inv2 hk, same_inv3 hk, fun _ => ⟨hk.1, hk.2.2⟩⟩
  · exact ⟨fun _ => replayOf_inv1 hk, replayOf_inv2 hk, fun h => replayOf_inv3 hk h (by simp),
      fun h => ⟨by rw [replayOf_ci hk h]; rfl, replayOf_clock hk⟩⟩

theorem withStep_inv (past : List Settlement) (pr : PR) (s : RunStep) (hs : s.settlement = none) :
    (Inv1 (withStep pr s)) ∧ (Inv2 pr → Inv2 (withStep pr s)) ∧
    (Inv3 past pr → Inv3 past (withStep pr s)) ∧
    (Inv1 pr → (withStep pr s).ci = ciStep pr.ci s ∧ (withStep pr s).headUpdatedAt = pr.headUpdatedAt) := by
  rcases withStep_kind pr s with hk | hk
  · refine ⟨replayOf_inv1 hk, replayOf_inv2 hk, fun h => replayOf_inv3 hk h ?_,
      fun h => ⟨by rw [replayOf_ci hk h]; rfl, replayOf_clock hk⟩⟩
    intro st hst x hx; simp at hst; subst hst; rw [hs] at hx; cases hx
  · exact ⟨direct_inv1 hk, fun h => direct_inv2 hk h (fun ci hc => ciStep_stamped ci s hc), fun _ => direct_inv3 hk,
      fun _ => ⟨hk.2.2.1, hk.2.2.2⟩⟩

theorem redundantRev_spec (s : Settlement) : ∀ (l : List RunStep), redundantRev s l = true →
    ∃ st ∈ l, ∃ x, st.settlement = some x ∧ sameSettlement x s = true
  | [], h => by simp [redundantRev] at h
  | held :: rest, h => by
    unfold redundantRev at h
    split at h
    · cases h
    · split at h
      · rename_i x hx
        split at h
        · rename_i hsame
          exact ⟨held, by simp, x, hx, hsame⟩
        · obtain ⟨st, hst, y, hy, hsy⟩ := redundantRev_spec s rest h
          exact ⟨st, by simp [hst], y, hy, hsy⟩
      · obtain ⟨st, hst, y, hy, hsy⟩ := redundantRev_spec s rest h
        exact ⟨st, by simp [hst], y, hy, hsy⟩

theorem settle_step_inv (past : List Settlement) (pr : PR) (c : Settlement) :
    (Inv1 pr → Inv1 (applyCheckSettlement pr c).1) ∧ (Inv2 pr → Inv2 (applyCheckSettlement pr c).1) ∧
    (Inv3 past pr → Inv3 (past ++ [c]) (applyCheckSettlement pr c).1) ∧
    (Inv1 pr → Inv3 past pr → (∀ p ∈ past, sameSettlement p c = false) →
      (applyCheckSettlement pr c).1.ci = (settle pr.ci c).1 ∧
      (applyCheckSettlement pr c).1.headUpdatedAt = pr.headUpdatedAt) := by
  have sub : ∀ x ∈ past, x ∈ past ++ [c] := fun x hx => List.mem_append_left _ hx
  rcases applyCheckSettlement_kind pr c with hk | ⟨r, hr, hred, hk⟩ | hk
  · exact ⟨fun _ => direct_inv1 hk, fun h => direct_inv2 hk h (fun ci hs => settle_stamped ci c hs),
      fun _ => direct_inv3 hk, fun _ _ _ => ⟨hk.2.2.1, hk.2.2.2⟩⟩
  · refine ⟨same_inv1 hk, same_inv2 hk, fun h => inv3_mono (same_inv3 hk h) sub, ?_⟩
    intro _ h3 hnew
    unfold redundantSettlement at hred
    obtain ⟨st, hst, x, hx, hsame⟩ := redundantRev_spec c _ hred
    have := hnew x (h3 r hr st (List.mem_reverse.mp hst) x hx)
    rw [hsame] at this
    cases this
  · refine ⟨fun _ => replayOf_inv1 hk, replayOf_inv2 hk, fun h => replayOf_inv3 hk (inv3_mono h sub) ?_, ?_⟩
    · intro st hst x hx
      simp [settlementStep] at hst; subst hst; simp at hx; subst hx; simp
    · intro h1 _ _
      refine ⟨by rw [replayOf_ci hk h1]; rfl, replayOf_clock hk⟩

/-! ### One input of the fold -/

/-- The CI part and the clock of a record. -/
def proj (pr : PR) : CI × Time := (pr.ci, pr.headUpdatedAt)

/-- Whether a fact at head `h` moves the head of a record whose CI part is `ci` (`MovesBy`). -/
def movesCI (ci : CI) (h : String) : Bool := h != "" && h != ci.head

/-- What one input does to the CI part and the clock, read off the inputs alone: pushes and reads
do nothing to them. -/
def ciEv (w : CI × Time) : Input → CI × Time
  | .push _ => w
  | .sync h _ _ t =>
    if lateLifecycle t w.2 then w
    else ((if movesCI w.1 h then setHead w.1 h else w.1), latestClock w.2 t)
  | .close h t => ((if movesCI w.1 h then setHead w.1 h else w.1), latestClock w.2 t)
  | .settle c => ((settle w.1 c).1, w.2)
  | .reopen h => ({ (if h != w.1.head then setHead w.1 h else w.1) with fence := emptyFence }, w.2)
  | .read _ => w

def settleOf : Input → List Settlement
  | .settle c => [c]
  | _ => []

theorem synchronize_late (pr : PR) (h b s : String) (t : Time) (hl : lateLifecycle t pr.headUpdatedAt = true) :
    synchronize pr h b s t = nameMove pr { before := b, sha := h, sender := s, time := t } := by
  simp [synchronize, hl]

theorem synchronize_moves (pr : PR) (h b s : String) (t : Time) (hl : lateLifecycle t pr.headUpdatedAt = false)
    (hm : movesBy pr h = true) :
    synchronize pr h b s t =
      { advancePullRequestHead pr { before := b, sender := s, time := t, since := 0 } h with
        headUpdatedAt := latestClock (advancePullRequestHead pr { before := b, sender := s, time := t, since := 0 } h).headUpdatedAt t } := by
  simp [synchronize, hl, hm]

theorem synchronize_names (pr : PR) (h b s : String) (t : Time) (hl : lateLifecycle t pr.headUpdatedAt = false)
    (hm : movesBy pr h = false) :
    synchronize pr h b s t =
      { nameMove pr { before := b, sha := h, sender := s, time := t } with
        headUpdatedAt := latestClock (nameMove pr { before := b, sha := h, sender := s, time := t }).headUpdatedAt t } := by
  simp [synchronize, hl, hm]

theorem closeAt_moves (pr : PR) (h : String) (t : Time) (hm : movesCI pr.ci h = true) :
    closeAt pr h t = { advancePullRequestHead pr noArrival h with
      headUpdatedAt := latestClock (advancePullRequestHead pr noArrival h).headUpdatedAt t } := by
  simp only [movesCI] at hm
  simp [closeAt, hm]

theorem closeAt_stays (pr : PR) (h : String) (t : Time) (hm : movesCI pr.ci h = false) :
    closeAt pr h t = { pr with headUpdatedAt := latestClock pr.headUpdatedAt t } := by
  simp only [movesCI] at hm
  simp [closeAt, hm]

theorem reopen_eq (pr : PR) (h : String) :
    reopen pr h = withStep (if (h != pr.ci.head) = true then advancePullRequestHead pr noArrival h else pr) reopenStep := rfl

theorem step_inv1 (pr : PR) (x : Input) (hi : Inv1 pr) : Inv1 (step pr x) := by
  cases x with
  | push p => exact (push_inv [] pr p).1 hi
  | sync h b s t =>
    simp only [step, synchronize]
    split
    · exact nameMove_inv1 pr _ hi
    · show Inv1 (if movesBy pr h then _ else _)
      split
      · exact adv_inv1 _ _ _
      · exact nameMove_inv1 pr _ hi
  | close h t =>
    simp only [step, closeAt]
    show Inv1 (if (h != "" && h != pr.ci.head) = true then _ else _)
    split
    · exact adv_inv1 _ _ _
    · exact hi
  | settle c => exact (settle_step_inv [] pr c).1 hi
  | reopen h =>
    simp only [step, reopen]
    exact (withStep_inv [] _ reopenStep rfl).1
  | read v => exact hi

theorem step_inv2 (pr : PR) (x : Input) (hi : Inv2 pr) : Inv2 (step pr x) := by
  cases x with
  | push p => exact (push_inv [] pr p).2.1 hi
  | sync h b s t =>
    simp only [step, synchronize]
    split
    · exact nameMove_inv2 pr _ hi
    · show Inv2 (if movesBy pr h then _ else _)
      split
      · exact adv_inv2 _ _ _ hi
      · exact nameMove_inv2 pr _ hi
  | close h t =>
    simp only [step, closeAt]
    show Inv2 (if (h != "" && h != pr.ci.head) = true then _ else _)
    split
    · exact adv_inv2 _ _ _ hi
    · exact hi
  | settle c => exact (settle_step_inv [] pr c).2.1 hi
  | reopen h =>
    simp only [step, reopen]
    apply (withStep_inv [] _ reopenStep rfl).2.1
    split
    · exact adv_inv2 _ _ _ hi
    · exact hi
  | read v => exact hi

theorem step_inv3 (past : List Settlement) (pr : PR) (x : Input) (hi : Inv3 past pr) :
    Inv3 (past ++ settleOf x) (step pr x) := by
  have sub : ∀ y ∈ past, y ∈ past ++ settleOf x := fun y hy => List.mem_append_left _ hy
  cases x with
  | push p => exact inv3_mono ((push_inv past pr p).2.2.1 hi) sub
  | sync h b s t =>
    apply inv3_mono _ sub
    simp only [step, synchronize]
    split
    · exact nameMove_inv3 past pr _ hi
    · show Inv3 past (if movesBy pr h then _ else _)
      split
      · exact adv_inv3 past _ _ _ hi
      · exact nameMove_inv3 past pr _ hi
  | close h t =>
    apply inv3_mono _ sub
    simp only [step, closeAt]
    show Inv3 past (if (h != "" && h != pr.ci.head) = true then _ else _)
    split
    · exact adv_inv3 past _ _ _ hi
    · exact hi
  | settle c => exact (settle_step_inv past pr c).2.2.1 hi
  | reopen h =>
    apply inv3_mono _ sub
    simp only [step, reopen]
    apply (withStep_inv past _ reopenStep rfl).2.2.1
    split
    · exact adv_inv3 past _ _ _ hi
    · exact hi
  | read v => exact inv3_mono hi sub

theorem step_proj (past : List Settlement) (pr : PR) (x : Input) (h1 : Inv1 pr) (h3 : Inv3 past pr)
    (hnew : ∀ c, x = .settle c → ∀ p ∈ past, sameSettlement p c = false)
    (hreopen : ∀ h, x = .reopen h → h ≠ "") :
    proj (step pr x) = ciEv (proj pr) x := by
  cases x with
  | push p =>
    obtain ⟨hc, hk⟩ := (push_inv past pr p).2.2.2 h1
    simp only [proj, step, ciEv, hc, hk]
  | sync h b s t =>
    show proj (synchronize pr h b s t) = ciEv (pr.ci, pr.headUpdatedAt) (.sync h b s t)
    cases hl : lateLifecycle t pr.headUpdatedAt with
    | true =>
      rw [synchronize_late pr h b s t hl]
      obtain ⟨hc, hk⟩ := nameMove_proj pr { before := b, sha := h, sender := s, time := t } h1
      simp only [proj, ciEv, hl, ite_true]
      rw [hc, hk]
    | false =>
      have hmv : movesBy pr h = movesCI pr.ci h := rfl
      cases hm : movesBy pr h with
      | true =>
        rw [synchronize_moves pr h b s t hl hm]
        have hh : h ≠ "" := by
          simp only [movesBy, Bool.and_eq_true, bne_iff_ne, ne_eq] at hm; exact hm.1
        rw [hmv] at hm
        simp only [proj, ciEv, hl, hm, Bool.false_eq_true, ite_false, ite_true]
        rw [adv_ci pr _ h h1 hh, adv_clock]
      | false =>
        rw [synchronize_names pr h b s t hl hm]
        rw [hmv] at hm
        obtain ⟨hc, hk⟩ := nameMove_proj pr { before := b, sha := h, sender := s, time := t } h1
        simp only [proj, ciEv, hl, hm, Bool.false_eq_true, ite_false]
        rw [hc, hk]
  | close h t =>
    show proj (closeAt pr h t) = ciEv (pr.ci, pr.headUpdatedAt) (.close h t)
    cases hm : movesCI pr.ci h with
    | true =>
      rw [closeAt_moves pr h t hm]
      have hh : h ≠ "" := by
        simp only [movesCI, Bool.and_eq_true, bne_iff_ne, ne_eq] at hm; exact hm.1
      simp only [proj, ciEv, hm, ite_true]
      rw [adv_ci pr _ h h1 hh, adv_clock]
    | false =>
      rw [closeAt_stays pr h t hm]
      simp only [proj, ciEv, hm, Bool.false_eq_true, ite_false]
  | settle c =>
    obtain ⟨hc, hk⟩ := (settle_step_inv past pr c).2.2.2 h1 h3 (hnew c rfl)
    simp only [proj, step, ciEv, hc, hk]
  | reopen h =>
    have hh := hreopen h rfl
    show proj (reopen pr h) = ciEv (pr.ci, pr.headUpdatedAt) (.reopen h)
    rw [reopen_eq]
    generalize hp1 : (if (h != pr.ci.head) = true then advancePullRequestHead pr noArrival h else pr) = pr1
    have h1' : Inv1 pr1 := by
      rw [← hp1]; split
      · exact adv_inv1 _ _ _
      · exact h1
    have hci1 : pr1.ci = (if (h != pr.ci.head) = true then setHead pr.ci h else pr.ci) := by
      rw [← hp1]; split
      · exact adv_ci pr _ h h1 hh
      · rfl
    have hcl1 : pr1.headUpdatedAt = pr.headUpdatedAt := by
      rw [← hp1]; split
      · exact adv_clock _ _ _
      · rfl
    obtain ⟨hc, hk⟩ := (withStep_inv past pr1 reopenStep rfl).2.2.2 h1'
    simp only [proj, ciEv]
    rw [hc, hk, hcl1, hci1]
    simp [ciStep, reopenStep]
  | read v => rfl

/-! ## Theorem T1: the CI judgement does not depend on the pushes -/

def settleInputs : List Input → List Settlement
  | [] => []
  | x :: xs => settleOf x ++ settleInputs xs

/-- No settlement is delivered twice: no two settlement inputs are the same report
(`sameSettlement`). -/
def NoRedelivery (xs : List Input) : Prop := (settleInputs xs).Pairwise (fun a b => sameSettlement a b = false)

/-- No reopen names the empty head. -/
def NoEmptyReopen (xs : List Input) : Prop := ∀ h, Input.reopen h ∈ xs → h ≠ ""

theorem main_proj : ∀ (xs : List Input) (pr : PR) (past : List Settlement),
    Inv1 pr → Inv3 past pr → (∀ c ∈ settleInputs xs, ∀ p ∈ past, sameSettlement p c = false) →
    NoRedelivery xs → NoEmptyReopen xs → proj (runFrom pr xs) = xs.foldl ciEv (proj pr)
  | [], _, _, _, _, _, _, _ => rfl
  | x :: xs, pr, past, h1, h3, hpast, hn, he => by
    simp only [runFrom, List.foldl_cons]
    have hn' : NoRedelivery xs := by
      unfold NoRedelivery settleInputs at hn
      exact (List.pairwise_append.mp hn).2.1
    have he' : NoEmptyReopen xs := fun h hm => he h (List.mem_cons_of_mem _ hm)
    have hstep := step_proj past pr x h1 h3
      (by intro c hc p hp; subst hc; exact hpast c (by simp [settleInputs, settleOf]) p hp)
      (by intro h hx; subst hx; exact he h (by simp))
    rw [← hstep]
    apply main_proj xs (step pr x) (past ++ settleOf x) (step_inv1 pr x h1) (step_inv3 past pr x h3) _ hn' he'
    intro c hc p hp
    rcases List.mem_append.mp hp with hp | hp
    · exact hpast c (by simp [settleInputs, hc]) p hp
    · unfold NoRedelivery settleInputs at hn
      exact (List.pairwise_append.mp hn).2.2 p hp c hc

theorem emptyPR_inv1 (h : String) : Inv1 (emptyPR h) := fun _ hr => by cases hr
theorem emptyPR_inv3 (h : String) : Inv3 [] (emptyPR h) := fun _ hr => by cases hr
theorem emptyPR_inv2 (h : String) : Inv2 (emptyPR h) :=
  ⟨⟨⟨by simp [emptyPR, emptyFence], by simp [emptyPR, emptyFence]⟩, by simp [emptyPR]⟩, fun _ hr => by cases hr⟩

/-- **T1** (#2379, "every order of a pull request's pushes gives the pushes-first judgement", for
the CI judgement): from a new pull request, the CI part (head, fence, remembered fences) and the
clock after any input sequence are a function of its non-push inputs alone, given that no
settlement is delivered twice and no reopen names the empty head. -/
theorem ci_is_a_function_of_the_ci_inputs (h : String) (xs : List Input)
    (hn : NoRedelivery xs) (he : NoEmptyReopen xs) :
    proj (runFrom (emptyPR h) xs) = xs.foldl ciEv (proj (emptyPR h)) :=
  main_proj xs (emptyPR h) [] (emptyPR_inv1 h) (emptyPR_inv3 h) (by simp) hn he

/-- The inputs the CI judgement reads: every input but a push and a read of GitHub's verdict. -/
def ciInputs : List Input → List Input
  | [] => []
  | .push _ :: xs => ciInputs xs
  | .read _ :: xs => ciInputs xs
  | x :: xs => x :: ciInputs xs

theorem foldl_ciEv_ciInputs : ∀ (xs : List Input) (w : CI × Time), xs.foldl ciEv w = (ciInputs xs).foldl ciEv w
  | [], _ => rfl
  | x :: xs, w => by
    cases x <;> simp only [List.foldl_cons, ciInputs, ciEv] <;> exact foldl_ciEv_ciInputs xs _

/-- **T1, corollary**: two input sequences with the same non-push inputs in the same order give
the same CI judgement, wherever their pushes fall, in whatever order, delivered twice or lost. -/
theorem push_order_never_changes_the_ci_judgement (h : String) (xs ys : List Input)
    (hxn : NoRedelivery xs) (hxe : NoEmptyReopen xs) (hyn : NoRedelivery ys) (hye : NoEmptyReopen ys)
    (hsame : ciInputs xs = ciInputs ys) :
    (runFrom (emptyPR h) xs).ci = (runFrom (emptyPR h) ys).ci := by
  have hx := ci_is_a_function_of_the_ci_inputs h xs hxn hxe
  have hy := ci_is_a_function_of_the_ci_inputs h ys hyn hye
  rw [foldl_ciEv_ciInputs, hsame, ← foldl_ciEv_ciInputs] at hx
  have := hx.trans hy.symm
  exact congrArg Prod.fst this

/-! ## Theorem T2: no CI verdict stands for a head other than its own -/

theorem main_inv2 : ∀ (xs : List Input) (pr : PR), Inv2 pr → Inv2 (runFrom pr xs)
  | [], _, h => h
  | x :: xs, pr, h => by
    simp only [runFrom, List.foldl_cons]
    exact main_inv2 xs (step pr x) (step_inv2 pr x h)

/-- **T2**: in every reachable state, every check run the fence holds and every commit status it
keeps is stamped with the head the fence stands for (CheckedHead), and the same holds of every
fence the pull request remembers for a settled head. -/
theorem fence_holds_only_its_heads_runs (h : String) (xs : List Input) :
    Stamped (runFrom (emptyPR h) xs).ci :=
  (main_inv2 xs (emptyPR h) (emptyPR_inv2 h)).1

/-- **T2, corollary**: the runs the code reports as the current head's own (`HeadRuns`) are the
fence's runs when the fence stands for the current head (`Settled`), and none otherwise: no
verdict of another head is ever read as the head's. -/
theorem headRuns_are_the_fence_iff_settled (h : String) (xs : List Input) :
    headRuns (runFrom (emptyPR h) xs) =
      if settled (runFrom (emptyPR h) xs) then (runFrom (emptyPR h) xs).ci.fence.checkRuns.getD [] else [] := by
  have hs := (fence_holds_only_its_heads_runs h xs).1.1
  generalize runFrom (emptyPR h) xs = pr at hs ⊢
  unfold headRuns settled
  split
  · rename_i hset
    simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at hset
    apply List.filter_eq_self.mpr
    intro r hr
    have := hs r hr
    rw [this, hset.2]
    simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq, and_true]
    exact hset.2 ▸ hset.1
  · rename_i hset
    apply List.filter_eq_nil_iff.mpr
    intro r hr
    have := hs r hr
    simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq, not_and] at hset
    simp only [this, Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq, not_and]
    exact hset

/-! ## `provisional` decides nothing

The pushes `arrivalPushes` gives an arrival that waits (`provisional`'s answer) are read nowhere:
`advance` then makes no move, spends only the pushes of moves already made, and reports the
arrival unchained, whatever those pushes are. So every mutant of `provisional` is equivalent. -/

theorem advance_when_waiting (pr : PR) (a : Arrival) (h : String) (n : List Named)
    (hw : (arrivalPushes pr a h n).waits = true) :
    advance pr a h n =
      ({ pr with ci := { pr.ci with head := h },
                 verdict := if h != pr.ci.head then unreadVerdict else pr.verdict,
                 pushes := unspentPushes pr.pushes pr.moves true },
       false, (arrivalPushes pr a h n).names) := by
  unfold advance
  simp [hw]

end Classify
