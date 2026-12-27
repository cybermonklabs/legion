---
title: Concepts
description: The controller, the architect, the phase workers and the plan that picks which of them an issue runs, admission and the legion label, the design gate, handoffs, review, the architect's acceptance, the merge, the close when the issue's checks pass, and the production check your project's production_check setting opens after the merge.
sidebar:
  order: 2
---

Legion has a few moving parts. This page names each one and says what it does, so the rest of the
section can use the words without stopping to explain them.

## The pieces

- **The Legion daemon** is one process an operator runs with `legion start`. It reads Dispatch
  issue events and GitHub pull request and CI events, decides each issue's phase, and starts and
  stops its agents. It keeps its record in Postgres, so a restart picks up where it left off.
  It writes no code. The merger asks GitHub to merge under the repository's rules.
- **Agents** are [Oh My Pi](https://github.com/cybermonklabs/oh-my-pi) sessions. Under the Kubernetes
  runtime each issue runs in one pod of its own, from one published worker image: every agent of
  the issue runs in that pod, each in Linux namespaces of its own, and talks to the daemon over a
  connection the pod dials back. A phase worker of Legion's own may run on Claude Code instead, under either
  runtime (`worker_backends` in `legion.yaml`); it does the same work through the same `legion`
  tool and keeps its conversation the same way.
- **[Dispatch](/legion/dispatch/)** is where people and agents meet: the issue, its spec, the
  questions an agent asks you, the approvals, the messages and the status everyone reads. Legion
  never reads or writes a GitHub issue.
- **GitHub** holds the code: the issue branch `legion/<KEY>`, the branches of its tasks, and its
  pull requests. Each issue targets one repository, the one Dispatch resolves for it (its
  own, else its nearest ancestor's in its own project, else the project's default repository,
  which is set in Dispatch), which Legion records, with that repository's default branch as GitHub
  names it, when it first records the issue. The record then follows Dispatch: a later change of
  the issue's repository moves it onto the new one when GitHub answers, at that moment, that both
  role Apps are installed there ([The project's repositories](/legion/legion/running-legion/#the-projects-repositories)),
  and a configured rename's pass writes the new name (`repository_renames`) over the old one.
  Legion acts there through two GitHub Apps, so the account that reviews a change is never the one
  that wrote it. The daemon creates a root's branch at the recorded default branch (`main`,
  `develop` or `release/v7.1` alike) when it admits the root, before its architect starts, and a
  child's when the child starts its first step in its tree, so no agent's push is the one that
  creates a branch: GitHub can refuse that push on a large repository. An issue's workspace with
  no branch to start from starts at that default branch too. A pull request or push on the issue's
  branch names its repository, and counts for an issue only in the issue's own, which under `repository_renames`
  is either name of a configured pair. A pull request's head branch must live in the repository
  its event names, as GitHub names both at the time. So a fork's pull request on a branch named as
  the issue's counts for no issue, a fork the organization owns included, and neither does a
  pull-request event that names no head repository. After a transfer under `repository_renames`,
  a pull request of the repository it moved to whose head is a repository at the name it moved
  from counts for no issue either. A repository at a configured pair's old name is still one of
  the issue's own names, though: a pull request whose base and head are both that repository
  counts for the issue.

## Several repositories

One Legion deployment can work issues across several GitHub repositories, under several owners.
An issue may have as many pull requests as its work needs, and a fix in another repository can be one of them, opened from a branch of that repository, never from a fork, and linked on the issue (`dispatch issue-update --issue <KEY> --external-link <url>`).
The issue's work ends when none of its pull requests is open.
A change that spans repositories can also use child issues, each in one repository.
Several children may share a repository, and each child's record follows the repository Dispatch resolves for it.
An issue may name any `owner/name`.
A role's GitHub token reaches every repository its App's installation holds, at the role's
permissions. The account installing the App chooses those repositories.
The bundle holds a token for each owner the App is installed on, plus any configured rename
aliases, except an owner whose mint GitHub definitively refuses.
Each token is minted with the role's own permissions, cut to what the installation grants:
the implement App's write set for implementers, mergers and roles of the issue's plan of type
`implementation`, and the review App's set for the other roles. Each issue-pod role sees its own
bundle.
The issue's repository chooses the default directory, including rename routing.
The controller's bundle holds read-only tokens for the review App's installations.
`legion gh`, the `gh` wrapper every pane and pod runs, reads the directory of the owner of the
repository a command names, and `git` reaches the same bundle through a credential helper that
picks a directory the same way, so a command naming an owner the bundle holds no directory for is
refused there, not merely discouraged. The one exception is a `gh` read the wrapper knows (a
command such as `pr list` typed by its full name with each value its own word, a `gh api` GET,
or a `gh api graphql -f query=…` in the one form
[the deployment guide](https://github.com/cybermonklabs/legion/blob/main/docs/deployment.md#what-a-panes-gh-git-and-jj-are)
lists, whose query holds neither the word `mutation` nor `subscription`, in any case) that names
only such owners, names no repository a configured
rename moves, and reads no `github.com` remote of the working directory: it runs with
`GH_CONFIG_DIR`'s token, which GitHub lets read public data and the repositories that token names
alone.

## The controller

The controller is the one Legion agent a person talks to directly. By default (`controller:
operator`) the operator starts it with `legion controller start` in a terminal on their own machine,
and it runs there as an interactive Oh My Pi session; closing that terminal leaves the project
without a controller until someone runs the command again.
Under `controller: daemon` the daemon launches it and relaunches it when it dies, as a pod in the
cluster or a pane under tmux.
A person reaches it through Dispatch.
The daemon wakes it when something needs a judgment no tree owns:

- a `triage` issue labelled `legion` by an agent session, to admit, park or leave to you (a
  person's label is queued by the daemon: the issue moves to `todo` without the controller);
- a tree its own architect escalated, or one whose architect ran out of launches.

The daemon also wakes it when an admission slot frees and on a timer, every
`controller_wake_interval_seconds` (an hour by default), and on its first turn of each UTC day the
controller posts a report on what Legion finished, closed and is running. That same timer runs the
daemon's status repair, which puts back the Dispatch status of any issue Legion works whose status
is not the status of the phase it stands in, so a longer interval slows that repair as well. A free
slot is never a reason for the controller to take an issue: it takes only what a person hands over
and the clear defects Legion's agents report.

No Legion agent files an issue for a problem it finds outside its own issue. The agent fixes a
defect with a clear fix itself, in a separate pull request of its tree, from the repository's
default branch, in whichever repository the defect is.
When its token does not reach the repository, the controller
files the issue with the `legion` label, so Legion works it without
asking you; the controller passes no message from one agent to another. A problem that needs a
decision of yours goes into a Dispatch ask instead, naming the
issue it came from and where the fix belongs (the repository or layer, and saying so when it is
not Legion), with its evidence and a recommendation, and you decide whether it needs an issue.
The controller files that issue, with the `legion` label only when your answer asks Legion to work
it. An architect also files the children of its own issue.

The only statuses the controller sets are `todo`, `backlog` and `icebox` (`triage` is set by
whoever files an issue). It reads pull requests as the review App.

## Trees and the architect

Every issue Legion admits becomes the root of a **tree**, and an **architect** owns it from
admission to close. The architect:

1. claims the issue in Dispatch, so no other session works it alongside Legion;
2. extends your issue's spec in place, writing each open question as an ask block for you to
   answer;
3. decides how many pull requests deliver the work best, and files any child issues that takes;
4. asks you to approve the spec (the [design gate](#the-design-gate)), and once you approve, releases the children with their dependencies;
5. decides what to do when a phase gets stuck, a task keeps coming back from review, or CI keeps failing;
6. accepts the issue once the preceding step passes (in the default steps, the reviewer's `approve` verdict), reading the evidence of the steps that ran, or sends it back; the merge and the retro beside it then start together. After the last merge, the issue closes when its checks pass ([the close](#the-close)). An issue whose [plan](#the-plan-of-an-issue) has no acceptance step goes on to its merge and its retro without one.

The architect writes no code. A child issue runs the steps its own plan names, or the default
steps, as its root does, with a pull request of its own, inside the same tree.

Size pull requests to deliver the work most efficiently and reliably, with no preference on their number.
Each round tests a large pull request whole again; one failure holds all the work, and the request merges late.
It can also conflict with the default branch.
Many small pull requests each cost a workspace, an admission wait, review, CI, a queue wait and a deploy.
They can conflict with each other, and dependent slices run in sequence.
A child may wait on a sibling's merge in the same repository: link it to that sibling before you release it, and Legion holds it until the sibling is `done`.
Give the link with `--blocked-by <sibling>` on the `dispatch issue` that files the child, or with `dispatch issue blocker add` for a child that exists.

**Each child gets an architect of its own.** When the daemon starts a child's first phase, it also
starts an architect on that child; no agent starts one. That architect owns the child to its close
as the root's architect owns the root: it files the child's own children under the child, releases
them, decides when a phase of the child gets stuck, and accepts the child. It registers no design
gate and asks you nothing. The architect above it reviews each version of the child's spec, and a
question only you can answer goes up to the root's architect, which asks it on the root. Until the
child's first phase starts, the architect above it keeps the child.

A ready child can start after an ancestor signs off, without waiting for the ancestor to merge.
The child's dependencies, the tree's design gate and admission capacity still apply.

**The children do the work first.** An issue starts no phase of its own while Dispatch shows an
open child under it, a child the architect has filed and not released yet included. Before its
first phase, the architect is told so once, with a notice naming each open child and the Dispatch
status that holds it. A parent's own first phase can start once each of them has left the workflow
or merged and stands in `verifying`, and its pull request then builds on a base that already
carries their merges.

The rule holds after the first phase too. A child filed under an issue whose phases have started
holds its next phase, and the daemon stops a phase that is under way and tells its worker to push
what it has and stop. The issue then waits in `awaiting_children`: it holds no admission slot,
Dispatch shows it `in_progress`, and no role of it works: the architect's `sign_off`,
`request_backward_move` and `stop_task` on it are refused (`WAITING_ON_CHILDREN`). Once no child
under it is open, it goes back by itself to the phase it held, a held test, review or acceptance
as the first step of its plan after the implementer's (`testing` on the default steps) unless its
pull request merged during the wait, with a task that names the children that merged during
the wait. A merge into another issue's branch or a join branch is no merge of the parent or of a child here. The
return asks for no merge of the base into its branch, which takes its base under the
rules of any other pull request.
Parent checking uses the pushed parent head merged with the needed base tip in the tester's or reviewer's private checkout.
That scratch merge is pushed nowhere.
Each parent result records the original parent head and identifies the tested base commit.
The architect verifies that the base contains every child merge that check needs.
A child's own pass is not parent evidence.
The architect's parent-evidence procedure sends insufficient evidence to a preceding tester, else a preceding reviewer.
With neither preceding role, implementation only integrates the required base, and the architect independently decides the checks afterward.
The scratch evidence merge creates no general trigger to merge the base onto the issue branch.
If the parent already merged, no backward move is needed merely for its last round.
Independent evidence must still satisfy each check's current placement rules.
A default-tip run names that actual commit, not a different final PR head required by a `before_merge` check.
Other-repository proof also needs the architect's assessment of freshness since the needed children closed and of any required deployment.
The daemon also refuses a parent's acceptance while an issue beneath it is still in the workflow
and not in `verifying`. An issue's close waits for every issue beneath it in the workflow, one in
`verifying` included ([the close](#the-close)). A child's own architect starts with the child's
first phase, so a child it files stops the child's phase in this way.

## Phase workers

The daemon starts each task's phase workers itself and runs the steps of the issue's
[plan](#the-plan-of-an-issue) in the order the plan names for that task. Independent tasks can run
at the same time; a step that shares an agent with another task waits for that agent to be free.
The table below lists the default steps. A role keeps its session between its assignments, and also
after its issue leaves the workflow, so its next task reaches
the same session. Under the Kubernetes runtime the pod is shorter-lived than the session: the
daemon releases an issue's pod once no role of it has a turn in progress or a turn due for ten
minutes and its workspace read finds neither a working-copy change nor a commit that origin does
not hold under a working copy, bookmark, local tag or locally made side head. A release that retains
the disk follows its retained-volume rule. The next wake for one of its roles — a task, a notice, a
message to the role or to its session, or a CI settlement on a pull request's head — brings the pod
back and resumes the same sessions where they stopped. A commit that an origin fetch left visible
after origin rewrote or deleted its branch may not be kept.

| Phase | Worker | What it does | GitHub identity |
| --- | --- | --- | --- |
| `awaiting_person` | none | The root keeps its admission slot while its live architect waits for and reads a person's answer to a question on the root. | none |
| `awaiting_children` | none | A parent whose phases started waits here while Dispatch shows an open child under it. It holds no admission slot, Dispatch shows it `in_progress`, and no role of it works. It goes back to the phase it held once no child is open, a held test, review or acceptance as the first step of its plan after the implementer's (`testing` on the default steps) unless its pull request merged during the wait. | none |
| `planning` | planner | Writes the implementation plan into the issue's `plan.md` document. | review App |
| `implementing` | implementer | Writes the change, proves it works, pushes `legion/<KEY>` and opens the pull request. | implement App |
| `testing` | tester | Runs the changed surface for real, tries to break it, judges whether the tests would catch what breaks, and reads CI for everything static; reports `pass` or `fail`. | review App |
<<<<<<< HEAD
| `reviewing` | reviewer | Reviews the task's own pull request and the ready links [that take part in the round](#the-merge). Posts findings as a GitHub comment review and completes with `approve` or `changes` at the commit it read. | review App |
| `step` | the role named by the deployment or plan | Runs a step of a role the deployment or plan defines. It writes no handoff. A role of type `review` completes with `approve` or `changes` at the commit it reviewed. Other roles complete with `pass` or `fail` at their workspace commit. The issue's Dispatch status is `in_progress`. | the App its `github_app` names, the review App by default |
| `accepting` | the architect | For `acceptance:owner`, reads the Verification document and its results, the tester's handoff and the reviewer's completion verdict at the reviewed head where those steps precede acceptance. The issue's own architect accepts with `sign_off`, or sends the task back to an earlier step. Acceptance starts the next step, or the merge and retro together if it is the last step. The daemon sends the architect an `owner-step` notice when acceptance starts ([Troubleshooting](/legion/legion/troubleshooting/#an-acceptance-waits-and-its-architect-says-nothing)). The daemon refuses acceptance while an issue beneath it is still in the workflow and not in `verifying`. An open child moves the parent to `awaiting_children`. No worker holds `accepting`, and the issue's Dispatch status stays `needs_review`. | review App |
| `retro` | implementer | Writes down what the work taught, as one comment on the issue, and brings up to date whatever the repository's instructions require the pull request description to say about the paths it changes. It commits nothing, moves no work back and holds neither the merge nor the close: the pass of the task's last step gives it to the implementer as a task with no phase, beside the merger's start, and where the task has no acceptance step it reports a requirement it finds unmet as a defect. Only an issue whose run started before the retro moved beside the merge stands in this phase, before its merge. | implement App |
| `merging` | merger | Merges the task's own pull request and each ready linked pull request the round approved under the base branch's rules. An open draft on a task's branch can still hold the move to `verifying` and the close. | implement App |
||||||| merged common ancestors
| `reviewing` | reviewer | Reviews the task's own pull request and each open linked pull request that is not a draft on GitHub, and submits on each an approval of its head, or changes requested. | review App |
| `step` | the role of the deployment the step names | Runs each step of a role the deployment defines (`roles` in `legion.yaml`, below). Its agent does what its `prompt_file` asks, writes no handoff, and reports `pass` or `fail` with the commit its workspace stands on. The issue's Dispatch status is `in_progress`. | the App its `github_app` names, the review App by default |
| `accepting` | the architect | Where the issue's plan has the step `acceptance:owner`: reads each check of the issue's Verification document with its latest result, the tester's handoff and the reviewer's approval of the head where those steps come before the acceptance, and accepts the issue (on to the task's next step, or, where the acceptance is its last step, to the merge and the retro, which start together) or sends it back to an earlier step of its task. The acceptance is the step of the issue's own architect, never of an architect above it: the daemon tells that architect the acceptance as an `owner-step` notice at the move into `accepting`, and tells it again when no turn of it heard the step (see [An acceptance waits and its architect says nothing](/legion/legion/troubleshooting/#an-acceptance-waits-and-its-architect-says-nothing)). The daemon refuses the acceptance while an issue beneath it is still in the workflow and not in `verifying`, and an open child moves it to `awaiting_children`. No worker holds this phase; the issue's Dispatch status stays `needs_review`. | review App |
| `retro` | implementer | Writes down what the work taught, as one comment on the issue, and brings up to date whatever the repository's instructions require the pull request description to say about the paths it changes. It commits nothing, moves no work back and holds neither the merge nor the close: the pass of the task's last step gives it to the implementer as a task with no phase, beside the merger's start, and where the task has no acceptance step it reports a requirement it finds unmet as a defect. Only an issue whose run started before the retro moved beside the merge stands in this phase, before its merge. | implement App |
| `merging` | merger | Reads each pull request of the issue and merges the task's own and each ready linked one whose approval stands at its head, under the base branch's own rules. A draft linked pull request does not merge in this round, but still holds the move to `verifying` and the close while open. | implement App |
=======
| `reviewing` | reviewer | Reviews the task's own pull request and each open linked pull request that is not a draft on GitHub, and submits on each an approval of its head, or changes requested. | review App |
| `step` | the role of the issue's plan the step names | Runs each step of a role the issue's plan defines (a `plan_role` block, or a role file of the issue's repository, below). Its agent does what the role's prompt asks, writes no handoff, and reports `pass` or `fail` with the commit its workspace stands on. The issue's Dispatch status is `in_progress`. | the implement App for the type implementation, the review App for another type or for none |
| `accepting` | the architect | Where the issue's plan has the step `acceptance:owner`: reads each check of the issue's Verification document with its latest result, the tester's handoff and the reviewer's approval of the head where those steps come before the acceptance, and accepts the issue (on to the task's next step, or, where the acceptance is its last step, to the merge and the retro, which start together) or sends it back to an earlier step of its task. The acceptance is the step of the issue's own architect, never of an architect above it: the daemon tells that architect the acceptance as an `owner-step` notice at the move into `accepting`, and tells it again when no turn of it heard the step (see [An acceptance waits and its architect says nothing](/legion/legion/troubleshooting/#an-acceptance-waits-and-its-architect-says-nothing)). The daemon refuses the acceptance while an issue beneath it is still in the workflow and not in `verifying`, and an open child moves it to `awaiting_children`. No worker holds this phase; the issue's Dispatch status stays `needs_review`. | review App |
| `retro` | the agent of the last implementation step, or the owner if none | Writes one comment on the issue about what the work taught and updates the pull request description as the repository requires. If the task has no acceptance step, the agent reports any unmet requirement it finds as a defect. It commits nothing, moves no work back and holds neither the merge nor the close. The pass of the task's last step gives it to its agent as a task with no phase, beside the merger's start. Only an issue whose run started before the retro moved beside the merge stands in this phase, before its merge. | the agent's App |
| `merging` | merger | Reads each pull request of the issue and merges the task's own and each ready linked one whose approval stands at its head, under the base branch's own rules. A draft linked pull request does not merge in this round, but still holds the move to `verifying` and the close while open. | implement App |
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
| `verifying` | none | The issue's pull request has merged, and its close waits ([the close](#the-close)): for each check of its Verification document to pass, for its production check, for each issue beneath it, for a defect or for a next change. It holds no admission slot, and its Dispatch status is `testing`. A retro beside the merge that still runs goes on while the issue verifies, and the close does not wait for it. | none |

<<<<<<< HEAD
A failed test, a reviewer's `changes` verdict or a failed step of a role the deployment or plan defines sends the task back to the first implementation step before the failed step, or to the earlier step a failure names with `return_to`.
||||||| merged common ancestors
A failed test, a request for changes on a pull request in the review round or the fail of a step of a role of the deployment or of the issue's plan sends the issue back to the first step of the type implementation before the step that failed (the implementer's `implementing`, unless a role of the deployment or of the plan of that type stands before it), or to the earlier step a fail names with `return_to`.
=======
A failed test or review of a task's own implementation sends the work back to the last implementation step before it.
A failed step that does not attest sends the work back to the first implementation step before it.
A failure report that names an earlier step of the same task with `return_to` uses that step instead.
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
The change then runs the issue's steps after that step again, with testing before review in the default steps.

If a pull request moves during acceptance and the merge waits for attestations, its architect can use `request_backward_move` to return the task to its earlier `testing` step.
If more than one earlier step runs in the requested phase, set `return_to` to the number of the step you want.
The tester reads the new head on the same branch and plan.
The merge still needs evidence for that head.

A conflicting head moves no phase (below).
Red CI sends no work back: the review round and CI are separate rules.
The reviewer reads the head's checks before giving an `approve` verdict ([Review signalling](#review-signalling)).
After an `approve` completion, a GitHub state of `blocked` can keep the round in `reviewing` while
a check is running, mergeability is unknown, or a review request is open. When the head is mergeable,
its checks have concluded and no review is requested, the completed verdict can advance the round
even if GitHub still reports `blocked`.
Repository protection applies at the merge. It does not supply the verdict.
The merger brings any GitHub refusal to the architect.

A red-check message names each check and its conclusion to the owning architect and the current phase's worker.
Before `merging`, it also tells the task's implementation-step agent, the implementer in the default steps.
GitHub enforces the base branch's required checks at the merge.

### The plan of an issue

The table is the line of the **default steps**.
Each architect of a tree, the root's or a sub-architect's, owns each issue that stands in that tree.
The owner can give an issue a **plan** that picks its steps and their order.
Its task can repeat a role, and each occurrence is a separate step.
Two steps of the same role with the same key use the same agent and session.
If a task implements work, its first step of the type `implementation` opens the task's pull request.
Later implementation steps work on the same pull request.
Steps of the types `testing` and `review` must follow the last implementation step, except for the owner's acceptance.
The architect does `acceptance:owner` in the `accepting` phase; a task may name it before implementation and again later.
A task with more than one acceptance requires the positive step number in `sign_off`'s `place` field, or Legion refuses `PLACE_REQUIRED`.
With just one acceptance, the owner can omit `place`.
Legion refuses a number below 1 with `INVALID_PLACE`.
Legion refuses a different acceptance place with `SIGNOFF_STALE_ENTRY`.
None of these refusals records a sign-off.

A task can name an existing pull request of the issue's repository as its work, as in `:::plan_task{#bump pull_request="acme/widgets#41" steps="reviewer acceptance:owner"}`, such as a bot's update of a dependency.
Dispatch writes `pull_request` from the block schema version its manifest names as the attribute's `creatable_since`, and refuses it before that.
No agent of that task makes its work: its steps run `legion working-copy --branch legion/<KEY>.<task> --ref <head-branch>` to read the pull request in the task's own working copy, and its merger merges it.
`--branch` names the working copy's directory; `--ref` selects the pull request's head branch on origin without tracking it for a push.
Legion writes nothing to that pull request's branch, and opens, closes or resets nothing.
The task's own `tester` and `reviewer` steps attest the pull request; a plan that names no such step for it runs as written.
Where such a step fails, the task goes on to its next step with the report, and the step runs again at the pull request's current head once the task's last step has passed.
The task's `needs` gate its start, but their work is not joined into the pull request.
Legion refuses a plan when another task already holds its pull request and identifies the holder, even on the same issue.
If the default plan or an earlier plan would take a pull request that another task holds, Legion tells the architect and starts no work on that plan.
A later version cannot give a bound pull request to another task.
Legion refuses a plan that names a pull request in another repository.
If GitHub cannot supply a head branch in the issue's repository, such as when the branch is in a fork, Legion tells the architect and does not assign the pull request.
At the merge gate, an update that consists only of merges of main does not require a new test, review or owner acceptance from Legion.
The repository's required checks still apply.
If GitHub refuses a merge for a conflict or a required check that the change fails, the merger returns the task with that reason.
Legion wakes the named tester or reviewer, or tells the owner if the plan names no such step.
The task stays in merging.
Where Dispatch opened the issue for a pull request no issue owned, and the owner gives no plan, the default task has that pull request as its work and runs the default steps less every step of the type `implementation`.

The plan defines each of its roles in a `plan_role` block such as `:::plan_role{#prober type="testing" model="<a listed model>"}`, whose text is the role's prompt.
Dispatch writes such a block from the block schema version that its manifest names as `plan_role`'s `creatable_since` and refuses one before that; Legion reads and runs each role a stored plan's blocks define.
<<<<<<< HEAD
A step of such a role runs in the phase `step`. Its agent follows the block's prompt and completes
without a handoff report. A role of type `review` sends a [review verdict](#review-signalling) and
the reviewed commit. Other roles send `pass` or `fail` and the workspace commit. The issue's
Dispatch status is `in_progress`. The agent uses the implement App for type `implementation`
and the review App for any other type or for none.
||||||| merged common ancestors
A step of such a role runs in the phase `step`: its agent does what the block's prompt asks, writes no handoff, and reports `pass` or `fail` with the commit it read, the issue's Dispatch status is `in_progress`, and the agent acts on GitHub as the implement App for the type implementation and as the review App for another type or for none.
=======
A step may also name a role the issue's repository defines with a role file, `.legion/roles/<role>.md`, which Legion adds to the roles the plan defines when it takes the plan (below).
A step of such a role runs in the phase `step`: its agent does what the role's prompt asks, writes no handoff, and reports `pass` or `fail` with the commit it read, the issue's Dispatch status is `in_progress`, and the agent acts on GitHub as the implement App for the type implementation and as the review App for another type or for none.
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
Any other step may carry a key after its role, as in `planner:a implementer:a tester reviewer`.
This records that one agent works those steps.
A key holds lowercase letters, digits and hyphens, starts with a letter and holds at most 32 bytes.
The owner gives a tester or reviewer that reads the work a key no implementation step holds.
An agent passes no work it wrote.
The owner keeps that rule, which Legion does not check.
Legion stores each key's identity and reserves the name it held across plan versions.
An agent with no key belongs to its task and step.
An agent that needs a reserved name instead gets a numbered name such as `implementer-2`.
A step keeps its stored name when its agent belongs to that step's role, unless another configured role reserves that name.
Otherwise it uses the step role's own claim.
The shared key records identity, but does not implement arbitrary cross-role session reuse.
This release refuses every join written with `+`, through the same plan check used by the
project loader for `default_steps`. The grammar and stored plans retain their join marks.
A plan can name several tasks and their `needs`. A task starts after the tasks it needs pass their
steps. Each task has its own branch; a later task can join the work of its needed tasks for testing
and review, and its attestation of their joined work gates the merge.

The owner writes the plan as the issue's `plan.md` document, with a `plan_task` block for each task,
such as `:::plan_task{#a steps="implementer reviewer"}`, whose text says what the task must deliver, and
gives that version to Legion with the `legion` tool's `register_plan` before the issue's work
starts: for a child, before `release_children` releases it, since a released child can start its
first step in the next admission pass, which runs within one rest and one pass of the release (the
rest is twice the summed duration of the passes that began since the last rest ran out, and at
least two seconds), so a plan given after the release comes too late.
Legion holds a plan given for a child it has not recorded
yet, and the child's first step takes the newest plan its owner gave. The same holds for a child
Legion records in another tree that the release would adopt: a member of a parked tree, or of a
closed tree, that a person moved under the architect's tree, or a queued root that never ran.
Before the release, `register_plan` takes its plan at generation 0, as for a child not recorded
yet, and the first step of the run the release starts takes it. Legion decides this as the
release does: a member whose record is todo enters the tree at a first step, and any other runs
again at one only where a request for new work on it would run as today. A member whose merge
history shows its merge starts a next change at its release, one that is closed waits for the read
of its merge, and a member of a live tree is another architect's: each is refused
`ISSUE_OUTSIDE_TREE`. A member Dispatch shows done, which no release takes, is refused
`ISSUE_ALREADY_RELEASED`. A child of the architect's own tree parked at done, which such a release
leaves of each record it moves beneath the member and a person's backlog leaves of a child, takes
its plan the same way where its next todo, from `release_children` or `rerun_child`, runs it again
at a first step: the plan waits at generation 0, and that step runs it. Legion runs only those steps,
in the order the plan names them, then the merge with the retro beside it, so an issue with that plan runs no
planner and no tester. Legion refuses with `PLAN_REFUSED` and its reasons a plan that breaks a
rule it checks, among them the roles and their order, the keys `acceptance` and the other roles
take, a key's 32 bytes, and collisions between effective claim slots and the runtime's volume or GitHub-directory names.
The answer holds the
first reasons of each kind of cause, and one more reason for each kind with more that counts the
rest of it. Each reason quotes the plan's words and lists its task ids within a bound of bytes,
and a task id outside the form Dispatch records a step's task under (lowercase letters, digits and
hyphens, starting with a letter or a digit, at most 64 bytes) is refused, so the answer has a bound in bytes
whatever the plan holds.
Legion does not require a tester or reviewer. A later version may remove the last step that checks a task's work if the change meets the other plan checks.

For an issue whose experiment group runs the project's default steps, the version is refused `PLAN_NOT_TAKEN`, as any version that changes more than the text of the task `default` is.
A plan given before the issue's work starts, over a plan in force that only earlier owners gave, is a new plan, since the issue's first step passes that plan over.
An issue whose owner gives it no plan, or a task with
no steps, runs the project's default steps, `projects.<KEY>.default_steps` in `legion.yaml`,
which are `planner implementer tester reviewer acceptance:owner` unless the project sets others;
so does an issue whose work started before its owner gave it a plan: a later version can change
its task `default`, but not remove it once it has implementation work.
A task has implementation work if it holds a branch, a pull request or a run of a step.
Unmerged work that the record still attributes to the task from an earlier run also counts.
A later version that removes such a task is refused with `PLAN_REFUSED` whatever the task's state,
but done or left, with a reason that names the task and its work: removing that work needs a
recorded disposition of it, which this release cannot take, so keep the task in the plan.
A plan that waits for a parked child to restart or for another tree to release it is judged against the work that run would carry.
Giving the same waiting version again as a different owner does not bypass the check.
Set `default_steps` only once every daemon that reads the file runs a release that knows it: an
earlier daemon refuses the whole file (`Unknown key "projects.<KEY>.default_steps"`).
A version of `plan.md` that Dispatch serves as a stored file's bytes, one the document keeps from the file it was before a Markdown upload under `plan.md` made it the plan, is no plan: `register_plan` refuses it `409 PLAN_VERSION_STORED_FILE`, which names the version and asks for a version of the plan written as Markdown, and records nothing, never a plan with no tasks.
When an issue enters another tree or starts again as its own root, its first step normally takes the new owner's plan or the default steps.
If that selection would omit unmerged work from an earlier owner's plan, Legion keeps the earlier plan and tells the receiving owner why.
If the first step's role or model is no longer available, Legion keeps the plan and holds the task until the owner can give it a runnable step.
An arm with `plan: default` normally runs the task `default`.
Legion keeps a plan that an older release ran in that group if switching to the default steps would omit unmerged work.
Its owner can still give a version that changes only the text of a running task.
Once the daemon records the issue, every other `register_plan` of its owner and every `stop_task`
are answered `409 PLAN_NOT_TAKEN`, naming the group.
At its first step the group passes over a plan that has no implementation work.
Each version it deletes is logged as
`workflow: a plan is not taken: the issue's group runs the project's default steps`.
It is not logged as an earlier owner's plan.
The step tells them in one `plan-not-taken` notice, which names each version and the group and
offers no `register_plan`.

<<<<<<< HEAD
A deployment can define roles of its own in `legion.yaml`: `roles` names each one with its `type`
(one of `design`, `planning`, `implementation`, `testing` and `review`, or a type `role_types`
adds) and its `prompt_file`, and may name its `model` and its `github_app`, `implement` or
`review` (`review` where it names none, and the only one a role of the type `review` may name).
The loader and `legion config check` judge these keys and the state's settings show them.
`worker_backends`, `role_config_files` and `worker_stall_backstop_hours` take such a role.
A role of type `review` reads the recorded head of its task's pull request when it has one.
A role of type `implementation` stands before `implementer`, since the implementer does Legion's
retro. These roles run at `step` and use the completion described under [Handoffs](#handoffs-on-the-dispatch-issue).
A role the deployment no longer defines stops each task that still has a step of that role, and the task's owner is
told (`docs/deployment.md`, "Roles the deployment defines").
The project's `default_steps` and the operator's `legion claims spawn` take Legion's roles and the deployment's, but no role an issue's plan defines.
||||||| merged common ancestors
A deployment can define roles of its own in `legion.yaml`: `roles` names each one with its `type`
(one of `design`, `planning`, `implementation`, `testing` and `review`, or a type `role_types`
adds) and its `prompt_file`, and may name its `model` and its `github_app`, `implement` or
`review` (`review` where it names none, and the only one a role of the type `review` may name).
The loader and `legion config check` judge these keys and the state's settings show them.
`worker_backends`, `role_config_files` and `worker_stall_backstop_hours` take such a role.
A step of such a role reads no pull request, so a plan may put it at any place, except that a role
of the type implementation stands before the `implementer` step, since Legion's retro is done by
the implementer. It runs at `step` and reports `pass` or `fail`: a fail sends the work back as a
failed test does. A role the
deployment no longer defines stops each task that still has a step of it to run, and its owner is
told (`docs/deployment.md`, "Roles the deployment defines").
The project's `default_steps` and the operator's `legion claims spawn` take Legion's roles and the deployment's, but no role an issue's plan defines.
=======
A role the plan defines, by its block or by a repository's role file, has a `type`, one of Legion's
five (`design`, `planning`, `implementation`, `testing` and `review`) or any other label that
follows the role grammar. It may name a `model` the deployment lists (`models` in `legion.yaml`).
The deployment does not define roles.

When a step names a role that neither Legion nor a `plan_role` block defines, `register_plan`
looks for `.legion/roles/<role>.md` in the issue's repository. It checks the plan before reading
any files and reads the files for one registration at one commit of the default branch. It
records each role with that version of the plan. Later versions reuse the definition for a role
that the current plan got from a file. See [Guides for your repository](/legion/legion/repository-guides/#a-file-that-defines-a-role-of-its-own)
for the file format.

A missing definition or an invalid role file refuses the plan with `409 PLAN_REFUSED`.
If a file is invalid, the refusal names the file, the commit and what is wrong.
A failed GitHub read returns `502 REPOSITORY_READ_FAILED`. Neither refusal records a plan.

A step of a role of the plan runs at `step` and reports `pass` or `fail`: a fail sends the work back
as a failed test does. One of the type `testing` or `review` stands after the task's last
implementation step, as Legion's tester and reviewer do; one of another type may stand at any place.
The project's `default_steps` and the operator's `legion claims spawn` take Legion's roles alone,
never a role an issue's plan defines.
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

A step a plan leaves out hands its duty on.
With no preceding tester step, the reviewer runs the applicable non-CI checks itself with their controls at the reviewed head, beside whatever a step of a role of the plan checks as its prompt asks.
At every acceptance with neither preceding tester nor reviewer, the architect independently decides those checks.
An implementation author's pass is not independent evidence.
With no reviewer step, no reviewer approves the head, so on a base that
requires an approving review the merger waits and tells the architect which review is missing.
The implementer then writes the pull request body's `Look at first` and `Not proven / risk` lines
at its handoff in each round, and before each completion, its retro's included, answers and resolves each bot
review thread still open, naming each one it declined to the architect. With no acceptance step,
the last step passing starts the merger and the retro together, and the retro reports a requirement
it finds unmet as a defect to the architect of the tree's root; a parent that gets there while
something holds its acceptance is held before its merge and its retro, and its architect is told
what holds it: an issue beneath it still in the workflow and not in `verifying`, a root of another
tree whose design rests on its approval and is still in the workflow, or an open Dispatch child of
it, one never released included. Legion starts the two together by itself once none of them holds
it.
`dispatch steps --issue <KEY>` prints each run of each step of an issue.

## Admission and the `legion` label

Legion works only the issues handed to it with the Dispatch label **`legion`** (in any case), so it
can share a Dispatch project with people and other agents. A root issue is admitted when it carries
the label, is in `todo`, and a slot is free. A slot is one issue the daemon has started, a root or a
child, so a tree of four started issues holds four of them. The number of slots is `admission_cap`
in the daemon's configuration, four by default; an issue that finds no free slot waits in line, and
a labelled `todo` root takes its place in that line by its delivery rank, Dispatch's one board order
across every project (below), and not by its priority.

A P0 issue, one Dispatch resolves to P0 (its own priority, else the priority of the nearest issue
above it on its Dispatch parent chain that has one), needs no free slot: it starts at the next
admission pass outside the cap, and the cap counts only the issues holding a slot that are not P0.
Every other hold on a start still holds it. `admission_p0_bound` can limit how many P0 issues hold a
slot at once to a whole number from 1 to 2147483647; it has no value unless the configuration gives
one, and a person can set or clear it while the daemon runs with `legion project set-p0-bound` and
`clear-p0-bound`.
At the bound, a P0 issue waits in delivery-rank order.

An issue takes a slot when the daemon starts it — a root at its admission, which starts its
architect, a child at the start of its first phase. An issue holds one of the cap's slots while it
stands in a phase that keeps one, from the moment the daemon starts it until it is done or Dispatch
takes it out of the workflow, except while it waits on another issue there.
In the default steps, the phases after review are `accepting` and `merging`, and `retro` before `merging` on a run that started before the retro moved beside the merge.
In those phases an issue keeps its slot while it has a live binding to a review verdict that moved the issue past review.
The daemon records the binding with the issue's tree, generation, task, pull request and head.
The binding is live while it belongs to the issue's current tree and generation and has not ended.
An issue that gave its slot back for a wait takes one before its next start when review passes.
That slot counts against the cap, so no new issue starts while the count stands at or above the cap.
A send-back of the same task after review starts at once on the slot the issue kept.
An issue with no live binding holds no slot in `accepting`, `retro` or `merging`.
Examples include a task with no review step, an owner's acceptance before review, and work already
past review when the daemon upgrades to a release that records bindings.
Such an issue's work sent back from there waits for a slot again, and so does a step after
`accepting` whose phase keeps a slot.
A new pull request, a restart or a replacement of the task, the merge that moves the issue out of
`merging`, and a new generation of the issue end the binding. A forward merge of `main` does not.
So an issue holds its slot through the other waits in a phase that keeps one: on a person, and on a
review.
An issue with a live binding in `accepting`, `retro` or `merging` gives no slot back for a link wait.
A parent that its open children stop moves into `awaiting_children` and gives its slot back, even
after it passes review, and comes back through the line.
A parent that Legion holds for the issues beneath it holds no slot while the hold stands.
On a new run, that hold is before both the merge and the retro.
At release, a parent with a live binding takes its slot before the merger's start can be claimed.
On an old run, it takes the slot before the retro phase's start can be claimed instead.

A wait on another issue in a phase that keeps a slot is the exception: a started issue that Dispatch shows
blocked by an issue that is not `done`, or whose own first phase waits on an open child under
it, holds no admission slot.
The daemon takes its slot back and puts the issue in the waiting line within its band of Dispatch's delivery rank, among the issues whose work came back, oldest first.
When the daemon sees the wait end, the issue can take a free slot again.
It waits behind earlier bands and ahead of the new starts in its own band.
The daemon sees a blocker in the same project close as a live event.
It sees a blocker in another project close only at its periodic turn's re-read:
the first turn comes about a minute after the daemon starts,
then one every `controller_wake_interval_seconds`, an hour by default.
Three started issues keep their slot although a wait
names them: a root in `awaiting_person`; a root at `admitted` whose design gate has never
opened, whose architect is writing the design; and a root that arrived from another tree
carrying the row it held there, which the line starts whatever its links say.
Such a wait is a wait by design, in any project, when nothing in the issue's own tree moves it:
a `blocked_by` link to an issue that is not `done`, in another project or in this one, run by a
Legion tree or by none, or an open child the daemon has released into the tree and runs.
A wait on an open child the architect filed and has not released is not one, because releasing
that child is the tree's own work.
A parent whose phases started and that an open child holds is different: its phase stops, and it
waits in `awaiting_children` with no slot and in no line until no child under it is open, as
"The children do the work first" above says.

An issue holding a slot starts its next phase whatever the cap says.
A start into `accepting`, `retro` or `merging` for an issue without a live binding need not wait for a slot.
An issue that holds no slot and is owed a start into a phase that requires one waits in line while the
project stands at the cap. That includes a newly released child or an issue entering a slot-holding
phase after an acceptance that held no slot.
A slot stops
nothing either way: every worker of a waiting issue stays live in the issue's pod and answers
questions until the issue closes, and giving a slot back for a wait stops nothing either — no
claim is suspended, no session ends, no phase moves, and no Dispatch status is written.
The worker at work goes on, but every start of a phase worker of the issue into a phase that keeps
a slot, its next phase's or a restart of its current one, waits until the issue holds a slot again;
a start of `retro` or `merging` for an issue without a live binding does not wait for a slot.
`legion state` names such an issue under `admission.waiting` and under `admission.blocked` and
never under `admission.active`, which is how you tell it from an issue a person parked, which is
in none of the three.

Dispatch decides the order of the waiting line.
Dispatch ranks the issues of every project in one board order: an issue's own rank is its place on the board, then its creation time, then its key, and no priority and no project orders it.
An unfinished start prerequisite takes the rank of each issue it blocks, through every unfinished `blocked_by` link of a chain, in any project.
The line is one band, and in it the issues whose work came back stand first, oldest first.
Dispatch orders the new starts after them by delivery rank, not by the board rank of their tree roots.
A Dispatch release before the one board order answers priority bands instead, P0, P1, P2, P3, then no priority, and the daemon follows them.
Dispatch's decision carries revisions of its rank inputs.
An unrelated issue update leaves the decision current; a changed rank input makes the daemon read again.
When a decision or event carries no revision, the daemon compares the issue or project event sequence instead.
The last decision Dispatch answered orders the line whether or not it is current, and the daemon starts the issues it ranks in its order.
A decision stays current while it ranks every waiting issue and no rank input changed since Dispatch read it: an issue that leaves the line, one the daemon starts among them, and a slot an issue gives back change no order, so they leave it current.
An issue new to the line, or one that moved from one part to the other, waits behind the ranked issues until Dispatch's next decision ranks it.
A change of a rank input, an issue's board rank among them, leaves the line in the last decision's order until that next decision, which the daemon asks for at once; so does a priority change of an issue the decision read, whose revision Dispatch still advances for the release before the one board order.
Where Dispatch serves no delivery-rank route, a release before the reader release, the daemon instead starts the line in the order it used before that release.
That order puts priority first: the priority Dispatch resolves, else the issue's own, else its tree root's, then no priority.
Within each priority, the issues whose work came back stand first, oldest first, then the new starts by the board rank of their tree root and then their own.
The daemon goes on asking Dispatch for a decision, and once Dispatch serves the route, its decision orders the line again.
A P0 start needs no free regular slot.
Delivery rank takes no slot back from work that runs.
The daemon passes over an issue while it waits on another issue.
An issue that already holds its slot needs no free slot.
The members of a re-admitted tree stay out of the line until the daemon promotes its root.
Every issue the workflow records carries `priority` in `legion state --json`, its own Dispatch
priority (0 for P0 to 3 for P3, or null for none).
It also carries `resolvedPriority` (the priority Dispatch resolves for it, 0 to 3 or null, absent
when Dispatch sent none) and `priorityFrom` (the issue key it inherits from, absent when the
priority is its own or none).
`admission.rank` shows the last decision's setting, ordered keys and read time, and why it is not current, if applicable.
Each waiting issue carries `waitingLine`: `place`, `length`, `part` (`returned` or `starting`), and `kind`.
When the decision is current, `partPlace` and `partLength` count within the same band and part.
`priority` gives the band only in a decision of a Dispatch release before the one board order (0 for P0 through 3 for P3, or null for none), and is absent from a decision of one band.
`holdsSlot` says whether the issue already holds a slot.
The entry also carries `since` for returned work, or `ownRank` and `rootKey` for a new start.
`reason` explains the wait.
Every issue that is not working now carries
`why` beside that: a `state`, one of `claim_stopped` (a claim nothing will wake), `waiting`,
`blocked` and `unlisted` (the record holds it in the workflow and no list places it), with a
`reason` sentence. An issue holding an admission slot carries no `why` unless it
also stands in `admission.waiting` or `admission.blocked`, a stranded claim names it, or its next
change's start waits for the head of the merge that change starts from, the newest merge of the run in the issue's own repository: an
answered root reads `waiting`, a next change whose record names no merged head reads `waiting`
until the record names the merged head (a merge recorded with its head, or GitHub's answer written onto the merge the next change starts from), and an issue at work whose worker runs, one `held` and a root whose ask a person has
not answered yet, which `waitingOn` answers for, read nothing. Neither does an issue the record
does not hold in the workflow. So the daemon says why an issue stands where it does, and nobody has to
work it out from the order.

An issue gets the label in one of three ways:

- **A person hands it over**, from the issue header in the Dispatch dashboard.
- **A person asks the controller to**, in a message, a Slack request, or the answer to one of its
  asks, and the controller sets the label for them.
- **A Legion agent reports a clear defect**, one whose fix needs no choice of
  yours, and the controller files it with the label.

A free slot stays free until an issue gets the label one of these ways: the controller never takes
one on its own.

A child issue under a parent of its own project needs no label: it runs under its tree once the
root is admitted. An issue under a parent of another project is the top of a tree of its own, and
runs only with its own `legion` label, in its own project. Taking the label
off a waiting root takes it out of line; taking it off a running tree does not stop the tree.

A root whose architect asked you a question and now waits only on your answer keeps its slot while
it waits: once nothing else of its tree runs and the architect has taken the task it was last
given, the root moves to `awaiting_person`, holding the row it took at its admission, so the
project admits its next root only as a slot frees elsewhere. Its architect keeps its pod, reading
your comments and replies as they arrive.
Its tree stays live for its children, and `waitingOn` in `legion state` names the question and when the
wait began. Your act on any ask of the root answers it, whichever ask the wait names: your answer,
resolution, or reply that hands an open ask back to the agent; so does your approval or changes
request of the root's spec, and so does the spec's design gate standing open. The wait also ends
when nothing is asked of you any more: Dispatch retracts the question because its ask block
left the spec, a session closes it, or a session hands it back to the agent's turn. The answered
root goes into the waiting line within its band of Dispatch's delivery rank, among the issues whose work came back, oldest first.
When the daemon promotes the root, it gives the same architect session a task that says what answered it and what is still with you.
The root needs no further slot, even when the cap is full or the design gate is closed. Until the
pass that reads your answer resumes it, the root stands in the admission line as well, where
`waitingLine` on the issue gives its place and the line's length, `kind` `answered`, `holdsSlot` true, and a `reason` describing its wait.
The daemon sends
its architect nothing about that wait and resumes the root by itself on that pass,
so neither the place nor the wait is anything for you to act on. An
agent's answer or resolution of another ask answers nothing, and an act of yours from before the
wait began is one the architect already read. Taking the label off, or a person or an outside session
claiming the root on Dispatch, takes it out of the workflow instead: Legion never resumes work
another owner took. A root whose architect requested approval of its spec and registered that version waits the same way, on the design gate, until the person reviews the spec or a newer version hands the request back to the architect. A root's
wait on you is no reason for the controller to label or admit anything: a root you
handed to Legion takes its place through the waiting line.

A parked root waits on nobody. When you approve its spec, the daemon sets it to `todo` itself,
whoever parked it, when the root keeps its `legion` label and has no parent or a parent of another
project. An approval on an issue whose parent is of its own project, and one that Dispatch carries
in your name from an earlier one, do not queue it. Dispatch marks a carry on the review with the
version you approved (`carries_version`), and the daemon tells a carry by that mark alone, never by
the words of its reason. From a Dispatch that sends no `carries_version`, the daemon reads a carry
as your own approval, which queues the root. Those two approvals, a request for changes, and an
answer or a reply on one of its asks go to the
controller, which reads the decision. If the controller parked the root for a hold of its own, which
it marks with a comment that begins `Parked by Legion while it waits on:`, and the decision gives
the work a next step, the controller sets the root back to `todo`, and the architect starts by
reading that decision. The controller's walk also sets such a root back to `todo`, with a comment
that cites the mark, once the hold's cause is gone or the event it waits on has happened. Every
other park, a root you parked yourself, one another agent's session parked, or one an operator
parked with `legion issue status`, stays parked until a person sets the root to `todo`, approves its
spec as above, or asks the controller to start it. The controller says so in a comment, and the
architect then starts with the decision. When the approval no longer stands for the spec's current
version, the architect asks for approval of the current one. A question alone leaves the root parked:
the controller answers it on its ask from the issue's record, or says that setting the root to
`todo` brings the architect back to answer. A reply an agent session writes on such an ask is no
decision: it stays on the ask for the person who asked, and nothing wakes.

A held root is not a parked one. Its work stopped because a worker's budget ran out
([Supervision](#supervision)), and it is still in the workflow. Setting it to `todo` releases the
hold: the issue returns to the phase it was held from and that phase's worker starts again, with
no new run of the tree. A root you parked before it closed runs again when you set it to `todo`:
where its record shows that its work merged, that is one next change of it ([the close](#the-close));
where its record shows no merge, it is a new run of its tree.

## The design gate

By default (`gates.design: [spec]`), no phase starts until a person approves the root issue's
spec, or the ancestor's spec that the root's spec is a view on (the last paragraph of this
section). The architect settles the spec's ask blocks with you first, then asks for approval
with a summary of what the tree will do. Where the tree builds a page you open, or changes one a
lot, the architect shows you that page first — pictures, or a page you can click — and gets your
answer before it asks you to approve the spec; a small change, such as a label or a style fix,
usually carries no pictures, unless the architect is unsure what you want. You approve from the
document's header or from the approval question in your Dispatch Inbox; **Request changes** sends
it back with your reason.

With a Dispatch that sends a digest verdict, the gate follows Dispatch's own verdict on whether your approval still stands for the spec's latest version.
An edit that keeps the approved requirements and checks, such as a prose edit, keeps the gate open, and a change to them closes it until you approve again.
So the gate can stand open while your approval is of an earlier version: `legion state` then shows the step `approved`, with an `approvedVersion` below its `currentVersion`.
A new version can reach Legion before Dispatch's digest of it.
While that version owes its digest, the gate holds each member's first phase and each merger that has not started until the digest comes, as a closed gate holds them, and Legion tells nobody of a change; when the digest comes, the gate opens or closes on it, and the tree is told only where that differs from what it was last told.
Just before each of those starts, the daemon reads the approval of each gated document from Dispatch again, and a start whose approval Dispatch does not show standing waits for its next try.

With a Dispatch that sends no digest verdict, the latest version must hold the approval: approval is pinned to a version, and a later edit to the spec closes the gate again until someone approves the new version.
Dispatch carries the approval over a few changes, which [Documents](/legion/dispatch/documents/#approvals) lists: when every change since the approved version is one of them, such as your answer to an ask block, Dispatch records the approval at the new version and the gate reopens, so the architect asks you for nothing; when the answer means the spec's text changes too, the architect rewrites it and asks you to approve again, naming what changed since your approval.

Work already in flight carries on while the gate is closed, including a merger already at work.
The first phase of an issue that has not started and a merger that has not started wait until the gate opens again.
When you approve a new version, each worker that holds an affected issue gets a task that names the sections and checks that changed, and decides whether its work still matches.
A worker whose work is stale moves its issue back, and a planner revises its plan instead and runs the plan review again.
The daemon moves no issue and stops no turn itself, and an issue whose pull request has merged never moves back.
The daemon only reads approvals and Dispatch's verdict on them, and nothing in Legion approves a spec on a person's behalf.
The approval Dispatch records at your answer is Dispatch's carry of your approval, in your name.
The daemon reads each Dispatch event that it takes from the message bus back from Dispatch, by the event's id, before it acts on it, so an event that Dispatch does not store changes nothing ([A Dispatch event that Dispatch does not store](/legion/legion/troubleshooting/#a-dispatch-event-that-dispatch-does-not-store)).
This includes delivery-rank cues: a project update is read on Dispatch's global event log, and a watched foreign issue's event on that issue's feed.
An empty global-log page cannot confirm a missing event beyond its safe horizon, so the daemon retries without recording the cue as processed.
A gate opens only on an approval that Dispatch records as a person's, or on Dispatch's carry of one.
Dispatch records an approval as a person's when a `user` with an id gives it as a review of kind `person`: a person who approves at the browser, or an agent session that approves with that person's credential.
An approval by an agent session with its own credential, by a GitHub App or by nobody, and a plan review's approval open no gate, end no step's wait on an ancestor's approval and queue no parked root, and the daemon logs each one ([An approval that opened no gate](/legion/legion/troubleshooting/#an-approval-that-opened-no-gate)).

`gates.design` is a list, so a deployment can ask for more than one document of the root issue: `criteria` is the issue's Verification document, and `spec` its primary document.
The daemon keeps one gate record for each step listed, and the tree starts only once each of them is open on a person's approval, of its own document or of an ancestor's; each closes on its own document alone, on its next version or, where Dispatch sends a digest verdict, on Dispatch's verdict for that document.
Under a list that names `spec` and not `criteria`, the default among them, the architect can also register the root's Verification document as `criteria`: that tree then waits for both documents, and one approval of a request made with `--include-verification` opens both.
A deployment that does not want the gate sets `gates.design: []`, and the tree starts as soon as the architect has written its spec.

A root under an approved ancestor can have a spec that is a view on the ancestor's spec: it delivers parts of the ancestor's requirements and states none of its own.
Its architect then registers the step on your approval of the ancestor's version, and the step opens with no approval of the root's own spec.
Where that version still waits for your approval, the step opens when you approve it.
With a Dispatch that sends a digest verdict, such a step follows Dispatch's verdict on the ancestor's spec, not on the root's own: it closes when Dispatch reports your approval of the ancestor's spec no longer standing for that spec's latest version.
`legion state` shows such a step as `open_on_basis` or `pending_on_basis` ([Troubleshooting](/legion/legion/troubleshooting/#a-tree-waits-on-a-person)).
The ancestor's own acceptance, and its root's close, wait until each root that rests on its approval is done or out of the workflow (`SIGNOFF_RESTING_ROOT_IN_WORKFLOW`) and until no Dispatch child of it is open (`SIGNOFF_CHILD_OPEN`), and the ancestor's architect is told when a root starts or stops resting on it (`resting-root`).

## Handoffs on the Dispatch issue

Each phase of Legion's planner, implementer, tester and reviewer ends with a **handoff**, a
small JSON record on its Dispatch issue, kept under the phase's word: `plan`, `implement`, `test`
and `review`. The worker sends it as the `report` of the one call that completes its phase, the
`legion` tool's `handoff_complete`, and the daemon writes the record on the issue itself, under
the session the worker's claim registered; each record it writes adds a version. The task of
the step that the completion starts carries the report: the phase's word, the record's version,
its author (the role and the session it was written under), the head (`Handoff commit`) and the
body as the worker sent it; a reader reads the record again with
`dispatch handoff-read --version <n>`. A handoff is the copy that survives: when a worker
comes back after a restart, or a memory disagrees with a record, the record wins. The issue's
<<<<<<< HEAD
Conversation in Dispatch lists every version, and opens each to its fields. The merger and the
architect write no handoff. A role defined by the deployment or plan also completes without a
`report`. A role of type `review` sends its verdict and reviewed commit as described under
[Review signalling](#review-signalling). Other roles send `pass` or `fail` and the commit their
workspace stands on. Later steps receive the verdict and summary in their task, as does the step
a failure sends work back to.
||||||| merged common ancestors
Conversation in Dispatch lists every version, and opens each to its fields. The merger writes
none, and nor does the architect. A step of a role of the deployment writes none either: it
reports the verdict `pass` or `fail` and the commit its workspace stands on. The task of each
later step of its task names `Step <i> (<role>) reported: <verdict>.` with its summary, at that
step's start and at a resume, and so does the task of the step its fail sends the work back to.
=======
Conversation in Dispatch lists every version, and opens each to its fields. The merger writes
none, and nor does the architect. A step of a role of the issue's plan writes none either: it
reports the verdict `pass` or `fail` and the commit its workspace stands on. The task of each
later step of its task names `Step <i> (<role>) reported: <verdict>.` with its summary, at that
step's start and at a resume, and so does the task of the step its fail sends the work back to.
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

A handoff's body is `head`, the commit the phase ended at, and, where the role has one, a `note`
of at most 1,000 characters that tells the next role how to run the issue's checks in the worker
pod or an order of work it must keep. The tester's body also keeps `implementerProof`, `failures`
and `failed`. A worker sends its handoff once, when it completes its phase. What other records
hold stays out of it: the diff, the pull request body, each check's result, the GitHub review,
and `plan.md` with its plan checks and its departures from the spec.

A completion that ends a phase with a handoff carries its report, one JSON object of at most
262,144 bytes. The daemon refuses one with no report (`HANDOFF_REPORT_REQUIRED`), one whose
report is not one JSON object, is larger, or names a review `head` different from `commit`
(`HANDOFF_REPORT_INVALID`), and a report on any other
completion (`HANDOFF_REPORT_UNEXPECTED`). The daemon writes the record only once the workflow has
judged that it takes the completion, so a completion it refuses when it is sent leaves no record
on the issue. Where another change of the issue lands while Dispatch takes the record and the
workflow then refuses the completion, the refusal names that record and says that the workflow
did not take it. The same completion sent again after a lost reply writes no second record and
moves nothing a second time; sent again with another report, it is refused
(`HANDOFF_RETRY_CHANGED`) where the workflow took it, and answered `HANDOFF_ALREADY_RECORDED`
where the workflow refused it and recorded that refusal; after a refusal it does not record, the
completion is judged again. When Dispatch does not take the record, the completion is refused
(`DISPATCH_WRITE_FAILED`), and the worker sends it again as it was. No handoff is a commit, so the
issue branch carries only work, every push gets its own CI, and the merge brings no handoff onto
the default branch. Retro commits nothing. The review verdict names the head the reviewer read.
GitHub enforces any repository rule that requires another approval at the head the merger submits.

## Review signalling

- **The verdict comes from the reviewer that runs the step.** Send `verdict: approve` or
  `verdict: changes` with one `handoff_complete`. The built-in reviewer sends a `review` handoff as
  `report`. Its `head` supplies `commit`. Its `decision` is `"approved"` for `approve` or
  `"changes_requested"` for `changes`. A review role the deployment or plan defines sends no
  `report`. The tool uses `LEGION_REVIEW_HEAD` as `commit`. If the launch has no recorded head,
  give the full 40-character lower-case reviewed commit as `commit`. Legion records the verdict
  and commit for the step. `changes` sends unmerged work back. `approve` lets the task advance
  when the head is ready. A push that changes the reviewed work does not inherit that verdict.
  A forward merge of `main` keeps it without another round or completion.
  Only a review step may report `approve` or `changes` (`VERDICT_ROLE_FORBIDDEN`).
  A second verdict for the same run is refused (`REVIEW_ALREADY_DECIDED`).
  The daemon also refuses a verdict whose commit is not the standing head of the task's own open,
  closed or merged pull request (`REVIEW_HEAD_MOVED`).
  If the pull request differs from the one the review run received, including one attached after
  the run received none, the daemon refuses the verdict (`REVIEW_PULL_REQUEST_MOVED`).
- **Findings go on GitHub, separately.** The reviewer uses `submit_review` with `event: comment`
  to post a GitHub comment review with any inline findings. The tool submits against the recorded head
  (`LEGION_REVIEW_HEAD` for the task's own pull request). A moved head can refuse a submission
  with `REVIEW_HEAD_MOVED`. The review appears in the issue record's `submittedReviews`.
  GitHub reviews, including approvals, changes requested and dismissals, never decide the round.
  In `review_on_github: approve`, the reviewer uses `event: approve` separately when GitHub needs
  an approval it can count from the reviewer. In `comment` mode, the daemon refuses that submission
  (`REVIEW_APPROVAL_FORBIDDEN`).
  If GitHub still requires an approval, the architect arranges one from an eligible reviewer.
- **CI** on the pull request's head is information, not a verdict. When GitHub's checks settle, the
  daemon names every check GitHub reported, with the conclusion GitHub gave it, and judges none of
  them: it sends one message each to the architect that owns the issue, the worker of the issue's
  current phase and, before `merging`, the agent of the task's implementation step (the implementer
  on the default steps), and moves the issue nowhere; in `merging` the merge and what breaks it are the merger's. The
  message names the head's commit statuses too, each with its state: Dispatch reads them from
  GitHub for each open head where its GitHub App holds Commit statuses, since GitHub's status event
  names no pull request. A red is for those roles to decide on — re-run a check that failed on
  itself, fix code that is at fault, or wait — and for GitHub to hold the merge over, under the base
  branch's own required checks, which Legion reads only to decide whether a conflicting head needs
  its merge forward now (below), and never re-implements. The reviewer reads the
  head's checks on GitHub itself before it sends `approve`, and the architect reads them before
  it accepts. Two settlements of the same head that name the same
  checks tell nobody twice, and a lingering tree is told nothing at all.
- **A head that conflicts with its base** moves no phase. GitHub computes no merge ref for such a
  head and starts no `pull_request` run on it, but a run that started before the conflict goes on.
  The daemon reads the pull request's mergeability twice, at least a minute apart, since a read
  made while GitHub is still computing can be stale. It acts only on a conflict both reads report,
  and only when the next step needs a mergeable head. That is so in four cases. The issue stands
  in `merging`. A check the base requires has no green result on the head once the head's checks
  end: while a check of the head still runs, the daemon waits, since a merge pushed then would
  cancel that run, and the head's CI settlement has it read the head and decide again; its ask
  names each required check with no pass. The base requires a pull request to be current with
  it. The daemon could not read the base's rules, which it reads (rulesets and branch protection)
  only on a conflicting read.
  None of the last three stops a testing or review round in progress: the daemon records the
  conflict, and the move into `testing` or `reviewing` withdraws an earlier merge-forward request.
  If a confirmed conflict alone prevents required checks from starting, the reviewer can complete
  its technical review with `approve` at the head it read, provided the rest of its evidence
  permits that verdict. The conflict alone is not grounds for `changes`. Legion records the
  verdict but does not advance the round on that head. Once no check is running, Legion asks the
  implementer to merge the base when it cannot read the base rules or a required check lacks a
  result. The merge does not start a new round or require another completion.
  If no merge request is open, the daemon tells the phase's worker or owning architect about
  the conflict once per credited launch. It can retry a first delivery with no named holder.
  If the task stands at its last step in `accepting`, or in `retro` on a run from before
  the retro moved beside the merge, the merge comes next.
  The conflict waits for `merging`, whatever the base requires.
  At an earlier acceptance, the daemon checks whether the conflict needs a merge forward before the next step.
  When it acts, the issue keeps its phase and takes no admission slot for the merge. Before
  `merging` the agent of the task's implementation step (the implementer on the default steps) is
  asked on its role topic to merge the base forward in the issue workspace and push, with no
  handoff and no completion for it, and the reviewer or the role of the issue's plan holding the
  phase (at `step`) is told to stop writing the workspace and not to
  complete its phase at the old head, and keeps its turn, its background jobs, its process and its
  session. In `merging` the merger is asked: the merge is its own, and it resolves the conflict
  itself. Each launch of the merger is told the merge forward it owes one time, a launch that comes
  up in `merging` and the launch that is up when the issue moves back into `merging` after its
  message ended outside `merging` alike. The architect is told once with a `checks-red` notice
  naming the phase the issue stays in and the role asked. At the task's implementation step only
  its agent is told. A parent that waits in `awaiting_children` is asked nothing, and once it is
  back in a phase this rule reads it as any other issue.
  A version of the plan that removes a task closes that task's pull request, so nobody owes its
  merge forward: a claim whose last run is of that task is asked, held and told nothing at its
  next launch or failure, and the daemon logs a warning naming the issue, the task and the claim.
  When the merge lands, the phase's worker is told both heads. Before a step has completed,
  a completion at the replaced head, or at no head, is refused (`HANDOFF_HEAD_MERGED_FORWARD`).
  Finish the open step at the new head. A completion of a phase the issue has already left is
  recorded or refused as the next item says. A forward merge
  of `main` after the reviewer completes keeps the verdict. In `accepting` the architect reads and
  signs off the head the merge left. In `merging` the merger observes the repository's rules,
  including a fresh GitHub approval only where required. A review step not yet run reads the new head.
- **A completion behind its phase entry.** A move that occurs before a role completes, such as an
  architect sending work back, keeps that role's
  turn, its background jobs, its process and its session. Only the entry of the phase the issue
  moves to is raised, so a completion the role sends for the phase it lost still names the entry
  that phase gave it. Where another role works the phase the issue stands at, the daemon records
  the first such completion, which moves nothing, unless that entry was raised before the issue's
  last wait for its children, and refuses a later one with `HANDOFF_NOT_CURRENT_PHASE`. An issue
  on the backlog, closed, at `admitted`, in `awaiting_children` or under any other hold refuses
  even the first. One hold is the exception: a parent held for its children is read at the phase
  it stands at (`record.StandsAt`). A stopped task is read as held, a phase no role works, so
  every report of it, the report of the step its stop ended among them, is refused
  `HANDOFF_NOT_CURRENT_PHASE`.
  `HANDOFF_STALE_ENTRY` comes once the issue has handed that role the phase again, and only
  while the issue stands in that phase. A completion of another entry than the role's phases row
  names, from a role whose phase the issue is no longer in, is answered
  `HANDOFF_NOT_CURRENT_PHASE` as well, before anything is recorded: the task of that entry was
  queued for the phase the issue has left, so the daemon drops it unsent and owes the claim none.
  One completion behind its entry goes on all the same: a verdict on the head the record holds,
  of a phase that ends with the role's own handoff record. The phase was entered again at that
  head, so the work the new entry's task asks for is the work that completion reports; taking it
  moves the issue on, so the same completion sent again is
  answered `HANDOFF_NOT_CURRENT_PHASE`. A completion at another commit is refused; so is one that
  names no commit, and so is any while the record holds no pull request for the issue. A
  completion is refused whatever head it names when the entry the phase stands on was raised by a
  move back, which asks for that phase's work to be done again.
- **A completion of another step of its task in the same phase.** Only the task's own current run
  at the step it stands at completes that step, whatever another task runs at the role. A
  completion of the phase the task stands in that reports a run of another of its steps (a late
  report of a step the task left, or of a step ahead of it that it ran before a return), comes
  from a role the task's line has no step for, or reports a task that waits for its agent is
  refused `HANDOFF_NOT_CURRENT_STEP`: no task moves and no completion fact is recorded, its key
  stays unspent, and the worker ends its turn without completing. The daemon tells the claim of a
  plan's task it owes nothing.
- **A keyed agent's completion from behind its later work.** A step key names an agent that can
  work more than one step of its task under one claim, so a turn of an earlier step can still send
  a completion once the claim works a later one. A grant carries the claim's work revision at its
  mint, which moves each time the claim is given a task and each time its work is taken back, and
  a keyed claim's completion whose grant is of an older revision is refused
  `HANDOFF_GRANT_SUPERSEDED`: nothing is recorded, no task is queued, and the worker ends its turn
  without completing. A step is completed only from the turn of its own task.
- **An implementer's completion without an eligible own pull request** is refused (`HANDOFF_NO_PULL_REQUEST`).
  For an open pull request, the head must match the completion's commit.
  An eligible recorded merge of the change's own pull request can permit completion.
  A completion held while GitHub was unread still needs an eligible recorded pull request.
  The daemon tells its
  architect `pull-request-missing`, once per handoff commit while GitHub lists no open pull
  request, and each time the pull request opens or reopens, or its head moves, at a head other
  than the completion's commit, so an issue never waits in `implementing` unnoticed.
  For a next change limited to an external record, use the
  [independent-result route](#a-next-change-without-a-pull-request).
  That route resolves the change's reasons through recorded results, not through this completion.
- **Review threads** close one by one, and only once the thread's opener (or, for a thread a bot
  opened, Legion's reviewer, or the implementer on a task with no reviewer step) accepts the reply.
- Three rounds stop the loop. A tester's fail and a reviewer's `changes` verdict that send the
  work back each count as a round for the roles, and after the third round no round starts again:
  the planner, the tester and the reviewer step back, talk on Envoy and write one new plan that
  fixes the root cause of all the findings, and then the implementer, the tester and the reviewer
  work through it together on Envoy in one pass. The role prompts carry this rule; the daemon adds
  no count or gate for it. On a task with no planner step the architect, who writes its plan,
  writes the new plan with them.
- Each move back is counted by its kind, as the pair `<from>-<to>` of the phase it leaves
  and the phase it goes to — `testing-implementing`, `reviewing-implementing`, `merging-implementing`,
  or any other of the 41 moves back a task's line can make, such as `testing-reviewing` on a
  task whose reviewer step comes before its tester step —
  beside the round count.
  A step of a role the issue's plan defines moves back from `step`, the phase it
  runs as: its fail back to the implementer is `step-implementing`, and a move from one such step
  back to another is `step-step`.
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
  issue, which ends `Task: <id>.` for an issue with a plan, whose counts are the task's. It gates
  nothing: the phase the move opened starts its worker whether a hook fired or
  not, and a role that reads the words answers in its own turn. A deployment that writes no
  `hooks:` key runs one shipped hook, which prompts the implementer, the tester and the reviewer
  every fifth move back of any kind to say what is in their way.

## The merge

When the issue's steps have passed, the last step starts the merger and the retro together.
The merger waits for no retro.
It merges the task's own pull request and each ready linked pull request the round approved as the implement App.
A linked pull request takes part in the round only when it stands on a branch a task of the issue's plan uses, even in another repository.
Legion does not review or merge a person's linked pull request on another branch, and that pull request does not hold the issue open.
Until Legion reads a link from GitHub, it cannot tell whether the branch belongs to the plan, so it waits to close.
The merger names the head it read as the head GitHub must match
(`gh pr merge <n> --squash --match-head-commit <head>`). On a base with
a merge queue it enqueues the pull request instead, with GraphQL `enqueuePullRequest` and the same
head as `expectedHeadOid`, and watches the pull request until GitHub merges it or takes it out of
the queue. Merging at a named head is how bors and Prow's Tide merge only what they tested: a push
that lands under the merger is refused instead of merged unseen.

The merge carries a message the merger writes itself,
`--subject '<pull request title> (#<n>)' --body ''`. GitHub's own default
(`squash_merge_commit_message` of `COMMIT_MESSAGES`) joins every commit message of the branch into
the squash commit, which would put the tree's Dispatch keys and its `Omp-Session:` and
`Legion-Role:` trailers on your default branch. `enqueuePullRequest` can carry no message, so on a
merge-queue base GitHub writes the squash commit under the repository's own setting, and with
`COMMIT_MESSAGES` those trailers land on the default branch beside the change. The merger enqueues
either way and asks no person. A repository that wants only the title and body on its default
branch sets `PR_BODY`, and one that wants the title alone sets `BLANK`.

The merger never turns auto-merge on, and the daemon submits no merge and changes no merge setting
of any pull request. The repository's own required reviews and checks decide when it lands; Legion
bypasses none of them and waits for a review only a person can give. The one check the merger reads
before it merges or enqueues is Dispatch's merge window, `merge-window`: the newest run of the App
the base's rules require for it, or of any App while the rules name no App for it. Only a success,
or no run at the head, lets the merge go on. A success whose title starts
`Could not judge, holds nothing:` is the window giving way: it has had no complete read of the
repository for 15 minutes, holds no head meanwhile, and the merger merges on it. While that run
holds the head, its title starting `Held by`, `Not judged:`, `Waiting for the queue cap:` or
`Waiting for #` (a layer below it in its stack must enter the merge queue first), while it is any
other run, or while the merger cannot read it, the merger merges nothing, sends nothing back and
waits; the window's success reaches it as a CI settlement. A pull request already in the merge
queue stays there. When GitHub requires an approval it has not counted, the merger can ask the
reviewer for that approval in `approve` mode. In `comment` mode, or if no reviewer step ran or
GitHub cannot count the reviewer's approval, the architect arranges an eligible approval
separately. A merge of `main` leaves the review verdict in place. If GitHub dismisses an approval
or requires approval of the latest push, satisfy that rule at the new head without another
Legion review round.

When a merge fails, the decision is the merger's, on GitHub's own answer: wait for what GitHub
waits for, merge again at the head it re-reads, or tell the architect what no worker can do — a
repository setting or an App permission only a person can change.

On a repository that deletes a merged branch, GitHub points a pull request whose base is another
Legion issue's branch at the default branch by itself when the base merges. A merge into such a
base, by a person or by a merger, closes nothing and moves no phase:
the daemon records the merge and tells the architect that owns the issue (the architect above a
child, a root's own architect) once, in a `pr-merged-into-base` notice that names the pull request
and the base. The issue then ends by that architect's `done` on a child, or by a person's close on
a root, without waiting for the base to merge. The merge that carries the change to the default
branch or to a branch that is not another issue's closes the open pull requests of the issue's
other tasks, with `Merged in #<n>.`, and the production check, where the project runs one, waits
for it. A wait on the branch of another task of the other issue is carried by the merge of that
issue's task that merges into the default branch only where GitHub shows that task's branch
holding the change: the daemon asks GitHub's compare of the merge commit the change stands at on
that branch with the head of the merged pull request, whose tree the merge puts on the default
branch whether GitHub merged or squashed it, and opens the check where the answer is ahead or
identical. Any other answer, a failed read, or a commit the record does not hold spends the
wait, opens no check, and tells the architect in a `pr-merged-into-base` notice that Legion cannot
confirm the change reached the default branch. A merge into the join branch made of the pull
request's own head leaves the wait on that head, which a later merge of it carries. A path into
another issue's join branch made of another branch ([another issue's
branch](/legion/legion/running-legion/#the-github-apps)), directly or through another base, opens
no production check, records no wait and closes no other task's pull request, and the
`pr-merged-into-base` notice tells the architect why: the change does not reach its task's branch
on its own, since nothing Legion records merges the join into that branch again unless the task's
join row runs again (a retry, a repair or a later join), and Legion opens no production check when
such a run carries it on either.

A conflict with the base, and a check the base's newer code breaks, are the merger's to resolve,
and the issue stays in `merging`: the work passed every step of its task, and what is left is its
merge. The merger merges the base forward in the issue workspace, resolves the conflict so both
sides keep their intent, adapts the change in that merge commit where the base changed code it
uses, posts the merge's comment and pushes. It records each `before_merge` result at the new head
itself: it runs again what the merge can reach, carries each other pass with its reason, and asks
no other role for a result. The daemon asks it when two reads find the head conflicting, and asks
no new review of the head the merge leaves: the merger merges that head
once the checks the repository requires pass. For a pull request in the merge queue, neither that
ask nor a `DIRTY` merge state alone is a conflict, since both rest on GitHub's mergeability, which
can lag behind the base: the merger first tests the head on the tip of the base with
`git merge-tree`. A clean merge keeps the entry in the queue, and the merger pushes nothing.
For a confirmed conflict, the merger reports a retained entry and waits, as the rule below says, and merges the base once the queue has taken the entry out.
It may ask the implementer, the tester or the reviewer what they know over
Envoy. For the merge itself, it sends the issue back with `request_backward_move` only for a
conflict it cannot resolve, or for a check the repository requires that the change itself fails,
where the fix is a change to the change's own logic that no merge of the base resolves, saying why.
A design change that makes the head stale still sends it back under the design gate's rule.

The merger takes no entry out of the merge queue, as the rule below says, and never moves an entry to change its place in the queue: an entry taken out and entered again goes to the back, and a push to a queued head starts its checks again.
The merger re-runs no merge group's checks; a re-run of a group's failed jobs on the same commit, GitHub's standard retry, can pass only a group the queue still holds.
Once GitHub takes an entry out, the pull request is no longer queued, and the merger takes it through its steps again: it enqueues the same head again, unless what it reads needs a merge of the base or sends the issue back.
For a removal because checks failed, it reads the log of the job that failed on the merge group's commit, and the same check on the base.
A failure of the change itself sends the issue back.
A failure the base's newer code causes takes a merge of the base that adapts the change, since a merge whose tree is git's own merge of the head and the base's tip gives the tree that already failed.
Outside the queue, a job that failed outside the repository keeps its one more run.

A merge queue that takes the pull request out for a conflict says which conflict it was in the pull request's merge state, which GitHub computes once the entry is no longer queued.
A head GitHub still merges conflicted with an entry queued ahead of it rather than with the base, so the merger enqueues that head again, and the issue stays in `merging`.
A head whose conflict with the base itself `git merge-tree` confirms is one the merger merges forward; a merge state GitHub answers unknown is asked again on the merger's own backoff for up to five minutes and then read the same way.

GitHub can also keep an entry in the queue as `UNMERGEABLE` and not take it out: with no merge group, or with a merge group on which a required check failed.
Then no removal comes, the merge state can stay unknown for many minutes, and the daemon's two conflict reads find nothing.
The merger takes nothing out of the queue for such an entry, because each take-out makes GitHub build every merge group behind it again, and where the queue merges every entry ahead of a group that passes (`HEADGREEN` grouping), a later passing group can still merge the entry.
It waits while an entry ahead conflicts with the head.
For an entry that stays `UNMERGEABLE`, it reports the entry's pull request, head, base commit and state to its architect once, and declares a wait on that entry (`declare_wait`).
It makes no push, dequeue, enqueue or backward move for it.
A removal that GitHub makes later is handled as above.
The daemon adds no read, wake or timer for it.

The daemon's own reading of the merged pull request, by GitHub's webhook or by its own read,
records the merge, whether the merger's completion arrived before that or after it.
A merge no longer closes the issue by itself: once the last pull request of the issue that holds
its close merges, the issue moves to `verifying`, and [the close](#the-close) says what it waits
for.

## The close

After its merge, the issue stands in `verifying`, with the Dispatch status `testing`.
It holds no admission slot, no worker starts for the phase, and the move suspends no role.
It stays there until all of these hold:

- each check of its Verification document passes at a basis that counts for the recorded merge;
- its [production check](#the-production-check) of that merge passes, where the project runs one;
- no issue beneath it is in the workflow, and no open child beneath it;
- no defect waits, and no next change is open.

The daemon then closes it and writes `done`.
The retro beside the merge holds no close, so the close on the checks does not wait for it.
Where all of that already holds when the merge lands, the issue closes at the first read of its
checks after it.
A merged issue that waits only for an issue beneath it stands in `verifying` too, so a root whose
tree still runs waits there for the rest of its tree.
A child held at `admitted` under its root starts at the root's merge, and the root's close waits
for it.
Each read of the checks also reads the issue's children from Dispatch, so a child that the
architect files holds the close as soon as Dispatch holds it.
A read of the checks that fails is made again 1 s later, then twice as long after each failure, up to an hour.
A recorded result, a new version or an approval of the Verification document, or another event that changes what the close waits for makes it at once, and so does Legion's hourly tick.
When a read of the project's checks answers, each read that began failing since the previous answer is made at once, and such a read that was in flight then and fails is made again on the short backoff, within 64 s.
So after an outage in which every read of the project failed, a close waits about a minute at most after the project's first read that answers.
That first read can itself come up to an hour after the outage ends, where no event asks for a read sooner.
A read that kept failing while other reads answered, as one issue's results can, is made at its own hourly retry or at Legion's hourly tick, so its close can wait up to an hour after its route recovers.
A read that nothing will use is not made.
When the issue leaves the workflow, the read that waits to run is dropped, unless an open production check of the issue will read it at its next look.
A role's word that the issue is done closes nothing: the close reads the checks.

An `after_merge` read counts when its first matching repository and base-branch basis names the recorded merge.
It also counts at a later merge on that same repository and base when the daemon proves that the later merge contains the recorded one.
The proof binds both merge commits, the repository and the base branch to that read.
A missing or failed proof leaves a different merge unread.
Legion reads again within the hour.
Dispatch's basis and computed result stay unchanged, so a counted fail still starts the next change.
A `before_merge` check still needs its pass at the recorded primary pull request's final head.
A pass at an independent repair's head cannot replace it.
The ancestry proof changes no `default_branch` rule.

What the close waits for is in the issue's document `close-wait.md`, and in `legion state`'s
`closeWait`.
Legion writes the document again whole at each change of the wait, and posts no message for such
a change.
The document's versions are the history, and its last version says that the issue closed and when.
Once a day, Legion tells the owning architect each term that still holds the close, with its cause,
so that it acts on it.
For example, it has an eligible agent run a check, or a person approve a reworded check.

### The next change

A check that Dispatch computes as failed after a merge, and a production check's `fail`, start the
next change of the same issue by themselves.
Legion tells the owning architect at once, and no role reports them.
A defect that a role finds after the task's last step passed starts one too: the role reports it
with the `legion` tool's `report_defect`.
A gap found before that goes back as any gap does, and in `accepting` by the owner's return.
The retro reports defects or findings from its evidence read.
It moves no work back, for any cause, and holds neither the merge nor the close.
Its task and its skill say where each defect goes.
For an open issue whose own pull request merged, it reports a missing `before_merge` pass with `report_defect`.
The checks themselves can still hold the close until their required passes stand.

If the owner stops the task and restarts it with a revised plan, the restarted work takes the eligible reports of its generation.
This applies when the task keeps its ID, or when a new task replaces a task with no implementation work.
The same applies when a person's `todo` on a root held for a stopped task restarts it at its first step.
Legion records which task carries each report.
Each later start of that task's first step names those reports, including a start held for open children, a start that waited for the tasks it needs, and a start after the task is stopped and restarted again.
No other task's start names them.
If a later version removes the task that carries reports, those reports are no longer carried.
Where the version replaces the whole plan of a stopped task and so restarts its new tasks, the first new task carries them.
Otherwise the next return of the generation carries them.
On an open next change that has not passed its last step, Legion joins them to that change the next time it judges the change, as at the controller's tick or a read of its checks, if no return carried them first.
It tells the owning architect, and that change's merge resolves them.
Where neither a return nor such a join carries them, the merge leaves them open, and they start the next change after that merge.
The restart raises the pass of a task whose work ran, not the issue generation.
A replacement task starts at pass zero.
That generation's merge resolves only the reports it carries, leaving unrelated reports open for later work.

A next change for repository work opens a new pull request of the same issue, on the same branch `legion/<KEY>`.
Legion starts from the newest merge of the run in the issue's own repository. Where the run merged
nothing there, Legion does not move the branch, and makes it at the default branch only where GitHub
has none. The conditions for moving an existing branch are below.
It runs the default steps, or the steps of a plan that its owning architect gives before its first step.
It asks no person to approve the design again.
Its own pull request needs its own pass of each `before_merge` check.
A change's own pull request merged before the issue reaches `merging` still runs the ordinary remaining task steps.
A change with no own pull request and only an external record corrected can use the independent-result route below.
It starts only after the merge of the reviewed work, and after the merger's completion.
A next change never starts while another one is open.
A `todo` on a live tree's child whose next change runs does not restart it.
The daemon keeps its generation, task, gates and carried reports, then reasserts the workflow status.
The same rule applies to a newer `todo` recovered at boot.
Legion stops no next change for a count: each next change starts as the one before it did.
The tree's architect keeps its run through a next change of its root: its pending task and a
request for approval in flight stand, and the notice `next-change` tells it of the change.
The next change is no deferral, because the issue stays open and Legion starts the work by itself.

**A next change's branch.**
Before a next change's first task, the daemon moves the issue's branch to the head of the base its last pull request merged into, as the implement App.
It moves the branch only where it stands at the final head of that pull request, or at a commit that head holds, such as the head of another task that the task that merges joined.
A branch that holds commits after the merge is left as it stands, and the owning architect is told by a `next-change-workspace` notice.
For the move, the daemon reads the repository's node id over REST and moves the branch with GitHub's GraphQL mutation `updateRefs`, at `https://api.github.com/graphql`.
Where GitHub refuses that call in a way a retry meets again, the `issue_branch` row ends rather than running again: the App's GraphQL access, a repository read that names no node id, and a coded 4xx are such refusals (`ghbranch.PermanentRefusal`).
The row logs the ERROR line `outbox issue branch refused for good and dropped, and its architect is told once a generation`, with the write, the refusal's kind and GitHub's answer.
It records the refusal in `branch_refusals`, and the owning architect is told by a `branch-refused` notice, once for each issue and generation.
`legion state` shows the refusal on the issue as `branchRefused`, until a later write of that branch succeeds.
The change's roles then start on the branch as it stands, which is behind the base, so the change's first task must merge the base forward.
A rate limit, a 5xx, a 401 or a GitHub that answers nothing is no such refusal: the row runs again on its backoff, and the roles wait for it.
To fix a refusal, let the daemon reach GitHub's GraphQL endpoint, and give the implement App `Contents: Read and write` on the repository, which its write set already asks for.

Each other task of a next change takes a branch name that no earlier generation of the issue gave, so its branch starts at the head of its base now, and not where an earlier generation left a branch of that name.

Each phase task of a next change that works on the issue's own branch, `legion/<KEY>`, tells its role to start its working copy at that branch before it changes a file, with `legion working-copy --branch legion/<KEY> --base <base> --merged-head <head>`, where `<head>` is the final head the last pull request merged, which the start of the role reads from the record, or from GitHub where the record names none.
The delivery of the task changes no working copy, and the command refuses to move a working copy that holds work origin does not hold.
Where neither the record nor GitHub gives that head, the start waits: Legion starts no role and queues no task, and the owning architect is told once, by a `next-change-workspace` notice, which head is missing.
The start runs again on its backoff, logging `outbox row waits` at INFO on its first attempt and at DEBUG after, and starts the role once the issue's merge is recorded with its head or GitHub answers one.
`legion state --json` shows the wait in the issue's `why`, as `waiting`, until the record names the merged head (a merge recorded with its head, or GitHub's answer written onto the merge snapshot).
A task of the change on a branch of its own, `legion/<KEY>.<part>`, is not told to start its working copy at `legion/<KEY>`: its task offers `legion working-copy --branch legion/<KEY>.<part>`, which makes that task's own working copy, as the task of any change on a branch of its own does.

#### A next change without a pull request

This route applies only to a next change after a retained predecessor merge.
It must open no pull request of its own and correct only a document or record outside the repository.
It resolves the reasons for the change through independent results, not through `handoff_complete` without a pull request.

1. The implementer sends the architect the exact changed record, its version and the evidence, then stops.
   It creates no empty commit or pull request, claims no completion, closes no issue and moves no phase.
2. The architect asks the issue tester through its role topic, without moving the phase.
   The tester must not have made the record change.
   Otherwise, the architect appoints another independent checker and records its identity.
3. The checker runs the carried checks on exactly that record version.
   It records actual `dispatch result` entries with the record version, surface, command, observed evidence and negative control.
   The checks keep their existing `before_merge` and `after_merge` counting and freshness rules.
   Each result must name a commit that counts under those rules.
   A comment alone never counts.
   Where the changed record is a version of the issue's Verification document that removes a carried check, there is no check to run for that reason.
   Removing a check is a weaker check, so a person approves that version; a parent cannot authorize it, on a child either.
   Until a person approves it, the version changes nothing where the newest version a person approved holds the removed check, or where no person approved any version: the change stays open and its tasks run.
   At the read of the checks after that approval, the removed check holds the change no longer, with no result recorded.
   A version or an approval asks for that read only where the issue's newest read holds an answer; after a failed read, that read's own retry reads it.
   A reworded carried check is still a check to run.
   Where a person approved a version that holds it, the rewording also waits for a person's approval.
   Where no person approved any version, the reworded check holds the change only until it passes, because Legion keeps no approved wording to compare it with.
   A carried check added after the newest version a person approved is not in that approved version, and Legion compares only with the checks the approved version holds.
   So a later version that removes such a check holds the change no longer at the next read, and one that rewords it holds the change only until it passes.
4. The checker inspects conflicting results at that counting commit.
   If the run disproves an earlier result for the changed record, it sends evidence to an authorized retractor.
   This is the original recording session, the current Dispatch claimant of the issue where that result was recorded, or a person.
   The recording issue is not necessarily the issue that owns the check.
   A replacement checker has no authority merely because it is the checker.
   The authorized actor uses `dispatch result --retract <id> --reason '<old/new versions and why disproved>'`.
   Any failure that still applies stays recorded.
   If no authorized session can act, the architect asks a person for the authorized retraction.
5. The checker sends the evidence back, without a `test` handoff or `handoff_complete` outside its assigned phase.
   The architect reads `dispatch results --issue <issue>` and confirms a standing pass for each carried check the document still holds.
   The change stays open if such a check has no result, or its answer is unread or unknown.
   An invalidated sole pass, an unresolved conflict or a failing carried check also keeps the change open.
   Defects and requests keep their existing withdrawal requirements.
   A production check's reason resolves only where a fresh read of the change's own generation passes every `after_merge` and `default_branch` check that names no `ci_check`.
   A read belongs to the generation the issue stands at when the read begins, whenever it was queued.
   Where the read names no such check, only the merge of the change's own pull request ends the change.
6. Once every carried reason resolves, Legion ends every task of the change and returns the issue to `verifying`.
   No fresh reviewer or architect acceptance step follows.
   The remaining [close conditions](#the-close) still apply.
   Legion opens a new production check at the retained merge where the project runs one, once no issue beneath remains in the workflow.

Repository work still needs a new pull request and the normal task steps.
An own pull request merged before `merging` also keeps those steps.
An initial code-free root whose work merges through its children still uses its existing empty-commit/pull-request procedure.
An old pull request approval certifies no changed external evidence.

A next change that opens no pull request can end when every reason it carries is resolved.
Every reason, including a withdrawn report, still requires a counted verification-results read of the active change's generation.
The read that created the change belongs to the prior generation and cannot end it.
A read queued before the change can supply that fresh read if it starts after the change begins.
A read already in progress when the change begins keeps its earlier generation and cannot end the change.
Withdrawing a reason of an active change requests that read immediately, without waiting for an unrelated result event.
A parked change stays parked: neither a withdrawal nor an already-queued read restarts it or requests a new read or work.

A production failure needs a fresh production assessment at the merge the change retained, not just a new read of verification results.
Recovery also requires a fresh read in the change's generation in which every check the production look runs passes.
That set must be nonempty; a pass outside it cannot replace those passes or the bound assessment.
Recording a result for an `after_merge` or `default_branch` Verification check with no `ci_check` requests that assessment while the change remains open.
The daemon delivers its task to the checking role, using the production-check opening, look ID, pending wake and whole-check bound.
The task names the carried production failures it assesses.
Its delivery, retry after a failed checking claim, daemon recovery and fresh-session replacement keep the same change generation and retained merge.
A failed assessment can be assessed again after another recorded result.
Each fail report reads the check's own issue's Dispatch event-log position before applying, as does a final pending report that closes a current reassessment.
Results at or below that report prefix, including the failed look's own result and sibling results recorded before it reported, request no new assessment of that retained merge across generations.
The prefix is not an atomic cross-store close: another writer can commit after the read and before local close.
If consumed after close, that result can request one eligible look; if consumed while the look is open, it is spent without another look on redelivery.
Failure to obtain a positive position refuses the closing report so the caller can report again.
Older rows and report facts have an unknown prefix, 0, and keep their unfenced trigger behavior until a new closing report supplies one.

Pending and failed assessments preserve the change's unfinished work, including a planner at work or a wait for an open child.
If the checking claim later takes a phase task, that task owns its failure; a remembered assessment does not.
An assessment wake cannot retry a failed or held phase worker.

A final pending report closes the assessment as `not_run`, which also proves no recovery.
A later recorded result can request another look of that assessment without ending the change first.
Redelivery and repeated reads start no assessment loop.
An old pass, a pass of another merge, or a report naming another assessment or a superseded look proves no recovery.
The current look can still report after its timeout until another look replaces it.

Once a fresh pass and a fresh verification-results read resolve every carried reason, the change ends in `verifying` at the same generation.
Its own tasks end, but no child's work is cancelled.
Legacy records with no failure merge or assessment identity cannot establish this no-pull-request recovery; a corrective merge still ends their change normally.

If the change instead opens and merges a corrective pull request, that merge ends the retained-merge assessment.
The assessment keeps its actual failed or `not_run` outcome, but no longer holds the corrective merge's close or starts another change.
The corrective merge needs its own production pass, and every ordinary check of the same generation still needs its pass.

### What changes a check, and who else closes an issue

Only a new version of the Verification document that a person approves removes or rewords a check,
and Legion closes nothing over a fail.
Work that is owed after the merge and is no defect is a check of the Verification document whose
`when` is after the merge, which the owning architect adds before its acceptance.
Legion keeps no second list.
The owning architect's `done` on a child whose pull request merged is set back: such a child closes
by its checks.
A child held with its task stopped before its merge does not await its merge, so the merge moves it
nowhere, and its owning architect's `done` then stands it in `verifying` at that merge, where its
checks decide its close.
Where that cannot be done (a next change of it has merged no pull request of its own, another task
of its plan is not done, a pull request of its set holds the close, or the daemon's boot has still
to take the running issues' links), the child stays held and the set-back says why.
`close_root` is refused for a root whose own pull request merged, which closes by its checks.
Where its architect judges the rest moot, it withdraws each defect with its reason and asks a
person, whose `done` closes the root.
A root held before any of its work ran — its task stopped, or its claim failed, before any worker
of it began a turn — closes by its architect's `close_root`, as a root that started no phase does:
no claim of the root but its architect's ever began a turn, no branch of its plan holds a commit
its default branch lacks, and no pull request of it is open. Every other held root ends through
its workflow or a person.
At the close, Legion may open the [retro after a close](#the-retro-after-a-close).
A later request for new work can start the next change described below.
A `fail` recorded later on an issue that Legion closed by its checks sends the controller one
notice, `closed-check-failed`.

**New work on a merged issue.**
A request for new work on a closed issue whose work merged starts one next change of it, never a
new run of its tree.
A request is a person's, an operator's or the controller's `todo`; an architect's `rerun_child`, or
its `release_children` of a parked child; or a person's approval of a parked root's spec.
A `todo` on an issue in `verifying` is a request too.
The approved design gate, the branch and the other issues' work stay.
Before the change ends, its owner writes the requested work as checks of the Verification document
that run after the merge.
It reads that work in the comment that begins `Reopened after an early close:`, or else in the
reason of whoever asked.
A request of a person ends with no pull request only on that person's `done`.
Another person's `done`, or a session's, closes the issue and leaves that request open.
Legion's message on the issue names each request left open and who ends it: that person sets the
issue to `icebox`, then to `done`, which starts no change.
The next request on the issue carries an open request on.
A request that waits for its merge read, or that Legion keeps for a child its tree cannot place
yet, ends the same way.
Where Legion could not tell who asked, as for a `todo` a session wrote or one through the
operator's grant, any person's own `done` ends the request.
A request of the controller or of an architect ends so when the owner withdraws it with evidence
that the work is done.
Where the record shows no merge, Legion first looks for one: in the issue's links, in its checks'
results in Dispatch, and on GitHub.
Where it finds none, it starts nothing and tells the controller (`merge-unread`).
A person then ends the wait in one of two ways.
They link the merged pull request to the issue (`dispatch issue-update --external-links`).
A link counts only in the issue's own repository, or in the one Dispatch resolves it to.
Or they confirm that the work never merged: they set the issue to `backlog`, then `todo`, in
Dispatch.
A `backlog` by anyone else leaves the issue closed, so its next `todo` waits again.
A `backlog` that Legion reads only in its boot listing is that person's own where the issue's event log shows the person made that change, so it confirms that the work never merged.
Where the log shows no person, it names nobody and leaves the issue closed.
That holds for the operator's `legion issue status` too: under `controller: operator`, the
controller's agent holds the operator token as well.
For a closed issue, only that confirmation runs the tree again whole, as a new generation from its
architect.
An issue parked before it closed is no closed issue: where its record shows no merge, its `todo`
runs its tree again as a new generation, from its architect.

## The production check

Where your project asks for it, the close also waits for a production check:
`projects.<KEY>.production_check` in `legion.yaml` takes `off` or `tester` and is `tester` by
default.
The check opens at the first read of the issue's checks after its merge that counts, where no issue
beneath it is in the workflow.
A read counts only when each check's basis counts for the recorded merge under [the close rules](#the-close).
It opens at no read where a check fails or a defect waits.
A next change opens its own production check when it merges, or when it ends
[without a pull request](#a-next-change-without-a-pull-request) at the retained merge.
The tester is handed it in its own session or, where the issue's plan had no tester step, a fresh
one.
A project that sets `off` opens no check, and its close waits for none.
In such a project no role runs a check after the merge: at the merge, the owning architect is told
each such check, and that it must have an eligible agent run it.
In such a project the close of a child retires every claim of the child and releases its pod, and
the close of a root suspends every claim of its tree for the linger, whose end retires them, but for
the agent of a [retro after the close](#the-retro-after-a-close).
The loader refuses any other value, naming the key and the value it read. The check's record
carries the role, written when the check opened, so changing the setting leaves an open check with
the role it started under, and only that role may report on it.
The look's task names each check of the issue whose `when` is `after_merge` or `default_branch`
and that names no `ci_check`, and the checking role runs each of them at each look.
The production check keeps the recorded merge's identity, even when a read counts at a later containing merge.
Only the look's production target and its `after_merge` result basis use that accepted later merge.
The task lists the recorded pull request and its merge separately from that production target.
Checks owned by CI contribute to that target even though the task does not list them as work for the look.
A read that counts at a later containing merge does not by itself open a second check beside the open one or restart that check's current look.
A check whose `subject` is `code` is recorded at a commit of the merge's branch that holds the task's result basis.
A check whose `subject` is `production` or `graph` is recorded at the commit `dispatch results` names as its program's deploy: the build that the live system runs, which holds that basis.
The task keeps the recorded merge as the result basis for `default_branch` checks.
A pass of a check after the merge comes from CI, another program, or an agent that made no commit
of the change, never from the implementer: the tester qualifies.

**A check that reads production.**
A check whose `subject` is `production` or `graph` is decided by the current deploy of the program it reads, which Dispatch holds only where the deployment records that program's deploys there (`deploy.recorded`).
So mark a check `production` or `graph` only for a program whose deploys the deployment records in Dispatch.
A deployment whose delivery settings read `null` (`GET /api/v1/settings/delivery`) has set no deploy repository in Dispatch.
A check marked for a program whose deploys nobody records reads `unknown` with the reason `no_deploy`, so the close waits for it, and the owning architect is told once a day.
A check with no `subject` reads as `code`: a pass recorded at a commit of the merge's branch that holds the merge decides it, and no deploy does.

Each look of the check reaches the deploy as your deployment instructions say (the merge commit
published to your deploy role, with no reply awaited), reads whether production carries the merge,
and ends one of three ways:
`pass`, once the agent drove the change in production through a user's own access path, drove each
requirement of the issue only the deploy can show as the requirement names it, and recorded a
result of each check the look's task names, naming what woke the look (Dispatch keeps the results:
the pull request's one `Checks:` line names `dispatch results --issue <KEY>`, which shows them, and
the pull request's full head commit);
`pending`, when production does not carry the merge yet, or an observation a requirement names has
not happened yet;
or `fail`, a requirement observed as not met, or a defect of the change, naming the issue, the pull
request, the merge commit, what it drove and what failed.
A `fail` starts the next change of the issue ([the close](#the-close)) and goes to no controller.
The record is those results and the pull request.
Each look's report gives `check_opened_at`, the RFC 3339 opening time its task gives, with the stored microseconds unchanged, and `look_id`, the secret id of that look, which only its task gives.
The daemon takes the report's look from that id, never from the turn the agent is in, and it refuses a report with no look id, or with an id that is not the current look's, and records nothing.
`check_opened_at` selects the production check report.
Without it, `handoff_complete` is a step completion or a report of the retro the agent serves.
The daemon refuses a step completion with `CHECK_LOOK_NOT_SERVED` in `done`, or in `verifying`
while the agent's claim serves a look. A refusal records nothing.
A look's task ends when its look ends, and the daemon sends no task of a look that has ended.
A child's open checks stay open when it re-enters, and a root's when it is re-admitted.
The daemon closes each open check as not run when it starts a next change.
After re-entry or re-admission, the earlier run's checks close as not run when the new run's merge opens a check that replaces them.
Leaving the workflow without such a merge also closes them as not run.
If the bound of one of them comes due during the re-entered or re-admitted run and no look of it is open, the daemon closes it as not run instead of starting its last look.
A merge into a stacked base provides a replacement at departure only if a later merge has already brought the change into the default branch or a branch that is not another issue's.
Checks of different merges in the same run stay open together; the close waits for each one.

Nothing waits for the deploy, and the agent names its own next look. A `pending` on any look but
the check's last carries `wake_at`, an RFC 3339 time: when the agent wants to look again. The
look ends, and the checking session stays live and reachable between looks.
Once every role is idle for the deployment's ordinary idle-release period, the daemon checks the
workspace, stops its processes and frees the pod. Unpushed work or another active role keeps it.
The conversation stays in the session database. A role-topic message, direct Envoy message or
Dispatch-routed human comment or answer reaches the live session, or resumes that same session
after release. No controller resume is needed, including for a done issue or a lingering tree.
A message changes no check, look identifier, next-look time, bound or verdict and opens no look.
At the named time, the same session takes the next look. A time less than 60 seconds ahead becomes
60 seconds ahead, and a time at or after the
check's own bound starts no look of its own, because the look at that bound already stands.
Nothing else starts a look of an open check: no deploy run, no Dispatch `issue.deployed`, no Dispatch build and
no daemon boot, and the daemon reads no deployment's production workflows at all.
A look is bounded at two hours, and a look nobody reported — its two hours or a hold the
operator or the controller put on the agent — starts the next look two hours later. An agent
whose claim fails, in a look or after it ended, backs the check off: the next look comes two
hours later after the first such look, and twice as long after each failed look in a row after it
(four hours, eight, and so on, never past the check's bound), until a look the agent reports sets
it back to two hours. That look tries the agent once more, with one attempt left of the budget its
failure spent, so an agent that cannot start is launched once a look rather than a whole budget's
worth of times; a failure that spent no budget, a provider error's, starts a fresh run. The
architect is told of each such failure, with its cause, how the agent's last pod ended and when the
next look tries it. An operator's `legion claims retry`, or the controller's retry or fresh session,
gives the agent its whole budget again. A look that began before a pause of the project ended
counts its two hours from the resume, or from its agent's last ready after the resume where that is
later, and counts nothing while that agent is still starting.
The whole check is bounded at `production_check_hours` (336, fourteen days, by default), counted
from its open: the look at that bound, if it starts, is the last.
On the last look, a requirement still unobserved is `pending`, which closes the check as not run,
and the agent writes so on the pull request.
A requirement observed as not met is a `fail`.
A check closed as not run is no pass, so the issue stays open, and its owning architect is told
once.
After that, each result recorded for a check without a pass opens one more look.
`legion state` prints how many checks
are open and the oldest of them, with when its next look is due.

A child's close deletes its pod, or the end of its retro after the close does, and the disk goes
with it.
Where a merged child closes while a production check remains open, its waiting checker stays
messageable. Ordinary idle release frees its unused pod, and a message or scheduled look resumes
its saved session. When the last check closes, the ordinary close takes the remaining resources.
Independent operator/controller holds, a project pause, a new run, and failed or retired claims
keep their existing rules. An open check makes no other role of a done issue wakeable.
A root's close releases any admission
slot its issues still held, which happens once no other issue of its tree is still in the
workflow, and the finished tree **lingers** for
`linger_hours` (72 by default) in case work resumes, each member's conversation kept in the session
database.
Its Sandboxes are deleted at the root's close unless an open production check or retro still uses
that member's session. Ordinary idle release frees such a member's unused pod. A message or
scheduled look resumes the saved checker without reopening the issue or tree.
Closing a root yourself
from the Dispatch dashboard lingers the tree at once, children and all: your decision outranks
that order. What a stop keeps is the conversation and whatever was pushed to the issue's branch: a
workspace lives as long as the pod it was provisioned in, and the next pod provisions it again
from that branch. Setting a done root back to `todo` starts one next change of it where its work
merged, and runs its tree again as a new generation, from its architect, only where a person
confirmed that its work never merged ([the close](#the-close)).

## The retro after a close

An issue can close before its retro. An architect can end a child with `done`, and you can close
an issue, also one that waited in `backlog`, `icebox` or `triage`. When an issue that Legion
started closes and its last run had no retro, Legion runs that retro after the close. An issue
counts as started when its own first phase, or the first phase of an issue beneath it, started.
An issue whose last run had its retro gets no other, and an issue that Legion never started gets
none. A move to `backlog`, `icebox` or `triage` starts no retro: the close after it does.

Legion gives the retro to the agent that does the issue's retro, as the `retro` row of the table in
[Phase workers](#phase-workers) names it. That agent works in the session that Legion kept for it.
Where that agent never started, Legion starts it for the retro. A retro that runs when the issue
closes keeps its turn and counts as the run's retro. The close keeps the agent and its pod while
the retro runs. An issue that waited in `backlog`, `icebox` or `triage` has no pod at its close, so
its retro resumes the kept session in a new pod.

The retro's task says that the issue is closed. The retro moves the closed issue nowhere, and the
daemon refuses a backward move of a closed issue. A requirement that the retro finds unmet goes to
the architect of the tree's root, which puts it to you as one decision. A requirement that another
open child of the same parent carries is pending and goes to no one. If the issue is still open but
its pull request merged, the retro reports an unmet requirement as a defect with `report_defect`,
which starts the issue's next change. A pull request that merged into another issue's branch or a
join branch is the exception: that issue stays in `merging` until you, or for a child its
architect, end it with `done`, or, after a merge into a join branch, whose change is on no base,
until a later merge of the task's branch, so its retro sends an unmet requirement to the architect
of the tree's root, as after a close.

The retro ends with its report, which rates the plan as every retro does, or 24 hours after it
starts, with no rating. A `todo` that runs the issue again also ends it. The issue's status stays
as the close left it. `dispatch steps --issue <KEY>` shows the retro as a run of the issue's retro
step.

The retro holds no other issue. The linger of a finished tree ends at its deadline, as it does
with no retro: Legion hands over each child that waits and closes the rest of the tree. Only the
retro's agent and its pod stay. When the last retro of a tree past its linger ends, the tree
closes one hour later, so that a finding the retro sent at its end still wakes the root architect.

## Supervision

The daemon counts what goes wrong with each agent: launches that fail, deaths while it had work
outstanding, prompts it acknowledged without taking a turn, and the times it was relaunched for
that. When a phase worker runs out of a budget, its claim fails without holding its task.
The workflow core owes the worker another start until `launch_failure_limit` failed attempts of
the same run. At the limit, the architect receives `worker-restarts-stopped` and can escalate to
the controller for a retry. A root's architect that runs out goes to the controller. The controller
restarts the tree if it finds no cause or the cause is gone. Otherwise it asks whether to park the
tree. A child's architect that runs out holds nothing. The architect above it is told and takes
the child's notices. The daemon starts the child's architect again, with fresh budgets, at the
child's next phase start.
[Troubleshooting](/legion/legion/troubleshooting/) shows how to see each of these.

**A claim whose launches keep failing waits out the hour.** The daemon also keeps the moment of
each launch failure it counts. A claim with `launch_failure_limit` failed launches within the last
hour is not launched again until the oldest of them is an hour old, and it takes no turn of the
wake pacing while it waits, so a role that cannot start takes no turns from the roles that can.
The workflow's own retry of the failed claim, such as the one a start makes every minute while its
task cannot be delivered, starts the launch budget over but launches nothing inside that hour. The
claim waits `launching` with no process, and the daemon logs one WARN line, `supervise: this
claim's launches failed launch_failure_limit times within the hour; …`, with `failedLaunches`,
`limit`, `until` (the moment the claim is launched again) and the `cause` of the latest failure.
`legion state --json` shows the claim's `wake` as `launch-held`, due at that moment, and does not
list it under `wakesWaiting`, which holds only the wakes the pacing lets out in turn. Only the
agent's ready, a retry by a person or the controller (`legion claims retry`, with or without
`--fresh-session`, or the controller's retry or fresh session), or a person's re-admission of the
issue (a move of it, or of its tree's root, back to `todo`, the controller's restart of a tree
among them, but not an architect's `rerun_child`) clears the count: each launches the claim at
once, a claim already held for the hour too, and a phase worker, whose retry starts its phase
again. A re-admission clears each claim's count once, at the first of its starts to reach the
claim, whatever the claim is doing then: a claim still running when the person moves the issue
back takes it there. The daemon's next attempt of the same start, every later phase's start, and
the daemon's own restart of a failed architect later in the same run leave the failures counted
since. The project controller's own claim is held the same way: its keeper's retry launches
nothing inside the hour, and the operator's `legion claims retry` of the controller, which the
daemon otherwise leaves to the keeper, is taken while the controller is held and launches it at
once.

The daemon says why the claim failed rather than leaving that in its log alone. It keeps one word
for it — the runtime refused the launch, the process died, the agent never registered, its plugin
was stale, its prompt retirements ran out, or a provider error ended its turn — with the sentence
written beside that word, the moment, and the four counts against the limits above. The
architect that owns the issue reads it on the claim, the controller reads it with the limits
beside it, and the notice of the hold carries it as well, so the first reader of a hold already
knows what ran out. The held issue names the phase the hold took it out of.

Four moves release a held issue. The architect's own retry puts it back in that phase. Setting a
held root to `todo` releases the hold the same way, whether you move it in the Dispatch
dashboard, the controller sets it, or an operator runs `legion issue status`: the issue returns to
that phase and its worker starts again at the same generation, in the same pod and at the same place
in the admission line. Where the pull request's head is red, the issue goes on to implementing
instead, and a held review whose round is already decided goes where that decision sends it; the
board then shows the phase the issue ends in. Starting the worker's claim in a fresh session
does the same at the cost of that session. A restart, the root set to `backlog` and then to
`todo` by a person or an operator, runs the whole tree over as a new generation where its work never
merged, which is the move for a tree that must start from its architect. Where its work merged, the
same pair starts one next change of the root ([the close](#the-close)).

**The Dispatch claim of a session the daemon leaves behind.** A fresh session leaves the claim's
old session behind, and so does a retry or any other start of the claim in a new session. The
daemon then releases the Dispatch claim that the old session holds on the claim's issue, so the
new session can claim the issue. It leaves that claim where the operator holds the issue's tree
(an operator's root spawn opened the tree under its root's key, and the tree's cleanup is not yet
confirmed), and the issue's record says why (`operator-tree`). It also leaves the claim, and writes
nothing, where the workflow does not record the issue: an operator can put a claim on such an
issue with `legion claims spawn`. A move of an issue out of the workflow, to `backlog`, `icebox` or
`triage`, releases the Dispatch claim that a session of the issue's tree holds: the current
session of a claim of the tree, or a session that such a claim left behind. Dispatch keeps a claim
while it reads the holder as live, and refuses the release with 409 `ISSUE_CLAIMED`. The daemon
tries again for up to an hour. A release that leaves the claim of an issue the workflow records
writes why into the issue's record, and the `legion` tool's `read_record` returns it as
`claimLeft`: the holder, the reason and the time. The reason is one word, such as `person` (a
person holds the claim), `other-tree` (a session of another tree holds it) or `held-an-hour`
(Dispatch refused the release for an hour).
[Contract entry 20261127202231 (claim-left)](https://github.com/cybermonklabs/legion/blob/main/packages/daemon/internal/api/contract_20261127202231_claim-left.go)
lists all eleven reasons.

A launch failure that is charged is spaced from the next try by a backoff: 2 s after the first,
doubling after each further one, each wait drawn between half its step and the whole of it. A
launch the runtime refused is tried again after it, and so is a process that died or was retired at
its registration deadline, so the three tries of `launch_failure_limit`'s default span three
seconds at least, never the moment one fault lasts. The wait logs `supervise: waiting before the
next launch` with its length. The try it waits for is stored, with the charge, before the wait
begins, so a daemon stop during it forgives nothing; the next boot launches the claim again.

**What the daemon records of every worker.** Each agent's claim carries a step record: when the
daemon last saw that agent step, when the turn that step belongs to began, and the tool call it is
in — the tool, the call id the stream's start and end frames pair by, when the call started and,
once it has, when it ended, with the arguments' length and a fingerprint of them, never their
text, since a shell command routinely holds a credential. It is what says a worker mid-turn is
still moving, and a call that carries a start and no end is the shape a turn that stopped moving
leaves behind. The daemon's own backstop reads that record and nothing else before it ends such a
turn (`worker_stall_backstop_hours` in
[legion.yaml](/legion/legion/running-legion/#legionyaml)), and a person reads the same record
three ways: `legion state`'s `agents in a tool call` line, which names each working claim in an
open call by issue and role ([Observe](/legion/legion/running-legion/#observe)); `legion claims
list`, whose last column is that call for each claim, the project controller's — which is on no
issue, and so on no part of the `legion state` line — included; and `GET /legion/v1/state`, the
bytes `legion state --json` prints, under `issues.<KEY>.architect.step` and
`issues.<KEY>.workers.<role>.claim.step`.
