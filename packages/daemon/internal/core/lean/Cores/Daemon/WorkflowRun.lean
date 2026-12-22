import Cores.Daemon.WorkflowProofs

/-!
# R9's `deadline_met` over runs of the routed step

`WorkflowDeadlineMet` states R9's `deadline_met` over an issue's runs of a routed step from a table
with no entry, beside any outage rows the project's other issues leave between its events: an
outage point that a step asked for, and whose point event the runner sends within its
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

/-- `s` with its table's outage row `o`: the row the project's other issues left. -/
def WorkflowState.withOutage (s : WorkflowState) (o : OutageRow) : WorkflowState :=
  { s with table := { s.table with outage := o } }

/-- The routed state after each event of `evs` in turn, from `s`, under `R`, each applied beside
its outage row: an issue's run, which holds however the project's issues interleave. -/
def wfRunOf (R : RouteFn) (l : Limits) : WorkflowState → List (OutageRow × WorkflowEvent) → WorkflowState
  | s, [] => s
  | s, (o, e) :: es => wfRunOf R l (R l (s.withOutage o) e).1 es

/-- The routed state before event `k` of `evs`, from `s0`. -/
def wfStateAt (R : RouteFn) (l : Limits) (s0 : WorkflowState) (evs : List (OutageRow × WorkflowEvent))
    (k : Nat) : WorkflowState :=
  wfRunOf R l s0 (evs.take k)

/-- The effects of event `i` of `evs`. -/
def wfEffectsAt (R : RouteFn) (l : Limits) (s0 : WorkflowState) (evs : List (OutageRow × WorkflowEvent))
    (i : Nat) : List WorkflowEffect :=
  match evs[i]? with
  | some (o, e) => (R l ((wfStateAt R l s0 evs i).withOutage o) e).2
  | none => []

/-- R9's `deadline_met` over an issue's runs of the routed step: "by its deadline, each obligation
has a work outcome, a turn that carries its notice, or its place in an outage item. It assumes only
that the runner keeps the runner allowance r for each event and its effects." Event `i` of a run
asked for the outage point of `ref` at time `a`, and the runner kept its allowance for it: event
`j`, after `i`, is the runner's point event of that outage point, at a runner time from `a` to
`a + r`. Then the obligation ended in the step that made it and is never in the issue's table again,
or that time is by the deadline the entry was made with, and from event `j` on the entry has left
the table or is in an outage item, with its fixed fields; whatever outage rows the project's other
issues left between the issue's events.

