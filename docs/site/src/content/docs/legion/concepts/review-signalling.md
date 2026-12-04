---
title: Review signalling
description: Review signalling.
sidebar:
  order: 10
---
<span id="review-signalling"></span>

Legion uses GitHub's own review mechanisms rather than labels:

- The **reviewer** submits a GitHub review: an approval of the head by its commit, or changes
  requested. A plain comment decides nothing, and the architect is told the round is stuck. The
  daemon hears of a review from GitHub's webhook, and it also reads the pull request's reviews
  with the implement App at its own start and after every handoff of the issue, so a review whose
  webhook never arrived still counts at the next of those reads. Either way the newest deciding
  review counts, and counts once: a review
  the daemon already applied, by webhook or by read, decides nothing again. A review submitted while
  no round is open (the work is being implemented or tested) decides no later round when the daemon
  reads it before the next round opens. One it first hears of after that round opened can still
  decide it, as a webhook delivered late can. The reviewer names the head it read in its review's
  Legion footer, and its review decides the round only when that head is the pull request's current
  head: GitHub rewrites a review's `commit_id` to the current head, so the footer is the review's
  own word for the code it read, and a person's review, which carries no footer, decides by its
  webhook alone. A person's approval ends the round only once the reviewer has completed its round:
  an agent can approve on a person's account, so until the completion a review the reviewer
  submits decides the round instead. An approval counts for the head it names and no
  other, since any push may change code, and a push on its way from that head leaves the approval
  undecided until the new head arrives; anything else sets it aside, and only an approval of the
  head itself or a request for changes ends the round. An approval does not end it on its own:
  the round ends once the record reaches the approved head and GitHub reports that head one the
  issue may advance on. A head GitHub holds blocked leaves the issue in `reviewing` while a check of
  it runs, while GitHub has not computed whether it merges, and while GitHub holds a review request
  open; once it is mergeable, nothing of it runs, its own checks have concluded and no review is
  asked for, the approval ends the round and the merger's merge answers the blocked state.
- **CI** on the pull request's head is information, not a verdict. When GitHub's checks settle, the
  daemon names every check GitHub reported, with the conclusion GitHub gave it, and judges none of
  them: it sends one message each to the architect that owns the issue, the worker of the issue's
  current phase and, before `merging`, the implementer whose code the checks ran on, and moves the
  issue nowhere; in `merging` the merge and what breaks it are the merger's. The
  message names the head's commit statuses too, each with its state: Dispatch reads them from
  GitHub for each open head where its GitHub App holds Commit statuses, since GitHub's status event
  names no pull request. A red is for those roles to decide on — re-run a check that failed on
  itself, fix code that is at fault, or wait — and for GitHub to hold the merge over, under the base
  branch's own required checks, which Legion reads only to decide whether a conflicting head needs
  its merge forward now (below), and never re-implements. The reviewer reads the
  head's checks on GitHub itself before it approves, and the architect before it accepts; those
  reads are the ones that decide anything. Two settlements of the same head that name the same
  checks tell nobody twice, and a lingering tree is told nothing at all.
- **A head that conflicts with its base** moves no phase. GitHub computes no merge ref for such a
  head and runs no check on it. The daemon reads the pull request's mergeability twice, at least a
  minute apart, since a read made while GitHub is still computing can be stale. It acts only on a
  conflict both reads report, and only when the next step needs a mergeable head. That is so in
  four cases. The issue stands in `merging`. A check the base requires has no green result on the
  head. The base requires a pull request to be current with it. The daemon could not read the
  base's rules, which it reads (rulesets and branch protection) only on a conflicting read.
  None of the last three stops a testing or review round in progress: the daemon records the
  conflict, and the move into `testing` or `reviewing` withdraws a merge-forward request the
  implementer was sent before it. A reviewer that completes at the conflicting head with no
  review that decides the round has handed off its technical review, which approves neither head.
  After GitHub confirms that no check is running, the daemon requests the merge if it cannot read
  the base rules or a required check has no result at the head. It does not advance the issue.
  If a decisive read needs no merge, the daemon tells the architect that the round is undecided.
  If no read decides, the first entry sweep at or after 30 minutes tells the architect once.
  When no merge is needed, the task goes on at that head. Approval ends the review round.
  If no merge request is open, the daemon tells the phase's worker or owning architect about
  the conflict once per credited launch. It can retry a first delivery with no named holder.
  Where every step of the task has run, in `retro` or in `accepting`
  with no step of its task after the acceptance, the merge comes next, so the conflict waits there
  whatever the base requires, and the daemon acts once the issue enters `merging`.
  When it acts, the issue keeps its phase and takes no admission slot for the merge. Before
  `merging` the implementer is asked on its role topic to merge the base forward in the issue
  workspace and push, with no handoff and no completion for it, and the reviewer holding the phase
  is told to stop writing the workspace and not to complete its phase at the old
  head, and keeps its turn, its background jobs, its process and its session. In `merging` the
  merger is asked: the merge is its own, and it resolves the conflict itself. Each launch of the
  merger is told the merge forward it owes one time, a launch that comes up in `merging` and the
  launch that is up when the issue moves back into `merging` after its message ended outside
  `merging` alike. The architect is told once with a `checks-red` notice naming the phase the
  issue stays in and the role asked. In `implementing` only the implementer is told. A parent
  that waits in `awaiting_children` is asked nothing, and once it is back in a phase this rule
  reads it as any other issue.
  When the merge lands, the phase's worker is told both heads and goes on at the new one, and a
  completion of the phase the issue stands in that names the replaced head, or that names no head,
  is refused (`HANDOFF_HEAD_MERGED_FORWARD`) and is made again at the new head; a completion of a
  phase the issue has already left is recorded or refused as the next item says. A merge forward after the reviewer's
  approval asks no new review: in `accepting` the architect reads the head the merge left and signs
  it off, and in `merging` the merger merges that head once the checks the repository requires
  pass. A reviewer step still to come reviews the new head when it runs.
