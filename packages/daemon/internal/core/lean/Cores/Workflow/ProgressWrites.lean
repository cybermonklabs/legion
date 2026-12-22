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

/-- Two tasks agree on what `Carried` reads of their own pull request: its state and whether it merged into another
issue's branch. -/
def SamePull (t' t : Task) : Prop :=
  t'.pullState = t.pullState ∧ t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase

theorem SamePull.refl (t : Task) : SamePull t t := ⟨rfl, rfl⟩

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
  t.pullState = PullRequestMerged → t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true ∨ t.reruns ≠ []

theorem onMain_samePull {t' t : Task} (h : SamePull t' t) :
    onMainByOwnPullRequest t' = onMainByOwnPullRequest t := by
  unfold onMainByOwnPullRequest; rw [h.1, h.2]

theorem onMain_false_of {t : Task} (h : t.pullState ≠ PullRequestMerged) : onMainByOwnPullRequest t = false := by
  unfold onMainByOwnPullRequest; simp [h]

theorem onMain_true_of {t : Task} (h1 : t.pullState = PullRequestMerged) (h2 : t.pullMergedIntoIssueBase = false) :
    onMainByOwnPullRequest t = true := by
  unfold onMainByOwnPullRequest; simp [h1, h2]

theorem merged_of_onMain {t : Task} (h : onMainByOwnPullRequest t = true) :
    t.pullState = PullRequestMerged ∧ t.pullMergedIntoIssueBase = false := by
  unfold onMainByOwnPullRequest at h; simpa using h

theorem mergeHeld_keeps {s s' : State} {t' t : Task} (hp : SamePull t' t) (hc : s'.closeHeld = s.closeHeld)
    (hr : t'.reruns = t.reruns) (h : MergeHeld s t) : MergeHeld s' t' := by
  unfold MergeHeld at *; rw [hp.1, hp.2, hc, hr]; exact h

/-- The clauses of `Carried` that read only the task's line, place, state and wait, and whether the plan attests. -/
def Local (attests : Bool) (t : Task) : Prop :=
  (t.state = TaskRunning ∨ t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone) ∧
    (t.wait = "" ∨ t.state = TaskRunning ∧ (t.wait = WaitAgent ∨ t.wait = WaitJoin ∨ t.wait = WaitAttestation)) ∧
    (t.state = TaskRunning → (stepAt t t.«at»).2 = true ∨ t.«at» = 0 ∧ t.wait = "") ∧
    (t.state = TaskPassed ∨ t.wait = WaitAttestation → attests = true) ∧
    (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    (t.wait = WaitAttestation → implements t = true → merges t = true)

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
  refine carried_frame hT hat (fun _ _ hm => mergeHeld_keeps hp hc hT.2.2.2.2.2.2 hm) (fun hi hcar => ?_)
    (fun hr hwa hh => heldOwn_keeps hg ha hw hidx hfound hT (fun _ _ => hh) (hT.2.2.2.1.trans hr)
      (hT.2.2.2.2.1.trans hwa)) hrr h
  rcases hcar with hcar | hcar | hcar | ⟨h1, h2, h3⟩ | ⟨h1, h2⟩ | hcar
  · exact Or.inl (startOwed_of ho hT.1 hT.2.2.1 hcar)
  · exact hrun hi hcar
  · exact Or.inr (Or.inr (Or.inl (hT.phase.trans hcar)))
  · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hT.phase.trans h1, hp.1.trans h2, hp.2.trans h3⟩)))
  · refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hT.phase.trans h1, ?_⟩))))
    rw [hp.1, onMain_samePull hp, hc]; exact h2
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
    rel_set SamePull.refl ⟨rfl, rfl⟩, rfl⟩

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
    · rw [(ht k hk).1]; exact ⟨rfl, rfl⟩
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
            · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hph', Or.inr (Or.inr ⟨onMain_true_of h4 hb', hch⟩)⟩))))
            · exact (hmt hi h1 (onMain_false_of hnm) (onMain_true_of h4 hb') (by simpa using hch)).elim
      rcases h2 with h2 | h2 | ⟨h2, h3⟩
      · exact key (Or.inl h2)
      · exact key (Or.inr h2)
      · obtain ⟨hm1, hm2⟩ := merged_of_onMain h2
        obtain ⟨h4, h5⟩ := hmerged hm1
        exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
          ⟨hph', Or.inr (Or.inr ⟨onMain_true_of h4 (h5.trans hm2), h3⟩)⟩))))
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
          t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true) ∧
        (∀ p, MergeRerunAt t p → MergeRerunCarried s t p))
    (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ [(r.task, r.place)]) { s with openRuns := s.openRuns ++ [r] } := by
  refine ledger_intro (fun u hu => Ledger.passed hL hu)
    (fun u hu => heldOwn_keeps (s := s) rfl rfl rfl rfl (Same.refl _) (Same.refl _) (Ledger.held hL hu))
    (fun u hu hnot => ?_)
  by_cases he : u.id = r.task ∧ u.«at» = r.place
  · obtain ⟨hs, hw, hstep, hmerge, hrc⟩ := hrun u hu he.1 he.2
    have hna : u.wait ≠ WaitAgent := by rw [hw]; decide
    refine (carried_iff _ _ u).2 ⟨?_, fun _ hph hpm => (hmerge hph hpm).imp_right Or.inl,
      fun _ => Or.inr (Or.inl ⟨r, List.mem_append_right _ (List.mem_singleton_self _), he.1.symm, he.2.symm, hg⟩),
      fun _ ha => absurd ha hna, fun p hra _ => ?_⟩
    · unfold Local
      simp [hs, hw, hstep, TaskRunning, TaskPassed, TaskVerifying, TaskDone, WaitAgent, WaitJoin, WaitAttestation]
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

