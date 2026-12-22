import Cores.Workflow.Progress
import Cores.Workflow.ProofsSettle
import Cores.Workflow.C5Queue
import Cores.Workflow.C5Frames
import Cores.Workflow.Proofs

/-!
# Progress entry: what each Stepping function that moves a task keeps of the invariant within a fact

INFRA-6532. The event parts of the progress proof (`EventKeeps`, `Progress.lean`) run a core event as a chain of the
`Stepping` functions of `Stepping.lean`, `Step.lean`, `Attest.lean` and `Review.lean`. This module states, for each of
them, what it keeps of `InvAt` (`Progress.lean`): `f_keeps : Keeps P st → … → Keeps Q (f st …)`, with `Grows st (f st …)`.

`Keeps P st` is `InvAt P st.s`, or an effect of the stepping has an id not above 0 (`Bad`). Each `emit` adds 1 to the
counter, which wraps as Go's `int64` does; where it wraps, the effect it mints has an id not above 0, which
`IdsPositive` refutes at the event's end (`Keeps.invAt`). So the event parts chain `Keeps` through the functions of an
event and call `Keeps.invAt` once, with the event's `IdsPositive`.

The exemption list `P` is the tool for a move: a function that moves a task leaves it running at a new place, which
breaks its ledger (`Carried`) until its start is owed, held or taken. Each move lemma concludes `Keeps Q` for every `Q`
that keeps the exemptions of the other tasks (`∀ x ∈ P, x.1 ≠ t.id → x ∈ Q`).
-/

namespace Workflow.ProgressEntry

open Workflow Progress

set_option linter.unusedSimpArgs false

/-! ## The counter -/

/-- An effect of the stepping has an id not above 0: the counter wrapped, which `IdsPositive` refutes. -/
def Bad (st : Stepping) : Prop := ∃ f ∈ st.effects, f.id ≤ 0

/-- `b` only adds effects to `a`'s, keeping their ids, and its counter is `a`'s or the id of an effect it added. -/
def Grows (a b : Stepping) : Prop :=
  ∃ l, b.effects.map (·.id) = a.effects.map (·.id) ++ l ∧ (b.s.lastEffect = a.s.lastEffect ∨ b.s.lastEffect ∈ l)

theorem Grows.refl (a : Stepping) : Grows a a := ⟨[], by simp, Or.inl rfl⟩

theorem Grows.trans {a b c : Stepping} (h1 : Grows a b) (h2 : Grows b c) : Grows a c := by
  obtain ⟨l1, e1, h1⟩ := h1
  obtain ⟨l2, e2, h2⟩ := h2
  refine ⟨l1 ++ l2, by rw [e2, e1, List.append_assoc], ?_⟩
  rcases h2 with h2 | h2
  · rcases h1 with h1 | h1
    · exact Or.inl (h2.trans h1)
    · exact Or.inr (by rw [h2]; exact List.mem_append_left _ h1)
  · exact Or.inr (List.mem_append_right _ h2)

theorem grows_of_eq {a b : Stepping} (he : b.effects = a.effects) (hl : b.s.lastEffect = a.s.lastEffect) :
    Grows a b := ⟨[], by rw [he]; simp, Or.inl hl⟩

theorem grows_emit (a : Stepping) (e : Effect) : Grows a (emit a e).2 :=
  ⟨[a.s.lastEffect + 1], by simp [emit], Or.inr (by simp [emit])⟩

theorem Bad.grows {a b : Stepping} (h : Bad a) (g : Grows a b) : Bad b := by
  obtain ⟨f, hf, hle⟩ := h
  obtain ⟨l, e, -⟩ := g
  have hm : f.id ∈ b.effects.map (·.id) := by
    rw [e]
    exact List.mem_append_left _ (List.mem_map_of_mem hf)
  obtain ⟨g, hg, hgid⟩ := List.mem_map.mp hm
  exact ⟨g, hg, by rw [hgid]; exact hle⟩

theorem int64_le_zero {x : Int64} (h : ¬ 0 ≤ x) : x ≤ 0 := by
  rcases Int64.le_total x 0 with h1 | h1
  · exact h1
  · exact absurd h1 h

theorem Grows.counter {a b : Stepping} (g : Grows a b) (h : 0 ≤ a.s.lastEffect) : 0 ≤ b.s.lastEffect ∨ Bad b := by
  obtain ⟨l, e, h1 | h1⟩ := g
  · exact Or.inl (h1 ▸ h)
  · by_cases hb : 0 ≤ b.s.lastEffect
    · exact Or.inl hb
    · right
      have hm : b.s.lastEffect ∈ b.effects.map (·.id) := by
        rw [e]
        exact List.mem_append_right _ h1
      obtain ⟨g, hg, hgid⟩ := List.mem_map.mp hm
      exact ⟨g, hg, by rw [hgid]; exact int64_le_zero hb⟩

/-! ## The invariant over a stepping -/

/-- `Contract` but its counter. -/
def Contract0 (s : State) : Prop := Contract { s with lastEffect := 0 }

/-- `InvAt` but its counter. -/
structure Core (P : List (String × Int64)) (s : State) : Prop where
  contract : Contract0 s
  noHolds : NoHolds s
  ledger : Ledger P s
  occupants : Occupants s

theorem contract_iff {s : State} : Contract s ↔ Contract0 s ∧ 0 ≤ s.lastEffect := by
  unfold Contract0 Contract
  constructor
  · rintro ⟨h1, h2, h3, h4⟩
    exact ⟨⟨h1, h2, Int64.le_refl 0, h4⟩, h3⟩
  · rintro ⟨⟨h1, h2, -, h4⟩, h3⟩
    exact ⟨h1, h2, h3, h4⟩

theorem invAt_iff {P : List (String × Int64)} {s : State} : InvAt P s ↔ Core P s ∧ 0 ≤ s.lastEffect := by
  unfold InvAt
  constructor
  · rintro ⟨h1, h2, h3, h4⟩
    exact ⟨⟨(contract_iff.mp h1).1, h2, h3, h4⟩, (contract_iff.mp h1).2⟩
  · rintro ⟨⟨h1, h2, h3, h4⟩, h5⟩
    exact ⟨contract_iff.mpr ⟨h1, h5⟩, h2, h3, h4⟩

/-- The invariant within a fact over a stepping: `InvAt P st.s`, or the counter wrapped (`Bad`). -/
def Keeps (P : List (String × Int64)) (st : Stepping) : Prop := Bad st ∨ InvAt P st.s

theorem Keeps.start {P : List (String × Int64)} {st : Stepping} (h : InvAt P st.s) : Keeps P st := Or.inr h

/-- The event's end: its effects' ids are above 0 (`IdsPositive`), so the counter did not wrap. -/
theorem Keeps.invAt {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (hp : ∀ f ∈ st.effects, 0 < f.id) :
    InvAt P st.s := by
  rcases h with ⟨f, hf, hle⟩ | h
  · have := hp f hf
    rw [Int64.lt_iff_toInt_lt] at this
    rw [Int64.le_iff_toInt_le] at hle
    simp at this hle
    omega
  · exact h

/-- What every task carries, whether its start is exempt or not (`Ledger`'s first part). -/
def Always (t : Task) : Prop := t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length

/-- What a task waiting for its agent carries, whether its start is exempt or not (`Ledger`'s second part): its held
start. -/
def Waits (s : State) (t : Task) : Prop := t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i

theorem ledger_iff {P : List (String × Int64)} {s : State} :
    Ledger P s ↔ (∀ t ∈ s.tasks, Always t) ∧ (∀ t ∈ s.tasks, Waits s t) ∧
      ∀ t ∈ s.tasks, (t.id, t.«at») ∉ P → Carried s t := by
  unfold Ledger Always Waits
  exact ⟨fun h => ⟨fun t ht => (h t ht).1, fun t ht => (h t ht).2.1, fun t ht => (h t ht).2.2⟩,
    fun h t ht => ⟨h.1 t ht, h.2.1 t ht, h.2.2 t ht⟩⟩

theorem Ledger.always {P : List (String × Int64)} {s : State} (h : Ledger P s) : ∀ t ∈ s.tasks, Always t :=
  (ledger_iff.mp h).1

theorem Ledger.waits {P : List (String × Int64)} {s : State} (h : Ledger P s) : ∀ t ∈ s.tasks, Waits s t :=
  (ledger_iff.mp h).2.1

theorem Ledger.carried {P : List (String × Int64)} {s : State} (h : Ledger P s) :
    ∀ t ∈ s.tasks, (t.id, t.«at») ∉ P → Carried s t := (ledger_iff.mp h).2.2

/-- A carried task keeps its held start. -/
theorem waits_of_carried {s : State} {t : Task} (h : Carried s t) : Waits s t := h.2.2.2.2.2.2.2.2

/-- `Ledger` from what every task carries, the held start of each exempt task, and what each other task carries (whose
held start `Carried` holds). -/
theorem ledger_mk {P : List (String × Int64)} {s : State} (ha : ∀ t ∈ s.tasks, Always t)
    (hw : ∀ t ∈ s.tasks, (t.id, t.«at») ∈ P → Waits s t)
    (hc : ∀ t ∈ s.tasks, (t.id, t.«at») ∉ P → Carried s t) : Ledger P s := by
  refine ledger_iff.mpr ⟨ha, fun t ht => ?_, hc⟩
  by_cases hp : (t.id, t.«at») ∈ P
  · exact hw t ht hp
  · exact waits_of_carried (hc t ht hp)

theorem ledger_mono {P Q : List (String × Int64)} {s : State} (h : Ledger P s) (hPQ : ∀ x ∈ P, x ∈ Q) :
    Ledger Q s :=
  ledger_mk (Ledger.always h) (fun t ht _ => Ledger.waits h t ht) fun t ht hq =>
    Ledger.carried h t ht fun hp => hq (hPQ _ hp)

theorem Keeps.mono {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) (hPQ : ∀ x ∈ P, x ∈ Q) :
    Keeps Q st := by
  rcases h with h | ⟨h1, h2, h3, h4⟩
  · exact Or.inl h
  · exact Or.inr ⟨h1, h2, ledger_mono h3 hPQ, h4⟩

/-- The way every lemma here goes: `b` grows from `a`, and from `a`'s invariant, `b`'s but its counter, or `b` wrapped. -/
theorem Keeps.step {P Q : List (String × Int64)} {a b : Stepping} (h : Keeps P a) (g : Grows a b)
    (hc : InvAt P a.s → Bad b ∨ Core Q b.s) : Keeps Q b := by
  rcases h with h | h
  · exact Or.inl (h.grows g)
  · rcases hc h with hb | hc
    · exact Or.inl hb
    · rcases g.counter (invAt_iff.mp h).2 with hl | hb
      · exact Or.inr (invAt_iff.mpr ⟨hc, hl⟩)
      · exact Or.inl hb

/-! ## What the invariant reads -/

/-- What the invariant reads of a task: its id, line and needs (the contract), its place, state and wait (the ledger),
whether its owner's retro holds it (`claimOf`), whether its children hold its agent (`NoHolds`), and its own pull
request's state and where it merged (the merge clauses of `Carried` and `IdleCarried`, which read the task's own pull
request since the take rule). -/
structure View where
  id : String
  line : List LineStep
  needs : List String
  «at» : Int64
  state : TaskState
  wait : String
  ownersRetro : Bool
  held : Bool
  pullState : String
  pullBase : Bool
  ciFix : Option CIFix
  deriving DecidableEq

def view (t : Task) : View :=
  ⟨t.id, t.line, t.needs, t.«at», t.state, t.wait, t.ownersRetro, t.agentHeldByChildren, t.pullState,
    t.pullMergedIntoIssueBase, t.ciFix⟩

theorem view_eq {t u : Task} (h : view t = view u) :
    t.id = u.id ∧ t.line = u.line ∧ t.needs = u.needs ∧ t.«at» = u.«at» ∧ t.state = u.state ∧ t.wait = u.wait ∧
      t.ownersRetro = u.ownersRetro ∧ t.agentHeldByChildren = u.agentHeldByChildren ∧ t.pullState = u.pullState ∧
      t.pullMergedIntoIssueBase = u.pullMergedIntoIssueBase := by
  simp only [view, View.mk.injEq] at h
  exact ⟨h.1, h.2.1, h.2.2.1, h.2.2.2.1, h.2.2.2.2.1, h.2.2.2.2.2.1,
    h.2.2.2.2.2.2.1, h.2.2.2.2.2.2.2.1, h.2.2.2.2.2.2.2.2.1, h.2.2.2.2.2.2.2.2.2.1⟩

theorem view_ciFix {t u : Task} (h : view t = view u) : t.ciFix = u.ciFix :=
  congrArg View.ciFix h

theorem ids_of_view {a b : List Task} (h : b.map view = a.map view) : b.map (·.id) = a.map (·.id) := by
  have := congrArg (List.map View.id) h
  simpa [List.map_map, Function.comp_def, view] using this

theorem length_of_view {a b : List Task} (h : b.map view = a.map view) : b.length = a.length := by
  simpa using congrArg List.length h

theorem view_getD {a b : List Task} (h : b.map view = a.map view) (i : Nat) :
    view (b.getD i default) = view (a.getD i default) := by
  have h' := congrArg (fun m => m[i]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  rcases ha : a[i]? with _ | x <;> rcases hb : b[i]? with _ | y <;> simp_all

theorem mem_of_view {a b : List Task} (h : b.map view = a.map view) {t : Task} (ht : t ∈ b) :
    ∃ u ∈ a, view u = view t := by
  have : view t ∈ a.map view := by rw [← h]; exact List.mem_map_of_mem ht
  simpa using this

/-- `b` agrees with `a` on every field the invariant reads, but the counter. -/
structure Same (a b : State) : Prop where
  tasks : b.tasks.map view = a.tasks.map view
  owed : b.owed = a.owed
  openRuns : b.openRuns = a.openRuns
  generation : b.generation = a.generation
  prState : b.pullRequest.state = a.pullRequest.state
  prBase : b.pullRequest.mergedIntoIssueBase = a.pullRequest.mergedIntoIssueBase
  closeHeld : b.closeHeld = a.closeHeld
  attests : b.attests = a.attests
  waiters : b.agentWaiters = a.agentWaiters
  architect : b.ownArchitect = a.ownArchitect
  running : b.runningAgents = a.runningAgents
  known : b.runningAgentsKnown = a.runningAgentsKnown
  lingers : b.lingers = a.lingers
  beneath : b.beneath = a.beneath
  resting : b.resting = a.resting
  children : b.openChildren = a.openChildren
  runs : b.runs = a.runs
  entries : b.entries = a.entries

theorem Same.refl (a : State) : Same a a :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem Same.trans {a b c : State} (h1 : Same a b) (h2 : Same b c) : Same a c :=
  ⟨h2.1.trans h1.1, h2.2.trans h1.2, h2.3.trans h1.3, h2.4.trans h1.4, h2.5.trans h1.5, h2.6.trans h1.6,
    h2.7.trans h1.7, h2.8.trans h1.8, h2.9.trans h1.9, h2.10.trans h1.10, h2.11.trans h1.11, h2.12.trans h1.12,
    h2.13.trans h1.13, h2.14.trans h1.14, h2.15.trans h1.15, h2.16.trans h1.16, h2.17.trans h1.17,
    h2.18.trans h1.18⟩

/-- A held start's validity reads, of the state, its generation, the owner's architect and the view of the task of the
wait's id. -/
theorem invalidAgentWait_view {a b : State} (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (ht : b.tasks.map view = a.tasks.map view) (w : AgentWaiter) : invalidAgentWait b w = invalidAgentWait a w := by
  have hi : taskIndex b.tasks w.task = taskIndex a.tasks w.task := C5Frames.taskIndex_ids (ids_of_view ht) w.task
  obtain ⟨-, hl, -, hat, hst, hw, hr, -⟩ := view_eq (view_getD ht (taskIndex a.tasks w.task).1)
  have hs : ∀ p, stepAt (b.tasks.getD (taskIndex a.tasks w.task).1 default) p =
      stepAt (a.tasks.getD (taskIndex a.tasks w.task).1 default) p := Rows.stepAt_congr hl
  unfold invalidAgentWait claimOf
  simp only [hi, hg, ho, hat, hst, hw, hr, hs]

theorem getD_of_lt {α : Type} [Inhabited α] {l : List α} {i : Nat} (h : i < l.length) : l.getD i default = l[i] := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]

theorem getD_mem {α : Type} [Inhabited α] {l : List α} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by
  rw [getD_of_lt h]
  exact List.getElem_mem h

/-- A held start of `t`, as a member of the waits (`HeldStart` reads it by its index). -/
def HeldW (s : State) (t : Task) (w : AgentWaiter) : Prop :=
  w.task = t.id ∧ w.place = t.«at» ∧ w.generation = s.generation ∧ w.episode ≠ 0 ∧ invalidAgentWait s w = "" ∧
    w.childrenHeld = false

theorem heldStart_iff {s : State} {t : Task} : (∃ i, HeldStart s t i) ↔ ∃ w ∈ s.agentWaiters, HeldW s t w := by
  constructor
  · rintro ⟨i, hi, h1, h2, h3, h4, h5, h6⟩
    exact ⟨_, getD_mem hi, h1, h2, h3, h4, h5, h6⟩
  · rintro ⟨w, hw, h⟩
    obtain ⟨i, hi, rfl⟩ := List.mem_iff_getElem.mp hw
    rw [← getD_of_lt hi] at h
    exact ⟨i, hi, h⟩

/-- `Carried` in `b` of a task of `t`'s view, from `t`'s in `a`: the clauses that read only the task (its own pull
request among them), the plan's attesting and the close's hold carry over; the idle history and the held start are
given. -/
theorem carried_of {a b : State} {t u : Task} (h : Carried a t) (hv : view u = view t)
    (hat : b.attests = a.attests) (hch : b.closeHeld = a.closeHeld)
    (hic : Idle t → IdleCarried a t → IdleCarried b u)
    (hhs : t.state = TaskRunning → t.wait = WaitAgent → (∃ i, HeldStart a t i) → ∃ i, HeldStart b u i) :
    Carried b u := by
  obtain ⟨-, hl, -, hpl, hst, hw, -, -, hps, hpb⟩ := view_eq hv
  have hstep : ∀ p, stepAt u p = stepAt t p := Rows.stepAt_congr hl
  have hph : phaseAt u = phaseAt t := by unfold phaseAt; rw [hstep, hpl]
  have hidle : Idle u ↔ Idle t := by unfold Idle; rw [hst, hw]
  have hlen : u.line.length = t.line.length := by rw [hl]
  have himp : implements u = implements t := by unfold implements; rw [hl]
  have hmer : merges u = merges t := by unfold merges; rw [hl]
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9⟩ := h
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  -- the clauses that read only the task and the state's attesting and close's hold
  all_goals try (simp only [hst, hw, hpl, hlen, hstep, hph, hat, hps, hpb, hch, himp, hmer, hidle]; assumption)
  · intro hi
    exact hic (hidle.mp hi) (h8 (hidle.mp hi))
  · intro hr hwa
    rw [hst] at hr
    rw [hw] at hwa
    exact hhs hr hwa (h9 hr hwa)

theorem phaseAt_view {t u : Task} (hv : view u = view t) : phaseAt u = phaseAt t := by
  obtain ⟨-, hl, -, hpl, -⟩ := view_eq hv
  unfold phaseAt
  rw [Rows.stepAt_congr hl, hpl]

/-- The idle history in `b` of a task of `t`'s view: an owed start as given, the open run as given, and the
acceptance, the merge into another issue's branch and the merge whose own pull request is open, closed, or on main with
the close held as `t`'s (the task's own pull request is in its view; the close's hold is `a`'s). -/
theorem idleCarried_of {a b : State} {t u : Task} (h : IdleCarried a t) (hv : view u = view t)
    (hch : b.closeHeld = a.closeHeld)
    (hso : StartOwed a t → IdleCarried b u) (hor : OpenRunAt a t → IdleCarried b u) : IdleCarried b u := by
  obtain ⟨-, -, -, hpl, -, -, -, -, hps, hpb⟩ := view_eq hv
  have hom : onMainByOwnPullRequest u = onMainByOwnPullRequest t := by
    unfold onMainByOwnPullRequest; rw [hps, hpb]
  rcases h with h | h | h | ⟨h1, h2, h3⟩ | ⟨h1, h2⟩ | h
  · exact hso h
  · exact hor h
  · exact Or.inr (Or.inr (Or.inl (by rw [phaseAt_view hv]; exact h)))
  · exact Or.inr (Or.inr (Or.inr (Or.inl
      ⟨by rw [phaseAt_view hv]; exact h1, by rw [hps]; exact h2, by rw [hpb]; exact h3⟩)))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
      ⟨by rw [phaseAt_view hv]; exact h1, by rw [hps, hom, hch]; exact h2⟩))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (by rw [hpl]; exact h)))))

