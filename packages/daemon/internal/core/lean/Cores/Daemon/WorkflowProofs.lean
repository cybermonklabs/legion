import Cores.Daemon.Workflow
import Cores.Daemon.TableProofs
import Cores.Workflow.C5

/-!
# The workflow core's instance of the table's C5 theorems

The table's theorems (`Cores.Daemon.TableProofs`) hold for every table event. The routed step
(`stepWorkflow`) gives the table only the events C5 allows: the Open, Close and Moot the workflow core
emits, at the event's runner time; the runner's point events, carried notices and restarts; and an
owner check after the core's step at each work point. With the core's own part of C5
(`Cores.Workflow.C5`: each Open names its bound, each Moot a withdrawing event, a work point changes
nothing), each table theorem holds for the obligations the workflow core opens:

- `workflow_obligation_created`: the routed step never answers `refuse_open`; every Open the core
  emits reaches the table, which raises its Highest to it; every entry a step makes was opened at
  the runner time of the core's step, owed by its issue's owner, with its work point that time plus
  the deliver limit for a step, the notice limit for a notice and the start limit for a held start;
  and an Open above its Highest, the only Open of its kind and subject in the core's answer, makes
  its entry unless the same answer ends it.
- `workflow_obligation_kept`: an entry a Close or Moot of the core names is gone after the step, and
  is never made again; any other entry stays with its fixed fields, unless the step is a carried
  notice of it.
- `workflow_owner_told_at_check`: at a point event of an entry's work point the owner is told in
  the same step, after the core's step, unless the core's answer at that work point ends the entry;
  and the owner is told at no other event.
- `workflow_outage_item_holds`: the table's outage invariant holds across a routed step, and at a
  point event of an entry's outage point the entry joins the open outage item in the same step.
- `workflow_notice_kept`: an open workflow notice can leave only on matching `notice_carried` or
  a valid withdrawal. This core's Close and Moot effects both name step, never notice, obligations.
  A matching carried notice ends it without requiring a prior escalation notice.

The delivery core, publish results and listener confirmations are not events of this composition.
The delivery-to-table translation is unknown; `notice_carried` is the table event it would need.

Each statement is a `def` over a routed step function, so a planted fault refutes it:
`Faults/WorkflowStartBound.lean`, `Faults/WorkflowDropsOpen.lean`, `Faults/WorkflowMootPassed.lean`,
`Faults/WorkflowNoOwnerCheck.lean`, `Faults/WorkflowSkipsOutage.lean` and
`Faults/WorkflowNoticePublish.lean`. The statements that follow an entry through a step assume the
table's invariant `Inv` (each identity at most once, each episode at or below its Highest), which
holds from the empty table (`workflow_keeps_inv`).

The core's answer of a step (`answer`) is its answer to an event of the core, or to the work point
that a runner's point event reaches: the route gives the core that work point before the owner
check. LEGION's core answers the work point of a held start (it starts the task where the agent is
free: the start's `Close`, its `owe_task` and the step's `Open`), and a work point of any other kind
with nothing (`Workflow.work_point_closes_nothing`). An entry the core ends at its work point tells
no one.
-/

namespace Daemon

open Core

/-! ## The statements -/

abbrev RouteFn := Limits → WorkflowState → WorkflowEvent → WorkflowState × List WorkflowEffect

/-- The workflow core's answer to `e` in `s`: `Workflow.step` of the issue `e` names, where `e` is an
event of the workflow core and `s` holds that issue; nothing otherwise. -/
def coreAnswer (s : WorkflowState) (e : WorkflowEvent) : List Workflow.Effect :=
  if e.part = partWorkflow ∧ (issueIndex s.issues e.issue).2 = true then
    (Workflow.step (s.issues.getD (issueIndex s.issues e.issue).1 default) e.workflow).2
  else []

/-- Whether the runner's table event `e` reaches the work point of the entry it names in `t`: the
table then makes that entry due and answers `work_point`. -/
def reachesWork (t : Table) (e : TableEvent) : Bool :=
  e.kind == "point" && e.point == pointWork &&
    match find? e.ref t.entries with
    | some x => decide (x.workPoint ≤ e.at_) && !x.workDue
    | none => false

/-- The subject `workPoint` cuts: without `workflow:` for a notice. -/
def pointSubject (ref : ID) : String :=
  if ref.kind = Workflow.ObligationNotice then (ref.subject.dropPrefix ("workflow:" : String)).toString
  else ref.subject

/-- The key of the issue whose core the route gives the work point of `ref`: the text before the
first `/` of its subject, where the core opens that kind. -/
def pointIssue (ref : ID) : Option String :=
  if (ref.kind = Workflow.ObligationStep ∨ ref.kind = Workflow.ObligationNotice ∨ ref.kind = "start") ∧
      (cut (pointSubject ref)).2 = true then some (cut (pointSubject ref)).1
  else none

/-- The core's answer at the work point of `ref` at `at_`: `Workflow.step` of the issue `pointIssue`
names, where `s` holds it; nothing otherwise. -/
def pointAnswer (s : WorkflowState) (at_ : Time) (ref : ID) : List Workflow.Effect :=
  match pointIssue ref with
  | some issue =>
    if (issueIndex s.issues issue).2 = true then
      (Workflow.step (s.issues.getD (issueIndex s.issues issue).1 default)
        (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode)).2
    else []
  | none => []

/-- Whether the route of `e` steps the workflow core: an event of the core, or a runner's point
event that reaches an entry's work point. -/
def answers (s : WorkflowState) (e : WorkflowEvent) : Bool :=
  e.part == partWorkflow || (e.part == partTable && reachesWork s.table e.table)

/-- The workflow core's answer in the route of `e`: its answer to an event of the core, or to the
work point a runner's point event reaches. -/
def answer (s : WorkflowState) (e : WorkflowEvent) : List Workflow.Effect :=
  if e.part = partWorkflow then coreAnswer s e
  else if e.part = partTable ∧ reachesWork s.table e.table = true then
    pointAnswer s e.table.at_ e.table.ref
  else []

/-- The issue whose core answers in the route of `e`. -/
def answeredIssue (e : WorkflowEvent) : String :=
  if e.part = partWorkflow then e.issue else (pointIssue e.table.ref).getD ""

/-- The core's event in the route of `e`. -/
def answeredEvent (e : WorkflowEvent) : Workflow.Event :=
  if e.part = partWorkflow then e.workflow
  else Workflow.NewWorkPoint e.table.at_ e.table.ref.kind e.table.ref.subject e.table.ref.episode

/-- The runner time of the core's step in the route of `e`. -/
def answerAt (e : WorkflowEvent) : Time := (answeredEvent e).«at»

/-- The owner of the issue whose core answers in the route of `e`. -/
def answerOwner (s : WorkflowState) (e : WorkflowEvent) : String :=
  (s.issues.getD (issueIndex s.issues (answeredIssue e)).1 default).owner

/-- A Close or a Moot of the core's answer in the route of `e` names `id`. -/
def CoreEnds (s : WorkflowState) (e : WorkflowEvent) (id : ID) : Prop :=
  ∃ f ∈ answer s e, (f.kind = Workflow.EffectClose ∧ closeID f.close = id) ∨
    (f.kind = Workflow.EffectMoot ∧ mootID f.moot = id)

/-- An Open of `k` and `s`: the effects that set the table's Highest of that kind and subject. -/
def opensOf (k s : String) (g : Workflow.Effect) : Bool :=
  g.kind == Workflow.EffectOpen && g.open.kind == k && g.open.subject == s

/-- An entry's creation time, owner and work point, as the routed step makes it for the core's step
in the route of `e`: that step's runner time, its issue's owner, and that time plus the deliver
limit for a step, the notice limit for a notice and the start limit for a held start. -/
def MadeBy (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (id : ID) (x : Entry) : Prop :=
  answers s e = true ∧ x.created = answerAt e ∧ x.owner = answerOwner s e ∧
    (id.kind = Workflow.ObligationStep ∧ x.workPoint = answerAt e + l.workDeliver ∨
     id.kind = Workflow.ObligationNotice ∧ x.workPoint = answerAt e + l.workNotice ∨
     id.kind = "start" ∧ x.workPoint = answerAt e + l.workStart)

/-- The table's `obligation_created` for the obligations of the workflow core. The routed step never
answers `refuse_open`; every Open the core answers raises the Highest of its kind and subject to its
episode; every entry a step makes is `MadeBy` that step; and, from a table with `Inv`, an Open the
core answers above the Highest of its kind and subject, and the only Open of them in the answer,
makes its entry, unless a Close or Moot of the same answer ends it. -/
def WorkflowCreated (R : RouteFn) : Prop :=
  ∀ l s e,
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind ≠ "refuse_open") ∧
    (∀ f ∈ answer s e, f.kind = Workflow.EffectOpen →
      ∃ h, highestOf f.open.kind f.open.subject (R l s e).1.table.highest = some h ∧
        f.open.episode ≤ h) ∧
    (Inv s.table → ∀ id x, find? id (R l s e).1.table.entries = some x →
      find? id s.table.entries = none → MadeBy l s e id x) ∧
    (Inv s.table → ∀ f ∈ answer s e, f.kind = Workflow.EffectOpen →
      above s.table.highest (openID f.open) = true →
      (answer s e).countP (opensOf f.open.kind f.open.subject) = 1 →
      (∃ x, find? (openID f.open) (R l s e).1.table.entries = some x ∧ MadeBy l s e (openID f.open) x) ∨
        CoreEnds s e (openID f.open))

/-- The table's `obligation_kept` for the obligations of the workflow core. -/
def WorkflowKept (R : RouteFn) : Prop :=
  ∀ l s e, Inv s.table → ∀ id x, find? id s.table.entries = some x →
    (CoreEnds s e id → Gone (R l s e).1.table id) ∧
    ((∃ x', find? id (R l s e).1.table.entries = some x' ∧ x'.fixed = x.fixed) ∨ CoreEnds s e id ∨
      e.part = partTable ∧ e.table.kind = "notice_carried" ∧ e.table.ref = id)

/-- The table's `owner_told_at_check` for the routed step: the owner is told at the work point,
after the core's step, unless the core's answer there ends the entry; and at no other event. -/
def WorkflowOwnerTold (R : RouteFn) : Prop :=
  ∀ l s e,
    (∀ x, e.part = partTable → e.table.kind = "point" → e.table.point = pointWork →
      find? e.table.ref s.table.entries = some x → x.workPoint ≤ e.table.at_ → x.workDue = false →
      x.ownerTold = false →
      (∃ f ∈ (R l s e).2, f.part = partTable ∧ f.table.kind = "owner_notice" ∧
        f.table.ref = e.table.ref ∧ f.table.to = x.owner) ∨ CoreEnds s e e.table.ref) ∧
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind = "owner_notice" →
      e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointWork ∧
      e.table.ref = f.table.ref ∧
      ∃ x, find? f.table.ref s.table.entries = some x ∧ x.workPoint ≤ e.table.at_ ∧
        x.workDue = false ∧ f.table.to = x.owner)

/-- The table's `outage_item_holds` for the routed step. From a table whose entries in an outage item
are in the item open now, the routed step keeps it so; and at a point event of an entry's outage
point, at or after it, the entry is after the step in the open outage item, with its fixed fields. -/
def WorkflowOutageHolds (R : RouteFn) : Prop :=
  ∀ l s e, OutageInv s.table →
    OutageInv (R l s e).1.table ∧
    (∀ x, e.part = partTable → e.table.kind = "point" → e.table.point = pointOutage →
      find? e.table.ref s.table.entries = some x → x.outagePoint ≤ e.table.at_ →
      ∃ x', find? e.table.ref (R l s e).1.table.entries = some x' ∧ x'.fixed = x.fixed ∧
        x'.outage ≠ 0 ∧ x'.outage = (R l s e).1.table.outage)

