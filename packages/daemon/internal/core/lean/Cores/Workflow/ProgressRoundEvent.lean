import Cores.Workflow.ProgressReportRound
import Cores.Workflow.ProgressEvents
import Cores.Workflow.StaleGate

/-!
# S3's widened pull request event keeps the invariant within a fact (`roundEvent_keeps`)

INFRA-6532 S3 on main. `step` sends a pull-request event to `pullRequestStep` (`Step.lean`): the implementing gate's
own event (`pullRequestEvent`, `ProgressEvents.pullRequestEvent_keeps_of`), or S3's widened one (`roundEvent`): the
review event (`reviewOn`) or the change of a pull request (`changeOn`), then the round settles where it stands
(`roundAfter`, through `settleRound`, `ProgressReport.settleRound_keeps`). Each write but three keeps every field the
invariant reads (`ProgressEntry.Fr`): the rows, the linked pull requests, the approval, the reviews consumed and the
merger's mark. The three are the round's moves (`settleRound`), the return of a request for changes at the merge
(`ProgressReport.keeps_rerunReturn`), and the reset's rerun of the stale steps (`rerunAgain`): the unrun starts of the
task's reruns withdrawn (`supersedeReruns`), the stale steps joined to its reruns (`joinReruns`), the first of them
started again at its merge (`oweRerun`, `ProgressEntry.rerunStart_keeps`), and the merger told.

The sites this module leaves open, each a named hypothesis stating its goal (S3OnMain to Main, 2026-12-20; no `sorry`):

- `SiteA`: a reset's rerun of a task that stands at its merge but is not idle (it waits for its join or its
  attestation, or it passed). Pending LEGION's yes to A2 (a rerun may run while the task waits at its merge, the
  loader lists its running step), mirrored when its Go lands.
- `SiteBReturn`, `SiteBSettle`: a passed task off main whose round stands (`roundStands` reads `standing`, which counts
  a passed task): the round's settle and the request for changes at the merge return it, and `returnWork` leaves it
  passed at its return place. Pending LEGION's yes to B2 (`returnWork` sets a passed task running), mirrored when its
  Go lands.
- `SiteC`: the delivered branch of a reset with no new commit (`rerunDelivered`): Go 1d26d7c0 compares the entries by
  equality (`approval.go:343-352`), so a refused start above the delivered run is withdrawn and not owed again. Pending
  the Go fix (`rerunDelivered` against a superseding owe), the invariant clause C1 and the named premise C3.