theorem startOwed_of {a b : State} {t u : Task} (h : StartOwed a t) (hv : view u = view t)
    (ho : ∀ o ∈ a.owed, o.task = t.id → o.place = t.«at» → o ∈ b.owed) : StartOwed b u := by
  obtain ⟨hid, -, -, hat, -⟩ := view_eq hv
  obtain ⟨o, hm, h1, h2⟩ := h
  exact ⟨o, ho o hm h1 h2, by rw [hid]; exact h1, by rw [hat]; exact h2⟩

theorem openRunAt_of {a b : State} {t u : Task} (h : OpenRunAt a t) (hv : view u = view t)
    (hr : b.openRuns = a.openRuns) (hg : b.generation = a.generation) : OpenRunAt b u := by
  obtain ⟨hid, -, -, hat, -⟩ := view_eq hv
  unfold OpenRunAt at h ⊢
  rw [hr, hg, hid, hat]
  exact h

/-- A held start of `t` in `a` is one of `u` in `b`, where the wait stays and the state agrees on what its validity
reads. -/
theorem heldW_of {a b : State} {t u : Task} {w : AgentWaiter} (h : HeldW a t w) (hv : view u = view t)
    (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (ht : b.tasks.map view = a.tasks.map view) : HeldW b u w := by
  obtain ⟨hid, -, -, hat, -⟩ := view_eq hv
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := h
  exact ⟨by rw [hid]; exact h1, by rw [hat]; exact h2, by rw [hg]; exact h3, h4,
    by rw [invalidAgentWait_view hg ho ht]; exact h5, h6⟩

/-- The held start of `t` in `a` is one of `u`, a task of `t`'s view, in `b`, where the waits stay and the state agrees
on what their validity reads. -/
theorem waits_of {a b : State} {t u : Task} (h : Waits a t) (hv : view u = view t)
    (hw : b.agentWaiters = a.agentWaiters) (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (ht : b.tasks.map view = a.tasks.map view) : Waits b u := by
  obtain ⟨-, -, -, -, hst, hwt, -⟩ := view_eq hv
  intro hr hwa
  rw [hst] at hr
  rw [hwt] at hwa
  obtain ⟨w, hwm, hW⟩ := heldStart_iff.mp (h hr hwa)
  exact heldStart_iff.mpr ⟨w, hw ▸ hwm, heldW_of hW hv hg ho ht⟩

/-- Every task of `b` stands as one of `a`'s of the same view, so keeps the held start that task keeps. -/
theorem waits_tasks {a b : State} (hw : b.agentWaiters = a.agentWaiters) (hg : b.generation = a.generation)
    (ho : b.ownArchitect = a.ownArchitect) (ht : b.tasks.map view = a.tasks.map view)
    (h : ∀ t ∈ a.tasks, Waits a t) : ∀ t ∈ b.tasks, Waits b t := by
  intro u hu
  obtain ⟨t, htm, hv⟩ := mem_of_view ht hu
  exact waits_of (h t htm) hv.symm hw hg ho ht

/-- `b` agrees with `a` on every field the ledger reads. -/
structure SameL (a b : State) : Prop where
  tasks : b.tasks.map view = a.tasks.map view
  owed : b.owed = a.owed
  openRuns : b.openRuns = a.openRuns
  generation : b.generation = a.generation
  prState : b.pullRequest.state = a.pullRequest.state
  prBase : b.pullRequest.mergedIntoIssueBase = a.pullRequest.mergedIntoIssueBase
  closeHeld : b.closeHeld = a.closeHeld
  attests : b.attests = a.attests
  waiters : b.agentWaiters = a.agentWaiters
  architect : b.ownArchitect = a.ownArchitect

theorem Same.l {a b : State} (h : Same a b) : SameL a b :=
  ⟨h.tasks, h.owed, h.openRuns, h.generation, h.prState, h.prBase, h.closeHeld, h.attests, h.waiters, h.architect⟩

/-- A task carries in `b` what a task of the same view carries in `a`, where `b` agrees with `a`. -/
theorem carried_same {a b : State} (hS : SameL a b) {t u : Task} (hv : view u = view t) (h : Carried a t) :
    Carried b u :=
  carried_of h hv hS.attests hS.closeHeld
    (fun _ hi => idleCarried_of hi hv hS.closeHeld
      (fun ho => Or.inl (startOwed_of ho hv fun o hm _ _ => hS.owed ▸ hm))
      (fun hr => Or.inr (Or.inl (openRunAt_of hr hv hS.openRuns hS.generation))))
    (fun _ _ hh => by
      rw [heldStart_iff] at hh ⊢
      obtain ⟨w, hw, hW⟩ := hh
      exact ⟨w, hS.waiters ▸ hw, heldW_of hW hv hS.generation hS.architect hS.tasks⟩)

theorem always_view {t u : Task} (hv : view u = view t) (h : Always t) : Always u := by
  obtain ⟨-, hl, -, hat, hst, -⟩ := view_eq hv
  unfold Always at h ⊢
  rw [hst, hl, hat]
  exact h

/-- Every task of `b` stands as one of `a`'s of the same view, so carries what that task always carries. -/
theorem always_tasks {a b : State} (ht : b.tasks.map view = a.tasks.map view) (h : ∀ t ∈ a.tasks, Always t) :
    ∀ t ∈ b.tasks, Always t := by
  intro u hu
  obtain ⟨t, htm, hv⟩ := mem_of_view ht hu
  exact always_view hv.symm (h t htm)

theorem ledger_same {P : List (String × Int64)} {a b : State} (hS : SameL a b) (h : Ledger P a) : Ledger P b := by
  refine ledger_mk (always_tasks hS.tasks (Ledger.always h))
    (fun u hu _ => waits_tasks hS.waiters hS.generation hS.architect hS.tasks (Ledger.waits h) u hu) fun u hu hp => ?_
  obtain ⟨t, ht, hv⟩ := mem_of_view hS.tasks hu
  obtain ⟨hid, -, -, hat, -⟩ := view_eq hv
  exact carried_same hS hv.symm (Ledger.carried h t ht (by rw [hid, hat]; exact hp))

/-- What the contract reads of a task: its id, line and needs. -/
def key3 (t : Task) : String × List LineStep × List String := (t.id, t.line, t.needs)

theorem key_of_view {a b : List Task} (h : b.map view = a.map view) : b.map key3 = a.map key3 := by
  have := congrArg (List.map fun v : View => (v.id, v.line, v.needs)) h
  have e : (key3 : Task → String × List LineStep × List String) = fun x => (x.id, x.line, x.needs) := rfl
  rw [e]
  simpa [List.map_map, Function.comp_def, view] using this

theorem mem_of_key {a b : List Task} (h : b.map key3 = a.map key3) {t : Task} (ht : t ∈ b) :
    ∃ u ∈ a, u.id = t.id ∧ u.line = t.line ∧ u.needs = t.needs := by
  have : key3 t ∈ a.map key3 := by rw [← h]; exact List.mem_map_of_mem ht
  obtain ⟨u, hu, he⟩ := List.mem_map.mp this
  simp only [key3, Prod.mk.injEq] at he
  exact ⟨u, hu, he⟩

theorem ids_of_key {a b : List Task} (h : b.map key3 = a.map key3) : b.map (·.id) = a.map (·.id) := by
  have := congrArg (List.map Prod.fst) h
  simpa [List.map_map, Function.comp_def, key3] using this

/-- The parts of the contract that read only the tasks' ids, lines and needs. -/
def TasksContract (s : State) : Prop :=
  Rows.Contract s ∧ NeedsAcyclic s ∧ OneMerge s ∧ ∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n

theorem tasksContract_key {a b : State} (ht : b.tasks.map key3 = a.tasks.map key3) (h : TasksContract a) :
    TasksContract b := by
  obtain ⟨⟨r1, r2, r3⟩, ⟨rank, hr⟩, ⟨m1, m2⟩, hn⟩ := h
  have hm : ∀ {x y : Task}, x.line = y.line → merges x = merges y := fun e => by unfold merges; rw [e]
  refine ⟨⟨by rw [ids_of_key ht]; exact r1, fun u hu => ?_, fun u hu => ?_⟩, ⟨rank, fun u hu n hn' => ?_⟩,
    ⟨fun u hu v hv hmu hmv => ?_, fun u hu v hv hmv => ?_⟩, fun u hu n hn' => ?_⟩
  · obtain ⟨t, htm, -, hl, -⟩ := mem_of_key ht hu
    unfold Rows.ImplementsAtSteps
    rw [← hl]
    exact r2 t htm
  · obtain ⟨t, htm, -, hl, -⟩ := mem_of_key ht hu
    rw [← hl]
    exact r3 t htm
  · obtain ⟨t, htm, hid, -, hn⟩ := mem_of_key ht hu
    rw [← hid]
    exact hr t htm n (by rw [hn]; exact hn')
  · obtain ⟨t, htm, hid, hl, -⟩ := mem_of_key ht hu
    obtain ⟨t', htm', hid', hl', -⟩ := mem_of_key ht hv
    rw [← hid, ← hid']
    exact m1 t htm t' htm' (by rw [hm hl]; exact hmu) (by rw [hm hl']; exact hmv)
  · obtain ⟨t, htm, -, -, hn⟩ := mem_of_key ht hu
    obtain ⟨t', htm', hid', hl', -⟩ := mem_of_key ht hv
    rw [← hid', ← hn]
    exact m2 t htm t' htm' (by rw [hm hl']; exact hmv)
  · obtain ⟨t, htm, -, -, hnd⟩ := mem_of_key ht hu
    obtain ⟨v, hv, hvid⟩ := hn t htm n (by rw [hnd]; exact hn')
    obtain ⟨w, hw, hwid, -⟩ := mem_of_key ht.symm hv
    exact ⟨w, hw, hwid.trans hvid⟩

theorem noHolds_tasks {a b : State} (ht : b.tasks.map view = a.tasks.map view) (hw : b.agentWaiters = a.agentWaiters)
    (hl : b.lingers = a.lingers) (hb : b.beneath = a.beneath) (hr : b.resting = a.resting)
    (hc : b.openChildren = a.openChildren) (h : NoHolds a) : NoHolds b := by
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := h
  refine ⟨hl ▸ h1, hb ▸ h2, hr ▸ h3, hc ▸ h4, fun u hu => ?_, hw ▸ h6⟩
  obtain ⟨t, htm, hv⟩ := mem_of_view ht hu
  obtain ⟨-, -, -, -, hst, -, -, hh, -⟩ := view_eq hv
  rw [← hst, ← hh]
  exact h5 t htm

theorem repairCanMoveAt_of {a b : State} {t u : Task} (hid : u.id = t.id) (hl : u.line = t.line)
    (hf : u.ciFix = t.ciFix) (hg : b.generation = a.generation)
    (ho : ∀ o ∈ a.owed, o ∈ b.owed) (hr : ∀ r ∈ a.openRuns, r ∈ b.openRuns)
    {place : Int64} (h : RepairCanMoveAt a t place) : RepairCanMoveAt b u place := by
  cases hFix : t.ciFix with
  | none => simp only [RepairCanMoveAt, hFix] at h
  | some f =>
    simp only [RepairCanMoveAt, hf, hFix, Rows.stepAt_congr hl, hid, hg] at h ⊢
    obtain ⟨hRun, hOwe | hOpen⟩ := h
    refine ⟨hRun, ?_⟩
    · obtain ⟨o, hom, hm⟩ := hOwe
      exact Or.inl ⟨o, ho o hom, by simpa only [repairOwedMatch, hid] using hm⟩
    · obtain ⟨r, hrm, hm⟩ := hOpen
      exact Or.inr ⟨r, hr r hrm, hm⟩

/-- Every surviving repair occupant still has a delivery to receive or its own report to send. -/
def RepairOwedFrame (s : State) (next : List Owed) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ t ∈ s.tasks, t.id = a.task →
    RepairCanMoveAt s t a.place → RepairCanMoveAt { s with owed := next } t a.place

/-- A filter may remove a repair's owed delivery only when the matching report is already available.
The guards match the task, repair place and entry rather than the primary's cursor. -/
theorem repairOwedFrame_filter (s : State) (remove : Owed → Bool)
    (h : ∀ a ∈ s.runningAgents, ∀ t ∈ s.tasks, t.id = a.task → ∀ f, t.ciFix = some f →
      CIFix.runsAt t.ciFix a.place f.entry = true →
      ∀ o ∈ s.owed, repairOwedMatch t f o = true → remove o = true →
        ∃ r ∈ s.openRuns, r.task = t.id ∧ r.place = a.place ∧ r.entry = f.entry ∧
          r.role = (stepAt t a.place).1.role ∧ r.generation = s.generation) :
    RepairOwedFrame s (s.owed.filter fun o => !remove o) := by
  intro a ha t ht hid hMove
  cases hf : t.ciFix with
  | none => simp only [RepairCanMoveAt, hf] at hMove
  | some f =>
    simp only [RepairCanMoveAt, hf] at hMove ⊢
    obtain ⟨hRun, hOwe | hOpen⟩ := hMove
    refine ⟨hRun, ?_⟩
    · obtain ⟨o, ho, hMatch⟩ := hOwe
      cases hr : remove o
      · exact Or.inl ⟨o, List.mem_filter.mpr ⟨ho, by simp only [hr, Bool.not_false]⟩, hMatch⟩
      · exact Or.inr (h a ha t ht hid f hf hRun o ho hMatch hr)
    · exact Or.inr hOpen

theorem occupants_tasks {a b : State} (ht : b.tasks.map view = a.tasks.map view)
    (hr : b.runningAgents = a.runningAgents) (h : Occupants a)
    (hRepair : ∀ t ∈ a.tasks, ∀ u ∈ b.tasks, view u = view t →
      ∀ p, RepairCanMoveAt a t p → RepairCanMoveAt b u p) : Occupants b := by
  obtain ⟨h1, h2⟩ := h
  refine ⟨hr ▸ h1, fun o ho => ?_⟩
  obtain ⟨t, htm, hid, hOcc⟩ := h2 o (hr ▸ ho)
  obtain ⟨u, hu, hv⟩ := mem_of_view ht.symm htm
  obtain ⟨hid', hl, -, hat, hst, hw, -⟩ := view_eq hv
  refine ⟨u, hu, hid'.trans hid, ?_⟩
  rcases hOcc with ⟨hIdle, hPrimary⟩ | hRep
  · left
    refine ⟨?_, ?_⟩
    · unfold Idle at hIdle ⊢
      rwa [hst, hw, Rows.stepAt_congr hl, hat]
    · unfold PrimaryOccupantUnique at hPrimary ⊢
      simpa only [hr, hid', view_ciFix hv] using hPrimary
  · exact Or.inr (hRepair t htm u hu hv _ hRep)

/-- The parts of `Contract0`. -/
theorem Contract0.parts {s : State} (h : Contract0 s) :
    TasksContract s ∧ s.runningAgentsKnown = true ∧ (∀ w ∈ s.agentWaiters, w.episode ≠ 0) ∧ OwesApart s ∧
      EntriesBelow s ∧ RunsApart s ∧ NoMergeWaits s := by
  unfold Contract0 Contract at h
  obtain ⟨h1, h2, -, h4, h5, h6, h7, h8, ⟨h9, h11⟩, h10⟩ := h
  exact ⟨⟨h1, h4, h5, h10⟩, h2, h6, h7, h8, h9, h11⟩

theorem contract0_mk {s : State} (h1 : TasksContract s) (h2 : s.runningAgentsKnown = true)
    (h6 : ∀ w ∈ s.agentWaiters, w.episode ≠ 0) (h7 : OwesApart s) (h8 : EntriesBelow s) (h9 : RunsApart s)
    (h11 : NoMergeWaits s) : Contract0 s := by
  unfold Contract0 Contract
  obtain ⟨h1, h4, h5, h10⟩ := h1
  exact ⟨h1, h2, Int64.le_refl 0, h4, h5, h6, h7, h8, ⟨h9, h11⟩, h10⟩

theorem Contract0.nodup {s : State} (h : Contract0 s) : (s.tasks.map (·.id)).Nodup := h.parts.1.1.1
theorem Contract0.episodes {s : State} (h : Contract0 s) : ∀ w ∈ s.agentWaiters, w.episode ≠ 0 := h.parts.2.2.1
theorem Contract0.apart {s : State} (h : Contract0 s) : OwesApart s := h.parts.2.2.2.1
theorem Contract0.below {s : State} (h : Contract0 s) : EntriesBelow s := h.parts.2.2.2.2.1
theorem Contract0.runsApart {s : State} (h : Contract0 s) : RunsApart s := h.parts.2.2.2.2.2.1
theorem Contract0.noMergeWaits {s : State} (h : Contract0 s) : NoMergeWaits s := h.parts.2.2.2.2.2.2

/-- No held start of `b` is a merge's where each is one of `a`'s. -/
theorem noMergeWaits_sub {a b : State} (h : NoMergeWaits a) (hs : ∀ w ∈ b.agentWaiters, w ∈ a.agentWaiters) :
    NoMergeWaits b :=
  fun w hw => h w (hs w hw)

/-- `Contract0` in `b` from `a`'s, where the tasks' ids, lines and needs and the running steps' flag stay: the
contract's other parts are given. -/
theorem contract0_key {a b : State} (h : Contract0 a) (ht : b.tasks.map key3 = a.tasks.map key3)
    (hk : b.runningAgentsKnown = a.runningAgentsKnown) (h6 : ∀ w ∈ b.agentWaiters, w.episode ≠ 0)
    (h7 : OwesApart b) (h8 : EntriesBelow b) (h9 : RunsApart b) (h11 : NoMergeWaits b) : Contract0 b := by
  obtain ⟨h1, h2, -⟩ := h.parts
  exact contract0_mk (tasksContract_key ht h1) (hk ▸ h2) h6 h7 h8 h9 h11

theorem contract0_tasks {a b : State} (h : Contract0 a) (ht : b.tasks.map view = a.tasks.map view)
    (hk : b.runningAgentsKnown = a.runningAgentsKnown) (h6 : ∀ w ∈ b.agentWaiters, w.episode ≠ 0)
    (h7 : OwesApart b) (h8 : EntriesBelow b) (h9 : RunsApart b) (h11 : NoMergeWaits b) : Contract0 b :=
  contract0_key h (key_of_view ht) hk h6 h7 h8 h9 h11

/-- `Contract0` reads the tasks' views, the running steps' flag, the waits, the owed starts, the open runs, the
generation, the runs and the entries. -/
theorem contract0_of {a b : State} (h : Contract0 a) (ht : b.tasks.map view = a.tasks.map view)
    (hk : b.runningAgentsKnown = a.runningAgentsKnown) (hw : b.agentWaiters = a.agentWaiters) (ho : b.owed = a.owed)
    (hr : b.openRuns = a.openRuns) (hg : b.generation = a.generation) (hu : b.runs = a.runs)
    (he : b.entries = a.entries) : Contract0 b := by
  obtain ⟨-, -, h6, h7, h8, h9, h11⟩ := h.parts
  refine contract0_tasks h ht hk (hw ▸ h6) ?_ ?_ ?_ (noMergeWaits_sub h11 fun w hm => hw ▸ hm)
  · unfold OwesApart at h7 ⊢; rw [ho, hr, hg]; exact h7
  · unfold EntriesBelow at h8 ⊢; rw [ho, hr, hu, he]; exact h8
  · unfold RunsApart at h9 ⊢; rw [hr, hu, hg]; exact h9

theorem core_same {P : List (String × Int64)} {a b : State} (hS : Same a b) (h : Core P a) : Core P b where
  contract := contract0_of h.contract hS.tasks hS.known hS.waiters hS.owed hS.openRuns hS.generation hS.runs
    hS.entries
  noHolds := noHolds_tasks hS.tasks hS.waiters hS.lingers hS.beneath hS.resting hS.children h.noHolds
  ledger := ledger_same hS.l h.ledger
  occupants := occupants_tasks hS.tasks hS.running h.occupants
    fun _ _ _ _ hv _ hR => repairCanMoveAt_of (view_eq hv).1 (view_eq hv).2.1 (view_ciFix hv) hS.generation
      (fun _ hm => hS.owed ▸ hm) (fun _ hm => hS.openRuns ▸ hm) hR

/-- A part that keeps every field the invariant reads and only adds effects keeps the invariant. -/
theorem Keeps.frame {P : List (String × Int64)} {a b : Stepping} (h : Keeps P a) (hS : Same a.s b.s) (g : Grows a b) :
    Keeps P b :=
  h.step g fun hi => Or.inr (core_same hS (invAt_iff.mp hi).1)

/-! ## Frames: the parts that keep every field the invariant reads -/

/-- `b` keeps every field of `a` the invariant reads, and only adds effects. -/
def Fr (a b : Stepping) : Prop := Same a.s b.s ∧ Grows a b

theorem Fr.refl (a : Stepping) : Fr a a := ⟨Same.refl _, Grows.refl _⟩

theorem Fr.trans {a b c : Stepping} (h1 : Fr a b) (h2 : Fr b c) : Fr a c := ⟨h1.1.trans h2.1, h1.2.trans h2.2⟩

theorem Keeps.fr {P : List (String × Int64)} {a b : Stepping} (h : Keeps P a) (f : Fr a b) : Keeps P b :=
  h.frame f.1 f.2

/-- Every field of `Same` holds by `rfl`. -/
macro "same_rfl" : tactic =>
  `(tactic| exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩)

theorem fr_emit (a : Stepping) (e : Effect) : Fr a (emit a e).2 := ⟨by same_rfl, grows_emit a e⟩

theorem emit_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (e : Effect) :
    Keeps P (emit st e).2 := h.fr (fr_emit st e)

theorem fr_tellEnded (a : Stepping) (n : Notice) : Fr a (tellEnded a n) := by
  unfold tellEnded
  split
  · exact fr_emit _ _
  · exact Fr.refl _

theorem tellEnded_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (n : Notice) :
    Keeps P (tellEnded st n) := h.fr (fr_tellEnded st n)

theorem fr_tellPullRequestAtAnotherHead (a : Stepping) (t : Task) (commit : String) (pr : PullRequest) :
    Fr a (tellPullRequestAtAnotherHead a t commit pr) := fr_emit _ _

theorem tellPullRequestAtAnotherHead_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (t : Task)
    (commit : String) (pr : PullRequest) : Keeps P (tellPullRequestAtAnotherHead st t commit pr) :=
  h.fr (fr_tellPullRequestAtAnotherHead st t commit pr)

/-- A write of the rows keeps the invariant: no part of it reads a row. -/
theorem fr_rows (a : Stepping) (rows : List Row) : Fr a { a with s.rows := rows } :=
  ⟨by same_rfl, grows_of_eq rfl rfl⟩

theorem rows_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (rows : List Row) :
    Keeps P { st with s.rows := rows } := h.fr (fr_rows st rows)

theorem fr_linked (a : Stepping) (linked : List PullRequest) : Fr a { a with s.linked := linked } :=
  ⟨by same_rfl, grows_of_eq rfl rfl⟩

theorem fr_movedAt (a : Stepping) (m : Core.Time) : Fr a { a with s.movedAt := m } :=
  ⟨by same_rfl, grows_of_eq rfl rfl⟩

theorem fr_evidence (a : Stepping) (ev : List Attestation) : Fr a { a with s.evidence := ev } :=
  ⟨by same_rfl, grows_of_eq rfl rfl⟩

theorem fr_told (a : Stepping) (told : List Told) : Fr a { a with s.told := told } :=
  ⟨by same_rfl, grows_of_eq rfl rfl⟩

theorem fr_spend (a : Stepping) (r : Report) : Fr a (spend a r) := ⟨by same_rfl, grows_of_eq rfl rfl⟩

theorem fr_mergerOwed (a : Stepping) (b : Bool) : Fr a { a with s.mergerOwed := b } :=
  ⟨by same_rfl, grows_of_eq rfl rfl⟩

/-- A write of task `i` that keeps its view keeps the tasks' views. -/
theorem map_view_set {l : List Task} {i : Nat} {x : Task} (h : view x = view (l.getD i default)) :
    (l.set i x).map view = l.map view := by
  rw [List.map_set]
  conv => rhs; rw [← C5Frames.set_getD_self l i, List.map_set]
  rw [h]

theorem fr_task (a : Stepping) (i : Nat) (x : Task) (h : view x = view (a.s.tasks.getD i default)) :
    Fr a { a with s.tasks := putTask a.s.tasks i x } :=
  ⟨⟨map_view_set h, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩,
    grows_of_eq rfl rfl⟩

/-! ## The owed starts -/

/-- What the contract asks of one owed start: its entry not above its role's highest (`EntriesBelow`), and the open
runs of its task, role and entry at its place, in the generation (`OwesApart`). -/
def OweFits (s : State) (o : Owed) : Prop :=
  o.entry ≤ max (highestEntry s.runs o.role) (roleEntry s.entries o.role) ∧
    ∀ r ∈ s.openRuns, r.task = o.task → r.role = o.role → r.entry = o.entry → 0 < r.entry →
      r.place = o.place ∧ r.generation = s.generation

/-- A change of the owed starts alone: each start owed after is owed before or fits the contract, and each idle task
outside `P` that the start owed before carried keeps an owed start or has its run open. -/
theorem core_owed {P : List (String × Int64)} {a b : State} (h : Core P a) (hS : Same a { b with owed := a.owed })
    (hfit : ∀ o ∈ b.owed, o ∈ a.owed ∨ OweFits a o)
    (hstart : ∀ t ∈ a.tasks, Idle t → (t.id, t.«at») ∉ P → StartOwed a t → StartOwed b t ∨ OpenRunAt a t) :
    Core P b := by
  obtain ⟨-, -, h6, h7, h8, h9, h11⟩ := h.contract.parts
  have ht : b.tasks.map view = a.tasks.map view := hS.tasks
  have e1 : b.openRuns = a.openRuns := hS.openRuns
  have e2 : b.runs = a.runs := hS.runs
  have e3 : b.generation = a.generation := hS.generation
  have e4 : b.entries = a.entries := hS.entries
  refine ⟨contract0_tasks h.contract ht hS.known (hS.waiters ▸ h6) ?_ ?_ ?_
    (noMergeWaits_sub h11 fun w hm => hS.waiters ▸ hm), ?_, ?_, ?_⟩
  · intro o ho r hr h1 h2 h3 h4
    rw [e1] at hr
    rw [e3]
    rcases hfit o ho with ho | ho
    · exact h7 o ho r hr h1 h2 h3 h4
    · exact ho.2 r hr h1 h2 h3 h4
  · refine ⟨fun r hr hp => ?_, fun o ho => ?_⟩
    · rw [e2, e4]
      exact h8.1 r (e1 ▸ hr) hp
    · rw [e2, e4]
      rcases hfit o ho with ho | ho
      · exact h8.2 o ho
      · exact ho.1
  · have := h9
    unfold RunsApart at this ⊢
    rw [e1, e2, e3]
    exact this
  · exact noHolds_tasks ht hS.waiters hS.lingers hS.beneath hS.resting hS.children h.noHolds
  · refine ledger_mk (always_tasks ht (Ledger.always h.ledger))
      (fun u hu _ => waits_tasks hS.waiters hS.generation hS.architect ht (Ledger.waits h.ledger) u hu)
      fun u hu hp => ?_
    obtain ⟨t, htm, hv⟩ := mem_of_view ht hu
    obtain ⟨hid, -, -, hat, -⟩ := view_eq hv
    have hp' : (t.id, t.«at») ∉ P := by rw [hid, hat]; exact hp
    refine carried_of (Ledger.carried h.ledger t htm hp') hv.symm hS.attests hS.closeHeld ?_ ?_
    · intro hi hic
      refine idleCarried_of hic hv.symm hS.closeHeld (fun ho => ?_) (fun hr => ?_)
      · rcases hstart t htm hi hp' ho with ho | hr
        · exact Or.inl (startOwed_of ho hv.symm fun o hm _ _ => hm)
        · exact Or.inr (Or.inl (openRunAt_of hr hv.symm hS.openRuns hS.generation))
      · exact Or.inr (Or.inl (openRunAt_of hr hv.symm hS.openRuns hS.generation))
    · intro _ _ hh
      rw [heldStart_iff] at hh ⊢
      obtain ⟨w, hw, hW⟩ := hh
      exact ⟨w, hS.waiters ▸ hw, heldW_of hW hv.symm hS.generation hS.architect ht⟩
  · exact occupants_tasks ht hS.running h.occupants

theorem lastAfter_mem (mk : Owed → Effect) :
    ∀ (L : Core.EffectID) (os : List Owed), lastAfter L os = L ∨ lastAfter L os ∈ (emitted mk L os).map (·.id)
  | _, [] => Or.inl rfl
  | L, o :: os => by
    rcases lastAfter_mem mk (L + 1) os with h | h
    · exact Or.inr (by simp [lastAfter, emitted, h])
    · exact Or.inr (by simp only [lastAfter, emitted, List.map_cons, List.mem_cons]; exact Or.inr h)

theorem grows_filterOwed (st : Stepping) (mk : Owed → Effect) (m : Owed → Bool) :
    Grows st { s := { st.s with owed := st.s.owed.filter (fun o => !m o),
                                lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
               effects := st.effects ++ emitted mk st.s.lastEffect (st.s.owed.filter m), «at» := st.«at» } :=
  ⟨(emitted mk st.s.lastEffect (st.s.owed.filter m)).map (·.id), by simp, lastAfter_mem mk _ _⟩

/-- The owed starts' filter `closeOwed` and `mootOwed` make. -/
theorem keeps_filterOwed {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (mk : Owed → Effect)
    (m : Owed → Bool)
    (hm : ∀ o ∈ st.s.owed, m o = true → ∀ t ∈ st.s.tasks, t.id = o.task → t.«at» = o.place → Idle t →
      (t.id, t.«at») ∈ P ∨ OpenRunAt st.s t) :
    Keeps P { s := { st.s with owed := st.s.owed.filter (fun o => !m o),
                                lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
               effects := st.effects ++ emitted mk st.s.lastEffect (st.s.owed.filter m), «at» := st.«at» } := by
  refine h.step (grows_filterOwed st mk m) fun hi => Or.inr ?_
  refine core_owed (invAt_iff.mp hi).1 (by same_rfl) (fun o ho => Or.inl (List.mem_filter.mp ho).1) ?_
  intro t ht hidle hp ⟨o, ho, h1, h2⟩
  by_cases hmo : m o = true
  · rcases hm o ho hmo t ht h1.symm h2.symm hidle with hp' | hr
    · exact absurd hp' hp
    · exact Or.inr hr
  · exact Or.inl ⟨o, List.mem_filter.mpr ⟨ho, by simpa using hmo⟩, h1, h2⟩

/-- `closeOwed` keeps the invariant where each idle task outside `P` whose start it closes has its run open at its
place in the generation. -/
theorem closeOwed_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (m : Owed → Bool)
    (outcome : Core.Outcome)
    (hm : ∀ o ∈ st.s.owed, m o = true → ∀ t ∈ st.s.tasks, t.id = o.task → t.«at» = o.place → Idle t →
      (t.id, t.«at») ∈ P ∨ OpenRunAt st.s t) :
    Keeps P (closeOwed st m outcome) := by
  rw [closeOwed_eq]
  exact keeps_filterOwed h _ m hm

/-- `mootOwed` keeps the invariant on the same condition. -/
theorem mootOwed_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (m : Owed → Bool)
    (by_ : Core.Withdrawal)
    (hm : ∀ o ∈ st.s.owed, m o = true → ∀ t ∈ st.s.tasks, t.id = o.task → t.«at» = o.place → Idle t →
      (t.id, t.«at») ∈ P ∨ OpenRunAt st.s t) :
    Keeps P (mootOwed st m by_) := by
  rw [mootOwed_eq]
  exact keeps_filterOwed h _ m hm

theorem openRuns_cond {s : State} {m : Owed → Bool}
    (hm : ∀ o ∈ s.owed, m o = true → ∃ r ∈ s.openRuns, r.task = o.task ∧ r.place = o.place ∧ r.generation = s.generation)
    {P : List (String × Int64)} :
    ∀ o ∈ s.owed, m o = true → ∀ t ∈ s.tasks, t.id = o.task → t.«at» = o.place → Idle t →
      (t.id, t.«at») ∈ P ∨ OpenRunAt s t := by
  intro o ho hmo t _ h1 h2 _
  obtain ⟨r, hr, e1, e2, e3⟩ := hm o ho hmo
  exact Or.inr ⟨r, hr, e1.trans h1.symm, e2.trans h2.symm, e3⟩

/-- `closeOwed` where each start it closes has its run open (a delivery's, `EventOK`). -/
theorem closeOwed_keeps_runs {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (m : Owed → Bool)
    (outcome : Core.Outcome)
    (hm : ∀ o ∈ st.s.owed, m o = true → ∃ r ∈ st.s.openRuns, r.task = o.task ∧ r.place = o.place ∧
      r.generation = st.s.generation) :
    Keeps P (closeOwed st m outcome) := closeOwed_keeps h m outcome (openRuns_cond hm)

theorem mootOwed_keeps_runs {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (m : Owed → Bool)
    (by_ : Core.Withdrawal)
    (hm : ∀ o ∈ st.s.owed, m o = true → ∃ r ∈ st.s.openRuns, r.task = o.task ∧ r.place = o.place ∧
      r.generation = st.s.generation) :
    Keeps P (mootOwed st m by_) := mootOwed_keeps h m by_ (openRuns_cond hm)

theorem grows_closeOwed (st : Stepping) (m : Owed → Bool) (outcome : Core.Outcome) :
    Grows st (closeOwed st m outcome) := by
  rw [closeOwed_eq]; exact grows_filterOwed st _ m

theorem grows_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    Grows st (mootOwed st m by_) := by
  rw [mootOwed_eq]; exact grows_filterOwed st _ m

/-- The owed start `owe` adds for `o`, of the effect `id`. -/
def owedOf (id : Core.EffectID) (o : Owe) : Owed :=
  { effect := id, claim := o.claim, task := o.task, place := o.place, role := o.role, entry := o.entry }

/-- `owe` keeps the invariant where its start fits the contract: its entry not above its role's highest, and each
open run of its task, role and entry at its place in the generation. -/
theorem owe_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (kind : EffectKind) (o : Owe)
    (hb : o.entry ≤ max (highestEntry st.s.runs o.role) (roleEntry st.s.entries o.role))
    (ha : ∀ r ∈ st.s.openRuns, r.task = o.task → r.role = o.role → r.entry = o.entry → 0 < r.entry →
      r.place = o.place ∧ r.generation = st.s.generation) :
    Keeps P (owe st kind o) := by
  rw [owe_eq]
  refine h.step ⟨[st.s.lastEffect + 1, st.s.lastEffect + 1 + 1], by simp [owedEffects], Or.inr (by simp)⟩
    fun hi => Or.inr ?_
  refine core_owed (invAt_iff.mp hi).1 (by same_rfl) (fun x hx => ?_) (fun t _ _ _ ho => Or.inl ?_)
  · rcases List.mem_append.mp hx with hx | hx
    · exact Or.inl hx
    · rw [List.mem_singleton] at hx
      subst hx
      exact Or.inr ⟨hb, ha⟩
  · obtain ⟨x, hx, h1, h2⟩ := ho
    exact ⟨x, List.mem_append_left _ hx, h1, h2⟩

theorem grows_owe (st : Stepping) (kind : EffectKind) (o : Owe) : Grows st (owe st kind o) := by
  rw [owe_eq]
  exact ⟨[st.s.lastEffect + 1, st.s.lastEffect + 1 + 1], by simp [owedEffects], Or.inr (by simp)⟩

/-! ## The sorted lists' insert -/

theorem mem_put_cases {α : Type} [Inhabited α] {l : List α} {v y : α} {cmp : α → α → Ordering}
    (h : y ∈ put l v cmp) : y ∈ l ∨ y = v := by
  unfold put at h
  generalize binarySearchFunc l v cmp = r at h
  obtain ⟨i, found⟩ := r
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.mem_append, List.mem_cons] at h
    rcases h with h | h | h
    · exact Or.inl (List.mem_of_mem_take h)
    · exact Or.inr h
    · exact Or.inl (List.mem_of_mem_drop h)
  · simp only [↓reduceIte] at h
    exact List.mem_or_eq_of_mem_set h

/-! ## The running steps -/

/-- A change of the running steps alone, to steps that meet `Occupants`. -/
theorem core_running {P : List (String × Int64)} {a b : State} (h : Core P a)
    (hS : Same a { b with runningAgents := a.runningAgents }) (ho : Occupants b) : Core P b where
  contract := contract0_of h.contract hS.tasks hS.known hS.waiters hS.owed hS.openRuns hS.generation hS.runs
    hS.entries
  noHolds := noHolds_tasks hS.tasks hS.waiters hS.lingers hS.beneath hS.resting hS.children h.noHolds
  ledger := ledger_same (b := b) ⟨hS.tasks, hS.owed, hS.openRuns, hS.generation, hS.prState, hS.prBase,
    hS.closeHeld, hS.attests, hS.waiters, hS.architect⟩ h.ledger
  occupants := ho

theorem forgetRunningAgent_sub (q : Stepping) (task : String) :
    (forgetRunningAgent q task).s.runningAgents.Sublist q.s.runningAgents := by
  unfold forgetRunningAgent leftAgents
  split
  · unfold forgotten
    split
    · exact List.eraseIdx_sublist _ _
    · exact List.Sublist.refl _
  · exact List.Sublist.refl _

/-- `agent_wait.go:76–91`: removal leaves every matching active repair and deletes the unique non-repair primary. -/
theorem forgetRunningAgent_gone (q : Stepping) (task : String) (hk : q.s.runningAgentsKnown = true)
    (hs : q.s.runningAgents.Pairwise OccupantBefore)
    (unique : ∀ a ∈ q.s.runningAgents, ∀ b ∈ q.s.runningAgents,
      forgettableOccupant (taskFix q.s task) task a = true →
      forgettableOccupant (taskFix q.s task) task b = true → a = b) :
    ∀ o ∈ (forgetRunningAgent q task).s.runningAgents,
      forgettableOccupant (taskFix q.s task) task o = false := by
  classical
  simp only [forgetRunningAgent, leftAgents, hk, ↓reduceIte, forgotten]
  cases hf : q.s.runningAgents.findIdx? (forgettableOccupant (taskFix q.s task) task) with
  | none => exact List.findIdx?_eq_none_iff.mp hf
  | some i =>
    obtain ⟨hi, hp, _⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    intro o ho
    obtain ⟨j, hj, hij, rfl⟩ := List.mem_eraseIdx_iff_getElem.mp ho
    apply Bool.eq_false_iff.mpr
    intro hq
    have he := unique _ (List.getElem_mem _) _ (List.getElem_mem _) hp hq
    rcases Nat.lt_or_gt_of_ne hij with hl | hl
    · have hlt := List.pairwise_iff_getElem.mp hs j i hj hi hl
      rw [he] at hlt
      exact absurd hlt (by
        unfold OccupantBefore
        rw [compareOccupants_eq.mpr rfl]
        decide)
    · have hlt := List.pairwise_iff_getElem.mp hs i j hi hj hl
      rw [he] at hlt
      exact absurd hlt (by
        unfold OccupantBefore
        rw [compareOccupants_eq.mpr rfl]
        decide)

theorem forgetRunningAgent_keeps_repair (q : Stepping) (task : String) (a : AgentOccupant)
    (ha : a ∈ q.s.runningAgents) (hr : CIFix.runsAt (taskFix q.s task) a.place 0 = true) :
    a ∈ (forgetRunningAgent q task).s.runningAgents := by
  unfold forgetRunningAgent leftAgents
  split
  · unfold forgotten
    split
    next i hfind =>
      obtain ⟨hi, hp, _⟩ := List.findIdx?_eq_some_iff_getElem.mp hfind
      obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.mp ha
      refine List.mem_eraseIdx_iff_getElem.mpr ⟨j, hj, ?_, rfl⟩
      intro h
      subst j
      simp only [forgettableOccupant, hr, Bool.not_true, Bool.and_false, Bool.false_eq_true] at hp
    next => exact ha
  · exact ha

theorem forgetRunningAgent_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (task : String) :
    Keeps P (forgetRunningAgent st task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq st task
  have hsub := forgetRunningAgent_sub st task
  rw [hra] at hsub ⊢
  refine h.step (grows_of_eq rfl rfl) fun hi => Or.inr ?_
  have hc := (invAt_iff.mp hi).1
  refine core_running hc (by same_rfl) ⟨hc.occupants.1.sublist hsub, fun o ho => ?_⟩
  obtain ⟨t, ht, hid, h⟩ := hc.occupants.2 o (hsub.subset ho)
  refine ⟨t, ht, hid, ?_⟩
  rcases h with ⟨hp, hnr, hU⟩ | hR
  · exact Or.inl ⟨hp, hnr, fun b hb hbt hn => hU b (hsub.subset hb) hbt hn⟩
  · exact Or.inr (by cases hf : t.ciFix <;> simpa only [RepairCanMoveAt, hf] using hR)

theorem grows_forgetRunningAgent (st : Stepping) (task : String) : Grows st (forgetRunningAgent st task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq st task
  rw [hra]
  exact grows_of_eq rfl rfl

theorem forgetRunningAgent_s (st : Stepping) (task : String) :
    forgetRunningAgent st task = { st with s.runningAgents := (forgetRunningAgent st task).s.runningAgents } := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq st task
  rw [hra]

theorem string_lt_trans {a b c : String} (h1 : a < b) (h2 : b < c) : a < c := String.lt_trans h1 h2

/-- The running snapshot stays ordered by task and place when an occupant is inserted. -/
theorem put_occupants_sorted {l : List AgentOccupant} (hl : l.Pairwise OccupantBefore)
    (v : AgentOccupant) : (put l v compareOccupants).Pairwise OccupantBefore :=
  put_occupants_pairwise hl v

/-- `rememberRunningAgent` either changes nothing or writes the task/place key, not held by children. -/
theorem rememberRunningAgent_cases (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    rememberRunningAgent st t step claim = st ∨
      ∃ v : AgentOccupant, v.task = t.id ∧ v.place = t.«at» ∧ v.childrenHeld = false ∧
        rememberRunningAgent st t step claim = { st with s.runningAgents := put st.s.runningAgents v compareOccupants } := by
  unfold rememberRunningAgent
  split
  · exact Or.inl rfl
  · exact Or.inr ⟨_, rfl, rfl, rfl, rfl⟩

/-- An existing primary of the task can only be replaced at its own place.
`step.go:424–427,484–485` forgets the old primary on the normal entry path before remembering the new start. -/
def PrimaryAtKey (s : State) (t : Task) : Prop :=
  ∀ u ∈ s.tasks, u.id = t.id → ∀ b ∈ s.runningAgents, b.task = t.id →
    CIFix.runsAt u.ciFix b.place 0 = false → b.place = t.«at»

theorem taskFix_of_member {s : State} {t : Task} (hN : (s.tasks.map (·.id)).Nodup) (ht : t ∈ s.tasks) :
    taskFix s t.id = t.ciFix := by
  have hf := (Workflow.taskIndex_found (List.mem_map_of_mem ht)).1
  obtain ⟨-, hu, hid⟩ := C5Frames.taskIndex_found hf
  have hu' := C5Frames.eq_of_ids_nodup hN hu ht hid
  unfold taskFix
  simp only [hf, ↓reduceIte, hu']

theorem forgetRunningAgent_no_primary {P : List (String × Int64)} {st : Stepping} (h : Core P st.s)
    (t : Task) (ht : t ∈ st.s.tasks) :
    ∀ a ∈ (forgetRunningAgent st t.id).s.runningAgents, a.task = t.id →
      CIFix.runsAt t.ciFix a.place 0 = true := by
  have hf := taskFix_of_member h.contract.nodup ht
  have hg := forgetRunningAgent_gone st t.id h.contract.parts.2.1 h.occupants.1
  have hu : ∀ a ∈ st.s.runningAgents, ∀ b ∈ st.s.runningAgents,
      forgettableOccupant (taskFix st.s t.id) t.id a = true →
      forgettableOccupant (taskFix st.s t.id) t.id b = true → a = b := by
    intro a ha b hb hA hB
    simp only [forgettableOccupant, hf, Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at hA hB
    obtain ⟨u, hu, hid, hOcc⟩ := h.occupants.2 a ha
    have he := C5Frames.eq_of_ids_nodup h.contract.nodup hu ht (hid.trans hA.1)
    subst he
    rcases hOcc with ⟨-, -, hUnique⟩ | hRepair
    · exact (hUnique b hb hB.1 hB.2).symm
    · exact absurd hRepair.running (by rw [hA.2]; decide)
  intro a ha htask
  have he := hg hu a ha
  simpa only [forgettableOccupant, hf, htask, beq_self_eq_true, Bool.true_and, Bool.not_eq_false'] using he

theorem forgetRunningAgent_primaryAtKey {P : List (String × Int64)} {st : Stepping} (h : Core P st.s)
    (t : Task) (ht : t ∈ st.s.tasks) :
    PrimaryAtKey (forgetRunningAgent st t.id).s t := by
  intro u hu hud b hb hbt hpr
  have he := C5Frames.eq_of_ids_nodup h.contract.nodup hu ht hud
  subst he
  exact absurd (forgetRunningAgent_no_primary h t ht b hb hbt) (by rw [hpr]; decide)

theorem rememberRunningAgent_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (t : Task)
    (step : LineStep) (claim : String) (hkey : PrimaryAtKey st.s t)
    (ht : ∃ u ∈ st.s.tasks, u.id = t.id ∧
      (((Idle u ∧ (stepAt u u.«at»).2 = true) ∨ u.state = TaskRunning ∧ u.wait = WaitJoin) ∧
        CIFix.runsAt u.ciFix t.«at» 0 = false ∨ RepairCanMoveAt st.s u t.«at»)) :
    Keeps P (rememberRunningAgent st t step claim) := by
  rcases rememberRunningAgent_cases st t step claim with he | ⟨v, hvt, hvp, _, he⟩
  · rw [he]; exact h
  · rw [he]
    refine h.step (grows_of_eq rfl rfl) fun hi => Or.inr ?_
    have hc := (invAt_iff.mp hi).1
    let agents := put st.s.runningAgents v compareOccupants
    have hs : agents.Pairwise OccupantBefore := put_occupants_sorted hc.occupants.1 v
    have hv : v ∈ agents := mem_put_self _ _ _
    refine core_running hc (by same_rfl) ⟨hs, fun o ho => ?_⟩
    change o ∈ agents at ho
    rcases mem_put_cases ho with hoOld | rfl
    · obtain ⟨u, hu, hid, hOld⟩ := hc.occupants.2 o hoOld
      refine ⟨u, hu, hid, ?_⟩
      rcases hOld with ⟨hp, hnr, hUniq⟩ | hRepair
      · refine Or.inl ⟨hp, hnr, fun b hb hbt hnrB => ?_⟩
        change b ∈ agents at hb
        rcases mem_put_cases hb with hbOld | rfl
        · exact hUniq b hbOld hbt hnrB
        · have hut : u.id = t.id := hbt.symm.trans hvt
          have hop := hkey u hu hut o hoOld (hid.symm.trans hut) hnr
          exact occupant_unique hs hv ho (Prod.ext (hbt.trans hid) (hvp.trans hop.symm))
      · exact Or.inr (by cases hf : u.ciFix <;> simpa only [RepairCanMoveAt, hf] using hRepair)
    · obtain ⟨u, hu, hut, hNew⟩ := ht
      refine ⟨u, hu, hut.trans hvt.symm, ?_⟩
      rcases hNew with ⟨hp, hnr⟩ | hRepair
      · refine Or.inl ⟨hp, by rwa [hvp], fun b hb hbt hnrB => ?_⟩
        change b ∈ agents at hb
        rcases mem_put_cases hb with hbOld | rfl
        · have hbp := hkey u hu hut b hbOld (hbt.trans hut) hnrB
          exact occupant_unique hs hb hv (Prod.ext (hbt.trans (hut.trans hvt.symm)) (hbp.trans hvp.symm))
        · rfl
      · rw [← hvp] at hRepair
        exact Or.inr (by cases hf : u.ciFix <;> simpa only [RepairCanMoveAt, hf] using hRepair)

theorem grows_rememberRunningAgent (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    Grows st (rememberRunningAgent st t step claim) := by
  unfold rememberRunningAgent
  split
  · exact Grows.refl _
  · exact grows_of_eq rfl rfl

/-! ## The held starts -/

/-- A change of the held starts alone: each held start after is the core's and not held by children, and each task
that waits for its agent, its start exempt or not, keeps a held start. -/
theorem core_waiters {P : List (String × Int64)} {a b : State} (h : Core P a)
    (hS : Same a { b with agentWaiters := a.agentWaiters })
    (hw : ∀ w ∈ b.agentWaiters, w.episode ≠ 0 ∧ w.childrenHeld = false ∧ w.start.phase ≠ Merging)
    (hheld : ∀ t ∈ a.tasks, t.state = TaskRunning → t.wait = WaitAgent →
      (∃ w ∈ a.agentWaiters, HeldW a t w) → ∃ w ∈ b.agentWaiters, HeldW a t w) : Core P b := by
  obtain ⟨-, -, -, h7, h8, h9, -⟩ := h.contract.parts
  have ht : b.tasks.map view = a.tasks.map view := hS.tasks
  have eg : b.generation = a.generation := hS.generation
  have ea : b.ownArchitect = a.ownArchitect := hS.architect
  refine ⟨contract0_tasks h.contract ht hS.known (fun w hm => (hw w hm).1) ?_ ?_ ?_ (fun w hm => (hw w hm).2.2),
    ?_, ?_, ?_⟩
  · have := h7; unfold OwesApart at this ⊢
    rw [show b.owed = a.owed from hS.owed, show b.openRuns = a.openRuns from hS.openRuns, eg]; exact this
  · have := h8; unfold EntriesBelow at this ⊢
    rw [show b.owed = a.owed from hS.owed, show b.openRuns = a.openRuns from hS.openRuns,
      show b.runs = a.runs from hS.runs, show b.entries = a.entries from hS.entries]; exact this
  · have := h9; unfold RunsApart at this ⊢
    rw [show b.openRuns = a.openRuns from hS.openRuns, show b.runs = a.runs from hS.runs, eg]; exact this
  · obtain ⟨h1, h2, h3, h4, h5, -⟩ := h.noHolds
    refine ⟨hS.lingers ▸ h1, hS.beneath ▸ h2, hS.resting ▸ h3, hS.children ▸ h4, fun u hu => ?_,
      fun w hm => (hw w hm).2.1⟩
    obtain ⟨t, htm, hv⟩ := mem_of_view ht hu
    obtain ⟨-, -, -, -, hst, -, -, hh, -⟩ := view_eq hv
    rw [← hst, ← hh]
    exact h5 t htm
  · have hwaits : ∀ u ∈ b.tasks, Waits b u := by
      intro u hu hr hwa
      obtain ⟨t, htm, hv⟩ := mem_of_view ht hu
      obtain ⟨-, -, -, -, hst, hwt, -⟩ := view_eq hv
      rw [← hst] at hr
      rw [← hwt] at hwa
      rw [heldStart_iff]
      obtain ⟨w, hm, hW⟩ := hheld t htm hr hwa (heldStart_iff.mp (Ledger.waits h.ledger t htm hr hwa))
      exact ⟨w, hm, heldW_of hW hv.symm eg ea ht⟩
    refine ledger_mk (always_tasks ht (Ledger.always h.ledger)) (fun u hu _ => hwaits u hu) fun u hu hp => ?_
    obtain ⟨t, htm, hv⟩ := mem_of_view ht hu
    obtain ⟨hid, -, -, hat, hst, hwt, -⟩ := view_eq hv
    have hp' : (t.id, t.«at») ∉ P := by rw [hid, hat]; exact hp
    refine carried_of (Ledger.carried h.ledger t htm hp') hv.symm hS.attests hS.closeHeld ?_ ?_
    · intro _ hic
      exact idleCarried_of hic hv.symm hS.closeHeld
        (fun ho => Or.inl (startOwed_of ho hv.symm fun o hm _ _ => hS.owed ▸ hm))
        (fun hr => Or.inr (Or.inl (openRunAt_of hr hv.symm hS.openRuns hS.generation)))
    · intro hr hwa _
      rw [hst] at hr
      rw [hwt] at hwa
      exact hwaits u hu hr hwa
  · exact occupants_tasks ht hS.running h.occupants
      fun _ _ _ _ hv _ hR => repairCanMoveAt_of (view_eq hv).1 (view_eq hv).2.1 (view_ciFix hv) hS.generation
        (fun _ hm => hS.owed ▸ hm) (fun _ hm => hS.openRuns ▸ hm) hR

theorem heldW_task {s : State} {t : Task} {w : AgentWaiter} (h : HeldW s t w) : w.task = t.id := h.1

/-- `removeAgentWait` keeps the invariant where no task of the removed wait's id waits for its agent. -/
theorem removeAgentWait_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (i : Nat)
    (hr : ∀ t ∈ st.s.tasks, t.id = (st.s.agentWaiters.getD i default).task → t.state = TaskRunning →
      t.wait ≠ WaitAgent) :
    Keeps P (removeAgentWait st i) := by
  unfold removeAgentWait
  rw [← List.eraseIdx_eq_take_drop_succ]
  refine h.step (grows_of_eq rfl rfl) fun hi => Or.inr ?_
  have hc := (invAt_iff.mp hi).1
  have hep := hc.contract.episodes
  refine core_waiters hc (by same_rfl) (fun w hm => ?_) ?_
  · have hm' := (List.eraseIdx_sublist _ _).subset hm
    exact ⟨hep w hm', hc.noHolds.2.2.2.2.2 w hm', hc.contract.noMergeWaits w hm'⟩
  · intro t ht hrun hwa ⟨w, hm, hW⟩
    refine ⟨w, ?_, hW⟩
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.mp hm
    refine List.mem_eraseIdx_iff_getElem.mpr ⟨j, hj, fun hji => ?_, rfl⟩
    subst hji
    exact hr t ht (by rw [getD_of_lt hj]; exact (heldW_task hW).symm) hrun hwa

theorem grows_removeAgentWait (st : Stepping) (i : Nat) : Grows st (removeAgentWait st i) := grows_of_eq rfl rfl

/-- `mootAgentWait` keeps the invariant on `removeAgentWait`'s condition. -/
theorem mootAgentWait_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (i : Nat)
    (by_ : Core.Withdrawal)
    (hr : ∀ t ∈ st.s.tasks, t.id = (st.s.agentWaiters.getD i default).task → t.state = TaskRunning →
      t.wait ≠ WaitAgent) :
    Keeps P (mootAgentWait st i by_) := by
  unfold mootAgentWait
  exact removeAgentWait_keeps (emit_keeps h _) i hr

theorem grows_mootAgentWait (st : Stepping) (i : Nat) (by_ : Core.Withdrawal) : Grows st (mootAgentWait st i by_) := by
  unfold mootAgentWait
  exact (grows_emit _ _).trans (grows_removeAgentWait _ _)

theorem startWithdrawals_last (issue : String) (g : Int64) (task : String) (by_ : Core.Withdrawal) :
    ∀ (L : Core.EffectID) (ws : List AgentWaiter),
      startWithdrawals issue g task by_ L ws = [] ∨
        L + Int64.ofNat (startWithdrawals issue g task by_ L ws).length ∈
          (startWithdrawals issue g task by_ L ws).map (·.id)
  | _, [] => Or.inl rfl
  | L, w :: ws => by
    unfold startWithdrawals
    split
    · right
      rcases startWithdrawals_last issue g task by_ (L + 1) ws with h | h
      · rw [h]; simp
      · simp only [List.length_cons, List.map_cons, List.mem_cons]
        right
        have e : L + Int64.ofNat ((startWithdrawals issue g task by_ (L + 1) ws).length + 1) =
            L + 1 + Int64.ofNat (startWithdrawals issue g task by_ (L + 1) ws).length := by
          rw [Int64.ofNat_add, Int64.add_comm (Int64.ofNat _) (Int64.ofNat 1), ← Int64.add_assoc]
          rfl
        rw [e]
        exact h
    · exact startWithdrawals_last issue g task by_ L ws

theorem grows_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    Grows st (mootAgentTask st task by_) := by
  rw [mootAgentTask_spec]
  refine ⟨(startWithdrawals st.s.issue st.s.generation task by_ st.s.lastEffect st.s.agentWaiters).map (·.id),
    by simp, ?_⟩
  rcases startWithdrawals_last st.s.issue st.s.generation task by_ st.s.lastEffect st.s.agentWaiters with h | h
  · left; rw [h]; simp
  · exact Or.inr h

/-- `mootAgentTask` keeps the invariant where no task of its id waits for its agent. -/
theorem mootAgentTask_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (task : String)
    (by_ : Core.Withdrawal)
    (hr : ∀ t ∈ st.s.tasks, t.id = task → t.state = TaskRunning → t.wait ≠ WaitAgent) :
    Keeps P (mootAgentTask st task by_) := by
  have hg := grows_mootAgentTask st task by_
  rw [mootAgentTask_spec] at hg ⊢
  refine h.step hg fun hi => Or.inr ?_
  have hc := (invAt_iff.mp hi).1
  have hep := hc.contract.episodes
  refine core_waiters hc (by same_rfl) (fun w hm => ?_) ?_
  · have hm' := (List.mem_filter.mp hm).1
    exact ⟨hep w hm', hc.noHolds.2.2.2.2.2 w hm', hc.contract.noMergeWaits w hm'⟩
  · intro t ht hrun hwa ⟨w, hm, hW⟩
    refine ⟨w, List.mem_filter.mpr ⟨hm, ?_⟩, hW⟩
    simp only [bne_iff_ne, ne_eq, decide_eq_true_eq]
    intro he
    exact hr t ht ((heldW_task hW).symm.trans he) hrun hwa

/-! ## The runs -/

theorem highestEntry_loop (role : String) :
    ∀ (l : List Run) (h0 : Int64),
      let r := (forIn (m := Id) l h0 fun run high =>
        if (run.role == role && decide (run.entry > high)) = true then pure (ForInStep.yield run.entry)
        else pure (ForInStep.yield high))
      h0 ≤ r ∧ (∀ x ∈ l, x.role = role → x.entry ≤ r) ∧ (r = h0 ∨ ∃ x ∈ l, x.role = role ∧ r = x.entry)
  | [], h0 => ⟨Int64.le_refl _, by simp, Or.inl rfl⟩
  | x :: l, h0 => by
    simp only [List.forIn_cons]
    by_cases hx : (x.role == role && decide (x.entry > h0)) = true
    · simp only [hx, ↓reduceIte, pure_bind]
      obtain ⟨h1, h2, h3⟩ := highestEntry_loop role l x.entry
      simp only [Bool.and_eq_true, beq_iff_eq, decide_eq_true_eq] at hx
      refine ⟨Int64.le_trans (Int64.le_of_lt hx.2) h1, ?_, ?_⟩
      · intro y hy hr
        rcases List.mem_cons.mp hy with rfl | hy
        · exact h1
        · exact h2 y hy hr
      · rcases h3 with h3 | ⟨y, hy, hr, he⟩
        · exact Or.inr ⟨x, List.mem_cons_self, hx.1, h3⟩
        · exact Or.inr ⟨y, List.mem_cons_of_mem _ hy, hr, he⟩
    · simp only [hx, Bool.false_eq_true, ↓reduceIte, pure_bind]
      obtain ⟨h1, h2, h3⟩ := highestEntry_loop role l h0
      refine ⟨h1, ?_, ?_⟩
      · intro y hy hr
        rcases List.mem_cons.mp hy with rfl | hy
        · simp only [Bool.and_eq_true, beq_iff_eq, decide_eq_true_eq, not_and, hr, true_implies] at hx
          exact Int64.le_trans (Int64.not_lt.mp hx) h1
        · exact h2 y hy hr
      · rcases h3 with h3 | ⟨y, hy, hr, he⟩
        · exact Or.inl h3
        · exact Or.inr ⟨y, List.mem_cons_of_mem _ hy, hr, he⟩

theorem highestEntry_spec (l : List Run) (role : String) :
    0 ≤ highestEntry l role ∧ (∀ x ∈ l, x.role = role → x.entry ≤ highestEntry l role) ∧
      (highestEntry l role = 0 ∨ ∃ x ∈ l, x.role = role ∧ highestEntry l role = x.entry) := by
  have := highestEntry_loop role l 0
  unfold highestEntry
  simp only [Id.run_bind] at this ⊢
  exact this

/-- A list of runs that holds a run of each role and entry of `a`'s holds `a`'s highest entries. -/
theorem highestEntry_mono {a b : List Run} (h : ∀ x ∈ a, ∃ y ∈ b, y.role = x.role ∧ y.entry = x.entry)
    (role : String) : highestEntry a role ≤ highestEntry b role := by
  obtain ⟨-, -, ha⟩ := highestEntry_spec a role
  obtain ⟨hb0, hb, -⟩ := highestEntry_spec b role
  rcases ha with ha | ⟨x, hx, hr, he⟩
  · rw [ha]; exact hb0
  · obtain ⟨y, hy, hyr, hye⟩ := h x hx
    rw [he, ← hye]
    exact hb y hy (hyr.trans hr)

theorem runOrder_eq {x y : Run}
    (h : ((compare x.task y.task).then <| (compare x.place y.place).then <|
      (compare x.role y.role).then (compare x.entry y.entry)) = .eq) :
    x.task = y.task ∧ x.place = y.place ∧ x.role = y.role ∧ x.entry = y.entry := by
  simp only [Ordering.then_eq_eq] at h
  exact ⟨Std.LawfulEqOrd.eq_of_compare h.1, Std.LawfulEqOrd.eq_of_compare h.2.1,
    Std.LawfulEqOrd.eq_of_compare h.2.2.1, Std.LawfulEqOrd.eq_of_compare h.2.2.2⟩

theorem putRun_keeps_entries (runs : List Run) (run : Run) :
    ∀ x ∈ runs, ∃ y ∈ putRun runs run, y.role = x.role ∧ y.entry = x.entry := by
  intro x hx
  by_cases he : ((compare x.task run.task).then <| (compare x.place run.place).then <|
      (compare x.role run.role).then (compare x.entry run.entry)) = .eq
  · obtain ⟨-, -, h3, h4⟩ := runOrder_eq he
    exact ⟨run, mem_putRun_self runs run, h3.symm, h4.symm⟩
  · exact ⟨x, mem_put_of_mem hx he, rfl, rfl⟩

theorem i64_max_mono {a b c : Int64} (h : a ≤ c) : max a b ≤ max c b := by
  show (if a ≤ b then b else a) ≤ (if c ≤ b then b else c)
  rw [Int64.le_iff_toInt_le] at h
  split <;> split <;> simp_all [Int64.le_iff_toInt_le] <;> omega

/-- A change of the runs alone: each role's highest entry does not fall, and the open runs stand apart from the runs. -/
theorem core_runs {P : List (String × Int64)} {a b : State} (h : Core P a) (hS : Same a { b with runs := a.runs })
    (hmono : ∀ role, highestEntry a.runs role ≤ highestEntry b.runs role) (ha : RunsApart b) : Core P b := by
  obtain ⟨-, -, h6, h7, h8, -, h11⟩ := h.contract.parts
  have ht : b.tasks.map view = a.tasks.map view := hS.tasks
  have eo : b.owed = a.owed := hS.owed
  have er : b.openRuns = a.openRuns := hS.openRuns
  have ee : b.entries = a.entries := hS.entries
  refine ⟨contract0_tasks h.contract ht hS.known (hS.waiters ▸ h6) ?_ ?_ ha
      (noMergeWaits_sub h11 fun w hm => hS.waiters ▸ hm),
    noHolds_tasks ht hS.waiters hS.lingers hS.beneath hS.resting hS.children h.noHolds,
    ledger_same (b := b) ⟨hS.tasks, hS.owed, hS.openRuns, hS.generation, hS.prState, hS.prBase, hS.closeHeld,
      hS.attests, hS.waiters, hS.architect⟩ h.ledger,
    occupants_tasks ht hS.running h.occupants
      (fun _ _ _ _ hv _ hR => repairCanMoveAt_of (view_eq hv).1 (view_eq hv).2.1 (view_ciFix hv) hS.generation
        (fun _ hm => eo ▸ hm) (fun _ hm => er ▸ hm) hR)⟩
  · have := h7; unfold OwesApart at this ⊢
    rw [eo, er, show b.generation = a.generation from hS.generation]; exact this
  · refine ⟨fun r hr hp => ?_, fun o ho => ?_⟩
    · rw [er] at hr
      rw [ee]
      exact Int64.le_trans (h8.1 r hr hp) (i64_max_mono (hmono r.role))
    · rw [eo] at ho
      rw [ee]
      exact Int64.le_trans (h8.2 o ho) (i64_max_mono (hmono o.role))

/-- `putRun` keeps the invariant where each open run of the new run's task, role and entry above 0 stands at its place
in the generation (`RunsApart`). -/
theorem putRun_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (run : Run)
    (ha : ∀ r ∈ st.s.openRuns, r.task = run.task → r.role = run.role → r.entry = run.entry → 0 < r.entry →
      r.place = run.place ∧ r.generation = st.s.generation) :
    Keeps P { st with s.runs := putRun st.s.runs run } := by
  refine h.step (grows_of_eq rfl rfl) fun hi => Or.inr ?_
  have hc := (invAt_iff.mp hi).1
  have h9 := hc.contract.runsApart
  have hmono : ∀ role, highestEntry st.s.runs role ≤ highestEntry (putRun st.s.runs run) role :=
    highestEntry_mono (putRun_keeps_entries st.s.runs run)
  refine core_runs (b := { st.s with runs := putRun st.s.runs run }) hc (by same_rfl) hmono ?_
  intro r hr u hu h1 h2 h3 h4
  have hu' : u ∈ putRun st.s.runs run := hu
  unfold putRun at hu'
  rcases mem_put_cases hu' with hu | rfl
  · exact h9 r hr u hu h1 h2 h3 h4
  · exact ha r hr h1 h2 h3 h4

theorem grows_putRun (st : Stepping) (run : Run) : Grows st { st with s.runs := putRun st.s.runs run } :=
  grows_of_eq rfl rfl

/-! ## One task written -/

/-- A held start's validity reads, of the state, its generation, the owner's architect, the tasks' ids and the view of
the task of the wait's id. -/
theorem invalidAgentWait_at {a b : State} (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (hids : b.tasks.map (·.id) = a.tasks.map (·.id)) (w : AgentWaiter)
    (hv : view (b.tasks.getD (taskIndex a.tasks w.task).1 default) = view (a.tasks.getD (taskIndex a.tasks w.task).1 default)) :
    invalidAgentWait b w = invalidAgentWait a w := by
  have hi : taskIndex b.tasks w.task = taskIndex a.tasks w.task := C5Frames.taskIndex_ids hids w.task
  obtain ⟨-, hl, -, hat, hst, hw, hr, -⟩ := view_eq hv
  have hs : ∀ p, stepAt (b.tasks.getD (taskIndex a.tasks w.task).1 default) p =
      stepAt (a.tasks.getD (taskIndex a.tasks w.task).1 default) p := Rows.stepAt_congr hl
  unfold invalidAgentWait claimOf
  simp only [hi, hg, ho, hat, hst, hw, hr, hs]

theorem map_key_set {l : List Task} {i : Nat} {x : Task} (h : key3 x = key3 (l.getD i default)) :
    (l.set i x).map key3 = l.map key3 := by
  rw [List.map_set]
  conv => rhs; rw [← C5Frames.set_getD_self l i, List.map_set]
  rw [h]

theorem map_id_set' {l : List Task} {i : Nat} {x : Task} (h : x.id = (l.getD i default).id) :
    (l.set i x).map (·.id) = l.map (·.id) := C5Frames.map_id_set h.symm

/-- A task of `l` of another id than the one written at `i` stays in `l.set i x`, at its own index. -/
theorem mem_set_other {l : List Task} {i : Nat} {x t : Task} (ht : t ∈ l)
    (hne : t.id ≠ (l.getD i default).id) : t ∈ l.set i x := by
  obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.mp ht
  have hij : i ≠ j := by
    rintro rfl
    exact hne (by rw [getD_of_lt hj])
  exact List.mem_iff_getElem.mpr ⟨j, by simpa using hj, by simp [List.getElem_set, hij]⟩

/-- A write of the task at index `i` alone: its id, line and needs kept, no hold, an occupant of its id only where it
runs waiting for nothing or a join, and it carries what it must or its start is exempt in `Q` and it keeps its held
start; every other task keeps its exemption from `P` in `Q`. -/
theorem core_task {P Q : List (String × Int64)} {a b : State} (h : Core P a) {i : Nat} {u : Task}
    (hi : i < a.tasks.length) (ht : b.tasks = a.tasks.set i u) (hS : Same a { b with tasks := a.tasks })
    (hid : u.id = (a.tasks.getD i default).id) (hl : u.line = (a.tasks.getD i default).line)
    (hn : u.needs = (a.tasks.getD i default).needs)
    (hf : u.ciFix = (a.tasks.getD i default).ciFix)
    (hh : u.state ≠ TaskHeld ∧ u.state ≠ TaskHeldForChildren ∧ u.state ≠ TaskAwaitingChildren ∧
      u.agentHeldByChildren = false) (hal : Always u)
    (ho : ∀ o ∈ a.runningAgents, o.task = u.id → CIFix.runsAt u.ciFix o.place 0 = false →
      Idle u ∧ (stepAt u u.«at»).2 = true ∨ u.state = TaskRunning ∧ u.wait = WaitJoin)
    (hPQ : ∀ x ∈ P, x.1 ≠ u.id → x ∈ Q) (hc : (u.id, u.«at») ∈ Q ∧ Waits b u ∨ Carried b u) : Core Q b := by
  obtain ⟨-, -, h6, h7, h8, h9, h11⟩ := h.contract.parts
  have hN : (a.tasks.map (·.id)).Nodup := h.contract.nodup
  have hkey : b.tasks.map key3 = a.tasks.map key3 := by
    rw [ht]; exact map_key_set (by simp only [key3, hid, hl, hn])
  have hids : b.tasks.map (·.id) = a.tasks.map (·.id) := ids_of_key hkey
  have hNb : (b.tasks.map (·.id)).Nodup := hids ▸ hN
  have hub : u ∈ b.tasks := by rw [ht]; exact List.mem_set hi u
  have eg : b.generation = a.generation := hS.generation
  have ea : b.ownArchitect = a.ownArchitect := hS.architect
  have ew : b.agentWaiters = a.agentWaiters := hS.waiters
  -- a task of `b` is `u`, or a task of `a` of another id
  have hcases : ∀ v ∈ b.tasks, v = u ∨ v ∈ a.tasks ∧ v.id ≠ u.id := by
    intro v hv
    by_cases hvid : v.id = u.id
    · exact Or.inl (C5Frames.eq_of_ids_nodup hNb hv hub hvid)
    · rw [ht] at hv
      rcases List.mem_or_eq_of_mem_set hv with hv | rfl
      · exact Or.inr ⟨hv, hvid⟩
      · exact absurd rfl hvid
  -- a task of `a` of another id stands in `b` as it was, at its index
  have hstay : ∀ v ∈ a.tasks, v.id ≠ u.id → v ∈ b.tasks := fun v hv hne => by
    rw [ht]; exact mem_set_other hv (by rw [← hid]; exact hne)
  have hheld : ∀ v ∈ a.tasks, v.id ≠ u.id → ∀ w, w.task = v.id → invalidAgentWait b w = invalidAgentWait a w := by
    intro v hv hne w hw
    refine invalidAgentWait_at eg ea hids w ?_
    obtain ⟨j, hj, hjv⟩ := List.mem_iff_getElem.mp hv
    have htj : taskIndex a.tasks w.task = (j, true) := by
      rw [hw, ← hjv, ← getD_of_lt hj]; exact C5Frames.taskIndex_nodup hN hj
    rw [htj]
    have hij : i ≠ j := by
      rintro rfl
      exact hne (by rw [← hjv, ← getD_of_lt hj, hid])
    rw [ht]
    simp only [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij]
  refine ⟨contract0_key h.contract hkey hS.known (ew ▸ h6) ?_ ?_ ?_ (noMergeWaits_sub h11 fun w hm => ew ▸ hm),
    ?_, ?_, ?_⟩
  · have := h7; unfold OwesApart at this ⊢
    rw [show b.owed = a.owed from hS.owed, show b.openRuns = a.openRuns from hS.openRuns, eg]; exact this
  · have := h8; unfold EntriesBelow at this ⊢
    rw [show b.owed = a.owed from hS.owed, show b.openRuns = a.openRuns from hS.openRuns,
      show b.runs = a.runs from hS.runs, show b.entries = a.entries from hS.entries]; exact this
  · have := h9; unfold RunsApart at this ⊢
    rw [show b.openRuns = a.openRuns from hS.openRuns, show b.runs = a.runs from hS.runs, eg]; exact this
  · obtain ⟨n1, n2, n3, n4, n5, n6⟩ := h.noHolds
    refine ⟨hS.lingers ▸ n1, hS.beneath ▸ n2, hS.resting ▸ n3, hS.children ▸ n4, fun v hv => ?_, ew ▸ n6⟩
    rcases hcases v hv with rfl | ⟨hv, -⟩
    · exact hh
    · exact n5 v hv
  · have hwv : ∀ v ∈ a.tasks, v.id ≠ u.id → (∃ i, HeldStart a v i) → ∃ i, HeldStart b v i := by
      intro v hva hne hhs
      rw [heldStart_iff] at hhs ⊢
      obtain ⟨w, hw, h1', h2', h3', h4', h5', h6'⟩ := hhs
      exact ⟨w, ew ▸ hw, h1', h2', eg ▸ h3', h4', by rw [hheld v hva hne w h1']; exact h5', h6'⟩
    refine ledger_mk (fun v hv => ?_) (fun v hv _ => ?_) fun v hv hq => ?_
    · rcases hcases v hv with rfl | ⟨hva, -⟩
      · exact hal
      · exact Ledger.always h.ledger v hva
    · rcases hcases v hv with rfl | ⟨hva, hne⟩
      · rcases hc with hc | hc
        · exact hc.2
        · exact waits_of_carried hc
      · exact fun hr hwa => hwv v hva hne (Ledger.waits h.ledger v hva hr hwa)
    rcases hcases v hv with rfl | ⟨hva, hne⟩
    · rcases hc with hc | hc
      · exact absurd hc.1 hq
      · exact hc
    · have hp : (v.id, v.«at») ∉ P := fun hp => hq (hPQ _ hp hne)
      refine carried_of (Ledger.carried h.ledger v hva hp) rfl hS.attests hS.closeHeld ?_ ?_
      · intro _ hic
        exact idleCarried_of hic rfl hS.closeHeld
          (fun ho => Or.inl (startOwed_of ho rfl fun o hm _ _ => hS.owed ▸ hm))
          (fun hr => Or.inr (Or.inl (openRunAt_of hr rfl hS.openRuns hS.generation)))
      · exact fun _ _ hhs => hwv v hva hne hhs
  · obtain ⟨o1, o2⟩ := h.occupants
    refine ⟨hS.running ▸ o1, fun o hm => ?_⟩
    have hm' : o ∈ a.runningAgents := hS.running ▸ hm
    obtain ⟨t, htm, htid, hti⟩ := o2 o hm'
    have transport : ∀ {t v : Task}, v.id = t.id → v.line = t.line → v.ciFix = t.ciFix →
        RepairCanMoveAt a t o.place → RepairCanMoveAt b v o.place :=
      fun hi hl hf hR => repairCanMoveAt_of hi hl hf eg
        (fun _ hm => hS.owed ▸ hm) (fun _ hm => hS.openRuns ▸ hm) hR
    by_cases htu : t.id = u.id
    · have he := C5Frames.eq_of_ids_nodup hN htm (getD_mem hi) (htu.trans hid)
      have hfix : u.ciFix = t.ciFix := hf.trans (congrArg Task.ciFix he.symm)
      have hline : u.line = t.line := hl.trans (congrArg Task.line he.symm)
      refine ⟨u, hub, htu.symm.trans htid, ?_⟩
      rcases hti with ⟨-, hPrimary⟩ | hR
      · have hP : PrimaryOccupantUnique b o u := by
          unfold PrimaryOccupantUnique at hPrimary ⊢
          simpa only [hS.running, ← htu, hfix] using hPrimary
        exact Or.inl ⟨ho o hm' (htid.symm.trans htu) hP.1, hP⟩
      · exact Or.inr (transport htu.symm hline hfix hR)
    · refine ⟨t, hstay t htm htu, htid, ?_⟩
      rcases hti with ⟨hIdle, hPrimary⟩ | hR
      · exact Or.inl ⟨hIdle, by simpa only [PrimaryOccupantUnique, hS.running] using hPrimary⟩
      · exact Or.inr (transport rfl rfl rfl hR)

/-- A write of the task at index `i` (`putTask`) keeps the invariant, the new start of the task exempt in `Q` (the task
not waiting for its agent) or carried: its id, line and needs kept, no hold, an occupant of its id only where it runs
waiting for nothing or a join. The hypotheses that read the invariant take it. -/
theorem putTask_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) (u : Task) (hid : u.id = (st.s.tasks.getD i default).id)
    (hl : u.line = (st.s.tasks.getD i default).line) (hn : u.needs = (st.s.tasks.getD i default).needs)
    (hf : u.ciFix = (st.s.tasks.getD i default).ciFix)
    (hh : InvAt P st.s → u.state ≠ TaskHeld ∧ u.state ≠ TaskHeldForChildren ∧ u.state ≠ TaskAwaitingChildren ∧
      u.agentHeldByChildren = false) (hal : Always u)
    (ho : InvAt P st.s → ∀ o ∈ st.s.runningAgents, o.task = u.id →
      CIFix.runsAt u.ciFix o.place 0 = false →
      Idle u ∧ (stepAt u u.«at»).2 = true ∨ u.state = TaskRunning ∧ u.wait = WaitJoin)
    (hPQ : ∀ x ∈ P, x.1 ≠ u.id → x ∈ Q)
    (hc : (u.id, u.«at») ∈ Q ∧ u.wait ≠ WaitAgent ∨
      (InvAt P st.s → Carried { st.s with tasks := putTask st.s.tasks i u } u)) :
    Keeps Q { st with s.tasks := putTask st.s.tasks i u } := by
  refine h.step (grows_of_eq rfl rfl) fun hI => Or.inr ?_
  exact core_task (invAt_iff.mp hI).1 hi rfl (by same_rfl) hid hl hn hf (hh hI) hal (ho hI) hPQ
    (hc.imp (fun hc => ⟨hc.1, fun _ hw => absurd hw hc.2⟩) fun hc => hc hI)

theorem grows_putTask (st : Stepping) (i : Nat) (u : Task) :
    Grows st { st with s.tasks := putTask st.s.tasks i u } := grows_of_eq rfl rfl

/-- The state with the task at index `i` written. -/
theorem putTask_mem {l : List Task} {i : Nat} (hi : i < l.length) (u : Task) : u ∈ putTask l i u :=
  List.mem_set hi u

theorem getD_putTask_self {l : List Task} {i : Nat} (hi : i < l.length) (u : Task) :
    (putTask l i u).getD i default = u := by
  simp [putTask, List.getD_eq_getElem?_getD, hi]

/-- Where the state's tasks have distinct ids, the task written at `i` is the one `taskIndex` finds by its id. -/
theorem taskIndex_putTask {l : List Task} {i : Nat} (hN : (l.map (·.id)).Nodup) (hi : i < l.length) {u : Task}
    (hid : u.id = (l.getD i default).id) : taskIndex (putTask l i u) u.id = (i, true) := by
  have hN' : ((putTask l i u).map (·.id)).Nodup := by
    rw [putTask, map_id_set' hid]; exact hN
  have := C5Frames.taskIndex_nodup hN' (show i < (putTask l i u).length by simpa [putTask] using hi)
  rwa [getD_putTask_self hi] at this

/-! ## The wait for a verifying, and its end (LEGION's rule and ruling (a)) -/

/-- A task the verifying guard holds is no occupant's: it is neither idle nor waiting for its join. -/
theorem holdable_not_occupant {T : Task} (hh : holdable T = true) :
    ¬ (Idle T ∨ T.state = TaskRunning ∧ T.wait = WaitJoin) := by
  unfold holdable at hh
  simp only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at hh
  rintro (⟨hs, hw⟩ | ⟨hs, hw⟩)
  · rcases hh with hp | ⟨-, hw'⟩
    · rw [hs] at hp; exact absurd hp (by decide)
    · rw [hw] at hw'; exact absurd hw' (by decide)
  · rcases hh with hp | ⟨-, hw'⟩
    · rw [hs] at hp; exact absurd hp (by decide)
    · rw [hw] at hw'; exact absurd hw' (by decide)

/-- A write of the task at `i` that changes its wait alone keeps the invariant, where no occupant can name that task (it
is neither idle nor waiting for its join), the new wait is no wait for its agent, and the written task carries what it
must where the task did. -/
theorem waitWrite_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) (w : String)
    (hnot : InvAt P st.s → ¬ (Idle (st.s.tasks.getD i default) ∨
      (st.s.tasks.getD i default).state = TaskRunning ∧ (st.s.tasks.getD i default).wait = WaitJoin))
    (hw : w ≠ WaitAgent)
    (hc : InvAt P st.s → Carried st.s (st.s.tasks.getD i default) →
      Carried { st.s with tasks := putTask st.s.tasks i { st.s.tasks.getD i default with wait := w } }
        { st.s.tasks.getD i default with wait := w }) :
    Keeps P { st with s.tasks := putTask st.s.tasks i { st.s.tasks.getD i default with wait := w } } := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_putTask _ _ _))
  have hcore := (invAt_iff.mp hI).1
  have hTm : st.s.tasks.getD i default ∈ st.s.tasks := getD_mem hi
  refine putTask_keeps (Or.inr hI) hi _ rfl rfl rfl rfl
    (fun _ => ⟨(hcore.noHolds.2.2.2.2.1 _ hTm).1, (hcore.noHolds.2.2.2.2.1 _ hTm).2.1,
      (hcore.noHolds.2.2.2.2.1 _ hTm).2.2.1, (hcore.noHolds.2.2.2.2.1 _ hTm).2.2.2⟩)
    (fun hp => Ledger.always hcore.ledger (st.s.tasks.getD i default) hTm hp) (fun _ o hm he hPrimary => ?_)
    (fun x hx _ => hx) ?_
  · exfalso
    obtain ⟨t, htm, htid, hti⟩ := hcore.occupants.2 o hm
    have ht : t = st.s.tasks.getD i default :=
      C5Frames.eq_of_ids_nodup hcore.contract.nodup htm hTm (htid.trans he)
    subst ht
    rcases hti with ⟨h, _⟩ | hR
    · exact hnot hI (h.imp (fun h => h.1) id)
    · exact absurd hR.running (by rw [hPrimary]; decide)
  · by_cases hp : ((st.s.tasks.getD i default).id, (st.s.tasks.getD i default).«at») ∈ P
    · exact Or.inl ⟨hp, hw⟩
    · exact Or.inr fun _ => hc hI (Ledger.carried hcore.ledger _ hTm hp)

/-- The wait for a verifying keeps the invariant: it writes the wait of one task the guard holds (`Carried.held`). -/
theorem waitVerifying_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (ti : Nat) :
    Keeps P (waitVerifying st ti) := by
  rcases waitVerifying_cases st ti with e | ⟨hh, e⟩ <;> rw [e]
  · exact h
  · have hti : ti < st.s.tasks.length := by
      rcases Nat.lt_or_ge ti st.s.tasks.length with hn | hn
      · exact hn
      · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hn] at hh
        exact absurd hh (by decide)
    exact waitWrite_keeps h hti WaitVerifying (fun _ => holdable_not_occupant hh) (by decide)
      (fun _ hc => Carried.held hc hh rfl)

/-- The end of the waits for a verifying keeps the invariant: each writes the wait of one task that waited for a
verifying (`Carried.released`). -/
theorem releaseVerifying_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) :
    Keeps P (releaseVerifying st) := by
  unfold releaseVerifying
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  refine forIn_range_inv (Keeps P) h fun ti b hb => ?_
  dsimp only [Id.run, pure, bind]
  split
  · exact hb
  · rename_i hw
    have hV : (b.s.tasks.getD ti default).wait = WaitVerifying := by simpa using hw
    have hti : ti < b.s.tasks.length := by
      rcases Nat.lt_or_ge ti b.s.tasks.length with hn | hn
      · exact hn
      · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hn] at hV
        exact absurd hV (by decide)
    have hr : releasedTask (b.s.tasks.getD ti default) = { b.s.tasks.getD ti default with
        wait := if ((b.s.tasks.getD ti default).state == TaskPassed) = true then "" else WaitAttestation } := by
      simp only [releasedTask, hw, Bool.false_eq_true, ↓reduceIte]
    refine waitWrite_keeps hb hti _ (fun _ => ?_) (by split <;> decide) (fun _ hc => ?_)
    · rintro (⟨-, hw'⟩ | ⟨-, hw'⟩) <;> rw [hV] at hw' <;> exact absurd hw' (by decide)
    · rw [← hr]
      exact Carried.released hc hV rfl

/-! ## `rejoinAttester` -/

/-- The clear of the round a rejoin enters (`clearRejoinedRound`, LEGION 2026-12-19 11:30:16Z) writes the rows and the
linked pull requests alone, which no part of the invariant reads. -/
theorem fr_clearRejoinedRound (a : Stepping) (t : Task) (place : Int64) (step : LineStep) :
    Fr a (clearRejoinedRound a t place step) := by
  rw [clearRejoinedRound_eq]
  exact ⟨by same_rfl, grows_of_eq rfl rfl⟩

theorem clearRejoinedRound_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (t : Task)
    (place : Int64) (step : LineStep) : Keeps P (clearRejoinedRound st t place step) :=
  h.fr (fr_clearRejoinedRound st t place step)

theorem grows_clearRejoinedRound (st : Stepping) (t : Task) (place : Int64) (step : LineStep) :
    Grows st (clearRejoinedRound st t place step) := (fr_clearRejoinedRound st t place step).2

theorem grows_rejoinAttester (st : Stepping) (ti : Nat) (c : Bool) : Grows st (rejoinAttester st ti c) := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact Grows.refl _
  split
  · rcases waitVerifying_cases st ti with h | ⟨-, h⟩ <;> rw [h]
    · exact Grows.refl _
    · exact grows_putTask _ _ _
  · exact (grows_mootOwed _ _ _).trans (((grows_putTask _ _ _).trans
      (grows_clearRejoinedRound _ _ _ _)).trans (grows_emit _ _))

/-- `rejoinAttester` keeps the invariant: the rejoined task waits for its join at its first attesting step, its owed
starts withdrawn. -/
theorem rejoinAttester_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (ti : Nat) {c : Bool} :
    Keeps P (rejoinAttester st ti c) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_rejoinAttester st ti c))
  have hc := (invAt_iff.mp hI).1
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact Or.inr hI
  rename_i hok
  split
  · exact waitVerifying_keeps (Or.inr hI) ti
  simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at hok
  obtain ⟨himp, hok⟩ := hok
  generalize hT : st.s.tasks.getD ti default = T at himp hok ⊢
  have hti : ti < st.s.tasks.length := by
    rcases Nat.lt_or_ge ti st.s.tasks.length with hn | hn
    · exact hn
    · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hn] at hT
      subst hT
      exact absurd hok (by decide)
  have hTm : T ∈ st.s.tasks := hT ▸ getD_mem hti
  -- the task is exempt while its owed starts go
  have h1 : Keeps ((T.id, T.«at») :: P)
      (mootOwed st (fun o => o.task == T.id) Core.EntrySuperseded) := by
    refine mootOwed_keeps (Keeps.mono (Or.inr hI) fun x hx => List.mem_cons_of_mem _ hx) _ _ ?_
    intro o _ _ t ht hid _ _
    left
    rw [C5Frames.eq_of_ids_nodup hc.contract.nodup ht hTm (by simp_all)]
    exact List.mem_cons_self
  have hmt : (mootOwed st (fun o => o.task == T.id) Core.EntrySuperseded).s.tasks = st.s.tasks :=
    SettleFrame.mootOwed_tasks _ _ _
  refine emit_keeps (clearRejoinedRound_keeps
    (putTask_keeps h1 (by rw [hmt]; exact hti) _ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_)
    _ _ _) _
  · rw [hmt, hT]
  · rw [hmt, hT]
  · rw [hmt, hT]
  · rw [hmt, hT]
  · intro _
    obtain ⟨-, -, -, -, n5, -⟩ := hc.noHolds
    exact ⟨by dsimp only; decide, by dsimp only; decide, by dsimp only; decide, (n5 T hTm).2.2.2⟩
  · intro h; exact absurd h (by dsimp only; decide)
  · intro _ _ _ _
    exact Or.inr ⟨rfl, rfl⟩
  · intro x hx hne
    rcases List.mem_cons.mp hx with rfl | hx
    · exact absurd rfl hne
    · exact hx
  · right
    intro _
    refine ⟨Or.inl rfl, Or.inr (Or.inl ⟨rfl, Or.inr (Or.inl rfl)⟩), fun _ => Or.inl hok, fun h => ?_, fun h => ?_,
      fun h => ?_, fun h => ?_, fun h => ?_, fun _ h => ?_⟩
    · rcases h with h | h | h <;> exact absurd h (by dsimp only; decide)
    · exact absurd h (by dsimp only; decide)
    · rcases h with h | ⟨-, h⟩ <;> exact absurd h (by dsimp only; decide)
    · exact absurd h.2 (by dsimp only; decide)
    · exact absurd h.2 (by dsimp only; decide)
    · exact absurd h (by dsimp only; decide)

/-! ## Int64 facts the entries need -/

/-- A role's next entry `M + 1` is above every entry not above `M`, unless it wrapped below 0. -/
theorem succ_not_le {M x : Int64} (hx : 0 < x) (h1 : x ≤ M) (h2 : x = M + 1) : False := by
  subst h2
  rw [Int64.lt_iff_toInt_lt] at hx
  rw [Int64.le_iff_toInt_le] at h1
  rw [Int64.toInt_add] at hx h1
  simp only [Int64.toInt_zero, Int64.toInt_one] at hx h1
  have := Int64.toInt_le M
  have := Int64.le_toInt M
  have hmax : Int64.maxValue.toInt = 9223372036854775807 := by decide
  have hmin : Int64.minValue.toInt = -9223372036854775808 := by decide
  simp only [Int.bmod] at hx h1
  split at hx <;> split at h1 <;> omega

theorem i64_le_max_left (a b : Int64) : a ≤ max a b := by
  show a ≤ (if a ≤ b then b else a)
  split
  · assumption
  · exact Int64.le_refl _

theorem i64_not_le {x : Int64} (h : ¬ 0 < x) : x ≤ 0 := by
  rw [Int64.lt_iff_toInt_lt] at h
  rw [Int64.le_iff_toInt_le]
  simp only [Int64.toInt_zero] at h ⊢
  omega

/-- A run of a role holds an entry not above the role's highest, where it is above 0. -/
theorem entry_le_highest {runs : List Run} {x : Run} (hx : x ∈ runs) (role : String) (hr : x.role = role) :
    x.entry ≤ highestEntry runs role := (highestEntry_spec runs role).2.1 x hx hr

/-- The entry a run of `runs ++` gives is not above the role's highest of its list, with the entries. -/
theorem fresh_le {runs : List Run} {entries : List RoleEntry} {x : Run} (hx : x ∈ runs) :
    x.entry ≤ max (highestEntry runs x.role) (roleEntry entries x.role) :=
  Int64.le_trans (entry_le_highest hx x.role rfl) (i64_le_max_left _ _)

/-! ## The ledger's exemption, discharged -/

/-- Where the task `t` carries what it must, its exemption leaves the list: `Q` keeps the other tasks' exemptions. -/
theorem core_discharge {P Q : List (String × Int64)} {s : State} (h : Core P s) {t : Task} (ht : t ∈ s.tasks)
    (hc : Carried s t) (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) : Core Q s := by
  refine ⟨h.contract, h.noHolds, ledger_mk (Ledger.always h.ledger) (fun v hv _ => Ledger.waits h.ledger v hv)
    fun v hv hq => ?_, h.occupants⟩
  by_cases hid : v.id = t.id
  · rw [C5Frames.eq_of_ids_nodup h.contract.nodup hv ht hid]
    exact hc
  · exact Ledger.carried h.ledger v hv fun hp => hq (hPQ _ hp hid)

theorem Keeps.discharge {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {t : Task}
    (ht : t ∈ st.s.tasks) (hc : InvAt P st.s → Carried st.s t) (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) : Keeps Q st :=
  h.step (Grows.refl _) fun hi => Or.inr (core_discharge (invAt_iff.mp hi).1 ht (hc hi) hPQ)

/-! ## No hold under `NoHolds` -/

/-- Under `NoHolds`, `holdsStart` holds nothing: it at most clears the task's told retro holds. -/
theorem holdsStart_free (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) {reason : String}
    (hb : st.s.beneath = []) (hr : st.s.resting = []) (hc : st.s.openChildren = []) :
    holdsStart st t mb c n reason =
      (false, if ((heldBefore t).2 && t.retroHeldTold != []) = true then
        { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with retroHeldTold := [] } }
        else st) := by
  unfold holdsStart retroHoldOf childrenHold
  simp only [hb, hr, hc, List.length_nil, Nat.lt_irrefl, decide_false, Bool.false_and, Bool.false_eq_true,
    ↓reduceIte, Id.run_bind, Id.run_pure]
  cases h1 : (heldBefore t).2 <;> by_cases h2 : t.retroHeldTold = [] <;> simp [h1, h2]

theorem fr_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) {reason : String}
    (hb : st.s.beneath = []) (hr : st.s.resting = []) (hc : st.s.openChildren = [])
    (hv : view t = view (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    (holdsStart st t mb c n reason).1 = false ∧ Fr st (holdsStart st t mb c n reason).2 := by
  rw [holdsStart_free st t mb c n (reason := reason) hb hr hc]
  refine ⟨rfl, ?_⟩
  dsimp only
  split
  · exact fr_task st _ _ hv
  · exact Fr.refl _

/-! ## What a task carries, by the state it stands in -/

/-- A running task at a step that waits for nothing carries its idle history. -/
theorem carried_idle {s : State} {t : Task} (hrun : t.state = TaskRunning) (hw : t.wait = "")
    (hstep : (stepAt t t.«at»).2 = true)
    (hcl : phaseAt t = Merging → t.pullState = PullRequestMerged →
      t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true)
    (hic : IdleCarried s t) : Carried s t := by
  refine ⟨Or.inl hrun, Or.inl hw, fun _ => Or.inl hstep, fun h => ?_, fun h => ?_, fun h => ?_, fun _ => hcl,
    fun _ => hic,
    fun _ h => ?_⟩
  · rcases h with h | h | h
    · rw [hrun] at h; exact absurd h (by decide)
    · rw [hw] at h; exact absurd h (by decide)
    · rw [hw] at h; exact absurd h (by decide)
  · rw [hrun] at h; exact absurd h (by decide)
  · rcases h with h | ⟨-, h⟩ <;> (rw [hw] at h; exact absurd h (by decide))
  · rw [hw] at h; exact absurd h (by decide)

/-- A verifying or done task that waits for nothing carries what it must. -/
theorem carried_finished {s : State} {t : Task} (hst : t.state = TaskVerifying ∨ t.state = TaskDone)
    (hw : t.wait = "") : Carried s t := by
  have hr : t.state ≠ TaskRunning := by rcases hst with h | h <;> rw [h] <;> decide
  have hp : t.state ≠ TaskPassed := by rcases hst with h | h <;> rw [h] <;> decide
  refine ⟨Or.inr (Or.inr hst), Or.inl hw, fun h => absurd h hr, fun h => ?_, fun h => absurd h hp, fun h => ?_,
    fun h => absurd h.1 hr, fun h => absurd h.1 hr, fun h => absurd h hr⟩
  · rcases h with h | h | h
    · exact absurd h hp
    · rw [hw] at h; exact absurd h (by decide)
    · rw [hw] at h; exact absurd h (by decide)
  · rcases h with h | ⟨-, h⟩ <;> (rw [hw] at h; exact absurd h (by decide))

theorem always_of_ne {t : Task} (h : t.state ≠ TaskPassed) : Always t := fun hp => absurd hp h

/-! ## Entries -/

/-- The next entry of a role is above the entry of every open run of the role, where that is above 0. -/
theorem fresh_open {s : State} (hEB : EntriesBelow s) (role : String) :
    ∀ r ∈ s.openRuns, r.role = role → r.entry = max (highestEntry s.runs role) (roleEntry s.entries role) + 1 →
      0 < r.entry → False := by
  intro r hr hrole he hp
  have := hEB.1 r hr hp
  rw [hrole] at this
  exact succ_not_le hp this he

/-- A run put with its entry leaves that entry not above its role's highest. -/
theorem fresh_below (runs : List Run) (entries : List RoleEntry) (run : Run) (role : String) (hr : run.role = role) :
    run.entry ≤ max (highestEntry (putRun runs run) role) (roleEntry entries role) := by
  by_cases hp : 0 < run.entry
  · exact Int64.le_trans (entry_le_highest (mem_putRun_self runs run) role hr) (i64_le_max_left _ _)
  · exact Int64.le_trans (i64_not_le hp) (Int64.le_trans (highestEntry_spec _ role).1 (i64_le_max_left _ _))

/-! ## The state an entry leaves before its branch -/

/-- An entry withdraws the task's held starts (`ws`, where it does), writes rows, and withdraws the task's starts owed
at its place and role: the task is idle and exempt. -/
theorem core_entered {P : List (String × Int64)} {a : State} (h : Core P a) {t : Task} (ht : t ∈ a.tasks)
    (hw : t.wait = "") (hP : (t.id, t.«at») ∈ P) (step : LineStep) (ws : List AgentWaiter)
    (hws : ws = a.agentWaiters ∨ ws = a.agentWaiters.filter (·.task != t.id)) (rows : List Row) :
    Core P { a with agentWaiters := ws, rows := rows,
                    owed := a.owed.filter (fun o => !(o.task == t.id && o.place == t.«at» && o.role == step.role)) } := by
  have hN := h.contract.nodup
  have h1 : Core P { a with agentWaiters := ws } := by
    rcases hws with rfl | rfl
    · exact core_same (Same.refl a) h
    · refine core_waiters h (by same_rfl) (fun w hm => ?_) ?_
      · have hm' := (List.mem_filter.mp hm).1
        exact ⟨h.contract.episodes w hm', h.noHolds.2.2.2.2.2 w hm', h.contract.noMergeWaits w hm'⟩
      · intro u hu hrun hwa ⟨w, hm, hW⟩
        refine ⟨w, List.mem_filter.mpr ⟨hm, ?_⟩, hW⟩
        simp only [bne_iff_ne, ne_eq, decide_eq_true_eq]
        intro he
        have hut : u = t := C5Frames.eq_of_ids_nodup hN hu ht ((heldW_task hW).symm.trans he)
        rw [hut, hw] at hwa
        exact absurd hwa (by decide)
  have h2 : Core P { a with agentWaiters := ws, rows := rows } := core_same (by same_rfl) h1
  refine core_owed h2 (by same_rfl) (fun o ho => Or.inl (List.mem_filter.mp ho).1) ?_
  intro u _ _ hp ⟨o, ho, e1, e2⟩
  by_cases hm : (o.task == t.id && o.place == t.«at» && o.role == step.role) = true
  · simp only [Bool.and_eq_true, beq_iff_eq] at hm
    exact absurd (by rw [← e1, ← e2, hm.1.1, hm.1.2]; exact hP) hp
  · refine Or.inl ⟨o, List.mem_filter.mpr ⟨ho, ?_⟩, e1, e2⟩
    cases hc : (o.task == t.id && o.place == t.«at» && o.role == step.role)
    · rfl
    · exact absurd hc hm

/-- A role's next entry (`enterReady`). -/
def nextEntryOf (a : State) (role : String) : Int64 := max (highestEntry a.runs role) (roleEntry a.entries role) + 1

/-- The run an entry keeps for its start. -/
def readyRun (a : State) (t : Task) (step : LineStep) (claim : String) (mb : Bool) : Run :=
  { (default : Run) with
    task := t.id, place := t.«at», role := step.role, claim := claim, entry := nextEntryOf a step.role,
    movedBack := mb, given := true }

/-- The start an entry owes, of the effect `eff`. -/
def readyOwed (a : State) (t : Task) (step : LineStep) (claim : String) (eff : Int64) : Owed :=
  { effect := eff, claim := claim, task := t.id, place := t.«at», role := step.role, entry := nextEntryOf a step.role }

/-- The owe of an entry: its run put with the role's next entry, the linked decisions as given, the start owed, the
counter as given; the task, idle at its step with its start owed, leaves the exemption. -/
theorem core_readyOwe {P Q : List (String × Int64)} {a : State} (h : Core P a) {i : Nat} (hi : i < a.tasks.length)
    {t : Task} (ht : a.tasks.getD i default = t) (hrun : t.state = TaskRunning) (hw : t.wait = "")
    (hstep : (stepAt t t.«at»).2 = true) {step : LineStep} (hstp : step = (stepAt t t.«at»).1)
    (hcl : step.phase = Merging → t.pullState = PullRequestMerged →
      t.pullMergedIntoIssueBase = true ∨ a.closeHeld = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (claim : String) (mb : Bool) (linked : List PullRequest)
    (eff L : Int64) :
    Core Q { a with runs := putRun a.runs (readyRun a t step claim mb), linked := linked,
                    owed := a.owed ++ [readyOwed a t step claim eff], lastEffect := L } := by
  have htm : t ∈ a.tasks := ht ▸ getD_mem hi
  have hEB := h.contract.below
  have hRA := h.contract.runsApart
  have hmono := highestEntry_mono (putRun_keeps_entries a.runs (readyRun a t step claim mb))
  have h1 := core_runs (b := { a with runs := putRun a.runs (readyRun a t step claim mb) }) h (by same_rfl) hmono (by
    intro r hr u hu e1 e2 e3 e4
    have hu' : u ∈ putRun a.runs (readyRun a t step claim mb) := hu
    unfold putRun at hu'
    rcases mem_put_cases hu' with hu | rfl
    · exact hRA r hr u hu e1 e2 e3 e4
    · exact (fresh_open hEB step.role r hr e2 e3 e4).elim)
  have h2 := core_same (b := { a with runs := putRun a.runs (readyRun a t step claim mb), linked := linked })
    (by same_rfl) h1
  have h3 := core_owed (b := { a with
      runs := putRun a.runs (readyRun a t step claim mb), linked := linked,
      owed := a.owed ++ [readyOwed a t step claim eff] }) h2 (by same_rfl)
    (fun o ho => by
      rcases List.mem_append.mp ho with ho | ho
      · exact Or.inl ho
      · rw [List.mem_singleton] at ho
        subst ho
        refine Or.inr ⟨fresh_below a.runs a.entries (readyRun a t step claim mb) step.role rfl,
          fun r hr e1 e2 e3 e4 => ?_⟩
        exact (fresh_open hEB step.role r hr e2 e3 e4).elim)
    (fun u _ _ _ ⟨o, ho, e1, e2⟩ => Or.inl ⟨o, List.mem_append_left _ ho, e1, e2⟩)
  have h4 := core_same (b := { a with
      runs := putRun a.runs (readyRun a t step claim mb), linked := linked,
      owed := a.owed ++ [readyOwed a t step claim eff], lastEffect := L }) (by same_rfl) h3
  refine core_discharge h4 htm ?_ hPQ
  refine carried_idle hrun hw hstep (fun hm => ?_) (Or.inl ⟨_, List.mem_append_right _ (List.mem_singleton_self _),
    rfl, rfl⟩)
  rw [hstp] at hcl
  exact hcl hm

/-- The starts of the task at its place and role an entry withdraws. -/
abbrev entryMatch (t : Task) (step : LineStep) : Owed → Bool :=
  fun o => o.task == t.id && o.place == t.«at» && o.role == step.role

/-- The stepping an entry leaves before its branch (`enterReady_owe`, `enterReady_take`, ...): the held starts as `ws`,
the rows as `rows`, the effects `pre` and the counter `L0` first, then the withdrawal of the task's owed starts. -/
def entered (st : Stepping) (t : Task) (step : LineStep) (ws : List AgentWaiter) (rows : List Row)
    (pre : List Effect) (L0 : Int64) : Stepping :=
  { s := { st.s with agentWaiters := ws, rows := rows, owed := st.s.owed.filter (fun o => !entryMatch t step o),
                     lastEffect := lastAfter L0 (st.s.owed.filter (entryMatch t step)) },
    effects := pre ++ emitted (mootOf st.s.issue Core.EntrySuperseded) L0 (st.s.owed.filter (entryMatch t step)),
    «at» := st.«at» }

theorem grows_entered (st : Stepping) (t : Task) (step : LineStep) (ws : List AgentWaiter) (rows : List Row)
    (pre : List Effect) (L0 : Int64) (hL0 : Grows st { st with s.lastEffect := L0, effects := pre }) :
    Grows st (entered st t step ws rows pre L0) := by
  refine hL0.trans ⟨(emitted (mootOf st.s.issue Core.EntrySuperseded) L0
    (st.s.owed.filter (entryMatch t step))).map (·.id), by simp [entered], ?_⟩
  exact lastAfter_mem _ _ _

theorem keeps_entered {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) {t : Task}
    (ht : InvAt P st.s → t ∈ st.s.tasks) (hw : t.wait = "") (hP : (t.id, t.«at») ∈ P) (step : LineStep)
    (ws : List AgentWaiter) (hws : ws = st.s.agentWaiters ∨ ws = st.s.agentWaiters.filter (·.task != t.id))
    (rows : List Row) (pre : List Effect) (L0 : Int64)
    (hL0 : Grows st { st with s.lastEffect := L0, effects := pre }) :
    Keeps P (entered st t step ws rows pre L0) := by
  refine h.step (grows_entered st t step ws rows pre L0 hL0) fun hI => Or.inr ?_
  have h1 := core_entered (invAt_iff.mp hI).1 (ht hI) hw hP step ws hws rows
  exact core_same (by same_rfl) h1

/-- The withdrawals of `mootAgentTask`: its effects and counter. -/
theorem grows_withdrawals (st : Stepping) (task : String) :
    Grows st { st with
      s.lastEffect := st.s.lastEffect + Int64.ofNat
        (startWithdrawals st.s.issue st.s.generation task Core.EntrySuperseded st.s.lastEffect st.s.agentWaiters).length,
      effects := st.effects ++
        startWithdrawals st.s.issue st.s.generation task Core.EntrySuperseded st.s.lastEffect st.s.agentWaiters } := by
  have := grows_mootAgentTask st task Core.EntrySuperseded
  rw [mootAgentTask_spec] at this
  exact this

/-- The owe of an entry, after its withdrawals: its two effects, the counter the second's id. -/
theorem grows_owed (E : Stepping) (s : State) (kind : EffectKind) (o : Owe) (st' : Stepping)
    (he : st'.effects = E.effects ++ owedEffects s kind (E.s.lastEffect + 1) o)
    (hl : st'.s.lastEffect = E.s.lastEffect + 1 + 1) : Grows E st' :=
  ⟨[E.s.lastEffect + 1, E.s.lastEffect + 1 + 1], by simp [he, owedEffects], Or.inr (by simp [hl])⟩

/-- Where the entry's merge cannot be taken, the task's own pull request merged into the issue's base or the close
holds (`takesMergeAtMove s t`, the take rule). -/
theorem untaken {s : State} {t : Task} {step : LineStep}
    (hT : (step.phase == Merging && takesMergeAtMove s t) = false) :
    step.phase = Merging → t.pullState = PullRequestMerged →
      t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true := by
  intro hm hpm
  rw [hm] at hT
  unfold takesMergeAtMove onMainByOwnPullRequest at hT
  cases hb : t.pullMergedIntoIssueBase <;> cases hc : s.closeHeld <;> simp_all

/-- An entry's owe after its withdrawals (`enterReady_owe`'s and `enterReady_agent_owe`'s stepping before the
running agent is remembered): Keeps, the task's exemption gone. -/
theorem keeps_oweStep {P Q : List (String × Int64)} {E : Stepping} (h : Keeps P E) {i : Nat}
    (hi : i < E.s.tasks.length) {t : Task} (ht : E.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) {step : LineStep} (hstp : step = (stepAt t t.«at»).1)
    (hcl : step.phase = Merging → t.pullState = PullRequestMerged →
      t.pullMergedIntoIssueBase = true ∨ E.s.closeHeld = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (claim : String) (mb : Bool) (linked : List PullRequest) (s0 : State)
    (o : Owe) :
    Keeps Q { s := { E.s with
                runs := putRun E.s.runs (readyRun E.s t step claim mb), linked := linked,
                owed := E.s.owed ++ [readyOwed E.s t step claim (E.s.lastEffect + 1)],
                lastEffect := E.s.lastEffect + 1 + 1 },
              effects := E.effects ++ owedEffects s0 EffectOweTask (E.s.lastEffect + 1) o,
              «at» := E.«at» } :=
  h.step (grows_owed _ _ _ _ _ rfl rfl) fun hI =>
    Or.inr (core_readyOwe (invAt_iff.mp hI).1 hi ht hrun hw hstep hstp hcl hPQ claim mb linked _ _)

/-- An entry's take of the merge (`takeMerge_eq`): the task, at index `i`, verifying; its exemption gone. -/
theorem keeps_takeStep {P Q : List (String × Int64)} {E : Stepping} (h : Keeps P E) {i : Nat}
    (hi : i < E.s.tasks.length) {t : Task} (ht : E.s.tasks.getD i default = t) (hw : t.wait = "")
    (hocc : InvAt P E.s → ∀ o ∈ E.s.runningAgents, o.task = t.id → CIFix.runsAt t.ciFix o.place 0 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (b : Bool) :
    Keeps Q { E with s.mergerOwed := b,
                     s.tasks := putTask E.s.tasks (taskIndex E.s.tasks t.id).1 { t with state := TaskVerifying } } := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_of_eq rfl rfl))
  have hc := (invAt_iff.mp hI).1
  have hti : taskIndex E.s.tasks t.id = (i, true) := by
    rw [← ht]; exact C5Frames.taskIndex_nodup hc.contract.nodup hi
  rw [hti]
  have h1 : Keeps P { E with s.mergerOwed := b } := Keeps.fr (Or.inr hI) (fr_mergerOwed _ _)
  have htm : t ∈ E.s.tasks := ht ▸ getD_mem hi
  refine putTask_keeps h1 hi { t with state := TaskVerifying } (by rw [ht]) (by rw [ht]) (by rw [ht]) (by rw [ht])
    (fun _ => ⟨by dsimp only; decide, by dsimp only; decide, by dsimp only; decide,
      (hc.noHolds.2.2.2.2.1 t htm).2.2.2⟩)
    (always_of_ne (by dsimp only; decide)) (fun _ o hm he hf => by rw [hocc hI o hm he] at hf; contradiction) hPQ
    (Or.inr fun _ => carried_finished (Or.inl rfl) hw)

theorem grows_tellEnded (st : Stepping) (n : Notice) : Grows st (tellEnded st n) := (fr_tellEnded st n).2

theorem grows_mergerTasks (E : Stepping) (b : Bool) (ts : List Task) :
    Grows E { E with s.mergerOwed := b, s.tasks := ts } := grows_of_eq rfl rfl

/-- An owe written into a record update (`enterReady_owe`'s form): its two effects, the counter the second's id. -/
theorem grows_oweStep (E : Stepping) (runs : List Run) (linked : List PullRequest) (owed : List Owed) (s0 : State)
    (kind : EffectKind) (o : Owe) :
    Grows E { s := { E.s with runs := runs, linked := linked, owed := owed, lastEffect := E.s.lastEffect + 1 + 1 },
              effects := E.effects ++ owedEffects s0 kind (E.s.lastEffect + 1) o, «at» := E.«at» } :=
  grows_owed _ _ _ _ _ rfl rfl

/-- `enterReady` from an entry (`fromAgent` false, as `enter` calls it) only adds effects. -/
theorem grows_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (fresh : Bool := false) :
    Grows st (enterReady st t step claim mb c reason n false default fresh) := by
  have hE := grows_entered st t step (st.s.agentWaiters.filter (·.task != t.id))
    (if (enteredRow st.s t step).2 = true then putRow st.s.rows (enteredRow st.s t step).1 else st.s.rows) _ _
    (grows_withdrawals st t.id)
  cases hT : (step.phase == Merging && takesMergeAtMove st.s t)
  · cases hB : (step.phase == Merging && t.pullState == PullRequestMerged &&
        t.pullMergedIntoIssueBase)
    · rw [enterReady_owe st t step claim mb c reason n hT hB]
      dsimp only
      split
      · exact (((hE.trans (grows_oweStep _ _ _ _ _ _ _)).trans (grows_rememberRunningAgent _ t step claim)).trans
          (grows_tellEnded _ n)).trans (grows_emit _ _)
      · exact ((hE.trans (grows_oweStep _ _ _ _ _ _ _)).trans (grows_rememberRunningAgent _ t step claim)).trans
          (grows_tellEnded _ n)
    · rw [enterReady_mergedBase st t step claim mb c reason n hT hB]
      exact hE.trans (grows_tellEnded _ n)
  · rw [enterReady_take st t step claim mb c reason n hT, takeMerge_eq]
    exact ((hE.trans (grows_mergerTasks _ _ _)).trans (grows_tellEnded _ n)).trans (grows_emit _ _)

/-- The ordinary ready branch starts a primary only when its phase and claim occupy an agent. -/
def PrimaryEnabled (t : Task) (step : LineStep) (claim : String) : Prop :=
  t.id ≠ "" ∧ claim ≠ "" ∧ step.owner = false ∧ step.phase ≠ Merging

private theorem rememberPrimary_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st)
    (t : Task) (step : LineStep) (claim : String) (hkey : PrimaryAtKey st.s t) (ht : t ∈ st.s.tasks)
    (hIdle : Idle t) (hStep : (stepAt t t.«at»).2 = true)
    (hFree : PrimaryEnabled t step claim → CIFix.runsAt t.ciFix t.«at» 0 = false) :
    Keeps P (rememberRunningAgent st t step claim) := by
  by_cases hEnabled : PrimaryEnabled t step claim
  · exact rememberRunningAgent_keeps h t step claim hkey
      ⟨t, ht, rfl, Or.inl ⟨Or.inl ⟨hIdle, hStep⟩, hFree hEnabled⟩⟩
  · have hEq : rememberRunningAgent st t step claim = st := by
      unfold rememberRunningAgent
      split
      · rfl
      · rename_i hGuard
        exfalso
        simp only [Bool.or_eq_true, beq_iff_eq, Bool.not_eq_true', not_or] at hGuard
        exact hEnabled ⟨hGuard.1.1.1.2, hGuard.1.1.2, Bool.eq_false_iff.mpr hGuard.1.2, hGuard.2⟩
    rwa [hEq]

/-- `enterReady` from an entry (`fromAgent` false, as `enter` calls it) keeps the invariant: the entered task, idle at
its step and exempt, is owed its start, or takes the merge into verifying, or stands at a merge into another issue's
branch; its exemption leaves the list. Where the merge is taken, no occupant names the task. -/
theorem enterReady_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) {step : LineStep} (hstp : step = (stepAt t t.«at»).1)
    (hP : (t.id, t.«at») ∈ P)
    (hocc : step.phase = Merging → InvAt P st.s → ∀ o ∈ st.s.runningAgents, o.task = t.id →
      CIFix.runsAt t.ciFix o.place 0 = true)
    (hkey : PrimaryAtKey st.s t) (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (claim : String)
    (hFree : PrimaryEnabled t step claim → CIFix.runsAt t.ciFix t.«at» 0 = false)
    (mb : Bool) (c : Handoff) (reason : String) (n : Notice) (fresh : Bool := false) :
    Keeps Q (enterReady st t step claim mb c reason n false default fresh) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_enterReady st t step claim mb c reason n fresh))
  have h : Keeps P st := Or.inr hI
  have htm : t ∈ st.s.tasks := ht ▸ getD_mem hi
  have hE := keeps_entered h (fun _ => htm) hw hP step _ (Or.inr rfl)
    (if (enteredRow st.s t step).2 = true then putRow st.s.rows (enteredRow st.s t step).1 else st.s.rows) _ _
    (grows_withdrawals st t.id)
  cases hT : (step.phase == Merging && takesMergeAtMove st.s t)
  · cases hB : (step.phase == Merging && t.pullState == PullRequestMerged &&
        t.pullMergedIntoIssueBase)
    · rw [enterReady_owe st t step claim mb c reason n hT hB]
      dsimp only
      have hO := keeps_oweStep (Q := Q) hE hi ht hrun hw hstep hstp (untaken hT) hPQ claim mb
        (if (step.role == Reviewer) = true then withoutLinkedDecisions st.s.linked else st.s.linked) st.s
        { (default : Owe) with
          claim := claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
          entry := nextEntryOf st.s step.role, movedBack := mb, report := c, reason := reason, fresh := fresh }
      have hR := tellEnded_keeps (rememberPrimary_keeps hO t step claim hkey htm ⟨hrun, hw⟩ hstep hFree) n
      split
      · exact emit_keeps hR _
      · exact hR
    · rw [enterReady_mergedBase st t step claim mb c reason n hT hB]
      dsimp only
      refine tellEnded_keeps (hE.discharge htm (fun _ => ?_) hPQ) n
      simp only [Bool.and_eq_true, beq_iff_eq] at hB
      have hph : phaseAt t = Merging := by rw [phaseAt, ← hstp]; exact hB.1.1
      exact carried_idle hrun hw hstep (fun _ _ => Or.inl hB.2)
        (Or.inr (Or.inr (Or.inr (Or.inl ⟨hph, hB.1.2, hB.2⟩))))
  · rw [enterReady_take st t step claim mb c reason n hT, takeMerge_eq]
    dsimp only
    have hm : step.phase = Merging := by simp only [Bool.and_eq_true, beq_iff_eq] at hT; exact hT.1
    exact emit_keeps (tellEnded_keeps (keeps_takeStep hE hi ht hw (fun _ => hocc hm hI) hPQ _) n) _

/-! ## `enterReady` from a held start -/

/-- `enterReady` from a held start (`fromAgent`, as `agentAvailable` and `awaitAgent` call it, with the held start's
Fresh) only adds effects. -/
theorem grows_enterReady_agent (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (failed : FailedInput) {fresh : Bool} :
    Grows st (enterReady st t step claim mb c reason n true failed fresh) := by
  have hE := grows_entered st t step st.s.agentWaiters (agentRows st.s.rows t step) st.effects st.s.lastEffect
    (grows_of_eq rfl rfl)
  cases hT : (step.phase == Merging && takesMergeAtMove st.s t)
  · cases hB : (step.phase == Merging && t.pullState == PullRequestMerged &&
        t.pullMergedIntoIssueBase)
    · rw [enterReady_agent_owe st t step claim mb c reason n failed hT hB]
      dsimp only
      split
      · exact (((hE.trans (grows_oweStep _ _ _ _ _ _ _)).trans (grows_rememberRunningAgent _ t step claim)).trans
          (grows_tellEnded _ n)).trans (grows_emit _ _)
      · exact ((hE.trans (grows_oweStep _ _ _ _ _ _ _)).trans (grows_rememberRunningAgent _ t step claim)).trans
          (grows_tellEnded _ n)
    · rw [enterReady_agent_mergedBase st t step claim mb c reason n failed hT hB]
      exact hE.trans (grows_tellEnded _ n)
  · rw [enterReady_agent_take st t step claim mb c reason n failed hT, takeMerge_eq]
    exact ((hE.trans (grows_mergerTasks _ _ _)).trans (grows_tellEnded _ n)).trans (grows_emit _ _)

/-- `enterReady` from a held start (`fromAgent`: `agentAvailable`, `awaitAgent`, with the held start's Fresh) keeps
the invariant, as `enterReady_keeps`: the task, idle at its step and exempt, is owed its start, or takes the merge into
verifying, or stands at a merge into another issue's branch; its exemption leaves the list. Where the merge is taken,
no occupant names the task. -/
theorem enterReady_agent_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) {step : LineStep} (hstp : step = (stepAt t t.«at»).1)
    (hP : (t.id, t.«at») ∈ P)
    (hocc : step.phase = Merging → InvAt P st.s → ∀ o ∈ st.s.runningAgents, o.task = t.id →
      CIFix.runsAt t.ciFix o.place 0 = true)
    (hkey : PrimaryAtKey st.s t) (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (claim : String)
    (hFree : PrimaryEnabled t step claim → CIFix.runsAt t.ciFix t.«at» 0 = false)
    (mb : Bool) (c : Handoff) (reason : String) (n : Notice) (failed : FailedInput) {fresh : Bool} :
    Keeps Q (enterReady st t step claim mb c reason n true failed fresh) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_enterReady_agent st t step claim mb c reason n failed))
  have h : Keeps P st := Or.inr hI
  have htm : t ∈ st.s.tasks := ht ▸ getD_mem hi
  have hE := keeps_entered h (fun _ => htm) hw hP step st.s.agentWaiters (Or.inl rfl) (agentRows st.s.rows t step)
    st.effects st.s.lastEffect (grows_of_eq rfl rfl)
  cases hT : (step.phase == Merging && takesMergeAtMove st.s t)
  · cases hB : (step.phase == Merging && t.pullState == PullRequestMerged &&
        t.pullMergedIntoIssueBase)
    · rw [enterReady_agent_owe st t step claim mb c reason n failed hT hB]
      dsimp only
      have hO := keeps_oweStep (Q := Q) hE hi ht hrun hw hstep hstp (untaken hT) hPQ claim mb
        (if (step.role == Reviewer) = true then withoutLinkedDecisions st.s.linked else st.s.linked) st.s
        { (default : Owe) with
          claim := claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
          entry := nextEntryOf st.s step.role, movedBack := mb, report := c, reason := reason, failed := failed,
          fromAgentWait := true, fresh := fresh }
      have hR := tellEnded_keeps (rememberPrimary_keeps hO t step claim hkey htm ⟨hrun, hw⟩ hstep hFree) n
      split
      · exact emit_keeps hR _
      · exact hR
    · rw [enterReady_agent_mergedBase st t step claim mb c reason n failed hT hB]
      dsimp only
      refine tellEnded_keeps (hE.discharge htm (fun _ => ?_) hPQ) n
      simp only [Bool.and_eq_true, beq_iff_eq] at hB
      have hph : phaseAt t = Merging := by rw [phaseAt, ← hstp]; exact hB.1.1
      exact carried_idle hrun hw hstep (fun _ _ => Or.inl hB.2)
        (Or.inr (Or.inr (Or.inr (Or.inl ⟨hph, hB.1.2, hB.2⟩))))
  · rw [enterReady_agent_take st t step claim mb c reason n failed hT, takeMerge_eq]
    dsimp only
    have hm : step.phase = Merging := by simp only [Bool.and_eq_true, beq_iff_eq] at hT; exact hT.1
    exact emit_keeps (tellEnded_keeps (keeps_takeStep hE hi ht hw (fun _ => hocc hm hI) hPQ _) n) _

/-! ## `waitAgent` -/

/-- The withdrawals `waitAgent` makes first (`mootAgentTask`). -/
abbrev waitMs (st : Stepping) (t : Task) : List Effect :=
  startWithdrawals st.s.issue st.s.generation t.id Core.EntrySuperseded st.s.lastEffect st.s.agentWaiters

/-- The held start `waitAgent` puts (`waitAgent_agentWaiters`). -/
def newWait (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) : AgentWaiter :=
  { generation := st.s.generation, task := t.id, place := t.«at», role := step.role, claim := start.claim,
    agent := (agentOfStep step start.claim).planned, claimAgent := (agentOfStep step start.claim).claim,
    since := since, episode := st.s.lastEffect + Int64.ofNat (waitMs st t).length + 1, childrenHeld := false,
    start := { (default : Owe) with
      claim := start.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
      movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed,
      fresh := start.fresh } }

/-- The queue's order of held starts (`waitAgent`'s `put`). -/
abbrev waitCmp : AgentWaiter → AgentWaiter → Ordering :=
  fun a b => (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)

theorem waitCmp_ne {y w : AgentWaiter} (h : y.task ≠ w.task) : waitCmp y w ≠ .eq := by
  intro he
  simp only [waitCmp, Ordering.then_eq_eq] at he
  exact h (Std.LawfulEqOrd.eq_of_compare he.2.1)

theorem grows_two (E st' : Stepping) (x y : Effect) (he : st'.effects = E.effects ++ [x, y])
    (hl : st'.s.lastEffect = y.id) : Grows E st' :=
  ⟨[x.id, y.id], by simp [he], Or.inr (by simp [hl])⟩

theorem grows_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    Grows st (waitAgent st t step start since) := by
  rw [waitAgent_eq]
  exact (grows_withdrawals st t.id).trans (grows_two _ _ _ _ rfl rfl)

/-- `waitAgent` keeps the invariant: the task, running at its step and exempt, waits for its agent on the held start it
puts, whose episode is the `await_agent` effect's id (above 0 or the counter wrapped) and whose phase is its step's, no
merge (the core waits only where `agentBusyUnder` holds, which is false at a merge). Its other held starts go, and its
active repair occupants can stay. Its exemption leaves the list. -/
theorem waitAgent_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hstep : (stepAt t t.«at»).2 = true) {step : LineStep} (hstp : step = (stepAt t t.«at»).1) {start : Owe}
    (hclaim : start.claim = claimOf st.s t t.«at») (hw : t.wait ≠ WaitAgent)
    (hocc : InvAt P st.s → ∀ o ∈ st.s.runningAgents, o.task = t.id →
      CIFix.runsAt t.ciFix o.place 0 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (since : Core.Time) (hmer : step.phase ≠ Merging) :
    Keeps Q (waitAgent st t step start since) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_waitAgent st t step start since))
  have hc := (invAt_iff.mp hI).1
  have hN := hc.contract.nodup
  have htm : t ∈ st.s.tasks := ht ▸ getD_mem hi
  have hti : taskIndex st.s.tasks t.id = (i, true) := by rw [← ht]; exact C5Frames.taskIndex_nodup hN hi
  have hg := grows_waitAgent st t step start since
  rw [waitAgent_eq] at hg ⊢
  rw [waitAgent_agentWaiters] at hg ⊢
  dsimp only at hg ⊢
  rw [hti] at hg ⊢
  refine Keeps.step (Or.inr hI : Keeps P st) hg fun _ => ?_
  by_cases h0 : st.s.lastEffect + Int64.ofNat (waitMs st t).length + 1 = 0
  · left
    refine ⟨_, List.mem_append_right _ List.mem_cons_self, ?_⟩
    show st.s.lastEffect + Int64.ofNat (waitMs st t).length + 1 ≤ 0
    rw [h0]; exact Int64.le_refl _
  right
  -- the task's own held starts go: it does not wait for its agent
  have h1 : Core P { st.s with agentWaiters := st.s.agentWaiters.filter (·.task != t.id) } := by
    refine core_waiters hc (by same_rfl) (fun w hm => ?_) ?_
    · have hm' := (List.mem_filter.mp hm).1
      exact ⟨hc.contract.episodes w hm', hc.noHolds.2.2.2.2.2 w hm', hc.contract.noMergeWaits w hm'⟩
    · intro u hu _ hwa ⟨w, hm, hW⟩
      refine ⟨w, List.mem_filter.mpr ⟨hm, ?_⟩, hW⟩
      simp only [bne_iff_ne, ne_eq, decide_eq_true_eq]
      intro he
      have hut : u = t := C5Frames.eq_of_ids_nodup hN hu htm ((heldW_task hW).symm.trans he)
      exact hw (hut ▸ hwa)
  -- the new held start is put
  have h2 : Core P { st.s with
      agentWaiters := put (st.s.agentWaiters.filter (·.task != t.id)) (newWait st t step start since) waitCmp } := by
    refine core_waiters (b := { st.s with
      agentWaiters := put (st.s.agentWaiters.filter (·.task != t.id)) (newWait st t step start since) waitCmp })
      h1 (by same_rfl) (fun w hm => ?_) ?_
    · rcases mem_put_cases hm with hm | rfl
      · have hm' := (List.mem_filter.mp hm).1
        exact ⟨hc.contract.episodes w hm', hc.noHolds.2.2.2.2.2 w hm', hc.contract.noMergeWaits w hm'⟩
      · exact ⟨h0, rfl, hmer⟩
    · intro u _ _ _ ⟨w, hm, hW⟩
      refine ⟨w, mem_put_of_mem hm (waitCmp_ne ?_), hW⟩
      have := (List.mem_filter.mp hm).2
      simp only [bne_iff_ne, ne_eq, decide_eq_true_eq] at this
      exact this
  -- the task waits for its agent
  have hu : (putTask st.s.tasks i { t with wait := WaitAgent }).getD i default = { t with wait := WaitAgent } :=
    getD_putTask_self hi _
  have hti' : taskIndex (putTask st.s.tasks i { t with wait := WaitAgent }) t.id = (i, true) := by
    have := taskIndex_putTask hN hi (u := { t with wait := WaitAgent }) (by rw [ht])
    exact this
  have h3 := core_task (Q := Q) (b := { st.s with
      agentWaiters := put (st.s.agentWaiters.filter (·.task != t.id)) (newWait st t step start since) waitCmp,
      tasks := putTask st.s.tasks i { t with wait := WaitAgent } }) h2 hi rfl (by same_rfl)
    (u := { t with wait := WaitAgent }) (by rw [ht]) (by rw [ht]) (by rw [ht]) (by rw [ht])
    ⟨by rw [hrun]; decide, by rw [hrun]; decide, by rw [hrun]; decide, (hc.noHolds.2.2.2.2.1 t htm).2.2.2⟩
    (fun hp => absurd (hrun ▸ hp) (by decide)) (fun o hm he hn => absurd hn (by rw [hocc hI o hm he]; decide))
    (fun x hx hne => hPQ x hx hne) (Or.inr ?_)
  · exact core_same (by same_rfl) h3
  refine ⟨Or.inl hrun, Or.inr (Or.inl ⟨hrun, Or.inl rfl⟩), fun _ => Or.inl hstep, fun h => ?_, fun h => ?_,
    fun h => ?_, fun h => ?_, fun h => ?_, fun _ _ => ?_⟩
  · rcases h with h | h | h
    · rw [hrun] at h; exact absurd h (by decide)
    · exact absurd (show WaitAgent = WaitAttestation from h) (by decide)
    · exact absurd (show WaitAgent = WaitVerifying from h) (by decide)
  · rw [hrun] at h; exact absurd h (by decide)
  · rcases h with h | ⟨-, h⟩
    · exact absurd (show WaitAgent = WaitAttestation from h) (by decide)
    · exact absurd (show WaitAgent = WaitVerifying from h) (by decide)
  · exact absurd h.2 (by dsimp only; decide)
  · exact absurd h.2 (by dsimp only; decide)
  rw [heldStart_iff]
  refine ⟨newWait st t step start since, mem_put_self _ _ _, rfl, rfl, rfl, h0, ?_, rfl⟩
  unfold invalidAgentWait
  simp only [newWait, Id.run_pure, Id.run_bind]
  simp only [hti', hu]
  have hs : ∀ p, stepAt { t with wait := WaitAgent } p = stepAt t p := Rows.stepAt_congr rfl
  have key : ∀ s : State, s.ownArchitect = st.s.ownArchitect →
      claimOf s { t with wait := WaitAgent } t.«at» = start.claim := fun s hs' => by
    rw [hclaim]; unfold claimOf; rw [hs', hs]
  simp only [hs, key]
  all_goals simp [hrun, hstep, ← hstp]

/-! ## The axioms check -/

/-- info: 'Workflow.ProgressEntry.Keeps.invAt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Keeps.invAt
/-- info: 'Workflow.ProgressEntry.Keeps.step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Keeps.step
/-- info: 'Workflow.ProgressEntry.closeOwed_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeOwed_keeps
/-- info: 'Workflow.ProgressEntry.mootOwed_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mootOwed_keeps
/-- info: 'Workflow.ProgressEntry.owe_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owe_keeps
/-- info: 'Workflow.ProgressEntry.putTask_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms putTask_keeps
/-- info: 'Workflow.ProgressEntry.putRun_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms putRun_keeps
/--
info: 'Workflow.ProgressEntry.forgetRunningAgent_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms forgetRunningAgent_keeps
/--
info: 'Workflow.ProgressEntry.rememberRunningAgent_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rememberRunningAgent_keeps
/-- info: 'Workflow.ProgressEntry.mootAgentTask_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mootAgentTask_keeps
/-- info: 'Workflow.ProgressEntry.mootAgentWait_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mootAgentWait_keeps
/-- info: 'Workflow.ProgressEntry.removeAgentWait_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms removeAgentWait_keeps
/-- info: 'Workflow.ProgressEntry.rejoinAttester_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoinAttester_keeps
/-- info: 'Workflow.ProgressEntry.enterReady_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterReady_keeps
/--
info: 'Workflow.ProgressEntry.enterReady_agent_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms enterReady_agent_keeps
/-- info: 'Workflow.ProgressEntry.waitAgent_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitAgent_keeps

end Workflow.ProgressEntry
