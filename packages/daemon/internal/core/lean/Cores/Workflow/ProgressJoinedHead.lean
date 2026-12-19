import Cores.Workflow.ProgressHeads
import Cores.Workflow.FirstJoinRules

/-!
# The joined head of a task at its acceptance (`JoinedHeadKept`, INFRA-6532)

The owner's sign-off of a task that implements nothing, at the acceptance that is its last recording place, writes the
task's joined head as its passed head (LEGION 2026-12-19 06:55:33Z, `SignOffRules.passHead_signOff`). That head must not
be empty: `acceptance_releases` (`ProgressRelease.lean`) took it as a premise. `JoinedHeadKept s` gives it: on a plan
that attests, a task that implements nothing, whose last step place is an acceptance (`LastAccept`), past place 0 and
not ended, has a joined head, or waits for its first join (its join wait, with no run of its own), or waits for its
attestation (`jg_of_kept`); a task at its sign-off waits for neither.

The field holds because Go joins a task before it runs (`moveTask`, `workflow/line.go:532-546`, `joinsNeeds` `:617-619`;
every task with no implementer has a need, `noImplementer`, `plan/validate_steps.go:99-108`), takes only a join answer
that names a head (`requeueJoin`, `workflow/task_copy.go:100, 108-110`), keeps or writes a non-empty joined head with
a passed head (`engine_transition.go:150-158`), and moves no task out of its join wait but through the review handler
(the sign-off refused while the task waits for its join, LEGION 11:10:53Z, `SignOffRules.join_wait_refused`). The
copy's writes carry these as premises (`Fact.lean`, ProgressProof's ruling (B), 2026-12-19); each route below shows
what its premise excludes. The review handler's request for changes on a task waiting for its first join moves it to
its attestation wait with no joined head, as Go does (`fj_moves`, SHARED); the field admits that wait, and the settle
rejoins the task once its inputs pass again (LEGION 2026-12-19 11:30:16Z, option (a), `FirstJoinRules`).
-/

namespace Workflow
namespace Progress
namespace JoinedHead