/-- A workflow notice remains open unless the runner supplies a matching carried-notice event, or
the workflow core withdraws that identity for a valid reason. `notice_carried` is the table event
intended to receive delivery's carried-notice result; this composition has no delivery core or
events for a publish result or listener confirmation, so the statement cannot identify those results
or prove a translation from them. -/
def WorkflowNoticeKept (R : RouteFn) : Prop :=
  ∀ l s e id x, Inv s.table → id.kind = Workflow.ObligationNotice →
    find? id s.table.entries = some x →
    (∃ x', find? id (R l s e).1.table.entries = some x' ∧ x'.fixed = x.fixed) ∨
    (e.part = partTable ∧ e.table.kind = "notice_carried" ∧ e.table.ref = id) ∨
    (∃ f ∈ answer s e, f.kind = Workflow.EffectMoot ∧ mootID f.moot = id ∧
      withdrawing f.moot.by_ = true)

/-- A matching carried event ends a held notice without requiring an escalation notice first. -/
def WorkflowNoticeCarried (R : RouteFn) : Prop :=
  ∀ l s at_ id x, id.kind = Workflow.ObligationNotice → find? id s.table.entries = some x →
    find? id (R l s (workflowTableEvent (noticeCarriedEvent at_ id))).1.table.entries = none

/-! ## The workflow core's effects -/

theorem expects_shape {si : Workflow.State} {f : Workflow.Effect} {o : Core.Open}
    (h : Workflow.expects si f = some o) :
    o.until = 0 ∧ o.owner = si.owner ∧
      (o.kind = Workflow.ObligationStep ∧ o.workLimit = DeliverBound ∨
       o.kind = Workflow.ObligationNotice ∧ o.workLimit = NoticeBound ∨
       o.kind = "start" ∧ o.workLimit = StartBound) := by
  unfold Workflow.expects at h
  split at h
  · cases h; exact ⟨rfl, rfl, Or.inl ⟨rfl, rfl⟩⟩
  · split at h
    · cases h; exact ⟨rfl, rfl, Or.inr (Or.inr ⟨rfl, rfl⟩)⟩
    · split at h
      · cases h; exact ⟨rfl, rfl, Or.inr (Or.inl ⟨rfl, rfl⟩)⟩
      · cases h

/-- Each Open the workflow core emits names its bound: deliver for a step, notice for a notice,
start for a held start. -/
theorem core_open {si : Workflow.State} {ev : Workflow.Event} {f : Workflow.Effect}
    (hf : f ∈ (Workflow.step si ev).2) (hk : f.kind = Workflow.EffectOpen) :
    f.open.until = 0 ∧ f.open.owner = si.owner ∧
      (f.open.kind = Workflow.ObligationStep ∧ f.open.workLimit = DeliverBound ∨
       f.open.kind = Workflow.ObligationNotice ∧ f.open.workLimit = NoticeBound ∨
       f.open.kind = "start" ∧ f.open.workLimit = StartBound) := by
  obtain ⟨i, hi, rfl⟩ := List.mem_iff_getElem.mp hf
  obtain ⟨j, hj, o, -, hexp, ho⟩ := (Workflow.open_once si ev).2.1 i hi hk
  rw [ho]
  exact expects_shape hexp

theorem core_close_valid {si : Workflow.State} {ev : Workflow.Event} {f : Workflow.Effect}
    (hf : f ∈ (Workflow.step si ev).2) (hk : f.kind = Workflow.EffectClose) :
    validOutcome f.close.kind f.close.outcome = true := by
  rcases Workflow.close_only_at_outcome si ev f hf hk with ⟨o, _, hc, hout⟩ | ⟨hkind, hout, -⟩
  · have hkind : f.close.kind = Workflow.ObligationStep := by rw [hc]
    rcases hout with ⟨ho, _⟩ | ⟨ho, _⟩ <;>
      simp [hkind, ho, validOutcome, Workflow.ObligationStep, Delivered, Advanced]
  · simp [hkind, hout, validOutcome, Started]

/-- Each Moot the workflow core emits names a withdrawing event: a step's by task stopped, entry superseded or
run end, a held start's by a start withdrawal word. -/
theorem core_moot {si : Workflow.State} {ev : Workflow.Event} {f : Workflow.Effect}
    (hf : f ∈ (Workflow.step si ev).2) (hk : f.kind = Workflow.EffectMoot) :
    withdrawing f.moot.by_ = true := by
  obtain ⟨hstep, hstart⟩ := Workflow.workflow_moot_reason si ev f hf hk
  rcases Workflow.workflow_moot_kind si ev f hf hk with hkind | hkind
  · rcases hstep hkind with hb | hb | hb <;> rw [hb] <;> decide
  · rcases hstart hkind with hb | hb | hb | hb | hb | hb | hb <;> rw [hb] <;> decide

theorem work_deliver (l : Limits) : l.work DeliverBound = (l.workDeliver, true) := by
  simp [Limits.work, DeliverBound, StartBound]

theorem work_notice (l : Limits) : l.work NoticeBound = (l.workNotice, true) := by
  simp [Limits.work, NoticeBound, DeliverBound, StartBound]

theorem work_start (l : Limits) : l.work StartBound = (l.workStart, true) := by
  simp [Limits.work]

theorem core_open_valid (l : Limits) {si : Workflow.State} {ev : Workflow.Event} {f : Workflow.Effect}
    (hf : f ∈ (Workflow.step si ev).2) (hk : f.kind = Workflow.EffectOpen) : OpenValid l f.open := by
  obtain ⟨-, -, hb⟩ := core_open hf hk
  rintro ⟨-, hn⟩
  rcases hb with ⟨-, hb⟩ | ⟨-, hb⟩ | ⟨-, hb⟩
  · rw [hb, work_deliver] at hn; cases hn
  · rw [hb, work_notice] at hn; cases hn
  · rw [hb, work_start] at hn; cases hn

/-! ## Runs of the table -/

theorem runOf_append (l : Limits) : ∀ (a b : List TableEvent) (t : Table),
    runOf stepTable l t (a ++ b) = runOf stepTable l (runOf stepTable l t a) b
  | [], _, _ => rfl
  | _ :: es, b, _ => runOf_append l es b _

theorem run_inv (l : Limits) : ∀ (evs : List TableEvent) (t : Table), Inv t → Inv (runOf stepTable l t evs)
  | [], _, h => h
  | e :: es, t, h => run_inv l es _ (inv_step l t e h)

theorem run_gone (l : Limits) (id : ID) : ∀ (evs : List TableEvent) (t : Table), Gone t id →
    Gone (runOf stepTable l t evs) id
  | [], _, h => h
  | e :: es, t, h => run_gone l id es _ (gone_step l t e id h)

theorem run_highestKept (l : Limits) : ∀ (evs : List TableEvent) (t : Table),
    HighestKept t (runOf stepTable l t evs)
  | [], t => highestKept_refl t
  | e :: es, t => highestKept_trans (step_highestKept l t e) (run_highestKept l es _)

/-- An entry of a run stays with its fixed fields, or is gone after a permitted end of it. -/
theorem run_persist (l : Limits) (id : ID) : ∀ (evs : List TableEvent) (t : Table) (x : Entry), Inv t →
    find? id t.entries = some x →
    (∃ x', find? id (runOf stepTable l t evs).entries = some x' ∧ x'.fixed = x.fixed) ∨
    (Gone (runOf stepTable l t evs) id ∧ ∃ ev ∈ evs, ∃ y, y.id = id ∧ PermittedEnd y ev)
  | [], _, x, _, hx => Or.inl ⟨x, hx, rfl⟩
  | e :: es, t, x, hinv, hx => by
    rcases kept_step l t e id x hx with ⟨x1, hx1, hfix, -, -⟩ | ⟨hn, hperm⟩
    · rcases run_persist l id es _ x1 (inv_step l t e hinv) hx1 with ⟨x', hx', hfix'⟩ | ⟨hg, ev, hev, y, hy⟩
      · exact Or.inl ⟨x', hx', hfix'.trans hfix⟩
      · exact Or.inr ⟨hg, ev, List.mem_cons_of_mem _ hev, y, hy⟩
    · rcases persist_step l t e id x hinv hx with ⟨x', hx', -⟩ | hg
      · rw [hn] at hx'; cases hx'
      · exact Or.inr ⟨run_gone l id es _ hg, e, List.mem_cons_self, x, find?_id hx, hperm⟩

/-- An entry a run makes was made by a valid Open of it in the run, with its creation time, work
point and owner. -/
theorem run_made (l : Limits) (id : ID) : ∀ (evs : List TableEvent) (t : Table) (x : Entry), Inv t →
    find? id (runOf stepTable l t evs).entries = some x → find? id t.entries = none →
    ∃ ev ∈ evs, ev.kind = "open" ∧ openID ev.open_ = id ∧ OpenValid l ev.open_ ∧
      x.created = ev.at_ ∧ x.workPoint = workOf l ev.at_ ev.open_ ∧ x.owner = ev.open_.owner
  | [], _, x, _, hx, hn => by simp only [runOf] at hx; rw [hn] at hx; cases hx
  | e :: es, t, x, hinv, hx, hn => by
    change find? id (runOf stepTable l (stepTable l t e).1 es).entries = some x at hx
    have hinv1 := inv_step l t e hinv
    cases h1 : find? id (stepTable l t e).1.entries with
    | none =>
      obtain ⟨ev, hev, h⟩ := run_made l id es _ x hinv1 hx h1
      exact ⟨ev, List.mem_cons_of_mem _ hev, h⟩
    | some y =>
      obtain ⟨hk, hid, habove, -⟩ := created_step l t e id hn (by rw [h1]; simp)
      rcases step_shape l t e with h | ⟨-, -, hvalid, hent, -⟩ | ⟨id0, x0, x0', hx0, hid0, h, -⟩ |
          ⟨id0, x0, hx0, -, h⟩
      · rw [h, hn] at h1; cases h1
      · rw [hent] at h1
        rcases find?_append_cases _ h1 with h2 | rfl
        · rw [hn] at h2; cases h2
        · rcases run_persist l id es _ _ hinv1 (by rw [hent]; exact h1) with ⟨x', hx', hfix⟩ |
              ⟨hg, -⟩
          · rw [hx] at hx'
            obtain rfl := Option.some.inj hx'
            have hc : x.created = e.at_ := congrArg (fun f => f.2.2.1) hfix
            have hw : x.workPoint = workOf l e.at_ e.open_ := congrArg (fun f => f.2.2.2.1) hfix
            have ho : x.owner = e.open_.owner := congrArg (fun f => f.2.1) hfix
            exact ⟨e, List.mem_cons_self, hk, hid, hvalid, hc, hw, ho⟩
          · rw [hg.1] at hx; cases hx
      · rw [h] at h1
        by_cases hi : id0 = id
        · subst hi; rw [hn] at hx0; cases hx0
        · rw [find?_put_other hid0 hi, hn] at h1; cases h1
      · rw [h] at h1
        by_cases hi : id0 = id
        · subst hi; rw [find?_removeAll_same] at h1; cases h1
        · rw [find?_removeAll_other hi, hn] at h1; cases h1

/-- Only an invalid Open is answered `refuse_open`. -/
theorem refuse_open_from (l : Limits) (t : Table) (ev : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t ev).2) (hk : a.kind = "refuse_open") :
    ev.kind = "open" ∧ ¬ OpenValid l ev.open_ := by
  rcases step_cases l t ev with h | ⟨hko, h⟩ | ⟨id, _, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;>
    rw [h] at ha
  · simp at ha
  · rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h'⟩ | ⟨_, hinv, _⟩ | ⟨_, _, _, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · exact ⟨hko, hinv⟩
    · rw [heff] at ha
      simp only [List.mem_cons, List.not_mem_nil, or_false] at ha
      rcases ha with ha | ha | ha <;> (rw [ha] at hk; simp at hk)
  · rw [prune_effects t id a ha] at hk; simp at hk
  · rcases stepUnheld_cases t id with ⟨_, h'⟩ | ⟨_, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · unfold stepPoint at ha
    split at ha
    · split at ha
      · simp only [emit, List.nil_append, List.mem_singleton] at ha; rw [ha] at hk; simp at hk
      · split at ha
        · simp only [emit, List.nil_append, List.mem_singleton] at ha; rw [ha] at hk; simp at hk
        · split at ha
          · simp only [emit, List.nil_append, List.mem_singleton] at ha; rw [ha] at hk; simp at hk
          · simp at ha
    · simp at ha
  · rcases stepOwnerCheck_shape t ev.ref with h' | ⟨x, _, _, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk

/-- A `work_point` effect answers only a point event of an entry's work point, at or after it, whose
work point had not come: the entry is then due. -/
theorem work_point_from (l : Limits) (t : Table) (ev : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t ev).2) (hk : a.kind = "work_point") :
    ev.kind = "point" ∧ ev.point = pointWork ∧ a.ref = ev.ref ∧
      ∃ x, find? ev.ref t.entries = some x ∧ x.workPoint ≤ ev.at_ ∧ x.workDue = false ∧
        stepTable l t ev = emit { t with entries := put ev.ref { x with workDue := true } t.entries } []
          { kind := "work_point", ref := ev.ref } := by
  rcases step_cases l t ev with h | ⟨_, h⟩ | ⟨id, _, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨hkp, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;>
    rw [h] at ha
  · simp at ha
  · rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · rw [h'] at ha
      simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
    · rw [heff] at ha
      simp only [List.mem_cons, List.not_mem_nil, or_false] at ha
      rcases ha with ha | ha | ha <;> (rw [ha] at hk; simp at hk)
  · rw [prune_effects t id a ha] at hk; simp at hk
  · rcases stepUnheld_cases t id with ⟨_, h'⟩ | ⟨_, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · cases hfx : find? ev.ref t.entries with
    | none => unfold stepPoint at ha; rw [hfx] at ha; simp at ha
    | some x =>
      by_cases hc : ev.point = pointWork ∧ ev.at_ ≥ x.workPoint ∧ x.workDue = false
      · have heq : stepPoint t ev.at_ ev.ref ev.point =
            emit { t with entries := put ev.ref { x with workDue := true } t.entries } []
              { kind := "work_point", ref := ev.ref } := by
          unfold stepPoint; rw [hfx]; exact ite_eq_left hc
        rw [heq] at ha
        simp only [emit, List.nil_append, List.mem_singleton] at ha
        exact ⟨hkp, hc.1, by rw [ha], x, rfl, hc.2.1, hc.2.2, by rw [h, heq]⟩
      · unfold stepPoint at ha
        rw [hfx] at ha
        simp only [ite_eq_right hc] at ha
        split at ha
        · simp only [emit, List.nil_append, List.mem_singleton] at ha; rw [ha] at hk; simp at hk
        · split at ha
          · simp only [emit, List.nil_append, List.mem_singleton] at ha; rw [ha] at hk; simp at hk
          · simp at ha
  · rcases stepOwnerCheck_shape t ev.ref with h' | ⟨x, _, _, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk

/-! ## The route as a run of the table -/

/-- The table event the route gives for an effect of the workflow core: its Open, Close or Moot at
the event's runner time. -/
def c5Event (at_ : Time) (f : Workflow.Effect) : Option TableEvent :=
  if f.kind = Workflow.EffectOpen then some (openEvent at_ f.open)
  else if f.kind = Workflow.EffectClose then some (closeEvent at_ f.close)
  else if f.kind = Workflow.EffectMoot then some (mootEvent at_ f.moot)
  else none

/-- `st'` is `st` after the table events `evs`: its table is `st`'s run through them, and each effect
it added is the core's, or the table's answer to one of them. -/
def Follows (l : Limits) (st st' : WorkflowRouting) (evs : List TableEvent) : Prop :=
  st'.s.table = runOf stepTable l st.s.table evs ∧
  ∀ f ∈ st'.effects, f ∈ st.effects ∨ f.part = partWorkflow ∨
    f.part = partTable ∧ ∃ t, ∃ ev ∈ evs, f.table ∈ (stepTable l t ev).2

theorem follows_trans {l : Limits} {a b c : WorkflowRouting} {e1 e2 : List TableEvent} (h1 : Follows l a b e1)
    (h2 : Follows l b c e2) : Follows l a c (e1 ++ e2) := by
  refine ⟨by rw [h2.1, h1.1, runOf_append], fun f hf => ?_⟩
  rcases h2.2 f hf with hb | hw | ⟨hp, t, ev, hev, ha⟩
  · rcases h1.2 f hb with ha' | hw | ⟨hp, t, ev, hev, ha⟩
    · exact Or.inl ha'
    · exact Or.inr (Or.inl hw)
    · exact Or.inr (Or.inr ⟨hp, t, ev, List.mem_append_left _ hev, ha⟩)
  · exact Or.inr (Or.inl hw)
  · exact Or.inr (Or.inr ⟨hp, t, ev, List.mem_append_right _ hev, ha⟩)

theorem give_follows (l : Limits) (st : WorkflowRouting) (e : TableEvent) : Follows l st (give l st e) [e] := by
  refine ⟨rfl, fun f hf => ?_⟩
  simp only [give, List.mem_append, List.mem_map] at hf
  rcases hf with hf | ⟨a, ha, rfl⟩
  · exact Or.inl hf
  · exact Or.inr (Or.inr ⟨rfl, st.s.table, e, List.mem_singleton_self _, ha⟩)

theorem coreEffect_follows (l : Limits) (issue : String) (at_ : Time) (st : WorkflowRouting)
    (f : Workflow.Effect) : Follows l st (coreEffect l issue at_ st f) (c5Event at_ f).toList := by
  unfold coreEffect c5Event
  split
  · exact give_follows l st _
  · split
    · exact give_follows l st _
    · split
      · exact give_follows l st _
      · refine ⟨rfl, fun g hg => ?_⟩
        simp only [List.mem_append, List.mem_singleton] at hg
        rcases hg with hg | rfl
        · exact Or.inl hg
        · exact Or.inr (Or.inl rfl)

theorem fold_follows (l : Limits) (issue : String) (at_ : Time) : ∀ (effs : List Workflow.Effect)
    (st : WorkflowRouting), Follows l st (effs.foldl (coreEffect l issue at_) st) (effs.filterMap (c5Event at_))
  | [], st => ⟨rfl, fun f hf => Or.inl hf⟩
  | f :: fs, st => by
    have h := follows_trans (coreEffect_follows l issue at_ st f) (fold_follows l issue at_ fs _)
    rw [List.foldl_cons, List.filterMap_cons]
    cases hc : c5Event at_ f with
    | none => simpa [hc] using h
    | some ev => simpa [hc] using h

theorem core_follows (l : Limits) (st : WorkflowRouting) (issue : String) (ev : Workflow.Event) :
    Follows l st (core l st issue ev)
      (if (issueIndex st.s.issues issue).2 = true then
        (Workflow.step (st.s.issues.getD (issueIndex st.s.issues issue).1 default) ev).2.filterMap
          (c5Event ev.«at»)
       else []) := by
  unfold core
  rcases hi : issueIndex st.s.issues issue with ⟨i, found⟩
  cases found
  · simp only [Bool.not_false, Bool.false_eq_true, ↓reduceIte]
    exact ⟨rfl, fun f hf => Or.inl hf⟩
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    exact fold_follows l issue ev.«at» _ _

/-- The route's state at the work point of `ref` before the owner check: the core's step there,
where `pointIssue` names its issue. -/
def pointRoute (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID) : WorkflowRouting :=
  match pointIssue ref with
  | some issue => core l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode)
  | none => st

theorem workPoint_route (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID) :
    workPoint l st at_ ref = give l (pointRoute l st at_ ref) (ownerCheckEvent at_ ref) := by
  unfold workPoint pointRoute pointIssue pointSubject
  by_cases hk : ref.kind = Workflow.ObligationStep ∨ ref.kind = Workflow.ObligationNotice ∨ ref.kind = "start"
  · rcases hc : cut (if ref.kind = Workflow.ObligationNotice then
        (ref.subject.dropPrefix ("workflow:" : String)).toString else ref.subject) with ⟨issue, c⟩
    cases c <;> (simp at hc; simp [hk, hc])
  · simp [hk]

theorem pointRoute_follows (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID) :
    Follows l st (pointRoute l st at_ ref) ((pointAnswer st.s at_ ref).filterMap (c5Event at_)) := by
  unfold pointRoute pointAnswer
  cases pointIssue ref with
  | none => exact ⟨rfl, fun f hf => Or.inl hf⟩
  | some issue =>
    have h := core_follows l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode)
    by_cases hf : (issueIndex st.s.issues issue).2 = true
    · simp only [hf, ↓reduceIte] at h ⊢
      exact h
    · simp only [hf, Bool.false_eq_true, ↓reduceIte, List.filterMap_nil] at h ⊢
      exact h

