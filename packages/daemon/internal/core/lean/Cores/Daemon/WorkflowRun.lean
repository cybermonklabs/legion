import Cores.Daemon.WorkflowProofs

/-!
# R9's `deadline_met` over runs of the routed step

`WorkflowDeadlineMet` states R9's `deadline_met` over runs of a routed step from an empty table:
an outage point that a step asked for, and whose point event the runner sends within its
allowance r, comes by the deadline the obligation was made with, and from that event on the
obligation has ended or is in an outage item. `workflow_deadline_met` proves it for `stepWorkflow`,
and `workflow_deadline_met_int64` reads the allowance over the integers for every ask whose outage
point plus r does not pass the largest `Int64`, as the table's `deadline_met_int64` does.
`WorkflowWitness.latest_delays_reach_outage_by_deadline` is a run at R10's largest delays,
`WorkflowWitness.past_allowance_breaks_deadline` a run past the allowance, and
`WorkflowWitness.wrapped_outage_ask_outside_bound` an ask past that bound.

`WorkflowDeadlineMet` reads the table and the effects of a run, not the workflow cores' states: a
route that keeps both and drops every state write meets it
(`Cores/Acceptance/Daemon/RouteStateForgotten.lean`, `deadline`). R8's state frame,
`workflow_state_frame` (`WorkflowFrame.lean`), carries the states, and refuses that route.
-/

namespace Daemon

open Core

/-- The routed state after each event of `evs` in turn, from `s`, under `R`. -/
def wfRunOf (R : RouteFn) (l : Limits) : WorkflowState → List WorkflowEvent → WorkflowState
  | s, [] => s
  | s, e :: es => wfRunOf R l (R l s e).1 es

/-- The routed state before event `k` of `evs`, from `s0`. -/
def wfStateAt (R : RouteFn) (l : Limits) (s0 : WorkflowState) (evs : List WorkflowEvent) (k : Nat) :
    WorkflowState :=
  wfRunOf R l s0 (evs.take k)

/-- The effects of event `i` of `evs`. -/
def wfEffectsAt (R : RouteFn) (l : Limits) (s0 : WorkflowState) (evs : List WorkflowEvent)
    (i : Nat) : List WorkflowEffect :=
  match evs[i]? with
  | some e => (R l (wfStateAt R l s0 evs i) e).2
  | none => []

/-- R9's `deadline_met` over runs of the routed step: "by its deadline, each obligation has a work
outcome, a turn that carries its notice, or its place in an outage item. It assumes only that the
runner keeps the runner allowance r for each event and its effects." Event `i` of a run asked for
the outage point of `ref` at time `a`, and the runner kept its allowance for it: event `j`, after
`i`, is the runner's point event of that outage point, at a runner time from `a` to `a + r`. Then
the obligation ended in the step that made it and is never in the table again, or that time is by
the deadline the entry was made with, and from event `j` on the entry has left the table or is in an
outage item, with its fixed fields.

Hypotheses: the runner allowance (`a ≤ ev.at_ ≤ a + r`), R9's one assumption, which the runner's
"Recovery and downtime" clause of R8 ("the runner gives the step a point event for each point that
passed while it was down") keeps while downtime is at most r; `past_allowance_breaks_deadline` is a
run past it. `s0.table = Table.empty`: a run starts from the empty table, as the table's statements
do (`TableSpec.lean:22-24`, `stateAt`), and Go's zero `Table` is empty (`workflow_test.go:56-57`,
`wfOpened`, test `TestStepWorkflow`); the issue states are any. The states a step writes are
`workflow_state_frame`'s, not this statement's. -/
def WorkflowDeadlineMet (R : RouteFn) : Prop :=
  ∀ l s0 evs i j a ev, s0.table = Table.empty →
    a ∈ wfEffectsAt R l s0 evs i → a.part = partTable → a.table.kind = "ask_point" →
    a.table.point = pointOutage → i < j → evs[j]? = some ev → ev.part = partTable →
    ev.table.kind = "point" → ev.table.ref = a.table.ref → ev.table.point = pointOutage →
    a.table.at_ ≤ ev.table.at_ → ev.table.at_ ≤ a.table.at_ + l.runner →
    (∀ k, i < k → find? a.table.ref (wfStateAt R l s0 evs k).table.entries = none) ∨
    ∃ x, find? a.table.ref (wfStateAt R l s0 evs (i + 1)).table.entries = some x ∧
      ev.table.at_ ≤ x.deadline ∧
      ∀ k, j < k → find? a.table.ref (wfStateAt R l s0 evs k).table.entries = none ∨
        ∃ x', find? a.table.ref (wfStateAt R l s0 evs k).table.entries = some x' ∧
          x'.fixed = x.fixed ∧ x'.outage ≠ 0