/-- `Carried` is `CarriedEx` with no start in progress. -/
theorem carried_of_nil {s : State} {t : Task} (h : CarriedEx [] s t) : Carried s t :=
  h.carried fun _ _ => List.not_mem_nil

/-- A task that is verifying or done and waits for nothing carries what it must. -/
theorem carried_done {s : State} {t : Task} (hd : isDone t = true) (hw : t.wait = "") : Carried s t := by
  have hst : t.state = TaskVerifying ∨ t.state = TaskDone := by
    unfold isDone at hd; simpa using hd
  have hr : t.state ≠ TaskRunning := by rcases hst with h | h <;> rw [h] <;> decide
  refine carried_of_nil ((carried_iff [] s t).2 ⟨?_, fun h => absurd h.1 hr, fun h => absurd h.1 hr,
    fun h => absurd h hr, fun _ hra _ => absurd hra.1.1 hr⟩)
  unfold Local
  rcases hst with h | h <;>
    simp [h, hw, TaskRunning, TaskPassed, TaskVerifying, TaskDone, WaitAgent, WaitJoin, WaitAttestation]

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
      rcases ((carried_iff _ s _).1 hC).1.2.1 with h0 | ⟨hr, -⟩
      · rw [hwa] at h0; exact absurd h0 (by decide)
      · exact hr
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
    · rcases h with h | h
      · rw [hr'] at h; exact absurd h (by decide)
      · rw [hw'] at h; exact absurd h (by decide)
    · rw [hr'] at h; exact absurd h (by decide)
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
  simp [hs, hw, h0, TaskRunning, TaskPassed, TaskVerifying, TaskDone, WaitAgent, WaitJoin, WaitAttestation]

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
    fun _ h => absurd (h.symm.trans hw) (by decide), fun p hra _ => absurd hra.1 hni⟩)
  refine ⟨Or.inl hr, Or.inr ⟨hr, Or.inr (Or.inl hw)⟩, fun _ => Or.inl hs, fun h => ?_, fun h => ?_, fun h => ?_⟩
  · rcases h with h | h
    · exact absurd (hr.symm.trans h) (by decide)
    · exact absurd (hw.symm.trans h) (by decide)
  · exact absurd (hr.symm.trans h) (by decide)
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

/-! ## Task moves

A write that satisfies `Moves` preserves the fields outside tasks that `Carried` reads (`Frame`). Each task keeps its
id, line, pull request, reruns and whether the owner runs its retro. It either keeps the other fields `Carried` reads,
carries what it must in any state of the same plan (`Settled`), or runs idle at a step (`MovedTask`). -/

/-- A task that carries what it must in any state of a plan that attests as `a` says: `Local`, and neither idle nor
waiting for its agent, so it reads no history and no held start. -/
def Settled (a : Bool) (t : Task) : Prop := Local a t ∧ ¬ Idle t ∧ t.wait ≠ WaitAgent

/-- What a write leaves at a task's index: a task that agrees on the fields `Same` reads, is settled, or runs idle at a
step. In all cases it keeps its id, line, own pull request, reruns and whether the owner runs its retro. -/
def MovedTask (a : Bool) (t' t : Task) : Prop :=
  t'.id = t.id ∧ t'.line = t.line ∧ SamePull t' t ∧ t'.ownersRetro = t.ownersRetro ∧ t'.reruns = t.reruns ∧
    (Same t' t ∨ Settled a t' ∨ Idle t' ∧ (stepAt t' t'.«at»).2 = true)

theorem Same.trans {a b c : Task} (h1 : Same a b) (h2 : Same b c) : Same a c :=
  ⟨h1.1.trans h2.1, h1.2.1.trans h2.2.1, h1.2.2.1.trans h2.2.2.1, h1.2.2.2.1.trans h2.2.2.2.1,
    h1.2.2.2.2.1.trans h2.2.2.2.2.1, h1.2.2.2.2.2.1.trans h2.2.2.2.2.2.1, h1.2.2.2.2.2.2.trans h2.2.2.2.2.2.2⟩

theorem SamePull.trans {a b c : Task} (h1 : SamePull a b) (h2 : SamePull b c) : SamePull a c :=
  ⟨h1.1.trans h2.1, h1.2.trans h2.2⟩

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

/-- What a task move preserves: the frame outside tasks, the number of tasks and `MovedTask` at every index. -/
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

/-- A write satisfying `Moves` keeps the task ledger except for starts it hands off. An unchanged task carries what
it carried. A settled task carries what it must in any state of the same plan. A task idle at a step either has its
start handed off or was already idle there and carries its earlier history (`carried_idle`). The new exemption list
`E` includes all starts `P` exempted and all starts the write hands off. -/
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

end Progress
end Workflow
