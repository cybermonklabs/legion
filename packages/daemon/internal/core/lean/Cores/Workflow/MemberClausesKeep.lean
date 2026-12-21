import Cores.Workflow.AgentWaitRules
import Cores.Workflow.HandGroupFacts
import Cores.Workflow.C5Frames
import Cores.Workflow.C5Queue
import Cores.Workflow.ProofsAttest

namespace Workflow

def OccBefore (a b : AgentOccupant) : Prop := a.task < b.task ∨ a.task = b.task ∧ a.place < b.place

instance (a b : AgentOccupant) : Decidable (OccBefore a b) := by unfold OccBefore; infer_instance

def noticeOf (n : Notice) : Effect := { (default : Effect) with kind := EffectNotice, notice := n }

/-- The phase-finished notice an entry tells, numbered `id`: none when the notice has no kind. -/
def toldAt (n : Notice) (id : Core.EffectID) : List Effect := if n.kind = "" then [] else [{ noticeOf n with id }]

/-- The phase-finished notice an entry tells, unnumbered. -/
def told (n : Notice) : List Effect := if n.kind = "" then [] else [noticeOf n]

/-- The last effect id after the phase-finished notice is told from `x`. -/
def afterTold (n : Notice) (x : Core.EffectID) : Core.EffectID := if n.kind = "" then x else x + 1

def retroHeldOf (s : State) (T : Task) (hold : RetroHold) : Effect :=
  noticeOf { (default : Notice) with
    to := s.owner, kind := NoticeRetroHeld, task := T.id, place := T.«at», role := Implementer, phase := Retro,
    why := retroHeldWords s.issue hold }

def startedAgents (s : State) (t : Task) (step : LineStep) (claim : String) : List AgentOccupant :=
  if s.runningAgentsKnown = true ∧ t.id ≠ "" ∧ claim ≠ "" ∧ step.owner = false ∧ step.phase ≠ Merging then
    put s.runningAgents
      { task := t.id, place := t.«at», agent := (startIdentity s t step claim).planned,
        claimAgent := (startIdentity s t step claim).claim, childrenHeld := false }
      (fun a b => (compare a.task b.task).then (compare a.place b.place))
  else s.runningAgents

/-- The running agents once the retro's hold holds `t` (doc.go "State": the snapshot holds held steps too; "a retro's
agent is the implementer (R13)"; "OwnersRetro, no step of the task implements, so its owner does its retro"): where its
owner does not do its retro, its step at its last implementing place holds the agent, under that place's claim, as
`startedAgents` puts it; otherwise they are `s`'s. -/
def heldRetroAgents (s : State) (t : Task) : List AgentOccupant :=
  if t.ownersRetro = false ∧ (stepAt t (lastImplementation t)).2 = true then
    startedAgents s t (stepAt t (lastImplementation t)).1 (claimOf s t (lastImplementation t))
  else s.runningAgents

def HoldPoint (t : Task) : Prop :=
  (stepAt t t.«at»).1.phase = Retro ∨
    ((stepAt t t.«at»).1.phase = Merging ∧ ∀ line ∈ t.line, line.phase ≠ Retro)

instance (t : Task) : Decidable (HoldPoint t) := by unfold HoldPoint; infer_instance

