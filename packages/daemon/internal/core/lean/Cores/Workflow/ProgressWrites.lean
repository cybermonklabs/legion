import Cores.Workflow.Progress
import Cores.Workflow.C5Frames

/-!
# Each engine write keeps the invariant within a fact (`WriteKeeps`)

INFRA-6532. `writeKeeps` proves `Progress.WriteKeeps`: every write the engine makes between two core events of an issue
(`EngineWrite`) keeps every task's history (`Ledger`), the starts the write leaves owed added and the starts it gives
taken out. The contract, the absence of holds and the running steps after the write are hypotheses of `WriteKeeps`.

A task of the written state that the new list does not exempt carries what it carried before the write: the write
keeps each field `Carried` reads (the task's state, wait, place and line, whether the plan attests, the owed starts, the
open runs of the issue's generation, the held starts with the task `invalidAgentWait` finds for each, the issue's own
pull request and whether the set holds its close), or the write gives what the task carries:

- a read's answer writes joined inputs alone, and GitHub's state writes pull request fields and decisions alone, a
  merged pull request staying merged where it merged; where the issue's own pull request newly merges to main, each
  task idle at its merge is exempt (`mergeTakes`) (`Keeps`, `keeps_gitHub`);
- a join's answer, a re-admission and an engine move to a step exempt each task they leave to start (`Q`), and every
  other task of the state stands as it stood (`ledger_withTask`, `ledger_readmit`);
- the start of a run opens the run its task, running idle at that step, carries (`OpenRunAt`, `ledger_startRun`);
- the end of a run that is over leaves its idle task owed a new start there (`RunOver`, `ledger_runEnd`);
- an engine move to finished leaves its task verifying or done, waiting for nothing (`ledger_engineMove`);
- no clause of `Carried` reads the running steps or the issue's place in the workflow (`Keeps`).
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

/-! ## The fields of a task `Carried` reads -/

/-- Two tasks agree on each field `Carried` and `invalidAgentWait` read: id, line, place, state, wait, and whether the
owner runs the task's retro (`claimOf`). -/
def Same (t' t : Task) : Prop :=
  t'.id = t.id ∧ t'.line = t.line ∧ t'.«at» = t.«at» ∧ t'.state = t.state ∧ t'.wait = t.wait ∧
    t'.ownersRetro = t.ownersRetro

theorem Same.refl (t : Task) : Same t t := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem stepAt_line {t' t : Task} (h : t'.line = t.line) (p : Int64) : stepAt t' p = stepAt t p := by
  unfold stepAt; rw [h]

theorem Same.phase {t' t : Task} (h : Same t' t) : phaseAt t' = phaseAt t := by
  unfold phaseAt; rw [stepAt_line h.2.1, h.2.2.1]

theorem Same.idle {t' t : Task} (h : Same t' t) : Idle t' ↔ Idle t := by
  unfold Idle; rw [h.2.2.2.1, h.2.2.2.2.1]

/-- A task written at index `i` that agrees with the task there field by field. -/
theorem same_set {l : List Task} {i : Nat} {x : Task} (hx : Same x (l.getD i default)) (k : Nat) :
    Same ((l.set i x).getD k default) (l.getD k default) := by
  by_cases hik : i = k
  · subst hik
    by_cases hlt : i < l.length
    · rw [C5Frames.getD_set_self hlt]; exact hx
    · rw [getD_ge (by simp; omega), getD_ge (by omega)]; exact Same.refl _
  · rw [getD_set_ne hik]; exact Same.refl _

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
  obtain ⟨-, hl, hat, hst, hw, hr⟩ := hT
  unfold invalidAgentWait claimOf
  rw [hidx]
  generalize taskIndex s.tasks w.task = p at hl hat hst hw hr
  rcases p with ⟨ti, found⟩
  simp only [Id.run, hg, ho, stepAt_line hl, hat, hst, hw, hr]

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

/-- The issue's own pull request, as an idle task at its merge reads it (`Carried`'s merge clause): merged only into
the issue's base or with the close held. -/
def MergeHeld (s : State) : Prop :=
  s.pullRequest.state = PullRequestMerged → s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true