/-! ## Runs of the routed step -/

theorem wfRunOf_append_single (R : RouteFn) (l : Limits) (e : WorkflowEvent) :
    ∀ (xs : List WorkflowEvent) (s : WorkflowState),
      wfRunOf R l s (xs ++ [e]) = (R l (wfRunOf R l s xs) e).1
  | [], _ => rfl
  | _ :: xs, _ => wfRunOf_append_single R l e xs _

theorem wfStateAt_succ (R : RouteFn) (l : Limits) (s0 : WorkflowState) (evs : List WorkflowEvent)
    (k : Nat) (e : WorkflowEvent) (h : evs[k]? = some e) :
    wfStateAt R l s0 evs (k + 1) = (R l (wfStateAt R l s0 evs k) e).1 := by
  simp only [wfStateAt, List.take_add_one, h, Option.toList_some, wfRunOf_append_single]

theorem wfStateAt_none (R : RouteFn) (l : Limits) (s0 : WorkflowState) (evs : List WorkflowEvent)
    (k : Nat) (h : evs[k]? = none) : wfStateAt R l s0 evs (k + 1) = wfStateAt R l s0 evs k := by
  simp [wfStateAt, List.take_add_one, h]

theorem wf_inv (l : Limits) (s0 : WorkflowState) (h0 : s0.table = Table.empty)
    (evs : List WorkflowEvent) : ∀ k, Inv (wfStateAt stepWorkflow l s0 evs k).table
  | 0 => by
    show Inv s0.table
    rw [h0]
    exact inv_empty
  | k + 1 => by
    cases hk : evs[k]? with
    | none => rw [wfStateAt_none _ _ _ _ _ hk]; exact wf_inv l s0 h0 evs k
    | some e =>
      rw [wfStateAt_succ _ _ _ _ _ e hk]
      exact workflow_keeps_inv l _ e (wf_inv l s0 h0 evs k)

