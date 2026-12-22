import Cores.Workflow.Progress
import Cores.Workflow.C5Frames
import Cores.Workflow.AgentWaitRules
import Cores.Workflow.ProgressEntryMoves

/-!
# Each engine write keeps the invariant within a fact (`WriteKeeps`)

INFRA-6532, on #10082's core. `writeKeeps` proves `Progress.WriteKeeps`: every write the engine makes between two core
events of an issue (`EngineWrite`) keeps every task's history (`Ledger`), the starts the write leaves owed added and the
starts it gives taken out. The contract, the absence of holds and the running steps after the write are hypotheses of
`WriteKeeps`.

A task of the written state that the new list does not exempt carries what it carried before the write: the write
keeps each field `Carried` reads (the task's state, wait, place and line, its own pull request, whether the plan
attests, the owed starts, the open runs of the issue's generation, the held starts with the task `invalidAgentWait`
finds for each, whether the set holds the issue's close), or the write gives what the task carries:

- a read's answer (main's E1, `answeredTask`) writes the task's joined inputs and the inputs its read compared alone
  (`keeps_readAnswer`);
- GitHub's state writes pull request fields and decisions alone: a task's merged pull request stays merged where it
  merged, and one open or closed stays in one of GitHub's three states. A task idle at its merge whose own pull request
  newly merges to main while no link holds the close is exempt (`mergeTakes`); every other one carries its merge
  (`carried_gitHub`, `ledger_gitHub`);
- a join's answer and an engine move to a step exempt the task they leave to start (`Q`), and every other task of the
  state stands as it stood (`ledger_withTask`);
- the start of a run opens the run its task, running idle at that step, carries (`OpenRunAt`, `ledger_startRun`), and
  the run of the stale step a task at its merge runs again there, whose start the list exempted until then
  (`CarriedEx`);