/-- The step places of `u`'s line end at an acceptance: it has a step place, and each step place that no step place
follows (`isStepPlace`: neither the retro nor the merge) stands at an accepting step. It reads `u`'s line alone. This is
the place `passAttested` records at for a task that implements nothing (`lastStep`), so the head it records there is
the joined head (`passHead`'s sign-off case). -/
def LastAccept (u : Task) : Prop :=
  (∃ p, isStepPlace u p = true) ∧
    ∀ p, isStepPlace u p = true → isStepPlace u (p + 1) = false → (stepAt u p).1.phase = Accepting

/-- `LastAccept` from the line's indices, for a line of fewer than `2 ^ 62` steps. -/
theorem lastAccept_of_nat {u : Task} (hN : u.line.length < 2 ^ 62)
    (hex : ∃ k < u.line.length, Heads.stepPlaced (u.line.getD k default) = true)
    (h : ∀ k < u.line.length, Heads.stepPlaced (u.line.getD k default) = true →
      (k + 1 < u.line.length → Heads.stepPlaced (u.line.getD (k + 1) default) = false) →
      (u.line.getD k default).phase = Accepting) : LastAccept u := by
  refine ⟨?_, fun p hp hq => ?_⟩
  · obtain ⟨k, hk, hs⟩ := hex
    refine ⟨Int64.ofNat (k + 1), ?_⟩
    rw [Heads.isStepPlace_eq, Rows.stepAt_place u hk hN]
    simpa using hs
  · rw [Heads.isStepPlace_eq] at hp
    have h2 : (stepAt u p).2 = true := by
      cases h' : (stepAt u p).2
      · rw [h'] at hp; simp at hp
      · rfl
    obtain ⟨k, hk, rfl⟩ := Heads.stepAt_inv hN h2
    rw [Rows.stepAt_place u hk hN] at hp ⊢
    have hs : Heads.stepPlaced (u.line.getD k default) = true := by simpa using hp
    refine h k hk hs fun hk1 => ?_
    have e : Int64.ofNat (k + 1) + 1 = Int64.ofNat (k + 1 + 1) := (Int64.ofNat_add (k + 1) 1).symm
    rw [e, Heads.isStepPlace_eq, Rows.stepAt_place u hk1 hN] at hq
    simpa using hq

/-- `LastAccept` reads the line alone. -/
theorem lastAccept_line {u v : Task} (h : u.line = v.line) (hv : LastAccept v) : LastAccept u := by
  have hs : ∀ p, stepAt u p = stepAt v p := fun p => by unfold stepAt; rw [h]
  have hi : ∀ p, isStepPlace u p = isStepPlace v p := fun p => by unfold isStepPlace; rw [hs]
  refine ⟨?_, fun p hp hq => ?_⟩
  · obtain ⟨p, hp⟩ := hv.1
    exact ⟨p, by rw [hi]; exact hp⟩
  · rw [hs]; exact hv.2 p (by rw [← hi]; exact hp) (by rw [← hi]; exact hq)

/-- `LastAccept` over the line's indices: a step place, and each step place no step place follows is an acceptance. -/
def LastAcceptNat (u : Task) : Prop :=
  (∃ k < u.line.length, Heads.stepPlaced (u.line.getD k default) = true) ∧
    ∀ k < u.line.length, Heads.stepPlaced (u.line.getD k default) = true →
      (k + 1 < u.line.length → Heads.stepPlaced (u.line.getD (k + 1) default) = false) →
      (u.line.getD k default).phase = Accepting

instance (u : Task) : Decidable (LastAcceptNat u) := by unfold LastAcceptNat; infer_instance

/-- No step stands past a line of fewer than `2 ^ 62` steps. -/
theorem stepAt_past {u : Task} (hN : u.line.length < 2 ^ 62) {n : Nat} (hn : u.line.length ≤ n) (hn2 : n < 2 ^ 62) :
    (stepAt u (Int64.ofNat (n + 1))).2 = false := by
  have h : Int64.ofNat u.line.length < Int64.ofNat (n + 1) := by
    rw [Int64.lt_iff_toInt_lt, Int64.toInt_ofNat_of_lt (by omega), Int64.toInt_ofNat_of_lt (by omega)]
    omega
  unfold stepAt
  have hc : (decide (Int64.ofNat (n + 1) < 1) || decide (Int64.ofNat (n + 1) > Int64.ofNat u.line.length)) = true := by
    simp only [Bool.or_eq_true, decide_eq_true_eq, gt_iff_lt]
    exact Or.inr h
  rw [ite_eq_left hc]

/-- `LastAccept` is its index form, for a line of fewer than `2 ^ 62` steps. -/
theorem lastAccept_iff_nat {u : Task} (hN : u.line.length < 2 ^ 62) : LastAccept u ↔ LastAcceptNat u := by
  refine ⟨fun hL => ⟨?_, fun k hk hs hnext => ?_⟩, fun h => lastAccept_of_nat hN h.1 h.2⟩
  · obtain ⟨p, hp⟩ := hL.1
    rw [Heads.isStepPlace_eq] at hp
    have h2 : (stepAt u p).2 = true := by
      cases h' : (stepAt u p).2
      · rw [h'] at hp; simp at hp
      · rfl
    obtain ⟨k, hk, rfl⟩ := Heads.stepAt_inv hN h2
    rw [Rows.stepAt_place u hk hN] at hp
    exact ⟨k, hk, by simpa using hp⟩
  · have hp : isStepPlace u (Int64.ofNat (k + 1)) = true := by
      rw [Heads.isStepPlace_eq, Rows.stepAt_place u hk hN]; simpa using hs
    have hq : isStepPlace u (Int64.ofNat (k + 1) + 1) = false := by
      have e : Int64.ofNat (k + 1) + 1 = Int64.ofNat (k + 1 + 1) := (Int64.ofNat_add (k + 1) 1).symm
      rw [e, Heads.isStepPlace_eq]
      by_cases hk1 : k + 1 < u.line.length
      · rw [Rows.stepAt_place u hk1 hN]
        have h' := hnext hk1
        rw [List.getD_eq_getElem?_getD] at h'
        simpa using h'
      · rw [stepAt_past hN (by omega) (by omega)]; rfl
    have := hL.2 _ hp hq
    rwa [Rows.stepAt_place u hk hN] at this

/-- `LastAccept` decides by its index form on a line of fewer than `2 ^ 62` steps (every line of a state that meets the
rows' contract, `Rows.Contract`). -/
noncomputable instance (u : Task) : Decidable (LastAccept u) :=
  if h : u.line.length < 2 ^ 62 then decidable_of_iff _ (lastAccept_iff_nat h).symm else Classical.propDecidable _

/-- `u` is a task the field reads, on a plan whose attests is `a`: the plan attests, `u` implements nothing and its last
step place is an acceptance. It reads `a` and `u`'s line alone. -/
def Reads (a : Bool) (u : Task) : Prop := a = true ∧ implements u = false ∧ LastAccept u

/-- `u` keeps the field in `s`: where the field reads it, it has a joined head, or it runs and waits for its join, or it
runs and waits for its attestation at or past its first attesting place, attesting an input there (a request for
changes at its first join writes that wait with no joined head, `fj_moves`, of a task the handler's contract
`AttestsAnInput` makes attest an input, and the settle rejoins it once its inputs pass again, LEGION 2026-12-19
11:30:16Z, `FirstJoinRules.fj_settle_rejoins`: back to its first attesting place, never forward; an attested input is
no carried need that did not merge, so the task's join reads it, and no join is current on the task while it holds no
joined head, ProgressProof 2026-12-19, for the merged copy's `joinIds`), or it has not started, or it ended (done or
verifying: the end of every task, `EngineWrite.endTasks`, ends one that waits for its first join too; no write moves an
ended task back to a step but a rejoin, which waits for its join). -/
def JGt (s : State) (u : Task) : Prop :=
  Reads s.attests u → u.joinedHead ≠ "" ∨ (u.wait = WaitJoin ∧ u.state = TaskRunning) ∨
    (u.wait = WaitAttestation ∧ u.state = TaskRunning ∧ firstAttesting u ≤ u.«at» ∧
      attestedInputs s u u.«at» ≠ []) ∨ Unstarted u ∨ u.state = TaskDone ∨ u.state = TaskVerifying

/-- A task of `s` with a run at or before its current place has a joined head where the field reads it. The runs are
the issue's generation's (the loader drops a run of another generation, `corerun/workflowcore/load.go:604-607`), so the
copy's `Run` carries no generation. A run past the task's place is not read: Go keeps an ended run of the generation
(`RunOfClaim` takes the open run, else the latest, `record/step_starts.go:761-763`), and a task stopped and added again
by a version, with no joined head, keeps its old ended run at its old place (ProgressProof's C8Readd, FactNext
2026-12-19) while it stands at place 0. Reading the runs at or before the place (ProgressProof 2026-12-19) keeps the
field across the settle's rejoin, which moves a task back to its first attesting place. -/
def RunJ (a : Bool) (s : State) : Prop :=
  ∀ r ∈ s.runs, ∀ u ∈ s.tasks, u.id = r.task → r.place ≤ u.«at» → Reads a u → u.joinedHead ≠ ""

/-- A task the field reads with no joined head has no joined inputs: only a join's answer writes them, with its head
(`EngineWrite.joinAnswer`; the core's report writes the report's commit with its read's inputs, `keepAttestations`, a
read's answer takes a task with a run, `EngineWrite.readAnswer`). -/
def InputsJ (a : Bool) (s : State) : Prop :=
  ∀ u ∈ s.tasks, Reads a u → u.joinedHead = "" → u.joinedInputs = []

/-- A done task the field reads with no joined head has no run. -/
def DoneNoRun (s : State) : Prop :=
  ∀ u ∈ s.tasks, Reads s.attests u → u.joinedHead = "" → isDone u = true → ∀ r ∈ s.runs, r.task ≠ u.id

/-- What the settle's rerun of the done attesters reads (`rerunDone`, `rerunsDone`): the issue out of the workflow, or
an ended state (`Heads.EndedState`: out of the workflow or a task verifying), where the rerun takes no task; or a done
task the field reads with no joined head has no run (`DoneNoRun`), so the rerun, which takes it back to its first
attesting place, finds no run of it there. The end of every task leaves an ended state (an old run of a task stopped
and added again by a version may stand past its place then), and the next change that leaves it clears the runs
(`VersionRules.openChange`). ProgressProof 2026-12-19, for `RunJ`. -/
def RerunSafe (s : State) : Prop := s.outOfWorkflow = true ∨ Heads.EndedState s ∨ DoneNoRun s

/-- **The invariant.** Every task with no implementer has a need (the plan contract); a task with a run at or before
its place has a joined head where the field reads it; every task keeps `JGt`; one the field reads with no joined head
has no joined inputs (`InputsJ`: the settle rejoins a task waiting for its attestation with no joined head, since no
join of its needs is current on it); each step of an implementing phase implements (`ImplementingImplements`, a plan
contract: the core's pull-request event moves only a task standing at an implementing step, which the field then does
not read); each step that implements stands at a step place (`Rows.ImplementsAtSteps`, a copy of `Rows.Contract`'s,
which `Inv` carries: no retro implements, so a line walked beside its merge implements where the line does,
`runStarted`); and the settle's rerun is safe (`RerunSafe`). -/
def JoinedHeadKept (s : State) : Prop :=
  (∀ u ∈ s.tasks, implements u = false → u.needs ≠ []) ∧ RunJ s.attests s ∧ (∀ u ∈ s.tasks, JGt s u) ∧
    InputsJ s.attests s ∧ (∀ u ∈ s.tasks, ImplementingImplements u) ∧ (∀ u ∈ s.tasks, Rows.ImplementsAtSteps u) ∧
    RerunSafe s

/-! The invariant decides on a concrete state (`LastAccept` by its index form), so a witness or a planted fault decides
it with `decide +kernel`. -/

noncomputable instance (a : Bool) (u : Task) : Decidable (Reads a u) := by unfold Reads; infer_instance
noncomputable instance (s : State) (u : Task) : Decidable (JGt s u) := by unfold JGt Unstarted; infer_instance
noncomputable instance (a : Bool) (s : State) : Decidable (RunJ a s) := by unfold RunJ; infer_instance
noncomputable instance (a : Bool) (s : State) : Decidable (InputsJ a s) := by unfold InputsJ; infer_instance
noncomputable instance (s : State) : Decidable (DoneNoRun s) := by unfold DoneNoRun; infer_instance
noncomputable instance (s : State) : Decidable (RerunSafe s) := by unfold RerunSafe Heads.EndedState; infer_instance
instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance
noncomputable instance (s : State) : Decidable (JoinedHeadKept s) := by unfold JoinedHeadKept; infer_instance

/-- `u`, a task of `s`, as the field reads it: on a plan that attests, where `u` implements nothing, its last step place
is an acceptance, it stands past place 0 and it has not ended, it has a joined head, or waits for its first join with no
run of its own at its place, or waits for its attestation (before its first join, `fj_moves`, until the settle rejoins
it). -/
def JG (s : State) (u : Task) : Prop :=
  s.attests = true → implements u = false → LastAccept u → u.«at» ≠ 0 → u.state ≠ TaskDone →
    u.state ≠ TaskVerifying →
      u.joinedHead ≠ "" ∨ (u.wait = WaitJoin ∧ ∀ r ∈ s.runs, r.task = u.id → r.place ≠ u.«at») ∨
        u.wait = WaitAttestation

/-- The invariant gives `JG` of each task. -/
theorem jg_of_kept {s : State} (h : JoinedHeadKept s) {u : Task} (hu : u ∈ s.tasks) : JG s u := by
  intro ha hi hl h0 hd hv
  rcases h.2.2.1 u hu ⟨ha, hi, hl⟩ with hj | ⟨hw, -⟩ | ⟨hw, -, -⟩ | hU | hD | hV
  · exact Or.inl hj
  · by_cases hj : u.joinedHead = ""
    · exact Or.inr (Or.inl ⟨hw, fun r hr hid hp =>
        h.2.1 r hr u hu hid.symm (by rw [hp]; exact Int64.le_refl _) ⟨ha, hi, hl⟩ hj⟩)
    · exact Or.inl hj
  · exact Or.inr (Or.inr hw)
  · exact absurd hU.2.2 h0
  · exact absurd hD hd
  · exact absurd hV hv

/-- **Input contract (L): a report's read names the report's commit.** Each report a list of acts applies whose read
names a head names its commit as that head. Go builds the read with the completion's commit as its head (`Head: head`,
`api/attestation.go:67`, called with `req.Commit` at `api/handoff.go:548`, after refusing an attesting completion that
names no commit, `ATTESTATION_HEAD_REQUIRED`, `api/attestation.go:63-66`), and the fact carries `Commit: req.Commit`
(`api/handoff.go:576-581`); Go's test `TestACompletionsReadHeadIsItsCommit` (`api/attestation_test.go`). The core's
`keepAttestations` writes the report's commit as the task's joined head wherever the read names a head
(`Attest.lean`), and `readHead_clears` shows a report outside the contract clearing a joined head. -/
def ReadsCommit : List Act → Prop
  | [] => True
  | .event e :: acts =>
      (e.kind = EventReport → e.report.read.head = "" ∨ e.report.read.head = e.report.commit) ∧ ReadsCommit acts
  | .write _ :: acts => ReadsCommit acts

instance readsCommitDec : (acts : List Act) → Decidable (ReadsCommit acts)
  | [] => isTrue trivial
  | .event e :: acts =>
    haveI := readsCommitDec acts
    inferInstanceAs (Decidable ((e.kind = EventReport →
      e.report.read.head = "" ∨ e.report.read.head = e.report.commit) ∧ ReadsCommit acts))
  | .write _ :: acts => readsCommitDec acts

/-! ## The routes of the writes' premises -/

/-- `JG` of a task whose conclusion holds. -/
theorem jg_of {s : State} {u : Task}
    (h : u.joinedHead ≠ "" ∨ (u.wait = WaitJoin ∧ ∀ r ∈ s.runs, r.task = u.id → r.place ≠ u.«at») ∨
      u.wait = WaitAttestation) :
    JG s u :=
  fun _ _ _ _ _ _ => h

/-- No `JG` of a task the field reads, past place 0, not ended, whose conclusion fails. -/
theorem not_jg {s : State} {u : Task} (ha : s.attests = true) (hi : implements u = false) (hl : LastAccept u)
    (h0 : u.«at» ≠ 0) (hd : u.state ≠ TaskDone) (hv : u.state ≠ TaskVerifying)
    (hc : ¬ (u.joinedHead ≠ "" ∨ (u.wait = WaitJoin ∧ ∀ r ∈ s.runs, r.task = u.id → r.place ≠ u.«at») ∨
      u.wait = WaitAttestation)) :
    ¬ JG s u :=
  fun h => hc (h ha hi hl h0 hd hv)

/-- `RunJ` where every task with a run has a joined head. -/
theorem runJ_of_heads {a : Bool} {s : State} (h : ∀ r ∈ s.runs, ∀ u ∈ s.tasks, u.id = r.task → u.joinedHead ≠ "") :
    RunJ a s :=
  fun r hr u hu hid _ _ => h r hr u hu hid

/-- `RunJ` on a plan that does not attest: the field reads no task. -/
theorem runJ_of_false {s : State} : RunJ false s := fun _ _ _ _ _ _ hR => absurd hR.1 (by decide)

/-- No `RunJ` where a task the field reads has a run at or before its place and no joined head. -/
theorem not_runJ {a : Bool} {s : State} {r : Run} {u : Task} (hr : r ∈ s.runs) (hu : u ∈ s.tasks)
    (hid : u.id = r.task) (hp : r.place ≤ u.«at») (hR : Reads a u) (hj : u.joinedHead = "") : ¬ RunJ a s :=
  fun h => h r hr u hu hid hp hR hj

namespace Routes

/-- The owner's acceptance. -/
def acceptStep : LineStep :=
  { (default : LineStep) with phase := Accepting, role := Architect, claim := "LEG-9/architect", type := "acceptance",
                              owner := true }

/-- `x` implements nothing, needs `a`, and its line is a review that attests `a`, then the owner's acceptance. Started
at its review, it waits for its first join: no joined head, no run. -/
def firstJoin : Task :=
  { (default : Task) with
    id := "x", line := [ReviewHandler.reviewStep, acceptStep], «at» := 1, state := TaskRunning, wait := WaitJoin,
    needs := ["a"], joinAttempt := 1 }

theorem firstJoin_lastAccept : LastAccept firstJoin :=
  lastAccept_of_nat (by decide) ⟨0, by decide, by decide⟩ (by decide)

/-- An attesting plan: `a` implements, passed at `a1` (`ReviewHandler.inputA`); `x` waits for its first join; the
issue's own pull request, of `x`, is open at `a1`; `a`'s implementer ran entry 1 and `x` has no run. -/
def fjState : State :=
  { (default : State) with
    issue := "LEG-9", tree := "LEG-9", generation := 2, owner := "LEG-9/architect", attests := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "a1", number := 9, task := "x" },
    tasks := [ReviewHandler.inputA, firstJoin],
    runs := [{ (default : Run) with
               task := "a", place := 1, role := Implementer, claim := "LEG-9/impl", entry := 1, given := true }] }

/-- A request for changes on the pull request at `a1`, by the App, not under the reviewer's claim, fresh. -/
def fjReview : ReviewFact :=
  { task := "x", pull := 0, state := DecisionChangesRequested, decides := true, head := "a1", body := "a is wrong",
    byApp := true, byReviewer := false, answered := false, earlierByTime := false, hasId := true, fresh := true,
    refusal := "", refusalLasts := false, inRound := true, entryStands := false }

end Routes

open Routes in
/-- **Route of a request for changes at a first join (`EngineWrite.reviewHandler`, `roundSettle`).** A request for
changes on a task that waits for its first join, with no run of its own, moves it to its attestation wait with no
joined head: the handler's one-input branch (`engineRejectedAttestation`, the decision at `a`'s passed head) writes a
fail at entry 0 (no reviewer run: `entryRun`'s default; Go's `entryRunIn` gives the zero run too,
`workflow/engine_workers.go:201-210`), and `engineReturnAttested` returns `a` and makes `x` wait for its attestation
over its join wait (`engineWait`). Go takes this path (ClassifyJoinWait 2026-12-19, case (iii), SHARED), and the write
is admitted: its premises hold. `x` keeps `JG` before and after, waiting for its attestation; the control is the
settle's rejoin of such a task once its inputs pass again (LEGION 2026-12-19 11:30:16Z, option (a):
`FirstJoinRules.fj_settle_rejoins`, on this state after the request for changes and `a`'s pass again), which puts it
back in its join wait. A task the settle rejoined at its reviewer is not this case: it has a run, and the joined head
its rejoin kept stays (ClassifyJoinWait 2026-12-19, trigger (2a)). -/
theorem fj_moves :
    LoadedState (fjState.tasks.getD 1 default) ∧ RoundFresh fjState "x" ∧
      (fjState.tasks.getD 1 default).wait = WaitJoin ∧ (∀ r ∈ fjState.runs, r.task ≠ "x") ∧
      JG fjState (fjState.tasks.getD 1 default) ∧
      EngineWrite fjState (Workflow.reviewHandler fjState 200 fjReview).1
        (handedOff fjState (Workflow.reviewHandler fjState 200 fjReview).1) [] ∧
      (Workflow.reviewHandler fjState 200 fjReview).1.attests = true ∧
      ((Workflow.reviewHandler fjState 200 fjReview).1.tasks.getD 1 default).wait = WaitAttestation ∧
      ((Workflow.reviewHandler fjState 200 fjReview).1.tasks.getD 1 default).joinedHead = "" ∧
      ((Workflow.reviewHandler fjState 200 fjReview).1.tasks.getD 0 default).state = TaskRunning ∧
      JG (Workflow.reviewHandler fjState 200 fjReview).1
        ((Workflow.reviewHandler fjState 200 fjReview).1.tasks.getD 1 default) ∧
      ((settleAttestations FirstJoinRules.fjCase).s.tasks.getD 1 default).wait = WaitJoin := by
  have hL : LoadedState (fjState.tasks.getD 1 default) := by decide +kernel
  have hR : RoundFresh fjState "x" := by
    unfold RoundFresh
    intro _ _ _ _ himp
    exact absurd himp (by decide +kernel)
  exact ⟨hL, hR, by decide +kernel, by decide +kernel, jg_of (by decide +kernel),
    EngineWrite.reviewHandler fjState 200 fjReview hL hR (by decide +kernel), by decide +kernel, by decide +kernel,
    by decide +kernel,
    by decide +kernel, jg_of (Or.inr (Or.inr (by decide +kernel))), FirstJoinRules.fj_settle_rejoins.2.2.1⟩

namespace Routes

/-- `x` as the engine's move leaves it where it stands, its join wait cleared. -/
def stayed : Task := { firstJoin with wait := "", joinUnqueued := false }

/-- The state `x`'s move leaves. -/
def stayedState : State := { moveWrite fjState 1 stayed false with runningAgents := fjState.runningAgents }

end Routes

open Routes in
/-- **Route of `engineMove`'s join-wait guard (`(taskAt s i).wait ≠ WaitJoin`).** Without it, `engineMove` takes `x`
out of its first join wait where it stands (the move that stays, `EngineMoveAhead`'s first case): every other premise
holds, and `x`, waiting for nothing with no joined head at its review, breaks `JG`. The guard is Go's: the one trigger
of `transition` that reaches a task waiting for its join is the owner's sign-off (ClassifyJoinWait 2026-12-19, trigger
(1)), refused while the task waits for the join of its needs (LEGION 11:10:53Z; `SignOffRules.join_wait_refused`,
`sign_off_rule`, c262bfa7); the review handler's triggers are `EngineWrite.reviewHandler`'s. -/
theorem joinWaitMove_breaks :
    1 < fjState.tasks.length ∧
      stayed = { taskAt fjState 1 with «at» := stayed.«at», state := stayed.state, wait := stayed.wait,
                                       pass := stayed.pass, passedHead := stayed.passedHead,
                                       joinedHead := stayed.joinedHead, joinUnqueued := false } ∧
      stayed.pass = (taskAt fjState 1).pass ∧ stayed.passedHead = (taskAt fjState 1).passedHead ∧
      EngineMoveAhead (taskAt fjState 1) stayed ∧ ¬ HeadRecordedAt stayed ∧
      ¬ isDone stayed = true ∧ ¬ Unstarted (taskAt fjState 1) ∧
      ¬ ((taskAt fjState 1).state = TaskPassed ∨ isDone (taskAt fjState 1) = true) ∧
      (stayed.state = TaskRunning ∧ stayed.wait = "" ∧ (stepAt stayed stayed.«at»).2 = true) ∧
      stayed.joinedHead = (taskAt fjState 1).joinedHead ∧
      (taskAt fjState 1).wait = WaitJoin ∧ JG fjState (taskAt fjState 1) ∧
      stayedState.tasks.getD 1 default = stayed ∧ stayedState.attests = true ∧ stayedState.runs = fjState.runs ∧
      ¬ JG stayedState stayed := by
  refine ⟨by decide +kernel, by decide +kernel, rfl, rfl, Or.inl (by decide +kernel),
    not_headRecordedAt_one _ rfl rfl, by decide +kernel, by unfold Unstarted; decide +kernel, by decide +kernel,
    ⟨rfl, rfl, by decide +kernel⟩, rfl, rfl, jg_of (by decide +kernel), by decide +kernel,
    by decide +kernel, by decide +kernel,
    not_jg (by decide +kernel) (by decide +kernel) (lastAccept_line (by decide +kernel) firstJoin_lastAccept)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩

namespace Routes

/-- `x` waiting for its attestation with no joined head: the state the request for changes at its first join leaves
(`fj_moves`), until the settle rejoins it. -/
def attestX : Task := { firstJoin with wait := WaitAttestation }

def awState : State := { fjState with tasks := [ReviewHandler.inputA, attestX] }

/-- `x` as the engine's move leaves it where it stands, its attestation wait cleared. -/
def stayedA : Task := { attestX with wait := "", joinUnqueued := false }

def stayedAState : State := { moveWrite awState 1 stayedA false with runningAgents := awState.runningAgents }

/-- `x`'s review step with its attest flag off, so `x` attests no input there. -/
def reviewQuiet : LineStep := { ReviewHandler.reviewStep with attests := false }

/-- `x` waiting for its first join at a review that attests nothing. -/
def quietJoin : Task := { firstJoin with line := [reviewQuiet, acceptStep] }

theorem quietJoin_lastAccept : LastAccept quietJoin :=
  lastAccept_of_nat (by decide) ⟨0, by decide, by decide⟩ (by decide)

/-- `fjState` with `x` at a review that attests nothing, its own pull request open and clean. -/
def eaState : State :=
  { fjState with tasks := [ReviewHandler.inputA, quietJoin],
                 pullRequest := { fjState.pullRequest with mergeState := "clean" } }

/-- The reviewer's own approval of the pull request at `a1`, by the App, fresh, its entry standing. -/
def eaApproval : ReviewFact :=
  { fjReview with state := DecisionApproved, body := "", byReviewer := true, answered := true, entryStands := true }

end Routes

open Routes in
/-- **Route of `engineMove`'s engine-path contract on the attestation wait.** Without it, `engineMove` takes `x`, which
implements nothing and waits for its attestation with no joined head (`fj_moves`' state), out of that wait where it
stands: every other premise holds, the join-wait guard included, and `x`, waiting for nothing with no joined head at its
review, breaks `JG`. Go refuses no transition of an attestation wait (`engine_transition.go:136` only skips the head
writes); none of its triggers reaches this task (`EngineWrite.engineMove`'s docstring). -/
theorem attestWaitMove_breaks :
    1 < awState.tasks.length ∧
      stayedA = { taskAt awState 1 with «at» := stayedA.«at», state := stayedA.state, wait := stayedA.wait,
                                        pass := stayedA.pass, passedHead := stayedA.passedHead,
                                        joinedHead := stayedA.joinedHead, joinUnqueued := false } ∧
      stayedA.pass = (taskAt awState 1).pass ∧ stayedA.passedHead = (taskAt awState 1).passedHead ∧
      EngineMoveAhead (taskAt awState 1) stayedA ∧ ¬ HeadRecordedAt stayedA ∧
      ¬ isDone stayedA = true ∧ ¬ Unstarted (taskAt awState 1) ∧
      ¬ ((taskAt awState 1).state = TaskPassed ∨ isDone (taskAt awState 1) = true) ∧
      (stayedA.state = TaskRunning ∧ stayedA.wait = "" ∧ (stepAt stayedA stayedA.«at»).2 = true) ∧
      stayedA.joinedHead = (taskAt awState 1).joinedHead ∧ (taskAt awState 1).wait ≠ WaitJoin ∧
      ((taskAt awState 1).wait = WaitAttestation ∧ implements (taskAt awState 1) = false ∧
        (taskAt awState 1).joinedHead = "") ∧
      JG awState (taskAt awState 1) ∧
      stayedAState.tasks.getD 1 default = stayedA ∧ stayedAState.attests = true ∧ stayedAState.runs = awState.runs ∧
      ¬ JG stayedAState stayedA := by
  refine ⟨by decide +kernel, by decide +kernel, rfl, rfl, Or.inl (by decide +kernel),
    not_headRecordedAt_one _ rfl rfl, by decide +kernel, by unfold Unstarted; decide +kernel, by decide +kernel,
    ⟨rfl, rfl, by decide +kernel⟩, rfl, by decide +kernel, ⟨by decide +kernel, by decide +kernel, by decide +kernel⟩,
    jg_of (Or.inr (Or.inr (by decide +kernel))), by decide +kernel, by decide +kernel, by decide +kernel,
    not_jg (by decide +kernel) (by decide +kernel) (lastAccept_line (by decide +kernel) firstJoin_lastAccept)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩

open Routes in
/-- **Route of the review handler's engine-path contract (`AttestsAnInput`).** Without it, the handler takes the
approval of `x`, which implements nothing and waits for its first join at a review that attests no input: the copy's
`approveAttestation` answers ready where the task attests no input (`Review.lean:365-366`), so `engineMoveOn` moves
`x` on to its acceptance, waiting for nothing with no joined head. The write's other premises hold, `x` keeps `JG`
before, and breaks it after. In Go the review step attests (`record.AttestingStep`) and `x` reads `a`, which
implements, so its attested inputs are not empty (`AttestsAnInput`'s docstring). -/
theorem emptyAttestApprove_breaks :
    LoadedState (eaState.tasks.getD 1 default) ∧ RoundFresh eaState "x" ∧ ¬ AttestsAnInput eaState "x" ∧
      JG eaState (eaState.tasks.getD 1 default) ∧
      ((Workflow.reviewHandler eaState 200 eaApproval).1.tasks.getD 1 default).wait = "" ∧
      ((Workflow.reviewHandler eaState 200 eaApproval).1.tasks.getD 1 default).joinedHead = "" ∧
      ¬ JG (Workflow.reviewHandler eaState 200 eaApproval).1
        ((Workflow.reviewHandler eaState 200 eaApproval).1.tasks.getD 1 default) := by
  have hR : RoundFresh eaState "x" := by
    unfold RoundFresh
    intro _ _ _ _ himp
    exact absurd himp (by decide +kernel)
  exact ⟨by decide +kernel, hR, by decide +kernel, jg_of (Or.inr (Or.inl (by decide +kernel))), by decide +kernel,
    by decide +kernel,
    not_jg (by decide +kernel) (by decide +kernel) (lastAccept_line (by decide +kernel) quietJoin_lastAccept)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩

namespace Routes

/-- An implementing step whose implements flag is off (no step of Go's plan: only the implementer runs as
implementing, and it is of the type implementation). -/
def implQuiet : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-9/impl-x" }

/-- `x` implements nothing, needs `a`, and waits for its first join at the quiet implementing step. -/
def implJoin : Task :=
  { firstJoin with line := [implQuiet, acceptStep], «at» := 1, state := TaskRunning, wait := WaitJoin }

theorem implJoin_lastAccept : LastAccept implJoin :=
  lastAccept_of_nat (by decide) ⟨0, by decide, by decide⟩ (by decide)

/-- `x`'s implementer row, at its own pull request's head `x1`. -/
def implRow : Row := { (default : Row) with task := "x", place := 1, role := Implementer, commit := "x1" }

/-- `fjState` with `x` at the quiet implementing step, its own pull request open at `x1`. -/
def ieState : State :=
  { fjState with tasks := [ReviewHandler.inputA, implJoin], rows := [implRow],
                 pullRequest := { fjState.pullRequest with head := "x1", task := "x" } }

/-- The event of `x`'s own pull request, at its state. -/
def ieEvent : Event :=
  NewPullRequest 200 { task := "x", own := true, tells := false, pullRequest := ieState.pullRequest }

end Routes

open Routes in
/-- **Route of `JoinedHeadKept`'s plan contract (`ImplementingImplements`).** Without it, a task that implements
nothing may stand at an implementing step; the core's pull-request event of its own pull request at its implementer
row's head (`Step.lean`'s `pullRequestEvent`) moves it on to its acceptance, waiting for nothing with no joined head:
the event meets its contract, `x` keeps `JG` before (waiting for its first join with no run), and breaks it after. -/
theorem implementingQuiet_breaks :
    ¬ ImplementingImplements (ieState.tasks.getD 1 default) ∧ Progress.EventOK ieState ieEvent ∧
      JG ieState (ieState.tasks.getD 1 default) ∧
      ((step ieState ieEvent).1.tasks.getD 1 default).wait = "" ∧
      ((step ieState ieEvent).1.tasks.getD 1 default).joinedHead = "" ∧
      ¬ JG (step ieState ieEvent).1 ((step ieState ieEvent).1.tasks.getD 1 default) :=
  ⟨by decide +kernel, by decide +kernel, jg_of (Or.inr (Or.inl (by decide +kernel))), by decide +kernel,
    by decide +kernel,
    not_jg (by decide +kernel) (by decide +kernel) (lastAccept_line (by decide +kernel) implJoin_lastAccept)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩

namespace Routes

/-- A tester step that attests nothing. -/
def quietTest : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-9/tester" }

/-- `a` implements, done at `a1`. -/
def doneA : Task :=
  { (default : Task) with
    id := "a", line := [ReviewHandler.implStep], «at» := 1, state := TaskDone, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }] }

/-- `x` implements nothing, needs `a`, and its line is a tester step that attests nothing, then the owner's acceptance.
It joined `a` at `x1` and runs at its test. -/
def tested : Task :=
  { (default : Task) with
    id := "x", line := [quietTest, acceptStep], «at» := 1, state := TaskRunning, needs := ["a"], joinedHead := "x1",
    joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1 }

theorem tested_lastAccept : LastAccept tested :=
  lastAccept_of_nat (by decide) ⟨0, by decide, by decide⟩ (by decide)

/-- An attesting plan: `x`'s tester runs entry 1 at its test. -/
def rcState : State :=
  { (default : State) with
    issue := "LEG-9", tree := "LEG-9", generation := 2, owner := "LEG-9/architect", attests := true,
    tasks := [doneA, tested],
    runs := [{ (default : Run) with
               task := "a", place := 1, role := Implementer, claim := "LEG-9/impl", entry := 1, given := true },
             { (default : Run) with
               task := "x", place := 1, role := Tester, claim := "LEG-9/tester", entry := 1, given := true }] }

/-- `x`'s tester passes with no commit, its read naming the head `r1`. -/
def headlessRead : Report :=
  { (default : Report) with
    key := "x-pass", claim := "LEG-9/tester", role := Tester, task := "x", generation := 2, serving := 2, entry := 1,
    commit := "", verdict := VerdictPass, summary := "tests pass", body := "{\"verdict\":\"pass\"}",
    write := WriteWritten, record := "rec-x", version := 1, session := "s-tester",
    read := { task := "x", position := 1, head := "r1", entry := 1, attempt := 1,
              inputs := [{ key := "a", head := "a1" }] } }

end Routes

open Routes in
/-- **Route of the input contract `ReadsCommit`.** A tester's pass at a step that attests nothing, naming no commit,
whose read names the head `r1`, meets the event contract (`EventOK`, `Heads.ReportOfStep`) and is taken: the core's
`keepAttestations` writes its commit, empty, as `x`'s joined head, and `x` moves on to its acceptance with no joined
head. `x` keeps `JG` before and breaks it after. -/
theorem readHead_clears :
    EventOK rcState (NewReport 200 headlessRead) ∧ Heads.ReportOfStep rcState headlessRead ∧
      headlessRead.read.head ≠ "" ∧ headlessRead.read.head ≠ headlessRead.commit ∧
      JG rcState (rcState.tasks.getD 1 default) ∧
      (step rcState (NewReport 200 headlessRead)).1.attests = true ∧
      ((step rcState (NewReport 200 headlessRead)).1.tasks.getD 1 default).joinedHead = "" ∧
      ((step rcState (NewReport 200 headlessRead)).1.tasks.getD 1 default).«at» = 2 ∧
      ¬ JG (step rcState (NewReport 200 headlessRead)).1
        ((step rcState (NewReport 200 headlessRead)).1.tasks.getD 1 default) := by
  refine ⟨by decide +kernel, by unfold Heads.ReportOfStep; decide +kernel, by decide, by decide,
    jg_of (by decide +kernel), by decide +kernel, by decide +kernel, by decide +kernel,
    not_jg (by decide +kernel) (by decide +kernel) (lastAccept_line (by decide +kernel) tested_lastAccept)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩
namespace Routes

/-- `x` before the version: not started, holding a joined head and, at its id, a run. -/
def oldX : Task :=
  { (default : Task) with
    id := "x", line := [quietTest, acceptStep], «at» := 0, state := TaskRunning, needs := ["a"], joinedHead := "x1" }

/-- The `x` a version adds in its place: not started, no joined head. -/
def newX : Task := { oldX with joinedHead := "" }

/-- The state before the version: `x` not started, with a joined head, and a run of its id at place 0 (the copy admits
a run at any place; Go opens a run only at a step place, so the version's premise holds there). -/
def rpState : State :=
  { (default : State) with
    issue := "LEG-9", tree := "LEG-9", generation := 2, owner := "LEG-9/architect", attests := true,
    tasks := [doneA, oldX],
    runs := [{ (default : Run) with
               task := "x", place := 0, role := Tester, claim := "LEG-9/tester", entry := 1, given := true }] }

def rpTasks : List Task := [doneA, newX]

/-- `x` moved to its first step, waiting for its join, with no joined head; `a` not started. -/
def joiningX : Task :=
  { (default : Task) with
    id := "x", line := [quietTest, acceptStep], «at» := 1, state := TaskRunning, wait := WaitJoin, needs := ["a"] }

def unstartedA : Task := { doneA with «at» := 0, state := TaskRunning, passedHead := "", joinedHead := "" }

def rsState : State :=
  { (default : State) with
    issue := "LEG-9", tree := "LEG-9", generation := 2, owner := "LEG-9/architect", attests := false,
    tasks := [unstartedA, joiningX],
    runs := [{ (default : Run) with
               task := "x", place := 1, role := Tester, claim := "LEG-9/tester", entry := 1, given := true }] }

end Routes

open Routes in
/-- **Route of `EngineWrite.replan`'s run clause.** A version that adds `x` again, not started and with no joined head,
where a run of the id `x` stands, meets every other premise of `replan`; the run then counts for a task the field
reads that has no joined head: the state before keeps `RunJ`, the state after does not. -/
theorem replan_rerun_breaks :
    rpState.lingers = false ∧ VersionAtWork rpState rpTasks ∧
      (∀ t ∈ rpState.tasks, ¬ Unstarted t → ∃ t' ∈ rpTasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
        (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
        (t'.line ≠ t.line → t.state ≠ TaskPassed)) ∧
      (∀ t' ∈ rpTasks, (∀ t ∈ rpState.tasks, t.id = t'.id → Unstarted t) → Unstarted t') ∧
      (rpTasks.map (·.id)).Nodup ∧ (∀ t' ∈ rpTasks, implements t' = false → t'.needs ≠ []) ∧
      ¬ (∀ t' ∈ rpTasks, (∀ t ∈ rpState.tasks, t.id = t'.id → Unstarted t) → ∀ r ∈ rpState.runs, r.task = t'.id →
        ¬ r.place ≤ t'.«at») ∧
      RunJ rpState.attests rpState ∧
      ¬ RunJ ({ rpState with tasks := rpTasks, rows := [], planRoles := [] } : State).attests
        { rpState with tasks := rpTasks, rows := [], planRoles := [] } := by
  refine ⟨rfl, by decide +kernel, by unfold Unstarted; decide +kernel, by unfold Unstarted; decide +kernel,
    by decide +kernel, by decide +kernel, by unfold Unstarted; decide +kernel,
    runJ_of_heads (by decide +kernel),
    not_runJ (r := rpState.runs.getD 0 default) (u := newX) (by decide +kernel) (by decide +kernel) rfl
      (by decide +kernel) ⟨rfl, by decide +kernel, lastAccept_line rfl tested_lastAccept⟩ rfl⟩

open Routes in
/-- **Route of `EngineWrite.runStarted`'s run clause.** The run's start recorded where a run of `x`, which waits for its
join with no joined head, stands: every other premise of `runStarted` holds; the plan turns attesting, and the run then
counts for a task the field reads that has no joined head: the state before keeps `RunJ` (the plan did not attest), the
state after does not. -/
theorem runStarted_join_breaks :
    rsState.attests = false ∧
      (∀ t ∈ rsState.tasks, Unstarted t ∨
        (t.«at» = 1 ∧ t.state = TaskRunning ∧ t.wait ≠ WaitAttestation ∧ phaseAt t ≠ Retro ∧ phaseAt t ≠ Merging)) ∧
      (∀ t ∈ rsState.tasks, ¬ Unstarted t → t.wait = WaitJoin ∨ t.needs = []) ∧
      ¬ (∀ r ∈ rsState.runs, ∀ t ∈ rsState.tasks, t.id = r.task → r.place ≤ t.«at» → ¬ Unstarted t ∧
        t.wait ≠ WaitJoin) ∧
      RunJ rsState.attests rsState ∧
      ¬ RunJ ({ rsState with attests := true } : State).attests { rsState with attests := true } := by
  refine ⟨rfl, by unfold Unstarted; decide +kernel, by unfold Unstarted; decide +kernel,
    by unfold Unstarted; decide +kernel, runJ_of_false,
    not_runJ (r := rsState.runs.getD 0 default) (u := joiningX) (by decide +kernel) (by decide +kernel) rfl
      (by decide +kernel) ⟨rfl, by decide +kernel, lastAccept_line rfl tested_lastAccept⟩ rfl⟩

namespace Routes

/-- `x` not started, with no joined head and the joined inputs a non-attesting join with an empty head would write. -/
def inputsX : Task := { tested with «at» := 0, joinedHead := "", joinAttempt := 0 }

/-- `a`, which implements, not started. -/
def riA : Task :=
  { doneA with «at» := 0, state := TaskRunning, passedHead := "", joinedHead := "", joinedInputs := [] }

/-- A plan that attests nothing, `a` and `x` not started, no run. -/
def riState : State := { rcState with attests := false, tasks := [riA, inputsX], runs := [] }

end Routes

open Routes in
/-- **Route of `EngineWrite.runStarted`'s contract on joined inputs.** The run's start where `x`, not started, holds
joined inputs with no joined head: every other premise of `runStarted` holds (the lines kept); the plan turns
attesting, and `x`, which the field then reads, holds joined inputs with no joined head: the state before keeps
`InputsJ` (the plan did not attest), the state after does not. -/
theorem runStartedInputs_breaks :
    riState.attests = false ∧
      (∀ t ∈ riState.tasks, Unstarted t ∨
        (t.«at» = 1 ∧ t.state = TaskRunning ∧ t.wait ≠ WaitAttestation ∧ phaseAt t ≠ Retro ∧ phaseAt t ≠ Merging)) ∧
      (∀ t ∈ riState.tasks, ¬ Unstarted t → t.wait = WaitJoin ∨ t.needs = []) ∧
      (∀ r ∈ riState.runs, ∀ t ∈ riState.tasks, t.id = r.task → r.place ≤ t.«at» → ¬ Unstarted t ∧
        t.wait ≠ WaitJoin) ∧
      ¬ (∀ t ∈ riState.tasks, t.joinedHead = "" → t.joinedInputs = []) ∧
      InputsJ riState.attests riState ∧
      ¬ InputsJ ({ riState with attests := true } : State).attests { riState with attests := true } := by
  refine ⟨rfl, by unfold Unstarted; decide +kernel, by unfold Unstarted; decide +kernel,
    fun r hr => absurd hr List.not_mem_nil, by decide +kernel,
    fun u _ hr => absurd hr.1 (by decide), fun h => ?_⟩
  have := h inputsX (by decide) ⟨rfl, by decide +kernel, lastAccept_line rfl tested_lastAccept⟩ rfl
  exact absurd this (by decide)

namespace Routes

/-- The merge, after the owner's acceptance. -/
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-9/merger" }

/-- `x` implements nothing and merges: at its acceptance, its last step place, running and waiting for its join, with a
passed head and no joined head. -/
def gateX : Task :=
  { (default : Task) with
    id := "x", line := [quietTest, acceptStep, mergeStep], «at» := 2, state := TaskRunning, wait := WaitJoin,
    needs := ["a"], passedHead := "x0", joinAttempt := 1 }

def gwState : State :=
  { (default : State) with
    issue := "LEG-9", tree := "LEG-9", generation := 2, owner := "LEG-9/architect", attests := true,
    tasks := [doneA, gateX] }

/-- The state the merge gate's wait leaves. -/
def gwAfter : State :=
  { withTask gwState 1 { taskAt gwState 1 with wait := WaitAttestation } with runningAgents := gwState.runningAgents }

end Routes

open Routes in
/-- **Route of `EngineWrite.waitAttest`'s contract on the join wait (`(taskAt s i).wait ≠ WaitJoin`).** Without it, the
merge gate's wait takes `x`, which waits for its join at its last step place with a passed head and no joined head: every
other premise of `waitAttest` holds (its acceptance attests nothing, so the evidence premise is empty; the running steps
kept); the state before keeps `JoinedHeadKept` (`x` waits for its join), the state after does not (`x` waits for its
attestation where it attests nothing, with no joined head). -/
theorem waitAttestJoin_breaks :
    1 < gwState.tasks.length ∧ gwState.attests = true ∧ (taskAt gwState 1).state = TaskRunning ∧
      (taskAt gwState 1).wait ≠ WaitAttestation ∧ (stepAt (taskAt gwState 1) (taskAt gwState 1).«at»).2 = true ∧
      merges (taskAt gwState 1) = true ∧
      (isStepPlace (taskAt gwState 1) (taskAt gwState 1).«at» &&
        !isStepPlace (taskAt gwState 1) ((taskAt gwState 1).«at» + 1)) = true ∧
      (taskAt gwState 1).passedHead ≠ "" ∧ (stepAt (taskAt gwState 1) (taskAt gwState 1).«at»).1.attests = false ∧
      (taskAt gwState 1).wait = WaitJoin ∧ JoinedHeadKept gwState ∧ ¬ JoinedHeadKept gwAfter := by
  refine ⟨by decide, rfl, rfl, by decide, by decide +kernel, by decide +kernel, by decide +kernel, by decide, by decide +kernel,
    rfl, by decide +kernel, by decide +kernel⟩

namespace Routes

def vjImpl : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-9/impl", implements := true,
                              type := TypeImplementation }

def vjTest : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-9/tester", attests := true,
                              type := TypeTesting }

/-- `a`, carried unmerged from an ended change: passed, its work not merged. -/
def vjA : Task :=
  { (default : Task) with id := "a", line := [vjImpl], «at» := 1, state := TaskPassed, passedHead := "a1",
                          endedUnmerged := true }

/-- `x`, a tester of `a`: waiting for its attestation at its test step, with no joined head and no joined inputs. -/
def vjX : Task :=
  { (default : Task) with id := "x", line := [vjTest, acceptStep], «at» := 1, state := TaskRunning,
                          wait := WaitAttestation, needs := ["a"] }

end Routes

open Routes in
/-- **Route of `JGt`'s attested input (ProgressProof 2026-12-19, for the merged copy's `joinIds`).** A join reads no
need carried unmerged (`joinIds`), so the join of `x`'s needs, `a` carried unmerged, is ready with no input and current
on `x`, which holds no joined head and no joined inputs: a task waiting for its attestation with no joined head would
read a current join. Such an `x` attests nothing at its place (`a` is no input an attesting step attests), so `JGt`'s
attestation case, which carries an attested input, excludes it, and the handler's contract (`AttestsAnInput`) refuses
the request for changes that would leave it there. -/
theorem vacuousJoin_current :
    joinIds [vjA, vjX] vjX = [] ∧ joinInputs [vjA, vjX] vjX = ([], true) ∧ joinedCurrent [vjA, vjX] vjX = true ∧
      vjX.joinedHead = "" ∧ vjX.joinedInputs = [] ∧ vjX.needs ≠ [] ∧
      attestedInputs { (default : State) with attests := true, tasks := [vjA, vjX] } vjX 1 = [] := by
  decide +kernel

end JoinedHead
end Progress
end Workflow

/-- info: 'Workflow.Progress.JoinedHead.fj_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.JoinedHead.fj_moves

/-- info: 'Workflow.Progress.JoinedHead.joinWaitMove_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.JoinedHead.joinWaitMove_breaks

/-- info: 'Workflow.Progress.JoinedHead.runStartedInputs_breaks' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.JoinedHead.runStartedInputs_breaks

/-- info: 'Workflow.Progress.JoinedHead.attestWaitMove_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.JoinedHead.attestWaitMove_breaks

/-- info: 'Workflow.Progress.JoinedHead.emptyAttestApprove_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.JoinedHead.emptyAttestApprove_breaks

/-- info: 'Workflow.Progress.JoinedHead.implementingQuiet_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.JoinedHead.implementingQuiet_breaks

/-- info: 'Workflow.Progress.JoinedHead.readHead_clears' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.JoinedHead.readHead_clears

/-- info: 'Workflow.Progress.JoinedHead.replan_rerun_breaks' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.JoinedHead.replan_rerun_breaks

/-- info: 'Workflow.Progress.JoinedHead.runStarted_join_breaks' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.JoinedHead.runStarted_join_breaks

/-- info: 'Workflow.Progress.JoinedHead.waitAttestJoin_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.JoinedHead.waitAttestJoin_breaks

/-- info: 'Workflow.Progress.JoinedHead.vacuousJoin_current' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.JoinedHead.vacuousJoin_current