/-- An entry gone from the table stays gone across a routed step. -/
theorem route_gone (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (id : ID)
    (hg : Gone s.table id) : Gone (stepWorkflow l s e).1.table id := by
  obtain ⟨evs, hF, -⟩ := route_follows l s e
  have ht := hF.1
  simp only at ht
  rw [ht]
  exact run_gone l id evs _ hg

theorem wf_gone_from (l : Limits) (s0 : WorkflowState) (evs : List WorkflowEvent) (id : ID)
    (m : Nat) (hg : Gone (wfStateAt stepWorkflow l s0 evs m).table id) :
    ∀ n, Gone (wfStateAt stepWorkflow l s0 evs (m + n)).table id
  | 0 => hg
  | n + 1 => by
    rw [← Nat.add_assoc]
    cases hk : evs[m + n]? with
    | none => rw [wfStateAt_none _ _ _ _ _ hk]; exact wf_gone_from l s0 evs id m hg n
    | some e =>
      rw [wfStateAt_succ _ _ _ _ _ e hk]
      exact route_gone l _ e id (wf_gone_from l s0 evs id m hg n)

/-- From event `m` on, an entry with `x`'s fixed fields and a property `P` that routed steps keep
stays, or is gone. -/
theorem wf_track (l : Limits) (s0 : WorkflowState) (h0 : s0.table = Table.empty)
    (evs : List WorkflowEvent) (id : ID) (x : Entry) (m : Nat) (P : Entry → Prop)
    (hP : ∀ y y', y'.fixed = y.fixed → (y.outage ≠ 0 → y'.outage = y.outage) → P y → P y')
    (hstart : Gone (wfStateAt stepWorkflow l s0 evs m).table id ∨
      ∃ y, find? id (wfStateAt stepWorkflow l s0 evs m).table.entries = some y ∧
        y.fixed = x.fixed ∧ P y) :
    ∀ n, Gone (wfStateAt stepWorkflow l s0 evs (m + n)).table id ∨
      ∃ y, find? id (wfStateAt stepWorkflow l s0 evs (m + n)).table.entries = some y ∧
        y.fixed = x.fixed ∧ P y
  | 0 => hstart
  | n + 1 => by
    rw [← Nat.add_assoc]
    cases hk : evs[m + n]? with
    | none => rw [wfStateAt_none _ _ _ _ _ hk]; exact wf_track l s0 h0 evs id x m P hP hstart n
    | some e =>
      rw [wfStateAt_succ _ _ _ _ _ e hk]
      rcases wf_track l s0 h0 evs id x m P hP hstart n with hg | ⟨y, hy, hfix, hPy⟩
      · exact Or.inl (route_gone l _ e id hg)
      · rcases route_persist l _ e (wf_inv l s0 h0 evs (m + n)) id y hy with
          ⟨y', hy', hfix', hout⟩ | hg
        · exact Or.inr ⟨y', hy', hfix'.trans hfix, hP y y' hfix' hout hPy⟩
        · exact Or.inl hg

/-- A request of a routed step for an outage point names an entry the step leaves with that
outage point, r before its deadline, or one the step left gone. -/
theorem route_ask_outage (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table)
    (a : WorkflowEffect) (ha : a ∈ (stepWorkflow l s e).2) (hp : a.part = partTable)
    (hk : a.table.kind = "ask_point") (hpt : a.table.point = pointOutage) :
    Gone (stepWorkflow l s e).1.table a.table.ref ∨
    ∃ x, find? a.table.ref (stepWorkflow l s e).1.table.entries = some x ∧
      x.outagePoint = a.table.at_ ∧ x.outagePoint = x.deadline - l.runner := by
  obtain ⟨pre, post, hT, -, -, -⟩ := route_traced l s e
  rcases hT.2.2.1 a ha with h | h | ⟨-, k, ev, hk', ha'⟩
  · simp at h
  · rw [h] at hp; exact absurd hp.symm partTable_ne
  · have ht := hT.1
    simp only at ht
    rw [ht, runOf_split l s.table _ k ev hk']
    have hinvk : Inv (runOf stepTable l s.table
        ((pre ++ answerEvents l (answeredIssue e) (answerOwner s e) (answerAt e) (runOf stepTable l s.table pre)
          (answer s e) ++ post).take k)) := run_inv l _ _ hinv
    obtain ⟨x0, hx0, hpt0, hdl⟩ := ask_outage l _ ev a.table hinvk ha' hk hpt
    rcases run_keep l a.table.ref _ _ x0 (inv_step l _ ev hinvk) hx0 with
      ⟨x', hx', hfix, -⟩ | ⟨hg, -⟩
    · have h1 : x'.outagePoint = x0.outagePoint := congrArg (fun f => f.2.2.2.2.2.1) hfix
      have h2 : x'.deadline = x0.deadline := congrArg (fun f => f.2.2.2.2.2.2) hfix
      exact Or.inr ⟨x', hx', by rw [h1, hpt0], by rw [h1, h2, hdl]⟩
    · exact Or.inl hg

/-- The runner's outage point event, at or after an entry's outage point, leaves it in an outage
item with its fixed fields. -/
theorem route_outage_lands (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (y : Entry)
    (hp : e.part = partTable) (hk : e.table.kind = "point") (hpo : e.table.point = pointOutage)
    (hy : find? e.table.ref s.table.entries = some y) (hat : y.outagePoint ≤ e.table.at_) :
    ∃ y', find? e.table.ref (stepWorkflow l s e).1.table.entries = some y' ∧ y'.fixed = y.fixed ∧
      y'.outage ≠ 0 := by
  rw [(plain_route l s e hp hk (Or.inr (by rw [hpo]; decide))).1]
  exact outage_point_lands l s.table e.table y hk hpo hy hat

/-- R9's `deadline_met` for `stepWorkflow`, over the table and the effects of its runs. The workflow
cores' states the runs write are `workflow_state_frame`'s (`WorkflowFrame.lean`). -/
theorem workflow_deadline_met : WorkflowDeadlineMet stepWorkflow := by
  intro l s0 evs i j a ev h0 ha hp hk hpt hij hj hevp hevk hevref hevpt hlo hhi
  unfold wfEffectsAt at ha
  split at ha
  · rename_i ei hei
    rcases route_ask_outage l _ ei (wf_inv l s0 h0 evs i) a ha hp hk hpt with hg | ⟨x0, hx0, hpt0, hdl⟩
    · left
      intro k hk'
      rw [← wfStateAt_succ _ _ _ _ _ ei hei] at hg
      have := wf_gone_from l s0 evs a.table.ref (i + 1) hg (k - (i + 1))
      rw [show i + 1 + (k - (i + 1)) = k by omega] at this
      exact this.1
    · right
      rw [← wfStateAt_succ _ _ _ _ _ ei hei] at hx0
      refine ⟨x0, hx0, ?_, ?_⟩
      · rw [← Int64.sub_add_cancel x0.deadline l.runner, ← hdl, hpt0]
        exact hhi
      · have htoj := wf_track l s0 h0 evs a.table.ref x0 (i + 1) (fun _ => True)
          (fun _ _ _ _ _ => trivial) (Or.inr ⟨x0, hx0, rfl, trivial⟩) (j - (i + 1))
        rw [show i + 1 + (j - (i + 1)) = j by omega] at htoj
        have hj1 : Gone (wfStateAt stepWorkflow l s0 evs (j + 1)).table a.table.ref ∨
            ∃ y, find? a.table.ref (wfStateAt stepWorkflow l s0 evs (j + 1)).table.entries = some y ∧
              y.fixed = x0.fixed ∧ y.outage ≠ 0 := by
          rw [wfStateAt_succ _ _ _ _ _ ev hj]
          rcases htoj with hg | ⟨y, hy, hfix, -⟩
          · exact Or.inl (route_gone l _ ev a.table.ref hg)
          · have hat : y.outagePoint ≤ ev.table.at_ := by
              have hop : y.outagePoint = x0.outagePoint := congrArg (fun f => f.2.2.2.2.2.1) hfix
              rw [hop, hpt0]; exact hlo
            rw [← hevref] at hy ⊢
            obtain ⟨y', hy', hfix', hout⟩ := route_outage_lands l _ ev y hevp hevk hevpt hy hat
            exact Or.inr ⟨y', hy', hfix'.trans hfix, hout⟩
        intro k hk'
        have htok := wf_track l s0 h0 evs a.table.ref x0 (j + 1) (fun y => y.outage ≠ 0)
          (fun y y' _ hout hy => by show y'.outage ≠ 0; rw [hout hy]; exact hy) hj1 (k - (j + 1))
        rw [show j + 1 + (k - (j + 1)) = k by omega] at htok
        rcases htok with ⟨hn, -⟩ | ⟨y, hy, hfix, hout⟩
        · exact Or.inl hn
        · exact Or.inr ⟨y, hy, hfix, hout⟩
  · simp at ha

/-- `workflow_deadline_met`'s cover, the bound it names, as the table's `deadline_met_int64`
(`TableSpec.lean`, `DeadlineMetInt64`). `WorkflowDeadlineMet` reads the runner allowance in `Int64`,
as `a ≤ ev.at_ ≤ a + r`; for an ask whose outage point plus r passes the largest `Int64` that window
wraps and holds no time, and `WorkflowDeadlineMet` says nothing of that obligation (witness
`WorkflowWitness.wrapped_outage_ask_outside_bound`; `table.go:48-49`: "The proofs hold for every
value" of the limits). This is `WorkflowDeadlineMet` with the allowance read over the integers
(`Int64.toInt`), for every ask whose outage point plus r does not pass the largest `Int64`.

Hypotheses: `WorkflowDeadlineMet`'s, the runner allowance (R9's one assumption) and the empty start
table; and that bound, `a.table.at_.toInt + l.runner.toInt ≤ Int64.maxValue.toInt`. -/
def WorkflowDeadlineMetInt64 (R : RouteFn) : Prop :=
  ∀ l s0 evs i j a ev, s0.table = Table.empty →
    a ∈ wfEffectsAt R l s0 evs i → a.part = partTable → a.table.kind = "ask_point" →
    a.table.point = pointOutage → i < j → evs[j]? = some ev → ev.part = partTable →
    ev.table.kind = "point" → ev.table.ref = a.table.ref → ev.table.point = pointOutage →
    a.table.at_.toInt + l.runner.toInt ≤ Int64.maxValue.toInt →
    a.table.at_.toInt ≤ ev.table.at_.toInt → ev.table.at_.toInt ≤ a.table.at_.toInt + l.runner.toInt →
    (∀ k, i < k → find? a.table.ref (wfStateAt R l s0 evs k).table.entries = none) ∨
    ∃ x, find? a.table.ref (wfStateAt R l s0 evs (i + 1)).table.entries = some x ∧
      ev.table.at_ ≤ x.deadline ∧
      ∀ k, j < k → find? a.table.ref (wfStateAt R l s0 evs k).table.entries = none ∨
        ∃ x', find? a.table.ref (wfStateAt R l s0 evs k).table.entries = some x' ∧
          x'.fixed = x.fixed ∧ x'.outage ≠ 0

theorem workflow_deadline_met_int64 : WorkflowDeadlineMetInt64 stepWorkflow := by
  intro l s0 evs i j a ev h0 ha hp hk hpt hij hj hevp hevk hevref hevpt hb hlo hhi
  obtain ⟨h1, h2⟩ := allowance_int64 a.table.at_ l.runner ev.table.at_ hb hlo hhi
  exact workflow_deadline_met l s0 evs i j a ev h0 ha hp hk hpt hij hj hevp hevk hevref hevpt h1 h2

/-! ## The reads, joins and rounds the core asks -/

/-- R9's `deadline_met` for the reads, joins and rounds the workflow core asks. LEGION 2026-12-17
22:45Z, part (c): every open task has a next move after each full engine fact, and "Every wait has a
time limit. Each limit ends with the work starting or a named owner being told"
(dispatch://INFRA-9097/ask/340ee00a-87c0-448d-95bc-70a9244846ad); the round, LEGION 2026-12-17
23:07Z. Over a run of a routed step from the empty table: a read of a task's own head
(`read_attestations`), a join (`join`) or a round (`round`) that the answer at event `i` asks
(`askedOpen`), above the Highest of its kind and subject, where the table held no entry of them and
it is the only Open of them in the answer, has after event `i` an obligation that step made
(`MadeBy`: created at the core step's runner time, owed by the issue's owner, its work point the
deliver limit after it for a read or a join and the start limit for a round, with R7's deadline
and points), unless the same answer ends it. When the runner sends that obligation's outage point
event within its allowance r, at event `j` after `i`, that event comes by the deadline, and at every
later state the obligation is in an outage item with its fixed fields, or has left the table at an
end R7 permits (`EndedByCore`: its work outcome or a withdrawal) at a step after `i` that found it
there.

Hypotheses: as `WorkflowDeadlineMet`'s, the runner allowance (R9's one assumption) and the empty
start table. -/
def WorkflowReadJoinDeadlineMet (R : RouteFn) : Prop :=
  ∀ l s0 evs i e g o, s0.table = Table.empty → evs[i]? = some e →
    g ∈ answer (wfStateAt R l s0 evs i) e →
    askedOpen (answeredIssue e) (answerOwner (wfStateAt R l s0 evs i) e) g = some o →
    above (wfStateAt R l s0 evs i).table.highest (openID o) = true →
    holds (wfStateAt R l s0 evs i).table o.kind o.subject = false →
    (answer (wfStateAt R l s0 evs i) e).countP (opensOf (answeredIssue e) o.kind o.subject) = 1 →
    EndedByCore (wfStateAt R l s0 evs i) e (openID o) ∨
    ∃ x, find? (openID o) (wfStateAt R l s0 evs (i + 1)).table.entries = some x ∧
      MadeBy l (wfStateAt R l s0 evs i) e (openID o) x ∧
      ∀ j ev, i < j → evs[j]? = some ev → ev.part = partTable → ev.table.kind = "point" →
        ev.table.ref = openID o → ev.table.point = pointOutage →
        x.outagePoint ≤ ev.table.at_ → ev.table.at_ ≤ x.outagePoint + l.runner →
        ev.table.at_ ≤ x.deadline ∧
        ∀ k, j < k →
          (∃ x', find? (openID o) (wfStateAt R l s0 evs k).table.entries = some x' ∧
            x'.fixed = x.fixed ∧ x'.outage ≠ 0) ∨
          (find? (openID o) (wfStateAt R l s0 evs k).table.entries = none ∧
            ∃ m em, i < m ∧ m < k ∧ evs[m]? = some em ∧
              find? (openID o) (wfStateAt R l s0 evs m).table.entries ≠ none ∧
              EndedByCore (wfStateAt R l s0 evs m) em (openID o))

/-- At state `k` of a run, the entry of `id` is there with `x`'s fixed fields and `P`, or it is gone
for good, having left at an end R7 permits at a step from `b` that found it. -/
def TrackEnd (l : Limits) (s0 : WorkflowState) (evs : List WorkflowEvent) (id : ID) (x : Entry)
    (b k : Nat) (P : Entry → Prop) : Prop :=
  (∃ y, find? id (wfStateAt stepWorkflow l s0 evs k).table.entries = some y ∧ y.fixed = x.fixed ∧ P y) ∨
  (Gone (wfStateAt stepWorkflow l s0 evs k).table id ∧ ∃ m em, b ≤ m ∧ m < k ∧ evs[m]? = some em ∧
    find? id (wfStateAt stepWorkflow l s0 evs m).table.entries ≠ none ∧
    EndedByCore (wfStateAt stepWorkflow l s0 evs m) em id)

/-- `TrackEnd` holds on from event `m`, for a property `P` routed steps keep. -/
theorem wf_track_end (l : Limits) (s0 : WorkflowState) (h0 : s0.table = Table.empty)
    (evs : List WorkflowEvent) (id : ID) (x : Entry) (b m : Nat) (hbm : b ≤ m) (P : Entry → Prop)
    (hP : ∀ y y', y'.fixed = y.fixed → (y.outage ≠ 0 → y'.outage = y.outage) → P y → P y')
    (hstart : TrackEnd l s0 evs id x b m P) : ∀ n, TrackEnd l s0 evs id x b (m + n) P
  | 0 => hstart
  | n + 1 => by
    rw [← Nat.add_assoc]
    have ih := wf_track_end l s0 h0 evs id x b m hbm P hP hstart n
    cases hk : evs[m + n]? with
    | none =>
      have hs := wfStateAt_none stepWorkflow l s0 evs (m + n) hk
      rcases ih with ⟨y, hy, hfix, hPy⟩ | ⟨hg, m', em, hb, hlt, hem, hpres, hend⟩
      · exact Or.inl ⟨y, by rw [hs]; exact hy, hfix, hPy⟩
      · exact Or.inr ⟨by rw [hs]; exact hg, m', em, hb, by omega, hem, hpres, hend⟩
    | some e' =>
      have hs := wfStateAt_succ stepWorkflow l s0 evs (m + n) e' hk
      have hinv := wf_inv l s0 h0 evs (m + n)
      rcases ih with ⟨y, hy, hfix, hPy⟩ | ⟨hg, m', em, hb, hlt, hem, hpres, hend⟩
      · obtain ⟨hgone, hkeep⟩ := workflow_obligation_kept l _ e' hinv id y hy
        rcases hkeep with ⟨y', hy', hfix', hout⟩ | hendk
        · exact Or.inl ⟨y', by rw [hs]; exact hy', hfix'.trans hfix, hP y y' hfix' hout hPy⟩
        · exact Or.inr ⟨by rw [hs]; exact hgone hendk, m + n, e', by omega, by omega, hk,
            by rw [hy]; simp, hendk⟩
      · exact Or.inr ⟨by rw [hs]; exact route_gone l _ e' id hg, m', em, hb, by omega, hem, hpres, hend⟩

/-- R9's `deadline_met` for the reads, joins and rounds the workflow core asks, for `stepWorkflow`
(LEGION 2026-12-17 22:45Z, part (c); the round, 23:07Z): from `workflow_obligation_created` (the
route opens the obligation), `workflow_obligation_kept` (it leaves only at an end R7 permits) and the
outage point's step. -/
theorem workflow_read_join_deadline_met : WorkflowReadJoinDeadlineMet stepWorkflow := by
  intro l s0 evs i e g o h0 hei hg ho habove hheld hone
  have hinv := wf_inv l s0 h0 evs i
  have hro : routedOpen (answeredIssue e) (answerOwner (wfStateAt stepWorkflow l s0 evs i) e) g = some o := by
    simp [routedOpen, (askedOpen_effect ho).1, ho]
  rcases (workflow_obligation_created l _ e).2.2.2.1 hinv g hg o hro habove (Or.inr hheld) hone with
    ⟨x, hx, hmade⟩ | hend
  · right
    rw [← wfStateAt_succ _ _ _ _ _ e hei] at hx
    refine ⟨x, hx, hmade, fun j ev hij hj hevp hevk hevref hevpt hlo hhi => ⟨?_, fun k hjk => ?_⟩⟩
    · have hop : x.outagePoint = x.deadline - l.runner := hmade.2.2.2.2.2.2
      rw [hop, Int64.sub_add_cancel] at hhi
      exact hhi
    · have htoj := wf_track_end l s0 h0 evs (openID o) x (i + 1) (i + 1) (Nat.le_refl _) (fun _ => True)
        (fun _ _ _ _ _ => trivial) (Or.inl ⟨x, hx, rfl, trivial⟩) (j - (i + 1))
      rw [show i + 1 + (j - (i + 1)) = j by omega] at htoj
      have hj1 : TrackEnd l s0 evs (openID o) x (i + 1) (j + 1) (fun y => y.outage ≠ 0) := by
        have hs := wfStateAt_succ stepWorkflow l s0 evs j ev hj
        rcases htoj with ⟨y, hy, hfix, -⟩ | ⟨hg', m', em, hb, hlt, hem, hpres, hend'⟩
        · have hat : y.outagePoint ≤ ev.table.at_ := by
            have hyo : y.outagePoint = x.outagePoint := congrArg (fun f => f.2.2.2.2.2.1) hfix
            rw [hyo]; exact hlo
          rw [← hevref] at hy
          obtain ⟨y', hy', hfix', hout⟩ := route_outage_lands l _ ev y hevp hevk hevpt hy hat
          rw [hevref] at hy'
          exact Or.inl ⟨y', by rw [hs]; exact hy', hfix'.trans hfix, hout⟩
        · exact Or.inr ⟨by rw [hs]; exact route_gone l _ ev _ hg', m', em, hb, by omega, hem, hpres, hend'⟩
      have htok := wf_track_end l s0 h0 evs (openID o) x (i + 1) (j + 1) (by omega) (fun y => y.outage ≠ 0)
        (fun y y' _ hout hy => by show y'.outage ≠ 0; rw [hout hy]; exact hy) hj1 (k - (j + 1))
      rw [show j + 1 + (k - (j + 1)) = k by omega] at htok
      rcases htok with ⟨y, hy, hfix, hout⟩ | ⟨hg', m', em, hb, hlt, hem, hpres, hend'⟩
      · exact Or.inl ⟨y, hy, hfix, hout⟩
      · exact Or.inr ⟨hg'.1, m', em, by omega, hlt, hem, hpres, hend'⟩
  · exact Or.inl hend

/-- info: 'Daemon.workflow_read_join_deadline_met' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_read_join_deadline_met

/-! ## Witnesses -/

namespace WorkflowWitness

/-- The implementer's obligation the planner's pass opens. -/
def passedRef : ID := ((stepWorkflow defaultLimits opening passed).1.table.entries.headD default).id

/-- R10's largest delays under the default limits: the planner's pass at 200 opens the
implementer's obligation (work point 120200, controller point 2000200, outage point 3880200,
deadline 3890200), and the runner sends each point event r after its point. -/
def latestDelays : List WorkflowEvent :=
  [passed, workflowTableEvent (pointEvent 130200 passedRef pointWork),
   workflowTableEvent (pointEvent 2010200 passedRef pointController),
   workflowTableEvent (pointEvent 3890200 passedRef pointOutage)]

/-- At the largest delays the allowance permits, the obligation's owner is told, then its
controller, and it joins the outage item by its deadline. -/
theorem latest_delays_reach_outage_by_deadline :
    (List.range 4).map (fun i => ((wfEffectsAt stepWorkflow defaultLimits opening latestDelays i).filter
        (·.part == partTable)).map (·.table.kind)) =
      [["ask_point", "ask_point", "ask_point"], ["owner_notice"], ["controller_notice"],
       ["outage_join"]] ∧
    (find? passedRef (wfStateAt stepWorkflow defaultLimits opening latestDelays 4).table.entries).map
        (fun x => (x.deadline, x.ownerTold, x.controllerTold, decide (x.outage ≠ 0))) =
      some (3890200, true, true, true) ∧
    (3890200 : Time) ≤ 3880200 + defaultLimits.runner := by
  decide

/-- Past the allowance: the runner is down from before the outage point to past the deadline and
sends the outage point event r + 1 after the outage point, so up to that event, the deadline
included, the obligation is open in no outage item, and the event comes after the deadline. -/
def pastAllowance : List WorkflowEvent :=
  [passed, workflowTableEvent (pointEvent 3890201 passedRef pointOutage)]

theorem past_allowance_breaks_deadline :
    (find? passedRef (wfStateAt stepWorkflow defaultLimits opening pastAllowance 1).table.entries).map
        (fun x => (x.deadline, x.outage)) = some (3890200, 0) ∧
    (3880200 : Time) + defaultLimits.runner < 3890201 ∧ (3890200 : Time) < 3890201 := by
  decide

/-- The default limits with a deliver work limit near the largest `Int64`. -/
def nearMaxDeliver : Limits := { defaultLimits with workDeliver := 9223372036851010000 }

/-- Under `nearMaxDeliver`, the planner's pass asks for the implementer's outage point at a time
whose sum with r passes the largest `Int64`: in `Int64` that window wraps below the point and holds
no time, so `workflow_deadline_met` says nothing of this obligation, and the deadline the step
stores has wrapped below its creation time. -/
theorem wrapped_outage_ask_outside_bound :
    ∃ a ∈ wfEffectsAt stepWorkflow nearMaxDeliver opening [passed] 0,
      a.part = partTable ∧ a.table.kind = "ask_point" ∧ a.table.point = pointOutage ∧
      Int64.maxValue.toInt < a.table.at_.toInt + nearMaxDeliver.runner.toInt ∧
      a.table.at_ + nearMaxDeliver.runner < a.table.at_ ∧
      (wfStateAt stepWorkflow nearMaxDeliver opening [passed] 1).table.entries.map
        (fun x => decide (x.deadline < x.created)) = [true] := by
  decide

end WorkflowWitness

/-- info: 'Daemon.workflow_deadline_met' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_deadline_met
/-- info: 'Daemon.workflow_deadline_met_int64' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_deadline_met_int64
/--
info: 'Daemon.WorkflowWitness.wrapped_outage_ask_outside_bound' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms WorkflowWitness.wrapped_outage_ask_outside_bound
/--
info: 'Daemon.WorkflowWitness.latest_delays_reach_outage_by_deadline' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms WorkflowWitness.latest_delays_reach_outage_by_deadline
/--
info: 'Daemon.WorkflowWitness.past_allowance_breaks_deadline' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms WorkflowWitness.past_allowance_breaks_deadline

/-- info: 'Daemon.wfRunOf_append_single' does not depend on any axioms -/
#guard_msgs in #print axioms wfRunOf_append_single
/-- info: 'Daemon.wfStateAt_succ' depends on axioms: [propext] -/
#guard_msgs in #print axioms wfStateAt_succ
/-- info: 'Daemon.wfStateAt_none' depends on axioms: [propext] -/
#guard_msgs in #print axioms wfStateAt_none
/-- info: 'Daemon.wf_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wf_inv
/-- info: 'Daemon.route_gone' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_gone
/-- info: 'Daemon.wf_gone_from' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wf_gone_from
/-- info: 'Daemon.wf_track' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wf_track
/-- info: 'Daemon.route_ask_outage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_ask_outage
/-- info: 'Daemon.route_outage_lands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_outage_lands

end Daemon