- `SiteE`: a reset's rerun of a task off its merge whose reruns hold its own place: `supersedeReruns` withdraws the
  start owed at that place (it spares the held start at the task's place, not the owed one).
- `ProgressReport.settleRound_keeps`'s `hPass` (`PassKeeps`): the pass of a rerun, pending S3's Go 1d26d7c0 mirror.
-/

namespace Workflow.ProgressRoundEvent

open Workflow Progress ProgressEntry

set_option linter.unusedSimpArgs false

/-! ## Frames: writes of fields the invariant does not read -/

/-- A write of the pull request that keeps its state and merge base, the two fields of it the invariant reads. -/
theorem fr_pr (a : Stepping) (pr : PullRequest) (hs : pr.state = a.s.pullRequest.state)
    (hb : pr.mergedIntoIssueBase = a.s.pullRequest.mergedIntoIssueBase) :
    ProgressEntry.Fr a { a with s.pullRequest := pr } :=
  ⟨⟨rfl, rfl, rfl, rfl, hs, hb, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩,
    ProgressEntry.grows_of_eq rfl rfl⟩

/-- The consumption of a review (`seenBy`) writes the pull request's consumed marks alone. -/
theorem seenBy_fields (pr : PullRequest) (rv : Review) :
    (seenBy pr rv).state = pr.state ∧ (seenBy pr rv).mergedIntoIssueBase = pr.mergedIntoIssueBase := by
  unfold seenBy
  split <;> exact ⟨rfl, rfl⟩

/-- The approval set or reset (`startApproval`) writes the approval and why it last reset. -/
theorem fr_startApproval (st : Stepping) (d : ReviewDecision) (rv : Review) :
    ProgressEntry.Fr st (startApproval st d rv) := by
  unfold startApproval
  dsimp only
  repeat' split
  all_goals first
    | exact ProgressEntry.Fr.refl _
    | exact ⟨by same_rfl, ProgressEntry.grows_of_eq rfl rfl⟩

/-- A loop each of whose passes keeps a frame of `st` hands back a frame of `st`. -/
theorem fr_loop {α : Type} {st X : Stepping} (hX : ProgressEntry.Fr st X) (l : List α)
    (f : α → Stepping × Nat → Id (ForInStep (Stepping × Nat)))
    (hf : ∀ a ∈ l, ∀ b : Stepping × Nat, ProgressEntry.Fr st b.1 → ProgressEntry.Fr st (Id.run (f a b)).value.1) :
    ProgressEntry.Fr st (Id.run (forIn l (X, 0) f)).1 :=
  forIn_inv (fun b : Stepping × Nat => ProgressEntry.Fr st b.1) hX hf

/-- The decision of a review written on each pull request of the round it decides (`decideEach`): rows and linked pull
requests alone. -/
theorem fr_decideEach (st : Stepping) (t : Task) (rv : Review) (d : ReviewDecision) (own : Bool) (li : Nat)
    (linked : Bool) (entry : Run) : ProgressEntry.Fr st (decideEach st t rv d own li linked entry) := by
  unfold decideEach
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals
    refine fr_loop ?_ _ _ fun _ _ b hb => ?_
    · first | exact ProgressEntry.Fr.refl _ | exact ProgressEntry.fr_rows _ _
    · dsimp only [Id.run]
      split
      · exact hb.trans (ProgressEntry.fr_linked _ _)
      · exact hb

/-- A frame of `st` by the review event's record writes (every field `Same` reads by `rfl`, or the pull request's state
and merge base kept through a consumption, `seenBy_fields`, through the consumption's choice), its choices, and its
loops over the linked pull requests. -/
macro "round_fr" : tactic => `(tactic| repeat' (first
  | exact ProgressEntry.Fr.refl _
  | with_reducible apply ProgressReport.fr_ite
  | (with_reducible show ProgressEntry.Fr _ (Prod.fst _)
     refine Workflow.ProgressRoundEvent.fr_loop ?_ _ _ ?_)
  | (intro _ _ b hb
     dsimp only [Id.run]
     split <;> first | exact hb | exact hb.trans (ProgressEntry.fr_linked _ _))
  | (refine ⟨⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩,
        ProgressEntry.grows_of_eq ?_ ?_⟩ <;>
     first
       | rfl
       | exact (Workflow.ProgressRoundEvent.seenBy_fields _ _).1
       | exact (Workflow.ProgressRoundEvent.seenBy_fields _ _).2
       | (split <;> first
           | rfl
           | exact (Workflow.ProgressRoundEvent.seenBy_fields _ _).1
           | exact (Workflow.ProgressRoundEvent.seenBy_fields _ _).2))))

/-! ## The withdrawal of held starts (`withdrawAgentWaits`) -/

theorem waitWithdrawals_last (issue : String) (g : Int64) (which : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    ∀ (L : Core.EffectID) (ws : List AgentWaiter),
      waitWithdrawals issue g which by_ L ws = [] ∨
        L + Int64.ofNat (waitWithdrawals issue g which by_ L ws).length ∈
          (waitWithdrawals issue g which by_ L ws).map (·.id)
  | _, [] => Or.inl rfl
  | L, w :: ws => by
    unfold waitWithdrawals
    split
    · right
      rcases waitWithdrawals_last issue g which by_ (L + 1) ws with h | h
      · rw [h]; simp
      · simp only [List.length_cons, List.map_cons, List.mem_cons]
        right
        have e : L + Int64.ofNat ((waitWithdrawals issue g which by_ (L + 1) ws).length + 1) =
            L + 1 + Int64.ofNat (waitWithdrawals issue g which by_ (L + 1) ws).length := by
          rw [Int64.ofNat_add, Int64.add_comm (Int64.ofNat _) (Int64.ofNat 1), ← Int64.add_assoc]
          rfl
        rw [e]
        exact h
    · exact waitWithdrawals_last issue g which by_ L ws

theorem grows_withdrawAgentWaits (st : Stepping) (which : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    ProgressEntry.Grows st (withdrawAgentWaits st which by_) := by
  rw [withdrawAgentWaits_spec]
  refine ⟨(waitWithdrawals st.s.issue st.s.generation which by_ st.s.lastEffect st.s.agentWaiters).map (·.id),
    by simp, ?_⟩
  rcases waitWithdrawals_last st.s.issue st.s.generation which by_ st.s.lastEffect st.s.agentWaiters with h | h
  · left; rw [h]; simp
  · exact Or.inr h

/-- `withdrawAgentWaits` keeps the invariant where no wait it withdraws is the held start of a task waiting for its
agent, nor the held start of a stale step a task outside the exemptions runs again at its merge (as
`mootAgentTask_keeps`, for any choice of waits). -/
theorem withdrawAgentWaits_keeps {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st)
    (which : AgentWaiter → Bool) (by_ : Core.Withdrawal)
    (hheld : ∀ w ∈ st.s.agentWaiters, which w = true → ∀ t ∈ st.s.tasks, t.state = TaskRunning →
      t.wait = WaitAgent → ¬ HeldW st.s t w)
    (hrr : ∀ w ∈ st.s.agentWaiters, which w = true → ∀ t ∈ st.s.tasks, ∀ p, (t.id, t.«at») ∉ P →
      MergeRerunAt t p → ¬ RerunW st.s t p w) :
    ProgressEntry.Keeps P (withdrawAgentWaits st which by_) := by
  have hg := grows_withdrawAgentWaits st which by_
  rw [withdrawAgentWaits_spec] at hg ⊢
  refine h.step hg fun hi => Or.inr ?_
  have hc := (invAt_iff.mp hi).1
  refine core_waiters hc (by same_rfl) (fun w hm => ?_) ?_ ?_ (fun w hm => Or.inl (List.mem_filter.mp hm).1)
  · have hm' := (List.mem_filter.mp hm).1
    exact ⟨hc.contract.episodes w hm', hc.noHolds.2.2.2.2.2 w hm', hc.contract.noMergeWaits w hm'⟩
  · intro t ht hrun hwa ⟨w, hm, hW⟩
    refine ⟨w, List.mem_filter.mpr ⟨hm, ?_⟩, hW⟩
    cases hwh : which w
    · rfl
    · exact absurd hW (hheld w hm hwh t ht hrun hwa)
  · intro t ht p hp hra hrc
    refine rerunCarried_waiters hrc (fun w hm hW => List.mem_filter.mpr ⟨hm, ?_⟩)
      fun w hm _ _ _ => (List.mem_filter.mp hm).1
    cases hwh : which w
    · rfl
    · exact absurd hW (hrr w hm hwh t ht p hp hra)

/-! ## The withdrawal of the reruns' unrun starts (`supersedeReruns`) -/

/-- What `supersedeReruns` keeps: every field but the owed starts, the waits, the counter and the effects; each owed
start but `t`'s at a place of its reruns, and each held start but `t`'s at a place of its reruns off its own. -/
theorem supersede_fields (st : Stepping) (t : Task) :
    (supersedeReruns st t).s.tasks = st.s.tasks ∧ (supersedeReruns st t).s.openRuns = st.s.openRuns ∧
      (supersedeReruns st t).s.generation = st.s.generation ∧
      (supersedeReruns st t).s.closeHeld = st.s.closeHeld ∧
      (supersedeReruns st t).s.ownArchitect = st.s.ownArchitect ∧
      (supersedeReruns st t).s.runningAgents = st.s.runningAgents ∧
      (supersedeReruns st t).s.runningAgentsKnown = st.s.runningAgentsKnown ∧
      (supersedeReruns st t).s.attests = st.s.attests ∧
      (∀ o ∈ st.s.owed, (o.task = t.id → o.place ∉ t.reruns) → o ∈ (supersedeReruns st t).s.owed) ∧
      ∀ w ∈ st.s.agentWaiters, (w.task = t.id → w.place ∈ t.reruns → w.place = t.«at») →
        w ∈ (supersedeReruns st t).s.agentWaiters := by
  obtain ⟨ow, L, ws, E, -, hs⟩ := supersedeReruns_eq st t
  have hfix : (supersedeReruns st t).s.tasks = st.s.tasks ∧ (supersedeReruns st t).s.openRuns = st.s.openRuns ∧
      (supersedeReruns st t).s.generation = st.s.generation ∧
      (supersedeReruns st t).s.closeHeld = st.s.closeHeld ∧
      (supersedeReruns st t).s.ownArchitect = st.s.ownArchitect ∧
      (supersedeReruns st t).s.runningAgents = st.s.runningAgents ∧
      (supersedeReruns st t).s.runningAgentsKnown = st.s.runningAgentsKnown ∧
      (supersedeReruns st t).s.attests = st.s.attests := by
    rw [hs]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  refine ⟨hfix.1, hfix.2.1, hfix.2.2.1, hfix.2.2.2.1, hfix.2.2.2.2.1, hfix.2.2.2.2.2.1, hfix.2.2.2.2.2.2.1,
    hfix.2.2.2.2.2.2.2, ?_, ?_⟩
  · unfold supersedeReruns
    simp only [Id.run_bind, Id.run_pure]
    rw [withdrawAgentWaits_spec]
    dsimp only
    refine forIn_inv (fun X : Stepping => ∀ o ∈ st.s.owed, (o.task = t.id → o.place ∉ t.reruns) → o ∈ X.s.owed)
      (fun _ h _ => h) ?_
    intro place hp X hX o ho hot
    dsimp only [Id.run]
    generalize stepAt t place = q
    obtain ⟨step, ok⟩ := q
    dsimp only
    split
    · rw [mootOwed_eq]
      refine List.mem_filter.mpr ⟨hX o ho hot, ?_⟩
      by_cases hid : o.task = t.id
      · have hne : o.place ≠ place := fun he => hot hid (he ▸ hp)
        simp [hne]
      · simp [hid]
    · exact hX o ho hot
  · intro w hw hk
    unfold supersedeReruns
    simp only [Id.run_bind, Id.run_pure]
    rw [withdrawAgentWaits_spec]
    dsimp only
    have hkeep : ∀ X : Stepping, X.s.agentWaiters = st.s.agentWaiters →
        w ∈ X.s.agentWaiters.filter
          (fun w => !(w.task == t.id && t.reruns.contains w.place && w.place != t.«at»)) := by
      intro X hX
      rw [hX]
      refine List.mem_filter.mpr ⟨hw, ?_⟩
      by_cases h1 : w.task = t.id
      · by_cases h2 : w.place ∈ t.reruns
        · simp [hk h1 h2]
        · simp [h2]
      · simp [h1]
    refine hkeep _ (forIn_inv (fun X : Stepping => X.s.agentWaiters = st.s.agentWaiters) rfl ?_)
    intro place _ X hX
    dsimp only [Id.run]
    generalize stepAt t place = q
    obtain ⟨step, ok⟩ := q
    dsimp only
    split
    · rw [mootOwed_eq]; exact hX
    · exact hX

theorem grows_supersedeReruns (st : Stepping) (t : Task) : ProgressEntry.Grows st (supersedeReruns st t) := by
  unfold supersedeReruns
  simp only [Id.run_bind, Id.run_pure]
  refine (forIn_inv (fun X : Stepping => ProgressEntry.Grows st X) (ProgressEntry.Grows.refl _) ?_).trans
    (grows_withdrawAgentWaits _ _ _)
  intro place _ X hX
  dsimp only [Id.run]
  generalize stepAt t place = q
  obtain ⟨step, ok⟩ := q
  dsimp only
  split
  · exact hX.trans (ProgressEntry.grows_mootOwed _ _ _)
  · exact hX

/-- The withdrawal of the reruns' unrun starts of `T` keeps the invariant with `T` exempt: each owed start it withdraws
is `T`'s at a place of its reruns, which is not `T`'s own, and each held start it withdraws is `T`'s off its place. -/
theorem supersede_keeps {Q : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps Q st) {T : Task}
    (hT : T ∈ st.s.tasks) (hQ : (T.id, T.«at») ∈ Q) (hat : T.«at» ∉ T.reruns) :
    ProgressEntry.Keeps Q (supersedeReruns st T) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_supersedeReruns st T))
  have hN := (invAt_iff.mp hI).1.contract.nodup
  have huniq : ∀ u ∈ st.s.tasks, u.id = T.id → u = T := fun u hu he => C5Frames.eq_of_ids_nodup hN hu hT he
  have key : ∀ (f : Int64 → Stepping → Id (ForInStep Stepping)),
      (∀ a ∈ T.reruns, ∀ X : Stepping, (ProgressEntry.Keeps Q X ∧ X.s.tasks = st.s.tasks) →
        ProgressEntry.Keeps Q (Id.run (f a X)).value ∧ (Id.run (f a X)).value.s.tasks = st.s.tasks) →
      ProgressEntry.Keeps Q (withdrawAgentWaits (Id.run (forIn T.reruns st f))
        (fun w => w.task == T.id && T.reruns.contains w.place && w.place != T.«at») Core.EntrySuperseded) := by
    intro f hf
    obtain ⟨hL, hLt⟩ :=
      forIn_inv (fun X : Stepping => ProgressEntry.Keeps Q X ∧ X.s.tasks = st.s.tasks) ⟨Or.inr hI, rfl⟩ hf
    refine withdrawAgentWaits_keeps hL _ _ ?_ ?_
    · intro w _ hwh t ht _ _ hW
      simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq] at hwh
      rw [hLt] at ht
      have htT := huniq t ht (hW.1.symm.trans hwh.1.1)
      subst htT
      exact hwh.2 hW.2.1
    · intro w _ hwh t ht p hp _ hW
      simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq] at hwh
      rw [hLt] at ht
      have htT := huniq t ht (hW.1.symm.trans hwh.1.1)
      subst htT
      exact hp hQ
  unfold supersedeReruns
  simp only [Id.run_bind, Id.run_pure]
  refine key _ fun place hp X ⟨hX, hXt⟩ => ?_
  dsimp only [Id.run]
  generalize stepAt T place = q
  obtain ⟨step, ok⟩ := q
  dsimp only
  split
  · refine ⟨mootOwed_keeps hX _ _ ?_ ?_, by rw [mootOwed_eq]; exact hXt⟩
    · intro o _ hm u hu hid hat' _
      simp only [Bool.and_eq_true, beq_iff_eq] at hm
      rw [hXt] at hu
      have huT := huniq u hu (hid.trans hm.1.1)
      subst huT
      exact absurd (hat' ▸ hm.1.2 ▸ hp) hat
    · intro o _ hm u hu hid _
      simp only [Bool.and_eq_true, beq_iff_eq] at hm
      rw [hXt] at hu
      have huT := huniq u hu (hid.trans hm.1.1)
      subst huT
      exact Or.inl hQ
  · exact ⟨hX, hXt⟩

/-! ## The stale places a reset names are steps of the line that are no merge -/

/-- The places `stale` are steps of `t`'s line that are no merge (`RerunPlaces` of each place a rerun joins). -/
def StaleSteps (t : Task) (stale : List Int64) : Prop :=
  ∀ p ∈ stale, (stepAt t p).2 = true ∧ (stepAt t p).1.phase ≠ Merging

theorem places_mem {keep : LineStep → Bool} :
    ∀ (l : List LineStep) (k : Nat) (q : Int64), q ∈ placesFrom keep l (Int64.ofNat (k + 1)) →
      ∃ j, j < l.length ∧ q = Int64.ofNat (k + 1 + j) ∧ keep (l.getD j default) = true
  | [], _, _, h => by simp [placesFrom] at h
  | s :: rest, k, q, h => by
    unfold placesFrom at h
    rw [Rows.ofNat_succ k] at h
    split at h
    · rename_i hk
      rcases List.mem_cons.mp h with rfl | h
      · exact ⟨0, by simp, by simp, by simpa using hk⟩
      · obtain ⟨j, hj, rfl, hkj⟩ := places_mem rest (k + 1) q h
        exact ⟨j + 1, by simp; omega, by congr 1; omega, by simpa using hkj⟩
    · obtain ⟨j, hj, rfl, hkj⟩ := places_mem rest (k + 1) q h
      exact ⟨j + 1, by simp; omega, by congr 1; omega, by simpa using hkj⟩

theorem mem_places {keep : LineStep → Bool} :
    ∀ (l : List LineStep) (k j : Nat), j < l.length → keep (l.getD j default) = true →
      Int64.ofNat (k + 1 + j) ∈ placesFrom keep l (Int64.ofNat (k + 1))
  | [], _, _, h, _ => absurd h (Nat.not_lt_zero _)
  | s :: rest, k, 0, _, hk => by
    unfold placesFrom
    have hs : keep s = true := by simpa using hk
    simp [hs]
  | s :: rest, k, j + 1, hj, hk => by
    unfold placesFrom
    have ih := mem_places rest (k + 1) j (by simpa using hj) (by simpa using hk)
    rw [show k + 1 + 1 + j = k + 1 + (j + 1) by omega, ← Rows.ofNat_succ k] at ih
    split
    · exact List.mem_cons_of_mem _ ih
    · exact ih

theorem ofNat_le_ofNat {a b : Nat} (h : a ≤ b) (hb : b < 2 ^ 63) : Int64.ofNat a ≤ Int64.ofNat b := by
  rw [Int64.le_iff_toInt_le, Rows.ofNat_toInt (by omega), Rows.ofNat_toInt hb]
  exact_mod_cast h

theorem head_le {keep : LineStep → Bool} :
    ∀ (l : List LineStep) (k : Nat), k + l.length < 2 ^ 62 → ∀ q ∈ placesFrom keep l (Int64.ofNat (k + 1)),
      (placesFrom keep l (Int64.ofNat (k + 1))).headD 0 ≤ q
  | [], _, _, _, h => by simp [placesFrom] at h
  | s :: rest, k, hb, q, h => by
    have hb' : k + 1 + rest.length < 2 ^ 62 := by simp at hb; omega
    unfold placesFrom at h ⊢
    rw [Rows.ofNat_succ k] at h ⊢
    split
    · rename_i hk
      rw [if_pos hk] at h
      simp only [List.headD_cons]
      rcases List.mem_cons.mp h with rfl | h
      · exact Int64.le_refl _
      · obtain ⟨j, hj, rfl, -⟩ := places_mem rest (k + 1) q h
        exact ofNat_le_ofNat (by omega) (by omega)
    · rename_i hk
      rw [if_neg hk] at h
      exact head_le rest (k + 1) hb' q h

/-- The places a reset makes stale are steps of the task's line before its merge, so no merge. -/
theorem stale_steps {s : State} {t : Task} (hN : t.line.length < 2 ^ 62) (testing : Bool) :
    StaleSteps t (stalePlaces s t testing) := by
  intro p hp
  unfold stalePlaces at hp
  split at hp
  · unfold gateStalePlaces at hp
    obtain ⟨-, hc⟩ := List.mem_filter.mp hp
    simp only [Bool.and_eq_true] at hc
    have hsp := hc.1.2
    refine ⟨isStepPlace_step hsp, ?_⟩
    unfold isStepPlace at hsp
    generalize stepAt t p = q at hsp ⊢
    obtain ⟨step, ok⟩ := q
    simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hsp
    exact hsp.2
  · unfold typedStalePlaces at hp
    obtain ⟨hpl, hlt⟩ := List.mem_filter.mp hp
    have hlt' : p < mergePlace t := by simpa using hlt
    obtain ⟨j, hj, rfl, -⟩ := places_mem t.line 0 p (by simpa using hpl)
    have hst : stepAt t (Int64.ofNat (0 + 1 + j)) = (t.line.getD j default, true) := by
      rw [show 0 + 1 + j = j + 1 by omega]
      exact Rows.stepAt_place t hj hN
    rw [hst]
    refine ⟨rfl, fun hm => ?_⟩
    have hmem := mem_places (keep := fun step => step.phase == Merging) t.line 0 j hj (by exact beq_iff_eq.mpr hm)
    have hle := head_le (keep := fun step => step.phase == Merging) t.line 0 (by omega) _ hmem
    have hle' : mergePlace t ≤ Int64.ofNat (0 + 1 + j) := by
      unfold mergePlace
      simpa using hle
    rw [Int64.le_iff_toInt_le] at hle'
    rw [Int64.lt_iff_toInt_lt] at hlt'
    omega

/-! ## The task a reset's rerun writes -/

theorem joined_mem {t : Task} {stale : List Int64} {p : Int64} (h : p ∈ joinReruns t stale) :
    p ∈ t.reruns ∨ p ∈ stale := by
  simp only [joinReruns, List.mem_filter] at h
  simpa using h.2

theorem reruns_joined {t : Task} {stale : List Int64} {p : Int64} (hp : p ∈ t.reruns)
    (hs : (stepAt t p).2 = true) : p ∈ joinReruns t stale := by
  unfold joinReruns
  rw [List.mem_filter]
  exact ⟨StaleGate.mem_places_of_stepAt hs, by simp [hp]⟩

/-- A task that stands at a phase of a step runs or passed, at a step of its line. -/
theorem standing_running {t : Task} {ph : Phase} (h : standing t = ph) (h1 : ph ≠ Admitted) (h2 : ph ≠ Held)
    (h3 : ph ≠ AwaitingChildren) (h4 : ph ≠ Verifying) (h5 : ph ≠ Done) :
    (t.state = TaskRunning ∨ t.state = TaskPassed) ∧ (stepAt t t.«at»).2 = true := by
  unfold standing at h
  by_cases hs : (t.state == TaskRunning || t.state == TaskPassed) = true
  · simp only [hs, ↓reduceIte] at h
    refine ⟨by simpa using hs, ?_⟩
    generalize hq : stepAt t t.«at» = q at h
    obtain ⟨step, ok⟩ := q
    cases ok
    · simp only [Bool.false_eq_true, ↓reduceIte] at h
      exact absurd h.symm h1
    · first | rfl | simp [hq]
  · simp only [hs, Bool.false_eq_true, ↓reduceIte] at h
    exfalso
    split at h
    · exact h2 h.symm
    · split at h
      · exact h3 h.symm
      · split at h
        · exact h4 h.symm
        · exact h5 h.symm

theorem stepAt_default {t : Task} {p : Int64} (h : (stepAt t p).2 = false) : (stepAt t p).1 = default := by
  unfold stepAt at h ⊢
  split <;> simp_all

/-- A running task that stands at no merge stands at no merge step. -/
theorem phaseAt_off {t : Task} (hrun : t.state = TaskRunning) (hm : standing t ≠ Merging) : phaseAt t ≠ Merging := by
  unfold phaseAt
  cases hok : (stepAt t t.«at»).2
  · rw [stepAt_default hok]; decide
  · rw [← rerun_standing hrun hok]; exact hm

/-- The reruns of the task at `ti` written (`J`, steps of its line that are no merge), the task exempt at its place:
its state, wait, place and line stay, so its held start stands; an occupant of it holds no stale step's start where it
stands off its merge, owes no rerun, or no occupant names it. -/
theorem putReruns_keeps {Q : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps Q st) {ti : Nat}
    (hi : ti < st.s.tasks.length) {T : Task} (ht : st.s.tasks.getD ti default = T) (J : List Int64)
    (hQ : (T.id, T.«at») ∈ Q) (hJ : StaleSteps T J)
    (hocc : phaseAt T ≠ Merging ∨ J = [] ∨ ∀ o ∈ st.s.runningAgents, o.task ≠ T.id) :
    ProgressEntry.Keeps Q { st with s.tasks := putTask st.s.tasks ti { T with reruns := J } } := by
  subst ht
  have hT : st.s.tasks.getD ti default ∈ st.s.tasks := getD_mem hi
  refine h.step (ProgressEntry.grows_of_eq rfl rfl) fun hI => Or.inr ?_
  have hc := (invAt_iff.mp hI).1
  have hN := hc.contract.nodup
  refine core_task (u := { st.s.tasks.getD ti default with reruns := J }) hc hi rfl (by same_rfl) rfl rfl rfl
    (hc.noHolds.2.2.2.2.1 (st.s.tasks.getD ti default) hT)
    (by exact Ledger.always hc.ledger (st.s.tasks.getD ti default) hT) ?_
    (fun x hx _ => hx) (Or.inl ⟨hQ, ?_⟩)
    (Or.inr fun p hp => by rw [ProgressReport.stepAt_reruns]; exact hJ p hp)
  · intro o ho hot
    obtain ⟨u, hu, huid, hcase⟩ := hc.occupants.2 o ho
    have he : u = st.s.tasks.getD ti default := C5Frames.eq_of_ids_nodup hN hu hT (huid.trans hot)
    rw [he] at hcase
    rcases hocc with hph | hJ0 | hno
    · rcases hcase with ⟨hidle, hstp, -⟩ | ⟨hs, hw, -⟩
      · exact Or.inl ⟨hidle, by rw [ProgressReport.stepAt_reruns]; exact hstp,
          fun w _ hcl => noRerun (t := { st.s.tasks.getD ti default with reruns := J }) (Or.inl hph) hcl.1⟩
      · exact Or.inr ⟨hs, hw, fun hm => absurd hm hph⟩
    · subst hJ0
      rcases hcase with ⟨hidle, hstp, -⟩ | ⟨hs, hw, -⟩
      · exact Or.inl ⟨hidle, by rw [ProgressReport.stepAt_reruns]; exact hstp,
          fun w _ hcl => noRerun (t := { st.s.tasks.getD ti default with reruns := [] }) (Or.inr rfl) hcl.1⟩
      · exact Or.inr ⟨hs, hw, fun _ => rfl⟩
    · exact absurd hot (hno o ho)
  · intro hrun hwa
    obtain ⟨w, hw, h1, h2, h3, h4, h5, h6⟩ := heldStart_iff.mp (Ledger.waits hc.ledger _ hT hrun hwa)
    have hti : (taskIndex st.s.tasks w.task).1 = ti := by rw [h1, C5Frames.taskIndex_nodup hN hi]
    have hv : invalidAgentWait
        { st.s with tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with reruns := J } } w =
        invalidAgentWait st.s w :=
      ProgressReport.invalidAgentWait_reruns (a := st.s)
        (b := { st.s with tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with reruns := J } }) rfl rfl
        (map_id_set' (l := st.s.tasks) (i := ti) rfl) w J
        (by rw [hti]; exact ProgressEntry.getD_putTask_self hi _)
        (by rw [hti]; exact hwa) (by rw [hti]; exact h2.symm)
    exact heldStart_iff.mpr ⟨w, hw, h1, h2, h3, h4, hv.trans h5, h6⟩

/-! ## The start of the first stale step for a task whose own start is in progress -/

/-- `rerunWait_keeps` with the task kept exempt: the held start of `t`'s first stale step, `t`'s own held starts
gone, keeps the invariant with `t` exempt at its place. -/
theorem rerunWait_keepsEx {P : List (String × Int64)} {S : Stepping} (h : ProgressEntry.Keeps P S) {i : Nat}
    (hi : i < S.s.tasks.length) {t : Task} (ht : S.s.tasks.getD i default = t) {p : Int64}
    (hw : t.wait = "") (hpm : (stepAt t p).1.phase ≠ Merging) (hP : (t.id, t.«at») ∈ P)
    (hocc : ∀ o ∈ S.s.runningAgents, o.task ≠ t.id) (claim reason : String) (since : Core.Time) :
    ProgressEntry.Keeps P { waitAgent S { t with «at» := p } (stepAt t p).1 { (default : Owe) with claim, reason } since
      with s.tasks := S.s.tasks } := by
  have hg := grows_withTasks (grows_waitAgent S { t with «at» := p } (stepAt t p).1
    { (default : Owe) with claim, reason } since) S.s.tasks
  rcases h with hb | hI
  · exact Or.inl (hb.grows hg)
  have hc := (invAt_iff.mp hI).1
  have hN := hc.contract.nodup
  have htm : t ∈ S.s.tasks := ht ▸ getD_mem hi
  have hWa : (waitAgent S { t with «at» := p } (stepAt t p).1 { (default : Owe) with claim, reason }
      since).s.agentWaiters = put (S.s.agentWaiters.filter (·.task != t.id))
        (newWait S { t with «at» := p } (stepAt t p).1 { (default : Owe) with claim, reason } since) waitCmp :=
    waitAgent_agentWaiters _ _ _ _ _
  rw [waitAgent_eq, hWa] at hg ⊢
  refine ProgressEntry.Keeps.step (Or.inr hI : ProgressEntry.Keeps P S) hg fun _ => ?_
  by_cases h0 : S.s.lastEffect + Int64.ofNat (waitMs S { t with «at» := p }).length + 1 = 0
  · left
    refine ⟨_, List.mem_append_right _ List.mem_cons_self, ?_⟩
    show S.s.lastEffect + Int64.ofNat (waitMs S { t with «at» := p }).length + 1 ≤ 0
    rw [h0]; exact Int64.le_refl _
  right
  have hkeep : ∀ w ∈ S.s.agentWaiters, w.task ≠ t.id → w ∈ put (S.s.agentWaiters.filter (·.task != t.id))
      (newWait S { t with «at» := p } (stepAt t p).1 { (default : Owe) with claim, reason } since) waitCmp :=
    fun w hm hne => mem_put_of_mem (List.mem_filter.mpr ⟨hm, by simpa using hne⟩) (waitCmp_ne hne)
  have hA : Core P { S.s with
      agentWaiters := put (S.s.agentWaiters.filter (·.task != t.id))
        (newWait S { t with «at» := p } (stepAt t p).1 { (default : Owe) with claim, reason } since) waitCmp } := by
    refine core_waiters hc (by same_rfl) (fun w hm => ?_) ?_ ?_ ?_
    · rcases ProgressEntry.mem_put_cases hm with hm | rfl
      · have hm' := (List.mem_filter.mp hm).1
        exact ⟨hc.contract.episodes w hm', hc.noHolds.2.2.2.2.2 w hm', hc.contract.noMergeWaits w hm'⟩
      · exact ⟨h0, rfl, hpm⟩
    · intro u hu _ hwa ⟨w, hm, hW⟩
      refine ⟨w, hkeep w hm fun he => ?_, hW⟩
      have hut : u = t := C5Frames.eq_of_ids_nodup hN hu htm ((heldW_task hW).symm.trans he)
      rw [hut, hw] at hwa
      exact absurd hwa (by decide)
    · intro u hu p' hp _ hrc
      refine rerunCarried_waiters hrc (fun w hm hW => hkeep w hm fun he =>
        hp (by rw [C5Frames.eq_of_ids_nodup hN hu htm (hW.1.symm.trans he)]; exact hP)) fun w hm _ h2 _ => ?_
      rcases ProgressEntry.mem_put_cases hm with hm | rfl
      · exact (List.mem_filter.mp hm).1
      · exact absurd (by rw [C5Frames.eq_of_ids_nodup hN hu htm h2.symm]; exact hP) hp
    · intro w hm
      rcases ProgressEntry.mem_put_cases hm with hm | rfl
      · exact Or.inl (List.mem_filter.mp hm).1
      · exact Or.inr hocc
  exact core_same (by same_rfl) hA

/-- `rerunStart_keeps` with the task kept exempt (its own start in progress in the fact): the start of its first stale
step, owed (`rerunTail_keeps`) or held (`rerunWait_keepsEx`), keeps the invariant with the task still exempt. -/
theorem rerunStart_keepsEx {P : List (String × Int64)} {X : Stepping} (hI : InvAt P X.s) {i : Nat}
    (hi : i < X.s.tasks.length) {t : Task} (ht : X.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) {p : Int64}
    (hpm : (stepAt t p).1.phase ≠ Merging) (hP : (t.id, t.«at») ∈ P) (why : String) :
    ProgressEntry.Keeps P { rerunStart (forgetRunningAgent X t.id) { t with «at» := p } (stepAt t p).1
      (claimOf X.s t p) why with s.tasks := X.s.tasks } := by
  have hc := (invAt_iff.mp hI).1
  have hN := hc.contract.nodup
  have htm : t ∈ X.s.tasks := ht ▸ getD_mem hi
  have huniq : ∀ u ∈ X.s.tasks, u.id = t.id → u = t := fun u hu he => C5Frames.eq_of_ids_nodup hN hu htm he
  have hF : ProgressEntry.Keeps P (forgetRunningAgent X t.id) := forgetRunningAgent_keeps (Or.inr hI) t.id
  have hKF : OffKept X (forgetRunningAgent X t.id) p := offKept_forget X t.id p
  have hgone := forgetRunningAgent_gone X t.id hc.contract.parts.2.1 hc.occupants.1
  have hmoot : ∀ Y : Stepping, ProgressEntry.Keeps P Y → Y.s.tasks = X.s.tasks →
      ProgressEntry.Keeps P (mootOwed Y (fun o => o.task == ({ t with «at» := p } : Task).id &&
        o.place == ({ t with «at» := p } : Task).«at» && o.role == (stepAt t p).1.role) Core.EntrySuperseded) := by
    intro Y hY hYt
    refine mootOwed_keeps hY _ _ ?_ ?_
    · intro o _ hm u hu hid _ _
      left
      simp only [Bool.and_eq_true, beq_iff_eq] at hm
      rw [huniq u (hYt ▸ hu) (hid.trans hm.1.1)]
      exact hP
    · intro o _ hm u hu hid _
      left
      simp only [Bool.and_eq_true, beq_iff_eq] at hm
      rw [huniq u (hYt ▸ hu) (hid.trans hm.1.1)]
      exact hP
  have hmp : ∀ o : Owed, (o.task == ({ t with «at» := p } : Task).id &&
      o.place == ({ t with «at» := p } : Task).«at» && o.role == (stepAt t p).1.role) = true → o.place = p := by
    intro o hm
    simp only [Bool.and_eq_true, beq_iff_eq] at hm
    exact hm.1.2
  unfold rerunStart
  split
  · rw [holdRerun_eq]
    have hKR1 := hKF.trans (offKept_rows (forgetRunningAgent X t.id) ({ t with «at» := p } : Task) (stepAt t p).1 p)
    have hK1 := hmoot _ (rerunRows_keeps hF ({ t with «at» := p } : Task) (stepAt t p).1) hKR1.1
    have hKS := hKR1.trans (offKept_mootOwed _ _ Core.EntrySuperseded hmp)
    rw [← hKS.1]
    exact rerunWait_keepsEx hK1 (by rw [hKS.1]; exact hi) (by rw [hKS.1]; exact ht) hw hpm hP
      (fun o ho => hgone o (by rw [mootRows_running] at ho; exact ho)) _ _ _
  · rw [enterReady_off _ _ _ _ _ _ _ _ hpm]
    have hM1 := mootAgentTask_keeps hF ({ t with «at» := p } : Task).id Core.EntrySuperseded
      (fun u hu hid _ => by rw [huniq u (hKF.1 ▸ hu) hid, hw]; decide)
      (fun u hu hid _ _ => by rw [huniq u (hKF.1 ▸ hu) hid]; exact hP)
    have hKM1 := hKF.trans (offKept_mootAgentTask _ ({ t with «at» := p } : Task).id Core.EntrySuperseded p)
    have hM1w : (mootAgentTask (forgetRunningAgent X t.id) ({ t with «at» := p } : Task).id
        Core.EntrySuperseded).s.agentWaiters = (forgetRunningAgent X t.id).s.agentWaiters.filter (·.task != t.id) := by
      rw [mootAgentTask_spec]
      try rfl
    generalize mootAgentTask (forgetRunningAgent X t.id) ({ t with «at» := p } : Task).id Core.EntrySuperseded = M1
      at hM1 hKM1 hM1w ⊢
    have hKR1 := hKM1.trans (offKept_rows M1 ({ t with «at» := p } : Task) (stepAt t p).1 p)
    have hM2 := hmoot _ (rerunRows_keeps hM1 ({ t with «at» := p } : Task) (stepAt t p).1) hKR1.1
    have hKM2 := hKR1.trans (offKept_mootOwed _ _ Core.EntrySuperseded hmp)
    have hE := rerunTail_keeps hM2 (by rw [hKM2.1]; exact htm) hrun hw hstep hP
      (fun w hw' => by rw [mootRows_waiters, hM1w] at hw'; exact none_of_filter (u := t) w hw') p (stepAt t p).1
      (claimOf X.s t p) false default why default
    have hKE := hKM2.trans (offKept_tail _ ({ t with «at» := p } : Task) (stepAt t p).1 (claimOf X.s t p) false
      default why default p)
    exact keeps_withTasks hE hKE.1

/-! ## A reset's rerun of the stale steps (`rerunAgain`) -/

/-- Whether the first of the joined reruns was delivered, read before the withdrawal (`rerunAgain`'s `delivered`). -/
def rerunDelivers (s : State) (t : Task) (stale : List Int64) : Bool :=
  match (joinReruns t stale).head? with
  | none => false
  | some first => t.reruns.contains first && rerunDelivered s t first

/-- The reset's withdrawal of the reruns' unrun starts, then the stale steps joined to the task's reruns. -/
def putJoined (st : Stepping) (ti : Nat) (stale : List Int64) : Stepping :=
  { supersedeReruns st (st.s.tasks.getD ti default) with
    s.tasks := putTask (supersedeReruns st (st.s.tasks.getD ti default)).s.tasks ti
      { st.s.tasks.getD ti default with reruns := joinReruns (st.s.tasks.getD ti default) stale } }

theorem rerunAgain_eq (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    rerunAgain st ti why stale newCommit =
      tellMerger (if (newCommit || !rerunDelivers st.s (st.s.tasks.getD ti default) stale) = true then
        oweRerun (putJoined st ti stale) ti why else putJoined st ti stale) ti := rfl

theorem oweRerun_none {X : Stepping} {ti : Nat} {t : Task} (ht : X.s.tasks.getD ti default = t)
    (hhd : t.reruns.head? = none) (why : String) : oweRerun X ti why = X := by
  unfold oweRerun
  simp only [ht, hhd]

theorem oweRerun_off {X : Stepping} {ti : Nat} {t : Task} (ht : X.s.tasks.getD ti default = t)
    (hm : standing t ≠ Merging) (why : String) : oweRerun X ti why = X := by
  unfold oweRerun
  simp only [ht]
  split
  · rfl
  · have hf : (standing t == Merging) = false := by simpa using hm
    simp [hf]

theorem oweRerun_some {X : Stepping} {ti : Nat} {t : Task} (ht : X.s.tasks.getD ti default = t) {p : Int64}
    (hhd : t.reruns.head? = some p) (hok : (stepAt t p).2 = true) (hm : standing t = Merging) (why : String) :
    oweRerun X ti why = { rerunStart (forgetRunningAgent X t.id) { t with «at» := p } (stepAt t p).1
      (claimOf X.s t p) (rerunWords t why) with s.tasks := X.s.tasks } := by
  unfold oweRerun
  simp only [ht, hhd, hok, hm, beq_self_eq_true, Bool.and_self, ↓reduceIte]

theorem grows_rerunAgain (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    ProgressEntry.Grows st (rerunAgain st ti why stale newCommit) := by
  rw [rerunAgain_eq]
  have g1 : ProgressEntry.Grows st (putJoined st ti stale) := by
    unfold putJoined
    exact grows_withTasks (grows_supersedeReruns st _) _
  refine ProgressEntry.Grows.trans ?_ (fr_tellMerger _ _).2
  split
  · exact g1.trans (grows_oweRerun _ _ _)
  · exact g1

/-- No running step names a task where `forgetRunningAgent` would find one. -/
theorem forget_none (q : Stepping) (task : String) (h : ∀ o ∈ q.s.runningAgents, o.task ≠ task) :
    forgetRunningAgent q task = q := by
  rw [forget_list]
  unfold forgetList
  split
  · rfl
  · generalize hq : taskIndex (q.s.runningAgents.map fun a => { (default : Task) with id := a.task }) task = r
    obtain ⟨i, found⟩ := r
    cases found
    · rfl
    · exfalso
      obtain ⟨-, hmem, hid⟩ := C5Frames.taskIndex_found (l := q.s.runningAgents.map
        fun a => { (default : Task) with id := a.task }) (id := task) (by rw [hq])
      rw [hq] at hmem hid
      obtain ⟨a, ha, hfa⟩ := List.mem_map.mp hmem
      rw [← hfa] at hid
      exact h a ha hid

theorem standing_reruns (t : Task) (rr : List Int64) : standing { t with reruns := rr } = standing t := by
  first
    | rfl
    | (unfold standing; rw [ProgressReport.stepAt_reruns])

/-- The places `stale` a reset names are steps of the task's line that are no merge, where its line is bounded
(`Rows.Contract`; `stale_steps`). -/
abbrev StaleOf (st : Stepping) (ti : Nat) (stale : List Int64) : Prop :=
  (st.s.tasks.getD ti default).line.length < 2 ^ 62 → StaleSteps (st.s.tasks.getD ti default) stale

/-- **Site A, open** (S3OnMain to Main, 2026-12-20, A; LEGION's yes to A2, mirrored when its Go lands: a rerun may run
while the task waits at its merge, and the loader lists its running step): a reset's rerun of a task that stands at
its merge but is not idle. The rerun's start remembers an occupant of a task waiting for its attestation, or passed,
and an occupant's task waiting for its join at its merge comes to owe reruns (`Occupants`). -/
def SiteA : Prop :=
  ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool),
    ProgressEntry.Keeps P st → ti < st.s.tasks.length → StaleOf st ti stale →
    standing (st.s.tasks.getD ti default) = Merging → ¬ Idle (st.s.tasks.getD ti default) →
    ProgressEntry.Keeps P (rerunAgain st ti why stale newCommit)

/-- **Site C, open** (S3OnMain to Main, 2026-12-20, C): the delivered branch of a reset with no new commit, at a task
idle at its merge. The copy's `rerunDelivered` reads the entries by equality, so a refused start owed above the
delivered run is withdrawn (`supersedeReruns`) and not owed again. It closes with lane B's mirror of S3's Go c4ff4dda
(`rerunDelivered` reads an owe at or after the run's entry as undelivered), the invariant clause C1 (an owe's entry is
at least every raised run of its task, place and role, `S3OnMain.InvClauses`) and the named premise C3 (a task's
reruns are in line order; pending LEGION, S3 one decider, Go test by CoreDeletions-2). -/
def SiteC : Prop :=
  ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (why : String) (stale : List Int64),
    ProgressEntry.Keeps P st → ti < st.s.tasks.length → StaleOf st ti stale →
    standing (st.s.tasks.getD ti default) = Merging → Idle (st.s.tasks.getD ti default) →
    (∃ first, (joinReruns (st.s.tasks.getD ti default) stale).head? = some first ∧
      first ∈ (st.s.tasks.getD ti default).reruns ∧
      rerunDelivered st.s (st.s.tasks.getD ti default) first = true) →
    ProgressEntry.Keeps P (rerunAgain st ti why stale false)

/-- **Site E, open** (S3OnMain.RoundEvent to S3OnMain, 2026-12-21): a reset's rerun of a task off its merge whose reruns
hold its own place. `supersedeReruns` spares the held start at the task's own place but not the start owed there, so a
task idle at that place that carries only that owed start (`IdleCarried`) loses it. The copy's `resetApproval` runs
`rerunAgain` off the merge; S3's Go 095e77b9 runs it only at the merge (`S3OnMain.MirrorReset` mirrors that guard), and
the invariant clause "a task with reruns stands at its merge" (`S3OnMain.InvClauses`) leaves no such task. -/
def SiteE : Prop :=
  ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool),
    ProgressEntry.Keeps P st → ti < st.s.tasks.length →
    standing (st.s.tasks.getD ti default) ≠ Merging →
    (st.s.tasks.getD ti default).«at» ∈ (st.s.tasks.getD ti default).reruns →
    ProgressEntry.Keeps P (rerunAgain st ti why stale newCommit)

/-- **Site B, open, the return** (S3OnMain to Main, 2026-12-20, B; LEGION's yes to B2, mirrored when its Go lands:
`returnWork` sets a passed task running): a request for changes at the merge returns a passed task, which `returnWork`
leaves passed at its return place (`Ledger`'s `Always`). -/
def SiteBReturn : Prop :=
  ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (c : Handoff) (reason : String) (n : Notice)
    (w : StepRecord), ProgressEntry.Keeps P st → ti < st.s.tasks.length →
    (st.s.tasks.getD ti default).state = TaskPassed → standing (st.s.tasks.getD ti default) = Merging →
    ProgressEntry.Keeps P (returnWork (clearReruns st ti) ti 0 c reason n w)

/-- **Site B, open, the round** (as `SiteBReturn`): the round of a passed task off main settles (`roundStands` reads
`standing`, which counts a passed task), and its moves and returns read a running task. -/
def SiteBSettle : Prop :=
  ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (row : Row) (by_ : String) (at' : Core.Time)
    (c : Handoff) (n : Notice) (w : StepRecord), ProgressEntry.Keeps P st → ti < st.s.tasks.length →
    (st.s.tasks.getD ti default).state = TaskPassed → roundStands (st.s.tasks.getD ti default) = true →
    ProgressEntry.Keeps P (settleRound st ti row by_ at' c n w)

/-- The pass of a rerun (`ProgressReport.settleRound_keeps`'s and `ProgressReport.reportKeeps`' `hPass`, word for word),
pending S3's Go 1d26d7c0 mirror. Reducible, so that a hypothesis of it instantiates as theirs does. -/
abbrev PassKeeps : Prop :=
  ∀ {P : List (String × Int64)} {st : Stepping} {ti : Nat}, ProgressEntry.Keeps P st →
    ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    standing (st.s.tasks.getD ti default) = Merging →
    ∀ place w, ProgressEntry.Keeps P (rerunPassed st ti place w)

/-- The joined reruns `J` written to a task `T` idle at its merge, its running agent forgotten and the first of them
started (`oweRerun`): the start's owe or held start carries `T` (`rerunStart_keeps`), or `T`'s own start is in
progress and it stays exempt (`rerunStart_keepsEx`). The forget comes first, so no occupant names `T` while its reruns
are written (`putReruns_keeps`). -/
theorem putStart_keeps {P : List (String × Int64)} {X : Stepping} {T : Task}
    (hK : ProgressEntry.Keeps ((T.id, T.«at») :: P) X) {ti : Nat} (hi : ti < X.s.tasks.length)
    (ht : X.s.tasks.getD ti default = T) (hrun : T.state = TaskRunning) (hw : T.wait = "")
    (hok : (stepAt T T.«at»).2 = true) (hph : phaseAt T = Merging) (hm : standing T = Merging)
    {J : List Int64} (hJ : StaleSteps T J) {first : Int64} (hh : J.head? = some first)
    (hic : (T.id, T.«at») ∉ P → IdleCarried X.s T) (why : String) :
    ProgressEntry.Keeps P (oweRerun { X with s.tasks := putTask X.s.tasks ti { T with reruns := J } } ti why) := by
  have hfirst : first ∈ J := List.mem_of_mem_head? hh
  have hps : (stepAt T first).2 = true := (hJ first hfirst).1
  have hpm : (stepAt T first).1.phase ≠ Merging := (hJ first hfirst).2
  have ht2 : ({ X with s.tasks := putTask X.s.tasks ti { T with reruns := J } } : Stepping).s.tasks.getD ti default =
      { T with reruns := J } := ProgressEntry.getD_putTask_self hi _
  rw [oweRerun_some ht2 hh hps hm why, forget_withTasks]
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq X ({ T with reruns := J } : Task).id
  rw [hra]
  rcases hK with hb | hI
  · exact Or.inl (hb.grows ((ProgressEntry.grows_of_eq rfl rfl).trans
      (grows_withTasks (grows_rerunStart _ _ _ _ _) _)))
  have hc := (invAt_iff.mp hI).1
  have hgone : ∀ o ∈ ra, o.task ≠ ({ T with reruns := J } : Task).id := by
    have := forgetRunningAgent_gone X ({ T with reruns := J } : Task).id hc.contract.parts.2.1 hc.occupants.1
    rw [hra] at this
    exact this
  have K1f : ProgressEntry.Keeps ((T.id, T.«at») :: P) { X with s.runningAgents := ra } := by
    rw [← hra]; exact forgetRunningAgent_keeps (Or.inr hI) _
  have K2 := putReruns_keeps K1f hi ht J List.mem_cons_self hJ (Or.inr (Or.inr hgone))
  rcases K2 with hb2 | hI2
  · exact Or.inl (hb2.grows (grows_withTasks (grows_rerunStart _ _ _ _ _) _))
  have hiY : ti < (putTask X.s.tasks ti { T with reruns := J }).length := by simpa [putTask] using hi
  have htY : (putTask X.s.tasks ti { T with reruns := J }).getD ti default = { T with reruns := J } :=
    ProgressEntry.getD_putTask_self hi _
  have hgone' : ∀ o ∈ ({ { X with s.runningAgents := ra } with
      s.tasks := putTask X.s.tasks ti { T with reruns := J } } : Stepping).s.runningAgents,
      o.task ≠ ({ T with reruns := J } : Task).id := hgone
  by_cases hnp : (T.id, T.«at») ∈ P
  · have K3 := rerunStart_keepsEx (X := { { X with s.runningAgents := ra } with
        s.tasks := putTask X.s.tasks ti { T with reruns := J } }) hI2 hiY htY hrun hw hok (p := first) hpm
      List.mem_cons_self (rerunWords { T with reruns := J } why)
    rw [forget_none _ _ hgone'] at K3
    exact K3.mono fun x hx => by
      rcases List.mem_cons.mp hx with rfl | hx
      · exact hnp
      · exact hx
  · have K3 := rerunStart_keeps (Q := P) (X := { { X with s.runningAgents := ra } with
        s.tasks := putTask X.s.tasks ti { T with reruns := J } }) hI2 hiY htY hrun hw hok hph hh hps hpm
      List.mem_cons_self (hic hnp) (fun x hx hne => by
        rcases List.mem_cons.mp hx with rfl | hx
        · exact (hne rfl).elim
        · exact hx) (rerunWords { T with reruns := J } why)
    rw [forget_none _ _ hgone'] at K3
    exact K3

/-- **A reset's rerun keeps the invariant** (`rerunAgain`), but at the open sites A and C and at a task off its merge
whose reruns hold its own place (`hE`). The task is written exempt at its place: the withdrawal of its reruns' unrun
starts (`supersede_keeps`, none at its own place) and the joined reruns (`putReruns_keeps`, steps of its line that are
no merge: its old reruns and the stale places, `stale_steps`). Off its merge nothing starts and the task carries what
it did (its owed start at its place, its held start and its open run stay). Idle at its merge, the first joined rerun
is started (`putStart_keeps`); with none joined, its merge clause stands without reruns, which it had none of. -/
theorem rerunAgain_keeps_of (hA : SiteA) (hC : SiteC) {P : List (String × Int64)} {st : Stepping}
    (h : ProgressEntry.Keeps P st) {ti : Nat} (hi : ti < st.s.tasks.length) (why : String) {stale : List Int64}
    (hstale : StaleOf st ti stale) (newCommit : Bool)
    (hE : standing (st.s.tasks.getD ti default) ≠ Merging →
      (st.s.tasks.getD ti default).«at» ∈ (st.s.tasks.getD ti default).reruns →
      ProgressEntry.Keeps P (rerunAgain st ti why stale newCommit)) :
    ProgressEntry.Keeps P (rerunAgain st ti why stale newCommit) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_rerunAgain st ti why stale newCommit))
  have h : ProgressEntry.Keeps P st := Or.inr hI
  have hc := (invAt_iff.mp hI).1
  have hN := hc.contract.nodup
  have hS := hstale (hc.contract.parts.1.1.2.2 _ (getD_mem hi))
  obtain ⟨T, hTdef⟩ : ∃ T, st.s.tasks.getD ti default = T := ⟨_, rfl⟩
  have hTm : T ∈ st.s.tasks := hTdef ▸ getD_mem hi
  rw [hTdef] at hS hE
  have hJ : StaleSteps T (joinReruns T stale) := fun p hp =>
    (joined_mem hp).elim (hc.contract.rerunPlaces T hTm p) (hS p)
  obtain ⟨f1, f2, f3, f4, f5, f6, f7, f8, fown, fwait⟩ := supersede_fields st T
  have hi1 : ti < (supersedeReruns st T).s.tasks.length := by rw [f1]; exact hi
  have ht1 : (supersedeReruns st T).s.tasks.getD ti default = T := by rw [f1]; exact hTdef
  have hX2 : putJoined st ti stale = { supersedeReruns st T with
      s.tasks := putTask (supersedeReruns st T).s.tasks ti { T with reruns := joinReruns T stale } } := by
    unfold putJoined; rw [hTdef]
  have ht2 : (putJoined st ti stale).s.tasks.getD ti default = { T with reruns := joinReruns T stale } := by
    rw [hX2]; exact ProgressEntry.getD_putTask_self hi1 _
  have hT2m : { T with reruns := joinReruns T stale } ∈
      (putTask (supersedeReruns st T).s.tasks ti { T with reruns := joinReruns T stale }) :=
    ProgressEntry.putTask_mem hi1 _
  have hPQ : ∀ x ∈ (T.id, T.«at») :: P, x.1 ≠ T.id → x ∈ P := fun x hx hne => by
    rcases List.mem_cons.mp hx with rfl | hx
    · exact absurd rfl hne
    · exact hx
  have hP1 : ProgressEntry.Keeps ((T.id, T.«at») :: P) st := h.mono fun x hx => List.mem_cons_of_mem _ hx
  -- the task's idle history, where its start is not in progress, through the withdrawal
  have hidle : (T.id, T.«at») ∉ P → Idle T → T.«at» ∉ T.reruns → ∀ Y : Stepping,
      Y.s.owed = (supersedeReruns st T).s.owed → Y.s.openRuns = st.s.openRuns →
      Y.s.generation = st.s.generation → Y.s.closeHeld = st.s.closeHeld → IdleCarried Y.s T := by
    intro hnp hid hat Y ho hr hg hch
    have hic := (Ledger.carried hc.ledger T hTm hnp).2.2.2.2.2.2.2.1 hid
    refine idleCarried_of hic rfl hch (fun hso => Or.inl (startOwed_of hso rfl fun o hm _ h2 => ?_))
      (fun hr' => Or.inr (Or.inl (openRunAt_of hr' rfl hr hg)))
    rw [ho]
    exact fown o hm fun _ => h2 ▸ hat
  by_cases hm : standing T = Merging
  · by_cases hid : Idle T
    · by_cases hdel : newCommit = false ∧ ∃ first, (joinReruns T stale).head? = some first ∧ first ∈ T.reruns ∧
          rerunDelivered st.s T first = true
      · obtain ⟨rfl, hd⟩ := hdel
        exact hC P st ti why stale h hi hstale (by rw [hTdef]; exact hm) (by rw [hTdef]; exact hid)
          (by rw [hTdef]; exact hd)
      have hrun : T.state = TaskRunning := hid.1
      have hw : T.wait = "" := hid.2
      have hok : (stepAt T T.«at»).2 = true :=
        (standing_running hm (by decide) (by decide) (by decide) (by decide) (by decide)).2
      have hph : phaseAt T = Merging := by unfold phaseAt; rw [← rerun_standing hrun hok]; exact hm
      have hat : T.«at» ∉ T.reruns := fun hm' => (hc.contract.rerunPlaces T hTm _ hm').2 hph
      have hcond : (newCommit || !rerunDelivers st.s T stale) = true := by
        cases hn : newCommit
        · have hd : rerunDelivers st.s T stale = false := by
            unfold rerunDelivers
            cases hh : (joinReruns T stale).head? with
            | none => rfl
            | some first =>
              dsimp only
              cases hc2 : (T.reruns.contains first && rerunDelivered st.s T first)
              · rfl
              · exfalso
                rw [Bool.and_eq_true] at hc2
                exact hdel ⟨hn, first, hh, by simpa using hc2.1, hc2.2⟩
          simp [hd]
        · rfl
      rw [rerunAgain_eq, hTdef, if_pos hcond]
      refine tellMerger_keeps ?_ ti
      have K1 := supersede_keeps hP1 hTm List.mem_cons_self hat
      cases hh : (joinReruns T stale).head? with
      | none =>
        have hJ0 : joinReruns T stale = [] := List.head?_eq_none_iff.mp hh
        rw [oweRerun_none ht2 hh, hX2]
        have K2 := putReruns_keeps K1 hi1 ht1 (joinReruns T stale) List.mem_cons_self hJ (Or.inr (Or.inl hJ0))
        refine K2.dischargeOr hT2m (fun _ => ?_) hPQ
        by_cases hnp : (T.id, T.«at») ∈ P
        · exact Or.inl hnp
        · right
          have hR0 : T.reruns = [] := by
            cases hR : T.reruns with
            | nil => rfl
            | cons q rest =>
              have hq : q ∈ T.reruns := by rw [hR]; exact List.mem_cons_self
              have := reruns_joined (stale := stale) hq (hc.contract.rerunPlaces T hTm q hq).1
              rw [hJ0] at this
              exact absurd this List.not_mem_nil
          refine carried_idle hrun hw hok (fun hpm hpm2 => ?_) (hidle hnp hid hat _ rfl f2 f3 f4) fun p hra => ?_
          · rcases (Ledger.carried hc.ledger T hTm hnp).2.2.2.2.2.2.1 hid hpm hpm2 with h1 | h1 | h1
            · exact Or.inl h1
            · exact Or.inr (Or.inl (f4.trans h1))
            · exact absurd hR0 h1
          · exact absurd hra (noRerun (t := { T with reruns := joinReruns T stale }) (Or.inr hJ0))
      | some first =>
        rw [hX2]
        exact putStart_keeps K1 hi1 ht1 hrun hw hok hph hm hJ hh
          (fun hnp => hidle hnp hid hat (supersedeReruns st T) rfl f2 f3 f4) why
    · exact hA P st ti why stale newCommit h hi hstale (by rw [hTdef]; exact hm) (by rw [hTdef]; exact hid)
  · by_cases hat : T.«at» ∈ T.reruns
    · exact hE hm hat
    have K1 := supersede_keeps hP1 hTm List.mem_cons_self hat
    have hocc : phaseAt T ≠ Merging ∨ joinReruns T stale = [] ∨
        ∀ o ∈ (supersedeReruns st T).s.runningAgents, o.task ≠ T.id := by
      by_cases hrun : T.state = TaskRunning
      · exact Or.inl (phaseAt_off hrun hm)
      · right; right
        intro o ho hot
        rw [f6] at ho
        obtain ⟨u, hu, huid, hcase⟩ := hc.occupants.2 o ho
        have hu' : u = T := C5Frames.eq_of_ids_nodup hN hu hTm (huid.trans hot)
        rw [hu'] at hcase
        rcases hcase with ⟨hidl, -⟩ | ⟨hs, -⟩
        · exact hrun hidl.1
        · exact hrun hs
    have K2 := putReruns_keeps K1 hi1 ht1 (joinReruns T stale) List.mem_cons_self hJ hocc
    rw [rerunAgain_eq, hTdef]
    have hX2' : ∀ c : Bool, (if c = true then oweRerun (putJoined st ti stale) ti why else putJoined st ti stale) =
        putJoined st ti stale := by
      intro c
      split
      · exact oweRerun_off ht2 hm why
      · rfl
    rw [hX2', hX2]
    refine tellMerger_keeps (K2.dischargeOr hT2m (fun _ => ?_) hPQ) ti
    by_cases hnp : (T.id, T.«at») ∈ P
    · exact Or.inl hnp
    right
    obtain ⟨c1, c2, c3, c4, c5, c6, -, -, c9, -⟩ := Ledger.carried hc.ledger T hTm hnp
    have hoff : Idle T → phaseAt T ≠ Merging := fun hidl => phaseAt_off hidl.1 hm
    refine ⟨c1, c2, c3, fun hx => ?_, c5, c6, fun hidl hpm _ => absurd hpm (hoff hidl),
      fun hidl => hidle hnp hidl hat { supersedeReruns st T with
        s.tasks := putTask (supersedeReruns st T).s.tasks ti { T with reruns := joinReruns T stale } } rfl f2 f3 f4,
      fun hr hwa => ?_, fun p hra => absurd hra.2.1 (hoff hra.1)⟩
    · show (supersedeReruns st T).s.attests = true
      rw [f8]; exact c4 hx
    · obtain ⟨w, hw, h1, h2, h3, h4, h5, h6⟩ := heldStart_iff.mp (c9 hr hwa)
      have hti : (taskIndex st.s.tasks w.task).1 = ti := by
        rw [h1, ← hTdef, C5Frames.taskIndex_nodup hN hi]
      have hv : invalidAgentWait { (supersedeReruns st T).s with
          tasks := putTask (supersedeReruns st T).s.tasks ti { T with reruns := joinReruns T stale } } w =
          invalidAgentWait st.s w :=
        ProgressReport.invalidAgentWait_reruns (a := st.s) (b := { (supersedeReruns st T).s with
            tasks := putTask (supersedeReruns st T).s.tasks ti { T with reruns := joinReruns T stale } }) f3 f5
          (by
            show (putTask (supersedeReruns st T).s.tasks ti { T with reruns := joinReruns T stale }).map (·.id) =
              st.s.tasks.map (·.id)
            rw [f1]
            exact map_id_set' (by rw [hTdef]))
          w (joinReruns T stale)
          (by
            rw [hti, hTdef]
            exact ProgressEntry.getD_putTask_self hi1 _)
          (by rw [hti, hTdef]; exact hwa) (by rw [hti, hTdef]; exact h2.symm)
      exact heldStart_iff.mpr ⟨w, fwait w hw fun _ _ => h2, h1, h2, h3.trans f3.symm, h4, hv.trans h5, h6⟩

/-- A reset's rerun at a task that stands at its merge keeps the invariant, but at the open sites A and C. -/
theorem rerunAgain_keeps (hA : SiteA) (hC : SiteC) {P : List (String × Int64)} {st : Stepping}
    (h : ProgressEntry.Keeps P st) {ti : Nat} (hi : ti < st.s.tasks.length) (why : String) {stale : List Int64}
    (hstale : StaleOf st ti stale) (hm : standing (st.s.tasks.getD ti default) = Merging) (newCommit : Bool) :
    ProgressEntry.Keeps P (rerunAgain st ti why stale newCommit) :=
  rerunAgain_keeps_of hA hC h hi why hstale newCommit fun hm' => absurd hm hm'

/-- A reset's rerun anywhere keeps the invariant, but at the open sites A, C and E (`resetApproval` of the copy runs it
off the merge; see `SiteE`). -/
theorem rerunAgainAny_keeps (hA : SiteA) (hC : SiteC) (hE : SiteE) {P : List (String × Int64)} {st : Stepping}
    (h : ProgressEntry.Keeps P st) {ti : Nat} (hi : ti < st.s.tasks.length) (why : String) {stale : List Int64}
    (hstale : StaleOf st ti stale) (newCommit : Bool) :
    ProgressEntry.Keeps P (rerunAgain st ti why stale newCommit) :=
  rerunAgain_keeps_of hA hC h hi why hstale newCommit fun hm hat => hE P st ti why stale newCommit h hi hm hat

/-! ## The reset of the approval and the reset event -/

/-- The approval reset: its answer and why it reset, which the invariant does not read. -/
theorem fr_resetWhy (st : Stepping) (why : String) :
    ProgressEntry.Fr st { st with s.pullRequest.approval.yes := false, s.pullRequest.resetWhy := why } :=
  ⟨by same_rfl, ProgressEntry.grows_of_eq rfl rfl⟩

theorem keeps_ite {P : List (String × Int64)} {c : Prop} [Decidable c] {a b : Stepping}
    (ha : c → ProgressEntry.Keeps P a) (hb : ¬ c → ProgressEntry.Keeps P b) :
    ProgressEntry.Keeps P (if c then a else b) := by
  split
  · exact ha ‹c›
  · exact hb ‹¬ c›

theorem keeps_iteId {P : List (String × Int64)} {c : Prop} [Decidable c] {a b : Id Stepping}
    (ha : c → ProgressEntry.Keeps P a) (hb : ¬ c → ProgressEntry.Keeps P b) :
    ProgressEntry.Keeps P (@ite (Id Stepping) c _ a b) :=
  keeps_ite ha hb

/-- **The approval's reset keeps the invariant** (`resetApproval`), but at the open sites: the approval reads no and
why it reset is written (`fr_resetWhy`), and the stale steps run again (`rerunAgainAny_keeps`; at the merge alone once
S3's Go 095e77b9 guard is mirrored, `rerunAgain_keeps`). -/
theorem resetApproval_keeps (hA : SiteA) (hC : SiteC) (hE : SiteE) {P : List (String × Int64)} {st : Stepping}
    (h : ProgressEntry.Keeps P st) {ti : Nat} (hi : ti < st.s.tasks.length) (why : String) {stale : List Int64}
    (hstale : StaleOf st ti stale) (newCommit : Bool) :
    ProgressEntry.Keeps P (resetApproval st ti why stale newCommit) := by
  have hR : ∀ X : Stepping, ProgressEntry.Fr st X → X.s.tasks = st.s.tasks →
      ProgressEntry.Keeps P (rerunAgain X ti why stale newCommit) := by
    intro X f hX
    have hiX : ti < X.s.tasks.length := by rw [hX]; exact hi
    have hsX : StaleOf X ti stale := by unfold StaleOf; rw [hX]; exact hstale
    exact rerunAgainAny_keeps hA hC hE (h.fr f) hiX why hsX newCommit
  unfold resetApproval
  dsimp only
  repeat' (first | with_reducible apply keeps_ite | intro _)
  all_goals first
    | (with_reducible exact h)
    | (with_reducible show ProgressEntry.Keeps P (rerunAgain _ _ _ _ _)
       exact hR _ (fr_resetWhy _ _) rfl)
    | exact h.fr (fr_resetWhy _ _)

/-- **A reset event keeps the invariant** (`resetOn`), but at the open sites: the approval's reset
(`resetApproval_keeps`), or a new commit's rerun at the merge where the approval reads no (`rerunAgain_keeps`), or
nothing. The places a reset makes stale are steps of the task's line that are no merge (`stale_steps`). -/
theorem resetOn_keeps (hA : SiteA) (hC : SiteC) (hE : SiteE) {P : List (String × Int64)} {st : Stepping}
    (h : ProgressEntry.Keeps P st) {ti : Nat} (hi : ti < st.s.tasks.length) (x : OwnEvent) :
    ProgressEntry.Keeps P (resetOn st ti x) := by
  unfold resetOn
  split
  · dsimp only
    split
    · exact resetApproval_keeps hA hC hE h hi _ (fun hb => stale_steps hb _) _
    · split
      · rename_i hcond
        simp only [Bool.and_eq_true, beq_iff_eq] at hcond
        exact rerunAgain_keeps hA hC h hi _ (fun hb => stale_steps hb _) hcond.2 _
      · exact h
  · exact h

/-! ## The change of a pull request and the review event -/

/-- The task's own pull request as a change leaves it: the event's, with the fields the core alone writes kept. -/
theorem fr_ownChange (st : Stepping) (pr : PullRequest) (hs : pr.state = st.s.pullRequest.state)
    (hb : pr.mergedIntoIssueBase = st.s.pullRequest.mergedIntoIssueBase) :
    ProgressEntry.Fr st { st with s.pullRequest := { pr with approval := st.s.pullRequest.approval,
      resetWhy := st.s.pullRequest.resetWhy, mergerTold := st.s.pullRequest.mergerTold,
      seenAt := st.s.pullRequest.seenAt, seenId := st.s.pullRequest.seenId } } :=
  ⟨⟨rfl, rfl, rfl, rfl, hs, hb, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩,
    ProgressEntry.grows_of_eq rfl rfl⟩

/-- **A change of a pull request keeps the invariant** (`changeOn`): the task's own takes the place of the state's, its
state and merge base the event's, which the fact's write left as the state holds them (`EventOK`); its approval resets
(`resetOn_keeps`) and the merger is told; a linked one is written among the linked pull requests. -/
theorem changeOn_keeps (hA : SiteA) (hC : SiteC) (hE : SiteE) {P : List (String × Int64)} {st : Stepping}
    (h : ProgressEntry.Keeps P st) {ti : Nat} (hi : ti < st.s.tasks.length) (p : PullRequestEvent)
    (hpr : st.s.ownsPullRequest p.pullRequest = true → p.pullRequest.state = st.s.pullRequest.state ∧
      p.pullRequest.mergedIntoIssueBase = st.s.pullRequest.mergedIntoIssueBase) :
    ProgressEntry.Keeps P (changeOn st ti p) := by
  unfold changeOn
  dsimp only [Id.run, pure, bind]
  split
  · rename_i hown
    exact tellMerger_keeps (resetOn_keeps hA hC hE
      (h.fr (fr_ownChange st p.pullRequest (hpr hown).1 (hpr hown).2)) hi _) ti
  · repeat' (first | with_reducible apply keeps_iteId | with_reducible apply keeps_ite | intro _ | split)
    all_goals try (first
      | (with_reducible exact h)
      | exact h.fr (ProgressEntry.fr_linked _ _))

/-- **A review event keeps the invariant** (`reviewOn`), but at the open sites: a dismissal takes back decisions (rows
and linked pull requests) and resets the approval (`resetOn_keeps`); a review consumed or refused writes the pull
request's consumed marks, a row or a linked pull request; a request for changes after the round resets the approval
before the merge, tells the reviewer on work on main (`tellRejection`), or leaves the merge's reruns and returns the
task (`ProgressReport.keeps_rerunReturn`; a passed task, `SiteBReturn`); a decision is written (`decideEach`) and the
approval set or reset (`startApproval`). Each choice is split first (`keeps_ite`, as `StartAgentRelease.reviewOn_keeps`
splits them for `AgentInv`); each leaf is the input, a frame of it (`round_fr`), or one of those writes on a frame. -/
theorem reviewOn_keeps (hA : SiteA) (hC : SiteC) (hE : SiteE) (hBr : SiteBReturn) {P : List (String × Int64)}
    {st : Stepping} (h : ProgressEntry.Keeps P st) {ti : Nat} (hi : ti < st.s.tasks.length) (rv : Review) :
    ProgressEntry.Keeps P (reviewOn st ti rv) := by
  have hR : ∀ X : Stepping, ProgressEntry.Fr st X → ∀ x, ProgressEntry.Keeps P (resetOn X ti x) := fun X f x =>
    resetOn_keeps hA hC hE (h.fr f) (by rw [length_of_view f.1.tasks]; exact hi) x
  have hRet : ∀ X : Stepping, ProgressEntry.Fr st X →
      ¬ (standing (st.s.tasks.getD ti default) != Merging) = true →
      ∀ c reason n w, ProgressEntry.Keeps P (returnWork (clearReruns X ti) ti 0 c reason n w) := by
    intro X f hn c reason n w
    have hm : standing (st.s.tasks.getD ti default) = Merging := by simpa [bne_iff_ne] using hn
    obtain ⟨hrp, hok⟩ := standing_running hm (by decide) (by decide) (by decide) (by decide) (by decide)
    obtain ⟨-, hl, -, hat, hst, -⟩ := view_eq (view_getD f.1.tasks ti)
    have hiX : ti < X.s.tasks.length := by rw [length_of_view f.1.tasks]; exact hi
    have hstand : standing (X.s.tasks.getD ti default) = Merging := by
      rw [← hm]; unfold standing; rw [hst, hat, Rows.stepAt_congr hl]
    rcases hrp with hrun | hpass
    · obtain ⟨m1, m2, m3, -⟩ := ProgressReport.fr_moves f hi hrun hok
      exact ProgressReport.keeps_rerunReturn (h.fr f) m1 ⟨m2, m3⟩ (fun h0 => absurd h0 (by decide)) c reason n w
    · exact hBr P X ti c reason n w (h.fr f) hiX (by rw [hst]; exact hpass) hstand
  unfold reviewOn
  dsimp only [Id.run, pure, bind]
  repeat' (first | with_reducible apply keeps_iteId | with_reducible apply keeps_ite | intro _)
  all_goals try (first
    | (with_reducible exact h)
    | (with_reducible show ProgressEntry.Keeps P (resetOn _ _ _)
       refine hR _ ?_ _
       round_fr)
    | (with_reducible show ProgressEntry.Keeps P (tellRejection _ _ _ _)
       refine h.fr ((ProgressEntry.Fr.trans ?_ (fr_startApproval _ _ _)).trans
         (ProgressReport.fr_tellRejection _ _ _ _))
       round_fr)
    | (with_reducible show ProgressEntry.Keeps P (returnWork _ _ _ _ _ _ _)
       refine hRet _ (ProgressEntry.Fr.trans ?_ (fr_startApproval _ _ _)) ‹_› _ _ _ _
       round_fr)
    | (with_reducible show ProgressEntry.Keeps P (startApproval _ _ _)
       refine h.fr ((ProgressEntry.Fr.trans ?_ (fr_decideEach _ _ _ _ _ _ _ _)).trans (fr_startApproval _ _ _))
       round_fr)
    | (with_reducible show ProgressEntry.Keeps P (decideEach _ _ _ _ _ _ _ _)
       refine h.fr (ProgressEntry.Fr.trans ?_ (fr_decideEach _ _ _ _ _ _ _ _))
       round_fr)
    | (refine h.fr ?_
       round_fr))

/-! ## The round after the event -/

theorem roundStands_standing {t : Task} (h : roundStands t = true) :
    standing t = Reviewing ∨ standing t = Merging := by
  unfold roundStands reviewRerun at h
  simp only [Bool.or_eq_true, beq_iff_eq, Bool.and_eq_true] at h
  rcases h with h | ⟨h, -⟩
  · exact Or.inl h
  · exact Or.inr h

/-- **The round after the event keeps the invariant** (`roundAfter`), given the pass of a rerun (`PassKeeps`) and but at
the open site of a passed task (`SiteBSettle`): where the round stands, a deferred technical read ended (a row), the
round settles (`ProgressReport.settleRound_keeps`: the task runs at its review step or at its merge's review rerun);
then the end of the round obligation (`endRound`) or the round's wait on GitHub (`waitOnGitHub`). -/
theorem roundAfter_keeps (hPass : PassKeeps) (hBs : SiteBSettle) {P : List (String × Int64)} {st : Stepping}
    (h : ProgressEntry.Keeps P st) {ti : Nat} (hi : ti < st.s.tasks.length) (by_ : String) :
    ProgressEntry.Keeps P (roundAfter st ti by_) := by
  have hT : ∀ y : Stepping, ProgressEntry.Keeps P y →
      ProgressEntry.Keeps P (if (by_ == CauseMergeState) = true then endRound y ti else waitOnGitHub y ti) := by
    intro y hy
    split
    · exact hy.fr (ProgressReport.fr_endRound _ _)
    · exact ProgressReport.keeps_waitOnGitHub hy _
  have hS : ∀ Y : Stepping, ProgressEntry.Fr st Y → Y.s.tasks = st.s.tasks →
      roundStands (st.s.tasks.getD ti default) = true →
      ∀ row b a c n w, ProgressEntry.Keeps P (settleRound Y ti row b a c n w) := by
    intro Y f hYt hrs row b a c n w
    have hro : ((st.s.tasks.getD ti default).state = TaskRunning ∨
        (st.s.tasks.getD ti default).state = TaskPassed) ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true := by
      rcases roundStands_standing hrs with hm | hm
      · exact standing_running hm (by decide) (by decide) (by decide) (by decide) (by decide)
      · exact standing_running hm (by decide) (by decide) (by decide) (by decide) (by decide)
    have hiY : ti < Y.s.tasks.length := by rw [hYt]; exact hi
    rcases hro.1 with hrun | hpass
    · exact ProgressReport.settleRound_keeps hPass (h.fr f) hiY (by rw [hYt]; exact hrun)
        (by rw [hYt]; exact hro.2) row b a c n w
    · exact hBs P Y ti row b a c n w (h.fr f) hiY (by rw [hYt]; exact hpass) (by rw [hYt]; exact hrs)
  unfold roundAfter
  dsimp only [Id.run]
  split
  · rename_i hrs
    have hrs' : roundStands (st.s.tasks.getD ti default) = true := ((Bool.and_eq_true _ _).mp hrs).1
    split
    · exact hT _ (hS _ (ProgressEntry.fr_rows _ _) rfl hrs' _ _ _ _ _ _)
    · exact hT _ (hS _ (ProgressEntry.Fr.refl _) rfl hrs' _ _ _ _ _ _)
  · exact hT _ h

/-! ## The widened event -/

/-- The move on of a task that stands implementing keeps the invariant (`ProgressEntry.moveOn_keeps`): it runs at a
step, or it passed at its line's end (`Ledger`). -/
theorem moveOn_implementing_keeps : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (c : Handoff)
    (n : Notice) (w : StepRecord), ProgressEntry.Keeps P st → ti < st.s.tasks.length →
    standing (st.s.tasks.getD ti default) = Implementing → ProgressEntry.Keeps P (moveOn st ti c n w) := by
  intro P st ti c n w hK hlt hst
  rcases hK with hb | hi
  · exact Or.inl (hb.grows (ProgressEntry.grows_moveOn st ti c n w))
  · obtain ⟨hs, hok⟩ := ProgressEvents.standing_implementing hst
    refine moveOn_keeps (ProgressEntry.Keeps.start hi) hlt ?_ (fun x hx _ => hx) c n w
    rcases hs with hs | hs
    · exact Or.inl ⟨hs, hok⟩
    · exact Or.inr ⟨hs, (hi.2.2.1 _ (getD_mem hlt)).1 hs⟩

/-- **S3's widened pull request event keeps the invariant within a fact** (`roundEvent`), given the pass of a rerun
(`PassKeeps`) and but at the open sites A, B, C and E: the implementing gate's own event at implementing
(`ProgressEvents.pullRequestEvent_keeps_of`); else the review (`reviewOn_keeps`) or the change (`changeOn_keeps`;
the event carries the pull request the fact's write left, `EventOK`), then the round after it (`roundAfter_keeps`),
which a passed task on main skips (as `StartAgentRelease.roundEvent_keeps` splits it). -/
theorem roundEvent_keeps (hA : SiteA) (hC : SiteC) (hE : SiteE) (hBr : SiteBReturn) (hBs : SiteBSettle)
    (hPass : PassKeeps) {P : List (String × Int64)} {s : State} {at_ : Core.Time} {p : PullRequestEvent}
    (h : InvAt P s)
    (hpr : s.ownsPullRequest p.pullRequest = true → p.pullRequest.state = s.pullRequest.state ∧
      p.pullRequest.mergedIntoIssueBase = s.pullRequest.mergedIntoIssueBase) :
    ∃ st : Stepping, roundEvent s at_ p = (st.s, st.effects) ∧ ProgressEntry.Keeps P st := by
  -- the predicate the event's answer meets, held opaque so that `split` does not reach under its binder
  obtain ⟨Q, hQ⟩ : ∃ Q : State × List Effect → Prop,
      ∀ R, Q R ↔ ∃ st : Stepping, R = (st.s, st.effects) ∧ ProgressEntry.Keeps P st := ⟨_, fun _ => Iff.rfl⟩
  have hK : ∀ st : Stepping, ProgressEntry.Keeps P st → Q (st.s, st.effects) :=
    fun st hst => (hQ _).mpr ⟨st, rfl, hst⟩
  suffices H : Q (roundEvent s at_ p) from (hQ _).mp H
  have h0 : ProgressEntry.Keeps P { s, effects := [], «at» := at_ } := ProgressEntry.Keeps.start h
  unfold roundEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, Id.run_pure, Id.run_bind]
  split
  · exact hK _ h0
  rename_i hfound
  have hf : (taskIndex s.tasks p.task).2 = true := by
    cases hb : (taskIndex s.tasks p.task).2
    · rw [hb] at hfound
      exact (hfound rfl).elim
    · rfl
  have hti : (taskIndex s.tasks p.task).1 < s.tasks.length := (C5Frames.taskIndex_found hf).1
  have hE' : ∀ Y : Stepping, ProgressEntry.Keeps P Y → Y.s.tasks.map (·.id) = s.tasks.map (·.id) →
      ∀ (by_ : String) (c : Prop) [Decidable c],
        ProgressEntry.Keeps P (if c then Y else roundAfter Y (taskIndex s.tasks p.task).1 by_) := by
    intro Y hY hids by_ c _
    split
    · exact hY
    · have hlen := congrArg List.length hids
      simp only [List.length_map] at hlen
      exact roundAfter_keeps hPass hBs hY (by rw [hlen]; exact hti) by_
  split
  · exact (hQ _).mpr (ProgressEvents.pullRequestEvent_keeps_of moveOn_implementing_keeps h hpr)
  · refine hK _ (hE' _ ?_ ?_ _ _)
    · split
      · exact reviewOn_keeps hA hC hE hBr h0 hti _
      · exact changeOn_keeps hA hC hE h0 hti p hpr
    · split
      · exact reviewOn_ids _ _ _ h.1.1.1 hti
      · exact changeOn_ids _ _ _

/-- info: 'Workflow.ProgressRoundEvent.putStart_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms putStart_keeps
/--
info: 'Workflow.ProgressRoundEvent.rerunAgain_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rerunAgain_keeps_of
/-- info: 'Workflow.ProgressRoundEvent.resetOn_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resetOn_keeps
/-- info: 'Workflow.ProgressRoundEvent.changeOn_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms changeOn_keeps
/-- info: 'Workflow.ProgressRoundEvent.reviewOn_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewOn_keeps
/-- info: 'Workflow.ProgressRoundEvent.roundAfter_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms roundAfter_keeps
/-- info: 'Workflow.ProgressRoundEvent.roundEvent_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms roundEvent_keeps

end Workflow.ProgressRoundEvent