theorem tableEffect_plain (l : Limits) (at_ : Time) (st : WorkflowRouting) (f : TableEffect)
    (hk : f.kind ≠ "work_point") : tableEffect l at_ st f = { st with effects := st.effects ++ [ofTable f] } := by
  simp [tableEffect, hk]

theorem fold_plain (l : Limits) (at_ : Time) : ∀ (fs : List TableEffect) (st : WorkflowRouting),
    (∀ f ∈ fs, f.kind ≠ "work_point") →
    fs.foldl (tableEffect l at_) st = { st with effects := st.effects ++ fs.map ofTable }
  | [], st, _ => by simp
  | f :: fs, st, h => by
    rw [List.foldl_cons, tableEffect_plain l at_ st f (h f List.mem_cons_self),
      fold_plain l at_ fs _ fun g hg => h g (List.mem_cons_of_mem _ hg)]
    simp

/-- The runner's table events the route takes. -/
abbrev RunnerSends (e : TableEvent) : Prop :=
  e.kind = "point" ∨ e.kind = "notice_carried" ∨ e.kind = "restart"

/-- The route of a runner's table event: the table's step, then, where it reached a work point, the
core's step there and the owner check. -/
theorem table_cases (l : Limits) (st : WorkflowRouting) (e : TableEvent) :
    (¬ RunnerSends e ∧ table l st e = st) ∨
    (RunnerSends e ∧ (∀ a ∈ (stepTable l st.s.table e).2, a.kind ≠ "work_point") ∧
      table l st e = { s := { st.s with table := (stepTable l st.s.table e).1 },
                       effects := st.effects ++ (stepTable l st.s.table e).2.map ofTable }) ∨
    (∃ x, e.kind = "point" ∧ e.point = pointWork ∧ find? e.ref st.s.table.entries = some x ∧
      x.workPoint ≤ e.at_ ∧ x.workDue = false ∧
      stepTable l st.s.table e =
        emit { st.s.table with entries := put e.ref { x with workDue := true } st.s.table.entries } []
          { kind := "work_point", ref := e.ref } ∧
      table l st e = give l (pointRoute l { st with s := { st.s with table := (stepTable l st.s.table e).1 } }
        e.at_ e.ref) (ownerCheckEvent e.at_ e.ref)) := by
  unfold table
  by_cases hs : RunnerSends e
  · rw [ite_eq_left hs]
    by_cases hw : ∃ a ∈ (stepTable l st.s.table e).2, a.kind = "work_point"
    · obtain ⟨a, ha, hk⟩ := hw
      obtain ⟨hkp, hp, -, x, hx, hat, hdue, heq⟩ := work_point_from l st.s.table e a ha hk
      refine Or.inr (Or.inr ⟨x, hkp, hp, hx, hat, hdue, heq, ?_⟩)
      dsimp only
      rw [heq]
      simp only [emit, List.nil_append, List.foldl_cons, List.foldl_nil]
      rw [tableEffect, ite_eq_left rfl]
      exact workPoint_route l _ e.at_ e.ref
    · have hw' : ∀ a ∈ (stepTable l st.s.table e).2, a.kind ≠ "work_point" := fun a ha hk => hw ⟨a, ha, hk⟩
      refine Or.inr (Or.inl ⟨hs, hw', ?_⟩)
      dsimp only
      rw [fold_plain l e.at_ _ _ hw']
  · exact Or.inl ⟨hs, by rw [ite_eq_right hs]⟩

theorem reachesWork_iff (t : Table) (e : TableEvent) :
    reachesWork t e = true ↔ e.kind = "point" ∧ e.point = pointWork ∧
      ∃ x, find? e.ref t.entries = some x ∧ x.workPoint ≤ e.at_ ∧ x.workDue = false := by
  unfold reachesWork
  cases hx : find? e.ref t.entries with
  | none => simp
  | some x => simp [and_assoc]

/-- A point event that reaches an entry's work point is answered `work_point`. -/
theorem reaches_work_point (l : Limits) (t : Table) (e : TableEvent) (h : reachesWork t e = true) :
    ∃ a ∈ (stepTable l t e).2, a.kind = "work_point" := by
  obtain ⟨hk, hpw, x, hx, hat, hdue⟩ := (reachesWork_iff t e).1 h
  have heq : stepPoint t e.at_ e.ref e.point =
      emit { t with entries := put e.ref { x with workDue := true } t.entries } []
        { kind := "work_point", ref := e.ref } := by
    unfold stepPoint; rw [hx]; exact ite_eq_left ⟨hpw, hat, hdue⟩
  exact ⟨{ id := t.lastEffect + 1, kind := "work_point", ref := e.ref },
    by rw [stepTable_point l _ _ hk, heq]; simp [emit], rfl⟩

/-! ## The routed step's table events -/

theorem c5Event_some {at_ : Time} {f : Workflow.Effect} {ev : TableEvent} (h : c5Event at_ f = some ev) :
    (f.kind = Workflow.EffectOpen ∧ ev = openEvent at_ f.open) ∨
    (f.kind = Workflow.EffectClose ∧ ev = closeEvent at_ f.close) ∨
    (f.kind = Workflow.EffectMoot ∧ ev = mootEvent at_ f.moot) := by
  unfold c5Event at h
  split at h
  · exact Or.inl ⟨by assumption, (Option.some.inj h).symm⟩
  · split at h
    · exact Or.inr (Or.inl ⟨by assumption, (Option.some.inj h).symm⟩)
    · split at h
      · exact Or.inr (Or.inr ⟨by assumption, (Option.some.inj h).symm⟩)
      · cases h

theorem mem_coreAnswer {s : WorkflowState} {e : WorkflowEvent} {f : Workflow.Effect}
    (hf : f ∈ coreAnswer s e) :
    e.part = partWorkflow ∧
      f ∈ (Workflow.step (s.issues.getD (issueIndex s.issues e.issue).1 default) e.workflow).2 := by
  unfold coreAnswer at hf
  split at hf
  · rename_i h
    exact ⟨h.1, hf⟩
  · simp at hf

theorem partTable_ne : partTable ≠ partWorkflow := by decide

/-- A step of the workflow core: the table runs the C5 events of the core's answer. -/
theorem route_workflow (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hp : e.part = partWorkflow) :
    Follows l ⟨s, []⟩ ⟨(stepWorkflow l s e).1, (stepWorkflow l s e).2⟩
      ((coreAnswer s e).filterMap (c5Event e.workflow.«at»)) := by
  have h := core_follows l ⟨s, []⟩ e.issue e.workflow
  simp only [stepWorkflow, hp, ↓reduceIte]
  unfold coreAnswer
  simp only [hp, true_and]
  cases hf : (issueIndex s.issues e.issue).2
  · simp only [hf, Bool.false_eq_true, ↓reduceIte] at h ⊢
    exact h
  · simp only [hf, ↓reduceIte] at h ⊢
    exact h

/-- A runner's table event. -/
theorem route_table (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hp : e.part = partTable) :
    (stepWorkflow l s e) = ((table l ⟨s, []⟩ e.table).s, (table l ⟨s, []⟩ e.table).effects) := by
  simp only [stepWorkflow, hp, partTable_ne, ↓reduceIte]

theorem route_other (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (h1 : e.part ≠ partWorkflow)
    (h2 : e.part ≠ partTable) : stepWorkflow l s e = (s, []) := by
  simp only [stepWorkflow, h1, h2, ↓reduceIte]

theorem answer_workflow {s : WorkflowState} {e : WorkflowEvent} (hp : e.part = partWorkflow) :
    answer s e = coreAnswer s e ∧ answerAt e = e.workflow.«at» := by
  simp [answer, answerAt, answeredEvent, hp]

theorem answer_point {s : WorkflowState} {e : WorkflowEvent} (hp : e.part = partTable)
    (hr : reachesWork s.table e.table = true) :
    answer s e = pointAnswer s e.table.at_ e.table.ref ∧ answerAt e = e.table.at_ := by
  refine ⟨by simp [answer, hp, hr, partTable_ne], ?_⟩
  simp [answerAt, answeredEvent, hp, partTable_ne, Workflow.NewWorkPoint]

theorem answer_none {s : WorkflowState} {e : WorkflowEvent} (hp : e.part ≠ partWorkflow)
    (hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true)) : answer s e = [] := by
  simp only [answer, hp, ↓reduceIte, hr]

/-- A nonempty answer of the core is `Workflow.step` of the issue it answers, which `s` holds, for
the event the route gives it. -/
theorem answer_eq {s : WorkflowState} {e : WorkflowEvent} {g : Workflow.Effect} (hg : g ∈ answer s e) :
    answers s e = true ∧ (issueIndex s.issues (answeredIssue e)).2 = true ∧
      answer s e = (Workflow.step (s.issues.getD (issueIndex s.issues (answeredIssue e)).1 default)
        (answeredEvent e)).2 := by
  by_cases hp : e.part = partWorkflow
  · have ha := (answer_workflow (s := s) hp).1
    rw [ha] at hg ⊢
    unfold coreAnswer at hg ⊢
    split at hg
    · rename_i h
      refine ⟨by simp [answers, hp], by simpa [answeredIssue, hp] using h.2, ?_⟩
      rw [if_pos h]
      simp [answeredIssue, answeredEvent, hp]
    · simp at hg
  · by_cases hr : e.part = partTable ∧ reachesWork s.table e.table = true
    · have ha := (answer_point (s := s) hr.1 hr.2).1
      rw [ha] at hg ⊢
      unfold pointAnswer at hg ⊢
      cases hpi : pointIssue e.table.ref with
      | none => rw [hpi] at hg; simp at hg
      | some issue =>
        rw [hpi] at hg
        by_cases hfound : (issueIndex s.issues issue).2 = true
        · refine ⟨by simp [answers, hr.1, hr.2], by simpa [answeredIssue, hp, hpi] using hfound, ?_⟩
          simp [hfound, answeredIssue, answeredEvent, hp, hpi]
        · simp [hfound] at hg
    · rw [answer_none hp hr] at hg; simp at hg

/-- An effect of the core's answer is an effect of `Workflow.step` of the issue it answers, for the
event the route gives it. -/
theorem mem_answer {s : WorkflowState} {e : WorkflowEvent} {f : Workflow.Effect} (hf : f ∈ answer s e) :
    answers s e = true ∧
      f ∈ (Workflow.step (s.issues.getD (issueIndex s.issues (answeredIssue e)).1 default)
        (answeredEvent e)).2 := by
  obtain ⟨h1, -, h3⟩ := answer_eq hf
  exact ⟨h1, h3 ▸ hf⟩

theorem answer_found {s : WorkflowState} {e : WorkflowEvent} {f : Workflow.Effect} (hf : f ∈ answer s e) :
    (issueIndex s.issues (answeredIssue e)).2 = true :=
  (answer_eq hf).2.1

/-- Each routed step is a run of the table: the runner's own event first, where it is one; then the
C5 events of the core's answer, at the runner time of the core's step; then, where the runner's
point event reached a work point, the owner check. -/
theorem route_split (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    ∃ pre post, Follows l ⟨s, []⟩ ⟨(stepWorkflow l s e).1, (stepWorkflow l s e).2⟩
        (pre ++ (answer s e).filterMap (c5Event (answerAt e)) ++ post) ∧
      (∀ ev ∈ pre, e.part = partTable ∧ ev = e.table ∧ RunnerSends ev) ∧
      (∀ ev ∈ post, e.part = partTable ∧ ev.kind = "owner_check") := by
  by_cases hw : e.part = partWorkflow
  · obtain ⟨ha, hat⟩ := answer_workflow (s := s) hw
    refine ⟨[], [], ?_, fun ev hev => by simp at hev, fun ev hev => by simp at hev⟩
    rw [ha, hat]
    simpa using route_workflow l s e hw
  by_cases ht : e.part = partTable
  · rw [route_table l s e ht]
    rcases table_cases l ⟨s, []⟩ e.table with ⟨hn, h⟩ | ⟨hs, hnw, h⟩ |
        ⟨x, hkp, hpw, hx, hat, hdue, heq, h⟩
    · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr =>
        hn (Or.inl ((reachesWork_iff _ _).1 hr.2).1)
      rw [answer_none hw hr, h]
      exact ⟨[], [], ⟨rfl, fun f hf => Or.inl hf⟩, fun ev hev => by simp at hev,
        fun ev hev => by simp at hev⟩
    · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr => by
        obtain ⟨a, ha, hk⟩ := reaches_work_point l s.table e.table hr.2
        exact hnw a ha hk
      rw [answer_none hw hr, h]
      refine ⟨[e.table], [], ⟨by simp [runOf], fun f hf => ?_⟩,
        fun ev hev => ⟨ht, by simpa using hev, by rw [List.mem_singleton.mp hev]; exact hs⟩,
        fun ev hev => by simp at hev⟩
      simp only [List.nil_append, List.mem_map] at hf
      obtain ⟨a, ha, rfl⟩ := hf
      exact Or.inr (Or.inr ⟨rfl, s.table, e.table, by simp, ha⟩)
    · have hr : reachesWork s.table e.table = true :=
        (reachesWork_iff _ _).2 ⟨hkp, hpw, x, hx, hat, hdue⟩
      obtain ⟨ha, hat'⟩ := answer_point ht hr
      rw [ha, hat', h]
      have h1 : Follows l ⟨s, []⟩ ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩ [e.table] :=
        ⟨rfl, fun f hf => by simp at hf⟩
      have h2 := pointRoute_follows l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩ e.table.at_
        e.table.ref
      have h3 := follows_trans (follows_trans h1 h2) (give_follows l _ (ownerCheckEvent e.table.at_ e.table.ref))
      refine ⟨[e.table], [ownerCheckEvent e.table.at_ e.table.ref], ?_,
        fun ev hev => ⟨ht, by simpa using hev, by rw [List.mem_singleton.mp hev]; exact Or.inl hkp⟩,
        fun ev hev => ⟨ht, by rw [List.mem_singleton.mp hev]; rfl⟩⟩
      simpa [pointAnswer] using h3
  · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr => ht hr.1
    rw [answer_none hw hr, route_other l s e hw ht]
    exact ⟨[], [], ⟨rfl, fun f hf => Or.inl hf⟩, fun ev hev => by simp at hev, fun ev hev => by simp at hev⟩

/-- Each routed step is a run of the table through the events C5 allows: a C5 event of the core's
answer, the runner's point event, carried notice or restart, or an owner check. -/
theorem route_follows (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    ∃ evs, Follows l ⟨s, []⟩ ⟨(stepWorkflow l s e).1, (stepWorkflow l s e).2⟩ evs ∧
      ∀ ev ∈ evs, (answers s e = true ∧ ∃ f ∈ answer s e, c5Event (answerAt e) f = some ev) ∨
        (e.part = partTable ∧ ev = e.table ∧ RunnerSends ev) ∨
        (e.part = partTable ∧ ev.kind = "owner_check") := by
  obtain ⟨pre, post, hF, hpre, hpost⟩ := route_split l s e
  refine ⟨_, hF, fun ev hev => ?_⟩
  simp only [List.mem_append] at hev
  rcases hev with (hev | hev) | hev
  · exact Or.inr (Or.inl (hpre ev hev))
  · obtain ⟨f, hf, hc⟩ := List.mem_filterMap.mp hev
    exact Or.inl ⟨(mem_answer hf).1, f, hf, hc⟩
  · exact Or.inr (Or.inr (hpost ev hev))

theorem workflow_keeps_inv (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (h : Inv s.table) :
    Inv (stepWorkflow l s e).1.table := by
  obtain ⟨evs, hF, -⟩ := route_follows l s e
  have := hF.1
  simp only at this
  rw [this]
  exact run_inv l evs _ h

/-! ## The theorems -/

/-- Closes the goal from `h`, an equation of two different kind words once the event constructor on
its left is unfolded. -/
macro "kind_contra " h:ident : tactic =>
  `(tactic| first
    | exact absurd $h (by decide)
    | simp [openEvent, closeEvent, mootEvent, ownerCheckEvent] at $h:ident)

theorem open_raises (l : Limits) (t : Table) (at_ : Time) (o : Core.Open) (hv : OpenValid l o) :
    ∃ h, highestOf o.kind o.subject (stepTable l t (openEvent at_ o)).1.highest = some h ∧ o.episode ≤ h := by
  rw [stepTable_open l t _ rfl]
  change ∃ h, highestOf o.kind o.subject (stepOpen l t at_ o).1.highest = some h ∧ o.episode ≤ h
  rcases stepOpen_cases l t at_ o with ⟨hna, h⟩ | ⟨_, hinv, _⟩ | ⟨_, _, _, hh, _⟩
  · rw [h]
    unfold above at hna
    cases hh : highestOf (openID o).kind (openID o).subject t.highest with
    | none => rw [hh] at hna; cases hna
    | some h =>
      rw [hh] at hna
      exact ⟨h, hh, Int64.not_lt.mp (of_decide_eq_false hna)⟩
  · exact absurd hv hinv
  · exact ⟨o.episode, by rw [hh]; exact highestOf_set_same _ _ _ _, Int64.le_rfl⟩

/-- Only an Open of a kind and subject changes their Highest. -/
theorem highest_step_other (l : Limits) (t : Table) (ev : TableEvent) (k s' : String)
    (h : ev.kind = "open" → ¬ (ev.open_.kind = k ∧ ev.open_.subject = s')) :
    highestOf k s' (stepTable l t ev).1.highest = highestOf k s' t.highest := by
  rcases step_cases l t ev with h1 | ⟨hko, h1⟩ | ⟨id, _, _, _, h1⟩ | ⟨id, _, _, h1⟩ | ⟨_, h1⟩ | ⟨_, h1⟩ |
      ⟨_, _, h1⟩ | ⟨_, _, h1⟩
  · rw [h1]
  · rw [h1]
    rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h2⟩ | ⟨_, _, h2⟩ | ⟨_, _, _, h2, _⟩
    · rw [h2]
    · rw [h2]; rfl
    · rw [h2]; exact highestOf_set_other (h hko) _
  · rw [h1, prune_highest]
  · rw [h1]; unfold stepUnheld; split <;> rfl
  · rw [h1, stepPoint_highest]
  · rw [h1, (stepOwnerCheck_fst t ev.ref).1]
  · rw [h1]; rfl
  · rw [h1]; rfl

theorem highest_run_other (l : Limits) (k s' : String) : ∀ (evs : List TableEvent) (t : Table),
    (∀ ev ∈ evs, ev.kind = "open" → ¬ (ev.open_.kind = k ∧ ev.open_.subject = s')) →
    highestOf k s' (runOf stepTable l t evs).highest = highestOf k s' t.highest
  | [], _, _ => rfl
  | ev :: es, t, h => by
    change highestOf k s' (runOf stepTable l (stepTable l t ev).1 es).highest = _
    rw [highest_run_other l k s' es _ fun ev' hev' => h ev' (List.mem_cons_of_mem _ hev'),
      highest_step_other l t ev k s' (h ev List.mem_cons_self)]

/-- A table with `Inv` holds no entry of an identity above its Highest. -/
theorem not_held_of_above (t : Table) (hinv : Inv t) (id : ID) (ha : above t.highest id = true) :
    find? id t.entries = none := by
  cases hx : find? id t.entries with
  | none => rfl
  | some y =>
    obtain ⟨h, hh, hle⟩ := hinv.2 y (find?_mem hx)
    rw [find?_id hx] at hh hle
    unfold above at ha
    rw [hh] at ha
    exact absurd (of_decide_eq_true ha) (Int64.not_lt.mpr hle)

theorem made_by_new (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table) (id : ID)
    (x : Entry) (hx : find? id (stepWorkflow l s e).1.table.entries = some x)
    (hn : find? id s.table.entries = none) : MadeBy l s e id x := by
  obtain ⟨evs, hF, hev⟩ := route_follows l s e
  have ht := hF.1
  simp only at ht
  rw [ht] at hx
  obtain ⟨ev, hmem, hk, hid, -, hc, hw, ho⟩ := run_made l id evs _ x hinv hx hn
  rcases hev ev hmem with ⟨hans, g, hg, hcg⟩ | ⟨-, rfl, hs⟩ | ⟨-, hoc⟩
  · rcases c5Event_some hcg with ⟨hgk, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩
    · obtain ⟨hu, hown, hb⟩ := core_open (mem_answer hg).2 hgk
      refine ⟨hans, hc, ho.trans hown, ?_⟩
      have hwork : x.workPoint = answerAt e + (l.work g.open.workLimit).1 := by
        rw [hw]; simp [workOf, openEvent, hu]
      rw [← hid]
      rcases hb with ⟨hkind, hbound⟩ | ⟨hkind, hbound⟩ | ⟨hkind, hbound⟩
      · exact Or.inl ⟨hkind, by rw [hwork, hbound, work_deliver]⟩
      · exact Or.inr (Or.inl ⟨hkind, by rw [hwork, hbound, work_notice]⟩)
      · exact Or.inr (Or.inr ⟨hkind, by rw [hwork, hbound, work_start]⟩)
    · simp [closeEvent] at hk
    · simp [mootEvent] at hk
  · rcases hs with h | h | h <;> rw [hk] at h <;> exact absurd h (by decide)
  · rw [hk] at hoc; exact absurd hoc (by decide)

/-- An Open the core answers above its Highest, and the only Open of its kind and subject in the
answer, makes its entry, which stays unless a Close or Moot of the same answer ends it. -/
theorem open_makes_entry (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table)
    (f : Workflow.Effect) (hf : f ∈ answer s e) (hk : f.kind = Workflow.EffectOpen)
    (habove : above s.table.highest (openID f.open) = true)
    (hone : (answer s e).countP (opensOf f.open.kind f.open.subject) = 1) :
    (∃ x, find? (openID f.open) (stepWorkflow l s e).1.table.entries = some x ∧
      MadeBy l s e (openID f.open) x) ∨ CoreEnds s e (openID f.open) := by
  have hstep := (mem_answer hf).2
  obtain ⟨pre0, post0, hF, hpre0, hpost0⟩ := route_split l s e
  obtain ⟨pre, post, hsplit⟩ := List.append_of_mem hf
  have hself : opensOf f.open.kind f.open.subject f = true := by simp [opensOf, hk]
  have hcount := hone
  rw [hsplit, List.countP_append, List.countP_cons_of_pos hself] at hcount
  have hpre : pre.countP (opensOf f.open.kind f.open.subject) = 0 := by omega
  rw [List.countP_eq_zero] at hpre
  have hc : c5Event (answerAt e) f = some (openEvent (answerAt e) f.open) := by simp [c5Event, hk]
  have ht := hF.1
  simp only at ht
  rw [hsplit, List.filterMap_append, List.filterMap_cons_some hc] at ht
  have hsplit' : pre0 ++ (pre.filterMap (c5Event (answerAt e)) ++ openEvent (answerAt e) f.open ::
      post.filterMap (c5Event (answerAt e))) ++ post0 =
      (pre0 ++ pre.filterMap (c5Event (answerAt e))) ++
        (openEvent (answerAt e) f.open :: (post.filterMap (c5Event (answerAt e)) ++ post0)) := by simp
  rw [hsplit', runOf_append] at ht
  have hinv1 := inv_run l (pre0 ++ pre.filterMap (c5Event (answerAt e))) _ hinv
  have hhigh : highestOf f.open.kind f.open.subject
      (runOf stepTable l s.table (pre0 ++ pre.filterMap (c5Event (answerAt e)))).highest =
      highestOf f.open.kind f.open.subject s.table.highest := by
    refine highest_run_other l _ _ _ _ fun ev hev hko hks => ?_
    rcases List.mem_append.mp hev with hev | hev
    · obtain ⟨-, rfl, hs⟩ := hpre0 ev hev
      rcases hs with h | h | h <;> rw [hko] at h <;> exact absurd h (by decide)
    · obtain ⟨g, hg, hcg⟩ := List.mem_filterMap.mp hev
      rcases c5Event_some hcg with ⟨hgk, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩
      · apply hpre g hg
        simp only [openEvent] at hks
        simp [opensOf, hgk, hks.1, hks.2]
      · simp [closeEvent] at hko
      · simp [mootEvent] at hko
  have habove1 : above (runOf stepTable l s.table (pre0 ++ pre.filterMap (c5Event (answerAt e)))).highest
      (openID f.open) = true := by
    unfold above at habove ⊢
    simp only [openID] at habove ⊢
    rw [hhigh]
    exact habove
  obtain ⟨x, hent, hxid, -⟩ := obligation_created.1 l _ (openEvent (answerAt e) f.open) rfl habove1
    (core_open_valid l hstep hk)
  have hx2 := find?_append_none x hxid (not_held_of_above _ hinv1 _ habove1)
  rw [← hent] at hx2
  have hinv2 := inv_step l _ (openEvent (answerAt e) f.open) hinv1
  have hnone := not_held_of_above _ hinv _ habove
  rcases run_persist l (openID f.open) (post.filterMap (c5Event (answerAt e)) ++ post0) _ x hinv2 hx2 with
    ⟨x', hx', -⟩ | ⟨-, ev, hev, y, hyid, hperm⟩
  · have hx'' : find? (openID f.open) (stepWorkflow l s e).1.table.entries = some x' := by
      rw [ht]; exact hx'
    exact Or.inl ⟨x', hx'', made_by_new l s e hinv _ x' hx'' hnone⟩
  · rcases List.mem_append.mp hev with hev | hev
    · obtain ⟨g, hg, hcg⟩ := List.mem_filterMap.mp hev
      have hgans : g ∈ answer s e := by rw [hsplit]; simp [hg]
      rcases c5Event_some hcg with ⟨-, rfl⟩ | ⟨hgk, rfl⟩ | ⟨hgk, rfl⟩
      · rcases hperm with ⟨hko, -⟩ | ⟨hko, -⟩ | ⟨hko, -⟩ <;> simp [openEvent] at hko
      · rcases hperm with ⟨-, hid, -⟩ | ⟨hko, -⟩ | ⟨hko, -⟩
        · exact Or.inr ⟨g, hgans, Or.inl ⟨hgk, by simpa [closeEvent, hyid] using hid⟩⟩
        · simp [closeEvent] at hko
        · simp [closeEvent] at hko
      · rcases hperm with ⟨hko, -⟩ | ⟨-, hid, -⟩ | ⟨hko, -⟩
        · simp [mootEvent] at hko
        · exact Or.inr ⟨g, hgans, Or.inr ⟨hgk, by simpa [mootEvent, hyid] using hid⟩⟩
        · simp [mootEvent] at hko
    · obtain ⟨-, hoc⟩ := hpost0 ev hev
      rcases hperm with ⟨hko, -⟩ | ⟨hko, -⟩ | ⟨hko, -⟩ <;> rw [hko] at hoc <;> exact absurd hoc (by decide)

theorem workflow_obligation_created : WorkflowCreated stepWorkflow := by
  intro l s e
  obtain ⟨evs, hF, hev⟩ := route_follows l s e
  refine ⟨?_, ?_, made_by_new l s e, fun hinv f hf hk habove hone =>
    open_makes_entry l s e hinv f hf hk habove hone⟩
  · intro f hf hpt hk
    rcases hF.2 f hf with h | h | ⟨-, t, ev, hmem, ha⟩
    · simp at h
    · rw [h] at hpt; exact partTable_ne hpt.symm
    · obtain ⟨hko, hinvalid⟩ := refuse_open_from l t ev f.table ha hk
      rcases hev ev hmem with ⟨-, g, hg, hc⟩ | ⟨-, rfl, hs⟩ | ⟨-, hoc⟩
      · rcases c5Event_some hc with ⟨hgk, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩
        · exact hinvalid (core_open_valid l (mem_answer hg).2 hgk)
        · simp [closeEvent] at hko
        · simp [mootEvent] at hko
      · rcases hs with h | h | h <;> rw [hko] at h <;> exact absurd h (by decide)
      · rw [hko] at hoc; exact absurd hoc (by decide)
  · intro f hf hk
    have hstep := (mem_answer hf).2
    obtain ⟨pre0, post0, hF', -, -⟩ := route_split l s e
    have hmem : openEvent (answerAt e) f.open ∈ (answer s e).filterMap (c5Event (answerAt e)) :=
      List.mem_filterMap.mpr ⟨f, hf, by simp [c5Event, hk]⟩
    obtain ⟨pre, post, hsplit⟩ := List.append_of_mem hmem
    have ht := hF'.1
    simp only at ht
    rw [ht, hsplit]
    have hsplit' : pre0 ++ (pre ++ openEvent (answerAt e) f.open :: post) ++ post0 =
        (pre0 ++ pre) ++ (openEvent (answerAt e) f.open :: (post ++ post0)) := by simp
    rw [hsplit', runOf_append]
    obtain ⟨h, hh, hle⟩ := open_raises l (runOf stepTable l s.table (pre0 ++ pre)) (answerAt e) f.open
      (core_open_valid l hstep hk)
    obtain ⟨h', hh', hle'⟩ := run_highestKept l (post ++ post0) _ _ _ h hh
    exact ⟨h', hh', Int64.le_trans hle hle'⟩

/-- Workflow's Close and Moot effects name step obligations and held starts, never notice
obligations. -/
theorem workflow_no_notice_end (s : WorkflowState) (e : WorkflowEvent) (id : ID)
    (hn : id.kind = Workflow.ObligationNotice) : ¬ CoreEnds s e id := by
  rintro ⟨f, hf, hend⟩
  have hstep := (mem_answer hf).2
  rcases hend with ⟨hk, hid⟩ | ⟨hk, hid⟩
  · have heq : f.close.kind = id.kind := congrArg ID.kind hid
    rcases Workflow.close_only_at_outcome _ _ f hstep hk with ⟨o, _, hc, _⟩ | ⟨hkind, -⟩
    · have hkind : f.close.kind = Workflow.ObligationStep := by rw [hc]
      rw [hkind, hn] at heq
      exact absurd heq (by decide)
    · rw [hkind, hn] at heq
      exact absurd heq (by decide)
  · have heq : f.moot.kind = id.kind := congrArg ID.kind hid
    exact ((Workflow.step_good _ _).2.2 f hstep hk).not_notice (heq.trans hn)

theorem workflow_obligation_kept : WorkflowKept stepWorkflow := by
  intro l s e hinv id x hx
  refine ⟨?_, ?_⟩
  · rintro ⟨f, hf, hend⟩
    have hstep := (mem_answer hf).2
    obtain ⟨pre0, post0, hF, -, -⟩ := route_split l s e
    obtain ⟨ev, hc, hev⟩ : ∃ ev, c5Event (answerAt e) f = some ev ∧
        ((ev.kind = "close" ∧ closeID ev.close = id ∧ validOutcome id.kind ev.close.outcome = true) ∨
          (ev.kind = "moot" ∧ mootID ev.moot = id ∧ withdrawing ev.moot.by_ = true)) := by
      rcases hend with ⟨hk, hid⟩ | ⟨hk, hid⟩
      · have hv : validOutcome id.kind f.close.outcome = true := by
          have hknd : f.close.kind = id.kind := congrArg ID.kind hid
          simpa [hknd] using core_close_valid hstep hk
        exact ⟨closeEvent (answerAt e) f.close,
          by simp [c5Event, hk, show Workflow.EffectClose ≠ Workflow.EffectOpen by decide],
          Or.inl ⟨rfl, hid, hv⟩⟩
      · exact ⟨mootEvent (answerAt e) f.moot,
          by simp [c5Event, hk, show Workflow.EffectMoot ≠ Workflow.EffectOpen by decide,
            show Workflow.EffectMoot ≠ Workflow.EffectClose by decide],
          Or.inr ⟨rfl, hid, core_moot hstep hk⟩⟩
    have hmem : ev ∈ (answer s e).filterMap (c5Event (answerAt e)) := List.mem_filterMap.mpr ⟨f, hf, hc⟩
    obtain ⟨pre, post, hsplit⟩ := List.append_of_mem hmem
    have ht := hF.1
    simp only at ht
    rw [ht, hsplit]
    have hsplit' : pre0 ++ (pre ++ ev :: post) ++ post0 = (pre0 ++ pre) ++ (ev :: (post ++ post0)) := by simp
    rw [hsplit', runOf_append]
    show Gone (runOf stepTable l (stepTable l (runOf stepTable l s.table (pre0 ++ pre)) ev).1 (post ++ post0)) id
    apply run_gone
    have hinv1 := run_inv l (pre0 ++ pre) _ hinv
    rcases run_persist l id (pre0 ++ pre) _ x hinv hx with ⟨y, hy, -⟩ | ⟨hg, -⟩
    · exact close_or_moot_gone l _ ev id y hinv1 hev hy
    · exact gone_step l _ ev id hg
  · obtain ⟨evs, hF, hev⟩ := route_follows l s e
    have ht := hF.1
    simp only at ht
    rw [ht]
    rcases run_persist l id evs _ x hinv hx with h | ⟨-, ev, hmem, y, hyid, hperm⟩
    · exact Or.inl h
    · rcases hev ev hmem with ⟨-, g, hg, hcg⟩ | ⟨hp, rfl, hs⟩ | ⟨-, hoc⟩
      · rcases c5Event_some hcg with ⟨-, rfl⟩ | ⟨hgk, rfl⟩ | ⟨hgk, rfl⟩
        · rcases hperm with ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ <;> kind_contra hk
        · rcases hperm with ⟨-, hid, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩
          · exact Or.inr (Or.inl ⟨g, hg, Or.inl ⟨hgk, hid.trans hyid⟩⟩)
          · kind_contra hk
          · kind_contra hk
        · rcases hperm with ⟨hk, -⟩ | ⟨-, hid, -⟩ | ⟨hk, -⟩
          · kind_contra hk
          · exact Or.inr (Or.inl ⟨g, hg, Or.inr ⟨hgk, hid.trans hyid⟩⟩)
          · kind_contra hk
      · rcases hperm with ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, hr, -⟩
        · rcases hs with h | h | h <;> rw [hk] at h <;> exact absurd h (by decide)
        · rcases hs with h | h | h <;> rw [hk] at h <;> exact absurd h (by decide)
        · exact Or.inr (Or.inr ⟨hp, hk, hr.trans hyid⟩)
      · rcases hperm with ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ <;> rw [hk] at hoc <;> exact absurd hoc (by decide)

/-- An open workflow notice can leave only at its matching carried-notice event or a valid
withdrawal. The present workflow core emits neither a Close nor a Moot of a notice. -/
theorem workflow_notice_kept : WorkflowNoticeKept stepWorkflow := by
  intro l s e id x hinv hn hx
  rcases (workflow_obligation_kept l s e hinv id x hx).2 with h | hend | hcarried
  · exact Or.inl h
  · exact False.elim (workflow_no_notice_end s e id hn hend)
  · exact Or.inr (Or.inl hcarried)

/-- A carried event of a held notice ends it, even before an owner or controller was told. -/
theorem workflow_notice_carried : WorkflowNoticeCarried stepWorkflow := by
  intro l s at_ id x hn hx
  have htable :
      find? id (stepTable l s.table (noticeCarriedEvent at_ id)).1.entries = none := by
    apply notice_carried_ends
    all_goals first | assumption | rfl
  rw [route_table l s (workflowTableEvent (noticeCarriedEvent at_ id)) rfl]
  change find? id (table l ⟨s, []⟩ (noticeCarriedEvent at_ id)).s.table.entries = none
  rcases table_cases l ⟨s, []⟩ (noticeCarriedEvent at_ id) with
    ⟨hnot, _⟩ | ⟨_, _, htableRoute⟩ | ⟨_, hk, _⟩
  · exact False.elim (hnot (Or.inr (Or.inl rfl)))
  · rw [htableRoute]
    exact htable
  · simp [noticeCarriedEvent] at hk

theorem stepTable_ownerCheck (l : Limits) (t : Table) (at_ : Time) (ref : ID) :
    stepTable l t (ownerCheckEvent at_ ref) = stepOwnerCheck t ref := by
  simp [stepTable, ownerCheckEvent]

theorem ownerCheck_notice (t : Table) (ref : ID) (y : Entry) (hy : find? ref t.entries = some y)
    (hdue : y.workDue = true) (htold : y.ownerTold = false) :
    (stepOwnerCheck t ref).2 = [{ id := t.lastEffect + 1, kind := "owner_notice", ref, to := y.owner }] := by
  unfold stepOwnerCheck
  simp [hy, hdue, htold, emit]

theorem ownerCheck_none (t : Table) (ref : ID) (y : Entry) (hy : find? ref t.entries = some y)
    (htold : y.ownerTold = true) : (stepOwnerCheck t ref).2 = [] := by
  unfold stepOwnerCheck
  simp [hy, htold]

/-- After the step of a work point, its entry is due. -/
theorem due_after (l : Limits) (t : Table) (e : TableEvent) (x : Entry) (hx : find? e.ref t.entries = some x)
    (heq : stepTable l t e =
      emit { t with entries := put e.ref { x with workDue := true } t.entries } [] { kind := "work_point", ref := e.ref }) :
    find? e.ref (stepTable l t e).1.entries = some { x with workDue := true } := by
  rw [heq]
  exact find?_put_same (x' := { x with workDue := true }) (find?_id (x := x) hx) hx

/-- An Open, Close or Moot leaves the entry of `ref` as it was, removes it as a Close or Moot of it,
or makes one that is not due where none was. -/
theorem c5_step_entry (l : Limits) (t : Table) (ev : TableEvent) (ref : ID)
    (hk : ev.kind = "open" ∨ ev.kind = "close" ∨ ev.kind = "moot") :
    find? ref (stepTable l t ev).1.entries = find? ref t.entries ∨
    (find? ref (stepTable l t ev).1.entries = none ∧
      ((ev.kind = "close" ∧ closeID ev.close = ref) ∨ (ev.kind = "moot" ∧ mootID ev.moot = ref))) ∨
    (find? ref t.entries = none ∧
      ∃ z, find? ref (stepTable l t ev).1.entries = some z ∧ z.workDue = false) := by
  rcases step_cases l t ev with h | ⟨_, h⟩ | ⟨id0, x0, hx0, hperm, h⟩ | ⟨id0, _, _, h⟩ | ⟨hkp, _⟩ |
      ⟨hko, _⟩ | ⟨_, _, h⟩ | ⟨_, _, h⟩
  · exact Or.inl (by rw [h])
  · rw [h]
    rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, hent, -⟩
    · exact Or.inl (by rw [h'])
    · exact Or.inl (by rw [h']; rfl)
    · rw [hent]
      cases hy : find? ref t.entries with
      | some y => exact Or.inl (find?_append_some _ hy)
      | none =>
        cases hz : find? ref (t.entries ++ [newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_]) with
        | none => exact Or.inl rfl
        | some w =>
          rcases find?_append_cases _ hz with hw | rfl
          · rw [hy] at hw; cases hw
          · exact Or.inr (Or.inr ⟨rfl, _, rfl, rfl⟩)
  · rw [h, prune_entries]
    by_cases hid : id0 = ref
    · subst hid
      refine Or.inr (Or.inl ⟨find?_removeAll_same _ _, ?_⟩)
      have hxid := find?_id hx0
      rcases hperm with ⟨hkc, hc, -⟩ | ⟨hkm, hm, -⟩ | ⟨hkn, -⟩
      · exact Or.inl ⟨hkc, hc.trans hxid⟩
      · exact Or.inr ⟨hkm, hm.trans hxid⟩
      · rcases hk with h1 | h1 | h1 <;> rw [h1] at hkn <;> exact absurd hkn (by decide)
    · exact Or.inl (find?_removeAll_other hid _)
  · rw [h]
    rcases stepUnheld_cases t id0 with ⟨_, h'⟩ | ⟨_, h'⟩
    · exact Or.inl (by rw [h'])
    · exact Or.inl (by rw [h']; rfl)
  · rcases hk with h1 | h1 | h1 <;> rw [h1] at hkp <;> exact absurd hkp (by decide)
  · rcases hk with h1 | h1 | h1 <;> rw [h1] at hko <;> exact absurd hko (by decide)
  · exact Or.inl (by rw [h]; rfl)
  · exact Or.inl (by rw [h]; rfl)

/-- Through Opens, Closes and Moots an entry stays as it was unless one of them is a Close or Moot
of it. -/
theorem c5_run_keep (l : Limits) (ref : ID) (y : Entry) : ∀ (evs : List TableEvent) (t : Table),
    (∀ ev ∈ evs, ev.kind = "open" ∨ ev.kind = "close" ∨ ev.kind = "moot") →
    find? ref t.entries = some y →
    find? ref (runOf stepTable l t evs).entries = some y ∨
      ∃ ev ∈ evs, (ev.kind = "close" ∧ closeID ev.close = ref) ∨ (ev.kind = "moot" ∧ mootID ev.moot = ref)
  | [], _, _, hy => Or.inl hy
  | ev :: es, t, hk, hy => by
    rcases c5_step_entry l t ev ref (hk ev List.mem_cons_self) with h | ⟨-, h⟩ | ⟨hn, -⟩
    · rcases c5_run_keep l ref y es _ (fun e he => hk e (List.mem_cons_of_mem _ he)) (h.trans hy) with
        h' | ⟨e, he, h'⟩
      · exact Or.inl h'
      · exact Or.inr ⟨e, List.mem_cons_of_mem _ he, h'⟩
    · exact Or.inr ⟨ev, List.mem_cons_self, h⟩
    · rw [hy] at hn; cases hn

/-- Opens, Closes and Moots make no entry due: a due entry after them was there before them. -/
theorem c5_run_due (l : Limits) (ref : ID) (z : Entry) : ∀ (evs : List TableEvent) (t : Table),
    (∀ ev ∈ evs, ev.kind = "open" ∨ ev.kind = "close" ∨ ev.kind = "moot") →
    find? ref (runOf stepTable l t evs).entries = some z → z.workDue = true → find? ref t.entries = some z
  | [], _, _, hz, _ => hz
  | ev :: es, t, hk, hz, hd => by
    have h1 := c5_run_due l ref z es _ (fun e he => hk e (List.mem_cons_of_mem _ he)) hz hd
    rcases c5_step_entry l t ev ref (hk ev List.mem_cons_self) with h | ⟨hn, -⟩ | ⟨-, w, hw, hwd⟩
    · rw [h] at h1; exact h1
    · rw [hn] at h1; cases h1
    · rw [hw] at h1
      obtain rfl := Option.some.inj h1
      rw [hwd] at hd; cases hd

theorem c5Events_kind {at_ : Time} {effs : List Workflow.Effect} :
    ∀ ev ∈ effs.filterMap (c5Event at_), ev.kind = "open" ∨ ev.kind = "close" ∨ ev.kind = "moot" := by
  intro ev hev
  obtain ⟨g, -, hc⟩ := List.mem_filterMap.mp hev
  rcases c5Event_some hc with ⟨-, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩
  · exact Or.inl rfl
  · exact Or.inr (Or.inl rfl)
  · exact Or.inr (Or.inr rfl)

theorem workflow_owner_told_at_check : WorkflowOwnerTold stepWorkflow := by
  intro l s e
  refine ⟨?_, ?_⟩
  · intro x hp hk hpw hx hat hdue htold
    rw [route_table l s e hp]
    rcases table_cases l ⟨s, []⟩ e.table with ⟨hn, _⟩ | ⟨-, hw, _⟩ | ⟨x', -, -, hx', -, -, heq, he⟩
    · exact absurd (Or.inl hk) hn
    · exfalso
      have heq : stepPoint s.table e.table.at_ e.table.ref e.table.point =
          emit { s.table with entries := put e.table.ref { x with workDue := true } s.table.entries } []
            { kind := "work_point", ref := e.table.ref } := by
        unfold stepPoint; rw [hx]; exact ite_eq_left ⟨hpw, hat, hdue⟩
      exact hw { id := s.table.lastEffect + 1, kind := "work_point", ref := e.table.ref }
        (by simp only; rw [stepTable_point l _ _ hk, heq]; simp [emit]) rfl
    · simp only at hx' heq he
      rw [hx] at hx'
      obtain rfl := Option.some.inj hx'
      have hr : reachesWork s.table e.table = true := (reachesWork_iff _ _).2 ⟨hk, hpw, x, hx, hat, hdue⟩
      have hPF : Follows l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
          (pointRoute l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩ e.table.at_ e.table.ref)
          ((pointAnswer s e.table.at_ e.table.ref).filterMap (c5Event e.table.at_)) :=
        pointRoute_follows l _ _ _
      rcases c5_run_keep l e.table.ref _ ((pointAnswer s e.table.at_ e.table.ref).filterMap
          (c5Event e.table.at_)) _ c5Events_kind (due_after l s.table e.table x hx heq) with
        hkeep | ⟨ev, hev, hends⟩
      · left
        have hy : find? e.table.ref (pointRoute l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
            e.table.at_ e.table.ref).s.table.entries = some { x with workDue := true } := by
          rw [hPF.1]; exact hkeep
        have hnot := ownerCheck_notice _ _ _ hy rfl htold
        rw [he]
        simp only [give]
        rw [stepTable_ownerCheck, hnot]
        simp [ofTable]
      · right
        obtain ⟨g, hg, hcg⟩ := List.mem_filterMap.mp hev
        refine ⟨g, by rw [(answer_point hp hr).1]; exact hg, ?_⟩
        rcases c5Event_some hcg with ⟨-, rfl⟩ | ⟨hgk, rfl⟩ | ⟨hgk, rfl⟩
        · rcases hends with ⟨hko, -⟩ | ⟨hko, -⟩ <;> simp [openEvent] at hko
        · rcases hends with ⟨-, hid⟩ | ⟨hko, -⟩
          · exact Or.inl ⟨hgk, by simpa [closeEvent] using hid⟩
          · simp [closeEvent] at hko
        · rcases hends with ⟨hko, -⟩ | ⟨-, hid⟩
          · simp [mootEvent] at hko
          · exact Or.inr ⟨hgk, by simpa [mootEvent] using hid⟩
  · intro f hf hpt hk
    by_cases hw : e.part = partWorkflow
    · have hF := route_workflow l s e hw
      rcases hF.2 f hf with h | h | ⟨-, t, ev, hmem, ha⟩
      · simp at h
      · rw [h] at hpt; exact absurd hpt.symm partTable_ne
      · obtain ⟨hoc, -⟩ := owner_notice_from_check l t ev f.table ha hk
        obtain ⟨g, -, hc⟩ := List.mem_filterMap.mp hmem
        rcases c5Event_some hc with ⟨-, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩ <;> kind_contra hoc
    by_cases ht : e.part = partTable
    · rw [route_table l s e ht] at hf
      rcases table_cases l ⟨s, []⟩ e.table with ⟨_, h⟩ | ⟨hs, -, h⟩ | ⟨x, hkp, hp, hx, hat, hdue, heq, he⟩
      · rw [h] at hf; simp at hf
      · rw [h] at hf
        simp only [List.nil_append, List.mem_map] at hf
        obtain ⟨a, ha, rfl⟩ := hf
        obtain ⟨hoc, -⟩ := owner_notice_from_check l _ _ a ha hk
        rcases hs with h | h | h <;> rw [hoc] at h <;> exact absurd h (by decide)
      · simp only at hx heq he
        rw [he] at hf
        have hPF : Follows l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
            (pointRoute l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩ e.table.at_ e.table.ref)
            ((pointAnswer s e.table.at_ e.table.ref).filterMap (c5Event e.table.at_)) :=
          pointRoute_follows l _ _ _
        simp only [give, List.mem_append, List.mem_map] at hf
        rcases hf with hf | ⟨a, ha, rfl⟩
        · rcases hPF.2 f hf with h | h | ⟨-, t, ev, hmem, ha⟩
          · simp at h
          · rw [h] at hpt; exact absurd hpt.symm partTable_ne
          · obtain ⟨hoc, -⟩ := owner_notice_from_check l t ev f.table ha hk
            obtain ⟨g, -, hc⟩ := List.mem_filterMap.mp hmem
            rcases c5Event_some hc with ⟨-, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩ <;> kind_contra hoc
        · obtain ⟨-, hrefa, y, hy, hyd⟩ := owner_notice_from_check l _ _ a ha hk
          have hyP : find? e.table.ref (pointRoute l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
              e.table.at_ e.table.ref).s.table.entries = some y := by
            rw [← hrefa] at hy; exact hy
          have hyR := hyP
          rw [hPF.1] at hyR
          have hyT := c5_run_due l e.table.ref y _ _ c5Events_kind hyR hyd
          rw [due_after l s.table e.table x hx heq] at hyT
          obtain rfl := Option.some.inj hyT
          rw [stepTable_ownerCheck] at ha
          cases htold : x.ownerTold
          · rw [ownerCheck_notice _ _ _ hyP rfl htold] at ha
            rw [List.mem_singleton.mp ha]
            exact ⟨ht, hkp, hp, rfl, x, hx, hat, hdue, rfl⟩
          · rw [ownerCheck_none _ _ _ hyP htold] at ha
            simp at ha
    · rw [route_other l s e hw ht] at hf
      simp at hf

theorem workflow_outage_item_holds : WorkflowOutageHolds stepWorkflow := by
  intro l s e hinv
  refine ⟨?_, ?_⟩
  · obtain ⟨evs, hF, -⟩ := route_follows l s e
    have ht := hF.1
    simp only at ht
    rw [ht]
    exact outage_inv_run l evs _ hinv
  · intro x hp hk hpo hx hat
    rw [route_table l s e hp]
    rcases table_cases l ⟨s, []⟩ e.table with ⟨hn, _⟩ | ⟨-, -, h⟩ | ⟨x', -, hpw, -⟩
    · exact absurd (Or.inl hk) hn
    · rw [h]
      obtain ⟨x1, hx1, hne, heq⟩ := joins_at_outage_point l s.table e.table x hinv hk hpo hx hat
      obtain ⟨x2, hx2, hfix, -⟩ := outage_point_lands l s.table e.table x hk hpo hx hat
      rw [hx1] at hx2
      obtain rfl := Option.some.inj hx2
      exact ⟨x1, hx1, hfix, hne, heq⟩
    · rw [hpo] at hpw; simp [pointOutage, pointWork] at hpw

/-! ## Coverage: each statement's cases occur in a routed step -/

namespace WorkflowWitness

open Workflow

def stepOf (p : Phase) (role claim : String) (implements : Bool) : LineStep :=
  { (default : LineStep) with phase := p, role, claim, implements }

def run (place : Int64) (role claim : String) : Run :=
  { (default : Run) with task := "a", place, role, claim, entry := 1, given := true }

/-- Issue L-7 with task `a` (planning, implementing, testing) standing at `place`, each step to it
entered once. -/
def issueAt (place : Int64) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2" },
    tasks := [{ (default : Task) with
                id := "a", «at» := place, state := TaskRunning,
                line := [stepOf Planning Planner "p" false, stepOf Implementing Implementer "i" true,
                         stepOf Testing Tester "t" false] }],
    runs := [run 1 Planner "p", run 2 Implementer "i", run 3 Tester "t"].take place.toNatClampNeg }

/-- The report of `role`'s claim on entry 1, its handoff record written where it has a body. -/
def reportOf (role claim verdict body : String) : Report :=
  { (default : Report) with
    key := role ++ "-1", claim, role, task := "a", generation := 3, serving := 3, entry := 1,
    commit := "h2", verdict, body, write := if body = "" then WriteNone else WriteWritten,
    record := "rec", version := 1, session := "s" }

/-- The implementer's task owed at place 2, entry 1, by effect 9. -/
def owedImplementer : Owed :=
  { effect := 9, claim := "i", task := "a", place := 2, role := Implementer, entry := 1 }

/-- Issue L-7 with task `b` at an auditor's step that no implementing step comes before. -/
def auditing : State :=
  { issueAt 1 with
    tasks := [{ (default : Task) with
                id := "b", «at» := 1, state := TaskRunning,
                line := [stepOf StepPhase "auditor" "x" false, stepOf Implementing Implementer "i" true] }],
    runs := [{ (default : Run) with
               task := "b", place := 1, role := "auditor", claim := "x", entry := 1, given := true }] }

def auditorFail : Report :=
  { (default : Report) with
    key := "x-fail", claim := "x", role := "auditor", task := "b", generation := 3, serving := 3,
    entry := 1, commit := "h2", verdict := VerdictFail }

/-- The obligation of the implementer's task owed at place 2 of task `a` of issue L-7, entry 1, by
effect 9. -/
def owedID : ID := ⟨ObligationStep, subjectOf "L-7" "a" 2 Implementer 1, 9⟩

/-- The table holding that obligation, opened at 100 under the default limits: its work point is at
120100. -/
def owedTable : Table :=
  (stepTable defaultLimits Table.empty
    (openEvent 100 ⟨owedID.kind, owedID.subject, owedID.episode, "L-1/architect", DeliverBound, 0⟩)).1

theorem owedTable_inv : Inv owedTable := inv_step _ _ _ inv_empty

/-- Issue L-7 at planning, which the planner's pass moves on. -/
def opening : WorkflowState := ⟨Table.empty, [issueAt 1]⟩

/-- Issue L-7 at an auditor's step with no implementing step before it, which its fail stops. -/
def stopping : WorkflowState := ⟨Table.empty, [auditing]⟩

/-- Issue L-7 at testing, the implementer's task still owed, which the tester's fail supersedes. -/
def superseding : WorkflowState := ⟨owedTable, [{ issueAt 3 with owed := [owedImplementer] }]⟩

/-- Issue L-7 at implementing, its task owed, which a delivery closes. -/
def delivering : WorkflowState := ⟨owedTable, [{ issueAt 2 with owed := [owedImplementer] }]⟩

def passed : WorkflowEvent := workflowCoreEvent "L-7" (NewReport 200 (reportOf Planner "p" "" "{}"))
def stopped : WorkflowEvent := workflowCoreEvent "L-7" (NewReport 200 auditorFail)
def failed : WorkflowEvent := workflowCoreEvent "L-7" (NewReport 200 (reportOf Tester "t" VerdictFail "{}"))
def delivered : WorkflowEvent := workflowCoreEvent "L-7" (NewDelivered 300 9)
def workDue : WorkflowEvent := workflowTableEvent (pointEvent 120100 owedID pointWork)
/-- The outage point event of the implementer's obligation, at its outage point. -/
def outageDue : WorkflowEvent := workflowTableEvent (pointEvent 3880100 owedID pointOutage)


/-- The notice opened by the auditor's stopped task. -/
def noticeOpened : WorkflowState := (stepWorkflow defaultLimits stopping stopped).1
def noticeRef : ID := (noticeOpened.table.entries.headD default).id

/-- The work point tells the notice's owner; the later carried event may then remove it. -/
def noticeWork : WorkflowEvent := workflowTableEvent (pointEvent 900200 noticeRef pointWork)
def noticeTold : WorkflowState := (stepWorkflow defaultLimits noticeOpened noticeWork).1
def noticeCarried : WorkflowEvent := workflowTableEvent (noticeCarriedEvent 900201 noticeRef)
def anotherNoticeCarried : WorkflowEvent :=
  workflowTableEvent (noticeCarriedEvent 900201 { noticeRef with episode := noticeRef.episode + 1 })

/-- A held notice followed by a planner's pass, which emits a workflow notice effect. -/
def noticePublishState : WorkflowState := { noticeOpened with issues := opening.issues }

end WorkflowWitness

open WorkflowWitness in
/-- A planner's pass makes the implementer's step obligation, and a stop makes its notice
obligation, each created at the report's time with the work point of its bound; each is the only
Open of its kind and subject in its answer, above the empty table's Highest. -/
theorem workflow_obligation_created_coverage :
    (stepWorkflow defaultLimits opening passed).1.table.entries.map
        (fun x => (x.id.kind, x.created, x.workPoint, x.owner)) = [("step", 200, 120200, "L-1/architect")] ∧
    (stepWorkflow defaultLimits stopping stopped).1.table.entries.map
        (fun x => (x.id.kind, x.created, x.workPoint, x.owner)) = [("notice", 200, 900200, "L-1/architect")] ∧
    ((coreAnswer opening passed).filter (·.kind == Workflow.EffectOpen)).map
        (fun f => (above opening.table.highest (openID f.open),
          (coreAnswer opening passed).countP (opensOf f.open.kind f.open.subject))) = [(true, 1)] ∧
    ((coreAnswer stopping stopped).filter (·.kind == Workflow.EffectOpen)).map
        (fun f => (above stopping.table.highest (openID f.open),
          (coreAnswer stopping stopped).countP (opensOf f.open.kind f.open.subject))) = [(true, 1)] := by
  decide

open WorkflowWitness Workflow in
/-- A tester's fail withdraws the implementer's task it supersedes, and a delivery closes it; either
way the obligation leaves the table. -/
theorem workflow_obligation_kept_coverage :
    find? owedID owedTable.entries ≠ none ∧
    (coreAnswer superseding failed).any
      (fun f => f.kind == EffectMoot && f.moot.by_ == Core.EntrySuperseded && mootID f.moot == owedID) = true ∧
    find? owedID (stepWorkflow defaultLimits superseding failed).1.table.entries = none ∧
    (coreAnswer delivering delivered).any (fun f => f.kind == EffectClose && closeID f.close == owedID) = true ∧
    find? owedID (stepWorkflow defaultLimits delivering delivered).1.table.entries = none := by
  decide

open WorkflowWitness in
/-- The work point of the implementer's obligation tells its owner. -/
theorem workflow_owner_told_at_check_coverage :
    (stepWorkflow defaultLimits delivering workDue).2.map (fun f => (f.part, f.table.kind, f.table.ref, f.table.to)) =
      [(partTable, "owner_notice", owedID, "L-1/architect")] := by
  decide

open WorkflowWitness in
/-- The implementer's obligation, in no outage item, reaches its outage point; at the outage point
event it joins the open item. -/
theorem workflow_outage_item_holds_coverage :
    (find? owedID delivering.table.entries).map (fun x => (x.outagePoint, x.outage)) = some (3880100, 0) ∧
    (find? owedID (stepWorkflow defaultLimits delivering outageDue).1.table.entries).map
      (fun x => decide (x.outage ≠ 0) && x.outage == (stepWorkflow defaultLimits delivering outageDue).1.table.outage) =
      some true := by
  decide

open WorkflowWitness in
/-- The notice is open, and a matching carried event removes it even before escalation. A work
point can instead tell its owner; a different identity's carried event then leaves it present. -/
theorem workflow_notice_kept_coverage :
    noticeRef.kind = Workflow.ObligationNotice ∧
    (find? noticeRef noticeOpened.table.entries).map (fun x => (x.ownerTold, x.controllerTold)) =
      some (false, false) ∧
    find? noticeRef (stepWorkflow defaultLimits noticeOpened noticeCarried).1.table.entries = none ∧
    (find? noticeRef noticeTold.table.entries).map (·.ownerTold) = some true ∧
    find? noticeRef (stepWorkflow defaultLimits noticeTold noticeCarried).1.table.entries = none ∧
    (find? noticeRef (stepWorkflow defaultLimits noticeTold anotherNoticeCarried).1.table.entries).isSome = true := by
  decide +kernel

/-- info: 'Daemon.workflow_notice_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_notice_kept
/-- info: 'Daemon.workflow_notice_carried' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_notice_carried
/-- info: 'Daemon.workflow_no_notice_end' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_no_notice_end
/-- info: 'Daemon.workflow_notice_kept_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_notice_kept_coverage

/-! ## The axioms check: `lake build` fails when a theorem rests on any other axiom -/

/-- info: 'Daemon.workflow_obligation_created' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_obligation_created
/-- info: 'Daemon.workflow_obligation_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_obligation_kept
/-- info: 'Daemon.workflow_owner_told_at_check' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_owner_told_at_check
/-- info: 'Daemon.workflow_keeps_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_keeps_inv
/-- info: 'Daemon.workflow_obligation_created_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_obligation_created_coverage
/-- info: 'Daemon.workflow_obligation_kept_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_obligation_kept_coverage
/--
info: 'Daemon.workflow_owner_told_at_check_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workflow_owner_told_at_check_coverage
/-- info: 'Daemon.workflow_outage_item_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_outage_item_holds
/--
info: 'Daemon.workflow_outage_item_holds_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workflow_outage_item_holds_coverage

end Daemon
