import Cores.Workflow.C5Frames
import Cores.Workflow.S6Judge
import Cores.Workflow.C5Reach
import Cores.Workflow.AgentWaitRules
import Cores.Workflow.PullRequestMergeWitness
import Cores.Workflow.Rows.InputsOf
import Cores.Workflow.EntryZeroRuns
import Cores.Workflow.AcceptedMark
import Cores.Workflow.SignOffRest
import Cores.Workflow.SettleKeeps
import Cores.Workflow.SettleWaits
import Cores.Workflow.HandGroupFacts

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
stands at that group (`memberStanding`): a member's report frees its agent, and a member whose wait is already in the
event's input queue can start in the same step (`settleGroup` calls `startWaitingMembers`). The witnessed held start
is `member_start_at_report_witness`; in `member_start_at_report_control` the busy agent still holds the start. -/
def StartsAt (s : State) (e : Event) (episode : Core.EffectID) (subject : String) : Prop :=
  (e.kind = EventAgentAvailable ∧ e.agentGeneration = s.generation ∨
    e.kind = EventWorkPoint ∧ e.point.kind = "start" ∧ e.point.episode = episode ∧ e.point.subject = subject ∨
    (e.kind = EventReport ∨ e.kind = EventPullRequest) ∧ ∃ w ∈ s.agentWaiters, w.episode = episode ∧
      ∃ t ∈ s.tasks, t.id = w.task ∧ memberStanding t w.place = true) ∨
    ∃ i t w, C5Frames.SignOffMemberAt s e i t ∧ w ∈ s.agentWaiters ∧ w.task = t.id ∧
      w.episode = episode ∧ w.generation = s.generation ∧ subject = agentWaitSubject s.issue w ∧
      let z := C5Frames.signOffGroupPrefix s e i t
      let u := z.s.tasks.getD i default
      memberStanding u w.place = true ∧
        tookReport (z.s.tasks.getD (taskIndex z.s.tasks w.task).1 default) w.place = false

/-- A member's held start of a task of the input, read at an event that settles its group: the start can end
`started` there (`StartsAt`'s third case, `startWaitingMembers`). -/
theorem startsAt_member {s : State} {e : Event} {w w0 : AgentWaiter} {T : Task} {subject : String}
    (hk : e.kind = EventReport ∨ e.kind = EventPullRequest) (hw0 : w0 ∈ s.agentWaiters) (hsame : SameStart w0 w)
    (hT : T ∈ s.tasks) (hid : T.id = w.task) (hms : memberStanding T w.place = true) :
    StartsAt s e w.episode subject :=
  Or.inl (Or.inr (Or.inr ⟨hk, w0, hw0, hsame.1, T, hT, hsame.2.1 ▸ hid, hsame.2.2.1 ▸ hms⟩))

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

private def JoinedEntryRetires (s : State) (t : Task) (q : Int64) (g : Effect) : Prop :=
  let u := memberView t q
  t.id = g.step.task ∧ isStepPlace u q = true ∧ grouped u = true ∧
    groupStart u ≤ g.step.place ∧ g.step.place ≤ (groupOf u).getLastD q ∧
    ∃ r ∈ s.openRuns, r.generation = s.generation ∧ namesRun g.step r = true ∧
      g.step.generation = r.generation ∧ g.step.claim = r.claim

private def SignedGroupEntry (s : State) (signed t : Task) (q : Int64) : Prop :=
  s.lingers = false ∧ grouped signed = true ∧ joinedAcceptance signed ≠ 0 ∧
    (∀ p ∈ groupOf signed, p = joinedAcceptance signed ∨ tookReport signed p = true) ∧
    ((t.id = signed.id ∧
      (q = (groupOf signed).getLastD signed.«at» + 1 ∨
        onMain signed = false ∧
          ((q ≠ 0 ∧ q = unreadyEarlier s signed (groupHead s signed)) ∨
            q = returnPlace (memberView signed signed.«at») 0 ∨
            (0 < signed.groupReturnTo ∧ q = signed.groupReturnTo)))) ∨
      (onMain signed = false ∧ implements signed = false ∧ C5Frames.InputReturnEntry s t.id q ∧
        ∃ p ∈ groupOf signed,
          t.id ∈ failedInputs s signed p (entryRun s.runs signed.id p (stepAt signed p).1.role).1.entry))

/-- A settle can end a run. A report or pull request event can also end a rerunning member of an input group, or
retire an old run at the joined group it enters. `MergeEntered` already identifies that entry; `endGroupEntryRuns`
uses the inclusive range from the stored group's first member to the last active member of the destination.
An agent hand-off can retire an over run only at an active member of the group it hands off (`group.go:310–318`). -/
def RunEndEvent (s : State) (e : Event) (g : Effect) : Prop :=
  e.kind = EventSettle ∨ e.kind = EventSettleStart ∨
    (e.kind = EventReport ∨ e.kind = EventPullRequest) ∧
      ((∃ t ∈ s.tasks, t.id = g.step.task ∧ g.step.place ∈ groupOf t) ∨
        ∃ t ∈ s.tasks, t.id = g.step.task ∧ ∃ q, MergeEntered s e t.id q ∧
          (let U := memberView t q
           grouped U = true ∧ groupStart U ≤ g.step.place ∧ g.step.place ≤ (groupOf U).getLastD q))
    ∨ (e.kind = EventAwaitAgent ∧ ∃ t ∈ s.tasks, t.id = g.step.task ∧
      C5Frames.AwaitEntry s e.agentStart t.id t.«at» ∧ grouped t = true ∧
      g.step.place ∈ groupOf t)
    ∨ (e.kind = EventSignOff ∧
      ∃ (i : Nat) (signed : Task), s.tasks[i]? = some signed ∧
        signOffJudged s e.signOffTask = ("", "", i) ∧
        ∃ t ∈ s.tasks, ∃ q, (MergeEntered s e t.id q ∨ SignedGroupEntry s signed t q) ∧
          JoinedEntryRetires s t q g)
    ∨ (e.kind = EventBackward ∧
      ∃ (i : Nat) (t : Task) (q : Int64), s.tasks[i]? = some t ∧
        backwardJudge s e.backward = .applied i q ∧ JoinedEntryRetires s t q g)
    ∨ (e.kind = EventRetry ∧
      ∃ (i : Nat) (t : Task) (fresh : Bool) (reason : String), s.tasks[i]? = some t ∧
        retryJudge s e.«at» e.retry = .enter i fresh reason ∧ JoinedEntryRetires s t t.«at» g)
    ∨ (e.kind = EventSignOff ∧
      ∃ (i : Nat) (t : Task), s.tasks[i]? = some t ∧
        signOffJudged s e.signOffTask = ("", "", i) ∧ t.id = g.step.task ∧
        signOffRerunMember s e.«at» i t g.step.place = true ∧
        ∃ r ∈ s.openRuns, namesRun g.step r = true ∧
          g.step.generation = r.generation ∧ g.step.claim = r.claim)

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

/-- Entering a joined acceptance member supersedes retained starts at its exact place, even when the member
already has its run. Go: `core/workflow/group.go:220–222` at `ad20bb80`. -/
def AcceptanceMemberEntry (s : State) (e : Event) (task : String) (place : Int64) : Prop :=
  ∃ t ∈ s.tasks, t.id = task ∧ grouped (memberView t place) = true ∧
    (stepAt t place).1.phase = Accepting ∧ MergeEntered s e task place

/-- The grouped hand-off passes the judged head's early-return check before repairing obsolete retained starts. -/
def HandOffRepairEntry (s : State) (e : Event) (t : Task) : Prop :=
  e.kind = EventAwaitAgent ∧ t ∈ s.tasks ∧ C5Frames.AwaitEntry s e.agentStart t.id t.«at» ∧
    t.wait ≠ WaitJoin ∧ grouped t = true ∧
    (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = t.id → w.place = t.«at» →
      w.episode ≠ 0 → invalidAgentWait s w ≠ "")

/-- A step moot names a task owed before the step or by an owe effect in it, by the cause of its word: an owe or a
held start of its place and role, where the event enters that task at that place (`MergeEntered`) and that role is
the role of the input task's step there (`C5Frames.RoleNamed`); a join of it, at an event that runs the settle pass
(`C5Frames.JoinedByEvent`); a taken merge of its place and role at a merging step of that role, or a merge into the
issue base of it, each where the event enters it there; its attestation wait at its place and role
(`AttestWaitCause`); the end of its run at a settle; or, no longer wanted, its task's move off its place
(`LeaveCause`). No step stops a task (`NoStop`). At a joined acceptance, entry can withdraw a retained step owe
even when the member already has a run and owes no new start (`AcceptanceMemberEntry`). -/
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
        AttestWaitCause s e o ∨
        (∃ g ∈ effs, g.kind = EffectAwaitAgent ∧ g.owe.task = o.task ∧ g.owe.place = o.place ∧
          MergeEntered s e o.task o.place ∧ C5Frames.RoleNamed s o.task o.place g.owe.role ∧
          ∃ t ∈ s.tasks, t.id = o.task ∧ grouped (memberView t o.place) = true) ∨
        AcceptanceMemberEntry s e o.task o.place ∨
        o ∈ s.owed ∧ ∃ t, HandOffRepairEntry s e t ∧ handGroupRepairsHeldOwe t (groupOf t) o = true) ∨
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

/-- Before an attested group clears its taken marks, it withdraws a same-generation wait at a taken place that
also has an owe. The owe must have come from the input or the real step's owe effects, not from a witness that
could invent an owe at any key. This reads none of the step's moots. Go: `group.go:964–971` at `b2e668ef`. -/
def AttestedGroupReturnWithdraws (s : State) (e : Event) (w : AgentWaiter) : Prop :=
  (
  (e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventPullRequest) ∧
  s.attests = true ∧ w.generation = s.generation ∧
  ∃ t ∈ s.tasks, t.id = w.task ∧ grouped t = true ∧
    ∃ z : Stepping, ∃ ti : Nat, ∃ reports : List MemberReport,
      (z.s.tasks.getD ti default).id = t.id ∧ (z.s.tasks.getD ti default).line = t.line ∧
      (z.s.tasks.getD ti default).«at» = t.«at» ∧ z.s.attests = true ∧
      implements (z.s.tasks.getD ti default) = false ∧
      let h := holdMembersAttested ti reports (z, false, [])
      let c := carriedReport (carriedOf reports true)
      let beforeClear := h.2.2.foldl (fun x f => returnFailedInput x t.id f c)
        { h.1 with carry := groupReportsOf reports }
      h.2.1 = true ∧ beforeClear.s.generation = w.generation ∧
      (beforeClear.s.tasks.getD ti default).id = w.task ∧
      tookReport (beforeClear.s.tasks.getD ti default) w.place = true ∧
      ∃ o ∈ beforeClear.s.owed, o.task = w.task ∧ o.place = w.place ∧
        (o ∈ s.owed ∨ OwedBy (Workflow.step s e).2 o)
  ) ∨ (∃ i t, C5Frames.SignOffAttestedGroupReturn s e i t ∧
    let z := C5Frames.signOffGroupPrefix s e i t
    let u := z.s.tasks.getD i default
    let reports := (groupOf u).map (readMember z u)
    let h := C5Frames.signOffHeldFailures s e i t
    let beforeClear := h.2.2.foldl
      (fun x f => returnFailedInput x t.id f (carriedReport (carriedOf reports true)))
      { h.1 with carry := groupReportsOf reports }
    w.generation = s.generation ∧ beforeClear.s.generation = w.generation ∧
    (beforeClear.s.tasks.getD i default).id = w.task ∧ tookReport (beforeClear.s.tasks.getD i default) w.place = true ∧
    ∃ o ∈ beforeClear.s.owed, o.task = w.task ∧ o.place = w.place ∧
      (o ∈ s.owed ∨ OwedBy (Workflow.step s e).2 o))

private def PassGroupReady (z : Stepping) (ti : Nat) : Prop :=
  let t := z.s.tasks.getD ti default
  let members := groupOf t
  let reports := members.map (readMember z t)
  let head := groupHead z.s t
  t.state = TaskRunning ∧ t.wait = "" ∧ grouped t = true ∧ z.s.lingers = false ∧
  members.all (tookReport t) = true ∧ reports.any (·.onItsWay) = false ∧
  (reports.filter (fun m => head != "" && (m.head != head || m.invalidated))).isEmpty = true ∧
  reports.any (!·.passed) = false ∧ unreadyEarlier z.s t head = 0 ∧ reports.any (·.waiting) = false

/-- A passing group withdraws its taken final wait only at the attestation gate, where a different role's owe
would otherwise survive the gate's ordinary withdrawal. The owe is from the input or an actual output owe. -/
def PassGroupWithdraws (s : State) (e : Event) (w : AgentWaiter) : Prop :=
  ∃ T ∈ s.tasks, ∃ z : Stepping, ∃ ti : Nat,
    let t := z.s.tasks.getD ti default
    grouped T = true ∧ t.id = T.id ∧ t.line = T.line ∧ t.«at» = T.«at» ∧
    ((e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventPullRequest) ∨
      C5Frames.SignOffMemberAt s e ti T ∧ z = C5Frames.signOffGroupPrefix s e ti T) ∧
    PassGroupReady z ti ∧
    let reports := (groupOf t).map (readMember z t)
    let last := reports.getLastD default
    let before := (endGroupRuns z t reports (carriedOf reports false) 0).1
    before.s.attests = true ∧ last.place < Int64.ofNat t.line.length ∧
    isStepPlace t (last.place + 1) = false ∧ merges t = true ∧
    w.task = t.id ∧ w.place = last.place ∧ w.generation = s.generation ∧
    w.generation = before.s.generation ∧ tookReport t w.place = true ∧
    ∃ o ∈ before.s.owed, o.task = t.id ∧ o.place = last.place ∧ o.role ≠ last.step.role ∧
      (o ∈ s.owed ∨ OwedBy (Workflow.step s e).2 o)

private abbrev fallbackWaitMask (b : Stepping) (t : Task) (head : LineStep) (w : AgentWaiter) : Bool :=
  w.task == t.id && w.generation == b.s.generation && w.episode != 0 && tookReport t w.place &&
    b.s.owed.any (fun o => o.task == w.task && o.place == w.place &&
      (t.wait == WaitAttestation || o.place != t.«at» || o.role != head.role)) &&
    invalidAgentWaitAt b.s { t with groupTaken := [], wait := "" } w == ""

private def FallbackWaitGate (b : Stepping) (t : Task) : Prop :=
  let (head, ok) := stepAt t t.«at»
  b.s.attests = true ∧ implements t = false ∧ ok = true ∧
    (failedInputs b.s t t.«at» (entryRun b.s.runs t.id t.«at» head.role).1.entry).isEmpty = false

private def FallbackReturnReady (z : Stepping) (ti : Nat) (reports : List MemberReport) : Prop :=
  let t := z.s.tasks.getD ti default
  let head := groupHead z.s t
  t.state = TaskRunning ∧ t.wait = "" ∧ grouped t = true ∧ z.s.lingers = false ∧
    (groupOf t).all (tookReport t) = true ∧ reports.any (·.onItsWay) = false ∧
    (reports.filter (fun m => head != "" && (m.head != head || m.invalidated))).isEmpty = true ∧
    unreadyEarlier z.s t head = 0 ∧ reports.any (!·.passed) = true ∧ onMain t = false ∧
    (returnGroupAttested z ti reports).1 = false

/-- The declined member return leaves a taken wait beside an owe that the scalar hold does not cancel.
Clearing the group marks without a withdrawal would make the wait valid again. -/
def FallbackReturnWithdraws (s : State) (e : Event) (w : AgentWaiter) : Prop :=
  ∃ T ∈ s.tasks, ∃ z : Stepping, ∃ ti : Nat,
    let t := z.s.tasks.getD ti default
    grouped T = true ∧ t.id = T.id ∧ t.line = T.line ∧ t.«at» = T.«at» ∧
    ((e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventPullRequest) ∨
      C5Frames.SignOffMemberAt s e ti T ∧ z = C5Frames.signOffGroupPrefix s e ti T) ∧
    let reports := (groupOf t).map (readMember z t)
    let rt := groupReturnTarget t (returnPlace (memberView t t.«at») 0) reports
    let before := (endGroupRuns z t reports (failedOwn reports (carriedOf reports true)) rt).1
    FallbackReturnReady z ti reports ∧ FallbackWaitGate before t ∧ w.generation = s.generation ∧
    ∃ a ∈ before.s.agentWaiters, SameStart w a ∧ fallbackWaitMask before t (stepAt t t.«at»).1 a = true ∧
      ∃ o ∈ before.s.owed, o.task = a.task ∧ o.place = a.place ∧
        (t.wait = WaitAttestation ∨ o.place ≠ t.«at» ∨ o.role ≠ (stepAt t t.«at»).1.role) ∧
        (o ∈ s.owed ∨ OwedBy before.effects o ∧ OwedBy (Workflow.step s e).2 o)

/-- The step's event withdraws the held start `w` by `by_` (`doc.go`, "Rules of Step"): an agent-available fact of
the state's generation that finds `w` stale by its word (`staleWait`, doc.go 339-340); or a stop or a new entry of
`w`'s task, by its word, and by `RunEnd` where `w` is of a prior generation. -/
def StartWithdrawn (s : State) (e : Event) (effs : List Effect) (w : AgentWaiter) (by_ : Core.Withdrawal) :
    Prop :=
  e.kind = EventAgentAvailable ∧ e.agentGeneration = s.generation ∧ by_ ≠ "" ∧ staleWait s w = by_ ∨
    ∃ word, (TaskWithdrawnBy s e effs w.task word ∨
      (word = Core.EntrySuperseded ∧ (AcceptanceMemberEntry s e w.task w.place ∨
        AttestedGroupReturnWithdraws s e w ∨
        (∃ t, HandOffRepairEntry s e t ∧ handGroupRepairsHeldWait s t (groupOf t) w = true) ∨
        PassGroupWithdraws s e w ∨ FallbackReturnWithdraws s e w))) ∧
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
  · exact Or.inr ⟨word, hw.imp (·.mono hs) id, hg⟩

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
    · rcases hw with ⟨h, -⟩ | ⟨h, -⟩ <;> simp [h]
    · simp [h]

theorem MootOK.mono {s : State} {e : Event} {l l' : List Effect} {f : Effect} (hs : ∀ g ∈ l, g ∈ l') (h : MootOK s e l f) :
    MootOK s e l' f := by
  rcases h with ⟨o, ho, hf, h⟩ | ⟨hk, w, hn, hw⟩
  · left
    refine ⟨o, ho.imp id fun ⟨g, hg, r⟩ => ⟨g, hs g hg, r⟩, hf, ?_⟩
    rcases h with ⟨hb, h⟩ | ⟨hb, hr⟩ | hl
    · refine Or.inl ⟨hb, ?_⟩
      rcases h with ⟨g, hg, hk⟩ | ⟨⟨⟨g, hg, hk⟩, hmg⟩, hen⟩ | hb | ha | ⟨g, hg, hk⟩ | hfixed
      · exact Or.inl ⟨g, hs g hg, hk⟩
      · exact Or.inr (Or.inl ⟨⟨⟨g, hs g hg, hk⟩, hmg⟩, hen⟩)
      · exact Or.inr (Or.inr (Or.inl hb))
      · exact Or.inr (Or.inr (Or.inr (Or.inl ha)))
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨g, hs g hg, hk⟩))))
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr hfixed))))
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
    {mergeCannotLand : Bool} {openStep : StepEntry} {lostWorkers : List LostWorker}
    {at' : Core.Time} {g : Option GroupTake} {cy : List GroupReport}
    (h : Ok s e A x) (hlines : C5Frames.LinesFrom s tasks) :
    Ok s e A ⟨⟨x.s.issue, tree, x.s.generation, x.s.owner, x.s.lingers, mergerOwed, receipts, x.s.attests, evidence, told,
      x.s.pullRequest, implementer, movedAt, tasks, runs, rows, x.s.applied, x.s.owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      x.s.agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand, x.s.awaitingPerson,
      x.s.ownState, openStep, lostWorkers⟩, x.effects, at', g, cy⟩ :=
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

theorem keeps_clearSignOff (st : Stepping) (t : Task) : Keeps st (clearSignOff st t) := by
  obtain ⟨rows, hr⟩ := clearSignOff_eq st t
  rw [hr]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, WaitersFrom.refl _ _, ⟨rfl, rfl⟩⟩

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

theorem Ok.clearSignOff {st : Stepping} {t : Task} (h : Ok s e A st) : Ok s e A (clearSignOff st t) :=
  h.keeps (keeps_clearSignOff st t)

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
    refine Or.inr ⟨by_, Or.inl (by rw [hs.2.1, hwt]; exact hc), ?_⟩
    simp only [hs.2.2.2.2, hg]
    by_cases hgen : w.generation = s.generation
    · exact Or.inl ⟨hgen, by simp [hgen]⟩
    · exact Or.inr ⟨hgen, by simp [hgen]⟩

/-- `b` is `a` and then start moots of task `task`'s held starts by `by_` and quiet effects (`Quiet`), interleaved: a
group's entry withdraws its task's held starts before its members, and an acceptance member tells the owner the step
the move ended (a notice) before a later member owes or holds a start. `b` holds some of `a`'s held starts, and
writes no other field `Ok` reads. -/
structure TaskMoots (s : State) (e : Event) (a b : Stepping) (task : String) (by_ : Core.Withdrawal) : Prop where
  issue : b.s.issue = a.s.issue
  owner : b.s.owner = a.s.owner
  applied : b.s.applied = a.s.applied
  owed : ∀ o ∈ b.s.owed, o ∈ a.s.owed
  tasks : b.s.tasks = a.s.tasks
  pull : b.s.pullRequest = a.s.pullRequest
  generation : b.s.generation = a.s.generation
  waiters : ∀ w ∈ b.s.agentWaiters, w ∈ a.s.agentWaiters
  effects : ∃ l, b.effects = a.effects ++ l ∧ ∀ f ∈ l,
    f.kind = EffectMoot ∧ TaskMoot a task by_ f.moot ∨ Quiet f ∨
      f.kind = EffectMoot ∧ MootOK s e b.effects f
  settings : b.s.attests = a.s.attests ∧ b.s.lingers = a.s.lingers

theorem TaskMoots.refl (s : State) (e : Event) (a : Stepping) (task : String) (by_ : Core.Withdrawal) :
    TaskMoots s e a a task by_ :=
  ⟨rfl, rfl, rfl, fun _ h => h, rfl, rfl, rfl, fun _ hw => hw, ⟨[], by rw [List.append_nil], by simp⟩, ⟨rfl, rfl⟩⟩

theorem TaskMoots.of_startMoots {a b : Stepping} {task : String} {by_ : Core.Withdrawal}
    (h : StartMoots a b (TaskMoot a task by_)) : TaskMoots s e a b task by_ := by
  obtain ⟨l, hl, hk⟩ := h.effects
  exact ⟨h.issue, h.owner, h.applied, fun o ho => by rw [h.owed] at ho; exact ho, h.tasks, h.pull,
    h.generation, h.waiters,
    ⟨l, hl, fun f hf => Or.inl (hk f hf)⟩, h.settings⟩

/-- Start moots of `task` after `TaskMoots` of `task`: `TaskMoots` from the first stepping. -/
theorem TaskMoots.trans_start {a b c : Stepping} {task : String} {by_ : Core.Withdrawal}
    (h1 : TaskMoots s e a b task by_) (h2 : StartMoots b c (TaskMoot b task by_)) : TaskMoots s e a c task by_ := by
  obtain ⟨l1, e1, k1⟩ := h1.effects
  obtain ⟨l2, e2, k2⟩ := h2.effects
  refine ⟨h2.issue.trans h1.issue, h2.owner.trans h1.owner, h2.applied.trans h1.applied,
    fun o ho => h1.owed o (by rw [h2.owed] at ho; exact ho),
    h2.tasks.trans h1.tasks, h2.pull.trans h1.pull, h2.generation.trans h1.generation,
    fun w hw => h1.waiters w (h2.waiters w hw), ⟨l1 ++ l2, by rw [e2, e1, List.append_assoc], fun f hf => ?_⟩,
    ⟨h2.settings.1.trans h1.settings.1, h2.settings.2.trans h1.settings.2⟩⟩
  rcases List.mem_append.mp hf with hf | hf
  · exact (k1 f hf).imp id (·.imp id fun ⟨hk, hm⟩ =>
      ⟨hk, hm.mono fun g hg => by rw [e2]; exact List.mem_append_left _ hg⟩)
  · obtain ⟨hk, w, hw, ht, hep, hm⟩ := k2 f hf
    refine Or.inl ⟨hk, w, h1.waiters w hw, ht, hep, ?_⟩
    rw [hm, h1.issue, h1.generation]

/-- A quiet effect after `TaskMoots`. -/
theorem TaskMoots.emit {a b : Stepping} {task : String} {by_ : Core.Withdrawal} {f : Effect}
    (h : TaskMoots s e a b task by_) (hq : Quiet f) : TaskMoots s e a (Workflow.emit b f).2 task by_ := by
  obtain ⟨l, hl, hk⟩ := h.effects
  have hq' : Quiet { f with id := b.s.lastEffect + 1 } := hq
  refine ⟨h.issue, h.owner, h.applied, h.owed, h.tasks, h.pull, h.generation, h.waiters,
    ⟨l ++ [{ f with id := b.s.lastEffect + 1 }], by rw [emit_eq, hl, List.append_assoc], fun g hg => ?_⟩, h.settings⟩
  rcases List.mem_append.mp hg with hg | hg
  · exact (hk g hg).imp id (·.imp id fun ⟨hk, hm⟩ =>
      ⟨hk, hm.mono fun z hz => by rw [emit_eq]; exact List.mem_append_left _ hz⟩)
  · rw [List.mem_singleton] at hg
    subst hg
    exact Or.inr (Or.inl hq')

/-- `st` is `Ok` but for start moots of task `task`'s held starts by `by_`, whose cause, a stop or a new
entry of `task`, the step emits later, with quiet effects between them (`TaskMoots`). -/
def Pending (s : State) (e : Event) (A : List Applied) (task : String) (by_ : Core.Withdrawal) (st : Stepping) :
    Prop :=
  ∃ a, Ok s e A a ∧ TaskMoots s e a st task by_

theorem Pending.of_ok {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Ok s e A st) :
    Pending s e A task by_ st :=
  ⟨st, h, TaskMoots.refl _ _ _ _ _⟩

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
    rcases hk f hf with ⟨hkm, -⟩ | hq | ⟨hkm, -⟩
    · exact ⟨by rw [hkm]; decide, expects_none (by rw [hkm]; decide) (by rw [hkm]; decide)⟩
    · exact ⟨hq.1, expects_quiet hq⟩
    · exact ⟨by rw [hkm]; decide, expects_none (by rw [hkm]; decide) (by rw [hkm]; decide)⟩
  · intro f hf hc'
    rw [hl] at hf
    rcases List.mem_append.mp hf with hf | hf
    · exact (ha.good.2.1 f hf hc').mono haF
    · rcases hk f hf with ⟨hkm, -⟩ | hq | ⟨hkm, -⟩
      · exact absurd (hkm.symm.trans hc') (by decide)
      · exact absurd hc' hq.2.1
      · exact absurd (hkm.symm.trans hc') (by decide)
  · intro f hf hm'
    rw [hl] at hf
    rcases List.mem_append.mp hf with hf | hf
    · exact (ha.good.2.2 f hf hm').mono haF
    · rcases hk f hf with ⟨-, hkm⟩ | hq | ⟨-, hmok⟩
      · exact taskMoot_ok ha.issue ha.generation ha.waiters haF hc hkm
      · exact absurd hm' hq.2.2.1
      · exact hmok.mono hF
  · intro o ho
    rw [hl]
    exact (ha.owed o (hm.owed o ho)).imp id OwedBy.mono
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
    {mergeCannotLand : Bool} {openStep : StepEntry} {lostWorkers : List LostWorker}
    {at' : Core.Time} {g : Option GroupTake} {cy : List GroupReport}
    (h : Pending s e A task by_ x) :
    Pending s e A task by_ ⟨⟨x.s.issue, tree, x.s.generation, x.s.owner, x.s.lingers, mergerOwed, receipts, x.s.attests,
      evidence, told, x.s.pullRequest, implementer, movedAt, x.s.tasks, runs, rows, x.s.applied, x.s.owed, lastEffect,
      planRoles, outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting,
      linked, closeHeld, entries, x.s.agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits,
      mergeCannotLand, x.s.awaitingPerson, x.s.ownState, openStep, lostWorkers⟩, x.effects, at', g, cy⟩ := by
  obtain ⟨a, ha, hm⟩ := h
  exact ⟨a, ha, hm.issue, hm.owner, hm.applied, hm.owed, hm.tasks, hm.pull, hm.generation, hm.waiters, hm.effects,
    hm.settings⟩

private theorem Pending.clearSignOff {st : Stepping} {task : String} {by_ : Core.Withdrawal} (t : Task)
    (h : Pending s e A task by_ st) : Pending s e A task by_ (clearSignOff st t) := by
  rw [clearSignOff_s]
  exact pending_update h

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
  let hasC := names ``Workflow.clearSignOff tgt
  let hasM := names ``Workflow.mootAgentTask tgt
  let hasMo := names ``Workflow.mootOwed tgt
  let hasL := names ``Workflow.leftFrom tgt
  let rwF ← `(tactic| rw [forgetRunningAgent_tasks])
  let rwC ← `(tactic| rw [clearSignOff_tasks])
  let rwM ← `(tactic| rw [mootAgentTask_tasks])
  let rwMo ← `(tactic| rw [C5Reach.mootOwed_tasks])
  let rwL ← `(tactic| rw [C5Reach.leftFrom_tasks])
  if pred == some ``Workflow.C5Frames.LinesFrom then
    firstOf ([← `(tactic| exact Ok.lines (by assumption)), ← `(tactic| apply C5Frames.lines_putTask)] ++
      (if hasC then [rwC] else []) ++ (if hasF then [rwF] else []) ++ (if hasM then [rwM] else []) ++
      (if hasMo then [rwMo] else []) ++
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
      (if hasC then [rwC] else []) ++ (if hasF then [rwF] else []) ++ (if hasMo then [rwMo] else []) ++
      (if hasL then [rwL] else []) ++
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
          let name := Name.str `Workflow.Ok c'.componentsRev.head!.toString
          unless env.contains name do throwError "ok_step: no frame for {c'}"
          let lemma := mkIdent name
          `(tactic| apply $lemma)
        | none => throwError "ok_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| apply ok_update)
      else if c == ``Workflow.owe then `(tactic| (refine ok_owe ?_ ?_ rfl; rotate_left; first | exact Or.inl rfl | exact Or.inr rfl))
      else do
        let name := Name.str `Workflow.Ok c.componentsRev.head!.toString
        unless env.contains name do throwError "ok_step: no frame for {c}"
        let lemma := mkIdent name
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
    evalTactic (← `(tactic| refine ok_moot_waitMember ?_ (by
      intro o hmo
      simpa only [Bool.and_eq_true, beq_iff_eq] using hmo) ?_ ?_ ?_ (Keeps.refl _)))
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
    by_cases hms : memberStanding (b.1.s.tasks.getD (taskIndex b.1.s.tasks
        (b.1.s.agentWaiters.getD b.2 default).task).1 default) (b.1.s.agentWaiters.getD b.2 default).place = true
    · try simp only [hms, ↓reduceIte]
      refine ⟨Ok.startMemberWait hb hep (fun w2 hs2 => hs2.1 ▸ hstart _ _ hep h4) fun _ => ?_, fun x hx => ?_⟩
      · rcases hstart' _ _ hep h4 with ⟨hk, -⟩ | ⟨hk, hp, -, -⟩
        · exact Or.inl (Or.inr (Or.inr (Or.inl ⟨Or.inl hk, _, hwin, hep, hid.symm, rfl⟩)))
        · exact Or.inl (Or.inr (Or.inr (Or.inl ⟨Or.inr ⟨hk, hp⟩, _, hwin, hep, hid.symm, rfl⟩)))
      · rw [startMemberWait_agentWaiters] at hx
        exact hXw default b.2 x hx
    have hplace := invalidAgentWait_at_own h3' (Bool.eq_false_iff.mpr hms)
    try simp only [hms, Bool.false_eq_true, ↓reduceIte]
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
        refine (fun {X : Stepping} (hX : Ok s e s.applied X) =>
          (ok_update hX hX.lines : Ok s e s.applied { X with carry := [] })) ?_
        refine Ok.enterReady (Pending.of_ok (ok_update ?_ ?_)) ?_ ?_ ?_
        · exact Ok.holdsStart (ok_update (Ok.removeAgentWait (ok_startClose hb rfl ⟨rfl, rfl, w', hn', hstw⟩))
            (C5Frames.lines_putTask hb.lines hlink)) hlink
        · exact (Ok.holdsStart (ok_update (Ok.removeAgentWait (ok_startClose hb rfl ⟨rfl, rfl, w', hn', hstw⟩))
            (C5Frames.lines_putTask hb.lines hlink)) hlink).lines
        · exact C5Frames.linked_getD (Ok.holdsStart (ok_update (Ok.removeAgentWait
            (ok_startClose hb rfl ⟨rfl, rfl, w', hn', hstw⟩)) (C5Frames.lines_putTask hb.lines hlink)) hlink).lines _
        · simp only [stepAt, hl, ha]
        · unfold MergeEntered
          intro _
          rw [hi, ha]
          dsimp only
          rw [hid, hplace]
          refine Or.inl (Or.inr (Or.inr (Or.inl ⟨?_, _, hwin, hep, rfl, rfl⟩)))
          rcases hstart' _ _ hep h4 with ⟨hk, -⟩ | ⟨hk, hp, -, -⟩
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
        AttestWaitCause s e o ∨
        (∃ g ∈ tail, g.kind = EffectAwaitAgent ∧ g.owe.task = o.task ∧ g.owe.place = o.place ∧
          MergeEntered s e o.task o.place ∧ C5Frames.RoleNamed s o.task o.place g.owe.role ∧
          ∃ t ∈ s.tasks, t.id = o.task ∧ grouped (memberView t o.place) = true) ∨
        AcceptanceMemberEntry s e o.task o.place) ∨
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
          rcases hcauses with ⟨g, hg, hr⟩ | ⟨⟨⟨g, hg, hr⟩, hmg⟩, hen⟩ | hb | ha | ⟨g, hg, hr⟩ | hac
          · exact Or.inl ⟨g, hT g hg, hr⟩
          · exact Or.inr (Or.inl ⟨⟨⟨g, hT g hg, hr⟩, hmg⟩, hen⟩)
          · exact Or.inr (Or.inr (Or.inl hb))
          · exact Or.inr (Or.inr (Or.inr (Or.inl ha)))
          · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨g, hT g hg, hr⟩))))
          · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hac)))))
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
    refine Or.inl ⟨rfl, Or.inr (Or.inr (Or.inr (Or.inl ⟨?_, ?_⟩)))⟩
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
    groupReports := start.groupReports, fresh := start.fresh }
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

/-- A member's entry whose agent is busy (`enterMember`): the owed tasks of its exact place are withdrawn, the
member's own held starts are withdrawn (`mootAgentMember`), and `await_agent` holds its start at its place, with its
`Open`. The stepping it starts from may be pending on held starts of its task that its group's entry withdrew
(`enterGroup`): that `await_agent` enters the task again, at the member's place, and answers for them. -/
theorem ok_moot_waitMember {st q : Stepping} {m : Owed → Bool} {t : Task} {p : Int64} {step : LineStep}
    {start : Owe} {since : Core.Time} (h : Pending s e A t.id Core.EntrySuperseded st)
    (hm : ∀ o, m o = true → o.task = t.id ∧ o.place = p)
    (hent : MergeEntered s e t.id p) (hrole : C5Frames.RoleNamed s t.id p step.role)
    (hgrp : ∃ u ∈ s.tasks, u.id = t.id ∧ grouped (memberView u p) = true)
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
    groupReports := start.groupReports, fresh := start.fresh }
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
    obtain ⟨h1, h2⟩ := hm x hmx
    refine Or.inl ⟨rfl, Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_))))⟩
    rw [h1, h2]
    exact ⟨held, List.mem_append_right _ List.mem_cons_self, rfl, rfl, rfl, hent, hrole, hgrp⟩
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
  let agents (x : Stepping) := Classical.choose (forgetRunningAgent_eq x t.id)
  have forget_frame (x : Stepping) : Workflow.forgetRunningAgent x t.id = { x with s.runningAgents := agents x } :=
    Classical.choose_spec (forgetRunningAgent_eq x t.id)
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
    (WaitersFrom.of_eq (by by_cases hn : ended.kind = "" <;> simp [takeMerge, forget_frame, tellEnded, emit_eq, mootOwed_eq, hn]))
    (by by_cases hn : ended.kind = "" <;> simp [takeMerge, forget_frame, tellEnded, emit_eq, mootOwed_eq, hn, h.generation])
    (by by_cases hn : ended.kind = "" <;> simp [takeMerge, forget_frame, tellEnded, emit_eq, mootOwed_eq, hn, h.settings])
  · by_cases hn : ended.kind = "" <;> simp [takeMerge, forget_frame, tellEnded, emit_eq, mootOwed_eq, hn, h.issue]
  · by_cases hn : ended.kind = "" <;> simp [takeMerge, forget_frame, tellEnded, emit_eq, mootOwed_eq, hn, h.owner]
  · by_cases hn : ended.kind = "" <;> simp [takeMerge, forget_frame, tellEnded, emit_eq, mootOwed_eq, hn, h.applied]
  · by_cases hn : ended.kind = "" <;>
      simp [takeMerge, forget_frame, tellEnded, emit_eq, mootOwed_eq, pre, tail, notice, merge, hn, List.append_assoc]
  · intro o ho
    by_cases hn : ended.kind = "" <;>
      simp [takeMerge, forget_frame, tellEnded, emit_eq, mootOwed_eq, hn] at ho <;> exact Or.inl ho.1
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
      simpa [takeMerge, forget_frame, tellEnded, emit_eq, mootOwed_eq, hn] using
        (C5Frames.lines_putTask h.lines (C5Frames.linked_of_fields ht rfl rfl) :
          C5Frames.LinesFrom s (putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with state := TaskVerifying }))
  · by_cases hn : ended.kind = "" <;> simp [takeMerge, forget_frame, tellEnded, emit_eq, mootOwed_eq, hn, h.pull]

theorem id_pure {α : Type} (x : α) : (pure x : Id α) = x := rfl

theorem id_run {α : Type} (x : Id α) : Id.run x = x := rfl

/-- The verifying hold changes the task's wait and reservation, but opens, closes and withdraws no obligation. -/
theorem Ok.waitVerifying {st : Stepping} {ti : Nat} (h : Ok s e A st) : Ok s e A (waitVerifying st ti) := by
  rcases waitVerifying_cases st ti with he | ⟨-, he⟩ <;> rw [he]
  · exact h
  · exact ok_update h (C5Frames.lines_putTask h.lines
      (C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl))

/-- The settle pass's rejoin of a task that implements nothing, at an event that runs that pass with attestation on
(`hev`, `ha`, `hl`): its join answers for the task's withdrawn owed work. -/
theorem Ok.rejoinAttester {st : Stepping} {ti : Nat} {c : Bool} (h : Ok s e A st)
    (hev : e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventSettle ∨ e.kind = EventSignOff)
    (ha : s.attests = true)
    (hl : s.lingers = false) : Ok s e A (rejoinAttester st ti c) := by
  unfold Workflow.rejoinAttester
  simp only [Id.run_pure, Id.run_bind, id_pure, id_run, clearRejoinedRound_eq]
  split
  · exact h
  · rename_i hg
    split
    · exact Ok.waitVerifying h
    have hg' : implements (st.s.tasks.getD ti default) = false ∧
        (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).2 = true := by
      revert hg
      cases implements (st.s.tasks.getD ti default) <;>
        cases (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).2 <;> simp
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

/-- An effect without the failed input its `owe_task` may carry, nor the place of the step an owner's sign-off accepted
(`Owe.accepted`): what C5 reads of it. -/
def strip (f : Effect) : Effect := { f with owe.failed := default, owe.accepted := 0 }

theorem strip_unaccepted (f : Effect) : strip (unaccepted f) = strip f := rfl

/-- Two lists that read the same but for the accepted place read the same up to `strip`. -/
theorem strip_of_unaccepted {l l' : List Effect} (h : l.map unaccepted = l'.map unaccepted) :
    l.map strip = l'.map strip := by
  have h' := congrArg (List.map strip) h
  rw [List.map_map, List.map_map] at h'
  have e : ∀ m : List Effect, m.map (strip ∘ unaccepted) = m.map strip := fun m =>
    List.map_congr_left fun f _ => strip_unaccepted f
  rw [e, e] at h'
  exact h'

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
  · exact Or.inr ⟨word, hw.imp (·.strip hm) id, hg⟩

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
      rcases hw with ⟨g, hg, hr⟩ | hmt | hb | ha | ⟨g, hg, hk, ht, hp, he, hr, hgrp⟩ | hfixed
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
      · exact Or.inr (Or.inr (Or.inl hb))
      · exact Or.inr (Or.inr (Or.inr (Or.inl ha)))
      · obtain ⟨g', hg', hs⟩ := mem_strip hm hg
        refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨g', hg', (congrArg (·.kind) hs).trans hk,
          (congrArg (·.owe.task) hs).trans ht, (congrArg (·.owe.place) hs).trans hp, he, ?_, hgrp⟩))))
        rw [show g'.owe.role = g.owe.role from congrArg (·.owe.role) hs]
        exact hr
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr hfixed))))
    · obtain ⟨g', hg', he⟩ := mem_strip hm hg
      have hev' : RunEndEvent s e g' := by
        have hFields := congrArg Effect.step (show Workflow.strip g' = Workflow.strip g from he)
        have hs : g'.step = g.step := hFields
        unfold RunEndEvent JoinedEntryRetires at hev ⊢
        rw [hs]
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

/-- The sign-off's mark of the accepted place keeps every effect up to `strip`, so it keeps `Ok`. -/
theorem ok_markAccepted {x : Stepping} {n : Nat} {id : String} {a : Int64} (h : Ok s e A x) :
    Ok s e A { x with effects := markAccepted x.effects n id a } :=
  ok_of_strip h (markAccepted_map strip (fun _ => rfl) x.effects n id a).symm

/-- The sign-off's move (`acceptedMove`) keeps `Ok`. -/
theorem Ok.acceptedMove {x : Stepping} {p : Phase} {t : Task} {n : Nat} (h : Ok s e A x) :
    Ok s e A (acceptedMove p t n x) := by
  rcases acceptedMove_cases p t n x with he | ⟨-, he⟩ <;> rw [he]
  · exact h
  · exact ok_markAccepted h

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
    (c : Handoff) (n : Notice) (failed : FailedInput) {fresh : Bool} :
    (enterReady st t step claim mb c reason n true failed fresh).s.agentWaiters = st.s.agentWaiters := by
  have hforget (x : Stepping) : (Workflow.forgetRunningAgent x t.id).s.agentWaiters = x.s.agentWaiters := by
    obtain ⟨_, h⟩ := forgetRunningAgent_eq x t.id
    rw [h]
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2,
    Workflow.enterReady, Workflow.takeMerge, Workflow.rememberRunningAgent, Bool.not_true, Bool.false_eq_true,
    ↓reduceIte, Id.run]
  repeat' (first | split | rfl | simp only [emit, tellEnded, owe_eq, mootOwed_eq, hforget])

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
    {carried : Handoff} {ended : Notice} {failed : FailedInput} {fresh : Bool}
    (h : Pending s e A t.id Core.EntrySuperseded st)
    (ht : C5Frames.Linked s t) (hstep : step = (stepAt t t.«at»).1) (hent : MergeEntered s e t.id t.«at») :
    Ok s e A (enterReady st t step claim movedBack carried reason ended fromAgent failed fresh) := by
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

private theorem linked_grouped_member {t : Task} {p : Int64} (ht : C5Frames.Linked s t)
    (hgrp : grouped (memberView t p) = true) :
    ∃ u ∈ s.tasks, u.id = t.id ∧ u.line = t.line ∧ grouped (memberView u p) = true := by
  rcases ht with ⟨hl, -⟩ | ⟨u, hu, hid, hline, -, -⟩
  · have hline : ∀ l ∈ (memberView t p).line, l.together = false := by change ∀ l ∈ t.line, _; simp [hl]
    exact absurd hgrp (by rw [grouped_no_joins _ hline]; decide)
  · exact ⟨u, hu, hid, hline, (grouped_congr (u := memberView u p) (t := memberView t p) hline rfl).trans hgrp⟩

private theorem linked_acceptanceMemberEntry {t : Task} {p : Int64} (ht : C5Frames.Linked s t)
    (hgrp : grouped (memberView t p) = true) (hA : (stepAt t p).1.phase = Accepting)
    (he : MergeEntered s e t.id p) : AcceptanceMemberEntry s e t.id p := by
  obtain ⟨u, hu, hi, hl, hg⟩ := linked_grouped_member ht hgrp
  exact ⟨u, hu, hi, hg, by rw [Workflow.stepAt_congr hl]; exact hA, he⟩

private theorem acceptanceMoot_start {x : Stepping} {task : String} {p : Int64} {F : List Effect} {f : Effect}
    (hi : x.s.issue = s.issue) (hg : x.s.generation = s.generation)
    (hw : ∀ w ∈ x.s.agentWaiters, w.episode = 0 ∨ StartOpen s x.effects w)
    (hF : ∀ g ∈ x.effects, g ∈ F) (ha : AcceptanceMemberEntry s e task p)
    (hm : WaitsMoot x (fun w => w.task == task && w.place == p) Core.EntrySuperseded f.moot) :
    StartMootOK s e F f := by
  obtain ⟨w, hwm, hkey, hep, hfm⟩ := hm
  simp only [Bool.and_eq_true, beq_iff_eq] at hkey
  rcases hw w hwm with hz | ho
  · exact absurd hz hep
  obtain ⟨w', hn, hs⟩ := open_names hF hep ho
  refine ⟨by rw [hfm], w', ?_, ?_⟩
  · rw [hfm]
    simpa only [agentWaitSubject, startSubject, hi] using hn
  · rw [hfm]
    refine Or.inr ⟨Core.EntrySuperseded, Or.inr ⟨rfl, Or.inl ?_⟩, ?_⟩
    · rw [hs.2.1, hs.2.2.1, hkey.1, hkey.2]
      exact ha
    · simp only [hs.2.2.2.2, hg]
      by_cases hgen : w.generation = s.generation
      · exact Or.inl ⟨hgen, by simp [hgen]⟩
      · exact Or.inr ⟨hgen, by simp [hgen]⟩

private theorem Pending.acceptingWaits {x : Stepping} {task : String} {p : Int64}
    (h : Pending s e A task Core.EntrySuperseded x) (ha : AcceptanceMemberEntry s e task p) :
    Pending s e A task Core.EntrySuperseded (Workflow.mootAgentMember x task p Core.EntrySuperseded) := by
  have hx := startMoots_mootAgentWaits x (fun w => w.task == task && w.place == p) Core.EntrySuperseded
  obtain ⟨l₂, he₂, hk₂⟩ := hx.effects
  have hF : ∀ g ∈ x.effects, g ∈ (Workflow.mootAgentMember x task p Core.EntrySuperseded).effects := by
    intro g hg
    change g ∈ (mootAgentWaits x _ Core.EntrySuperseded).effects
    rw [he₂]
    exact List.mem_append_left _ hg
  have hM f (hf : f ∈ l₂) := acceptanceMoot_start h.issue h.generation h.waiters hF ha (hk₂ f hf).2
  obtain ⟨a, hOk, hm⟩ := h
  obtain ⟨l₁, he₁, hk₁⟩ := hm.effects
  refine ⟨a, hOk, hx.issue.trans hm.issue, hx.owner.trans hm.owner, hx.applied.trans hm.applied, ?_,
    hx.tasks.trans hm.tasks, hx.pull.trans hm.pull, hx.generation.trans hm.generation,
    fun w hw => hm.waiters w (hx.waiters w hw), ⟨l₁ ++ l₂, ?_, ?_⟩,
    ⟨hx.settings.1.trans hm.settings.1, hx.settings.2.trans hm.settings.2⟩⟩
  · intro o ho
    apply hm.owed o
    change o ∈ (mootAgentWaits x _ Core.EntrySuperseded).s.owed at ho
    rwa [hx.owed] at ho
  · change (mootAgentWaits x _ Core.EntrySuperseded).effects = _
    rw [he₂, he₁, List.append_assoc]
  · intro f hf
    rcases List.mem_append.mp hf with hf | hf
    · exact (hk₁ f hf).imp id (·.imp id fun ⟨hk, hmo⟩ => ⟨hk, hmo.mono hF⟩)
    · exact Or.inr (Or.inr ⟨(hk₂ f hf).1, Or.inr (hM f hf)⟩)

private theorem Ok.acceptingWaits {x : Stepping} {task : String} {p : Int64}
    (h : Ok s e A x) (ha : AcceptanceMemberEntry s e task p) :
    Ok s e A (Workflow.mootAgentMember x task p Core.EntrySuperseded) := by
  have hx := startMoots_mootAgentWaits x (fun w => w.task == task && w.place == p) Core.EntrySuperseded
  obtain ⟨_, he, _⟩ := hx.effects
  refine h.startMoots hx fun f _ hf => acceptanceMoot_start h.issue h.generation h.waiters ?_ ha hf
  intro g hg
  change g ∈ (mootAgentWaits x (fun w => w.task == task && w.place == p) Core.EntrySuperseded).effects
  rw [he]
  exact List.mem_append_left _ hg

private theorem Pending.acceptingOwed {x : Stepping} {task : String} {p : Int64}
    (h : Pending s e A task Core.EntrySuperseded x) (ha : AcceptanceMemberEntry s e task p) :
    Pending s e A task Core.EntrySuperseded
      (mootOwed x (fun o => o.task == task && o.place == p) Core.EntrySuperseded) := by
  let mask := fun o : Owed => o.task == task && o.place == p
  let block := emitted (mootOf x.s.issue Core.EntrySuperseded) x.s.lastEffect (x.s.owed.filter mask)
  obtain ⟨a, hOk, hM⟩ := h
  obtain ⟨l, he, hk⟩ := hM.effects
  rw [mootOwed_eq]
  refine ⟨a, hOk, hM.issue, hM.owner, hM.applied, fun o ho => hM.owed o (List.mem_filter.mp ho).1,
    hM.tasks, hM.pull, hM.generation, hM.waiters, ⟨l ++ block, ?_, ?_⟩, hM.settings⟩
  · change x.effects ++ block = _
    rw [he, List.append_assoc]
  · intro f hf
    change f ∈ l ++ block at hf
    have hF : ∀ g ∈ x.effects, g ∈ x.effects ++ block := fun g hg => List.mem_append_left _ hg
    rcases List.mem_append.mp hf with hf | hf
    · exact (hk f hf).imp id (·.imp id fun ⟨hk, hm⟩ => ⟨hk, hm.mono hF⟩)
    · obtain ⟨o, ho, hfo⟩ := mem_emitted hf
      obtain ⟨how, hkey⟩ := List.mem_filter.mp ho
      change (o.task == task && o.place == p) = true at hkey
      simp only [Bool.and_eq_true, beq_iff_eq] at hkey
      have hseen : o ∈ s.owed ∨ OwedBy (x.effects ++ block) o :=
        (hOk.owed o (hM.owed o how)).imp id fun ⟨g, hg, rest⟩ =>
          ⟨g, hF g (by rw [he]; exact List.mem_append_left _ hg), rest⟩
      refine Or.inr (Or.inr ⟨(mem_emitted_moot hf).1, Or.inl ⟨o, hseen, ?_, ?_⟩⟩)
      · rw [hfo]
        simp only [mootOf, hM.issue, hOk.issue]
      · rw [hfo]
        refine Or.inl ⟨rfl, Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_)))))⟩
        rw [hkey.1, hkey.2]
        exact ha

private theorem Ok.acceptingOwed {x : Stepping} {task : String} {p : Int64}
    (h : Ok s e A x) (ha : AcceptanceMemberEntry s e task p) :
    Ok s e A (mootOwed x (fun o => o.task == task && o.place == p) Core.EntrySuperseded) := by
  refine ok_of_block (m := fun o => o.task == task && o.place == p) (by_ := Core.EntrySuperseded)
    (tail := []) h ?_ ?_ ?_ ?_ ?_ trivial (by simp) ?_ ?_ ?_ ?_ ?_ ?_
  · simpa only [mootOwed_eq] using h.issue
  · simpa only [mootOwed_eq] using h.owner
  · simpa only [mootOwed_eq] using h.applied
  · simp only [mootOwed_eq, List.append_nil]
  · intro o ho
    simp only [mootOwed_eq, List.mem_filter] at ho
    exact Or.inl ho.1
  · intro o _ ho
    simp only [Bool.and_eq_true, beq_iff_eq] at ho
    refine Or.inl ⟨rfl, Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ?_))))⟩
    rw [ho.1, ho.2]
    exact ha
  · simpa only [mootOwed_eq] using h.lines
  · simpa only [mootOwed_eq] using h.pull
  · exact WaitersFrom.of_eq (by rw [mootOwed_eq])
  · simpa only [mootOwed_eq] using h.generation
  · simpa only [mootOwed_eq] using h.settings

/-- A member's entry (`enterMember`) that is no acceptance step, from a stepping pending on its task's held starts
that its group's entry withdrew: the member owes or holds its start at its own place, which answers for them. -/
theorem Ok.enterMember_of_pending {st : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff}
    {reason : String} {told : Notice} {fa : Bool} {fd : FailedInput} {fresh : Bool}
    (h : Pending s e A t.id Core.EntrySuperseded st)
    (ht : C5Frames.Linked s t) (hgrp : grouped (memberView t p) = true)
    (hent : MergeEntered s e t.id p) (hA : (stepAt t p).1.phase ≠ Accepting) :
    Ok s e A (enterMember st t p mb c reason told fa fd fresh) := by
  unfold Workflow.enterMember
  simp only [Id.run]
  split
  · next hc => exact absurd (by simpa using hc) hA
  · repeat' ok_entry_step
    all_goals first
      | exact hent
      | exact ht
      | exact h
      | (obtain ⟨u, hu, hi, _, hg⟩ := linked_grouped_member ht hgrp; exact ⟨u, hu, hi, hg⟩)

/-- Acceptance supersedes both starts at the member's key before deciding whether it needs its synthetic run. -/
theorem Pending.enterMember_accepting {st : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff}
    {reason : String} {told : Notice} {fa : Bool} {fd : FailedInput} {fresh : Bool}
    (h : Pending s e A t.id Core.EntrySuperseded st)
    (ht : C5Frames.Linked s t) (hgrp : grouped (memberView t p) = true)
    (hent : MergeEntered s e t.id p) (hA : (stepAt t p).1.phase = Accepting) :
    Pending s e A t.id Core.EntrySuperseded (enterMember st t p mb c reason told fa fd fresh) := by
  have ha := linked_acceptanceMemberEntry ht hgrp hA hent
  have hB := (h.acceptingWaits ha).acceptingOwed ha
  unfold Workflow.enterMember
  simp only [Id.run]
  split
  · split
    · exact Pending.tellEnded hB
    · exact Pending.emit (Pending.tellEnded (pending_update (hB.clearSignOff (memberView t p)))) (quiet_of rfl)
  · next hc => exact absurd (by simp [hA]) hc

/-- A member's entry from an `Ok` stepping. -/
theorem Ok.enterMember {st : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff} {reason : String}
    {told : Notice} {fa : Bool} {fd : FailedInput} {fresh : Bool} (h : Ok s e A st) (ht : C5Frames.Linked s t)
    (hgrp : grouped (memberView t p) = true) (hent : MergeEntered s e t.id p) :
    Ok s e A (enterMember st t p mb c reason told fa fd fresh) := by
  by_cases hA : (stepAt t p).1.phase = Accepting
  · have ha := linked_acceptanceMemberEntry ht hgrp hA hent
    have hB := (h.acceptingWaits ha).acceptingOwed ha
    unfold Workflow.enterMember
    simp only [Id.run]
    split
    · split
      · exact Ok.tellEnded hB
      · have hc := Ok.clearSignOff (t := memberView t p) hB
        exact ok_emit' (Ok.tellEnded (ok_update hc hc.lines)) rfl
    · next hc => exact absurd (by simp [hA]) hc
  · exact Ok.enterMember_of_pending (Pending.of_ok h) ht hgrp hent hA

theorem Ok.enterMembers {t : Task} {mb : Bool} {c : Handoff} {reason : String} {fresh : Bool}
    (ht : C5Frames.Linked s t) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), Ok s e A st →
      (∀ p ∈ ps, grouped (memberView t p) = true) → (∀ p ∈ ps, MergeEntered s e t.id p) →
      Ok s e A (enterMembers st t mb c reason ps told fresh)
  | [], _, _, h, _, _ => h
  | p :: ps, st, told, h, hg, hent => by
    simp only [Workflow.enterMembers]
    exact Ok.enterMembers ht ps _ default (Ok.enterMember h ht (hg p List.mem_cons_self) (hent p List.mem_cons_self))
      (fun q hq => hg q (List.mem_cons_of_mem _ hq))
      (fun q hq => hent q (List.mem_cons_of_mem _ hq))

/-- A group's members from a stepping pending on its task's held starts, one of them no acceptance step: that member
owes or holds its start, which answers for the withdrawals. -/
theorem Ok.enterMembers_of_pending {t : Task} {mb : Bool} {c : Handoff} {reason : String} {fresh : Bool}
    (ht : C5Frames.Linked s t) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), Pending s e A t.id Core.EntrySuperseded st →
      (∀ p ∈ ps, grouped (memberView t p) = true) →
      (∀ p ∈ ps, MergeEntered s e t.id p) → (∃ p ∈ ps, (stepAt t p).1.phase ≠ Accepting) →
      Ok s e A (Workflow.enterMembers st t mb c reason ps told fresh)
  | [], _, _, _, _, _, hx => by
    obtain ⟨p, hp, -⟩ := hx
    cases hp
  | p :: ps, st, told, h, hg, hent, hx => by
    simp only [Workflow.enterMembers]
    by_cases hA : (stepAt t p).1.phase = Accepting
    · refine Ok.enterMembers_of_pending ht ps _ default
        (Pending.enterMember_accepting h ht (hg p List.mem_cons_self) (hent p List.mem_cons_self) hA)
        (fun q hq => hg q (List.mem_cons_of_mem _ hq))
        (fun q hq => hent q (List.mem_cons_of_mem _ hq)) ?_
      obtain ⟨q, hq, hqA⟩ := hx
      rcases List.mem_cons.mp hq with rfl | hq
      · exact absurd hA hqA
      · exact ⟨q, hq, hqA⟩
    · exact Ok.enterMembers ht ps _ default
        (Ok.enterMember_of_pending h ht (hg p List.mem_cons_self) (hent p List.mem_cons_self) hA)
        (fun q hq => hg q (List.mem_cons_of_mem _ hq))
        (fun q hq => hent q (List.mem_cons_of_mem _ hq))

/-- A group's members, every one an acceptance step: what was pending stays pending. -/
theorem Pending.enterMembers_accepting {t : Task} {mb : Bool} {c : Handoff} {reason : String} {fresh : Bool}
    (ht : C5Frames.Linked s t) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), Pending s e A t.id Core.EntrySuperseded st →
      (∀ p ∈ ps, grouped (memberView t p) = true) → (∀ p ∈ ps, MergeEntered s e t.id p) →
      (∀ p ∈ ps, (stepAt t p).1.phase = Accepting) →
      Pending s e A t.id Core.EntrySuperseded (enterMembers st t mb c reason ps told fresh)
  | [], _, _, h, _, _, _ => h
  | p :: ps, st, told, h, hg, hent, hA => by
    simp only [Workflow.enterMembers]
    exact Pending.enterMembers_accepting ht ps _ default
      (Pending.enterMember_accepting h ht (hg p List.mem_cons_self) (hent p List.mem_cons_self)
        (hA p List.mem_cons_self))
      (fun q hq => hg q (List.mem_cons_of_mem _ hq))
      (fun q hq => hent q (List.mem_cons_of_mem _ hq))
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

/-- The `end_step` a settle emits for a run it ends, `stopped`. -/
def runEnd (r : OpenRun) : Effect :=
  { (default : Effect) with
    kind := EffectEndStep
    step := { (default : StepRecord) with
      task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry,
      result := ResultStopped, generation := r.generation } }

/-- The end of one run at an event that ends it (`RunEndEvent`: a settle, or a group's settle that runs a member
again): each task still owed for it withdrawn as run end, then its `end_step`. -/
theorem ok_endRun {st : Stepping} {r : OpenRun} (h : Ok s e A st)
    (he : RunEndEvent s e (runEnd r)) (hr : r.entry > 0) :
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
      hmo.1.1.symm, hmo.1.2.symm, hmo.2.symm, he⟩)
  case hlines =>
    simp only [emit_eq, mootOwed_eq]
    exact h.lines

theorem ok_setOpenRuns {x : Stepping} {l : List OpenRun} (h : Ok s e A x) :
    Ok s e A { x with s.openRuns := l } :=
  ⟨h.issue, h.owner, h.applied, h.good, h.owed, h.lines, h.pull, h.waiters, h.generation, h.settings⟩

theorem Ok.endRunStopped {st : Stepping} {r : OpenRun} (h : Ok s e A st) (he : RunEndEvent s e (runEnd r)) :
    Ok s e A (endRunStopped st r) := by
  unfold Workflow.endRunStopped
  dsimp only
  split
  · exact ok_endRun h he (by assumption)
  · exact ok_emit' (f := runEnd r) h (by rfl)

private theorem Ok.endGroupEntryRuns {st : Stepping} {t : Task} {last : Int64} (h : Ok s e A st)
    (hc : ∀ r ∈ st.s.openRuns, r.generation = st.s.generation →
      r.task = t.id → groupStart t ≤ r.place → r.place ≤ last → RunEndEvent s e (runEnd r)) :
    Ok s e A (endGroupEntryRuns st t last) := by
  have walk : ∀ (rs : List OpenRun) (x : Stepping), Ok s e A x →
      (∀ r ∈ rs, RunEndEvent s e (runEnd r)) →
      Ok s e A (rs.foldl (endUnnamedGroupRun st.effects.length) x) := by
    intro rs
    induction rs with
    | nil => exact fun _ h _ => h
    | cons r rs ih =>
      intro x hx hs
      have hr := hs r List.mem_cons_self
      have hstep : Ok s e A (endUnnamedGroupRun st.effects.length x r) := by
        unfold endUnnamedGroupRun
        split
        · exact hx
        · exact Ok.endRunStopped hx hr
      exact ih _ hstep fun q hq => hs q (List.mem_cons_of_mem _ hq)
  unfold Workflow.endGroupEntryRuns
  dsimp only
  apply ok_setOpenRuns
  refine walk _ st h fun r hr => ?_
  have hr' := (List.mem_filter.1 hr).2
  simp only [Bool.and_eq_true, beq_iff_eq, decide_eq_true_eq] at hr'
  exact hc r (List.mem_filter.1 hr).1 hr'.1.1.2 hr'.1.1.1 hr'.1.2 hr'.2

private theorem entry_runEnd {t : Task} {r : OpenRun}
    (ht : C5Frames.Linked s t) (hg : grouped t = true) (hent : MergeEntered s e t.id t.«at»)
    (he : e.kind = EventReport ∨ e.kind = EventPullRequest ∨ e.kind = EventSettle)
    (hr : r.task = t.id) (hle : groupStart t ≤ r.place) (hge : r.place ≤ (groupOf t).getLastD t.«at») :
    RunEndEvent s e (runEnd r) := by
  by_cases hs : e.kind = EventSettle
  · exact Or.inl hs
  have hkind : e.kind = EventReport ∨ e.kind = EventPullRequest :=
    he.elim Or.inl fun hp => Or.inr (hp.resolve_right hs)
  refine Or.inr (Or.inr (Or.inl ⟨hkind, Or.inr ?_⟩))
  rcases ht with ⟨hl, _⟩ | ⟨o, ho, hid, hl, _, _⟩
  · have hno : grouped t = false := grouped_no_joins t (by rw [hl]; simp)
    rw [hno] at hg
    contradiction
  · refine ⟨o, ho, hid.trans hr.symm, t.«at», by rw [hid]; exact hent, ?_, ?_, ?_⟩
    · rw [grouped_congr (u := memberView o t.«at») (t := t) hl rfl]; exact hg
    · rw [groupStart_congr (u := memberView o t.«at») (t := t) hl rfl]; exact hle
    · rw [groupOf_congr (u := memberView o t.«at») (t := t) hl rfl]; exact hge

private theorem joinedEntryRetires_runEnd {original destination : Task} {r : OpenRun}
    (hid : original.id = destination.id) (hline : original.line = destination.line)
    (hg : grouped destination = true) (htask : r.task = destination.id) (hstart : groupStart destination ≤ r.place)
    (hlast : r.place ≤ (groupOf destination).getLastD destination.«at»)
    (hmem : r ∈ s.openRuns) (hgen : r.generation = s.generation) :
    JoinedEntryRetires s original destination.«at» (runEnd r) := by
  let u := memberView original destination.«at»
  have hl : u.line = destination.line := hline
  have hat : u.«at» = destination.«at» := rfl
  refine ⟨hid.trans htask.symm, ?_, ?_, ?_, ?_, r, hmem, hgen, ?_, rfl, rfl⟩
  · rw [isStepPlace_congr (u := u) (t := destination) hl]
    exact isStepPlace_of_grouped hg
  · rw [grouped_congr (u := u) (t := destination) hl hat]
    exact hg
  · rw [groupStart_congr (u := u) (t := destination) hl hat]
    exact hstart
  · rw [groupOf_congr (u := u) (t := destination) hl hat]
    exact hlast
  · simp only [runEnd, namesRun, beq_self_eq_true, Bool.and_true]

private theorem entry_runEnd_signOff {t : Task} {r : OpenRun} (he : e.kind = EventSignOff)
    (hadmit : ∃ (i : Nat) (signed : Task), s.tasks[i]? = some signed ∧
      signOffJudged s e.signOffTask = ("", "", i))
    (ht : C5Frames.Linked s t) (hg : grouped t = true) (hent : MergeEntered s e t.id t.«at»)
    (hr : r.task = t.id) (hle : groupStart t ≤ r.place) (hge : r.place ≤ (groupOf t).getLastD t.«at»)
    (hmem : r ∈ s.openRuns) (hgen : r.generation = s.generation) :
    RunEndEvent s e (runEnd r) := by
  obtain ⟨i, signed, hget, hjudge⟩ := hadmit
  rcases ht with ⟨hl, -⟩ | ⟨original, ho, hid, hl, -, -⟩
  · have hno := grouped_no_joins t (by rw [hl]; simp)
    rw [hno] at hg
    contradiction
  refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, i, signed, hget, hjudge, original, ho, t.«at»,
    Or.inl (by rw [hid]; exact hent), joinedEntryRetires_runEnd hid hl hg hr hle hge hmem hgen⟩))))

private abbrev EntryRunEnds (s : State) (e : Event) (st : Stepping) (t : Task) : Prop :=
  ∀ r ∈ st.s.openRuns, r.generation = st.s.generation → r.task = t.id →
    groupStart t ≤ r.place → r.place ≤ (groupOf t).getLastD t.«at» → RunEndEvent s e (runEnd r)

/-- A group's entry from an `Ok` stepping, the event entering each member: the task's held starts withdrawn first
are answered by a member that owes or holds its start, or, where every member is an acceptance step, by the entry at
that group of acceptance steps (`AcceptanceGroupEntry`). -/
theorem Ok.enterGroup {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    {fresh : Bool} (h : Ok s e A st) (ht : C5Frames.Linked s t) (hent : MembersEntered s e t)
    (hg : grouped t = true) (hret : EntryRunEnds s e st t)
    (hacc : (∀ p ∈ groupOf t, (stepAt t p).1.phase = Accepting) → AcceptanceGroupEntry s e t.id) :
    Ok s e A (enterGroup st t mb c reason n fresh) := by
  have ht' : C5Frames.Linked s { t with groupTaken := [], groupReturnTo := 0 } := C5Frames.linked_of_fields ht rfl rfl
  let B := Workflow.endGroupEntryRuns st t ((groupOf t).getLastD t.«at»)
  have hB : Ok s e A B := h.endGroupEntryRuns hret
  have hX : Ok s e A { B with
      s.tasks := putTask B.s.tasks (taskIndex B.s.tasks t.id).1 { t with groupTaken := [], groupReturnTo := 0 } } :=
    ok_update hB (C5Frames.lines_putTask hB.lines ht')
  have hP := Pending.mootAgentTask (task := t.id) (by_ := Core.EntrySuperseded) hX
  have hmembers (p : Int64) (hp : p ∈ groupOf t) :
      grouped (memberView { t with groupTaken := [], groupReturnTo := 0 } p) = true :=
    (grouped_congr (u := memberView { t with groupTaken := [], groupReturnTo := 0 } p)
      (t := memberView t p) rfl rfl).trans (HandGroup.grouped_member (isStepPlace_of_grouped hg) hg hp)
  unfold Workflow.enterGroup
  dsimp only
  by_cases hall : ∀ p ∈ groupOf t, (stepAt t p).1.phase = Accepting
  · refine Pending.ok (Pending.enterMembers_accepting ht' _ _ _ hP hmembers hent hall)
      ⟨rfl, Or.inr (Or.inr (Or.inr (hacc hall)))⟩
  · obtain ⟨p, hp, hpA⟩ : ∃ p ∈ groupOf t, (stepAt t p).1.phase ≠ Accepting :=
      Classical.byContradiction fun hno => hall fun p hp =>
        Classical.byContradiction fun hne => hno ⟨p, hp, hne⟩
    exact Ok.enterMembers_of_pending ht' _ _ _ hP hmembers hent ⟨p, hp, hpA⟩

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

private theorem holdsStart_clearSignOff_tasks (st : Stepping) (t : Task) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (hfree : (holdsStart (clearSignOff st t) t mb c reason n).1 = false) :
    (holdsStart (clearSignOff st t) t mb c reason n).2.s.tasks = (holdsStart st t mb c reason n).2.s.tasks := by
  obtain ⟨rows, h⟩ := clearSignOff_eq st t
  rw [h] at hfree ⊢
  have hr : retroHoldOf { st.s with rows := rows } t = retroHoldOf st.s t := rfl
  have hc : childrenHold { st with s.rows := rows } t n.phase = childrenHold st t n.phase := rfl
  rcases hp : retroHoldOf st.s t with ⟨hold, ok⟩
  cases ok
  · cases hc' : childrenHold st t n.phase
    · simp only [holdsStart, Id.run, hr, hc, hp, hc', Bool.false_eq_true, ↓reduceIte]
      split <;> rfl
    · simp only [holdsStart, Id.run, hr, hc, hp, hc', Bool.false_eq_true, ↓reduceIte] at hfree
      exact Bool.noConfusion hfree
  · simp only [holdsStart, Id.run, hr, hp, ↓reduceIte] at hfree
    exact Bool.noConfusion hfree

private abbrev EntryRetirement (s : State) (e : Event) (A : List Applied) (st : Stepping)
    (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String) (ended : Notice) : Prop :=
  let P := Workflow.holdsStart (clearSignOff (Workflow.forgetRunningAgent st t.id) t) t movedBack carried reason ended
  let B := P.2
  let U := B.s.tasks.getD (taskIndex B.s.tasks t.id).1 default
  P.1 = false → Ok s e A B → grouped U = true → MergeEntered s e U.id U.«at» → EntryRunEnds s e B U

set_option maxHeartbeats 10000000 in
/-- In a joined entry, the caller supplies the run-end cause for the reloaded task and the actual retirement prefix. -/
private theorem Ok.enterRetiring {st : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice}
    {fresh : Bool} (h : Ok s e A st) (ht : C5Frames.Linked s t)
    (hret : EntryRetirement s e A st t movedBack carried reason ended)
    (hent : C5Frames.DistinctTasks s → EntersBy s e t.id t.«at») (hpos : StandsIn s st t) :
    Ok s e A (enter st t movedBack carried reason ended fresh) := by
  let F := Workflow.clearSignOff (Workflow.forgetRunningAgent st t.id) t
  let P := Workflow.holdsStart F t movedBack carried reason ended
  let B := P.2
  let U := B.s.tasks.getD (taskIndex B.s.tasks t.id).1 default
  have hB : Ok s e A B := Ok.holdsStart (Ok.clearSignOff (Ok.forgetRunningAgent h)) ht
  have hU : C5Frames.Linked s U := C5Frames.linked_getD hB.lines _
  ok_unfold [Workflow.enter]
  change Ok s e A (if P.1 = true then _ else _)
  by_cases hp : P.1 = true
  · rw [if_pos hp]
    exact hB.rememberHeldRetroAgent
  rw [if_neg hp]
  have hu (hd : C5Frames.DistinctTasks s) : U.id = t.id ∧ U.«at» = t.«at» := by
    obtain ⟨j, hti, hjt⟩ := hpos hd
    rw [← forgetRunningAgent_tasks st t.id, ← clearSignOff_tasks (Workflow.forgetRunningAgent st t.id) t] at hti hjt
    exact holdsStart_reload hti hjt (Bool.eq_false_iff.mpr hp)
  have hE (hd : C5Frames.DistinctTasks s) : EntersBy s e U.id U.«at» := by
    obtain ⟨hid, hat⟩ := hu hd
    rw [hid, hat]
    exact hent hd
  have hmerge : MergeEntered s e U.id U.«at» := fun hd => (hE hd).merge
  change Ok s e A (if (grouped U && isStepPlace U U.«at») = true then _ else _)
  by_cases hg : (grouped U && isStepPlace U U.«at») = true
  · rw [if_pos hg]
    have hgroup := ((Bool.and_eq_true _ _).mp hg).1
    exact hB.enterGroup hU (MembersEntered.of_enters hU hE) hgroup
      (hret (Bool.eq_false_iff.mpr hp) hB hgroup hmerge)
      (AcceptanceGroupEntry.of_entry hU hmerge hg)
  rw [if_neg hg]
  let step := (stepAt U U.«at»).1
  let claim := claimOf B.s U U.«at»
  change Ok s e A (if (step.phase == Accepting) = true then _ else _)
  by_cases ha : (step.phase == Accepting) = true
  · rw [if_pos ha]
    exact Ok.tellEnded (ok_update hB hB.lines)
  rw [if_neg ha]
  change Ok s e A (if agentBusy B.s U step claim = true then _ else _)
  by_cases hb : agentBusy B.s U step claim = true
  · rw [if_pos hb]
    let row := enteredRow B.s U step
    let V : Stepping := if row.2 then { B with s.rows := putRow B.s.rows row.1 } else B
    have hV : Ok s e A V := by
      unfold V
      split
      · exact ok_update hB hB.lines
      · exact hB
    apply Ok.tellEnded
    refine ok_moot_waitAgent hV hU ?_ hmerge (C5Frames.role_named hU _) (Keeps.refl _)
    intro o ho
    simp only [Bool.and_eq_true, beq_iff_eq] at ho
    exact ⟨ho.1.1, ho.1.2, ho.2⟩
  rw [if_neg hb]
  exact Ok.enterReady (Pending.of_ok hB) hU rfl hmerge

/-- A move's entry of `t`, which the event enters at its place by the rules (`hent`): a step's entry, or, where `t`
stands at a group of joined steps, the group's entry (`Ok.enterGroup`), each member entered from that place. -/
theorem Ok.enter {st : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String} {ended : Notice}
    {fresh : Bool} (h : Ok s e A st) (ht : C5Frames.Linked s t)
    (he : let B := (Workflow.holdsStart (Workflow.forgetRunningAgent st t.id) t movedBack carried reason ended).2
          let U := B.s.tasks.getD (taskIndex B.s.tasks t.id).1 default
          grouped U = true → e.kind = EventReport ∨ e.kind = EventPullRequest ∨ e.kind = EventSettle)
    (hent : C5Frames.DistinctTasks s → EntersBy s e t.id t.«at») (hpos : StandsIn s st t) :
    Ok s e A (enter st t movedBack carried reason ended fresh) := by
  refine Ok.enterRetiring h ht ?_ hent hpos
  intro hfree hB hg hM r _ _ hr hlo hhi
  let F := Workflow.forgetRunningAgent st t.id
  let Q := (Workflow.holdsStart F t movedBack carried reason ended).2
  let B := (Workflow.holdsStart (Workflow.clearSignOff F t) t movedBack carried reason ended).2
  let U := B.s.tasks.getD (taskIndex B.s.tasks t.id).1 default
  have hTasks : B.s.tasks = Q.s.tasks := holdsStart_clearSignOff_tasks F t movedBack carried reason ended hfree
  have hG := (congrArg (fun xs : List Task => grouped (xs.getD (taskIndex xs t.id).1 default)) hTasks).symm.trans
    (show grouped U = true from hg)
  have hU : C5Frames.Linked s U := C5Frames.linked_getD hB.lines (taskIndex B.s.tasks t.id).1
  exact entry_runEnd hU hg hM (he hG) hr hlo hhi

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

private abbrev MoveEntryEvent (s : State) (e : Event) (st : Stepping) : Prop :=
  e.kind = EventReport ∨ e.kind = EventPullRequest ∨ e.kind = EventSettle ∨
    e.kind = EventSignOff ∧
      (∃ (i : Nat) (signed : Task), s.tasks[i]? = some signed ∧ signOffJudged s e.signOffTask = ("", "", i)) ∧
      (∀ r ∈ st.s.openRuns, r ∈ s.openRuns)

private theorem moveEntryEvent_settle {st : Stepping}
    (hev : e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventSettle ∨ e.kind = EventSignOff)
    (hsign : e.kind = EventSignOff → (∃ (i : Nat) (signed : Task), s.tasks[i]? = some signed ∧
      signOffJudged s e.signOffTask = ("", "", i)) ∧ (∀ r ∈ st.s.openRuns, r ∈ s.openRuns)) :
    MoveEntryEvent s e st :=
  hev.elim (fun h => Or.inl h.1) (fun h => Or.inr (Or.inr (h.elim Or.inl fun hs => Or.inr ⟨hs, hsign hs⟩)))

private theorem entry_runEnd_of_move {st : Stepping} {u : Task} {r : OpenRun}
    (he : MoveEntryEvent s e st) (ht : C5Frames.Linked s u) (hg : grouped u = true)
    (hM : MergeEntered s e u.id u.«at») (hr : r ∈ st.s.openRuns) (hgen : r.generation = s.generation)
    (hid : r.task = u.id) (hlo : groupStart u ≤ r.place) (hhi : r.place ≤ (groupOf u).getLastD u.«at») :
    RunEndEvent s e (runEnd r) := by
  rcases he with hR | hP | hS | ⟨hSign, hAdmit, hruns⟩
  · exact entry_runEnd ht hg hM (Or.inl hR) hid hlo hhi
  · exact entry_runEnd ht hg hM (Or.inr (Or.inl hP)) hid hlo hhi
  · exact entry_runEnd ht hg hM (Or.inr (Or.inr hS)) hid hlo hhi
  · exact entry_runEnd_signOff hSign hAdmit ht hg hM hid hlo hhi (hruns r hr) hgen

private theorem entryPrefix_openRuns (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (n : Notice) :
    (holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason n).2.s.openRuns.Sublist st.s.openRuns :=
  (SettleKeeps.Kept.holdsStart (SettleKeeps.Kept.clearSignOff
    (SettleKeeps.Kept.forgetRunningAgent (SettleKeeps.Kept.refl st)))).2.1.1

private theorem moveOn_entry_openRuns {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} :
    let P := (passAttested st ti).2
    let t := P.s.tasks.getD ti default
    let L := mootOwed P (fun o => o.task == t.id && o.place == t.«at») Core.NoLongerWanted
    let U := { t with «at» := t.«at» + 1 }
    let X := { L with s.tasks := putTask L.s.tasks ti U }
    (holdsStart (clearSignOff (forgetRunningAgent X U.id) U) U false c "" n).2.s.openRuns.Sublist st.s.openRuns := by
  intro P t L U X
  have hX : X.s.openRuns.Sublist st.s.openRuns :=
    (SettleKeeps.Kept.mootOwed (SettleKeeps.Kept.passAttested (SettleKeeps.Kept.refl st))).2.1.1
  exact ((SettleKeeps.Kept.holdsStart (SettleKeeps.Kept.clearSignOff
    (SettleKeeps.Kept.forgetRunningAgent (SettleKeeps.Kept.refl X)))).2.1.1).trans hX

theorem Ok.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Ok s e A st)
    (he : MoveEntryEvent s e st)
    (hmv : MovesOn s e st ti) : Ok s e A (moveOn st ti c n w) := by
  have hev : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) :=
    fun hd => (hmv hd).2.merge
  have hF := (SettleFrame.passAttested_frame st ti).1
  ok_unfold [Workflow.moveOn]
  repeat' (first | with_reducible apply Ok.enterRetiring | ok_step2)
  all_goals first
    | (dsimp only [EntryRetirement, EntryRunEnds]
       intro _ hB hg hM r hr hgen htask hlo hhi
       refine entry_runEnd_of_move he (C5Frames.linked_getD hB.lines _) hg hM ?_ (hgen.trans hB.generation)
         htask hlo hhi
       exact (moveOn_entry_openRuns (st := st) (ti := ti) (c := c) (n := n)).subset hr)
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
  C5Frames.DistinctTasks s → (e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventPullRequest) ∧
    st.s.attests = s.attests

/-- An input `returnAttested` enters, a task a `Settle` returns (`returnLacking`), or an input a group's settle returns
at its own pull request's event (`returnGroupAttested`), stands where the rule returns it. -/
theorem input_entered {input : Task}
    (hrep : e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventSettle ∨ e.kind = EventPullRequest)
    (ha : s.attests = true) (hl : C5Frames.Linked s input) (h0 : lastImplementation input ≠ 0) :
    C5Frames.EnteredByEvent s e input.id (lastImplementation input) := by
  rcases hl with ⟨hl, -⟩ | ⟨original, ho, hid, hline, -, -⟩
  · exact absurd (by unfold lastImplementation; simp [hl]) h0
  · have hE : C5Frames.InputReturnEntry s input.id (lastImplementation input) :=
      ⟨ha, original, ho, hid, (lastImplementation_line hline).symm⟩
    rcases hrep with hrep | hs | hp
    · exact Or.inl ⟨hrep.1, hrep.2, Or.inr (Or.inl hE)⟩
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hs, Or.inr (Or.inr (Or.inl hE))⟩))))
    · exact Or.inr (Or.inl ⟨hp, Or.inr hE⟩)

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

private theorem Ok.returnInputStepRetiring {p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : Ok s e A p) (he : MoveEntryEvent s e p)
    (hent : C5Frames.DistinctTasks s →
      lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0 →
      C5Frames.EnteredByEvent s e (p.s.tasks.getD (taskIndex p.s.tasks id).1 default).id
        (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default))) :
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
  repeat' (first | with_reducible apply Ok.enterRetiring | ok_step2)
  all_goals first
    | (dsimp only [EntryRetirement, EntryRunEnds]
       intro _ hB hg hM r hr hgen htask hlo hhi
       let j := (taskIndex p.s.tasks id).1
       let t := p.s.tasks.getD j default
       let q := Workflow.leftFrom p t (lastImplementation t)
       let u := returnedInput p.s id
       let x := { q with s.tasks := putTask q.s.tasks j u }
       have hL : x.s.openRuns.Sublist p.s.openRuns :=
         (SettleKeeps.Kept.leftFrom (SettleKeeps.Kept.refl p)).2.1.1
       exact entry_runEnd_of_move he (C5Frames.linked_getD hB.lines _) hg hM
         (hL.subset ((entryPrefix_openRuns x u true carried "" default).subset hr))
         (hgen.trans hB.generation) htask hlo hhi)
    | (unfold MergeEntered; intro hd; exact Or.inl (hent hd h0))
    | (refine ⟨lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default), by assumption, ?_⟩
       exact Or.inl (hent (by assumption) h0))
    | exact Or.inl (hent (by assumption) h0)
    | (unfold StandsIn
       intro _
       try dsimp only
       try simp only [C5Reach.leftFrom_tasks]
       exact ⟨_, stands_put' (taskIndex_self hl) rfl⟩)

/-- One failed input's return, its guard known: the input enters at its last implementation. -/
theorem Ok.returnInputStep {p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : Ok s e A p) (he : e.kind = EventReport ∨ e.kind = EventPullRequest)
    (hrep : C5Frames.DistinctTasks s →
      (e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventSettle ∨ e.kind = EventPullRequest) ∧
        s.attests = true) :
    Ok s e A (returnInputStep p t row carried id) :=
  Ok.returnInputStepRetiring h (he.elim Or.inl fun hp => Or.inr (Or.inl hp)) fun hd h0 =>
    input_entered (hrep hd).1 (hrep hd).2 (C5Frames.linked_getD h.lines _) h0

/-- The settle's return of a task to its last implementation, which it has: the task enters there. -/
theorem Ok.returnMoved {p : Stepping} {id : String} {why : FailedInput} (h : Ok s e A p)
    (he : e.kind = EventSettle)
    (h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0)
    (hrep : C5Frames.DistinctTasks s →
      (e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventSettle ∨ e.kind = EventPullRequest) ∧
        s.attests = true) :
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
    | exact fun _ => Or.inr (Or.inr he)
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
      split
      · exact Ok.waitVerifying hp
      have h0 : lastImplementation (lackingTask p t) ≠ 0 := by
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hcond
        exact hcond.2
      exact Ok.returnMoved hp he h0 fun _ => ⟨Or.inr (Or.inl he), hat⟩
    · split
      · exact Ok.rejoinAttester hp (Or.inr (Or.inl he)) hat hal
      · exact hp

private theorem returnInputStep_ids_exact (x : Stepping) (t : Task) (r : Row) (c : Handoff) (id : String) :
    (returnInputStep x t r c id).s.tasks.map (·.id) = x.s.tasks.map (·.id) := by
  unfold returnInputStep
  dsimp only
  split
  · rfl
  · rename_i hmove
    let i := (taskIndex x.s.tasks id).1
    let input := x.s.tasks.getD i default
    let U := returnedInput x.s id
    let q := leftFrom x input (lastImplementation input)
    let B : Stepping := { q with s.tasks := putTask q.s.tasks i U }
    have hi : i < x.s.tasks.length := by
      apply Classical.byContradiction
      intro hn
      have hdef : x.s.tasks.getD i default = default := by
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]
        rfl
      change ¬ ((!revocable (x.s.tasks.getD i default)) || lastImplementation (x.s.tasks.getD i default) == 0) = true at hmove
      rw [hdef] at hmove
      exact hmove (by decide)
    have hq : q.s.tasks = x.s.tasks := C5Reach.leftFrom_tasks _ _ _
    have hids : B.s.tasks.map (·.id) = x.s.tasks.map (·.id) := by
      change (putTask q.s.tasks i U).map (·.id) = x.s.tasks.map (·.id)
      rw [hq, putTask]
      exact C5Frames.map_id_set rfl
    have hidx : (taskIndex B.s.tasks U.id).1 = i := by
      rw [Rows.taskIndex_of_ids _ hids]
      exact Rows.taskIndex_getD_self _ _
    have hget : B.s.tasks.getD i default = U := by
      change (putTask q.s.tasks i U).getD i default = U
      rw [hq, putTask, C5Frames.getD_set_self hi]
    have hE := (Rows.enter_frame B U true c "" default (by rw [hidx, hget])).ids
    have hmark (y : Stepping) (from_ : Nat) (task : String) (p : Int64) (why : FailedInput) :
        (markAgentWait y from_ task p why).s.tasks = y.s.tasks := by
      obtain ⟨_, h⟩ := markAgentWait_eq y from_ task (place := p) why
      rw [h]
    rw [hmark]
    exact hE.trans hids

private theorem Ok.returnAttestedRetiring {st : Stepping} {ti : Nat} {c : Handoff} (h : Ok s e A st)
    (hent : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1))
    (hreturn : ∀ id ∈ failedFor st ti, ∀ p, Ok s e A p → SettleKeeps.Kept st p →
      p.s.tasks.map (·.id) = st.s.tasks.map (·.id) → st.s.attests = true →
      implements (st.s.tasks.getD ti default) = false → aTaskVerifies st.s.tasks = false →
      Ok s e A (Workflow.returnInputStep p (st.s.tasks.getD ti default)
        (rowAt st.s.rows (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role) c id)) :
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
  have htells : Ok s e A (failedTells (Workflow.waitAttestation st ti) (st.s.tasks.getD ti default)
      (toldFor st ti)) := by
    unfold failedTells
    exact forIn_inv (Ok s e A) (Ok.waitAttestation h hent) fun _ _ p hp => Ok.tellInputHead hp
  by_cases hv : aTaskVerifies st.s.tasks = true
  · rw [returnAttested_held_trace st ti c ha himp hins hf' hv]
    exact holdInputs_inv (Ok s e A) (fun _ _ hp => Ok.waitVerifying hp) _ _ htells
  · rw [returnAttested_input_trace st ti c ha himp hins hf' (Bool.of_not_eq_true hv), returnInputTrace_loop]
    have hFrame : SettleKeeps.Kept st (failedTells (Workflow.waitAttestation st ti)
        (st.s.tasks.getD ti default) (toldFor st ti)) ∧
        (failedTells (Workflow.waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)).s.tasks.map (·.id) =
          st.s.tasks.map (·.id) := by
      unfold failedTells
      exact forIn_inv (fun x : Stepping => SettleKeeps.Kept st x ∧ x.s.tasks.map (·.id) = st.s.tasks.map (·.id))
        ⟨SettleKeeps.Kept.waitAttestation (SettleKeeps.Kept.refl st), (SettleFrame.frame_waitAttestation st ti).1.2.2.1⟩
        fun _ _ p hp => by
          simp only [Id.run, pure, ForInStep.value]
          refine ⟨SettleKeeps.Kept.tellInputHead hp.1, ?_⟩
          rw [(SettleFrame.same_tellInputHead _ _ _ _ _).1]
          exact hp.2
    exact (forIn_inv (fun x : Stepping =>
        Ok s e A x ∧ SettleKeeps.Kept st x ∧ x.s.tasks.map (·.id) = st.s.tasks.map (·.id))
      ⟨htells, hFrame.1, hFrame.2⟩ fun id hi p hp => by
        simp only [Id.run, pure, ForInStep.value]
        exact ⟨hreturn id hi p hp.1 hp.2.1 hp.2.2 ha himp (Bool.of_not_eq_true hv), SettleKeeps.Kept.returnInputStep hp.2.1,
          (returnInputStep_ids_exact _ _ _ _ _).trans hp.2.2⟩).1

theorem Ok.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Ok s e A st)
    (he : e.kind = EventReport ∨ e.kind = EventPullRequest)
    (hin : InputsReturn s e st)
    (hent : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)) :
    Ok s e A (returnAttested st ti c).2 := by
  refine Ok.returnAttestedRetiring h hent fun id _ p hp _ _ ha _ _ => ?_
  exact Ok.returnInputStep hp he fun hd =>
    ⟨(hin hd).1.elim Or.inl (fun h => Or.inr (Or.inr h)), (hin hd).2 ▸ ha⟩

/-- The task at `ti` of `st` returns, by the event, to the place a fail returns it to (`returnPlace`); the event
would also move it on from its place (where an attester's failed inputs return, it waits there for its attestation). -/
def ReturnsTo (s : State) (e : Event) (st : Stepping) (ti : Nat) (rt : Int64) : Prop :=
  C5Frames.DistinctTasks s →
    ((e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventPullRequest) ∧ st.s.attests = s.attests) ∧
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

private theorem Ok.returnWorkRetiring {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Ok s e A st) (he : MoveEntryEvent s e st)
    (hP : Ok s e A (Workflow.returnAttested st ti c).2)
    (hrt : C5Frames.DistinctTasks s → taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
      EntersBy s e (st.s.tasks.getD ti default).id (returnPlace (st.s.tasks.getD ti default) rt)) :
    Ok s e A (returnWork st ti rt c reason n w) := by
  cases hg : st.group with
  | some g =>
    rw [returnWork_group _ _ _ _ _ _ _ hg]
    exact ok_update h h.lines
  | none =>
    let P := Workflow.returnAttested st ti c
    ok_unfold [Workflow.returnWork]
    simp only [hg]
    change Ok s e A (if P.1 = true then _ else _)
    by_cases hp : P.1 = true
    · rw [if_pos hp]
      split
      · exact ok_emit' hP rfl
      · exact hP
    rw [if_neg hp]
    rw [show P.2 = st from returnAttested_false (Bool.eq_false_iff.mpr hp)]
    let T := st.s.tasks.getD ti default
    let p := returnPlace T rt
    change Ok s e A (if (p == 0) = true then _ else _)
    by_cases hzero : (p == 0) = true
    · rw [if_pos hzero]
      exact h
    rw [if_neg hzero]
    let U : Task := { T with «at» := p, wait := "", pass := T.pass + 1 }
    let L := Workflow.leftFrom st T p
    have hL : Ok s e A L := h.leftFrom fun hn hd => ⟨p, hn, (hrt hd).2.merge⟩
    have hl : L.s.tasks = st.s.tasks := C5Reach.leftFrom_tasks _ _ _
    let B : Stepping := { L with s.tasks := putTask L.s.tasks ti U }
    have hU : C5Frames.Linked s U := C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl
    have hB : Ok s e A B := ok_update hL (C5Frames.lines_putTask hL.lines hU)
    let F : Effect := { (default : Effect) with
      kind := EffectEndStep, step := { w with result := ResultFailed, returnedTo := p } }
    let pre := w.generation != 0 && grouped U
    let X := if pre then (emit B F).2 else B
    have hX : Ok s e A X := by
      unfold X
      split
      · exact ok_emit' hB rfl
      · exact hB
    have hx : X.s.tasks = st.s.tasks.set ti U := by
      unfold X
      split <;> exact congrArg (fun l => l.set ti U) hl
    have hS : StandsIn s X U := by
      intro hd
      rw [hx]
      exact ⟨ti, stands_put' (hrt hd).1 rfl⟩
    have hOut : Ok s e A (Workflow.enter X U true c reason n) :=
      Ok.enterRetiring hX hU (by
        dsimp only [EntryRetirement]
        intro _ hQ hg hM r hr hgen htask hlo hhi
        have hXR : X.s.openRuns = L.s.openRuns := by unfold X; split <;> rfl
        have hOld : r ∈ st.s.openRuns := by
          have hr' := (entryPrefix_openRuns X U true c reason n).subset hr
          rw [hXR] at hr'
          exact (SettleKeeps.Kept.leftFrom (SettleKeeps.Kept.refl st)).2.1.1.subset hr'
        exact entry_runEnd_of_move he (C5Frames.linked_getD hQ.lines _) hg hM hOld
          (hgen.trans hQ.generation) htask hlo hhi)
        (fun hd => (hrt hd).2) hS
    change Ok s e A (if pre = true then Workflow.enter X U true c reason n
      else (emit (Workflow.enter X U true c reason n) F).2)
    split
    · exact hOut
    · exact ok_emit' hOut rfl

theorem Ok.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Ok s e A st) (he : e.kind = EventReport ∨ e.kind = EventPullRequest)
    (hrt : ReturnsTo s e st ti rt) :
    Ok s e A (returnWork st ti rt c reason n w) :=
  Ok.returnWorkRetiring h (he.elim Or.inl fun hp => Or.inr (Or.inl hp))
    (Ok.returnAttested h he (fun hd => (hrt hd).1) (fun hd => (hrt hd).2.2.2.merge))
    (fun hd => ⟨(hrt hd).2.1, (hrt hd).2.2.1⟩)

/-- The task at `ti` of `st` settles its review round by the event: it moves on, or returns where it
returns to by default. -/
def SettlesAt (s : State) (e : Event) (st : Stepping) (ti : Nat) : Prop :=
  C5Frames.DistinctTasks s → (e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∧ st.s.attests = s.attests) ∧
    taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    EntersBy s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) ∧
    EntersBy s e (st.s.tasks.getD ti default).id (returnPlace (st.s.tasks.getD ti default) 0)

theorem Ok.settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Ok s e A st) (he : e.kind = EventReport) (hset : SettlesAt s e st ti) :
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
    exact ⟨⟨Or.inl ⟨hr.1, hr.2.1⟩, hat.trans hr.2.2⟩, hti, hrt, hmo⟩
  repeat' ok_step2
  all_goals first
    | exact hret
    | exact (Or.inl he : e.kind = EventReport ∨ e.kind = EventPullRequest)
    | exact (Or.inl he : MoveEntryEvent s e _)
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
theorem Ok.settlePass {st : Stepping} (h : Ok s e A st) (hset : SettleOK s e st)
    (hev : e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventSettle ∨ e.kind = EventSignOff)
    (hsign : e.kind = EventSignOff → (∃ (i : Nat) (signed : Task), s.tasks[i]? = some signed ∧
      signOffJudged s e.signOffTask = ("", "", i)) ∧ (∀ r ∈ st.s.openRuns, r ∈ s.openRuns)) :
    Ok s e A (settlePass st) := by
  have hentryEvent {x : Stepping} (hk : SettleKeeps.Kept st x) : MoveEntryEvent s e x :=
    moveEntryEvent_settle hev (fun hs =>
      ⟨(hsign hs).1, fun r hr => (hsign hs).2 r (hk.2.1.1.subset hr)⟩)
  unfold Workflow.settlePass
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
    rcases hd j with h | ⟨hp, h⟩
    · exact Or.inl h
    · exact Or.inr (Or.inl ⟨hp, h⟩)
  refine (SettleFrame.forIn_pos (P := fun n x => Ok s e A x ∧ SettleKeeps.Kept st x ∧
    (C5Frames.DistinctTasks s → SettleFrame.Inv st (Workflow.finishAttested st).s.tasks n x)) _ _ _
      ⟨Ok.finishAttested h, SettleKeeps.Kept.finishAttested (SettleKeeps.Kept.refl st), fun _ => h0⟩ ?_).1
  intro n hn x ⟨hx, hk, hxi⟩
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
    · exact ⟨_, rfl, Ok.rejoinAttester hx hev hsa hsl,
        SettleKeeps.Kept.rejoinAttester hk,
        fun _ => SettleFrame.rejoin_step hxi' (fun _ _ _ _ => hW.2 n)⟩
    split
    · exact ⟨_, rfl, hx, hk, fun _ => hxi'.skip⟩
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
    all_goals refine ⟨_, rfl, ?_, ?_, fun _ => ?_⟩
    all_goals first
      | exact hx
      | exact Ok.rejoinAttester hx hev hsa hsl
      | exact Ok.moveOn hx (hentryEvent hk) hmv
      | exact Ok.acceptedMove (Ok.moveOn hx (hentryEvent hk) hmv)
      | exact hk
      | exact SettleKeeps.Kept.rejoinAttester hk
      | exact SettleKeeps.Kept.moveOn hk
      | exact SettleKeeps.Kept.acceptedMove (SettleKeeps.Kept.moveOn hk)
      | exact hxi'.skip
      | exact SettleFrame.rejoin_step hxi' (fun _ _ _ _ => hS n)
      | exact SettleFrame.move_step hxi' hS hxl hxN hr hw _ _ _ (SettleFrame.endingOf_task _ _ _ _ _)
      | exact (SettleFrame.move_step hxi' hS hxl hxN hr hw _ _ _ (SettleFrame.endingOf_task _ _ _ _ _)).acceptedMove
          hxi'.len _ _
  · try dsimp only
    repeat' split
    all_goals refine ⟨_, rfl, ?_, ?_, fun hd' => absurd hd' hd⟩
    all_goals first
      | exact hx
      | exact Ok.rejoinAttester hx hev hsa hsl
      | exact Ok.moveOn hx (hentryEvent hk) (fun hd' => absurd hd' hd)
      | exact Ok.acceptedMove (Ok.moveOn hx (hentryEvent hk) (fun hd' => absurd hd' hd))
      | exact hk
      | exact SettleKeeps.Kept.rejoinAttester hk
      | exact SettleKeeps.Kept.moveOn hk
      | exact SettleKeeps.Kept.acceptedMove (SettleKeeps.Kept.moveOn hk)

/-- Each task of `st` that runs and waits for its attestation does so where the event can move it on, on a plan that
attests and does not linger: at the place after its own (`EntersBy`). The attestation pass of each
round of the settle reads it (`SettleOK`). -/
def WaitsEntered (s : State) (e : Event) (st : Stepping) : Prop :=
  s.attests = true → s.lingers = false → ∀ i, i < st.s.tasks.length →
    (st.s.tasks.getD i default).state = TaskRunning → (st.s.tasks.getD i default).wait = WaitAttestation →
    EntersBy s e (st.s.tasks.getD i default).id ((st.s.tasks.getD i default).«at» + 1)

/-- A write that keeps every task but the one at `j` (a frame of it) keeps `WaitsEntered`, where the task at `j` waits
for its attestation only where the event can move it on. -/
theorem WaitsEntered.frame {a b : Stepping} {j : Nat} (h : WaitsEntered s e a) (hF : SettleFrame.Frame j a b)
    (hj : s.attests = true → s.lingers = false → (b.s.tasks.getD j default).state = TaskRunning →
      (b.s.tasks.getD j default).wait = WaitAttestation →
      EntersBy s e (b.s.tasks.getD j default).id ((b.s.tasks.getD j default).«at» + 1)) :
    WaitsEntered s e b := by
  intro ha hl i hi hr hw
  by_cases hij : i = j
  · subst hij; exact hj ha hl hr hw
  · have hia : i < a.s.tasks.length := by rw [← hF.1.length]; exact hi
    rcases hF.2 i hij with he | ⟨-, he⟩
    · rw [he] at hr hw ⊢
      exact h ha hl i hia hr hw
    · rw [he] at hr
      exact absurd hr (by dsimp only; decide)

/-- A write that keeps every task, or makes it done, keeps `WaitsEntered`. -/
theorem WaitsEntered.whole {a b : Stepping} (h : WaitsEntered s e a) (hW : SettleFrame.Whole a b) :
    WaitsEntered s e b := by
  intro ha hl i hi hr hw
  have hia : i < a.s.tasks.length := by rw [← hW.1.length]; exact hi
  rcases hW.2 i with he | ⟨-, he⟩
  · rw [he] at hr hw ⊢
    exact h ha hl i hia hr hw
  · rw [he] at hr
    exact absurd hr (by dsimp only; decide)

/-- The rejoin of the task at `ti`, carried or not, leaves it as it was, waiting for its join, or, while a task verifies,
waiting for that verifying (`waitVerifying`). -/
theorem rejoin_cases (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length) (c : Bool := false) :
    rejoinAttester st ti c = st ∨ ((rejoinAttester st ti c).s.tasks.getD ti default).wait = WaitJoin ∨
      ((rejoinAttester st ti c).s.tasks.getD ti default).wait = WaitVerifying := by
  rcases (SettleFrame.rejoin_frame st ti c).2 with he | ⟨-, -, -, -, he⟩ | ⟨-, -, hw, -⟩
  · exact Or.inl he
  · exact Or.inr (Or.inr (by rw [he]))
  · exact Or.inr (Or.inl (hw hi))

/-- The attestation pass keeps `WaitsEntered`: the finish makes tasks done, a rejoin leaves its task waiting for its
join or for a verifying, and a move leaves its task waiting for its attestation only at the place it stood at
(`SignOffRest.moveOn_waits_at`), where it waited so already. -/
theorem WaitsEntered.settlePass {st : Stepping} (h : WaitsEntered s e st)
    (hN : (st.s.tasks.map (·.id)).Nodup) : WaitsEntered s e (settlePass st) :=
  SignOffRest.settlePass_of (WaitsEntered s e)
    (fun x hx => hx.whole (SettleFrame.whole_finishAttested x))
    (fun x ti b hx hti => by
      rcases rejoin_cases x ti hti b with he | hw | hw
      · rw [he]; exact hx
      all_goals
        refine hx.frame (SettleFrame.rejoin_frame x ti b).1 fun _ _ _ hw' => ?_
        rw [hw] at hw'
        exact absurd hw' (by decide))
    (fun x ti c n w hx hti hNx hr hw _ => by
      have hF := (SettleFrame.moveOn_frame x ti c n w hti hNx).1
      refine hx.frame hF fun ha hl hr' hw' => ?_
      have hat := SignOffRest.moveOn_waits_at hti hNx hr' hw'
      rw [SettleFrame.getD_id hF.1.2.2.1 ti, hat]
      exact hx ha hl ti hti hr hw)
    (fun x p t n hx => by
      intro ha hl i hi hr hw
      rw [acceptedMove_s] at hi hr hw ⊢
      exact hx ha hl i hi hr hw)
    st hN h

/-- The sign-off's move of the task at `ti`, signed off at its owner's acceptance, is an entry of the event at the place
after its own (`C5Frames.SignOffEntry`), at each event whose handler ends in the attestation settle, whose every round
runs the sign-off pass: a taken report, a `Settle` and the sign-off event. -/
theorem signOff_entered {st : Stepping} {ti : Nat} (h : Ok s e A st)
    (hev : e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventSettle ∨ e.kind = EventSignOff)
    (hsl : s.lingers = false)
    (hok : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hph : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase = Accepting) :
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) := by
  have hentry : C5Frames.SignOffEntry s (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) := by
    refine ⟨hsl, ?_⟩
    rcases C5Frames.linked_getD h.lines ti with ⟨hl, -⟩ | ⟨original, ho, hi, hline, -, -⟩
    · rw [stepAt_nil hl] at hok
      exact absurd hok (by decide)
    refine ⟨original, ho, hi, ?_⟩
    rw [Int64.add_sub_cancel]
    have hsa : stepAt original (st.s.tasks.getD ti default).«at» =
        stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» := by
      simp only [stepAt, hline]
    rw [hsa]
    exact hph
  rcases hev with ⟨he, hT⟩ | he | he
  · exact Or.inl ⟨he, hT, Or.inr (Or.inr (Or.inr hentry))⟩
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, Or.inr (Or.inr (Or.inr hentry))⟩))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, Or.inr (Or.inl hentry)⟩)))))

/-- The sign-off pass (`settleSignOffs`): each task signed off at its owner's acceptance moves on to the place after
it, an entry of the event (`C5Frames.SignOffEntry`), on a plan whose tree does not linger; the pass keeps every task's
id, and leaves a task waiting for its attestation only at the acceptance it moved it from
(`SignOffRest.moveOn_waits_at`). Where the tree lingers the pass changes nothing. -/
theorem Ok.settleSignOffs {st : Stepping} {ids : List String} (h : Ok s e A st)
    (hev : e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventSettle ∨ e.kind = EventSignOff)
    (hsign : e.kind = EventSignOff → (∃ (i : Nat) (signed : Task), s.tasks[i]? = some signed ∧
      signOffJudged s e.signOffTask = ("", "", i)) ∧ (∀ r ∈ st.s.openRuns, r ∈ s.openRuns))
    (hN : C5Frames.DistinctTasks s → ids.Nodup)
    (hids : C5Frames.DistinctTasks s → st.s.tasks.map (·.id) = ids ∧ WaitsEntered s e st) :
    Ok s e A (Workflow.settleSignOffs st) ∧ (C5Frames.DistinctTasks s →
      (Workflow.settleSignOffs st).s.tasks.map (·.id) = ids ∧
        WaitsEntered s e (Workflow.settleSignOffs st)) := by
  by_cases hgl : st.s.lingers = true
  · rw [SignOffRest.settleSignOffs_idle st (by simp [hgl])]
    exact ⟨h, hids⟩
  have hsl : s.lingers = false := h.settings.2.symm.trans (by simpa using hgl)
  have hentryEvent {x : Stepping} (hk : SettleKeeps.Kept st x) : MoveEntryEvent s e x :=
    moveEntryEvent_settle hev (fun hs =>
      ⟨(hsign hs).1, fun r hr => (hsign hs).2 r (hk.2.1.1.subset hr)⟩)
  let inv (b : Stepping) :=
    Ok s e A b ∧ SettleKeeps.Kept st b ∧
      (C5Frames.DistinctTasks s → b.s.tasks.map (·.id) = ids ∧ WaitsEntered s e b)
  have init : inv st := ⟨h, SettleKeeps.Kept.refl st, hids⟩
  by_cases hd : C5Frames.DistinctTasks s
  case neg =>
    have hOut := SignOffRest.settleSignOffs_of inv (fun b ti c nt w p t k hb =>
      ⟨Ok.acceptedMove (Ok.moveOn hb.1 (hentryEvent hb.2.1) (fun hd' => absurd hd' hd)),
        SettleKeeps.Kept.acceptedMove (SettleKeeps.Kept.moveOn hb.2.1),
        fun hd' => absurd hd' hd⟩) st init
    exact ⟨hOut.1, hOut.2.2⟩
  case pos =>
    have hN : (st.s.tasks.map (·.id)).Nodup := by rw [(hids hd).1]; exact hN hd
    refine (fun hOut : inv (Workflow.settleSignOffs st) => ⟨hOut.1, hOut.2.2⟩)
      (SignOffRest.settleSignOffs_signed inv ?_ st hN init)
    rintro b ti t ⟨hb, hk, hbi⟩ hlt hNb hcur hs
    have hstep : (stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at»).2 = true ∧
        (stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at»).1.phase = Accepting := by
      rw [hcur] at *
      unfold signedOff at hs
      generalize stepAt t t.«at» = q at hs ⊢
      obtain ⟨step, ok⟩ := q
      simp only [Bool.and_eq_true, beq_iff_eq] at hs
      exact ⟨hs.1.1.1.1.1, hs.1.1.2⟩
    have hent := signOff_entered hb hev hsl hstep.1 hstep.2
    have hmv : MovesOn s e b ti := fun _ => ⟨C5Frames.taskIndex_nodup hNb hlt, Or.inl hent⟩
    refine ⟨Ok.acceptedMove (Ok.moveOn hb (hentryEvent hk) hmv),
      SettleKeeps.Kept.acceptedMove (SettleKeeps.Kept.moveOn hk), fun hd' => ⟨?_, ?_⟩⟩
    · rw [acceptedMove_s]
      exact ((SettleFrame.moveOn_frame b ti _ _ _ hlt hNb).1.1.2.2.1).trans (hbi hd').1
    · have hF := (SettleFrame.moveOn_frame b ti (acceptedReport b.s t) default
        (endingOf b.s t Accepting (rowAt b.s.rows t.id t.«at» (stepAt t t.«at»).1.role)
          (entryRun b.s.runs t.id t.«at» (stepAt t t.«at»).1.role).1).2 hlt hNb).1
      intro ha hl i hi hr hw
      rw [acceptedMove_s] at hi hr hw ⊢
      refine (hbi hd').2.frame hF (fun _ _ hr' hw' => ?_) ha hl i hi hr hw
      have hat := SignOffRest.moveOn_waits_at hlt hNb hr' hw'
      rw [SettleFrame.getD_id hF.1.2.2.1 ti, hat]
      exact Or.inl hent

/-- **The settle of the attestations keeps `Ok`**, every task's id, and `WaitsEntered`, at each event whose handler
ends in it (a taken report, a `Settle`, the sign-off event): each round is the owner's sign-off pass, each of whose
moves is a sign-off's entry of the event (`Ok.settleSignOffs`), then the attestation pass (`Ok.settlePass`), each of
whose moves is an entry at the place after a task that waited for its attestation where the event can move it on
(`SettleOK`), and each of whose rejoins is one the event's settle can make (`C5Frames.JoinedByEvent`). The first
round's pass reads the contract its input meets (`hset`); after each pass and each sign-off pass the tasks' ids and
`WaitsEntered` give that contract again. -/
theorem Ok.settleAttestations {st : Stepping} (h : Ok s e A st) (hset : SettleOK s e st)
    (hev : e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventSettle ∨ e.kind = EventSignOff)
    (hsign : e.kind = EventSignOff → (∃ (i : Nat) (signed : Task), s.tasks[i]? = some signed ∧
      signOffJudged s e.signOffTask = ("", "", i)) ∧ (∀ r ∈ st.s.openRuns, r ∈ s.openRuns)) :
    Ok s e A (Workflow.settleAttestations st) ∧ (C5Frames.DistinctTasks s →
      (Workflow.settleAttestations st).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
        WaitsEntered s e (Workflow.settleAttestations st)) := by
  let inv := fun x : Stepping => Ok s e A x ∧ SettleOK s e x ∧
    (C5Frames.DistinctTasks s → x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ WaitsEntered s e x) ∧
    (∀ r ∈ x.s.openRuns, r ∈ st.s.openRuns)
  have hsetOf : ∀ x : Stepping, Ok s e A x → (C5Frames.DistinctTasks s →
      x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ WaitsEntered s e x) → SettleOK s e x := fun x hx hxi hd => by
    obtain ⟨hI, hW⟩ := hxi hd
    refine ⟨by rw [hI]; exact (hset hd).1, fun ha hl T hT hr hw => ?_⟩
    obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hT
    have hg : x.s.tasks.getD i default = x.s.tasks[i] := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
    rw [← hg] at hr hw ⊢
    exact hW (hx.settings.1.symm.trans ha) (hx.settings.2.symm.trans hl) i hi hr hw
  have signAt (x : Stepping) (hruns : ∀ r ∈ x.s.openRuns, r ∈ st.s.openRuns) (hs : e.kind = EventSignOff) :
      (∃ (i : Nat) (signed : Task), s.tasks[i]? = some signed ∧
        signOffJudged s e.signOffTask = ("", "", i)) ∧ (∀ r ∈ x.s.openRuns, r ∈ s.openRuns) :=
    ⟨(hsign hs).1, fun r hr => (hsign hs).2 r (hruns r hr)⟩
  have hR := SettleRepeat.settle_inv_of inv
    (fun x hy => by
      obtain ⟨hx, hsx, hxi, hruns⟩ := hy
      have hP := Ok.settlePass hx hsx hev (signAt x hruns)
      have hPi : C5Frames.DistinctTasks s → (Workflow.settlePass x).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
          WaitsEntered s e (Workflow.settlePass x) := fun hd => by
        obtain ⟨hI, hW⟩ := hxi hd
        have hN := (hsx hd).1
        exact ⟨(SettleFrame.settled_pass x hN).2.2.1.trans hI, hW.settlePass hN⟩
      exact ⟨hP, hsetOf _ hP hPi, hPi, fun r hr =>
        hruns r ((SettleKeeps.Kept.settlePass (SettleKeeps.Kept.refl x)).2.1.1.subset hr)⟩)
    (fun x hy => by
      obtain ⟨hS, hSi⟩ := Ok.settleSignOffs hy.1 hev (signAt x hy.2.2.2)
        (fun hd => (hset hd).1) hy.2.2.1
      exact ⟨hS, hsetOf _ hS hSi, hSi, fun r hr =>
        hy.2.2.2 r ((SettleKeeps.Kept.settleSignOffs (SettleKeeps.Kept.refl x)).2.1.1.subset hr)⟩)
    st ⟨h, hset, (fun hd => ⟨rfl, fun ha hl i hi hr hw =>
      (hset hd).2 (h.settings.1.trans ha) (h.settings.2.trans hl) _ (WaitsFrame.getD_mem hi) hr hw⟩), fun _ hr => hr⟩
  exact ⟨hR.1, hR.2.2.1⟩

/-! ## The reports and their outputs -/

theorem report_cases (s : State) (r : Report) :
    InvalidReturnTo r ∨ NoRun s r ∨ StaleAttempt s r ∨
      (Serves s r ∧
        (r.role = Architect ∨ (taskIndex s.tasks (scopeTask s r)).2 = false ∨ (Case.task s r).state = TaskPassed)) ∨
      AnotherAuthor s r ∨ RunSuperseded s r ∨ StaleEntryAhead s r ∨ StaleEntryBehind s r ∨ StalePlace s r ∨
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
  by_cases h9 : OtherPlace s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hW, h5a, h5b, h9⟩))))))))
  by_cases hRL : RefusedLater s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
      ⟨⟨hW, h5a, h5b, h9⟩, hRL⟩)))))))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
      ⟨⟨hW, h5a, h5b, h9⟩, hRL⟩)))))))))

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

theorem good_refuse {st : Stepping} {status : Int64} {code w : String} {unspent : Bool} (h : Ok s e A st) :
    Good s e (refuse st status code w unspent).2 := (ok_emit' h rfl).good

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
    exact Or.inl ⟨o, hol, by rw [hfc]; rfl, Or.inr ⟨by rw [hfc]; rfl, he, ⟨by rw [hz]; exact hT, fun hl' => Or.inl (hl hl')⟩,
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
  have hT' : C5Frames.TakenRead s e.report := ⟨by rw [hz]; exact hT, fun h => Or.inl (hl h)⟩
  induction h with
  | pre hp => exact Pre.ok hT hz hl he hp
  | moveOn c n w hp _ =>
    refine Ok.moveOn (Pre.ok hT hz hl he hp) (Or.inl he) (fun hd => ?_)
    obtain ⟨hti, h1, h2, -⟩ := pre_src hT hp hd
    exact ⟨hti, Or.inl (Or.inl ⟨he, hT', Or.inl ⟨h1, Or.inl (by rw [h2])⟩⟩)⟩
  | returnWork c reason n w hp _ =>
    refine Ok.returnWork (Pre.ok hT hz hl he hp) (Or.inl he) fun hd => ?_
    obtain ⟨hti, h1, h2, h3⟩ := pre_src hT hp hd
    refine ⟨⟨Or.inl ⟨he, hT'⟩, hp.kept.2.1⟩, hti, Or.inl (Or.inl ⟨he, hT', Or.inl ⟨h1, ?_⟩⟩),
      Or.inl (Or.inl ⟨he, hT', Or.inl ⟨h1, Or.inl (by rw [h2])⟩⟩)⟩
    unfold returnPlace
    dsimp only
    split
    · exact Or.inr (Or.inl rfl)
    · split
      · exact Or.inr (Or.inr (Or.inl (returnTarget_congr h3 h2)))
      · exact Or.inr (Or.inr (Or.inr h2))
  | settleRound row before at' c n w hp _ =>
    refine Ok.settleRound (Pre.ok hT hz hl he hp) he fun hd => ?_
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
  have hT' : C5Frames.TakenRead s e.report := ⟨by rw [hz]; exact hT, fun h => Or.inl (hlr h)⟩
  obtain ⟨st, hR, hout⟩ := C5Reach.reportOn_takenAt (t := e.«at») hT
  have hok := ReachAt.ok hT hz hlr he hR
  obtain ⟨hw, hids⟩ := C5Reach.ReachAt.reached (s := s) (r := e.report) hT hR
  refine ⟨st, hout, (Ok.settleAttestations hok (fun hd => ?_) (Or.inl ⟨he, hT'⟩)
    (fun hs => ((by decide : EventReport ≠ EventSignOff) (he.symm.trans hs)).elim)).1⟩
  have hid := hids hd
  simp only [C5Reach.ids] at hid
  refine ⟨by rw [hid]; exact hd, fun ha hl T hT'' hs hwt => ?_⟩
  rcases hw T hT'' hs hwt with ⟨t0, ht0, hid0, hat, hs0, hw0⟩ | ⟨hid0, hat⟩
  · exact Or.inl (Or.inl ⟨he, hT', Or.inr (Or.inr (Or.inl ⟨hok.settings.1 ▸ ha, hok.settings.2 ▸ hl,
      t0, ht0, hid0, hs0, Or.inl hw0, by rw [hat]⟩))⟩)
  · exact Or.inl (Or.inl ⟨he, hT', Or.inl ⟨hid0, Or.inl (by rw [hat])⟩⟩)

/-- A report read on the input with no group's take: its effects are good. -/
theorem reportOn_good (he : e.kind = EventReport) (hz : C5Frames.ReadState s e.report = s)
    (hlr : C5Frames.LateMember s e.report → C5Frames.LateRead s e.report) :
    Good s e (reportOn { s, effects := [], «at» := e.«at» } e.report).out.2 := by
  rcases report_cases s e.report with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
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
  · obtain ⟨w, hw⟩ := reportOn_stalePlace (t := e.«at») (g := none) h
    rw [hw]; exact good_refuse (ok_init _ he)
  · rcases reportOn_later (t := e.«at») (g := none) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact good_refuseSpent (ok_init _ he)
    · rw [hw]; exact good_refuse (ok_init _ he)
  · obtain ⟨st, hout, hok⟩ := takenOn_ok h hz hlr he
    rw [hout]
    exact hok.good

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
    Ok s e A (Workflow.settleRound st ti row before at' c n w) := by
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
input, whose take is the report's, which moves no task (a read writes only the join fields of the task it joins,
`C5Reach.JoinFrame`), and which keeps the agent queue. -/
private theorem member_reach_view {ti : Nat} {m : Int64} (he : e.kind = EventReport)
    (hz : C5Frames.ReadState s e.report = (memberStart s e.«at» ti m).s)
    (hTR : C5Frames.TakenRead s e.report)
    (hT : Taken (memberStart s e.«at» ti m).s e.report) :
    ∃ st, reportOn (memberStart s e.«at» ti m) e.report = reportOn.settleOwed st ∧
      Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) st ∧
      C5Reach.TakeOK e.report st.group ∧
      C5Reach.JoinFrame (putTask s.tasks ti (memberView (s.tasks.getD ti default) m)) st.s.tasks ∧
      st.s.agentWaiters = s.agentWaiters := by
  obtain ⟨st, hR, hX⟩ := C5Reach.reportOn_takenG (t := e.«at») { place := m } hT
  have hG : C5Reach.TakeOK e.report (some { place := m }) := ⟨_, rfl, Or.inl rfl⟩
  have hl : C5Frames.LinesFrom s (putTask s.tasks ti (memberView (s.tasks.getD ti default) m)) :=
    C5Frames.lines_putTask (C5Frames.lines_refl s)
      (C5Frames.linked_of_fields (C5Frames.linked_getD (C5Frames.lines_refl s) ti) rfl rfl)
  have hw := C5Reach.ReachG.waiters hG hR
  have hj := C5Reach.ReachG.tasks hG hR
  exact ⟨st, hX, ReachG.ok_view hG hTR hz hl he hR, hR.take hG, hj, hw⟩

theorem member_reach {ti : Nat} {m : Int64} (he : e.kind = EventReport)
    (hm : reportMember s e.report = (ti, m)) (h0 : m ≠ 0) (hs : memberStanding (s.tasks.getD ti default) m = true)
    (hT : Taken (memberStart s e.«at» ti m).s e.report) :
    ∃ st, reportOn (memberStart s e.«at» ti m) e.report = reportOn.settleOwed st ∧
      Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) st ∧
      C5Reach.TakeOK e.report st.group ∧
      C5Reach.JoinFrame (putTask s.tasks ti (memberView (s.tasks.getD ti default) m)) st.s.tasks ∧
      st.s.agentWaiters = s.agentWaiters :=
  member_reach_view he (C5Frames.readState_member hm h0 hs) (C5Frames.takenRead_of_member hm h0 hs hT) hT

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
    have ht : ∀ n, Ok s e A (if ms.isEmpty then st else Workflow.tellEnded st n) := fun n => by
      split
      · exact h
      · exact Ok.tellEnded h
    by_cases hp : (m.place == carried.place) = true
    · simp only [Workflow.endGroupRunsLoop, hp, ↓reduceIte]
      exact Ok.endGroupRunsLoop ms _ (ht _)
    · simp only [Workflow.endGroupRunsLoop, hp, Bool.false_eq_true, ↓reduceIte]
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
    simp only [Workflow.endMembersHeld]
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
  split
  · rfl
  · split
    · rfl
    · split <;> rfl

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

private theorem endGroupRunsLoop_openRuns {t : Task} {carried : MemberReport} {target : Int64} :
    ∀ (ms : List MemberReport) (acc : Stepping × Notice × StepRecord),
      (endGroupRunsLoop t carried target ms acc).1.s.openRuns = acc.1.s.openRuns
  | [], _ => rfl
  | m :: ms, (st, ended, worked) => by
    have ht (n : Notice) : (if ms.isEmpty then st else tellEnded st n).s.openRuns = st.s.openRuns := by
      split
      · rfl
      · unfold tellEnded
        split <;> rfl
    by_cases hp : (m.place == carried.place) = true
    · simp only [endGroupRunsLoop, hp, ↓reduceIte]
      rw [endGroupRunsLoop_openRuns ms]
      exact ht _
    · simp only [endGroupRunsLoop, hp, Bool.false_eq_true, ↓reduceIte]
      rw [endGroupRunsLoop_openRuns ms]
      exact ht _

private theorem endGroupRunsLoop_group {t : Task} {carried : MemberReport} {target : Int64} :
    ∀ (ms : List MemberReport) (acc : Stepping × Notice × StepRecord),
      (endGroupRunsLoop t carried target ms acc).1.group = acc.1.group
  | [], _ => rfl
  | m :: ms, (st, ended, worked) => by
    have ht (n : Notice) : (if ms.isEmpty then st else tellEnded st n).group = st.group := by
      split
      · rfl
      · unfold tellEnded
        split <;> rfl
    by_cases hp : (m.place == carried.place) = true
    · simp only [endGroupRunsLoop, hp, ↓reduceIte]
      rw [endGroupRunsLoop_group ms]
      exact ht _
    · simp only [endGroupRunsLoop, hp, Bool.false_eq_true, ↓reduceIte]
      rw [endGroupRunsLoop_group ms]
      exact ht _
private def AppendsEffects (a b : Stepping) : Prop :=
  ∃ tail, b.effects = a.effects ++ tail

private theorem AppendsEffects.refl (a : Stepping) : AppendsEffects a a := ⟨[], by simp⟩

private theorem AppendsEffects.trans {a b c : Stepping} (h : AppendsEffects a b) (k : AppendsEffects b c) :
    AppendsEffects a c := by
  obtain ⟨l, hl⟩ := h
  obtain ⟨m, hm⟩ := k
  exact ⟨l ++ m, by rw [hm, hl, List.append_assoc]⟩

private theorem AppendsEffects.emit {a b : Stepping} (h : AppendsEffects a b) (f : Effect) :
    AppendsEffects a (Workflow.emit b f).2 := by
  obtain ⟨tail, he⟩ := h
  exact ⟨tail ++ [_], by rw [emit_eq, he, List.append_assoc]⟩

private theorem returnAttested_appendsEffects (st : Stepping) (ti : Nat) (c : Handoff)
    (hi : ti < st.s.tasks.length) : AppendsEffects st (returnAttested st ti c).2 := by
  by_cases hg : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold returnAttested returnAttestedAt
    simp only [Id.run_bind, Id.run_pure, hg, ↓reduceIte]
    exact AppendsEffects.refl _
  by_cases hf : (failedFor st ti).length == 0
  · unfold returnAttested returnAttestedAt
    simp only [Id.run_bind, Id.run_pure, hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact AppendsEffects.refl _
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hin⟩ := hg'
  obtain ⟨moots, tells, rest, he, -⟩ := input_tells_prefix st ti c hi ha himp hin (by
    intro hn
    exact hf (by simp only [hn, List.length_nil, beq_self_eq_true]))
  exact ⟨moots ++ tells ++ rest, by simpa only [List.append_assoc] using he⟩

private theorem returnWork_appendsEffects (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff)
    (reason : String) (n : Notice) (w : StepRecord) (hi : ti < st.s.tasks.length) :
    AppendsEffects st (returnWork st ti rt c reason n w) := by
  cases hg : st.group with
  | some g =>
    rw [returnWork_group _ _ _ _ _ _ _ hg]
    exact ⟨[], (List.append_nil _).symm⟩
  | none =>
    let P := returnAttested st ti c
    have hP : AppendsEffects st P.2 := returnAttested_appendsEffects st ti c hi
    ok_unfold [Workflow.returnWork]
    simp only [hg]
    change AppendsEffects st (if P.1 = true then _ else _)
    by_cases hp : P.1 = true
    · rw [if_pos hp]
      split
      · exact hP.emit _
      · exact hP
    rw [if_neg hp, show P.2 = st from returnAttested_false (Bool.eq_false_iff.mpr hp)]
    let T := st.s.tasks.getD ti default
    let p := returnPlace T rt
    change AppendsEffects st (if (p == 0) = true then _ else _)
    split
    · exact AppendsEffects.refl _
    · let L := leftFrom st T p
      let U : Task := { T with «at» := p, wait := "", pass := T.pass + 1 }
      let B : Stepping := { L with s.tasks := putTask L.s.tasks ti U }
      let F : Effect := { (default : Effect) with
        kind := EffectEndStep, step := { w with result := ResultFailed, returnedTo := p } }
      let pre := w.generation != 0 && grouped U
      let X := if pre then (emit B F).2 else B
      have hB : AppendsEffects st B := by
        obtain ⟨_, _, tail, he, -⟩ := leftFrom_eq st T p
        exact ⟨tail, congrArg Stepping.effects he⟩
      change AppendsEffects st (if pre = true then enter X U true c reason n
        else (emit (enter X U true c reason n) F).2)
      by_cases hb : pre = true
      · rw [if_pos hb, show X = (emit B F).2 from if_pos hb]
        exact (hB.emit F).trans (enter_append (emit B F).2 U true c reason n).2.2
      · rw [if_neg hb, show X = B from if_neg hb]
        exact (hB.trans (enter_append B U true c reason n).2.2).emit F

private theorem moveOn_appendsEffects (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord) :
    AppendsEffects st (moveOn st ti c n w) := by
  cases hg : st.group with
  | some g =>
    rw [moveOn_group _ _ _ _ _ hg]
    exact AppendsEffects.refl _
  | none =>
    have hp : AppendsEffects st (passAttested st ti).2 := (SettleFrame.passAttested_frame st ti).1.1.2.2.2
    unfold Workflow.moveOn
    simp only [hg, Id.run_bind, Id.run_pure, id_pure, id_run]
    generalize passAttested st ti = R at hp ⊢
    obtain ⟨held, x⟩ := R
    cases held
    · simp only [Bool.false_eq_true, ↓reduceIte]
      let t := x.s.tasks.getD ti default
      let y := mootOwed x (fun o => o.task == t.id && o.place == t.«at») Core.NoLongerWanted
      have hy : AppendsEffects st y := hp.trans (SettleFrame.same_mootOwed _ _ _).2.2.2
      split
      · let z := forgetRunningAgent y t.id
        let B : Stepping := { z with s.tasks := putTask z.s.tasks ti { t with state := doneState y.s t } }
        have hz : AppendsEffects st B := hy.trans (SettleFrame.same_forgetRunningAgent _ _).2.2.2
        exact (hz.trans (SettleFrame.same_tellEnded _ n).2.2.2).emit _
      · let U := { t with «at» := t.«at» + 1 }
        let B : Stepping := { y with s.tasks := putTask y.s.tasks ti U }
        have hz : AppendsEffects st B := hy
        exact (hz.trans (enter_append B U false c "" n).2.2).emit _
    · simp only [↓reduceIte]
      split
      · exact hp.emit _
      · exact hp

private abbrev passClearGate (b : Stepping) (t : Task) (last : MemberReport) : Bool :=
  b.s.attests && last.place < Int64.ofNat t.line.length && !isStepPlace t (last.place + 1) && merges t &&
    b.s.owed.any (fun o => o.task == t.id && o.place == last.place && o.role != last.step.role)

private abbrev passClearMask (b : Stepping) (t : Task) (last : MemberReport) (w : AgentWaiter) : Bool :=
  w.task == t.id && w.generation == b.s.generation && w.place == last.place && tookReport t w.place

private abbrev passClear (b : Stepping) (t : Task) (last : MemberReport) : Stepping :=
  if passClearGate b t last then mootAgentWaits b (passClearMask b t last) Core.EntrySuperseded else b

private theorem passClear_tasks (b : Stepping) (t : Task) (last : MemberReport) :
    (passClear b t last).s.tasks = b.s.tasks := by
  unfold passClear
  split
  · exact Rows.mootAgentWaits_tasks _ _ _
  · rfl

private theorem passClear_kept (b : Stepping) (t : Task) (last : MemberReport) :
    SettleKeeps.Kept b (passClear b t last) := by
  unfold passClear
  split
  · exact SettleKeeps.Kept.mootAgentWaits (SettleKeeps.Kept.refl b)
  · exact SettleKeeps.Kept.refl b

private theorem passClear_appends (b : Stepping) (t : Task) (last : MemberReport) :
    AppendsEffects b (passClear b t last) := by
  unfold passClear
  split
  · obtain ⟨l, hl, -⟩ := (startMoots_mootAgentWaits b (passClearMask b t last) Core.EntrySuperseded).effects
    exact ⟨l, hl⟩
  · exact AppendsEffects.refl b

private theorem passGroup_ended_appends (st : Stepping) (ti : Nat) (reports : List MemberReport) :
    AppendsEffects (endGroupRuns st (st.s.tasks.getD ti default) reports (carriedOf reports false) 0).1
      (passGroup st ti reports) := by
  let t := st.s.tasks.getD ti default
  let last := reports.getLastD default
  let carried := carriedOf reports false
  let E := endGroupRuns st t reports carried 0
  let X := passClear E.1 t last
  let Y : Stepping := { X with
    s.tasks := putTask X.s.tasks ti { t with groupTaken := [], groupReturnTo := 0, «at» := last.place }
    carry := groupReportsOf reports }
  let M := moveOn Y ti (carriedReport carried) E.2.1 E.2.2
  obtain ⟨l, hl⟩ := passClear_appends E.1 t last
  obtain ⟨m, hm⟩ := moveOn_appendsEffects Y ti (carriedReport carried) E.2.1 E.2.2
  unfold AppendsEffects Workflow.passGroup
  dsimp only
  change ∃ tail, ((if reports.any (fun r => r.step.phase == Accepting) then
    { M with effects := markAccepted M.effects Y.effects.length t.id carried.place } else M) : Stepping).effects =
    E.1.effects ++ tail
  split
  · change ∃ tail, markAccepted M.effects Y.effects.length t.id carried.place = E.1.effects ++ tail
    rw [hm, markAccepted_append]
    exact ⟨l ++ m.map (acceptedMark t.id carried.place), by
      rw [show Y.effects = X.effects from rfl, hl, List.append_assoc]⟩
  · change ∃ tail, M.effects = E.1.effects ++ tail
    rw [hm]
    exact ⟨l ++ m, by rw [show Y.effects = X.effects from rfl, hl, List.append_assoc]⟩

private theorem Ok.passClearBefore {b : Stepping} {t : Task} {last : MemberReport} (h : Ok s e A b)
    (hc : ∀ w, passClearGate b t last = true → passClearMask b t last w = true → PassGroupWithdraws s e w) :
    Ok s e A (passClear b t last) := by
  unfold passClear
  split
  · rename_i hGate
    have hM := startMoots_mootAgentWaits b (passClearMask b t last) Core.EntrySuperseded
    obtain ⟨_, he, -⟩ := hM.effects
    refine h.startMoots hM fun f _ hm => ?_
    obtain ⟨w, hw, hMask, hep, hfm⟩ := hm
    rcases h.waiters w hw with hz | hopen
    · exact absurd hz hep
    have hF : ∀ g ∈ b.effects, g ∈ (mootAgentWaits b (passClearMask b t last) Core.EntrySuperseded).effects := by
      intro g hg
      rw [he]
      exact List.mem_append_left _ hg
    obtain ⟨w', hn, hs⟩ := open_names hF hep hopen
    have hG : w.generation = b.s.generation := by
      have hK := hMask
      simp only [passClearMask, Bool.and_eq_true, beq_iff_eq] at hK
      exact hK.1.1.2
    have hCause : PassGroupWithdraws s e w' := by
      obtain ⟨T, hT, Z, ti, hGrp, hId, hLine, hat, hEv, hReady, hAtt, hLt, hStep, hMerge, hTask,
        hPlace, hGen, hPrefixGen, hTaken, hOwe⟩ := hc w hGate hMask
      exact ⟨T, hT, Z, ti, hGrp, hId, hLine, hat, hEv, hReady, hAtt, hLt, hStep, hMerge,
        hs.2.1.trans hTask, hs.2.2.1.trans hPlace, hs.2.2.2.2.trans hGen, hs.2.2.2.2.trans hPrefixGen,
        hs.2.2.1 ▸ hTaken, hOwe⟩
    refine ⟨by rw [hfm], w', ?_, ?_⟩
    · rw [hfm]
      simpa only [agentWaitSubject, startSubject, h.issue] using hn
    · rw [hfm]
      exact Or.inr ⟨Core.EntrySuperseded, Or.inr ⟨rfl, Or.inr (Or.inr (Or.inr (Or.inl hCause)))⟩,
        Or.inl ⟨hs.2.2.2.2.trans (hG.trans h.generation), by simp [hG]⟩⟩
  · exact h

private theorem fallbackWaits_cases (b : Stepping) (t : Task) :
    mootFallbackReturnWaits b t = b ∨
      FallbackWaitGate b t ∧ mootFallbackReturnWaits b t =
        mootAgentWaits b (fallbackWaitMask b t (stepAt t t.«at»).1) Core.EntrySuperseded := by
  unfold mootFallbackReturnWaits
  split
  · exact Or.inl rfl
  · rename_i hn
    have hg := Bool.of_not_eq_true hn
    simp only [Bool.or_eq_false_iff, Bool.not_eq_false'] at hg
    cases hs : stepAt t t.«at» with
    | mk head ok =>
      cases ok
      · exact Or.inl rfl
      · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
        split
        · split
          · exact Or.inl rfl
          · rename_i hf
            have hGate : FallbackWaitGate b t := by
              unfold FallbackWaitGate
              rw [hs]
              exact ⟨hg.1.1.1, hg.1.1.2, rfl, Bool.of_not_eq_true hf⟩
            exact Or.inr ⟨hGate, rfl⟩
        · exact Or.inl rfl

private theorem fallbackWaits_shape (b : Stepping) (t : Task) :
    ∃ ws n fs, mootFallbackReturnWaits b t =
      { b with s.agentWaiters := ws, s.lastEffect := n, effects := fs } := by
  rcases fallbackWaits_cases b t with he | ⟨_, he⟩
  · exact ⟨_, _, _, he⟩
  · rw [he, Rows.EnterExact.mootAgentWaits_spec]
    exact ⟨_, _, _, rfl⟩

private theorem fallbackWaits_fields (b : Stepping) (t : Task) :
    (mootFallbackReturnWaits b t).s.tasks = b.s.tasks ∧
      (mootFallbackReturnWaits b t).s.openRuns = b.s.openRuns := by
  obtain ⟨_, _, _, he⟩ := fallbackWaits_shape b t
  rw [he]
  exact ⟨rfl, rfl⟩

private theorem fallbackWaits_appends (b : Stepping) (t : Task) :
    AppendsEffects b (mootFallbackReturnWaits b t) := by
  rcases fallbackWaits_cases b t with he | ⟨_, he⟩
  · rw [he]
    exact AppendsEffects.refl _
  · rw [he]
    obtain ⟨tail, hTail, -⟩ := (startMoots_mootAgentWaits b
      (fallbackWaitMask b t (stepAt t t.«at»).1) Core.EntrySuperseded).effects
    exact ⟨tail, hTail⟩

private theorem Ok.fallbackReturnWaits {b : Stepping} {t : Task} (h : Ok s e A b)
    (hc : ∀ w a, a ∈ b.s.agentWaiters → SameStart w a → w.generation = s.generation →
      FallbackWaitGate b t → fallbackWaitMask b t (stepAt t t.«at»).1 a = true → FallbackReturnWithdraws s e w) :
    Ok s e A (mootFallbackReturnWaits b t) := by
  rcases fallbackWaits_cases b t with he | ⟨hg, he⟩
  · rwa [he]
  · rw [he]
    let mask := fallbackWaitMask b t (stepAt t t.«at»).1
    have hM := startMoots_mootAgentWaits b mask Core.EntrySuperseded
    obtain ⟨_, heff, -⟩ := hM.effects
    refine h.startMoots hM fun f _ hm => ?_
    obtain ⟨a, ha, hm, hep, hfm⟩ := hm
    rcases h.waiters a ha with hz | hopen
    · exact absurd hz hep
    have hF : ∀ g ∈ b.effects, g ∈ (mootAgentWaits b mask Core.EntrySuperseded).effects := by
      intro g hg
      rw [heff]
      exact List.mem_append_left _ hg
    obtain ⟨w, hn, hs⟩ := open_names hF hep hopen
    have hG : a.generation = b.s.generation := by
      have hK := hm
      dsimp only [mask] at hK
      simp only [fallbackWaitMask, Bool.and_eq_true, beq_iff_eq] at hK
      exact hK.1.1.1.1.2
    have hwg := hs.2.2.2.2.trans (hG.trans h.generation)
    refine ⟨by rw [hfm], w, ?_, ?_⟩
    · rw [hfm]
      simpa only [agentWaitSubject, startSubject, h.issue] using hn
    · rw [hfm]
      exact Or.inr ⟨Core.EntrySuperseded, Or.inr ⟨rfl, Or.inr (Or.inr (Or.inr
        (Or.inr (hc w a ha hs hwg hg hm))))⟩, Or.inl ⟨hwg, by simp [hG]⟩⟩

/-- The group's pass: each member's run ends, and the task moves on once past its group's last member, which the
event sends its group past (`C5Frames.GroupTarget`). -/
theorem Ok.passGroup {st : Stepping} {ti : Nat} {reports : List MemberReport} (h : Ok s e A st)
    (hk : MoveEntryEvent s e st)
    (hent : EntersBy s e (st.s.tasks.getD ti default).id ((reports.getLastD default).place + 1))
    (hidx : C5Frames.DistinctTasks s → taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true))
    (hwithdraw : let t := st.s.tasks.getD ti default
      let last := reports.getLastD default
      let b := (Workflow.endGroupRuns st t reports (carriedOf reports false) 0).1
      ∀ w, passClearGate b t last = true → passClearMask b t last w = true → PassGroupWithdraws s e w) :
    Ok s e A (passGroup st ti reports) := by
  unfold Workflow.passGroup
  dsimp only
  generalize hEq : Workflow.endGroupRuns st (st.s.tasks.getD ti default) reports (carriedOf reports false) 0 = E
  have hE : Ok s e A E.1 := by rw [← hEq]; exact Ok.endGroupRuns h
  have hEt : E.1.s.tasks = st.s.tasks := by rw [← hEq]; exact endGroupRuns_tasks _ _ _ _ _
  have hEr : E.1.s.openRuns = st.s.openRuns := by
    rw [← hEq]
    exact endGroupRunsLoop_openRuns reports (st, default, default)
  let t := st.s.tasks.getD ti default
  let last := reports.getLastD default
  let X := passClear E.1 t last
  have hX : Ok s e A X := hE.passClearBefore (by rw [← hEq]; exact hwithdraw)
  have hXt : X.s.tasks = st.s.tasks := (passClear_tasks E.1 t last).trans hEt
  have hXr : X.s.openRuns.Sublist st.s.openRuns := by
    rw [← hEr]
    exact (passClear_kept E.1 t last).2.1.1
  have hV : C5Frames.Linked s { st.s.tasks.getD ti default with
      groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place } :=
    C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl
  have hY : Ok s e A { { X with
      s.tasks := putTask X.s.tasks ti { t with groupTaken := [], groupReturnTo := 0, «at» := last.place } } with
      carry := groupReportsOf reports } :=
    ok_update hX (C5Frames.lines_putTask hX.lines hV)
  have hmv : MovesOn s e { { X with
      s.tasks := putTask X.s.tasks ti { t with groupTaken := [], groupReturnTo := 0, «at» := last.place } } with
      carry := groupReportsOf reports } ti :=
    movesOn_put (l := st.s.tasks) (V := { st.s.tasks.getD ti default with
        groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place })
      (by show putTask X.s.tasks ti _ = _; rw [hXt]) hidx rfl
      (fun _ => hent)
  have hK : MoveEntryEvent s e { { X with
      s.tasks := putTask X.s.tasks ti { t with groupTaken := [], groupReturnTo := 0, «at» := last.place } } with
      carry := groupReportsOf reports } := by
    rcases hk with h | h | h | ⟨he, ha, hr⟩
    · exact Or.inl h
    · exact Or.inr (Or.inl h)
    · exact Or.inr (Or.inr (Or.inl h))
    · exact Or.inr (Or.inr (Or.inr ⟨he, ha, fun r hm => hr r (hXr.subset hm)⟩))
  have hM := Ok.moveOn (c := carriedReport (carriedOf reports false)) (n := E.2.1) (w := E.2.2) hY hK hmv
  split
  · exact ok_update (ok_markAccepted hM) hM.lines
  · exact ok_update hM hM.lines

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
  Or.inl (Or.inl ⟨he, hT, Or.inr (Or.inr (Or.inl ⟨ha, hl, U, hU, rfl, hr, Or.inl hw, rfl⟩))⟩)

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

theorem afterMemberReport_eq (X : Stepping) (ti : Nat) (first : Int64) (inputWaiters : List AgentWaiter) :
    afterMemberReport X ti first inputWaiters =
      if (X.group.getD { place := 0 }).settle then
        settleAttestations (if (X.group.getD { place := 0 }).reported then
          settleGroup (forgetMember (afterTake X ti first)
            (memberTaskAfter (X.s.tasks.getD ti default) (X.group.getD { place := 0 }) first).id
            (X.group.getD { place := 0 }).place) ti inputWaiters
        else afterTake X ti first)
      else (if (X.group.getD { place := 0 }).reported then
          settleGroup (forgetMember (afterTake X ti first)
            (memberTaskAfter (X.s.tasks.getD ti default) (X.group.getD { place := 0 }) first).id
            (X.group.getD { place := 0 }).place) ti inputWaiters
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

/-- The events that settle a group of joined steps (`settleGroup`): a member's report its take took, or the own pull
request's event of the group's task (`pullRequestEvent`'s group branch, Go `held.go:22-29`). -/
def GroupEv (s : State) (e : Event) : Prop :=
  e.kind = EventReport ∧ C5Frames.TakenRead s e.report ∨ e.kind = EventPullRequest

def GroupEventFor (s : State) (e : Event) (Z : Stepping) (ti : Nat) (T : Task) : Prop :=
  GroupEv s e ∨ C5Frames.SignOffMemberAt s e ti T ∧ Z = C5Frames.signOffGroupPrefix s e ti T

/-- A group's settling event is one `C5Frames.GroupTarget` reads. -/
theorem GroupEv.target (h : GroupEv s e) :
    e.kind = EventReport ∨ e.kind = EventPullRequest ∨ e.kind = EventAwaitAgent ∨ e.kind = EventAgentAvailable ∨
      e.kind = EventSettle :=
  h.elim (fun h => Or.inl h.1) fun h => Or.inr (Or.inl h)

theorem GroupEv.kinds (h : GroupEv s e) : e.kind = EventReport ∨ e.kind = EventPullRequest :=
  h.elim (fun h => Or.inl h.1) Or.inr

/-- What `settleGroup` meets: the task at `ti`, standing at its group, of the input task `T`'s id, line, place, state
and wait, at an event that settles the group (`GroupEv`); its step to return to is `T`'s or a return place of `T`
the report's take names. -/
structure GroupAt (s : State) (e : Event) (Z : Stepping) (ti : Nat) (T : Task) : Prop where
  mem : T ∈ s.tasks
  lt : ti < Z.s.tasks.length
  id : (Z.s.tasks.getD ti default).id = T.id
  line : (Z.s.tasks.getD ti default).line = T.line
  at_ : (Z.s.tasks.getD ti default).«at» = T.«at»
  state : (Z.s.tasks.getD ti default).state = T.state
  wait : (Z.s.tasks.getD ti default).wait = T.wait
  grouped : grouped T = true
  ev : GroupEventFor s e Z ti T
  ret : (Z.s.tasks.getD ti default).groupReturnTo = T.groupReturnTo ∨
    ∃ x, (x = 0 ∨ x = e.report.returnTo) ∧ (Z.s.tasks.getD ti default).groupReturnTo = returnPlace T x
  idx : C5Frames.DistinctTasks s → taskIndex Z.s.tasks T.id = (ti, true)

private theorem signOffGroupPrefix_runs (s : State) (e : Event) (i : Nat) (t : Task) :
    (C5Frames.signOffGroupPrefix s e i t).s.openRuns = s.openRuns := by
  unfold C5Frames.signOffGroupPrefix forgetMember
  dsimp only
  split <;> rfl

private theorem GroupAt.moveEntryEvent {Z b : Stepping} {ti : Nat} {T : Task} (hga : GroupAt s e Z ti T)
    (hmem : ∀ r ∈ b.s.openRuns, r ∈ Z.s.openRuns) : MoveEntryEvent s e b := by
  rcases hga.ev with he | ⟨ha, hz⟩
  · exact he.elim (fun h => Or.inl h.1) (fun h => Or.inr (Or.inl h))
  · refine Or.inr (Or.inr (Or.inr ⟨ha.1, ⟨ti, T, ha.2.1, ha.2.2.1⟩, fun r hr => ?_⟩))
    rw [← signOffGroupPrefix_runs s e ti T, ← hz]
    exact hmem r hr

/-- A place of the group's stored members is one the event sends the group to (`C5Frames.GroupTarget`). -/
theorem GroupAt.enters {Z : Stepping} {ti : Nat} {T : Task} {q : Int64} (hga : GroupAt s e Z ti T)
    (he : GroupEv s e) (hq : q ∈ wholeGroupOf T) : EntersBy s e (Z.s.tasks.getD ti default).id q :=
  Or.inr ⟨T, hga.mem, hga.id.symm, hga.grouped, Or.inl ⟨he.target, Or.inl hq⟩⟩

/-- A member of the group's active members is one the event sends the group to. -/
theorem GroupAt.enters_member {Z : Stepping} {ti : Nat} {T : Task} {q : Int64} (hga : GroupAt s e Z ti T)
    (hq : q ∈ groupOf T) : EntersBy s e (Z.s.tasks.getD ti default).id q := by
  rcases hga.ev with he | ⟨hs, hZ⟩
  · exact hga.enters he (mem_wholeGroupOf_of_mem_groupOf hq)
  · refine Or.inr ⟨T, hga.mem, hga.id.symm, hga.grouped, Or.inr ⟨ti, hs, ?_⟩⟩
    dsimp only
    rw [← hZ, groupOf_congr hga.line hga.at_]
    exact Or.inl hq

/-- The place past the group's last member is one the event sends the group to (a pass). -/
theorem GroupAt.enters_past {Z : Stepping} {ti : Nat} {T : Task} (hga : GroupAt s e Z ti T) :
    EntersBy s e (Z.s.tasks.getD ti default).id ((groupOf T).getLastD T.«at» + 1) := by
  rcases hga.ev with he | ⟨hs, hZ⟩
  · exact Or.inr ⟨T, hga.mem, hga.id.symm, hga.grouped, Or.inl ⟨he.target, Or.inr (Or.inl rfl)⟩⟩
  · refine Or.inr ⟨T, hga.mem, hga.id.symm, hga.grouped, Or.inr ⟨ti, hs, ?_⟩⟩
    dsimp only
    rw [← hZ, groupOf_congr hga.line hga.at_, hga.at_]
    exact Or.inr (Or.inl rfl)

/-- The place a return of a member reaches is one the event sends the group to. -/
theorem GroupAt.enters_return {Z : Stepping} {ti : Nat} {T : Task} {p x : Int64} (hga : GroupAt s e Z ti T)
    (he : GroupEv s e) (hp : p ∈ groupOf T) (hx : x = e.report.returnTo ∨ x = T.groupReturnTo ∨ x = 0) :
    EntersBy s e (Z.s.tasks.getD ti default).id (returnPlace (memberView T p) x) :=
  Or.inr ⟨T, hga.mem, hga.id.symm, hga.grouped, Or.inl ⟨he.target, Or.inr (Or.inr ⟨p, hp, x, hx, rfl⟩)⟩⟩

/-- The task's own place is a member of its group. -/
theorem GroupAt.at_mem {Z : Stepping} {ti : Nat} {T : Task} (hga : GroupAt s e Z ti T) : T.«at» ∈ groupOf T := by
  obtain ⟨rest, hr⟩ := groupOf_head T
  rw [hr]
  exact List.mem_cons_self

/-- The group's own `returnPlace` of its step to return to, or of none, is a place the event sends it to. -/
theorem GroupAt.enters_returnPlace {Z : Stepping} {ti : Nat} {T : Task} {x : Int64} (hga : GroupAt s e Z ti T)
    (he : GroupEv s e) (hx : x = e.report.returnTo ∨ x = T.groupReturnTo ∨ x = 0) :
    EntersBy s e (Z.s.tasks.getD ti default).id (returnPlace T x) := by
  have h := hga.enters_return he hga.at_mem hx
  rwa [show memberView T T.«at» = T by cases T; rfl] at h

private theorem GroupAt.enters_earlier {Z : Stepping} {ti : Nat} {T : Task} {place : Int64}
    (hga : GroupAt s e Z ti T) (hwhole : place ∈ wholeGroupOf T)
    (hn : place ≠ 0) (hmain : onMain (Z.s.tasks.getD ti default) = false)
    (hplace : place = unreadyEarlier Z.s (Z.s.tasks.getD ti default) (groupHead Z.s (Z.s.tasks.getD ti default))) :
    EntersBy s e (Z.s.tasks.getD ti default).id place := by
  rcases hga.ev with he | ⟨hs, hZ⟩
  · exact hga.enters he hwhole
  · refine Or.inr ⟨T, hga.mem, hga.id.symm, hga.grouped, Or.inr ⟨ti, hs, ?_⟩⟩
    dsimp only
    rw [← hZ]
    exact Or.inr (Or.inr ⟨hmain, Or.inl ⟨hn, hplace⟩⟩)

private theorem GroupAt.entryRetirement {Z X : Stepping} {ti : Nat} {T U : Task} {mb : Bool} {c : Handoff}
    {reason : String} {n : Notice} (hga : GroupAt s e Z ti T) (hX : X.s.openRuns.Sublist Z.s.openRuns) :
    EntryRetirement s e A X U mb c reason n := by
  intro _ hB hg hM r hr hgen htask hlo hhi
  have hOld : r ∈ Z.s.openRuns :=
    hX.subset ((entryPrefix_openRuns X U mb c reason n).subset hr)
  exact entry_runEnd_of_move (hga.moveEntryEvent (fun _ h => h)) (C5Frames.linked_getD hB.lines _)
    hg hM hOld (hgen.trans hB.generation) htask hlo hhi

/-- The group entered again from an earlier member (`enterGroupAgain`): the starts owed at the places it leaves are
withdrawn, no longer wanted, since the event sends the group to `place`, which is before each of them
(`at_le_of_mem_groupOf`); the task stands there and enters (`Ok.enter`). -/
theorem Ok.enterGroupAgain {Z : Stepping} {ti : Nat} {T : Task} {place : Int64} (h : Ok s e A Z)
    (hga : GroupAt s e Z ti T) (hp : place ∈ wholeGroupOf T) (hlt : place.toInt < T.«at».toInt)
    (hn : place ≠ 0) (hmain : onMain (Z.s.tasks.getD ti default) = false)
    (hchoice : place = unreadyEarlier Z.s (Z.s.tasks.getD ti default) (groupHead Z.s (Z.s.tasks.getD ti default))) :
    Ok s e A (enterGroupAgain Z ti place) := by
  have hent : EntersBy s e (Z.s.tasks.getD ti default).id place := hga.enters_earlier hp hn hmain hchoice
  have hM : Ok s e A (mootOwed Z
      (fun o => o.task == (Z.s.tasks.getD ti default).id &&
        (groupOf (Z.s.tasks.getD ti default)).contains o.place) Core.NoLongerWanted) := by
    refine ok_moot_left_of h (fun o ho => by simpa using ((Bool.and_eq_true _ _).mp ho).1) fun o ho _ => ?_
    obtain ⟨-, hmem⟩ := (Bool.and_eq_true _ _).mp ho
    refine ⟨place, ?_, hent.merge⟩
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
  refine Ok.enterRetiring (ok_update hM (C5Frames.lines_putTask hM.lines hlink)) hlink
    ?_ (fun _ => hent) ?_
  · exact hga.entryRetirement (SettleKeeps.Kept.mootOwed (SettleKeeps.Kept.refl Z)).2.1.1
  · intro hd
    refine ⟨ti, stands_put' ?_ (by rw [C5Reach.mootOwed_tasks])⟩
    rw [C5Reach.mootOwed_tasks, hga.id]
    exact hga.idx hd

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
  repeat' split
  all_goals first | exact hb | exact Or.inl rfl | exact Or.inr (Or.inl rfl) | exact Or.inr (Or.inr rfl)

/-- The earlier member a group's settle reads (`unreadyEarlier`) is none, or a member of the stored group before the
task's place: the loop reads `wholeGroupOf t` and stops at the first place that is not before `t`'s own. -/
theorem unreadyEarlier_mem (s : State) (t : Task) (head : String) :
    unreadyEarlier s t head = 0 ∨
      (unreadyEarlier s t head ∈ wholeGroupOf t ∧ (unreadyEarlier s t head).toInt < t.«at».toInt) := by
  generalize hx : unreadyEarlier s t head = x
  unfold unreadyEarlier at hx
  dsimp only [Id.run, pure, bind] at hx
  have key : ∀ (f : Int64 → Option Int64 × PUnit → Id (ForInStep (Option Int64 × PUnit))),
      (∀ a ∈ wholeGroupOf t, ∀ b : Option Int64 × PUnit, ∀ v, (Id.run (f a b)).value.1 = some v →
        v = 0 ∨ (v ∈ wholeGroupOf t ∧ v.toInt < t.«at».toInt)) →
      ∀ v, (Id.run (forIn (wholeGroupOf t) ((none : Option Int64), ()) f)).1 = some v →
        v = 0 ∨ (v ∈ wholeGroupOf t ∧ v.toInt < t.«at».toInt) := by
    intro f hf
    exact forIn_inv (fun b : Option Int64 × PUnit =>
        ∀ v, b.1 = some v → v = 0 ∨ (v ∈ wholeGroupOf t ∧ v.toInt < t.«at».toInt))
      (fun v h => by simp at h) (fun a ha b _ v hv => hf a ha b v hv)
  split at hx
  all_goals first
    | (subst hx; exact Or.inl rfl)
    | (rename_i v hv
       subst hx
       refine key _ (fun a ha b w hw => ?_) _ hv
       revert hw
       dsimp only [Id.run, pure, bind]
       intro hw
       by_cases hge : a ≥ t.«at»
       · simp only [hge, ↓reduceIte, ForInStep.value, Option.some.injEq] at hw
         exact Or.inl hw.symm
       · have hlt : a.toInt < t.«at».toInt := Int64.lt_iff_toInt_lt.mp (Int64.not_le.mp hge)
         simp only [hge, ↓reduceIte] at hw
         revert hw
         repeat' split
         all_goals
           intro hw
           simp only [ForInStep.value, Option.some.injEq, reduceCtorEq] at hw
         all_goals (subst hw; exact Or.inr ⟨ha, hlt⟩))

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
  have key : ∀ {X : Stepping}, Ok s e A X → Ok s e A { X with carry := [] } := fun hX => ok_update hX hX.lines
  unfold Workflow.startMemberWait
  try dsimp only
  apply key
  exact Ok.enterReady
    (t := memberView (st.s.tasks.getD ti default) (st.s.agentWaiters.getD i default).place)
    (Pending.of_ok (ok_update h1 h1.lines))
    (C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl) rfl hent

/-! ### The group's settle (`settleGroup`) -/

theorem findIdx_getD_pred {α : Type} [Inhabited α] {l : List α} {p : α → Bool}
    (h : (l.findIdx? p).getD l.length < l.length) : p (l.getD ((l.findIdx? p).getD l.length) default) = true := by
  cases hf : l.findIdx? p with
  | none => simp [hf] at h
  | some j =>
    obtain ⟨hj, hp, -⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    simpa [List.getD_eq_getElem?_getD, hj] using hp

/-- The element at an index below the length is an element of the list. -/
theorem getD_mem_of_lt {α : Type} [Inhabited α] {l : List α} {i : Nat} (h : i < l.length) :
    l.getD i default ∈ l := by
  simpa [List.getD_eq_getElem?_getD, h] using List.getElem_mem h

theorem set_getD_fields {l : List Task} {i : Nat} {x : Task} (h1 : x.id = (l.getD i default).id)
    (h2 : x.«at» = (l.getD i default).«at») :
    ((l.set i x).getD i default).id = (l.getD i default).id ∧
      ((l.set i x).getD i default).«at» = (l.getD i default).«at» := by
  by_cases hlt : i < l.length
  · rw [C5Frames.getD_set_self hlt]
    exact ⟨h1, h2⟩
  · rw [List.set_eq_of_length_le (Nat.le_of_not_gt hlt)]
    exact ⟨rfl, rfl⟩

/-- The wait for attestation keeps the id and the place of the task it holds. -/
theorem waitAttestation_getD (st : Stepping) (ti : Nat) :
    ((waitAttestation st ti).s.tasks.getD ti default).id = (st.s.tasks.getD ti default).id ∧
      ((waitAttestation st ti).s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» := by
  unfold waitAttestation
  dsimp only
  split
  · rw [forgetRunningAgent_tasks, C5Reach.mootOwed_tasks]
    exact set_getD_fields rfl rfl
  · exact ⟨rfl, rfl⟩

/-- The place after a task's own is a member of its active group, or its active group is its place alone. -/
theorem at_succ_target (t : Task) : t.«at» + 1 ∈ groupOf t ∨ (groupOf t).getLastD t.«at» = t.«at» := by
  unfold groupOf groupAfter
  split
  · exact Or.inr rfl
  · generalize t.line.length = n
    cases n with
    | zero => exact Or.inr rfl
    | succ n =>
      simp only [groupAfterLoop]
      split
      · exact Or.inl (by simp)
      · exact Or.inr rfl

/-- The place after the group's task's own is one the event sends the group to: a member, or past the last. -/
theorem GroupAt.enters_next {Z : Stepping} {ti : Nat} {T : Task} (hga : GroupAt s e Z ti T) :
    EntersBy s e (Z.s.tasks.getD ti default).id (T.«at» + 1) := by
  rcases at_succ_target T with h | h
  · exact hga.enters_member h
  · have hp := hga.enters_past
    rwa [h] at hp

theorem returnPlace_idem (t : Task) (x : Int64) : returnPlace t (returnPlace t x) = returnPlace t x := by
  generalize hr : returnPlace t x = r
  unfold returnPlace at hr ⊢
  by_cases hr0 : r > 0
  · simp only [hr0, ↓reduceIte]
  · simp only [hr0, ↓reduceIte]
    by_cases hx : x > 0
    · simp only [hx, ↓reduceIte] at hr
      exact absurd (hr ▸ hx) hr0
    · simp only [hx, ↓reduceIte] at hr
      exact hr

/-- A predicate each pass of a fold keeps, reading that the element is one of the list's, holds of its result. -/
theorem foldl_cases_mem {α β : Type} (P : β → Prop) (f : β → α → β) :
    ∀ (l : List α) (init : β), P init → (∀ b, ∀ a ∈ l, P b → P (f b a)) → P (l.foldl f init)
  | [], _, h, _ => h
  | a :: l, init, h, hf => foldl_cases_mem P f l (f init a) (hf init a List.mem_cons_self h)
      fun b x hx hb => hf b x (List.mem_cons_of_mem _ hx) hb

theorem rerunsOf_mem {reports stale : List MemberReport} {reason again : String} {x : MemberReport × String}
    (h : x ∈ rerunsOf reports stale reason again) : x.1 ∈ reports := by
  unfold rerunsOf at h
  dsimp only at h
  obtain ⟨m, hm, hx⟩ := List.mem_filterMap.mp h
  split at hx
  · injection hx with hx
    subst hx
    exact hm
  · split at hx
    · injection hx with hx
      subst hx
      exact hm
    · cases hx

theorem mem_reports_place {st : Stepping} {t : Task} {m : MemberReport}
    (h : m ∈ (groupOf t).map (readMember st t)) : m.place ∈ groupOf t := by
  obtain ⟨p, hp, rfl⟩ := List.mem_map.mp h
  rw [readMember_place]
  exact hp

/-- With no verifier, the failed input takes the ordinary `returnInputStep` path. The verifying case is handled
by `waitVerifying`, after the same skip guard. -/
theorem returnFailedInput_eq (st : Stepping) (task : String) (f : GroupFailure) (carried : Handoff)
    (hv : aTaskVerifies st.s.tasks = false) :
    returnFailedInput st task f carried =
      returnInputStep st { (default : Task) with id := task, «at» := f.place } f.row carried f.input := by
  by_cases hc : (!revocable (st.s.tasks.getD (taskIndex st.s.tasks f.input).1 default) ||
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks f.input).1 default) == 0) = true
  · rw [returnInputStep_skipped _ _ _ _ _ hc]
    unfold returnFailedInput
    simp only [hc, ↓reduceIte]
  · have hc' : (!revocable (st.s.tasks.getD (taskIndex st.s.tasks f.input).1 default) ||
        lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks f.input).1 default) == 0) = false :=
      Bool.eq_false_iff.mpr hc
    rw [← returnInput_returnInputStep _ _ _ _ _ hc']
    unfold returnFailedInput
    simp only [hc', hv, Bool.false_eq_true, ↓reduceIte] <;> rfl

theorem forgetMember_agentWaiters (st : Stepping) (task : String) (place : Int64) :
    (forgetMember st task place).s.agentWaiters = st.s.agentWaiters := by
  unfold Workflow.forgetMember
  split <;> rfl

/-- The tasks a member's report leaves before its group settles wait for attestation only as the input's do: the
member's task waits for nothing. -/
theorem inputWaits_pre {st : Stepping} {ti : Nat} {m : Int64} {U' : Task}
    (hPl : C5Reach.Places st.s.tasks = C5Reach.Places (putTask s.tasks ti (memberView (s.tasks.getD ti default) m)))
    (hU' : U'.wait ≠ WaitAttestation) (hv : (s.tasks.getD ti default).wait ≠ WaitAttestation) :
    ∀ U ∈ putTask st.s.tasks ti U', U.state = TaskRunning → U.wait = WaitAttestation →
      ∃ t0 ∈ s.tasks, t0.id = U.id ∧ t0.«at» = U.«at» ∧ t0.state = TaskRunning ∧ t0.wait = WaitAttestation := by
  intro U hU hr hw
  rcases List.mem_or_eq_of_mem_set hU with hU | rfl
  · obtain ⟨u, hu, hid, hat, hst, hwt⟩ := places_mem hPl hU
    rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · exact ⟨u, hu, hid, hat, hst.trans hr, hwt.trans hw⟩
    · exact absurd (hwt.trans hw) hv
  · exact absurd hw hU'

/-! #### The members whose agents the report freed start (`startWaitingMembers`) -/

/-- Each start is of a wait for a member of the task's active group, with a nonzero episode present in the input queue.
A predicate that such a start preserves still holds after `startWaitingMembers`. -/
theorem startWaitingMembers_inv (P : Stepping → Prop) {st : Stepping} {ti : Nat} {inputWaiters : List AgentWaiter}
    (h0 : P st)
    (hstep : ∀ (b : Stepping) (i : Nat), P b → i < b.s.agentWaiters.length →
      (b.s.agentWaiters.getD i default).task = (st.s.tasks.getD ti default).id →
      (b.s.agentWaiters.getD i default).place ∈ groupOf (st.s.tasks.getD ti default) →
      (b.s.agentWaiters.getD i default).episode ≠ 0 →
      invalidAgentWait b.s (b.s.agentWaiters.getD i default) = "" →
      (∃ w ∈ inputWaiters, SameStart w (b.s.agentWaiters.getD i default)) → P (startMemberWait b ti i)) :
    P (startWaitingMembers st ti inputWaiters) := by
  unfold Workflow.startWaitingMembers
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact h0
  · refine forIn_inv P h0 fun p hp b hb => ?_
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
    split
    · exact hb
    · rename_i hlen
      split
      · exact hb
      · rename_i hprior
        split
        · exact hb
        · rename_i hblocked
          have hlt := Nat.lt_of_not_le hlen
          have hpr := findIdx_getD_pred hlt
          simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq] at hpr
          obtain ⟨⟨h1, h2⟩, h3⟩ := hpr
          have hv := (Bool.or_eq_false_iff.mp (Bool.eq_false_iff.mpr hblocked)).1
          refine hstep b _ hb hlt h1 (by rw [h2]; exact hp) h3 (bne_eq_false_iff_eq.mp hv) ?_
          simp only [Bool.not_eq_true', Bool.not_eq_false] at hprior
          obtain ⟨q, hq, hkey⟩ := List.any_eq_true.mp hprior
          simp only [Bool.and_eq_true, beq_iff_eq, and_assoc] at hkey
          exact ⟨q, hq, hkey⟩

theorem enterReady_ids {X : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fa : Bool}
    {c : Handoff} {n : Notice} {fd : FailedInput} {j : Nat} {fresh : Bool}
    (hti : taskIndex X.s.tasks t.id = (j, true)) :
    (enterReady X t step claim mb c reason n fa fd fresh).s.tasks.map (·.id) = X.s.tasks.map (·.id) :=
  (SettleFrame.frame_enterReady X t step claim mb c reason n fa fd j hti (fresh := fresh)).1.2.2.1

theorem enterMember_ids {X : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff} {reason : String}
    {told : Notice} {fa : Bool} {fd : FailedInput} {j : Nat} (hti : taskIndex X.s.tasks t.id = (j, true)) :
    (enterMember X t p mb c reason told fa fd).s.tasks.map (·.id) = X.s.tasks.map (·.id) :=
  (SettleFrame.frame_enterMember X t p mb c reason told fa fd j hti).1.2.2.1

/-- A member's start writes the task of its id only. -/
theorem startMemberWait_ids {st : Stepping} {ti i : Nat}
    (hti : taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true)) :
    (startMemberWait st ti i).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  unfold Workflow.startMemberWait
  dsimp only
  exact enterReady_ids (j := ti) (fresh := (st.s.agentWaiters.getD i default).start.fresh) hti

/-- The members whose agents the report freed start: each a wait of a standing member of the group (`StartsAt`'s third
case), entered at its own place, a member the event sends the group to. -/
private theorem invalidAgentWait_marks {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    w.generation = s.generation ∧ tookReport (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = false := by
  unfold invalidAgentWait invalidAgentWaitAt at h
  simp only [Id.run, pure, bind] at h
  split at h
  · exact ((by decide : Core.RunEnd ≠ "") h).elim
  rename_i hg
  split at h
  · exact ((by decide : Core.TaskWithdrawn ≠ "") h).elim
  split at h
  · exact ((by decide : Core.EntrySuperseded ≠ "") h).elim
  rename_i ht
  exact ⟨bne_eq_false_iff_eq.mp (Bool.eq_false_iff.mpr hg),
    (Bool.or_eq_false_iff.mp (Bool.eq_false_iff.mpr ht)).1⟩

theorem Ok.startWaitingMembers {Z : Stepping} {ti : Nat} {T : Task} (h : Ok s e A Z) (hga : GroupAt s e Z ti T)
    (hrun : T.state = TaskRunning) (hwait : T.wait = "") :
    Ok s e A (startWaitingMembers Z ti s.agentWaiters) := by
  have hT : ∀ p ∈ groupOf (Z.s.tasks.getD ti default), p ∈ groupOf T := fun p hp => by
    rwa [groupOf_congr hga.line hga.at_] at hp
  have hms : ∀ p ∈ groupOf T, memberStanding T p = true := fun p hp => by
    simp [memberStanding, hrun, hwait, hga.grouped, List.contains_iff_mem, hp]
  refine (startWaitingMembers_inv (inputWaiters := s.agentWaiters)
    (fun b : Stepping => Ok s e A b ∧ b.s.tasks = Z.s.tasks) ⟨h, rfl⟩ ?_).1
  intro b i hb _ htask hplace hep hv hsource
  obtain ⟨hbo, hbt⟩ := hb
  obtain ⟨w, hw, hsame⟩ := hsource
  refine ⟨Ok.startMemberWait hbo hep (fun w' hs => ?_) (fun _ => ?_), ?_⟩
  · have h := SameStart.trans hsame ⟨hs.1.symm, hs.2.1.symm, hs.2.2.1.symm, hs.2.2.2.1.symm, hs.2.2.2.2.symm⟩
    rcases hga.ev with he | ⟨hSign, hZ⟩
    · refine startsAt_member he.kinds hw h hga.mem ?_ ?_
      · rw [hs.2.1, htask, hga.id]
      · rw [hs.2.2.1]
        exact hms _ (hT _ hplace)
    · obtain ⟨hgen, hTaken⟩ := invalidAgentWait_marks hv
      refine Or.inr ⟨ti, T, w, hSign, hw, hsame.2.1.trans (htask.trans hga.id), h.1,
        hsame.2.2.2.2.trans (hgen.trans hbo.generation), ?_, ?_, ?_⟩
      · simp only [hbo.issue, agentWaitSubject, hsame.2.1, hsame.2.2.1, hsame.2.2.2.1]
      · rw [← hZ, hsame.2.2.1]
        simp only [memberStanding, Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, List.contains_iff_mem]
        exact ⟨⟨⟨Or.inl (hga.state.trans hrun), hga.wait.trans hwait⟩,
          (grouped_congr hga.line hga.at_).trans hga.grouped⟩, hplace⟩
      · rw [← hZ, ← hbt, hsame.2.1, hsame.2.2.1]
        exact hTaken
  · rw [hbt]
    exact (hga.enters_member (hT _ hplace)).merge
  · have hsp : isStepPlace (b.s.tasks.getD ti default) (b.s.agentWaiters.getD i default).place = true := by
      rw [hbt, isStepPlace_congr hga.line]
      exact mem_groupOf_isStepPlace (isStepPlace_of_grouped hga.grouped) (hT _ hplace)
    unfold Workflow.startMemberWait
    dsimp only
    rw [Rows.enterReady_tasks_eq _ _ _ _ _ _ _ _ _ _ (isStepPlace_eq_true hsp).2.2
      (b.s.agentWaiters.getD i default).start.fresh]
    exact hbt

/-! #### The members that reported on another head run again (`rerunMembers`) -/

theorem endRunStopped_tasks (st : Stepping) (r : OpenRun) : (endRunStopped st r).s.tasks = st.s.tasks := by
  unfold Workflow.endRunStopped
  dsimp only
  split
  · exact C5Reach.mootOwed_tasks _ _ _
  · rfl

theorem endRerunRuns_tasks (st : Stepping) (task : String) (reruns : List (MemberReport × String)) :
    (endRerunRuns st task reruns).s.tasks = st.s.tasks := by
  unfold Workflow.endRerunRuns
  dsimp only
  exact foldl_cases (fun b : Stepping => b.s.tasks = st.s.tasks) _ (fun b r hb => (endRunStopped_tasks b r).trans hb)
    _ _ rfl

/-- Each run of the task at a member that runs again ends, stopped, its owed task withdrawn as run end
(`RunEndEvent`'s group case). -/
theorem Ok.endRerunRuns {st : Stepping} {task : String} {reruns : List (MemberReport × String)} (h : Ok s e A st)
    (hrun : ∀ r ∈ st.s.openRuns, r.task = task → (∃ x ∈ reruns, x.1.place = r.place) → RunEndEvent s e (runEnd r)) :
    Ok s e A (endRerunRuns st task reruns) := by
  unfold Workflow.endRerunRuns
  dsimp only
  refine ok_setOpenRuns (foldl_cases_mem (Ok s e A) _ _ _ h fun b r hr hb => Ok.endRunStopped hb ?_)
  rw [List.mem_filter] at hr
  obtain ⟨hr, hc⟩ := hr
  simp only [Bool.and_eq_true, beq_iff_eq, List.any_eq_true] at hc
  exact hrun r hr hc.1 hc.2

/-- Each member that runs again is entered at its own place, a member the event sends the group to. -/
theorem Ok.rerunEach {T : Task} {ti : Nat} :
    ∀ (ms : List (MemberReport × String)) (X : Stepping), Ok s e A X →
      (C5Frames.DistinctTasks s → (X.s.tasks.getD ti default).id = T.id ∧ taskIndex X.s.tasks T.id = (ti, true)) →
      (∀ x ∈ ms, grouped (memberView (X.s.tasks.getD ti default) x.1.place) = true) →
      (∀ x ∈ ms, C5Frames.DistinctTasks s → EntersBy s e T.id x.1.place) → Ok s e A (rerunEach X ti ms)
  | [], _, h, _, _, _ => h
  | (m, reason) :: ms, X, h, hX, hg, hm => by
    simp only [Workflow.rerunEach]
    have hgroup := hg (m, reason) List.mem_cons_self
    have hsp : isStepPlace (X.s.tasks.getD ti default) m.place = true := by
      rw [← isStepPlace_congr (u := memberView (X.s.tasks.getD ti default) m.place)
        (t := X.s.tasks.getD ti default) rfl]
      exact isStepPlace_of_grouped hgroup
    have ht := Rows.enterMember_tasks X (X.s.tasks.getD ti default) m.place false default reason default false
      default hsp
    refine Ok.rerunEach ms _ (Ok.enterMember h (C5Frames.linked_getD h.lines ti) hgroup fun hd => ?_)
      (fun hd => ?_) (fun x hx => ?_) fun x hx => hm x (List.mem_cons_of_mem _ hx)
    · rw [(hX hd).1]
      exact (hm _ List.mem_cons_self hd).merge
    · rw [ht]
      exact hX hd
    · rw [ht]
      exact hg x (List.mem_cons_of_mem _ hx)

theorem ok_rerunWith {Z : Stepping} {ti : Nat} {T : Task} {R : List (MemberReport × String)} {clears : Bool}
    (h : Ok s e A Z) (hga : GroupAt s e Z ti T) (hR : ∀ x ∈ R, x.1.place ∈ groupOf T)
    (hSign : C5Frames.SignOffMemberAt s e ti T → ∀ x ∈ R, signOffRerunMember s e.«at» ti T x.1.place = true) :
    Ok s e A (rerunEach (endRerunRuns { Z with s.tasks := (putTask Z.s.tasks ti
        (rerunTask (Z.s.tasks.getD ti default) R clears)) } (rerunTask (Z.s.tasks.getD ti default) R clears).id R)
      ti R) := by
  have hlink : C5Frames.Linked s (rerunTask (Z.s.tasks.getD ti default) R clears) :=
    C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl
  have hY : Ok s e A { Z with s.tasks := putTask Z.s.tasks ti (rerunTask (Z.s.tasks.getD ti default) R clears) } :=
    ok_update h (C5Frames.lines_putTask h.lines hlink)
  have hmap : (putTask Z.s.tasks ti (rerunTask (Z.s.tasks.getD ti default) R clears)).map (·.id) =
      Z.s.tasks.map (·.id) := C5Frames.map_id_set rfl
  refine Ok.rerunEach (T := T) R _ (Ok.endRerunRuns hY fun r hmem hr hx => ?_) (fun hd => ?_)
    (fun x hx => ?_) fun x hx _ => ?_
  · obtain ⟨x, hx, hxp⟩ := hx
    have hid : T.id = r.task := by rw [hr]; exact hga.id.symm
    rcases hga.ev with he | ⟨ha, hz⟩
    · refine Or.inr (Or.inr (Or.inl ⟨he.kinds, Or.inl ⟨T, hga.mem, hid, ?_⟩⟩))
      change r.place ∈ groupOf T
      rw [← hxp]
      exact hR x hx
    have hOld : r ∈ s.openRuns := by
      change r ∈ Z.s.openRuns at hmem
      rwa [hz, signOffGroupPrefix_runs] at hmem
    refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
      ⟨ha.1, ti, T, ha.2.1, ha.2.2.1, hid, ?_,
        r, hOld, by simp [runEnd, namesRun], rfl, rfl⟩))))))
    change signOffRerunMember s e.«at» ti T r.place = true
    rw [← hxp]
    exact hSign ha x hx
  · rw [endRerunRuns_tasks]
    dsimp only
    exact ⟨(getD_id_of_ids hmap ti).trans hga.id, (C5Frames.taskIndex_ids hmap T.id).trans (hga.idx hd)⟩
  · rw [endRerunRuns_tasks]
    dsimp only
    rw [putTask, C5Frames.getD_set_self hga.lt]
    exact (grouped_congr (u := memberView (rerunTask (Z.s.tasks.getD ti default) R clears) x.1.place)
      (t := memberView T x.1.place) hga.line rfl).trans
      (HandGroup.grouped_member (isStepPlace_of_grouped hga.grouped) hga.grouped (hR x hx))
  · rw [← hga.id]
    exact hga.enters_member (hR x hx)

private theorem rerunsOf_places {reports stale : List MemberReport} {reason again : String}
    {x : MemberReport × String} (h : x ∈ rerunsOf reports stale reason again) :
    (rerunsOf reports stale "" "").any (·.1.place == x.1.place) = true := by
  unfold rerunsOf at h ⊢
  obtain ⟨m, hm, hk⟩ := List.mem_filterMap.mp h
  apply List.any_eq_true.mpr
  by_cases hSame : stale.any (·.place == m.place) = true
  · rw [if_pos hSame] at hk
    have hPlace := congrArg (fun y : MemberReport × String => y.1.place) (Option.some.inj hk)
    exact ⟨(m, ""), List.mem_filterMap.mpr ⟨m, hm, by rw [if_pos hSame]⟩, beq_iff_eq.mpr hPlace⟩
  · by_cases hFailure : (stale.any namesReturn && namesReturn m) = true
    · rw [if_neg hSame, if_pos hFailure] at hk
      have hPlace := congrArg (fun y : MemberReport × String => y.1.place) (Option.some.inj hk)
      exact ⟨(m, ""), List.mem_filterMap.mpr ⟨m, hm, by rw [if_neg hSame, if_pos hFailure]⟩, beq_iff_eq.mpr hPlace⟩
    · rw [if_neg hSame, if_neg hFailure] at hk
      contradiction

/-- The members whose reports are of another head, and the failures the group keeps one step to return to for, run
again (`rerunMembers`): the group takes their reports back, their runs end stopped, and each is entered again. -/
theorem Ok.rerunMembers {Z : Stepping} {ti : Nat} {T : Task} {stale : List MemberReport} {head : String}
    (h : Ok s e A Z) (hga : GroupAt s e Z ti T)
    (hAll : (groupOf (Z.s.tasks.getD ti default)).all (tookReport (Z.s.tasks.getD ti default)) = true)
    (hWay : ((groupOf (Z.s.tasks.getD ti default)).map (readMember Z (Z.s.tasks.getD ti default))).any
      (·.onItsWay) = false)
    (hStale : stale = ((groupOf (Z.s.tasks.getD ti default)).map (readMember Z (Z.s.tasks.getD ti default))).filter
      (fun m => groupHead Z.s (Z.s.tasks.getD ti default) != "" &&
        (m.head != groupHead Z.s (Z.s.tasks.getD ti default) || m.invalidated)))
    (hne : stale.isEmpty = false) :
    Ok s e A (rerunMembers Z ti ((groupOf (Z.s.tasks.getD ti default)).map (readMember Z (Z.s.tasks.getD ti default)))
      stale head) := by
  unfold Workflow.rerunMembers
  dsimp only
  refine ok_rerunWith h hga ?_ ?_
  · intro x hx
    have hp := mem_reports_place (rerunsOf_mem hx)
    rwa [groupOf_congr hga.line hga.at_] at hp
  · intro ha x hx
    rcases hga.ev with he | ⟨-, hZ⟩
    · rcases he with ⟨he, -⟩ | he
      · exact ((by decide : EventReport ≠ EventSignOff) (he.symm.trans ha.1)).elim
      · exact ((by decide : EventPullRequest ≠ EventSignOff) (he.symm.trans ha.1)).elim
    · let u := { T with groupTaken := put T.groupTaken (joinedAcceptance T) compare }
      have hu : Z.s.tasks.getD ti default = u := by
        rw [hZ]
        unfold C5Frames.signOffGroupPrefix
        dsimp only
        rw [forgetMember_tasks, putTask, C5Frames.getD_set_self]
        exact List.getElem?_eq_some_iff.mp ha.2.1 |>.choose
      have hAny := rerunsOf_places hx
      unfold signOffRerunMember
      change (T.state == TaskRunning && T.wait == "" && grouped T && !s.lingers && joinedAcceptance T != 0 &&
        (groupOf u).all (tookReport u) &&
        !((groupOf u).map (readMember (C5Frames.signOffGroupPrefix s e ti T) u)).any (·.onItsWay) &&
        !(((groupOf u).map (readMember (C5Frames.signOffGroupPrefix s e ti T) u)).filter
          (fun m => groupHead (C5Frames.signOffGroupPrefix s e ti T).s u != "" &&
            (m.head != groupHead (C5Frames.signOffGroupPrefix s e ti T).s u || m.invalidated))).isEmpty &&
        (rerunsOf ((groupOf u).map (readMember (C5Frames.signOffGroupPrefix s e ti T) u))
          (((groupOf u).map (readMember (C5Frames.signOffGroupPrefix s e ti T) u)).filter
            (fun m => groupHead (C5Frames.signOffGroupPrefix s e ti T).s u != "" &&
              (m.head != groupHead (C5Frames.signOffGroupPrefix s e ti T).s u || m.invalidated))) "" "").any
          (·.1.place == x.1.place)) = true
      rw [← hZ, ← hu, ← hStale, hAll, hWay, hne, hAny]
      exact by simp [ha.2.2.2.1, ha.2.2.2.2.1, ha.2.2.2.2.2.1, ha.2.2.2.2.2.2.1, ha.2.2.2.2.2.2.2]

/-! #### A failed member: the group returns (`returnGroup`) -/

/-- The attestation gate's hold of the group's task at a failed member: the task waits for its attestation where it
stands, a place the event moves the group on from (`GroupAt.enters_next`). -/
theorem holdAttestedAt_ok {Z : Stepping} {ti : Nat} {T : Task} {place : Int64} (hga : GroupAt s e Z ti T)
    {st : Stepping} (h : Ok s e A st) (hi : (st.s.tasks.getD ti default).id = T.id)
    (ha : (st.s.tasks.getD ti default).«at» = T.«at») :
    Ok s e A (holdAttestedAt st ti place).2.2.2 ∧
      ((holdAttestedAt st ti place).2.2.2.s.tasks.getD ti default).id = T.id ∧
      ((holdAttestedAt st ti place).2.2.2.s.tasks.getD ti default).«at» = T.«at» := by
  have hent : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) := by
    intro hd
    rw [hi, ha]
    have hn := hga.enters_next
    rw [hga.id] at hn
    exact hn.merge
  have hW := waitAttestation_getD st ti
  unfold Workflow.holdAttestedAt
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first
    | exact ⟨h, hi, ha⟩
    | (refine forIn_inv (fun b : Stepping => Ok s e A b ∧ (b.s.tasks.getD ti default).id = T.id ∧
          (b.s.tasks.getD ti default).«at» = T.«at») ⟨Ok.waitAttestation h hent, hW.1.trans hi, hW.2.trans ha⟩ ?_
       intro _ _ b hb
       exact ⟨Ok.tellInputHead hb.1,
         (congrArg (fun l : List Task => (l.getD ti default).id) (SettleFrame.same_tellInputHead _ _ _ _ _).1).trans
           hb.2.1,
         (congrArg (fun l : List Task => (l.getD ti default).«at») (SettleFrame.same_tellInputHead _ _ _ _ _).1).trans
           hb.2.2⟩)

theorem Ok.holdMembersAttested {Z : Stepping} {ti : Nat} {T : Task} (hga : GroupAt s e Z ti T) :
    ∀ (ms : List MemberReport) (acc : Stepping × Bool × List GroupFailure), Ok s e A acc.1 →
      (acc.1.s.tasks.getD ti default).id = T.id → (acc.1.s.tasks.getD ti default).«at» = T.«at» →
      Ok s e A (holdMembersAttested ti ms acc).1 ∧
        ((holdMembersAttested ti ms acc).1.s.tasks.getD ti default).id = T.id ∧
        ((holdMembersAttested ti ms acc).1.s.tasks.getD ti default).«at» = T.«at»
  | [], _, h, hi, ha => ⟨h, hi, ha⟩
  | m :: ms, (st, held, failures), h, hi, ha => by
    by_cases hp : (!m.passed) = true
    · simp only [Workflow.holdMembersAttested, hp, ↓reduceIte]
      obtain ⟨h1, h2, h3⟩ := holdAttestedAt_ok (place := m.place) hga h hi ha
      exact Ok.holdMembersAttested hga ms _ h1 h2 h3
    · simp only [Workflow.holdMembersAttested, hp, Bool.false_eq_true, ↓reduceIte]
      exact Ok.holdMembersAttested hga ms _ h hi ha

/-- A failed member's attested input waits for a verifying, or returns to its last implementation as an entry of
the group's settling event (`C5Frames.InputReturnEntry`). -/
private theorem Ok.returnFailedInputRetiring {st : Stepping} {task : String} {f : GroupFailure} {carried : Handoff}
    (h : Ok s e A st) (he : MoveEntryEvent s e st)
    (hent : C5Frames.DistinctTasks s →
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks f.input).1 default) ≠ 0 →
      C5Frames.EnteredByEvent s e (st.s.tasks.getD (taskIndex st.s.tasks f.input).1 default).id
        (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks f.input).1 default))) :
    Ok s e A (returnFailedInput st task f carried) := by
  by_cases hv : aTaskVerifies st.s.tasks = true
  · unfold Workflow.returnFailedInput
    simp only [hv, ↓reduceIte]
    split
    · exact h
    · exact Ok.waitVerifying h
  rw [returnFailedInput_eq _ _ _ _ (Bool.eq_false_iff.mpr hv)]
  exact Ok.returnInputStepRetiring h he hent

theorem Ok.returnFailedInput {st : Stepping} {task : String} {f : GroupFailure} {carried : Handoff} (h : Ok s e A st)
    (hev : GroupEv s e) (ha : s.attests = true) : Ok s e A (returnFailedInput st task f carried) :=
  Ok.returnFailedInputRetiring h (hev.elim (fun hr => Or.inl hr.1) (fun hp => Or.inr (Or.inl hp))) fun _ h0 =>
    input_entered (hev.elim Or.inl fun hp => Or.inr (Or.inr hp)) ha (C5Frames.linked_getD h.lines _) h0

private def ReferenceOwes (s : State) (e : Event) (l : List Effect) : Prop :=
  ∀ o, OwedBy l o → OwedBy (Workflow.step s e).2 o

private theorem ReferenceOwes.of_mem {l l' : List Effect} (h : ReferenceOwes s e l')
    (hf : ∀ g ∈ l, g ∈ l') : ReferenceOwes s e l := by
  rintro o ⟨g, hg, rest⟩
  exact h o ⟨g, hf g hg, rest⟩

private theorem endMembersHeld_append (t : Task) :
    ∀ (ms : List MemberReport) (x : Stepping), ∃ tail, (endMembersHeld t ms x).effects = x.effects ++ tail
  | [], _ => ⟨[], by simp [endMembersHeld]⟩
  | m :: ms, x => by
    let w := (endingOf x.s (memberView t m.place) m.step.phase m.row m.entry).2
    let f : Effect := { (default : Effect) with
      kind := EffectEndStep, step := { w with result := if m.passed then ResultPassed else ResultFailed } }
    change ∃ tail, (endMembersHeld t ms (emit x f).2).effects = x.effects ++ tail
    obtain ⟨tail, h⟩ := endMembersHeld_append t ms (emit x f).2
    exact ⟨[{ f with id := x.s.lastEffect + 1 }] ++ tail, by rw [h, emit_eq, List.append_assoc]⟩

private theorem returnFailedInput_ids_exact (x : Stepping) (task : String) (f : GroupFailure) (c : Handoff) :
    (returnFailedInput x task f c).s.tasks.map (·.id) = x.s.tasks.map (·.id) := by
  by_cases hv : aTaskVerifies x.s.tasks = true
  · unfold Workflow.returnFailedInput
    simp only [hv, ↓reduceIte]
    split
    · rfl
    · exact (waitVerifying_tasks _ _).2.1
  · rw [returnFailedInput_eq _ _ _ _ (Bool.eq_false_iff.mpr hv)]
    exact returnInputStep_ids_exact _ _ _ _ _

theorem attestedInputs_found {s' : State} {ti : Nat} {place : Int64} (hlt : ti < s'.tasks.length) :
    ∀ x ∈ attestedInputs s' (s'.tasks.getD ti default) place, x ∈ s'.tasks.map (·.id) := by
  intro x hx
  have hsub : x = (s'.tasks.getD ti default).id ∨
      x ∈ implementationInputs s'.tasks (s'.tasks.getD ti default) := by
    unfold attestedInputs at hx
    revert hx
    repeat' split
    all_goals intro hx
    all_goals simp_all
  rcases hsub with rfl | h
  · exact List.mem_map.mpr ⟨_, getD_mem_of_lt hlt, rfl⟩
  · exact implementationInputs_mem _ _ x h

/-- The gate's hold at a failed member waits the task at its place and tells the failed inputs' heads: no task but
that one's wait is written, and each input it names is a task of the stepping. -/
theorem holdAttestedAt_frame {ti : Nat} {T : Task} {place : Int64} {st : Stepping}
    (hW : C5Reach.Waits s T st.s.tasks) (hi : (st.s.tasks.getD ti default).id = T.id)
    (ha : (st.s.tasks.getD ti default).«at» = T.«at») (hlt : ti < st.s.tasks.length) :
    C5Reach.Waits s T (holdAttestedAt st ti place).2.2.2.s.tasks ∧
      (holdAttestedAt st ti place).2.2.2.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      ((holdAttestedAt st ti place).2.2.2.s.tasks.getD ti default).id = T.id ∧
      ((holdAttestedAt st ti place).2.2.2.s.tasks.getD ti default).«at» = T.«at» ∧
      ∀ x ∈ (holdAttestedAt st ti place).2.1, x ∈ st.s.tasks.map (·.id) := by
  have hs : C5Reach.SrcAt s T st ti := fun _ => ⟨hi, ha⟩
  have hW1 := (C5Reach.waits_waitAttestation hW hs).1
  have hK := (SettleFrame.frame_waitAttestation st ti).1.2.2.1
  have hG := waitAttestation_getD st ti
  unfold Workflow.holdAttestedAt
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first
    | exact ⟨hW, rfl, hi, ha, fun x hx => by simp at hx⟩
    | refine ⟨?_, ?_, ?_, ?_, fun x hx => attestedInputs_found hlt x (failedInputs_mem _ _ _ _ x hx)⟩
  · refine forIn_inv (fun b : Stepping => C5Reach.Waits s T b.s.tasks) hW1 fun _ _ b hb => ?_
    exact (congrArg (C5Reach.Waits s T) (SettleFrame.same_tellInputHead _ _ _ _ _).1).mpr hb
  · refine forIn_inv (fun b : Stepping => b.s.tasks.map (·.id) = st.s.tasks.map (·.id)) hK fun _ _ b hb => ?_
    exact (congrArg (List.map (·.id)) (SettleFrame.same_tellInputHead _ _ _ _ _).1).trans hb
  · refine forIn_inv (fun b : Stepping => (b.s.tasks.getD ti default).id = T.id) (hG.1.trans hi)
      fun _ _ b hb => ?_
    exact (congrArg (fun l : List Task => (l.getD ti default).id)
      (SettleFrame.same_tellInputHead _ _ _ _ _).1).trans hb
  · refine forIn_inv (fun b : Stepping => (b.s.tasks.getD ti default).«at» = T.«at») (hG.2.trans ha)
      fun _ _ b hb => ?_
    exact (congrArg (fun l : List Task => (l.getD ti default).«at»)
      (SettleFrame.same_tellInputHead _ _ _ _ _).1).trans hb

private theorem signOffInputReturn_entered {id : String} {p : Int64} (he : e.kind = EventSignOff)
    (h : C5Frames.SignOffInputReturnEntry s e id p) : C5Frames.EnteredByEvent s e id p :=
  Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, Or.inr (Or.inr h)⟩)))))

theorem foldl_failures_mem {P : String → Prop} {place : Int64} {row : Row} :
    ∀ (ids : List String) (fs : List GroupFailure), (∀ f ∈ fs, P f.input) → (∀ x ∈ ids, P x) →
      ∀ f ∈ ids.foldl (fun fs id => if fs.any (·.input == id) then fs else fs ++ [{ place, input := id, row }]) fs,
        P f.input
  | [], _, hfs, _ => hfs
  | x :: xs, fs, hfs, hx => by
    simp only [List.foldl_cons]
    refine foldl_failures_mem xs _ ?_ fun y hy => hx y (List.mem_cons_of_mem _ hy)
    intro f hf
    split at hf
    · exact hfs f hf
    · rcases List.mem_append.mp hf with hf | hf
      · exact hfs f hf
      · rw [List.mem_singleton] at hf
        subst hf
        exact hx x List.mem_cons_self

theorem holdMembersAttested_frame {Z : Stepping} {ti : Nat} {T : Task} (hltZ : ti < Z.s.tasks.length) :
    ∀ (ms : List MemberReport) (acc : Stepping × Bool × List GroupFailure),
      C5Reach.Waits s T acc.1.s.tasks → acc.1.s.tasks.map (·.id) = Z.s.tasks.map (·.id) →
      (acc.1.s.tasks.getD ti default).id = T.id → (acc.1.s.tasks.getD ti default).«at» = T.«at» →
      (∀ f ∈ acc.2.2, f.input ∈ Z.s.tasks.map (·.id)) →
      C5Reach.Waits s T (holdMembersAttested ti ms acc).1.s.tasks ∧
        (holdMembersAttested ti ms acc).1.s.tasks.map (·.id) = Z.s.tasks.map (·.id) ∧
        ∀ f ∈ (holdMembersAttested ti ms acc).2.2, f.input ∈ Z.s.tasks.map (·.id)
  | [], _, hW, hI, _, _, hF => ⟨hW, hI, hF⟩
  | m :: ms, (st, held, failures), hW, hI, hi, ha, hF => by
    have hlt : ti < st.s.tasks.length := by
      have h1 := congrArg List.length hI
      simp only [List.length_map] at h1
      rw [h1]
      exact hltZ
    by_cases hp : (!m.passed) = true
    · simp only [holdMembersAttested, hp, ↓reduceIte]
      obtain ⟨h1, h2, h3, h4, h5⟩ := holdAttestedAt_frame (place := m.place) hW hi ha hlt
      refine holdMembersAttested_frame hltZ ms _ h1 (h2.trans hI) h3 h4 ?_
      exact foldl_failures_mem (P := fun x => x ∈ Z.s.tasks.map (·.id)) _ _ hF fun x hx => hI ▸ h5 x hx
    · simp only [holdMembersAttested, hp, Bool.false_eq_true, ↓reduceIte]
      exact holdMembersAttested_frame hltZ ms _ hW hI hi ha hF

/-- The attestation gate of the group's return (`returnGroupAttested`): the task held at its place, the failed inputs
returned, the group's record cleared, each member's run ended. -/
theorem Ok.returnGroupAttested {Z : Stepping} {ti : Nat} {T : Task} {reports : List MemberReport} (h : Ok s e A Z)
    (hga : GroupAt s e Z ti T) (href : ReferenceOwes s e (Workflow.returnGroupAttested Z ti reports).2.effects)
    (hReports : reports = (groupOf (Z.s.tasks.getD ti default)).map (readMember Z (Z.s.tasks.getD ti default)))
    (hSign : C5Frames.SignOffMemberAt s e ti T →
      (Workflow.holdMembersAttested ti reports (Z, false, [])).2.1 = true → Z.s.attests = true →
      implements (Z.s.tasks.getD ti default) = false → C5Frames.SignOffAttestedGroupReturn s e ti T) :
    Ok s e A (Workflow.returnGroupAttested Z ti reports).2 := by
  unfold Workflow.returnGroupAttested at href ⊢
  dsimp only at href ⊢
  split <;> rename_i hc <;> try simp only [hc, Bool.false_eq_true, ↓reduceIte] at href
  · exact h
  have hgate := Bool.of_not_eq_true hc
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false'] at hgate
  obtain ⟨hz, hI⟩ := hgate
  have ha : s.attests = true := h.settings.1.symm.trans hz
  split <;> rename_i hheld <;> try simp only [hheld, Bool.false_eq_true, ↓reduceIte] at href
  · exact h
  let R := Workflow.holdMembersAttested ti reports (Z, false, [])
  have hRhold : R.2.1 = true := by
    change ¬ (!R.2.1) = true at hheld
    cases hr : R.2.1
    · exact False.elim (hheld (by simp only [hr, Bool.not_false]))
    · rfl
  let carried := carriedReport (carriedOf reports true)
  let before : Stepping := { R.1 with carry := groupReportsOf reports }
  let returned := R.2.2.foldl
    (fun x f => Workflow.returnFailedInput x (Z.s.tasks.getD ti default).id f carried) before
  let pre : Stepping := { returned with carry := [] }
  let U := pre.s.tasks.getD ti default
  let mask : AgentWaiter → Bool := fun w =>
    w.task == U.id && w.generation == pre.s.generation && tookReport U w.place &&
      pre.s.owed.any (fun o => o.task == w.task && o.place == w.place)
  let cleared := mootAgentWaits pre mask Core.EntrySuperseded
  let next := { U with groupTaken := [], groupReturnTo := 0 }
  let out : Stepping := { cleared with s.tasks := putTask cleared.s.tasks ti next }
  obtain ⟨hH, hHid, -⟩ := Ok.holdMembersAttested (A := A) hga reports (Z, false, []) h hga.id hga.at_
  have hc (hs : C5Frames.SignOffMemberAt s e ti T) : C5Frames.SignOffAttestedGroupReturn s e ti T :=
    hSign hs hRhold hz hI
  have hPre : Ok s e A pre := by
    have hBefore : Ok s e A before := ok_update hH hH.lines
    have hReports' (hZ : Z = C5Frames.signOffGroupPrefix s e ti T) :
        R = C5Frames.signOffHeldFailures s e ti T := by
      unfold R C5Frames.signOffHeldFailures
      rw [hReports, hZ]
    have hW : C5Reach.Waits Z.s T Z.s.tasks := fun u hu hr hw => Or.inl ⟨u, hu, rfl, rfl, hr, hw⟩
    have hFrame := holdMembersAttested_frame (s := Z.s) hga.lt reports (Z, false, []) hW rfl hga.id hga.at_
      (by simp)
    have hK : SettleKeeps.Kept Z before := SettleKeeps.Kept.holdMembersAttested (SettleKeeps.Kept.refl Z)
    have hReturned := foldl_cases_mem
      (fun b => Ok s e A b ∧ SettleKeeps.Kept Z b ∧ b.s.tasks.map (·.id) = Z.s.tasks.map (·.id))
      (fun x f => Workflow.returnFailedInput x (Z.s.tasks.getD ti default).id f carried)
      R.2.2 before ⟨hBefore, hK, hFrame.2.1⟩ (fun b f hf hb => by
        refine ⟨?_, SettleKeeps.Kept.returnFailedInput hb.2.1, (returnFailedInput_ids_exact _ _ _ _).trans hb.2.2⟩
        rcases hga.ev with he | ⟨hS, hZ⟩
        · exact Ok.returnFailedInput hb.1 he ha
        exact Ok.returnFailedInputRetiring hb.1
          (hga.moveEntryEvent (fun _ hr => hb.2.1.2.1.1.subset hr)) fun _ h0 => by
          let B := b.s.tasks.getD (taskIndex b.s.tasks f.input).1 default
          have hm : f.input ∈ b.s.tasks.map (·.id) := by rw [hb.2.2]; exact hFrame.2.2 f hf
          have hid : B.id = f.input := (taskIndex_found hm).2.2
          have hB : C5Frames.Linked s B := C5Frames.linked_getD hb.1.lines _
          rcases hB with ⟨hline, -⟩ | ⟨original, ho, hname, hline, -, -⟩
          · exact (h0 ((lastImplementation_line (b := (default : Task)) hline).trans rfl)).elim
          exact signOffInputReturn_entered hS.1
            ⟨⟨ha, original, ho, hname, (lastImplementation_line hline).symm⟩,
              Or.inl ⟨ti, T, hc hS, f, hReports' hZ ▸ hf, hid.symm⟩⟩)
    exact ok_update hReturned.1 hReturned.1.lines
  have hUid : U.id = T.id := by
    have hm : returned.s.tasks.map (·.id) = before.s.tasks.map (·.id) :=
      foldl_cases (fun x : Stepping => x.s.tasks.map (·.id) = before.s.tasks.map (·.id)) _
        (fun b f hb => (returnFailedInput_ids_exact _ _ _ _).trans hb) _ _ rfl
    exact (getD_id_of_ids hm ti).trans hHid
  have hM := startMoots_mootAgentWaits pre mask Core.EntrySuperseded
  obtain ⟨afterMoots, heM, _⟩ := hM.effects
  obtain ⟨afterEnd, heEnd⟩ := endMembersHeld_append next reports out
  have hF : ∀ g ∈ pre.effects, g ∈ cleared.effects := fun g hg => by
    change g ∈ (mootAgentWaits pre mask Core.EntrySuperseded).effects
    rw [heM]
    exact List.mem_append_left _ hg
  have hrefPre : ReferenceOwes s e pre.effects := by
    change ReferenceOwes s e (Workflow.endMembersHeld next reports out).effects at href
    apply href.of_mem
    intro g hg
    rw [heEnd]
    exact List.mem_append_left _ (hF g hg)
  have hClear : Ok s e A cleared := by
    refine hPre.startMoots hM fun f _ hm => ?_
    obtain ⟨w, hw, hm, hep, hfm⟩ := hm
    change (w.task == U.id && w.generation == pre.s.generation && tookReport U w.place &&
      pre.s.owed.any (fun o => o.task == w.task && o.place == w.place)) = true at hm
    simp only [Bool.and_eq_true, beq_iff_eq, List.any_eq_true] at hm
    obtain ⟨⟨⟨hid, hgen⟩, htook⟩, o, ho, hot, hop⟩ := hm
    rcases hPre.waiters w hw with hz | hopen
    · exact absurd hz hep
    obtain ⟨w', hn, hs⟩ := open_names hF hep hopen
    have hgen' : w.generation = s.generation := hgen.trans hPre.generation
    refine ⟨by rw [hfm], w', ?_, ?_⟩
    · rw [hfm]
      simpa only [agentWaitSubject, startSubject, hPre.issue] using hn
    · rw [hfm]
      refine Or.inr ⟨Core.EntrySuperseded, Or.inr ⟨rfl, Or.inr (Or.inl ?_)⟩, ?_⟩
      · have hrr : R.2.2.foldl (fun x f => Workflow.returnFailedInput x T.id f carried) before = returned := by
          unfold returned
          rw [hga.id]
        rcases hga.ev with he | ⟨hS, hZ⟩
        · refine Or.inl ⟨he, ha, hs.2.2.2.2.trans hgen', T, hga.mem, ?_, hga.grouped, Z, ti, reports,
            hga.id, hga.line, hga.at_, hz, hI, ?_⟩
          · rw [hs.2.1, hid, hUid]
          · change R.2.1 = true ∧ _ ∧ _ ∧ _ ∧ _
            rw [hrr]
            exact ⟨hRhold, hgen.symm.trans hs.2.2.2.2.symm, hid.symm.trans hs.2.1.symm,
              hs.2.2.1.symm ▸ htook, o, ho, hot.trans hs.2.1.symm, hop.trans hs.2.2.1.symm,
              (hPre.owed o ho).imp id (hrefPre o)⟩
        · refine Or.inr ⟨ti, T, hc hS, ?_⟩
          have hEq : C5Frames.signOffHeldFailures s e ti T = R := by
            unfold C5Frames.signOffHeldFailures R
            rw [hReports, hZ]
          dsimp only
          rw [hEq, ← hZ, ← hReports, hrr]
          exact ⟨hs.2.2.2.2.trans hgen', hgen.symm.trans hs.2.2.2.2.symm,
            hid.symm.trans hs.2.1.symm, hs.2.2.1.symm ▸ htook, o, ho,
            hot.trans hs.2.1.symm, hop.trans hs.2.2.1.symm, (hPre.owed o ho).imp id (hrefPre o)⟩
      · exact Or.inl ⟨hs.2.2.2.2.trans hgen', by simp [hgen]⟩
  have hOut : Ok s e A out := ok_update hClear
    (C5Frames.lines_putTask hClear.lines
      (C5Frames.linked_of_fields (show C5Frames.Linked s U from C5Frames.linked_getD hPre.lines ti) rfl rfl))
  exact Ok.endMembersHeld reports out hOut

private abbrev groupReturnCleared (Z : Stepping) (ti : Nat) (E : Stepping) (reports : List MemberReport) : Stepping :=
  { E with
    s.tasks := putTask E.s.tasks ti { Z.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 }
    carry := groupReportsOf reports }

private abbrev groupReturnBefore (Z : Stepping) (ti : Nat) (reports : List MemberReport) : Stepping :=
  let u := Z.s.tasks.getD ti default
  let rt := groupReturnTarget u (returnPlace (memberView u u.«at») 0) reports
  let ended := Workflow.endGroupRuns Z u reports (failedOwn reports (carriedOf reports true)) rt
  groupReturnCleared Z ti ended.1 reports

private theorem groupReturnCleared_reads (Z : Stepping) (ti : Nat) (b : Stepping) (reports : List MemberReport) :
    let q := groupReturnCleared Z ti b reports
    let p := groupReturnCleared Z ti (mootFallbackReturnWaits b (Z.s.tasks.getD ti default)) reports
    p.s.tasks = q.s.tasks ∧ p.s.attests = q.s.attests ∧ failedFor p ti = failedFor q ti := by
  obtain ⟨_, _, _, hp⟩ := fallbackWaits_shape b (Z.s.tasks.getD ti default)
  dsimp only [groupReturnCleared]
  rw [hp]
  exact ⟨rfl, rfl, rfl⟩

private theorem fallbackReturn_withdraws {Z : Stepping} {ti : Nat} {T : Task} {reports : List MemberReport}
    (h : Ok s e A Z) (hga : GroupAt s e Z ti T)
    (hReports : reports = (groupOf (Z.s.tasks.getD ti default)).map (readMember Z (Z.s.tasks.getD ti default)))
    (hReady : FallbackReturnReady Z ti reports) :
    let t := Z.s.tasks.getD ti default
    let rt := groupReturnTarget t (returnPlace (memberView t t.«at») 0) reports
    let b := (endGroupRuns Z t reports (failedOwn reports (carriedOf reports true)) rt).1
    ReferenceOwes s e b.effects →
    ∀ w a, a ∈ b.s.agentWaiters → SameStart w a → w.generation = s.generation →
      FallbackWaitGate b t → fallbackWaitMask b t (stepAt t t.«at»).1 a = true → FallbackReturnWithdraws s e w := by
  subst reports
  intro t rt b href w a ha hs hg hGate hm
  have hB : Ok s e A b := Ok.endGroupRuns h
  have hx : (b.s.owed.any fun o => o.task == a.task && o.place == a.place &&
      (t.wait == WaitAttestation || o.place != t.«at» || o.role != (stepAt t t.«at»).1.role)) = true :=
    ((Bool.and_eq_true _ _).mp ((Bool.and_eq_true _ _).mp hm).1).2
  obtain ⟨o, ho, hKey⟩ := List.any_eq_true.mp hx
  simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, bne_iff_ne] at hKey
  obtain ⟨⟨hTask, hPlace⟩, hSurvives⟩ := hKey
  exact ⟨T, hga.mem, Z, ti, hga.grouped, hga.id, hga.line, hga.at_, hga.ev, hReady, hGate, hg,
    a, ha, hs, hm, o, ho, hTask, hPlace, hSurvives.elim
      (fun h => h.elim Or.inl (fun hp => Or.inr (Or.inl hp))) (fun hr => Or.inr (Or.inr hr)),
    (hB.owed o ho).imp id (fun hO => ⟨hO, href o hO⟩)⟩

/-- The group clears its marks, then returns to the earliest selected destination or holds at the head's gate. -/
private theorem Ok.returnGroupMove {Z : Stepping} {ti : Nat} {T : Task} {reports : List MemberReport}
    {E : Stepping × Notice × StepRecord} {rt : Int64} {c : Handoff} {reason : String}
    (hga : GroupAt s e Z ti T) (hE : Ok s e A E.1) (hEt : E.1.s.tasks = Z.s.tasks)
    (hEr : E.1.s.openRuns = Z.s.openRuns)
    (hReports : reports = (groupOf (Z.s.tasks.getD ti default)).map (readMember Z (Z.s.tasks.getD ti default)))
    (hMain : onMain (Z.s.tasks.getD ti default) = false)
    (hrt : rt = groupReturnTarget (Z.s.tasks.getD ti default)
      (returnPlace (memberView (Z.s.tasks.getD ti default) (Z.s.tasks.getD ti default).«at») 0) reports)
    (hFallback : C5Frames.SignOffMemberAt s e ti T →
      let q := groupReturnCleared Z ti E.1 reports
      q.s.attests = true → implements (q.s.tasks.getD ti default) = false → aTaskVerifies q.s.tasks = false →
      ∀ id ∈ failedFor q ti, ∀ p, C5Frames.InputReturnEntry s id p → C5Frames.EnteredByEvent s e id p) :
    Ok s e A { (Workflow.returnWork (groupReturnCleared Z ti E.1 reports) ti rt c reason E.2.1 E.2.2)
      with carry := [] } := by
  have hV : C5Frames.Linked s { Z.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 } := by
    rw [← hEt]
    exact C5Frames.linked_of_fields (C5Frames.linked_getD hE.lines ti) rfl rfl
  have hY : Ok s e A (groupReturnCleared Z ti E.1 reports) :=
    ok_update hE (C5Frames.lines_putTask hE.lines hV)
  have hlt : ti < E.1.s.tasks.length := by rw [hEt]; exact hga.lt
  have hget : (groupReturnCleared Z ti E.1 reports).s.tasks.getD ti default =
      { Z.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 } :=
    C5Frames.getD_set_self hlt
  have hidx (hd : C5Frames.DistinctTasks s) :
      taskIndex (groupReturnCleared Z ti E.1 reports).s.tasks
        ((groupReturnCleared Z ti E.1 reports).s.tasks.getD ti default).id = (ti, true) := by
    rw [hget]
    change taskIndex (putTask E.1.s.tasks ti _) _ = (ti, true)
    rw [hEt]
    exact (stands_put' (x := { Z.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 })
      (by rw [hga.id]; exact hga.idx hd) rfl).1
  have hEnter :
      EntersBy s e ((groupReturnCleared Z ti E.1 reports).s.tasks.getD ti default).id
        (returnPlace ((groupReturnCleared Z ti E.1 reports).s.tasks.getD ti default) rt) := by
    rw [hget]
    let u := Z.s.tasks.getD ti default
    change EntersBy s e u.id (returnPlace {u with groupTaken := [], groupReturnTo := 0} rt)
    rw [returnPlace_congr (a := {u with groupTaken := [], groupReturnTo := 0}) (b := u) rfl rfl]
    rcases hga.ev with he | ⟨hs, hZ⟩
    · rw [returnPlace_congr (b := T) hga.line hga.at_]
      have hcases := groupReturnTarget_cases u (returnPlace (memberView u u.«at») 0) reports
      rw [← hrt] at hcases
      rcases hcases with rfl | rfl | rfl
      · exact hga.enters_returnPlace he (Or.inr (Or.inr rfl))
      · rcases hga.ret with hr | ⟨x, hx, hr⟩
        · rw [hr]
          exact hga.enters_returnPlace he (Or.inr (Or.inl rfl))
        · rw [hr, returnPlace_idem]
          exact hga.enters_returnPlace he (hx.elim (fun h => Or.inr (Or.inr h)) Or.inl)
      · rw [returnPlace_congr (a := memberView u u.«at») (b := T) hga.line hga.at_, returnPlace_idem]
        exact hga.enters_returnPlace he (Or.inr (Or.inr rfl))
    · refine Or.inr ⟨T, hga.mem, hga.id.symm, hga.grouped, Or.inr ⟨ti, hs, ?_⟩⟩
      dsimp only
      rw [← hZ, ← hReports, ← hrt]
      exact Or.inr (Or.inr ⟨hMain, Or.inr rfl⟩)
  have hscope : MoveEntryEvent s e (groupReturnCleared Z ti E.1 reports) :=
    hga.moveEntryEvent (fun _ hr => hEr ▸ hr)
  have hP : Ok s e A (Workflow.returnAttested (groupReturnCleared Z ti E.1 reports) ti c).2 := by
    rcases hga.ev with he | ⟨hs, -⟩
    · refine Ok.returnAttested hY he.kinds (fun _ => ⟨he, hY.settings.1⟩) ?_
      intro hd
      rw [hget]
      simpa only [hga.at_] using hga.enters_next.merge
    · refine Ok.returnAttestedRetiring hY ?_ ?_
      · intro hd
        rw [hget]
        simpa only [hga.at_] using hga.enters_next.merge
      · intro id hi p hp hRuns hIds ha hImp hv
        let u := p.s.tasks.getD (taskIndex p.s.tasks id).1 default
        have hMem : id ∈ p.s.tasks.map (·.id) := by
          rw [hIds]
          exact failedInputs_found hImp id hi
        have hid : u.id = id := (taskIndex_found hMem).2.2
        have hMove : MoveEntryEvent s e p :=
          hga.moveEntryEvent (fun r hr => hEr ▸ (hRuns.2.1.1.subset hr))
        refine Ok.returnInputStepRetiring hp hMove fun _ h0 => ?_
        change C5Frames.EnteredByEvent s e u.id (lastImplementation u)
        rw [hid]
        refine hFallback hs ha hImp hv id hi _ ?_
        rcases C5Frames.linked_getD hp.lines (taskIndex p.s.tasks id).1 with
            ⟨hline, -⟩ | ⟨original, hO, hN, hL, -, -⟩
        · exact (h0 ((lastImplementation_line (b := (default : Task)) hline).trans rfl)).elim
        · exact ⟨hY.settings.1.symm.trans ha, original, hO, hN.trans hid, (lastImplementation_line hL).symm⟩
  have hR := Ok.returnWorkRetiring (reason := reason) (n := E.2.1) (w := E.2.2)
    hY hscope hP (fun hd => ⟨hidx hd, hEnter⟩)
  exact ok_update hR hR.lines

private theorem tellGroupFailuresOnMain_tasks (Z : Stepping) (t : Task) (reports : List MemberReport) :
    (tellGroupFailuresOnMain Z t reports).s.tasks = Z.s.tasks := by
  unfold tellGroupFailuresOnMain
  refine foldl_cases (fun x : Stepping => x.s.tasks = Z.s.tasks) _ ?_ reports Z rfl
  intro x m hx
  unfold tellGroupFailureOnMain
  dsimp only
  repeat' split
  all_goals simpa only [C5Reach.emit_tasks] using hx

private theorem Ok.tellGroupFailuresOnMain {Z : Stepping} {t : Task} {reports : List MemberReport} (h : Ok s e A Z) :
    Ok s e A (tellGroupFailuresOnMain Z t reports) := by
  unfold Workflow.tellGroupFailuresOnMain
  refine foldl_cases (Ok s e A) _ ?_ reports Z h
  intro x m hx
  split
  · exact hx
  · ok_unfold [Workflow.tellGroupFailureOnMain]
    repeat' ok_step

private theorem Ok.returnGroup {Z : Stepping} {ti : Nat} {T : Task} {reports : List MemberReport} (h : Ok s e A Z)
    (hga : GroupAt s e Z ti T) (href : ReferenceOwes s e (Workflow.returnGroup Z ti reports).effects)
    (hReports : reports = (groupOf (Z.s.tasks.getD ti default)).map (readMember Z (Z.s.tasks.getD ti default)))
    (hReady : onMain (Z.s.tasks.getD ti default) = false → (Workflow.returnGroupAttested Z ti reports).1 = false →
      FallbackReturnReady Z ti reports)
    (hSign : C5Frames.SignOffMemberAt s e ti T → onMain (Z.s.tasks.getD ti default) = false →
      (Workflow.holdMembersAttested ti reports (Z, false, [])).2.1 = true → Z.s.attests = true →
      implements (Z.s.tasks.getD ti default) = false → C5Frames.SignOffAttestedGroupReturn s e ti T)
    (hFallback : C5Frames.SignOffMemberAt s e ti T → onMain (Z.s.tasks.getD ti default) = false →
      (Workflow.returnGroupAttested Z ti reports).1 = false →
      ∀ q : Stepping, q = groupReturnBefore Z ti reports →
      q.s.attests = true → implements (q.s.tasks.getD ti default) = false → aTaskVerifies q.s.tasks = false →
      ∀ id ∈ failedFor q ti, ∀ p, C5Frames.InputReturnEntry s id p → C5Frames.EnteredByEvent s e id p) :
    Ok s e A (Workflow.returnGroup Z ti reports) := by
  unfold Workflow.returnGroup at href ⊢
  dsimp only at href ⊢
  split <;> rename_i hm <;> try simp only [hm, Bool.false_eq_true, ↓reduceIte] at href
  · exact Ok.tellGroupFailuresOnMain h
  · split <;> rename_i hh <;> try simp only [hh, Bool.false_eq_true, ↓reduceIte] at href
    · exact Ok.returnGroupAttested h hga href hReports (fun hs => hSign hs (Bool.of_not_eq_true hm))
    · have hmain := Bool.of_not_eq_true hm
      have hDeclined := Bool.of_not_eq_true hh
      let t := Z.s.tasks.getD ti default
      let rt := groupReturnTarget t (returnPlace (memberView t t.«at») 0) reports
      let E := Workflow.endGroupRuns Z t reports (failedOwn reports (carriedOf reports true)) rt
      have hE : Ok s e A E.1 := Ok.endGroupRuns h
      let B := mootFallbackReturnWaits E.1 t
      let P := groupReturnCleared Z ti B reports
      have hFields := fallbackWaits_fields E.1 t
      have hTasks := hFields.1.trans (endGroupRuns_tasks Z t reports (failedOwn reports (carriedOf reports true)) rt)
      have hlt : ti < P.s.tasks.length := by
        change ti < (B.s.tasks.set ti _).length
        rw [List.length_set, show B.s.tasks = Z.s.tasks from hTasks]
        exact hga.lt
      let M := Workflow.returnWork P ti rt (carriedReport (carriedOf reports true))
        (rejectionOf reports) E.2.1 E.2.2
      have hSuffix : AppendsEffects P M := returnWork_appendsEffects _ _ _ _ _ _ _ hlt
      have hPrefix : AppendsEffects E.1 P := fallbackWaits_appends E.1 t
      obtain ⟨tail, hTail⟩ := hPrefix.trans hSuffix
      change ReferenceOwes s e M.effects at href
      have hrefE : ReferenceOwes s e E.1.effects := href.of_mem fun f hf => by
        rw [hTail]
        exact List.mem_append_left _ hf
      have hB := hE.fallbackReturnWaits (fallbackReturn_withdraws h hga hReports (hReady hmain hDeclined) hrefE)
      refine Ok.returnGroupMove (E := (B, E.2)) hga hB hTasks
        (hFields.2.trans (endGroupRunsLoop_openRuns reports (Z, default, default))) hReports hmain rfl ?_
      have hReads := groupReturnCleared_reads Z ti E.1 reports
      intro hs q ha hi hv id hOld p hDest
      let old := groupReturnBefore Z ti reports
      have ht : q.s.tasks = old.s.tasks := hReads.1
      have hatt : q.s.attests = old.s.attests := hReads.2.1
      have hf : failedFor q ti = failedFor old ti := hReads.2.2
      rw [ht] at hi hv
      rw [hatt] at ha
      rw [hf] at hOld
      exact hFallback hs hmain hDeclined old rfl ha hi hv id hOld p hDest

/-! #### The settle -/

private def FallbackGate (ti : Nat) (id : String) (x : Stepping) : Prop :=
  x.group = none ∧ x.s.attests = true ∧ implements (x.s.tasks.getD ti default) = false ∧
    aTaskVerifies x.s.tasks = false ∧ id ∈ failedFor x ti

attribute [local irreducible] endGroupRuns readMember groupReturnTarget putTask carriedOf groupReportsOf failedOwn
  C5Frames.signOffGroupPrefix groupHead returnGroupAttested unreadyEarlier failedInputs entryRun in
set_option maxHeartbeats 300000 in
private theorem signOffFallbackInput_at {Z : Stepping} {ti : Nat} {T : Task} {id : String}
    (hs : C5Frames.SignOffMemberAt s e ti T) (hZ : Z = C5Frames.signOffGroupPrefix s e ti T) :
    let t := Z.s.tasks.getD ti default
    let members := groupOf t
    let reports := members.map (readMember Z t)
    let head := groupHead Z.s t
    members.all (tookReport t) = true → reports.any (·.onItsWay) = false →
    (reports.filter (fun m => head != "" && (m.head != head || m.invalidated))).isEmpty = true →
    unreadyEarlier Z.s t head = 0 → reports.any (!·.passed) = true → onMain t = false →
    (Workflow.returnGroupAttested Z ti reports).1 = false → FallbackGate ti id (groupReturnBefore Z ti reports) →
    C5Frames.SignOffFallbackInput s e ti T id := by
  subst Z
  intro t members reports head hall hway hstale hearly hfail hmain hDeclined hGate
  refine ⟨hs, hall, hway, hstale, hearly, hfail, hmain, hDeclined, ?_⟩
  simpa only [FallbackGate, groupReturnBefore, groupReturnCleared, failedFor] using hGate

attribute [local irreducible] List.getD groupOf stepAt readMember endGroupRuns C5Frames.signOffGroupPrefix in
set_option maxHeartbeats 300000 in
private theorem Ok.returnGroupAfterReads {Z : Stepping} {ti : Nat} {T : Task}
    (h : Ok s e A Z) (hga : GroupAt s e Z ti T)
    (hrun : (Z.s.tasks.getD ti default).state = TaskRunning)
    (hwait : (Z.s.tasks.getD ti default).wait = "") (hlinger : Z.s.lingers = false)
    (hall : (groupOf (Z.s.tasks.getD ti default)).all (tookReport (Z.s.tasks.getD ti default)) = true)
    (hway : ((groupOf (Z.s.tasks.getD ti default)).map (readMember Z (Z.s.tasks.getD ti default))).any (·.onItsWay) = false)
    (hstale : (((groupOf (Z.s.tasks.getD ti default)).map (readMember Z (Z.s.tasks.getD ti default))).filter
      (fun m => groupHead Z.s (Z.s.tasks.getD ti default) != "" &&
        (m.head != groupHead Z.s (Z.s.tasks.getD ti default) || m.invalidated))).isEmpty = true)
    (hearly : onMain (Z.s.tasks.getD ti default) = false →
      unreadyEarlier Z.s (Z.s.tasks.getD ti default) (groupHead Z.s (Z.s.tasks.getD ti default)) = 0)
    (hfail : ((groupOf (Z.s.tasks.getD ti default)).map (readMember Z (Z.s.tasks.getD ti default))).any (!·.passed) = true)
    (href : ReferenceOwes s e (Workflow.returnGroup Z ti
      ((groupOf (Z.s.tasks.getD ti default)).map (readMember Z (Z.s.tasks.getD ti default)))).effects) :
    Ok s e A (Workflow.returnGroup Z ti
      ((groupOf (Z.s.tasks.getD ti default)).map (readMember Z (Z.s.tasks.getD ti default)))) := by
  have hPrefix (hS : C5Frames.SignOffMemberAt s e ti T) :
      Z = C5Frames.signOffGroupPrefix s e ti T := by
    rcases hga.ev with hL | ⟨-, hZ⟩
    · rcases hL with ⟨hr, -⟩ | hp
      · exact ((by decide : EventReport ≠ EventSignOff) (hr.symm.trans hS.1)).elim
      · exact ((by decide : EventPullRequest ≠ EventSignOff) (hp.symm.trans hS.1)).elim
    · exact hZ
  refine Ok.returnGroup h hga href rfl ?_ ?_ ?_
  · intro hmain hDeclined
    exact ⟨hrun, hwait, (grouped_congr hga.line hga.at_).trans hga.grouped, hlinger, hall, hway,
      hstale, hearly hmain, hfail, hmain, hDeclined⟩
  · intro hs hmain hheld hatt hI
    have hZ := hPrefix hs
    refine ⟨hs, ?_⟩
    dsimp only
    rw [← hZ]
    exact ⟨hall, hway, hstale, hearly hmain, hfail, hmain, hatt, hI,
      by simpa only [C5Frames.signOffHeldFailures, ← hZ] using hheld⟩
  · intro hs hmain hDeclined q hq ha hi hv id hOld p hDest
    have hZ := hPrefix hs
    have hGroup : Z.group = none := by
      rw [hZ]
      unfold C5Frames.signOffGroupPrefix Workflow.forgetMember
      dsimp only
      split <;> rfl
    let u := Z.s.tasks.getD ti default
    let rs := (groupOf u).map (readMember Z u)
    have hBeforeGroup : (groupReturnBefore Z ti rs).group = none := by
      dsimp only [groupReturnBefore, groupReturnCleared]
      delta Workflow.endGroupRuns
      exact (endGroupRunsLoop_group rs (Z, default, default)).trans hGroup
    have hCleared : FallbackGate ti id q := ⟨(congrArg Stepping.group hq).trans hBeforeGroup, ha, hi, hv, hOld⟩
    have hBefore : FallbackGate ti id (groupReturnBefore Z ti rs) :=
      Eq.mp (congrArg (FallbackGate ti id) hq) hCleared
    have hFallback : C5Frames.SignOffFallbackInput s e ti T id := by
      with_reducible
        exact signOffFallbackInput_at (s := s) (e := e) (Z := Z) (ti := ti) (T := T) (id := id)
          hs hZ hall hway hstale (hearly hmain) hfail hmain hDeclined hBefore
    exact signOffInputReturn_entered hs.1 ⟨hDest, Or.inr ⟨ti, T, hFallback⟩⟩

private theorem passGroup_withdraws {Z : Stepping} {ti : Nat} {T : Task} (h : Ok s e A Z) (hga : GroupAt s e Z ti T)
    (hReady : PassGroupReady Z ti)
    (href : ReferenceOwes s e (passGroup Z ti
      ((groupOf (Z.s.tasks.getD ti default)).map (readMember Z (Z.s.tasks.getD ti default)))).effects) :
    let t := Z.s.tasks.getD ti default
    let reports := (groupOf t).map (readMember Z t)
    let last := reports.getLastD default
    let b := (endGroupRuns Z t reports (carriedOf reports false) 0).1
    ∀ w, passClearGate b t last = true → passClearMask b t last w = true → PassGroupWithdraws s e w := by
  intro t reports last b w hGate hMask
  have hB : Ok s e A b := Ok.endGroupRuns h
  obtain ⟨tail, heffects⟩ := passGroup_ended_appends Z ti reports
  have hrefB : ReferenceOwes s e b.effects := href.of_mem fun g hg => by
    rw [heffects]
    exact List.mem_append_left _ hg
  simp only [passClearGate, Bool.and_eq_true, Bool.not_eq_true', List.any_eq_true, beq_iff_eq,
    bne_iff_ne, decide_eq_true_eq] at hGate
  obtain ⟨⟨⟨⟨hatts, hlt⟩, hStep⟩, hMerge⟩, o, ho, ⟨⟨hOT, hOP⟩, hOR⟩⟩ := hGate
  simp only [passClearMask, Bool.and_eq_true, beq_iff_eq] at hMask
  obtain ⟨⟨⟨hWT, hWG⟩, hWP⟩, hTaken⟩ := hMask
  exact ⟨T, hga.mem, Z, ti, hga.grouped, hga.id, hga.line, hga.at_, hga.ev, hReady,
    hatts, hlt, hStep, hMerge, hWT, hWP, hWG.trans hB.generation, hWG, hTaken, o, ho, hOT, hOP, hOR,
    (hB.owed o ho).imp id (hrefB o)⟩

attribute [local irreducible] List.getD groupOf stepAt readMember endGroupRuns in
/-- The group's settle (`settleGroup`) at an event that settles it (`GroupEv`): nothing, the members whose agents its
report freed started, the members on another head run again, the group entered again from an earlier member, the
group's return, or its pass. -/
theorem Ok.settleGroup {Z : Stepping} {ti : Nat} {T : Task} (h : Ok s e A Z) (hga : GroupAt s e Z ti T)
    (href : ReferenceOwes s e (Workflow.settleGroup Z ti s.agentWaiters).effects) :
    Ok s e A (Workflow.settleGroup Z ti s.agentWaiters) := by
  unfold Workflow.settleGroup at href ⊢
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run] at href ⊢
  split <;> rename_i hc <;> try simp only [hc, Bool.false_eq_true, ↓reduceIte] at href
  · exact h
  have hh := Bool.of_not_eq_true hc
  simp only [Bool.or_eq_false_iff, bne_eq_false_iff_eq] at hh
  have hrun : T.state = TaskRunning := hga.state.symm.trans hh.1.1.1
  have hwait : T.wait = "" := hga.wait.symm.trans hh.1.1.2
  split <;> rename_i hm <;> try simp only [hm, Bool.false_eq_true, ↓reduceIte] at href
  · exact Ok.startWaitingMembers h hga hrun hwait
  have hall : (groupOf (Z.s.tasks.getD ti default)).all (tookReport (Z.s.tasks.getD ti default)) = true := by
    apply List.all_eq_true.mpr
    intro p hp
    have hn := Bool.of_not_eq_true hm
    cases h : tookReport (Z.s.tasks.getD ti default) p
    · exact Bool.noConfusion ((List.any_eq_true.mpr ⟨p, hp, by simp only [h, Bool.not_false]⟩).symm.trans hn)
    · rfl
  split <;> rename_i hw <;> try simp only [hw, Bool.false_eq_true, ↓reduceIte] at href
  · exact h
  split <;> rename_i hs <;> try simp only [hs, Bool.false_eq_true, ↓reduceIte] at href
  · exact Ok.rerunMembers h hga hall (Bool.of_not_eq_true hw) rfl
      (by simpa only [Bool.not_eq_true'] using hs)
  split <;> rename_i he0 <;> try simp only [he0, Bool.false_eq_true, ↓reduceIte] at href
  · have hmain : onMain (Z.s.tasks.getD ti default) = false := by
      simpa using ((Bool.and_eq_true _ _).mp he0).2
    have key : ∀ x : Int64,
        x = unreadyEarlier Z.s (Z.s.tasks.getD ti default) (groupHead Z.s (Z.s.tasks.getD ti default)) →
        (x != 0) = true →
        (x = 0 ∨ x ∈ wholeGroupOf (Z.s.tasks.getD ti default) ∧ x.toInt < (Z.s.tasks.getD ti default).«at».toInt) →
        Ok s e A (Workflow.enterGroupAgain Z ti x) := by
      intro x hchoice hx hm
      rcases hm with h0 | ⟨hm, hlt⟩
      · rw [h0] at hx
        exact absurd hx (by decide)
      · rw [wholeGroupOf_congr hga.line hga.at_] at hm
        rw [hga.at_] at hlt
        exact Ok.enterGroupAgain h hga hm hlt (bne_iff_ne.mp hx) hmain hchoice
    exact key _ rfl ((Bool.and_eq_true _ _).mp he0).1 (unreadyEarlier_mem _ _ _)
  split <;> rename_i hf <;> try simp only [hf, Bool.false_eq_true, ↓reduceIte] at href
  · refine Ok.returnGroupAfterReads h hga hh.1.1.1 hh.1.1.2 hh.2 hall (Bool.of_not_eq_true hw) ?_ ?_ hf href
    · simpa only [Bool.not_eq_false'] using Bool.of_not_eq_true hs
    · intro hmain
      apply Classical.byContradiction
      intro hn
      apply he0
      have hn' : (unreadyEarlier Z.s (Z.s.tasks.getD ti default)
          (groupHead Z.s (Z.s.tasks.getD ti default)) != 0) = true := bne_iff_ne.mpr hn
      simp only [hn', hmain, Bool.not_false, Bool.and_true]
  split <;> rename_i hHold <;> try simp only [hHold, Bool.false_eq_true, ↓reduceIte] at href
  · exact h
  · have hr := Bool.of_not_eq_true hHold
    simp only [Bool.or_eq_false_iff, bne_eq_false_iff_eq] at hr
    have hReady : PassGroupReady Z ti :=
      ⟨hh.1.1.1, hh.1.1.2, (grouped_congr hga.line hga.at_).trans hga.grouped, hh.2, hall,
        Bool.of_not_eq_true hw, by simpa only [Bool.not_eq_false'] using Bool.of_not_eq_true hs,
        Bool.of_not_eq_true hf, hr.1, hr.2⟩
    let t := Z.s.tasks.getD ti default
    let reports := (groupOf t).map (readMember Z t)
    refine Ok.passGroup (ti := ti) (reports := reports) h (hga.moveEntryEvent (fun _ hr => hr)) ?_ ?_ ?_
    · rw [passGroup_last, groupOf_congr hga.line hga.at_, hga.at_]
      exact hga.enters_past
    · intro hd
      rw [hga.id]
      exact hga.idx hd
    · exact passGroup_withdraws h hga hReady href

/-! #### The settle's frame: the ids it keeps, and the tasks it holds for attestation -/

/-- What `settleAttestations` reads of the tasks a group's settle leaves: with distinct ids, their ids are `Z`'s, and
each task that waits for its attestation is one of the input's that did, or stands as the source `src`, a place the
event moves on from. -/
abbrev SettleFrameOK (s : State) (e : Event) (Z R : Stepping) : Prop :=
  (C5Frames.DistinctTasks s → R.s.tasks.map (·.id) = Z.s.tasks.map (·.id)) ∧
    ∃ src : Task, C5Reach.Waits s src R.s.tasks ∧ EntersBy s e src.id (src.«at» + 1)

theorem waits_startMemberWait {src : Task} {st : Stepping} {ti i : Nat} (h : C5Reach.Waits s src st.s.tasks) :
    C5Reach.Waits s src (startMemberWait st ti i).s.tasks := by
  unfold Workflow.startMemberWait
  dsimp only
  exact C5Reach.waits_enterReady h

theorem settle_startWaitingMembers_frame {Z : Stepping} {ti : Nat} {T : Task} (hga : GroupAt s e Z ti T)
    (hW : C5Reach.Waits s T Z.s.tasks) (hnext : EntersBy s e T.id (T.«at» + 1)) :
    SettleFrameOK s e Z (startWaitingMembers Z ti s.agentWaiters) := by
  obtain ⟨h1, h2⟩ := startWaitingMembers_inv (fun b : Stepping => C5Reach.Waits s T b.s.tasks ∧
      (C5Frames.DistinctTasks s → b.s.tasks.map (·.id) = Z.s.tasks.map (·.id))) (st := Z) (ti := ti)
      (inputWaiters := s.agentWaiters)
    ⟨hW, fun _ => rfl⟩ (fun b i hb _ _ _ _ _ _ => ⟨waits_startMemberWait hb.1, fun hd => by
      have hidx : taskIndex b.s.tasks (b.s.tasks.getD ti default).id = (ti, true) := by
        rw [getD_id_of_ids (hb.2 hd) ti, hga.id, C5Frames.taskIndex_ids (hb.2 hd)]
        exact hga.idx hd
      rw [startMemberWait_ids hidx]
      exact hb.2 hd⟩)
  exact ⟨h2, T, h1, hnext⟩

theorem settle_rerunEach_frame {T : Task} {ti : Nat} {src : Task} :
    ∀ (ms : List (MemberReport × String)) (X : Stepping), C5Reach.Waits s src X.s.tasks →
      (C5Frames.DistinctTasks s → (X.s.tasks.getD ti default).id = T.id ∧ taskIndex X.s.tasks T.id = (ti, true)) →
      C5Reach.Waits s src (rerunEach X ti ms).s.tasks ∧
        (C5Frames.DistinctTasks s → (rerunEach X ti ms).s.tasks.map (·.id) = X.s.tasks.map (·.id))
  | [], _, h, _ => ⟨h, fun _ => rfl⟩
  | (m, reason) :: ms, X, h, hX => by
    simp only [rerunEach]
    have hids : C5Frames.DistinctTasks s →
        (enterMember X (X.s.tasks.getD ti default) m.place false default reason default false default).s.tasks.map
          (·.id) = X.s.tasks.map (·.id) :=
      fun hd => enterMember_ids (j := ti) (by rw [(hX hd).1]; exact (hX hd).2)
    obtain ⟨h1, h2⟩ := settle_rerunEach_frame (T := T) ms
      (enterMember X (X.s.tasks.getD ti default) m.place false default reason default false default)
      (C5Reach.waits_enterMember h)
      (fun hd => ⟨(getD_id_of_ids (hids hd) ti).trans (hX hd).1,
        (C5Frames.taskIndex_ids (hids hd) T.id).trans (hX hd).2⟩)
    exact ⟨h1, fun hd => (h2 hd).trans (hids hd)⟩

theorem settle_rerun_frame {Z : Stepping} {ti : Nat} {T : Task} {R : List (MemberReport × String)} {clears : Bool}
    (hga : GroupAt s e Z ti T) (hW : C5Reach.Waits s T Z.s.tasks) (hwait : (Z.s.tasks.getD ti default).wait = "")
    (hnext : EntersBy s e T.id (T.«at» + 1)) :
    SettleFrameOK s e Z (rerunEach (endRerunRuns { Z with s.tasks := (putTask Z.s.tasks ti
        (rerunTask (Z.s.tasks.getD ti default) R clears)) } (rerunTask (Z.s.tasks.getD ti default) R clears).id R)
      ti R) := by
  have hmap : (putTask Z.s.tasks ti (rerunTask (Z.s.tasks.getD ti default) R clears)).map (·.id) =
      Z.s.tasks.map (·.id) := C5Frames.map_id_set rfl
  have hwV : (rerunTask (Z.s.tasks.getD ti default) R clears).wait ≠ WaitAttestation := by
    show (Z.s.tasks.getD ti default).wait ≠ WaitAttestation
    rw [hwait]
    decide
  obtain ⟨h1, h2⟩ := settle_rerunEach_frame (T := T) (ti := ti) R
    (endRerunRuns { Z with s.tasks := putTask Z.s.tasks ti (rerunTask (Z.s.tasks.getD ti default) R clears) }
      (rerunTask (Z.s.tasks.getD ti default) R clears).id R)
    (by rw [endRerunRuns_tasks]; exact hW.set (C5Reach.WaitOK.of_wait hwV))
    (fun hd => by
      rw [endRerunRuns_tasks]
      exact ⟨(getD_id_of_ids hmap ti).trans hga.id, (C5Frames.taskIndex_ids hmap T.id).trans (hga.idx hd)⟩)
  refine ⟨fun hd => (h2 hd).trans ?_, T, h1, hnext⟩
  rw [endRerunRuns_tasks]
  exact hmap

/-- An entry of the task at `ti`, written back at its index with its id, from a stepping of `Z`'s tasks. -/
theorem settle_enterAt_frame {Z X : Stepping} {ti : Nat} {t' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice} {src : Task} (hX : X.s.tasks = Z.s.tasks) (hW : C5Reach.Waits s src Z.s.tasks)
    (hw : t'.wait ≠ WaitAttestation) (hid : t'.id = (Z.s.tasks.getD ti default).id) (hlt : ti < Z.s.tasks.length)
    (hN : C5Frames.DistinctTasks s → (Z.s.tasks.map (·.id)).Nodup) (hsrc : EntersBy s e src.id (src.«at» + 1)) :
    SettleFrameOK s e Z (enter { X with s.tasks := putTask X.s.tasks ti t' } t' mb c reason n) := by
  have hmap : (putTask X.s.tasks ti t').map (·.id) = Z.s.tasks.map (·.id) := by
    rw [hX]
    exact C5Frames.map_id_set hid.symm
  refine ⟨fun hd => (C5Reach.ids_enter ?_ ?_).trans hmap, src, C5Reach.waits_enter ?_ (C5Reach.WaitOK.of_wait hw),
    hsrc⟩
  · show (taskIndex (putTask X.s.tasks ti t') t'.id).2 = true
    rw [hX]
    exact C5Reach.found_put hid hlt
  · show ((putTask X.s.tasks ti t').map (·.id)).Nodup
    rw [hmap]
    exact hN hd
  · show C5Reach.Waits s src (putTask X.s.tasks ti t')
    rw [hX]
    exact hW.set (C5Reach.WaitOK.of_wait hw)

theorem endMembersHeld_tasks {t : Task} : ∀ (ms : List MemberReport) (st : Stepping),
    (endMembersHeld t ms st).s.tasks = st.s.tasks
  | [], _ => rfl
  | m :: ms, st => by
    simp only [endMembersHeld]
    exact endMembersHeld_tasks ms _

/-- The gate of the group's return: the task held at its place, the failed inputs returned, the record cleared. -/
theorem returnGroupAttested_frame {Z : Stepping} {ti : Nat} {T : Task} {reports : List MemberReport}
    (hga : GroupAt s e Z ti T) (hW : C5Reach.Waits s T Z.s.tasks) :
    C5Reach.Waits s T (returnGroupAttested Z ti reports).2.s.tasks ∧
      ((Z.s.tasks.map (·.id)).Nodup →
        (returnGroupAttested Z ti reports).2.s.tasks.map (·.id) = Z.s.tasks.map (·.id)) := by
  unfold Workflow.returnGroupAttested
  dsimp only
  split
  · exact ⟨hW, fun _ => rfl⟩
  split
  · exact ⟨hW, fun _ => rfl⟩
  obtain ⟨hH1, hH2, hH3⟩ := holdMembersAttested_frame (Z := Z) (T := T) hga.lt reports (Z, false, []) hW rfl
    hga.id hga.at_ (by simp)
  have key : ∀ R : Stepping, C5Reach.Waits s T R.s.tasks →
      ((Z.s.tasks.map (·.id)).Nodup → R.s.tasks.map (·.id) = Z.s.tasks.map (·.id)) →
      C5Reach.Waits s T (endMembersHeld { R.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 }
        reports { { R with carry := [] } with s.tasks := (putTask R.s.tasks ti
          { R.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 }) }).s.tasks ∧
      ((Z.s.tasks.map (·.id)).Nodup → (endMembersHeld { R.s.tasks.getD ti default with
          groupTaken := [], groupReturnTo := 0 } reports { { R with carry := [] } with s.tasks := (putTask R.s.tasks ti
          { R.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 }) }).s.tasks.map (·.id) =
        Z.s.tasks.map (·.id)) := by
    intro R hR1 hR2
    rw [endMembersHeld_tasks]
    exact ⟨hR1.set (C5Reach.WaitOK.fields (hR1.getD ti) rfl rfl rfl rfl),
      fun hN => (C5Frames.map_id_set (l := R.s.tasks) (i := ti)
        (x := { R.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 }) rfl).trans (hR2 hN)⟩
  simp only [endMembersHeld_tasks, Rows.mootAgentWaits_tasks]
  simp only [endMembersHeld_tasks] at key
  refine key _ ?_ ?_
  · refine foldl_cases_mem (fun b : Stepping => C5Reach.Waits s T b.s.tasks) _ _ _ hH1 fun b f _ hb => ?_
    by_cases hv : aTaskVerifies b.s.tasks = true
    · unfold Workflow.returnFailedInput
      simp only [hv, ↓reduceIte]
      split
      · exact hb
      · exact C5Reach.waits_waitVerifying hb
    rw [returnFailedInput_eq _ _ _ _ (Bool.eq_false_iff.mpr hv)]
    exact C5Reach.waits_returnInputStep hb
  · intro hN
    refine foldl_cases_mem (fun b : Stepping => b.s.tasks.map (·.id) = Z.s.tasks.map (·.id)) _ _ _ hH2
      fun b f hf hb => ?_
    by_cases hv : aTaskVerifies b.s.tasks = true
    · unfold Workflow.returnFailedInput
      simp only [hv, ↓reduceIte]
      split
      · exact hb
      · exact (waitVerifying_tasks _ _).2.1.trans hb
    rw [returnFailedInput_eq _ _ _ _ (Bool.eq_false_iff.mpr hv)]
    refine (C5Reach.ids_returnInputStep _ _ _ _ _ ?_ ?_).trans hb
    · show f.input ∈ b.s.tasks.map (·.id)
      rw [hb]
      exact hH3 f hf
    · show (b.s.tasks.map (·.id)).Nodup
      rw [hb]
      exact hN

/-- The group's return once, past its gate: the task, its record cleared, returns where `returnWork` sends it, waiting
there for its attestation at most at its place (the source `T`). -/
theorem returnGroupMove_frame {Z : Stepping} {ti : Nat} {T : Task} {reports : List MemberReport}
    {E : Stepping × Notice × StepRecord} {rt : Int64} {c : Handoff} {reason : String}
    (hga : GroupAt s e Z ti T) (hW : C5Reach.Waits s T Z.s.tasks) (hEt : E.1.s.tasks = Z.s.tasks)
    (hwait : (Z.s.tasks.getD ti default).wait = "")
    (hN : C5Frames.DistinctTasks s → (Z.s.tasks.map (·.id)).Nodup) (hnext : EntersBy s e T.id (T.«at» + 1)) :
    SettleFrameOK s e Z { (returnWork { { E.1 with s.tasks := (putTask E.1.s.tasks ti
        { Z.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 }) } with
        carry := groupReportsOf reports } ti rt c reason E.2.1 E.2.2) with carry := [] } := by
  have hlt : ti < E.1.s.tasks.length := by rw [hEt]; exact hga.lt
  have hwV : ({ Z.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 } : Task).wait ≠
      WaitAttestation := by
    show (Z.s.tasks.getD ti default).wait ≠ WaitAttestation
    rw [hwait]
    decide
  have hmap : (putTask E.1.s.tasks ti { Z.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 }).map
      (·.id) = Z.s.tasks.map (·.id) := by
    rw [hEt]
    exact C5Frames.map_id_set rfl
  refine ⟨fun hd => (C5Reach.ids_returnWork _ ti rt c reason E.2.1 E.2.2 ?_ ?_).trans hmap, T,
    C5Reach.waits_returnWork ?_ ?_, hnext⟩
  · show ((putTask E.1.s.tasks ti { Z.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 }).map
      (·.id)).Nodup
    rw [hmap]
    exact hN hd
  · show ti < (E.1.s.tasks.set ti _).length
    rw [List.length_set]
    exact hlt
  · show C5Reach.Waits s T (putTask E.1.s.tasks ti _)
    rw [hEt]
    exact hW.set (C5Reach.WaitOK.of_wait hwV)
  · intro _
    show ((E.1.s.tasks.set ti { Z.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 }).getD ti
      default).id = T.id ∧ ((E.1.s.tasks.set ti { Z.s.tasks.getD ti default with
        groupTaken := [], groupReturnTo := 0 }).getD ti default).«at» = T.«at»
    rw [C5Frames.getD_set_self hlt]
    exact ⟨hga.id, hga.at_⟩

theorem settle_returnGroup_frame {Z : Stepping} {ti : Nat} {T : Task} {reports : List MemberReport}
    (hga : GroupAt s e Z ti T) (hW : C5Reach.Waits s T Z.s.tasks) (hwait : (Z.s.tasks.getD ti default).wait = "")
    (hN : C5Frames.DistinctTasks s → (Z.s.tasks.map (·.id)).Nodup) (hnext : EntersBy s e T.id (T.«at» + 1)) :
    SettleFrameOK s e Z (returnGroup Z ti reports) := by
  unfold Workflow.returnGroup
  dsimp only
  split
  · have hTasks := tellGroupFailuresOnMain_tasks Z (Z.s.tasks.getD ti default) reports
    refine ⟨fun _ => congrArg (List.map (·.id)) hTasks, T, ?_, hnext⟩
    rwa [hTasks]
  · split
    · obtain ⟨h1, h2⟩ := returnGroupAttested_frame (reports := reports) hga hW
      exact ⟨fun hd => h2 (hN hd), T, h1, hnext⟩
    · let t := Z.s.tasks.getD ti default
      let rt := groupReturnTarget t (returnPlace (memberView t t.«at») 0) reports
      let E := endGroupRuns Z t reports (failedOwn reports (carriedOf reports true)) rt
      let B := mootFallbackReturnWaits E.1 t
      have hTasks : B.s.tasks = Z.s.tasks := (fallbackWaits_fields E.1 t).1.trans
        (endGroupRuns_tasks Z t reports (failedOwn reports (carriedOf reports true)) rt)
      exact returnGroupMove_frame (E := (B, E.2)) hga hW hTasks hwait hN hnext

/-- The group's pass: the task moves on from its group's last member, waiting there for its attestation at most (the
source: `T` at that member, which the event moves the group past). -/
theorem settle_moveAt_frame {Z : Stepping} {ti : Nat} {T : Task} {reports : List MemberReport}
    {E : Stepping × Notice × StepRecord} {c : Handoff} (hga : GroupAt s e Z ti T)
    (hW : C5Reach.Waits s { T with «at» := (groupOf T).getLastD T.«at» } Z.s.tasks) (hEt : E.1.s.tasks = Z.s.tasks)
    (hwait : (Z.s.tasks.getD ti default).wait = "") (hN : C5Frames.DistinctTasks s → (Z.s.tasks.map (·.id)).Nodup)
    (hlast : (reports.getLastD default).place = (groupOf T).getLastD T.«at») :
    SettleFrameOK s e Z { (moveOn { { E.1 with s.tasks := putTask E.1.s.tasks ti { Z.s.tasks.getD ti default with
        groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place } } with
        carry := groupReportsOf reports } ti c E.2.1 E.2.2) with carry := [] } := by
  have hlt : ti < E.1.s.tasks.length := by rw [hEt]; exact hga.lt
  have hwV : ({ Z.s.tasks.getD ti default with
      groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place } : Task).wait ≠
      WaitAttestation := by
    show (Z.s.tasks.getD ti default).wait ≠ WaitAttestation
    rw [hwait]
    decide
  have hmap : (putTask E.1.s.tasks ti { Z.s.tasks.getD ti default with
      groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place }).map (·.id) =
      Z.s.tasks.map (·.id) := by
    rw [hEt]
    exact C5Frames.map_id_set rfl
  have hpast : EntersBy s e ({ T with «at» := (groupOf T).getLastD T.«at» } : Task).id
      (({ T with «at» := (groupOf T).getLastD T.«at» } : Task).«at» + 1) := by
    have hp := hga.enters_past
    rw [hga.id] at hp
    exact hp
  refine ⟨fun hd => (C5Reach.ids_moveOn _ ti c E.2.1 E.2.2 ?_ ?_).trans hmap, _, C5Reach.waits_moveOn ?_ ?_, hpast⟩
  · show ((putTask E.1.s.tasks ti { Z.s.tasks.getD ti default with
      groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place }).map (·.id)).Nodup
    rw [hmap]
    exact hN hd
  · show ti < (E.1.s.tasks.set ti _).length
    rw [List.length_set]
    exact hlt
  · show C5Reach.Waits s _ (putTask E.1.s.tasks ti _)
    rw [hEt]
    exact hW.set (C5Reach.WaitOK.of_wait hwV)
  · intro _
    show ((E.1.s.tasks.set ti { Z.s.tasks.getD ti default with
        groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place }).getD ti default).id =
        T.id ∧
      ((E.1.s.tasks.set ti { Z.s.tasks.getD ti default with
        groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place }).getD ti default).«at» =
        (groupOf T).getLastD T.«at»
    rw [C5Frames.getD_set_self hlt]
    exact ⟨hga.id, hlast⟩

theorem settle_passGroup_frame {Z : Stepping} {ti : Nat} {T : Task} {reports : List MemberReport}
    (hga : GroupAt s e Z ti T) (hW : ∀ src, C5Reach.Waits s src Z.s.tasks)
    (hwait : (Z.s.tasks.getD ti default).wait = "") (hN : C5Frames.DistinctTasks s → (Z.s.tasks.map (·.id)).Nodup)
    (hlast : (reports.getLastD default).place = (groupOf T).getLastD T.«at») :
    SettleFrameOK s e Z (passGroup Z ti reports) := by
  let t := Z.s.tasks.getD ti default
  let E := endGroupRuns Z t reports (carriedOf reports false) 0
  let X := passClear E.1 t (reports.getLastD default)
  have hXt : X.s.tasks = Z.s.tasks :=
    (passClear_tasks E.1 t (reports.getLastD default)).trans (endGroupRuns_tasks _ _ _ _ _)
  unfold Workflow.passGroup
  dsimp only
  split <;> exact settle_moveAt_frame (E := (X, E.2)) hga (hW _) hXt hwait hN hlast

set_option maxHeartbeats 4000000 in
/-- The group's settle leaves the ids, and holds for attestation only the input's waiting tasks and its own task at a
place the event moves the group on from. -/
theorem settleGroup_frame {Z : Stepping} {ti : Nat} {T : Task} (hga : GroupAt s e Z ti T)
    (hW : ∀ src, C5Reach.Waits s src Z.s.tasks) (hN : C5Frames.DistinctTasks s → (Z.s.tasks.map (·.id)).Nodup) :
    SettleFrameOK s e Z (settleGroup Z ti s.agentWaiters) := by
  have hnext : EntersBy s e T.id (T.«at» + 1) := by
    have hn := hga.enters_next
    rwa [hga.id] at hn
  unfold Workflow.settleGroup
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact ⟨fun _ => rfl, T, hW T, hnext⟩
  rename_i hc
  have hwait : (Z.s.tasks.getD ti default).wait = "" := by
    exact Classical.byContradiction fun hne => hc (by
      first
        | (simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, hne, not_false_eq_true, true_or, or_true]; done)
        | simp_all
        | simp [hne])
  split
  · exact settle_startWaitingMembers_frame hga (hW T) hnext
  split
  · exact ⟨fun _ => rfl, T, hW T, hnext⟩
  split
  · unfold Workflow.rerunMembers
    dsimp only
    exact settle_rerun_frame hga (hW T) hwait hnext
  split
  · unfold Workflow.enterGroupAgain
    dsimp only
    refine settle_enterAt_frame (C5Reach.mootOwed_tasks _ _ _) (hW T) ?_ rfl hga.lt hN hnext
    show (Z.s.tasks.getD ti default).wait ≠ WaitAttestation
    rw [hwait]
    decide
  split
  · exact settle_returnGroup_frame hga (hW T) hwait hN hnext
  split
  · exact ⟨fun _ => rfl, T, hW T, hnext⟩
  · refine settle_passGroup_frame hga hW hwait hN ?_
    rw [passGroup_last, groupOf_congr hga.line hga.at_, hga.at_]

private theorem endRerunRuns_openRuns (st : Stepping) (id : String) (rs : List (MemberReport × String)) :
    (endRerunRuns st id rs).s.openRuns.Sublist st.s.openRuns := by
  unfold Workflow.endRerunRuns
  dsimp only
  have hf (x : Stepping) (r : OpenRun) (hx : x.s.openRuns = st.s.openRuns) :
      (endRunStopped x r).s.openRuns = st.s.openRuns := by
    unfold Workflow.endRunStopped
    simp only [emit_eq]
    split
    · rwa [mootOwed_eq]
    · exact hx
  rw [foldl_cases (fun x : Stepping => x.s.openRuns = st.s.openRuns) _ hf _ _ rfl]
  exact List.filter_sublist

private theorem returnGroupAttested_openRuns (st : Stepping) (ti : Nat) (reports : List MemberReport) :
    (returnGroupAttested st ti reports).2.s.openRuns.Sublist st.s.openRuns := by
  unfold Workflow.returnGroupAttested
  dsimp only
  split
  · exact List.Sublist.refl _
  split
  · exact List.Sublist.refl _
  let p := holdMembersAttested ti reports (st, false, [])
  let base := { p.1 with carry := groupReportsOf reports }
  have hbase : SettleKeeps.Kept st base := SettleKeeps.Kept.holdMembersAttested (SettleKeeps.Kept.refl st)
  let f := fun x failure => returnFailedInput x (st.s.tasks.getD ti default).id failure
    (carriedReport (carriedOf reports true))
  let q := { (p.2.2.foldl f base) with carry := [] }
  have hq : SettleKeeps.Kept st q :=
    foldl_cases (SettleKeeps.Kept st) f (fun _ _ h => SettleKeeps.Kept.returnFailedInput h) p.2.2 base hbase
  have hEnd (l : List MemberReport) (t : Task) (x : Stepping) :
      (endMembersHeld t l x).s.openRuns = x.s.openRuns := by
    induction l generalizing x with
    | nil => rfl
    | cons m ms ih =>
      unfold Workflow.endMembersHeld
      rw [ih]
      rfl
  rw [hEnd]
  exact (SettleKeeps.Kept.mootAgentWaits hq).2.1.1

private theorem returnGroup_openRuns (st : Stepping) (ti : Nat) (reports : List MemberReport) :
    (returnGroup st ti reports).s.openRuns.Sublist st.s.openRuns := by
  unfold Workflow.returnGroup
  dsimp only
  split
  · unfold tellGroupFailuresOnMain
    refine foldl_cases (fun q : Stepping => q.s.openRuns.Sublist st.s.openRuns) _
      (fun q m h => ?_) _ _ (List.Sublist.refl _)
    split
    · exact h
    · unfold tellGroupFailureOnMain
      dsimp only
      split
      · exact h
      · split <;> split <;> exact h
  split
  · exact returnGroupAttested_openRuns st ti reports
  · apply List.Sublist.trans (SettleKeeps.Kept.returnWork (SettleKeeps.Kept.refl _)).2.1.1
    change (mootFallbackReturnWaits (endGroupRuns st _ reports _ _).1 _).s.openRuns.Sublist st.s.openRuns
    rw [(fallbackWaits_fields _ _).2, show (endGroupRuns st _ reports _ _).1.s.openRuns = st.s.openRuns from
      endGroupRunsLoop_openRuns reports (st, default, default)]
    exact List.Sublist.refl _

attribute [local irreducible] List.getD groupOf stepAt readMember endGroupRuns moveOn mootAgentWaits in
private theorem settleGroup_openRuns (st : Stepping) (ti : Nat) (ws : List AgentWaiter) :
    (settleGroup st ti ws).s.openRuns.Sublist st.s.openRuns := by
  unfold Workflow.settleGroup
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact List.Sublist.refl _
  split
  · exact (SettleKeeps.Kept.startWaitingMembers (SettleKeeps.Kept.refl st)).2.1.1
  split
  · exact List.Sublist.refl _
  split
  · unfold Workflow.rerunMembers
    dsimp only
    exact ((SettleKeeps.Kept.rerunEach (SettleKeeps.Kept.refl _)).2.1.1).trans
      (endRerunRuns_openRuns _ _ _)
  split
  · exact (SettleKeeps.Kept.enterGroupAgain (SettleKeeps.Kept.refl st)).2.1.1
  split
  · exact returnGroup_openRuns st ti _
  split
  · exact List.Sublist.refl _
  · unfold Workflow.passGroup
    dsimp only
    let t := st.s.tasks.getD ti default
    let reports := (groupOf t).map (readMember st t)
    let carried := carriedOf reports false
    let E := endGroupRuns st t reports carried 0
    let last := reports.getLastD default
    let cleared := passClear E.1 t last
    let before : Stepping := { cleared with
      s.tasks := putTask cleared.s.tasks ti { t with groupTaken := [], groupReturnTo := 0, «at» := last.place }
      carry := groupReportsOf reports }
    let after := moveOn before ti (carriedReport carried) E.2.1 E.2.2
    have hEnded : E.1.s.openRuns = st.s.openRuns := by
      dsimp only [E]
      delta Workflow.endGroupRuns
      exact endGroupRunsLoop_openRuns reports (st, default, default)
    have hClear : cleared.s.openRuns.Sublist E.1.s.openRuns := (passClear_kept E.1 t last).2.1.1
    have hMove : after.s.openRuns.Sublist cleared.s.openRuns :=
      (SettleKeeps.Kept.moveOn (ti := ti) (c := carriedReport carried) (n := E.2.1) (w := E.2.2)
        (SettleKeeps.Kept.refl before)).2.1.1
    have hPass : after.s.openRuns.Sublist st.s.openRuns := by
      simpa only [hEnded] using hMove.trans hClear
    split <;> exact hPass


private theorem acceptedMoveOn_appendsEffects (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice)
    (w : StepRecord) (p : Phase) (t : Task) :
    AppendsEffects st (acceptedMove p t st.effects.length (moveOn st ti c n w)) := by
  obtain ⟨_, he⟩ := moveOn_appendsEffects st ti c n w
  obtain ⟨tail, he', _⟩ := acceptedMove_append (p := p) (t := t) he (Nat.le_refl _)
  exact ⟨tail, he'⟩

private theorem settlePass_appendsEffects (st : Stepping) : AppendsEffects st (settlePass st) := by
  unfold Workflow.settlePass
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact AppendsEffects.refl _
  · apply forIn_inv (AppendsEffects st) (SettleFrame.whole_finishAttested st).1.2.2.2
    intro _ _ x hx
    repeat' split
    all_goals first
      | exact hx
      | exact hx.trans (SettleFrame.rejoin_frame _ _ _).1.1.2.2.2
      | exact hx.trans (moveOn_appendsEffects _ _ _ _ _)
      | exact hx.trans (acceptedMoveOn_appendsEffects _ _ _ _ _ _ _)

private theorem settleSignOffs_appendsEffects (st : Stepping) : AppendsEffects st (settleSignOffs st) :=
  SignOffRest.settleSignOffs_guarded (AppendsEffects st)
    (fun b ti _ hb _ _ => hb.trans (acceptedMoveOn_appendsEffects b ti _ _ _ _ _)) st (AppendsEffects.refl st)

private theorem settleAttestations_appendsEffects (st : Stepping) : AppendsEffects st (settleAttestations st) :=
  SettleRepeat.settle_rel_of (fun _ => True) (fun _ _ => trivial) (fun _ _ => trivial)
    AppendsEffects AppendsEffects.refl (fun _ _ _ => AppendsEffects.trans)
    (fun x _ => settlePass_appendsEffects x) (fun x _ => settleSignOffs_appendsEffects x) st trivial

/-- The settle after the group's settle at a member's report: with distinct ids the ids stay distinct, and each task
that waits for its attestation is one the event moves on (`waitsE_input`, `GroupAt.enters_next`,
`GroupAt.enters_past`). -/
theorem settleGroup_settleOK {Z : Stepping} {ti : Nat} {T : Task} (h : Ok s e A Z) (hga : GroupAt s e Z ti T)
    (hinput : ∀ U ∈ s.tasks, U.state = TaskRunning → U.wait = WaitAttestation →
      s.attests = true → s.lingers = false → EntersBy s e U.id (U.«at» + 1))
    (hWi : ∀ U ∈ Z.s.tasks, U.state = TaskRunning → U.wait = WaitAttestation →
      ∃ t0 ∈ s.tasks, t0.id = U.id ∧ t0.«at» = U.«at» ∧ t0.state = TaskRunning ∧ t0.wait = WaitAttestation)
    (href : ReferenceOwes s e (settleGroup Z ti s.agentWaiters).effects)
    (hN : C5Frames.DistinctTasks s → (Z.s.tasks.map (·.id)).Nodup) :
    SettleOK s e (settleGroup Z ti s.agentWaiters) := by
  have hO := Ok.settleGroup h hga href
  obtain ⟨hids, src, hW, hsrc⟩ := settleGroup_frame hga (fun _ U hU hr hw => Or.inl (hWi U hU hr hw)) hN
  intro hd
  refine ⟨by rw [hids hd]; exact hN hd, fun ha hl U hU hr hw => ?_⟩
  have ha' : s.attests = true := hO.settings.1.symm.trans ha
  have hl' : s.lingers = false := hO.settings.2.symm.trans hl
  rcases hW U hU hr hw with ⟨t0, ht0, hid, hat, hs0, hw0⟩ | ⟨hid, hat⟩
  · rw [← hid, ← hat]
    exact hinput t0 ht0 hs0 hw0 ha' hl'
  · rw [hid, hat]
    exact hsrc

/-- The group's settle after a member's report its take took, then the attestations. -/
theorem Ok.settleGroupSettled {Z : Stepping} {ti : Nat} {T : Task} (h : Ok s e A Z) (hga : GroupAt s e Z ti T)
    (hrep : e.kind = EventReport ∧ C5Frames.TakenRead s e.report)
    (hWi : ∀ U ∈ Z.s.tasks, U.state = TaskRunning → U.wait = WaitAttestation →
      ∃ t0 ∈ s.tasks, t0.id = U.id ∧ t0.«at» = U.«at» ∧ t0.state = TaskRunning ∧ t0.wait = WaitAttestation)
    (href : ReferenceOwes s e (Workflow.settleAttestations (Workflow.settleGroup Z ti s.agentWaiters)).effects)
    (hN : C5Frames.DistinctTasks s → (Z.s.tasks.map (·.id)).Nodup) :
    Ok s e A (Workflow.settleAttestations (Workflow.settleGroup Z ti s.agentWaiters)) := by
  obtain ⟨tail, he⟩ := settleAttestations_appendsEffects (Workflow.settleGroup Z ti s.agentWaiters)
  have hg : ReferenceOwes s e (Workflow.settleGroup Z ti s.agentWaiters).effects :=
    href.of_mem (fun f hf => by rw [he]; exact List.mem_append_left _ hf)
  refine (Ok.settleAttestations (Ok.settleGroup h hga hg)
    (settleGroup_settleOK h hga (fun _ hu hr hw ha hl => waitsE_input hrep.2 hrep.1 hu hr hw ha hl) hWi hg hN)
    (Or.inl hrep) (fun hs => ((by decide : EventReport ≠ EventSignOff) (hrep.1.symm.trans hs)).elim)).1

/-- The group's settle after a standing member's report, which its take took: the member's task stands at its group's
first member again, and the group settles, then the attestations. -/
theorem Ok.afterMember {st : Stepping} {ti : Nat} {m : Int64} (he : e.kind = EventReport)
    (hm : reportMember s e.report = (ti, m)) (h0 : m ≠ 0) (hs : memberStanding (s.tasks.getD ti default) m = true)
    (hTR : C5Frames.TakenRead s e.report) (h : Ok s e A st) (htake : C5Reach.TakeOK e.report st.group)
    (hpl : C5Reach.JoinFrame (putTask s.tasks ti (memberView (s.tasks.getD ti default) m)) st.s.tasks)
    (href : ReferenceOwes s e (afterMemberReport (reportOn.settleOwed st) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).effects) :
    Ok s e A (afterMemberReport (reportOn.settleOwed st) ti (s.tasks.getD ti default).«at» s.agentWaiters) := by
  obtain ⟨g, hg, hrt⟩ := htake
  have hfound := reportMember_found hm h0
  have hlt : ti < s.tasks.length := by
    have := (C5Frames.taskIndex_found (l := s.tasks) (id := scopeTask s e.report) (by rw [hfound])).1
    rwa [hfound] at this
  have hv : st.s.tasks.getD ti default = { memberView (s.tasks.getD ti default) m with
      joinedHead := (st.s.tasks.getD ti default).joinedHead,
      joinedInputs := (st.s.tasks.getD ti default).joinedInputs } := by
    have h1 := hpl.getD ti
    rw [show (putTask s.tasks ti (memberView (s.tasks.getD ti default) m)).getD ti default =
      memberView (s.tasks.getD ti default) m from C5Frames.getD_set_self hlt] at h1
    exact C5Reach.eq_of_strip h1
  have hvid : (st.s.tasks.getD ti default).id = (s.tasks.getD ti default).id := (congrArg Task.id hv).trans rfl
  have hvline : (st.s.tasks.getD ti default).line = (s.tasks.getD ti default).line :=
    (congrArg Task.line hv).trans rfl
  have hvstate : (st.s.tasks.getD ti default).state = (s.tasks.getD ti default).state :=
    (congrArg Task.state hv).trans rfl
  have hvwait : (st.s.tasks.getD ti default).wait = (s.tasks.getD ti default).wait :=
    (congrArg Task.wait hv).trans rfl
  have hvret : (st.s.tasks.getD ti default).groupReturnTo = (s.tasks.getD ti default).groupReturnTo :=
    (congrArg Task.groupReturnTo hv).trans rfl
  have hw0 := memberStanding_wait hs
  have hnw : (s.tasks.getD ti default).wait ≠ WaitAttestation := by rw [hw0]; decide
  have hX : (reportOn.settleOwed st).group = some { g with settle := true } := by
    simp [reportOn.settleOwed, hg]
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
  have hO : Ok s e A (reportOn.settleOwed st) :=
    ⟨h.issue, h.owner, h.applied, h.good, h.owed, h.lines, h.pull, h.waiters, h.generation, h.settings⟩
  have hZ0 : Ok s e A (afterTake (reportOn.settleOwed st) ti (s.tasks.getD ti default).«at») := by
    unfold afterTake
    rw [hX]
    exact ok_update hO (C5Frames.lines_putTask h.lines hlink)
  have hUw : (memberTaskAfter (st.s.tasks.getD ti default) { g with settle := true }
      (s.tasks.getD ti default).«at»).wait ≠ WaitAttestation := by
    rw [hUwait, hvwait]
    exact hnw
  have hPl : C5Reach.Places st.s.tasks = C5Reach.Places (memberStart s e.«at» ti m).s.tasks := hpl.places
  have hW := waitsE_pre (U' := memberTaskAfter (st.s.tasks.getD ti default) { g with settle := true }
    (s.tasks.getD ti default).«at») hTR he hPl hUw hnw
  have hids : st.s.tasks.map (·.id) = s.tasks.map (·.id) := hpl.ids.trans (C5Frames.map_id_set rfl)
  have hN : C5Frames.DistinctTasks s →
      ((putTask st.s.tasks ti (memberTaskAfter (st.s.tasks.getD ti default) { g with settle := true }
        (s.tasks.getD ti default).«at»)).map (·.id)).Nodup := by
    intro hd
    unfold putTask
    rw [C5Frames.map_id_set hUid.symm, hids]
    exact hd
  have hlt' : ti < st.s.tasks.length := by
    rw [hpl.length]
    show ti < (s.tasks.set ti _).length
    rw [List.length_set]
    exact hlt
  have hget : (putTask st.s.tasks ti (memberTaskAfter (st.s.tasks.getD ti default) { g with settle := true }
      (s.tasks.getD ti default).«at»)).getD ti default =
      memberTaskAfter (st.s.tasks.getD ti default) { g with settle := true } (s.tasks.getD ti default).«at» :=
    C5Frames.getD_set_self hlt'
  rw [afterMemberReport_eq] at href ⊢
  simp only [hX, Option.getD_some, ↓reduceIte] at href ⊢
  by_cases hr : g.reported = true
  · simp only [hr, ↓reduceIte] at href ⊢
    refine Ok.settleGroupSettled (T := s.tasks.getD ti default) (Ok.forgetMember hZ0) ?_ ⟨he, hTR⟩
      (by rw [forgetMember_tasks, hZt]; exact inputWaits_pre hPl hUw hnw)
      href
      (by rw [forgetMember_tasks, hZt]; exact hN)
    refine ⟨getD_mem_of_lt hlt, ?_, ?_, ?_, ?_, ?_, ?_, memberStanding_grouped hs, Or.inl (Or.inl ⟨he, hTR⟩), ?_, ?_⟩
    all_goals (try rw [forgetMember_tasks, hZt])
    · show ti < (putTask st.s.tasks ti _).length
      simp only [putTask, List.length_set]
      exact hlt'
    · rw [hget, hUid]
      exact hvid
    · rw [hget, hUline]
      exact hvline
    · rw [hget, hUat]
    · rw [hget, hUstate]
      exact hvstate
    · rw [hget, hUwait]
      exact hvwait
    · rw [hget]
      rcases hUret with hret | hret
      · exact Or.inl (hret.trans hvret)
      · refine Or.inr ⟨g.returnTo, by rcases hrt with h1 | h1 <;> simp [h1], ?_⟩
        rw [hret]
        refine returnPlace_congr ?_ ?_ _
        · exact hvline
        · rfl
    · intro hd
      show taskIndex (st.s.tasks.set ti _) (s.tasks.getD ti default).id = (ti, true)
      rw [C5Frames.taskIndex_ids (C5Frames.map_id_set hUid.symm), C5Frames.taskIndex_ids hids]
      exact C5Frames.taskIndex_nodup hd hlt
  · simp only [hr, Bool.false_eq_true, ↓reduceIte]
    exact (Ok.settleAttestations hZ0 (settleOK_of hZ0 (by rw [hZt]; exact hN) (by rw [hZt]; exact hW))
      (Or.inl ⟨he, hTR⟩) (fun hs => ((by decide : EventReport ≠ EventSignOff) (he.symm.trans hs)).elim)).1

/-- Restoring a late review leaves the task's wait at the group's first place. The group cannot move it while it waits,
but the report can still settle the attestations. -/
private theorem afterMemberLate_ok {st : Stepping} {ti : Nat} {m : Int64} (he : e.kind = EventReport)
    (hlt : ti < s.tasks.length) (hw : (s.tasks.getD ti default).wait ≠ "")
    (hTR : C5Frames.TakenRead s e.report) (h : Ok s e A st) (htake : C5Reach.TakeOK e.report st.group)
    (hpl : C5Reach.JoinFrame (putTask s.tasks ti (memberView (s.tasks.getD ti default) m)) st.s.tasks) :
    Ok s e A (afterMemberReport (reportOn.settleOwed st) ti (s.tasks.getD ti default).«at» s.agentWaiters) := by
  obtain ⟨g, hg, -⟩ := htake
  let X := reportOn.settleOwed st
  let first := (s.tasks.getD ti default).«at»
  let u := memberTaskAfter (st.s.tasks.getD ti default) { g with settle := true } first
  let Z := afterTake X ti first
  have hX : X.group = some { g with settle := true } := by simp [X, reportOn.settleOwed, hg]
  have hZt : Z.s.tasks = putTask st.s.tasks ti u := by
    change (afterTake X ti first).s.tasks = _
    rw [afterTake_tasks, hX]
    rfl
  have hv := hpl.getD ti
  rw [putTask, C5Frames.getD_set_self hlt] at hv
  have hv := C5Reach.eq_of_strip hv
  obtain ⟨hId, hLine, hAt, hState, hWait, hPull, hBase, -⟩ :=
    memberTaskAfter_fields (st.s.tasks.getD ti default) { g with settle := true } first
  have huLink : C5Frames.Linked s u :=
    C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) hId hLine hPull hBase
  have hKeep : Ok s e A Z := by
    have hO : Ok s e A X :=
      ⟨h.issue, h.owner, h.applied, h.good, h.owed, h.lines, h.pull, h.waiters, h.generation, h.settings⟩
    have hL : C5Frames.LinesFrom s Z.s.tasks := by
      rw [hZt]
      exact C5Frames.lines_putTask h.lines huLink
    unfold Z afterTake
    exact ok_update hO hL
  let fields := fun t : Task => (t.id, t.«at», t.line, t.state, t.wait)
  have hu : fields u = fields (s.tasks.getD ti default) := by
    change
      ((memberTaskAfter _ _ _).id, (memberTaskAfter _ _ _).«at», (memberTaskAfter _ _ _).line,
       (memberTaskAfter _ _ _).state, (memberTaskAfter _ _ _).wait) = fields (s.tasks.getD ti default)
    rw [hId, hAt, hLine, hState, hWait, hv]
    rfl
  have hPlaces : C5Reach.Places Z.s.tasks = C5Reach.Places s.tasks := by
    rw [hZt]
    change (st.s.tasks.set ti u).map fields = s.tasks.map fields
    have hMap : st.s.tasks.map fields = (s.tasks.set ti (memberView (s.tasks.getD ti default) m)).map fields :=
      hpl.places
    rw [List.map_set, hMap, List.map_set, List.set_set, hu, ← List.map_set, C5Frames.set_getD_self]
  have hW : WaitsE s e Z.s.tasks := by
    intro ha hl T ht hr hwt
    obtain ⟨T₀, hMem, hid, hat, hst, hwait⟩ := places_mem hPlaces ht
    rw [← hid, ← hat]
    exact waitsE_input hTR he hMem (hst.trans hr) (hwait.trans hwt) ha hl
  have hIDs : C5Frames.DistinctTasks s → (Z.s.tasks.map (·.id)).Nodup := by
    intro hd
    have e := congrArg (List.map Prod.fst) hPlaces
    simp only [C5Reach.Places, List.map_map, Function.comp_def] at e
    rw [show Z.s.tasks.map (·.id) = s.tasks.map (·.id) from e]
    exact hd
  have hlt' : ti < st.s.tasks.length := by
    rw [hpl.length]
    simpa [putTask] using hlt
  have keepWaiting : (Z.s.tasks.getD ti default).wait ≠ "" := by
    rw [hZt, putTask, C5Frames.getD_set_self hlt']
    change (memberTaskAfter _ _ _).wait ≠ ""
    rw [hWait, hv]
    exact hw
  have hsettle : ∀ id place, settleGroup (forgetMember Z id place) ti s.agentWaiters = forgetMember Z id place := by
    intro id place
    have hw' : (((forgetMember Z id place).s.tasks.getD ti default).wait != "") = true := by
      rw [forgetMember_tasks]
      exact bne_iff_ne.mpr keepWaiting
    simp only [Workflow.settleGroup, hw', Bool.or_true, Bool.true_or, ↓reduceIte, Id.run_pure]
  change Ok s e A (afterMemberReport X ti first s.agentWaiters)
  rw [afterMemberReport_eq, hX]
  simp only [Option.getD_some, ↓reduceIte]
  split
  · rw [hsettle]
    have hk := Ok.forgetMember (task := u.id) (place := g.place) hKeep
    exact (Ok.settleAttestations hk (settleOK_of hk (by rwa [forgetMember_tasks]) (by rwa [forgetMember_tasks]))
      (Or.inl ⟨he, hTR⟩) (fun hs => ((by decide : EventReport ≠ EventSignOff) (he.symm.trans hs)).elim)).1
  · exact (Ok.settleAttestations hKeep (settleOK_of hKeep hIDs hW)
      (Or.inl ⟨he, hTR⟩) (fun hs => ((by decide : EventReport ≠ EventSignOff) (he.symm.trans hs)).elim)).1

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
      (s.tasks.getD ti default).«at» s.agentWaiters).out.2 := by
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

private theorem member_good_of {ti : Nat} {m : Int64} (he : e.kind = EventReport)
    (hTaken : Taken (memberStart s e.«at» ti m).s e.report →
      Good s e (afterMemberReport (reportOn (memberStart s e.«at» ti m) e.report) ti
        (s.tasks.getD ti default).«at» s.agentWaiters).out.2) :
    Good s e (afterMemberReport (reportOn (memberStart s e.«at» ti m) e.report) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).out.2 := by
  have hS := ok_memberStart (s := s) (ti := ti) (m := m) he
  rcases report_cases (memberStart s e.«at» ti m).s e.report with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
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
  · obtain ⟨w, hw⟩ := reportOn_stalePlace_fin (t := e.«at») (g := some { place := m }) h
    exact member_refusal _ hw rfl (good_refuse hS)
  · rcases reportOn_later_fin (t := e.«at») (g := some { place := m }) hJ hRL with
      ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · exact member_refusal _ hw rfl (good_refuseSpent hS)
    · exact member_refusal _ hw rfl (good_refuse hS)
  · exact hTaken h

theorem member_good {ti : Nat} {m : Int64} (he : e.kind = EventReport) (hm : reportMember s e.report = (ti, m))
    (h0 : m ≠ 0) (hs : memberStanding (s.tasks.getD ti default) m = true)
    (href : ReferenceOwes s e (afterMemberReport (reportOn (memberStart s e.«at» ti m) e.report) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).effects) :
    Good s e (afterMemberReport (reportOn (memberStart s e.«at» ti m) e.report) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).out.2 := by
  apply member_good_of he
  intro h
  obtain ⟨st, hX, hok, htake, hpl, -⟩ := member_reach he hm h0 hs h
  rw [hX] at href ⊢
  exact (Ok.afterMember he hm h0 hs (C5Frames.takenRead_of_member hm h0 hs h) hok htake hpl href).good

private theorem lateRead_guard (S : State) (r : Report) :
    (decide (r.returnTo < 0) || r.serving == 0 || r.serving != S.generation || r.generation != S.generation) = true ↔
      C5Frames.LateRead S r := by
  simp only [C5Frames.LateRead, Bool.or_eq_true, decide_eq_true_eq, beq_iff_eq, bne_iff_ne, or_assoc]

private theorem lateMember_wait {S : State} {r : Report} {ti : Nat} {m : Int64}
    (hm : reportMember S r = (ti, m)) (h0 : m ≠ 0) (hs : memberStanding (S.tasks.getD ti default) m = false) :
    (S.tasks.getD ti default).wait ≠ "" := by
  let T := S.tasks.getD ti default
  change T.wait ≠ ""
  intro hw
  have hBranch : ((T.state != TaskRunning) || !grouped T) = false := by
    cases hb : ((T.state != TaskRunning) || !grouped T)
    · rfl
    · have hx := hm
      unfold reportMember at hx
      rw [reportMember_found hm h0] at hx
      change (if ((T.state != TaskRunning) || !grouped T) then (ti, 0) else (ti, groupMember T r.role)) =
        (ti, m) at hx
      rw [ite_eq_left hb] at hx
      exact (h0 (congrArg Prod.snd hx).symm).elim
  have ⟨ht, hg⟩ : T.state = TaskRunning ∧ grouped T = true := by
    obtain ⟨hstate, hgroup⟩ := Bool.or_eq_false_iff.mp hBranch
    refine ⟨bne_eq_false_iff_eq.mp hstate, ?_⟩
    cases hG : grouped T with
    | false => simp [hG] at hgroup
    | true => rfl
  have hplace : groupMember T r.role = m := reportMember_place hm h0
  unfold groupMember at hplace
  simp only [hw, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte] at hplace
  have hMem : m ∈ groupOf T := by
    cases hp : (groupOf T).find? (fun p => (stepAt T p).1.role == r.role) with
    | none =>
      rw [hp, Option.getD_none] at hplace
      exact (h0 hplace.symm).elim
    | some q =>
      rw [hp, Option.getD_some] at hplace
      rw [← hplace]
      exact List.mem_of_find?_eq_some hp
  have hmStanding : memberStanding T m = true := by
    simp only [memberStanding, ht, hw, hg, beq_self_eq_true, Bool.true_or, Bool.true_and,
      List.contains_iff_mem, hMem]
  change memberStanding T m = false at hs
  rw [hmStanding] at hs
  contradiction

private theorem lateMember_taken_ok {ti : Nat} {m : Int64} (he : e.kind = EventReport)
    (hm : reportMember s e.report = (ti, m)) (h0 : m ≠ 0) (hs : memberStanding (s.tasks.getD ti default) m = false)
    (hL : ¬ C5Frames.LateRead s e.report)
    (hr : lateMemberReview s (s.tasks.getD ti default) m e.report = true)
    (hT : Taken (memberStart s e.«at» ti m).s e.report) :
    ∃ st, reportOn (memberStart s e.«at» ti m) e.report = reportOn.settleOwed st ∧
      Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body })
        (afterMemberReport (reportOn.settleOwed st) ti (s.tasks.getD ti default).«at» s.agentWaiters) := by
  have hz := C5Frames.readState_lateReview (t := e.«at») hm h0 hL hr
  have hTR := C5Frames.takenRead_of_lateReview hm h0 hL hr hT
  obtain ⟨st, hx, ho, htake, hpl, -⟩ := member_reach_view he hz hTR hT
  have hf := reportMember_found hm h0
  have hi := (C5Frames.taskIndex_found (show (taskIndex s.tasks (scopeTask s e.report)).2 = true by rw [hf])).1
  rw [hf] at hi
  exact ⟨st, hx, afterMemberLate_ok he hi (lateMember_wait hm h0 hs) hTR ho htake hpl⟩

/-- A non-standing member reaches the early checks, supplies a late review, or is refused without a run. -/
theorem late_good {ti : Nat} {m : Int64} (he : e.kind = EventReport) (hm : reportMember s e.report = (ti, m))
    (h0 : m ≠ 0) (hs : memberStanding (s.tasks.getD ti default) m = false) :
    Good s e (lateMember { s, effects := [], «at» := e.«at» } e.report ti).2 := by
  by_cases hL : C5Frames.LateRead s e.report
  · rw [lateMember_reportOn (st := { s, effects := [], «at» := e.«at» }) (r := e.report) hL]
    exact reportOn_good he (C5Frames.readState_late hm hs hL) fun _ => hL
  · have hg := Bool.eq_false_iff.mpr (fun h => hL ((lateRead_guard s e.report).mp h))
    by_cases hr : lateMemberReview s (s.tasks.getD ti default) m e.report = true
    · rw [lateMember_review hm h0 hg hr]
      apply member_good_of he
      intro hT
      obtain ⟨st, hx, ho⟩ := lateMember_taken_ok he hm h0 hs hL hr hT
      rw [hx]
      exact ho.good
    · rw [lateMember_refuse hg (by rw [reportMember_place hm h0]; exact Bool.eq_false_iff.mpr hr)]
      exact good_refuse (ok_init _ he)

theorem report_good (he : e.kind = EventReport) : Good s e (report s e.«at» e.report).2 := by
  rcases C5Frames.report_branches s e.«at» e.report with h | ⟨ti, m, hm, h0, hs, h⟩ | ⟨ti, m, hm, h0, hs, h⟩
  · rw [h.2]
    exact reportOn_good he (C5Frames.readState_zero h.1) fun hl => absurd h.1 hl.1
  · rw [h]
    apply member_good he hm h0 hs
    change ReferenceOwes s e (afterMemberReport _ _ _ _).out.2
    rw [← h]
    have heq : Workflow.step s e = report s e.«at» e.report := by
      simp only [Workflow.step, he, beq_self_eq_true, ↓reduceIte]
    unfold ReferenceOwes
    rw [heq]
    exact fun _ hO => hO
  · rw [h]
    exact late_good he hm h0 hs

/-- A pull request event moves the task it reaches to the place after its own. -/
theorem movesOn_pull (he : e.kind = EventPullRequest) (hown : e.pullRequest.own = true)
    (hf : (taskIndex s.tasks e.pullRequest.task).2 = true) (st : Stepping) (ht : st.s.tasks = s.tasks) :
    MovesOn s e st (taskIndex s.tasks e.pullRequest.task).1 := by
  intro _
  rw [ht]
  obtain ⟨-, -, hid⟩ := C5Frames.taskIndex_found hf
  refine ⟨?_, Or.inl (Or.inr (Or.inl ⟨he, Or.inl ⟨hown, hf, rfl, Or.inl rfl⟩⟩))⟩
  rw [hid]
  exact Prod.ext rfl hf

/-- The held task at `ti` of `st` enters its place again, by the event (a merge's end of its hold): an entry of the
event. -/
def EndsHold (s : State) (e : Event) (st : Stepping) (ti : Nat) : Prop :=
  C5Frames.DistinctTasks s → taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»

/-- Retiring the held member's run changes only the open-run ledger before the failed end is emitted. -/
theorem retireHeldMemberRun_frame (st : Stepping) (t : Task) (w : StepRecord) :
    (retireHeldMemberRun st t w).1 = { st with s.openRuns := (retireHeldMemberRun st t w).1.s.openRuns } := by
  unfold retireHeldMemberRun
  dsimp only
  split <;> rfl

private theorem Ok.retireHeldMemberRun {st : Stepping} {t : Task} {w : StepRecord} (h : Ok s e A st) :
    Ok s e A (retireHeldMemberRun st t w).1 := by
  rw [retireHeldMemberRun_frame]
  exact ok_setOpenRuns h

theorem Ok.endHold {st : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : Ok s e A st)
    (he : e.kind = EventPullRequest)
    (hg : st.group.isSome = true → grouped (st.s.tasks.getD ti default) = true)
    (hen : EndsHold s e st ti) : Ok s e A (endHold st ti reason w) := by
  ok_unfold [Workflow.endHold]
  split
  · rename_i hsome
    have hgm : grouped (memberView (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at») = true :=
      (grouped_congr rfl rfl).trans (hg hsome)
    exact Ok.enterMember (ok_emit' (h.retireHeldMemberRun (t := st.s.tasks.getD ti default)) rfl)
      (C5Frames.linked_getD h.lines ti) hgm
      fun hd => Or.inl (hen hd).2
  · repeat' ok_step2
    all_goals first
      | exact fun _ => Or.inr (Or.inl he)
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
  refine ⟨?_, Or.inr (Or.inl ⟨he, Or.inl ⟨hown, hf, rfl, Or.inr ⟨hm, rfl⟩⟩⟩)⟩
  rw [hid]
  exact Prod.ext rfl hf

/-- The end of a hold as work on main (`applyOnMain`, LEGION 2026-12-18 20:12Z): a move on, then the moved task's
passed head written. -/
theorem Ok.applyOnMain {st : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} (h : Ok s e A st) (he : e.kind = EventPullRequest) (hmv : MovesOn s e st ti) :
    Ok s e A (applyOnMain st at' ti c n w head) := by
  have h0 : Ok s e A { st with s.movedAt := at' } := ok_update h h.lines
  have hm : Ok s e A (Workflow.moveOn { st with s.movedAt := at' } ti c n w) :=
    Ok.moveOn h0 (Or.inr (Or.inl he)) hmv
  unfold Workflow.applyOnMain
  exact ok_update hm
    (C5Frames.lines_putTask hm.lines (C5Frames.linked_of_fields (C5Frames.linked_getD hm.lines ti) rfl rfl))

/-- A pull request's grouped release leaves the member view's tasks alone, except a completion accepted as work on
main may record its passed head. It never records a failed or settling report of its own. -/
theorem releaseImplementation_member_frame (v : Stepping) (ti : Nat) (tells : Bool) (g : GroupTake)
    (hG : v.group = some g)
    (hStep : isStepPlace (v.s.tasks.getD ti default) (v.s.tasks.getD ti default).«at» = true) :
    let R := releaseImplementation v ti tells
    (R.s.tasks = v.s.tasks ∧ (R.group = some g ∨ R.group = some { g with reported := true })) ∨
    ∃ head, R.s.tasks = putTask v.s.tasks ti { v.s.tasks.getD ti default with
        passedHead := head
        passedHeadOnMain := (v.s.tasks.getD ti default).passedHeadOnMain &&
          head == (v.s.tasks.getD ti default).passedHead } ∧
      R.group = some { g with reported := true } := by
  dsimp only
  unfold Workflow.releaseImplementation
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first
    | exact Or.inl ⟨rfl, Or.inl hG⟩
    | exact Or.inl ⟨rfl, Or.inl ((C5Reach.tellPullRequestAtAnotherHead_group _ _ _ _).trans hG)⟩
    | (unfold Workflow.applyOnMain
       rw [moveOn_group _ _ _ _ _ (show ({ v with s.movedAt := v.«at» } : Stepping).group = some g from hG)]
       exact Or.inr ⟨_, rfl, rfl⟩)
    | (rw [moveOn_group _ _ _ _ _ (show ({ v with s.movedAt := v.«at» } : Stepping).group = some g from hG)]
       exact Or.inl ⟨rfl, Or.inr rfl⟩)
    | (unfold Workflow.endHold
       simp only [hG, Option.isSome_some, ↓reduceIte, Id.run_pure, id_pure, id_run]
       refine Or.inl ⟨?_, Or.inl ?_⟩
       · refine (Rows.enterMember_tasks _ _ _ _ _ _ _ _ _ hStep).trans ?_
         exact congrArg (·.s.tasks) (retireHeldMemberRun_frame v _ _)
       · exact (Rows.enterMember_group _ _ _ _ _ _ _ _ _).trans
           ((congrArg Stepping.group (retireHeldMemberRun_frame v _ _)).trans hG))

/-- The fields of the restored task that a held member release can change. It can record a main head and a taken
member; it cannot move the task, return it, change its wait, or change the source of its on-main fact. -/
structure ReleasedMember (before after : Task) : Prop where
  id : after.id = before.id
  line : after.line = before.line
  needs : after.needs = before.needs
  at_ : after.«at» = before.«at»
  state : after.state = before.state
  pass : after.pass = before.pass
  wait : after.wait = before.wait
  pullState : after.pullState = before.pullState
  pullMergedIntoIssueBase : after.pullMergedIntoIssueBase = before.pullMergedIntoIssueBase
  returnTo : after.groupReturnTo = before.groupReturnTo
  mainFact : after.passedHeadOnMain = true → before.passedHeadOnMain = true ∧ after.passedHead = before.passedHead

theorem releaseGroupMember_restores (X : Stepping) (ti : Nat) (place : Int64) (tells : Bool)
    (hi : ti < X.s.tasks.length)
    (hp : isStepPlace (X.s.tasks.getD ti default) place = true) :
    let T := X.s.tasks.getD ti default
    let V : Stepping := { X with
      s.tasks := putTask X.s.tasks ti (memberView T place)
      group := some { place } }
    let R := releaseImplementation V ti tells
    let Z := afterTake R ti T.«at»
    (R.group.getD { place := 0 }).settle = false ∧
      ∃ U, Z.s.tasks = putTask X.s.tasks ti U ∧ ReleasedMember T U := by
  intro T V R Z
  have hAt : V.s.tasks.getD ti default = memberView T place := C5Frames.getD_set_self hi
  have hStep : isStepPlace (V.s.tasks.getD ti default) (V.s.tasks.getD ti default).«at» = true := by
    rw [hAt]
    exact hp
  let Close := fun q : Task =>
    q.id = T.id ∧ q.line = T.line ∧ q.needs = T.needs ∧ q.state = T.state ∧ q.pass = T.pass ∧
      q.wait = T.wait ∧ q.pullState = T.pullState ∧ q.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase ∧
      q.groupReturnTo = T.groupReturnTo ∧
      (q.passedHeadOnMain = true → T.passedHeadOnMain = true ∧ q.passedHead = T.passedHead)
  have close (q : Task) (g : GroupTake) (ht : R.s.tasks = putTask X.s.tasks ti q) (hg : R.group = some g)
      (hf : g.failed = false) (hs : g.settle = false) (hq : Close q) :
      (R.group.getD { place := 0 }).settle = false ∧
        ∃ U, Z.s.tasks = putTask X.s.tasks ti U ∧ ReleasedMember T U := by
    obtain ⟨hid, hl, hn, hst, hps, hw, hpr, hb, hrt, hfl⟩ := hq
    let U := memberTaskAfter q g T.«at»
    have hnear : U = { q with «at» := T.«at», groupTaken := U.groupTaken } := by
      unfold U memberTaskAfter
      simp only [hf, Bool.and_false, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
      split <;> rfl
    refine ⟨by rw [hg]; exact hs, U, ?_, ?_⟩
    · change (afterTake R ti T.«at»).s.tasks = _
      rw [afterTake_tasks, ht, hg]
      simp only [putTask, C5Frames.getD_set_self hi, U, Option.getD_some, List.set_set]
    · rw [hnear]
      exact ⟨hid, hl, hn, rfl, hst, hps, hw, hpr, hb, hrt, hfl⟩
  rcases releaseImplementation_member_frame V ti tells { place } rfl hStep with
    ⟨ht, hg | hg⟩ | ⟨head, ht, hg⟩
  · exact close _ _ ht hg rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, fun h => ⟨h, rfl⟩⟩
  · exact close _ _ ht hg rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, fun h => ⟨h, rfl⟩⟩
  · let q := { memberView T place with
        passedHead := head
        passedHeadOnMain := T.passedHeadOnMain && head == T.passedHead }
    have ht' : R.s.tasks = putTask X.s.tasks ti q := by
      rw [ht, hAt]
      simp only [q, V, putTask, List.set_set]
      rfl
    exact close q _ ht' hg rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
      fun h => ⟨((Bool.and_eq_true _ _).mp h).1, beq_iff_eq.mp ((Bool.and_eq_true _ _).mp h).2⟩⟩

theorem groupEvent_own {p : PullRequestEvent} (h : groupEvent s p = true) : p.own = true := by
  simp only [groupEvent, Bool.and_eq_true] at h
  exact h.1.1.2

/-- The own pull request's event of a task that runs at a group meets that group as `settleGroup` reads it. -/
theorem pr_groupAt {t : Core.Time} (he : e.kind = EventPullRequest) (hg : groupEvent s e.pullRequest = true) :
    GroupAt s e { s := { s with pullRequest := e.pullRequest.pullRequest }, effects := [], «at» := t }
      (taskIndex s.tasks e.pullRequest.task).1 (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default) := by
  simp only [groupEvent, Bool.and_eq_true, beq_iff_eq] at hg
  obtain ⟨⟨⟨hf, -⟩, -⟩, hgr⟩ := hg
  have hlt := (C5Frames.taskIndex_found hf).1
  exact ⟨(C5Frames.taskIndex_found hf).2.1, hlt, rfl, rfl, rfl, rfl, rfl, hgr, Or.inl (Or.inr he), Or.inl rfl,
    fun _ => taskIndex_self hlt⟩

private theorem Ok.releaseImplementation_member {V : Stepping} {ti : Nat} {tells : Bool} {g : GroupTake}
    (h : Ok s e A V) (hg : V.group = some g)
    (hgrp : grouped (V.s.tasks.getD ti default) = true)
    (hent : MergeEntered s e (V.s.tasks.getD ti default).id (V.s.tasks.getD ti default).«at») :
    Ok s e A (releaseImplementation V ti tells) := by
  have hmove (c : Handoff) (n : Notice) (w : StepRecord) :
      Ok s e A (Workflow.moveOn { V with s.movedAt := V.«at» } ti c n w) := by
    rw [moveOn_group _ _ _ _ _ (show ({ V with s.movedAt := V.«at» } : Stepping).group = some g from hg)]
    exact ok_update h h.lines
  have hmain (c : Handoff) (n : Notice) (w : StepRecord) (head : String) :
      Ok s e A (Workflow.applyOnMain V V.«at» ti c n w head) := by
    unfold Workflow.applyOnMain
    have hM := hmove c n w
    exact ok_update hM
      (C5Frames.lines_putTask hM.lines (C5Frames.linked_of_fields (C5Frames.linked_getD hM.lines ti) rfl rfl))
  have hend (reason : String) (w : StepRecord) : Ok s e A (Workflow.endHold V ti reason w) := by
    unfold Workflow.endHold
    simp only [hg, Option.isSome_some, ↓reduceIte, Id.run_pure, id_pure, id_run]
    exact Ok.enterMember (ok_emit' (h.retireHeldMemberRun (t := V.s.tasks.getD ti default)) rfl)
      (C5Frames.linked_getD h.lines ti)
      ((grouped_congr rfl rfl).trans hgrp) hent
  unfold Workflow.releaseImplementation
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first
    | exact h
    | exact hmain _ _ _ _
    | exact hmove _ _ _
    | exact hend _ _
    | exact Ok.tellPullRequestAtAnotherHead h

private theorem Ok.releaseGroupMembers {ti : Nat} {T : Task} {tells : Bool} (he : e.kind = EventPullRequest) :
    ∀ (ps : List Int64) (X : Stepping), Ok s e A X → GroupAt s e X ti T →
      (∀ p ∈ ps, p ∈ groupOf T) →
      ReferenceOwes s e (Workflow.releaseGroupMembers T ti tells s.agentWaiters ps X).effects →
      Ok s e A (Workflow.releaseGroupMembers T ti tells s.agentWaiters ps X)
  | [], _, h, hga, _, href => Ok.settleGroup h hga href
  | p :: ps, X, h, hga, hp, href => by
    simp only [Workflow.releaseGroupMembers] at href ⊢
    have tail : ∀ q ∈ ps, q ∈ groupOf T := fun q hq => hp q (List.mem_cons_of_mem _ hq)
    split <;> rename_i hpick <;> try simp only [hpick, Bool.false_eq_true, ↓reduceIte] at href
    · let V : Stepping := { X with
          s.tasks := putTask X.s.tasks ti (memberView (X.s.tasks.getD ti default) p)
          group := some { place := p } }
      let R := releaseImplementation V ti tells
      let Z := afterTake R ti T.«at»
      have hv : V.s.tasks.getD ti default = memberView (X.s.tasks.getD ti default) p :=
        C5Frames.getD_set_self hga.lt
      have hm := hp p List.mem_cons_self
      have hsp : isStepPlace (X.s.tasks.getD ti default) p = true := by
        rw [isStepPlace_congr hga.line]
        exact mem_groupOf_isStepPlace (isStepPlace_of_grouped hga.grouped) hm
      have hV : Ok s e A V := ok_update h (C5Frames.lines_putTask h.lines
        (C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl))
      have hgrp : grouped (V.s.tasks.getD ti default) = true := by
        rw [hv]
        exact (grouped_congr (u := memberView (X.s.tasks.getD ti default) p) (t := memberView T p) hga.line rfl).trans
          (HandGroup.grouped_member (isStepPlace_of_grouped hga.grouped) hga.grouped hm)
      have hR : Ok s e A R := Ok.releaseImplementation_member hV rfl hgrp (by
        rw [hv]
        change MergeEntered s e (X.s.tasks.getD ti default).id p
        exact fun _ => (hga.enters_member hm).merge)
      obtain ⟨hset, U, hTasks, hU⟩ := releaseGroupMember_restores X ti p tells hga.lt hsp
      have hset : (R.group.getD { place := 0 }).settle = false := hset
      have ht : Z.s.tasks = putTask X.s.tasks ti U := by
        have ht' : (afterTake R ti (X.s.tasks.getD ti default).«at»).s.tasks = putTask X.s.tasks ti U := hTasks
        simpa only [Z, hga.at_] using ht'
      have hget : Z.s.tasks.getD ti default = U := by
        rw [ht, putTask, C5Frames.getD_set_self hga.lt]
      have hZ : Ok s e A Z := by
        have hlines : C5Frames.LinesFrom s Z.s.tasks := by
          rw [ht]
          exact C5Frames.lines_putTask h.lines (C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti)
            hU.id hU.line hU.pullState hU.pullMergedIntoIssueBase)
        unfold Z afterTake
        exact ok_update hR hlines
      have hz : GroupAt s e Z ti T := by
        refine ⟨hga.mem, ?_, ?_, ?_, ?_, ?_, ?_, hga.grouped, Or.inl (Or.inr he), ?_, ?_⟩
        · rw [ht, putTask, List.length_set]; exact hga.lt
        · exact (congrArg Task.id hget).trans (hU.id.trans hga.id)
        · exact (congrArg Task.line hget).trans (hU.line.trans hga.line)
        · exact (congrArg Task.«at» hget).trans (hU.at_.trans hga.at_)
        · exact (congrArg Task.state hget).trans (hU.state.trans hga.state)
        · exact (congrArg Task.wait hget).trans (hU.wait.trans hga.wait)
        · rw [hget, hU.returnTo]; exact hga.ret
        · intro hd
          rw [ht, putTask, C5Frames.taskIndex_ids (C5Frames.map_id_set hU.id.symm)]
          exact hga.idx hd
      let result := afterMemberReport R ti T.«at» s.agentWaiters
      change Ok s e A (if (R.group.getD { place := 0 }).reported then result
        else Workflow.releaseGroupMembers T ti tells s.agentWaiters ps result)
      change ReferenceOwes s e (if (R.group.getD { place := 0 }).reported then result
        else Workflow.releaseGroupMembers T ti tells s.agentWaiters ps result).effects at href
      by_cases hr : (R.group.getD { place := 0 }).reported = true
      · rw [if_pos hr] at href ⊢
        unfold result at href ⊢
        rw [afterMemberReport_eq] at href ⊢
        simp only [hset, hr, Bool.false_eq_true, ↓reduceIte] at href ⊢
        let g := R.group.getD { place := 0 }
        let F := Workflow.forgetMember Z (memberTaskAfter (R.s.tasks.getD ti default) g T.«at»).id g.place
        have hF : GroupAt s e F ti T := by
          refine ⟨hz.mem, ?_, ?_, ?_, ?_, ?_, ?_, hz.grouped, Or.inl (Or.inr he), ?_, ?_⟩
          all_goals
            simp only [F, forgetMember_tasks]
            first
            | exact hz.lt
            | exact hz.id
            | exact hz.line
            | exact hz.at_
            | exact hz.state
            | exact hz.wait
            | exact hz.ret
            | exact hz.idx
        exact (Ok.settleGroup (Ok.forgetMember hZ) hF href)
      · rw [if_neg hr] at href ⊢
        have hresult : result = Z := by
          unfold result Z
          simp only [afterMemberReport_eq, hset, hr, Bool.false_eq_true, ↓reduceIte]
        rw [hresult] at href ⊢
        exact Ok.releaseGroupMembers he ps Z hZ hz tail href
    · exact Ok.releaseGroupMembers he ps X h hga tail href

set_option maxHeartbeats 4000000 in
theorem good_pullRequestEvent {t : Core.Time} (he : e.kind = EventPullRequest)
    (href : ReferenceOwes s e (pullRequestEvent s t e.pullRequest).2) :
    Good s e (pullRequestEvent s t e.pullRequest).2 := by
  unfold pullRequestEvent at href ⊢
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind, id_pure, id_run, Stepping.out] at href ⊢
  by_cases hg : groupEvent s e.pullRequest = true
  · rw [if_pos hg] at href ⊢
    by_cases hl : (!s.lingers) = true
    · rw [if_pos hl] at href ⊢
      let B : Stepping := { s := { s with pullRequest := e.pullRequest.pullRequest }, effects := [], «at» := t }
      let ti := (taskIndex s.tasks e.pullRequest.task).1
      let T := s.tasks.getD ti default
      have h : Ok s e s.applied B := ok_initPull (s := s) t he (groupEvent_own (s := s) hg)
      have ht : GroupAt s e B ti T := pr_groupAt (s := s) (t := t) he hg
      unfold Workflow.releaseGroupImplementation at href ⊢
      change Good s e (if T.wait == "" then
        Workflow.releaseGroupMembers T ti e.pullRequest.tells s.agentWaiters (groupOf T) B
        else settleGroup B ti s.agentWaiters).effects
      change ReferenceOwes s e (if T.wait == "" then
        Workflow.releaseGroupMembers T ti e.pullRequest.tells s.agentWaiters (groupOf T) B
        else settleGroup B ti s.agentWaiters).effects at href
      by_cases hw : (T.wait == "") = true
      · rw [ite_eq_left hw] at href ⊢
        exact (Ok.releaseGroupMembers he _ _ h ht (fun _ hp => hp) href).good
      · rw [ite_eq_right hw] at href ⊢
        exact (Ok.settleGroup h ht href).good
    · rw [if_neg hl]
      exact good_nil
  rw [if_neg hg]
  unfold Workflow.releaseImplementation
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind, id_pure, id_run, Stepping.out]
  repeat' split
  all_goals (try dsimp only)
  all_goals first
    | (with_reducible exact good_nil)
    | (with_reducible show Good _ _ (moveOn _ _ _ _ _).effects
       exact (Ok.moveOn (ok_update (ok_initPull (s := s) t he (by simp_all)) (C5Frames.lines_refl s))
        (Or.inr (Or.inl he))
        (movesOn_pull he (by simp_all) (by simp_all) _ rfl)).good)
    | (with_reducible show Good _ _ (applyOnMain _ _ _ _ _ _ _).effects
       exact (Ok.applyOnMain (ok_initPull (s := s) t he (by simp_all))
        he
        (movesOn_pull he (by simp_all) (by simp_all) _ rfl)).good)
    | (with_reducible show Good _ _ (endHold _ _ _ _).effects
       exact (Ok.endHold (ok_initPull (s := s) t he (by simp_all))
        he (by simp)
        (endsHold_pull he (by simp_all) (by simp_all) (settled_states (by assumption)) _ rfl)).good)
    | (with_reducible show Good _ _ (tellPullRequestAtAnotherHead _ _ _ _).effects
       exact (Ok.tellPullRequestAtAnotherHead (ok_initPull (s := s) t he (by simp_all))).good)
    | exact good_nil
    | exact (ok_initPull (s := s) t he (by simp_all)).good

/-! ## The held starts' events -/

theorem ok_initAt (t : Core.Time) (he : e.kind ≠ EventPullRequest) :
    Ok s e s.applied { s, effects := [], «at» := t } :=
  ⟨rfl, rfl, rfl, good_nil, fun _ ho => Or.inl ho, C5Frames.lines_refl s, by simp [EventPull, he],
    waiters_init s [], rfl, ⟨rfl, rfl⟩⟩

theorem invalidAgentWait_congr {s1 s2 : State} (hg : s1.generation = s2.generation) (ht : s1.tasks = s2.tasks)
    (ho : s1.ownArchitect = s2.ownArchitect) (w : AgentWaiter) : invalidAgentWait s1 w = invalidAgentWait s2 w := by
  unfold invalidAgentWait invalidAgentWaitAt claimOf
  simp only [hg, ht, ho]

/-- With distinct task ids, the held start `w` is stale by `by_` (`staleWait`) exactly where doc.go's
reading over any task with the start's id gives `by_`: a prior generation's by `RunEnd`; else no such
task, by `TaskWithdrawn`; else the task already took the member's report or neither waits at the place nor stands
at that member (`agent_wait.go:173`), by `EntrySuperseded`; or its step there no longer wants the start, by
`NoLongerWanted`. No reading stops a task (`NoStop`).
With two tasks of one id the readings differ, as `staleWait` reads the first. -/
theorem staleWait_iff (s : State) (w : AgentWaiter) (by_ : Core.Withdrawal) (hd : C5Frames.DistinctTasks s) :
    (by_ ≠ "" ∧ staleWait s w = by_) ↔
      (w.generation ≠ s.generation ∧ by_ = Core.RunEnd ∨
       w.generation = s.generation ∧
        ((∀ t ∈ s.tasks, t.id ≠ w.task) ∧ by_ = Core.TaskWithdrawn ∨
         ∃ t ∈ s.tasks, t.id = w.task ∧
           ((tookReport t w.place = true ∨ ¬ (KeepsWaitAt t w.place ∨ memberStanding t w.place = true)) ∧
              by_ = Core.EntrySuperseded ∨
            tookReport t w.place = false ∧ (KeepsWaitAt t w.place ∨ memberStanding t w.place = true) ∧
              ¬ WantsWait s t w ∧ by_ = Core.NoLongerWanted))) := by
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
        by_cases hk : tookReport T w.place = true ∨ ¬ (KeepsWaitAt T w.place ∨ memberStanding T w.place = true)
        · rw [if_pos hk] at hb
          exact Or.inl ⟨hk, hb.symm⟩
        · rw [if_neg hk] at hb
          have hu : tookReport T w.place = false := Bool.eq_false_iff.mpr fun h => hk (Or.inl h)
          have hkept : KeepsWaitAt T w.place ∨ memberStanding T w.place = true :=
            Classical.byContradiction fun h => hk (Or.inr h)
          by_cases hw : WantsWait s T w
          · rw [if_neg (not_not_intro hw)] at hb
            exact absurd hb.symm hne
          · rw [if_pos hw] at hb
            exact Or.inr ⟨hu, hkept, hw, hb.symm⟩
      · rintro (⟨h, -⟩ | ⟨-, ⟨hall, -⟩ | ⟨t, ht, hid, hc⟩⟩)
        · exact absurd hg h
        · exact absurd hTid (hall T hT)
        obtain rfl := C5Frames.eq_of_ids_nodup hd ht hT (hid.trans hTid.symm)
        rcases hc with ⟨hk, rfl⟩ | ⟨hu, hk, hw, rfl⟩
        · exact ⟨by decide, by rw [if_pos hk]⟩
        · exact ⟨by decide, by
            rw [if_neg (fun h => h.elim (fun ht => by rw [hu] at ht; contradiction) (fun hn => hn hk)),
              if_pos hw]⟩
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
  unfold invalidAgentWait invalidAgentWaitAt at h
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
      exact Or.inl hc.2.2
    · first | exact Or.inr hm | exact Or.inr rfl

/-- A kept wait of no standing member stands at its task's place. -/
theorem invalidAgentWait_at_own {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "")
    (hm : memberStanding (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = false) :
    (s.tasks.getD (taskIndex s.tasks w.task).1 default).«at» = w.place := by
  rcases invalidAgentWait_at h with h1 | h1
  · exact h1
  · rw [hm] at h1
    exact absurd h1 (by decide)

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
closes an open held start only where its event can start it (`hpt`: an agent-available fact of the state's
generation, or the start's own work point; `StartsAt`'s first two cases). -/
theorem good_agentAvailable {at_ : Core.Time} {generation : Int64} {point : Option WorkPoint}
    (he : e.kind ≠ EventPullRequest)
    (hrec : point = none → generation = s.generation →
      e.kind = EventAgentAvailable ∧ e.agentGeneration = s.generation)
    (hpt : generation = s.generation → ∀ episode subject, episode ≠ 0 →
      point.any (fun p => p.episode != episode || p.subject != subject) = false →
        e.kind = EventAgentAvailable ∧ e.agentGeneration = s.generation ∨
          e.kind = EventWorkPoint ∧ e.point.kind = "start" ∧ e.point.episode = episode ∧ e.point.subject = subject) :
    Good s e (agentAvailable s at_ generation point).2 := by
  unfold agentAvailable
  split
  · exact good_nil
  · rename_i hg
    have hg' : generation = s.generation := by simpa using hg
    have hstart' := hpt hg'
    have hstart : ∀ episode subject, episode ≠ 0 →
        point.any (fun p => p.episode != episode || p.subject != subject) = false → StartsAt s e episode subject :=
      fun ep sub h0 hp => Or.inl ((hstart' ep sub h0 hp).imp_right Or.inl)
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
          start_pass
    · split
      · exact (ok_initAt at_ he).good
      · refine (forIn_inv (StartInv s e) ⟨ok_initAt at_ he, fun _ h => h⟩ ?_).1.good
        intro _ _ b hb
        start_pass

/-! ## The settles and the hand-off of a busy agent's start -/

/-- A predicate every pass of a loop over a range keeps holds of what the loop hands back. -/
theorem forIn_range_inv {β : Type} (P : β → Prop) {n : Nat} {init : β} {f : Nat → β → Id (ForInStep β)}
    (h0 : P init) (hf : ∀ i b, P b → P (Id.run (f i b)).value) : P (Id.run (forIn [:n] init f)) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact forIn_inv P h0 fun a _ b hb => hf a b hb

/-- A lost worker's point (`keepLost`) writes the lost workers alone, which `Ok` does not read. -/
theorem ok_keepLost {x : Stepping} {l : Option LostWorker} (h : Ok s e A x) : Ok s e A (keepLost x l) := by
  obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq x l
  rw [hk]
  exact ⟨h.issue, h.owner, h.applied, h.good, h.owed, h.lines, h.pull, h.waiters, h.generation, h.settings⟩

private theorem Ok.endOverRunsWhere {st : Stepping} {starting : Option StartPlace} {scope : OpenRun → Bool}
    (h : Ok s e A st) (he : ∀ r, scope r = true → RunEndEvent s e (runEnd r)) :
    Ok s e A (endOverRuns st starting scope) := by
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
    rename_i hs
    have hscope : scope r = true := by
      cases hsr : scope r <;> simp [hsr] at hs ⊢
    split
    · exact hb
    split
    · exact ok_endRun (r := r) hb (he r hscope)
        (by rename_i hc; simp only [Bool.and_eq_true, decide_eq_true_eq] at hc; exact hc.1)
    · exact ok_emit' (f := runEnd r) hb (by rfl)
  · refine hloop _ _ _ h fun r _ b hb => ?_
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    rename_i hs
    have hscope : scope r = true := by
      cases hsr : scope r <;> simp [hsr] at hs ⊢
    split
    · exact hb
    split
    · exact ok_endRun (r := r) hb (he r hscope)
        (by rename_i hc; simp only [Bool.and_eq_true, decide_eq_true_eq] at hc; exact hc.1)
    · exact ok_emit' (f := runEnd r) hb (by rfl)

/-- A settle's run-end pass: each run it finds over ends, with the tasks still owed for it withdrawn as run
end. -/
theorem Ok.endOverRuns {st : Stepping} {starting : Option StartPlace} (h : Ok s e A st)
    (he : e.kind = EventSettle ∨ e.kind = EventSettleStart) : Ok s e A (endOverRuns st starting) :=
  h.endOverRunsWhere fun _ _ => he.elim Or.inl fun h => Or.inr (Or.inl h)

private def RunPreflightFrame (a b : Stepping) : Prop :=
  b.s.tasks = a.s.tasks ∧ b.s.agentWaiters = a.s.agentWaiters ∧ ∀ o ∈ b.s.owed, o ∈ a.s.owed

private theorem endOverRuns_frame_where (st : Stepping) (starting : Option StartPlace) (scope : OpenRun → Bool) :
    RunPreflightFrame st (endOverRuns st starting scope) := by
  have hloop : ∀ (l : List OpenRun) (b0 : Stepping × List OpenRun) f, RunPreflightFrame st b0.1 →
      (∀ r ∈ l, ∀ b : Stepping × List OpenRun, RunPreflightFrame st b.1 →
        RunPreflightFrame st (Id.run (f r b)).value.1) →
      RunPreflightFrame st (Id.run (forIn l b0 f)).1 :=
    fun l b0 f h0 hf => forIn_inv (fun b : Stepping × List OpenRun => RunPreflightFrame st b.1) h0 hf
  unfold Workflow.endOverRuns
  dsimp only [Id.run, pure, bind]
  split <;> refine hloop _ _ _ ⟨rfl, rfl, fun _ ho => ho⟩ fun r _ b hb => ?_
  all_goals
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · change RunPreflightFrame st (emit (mootOwed b.1 _ Core.RunEnd) (runEnd r)).2
      simp only [RunPreflightFrame, emit_eq, mootOwed_eq, List.mem_filter]
      exact ⟨hb.1, hb.2.1, fun o ho => hb.2.2 o ho.1⟩
    · exact hb

theorem endOverRuns_tasks (st : Stepping) (starting : Option StartPlace) :
    (endOverRuns st starting).s.tasks = st.s.tasks :=
  (endOverRuns_frame_where st starting _).1

theorem handGroupPreflight_tasks (st : Stepping) (t : Task) (ps : List Int64) :
    (handGroupPreflight st t ps).s.tasks = st.s.tasks := by
  have hTasks := congrArg State.tasks (HandGroup.handGroupPreflight_retires st t ps).state
  exact hTasks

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

/-- A hand-off of a group's start to its members (`handMembers`): each member the group has not started is entered at
its own place (`Ok.enterMember`), a step place, so the task stays where it is. -/
theorem Ok.handMembers {ti : Nat} {start : Owe} :
    ∀ (ps : List Int64) (st : Stepping), Ok s e A st →
      (∀ p ∈ ps, isStepPlace (st.s.tasks.getD ti default) p = true) →
      (∀ p ∈ ps, grouped (memberView (st.s.tasks.getD ti default) p) = true) →
      (∀ p ∈ ps, MergeEntered s e (st.s.tasks.getD ti default).id p) →
      Ok s e A (handMembers ti start ps st)
  | [], _, h, _, _, _ => h
  | p :: ps, st, h, hsp, hg, hent => by
    simp only [Workflow.handMembers]
    split
    · exact Ok.handMembers ps st h (fun q hq => hsp q (List.mem_cons_of_mem _ hq))
        (fun q hq => hg q (List.mem_cons_of_mem _ hq))
        fun q hq => hent q (List.mem_cons_of_mem _ hq)
    · have hm := Rows.enterMember_tasks_fresh st (st.s.tasks.getD ti default) p start.movedBack start.report start.reason
        default true start.failed start.fresh (hsp p List.mem_cons_self)
      refine Ok.handMembers ps _
        (Ok.enterMember h (C5Frames.linked_getD h.lines ti) (hg p List.mem_cons_self) (hent p List.mem_cons_self))
        ?_ ?_ ?_
      · rw [hm]
        exact fun q hq => hsp q (List.mem_cons_of_mem _ hq)
      · rw [hm]
        exact fun q hq => hg q (List.mem_cons_of_mem _ hq)
      · rw [hm]
        exact fun q hq => hent q (List.mem_cons_of_mem _ hq)

private theorem clearOwedHandOffWait_effects (x : Stepping) (ti from_ : Nat) :
    (clearOwedHandOffWait x ti from_).effects = x.effects := by
  unfold clearOwedHandOffWait
  dsimp only
  split <;> rfl

private theorem Ok.clearOwedHandOffWait {x : Stepping} {ti from_ : Nat}
    (h : Ok s e A x) : Ok s e A (Workflow.clearOwedHandOffWait { x with carry := [] } ti from_) := by
  unfold Workflow.clearOwedHandOffWait
  dsimp only
  split
  · exact ok_update h
      (C5Frames.lines_putTask h.lines (C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl))
  · exact ok_update h h.lines

private def prependFx (pre : List Effect) (x : Stepping) : Stepping :=
  { x with effects := pre ++ x.effects }

private theorem emit_pair_prependFx (pre : List Effect) (x : Stepping) (f : Effect) :
    emit (prependFx pre x) f = ((emit x f).1, prependFx pre (emit x f).2) := by
  simp only [emit_eq, prependFx, List.append_assoc]

private theorem emit_prependFx (pre : List Effect) (x : Stepping) (f : Effect) :
    (emit (prependFx pre x) f).2 = prependFx pre (emit x f).2 :=
  congrArg Prod.snd (emit_pair_prependFx pre x f)

private theorem owe_prependFx (pre : List Effect) (x : Stepping) (k : EffectKind) (o : Owe) :
    owe (prependFx pre x) k o = prependFx pre (owe x k o) := by
  simp only [owe_eq, prependFx, List.append_assoc]

private theorem mootOwed_prependFx (pre : List Effect) (x : Stepping) (m : Owed → Bool) (w : Core.Withdrawal) :
    mootOwed (prependFx pre x) m w = prependFx pre (mootOwed x m w) := by
  simp only [mootOwed_eq, prependFx, List.append_assoc]

private theorem mootAgentMember_prependFx (pre : List Effect) (x : Stepping) (task : String) (p : Int64)
    (w : Core.Withdrawal) :
    mootAgentMember (prependFx pre x) task p w = prependFx pre (mootAgentMember x task p w) := by
  simp only [Rows.EnterExact.mootAgentMember_spec, prependFx, List.append_assoc]

private theorem tellEnded_prependFx (pre : List Effect) (x : Stepping) (n : Notice) :
    tellEnded (prependFx pre x) n = prependFx pre (tellEnded x n) := by
  by_cases hn : (n.kind != "") = true
  · simp only [tellEnded, hn, ↓reduceIte, emit_prependFx]
  · simp only [tellEnded, if_neg hn]

private theorem forgetMember_prependFx (pre : List Effect) (x : Stepping) (task : String) (p : Int64) :
    forgetMember (prependFx pre x) task p = prependFx pre (forgetMember x task p) := by
  unfold forgetMember
  by_cases hx : (!x.s.runningAgentsKnown) = true <;> simp only [prependFx, hx, ↓reduceIte] <;> rfl

private theorem waitMember_prependFx (pre : List Effect) (x : Stepping) (t : Task) (p : Int64)
    (ls : LineStep) (o : Owe) (since : Core.Time) :
    waitMember (prependFx pre x) t p ls o since = prependFx pre (waitMember x t p ls o since) := by
  let request : Owe := { (default : Owe) with
    claim := o.claim, role := ls.role, task := t.id, place := p, phase := ls.phase, movedBack := o.movedBack,
    report := o.report, reason := o.reason, failed := o.failed, groupReports := o.groupReports, fresh := o.fresh }
  let a := agentOfStep ls o.claim
  let identity (B : Stepping) : AgentWaitIdentity :=
    { generation := B.s.generation, since, agent := a.planned, claimAgent := a.claim }
  let requested (I : AgentWaitIdentity) : Effect :=
    { (default : Effect) with kind := EffectAwaitAgent, owe := request, agentWait := I }
  let enqueue (B : Stepping) (w : AgentWaiter) : Stepping := { B with
    s.runningAgents := (forgetMember B t.id p).s.runningAgents
    s.agentWaiters := put B.s.agentWaiters w fun x y =>
      (compare x.since y.since).then <| (compare x.task y.task).then (compare x.episode y.episode) }
  let finish (B : Stepping) (id : Core.EffectID) (I : AgentWaitIdentity) :=
    let w := waiterOfAwait { requested I with id }
    let Q := enqueue B w
    let opened : Core.Open :=
      { kind := "start", subject := agentWaitSubject Q.s.issue w, episode := id,
        owner := Q.s.owner, workLimit := Core.StartBound, «until» := 0 }
    (emit Q { (default : Effect) with kind := EffectOpen, «open» := opened }).2
  let pass (B : Stepping) :=
    let I := identity B
    let E := emit B (requested I)
    finish E.2 E.1 I
  change pass (mootAgentMember (prependFx pre x) t.id p Core.EntrySuperseded) =
    prependFx pre (pass (mootAgentMember x t.id p Core.EntrySuperseded))
  rw [mootAgentMember_prependFx]
  generalize mootAgentMember x t.id p Core.EntrySuperseded = B
  have henqueue (Q : Stepping) (w : AgentWaiter) : enqueue (prependFx pre Q) w = prependFx pre (enqueue Q w) := by
    unfold enqueue
    rw [forgetMember_prependFx] <;> rfl
  have hfinish (Q : Stepping) (id : Core.EffectID) (I : AgentWaitIdentity) :
      finish (prependFx pre Q) id I = prependFx pre (finish Q id I) := by
    let w := waiterOfAwait { requested I with id }
    let Z := enqueue Q w
    let opened : Core.Open :=
      { kind := "start", subject := agentWaitSubject Z.s.issue w, episode := id,
        owner := Z.s.owner, workLimit := Core.StartBound, «until» := 0 }
    let f : Effect := { (default : Effect) with kind := EffectOpen, «open» := opened }
    change (emit (enqueue (prependFx pre Q) w) f).2 = prependFx pre (emit (enqueue Q w) f).2
    rw [henqueue, emit_prependFx] <;> rfl
  change finish (emit (prependFx pre B) (requested (identity B))).2
    (emit (prependFx pre B) (requested (identity B))).1 (identity B) =
    prependFx pre (finish (emit B (requested (identity B))).2 (emit B (requested (identity B))).1 (identity B))
  rw [emit_pair_prependFx]
  exact hfinish _ _ _

private theorem remember_prependFx (pre : List Effect) (x : Stepping) (t : Task) (ls : LineStep) (claim : String) :
    rememberRunningAgent (prependFx pre x) t ls claim = prependFx pre (rememberRunningAgent x t ls claim) := by
  unfold rememberRunningAgent
  by_cases hx : (!x.s.runningAgentsKnown || t.id == "" || claim == "" || ls.owner || ls.phase == Merging) = true <;>
    simp only [prependFx, hx, ↓reduceIte] <;> rfl

private def handReadyRest (x : Stepping) (t : Task) (ls : LineStep) (claim : String) (mb : Bool)
    (c : Handoff) (reason : String) (n : Notice) (fd : FailedInput) (fresh : Bool) : Stepping :=
  let entry := max (highestEntry x.s.runs ls.role) (roleEntry x.s.entries ls.role) + 1
  let y := { x with s.runs := putRun x.s.runs { (default : Run) with
    task := t.id, place := t.«at», role := ls.role, claim, entry, movedBack := mb, given := true,
    startHead := if grouped t then c.head else "" } }
  let z := if ls.role == Reviewer then { y with s.linked := withoutLinkedDecisions y.s.linked } else y
  tellEnded (rememberRunningAgent (owe z EffectOweTask { (default : Owe) with
    claim, role := ls.role, task := t.id, place := t.«at», phase := ls.phase, entry, movedBack := mb,
    report := c, reason, failed := fd, fromAgentWait := true, groupReports := x.carry, fresh }) t ls claim) n

private theorem enterReady_hand_split (x : Stepping) (t : Task) (ls : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (n : Notice) (fd : FailedInput) (fresh : Bool)
    (hm : ls.phase ≠ Merging) :
    enterReady x t ls claim mb c reason n true fd fresh =
      handReadyRest (mootOwed (HandGroup.readyHead x t ls true)
        (fun o => o.task == t.id && o.place == t.«at» && o.role == ls.role) Core.EntrySuperseded)
        t ls claim mb c reason n fd fresh := by
  have hm' : (ls.phase == Merging) = false := by simpa using hm
  unfold enterReady handReadyRest
  simp only [HandGroup.readyHead, HandGroup.handRows, Bool.not_true, Bool.false_eq_true, ↓reduceIte,
    Id.run_pure, Id.run_bind, Rows.id_pure, Rows.id_run, Rows.id_bind]
  rcases hrow : rowOf x.s.rows t.id t.«at» ls.role with ⟨row, stands⟩
  cases hrv : (ls.role == Reviewer) <;> cases stands <;> cases hp : row.decision.person <;>
    cases hq : (row.decision.state != "") <;>
    simp only [hrv, hp, hq, hm', Bool.true_and, Bool.and_true, Bool.false_and, Bool.and_false, Bool.not_true,
      Bool.not_false, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, Rows.id_pure, Rows.id_run,
      Rows.id_bind] <;> rfl

private def handMemberBusy (x : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (fd : FailedInput) (fresh : Bool) : Stepping :=
  let y := mootOwed (Rows.EnterExact.rowsIf x (memberView t p) (stepAt t p).1)
    (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
  let o := { Rows.EnterExact.memberWaitOwe x t p mb c reason fd y.carry with fresh }
  waitMember y t p (stepAt t p).1 o y.«at»

private theorem enterMember_hand_cases (x : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff)
    (reason : String) (fd : FailedInput) (fresh : Bool) :
    enterMember x t p mb c reason default true fd fresh =
      if ((stepAt t p).1.phase == Accepting) = true then enterMember x t p mb c reason default true fd false
      else if memberBusy x.s (memberView t p) (stepAt t p).1 (claimOf x.s (memberView t p) p) = true then
        handMemberBusy x t p mb c reason fd fresh
      else enterReady x (memberView t p) (stepAt t p).1 (claimOf x.s (memberView t p) p)
        mb c reason default true fd fresh := by
  unfold enterMember handMemberBusy Rows.EnterExact.memberWaitOwe Rows.EnterExact.rowsIf
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run, Rows.id_bind]
  by_cases ha : ((stepAt t p).1.phase == Accepting) = true
  · simp only [ha, ↓reduceIte]
  · simp only [ha, Bool.false_eq_true, ↓reduceIte]
    by_cases hb : memberBusy x.s (memberView t p) (stepAt t p).1 (claimOf x.s (memberView t p) p) = true
    · simp only [hb, ↓reduceIte]
      rcases enteredRow x.s (memberView t p) (stepAt t p).1 with ⟨row, stands⟩
      cases stands <;> rfl
    · simp only [hb, Bool.false_eq_true, ↓reduceIte]

private theorem enterReady_hand_prependFx (pre : List Effect) (x : Stepping) (t : Task) (ls : LineStep)
    (claim : String) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) (fd : FailedInput)
    (fresh : Bool) (hm : ls.phase ≠ Merging) :
    enterReady (prependFx pre x) t ls claim mb c reason n true fd fresh =
      prependFx pre (enterReady x t ls claim mb c reason n true fd fresh) := by
  rw [enterReady_hand_split _ _ _ _ _ _ _ _ _ _ hm, enterReady_hand_split _ _ _ _ _ _ _ _ _ _ hm]
  let m : Owed → Bool := fun o => o.task == t.id && o.place == t.«at» && o.role == ls.role
  let y := mootOwed (HandGroup.readyHead x t ls true) m Core.EntrySuperseded
  change handReadyRest
    (mootOwed (prependFx pre (HandGroup.readyHead x t ls true)) m Core.EntrySuperseded)
      t ls claim mb c reason n fd fresh = prependFx pre (handReadyRest y t ls claim mb c reason n fd fresh)
  rw [mootOwed_prependFx]
  unfold handReadyRest
  dsimp only
  by_cases hr : (ls.role == Reviewer) = true <;>
    simp only [hr, ↓reduceIte] <;>
    rw [← tellEnded_prependFx, ← remember_prependFx, ← owe_prependFx] <;> rfl

private theorem enterMember_hand_prependFx (pre : List Effect) (x : Stepping) (t : Task) (p : Int64)
    (mb : Bool) (c : Handoff) (reason : String) (fd : FailedInput) (fresh : Bool)
    (hm : (stepAt t p).1.phase ≠ Merging) :
    enterMember (prependFx pre x) t p mb c reason default true fd fresh =
      prependFx pre (enterMember x t p mb c reason default true fd fresh) := by
  rw [enterMember_hand_cases (prependFx pre x) t p mb c reason fd fresh,
    enterMember_hand_cases x t p mb c reason fd fresh]
  by_cases ha : ((stepAt t p).1.phase == Accepting) = true
  · rw [if_pos ha, if_pos ha]
    rw [Rows.EnterExact.enterMember_cases, Rows.EnterExact.enterMember_cases, if_pos ha, if_pos ha]
    let m : Owed → Bool := fun o => o.task == t.id && o.place == p
    let B := mootOwed (mootAgentMember x t.id p Core.EntrySuperseded) m Core.EntrySuperseded
    let B' := mootOwed (mootAgentMember (prependFx pre x) t.id p Core.EntrySuperseded) m Core.EntrySuperseded
    let run : Run := { (default : Run) with
      task := t.id, place := p, role := (stepAt t p).1.role, claim := claimOf x.s (memberView t p) p }
    let notice (Q : Stepping) : Notice := { (default : Notice) with
      to := Q.s.owner, kind := "owner-step-start", task := t.id, place := p, role := (stepAt t p).1.role,
      phase := (stepAt t p).1.phase, why := reason }
    let f (Q : Stepping) : Effect := { (default : Effect) with kind := EffectNotice, notice := notice Q }
    have hdefault (Q : Stepping) : tellEnded Q default = Q := rfl
    simp only [Bool.true_and, hdefault]
    let ready (q : Stepping) :=
      let Q := clearSignOff q (memberView t p)
      (emit { Q with s.runs := putRun Q.s.runs run } (f Q)).2
    change (if decide (run ∈ B'.s.runs) then B' else ready B') =
      prependFx pre (if decide (run ∈ B.s.runs) then B else ready B)
    have hp : B' = prependFx pre B := by simp only [B', B, mootAgentMember_prependFx, mootOwed_prependFx]
    rw [hp]
    have ht : decide (run ∈ (prependFx pre B).s.runs) = decide (run ∈ B.s.runs) := rfl
    by_cases hr : (decide (run ∈ B.s.runs)) = true
    · simp only [ht, hr, ↓reduceIte]
    · simp only [ht, hr, Bool.false_eq_true, ↓reduceIte]
      unfold ready
      have hc : clearSignOff (prependFx pre B) (memberView t p) =
          prependFx pre (clearSignOff B (memberView t p)) := by
        by_cases he : ((stepAt (memberView t p) (memberView t p).«at»).1.phase != Accepting) = true <;>
          simp only [Workflow.clearSignOff, he, ↓reduceIte] <;> rfl
      rw [hc]
      rw [← emit_prependFx] <;> rfl
  · rw [if_neg ha, if_neg ha]
    let v := memberView t p
    let ls := (stepAt t p).1
    let claim := claimOf x.s v p
    change (if memberBusy x.s v ls claim then handMemberBusy (prependFx pre x) t p mb c reason fd fresh
      else enterReady (prependFx pre x) v ls claim mb c reason default true fd fresh) =
      prependFx pre (if memberBusy x.s v ls claim then handMemberBusy x t p mb c reason fd fresh
        else enterReady x v ls claim mb c reason default true fd fresh)
    by_cases hb : memberBusy x.s v ls claim = true
    · have hr : Rows.EnterExact.rowsIf (prependFx pre x) v ls = prependFx pre (Rows.EnterExact.rowsIf x v ls) := by
        unfold Rows.EnterExact.rowsIf
        by_cases hy : (enteredRow x.s v ls).2 = true <;> simp only [prependFx, hy, ↓reduceIte] <;> rfl
      rw [if_pos hb, if_pos hb]
      unfold handMemberBusy
      dsimp only
      rw [hr, mootOwed_prependFx]
      let Y := mootOwed (Rows.EnterExact.rowsIf x v ls) (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
      let o := { Rows.EnterExact.memberWaitOwe x t p mb c reason fd Y.carry with fresh }
      change waitMember (prependFx pre Y) t p ls o Y.«at» = prependFx pre (waitMember Y t p ls o Y.«at»)
      rw [waitMember_prependFx]
    · simp only [hb, ↓reduceIte]
      exact enterReady_hand_prependFx pre x v ls claim mb c reason default fd fresh hm

private theorem handMembers_prependFx (pre : List Effect) (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (x : Stepping),
      (∀ p ∈ ps, isStepPlace (x.s.tasks.getD ti default) p = true) →
      handMembers ti start ps (prependFx pre x) = prependFx pre (handMembers ti start ps x)
  | [], _, _ => rfl
  | p :: ps, x, hx => by
    let T := x.s.tasks.getD ti default
    have ht := hx p List.mem_cons_self
    let B := enterMember x T p start.movedBack start.report start.reason default true start.failed start.fresh
    have hf : B.s.tasks = x.s.tasks := Rows.enterMember_tasks_fresh _ _ _ _ _ _ _ _ _ _ ht
    have hm := (isStepPlace_eq_true ht).2.2
    simp only [handMembers]
    change (if memberStarted x.s T p then handMembers ti start ps (prependFx pre x)
      else handMembers ti start ps (enterMember (prependFx pre x) T p start.movedBack start.report
        start.reason default true start.failed start.fresh)) =
        prependFx pre (if memberStarted x.s T p then handMembers ti start ps x else handMembers ti start ps B)
    split
    · exact handMembers_prependFx pre ti start ps x (fun q hq => hx q (List.mem_cons_of_mem _ hq))
    · rw [enterMember_hand_prependFx _ _ _ _ _ _ _ _ _ hm]
      exact handMembers_prependFx pre ti start ps B (by rw [hf]; exact fun q hq => hx q (List.mem_cons_of_mem _ hq))

private def MemberWorkerAnswer (t : Task) (p : Int64) (f : Effect) : Prop :=
  (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧
    f.owe.task = t.id ∧ f.owe.place = p ∧ f.owe.role = (stepAt t p).1.role

private theorem enterMember_workerAnswer (x : Stepping) (t : Task) (p : Int64) (start : Owe)
    (hp : isStepPlace t p = true) (ha : (stepAt t p).1.phase ≠ Accepting) :
    ∃ f ∈ (enterMember x t p start.movedBack start.report start.reason default true start.failed start.fresh).effects,
      MemberWorkerAnswer t p f := by
  rw [enterMember_hand_cases, if_neg (fun h => ha (beq_iff_eq.mp h))]
  let v := memberView t p
  let ls := (stepAt t p).1
  let claim := claimOf x.s v p
  by_cases hb : memberBusy x.s v ls claim = true
  · rw [if_pos hb]
    let X := mootOwed (Rows.EnterExact.rowsIf x v ls) (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
    let O : Owe := { (default : Owe) with
      claim, movedBack := start.movedBack, report := start.report, reason := start.reason,
      failed := start.failed, groupReports := X.carry, fresh := start.fresh }
    change ∃ f ∈ (waitMember X t p ls O X.«at»).effects, MemberWorkerAnswer t p f
    unfold waitMember
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run, emit_eq]
    exact ⟨_, List.mem_append_left _ (List.mem_append_right _ List.mem_cons_self), Or.inr rfl, rfl, rfl, rfl⟩
  · rw [if_neg hb, enterReady_hand_split _ _ _ _ _ _ _ _ _ _ (isStepPlace_eq_true hp).2.2]
    let Y := mootOwed (HandGroup.readyHead x v ls true)
      (fun o => o.task == v.id && o.place == v.«at» && o.role == ls.role) Core.EntrySuperseded
    let entry := max (highestEntry Y.s.runs ls.role) (roleEntry Y.s.entries ls.role) + 1
    let B := { Y with s.runs := putRun Y.s.runs { (default : Run) with
      task := v.id, place := v.«at», role := ls.role, claim, entry, movedBack := start.movedBack, given := true,
      startHead := if grouped v then start.report.head else "" } }
    let Z := if ls.role == Reviewer then { B with s.linked := withoutLinkedDecisions B.s.linked } else B
    let o : Owe := { (default : Owe) with
      claim, role := ls.role, task := v.id, place := v.«at», phase := ls.phase, entry, movedBack := start.movedBack,
      report := start.report, reason := start.reason, failed := start.failed, fromAgentWait := true,
      groupReports := Y.carry, fresh := start.fresh }
    change ∃ f ∈ (rememberRunningAgent (owe Z EffectOweTask o) v ls claim).effects, MemberWorkerAnswer t p f
    obtain ⟨_, h⟩ := rememberRunningAgent_eq (owe Z EffectOweTask o) v ls claim
    rw [h]
    change ∃ f ∈ (owe Z EffectOweTask o).effects, MemberWorkerAnswer t p f
    rw [owe_eq]
    exact ⟨{ (default : Effect) with id := Z.s.lastEffect + 1, kind := EffectOweTask, owe := o },
      List.mem_append_right _ List.mem_cons_self, Or.inl rfl, rfl, rfl, rfl⟩

private theorem handMembers_keepsFx (ti : Nat) (start : Owe) (ps : List Int64) (x : Stepping)
    (hsp : ∀ p ∈ ps, isStepPlace (x.s.tasks.getD ti default) p = true) :
    ∀ f ∈ x.effects, f ∈ (handMembers ti start ps x).effects := by
  have h := handMembers_prependFx x.effects ti start ps { x with effects := [] } hsp
  rw [show prependFx x.effects { x with effects := [] } = x from by
    cases x
    simp only [prependFx, List.append_nil]] at h
  intro f hf
  rw [h]
  exact List.mem_append_left _ hf

private theorem enterMember_hand_adds (x : Stepping) (t : Task) (p : Int64) (start : Owe)
    (hp : isStepPlace t p = true) :
    HandGroup.Adds x
      (enterMember x t p start.movedBack start.report start.reason default true start.failed start.fresh)
      t.id (· = p) := by
  rw [enterMember_hand_cases]
  split
  · exact HandGroup.enterMember_adds _ _ _ _ _ _ _ _ _ hp
  · split
    · unfold handMemberBusy
      exact HandGroup.adds_trans'
        (HandGroup.adds_trans' (HandGroup.adds_rowsIf _ _ _) (HandGroup.adds_mootOwed _ _ _))
        (HandGroup.adds_waitMember _ _ _ _ _ _)
    · rw [enterReady_hand_split _ _ _ _ _ _ _ _ _ _ (isStepPlace_eq_true hp).2.2]
      refine HandGroup.adds_trans' (HandGroup.adds_readyHead x (memberView t p) (stepAt t p).1 true) ?_
      refine HandGroup.adds_trans' (HandGroup.adds_mootOwed _ (fun o => o.task == (memberView t p).id &&
        o.place == (memberView t p).«at» && o.role == (stepAt t p).1.role) Core.EntrySuperseded) ?_
      unfold handReadyRest
      dsimp only
      refine HandGroup.adds_trans' ?_ (HandGroup.adds_tellEnded _ _)
      refine HandGroup.adds_trans' ?_ (HandGroup.adds_remember _ _ _ _)
      refine HandGroup.adds_trans' ?_ (HandGroup.adds_owe _ _ _)
      split <;> exact ⟨rfl, rfl, fun _ hw => Or.inl hw, fun _ ho => Or.inl ho, rfl,
        fun _ hr hn => HandGroup.mem_putRun_of hr fun h => hn ⟨h.1, h.2⟩⟩

private theorem handMembers_workerAnswer (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (x : Stepping) (p : Int64),
      (∀ q ∈ ps, isStepPlace (x.s.tasks.getD ti default) q = true) →
      p ∈ ps → (stepAt (x.s.tasks.getD ti default) p).1.phase ≠ Accepting →
      memberStarted x.s (x.s.tasks.getD ti default) p = false →
      ∃ f ∈ (handMembers ti start ps x).effects, MemberWorkerAnswer (x.s.tasks.getD ti default) p f
  | [], _, _, _, hp, _, _ => False.elim (List.not_mem_nil hp)
  | q :: qs, x, p, hs, hp, ha, hfalse => by
    let T := x.s.tasks.getD ti default
    let B := enterMember x T q start.movedBack start.report start.reason default true start.failed start.fresh
    have hq : isStepPlace T q = true := hs q List.mem_cons_self
    have hB : HandGroup.Adds x B T.id (· = q) :=
      enterMember_hand_adds x T q start hq
    have hrest : ∀ r ∈ qs, isStepPlace T r = true := fun r hr => hs r (List.mem_cons_of_mem _ hr)
    have hrest' : ∀ r ∈ qs, isStepPlace (B.s.tasks.getD ti default) r = true := by rw [hB.1]; exact hrest
    by_cases hqp : p = q
    · subst p
      simp only [handMembers, hfalse, Bool.false_eq_true, ↓reduceIte]
      obtain ⟨f, hf, hworker⟩ := enterMember_workerAnswer x T q start hq ha
      exact ⟨f, handMembers_keepsFx ti start qs B hrest' f hf, hworker⟩
    · have hp' : p ∈ qs := (List.mem_cons.mp hp).resolve_left hqp
      rw [handMembers]
      split
      · exact handMembers_workerAnswer ti start qs x p hrest hp' ha hfalse
      · have hha : (stepAt (B.s.tasks.getD ti default) p).1.phase ≠ Accepting := by rw [hB.1]; exact ha
        have hskip : memberStarted B.s (B.s.tasks.getD ti default) p = false := by
          rw [hB.1]
          exact hB.memberStarted rfl hqp hfalse
        obtain ⟨f, hf, hw⟩ := handMembers_workerAnswer ti start qs B p hrest' hp' hha hskip
        rw [hB.1] at hw
        exact ⟨f, hf, hw⟩

private theorem handGroup_owe_reenters (st : Stepping) (t : Task) (ps : List Int64) {o : Owed}
    (h : handGroupSupersedesOwe st.s t ps o = true) :
    o.task = t.id ∧ o.place ∈ ps ∧ (stepAt t o.place).1.role = o.role ∧
    memberStarted (mootOwed st (handGroupSupersedesOwe st.s t ps) Core.EntrySuperseded).s t o.place = false := by
  let p := o.place
  let role := (stepAt t p).1.role
  let back := memberHasOtherStart st.s t p
  let other := st.s.owed.any (fun r => r.task == t.id && r.place == p && r.role != o.role)
  change (o.task == t.id && ps.contains p && ((stepAt t p).2 && role == o.role && !back && !other)) = true at h
  simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at h
  obtain ⟨⟨hid, hmem⟩, ⟨⟨⟨hstep, hrole⟩, hback⟩, hother⟩⟩ := h
  refine ⟨hid, List.contains_iff_mem.mp hmem, hrole, ?_⟩
  rw [mootOwed_eq]
  change (back || ((st.s.owed.filter (fun r => !handGroupSupersedesOwe st.s t ps r)).any
    (fun r => r.task == t.id && r.place == p))) = false
  rw [hback, Bool.false_or]
  apply Bool.eq_false_iff.mpr
  intro ha
  obtain ⟨r, hrf, hr⟩ := List.any_eq_true.mp ha
  obtain ⟨hrm, hkeep⟩ := List.mem_filter.mp hrf
  simp only [Bool.and_eq_true, beq_iff_eq] at hr
  have hsame : r.role = o.role := Classical.byContradiction fun hn => by
    have hSome : other = true := List.any_eq_true.mpr ⟨r, hrm, by simp [hr.1, hr.2, hn]⟩
    rw [hother] at hSome
    contradiction
  have hkill : handGroupSupersedesOwe st.s t ps r = true := by
    unfold handGroupSupersedesOwe
    rw [hr.2, hsame, hr.1]
    change (t.id == t.id && ps.contains p && ((stepAt t p).2 && role == o.role && !back && !other)) = true
    simp only [beq_self_eq_true, Bool.true_and, hmem, hstep, hrole, hback, hother,
      Bool.not_false, Bool.and_true]
  rw [hkill] at hkeep
  exact Bool.false_ne_true hkeep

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

private theorem invalidAgentWaitAt_arch {s s' : State} (h : s'.ownArchitect = s.ownArchitect)
    (t : Task) (w : AgentWaiter) : invalidAgentWaitAt s' t w = invalidAgentWaitAt s t w := by
  unfold invalidAgentWaitAt claimOf
  rw [h]

private theorem Ok.repairHeldWaits {st : Stepping} {t : Task} (h : Ok s e A st)
    (ht : HandOffRepairEntry s e t) (harch : st.s.ownArchitect = s.ownArchitect)
    (hinput : ∀ w ∈ st.s.agentWaiters, w ∈ s.agentWaiters) :
    Ok s e A (mootAgentWaits st (handGroupRepairsHeldWait st.s t (groupOf t)) Core.EntrySuperseded) := by
  refine h.startMoots (startMoots_mootAgentWaits st _ _) fun f _ hm => ?_
  obtain ⟨w, hw, hmatch, hep, hfm⟩ := hm
  have hs : handGroupRepairsHeldWait s t (groupOf t) w = true := by
    unfold handGroupRepairsHeldWait at hmatch ⊢
    rwa [h.generation, invalidAgentWaitAt_arch harch] at hmatch
  have hg : w.generation = s.generation := by
    have hh := hs
    simp only [handGroupRepairsHeldWait, Bool.and_eq_true, beq_iff_eq] at hh
    exact hh.1.1.2
  refine ⟨by rw [hfm], w, ?_, ?_⟩
  · rw [hfm]
    exact ⟨hep, Or.inl (hinput w hw), rfl, by simp only [agentWaitSubject, startSubject, h.issue]⟩
  · rw [hfm]
    refine Or.inr ⟨Core.EntrySuperseded, Or.inr ⟨rfl, Or.inr (Or.inr (Or.inl ⟨t, ht, hs⟩))⟩, Or.inl ⟨hg, ?_⟩⟩
    simp [hg.trans h.generation.symm]

private theorem Ok.repairHeldOwe {st : Stepping} {t : Task} (h : Ok s e A st)
    (ht : HandOffRepairEntry s e t) (hinput : ∀ o ∈ st.s.owed, o ∈ s.owed) :
    Ok s e A (mootOwed st (handGroupRepairsHeldOwe t (groupOf t)) Core.EntrySuperseded) := by
  let mask := handGroupRepairsHeldOwe t (groupOf t)
  let l := emitted (mootOf st.s.issue Core.EntrySuperseded) st.s.lastEffect (st.s.owed.filter mask)
  rw [mootOwed_eq]
  refine ⟨h.issue, h.owner, h.applied, ?_, ?_, h.lines, h.pull, ?_, h.generation, h.settings⟩
  · change Good s e (st.effects ++ l)
    have hk (f : Effect) (hf : f ∈ l) : f.kind = EffectMoot := (mem_emitted_moot hf).1
    refine good_append h.good (paired_moots hk) ?_ ?_
    · intro f hf hc
      exact absurd ((hk f hf).symm.trans hc) (by decide)
    · intro f hf _
      obtain ⟨o, ho, hfo⟩ := mem_emitted hf
      obtain ⟨how, hom⟩ := List.mem_filter.mp ho
      have hi := hinput o how
      refine Or.inl ⟨o, Or.inl hi, ?_, ?_⟩
      · rw [hfo]
        simp only [mootOf, h.issue]
      · rw [hfo]
        exact Or.inl ⟨rfl, Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨hi, t, ht, hom⟩)))))⟩
  · intro o ho
    exact Or.inl (hinput o (List.mem_filter.mp ho).1)
  · exact waiters_after h.waiters (WaitersFrom.of_eq rfl)

private theorem repairHeldPrefix {x : Stepping} {t : Task}
    (hx : Ok s e A x) (ht : HandOffRepairEntry s e t) (ha : x.s.ownArchitect = s.ownArchitect)
    (hw : ∀ w ∈ x.s.agentWaiters, w ∈ s.agentWaiters) (ho : ∀ o ∈ x.s.owed, o ∈ s.owed) :
    let waits := mootAgentWaits x (handGroupRepairsHeldWait x.s t (groupOf t)) Core.EntrySuperseded
    let out := if repairsHeld t (groupOf t) then mootOwed waits (handGroupRepairsHeldOwe t (groupOf t)) Core.EntrySuperseded
      else x
    Ok s e A out ∧ out.s.tasks = x.s.tasks ∧ (∀ w ∈ out.s.agentWaiters, w ∈ s.agentWaiters) ∧
      (∀ o ∈ out.s.owed, o ∈ s.owed) := by
  let mask := handGroupRepairsHeldWait x.s t (groupOf t)
  let waits := mootAgentWaits x mask Core.EntrySuperseded
  dsimp only
  split
  · have hs := startMoots_mootAgentWaits x mask Core.EntrySuperseded
    have hwaits : Ok s e A waits := hx.repairHeldWaits ht ha hw
    have hho : ∀ o ∈ waits.s.owed, o ∈ s.owed := fun o hm => ho o (hs.owed ▸ hm)
    refine ⟨hwaits.repairHeldOwe ht hho, ?_, ?_, ?_⟩
    · rw [SettleFrame.mootOwed_tasks]
      exact hs.tasks
    · intro w hm
      apply hw w
      apply hs.waiters w
      simpa only [mootOwed_eq] using hm
    · intro o hm
      simp only [mootOwed_eq, List.mem_filter] at hm
      exact hho o hm.1
  · exact ⟨hx, rfl, hw, ho⟩

private theorem forIn_none_excludes {α β γ : Type} {v : γ}
    {f : α → Option γ × β → Id (ForInStep (Option γ × β))} {l : List α} {b0 : β} {a : α}
    (hn : (Id.run (forIn l ((none : Option γ), b0) f)).1 = none) (ha : a ∈ l)
    (hf : ∀ a b, (∃ b', f a (none, b) = ForInStep.yield (none, b')) ∨
      (∃ b', f a (none, b) = ForInStep.done (some v, b')))
    (hfire : ∀ b, ∃ b', f a (none, b) = ForInStep.done (some v, b')) : False := by
  have hfired := hn.symm.trans (forIn_some v f a hf hfire l b0 ha)
  cases hfired

/-- The run prefix answers its own moots; each same-role owe the second pass removes is answered by the
member fold, or by entering that exact accepting member. -/
private theorem good_awaitGroup {at_ : Core.Time} {ti : Nat} (hRepair : HandOffRepairEntry s e (s.tasks.getD ti default)) :
    Good s e (handGroup { s, effects := [], «at» := at_ } ti e.agentStart).effects := by
  let Q : Stepping := { s, effects := [], «at» := at_ }
  let T := s.tasks.getD ti default
  let ps := groupOf T
  let scope : OpenRun → Bool := fun r => r.task == T.id && ps.contains r.place
  let R := endOverRuns Q none scope
  have he := hRepair.1
  have hm := hRepair.2.1
  have hA := hRepair.2.2.1
  have hg := hRepair.2.2.2.2.1
  have hQ : Ok s e s.applied Q := ok_initAt _ (by rw [he]; decide)
  have hR : Ok s e s.applied R := hQ.endOverRunsWhere fun r hr => by
    have ⟨hi, hp⟩ := (Bool.and_eq_true _ _).mp hr
    exact Or.inr (Or.inr (Or.inr (Or.inl ⟨he, T, hm, (beq_iff_eq.mp hi).symm, hA, hg, List.contains_iff_mem.mp hp⟩)))
  have hRF : RunPreflightFrame Q R := endOverRuns_frame_where Q none scope
  let waits := mootAgentWaits R (handGroupRepairsHeldWait R.s T ps) Core.EntrySuperseded
  let P := if repairsHeld T ps then mootOwed waits (handGroupRepairsHeldOwe T ps) Core.EntrySuperseded else R
  have harch : R.s.ownArchitect = s.ownArchitect := by
    have hField := congrArg State.ownArchitect (HandGroup.endOverRuns_retires Q none scope).state
    exact hField
  obtain ⟨hP, hPt, hPw, hPo⟩ := repairHeldPrefix hR hRepair harch
    (fun w hw => hRF.2.1 ▸ hw) hRF.2.2
  have hlinked : C5Frames.Linked s T := C5Frames.linked_getD hQ.lines ti
  have hpos (p : Int64) (hp : p ∈ ps) : isStepPlace T p = true :=
    mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp
  have hgrp (p : Int64) (hp : p ∈ ps) : grouped (memberView T p) = true :=
    HandGroup.grouped_member (isStepPlace_of_grouped hg) hg hp
  have hent (p : Int64) (hp : p ∈ ps) : MergeEntered s e T.id p := by
    intro _
    refine Or.inr ⟨T, hm, rfl, T.«at», Or.inl (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, hA⟩)))), ?_⟩
    rw [groupOf_congr (u := { T with «at» := T.«at» }) (t := T) rfl rfl]
    exact hp
  by_cases hw : (T.wait != "") = true
  · let mask := handGroupSupersedesOwe P.s T ps
    let X := mootOwed P mask Core.EntrySuperseded
    let M := emitted (mootOf P.s.issue Core.EntrySuperseded) P.s.lastEffect (P.s.owed.filter mask)
    let start := if e.agentStart.report == default && e.agentStart.groupReports.isEmpty then
      { e.agentStart with report := completedWork X.s T } else e.agentStart
    let V : Stepping := { X with effects := [], carry := start.groupReports }
    let W := handMembers ti start ps V
    have hVt : V.s.tasks = s.tasks :=
      (SettleFrame.mootOwed_tasks P mask Core.EntrySuperseded).trans (hPt.trans hRF.1)
    have hV : Ok s e s.applied V := by
      unfold V X
      rw [mootOwed_eq]
      exact ⟨hP.issue, hP.owner, hP.applied, good_nil, fun o ho => Or.inl (hPo o (List.mem_filter.mp ho).1),
        hP.lines, hP.pull, fun w hw => waiters_init s [] w (hPw w hw), hP.generation, hP.settings⟩
    have hsp' : ∀ p ∈ ps, isStepPlace (V.s.tasks.getD ti default) p = true := by rw [hVt]; exact hpos
    have hgrp' : ∀ p ∈ ps, grouped (memberView (V.s.tasks.getD ti default) p) = true := by rw [hVt]; exact hgrp
    have hent' : ∀ p ∈ ps, MergeEntered s e (V.s.tasks.getD ti default).id p := by rw [hVt]; exact hent
    have hW : Ok s e s.applied W := Ok.handMembers ps V hV hsp' hgrp' hent'
    have hfold : (handMembers ti start ps { X with carry := start.groupReports }).effects = X.effects ++ W.effects := by
      have hh := handMembers_prependFx X.effects ti start ps V hsp'
      have hVeq : prependFx X.effects V = { X with carry := start.groupReports } := by simp [V, prependFx]
      rw [hVeq] at hh
      exact congrArg Stepping.effects hh
    have hX : handGroupPreflight Q T ps = X := by
      unfold handGroupPreflight
      exact if_pos hw
    change Good s e (handGroup Q ti e.agentStart).effects
    rw [show (handGroup Q ti e.agentStart).effects = P.effects ++ (M ++ W.effects) from by
      unfold Workflow.handGroup
      dsimp only
      rw [clearOwedHandOffWait_effects, hX, hfold, show X.effects = P.effects ++ M by simp only [X, M, mootOwed_eq],
        List.append_assoc]]
    refine good_append hP.good (paired_of_moots (st := P) hW.good.1) ?_ ?_
    · intro f hf hk
      rcases List.mem_append.mp hf with hf | hf
      · exact absurd ((mem_emitted_moot hf).1.symm.trans hk) (by decide)
      · exact (hW.good.2.1 f hf hk).mono fun g hg => List.mem_append_right _ (List.mem_append_right _ hg)
    · intro f hf hk
      rcases List.mem_append.mp hf with hf | hf
      · change f ∈ emitted (mootOf P.s.issue Core.EntrySuperseded) P.s.lastEffect (P.s.owed.filter mask) at hf
        obtain ⟨o, ho, hfo⟩ := mem_emitted hf
        obtain ⟨how, hom⟩ := List.mem_filter.mp ho
        obtain ⟨hot, hop, hor, hmissing⟩ := handGroup_owe_reenters P T ps hom
        refine Or.inl ⟨o, Or.inl (hPo o how), ?_, ?_⟩
        · rw [hfo]
          have hi : P.s.issue = s.issue := hP.issue
          simp only [mootOf, hi]
        · rw [hfo]
          refine Or.inl ⟨rfl, ?_⟩
          have hE : MergeEntered s e o.task o.place := by rw [hot]; exact hent o.place hop
          by_cases ha : (stepAt T o.place).1.phase = Accepting
          · refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_)))))
            rw [hot]
            exact linked_acceptanceMemberEntry hlinked (hgrp _ hop) ha (hent _ hop)
          · have hva : (stepAt (V.s.tasks.getD ti default) o.place).1.phase ≠ Accepting := by rw [hVt]; exact ha
            have hskip : memberStarted V.s (V.s.tasks.getD ti default) o.place = false := by
              rw [hVt]
              exact hmissing
            obtain ⟨g, hgf, hworker⟩ := handMembers_workerAnswer ti start ps V o.place hsp' hop hva hskip
            rw [hVt] at hworker
            obtain ⟨hgk, hgt, hgp, hgr⟩ := hworker
            refine Or.inl ⟨g, List.mem_append_right _ (List.mem_append_right _ hgf), Or.inl
              ⟨hgk, hgt.trans hot.symm, hgp, hgr.trans hor, hE, ?_⟩⟩
            rw [hot, ← hor]
            exact C5Frames.role_named hlinked _
      · exact (hW.good.2.2 f hf hk).mono fun g hg => List.mem_append_right _ (List.mem_append_right _ hg)
  · have hr : repairsHeld T ps ≠ true := fun h => hw ((Bool.and_eq_true _ _).mp h).1
    have hX : handGroupPreflight Q T ps = R := by
      unfold handGroupPreflight
      simp only [hr, hw, Bool.false_eq_true, ↓reduceIte] <;> rfl
    let start := if e.agentStart.report == default && e.agentStart.groupReports.isEmpty then
      { e.agentStart with report := completedWork R.s T } else e.agentStart
    let V : Stepping := { R with carry := start.groupReports }
    have ht : V.s.tasks = s.tasks := hRF.1
    have hV : Ok s e s.applied V := ok_update hR hR.lines
    have hW : Ok s e s.applied (handMembers ti start ps V) := Ok.handMembers ps V hV
      (by rw [ht]; exact hpos) (by rw [ht]; exact hgrp) (by rw [ht]; exact hent)
    change Good s e (handGroup Q ti e.agentStart).effects
    unfold Workflow.handGroup
    dsimp only
    rw [clearOwedHandOffWait_effects, hX]
    exact hW.good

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
  obtain ⟨⟨⟨⟨⟨⟨hok2, hat⟩, hrun⟩, hrole⟩, hph⟩, hcl⟩, hjoin⟩ := hg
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
  rename_i hNone
  split
  · -- The task stands at a group: its start is handed to each member the group has not started (`handGroup`),
    -- each member a place of the group the event enters from the task's place (`C5Frames.GroupEntry`).
    rename_i hgr
    have hgr' : grouped (s.tasks.getD ti default) = true := by simpa using hgr
    have hAE : C5Frames.AwaitEntry s e.agentStart (s.tasks.getD ti default).id (s.tasks.getD ti default).«at» :=
      ⟨hid, hat, _, hmem, rfl, rfl, hrun,
        by rw [hat, hst]; simpa using hok2, by rw [hat, hst]; exact hrole, by rw [hat, hst]; exact hph,
        by rw [hat]; exact hcl⟩
    apply good_awaitGroup (at_ := t) (ti := ti)
    refine ⟨he, hmem, hAE, by simpa only [beq_iff_eq] using hjoin, hgr', ?_⟩
    intro w hw hwgen hwt hwp hwe hi
    refine forIn_none_excludes (v := (s, [])) hNone hw ?_ ?_
    · intro w since
      dsimp only [Id.run, pure, bind]
      repeat' split
      all_goals first | exact Or.inl ⟨_, rfl⟩ | exact Or.inr ⟨_, rfl⟩
    · intro since
      simp only [hwgen, hwt, hwp, beq_self_eq_true, bne_self_eq_false, hi, bne_iff_ne.mpr hwe,
        Bool.true_and, Bool.and_true, Bool.false_or, Bool.or_false, Bool.false_eq_true, ↓reduceIte,
        Id.run, pure, bind] <;> exact ⟨since, rfl⟩
  split
  · -- The agent is free: the start is owed at once, or nothing where the core owes it already.
    split
    · exact good_nil
    · refine (Ok.clearOwedHandOffWait (Ok.enterReady
        (Pending.of_ok (ok_update (ok_initAt t hpr) (C5Frames.lines_refl s)))
        (C5Frames.linked_getD (C5Frames.lines_refl s) ti) ?_ ?_)).good
      · rw [hat, hst]
      · intro _
        exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, hid, hat, _, hmem, rfl, rfl, hrun,
          by rw [hat, hst]; simpa using hok2, by rw [hat, hst]; exact hrole, by rw [hat, hst]; exact hph,
          by rw [hat]; exact hcl⟩))))
  · refine (ok_moot_waitAgent (ok_initAt t hpr) (C5Frames.linked_getD (C5Frames.lines_refl s) ti)
      (fun o hmo => by simp only [Bool.and_eq_true, beq_iff_eq] at hmo; exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩)
      ?_ ?_ (keeps_forgetRunningAgent _ _)).good
    · intro _
      exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, hid, hat, _, hmem, rfl, rfl, hrun,
        by rw [hat, hst]; simpa using hok2, by rw [hat, hst]; exact hrole, by rw [hat, hst]; exact hph,
        by rw [hat]; exact hcl⟩))))
    · have h := C5Frames.role_named (C5Frames.linked_getD (C5Frames.lines_refl s) ti) (s.tasks.getD ti default).«at»
      simp only [hat, hst] at h
      rw [hat]
      exact h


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
      refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, Or.inr (Or.inl ?_)⟩))))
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
    let U := { b.s.tasks.getD ti default with state := TaskRunning, wait := "", retroHeldMovedBack := false }
    have hids2 : (putTask b.s.tasks ti U).map (·.id) = b.s.tasks.map (·.id) := C5Frames.map_id_set rfl
    have hlt' : ti < (putTask b.s.tasks ti U).length := by
      unfold putTask
      rw [List.length_set]
      exact hlt
    have hget : (putTask b.s.tasks ti U).getD ti default = U := C5Frames.getD_set_self hlt
    have hidx : C5Frames.DistinctTasks s →
        taskIndex (putTask b.s.tasks ti U)
          (b.s.tasks.getD ti default).id = (ti, true) := fun hd => by
      have h1 := C5Frames.taskIndex_nodup (by rw [hids2, hbi hd]; exact hd) hlt'
      rw [hget] at h1
      exact h1
    refine ⟨Ok.enter (ok_update hb (C5Frames.lines_putTask hb.lines (C5Frames.linked_of_fields hlink rfl rfl)))
      (C5Frames.linked_of_fields hlink rfl rfl) (fun _ => Or.inr (Or.inr he))
      (fun hd => Or.inl (hentry hd)) (fun hd => ⟨ti, hidx hd, hget⟩),
      fun hd => ?_⟩
    have hf : (taskIndex (putTask b.s.tasks ti U)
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

/-- The end of the waits for a verifying, where no task verifies: each writes one task's wait, and no obligation opens,
closes or is withdrawn. -/
theorem Ok.releaseVerifying {st : Stepping} (h : Ok s e A st) : Ok s e A (releaseVerifying st) := by
  unfold Workflow.releaseVerifying
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  refine forIn_range_inv (Ok s e A) h fun ti b hb => ?_
  dsimp only [Id.run, pure, bind]
  split
  · exact hb
  · exact ok_update hb (C5Frames.lines_putTask hb.lines
      (C5Frames.linked_of_fields (C5Frames.linked_getD hb.lines ti) rfl rfl))

/-- The stepping a `Settle` hands its attestation pass (`releaseVerifying` of the input, LEGION's ruling (a)) meets
that pass's contract: each task it moves on ran and waited for its attestation, or for a verifying the release ended,
in the input. -/
theorem settleOK_released {t : Core.Time} (he : e.kind = EventSettle) :
    SettleOK s e (releaseVerifying { s, effects := [], «at» := t }) := by
  intro hd
  rw [releaseVerifying_eq]
  split
  · exact ⟨hd, fun ha hl T hT hs hw =>
      Or.inl (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, Or.inl ⟨ha, hl, T, hT, rfl, hs, Or.inl hw, rfl⟩⟩)))))⟩
  · refine ⟨?_, fun ha hl T hT hs hw => ?_⟩
    · show ((s.tasks.map releasedTask).map (·.id)).Nodup
      have hm : (s.tasks.map releasedTask).map (·.id) = s.tasks.map (·.id) := by
        rw [List.map_map]
        congr 1
        funext x
        obtain ⟨w, hw⟩ := releasedTask_eq x
        show (releasedTask x).id = x.id
        rw [hw]
      rw [hm]
      exact hd
    · obtain ⟨T0, hT0, rfl⟩ := List.mem_map.mp hT
      obtain ⟨w, hw0⟩ := releasedTask_eq T0
      have hs0 : T0.state = TaskRunning := by rw [hw0] at hs; exact hs
      refine Or.inl (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he,
        Or.inl ⟨ha, hl, T0, hT0, by rw [hw0], hs0, ?_, by rw [hw0]⟩⟩)))))
      by_cases hv : (T0.wait != WaitVerifying) = true
      · have hr : releasedTask T0 = T0 := by simp only [releasedTask, hv, ↓reduceIte]
        rw [hr] at hw
        exact Or.inl hw
      · right
        simpa using hv

/-- A `Settle`'s effects: the waits for a verifying end where no task verifies, the attestations settle, each of whose
rounds moves the sign-offs' tasks on, the runs over end, the held tasks are released, the joins made again, and the
tasks whose own head's read lacks an input return (`doc.go`, "A Settle at time t"). -/
theorem good_settle {t : Core.Time} (he : e.kind = EventSettle) : Good s e (settle s t).2 := by
  have h0 : Ok s e s.applied { s, effects := [], «at» := t } := ok_initAt t (by rw [he]; decide)
  have hR := Ok.releaseVerifying h0
  have hset : SettleOK s e (releaseVerifying { s, effects := [], «at» := t }) := settleOK_released he
  have h1 := Ok.settleAttestations hR hset (Or.inr (Or.inl he))
    (fun hs => ((by decide : EventSettle ≠ EventSignOff) (he.symm.trans hs)).elim)
  have h2 := Ok.endOverRuns (starting := none) h1.1 (Or.inl he)
  have h3 := Ok.releaseHeldRetro h2 he fun hd => by
    rw [endOverRuns_tasks]
    exact ((h1.2 hd).1).trans (releaseVerifying_ids _)
  exact (Ok.returnLacking (Ok.joinCarried h3) he).good

private theorem signOffTaskOf_result (s : State) (task : String) :
    match signOffTaskOf s task with
    | .error refusal => refusal.1 ≠ ""
    | .ok i => i < s.tasks.length ∧ acceptingTask s (s.tasks.getD i default) = true := by
  unfold signOffTaskOf
  by_cases hn : (task != "") = true
  · rw [if_pos hn]
    by_cases hOne : (s.tasks.length == 1 && (s.tasks.getD 0 default).id == "") = true
    · rw [if_pos hOne]
      exact (by decide : ("TASK_NOT_AT_PHASE" : String) ≠ "")
    rw [if_neg hOne]
    cases hf : (taskIndex s.tasks task).2
    · simp only [hf, Bool.not_false, ↓reduceIte]
      exact (by decide : ("TASK_NOT_AT_PHASE" : String) ≠ "")
    · simp only [hf, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      cases ha : acceptingTask s (s.tasks.getD (taskIndex s.tasks task).1 default)
      · simp only [ha, Bool.not_false, ↓reduceIte]
        exact (by decide : ("TASK_NOT_AT_PHASE" : String) ≠ "")
      · simp only [ha, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
        exact ⟨(C5Frames.taskIndex_found hf).1, trivial⟩
  · rw [if_neg hn]
    rcases ha : acceptingTasks s with _ | ⟨i, _ | ⟨j, rest⟩⟩
    · exact (by decide : ("SIGNOFF_OUTSIDE_ACCEPTING" : String) ≠ "")
    · have hm : i ∈ acceptingTasks s := by rw [ha]; exact List.mem_cons_self
      have h := List.mem_filter.mp (show i ∈ (List.range s.tasks.length).filter
        (fun k => acceptingTask s (s.tasks.getD k default)) from hm)
      exact ⟨List.mem_range.mp h.1, h.2⟩
    · exact (by decide : ("TASK_REQUIRED" : String) ≠ "")

private theorem signOffJudged_admits {task : String} (hc : (signOffJudged s task).1 = "") :
    ∃ i, signOffJudged s task = ("", "", i) ∧ i < s.tasks.length ∧
      acceptingTask s (s.tasks.getD i default) = true := by
  unfold signOffJudged at hc ⊢
  by_cases hChild : (issueStanding s == AwaitingChildren) = true
  · rw [if_pos hChild] at hc
    exact ((by decide : waitingOnChildren ≠ "") hc).elim
  rw [if_neg hChild] at hc ⊢
  have hResult := signOffTaskOf_result s task
  cases ht : signOffTaskOf s task with
  | error pair =>
    obtain ⟨code, words⟩ := pair
    rw [ht] at hResult hc
    exact (hResult hc).elim
  | ok i =>
    simp only [ht] at hResult hc
    dsimp only at hc ⊢
    by_cases hJoin : ((s.tasks.getD i default).wait == WaitJoin) = true
    · rw [if_pos hJoin] at hc
      exact ((by decide : ("SIGNOFF_JOIN_WAITING" : String) ≠ "") hc).elim
    rw [if_neg hJoin] at hc ⊢
    by_cases hh : (acceptanceHoldOf s).2.2 = true
    · rw [if_pos hh] at hc
      have hcode : (acceptanceHoldOf s).1 ≠ "" := by
        unfold acceptanceHoldOf at hh ⊢
        by_cases hb : (!s.beneath.isEmpty) = true
        · rw [if_pos hb]
          exact (by decide : signOffChildInWorkflow ≠ "")
        rw [if_neg hb] at hh ⊢
        by_cases hr : (!s.resting.isEmpty) = true
        · rw [if_pos hr]
          exact (by decide : signOffRestingRoot ≠ "")
        rw [if_neg hr] at hh ⊢
        by_cases ho : (!s.openChildren.isEmpty) = true
        · rw [if_pos ho]
          exact (by decide : signOffChildOpen ≠ "")
        rw [if_neg ho] at hh
        contradiction
      exact (hcode hc).elim
    · rw [if_neg hh]
      exact ⟨i, rfl, hResult⟩

private theorem good_signOff_afterRow {i : Nat} (he : e.kind = EventSignOff)
    (hj : signOffJudged s e.signOffTask = ("", "", i)) (hi : i < s.tasks.length) :
    Good s e (settleAttestations
      { s := { s with rows := putRow s.rows (signedOffRow s (s.tasks.getD i default) e.«at») },
        effects := [], «at» := e.«at» }).effects := by
  let x : Stepping :=
    { s := { s with rows := putRow s.rows (signedOffRow s (s.tasks.getD i default) e.«at») },
      effects := [], «at» := e.«at» }
  have h0 : Ok s e s.applied { s, effects := [], «at» := e.«at» } := ok_initAt _ (by rw [he]; decide)
  have h : Ok s e s.applied x := ok_update h0 (C5Frames.lines_refl s)
  have hset : SettleOK s e x := fun hd =>
    ⟨hd, fun ha hl T hT hs hw =>
      Or.inl (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
        ⟨he, Or.inl ⟨ha, hl, T, hT, rfl, hs, Or.inl hw, rfl⟩⟩))))))⟩
  exact (Ok.settleAttestations h hset (Or.inr (Or.inr he))
    (fun _ => ⟨⟨i, s.tasks[i], List.getElem?_eq_getElem hi, hj⟩, fun _ hr => hr⟩)).1.good

private theorem signOff_waiting_input (he : e.kind = EventSignOff) {t : Task} (hm : t ∈ s.tasks)
    (hr : t.state = TaskRunning) (hw : t.wait = WaitAttestation) (ha : s.attests = true)
    (hl : s.lingers = false) : EntersBy s e t.id (t.«at» + 1) :=
  Or.inl (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
    ⟨he, Or.inl ⟨ha, hl, t, hm, rfl, hr, Or.inl hw, rfl⟩⟩))))))

private theorem signOff_step_eq (he : e.kind = EventSignOff) : Workflow.step s e = signOff s e.«at» e.signOffTask := by
  simp only [Workflow.step, he, show (EventSignOff == EventReport) = false by decide,
    show (EventSignOff == EventDelivered) = false by decide, show (EventSignOff == EventPullRequest) = false by decide,
    show (EventSignOff == EventAgentAvailable) = false by decide,
    show (EventSignOff == EventAwaitAgent) = false by decide, show (EventSignOff == EventSettle) = false by decide,
    show (EventSignOff == EventSettleStart) = false by decide, show (EventSignOff == EventWorkPoint) = false by decide,
    Bool.false_and, Bool.false_eq_true, beq_self_eq_true, ↓reduceIte]

private theorem signOff_grouped_effects {i : Nat} (hj : signOffJudged s e.signOffTask = ("", "", i))
    (hg : grouped (s.tasks.getD i default) = true) :
    (signOff s e.«at» e.signOffTask).2 = (settleAttestations
      (settleGroup (C5Frames.signOffGroupPrefix s e i (s.tasks.getD i default)) i s.agentWaiters)).effects := by
  unfold Workflow.signOff
  rw [hj]
  simp only [bne_self_eq_false, Bool.false_eq_true, hg, ↓reduceIte,
    afterMemberReport_eq, Option.getD_some, afterTake, memberTaskAfter, C5Frames.signOffGroupPrefix,
    Bool.and_false, Bool.false_and] <;> rfl

private theorem good_signOff_afterMember {i : Nat} (he : e.kind = EventSignOff)
    (hj : signOffJudged s e.signOffTask = ("", "", i)) (hi : i < s.tasks.length)
    (ha : acceptingTask s (s.tasks.getD i default) = true) (hg : grouped (s.tasks.getD i default) = true) :
    Good s e (settleAttestations
      (settleGroup (C5Frames.signOffGroupPrefix s e i (s.tasks.getD i default)) i s.agentWaiters)).effects := by
  let T := s.tasks.getD i default
  let u := { T with groupTaken := put T.groupTaken (joinedAcceptance T) compare }
  let z := C5Frames.signOffGroupPrefix s e i T
  let G := settleGroup z i s.agentWaiters
  have ht : z.s.tasks = putTask s.tasks i u := by
    unfold z C5Frames.signOffGroupPrefix
    simp only [forgetMember_tasks] <;> rfl
  have hu : z.s.tasks.getD i default = u := by rw [ht, putTask, C5Frames.getD_set_self hi]
  have hids : z.s.tasks.map (·.id) = s.tasks.map (·.id) := by
    rw [ht, putTask]
    exact C5Frames.map_id_set (show T.id = u.id from rfl)
  have hN : C5Frames.DistinctTasks s → (z.s.tasks.map (·.id)).Nodup := fun hd => hids.symm ▸ hd
  have hw : ∀ U ∈ z.s.tasks, U.state = TaskRunning → U.wait = WaitAttestation →
      ∃ t ∈ s.tasks, t.id = U.id ∧ t.«at» = U.«at» ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation := by
    intro U hU hr hw
    have hp : C5Reach.Places z.s.tasks = C5Reach.Places s.tasks := by
      rw [ht]
      exact C5Reach.places_set ⟨rfl, rfl, rfl, rfl, rfl⟩
    have hm : (U.id, U.«at», U.line, U.state, U.wait) ∈ C5Reach.Places s.tasks := by
      rw [← hp]
      exact List.mem_map.mpr ⟨U, hU, rfl⟩
    obtain ⟨t, hmem, ht⟩ := List.mem_map.mp hm
    exact ⟨t, hmem, congrArg Prod.fst ht, congrArg (fun p => p.2.1) ht,
      (congrArg (fun p => p.2.2.2.1) ht).trans hr, (congrArg (fun p => p.2.2.2.2) ht).trans hw⟩
  have h0 : Ok s e s.applied { s, effects := [], «at» := e.«at» } := ok_initAt _ (by rw [he]; decide)
  have hz : Ok s e s.applied z := by
    let place := joinedAcceptance T
    let head := groupHead s T
    let old := rowAt s.rows T.id place (stepAt T place).1.role
    let row := if old.completed == 0 || old.commit != head then { old with completed := e.«at», commit := head } else old
    have hWrite (rows : List Row) : Ok s e s.applied
        { s := { s with tasks := putTask s.tasks i u, rows }, effects := [], «at» := e.«at» } :=
      ok_update h0 (C5Frames.lines_putTask h0.lines
        (C5Frames.linked_of_fields (C5Frames.linked_getD h0.lines i) rfl rfl))
    exact Ok.forgetMember (task := T.id) (place := place) (hWrite (putRow s.rows row))
  have hget : s.tasks[i]? = some T := by
    simp only [T, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  have hAdmit : ∃ (j : Nat) (t : Task), s.tasks[j]? = some t ∧
      signOffJudged s e.signOffTask = ("", "", j) := ⟨i, T, hget, hj⟩
  have hstep : (Workflow.step s e).2 = (settleAttestations G).effects :=
    (congrArg Prod.snd (signOff_step_eq he)).trans (signOff_grouped_effects hj hg)
  have hgo : Ok s e s.applied G ∧ SettleOK s e G := by
    by_cases hactive : T.state = TaskRunning ∧ T.wait = "" ∧ s.lingers = false
    · have hnon : joinedAcceptance T ≠ 0 := by
        simp only [acceptingTask, hg, ↓reduceIte, bne_iff_ne] at ha
        exact ha
      have hga : GroupAt s e z i T := by
        have hlt : i < z.s.tasks.length := by simpa only [ht, putTask, List.length_set] using hi
        have hidx (hd : C5Frames.DistinctTasks s) :
            taskIndex z.s.tasks T.id = (i, true) :=
          (C5Frames.taskIndex_ids hids T.id).trans (C5Frames.taskIndex_nodup hd hi)
        exact ⟨getD_mem_of_lt hi, hlt, by rw [hu], by rw [hu], by rw [hu], by rw [hu], by rw [hu], hg,
          Or.inr ⟨⟨he, hget, hj, hg, hnon, hactive.1, hactive.2.1, hactive.2.2⟩, rfl⟩,
          Or.inl (by rw [hu]), hidx⟩
      obtain ⟨tail, heffects⟩ := settleAttestations_appendsEffects G
      have href : ReferenceOwes s e G.effects := by
        have hEffects := hstep.trans heffects
        intro o ho
        have hO : OwedBy (G.effects ++ tail) o := by
          obtain ⟨f, hf, rest⟩ := ho
          exact ⟨f, List.mem_append_left _ hf, rest⟩
        exact hEffects.symm ▸ hO
      exact ⟨Ok.settleGroup hz hga href, settleGroup_settleOK hz hga (fun _ => signOff_waiting_input he) hw href hN⟩
    · have hdisabled : (u.state != TaskRunning || u.wait != "" || !grouped u || z.s.lingers) = true := by
        have hzL := hz.settings.2
        cases hs : (u.state != TaskRunning || u.wait != "" || !grouped u || z.s.lingers)
        · simp only [Bool.or_eq_false_iff, bne_eq_false_iff_eq] at hs
          exact (hactive ⟨hs.1.1.1, hs.1.1.2, hzL.symm.trans hs.2⟩).elim
        · rfl
      have hg0 : G = z := by
        unfold G Workflow.settleGroup
        simp only [hu, hdisabled, ↓reduceIte, Id.run_pure]
      rw [hg0]
      exact ⟨hz, fun hd => ⟨hN hd, fun hA hL U hU hR hW => by
        obtain ⟨t, hm, hid, hat, hr, hw'⟩ := hw U hU hR hW
        rw [← hid, ← hat]
        exact signOff_waiting_input he hm hr hw' (hz.settings.1.symm.trans hA) (hz.settings.2.symm.trans hL)⟩⟩
  exact (Ok.settleAttestations hgo.1 hgo.2 (Or.inr (Or.inr he))
    (fun _ => ⟨hAdmit, fun r hr => by
      rw [← signOffGroupPrefix_runs s e i T]
      exact (settleGroup_openRuns z i s.agentWaiters).subset hr⟩)).1.good

/-- A sign-off keeps the exact event task and clock: the serial row or the owner's member is recorded before settling. -/
theorem good_signOff (he : e.kind = EventSignOff) : Good s e (signOff s e.«at» e.signOffTask).2 := by
  have h0 : Ok s e s.applied { s, effects := [], «at» := e.«at» } := ok_initAt _ (by rw [he]; decide)
  by_cases hc : (signOffJudged s e.signOffTask).1 = ""
  · obtain ⟨i, hj, hi, ha⟩ := signOffJudged_admits hc
    cases hg : grouped (s.tasks.getD i default)
    · rw [Workflow.signOff, hj]
      simp only [bne_self_eq_false, hg, Bool.false_eq_true, ↓reduceIte]
      exact good_signOff_afterRow he hj hi
    · rw [signOff_grouped_effects hj hg]
      exact good_signOff_afterMember he hj hi ha hg
  · rw [Workflow.signOff, if_pos (bne_iff_ne.mpr hc)]
    exact good_refuse h0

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

private theorem endOverRuns_pass_where (st : Stepping) (p : Option StartPlace) (scope : OpenRun → Bool) :
    RunEndSoFar p st (endOverRuns st p scope) := by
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

/-- C5 at a run's end, on the pass (`doc.go`, "A Settle at time t", its second pass, and "A SettleStart at time
t"): the run-end pass appends only step moots by run end and `stopped` `end_step`s, owes nothing new, and after it no
owed task is owed for a run it ended (its task, role and an entry above 0), but for the run a start runs again at its
own entry, whose owed task the new run carries (`Rerun`). By the input rule, that task, role and entry name the run
alone (`C5Frames.RunEntryNamesRun`). -/
theorem endOverRuns_pass (st : Stepping) (p : Option StartPlace) : RunEndSoFar p st (endOverRuns st p) :=
  endOverRuns_pass_where st p _

/-! ## The S6 requests: the move back, the retry and the lost worker -/

/-- The task at `ti` of `st` moves back, by the event, to `target`: an entry of the event at the first index of its
id. -/
def MovesBack (s : State) (e : Event) (st : Stepping) (ti : Nat) (target : Int64) : Prop :=
  C5Frames.DistinctTasks s → taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id target

private theorem entryRetirement_indexed {st : Stepping} {original dest : Task} {ti : Nat} {mb : Bool}
    {c : Handoff} {reason : String} {n : Notice} (hd : C5Frames.DistinctTasks s) (hm : original ∈ s.tasks)
    (hid : original.id = dest.id) (hi : taskIndex st.s.tasks dest.id = (ti, true))
    (hget : st.s.tasks.getD ti default = dest) (hruns : st.s.openRuns.Sublist s.openRuns)
    (hret : ∀ r : OpenRun, JoinedEntryRetires s original dest.«at» (runEnd r) → RunEndEvent s e (runEnd r)) :
    EntryRetirement s e A st dest mb c reason n := by
  dsimp only [EntryRetirement]
  intro hp hB hg _ r hr hgen htask hlo hhi
  let F := clearSignOff (forgetRunningAgent st dest.id) dest
  have ht : F.s.tasks = st.s.tasks := by rw [clearSignOff_tasks, forgetRunningAgent_tasks]
  obtain ⟨hid', hat⟩ := holdsStart_reload (st := F) (t := dest) (by rw [ht]; exact hi)
    (by rw [ht]; exact hget) hp
  let B := (holdsStart F dest mb c reason n).2
  let j := (taskIndex B.s.tasks dest.id).1
  have hl := C5Frames.linked_getD hB.lines j
  rcases hl with ⟨hline, -⟩ | ⟨o, ho, heq, hline, -, -⟩
  · rw [grouped_no_joins (B.s.tasks.getD j default) (by rw [hline]; simp)] at hg
    contradiction
  have ho' := C5Frames.eq_of_ids_nodup hd ho hm (heq.trans (hid'.trans hid.symm))
  subst o
  apply hret
  rw [← hat]
  exact joinedEntryRetires_runEnd heq hline hg htask hlo hhi
    (hruns.subset ((entryPrefix_openRuns st dest mb c reason n).subset hr)) (hgen.trans hB.generation)

private abbrev BackwardRetirement (s : State) (e : Event) (A : List Applied) (st : Stepping)
    (ti : Nat) (target : Int64) (reason : String) (n : Notice) : Prop :=
  let V := { st.s.tasks.getD ti default with
    wait := "", «at» := target, pass := (st.s.tasks.getD ti default).pass + 1 }
  ∀ q : Stepping, q.s.tasks = putTask st.s.tasks ti V → q.s.openRuns = st.s.openRuns →
    EntryRetirement s e A q V true default reason n

theorem Ok.moveBack {st : Stepping} {ti : Nat} {target : Int64} {reason : String} {n : Notice} {w : StepRecord}
    (h : Ok s e A st) (hmb : MovesBack s e st ti target)
    (hret : BackwardRetirement s e A st ti target reason n) : Ok s e A (moveBack st ti target reason n w) := by
  ok_unfold [Workflow.moveBack]
  repeat' (first | with_reducible apply Ok.enterRetiring | ok_step2)
  all_goals first
    | exact h.lines
    | exact C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl
    | exact hret _ rfl rfl
    | exact Or.inl (hmb (by assumption)).2
    | (unfold StandsIn
       intro hd
       exact ⟨ti, stands_put' (hmb hd).1 rfl⟩)

private theorem good_backward_of {t : Core.Time} {request : Backward} (hpr : e.kind ≠ EventPullRequest)
    (hent : ∀ {ti target}, backwardJudge s request = .applied ti target →
      ∀ X : Stepping, X.s.tasks = s.tasks → MovesBack s e X ti target)
    (hret : ∀ {ti target}, backwardJudge s request = .applied ti target →
      ∀ (X : Stepping), X.s.tasks = s.tasks → X.s.openRuns = s.openRuns →
        ∀ n, BackwardRetirement s e s.applied X ti target request.reason n) :
    Good s e (backward s t request).2 := by
  have h0 : Ok s e s.applied { s, effects := [], «at» := t } := ok_initAt t hpr
  unfold backward
  split
  · exact good_refuse h0
  · rename_i ti target hj
    have hE := hent hj
    have hmv : Ok s e s.applied { ({ s, effects := [], «at» := t } : Stepping) with s.movedAt := t } :=
      ⟨h0.issue, h0.owner, h0.applied, h0.good, h0.owed, h0.lines, h0.pull, h0.waiters, h0.generation, h0.settings⟩
    have hR := hret hj
    unfold applyBackward
    dsimp only
    refine (ok_ite (A := s.applied) (Ok.moveBack ?_ ?_ ?_) (ok_emit' (Ok.moveBack ?_ ?_ ?_) rfl)).good
    all_goals first
      | (split
         · exact ok_emit' hmv rfl
         · exact hmv)
      | (split
         · exact hE _ rfl
         · exact hE _ rfl)
      | (split
         · exact hR _ rfl rfl _
         · exact hR _ rfl rfl _)

/-- A move back's effects: its refusal, carry, entry at the judged earlier place, run end, and post. -/
theorem good_backward {t : Core.Time} (he : e.kind = EventBackward) (hd : C5Frames.DistinctTasks s) :
    Good s e (backward s t e.backward).2 := by
  refine good_backward_of (by rw [he]; decide) ?_ ?_
  · intro ti target hj X hX hd'
    have hm := S6Judge.backwardJudge_applied hj
    rw [hX]
    exact ⟨C5Frames.taskIndex_nodup hd' hm.index,
      Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
        ⟨he, _, getD_mem_of_lt hm.index, rfl, hm.pos, hm.earlier⟩))))))⟩
  · intro ti target hj X hX hRuns n
    have hm := S6Judge.backwardJudge_applied hj
    let T := s.tasks.getD ti default
    have ht : T ∈ s.tasks := getD_mem_of_lt hm.index
    have hget : s.tasks[ti]? = some T := by
      simp only [T, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hm.index, Option.getD_some]
    have hidx : taskIndex X.s.tasks (X.s.tasks.getD ti default).id = (ti, true) := by
      rw [hX]
      exact C5Frames.taskIndex_nodup hd hm.index
    dsimp only [BackwardRetirement]
    intro q hqt hqr
    let V := { X.s.tasks.getD ti default with
      wait := "", «at» := target, pass := (X.s.tasks.getD ti default).pass + 1 }
    obtain ⟨hi, hq⟩ := stands_put' hidx (x := V) rfl
    refine entryRetirement_indexed hd ht (by rw [hX]) (by rw [hqt]; exact hi)
      (by rw [hqt]; exact hq) (by rw [hqr, hRuns]; exact List.Sublist.refl _) ?_
    intro r hr
    exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, ti, T, target, hget, hj, hr⟩)))))

private theorem retryJudge_enter_at {t t' : Core.Time} {request : Retry} {i : Nat} {fresh : Bool} {reason : String}
    (h : retryJudge s t request = .enter i fresh reason) :
    retryJudge s t' request = .enter i fresh reason := by
  unfold retryJudge at h ⊢
  dsimp only at h ⊢
  repeat' first
    | exact h
    | contradiction
    | (split at h <;> rename_i hc <;> try simp only [hc, ↓reduceIte])

private theorem good_retry_of {t : Core.Time} {request : Retry} (hpr : e.kind ≠ EventPullRequest)
    (hwait : ∀ {ti start since}, retryJudge s t request = .rehold ti start since →
      MergeEntered s e (s.tasks.getD ti default).id (s.tasks.getD ti default).«at»)
    (henter : ∀ {ti fresh reason}, retryJudge s t request = .enter ti fresh reason →
      C5Frames.DistinctTasks s → EntersBy s e (s.tasks.getD ti default).id (s.tasks.getD ti default).«at»)
    (hret : ∀ {ti fresh reason}, retryJudge s t request = .enter ti fresh reason →
      EntryRetirement s e s.applied { s, effects := [], «at» := t } (s.tasks.getD ti default)
        false default reason default) :
    Good s e (retry s t request).2 := by
  have h0 : Ok s e s.applied { s, effects := [], «at» := t } := ok_initAt t hpr
  unfold retry
  generalize hj : retryJudge s t request = j
  cases j with
  | refused status code words => exact good_refuse h0
  | nothing => exact good_nil
  | rehold ti start since =>
    have hr := S6Judge.retryJudge_rehold hj
    unfold restartOut
    dsimp only
    refine (ok_moot_waitAgent h0 (C5Frames.linked_getD (C5Frames.lines_refl s) ti)
      (fun o hmo => by simp only [Bool.and_eq_true, beq_iff_eq] at hmo; exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩)
      (hwait hj) ?_ (keeps_forgetRunningAgent _ _)).good
    · exact C5Frames.role_named (C5Frames.linked_getD (C5Frames.lines_refl s) ti) _
  | reowe o lost =>
    rw [S6Judge.restartOut_reowe_eq]
    exact (ok_owe (ok_keepLost h0) (Or.inr rfl) (S6Judge.retryJudge_owes (Or.inl hj)).2.1).good
  | resend o => exact (ok_resend h0 rfl).good
  | enter ti fresh reason =>
    have hr := S6Judge.retryJudge_enter hj
    rw [S6Judge.restartOut_enter_eq]
    refine (Ok.enterRetiring h0 (C5Frames.linked_getD (C5Frames.lines_refl s) ti) (hret hj) (henter hj) ?_).good
    intro hd
    exact ⟨ti, C5Frames.taskIndex_nodup hd hr.index, rfl⟩
  | stopped o lost limit =>
    rw [S6Judge.restartOut_stopped_eq]
    exact (ok_emit' (ok_keepLost h0) rfl).good
  | awaitChildren ti reason =>
    rw [S6Judge.restartOut_awaitChildren_eq]
    exact (Ok.awaitChildren (h0.forgetRunningAgent (task := (s.tasks.getD ti default).id))
      (C5Frames.linked_getD (C5Frames.lines_refl s) ti)).good

/-- A retry keeps the exact selected task and retires only runs that its entry actually supersedes. -/
theorem good_retry {t : Core.Time} (he : e.kind = EventRetry) (hd : C5Frames.DistinctTasks s) :
    Good s e (retry s t e.retry).2 := by
  refine good_retry_of (by rw [he]; decide) ?_ ?_ ?_
  · intro ti start since hj _
    have hr := S6Judge.retryJudge_rehold hj
    exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
      ⟨he, _, getD_mem_of_lt hr.index, rfl, rfl, hr.running, Or.inl hr.waits⟩)))))))
  · intro ti fresh reason hj hd'
    have hr := S6Judge.retryJudge_enter hj
    exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
      ⟨he, _, getD_mem_of_lt hr.index, rfl, rfl, hr.running, Or.inr (hr.wait hd')⟩)))))))
  · intro ti fresh reason hj
    have hr := S6Judge.retryJudge_enter hj
    let T := s.tasks.getD ti default
    have hget : s.tasks[ti]? = some T := by
      simp only [T, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hr.index, Option.getD_some]
    refine entryRetirement_indexed hd (getD_mem_of_lt hr.index) rfl (C5Frames.taskIndex_nodup hd hr.index)
      rfl (List.Sublist.refl _) ?_
    intro r hR
    exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
      (Or.inl ⟨he, ti, T, fresh, reason, hget, retryJudge_enter_at hj, hR⟩))))))

/-- A lost worker's effects: nothing, the step's current entry owed with its open, or, at its bound, the notice that
its restarts stopped. -/
theorem good_workerLost {t : Core.Time} (he : e.kind = EventWorkerLost) :
    Good s e (workerLost s t e.workerLost).2 := by
  have hpr : e.kind ≠ EventPullRequest := by rw [he]; decide
  have h0 : Ok s e s.applied { s, effects := [], «at» := t } := ok_initAt t hpr
  unfold workerLost
  rcases S6Judge.workerLostJudge_shape s t e.workerLost with hj | ⟨o, p, hj⟩ | ⟨o, p, l, hj⟩ <;> rw [hj]
  · exact good_nil
  · rw [S6Judge.restartOut_reowe_eq]
    exact (ok_owe (ok_keepLost h0) (Or.inr rfl) (S6Judge.workerLostJudge_reowe hj).2.1).good
  · rw [S6Judge.restartOut_stopped_eq]
    exact (ok_emit' (ok_keepLost h0) rfl).good

/-- The effects of every step of the copy: each `Open` right after its trigger, each `Close` at its
outcome, each `Moot` at its withdrawal. -/
theorem step_good (s : State) (e : Event)
    (hDistinct : (e.kind = EventRetry ∨ e.kind = EventBackward) → C5Frames.DistinctTasks s) :
    Good s e (step s e).2 := by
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
        refine good_pullRequestEvent (beq_iff_eq.mp h3) ?_
        have href : ReferenceOwes s e (Workflow.step s e).2 := fun _ h => h
        simpa only [Workflow.step, h1, h2, h3, Bool.false_eq_true, ↓reduceIte] using href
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
          exact Or.inr ⟨h6.1, h6.2, hpt.1, hpt.2⟩
        by_cases h10 : (e.kind == EventSignOff) = true
        · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
          exact good_signOff (beq_iff_eq.mp h10)
        by_cases h11 : (e.kind == EventBackward) = true
        · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, Bool.false_eq_true, ↓reduceIte]
          have hb := beq_iff_eq.mp h11
          exact good_backward hb (hDistinct (Or.inr hb))
        by_cases h12 : (e.kind == EventRetry) = true
        · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, Bool.false_eq_true, ↓reduceIte]
          have he := beq_iff_eq.mp h12
          exact good_retry he (hDistinct (Or.inl he))
        by_cases h13 : (e.kind == EventWorkerLost) = true
        · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, h13, Bool.false_eq_true, ↓reduceIte]
          exact good_workerLost (beq_iff_eq.mp h13)
        · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, h13, Bool.false_eq_true, ↓reduceIte]
          exact good_nil

private theorem settle_scope_no_close {f : Effect} {effs : List Effect} :
    ¬ CloseOK s (NewSettle e.«at») effs f := by
  rintro (⟨_, _, _, ⟨_, he, _⟩ | ⟨_, he, _⟩⟩ | ⟨_, _, _, _, h⟩)
  · exact (by decide : EventSettle ≠ EventDelivered) he
  · exact (by decide : EventSettle ≠ EventReport) he
  · rcases h with (⟨he, _⟩ | ⟨he, _⟩ | ⟨he | he, _⟩) | ⟨_, _, _, ha, _⟩
    · exact (by decide : EventSettle ≠ EventAgentAvailable) he
    · exact (by decide : EventSettle ≠ EventWorkPoint) he
    · exact (by decide : EventSettle ≠ EventReport) he
    · exact (by decide : EventSettle ≠ EventPullRequest) he
    · exact (by decide : EventSettle ≠ EventSignOff) ha.1

-- Pairing and withdrawal words do not read the exact retirement destination. In a raw duplicate-id state the
-- move's output is unchanged; the settle proof scope is used only to read those effects, never to certify the event.
private theorem step_effect_frame (s : State) (e : Event) :
    ∃ scope : Event, Good s scope (step s e).2 ∧
      (∀ f, CloseOK s scope (step s e).2 f → CloseOK s e (step s e).2 f) ∧
      (∀ o, LeaveCause s scope o → LeaveCause s e o) := by
  by_cases hd : (e.kind = EventRetry ∨ e.kind = EventBackward) → C5Frames.DistinctTasks s
  · exact ⟨e, step_good s e hd, fun _ h => h, fun _ h => h⟩
  have hD : ¬ C5Frames.DistinctTasks s := fun h => hd (fun _ => h)
  have hk : e.kind = EventRetry ∨ e.kind = EventBackward :=
    Classical.byContradiction fun h => hd (fun hk => (h hk).elim)
  let scope := NewSettle e.«at»
  refine ⟨scope, ?_, fun _ hC => (settle_scope_no_close (s := s) (e := e) hC).elim, fun _ _ h => (hD h).elim⟩
  rcases hk with he | he
  · have hG : Good s scope (retry s e.«at» e.retry).2 := by
      refine good_retry_of (show EventSettle ≠ EventPullRequest by decide)
        (fun _ hd => (hD hd).elim) (fun _ hd => (hD hd).elim) ?_
      intro ti fresh reason hjudge
      dsimp only [EntryRetirement, EntryRunEnds]
      exact fun _ _ _ _ _ _ _ _ _ _ => Or.inl rfl
    simpa only [Workflow.step, he, (show (EventRetry == EventReport) = false by decide),
      (show (EventRetry == EventDelivered) = false by decide), (show (EventRetry == EventPullRequest) = false by decide),
      (show (EventRetry == EventAgentAvailable) = false by decide), (show (EventRetry == EventAwaitAgent) = false by decide),
      (show (EventRetry == EventSettle) = false by decide), (show (EventRetry == EventSettleStart) = false by decide),
      (show (EventRetry == EventWorkPoint) = false by decide), (show (EventRetry == EventSignOff) = false by decide),
      (show (EventRetry == EventBackward) = false by decide), beq_self_eq_true,
      Bool.false_and, Bool.false_eq_true, ↓reduceIte] using hG
  · have hG : Good s scope (backward s e.«at» e.backward).2 := by
      refine good_backward_of (show EventSettle ≠ EventPullRequest by decide) (fun _ _ _ hd => (hD hd).elim) ?_
      intro ti target hjudge x ht hr n
      dsimp only [BackwardRetirement, EntryRetirement, EntryRunEnds]
      exact fun _ _ _ _ _ _ _ _ _ _ _ _ _ => Or.inl rfl
    simpa only [Workflow.step, he, (show (EventBackward == EventReport) = false by decide),
      (show (EventBackward == EventDelivered) = false by decide),
      (show (EventBackward == EventPullRequest) = false by decide),
      (show (EventBackward == EventAgentAvailable) = false by decide),
      (show (EventBackward == EventAwaitAgent) = false by decide), (show (EventBackward == EventSettle) = false by decide),
      (show (EventBackward == EventSettleStart) = false by decide), (show (EventBackward == EventWorkPoint) = false by decide),
      (show (EventBackward == EventSignOff) = false by decide), beq_self_eq_true,
      Bool.false_and, Bool.false_eq_true, ↓reduceIte] using hG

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

/-- The events at which a rule of the copy withdraws an obligation (doc.go, "Rules of Step"), the owner's sign-off
included (its move enters the next place, INFRA-6532 S4); a delivery and any other work point withdraw nothing. -/
def Withdrawing (e : Event) : Prop :=
  e.kind = EventReport ∨ e.kind = EventPullRequest ∨ e.kind = EventAgentAvailable ∨
    e.kind = EventWorkPoint ∧ e.point.kind = "start" ∨ e.kind = EventAwaitAgent ∨ e.kind = EventSettle ∨
    e.kind = EventSettleStart ∨ e.kind = EventSignOff ∨ e.kind = EventBackward ∨ e.kind = EventRetry

/--
C5 (c) over a step function. A `Moot` occurs only at a `Withdrawing` event, never at a delivery or the work point of
a delivery or notice.
-/
def MootOnlyAtWithdrawal (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), ((e.kind = EventRetry ∨ e.kind = EventBackward) → C5Frames.DistinctTasks s) →
    ∀ f ∈ (stepFn s e).2, f.kind = EffectMoot →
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
    (grouped (s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default) = false →
      ((stepFn s e).2.filter (·.kind == EffectOpen)).length ≤ 1) ∧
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

/-! ### The starts an `AwaitAgent` holds or owes, by task and place

`OpensDistinctStarts` holds where each task and place names at most one of the step's starts (`startAt`). An
`AwaitAgent` emits the start of one place (`enterReady`, `waitAgent`), or, for a group, one start of each member it
hands the start to (`handMembers`), whose places are distinct (`groupOf_nodup`). -/

/-- An `await_agent` or `owe_task` effect of task `k.1` at place `k.2`: a start `OpensDistinctStarts` reads. -/
def startAt (k : String × Int64) (f : Effect) : Bool :=
  (f.kind == EffectAwaitAgent || f.kind == EffectOweTask) && (f.owe.task == k.1 && f.owe.place == k.2)

theorem startAt_moot (k : String × Int64) : ∀ f : Effect, f.kind = EffectMoot → startAt k f = false := by
  intro f h
  simp [startAt, h, EffectMoot, EffectAwaitAgent, EffectOweTask]

/-- Effects with at most one start of each task and place name their starts' places pairwise apart. -/
theorem opensDistinct_of_count {effs : List Effect} (h : ∀ k, effs.countP (startAt k) ≤ 1) :
    OpensDistinctStarts effs := by
  induction effs with
  | nil => exact List.Pairwise.nil
  | cons a l ih =>
    have hl : ∀ k, l.countP (startAt k) ≤ 1 := fun k => by
      have := h k
      rw [List.countP_cons] at this
      omega
    unfold OpensDistinctStarts
    rw [List.filter_cons]
    split
    · rename_i ha
      have ha2 : (a.kind == EffectAwaitAgent || a.kind == EffectOweTask) = true := ha
      refine List.Pairwise.cons (fun b hb he => ?_) (ih hl)
      rw [List.mem_filter] at hb
      have hb2 : (b.kind == EffectAwaitAgent || b.kind == EffectOweTask) = true := hb.2
      have ha' : startAt (a.owe.task, a.owe.place) a = true := by
        simp only [startAt, ha2, beq_self_eq_true, Bool.and_self, Bool.true_and]
      have hb' : startAt (a.owe.task, a.owe.place) b = true := by
        rw [he]
        simp only [startAt, hb2, beq_self_eq_true, Bool.and_self, Bool.true_and]
      have hpos : 0 < l.countP (startAt (a.owe.task, a.owe.place)) := by
        first
          | exact List.countP_pos_iff.mpr ⟨b, hb.1, hb'⟩
          | exact List.countP_pos.mpr ⟨b, hb.1, hb'⟩
      have hk := h (a.owe.task, a.owe.place)
      rw [List.countP_cons, ha'] at hk
      simp only [↓reduceIte] at hk
      omega
    · exact ih hl

theorem le_of_ind {a b : Nat} {c : Bool} (h : a ≤ b + (if c then 1 else 0)) : a ≤ b + 1 := by
  cases c <;> simp at h <;> omega

theorem le_of_ind_false {a b : Nat} {c : Bool} (h : a ≤ b + (if c then 1 else 0)) (hc : c = false) : a ≤ b := by
  subst hc
  simpa using h

theorem ind_key_false {x y : String} {p q : Int64} (h : ¬ (x = y ∧ p = q)) : (x == y && p == q) = false := by
  cases h1 : (x == y) <;> cases h2 : (p == q) <;> simp_all

theorem count_startAt_owe (k : String × Int64) (st : Stepping) (o : Owe) :
    Rows.count (startAt k) (owe st EffectOweTask o) =
      Rows.count (startAt k) st + (if (o.task == k.1 && o.place == k.2) then 1 else 0) := by
  simp only [Rows.count, owe, emit, List.countP_append, List.countP_singleton, startAt]
  simp (config := { decide := true }) [EffectOpen, EffectOweTask, EffectAwaitAgent]

/-- A busy agent's wait holds one start: the task's, at its place. -/
theorem count_startAt_waitAgent (k : String × Int64) (st : Stepping) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) :
    Rows.count (startAt k) (waitAgent st t step start since) =
      Rows.count (startAt k) st + (if (t.id == k.1 && t.«at» == k.2) then 1 else 0) := by
  have := Rows.count_mootAgentTask (startAt k) (startAt_moot k) st t.id Core.EntrySuperseded
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, Rows.count, emit, List.countP_append,
    List.countP_singleton, startAt]
  simp only [Rows.count] at this
  simp (config := { decide := true }) [EffectOpen, EffectOweTask, EffectAwaitAgent, this]

/-- A member's wait holds one start: the member's task's, at the member's place. -/
theorem count_startAt_waitMember (k : String × Int64) (st : Stepping) (t : Task) (place : Int64) (step : LineStep)
    (start : Owe) (since : Core.Time) :
    Rows.count (startAt k) (waitMember st t place step start since) =
      Rows.count (startAt k) st + (if (t.id == k.1 && place == k.2) then 1 else 0) := by
  have := Rows.count_mootAgentMember (startAt k) (startAt_moot k) st t.id place Core.EntrySuperseded
  unfold waitMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, Rows.count, emit, List.countP_append,
    List.countP_singleton, startAt]
  simp only [Rows.count] at this
  simp (config := { decide := true }) [EffectOpen, EffectOweTask, EffectAwaitAgent, this]

theorem count_startAt_takeMerge (k : String × Int64) (x : Stepping) (t : Task) (step : LineStep) (claim : String)
    (ended : Notice) : Rows.count (startAt k) (takeMerge x t step claim ended) = Rows.count (startAt k) x := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, Rows.count_ite, Rows.count_ite', Rows.count_emit,
    Rows.count_mk, Rows.count_tellEnded, Rows.count_forget]
  simp (config := { decide := true }) only [startAt, EffectAwaitAgent, EffectOweTask, EffectNotice, EffectTakeMerge,
    String.reduceBEq, Bool.false_or, Bool.or_false, Bool.false_and, Bool.false_eq_true, and_false, ↓reduceIte,
    Nat.add_zero, ite_self]
  all_goals rfl

set_option maxHeartbeats 2000000 in
/-- An entry owes at most one start: the task's, at its place. -/
theorem count_startAt_enterReady (k : String × Int64) (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput)
    (fresh : Bool := false) :
    Rows.count (startAt k) (enterReady st t step claim mb c reason ended fromAgent failed fresh) ≤
      Rows.count (startAt k) st + (if (t.id == k.1 && t.«at» == k.2) then 1 else 0) := by
  have hm := startAt_moot k
  have htm := fun x => count_startAt_takeMerge k x t step claim ended
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, Rows.count_ite, Rows.count_ite', Rows.count_emit,
    Rows.count_tellEnded, Rows.count_forget, Rows.count_remember, Rows.count_rememberHeld, Rows.count_mootOwed _ hm,
    Rows.count_mootAgentTask _ hm, Rows.count_mootAgentMember _ hm, Rows.count_mk, htm, count_startAt_owe, ite_self]
  simp (config := { decide := true }) only [startAt, EffectAwaitAgent, EffectOweTask, EffectNotice, EffectOpen,
    EffectTellCloseHolds, String.reduceBEq, Bool.false_or, Bool.or_false, Bool.false_and, Bool.false_eq_true,
    and_false, ↓reduceIte, Nat.add_zero, ite_self]
  repeat' split
  all_goals first
    | omega
    | (simp_all; done)
    | (simp only [htm, Rows.count_mootOwed _ hm, Rows.count_mootAgentTask _ hm, Rows.count_mootAgentMember _ hm,
        Rows.count_mk, ite_self]; omega)
    | (simp; omega)

/-- A member's entry owes or holds at most one start: the member's task's, at the member's place. -/
theorem count_startAt_enterMember (k : String × Int64) (st : Stepping) (t : Task) (p : Int64) (mb : Bool)
    (c : Handoff) (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput) (fresh : Bool := false) :
    Rows.count (startAt k) (enterMember st t p mb c reason told fa fd fresh) ≤
      Rows.count (startAt k) st + (if (t.id == k.1 && p == k.2) then 1 else 0) := by
  have hr : ∀ (x : Stepping) (claim : String),
      Rows.count (startAt k) (enterReady x (memberView t p) (stepAt t p).1 claim mb c reason told fa fd fresh) ≤
        Rows.count (startAt k) x + (if (t.id == k.1 && p == k.2) then 1 else 0) := fun x claim =>
    count_startAt_enterReady k x (memberView t p) (stepAt t p).1 claim mb c reason told fa fd fresh
  have hmo := fun x m b => Rows.count_mootOwed (startAt k) (startAt_moot k) x m b
  have hwm := fun x step start since => count_startAt_waitMember k x t p step start since
  unfold enterMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  simp only [Rows.count_ite, Rows.count_ite', Rows.count_emit, Rows.count_tellEnded, Rows.count_mk, hmo, hwm,
    Rows.count_clearSignOff, Rows.count_mootAgentMember _ (startAt_moot k)]
  simp (config := { decide := true }) only [startAt, EffectAwaitAgent, EffectOweTask, EffectNotice,
    String.reduceBEq, Bool.false_or, Bool.or_false, Bool.false_and, Bool.false_eq_true, and_false, ↓reduceIte,
    Nat.add_zero]
  repeat' split
  all_goals first | omega | exact hr _ _ | (simp_all; done)

/-- A hand-off of a group's start to its members, each at a step place and each place once: a task and place that
is no member's of the task gains no start, and any gains one at most. -/
theorem count_startAt_handMembers (k : String × Int64) (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (st : Stepping), ps.Nodup → (∀ p ∈ ps, isStepPlace (st.s.tasks.getD ti default) p = true) →
      (¬ ((st.s.tasks.getD ti default).id = k.1 ∧ k.2 ∈ ps) →
        Rows.count (startAt k) (handMembers ti start ps st) ≤ Rows.count (startAt k) st) ∧
      Rows.count (startAt k) (handMembers ti start ps st) ≤ Rows.count (startAt k) st + 1
  | [], st, _, _ => ⟨fun _ => Nat.le_refl _, Nat.le_succ _⟩
  | p :: ps, st, hnd, hp => by
    obtain ⟨hpn, hnd'⟩ := List.nodup_cons.mp hnd
    have hps : ∀ q ∈ ps, isStepPlace (st.s.tasks.getD ti default) q = true :=
      fun q hq => hp q (List.mem_cons_of_mem _ hq)
    by_cases hs : memberStarted st.s (st.s.tasks.getD ti default) p = true
    · simp only [handMembers, hs, ↓reduceIte]
      obtain ⟨ih1, ih2⟩ := count_startAt_handMembers k ti start ps st hnd' hps
      exact ⟨fun hk => ih1 (fun h => hk ⟨h.1, List.mem_cons_of_mem _ h.2⟩), ih2⟩
    · simp only [handMembers, hs, Bool.false_eq_true, ↓reduceIte]
      have hm := Rows.enterMember_tasks_fresh st (st.s.tasks.getD ti default) p start.movedBack start.report start.reason
        default true start.failed start.fresh (hp p List.mem_cons_self)
      generalize hN : enterMember st (st.s.tasks.getD ti default) p start.movedBack start.report start.reason
        default true start.failed start.fresh = N at hm ⊢
      obtain ⟨ih1, ih2⟩ := count_startAt_handMembers k ti start ps N hnd' (by rw [hm]; exact hps)
      rw [hm] at ih1
      have he := count_startAt_enterMember k st (st.s.tasks.getD ti default) p start.movedBack start.report
        start.reason default true start.failed start.fresh
      rw [hN] at he
      refine ⟨fun hk => ?_, ?_⟩
      · have hb : ((st.s.tasks.getD ti default).id == k.1 && p == k.2) = false :=
          ind_key_false (fun h => hk ⟨h.1, by rw [← h.2]; exact List.mem_cons_self⟩)
        exact Nat.le_trans (ih1 (fun h => hk ⟨h.1, List.mem_cons_of_mem _ h.2⟩)) (le_of_ind_false he hb)
      · by_cases hk : (st.s.tasks.getD ti default).id = k.1 ∧ p = k.2
        · have hnin : ¬ ((st.s.tasks.getD ti default).id = k.1 ∧ k.2 ∈ ps) :=
            fun h => hpn (by rw [hk.2]; exact h.2)
          exact Nat.le_trans (ih1 hnin) (le_of_ind he)
        · exact Nat.le_trans ih2 (Nat.add_le_add_right (le_of_ind_false he (ind_key_false hk)) 1)

private theorem count_startAt_handGroupPreflight (k : String × Int64) (st : Stepping) (t : Task) (ps : List Int64) :
    Rows.count (startAt k) (handGroupPreflight st t ps) = Rows.count (startAt k) st := by
  let run := endOverRuns st none (fun r => r.task == t.id && ps.contains r.place)
  obtain ⟨xs, he, hk, -, -⟩ := endOverRuns_pass_where st none (fun r => r.task == t.id && ps.contains r.place)
  have hnone : xs.countP (startAt k) = 0 := by
    apply List.countP_eq_zero.2
    intro f hf
    rcases hk f hf with ⟨hm, -⟩ | ⟨he, -⟩
    · exact Bool.eq_false_iff.mp (startAt_moot k _ hm)
    · simp [startAt, he, EffectEndStep, EffectOweTask, EffectAwaitAgent]
  have hrun : Rows.count (startAt k) run = Rows.count (startAt k) st := by
    unfold Rows.count
    change run.effects = st.effects ++ xs at he
    rw [he, List.countP_append, hnone, Nat.add_zero]
  let repaired := if repairsHeld t ps then
      mootOwed (mootAgentWaits run (handGroupRepairsHeldWait run.s t ps) Core.EntrySuperseded)
        (handGroupRepairsHeldOwe t ps) Core.EntrySuperseded
    else run
  have hRepaired : Rows.count (startAt k) repaired = Rows.count (startAt k) run := by
    unfold repaired
    split
    · rw [Rows.count_mootOwed _ (startAt_moot k), Rows.count_mootAgentWaits _ (startAt_moot k)]
    · rfl
  change Rows.count (startAt k) (if t.wait != "" then
    mootOwed repaired (handGroupSupersedesOwe repaired.s t ps) Core.EntrySuperseded else repaired) = _
  split
  · rw [Rows.count_mootOwed _ (startAt_moot k)]
    exact hRepaired.trans hrun
  · exact hRepaired.trans hrun

/-- A group's hand-off from a stepping that emitted nothing holds or owes at most one start of each task and place:
its members' places are distinct (`groupOf_nodup`), and a task off a step place is a group of its own place. -/
theorem count_startAt_handGroup (k : String × Int64) (st : Stepping) (ti : Nat) (start : Owe) (h0 : st.effects = []) :
    Rows.count (startAt k) (handGroup st ti start) ≤ 1 := by
  have key : ∀ (start' : Owe) (st' : Stepping), Rows.count (startAt k) st' = 0 → st'.s.tasks = st.s.tasks →
      Rows.count (startAt k) (handMembers ti start' (groupOf (st.s.tasks.getD ti default)) st') ≤ 1 := by
    intro start' st' hc0 ht'
    rw [← ht']
    by_cases hsp : isStepPlace (st'.s.tasks.getD ti default) (st'.s.tasks.getD ti default).«at» = true
    · have := (count_startAt_handMembers k ti start' _ st' (groupOf_nodup _)
        (fun p hp => mem_groupOf_isStepPlace hsp hp)).2
      omega
    · have hg : groupOf (st'.s.tasks.getD ti default) = [(st'.s.tasks.getD ti default).«at»] := by
        generalize st'.s.tasks.getD ti default = u at hsp ⊢
        unfold groupOf
        simp [hsp]
      rw [hg]
      by_cases hs : memberStarted st'.s (st'.s.tasks.getD ti default) (st'.s.tasks.getD ti default).«at» = true
      · simp only [handMembers, hs, ↓reduceIte]
        omega
      · simp only [handMembers, hs, Bool.false_eq_true, ↓reduceIte]
        have := le_of_ind (count_startAt_enterMember k st' (st'.s.tasks.getD ti default)
          (st'.s.tasks.getD ti default).«at» start'.movedBack start'.report start'.reason default true start'.failed
          start'.fresh)
        omega
  simp only [handGroup, Rows.count, clearOwedHandOffWait_effects]
  exact key _ _ ((count_startAt_handGroupPreflight k st _ _).trans (by simp [Rows.count, h0]))
    (handGroupPreflight_tasks st _ _)

/-- A busy agent's wait from the input, its owed starts withdrawn: one start, at most, of each task and place. -/
theorem awaitAgent_main_starts (s : State) (at_ : Core.Time) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) (m : Owed → Bool) (k : String × Int64) :
    (waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded) t.id) t step
        start since).effects.countP (startAt k) ≤ 1 := by
  have h := count_startAt_waitAgent k (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m
    Core.EntrySuperseded) t.id) t step start since
  rw [Rows.count_forget, Rows.count_mootOwed _ (startAt_moot k)] at h
  have h2 := le_of_ind (Nat.le_of_eq h)
  simpa [Rows.count] using h2

/-- An `AwaitAgent` holds or owes at most one start of each task and place. -/
theorem await_agent_starts (s : State) (at_ : Core.Time) (start : Owe) (k : String × Int64) :
    (awaitAgent s at_ start).2.countP (startAt k) ≤ 1 := by
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  generalize hti : taskIndex s.tasks start.task = p
  obtain ⟨ti, ok⟩ := p
  dsimp only
  split
  · simp
  generalize stepAt (s.tasks.getD ti default) start.place = q
  obtain ⟨step', ok2⟩ := q
  dsimp only
  split
  · simp
  have key : ∀ (f : AgentWaiter → Option (State × List Effect) × Core.Time →
        Id (ForInStep (Option (State × List Effect) × Core.Time))) (r : State × List Effect),
      (∀ a b, (Id.run (f a b)).value.1 = none ∨ (Id.run (f a b)).value.1 = some (s, [])) →
      (Id.run (forIn s.agentWaiters ((none : Option (State × List Effect)), at_) f)).1 = some r → r = (s, []) := by
    intro f r hf hr
    rcases forIn_none_or s.agentWaiters at_ (s, []) f hf with h0 | h0 <;> rw [hr] at h0 <;> cases h0 <;> rfl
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
  · exact count_startAt_handGroup k _ ti start (by rfl)
  split
  · split
    · simp
    · have h := le_of_ind (count_startAt_enterReady k { ({ s, effects := [], «at» := at_ } : Stepping) with
        carry := start.groupReports } (s.tasks.getD ti default) step' start.claim start.movedBack start.report
        start.reason default true start.failed start.fresh)
      simpa [Rows.count, clearOwedHandOffWait_effects] using h
  · exact awaitAgent_main_starts s at_ _ step' start _ _ k

/-- The starts an `AwaitAgent` holds or owes name one place each (`await_agent_starts`). -/
theorem await_agent_opens_distinct {s : State} {e : Event} (he : e.kind = EventAwaitAgent) :
    OpensDistinctStarts (step s e).2 := by
  rw [step_awaitAgent_eq he]
  exact opensDistinct_of_count (await_agent_starts s e.«at» e.agentStart)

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
    exact absurd hgr (by rw [hti] at hg; simpa using hg)
  split
  · split
    · simp
    · have h := Rows.opens_enterReady { ({ s, effects := [], «at» := e.«at» } : Stepping) with
        carry := e.agentStart.groupReports }
        (s.tasks.getD ti default) step' e.agentStart.claim e.agentStart.movedBack e.agentStart.report
        e.agentStart.reason default true e.agentStart.failed e.agentStart.fresh
      simp only [Rows.opens, Rows.count] at h
      rw [← List.countP_eq_length_filter]
      simpa [clearOwedHandOffWait_effects] using h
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
  obtain ⟨⟨⟨⟨⟨⟨-, hat⟩, -⟩, -⟩, -⟩, -⟩, -⟩ := hg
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
    (afterMemberReport (reportOn (memberStart s e.«at» ti m) e.report) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).out.1.applied =
      putApplied s.applied { key := e.report.key, report := e.report.body } := by
  obtain ⟨st, hX, hok, htake, hpl, -⟩ := member_reach he hm h0 hs hT
  rw [hX]
  have href : ReferenceOwes s e (afterMemberReport (reportOn.settleOwed st) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).effects := by
    change ReferenceOwes s e (afterMemberReport (reportOn.settleOwed st) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).out.2
    unfold ReferenceOwes
    rw [step_report_eq he, report_member hm h0 hs, hX]
    exact fun _ h => h
  exact (Ok.afterMember he hm h0 hs (C5Frames.takenRead_of_member hm h0 hs hT) hok htake hpl href).applied

/-- A report taken as `report` reads it (`C5Frames.TakenRead`) spends its key with its body. -/
theorem taken_applied {s : State} {e : Event} (hT : C5Frames.TakenRead s e.report) (he : e.kind = EventReport) :
    (report s e.«at» e.report).1.applied = putApplied s.applied { key := e.report.key, report := e.report.body } := by
  rcases C5Frames.report_branches s e.«at» e.report with h | ⟨ti, m, hm, h0, hs, h⟩ | ⟨ti, m, hm, h0, hs, h⟩
  · have hz := C5Frames.readState_zero h.1
    have hT0 : Taken s e.report := by have := hT.1; rwa [hz] at this
    obtain ⟨st, hout, hok⟩ := takenOn_ok hT0 hz (fun hl => (hl.1 h.1).elim) he
    rw [h.2, hout]
    exact hok.applied
  · rw [h]
    exact member_applied he hm h0 hs (by have := hT.1; rwa [C5Frames.readState_member hm h0 hs] at this)
  · rw [h]
    by_cases hL : C5Frames.LateRead s e.report
    · have hz := C5Frames.readState_late hm hs hL
      have hT0 : Taken s e.report := by have := hT.1; rwa [hz] at this
      obtain ⟨st, hout, hok⟩ := takenOn_ok hT0 hz (fun _ => hL) he
      rw [lateMember_reportOn (st := { s, effects := [], «at» := e.«at» }) (r := e.report) hL, hout]
      exact hok.applied
    · have hl : C5Frames.LateMember s e.report := ⟨by rw [hm]; exact h0, by rw [hm]; exact hs⟩
      have hr := (hT.2 hl).resolve_left hL
      rw [hm] at hr
      have hT0 : Taken (memberStart s e.«at» ti m).s e.report := by
        have := hT.1
        rwa [C5Frames.readState_lateReview hm h0 hL hr] at this
      have hg := Bool.eq_false_iff.mpr (fun h => hL ((lateRead_guard s e.report).mp h))
      obtain ⟨st, hx, ho⟩ := lateMember_taken_ok he hm h0 hs hL hr hT0
      rw [lateMember_review hm h0 hg hr, hx]
      exact ho.applied

/--
C5 (a): each non-resent `owe_task` or `owe_entry` effect is followed at once by one `Open` of kind `step` of the
owed run's subject, episode the owe's id, owner the issue's architect, work limit `DeliverBound`; the
`stop` of a task stops is followed at once by one `Open` of kind `notice` of `<issue>/<task>`, episode
the stop's id, `NoticeBound`; every `Open` is so preceded; and a report the step takes spends its key with its body.
-/
theorem open_once : OpenOnce step := by
  intro s e
  obtain ⟨_, hg, _, _⟩ := step_effect_frame s e
  refine ⟨paired_next s _ hg.1, paired_prev s _ hg.1, fun hk hT hA => ?_⟩
  rw [step_report_eq hk]
  have ha := taken_applied hT hk
  have hap := appliedOf_putApplied (b := e.report.body) hA
  exact ⟨by rw [ha, hap], by rw [ha, hap]⟩

/-- An `AwaitAgent` opens distinct starts, each with the issue's owner and the bound for its obligation. -/
theorem await_agent_opens_one_start : AwaitAgentOpensOneStart step := by
  intro s e he
  refine ⟨await_agent_opens_distinct he, await_agent_opens_at_most_one_ungrouped he, fun f hf hk => ?_⟩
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
  obtain ⟨_, hg, _, _⟩ := step_effect_frame s e
  apply paired_none_next hg.1 i hi ?_ hnext
  have ha : (step s e).2[i].kind ≠ EffectAwaitAgent := by
    rcases hk with hk | hk <;> rw [hk] <;> decide
  simp [expects, hr, ha]

/--
C5 (b): a `Close` is emitted only for an owed task in `s.owed`, with outcome `delivered` only on a
delivered event naming its effect, and `advanced` only on a taken report of that task's run.
-/
theorem close_only_at_outcome : CloseOnlyAtOutcome step := by
  intro s e f hf hk
  obtain ⟨_, hg, hc, _⟩ := step_effect_frame s e
  exact hc f (hg.2.1 f hf hk)

/-- The workflow core moots a step obligation or a held start, never a notice. -/
theorem workflow_moot_kind (s : State) (e : Event) (f : Effect)
    (hf : f ∈ (step s e).2) (hk : f.kind = EffectMoot) : f.moot.kind = ObligationStep ∨ f.moot.kind = "start" := by
  obtain ⟨_, hg, _, _⟩ := step_effect_frame s e
  exact (hg.2.2 f hf hk).kind

/-- A step obligation is mooted as entry superseded or run end, or, no longer wanted, only where the event moves the
owed task off its place (`LeaveCause`, LEGION's decision of 2026-12-19 04:37:14Z); a held start by a withdrawal word. -/
theorem workflow_moot_reason (s : State) (e : Event) (f : Effect)
    (hf : f ∈ (step s e).2) (hk : f.kind = EffectMoot) :
    (f.moot.kind = ObligationStep → f.moot.by_ = Core.EntrySuperseded ∨ f.moot.by_ = Core.RunEnd ∨
      f.moot.by_ = Core.NoLongerWanted ∧ ∃ o, (o ∈ s.owed ∨ OwedBy (step s e).2 o) ∧
        f.moot.subject = subjectOf s.issue o.task o.place o.role o.entry ∧ f.moot.episode = o.effect ∧
        LeaveCause s e o) ∧
      (f.moot.kind = "start" → StartWithdrawalWord f.moot.by_) := by
  obtain ⟨_, hg, _, hl⟩ := step_effect_frame s e
  rcases hg.2.2 f hf hk with ⟨o, ho, hm, h⟩ | ⟨hs, _, _, hw⟩
  · refine ⟨fun _ => ?_, fun hs => ?_⟩
    · rcases h with h | h | h
      · exact Or.inl h.1
      · exact Or.inr (Or.inl h.1)
      · exact Or.inr (Or.inr ⟨h.1, o, ho, by rw [hm], by rw [hm], hl o h.2⟩)
    · have hstep : f.moot.kind = ObligationStep := by rw [hm]
      rw [hstep] at hs
      exact absurd hs (by decide)
  · refine ⟨fun hp => ?_, fun _ => hw.word⟩
    rw [hs] at hp
    exact absurd hp (by decide)

theorem step_rest {s : State} {e : Event} (h1 : e.kind ≠ EventReport) (h2 : e.kind ≠ EventDelivered)
    (h3 : e.kind ≠ EventPullRequest) (h4 : e.kind ≠ EventAgentAvailable)
    (h7 : e.kind ≠ EventAwaitAgent) (h8 : e.kind ≠ EventSettle) (h9 : e.kind ≠ EventSettleStart)
    (h6 : ¬ (e.kind = EventWorkPoint ∧ e.point.kind = "start")) (h10 : e.kind ≠ EventSignOff)
    (h11 : e.kind ≠ EventBackward) (h12 : e.kind ≠ EventRetry) (h13 : e.kind ≠ EventWorkerLost) :
    step s e = (s, []) := by
  have h6' : (e.kind == EventWorkPoint && e.point.kind == "start") = false := by
    rw [Bool.eq_false_iff]
    intro h
    simp only [Bool.and_eq_true, beq_iff_eq] at h
    exact h6 h
  simp only [step, beq_eq_false_iff_ne.mpr h1, beq_eq_false_iff_ne.mpr h2, beq_eq_false_iff_ne.mpr h3,
    beq_eq_false_iff_ne.mpr h4, beq_eq_false_iff_ne.mpr h7, beq_eq_false_iff_ne.mpr h8,
    beq_eq_false_iff_ne.mpr h9, h6', beq_eq_false_iff_ne.mpr h10, beq_eq_false_iff_ne.mpr h11,
    beq_eq_false_iff_ne.mpr h12, beq_eq_false_iff_ne.mpr h13, Bool.false_eq_true, ↓reduceIte]

/-- A lost worker moots nothing: it owes the step's entry, tells the issue's owner that its restarts stopped, or
changes nothing. -/
theorem workerLost_noMoot (s : State) (t : Core.Time) (w : WorkerLost) :
    ∀ f ∈ (workerLost s t w).2, f.kind ≠ EffectMoot := by
  intro f hf
  unfold workerLost at hf
  rcases S6Judge.workerLostJudge_shape s t w with hj | ⟨o, p, hj⟩ | ⟨o, p, l, hj⟩ <;> rw [hj] at hf
  · exact absurd hf List.not_mem_nil
  · obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq { s, effects := [], «at» := t } (some p)
    rw [S6Judge.restartOut_reowe_eq, hk, owe_eq] at hf
    simp only [owedEffects, List.nil_append, List.mem_cons, List.mem_singleton, List.not_mem_nil, or_false] at hf
    rcases hf with rfl | rfl
    · exact (show EffectOweEntry ≠ EffectMoot by decide)
    · exact (show EffectOpen ≠ EffectMoot by decide)
  · obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq { s, effects := [], «at» := t } (some p)
    rw [S6Judge.restartOut_stopped_eq, hk, emit_eq] at hf
    simp only [List.nil_append, List.mem_singleton] at hf
    subst hf
    exact (show EffectNotice ≠ EffectMoot by decide)

/--
C5 (c): a `Moot` comes only at a `Withdrawing` event. A step obligation's moot names a task owed
before the step or in it, by `entry superseded` where the step owes that task's place and role again or holds its
start, asks it to rejoin, takes its merge, or enters a merge place after the pull request merged into its issue
base; or by `run end` where a settle ends its run. A held start's
moot names a start open in the input or held earlier in the step, withdrawn by its event: an agent-available fact
that finds it stale, or a new entry of its task.
-/
theorem moot_only_at_withdrawal : MootOnlyAtWithdrawal step := by
  intro s e hDistinct f hf hk
  refine ⟨?_, (step_good s e hDistinct).2.2 f hf hk⟩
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
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h9))))))
  by_cases h10 : e.kind = EventSignOff
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h10)))))))
  by_cases h11 : e.kind = EventBackward
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h11))))))))
  by_cases h12 : e.kind = EventRetry
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr h12))))))))
  by_cases h13 : e.kind = EventWorkerLost
  · exfalso
    have hw : (e.kind == EventWorkPoint) = false := beq_eq_false_iff_ne.mpr (by rw [h13]; decide)
    have h6' : (e.kind == EventWorkPoint && e.point.kind == "start") = false := by rw [hw, Bool.false_and]
    have hs : step s e = workerLost s e.«at» e.workerLost := by
      simp only [step, beq_eq_false_iff_ne.mpr h1, beq_eq_false_iff_ne.mpr h2, beq_eq_false_iff_ne.mpr h3,
        beq_eq_false_iff_ne.mpr h4, beq_eq_false_iff_ne.mpr h7, beq_eq_false_iff_ne.mpr h8,
        beq_eq_false_iff_ne.mpr h9, h6', beq_eq_false_iff_ne.mpr h10, beq_eq_false_iff_ne.mpr h11,
        beq_eq_false_iff_ne.mpr h12, show (e.kind == EventWorkerLost) = true from beq_iff_eq.mpr h13,
        Bool.false_eq_true, ↓reduceIte]
    rw [hs] at hf
    exact workerLost_noMoot s e.«at» e.workerLost f hf hk
  · exfalso
    rw [step_rest h1 h2 h3 h4 h7 h8 h9 h6 h10 h11 h12 h13] at hf
    exact List.not_mem_nil hf

/--
C5 (d): the work point of a step's delivery or of a notice changes nothing and emits nothing; the work
point of a held start closes only that start, `started`.
-/
theorem work_point_closes_nothing : WorkPointClosesNothing step := by
  intro s e hk
  refine ⟨fun hs => step_rest (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide)
    (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide)
    (fun h => hs h.2) (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide),
    fun f hf hc => ?_⟩
  rcases (step_good s e (fun hs => hs.elim
    (fun h => ((by decide : EventWorkPoint ≠ EventRetry) (hk.symm.trans h)).elim)
    (fun h => ((by decide : EventWorkPoint ≠ EventBackward) (hk.symm.trans h)).elim))).2.1
    f hf hc with ⟨_, _, _, ⟨_, he, _⟩ | ⟨_, he, _⟩⟩ | ⟨hs, ho, w, hn, hat⟩
  · exact absurd (hk.symm.trans he) (by decide)
  · exact absurd (hk.symm.trans he) (by decide)
  · rcases hat with (⟨he, _⟩ | ⟨_, _, hep, hsub⟩ | ⟨he, _⟩) | ⟨_, _, _, hSign, _⟩
    · exact absurd (hk.symm.trans he) (by decide)
    · exact ⟨hs, hn.2.2.1.trans hep.symm, hsub.symm, ho⟩
    · rcases he with he | he <;> exact absurd (hk.symm.trans he) (by decide)
    · exact ((by decide : EventWorkPoint ≠ EventSignOff) (hk.symm.trans hSign.1)).elim

/-! ### A report refused unspent, sent again -/

theorem noOpen_refuse {s : State} {t : Core.Time} {g : Option GroupTake} {status : Int64} {code w : String}
    {unspent : Bool} :
    ∀ f ∈ (refuse { s, effects := [], «at» := t, group := g } status code w unspent).2, f.kind ≠ EffectOpen := by
  intro f hf
  simp only [refuse, emit, List.nil_append, List.mem_singleton] at hf
  rw [hf]
  exact (show EffectRefuse ≠ EffectOpen by decide)


theorem noOpen_refuse_resend {s : State} {t : Core.Time} {g : Option GroupTake} {o : Owe} {status : Int64}
    {code w : String} :
    ∀ f ∈ (refuse (emit { s, effects := [], «at» := t, group := g }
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

/-- `servesNoRun_shape` on any stepping a report starts from, under the group's take `g`. -/
theorem servesNoRun_shape_on {s : State} {t : Core.Time} {g : Option GroupTake} {T : Task} {r : Report} :
    ∃ code w, servesNoRun { s, effects := [], «at» := t, group := g } T r =
      refuse { s, effects := [], «at» := t, group := g } 409 code w := by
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

/-- Two states alike but for the allocator and the owes read one run free alike: `runsFreeAt` reads the tasks and the
held starts, whose validity (`invalidAgentWait`) reads the generation, the tasks and the issue's architect. -/
theorem runsFreeAt_same {s s' : State} {r : Report} (hs : SameBut s s') :
    runsFreeAt s' (Case.entry s' r).task (Case.entry s' r).place =
      runsFreeAt s (Case.entry s r).task (Case.entry s r).place := by
  rw [Case.entry_same hs, hs]
  rfl

/-- Two states of one task list and one run list read one member of a report: `reportMember` reads the tasks the
report scopes to (`scopeTask`), their state, their group and the role's place. -/
theorem reportMember_same {s s' : State} {r : Report} (ht : s'.tasks = s.tasks) (hr : s'.runs = s.runs) :
    reportMember s' r = reportMember s r := by
  unfold reportMember scopeTask
  simp only [ht, hr]

/-- A report `reportOn` reads from any stepping a report starts from (a task's own, or a member's under its group's
take `g`) that it does not take is refused spent, or refused with its key unspent: then the refusal's state keeps the
tasks, the runs and the generation, and the same report read again from that state, under the same take, is refused
again, its tasks kept, and opens nothing. The cases are the serial proof's (`report_cases`), each read through its
`reportOn_*_fin` lemma; rule 8c's owe of the current entry is owed at the first reading, so the second resends it. -/
private theorem reportOn_refused_again_frame {s : State} {t : Core.Time} {g : Option GroupTake} {r : Report}
    (hT : ¬ Taken s r) :
    (∃ code w, reportOn { s, effects := [], «at» := t, group := g } r =
      reportOn.fin { s, effects := [], «at» := t, group := g }
        (refuseSpent { s, effects := [], «at» := t, group := g } r code w)) ∨
    ∃ x y : State × List Effect,
      reportOn { s, effects := [], «at» := t, group := g } r = reportOn.fin { s, effects := [], «at» := t, group := g } x ∧
      SameBut s x.1 ∧
      reportOn { s := x.1, effects := [], «at» := t, group := g } r =
        reportOn.fin { s := x.1, effects := [], «at» := t, group := g } y ∧
      y.1.tasks = x.1.tasks ∧ ∀ f ∈ y.2, f.kind ≠ EffectOpen := by
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · exact Or.inr ⟨_, _, reportOn_invalidReturnTo_fin h, rfl, reportOn_invalidReturnTo_fin h, rfl,
      noOpen_refuse⟩
  · obtain ⟨code, w, h1⟩ := servesNoRun_shape_on (s := s) (t := t) (g := g)
      (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    have e1 := reportOn_noRun_fin (t := t) (g := g) h
    rw [h1] at e1
    have h' : NoRun (refuse { s, effects := [], «at» := t, group := g } 409 code w).1 r := NoRun.same rfl h
    obtain ⟨code', w', h2⟩ := servesNoRun_shape_on (s := (refuse { s, effects := [], «at» := t, group := g } 409 code w).1)
      (t := t) (g := g)
      (T := ((refuse { s, effects := [], «at» := t, group := g } 409 code w).1.tasks.getD
        (taskIndex (refuse { s, effects := [], «at» := t, group := g } 409 code w).1.tasks r.task).1 default)) (r := r)
    have e2 := reportOn_noRun_fin (t := t) (g := g) h'
    rw [h2] at e2
    exact Or.inr ⟨_, _, e1, rfl, e2, rfl, noOpen_refuse⟩
  · obtain ⟨w, e1⟩ := reportOn_stale_fin (t := t) (g := g) h
    exact Or.inl ⟨_, _, e1⟩
  · obtain ⟨code, w, e1⟩ := reportOn_noTask_fin (t := t) (g := g) h
    exact Or.inl ⟨_, _, e1⟩
  · obtain ⟨w, e1⟩ := reportOn_author_fin (t := t) (g := g) h
    obtain ⟨w', e2⟩ := reportOn_author_fin (t := t) (g := g)
      (s := (refuse { s, effects := [], «at» := t, group := g } 409 "HANDOFF_NOT_THE_STEPS_WORKER" w).1)
      (AnotherAuthor.same rfl h)
    exact Or.inr ⟨_, _, e1, rfl, e2, rfl, noOpen_refuse⟩
  · obtain ⟨w, e1⟩ := reportOn_superseded_fin (t := t) (g := g) h
    have h' : RunSuperseded (refuse { s, effects := [], «at» := t, group := g } 409 "HANDOFF_RUN_SUPERSEDED" w).1 r := h
    obtain ⟨w', e2⟩ := reportOn_superseded_fin (t := t) (g := g) h'
    exact Or.inr ⟨_, _, e1, rfl, e2, rfl, noOpen_refuse⟩
  · obtain ⟨code, w, e1⟩ := reportOn_ahead_fin (t := t) (g := g) h
    obtain ⟨code', w', e2⟩ := reportOn_ahead_fin (t := t) (g := g)
      (s := (refuse { s, effects := [], «at» := t, group := g } 409 code w).1) (StaleEntryAhead.same rfl h)
    exact Or.inr ⟨_, _, e1, rfl, e2, rfl, noOpen_refuse⟩
  · obtain ⟨w, e1⟩ := reportOn_behind_fin (t := t) (g := g) h
    have again (X : State) (hx : StaleEntryBehind X r)
        (hw : staleReoweAllowed X g r = true → owes X.owed r.claim (Case.entry X r) = true) :
        ∃ y : State × List Effect,
          reportOn { s := X, effects := [], «at» := t, group := g } r =
            reportOn.fin { s := X, effects := [], «at» := t, group := g } y ∧
          y.1.tasks = X.tasks ∧ ∀ f ∈ y.2, f.kind ≠ EffectOpen := by
      obtain ⟨words, he⟩ := reportOn_behind_fin (t := t) (g := g) hx
      cases hAllowed : staleReoweAllowed X g r
      · simp only [hAllowed, Bool.false_eq_true, ↓reduceIte] at he
        exact ⟨_, he, rfl, noOpen_refuse⟩
      · simp only [hAllowed, hw hAllowed, ↓reduceIte] at he
        exact ⟨_, he, rfl, noOpen_refuse_resend⟩
    by_cases hf : staleReoweAllowed s g r = true
    · simp only [hf, ↓reduceIte] at e1
      cases ho : owes s.owed r.claim (Case.entry s r)
      · simp only [ho, Bool.false_eq_true, ↓reduceIte] at e1
        obtain ⟨L, hst⟩ : ∃ L, (refuse (owe { s, effects := [], «at» := t, group := g } EffectOweEntry (staleOwe s r))
            409 "HANDOFF_STALE_ENTRY" w).1 = { s with
              owed := s.owed ++ [⟨s.lastEffect + 1, r.claim, (Case.entry s r).task, (Case.entry s r).place,
                (Case.entry s r).role, (Case.entry s r).entry⟩],
              lastEffect := L } := ⟨_, rfl⟩
        have h' : StaleEntryBehind (refuse (owe { s, effects := [], «at» := t, group := g } EffectOweEntry
            (staleOwe s r)) 409 "HANDOFF_STALE_ENTRY" w).1 r := by
          rw [hst]
          exact StaleEntryBehind.owe ⟨rfl, rfl, rfl, rfl⟩ h
        have ho' : owes (refuse (owe { s, effects := [], «at» := t, group := g } EffectOweEntry (staleOwe s r)) 409
            "HANDOFF_STALE_ENTRY" w).1.owed r.claim (Case.entry s r) = true := by
          simp only [refuse, emit, owe, owes_eq_any, List.any_append, List.any_cons, List.any_nil, staleOwe,
            beq_self_eq_true, Bool.and_self, Bool.or_true, Bool.or_false]
        have ho'' : owes (refuse (owe { s, effects := [], «at» := t, group := g } EffectOweEntry (staleOwe s r)) 409
            "HANDOFF_STALE_ENTRY" w).1.owed r.claim
            (Case.entry (refuse (owe { s, effects := [], «at» := t, group := g } EffectOweEntry (staleOwe s r)) 409
              "HANDOFF_STALE_ENTRY" w).1 r) = true := owes_entry_same rfl ho'
        obtain ⟨_, e2, ht, hNoOpen⟩ := again _ h' (fun _ => ho'')
        exact Or.inr ⟨_, _, e1, rfl, e2, ht, hNoOpen⟩
      · simp only [ho, ↓reduceIte] at e1
        have h' : StaleEntryBehind (refuse (emit { s, effects := [], «at» := t, group := g }
            { (default : Effect) with kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
            409 "HANDOFF_STALE_ENTRY" w).1 r := StaleEntryBehind.same rfl h
        have ho'' : owes (refuse (emit { s, effects := [], «at» := t, group := g }
            { (default : Effect) with kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
            409 "HANDOFF_STALE_ENTRY" w).1.owed r.claim
            (Case.entry (refuse (emit { s, effects := [], «at» := t, group := g }
              { (default : Effect) with kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
              409 "HANDOFF_STALE_ENTRY" w).1 r) = true := owes_entry_same rfl ho
        obtain ⟨_, e2, ht, hNoOpen⟩ := again _ h' (fun _ => ho'')
        exact Or.inr ⟨_, _, e1, rfl, e2, ht, hNoOpen⟩
    · have hf' : staleReoweAllowed s g r = false := Bool.eq_false_iff.mpr hf
      simp only [hf', Bool.false_eq_true, ↓reduceIte] at e1
      have h' : StaleEntryBehind (refuse { s, effects := [], «at» := t, group := g } 409 "HANDOFF_STALE_ENTRY" w).1 r :=
        StaleEntryBehind.same rfl h
      have hAllowed :
          staleReoweAllowed (refuse { s, effects := [], «at» := t, group := g } 409
            "HANDOFF_STALE_ENTRY" w).1 g r = staleReoweAllowed s g r := rfl
      obtain ⟨_, e2, ht, hNoOpen⟩ := again _ h' (fun he => by rw [hAllowed, hf'] at he; contradiction)
      exact Or.inr ⟨_, _, e1, rfl, e2, ht, hNoOpen⟩
  · obtain ⟨w, e1⟩ := reportOn_stalePlace_fin (t := t) (g := g) h
    have h' : StalePlace (refuse { s, effects := [], «at» := t, group := g } 409
        "HANDOFF_NOT_CURRENT_STEP" w).1 r := h
    obtain ⟨w', e2⟩ := reportOn_stalePlace_fin (t := t) (g := g) h'
    exact Or.inr ⟨_, _, e1, rfl, e2, rfl, noOpen_refuse⟩
  · rcases reportOn_later_fin (t := t) (g := g) hJ hRL with ⟨code, w, e1⟩ | ⟨status, code, w, e1⟩
    · exact Or.inl ⟨_, _, e1⟩
    · rcases reportOn_later_fin (t := t) (g := g) (s := (refuse { s, effects := [], «at» := t, group := g } status
          code w).1) (Judged.same rfl hJ) (RefusedLater.same rfl hRL) with ⟨code', w', e2⟩ | ⟨status', code', w', e2⟩
      · exact Or.inr ⟨_, _, e1, rfl, e2, rfl, noOpen_refuseSpent (by simp)⟩
      · exact Or.inr ⟨_, _, e1, rfl, e2, rfl, noOpen_refuse⟩
  · exact absurd h hT

theorem reportOn_refused_again {s : State} {t : Core.Time} {g : Option GroupTake} {r : Report} (hT : ¬ Taken s r) :
    (∃ code w, reportOn { s, effects := [], «at» := t, group := g } r =
      reportOn.fin { s, effects := [], «at» := t, group := g }
        (refuseSpent { s, effects := [], «at» := t, group := g } r code w)) ∨
    ∃ x y : State × List Effect,
      reportOn { s, effects := [], «at» := t, group := g } r = reportOn.fin { s, effects := [], «at» := t, group := g } x ∧
      x.1.tasks = s.tasks ∧ x.1.runs = s.runs ∧ x.1.generation = s.generation ∧
      reportOn { s := x.1, effects := [], «at» := t, group := g } r =
        reportOn.fin { s := x.1, effects := [], «at» := t, group := g } y ∧
      y.1.tasks = x.1.tasks ∧ ∀ f ∈ y.2, f.kind ≠ EffectOpen := by
  rcases reportOn_refused_again_frame (t := t) (g := g) hT with h | ⟨x, y, hx, hS, hy, ht, hn⟩
  · exact Or.inl h
  · exact Or.inr ⟨x, y, hx, by rw [hS], by rw [hS], by rw [hS], hy, ht, hn⟩

/-- C5 (a) for a report refused without spending its key: the same report sent again opens nothing. Each branch of
`report` (`C5Frames.report_branches`) leaves the tasks and the runs as they were, so the report sent again takes the
same branch: a report of no member of a group, and a late member's that rule 1 or its generation refuses, are read
by `reportOn` twice (`reportOn_refused_again`); a late member's report of this generation is refused `HANDOFF_NO_RUN`,
its state kept but for the allocator, twice (`lateMember_refuse`); a standing member's is read at the member's place
under its group's take, where
a taken report spends its key (`member_applied`), which this statement's input excludes, and a refused one leaves
the input's tasks (`afterMember_fin`), so the second is read at the same place from the first's state. -/
theorem refused_again_opens_nothing : RefusedAgainOpensNothing step := by
  intro s e he hA hap
  rw [step_report_eq he] at hap ⊢
  rw [step_report_eq he]
  rcases C5Frames.report_branches s e.«at» e.report with ⟨h0, hrep⟩ | ⟨ti, m, hm, h0, hs, hrep⟩ |
      ⟨ti, m, hm, h0, hs, hrep⟩
  · rw [hrep] at hap ⊢
    have hT : ¬ Taken s e.report := fun hT => by
      obtain ⟨st, hout, hok⟩ := takenOn_ok hT (C5Frames.readState_zero h0) (fun hl => absurd h0 hl.1) he
      rw [hout] at hap
      exact putApplied_ne hA (hok.applied.symm.trans hap)
    rcases reportOn_refused_again (s := s) (t := e.«at») (g := none) (r := e.report) hT with
      ⟨code, w, hx⟩ | ⟨x, y, hx, hxt, hxr, -, hy, -, hyo⟩
    · rw [hx, out_fin] at hap
      exact absurd hap (spent_ne hA)
    · rw [hx, out_fin, report_noMember (s := x.1) (by rw [reportMember_same hxt hxr]; exact h0), hy, out_fin]
      exact hyo
  · rw [hrep] at hap ⊢
    have hT : ¬ Taken (memberStart s e.«at» ti m).s e.report := fun hT => by
      rw [member_applied he hm h0 hs hT] at hap
      exact putApplied_ne hA hap
    rcases reportOn_refused_again (s := (memberStart s e.«at» ti m).s) (t := e.«at») (g := some { place := m })
        (r := e.report) hT with ⟨code, w, hx⟩ | ⟨x, y, hx, hxt, hxr, -, hy, hyt, hyo⟩
    · have hx' : reportOn (memberStart s e.«at» ti m) e.report = reportOn.fin (memberStart s e.«at» ti m)
          (refuseSpent (memberStart s e.«at» ti m) e.report code w) := hx
      rw [hx', afterMember_refuseSpent] at hap
      exact absurd hap (spent_ne hA)
    · have hx' : reportOn (memberStart s e.«at» ti m) e.report = reportOn.fin (memberStart s e.«at» ti m) x := hx
      rw [hx', afterMember_fin s e.«at» ti m x hxt]
      show ∀ f ∈ (report { x.1 with tasks := s.tasks } e.«at» e.report).2, f.kind ≠ EffectOpen
      have hm1 : reportMember { x.1 with tasks := s.tasks } e.report = (ti, m) :=
        (reportMember_same (s := s) (s' := { x.1 with tasks := s.tasks }) rfl hxr).trans hm
      rw [report_member hm1 h0 hs]
      have hms : memberStart { x.1 with tasks := s.tasks } e.«at» ti m =
          { s := x.1, effects := [], «at» := e.«at», group := some { place := m } } := by
        have h1 : putTask s.tasks ti (memberView (s.tasks.getD ti default) m) = x.1.tasks := hxt.symm
        show ({ s := { x.1 with tasks := putTask s.tasks ti (memberView (s.tasks.getD ti default) m) },
                effects := [], «at» := e.«at», group := some { place := m } } : Stepping) = _
        rw [h1]
      have hy' : reportOn (memberStart { x.1 with tasks := s.tasks } e.«at» ti m) e.report =
          reportOn.fin (memberStart { x.1 with tasks := s.tasks } e.«at» ti m) y := by
        rw [hms]; exact hy
      rw [hy', afterMember_fin { x.1 with tasks := s.tasks } e.«at» ti m y (hyt.trans hxt)]
      exact hyo
  · rw [hrep] at hap ⊢
    by_cases hc : (decide (e.report.returnTo < 0) || e.report.serving == 0 || e.report.serving != s.generation ||
        e.report.generation != s.generation) = true
    · have hl : C5Frames.LateRead s e.report := by
        simp only [Bool.or_eq_true, decide_eq_true_eq, beq_iff_eq, bne_iff_ne, ne_eq] at hc
        unfold C5Frames.LateRead
        rcases hc with ((h1 | h2) | h3) | h4
        · exact Or.inl h1
        · exact Or.inr (Or.inl h2)
        · exact Or.inr (Or.inr (Or.inl h3))
        · exact Or.inr (Or.inr (Or.inr h4))
      rw [lateMember_reportOn (st := { s, effects := [], «at» := e.«at» }) (r := e.report) hl] at hap ⊢
      have hT : ¬ Taken s e.report := fun hT => by
        obtain ⟨st, hout, hok⟩ := takenOn_ok hT (C5Frames.readState_late hm hs hl) (fun _ => hl) he
        rw [hout] at hap
        exact putApplied_ne hA (hok.applied.symm.trans hap)
      rcases reportOn_refused_again (s := s) (t := e.«at») (g := none) (r := e.report) hT with
        ⟨code, w, hx⟩ | ⟨x, y, hx, hxt, hxr, hxg, hy, -, hyo⟩
      · rw [hx, out_fin] at hap
        exact absurd hap (spent_ne hA)
      · have hl' : C5Frames.LateRead x.1 e.report := by
          unfold C5Frames.LateRead
          rw [hxg]
          exact hl
        rw [hx, out_fin, report_late ((reportMember_same hxt hxr).trans hm) h0 (by rw [hxt]; exact hs),
          lateMember_reportOn (st := { s := x.1, effects := [], «at» := e.«at» }) (r := e.report) hl', hy, out_fin]
        exact hyo
    · have hc' := Bool.eq_false_iff.mpr hc
      by_cases hReview : lateMemberReview s (s.tasks.getD ti default) m e.report = true
      · have hL : ¬ C5Frames.LateRead s e.report := fun h => hc ((lateRead_guard s e.report).mpr h)
        rw [lateMember_review hm h0 hc' hReview] at hap ⊢
        have hT : ¬ Taken (memberStart s e.«at» ti m).s e.report := fun hT => by
          obtain ⟨st, hx, ho⟩ := lateMember_taken_ok he hm h0 hs hL hReview hT
          rw [hx] at hap
          exact putApplied_ne hA (ho.applied.symm.trans hap)
        rcases reportOn_refused_again_frame (t := e.«at») (g := some { place := m }) hT with
            ⟨code, w, hx⟩ | ⟨x, y, hx, hFrame, hy, hyt, hyo⟩
        · have hx' : reportOn (memberStart s e.«at» ti m) e.report = reportOn.fin (memberStart s e.«at» ti m)
              (refuseSpent (memberStart s e.«at» ti m) e.report code w) := hx
          rw [hx', afterMember_refuseSpent] at hap
          exact absurd hap (spent_ne hA)
        · have hxt : x.1.tasks = (memberStart s e.«at» ti m).s.tasks := by rw [hFrame]
          have hx' : reportOn (memberStart s e.«at» ti m) e.report = reportOn.fin (memberStart s e.«at» ti m) x := hx
          rw [hx', afterMember_fin s e.«at» ti m x hxt]
          let R := { x.1 with tasks := s.tasks }
          change ∀ f ∈ (report R e.«at» e.report).2, f.kind ≠ EffectOpen
          have hRuns : R.runs = s.runs := by
            change x.1.runs = s.runs
            rw [hFrame]
            rfl
          have hm1 : reportMember R e.report = (ti, m) :=
            (reportMember_same (s := s) (s' := R) (r := e.report) rfl hRuns).trans hm
          have hc1 :
              (decide (e.report.returnTo < 0) || e.report.serving == 0 || e.report.serving != R.generation ||
                e.report.generation != R.generation) = false := by
            unfold R
            rw [hFrame]
            exact hc'
          have hReview1 : lateMemberReview R (R.tasks.getD ti default) m e.report = true := by
            unfold R lateMemberReview lateReviewReport
            rw [hFrame]
            exact hReview
          rw [report_late hm1 h0 hs, lateMember_review hm1 h0 hc1 hReview1]
          have hms : memberStart R e.«at» ti m =
              { s := x.1, effects := [], «at» := e.«at», group := some { place := m } } := by
            let view := putTask s.tasks ti (memberView (s.tasks.getD ti default) m)
            change ({ s := { x.1 with tasks := view }, effects := [], «at» := e.«at», group := some { place := m } } :
              Stepping) = _
            have hxv : x.1.tasks = view := hxt
            have hstate : ({ x.1 with tasks := view } : State) = x.1 := by rw [← hxv]
            rw [hstate]
          have hy' : reportOn (memberStart R e.«at» ti m) e.report =
              reportOn.fin (memberStart R e.«at» ti m) y := by rw [hms]; exact hy
          rw [hy', afterMember_fin R e.«at» ti m y (hyt.trans hxt)]
          exact hyo
      · have hr : lateMemberReview s (s.tasks.getD ti default)
            (groupMember (s.tasks.getD ti default) e.report.role) e.report = false := by
          rw [reportMember_place hm h0]
          exact Bool.eq_false_iff.mpr hReview
        let S := (refuse { s, effects := [], «at» := e.«at» } 409 "HANDOFF_NO_RUN"
          (lateMemberRefusedWords s.issue (s.tasks.getD ti default).id e.report.role)).1
        rw [lateMember_refuse (st := { s, effects := [], «at» := e.«at» }) (r := e.report) (ti := ti) hc' hr]
        change ∀ f ∈ (report S e.«at» e.report).2, f.kind ≠ EffectOpen
        have hm1 : reportMember S e.report = (ti, m) :=
          (reportMember_same (s := s) (s' := S) (r := e.report) rfl rfl).trans hm
        rw [report_late hm1 h0 hs,
          lateMember_refuse (st := { s := S, effects := [], «at» := e.«at» }) (r := e.report) (ti := ti) hc' hr]
        exact noOpen_refuse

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
    { (default : LineStep) with
      phase := StepPhase, role := "checker", claim := "c", agent := "x", together := true } ]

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

def sameAt3 : State :=
  { sameAt2 with tasks := [memberView (sameAt2.tasks.getD 0 default) 3] }

/-- Task `a` held for its attestation at its group's first member: no member stands (`memberStanding`), so a member's
report is a late member's (`C5Frames.LateMember`). -/
def lateHeld : State :=
  { sameAt2 with
    tasks := [{ (default : Task) with
                id := "a", line := sameLine, «at» := 2, state := TaskRunning, wait := WaitAttestation }] }

/-- The first member's report is placed in the raw state even though the group's wait makes it late. -/
def lateReport : Report := by_ Tester "t" 1 "{}" VerdictPass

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

/-- An input `b`, its implementation at place 1, passed and not on main, standing at place 2. -/
def prInputTask : Task :=
  { (default : Task) with
    id := "b", «at» := 2, state := TaskPassed, passedHead := "hb",
    line := [ { (default : LineStep) with phase := Implementing, role := Implementer, claim := "j", implements := true },
              { (default : LineStep) with phase := Testing, role := Tester, claim := "u" } ] }

/-- Planning, then an attesting tester's step and a checker's step (places 2 and 3), joined where `joined`. -/
def prLine (joined : Bool) : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true },
    { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", together := joined } ]

/-- Task `a`, which needs `b`, at place 2 on `prLine joined`, both members' reports taken where joined: the tester
failed `b`'s attestation (entry 1) on head `h2`, the checker passed on `h2`. `b`'s start is owed at its place 2
(effect 9). The plan attests; the pull request's head is `h2`. -/
def prState (joined : Bool) : State :=
  { at_ 2 with
    attests := true,
    tasks := [{ (default : Task) with
                id := "a", line := prLine joined, «at» := 2, state := TaskRunning, needs := ["b"],
                groupTaken := if joined then [2, 3] else [] }, prInputTask],
    runs := [run 1 Planner "p" 1, run 2 Tester "t" 1, run 3 "checker" "c" 1],
    rows := [{ (default : Row) with
               task := "a", place := 2, role := Tester, claim := "t", commit := "h2", verdict := VerdictFail,
               completed := 150 },
             { (default : Row) with
               task := "a", place := 3, role := "checker", claim := "c", commit := "h2", verdict := VerdictPass,
               completed := 160 }],
    evidence := [{ (default : Attestation) with
                   task := "b", attester := "a", position := 2, verdict := VerdictFail, entry := 1 }],
    owed := [{ effect := 9, claim := "u", task := "b", place := 2, role := Tester, entry := 1 }],
    lastEffect := 9 }

/-- Task `a`'s own pull request's event, its head still `h2`. -/
def prOwnEvent : Event :=
  NewPullRequest 300 { (default : PullRequestEvent) with
    task := "a", own := true, pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2" } }

end C5Witness

open C5Witness

theorem merged_with_owed_counterexample :
    ((mergedWithOwed.tasks.getD 0 default).line.all
      (fun line => line.phase != Merging || !line.implements)) = true ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectMoot = true ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectTakeMerge = true ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectOweTask = false ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectJoin = false := by
  decide +kernel

theorem merge_take_cause_coverage :
    MergeTakeCause mergedWithOwed (step mergedWithOwed (NewReport 200 planner)).2 (owedAt 2 Merger "m") := by
  refine ⟨⟨((step mergedWithOwed (NewReport 200 planner)).2.getD 2 default), ?_, ?_, ?_, ?_, ?_⟩,
    mergedWithOwed.tasks.getD 0 default, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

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
    decide +kernel
  obtain ⟨-, o, -, -, -, g, hg, hk⟩ :=
    h mergedWithOwed (NewReport 200 planner)
      ((step mergedWithOwed (NewReport 200 planner)).2.getD 0 default) (by decide +kernel) (by decide +kernel)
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
  decide +kernel

theorem resend_opens_nothing_coverage :
    let first := step reentered (NewReport 200 staleTester)
    let second := step first.1 (NewReport 200 staleTester)
    first.1.owed = second.1.owed ∧
    (second.2.getD 0 default).owe.resent = true ∧
    kinds second.2 = [EffectOweEntry, EffectRefuse] := by
  decide +kernel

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
  decide +kernel

/-- A delivered event closes its owed task `delivered`, and a taken report closes its run's `advanced`. -/
theorem close_only_at_outcome_coverage :
    (step (owing (at_ 2) (owedAt 2 Implementer "i")) (NewDelivered 300 9)).2.any
      (fun f => f.kind == EffectClose && f.close.outcome == Core.Delivered) ∧
    (step (owing (at_ 1) (owedAt 1 Planner "p")) (NewReport 200 planner)).2.any
      (fun f => f.kind == EffectClose && f.close.outcome == Core.Advanced) := by
  decide +kernel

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
  decide +kernel

/-- Once the agent is free, an agent-available fact of the generation, or the start's work point,
closes the held start `started`. -/
theorem start_close_coverage :
    (step freed (NewAgentAvailable 300 3)).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.outcome == Core.Started) ∧
    (step freed startPoint).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.episode == 1 &&
        f.close.outcome == Core.Started) := by
  decide +kernel

/-- An agent-available fact of the generation that finds a held start stale moots it by its word: task `a` gone from
`waiting`, its start (episode 1) is mooted `task_withdrawn`. -/
theorem start_moot_coverage :
    (step { waiting with tasks := waiting.tasks.filter (·.id != "a") } (NewAgentAvailable 300 3)).2.any
      (fun f => f.kind == EffectMoot && f.moot.kind == "start" && f.moot.episode == 1 &&
        f.moot.by_ == Core.TaskWithdrawn) := by
  decide +kernel

/-- C5 (d) as stated before the port: every work point changes nothing. -/
def OldWorkPointClosesNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventWorkPoint → stepFn s e = (s, [])

/-- The held start's work point, once its agent is free, closes the start and owes its task. -/
theorem start_point_refutes_old_work_point_contract : ¬ OldWorkPointClosesNothing step := by
  intro h
  have hr := congrArg (fun r => r.2.length) (h freed startPoint rfl)
  exact absurd hr (by decide +kernel)


/-- An `AwaitAgent` whose agent is busy holds the start it is handed: one `await_agent` and exactly one `Open`, a
start's. -/
theorem await_agent_coverage :
    (kinds (step busyAt2 (NewAwaitAgent 300 implStart)).2) = [EffectAwaitAgent, EffectOpen] ∧
    ((step busyAt2 (NewAwaitAgent 300 implStart)).2.filter (·.kind == EffectOpen)).length = 1 := by
  decide +kernel

/-- An `AwaitAgent` whose agent is free owes the start at once: one `owe_task` from the agent's wait and exactly
one `Open`, its step obligation, with no wait left behind. -/
theorem await_agent_free_coverage :
    (kinds (step (at_ 2) (NewAwaitAgent 300 implStart)).2) = [EffectOweTask, EffectOpen] ∧
    ((step (at_ 2) (NewAwaitAgent 300 implStart)).2.filter (·.kind == EffectOpen)).length = 1 ∧
    ((step (at_ 2) (NewAwaitAgent 300 implStart)).2.getD 0 default).owe.fromAgentWait = true ∧
    (step (at_ 2) (NewAwaitAgent 300 implStart)).1.agentWaiters = [] := by
  decide +kernel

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
  decide +kernel

/-- A settle before a start ends a run of another generation, withdrawing as run end the task still owed for it,
and leaves nothing owed for it. -/
theorem run_end_coverage :
    (step overRun startingElsewhere).2.any (fun f => f.kind == EffectMoot && f.moot.by_ == Core.RunEnd) ∧
    (step overRun startingElsewhere).2.any (fun f => f.kind == EffectEndStep && f.step.result == ResultStopped &&
      f.step.entry == 1) ∧
    (step overRun startingElsewhere).1.owed = [] := by
  decide +kernel

/-- Task `a` at its owner's acceptance (place 2), after a reviewer's step and before its retro. -/
def signedA : Task :=
  { (default : Task) with
    id := "a", «at» := 2, state := TaskRunning,
    line := [ { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r" },
              { (default : LineStep) with
                phase := Accepting, role := Architect, claim := "L-1/architect", owner := true },
              { (default : LineStep) with phase := Retro, role := Implementer, claim := "i" } ] }

/-- `auditing`, with task `a` signed off at its acceptance (its acceptance's row completed, as the loader presents the
owner's sign-off) and owed its acceptance's step (episode 9), on a plan whose tree does not linger: the state a sign-off
taken while the tree lingered leaves, since the sign-off pass moves nothing while it lingers. -/
def reportSignedState : State :=
  { auditing with
    tasks := auditing.tasks ++ [signedA]
    runs := auditing.runs ++ [{ (default : Run) with
      task := "a", place := 2, role := Architect, claim := "L-1/architect", entry := 1, given := true }]
    rows := [{ (default : Row) with task := "a", place := 2, role := Architect, completed := 200 }]
    owed := [owedAt 2 Architect "L-1/architect" "a"]
    lastEffect := 9 }

/-- The auditor's pass of task `b`. -/
def auditorPassReport : Report := { auditorFail with key := "x-pass", verdict := VerdictPass }

/-- **A taken report moves a task its settle finds signed off** (INFRA-6532 S4): a taken report's settle is the
attestation settle, whose every round begins with the owner's sign-off pass (Go's `settleAttestations`,
`core/workflow/attest.go:1053-1061`, which `step.go:212, 227, 262` call). The auditor's taken pass of task `b` moves
task `a` on from its acceptance to its retro (place 3) and moots `a`'s owed acceptance step (episode 9). That entry of
`a` is a sign-off's (`C5Frames.SignOffEntry`), and no report entry, input return or wait for attestation names it
(`report_signed_off_unentered`), so `C5Frames.EnteredByEvent` reads `SignOffEntry` at a taken report. -/
theorem report_moves_signed_off :
    Taken reportSignedState auditorPassReport ∧
    ((step reportSignedState (NewReport 300 auditorPassReport)).1.tasks.getD 1 default).«at» = 3 ∧
    (step reportSignedState (NewReport 300 auditorPassReport)).2.any
      (fun f => f.kind == EffectMoot && f.moot.episode == 9) = true ∧
    C5Frames.SignOffEntry reportSignedState "a" 3 := by
  unfold C5Frames.SignOffEntry
  decide +kernel

/-- No entry a report names but the sign-off's enters task `a` at any place at `reportSignedState`: the report is task
`b`'s, and the plan does not attest. -/
theorem report_signed_off_unentered (p : Int64) :
    ¬ (C5Frames.ReportEntry reportSignedState auditorPassReport "a" p ∨
      C5Frames.InputReturnEntry reportSignedState "a" p ∨
      C5Frames.WaitingAttestationPlaceCandidate reportSignedState "a" p) := by
  have hb : (Case.task reportSignedState auditorPassReport).id = "b" := by decide +kernel
  rintro (⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩)
  · exact absurd (h.trans hb) (by decide)
  · exact absurd h (by decide)
  · exact absurd h (by decide)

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
  decide +kernel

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
  decide +kernel

/-- A member's report is read at the member's place (`report`, `memberStart`): `tester2`'s failure naming the group's
first member (place 2) is refused at the input, where the task stands at place 2 (rule 13: a return to a step not
before the report's site), and taken at the member's view, where the task stands at place 3. The step closes the
start still owed for `tester2`'s run (effect 9) as advanced. -/
theorem member_taken_at_view_witness :
    ¬ Taken sameAt2 sameFail ∧ Taken (memberStart sameAt2 200 0 3).s sameFail ∧
    (step sameAt2 (NewReport 200 sameFail)).2.any (fun f => f.kind == EffectClose &&
      f.close.kind == ObligationStep && f.close.episode == 9 && f.close.outcome == Core.Advanced) = true := by
  decide +kernel

/-- Where the task already stands at `tester2`, rule 9a reads that run even before projecting the member's view.
The failure names the planner's step, and the step closes episode 9 as advanced. -/
theorem member_taken_at_view_control :
    Taken sameAt3 sameFail1 ∧
    (step sameAt3 (NewReport 200 sameFail1)).2.any (fun f => f.kind == EffectClose &&
      f.close.kind == ObligationStep && f.close.episode == 9 && f.close.outcome == Core.Advanced) = true := by
  decide +kernel

/-- A late member's report the input takes (CHECK's condition (a) of 2026-12-20 16:57Z): task `a` waits for its
attestation, so no member stands and `report` sends the report to `lateMember`, which refuses it `HANDOFF_NO_RUN`; the
input takes it all the same, and its generation checks pass (`¬ LateRead`). So `TakenRead`'s late conjunct is not
vacuous: without it the obligations of a taken report would stand for a report the step refuses. -/
theorem late_member_taken_witness :
    Taken lateHeld lateReport ∧ C5Frames.LateMember lateHeld lateReport ∧
      ¬ C5Frames.LateRead lateHeld lateReport := by
  decide +kernel

/-- The control: the same report of the same group, its task waiting for nothing, is no late member's: its member
stands, and `report` reads it at the member's place. -/
theorem late_member_taken_control :
    memberStanding (sameAt2.tasks.getD 0 default) 2 = true ∧ ¬ C5Frames.LateMember sameAt2 lateReport := by
  decide +kernel

/-- `lateReport` naming no task and serving no run: `scopeTask` finds task `a` by its claim's run. -/
def lateUnservedReport : Report := { lateReport with serving := 0, task := "" }

/-- A late member's report the input takes that serves no run (`C5Frames.taken_late_read`'s first case): rule 3 passes
a report that serves no run and names no task of the record, so the input takes it, and `lateMember` reads it as
`reportOn` does (`LateRead`). -/
theorem late_member_unserved_witness :
    Taken lateHeld lateUnservedReport ∧ C5Frames.LateMember lateHeld lateUnservedReport ∧
      C5Frames.LateRead lateHeld lateUnservedReport := by
  decide +kernel

/-- The control: the same late member's report serving its run (`lateReport`, serving 3), which the input takes too:
its generation checks pass, so `LateRead` fails and `taken_late_read` reads `False ↔ False`. -/
theorem late_member_unserved_control :
    Taken lateHeld lateReport ∧ C5Frames.LateMember lateHeld lateReport ∧
      ¬ C5Frames.LateRead lateHeld lateReport ∧ lateReport.serving ≠ 0 := by
  decide +kernel

/-- CHECK's ruling of 2026-12-20 18:59Z (`C5Frames.EnteredByEvent`'s pull request case reads `InputReturnEntry`):
task `a`'s own pull request's event settles `a`'s group (`pullRequestEvent` → `settleGroup`, Go `held.go:22-29`,
`group.go:541`), the tester's failure of `b`'s attestation returns `b` to its last implementation
(`returnGroupAttested` → `returnFailedInput` → `returnInput`, Go `group.go:845-874`, `attest.go:899-922`), and that
return moots `b`'s start owed at place 2 (effect 9), no longer wanted. The event names `a`, so no pull request place
candidate enters `b`; `b`'s return is an `InputReturnEntry`. -/
theorem pull_request_input_return_witness :
    grouped ((prState true).tasks.getD 0 default) = true ∧
    (step (prState true) prOwnEvent).2.any (fun f => f.kind == EffectMoot && f.moot.episode == 9 &&
      f.moot.by_ == Core.NoLongerWanted) = true ∧
    (∀ q, ¬ C5Frames.PullRequestPlaceCandidate (prState true) prOwnEvent.pullRequest "b" q) ∧
    C5Frames.InputReturnEntry (prState true) "b" 1 := by
  refine ⟨by decide +kernel, by decide +kernel, fun q h => absurd h.2.2.1 (by decide +kernel), rfl, prInputTask,
    by simp [prState], rfl, by decide +kernel⟩

/-- The control: the same steps unjoined, so `a` stands in no group; its own pull request's event settles no group,
returns no input and moots no start. -/
theorem pull_request_input_return_control :
    grouped ((prState false).tasks.getD 0 default) = false ∧
    (step (prState false) prOwnEvent).2.all (fun f => !(f.kind == EffectMoot && f.moot.episode == 9)) = true := by
  decide +kernel

/-- Two members of one agent take turns: the tester's pass, which the group takes, frees agent `x`, and the checker's
held start (episode 5) starts in the same step (`startWaitingMembers`), at a report. -/
theorem member_start_at_report_witness :
    (step turnHeld (NewReport 200 testerPass)).2.any (fun f => f.kind == EffectClose && f.close.kind == "start" &&
      f.close.episode == 5 && f.close.outcome == Core.Started) = true := by
  decide +kernel

/-- The control: the checker's agent `y` works task `z`'s step, so its held start stays held. -/
theorem member_start_at_report_control :
    (step turnBusy (NewReport 200 testerPass)).2.any (fun f => f.kind == EffectClose && f.close.kind == "start" &&
      f.close.episode == 5 && f.close.outcome == Core.Started) = false := by
  decide +kernel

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
/-- info: 'Workflow.late_member_unserved_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms late_member_unserved_witness
/-- info: 'Workflow.late_member_unserved_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms late_member_unserved_control
/-- info: 'Workflow.pull_request_input_return_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pull_request_input_return_witness
/-- info: 'Workflow.pull_request_input_return_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pull_request_input_return_control
/-- info: 'Workflow.member_start_at_report_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_start_at_report_witness
/-- info: 'Workflow.member_start_at_report_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_start_at_report_control
/-- info: 'Workflow.group_again_earlier_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms group_again_earlier_witness
/-- info: 'Workflow.group_again_earlier_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms group_again_earlier_control
/-- info: 'Workflow.report_moves_signed_off' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_moves_signed_off
/-- info: 'Workflow.report_signed_off_unentered' depends on axioms: [propext] -/
#guard_msgs in #print axioms report_signed_off_unentered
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
/-- info: 'Workflow.Ok.settleSignOffs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.settleSignOffs
/-- info: 'Workflow.Ok.settleAttestations' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.settleAttestations
/-- info: 'Workflow.good_signOff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms good_signOff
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