- the end of a run that is over leaves its idle task owed a new start there (`RunOver`, `ledger_runEnd`);
- an engine move to finished leaves its task verifying or done, waiting for nothing (`ledger_engineMove`);
- a re-admission that carries the plan owes nothing on #10082 (Main 2026-12-18). Each task it carries keeps its fields
  but its own pull request, which it merges nowhere new, so a task's merge carries, and its wait for its agent, which
  it ends (`record/plan.go:1579-1583`), so the task stands idle at its step, which is no merge (`heldStart_phase`, from
  the contract's `NoMergeWaits`). A running task idle at a step that carries nothing in the new generation is
  p-guarantee-reach PR-9's stall (`ReadmitStalls`); every other re-admission keeps the ledger (`ledger_readmit`);
- a re-admission that does not carry the plan leaves its generation's one task unstarted, and the first step's write
  of the plan and the run's row its first start writes leave every task unstarted, at place 0 waiting for nothing,
  which carries what it must in any state (`carried_unstarted`, `ledger_unstarted`);
- the engine's ancestry read writes `passedHeadOnMain` alone, which no clause of `Carried` reads (`keeps_ancestry`);
- no clause of `Carried` reads the running steps or the issue's place in the workflow (`Keeps`);
- the engine's review handler and its settle of a review round (`EngineWrite.reviewHandler`, `roundSettle`) write no
  owed start, run, held start, occupant or task's own pull request; each task they leave is the task it was, one that
  carries what it must in any state, or one idle at a step whose start they hand off (`handedOff`) or which stood idle
  there before (`Moves`, `ledger_moves`, `ledger_reviewHandler`, `ledger_roundSettle`); since S3 each task they leave
  keeps its reruns and whether the owner runs its retro, so a task idle at a step it stood idle at before is the task
  it was, field by field (`carried_idle`);
- the writes no constructor models (`EngineWrite.unlisted`, the engine-write audit's gap) admit any state: that case
  of `writeKeeps` is a `sorry`, commented with its gap.
-/

namespace Workflow
namespace Progress
namespace Writes

/-! ## Lists -/

theorem getD_lt {α : Type} {l : List α} {k : Nat} (h : k < l.length) (d : α) : l.getD k d = l[k] := by
  simp [List.getD_eq_getElem?_getD, h]

theorem getD_ge {α : Type} {l : List α} {k : Nat} (h : l.length ≤ k) (d : α) : l.getD k d = d := by
  simp [List.getD_eq_getElem?_getD, h]

theorem getD_set_ne {α : Type} {l : List α} {i k : Nat} {x d : α} (h : i ≠ k) :
    (l.set i x).getD k d = l.getD k d := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne h]

theorem mem_getD {l : List Task} {u : Task} (h : u ∈ l) : ∃ k, k < l.length ∧ l.getD k default = u := by
  obtain ⟨k, hk, he⟩ := List.mem_iff_getElem.1 h
  exact ⟨k, hk, by rw [getD_lt hk]; exact he⟩

theorem getD_mem {l : List Task} {k : Nat} (h : k < l.length) : l.getD k default ∈ l := by
  rw [getD_lt h]; exact List.getElem_mem h

/-- The pair of the tasks at index `k` of two lists is in their zip. -/
theorem mem_zip_getD {l l' : List Task} {k : Nat} (h : k < l.length) (h' : k < l'.length) :
    (l.getD k default, l'.getD k default) ∈ l.zip l' := by
  rw [getD_lt h, getD_lt h']
  have hk : k < (l.zip l').length := by rw [List.length_zip]; omega
  have := List.getElem_mem hk
  simpa [List.getElem_zip] using this

/-! ## The fields of a task `Carried` reads -/

/-- Two tasks agree on each field `Carried` and `invalidAgentWait` read but the task's own pull request: id, line,
place, state, wait, whether the owner runs the task's retro (`claimOf`), and since S3 the steps that run again at its
merge (`rerunWaits`, `MergeRerunAt`). -/
def Same (t' t : Task) : Prop :=
  t'.id = t.id ∧ t'.line = t.line ∧ t'.«at» = t.«at» ∧ t'.state = t.state ∧ t'.wait = t.wait ∧
    t'.ownersRetro = t.ownersRetro ∧ t'.reruns = t.reruns

theorem Same.refl (t : Task) : Same t t := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- The pull request identity and the merge binding stay fixed across non-GitHub writes. -/
def SamePull (t' t : Task) : Prop :=
  t'.pullState = t.pullState ∧ t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase ∧
    t'.pullNumber = t.pullNumber ∧ t'.mergePull = t.mergePull

theorem SamePull.refl (t : Task) : SamePull t t := ⟨rfl, rfl, rfl, rfl⟩

theorem stepAt_line {t' t : Task} (h : t'.line = t.line) (p : Int64) : stepAt t' p = stepAt t p := by
  unfold stepAt; rw [h]

theorem Same.phase {t' t : Task} (h : Same t' t) : phaseAt t' = phaseAt t := by
  unfold phaseAt; rw [stepAt_line h.2.1, h.2.2.1]

theorem Same.idle {t' t : Task} (h : Same t' t) : Idle t' ↔ Idle t := by
  unfold Idle; rw [h.2.2.2.1, h.2.2.2.2.1]

/-- A task written at index `i` that stands to the task there as a reflexive relation says, at every index. -/
theorem rel_set {R : Task → Task → Prop} (hR : ∀ t, R t t) {l : List Task} {i : Nat} {x : Task}
    (hx : R x (l.getD i default)) (k : Nat) : R ((l.set i x).getD k default) (l.getD k default) := by
  by_cases hik : i = k
  · subst hik
    by_cases hlt : i < l.length
    · rw [C5Frames.getD_set_self hlt]; exact hx
    · rw [getD_ge (by simp; omega), getD_ge (by omega)]; exact hR _
  · rw [getD_set_ne hik]; exact hR _

/-- Lists that agree field by field have the same ids. -/
theorem ids_of_same {l' l : List Task} (hlen : l'.length = l.length)
    (h : ∀ k, Same (l'.getD k default) (l.getD k default)) : l'.map (·.id) = l.map (·.id) := by
  apply List.ext_getElem (by simp [hlen])
  intro k h1 h2
  have hk' : k < l'.length := by simpa using h1
  have hk : k < l.length := by simpa using h2
  have := (h k).1
  rw [getD_lt hk', getD_lt hk] at this
  simpa using this

/-- The held start `w` is as valid in `s'` as in `s` where the generation, the owner's architect and the task the
start's id finds agree on what `invalidAgentWait` reads. -/
theorem invalidAgentWait_eq {s s' : State} {w : AgentWaiter} (hg : s'.generation = s.generation)
    (ho : s'.ownArchitect = s.ownArchitect) (hidx : taskIndex s'.tasks w.task = taskIndex s.tasks w.task)
    (hT : Same (s'.tasks.getD (taskIndex s.tasks w.task).1 default)
      (s.tasks.getD (taskIndex s.tasks w.task).1 default)) :
    invalidAgentWait s' w = invalidAgentWait s w := by
  obtain ⟨-, hl, hat, hst, hw, hr, hrr⟩ := hT
  unfold invalidAgentWait claimOf rerunWaits
  rw [hidx]
  generalize taskIndex s.tasks w.task = p at hl hat hst hw hr hrr
  rcases p with ⟨ti, found⟩
  simp only [Id.run, hg, ho, stepAt_line hl, hat, hst, hw, hr, hrr]

/-! ## What a task carries, read again after a write -/

theorem startOwed_of {s s' : State} {t' t : Task} (ho : s'.owed = s.owed) (hid : t'.id = t.id)
    (hat : t'.«at» = t.«at») (h : StartOwed s t) : StartOwed s' t' := by
  unfold StartOwed at *; rw [ho, hid, hat]; exact h

theorem openRunAt_of {s s' : State} {t' t : Task} (hr : ∀ r ∈ s.openRuns, r ∈ s'.openRuns)
    (hg : s'.generation = s.generation) (hid : t'.id = t.id) (hat : t'.«at» = t.«at») (h : OpenRunAt s t) :
    OpenRunAt s' t' := by
  obtain ⟨r, hm, h1, h2, h3⟩ := h
  exact ⟨r, hr r hm, h1.trans hid.symm, h2.trans hat.symm, h3.trans hg.symm⟩

theorem heldStart_of {s s' : State} {t' t : Task} {i : Nat} (hw : s'.agentWaiters = s.agentWaiters)
    (hg : s'.generation = s.generation) (hid : t'.id = t.id) (hat : t'.«at» = t.«at»)
    (hinv : ∀ w : AgentWaiter, w.task = t.id → invalidAgentWait s' w = invalidAgentWait s w)
    (h : HeldStart s t i) : HeldStart s' t' i := by
  unfold HeldStart at *
  rw [hw, hg, hid, hat, hinv _ h.2.1]; exact h

/-- The task's own pull request, as an idle task at its merge reads it (`Carried`'s merge clause): merged only into
another issue's branch, with the close held, or, since S3, while a stale step still has to pass again. -/
def MergeHeld (s : State) (t : Task) : Prop :=
  t.pullState = PullRequestMerged →
    t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true ∨ t.reruns ≠ [] ∨ replacedAtMerge t = true

theorem onMain_samePull {t' t : Task} (h : SamePull t' t) :
    onMainByOwnPullRequest t' = onMainByOwnPullRequest t := by
  unfold onMainByOwnPullRequest
  rw [h.1, h.2.1]

theorem replacedAtMerge_unchanged {t' t : Task} (h : Same t' t) (hp : SamePull t' t) :
    replacedAtMerge t' = replacedAtMerge t := by
  have hst : standing t' = standing t := by
    unfold standing
    rw [h.2.2.2.1, h.2.2.1, stepAt_line h.2.1]
  unfold replacedAtMerge
  rw [hst, hp.1, hp.2.2.1, hp.2.2.2, onMain_samePull hp]

theorem onMain_false_of {t : Task} (h : t.pullState ≠ PullRequestMerged) : onMainByOwnPullRequest t = false := by
  unfold onMainByOwnPullRequest; simp [h]

theorem onMain_true_of {t : Task} (h1 : t.pullState = PullRequestMerged) (h2 : t.pullMergedIntoIssueBase = false) :
    onMainByOwnPullRequest t = true := by
  unfold onMainByOwnPullRequest; simp [h1, h2]

theorem merged_of_onMain {t : Task} (h : onMainByOwnPullRequest t = true) :
    t.pullState = PullRequestMerged ∧ t.pullMergedIntoIssueBase = false := by
  unfold onMainByOwnPullRequest at h; simpa using h

theorem mergeHeld_keeps {s s' : State} {t' t : Task} (hp : SamePull t' t) (hc : s'.closeHeld = s.closeHeld)
    (ht : Same t' t) (h : MergeHeld s t) : MergeHeld s' t' := by
  unfold MergeHeld at *
  rw [hp.1, hp.2.1, hc, ht.2.2.2.2.2.2, replacedAtMerge_unchanged ht hp]
  exact h

/-- The clauses of `Carried` that read only the task's line, place, state and wait, and whether the plan attests. -/
def Local (attests : Bool) (t : Task) : Prop :=
  (t.state = TaskRunning ∨ t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone) ∧
    (t.wait = "" ∨ t.state = TaskRunning ∧ (t.wait = WaitAgent ∨ t.wait = WaitJoin ∨ t.wait = WaitAttestation) ∨
      (t.state = TaskRunning ∨ t.state = TaskPassed) ∧ t.wait = WaitVerifying) ∧
    (t.state = TaskRunning → (stepAt t t.«at»).2 = true ∨ t.«at» = 0 ∧ t.wait = "") ∧
    (t.state = TaskPassed ∨ t.wait = WaitAttestation ∨ t.wait = WaitVerifying → attests = true) ∧
    (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    (t.wait = WaitAttestation ∨ t.state = TaskRunning ∧ t.wait = WaitVerifying → implements t = true →
      merges t = true)

/-- `CarriedEx P`, its clauses grouped by what they read: the task and the plan (`Local`), the merge an idle task at
its merge reads (`MergeHeld`), the history of an idle task, the held start of a task waiting for its agent, and what a
task carries while a stale step runs again at its merge, read only where `P` does not exempt that start. Proved by
normalizing the order of the conjunctions, so a reordering of `CarriedEx`'s clauses leaves it. -/
theorem carried_iff (P : List (String × Int64)) (s : State) (t : Task) : CarriedEx P s t ↔
    Local s.attests t ∧ (Idle t → phaseAt t = Merging → MergeHeld s t) ∧ (Idle t → IdleCarried s t) ∧
      (t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i) ∧
      (∀ p, MergeRerunAt t p → (t.id, p) ∉ P → MergeRerunCarried s t p) := by
  unfold CarriedEx Local MergeHeld
  simp only [and_assoc, and_comm, and_left_comm]

/-- A running task stands at a step of its line, or has not started: at place 0, waiting for nothing. -/
theorem Local.running {a : Bool} {t : Task} (h : Local a t) (hr : t.state = TaskRunning) :
    (stepAt t t.«at»).2 = true ∨ t.«at» = 0 ∧ t.wait = "" :=
  h.2.2.1 hr

theorem implements_line {t' t : Task} (h : t'.line = t.line) : implements t' = implements t := by
  unfold implements; rw [h]

theorem merges_line {t' t : Task} (h : t'.line = t.line) : merges t' = merges t := by
  unfold merges; rw [h]

/-- `Local` reads only fields `Same` keeps. -/
theorem Local.frame {a : Bool} {t' t : Task} (hT : Same t' t) (h : Local a t) : Local a t' := by
  obtain ⟨-, hl, hpl, hst, hw, -, -⟩ := hT
  unfold Local at *
  simp only [hl, hpl, hst, hw, stepAt_line hl, implements_line hl, merges_line hl]
  exact h

theorem Same.rerunAt {t' t : Task} (h : Same t' t) {p : Int64} : MergeRerunAt t' p ↔ MergeRerunAt t p := by
  unfold MergeRerunAt; rw [h.idle, h.phase, h.2.2.2.2.2.2]

/-- What a task carries while a stale step runs again at its merge, read in `s'` from `s`: the owed starts and the open
runs only grow, the generation and the held starts stay, every held start of the task is as valid, and no run is raised
anew at the stale step. -/
theorem rerunCarried_keep {s s' : State} {t' t : Task} {p : Int64} (ho : ∀ o ∈ s.owed, o ∈ s'.owed)
    (hr : ∀ r ∈ s.openRuns, r ∈ s'.openRuns) (hg : s'.generation = s.generation)
    (hw : s'.agentWaiters = s.agentWaiters)
    (hinv : ∀ w : AgentWaiter, w.task = t.id → invalidAgentWait s' w = invalidAgentWait s w) (hid : t'.id = t.id)
    (h : MergeRerunCarried s t p)
    (hrn : ∀ r ∈ s'.runs, r.task = t.id → r.place = p → r ∈ s.runs := by first | exact fun _ h _ _ => h | simp_all) :
    MergeRerunCarried s' t' p := by
  rcases h with ⟨o, hm, h1, h2⟩ | ⟨r, hm, h1, h2, h3⟩ | ⟨i, h1, h2, h3, h4, h5, h6, h7⟩ | hns
  · exact Or.inl ⟨o, ho o hm, h1.trans hid.symm, h2⟩
  · exact Or.inr (Or.inl ⟨r, hr r hm, h1.trans hid.symm, h2, h3.trans hg.symm⟩)
  · refine Or.inr (Or.inr (Or.inl ⟨i, by rw [hw]; exact h1, by rw [hw, hid]; exact h2, by rw [hw]; exact h3,
      by rw [hw, hg]; exact h4, by rw [hw]; exact h5, ?_, by rw [hw]; exact h7⟩))
    rw [hw, hinv _ h2]; exact h6
  · by_cases hob : MergeRerunOwed s' t' p
    · exact Or.inl hob
    · by_cases hrun : ∃ r ∈ s'.openRuns, r.task = t'.id ∧ r.place = p ∧ r.generation = s'.generation
      · exact Or.inr (Or.inl hrun)
      · refine Or.inr (Or.inr (Or.inr fun hs => ?_))
        rcases hs with ho' | ⟨w, hm, h1, h2, h3⟩ | ⟨r, hm, h1, h2, h3⟩ | ⟨r, hm, h1, h2⟩
        · exact hob ho'
        · exact hns (Or.inr (Or.inl ⟨w, hw ▸ hm, hg ▸ h1, h2.trans hid, h3⟩))
        · exact hrun ⟨r, hm, h2, h3, h1⟩
        · exact hns (Or.inr (Or.inr (Or.inr ⟨r, hrn r hm (h1.trans hid) h2, h1.trans hid, h2⟩)))

/-- `CarriedEx P` read in `s'` from `s`: the task's fields agree, the plan attests as it did, and the merge an idle task
at its merge reads, the history of an idle task, of a task waiting for its agent and of a task at its merge while a
stale step runs again carry over. The task keeps its id, so `P` exempts the same starts of it: the single transfer of a
write that leaves `P` and the stale steps' starts alone. -/
theorem carried_frame {P : List (String × Int64)} {s s' : State} {t' t : Task} (hT : Same t' t)
    (hat : s'.attests = s.attests)
    (hmq : Idle t → phaseAt t = Merging → MergeHeld s t → MergeHeld s' t')
    (hidle : Idle t → IdleCarried s t → IdleCarried s' t')
    (hheld : t.state = TaskRunning → t.wait = WaitAgent → (∃ i, HeldStart s t i) → ∃ i, HeldStart s' t' i)
    (hrr : ∀ p, MergeRerunAt t p → MergeRerunCarried s t p → MergeRerunCarried s' t' p)
    (h : CarriedEx P s t) : CarriedEx P s' t' := by
  obtain ⟨hL, hM, hI, hH, hR⟩ := (carried_iff P s t).1 h
  refine (carried_iff P s' t').2
    ⟨hat ▸ hL.frame hT, fun hi hph => ?_, fun hi => ?_, fun hr ha => ?_, fun p hp hn => ?_⟩
  · have hi' : Idle t := hT.idle.1 hi
    have hph' : phaseAt t = Merging := hT.phase.symm.trans hph
    exact hmq hi' hph' (hM hi' hph')
  · have hi' : Idle t := hT.idle.1 hi
    exact hidle hi' (hI hi')
  · have hr' : t.state = TaskRunning := hT.2.2.2.1 ▸ hr
    have ha' : t.wait = WaitAgent := hT.2.2.2.2.1 ▸ ha
    exact hheld hr' ha' (hH hr' ha')
  · have hp' : MergeRerunAt t p := hT.rerunAt.1 hp
    rw [hT.1] at hn
    exact hrr p hp' (hR p hp' hn)

/-- `CarriedEx` read with a list `E` of starts in progress where `P` gave it: a start of `t` that `E` no longer exempts
is one `P` did not exempt either, or a stale step `t` carries (`hd`). -/
theorem carried_reexempt {P E : List (String × Int64)} {s : State} {t : Task} (h : CarriedEx P s t)
    (hd : ∀ p, MergeRerunAt t p → (t.id, p) ∈ P → (t.id, p) ∉ E → MergeRerunCarried s t p) : CarriedEx E s t := by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10⟩ := h
  refine ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, fun p hp hq => ?_⟩
  by_cases hm : (t.id, p) ∈ P
  · exact hd p hp hm hq
  · exact h10 p hp hm

/-- `CarriedEx` read with a list `E` that exempts every start `P` exempts (`CarriedEx.mono`). -/
theorem carried_mono_of {P E : List (String × Int64)} {s : State} {t : Task} (hE : ∀ x, x ∉ E → x ∉ P)
    (h : CarriedEx P s t) : CarriedEx E s t :=
  h.mono fun _ hp => Classical.byContradiction fun hn => hE _ hn hp

/-- A running task that waits for its agent holds a held start: the clause `Ledger` reads of every task, exempt or
not, and `Carried` of every task outside it. -/
def HeldOwn (s : State) (t : Task) : Prop :=
  t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i

/-- A held start read in `s'` from `s`: the held starts, the generation, the owner's architect and the task
`invalidAgentWait` finds for the task's id agree. -/
theorem heldOwn_keeps {s s' : State} {t' t : Task} (hg : s'.generation = s.generation)
    (ha : s'.ownArchitect = s.ownArchitect) (hw : s'.agentWaiters = s.agentWaiters)
    (hidx : taskIndex s'.tasks t.id = taskIndex s.tasks t.id)
    (hfound : Same (s'.tasks.getD (taskIndex s.tasks t.id).1 default) (s.tasks.getD (taskIndex s.tasks t.id).1 default))
    (hT : Same t' t) (h : HeldOwn s t) : HeldOwn s' t' := by
  intro hr hwa
  obtain ⟨i, hi⟩ := h (hT.2.2.2.1 ▸ hr) (hT.2.2.2.2.1 ▸ hwa)
  refine ⟨i, heldStart_of hw hg hT.1 hT.2.2.1 (fun w hwt => invalidAgentWait_eq hg ha ?_ ?_) hi⟩
  · rw [hwt]; exact hidx
  · rw [hwt]; exact hfound

/-- `CarriedEx P` read in `s'` from `s` where `s'` keeps every field `Carried` reads outside the tasks but the open
runs, which `hrun` reads for an idle task and `hrr` for a task at its merge while a stale step runs again there, the
task agrees field by field and on its own pull request, and the task `invalidAgentWait` finds for the task's id agrees
field by field. -/
theorem carried_keeps_of {P : List (String × Int64)} {s s' : State} {t' t : Task} (hg : s'.generation = s.generation)
    (ha : s'.ownArchitect = s.ownArchitect) (hat : s'.attests = s.attests) (ho : s'.owed = s.owed)
    (hrun : Idle t → OpenRunAt s t → IdleCarried s' t')
    (hrr : ∀ p, MergeRerunAt t p → MergeRerunCarried s t p → MergeRerunCarried s' t' p)
    (hw : s'.agentWaiters = s.agentWaiters)
    (hc : s'.closeHeld = s.closeHeld)
    (hidx : taskIndex s'.tasks t.id = taskIndex s.tasks t.id)
    (hfound : Same (s'.tasks.getD (taskIndex s.tasks t.id).1 default) (s.tasks.getD (taskIndex s.tasks t.id).1 default))
    (hT : Same t' t) (hp : SamePull t' t) (h : CarriedEx P s t) : CarriedEx P s' t' := by
  refine carried_frame hT hat (fun _ _ hm => mergeHeld_keeps hp hc hT hm) (fun hi hcar => ?_)
    (fun hr hwa hh => heldOwn_keeps hg ha hw hidx hfound hT (fun _ _ => hh) (hT.2.2.2.1.trans hr)
      (hT.2.2.2.2.1.trans hwa)) hrr h
  rcases hcar with hcar | hcar | hcar | ⟨h1, h2, h3⟩ | ⟨h1, h2⟩ | hcar
  · exact Or.inl (startOwed_of ho hT.1 hT.2.2.1 hcar)
  · exact hrun hi hcar
  · exact Or.inr (Or.inr (Or.inl (hT.phase.trans hcar)))
  · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hT.phase.trans h1, hp.1.trans h2, hp.2.1.trans h3⟩)))
  · refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hT.phase.trans h1, ?_⟩))))
    rw [hp.1, onMain_samePull hp, hc, replacedAtMerge_unchanged hT hp]; exact h2
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (hT.2.2.1.trans hcar)))))

/-- `CarriedEx P` read in `s'` from `s` where `s'` keeps every field `Carried` reads outside the tasks (the open runs as
`hrun` gives them, and only growing), the task agrees field by field and on its own pull request, and the task
`invalidAgentWait` finds for the task's id agrees field by field. -/
theorem carried_keeps {P : List (String × Int64)} {s s' : State} {t' t : Task} (hg : s'.generation = s.generation)
    (ha : s'.ownArchitect = s.ownArchitect) (hat : s'.attests = s.attests) (ho : s'.owed = s.owed)
    (hrun : Idle t → OpenRunAt s t → IdleCarried s' t') (hruns : ∀ r ∈ s.openRuns, r ∈ s'.openRuns)
    (hw : s'.agentWaiters = s.agentWaiters)
    (hc : s'.closeHeld = s.closeHeld)
    (hidx : taskIndex s'.tasks t.id = taskIndex s.tasks t.id)
    (hfound : Same (s'.tasks.getD (taskIndex s.tasks t.id).1 default) (s.tasks.getD (taskIndex s.tasks t.id).1 default))
    (hT : Same t' t) (hp : SamePull t' t) (h : CarriedEx P s t)
    (hrn : s'.runs = s.runs := by first | rfl | assumption) : CarriedEx P s' t' := by
  have hinv : ∀ w : AgentWaiter, w.task = t.id → invalidAgentWait s' w = invalidAgentWait s w := fun w hwt =>
    invalidAgentWait_eq hg ha (by rw [hwt]; exact hidx) (by rw [hwt]; exact hfound)
  exact carried_keeps_of hg ha hat ho hrun
    (fun _ _ hrc => rerunCarried_keep (fun o hm => ho ▸ hm) hruns hg hw hinv hT.1 hrc (fun r h _ _ => hrn ▸ h)) hw hc
    hidx hfound hT hp h

/-- The open runs only grow: the open run a task carried stays. -/
theorem run_kept {s s' : State} {t' t : Task} (hr : ∀ r ∈ s.openRuns, r ∈ s'.openRuns)
    (hg : s'.generation = s.generation) (hT : Same t' t) (_ : Idle t) (h : OpenRunAt s t) : IdleCarried s' t' :=
  Or.inr (Or.inl (openRunAt_of hr hg hT.1 hT.2.2.1 h))

/-- A passed task stands at its line's end, which `Ledger` reads of every task, exempt or not. -/
def PassedEnd (t : Task) : Prop :=
  t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length

/-- `Ledger`, its three parts named: every task's place at its line's end where it passed, every running task's held
start where it waits for its agent, and every task's history but an exempt one's, its stale steps read only where their
start is not in progress (`CarriedEx`). -/
theorem ledger_iff (P : List (String × Int64)) (s : State) :
    Ledger P s ↔ ∀ t ∈ s.tasks, PassedEnd t ∧ HeldOwn s t ∧ ((t.id, t.«at») ∉ P → CarriedEx P s t) :=
  Iff.rfl

theorem Ledger.passed {P : List (String × Int64)} {s : State} {t : Task} (h : Ledger P s) (ht : t ∈ s.tasks) :
    PassedEnd t :=
  ((ledger_iff P s).1 h t ht).1

theorem Ledger.held {P : List (String × Int64)} {s : State} {t : Task} (h : Ledger P s) (ht : t ∈ s.tasks) :
    HeldOwn s t :=
  ((ledger_iff P s).1 h t ht).2.1

theorem Ledger.carried {P : List (String × Int64)} {s : State} {t : Task} (h : Ledger P s) (ht : t ∈ s.tasks)
    (hn : (t.id, t.«at») ∉ P) : CarriedEx P s t :=
  ((ledger_iff P s).1 h t ht).2.2 hn

theorem ledger_intro {P : List (String × Int64)} {s : State} (hp : ∀ t ∈ s.tasks, PassedEnd t)
    (hh : ∀ t ∈ s.tasks, HeldOwn s t) (hc : ∀ t ∈ s.tasks, (t.id, t.«at») ∉ P → CarriedEx P s t) : Ledger P s :=
  (ledger_iff P s).2 fun t ht => ⟨hp t ht, hh t ht, hc t ht⟩

theorem PassedEnd.frame {t' t : Task} (hT : Same t' t) (h : PassedEnd t) : PassedEnd t' := by
  unfold PassedEnd at *; rw [hT.2.2.2.1, hT.2.1, hT.2.2.1]; exact h

theorem passedEnd_of_ne {t : Task} (h : t.state ≠ TaskPassed) : PassedEnd t :=
  fun hp => absurd hp h

/-- A task that waits for something other than its agent holds no held start. -/
theorem heldOwn_of_ne {s : State} {t : Task} (h : t.wait ≠ WaitAgent) : HeldOwn s t :=
  fun _ hw => absurd hw h

theorem ledger_mono {P E : List (String × Int64)} {s : State} (hE : ∀ x, x ∉ E → x ∉ P) (h : Ledger P s) :
    Ledger E s :=
  ledger_intro (fun _ ht => Ledger.passed h ht) (fun _ ht => Ledger.held h ht)
    (fun _ ht hn => carried_mono_of hE (Ledger.carried h ht (hE _ hn)))

theorem not_mem_append_filter {P Q : List (String × Int64)} {x : String × Int64}
    (h : x ∉ (P ++ Q).filter fun p => p ∉ ([] : List (String × Int64))) : x ∉ P ∧ x ∉ Q := by
  constructor <;> intro hx <;> apply h <;> simp [hx]

/-! ## Writes that keep every field `Carried` reads -/

/-- `s'` keeps every field outside the tasks that `Carried` reads, and its tasks agree with `s`'s field by field and on
their own pull requests. -/
structure Keeps (s s' : State) : Prop where
  gen : s'.generation = s.generation
  arch : s'.ownArchitect = s.ownArchitect
  attests : s'.attests = s.attests
  owed : s'.owed = s.owed
  runs : s'.openRuns = s.openRuns
  waiters : s'.agentWaiters = s.agentWaiters
  closeHeld : s'.closeHeld = s.closeHeld
  len : s'.tasks.length = s.tasks.length
  tasks : ∀ k, Same (s'.tasks.getD k default) (s.tasks.getD k default)
  pull : ∀ k, SamePull (s'.tasks.getD k default) (s.tasks.getD k default)
  raised : s'.runs = s.runs

/-- A write of no field `Carried` reads. -/
theorem Keeps.same {s s' : State} (hg : s'.generation = s.generation) (ha : s'.ownArchitect = s.ownArchitect)
    (hat : s'.attests = s.attests) (ho : s'.owed = s.owed) (hr : s'.openRuns = s.openRuns)
    (hw : s'.agentWaiters = s.agentWaiters) (hc : s'.closeHeld = s.closeHeld) (ht : s'.tasks = s.tasks)
    (hrn : s'.runs = s.runs := by first | rfl | assumption) :
    Keeps s s' :=
  ⟨hg, ha, hat, ho, hr, hw, hc, by rw [ht], fun _ => by rw [ht]; exact Same.refl _,
    fun _ => by rw [ht]; exact SamePull.refl _, hrn⟩

theorem ledger_keeps {P E : List (String × Int64)} {s s' : State} (hK : Keeps s s')
    (hE : ∀ x, x ∉ E → x ∉ P) (hL : Ledger P s) : Ledger E s' := by
  refine ledger_intro (fun u hu => ?_) (fun u hu => ?_) (fun u hu hnot => ?_)
  · obtain ⟨k, hk, rfl⟩ := mem_getD hu
    exact (Ledger.passed hL (getD_mem (hK.len ▸ hk))).frame (hK.tasks k)
  · obtain ⟨k, hk, rfl⟩ := mem_getD hu
    exact heldOwn_keeps hK.gen hK.arch hK.waiters (C5Frames.taskIndex_ids (ids_of_same hK.len hK.tasks) _)
      (hK.tasks _) (hK.tasks k) (Ledger.held hL (getD_mem (hK.len ▸ hk)))
  obtain ⟨k, hk, rfl⟩ := mem_getD hu
  have hS := hK.tasks k
  have hkl : k < s.tasks.length := hK.len ▸ hk
  have hnP := hE _ hnot
  rw [hS.1, hS.2.2.1] at hnP
  exact carried_mono_of hE (carried_keeps hK.gen hK.arch hK.attests hK.owed
    (run_kept (fun r hr => hK.runs ▸ hr) hK.gen hS) (fun r hr => hK.runs ▸ hr) hK.waiters hK.closeHeld
    (C5Frames.taskIndex_ids (ids_of_same hK.len hK.tasks) _) (hK.tasks _) hS (hK.pull k)
    (Ledger.carried hL (getD_mem hkl) hnP) hK.raised)

/-- The answer of a read (main's E1, `answeredTask`) writes the task's joined inputs and the inputs its read compared
alone. -/
theorem keeps_readAnswer (s : State) (i : Nat) (inputs : List Input) (digest compared : String) :
    Keeps s (withTask s i (answeredTask s (s.tasks.getD i default) inputs digest compared)) :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, List.length_set, rel_set Same.refl ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩,
    rel_set SamePull.refl ⟨rfl, rfl, rfl, rfl⟩, rfl⟩

/-- The running steps are read by no clause of `Carried`. -/
theorem keeps_snapshot (s : State) (ra : List AgentOccupant) : Keeps s { s with runningAgents := ra } :=
  Keeps.same rfl rfl rfl rfl rfl rfl rfl rfl

/-- Whether the issue wants agents is read by no clause of `Carried`. -/
theorem keeps_wanted (s : State) (out : Bool) : Keeps s { s with outOfWorkflow := out } :=
  Keeps.same rfl rfl rfl rfl rfl rfl rfl rfl

/-- The engine's ancestry read writes each task's `passedHeadOnMain` alone. -/
theorem keeps_ancestry {s : State} {tasks : List Task} (h : AncestryWrite s tasks) : Keeps s { s with tasks } := by
  obtain ⟨hlen, ht⟩ := h
  refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, hlen, fun k => ?_, fun k => ?_, rfl⟩
  · show Same (tasks.getD k default) (s.tasks.getD k default)
    by_cases hk : k < tasks.length
    · rw [(ht k hk).1]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
    · rw [getD_ge (by omega), getD_ge (by omega)]; exact Same.refl _
  · show SamePull (tasks.getD k default) (s.tasks.getD k default)
    by_cases hk : k < tasks.length
    · rw [(ht k hk).1]; exact ⟨rfl, rfl, rfl, rfl⟩
    · rw [getD_ge (by omega), getD_ge (by omega)]; exact SamePull.refl _

/-! ## GitHub's state -/

/-- The task at index `k`, idle at its merge, whose own pull request newly merges to main while no link holds the
close, is a merge the GitHub write leaves to take. -/
theorem mem_mergeTakes {s : State} {tasks : List Task} {k : Nat} (hk : k < s.tasks.length) (hk' : k < tasks.length)
    (hc : s.closeHeld = false) (hi : Idle (s.tasks.getD k default))
    (hm : phaseAt (s.tasks.getD k default) = Merging)
    (h1 : onMainByOwnPullRequest (s.tasks.getD k default) = false)
    (h2 : onMainByOwnPullRequest (tasks.getD k default) = true) :
    ((s.tasks.getD k default).id, (s.tasks.getD k default).«at») ∈ mergeTakes s tasks := by
  unfold mergeTakes
  rw [ite_eq_right (show ¬ (s.closeHeld = true) by rw [hc]; decide)]
  refine List.mem_map.2 ⟨_, List.mem_filter.2 ⟨mem_zip_getD hk hk', ?_⟩, rfl⟩
  simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true']
  exact ⟨⟨⟨⟨hi.1, hi.2⟩, hm⟩, h1⟩, h2⟩

/-- A task GitHub's state rewrites carries what it carried: its fields but its own pull request stay, a merged pull
request stays merged where it merged, one open or closed stays one of GitHub's three states, and where its pull request
newly merges to main while it is idle at its merge, the close is held (else the task is exempt, `hmt`). -/
theorem carried_gitHub {P : List (String × Int64)} {s : State} {pr : PullRequest} {linked : List PullRequest}
    {rows : List Row}
    {tasks : List Task} {t' t : Task} (hlen : tasks.length = s.tasks.length)
    (hSall : ∀ k, Same (tasks.getD k default) (s.tasks.getD k default)) (hS : Same t' t)
    (hmerged : t.pullState = PullRequestMerged →
      t'.pullState = PullRequestMerged ∧ t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase)
    (hoc : t.pullState = PullRequestOpen ∨ t.pullState = PullRequestClosed →
      t'.pullState = PullRequestOpen ∨ t'.pullState = PullRequestClosed ∨ t'.pullState = PullRequestMerged)
    (hmt : Idle t → phaseAt t = Merging → onMainByOwnPullRequest t = false → onMainByOwnPullRequest t' = true →
      s.closeHeld = false → False)
    (hC : CarriedEx P s t) : CarriedEx P { s with pullRequest := pr, linked, rows, tasks } t' := by
  refine carried_frame (s := s) hS rfl (fun hi hph hm => ?_) (fun hi hc => ?_) (fun _ _ ⟨i, hi⟩ => ⟨i, ?_⟩)
    (fun _ _ hrc => rerunCarried_keep (s := s) (fun o hm => hm) (fun r hr => hr) rfl rfl
      (fun w _ => invalidAgentWait_eq (s := s) rfl rfl (C5Frames.taskIndex_ids (ids_of_same hlen hSall) _) (hSall _))
      hS.1 hrc) hC
  · intro hm'
    by_cases htm : t.pullState = PullRequestMerged
    · obtain ⟨-, hb⟩ := hmerged htm
      rw [hb, hS.2.2.2.2.2.2]; exact hm htm
    · by_cases hb : t'.pullMergedIntoIssueBase = true
      · exact Or.inl hb
      · by_cases hch : s.closeHeld = true
        · exact Or.inr (Or.inl hch)
        · by_cases hre : t'.reruns = []
          · exact (hmt hi hph (onMain_false_of htm) (onMain_true_of hm' (by simpa using hb))
              (by simpa using hch)).elim
          · exact Or.inr (Or.inr hre)
  · rcases hc with h | h | h | ⟨h1, h2, h3⟩ | ⟨h1, h2⟩ | h
    · exact Or.inl (startOwed_of rfl hS.1 hS.2.2.1 h)
    · exact Or.inr (Or.inl (openRunAt_of (fun r hr => hr) rfl hS.1 hS.2.2.1 h))
    · exact Or.inr (Or.inr (Or.inl (hS.phase.trans h)))
    · obtain ⟨h4, h5⟩ := hmerged h2
      exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hS.phase.trans h1, h4, h5.trans h3⟩)))
    · have hph' : phaseAt t' = Merging := hS.phase.trans h1
      have key : t.pullState = PullRequestOpen ∨ t.pullState = PullRequestClosed →
          IdleCarried { s with pullRequest := pr, linked, rows, tasks } t' := by
        intro hoc0
        have hnm : t.pullState ≠ PullRequestMerged := by rcases hoc0 with h | h <;> rw [h] <;> decide
        rcases hoc hoc0 with h4 | h4 | h4
        · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hph', Or.inl h4⟩))))
        · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hph', Or.inr (Or.inl h4)⟩))))
        · by_cases hb : t'.pullMergedIntoIssueBase = true
          · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hph', h4, hb⟩)))
          · have hb' : t'.pullMergedIntoIssueBase = false := by simpa using hb
            by_cases hch : s.closeHeld = true
            · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
                ⟨hph', Or.inr (Or.inr (Or.inl ⟨onMain_true_of h4 hb', hch⟩))⟩))))
            · exact (hmt hi h1 (onMain_false_of hnm) (onMain_true_of h4 hb') (by simpa using hch)).elim
      rcases h2 with h2 | h2 | ⟨h2, h3⟩
      · exact key (Or.inl h2)
      · exact key (Or.inr h2)
      · obtain ⟨hm1, hm2⟩ := merged_of_onMain h2
        obtain ⟨h4, h5⟩ := hmerged hm1
        exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
          ⟨hph', Or.inr (Or.inr (Or.inl ⟨onMain_true_of h4 (h5.trans hm2), h3⟩))⟩))))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (hS.2.2.1.trans h)))))
  · refine heldStart_of (s := s) rfl rfl hS.1 hS.2.2.1 (fun w _ => invalidAgentWait_eq (s := s) rfl rfl ?_ ?_) hi
    · exact C5Frames.taskIndex_ids (ids_of_same hlen hSall) _
    · exact hSall _

/-- GitHub's state keeps every task's history but the merges it leaves the fact to take (`mergeTakes`). -/
theorem ledger_gitHub {P : List (String × Int64)} {s : State} {pr : PullRequest} {linked : List PullRequest}
    {rows : List Row} {tasks : List Task} (h : GitHubWrite s pr rows tasks) (hL : Ledger P s) :
    Ledger ((P ++ mergeTakes s tasks).filter fun p => p ∉ ([] : List (String × Int64)))
      { s with pullRequest := pr, linked, rows, tasks } := by
  obtain ⟨-, -, -, hlen, ht⟩ := h
  have hSall : ∀ k, Same (tasks.getD k default) (s.tasks.getD k default) := by
    intro k
    by_cases hk : k < tasks.length
    · rw [(ht k hk).1]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
    · rw [getD_ge (by omega), getD_ge (by omega)]; exact Same.refl _
  refine ledger_intro (fun u hu => ?_) (fun u hu => ?_) (fun u hu hnot => ?_)
  · obtain ⟨k, hk, rfl⟩ := mem_getD hu
    have hk' : k < tasks.length := hk
    exact (Ledger.passed hL (getD_mem (hlen ▸ hk'))).frame (hSall k)
  · obtain ⟨k, hk, rfl⟩ := mem_getD hu
    have hk' : k < tasks.length := hk
    exact heldOwn_keeps (s := s) (s' := { s with pullRequest := pr, linked, rows, tasks }) rfl rfl rfl
      (C5Frames.taskIndex_ids (ids_of_same hlen hSall) _) (hSall _) (hSall k) (Ledger.held hL (getD_mem (hlen ▸ hk')))
  obtain ⟨hnP, hnM⟩ := not_mem_append_filter hnot
  obtain ⟨k, hk, rfl⟩ := mem_getD hu
  have hk' : k < tasks.length := hk
  have hkl : k < s.tasks.length := hlen ▸ hk'
  have hS := hSall k
  rw [hS.1, hS.2.2.1] at hnP hnM
  exact carried_mono_of (fun _ hx => (not_mem_append_filter hx).1)
    (carried_gitHub hlen hSall hS (ht k hk').2.1 (ht k hk').2.2
      (fun hi hph h1 h2 hch => hnM (mem_mergeTakes hkl hk' hch hi hph h1 h2))
      (Ledger.carried hL (getD_mem hkl) hnP))

/-! ## The end of a run -/

/-- What a task at its merge carries while a stale step runs again there, read after the end of a run that is over:
the run it carried is none the engine ends (`RunOver`: a run of the generation ends only where no task of its id stands
idle at its merge running that step again). -/
theorem rerunCarried_runEnd {s : State} {r : OpenRun} {t : Task} {p : Int64} (hover : RunOver s r)
    (ht : t ∈ s.tasks) (hra : MergeRerunAt t p) (h : MergeRerunCarried s t p) :
    MergeRerunCarried { s with openRuns := s.openRuns.erase r } t p := by
  rcases h with h | ⟨r0, hm, h1, h2, h3⟩ | ⟨i, h1, h2, h3, h4, h5, h6, h7⟩ | hns
  · exact Or.inl h
  · by_cases he : r0 = r
    · subst he
      rcases hover with hne | hall
      · exact absurd h3 hne
      · exact ((hall t ht h1.symm).2 ⟨hra.1, hra.2.1, by rw [h2]; exact hra.2.2⟩).elim
    · exact Or.inr (Or.inl ⟨r0, (List.mem_erase_of_ne he).2 hm, h1, h2, h3⟩)
  · refine Or.inr (Or.inr (Or.inl ⟨i, h1, h2, h3, h4, h5, ?_, h7⟩))
    exact (invalidAgentWait_eq (s := s) (s' := { s with openRuns := s.openRuns.erase r }) rfl rfl rfl
      (Same.refl _)).trans h6
  · -- an end of a run starts nothing
    refine Or.inr (Or.inr (Or.inr fun hs => hns ?_))
    rcases hs with ho | hw | ⟨r0, hm, h1, h2, h3⟩ | hr
    · exact Or.inl ho
    · exact Or.inr (Or.inl hw)
    · exact Or.inr (Or.inr (Or.inl ⟨r0, List.mem_of_mem_erase hm, h1, h2, h3⟩))
    · exact Or.inr (Or.inr (Or.inr hr))

/-- The end of a run that is over keeps every task's history: an idle task whose open run it ends is owed a new start
at that place, and no task at its merge carries in it the stale step that runs again there (`RunOver`). -/
theorem ledger_runEnd {P : List (String × Int64)} {s : State} {r : OpenRun} (hover : RunOver s r)
    (hL : Ledger P s) : Ledger P { s with openRuns := s.openRuns.erase r } := by
  refine ledger_intro (fun u hu => Ledger.passed hL hu)
    (fun u hu => heldOwn_keeps (s := s) rfl rfl rfl rfl (Same.refl _) (Same.refl _) (Ledger.held hL hu))
    (fun u hu hnot => ?_)
  refine carried_keeps_of (s := s) rfl rfl rfl rfl (fun hi hc => ?_)
    (fun _ hp hrc => rerunCarried_runEnd hover hu hp hrc) rfl rfl rfl (Same.refl _) (Same.refl _)
    (SamePull.refl _) (Ledger.carried hL hu hnot)
  obtain ⟨r0, hm, h1, h2, h3⟩ := hc
  by_cases he : r0 = r
  · subst he
    rcases hover with hne | hall
    · exact absurd h3 hne
    · exact Or.inl ((hall u hu h1.symm).1 hi h2.symm)
  · exact Or.inr (Or.inl ⟨r0, (List.mem_erase_of_ne he).2 hm, h1, h2, h3⟩)

/-! ## The start of a run -/

/-- The start of a run gives its task's start: that task runs idle at the step of that place, its merge not one GitHub
already made to main unless the close is held (`startRun`'s premise, on the task's own pull request), and carries the
run the write opens; every other task carries what it carried, the open runs only growing. The write takes the start
it opens out of the list: a task at its merge whose stale step runs again at that place, exempt there before, carries
it in the run the write opens. -/
theorem ledger_startRun {P : List (String × Int64)} {s : State} {r : OpenRun} (hg : r.generation = s.generation)
    (hrun : ∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place →
      t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
        (phaseAt t = Merging → t.pullState = PullRequestMerged →
          t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true ∨ t.reruns ≠ [] ∨ replacedAtMerge t = true) ∧
        (∀ p, MergeRerunAt t p → MergeRerunCarried s t p))
    (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ [(r.task, r.place)]) { s with openRuns := s.openRuns ++ [r] } := by
  refine ledger_intro (fun u hu => Ledger.passed hL hu)
    (fun u hu => heldOwn_keeps (s := s) rfl rfl rfl rfl (Same.refl _) (Same.refl _) (Ledger.held hL hu))
    (fun u hu hnot => ?_)
  by_cases he : u.id = r.task ∧ u.«at» = r.place
  · obtain ⟨hs, hw, hstep, hmerge, hrc⟩ := hrun u hu he.1 he.2
    have hna : u.wait ≠ WaitAgent := by rw [hw]; decide
    refine (carried_iff _ _ u).2 ⟨?_, fun _ hph hpm => hmerge hph hpm,
      fun _ => Or.inr (Or.inl ⟨r, List.mem_append_right _ (List.mem_singleton_self _), he.1.symm, he.2.symm, hg⟩),
      fun _ ha => absurd ha hna, fun p hra _ => ?_⟩
    · unfold Local
      simp [hs, hw, hstep, TaskRunning, TaskPassed, TaskVerifying, TaskDone, WaitAgent, WaitJoin, WaitAttestation,
        WaitVerifying]
    · -- the engine starts a task at its merge only where its first rerun is carried (`EngineWrite.startRun`'s
      -- premise, backed by `afterEntry`); the open runs only grow, so it stays carried
      exact rerunCarried_keep (s := s) (fun o hm => hm) (fun r0 h0 => List.mem_append_left _ h0) rfl rfl
        (fun w _ => invalidAgentWait_eq (s := s) rfl rfl rfl (Same.refl _)) rfl (hrc p hra)
  · have hn : (u.id, u.«at») ∉ P := by
      intro hp
      apply hnot
      simp only [List.append_nil, List.mem_filter, List.mem_singleton, Prod.mk.injEq, decide_eq_true_eq]
      exact ⟨hp, he⟩
    refine carried_reexempt (carried_keeps (s := s) rfl rfl rfl rfl
      (run_kept (fun r0 h0 => List.mem_append_left _ h0) rfl (Same.refl _)) (fun r0 h0 => List.mem_append_left _ h0)
      rfl rfl rfl (Same.refl _) (Same.refl _) (SamePull.refl _) (Ledger.carried hL hu hn)) fun p _ hp hq => ?_
    -- the one start the write takes out of the list is the one it opens: the stale step at `r.place` runs in `r`
    have hpr : u.id = r.task ∧ p = r.place := Classical.byContradiction fun hne => by
      apply hq
      simp only [List.append_nil, List.mem_filter, List.mem_singleton, Prod.mk.injEq, decide_eq_true_eq]
      exact ⟨hp, hne⟩
    exact Or.inr (Or.inl ⟨r, List.mem_append_right _ (List.mem_singleton_self _), hpr.1.symm, hpr.2.symm, hg⟩)

/-! ## Writes of one task -/

/-- A write of the task at index `i`, a task of the state, keeps the history of every other task: with distinct ids,
the task each held start of another task finds stands where it stood. The written task stands at its line's end where
it passed (`hxp`), holds a held start where it waits for its agent (`hxh`), and carries what `hx` gives or is
exempt. -/
theorem ledger_withTask {P E : List (String × Int64)} {s : State} {i : Nat} {x : Task}
    (hN : (s.tasks.map (·.id)).Nodup) (hid : (s.tasks.getD i default).id = x.id) (hi : i < s.tasks.length)
    (hE : ∀ y : String × Int64, y ∉ E → y.1 ≠ x.id → y ∉ P) (hxp : PassedEnd x) (hxh : HeldOwn (withTask s i x) x)
    (hx : (x.id, x.«at») ∉ E → Carried (withTask s i x) x) (hL : Ledger P s) : Ledger E (withTask s i x) := by
  have hother : ∀ m, m < s.tasks.length → i ≠ m →
      (withTask s i x).tasks.getD m default = s.tasks.getD m default ∧
      taskIndex (withTask s i x).tasks (s.tasks.getD m default).id = taskIndex s.tasks (s.tasks.getD m default).id ∧
      Same ((withTask s i x).tasks.getD (taskIndex s.tasks (s.tasks.getD m default).id).1 default)
        (s.tasks.getD (taskIndex s.tasks (s.tasks.getD m default).id).1 default) := by
    intro m hml hmi
    have hget : (withTask s i x).tasks.getD m default = s.tasks.getD m default := getD_set_ne hmi
    refine ⟨hget, C5Frames.taskIndex_ids (C5Frames.map_id_set hid) _, ?_⟩
    rw [C5Frames.taskIndex_nodup hN hml]
    show Same ((withTask s i x).tasks.getD m default) _
    rw [hget]; exact Same.refl _
  refine ledger_intro (fun u hu => ?_) (fun u hu => ?_) (fun u hu hnot => ?_)
  · obtain ⟨m, hm, rfl⟩ := mem_getD hu
    have hml : m < s.tasks.length := by simpa [withTask] using hm
    by_cases hmi : i = m
    · subst hmi
      have hget : (withTask s i x).tasks.getD i default = x := C5Frames.getD_set_self hml
      rw [hget]; exact hxp
    · rw [(hother m hml hmi).1]; exact Ledger.passed hL (getD_mem hml)
  · obtain ⟨m, hm, rfl⟩ := mem_getD hu
    have hml : m < s.tasks.length := by simpa [withTask] using hm
    by_cases hmi : i = m
    · subst hmi
      have hget : (withTask s i x).tasks.getD i default = x := C5Frames.getD_set_self hml
      rw [hget]; exact hxh
    · obtain ⟨hget, hidx, hfound⟩ := hother m hml hmi
      rw [hget]
      exact heldOwn_keeps (s := s) rfl rfl rfl hidx hfound (Same.refl _) (Ledger.held hL (getD_mem hml))
  obtain ⟨m, hm, rfl⟩ := mem_getD hu
  have hml : m < s.tasks.length := by simpa [withTask] using hm
  by_cases hmi : i = m
  · subst hmi
    have hget : (withTask s i x).tasks.getD i default = x := C5Frames.getD_set_self hml
    rw [hget] at hnot ⊢
    exact (hx hnot).ex
  · obtain ⟨hget, hidx, hfound⟩ := hother m hml hmi
    rw [hget] at hnot ⊢
    have hne : (s.tasks.getD m default).id ≠ x.id := by
      rw [← hid]; intro h
      have h1 := C5Frames.taskIndex_nodup hN hml
      rw [h, C5Frames.taskIndex_nodup hN hi] at h1
      exact hmi (Prod.mk.inj h1).1
    have hn : ((s.tasks.getD m default).id, (s.tasks.getD m default).«at») ∉ P := hE _ hnot hne
    exact CarriedEx.mono (carried_keeps (s := s) rfl rfl rfl rfl (run_kept (fun _ h0 => h0) rfl (Same.refl _))
      (fun _ h0 => h0) rfl rfl hidx hfound (Same.refl _) (SamePull.refl _) (Ledger.carried hL (getD_mem hml) hn))
      fun _ hp => Classical.byContradiction fun hq => hE _ hq hne hp

/-- The answer of a join ends the task's wait for it and leaves its start owed: the task is exempt. -/
theorem ledger_joinAnswer {P : List (String × Int64)} {s : State} {i : Nat} {head : String} {inputs : List Input}
    (hN : (s.tasks.map (·.id)).Nodup) (hj : (s.tasks.getD i default).wait = WaitJoin) (hL : Ledger P s) :
    Ledger ((P ++ [((s.tasks.getD i default).id, (s.tasks.getD i default).«at»)]).filter fun p =>
        p ∉ ([] : List (String × Int64)))
      (withTask s i { (s.tasks.getD i default) with wait := "", joinedHead := head, joinedInputs := inputs }) := by
  have hi : i < s.tasks.length := by
    rcases Nat.lt_or_ge i s.tasks.length with h | h
    · exact h
    · rw [getD_ge h] at hj
      exact absurd hj (by decide)
  exact ledger_withTask hN rfl hi (fun _ hy _ => (not_mem_append_filter hy).1)
    ((Ledger.passed hL (getD_mem hi)).frame ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩)
    (heldOwn_of_ne (show ("" : String) ≠ WaitAgent by decide))
    (fun h => absurd (List.mem_singleton_self _) (not_mem_append_filter h).2) hL

private theorem local_finished {a : Bool} {t : Task} (hst : t.state = TaskVerifying ∨ t.state = TaskDone)
    (hw : t.wait = "") : Local a t := by
  unfold Local
  rcases hst with h | h <;>
    simp [h, hw, TaskRunning, TaskPassed, TaskVerifying, TaskDone, WaitAgent, WaitJoin, WaitAttestation, WaitVerifying]

/-- `Carried` is `CarriedEx` with no start in progress. -/
theorem carried_of_nil {s : State} {t : Task} (h : CarriedEx [] s t) : Carried s t :=
  h.carried fun _ _ => List.not_mem_nil

/-- A task that is verifying or done and waits for nothing carries what it must. -/
theorem carried_done {s : State} {t : Task} (hd : isDone t = true) (hw : t.wait = "") : Carried s t := by
  have hst : t.state = TaskVerifying ∨ t.state = TaskDone := by
    unfold isDone at hd; simpa using hd
  have hr : t.state ≠ TaskRunning := by rcases hst with h | h <;> rw [h] <;> decide
  exact carried_of_nil ((carried_iff [] s t).2 ⟨local_finished hst hw, fun h => absurd h.1 hr,
    fun h => absurd h.1 hr, fun h => absurd h hr, fun _ hra _ => absurd hra.1.1 hr⟩)

theorem running_not_finished {t : Task} (h : t.state = TaskRunning) : Finished t = false := by
  unfold Finished inputDone isDone standsOnMain stepsPassed
  simp [h, TaskRunning, TaskVerifying, TaskDone, TaskPassed]

theorem done_finished {t : Task} (h : isDone t = true) : Finished t = true := by
  unfold Finished inputDone; simp [h]

/-- The engine's move of a task: to verifying or done, waiting for nothing, which carries what it must; or to a step
where it runs, whose start it leaves owed. The moved task keeps its id, so every other task stands as it stood. -/
theorem ledger_engineMove {P : List (String × Int64)} {s : State} {i : Nat} {t : Task}
    (hN : (s.tasks.map (·.id)).Nodup) (hi : i < s.tasks.length) (hid : t.id = (s.tasks.getD i default).id)
    (hcase : isDone t = true ∧ t.wait = "" ∨ t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true)
    (hL : Ledger P s) :
    Ledger ((P ++ if Finished t = true then [] else [(t.id, t.«at»)]).filter fun p =>
      p ∉ if Finished t = true then [((s.tasks.getD i default).id, (s.tasks.getD i default).«at»)] else [])
      (withTask s i t) := by
  rcases hcase with ⟨hd, hw⟩ | ⟨hr, hw, -⟩
  · have hnp : t.state ≠ TaskPassed := by
      unfold isDone at hd
      intro hp; rw [hp] at hd; exact absurd hd (by decide)
    simp only [done_finished hd, ↓reduceIte, List.append_nil]
    refine ledger_withTask hN hid.symm hi (fun y hy hne hp => hy ?_) (passedEnd_of_ne hnp)
      (heldOwn_of_ne (by rw [hw]; decide)) (fun _ => carried_done hd hw) hL
    refine List.mem_filter.2 ⟨hp, ?_⟩
    simp only [List.mem_singleton, decide_eq_true_eq]
    intro he; apply hne; rw [he, hid]
  · have hnp : t.state ≠ TaskPassed := by rw [hr]; decide
    simp only [running_not_finished hr, Bool.false_eq_true, ↓reduceIte]
    exact ledger_withTask hN hid.symm hi (fun _ hy _ => (not_mem_append_filter hy).1) (passedEnd_of_ne hnp)
      (heldOwn_of_ne (by rw [hw]; decide)) (fun h => absurd (List.mem_singleton_self _) (not_mem_append_filter h).2)
      hL

/-- A held start of a task of the state, with distinct ids, stands at a step of its task's line: `invalidAgentWait`
keeps only a wait whose step its task's line still has (`staleWait_eq`, `WantsWait`). -/
theorem heldStart_step {s : State} {t : Task} {i : Nat} (hN : (s.tasks.map (·.id)).Nodup) (ht : t ∈ s.tasks)
    (h : HeldStart s t i) : (stepAt t t.«at»).2 = true := by
  obtain ⟨-, hid, hpl, hg, -, hv, -⟩ := h
  obtain ⟨k, hk, rfl⟩ := mem_getD ht
  have hidx : taskIndex s.tasks (s.agentWaiters.getD i default).task = (k, true) := by
    rw [hid]; exact C5Frames.taskIndex_nodup hN hk
  rw [← staleWait_eq] at hv
  unfold staleWait at hv
  rw [ite_eq_right (show ¬ ((s.agentWaiters.getD i default).generation ≠ s.generation) from fun hne => hne hg),
    taskWithId_eq, hidx] at hv
  simp only [↓reduceIte] at hv
  by_cases hk2 : KeepsWaitAt (s.tasks.getD k default) (s.agentWaiters.getD i default).place
  · rw [ite_eq_right (not_not_intro hk2)] at hv
    by_cases hw : WantsWait s (s.tasks.getD k default) (s.agentWaiters.getD i default)
    · rw [← hpl]; exact hw.1
    · rw [ite_eq_left hw] at hv; exact absurd hv (by decide)
  · rw [ite_eq_left hk2] at hv; exact absurd hv (by decide)

/-- A task waiting for its agent on a held start stands at no merge, where no held start is a merge's
(`NoMergeWaits`): the held start's validity reads its start's phase as the phase of the step at the task's place
(`invalidAgentWait`, `WantsWait`). -/
theorem heldStart_phase {s : State} {t : Task} {i : Nat} (hN : (s.tasks.map (·.id)).Nodup) (ht : t ∈ s.tasks)
    (hM : NoMergeWaits s) (h : HeldStart s t i) : phaseAt t ≠ Merging := by
  obtain ⟨hi, hid, hpl, hg, hep, hv, -⟩ := h
  obtain ⟨k, hk, rfl⟩ := mem_getD ht
  have hidx : taskIndex s.tasks (s.agentWaiters.getD i default).task = (k, true) := by
    rw [hid]; exact C5Frames.taskIndex_nodup hN hk
  have hwm : s.agentWaiters.getD i default ∈ s.agentWaiters := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
    exact List.getElem_mem hi
  rw [← staleWait_eq] at hv
  unfold staleWait at hv
  rw [ite_eq_right (show ¬ ((s.agentWaiters.getD i default).generation ≠ s.generation) from fun hne => hne hg),
    taskWithId_eq, hidx] at hv
  simp only [↓reduceIte] at hv
  by_cases hk2 : KeepsWaitAt (s.tasks.getD k default) (s.agentWaiters.getD i default).place
  · rw [ite_eq_right (not_not_intro hk2)] at hv
    by_cases hw : WantsWait s (s.tasks.getD k default) (s.agentWaiters.getD i default)
    · have hph := (hw.2.2.2 hep).2.2.2.2.2.2
      unfold phaseAt
      rw [← hpl, ← hph]
      exact hM _ hwm
    · rw [ite_eq_left hw] at hv; exact absurd hv (by decide)
  · rw [ite_eq_left hk2] at hv; exact absurd hv (by decide)

/-! ## A re-admission that carries the plan -/

/-- A carried wait is no wait for an agent (`carriedWait`). -/
theorem carriedWait_ne (w : String) : carriedWait w ≠ WaitAgent := by
  unfold carriedWait
  split
  · decide
  · assumption

theorem carriedWait_of_ne {w : String} (h : w ≠ WaitAgent) : carriedWait w = w := by
  unfold carriedWait; exact ite_eq_right h

theorem carriedWait_agent : carriedWait WaitAgent = "" := by
  unfold carriedWait; exact ite_eq_left rfl

/-- p-guarantee-reach PR-9's configuration after a re-admission that carries the plan (the stall list's row "A carried
running task idle at a step with nothing owed after a re-admission"): a running task idle at a step that carries nothing
in the new generation (no start owed, no open run of the generation, no acceptance or merge it carries,
`IdleCarried`). On #10082 the re-admission owes nothing (Main 2026-12-18) and ends every wait for an agent
(`Readmitted`, `record/plan.go:1579-1583`), so such a task waits for admission's next promotion pass, which the copy
does not model. -/
def ReadmitStalls (s' : State) : Prop :=
  ∃ t ∈ s'.tasks, Idle t ∧ (stepAt t t.«at»).2 = true ∧ ¬ IdleCarried s' t

/-- A re-admission outside PR-9's configuration keeps every task's history: each task keeps its fields but its own pull
request, which the re-admission merges nowhere new, so a merge it carried stays held, and its wait for its agent, which
the re-admission ends. A running task idle at a step carries its history in the new generation (`ReadmitStalls`
false). A task that waited for its agent held a held start before the re-admission, so it stands at a step
(`heldStart_step`) that is no merge (`heldStart_phase`: no held start is a merge's, `NoMergeWaits`), and is now idle
there, with nothing of its merge to carry. Every other task keeps what it carried, one that has not started that. No
task waits for its agent after the re-admission, so none needs a held start. -/
theorem ledger_readmit {P : List (String × Int64)} {s s' : State} (hN : (s.tasks.map (·.id)).Nodup)
    (hM : NoMergeWaits s) (h : Readmitted s s') (hst : ¬ ReadmitStalls s') (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64))) s' := by
  obtain ⟨-, hruns, hlen, ht, hwr, hs'⟩ := h
  have hpart : ∀ k, k < s.tasks.length →
      (s'.tasks.getD k default).id = (s.tasks.getD k default).id ∧
      (s'.tasks.getD k default).line = (s.tasks.getD k default).line ∧
      (s'.tasks.getD k default).«at» = (s.tasks.getD k default).«at» ∧
      (s'.tasks.getD k default).state = (s.tasks.getD k default).state ∧
      (s'.tasks.getD k default).wait = carriedWait (s.tasks.getD k default).wait ∧
      (s'.tasks.getD k default).ownersRetro = (s.tasks.getD k default).ownersRetro ∧
      (s'.tasks.getD k default).reruns = (s.tasks.getD k default).reruns ∧
      ((s'.tasks.getD k default).pullState = PullRequestMerged →
        (s.tasks.getD k default).pullState = PullRequestMerged ∧
          (s'.tasks.getD k default).pullMergedIntoIssueBase = (s.tasks.getD k default).pullMergedIntoIssueBase) := by
    intro k hk
    have he := ht k hk
    dsimp only at he
    have h1 := congrArg Task.id he.1
    have h2 := congrArg Task.line he.1
    have h3 := congrArg Task.«at» he.1
    have h4 := congrArg Task.state he.1
    have h5 := congrArg Task.wait he.1
    have h6 := congrArg Task.ownersRetro he.1
    have h7 := congrArg Task.reruns he.1
    exact ⟨h1, h2, h3, h4, h5, h6, h7, he.2⟩
  have hat : s'.attests = s.attests := by rw [hs']
  have hcl : s'.closeHeld = s.closeHeld := by rw [hs']
  have hown : s'.owed = s.owed := by rw [hs']
  -- an idle task at a step of `s'` carries its history there
  have hidleC : ∀ u ∈ s'.tasks, Idle u → (stepAt u u.«at»).2 = true → IdleCarried s' u := fun u hu hi hs =>
    Classical.byContradiction fun hn => hst ⟨u, hu, hi, hs, hn⟩
  refine ledger_intro (fun u hu => ?_) (fun u hu => heldOwn_of_ne ?_) (fun u hu hnot => ?_)
  · obtain ⟨k, hk, rfl⟩ := mem_getD hu
    obtain ⟨-, hl, hpl, hstt, -, -, -, -⟩ := hpart k (hlen ▸ hk)
    have hP := Ledger.passed hL (getD_mem (hlen ▸ hk))
    unfold PassedEnd at *
    rw [hstt, hl, hpl]
    exact hP
  · obtain ⟨k, hk, rfl⟩ := mem_getD hu
    rw [(hpart k (hlen ▸ hk)).2.2.2.2.1]
    exact carriedWait_ne _
  have hnP := (not_mem_append_filter hnot).1
  obtain ⟨k, hk, rfl⟩ := mem_getD hu
  have hkl : k < s.tasks.length := hlen ▸ hk
  obtain ⟨hid, hl, hpl, hstt, hw, hor, hrr, hm⟩ := hpart k hkl
  rw [hid, hpl] at hnP
  have hC := Ledger.carried hL (getD_mem hkl) hnP
  by_cases hwa : (s.tasks.getD k default).wait = WaitAgent
  · -- it waited for its agent: now idle at that step, which is no merge
    have hr : (s.tasks.getD k default).state = TaskRunning := by
      rcases ((carried_iff _ s _).1 hC).1.2.1 with h0 | ⟨hr, -⟩ | ⟨-, hv⟩
      · rw [hwa] at h0; exact absurd h0 (by decide)
      · exact hr
      · rw [hwa] at hv; exact absurd hv (by decide)
    obtain ⟨i, hi⟩ := (Ledger.held hL (getD_mem hkl)) hr hwa
    have hr' : (s'.tasks.getD k default).state = TaskRunning := hstt.trans hr
    have hw' : (s'.tasks.getD k default).wait = "" := by rw [hw, hwa, carriedWait_agent]
    have hs' : (stepAt (s'.tasks.getD k default) (s'.tasks.getD k default).«at»).2 = true := by
      rw [stepAt_line hl, hpl]; exact heldStart_step hN (getD_mem hkl) hi
    have hph : phaseAt (s'.tasks.getD k default) ≠ Merging := by
      unfold phaseAt; rw [stepAt_line hl, hpl]; exact heldStart_phase hN (getD_mem hkl) hM hi
    refine (carried_iff _ s' _).2
      ⟨⟨Or.inl hr', Or.inl hw', fun _ => Or.inl hs', fun h => ?_, fun h => ?_, fun h => ?_⟩,
      fun _ hm' => absurd hm' hph, fun hi' => hidleC _ hu hi' hs', fun _ ha => absurd ha (by rw [hw']; decide),
      fun _ hra _ => absurd hra.2.1 hph⟩
    · rcases h with h | h | h
      · rw [hr'] at h; exact absurd h (by decide)
      · rw [hw'] at h; exact absurd h (by decide)
      · rw [hw'] at h; exact absurd h (by decide)
    · rw [hr'] at h; exact absurd h (by decide)
    · rcases h with h | ⟨-, h⟩
      · rw [hw'] at h; exact absurd h (by decide)
      · rw [hw'] at h; exact absurd h (by decide)
  have hS : Same (s'.tasks.getD k default) (s.tasks.getD k default) :=
    ⟨hid, hl, hpl, hstt, hw.trans (carriedWait_of_ne hwa), hor, hrr⟩
  have hLoc : Local s.attests (s'.tasks.getD k default) := ((carried_iff _ s _).1 hC).1.frame hS
  refine carried_mono_of (fun _ hx => (not_mem_append_filter hx).1)
    (carried_frame (s := s) hS hat (fun _ _ hmh => ?_) (fun hi _ => ?_) (fun _ ha _ => absurd ha hwa)
      (fun p hp hrc => ?_) hC)
  · intro hum
    obtain ⟨htm, hb⟩ := hm hum
    rw [hb, hcl, hrr]; exact hmh htm
  · have hi' := hS.idle.2 hi
    rcases hLoc.running hi'.1 with hs | ⟨h0, -⟩
    · exact hidleC _ hu hi' hs
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr h0))))
  · -- a re-admission starts nothing of the new generation but an owed start, which carries the rerun; otherwise the
    -- next settle starts it (`oweCarriedReruns`, Go 2938dfa5): the held starts read again are of earlier generations
    -- (`WaitersReadAgain`), the open runs kept are the old ones, and no run is raised in the new generation
    by_cases hob : MergeRerunOwed s' (s'.tasks.getD k default) p
    · exact Or.inl hob
    · by_cases hrun : ∃ r ∈ s'.openRuns, r.task = (s'.tasks.getD k default).id ∧ r.place = p ∧
          r.generation = s'.generation
      · exact Or.inr (Or.inl hrun)
      · refine Or.inr (Or.inr (Or.inr fun hs => ?_))
        rcases hs with ho | ⟨w, hm, h1, -, -⟩ | ⟨r, hm, h1, h2, h3⟩ | ⟨r, hm, -⟩
        · exact hob ho
        · exact (hwr w hm).1 h1
        · exact hrun ⟨r, hm, h2, h3, h1⟩
        · rw [hruns] at hm; exact absurd hm (List.not_mem_nil)

/-! ## A re-admission that does not carry the plan, and the first step's plan -/

theorem stepAt_zero (t : Task) : stepAt t 0 = (default, false) := by
  unfold stepAt; simp

/-- A task that has not started (running at place 0, waiting for nothing) carries what it must in any state: it stands
at no step, so it is at no merge, waits for no agent, and carries that it has not started (`IdleCarried`). -/
theorem carried_unstarted {s : State} {t : Task} (h : Unstarted t) : Carried s t := by
  obtain ⟨hs, hw, h0⟩ := h
  have hna : t.wait ≠ WaitAgent := by rw [hw]; decide
  have hph : phaseAt t ≠ Merging := by
    unfold phaseAt; rw [h0, stepAt_zero]; decide
  refine carried_of_nil ((carried_iff [] s t).2 ⟨?_, fun _ hm => absurd hm hph,
    fun _ => Or.inr (Or.inr (Or.inr (Or.inr (Or.inr h0)))), fun _ ha => absurd ha hna,
    fun _ hra _ => absurd hra.2.1 hph⟩)
  unfold Local
  simp [hs, hw, h0, TaskRunning, TaskPassed, TaskVerifying, TaskDone, WaitAgent, WaitJoin, WaitAttestation,
    WaitVerifying]

/-- A state whose every task has not started keeps every task's history, whatever starts the fact still owes: each task
carries what it must (`carried_unstarted`), none passed, and none waits for its agent. -/
theorem ledger_unstarted {E : List (String × Int64)} {s : State} (hU : ∀ u ∈ s.tasks, Unstarted u) : Ledger E s :=
  ledger_intro (fun u hu => passedEnd_of_ne (by rw [(hU u hu).1]; decide))
    (fun u hu => heldOwn_of_ne (by rw [(hU u hu).2.1]; decide)) (fun u hu _ => (carried_unstarted (hU u hu)).ex)

/-- A re-admission that does not carry the plan leaves its generation's one task unstarted (`NoPlanTask`); the held
starts of the old generations it keeps are read by no unstarted task, which waits for no agent. -/
theorem ledger_readmitFresh {E : List (String × Int64)} {s s' : State} (h : ReadmittedFresh s s') : Ledger E s' :=
  ledger_unstarted fun u hu => (h.2.2.1 u hu).unstarted

/-- The first step's write of the plan leaves every task unstarted. -/
theorem ledger_firstPlan {E : List (String × Int64)} {s s' : State} (h : FirstPlan s s') : Ledger E s' :=
  ledger_unstarted fun u hu => (h.2.1 u hu).1

/-- The run's row a first start writes leaves every task unstarted, its line the plan's or walking the retro beside the
merge. -/
theorem runStarted_unstarted {s s' : State} (h : RunStarted s s') : ∀ u ∈ s'.tasks, Unstarted u := by
  obtain ⟨hU, hlen, ht, -⟩ := h
  intro u hu
  obtain ⟨k, hk, rfl⟩ := mem_getD hu
  have he := (ht k (hlen ▸ hk)).1
  have hu0 := hU _ (getD_mem (hlen ▸ hk))
  have h1 := congrArg Task.state he
  have h2 := congrArg Task.wait he
  have h3 := congrArg Task.«at» he
  exact ⟨h1.trans hu0.1, h2.trans hu0.2.1, h3.trans hu0.2.2⟩

theorem ledger_runStarted {E : List (String × Int64)} {s s' : State} (h : RunStarted s s') : Ledger E s' :=
  ledger_unstarted (runStarted_unstarted h)

/-- Every write among the close's engine acts (`CloseAct`, `Fact.lean`) keeps the held starts, so no held start becomes
a merge's (`NoMergeWaits`); the close's events are core events, which keep it (`ProgressEntry.waitAgent_keeps`). -/
theorem closeAct_noMergeWaits {s s' : State} (h : CloseAct s (.write s')) (hm : NoMergeWaits s) :
    NoMergeWaits s' := by
  cases h <;> exact hm

/-! ## The writes of a ready task's start (the close's `startReady`) -/

/-- A ready task's start that waits for its join leaves the task carrying what it must in any state: it runs at its
first step waiting for its join, so it is no idle task, holds no held start and neither passed nor attests (M5 reads
it). -/
theorem carried_joinWaiting {s : State} {t : Task} (hu : Unstarted t) (hs : (stepAt t 1).2 = true) :
    Carried s (joinWaiting t) := by
  have hw : (joinWaiting t).wait = WaitJoin := rfl
  have hr : (joinWaiting t).state = TaskRunning := hu.1
  have hni : ¬ Idle (joinWaiting t) := fun h => absurd (h.2.symm.trans hw) (by decide)
  refine carried_of_nil ((carried_iff [] s _).2 ⟨?_, fun h => absurd h hni, fun h => absurd h hni,
    fun _ h => absurd (h.symm.trans hw) (by decide), fun _ hra _ => absurd hra.1 hni⟩)
  refine ⟨Or.inl hr, Or.inr (Or.inl ⟨hr, Or.inr (Or.inl hw)⟩), fun _ => Or.inl hs, fun h => ?_, fun h => ?_,
    fun h => ?_⟩
  · rcases h with h | h | h
    · exact absurd (hr.symm.trans h) (by decide)
    · exact absurd (hw.symm.trans h) (by decide)
    · exact absurd (hw.symm.trans h) (by decide)
  · exact absurd (hr.symm.trans h) (by decide)
  · rcases h with h | ⟨-, h⟩
    · exact absurd (hw.symm.trans h) (by decide)
    · exact absurd (hw.symm.trans h) (by decide)

/-- The start of a ready task that waits for its join keeps every task's history: the task carries its wait for the
join (`carried_joinWaiting`), and every other task stands as it stood. -/
theorem ledger_readyJoin {P : List (String × Int64)} {s : State} {i : Nat} (hN : (s.tasks.map (·.id)).Nodup)
    (hi : i < s.tasks.length) (hu : Unstarted (s.tasks.getD i default))
    (hs : (stepAt (s.tasks.getD i default) 1).2 = true) (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64)))
      (withTask s i (joinWaiting (s.tasks.getD i default))) :=
  ledger_withTask hN rfl hi (fun _ hy _ => (not_mem_append_filter hy).1)
    (passedEnd_of_ne fun hp => absurd (hu.1.symm.trans hp) (by decide))
    (heldOwn_of_ne fun h => (show WaitJoin ≠ WaitAgent by decide) h)
    (fun _ => carried_joinWaiting hu hs) hL

/-- The task a write puts at index `i` stands in the state it leaves. -/
theorem mem_withTask {s : State} {i : Nat} {t : Task} (hi : i < s.tasks.length) : t ∈ (withTask s i t).tasks := by
  unfold withTask
  exact List.mem_iff_getElem.2 ⟨i, by simpa using hi, by simp⟩

/-- A state with a held task, or one held for its children or awaiting them, does not meet `NoHolds`. -/
theorem not_noHolds_of_mem {s : State} {t : Task} (ht : t ∈ s.tasks)
    (h : t.state = TaskHeld ∨ t.state = TaskHeldForChildren ∨ t.state = TaskAwaitingChildren) : ¬ NoHolds s := by
  intro hn
  obtain ⟨h1, h2, h3, -⟩ := hn.2.2.2.2.1 t ht
  rcases h with h | h | h
  · exact h1 h
  · exact h2 h
  · exact h3 h

/-! ## The review handler and the settle of a review round

The engine's review moves follow Go's `transition` (`ReviewHandler.lean`): they write no owed start, no run, no held
start, no occupant of the core's and no task's own pull request, and hand each moved task's start off to the fact
(`handedOff`). Each task such a write leaves is the task it was, field by field; a task that carries what it must in
any state (`Settled`); or a task idle at a step (`MovedTask`, `Moves`). Since S3 each keeps its reruns and whether the
owner runs its retro, which `Carried` reads at an idle task's merge (`MergeRerunCarried`, `invalidAgentWait`). -/

/-- A task that carries what it must in any state of a plan that attests as `a` says: `Local`, and neither idle nor
waiting for its agent, so it reads no history and no held start. -/
def Settled (a : Bool) (t : Task) : Prop := Local a t ∧ ¬ Idle t ∧ t.wait ≠ WaitAgent

/-- What a review write makes of the task `t` at an index: a task of its id, line and own pull request that agrees with
it field by field, one that carries what it must in any state, or one that runs idle at a step. Restated for S3 (main's
form: `t'.id = t.id ∧ t'.line = t.line ∧ SamePull t' t ∧ (…)`): the task also keeps whether the owner runs its retro and
its reruns, which `Carried` reads since S3 at an idle task's merge (`carried_idle`); no review write writes either. -/
def MovedTask (a : Bool) (t' t : Task) : Prop :=
  t'.id = t.id ∧ t'.line = t.line ∧ SamePull t' t ∧ t'.ownersRetro = t.ownersRetro ∧ t'.reruns = t.reruns ∧
    (Same t' t ∨ Settled a t' ∨ Idle t' ∧ (stepAt t' t'.«at»).2 = true)

theorem Same.trans {a b c : Task} (h1 : Same a b) (h2 : Same b c) : Same a c :=
  ⟨h1.1.trans h2.1, h1.2.1.trans h2.2.1, h1.2.2.1.trans h2.2.2.1, h1.2.2.2.1.trans h2.2.2.2.1,
    h1.2.2.2.2.1.trans h2.2.2.2.2.1, h1.2.2.2.2.2.1.trans h2.2.2.2.2.2.1, h1.2.2.2.2.2.2.trans h2.2.2.2.2.2.2⟩

theorem SamePull.trans {a b c : Task} (h1 : SamePull a b) (h2 : SamePull b c) : SamePull a c :=
  ⟨h1.1.trans h2.1, h1.2.1.trans h2.2.1, h1.2.2.1.trans h2.2.2.1, h1.2.2.2.trans h2.2.2.2⟩

theorem Settled.frame {a : Bool} {t' t : Task} (hT : Same t' t) (h : Settled a t) : Settled a t' :=
  ⟨h.1.frame hT, fun hi => h.2.1 (hT.idle.1 hi), by rw [hT.2.2.2.2.1]; exact h.2.2⟩

theorem MovedTask.refl (a : Bool) (t : Task) : MovedTask a t t :=
  ⟨rfl, rfl, SamePull.refl t, rfl, rfl, Or.inl (Same.refl t)⟩

theorem MovedTask.trans {a : Bool} {z y x : Task} (h1 : MovedTask a z y) (h2 : MovedTask a y x) :
    MovedTask a z x := by
  refine ⟨h1.1.trans h2.1, h1.2.1.trans h2.2.1, h1.2.2.1.trans h2.2.2.1, h1.2.2.2.1.trans h2.2.2.2.1,
    h1.2.2.2.2.1.trans h2.2.2.2.2.1, ?_⟩
  rcases h1.2.2.2.2.2 with h | h | h
  · rcases h2.2.2.2.2.2 with h' | h' | ⟨hi, hs⟩
    · exact Or.inl (h.trans h')
    · exact Or.inr (Or.inl (h'.frame h))
    · refine Or.inr (Or.inr ⟨h.idle.2 hi, ?_⟩)
      rw [stepAt_line h.2.1, h.2.2.1]
      exact hs
  · exact Or.inr (Or.inl h)
  · exact Or.inr (Or.inr h)

/-- A task verifying or done that waits for nothing is settled. -/
theorem settled_finished {a : Bool} {t : Task} (hd : t.state = TaskDone ∨ t.state = TaskVerifying)
    (hw : t.wait = "") : Settled a t := by
  have hr : t.state ≠ TaskRunning := by rcases hd with h | h <;> rw [h] <;> decide
  exact ⟨local_finished (hd.elim Or.inr Or.inl) hw, fun h => hr h.1, by rw [hw]; decide⟩

/-- A task passed at its line's end, waiting for nothing, on a plan that attests, is settled. -/
theorem settled_passed {a : Bool} {t : Task} (hp : t.state = TaskPassed) (hw : t.wait = "") (ha : a = true)
    (hend : Int64.ofNat t.line.length < t.«at» + 1) (hlen : 0 < t.line.length) : Settled a t := by
  have hr : t.state ≠ TaskRunning := by rw [hp]; decide
  have hwa : t.wait ≠ WaitAttestation := by rw [hw]; decide
  exact ⟨⟨Or.inr (Or.inl hp), Or.inl hw, fun h => absurd h hr, fun _ => ha, fun _ => ⟨hend, hlen⟩,
    fun h => absurd h (not_or.2 ⟨hwa, fun h' => hr h'.1⟩)⟩, fun h => hr h.1, by rw [hw]; decide⟩

/-- A task running at a step and waiting for its attestation, on a plan that attests, is settled where it merges if
it implements. -/
theorem settled_waiting {a : Bool} {t : Task} (hr : t.state = TaskRunning) (hw : t.wait = WaitAttestation)
    (hs : (stepAt t t.«at»).2 = true) (ha : a = true) (hm : implements t = true → merges t = true) :
    Settled a t := by
  have hp : t.state ≠ TaskPassed := by rw [hr]; decide
  exact ⟨⟨Or.inl hr, Or.inr (Or.inl ⟨hr, Or.inr (Or.inr hw)⟩), fun _ => Or.inl hs, fun _ => ha,
    fun h => absurd h hp, fun _ => hm⟩, fun h => by rw [h.2] at hw; exact absurd hw (by decide), by rw [hw]; decide⟩

/-- The fields outside the tasks that `Carried` and a held start read, the same in `x` as in `s`. Restated for S3
(main's form ends at `closeHeld`): with the runs, which the stale steps a task runs again at its merge read
(`MergeRerunCarried`'s `RerunStarted`). -/
def Frame (s x : State) : Prop :=
  x.generation = s.generation ∧ x.ownArchitect = s.ownArchitect ∧ x.attests = s.attests ∧ x.owed = s.owed ∧
    x.openRuns = s.openRuns ∧ x.agentWaiters = s.agentWaiters ∧ x.closeHeld = s.closeHeld ∧ x.runs = s.runs

theorem Frame.refl (s : State) : Frame s s := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem Frame.trans {s x y : State} (h1 : Frame s x) (h2 : Frame x y) : Frame s y := by
  obtain ⟨a1, a2, a3, a4, a5, a6, a7, a8⟩ := h1
  obtain ⟨b1, b2, b3, b4, b5, b6, b7, b8⟩ := h2
  exact ⟨b1.trans a1, b2.trans a2, b3.trans a3, b4.trans a4, b5.trans a5, b6.trans a6, b7.trans a7, b8.trans a8⟩

/-- Proves `Frame x y` where `y` writes no field of it. -/
macro "frame_rfl" : tactic => `(tactic| exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩)

/-- What a review write keeps of the state it starts from, `s`: every field outside the tasks `Carried` reads, the
number of tasks, and each task as `MovedTask` says. -/
structure Moves (s x : State) : Prop where
  frame : Frame s x
  len : x.tasks.length = s.tasks.length
  tasks : ∀ k, MovedTask s.attests (x.tasks.getD k default) (s.tasks.getD k default)

theorem Moves.refl (s : State) : Moves s s := ⟨Frame.refl s, rfl, fun _ => MovedTask.refl _ _⟩

theorem Moves.trans {s x y : State} (h1 : Moves s x) (h2 : Moves x y) : Moves s y := by
  refine ⟨h1.frame.trans h2.frame, h2.len.trans h1.len, fun k => ?_⟩
  have h := h2.tasks k
  rw [h1.frame.2.2.1] at h
  exact h.trans (h1.tasks k)

/-- A write of no task and no field of `Frame`. -/
theorem Moves.congr {s x y : State} (h : Moves s x) (hf : Frame x y) (ht : y.tasks = x.tasks) : Moves s y :=
  h.trans ⟨hf, by rw [ht], fun _ => by rw [ht]; exact MovedTask.refl _ _⟩

/-- A write of one task, `v` at index `i`, and of no field of `Frame`. -/
theorem Moves.put {s x y : State} {i : Nat} {v : Task} (h : Moves s x) (hf : Frame x y)
    (ht : y.tasks = putTask x.tasks i v) (hv : MovedTask x.attests v (x.tasks.getD i default)) : Moves s y := by
  refine h.trans ⟨hf, by rw [ht]; simp [putTask], fun k => ?_⟩
  rw [ht]
  show MovedTask x.attests ((x.tasks.set i v).getD k default) (x.tasks.getD k default)
  by_cases hik : i = k
  · subst hik
    by_cases hlt : i < x.tasks.length
    · rw [C5Frames.getD_set_self hlt]; exact hv
    · rw [getD_ge (by simp; omega), getD_ge (by omega)]; exact MovedTask.refl _ _
  · rw [getD_set_ne hik]; exact MovedTask.refl _ _

/-- A write of the evidence alone. -/
theorem Moves.evidence {s : State} {a b : Stepping} (h : Moves s a.s) (he : EvidenceOnly a b) : Moves s b.s := by
  rw [he.2]
  exact h.congr (by frame_rfl) rfl

theorem Moves.arrived {s : State} {y : Stepping} (h : Moves s y.s) : Moves s (arrived y).s :=
  h.congr (by frame_rfl) rfl

/-- A review consumed writes `movedAt` alone (`seeReview`). -/
theorem Moves.seeReview {s : State} {y : Stepping} (h : Moves s y.s) (v : ReviewFact) :
    Moves s (Workflow.seeReview y v).s := by
  unfold Workflow.seeReview
  split
  · exact h.congr (by frame_rfl) rfl
  · exact h

theorem seeReview_tasks (y : Stepping) (v : ReviewFact) : (seeReview y v).s.tasks = y.s.tasks := by
  unfold seeReview
  split <;> rfl

theorem Moves.mem {s x : State} (h : Moves s x) {t' : Task} (ht : t' ∈ x.tasks) :
    ∃ t ∈ s.tasks, MovedTask s.attests t' t := by
  obtain ⟨k, hk, rfl⟩ := mem_getD ht
  exact ⟨_, getD_mem (h.len ▸ hk), h.tasks k⟩

theorem Moves.ids {s x : State} (h : Moves s x) : x.tasks.map (·.id) = s.tasks.map (·.id) := by
  apply List.ext_getElem (by simp [h.len])
  intro k h1 h2
  have hk' : k < x.tasks.length := by simpa using h1
  have hk : k < s.tasks.length := by simpa using h2
  have := (h.tasks k).1
  rw [getD_lt hk', getD_lt hk] at this
  simpa using this

/-- Every line of the written state is as short as the contract bounds the lines of `s` (`Rows.Contract`). -/
theorem Moves.bound {s x : State} (h : Moves s x) (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62) (k : Nat) :
    (x.tasks.getD k default).line.length < 2 ^ 62 := by
  rw [(h.tasks k).2.1]
  by_cases hk : k < s.tasks.length
  · exact hB _ (getD_mem hk)
  · rw [getD_ge (by omega)]
    exact (by decide : (default : Task).line.length < 2 ^ 62)

/-- A task idle at a step whose start the write did not hand off: the task of its id in `s` was idle at that place,
with the same own pull request, so the history it carried carries over. Restated for S3 (main's form:
`Carried s u → Carried s' t'` from the frame, the task's id, line, place and own pull request, and its step): since
S3 `Carried` of an idle task reads the stale steps it runs again at its merge (`MergeHeld`'s `reruns`,
`MergeRerunCarried`) and their held starts (`invalidAgentWait`, which reads `claimOf`'s `ownersRetro`), so the task
also keeps whether the owner runs its retro and its reruns, which make it the task it was field by field (`Same`); the
task its id finds in `s'` is that task (`hidx`, `hfound`), the frame keeps the runs the stale steps read, and the
history is read as `CarriedEx P` reads it. -/
theorem carried_idle {P : List (String × Int64)} {s s' : State} {t' u : Task} (hF : Frame s s') (hi' : Idle t')
    (hid : t'.id = u.id) (hl : t'.line = u.line) (hat : t'.«at» = u.«at») (hp : SamePull t' u)
    (hor : t'.ownersRetro = u.ownersRetro) (hrr : t'.reruns = u.reruns) (hu : Idle u)
    (hidx : taskIndex s'.tasks u.id = taskIndex s.tasks u.id)
    (hfound : Same (s'.tasks.getD (taskIndex s.tasks u.id).1 default) (s.tasks.getD (taskIndex s.tasks u.id).1 default))
    (hC : CarriedEx P s u) : CarriedEx P s' t' := by
  obtain ⟨hg, ha, hat', ho, hr, hw, hc, hrn⟩ := hF
  have hS : Same t' u := ⟨hid, hl, hat, hi'.1.trans hu.1.symm, hi'.2.trans hu.2.symm, hor, hrr⟩
  exact carried_keeps hg ha hat' ho (run_kept (fun r h => by rw [hr]; exact h) hg hS)
    (fun r h => by rw [hr]; exact h) hw hc hidx hfound hS hp hC hrn

/-- **A review write keeps every task's history, but the starts it hands off.** A task the write keeps field by field
carries what it carried, and keeps its held start; a settled one carries what it must in any state and waits for no
agent; one idle at a step waits for no agent, and is a start the write handed off (`handedOff`), or was idle at that
place in `s`, its task of that id there (distinct ids), and carries the history it carried (`carried_idle`). Each
history is `CarriedEx`'s (S3), read with `E`, which exempts every start `P` exempts. -/
theorem ledger_moves {P E : List (String × Int64)} {s s' : State} (hN : (s.tasks.map (·.id)).Nodup)
    (hM : Moves s s') (hE : ∀ x, x ∉ E → x ∉ P ∧ x ∉ handedOff s s') (hL : Ledger P s) : Ledger E s' := by
  have hF := hM.frame
  obtain ⟨hg, ha, hat, ho, hr, hw, hc, hrn⟩ := hM.frame
  have hEP : ∀ x, x ∉ E → x ∉ P := fun x hx => (hE x hx).1
  refine ledger_intro (fun u hu => ?_) (fun u hu => ?_) (fun u hu hnot => ?_)
  · obtain ⟨k, hk, rfl⟩ := mem_getD hu
    have hkl : k < s.tasks.length := hM.len ▸ hk
    obtain ⟨-, -, -, -, -, hm⟩ := hM.tasks k
    rcases hm with hS | hS | ⟨hi, -⟩
    · exact (Ledger.passed hL (getD_mem hkl)).frame hS
    · exact hS.1.2.2.2.2.1
    · exact passedEnd_of_ne (by rw [hi.1]; decide)
  · obtain ⟨k, hk, rfl⟩ := mem_getD hu
    have hkl : k < s.tasks.length := hM.len ▸ hk
    obtain ⟨-, -, -, -, -, hm⟩ := hM.tasks k
    rcases hm with hS | hS | ⟨hi, -⟩
    · refine heldOwn_keeps hg ha hw (C5Frames.taskIndex_ids hM.ids _) ?_ hS (Ledger.held hL (getD_mem hkl))
      rw [C5Frames.taskIndex_nodup hN hkl]
      exact hS
    · exact heldOwn_of_ne hS.2.2
    · exact heldOwn_of_ne (by rw [hi.2]; decide)
  obtain ⟨k, hk, rfl⟩ := mem_getD hu
  have hkl : k < s.tasks.length := hM.len ▸ hk
  obtain ⟨hnP, hnH⟩ := hE _ hnot
  obtain ⟨hid, hl, hp, hor, hrr, hm⟩ := hM.tasks k
  rcases hm with hS | hS | ⟨hi, hst⟩
  · rw [hS.1, hS.2.2.1] at hnP
    refine carried_mono_of hEP (carried_keeps hg ha hat ho (run_kept (fun r hr' => by rw [hr]; exact hr') hg hS)
      (fun r hr' => by rw [hr]; exact hr') hw hc (C5Frames.taskIndex_ids hM.ids _) ?_ hS hp
      (Ledger.carried hL (getD_mem hkl) hnP) hrn)
    rw [C5Frames.taskIndex_nodup hN hkl]
    exact hS
  · exact (carried_iff E s' _).2 ⟨hat ▸ hS.1, fun h => absurd h hS.2.1, fun h => absurd h hS.2.1,
      fun _ h => absurd h hS.2.2, fun _ hra _ => absurd hra.1 hS.2.1⟩
  · have hin' : ((s'.tasks.getD k default).id, (s'.tasks.getD k default).«at») ∈ idleSteps s' :=
      List.mem_map.2 ⟨_, List.mem_filter.2 ⟨getD_mem hk, by
        simp only [Bool.and_eq_true, beq_iff_eq]; exact ⟨⟨hi.1, hi.2⟩, hst⟩⟩, rfl⟩
    have hin : ((s'.tasks.getD k default).id, (s'.tasks.getD k default).«at») ∈ idleSteps s :=
      Classical.byContradiction fun hn => hnH (List.mem_filter.2 ⟨hin', by simpa using hn⟩)
    obtain ⟨u, hu, hue⟩ := List.mem_map.1 hin
    obtain ⟨hus, hup⟩ := List.mem_filter.1 hu
    simp only [Bool.and_eq_true, beq_iff_eq] at hup
    obtain ⟨⟨hur, huw⟩, -⟩ := hup
    simp only [Prod.mk.injEq] at hue
    have heq : u = s.tasks.getD k default :=
      C5Frames.eq_of_ids_nodup hN hus (getD_mem hkl) (hue.1.trans hid)
    subst heq
    rw [← hue.1, ← hue.2] at hnP
    refine carried_mono_of hEP (carried_idle hF hi hue.1.symm hl hue.2.symm hp hor hrr ⟨hur, huw⟩
      (C5Frames.taskIndex_ids hM.ids _) ?_ (Ledger.carried hL hus hnP))
    rw [C5Frames.taskIndex_nodup hN hkl]
    exact ⟨hue.1.symm, hl, hue.2.symm, hi.1.trans hur.symm, hi.2.trans huw.symm, hor, hrr⟩

/-! ### The engine's finish of passed tasks -/

/-- What the engine's finish of passed tasks makes of a task: the task itself, or, where it was passed, done and waiting
for nothing, its id, line and own pull request kept, and since S3 whether the owner runs its retro and its reruns
(`engineFinishPass`). -/
def FinishTask (t' t : Task) : Prop :=
  t' = t ∨ t.state = TaskPassed ∧ t'.state = TaskDone ∧ t'.wait = "" ∧ t'.id = t.id ∧ t'.line = t.line ∧
    SamePull t' t ∧ t'.ownersRetro = t.ownersRetro ∧ t'.reruns = t.reruns

structure Finish (s x : State) : Prop where
  frame : Frame s x
  len : x.tasks.length = s.tasks.length
  tasks : ∀ k, FinishTask (x.tasks.getD k default) (s.tasks.getD k default)

theorem Finish.refl (s : State) : Finish s s := ⟨Frame.refl s, rfl, fun _ => Or.inl rfl⟩

theorem FinishTask.trans {z y x : Task} (h1 : FinishTask z y) (h2 : FinishTask y x) : FinishTask z x := by
  rcases h1 with rfl | ⟨hp, hd, hw, hid, hl, hpl, hor, hrr⟩
  · exact h2
  · rcases h2 with rfl | ⟨-, hd', -, -, -, -, -, -⟩
    · exact Or.inr ⟨hp, hd, hw, hid, hl, hpl, hor, hrr⟩
    · exact absurd (hp.symm.trans hd') (by decide)

theorem Finish.trans {s x y : State} (h1 : Finish s x) (h2 : Finish x y) : Finish s y :=
  ⟨h1.frame.trans h2.frame, h2.len.trans h1.len, fun k => (h2.tasks k).trans (h1.tasks k)⟩

theorem Finish.congr {s x y : State} (h : Finish s x) (hf : Frame x y) (ht : y.tasks = x.tasks) : Finish s y :=
  h.trans ⟨hf, by rw [ht], fun _ => by rw [ht]; exact Or.inl rfl⟩

/-- The task at index `i`, passed in `s`, made done and waiting for nothing. -/
theorem Finish.done {s x : State} {i : Nat} (h : Finish s x) (hp : (s.tasks.getD i default).state = TaskPassed) :
    Finish s { x with tasks := putTask x.tasks i { x.tasks.getD i default with state := TaskDone, wait := "" } } := by
  have hlen := h.len
  refine ⟨h.frame, by simp [putTask, h.len], fun k => ?_⟩
  show FinishTask ((x.tasks.set i _).getD k default) (s.tasks.getD k default)
  by_cases hik : i = k
  · subst hik
    by_cases hlt : i < x.tasks.length
    · rw [C5Frames.getD_set_self hlt]
      have hT := h.tasks i
      refine Or.inr ⟨hp, rfl, rfl, ?_, ?_, ?_, ?_, ?_⟩
      · show (x.tasks.getD i default).id = (s.tasks.getD i default).id
        rcases hT with hT | hT
        · rw [hT]
        · exact hT.2.2.2.1
      · show (x.tasks.getD i default).line = (s.tasks.getD i default).line
        rcases hT with hT | hT
        · rw [hT]
        · exact hT.2.2.2.2.1
      · show SamePull (x.tasks.getD i default) (s.tasks.getD i default)
        rcases hT with hT | hT
        · rw [hT]; exact SamePull.refl _
        · exact hT.2.2.2.2.2.1
      · show (x.tasks.getD i default).ownersRetro = (s.tasks.getD i default).ownersRetro
        rcases hT with hT | hT
        · rw [hT]
        · exact hT.2.2.2.2.2.2.1
      · show (x.tasks.getD i default).reruns = (s.tasks.getD i default).reruns
        rcases hT with hT | hT
        · rw [hT]
        · exact hT.2.2.2.2.2.2.2
    · rw [getD_ge (by simp; omega), getD_ge (by omega)]
      exact Or.inl rfl
  · rw [getD_set_ne hik]
    exact h.tasks k

theorem Finish.moves {s x : State} (h : Finish s x) : Moves s x := by
  refine ⟨h.frame, h.len, fun k => ?_⟩
  rcases h.tasks k with hk | ⟨-, hd, hw, hid, hl, hpl, hor, hrr⟩
  · rw [hk]; exact MovedTask.refl _ _
  · exact ⟨hid, hl, hpl, hor, hrr, Or.inr (Or.inl (settled_finished (Or.inl hd) hw))⟩

/-- A tell of an input's head, under the engine's `keepCore`, writes the told marks alone. -/
theorem keepTell_eq (x : Stepping) (input source verdict head : String) :
    ∃ told, (keepCore x (tellInputHead x input source verdict head)).s = { x.s with told } := by
  obtain ⟨⟨told, L, he⟩, -⟩ := tellInputHead_state x input source verdict head
  refine ⟨told, ?_⟩
  unfold keepCore
  rw [he]

/-- A tell of an input's head writes the told marks alone, so every task stands as it stood. -/
theorem keepTell_tasks (x : Stepping) (input source verdict head : String) :
    (keepCore x (tellInputHead x input source verdict head)).s.tasks = x.s.tasks := by
  obtain ⟨told, he⟩ := keepTell_eq x input source verdict head
  rw [he]

theorem Finish.keepTell {s : State} {x : Stepping} {input source verdict head : String} (h : Finish s x.s) :
    Finish s (keepCore x (tellInputHead x input source verdict head)).s := by
  obtain ⟨told, he⟩ := keepTell_eq x input source verdict head
  rw [he]
  exact h.congr (by frame_rfl) rfl

theorem Moves.keepTell {s : State} {x : Stepping} {input source verdict head : String} (h : Moves s x.s) :
    Moves s (keepCore x (tellInputHead x input source verdict head)).s := by
  obtain ⟨told, he⟩ := keepTell_eq x input source verdict head
  rw [he]
  exact h.congr (by frame_rfl) rfl

/-- A loop in `Id` keeps an invariant each pass keeps, whether the pass goes on or stops. -/
theorem id_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → I (f a b).value) : I (forIn l init f : Id β) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih y h1 fun a' ha' => hf a' (List.mem_cons_of_mem _ ha')
    | done y => exact h1

/-- A loop in `Id` whose state counts its passes: the pass over the element at index `j` starts at count `n + j` and
goes on at `n + j + 1`. -/
theorem id_forIn_count {α β : Type} [Inhabited α] (l : List α) (b : β) (n : Nat)
    (f : α → β × Nat → Id (ForInStep (β × Nat))) (I : β → Prop) (h0 : I b)
    (hf : ∀ j, j < l.length → ∀ b', I b' →
      ∃ b'', (f (l.getD j default) (b', n + j) : Id (ForInStep (β × Nat))) =
        ForInStep.yield (b'', n + j + 1) ∧ I b'') :
    I (forIn l (b, n) f : Id (β × Nat)).1 := by
  induction l generalizing b n with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    obtain ⟨b'', hstep, hb''⟩ := hf 0 (by simp) b h0
    simp only [List.getD_cons_zero, Nat.add_zero] at hstep
    generalize f a (b, n) = m at hstep ⊢
    rw [hstep]
    refine ih b'' (n + 1) hb'' fun j hj b' hb' => ?_
    have e1 : n + 1 + j = n + (j + 1) := by omega
    rw [e1]
    have hj' := hf (j + 1) (by simp; omega) b' hb'
    simpa using hj'

theorem finish_finishPass {x : Stepping} : Finish x.s (engineFinishPass x).s := by
  unfold engineFinishPass
  dsimp only
  refine id_forIn_count x.s.tasks _ 0 _ (fun b : Stepping => Finish x.s b.s) ?_ fun j hj b hb => ?_
  · refine id_forIn _ _ _ (fun b : Stepping => Finish x.s b.s) (Finish.refl _) fun t _ b hb => ?_
    split
    · exact hb
    · exact id_forIn _ _ _ (fun c : Stepping => Finish x.s c.s) hb fun a _ c hc => by
        split
        · exact hc.keepTell
        · exact hc
  · simp only [Nat.zero_add]
    split
    · exact ⟨b, rfl, hb⟩
    rename_i hnp
    have hp : (x.s.tasks.getD j default).state = TaskPassed := by simpa using hnp
    split
    · exact ⟨b, rfl, hb⟩
    · exact ⟨_, rfl, hb.done hp⟩

theorem finish_finishRounds : ∀ (n : Nat) (x : Stepping), Finish x.s (engineFinishRounds n x).s
  | 0, _ => Finish.refl _
  | n + 1, x => by
    unfold engineFinishRounds
    dsimp only
    split
    · exact finish_finishPass
    · exact finish_finishPass.trans (finish_finishRounds n _)

theorem finish_finishAttested {x : Stepping} : Finish x.s (engineFinishAttested x).s :=
  finish_finishRounds _ _

theorem finish_mergeAttested {x : Stepping} {ti : Nat} : Finish x.s (engineMergeAttested x ti).2.s := by
  unfold engineMergeAttested
  dsimp only
  split
  · exact Finish.refl _
  have hf : Finish x.s (engineFinishAttested x).s := finish_finishAttested
  generalize hy : engineFinishAttested x = y at hf ⊢
  refine bind_forIn_opt (c := (false, y)) (init := (none, ()))
    (Q := fun d : Bool × Stepping => Finish x.s d.2.s) _ _ _ (Or.inl rfl) ?_ ?_
  · intro u b hb
    repeat' split
    all_goals simp only [ForInStep.run]
    all_goals first | exact Or.inr rfl | exact Or.inl rfl | exact hb
  · rintro p (hp | hp) <;> simp only [hp]
    · repeat' split
      all_goals exact hf
    · exact hf

/-! ### The engine's moves -/

theorem lt_of_running {l : List Task} {i : Nat} (h : (l.getD i default).state = TaskRunning) : i < l.length := by
  refine Classical.byContradiction fun hn => ?_
  rw [getD_ge (by omega)] at h
  exact absurd h (by decide)

/-- A task at a step has a line of one step at least. -/
theorem line_pos {t : Task} (hs : (stepAt t t.«at»).2 = true) : 0 < t.line.length := by
  unfold stepAt at hs
  split at hs
  · exact absurd hs (by decide)
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or] at hc
    rcases Nat.eq_zero_or_pos t.line.length with h | h
    · rw [h] at hc
      have h1 := hc.1
      have h2 := hc.2
      rw [Int64.lt_iff_toInt_lt, Int64.toInt_one] at h1
      have h0 : (Int64.ofNat 0).toInt = 0 := by decide
      rw [gt_iff_lt, Int64.lt_iff_toInt_lt, h0] at h2
      omega
    · exact h

/-- The engine's entry of the task at `ti` into its step: a row, the linked decisions, and the take of a merge into
verifying, the task waiting for nothing. -/
theorem moves_engineEnter {s : State} {y : Stepping} {ti : Nat} (h : Moves s y.s)
    (hw : (y.s.tasks.getD ti default).wait = "") : Moves s (engineEnter y ti).s := by
  unfold engineEnter
  dsimp only [Id.run, pure]
  repeat' split
  all_goals first
    | exact h
    | exact h.congr (by frame_rfl) rfl
    | exact h.put (by frame_rfl) rfl
        ⟨rfl, rfl, ⟨rfl, rfl, rfl, rfl⟩, rfl, rfl, Or.inr (Or.inl (settled_finished (Or.inr rfl) hw))⟩

/-- The engine's entry writes the task at `ti` alone, so every other task stands as it stood. -/
theorem engineEnter_task_ne {y : Stepping} {ti k : Nat} (h : k ≠ ti) :
    (engineEnter y ti).s.tasks.getD k default = y.s.tasks.getD k default := by
  unfold engineEnter
  dsimp only [Id.run, pure]
  repeat' split
  all_goals first | rfl | exact getD_set_ne (Ne.symm h)

/-- A task returned to its last implementation step is written at its own index alone. -/
theorem return_task_ne {b : Stepping} {ii k : Nat} (h : k ≠ ii) :
    (engineEnter (arrived { b with s.tasks := (putTask b.s.tasks ii
      { b.s.tasks.getD ii default with
        «at» := lastImplementation (b.s.tasks.getD ii default)
        state := TaskRunning
        wait := ""
        pass := (b.s.tasks.getD ii default).pass + 1 }) }) ii).s.tasks.getD k default =
      b.s.tasks.getD k default := by
  rw [engineEnter_task_ne h]
  exact getD_set_ne (Ne.symm h)

/-- The engine's wait writes the task's wait alone, so the plan attests as it did and the task keeps its state, its
line and its place (`engineWait`). -/
theorem engineWait_task (y : Stepping) (ti : Nat) :
    (engineWait y ti).s.attests = y.s.attests ∧
      ((engineWait y ti).s.tasks.getD ti default).state = (y.s.tasks.getD ti default).state ∧
      ((engineWait y ti).s.tasks.getD ti default).line = (y.s.tasks.getD ti default).line ∧
      ((engineWait y ti).s.tasks.getD ti default).«at» = (y.s.tasks.getD ti default).«at» := by
  unfold engineWait
  dsimp only
  split
  · exact ⟨rfl, rfl, rfl, rfl⟩
  · by_cases hlt : ti < y.s.tasks.length
    · have hset : (putTask y.s.tasks ti { y.s.tasks.getD ti default with wait := WaitAttestation }).getD ti default
          = { y.s.tasks.getD ti default with wait := WaitAttestation } := C5Frames.getD_set_self hlt
      refine ⟨rfl, ?_, ?_, ?_⟩ <;> rw [hset]
    · have hl : (putTask y.s.tasks ti { y.s.tasks.getD ti default with wait := WaitAttestation }).length
          = y.s.tasks.length := by simp [putTask]
      refine ⟨rfl, ?_, ?_, ?_⟩ <;> rw [getD_ge (by rw [hl]; omega), getD_ge (by omega)]

/-- The engine's wait of the task at `ti` for its attestation, the task running at a step on a plan that attests. -/
theorem moves_engineWait {s : State} {y : Stepping} {ti : Nat} (h : Moves s y.s)
    (hr : (y.s.tasks.getD ti default).state = TaskRunning)
    (hs : (stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).2 = true)
    (ha : y.s.attests = true)
    (hm : implements (y.s.tasks.getD ti default) = true → merges (y.s.tasks.getD ti default) = true) :
    Moves s (engineWait y ti).s := by
  unfold engineWait
  dsimp only
  split
  · exact h
  · exact h.put (by frame_rfl) rfl
      ⟨rfl, rfl, ⟨rfl, rfl, rfl, rfl⟩, rfl, rfl, Or.inr (Or.inl (settled_waiting hr rfl hs ha hm))⟩

/-- What the tail of `engineMoveOn` reads of the stepping `z` it runs on, `x` the stepping the move started from: the
write so far, and the task at `ti` running at a step of `x`'s task's line, on a plan that attests as `x`'s does. -/
def Tail (s : State) (x : Stepping) (ti : Nat) (z : Stepping) : Prop :=
  Moves s z.s ∧ (z.s.tasks.getD ti default).state = TaskRunning ∧
    (stepAt (z.s.tasks.getD ti default) (z.s.tasks.getD ti default).«at»).2 = true ∧
    (z.s.tasks.getD ti default).line = (x.s.tasks.getD ti default).line ∧ z.s.attests = x.s.attests

/-- The pass's heads written on the task at `ti`, which they leave as `Same` reads it. -/
theorem tail_head {s : State} {x : Stepping} {ti : Nat} (hT : Tail s x ti x) (a b : String) :
    Tail s x ti { x with s.tasks := (putTask x.s.tasks ti
      { x.s.tasks.getD ti default with passedHead := a, joinedHead := b }) } := by
  obtain ⟨h, hr, hs, -, -⟩ := hT
  have hlt := lt_of_running hr
  have hget : (putTask x.s.tasks ti { x.s.tasks.getD ti default with passedHead := a, joinedHead := b }).getD ti
      default = { x.s.tasks.getD ti default with passedHead := a, joinedHead := b } :=
    C5Frames.getD_set_self hlt
  refine ⟨h.put (by frame_rfl) rfl
    ⟨rfl, rfl, ⟨rfl, rfl, rfl, rfl⟩, rfl, rfl, Or.inl ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩⟩, ?_, ?_, ?_, rfl⟩ <;> rw [hget]
  · exact hr
  · exact hs

/-- The engine's gate (`engineMergeAttested`) finishes passed tasks alone: the task at `ti`, running, stays. -/
theorem tail_gate {s : State} {x y : Stepping} {ti : Nat} (hT : Tail s x ti y) :
    Tail s x ti (engineMergeAttested y ti).2 := by
  have hp : Finish y.s (engineMergeAttested y ti).2.s := finish_mergeAttested
  generalize (engineMergeAttested y ti).2 = p at hp
  obtain ⟨h, hr, hs, hl, ha⟩ := hT
  have hk : p.s.tasks.getD ti default = y.s.tasks.getD ti default := by
    rcases hp.tasks ti with hk | ⟨hpass, -⟩
    · exact hk
    · exact absurd (hr.symm.trans hpass) (by decide)
  refine ⟨h.trans hp.moves, ?_, ?_, ?_, hp.frame.2.2.1.trans ha⟩ <;> rw [hk]
  · exact hr
  · exact hs
  · exact hl

/-- The gate in the `Option` walk of `engineMoveOn`, which reads its pure result (`some`). -/
theorem optTail_gate {s : State} {x y : Stepping} {ti : Nat} (hT : Tail s x ti y) :
    Opt (fun p : Bool × Stepping => Tail s x ti p.2) (some (engineMergeAttested y ti)) :=
  opt_some (tail_gate hT)

/-- The gate shut: the task waits for its attestation. Its guard (`engineMoveOn`) holds that the plan attests and the
task (its line `x`'s task's) merges. -/
theorem tail_wait {s : State} {x z : Stepping} {ti : Nat} {c : Task} {b1 b2 : Bool} (hT : Tail s x ti z)
    (hg : (x.s.attests && merges c && b1 && b2) = true) (hc : c.line = (x.s.tasks.getD ti default).line) :
    Moves s (engineWait z ti).s := by
  obtain ⟨h, hr, hs, hl, ha⟩ := hT
  simp only [Bool.and_eq_true] at hg
  refine moves_engineWait h hr hs (ha.trans hg.1.1.1) fun _ => ?_
  rw [merges_line hl, ← merges_line hc]
  exact hg.1.1.2

/-- The task at `ti` passes its line's end: passed on a plan that attests, else done. -/
theorem tail_done {s : State} {x z : Stepping} {ti : Nat} (hT : Tail s x ti z)
    (hc : (z.s.tasks.getD ti default).«at» + 1 > Int64.ofNat (z.s.tasks.getD ti default).line.length) :
    Moves s (arrived { z with s.tasks := putTask z.s.tasks ti { z.s.tasks.getD ti default with
      state := doneState z.s (z.s.tasks.getD ti default), wait := "" } }).s := by
  obtain ⟨h, -, hs, -, -⟩ := hT
  refine Moves.arrived (h.put (by frame_rfl) rfl ⟨rfl, rfl, ⟨rfl, rfl, rfl, rfl⟩, rfl, rfl, Or.inr (Or.inl ?_)⟩)
  rcases ProgressEntry.doneState_cases z.s (z.s.tasks.getD ti default) with ⟨hp, ha⟩ | hd
  · exact settled_passed hp rfl ha hc (line_pos hs)
  · exact settled_finished (Or.inl hd) rfl

/-- The task at `ti` arrives at its next place, a step of its line, idle; the engine enters it. -/
theorem tail_next {s : State} {x z : Stepping} {ti : Nat} (hT : Tail s x ti z)
    (hB : (x.s.tasks.getD ti default).line.length < 2 ^ 62)
    (hc : ¬ (z.s.tasks.getD ti default).«at» + 1 > Int64.ofNat (z.s.tasks.getD ti default).line.length) :
    Moves s (engineEnter (arrived { z with s.tasks := putTask z.s.tasks ti { z.s.tasks.getD ti default with
      «at» := (z.s.tasks.getD ti default).«at» + 1, wait := "" } }) ti).s := by
  obtain ⟨h, hr, hs, hl, -⟩ := hT
  have hlt := lt_of_running hr
  have hstep := ProgressEntry.stepAt_next hs (hl ▸ hB) hc
  refine moves_engineEnter (Moves.arrived (h.put (by frame_rfl) rfl
    ⟨rfl, rfl, ⟨rfl, rfl, rfl, rfl⟩, rfl, rfl, Or.inr (Or.inr ⟨⟨hr, rfl⟩, hstep⟩)⟩)) ?_
  show ((z.s.tasks.set ti _).getD ti default).wait = ""
  rw [C5Frames.getD_set_self hlt]

/-- `engineMoveOn`'s tail on the stepping `st` (`ReviewHandler.lean`, written as there): the task at `ti` passes its
line's end, or arrives at its next place and is entered. Reducible, so the walk of `engineMoveOn` meets it whole. -/
@[reducible] def moveTail (st : Stepping) (ti : Nat) : Option Stepping := do
  let mut st := st
  let t := st.s.tasks.getD ti default
  if t.«at» + 1 > Int64.ofNat t.line.length then
    st := { st with s.tasks := putTask st.s.tasks ti { t with state := doneState st.s t, wait := "" } }
    return arrived st
  st := { st with s.tasks := putTask st.s.tasks ti { t with «at» := t.«at» + 1, wait := "" } }
  return engineEnter (arrived st) ti

theorem moves_moveTail {s : State} {x z : Stepping} {ti : Nat} (hT : Tail s x ti z)
    (hB : (x.s.tasks.getD ti default).line.length < 2 ^ 62) :
    Opt (fun y => Moves s y.s) (moveTail z ti) := by
  unfold moveTail
  dsimp only
  refine opt_dite (fun hc => ?_) (fun hc => ?_)
  · exact opt_pure (tail_done hT hc)
  · exact opt_pure (tail_next hT hB hc)

/-- **`transition(TriggerReviewApproved)` moves as `Moves` says**, its task running at a step: the pass's heads, the
gate (`tail_gate`), shut leaving the task waiting for its attestation (`tail_wait`), and the arrival past the line's end
or at the next step, idle (`moves_moveTail`). -/
theorem moves_engineMoveOn {s : State} {x : Stepping} {ti : Nat} {row : Row} (h : Moves s x.s)
    (hr : (x.s.tasks.getD ti default).state = TaskRunning)
    (hs : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hB : (x.s.tasks.getD ti default).line.length < 2 ^ 62) :
    Opt (fun y => Moves s y.s) (engineMoveOn x ti row) := by
  have T0 : Tail s x ti x := ⟨h, hr, hs, rfl, rfl⟩
  have T1 : ∀ a b, Tail s x ti { x with s.tasks := (putTask x.s.tasks ti
      { x.s.tasks.getD ti default with passedHead := a, joinedHead := b }) } := tail_head T0
  unfold engineMoveOn
  dsimp only
  repeat' (first
    | with_reducible exact moves_moveTail T0 hB
    | with_reducible exact moves_moveTail (T1 _ _) hB
    | with_reducible exact moves_moveTail hp hB
    | with_reducible refine opt_dite (fun _ => ?_) (fun _ => ?_)
    | with_reducible refine opt_bind (optTail_gate T0) fun p hp => ?_
    | with_reducible refine opt_bind (optTail_gate (T1 _ _)) fun p hp => ?_)
  all_goals
    with_reducible refine opt_pure (tail_wait (x := x) (c := ?c) (b1 := ?b1) (b2 := ?b2) hp ?hg ?hc)
    case hg => assumption
    case hc => rfl

/-- A loaded task whose round is open runs at a step: the round is open where the engine's standing
(`engineStanding`, `record.PhaseAt`) is reviewing or the reviewer's step runs there, and that standing is done for a
passed or done task and verifying for a verifying one, and a running step is a step of a task running or held. -/
theorem running_of_open {t : Task} (ho : reviewRoundOpen t = true) (hl : LoadedState t) :
    t.state = TaskRunning ∧ (stepAt t t.«at»).2 = true := by
  unfold reviewRoundOpen at ho
  rcases Bool.or_eq_true_iff.mp ho with hs | hr
  · have hs : engineStanding t = Reviewing := by simpa using hs
    unfold engineStanding enginePhaseAt at hs
    rcases hst : stepAt t t.«at» with ⟨step, ok⟩
    rw [hst] at hs
    rcases hl with h | h | h | h <;> rw [h] at hs
    · refine ⟨h, ?_⟩
      cases ok
      · simp (config := { decide := true }) at hs
      · rfl
    all_goals simp (config := { decide := true }) at hs
  · unfold engineReviewerRunsAt at hr
    rcases hst : stepAt t t.«at» with ⟨step, ok⟩
    rw [hst] at hr
    simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at hr
    obtain ⟨⟨⟨⟨hok, -⟩, -⟩, hs⟩, -⟩ := hr
    rcases hs with hs | hs
    · exact ⟨hs, hok⟩
    · rcases hl with h | h | h | h <;> rw [h] at hs <;> exact absurd hs (by decide)

/-- A round that rejects or approves is open: a round not open is the default one (`engineReviewRound`). -/
theorem open_of_outcome {s : State} {t : Task} {row : Row} {at' : Core.Time}
    (h : (engineReviewRound s t row at').outcome = .roundRejected ∨
      (engineReviewRound s t row at').outcome = .roundApproved) : reviewRoundOpen t = true := by
  cases hn : reviewRoundOpen t
  · have hd : engineReviewRound s t row at' = default := by
      unfold engineReviewRound
      simp [hn]
    rw [hd] at h
    rcases h with h | h <;> exact absurd h (by decide)
  · rfl

/-- The engine's refusal of a rejection whose failure is main's writes a told mark and the reviewer's message
(`engineRejectionReturnsWork`): no field `Carried` reads, and no task. -/
theorem returnsWork_frame (st : Stepping) (t : Task) (row : Row) (failed : List String) (other : Nat) :
    Frame st.s (engineRejectionReturnsWork st t row failed other).2.s ∧
      (engineRejectionReturnsWork st t row failed other).2.s.tasks = st.s.tasks := by
  unfold engineRejectionReturnsWork engineTell
  dsimp only [Id.run]
  repeat' split
  all_goals exact ⟨by frame_rfl, rfl⟩

/-- The engine's refusal of a rejection whose task's own work is on main writes a told mark and the reviewer's message
(`engineTellOwnOnMain`): no field `Carried` reads, and no task. -/
theorem ownOnMain_frame (st : Stepping) (t : Task) (row : Row) (other : Nat) :
    Frame st.s (engineTellOwnOnMain st t row other).2.s ∧
      (engineTellOwnOnMain st t row other).2.s.tasks = st.s.tasks := by
  unfold engineTellOwnOnMain engineTell
  dsimp only [Id.run]
  repeat' split
  all_goals exact ⟨by frame_rfl, rfl⟩

/-- The engine's rejection writes evidence, told marks and the engine's tells (`engineRejectedAttestation`): no field
`Carried` reads, and no task. -/
theorem rejected_frame (st : Stepping) (t : Task) (row : Row) (other : Nat) :
    Frame st.s (engineRejectedAttestation st t row other).2.s ∧
      (engineRejectedAttestation st t row other).2.s.tasks = st.s.tasks := by
  unfold engineRejectedAttestation
  dsimp only [Id.run]
  repeat' (first
    | exact returnsWork_frame _ _ _ _ _
    | exact ownOnMain_frame _ _ _ _
    | (refine bind_forIn_opt (c := (false, st)) (init := (none, ()))
        (Q := fun d : Bool × Stepping => Frame st.s d.2.s ∧ d.2.s.tasks = st.s.tasks) _ _ _ (Or.inl rfl) ?_ ?_
       · intro id b hb
         repeat' split
         all_goals simp only [ForInStep.run]
         all_goals first | exact Or.inr rfl | exact Or.inl rfl | exact hb
       · rintro p (hp | hp) <;> simp only [hp]
         · exact returnsWork_frame _ _ _ _ _
         · exact ⟨by frame_rfl, rfl⟩)
    | split)
  all_goals first
    | exact ⟨by frame_rfl, rfl⟩
    | (refine ((returnsWork_frame st t row _ other).imp (fun hf => ?_) (fun ht => ?_)) <;> assumption)

theorem moves_engineRejected {s : State} {y : Stepping} {t : Task} {row : Row} {other : Nat} (h : Moves s y.s) :
    Moves s (engineRejectedAttestation y t row other).2.s :=
  h.congr (rejected_frame y t row other).1 (rejected_frame y t row other).2

/-- The tell of a round stuck on the merge state writes a decision's told marks and the engine's tells alone
(`engineTellStuckMergeState`). -/
theorem moves_engineTellStuckMergeState {s : State} {y : Stepping} {t : Task} {row : Row} {r : Round}
    {said : String} (h : Moves s y.s) : Moves s (engineTellStuckMergeState y t row r said).s := by
  unfold engineTellStuckMergeState
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first | exact h | exact h.congr (by frame_rfl) rfl

/-- A choice between two writes that each keep `Moves` keeps it. -/
theorem moves_ite {s : State} {c : Prop} {d : Decidable c} {a b : Stepping} (ha : Moves s a.s) (hb : Moves s b.s) :
    Moves s (@ite Stepping c d a b).s := by
  cases d
  · exact hb
  · exact ha

/-- A round stuck otherwise clears a deferral on the row and tells the architect alone (`engineStuckRound`). Each
choice of its body is taken apart by `moves_ite`: `split` leaves the outer choice on `r.other` whole here. -/
theorem moves_engineStuckRound {s : State} {y : Stepping} {t : Task} {row : Row} {before r : Round}
    {answered : Bool} {said : String} (h : Moves s y.s) :
    Moves s (engineStuckRound y t row before r answered said).s := by
  unfold engineStuckRound
  dsimp only [Id.run, pure, bind]
  repeat' first
    | refine moves_ite ?_ ?_
    | exact h
    | exact h.congr (by frame_rfl) rfl

/-- A failed input returned to its last implementation step, idle (`engineReturnAttested`); the engine enters it. -/
theorem moves_return {s : State} {b : Stepping} {ii : Nat} (h : Moves s b.s)
    (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (h0 : ¬ (lastImplementation (b.s.tasks.getD ii default) == 0) = true) :
    Moves s (engineEnter (arrived { b with s.tasks := (putTask b.s.tasks ii
      { b.s.tasks.getD ii default with
        «at» := lastImplementation (b.s.tasks.getD ii default)
        state := TaskRunning
        wait := ""
        pass := (b.s.tasks.getD ii default).pass + 1 }) }) ii).s := by
  have h0' : lastImplementation (b.s.tasks.getD ii default) ≠ 0 := by simpa using h0
  have hstep := ((Rows.lastImplementation_spec _ (h.bound hB ii)).1 h0').1
  refine moves_engineEnter (Moves.arrived (h.put (by frame_rfl) rfl
    ⟨rfl, rfl, ⟨rfl, rfl⟩, rfl, rfl, Or.inr (Or.inr ⟨⟨rfl, rfl⟩, hstep⟩)⟩)) ?_
  show ((b.s.tasks.set ii _).getD ii default).wait = ""
  by_cases hlt : ii < b.s.tasks.length
  · rw [C5Frames.getD_set_self hlt]
  · rw [getD_ge (by simp; omega)]
    rfl

private theorem lt_of_passed {l : List Task} {i : Nat} (h : (l.getD i default).state = TaskPassed) : i < l.length := by
  refine Classical.byContradiction fun hn => ?_
  rw [getD_ge (by omega)] at h
  exact absurd h (by decide)

/-- Every passed task of `s` stands at its line's end (`Ledger`'s first clause, which holds of every task, exempt or
not). -/
def PassedAtEnd (s : State) : Prop :=
  ∀ t ∈ s.tasks, t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length

theorem passedAtEnd_of_ledger {P : List (String × Int64)} {s : State} (h : Ledger P s) : PassedAtEnd s :=
  fun t ht => (h t ht).1

/-- A task a review write leaves passed stands at its line's end: as it stood in `s` (`Same`), or settled. -/
theorem passed_end {s x : State} {k : Nat} (h : Moves s x) (hP : PassedAtEnd s)
    (hp : (x.tasks.getD k default).state = TaskPassed) :
    Int64.ofNat (x.tasks.getD k default).line.length < (x.tasks.getD k default).«at» + 1 ∧
      0 < (x.tasks.getD k default).line.length := by
  have hlt := lt_of_passed hp
  obtain ⟨-, -, -, -, -, hc⟩ := h.tasks k
  rcases hc with hS | hS | ⟨hi, -⟩
  · obtain ⟨-, hl, hat, hst, -, -, -⟩ := hS
    have hls : k < s.tasks.length := h.len ▸ hlt
    have hend := hP _ (getD_mem hls) (hst.symm.trans hp)
    rw [hl, hat]
    exact hend
  · exact hS.1.2.2.2.2.1 hp
  · exact absurd (hi.1.symm.trans hp) (by decide)

/-- A task passed at its line's end and waiting for a verifying, on a plan that attests, is settled. -/
theorem settled_heldPassed {a : Bool} {t : Task} (hp : t.state = TaskPassed) (hw : t.wait = WaitVerifying)
    (ha : a = true) (hend : Int64.ofNat t.line.length < t.«at» + 1) (hlen : 0 < t.line.length) : Settled a t := by
  have hr : t.state ≠ TaskRunning := by rw [hp]; decide
  have hwa : t.wait ≠ WaitAttestation := by rw [hw]; decide
  exact ⟨⟨Or.inr (Or.inl hp), Or.inr (Or.inr ⟨Or.inr hp, hw⟩), fun h => absurd h hr, fun _ => ha,
    fun _ => ⟨hend, hlen⟩, fun h => absurd h (not_or.2 ⟨hwa, fun h' => hr h'.1⟩)⟩, fun h => hr h.1, by rw [hw]; decide⟩

/-- A task running at a step and waiting for a verifying, on a plan that attests, is settled where it merges if it
implements. -/
theorem settled_heldRunning {a : Bool} {t : Task} (hr : t.state = TaskRunning) (hw : t.wait = WaitVerifying)
    (hs : (stepAt t t.«at»).2 = true) (ha : a = true) (hm : implements t = true → merges t = true) :
    Settled a t := by
  have hp : t.state ≠ TaskPassed := by rw [hr]; decide
  exact ⟨⟨Or.inl hr, Or.inr (Or.inr ⟨Or.inl hr, hw⟩), fun _ => Or.inl hs, fun _ => ha, fun h => absurd h hp,
    fun _ => hm⟩, fun h => by rw [h.2] at hw; exact absurd hw (by decide), by rw [hw]; decide⟩

/-- The hold's mark of the task at `k` (`waitVerifying`): where it writes, it writes the wait of a holdable task alone,
which `hS` says is settled. -/
theorem moves_waitVerifying {s : State} {y : Stepping} {k : Nat} (h : Moves s y.s)
    (hS : holdable (y.s.tasks.getD k default) = true →
      Settled y.s.attests { y.s.tasks.getD k default with wait := WaitVerifying }) :
    Moves s (waitVerifying y k).s := by
  rcases waitVerifying_cases y k with he | ⟨hh, he⟩ <;> rw [he]
  · exact h
  · exact h.put (by frame_rfl) rfl ⟨rfl, rfl, ⟨rfl, rfl⟩, rfl, rfl, Or.inr (Or.inl (hS hh))⟩

/-- What the hold's marks keep of the stepping `x` they start from (`markHeld`): the number of tasks, the attests flag,
each task's state, and every task that did not pass as it was. -/
def MarkKept (x z : Stepping) : Prop :=
  z.s.tasks.length = x.s.tasks.length ∧ z.s.attests = x.s.attests ∧
    (∀ k, (z.s.tasks.getD k default).state = (x.s.tasks.getD k default).state) ∧
    (∀ k, (x.s.tasks.getD k default).state ≠ TaskPassed → z.s.tasks.getD k default = x.s.tasks.getD k default)

/-- One mark, of a task that passed in `x`, keeps `MarkKept`. -/
theorem markKept_step {x z : Stepping} {i : Nat} (hK : MarkKept x z)
    (hp : (x.s.tasks.getD i default).state = TaskPassed) : MarkKept x (waitVerifying z i) := by
  obtain ⟨hl, ha, hs, ho⟩ := hK
  have hiz : i < z.s.tasks.length := lt_of_passed ((hs i).trans hp)
  rcases waitVerifying_cases z i with he | ⟨-, he⟩ <;> rw [he]
  · exact ⟨hl, ha, hs, ho⟩
  · refine ⟨by simp [putTask, hl], ha, fun k => ?_, fun k hk => ?_⟩
    · show ((z.s.tasks.set i _).getD k default).state = _
      by_cases hik : i = k
      · rw [← hik, C5Frames.getD_set_self hiz]; exact hs i
      · rw [getD_set_ne hik]; exact hs k
    · show (z.s.tasks.set i _).getD k default = _
      by_cases hik : i = k
      · exact (hk (hik ▸ hp)).elim
      · rw [getD_set_ne hik]; exact ho k hk

/-- **The hold's marks of the failed inputs move as `Moves` says** (`markHeld`): each id names, in `x`, a task that
passed, which stands at its line's end (`passed_end`), so its wait for the verifying is settled; and they keep
`MarkKept`. -/
theorem moves_markHeld {s : State} {x : Stepping} (hP : PassedAtEnd s) (ha : x.s.attests = true) :
    ∀ (ids : List String) {z : Stepping}, Moves s z.s → Moves s x.s → MarkKept x z →
      (∀ id ∈ ids, (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).state = TaskPassed) →
      Moves s (markHeld z ids).s ∧ MarkKept x (markHeld z ids)
  | [], _, hz, _, hK, _ => ⟨hz, hK⟩
  | id :: ids, z, hz, hx, hK, hids => by
    show Moves s (markHeld (waitVerifying z (taskIndex z.s.tasks id).1) ids).s ∧
      MarkKept x (markHeld (waitVerifying z (taskIndex z.s.tasks id).1) ids)
    have hidx : taskIndex z.s.tasks id = taskIndex x.s.tasks id :=
      C5Frames.taskIndex_ids (hz.ids.trans hx.ids.symm) id
    have hpx := hids id (List.mem_cons.2 (Or.inl rfl))
    rw [← hidx] at hpx
    have hpz : (z.s.tasks.getD (taskIndex z.s.tasks id).1 default).state = TaskPassed := (hK.2.2.1 _).trans hpx
    have hza : z.s.attests = true := hK.2.1.trans ha
    obtain ⟨hend, hlen⟩ := passed_end hz hP hpz
    have hw := moves_waitVerifying (k := (taskIndex z.s.tasks id).1) hz fun _ =>
      settled_heldPassed hpz rfl hza hend hlen
    exact moves_markHeld hP ha ids hw hx (markKept_step hK hpx) fun j hj => hids j (List.mem_cons.2 (Or.inr hj))

/-- Mark the failed passed inputs, then hold the attester. The input marks leave the running attester unchanged. -/
private theorem moves_holdReview {s : State} {z : Stepping} {ti : Nat} (hP : PassedAtEnd s)
    (hz : Moves s z.s) (ha : z.s.attests = true) (hr : (z.s.tasks.getD ti default).state = TaskRunning)
    (hs : (stepAt (z.s.tasks.getD ti default) (z.s.tasks.getD ti default).«at»).2 = true)
    (hi : implements (z.s.tasks.getD ti default) = false) (failed : List String) :
    Moves s (waitVerifying (markHeld z (heldInputs z failed)) ti).s := by
  obtain ⟨hM, hK⟩ := moves_markHeld (x := z) hP ha (heldInputs z failed) hz hz
    ⟨rfl, rfl, fun _ => rfl, fun _ _ => rfl⟩ fun id hid => by
      unfold heldInputs at hid
      simpa only [beq_iff_eq] using (List.mem_filter.1 hid).2
  let t := (markHeld z (heldInputs z failed)).s.tasks.getD ti default
  have hwt : t = z.s.tasks.getD ti default := hK.2.2.2 ti (by rw [hr]; decide)
  have hl : ({ t with wait := WaitVerifying } : Task).line = t.line := rfl
  refine moves_waitVerifying hM fun _ =>
    settled_heldRunning (t := { t with wait := WaitVerifying }) ?_ rfl ?_ (hK.2.1.trans ha) ?_
  · change t.state = TaskRunning
    rw [hwt]
    exact hr
  · rw [stepAt_line hl]
    change (stepAt t t.«at»).2 = true
    rw [hwt]
    exact hs
  · rw [implements_line hl, hwt, hi]
    exact fun hv => absurd hv (by decide)

/-- The engine's `returnAttested`, on the attester at `ti`, running at a step of a plan that attests, implementing
nothing: it waits for its attestation, tells the failed inputs' heads, and, where no task verifies, returns each failed
input that passed to its last implementation step, idle (`moves_return`). Each return writes the task of a failed input,
which the walk took passed, at an index other than the running attester's (`return_task_ne`). While a task verifies,
`moves_holdReview` marks the failed passed inputs, which stand at their line's ends (`hP`), and holds the attester if
there is at least one such input. -/
theorem moves_engineReturnAttested {s : State} {y : Stepping} {ti : Nat} {row : Row} (h : Moves s y.s)
    (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62) (hP : PassedAtEnd s)
    (hr : (y.s.tasks.getD ti default).state = TaskRunning)
    (hs : (stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).2 = true)
    (ha : y.s.attests = true) (hi : implements (y.s.tasks.getD ti default) = false) :
    Opt (fun z => Moves s z.s) (engineReturnAttested y ti row) := by
  have hm : implements (y.s.tasks.getD ti default) = true → merges (y.s.tasks.getD ti default) = true :=
    fun h' => absurd (hi.symm.trans h') (by decide)
  have hwait : Moves s (engineWait y ti).s := moves_engineWait h hr hs ha hm
  unfold engineReturnAttested
  dsimp only
  split
  · exact opt_failure_bind
  generalize hT : engineWait y ti = x
  have hx : Moves s x.s ∧ (x.s.tasks.getD ti default).state = TaskRunning ∧
      (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true ∧
      implements (x.s.tasks.getD ti default) = false := by
    rw [← hT]
    obtain ⟨-, hS, hL, hAt⟩ := engineWait_task y ti
    refine ⟨hwait, hS.trans hr, ?_, ?_⟩
    · rw [stepAt_line hL, hAt]; exact hs
    · rw [implements_line hL]; exact hi
  obtain ⟨hxm, hxr, hxs, hxi⟩ := hx
  refine opt_bind (J := fun z : Stepping =>
      Moves s z.s ∧ z.s.tasks.getD ti default = x.s.tasks.getD ti default)
    (opt_forIn (I := fun z : Stepping => Moves s z.s ∧ z.s.tasks.getD ti default = x.s.tasks.getD ti default)
      _ _ _ ⟨hxm, rfl⟩ fun id _ b hb => opt_pure ⟨hb.1.keepTell, by
        show (keepCore b (tellInputHead b _ _ _ _)).s.tasks.getD ti default = _
        rw [keepTell_tasks]
        exact hb.2⟩)
    fun z hz => ?_
  split
  · split
    · exact opt_pure hz.1
    · obtain ⟨hzm, hzt⟩ := hz
      have hzA := hzm.frame.2.2.1.trans (h.frame.2.2.1.symm.trans ha)
      exact opt_pure (moves_holdReview (ti := ti) hP hzm hzA (by rw [hzt]; exact hxr) (by rw [hzt]; exact hxs)
        (by rw [hzt]; exact hxi) _)
  refine opt_bind (J := fun w : Stepping =>
      Moves s w.s ∧ w.s.tasks.getD ti default = x.s.tasks.getD ti default)
    (opt_forIn (I := fun w : Stepping => Moves s w.s ∧ w.s.tasks.getD ti default = x.s.tasks.getD ti default)
      _ _ _ hz fun id _ b hb => ?_) fun w hw => ?_
  · dsimp only [ForInStep.value]
    split
    · exact opt_pure hb
    rename_i hnp
    split
    · exact opt_failure_bind
    · rename_i h0
      refine opt_pure ⟨moves_return hb.1 hB h0, ?_⟩
      have hne : ti ≠ (taskIndex b.s.tasks id).1 := by
        intro he
        rw [← he, hb.2, hxr] at hnp
        exact absurd hnp (by decide)
      rw [return_task_ne hne]
      exact hb.2
  · exact opt_pure hw.1

/-- The place a return of a task's own step sends it to is a step of its line. -/
theorem returnPlace_step {c : Task} (hs : (stepAt c c.«at»).2 = true) : (stepAt c (returnPlace c 0)).2 = true := by
  unfold returnPlace
  have h0 : ¬ ((0 : Int64) > 0) := by decide
  simp only [h0, ↓reduceIte]
  split
  · rename_i ht
    exact ProgressEntry.returnTarget_step (by simpa using ht)
  · exact hs

/-- **`transition(TriggerReviewRejected)` moves as `Moves` says**, its task running at a step: an attester on a plan
that attests returns or holds its failed inputs (`moves_engineReturnAttested`); any other task returns to its return
place, a step of its line, idle. -/
theorem moves_engineReturnWork {s : State} {y : Stepping} {ti : Nat} {row : Row} (h : Moves s y.s)
    (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62) (hP : PassedAtEnd s)
    (hr : (y.s.tasks.getD ti default).state = TaskRunning)
    (hs : (stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).2 = true) :
    Opt (fun z => Moves s z.s) (engineReturnWork y ti row) := by
  unfold engineReturnWork
  dsimp only
  split
  · rename_i hg
    simp only [Bool.and_eq_true, Bool.not_eq_true'] at hg
    exact moves_engineReturnAttested h hB hP hr hs hg.1.1 hg.1.2
  · have hlt := lt_of_running hr
    refine opt_pure (moves_engineEnter (Moves.arrived (h.put (by frame_rfl) rfl
      ⟨rfl, rfl, ⟨rfl, rfl⟩, rfl, rfl, Or.inr (Or.inr ⟨⟨hr, rfl⟩, returnPlace_step hs⟩)⟩)) ?_)
    show ((y.s.tasks.set ti _).getD ti default).wait = ""
    rw [C5Frames.getD_set_self hlt]

/-- **The engine's settle of a review round moves as `Moves` says.** A task waiting for a verifying stays as it was.
Otherwise, a round that rejects or approves is open, so its loaded task runs at a step (`running_of_open`). A rejection
writes evidence and returns or holds the work (`moves_engineReturnWork`); an approval writes evidence and moves the
task on (`moves_engineMoveOn`); a stuck round writes only rows, linked decisions and the engine's tells. -/
theorem moves_engineSettleReview {s : State} {y : Stepping} {ti : Nat} {row : Row} {before : Round}
    {said : String} {answered : Bool} (h : Moves s y.s) (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hP : PassedAtEnd s) (hl : LoadedState (y.s.tasks.getD ti default)) :
    Opt (fun z => Moves s z.s) (engineSettleReview y ti row before said answered) := by
  unfold engineSettleReview
  dsimp only
  split
  · exact opt_pure h
  have hrun : (engineReviewRound y.s (y.s.tasks.getD ti default) row y.«at»).outcome = .roundRejected ∨
      (engineReviewRound y.s (y.s.tasks.getD ti default) row y.«at»).outcome = .roundApproved →
      (y.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).2 = true :=
    fun ho => running_of_open (open_of_outcome ho) hl
  split
  · rename_i hrj
    obtain ⟨hr, hs⟩ := hrun (Or.inl (by simpa using hrj))
    have he := rejected_frame y (y.s.tasks.getD ti default) row
      (engineReviewRound y.s (y.s.tasks.getD ti default) row y.«at»).other
    have ht : (engineRejectedAttestation y (y.s.tasks.getD ti default) row
        (engineReviewRound y.s (y.s.tasks.getD ti default) row y.«at»).other).2.s.tasks = y.s.tasks := he.2
    split
    · split
      · exact opt_pure (moves_engineRejected h)
      · exact moves_engineReturnWork (moves_engineRejected h) hB hP (by rw [ht]; exact hr) (by rw [ht]; exact hs)
    · exact moves_engineReturnWork h hB hP hr hs
  · split
    · rename_i hap
      obtain ⟨hr, hs⟩ := hrun (Or.inr (by simpa using hap))
      have he := (approveAttestation_shape y (y.s.tasks.getD ti default) row).1
      have ht : (approveAttestation y (y.s.tasks.getD ti default) row).2.s.tasks = y.s.tasks := by rw [he.2]
      split
      · exact opt_pure (h.evidence he)
      · exact moves_engineMoveOn (h.evidence he) (by rw [ht]; exact hr) (by rw [ht]; exact hs)
          (by rw [ht]; exact h.bound hB ti)
    · split
      · split
        · exact opt_pure (moves_engineTellStuckMergeState h)
        · exact opt_pure (moves_engineStuckRound h)
      · exact opt_pure h

theorem moves_fst_ite {s : State} {c : Prop} [Decidable c] {a b : State × List Effect} (ha : Moves s a.1)
    (hb : Moves s b.1) : Moves s (if c then a else b).1 := by
  split
  · exact ha
  · exact hb

/-- The handler's exit after its settle: the settle's state, or, where it errs, the state the handler read. -/
theorem moves_settleMatch {s : State} {o : Option Stepping} (h : ∀ st, o = some st → Moves s st.s) :
    Moves s (match o with
      | some settled => (settled.s, settled.effects)
      | none => ((s, []) : State × List Effect)).1 := by
  cases o with
  | none => exact Moves.refl s
  | some st => exact h st rfl

/-- **The review handler moves as `Moves` says**, its task loaded: each exit is the state it read, a stepping it reached
by frames (the review consumed, a refusal or decision on the reviewer's row and the linked pull requests), the settle of
the round from one (`moves_engineSettleReview`), or, where that settle errs, the state it read. -/
theorem moves_reviewHandler {s : State} {«at» : Core.Time} {v : ReviewFact}
    (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62) (hP : PassedAtEnd s)
    (hl : LoadedState (s.tasks.getD (taskIndex s.tasks v.task).1 default)) :
    Moves s (Workflow.reviewHandler s «at» v).1 := by
  unfold Workflow.reviewHandler
  generalize hx : taskIndex s.tasks v.task = x at hl
  obtain ⟨ti, found⟩ := x
  generalize hb : ({ s := s, effects := [], «at» } : Stepping) = b
  have hK : Moves s b.s := by rw [← hb]; exact Moves.refl s
  have hbs : b.s = s := by rw [← hb]
  dsimp only [Id.run, pure, bind]
  dsimp only at hl
  have hl' : LoadedState (b.s.tasks.getD ti default) := by rw [hbs]; exact hl
  have hK2 : Moves s (seeReview b v).s := hK.seeReview v
  have hl2 : LoadedState ((seeReview b v).s.tasks.getD ti default) := by rw [seeReview_tasks]; exact hl'
  generalize seeReview b v = b2 at hK2 hl2
  generalize s.tasks.getD ti default = t
  generalize rowAt s.rows t.id (rolePlace t Reviewer) Reviewer = row0
  generalize (entryRun s.runs t.id (rolePlace t Reviewer) Reviewer).1 = en
  repeat' (first
    | with_reducible refine moves_fst_ite ?_ ?_
    | refine moves_settleMatch fun st hst => ?_)
  all_goals first
    | with_reducible exact Moves.refl s
    | with_reducible exact hK
    | with_reducible exact hK2
    | (refine moves_engineSettleReview ?_ hB hP ?_ _ hst
       · first | exact hK.congr (by frame_rfl) rfl | exact hK2.congr (by frame_rfl) rfl
       · first | exact hl' | exact hl2)

/-- **The settle of a review round moves as `Moves` says**, its task loaded (`moves_engineSettleReview`); where the
settle errs it writes nothing. -/
theorem moves_roundSettle {s : State} {«at» : Core.Time} {task : String} {before : Round} {said : String}
    {answered : Bool} (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62) (hP : PassedAtEnd s)
    (hl : LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default)) :
    Moves s (roundSettle s «at» task before said answered).1 := by
  unfold roundSettle
  generalize hx : taskIndex s.tasks task = x at hl
  obtain ⟨ti, found⟩ := x
  dsimp only at hl ⊢
  cases found
  · exact Moves.refl s
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    split
    · rename_i st hst
      exact moves_engineSettleReview (y := { s := s, effects := [], «at» }) (Moves.refl s) hB hP hl st hst
    · exact Moves.refl s

/-- **A write of the engine's review handler keeps every task's history, but the starts it hands off**
(`EngineWrite.reviewHandler`), its reviewed task loaded: the write moves as `Moves` says (`moves_reviewHandler`), so
`ledger_moves`. -/
theorem ledger_reviewHandler {P : List (String × Int64)} {s : State} {«at» : Core.Time} {v : ReviewFact}
    (hC : Contract s) (hl : LoadedState (s.tasks.getD (taskIndex s.tasks v.task).1 default)) (hL : Ledger P s) :
    Ledger ((P ++ handedOff s (Workflow.reviewHandler s «at» v).1).filter fun p => p ∉ ([] : List (String × Int64)))
      (Workflow.reviewHandler s «at» v).1 :=
  ledger_moves hC.1.1 (moves_reviewHandler hC.1.2.2 (passedAtEnd_of_ledger hL) hl)
    (fun _ hx => not_mem_append_filter hx) hL

/-- **A write of the engine's settle of a review round keeps every task's history, but the starts it hands off**
(`EngineWrite.roundSettle`), its task loaded (`moves_roundSettle`, `ledger_moves`). -/
theorem ledger_roundSettle {P : List (String × Int64)} {s : State} {«at» : Core.Time} {task : String}
    {before : Round} {said : String} {answered : Bool} (hC : Contract s)
    (hl : LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default)) (hL : Ledger P s) :
    Ledger ((P ++ handedOff s (roundSettle s «at» task before said answered).1).filter
        fun p => p ∉ ([] : List (String × Int64)))
      (roundSettle s «at» task before said answered).1 :=
  ledger_moves hC.1.1 (moves_roundSettle hC.1.2.2 (passedAtEnd_of_ledger hL) hl)
    (fun _ hx => not_mem_append_filter hx) hL

end Writes

/-! ## Every write -/

/-- **Each engine write keeps the invariant within a fact** (`WriteKeeps`): from `InvAt P s`, a write `EngineWrite s s'
Q R` after which the contract, the absence of holds and the running steps hold leaves `InvAt ((P ++ Q).filter (· ∉ R))
s'`. Two cases rest on a `sorry`, each at a configuration of the plan's lists: a re-admission in p-guarantee-reach
PR-9's configuration (`Writes.ReadmitStalls`), and a write no constructor models (`unlisted`, admitting any state). -/
theorem writeKeeps : WriteKeeps := by
  intro s s' P Q R hI hW hC' hN' hO'
  obtain ⟨hC, -, hL, -⟩ := hI
  refine ⟨hC', hN', ?_, hO'⟩
  have hN : (s.tasks.map (·.id)).Nodup := hC.1.1
  have hnil : ∀ {Q : List (String × Int64)} (x : String × Int64),
      x ∉ (P ++ Q).filter (fun p => p ∉ ([] : List (String × Int64))) → x ∉ P :=
    fun _ hx => (Writes.not_mem_append_filter hx).1
  cases hW with
  | readAnswer i inputs digest compared _ _ _ _ =>
    exact Writes.ledger_keeps (Writes.keeps_readAnswer _ i inputs digest compared) hnil hL
  | joinAnswer i head inputs hj => exact Writes.ledger_joinAnswer hN hj hL
  | startRun r hg hrun => exact Writes.ledger_startRun hg hrun hL
  | runEnd r _ hover =>
    exact Writes.ledger_mono (fun x hx => (Writes.not_mem_append_filter hx).1) (Writes.ledger_runEnd hover hL)
  | gitHub pr linked rows tasks hgh => exact Writes.ledger_gitHub hgh hL
  | snapshot ra _ => exact Writes.ledger_keeps (Writes.keeps_snapshot _ ra) hnil hL
  | readmit s' hre =>
    by_cases hst : Writes.ReadmitStalls s'
    · -- SHARED stall: p-guarantee-reach PR-9 (re-admission as a workflow-core event). After-cutover PR: PR-9. Reached by: `Workflow.Progress.Stalls.readmit_stalls` and, for a task whose wait for its agent the re-admission ends, `Workflow.Progress.Stalls.readmit_agent_stalls` (ProgressStalls.lean)
      sorry
    · exact Writes.ledger_readmit hN hC.2.2.2.2.2.2.2.2.1.2 hre hst hL
  | readmitFresh s' hre => exact Writes.ledger_readmitFresh hre
  | firstPlan s' hfp => exact Writes.ledger_firstPlan hfp
  | runStarted s' hrs => exact Writes.ledger_runStarted hrs
  | ancestry tasks hanc => exact Writes.ledger_keeps (Writes.keeps_ancestry hanc) hnil hL
  | engineMove i t hi hid _ hcase => exact Writes.ledger_engineMove hN hi hid hcase hL
  | readyJoin i hi hu _ hst => exact Writes.ledger_readyJoin hN hi hu hst hL
  | moved m _ => exact Writes.ledger_keeps (Writes.Keeps.same rfl rfl rfl rfl rfl rfl rfl rfl) hnil hL
  | clearHandoff id rows linked _ =>
    exact Writes.ledger_keeps (Writes.Keeps.same rfl rfl rfl rfl rfl rfl rfl rfl) hnil hL
  | stopTask i hi _ => exact absurd hN' (Writes.not_noHolds_of_mem (Writes.mem_withTask hi) (Or.inl rfl))
  | childrenHold i cw since mf hi _ =>
    exact absurd hN' (Writes.not_noHolds_of_mem (s := childrenHeld s i cw since mf) (Writes.mem_withTask hi)
      (Or.inr (Or.inr rfl)))
  | wanted out => exact Writes.ledger_keeps (Writes.keeps_wanted _ out) hnil hL
  | reviewHandler «at» v hl => exact Writes.ledger_reviewHandler hC hl hL
  | roundSettle «at» task before said answered hl => exact Writes.ledger_roundSettle hC hl hL
  | unlisted s' =>
    -- GAP: EngineWrite.unlisted: engine writes no constructor models (engine-writes-1f57.md G1-G31, W1-W5). Closed by: the complete EngineWrite, proved on infra-6532/progress (INFRA-6532 plan task t-progress, dispatch://INFRA-6532/artifact/plan-md#b-t-progress), its own pull request after the cutover. A proof-coverage gap (assumption ledger R-1 and PG-W0: engine writes no constructor models), not a defect main shares.
    sorry

/-- info: 'Workflow.Progress.writeKeeps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms writeKeeps
/-- info: 'Workflow.Progress.Writes.ledger_readmit' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Writes.ledger_readmit
/-- info: 'Workflow.Progress.Writes.ledger_gitHub' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Writes.ledger_gitHub
/-- info: 'Workflow.Progress.Writes.heldStart_phase' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Writes.heldStart_phase
/-- info: 'Workflow.Progress.Writes.closeAct_noMergeWaits' depends on axioms: [propext] -/
#guard_msgs in #print axioms Writes.closeAct_noMergeWaits
/-- info: 'Workflow.Progress.Writes.ledger_reviewHandler' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Writes.ledger_reviewHandler
/-- info: 'Workflow.Progress.Writes.ledger_roundSettle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Writes.ledger_roundSettle

end Progress
end Workflow