def StartOutput (next : State) (before added : List Effect) (s' : State) (effs : List Effect) : Prop :=
  s' = { next with lastEffect := next.lastEffect + Int64.ofNat added.length } ∧ effs = before ++ added

/-- The rows once a held start's entry clears the reviewer's decision at its place, where one stands that no person
made. -/
def agentRows (rows : List Row) (t : Task) (step : LineStep) : List Row :=
  if (step.role == Reviewer && (rowOf rows t.id t.«at» step.role).2 &&
      !(rowOf rows t.id t.«at» step.role).1.decision.person &&
      (rowOf rows t.id t.«at» step.role).1.decision.state != "") = true then
    putRow rows { (rowOf rows t.id t.«at» step.role).1 with decision := default }
  else rows

/-- A held start its event may start: the waiter `j` of `s`, with an episode, of `s`'s generation, not stale and its
agent free (`AgentWaitRules`). -/
def StartReady (s : State) (j : Nat) : Prop :=
  (s.agentWaiters.getD j default).episode ≠ 0 ∧ (s.agentWaiters.getD j default).generation = s.generation ∧
    staleWait s (s.agentWaiters.getD j default) = "" ∧ WaitReady s j

instance (s : State) (j : Nat) : Decidable (StartReady s j) := by unfold StartReady; infer_instance

/-- The event names the held start `j` of `s`: a work point names only the start of its episode and subject; an
agent-available fact names every held start. -/
def Names (point : Option WorkPoint) (s : State) (j : Nat) : Prop :=
  ∀ p, point = some p → p.episode = (s.agentWaiters.getD j default).episode ∧
    p.subject = agentWaitSubject s.issue (s.agentWaiters.getD j default)

/--
The start of the held start `j` from the stepping `B` that is its task's own wait (doc.go "A held start", INFRA-6532
R7): the start closed `started`, the wait dropped and its task's wait cleared, no phase told. Then either the retro's
hold holds the task (held for children, the retro-held notice where that hold was not told yet, nothing owed), or the
task's place is entered from the wait's owe: the reviewer's decision there that no person made cleared, the tasks owed
there withdrawn as `entry superseded`, then the merge taken, or nothing more where the merge is in the issue's base, or
the task owed to the wait's claim with the wait's report, reason, failure and the group's reports it carries
(`fromAgentWait`), its run started on the head of that report where its task stands at a group of joined steps, and
where the pull request merged outside the issue's base, the close's hold told. The ready task is `waiting`: its told
record reset where a retro hold could apply. The effect counter ends past the start's effects (`StartOutput`); the
running agents gain the held retro's implementer (`heldRetroAgents`) or the owed step's agent (`startedAgents`), and
are kept at a merge.
-/
def StartFromOwn (B : Stepping) (j : Nat) (s' : State) (effs : List Effect) : Prop :=
  let w := B.s.agentWaiters.getD j default
  let ti := (taskIndex B.s.tasks w.task).1
  let T := B.s.tasks.getD ti default
  let step := (stepAt T T.«at»).1
  let T₀ := { T with wait := "" }
  let waiters := B.s.agentWaiters.take j ++ B.s.agentWaiters.drop (j + 1)
  let closed : Effect := { (default : Effect) with
    id := B.s.lastEffect + 1, kind := EffectClose
    close := { kind := "start", subject := agentWaitSubject B.s.issue w, episode := w.episode,
               outcome := Core.Started } }
  let hold := retroHoldOf B.s T₀
  let fresh := !T₀.retroHeldTold.contains hold.1.code
  let waiting := if HoldPoint T₀ then { T₀ with retroHeldTold := [] } else T₀
  let rows := agentRows B.s.rows T step
  let matchesOwed := fun o : Owed => o.task == T.id && o.place == T.«at» && o.role == step.role
  let moots := emitted (mootOf B.s.issue Core.EntrySuperseded) (B.s.lastEffect + 1) (B.s.owed.filter matchesOwed)
  let owed := B.s.owed.filter (fun o => !matchesOwed o)
  let last := lastAfter (B.s.lastEffect + 1) (B.s.owed.filter matchesOwed)
  let take := step.phase == Merging && takesMergeAtMove B.s waiting
  let mergedBase := step.phase == Merging && waiting.pullState == PullRequestMerged && waiting.pullMergedIntoIssueBase
  let closeHolds := step.phase == Merging && onMainByOwnPullRequest waiting
  (hold.2 = true →
    StartOutput { B.s with
        tasks := B.s.tasks.set ti { T₀ with
          state := TaskHeldForChildren,
          retroHeldTold := if fresh = true then sortStrings (T₀.retroHeldTold ++ [hold.1.code]) else T₀.retroHeldTold },
        agentWaiters := waiters, runningAgents := heldRetroAgents B.s T }
      B.effects
      ([closed] ++ (if fresh = true then [{ retroHeldOf B.s T₀ hold.1 with id := B.s.lastEffect + 1 + 1 }] else []))
      s' effs) ∧
  (hold.2 = false → take = true →
    let entry := entryRun B.s.runs T.id T.«at» step.role
    StartOutput { B.s with
        tasks := B.s.tasks.set ti { waiting with state := TaskVerifying }, agentWaiters := waiters, rows, owed,
        mergerOwed := entry.2 && entry.1.given }
      B.effects
      ([closed] ++ moots ++
        [{ (default : Effect) with
          id := last + 1, kind := EffectTakeMerge
          step := { (default : StepRecord) with task := T.id, place := T.«at», role := step.role, claim := w.claim }
          merge := { repo := waiting.pullRepo, number := waiting.pullNumber } }]) s' effs) ∧
  (hold.2 = false → take = false → mergedBase = true →
    StartOutput { B.s with tasks := B.s.tasks.set ti waiting, agentWaiters := waiters, rows, owed }
      B.effects ([closed] ++ moots) s' effs) ∧
  (hold.2 = false → take = false → mergedBase = false →
    let entry := max (highestEntry B.s.runs step.role) (roleEntry B.s.entries step.role) + 1
    let owe : Owe := { (default : Owe) with
      claim := w.claim, role := step.role, task := T.id, place := T.«at», phase := step.phase, entry,
      movedBack := w.start.movedBack, report := w.start.report, reason := w.start.reason, failed := w.start.failed,
      fromAgentWait := true, groupReports := w.start.groupReports }
    let tellClose := if closeHolds then
      [{ (default : Effect) with
        id := last + 1 + 1 + 1, kind := EffectTellCloseHolds
        merge := { repo := waiting.pullRepo, number := waiting.pullNumber } }] else []
    StartOutput { B.s with
        tasks := B.s.tasks.set ti waiting, agentWaiters := waiters, rows
        runs := putRun B.s.runs { (default : Run) with
          task := T.id, place := T.«at», role := step.role, claim := w.claim, entry, movedBack := w.start.movedBack,
          given := true, startHead := if grouped waiting then w.start.report.head else "" }
        linked := if step.role == Reviewer then withoutLinkedDecisions B.s.linked else B.s.linked
        owed := owed ++ [{ effect := last + 1, claim := w.claim, task := T.id, place := T.«at», role := step.role, entry }]
        runningAgents := startedAgents B.s T step w.claim }
      B.effects ([closed] ++ moots ++ owedEffects B.s EffectOweTask (last + 1) owe ++ tellClose) s' effs)

/--
The start of the held start `j` from the stepping `B` that is a joined step's own wait (R25: "a step whose agent does
another step starts at that head when its agent is free"; the wait's task stands at a group of joined steps with the
wait's place an active member and waits for nothing, `memberStanding`): the start closed `started` and the wait
dropped; the task itself, which waits for nothing, is left as it stands. The member's place is entered from the wait's
owe, read at that place (`memberView`), as an own wait's is: the reviewer's decision there that no person made cleared,
the tasks owed there withdrawn as `entry superseded`, then the merge taken, or nothing more where the merge is in the
issue's base, or the member's step owed to the wait's claim with the wait's report, reason, failure and the group's
reports (`fromAgentWait`), its run started on the head of that report, and where the pull request merged outside the
issue's base, the close's hold told. No retro hold is read: the task already stands at its group.
-/
theorem taskIndex_loop_proof (id : String) : ∀ (l : List Task) (k : Nat),
    (Id.run (forIn l ((none : Option (Nat × Bool)), k) fun t (p : Option (Nat × Bool) × Nat) =>
      if (t.id == id) = true then pure (ForInStep.done (some (p.2, true), p.2))
      else pure (ForInStep.yield (none, p.2 + 1)))).1 =
      (l.findIdx? (fun t => t.id == id)).map (fun j => (k + j, true))
  | [], k => rfl
  | a :: l, k => by
    rw [List.forIn_cons]
    by_cases ha : (a.id == id) = true
    · simp [ha, List.findIdx?_cons]
    · have := taskIndex_loop_proof id l (k + 1)
      simp only [ha, Bool.false_eq_true, ↓reduceIte] at this ⊢
      simp only [List.findIdx?_cons, ha, Bool.false_eq_true, ↓reduceIte, Option.map_map]
      refine this.trans ?_
      congr 1
      funext j
      simp only [Function.comp, Prod.mk.injEq, and_true]
      omega

theorem taskIndex_eq_proof (l : List Task) (id : String) :
    taskIndex l id = match l.findIdx? (fun t => t.id == id) with
      | some j => (j, true)
      | none => (0, false) := by
  have h := taskIndex_loop_proof id l 0
  unfold taskIndex
  simp only [Id.run_bind] at h ⊢
  rw [h]
  cases l.findIdx? (fun t => t.id == id) <;> simp

theorem taskIndex_found_proof {l : List Task} {id : String} (h : (taskIndex l id).2 = true) :
    (taskIndex l id).1 < l.length ∧ (l.getD (taskIndex l id).1 default).id = id := by
  rw [taskIndex_eq_proof] at h ⊢
  rcases hf : l.findIdx? (fun t => t.id == id) with _ | j
  · simp [hf] at h
  · obtain ⟨hj, hp, -⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    simp only [hf]
    refine ⟨hj, ?_⟩
    simpa [List.getD_eq_getElem?_getD, hj] using hp

theorem taskIndex_map {l l' : List Task} (h : l.map (·.id) = l'.map (·.id)) (id : String) :
    taskIndex l id = taskIndex l' id := by
  have e : ∀ m : List Task, m.findIdx? (fun t => t.id == id) = (m.map (·.id)).findIdx? (· == id) := by
    intro m
    rw [List.findIdx?_map]
    rfl
  rw [taskIndex_eq_proof, taskIndex_eq_proof, e l, e l', h]

theorem invalidAgentWait_found {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    (taskIndex s.tasks w.task).2 = true := by
  unfold invalidAgentWait at h
  simp only [Id.run] at h
  cases hf : (taskIndex s.tasks w.task).2
  · simp only [hf, Bool.not_false, ↓reduceIte] at h
    split at h <;> exact absurd h (by decide)
  · rfl

theorem invalidAgentWait_waits {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "")
    (hm : memberStanding (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = false) :
    (s.tasks.getD (taskIndex s.tasks w.task).1 default).wait = WaitAgent := by
  unfold invalidAgentWait at h
  rcases hti : taskIndex s.tasks w.task with ⟨ti, ok⟩
  simp only [hti] at hm
  simp only [Id.run, hti] at h ⊢
  split at h
  · exact absurd h (by decide)
  split at h
  · exact absurd h (by decide)
  split at h
  · exact absurd h (by decide)
  · next hc =>
    rw [hm] at hc
    simp only [Bool.not_false, Bool.true_and, Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hc
    exact hc.1

namespace StartAgent

abbrev byTaskPlace : AgentOccupant → AgentOccupant → Ordering :=
  fun a b => (compare a.task b.task).then (compare a.place b.place)

theorem int64_compare_lt (a b : Int64) : compare a b = .lt ↔ a < b := compareOfLessAndEq_eq_lt

theorem int64_compare_gt (a b : Int64) : compare a b = .gt ↔ b < a := by
  rw [Std.OrientedCmp.gt_iff_lt]
  exact compareOfLessAndEq_eq_lt

theorem byTaskPlace_eq {a b : AgentOccupant} : byTaskPlace a b = .eq ↔ a.task = b.task ∧ a.place = b.place := by
  simp only [byTaskPlace, Ordering.then_eq_eq, Std.compare_eq_iff_eq]

theorem OccBefore.trans {a b c : AgentOccupant} (h1 : OccBefore a b) (h2 : OccBefore b c) : OccBefore a c := by
  unfold OccBefore at *
  rcases h1 with h1 | ⟨e1, h1⟩ <;> rcases h2 with h2 | ⟨e2, h2⟩
  · exact Or.inl (String.lt_trans h1 h2)
  · exact Or.inl (e2 ▸ h1)
  · exact Or.inl (by rw [e1]; exact h2)
  · exact Or.inr ⟨e1.trans e2, Int64.lt_trans h1 h2⟩

theorem OccBefore.irrefl (a : AgentOccupant) : ¬ OccBefore a a := by
  unfold OccBefore
  rintro (h | ⟨-, h⟩)
  · exact String.lt_irrefl _ h
  · exact Int64.lt_irrefl h

/-- In a list in the copy's order, an occupant is named by its task and place. -/
theorem unique_of_pairwise {l : List AgentOccupant} (hl : l.Pairwise OccBefore)
    {x y : AgentOccupant} (hx : x ∈ l) (hy : y ∈ l) (ht : x.task = y.task) (hp : x.place = y.place) : x = y := by
  induction l with
  | nil => simp at hx
  | cons c l ih =>
    rw [List.pairwise_cons] at hl
    rcases List.mem_cons.1 hx with rfl | hx' <;> rcases List.mem_cons.1 hy with rfl | hy'
    · rfl
    · have h := hl.1 y hy'
      unfold OccBefore at h
      rw [ht, hp] at h
      exact absurd h (OccBefore.irrefl y)
    · have h := hl.1 x hx'
      unfold OccBefore at h
      rw [← ht, ← hp] at h
      exact absurd h (OccBefore.irrefl x)
    · exact ih hl.2 hx' hy'

/-- The copy's insert of an occupant keeps the occupants in order by task, then place. -/
theorem put_pairwise_occ {l : List AgentOccupant} (hl : l.Pairwise OccBefore) (v : AgentOccupant) :
    (put l v byTaskPlace).Pairwise OccBefore := by
  refine put_pairwise (R := OccBefore) ?_ (fun a b c => OccBefore.trans) ?_ ?_ hl v
  · intro a b
    simp only [byTaskPlace, Ordering.then_eq_lt, string_compare_lt, Std.compare_eq_iff_eq, int64_compare_lt,
      OccBefore]
  · intro a b hlt hne
    have hgt : byTaskPlace a b = .gt := by
      cases h : byTaskPlace a b
      · exact absurd h hlt
      · exact absurd h hne
      · rfl
    simp only [byTaskPlace, Ordering.then_eq_gt, string_compare_gt, Std.compare_eq_iff_eq, int64_compare_gt] at hgt
    unfold OccBefore
    rcases hgt with h | ⟨e1, h⟩
    · exact Or.inl h
    · exact Or.inr ⟨e1.symm, h⟩
  · intro a b h c
    obtain ⟨h1, h2⟩ := byTaskPlace_eq.1 h
    unfold OccBefore
    rw [h1, h2]
    exact ⟨id, id⟩

end StartAgent
end Workflow

namespace Workflow.HeldRelease

private theorem valid_wait_frame {a b : State} (ht : b.tasks = a.tasks)
    (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect) (w : AgentWaiter) :
    invalidAgentWait b w = invalidAgentWait a w := by
  have frame (s : State) : invalidAgentWait s w =
      invalidAgentWait { (default : State) with
        tasks := s.tasks, generation := s.generation, ownArchitect := s.ownArchitect } w := rfl
  rw [frame b, frame a, ht, hg, ho]

private theorem memberAgents_frame {a b : State} (h : MemberAgentsMatch a) (ht : b.tasks = a.tasks)
    (hrs : ∀ o ∈ b.runningAgents, o ∈ a.runningAgents) : MemberAgentsMatch b := by
  intro o hm t htask hs
  have hlook : taskWithId b o.task = taskWithId a o.task := by simp only [taskWithId, ht]
  rw [hlook] at htask
  exact h o (hrs o hm) t htask hs

private theorem memberWaits_frame {a b : State} (h : MemberWaitsUnowed a)
    (ht : b.tasks = a.tasks) (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (hws : ∀ w ∈ b.agentWaiters, w ∈ a.agentWaiters) (hos : ∀ o ∈ b.owed, o ∈ a.owed) :
    MemberWaitsUnowed b := by
  intro w hm hv t htask hs o hom hkey hp
  have hlook : taskWithId b w.task = taskWithId a w.task := by simp only [taskWithId, ht]
  rw [hlook] at htask
  exact h w (hws w hm) ((valid_wait_frame ht hg ho w).symm.trans hv) t htask hs o (hos o hom) hkey hp

private theorem removeAgentWait_keeps {q : Stepping} (i : Nat) (h : MemberWaitsUnowed q.s) :
    MemberWaitsUnowed (removeAgentWait q i).s := by
  refine memberWaits_frame h rfl rfl rfl (fun w hw => ?_) (fun _ ho => ho)
  change w ∈ q.s.agentWaiters.take i ++ q.s.agentWaiters.drop (i + 1) at hw
  exact (List.mem_append.mp hw).elim List.mem_of_mem_take List.mem_of_mem_drop

private theorem standing_wait_valid {s : State} {w : AgentWaiter} {t : Task}
    (ht : taskWithId s w.task = some t) (hm : memberStanding t w.place = true) :
    invalidAgentWait s w = "" ↔ w.generation = s.generation ∧ WantsWait s t w := by
  rw [← staleWait_eq]
  unfold staleWait
  by_cases hg : w.generation = s.generation
  · simp [hg, ht, hm, Core.NoLongerWanted]
  · simp [hg, Core.RunEnd]

private def validMemberWait (s : State) (w : AgentWaiter) : Bool :=
  invalidAgentWait s w == "" && (taskWithId s w.task).any (fun t => memberStanding t w.place)

private def SameWaitKey (a b : AgentWaiter) : Prop :=
  a.task = b.task ∧ a.place = b.place ∧ a.role = b.role

private theorem pairwise_filter_iff {α : Type} (p : α → Bool) (R : α → α → Prop) (xs : List α) :
    (xs.filter p).Pairwise R ↔ xs.Pairwise (fun a b => p a = true → p b = true → R a b) := by
  induction xs with
  | nil => simp
  | cons a as ih =>
    cases hp : p a
    · simp [List.filter_cons, hp, List.pairwise_cons, ih]
    · simp only [List.filter_cons, hp, ↓reduceIte, List.pairwise_cons, ih]
      constructor
      · rintro ⟨ha, hs⟩
        exact ⟨fun b hb _ hpb => ha b (List.mem_filter.mpr ⟨hb, hpb⟩), hs⟩
      · rintro ⟨ha, hs⟩
        exact ⟨fun b hb => ha b (List.mem_filter.mp hb).1 trivial (List.mem_filter.mp hb).2, hs⟩

private theorem memberWaitsUnique_iff (s : State) :
    MemberWaitsUnique s ↔ s.agentWaiters.Pairwise (fun a b =>
      validMemberWait s a = true → validMemberWait s b = true → ¬ SameWaitKey a b) :=
  pairwise_filter_iff (validMemberWait s) (fun a b => ¬ SameWaitKey a b) s.agentWaiters

private theorem memberWaitsUnique_frame {a b : State} (h : MemberWaitsUnique a)
    (ht : b.tasks = a.tasks) (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (hw : b.agentWaiters.Sublist a.agentWaiters) : MemberWaitsUnique b := by
  have hf (w : AgentWaiter) : validMemberWait b w = validMemberWait a w := by
    simp only [validMemberWait, valid_wait_frame ht hg ho, taskWithId, ht]
  apply (memberWaitsUnique_iff b).mpr
  refine (((memberWaitsUnique_iff a).mp h).sublist hw).imp ?_
  intro x y hxy hx hy
  exact hxy (by simpa only [hf] using hx) (by simpa only [hf] using hy)

private theorem lookup_of_mem {s : State} {id : String} {t : Task}
    (h : t ∈ (taskWithId s id).toList) : taskWithId s id = some t := by
  cases he : taskWithId s id with
  | none => simp [he] at h
  | some u =>
    have hs : t = u := by simpa [he] using h
    subst u
    rfl

private structure MemberReads (a b : State) : Prop where
  generation : b.generation = a.generation
  old : ∀ {id p u}, taskWithId b id = some u → memberStanding u p = true →
    ∃ t, taskWithId a id = some t ∧ memberStanding t p = true ∧
      stepAt u p = stepAt t p ∧ claimOf b u p = claimOf a t p

private theorem MemberReads.valid {a b : State} (h : MemberReads a b) {w : AgentWaiter} {t : Task}
    (ht : taskWithId b w.task = some t) (hs : memberStanding t w.place = true)
    (hv : invalidAgentWait b w = "") :
    ∃ u, taskWithId a w.task = some u ∧ memberStanding u w.place = true ∧ invalidAgentWait a w = "" := by
  obtain ⟨u, hu, hst, hp, hc⟩ := h.old ht hs
  obtain ⟨hg, hr⟩ := (standing_wait_valid ht hs).mp hv
  exact ⟨u, hu, hst, (standing_wait_valid hu hst).mpr
    ⟨hg.trans h.generation, by simpa only [WantsWait, hp, hc] using hr⟩⟩

private theorem MemberReads.waitKey {a b : State} (h : MemberReads a b) {w : AgentWaiter}
    (hw : validMemberWait b w = true) : validMemberWait a w = true := by
  simp only [validMemberWait, Bool.and_eq_true] at hw
  obtain ⟨hv, hm⟩ := hw
  have ht : ∃ t, taskWithId b w.task = some t ∧ memberStanding t w.place = true := by
    cases he : taskWithId b w.task with
    | none => simp [he] at hm
    | some t => exact ⟨t, rfl, by simpa only [he, Option.any_some] using hm⟩
  obtain ⟨t, ht, hs⟩ := ht
  obtain ⟨u, hu, hst, hval⟩ := h.valid ht hs (beq_iff_eq.mp hv)
  simp [validMemberWait, hu, hst, hval]

private theorem MemberReads.keeps {a b : State} (h : MemberReads a b)
    (ha : MemberAgentsMatch a) (hw : MemberWaitsUnowed a) (hu : MemberWaitsUnique a)
    (hr : ∀ x ∈ b.runningAgents, x ∈ a.runningAgents)
    (hs : b.agentWaiters.Sublist a.agentWaiters) (hos : ∀ o ∈ b.owed, o ∈ a.owed) :
    MemberAgentsMatch b ∧ MemberWaitsUnowed b ∧ MemberWaitsUnique b := by
  refine ⟨?_, ?_, (memberWaitsUnique_iff b).mpr ?_⟩
  · intro o ho u hlook hm
    obtain ⟨t, ht, hst, hstep, _⟩ := h.old (lookup_of_mem hlook) hm
    rw [hstep]
    exact ha o (hr o ho) t (by simp [ht]) hst
  · intro w hm hv t hlook hst o ho hk hp
    obtain ⟨u, hu, hst, hv⟩ := h.valid (lookup_of_mem hlook) hst hv
    exact hw w (hs.subset hm) hv u (by simp [hu]) hst o (hos o ho) hk hp
  · refine (((memberWaitsUnique_iff a).mp hu).sublist hs).imp ?_
    intro x y hxy hx hy
    exact hxy (h.waitKey hx) (h.waitKey hy)

structure MemberFacts (agentMatch unowedWaits uniqueWaits plainTaskWait orderedAgents : Prop) : Prop where
  agents : agentMatch
  unowed : unowedWaits
  unique : uniqueWaits
  taskWait : plainTaskWait
  order : orderedAgents

/-- A change to notices, effects or other fields these predicates do not read leaves the bundle unchanged. -/
abbrev MemberInv (s : State) : Prop :=
  MemberFacts (MemberAgentsMatch s) (MemberWaitsUnowed s) (MemberWaitsUnique s) (NoGroupedTaskAgentWait s)
    (s.runningAgents.Pairwise OccBefore)

private theorem replace_ungrouped_keeps {a b : State} {x : String} {X : Task}
    (hI : MemberInv a) (hf : (taskIndex a.tasks x).2 = true) (hX : X.id = x)
    (ht : b.tasks = a.tasks.set (taskIndex a.tasks x).1 X) (hg : grouped X = false)
    (hgen : b.generation = a.generation) (harch : b.ownArchitect = a.ownArchitect)
    (hws : (b.agentWaiters.filter fun w => w.task != x).Sublist a.agentWaiters)
    (hra : ∀ o ∈ b.runningAgents, o ∈ a.runningAgents ∨ o.task = x)
    (hos : ∀ o ∈ b.owed, o ∈ a.owed ∨ o.task = x)
    (hs : b.runningAgents.Pairwise OccBefore) : MemberInv b := by
  obtain ⟨hi, _, hid⟩ := C5Frames.taskIndex_found hf
  have hids : b.tasks.map (·.id) = a.tasks.map (·.id) := by
    rw [ht]
    exact C5Frames.map_id_set (by rw [hX, hid])
  have hself : taskWithId b x = some X := by
    rw [taskWithId_eq, taskIndex_map hids, hf, if_pos rfl, ht]
    simp [List.getD_eq_getElem?_getD, hi]
  have hother (id : String) (hx : id ≠ x) : taskWithId b id = taskWithId a id := by
    rw [taskWithId_eq, taskWithId_eq, taskIndex_map hids]
    split
    · rename_i hfound
      have hid' := (C5Frames.taskIndex_found hfound).2.2
      have hij : (taskIndex a.tasks x).1 ≠ (taskIndex a.tasks id).1 := by
        intro he
        rw [he, hid'] at hid
        exact hx hid
      simp only [ht, List.getD_eq_getElem?_getD, List.getElem?_set_ne hij]
    · rfl
  have hn : ∀ p, memberStanding X p = false := fun p => by simp [memberStanding, hg]
  have hread : MemberReads a b := by
    refine ⟨hgen, ?_⟩
    intro id p U hu hst
    by_cases hx : id = x
    · rw [hx, hself] at hu
      cases hu
      simp [hn] at hst
    · exact ⟨U, (hother id hx).symm.trans hu, hst, rfl, by simp [claimOf, harch]⟩
  have hNo (w : AgentWaiter) (hp : validMemberWait b w = true) : w.task ≠ x := by
    intro he
    simp [validMemberWait, he, hself, hn] at hp
  have hUniq : MemberWaitsUnique b := by
    have hfilt : b.agentWaiters.filter (validMemberWait b) =
        (b.agentWaiters.filter fun w => w.task != x).filter (validMemberWait b) := by
      rw [List.filter_filter]
      apply List.filter_congr
      intro w _
      cases hval : validMemberWait b w
      · simp [hval]
      · simp [hval, hNo w hval]
    change (b.agentWaiters.filter (validMemberWait b)).Pairwise (fun a b => ¬ SameWaitKey a b)
    rw [hfilt, pairwise_filter_iff]
    refine (((memberWaitsUnique_iff a).mp hI.unique).sublist hws).imp ?_
    intro u v huv hu hv
    exact huv (hread.waitKey hu) (hread.waitKey hv)
  refine ⟨?_, ?_, hUniq, ?_, hs⟩
  · intro o ho T hlook hst
    rcases hra o ho with ho | hx
    · obtain ⟨U, hu, hst, hstp, _⟩ := hread.old (lookup_of_mem hlook) hst
      rw [hstp]
      exact hI.agents o ho U (by simp [hu]) hst
    · rw [hx, hself] at hlook
      have he : T = X := by simpa using hlook
      subst T
      simp [hn] at hst
  · intro w hwm hv T hlook hst o ho hk hp
    rcases hos o ho with ho | hx
    · obtain ⟨U, hu, hst, hv⟩ := hread.valid (lookup_of_mem hlook) hst hv
      have hne : w.task ≠ x := by
        intro he
        rw [he, hself] at hlook
        have hT : T = X := by simpa using hlook
        subst T
        simp [hn] at hst
      exact hI.unowed w (hws.subset (List.mem_filter.mpr ⟨hwm, by simpa using hne⟩)) hv U
        (by simp [hu]) hst o ho hk hp
    · rw [← hk, hx, hself] at hlook
      have he : T = X := by simpa using hlook
      subst T
      simp [hn] at hst
  · intro T hm hwait
    rw [ht] at hm
    rcases List.mem_or_eq_of_mem_set hm with hm | rfl
    · exact hI.taskWait T hm hwait
    · exact hg

private theorem startedAgents_adds (s : State) (t : Task) (stp : LineStep) (claim : String)
    (hs : s.runningAgents.Pairwise OccBefore) :
    (startedAgents s t stp claim).Pairwise OccBefore ∧
      ∀ o ∈ startedAgents s t stp claim, o ∈ s.runningAgents ∨ o.task = t.id := by
  unfold startedAgents
  split
  · exact ⟨StartAgent.put_pairwise_occ hs _, fun o ho =>
      ((Rows.EnterExact.mem_put _ _ _).2 o ho).imp id (fun h => congrArg AgentOccupant.task h)⟩
  · exact ⟨hs, fun _ h => Or.inl h⟩

private theorem heldRetroAgents_adds (s : State) (t : Task)
    (hs : s.runningAgents.Pairwise OccBefore) :
    (heldRetroAgents s t).Pairwise OccBefore ∧
      ∀ o ∈ heldRetroAgents s t, o ∈ s.runningAgents ∨ o.task = t.id := by
  unfold heldRetroAgents
  split
  · exact startedAgents_adds _ _ _ _ hs
  · exact ⟨hs, fun _ h => Or.inl h⟩

theorem startFromOwn_keeps {q : Stepping} {i : Nat} {out : State} {effs : List Effect}
    (hr : StartReady q.s i) (hm : memberStanding
      (q.s.tasks.getD (taskIndex q.s.tasks (q.s.agentWaiters.getD i default).task).1 default)
      (q.s.agentWaiters.getD i default).place = false)
    (h : StartFromOwn q i out effs) (hI : MemberInv q.s) : MemberInv out := by
  let w := q.s.agentWaiters.getD i default
  let ti := (taskIndex q.s.tasks w.task).1
  let t := q.s.tasks.getD ti default
  let stp := (stepAt t t.«at»).1
  let t₀ := { t with wait := "" }
  let held := retroHoldOf q.s t₀
  let waiting := if HoldPoint t₀ then { t₀ with retroHeldTold := [] } else t₀
  let take := stp.phase == Merging && takesMergeAtMove q.s waiting
  let base := stp.phase == Merging && waiting.pullState == PullRequestMerged && waiting.pullMergedIntoIssueBase
  have hv : invalidAgentWait q.s w = "" := (staleWait_eq _ _).symm.trans hr.2.2.1
  have hfound := invalidAgentWait_found hv
  obtain ⟨_, hmem, hid⟩ := C5Frames.taskIndex_found hfound
  have hg : grouped t = false := hI.taskWait _ hmem (invalidAgentWait_waits hv hm)
  have hWaitingLine : waiting.line = t.line := by unfold waiting; split <;> rfl
  have hWaitingPlace : waiting.«at» = t.«at» := by unfold waiting; split <;> rfl
  have hg' : grouped waiting = false := (grouped_congr hWaitingLine hWaitingPlace).trans hg
  have hi' : waiting.id = w.task := by unfold waiting; split <;> exact hid
  have hsub : (q.s.agentWaiters.take i ++ q.s.agentWaiters.drop (i + 1)).Sublist q.s.agentWaiters := by
    rw [← List.eraseIdx_eq_take_drop_succ]
    exact List.eraseIdx_sublist _ _
  unfold StartFromOwn at h
  dsimp only at h
  by_cases hheld : held.2 = true
  · rw [(h.1 hheld).1]
    obtain ⟨hord, hA⟩ := heldRetroAgents_adds q.s t hI.order
    let fresh := !t₀.retroHeldTold.contains held.1.code
    let X := { t₀ with
      state := TaskHeldForChildren
      retroHeldTold := if fresh = true then sortStrings (t₀.retroHeldTold ++ [held.1.code]) else t₀.retroHeldTold }
    exact replace_ungrouped_keeps (a := q.s) (X := X) hI hfound hid rfl
      ((grouped_congr (u := X) (t := t) rfl rfl).trans hg) rfl rfl (List.filter_sublist.trans hsub)
      (fun o ho => (hA o ho).imp id (fun h => h.trans hid)) (fun _ ho => Or.inl ho) hord
  · have hheld' : held.2 = false := Bool.eq_false_iff.mpr hheld
    by_cases htake : take = true
    · rw [(h.2.1 hheld' htake).1]
      let X := { waiting with state := TaskVerifying }
      exact replace_ungrouped_keeps (a := q.s) (X := X) hI hfound hi' rfl
        ((grouped_congr (u := X) (t := t) hWaitingLine hWaitingPlace).trans hg)
        rfl rfl (List.filter_sublist.trans hsub)
        (fun _ ho => Or.inl ho) (fun _ ho => Or.inl (List.mem_filter.mp ho).1) hI.order
    · have htake' : take = false := Bool.eq_false_iff.mpr htake
      by_cases hbase : base = true
      · rw [(h.2.2.1 hheld' htake' hbase).1]
        exact replace_ungrouped_keeps (a := q.s) (X := waiting) hI hfound hi' rfl hg' rfl rfl (List.filter_sublist.trans hsub)
          (fun _ ho => Or.inl ho) (fun _ ho => Or.inl (List.mem_filter.mp ho).1) hI.order
      · have hbase' : base = false := Bool.eq_false_iff.mpr hbase
        rw [(h.2.2.2 hheld' htake' hbase').1]
        obtain ⟨hord, hA⟩ := startedAgents_adds q.s t stp w.claim hI.order
        refine replace_ungrouped_keeps (a := q.s) (X := waiting) hI hfound hi' rfl hg' rfl rfl (List.filter_sublist.trans hsub)
          (fun o ho => (hA o ho).imp id (fun h => h.trans hid)) ?_ hord
        intro o ho
        rcases List.mem_append.mp ho with ho | ho
        · exact Or.inl (List.mem_filter.mp ho).1
        · obtain rfl := List.mem_singleton.mp ho
          exact Or.inr hid


#print axioms startFromOwn_keeps
end Workflow.HeldRelease