/-- `Carried` read in `s'` from `s`, clause by clause: the task's fields agree, the plan attests as it did, and the
merge an idle task at its merge reads, the history of an idle task and of a task waiting for its agent carry over. -/
theorem carried_frame {s s' : State} {t' t : Task} (hT : Same t' t) (hat : s'.attests = s.attests)
    (hmq : Idle t → phaseAt t = Merging → MergeHeld s → MergeHeld s')
    (hidle : Idle t → IdleCarried s t → IdleCarried s' t')
    (hheld : t.state = TaskRunning → t.wait = WaitAgent → ∀ i, HeldStart s t i → HeldStart s' t' i)
    (h : Carried s t) : Carried s' t' := by
  have hidl := hT.idle
  have hphs := hT.phase
  obtain ⟨-, hl, hpl, hst, hw, -⟩ := hT
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8⟩ := h
  refine ⟨by rw [hst]; exact h1, by rw [hst, hw]; exact h2, fun hr => ?_, fun hp => ?_, fun hp => ?_,
    fun hi hph => ?_, fun hi => ?_, fun hr ha => ?_⟩
  · rw [hpl, stepAt_line hl]; exact h3 (hst ▸ hr)
  · rw [hat]; exact h4 (by rw [← hst, ← hw]; exact hp)
  · rw [hpl, hl]; exact h5 (hst ▸ hp)
  · have hi' : Idle t := hidl.1 hi
    have hph' : phaseAt t = Merging := hphs.symm.trans hph
    exact hmq hi' hph' (h6 hi' hph')
  · have hi' : Idle t := hidl.1 hi
    exact hidle hi' (h7 hi')
  · obtain ⟨i, hi⟩ := h8 (hst ▸ hr) (hw ▸ ha)
    exact ⟨i, hheld (hst ▸ hr) (hw ▸ ha) i hi⟩

