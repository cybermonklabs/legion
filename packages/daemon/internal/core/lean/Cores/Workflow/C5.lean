import Cores.Workflow.C5Frames
import Cores.Workflow.C5Reach
import Cores.Workflow.AgentWaitRules
import Cores.Workflow.PullRequestMergeWitness
import Cores.Workflow.Rows.InputsOf
import Cores.Workflow.EntryZeroRuns

/-!
# Contract C5 over the workflow core: an obligation opened once, closed at its outcome, mooted at its withdrawal

The workflow core's part of contract C5, five statements over `Workflow.step`, each for every state
and every event:

- (a) `open_once`: each triggering event emits `Open` once. Every non-resent `owe_task` or
  `owe_entry` effect is followed at once by one `Open` of kind `step` whose subject is the owed run's
  `<issue>/<task>/<place>/<role>/<entry>`, episode the owe effect's id, owner `s.owner` (the issue's
  architect), work limit `DeliverBound`, until 0. Every `await_agent` (a busy agent holds the entry's
  start) is followed at once by one `Open` of kind `start`, subject
  `<issue>/<task>/<place>/<role>/agent-wait`, episode the await's id, work limit `StartBound`. No other
  `Open` is emitted: each `Open` follows its trigger at once. A resent owe does not open another
  obligation. A report the step takes spends its key: `applied` holds it with its body after, which the runner reads
  to answer the same report again with no step (the copy has no rule for a key `applied` holds: `Workflow.report`).
- (a) `refused_again_opens_nothing`: a report the step refuses without spending its key (rules 3, 4,
  7, 8a, 8b, 8c, 14 to 16, a `returnTo` below 0, a merger's report of no run or its receipt's repeat), sent again, opens
  nothing. 8c owes the current entry's task the first time; on a repeat it resends the owe without
  opening another obligation.
- (b) `close_only_at_outcome`: a `Close` of kind `step` is emitted only for an owed task in `s.owed`,
  with outcome `delivered` only on a delivered event naming its effect, and `advanced` only on a taken
  report of that task's run. A `Close` of kind `start` has outcome `started` and names, by episode and
  subject, a start open in the input state or held earlier in the step (`NamesStart`), only at an
  agent-available fact of the state's generation or at that start's work point.
- (c) `moot_only_at_withdrawal`: a `Moot` comes only at a withdrawing event (a report, a pull request
  event, an agent-available fact, a held start's work point, an `AwaitAgent`,
  a `Settle` or a `SettleStart`). A `Moot` of kind `step` names a task owed before the step or
  by an owe effect in it, by `Core.EntrySuperseded` where the step owes the task's place and role again or holds
  its start (`await_agent`), each only where the event enters that task at that place (`MergeEntered`) and that
  role is the role of the input task's step there (`C5Frames.RoleNamed`); asks it to rejoin, only at an event
  that runs the settle pass (`C5Frames.JoinedByEvent`; whom that pass rejoins, the settle statement fixes at a
  `Settle` of a state whose task ids are distinct, and the report statement states at a report); takes its
  merge at a merging step of
  that role, or enters a merge place after the pull request merged into the issue base, each only where the
  event enters that task at that place; or by `Core.RunEnd` where a `Settle` or `SettleStart` ends its run, or a
  report or a pull request event that settles a group of joined steps ends the run of a member it runs again, a
  `stopped` `end_step` of its task, role and entry above 0 (`RunEnded`; by the input rule
  `C5Frames.RunEntryNamesRun` they name that run alone). A `Moot` of kind `start` names an open start
  (`NamesStart`) that the event withdraws (`StartWithdrawn`), by its word: an agent-available fact of the state's
  generation that finds the start stale by that word
  (`staleWait`, the rule `AgentWaitRules` shares with `Proofs.lean`), or a new entry of its task where the event
  enters it (`EnteredAgain`; `NoStop`: no step stops a task), an entry at a group of acceptance steps alone included
  (`AcceptanceGroupEntry`, which owes and holds no start), by `RunEnd` where the start is of a prior generation.
- (d) `work_point_closes_nothing`: a work point of any kind but a held start's (a step's delivery) changes
  nothing and emits nothing; the work point of a held start closes only that start, `started`.
- At a run's end: the run-end pass of a `Settle` and of a `SettleStart` (`endOverRuns_pass`) appends only
  step moots by run end and `stopped` `end_step`s, owes nothing, and leaves no task owed for a run it
  ended. A `SettleStart` is that pass alone (`settle_start_only_ends`: it owes, opens and closes nothing;
  `settle_start_leaves_nothing_owed`).
- At an `AwaitAgent`: it opens at most one obligation, a start for the issue's architect with the start
  bound (`await_agent_opens_one_start`); where a valid held start of that task, place and generation
  stands, it changes nothing (`await_agent_held_changes_nothing`).

Each statement is a `def` over a step function, so a planted fault refutes it: `Faults/OpenTwice.lean`,
`Faults/CloseEarly.lean`, `Faults/MootAnyBy.lean`, `Faults/WorkPointCloses.lean`, `Faults/OweAgain.lean`,
`Faults/OpenOnResend.lean`, `Faults/StartPointClosesOther.lean`,
`Faults/StartMootUnwithdrawn.lean`, `Faults/MootUnentered.lean`, `Faults/SettleStartOpens.lean`,
`Faults/RunEndLeavesOwed.lean` and `Faults/AwaitAgentAgain.lean`.

The proof shows that every stepping the step passes through is `Ok`: the issue, its owner, the applied
keys and the generation kept, every owed task owed before the step or by an owe effect of it, every held
start open, and the effects so far `Good`, (a) to (c) on their own. `ok_step` proves a helper keeps `Ok`
by the head of each term of its body; the places a helper withdraws tasks (`enterReady`, a busy entry's
`waitAgent`, `rejoinAttester`) and the one place it rewrites an emitted owe (`returnAttested`) have their own
lemmas. An entry moots its task's held starts before it emits the owe or the `await_agent` that withdraws them:
between the two the stepping is `Pending`, and the block's lemma checks the cause in its tail. The held start's
loops are proved by `forIn_inv`.
-/

namespace Workflow

-- One list of `simp` facts unfolds `report` along every path of a case; each path uses part of it.
set_option linter.unusedSimpArgs false

variable {s : State} {e : Event} {A : List Applied}

/-! ## C5's words -/

/-- The subject of a busy agent's held start (`doc.go`): `<issue>/<task>/<place>/<role>/agent-wait`. -/
def startSubject (issue task : String) (place : Int64) (role : String) : String :=
  s!"{issue}/{task}/{place}/{role}/agent-wait"

def expects (s : State) (f : Effect) : Option Core.Open :=
  if (f.kind = EffectOweTask ∨ f.kind = EffectOweEntry) ∧ f.owe.resent = false then
    some { kind := ObligationStep, subject := subjectOf s.issue f.owe.task f.owe.place f.owe.role f.owe.entry,
           episode := f.id, owner := s.owner, workLimit := Core.DeliverBound, «until» := 0 }
  else if f.kind = EffectAwaitAgent then
    some { kind := "start", subject := startSubject s.issue f.owe.task f.owe.place f.owe.role, episode := f.id,
           owner := s.owner, workLimit := Core.StartBound, «until» := 0 }
  else none

/-- `o` is owed by an owe effect of `effs`: the effect whose id is `o`'s, owing `o`'s run to `o`'s claim. -/
def OwedBy (effs : List Effect) (o : Owed) : Prop :=
  ∃ g ∈ effs, (g.kind = EffectOweTask ∨ g.kind = EffectOweEntry) ∧ g.owe.resent = false ∧
    g.id = o.effect ∧ g.owe.claim = o.claim ∧ g.owe.task = o.task ∧ g.owe.place = o.place ∧
    g.owe.role = o.role ∧ g.owe.entry = o.entry

/-- `w0` and `w` name the same held start: its episode, task, place, role and generation. -/
def SameStart (w0 w : AgentWaiter) : Prop :=
  w0.episode = w.episode ∧ w0.task = w.task ∧ w0.place = w.place ∧ w0.role = w.role ∧ w0.generation = w.generation

/-- `w`'s start is held by an `await_agent` of `effs`, the effect whose id is its episode. -/
def HeldIn (effs : List Effect) (w : AgentWaiter) : Prop :=
  ∃ g ∈ effs, g.kind = EffectAwaitAgent ∧ g.id = w.episode ∧ g.owe.task = w.task ∧ g.owe.place = w.place ∧
    g.owe.role = w.role ∧ g.agentWait.generation = w.generation

/-- `w`'s start is open: held in the input state, or held by an `await_agent` of the step. -/
def StartOpen (s : State) (effs : List Effect) (w : AgentWaiter) : Prop :=
  (∃ w0 ∈ s.agentWaiters, SameStart w0 w) ∨ HeldIn effs w

/-- `f` names the held start `w`, open in the input state or held earlier in the step, by its episode
and its subject. -/
def NamesStart (s : State) (effs : List Effect) (episode : Core.EffectID) (subject : String) (w : AgentWaiter) :
    Prop :=
  w.episode ≠ 0 ∧ (w ∈ s.agentWaiters ∨ HeldIn effs w) ∧ episode = w.episode ∧
    subject = startSubject s.issue w.task w.place w.role

/-- A step close names a task owed before the step, by its outcome: `delivered` at its delivery, or `advanced` at a
report taken as the state it is read against reads it (`C5Frames.ReadState`: a member's report at the member's
place) of the run that task is owed for there. -/
def StepCloseOK (s : State) (e : Event) (f : Effect) : Prop :=
  ∃ o ∈ s.owed,
    f.close = { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
                episode := o.effect, outcome := f.close.outcome } ∧
    (f.close.outcome = Core.Delivered ∧ e.kind = EventDelivered ∧ o.effect = e.effect ∨
     f.close.outcome = Core.Advanced ∧ e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∧
       runMatch (C5Frames.ReadState s e.report) e.report o = true)

/-- The events at which a held start can end in `started`: an agent-available fact of the state's
generation, the start's own work point, or an event that settles the group of joined steps its member stands in (a
member's report, the own pull request's event of its task), where the start is a member's held start of a task that
stands at that group (`memberStanding`): a member's report frees its agent, and a member that waited for that agent
starts in the same step (`startWaitingMembers`, `Step.lean:466-480`, from `settleGroup`; Go `startWaitingMembers`,
`packages/daemon/internal/core/workflow/group.go:365`, from `settleGroup`, `group.go:549`). `member_start_at_report_witness`
is such a start, and `member_start_at_report_control` one that stays held while its agent is busy. -/
def StartsAt (s : State) (e : Event) (episode : Core.EffectID) (subject : String) : Prop :=
  e.kind = EventAgentAvailable ∧ e.agentGeneration = s.generation ∨
    e.kind = EventWorkPoint ∧ e.point.kind = "start" ∧ e.point.episode = episode ∧ e.point.subject = subject ∨
    (e.kind = EventReport ∨ e.kind = EventPullRequest) ∧ ∃ w ∈ s.agentWaiters, w.episode = episode ∧
      ∃ t ∈ s.tasks, t.id = w.task ∧ memberStanding t w.place = true

/-- A member's held start of a task of the input, read at an event that settles its group: the start can end
`started` there (`StartsAt`'s third case, `startWaitingMembers`). -/
theorem startsAt_member {s : State} {e : Event} {w w0 : AgentWaiter} {T : Task} {subject : String}
    (hk : e.kind = EventReport ∨ e.kind = EventPullRequest) (hw0 : w0 ∈ s.agentWaiters) (hsame : SameStart w0 w)
    (hT : T ∈ s.tasks) (hid : T.id = w.task) (hms : memberStanding T w.place = true) :
    StartsAt s e w.episode subject :=
  Or.inr (Or.inr ⟨hk, w0, hw0, hsame.1, T, hT, hsame.2.1 ▸ hid, hsame.2.2.1 ▸ hms⟩)

/-- A start ends `started` only as an open start, at an event that can start it. -/
def StartCloseOK (s : State) (e : Event) (effs : List Effect) (f : Effect) : Prop :=
  f.close.kind = "start" ∧ f.close.outcome = Core.Started ∧
    ∃ w, NamesStart s effs f.close.episode f.close.subject w ∧ StartsAt s e w.episode f.close.subject

def CloseOK (s : State) (e : Event) (effs : List Effect) (f : Effect) : Prop :=
  StepCloseOK s e f ∨ StartCloseOK s e effs f

/-- The step takes the merge of `o`'s task, place and role, and that place is a merging step of that role in the
input. -/
def MergeTakeCause (s : State) (effs : List Effect) (o : Owed) : Prop :=
  (∃ g ∈ effs, g.kind = EffectTakeMerge ∧ g.step.task = o.task ∧ g.step.place = o.place ∧ g.step.role = o.role) ∧
    ∃ t ∈ s.tasks, t.id = o.task ∧ (stepAt t o.place).1.phase = Merging ∧ (stepAt t o.place).1.role = o.role

def EventPull (s : State) (e : Event) : PullRequest :=
  if e.kind == EventPullRequest && e.pullRequest.own then e.pullRequest.pullRequest else s.pullRequest

/-- The move of `o`'s task into its merge at `o`'s place, whose step is of `o`'s role, finds the task's own pull
request merged into another issue's branch (the input task's `pullState` and `pullMergedIntoIssueBase`, which no step
writes): the move enters the merge with nothing owed. The move reads the moving task's own pull request, never the
event's (`enterReady`, LEGION's decision of 2026-12-18 01:51Z). -/
def MergeBaseCause (s : State) (_e : Event) (o : Owed) : Prop :=
  ∃ t ∈ s.tasks, t.id = o.task ∧ t.pullState = PullRequestMerged ∧ t.pullMergedIntoIssueBase = true ∧
    (stepAt t o.place).1.phase = Merging ∧ (stepAt t o.place).1.role = o.role

/-- The event enters `task` at `place` (`C5Frames.EnteredByEvent`), or at a member of the group of joined steps it
enters (`C5Frames.GroupEntry`, CHECK's ruling of 2026-12-20 03:49Z), in a state whose tasks have distinct ids
(`C5Frames.DistinctTasks`, the workflow State's input contract). On a line that joins no step, a group entry is an entry
by the rules (`C5Frames.groupEntry_no_joins`). -/
def MergeEntered (s : State) (e : Event) (task : String) (place : Int64) : Prop :=
  C5Frames.DistinctTasks s → C5Frames.EnteredByEvent s e task place ∨ C5Frames.GroupEntry s e task place

/-- The step holds `o`'s task for its attestation at `o`'s place, whose step is of `o`'s role: the event would move
that task on from that place (`MergeEntered` at the place after it: a taken report's own task, the task a pull request
event reaches, a task a settle moves on), and the gate holds it there (LEGION, 2026-12-16 17:05Z: the attestation wait
withdraws the starts still owed at the task's place and role, as an entry does before it waits for an agent, since
the wait's release owes a fresh entry). -/
def AttestWaitCause (s : State) (e : Event) (o : Owed) : Prop :=
  MergeEntered s e o.task (o.place + 1) ∧ C5Frames.RoleNamed s o.task o.place o.role

/-- The step moves `o`'s task off `o`'s place: the event enters that task at another place (`C5Frames.EnteredByEvent`,
or a member of the group of joined steps it enters, `C5Frames.GroupEntry`), in a state whose tasks have distinct ids.
LEGION's decision of 2026-12-19 04:37:14Z (#10082 design row 3): an owe at a place is mooted, no longer wanted, in the
same step its task leaves that place by any move (a move on, a return to another place, an input's return), so no
obligation outlives its task's standing. -/
def LeaveCause (s : State) (e : Event) (o : Owed) : Prop :=
  C5Frames.DistinctTasks s → ∃ p, p ≠ o.place ∧ (C5Frames.EnteredByEvent s e o.task p ∨ C5Frames.GroupEntry s e o.task p)

/-- The event that ends a run, at the end of the run the `end_step` `g` names: a `Settle` or a `SettleStart`, or a
report or a pull request event that settles a group of joined steps and runs again a member of the group the task of
that run stands at in the input (CHECK's ruling of 2026-12-20 13:27Z): Go's `rerunMembers` ends each rerun member's
open run first (`endRerunRuns`, `packages/daemon/internal/core/workflow/group.go`; the copy's `endRerunRuns` and
`endRunStopped`, `Step.lean:849-865`), from `settleGroup`, which a member's report (`afterMemberReport`) and the own
pull request's event of a task that stands at a group (`pullRequestEvent`) run. -/
def RunEndEvent (s : State) (e : Event) (g : Effect) : Prop :=
  e.kind = EventSettle ∨ e.kind = EventSettleStart ∨
    (e.kind = EventReport ∨ e.kind = EventPullRequest) ∧ ∃ t ∈ s.tasks, t.id = g.step.task ∧ g.step.place ∈ groupOf t

/-- `o` is owed for a run the step ends: an `end_step` of `o`'s task, role and entry, `stopped`, at an event that ends
that run (`RunEndEvent`), where `o`'s entry is above 0 (`doc.go`, "A Settle at time t": "each task Owed still holds for
it (its Task, Role and Entry, where Entry is above 0) is mooted as run end, then end_step names the run ... with
Result stopped"). Under the input rule `C5Frames.RunEntryNamesRun` that task, role and entry name one run. -/
def RunEnded (s : State) (e : Event) (effs : List Effect) (o : Owed) : Prop :=
  0 < o.entry ∧ ∃ g ∈ effs, g.kind = EffectEndStep ∧ g.step.result = ResultStopped ∧ g.step.task = o.task ∧
    g.step.role = o.role ∧ g.step.entry = o.entry ∧ RunEndEvent s e g

theorem RunEnded.mono {s : State} {e : Event} {l l' : List Effect} {o : Owed} (hs : ∀ g ∈ l, g ∈ l')
    (h : RunEnded s e l o) : RunEnded s e l' o := by
  obtain ⟨h0, g, hg, hr⟩ := h
  exact ⟨h0, g, hs g hg, hr⟩

/-- A step moot names a task owed before the step or by an owe effect in it, by the cause of its word: an owe or a
held start of its place and role, where the event enters that task at that place (`MergeEntered`) and that role is
the role of the input task's step there (`C5Frames.RoleNamed`); a join of it, at an event that runs the settle pass
(`C5Frames.JoinedByEvent`); a taken merge of its place and role at a merging step of that role, or a merge into the
issue base of it, each where the event enters it there; its attestation wait at its place and role
(`AttestWaitCause`); the end of its run at a settle; or, no longer wanted, its task's move off its place
(`LeaveCause`). No step stops a task (`NoStop`). -/
def StepMootOK (s : State) (e : Event) (effs : List Effect) (f : Effect) : Prop :=
  ∃ o, (o ∈ s.owed ∨ OwedBy effs o) ∧
    f.moot = { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
               episode := o.effect, by_ := f.moot.by_ } ∧
    (f.moot.by_ = Core.EntrySuperseded ∧
       ((∃ g ∈ effs, (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = o.task ∧
           g.owe.place = o.place ∧ g.owe.role = o.role ∧ MergeEntered s e o.task o.place ∧
           C5Frames.RoleNamed s o.task o.place o.role ∨
         g.kind = EffectJoin ∧ g.join.task = o.task ∧ C5Frames.JoinedByEvent s e o.task) ∨
        MergeTakeCause s effs o ∧ MergeEntered s e o.task o.place ∨
        MergeBaseCause s e o ∧ MergeEntered s e o.task o.place ∨
        AttestWaitCause s e o) ∨
     f.moot.by_ = Core.RunEnd ∧ RunEnded s e effs o ∨
     f.moot.by_ = Core.NoLongerWanted ∧ LeaveCause s e o)

def StartWithdrawalWord (w : Core.Withdrawal) : Prop :=
  w = Core.EntrySuperseded ∨ w = Core.RunEnd ∨ w = Core.TaskWithdrawn ∨ w = Core.NoLongerWanted

/-- The event enters task `task` at a place `q` of a group of joined steps whose active members are all acceptance
steps (CHECK's binding of 2026-12-20 12:55Z). Go's `enterGroup` withdraws every held start of the task before it enters
the members (`packages/daemon/internal/core/workflow/group.go:180-192`, `mootAgentTask(t.ID, core.EntrySuperseded)`;
the copy's `enterGroup`, `Step.lean:387-392`), and an acceptance member puts its run and owes or holds no start
(`group.go:203-206`; the copy's `enterMember`, `Step.lean:363-365`), so no owe, held start or take-merge of the task
answers for that withdrawal. A group with one member that is no acceptance step owes or holds that member's start,
which answers for it under the first cause. An entry at an acceptance step outside a group moots nothing (`enter`'s
acceptance branch, `Step.lean:498-500`): a stale wait of its task stays for the next agent-available fact's reconcile
(`Step.lean:1518-1527`; `reconciled`, `Proofs.lean:1159`; `reconcile_loop`, `Proofs.lean:9483`). -/
def AcceptanceGroupEntry (s : State) (e : Event) (task : String) : Prop :=
  ∃ t ∈ s.tasks, t.id = task ∧ ∃ q, MergeEntered s e task q ∧ grouped { t with «at» := q } = true ∧
    ∀ p ∈ groupOf { t with «at» := q }, (stepAt t p).1.phase = Accepting

/-- The step enters task `task` again: it owes or holds a step of it, or takes its merge or enters its
merge place after its own pull request merged into the issue base, where the event enters it there; or the event
enters it at a group of acceptance steps alone (`AcceptanceGroupEntry`), which owes and holds no start. -/
def EnteredAgain (s : State) (e : Event) (effs : List Effect) (task : String) : Prop :=
  (∃ g ∈ effs, (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = task ∧
    MergeEntered s e task g.owe.place) ∨
  (∃ g ∈ effs, g.kind = EffectTakeMerge ∧ g.step.task = task ∧ MergeEntered s e task g.step.place) ∨
  (∃ t ∈ s.tasks, t.id = task ∧ t.pullState = PullRequestMerged ∧ t.pullMergedIntoIssueBase = true ∧
    ∃ place, (stepAt t place).1.phase = Merging ∧ MergeEntered s e task place) ∨
  AcceptanceGroupEntry s e task

/-- A line with no acceptance step reads none at any place, where the default step is none either. -/
theorem stepAt_not_accepting {t : Task} (hd : (default : LineStep).phase ≠ Accepting)
    (hl : ∀ step ∈ t.line, step.phase ≠ Accepting) (p : Int64) : (stepAt t p).1.phase ≠ Accepting := by
  unfold stepAt
  split
  · exact hd
  · dsimp only
    rw [List.getD_eq_getElem?_getD]
    cases hx : t.line[(p - 1).toNatClampNeg]? with
    | none => exact hd
    | some x => exact hl x (List.mem_of_getElem? hx)

/-- An entry at a group of acceptance steps enters its task at an acceptance step of its input line. -/
theorem AcceptanceGroupEntry.accepting {task : String} (h : AcceptanceGroupEntry s e task) :
    ∃ t ∈ s.tasks, t.id = task ∧ ∃ p, (stepAt t p).1.phase = Accepting := by
  obtain ⟨t, ht, hid, q, -, -, hall⟩ := h
  obtain ⟨rest, hr⟩ := groupOf_head { t with «at» := q }
  exact ⟨t, ht, hid, q, hall q (by rw [hr]; exact List.mem_cons_self)⟩

/-- A state whose lines hold no acceptance step admits no entry at a group of acceptance steps. -/
theorem not_acceptanceGroupEntry {task : String} (hl : ∀ t ∈ s.tasks, ∀ step ∈ t.line, step.phase ≠ Accepting) :
    ¬ AcceptanceGroupEntry s e task := by
  intro h
  obtain ⟨t, ht, -, p, hp⟩ := h.accepting
  exact stepAt_not_accepting (by decide) (hl t ht) p hp

/-- The step withdraws task `task` by `by_`: it enters it again (`NoStop`: no step stops a task). -/
def TaskWithdrawnBy (s : State) (e : Event) (effs : List Effect) (task : String) (by_ : Core.Withdrawal) : Prop :=
  by_ = Core.EntrySuperseded ∧ EnteredAgain s e effs task

/-- The step's event withdraws the held start `w` by `by_` (`doc.go`, "Rules of Step"): an agent-available fact of
the state's generation that finds `w` stale by its word (`staleWait`, doc.go 339-340); or a stop or a new entry of
`w`'s task, by its word, and by `RunEnd` where `w` is of a prior generation. -/
def StartWithdrawn (s : State) (e : Event) (effs : List Effect) (w : AgentWaiter) (by_ : Core.Withdrawal) :
    Prop :=
  e.kind = EventAgentAvailable ∧ e.agentGeneration = s.generation ∧ by_ ≠ "" ∧ staleWait s w = by_ ∨
    ∃ word, TaskWithdrawnBy s e effs w.task word ∧
      (w.generation = s.generation ∧ by_ = word ∨ w.generation ≠ s.generation ∧ by_ = Core.RunEnd)

/-- A start moot names an open start that the step's event withdraws, by the word of that withdrawal. -/
def StartMootOK (s : State) (e : Event) (effs : List Effect) (f : Effect) : Prop :=
  f.moot.kind = "start" ∧ ∃ w, NamesStart s effs f.moot.episode f.moot.subject w ∧
    StartWithdrawn s e effs w f.moot.by_

def MootOK (s : State) (e : Event) (effs : List Effect) (f : Effect) : Prop :=
  StepMootOK s e effs f ∨ StartMootOK s e effs f

def Paired (s : State) : List Effect → Prop
  | [] => True
  | [f] => f.kind ≠ EffectOpen ∧ expects s f = none
  | f :: g :: rest =>
    f.kind ≠ EffectOpen ∧
      match expects s f with
      | some o => g.kind = EffectOpen ∧ g.open = o ∧ Paired s rest
      | none => Paired s (g :: rest)

def Good (s : State) (e : Event) (effs : List Effect) : Prop :=
  Paired s effs ∧ (∀ f ∈ effs, f.kind = EffectClose → CloseOK s e effs f) ∧
    (∀ f ∈ effs, f.kind = EffectMoot → MootOK s e effs f)

/-- The invariant of a stepping of `e` from `s` whose applied keys are `A`. -/
structure Ok (s : State) (e : Event) (A : List Applied) (st : Stepping) : Prop where
  issue : st.s.issue = s.issue
  owner : st.s.owner = s.owner
  applied : st.s.applied = A
  good : Good s e st.effects
  owed : ∀ o ∈ st.s.owed, o ∈ s.owed ∨ OwedBy st.effects o
  lines : C5Frames.LinesFrom s st.s.tasks
  pull : st.s.pullRequest = EventPull s e
  waiters : ∀ w ∈ st.s.agentWaiters, w.episode = 0 ∨ StartOpen s st.effects w
  generation : st.s.generation = s.generation
  settings : st.s.attests = s.attests ∧ st.s.lingers = s.lingers

/-- The plan's settings of a stepping built from `st` that kept them. -/
macro "ok_set" : tactic => `(tactic| first
  | exact ⟨rfl, rfl⟩
  | exact Ok.settings (by assumption)
  | (refine ⟨Eq.trans ?_ (Ok.settings (by assumption)).1, Eq.trans ?_ (Ok.settings (by assumption)).2⟩ <;>
     simp only [emit_eq, owe_eq, mootOwed_eq, closeOwed_eq]))

/-- The generation of a stepping built from `st` that kept the state's generation. -/
macro "ok_gen" : tactic => `(tactic| first
  | rfl
  | (refine Eq.trans ?_ (Ok.generation (by assumption)); rfl)
  | (refine Eq.trans ?_ (Ok.generation (by assumption));
     simp only [emit_eq, owe_eq, mootOwed_eq, closeOwed_eq]))

/-! ## Effect lists -/

theorem paired_cons_plain {s : State} {f : Effect} {l : List Effect} (hf : f.kind ≠ EffectOpen)
    (he : expects s f = none) (hl : Paired s l) : Paired s (f :: l) := by
  cases l with
  | nil => exact ⟨hf, he⟩
  | cons g rest => exact ⟨hf, by simp only [he]; exact hl⟩

theorem paired_pair {s : State} {f g : Effect} {o : Core.Open} {l : List Effect} (hf : f.kind ≠ EffectOpen)
    (he : expects s f = some o) (hg : g.kind = EffectOpen) (ho : g.open = o) (hl : Paired s l) :
    Paired s (f :: g :: l) := ⟨hf, by simp only [he]; exact ⟨hg, ho, hl⟩⟩

theorem paired_append (s : State) : ∀ (l1 l2 : List Effect), Paired s l1 → Paired s l2 → Paired s (l1 ++ l2)
  | [], _, _, h2 => h2
  | [_], _, ⟨hf, he⟩, h2 => paired_cons_plain hf he h2
  | f :: g :: rest, l2, ⟨hf, hm⟩, h2 => by
    cases he : expects s f with
    | none =>
      simp only [he] at hm
      exact paired_cons_plain hf he (paired_append s (g :: rest) l2 hm h2)
    | some o =>
      simp only [he] at hm
      obtain ⟨hg, ho, hr⟩ := hm
      exact paired_pair hf he hg ho (paired_append s rest l2 hr h2)

theorem expects_none {s : State} {f : Effect} (h1 : ¬ (f.kind = EffectOweTask ∨ f.kind = EffectOweEntry))
    (h3 : f.kind ≠ EffectAwaitAgent) : expects s f = none := by
  unfold expects
  simp only [h1, h3, false_and, ↓reduceIte]

theorem expects_quiet {s : State} {f : Effect} (h : Quiet f) : expects s f = none := by
  obtain ⟨-, -, -, h4, h5, h6⟩ := h
  unfold expects
  simp only [h4, h5, h6, or_self, false_and, ↓reduceIte]

theorem paired_next (s : State) : ∀ (l : List Effect), Paired s l →
    ∀ (i : Nat) (hi : i < l.length) (o : Core.Open), expects s l[i] = some o →
      ∃ g, l[i + 1]? = some g ∧ g.kind = EffectOpen ∧ g.open = o
  | [], _, _, hi, _, _ => absurd hi (Nat.not_lt_zero _)
  | [f], ⟨_, he⟩, i, hi, o, h => by
    have : i = 0 := by simp at hi; omega
    subst this
    simp only [List.getElem_cons_zero] at h
    rw [he] at h
    cases h
  | f :: g :: rest, ⟨hf, hm⟩, i, hi, o, h => by
    cases he : expects s f with
    | none =>
      simp only [he] at hm
      match i, hi, h with
      | 0, _, h =>
        simp only [List.getElem_cons_zero] at h
        rw [he] at h
        cases h
      | k + 1, hi, h =>
        simp only [List.getElem_cons_succ] at h
        obtain ⟨g', hg', h'⟩ := paired_next s (g :: rest) hm k (by simpa using hi) o h
        exact ⟨g', by simpa using hg', h'⟩
    | some o' =>
      simp only [he] at hm
      obtain ⟨hg, ho, hr⟩ := hm
      match i, hi, h with
      | 0, _, h =>
        simp only [List.getElem_cons_zero] at h
        rw [he] at h
        cases h
        exact ⟨g, rfl, hg, ho⟩
      | 1, _, h =>
        simp only [List.getElem_cons_succ, List.getElem_cons_zero] at h
        rw [expects_none (by rw [hg]; decide) (by rw [hg]; decide)] at h
        cases h
      | k + 2, hi, h =>
        simp only [List.getElem_cons_succ] at h
        obtain ⟨g', hg', h'⟩ := paired_next s rest hr k (by simp at hi; omega) o h
        exact ⟨g', by simpa using hg', h'⟩

theorem paired_prev (s : State) : ∀ (l : List Effect), Paired s l → ∀ (i : Nat) (hi : i < l.length),
    l[i].kind = EffectOpen →
      ∃ (j : Nat) (hj : j < l.length) (o : Core.Open), j + 1 = i ∧ expects s l[j] = some o ∧ l[i].open = o
  | [], _, _, hi, _ => absurd hi (Nat.not_lt_zero _)
  | [f], ⟨hf, _⟩, i, hi, h => by
    have : i = 0 := by simp at hi; omega
    subst this
    exact absurd h hf
  | f :: g :: rest, ⟨hf, hm⟩, i, hi, h => by
    cases he : expects s f with
    | none =>
      simp only [he] at hm
      match i, hi, h with
      | 0, _, h => exact absurd h hf
      | k + 1, hi, h =>
        obtain ⟨j, hj, o, hjk, hje, hjo⟩ := paired_prev s (g :: rest) hm k (by simpa using hi) h
        exact ⟨j + 1, by simp at hj ⊢; omega, o, by omega, by simpa using hje, by simpa using hjo⟩
    | some o' =>
      simp only [he] at hm
      obtain ⟨hg, ho, hr⟩ := hm
      match i, hi, h with
      | 0, _, h => exact absurd h hf
      | 1, _, _ => exact ⟨0, by simp, o', rfl, he, ho⟩
      | k + 2, hi, h =>
        obtain ⟨j, hj, o, hjk, hje, hjo⟩ := paired_prev s rest hr k (by simp at hi; omega) h
        exact ⟨j + 2, by simp; omega, o, by omega, by simpa using hje, by simpa using hjo⟩

theorem paired_none_next {s : State} {l : List Effect} (hp : Paired s l) (i : Nat)
    (hi : i < l.length) (hn : expects s l[i] = none) (hnext : i + 1 < l.length) :
    l[i + 1].kind ≠ EffectOpen := by
  intro hk
  obtain ⟨j, hj, o, hji, he, _⟩ := paired_prev s l hp (i + 1) hnext hk
  have hji' : j = i := by omega
  subst j
  rw [hn] at he
  cases he

theorem OwedBy.mono {effs l : List Effect} {o : Owed} (h : OwedBy effs o) : OwedBy (effs ++ l) o := by
  obtain ⟨g, hg, rest⟩ := h
  exact ⟨g, List.mem_append_left _ hg, rest⟩

theorem SameStart.refl (w : AgentWaiter) : SameStart w w := ⟨rfl, rfl, rfl, rfl, rfl⟩

theorem SameStart.trans {a b c : AgentWaiter} (h1 : SameStart a b) (h2 : SameStart b c) : SameStart a c :=
  ⟨h1.1.trans h2.1, h1.2.1.trans h2.2.1, h1.2.2.1.trans h2.2.2.1, h1.2.2.2.1.trans h2.2.2.2.1,
   h1.2.2.2.2.trans h2.2.2.2.2⟩

theorem HeldIn.mono {effs l : List Effect} {w : AgentWaiter} (h : HeldIn effs w) (hs : ∀ g ∈ effs, g ∈ l) :
    HeldIn l w := by
  obtain ⟨g, hg, rest⟩ := h
  exact ⟨g, hs g hg, rest⟩

theorem HeldIn.congr {effs : List Effect} {w0 w : AgentWaiter} (h : HeldIn effs w0) (hs : SameStart w0 w) :
    HeldIn effs w := by
  obtain ⟨g, hg, h1, h2, h3, h4, h5, h6⟩ := h
  exact ⟨g, hg, h1, h2.trans hs.1, h3.trans hs.2.1, h4.trans hs.2.2.1, h5.trans hs.2.2.2.1, h6.trans hs.2.2.2.2⟩

/-- Each held start of `b` is one of `a`, or one an `await_agent` of `tail` holds. -/
def WaitersFrom (a : List AgentWaiter) (tail : List Effect) (b : List AgentWaiter) : Prop :=
  ∀ w ∈ b, (∃ w0 ∈ a, SameStart w0 w) ∨ HeldIn tail w

theorem WaitersFrom.refl (a : List AgentWaiter) (tail : List Effect) : WaitersFrom a tail a :=
  fun w hw => Or.inl ⟨w, hw, SameStart.refl w⟩

theorem WaitersFrom.of_eq {a b : List AgentWaiter} {tail : List Effect} (h : b = a) : WaitersFrom a tail b :=
  h ▸ WaitersFrom.refl a tail

theorem WaitersFrom.of_sub {a b : List AgentWaiter} {tail : List Effect} (h : ∀ w ∈ b, w ∈ a) :
    WaitersFrom a tail b :=
  fun w hw => Or.inl ⟨w, h w hw, SameStart.refl w⟩

theorem WaitersFrom.mono {a b : List AgentWaiter} {t t' : List Effect} (h : WaitersFrom a t b)
    (hs : ∀ g ∈ t, g ∈ t') : WaitersFrom a t' b :=
  fun w hw => (h w hw).imp id fun hh => hh.mono hs

theorem WaitersFrom.trans {a b c : List AgentWaiter} {t : List Effect} (h1 : WaitersFrom a [] b)
    (h2 : WaitersFrom b t c) : WaitersFrom a t c := by
  intro w hw
  rcases h2 w hw with ⟨w1, h1', hs⟩ | hh
  · rcases h1 w1 h1' with ⟨w0, h0, hs0⟩ | ⟨g, hg, -⟩
    · exact Or.inl ⟨w0, h0, hs0.trans hs⟩
    · cases hg
  · exact Or.inr hh

/-- The held starts after a step that kept or added to `a`'s, with effects `effs ++ tail`, are open. -/
theorem waiters_after {s : State} {effs tail : List Effect} {a b : List AgentWaiter}
    (h : ∀ w ∈ a, w.episode = 0 ∨ StartOpen s effs w) (hw : WaitersFrom a tail b) :
    ∀ w ∈ b, w.episode = 0 ∨ StartOpen s (effs ++ tail) w := by
  intro w hw'
  rcases hw w hw' with ⟨w0, h0, hs⟩ | hh
  · rcases h w0 h0 with hz | ⟨w1, h1, hs1⟩ | hh
    · exact Or.inl (hs.1.symm.trans hz)
    · exact Or.inr (Or.inl ⟨w1, h1, hs1.trans hs⟩)
    · exact Or.inr (Or.inr ((hh.congr hs).mono fun g hg => List.mem_append_left _ hg))
  · exact Or.inr (Or.inr (hh.mono fun g hg => List.mem_append_right _ hg))

theorem Ok.waitersAppend {s : State} {e : Event} {A : List Applied} {st : Stepping} (h : Ok s e A st)
    (l : List Effect) : ∀ w ∈ st.s.agentWaiters, w.episode = 0 ∨ StartOpen s (st.effects ++ l) w :=
  waiters_after h.waiters (WaitersFrom.refl _ l)

theorem waiters_init (s : State) (effs : List Effect) :
    ∀ w ∈ s.agentWaiters, w.episode = 0 ∨ StartOpen s effs w :=
  fun w hw => Or.inr (Or.inl ⟨w, hw, SameStart.refl w⟩)

theorem NamesStart.mono {effs l : List Effect} {ep : Core.EffectID} {sub : String} {w : AgentWaiter}
    (hs : ∀ g ∈ effs, g ∈ l) (h : NamesStart s effs ep sub w) : NamesStart s l ep sub w :=
  ⟨h.1, h.2.1.imp id fun hh => hh.mono hs, h.2.2⟩

theorem EnteredAgain.mono {effs l : List Effect} {task : String} (hs : ∀ g ∈ effs, g ∈ l)
    (h : EnteredAgain s e effs task) : EnteredAgain s e l task := by
  rcases h with ⟨g, hg, hk⟩ | ⟨g, hg, hk⟩ | h
  · exact Or.inl ⟨g, hs g hg, hk⟩
  · exact Or.inr (Or.inl ⟨g, hs g hg, hk⟩)
  · exact Or.inr (Or.inr h)

theorem TaskWithdrawnBy.mono {effs l : List Effect} {task : String} {by_ : Core.Withdrawal}
    (hs : ∀ g ∈ effs, g ∈ l) (h : TaskWithdrawnBy s e effs task by_) : TaskWithdrawnBy s e l task by_ := by
  obtain ⟨hb, h⟩ := h
  exact ⟨hb, h.mono hs⟩

theorem StartWithdrawn.mono {effs l : List Effect} {w : AgentWaiter} {by_ : Core.Withdrawal}
    (hs : ∀ g ∈ effs, g ∈ l) (h : StartWithdrawn s e effs w by_) : StartWithdrawn s e l w by_ := by
  rcases h with h | ⟨word, hw, hg⟩
  · exact Or.inl h
  · exact Or.inr ⟨word, hw.mono hs, hg⟩

theorem StartWithdrawn.word {effs : List Effect} {w : AgentWaiter} {by_ : Core.Withdrawal}
    (h : StartWithdrawn s e effs w by_) : StartWithdrawalWord by_ := by
  unfold StartWithdrawalWord
  rcases h with ⟨-, -, h⟩ | ⟨word, hw, hg⟩
  · obtain ⟨hne, hb⟩ := h
    have hc : by_ = Core.RunEnd ∨ by_ = Core.TaskWithdrawn ∨
        by_ = Core.EntrySuperseded ∨ by_ = Core.NoLongerWanted ∨ by_ = "" := by
      rw [← hb]
      unfold staleWait
      repeat' split
      all_goals simp
    rcases hc with h | h | h | h | h
    all_goals first | exact absurd h hne | simp [h]
  · rcases hg with ⟨-, rfl⟩ | ⟨-, h⟩
    · obtain ⟨h, -⟩ := hw
      simp [h]
    · simp [h]

theorem MootOK.mono {s : State} {e : Event} {l l' : List Effect} {f : Effect} (hs : ∀ g ∈ l, g ∈ l') (h : MootOK s e l f) :
    MootOK s e l' f := by
  rcases h with ⟨o, ho, hf, h⟩ | ⟨hk, w, hn, hw⟩
  · left
    refine ⟨o, ho.imp id fun ⟨g, hg, r⟩ => ⟨g, hs g hg, r⟩, hf, ?_⟩
    rcases h with ⟨hb, h⟩ | ⟨hb, hr⟩ | hl
    · refine Or.inl ⟨hb, ?_⟩
      rcases h with ⟨g, hg, hk⟩ | ⟨⟨⟨g, hg, hk⟩, hmg⟩, hen⟩ | h
      · exact Or.inl ⟨g, hs g hg, hk⟩
      · exact Or.inr (Or.inl ⟨⟨⟨g, hs g hg, hk⟩, hmg⟩, hen⟩)
      · exact Or.inr (Or.inr h)
    · exact Or.inr (Or.inl ⟨hb, hr.mono hs⟩)
    · exact Or.inr (Or.inr hl)
  · exact Or.inr ⟨hk, w, hn.mono hs, hw.mono hs⟩

theorem CloseOK.mono {s : State} {e : Event} {l l' : List Effect} {f : Effect} (hs : ∀ g ∈ l, g ∈ l')
    (h : CloseOK s e l f) : CloseOK s e l' f := by
  rcases h with h | ⟨hk, ho, w, hn, ha⟩
  · exact Or.inl h
  · exact Or.inr ⟨hk, ho, w, hn.mono hs, ha⟩

theorem MootOK.kind {s : State} {e : Event} {effs : List Effect} {f : Effect} (h : MootOK s e effs f) :
    f.moot.kind = ObligationStep ∨ f.moot.kind = "start" := by
  rcases h with ⟨_, _, hm, _⟩ | hk
  · exact Or.inl (by rw [hm])
  · exact Or.inr hk.1

theorem MootOK.not_notice {s : State} {e : Event} {effs : List Effect} {f : Effect} (h : MootOK s e effs f) :
    f.moot.kind ≠ ObligationNotice := by
  rcases h.kind with hk | hk <;> rw [hk] <;> decide


theorem good_nil {s : State} {e : Event} : Good s e [] := ⟨trivial, by simp, by simp⟩

/-- `l` appended after `effs`: its closes are allowed, and its moots are of tasks owed before or in `effs ++ l`. -/
theorem good_append {s : State} {e : Event} {effs l : List Effect} (h1 : Good s e effs) (hp : Paired s l)
    (hc : ∀ f ∈ l, f.kind = EffectClose → CloseOK s e (effs ++ l) f)
    (hm : ∀ f ∈ l, f.kind = EffectMoot → MootOK s e (effs ++ l) f) :
    Good s e (effs ++ l) := by
  refine ⟨paired_append s _ _ h1.1 hp, ?_, ?_⟩
  · intro f hf hk
    rcases List.mem_append.mp hf with hf | hf
    · exact (h1.2.1 f hf hk).mono fun g hg => List.mem_append_left _ hg
    · exact hc f hf hk
  · intro f hf hk
    rcases List.mem_append.mp hf with hf | hf
    · exact (h1.2.2 f hf hk).mono fun g hg => List.mem_append_left _ hg
    · exact hm f hf hk

theorem ok_emit {s : State} {e : Event} {A : List Applied} {st : Stepping} {f : Effect} (h : Ok s e A st)
    (hq : Quiet f) : Ok s e A (emit st f).2 := by
  have hq' : Quiet { f with id := st.s.lastEffect + 1 } := hq
  refine ⟨h.issue, h.owner, h.applied, ?_, ?_, h.lines, h.pull, h.waitersAppend _, h.generation, h.settings⟩
  · refine good_append h.good (paired_cons_plain hq'.1 (expects_quiet hq') trivial) ?_ ?_
    · intro g hg hk
      simp only [List.mem_singleton] at hg
      subst hg
      exact absurd hk hq'.2.1
    · intro g hg hk
      simp only [List.mem_singleton] at hg
      subst hg
      exact absurd hk hq'.2.2.1
  · intro o ho
    exact (h.owed o ho).imp id OwedBy.mono

theorem ok_resend {s : State} {e : Event} {A : List Applied} {st : Stepping} {o : Owe}
    (h : Ok s e A st) (hr : o.resent = true) :
    Ok s e A (emit st { (default : Effect) with kind := EffectOweEntry, owe := o }).2 := by
  refine ⟨h.issue, h.owner, h.applied, ?_, ?_, h.lines, h.pull, h.waitersAppend _, h.generation, h.settings⟩
  · refine good_append h.good (paired_cons_plain (by change EffectOweEntry ≠ EffectOpen; decide)
      (by simp [expects, hr, EffectOweEntry, EffectAwaitAgent]) trivial) ?_ ?_
    · intro f hf hk
      simp only [List.mem_singleton] at hf
      subst f
      exact absurd hk (show EffectOweEntry ≠ EffectClose by decide)
    · intro f hf hk
      simp only [List.mem_singleton] at hf
      subst f
      exact absurd hk (show EffectOweEntry ≠ EffectMoot by decide)
  · intro o' ho
    exact (h.owed o' ho).imp id OwedBy.mono

theorem ok_owe {s : State} {e : Event} {A : List Applied} {st : Stepping} {k : EffectKind} {o : Owe}
    (h : Ok s e A st) (hk : k = EffectOweTask ∨ k = EffectOweEntry) (hr : o.resent = false) :
    Ok s e A (owe st k o) := by
  rw [owe_eq]
  have hne : k ≠ EffectOpen := by rcases hk with rfl | rfl <;> decide
  have hc : k ≠ EffectClose := by rcases hk with rfl | rfl <;> decide
  have hmo : k ≠ EffectMoot := by rcases hk with rfl | rfl <;> decide
  refine ⟨h.issue, h.owner, h.applied, ?_, ?_, h.lines, h.pull, h.waitersAppend _, h.generation, h.settings⟩
  · refine good_append h.good (paired_pair hne (o := ?_) ?_ rfl ?_ trivial) ?_ ?_
    · exact { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
              episode := st.s.lastEffect + 1, owner := s.owner, workLimit := Core.DeliverBound, «until» := 0 }
    · simp only [expects, hk, hr, and_self, ↓reduceIte]
    · simp only [owedEffects, h.issue, h.owner]
    · intro f hf hfk
      simp only [owedEffects, List.mem_cons, List.mem_nil_iff, or_false] at hf
      rcases hf with rfl | rfl
      · exact absurd hfk hc
      · exact absurd hfk (show EffectOpen ≠ EffectClose by decide)
    · intro f hf hfk
      simp only [owedEffects, List.mem_cons, List.mem_nil_iff, or_false] at hf
      rcases hf with rfl | rfl
      · exact absurd hfk hmo
      · exact absurd hfk (show EffectOpen ≠ EffectMoot by decide)
  · intro o' ho'
    rcases List.mem_append.mp ho' with ho' | ho'
    · exact (h.owed o' ho').imp id OwedBy.mono
    · simp only [List.mem_singleton] at ho'
      subst ho'
      exact Or.inr ⟨_, List.mem_append_right _ List.mem_cons_self, hk, hr, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-! ## Stepping through the copy's helpers -/

/-- `Ok` of the stepping a `Bool × Stepping` helper returns. -/
def OkP (s : State) (e : Event) (A : List Applied) (p : Bool × Stepping) : Prop := Ok s e A p.2

/-- `Ok` of what a loop's pass hands on. -/
def OkStep (s : State) (e : Event) (A : List Applied) : ForInStep Stepping → Prop
  | .yield y => Ok s e A y
  | .done y => Ok s e A y

theorem ok_ite {s : State} {e : Event} {A : List Applied} {a b : Stepping} {c : Prop} [Decidable c]
    (ha : Ok s e A a) (hb : Ok s e A b) : Ok s e A (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem ok_update {s : State} {e : Event} {A : List Applied} {x : Stepping} {tree : String}
    {mergerOwed : Bool} {receipts : List MergerReceipt} {evidence : List Attestation}
    {told : List Told} {implementer : String} {movedAt : Core.Time} {tasks : List Task}
    {runs : List Run} {rows : List Row} {lastEffect : Core.EffectID} {planRoles : List String} {outOfWorkflow : Bool}
    {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits : Bool}
    {mergeCannotLand : Bool}
    {at' : Core.Time} {g : Option GroupTake} {cy : List GroupReport}
    (h : Ok s e A x) (hlines : C5Frames.LinesFrom s tasks) :
    Ok s e A ⟨⟨x.s.issue, tree, x.s.generation, x.s.owner, x.s.lingers, mergerOwed, receipts, x.s.attests, evidence, told,
      x.s.pullRequest, implementer, movedAt, tasks, runs, rows, x.s.applied, x.s.owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      x.s.agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, x.effects, at', g, cy⟩ :=
  ⟨h.issue, h.owner, h.applied, h.good, h.owed, hlines, h.pull, h.waiters, h.generation, h.settings⟩

theorem ok_bind {s : State} {e : Event} {A : List Applied} {m : Id Stepping} {k : Stepping → Id Stepping}
    (hm : Ok s e A m) (hk : ∀ y, Ok s e A y → Ok s e A (k y)) : Ok s e A (m >>= k) := hk _ hm

theorem okP_bind {s : State} {e : Event} {A : List Applied} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)}
    (hm : Ok s e A m) (hk : ∀ y, Ok s e A y → OkP s e A (k y)) : OkP s e A (m >>= k : Id (Bool × Stepping)) :=
  hk _ hm

theorem ok_pure {s : State} {e : Event} {A : List Applied} {x : Stepping} (h : Ok s e A x) :
    Ok s e A (pure x : Id Stepping) := h

theorem ok_run {s : State} {e : Event} {A : List Applied} {x : Id Stepping} (h : Ok s e A x) : Ok s e A (Id.run x) := h

theorem okP_run {s : State} {e : Event} {A : List Applied} {x : Id (Bool × Stepping)} (h : OkP s e A x) :
    OkP s e A (Id.run x) := h

theorem okP_pure {s : State} {e : Event} {A : List Applied} {b : Bool} {x : Stepping} (h : Ok s e A x) :
    OkP s e A (pure (b, x) : Id (Bool × Stepping)) := h

theorem okP_mk {s : State} {e : Event} {A : List Applied} {b : Bool} {x : Stepping} (h : Ok s e A x) :
    OkP s e A (b, x) := h

theorem okP_ite {s : State} {e : Event} {A : List Applied} {a b : Id (Bool × Stepping)} {c : Prop} [Decidable c]
    (ha : OkP s e A a) (hb : OkP s e A b) : OkP s e A (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem ok_forIn {α : Type} {s : State} {e : Event} {A : List Applied} {init : Stepping} {l : List α}
    {f : α → Stepping → Id (ForInStep Stepping)} (h0 : Ok s e A init)
    (hf : ∀ a ∈ l, ∀ y, Ok s e A y → OkStep s e A (f a y)) : Ok s e A (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

/-- `Ok` of the stepping of what a pass of a loop with state `Stepping × β` hands on. -/
def OkStepM (s : State) (e : Event) (A : List Applied) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Ok s e A z.1
  | .done z => Ok s e A z.1

theorem ok_forIn_fst {α β : Type} {s : State} {e : Event} {A : List Applied} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Ok s e A init.1)
    (hf : ∀ a ∈ l, ∀ y : Stepping × β, Ok s e A y.1 → OkStepM s e A (f a y)) :
    Ok s e A (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ok_bind_fst {β : Type} {s : State} {e : Event} {A : List Applied} {m : Id (Stepping × β)}
    {k : Stepping × β → Id Stepping} (hm : Ok s e A (Id.run m).1)
    (hk : ∀ y : Stepping × β, Ok s e A y.1 → Ok s e A (k y)) : Ok s e A (m >>= k : Id Stepping) := hk _ hm

theorem okStepM_yield {β : Type} {s : State} {e : Event} {A : List Applied} {a : Stepping} {b : β} (h : Ok s e A a) :
    OkStepM s e A (pure (ForInStep.yield ⟨a, b⟩) : Id _) := h

theorem okStepM_done {β : Type} {s : State} {e : Event} {A : List Applied} {a : Stepping} {b : β} (h : Ok s e A a) :
    OkStepM s e A (pure (ForInStep.done ⟨a, b⟩) : Id _) := h

theorem okStepM_yield_var {β : Type} {s : State} {e : Event} {A : List Applied} {y : Stepping × β}
    (h : Ok s e A y.1) : OkStepM s e A (pure (ForInStep.yield y) : Id _) := h

theorem okStepM_done_var {β : Type} {s : State} {e : Event} {A : List Applied} {y : Stepping × β}
    (h : Ok s e A y.1) : OkStepM s e A (pure (ForInStep.done y) : Id _) := h

theorem okStep_bind {s : State} {e : Event} {A : List Applied} {m : Id Stepping}
    {k : Stepping → Id (ForInStep Stepping)} (hm : Ok s e A m) (hk : ∀ y, Ok s e A y → OkStep s e A (k y)) :
    OkStep s e A (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem okStep_yield {s : State} {e : Event} {A : List Applied} {y : Stepping} (h : Ok s e A y) :
    OkStep s e A (pure (ForInStep.yield y) : Id _) := h

theorem okStep_done {s : State} {e : Event} {A : List Applied} {y : Stepping} (h : Ok s e A y) :
    OkStep s e A (pure (ForInStep.done y) : Id _) := h

theorem okStep_ite {s : State} {e : Event} {A : List Applied} {a b : Id (ForInStep Stepping)} {c : Prop} [Decidable c]
    (ha : OkStep s e A a) (hb : OkStep s e A b) : OkStep s e A (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem ok_emit' {s : State} {e : Event} {A : List Applied} {st : Stepping} {f : Effect} (h : Ok s e A st)
    (hq : quietKind f.kind = true) : Ok s e A (emit st f).2 := ok_emit h (quiet_of hq)

theorem Ok.tellEnded {s : State} {e : Event} {A : List Applied} {st : Stepping} {n : Notice} (h : Ok s e A st) :
    Ok s e A (tellEnded st n) := by
  unfold Workflow.tellEnded
  split
  · exact ok_emit' h rfl
  · exact h


/-- `Ok` of an early return a loop may hold. -/
def OptOk (s : State) (e : Event) (A : List Applied) (o : Option (Bool × Stepping)) : Prop :=
  ∀ r, o = some r → OkP s e A r

/-- `OptOk` of what a pass of an early-returning loop hands on. -/
def OptOkStep (s : State) (e : Event) (A : List Applied) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptOk s e A z.1
  | .done z => OptOk s e A z.1

theorem optOk_forIn {α β : Type} {s : State} {e : Event} {A : List Applied} {init : Option (Bool × Stepping) × β}
    {l : List α} {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptOk s e A init.1) (hf : ∀ a ∈ l, ∀ y : Option (Bool × Stepping) × β, OptOk s e A y.1 → OptOkStep s e A (f a y)) :
    OptOk s e A (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem okP_bind_early {β : Type} {s : State} {e : Event} {A : List Applied} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptOk s e A (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptOk s e A y.1 → OkP s e A (k y)) :
    OkP s e A (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optOkStep_done {β : Type} {s : State} {e : Event} {A : List Applied} {b : Bool} {x : Stepping} {c : β}
    (h : Ok s e A x) : OptOkStep s e A (pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optOkStep_yield_none {β : Type} {s : State} {e : Event} {A : List Applied} {c : β} :
    OptOkStep s e A (pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optOkStep_yield_same {β : Type} {s : State} {e : Event} {A : List Applied} {o : Option (Bool × Stepping)} {c : β}
    (h : OptOk s e A o) : OptOkStep s e A (pure (ForInStep.yield (o, c)) : Id _) := h

theorem optOk_some {s : State} {e : Event} {A : List Applied} {o : Option (Bool × Stepping)} {r : Bool × Stepping}
    (h : OptOk s e A o) (hr : o = some r) : OkP s e A (pure r : Id (Bool × Stepping)) := h r hr

theorem optOk_none {s : State} {e : Event} {A : List Applied} : OptOk s e A none := by
  intro r hr
  cases hr

/-! ## The busy agent's held start

The functions of the held start, each by its own loop: the waiter-only functions keep every field `Ok`
reads (`Keeps`), and the withdrawals append only start moots (`StartMoots`). -/

/-- A predicate every pass of a loop keeps holds of what the loop hands back. -/
theorem forIn_inv {α β : Type} (P : β → Prop) {l : List α} {init : β} {f : α → β → Id (ForInStep β)}
    (h0 : P init) (hf : ∀ a ∈ l, ∀ b, P b → P (Id.run (f a b)).value) : P (Id.run (forIn l init f)) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

/-- `b` keeps every field of `a` that `Ok` reads. -/
structure Keeps (a b : Stepping) : Prop where
  issue : b.s.issue = a.s.issue
  owner : b.s.owner = a.s.owner
  applied : b.s.applied = a.s.applied
  owed : b.s.owed = a.s.owed
  tasks : b.s.tasks = a.s.tasks
  pull : b.s.pullRequest = a.s.pullRequest
  effects : b.effects = a.effects
  generation : b.s.generation = a.s.generation
  waiters : WaitersFrom a.s.agentWaiters [] b.s.agentWaiters
  settings : b.s.attests = a.s.attests ∧ b.s.lingers = a.s.lingers

theorem Keeps.refl (a : Stepping) : Keeps a a := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, WaitersFrom.refl _ _, ⟨rfl, rfl⟩⟩

theorem Keeps.trans {a b c : Stepping} (h1 : Keeps a b) (h2 : Keeps b c) : Keeps a c :=
  ⟨h2.issue.trans h1.issue, h2.owner.trans h1.owner, h2.applied.trans h1.applied, h2.owed.trans h1.owed,
   h2.tasks.trans h1.tasks, h2.pull.trans h1.pull, h2.effects.trans h1.effects, h2.generation.trans h1.generation,
   h1.waiters.trans h2.waiters, ⟨h2.settings.1.trans h1.settings.1, h2.settings.2.trans h1.settings.2⟩⟩

theorem Ok.keeps {a b : Stepping} (h : Ok s e A a) (hk : Keeps a b) : Ok s e A b := by
  refine ⟨hk.issue.trans h.issue, hk.owner.trans h.owner, hk.applied.trans h.applied, ?_, ?_, ?_,
    hk.pull.trans h.pull, fun w hw => ?_, hk.generation.trans h.generation,
    ⟨hk.settings.1.trans h.settings.1, hk.settings.2.trans h.settings.2⟩⟩
  · rw [hk.effects]; exact h.good
  · intro o ho
    rw [hk.effects]
    rw [hk.owed] at ho
    exact h.owed o ho
  · rw [hk.tasks]; exact h.lines
  · have hw' := waiters_after h.waiters hk.waiters w hw
    rw [List.append_nil] at hw'
    rw [hk.effects]
    exact hw'

theorem waiters_removeAgentWait (st : Stepping) (i : Nat) {tail : List Effect} :
    WaitersFrom st.s.agentWaiters tail (st.s.agentWaiters.take i ++ st.s.agentWaiters.drop (i + 1)) :=
  WaitersFrom.of_sub fun _ hw => (List.mem_append.mp hw).elim List.mem_of_mem_take List.mem_of_mem_drop

theorem keeps_forgetRunningAgent (st : Stepping) (task : String) : Keeps st (forgetRunningAgent st task) := by
  unfold forgetRunningAgent
  repeat' split
  all_goals exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, WaitersFrom.refl _ _, ⟨rfl, rfl⟩⟩

theorem forgetRunningAgent_tasks (st : Stepping) (task : String) :
    (forgetRunningAgent st task).s.tasks = st.s.tasks := (keeps_forgetRunningAgent st task).tasks

theorem keeps_rememberRunningAgent (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    Keeps st (rememberRunningAgent st t step claim) := by
  unfold rememberRunningAgent
  repeat' split
  all_goals exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, WaitersFrom.refl _ _, ⟨rfl, rfl⟩⟩

theorem keeps_rememberHeldRetroAgent (st : Stepping) (task : String) :
    Keeps st (rememberHeldRetroAgent st task) := by
  unfold rememberHeldRetroAgent
  repeat' (first | dsimp only | split)
  all_goals first | exact Keeps.refl _ | exact keeps_rememberRunningAgent _ _ _ _

theorem keeps_removeAgentWait (st : Stepping) (i : Nat) : Keeps st (removeAgentWait st i) :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, waiters_removeAgentWait st i, ⟨rfl, rfl⟩⟩

theorem keeps_setAgentWaitFailure (st : Stepping) (episode : Core.EffectID) (failed : FailedInput) :
    Keeps st (setAgentWaitFailure st episode failed) := by
  unfold setAgentWaitFailure
  simp only [Id.run_bind]
  split
  · rename_i r hr
    refine (forIn_inv (fun b : Option Stepping × Nat => ∀ r, b.1 = some r → Keeps st r)
      (fun _ h => by cases h) ?_) r hr
    intro w hwm b _
    split
    · intro r hr
      cases hr
      refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, fun x hx => Or.inl ?_, ⟨rfl, rfl⟩⟩
      rcases List.mem_or_eq_of_mem_set hx with hx | rfl
      · exact ⟨x, hx, SameStart.refl x⟩
      · exact ⟨w, hwm, rfl, rfl, rfl, rfl, rfl⟩
    · intro r hr
      cases hr
  · exact Keeps.refl _

theorem Ok.forgetRunningAgent {st : Stepping} {task : String} (h : Ok s e A st) :
    Ok s e A (forgetRunningAgent st task) := h.keeps (keeps_forgetRunningAgent st task)

theorem Ok.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Ok s e A st) :
    Ok s e A (rememberRunningAgent st t step claim) := h.keeps (keeps_rememberRunningAgent st t step claim)

theorem Ok.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Ok s e A st) :
    Ok s e A (rememberHeldRetroAgent st task) := h.keeps (keeps_rememberHeldRetroAgent st task)

theorem Ok.removeAgentWait {st : Stepping} {i : Nat} (h : Ok s e A st) :
    Ok s e A (removeAgentWait st i) := h.keeps (keeps_removeAgentWait st i)

theorem Ok.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Ok s e A st) :
    Ok s e A (setAgentWaitFailure st episode failed) := h.keeps (keeps_setAgentWaitFailure st episode failed)

theorem paired_moots {s : State} : ∀ {l : List Effect}, (∀ f ∈ l, f.kind = EffectMoot) → Paired s l
  | [], _ => trivial
  | f :: l, h => by
    have hk := h f List.mem_cons_self
    exact paired_cons_plain (by rw [hk]; decide) (expects_none (by rw [hk]; decide) (by rw [hk]; decide)) (paired_moots fun g hg => h g (List.mem_cons_of_mem _ hg))

/-- A list of effects none of which is an `Open` or opens one is `Paired`. -/
theorem paired_plain {s : State} : ∀ {l : List Effect}, (∀ f ∈ l, f.kind ≠ EffectOpen ∧ expects s f = none) →
    Paired s l
  | [], _ => trivial
  | f :: _, h => paired_cons_plain (h f List.mem_cons_self).1 (h f List.mem_cons_self).2
      (paired_plain fun g hg => h g (List.mem_cons_of_mem _ hg))

/-- `b` is `a` and then start moots whose `Moot`s satisfy `P`, holding some of `a`'s held starts; no
other field `Ok` reads changes. -/
structure StartMoots (a b : Stepping) (P : Core.Moot → Prop) : Prop where
  issue : b.s.issue = a.s.issue
  owner : b.s.owner = a.s.owner
  applied : b.s.applied = a.s.applied
  owed : b.s.owed = a.s.owed
  tasks : b.s.tasks = a.s.tasks
  pull : b.s.pullRequest = a.s.pullRequest
  generation : b.s.generation = a.s.generation
  waiters : ∀ w ∈ b.s.agentWaiters, w ∈ a.s.agentWaiters
  effects : ∃ l, b.effects = a.effects ++ l ∧ ∀ f ∈ l, f.kind = EffectMoot ∧ P f.moot
  settings : b.s.attests = a.s.attests ∧ b.s.lingers = a.s.lingers

theorem StartMoots.refl (a : Stepping) (P : Core.Moot → Prop) : StartMoots a a P :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, fun _ hw => hw, ⟨[], by rw [List.append_nil], by simp⟩, ⟨rfl, rfl⟩⟩

theorem StartMoots.removeAgentWait {a b : Stepping} {P : Core.Moot → Prop} (h : StartMoots a b P) (i : Nat) :
    StartMoots a (removeAgentWait b i) P :=
  ⟨h.issue, h.owner, h.applied, h.owed, h.tasks, h.pull, h.generation,
    fun w hw => h.waiters w ((List.mem_append.mp hw).elim List.mem_of_mem_take List.mem_of_mem_drop), h.effects,
    h.settings⟩

/-- A held start a moot names, `l.getD i default` with a nonzero episode, is one of `l`. -/
theorem waiter_mem {l : List AgentWaiter} {i : Nat} (h : (l.getD i default).episode ≠ 0) :
    l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD] at h ⊢
  cases hi : l[i]? with
  | none => rw [hi] at h; exact absurd rfl h
  | some w => exact List.mem_of_getElem? hi

theorem StartMoots.mootAgentWait {a b : Stepping} {P : Core.Moot → Prop} (h : StartMoots a b P) (i : Nat)
    (by_ : Core.Withdrawal)
    (hP : P { kind := "start", subject := agentWaitSubject b.s.issue (b.s.agentWaiters.getD i default),
              episode := (b.s.agentWaiters.getD i default).episode, by_ }) :
    StartMoots a (mootAgentWait b i by_) P := by
  obtain ⟨l, hl, hk⟩ := h.effects
  show StartMoots a (Workflow.removeAgentWait (emit b _).2 i) P
  rw [emit_eq]
  refine ⟨h.issue, h.owner, h.applied, h.owed, h.tasks, h.pull, h.generation,
    fun w hw => h.waiters w ((List.mem_append.mp hw).elim List.mem_of_mem_take List.mem_of_mem_drop),
    ⟨l ++ [_], by simp only [Workflow.removeAgentWait, hl, List.append_assoc]; rfl, ?_⟩, h.settings⟩
  intro f hf
  rcases List.mem_append.mp hf with hf | hf
  · exact hk f hf
  · simp only [List.mem_singleton] at hf
    subst hf
    exact ⟨rfl, hP⟩

/-- The start moot `mootAgentTask` emits for a held start of `a`'s task `task`: by `by_`, or by `RunEnd`
where the start is of a prior generation. -/
def TaskMoot (a : Stepping) (task : String) (by_ : Core.Withdrawal) (m : Core.Moot) : Prop :=
  ∃ w ∈ a.s.agentWaiters, w.task = task ∧ w.episode ≠ 0 ∧
    m = { kind := "start", subject := agentWaitSubject a.s.issue w, episode := w.episode,
          by_ := if w.generation != a.s.generation then Core.RunEnd else by_ }

theorem startMoots_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    StartMoots st (mootAgentTask st task by_) (TaskMoot st task by_) := by
  unfold mootAgentTask
  simp only [Id.run_bind]
  refine forIn_inv (fun b : Stepping × Nat => StartMoots st b.1 (TaskMoot st task by_)) (StartMoots.refl _ _) ?_
  intro _ _ b hb
  split
  · exact hb
  · next hne =>
    split
    · exact hb.removeAgentWait _
    · next hz =>
      have hz' : (b.1.s.agentWaiters.getD b.2 default).episode ≠ 0 := by simpa using hz
      refine hb.mootAgentWait _ _ ⟨_, hb.waiters _ (waiter_mem hz'), by simpa using hne, hz', ?_⟩
      rw [hb.issue, hb.generation]

theorem mootAgentTask_tasks (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.tasks = st.s.tasks := (startMoots_mootAgentTask st task by_).tasks

/-- The start moot `mootAgentWaits` emits for a held start of `a` that `of` names: by `by_`, or by `RunEnd` where the
start is of a prior generation. -/
def WaitsMoot (a : Stepping) (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) (m : Core.Moot) : Prop :=
  ∃ w ∈ a.s.agentWaiters, of w = true ∧ w.episode ≠ 0 ∧
    m = { kind := "start", subject := agentWaitSubject a.s.issue w, episode := w.episode,
          by_ := if w.generation != a.s.generation then Core.RunEnd else by_ }

theorem startMoots_mootAgentWaits (st : Stepping) (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    StartMoots st (mootAgentWaits st of by_) (WaitsMoot st of by_) := by
  unfold mootAgentWaits
  simp only [Id.run_bind]
  refine forIn_inv (fun b : Stepping × Nat => StartMoots st b.1 (WaitsMoot st of by_)) (StartMoots.refl _ _) ?_
  intro _ _ b hb
  split
  · exact hb
  · next hne =>
    split
    · exact hb.removeAgentWait _
    · next hz =>
      have hz' : (b.1.s.agentWaiters.getD b.2 default).episode ≠ 0 := by simpa using hz
      refine hb.mootAgentWait _ _ ⟨_, hb.waiters _ (waiter_mem hz'), by simpa using hne, hz', ?_⟩
      rw [hb.issue, hb.generation]

/-- `mootAgentMember` withdraws held starts of `task` alone: its moots are `mootAgentTask`'s kind. -/
theorem startMoots_mootAgentMember (st : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) :
    StartMoots st (mootAgentMember st task place by_) (TaskMoot st task by_) := by
  have h := startMoots_mootAgentWaits st (fun w => w.task == task && w.place == place) by_
  obtain ⟨l, hl, hk⟩ := h.effects
  refine ⟨h.issue, h.owner, h.applied, h.owed, h.tasks, h.pull, h.generation, h.waiters, ⟨l, hl, fun f hf => ?_⟩,
    h.settings⟩
  obtain ⟨hk1, w, hw, hof, hep, hm⟩ := hk f hf
  simp only [Bool.and_eq_true, beq_iff_eq] at hof
  exact ⟨hk1, w, hw, hof.1, hep, hm⟩

theorem mootAgentMember_tasks (st : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) :
    (mootAgentMember st task place by_).s.tasks = st.s.tasks := (startMoots_mootAgentMember st task place by_).tasks

/-- Start moots of `task` after start moots of `task`: start moots of `task` from the first stepping. -/
theorem StartMoots.trans_task {a b c : Stepping} {task : String} {by_ : Core.Withdrawal}
    (h1 : StartMoots a b (TaskMoot a task by_)) (h2 : StartMoots b c (TaskMoot b task by_)) :
    StartMoots a c (TaskMoot a task by_) := by
  obtain ⟨l1, e1, k1⟩ := h1.effects
  obtain ⟨l2, e2, k2⟩ := h2.effects
  refine ⟨h2.issue.trans h1.issue, h2.owner.trans h1.owner, h2.applied.trans h1.applied, h2.owed.trans h1.owed,
    h2.tasks.trans h1.tasks, h2.pull.trans h1.pull, h2.generation.trans h1.generation,
    fun w hw => h1.waiters w (h2.waiters w hw), ⟨l1 ++ l2, by rw [e2, e1, List.append_assoc], fun f hf => ?_⟩,
    ⟨h2.settings.1.trans h1.settings.1, h2.settings.2.trans h1.settings.2⟩⟩
  rcases List.mem_append.mp hf with hf | hf
  · exact k1 f hf
  · obtain ⟨hk, w, hw, ht, hep, hm⟩ := k2 f hf
    refine ⟨hk, w, h1.waiters w hw, ht, hep, ?_⟩
    rw [hm, h1.issue, h1.generation]

/-- An open held start, named by its episode and subject: as the input's start, or as held in `F`. -/
theorem open_names {E F : List Effect} {w : AgentWaiter} (hE : ∀ g ∈ E, g ∈ F) (hep : w.episode ≠ 0)
    (ho : StartOpen s E w) :
    ∃ w', NamesStart s F w.episode (startSubject s.issue w.task w.place w.role) w' ∧ SameStart w' w := by
  rcases ho with ⟨w0, h0, hs⟩ | hh
  · exact ⟨w0, ⟨fun h => hep (hs.1 ▸ h), Or.inl h0, hs.1.symm, by rw [hs.2.1, hs.2.2.1, hs.2.2.2.1]⟩, hs⟩
  · exact ⟨w, ⟨hep, Or.inr (hh.mono hE), rfl, rfl⟩, SameStart.refl w⟩

/-- A start moot of a held start of `a`'s task is `MootOK` in a later list `F` that stops or enters the
task again by the moot's word, where `a`'s held starts are open in `E ⊆ F`. -/
theorem taskMoot_ok {a : Stepping} {task : String} {by_ : Core.Withdrawal} {E F : List Effect} {f : Effect}
    (hi : a.s.issue = s.issue) (hg : a.s.generation = s.generation)
    (hw : ∀ w ∈ a.s.agentWaiters, w.episode = 0 ∨ StartOpen s E w) (hE : ∀ g ∈ E, g ∈ F)
    (hc : TaskWithdrawnBy s e F task by_) (hm : TaskMoot a task by_ f.moot) : MootOK s e F f := by
  obtain ⟨w, hwm, hwt, hep, hfm⟩ := hm
  rcases hw w hwm with hz | ho
  · exact absurd hz hep
  obtain ⟨w', hn, hs⟩ := open_names hE hep ho
  refine Or.inr ⟨by rw [hfm], w', ?_, ?_⟩
  · rw [hfm]
    simpa only [agentWaitSubject, startSubject, hi] using hn
  · rw [hfm]
    refine Or.inr ⟨by_, by rw [hs.2.1, hwt]; exact hc, ?_⟩
    simp only [hs.2.2.2.2, hg]
    by_cases hgen : w.generation = s.generation
    · exact Or.inl ⟨hgen, by simp [hgen]⟩
    · exact Or.inr ⟨hgen, by simp [hgen]⟩

/-- `b` is `a` and then start moots of task `task`'s held starts by `by_` and quiet effects (`Quiet`), interleaved: a
group's entry withdraws its task's held starts before its members, and an acceptance member tells the owner the step
the move ended (a notice) before a later member owes or holds a start. `b` holds some of `a`'s held starts, and
writes no other field `Ok` reads. -/
structure TaskMoots (a b : Stepping) (task : String) (by_ : Core.Withdrawal) : Prop where
  issue : b.s.issue = a.s.issue
  owner : b.s.owner = a.s.owner
  applied : b.s.applied = a.s.applied
  owed : b.s.owed = a.s.owed
  tasks : b.s.tasks = a.s.tasks
  pull : b.s.pullRequest = a.s.pullRequest
  generation : b.s.generation = a.s.generation
  waiters : ∀ w ∈ b.s.agentWaiters, w ∈ a.s.agentWaiters
  effects : ∃ l, b.effects = a.effects ++ l ∧ ∀ f ∈ l, f.kind = EffectMoot ∧ TaskMoot a task by_ f.moot ∨ Quiet f
  settings : b.s.attests = a.s.attests ∧ b.s.lingers = a.s.lingers

theorem TaskMoots.refl (a : Stepping) (task : String) (by_ : Core.Withdrawal) : TaskMoots a a task by_ :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, fun _ hw => hw, ⟨[], by rw [List.append_nil], by simp⟩, ⟨rfl, rfl⟩⟩

theorem TaskMoots.of_startMoots {a b : Stepping} {task : String} {by_ : Core.Withdrawal}
    (h : StartMoots a b (TaskMoot a task by_)) : TaskMoots a b task by_ := by
  obtain ⟨l, hl, hk⟩ := h.effects
  exact ⟨h.issue, h.owner, h.applied, h.owed, h.tasks, h.pull, h.generation, h.waiters,
    ⟨l, hl, fun f hf => Or.inl (hk f hf)⟩, h.settings⟩

/-- Start moots of `task` after `TaskMoots` of `task`: `TaskMoots` from the first stepping. -/
theorem TaskMoots.trans_start {a b c : Stepping} {task : String} {by_ : Core.Withdrawal}
    (h1 : TaskMoots a b task by_) (h2 : StartMoots b c (TaskMoot b task by_)) : TaskMoots a c task by_ := by
  obtain ⟨l1, e1, k1⟩ := h1.effects
  obtain ⟨l2, e2, k2⟩ := h2.effects
  refine ⟨h2.issue.trans h1.issue, h2.owner.trans h1.owner, h2.applied.trans h1.applied, h2.owed.trans h1.owed,
    h2.tasks.trans h1.tasks, h2.pull.trans h1.pull, h2.generation.trans h1.generation,
    fun w hw => h1.waiters w (h2.waiters w hw), ⟨l1 ++ l2, by rw [e2, e1, List.append_assoc], fun f hf => ?_⟩,
    ⟨h2.settings.1.trans h1.settings.1, h2.settings.2.trans h1.settings.2⟩⟩
  rcases List.mem_append.mp hf with hf | hf
  · exact k1 f hf
  · obtain ⟨hk, w, hw, ht, hep, hm⟩ := k2 f hf
    refine Or.inl ⟨hk, w, h1.waiters w hw, ht, hep, ?_⟩
    rw [hm, h1.issue, h1.generation]

/-- A quiet effect after `TaskMoots`. -/
theorem TaskMoots.emit {a b : Stepping} {task : String} {by_ : Core.Withdrawal} {f : Effect}
    (h : TaskMoots a b task by_) (hq : Quiet f) : TaskMoots a (Workflow.emit b f).2 task by_ := by
  obtain ⟨l, hl, hk⟩ := h.effects
  have hq' : Quiet { f with id := b.s.lastEffect + 1 } := hq
  refine ⟨h.issue, h.owner, h.applied, h.owed, h.tasks, h.pull, h.generation, h.waiters,
    ⟨l ++ [{ f with id := b.s.lastEffect + 1 }], by rw [emit_eq, hl, List.append_assoc], fun g hg => ?_⟩, h.settings⟩
  rcases List.mem_append.mp hg with hg | hg
  · exact hk g hg
  · rw [List.mem_singleton] at hg
    subst hg
    exact Or.inr hq'

/-- `st` is `Ok` but for start moots of task `task`'s held starts by `by_`, whose cause, a stop or a new
entry of `task`, the step emits later, with quiet effects between them (`TaskMoots`). -/
def Pending (s : State) (e : Event) (A : List Applied) (task : String) (by_ : Core.Withdrawal) (st : Stepping) :
    Prop :=
  ∃ a, Ok s e A a ∧ TaskMoots a st task by_

theorem Pending.of_ok {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Ok s e A st) :
    Pending s e A task by_ st :=
  ⟨st, h, TaskMoots.refl _ _ _⟩

theorem Pending.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Ok s e A st) :
    Pending s e A task by_ (mootAgentTask st task by_) :=
  ⟨st, h, TaskMoots.of_startMoots (startMoots_mootAgentTask st task by_)⟩

/-- `Pending.mootAgentTask` from a pending stepping: the withdrawals stack. -/
theorem Pending.mootAgentTask' {st : Stepping} {task : String} {by_ : Core.Withdrawal}
    (h : Pending s e A task by_ st) : Pending s e A task by_ (Workflow.mootAgentTask st task by_) := by
  obtain ⟨a, ha, hm⟩ := h
  exact ⟨a, ha, hm.trans_start (startMoots_mootAgentTask st task by_)⟩

/-- A member's withdrawal of its own held starts, from a pending stepping of its task. -/
theorem Pending.mootAgentMember {st : Stepping} {task : String} {place : Int64} {by_ : Core.Withdrawal}
    (h : Pending s e A task by_ st) : Pending s e A task by_ (Workflow.mootAgentMember st task place by_) := by
  obtain ⟨a, ha, hm⟩ := h
  exact ⟨a, ha, hm.trans_start (startMoots_mootAgentMember st task place by_)⟩

/-- A quiet effect of a pending stepping. -/
theorem Pending.emit {st : Stepping} {task : String} {by_ : Core.Withdrawal} {f : Effect}
    (h : Pending s e A task by_ st) (hq : Quiet f) : Pending s e A task by_ (emit st f).2 := by
  obtain ⟨a, ha, hm⟩ := h
  exact ⟨a, ha, hm.emit hq⟩

/-- The notice of the step a move ended, from a pending stepping. -/
theorem Pending.tellEnded {st : Stepping} {task : String} {by_ : Core.Withdrawal} {n : Notice}
    (h : Pending s e A task by_ st) : Pending s e A task by_ (tellEnded st n) := by
  unfold Workflow.tellEnded
  split
  · exact h.emit (quiet_of rfl)
  · exact h

theorem Pending.issue {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st) :
    st.s.issue = s.issue := by
  obtain ⟨a, ha, hm⟩ := h
  exact hm.issue.trans ha.issue

theorem Pending.owner {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st) :
    st.s.owner = s.owner := by
  obtain ⟨a, ha, hm⟩ := h
  exact hm.owner.trans ha.owner

theorem Pending.applied {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st) :
    st.s.applied = A := by
  obtain ⟨a, ha, hm⟩ := h
  exact hm.applied.trans ha.applied

theorem Pending.pull {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st) :
    st.s.pullRequest = EventPull s e := by
  obtain ⟨a, ha, hm⟩ := h
  exact hm.pull.trans ha.pull

theorem Pending.lines {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st) :
    C5Frames.LinesFrom s st.s.tasks := by
  obtain ⟨a, ha, hm⟩ := h
  rw [hm.tasks]
  exact ha.lines

theorem Pending.generation {st : Stepping} {task : String} {by_ : Core.Withdrawal}
    (h : Pending s e A task by_ st) : st.s.generation = s.generation := by
  obtain ⟨a, ha, hm⟩ := h
  exact hm.generation.trans ha.generation

theorem Pending.settings {st : Stepping} {task : String} {by_ : Core.Withdrawal}
    (h : Pending s e A task by_ st) : st.s.attests = s.attests ∧ st.s.lingers = s.lingers := by
  obtain ⟨a, ha, hm⟩ := h
  exact ⟨hm.settings.1.trans ha.settings.1, hm.settings.2.trans ha.settings.2⟩

/-- The held starts of a pending stepping are open: those of an `Ok` stepping it shortened. -/
theorem Pending.waiters {st : Stepping} {task : String} {by_ : Core.Withdrawal}
    (h : Pending s e A task by_ st) : ∀ w ∈ st.s.agentWaiters, w.episode = 0 ∨ StartOpen s st.effects w := by
  obtain ⟨a, ha, hm⟩ := h
  obtain ⟨l, hl, -⟩ := hm.effects
  intro w hw
  rw [hl]
  exact waiters_after ha.waiters (WaitersFrom.of_sub hm.waiters) w hw

/-- `st`'s effects are `Good` judged against a later list `F`; its owed tasks and held starts are those
of an `Ok` stepping. -/
structure OkIn (s : State) (e : Event) (F : List Effect) (st : Stepping) : Prop where
  issue : st.s.issue = s.issue
  paired : Paired s st.effects
  closes : ∀ f ∈ st.effects, f.kind = EffectClose → CloseOK s e F f
  moots : ∀ f ∈ st.effects, f.kind = EffectMoot → MootOK s e F f
  owed : ∀ o ∈ st.s.owed, o ∈ s.owed ∨ OwedBy st.effects o
  waiters : ∀ w ∈ st.s.agentWaiters, w.episode = 0 ∨ StartOpen s st.effects w

theorem Ok.okIn {st : Stepping} {F : List Effect} (h : Ok s e A st) (hF : ∀ g ∈ st.effects, g ∈ F) :
    OkIn s e F st :=
  ⟨h.issue, h.good.1, fun f hf hk => (h.good.2.1 f hf hk).mono hF, fun f hf hk => (h.good.2.2 f hf hk).mono hF,
    h.owed, h.waiters⟩

/-- A pending stepping in a step that later stops or enters its task again by its word. -/
theorem Pending.okIn {st : Stepping} {task : String} {by_ : Core.Withdrawal} {F : List Effect}
    (h : Pending s e A task by_ st) (hF : ∀ g ∈ st.effects, g ∈ F) (hc : TaskWithdrawnBy s e F task by_) :
    OkIn s e F st := by
  obtain ⟨a, ha, hm⟩ := h
  obtain ⟨l, hl, hk⟩ := hm.effects
  have haF : ∀ g ∈ a.effects, g ∈ F := fun g hg => hF g (by rw [hl]; exact List.mem_append_left _ hg)
  refine ⟨hm.issue.trans ha.issue, ?_, ?_, ?_, ?_, ?_⟩
  · rw [hl]
    refine paired_append s _ _ ha.good.1 (paired_plain fun f hf => ?_)
    rcases hk f hf with ⟨hkm, -⟩ | hq
    · exact ⟨by rw [hkm]; decide, expects_none (by rw [hkm]; decide) (by rw [hkm]; decide)⟩
    · exact ⟨hq.1, expects_quiet hq⟩
  · intro f hf hc'
    rw [hl] at hf
    rcases List.mem_append.mp hf with hf | hf
    · exact (ha.good.2.1 f hf hc').mono haF
    · rcases hk f hf with ⟨hkm, -⟩ | hq
      · exact absurd (hkm.symm.trans hc') (by decide)
      · exact absurd hc' hq.2.1
  · intro f hf hm'
    rw [hl] at hf
    rcases List.mem_append.mp hf with hf | hf
    · exact (ha.good.2.2 f hf hm').mono haF
    · rcases hk f hf with ⟨-, hkm⟩ | hq
      · exact taskMoot_ok ha.issue ha.generation ha.waiters haF hc hkm
      · exact absurd hm' hq.2.2.1
  · intro o ho
    rw [hm.owed] at ho
    rw [hl]
    exact (ha.owed o ho).imp id OwedBy.mono
  · intro w hw
    rw [hl]
    exact waiters_after ha.waiters (WaitersFrom.of_sub hm.waiters) w hw

/-- `Pending` of a stepping whose `Ok` fields are `x`'s and whose task list is `x`'s. -/
theorem pending_update {s : State} {e : Event} {A : List Applied} {task : String} {by_ : Core.Withdrawal}
    {x : Stepping} {tree : String}
    {mergerOwed : Bool} {receipts : List MergerReceipt} {evidence : List Attestation}
    {told : List Told} {implementer : String} {movedAt : Core.Time}
    {runs : List Run} {rows : List Row} {lastEffect : Core.EffectID} {planRoles : List String} {outOfWorkflow : Bool}
    {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits : Bool}
    {mergeCannotLand : Bool}
    {at' : Core.Time} {g : Option GroupTake} {cy : List GroupReport}
    (h : Pending s e A task by_ x) :
    Pending s e A task by_ ⟨⟨x.s.issue, tree, x.s.generation, x.s.owner, x.s.lingers, mergerOwed, receipts, x.s.attests,
      evidence, told, x.s.pullRequest, implementer, movedAt, x.s.tasks, runs, rows, x.s.applied, x.s.owed, lastEffect,
      planRoles, outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting,
      linked, closeHeld, entries, x.s.agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits,
      mergeCannotLand⟩, x.effects, at', g, cy⟩ := by
  obtain ⟨a, ha, hm⟩ := h
  exact ⟨a, ha, hm.issue, hm.owner, hm.applied, hm.owed, hm.tasks, hm.pull, hm.generation, hm.waiters, hm.effects,
    hm.settings⟩

/-- Each start moot of a stepping `Ok` from `a`: a held start of `a` named by `P`, whose word the event
gives. -/
theorem Ok.startMoots {a b : Stepping} {P : Core.Moot → Prop} (h : Ok s e A a) (hm : StartMoots a b P)
    (hP : ∀ f, f.kind = EffectMoot → P f.moot → StartMootOK s e b.effects f) : Ok s e A b := by
  obtain ⟨l, hl, hk⟩ := hm.effects
  refine ⟨hm.issue.trans h.issue, hm.owner.trans h.owner, hm.applied.trans h.applied, ?_, ?_, ?_,
    hm.pull.trans h.pull, fun w hw => ?_, hm.generation.trans h.generation,
    ⟨hm.settings.1.trans h.settings.1, hm.settings.2.trans h.settings.2⟩⟩
  · rw [hl]
    refine good_append h.good (paired_moots fun f hf => (hk f hf).1) ?_ ?_
    · intro f hf hc
      exact absurd ((hk f hf).1.symm.trans hc) (by decide)
    · intro f hf _
      exact Or.inr (hl ▸ hP f (hk f hf).1 (hk f hf).2)
  · intro o ho
    rw [hm.owed] at ho
    rw [hl]
    exact (h.owed o ho).imp id OwedBy.mono
  · rw [hm.tasks]; exact h.lines
  · rw [hl]
    exact waiters_after h.waiters (WaitersFrom.of_sub hm.waiters) w hw

open Lean Elab Tactic in
/-- `first | t₁ | t₂ | …` over a list of tactics built at run time. -/
def firstOf : List (TSyntax `tactic) → TacticM Unit
  | [] => throwError "firstOf: no tactic"
  | [t] => evalTactic t
  | t :: ts => evalTactic t <|> firstOf ts

open Lean Elab Tactic Meta in
/-- One step of `Ok`, `OkP` or `OkStep` by the head of the term the goal names. -/
elab "ok_step" : tactic => do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "ok_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  if pred == some `Workflow.MergeEntered || pred == some `Workflow.StandsIn || pred == some `Workflow.MovesOn ||
      pred == some `Workflow.ReturnsTo || pred == some `Workflow.InputsReturn || pred == some `Workflow.SettlesAt ||
      pred == some `Workflow.SettleOK || pred == some `Workflow.MembersEntered ||
      pred == some `Workflow.AcceptanceGroupEntry || pred == some `Workflow.EntersBy then
    throwError "ok_step: an entry goal is the caller's: {tgt}"
  -- A rewrite or an `apply` that fails is tried only where the goal names the function it is about: where
  -- it does not, it fails only after unfolding every task of the goal, about a second each time.
  let names (c : Name) (x : Expr) : Bool := (x.find? (·.isConstOf c)).isSome
  let hasF := names ``Workflow.forgetRunningAgent tgt
  let hasM := names ``Workflow.mootAgentTask tgt
  let hasMo := names ``Workflow.mootOwed tgt
  let hasL := names ``Workflow.leftFrom tgt
  let rwF ← `(tactic| rw [forgetRunningAgent_tasks])
  let rwM ← `(tactic| rw [mootAgentTask_tasks])
  let rwMo ← `(tactic| rw [C5Reach.mootOwed_tasks])
  let rwL ← `(tactic| rw [C5Reach.leftFrom_tasks])
  if pred == some ``Workflow.C5Frames.LinesFrom then
    firstOf ([← `(tactic| exact Ok.lines (by assumption)), ← `(tactic| apply C5Frames.lines_putTask)] ++
      (if hasF then [rwF] else []) ++ (if hasM then [rwM] else []) ++ (if hasMo then [rwMo] else []) ++
      (if hasL then [rwL] else []))
    return
  if pred == some ``Workflow.C5Frames.RoleNamed then
    evalTactic (← `(tactic| apply C5Frames.role_named))
    return
  if pred == some ``Workflow.C5Frames.Linked then
    let u := tgt.appArg!
    let forIn ← `(tactic| apply C5Frames.linked_forIn)
    firstOf ([← `(tactic| assumption),
        ← `(tactic| exact C5Frames.linked_getD (Ok.lines (by assumption)) _),
        ← `(tactic| exact C5Frames.linked_of_fields (C5Frames.linked_getD (Ok.lines (by assumption)) _) rfl rfl),
        ← `(tactic| exact C5Frames.linked_of_fields (by assumption) rfl rfl)] ++
      (if names ``ForIn.forIn u then [forIn] else []) ++
      (if hasF then [rwF] else []) ++ (if hasMo then [rwMo] else []) ++ (if hasL then [rwL] else []) ++
      [← `(tactic| split)])
    return
  if pred == some ``And then
    evalTactic (← `(tactic| first | exact ⟨trivial, trivial⟩ | exact ⟨rfl, rfl⟩))
    return
  if pred == some ``Eq then
    evalTactic (← `(tactic| rfl))
    return
  let x := tgt.appArg!.consumeMData
  if pred == some ``Workflow.Pending then
    let env ← getEnv
    let t ← (if x.isFVar then `(tactic| first | assumption | apply Pending.of_ok)
      else if x.isAppOfArity ``Workflow.mootAgentTask 3 then
        `(tactic| (apply Pending.mootAgentTask'; first | assumption | apply Pending.of_ok))
      else if x.isAppOfArity ``Workflow.mootAgentMember 4 then
        `(tactic| (apply Pending.mootAgentMember; first | assumption | apply Pending.of_ok))
      else if x.isAppOf ``Workflow.Stepping.mk then `(tactic| apply pending_update)
      else if x.isLet then `(tactic| dsimp only)
      else if x.isAppOf ``ite || x.isAppOf ``dite || isMatcherCore env (x.getAppFn.constName?.getD .anonymous)
        then `(tactic| split)
      else `(tactic| apply Pending.of_ok) : TacticM (TSyntax `tactic))
    evalTactic t
    return
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptOk then
    evalTactic (← `(tactic| first | exact optOk_none | apply optOk_forIn))
    return
  if pred == some ``Workflow.OkStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply okStepM_done_var; assumption | apply okStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply okStepM_yield_var; assumption | apply okStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptOkStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optOkStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optOkStep_yield_none | apply optOkStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.Ok then `(tactic| first | apply ok_ite | split)
      else if pred == some ``Workflow.OkP then `(tactic| first | apply okP_ite | split)
      else if pred == some ``Workflow.OkStep then `(tactic| first | apply okStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.OkP then `(tactic| first | apply okP_bind | apply okP_bind_early)
        else if pred == some ``Workflow.OkStep then `(tactic| apply okStep_bind)
        else `(tactic| first | apply ok_bind | apply ok_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| apply ok_forIn)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply ok_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.OkP then `(tactic| apply okP_run) else `(tactic| apply ok_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.OkStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply okStep_yield)
          | _ => `(tactic| apply okStep_done)
        else if pred == some ``Workflow.OkP then
          if x.appArg!.isFVar then `(tactic| (apply optOk_some <;> assumption)) else `(tactic| apply okP_pure)
        else `(tactic| apply ok_pure)
      else if c == ``Prod.mk then `(tactic| apply okP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| (apply ok_emit'; rotate_left; rfl))
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.Ok c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "ok_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| apply ok_update)
      else if c == ``Workflow.owe then `(tactic| (refine ok_owe ?_ ?_ rfl; rotate_left; first | exact Or.inl rfl | exact Or.inr rfl))
      else do
        let lemma := mkIdent (Name.str `Workflow.Ok c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "ok_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! The tactics the proofs below run. A command that defines a tactic waits until every proof before it is done,
so they all come before the first proof that uses one. `ok_step2` names lemmas proved below, so it reads them
where it runs (`hygiene false`). -/

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- `ok_step`, and the three places the copy withdraws owed tasks or rewrites an emitted owe. -/
elab "ok_step2" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  unless tgt.isForall || tgt.isApp do throwError "ok_step2: no step for the goal {tgt}"
  let x := if tgt.isForall then tgt else tgt.appArg!.consumeMData
  if x.isAppOfArity ``Workflow.owe 3 then
    let mid := x.getArg! 0
    -- A reviewer's entry decides its `linked` update inside the owe's stepping: split it first.
    if mid.isAppOf ``ite then
      evalTactic (← `(tactic| split))
      return
    if mid.isAppOfArity ``Workflow.Stepping.mk 5 then
      -- The effects of `mid`, through the record updates a reviewer's entry stacks on the withdrawal (`runs`, then
      -- `linked`): the projection of `mootOwed`'s stepping, possibly through one or two `Stepping.mk`.
      let effectsOf : Expr → Option Expr := fun e => match e with
        | .proj ``Workflow.Stepping 1 z => some z
        | .app (.const ``Workflow.Stepping.effects _) z => some z
        | _ => none
      let effects := mid.getArg! 1
      let pre? := (effectsOf effects).bind fun z =>
        if z.isAppOfArity ``Workflow.Stepping.mk 5 then
          (effectsOf (z.getArg! 1)).bind fun z' =>
            if z'.isAppOfArity ``Workflow.Stepping.mk 5 then effectsOf (z'.getArg! 1) else some z'
        else some z
      if let some pre := pre? then
        if pre.isAppOfArity ``Workflow.mootOwed 3 then
          let source ← Lean.Elab.Term.exprToSyntax (pre.getArg! 0)
          let predicate ← Lean.Elab.Term.exprToSyntax (pre.getArg! 1)
          evalTactic (← `(tactic| refine (ok_moot_owe_frame (st := $source) (m := $predicate) ?_
            (fun o hmo => by
              simp only [Bool.and_eq_true, beq_iff_eq] at hmo
              exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩) rfl (by assumption) ?_
            rfl rfl rfl rfl rfl rfl
            (by simp only [mootOwed_eq]) (by simp only [mootOwed_eq]) (by simp only [mootOwed_eq])
            (by simp only [mootOwed_eq]) (by simp only [mootOwed_eq, and_self]))))
          return
  if x.isAppOfArity ``Workflow.owe 3 && (x.getArg! 0).isAppOf ``Workflow.mootOwed then
    evalTactic (← `(tactic| (refine ok_moot_owe ?_ (fun o hmo => by
      simp only [Bool.and_eq_true, beq_iff_eq] at hmo
      exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩) rfl (by assumption) ?_)))
    return
  if x.isAppOfArity ``Workflow.takeMerge 5 && (x.getArg! 0).isAppOf ``Workflow.mootOwed then
    evalTactic (← `(tactic| (refine (ok_moot_takeMerge ?_ ?_ rfl
      (by simp_all only [Bool.and_eq_true, beq_iff_eq, mootOwed_eq])
      (fun o hmo => by
        simp only [Bool.and_eq_true, beq_iff_eq] at hmo
        exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩) (by assumption)))))
    return
  if x.isAppOfArity ``Workflow.waitMember 6 && (x.getArg! 0).isAppOf ``Workflow.mootOwed then
    evalTactic (← `(tactic| (refine ok_moot_waitMember ?_ (fun o hmo => by
      simp only [Bool.and_eq_true, beq_iff_eq] at hmo
      exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩) ?_ ?_ (Keeps.refl _))))
    return
  if x.isAppOfArity ``Workflow.waitAgent 5 && (x.getArg! 0).isAppOf ``Workflow.mootOwed then
    evalTactic (← `(tactic| (refine ok_moot_waitAgent ?_ ?_ (fun o hmo => by
      simp only [Bool.and_eq_true, beq_iff_eq] at hmo
      exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩) ?_ ?_ (Keeps.refl _))))
    return
  if x.isAppOfArity ``Workflow.mootOwed 3 then
    if (x.getArg! 2).isConstOf ``Core.NoLongerWanted then
      evalTactic (← `(tactic| refine ok_moot_left ?_ ?_))
      return
    let taskName := mkIdent `t
    evalTactic (← `(tactic| refine (ok_moot_mergeBase (t := $taskName) ?_ ?_
      (by simp_all only [Bool.and_eq_true, beq_iff_eq, mootOwed_eq])
      (by simp_all only [Bool.and_eq_true, beq_iff_eq, mootOwed_eq])
      (by simp_all only [Bool.and_eq_true, beq_iff_eq, mootOwed_eq])
      (fun o hmo => by
        simp only [Bool.and_eq_true, beq_iff_eq] at hmo
        exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩) (by assumption))))
    return
  if x.isAppOfArity ``Workflow.Stepping.mk 5 && (x.getArg! 1).isAppOf ``Workflow.oweFailedFrom then
    evalTactic (← `(tactic| apply ok_oweFailedFrom))
    return
  evalTactic (← `(tactic| ok_step))

open Lean Elab Tactic Meta in
elab "ok_entry_step" : tactic => do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  unless tgt.isForall || tgt.isApp do throwError "ok_entry_step: no step for the goal {tgt}"
  let x := if tgt.isForall then tgt else tgt.appArg!.consumeMData
  if x.isAppOf ``ite then
    evalTactic (← `(tactic| split))
  else
    evalTactic (← `(tactic| ok_step2))

open Lean Elab Tactic Meta in
/-- Names `pre` the stepping an entry's withdrawal (`mootOwed`) reads, with `hpre` its definition, so
the branches of the entry do not copy it. -/
elab "gen_pre" : tactic => withMainContext do
  let tgt ← instantiateMVars (← getMainTarget)
  let some app := tgt.find? (fun x => x.isAppOfArity ``Workflow.mootOwed 3 && !(x.getArg! 0).isFVar)
    | throwError "gen_pre: no withdrawal of a computed stepping"
  let a ← Lean.Elab.Term.exprToSyntax (app.getArg! 0)
  let pre := mkIdent `pre
  let hpre := mkIdent `hpre
  evalTactic (← `(tactic| generalize $hpre:ident : $a = $pre:ident))

set_option hygiene false in
/-- A pass of `agentAvailable`'s reconciling loop, from `hb : ReconcileInv s e b`: a stale held start of
the input is mooted by its word, at the agent-available fact `hrec'`. -/
macro "reconcile_pass" : tactic => `(tactic| (
  obtain ⟨hbo, hbw, hbt, hba⟩ := hb
  split
  · next hep =>
    split
    · next hc =>
      have hep' : (b.1.s.agentWaiters.getD b.2 default).episode ≠ 0 := by simpa using hep
      have hinv := invalidAgentWait_congr hbo.generation hbt hba (b.1.s.agentWaiters.getD b.2 default)
      have hne : invalidAgentWait s (b.1.s.agentWaiters.getD b.2 default) ≠ "" := by
        rw [← hinv]; simpa using hc
      have hsm := (StartMoots.refl b.1 (fun _ => True)).mootAgentWait b.2
        (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default)) trivial
      refine ⟨Ok.mootAgentWait hbo ⟨_, ⟨hep', Or.inl (hbw _ (waiter_mem hep')), rfl, by rw [hbo.issue]; rfl⟩,
        Or.inl ⟨hrec'.1, hrec'.2, by rw [hinv, staleWait_eq]; exact ⟨hne, rfl⟩⟩⟩,
        fun x hx => hbw x (hsm.waiters x hx), hsm.tasks.trans hbt, ?_⟩
      simp only [mootAgentWait, emit_eq, removeAgentWait]
      exact hba
    · exact ⟨hbo, hbw, hbt, hba⟩
  · exact ⟨hbo, hbw, hbt, hba⟩))

set_option hygiene false in
/-- A pass of `agentAvailable`'s starting loop, from `hb : StartInv s e b`: a held start whose agent is
free ends `started` at an event that can start it (`hstart`), and its task is held or entered at the
start's place. -/
macro "start_pass" : tactic => `(tactic| (
  obtain ⟨hb, hbw⟩ := hb
  split
  · exact ⟨hb, hbw⟩
  · rename_i hc
    simp only [Bool.not_eq_true, Bool.or_eq_false_iff] at hc
    obtain ⟨⟨⟨⟨h1, -⟩, h3⟩, h4⟩, -⟩ := hc
    have hep : (b.1.s.agentWaiters.getD b.2 default).episode ≠ 0 := by simpa using h1
    have hwin : b.1.s.agentWaiters.getD b.2 default ∈ s.agentWaiters := hbw _ (waiter_mem hep)
    obtain ⟨w', hn, hs⟩ := open_names (fun g hg => hg) hep ((hb.waiters _ (waiter_mem hep)).resolve_left hep)
    have hn' : NamesStart s b.1.effects (b.1.s.agentWaiters.getD b.2 default).episode
        (agentWaitSubject b.1.s.issue (b.1.s.agentWaiters.getD b.2 default)) w' :=
      ⟨hn.1, hn.2.1, hn.2.2.1, by rw [hb.issue]; exact hn.2.2.2⟩
    have hst : StartsAt s e w'.episode (agentWaitSubject b.1.s.issue (b.1.s.agentWaiters.getD b.2 default)) :=
      hs.1 ▸ hstart _ _ hep h4
    have h3' : invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) = "" := by simpa using h3
    have hfound := invalidAgentWait_found h3'
    have hplace := invalidAgentWait_at h3'
    obtain ⟨hlt, -, hid⟩ := C5Frames.taskIndex_found hfound
    dsimp only [Id.run, ForInStep.value]
    have hlink : C5Frames.Linked s { b.1.s.tasks.getD (taskIndex b.1.s.tasks
        (b.1.s.agentWaiters.getD b.2 default).task).1 default with wait := "" } :=
      C5Frames.linked_of_fields (C5Frames.linked_getD hb.lines _) rfl rfl
    have hstw : StartsAt s e w'.episode
        (agentWaitSubject b.1.s.issue (b.1.s.agentWaiters.getD b.2 default)) := hst
    have hXw : ∀ (f : Effect) (i : Nat), ∀ x ∈ (removeAgentWait (emit b.1 f).2 i).s.agentWaiters,
        x ∈ s.agentWaiters := fun _ _ x hx =>
      hbw x ((List.mem_append.mp hx).elim List.mem_of_mem_take List.mem_of_mem_drop)
    split
    · -- A member of a group holds the start: the member starts at its own place (`startMemberWait`).
      refine ⟨Ok.startMemberWait hb hep (fun w2 hs2 => hs2.1 ▸ hstart _ _ hep h4) ?_, ?_⟩
      · intro hd
        rcases hstart _ _ hep h4 with ⟨hk, -⟩ | ⟨hk, hp, -, -⟩ | ⟨hk, w2, hw2, hep2, t2, ht2, hid2, hms⟩
        · exact Or.inl (Or.inr (Or.inr (Or.inl ⟨Or.inl hk, _, hwin, hep, rfl, rfl⟩)))
        · exact Or.inl (Or.inr (Or.inr (Or.inl ⟨Or.inr ⟨hk, hp⟩, _, hwin, hep, rfl, rfl⟩)))
        · -- PROBE-SORRY: the report's own member entry, which needs the loop's wait read in the input; never
          -- commit with these `sorry`s.
          refine Or.inr ⟨t2, ht2, ?_, w2.place, Or.inr ⟨memberStanding_grouped hms, ?_, ?_⟩, ?_⟩
          · rw [hid2, ← hid]
            sorry
          · rcases hk with hk | hk
            · exact Or.inl hk
            · exact Or.inr (Or.inl hk)
          · exact mem_wholeGroupOf_of_mem_groupOf (memberStanding_parts hms).2.2.2
          · sorry
      · intro x hx
        rw [startMemberWait_agentWaiters] at hx
        exact hXw _ _ x hx
    split
    all_goals rename_i b' heq
    all_goals split at heq
    all_goals cases heq
    · refine ⟨Ok.rememberHeldRetroAgent (Ok.holdsStart ?_ hlink), ?_⟩
      · exact ok_update (Ok.removeAgentWait (ok_startClose hb rfl ⟨rfl, rfl, w', hn', hstw⟩))
          (C5Frames.lines_putTask hb.lines hlink)
      intro x hx
      rw [rememberHeldRetroAgent_agentWaiters, holdsStart_agentWaiters] at hx
      exact hXw _ _ x hx
    · rename_i hf
      have hmap : (b.1.s.tasks.set (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD b.2 default).task).1
          { b.1.s.tasks.getD (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD b.2 default).task).1 default with
            wait := "" }).map (·.id) = b.1.s.tasks.map (·.id) := C5Frames.map_id_set rfl
      obtain ⟨hi, hl, ha⟩ := holdsStart_task (hf := Bool.eq_false_iff.mpr hf)
        (ti := (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD b.2 default).task).1)
        (by
          show (taskIndex (b.1.s.tasks.set _ _) _).1 = _
          rw [C5Frames.taskIndex_ids hmap]
          exact congrArg (fun x => (taskIndex b.1.s.tasks x).1) hid)
        (by
          show ((b.1.s.tasks.set _ _).getD _ default).id = _ ∧ ((b.1.s.tasks.set _ _).getD _ default).line = _ ∧
            ((b.1.s.tasks.set _ _).getD _ default).«at» = _
          rw [C5Frames.getD_set_self hlt]
          exact ⟨rfl, rfl, rfl⟩)
      constructor
      · try dsimp only
        refine Ok.enterReady (Pending.of_ok (Ok.holdsStart ?_ hlink)) ?_ ?_ ?_
        · exact ok_update (Ok.removeAgentWait (ok_startClose hb rfl ⟨rfl, rfl, w', hn', hstw⟩))
            (C5Frames.lines_putTask hb.lines hlink)
        · exact C5Frames.linked_getD (Ok.holdsStart (ok_update (Ok.removeAgentWait
            (ok_startClose hb rfl ⟨rfl, rfl, w', hn', hstw⟩)) (C5Frames.lines_putTask hb.lines hlink)) hlink).lines _
        · simp only [stepAt, hl, ha]
        · unfold MergeEntered
          intro _
          rw [hi, ha]
          dsimp only
          rw [hid, hplace]
          refine Or.inl (Or.inr (Or.inr (Or.inl ⟨?_, _, hwin, hep, rfl, rfl⟩)))
          rcases hst with ⟨hk, -⟩ | ⟨hk, hp, -⟩
          · exact Or.inl hk
          · exact Or.inr ⟨hk, hp⟩
      · intro x hx
        try dsimp only at hx
        rw [enterReady_agentWaiters, holdsStart_agentWaiters] at hx
        exact hXw _ _ x hx))

theorem Ok.tellPullRequestAtAnotherHead {s : State} {e : Event} {A : List Applied} {st : Stepping} {t : Task}
    {c : String} {pr : PullRequest} (h : Ok s e A st) : Ok s e A (tellPullRequestAtAnotherHead st t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' ok_step

theorem Ok.tellInputHead {s : State} {e : Event} {A : List Applied} {st : Stepping} {input source verdict head : String}
    (h : Ok s e A st) : Ok s e A (tellInputHead st input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' ok_step

theorem Ok.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Ok s e A st) :
    Ok s e A (queueAttestationRead st s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' ok_step

theorem Ok.keepAttestations {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : Ok s e A st) :
    Ok s e A (keepAttestations st ti r kept) := by
  ok_unfold [Workflow.keepAttestations]
  repeat' ok_step

theorem Ok.tellLateReview {st : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Ok s e A st) :
    Ok s e A (tellLateReview st ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' ok_step

theorem Ok.mergerCompleted {st : Stepping} {r : Report} {entry : Run} (h : Ok s e A st) :
    Ok s e A (mergerCompleted st r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' ok_step

theorem Ok.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Ok s e A st)
    (ht : C5Frames.Linked s t) : Ok s e A (holdRetro st ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' ok_step

theorem Ok.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {r : String} {n : Notice}
    (h : Ok s e A st) (ht : C5Frames.Linked s t) : Ok s e A (awaitChildren st ti t mb c r n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' ok_step

theorem Ok.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {r : String} {n : Notice}
    (h : Ok s e A st) (ht : C5Frames.Linked s t) : Ok s e A (holdsStart st t mb c r n).2 := by
  show OkP s e A _
  ok_unfold [Workflow.holdsStart]
  repeat' ok_step

theorem Ok.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} (h : Ok s e A st) :
    Ok s e A (tellStuckMergeState st t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' ok_step
  all_goals split <;> simpa [emit] using h.lines

theorem Ok.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : Ok s e A st) : Ok s e A (tellReviewerOnce st t row other kind words) := by
  ok_unfold [Workflow.tellReviewerOnce]
  repeat' ok_step

theorem Ok.openRound {st : Stepping} {ti : Nat} {w : StepRecord} (h : Ok s e A st) :
    Ok s e A (openRound st ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' ok_step

theorem Ok.stuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} (h : Ok s e A st) :
    Ok s e A (stuckRound st t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' ok_step

theorem Ok.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Ok s e A st) :
    Ok s e A (tellRejection st t row other) := by
  unfold Workflow.tellRejection
  split
  · exact Ok.tellReviewerOnce h
  · exact h

theorem Ok.approveAttestation {st : Stepping} {t : Task} {row : Row} (h : Ok s e A st) :
    Ok s e A (approveAttestation st t row).2 := by
  show OkP s e A _
  ok_unfold [Workflow.approveAttestation]
  repeat' ok_step

theorem Ok.rejectedAttestation {st : Stepping} {t : Task} {row : Row} (h : Ok s e A st) :
    Ok s e A (rejectedAttestation st t row).2 := by
  show OkP s e A _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' ok_step

theorem Ok.finishPass {st : Stepping} (h : Ok s e A st) : Ok s e A (finishPass st) := by
  ok_unfold [Workflow.finishPass]
  repeat' ok_step
  all_goals first
    | exact (Ok.queueAttestationRead (by assumption)).lines
    | exact C5Frames.linked_of_fields
        (C5Frames.linked_getD (Ok.queueAttestationRead (by assumption)).lines _) rfl rfl

theorem Ok.finishRounds {st : Stepping} : ∀ {n : Nat}, Ok s e A st → Ok s e A (finishRounds n st)
  | 0, h => h
  | n + 1, h => by
    unfold Workflow.finishRounds
    have h1 := Ok.finishPass h
    dsimp only
    split
    · exact h1
    · exact Ok.finishRounds h1

theorem Ok.finishAttested {st : Stepping} (h : Ok s e A st) : Ok s e A (finishAttested st) := Ok.finishRounds h

theorem Ok.mergeAttested {st : Stepping} {ti : Nat} (h : Ok s e A st) : Ok s e A (mergeAttested st ti).2 := by
  show OkP s e A _
  ok_unfold [Workflow.mergeAttested]
  repeat' ok_step

attribute [local irreducible] finishAttested mergeAttested

/-! ## Withdrawals and the effect that answers for them -/

/-- What answers for the moot of `o` by `by_`: an effect of `tail`, or, no longer wanted, the move of `o`'s task off
`o`'s place (`LeaveCause`). -/
def Answered (s : State) (e : Event) (by_ : Core.Withdrawal) (tail : List Effect) (o : Owed) : Prop :=
  by_ = Core.EntrySuperseded ∧
      ((∃ g ∈ tail, (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = o.task ∧
          g.owe.place = o.place ∧ g.owe.role = o.role ∧ MergeEntered s e o.task o.place ∧
          C5Frames.RoleNamed s o.task o.place o.role ∨
        g.kind = EffectJoin ∧ g.join.task = o.task ∧ C5Frames.JoinedByEvent s e o.task) ∨
        MergeTakeCause s tail o ∧ MergeEntered s e o.task o.place ∨
        MergeBaseCause s e o ∧ MergeEntered s e o.task o.place ∨
        AttestWaitCause s e o) ∨
    by_ = Core.RunEnd ∧ RunEnded s e tail o ∨
    by_ = Core.NoLongerWanted ∧ LeaveCause s e o

theorem paired_of_moots {st : Stepping} {by_ : Core.Withdrawal} {L : Core.EffectID} {l : List Owed} {tail : List Effect}
    (h : Paired s tail) : Paired s (emitted (mootOf st.s.issue by_) L l ++ tail) := by
  induction l generalizing L with
  | nil => exact h
  | cons o l ih =>
    simp only [emitted, List.cons_append]
    exact paired_cons_plain (by simp only [mootOf]; decide)
      (expects_none (by simp only [mootOf]; decide) (by simp only [mootOf]; decide)) ih

/-- A step that withdraws the owed tasks `m` matches by `by_`, then emits `tail`, which answers for each,
owes nothing but what it opens, closes nothing, and moots only as `MootOK` in the whole list. -/
theorem ok_of_block_in {st st' : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} {tail : List Effect}
    (h : (∀ g ∈ st.effects, g ∈ st'.effects) → OkIn s e st'.effects st)
    (hi : st'.s.issue = s.issue) (ho : st'.s.owner = s.owner) (ha : st'.s.applied = A)
    (heff : st'.effects = st.effects ++ (emitted (mootOf st.s.issue by_) st.s.lastEffect (st.s.owed.filter m) ++ tail))
    (howed : ∀ o ∈ st'.s.owed, o ∈ st.s.owed ∨ OwedBy tail o) (hp : Paired s tail)
    (hc : ∀ f ∈ tail, f.kind ≠ EffectClose)
    (hmt : (∀ g ∈ st.effects, g ∈ st'.effects) → (∀ g ∈ tail, g ∈ st'.effects) →
      ∀ f ∈ tail, f.kind = EffectMoot → MootOK s e st'.effects f)
    (hw : ∀ o ∈ st.s.owed, m o = true → Answered s e by_ tail o)
    (hlines : C5Frames.LinesFrom s st'.s.tasks) (hpull : st'.s.pullRequest = EventPull s e)
    (hwait : WaitersFrom st.s.agentWaiters tail st'.s.agentWaiters)
    (hgen : st'.s.generation = s.generation)
    (hset : st'.s.attests = s.attests ∧ st'.s.lingers = s.lingers) : Ok s e A st' := by
  have hE : ∀ g ∈ st.effects, g ∈ st'.effects := fun g hg => by rw [heff]; exact List.mem_append_left _ hg
  have hT : ∀ g ∈ tail, g ∈ st'.effects := fun g hg => by
    rw [heff]; exact List.mem_append_right _ (List.mem_append_right _ hg)
  have h := h hE
  refine ⟨hi, ho, ha, ⟨?_, ?_, ?_⟩, ?_, hlines, hpull, fun w hw' => ?_, hgen, hset⟩
  · rw [heff]
    exact paired_append s _ _ h.paired (paired_of_moots hp)
  · intro f hf hk
    have hf' := hf
    rw [heff] at hf'
    rcases List.mem_append.mp hf' with hf' | hf'
    · exact h.closes f hf' hk
    rcases List.mem_append.mp hf' with hf' | hf'
    · exact absurd ((mem_emitted_moot hf').1.symm.trans hk) (by decide)
    · exact absurd hk (hc f hf')
  · intro f hf hk
    have hf' := hf
    rw [heff] at hf'
    rcases List.mem_append.mp hf' with hf' | hf'
    · exact h.moots f hf' hk
    rcases List.mem_append.mp hf' with hf' | hf'
    · obtain ⟨o, ho', hfo⟩ := mem_emitted hf'
      obtain ⟨hol, hmo⟩ := List.mem_filter.mp ho'
      have hfm : f.moot = (mootOf st.s.issue by_ o).moot := by rw [hfo]
      refine Or.inl ⟨o, (h.owed o hol).imp id fun ⟨g, hg, r⟩ => ⟨g, hE g hg, r⟩, ?_, ?_⟩
      · rw [hfm]
        simp only [mootOf, h.issue]
      · have hby : f.moot.by_ = by_ := by rw [hfm]; rfl
        rw [hby]
        rcases hw o hol hmo with ⟨h1, hcauses⟩ | ⟨h1, h0, g, hg, hr⟩ | hl
        · refine Or.inl ⟨h1, ?_⟩
          rcases hcauses with ⟨g, hg, hr⟩ | ⟨⟨⟨g, hg, hr⟩, hmg⟩, hen⟩ | hb
          · exact Or.inl ⟨g, hT g hg, hr⟩
          · exact Or.inr (Or.inl ⟨⟨⟨g, hT g hg, hr⟩, hmg⟩, hen⟩)
          · exact Or.inr (Or.inr hb)
        · exact Or.inr (Or.inl ⟨h1, h0, g, hT g hg, hr⟩)
        · exact Or.inr (Or.inr hl)
    · exact hmt hE hT f hf' hk
  · intro o hoo
    rcases howed o hoo with hoo | ⟨g, hg, hr⟩
    · exact (h.owed o hoo).imp id fun ⟨g, hg, r⟩ => ⟨g, hE g hg, r⟩
    · exact Or.inr ⟨g, hT g hg, hr⟩
  · rw [heff]
    exact waiters_after h.waiters (hwait.mono fun g hg => List.mem_append_right _ hg) w hw'

/-- `ok_of_block_in` from an `Ok` stepping, for a tail that closes and moots nothing. -/
theorem ok_of_block {st st' : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} {tail : List Effect}
    (h : Ok s e A st) (hi : st'.s.issue = s.issue) (ho : st'.s.owner = s.owner) (ha : st'.s.applied = A)
    (heff : st'.effects = st.effects ++ (emitted (mootOf st.s.issue by_) st.s.lastEffect (st.s.owed.filter m) ++ tail))
    (howed : ∀ o ∈ st'.s.owed, o ∈ st.s.owed ∨ OwedBy tail o) (hp : Paired s tail)
    (hk : ∀ f ∈ tail, f.kind ≠ EffectClose ∧ f.kind ≠ EffectMoot)
    (hw : ∀ o ∈ st.s.owed, m o = true → Answered s e by_ tail o)
    (hlines : C5Frames.LinesFrom s st'.s.tasks) (hpull : st'.s.pullRequest = EventPull s e)
    (hwait : WaitersFrom st.s.agentWaiters tail st'.s.agentWaiters)
    (hgen : st'.s.generation = s.generation := by ok_gen)
    (hset : st'.s.attests = s.attests ∧ st'.s.lingers = s.lingers := by ok_set) : Ok s e A st' :=
  ok_of_block_in (fun hF => h.okIn hF) hi ho ha heff howed hp
    (fun f hf => (hk f hf).1) (fun _ _ f hf hm => absurd hm (hk f hf).2) hw hlines hpull hwait hgen hset

/-- `ok_of_block` from a pending stepping whose task the block stops or enters again by its word. -/
theorem ok_of_pending {st st' : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} {tail : List Effect}
    {task : String} {word : Core.Withdrawal}
    (h : Pending s e A task word st) (hcause : TaskWithdrawnBy s e tail task word)
    (hi : st'.s.issue = s.issue) (ho : st'.s.owner = s.owner) (ha : st'.s.applied = A)
    (heff : st'.effects = st.effects ++ (emitted (mootOf st.s.issue by_) st.s.lastEffect (st.s.owed.filter m) ++ tail))
    (howed : ∀ o ∈ st'.s.owed, o ∈ st.s.owed ∨ OwedBy tail o) (hp : Paired s tail)
    (hk : ∀ f ∈ tail, f.kind ≠ EffectClose ∧ f.kind ≠ EffectMoot)
    (hw : ∀ o ∈ st.s.owed, m o = true → Answered s e by_ tail o)
    (hlines : C5Frames.LinesFrom s st'.s.tasks) (hpull : st'.s.pullRequest = EventPull s e)
    (hwait : WaitersFrom st.s.agentWaiters tail st'.s.agentWaiters)
    (hgen : st'.s.generation = s.generation)
    (hset : st'.s.attests = s.attests ∧ st'.s.lingers = s.lingers) : Ok s e A st' :=
  ok_of_block_in (fun hF => h.okIn hF (hcause.mono fun g hg => by
      rw [heff]; exact List.mem_append_right _ (List.mem_append_right _ hg))) hi ho ha heff howed hp
    (fun f hf => (hk f hf).1) (fun _ _ f hf hm => absurd hm (hk f hf).2) hw hlines hpull hwait hgen hset

/-- `ok_of_block_in` from a pending stepping whose task the block's tail enters again by its word. -/
theorem ok_of_pending_in {st st' : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} {tail : List Effect}
    {task : String} {word : Core.Withdrawal}
    (h : Pending s e A task word st) (hcause : TaskWithdrawnBy s e tail task word)
    (hi : st'.s.issue = s.issue) (ho : st'.s.owner = s.owner) (ha : st'.s.applied = A)
    (heff : st'.effects = st.effects ++ (emitted (mootOf st.s.issue by_) st.s.lastEffect (st.s.owed.filter m) ++ tail))
    (howed : ∀ o ∈ st'.s.owed, o ∈ st.s.owed ∨ OwedBy tail o) (hp : Paired s tail)
    (hc : ∀ f ∈ tail, f.kind ≠ EffectClose)
    (hmt : (∀ g ∈ st.effects, g ∈ st'.effects) → (∀ g ∈ tail, g ∈ st'.effects) →
      ∀ f ∈ tail, f.kind = EffectMoot → MootOK s e st'.effects f)
    (hw : ∀ o ∈ st.s.owed, m o = true → Answered s e by_ tail o)
    (hlines : C5Frames.LinesFrom s st'.s.tasks) (hpull : st'.s.pullRequest = EventPull s e)
    (hwait : WaitersFrom st.s.agentWaiters tail st'.s.agentWaiters)
    (hgen : st'.s.generation = s.generation)
    (hset : st'.s.attests = s.attests ∧ st'.s.lingers = s.lingers) : Ok s e A st' :=
  ok_of_block_in (fun hF => h.okIn hF (hcause.mono fun g hg => by
      rw [heff]; exact List.mem_append_right _ (List.mem_append_right _ hg))) hi ho ha heff howed hp
    hc hmt hw hlines hpull hwait hgen hset

/-- The attestation wait of `t` at its place: the owed tasks of its place and role are withdrawn, at an event that
runs the attestation passes (`AttestWaitCause`). -/
theorem ok_moot_attestWait {st : Stepping} {t : Task} {m : Owed → Bool} (h : Ok s e A st) (ht : C5Frames.Linked s t)
    (hev : MergeEntered s e t.id (t.«at» + 1))
    (hm : ∀ o, m o = true → o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role) :
    Ok s e A (mootOwed st m Core.EntrySuperseded) := by
  refine ok_of_block (m := m) (by_ := Core.EntrySuperseded) (tail := []) h ?_ ?_ ?_ ?_ ?_ trivial (by simp) ?_ ?_ ?_ ?_
    (by simpa only [mootOwed_eq] using h.generation) (by simpa only [mootOwed_eq] using h.settings)
  · simpa only [mootOwed_eq] using h.issue
  · simpa only [mootOwed_eq] using h.owner
  · simpa only [mootOwed_eq] using h.applied
  · simp only [mootOwed_eq, List.append_nil]
  · intro o ho
    simp only [mootOwed_eq, List.mem_filter] at ho
    exact Or.inl ho.1
  · intro o _ hmo
    obtain ⟨hid, hp, hr⟩ := hm o hmo
    refine Or.inl ⟨rfl, Or.inr (Or.inr (Or.inr ⟨?_, ?_⟩))⟩
    · rw [hid, hp]; exact hev
    · rw [hid, hp, hr]
      exact C5Frames.role_named ht t.«at»
  · simpa only [mootOwed_eq] using h.lines
  · simpa only [mootOwed_eq] using h.pull
  · exact WaitersFrom.of_eq (by simp only [mootOwed_eq])

/-- `waitAttestation` at an event that runs the attestation passes: the attestation wait's withdrawal, the task's
occupant forgotten, and the task waiting. -/
theorem Ok.waitAttestation {st : Stepping} {ti : Nat} (h : Ok s e A st)
    (hev : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)) :
    Ok s e A (waitAttestation st ti) := by
  have hm : Ok s e A (mootOwed st (waitMatch (st.s.tasks.getD ti default)) Core.EntrySuperseded) :=
    ok_moot_attestWait h (C5Frames.linked_getD h.lines ti) hev (fun o hmo => by
      simp only [waitMatch, Bool.and_eq_true, beq_iff_eq] at hmo
      exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩)
  have hput : ∀ q : Stepping, Ok s e A q → q.s.tasks = st.s.tasks →
      Ok s e A { Workflow.forgetRunningAgent q (st.s.tasks.getD ti default).id with
        s.tasks := putTask (Workflow.forgetRunningAgent q (st.s.tasks.getD ti default).id).s.tasks ti
          { st.s.tasks.getD ti default with wait := WaitAttestation } } := by
    intro q hq hqt
    have hf := Ok.forgetRunningAgent (task := (st.s.tasks.getD ti default).id) hq
    have hft : (Workflow.forgetRunningAgent q (st.s.tasks.getD ti default).id).s.tasks = st.s.tasks := by
      rw [SettleFrame.forgetRunningAgent_tasks, hqt]
    refine ok_update hf ?_
    rw [hft]
    exact C5Frames.lines_putTask h.lines (C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl)
  unfold Workflow.waitAttestation
  dsimp only
  split
  · exact hput _ hm (SettleFrame.mootOwed_tasks _ _ _)
  · exact h

/-- The task the merge's gate reads stays the task the pass recorded: the same id and place. -/
theorem gate_entered {st : Stepping} {ti : Nat} {x : Task}
    (hev : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1))
    (hxid : x.id = (st.s.tasks.getD ti default).id) (hxat : x.«at» = (st.s.tasks.getD ti default).«at») :
    MergeEntered s e
      ((mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti).2.s.tasks.getD ti default).id
      (((mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti).2.s.tasks.getD ti default).«at» + 1) := by
  have hP : ((putTask st.s.tasks ti x).getD ti default).id = (st.s.tasks.getD ti default).id ∧
      ((putTask st.s.tasks ti x).getD ti default).«at» = (st.s.tasks.getD ti default).«at» := by
    by_cases hi : ti < st.s.tasks.length
    · unfold putTask; rw [SettleFrame.getD_set_self hi]; exact ⟨hxid, hxat⟩
    · have hl : putTask st.s.tasks ti x = st.s.tasks := by
        unfold putTask; exact List.set_eq_of_length_le (by omega)
      rw [hl]; exact ⟨rfl, rfl⟩
  have hW := SettleFrame.whole_mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti
  have key : ((mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti).2.s.tasks.getD ti default).id =
        (st.s.tasks.getD ti default).id ∧
      ((mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti).2.s.tasks.getD ti default).«at» =
        (st.s.tasks.getD ti default).«at» := by
    rcases hW.2 ti with h | ⟨_, h⟩ <;> rw [h] <;> exact hP
  rw [key.1, key.2]
  exact hev

set_option maxHeartbeats 1000000 in
theorem Ok.passAttested {st : Stepping} {ti : Nat} (h : Ok s e A st)
    (hev : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)) :
    Ok s e A (passAttested st ti).2 := by
  have hM : ∀ (X : Task) (j : Nat), X.id = (st.s.tasks.getD ti default).id →
      X.line = (st.s.tasks.getD ti default).line → X.pullState = (st.s.tasks.getD ti default).pullState →
      X.pullMergedIntoIssueBase = (st.s.tasks.getD ti default).pullMergedIntoIssueBase →
      Ok s e A (Workflow.mergeAttested { st with s.tasks := putTask st.s.tasks ti X } j).2 := fun X j hid hl hps hpm =>
    Ok.mergeAttested (ok_update h (C5Frames.lines_putTask h.lines
      (C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) hid hl hps hpm)))
  show OkP s e A _
  ok_unfold [Workflow.passAttested]
  repeat' ok_step
  all_goals first
    | (refine gate_entered hev ?_ ?_ <;>
        (first | rfl | (dsimp only; done) | (dsimp only; (repeat' split) <;> first | rfl | simp_all) | ((repeat' split) <;> first | rfl | simp_all)))
    | (refine (hM _ _ ?_ ?_ ?_ ?_).lines <;>
        (first | rfl | (dsimp only; done) | (dsimp only; (repeat' split) <;> first | rfl | simp_all) | ((repeat' split) <;> first | rfl | simp_all)))
    | exact C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl
    | (refine C5Frames.linked_of_fields (C5Frames.linked_getD ?_ _) rfl rfl
       refine (hM _ _ ?_ ?_ ?_ ?_).lines <;>
        (first | rfl | (dsimp only; done) | (dsimp only; (repeat' split) <;> first | rfl | simp_all) | ((repeat' split) <;> first | rfl | simp_all)))

theorem mem_put {α : Type} [Inhabited α] {l : List α} {v x : α} {cmp : α → α → Ordering}
    (h : x ∈ put l v cmp) : x ∈ l ∨ x = v := by
  unfold put at h
  dsimp only at h
  split at h
  · exact List.mem_or_eq_of_mem_set h
  · simp only [List.mem_append, List.mem_cons] at h
    rcases h with h | h | h
    · exact Or.inl (List.mem_of_mem_take h)
    · exact Or.inr h
    · exact Or.inl (List.mem_of_mem_drop h)

/-- An entry whose agent is busy: the owed tasks of its place and role are withdrawn, the task's other
held starts are withdrawn, and `await_agent` holds its start, with its `Open`. `q` is the withdrawal's stepping,
or one that keeps every field `Ok` reads of it (`AwaitAgent` forgets the task's running agent between them);
`hent` is the event's entry of the task at its place, which the withdrawal's cause names. -/
theorem ok_moot_waitAgent {st q : Stepping} {m : Owed → Bool} {t : Task} {step : LineStep} {start : Owe}
    {since : Core.Time} (h : Ok s e A st) (ht : C5Frames.Linked s t)
    (hm : ∀ o, m o = true → o.task = t.id ∧ o.place = t.«at» ∧ o.role = step.role)
    (hent : MergeEntered s e t.id t.«at») (hrole : C5Frames.RoleNamed s t.id t.«at» step.role)
    (hq : Keeps (mootOwed st m Core.EntrySuperseded) q) :
    Ok s e A (waitAgent q t step start since) := by
  have hsm := startMoots_mootAgentTask q t.id Core.EntrySuperseded
  generalize hmid : mootAgentTask q t.id Core.EntrySuperseded = mid at hsm
  obtain ⟨l, hl, hlk⟩ := hsm.effects
  have hmidi : mid.s.issue = s.issue := by rw [hsm.issue, hq.issue, mootOwed_eq]; exact h.issue
  have hmido : mid.s.owner = s.owner := by rw [hsm.owner, hq.owner, mootOwed_eq]; exact h.owner
  have hqe : q.effects = st.effects ++ emitted (mootOf st.s.issue Core.EntrySuperseded) st.s.lastEffect
      (st.s.owed.filter m) := by rw [hq.effects, mootOwed_eq]
  have hqw : ∀ w ∈ q.s.agentWaiters, w.episode = 0 ∨ StartOpen s (st.effects ++ []) w :=
    waiters_after h.waiters (by simpa only [mootOwed_eq] using hq.waiters)
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, hmid, emit_eq]
  let o : Owe := { (default : Owe) with
    claim := start.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
    movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed,
    groupReports := start.groupReports }
  let held : Effect := { (default : Effect) with
    id := mid.s.lastEffect + 1, kind := EffectAwaitAgent, owe := o,
    agentWait := { generation := mid.s.generation, since := since, agent := (agentOfStep step start.claim).planned,
                   claimAgent := (agentOfStep step start.claim).claim } }
  let opened : Effect := { (default : Effect) with
    id := mid.s.lastEffect + 1 + 1, kind := EffectOpen,
    «open» := { kind := "start", subject := startSubject s.issue t.id t.«at» step.role,
                episode := mid.s.lastEffect + 1, owner := s.owner, workLimit := Core.StartBound, «until» := 0 } }
  refine ok_of_block_in (st := st) (m := m) (by_ := Core.EntrySuperseded) (tail := l ++ [held, opened])
    (fun hF => h.okIn hF) ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_
  · simpa only [emit_eq] using hmidi
  · simpa only [emit_eq] using hmido
  · simp only [emit_eq, hsm.applied, hq.applied, mootOwed_eq]; exact h.applied
  · simp only [emit_eq, hl, hqe, List.append_assoc, List.cons_append, List.nil_append, held, opened, o,
      hmidi, hmido, agentWaitSubject, startSubject]
  · intro x hx
    simp only [emit_eq, hsm.owed, hq.owed, mootOwed_eq, List.mem_filter] at hx
    exact Or.inl hx.1
  · refine paired_append s _ _ (paired_moots fun f hf => (hlk f hf).1)
      (paired_pair (show EffectAwaitAgent ≠ EffectOpen by decide) (o := opened.open) ?_ rfl rfl trivial)
    simp only [expects, held, opened, o, show ¬ (EffectAwaitAgent = EffectOweTask ∨ EffectAwaitAgent = EffectOweEntry)
      by decide, false_and, ↓reduceIte]
  · intro f hf
    rcases List.mem_append.mp hf with hf | hf
    · rw [(hlk f hf).1]; decide
    · simp only [List.mem_cons, List.mem_nil_iff, or_false] at hf
      rcases hf with rfl | rfl
      · exact (show EffectAwaitAgent ≠ EffectClose by decide)
      · exact (show EffectOpen ≠ EffectClose by decide)
  · intro hE hT f hf hk
    rcases List.mem_append.mp hf with hf | hf
    · refine taskMoot_ok (a := q) (E := st.effects ++ []) (by rw [hq.issue, mootOwed_eq]; exact h.issue)
        (by rw [hq.generation, mootOwed_eq]; exact h.generation) hqw
        (fun g hg => hE g (by simpa only [List.append_nil] using hg)) ?_ (hlk f hf).2
      exact ⟨rfl, Or.inl ⟨held, hT held (List.mem_append_right _ List.mem_cons_self), Or.inr rfl, rfl, hent⟩⟩
    · simp only [List.mem_cons, List.mem_nil_iff, or_false] at hf
      rcases hf with rfl | rfl
      · exact absurd hk (show EffectAwaitAgent ≠ EffectMoot by decide)
      · exact absurd hk (show EffectOpen ≠ EffectMoot by decide)
  · intro x _ hmx
    obtain ⟨h1, h2, h3⟩ := hm x hmx
    exact Or.inl ⟨rfl, Or.inl ⟨held, List.mem_append_right _ List.mem_cons_self,
      Or.inl ⟨Or.inr rfl, h1.symm, h2.symm, h3.symm, by rw [h1, h2]; exact hent, by rw [h1, h2, h3]; exact hrole⟩⟩⟩
  · simp only [emit_eq]
    rw [hsm.tasks, hq.tasks, mootOwed_eq]
    exact C5Frames.lines_putTask h.lines (C5Frames.linked_of_fields ht rfl rfl)
  · simp only [emit_eq]
    rw [hsm.pull, hq.pull, mootOwed_eq]
    exact h.pull
  · intro x hx
    dsimp only at hx
    rcases mem_put hx with hx | hx
    · have hxq := hsm.waiters x hx
      rcases (show WaitersFrom st.s.agentWaiters [] q.s.agentWaiters by
          simpa only [mootOwed_eq] using hq.waiters) x hxq with ⟨w0, hw0, hs⟩ | ⟨g, hg, -⟩
      · exact Or.inl ⟨w0, hw0, hs⟩
      · exact absurd hg List.not_mem_nil
    · subst hx
      exact Or.inr ⟨held, List.mem_append_right _ List.mem_cons_self, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · simp only [emit_eq]
    rw [hsm.generation, hq.generation, mootOwed_eq]
    exact h.generation
  · simp only [emit_eq]
    rw [hsm.settings.1, hsm.settings.2, hq.settings.1, hq.settings.2, mootOwed_eq]
    exact h.settings

/-- A member's entry whose agent is busy (`enterMember`): the owed tasks of its place and role are withdrawn, the
member's own held starts are withdrawn (`mootAgentMember`), and `await_agent` holds its start at its place, with its
`Open`. The stepping it starts from may be pending on held starts of its task that its group's entry withdrew
(`enterGroup`): that `await_agent` enters the task again, at the member's place, and answers for them. -/
theorem ok_moot_waitMember {st q : Stepping} {m : Owed → Bool} {t : Task} {p : Int64} {step : LineStep}
    {start : Owe} {since : Core.Time} (h : Pending s e A t.id Core.EntrySuperseded st)
    (hm : ∀ o, m o = true → o.task = t.id ∧ o.place = p ∧ o.role = step.role)
    (hent : MergeEntered s e t.id p) (hrole : C5Frames.RoleNamed s t.id p step.role)
    (hq : Keeps (mootOwed st m Core.EntrySuperseded) q) :
    Ok s e A (waitMember q t p step start since) := by
  have hsm := startMoots_mootAgentMember q t.id p Core.EntrySuperseded
  generalize hmid : mootAgentMember q t.id p Core.EntrySuperseded = mid at hsm
  obtain ⟨l, hl, hlk⟩ := hsm.effects
  have hmidi : mid.s.issue = s.issue := by rw [hsm.issue, hq.issue, mootOwed_eq]; exact h.issue
  have hmido : mid.s.owner = s.owner := by rw [hsm.owner, hq.owner, mootOwed_eq]; exact h.owner
  have hqe : q.effects = st.effects ++ emitted (mootOf st.s.issue Core.EntrySuperseded) st.s.lastEffect
      (st.s.owed.filter m) := by rw [hq.effects, mootOwed_eq]
  have hqw : ∀ w ∈ q.s.agentWaiters, w.episode = 0 ∨ StartOpen s (st.effects ++ []) w :=
    waiters_after h.waiters (by simpa only [mootOwed_eq] using hq.waiters)
  unfold waitMember
  simp only [Id.run_bind, Id.run_pure, hmid, emit_eq]
  let o : Owe := { (default : Owe) with
    claim := start.claim, role := step.role, task := t.id, place := p, phase := step.phase,
    movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed,
    groupReports := start.groupReports }
  let held : Effect := { (default : Effect) with
    id := mid.s.lastEffect + 1, kind := EffectAwaitAgent, owe := o,
    agentWait := { generation := mid.s.generation, since := since, agent := (agentOfStep step start.claim).planned,
                   claimAgent := (agentOfStep step start.claim).claim } }
  let opened : Effect := { (default : Effect) with
    id := mid.s.lastEffect + 1 + 1, kind := EffectOpen,
    «open» := { kind := "start", subject := startSubject s.issue t.id p step.role,
                episode := mid.s.lastEffect + 1, owner := s.owner, workLimit := Core.StartBound, «until» := 0 } }
  refine ok_of_pending_in (st := st) (m := m) (by_ := Core.EntrySuperseded) (tail := l ++ [held, opened]) h
    ⟨rfl, Or.inl ⟨held, List.mem_append_right _ List.mem_cons_self, Or.inr rfl, rfl, hent⟩⟩
    ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_
  · simpa only [emit_eq] using hmidi
  · simpa only [emit_eq] using hmido
  · simp only [emit_eq, hsm.applied, hq.applied, mootOwed_eq]; exact h.applied
  · simp only [emit_eq, hl, hqe, List.append_assoc, List.cons_append, List.nil_append, held, opened, o,
      hmidi, hmido, agentWaitSubject, startSubject, waiterOfAwait]
  · intro x hx
    simp only [emit_eq, hsm.owed, hq.owed, mootOwed_eq, List.mem_filter] at hx
    exact Or.inl hx.1
  · refine paired_append s _ _ (paired_moots fun f hf => (hlk f hf).1)
      (paired_pair (show EffectAwaitAgent ≠ EffectOpen by decide) (o := opened.open) ?_ rfl rfl trivial)
    simp only [expects, held, opened, o, show ¬ (EffectAwaitAgent = EffectOweTask ∨ EffectAwaitAgent = EffectOweEntry)
      by decide, false_and, ↓reduceIte]
  · intro f hf
    rcases List.mem_append.mp hf with hf | hf
    · rw [(hlk f hf).1]; decide
    · simp only [List.mem_cons, List.mem_nil_iff, or_false] at hf
      rcases hf with rfl | rfl
      · exact (show EffectAwaitAgent ≠ EffectClose by decide)
      · exact (show EffectOpen ≠ EffectClose by decide)
  · intro hE hT f hf hk
    rcases List.mem_append.mp hf with hf | hf
    · refine taskMoot_ok (a := q) (E := st.effects ++ []) (by rw [hq.issue, mootOwed_eq]; exact h.issue)
        (by rw [hq.generation, mootOwed_eq]; exact h.generation) hqw
        (fun g hg => hE g (by simpa only [List.append_nil] using hg)) ?_ (hlk f hf).2
      exact ⟨rfl, Or.inl ⟨held, hT held (List.mem_append_right _ List.mem_cons_self), Or.inr rfl, rfl, hent⟩⟩
    · simp only [List.mem_cons, List.mem_nil_iff, or_false] at hf
      rcases hf with rfl | rfl
      · exact absurd hk (show EffectAwaitAgent ≠ EffectMoot by decide)
      · exact absurd hk (show EffectOpen ≠ EffectMoot by decide)
  · intro x _ hmx
    obtain ⟨h1, h2, h3⟩ := hm x hmx
    exact Or.inl ⟨rfl, Or.inl ⟨held, List.mem_append_right _ List.mem_cons_self,
      Or.inl ⟨Or.inr rfl, h1.symm, h2.symm, h3.symm, by rw [h1, h2]; exact hent, by rw [h1, h2, h3]; exact hrole⟩⟩⟩
  · simp only [emit_eq]
    rw [hsm.tasks, hq.tasks, mootOwed_eq]
    exact h.lines
  · simp only [emit_eq]
    rw [hsm.pull, hq.pull, mootOwed_eq]
    exact h.pull
  · intro x hx
    dsimp only at hx
    rcases mem_put hx with hx | hx
    · have hxq := hsm.waiters x hx
      rcases (show WaitersFrom st.s.agentWaiters [] q.s.agentWaiters by
          simpa only [mootOwed_eq] using hq.waiters) x hxq with ⟨w0, hw0, hs⟩ | ⟨g, hg, -⟩
      · exact Or.inl ⟨w0, hw0, hs⟩
      · exact absurd hg List.not_mem_nil
    · subst hx
      exact Or.inr ⟨held, List.mem_append_right _ List.mem_cons_self, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · simp only [emit_eq]
    rw [hsm.generation, hq.generation, mootOwed_eq]
    exact h.generation
  · simp only [emit_eq]
    rw [hsm.settings.1, hsm.settings.2, hq.settings.1, hq.settings.2, mootOwed_eq]
    exact h.settings

/-- An owe of a task's place and role withdraws what that task owes there, where the event enters it there
(`hent`). -/
theorem ok_moot_owe {st : Stepping} {m : Owed → Bool} {ow : Owe} (h : Pending s e A ow.task Core.EntrySuperseded st)
    (hm : ∀ o, m o = true → o.task = ow.task ∧ o.place = ow.place ∧ o.role = ow.role) (hr : ow.resent = false)
    (hent : MergeEntered s e ow.task ow.place) (hrole : C5Frames.RoleNamed s ow.task ow.place ow.role) :
    Ok s e A (owe (mootOwed st m Core.EntrySuperseded) EffectOweTask ow) := by
  have hpair : Paired s (owedEffects (mootOwed st m Core.EntrySuperseded).s EffectOweTask
      ((mootOwed st m Core.EntrySuperseded).s.lastEffect + 1) ow) := by
    refine paired_pair (show EffectOweTask ≠ EffectOpen by decide) (o := ?_) ?_ rfl ?_ trivial
    · exact { kind := ObligationStep, subject := subjectOf s.issue ow.task ow.place ow.role ow.entry,
              episode := (mootOwed st m Core.EntrySuperseded).s.lastEffect + 1, owner := s.owner,
              workLimit := Core.DeliverBound, «until» := 0 }
    · simp only [expects, true_or, hr, and_self, ↓reduceIte]
    · simp only [owedEffects, mootOwed_eq, h.issue, h.owner]
  refine ok_of_pending (m := m) (by_ := Core.EntrySuperseded) (tail := owedEffects (mootOwed st m Core.EntrySuperseded).s
      EffectOweTask ((mootOwed st m Core.EntrySuperseded).s.lastEffect + 1) ow) h
    ⟨rfl, Or.inl ⟨_, List.mem_cons_self, Or.inl rfl, rfl, hent⟩⟩ ?_ ?_ ?_ ?_ ?_ hpair ?_ ?_ ?_
    (by simpa only [owe_eq, mootOwed_eq] using h.pull) (WaitersFrom.of_eq (by simp only [owe_eq, mootOwed_eq]))
    (by simpa only [owe_eq, mootOwed_eq] using h.generation) (by simpa only [owe_eq, mootOwed_eq] using h.settings)
  · simp only [owe_eq, mootOwed_eq, h.issue]
  · simp only [owe_eq, mootOwed_eq, h.owner]
  · simp only [owe_eq, mootOwed_eq, h.applied]
  · simp only [owe_eq, mootOwed_eq, List.append_assoc]
  · intro o ho
    simp only [owe_eq, mootOwed_eq, List.mem_append, List.mem_filter, List.mem_singleton] at ho
    rcases ho with ⟨ho, -⟩ | rfl
    · exact Or.inl ho
    · simp only [mootOwed_eq]
      exact Or.inr ⟨_, List.mem_cons_self, Or.inl rfl, hr, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · intro f hf
    simp only [owedEffects, List.mem_cons, List.mem_nil_iff, or_false] at hf
    rcases hf with rfl | rfl
    · exact ⟨show EffectOweTask ≠ EffectClose by decide, show EffectOweTask ≠ EffectMoot by decide⟩
    · exact ⟨show EffectOpen ≠ EffectClose by decide, show EffectOpen ≠ EffectMoot by decide⟩
  · intro o _ hmo
    obtain ⟨h1, h2, h3⟩ := hm o hmo
    exact Or.inl ⟨rfl, Or.inl ⟨_, List.mem_cons_self,
      Or.inl ⟨Or.inl rfl, h1.symm, h2.symm, h3.symm, by rw [h1, h2]; exact hent, by rw [h1, h2, h3]; exact hrole⟩⟩⟩
  · simpa only [owe_eq, mootOwed_eq] using h.lines

theorem ok_moot_owe_frame {st mid : Stepping} {m : Owed → Bool} {ow : Owe}
    (h : Pending s e A ow.task Core.EntrySuperseded st)
    (hm : ∀ o, m o = true → o.task = ow.task ∧ o.place = ow.place ∧ o.role = ow.role)
    (hr : ow.resent = false) (hent : MergeEntered s e ow.task ow.place)
    (hrole : C5Frames.RoleNamed s ow.task ow.place ow.role)
    (hi : mid.s.issue = (mootOwed st m Core.EntrySuperseded).s.issue)
    (ho : mid.s.owner = (mootOwed st m Core.EntrySuperseded).s.owner)
    (ha : mid.s.applied = (mootOwed st m Core.EntrySuperseded).s.applied)
    (hd : mid.s.owed = (mootOwed st m Core.EntrySuperseded).s.owed)
    (hl : mid.s.lastEffect = (mootOwed st m Core.EntrySuperseded).s.lastEffect)
    (he : mid.effects = (mootOwed st m Core.EntrySuperseded).effects)
    (hln : mid.s.tasks = st.s.tasks) (hpull : mid.s.pullRequest = st.s.pullRequest)
    (hwt : mid.s.agentWaiters = st.s.agentWaiters) (hg : mid.s.generation = st.s.generation)
    (hset : mid.s.attests = st.s.attests ∧ mid.s.lingers = st.s.lingers) :
    Ok s e A (owe mid EffectOweTask ow) := by
  have base := ok_moot_owe h hm hr hent hrole
  have heff : (owe mid EffectOweTask ow).effects =
      (owe (mootOwed st m Core.EntrySuperseded) EffectOweTask ow).effects := by
    simp only [owe_eq, owedEffects, he, hi, ho, hl]
  have owed : (owe mid EffectOweTask ow).s.owed =
      (owe (mootOwed st m Core.EntrySuperseded) EffectOweTask ow).s.owed := by
    simp only [owe_eq, hd, hl]
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · simpa only [owe_eq, hi, mootOwed_eq] using h.issue
  · simpa only [owe_eq, ho, mootOwed_eq] using h.owner
  · simpa only [owe_eq, ha, mootOwed_eq] using h.applied
  · rw [heff]; exact base.good
  · intro o hmem
    rw [owed] at hmem
    rw [heff]
    exact base.owed o hmem
  · simpa only [owe_eq, hln] using h.lines
  · simpa only [owe_eq, hpull] using h.pull
  · intro w hw
    have hw' : w ∈ (owe (mootOwed st m Core.EntrySuperseded) EffectOweTask ow).s.agentWaiters := by
      simpa only [owe_eq, hwt, mootOwed_eq] using hw
    rw [heff]
    exact base.waiters w hw'
  · simpa only [owe_eq, hg] using h.generation
  · simp only [owe_eq, hset.1, hset.2]
    exact h.settings

theorem ok_moot_mergeBase {st : Stepping} {t : Task} {m : Owed → Bool}
    (h : Pending s e A t.id Core.EntrySuperseded st) (ht : C5Frames.Linked s t)
    (hphase : (stepAt t t.«at»).1.phase = Merging)
    (hstate : t.pullState = PullRequestMerged)
    (hbase : t.pullMergedIntoIssueBase = true)
    (hm : ∀ o, m o = true → o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role)
    (hent : MergeEntered s e t.id t.«at») :
    Ok s e A (mootOwed st m Core.EntrySuperseded) := by
  obtain ⟨original, horig, hid', hphase', -, hps, hpm⟩ := C5Frames.linked_merging_pull ht hphase
  refine ok_of_pending (m := m) (by_ := Core.EntrySuperseded) (tail := []) h
    ⟨rfl, Or.inr (Or.inr (Or.inl ⟨original, horig, hid', hps.trans hstate, hpm.trans hbase, t.«at», hphase',
      hid' ▸ hent⟩))⟩ ?_ ?_ ?_ ?_ ?_ trivial ?_ ?_ ?_ ?_
    (WaitersFrom.of_eq (by simp only [mootOwed_eq])) (by simpa only [mootOwed_eq] using h.generation)
    (by simpa only [mootOwed_eq] using h.settings)
  · simpa only [mootOwed_eq] using h.issue
  · simpa only [mootOwed_eq] using h.owner
  · simpa only [mootOwed_eq] using h.applied
  · simp only [mootOwed_eq, List.append_nil]
  · intro o ho
    simp only [mootOwed_eq, List.mem_filter] at ho
    exact Or.inl ho.1
  · simp
  · intro o _ hmo
    obtain ⟨hid, hp, hr⟩ := hm o hmo
    obtain ⟨original, horig, hid', hphase', hrole', hps, hpm⟩ := C5Frames.linked_merging_pull ht hphase
    refine Or.inl ⟨rfl, Or.inr (Or.inr (Or.inl ⟨?_, by rw [hid, hp]; exact hent⟩))⟩
    refine ⟨original, horig, hid'.trans hid.symm, hps.trans hstate, hpm.trans hbase, ?_, ?_⟩
    · rw [hp]; exact hphase'
    · rw [hp]; exact hrole'.trans hr.symm
  · simpa only [mootOwed_eq] using h.lines
  · simpa only [mootOwed_eq] using h.pull

/-- The place after a place is another place: Int64's `+ 1` wraps, and never to the same value. -/
theorem int64_add_one_ne (x : Int64) : x + 1 ≠ x := by
  intro h
  have h2 := congrArg (fun y : Int64 => y.toBitVec.toNat) h
  have hlt := x.toBitVec.isLt
  simp only [Int64.toBitVec_add, BitVec.toNat_add] at h2
  simp at h2
  omega

/-- The withdrawal of the place a task leaves (LEGION's decision of 2026-12-19 04:37:14Z): each start it moots, no
longer wanted, is owed to the task `id` at `p`, which the event moves that task off (`hleft`: it enters it at another
place). -/
theorem ok_moot_left {st : Stepping} {id : String} {p : Int64} (h : Ok s e A st)
    (hleft : C5Frames.DistinctTasks s → ∃ q, q ≠ p ∧
      (C5Frames.EnteredByEvent s e id q ∨ C5Frames.GroupEntry s e id q)) :
    Ok s e A (mootOwed st (fun o => o.task == id && o.place == p) Core.NoLongerWanted) := by
  refine ok_of_block (m := fun o => o.task == id && o.place == p) (by_ := Core.NoLongerWanted) (tail := []) h
    ?_ ?_ ?_ ?_ ?_ trivial (by simp) ?_ ?_ ?_ (WaitersFrom.of_eq (by simp only [mootOwed_eq]))
    (by simpa only [mootOwed_eq] using h.generation) (by simpa only [mootOwed_eq] using h.settings)
  · simpa only [mootOwed_eq] using h.issue
  · simpa only [mootOwed_eq] using h.owner
  · simpa only [mootOwed_eq] using h.applied
  · simp only [mootOwed_eq, List.append_nil]
  · intro o ho
    simp only [mootOwed_eq, List.mem_filter] at ho
    exact Or.inl ho.1
  · intro o _ hmo
    simp only [Bool.and_eq_true, beq_iff_eq] at hmo
    refine Or.inr (Or.inr ⟨rfl, fun hd => ?_⟩)
    obtain ⟨q, hq, hE⟩ := hleft hd
    exact ⟨q, by rw [hmo.2]; exact hq, by rw [hmo.1]; exact hE⟩
  · simpa only [mootOwed_eq] using h.lines
  · simpa only [mootOwed_eq] using h.pull

/-- The withdrawal of the places a group leaves (`enterGroupAgain`): each start it moots, no longer wanted, is owed to
the task `id` at a place the event moves it off (`hm`, `hleft`). -/
theorem ok_moot_left_of {st : Stepping} {id : String} {m : Owed → Bool} (h : Ok s e A st)
    (hm : ∀ o, m o = true → o.task = id)
    (hleft : ∀ o, m o = true → C5Frames.DistinctTasks s → ∃ q, q ≠ o.place ∧
      (C5Frames.EnteredByEvent s e id q ∨ C5Frames.GroupEntry s e id q)) :
    Ok s e A (mootOwed st m Core.NoLongerWanted) := by
  refine ok_of_block (m := m) (by_ := Core.NoLongerWanted) (tail := []) h
    ?_ ?_ ?_ ?_ ?_ trivial (by simp) ?_ ?_ ?_ (WaitersFrom.of_eq (by simp only [mootOwed_eq]))
    (by simpa only [mootOwed_eq] using h.generation) (by simpa only [mootOwed_eq] using h.settings)
  · simpa only [mootOwed_eq] using h.issue
  · simpa only [mootOwed_eq] using h.owner
  · simpa only [mootOwed_eq] using h.applied
  · simp only [mootOwed_eq, List.append_nil]
  · intro o ho
    simp only [mootOwed_eq, List.mem_filter] at ho
    exact Or.inl ho.1
  · intro o _ hmo
    refine Or.inr (Or.inr ⟨rfl, fun hd => ?_⟩)
    obtain ⟨q, hq, hE⟩ := hleft o hmo hd
    exact ⟨q, hq, by rw [hm o hmo]; exact hE⟩
  · simpa only [mootOwed_eq] using h.lines
  · simpa only [mootOwed_eq] using h.pull

/-- A return's leaving of its place (`leftFrom`): to another place, the withdrawal `ok_moot_left` keeps, where the
event enters the task at another place (`hleft`); to its own place, nothing. -/
theorem Ok.leftFrom {st : Stepping} {t : Task} {d : Int64} (h : Ok s e A st)
    (hleft : d ≠ t.«at» → C5Frames.DistinctTasks s → ∃ q, q ≠ t.«at» ∧
      (C5Frames.EnteredByEvent s e t.id q ∨ C5Frames.GroupEntry s e t.id q)) :
    Ok s e A (leftFrom st t d) := by
  unfold Workflow.leftFrom
  split
  · rename_i hd
    exact ok_moot_left h (hleft (by simpa using hd))
  · exact h

/-- A take-merge at a merging step `line` of `t`'s place withdraws what `t` owes there for that step's role, where the
event enters `t` there (`hent`). -/
theorem ok_moot_takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String}
    {ended : Notice} {m : Owed → Bool} (h : Pending s e A t.id Core.EntrySuperseded st) (ht : C5Frames.Linked s t)
    (hline : (stepAt t t.«at»).1 = line) (hphase : line.phase = Merging)
    (hm : ∀ o, m o = true → o.task = t.id ∧ o.place = t.«at» ∧ o.role = line.role)
    (hent : MergeEntered s e t.id t.«at») :
    Ok s e A (takeMerge (mootOwed st m Core.EntrySuperseded) t line claim ended) := by
  let pre := mootOwed st m Core.EntrySuperseded
  let merge : Effect :=
    { (default : Effect) with
      kind := EffectTakeMerge
      step := { (default : StepRecord) with task := t.id, place := t.«at», role := line.role, claim }
      merge := { repo := t.pullRepo, number := t.pullNumber } }
  let notice : Effect := { (default : Effect) with kind := EffectNotice, notice := ended }
  let tail := if ended.kind != "" then
      [{ notice with id := pre.s.lastEffect + 1 }, { merge with id := pre.s.lastEffect + 1 + 1 }]
    else [{ merge with id := pre.s.lastEffect + 1 }]
  have hmerge : TaskWithdrawnBy s e tail t.id Core.EntrySuperseded := by
    refine ⟨rfl, Or.inr (Or.inl ?_)⟩
    by_cases hn : ended.kind = ""
    · exact ⟨{ merge with id := pre.s.lastEffect + 1 }, by simp [tail, hn], rfl, rfl, hent⟩
    · exact ⟨{ merge with id := pre.s.lastEffect + 1 + 1 }, by simp [tail, hn], rfl, rfl, hent⟩
  refine ok_of_pending (m := m) (by_ := Core.EntrySuperseded) (tail := tail) h hmerge ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_
    (WaitersFrom.of_eq (by by_cases hn : ended.kind = "" <;> simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn]))
    (by by_cases hn : ended.kind = "" <;> simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn, h.generation])
    (by by_cases hn : ended.kind = "" <;> simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn, h.settings])
  · by_cases hn : ended.kind = "" <;> simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn, h.issue]
  · by_cases hn : ended.kind = "" <;> simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn, h.owner]
  · by_cases hn : ended.kind = "" <;> simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn, h.applied]
  · by_cases hn : ended.kind = "" <;>
      simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, pre, tail, notice, merge, hn, List.append_assoc]
  · intro o ho
    by_cases hn : ended.kind = "" <;>
      simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn] at ho <;> exact Or.inl ho.1
  · by_cases hn : ended.kind = "" <;>
      simp [tail, notice, merge, hn, Paired, expects, EffectNotice, EffectTakeMerge, EffectOpen, EffectOweTask,
        EffectOweEntry, EffectAwaitAgent]
  · intro f hf
    by_cases hn : ended.kind = "" <;>
      simp [tail, hn, notice, merge] at hf <;> rcases hf with rfl | rfl <;>
      simp [EffectNotice, EffectTakeMerge, EffectClose, EffectMoot]
  · intro o _ hmo
    obtain ⟨hid, hp, hr⟩ := hm o hmo
    obtain ⟨original, horig, hid', hphase', hrole'⟩ := C5Frames.linked_merging ht (by rw [hline]; exact hphase)
    refine Or.inl ⟨rfl, Or.inr (Or.inl ⟨⟨?_, original, horig, hid'.trans hid.symm, by rw [hp]; exact hphase',
      by rw [hp, hr, hrole', hline]⟩, by rw [hid, hp]; exact hent⟩)⟩
    by_cases hn : ended.kind = ""
    · refine ⟨{ merge with id := pre.s.lastEffect + 1 }, ?_, ?_, ?_, ?_, ?_⟩ <;>
        simp [tail, hn, merge, ← hid, ← hp, ← hr]
    · refine ⟨{ merge with id := pre.s.lastEffect + 1 + 1 }, ?_, ?_, ?_, ?_, ?_⟩ <;>
        simp [tail, hn, merge, ← hid, ← hp, ← hr]
  · by_cases hn : ended.kind = "" <;>
      simpa [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn] using
        (C5Frames.lines_putTask h.lines (C5Frames.linked_of_fields ht rfl rfl) :
          C5Frames.LinesFrom s (putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with state := TaskVerifying }))
  · by_cases hn : ended.kind = "" <;> simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn, h.pull]

theorem id_pure {α : Type} (x : α) : (pure x : Id α) = x := rfl

theorem id_run {α : Type} (x : Id α) : Id.run x = x := rfl

/-- The settle pass's rejoin of a task that implements nothing, at an event that runs that pass with attestation on
(`hev`, `ha`, `hl`): its join answers for the task's withdrawn owed work. -/
theorem Ok.rejoinAttester {st : Stepping} {ti : Nat} (h : Ok s e A st)
    (hev : e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventSettle) (ha : s.attests = true)
    (hl : s.lingers = false) : Ok s e A (rejoinAttester st ti) := by
  unfold Workflow.rejoinAttester
  simp only [Id.run_pure, Id.run_bind, id_pure, id_run, clearRejoinedRound_eq]
  split
  · exact h
  · rename_i hg
    have hg' : implements (st.s.tasks.getD ti default) = false ∧
        (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).2 = true := by
      simpa using hg
    have hj : C5Frames.JoinedByEvent s e (st.s.tasks.getD ti default).id := by
      refine ⟨hev, ha, hl, ?_⟩
      rcases C5Frames.linked_getD h.lines ti with ⟨hnil, -⟩ | ⟨original, ho, hid, hline, -, -⟩
      · exfalso
        have h2 := hg'.2
        generalize st.s.tasks.getD ti default = T at hnil h2
        unfold stepAt firstAttesting at h2
        simp [hnil] at h2
      · refine ⟨original, ho, hid, ?_, ?_⟩
        · unfold implements; rw [hline]; exact hg'.1
        · unfold stepAt firstAttesting; rw [hline]; exact hg'.2
    refine ok_of_block (m := fun o => o.task == (st.s.tasks.getD ti default).id) (by_ := Core.EntrySuperseded)
      (tail := [?j]) h ?hi ?ho ?ha ?heff ?howed ?hp ?hk ?hw ?hlines
        (by simpa only [emit_eq, mootOwed_eq] using h.pull) (WaitersFrom.of_eq (by simp only [emit_eq, mootOwed_eq]))
    case heff =>
      simp only [emit_eq, mootOwed_eq, List.append_assoc]
      rfl
    case hi => simp only [emit_eq, mootOwed_eq, h.issue]
    case ho => simp only [emit_eq, mootOwed_eq, h.owner]
    case ha => simp only [emit_eq, mootOwed_eq, h.applied]
    case howed =>
      intro o hoo
      simp only [emit_eq, mootOwed_eq, List.mem_filter] at hoo
      exact Or.inl hoo.1
    case hp =>
      exact paired_cons_plain (show EffectJoin ≠ EffectOpen by decide)
        (expects_none (show ¬ (EffectJoin = EffectOweTask ∨ EffectJoin = EffectOweEntry) by decide)
          (show EffectJoin ≠ EffectAwaitAgent by decide)) trivial
    case hk =>
      intro f hf
      simp only [List.mem_singleton] at hf
      subst hf
      exact ⟨show EffectJoin ≠ EffectClose by decide, show EffectJoin ≠ EffectMoot by decide⟩
    case hw =>
      intro o _ hmo
      exact Or.inl ⟨rfl, Or.inl ⟨_, List.mem_singleton_self _,
        Or.inr ⟨rfl, (beq_iff_eq.mp hmo).symm, by rw [beq_iff_eq.mp hmo]; exact hj⟩⟩⟩
    case hlines =>
      simp only [emit_eq, mootOwed_eq]
      exact C5Frames.lines_putTask h.lines (C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl)

/-! ## The failed input an `owe_task` carries -/

/-- An effect without the failed input its `owe_task` may carry: what C5 reads of it. -/
def strip (f : Effect) : Effect := { f with owe.failed := default }

theorem paired_strip (s : State) : ∀ l : List Effect, Paired s (l.map strip) ↔ Paired s l
  | [] => Iff.rfl
  | [_] => Iff.rfl
  | f :: g :: rest => by
    have e1 : expects s (strip f) = expects s f := rfl
    simp only [List.map_cons, Paired, e1]
    cases expects s f with
    | none => exact and_congr Iff.rfl (by simpa only [List.map_cons] using paired_strip s (g :: rest))
    | some o => exact and_congr Iff.rfl (and_congr Iff.rfl (and_congr Iff.rfl (paired_strip s rest)))

theorem mem_strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {g : Effect} (hg : g ∈ l) :
    ∃ g' ∈ l', strip g' = strip g := by
  have : strip g ∈ l'.map strip := hm ▸ List.mem_map_of_mem hg
  exact List.mem_map.mp this

theorem OwedBy.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {o : Owed} (h : OwedBy l o) :
    OwedBy l' o := by
  obtain ⟨g, hg, hk, hr, h1, h2, h3, h4, h5, h6⟩ := h
  obtain ⟨g', hg', he⟩ := mem_strip hm hg
  have hk' : g'.kind = g.kind := congrArg (fun x => x.kind) he
  refine ⟨g', hg', hk' ▸ hk, (congrArg (fun x => x.owe.resent) he).trans hr,
    (congrArg (fun x => x.id) he).trans h1, (congrArg (fun x => x.owe.claim) he).trans h2,
    (congrArg (fun x => x.owe.task) he).trans h3, (congrArg (fun x => x.owe.place) he).trans h4,
    (congrArg (fun x => x.owe.role) he).trans h5, (congrArg (fun x => x.owe.entry) he).trans h6⟩

theorem HeldIn.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {w : AgentWaiter} (h : HeldIn l w) :
    HeldIn l' w := by
  obtain ⟨g, hg, h1, h2, h3, h4, h5, h6⟩ := h
  obtain ⟨g', hg', he⟩ := mem_strip hm hg
  exact ⟨g', hg', (congrArg (fun x => x.kind) he).trans h1, (congrArg (fun x => x.id) he).trans h2,
    (congrArg (fun x => x.owe.task) he).trans h3, (congrArg (fun x => x.owe.place) he).trans h4,
    (congrArg (fun x => x.owe.role) he).trans h5, (congrArg (fun x => x.agentWait.generation) he).trans h6⟩

theorem NamesStart.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {ep : Core.EffectID} {sub : String}
    {w : AgentWaiter} (h : NamesStart s l ep sub w) : NamesStart s l' ep sub w :=
  ⟨h.1, h.2.1.imp id (HeldIn.strip hm), h.2.2⟩

theorem EnteredAgain.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {task : String}
    (h : EnteredAgain s e l task) : EnteredAgain s e l' task := by
  rcases h with ⟨g, hg, hk, ht, hent⟩ | ⟨g, hg, hk, ht, hen⟩ | h
  · obtain ⟨g', hg', he⟩ := mem_strip hm hg
    have hk' : g'.kind = g.kind := congrArg (fun x => x.kind) he
    exact Or.inl ⟨g', hg', hk' ▸ hk, (congrArg (fun x => x.owe.task) he).trans ht,
      (congrArg (fun x => x.owe.place) he) ▸ hent⟩
  · obtain ⟨g', hg', he⟩ := mem_strip hm hg
    exact Or.inr (Or.inl ⟨g', hg', (congrArg (fun x => x.kind) he).trans hk,
      (congrArg (fun x => x.step.task) he).trans ht, (congrArg (fun x => x.step.place) he) ▸ hen⟩)
  · exact Or.inr (Or.inr h)

theorem TaskWithdrawnBy.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {task : String}
    {by_ : Core.Withdrawal} (h : TaskWithdrawnBy s e l task by_) : TaskWithdrawnBy s e l' task by_ := by
  obtain ⟨hb, h⟩ := h
  exact ⟨hb, h.strip hm⟩

theorem StartWithdrawn.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {w : AgentWaiter}
    {by_ : Core.Withdrawal} (h : StartWithdrawn s e l w by_) : StartWithdrawn s e l' w by_ := by
  rcases h with h | ⟨word, hw, hg⟩
  · exact Or.inl h
  · exact Or.inr ⟨word, hw.strip hm, hg⟩

theorem CloseOK.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {f : Effect} (h : CloseOK s e l f) :
    CloseOK s e l' f := by
  rcases h with h | ⟨hk, ho, w, hn, ha⟩
  · exact Or.inl h
  · exact Or.inr ⟨hk, ho, w, hn.strip hm, ha⟩

theorem MootOK.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {f : Effect} (h : MootOK s e l f) :
    MootOK s e l' f := by
  rcases h with ⟨o, ho, hf, hw⟩ | ⟨hk, w, hn, hw⟩
  · left
    refine ⟨o, ho.imp id (OwedBy.strip hm), hf, ?_⟩
    rcases hw with ⟨hb, hw⟩ | ⟨hb, h0, g, hg, h1, h2, h3, h4, h5, hev⟩ | hl
    · refine Or.inl ⟨hb, ?_⟩
      rcases hw with ⟨g, hg, hr⟩ | hmt | h
      · obtain ⟨g', hg', he⟩ := mem_strip hm hg
        refine Or.inl ⟨g', hg', ?_⟩
        rcases hr with ⟨h1, h2, h3, h4, h5⟩ | ⟨h1, h2, h6⟩
        · have hk : g'.kind = g.kind := congrArg (fun x => x.kind) he
          exact Or.inl ⟨hk ▸ h1, (congrArg (fun x => x.owe.task) he).trans h2,
            (congrArg (fun x => x.owe.place) he).trans h3, (congrArg (fun x => x.owe.role) he).trans h4, h5⟩
        · exact Or.inr ⟨(congrArg (fun x => x.kind) he).trans h1, (congrArg (fun x => x.join.task) he).trans h2, h6⟩
      · obtain ⟨⟨⟨g, hg, h1, h2, h3, h4⟩, hmg⟩, hen⟩ := hmt
        obtain ⟨g', hg', he⟩ := mem_strip hm hg
        exact Or.inr (Or.inl ⟨⟨⟨g', hg', (congrArg (fun x => x.kind) he).trans h1,
          (congrArg (fun x => x.step.task) he).trans h2, (congrArg (fun x => x.step.place) he).trans h3,
          (congrArg (fun x => x.step.role) he).trans h4⟩, hmg⟩, hen⟩)
      · exact Or.inr (Or.inr h)
    · obtain ⟨g', hg', he⟩ := mem_strip hm hg
      have hev' : RunEndEvent s e g' := by
        have ht : g'.step.task = g.step.task := congrArg (fun x => x.step.task) he
        have hp : g'.step.place = g.step.place := congrArg (fun x => x.step.place) he
        unfold RunEndEvent at hev ⊢
        rw [ht, hp]
        exact hev
      exact Or.inr (Or.inl ⟨hb, h0, g', hg', (congrArg (fun x => x.kind) he).trans h1,
        (congrArg (fun x => x.step.result) he).trans h2, (congrArg (fun x => x.step.task) he).trans h3,
        (congrArg (fun x => x.step.role) he).trans h4, (congrArg (fun x => x.step.entry) he).trans h5, hev'⟩)
    · exact Or.inr (Or.inr hl)
  · exact Or.inr ⟨hk, w, hn.strip hm, hw.strip hm⟩

theorem map_set_getD_idem {α : Type} [Inhabited α] (f : α → α) (hf : ∀ x, f (f x) = f x) :
    ∀ (l : List α) (i : Nat), (l.map f).set i (f (l.getD i default)) = l.map f
  | [], _ => rfl
  | a :: l, 0 => by simp
  | a :: l, i + 1 => by
    simp only [List.map_cons, List.set_cons_succ, List.getD_cons_succ]
    rw [map_set_getD_idem f hf l i]

theorem oweFailedFrom_strip (effs : List Effect) («from» : Nat) (id : String) {place : Int64} (why : FailedInput) :
    (oweFailedFrom effs «from» id place why).map strip = effs.map strip := by
  unfold oweFailedFrom
  simp only [Id.run_bind]
  split
  · rfl
  · simp only [id_pure, id_run]
    rw [List.map_set]
    exact map_set_getD_idem strip (fun _ => rfl) effs _

/-- A stepping whose effects are `x`'s up to `strip` is `Ok` where `x` is. -/
theorem ok_of_strip {x : Stepping} {l : List Effect} (h : Ok s e A x) (hm : x.effects.map strip = l.map strip) :
    Ok s e A { x with effects := l } := by
  refine ⟨h.issue, h.owner, h.applied, ⟨?_, ?_, ?_⟩, ?_, h.lines, h.pull, fun w hw => ?_, h.generation, h.settings⟩
  · exact (paired_strip s _).mp (hm ▸ (paired_strip s _).mpr h.good.1)
  · intro f hf hk
    obtain ⟨g, hg, he⟩ := mem_strip hm.symm hf
    have : CloseOK s e x.effects (Workflow.strip g) :=
      h.good.2.1 g hg ((congrArg (fun x => x.kind) he).trans hk)
    rw [he] at this
    exact CloseOK.strip hm this
  · intro f hf hk
    obtain ⟨g, hg, he⟩ := mem_strip hm.symm hf
    have : MootOK s e x.effects (Workflow.strip g) :=
      h.good.2.2 g hg ((congrArg (fun x => x.kind) he).trans hk)
    rw [he] at this
    exact MootOK.strip hm this
  · intro o ho
    exact (h.owed o ho).imp (fun x => x) (OwedBy.strip hm)
  · exact (h.waiters w hw).imp (fun x => x) fun ho => ho.imp (fun x => x) (HeldIn.strip hm)

theorem ok_oweFailedFrom {x : Stepping} {«from» : Nat} {id : String} {place : Int64} {why : FailedInput}
    (h : Ok s e A x) : Ok s e A { x with effects := oweFailedFrom x.effects «from» id place why } :=
  ok_of_strip h (oweFailedFrom_strip x.effects «from» id (place := place) why).symm

theorem Ok.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Ok s e A st) (ht : C5Frames.Linked s t) : Ok s e A (takeMerge st t line claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' ok_step2

theorem holdsStart_agentWaiters (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (r : String) (n : Notice) :
    (holdsStart st t mb c r n).2.s.agentWaiters = st.s.agentWaiters := by
  unfold holdsStart holdRetro awaitChildren
  simp only [Id.run]
  repeat' (first | split | rfl | simp only [emit, tellEnded])

theorem rememberHeldRetroAgent_agentWaiters (st : Stepping) (task : String) :
    (rememberHeldRetroAgent st task).s.agentWaiters = st.s.agentWaiters := by
  unfold rememberHeldRetroAgent rememberRunningAgent
  simp only [Id.run]
  repeat' (first | split | rfl)

/-- An entry from an agent wait holds no start and withdraws none. -/
theorem enterReady_agentWaiters (st : Stepping) (t : Task) (step : LineStep) (claim reason : String) (mb : Bool)
    (c : Handoff) (n : Notice) (failed : FailedInput) :
    (enterReady st t step claim mb c reason n true failed).s.agentWaiters = st.s.agentWaiters := by
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2,
    Workflow.enterReady, Workflow.takeMerge, Workflow.rememberRunningAgent, Bool.not_true, Bool.false_eq_true,
    ↓reduceIte, Id.run]
  repeat' (first | split | rfl | simp only [emit, tellEnded, owe_eq, mootOwed_eq])

/-- A member's start takes its wait out of the queue and holds none: the waits it leaves are the input's, but for the
one it started (`startMemberWait`). -/
theorem startMemberWait_agentWaiters (st : Stepping) (ti i : Nat) :
    (startMemberWait st ti i).s.agentWaiters =
      (removeAgentWait (emit st { (default : Effect) with
        kind := EffectClose,
        close := { kind := "start", subject := agentWaitSubject st.s.issue (st.s.agentWaiters.getD i default),
                   episode := (st.s.agentWaiters.getD i default).episode,
                   outcome := Core.Started } }).2 i).s.agentWaiters := by
  unfold Workflow.startMemberWait
  exact enterReady_agentWaiters _ _ _ _ _ _ _ _ _

set_option maxHeartbeats 2000000 in
/-- An entry, from a stepping `Ok` but for withdrawals of its task's held starts that this entry answers for
(`Pending`): a group's entry withdraws them before its members enter (`enterGroup`). -/
theorem Ok.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {movedBack fromAgent : Bool}
    {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : Pending s e A t.id Core.EntrySuperseded st)
    (ht : C5Frames.Linked s t) (hstep : step = (stepAt t t.«at»).1) (hent : MergeEntered s e t.id t.«at») :
    Ok s e A (enterReady st t step claim movedBack carried reason ended fromAgent failed) := by
  subst hstep
  ok_unfold [Workflow.enterReady]
  dsimp only
  gen_pre
  have hp : Pending s e A t.id Core.EntrySuperseded pre := by
    subst hpre
    repeat' ok_step
  clear hpre
  repeat' ok_entry_step

/-- A task with no line stands in no step. -/
theorem stepAt_nil {t : Task} {p : Int64} (h : t.line = []) : (stepAt t p).2 = false := by
  unfold stepAt
  rw [h]
  split
  · rfl
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, List.length_nil] at hc
    exact absurd (Int64.le_trans (Int64.not_lt.mp hc.1) (Int64.not_lt.mp hc.2)) (by decide)

/-- A pending stepping read with every field `Ok` reads, its moots answered by a cause in its own effects. -/
theorem Pending.ok {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st)
    (hc : TaskWithdrawnBy s e st.effects task by_) : Ok s e A st := by
  have hi := h.okIn (fun g hg => hg) hc
  exact ⟨hi.issue, h.owner, h.applied, ⟨hi.paired, hi.closes, hi.moots⟩, hi.owed, h.lines, h.pull, hi.waiters,
    h.generation, h.settings⟩

/-- A member's entry (`enterMember`) that is no acceptance step, from a stepping pending on its task's held starts
that its group's entry withdrew: the member owes or holds its start at its own place, which answers for them. -/
theorem Ok.enterMember_of_pending {st : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff}
    {reason : String} {told : Notice} {fa : Bool} {fd : FailedInput} (h : Pending s e A t.id Core.EntrySuperseded st)
    (ht : C5Frames.Linked s t) (hent : MergeEntered s e t.id p) (hA : (stepAt t p).1.phase ≠ Accepting) :
    Ok s e A (enterMember st t p mb c reason told fa fd) := by
  unfold Workflow.enterMember
  simp only [Id.run]
  split
  · next hc => exact absurd (by simpa using hc) hA
  · repeat' ok_entry_step
    all_goals first
      | exact hent
      | exact ht
      | exact h

/-- An acceptance member's entry puts its run and tells the owner at most the step the move ended: what was pending
stays pending. -/
theorem Pending.enterMember_accepting {st : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff}
    {reason : String} {told : Notice} {fa : Bool} {fd : FailedInput} (h : Pending s e A t.id Core.EntrySuperseded st)
    (hA : (stepAt t p).1.phase = Accepting) :
    Pending s e A t.id Core.EntrySuperseded (enterMember st t p mb c reason told fa fd) := by
  unfold Workflow.enterMember
  simp only [Id.run]
  split
  · exact Pending.tellEnded (pending_update h)
  · next hc => exact absurd (by simp [hA]) hc

/-- A member's entry from an `Ok` stepping. -/
theorem Ok.enterMember {st : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff} {reason : String}
    {told : Notice} {fa : Bool} {fd : FailedInput} (h : Ok s e A st) (ht : C5Frames.Linked s t)
    (hent : MergeEntered s e t.id p) : Ok s e A (enterMember st t p mb c reason told fa fd) := by
  by_cases hA : (stepAt t p).1.phase = Accepting
  · unfold Workflow.enterMember
    simp only [Id.run]
    split
    · exact Ok.tellEnded (ok_update h h.lines)
    · next hc => exact absurd (by simp [hA]) hc
  · exact Ok.enterMember_of_pending (Pending.of_ok h) ht hent hA

theorem Ok.enterMembers {t : Task} {mb : Bool} {c : Handoff} {reason : String} (ht : C5Frames.Linked s t) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), Ok s e A st → (∀ p ∈ ps, MergeEntered s e t.id p) →
      Ok s e A (enterMembers st t mb c reason ps told)
  | [], _, _, h, _ => h
  | p :: ps, st, told, h, hent => by
    simp only [Workflow.enterMembers]
    exact Ok.enterMembers ht ps _ default (Ok.enterMember h ht (hent p List.mem_cons_self))
      (fun q hq => hent q (List.mem_cons_of_mem _ hq))

/-- A group's members from a stepping pending on its task's held starts, one of them no acceptance step: that member
owes or holds its start, which answers for the withdrawals. -/
theorem Ok.enterMembers_of_pending {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    (ht : C5Frames.Linked s t) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), Pending s e A t.id Core.EntrySuperseded st →
      (∀ p ∈ ps, MergeEntered s e t.id p) → (∃ p ∈ ps, (stepAt t p).1.phase ≠ Accepting) →
      Ok s e A (Workflow.enterMembers st t mb c reason ps told)
  | [], _, _, _, _, hx => by
    obtain ⟨p, hp, -⟩ := hx
    cases hp
  | p :: ps, st, told, h, hent, hx => by
    simp only [Workflow.enterMembers]
    by_cases hA : (stepAt t p).1.phase = Accepting
    · refine Ok.enterMembers_of_pending ht ps _ default (Pending.enterMember_accepting h hA)
        (fun q hq => hent q (List.mem_cons_of_mem _ hq)) ?_
      obtain ⟨q, hq, hqA⟩ := hx
      rcases List.mem_cons.mp hq with rfl | hq
      · exact absurd hA hqA
      · exact ⟨q, hq, hqA⟩
    · exact Ok.enterMembers ht ps _ default (Ok.enterMember_of_pending h ht (hent p List.mem_cons_self) hA)
        (fun q hq => hent q (List.mem_cons_of_mem _ hq))

/-- A group's members, every one an acceptance step: what was pending stays pending. -/
theorem Pending.enterMembers_accepting {t : Task} {mb : Bool} {c : Handoff} {reason : String} :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), Pending s e A t.id Core.EntrySuperseded st →
      (∀ p ∈ ps, (stepAt t p).1.phase = Accepting) →
      Pending s e A t.id Core.EntrySuperseded (enterMembers st t mb c reason ps told)
  | [], _, _, h, _ => h
  | p :: ps, st, told, h, hA => by
    simp only [Workflow.enterMembers]
    exact Pending.enterMembers_accepting ps _ default (Pending.enterMember_accepting h (hA p List.mem_cons_self))
      (fun q hq => hA q (List.mem_cons_of_mem _ hq))

/-- Every member of the group a task enters, as the event enters it there (`MergeEntered`). -/
def MembersEntered (s : State) (e : Event) (t : Task) : Prop := ∀ p ∈ groupOf t, MergeEntered s e t.id p

/-- An entry by the rules at a task's place enters each member of the group that place starts (`GroupEntry`, from
that place). -/
theorem MembersEntered.of_entered {t : Task} (ht : C5Frames.Linked s t)
    (hE : C5Frames.DistinctTasks s → C5Frames.EnteredByEvent s e t.id t.«at») : MembersEntered s e t := by
  intro p hp hd
  rcases ht with ⟨hl, -⟩ | ⟨o, ho, hid, hline, -, -⟩
  · have hs : isStepPlace t t.«at» = false := by
      have h2 := stepAt_nil (p := t.«at») hl
      unfold isStepPlace
      rcases hst : stepAt t t.«at» with ⟨step, ok⟩
      rw [hst] at h2
      dsimp only at h2 ⊢
      rw [h2]
      rfl
    simp only [groupOf, hs, Bool.not_false, ↓reduceIte, List.mem_singleton] at hp
    subst hp
    exact Or.inl (hE hd)
  · refine Or.inr ⟨o, ho, hid, t.«at», Or.inl (hE hd), ?_⟩
    rw [groupOf_congr (u := { o with «at» := t.«at» }) (t := t) hline rfl]
    exact hp

/-- The task's own place is entered where its members are. -/
theorem MembersEntered.head {t : Task} (h : MembersEntered s e t) : MergeEntered s e t.id t.«at» := by
  obtain ⟨rest, hr⟩ := groupOf_head t
  exact h t.«at» (by rw [hr]; exact List.mem_cons_self)

/-- The event enters task `task` at `place`: by the rules (`C5Frames.EnteredByEvent`), or by sending there the group of
joined steps an input task of that id stands at (`C5Frames.GroupTarget`: a group's pass, return, rerun, start or entry
again, which `settleGroup` makes). -/
def EntersBy (s : State) (e : Event) (task : String) (place : Int64) : Prop :=
  C5Frames.EnteredByEvent s e task place ∨ ∃ u ∈ s.tasks, u.id = task ∧ C5Frames.GroupTarget s e u place

/-- An entry the event makes is one `MergeEntered` reads: by the rules, or at the head of the group it sends there. -/
theorem EntersBy.merge {task : String} {place : Int64} (h : EntersBy s e task place) :
    C5Frames.EnteredByEvent s e task place ∨ C5Frames.GroupEntry s e task place := by
  rcases h with h | ⟨u, hu, hid, hg⟩
  · exact Or.inl h
  · refine Or.inr ⟨u, hu, hid, place, Or.inr hg, ?_⟩
    obtain ⟨rest, hr⟩ := groupOf_head { u with «at» := place }
    rw [hr]
    exact List.mem_cons_self

/-- An entry the event makes at a task's place enters each member of the group that place starts. -/
theorem MembersEntered.of_enters {t : Task} (ht : C5Frames.Linked s t)
    (hE : C5Frames.DistinctTasks s → EntersBy s e t.id t.«at») : MembersEntered s e t := by
  intro p hp hd
  rcases hE hd with hE' | ⟨u, hu, hid, hg⟩
  · exact MembersEntered.of_entered ht (fun _ => hE') p hp hd
  · refine Or.inr ⟨u, hu, hid, t.«at», Or.inr hg, ?_⟩
    rcases ht with ⟨hl, -⟩ | ⟨o, ho, hoid, hline, -, -⟩
    · have hs : isStepPlace t t.«at» = false := by
        have h2 := stepAt_nil (p := t.«at») hl
        unfold isStepPlace
        rcases hst : stepAt t t.«at» with ⟨step, ok⟩
        rw [hst] at h2
        dsimp only at h2 ⊢
        rw [h2]
        rfl
      simp only [groupOf, hs, Bool.not_false, ↓reduceIte, List.mem_singleton] at hp
      subst hp
      obtain ⟨rest, hr⟩ := groupOf_head { u with «at» := t.«at» }
      rw [hr]
      exact List.mem_cons_self
    · have hou : o = u := C5Frames.eq_of_ids_nodup hd ho hu (hoid.trans hid.symm)
      subst hou
      rw [groupOf_congr (u := { o with «at» := t.«at» }) (t := t) hline rfl]
      exact hp

/-- A group's entry from an `Ok` stepping, the event entering each member: the task's held starts withdrawn first
are answered by a member that owes or holds its start, or, where every member is an acceptance step, by the entry at
that group of acceptance steps (`AcceptanceGroupEntry`). -/
theorem Ok.enterGroup {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Ok s e A st) (ht : C5Frames.Linked s t) (hent : MembersEntered s e t)
    (hacc : (∀ p ∈ groupOf t, (stepAt t p).1.phase = Accepting) → AcceptanceGroupEntry s e t.id) :
    Ok s e A (enterGroup st t mb c reason n) := by
  have ht' : C5Frames.Linked s { t with groupTaken := [], groupReturnTo := 0 } := C5Frames.linked_of_fields ht rfl rfl
  have hX : Ok s e A { st with
      s.tasks := putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with groupTaken := [], groupReturnTo := 0 } } :=
    ok_update h (C5Frames.lines_putTask h.lines ht')
  have hP := Pending.mootAgentTask (task := t.id) (by_ := Core.EntrySuperseded) hX
  have hg : groupOf { t with groupTaken := [], groupReturnTo := 0 } = groupOf t := groupOf_congr rfl rfl
  unfold Workflow.enterGroup
  dsimp only
  by_cases hall : ∀ p ∈ groupOf t, (stepAt t p).1.phase = Accepting
  · refine Pending.ok (Pending.enterMembers_accepting _ _ _ hP (by rw [hg]; exact hall))
      ⟨rfl, Or.inr (Or.inr (Or.inr (hacc hall)))⟩
  · obtain ⟨p, hp, hpA⟩ : ∃ p ∈ groupOf t, (stepAt t p).1.phase ≠ Accepting := by
      by_contra hno
      exact hall fun p hp => by
        by_contra hne
        exact hno ⟨p, hp, hne⟩
    exact Ok.enterMembers_of_pending ht' _ _ _ hP (by rw [hg]; exact hent) ⟨p, by rw [hg]; exact hp, hpA⟩

/-- `t` stands at `j` of `st`'s tasks, whose ids are distinct: the task `enter` finds again after a
`holdsStart` that holds nothing is `t`'s id at `t`'s place. -/
theorem holdsStart_reload {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {r : String} {n : Notice} {j : Nat}
    (hti : taskIndex st.s.tasks t.id = (j, true)) (hjt : st.s.tasks.getD j default = t)
    (hf : (holdsStart st t mb c r n).1 = false) :
    ((holdsStart st t mb c r n).2.s.tasks.getD (taskIndex (holdsStart st t mb c r n).2.s.tasks t.id).1 default).id =
        t.id ∧
      ((holdsStart st t mb c r n).2.s.tasks.getD (taskIndex (holdsStart st t mb c r n).2.s.tasks t.id).1
        default).«at» =
        t.«at» := by
  have hj : j < st.s.tasks.length := by
    have := (C5Frames.taskIndex_found (l := st.s.tasks) (id := t.id) (by rw [hti])).1
    rwa [hti] at this
  unfold holdsStart at hf ⊢
  simp only [Id.run, hti] at hf ⊢
  split
  · next h1 => simp [h1] at hf
  next h1 =>
  split
  · next h2 => simp [h1, h2] at hf
  next h2 =>
  split
  · have hids : (st.s.tasks.set j { t with retroHeldTold := [] }).map (·.id) = st.s.tasks.map (·.id) :=
      C5Frames.map_id_set (by rw [hjt])
    show ((st.s.tasks.set j _).getD (taskIndex (st.s.tasks.set j _) t.id).1 default).id = t.id ∧
      ((st.s.tasks.set j _).getD (taskIndex (st.s.tasks.set j _) t.id).1 default).«at» = t.«at»
    rw [C5Frames.taskIndex_ids hids, hti, C5Frames.getD_set_self hj]
    exact ⟨rfl, rfl⟩
  · show (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).id = t.id ∧
      (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at» = t.«at»
    rw [hti, hjt]
    exact ⟨rfl, rfl⟩

/-- `t` stands in `st` at the first index of its id: the task `enter` finds again. -/
def StandsIn (s : State) (st : Stepping) (t : Task) : Prop :=
  C5Frames.DistinctTasks s → ∃ j, taskIndex st.s.tasks t.id = (j, true) ∧ st.s.tasks.getD j default = t

/-- A task written at the first index of its id stands there. -/
theorem stands_put {l : List Task} {i : Nat} {x : Task} (hti : taskIndex l x.id = (i, true))
    (hid : (l.getD i default).id = x.id) :
    taskIndex (l.set i x) x.id = (i, true) ∧ (l.set i x).getD i default = x := by
  have hl : i < l.length := by
    have := (C5Frames.taskIndex_found (l := l) (id := x.id) (by rw [hti])).1
    rwa [hti] at this
  exact ⟨by rw [C5Frames.taskIndex_ids (C5Frames.map_id_set hid)]; exact hti, C5Frames.getD_set_self hl⟩

/-- An entry at a group of acceptance steps, read from the task the entry finds: its input task, linked, the event
entering it at its place, which starts a group of acceptance steps alone. -/
theorem AcceptanceGroupEntry.of_entry {u : Task} (hu : C5Frames.Linked s u) (hent : MergeEntered s e u.id u.«at»)
    (hg : (grouped u && isStepPlace u u.«at») = true) (hall : ∀ p ∈ groupOf u, (stepAt u p).1.phase = Accepting) :
    AcceptanceGroupEntry s e u.id := by
  rcases hu with ⟨hl, -⟩ | ⟨o, ho, hid, hline, -, -⟩
  · have h2 := stepAt_nil (p := u.«at») hl
    have hs : isStepPlace u u.«at» = false := by
      unfold isStepPlace
      rcases hst : stepAt u u.«at» with ⟨step, ok⟩
      rw [hst] at h2
      dsimp only at h2 ⊢
      rw [h2]
      rfl
    rw [hs, Bool.and_false] at hg
    exact absurd hg (by decide)
  · refine ⟨o, ho, hid, u.«at», hent, ?_, ?_⟩
    · rw [grouped_congr (u := { o with «at» := u.«at» }) (t := u) hline rfl]
      exact ((Bool.and_eq_true _ _).mp hg).1
    · intro p hp
      rw [groupOf_congr (u := { o with «at» := u.«at» }) (t := u) hline rfl] at hp
      rw [stepAt_congr hline]
      exact hall p hp

set_option maxHeartbeats 2000000 in
/-- A move's entry of `t`, which the event enters at its place by the rules (`hent`): a step's entry, or, where `t`
stands at a group of joined steps, the group's entry (`Ok.enterGroup`), each member entered from that place. -/
theorem Ok.enter {st : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String} {ended : Notice}
    (h : Ok s e A st) (ht : C5Frames.Linked s t)
    (hent : C5Frames.DistinctTasks s → EntersBy s e t.id t.«at») (hpos : StandsIn s st t) :
    Ok s e A (enter st t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' ok_entry_step
  all_goals first
    | exact ((Ok.holdsStart (Ok.forgetRunningAgent h) ht).lines)
    | exact C5Frames.linked_getD (Ok.holdsStart (Ok.forgetRunningAgent h) ht).lines _
    | (rw [forgetRunningAgent_tasks]; exact h.lines)
    | (have hheld : ¬ (Workflow.holdsStart (Workflow.forgetRunningAgent st t.id) t movedBack carried reason
           ended).1 = true := by
         assumption
       unfold MergeEntered
       intro hd
       obtain ⟨j, hti, hjt⟩ := hpos hd
       rw [← forgetRunningAgent_tasks st t.id] at hti hjt
       obtain ⟨hid, hat⟩ := holdsStart_reload hti hjt (Bool.eq_false_iff.mpr hheld)
       rw [hid, hat]
       exact (hent hd).merge)
    | (have hheld : ¬ (Workflow.holdsStart (Workflow.forgetRunningAgent st t.id) t movedBack carried reason
           ended).1 = true := by
         assumption
       refine MembersEntered.of_enters
         (C5Frames.linked_getD (Ok.holdsStart (Ok.forgetRunningAgent h) ht).lines _) fun hd => ?_
       obtain ⟨j, hti, hjt⟩ := hpos hd
       rw [← forgetRunningAgent_tasks st t.id] at hti hjt
       obtain ⟨hid, hat⟩ := holdsStart_reload hti hjt (Bool.eq_false_iff.mpr hheld)
       rw [hid, hat]
       exact hent hd)
    | (have hheld : ¬ (Workflow.holdsStart (Workflow.forgetRunningAgent st t.id) t movedBack carried reason
           ended).1 = true := by
         assumption
       refine AcceptanceGroupEntry.of_entry
         (C5Frames.linked_getD (Ok.holdsStart (Ok.forgetRunningAgent h) ht).lines _) ?_ (by assumption)
         (by assumption)
       intro hd
       obtain ⟨j, hti, hjt⟩ := hpos hd
       rw [← forgetRunningAgent_tasks st t.id] at hti hjt
       obtain ⟨hid, hat⟩ := holdsStart_reload hti hjt (Bool.eq_false_iff.mpr hheld)
       rw [hid, hat]
       exact (hent hd).merge)

/-- The task at `ti` of `st` moves on, by the event, to the place after its own: an entry of the event. -/
def MovesOn (s : State) (e : Event) (st : Stepping) (ti : Nat) : Prop :=
  C5Frames.DistinctTasks s → taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    EntersBy s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)

/-- The index a task's id finds is still its own once the list's ids are kept. -/
theorem index_kept {l l' : List Task} {i : Nat} (hids : l'.map (·.id) = l.map (·.id))
    (hti : taskIndex l (l.getD i default).id = (i, true)) : taskIndex l' (l'.getD i default).id = (i, true) := by
  rw [SettleFrame.getD_id hids, C5Frames.taskIndex_ids hids]
  exact hti

theorem index_lt {l : List Task} {i : Nat} {id : String} (hti : taskIndex l id = (i, true)) : i < l.length := by
  have := (C5Frames.taskIndex_found (l := l) (id := id) (by rw [hti])).1
  rwa [hti] at this

theorem Ok.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Ok s e A st)
    (hmv : MovesOn s e st ti) : Ok s e A (moveOn st ti c n w) := by
  have hev : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) :=
    fun hd => (hmv hd).2.merge
  have hF := (SettleFrame.passAttested_frame st ti).1
  ok_unfold [Workflow.moveOn]
  repeat' ok_step2
  all_goals first
    | exact hev
    | exact (Ok.passAttested h hev).lines
    | exact C5Frames.linked_of_fields (C5Frames.linked_getD (Ok.passAttested h hev).lines _) rfl rfl
    | (unfold MergeEntered
       intro hd
       obtain ⟨hti, hE⟩ := hmv hd
       dsimp only
       rw [SettleFrame.getD_id hF.1.2.2.1, C5Reach.passAttested_at st ti (index_lt hti)]
       exact hE.merge)
    | (refine ⟨_, int64_add_one_ne _, ?_⟩
       obtain ⟨hti, hE⟩ := hmv (by assumption)
       try dsimp only
       rw [SettleFrame.getD_id hF.1.2.2.1, C5Reach.passAttested_at st ti (index_lt hti)]
       exact hE.merge)
    | (obtain ⟨hti, hE⟩ := hmv (by assumption)
       try dsimp only
       rw [SettleFrame.getD_id hF.1.2.2.1, C5Reach.passAttested_at st ti (index_lt hti)]
       exact hE)
    | (unfold StandsIn
       intro hd
       obtain ⟨hti, -⟩ := hmv hd
       try dsimp only
       try simp only [C5Reach.mootOwed_tasks]
       exact ⟨ti, stands_put (index_kept hF.1.2.2.1 hti) rfl⟩)

/-- The task at the index an id finds is found by its own id, at that index. -/
theorem taskIndex_self {l : List Task} {id : String} (hl : (taskIndex l id).1 < l.length) :
    taskIndex l (l.getD (taskIndex l id).1 default).id = ((taskIndex l id).1, true) := by
  cases hf : (taskIndex l id).2
  · have h0 : (taskIndex l id).1 = 0 := by
      rw [C5Frames.taskIndex_eq] at hf ⊢
      revert hf
      cases l.findIdx? (fun t => t.id == id) <;> simp
    rw [h0] at hl ⊢
    cases l with
    | nil => simp at hl
    | cons x xs =>
      rw [C5Frames.taskIndex_eq]
      simp [List.findIdx?_cons]
  · obtain ⟨-, -, hid⟩ := C5Frames.taskIndex_found hf
    rw [hid]
    exact Prod.ext rfl hf

/-- A return of failed inputs, in a taken report's step: the inputs it returns enter where the rule
returns them. -/
def InputsReturn (s : State) (e : Event) (st : Stepping) : Prop :=
  C5Frames.DistinctTasks s → e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∧ st.s.attests = s.attests

/-- An input `returnAttested` enters, or a task a `Settle` returns (`returnLacking`), stands where the rule returns it.
-/
theorem input_entered {input : Task}
    (hrep : e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventSettle)
    (ha : s.attests = true) (hl : C5Frames.Linked s input) (h0 : lastImplementation input ≠ 0) :
    C5Frames.EnteredByEvent s e input.id (lastImplementation input) := by
  rcases hl with ⟨hl, -⟩ | ⟨original, ho, hid, hline, -, -⟩
  · exact absurd (by unfold lastImplementation; simp [hl]) h0
  · have hE : C5Frames.InputReturnEntry s input.id (lastImplementation input) :=
      ⟨ha, original, ho, hid, (lastImplementation_line hline).symm⟩
    rcases hrep with hrep | hs
    · exact Or.inl ⟨hrep.1, hrep.2, Or.inr (Or.inl hE)⟩
    · exact Or.inr (Or.inr (Or.inr (Or.inr ⟨hs, Or.inr (Or.inr hE)⟩)))

/-- A task written at the first index of its id, which it keeps, stands there. -/
theorem stands_put' {l : List Task} {i : Nat} {x : Task} (hti : taskIndex l (l.getD i default).id = (i, true))
    (hid : (l.getD i default).id = x.id) :
    taskIndex (l.set i x) x.id = (i, true) ∧ (l.set i x).getD i default = x :=
  stands_put (hid ▸ hti) hid

/-- The return's search for the start it owed changes only that start's failure. -/
theorem Ok.markAgentWait {q : Stepping} {from_ : Nat} {id : String} {place : Int64} {why : FailedInput}
    (h : Ok s e A q) : Ok s e A (markAgentWait q from_ id place why) := by
  unfold Workflow.markAgentWait
  refine forIn_inv (Ok s e A) h fun _ _ b hb => ?_
  simp only [markStep]
  split
  · split
    · exact Ok.setAgentWaitFailure hb
    · exact hb
  · exact hb

/-- One failed input's return, its guard known: the input enters at its last implementation. -/
theorem Ok.returnInputStep {p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : Ok s e A p) (hrep : C5Frames.DistinctTasks s →
      (e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventSettle) ∧ s.attests = true) :
    Ok s e A (returnInputStep p t row carried id) := by
  by_cases hc : ((!revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) ||
      lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped p t row carried id hc]
    exact h
  have hc' := Bool.of_not_eq_true hc
  have h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0 := by
    intro h0
    rw [h0] at hc'
    simp at hc'
  have hl : (taskIndex p.s.tasks id).1 < p.s.tasks.length := by
    by_cases hn : (taskIndex p.s.tasks id).1 < p.s.tasks.length
    · exact hn
    · exfalso
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hn), Option.getD_none] at h0
      exact h0 (by first | rfl | decide)
  rw [returnInputStep_moved p t row carried id hc']
  simp only [returnedInput]
  repeat' ok_step2
  all_goals first
    | (unfold MergeEntered
       intro hd
       obtain ⟨hr, ha⟩ := hrep hd
       exact Or.inl (input_entered hr ha (C5Frames.linked_getD h.lines _) h0))
    | (refine ⟨lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default), by assumption, ?_⟩
       obtain ⟨hr, ha⟩ := hrep (by assumption)
       exact Or.inl (input_entered hr ha (C5Frames.linked_getD h.lines _) h0))
    | (obtain ⟨hr, ha⟩ := hrep (by assumption)
       exact Or.inl (input_entered hr ha (C5Frames.linked_getD h.lines _) h0))
    | (unfold StandsIn
       intro _
       try dsimp only
       try simp only [C5Reach.leftFrom_tasks]
       exact ⟨_, stands_put' (taskIndex_self hl) rfl⟩)
    | (exfalso; simp_all)

/-- The settle's return of a task to its last implementation, which it has: the task enters there. -/
theorem Ok.returnMoved {p : Stepping} {id : String} {why : FailedInput} (h : Ok s e A p)
    (h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0)
    (hrep : C5Frames.DistinctTasks s →
      (e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventSettle) ∧ s.attests = true) :
    Ok s e A (returnMoved p id why) := by
  have hl : (taskIndex p.s.tasks id).1 < p.s.tasks.length := by
    by_cases hn : (taskIndex p.s.tasks id).1 < p.s.tasks.length
    · exact hn
    · exfalso
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hn), Option.getD_none] at h0
      exact h0 (by first | rfl | decide)
  unfold Workflow.returnMoved
  simp only [returnedInput]
  repeat' ok_step2
  all_goals first
    | (unfold MergeEntered
       intro hd
       obtain ⟨hr, ha⟩ := hrep hd
       exact Or.inl (input_entered hr ha (C5Frames.linked_getD h.lines _) h0))
    | (refine ⟨lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default), by assumption, ?_⟩
       obtain ⟨hr, ha⟩ := hrep (by assumption)
       exact Or.inl (input_entered hr ha (C5Frames.linked_getD h.lines _) h0))
    | (obtain ⟨hr, ha⟩ := hrep (by assumption)
       exact Or.inl (input_entered hr ha (C5Frames.linked_getD h.lines _) h0))
    | (unfold StandsIn
       intro _
       try dsimp only
       try simp only [C5Reach.leftFrom_tasks]
       exact ⟨_, stands_put' (taskIndex_self hl) rfl⟩)
    | (exfalso; simp_all)

/-- A `Settle`'s last pass: each task it returns enters at its last implementation (`InputReturnEntry`), and each task
it rejoins (LEGION's decision of 2026-12-17 08:05Z) is rejoined as the attestation settle rejoins a task. -/
theorem Ok.returnLacking {st : Stepping} (h : Ok s e A st) (he : e.kind = EventSettle) :
    Ok s e A (returnLacking st) := by
  rw [returnLacking_eq]
  split
  · exact h
  · rename_i hc
    have hst : st.s.attests = true := by
      revert hc; cases st.s.attests <;> simp
    have hstl : st.s.lingers = false := by
      revert hc; cases st.s.lingers <;> simp
    have hat : s.attests = true := h.settings.1.symm.trans hst
    have hal : s.lingers = false := h.settings.2.symm.trans hstl
    refine forIn_inv (Ok s e A) h fun t _ p hp => ?_
    show Ok s e A (lackingStep st.s t p)
    unfold lackingStep
    split
    · rename_i hcond
      have h0 : lastImplementation (lackingTask p t) ≠ 0 := by
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hcond
        exact hcond.2
      exact Ok.returnMoved hp h0 fun _ => ⟨Or.inr he, hat⟩
    · split
      · exact Ok.rejoinAttester hp (Or.inr he) hat hal
      · exact hp

theorem Ok.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Ok s e A st)
    (hin : InputsReturn s e st)
    (hent : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)) :
    Ok s e A (returnAttested st ti c).2 := by
  by_cases hg : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested Workflow.returnAttestedAt
    simp only [Id.run_bind, Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor st ti).length == 0
  · unfold Workflow.returnAttested Workflow.returnAttestedAt
    simp only [Id.run_bind, Id.run_pure, hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor st ti ≠ [] := by
    intro hn; rw [hn] at hf; exact hf rfl
  rw [returnAttested_input_trace st ti c ha himp hins hf']
  rw [returnInputTrace_loop]
  refine forIn_inv (Ok s e A) ?_ fun _ _ p hp =>
    Ok.returnInputStep hp fun hd => ⟨Or.inl ⟨(hin hd).1, (hin hd).2.1⟩, (hin hd).2.2 ▸ ha⟩
  unfold failedTells
  exact forIn_inv (Ok s e A) (Ok.waitAttestation h hent) fun _ _ p hp => Ok.tellInputHead hp

/-- The task at `ti` of `st` returns, by the event, to the place a fail returns it to (`returnPlace`); the event
would also move it on from its place (where an attester's failed inputs return, it waits there for its attestation). -/
def ReturnsTo (s : State) (e : Event) (st : Stepping) (ti : Nat) (rt : Int64) : Prop :=
  C5Frames.DistinctTasks s → (e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∧ st.s.attests = s.attests) ∧
    taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    EntersBy s e (st.s.tasks.getD ti default).id (returnPlace (st.s.tasks.getD ti default) rt) ∧
    EntersBy s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)

theorem returnAttested_false {st : Stepping} {ti : Nat} {c : Handoff}
    (h : (returnAttested st ti c).1 = false) : (returnAttested st ti c).2 = st := by
  revert h
  unfold returnAttested returnAttestedAt
  simp only [Id.run_bind, Id.run_pure]
  split
  · intro _; rfl
  · split
    · intro _; rfl
    · intro h; simp at h

theorem Ok.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Ok s e A st) (hrt : ReturnsTo s e st ti rt) :
    Ok s e A (returnWork st ti rt c reason n w) := by
  have hin : InputsReturn s e st := fun hd => (hrt hd).1
  have hent : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) :=
    fun hd => (hrt hd).2.2.2.merge
  have hq := @returnAttested_false st ti c
  cases hra : (Workflow.returnAttested st ti c).1
  · have hq' := hq hra
    ok_unfold [Workflow.returnWork]
    try simp only [hra, hq', Bool.false_eq_true, ↓reduceIte]
    repeat' ok_step2
    all_goals first
      | exact h.lines
      | exact C5Frames.linked_of_fields (C5Frames.linked_getD h.lines _) rfl rfl
      | (unfold MergeEntered
         intro hd
         obtain ⟨-, -, hE, -⟩ := hrt hd
         exact hE.merge)
      | (refine ⟨returnPlace (st.s.tasks.getD ti default) rt, by assumption, ?_⟩
         exact (hrt (by assumption)).2.2.1.merge)
      | exact (hrt (by assumption)).2.2.1
      | (unfold StandsIn
         intro hd
         obtain ⟨-, hti, -, -⟩ := hrt hd
         try dsimp only
         try simp only [C5Reach.leftFrom_tasks]
         exact ⟨ti, stands_put' hti rfl⟩)
      | (exfalso; simp_all)
  · ok_unfold [Workflow.returnWork]
    try simp only [hra, ↓reduceIte, eq_self_iff_true, ite_true]
    repeat' ok_step2
    all_goals first
      | exact (Ok.returnAttested h hin hent).lines
      | exact hin
      | exact hent

/-- The task at `ti` of `st` settles its review round by the event: it moves on, or returns where it
returns to by default. -/
def SettlesAt (s : State) (e : Event) (st : Stepping) (ti : Nat) : Prop :=
  C5Frames.DistinctTasks s → (e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∧ st.s.attests = s.attests) ∧
    taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    EntersBy s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) ∧
    EntersBy s e (st.s.tasks.getD ti default).id (returnPlace (st.s.tasks.getD ti default) 0)

theorem Ok.settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Ok s e A st) (hset : SettlesAt s e st ti) :
    Ok s e A (settleRound st ti row before at' c n w) := by
  have hrej := (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have happ := (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  ok_unfold [Workflow.settleRound]
  have htk : (Workflow.rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by
    rw [hrej.2]
  have hret : ReturnsTo s e (Workflow.rejectedAttestation st (st.s.tasks.getD ti default) row).2 ti 0 := by
    intro hd
    obtain ⟨hr, hti, hmo, hrt⟩ := hset hd
    have hat : (Workflow.rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.attests = st.s.attests := by
      rw [hrej.2]
    rw [htk]
    exact ⟨⟨hr.1, hr.2.1, hat.trans hr.2.2⟩, hti, hrt, hmo⟩
  repeat' ok_step2
  all_goals first
    | exact hret
    | (unfold MovesOn
       intro hd
       obtain ⟨-, hti, hmo, -⟩ := hset hd
       rw [happ.2]
       exact ⟨hti, hmo⟩)

/-- Each task the settle can move on is, by the event, to enter the place after its own: the tasks that
run and wait for their attestation, on a plan that attests and does not linger. -/
def SettleOK (s : State) (e : Event) (st : Stepping) : Prop :=
  C5Frames.DistinctTasks s → (st.s.tasks.map (·.id)).Nodup ∧
    (st.s.attests = true → st.s.lingers = false → ∀ T ∈ st.s.tasks, T.state = TaskRunning →
      T.wait = WaitAttestation → EntersBy s e T.id (T.«at» + 1))

set_option maxHeartbeats 1000000 in
theorem Ok.settleAttestations {st : Stepping} (h : Ok s e A st) (hset : SettleOK s e st)
    (hev : e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventSettle) :
    Ok s e A (settleAttestations st) := by
  unfold Workflow.settleAttestations
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  rename_i hg
  have hg' : st.s.attests = true ∧ st.s.lingers = false := by
    cases ha : st.s.attests <;> cases hl : st.s.lingers <;> simp_all
  have hsa : s.attests = true := h.settings.1.symm.trans hg'.1
  have hsl : s.lingers = false := h.settings.2.symm.trans hg'.2
  have hW := SettleFrame.whole_finishAttested st
  have h0 : SettleFrame.Inv st (Workflow.finishAttested st).s.tasks 0 (Workflow.finishAttested st) := by
    obtain ⟨⟨ha, hm, hid, l, hl⟩, hd⟩ := hW
    refine ⟨⟨ha, hm, hid, l, hl, fun j => ?_⟩, fun k _ => SettleFrame.DoneOrSame.refl _⟩
    rcases hd j with h | ⟨-, h⟩
    · exact Or.inl h
    · exact Or.inr (Or.inl h)
  refine (SettleFrame.forIn_pos (P := fun n x => Ok s e A x ∧ (C5Frames.DistinctTasks s →
    SettleFrame.Inv st (Workflow.finishAttested st).s.tasks n x)) _ _ _ ⟨Ok.finishAttested h, fun _ => h0⟩ ?_).1
  intro n hn x ⟨hx, hxi⟩
  by_cases hd : C5Frames.DistinctTasks s
  · obtain ⟨hN, hwait⟩ := hset hd
    have hxi' := hxi hd
    have hids : (Workflow.finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hxl : n < x.s.tasks.length := by
      rw [SettleFrame.length_of_ids hxi'.1.2.2.1, ← SettleFrame.length_of_ids hids]; exact hn
    have hxN : (x.s.tasks.map (·.id)).Nodup := by rw [hxi'.1.2.2.1]; exact hN
    have hti : taskIndex x.s.tasks ((Workflow.finishAttested st).s.tasks.getD n default).id = (n, true) := by
      rw [← SettleFrame.getD_id (hxi'.1.2.2.1.trans hids.symm) n]
      exact SettleFrame.taskIndex_nodup hxN hxl
    have hstl : n < st.s.tasks.length := by rw [← SettleFrame.length_of_ids hids]; exact hn
    try dsimp only
    rw [hti]
    try dsimp only
    split
    · exact ⟨_, rfl, Ok.rejoinAttester hx hev hsa hsl, fun _ => SettleFrame.rejoin_step hxi'⟩
    split
    · exact ⟨_, rfl, hx, fun _ => hxi'.skip⟩
    rename_i hB
    obtain ⟨hr, hw⟩ := SettleFrame.guard_bools hB
    have hS := hW.2
    have hT : (Workflow.finishAttested st).s.tasks.getD n default = st.s.tasks.getD n default := by
      rcases hS n with h0 | ⟨-, h0⟩
      · exact h0
      · rw [h0] at hw; simp [WaitAttestation] at hw
    have hxn : x.s.tasks.getD n default = (Workflow.finishAttested st).s.tasks.getD n default :=
      (hxi'.2 n (Nat.le_refl n)).of_ne (by rw [hr]; exact SettleFrame.running_ne_passed)
    have hmv : MovesOn s e x n := by
      intro _
      rw [hxn]
      refine ⟨by rw [← hxn]; exact SettleFrame.taskIndex_nodup hxN hxl, ?_⟩
      rw [hT] at hr hw ⊢
      exact hwait hg'.1 hg'.2 _ (by simp [List.getD_eq_getElem?_getD, hstl]) hr hw
    repeat' split
    all_goals refine ⟨_, rfl, ?_, fun _ => ?_⟩
    all_goals first
      | exact hx
      | exact Ok.rejoinAttester hx hev hsa hsl
      | exact Ok.moveOn hx hmv
      | exact hxi'.skip
      | exact SettleFrame.rejoin_step hxi'
      | exact SettleFrame.move_step hxi' hS hxl hxN hr hw _ _ _ (SettleFrame.endingOf_task _ _ _ _ _)
  · try dsimp only
    repeat' split
    all_goals refine ⟨_, rfl, ?_, fun hd' => absurd hd' hd⟩
    all_goals first
      | exact hx
      | exact Ok.rejoinAttester hx hev hsa hsl
      | exact Ok.moveOn hx (fun hd' => absurd hd' hd)

/-! ## The reports and their outputs -/

theorem report_cases (s : State) (r : Report) :
    InvalidReturnTo r ∨ NoRun s r ∨ StaleAttempt s r ∨
      (Serves s r ∧
        (r.role = Architect ∨ (taskIndex s.tasks (scopeTask s r)).2 = false ∨ (Case.task s r).state = TaskPassed)) ∨
      AnotherAuthor s r ∨ RunSuperseded s r ∨ StaleEntryAhead s r ∨ StaleEntryBehind s r ∨
      (Judged s r ∧ RefusedLater s r) ∨
      Taken s r := by
  by_cases h0 : r.returnTo < 0
  · exact Or.inl h0
  have hF : Fresh s r := Int64.not_lt.mp h0
  have hS : NoRun s r ∨ StaleAttempt s r ∨ Serves s r := by
    by_cases hz : r.serving = 0
    · by_cases ht : (taskIndex s.tasks r.task).2 = true
      · exact Or.inl ⟨hF, hz, ht⟩
      · exact Or.inr (Or.inr ⟨hF, Or.inl ⟨hz, Bool.eq_false_iff.mpr ht⟩⟩)
    · by_cases hg : r.serving ≠ s.generation ∨ r.generation ≠ s.generation
      · exact Or.inr (Or.inl ⟨hF, hz, hg⟩)
      · simp only [not_or, Decidable.not_not] at hg
        exact Or.inr (Or.inr ⟨hF, Or.inr ⟨hz, hg.1, hg.2⟩⟩)
  rcases hS with hS | hS | hS
  · exact Or.inr (Or.inl hS)
  · exact Or.inr (Or.inr (Or.inl hS))
  by_cases hx : r.role = Architect ∨ (taskIndex s.tasks (scopeTask s r)).2 = false ∨ (Case.task s r).state = TaskPassed
  · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hS, hx⟩)))
  simp only [not_or, Bool.not_eq_false] at hx
  have hO : OfTask s r := ⟨hS, hx.1, hx.2.1, hx.2.2⟩
  by_cases hw : (Case.task s r).id ≠ "" ∧ Case.worker s r ≠ "" ∧ r.claim ≠ "" ∧ r.claim ≠ Case.worker s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hO, hw⟩))))
  have hwd : (Case.task s r).id = "" ∨ Case.worker s r = "" ∨ r.claim = "" ∨ r.claim = Case.worker s r := by
    by_cases h1 : (Case.task s r).id = ""
    · exact Or.inl h1
    by_cases h2 : Case.worker s r = ""
    · exact Or.inr (Or.inl h2)
    by_cases h3 : r.claim = ""
    · exact Or.inr (Or.inr (Or.inl h3))
    exact Or.inr (Or.inr (Or.inr (Classical.byContradiction fun h4 => hw ⟨h1, h2, h3, h4⟩)))
  by_cases hsup : Supersedes s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hO, hwd, hsup⟩)))))
  have hW : OfTheWorker s r := ⟨hO, hwd, hsup⟩
  by_cases h5a : StaleEntryAhead s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h5a))))))
  by_cases h5b : StaleEntryBehind s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h5b)))))))
  by_cases hRL : RefusedLater s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨⟨hW, h5a, h5b⟩, hRL⟩))))))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨⟨hW, h5a, h5b⟩, hRL⟩))))))))

/-! ## The effects of every step -/

theorem ok_init (t : Core.Time) (he : e.kind = EventReport) : Ok s e s.applied { s, effects := [], «at» := t } :=
  ⟨rfl, rfl, rfl, good_nil, fun _ ho => Or.inl ho, C5Frames.lines_refl s,
    by simp [EventPull, he, EventReport, EventPullRequest], waiters_init s [], rfl, ⟨rfl, rfl⟩⟩

theorem ok_initPull (t : Core.Time) (he : e.kind = EventPullRequest) (ho : e.pullRequest.own = true) :
    Ok s e s.applied { s := { s with pullRequest := e.pullRequest.pullRequest }, effects := [], «at» := t } :=
  ⟨rfl, rfl, rfl, good_nil, fun _ ho => Or.inl ho, C5Frames.lines_refl s,
    by simp [EventPull, he, ho], waiters_init s [], rfl, ⟨rfl, rfl⟩⟩

theorem ok_spend {st : Stepping} {r : Report} (h : Ok s e A st) :
    Ok s e (putApplied st.s.applied { key := r.key, report := r.body }) (spend st r) :=
  ⟨h.issue, h.owner, rfl, h.good, h.owed, h.lines, h.pull, h.waiters, h.generation, h.settings⟩

theorem good_refuse {st : Stepping} {status : Int64} {code w : String} (h : Ok s e A st) :
    Good s e (refuse st status code w).2 := (ok_emit' h rfl).good

theorem good_refuseSpent {st : Stepping} {r : Report} {code w : String} (h : Ok s e A st) :
    Good s e (refuseSpent st r code w).2 := good_refuse (ok_spend h)

theorem good_refShape {t : Core.Time} {r : Report} {out : State × List Effect} (he : e.kind = EventReport) (h : RefShape s t r out) :
    Good s e out.2 := by
  rcases h with ⟨code, w, rfl⟩ | ⟨status, code, w, rfl⟩
  · exact good_refuseSpent (ok_init t he)
  · exact good_refuse (ok_init t he)

theorem paired_closes {issue outcome : String} {L : Core.EffectID} {l : List Owed} :
    Paired s (emitted (closeOf issue outcome) L l) := by
  induction l generalizing L with
  | nil => trivial
  | cons o l ih =>
    simp only [emitted]
    exact paired_cons_plain (by simp only [closeOf]; decide)
      (expects_none (by simp only [closeOf]; decide) (by simp only [closeOf]; decide)) ih

theorem ok_takenWith {t : Core.Time} {row : Row} {g : Option GroupTake} (hT : Taken s e.report)
    (hz : C5Frames.ReadState s e.report = s) (hl : C5Frames.LateMember s e.report → C5Frames.LateRead s e.report)
    (he : e.kind = EventReport) :
    Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) (takenWith s t e.report row g) := by
  unfold takenWith
  rw [closeOwed_eq]
  refine ⟨rfl, rfl, rfl, ⟨?_, ?_, ?_⟩, ?_, C5Frames.lines_refl s, ?_, waiters_init s _, rfl, ⟨rfl, rfl⟩⟩
  · simp only [List.nil_append]
    exact paired_closes
  · intro f hf _
    simp only [List.nil_append] at hf
    obtain ⟨o, ho, hfo⟩ := mem_emitted hf
    obtain ⟨hol, hm⟩ := List.mem_filter.mp ho
    have hfc : f.close = (closeOf s.issue Core.Advanced o).close := by rw [hfo]
    exact Or.inl ⟨o, hol, by rw [hfc]; rfl, Or.inr ⟨by rw [hfc]; rfl, he, ⟨by rw [hz]; exact hT, hl⟩,
      by rw [hz]; exact hm⟩⟩
  · intro f hf hk
    simp only [List.nil_append] at hf
    exact absurd ((mem_emitted_close hf).symm.trans hk) (by decide)
  · intro o ho
    exact Or.inl (List.mem_filter.mp ho).1
  · simp [EventPull, he, EventReport, EventPullRequest]

theorem Pre.ok {t : Core.Time} {st : Stepping} (hT : Taken s e.report) (hz : C5Frames.ReadState s e.report = s)
    (hl : C5Frames.LateMember s e.report → C5Frames.LateRead s e.report)
    (he : e.kind = EventReport) (h : C5Reach.Pre s t e.report st) :
    Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) st := by
  induction h with
  | base row g h => subst h; exact ok_takenWith hT hz hl he
  | keep _ _ _ ih => exact Ok.keepAttestations ih
  | merger _ _ ih => exact Ok.mergerCompleted (ok_update ih ih.lines)
  | plain f hq _ ih => exact ok_emit ih hq
  | rows _ _ ih => exact ok_update ih ih.lines
  | lateReview _ _ _ _ _ ih => exact Ok.tellLateReview ih
  | pullRequest _ _ _ _ ih => exact Ok.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb => exact ok_ite iha ihb

theorem returnTarget_congr {a b : Task} (h1 : a.line = b.line) (h2 : a.«at» = b.«at») :
    returnTarget a = returnTarget b := by
  have hs : ∀ p, isStepPlace a p = isStepPlace b p := fun p => by
    unfold isStepPlace stepAt
    rw [h1]
  unfold returnTarget
  simp only [hs, h1, h2]

/-- The report's own task in a stepping the report reaches before it moves a task: at the first index of
its id, with the input's id, place and line. -/
theorem pre_src {t : Core.Time} {P : Stepping} (hT : Taken s e.report) (hp : C5Reach.Pre s t e.report P)
    (hd : C5Frames.DistinctTasks s) :
    taskIndex P.s.tasks (P.s.tasks.getD (Case.index s e.report) default).id = (Case.index s e.report, true) ∧
    (P.s.tasks.getD (Case.index s e.report) default).id = (Case.task s e.report).id ∧
    (P.s.tasks.getD (Case.index s e.report) default).«at» = (Case.task s e.report).«at» ∧
    (P.s.tasks.getD (Case.index s e.report) default).line = (Case.task s e.report).line := by
  have hk := hp.kept
  have hf := (OfTask.bools hT.1.1.1).2.1
  have hlt := (C5Frames.taskIndex_found hf).1
  obtain ⟨h1, h2, h3⟩ := hk.getD (Case.index s e.report)
  refine ⟨C5Frames.taskIndex_nodup ?_ ?_, h1, h2, h3⟩
  · show (List.map _ _).Nodup
    rw [hk.ids]
    exact hd
  · rw [SettleFrame.length_of_ids hk.ids]
    exact hlt

theorem ReachAt.ok {t : Core.Time} {st : Stepping} (hT : Taken s e.report) (hz : C5Frames.ReadState s e.report = s)
    (hl : C5Frames.LateMember s e.report → C5Frames.LateRead s e.report)
    (he : e.kind = EventReport) (h : C5Reach.ReachAt s t e.report st) :
    Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) st := by
  have hT' : C5Frames.TakenRead s e.report := ⟨by rw [hz]; exact hT, hl⟩
  induction h with
  | pre hp => exact Pre.ok hT hz hl he hp
  | moveOn c n w hp =>
    refine Ok.moveOn (Pre.ok hT hz hl he hp) (fun hd => ?_)
    obtain ⟨hti, h1, h2, -⟩ := pre_src hT hp hd
    exact ⟨hti, Or.inl (Or.inl ⟨he, hT', Or.inl ⟨h1, Or.inl (by rw [h2])⟩⟩)⟩
  | returnWork c reason n w hp =>
    refine Ok.returnWork (Pre.ok hT hz hl he hp) fun hd => ?_
    obtain ⟨hti, h1, h2, h3⟩ := pre_src hT hp hd
    refine ⟨⟨he, hT', hp.kept.2.1⟩, hti, Or.inl (Or.inl ⟨he, hT', Or.inl ⟨h1, ?_⟩⟩),
      Or.inl (Or.inl ⟨he, hT', Or.inl ⟨h1, Or.inl (by rw [h2])⟩⟩)⟩
    unfold returnPlace
    dsimp only
    split
    · exact Or.inr (Or.inl rfl)
    · split
      · exact Or.inr (Or.inr (Or.inl (returnTarget_congr h3 h2)))
      · exact Or.inr (Or.inr (Or.inr h2))
  | settleRound row before at' c n w hp =>
    refine Ok.settleRound (Pre.ok hT hz hl he hp) fun hd => ?_
    obtain ⟨hti, h1, h2, h3⟩ := pre_src hT hp hd
    refine ⟨⟨he, hT', hp.kept.2.1⟩, hti, Or.inl (Or.inl ⟨he, hT', Or.inl ⟨h1, Or.inl (by rw [h2])⟩⟩),
      Or.inl (Or.inl ⟨he, hT', Or.inl ⟨h1, ?_⟩⟩)⟩
    unfold returnPlace
    dsimp only
    split
    · rename_i hgt
      exact absurd hgt (by decide)
    · split
      · exact Or.inr (Or.inr (Or.inl (returnTarget_congr h3 h2)))
      · exact Or.inr (Or.inr (Or.inr h2))
  | plain f hq _ ih => exact ok_emit ih hq
  | ite _ _ iha ihb => exact ok_ite iha ihb

theorem good_servesNoRun {t : Core.Time} {T : Task} {r : Report} (he : e.kind = EventReport) :
    Good s e (servesNoRun { s, effects := [], «at» := t } T r).2 := by
  unfold servesNoRun
  simp only [Id.run_pure, Id.run_bind, id_pure, id_run]
  split
  · exact good_refuse (ok_init t he)
  · split
    · exact good_refuse (ok_init t he)
    · exact good_refuse (ok_init t he)

/-- `good_servesNoRun` from any `Ok` stepping. -/
theorem good_servesNoRun_of {st : Stepping} {T : Task} {r : Report} (h : Ok s e A st) :
    Good s e (servesNoRun st T r).2 := by
  unfold servesNoRun
  simp only [Id.run_pure, Id.run_bind, id_pure, id_run]
  split
  · exact good_refuse h
  · split
    · exact good_refuse h
    · exact good_refuse h

theorem servesNoRun_tasks (st : Stepping) (T : Task) (r : Report) : (servesNoRun st T r).1.tasks = st.s.tasks := by
  unfold servesNoRun
  simp only [Id.run_pure, Id.run_bind, id_pure, id_run]
  split
  · rfl
  · split <;> rfl

/-- A taken report's output, read on the input with no group's take: its report path's stepping, settled, `Ok`. -/
theorem takenOn_ok (hT : Taken s e.report) (hz : C5Frames.ReadState s e.report = s)
    (hlr : C5Frames.LateMember s e.report → C5Frames.LateRead s e.report) (he : e.kind = EventReport) :
    ∃ st, (reportOn { s, effects := [], «at» := e.«at» } e.report).out =
        ((settleAttestations st).s, (settleAttestations st).effects) ∧
      Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) (settleAttestations st) := by
  have hT' : C5Frames.TakenRead s e.report := ⟨by rw [hz]; exact hT, hlr⟩
  obtain ⟨st, hR, hout⟩ := C5Reach.reportOn_takenAt (t := e.«at») hT
  have hok := ReachAt.ok hT hz hlr he hR
  refine ⟨st, hout, Ok.settleAttestations hok (fun hd => ?_) (Or.inl ⟨he, hT'⟩)⟩
  obtain ⟨hw, hids⟩ := C5Reach.ReachAt.reached (s := s) (r := e.report) hT hR
  have hid := hids hd
  simp only [C5Reach.ids] at hid
  refine ⟨by rw [hid]; exact hd, fun ha hl T hT'' hs hwt => ?_⟩
  rcases hw T hT'' hs hwt with ⟨t0, ht0, hid0, hat, hs0, hw0⟩ | ⟨hid0, hat⟩
  · exact Or.inl (Or.inl ⟨he, hT', Or.inr (Or.inr ⟨hok.settings.1 ▸ ha, hok.settings.2 ▸ hl, t0, ht0, hid0, hs0,
      hw0, by rw [hat]⟩)⟩)
  · exact Or.inl (Or.inl ⟨he, hT', Or.inl ⟨hid0, Or.inl (by rw [hat])⟩⟩)

/-- A report read on the input with no group's take: its effects are good. -/
theorem reportOn_good (he : e.kind = EventReport) (hz : C5Frames.ReadState s e.report = s)
    (hlr : C5Frames.LateMember s e.report → C5Frames.LateRead s e.report) :
    Good s e (reportOn { s, effects := [], «at» := e.«at» } e.report).out.2 := by
  rcases report_cases s e.report with h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [reportOn_invalidReturnTo h]; exact good_refuse (ok_init _ he)
  · rw [reportOn_noRun h]; exact good_servesNoRun he
  · obtain ⟨w, hw⟩ := reportOn_stale (t := e.«at») (g := none) h
    rw [hw]; exact good_refuseSpent (ok_init _ he)
  · obtain ⟨code, w, hw⟩ := reportOn_noTask (t := e.«at») (g := none) h
    rw [hw]; exact good_refuseSpent (ok_init _ he)
  · obtain ⟨w, hw⟩ := reportOn_author (t := e.«at») (g := none) h
    rw [hw]; exact good_refuse (ok_init _ he)
  · obtain ⟨w, hw⟩ := reportOn_superseded (t := e.«at») (g := none) h
    rw [hw]; exact good_refuse (ok_init _ he)
  · obtain ⟨code, w, hw⟩ := reportOn_ahead (t := e.«at») (g := none) h
    rw [hw]; exact good_refuse (ok_init _ he)
  · obtain ⟨w, hw⟩ := reportOn_behind (t := e.«at») (g := none) h
    rw [hw]
    exact good_refuse (ok_ite (ok_ite (ok_resend (ok_init _ he) rfl) (ok_owe (ok_init _ he) (Or.inr rfl) rfl))
      (ok_init _ he))
  · rcases reportOn_later (t := e.«at») (g := none) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact good_refuseSpent (ok_init _ he)
    · rw [hw]; exact good_refuse (ok_init _ he)
  · obtain ⟨st, hout, hok⟩ := takenOn_ok h hz hlr he
    rw [hout]
    exact hok.good

/-- A late member's report (`lateMember`): the checks of its generation as `reportOn` reads them, or the one effect
that tells its claim it was not counted. -/
theorem late_good {ti : Nat} {m : Int64} (he : e.kind = EventReport) (hm : reportMember s e.report = (ti, m))
    (hs : memberStanding (s.tasks.getD ti default) m = false) :
    Good s e (lateMember { s, effects := [], «at» := e.«at» } e.report ti).2 := by
  unfold lateMember
  split
  · next hc =>
    refine reportOn_good he (C5Frames.readState_late hm hs) fun _ => ?_
    simp only [Bool.or_eq_true, decide_eq_true_eq, beq_iff_eq, bne_iff_ne, ne_eq] at hc
    unfold C5Frames.LateRead
    rcases hc with ((h1 | h2) | h3) | h4
    · exact Or.inl h1
    · exact Or.inr (Or.inl h2)
    · exact Or.inr (Or.inr (Or.inl h3))
    · exact Or.inr (Or.inr (Or.inr h4))
  · split
    · exact good_refuse (ok_init _ he)
    · exact (ok_emit' (ok_init _ he) rfl).good

/-! ### A standing member's report (`report`'s member branch)

`report` reads a standing member's report on the input with its task read at the member's place (`memberStart`,
`C5Frames.ReadState`), under its group's take: the reading moves no task (`C5Reach.ReachG`), so its effects are `Ok`
from the input itself; then `afterMemberReport` stands the task at its group's first member again, takes the report
into the group's record and settles the group (`settleGroup`). -/

/-- The rows and key a taken report writes, read on the input with its task at the member's place. -/
theorem ok_takenWith_view {t : Core.Time} {row : Row} {g : Option GroupTake} {l : List Task}
    (hT : C5Frames.TakenRead s e.report) (hz : C5Frames.ReadState s e.report = { s with tasks := l })
    (hl : C5Frames.LinesFrom s l) (he : e.kind = EventReport) :
    Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body })
      (takenWith { s with tasks := l } t e.report row g) := by
  unfold takenWith
  rw [closeOwed_eq]
  refine ⟨rfl, rfl, rfl, ⟨?_, ?_, ?_⟩, ?_, hl, ?_, waiters_init s _, rfl, ⟨rfl, rfl⟩⟩
  · simp only [List.nil_append]
    exact paired_closes
  · intro f hf _
    simp only [List.nil_append] at hf
    obtain ⟨o, ho, hfo⟩ := mem_emitted hf
    obtain ⟨hol, hm⟩ := List.mem_filter.mp ho
    have hfc : f.close = (closeOf s.issue Core.Advanced o).close := by rw [hfo]
    exact Or.inl ⟨o, hol, by rw [hfc]; rfl, Or.inr ⟨by rw [hfc]; rfl, he, hT, by rw [hz]; exact hm⟩⟩
  · intro f hf hk
    simp only [List.nil_append] at hf
    exact absurd ((mem_emitted_close hf).symm.trans hk) (by decide)
  · intro o ho
    exact Or.inl (List.mem_filter.mp ho).1
  · simp [EventPull, he, EventReport, EventPullRequest]

theorem PreG.ok_view {t : Core.Time} {G : Option GroupTake} {st : Stepping} {l : List Task}
    (hT : C5Frames.TakenRead s e.report) (hz : C5Frames.ReadState s e.report = { s with tasks := l })
    (hl : C5Frames.LinesFrom s l) (he : e.kind = EventReport)
    (h : C5Reach.PreG { s with tasks := l } t e.report G st) :
    Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) st := by
  induction h with
  | base row h => subst h; exact ok_takenWith_view hT hz hl he
  | keep _ _ _ ih => exact Ok.keepAttestations ih
  | merger _ _ ih => exact Ok.mergerCompleted (ok_update ih ih.lines)
  | plain f hq _ ih => exact ok_emit ih hq
  | rows _ _ ih => exact ok_update ih ih.lines
  | lateReview _ _ _ _ _ ih => exact Ok.tellLateReview ih
  | pullRequest _ _ _ _ ih => exact Ok.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb => exact ok_ite iha ihb

/-- The review round's answer under a take: it moves no task, so it is `Ok` as its tells and attestations are. -/
theorem Ok.settleRound_take {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} {g : GroupTake} (h : Ok s e A st) (hg : st.group = some g) :
    Ok s e A (settleRound st ti row before at' c n w) := by
  have hrg := C5Reach.rejectedAttestation_group st (st.s.tasks.getD ti default) row
  have hag := C5Reach.approveAttestation_group st (st.s.tasks.getD ti default) row
  have hR := Ok.rejectedAttestation (t := st.s.tasks.getD ti default) (row := row) h
  have hA := Ok.approveAttestation (t := st.s.tasks.getD ti default) (row := row) h
  unfold Workflow.settleRound
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | (rw [returnWork_group _ _ _ _ _ _ _ (hrg.trans hg)]; exact ok_update hR hR.lines)
    | (rw [moveOn_group _ _ _ _ _ (hag.trans hg)]; exact ok_update hA hA.lines)
    | exact Ok.openRound (Ok.tellRejection hR)
    | exact Ok.openRound hA
    | exact Ok.openRound (Ok.tellStuckMergeState h)
    | exact Ok.openRound (Ok.stuckRound h)
    | exact Ok.openRound h

theorem ReachG.ok_view {t : Core.Time} {G : Option GroupTake} {st : Stepping} {l : List Task}
    (hG : C5Reach.TakeOK e.report G) (hT : C5Frames.TakenRead s e.report)
    (hz : C5Frames.ReadState s e.report = { s with tasks := l }) (hl : C5Frames.LinesFrom s l)
    (he : e.kind = EventReport) (h : C5Reach.ReachG { s with tasks := l } t e.report G st) :
    Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) st := by
  induction h with
  | pre hp => exact PreG.ok_view hT hz hl he hp
  | moveOn c n w hp =>
    obtain ⟨g, hg, -⟩ := hG
    have hP := PreG.ok_view hT hz hl he hp
    rw [moveOn_group _ _ _ _ _ (hp.group.trans hg)]
    exact ok_update hP hP.lines
  | returnWork c reason n w hp =>
    obtain ⟨g, hg, -⟩ := hG
    have hP := PreG.ok_view hT hz hl he hp
    rw [returnWork_group _ _ _ _ _ _ _ (hp.group.trans hg)]
    exact ok_update hP hP.lines
  | settleRound row before at' c n w hp =>
    obtain ⟨g, hg, -⟩ := hG
    exact Ok.settleRound_take (PreG.ok_view hT hz hl he hp) (hp.group.trans hg)
  | plain f hq _ ih => exact ok_emit ih hq
  | ite _ _ iha ihb => exact ok_ite iha ihb

/-- A standing member's report the member's view takes: its reading under the group's take is a stepping `Ok` from the
input, whose take is the report's, and which moves no task. -/
theorem member_reach {ti : Nat} {m : Int64} (he : e.kind = EventReport)
    (hm : reportMember s e.report = (ti, m)) (h0 : m ≠ 0) (hs : memberStanding (s.tasks.getD ti default) m = true)
    (hT : Taken (memberStart s e.«at» ti m).s e.report) :
    ∃ st, reportOn (memberStart s e.«at» ti m) e.report = reportOn.settleOwed st ∧
      Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) st ∧
      C5Reach.TakeOK e.report st.group ∧
      st.s.tasks = putTask s.tasks ti (memberView (s.tasks.getD ti default) m) := by
  obtain ⟨st, hR, hX⟩ := C5Reach.reportOn_takenG (t := e.«at») { place := m } hT
  have hG : C5Reach.TakeOK e.report (some { place := m }) := ⟨_, rfl, Or.inl rfl⟩
  have hl : C5Frames.LinesFrom s (putTask s.tasks ti (memberView (s.tasks.getD ti default) m)) :=
    C5Frames.lines_putTask (C5Frames.lines_refl s)
      (C5Frames.linked_of_fields (C5Frames.linked_getD (C5Frames.lines_refl s) ti) rfl rfl)
  have hz : C5Frames.ReadState s e.report =
      { s with tasks := putTask s.tasks ti (memberView (s.tasks.getD ti default) m) } :=
    C5Frames.readState_member (t := e.«at») hm h0 hs
  have hTR : C5Frames.TakenRead s e.report := C5Frames.takenRead_of_member hm h0 hs hT
  exact ⟨st, hX, ReachG.ok_view hG hTR hz hl he hR, hR.take hG, hR.tasks hG⟩

theorem Ok.forgetMember {st : Stepping} {task : String} {place : Int64} (h : Ok s e A st) :
    Ok s e A (forgetMember st task place) := by
  unfold Workflow.forgetMember
  split
  · exact h
  · exact ok_update h h.lines

theorem forgetMember_tasks (st : Stepping) (task : String) (place : Int64) :
    (forgetMember st task place).s.tasks = st.s.tasks := by
  unfold Workflow.forgetMember
  split <;> rfl

/-- The owner is told each member's step finished, and each run but the carried one ends: quiet effects. -/
theorem Ok.endGroupRunsLoop {t : Task} {carried : MemberReport} {target : Int64} :
    ∀ (ms : List MemberReport) (acc : Stepping × Notice × StepRecord), Ok s e A acc.1 →
      Ok s e A (endGroupRunsLoop t carried target ms acc).1
  | [], _, h => h
  | m :: ms, (st, ended, worked), h => by
    have ht : ∀ n, Ok s e A (if ms.isEmpty then st else tellEnded st n) := fun n => by
      split
      · exact h
      · exact Ok.tellEnded h
    by_cases hp : (m.place == carried.place) = true
    · simp only [endGroupRunsLoop, hp, ↓reduceIte]
      exact Ok.endGroupRunsLoop ms _ (ht _)
    · simp only [endGroupRunsLoop, hp, Bool.false_eq_true, ↓reduceIte]
      exact Ok.endGroupRunsLoop ms _ (ok_emit' (ht _) (by rfl))

theorem endGroupRunsLoop_tasks {t : Task} {carried : MemberReport} {target : Int64} :
    ∀ (ms : List MemberReport) (acc : Stepping × Notice × StepRecord),
      (endGroupRunsLoop t carried target ms acc).1.s.tasks = acc.1.s.tasks
  | [], _ => rfl
  | m :: ms, (st, ended, worked) => by
    have ht : ∀ n, (if ms.isEmpty then st else tellEnded st n).s.tasks = st.s.tasks := fun n => by
      split
      · rfl
      · unfold tellEnded
        split <;> rfl
    by_cases hp : (m.place == carried.place) = true
    · simp only [endGroupRunsLoop, hp, ↓reduceIte]
      rw [endGroupRunsLoop_tasks ms]
      exact ht _
    · simp only [endGroupRunsLoop, hp, Bool.false_eq_true, ↓reduceIte]
      rw [endGroupRunsLoop_tasks ms]
      exact ht _

theorem Ok.endGroupRuns {st : Stepping} {t : Task} {reports : List MemberReport} {carried : MemberReport}
    {target : Int64} (h : Ok s e A st) : Ok s e A (endGroupRuns st t reports carried target).1 :=
  Ok.endGroupRunsLoop reports (st, default, default) h

theorem endGroupRuns_tasks (st : Stepping) (t : Task) (reports : List MemberReport) (carried : MemberReport)
    (target : Int64) : (endGroupRuns st t reports carried target).1.s.tasks = st.s.tasks :=
  endGroupRunsLoop_tasks reports (st, default, default)

theorem Ok.endMembersHeld {t : Task} : ∀ (ms : List MemberReport) (st : Stepping), Ok s e A st →
    Ok s e A (endMembersHeld t ms st)
  | [], _, h => h
  | m :: ms, st, h => by
    simp only [endMembersHeld]
    exact Ok.endMembersHeld ms _ (ok_emit' h (by rfl))

/-- The place a list of member reports read from places ends at is the place the list ends at. -/
theorem getLastD_map_place (f : Int64 → MemberReport) (hf : ∀ p, (f p).place = p) :
    ∀ (l : List Int64) (x : Int64), ((l.map f).getLastD (f x)).place = l.getLastD x
  | [], x => by simp [hf]
  | y :: l, x => by
    simp only [List.map_cons, List.getLastD_cons]
    exact getLastD_map_place f hf l y

/-- `readMember` reads the member at its own place. -/
theorem readMember_place (st : Stepping) (t : Task) (p : Int64) : (readMember st t p).place = p := by
  unfold readMember
  dsimp only
  split <;> rfl

/-- The group's pass ends at the last member of its active group. -/
theorem passGroup_last (st : Stepping) (t : Task) :
    (((groupOf t).map (readMember st t)).getLastD default).place = (groupOf t).getLastD t.«at» := by
  obtain ⟨rest, hr⟩ := groupOf_head t
  rw [hr, List.map_cons, List.getLastD_cons, List.getLastD_cons]
  exact getLastD_map_place (readMember st t) (readMember_place st t) rest t.«at»

/-- A task put back at the index of its id moves on from its new place, the event entering it after it. -/
theorem movesOn_put {Y : Stepping} {l : List Task} {ti : Nat} {V : Task} (hY : Y.s.tasks = putTask l ti V)
    (hidx : C5Frames.DistinctTasks s → taskIndex l (l.getD ti default).id = (ti, true))
    (hid : (l.getD ti default).id = V.id)
    (hE : C5Frames.DistinctTasks s → EntersBy s e V.id (V.«at» + 1)) : MovesOn s e Y ti := by
  intro hd
  obtain ⟨h1, h2⟩ := stands_put' (hidx hd) hid
  unfold putTask at hY
  rw [hY, h2]
  exact ⟨h1, hE hd⟩

/-- The group's pass: each member's run ends, and the task moves on once past its group's last member, which the
event sends its group past (`C5Frames.GroupTarget`). -/
theorem Ok.passGroup {st : Stepping} {ti : Nat} {T : Task} {reports : List MemberReport} (h : Ok s e A st)
    (hT : T ∈ s.tasks) (hid : (st.s.tasks.getD ti default).id = T.id)
    (hlast : (reports.getLastD default).place = (groupOf T).getLastD T.«at»)
    (hg : grouped T = true) (he : e.kind = EventReport)
    (hidx : C5Frames.DistinctTasks s → taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true)) :
    Ok s e A (passGroup st ti reports) := by
  unfold Workflow.passGroup
  dsimp only
  generalize hEq : endGroupRuns st (st.s.tasks.getD ti default) reports (carriedOf reports false) 0 = E
  have hE : Ok s e A E.1 := by rw [← hEq]; exact Ok.endGroupRuns h
  have hEt : E.1.s.tasks = st.s.tasks := by rw [← hEq]; exact endGroupRuns_tasks _ _ _ _ _
  have hV : C5Frames.Linked s { st.s.tasks.getD ti default with
      groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place } :=
    C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl
  have hY : Ok s e A { { E.1 with
      s.tasks := putTask E.1.s.tasks ti { st.s.tasks.getD ti default with
        groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place } } with
      carry := groupReportsOf reports } :=
    ok_update hE (C5Frames.lines_putTask hE.lines hV)
  have hmv : MovesOn s e { { E.1 with
      s.tasks := putTask E.1.s.tasks ti { st.s.tasks.getD ti default with
        groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place } } with
      carry := groupReportsOf reports } ti :=
    movesOn_put (l := st.s.tasks) (by show putTask E.1.s.tasks ti _ = _; rw [hEt]) hidx rfl
      (fun _ => Or.inr ⟨T, hT, hid.symm, hg, Or.inl he, Or.inr (Or.inl (by simp only [hlast]))⟩)
  have hM := Ok.moveOn (c := carriedReport (carriedOf reports false)) (n := E.2.1) (w := E.2.2) hY hmv
  exact ok_update hM hM.lines

theorem memberStanding_wait {t : Task} {p : Int64} (h : memberStanding t p = true) : t.wait = "" := by
  simp only [memberStanding, Bool.and_eq_true, beq_iff_eq] at h
  exact h.1.1.2

theorem memberStanding_grouped {t : Task} {p : Int64} (h : memberStanding t p = true) : grouped t = true := by
  simp only [memberStanding, Bool.and_eq_true] at h
  exact h.1.2

/-- A member's report names its task by the index `report` reads it at. -/
theorem reportMember_found {s : State} {r : Report} {ti : Nat} {m : Int64} (hm : reportMember s r = (ti, m))
    (h0 : m ≠ 0) : taskIndex s.tasks (scopeTask s r) = (ti, true) := by
  unfold reportMember at hm
  rcases hf : taskIndex s.tasks (scopeTask s r) with ⟨i, found⟩
  simp only [hf] at hm
  cases found
  · simp only [Bool.not_false, ↓reduceIte, Prod.mk.injEq] at hm
    exact absurd hm.2.symm h0
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte] at hm
    split at hm
    · simp only [Prod.mk.injEq] at hm
      exact absurd hm.2.symm h0
    · simp only [Prod.mk.injEq] at hm
      rw [hm.1]

/-- Two lists of tasks with one `Places` read each index's id, place, line, state and wait alike. -/
theorem places_getD {a b : List Task} (h : C5Reach.Places a = C5Reach.Places b) (i : Nat) :
    (a.getD i default).id = (b.getD i default).id ∧ (a.getD i default).«at» = (b.getD i default).«at» ∧
      (a.getD i default).line = (b.getD i default).line ∧ (a.getD i default).state = (b.getD i default).state ∧
      (a.getD i default).wait = (b.getD i default).wait := by
  have h1 := congrArg (fun l => l[i]?) h
  simp only [C5Reach.Places, List.getElem?_map] at h1
  rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD]
  cases ha : a[i]? <;> cases hb : b[i]? <;> simp_all

theorem places_mem {a b : List Task} (h : C5Reach.Places a = C5Reach.Places b) {U : Task} (hU : U ∈ a) :
    ∃ u ∈ b, u.id = U.id ∧ u.«at» = U.«at» ∧ u.state = U.state ∧ u.wait = U.wait := by
  have hm : (U.id, U.«at», U.line, U.state, U.wait) ∈ C5Reach.Places b := by
    rw [← h]
    exact List.mem_map.mpr ⟨U, hU, rfl⟩
  obtain ⟨u, hu, hu'⟩ := List.mem_map.mp hm
  simp only [Prod.mk.injEq] at hu'
  exact ⟨u, hu, hu'.1, hu'.2.1, hu'.2.2.2.1, hu'.2.2.2.2⟩

/-- Each task of `l` that runs and waits for its attestation, on a plan that attests and does not linger, the event
moves on from its place. -/
def WaitsE (s : State) (e : Event) (l : List Task) : Prop :=
  s.attests = true → s.lingers = false → ∀ U ∈ l, U.state = TaskRunning → U.wait = WaitAttestation →
    EntersBy s e U.id (U.«at» + 1)

theorem settleOK_of {st : Stepping} (h : Ok s e A st)
    (hN : C5Frames.DistinctTasks s → (st.s.tasks.map (·.id)).Nodup) (hW : WaitsE s e st.s.tasks) :
    SettleOK s e st := fun hd =>
  ⟨hN hd, fun ha hl => hW (h.settings.1.symm.trans ha) (h.settings.2.symm.trans hl)⟩

/-- A task of the input waiting for its attestation is one a taken report moves on. -/
theorem waitsE_input (hT : C5Frames.TakenRead s e.report) (he : e.kind = EventReport) {U : Task} (hU : U ∈ s.tasks)
    (hr : U.state = TaskRunning) (hw : U.wait = WaitAttestation) (ha : s.attests = true) (hl : s.lingers = false) :
    EntersBy s e U.id (U.«at» + 1) :=
  Or.inl (Or.inl ⟨he, hT, Or.inr (Or.inr ⟨ha, hl, U, hU, rfl, hr, hw, rfl⟩)⟩)

/-- The tasks a member's report leaves before its group settles: the input's, but for the member's task, which waits for
nothing. -/
theorem waitsE_pre {st : Stepping} {ti : Nat} {m : Int64} {U' : Task} (hT : C5Frames.TakenRead s e.report)
    (he : e.kind = EventReport)
    (hpl : C5Reach.Places st.s.tasks = C5Reach.Places (memberStart s e.«at» ti m).s.tasks)
    (hU' : U'.wait ≠ WaitAttestation) (hv : (s.tasks.getD ti default).wait ≠ WaitAttestation) :
    WaitsE s e (putTask st.s.tasks ti U') := by
  intro ha hl U hU hr hw
  rcases List.mem_or_eq_of_mem_set hU with hU | rfl
  · obtain ⟨u, hu, hid, hat, hst, hwt⟩ := places_mem hpl hU
    rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · rw [← hid, ← hat]
      exact waitsE_input hT he hu (hst.trans hr) (hwt.trans hw) ha hl
    · exact absurd (hwt.trans hw) hv
  · exact absurd hw hU'

/-- The task `afterMemberReport` writes back: the member's task at its group's first member again, its group's record
taking the report where the take reported, and the step a failure of a member that is no reviewer returns to kept where
it is the earliest (`groupReturnTo`). -/
def memberTaskAfter (t : Task) (g : GroupTake) (first : Int64) : Task :=
  let t := { t with «at» := first }
  if g.reported then
    let t := { t with groupTaken := put t.groupTaken g.place compare }
    let step := stepAt t g.place
    if step.2 && g.failed && step.1.phase != Reviewing then
      let target := returnPlace t g.returnTo
      if t.groupReturnTo == 0 || target < t.groupReturnTo then { t with groupReturnTo := target } else t
    else t
  else t

/-- The stepping `afterMemberReport` settles: the take cleared, the member's task written back (`memberTaskAfter`). -/
def afterTake (X : Stepping) (ti : Nat) (first : Int64) : Stepping :=
  { X with
    group := none,
    s.tasks := putTask X.s.tasks ti
      (memberTaskAfter (X.s.tasks.getD ti default) (X.group.getD { place := 0 }) first) }

theorem afterTake_tasks (X : Stepping) (ti : Nat) (first : Int64) :
    (afterTake X ti first).s.tasks =
      putTask X.s.tasks ti (memberTaskAfter (X.s.tasks.getD ti default) (X.group.getD { place := 0 }) first) := rfl

theorem afterMemberReport_eq (X : Stepping) (ti : Nat) (first : Int64) :
    afterMemberReport X ti first =
      if (X.group.getD { place := 0 }).settle then
        settleAttestations (if (X.group.getD { place := 0 }).reported then
          settleGroup (forgetMember (afterTake X ti first)
            (memberTaskAfter (X.s.tasks.getD ti default) (X.group.getD { place := 0 }) first).id
            (X.group.getD { place := 0 }).place) ti
        else afterTake X ti first)
      else (if (X.group.getD { place := 0 }).reported then
          settleGroup (forgetMember (afterTake X ti first)
            (memberTaskAfter (X.s.tasks.getD ti default) (X.group.getD { place := 0 }) first).id
            (X.group.getD { place := 0 }).place) ti
        else afterTake X ti first) := by
  unfold afterMemberReport memberTaskAfter afterTake
  rfl

theorem returnPlace_congr {a b : Task} (hl : a.line = b.line) (ha : a.«at» = b.«at») (x : Int64) :
    returnPlace a x = returnPlace b x := by
  unfold returnPlace
  rw [returnTarget_congr hl ha, ha]

/-- What `afterMemberReport` writes of the member's task: all but its place, its group's record and its step to return
to, which is the task's own or a return place of the task read at its group's first member. -/
theorem memberTaskAfter_fields (t : Task) (g : GroupTake) (first : Int64) :
    (memberTaskAfter t g first).id = t.id ∧ (memberTaskAfter t g first).line = t.line ∧
    (memberTaskAfter t g first).«at» = first ∧ (memberTaskAfter t g first).state = t.state ∧
    (memberTaskAfter t g first).wait = t.wait ∧ (memberTaskAfter t g first).pullState = t.pullState ∧
    (memberTaskAfter t g first).pullMergedIntoIssueBase = t.pullMergedIntoIssueBase ∧
    ((memberTaskAfter t g first).groupReturnTo = t.groupReturnTo ∨
      (memberTaskAfter t g first).groupReturnTo = returnPlace { t with «at» := first } g.returnTo) := by
  unfold memberTaskAfter
  dsimp only
  split
  · split
    · split
      · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, Or.inr (returnPlace_congr rfl rfl _)⟩
      · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, Or.inl rfl⟩
    · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, Or.inl rfl⟩
  · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, Or.inl rfl⟩

/-- What `settleGroup` meets after a member's report: the task at `ti`, standing at its group, of the input task `T`'s
id, line, place, state and wait, which is the report's own task in the input (`Case.task`); its step to return to is
`T`'s or a return place of `T` the report's take names. -/
structure GroupAt (s : State) (e : Event) (Z : Stepping) (ti : Nat) (T : Task) : Prop where
  mem : T ∈ s.tasks
  src : Case.task s e.report = T
  lt : ti < Z.s.tasks.length
  id : (Z.s.tasks.getD ti default).id = T.id
  line : (Z.s.tasks.getD ti default).line = T.line
  at_ : (Z.s.tasks.getD ti default).«at» = T.«at»
  state : (Z.s.tasks.getD ti default).state = T.state
  wait : (Z.s.tasks.getD ti default).wait = T.wait
  grouped : grouped T = true
  waits : T.wait = ""
  he : e.kind = EventReport
  taken : C5Frames.TakenRead s e.report
  ret : (Z.s.tasks.getD ti default).groupReturnTo = T.groupReturnTo ∨
    ∃ x, (x = 0 ∨ x = e.report.returnTo) ∧ (Z.s.tasks.getD ti default).groupReturnTo = returnPlace T x
  idx : C5Frames.DistinctTasks s → taskIndex Z.s.tasks T.id = (ti, true)

/-- A settle that leaves the stepping as it was: the attestations settle on it. -/
theorem Ok.settleUnmoved {Z : Stepping} {ti : Nat} {T : Task} (h : Ok s e A Z) (hga : GroupAt s e Z ti T)
    (hW : WaitsE s e Z.s.tasks)
    (hN : C5Frames.DistinctTasks s → (Z.s.tasks.map (·.id)).Nodup) : Ok s e A (settleAttestations Z) :=
  Ok.settleAttestations h (settleOK_of h hN hW) (Or.inl ⟨hga.he, hga.taken⟩)

/-- A place of the group's stored members is one the event sends the group to (`C5Frames.GroupTarget`). -/
theorem GroupAt.enters {Z : Stepping} {ti : Nat} {T : Task} {q : Int64} (hga : GroupAt s e Z ti T)
    (hq : q ∈ wholeGroupOf T) : EntersBy s e (Z.s.tasks.getD ti default).id q :=
  Or.inr ⟨T, hga.mem, hga.id.symm, hga.grouped, Or.inl hga.he, Or.inl hq⟩

/-- A member of the group's active members is one the event sends the group to. -/
theorem GroupAt.enters_member {Z : Stepping} {ti : Nat} {T : Task} {q : Int64} (hga : GroupAt s e Z ti T)
    (hq : q ∈ groupOf T) : EntersBy s e (Z.s.tasks.getD ti default).id q :=
  hga.enters (mem_wholeGroupOf_of_mem_groupOf hq)

/-- The place past the group's last member is one the event sends the group to (a pass). -/
theorem GroupAt.enters_past {Z : Stepping} {ti : Nat} {T : Task} (hga : GroupAt s e Z ti T) :
    EntersBy s e (Z.s.tasks.getD ti default).id ((groupOf T).getLastD T.«at» + 1) :=
  Or.inr ⟨T, hga.mem, hga.id.symm, hga.grouped, Or.inl hga.he, Or.inr (Or.inl rfl)⟩

/-- The place a return of a member reaches is one the event sends the group to. -/
theorem GroupAt.enters_return {Z : Stepping} {ti : Nat} {T : Task} {p x : Int64} (hga : GroupAt s e Z ti T)
    (hp : p ∈ groupOf T) (hx : x = e.report.returnTo ∨ x = T.groupReturnTo ∨ x = 0) :
    EntersBy s e (Z.s.tasks.getD ti default).id (returnPlace (memberView T p) x) :=
  Or.inr ⟨T, hga.mem, hga.id.symm, hga.grouped, Or.inl hga.he, Or.inr (Or.inr ⟨p, hp, x, hx, rfl⟩)⟩

/-- The task's own place is a member of its group. -/
theorem GroupAt.at_mem {Z : Stepping} {ti : Nat} {T : Task} (hga : GroupAt s e Z ti T) : T.«at» ∈ groupOf T := by
  obtain ⟨rest, hr⟩ := groupOf_head T
  rw [hr]
  exact List.mem_cons_self

/-- The group's own `returnPlace` of its step to return to, or of none, is a place the event sends it to. -/
theorem GroupAt.enters_returnPlace {Z : Stepping} {ti : Nat} {T : Task} {x : Int64} (hga : GroupAt s e Z ti T)
    (hx : x = e.report.returnTo ∨ x = T.groupReturnTo ∨ x = 0) :
    EntersBy s e (Z.s.tasks.getD ti default).id (returnPlace T x) := by
  have h := hga.enters_return hga.at_mem hx
  rwa [show memberView T T.«at» = T by cases T; rfl] at h

/-- The group entered again from an earlier member (`enterGroupAgain`): the starts owed at the places it leaves are
withdrawn, no longer wanted, since the event sends the group to `place`, which is before each of them
(`at_le_of_mem_groupOf`); the task stands there and enters (`Ok.enter`). -/
theorem Ok.enterGroupAgain {Z : Stepping} {ti : Nat} {T : Task} {place : Int64} (h : Ok s e A Z)
    (hga : GroupAt s e Z ti T) (hp : place ∈ wholeGroupOf T) (hlt : place.toInt < T.«at».toInt) :
    Ok s e A (enterGroupAgain Z ti place) := by
  have hent : EntersBy s e (Z.s.tasks.getD ti default).id place := hga.enters hp
  have hM : Ok s e A (mootOwed Z
      (fun o => o.task == (Z.s.tasks.getD ti default).id &&
        (groupOf (Z.s.tasks.getD ti default)).contains o.place) Core.NoLongerWanted) := by
    refine ok_moot_left_of h (fun o ho => by simpa using ((Bool.and_eq_true _ _).mp ho).1) fun o ho _ => ?_
    obtain ⟨-, hmem⟩ := (Bool.and_eq_true _ _).mp ho
    refine ⟨place, ?_, Or.inr hent.merge⟩
    have hgroup : o.place ∈ groupOf T := by
      have hm : o.place ∈ groupOf (Z.s.tasks.getD ti default) := by simpa using hmem
      rwa [groupOf_congr (u := Z.s.tasks.getD ti default) (t := T) hga.line hga.at_] at hm
    have hle := at_toInt_le_of_mem_groupOf hgroup
    intro heq
    rw [heq] at hlt
    omega
  have hlink : C5Frames.Linked s { Z.s.tasks.getD ti default with «at» := place } :=
    C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl
  unfold Workflow.enterGroupAgain
  dsimp only
  refine Ok.enter (ok_update hM (C5Frames.lines_putTask hM.lines hlink)) hlink (fun _ => hent) fun hd => ⟨ti, ?_⟩
  refine stands_put' ?_ rfl
  simp only [mootOwed_eq]
  exact hga.idx hd ▸ hga.id ▸ hga.idx hd

/-- A predicate each pass of a fold keeps holds of its result. -/
theorem foldl_cases {α β : Type} (P : β → Prop) (f : β → α → β) (hf : ∀ b a, P b → P (f b a)) :
    ∀ (l : List α) (init : β), P init → P (l.foldl f init)
  | [], _, h => h
  | a :: l, init, h => foldl_cases P f hf l (f init a) (hf init a h)

/-- The step a group's return goes back to is none, the step the group keeps, or the fallback
(`groupReturnTarget`). -/
theorem groupReturnTarget_cases (t : Task) (fb : Int64) (reports : List MemberReport) :
    groupReturnTarget t fb reports = 0 ∨ groupReturnTarget t fb reports = t.groupReturnTo ∨
      groupReturnTarget t fb reports = fb := by
  unfold Workflow.groupReturnTarget
  refine foldl_cases (fun x => x = 0 ∨ x = t.groupReturnTo ∨ x = fb) _ ?_ reports 0 (Or.inl rfl)
  intro b a hb
  dsimp only
  split
  · exact hb
  · split
    · split
      · exact Or.inr (Or.inl rfl)
      · exact Or.inr (Or.inr rfl)
    · exact hb

-- PROBE-SORRY: the loop shape of `unreadyEarlier`, in progress; never commit with this `sorry`.
/-- The earlier member a group's settle reads (`unreadyEarlier`) is none, or a member of the stored group before the
task's place: the loop reads `wholeGroupOf t` and stops at the first place that is not before `t`'s own. -/
theorem unreadyEarlier_mem (s : State) (t : Task) (head : String) :
    unreadyEarlier s t head = 0 ∨
      (unreadyEarlier s t head ∈ wholeGroupOf t ∧ (unreadyEarlier s t head).toInt < t.«at».toInt) := by
  sorry

-- PROBE-SORRY: the group's settle, in progress; never commit with this `sorry`.
theorem Ok.settleGroupSettled {Z : Stepping} {ti : Nat} {T : Task} (h : Ok s e A Z) (hga : GroupAt s e Z ti T)
    (hW : WaitsE s e Z.s.tasks) (hN : C5Frames.DistinctTasks s → (Z.s.tasks.map (·.id)).Nodup) :
    Ok s e A (settleAttestations (settleGroup Z ti)) := by
  unfold Workflow.settleGroup
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact Ok.settleUnmoved h hga hW hN
  split
  · -- The group waits for a member: the members whose agents its report freed start (`startWaitingMembers`).
    sorry
  split
  · exact Ok.settleUnmoved h hga hW hN
  split
  · -- A member reported on another head: those members run again (`rerunMembers`).
    sorry
  split
  · -- An earlier member's row holds no pass of the group's head: the group is entered again there.
    sorry
  split
  · -- A member failed: the group returns (`returnGroup`).
    sorry
  split
  · exact Ok.settleUnmoved h hga hW hN
  · -- Every member passed: the group passes on (`passGroup`).
    sorry

/-- The group's settle after a standing member's report, which its take took: the member's task stands at its group's
first member again, and the group settles, then the attestations. -/
theorem Ok.afterMember {st : Stepping} {ti : Nat} {m : Int64} (he : e.kind = EventReport)
    (hm : reportMember s e.report = (ti, m)) (h0 : m ≠ 0) (hs : memberStanding (s.tasks.getD ti default) m = true)
    (hTR : C5Frames.TakenRead s e.report) (h : Ok s e A st) (htake : C5Reach.TakeOK e.report st.group)
    (hpl : st.s.tasks = putTask s.tasks ti (memberView (s.tasks.getD ti default) m)) :
    Ok s e A (afterMemberReport (reportOn.settleOwed st) ti (s.tasks.getD ti default).«at») := by
  obtain ⟨g, hg, hrt⟩ := htake
  have hfound := reportMember_found hm h0
  have hlt : ti < s.tasks.length := by
    have := (C5Frames.taskIndex_found (l := s.tasks) (id := scopeTask s e.report) (by rw [hfound])).1
    rwa [hfound] at this
  have hv : st.s.tasks.getD ti default = memberView (s.tasks.getD ti default) m := by
    rw [hpl]
    exact C5Frames.getD_set_self hlt
  have hw0 := memberStanding_wait hs
  have hnw : (s.tasks.getD ti default).wait ≠ WaitAttestation := by rw [hw0]; decide
  have hX : (reportOn.settleOwed st).group = some { g with settle := true } := by
    simp only [reportOn.settleOwed, hg, Option.map_some']
  obtain ⟨hUid, hUline, hUat, hUstate, hUwait, hUps, hUpm, hUret⟩ :=
    memberTaskAfter_fields (st.s.tasks.getD ti default) { g with settle := true } (s.tasks.getD ti default).«at»
  have hlink : C5Frames.Linked s
      (memberTaskAfter (st.s.tasks.getD ti default) { g with settle := true } (s.tasks.getD ti default).«at») :=
    C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) hUid hUline hUps hUpm
  have hZt : (afterTake (reportOn.settleOwed st) ti (s.tasks.getD ti default).«at»).s.tasks =
      putTask st.s.tasks ti (memberTaskAfter (st.s.tasks.getD ti default) { g with settle := true }
        (s.tasks.getD ti default).«at») := by
    rw [afterTake_tasks, hX]
    rfl
  have hZ0 : Ok s e A (afterTake (reportOn.settleOwed st) ti (s.tasks.getD ti default).«at») := by
    unfold afterTake
    rw [hX]
    exact ok_update h (C5Frames.lines_putTask h.lines hlink)
  have hUw : (memberTaskAfter (st.s.tasks.getD ti default) { g with settle := true }
      (s.tasks.getD ti default).«at»).wait ≠ WaitAttestation := by
    rw [hUwait, hv]
    exact hnw
  have hPl : C5Reach.Places st.s.tasks = C5Reach.Places (memberStart s e.«at» ti m).s.tasks := by
    rw [hpl]
    rfl
  have hW := waitsE_pre (U' := memberTaskAfter (st.s.tasks.getD ti default) { g with settle := true }
    (s.tasks.getD ti default).«at») hTR he hPl hUw hnw
  have hids : st.s.tasks.map (·.id) = s.tasks.map (·.id) := by
    rw [hpl]
    exact C5Frames.map_id_set rfl
  have hN : C5Frames.DistinctTasks s →
      ((putTask st.s.tasks ti (memberTaskAfter (st.s.tasks.getD ti default) { g with settle := true }
        (s.tasks.getD ti default).«at»)).map (·.id)).Nodup := by
    intro hd
    rw [C5Frames.map_id_set hUid.symm, hids]
    exact hd
  have hlt' : ti < st.s.tasks.length := by
    rw [hpl]
    show ti < (s.tasks.set ti _).length
    rw [List.length_set]
    exact hlt
  have hget : (putTask st.s.tasks ti (memberTaskAfter (st.s.tasks.getD ti default) { g with settle := true }
      (s.tasks.getD ti default).«at»)).getD ti default =
      memberTaskAfter (st.s.tasks.getD ti default) { g with settle := true } (s.tasks.getD ti default).«at» :=
    C5Frames.getD_set_self hlt'
  rw [afterMemberReport_eq]
  simp only [hX, Option.getD_some, ↓reduceIte]
  by_cases hr : g.reported = true
  · simp only [hr, ↓reduceIte]
    refine Ok.settleGroupSettled (T := s.tasks.getD ti default) (Ok.forgetMember hZ0) ?_
      (by rw [forgetMember_tasks, hZt]; exact hW) (by rw [forgetMember_tasks, hZt]; exact hN)
    refine ⟨List.getD_mem hlt, by simp only [Case.task, Case.index, hfound], ?_, ?_, ?_, ?_, ?_, ?_,
      memberStanding_grouped hs, hw0, he, hTR, ?_, ?_⟩
    all_goals (try rw [forgetMember_tasks, hZt])
    · show ti < (putTask st.s.tasks ti _).length
      simp only [putTask, List.length_set]
      exact hlt'
    · rw [hget, hUid, hv]
    · rw [hget, hUline, hv]
    · rw [hget, hUat]
    · rw [hget, hUstate, hv]
    · rw [hget, hUwait, hv]
    · rw [hget]
      rcases hUret with hret | hret
      · exact Or.inl (by rw [hret, hv])
      · refine Or.inr ⟨g.returnTo, by rcases hrt with h1 | h1 <;> simp [h1], ?_⟩
        rw [hret]
        exact returnPlace_congr (by rw [hv]) rfl _
    · intro hd
      rw [hget, hUid, hv]
      show taskIndex (putTask st.s.tasks ti _) (s.tasks.getD ti default).id = (ti, true)
      rw [C5Frames.taskIndex_ids (C5Frames.map_id_set (hUid.trans (congrArg Task.id hv)))]
      rw [hids]
      exact C5Frames.taskIndex_nodup hd hlt
  · simp only [hr, Bool.false_eq_true, ↓reduceIte]
    exact Ok.settleAttestations hZ0 (settleOK_of hZ0 (by rw [hZt]; exact hN) (by rw [hZt]; exact hW))
      (Or.inl ⟨he, hTR⟩)

/-- The stepping a member's report starts from is `Ok`: the input, its task read at the member's place. -/
theorem ok_memberStart {ti : Nat} {m : Int64} (he : e.kind = EventReport) :
    Ok s e s.applied (memberStart s e.«at» ti m) :=
  ok_update (ok_init e.«at» he) (C5Frames.lines_putTask (C5Frames.lines_refl s)
    (C5Frames.linked_of_fields (C5Frames.linked_getD (C5Frames.lines_refl s) ti) rfl rfl))

/-- A refusal of a member's report: once the group is cleared, the refusal's effects. -/
theorem member_refusal {ti : Nat} {m : Int64} (x : State × List Effect)
    (hX : reportOn (memberStart s e.«at» ti m) e.report = reportOn.fin (memberStart s e.«at» ti m) x)
    (hxt : x.1.tasks = (memberStart s e.«at» ti m).s.tasks) (hg : Good s e x.2) :
    Good s e (afterMemberReport (reportOn (memberStart s e.«at» ti m) e.report) ti
      (s.tasks.getD ti default).«at»).out.2 := by
  rw [hX, afterMember_fin s e.«at» ti m x hxt]
  exact hg

/-- Two steppings of one time, take and carried reports hold a refusal's output alike. -/
theorem fin_congr {X Y : Stepping} (x : State × List Effect) (ha : X.«at» = Y.«at») (hg : X.group = Y.group)
    (hc : X.carry = Y.carry) : reportOn.fin X x = reportOn.fin Y x := by
  cases X
  cases Y
  simp only at ha hg hc
  subst ha hg hc
  rfl

theorem member_good {ti : Nat} {m : Int64} (he : e.kind = EventReport) (hm : reportMember s e.report = (ti, m))
    (h0 : m ≠ 0) (hs : memberStanding (s.tasks.getD ti default) m = true) :
    Good s e (afterMemberReport (reportOn (memberStart s e.«at» ti m) e.report) ti
      (s.tasks.getD ti default).«at»).out.2 := by
  have hS := ok_memberStart (ti := ti) (m := m) he
  rcases report_cases (memberStart s e.«at» ti m).s e.report with h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · exact member_refusal _ (reportOn_invalidReturnTo_fin h) rfl (good_refuse hS)
  · exact member_refusal _ (reportOn_noRun_fin h) (servesNoRun_tasks _ _ _) (good_servesNoRun_of hS)
  · obtain ⟨w, hw⟩ := reportOn_stale_fin (t := e.«at») (g := some { place := m }) h
    exact member_refusal _ hw rfl (good_refuseSpent hS)
  · obtain ⟨code, w, hw⟩ := reportOn_noTask_fin (t := e.«at») (g := some { place := m }) h
    exact member_refusal _ hw rfl (good_refuseSpent hS)
  · obtain ⟨w, hw⟩ := reportOn_author_fin (t := e.«at») (g := some { place := m }) h
    exact member_refusal _ hw rfl (good_refuse hS)
  · obtain ⟨w, hw⟩ := reportOn_superseded_fin (t := e.«at») (g := some { place := m }) h
    exact member_refusal _ hw rfl (good_refuse hS)
  · obtain ⟨code, w, hw⟩ := reportOn_ahead_fin (t := e.«at») (g := some { place := m }) h
    exact member_refusal _ hw rfl (good_refuse hS)
  · obtain ⟨w, hw⟩ := reportOn_behind_fin (t := e.«at») (g := some { place := m }) h
    refine member_refusal _ (hw.trans (fin_congr _ ?_ ?_ ?_)) ?_
      (good_refuse (ok_ite (ok_ite (ok_resend hS rfl) (ok_owe hS (Or.inr rfl) rfl)) hS))
    all_goals (repeat' split) <;> rfl
  · rcases reportOn_later_fin (t := e.«at») (g := some { place := m }) hJ hRL with
      ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · exact member_refusal _ hw rfl (good_refuseSpent hS)
    · exact member_refusal _ hw rfl (good_refuse hS)
  · obtain ⟨st, hX, hok, htake, hpl⟩ := member_reach he hm h0 hs h
    rw [hX]
    exact (Ok.afterMember he hm h0 hs (C5Frames.takenRead_of_member hm h0 hs h) hok htake hpl).good

theorem report_good (he : e.kind = EventReport) : Good s e (report s e.«at» e.report).2 := by
  rcases C5Frames.report_branches s e.«at» e.report with h | ⟨ti, m, hm, h0, hs, h⟩ | ⟨ti, m, hm, h0, hs, h⟩
  · rw [h.2]
    exact reportOn_good he (C5Frames.readState_zero h.1) fun hl => absurd h.1 hl.1
  · rw [h]
    exact member_good he hm h0 hs
  · rw [h]
    exact late_good he hm hs

/-- A pull request event moves the task it reaches to the place after its own. -/
theorem movesOn_pull (he : e.kind = EventPullRequest) (hown : e.pullRequest.own = true)
    (hf : (taskIndex s.tasks e.pullRequest.task).2 = true) (st : Stepping) (ht : st.s.tasks = s.tasks) :
    MovesOn s e st (taskIndex s.tasks e.pullRequest.task).1 := by
  intro _
  rw [ht]
  obtain ⟨-, -, hid⟩ := C5Frames.taskIndex_found hf
  refine ⟨?_, Or.inl (Or.inr (Or.inl ⟨he, hown, hf, rfl, Or.inl rfl⟩))⟩
  rw [hid]
  exact Prod.ext rfl hf

/-- The held task at `ti` of `st` enters its place again, by the event (a merge's end of its hold): an entry of the
event. -/
def EndsHold (s : State) (e : Event) (st : Stepping) (ti : Nat) : Prop :=
  C5Frames.DistinctTasks s → taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»

theorem Ok.endHold {st : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : Ok s e A st)
    (hen : EndsHold s e st ti) : Ok s e A (endHold st ti reason w) := by
  ok_unfold [Workflow.endHold]
  repeat' ok_step2
  all_goals first
    | exact h.lines
    | exact C5Frames.linked_of_fields (C5Frames.linked_getD h.lines _) rfl rfl
    | (unfold MergeEntered
       intro hd
       obtain ⟨-, hE⟩ := hen hd
       exact Or.inl hE)
    | exact Or.inl (hen (by assumption)).2
    | (unfold StandsIn
       intro hd
       obtain ⟨hti, -⟩ := hen hd
       exact ⟨ti, stands_put' hti rfl⟩)

/-- The copy's test of a pull request that ends a hold holds only of a merged or closed one. -/
theorem settled_states {pr : PullRequest} {c : String}
    (h : (pr.state == PullRequestClosed || pr.state == PullRequestMerged && c != pr.head) = true) :
    pr.state = PullRequestMerged ∨ pr.state = PullRequestClosed := by
  simp only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at h
  rcases h with h | ⟨h, -⟩
  · exact Or.inr h
  · exact Or.inl h

/-- A merged or closed pull request's event enters the task it reaches at its own place again. -/
theorem endsHold_pull (he : e.kind = EventPullRequest) (hown : e.pullRequest.own = true)
    (hf : (taskIndex s.tasks e.pullRequest.task).2 = true)
    (hm : e.pullRequest.pullRequest.state = PullRequestMerged ∨ e.pullRequest.pullRequest.state = PullRequestClosed)
    (st : Stepping) (ht : st.s.tasks = s.tasks) :
    EndsHold s e st (taskIndex s.tasks e.pullRequest.task).1 := by
  intro _
  rw [ht]
  obtain ⟨-, -, hid⟩ := C5Frames.taskIndex_found hf
  refine ⟨?_, Or.inr (Or.inl ⟨he, hown, hf, rfl, Or.inr ⟨hm, rfl⟩⟩)⟩
  rw [hid]
  exact Prod.ext rfl hf

/-- The end of a hold as work on main (`applyOnMain`, LEGION 2026-12-18 20:12Z): a move on, then the moved task's
passed head written. -/
theorem Ok.applyOnMain {st : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} (h : Ok s e A st) (hmv : MovesOn s e st ti) : Ok s e A (applyOnMain st at' ti c n w head) := by
  have h0 : Ok s e A { st with s.movedAt := at' } := ok_update h h.lines
  have hm : Ok s e A (Workflow.moveOn { st with s.movedAt := at' } ti c n w) := Ok.moveOn h0 hmv
  unfold Workflow.applyOnMain
  exact ok_update hm
    (C5Frames.lines_putTask hm.lines (C5Frames.linked_of_fields (C5Frames.linked_getD hm.lines ti) rfl rfl))

set_option maxHeartbeats 1000000 in
theorem good_pullRequestEvent {t : Core.Time} (he : e.kind = EventPullRequest) :
    Good s e (pullRequestEvent s t e.pullRequest).2 := by
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind, id_pure, id_run]
  repeat' split
  all_goals (try dsimp only)
  all_goals first
    | (with_reducible exact good_nil)
    | (with_reducible show Good _ _ (moveOn _ _ _ _ _).effects
       exact (Ok.moveOn (ok_update (ok_initPull t he (by simp_all)) (C5Frames.lines_refl s))
        (movesOn_pull he (by simp_all) (by simp_all) _ rfl)).good)
    | (with_reducible show Good _ _ (applyOnMain _ _ _ _ _ _ _).effects
       exact (Ok.applyOnMain (ok_initPull t he (by simp_all))
        (movesOn_pull he (by simp_all) (by simp_all) _ rfl)).good)
    | (with_reducible show Good _ _ (endHold _ _ _ _).effects
       exact (Ok.endHold (ok_initPull t he (by simp_all))
        (endsHold_pull he (by simp_all) (by simp_all) (settled_states (by assumption)) _ rfl)).good)
    | (with_reducible show Good _ _ (tellPullRequestAtAnotherHead _ _ _ _).effects
       exact (Ok.tellPullRequestAtAnotherHead (ok_initPull t he (by simp_all))).good)
    | exact good_nil
    | exact (ok_initPull t he (by simp_all)).good
    -- PROBE-SORRY: the group branch (`groupEvent`, `settleGroup`), in progress; never commit with this `sorry`.
    | sorry

/-! ## The held starts' events -/

theorem ok_initAt (t : Core.Time) (he : e.kind ≠ EventPullRequest) :
    Ok s e s.applied { s, effects := [], «at» := t } :=
  ⟨rfl, rfl, rfl, good_nil, fun _ ho => Or.inl ho, C5Frames.lines_refl s, by simp [EventPull, he],
    waiters_init s [], rfl, ⟨rfl, rfl⟩⟩

theorem invalidAgentWait_congr {s1 s2 : State} (hg : s1.generation = s2.generation) (ht : s1.tasks = s2.tasks)
    (ho : s1.ownArchitect = s2.ownArchitect) (w : AgentWaiter) : invalidAgentWait s1 w = invalidAgentWait s2 w := by
  unfold invalidAgentWait claimOf
  simp only [hg, ht, ho]

/-- With distinct task ids, the held start `w` is stale by `by_` (`staleWait`) exactly where doc.go's
reading over any task with the start's id gives `by_`: a prior generation's by `RunEnd`; else no such
task, by `TaskWithdrawn`; else that task no longer waiting for an agent at the start's place, nor the start's place a
standing member of the group of joined steps the task stands at (`memberStanding`, Go's `agent_wait.go:174`), by
`EntrySuperseded`; or its step there no longer wanting the start, by `NoLongerWanted`. No reading stops a task
(`NoStop`).
With two tasks of one id the readings differ, as `staleWait` reads the first. -/
theorem staleWait_iff (s : State) (w : AgentWaiter) (by_ : Core.Withdrawal) (hd : C5Frames.DistinctTasks s) :
    (by_ ≠ "" ∧ staleWait s w = by_) ↔
      (w.generation ≠ s.generation ∧ by_ = Core.RunEnd ∨
       w.generation = s.generation ∧
        ((∀ t ∈ s.tasks, t.id ≠ w.task) ∧ by_ = Core.TaskWithdrawn ∨
         ∃ t ∈ s.tasks, t.id = w.task ∧
           (¬ (KeepsWaitAt t w.place ∨ memberStanding t w.place = true) ∧ by_ = Core.EntrySuperseded ∨
            (KeepsWaitAt t w.place ∨ memberStanding t w.place = true) ∧ ¬ WantsWait s t w ∧
              by_ = Core.NoLongerWanted))) := by
  unfold staleWait
  by_cases hg : w.generation = s.generation
  · rw [ite_eq_right (not_not_intro hg)]
    cases hf : taskWithId s w.task with
    | none =>
      have hnone : ∀ t ∈ s.tasks, t.id ≠ w.task := fun t ht hid => by
        have := List.find?_eq_none.mp hf t ht
        simp [hid] at this
      constructor
      · rintro ⟨-, rfl⟩
        exact Or.inr ⟨hg, Or.inl ⟨hnone, rfl⟩⟩
      · rintro (⟨h, -⟩ | ⟨-, ⟨-, rfl⟩ | ⟨t, ht, hid, -⟩⟩)
        · exact absurd hg h
        · exact ⟨by decide, rfl⟩
        · exact absurd hid (hnone t ht)
    | some T =>
      have hT : T ∈ s.tasks := List.mem_of_find?_eq_some hf
      have hTid : T.id = w.task := by simpa using List.find?_some hf
      dsimp only
      constructor
      · rintro ⟨hne, hb⟩
        refine Or.inr ⟨hg, Or.inr ⟨T, hT, hTid, ?_⟩⟩
        by_cases hk : KeepsWaitAt T w.place ∨ memberStanding T w.place = true
        · rw [ite_eq_right (not_not_intro hk)] at hb
          by_cases hw : WantsWait s T w
          · rw [ite_eq_right (not_not_intro hw)] at hb
            exact absurd hb.symm hne
          · rw [ite_eq_left hw] at hb
            exact Or.inr ⟨hk, hw, hb.symm⟩
        · rw [ite_eq_left hk] at hb
          exact Or.inl ⟨hk, hb.symm⟩
      · rintro (⟨h, -⟩ | ⟨-, ⟨hall, -⟩ | ⟨t, ht, hid, hc⟩⟩)
        · exact absurd hg h
        · exact absurd hTid (hall T hT)
        obtain rfl := C5Frames.eq_of_ids_nodup hd ht hT (hid.trans hTid.symm)
        rcases hc with ⟨hk, rfl⟩ | ⟨hk, hw, rfl⟩
        · exact ⟨by decide, by rw [ite_eq_left hk]⟩
        · exact ⟨by decide, by rw [ite_eq_right (not_not_intro hk), ite_eq_left hw]⟩
  · rw [ite_eq_left hg]
    constructor
    · rintro ⟨-, rfl⟩
      exact Or.inl ⟨hg, rfl⟩
    · rintro (⟨-, rfl⟩ | ⟨h, -⟩)
      · exact ⟨by decide, rfl⟩
      · exact absurd h hg

/-- A held start withdrawn by a moot that names it and the event that withdraws it. -/
theorem Ok.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Ok s e A st)
    (hc : ∃ w, NamesStart s st.effects (st.s.agentWaiters.getD i default).episode
      (agentWaitSubject st.s.issue (st.s.agentWaiters.getD i default)) w ∧ StartWithdrawn s e st.effects w by_) :
    Ok s e A (mootAgentWait st i by_) := by
  refine h.startMoots ((StartMoots.refl st (fun m => m =
    { kind := "start", subject := agentWaitSubject st.s.issue (st.s.agentWaiters.getD i default),
      episode := (st.s.agentWaiters.getD i default).episode, by_ := by_ })).mootAgentWait i by_ rfl) ?_
  intro f _ hf
  obtain ⟨w, hn, hw⟩ := hc
  have hE : ∀ g ∈ st.effects, g ∈ (Workflow.mootAgentWait st i by_).effects := by
    intro g hg
    simp only [Workflow.mootAgentWait, emit_eq, Workflow.removeAgentWait]
    exact List.mem_append_left _ hg
  unfold StartMootOK
  rw [hf]
  exact ⟨rfl, w, hn.mono hE, hw.mono hE⟩

theorem ok_startClose {st : Stepping} {f : Effect} (h : Ok s e A st) (hk : f.kind = EffectClose)
    (hc : StartCloseOK s e st.effects f) : Ok s e A (emit st f).2 := by
  have hk' : ({ f with id := st.s.lastEffect + 1 } : Effect).kind = EffectClose := hk
  refine ⟨h.issue, h.owner, h.applied, good_append h.good (paired_cons_plain ?_ ?_ trivial) ?_ ?_, ?_, h.lines,
    h.pull, h.waitersAppend _, h.generation, h.settings⟩
  · rw [hk']; decide
  · exact expects_none (by rw [hk']; decide) (by rw [hk']; decide)
  · intro g hg _
    simp only [List.mem_singleton] at hg
    subst hg
    obtain ⟨h1, h2, w, hn, ha⟩ := hc
    exact Or.inr ⟨h1, h2, w, hn.mono fun x hx => List.mem_append_left _ hx, ha⟩
  · intro g hg hm
    simp only [List.mem_singleton] at hg
    subst hg
    exact absurd (hk'.symm.trans hm) (by decide)
  · intro o ho
    exact (h.owed o ho).imp id OwedBy.mono

/-- What the reconciling pass of `agentAvailable` keeps: an `Ok` stepping that holds only the input's
held starts, with the input's tasks and own architect. -/
def ReconcileInv (s : State) (e : Event) (b : Stepping × Nat) : Prop :=
  Ok s e s.applied b.1 ∧ (∀ w ∈ b.1.s.agentWaiters, w ∈ s.agentWaiters) ∧ b.1.s.tasks = s.tasks ∧
    b.1.s.ownArchitect = s.ownArchitect

theorem id_bind {α β : Type} (x : Id α) (f : α → Id β) : x >>= f = f x := rfl

theorem invalidAgentWait_found {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    (taskIndex s.tasks w.task).2 = true := by
  unfold invalidAgentWait at h
  simp only [Id.run] at h
  cases hf : (taskIndex s.tasks w.task).2
  · simp only [hf, Bool.not_false, ↓reduceIte] at h
    split at h <;> exact absurd h (by decide)
  · rfl

/-- A wait `invalidAgentWait` keeps stands at its task's place, or is the own wait of a member of the group of joined
steps its task stands at (`memberStanding`; Go's `agent_wait.go:174`, `!memberStanding(t, w.Place) && (...)`). -/
theorem invalidAgentWait_at {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    (s.tasks.getD (taskIndex s.tasks w.task).1 default).«at» = w.place ∨
      memberStanding (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = true := by
  unfold invalidAgentWait at h
  rcases hti : taskIndex s.tasks w.task with ⟨ti, ok⟩
  simp only [Id.run, hti] at h ⊢
  split at h
  · exact absurd h (by decide)
  split at h
  · exact absurd h (by decide)
  split at h
  · exact absurd h (by decide)
  · next hc =>
    cases hm : memberStanding (s.tasks.getD ti default) w.place
    · rw [hm] at hc
      simp only [Bool.not_false, Bool.true_and, Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hc
      exact Or.inl hc.2
    · exact Or.inr hm

/-- A kept wait of no standing member stands at its task's place. -/
theorem invalidAgentWait_at_own {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "")
    (hm : memberStanding (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = false) :
    (s.tasks.getD (taskIndex s.tasks w.task).1 default).«at» = w.place := by
  rcases invalidAgentWait_at h with h1 | h1
  · exact h1
  · rw [hm] at h1
    exact absurd h1 (by decide)

/-- A member's held start starts (`startMemberWait`, Go's `group.go`): its wait ends `started` at an event that can
start it (`hst`), the wait leaves the queue, and the member's start is owed at its own place (`enterReady` from the
wait, at the member's view of its task), the event entering the task there (`hent`). -/
theorem Ok.startMemberWait {st : Stepping} {ti i : Nat} (h : Ok s e A st)
    (hep : (st.s.agentWaiters.getD i default).episode ≠ 0)
    (hst : ∀ w', SameStart w' (st.s.agentWaiters.getD i default) →
      StartsAt s e w'.episode (agentWaitSubject st.s.issue (st.s.agentWaiters.getD i default)))
    (hent : MergeEntered s e (st.s.tasks.getD ti default).id (st.s.agentWaiters.getD i default).place) :
    Ok s e A (startMemberWait st ti i) := by
  obtain ⟨w', hn, hs⟩ :=
    open_names (fun g hg => hg) hep ((h.waiters _ (waiter_mem hep)).resolve_left hep)
  have hn' : NamesStart s st.effects (st.s.agentWaiters.getD i default).episode
      (agentWaitSubject st.s.issue (st.s.agentWaiters.getD i default)) w' :=
    ⟨hn.1, hn.2.1, hn.2.2.1, by rw [h.issue]; exact hn.2.2.2⟩
  have hcl := ok_startClose (f := { (default : Effect) with
      kind := EffectClose,
      close := { kind := "start", subject := agentWaitSubject st.s.issue (st.s.agentWaiters.getD i default),
                 episode := (st.s.agentWaiters.getD i default).episode, outcome := Core.Started } })
    h rfl ⟨rfl, rfl, w', hn', hst w' hs⟩
  have h1 := Ok.removeAgentWait (i := i) hcl
  have hR := Ok.enterReady (Pending.of_ok (ok_update h1 h1.lines))
    (C5Frames.linked_of_fields (C5Frames.linked_getD h1.lines ti) rfl rfl) rfl hent
  unfold Workflow.startMemberWait
  exact ok_update hR hR.lines

/-- `holdsStart` that holds nothing keeps the id, line and place of the task at `t`'s index. -/
theorem holdsStart_task {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {r : String} {n : Notice} {ti : Nat}
    (hti : (taskIndex st.s.tasks t.id).1 = ti)
    (hat : (st.s.tasks.getD ti default).id = t.id ∧ (st.s.tasks.getD ti default).line = t.line ∧
      (st.s.tasks.getD ti default).«at» = t.«at»)
    (hf : (holdsStart st t mb c r n).1 = false) :
    ((holdsStart st t mb c r n).2.s.tasks.getD ti default).id = t.id ∧
      ((holdsStart st t mb c r n).2.s.tasks.getD ti default).line = t.line ∧
      ((holdsStart st t mb c r n).2.s.tasks.getD ti default).«at» = t.«at» := by
  unfold holdsStart at hf ⊢
  simp only [Id.run] at hf ⊢
  split
  · next h1 => simp [h1] at hf
  next h1 =>
  split
  · next h2 => simp [h1, h2] at hf
  next h2 =>
  split
  · rw [hti]
    show ((st.s.tasks.set ti _).getD ti default).id = t.id ∧ ((st.s.tasks.set ti _).getD ti default).line = t.line ∧
      ((st.s.tasks.set ti _).getD ti default).«at» = t.«at»
    by_cases hlt : ti < st.s.tasks.length
    · rw [C5Frames.getD_set_self hlt]
      exact ⟨rfl, rfl, rfl⟩
    · rw [List.set_eq_of_length_le (Nat.le_of_not_gt hlt)]
      exact hat
  · exact hat

/-- What the starting pass of `agentAvailable` keeps: an `Ok` stepping that holds only the input's held
starts. -/
def StartInv (s : State) (e : Event) (b : Stepping × Nat) : Prop :=
  Ok s e s.applied b.1 ∧ ∀ w ∈ b.1.s.agentWaiters, w ∈ s.agentWaiters

/-- `agentAvailable` moots each stale held start by its word at an agent-available fact (`hrec`), and
closes an open held start only where its event can start it (`hpt`). -/
theorem good_agentAvailable {at_ : Core.Time} {generation : Int64} {point : Option WorkPoint}
    (he : e.kind ≠ EventPullRequest)
    (hrec : point = none → generation = s.generation →
      e.kind = EventAgentAvailable ∧ e.agentGeneration = s.generation)
    (hpt : generation = s.generation → ∀ episode subject, episode ≠ 0 →
      point.any (fun p => p.episode != episode || p.subject != subject) = false → StartsAt s e episode subject) :
    Good s e (agentAvailable s at_ generation point).2 := by
  unfold agentAvailable
  split
  · exact good_nil
  · rename_i hg
    have hg' : generation = s.generation := by simpa using hg
    have hstart := hpt hg'
    have hinit : ReconcileInv s e ({ s, effects := [], «at» := at_ }, 0) := ⟨ok_initAt at_ he, fun _ h => h, rfl, rfl⟩
    simp only [Id.run_bind, id_bind, id_pure, id_run]
    split
    · next hnone =>
      have hrec' := hrec (Option.isNone_iff_eq_none.mp hnone) hg'
      split
      · refine (forIn_inv (ReconcileInv s e) hinit ?_).1.good
        intro _ _ b hb
        reconcile_pass
      · refine (forIn_inv (StartInv s e) ?_ ?_).1.good
        · refine ⟨(forIn_inv (ReconcileInv s e) hinit ?_).1, (forIn_inv (ReconcileInv s e) hinit ?_).2.1⟩
          all_goals
            intro _ _ b hb
            reconcile_pass
        · intro _ _ b hb
          -- PROBE-SORRY: the member's start (`startMemberWait`), in progress; never commit with this `sorry`.
          first | start_pass | sorry
    · split
      · exact (ok_initAt at_ he).good
      · refine (forIn_inv (StartInv s e) ⟨ok_initAt at_ he, fun _ h => h⟩ ?_).1.good
        intro _ _ b hb
        -- PROBE-SORRY: the member's start (`startMemberWait`), in progress; never commit with this `sorry`.
        first | start_pass | sorry

/-! ## The settles and the hand-off of a busy agent's start -/

/-- A predicate every pass of a loop over a range keeps holds of what the loop hands back. -/
theorem forIn_range_inv {β : Type} (P : β → Prop) {n : Nat} {init : β} {f : Nat → β → Id (ForInStep β)}
    (h0 : P init) (hf : ∀ i b, P b → P (Id.run (f i b)).value) : P (Id.run (forIn [:n] init f)) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact forIn_inv P h0 fun a _ b hb => hf a b hb

/-- The `end_step` a settle emits for a run it ends, `stopped`. -/
def runEnd (r : OpenRun) : Effect :=
  { (default : Effect) with
    kind := EffectEndStep
    step := { (default : StepRecord) with
      task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry,
      result := ResultStopped, generation := r.generation } }

/-- A settle's end of one run: each task still owed for it withdrawn as run end, then its `end_step`. -/
theorem ok_endRun {st : Stepping} {r : OpenRun} (h : Ok s e A st)
    (he : e.kind = EventSettle ∨ e.kind = EventSettleStart) (hr : r.entry > 0) :
    Ok s e A (emit (mootOwed st (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) Core.RunEnd)
      (runEnd r)).2 := by
  refine ok_of_block (m := fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) (by_ := Core.RunEnd)
    (tail := [?j]) h ?hi ?ho ?ha ?heff ?howed ?hp ?hk ?hw ?hlines
    (by simpa only [emit_eq, mootOwed_eq] using h.pull) (WaitersFrom.of_eq (by simp only [emit_eq, mootOwed_eq]))
    (by simpa only [emit_eq, mootOwed_eq] using h.generation) (by simpa only [emit_eq, mootOwed_eq] using h.settings)
  case heff =>
    simp only [emit_eq, mootOwed_eq, List.append_assoc]
    rfl
  case hi => simp only [emit_eq, mootOwed_eq, h.issue]
  case ho => simp only [emit_eq, mootOwed_eq, h.owner]
  case ha => simp only [emit_eq, mootOwed_eq, h.applied]
  case howed =>
    intro o hoo
    simp only [emit_eq, mootOwed_eq, List.mem_filter] at hoo
    exact Or.inl hoo.1
  case hp =>
    exact paired_cons_plain (show EffectEndStep ≠ EffectOpen by decide)
      (expects_none (show ¬ (EffectEndStep = EffectOweTask ∨ EffectEndStep = EffectOweEntry) by decide)
        (show EffectEndStep ≠ EffectAwaitAgent by decide)) trivial
  case hk =>
    intro f hf
    simp only [List.mem_singleton] at hf
    subst hf
    exact ⟨show EffectEndStep ≠ EffectClose by decide, show EffectEndStep ≠ EffectMoot by decide⟩
  case hw =>
    intro o _ hmo
    simp only [Bool.and_eq_true, beq_iff_eq] at hmo
    exact Or.inr (Or.inl ⟨rfl, by rw [hmo.2]; exact hr, _, List.mem_singleton_self _, rfl, rfl,
      hmo.1.1.symm, hmo.1.2.symm, hmo.2.symm, he.elim Or.inl fun h => Or.inr (Or.inl h)⟩)
  case hlines =>
    simp only [emit_eq, mootOwed_eq]
    exact h.lines

theorem ok_setOpenRuns {x : Stepping} {l : List OpenRun} (h : Ok s e A x) :
    Ok s e A { x with s.openRuns := l } :=
  ⟨h.issue, h.owner, h.applied, h.good, h.owed, h.lines, h.pull, h.waiters, h.generation, h.settings⟩

/-- A settle's run-end pass: each run it finds over ends, with the tasks still owed for it withdrawn as run
end. -/
theorem Ok.endOverRuns {st : Stepping} {starting : Option StartPlace} (h : Ok s e A st)
    (he : e.kind = EventSettle ∨ e.kind = EventSettleStart) : Ok s e A (endOverRuns st starting) := by
  have hloop : ∀ (l : List OpenRun) (b0 : Stepping × List OpenRun) f, Ok s e A b0.1 →
      (∀ r ∈ l, ∀ b : Stepping × List OpenRun, Ok s e A b.1 → Ok s e A (Id.run (f r b)).value.1) →
      Ok s e A (Id.run (forIn l b0 f)).1 :=
    fun l b0 f h0 hf => forIn_inv (fun b : Stepping × List OpenRun => Ok s e A b.1) h0 hf
  unfold Workflow.endOverRuns
  dsimp only [Id.run, pure, bind]
  split
  · refine ok_setOpenRuns (hloop _ _ _ h fun r _ b hb => ?_)
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact ok_endRun (r := r) hb he (by rename_i hc; simp only [Bool.and_eq_true, decide_eq_true_eq] at hc; exact hc.1)
    · exact ok_emit' (f := runEnd r) hb (by rfl)
  · refine hloop _ _ _ h fun r _ b hb => ?_
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact ok_endRun (r := r) hb he (by rename_i hc; simp only [Bool.and_eq_true, decide_eq_true_eq] at hc; exact hc.1)
    · exact ok_emit' (f := runEnd r) hb (by rfl)

theorem endOverRuns_tasks (st : Stepping) (starting : Option StartPlace) :
    (endOverRuns st starting).s.tasks = st.s.tasks := by
  have hloop : ∀ (l : List OpenRun) (b0 : Stepping × List OpenRun) f, b0.1.s.tasks = st.s.tasks →
      (∀ r ∈ l, ∀ b : Stepping × List OpenRun, b.1.s.tasks = st.s.tasks →
        (Id.run (f r b)).value.1.s.tasks = st.s.tasks) →
      (Id.run (forIn l b0 f)).1.s.tasks = st.s.tasks :=
    fun l b0 f h0 hf => forIn_inv (fun b : Stepping × List OpenRun => b.1.s.tasks = st.s.tasks) h0 hf
  unfold Workflow.endOverRuns
  dsimp only [Id.run, pure, bind]
  split
  · refine hloop _ _ _ rfl fun r _ b hb => ?_
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact (C5Reach.emit_tasks _ _).trans ((SettleFrame.mootOwed_tasks _ _ _).trans hb)
    · exact (C5Reach.emit_tasks _ _).trans hb
  · refine hloop _ _ _ rfl fun r _ b hb => ?_
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact (C5Reach.emit_tasks _ _).trans ((SettleFrame.mootOwed_tasks _ _ _).trans hb)
    · exact (C5Reach.emit_tasks _ _).trans hb

/-- A `SettleStart`'s effects: its run-end pass from the input state. -/
theorem good_settleStart {t : Core.Time} {p : StartPlace} (he : e.kind = EventSettleStart) :
    Good s e (settleStart s t p).2 :=
  (Ok.endOverRuns (ok_initAt t (by rw [he]; decide)) (Or.inr he)).good

/-- A loop with an early return whose every pass returns nothing or `v` returns nothing or `v`. -/
theorem forIn_none_or {α β γ : Type} (l : List α) (b0 : β) (v : γ)
    (f : α → Option γ × β → Id (ForInStep (Option γ × β)))
    (hf : ∀ a b, (Id.run (f a b)).value.1 = none ∨ (Id.run (f a b)).value.1 = some v) :
    (Id.run (forIn l ((none : Option γ), b0) f)).1 = none ∨ (Id.run (forIn l ((none : Option γ), b0) f)).1 = some v :=
  forIn_inv (fun b : Option γ × β => b.1 = none ∨ b.1 = some v) (Or.inl rfl) fun a _ b _ => hf a b

/-- An `AwaitAgent`'s effects: nothing where the start it hands over is not its task's step there or a valid held
start of it stands; else the tasks owed there withdrawn and the start held, with its `Open` (`ok_moot_waitAgent`),
entered by the event (`C5Frames.AwaitEntry`). -/
theorem good_awaitAgent {t : Core.Time} (he : e.kind = EventAwaitAgent) :
    Good s e (awaitAgent s t e.agentStart).2 := by
  have hpr : e.kind ≠ EventPullRequest := by rw [he]; decide
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  generalize hti : taskIndex s.tasks e.agentStart.task = p
  obtain ⟨ti, ok⟩ := p
  dsimp only
  split
  · exact good_nil
  rename_i hok
  have hok' : ok = true := by simpa using hok
  rw [hok'] at hti
  obtain ⟨-, hmem, hid⟩ := C5Frames.taskIndex_found (show (taskIndex s.tasks e.agentStart.task).2 = true by rw [hti])
  rw [hti] at hmem hid
  generalize hst : stepAt (s.tasks.getD ti default) e.agentStart.place = q
  obtain ⟨step, ok2⟩ := q
  dsimp only
  split
  · exact good_nil
  rename_i hg
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not] at hg
  obtain ⟨⟨⟨⟨⟨hok2, hat⟩, hrun⟩, hrole⟩, hph⟩, hcl⟩ := hg
  have key : ∀ (f : AgentWaiter → Option (State × List Effect) × Core.Time →
        Id (ForInStep (Option (State × List Effect) × Core.Time))) (r : State × List Effect),
      (∀ a b, (Id.run (f a b)).value.1 = none ∨ (Id.run (f a b)).value.1 = some (s, [])) →
      (Id.run (forIn s.agentWaiters ((none : Option (State × List Effect)), t) f)).1 = some r → r = (s, []) := by
    intro f r hf hr
    rcases forIn_none_or s.agentWaiters t (s, []) f hf with h0 | h0 <;> rw [hr] at h0 <;> cases h0 <;> rfl
  split
  · rename_i r hr
    have hrs := key _ r (fun w b => by
      dsimp only [Id.run, pure, bind]
      repeat' split
      all_goals dsimp only [ForInStep.value]
      all_goals first | exact Or.inl rfl | exact Or.inr rfl) hr
    subst hrs
    exact good_nil
  split
  · -- PROBE-SORRY: the group's hand-off (`handGroup`), in progress; never commit with this `sorry`.
    sorry
  split
  · -- The agent is free: the start is owed at once, or nothing where the core owes it already.
    split
    · exact good_nil
    · refine (Ok.enterReady (Pending.of_ok (ok_update (ok_initAt t hpr) (C5Frames.lines_refl s)))
        (C5Frames.linked_getD (C5Frames.lines_refl s) ti) ?_
        ?_).good
      · rw [hat, hst]
      · intro _
        exact Or.inr (Or.inr (Or.inr (Or.inl ⟨he, hid, hat, _, hmem, rfl, rfl, hrun,
          by rw [hat, hst]; simpa using hok2, by rw [hat, hst]; exact hrole, by rw [hat, hst]; exact hph,
          by rw [hat]; exact hcl⟩)))
  · refine (ok_moot_waitAgent (ok_initAt t hpr) (C5Frames.linked_getD (C5Frames.lines_refl s) ti)
      (fun o hmo => by simp only [Bool.and_eq_true, beq_iff_eq] at hmo; exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩)
      ?_ ?_ (keeps_forgetRunningAgent _ _)).good
    · intro _
      exact Or.inr (Or.inr (Or.inr (Or.inl ⟨he, hid, hat, _, hmem, rfl, rfl, hrun,
        by rw [hat, hst]; simpa using hok2, by rw [hat, hst]; exact hrole, by rw [hat, hst]; exact hph,
        by rw [hat]; exact hcl⟩)))
    · have h := C5Frames.role_named (C5Frames.linked_getD (C5Frames.lines_refl s) ti) (s.tasks.getD ti default).«at»
      simp only [hat, hst] at h
      rw [hat]
      exact h

/-- A loop with an early return of `v`, whose every pass from a state of nothing hands on nothing or returns `v`,
returns `v` where one of its elements `a0` always returns it. -/
theorem forIn_some {α β γ : Type} (v : γ) (f : α → Option γ × β → Id (ForInStep (Option γ × β))) (a0 : α)
    (hf : ∀ a b, (∃ b', f a (none, b) = ForInStep.yield (none, b')) ∨ (∃ b', f a (none, b) = ForInStep.done (some v, b')))
    (hfire : ∀ b, ∃ b', f a0 (none, b) = ForInStep.done (some v, b')) :
    ∀ (l : List α) (b0 : β), a0 ∈ l → (Id.run (forIn l ((none : Option γ), b0) f)).1 = some v
  | [], _, ha => absurd ha List.not_mem_nil
  | a :: l, b0, ha => by
    rw [List.forIn_cons]
    rcases List.mem_cons.mp ha with rfl | ha
    · obtain ⟨b', hb'⟩ := hfire b0
      rw [hb']
      rfl
    · rcases hf a b0 with ⟨b', hb'⟩ | ⟨b', hb'⟩
      · rw [hb']
        exact forIn_some v f a0 hf hfire l b' ha
      · rw [hb']
        rfl

/-- The effects a busy agent's wait appends: the task's earlier held starts' moots, its `await_agent` and one `Open`,
of a start, for the issue's architect, with the start bound. -/
theorem waitAgent_opens (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    ∃ l, (waitAgent q t step start since).effects = q.effects ++ l ∧
      (l.filter (·.kind == EffectOpen)).length = 1 ∧
      ∀ f ∈ l, f.kind = EffectOpen →
        f.open.kind = "start" ∧ f.open.owner = q.s.owner ∧ f.open.workLimit = Core.StartBound := by
  have hsm := startMoots_mootAgentTask q t.id Core.EntrySuperseded
  generalize hmid : mootAgentTask q t.id Core.EntrySuperseded = mid at hsm
  obtain ⟨l, hl, hlk⟩ := hsm.effects
  have hl0 : l.filter (·.kind == EffectOpen) = [] := by
    rw [List.filter_eq_nil_iff]
    intro f hf
    rw [(hlk f hf).1]
    decide
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, hmid, emit_eq]
  refine ⟨?l, ?eff, ?one, ?op⟩
  case eff =>
    rw [hl, List.append_assoc, List.append_assoc]
  case one =>
    simp [List.filter_append, EffectAwaitAgent, EffectOpen]
    intro a ha
    rw [(hlk a ha).1]
    decide
  case op =>
    intro f hf hk
    rcases List.mem_append.mp hf with hf | hf
    · exact absurd ((hlk f hf).1.symm.trans hk) (by decide)
    · simp only [List.mem_append, List.mem_singleton] at hf
      rcases hf with rfl | rfl
      · exact absurd hk (by simp [EffectAwaitAgent, EffectOpen])
      · exact ⟨rfl, hsm.owner, rfl⟩

/-- The `Open`s of an `AwaitAgent`'s hand-off of a start: one, a start's, for the issue's architect, with the start
bound. -/
theorem awaitAgent_main_opens (s : State) (at_ : Core.Time) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) (m : Owed → Bool) :
    ((waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded) t.id) t step
        start since).effects.filter (·.kind == EffectOpen)).length ≤ 1 ∧
      ∀ f ∈ (waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded) t.id) t
        step start since).effects, f.kind = EffectOpen →
        f.open.kind = "start" ∧ f.open.owner = s.owner ∧ f.open.workLimit = Core.StartBound := by
  obtain ⟨l, hl, hone, hopen⟩ := waitAgent_opens
    (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded) t.id) t step start since
  have hq := keeps_forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded) t.id
  rw [hq.owner, mootOwed_eq] at hopen
  dsimp only at hopen
  rw [hl, hq.effects, mootOwed_eq]
  dsimp only
  have hmoots : ∀ f ∈ emitted (mootOf s.issue Core.EntrySuperseded) s.lastEffect (s.owed.filter m),
      f.kind = EffectMoot := fun f hf => (mem_emitted_moot hf).1
  have h0 : (emitted (mootOf s.issue Core.EntrySuperseded) s.lastEffect (s.owed.filter m)).filter
      (·.kind == EffectOpen) = [] := by
    rw [List.filter_eq_nil_iff]
    intro f hf
    rw [hmoots f hf]
    decide
  refine ⟨?_, fun f hf hk => ?_⟩
  · rw [List.nil_append, List.filter_append, List.length_append, hone, h0]
    simp
  · rw [List.nil_append] at hf
    rcases List.mem_append.mp hf with hf | hf
    · exact absurd ((hmoots f hf).symm.trans hk) (by decide)
    · exact hopen f hf hk

/-- A `Settle`'s release of the tasks held for their children: each is held again by a hold that still holds it, or
runs again and is entered where it stands, an entry of the event (`C5Frames.ReleaseEntry`). -/
theorem Ok.releaseHeldRetro {st : Stepping} (h : Ok s e A st) (he : e.kind = EventSettle)
    (hids : C5Frames.DistinctTasks s → st.s.tasks.map (·.id) = s.tasks.map (·.id)) :
    Ok s e A (releaseHeldRetro st) := by
  let P : Stepping → Prop := fun b => Ok s e A b ∧ (C5Frames.DistinctTasks s → b.s.tasks.map (·.id) = s.tasks.map (·.id))
  unfold Workflow.releaseHeldRetro
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  refine (forIn_range_inv P ⟨h, hids⟩ fun ti b hb => ?_).1
  obtain ⟨hb, hbi⟩ := hb
  dsimp only [Id.run, pure, bind]
  split
  · exact ⟨hb, hbi⟩
  rename_i hguard
  split
  · exact ⟨hb, hbi⟩
  rename_i hheld
  generalize retroHoldOf b.s (b.s.tasks.getD ti default) = q
  obtain ⟨hold, holds⟩ := q
  dsimp only
  have hlink := C5Frames.linked_getD hb.lines ti
  have hstep : (stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at»).2 = true := by
    simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hguard
    simpa using hguard.1
  split
  · exact ⟨Ok.holdRetro hb hlink, fun hd =>
      ((SettleFrame.frame_holdRetro b ti _ hold default rfl).1.2.2.1).trans (hbi hd)⟩
  · have hlt : ti < b.s.tasks.length := by
      by_cases hn : ti < b.s.tasks.length
      · exact hn
      · have hd0 : b.s.tasks.getD ti default = default := by
          simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hn), Option.getD_none]
        rw [hd0, stepAt_nil rfl] at hstep
        exact absurd hstep (by decide)
    -- The released task: `b`'s at `ti`, running again; its id and line are the input's (`hlink`).
    have hentry : C5Frames.DistinctTasks s →
        C5Frames.EnteredByEvent s e (b.s.tasks.getD ti default).id (b.s.tasks.getD ti default).«at» := by
      intro _
      refine Or.inr (Or.inr (Or.inr (Or.inr ⟨he, Or.inr (Or.inl ?_)⟩)))
      rcases hlink with ⟨hl, -⟩ | ⟨original, ho, hi, hline, -, -⟩
      · rw [stepAt_nil hl] at hstep
        exact absurd hstep (by decide)
      refine ⟨original, ho, hi, ?_⟩
      have hs : stepAt original (b.s.tasks.getD ti default).«at» =
          stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at» := by
        simp only [stepAt, hline]
      rw [hs, hline]
      have hh : (heldBefore (b.s.tasks.getD ti default)).2 = true := by simpa using hheld
      unfold heldBefore at hh
      dsimp only at hh
      split at hh
      · rename_i hr
        exact Or.inl (beq_iff_eq.mp hr)
      · split at hh
        · rename_i _ hm
          simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at hm
          exact Or.inr hm
        · exact absurd hh (by decide)
    have hids2 : (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).map (·.id) =
        b.s.tasks.map (·.id) := C5Frames.map_id_set rfl
    have hlt' : ti < (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).length := by
      unfold putTask
      rw [List.length_set]
      exact hlt
    have hget : (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).getD ti default =
        { b.s.tasks.getD ti default with state := TaskRunning } := C5Frames.getD_set_self hlt
    have hidx : C5Frames.DistinctTasks s →
        taskIndex (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning })
          (b.s.tasks.getD ti default).id = (ti, true) := fun hd => by
      have h1 := C5Frames.taskIndex_nodup (by rw [hids2, hbi hd]; exact hd) hlt'
      rw [hget] at h1
      exact h1
    refine ⟨Ok.enter (ok_update hb (C5Frames.lines_putTask hb.lines (C5Frames.linked_of_fields hlink rfl rfl)))
      (C5Frames.linked_of_fields hlink rfl rfl) (fun hd => Or.inl (hentry hd)) (fun hd => ⟨ti, hidx hd, hget⟩),
      fun hd => ?_⟩
    have hf : (taskIndex (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning })
        (b.s.tasks.getD ti default).id).2 = true := by rw [hidx hd]
    refine ((SettleFrame.frame_enter _ _ _ _ _ _ hf (by rw [hids2, hbi hd]; exact hd)).1.2.2.1).trans ?_
    exact hids2.trans (hbi hd)

/-- A `Settle`'s joins made again: each a quiet `join`, its task's join no longer unqueued. -/
theorem Ok.joinCarried {st : Stepping} (h : Ok s e A st) : Ok s e A (joinCarried st) := by
  unfold Workflow.joinCarried
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  refine forIn_range_inv (Ok s e A) h fun ti b hb => ?_
  dsimp only [Id.run, pure, bind]
  generalize stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at» = q
  obtain ⟨step, ok⟩ := q
  dsimp only
  split
  · exact hb
  · exact ok_emit' (ok_update hb (C5Frames.lines_putTask hb.lines
      (C5Frames.linked_of_fields (C5Frames.linked_getD hb.lines ti) rfl rfl))) (by rfl)

/-- A `Settle`'s effects: the attestations settle, the runs over end, the held tasks are released, the joins
made again, and the tasks whose own head's read lacks an input return (`doc.go`, "A Settle at time t"). -/
theorem good_settle {t : Core.Time} (he : e.kind = EventSettle) : Good s e (settle s t).2 := by
  have h0 : Ok s e s.applied { s, effects := [], «at» := t } := ok_initAt t (by rw [he]; decide)
  have h1 := Ok.settleAttestations h0 (fun hd => ⟨hd, fun ha hl T hT hs hw =>
    Or.inl (Or.inr (Or.inr (Or.inr (Or.inr ⟨he, Or.inl ⟨ha, hl, T, hT, rfl, hs, hw, rfl⟩⟩))))⟩) (Or.inr he)
  have h2 := Ok.endOverRuns (starting := none) h1 (Or.inl he)
  have h3 := Ok.releaseHeldRetro h2 he fun hd => by
    rw [endOverRuns_tasks]
    exact (SettleFrame.settled_settle { s, effects := [], «at» := t } hd).2.2.1
  exact (Ok.returnLacking (Ok.joinCarried h3) he).good

/-! ### A run's end, on the pass -/

/-- An effect of the run-end pass: a step moot by run end, or a `stopped` `end_step`. -/
def RunEndEffect (f : Effect) : Prop :=
  f.kind = EffectMoot ∧ f.moot.kind = ObligationStep ∧ f.moot.by_ = Core.RunEnd ∨
    f.kind = EffectEndStep ∧ f.step.result = ResultStopped

/-- `o` is owed for the run the `end_step` `g` names: its task, role and entry. -/
def OwedForRun (o : Owed) (g : Effect) : Prop :=
  o.task = g.step.task ∧ o.role = g.step.role ∧ o.entry = g.step.entry

/-- The `end_step` `g` names the run a start at `q` runs again at its own entry: of `q`'s task, place, role and entry,
that entry not 0. This is the decided case alone: the engine's `startAgainAt`, a relaunch on another role profile,
which LEGION accepted at 2026-12-17T02:45Z (INFRA-3570 S2). The task owed for that run is the new run's, so the run
end keeps it. -/
def RerunAt (q : StartPlace) (g : Effect) : Prop :=
  q.entry ≠ 0 ∧ g.step.task = q.task ∧ g.step.place = q.place ∧ g.step.role = q.role ∧ g.step.entry = q.entry

instance (q : StartPlace) (g : Effect) : Decidable (RerunAt q g) := by unfold RerunAt; infer_instance

/-- `RerunAt` of the start of a settle before a start; nothing for a `Settle` (`none`). -/
def Rerun (p : Option StartPlace) (g : Effect) : Prop := ∃ q, p = some q ∧ RerunAt q g

/-- What the run-end pass of a start at `p` (`none` for a `Settle`) has done so far from `st0`: appended only run-end
effects `m`, owed nothing new, and left no owed task of a run whose `end_step` (entry above 0) it emitted, but for the
run the start runs again at its own entry (`Rerun`). -/
def RunEndSoFar (p : Option StartPlace) (st0 b : Stepping) : Prop :=
  ∃ m, b.effects = st0.effects ++ m ∧ (∀ f ∈ m, RunEndEffect f) ∧ (∀ o ∈ b.s.owed, o ∈ st0.s.owed) ∧
    ∀ g ∈ m, g.kind = EffectEndStep → 0 < g.step.entry → ¬ Rerun p g → ∀ o ∈ b.s.owed, ¬ OwedForRun o g

theorem RunEndSoFar.refl (p : Option StartPlace) (st0 : Stepping) : RunEndSoFar p st0 st0 :=
  ⟨[], by simp, by simp, fun _ h => h, by simp⟩

theorem RunEndSoFar.endRun {p : Option StartPlace} {st0 b : Stepping} {r : OpenRun} (h : RunEndSoFar p st0 b) :
    RunEndSoFar p st0 (emit (mootOwed b (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry)
      Core.RunEnd) (runEnd r)).2 := by
  obtain ⟨m, he, hm, ho, hc⟩ := h
  refine ⟨m ++ (emitted (mootOf b.s.issue Core.RunEnd) b.s.lastEffect
      (b.s.owed.filter fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) ++
      [{ runEnd r with id := (mootOwed b (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry)
        Core.RunEnd).s.lastEffect + 1 }]), ?_, ?_, ?_, ?_⟩
  · rw [emit_eq]
    dsimp only
    rw [mootOwed_eq]
    dsimp only
    rw [he, List.append_assoc, List.append_assoc]
  · intro f hf
    rcases List.mem_append.mp hf with hf | hf
    · exact hm f hf
    rcases List.mem_append.mp hf with hf | hf
    · obtain ⟨hk, hby⟩ := mem_emitted_moot hf
      obtain ⟨o, -, hfo⟩ := mem_emitted hf
      exact Or.inl ⟨hk, by rw [hfo]; rfl, hby⟩
    · simp only [List.mem_singleton] at hf
      subst hf
      exact Or.inr ⟨rfl, rfl⟩
  · intro o hoo
    simp only [emit_eq, mootOwed_eq, List.mem_filter] at hoo
    exact ho o hoo.1
  · intro g hg hk hpos hnr o hoo
    simp only [emit_eq, mootOwed_eq, List.mem_filter] at hoo
    rcases List.mem_append.mp hg with hg | hg
    · exact hc g hg hk hpos hnr o hoo.1
    rcases List.mem_append.mp hg with hg | hg
    · exact absurd ((mem_emitted_moot hg).1.symm.trans hk) (by decide)
    · simp only [List.mem_singleton] at hg
      subst hg
      rintro ⟨h1, h2, h3⟩
      simp [runEnd, h1, h2, h3] at hoo

theorem RunEndSoFar.endRunNoEntry {p : Option StartPlace} {st0 b : Stepping} {r : OpenRun} (h : RunEndSoFar p st0 b)
    (hr : ¬ r.entry > 0) : RunEndSoFar p st0 (emit b (runEnd r)).2 := by
  obtain ⟨m, he, hm, ho, hc⟩ := h
  refine ⟨m ++ [{ runEnd r with id := b.s.lastEffect + 1 }], ?_, ?_, ho, ?_⟩
  · rw [emit_eq]
    dsimp only
    rw [he, List.append_assoc]
  · intro f hf
    rcases List.mem_append.mp hf with hf | hf
    · exact hm f hf
    · simp only [List.mem_singleton] at hf
      subst hf
      exact Or.inr ⟨rfl, rfl⟩
  · intro g hg hk hpos hnr o hoo
    rcases List.mem_append.mp hg with hg | hg
    · exact hc g hg hk hpos hnr o hoo
    · simp only [List.mem_singleton] at hg
      subst hg
      exact absurd hpos hr

/-- The end of the run a start at `p` runs again at its own entry: its `end_step` alone, every owed task kept. -/
theorem RunEndSoFar.restart {p : Option StartPlace} {st0 b : Stepping} {r : OpenRun} (h : RunEndSoFar p st0 b)
    (hr : restartsEntry p r = true) : RunEndSoFar p st0 (emit b (runEnd r)).2 := by
  obtain ⟨m, he, hm, ho, hc⟩ := h
  refine ⟨m ++ [{ runEnd r with id := b.s.lastEffect + 1 }], ?_, ?_, ho, ?_⟩
  · rw [emit_eq]
    dsimp only
    rw [he, List.append_assoc]
  · intro f hf
    rcases List.mem_append.mp hf with hf | hf
    · exact hm f hf
    · simp only [List.mem_singleton] at hf
      subst hf
      exact Or.inr ⟨rfl, rfl⟩
  · intro g hg hk hpos hnr o hoo
    rcases List.mem_append.mp hg with hg | hg
    · exact hc g hg hk hpos hnr o hoo
    · simp only [List.mem_singleton] at hg
      subst hg
      cases p with
      | none => simp [restartsEntry] at hr
      | some q =>
        simp only [restartsEntry, Option.any_some, Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at hr
        obtain ⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h5⟩ := hr
        exact absurd ⟨q, rfl, h1, h2, h3, h4, h5⟩ hnr

/-- C5 at a run's end, on the pass (`doc.go`, "A Settle at time t", its second pass, and "A SettleStart at time
t"): the run-end pass appends only step moots by run end and `stopped` `end_step`s, owes nothing new, and after it no
owed task is owed for a run it ended (its task, role and an entry above 0), but for the run a start runs again at its
own entry, whose owed task the new run carries (`Rerun`). By the input rule, that task, role and entry name the run
alone (`C5Frames.RunEntryNamesRun`). -/
theorem endOverRuns_pass (st : Stepping) (p : Option StartPlace) : RunEndSoFar p st (endOverRuns st p) := by
  have hloop : ∀ (l : List OpenRun) (b0 : Stepping × List OpenRun) f, RunEndSoFar p st b0.1 →
      (∀ r ∈ l, ∀ b : Stepping × List OpenRun, RunEndSoFar p st b.1 → RunEndSoFar p st (Id.run (f r b)).value.1) →
      RunEndSoFar p st (Id.run (forIn l b0 f)).1 :=
    fun l b0 f h0 hf => forIn_inv (fun b : Stepping × List OpenRun => RunEndSoFar p st b.1) h0 hf
  unfold Workflow.endOverRuns
  dsimp only [Id.run, pure, bind]
  split
  · refine hloop _ _ _ (RunEndSoFar.refl p st) fun r _ b hb => ?_
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact hb.endRun (r := r)
    · rename_i hc
      by_cases hp : r.entry > 0
      · exact hb.restart (by simpa [hp] using hc)
      · exact hb.endRunNoEntry (r := r) hp
  · refine hloop _ _ _ (RunEndSoFar.refl p st) fun r _ b hb => ?_
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact hb.endRun (r := r)
    · rename_i hc
      by_cases hp : r.entry > 0
      · exact hb.restart (by simpa [hp] using hc)
      · exact hb.endRunNoEntry (r := r) hp

/-- The effects of every step of the copy: each `Open` right after its trigger, each `Close` at its
outcome, each `Moot` at its withdrawal. -/
theorem step_good (s : State) (e : Event) : Good s e (step s e).2 := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact report_good (beq_iff_eq.mp h1)
  · by_cases h2 : (e.kind == EventDelivered) = true
    · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte, closeOwed_eq, List.nil_append]
      refine ⟨?_, ?_, ?_⟩
      · exact paired_closes
      · intro f hf _
        obtain ⟨o, ho, hfo⟩ := mem_emitted hf
        obtain ⟨hol, hm⟩ := List.mem_filter.mp ho
        have hfc : f.close = (closeOf s.issue Core.Delivered o).close := by rw [hfo]
        exact Or.inl ⟨o, hol, by rw [hfc]; rfl, Or.inl ⟨by rw [hfc]; rfl, beq_iff_eq.mp h2, beq_iff_eq.mp hm⟩⟩
      · intro f hf hk
        exact absurd ((mem_emitted_close hf).symm.trans hk) (by decide)
    · by_cases h3 : (e.kind == EventPullRequest) = true
      · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
        exact good_pullRequestEvent (beq_iff_eq.mp h3)
      · have hp : e.kind ≠ EventPullRequest := fun h => h3 (beq_iff_eq.mpr h)
        by_cases h4 : (e.kind == EventAgentAvailable) = true
        · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
          exact good_agentAvailable hp (fun _ hg => ⟨beq_iff_eq.mp h4, hg⟩)
            fun hg _ _ _ _ => Or.inl ⟨beq_iff_eq.mp h4, hg⟩
        by_cases h7 : (e.kind == EventAwaitAgent) = true
        · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
          exact good_awaitAgent (beq_iff_eq.mp h7)
        by_cases h8 : (e.kind == EventSettle) = true
        · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
          exact good_settle (beq_iff_eq.mp h8)
        by_cases h9 : (e.kind == EventSettleStart) = true
        · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
          exact good_settleStart (beq_iff_eq.mp h9)
        by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
        · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
          simp only [Bool.and_eq_true, beq_iff_eq] at h6
          refine good_agentAvailable hp (fun hn => absurd hn (by simp)) fun _ _ _ _ hpt => ?_
          simp only [Option.any_some, Bool.or_eq_false_iff, bne_eq_false_iff_eq] at hpt
          exact Or.inr (Or.inl ⟨h6.1, h6.2, hpt.1, hpt.2⟩)
        · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
          exact good_nil

/-! ## Keys -/

theorem appliedOf_cons (a : Applied) (l : List Applied) (k : String) :
    appliedOf (a :: l) k = if (a.key == k) = true then (a, true) else appliedOf l k := by
  unfold appliedOf
  simp only [List.forIn_cons]
  split <;> rfl

theorem appliedOf_absent : ∀ {l : List Applied} {k : String}, (appliedOf l k).2 = false → ∀ a ∈ l, a.key ≠ k
  | [], _, _, a, ha, _ => by simp at ha
  | b :: l, k, h, a, ha, hk => by
    rw [appliedOf_cons] at h
    split at h
    · simp at h
    · rename_i hb
      rcases List.mem_cons.mp ha with rfl | ha
      · exact hb (beq_iff_eq.mpr hk)
      · exact appliedOf_absent h a ha hk

theorem appliedOf_append_absent : ∀ (l1 l2 : List Applied) (k : String), (∀ a ∈ l1, a.key ≠ k) →
    appliedOf (l1 ++ l2) k = appliedOf l2 k
  | [], _, _, _ => rfl
  | b :: l1, l2, k, h => by
    have hb : (b.key == k) = false := beq_eq_false_iff_ne.mpr (h b List.mem_cons_self)
    rw [List.cons_append, appliedOf_cons, hb]
    exact appliedOf_append_absent l1 l2 k fun a ha => h a (List.mem_cons_of_mem _ ha)

theorem appliedOf_putApplied {l : List Applied} {k b : String} (h : (appliedOf l k).2 = false) :
    appliedOf (putApplied l { key := k, report := b }) k = ({ key := k, report := b }, true) := by
  have habs := appliedOf_absent h
  have hf := binarySearchFunc_found (x := l) (v := ({ key := k, report := b } : Applied))
    (cmp := fun x y => compare x.key y.key)
  unfold putApplied put
  rcases hb : binarySearchFunc l ({ key := k, report := b } : Applied) (fun x y : Applied => compare x.key y.key) with
    ⟨i, found⟩
  rw [hb] at hf
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte]
    rw [appliedOf_append_absent _ _ _ fun a ha => habs a (List.mem_of_mem_take ha), appliedOf_cons]
    simp
  · exfalso
    obtain ⟨hi, heq⟩ := hf rfl
    have hkey := Std.LawfulEqOrd.eq_of_compare heq
    have hmem : l.getD i default ∈ l := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi]
      exact List.getElem_mem hi
    exact habs _ hmem hkey

theorem putApplied_ne {l : List Applied} {k b : String} (h : (appliedOf l k).2 = false) :
    putApplied l { key := k, report := b } ≠ l := by
  intro he
  have h1 := appliedOf_putApplied (b := b) h
  rw [he] at h1
  have h2 := congrArg Prod.snd h1
  simp only at h2
  exact Bool.false_ne_true (h.symm.trans h2)

/-! ## Owed tasks -/

theorem owes_eq_any (claim : String) (run : Run) : ∀ l : List Owed,
    owes l claim run = l.any (fun o => o.claim == claim && o.task == run.task && o.place == run.place &&
      o.entry == run.entry)
  | [] => rfl
  | o :: l => by
    unfold owes
    simp only [List.forIn_cons, List.any_cons]
    split
    · rename_i h
      simp only [h, Bool.true_or]
      rfl
    · rename_i h
      simp only [Bool.not_eq_true] at h
      simp only [h, Bool.false_or]
      exact owes_eq_any claim run l

/-! ## The statements -/

/-- C5 (a) over a step function. Its last clause: a report the step takes from a state whose `applied` lacks its key
spends the key, with its body; the runner's `Spent` reads that (`workflowcore.go:206-210`), so the same report again
is answered `Repeat` with no step (`corerun/apply.go:198-206`). The clause "an applied retry emits nothing" is gone
with rule 1, the rule that answered it: no step meets a key `applied` holds (`Workflow.report`'s docstring). -/
def OpenOnce (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event),
    let effs := (stepFn s e).2
    (∀ (i : Nat) (hi : i < effs.length) (o : Core.Open), expects s effs[i] = some o →
      ∃ g, effs[i + 1]? = some g ∧ g.kind = EffectOpen ∧ g.open = o) ∧
    (∀ (i : Nat) (hi : i < effs.length), effs[i].kind = EffectOpen →
      ∃ (j : Nat) (hj : j < effs.length) (o : Core.Open), j + 1 = i ∧ expects s effs[j] = some o ∧
        effs[i].open = o) ∧
    (e.kind = EventReport → C5Frames.TakenRead s e.report →
      (appliedOf s.applied e.report.key).2 = false →
      (appliedOf (stepFn s e).1.applied e.report.key).2 = true ∧
        (appliedOf (stepFn s e).1.applied e.report.key).1.report = e.report.body)

def ResendOpensNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), let effs := (stepFn s e).2
    ∀ (i : Nat) (hi : i < effs.length),
      (effs[i].kind = EffectOweTask ∨ effs[i].kind = EffectOweEntry) → effs[i].owe.resent = true →
      (hnext : i + 1 < effs.length) → effs[i + 1].kind ≠ EffectOpen

/-- C5 (b) over a step function. A start's `Close` names a start open in the input or held earlier in
the step. -/
def CloseOnlyAtOutcome (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), ∀ f ∈ (stepFn s e).2, f.kind = EffectClose → CloseOK s e (stepFn s e).2 f

/-- The events at which a rule of the copy withdraws an obligation (doc.go, "Rules of Step"); a delivery and any other
work point withdraw nothing. -/
def Withdrawing (e : Event) : Prop :=
  e.kind = EventReport ∨ e.kind = EventPullRequest ∨ e.kind = EventAgentAvailable ∨
    e.kind = EventWorkPoint ∧ e.point.kind = "start" ∨ e.kind = EventAwaitAgent ∨ e.kind = EventSettle ∨
    e.kind = EventSettleStart

/--
C5 (c) over a step function. A `Moot` occurs only at a `Withdrawing` event, never at a delivery or the work point of
a delivery or notice.
-/
def MootOnlyAtWithdrawal (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), ∀ f ∈ (stepFn s e).2, f.kind = EffectMoot →
    Withdrawing e ∧ MootOK s e (stepFn s e).2 f

/--
C5 (d) over a step function. A work point of any kind but a held start's (a step's delivery) changes nothing
and emits nothing. The work point of a held start closes nothing but that start, `started`.
-/
def WorkPointClosesNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventWorkPoint →
    (e.point.kind ≠ "start" → stepFn s e = (s, [])) ∧
    ∀ f ∈ (stepFn s e).2, f.kind = EffectClose →
      f.close.kind = "start" ∧ f.close.episode = e.point.episode ∧ f.close.subject = e.point.subject ∧
        f.close.outcome = Core.Started

/-- C5 (a) for a report the step refuses without spending its key: sent again, it opens nothing. The key is one
`applied` lacks before the step, as on every state the runner steps (`Workflow.report`'s docstring: the loader leaves
`applied` empty, and a spent key is answered `Repeat` before any step); the reports whose key `applied` held were rule
1's, which is gone. -/
def RefusedAgainOpensNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventReport → (appliedOf s.applied e.report.key).2 = false →
    (stepFn s e).1.applied = s.applied → ∀ f ∈ (stepFn (stepFn s e).1 e).2, f.kind ≠ EffectOpen

/-- C5 for a settle before a start (`doc.go`, "A SettleStart at time t"): it emits only the run-end pass's effects,
step moots by run end and `stopped` `end_step`s; it owes, opens and closes nothing. -/
def SettleStartOnlyEnds (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventSettleStart → ∀ f ∈ (stepFn s e).2, RunEndEffect f

/-- C5 at a run's end for a settle before a start: no task stays owed for a run it ended (`end_step`, entry above
0), by its task, role and entry, but for the run the start runs again at its own entry (`RerunAt`: the engine's
`startAgainAt`, a relaunch on another role profile, the rule LEGION accepted at 2026-12-17T02:45Z, INFRA-3570 S2),
whose owed task the new run carries. That case is pinned by `SettleStartKeepsRerunOwed` (`SettleRerun.lean`): the
owed task is kept and every other effect of the settle is today's. The two together say what a settle before a start
does in every case; the statement before this rule held the start's owed task withdrawn, the lost start. -/
def SettleStartLeavesNothingOwed (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventSettleStart →
    ∀ g ∈ (stepFn s e).2, g.kind = EffectEndStep → 0 < g.step.entry → ¬ RerunAt e.starting g →
      ∀ o ∈ (stepFn s e).1.owed, ¬ OwedForRun o g

/-- The starts an `AwaitAgent` holds or owes name one place each: no two of the step's `await_agent` or `owe_task`
effects are of one task and place (CHECK's ruling of 2026-12-20 17:04Z, form (ii)). Each `Open` of the step is the
obligation one of those effects opens (`OpenOnce`'s pairing), and the subject it names is
`<issue>/<task>/<place>/<role>/agent-wait` (`agentWaitSubject`) or the run's step subject (`subjectOf`), both built
from the task and the place, so distinct places give distinct subjects by that format; no proof here rests on the
distinctness of strings. -/
def OpensDistinctStarts (effs : List Effect) : Prop :=
  (effs.filter (fun f => f.kind == EffectAwaitAgent || f.kind == EffectOweTask)).Pairwise
    (fun a b => (a.owe.task, a.owe.place) ≠ (b.owe.task, b.owe.place))

/-- C5 at an `AwaitAgent` (`doc.go`, "await_agent": "the core opens a bounded start obligation"; S2's rule, where a
free agent's start is owed at once instead of waiting): the starts it holds or owes name one place each
(`OpensDistinctStarts`: a group's hand-off holds the start of each busy member), and each obligation it opens is for
the issue's owner — the start obligation of a wait it opens, with the start bound, or the step obligation of a start
it owes, with the deliver bound. A task that stands in no group keeps the old reading, at most one `Open`
(`await_agent_opens_at_most_one_ungrouped`). -/
def AwaitAgentOpensOneStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    OpensDistinctStarts (stepFn s e).2 ∧
    ∀ f ∈ (stepFn s e).2, f.kind = EffectOpen →
      f.open.owner = s.owner ∧
        ((f.open.kind = "start" ∧ f.open.workLimit = Core.StartBound) ∨
          (f.open.kind = ObligationStep ∧ f.open.workLimit = Core.DeliverBound))

/-- C5 for a start found busy again (`doc.go`, "AwaitAgent at time t": "Where AgentWaiters holds a core-owned wait
(Episode above 0) of that task, place and Generation that is still valid, nothing changes: a start found busy again
opens no second wait, and its one start obligation stays open"): where such a held start stands, an `AwaitAgent`
changes nothing and emits nothing. -/
def AwaitAgentHeldChangesNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    (∃ w ∈ s.agentWaiters, w.episode ≠ 0 ∧ w.generation = s.generation ∧ w.task = e.agentStart.task ∧
      w.place = e.agentStart.place ∧ staleWait s w = "") → stepFn s e = (s, [])

/-! ## The proofs -/

theorem step_settleStart_eq {s : State} {e : Event} (he : e.kind = EventSettleStart) :
    step s e = settleStart s e.«at» e.starting := by
  simp [step, he, EventSettleStart, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable,
    EventAwaitAgent, EventSettle]

theorem step_awaitAgent_eq {s : State} {e : Event} (he : e.kind = EventAwaitAgent) :
    step s e = awaitAgent s e.«at» e.agentStart := by
  simp [step, he, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent]

-- PROBE-SORRY: the group's hand-off, which needs the places of `groupOf` distinct; never commit with this `sorry`.
theorem await_agent_opens_distinct {s : State} {e : Event} (he : e.kind = EventAwaitAgent) :
    OpensDistinctStarts (step s e).2 := by
  sorry

/-- The `Open`s an `AwaitAgent` emits for a task that stands in no group: at most one. A free agent's start opens its
step obligation through the entry (`Rows.opens_enterReady`), a busy one the start obligation of its wait
(`awaitAgent_main_opens`), and a hand-off the guard refuses opens none. -/
theorem await_agent_opens_at_most_one_ungrouped {s : State} {e : Event} (he : e.kind = EventAwaitAgent)
    (hg : grouped (s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default) = false) :
    ((step s e).2.filter (·.kind == EffectOpen)).length ≤ 1 := by
  rw [step_awaitAgent_eq he]
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  generalize hti : taskIndex s.tasks e.agentStart.task = p
  obtain ⟨ti, ok⟩ := p
  dsimp only
  split
  · simp
  generalize stepAt (s.tasks.getD ti default) e.agentStart.place = q
  obtain ⟨step', ok2⟩ := q
  dsimp only
  split
  · simp
  have key : ∀ (f : AgentWaiter → Option (State × List Effect) × Core.Time →
        Id (ForInStep (Option (State × List Effect) × Core.Time))) (r : State × List Effect),
      (∀ a b, (Id.run (f a b)).value.1 = none ∨ (Id.run (f a b)).value.1 = some (s, [])) →
      (Id.run (forIn s.agentWaiters ((none : Option (State × List Effect)), e.«at») f)).1 = some r → r = (s, []) := by
    intro f r hf hr
    rcases forIn_none_or s.agentWaiters e.«at» (s, []) f hf with h0 | h0 <;> rw [hr] at h0 <;> cases h0 <;> rfl
  split
  · rename_i r hr
    have hrs := key _ r (fun w b => by
      dsimp only [Id.run, pure, bind]
      repeat' split
      all_goals dsimp only [ForInStep.value]
      all_goals first | exact Or.inl rfl | exact Or.inr rfl) hr
    subst hrs
    simp
  split
  · next hgr =>
    exact absurd (by rw [← hti] at hgr; exact hgr) (by rw [hg]; exact Bool.false_ne_true)
  split
  · split
    · simp
    · have h := Rows.opens_enterReady { { s, effects := [], «at» := e.«at» } with carry := e.agentStart.groupReports }
        (s.tasks.getD ti default) step' e.agentStart.claim e.agentStart.movedBack e.agentStart.report
        e.agentStart.reason default true e.agentStart.failed
      simp only [Rows.opens, Rows.count] at h
      rw [← List.countP_eq_length_filter]
      simpa using h
  · exact (awaitAgent_main_opens s e.«at» _ step' e.agentStart _ _).1

/-- C5 for a start found busy again: nothing changes. -/
theorem await_agent_held_changes_nothing : AwaitAgentHeldChangesNothing step := by
  intro s e he ⟨w, hw, hep, hgen, htask, hplace, hst⟩
  rw [step_awaitAgent_eq he]
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  generalize hti : taskIndex s.tasks e.agentStart.task = p
  obtain ⟨ti, ok⟩ := p
  dsimp only
  split
  · rfl
  rename_i hok
  have hok' : ok = true := by simpa using hok
  rw [hok'] at hti
  obtain ⟨-, -, hid⟩ := C5Frames.taskIndex_found (show (taskIndex s.tasks e.agentStart.task).2 = true by rw [hti])
  rw [hti] at hid
  dsimp only at hid
  generalize stepAt (s.tasks.getD ti default) e.agentStart.place = q
  obtain ⟨step, ok2⟩ := q
  dsimp only
  split
  · rfl
  rename_i hg
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not] at hg
  obtain ⟨⟨⟨⟨⟨-, hat⟩, -⟩, -⟩, -⟩, -⟩ := hg
  have hinv : invalidAgentWait s w = "" := by rw [← staleWait_eq]; exact hst
  have key : ∀ (f : AgentWaiter → Option (State × List Effect) × Core.Time →
        Id (ForInStep (Option (State × List Effect) × Core.Time))),
      (∀ a b, (∃ b', f a (none, b) = ForInStep.yield (none, b')) ∨
        (∃ b', f a (none, b) = ForInStep.done (some (s, []), b'))) →
      (∀ b, ∃ b', f w (none, b) = ForInStep.done (some (s, []), b')) →
      (forIn (m := Id) s.agentWaiters ((none : Option (State × List Effect)), e.«at») f).1 = some (s, []) :=
    fun f hf hfire => forIn_some (s, []) f w hf hfire s.agentWaiters e.«at» hw
  rw [key _ ?hf ?hfire]
  case hf =>
    intro a b
    dsimp only
    split
    · exact Or.inl ⟨_, rfl⟩
    split
    · exact Or.inr ⟨_, rfl⟩
    split
    · exact Or.inl ⟨_, rfl⟩
    · exact Or.inl ⟨_, rfl⟩
  case hfire =>
    intro b
    refine ⟨b, ?_⟩
    have h1 : (w.generation != s.generation || w.task != (s.tasks.getD ti default).id ||
        w.place != (s.tasks.getD ti default).«at») = false := by
      rw [hgen, htask, hplace, ← hid, ← hat]
      simp
    have h2 : (w.episode != 0 && invalidAgentWait s w == "") = true := by
      simp [hep, hinv]
    simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]

/-- C5 for a settle before a start: only run-end effects. -/
theorem settle_start_only_ends : SettleStartOnlyEnds step := by
  intro s e he f hf
  rw [step_settleStart_eq he] at hf
  obtain ⟨m, hm, hmr, -, -⟩ := endOverRuns_pass { s, effects := [], «at» := e.«at» } (some e.starting)
  simp only [settleStart] at hf
  rw [hm, List.nil_append] at hf
  exact hmr f hf

/-- C5 at a run's end for a settle before a start: nothing stays owed for a run it ended. -/
theorem settle_start_leaves_nothing_owed : SettleStartLeavesNothingOwed step := by
  intro s e he g hg hk hpos hnr o ho
  rw [step_settleStart_eq he] at hg ho
  obtain ⟨m, hm, -, -, hc⟩ := endOverRuns_pass { s, effects := [], «at» := e.«at» } (some e.starting)
  simp only [settleStart] at hg ho
  rw [hm, List.nil_append] at hg
  exact hc g hg hk hpos (fun ⟨q, hq, hr⟩ => hnr (Option.some.inj hq ▸ hr)) o ho

theorem step_report_eq {s : State} {e : Event} (he : e.kind = EventReport) : step s e = report s e.«at» e.report := by
  simp only [step, he, beq_self_eq_true, ↓reduceIte]

theorem member_applied {s : State} {e : Event} {ti : Nat} {m : Int64} (he : e.kind = EventReport)
    (hm : reportMember s e.report = (ti, m)) (h0 : m ≠ 0) (hs : memberStanding (s.tasks.getD ti default) m = true)
    (hT : Taken (memberStart s e.«at» ti m).s e.report) :
    (afterMemberReport (reportOn (memberStart s e.«at» ti m) e.report) ti (s.tasks.getD ti default).«at»).out.1.applied =
      putApplied s.applied { key := e.report.key, report := e.report.body } := by
  obtain ⟨st, hX, hok, htake, hpl⟩ := member_reach he hm h0 hs hT
  rw [hX]
  exact (Ok.afterMember he hm h0 hs (C5Frames.takenRead_of_member hm h0 hs hT) hok htake hpl).applied

/-- A report taken as `report` reads it (`C5Frames.TakenRead`) spends its key with its body. -/
theorem taken_applied {s : State} {e : Event} (hT : C5Frames.TakenRead s e.report) (he : e.kind = EventReport) :
    (report s e.«at» e.report).1.applied = putApplied s.applied { key := e.report.key, report := e.report.body } := by
  rcases C5Frames.report_branches s e.«at» e.report with h | ⟨ti, m, hm, h0, hs, h⟩ | ⟨ti, m, hm, h0, hs, h⟩
  · have hz := C5Frames.readState_zero h.1
    have hT0 : Taken s e.report := by have := hT.1; rwa [hz] at this
    obtain ⟨st, hout, hok⟩ := takenOn_ok hT0 hz hT.2 he
    rw [h.2, hout]
    exact hok.applied
  · rw [h]
    exact member_applied he hm h0 hs (by have := hT.1; rwa [C5Frames.readState_member hm h0 hs] at this)
  · have hz := C5Frames.readState_late hm hs
    have hT0 : Taken s e.report := by have := hT.1; rwa [hz] at this
    have hl : C5Frames.LateRead s e.report := hT.2 ⟨by rw [hm]; exact h0, by rw [hm]; exact hs⟩
    have hc : (decide (e.report.returnTo < 0) || e.report.serving == 0 || e.report.serving != s.generation ||
        e.report.generation != s.generation) = true := by
      unfold C5Frames.LateRead at hl
      simp only [Bool.or_eq_true, decide_eq_true_eq, beq_iff_eq, bne_iff_ne, ne_eq]
      rcases hl with h1 | h2 | h3 | h4
      · exact Or.inl (Or.inl (Or.inl h1))
      · exact Or.inl (Or.inl (Or.inr h2))
      · exact Or.inl (Or.inr h3)
      · exact Or.inr h4
    obtain ⟨st, hout, hok⟩ := takenOn_ok hT0 hz hT.2 he
    rw [h]
    unfold lateMember
    simp only [hc, ↓reduceIte]
    rw [hout]
    exact hok.applied

/--
C5 (a): each non-resent `owe_task` or `owe_entry` effect is followed at once by one `Open` of kind `step` of the
owed run's subject, episode the owe's id, owner the issue's architect, work limit `DeliverBound`; the
`stop` of a task stops is followed at once by one `Open` of kind `notice` of `<issue>/<task>`, episode
the stop's id, `NoticeBound`; every `Open` is so preceded; and a report the step takes spends its key with its body.
-/
theorem open_once : OpenOnce step := by
  intro s e
  have hg := step_good s e
  refine ⟨paired_next s _ hg.1, paired_prev s _ hg.1, fun hk hT hA => ?_⟩
  rw [step_report_eq hk]
  have ha := taken_applied hT hk
  have hap := appliedOf_putApplied (b := e.report.body) hA
  exact ⟨by rw [ha, hap], by rw [ha, hap]⟩

/-- C5 at an `AwaitAgent`: at most one `Open`, the wait's start obligation or the owed start's step obligation. -/
theorem await_agent_opens_one_start : AwaitAgentOpensOneStart step := by
  intro s e he
  refine ⟨await_agent_opens_distinct he, fun f hf hk => ?_⟩
  obtain ⟨i, hi, hie⟩ := List.getElem_of_mem hf
  obtain ⟨-, h2, -⟩ := open_once s e
  obtain ⟨j, hj, o, -, hexp, hfo⟩ := h2 i hi (by rw [hie]; exact hk)
  rw [hie] at hfo
  unfold expects at hexp
  split at hexp
  · obtain rfl := Option.some.inj hexp.symm
    exact ⟨by rw [hfo], Or.inr ⟨by rw [hfo], by rw [hfo]⟩⟩
  · split at hexp
    · obtain rfl := Option.some.inj hexp.symm
      exact ⟨by rw [hfo], Or.inl ⟨by rw [hfo], by rw [hfo]⟩⟩
    · exact absurd hexp (by simp)

theorem resend_opens_nothing : ResendOpensNothing step := by
  intro s e
  dsimp only
  intro i hi hk hr hnext
  apply paired_none_next (step_good s e).1 i hi ?_ hnext
  have ha : (step s e).2[i].kind ≠ EffectAwaitAgent := by
    rcases hk with hk | hk <;> rw [hk] <;> decide
  simp [expects, hr, ha]

/--
C5 (b): a `Close` is emitted only for an owed task in `s.owed`, with outcome `delivered` only on a
delivered event naming its effect, and `advanced` only on a taken report of that task's run.
-/
theorem close_only_at_outcome : CloseOnlyAtOutcome step := fun s e => (step_good s e).2.1

/-- The workflow core moots a step obligation or a held start, never a notice. -/
theorem workflow_moot_kind (s : State) (e : Event) (f : Effect)
    (hf : f ∈ (step s e).2) (hk : f.kind = EffectMoot) : f.moot.kind = ObligationStep ∨ f.moot.kind = "start" :=
  ((step_good s e).2.2 f hf hk).kind

/-- A step obligation is mooted as entry superseded or run end, or, no longer wanted, only where the event moves the
owed task off its place (`LeaveCause`, LEGION's decision of 2026-12-19 04:37:14Z); a held start by a withdrawal word. -/
theorem workflow_moot_reason (s : State) (e : Event) (f : Effect)
    (hf : f ∈ (step s e).2) (hk : f.kind = EffectMoot) :
    (f.moot.kind = ObligationStep → f.moot.by_ = Core.EntrySuperseded ∨ f.moot.by_ = Core.RunEnd ∨
      f.moot.by_ = Core.NoLongerWanted ∧ ∃ o, (o ∈ s.owed ∨ OwedBy (step s e).2 o) ∧
        f.moot.subject = subjectOf s.issue o.task o.place o.role o.entry ∧ f.moot.episode = o.effect ∧
        LeaveCause s e o) ∧
      (f.moot.kind = "start" → StartWithdrawalWord f.moot.by_) := by
  rcases (step_good s e).2.2 f hf hk with ⟨o, ho, hm, h⟩ | ⟨hs, _, _, hw⟩
  · refine ⟨fun _ => ?_, fun hs => ?_⟩
    · rcases h with h | h | h
      · exact Or.inl h.1
      · exact Or.inr (Or.inl h.1)
      · exact Or.inr (Or.inr ⟨h.1, o, ho, by rw [hm], by rw [hm], h.2⟩)
    · have hstep : f.moot.kind = ObligationStep := by rw [hm]
      rw [hstep] at hs
      exact absurd hs (by decide)
  · refine ⟨fun hp => ?_, fun _ => hw.word⟩
    rw [hs] at hp
    exact absurd hp (by decide)

theorem step_rest {s : State} {e : Event} (h1 : e.kind ≠ EventReport) (h2 : e.kind ≠ EventDelivered)
    (h3 : e.kind ≠ EventPullRequest) (h4 : e.kind ≠ EventAgentAvailable)
    (h7 : e.kind ≠ EventAwaitAgent) (h8 : e.kind ≠ EventSettle) (h9 : e.kind ≠ EventSettleStart)
    (h6 : ¬ (e.kind = EventWorkPoint ∧ e.point.kind = "start")) : step s e = (s, []) := by
  have h6' : (e.kind == EventWorkPoint && e.point.kind == "start") = false := by
    rw [Bool.eq_false_iff]
    intro h
    simp only [Bool.and_eq_true, beq_iff_eq] at h
    exact h6 h
  simp only [step, beq_eq_false_iff_ne.mpr h1, beq_eq_false_iff_ne.mpr h2, beq_eq_false_iff_ne.mpr h3,
    beq_eq_false_iff_ne.mpr h4, beq_eq_false_iff_ne.mpr h7, beq_eq_false_iff_ne.mpr h8,
    beq_eq_false_iff_ne.mpr h9, h6', Bool.false_eq_true, ↓reduceIte]

/--
C5 (c): a `Moot` comes only at a `Withdrawing` event. A step obligation's moot names a task owed
before the step or in it, by `entry superseded` where the step owes that task's place and role again or holds its
start, asks it to rejoin, takes its merge, or enters a merge place after the pull request merged into its issue
base; or by `run end` where a settle ends its run. A held start's
moot names a start open in the input or held earlier in the step, withdrawn by its event: an agent-available fact
that finds it stale, or a new entry of its task.
-/
theorem moot_only_at_withdrawal : MootOnlyAtWithdrawal step := by
  intro s e f hf hk
  refine ⟨?_, (step_good s e).2.2 f hf hk⟩
  by_cases h1 : e.kind = EventReport
  · exact Or.inl h1
  by_cases h2 : e.kind = EventDelivered
  · exfalso
    simp only [step, beq_eq_false_iff_ne.mpr h1, h2, beq_self_eq_true, Bool.false_eq_true, ↓reduceIte, closeOwed_eq,
      List.nil_append] at hf
    exact absurd ((mem_emitted_close hf).symm.trans hk) (by decide)
  by_cases h3 : e.kind = EventPullRequest
  · exact Or.inr (Or.inl h3)
  by_cases h4 : e.kind = EventAgentAvailable
  · exact Or.inr (Or.inr (Or.inl h4))
  by_cases h6 : e.kind = EventWorkPoint ∧ e.point.kind = "start"
  · exact Or.inr (Or.inr (Or.inr (Or.inl h6)))
  by_cases h7 : e.kind = EventAwaitAgent
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h7))))
  by_cases h8 : e.kind = EventSettle
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h8)))))
  by_cases h9 : e.kind = EventSettleStart
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr h9)))))
  · exfalso
    rw [step_rest h1 h2 h3 h4 h7 h8 h9 h6] at hf
    exact List.not_mem_nil hf

/--
C5 (d): the work point of a step's delivery or of a notice changes nothing and emits nothing; the work
point of a held start closes only that start, `started`.
-/
theorem work_point_closes_nothing : WorkPointClosesNothing step := by
  intro s e hk
  refine ⟨fun hs => step_rest (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide)
    (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide)
    fun h => hs h.2, fun f hf hc => ?_⟩
  rcases (step_good s e).2.1 f hf hc with ⟨_, _, _, ⟨_, he, _⟩ | ⟨_, he, _⟩⟩ | ⟨hs, ho, w, hn, hat⟩
  · exact absurd (hk.symm.trans he) (by decide)
  · exact absurd (hk.symm.trans he) (by decide)
  · rcases hat with ⟨he, _⟩ | ⟨_, _, hep, hsub⟩ | ⟨he, _⟩
    · exact absurd (hk.symm.trans he) (by decide)
    · exact ⟨hs, hn.2.2.1.trans hep.symm, hsub.symm, ho⟩
    · rcases he with he | he <;> exact absurd (hk.symm.trans he) (by decide)

/-! ### A report refused unspent, sent again -/

theorem noOpen_refuse {s : State} {t : Core.Time} {status : Int64} {code w : String} :
    ∀ f ∈ (refuse { s, effects := [], «at» := t } status code w).2, f.kind ≠ EffectOpen := by
  intro f hf
  simp only [refuse, emit, List.nil_append, List.mem_singleton] at hf
  rw [hf]
  exact (show EffectRefuse ≠ EffectOpen by decide)


theorem noOpen_refuse_resend {s : State} {t : Core.Time} {o : Owe} {status : Int64} {code w : String} :
    ∀ f ∈ (refuse (emit { s, effects := [], «at» := t }
      { (default : Effect) with kind := EffectOweEntry, owe := o }).2 status code w).2, f.kind ≠ EffectOpen := by
  intro f hf
  simp only [refuse, emit, List.nil_append, List.mem_append, List.mem_singleton] at hf
  rcases hf with rfl | rfl <;> simp [EffectOweEntry, EffectRefuse, EffectOpen]
theorem noOpen_refuseSpent {st : Stepping} {r : Report} {code w : String} (h : ∀ f ∈ st.effects, f.kind ≠ EffectOpen) :
    ∀ f ∈ (refuseSpent st r code w).2, f.kind ≠ EffectOpen := by
  intro f hf
  simp only [refuseSpent, refuse, spend, emit, List.mem_append, List.mem_singleton] at hf
  rcases hf with hf | hf
  · exact h f hf
  · rw [hf]
    exact (show EffectRefuse ≠ EffectOpen by decide)

theorem noOpen_refShape {s : State} {t : Core.Time} {r : Report} {out : State × List Effect} (h : RefShape s t r out) :
    ∀ f ∈ out.2, f.kind ≠ EffectOpen := by
  rcases h with ⟨code, w, rfl⟩ | ⟨status, code, w, rfl⟩
  · exact noOpen_refuseSpent (by simp)
  · exact noOpen_refuse

/-- Rule 3's answer to a report that serves no run: a refusal, unspent, whichever its code. -/
theorem servesNoRun_shape {s : State} {t : Core.Time} {T : Task} {r : Report} :
    ∃ code w, servesNoRun { s, effects := [], «at» := t } T r = refuse { s, effects := [], «at» := t } 409 code w := by
  unfold servesNoRun
  simp only [Id.run_pure, Id.run_bind, id_pure, id_run]
  split
  · exact ⟨_, _, rfl⟩
  · split
    · exact ⟨_, _, rfl⟩
    · exact ⟨_, _, rfl⟩

theorem spent_ne {s : State} {r : Report} {code w : String} (hA : (appliedOf s.applied r.key).2 = false) {t : Core.Time} :
    (refuseSpent { s, effects := [], «at» := t } r code w).1.applied ≠ s.applied :=
  putApplied_ne (b := r.body) hA

/-- `s'` is `s` but for its effect counter and its owed tasks, which no rule that refuses a report reads: a
refusal's output state, whose predicates the proof below reads through these lemmas rather than by unfolding
the refusal against `s`. -/
def SameBut (s s' : State) : Prop := s' = { s with lastEffect := s'.lastEffect, owed := s'.owed }

theorem NoRun.same {s s' : State} {r : Report} (hs : SameBut s s') (h : NoRun s r) : NoRun s' r := by
  rw [hs]; exact h

theorem AnotherAuthor.same {s s' : State} {r : Report} (hs : SameBut s s') (h : AnotherAuthor s r) :
    AnotherAuthor s' r := by
  rw [hs]; exact h

/-- `s'` is `s` but for its effect counter: a refusal that owes nothing. Rule 7a and `runsAt` read the owed tasks
(LEGION 2026-12-19, #10082 design row 3), so the cases from rule 7a on carry across such a refusal; 8c's owe of the
current entry keeps them too (`StaleEntryBehind.owe`). -/
def SameOwed (s s' : State) : Prop := s' = { s with lastEffect := s'.lastEffect }

theorem StaleEntryAhead.same {s s' : State} {r : Report} (hs : SameOwed s s') (h : StaleEntryAhead s r) :
    StaleEntryAhead s' r := by
  rw [hs]; exact h

theorem StaleEntryBehind.same {s s' : State} {r : Report} (hs : SameOwed s s') (h : StaleEntryBehind s r) :
    StaleEntryBehind s' r := by
  rw [hs]; exact h

theorem Judged.same {s s' : State} {r : Report} (hs : SameOwed s s') (h : Judged s r) : Judged s' r := by
  rw [hs]; exact h

theorem RefusedLater.same {s s' : State} {r : Report} (hs : SameOwed s s') (h : RefusedLater s r) :
    RefusedLater s' r := by
  rw [hs]; exact h

/-- A run `entryRun` reads, or none. -/
theorem entryRun_mem_or (runs : List Run) (T : String) (P : Int64) (R : String) :
    entryRun runs T P R = (default, false) ∨ (entryRun runs T P R).1 ∈ runs := by
  rw [EntryZeroRuns.entryRun_top]
  rcases h : CaseRules.topOf (EntryZeroRuns.atStep T P R) (fun a b => decide (a.entry > b.entry)) runs with _ | v
  · exact Or.inl rfl
  · exact Or.inr (EntryZeroRuns.topOf_spec h).1

/-- No run of a task, place and role is above the one `entryRun` reads there. -/
theorem entryRun_ge {runs : List Run} {T : String} {P : Int64} {R : String} {q : Run} (hq : q ∈ runs)
    (ht : q.task = T) (hp : q.place = P) (hr : q.role = R) : q.entry ≤ (entryRun runs T P R).1.entry := by
  rw [EntryZeroRuns.entryRun_top]
  have hqa : EntryZeroRuns.atStep T P R q = true := by simp [ht, hp, hr]
  have hsome := EntryZeroRuns.topOf_isSome (q := EntryZeroRuns.atStep T P R) CaseRules.weak_entry runs
  rw [List.any_eq_true.2 ⟨q, hq, hqa⟩] at hsome
  obtain ⟨v, hv⟩ := Option.isSome_iff_exists.1 hsome
  obtain ⟨-, -, hvtop⟩ := EntryZeroRuns.topOf_spec hv
  have h := hvtop q hq hqa
  rw [hv]
  simp only [decide_eq_false_iff_not, gt_iff_lt, Int64.not_lt] at h
  exact h

/-- The run a report is read against is a run of the state, or no run (place 0). -/
theorem caseEntry_mem (s : State) (r : Report) : (Case.entry s r).place = 0 ∨ Case.entry s r ∈ s.runs := by
  simp only [Case.entry, Case.entryOf]
  split
  · rw [CaseRules.roleEntryRun_rule]
    rcases h : CaseRules.latestOfRole s.runs r.role with _ | v
    · exact Or.inl rfl
    · exact Or.inr (List.mem_of_find?_eq_some (by unfold CaseRules.latestOfRole at h; exact h))
  · rcases entryRun_mem_or s.runs (Case.task s r).id (Case.place s r) r.role with h | h
    · left; simp only [Case.entryAt, h]; try rfl
    · exact Or.inr h

/-- 8c's owe of the current entry (`staleOwe`): an owed task of the run the report is read against. -/
def EntryOwed (s : State) (r : Report) (x : Owed) : Prop :=
  x.task = (Case.entry s r).task ∧ x.place = (Case.entry s r).place ∧ x.role = (Case.entry s r).role ∧
    x.entry = (Case.entry s r).entry

/-- An owe of the current entry adds no start above it: rule 7a reads the same. -/
theorem supersedes_owe {s : State} {r : Report} {L : Core.EffectID} {x : Owed} (hx : EntryOwed s r x) :
    Supersedes { s with owed := s.owed ++ [x], lastEffect := L } r ↔ Supersedes s r := by
  unfold Supersedes
  rw [supersedingEntry_gt_iff, supersedingEntry_gt_iff]
  constructor
  · rintro ⟨o, ho, h1, h2, h3, h4⟩
    rcases List.mem_append.1 ho with ho | ho
    · exact ⟨o, ho, h1, h2, h3, h4⟩
    · rw [List.mem_singleton.1 ho] at h4
      have h5 : (Case.entry s r).entry < (Case.entry s r).entry := by rw [hx.2.2.2] at h4; exact h4
      simp [Int64.lt_iff_toInt_lt] at h5
  · rintro ⟨o, ho, h1, h2, h3, h4⟩
    exact ⟨o, List.mem_append_left _ ho, h1, h2, h3, h4⟩

/-- An owe of the current entry adds no start above any task's run: `runsAt` reads the same. -/
theorem runsAt_owe {s : State} {r : Report} {L : Core.EffectID} {x : Owed} (hx : EntryOwed s r x) (p : Phase)
    (R : String) : runsAt { s with owed := s.owed ++ [x], lastEffect := L } p R = runsAt s p R := by
  rw [CaseRules.runsAt_rule, CaseRules.runsAt_rule]
  congr 1
  apply propext
  unfold CaseRules.RunsAt CaseRules.RunsItsStep
  constructor
  · rintro ⟨u, hu, h1, h2, hw, hall⟩
    exact ⟨u, hu, h1, h2, hw, fun o ho => hall o (List.mem_append_left _ ho)⟩
  · rintro ⟨u, hu, h1, h2, hw, hall⟩
    refine ⟨u, hu, h1, h2, hw, fun o ho ht hp hr => ?_⟩
    rcases List.mem_append.1 ho with ho | ho
    · exact hall o ho ht hp hr
    · rw [List.mem_singleton.1 ho] at ht hp hr ⊢
      rcases caseEntry_mem s r with h0 | hm
      · exfalso
        have hu0 : u.«at» = 0 := hp.symm.trans (hx.2.1.trans h0)
        rw [hu0] at h2
        simp [CaseRules.stepOf] at h2
      · have hk1 : (Case.entry s r).task = u.id := hx.1.symm.trans ht
        have hk2 : (Case.entry s r).place = u.«at» := hx.2.1.symm.trans hp
        have hk3 : (Case.entry s r).role = R := hx.2.2.1.symm.trans hr
        rw [hx.2.2.2, show (CaseRules.runThere s.runs u.id u.«at» R).getD default =
          (entryRun s.runs u.id u.«at» R).1 by rw [CaseRules.entryRun_rule]]
        exact entryRun_ge hm hk1 hk2 hk3

/-- 8c's owe of the current entry keeps a stale report behind it: sent again, it is that case again. -/
theorem StaleEntryBehind.owe {s : State} {r : Report} {L : Core.EffectID} {x : Owed} (hx : EntryOwed s r x)
    (h : StaleEntryBehind s r) : StaleEntryBehind { s with owed := s.owed ++ [x], lastEffect := L } r := by
  obtain ⟨⟨⟨hT, hw, hsup⟩, h1, h2, h3⟩, hra, h4, h5⟩ := h
  refine ⟨⟨⟨hT, hw, fun h' => hsup ((supersedes_owe hx).1 h')⟩, h1, h2, h3⟩, ?_, h4, h5⟩
  rw [runsAt_owe hx]
  exact hra

theorem Case.entry_same {s s' : State} {r : Report} (hs : SameBut s s') : Case.entry s' r = Case.entry s r := by
  rw [hs]; rfl

theorem owes_entry_same {s s' : State} {r : Report} {c : String} (hs : SameBut s s')
    (h : owes s'.owed c (Case.entry s r) = true) : owes s'.owed c (Case.entry s' r) = true := by
  rw [Case.entry_same hs]; exact h

theorem runsFreeAt_same {s s' : State} {r : Report} (hs : SameBut s s') :
    runsFreeAt s'.tasks (Case.entry s' r).task (Case.entry s' r).place =
      runsFreeAt s.tasks (Case.entry s r).task (Case.entry s r).place := by
  rw [Case.entry_same hs, hs]

/-- Two states of one task list and one run list read one member of a report: `reportMember` reads the tasks the
report scopes to (`scopeTask`), their state, their group and the role's place. -/
theorem reportMember_same {s s' : State} {r : Report} (ht : s'.tasks = s.tasks) (hr : s'.runs = s.runs) :
    reportMember s' r = reportMember s r := by
  unfold reportMember scopeTask
  simp only [ht, hr]

/-- C5 (a) for a report refused without spending its key: the same report sent again opens nothing. A report of no
member of a group, and a late member's that `lateMember` reads as `reportOn` does, take the serial path
(`report_noMember`, `lateMember_reportOn`); a late member's the step counts nowhere tells once and changes nothing,
so the second report tells again and opens nothing; a standing member's is read at the member's place, where a taken
report spends its key (`member_applied`), which this statement's input excludes, and a refused one leaves the input's
state (`afterMember_fin`). -/
-- PROBE-SORRY: the three branches of `report`, in progress; never commit with this `sorry`. The serial proof below
-- is restated over `reportOn` (the no-member branch reads `report_noMember`), the late branch over
-- `lateMember_reportOn` and `lateMember_tell`, and the standing member's over `afterMember_fin` and
-- `member_applied`.
theorem refused_again_opens_nothing : RefusedAgainOpensNothing step := by
  sorry
/- PROBE-SORRY: the serial proof, to be restored under `report_by_member`'s no-member branch.
  intro s e he hA hap
  rw [step_report_eq he] at hap ⊢
  rw [step_report_eq he]
  generalize e.«at» = t at hap ⊢
  generalize e.report = r at hA hap ⊢
  rcases report_cases s r with h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h, report_invalidReturnTo h]
    exact noOpen_refuse
  · rw [report_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]
    have h' : NoRun (refuse { s, effects := [], «at» := t } 409 code w).1 r := NoRun.same rfl h
    rw [report_noRun h']
    obtain ⟨code', w', h2⟩ := servesNoRun_shape (s := (refuse { s, effects := [], «at» := t } 409 code w).1) (t := t)
      (T := ((refuse { s, effects := [], «at» := t } 409 code w).1.tasks.getD
        (taskIndex (refuse { s, effects := [], «at» := t } 409 code w).1.tasks r.task).1 default)) (r := r)
    rw [h2]; exact noOpen_refuse
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw] at hap
    exact absurd hap (spent_ne hA)
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw] at hap
    exact absurd hap (spent_ne hA)
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    obtain ⟨w', hw'⟩ := report_author (t := t) (s := (refuse { s, effects := [], «at» := t } 409
      "HANDOFF_NOT_THE_STEPS_WORKER" w).1) (AnotherAuthor.same rfl h)
    rw [hw']
    exact noOpen_refuse
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]
    have h' : RunSuperseded (refuse { s, effects := [], «at» := t } 409 "HANDOFF_RUN_SUPERSEDED" w).1 r := h
    obtain ⟨w', hw'⟩ := report_superseded (t := t) h'
    rw [hw']
    exact noOpen_refuse
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    obtain ⟨code', w', hw'⟩ := report_ahead (t := t) (s := (refuse { s, effects := [], «at» := t } 409 code w).1)
      (StaleEntryAhead.same rfl h)
    rw [hw']
    exact noOpen_refuse
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    by_cases hf : runsFreeAt s.tasks (Case.entry s r).task (Case.entry s r).place = true
    · simp only [hf, ↓reduceIte]
      cases ho : owes s.owed r.claim (Case.entry s r)
      · simp only [Bool.false_eq_true, ↓reduceIte]
        obtain ⟨L, hst⟩ : ∃ L, (refuse (owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)) 409
            "HANDOFF_STALE_ENTRY" w).1 = { s with
              owed := s.owed ++ [⟨s.lastEffect + 1, r.claim, (Case.entry s r).task, (Case.entry s r).place,
                (Case.entry s r).role, (Case.entry s r).entry⟩],
              lastEffect := L } := ⟨_, rfl⟩
        have h' : StaleEntryBehind (refuse (owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)) 409
            "HANDOFF_STALE_ENTRY" w).1 r := by
          rw [hst]
          exact StaleEntryBehind.owe ⟨rfl, rfl, rfl, rfl⟩ h
        obtain ⟨w', hw'⟩ := report_behind (t := t) h'
        have hsame : SameBut s (refuse (owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)) 409
            "HANDOFF_STALE_ENTRY" w).1 := rfl
        rw [hw', runsFreeAt_same hsame, hf]
        have ho' : owes (refuse (owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)) 409
            "HANDOFF_STALE_ENTRY" w).1.owed r.claim (Case.entry s r) = true := by
          simp only [refuse, emit, owe, owes_eq_any, List.any_append, List.any_cons, List.any_nil, staleOwe,
            beq_self_eq_true, Bool.and_self, Bool.or_true, Bool.or_false]
        have ho'' : owes (refuse (owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)) 409
            "HANDOFF_STALE_ENTRY" w).1.owed r.claim
            (Case.entry (refuse (owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)) 409
              "HANDOFF_STALE_ENTRY" w).1 r) = true := owes_entry_same rfl ho'
        rw [ho'']
        simp only [↓reduceIte]
        exact noOpen_refuse_resend
      · simp only [↓reduceIte]
        have h' : StaleEntryBehind (refuse (emit { s, effects := [], «at» := t }
            { (default : Effect) with kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
            409 "HANDOFF_STALE_ENTRY" w).1 r := StaleEntryBehind.same rfl h
        obtain ⟨w', hw'⟩ := report_behind (t := t) h'
        have hsame : SameBut s (refuse (emit { s, effects := [], «at» := t }
            { (default : Effect) with kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
            409 "HANDOFF_STALE_ENTRY" w).1 := rfl
        rw [hw', runsFreeAt_same hsame, hf]
        have ho'' : owes (refuse (emit { s, effects := [], «at» := t }
            { (default : Effect) with kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
            409 "HANDOFF_STALE_ENTRY" w).1.owed r.claim
            (Case.entry (refuse (emit { s, effects := [], «at» := t }
              { (default : Effect) with kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
              409 "HANDOFF_STALE_ENTRY" w).1 r) = true := owes_entry_same rfl ho
        rw [ho'']
        simp only [↓reduceIte]
        exact noOpen_refuse_resend
    · have hf' : runsFreeAt s.tasks (Case.entry s r).task (Case.entry s r).place = false := Bool.eq_false_iff.mpr hf
      simp only [hf', Bool.false_eq_true, ↓reduceIte]
      have h' : StaleEntryBehind (refuse { s, effects := [], «at» := t } 409 "HANDOFF_STALE_ENTRY" w).1 r :=
        StaleEntryBehind.same rfl h
      obtain ⟨w', hw'⟩ := report_behind (t := t) h'
      have hsame : SameBut s (refuse { s, effects := [], «at» := t } 409 "HANDOFF_STALE_ENTRY" w).1 := rfl
      rw [hw', runsFreeAt_same hsame, hf']
      simp only [Bool.false_eq_true, ↓reduceIte]
      exact noOpen_refuse
  · have hS := report_later (t := t) hJ hRL
    rcases hS with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw] at hap
      exact absurd hap (spent_ne hA)
    · rw [hw]
      exact noOpen_refShape (report_later (t := t)
        (s := (refuse { s, effects := [], «at» := t } status code w).1) (Judged.same rfl hJ) (RefusedLater.same rfl hRL))
  · obtain ⟨st, hout, hok⟩ := taken_ok (e := NewReport t r) h rfl
    have ha : (report s t r).1.applied = putApplied s.applied { key := r.key, report := r.body } := by
      rw [show report s t r = _ from hout]
      exact hok.applied
    rw [ha] at hap
    exact absurd hap (putApplied_ne hA)
-/

/-! ## Coverage: each statement's cases occur -/

namespace C5Witness

def line : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t" },
    { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v" } ]

def run (place : Int64) (role claim : String) (entry : Int64) : Run :=
  { (default : Run) with task := "a", place, role, claim, entry, given := true }

def runs : List Run := [run 1 Planner "p" 1, run 2 Implementer "i" 1, run 3 Tester "t" 1, run 4 Reviewer "v" 1]

/-- Task `a` running at `place`, each step before it and its own entered once. -/
def at_ (place : Int64) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2" },
    tasks := [{ (default : Task) with id := "a", line, «at» := place, state := TaskRunning }],
    runs := runs.take place.toNatClampNeg }

/-- The report of `role`'s claim at entry `entry`. -/
def by_ (role claim : String) (entry : Int64) (body : String) (verdict : String := "") : Report :=
  { (default : Report) with
    key := role ++ "-" ++ toString entry, claim, role, task := "a", generation := 3, serving := 3, entry,
    commit := "h2", body, verdict, record := "rec",
    version := 1, session := "s" }

def planner : Report := by_ Planner "p" 1 "{}"

/-- At testing, the tester's phase entered again (entry 2) by a move that did not move it back. -/
def reentered : State := { at_ 3 with runs := (at_ 3).runs ++ [run 3 Tester "t" 2] }

/-- The tester's pass of entry 1 at a head the record does not hold. -/
def staleTester : Report := { by_ Tester "t" 1 "{}" VerdictPass with commit := "h1" }

/-- A task whose first step, an auditor's step, has no implementing step before it. -/
def auditing : State :=
  { at_ 1 with
    tasks := [{ (default : Task) with
      id := "b", «at» := 1, state := TaskRunning,
      line := [ { (default : LineStep) with phase := StepPhase, role := "auditor", claim := "x" },
                { (default : LineStep) with
                  phase := Implementing, role := Implementer, claim := "i", implements := true } ] }],
    runs := [{ (default : Run) with
      task := "b", place := 1, role := "auditor", claim := "x", entry := 1, given := true }] }

def auditorFail : Report :=
  { (default : Report) with
    key := "x-fail", claim := "x", role := "auditor", task := "b", generation := 3, serving := 3, entry := 1,
    commit := "h2", verdict := VerdictFail }

def owedAt (place : Int64) (role claim : String) (task : String := "a") : Owed :=
  { effect := 9, claim, task, place, role, entry := 1 }

def owing (s : State) (o : Owed) : State := { s with owed := [o], lastEffect := 9 }

def kinds (effs : List Effect) : List EffectKind := effs.map (·.kind)

def mergedWithOwed : State :=
  { at_ 1 with
    tasks := [{ (default : Task) with
      id := "a", «at» := 1, state := TaskRunning, pullState := PullRequestMerged
      line := [{ (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
               { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }] }]
    pullRequest := { (default : PullRequest) with state := PullRequestMerged }
    owed := [{ effect := 9, claim := "m", task := "a", place := 2, role := Merger, entry := 1 }]
    lastEffect := 9 }

/-- Task `a`'s implementer step runs as planned agent `x`, which task `b`'s running step holds. -/
def busyLine : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with
      phase := Implementing, role := Implementer, claim := "i", implements := true, agent := "x" } ]

def busy : State :=
  { at_ 1 with
    tasks := [{ (default : Task) with id := "a", line := busyLine, «at» := 1, state := TaskRunning },
              { (default : Task) with
                id := "b", «at» := 1, state := TaskRunning,
                line := [{ (default : LineStep) with
                  phase := Implementing, role := Implementer, claim := "j", implements := true, agent := "x" }] }] }

/-- After the planner's pass, task `a` holds its start (episode 1) for agent `x`. -/
def waiting : State := (step busy (NewReport 200 planner)).1

/-- `waiting` once task `b` has passed, so agent `x` is free. -/
def freed : State :=
  { waiting with tasks := waiting.tasks.map fun t => if t.id == "b" then { t with state := TaskPassed } else t }

/-- The work point of task `a`'s held start. -/
def startPoint : Event := NewWorkPoint 300 "start" (startSubject "L-7" "a" 2 Implementer) 1

/-- Task `a`'s implementer start at place 2, as the engine hands it over at an `AwaitAgent`. -/
def implStart : Owe :=
  { (default : Owe) with claim := "i", role := Implementer, task := "a", place := 2, phase := Implementing }

/-- Task `a` at place 2 with another task's claim running under its agent, as the record's snapshot holds it: the
hand-off of `implStart` finds the agent busy and waits. With no such claim at work (`at_ 2`) the same hand-off is
free and the start is owed at once. -/
def busyAt2 : State :=
  { at_ 2 with
    runningAgentsKnown := true,
    runningAgents := [{ task := "z", place := 1, agent := "", claimAgent := "i", childrenHeld := false }] }

/-- Task `a`'s start of the first member of its group, as the engine hands it over (`handGroup`). -/
def memberStart2 : Owe :=
  { (default : Owe) with claim := "t", role := Tester, task := "a", place := 2, phase := Testing }

/-- Planning, then a group of a tester's step and a checker's step (places 2 and 3, joined), both planned for agent
`x`. -/
def bothLine : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" },
    { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", agent := "x",
      together := true } ]

/-- Task `a` at place 2 of the joined group [2,3], both steps planned for agent `x`, which task `z` runs: each
member's start waits for the agent. -/
def turnBusyBoth : State :=
  { at_ 2 with
    tasks := [{ (default : Task) with id := "a", line := bothLine, «at» := 2, state := TaskRunning },
              { (default : Task) with
                id := "z", «at» := 1, state := TaskRunning,
                line := [{ (default : LineStep) with
                  phase := Implementing, role := Implementer, claim := "j", implements := true, agent := "x" }] }],
    runs := [run 1 Planner "p" 1],
    runningAgentsKnown := true,
    runningAgents := [{ task := "z", place := 1, agent := "x", claimAgent := "j", childrenHeld := false }] }

/-- The control's task: task `a` at place 2 of a line that joins no step, its agent busy. -/
def soloBusy : State :=
  { turnBusyBoth with
    tasks := [{ (default : Task) with
                id := "a", «at» := 2, state := TaskRunning,
                line := [{ (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
                         { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" }] },
              (turnBusyBoth.tasks.getD 1 default)] }

/-- The control's start: the same start, of the ungrouped task. -/
def soloStart : Owe := memberStart2

/-- The start task `a` holds in `waiting` (episode 1), handed over again. -/
def heldAgain : Event := NewAwaitAgent 300 (waiting.agentWaiters.getD 0 default).start

/-- Task `a` at place 2, owed its implementer step (entry 1), with an open run of that step of generation 2, which
generation 3 finds over. -/
def overRun : State :=
  { owing (at_ 2) (owedAt 2 Implementer "i") with
    openRuns := [{ generation := 2, task := "a", place := 2, role := Implementer, claim := "i", entry := 1,
                   retroOpen := false }] }

/-- A start of task `b` at place 9 about to begin: the settle before it ends `overRun`'s run. -/
def startingElsewhere : Event := NewSettleStart 300 "b" 9

/-- Task `a`'s line: planning, then a group of two acceptance steps (places 2 and 3, joined). -/
def acceptLine : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with phase := Accepting, role := "owner", claim := "o", owner := true },
    { (default : LineStep) with phase := Accepting, role := "owner2", claim := "q", owner := true, together := true } ]

/-- The control's line: the group's second member is a tester's step. -/
def acceptTestLine : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with phase := Accepting, role := "owner", claim := "o", owner := true },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t", together := true } ]

/-- Task `a` at planning on `line`, holding a stale start of its own (episode 7) at place 9, which the runner minted
(`LastEffect` 7). -/
def staleHeld (line : List LineStep) : State :=
  { at_ 1 with
    tasks := [{ (default : Task) with id := "a", line, «at» := 1, state := TaskRunning }],
    agentWaiters := [{ (default : AgentWaiter) with
      generation := 3, task := "a", place := 9, role := "old", claim := "x", episode := 7 }],
    lastEffect := 7 }

/-! ### Member reports: the fixtures of three statements read at the input alone -/

/-- Planning, then a group of two testing steps (places 2 and 3, joined), the second of role `tester2`. -/
def sameLine : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t" },
    { (default : LineStep) with phase := Testing, role := "tester2", claim := "u", together := true } ]

/-- Task `a` at its group's first member (place 2), each member's run of entry 1 standing, and the start of
`tester2`'s run still owed (effect 9). -/
def sameAt2 : State :=
  { at_ 2 with
    tasks := [{ (default : Task) with id := "a", line := sameLine, «at» := 2, state := TaskRunning }],
    runs := [run 1 Planner "p" 1, run 2 Tester "t" 1, run 3 "tester2" "u" 1],
    owed := [{ effect := 9, claim := "u", task := "a", place := 3, role := "tester2", entry := 1 }],
    lastEffect := 9 }

/-- `tester2`'s failure, naming the group's first member (place 2) to return to. -/
def sameFail : Report := { by_ "tester2" "u" 1 "" VerdictFail with returnTo := 2 }

/-- The control: the same failure, naming the planner's step (place 1). -/
def sameFail1 : Report := { sameFail with returnTo := 1 }

/-- Task `a` held for its attestation at its group's first member: no member stands (`memberStanding`), so a member's
report is a late member's (`C5Frames.LateMember`). -/
def lateHeld : State :=
  { sameAt2 with
    tasks := [{ (default : Task) with
                id := "a", line := sameLine, «at» := 2, state := TaskRunning, wait := WaitAttestation }] }

/-- `tester2`'s pass, of the member at place 3. -/
def lateReport : Report := by_ "tester2" "u" 1 "" VerdictPass

/-- Planning, then a group of a tester's step and a checker's step (places 2 and 3, joined), both run by agent `x`. -/
def turnLine : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" },
    { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", agent := "x", together := true } ]

/-- The control's line: the checker runs as agent `y`. -/
def turnLineY : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" },
    { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", agent := "y", together := true } ]

/-- The checker's start (place 3), held for agent `agent` (episode 5). -/
def checkerWait (agent : String) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 3, role := "checker", claim := "c", agent := agent, claimAgent := "c",
    since := 100, episode := 5,
    start := { (default : Owe) with claim := "c", role := "checker", task := "a", place := 3, phase := StepPhase } }

/-- Task `a` at its group's first member, the tester running, the checker's start held for agent `x`, which the
tester's run holds: the two members take turns. -/
def turnHeld : State :=
  { at_ 2 with
    tasks := [{ (default : Task) with id := "a", line := turnLine, «at» := 2, state := TaskRunning }],
    runs := [run 1 Planner "p" 1, run 2 Tester "t" 1],
    openRuns := [{ generation := 3, task := "a", place := 2, role := Tester, claim := "t", entry := 1,
                   retroOpen := false }],
    agentWaiters := [checkerWait "x"],
    lastEffect := 5 }

/-- The control: the checker's start held for agent `y`, which task `z`'s running step holds. -/
def turnBusy : State :=
  { turnHeld with
    tasks := [{ (default : Task) with id := "a", line := turnLineY, «at» := 2, state := TaskRunning },
              { (default : Task) with
                id := "z", «at» := 1, state := TaskRunning,
                line := [{ (default : LineStep) with
                  phase := Implementing, role := Implementer, claim := "j", implements := true, agent := "y" }] }],
    agentWaiters := [checkerWait "y"] }

def testerPass : Report := by_ Tester "t" 1 "{}" VerdictPass

/-- Planning, then a group of a tester's step and a checker's step (places 2 and 3, joined). -/
def againLine : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t" },
    { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", together := true } ]

/-- Task `a` at its group's last member (place 3, after a return there), the tester's row at place 2 passing on head
`head`, and a start of the tester (entry 2) still owed at place 2 (effect 9). The pull request's head is `h2`. -/
def againAt3 (head : String) : State :=
  { at_ 3 with
    tasks := [{ (default : Task) with id := "a", line := againLine, «at» := 3, state := TaskRunning }],
    runs := [run 1 Planner "p" 1, run 2 Tester "t" 1, run 3 "checker" "c" 1],
    rows := [{ (default : Row) with
               task := "a", place := 2, role := Tester, claim := "t", commit := head, verdict := VerdictPass,
               completed := 150 }],
    owed := [{ effect := 9, claim := "t", task := "a", place := 2, role := Tester, entry := 2 }],
    lastEffect := 9 }

def checkerPass : Report := by_ "checker" "c" 1 "" VerdictPass

end C5Witness

open C5Witness

theorem merged_with_owed_counterexample :
    ((mergedWithOwed.tasks.getD 0 default).line.all
      (fun line => line.phase != Merging || !line.implements)) = true ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectMoot = true ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectTakeMerge = true ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectOweTask = false ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectJoin = false := by
  decide

theorem merge_take_cause_coverage :
    MergeTakeCause mergedWithOwed (step mergedWithOwed (NewReport 200 planner)).2 (owedAt 2 Merger "m") := by
  refine ⟨⟨((step mergedWithOwed (NewReport 200 planner)).2.getD 2 default), ?_, ?_, ?_, ?_, ?_⟩,
    mergedWithOwed.tasks.getD 0 default, ?_, ?_, ?_, ?_⟩ <;> decide

theorem merge_base_cause_coverage :
    MergeBaseCause PullRequestMergeWitness.mergedIntoBase PullRequestMergeWitness.plannerReport
      (owedAt 2 Merger "m") := by
  refine ⟨(PullRequestMergeWitness.mergedIntoBase.tasks.getD 0 default), ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide

def OldMootOnlyAtWithdrawal (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), ∀ f ∈ (stepFn s e).2, f.kind = EffectMoot →
    (e.kind = EventReport ∨ e.kind = EventPullRequest) ∧
    ∃ o, (o ∈ s.owed ∨ OwedBy (stepFn s e).2 o) ∧
      f.moot = { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
                 episode := o.effect, by_ := f.moot.by_ } ∧
      (f.moot.by_ = Core.EntrySuperseded ∧
        (∃ g ∈ (stepFn s e).2, g.kind = EffectOweTask ∧ g.owe.task = o.task ∧ g.owe.place = o.place ∧ g.owe.role = o.role ∨
          g.kind = EffectJoin ∧ g.join.task = o.task))

theorem merged_with_owed_refutes_old_moot_contract : ¬ OldMootOnlyAtWithdrawal step := by
  intro h
  have hno : ∀ g ∈ (step mergedWithOwed (NewReport 200 planner)).2,
      ¬ (g.kind = EffectOweTask ∨ g.kind = EffectJoin) := by
    decide
  obtain ⟨-, o, -, -, -, g, hg, hk⟩ :=
    h mergedWithOwed (NewReport 200 planner)
      ((step mergedWithOwed (NewReport 200 planner)).2.getD 0 default) (by decide) (by decide)
  exact hno g hg (hk.imp (fun h => h.1) (fun h => h.1))

/--
Each trigger of C5 (a) occurs: a planner's pass owes the implementer's task (`owe_task`), a stale
tester's pass owes its current entry again (`owe_entry`), and a busy agent's start is held
(`await_agent`), each followed by its `Open`; a taken report occurs.
-/
theorem open_once_coverage :
    (kinds (step (at_ 1) (NewReport 200 planner)).2).take 2 = [EffectOweTask, EffectOpen] ∧
    (expects (at_ 1) ((step (at_ 1) (NewReport 200 planner)).2.getD 0 default)).isSome ∧
    (kinds (step reentered (NewReport 200 staleTester)).2).take 2 = [EffectOweEntry, EffectOpen] ∧
    (kinds (step busyAt2 (NewAwaitAgent 300 implStart)).2).take 2 =
      [EffectAwaitAgent, EffectOpen] ∧
    (expects busyAt2
      ((step busyAt2 (NewAwaitAgent 300 implStart)).2.getD 0 default)).isSome ∧
    (kinds (step (at_ 2) (NewAwaitAgent 300 implStart)).2).take 2 = [EffectOweTask, EffectOpen] ∧
    (expects (at_ 2)
      ((step (at_ 2) (NewAwaitAgent 300 implStart)).2.getD 0 default)).isSome ∧
    Taken (at_ 1) planner := by
  decide

theorem resend_opens_nothing_coverage :
    let first := step reentered (NewReport 200 staleTester)
    let second := step first.1 (NewReport 200 staleTester)
    first.1.owed = second.1.owed ∧
    (second.2.getD 0 default).owe.resent = true ∧
    kinds second.2 = [EffectOweEntry, EffectRefuse] := by
  decide

/--
A report refused without spending its key occurs that opens the first time: the stale tester's pass
owes its current entry with its `Open`, leaves the keys as they were, and sent again opens nothing. A merger's repeat
of the completion its receipt holds is refused unspent too (`Workflow.repeated_receipt_refused`, `Proofs.lean`).
-/
theorem refused_again_opens_nothing_coverage :
    (step reentered (NewReport 200 staleTester)).1.applied = reentered.applied ∧
    (kinds (step reentered (NewReport 200 staleTester)).2).contains EffectOpen ∧
    ¬ (kinds (step (step reentered (NewReport 200 staleTester)).1 (NewReport 200 staleTester)).2).contains
      EffectOpen := by
  decide

/-- A delivered event closes its owed task `delivered`, and a taken report closes its run's `advanced`. -/
theorem close_only_at_outcome_coverage :
    (step (owing (at_ 2) (owedAt 2 Implementer "i")) (NewDelivered 300 9)).2.any
      (fun f => f.kind == EffectClose && f.close.outcome == Core.Delivered) ∧
    (step (owing (at_ 1) (owedAt 1 Planner "p")) (NewReport 200 planner)).2.any
      (fun f => f.kind == EffectClose && f.close.outcome == Core.Advanced) := by
  decide

/--
A return to a step withdraws the task owed there by `Core.EntrySuperseded`, and a settle's run end
withdraws the task owed for the run by `Core.RunEnd`. No step withdraws by `Core.TaskStopped` any
more (`NoStop`).
-/
theorem moot_only_at_withdrawal_coverage :
    (step (owing (at_ 3) (owedAt 2 Implementer "i")) (NewReport 200 (by_ Tester "t" 1 "{}" VerdictFail))).2.any
      (fun f => f.kind == EffectMoot && f.moot.by_ == Core.EntrySuperseded) ∧
    (step overRun (NewSettle 300)).2.any
      (fun f => f.kind == EffectMoot && f.moot.by_ == Core.RunEnd) := by
  decide +kernel

/-- A work point names an owed task's episode while that task is owed. -/
theorem work_point_closes_nothing_coverage :
    (NewWorkPoint 300 ObligationStep (subjectOf "L-7" "a" 2 Implementer 1) 9).kind = EventWorkPoint ∧
    (owing (at_ 2) (owedAt 2 Implementer "i")).owed.any (fun o => o.effect == 9) := by
  decide

/-- An entry whose agent is busy holds its start: `await_agent`, then at once its `Open` of kind `start`. -/
theorem start_open_coverage :
    (kinds (step busy (NewReport 200 planner)).2).take 2 = [EffectAwaitAgent, EffectOpen] ∧
    expects busy ((step busy (NewReport 200 planner)).2.getD 0 default) =
      some ((step busy (NewReport 200 planner)).2.getD 1 default).open := by
  decide

/-- Once the agent is free, an agent-available fact of the generation, or the start's work point,
closes the held start `started`. -/
theorem start_close_coverage :
    (step freed (NewAgentAvailable 300 3)).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.outcome == Core.Started) ∧
    (step freed startPoint).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.episode == 1 &&
        f.close.outcome == Core.Started) := by
  decide

/-- An agent-available fact of the generation that finds a held start stale moots it by its word: task `a` gone from
`waiting`, its start (episode 1) is mooted `task_withdrawn`. -/
theorem start_moot_coverage :
    (step { waiting with tasks := waiting.tasks.filter (·.id != "a") } (NewAgentAvailable 300 3)).2.any
      (fun f => f.kind == EffectMoot && f.moot.kind == "start" && f.moot.episode == 1 &&
        f.moot.by_ == Core.TaskWithdrawn) := by
  decide

/-- C5 (d) as stated before the port: every work point changes nothing. -/
def OldWorkPointClosesNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventWorkPoint → stepFn s e = (s, [])

/-- The held start's work point, once its agent is free, closes the start and owes its task. -/
theorem start_point_refutes_old_work_point_contract : ¬ OldWorkPointClosesNothing step := by
  intro h
  have hr := congrArg (fun r => r.2.length) (h freed startPoint rfl)
  exact absurd hr (by decide)


/-- An `AwaitAgent` whose agent is busy holds the start it is handed: one `await_agent` and exactly one `Open`, a
start's. -/
theorem await_agent_coverage :
    (kinds (step busyAt2 (NewAwaitAgent 300 implStart)).2) = [EffectAwaitAgent, EffectOpen] ∧
    ((step busyAt2 (NewAwaitAgent 300 implStart)).2.filter (·.kind == EffectOpen)).length = 1 := by
  decide

/-- An `AwaitAgent` whose agent is free owes the start at once: one `owe_task` from the agent's wait and exactly
one `Open`, its step obligation, with no wait left behind. -/
theorem await_agent_free_coverage :
    (kinds (step (at_ 2) (NewAwaitAgent 300 implStart)).2) = [EffectOweTask, EffectOpen] ∧
    ((step (at_ 2) (NewAwaitAgent 300 implStart)).2.filter (·.kind == EffectOpen)).length = 1 ∧
    ((step (at_ 2) (NewAwaitAgent 300 implStart)).2.getD 0 default).owe.fromAgentWait = true ∧
    (step (at_ 2) (NewAwaitAgent 300 implStart)).1.agentWaiters = [] := by
  decide

/-- A group's hand-off opens one start for each busy member (CHECK's witness of 2026-12-20 17:04Z): the engine hands
the core the start of member 2 of task `a`'s group [2,3], both steps planned for agent `x`, which task `z` runs, so
each member's start waits and opens its own obligation: two `Open`s at one `AwaitAgent`. -/
theorem await_agent_opens_two_members_witness :
    1 < ((step turnBusyBoth (NewAwaitAgent 200 memberStart2)).2.filter (·.kind == EffectOpen)).length ∧
    grouped (turnBusyBoth.tasks.getD 0 default) = true := by
  decide +kernel

/-- The control: the same start of a task that stands in no group opens one. -/
theorem await_agent_opens_one_ungrouped_control :
    ((step soloBusy (NewAwaitAgent 200 soloStart)).2.filter (·.kind == EffectOpen)).length = 1 ∧
    grouped (soloBusy.tasks.getD 0 default) = false := by
  decide +kernel

/-- The same start handed over again while task `a` holds it: nothing changes. -/
theorem await_agent_again_coverage : step waiting heldAgain = (waiting, []) := by
  decide

/-- A settle before a start ends a run of another generation, withdrawing as run end the task still owed for it,
and leaves nothing owed for it. -/
theorem run_end_coverage :
    (step overRun startingElsewhere).2.any (fun f => f.kind == EffectMoot && f.moot.by_ == Core.RunEnd) ∧
    (step overRun startingElsewhere).2.any (fun f => f.kind == EffectEndStep && f.step.result == ResultStopped &&
      f.step.entry == 1) ∧
    (step overRun startingElsewhere).1.owed = [] := by
  decide

/-- An entry at a group of acceptance steps alone (`AcceptanceGroupEntry`): the planner's pass moves task `a` on into
the group of places 2 and 3, both acceptance steps. The group's entry withdraws the task's held start (episode 7,
`entry_superseded`), and the step owes, holds and takes no step of the task, and its pull request is not merged: of
`EnteredAgain`'s causes only the entry at that group answers for the moot. -/
theorem acceptance_group_entry_coverage :
    let s := staleHeld acceptLine
    let out := step s (NewReport 200 planner)
    out.2.any (fun f => f.kind == EffectMoot && f.moot.kind == "start" && f.moot.episode == 7 &&
      f.moot.by_ == Core.EntrySuperseded) = true ∧
    out.2.all (fun f => !((f.kind == EffectOweTask || f.kind == EffectOweEntry || f.kind == EffectAwaitAgent) &&
      f.owe.task == "a")) = true ∧
    out.2.all (fun f => !(f.kind == EffectTakeMerge && f.step.task == "a")) = true ∧
    (s.tasks.getD 0 default).pullState ≠ PullRequestMerged ∧
    grouped { s.tasks.getD 0 default with «at» := 2 } = true ∧
    (groupOf { s.tasks.getD 0 default with «at» := 2 }).all
      (fun p => (stepAt (s.tasks.getD 0 default) p).1.phase == Accepting) = true := by
  decide

/-- The control: the same entry where the group's second member is a tester's step. The same held start is withdrawn,
and the tester's member owes or holds its start at place 3, which answers for the moot by the first cause; the group is
not one of acceptance steps alone. -/
theorem acceptance_group_entry_control :
    let s := staleHeld acceptTestLine
    let out := step s (NewReport 200 planner)
    out.2.any (fun f => f.kind == EffectMoot && f.moot.kind == "start" && f.moot.episode == 7 &&
      f.moot.by_ == Core.EntrySuperseded) = true ∧
    out.2.any (fun f => (f.kind == EffectOweTask || f.kind == EffectAwaitAgent) && f.owe.task == "a" &&
      f.owe.place == 3) = true ∧
    (groupOf { s.tasks.getD 0 default with «at» := 2 }).all
      (fun p => (stepAt (s.tasks.getD 0 default) p).1.phase == Accepting) = false := by
  decide

/-- A member's report is read at the member's place (`report`, `memberStart`): `tester2`'s failure naming the group's
first member (place 2) is refused at the input, where the task stands at place 2 (rule 13: a return to a step not
before the report's site), and taken at the member's view, where the task stands at place 3. The step closes the
start still owed for `tester2`'s run (effect 9) as advanced. -/
theorem member_taken_at_view_witness :
    ¬ Taken sameAt2 sameFail ∧ Taken (memberStart sameAt2 200 0 3).s sameFail ∧
    (step sameAt2 (NewReport 200 sameFail)).2.any (fun f => f.kind == EffectClose &&
      f.close.kind == ObligationStep && f.close.episode == 9 && f.close.outcome == Core.Advanced) = true := by
  decide

/-- The control: naming the planner's step (place 1), the failure is taken at the input as at the view, and the step
closes the same start as advanced. -/
theorem member_taken_at_view_control :
    Taken sameAt2 sameFail1 ∧
    (step sameAt2 (NewReport 200 sameFail1)).2.any (fun f => f.kind == EffectClose &&
      f.close.kind == ObligationStep && f.close.episode == 9 && f.close.outcome == Core.Advanced) = true := by
  decide

/-- A late member's report the input takes (CHECK's condition (a) of 2026-12-20 16:57Z): task `a` waits for its
attestation, so no member stands and `report` sends the report to `lateMember`, which counts it nowhere; the input
takes it all the same, and its generation checks pass (`¬ LateRead`). So `TakenRead`'s late conjunct is not vacuous:
without it the obligations of a taken report would stand for a report the step counts nowhere. -/
theorem late_member_taken_witness :
    Taken lateHeld lateReport ∧ C5Frames.LateMember lateHeld lateReport ∧
      ¬ C5Frames.LateRead lateHeld lateReport := by
  decide +kernel

/-- The control: the same report of the same group, its task waiting for nothing, is no late member's: its member
stands, and `report` reads it at the member's place. -/
theorem late_member_taken_control :
    memberStanding (sameAt2.tasks.getD 0 default) 3 = true ∧ ¬ C5Frames.LateMember sameAt2 lateReport := by
  decide +kernel

/-- Two members of one agent take turns: the tester's pass, which the group takes, frees agent `x`, and the checker's
held start (episode 5) starts in the same step (`startWaitingMembers`), at a report. -/
theorem member_start_at_report_witness :
    (step turnHeld (NewReport 200 testerPass)).2.any (fun f => f.kind == EffectClose && f.close.kind == "start" &&
      f.close.episode == 5 && f.close.outcome == Core.Started) = true := by
  decide

/-- The control: the checker's agent `y` works task `z`'s step, so its held start stays held. -/
theorem member_start_at_report_control :
    (step turnBusy (NewReport 200 testerPass)).2.any (fun f => f.kind == EffectClose && f.close.kind == "start" &&
      f.close.episode == 5 && f.close.outcome == Core.Started) = false := by
  decide

/-- The group's settle enters it again from an earlier member of its stored group (`enterGroupAgain`): task `a` stands
at its group's last member (place 3), and the tester's row at place 2 passed on `h1`, not the pull request's head
`h2`. The checker's pass brings the task back to place 2, whose entry withdraws the tester's start still owed there
(effect 9) as `entry_superseded`. Place 2 is a member of the stored group (`wholeGroupOf`), not of the active one
(`groupOf`), and no return place the active members read is place 2. -/
theorem group_again_earlier_witness :
    let s := againAt3 "h1"
    let t := s.tasks.getD 0 default
    (step s (NewReport 200 checkerPass)).2.any (fun f => f.kind == EffectMoot && f.moot.episode == 9 &&
      f.moot.by_ == Core.EntrySuperseded) = true ∧
    ((step s (NewReport 200 checkerPass)).1.tasks.getD 0 default).«at» = 2 ∧
    groupOf t = [3] ∧ wholeGroupOf t = [2, 3] ∧ returnPlace (memberView t 3) 0 = 3 ∧ checkerPass.returnTo = 0 ∧
    t.groupReturnTo = 0 ∧ (Case.task s checkerPass).«at» = 3 ∧ returnTarget t = 0 ∧ s.attests = false := by
  decide +kernel

/-- The control: the tester's row passed on the pull request's head, so the group passes on, and the task is not
entered again at place 2. -/
theorem group_again_earlier_control :
    ((step (againAt3 "h2") (NewReport 200 checkerPass)).1.tasks.getD 0 default).«at» ≠ 2 := by
  decide +kernel

/-! ## The axioms check: `lake build` fails when a theorem rests on any other axiom -/

/-- info: 'Workflow.step_good' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_good
/-- info: 'Workflow.member_taken_at_view_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_taken_at_view_witness
/-- info: 'Workflow.member_taken_at_view_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_taken_at_view_control
/-- info: 'Workflow.late_member_taken_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms late_member_taken_witness
/-- info: 'Workflow.late_member_taken_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms late_member_taken_control
/-- info: 'Workflow.member_start_at_report_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_start_at_report_witness
/-- info: 'Workflow.member_start_at_report_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_start_at_report_control
/-- info: 'Workflow.group_again_earlier_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms group_again_earlier_witness
/-- info: 'Workflow.group_again_earlier_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms group_again_earlier_control
/-- info: 'Workflow.endOverRuns_pass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endOverRuns_pass
/-- info: 'Workflow.settle_start_only_ends' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_start_only_ends
/-- info: 'Workflow.settle_start_leaves_nothing_owed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_start_leaves_nothing_owed
/-- info: 'Workflow.await_agent_opens_one_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_opens_one_start
/-- info: 'Workflow.await_agent_opens_distinct' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_opens_distinct
/--
info: 'Workflow.await_agent_opens_at_most_one_ungrouped' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms await_agent_opens_at_most_one_ungrouped
/-- info: 'Workflow.await_agent_held_changes_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_held_changes_nothing
/-- info: 'Workflow.good_awaitAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms good_awaitAgent
/-- info: 'Workflow.good_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms good_settle
/-- info: 'Workflow.good_settleStart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms good_settleStart
/-- info: 'Workflow.Ok.endOverRuns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.endOverRuns
/-- info: 'Workflow.Ok.releaseHeldRetro' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.releaseHeldRetro
/-- info: 'Workflow.Ok.joinCarried' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.joinCarried
/-- info: 'Workflow.await_agent_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_coverage
/-- info: 'Workflow.await_agent_free_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_free_coverage
/--
info: 'Workflow.await_agent_opens_two_members_witness' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms await_agent_opens_two_members_witness
/--
info: 'Workflow.await_agent_opens_one_ungrouped_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms await_agent_opens_one_ungrouped_control
/-- info: 'Workflow.await_agent_again_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_again_coverage
/-- info: 'Workflow.run_end_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_end_coverage
/-- info: 'Workflow.acceptance_group_entry_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acceptance_group_entry_coverage
/-- info: 'Workflow.acceptance_group_entry_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acceptance_group_entry_control
/-- info: 'Workflow.Ok.enter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.enter
/-- info: 'Workflow.Ok.returnWork' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.returnWork

/-- info: 'Workflow.merge_take_cause_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merge_take_cause_coverage
/-- info: 'Workflow.merge_base_cause_coverage' depends on axioms: [propext] -/
#guard_msgs in #print axioms merge_base_cause_coverage
/--
info: 'Workflow.merged_with_owed_refutes_old_moot_contract' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms merged_with_owed_refutes_old_moot_contract

/-- info: 'Workflow.open_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_once
/-- info: 'Workflow.resend_opens_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resend_opens_nothing
/-- info: 'Workflow.resend_opens_nothing_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resend_opens_nothing_coverage
/-- info: 'Workflow.close_only_at_outcome' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_only_at_outcome
/-- info: 'Workflow.workflow_moot_kind' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_moot_kind
/-- info: 'Workflow.workflow_moot_reason' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_moot_reason
/-- info: 'Workflow.moot_only_at_withdrawal' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moot_only_at_withdrawal
/-- info: 'Workflow.work_point_closes_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms work_point_closes_nothing
/-- info: 'Workflow.refused_again_opens_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused_again_opens_nothing
/-- info: 'Workflow.open_once_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_once_coverage
/-- info: 'Workflow.close_only_at_outcome_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_only_at_outcome_coverage
/-- info: 'Workflow.moot_only_at_withdrawal_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moot_only_at_withdrawal_coverage
/-- info: 'Workflow.work_point_closes_nothing_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms work_point_closes_nothing_coverage
/-- info: 'Workflow.refused_again_opens_nothing_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused_again_opens_nothing_coverage
/-- info: 'Workflow.Ok.enterReady' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.enterReady
/-- info: 'Workflow.Pending.mootAgentTask' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Pending.mootAgentTask
/-- info: 'Workflow.Pending.okIn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Pending.okIn
/-- info: 'Workflow.taskMoot_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms taskMoot_ok
/-- info: 'Workflow.Ok.mootAgentWait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.mootAgentWait
/-- info: 'Workflow.staleWait_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms staleWait_iff
/-- info: 'Workflow.ok_moot_waitAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ok_moot_waitAgent
/-- info: 'Workflow.good_agentAvailable' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms good_agentAvailable
/-- info: 'Workflow.start_open_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_open_coverage
/-- info: 'Workflow.start_close_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_close_coverage
/-- info: 'Workflow.start_moot_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_moot_coverage
/--
info: 'Workflow.start_point_refutes_old_work_point_contract' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms start_point_refutes_old_work_point_contract

end Workflow