Hypotheses: the runner allowance (`a ≤ ev.at_ ≤ a + r`), R9's one assumption, which the runner's
"Recovery and downtime" clause of R8 ("the runner gives the step a point event for each point that
passed while it was down") keeps while downtime is at most r; `past_allowance_breaks_deadline` is a
run past it. `s0.table` holds no entry, no Highest and a counter of 0, as `Table.empty` does: a run
from an issue's first table, Go's zero `Table` beside whatever outage row, as the table's statements
start (`TableSpec.lean`, `stateAt`); the issue states are any. An issue's table made by the
migration that split the project's table starts its counter at the project's `LastEffect`, which
this statement does not cover. The states a step writes are `workflow_state_frame`'s, not this
statement's. -/
def WorkflowDeadlineMet (R : RouteFn) : Prop :=
  ∀ l s0 evs i j a o ev, s0.table.issuePart = Table.empty.issuePart →
    a ∈ wfEffectsAt R l s0 evs i → a.part = partTable → a.table.kind = "ask_point" →
    a.table.point = pointOutage → i < j → evs[j]? = some (o, ev) → ev.part = partTable →
    ev.table.kind = "point" → ev.table.ref = a.table.ref → ev.table.point = pointOutage →
    a.table.at_ ≤ ev.table.at_ → ev.table.at_ ≤ a.table.at_ + l.runner →
    (∀ k, i < k → find? a.table.ref (wfStateAt R l s0 evs k).table.entries = none) ∨
    ∃ x, find? a.table.ref (wfStateAt R l s0 evs (i + 1)).table.entries = some x ∧
      ev.table.at_ ≤ x.deadline ∧
      ∀ k, j < k → find? a.table.ref (wfStateAt R l s0 evs k).table.entries = none ∨
        ∃ x', find? a.table.ref (wfStateAt R l s0 evs k).table.entries = some x' ∧
          x'.fixed = x.fixed ∧ x'.outage ≠ 0

/-! ## Runs of the routed step -/

/-- The issue's run in which each event is applied beside the outage row the step before it wrote:
the run of an issue that is alone in its project. -/
def wfThreaded (R : RouteFn) (l : Limits) : WorkflowState → List WorkflowEvent →
    List (OutageRow × WorkflowEvent)
  | _, [] => []
  | s, e :: es => (s.table.outage, e) :: wfThreaded R l (R l s e).1 es

theorem wfRunOf_append_single (R : RouteFn) (l : Limits) (o : OutageRow) (e : WorkflowEvent) :
    ∀ (xs : List (OutageRow × WorkflowEvent)) (s : WorkflowState),
      wfRunOf R l s (xs ++ [(o, e)]) = (R l ((wfRunOf R l s xs).withOutage o) e).1
  | [], _ => rfl
  | _ :: xs, _ => wfRunOf_append_single R l o e xs _

theorem wfStateAt_succ (R : RouteFn) (l : Limits) (s0 : WorkflowState)
    (evs : List (OutageRow × WorkflowEvent)) (k : Nat) (o : OutageRow) (e : WorkflowEvent)
    (h : evs[k]? = some (o, e)) :
    wfStateAt R l s0 evs (k + 1) = (R l ((wfStateAt R l s0 evs k).withOutage o) e).1 := by
  simp only [wfStateAt, List.take_add_one, h, Option.toList_some, wfRunOf_append_single]

theorem wfStateAt_none (R : RouteFn) (l : Limits) (s0 : WorkflowState)
    (evs : List (OutageRow × WorkflowEvent)) (k : Nat) (h : evs[k]? = none) :
    wfStateAt R l s0 evs (k + 1) = wfStateAt R l s0 evs k := by
  simp [wfStateAt, List.take_add_one, h]

/-- `Inv` reads no outage row. -/
theorem inv_withOutage {t : Table} (o : OutageRow) (h : Inv t) : Inv { t with outage := o } := h

/-- `Gone` reads no outage row. -/
theorem gone_withOutage {t : Table} {id : ID} (o : OutageRow) (h : Gone t id) :
    Gone { t with outage := o } id := h

/-- A table whose issue part is the empty table's has `Inv`. -/
theorem inv_of_issuePart {t : Table} (h0 : t.issuePart = Table.empty.issuePart) : Inv t := by
  have he : t.entries = [] := congrArg IssueTable.entries h0
  refine ⟨by rw [he]; exact List.nodup_nil, fun x hx => ?_⟩
  rw [he] at hx
  cases hx

theorem wf_inv (l : Limits) (s0 : WorkflowState) (h0 : s0.table.issuePart = Table.empty.issuePart)
    (evs : List (OutageRow × WorkflowEvent)) : ∀ k, Inv (wfStateAt stepWorkflow l s0 evs k).table
  | 0 => inv_of_issuePart h0
  | k + 1 => by
    cases hk : evs[k]? with
    | none => rw [wfStateAt_none _ _ _ _ _ hk]; exact wf_inv l s0 h0 evs k
    | some p =>
      obtain ⟨o, e⟩ := p
      rw [wfStateAt_succ _ _ _ _ _ o e hk]
      exact workflow_keeps_inv l _ e (inv_withOutage o (wf_inv l s0 h0 evs k))

/-- An entry gone from the table stays gone across a routed step. -/
theorem route_gone (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (id : ID)
    (hg : Gone s.table id) : Gone (stepWorkflow l s e).1.table id := by
  obtain ⟨evs, hF, -⟩ := route_follows l s e
  have ht := hF.1
  simp only at ht
  rw [ht]
  exact run_gone l id evs _ hg

theorem wf_gone_from (l : Limits) (s0 : WorkflowState) (evs : List (OutageRow × WorkflowEvent))
    (id : ID) (m : Nat) (hg : Gone (wfStateAt stepWorkflow l s0 evs m).table id) :
    ∀ n, Gone (wfStateAt stepWorkflow l s0 evs (m + n)).table id
  | 0 => hg
  | n + 1 => by
    rw [← Nat.add_assoc]
    cases hk : evs[m + n]? with
    | none => rw [wfStateAt_none _ _ _ _ _ hk]; exact wf_gone_from l s0 evs id m hg n
    | some p =>
      obtain ⟨o, e⟩ := p
      rw [wfStateAt_succ _ _ _ _ _ o e hk]
      exact route_gone l _ e id (gone_withOutage o (wf_gone_from l s0 evs id m hg n))

/-- From event `m` on, an entry with `x`'s fixed fields and a property `P` that routed steps keep
stays, or is gone. -/
theorem wf_track (l : Limits) (s0 : WorkflowState) (h0 : s0.table.issuePart = Table.empty.issuePart)
    (evs : List (OutageRow × WorkflowEvent)) (id : ID) (x : Entry) (m : Nat) (P : Entry → Prop)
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
    | some p =>
      obtain ⟨o, e⟩ := p
      rw [wfStateAt_succ _ _ _ _ _ o e hk]
      rcases wf_track l s0 h0 evs id x m P hP hstart n with hg | ⟨y, hy, hfix, hPy⟩
      · exact Or.inl (route_gone l ((wfStateAt stepWorkflow l s0 evs (m + n)).withOutage o) e id
          (gone_withOutage o hg))
      · rcases route_persist l ((wfStateAt stepWorkflow l s0 evs (m + n)).withOutage o) e
          (inv_withOutage o (wf_inv l s0 h0 evs (m + n))) id y hy with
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
    rw [ht, routeRun_split l s.table _ k ev hk']
    have hinvk : Inv (routeRun l s.table
        ((pre ++ (answer s e).filterMap (c5Event (answerAt e)) ++ post).take k)) := run_inv l _ _ hinv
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
  intro l s0 evs i j a o ev h0 ha hp hk hpt hij hj hevp hevk hevref hevpt hlo hhi
  unfold wfEffectsAt at ha
  split at ha
  · rename_i oi ei hei
    rcases route_ask_outage l ((wfStateAt stepWorkflow l s0 evs i).withOutage oi) ei
        (inv_withOutage oi (wf_inv l s0 h0 evs i)) a ha hp hk hpt with
      hg | ⟨x0, hx0, hpt0, hdl⟩
    · left
      intro k hk'
      rw [← wfStateAt_succ _ _ _ _ _ oi ei hei] at hg
      have := wf_gone_from l s0 evs a.table.ref (i + 1) hg (k - (i + 1))
      rw [show i + 1 + (k - (i + 1)) = k by omega] at this
      exact this.1
    · right
      rw [← wfStateAt_succ _ _ _ _ _ oi ei hei] at hx0
      refine ⟨x0, hx0, ?_, ?_⟩
      · rw [← Int64.sub_add_cancel x0.deadline l.runner, ← hdl, hpt0]
        exact hhi
      · have htoj := wf_track l s0 h0 evs a.table.ref x0 (i + 1) (fun _ => True)
          (fun _ _ _ _ _ => trivial) (Or.inr ⟨x0, hx0, rfl, trivial⟩) (j - (i + 1))
        rw [show i + 1 + (j - (i + 1)) = j by omega] at htoj
        have hj1 : Gone (wfStateAt stepWorkflow l s0 evs (j + 1)).table a.table.ref ∨
            ∃ y, find? a.table.ref (wfStateAt stepWorkflow l s0 evs (j + 1)).table.entries = some y ∧
              y.fixed = x0.fixed ∧ y.outage ≠ 0 := by
          rw [wfStateAt_succ _ _ _ _ _ o ev hj]
          rcases htoj with hg | ⟨y, hy, hfix, -⟩
          · exact Or.inl (route_gone l ((wfStateAt stepWorkflow l s0 evs j).withOutage o) ev
              a.table.ref (gone_withOutage o hg))
          · have hat : y.outagePoint ≤ ev.table.at_ := by
              have hop : y.outagePoint = x0.outagePoint := congrArg (fun f => f.2.2.2.2.2.1) hfix
              rw [hop, hpt0]; exact hlo
            rw [← hevref] at hy ⊢
            obtain ⟨y', hy', hfix', hout⟩ := route_outage_lands l
              ((wfStateAt stepWorkflow l s0 evs j).withOutage o) ev y hevp hevk hevpt hy hat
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
  ∀ l s0 evs i j a o ev, s0.table.issuePart = Table.empty.issuePart →
    a ∈ wfEffectsAt R l s0 evs i → a.part = partTable → a.table.kind = "ask_point" →
    a.table.point = pointOutage → i < j → evs[j]? = some (o, ev) → ev.part = partTable →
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
  intro l s0 evs i j a o ev h0 ha hp hk hpt hij hj hevp hevk hevref hevpt hb hlo hhi
  obtain ⟨h1, h2⟩ := allowance_int64 a.table.at_ l.runner ev.table.at_ hb hlo hhi
  exact workflow_deadline_met l s0 evs i j a o ev h0 ha hp hk hpt hij hj hevp hevk hevref hevpt h1 h2

/-! ## Witnesses -/

namespace WorkflowWitness

/-- The implementer's obligation the planner's pass opens. -/
def passedRef : ID := ((stepWorkflow defaultLimits opening passed).1.table.entries.headD default).id

/-- R10's largest delays under the default limits: the planner's pass at 200 opens the
implementer's obligation (work point 120200, alert point 2000200, outage point 2010200, deadline
2020200), and the runner sends each point event r after its point; each event beside the outage row
the step before it wrote. -/
def latestDelays : List (OutageRow × WorkflowEvent) :=
  wfThreaded stepWorkflow defaultLimits opening
    [passed, workflowTableEvent (pointEvent 130200 passedRef pointWork),
     workflowTableEvent (pointEvent 2010200 passedRef pointAlert),
     workflowTableEvent (pointEvent 2020200 passedRef pointOutage)]

/-- At the largest delays the allowance permits, the obligation's owner is told, then its issue is
alerted, and it joins the outage item by its deadline. -/
theorem latest_delays_reach_outage_by_deadline :
    (List.range 4).map (fun i => ((wfEffectsAt stepWorkflow defaultLimits opening latestDelays i).filter
        (·.part == partTable)).map (·.table.kind)) =
      [["ask_point", "ask_point", "ask_point"], ["owner_notice"], ["issue_alert"],
       ["outage_join"]] ∧
    (find? passedRef (wfStateAt stepWorkflow defaultLimits opening latestDelays 4).table.entries).map
        (fun x => (x.deadline, x.ownerTold, x.alerted, decide (x.outage ≠ 0))) =
      some (2020200, true, true, true) ∧
    (2020200 : Time) ≤ 2010200 + defaultLimits.runner := by
  decide

/-- Past the allowance: the runner is down from before the outage point to past the deadline and
sends the outage point event r + 1 after the outage point, so up to that event, the deadline
included, the obligation is open in no outage item, and the event comes after the deadline. -/
def pastAllowance : List (OutageRow × WorkflowEvent) :=
  wfThreaded stepWorkflow defaultLimits opening
    [passed, workflowTableEvent (pointEvent 2020201 passedRef pointOutage)]

theorem past_allowance_breaks_deadline :
    (find? passedRef (wfStateAt stepWorkflow defaultLimits opening pastAllowance 1).table.entries).map
        (fun x => (x.deadline, x.outage)) = some (2020200, 0) ∧
    (2010200 : Time) + defaultLimits.runner < 2020201 ∧ (2020200 : Time) < 2020201 := by
  decide

/-- The default limits with a deliver work limit near the largest `Int64`: its outage point plus r
passes the largest `Int64` by 4,393 ms, as it did before the budget lost 1,870,000 ms. -/
def nearMaxDeliver : Limits := { defaultLimits with workDeliver := 9223372036852880000 }

/-- Under `nearMaxDeliver`, the planner's pass asks for the implementer's outage point at a time
whose sum with r passes the largest `Int64`: in `Int64` that window wraps below the point and holds
no time, so `workflow_deadline_met` says nothing of this obligation, and the deadline the step
stores has wrapped below its creation time. -/
theorem wrapped_outage_ask_outside_bound :
    ∃ a ∈ wfEffectsAt stepWorkflow nearMaxDeliver opening [(OutageRow.empty, passed)] 0,
      a.part = partTable ∧ a.table.kind = "ask_point" ∧ a.table.point = pointOutage ∧
      Int64.maxValue.toInt < a.table.at_.toInt + nearMaxDeliver.runner.toInt ∧
      a.table.at_ + nearMaxDeliver.runner < a.table.at_ ∧
      (wfStateAt stepWorkflow nearMaxDeliver opening [(OutageRow.empty, passed)] 1).table.entries.map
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
/-- info: 'Daemon.inv_of_issuePart' does not depend on any axioms -/
#guard_msgs in #print axioms inv_of_issuePart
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