- **A completion behind its phase entry.** A move the role's completion did not make — a
  reviewer's own request for changes, which ends the round before the reviewer completes — keeps that role's
  turn, its background jobs, its process and its session. Only the entry of the phase the issue
  moves to is raised, so a completion the role sends for the phase it lost still names the entry
  that phase gave it. Where another role works the phase the issue stands at, the daemon records
  the first such completion, which moves nothing, unless that entry was raised before the issue's
  last wait for its children, and refuses a later one with `HANDOFF_NOT_CURRENT_PHASE`. An issue
  on the backlog, closed, at `admitted`, in `awaiting_children` or under any other hold refuses
  even the first. Two holds are the exception: a parent held for its children and a stopped task
  are read at the phase they stand at (`record.StandsAt`), and a stopped task with plan rows
  refuses the report of the step its stop ended (`TASK_STOPPED`).
  `HANDOFF_STALE_ENTRY` comes once the issue has handed that role the phase again, and only
  while the issue stands in that phase. A completion of another entry than the role's phases row
  names, from a role whose phase the issue is no longer in, is answered
  `HANDOFF_NOT_CURRENT_PHASE` as well, before anything is recorded: the task of that entry was
  queued for the phase the issue has left, so the daemon drops it unsent and owes the claim none.
  One completion behind its entry goes on all the same: a verdict on the head the record holds,
  of a phase that ends with the role's own handoff record. The phase was entered again at that
  head, so the work the new entry's task asks for is the work that completion reports; taking it
  moves the issue on, so the same completion sent again, or one naming a newer record, is
  answered `HANDOFF_NOT_CURRENT_PHASE`. A completion at another commit is refused; so is one that
  names no commit, and so is any while the record holds no pull request for the issue. A
  completion is refused whatever head it names when the entry the phase stands on was raised by a
  move back, which asks for that phase's work to be done again.
- **An implementer that completes with no pull request** is refused (`HANDOFF_NO_PULL_REQUEST`)
  until one is open on its branch, and the daemon's read of that issue tells its architect
  `pull-request-missing`, once per handoff commit, so an issue never waits in `implementing`
  unnoticed.
- **Review threads** close one by one, and only once the thread's opener (or, for a thread a bot
  opened, Legion's reviewer, or the implementer on a task with no reviewer step) accepts the reply.
- One limit flags a loop: after `review_round_cap` counted rounds (three by default) the daemon
  posts a message on the issue and tells the architect; it stops no worker.
  It says so once for each value the cap holds, not on every round past it: a cap raised in
  `legion.yaml` tells again at its new number, a lowered one tells once on the next counted round,
  and a new generation tells again from its own first crossing.
  At the round cap the architect decides, in the turn the notice wakes, whether to narrow the next
  rounds, split work
  off (into a sibling child, or, on a root, an ask whether the rest needs an issue of its own), or
  let converging rounds run, and posts that decision on the issue. Only a review that requests
  changes counts a round: a tester's fail and a move back by a worker or the architect count none.
  A request for changes made while the daemon's request to merge the base forward onto the
  current head is open and not withdrawn is a conflict round, which `review_round_cap` does not
  count: the implementer answers that request with a forward merge, which no reviewer asked for.
  A request for changes at a head that only conflicts with its base, with no such request open,
  counts as any other. The cap's message names both numbers, the rounds counted and the conflict
  rounds left out.
- Each move back is counted by its kind, as the pair `<from>-<to>` of the phase it leaves
  and the phase it goes to — `testing-implementing`, `reviewing-implementing`, `merging-implementing`,
  or any other of the 28 moves back a task's line can make, such as `testing-reviewing` on a
  task whose reviewer step comes before its tester step —
  beside the round count.
  The move back from `step`, the phase a role the deployment defines runs as
  (`step-implementing`), is one no task of this release makes:
  `register_plan` and `default_steps` take Legion's roles alone.
  A move made while the daemon's request to merge the base forward onto
  the current head is open and not withdrawn raises no pair; a move at a head that only conflicts
  with its base raises its pair as any other.
  `GET /legion/v1/state` serves the counts as `workers.implementer.backwardMoves`, left out for an
  issue that has had no move back.
- **Hooks** put a deployment's own words in front of the workers on a move back. A hook is an
  entry of `hooks:` in [legion.yaml](/legion/legion/running-legion/#legionyaml): the moves it
  selects, how many of them fire it, the roles it writes to, and the words. A move back the hook
  selects fires it when the counts of the moves it selects, added up, are then a whole multiple
  of that number; a move back made while the daemon's request to merge the base forward onto the
  current head is open and not withdrawn fires none, and a move at a head that only conflicts with
  its base fires as any other. The daemon
  writes the words to each role the hook names, between its own
  header — the hook and the move — and its own counts of the moves back, and posts
  `Legion hook <name> fired at <N> moves back: <from> to <to>. Prompted: <role>, <role>.` on the
  issue. It gates nothing: the phase the move opened starts its worker whether a hook fired or
  not, and a role that reads the words answers in its own turn. A deployment that writes no
  `hooks:` key runs one shipped hook, which prompts the implementer, the tester and the reviewer
  every fifth move back of any kind to say what is in their way.