/-- `Carried` read in `s'` from `s` where `s'` keeps every field `Carried` reads outside the tasks (the open runs as
`hrun` gives them, the merge as `hmq` does), and the task `invalidAgentWait` finds for the task's id agrees field by
field. -/
theorem carried_keeps {s s' : State} {t' t : Task} (hg : s'.generation = s.generation)
    (ha : s'.ownArchitect = s.ownArchitect) (hat : s'.attests = s.attests) (ho : s'.owed = s.owed)
    (hrun : Idle t → OpenRunAt s t → IdleCarried s' t') (hw : s'.agentWaiters = s.agentWaiters)
    (hm : s.pullRequest.state = PullRequestMerged → s.pullRequest.mergedIntoIssueBase = true →
      s'.pullRequest.state = PullRequestMerged ∧ s'.pullRequest.mergedIntoIssueBase = true)
    (hmq : Idle t → phaseAt t = Merging → MergeHeld s → MergeHeld s')
    (hidx : taskIndex s'.tasks t.id = taskIndex s.tasks t.id)
    (hfound : Same (s'.tasks.getD (taskIndex s.tasks t.id).1 default) (s.tasks.getD (taskIndex s.tasks t.id).1 default))
    (hT : Same t' t) (h : Carried s t) : Carried s' t' := by
  refine carried_frame hT hat hmq (fun hi hc => ?_) (fun _ _ i hi => ?_) h
  · rcases hc with hc | hc | hc | ⟨h1, h2, h3⟩
    · exact Or.inl (startOwed_of ho hT.1 hT.2.2.1 hc)
    · exact hrun hi hc
    · exact Or.inr (Or.inr (Or.inl (hT.phase.trans hc)))
    · exact Or.inr (Or.inr (Or.inr ⟨hT.phase.trans h1, hm h2 h3⟩))
  · refine heldStart_of hw hg hT.1 hT.2.2.1 (fun w hwt => invalidAgentWait_eq hg ha ?_ ?_) hi
    · rw [hwt]; exact hidx
    · rw [hwt]; exact hfound

/-- The open runs only grow: the open run a task carried stays. -/
theorem run_kept {s s' : State} {t' t : Task} (hr : ∀ r ∈ s.openRuns, r ∈ s'.openRuns)
    (hg : s'.generation = s.generation) (hT : Same t' t) (_ : Idle t) (h : OpenRunAt s t) : IdleCarried s' t' :=
  Or.inr (Or.inl (openRunAt_of hr hg hT.1 hT.2.2.1 h))

theorem ledger_mono {P E : List (String × Int64)} {s : State} (hE : ∀ x, x ∉ E → x ∉ P) (h : Ledger P s) :
    Ledger E s :=
  fun t ht hn => h t ht (hE _ hn)

theorem not_mem_append_filter {P Q : List (String × Int64)} {x : String × Int64}
    (h : x ∉ (P ++ Q).filter fun p => p ∉ ([] : List (String × Int64))) : x ∉ P ∧ x ∉ Q := by
  constructor <;> intro hx <;> apply h <;> simp [hx]

theorem mem_handOffs {s : State} {u : Task} (hu : u ∈ s.tasks) (hr : u.state = TaskRunning)
    (hs : (stepAt u u.«at»).2 = true) (hw : u.wait = "" ∨ u.wait = WaitAgent) : (u.id, u.«at») ∈ handOffs s := by
  unfold handOffs
  refine List.mem_map.2 ⟨u, List.mem_filter.2 ⟨hu, ?_⟩, rfl⟩
  rcases hw with hw | hw <;> simp [hr, hs, hw]

/-! ## Writes that keep every field `Carried` reads -/

/-- `s'` keeps every field outside the tasks that `Carried` reads, the merge an idle task at its merge reads unless the
task is exempt by `X`, and its tasks agree with `s`'s field by field. -/
structure Keeps (X : List (String × Int64)) (s s' : State) : Prop where
  gen : s'.generation = s.generation
  arch : s'.ownArchitect = s.ownArchitect
  attests : s'.attests = s.attests
  owed : s'.owed = s.owed
  runs : s'.openRuns = s.openRuns
  waiters : s'.agentWaiters = s.agentWaiters
  merged : s.pullRequest.state = PullRequestMerged → s.pullRequest.mergedIntoIssueBase = true →
    s'.pullRequest.state = PullRequestMerged ∧ s'.pullRequest.mergedIntoIssueBase = true
  mergeHeld : ∀ t ∈ s.tasks, Idle t → phaseAt t = Merging → (t.id, t.«at») ∉ X → MergeHeld s → MergeHeld s'
  len : s'.tasks.length = s.tasks.length
  tasks : ∀ k, Same (s'.tasks.getD k default) (s.tasks.getD k default)

/-- A write of no field `Carried` reads. -/
theorem Keeps.same {s s' : State} (hg : s'.generation = s.generation) (ha : s'.ownArchitect = s.ownArchitect)
    (hat : s'.attests = s.attests) (ho : s'.owed = s.owed) (hr : s'.openRuns = s.openRuns)
    (hw : s'.agentWaiters = s.agentWaiters) (hp : s'.pullRequest = s.pullRequest) (hc : s'.closeHeld = s.closeHeld)
    (ht : s'.tasks = s.tasks) : Keeps [] s s' :=
  ⟨hg, ha, hat, ho, hr, hw, fun h1 h2 => by rw [hp]; exact ⟨h1, h2⟩,
    fun _ _ _ _ _ h => by unfold MergeHeld; rw [hp, hc]; exact h, by rw [ht], fun _ => by rw [ht]; exact Same.refl _⟩

theorem ledger_keeps {P E X : List (String × Int64)} {s s' : State} (hK : Keeps X s s')
    (hE : ∀ x, x ∉ E → x ∉ P ∧ x ∉ X) (hL : Ledger P s) : Ledger E s' := by
  intro u hu hnot
  obtain ⟨k, hk, rfl⟩ := mem_getD hu
  have hS := hK.tasks k
  have hkl : k < s.tasks.length := hK.len ▸ hk
  obtain ⟨hnP, hnX⟩ := hE _ hnot
  rw [hS.1, hS.2.2.1] at hnP hnX
  exact carried_keeps hK.gen hK.arch hK.attests hK.owed (run_kept (fun r hr => hK.runs ▸ hr) hK.gen hS)
    hK.waiters hK.merged (fun hi hph => hK.mergeHeld _ (getD_mem hkl) hi hph hnX)
    (C5Frames.taskIndex_ids (ids_of_same hK.len hK.tasks) _) (hK.tasks _) hS (hL _ (getD_mem hkl) hnP)

/-- The answer of a read writes the task's joined inputs alone. -/
theorem keeps_readAnswer (s : State) (i : Nat) (inputs : List Input) :
    Keeps [] s (withTask s i { (s.tasks.getD i default) with joinedInputs := inputs }) :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun h1 h2 => ⟨h1, h2⟩, fun _ _ _ _ _ h => h, List.length_set,
    same_set ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩⟩

/-- GitHub's state writes the pull requests and the decisions alone, a merged pull request staying merged where it
merged; where the issue's own pull request newly merges to main, each task idle at its merge is exempt
(`mergeTakes`). -/
theorem keeps_gitHub {s : State} {pr : PullRequest} {linked : List PullRequest} {rows : List Row} {tasks : List Task}
    (h : GitHubWrite s pr rows tasks) : Keeps (mergeTakes s pr) s { s with pullRequest := pr, linked, rows, tasks } := by
  obtain ⟨hpr, -, -, hlen, ht⟩ := h
  refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun h1 h2 => ?_, fun t hts hi hph hx hs hm => ?_, hlen, fun k => ?_⟩
  · obtain ⟨h3, h4⟩ := hpr h1
    exact ⟨h3, h4.trans h2⟩
  · show pr.mergedIntoIssueBase = true ∨ s.closeHeld = true
    by_cases hsm : s.pullRequest.state = PullRequestMerged
    · obtain ⟨-, hb⟩ := hpr hsm
      rw [hb]; exact hs hsm
    · cases hb : pr.mergedIntoIssueBase
      · exfalso
        apply hx
        unfold mergeTakes
        rw [ite_eq_left_iff.mpr (fun hn => absurd ⟨hsm, hm, hb⟩ hn)]
        exact List.mem_map.2 ⟨t, List.mem_filter.2 ⟨hts, by simp [hi.1, hi.2, hph]⟩, rfl⟩
      · exact Or.inl rfl
  · show Same (tasks.getD k default) (s.tasks.getD k default)
    by_cases hk : k < tasks.length
    · rw [(ht k hk).1]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
    · rw [getD_ge (by omega), getD_ge (by omega)]; exact Same.refl _

/-- The running steps are read by no clause of `Carried`. -/
theorem keeps_snapshot (s : State) (ra : List AgentOccupant) : Keeps [] s { s with runningAgents := ra } :=
  Keeps.same rfl rfl rfl rfl rfl rfl rfl rfl rfl

/-- Whether the issue wants agents is read by no clause of `Carried`. -/
theorem keeps_wanted (s : State) (out : Bool) : Keeps [] s { s with outOfWorkflow := out } :=
  Keeps.same rfl rfl rfl rfl rfl rfl rfl rfl rfl

/-! ## The end of a run -/

/-- The end of a run that is over keeps every task's history: an idle task whose open run it ends is owed a new start
at that place (`RunOver`). -/
theorem ledger_runEnd {P : List (String × Int64)} {s : State} {r : OpenRun} (hover : RunOver s r)
    (hL : Ledger P s) : Ledger P { s with openRuns := s.openRuns.erase r } := by
  intro u hu hnot
  refine carried_keeps (s := s) rfl rfl rfl rfl (fun hi hc => ?_) rfl (fun h1 h2 => ⟨h1, h2⟩) (fun _ _ h => h) rfl
    (Same.refl _) (Same.refl _) (hL u hu hnot)
  obtain ⟨r0, hm, h1, h2, h3⟩ := hc
  by_cases he : r0 = r
  · subst he
    rcases hover with hne | hall
    · exact absurd h3 hne
    · exact Or.inl (hall u hu h1.symm hi h2.symm)
  · exact Or.inr (Or.inl ⟨r0, (List.mem_erase_of_ne he).2 hm, h1, h2, h3⟩)

/-! ## The start of a run -/

/-- The start of a run gives its task's start: that task runs idle at the step of that place, its merge not one GitHub
already made (`startRun`'s premise), and carries the run the write opens; every other task carries what it carried, the
open runs only growing. -/
theorem ledger_startRun {P : List (String × Int64)} {s : State} {r : OpenRun} (hg : r.generation = s.generation)
    (hrun : ∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place →
      t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
        (phaseAt t = Merging → s.pullRequest.state = PullRequestMerged →
          s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true))
    (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ [(r.task, r.place)]) { s with openRuns := s.openRuns ++ [r] } := by
  intro u hu hnot
  by_cases he : u.id = r.task ∧ u.«at» = r.place
  · obtain ⟨hs, hw, hstep, hmerge⟩ := hrun u hu he.1 he.2
    have hna : u.wait ≠ WaitAgent := by rw [hw]; decide
    have hnp : u.state ≠ TaskPassed := by rw [hs]; decide
    have hnw : u.wait ≠ WaitAttestation := by rw [hw]; decide
    refine ⟨Or.inl hs, Or.inl hw, fun _ => hstep, fun hp => (hp.elim hnp hnw).elim, fun hp => absurd hp hnp,
      fun _ hph => hmerge hph,
      fun _ => Or.inr (Or.inl ⟨r, List.mem_append_right _ (List.mem_singleton_self _), he.1.symm, he.2.symm, hg⟩),
      fun _ ha => absurd ha hna⟩
  · have hn : (u.id, u.«at») ∉ P := by
      intro hp
      apply hnot
      simp only [List.append_nil, List.mem_filter, List.mem_singleton, Prod.mk.injEq, decide_eq_true_eq]
      exact ⟨hp, he⟩
    exact carried_keeps (s := s) rfl rfl rfl rfl
      (run_kept (fun r0 h0 => List.mem_append_left _ h0) rfl (Same.refl _)) rfl
      (fun h1 h2 => ⟨h1, h2⟩) (fun _ _ h => h) rfl (Same.refl _) (Same.refl _) (hL u hu hn)

/-! ## Writes of one task -/

/-- A write of the task at index `i`, a task of the state, keeps the history of every other task: with distinct ids,
the task each held start of another task finds stands where it stood. The written task carries what `hx` gives, or is
exempt. -/
theorem ledger_withTask {P E : List (String × Int64)} {s : State} {i : Nat} {x : Task}
    (hN : (s.tasks.map (·.id)).Nodup) (hid : (s.tasks.getD i default).id = x.id) (hi : i < s.tasks.length)
    (hE : ∀ y : String × Int64, y ∉ E → y.1 ≠ x.id → y ∉ P)
    (hx : (x.id, x.«at») ∉ E → Carried (withTask s i x) x) (hL : Ledger P s) : Ledger E (withTask s i x) := by
  intro u hu hnot
  obtain ⟨m, hm, rfl⟩ := mem_getD hu
  have hml : m < s.tasks.length := by simpa [withTask] using hm
  by_cases hmi : i = m
  · subst hmi
    have hget : (withTask s i x).tasks.getD i default = x := C5Frames.getD_set_self hml
    rw [hget] at hnot ⊢
    exact hx hnot
  · have hget : (withTask s i x).tasks.getD m default = s.tasks.getD m default := getD_set_ne hmi
    rw [hget] at hnot ⊢
    have hne : (s.tasks.getD m default).id ≠ x.id := by
      rw [← hid]; intro h
      have h1 := C5Frames.taskIndex_nodup hN hml
      rw [h, C5Frames.taskIndex_nodup hN hi] at h1
      exact hmi (Prod.mk.inj h1).1
    have hn : ((s.tasks.getD m default).id, (s.tasks.getD m default).«at») ∉ P := hE _ hnot hne
    refine carried_keeps (s := s) rfl rfl rfl rfl (run_kept (fun _ h0 => h0) rfl (Same.refl _)) rfl
      (fun h1 h2 => ⟨h1, h2⟩) (fun _ _ h => h) (C5Frames.taskIndex_ids (C5Frames.map_id_set hid) _) ?_
      (Same.refl _) (hL _ (getD_mem hml) hn)
    rw [C5Frames.taskIndex_nodup hN hml]
    show Same ((withTask s i x).tasks.getD m default) _
    rw [hget]; exact Same.refl _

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
    (fun h => absurd (List.mem_singleton_self _) (not_mem_append_filter h).2) hL

/-- A task that is verifying or done and waits for nothing carries what it must. -/
theorem carried_done {s : State} {t : Task} (hd : isDone t = true) (hw : t.wait = "") : Carried s t := by
  have hst : t.state = TaskVerifying ∨ t.state = TaskDone := by
    unfold isDone at hd; simpa using hd
  have hr : t.state ≠ TaskRunning := by rcases hst with h | h <;> rw [h] <;> decide
  have hp : t.state ≠ TaskPassed := by rcases hst with h | h <;> rw [h] <;> decide
  have hwa : t.wait ≠ WaitAttestation := by rw [hw]; decide
  exact ⟨Or.inr (Or.inr hst), Or.inl hw, fun h => absurd h hr, fun h => (h.elim hp hwa).elim, fun h => absurd h hp,
    fun h => absurd h.1 hr, fun h => absurd h.1 hr, fun h => absurd h hr⟩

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
  rcases hcase with ⟨hd, hw⟩ | ⟨hr, -, -⟩
  · simp only [done_finished hd, ↓reduceIte, List.append_nil]
    refine ledger_withTask hN hid.symm hi (fun y hy hne hp => hy ?_) (fun _ => carried_done hd hw) hL
    refine List.mem_filter.2 ⟨hp, ?_⟩
    simp only [List.mem_singleton, decide_eq_true_eq]
    intro he; apply hne; rw [he, hid]
  · simp only [running_not_finished hr, Bool.false_eq_true, ↓reduceIte]
    exact ledger_withTask hN hid.symm hi (fun _ hy _ => (not_mem_append_filter hy).1)
      (fun h => absurd (List.mem_singleton_self _) (not_mem_append_filter h).2) hL

/-! ## A re-admission -/

/-- A re-admission carries each task whole but for its own pull request, which the new generation may drop: a carried
task carries what it carried, but where it runs at a step waiting for nothing or for its agent, and then the
re-admission leaves its start owed. -/
theorem ledger_readmit {P : List (String × Int64)} {s s' : State} (h : Readmitted s s') (hL : Ledger P s) :
    Ledger ((P ++ handOffs s').filter fun p => p ∉ ([] : List (String × Int64))) s' := by
  obtain ⟨-, -, hlen, ht, hs'⟩ := h
  intro u hu hnot
  obtain ⟨hnP, hnH⟩ := not_mem_append_filter hnot
  obtain ⟨k, hk, rfl⟩ := mem_getD hu
  have hkl : k < s.tasks.length := hlen ▸ hk
  have he := ht k hkl
  dsimp only at he
  have hS : Same (s'.tasks.getD k default) (s.tasks.getD k default) := by
    rw [he]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  rw [hS.1, hS.2.2.1] at hnP
  have hC := hL _ (getD_mem hkl) hnP
  have hstep : (s'.tasks.getD k default).state = TaskRunning →
      (stepAt (s'.tasks.getD k default) (s'.tasks.getD k default).«at»).2 = true := fun hr => by
    rw [hS.2.2.1, stepAt_line hS.2.1]; exact hC.2.2.1 (hS.2.2.2.1 ▸ hr)
  have hout : (s'.tasks.getD k default).state = TaskRunning →
      ¬ ((s'.tasks.getD k default).wait = "" ∨ (s'.tasks.getD k default).wait = WaitAgent) :=
    fun hr hw => hnH (mem_handOffs hu hr (hstep hr) hw)
  refine carried_frame (s := s) hS (by rw [hs']) (fun hi _ => ?_) (fun hi _ => ?_)
    (fun hr ha => ?_) hC
  · exact absurd (Or.inl ((hS.idle.2 hi).2)) (hout (hS.idle.2 hi).1)
  · exact absurd (Or.inl ((hS.idle.2 hi).2)) (hout (hS.idle.2 hi).1)
  · exact absurd (Or.inr (hS.2.2.2.2.1.trans ha)) (hout (hS.2.2.2.1.trans hr))

/-! ## Every write -/

end Writes

/-- **Each engine write keeps the invariant within a fact** (`WriteKeeps`): from `InvAt P s`, a write `EngineWrite s s'
Q R` after which the contract, the absence of holds and the running steps hold leaves `InvAt ((P ++ Q).filter (· ∉ R))
s'`. -/
theorem writeKeeps : WriteKeeps := by
  intro s s' P Q R hI hW hC' hN' hO'
  obtain ⟨hC, -, hL, -⟩ := hI
  refine ⟨hC', hN', ?_, hO'⟩
  have hN : (s.tasks.map (·.id)).Nodup := hC.1.1
  have hnil : ∀ {Q : List (String × Int64)} (x : String × Int64),
      x ∉ (P ++ Q).filter (fun p => p ∉ ([] : List (String × Int64))) → x ∉ P ∧ x ∉ ([] : List (String × Int64)) :=
    fun _ hx => ⟨(Writes.not_mem_append_filter hx).1, List.not_mem_nil⟩
  cases hW with
  | readAnswer i inputs => exact Writes.ledger_keeps (Writes.keeps_readAnswer _ i inputs) hnil hL
  | joinAnswer i head inputs hj => exact Writes.ledger_joinAnswer hN hj hL
  | startRun r hg hrun => exact Writes.ledger_startRun hg hrun hL
  | runEnd r _ hover =>
    exact Writes.ledger_mono (fun x hx => (Writes.not_mem_append_filter hx).1) (Writes.ledger_runEnd hover hL)
  | gitHub pr linked rows tasks hgh =>
    exact Writes.ledger_keeps (Writes.keeps_gitHub hgh) (fun _ hx => Writes.not_mem_append_filter hx) hL
  | snapshot ra _ => exact Writes.ledger_keeps (Writes.keeps_snapshot _ ra) hnil hL
  | readmit _ hre => exact Writes.ledger_readmit hre hL
  | engineMove i t hi hid _ hcase => exact Writes.ledger_engineMove hN hi hid hcase hL
  | wanted out => exact Writes.ledger_keeps (Writes.keeps_wanted _ out) hnil hL

/-- info: 'Workflow.Progress.writeKeeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms writeKeeps

end Progress
end Workflow
