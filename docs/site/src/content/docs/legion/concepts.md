---
title: Concepts
description: The controller, architect, task plans and workers, admission, independent evidence, protected merges and verified close.
sidebar:
  order: 2
---

Legion has a few moving parts. This page names each one and says what it does, so the rest of the
section can use the words without stopping to explain them.

## The pieces

- **The Legion daemon** is one process an operator runs with `legion start`. It reads Dispatch's
  issue events and GitHub's pull request, review and CI events. It reconciles Dispatch's task decisions
  and starts and stops the agents that do the work. It keeps its own launch records in Postgres, so a
  restart can recover running work. Workers prepare and push branches for implementation and join tasks.
  The merger merges the pull request assigned to its task under the repository's rules. The architect decides whether to close obsolete pull requests. The daemon opens no pull request.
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
  that wrote it. To start an implementation task, the worker follows the branch instructions in its brief.
  `legion working-copy --branch X --from <revision>` creates a missing branch through the GitHub REST API.
  The start revision is the first input commit in the brief, or the default branch tip if there are no inputs.
  A pull request or push on the issue's branch counts only in the issue's repository, which under
  `repository_renames` is either name of a configured pair. A pull request's head branch must live in the repository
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

- a `triage` issue with no parent or a parent of another project, labelled `legion` by an agent
  session, to admit, park or leave to you (a person's label on such an issue is queued by the
  daemon: the issue moves to `todo` without the controller);
- a tree its own architect escalated, or one whose architect ran out of launches.

The daemon also wakes it when an admission slot frees and on a timer, every
`controller_wake_interval_seconds` (an hour by default), and on its first turn of each UTC day the
controller posts a report on what Legion finished, closed and is running. A free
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

The controller can set `todo`, `backlog` and `icebox`. It can pause verification but cannot close
an issue. Its `todo` resumes a stopped child that is not a tree root; on a stopped root it is
refused `409 ROOT_STOPPED`: only a person's `todo`, or a person's approval of the root's current
primary spec, resumes a stopped root. It reads pull requests as the review App.

## Trees and the architect

Every issue Legion admits becomes the root of a **tree**, and an **architect** owns it from
admission to close. The architect:

1. claims the issue in Dispatch, so no other session works it alongside Legion;
2. extends your issue's spec in place, writing each open question as an ask block for you to
   answer;
3. chooses a task plan and how its work will be delivered;
4. asks you to approve the spec (the [design gate](#the-design-gate)) and releases the children it manages;
5. acts when a task is blocked or keeps returning with the same findings;
6. gives the acceptance named by the plan, using the agreed requirements and the evidence at the assigned revisions.

A child issue runs its own selected plan or the project default. Dispatch keeps the child's work and evidence on that issue.

Size pull requests to deliver the work most efficiently and reliably, with no preference on their number.
Each round tests a large pull request whole again; one failure holds all the work, and the request merges late.
It can also conflict with the default branch.
Many small pull requests each cost a workspace, an admission wait, review, CI, a queue wait and a deploy.
They can conflict with each other, and dependent slices run in sequence.
A child can wait on a sibling's code by linking to that sibling before you release the child (see [Admission and the `legion` label](#admission-and-the-legion-label)).
Use `dispatch issue blocker add` to record the dependency between the existing issues.

**Each child gets an architect of its own.** The daemon starts that architect when it admits the child. The parent architect reviews the child's spec. Questions only you can answer go to the root architect, which asks on the root.

A ready child can start after an ancestor signs off, without waiting for the ancestor to merge.
The child's dependencies, the tree's design gate and admission capacity still apply.

A parent plan can bind a task to an existing child with `issue="dispatch://WIDGETS-43"` in its `plan_task` block.
Tasks that name that input wait for the child's verified close.
Independent parent tasks can run and merge while the child is open.
The parent stays open while any child remains open.
For a check that needs child code, the parent records its own result and the tested base containing the merges it needs.
Use the actual revision checked in each repository. For a check that depends on a deployment, record which deployment contains the required work.

## Task workers

The daemon starts workers for ready tasks in the issue's [selected plan](#the-plan-of-an-issue).
Independent tasks with different agents can run at the same time.
A reused agent runs one task at a time.
The project default runs a planner, then an implementer, then a tester and reviewer together, then the architect's acceptance.
A custom plan runs the tasks it names.

Under Kubernetes, the pod and the role's session have separate lifetimes.
The daemon keeps an admitted issue's pod between turns and does not release it for idle time.
A worker can keep its saved session across assignments and pod replacements: a later launch can resume the recorded session in a new pod, or start a fresh session when the recorded session is unavailable or the launch requires a new one.
Pod deletion does not save the working copy, so durable work belongs in pushed commits or Dispatch.
When a claim is over, it is `queued` and no longer holds its role.

An architect can ask the Legion tool to `take_task` on another issue by giving the original issue key and task key.
The taking team uses its existing capacity, and the task, worker reports and results stay on the original issue.
The daemon checks that team's repository access and tools, and Dispatch checks the task's original approval and custody.
Use `@plan` as the task key when taking the issue's plan.
Plan authority belongs to the current holder of that task.

| Role | What it delivers |
| --- | --- |
| Planner | A plan for the tasks that use it. |
| Implementer | Working changes and their exact revision. It opens or reuses the pull request if its task merges separately. |
| Joiner | A revision that combines the named inputs, including any conflict resolution. It prepares the pull request if the join merges. |
| Tester | Results from exercising the assigned revision, with evidence and a verdict for the tasks it checks. |
| Reviewer | A review of the assigned revision and a verdict for the tasks it checks. |
| Architect acceptance | A decision against the agreed goal, requirements and checks. Only the assigned architect gives it. |

Workers report against their current attempt in Dispatch.
When a check fails, it names the failed tasks if it attests several.
Dispatch waits for the checks whose launches it already confirmed on any of the same attempts, then sends their findings together.
Each named unmerged task returns once. When it reports a corrected revision, its dependents use that revision.
An applicable continuous integration (CI) failure reaches the implementer at once, and checks already running send their findings to that fix.
After three failed rounds the agents plan the fix together and keep working.

The merger and retro can start together when a planned merge's required results hold.
The merge follows the repository's protections. The retro holds neither the merge nor issue close.
An incidental defect found during merge or retro goes to the architect. A defect in delivered work becomes a new task on the same issue.

### The plan of an issue

Write a `plan_task` block for each runnable task in the issue's `plan.md` document.
Give it a unique lowercase ID, one `role` and text that describes the result and how to check it.
`needs` gives the task's prerequisites. `attests` gives the tasks whose work a checker judges.
Use space-separated Dispatch references for both.
`attests` names task blocks in the same plan.
`needs` can name a task block in a different issue or project, such as `dispatch://WIDGETS-43/artifact/plan-md#b-index`.
Use `dispatch://WIDGETS-43/tasks/default/review` for the original `review` task of a documentless default plan.
An issue reference such as `dispatch://WIDGETS-43` waits until every planned merge has reached its protected base, or until verified close when the issue has no planned merges.
Dispatch refuses missing references and dependencies that would form a cycle.
`agent` identifies an agent to reuse across tasks. Omit it for a fresh agent on a new task.
An available agent normally keeps a retry of its own task. An implementation author assigned to check that work gets an independent replacement.
Use `model` to select a model the deployment lists in `legion.yaml`. A task's model overrides its role's model.
A custom task role can come from a `plan_role` block or the repository's `.legion/roles/<role>.md`.
A role block comes from the selected plan version. When that version gives no block for a
custom role, the daemon resolves its repository file from the default branch at launch.
The daemon puts the pod instructions first and the common instructions last. For `planning`,
`implementation`, `testing` and `review`, it puts Legion's instructions for the type just before
the role's own text. For `design` and other custom types, the role's own text follows the pod instructions.
See [Guides for your repository](/legion/legion/repository-guides/#a-file-that-defines-a-role-of-its-own) for the file format.

`merges="true"` gives a task its own merge. `merges="false"` keeps its output available for another task to deliver.
Without a mark, a top-level task with changes merges separately when no other producer needs its output.
An ordinary dependent of a separately merging task waits for its delivery.
A check or a join can use the reported revision before it merges.
Use an explicit `joiner` task to combine multiple unmerged inputs and resolve conflicts at their recorded revisions.

By default, this release of Dispatch refuses a write that brings `role`, `agent`, `model`, `fixes_defect` or `attests` into a document that holds none of that field.
A document that holds one keeps it, and takes it on its other tasks too.
Where the Dispatch servers of a deployment run with `DISPATCH_CREATE_HELD_PLAN_FIELDS=on`, an agent can write all five through the API.
The next release takes them by default.
The `workspace` schema names `issue` for the issue's shared copy, `worktree` for a separate working copy and `pod` for a separate pod.
Leave `workspace` and `pull_request` out of authored plans until the deployment supports writing and using them.

This example adds JSON output to the `inventory list` command.
Substitute your issue key for `WIDGETS-42` in the references.
Publish it to Dispatch as Markdown named `plan.md` and select that version with the `legion` tool's `register_plan`.

```markdown
:::plan_task{#a role="implementer" agent="inventory-json" merges="false" size="45"}
Add JSON serialization for the inventory collection. Cover empty inventory and an item with a name containing a quote. Report the revision with the serializer and its tests.
:::

:::plan_task{#b role="implementer" agent="inventory-cli" merges="false" size="35"}
Add `--format json` to `inventory list` and document the flag. Keep the existing table output as the default. Report the revision with the flag and its argument tests.
:::

:::plan_task{#j role="joiner" agent="inventory-join" needs="dispatch://WIDGETS-42/artifact/plan-md#b-a dispatch://WIDGETS-42/artifact/plan-md#b-b" merges="true" size="20"}
Combine the reported revisions of A and B. Connect the flag to the serializer, resolve conflicts, and open the pull request from the joined result. Report its exact head.
:::

:::plan_task{#t role="tester" needs="dispatch://WIDGETS-42/artifact/plan-md#b-j" attests="dispatch://WIDGETS-42/artifact/plan-md#b-a dispatch://WIDGETS-42/artifact/plan-md#b-b dispatch://WIDGETS-42/artifact/plan-md#b-j" size="25"}
At J's exact head, run `inventory list --format json` against empty inventory and an inventory with a quoted name. Parse the output as JSON and compare the values with the fixture. Run `inventory list` without the flag and verify the table. Name A, B or J in any failure, according to the work that needs repair.
:::

:::plan_task{#r role="reviewer" needs="dispatch://WIDGETS-42/artifact/plan-md#b-j" attests="dispatch://WIDGETS-42/artifact/plan-md#b-a dispatch://WIDGETS-42/artifact/plan-md#b-b dispatch://WIDGETS-42/artifact/plan-md#b-j" size="25"}
Review J's assigned pull request at the same head as T. Check the serializer, command behavior, and the integration against the task results. Report which of A, B or J needs repair if you request changes.
:::
```

A and B can start together. J starts after both report ready work.
T and R can then check the same joined head before J merges. They have fresh agents because they leave `agent` unset.
If T fails A, the agents whose checks on the same attempt already started can finish their reports. A returns once with the findings.
B stays done, and J, T and R use the corrected work when A reports again.

Each named test and review has to stand at merge. Each included implementation task needs a current pass from an agent who wrote none of that task's implementation.
Only the architect-only experiment group waives independence. Architect acceptance does not supply a test or review attestation.
Cancelling an attester leaves any missing evidence visible on the pull request.

Publishing a version leaves the selected plan in place until the architect selects the new version.
A changed role, model or agent applies on the next attempt. Task text takes effect in the next brief.
Cancellation ends the named attempt. For unmerged implementation, publish an archival tag and record the repository, tag and retained revision so Dispatch can verify the remote tag before cancelling.
Keep the tag. Dispatch identifies obsolete pull requests for the architect to close.
Cancellation and manual close create neither delivery nor a check pass. An all-cancelled plan does not run the default.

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
Every other hold on a start still holds it. `admission_p0_bound` can gate new P0 grants at a whole
number from 1 to 2147483647: at the bound no further P0 issue takes a slot, and a lower bound takes no
slot back from the P0 issues that hold one. It has no value unless the configuration gives one, and a
person can set or clear it while the daemon runs with `legion project set-p0-bound` and `clear-p0-bound`.
At the bound, a P0 issue waits in delivery-rank order.
The cap and the bound are gates on a grant: neither takes back a slot that an issue holds, and a slot
that a declared wait released comes back without passing either (below).

The issue takes a slot at admission. Admission and task readiness are separate.
A task waiting for an input does not serialize the issue's independent tasks.

On a positional plan, a wait on another issue in a phase that keeps a slot is the exception: a started issue whose own first phase
waits on an open child holds no admission slot, and neither does a started issue with an unfinished
`blocked_by` dependency.
The daemon takes its slot back and puts the issue in the waiting line within its band of Dispatch's delivery rank, among the issues whose work came back, oldest first.
When the daemon sees the wait end, the issue can take a free slot again.
It waits behind earlier bands and ahead of the new starts in its own band.
An issue on a task plan keeps its slot through a `blocked_by` wait: a slot reserves capacity for its issue
during waits, and only a stop, a close or a refusal of a grant that Dispatch has not committed releases it.
While Dispatch shows such an issue blocked, the daemon starts none of its blocked work.
When the blocker's qualifying outcome comes, the issue goes on in the same slot, with no second grant.
On a task plan, an open child alone starts no new wait of the whole issue.
An issue that already waits in `awaiting_children` ends that wait as below, and a Dispatch without the v2 task routes keeps the older child waits.
The daemon sees a blocker in the same project close as a live event.
It sees a blocker in another project close only at its periodic turn's re-read:
the first turn comes about a minute after the daemon starts,
then one every `controller_wake_interval_seconds`, an hour by default.

On a positional plan, a phase worker's declared wait releases the issue's slot only when every step that takes work has a standing wait.
The issue keeps its slot while another task has work, including a step whose start is not yet claimed.
If such work appears after the issue released its slot, the issue takes a slot again.
That task's start does not wait for another task's declared wait to end.
A slot that declared waits released comes back without a free one, however the wait ends.
An issue on a task plan keeps its slot through a declared wait, even once its other tasks have finished.

Dispatch decides when a `blocked_by` link is met: when its blocker's outcome qualifies, which can take more than a `done` status.
The daemon follows that answer; only for an issue Dispatch gave no answer about does it use the legacy rule, which holds the
issue until its blocker is `done` by a close that the blocker's managing parent did not cancel.

Three started issues keep their slot although a wait
names them: a root in `awaiting_person`; a root at `admitted` whose design gate has never
opened, whose architect is writing the design; and a root that arrived from another tree
carrying the row it held there, which the line starts whatever its links say.
Such a wait is a wait by design, in any project, when nothing in the issue's own tree moves it:
an unfinished `blocked_by` dependency in any project, or an open child the daemon has released
into the tree and runs.
A wait on an open child the architect filed and has not released is not one, because releasing
that child is the tree's own work.
A parent whose phases started and that an open child holds is different: its phase stops, and it
waits in `awaiting_children` with no slot and in no line until no child under it is open, as
"The children do the work first" above says.

An issue holding a slot starts its next phase whatever the cap says.
A start into `accepting`, `retro` or `merging` for an issue without a live binding need not wait for a slot.
An issue on a task plan is different: each start of a task that its own team runs waits until the issue holds a slot,
`accepting`, `retro` and `merging` included, and only a `retro` task after the issue closed starts without one.
A task that another issue's team takes waits for the slot of that team's issue instead.
An issue that holds no slot and is owed a start into a phase that requires one waits in line while the
project stands at the cap. That includes a newly released child or an issue entering a slot-holding
phase after an acceptance that held no slot.
A slot stops
nothing either way: every worker of a waiting issue stays live in the issue's pod and answers
questions until the issue closes, and giving a slot back for a wait stops nothing either — no
session ends, no phase moves, and no Dispatch status is written.
The worker at work goes on, but every start of a phase worker of the issue into a phase that keeps
a slot, its next phase's or a restart of its current one, waits until the issue holds a slot again;
a start of `retro` or `merging` for an issue without a live binding does not wait for a slot, unless the issue is on a
task plan.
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
`admission.rank` shows the last decision's setting and ordered keys.
For the project order Dispatch committed, it gives that order's `revision`, absent while that is 0, and no read time.
For a decision the daemon asked for, it gives the read time.
When the daemon cannot use the decision now, it says why.
Each waiting issue carries `waitingLine`: `place`, `length`, `part` (`returned` or `starting`), and `kind`.
When the decision is current, `partPlace` and `partLength` count within the same band and part.
`priority` gives the band only in a decision of a Dispatch release before the one board order (0 for P0 through 3 for P3, or null for none), and is absent from a decision of one band.
`holdsSlot` says whether the issue already holds a slot.
The entry also carries `since` for returned work, or `ownRank` and `rootKey` for a new start.
`reason` explains the wait.
The issue's `why` gives a `state` and a `reason`.
`waiting` covers an issue in the admission line or one waiting for verified close.
`blocked` names a Dispatch blocker or open child.
Dispatch's own answer decides whether a waiting issue can take a slot, and `admission.blocked` names the unfinished blockers which that answer showed the daemon.
An issue whose only unfinished blocker is hidden from the daemon waits with no entry there.
`unlisted` covers an issue that the record holds in the workflow and no admission list places.
An answered root in the admission line reads `waiting`.
For a root with an unanswered request, see `waitingOn`.
Issues outside the workflow carry no `why`.

An issue gets the label in one of three ways:

- **A person hands it over**, from the issue header in the Dispatch dashboard.
- **A person asks the controller to**, in a message or the answer to one of its asks, and the
  controller sets the label for them.
- **A Legion agent reports a clear defect**, one whose fix needs no choice of
  yours, and the controller files it with the label.

A free slot stays free until an issue gets the label one of these ways: the controller never takes
one on its own.

A child issue needs its own `legion` label, as a root does: a child in `todo` without the label is
not admitted, even under an admitted root, because the parent's label does not carry to it. An issue
under a parent of another project is the top of a tree of its own, and runs in its own project.
Taking the label off a waiting root takes it out of line; a person or the controller taking it off a
running tree stops the tree as a move to `backlog` does.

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
other park, a root you parked yourself or one another agent's session parked, stays parked until a
person sets the root to `todo` or approves its spec as above; the controller moves no parked root.
The controller says so in a comment, and the
architect then starts with the decision. When the approval no longer stands for the spec's current
version, the architect asks for approval of the current one. A question alone leaves the root parked:
the controller answers it on its ask from the issue's record, or says that setting the root to
`todo` brings the architect back to answer. A reply an agent session writes on such an ask is no
decision: it stays on the ask for the person who asked, and nothing wakes.

An agent failure does not park its issue. The workflow can restart the agent at its current step;
see [Supervision](#supervision) for the restart limit and how to request a retry.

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
Registering a design gate on another root's approval does not block that root's acceptance or
close. A parent still cannot close while an included child remains open.

## Handoffs on the Dispatch issue

A worker reports against its task's exact attempt and launch in Dispatch.
Its report carries the revision it produced or checked, the outcome and the inputs it used.
The next task reads the accepted reports and input revisions it needs in its brief.
The handoff is available through `dispatch handoff-read` where the task records one.

An agent can report when the daemon is unavailable.
When Dispatch is unavailable, the worker keeps the report pending until it can be delivered.
A report that needs a pull request observation stays pending until Dispatch records the matching event.
Dispatch can follow a rename when the launch, earlier evidence, or the project's saved record identifies the repository.
If none establishes the repository ID, Dispatch uses a complete observation of the pull under the launch's repository name. A newer complete observation under that name from another repository keeps the report pending.
After a rename, a new launch that names the current repository can report from the events under that name.
Retrying an accepted report with the same identity returns its receipt.
A report for a stopped or superseded attempt can remain readable as history without progressing the current work.

## Review signalling

The reviewer reports its verdict in Dispatch at the checked revision.
When its task names a pull request, the reviewer also posts the review GitHub requires at that head itself; Legion posts no review.
A GitHub review, dismissal or request for changes does not replace the worker's task verdict.
An unassigned issue link does not make a pull request part of the task.

A first review uses its assigned base and head.
A repeat review receives its previous report and the exact revision from that report.
Review the changes between those revisions and use the earlier findings to check which ones were fixed.

An independent review named by the plan supplies a task verdict. Its applicable evidence must stand at merge.
A missing check result remains unknown.
For a phase-based review held by GitHub, a CI settlement of the head supplies the check evidence.
If no settlement reached the daemon, the read that supplies the merge state can also supply it.
That read must find no check run or commit status still running on the same head.
An applicable CI failure reaches the producer immediately, and an already-running check continues and sends its findings to the active fix.
An ordinary new commit needs new test and review evidence. A head that only adds merges of the pull request's base keeps the test and review attestations, including when a merge required conflict resolution.
At any pull request head that is a merge of its base, each applicable `before_merge` check that an agent runs by hand still needs its own result. The merger decides each such check after a merge that it made. Otherwise the tester decides, the reviewer when the issue has no tester, or the architect when the plan names neither. That role reads what the merge changed and, to carry a pass, what changed since that pass, then runs the check again, or records why that pass still holds with `dispatch result --carried-from`. A carry copies the newest pass that still stands at that commit, so when that pass is the implementer's, or Dispatch refuses the carry, that role runs the check. No other role records a result for the check there. Since a base merge restarts no task, the role that sees the new head tells the deciding role, or the architect when no one holds that role.
The repository still decides whether it requires a new GitHub approval after a push.

In a retained phase run, the task's own pull request takes a review after it has merged too, posted at the merged head; one closed without merging takes none.
An approval of the merged head ends the round.
A request for changes on merged work sends nothing back: the reviewer completes its step, and Legion records a defect of the issue, which its next change carries.
For a phase-based review, a GitHub submission that reached the daemon before the reviewer's entry of the round was first raised decides nothing in that round, even if the daemon posts it after.

If the task is stopped or superseded while a worker checks it, its late report can be retained as history.
Only a report for the current attempt and current launch can advance the task.
For a task that merges, the assigned pull request must match the reported revision.
For work limited to an external record, see [The next change without a pull request](#a-next-change-without-a-pull-request).

- **Review threads** close one by one when their opener accepts the reply. For a bot thread, the reviewer or responsible producer can accept the reply.
- After three failed rounds, the assigned workers plan the next fix together.
  Each returned task keeps its branch and its available agent. In the joint repair pass, the checkers send findings directly to the fix agent and give their verdicts at the revision that ends the pass.
  See [Task workers](#task-workers) for how findings are grouped.
- A retained phase run counts each move back by its kind, as the pair `<from>-<to>` of the phase it leaves
  and the phase it goes to, such as `testing-implementing` or `reviewing-implementing`.
  A step of a role the issue's plan defines moves back from `step`, the phase it
  runs as: its fail back to the implementer is `step-implementing`, and a move from one such step
  back to another is `step-step`.
  A failed step with no implementation step before it can run again at its own place.
  The daemon counts that return under the pair of the phase with itself, such as `testing-testing`, `reviewing-reviewing` or `step-step`.
  A stored plan can hold a task whose only step is a reviewer, and its failure can send an input back to its implementation step.
  An input whose last step is that implementation counts `reviewing-implementing` where the GitHub review's event ends the round, and `implementing-implementing` where the reviewer's own report ends it.
  A passed task whose last step is its implementation counts `implementing-implementing` too, when it returns to that step because its head lacks an input.
  When a failed attestation sends an input back to its implementer, the dependent task waits for that input before it runs the step again.
  The `work_back` hook counts these returns as it counts every other.
  `GET /legion/v1/state` serves the counts as `workers.implementer.backwardMoves`, left out for an
  issue that has had no move back.
- **Hooks** put a deployment's own words in front of the workers on a move back. A hook is an
  entry of `hooks:` in [legion.yaml](/legion/legion/running-legion/#legionyaml): the moves it
  selects, how many of them fire it, the roles it writes to, and the words. A move back the hook
  selects fires it when the counts of the moves it selects, added up, are then a whole multiple
  of that number. The daemon writes the words to each role the hook names, between its own
  header — the hook and the move — and its own counts of the moves back, and posts
  `Legion hook <name> fired at <N> moves back: <from> to <to>. Prompted: <role>, <role>.` on the
  issue, which ends `Task: <id>.` for an issue with a plan, whose counts are the task's. It gates
  nothing: the phase the move opened starts its worker whether a hook fired or
  not, and a role that reads the words answers in its own turn. A deployment that writes no
  `hooks:` key runs one shipped hook, which prompts the implementer, the tester and the reviewer
  every fifth move back of any kind to say what is in their way.

## The merge

When a planned delivery has its required evidence, the merger reads its assigned pull request.
Merge or submit it to the repository's queue at the exact head read.
A queue submission waits for the repository to report a merge.
The retro can run alongside this work.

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
bypasses none of them and waits for a review only a person can give. Where the base requires
Dispatch's merge window, `Legion merge order` or `merge-window`, the merger reads it before it
merges or enqueues: the latest `Legion merge order` run of the App the base's rules require for it,
or of any App while the rules name no App for it, and the latest `merge-window` run the same way
only where that read succeeds and finds no `Legion merge order` run. A successful verdict lets the
merge proceed, and a head with no run of either name waits.
Where the base leaves the check advisory, the merger does not wait for it.
`action_required` means Dispatch could not judge the pull request with the facts it could read.
When the check is required, the merger waits for it to pass or for the next read if GitHub did not answer.
`Held by`, `Waiting for the queue cap:` and `Waiting for #` name a holder, a full queue and a lower stack layer respectively.
A pull request already in the merge queue stays there.
To see every settlement of `Legion merge order` or `merge-window` at the head commit through GitHub's REST API, add `filter=all` to the read: `check_name=Legion%20merge%20order&filter=all` or `check_name=merge-window&filter=all`.
With the check's name alone, GitHub returns the latest result by `completed_at`, which is the run the merger reads; the highest run id is not always the newest verdict.
On an issue whose plan assigns no reviewer to the delivery and a base that requires an approving review,
the merger also tells the architect which review is missing. Nothing holds the head that merges to the head a
reviewer approved: a repository that wants its newest push reviewed says so in its own rulesets.
The merger's own merge of the base, below, is no exception: its new head needs no new review, and
the merger merges it once the checks the repository requires pass. Where the base's own rules
require an approving review and drop an approval on a push, or require an approval of the last
push, the merger asks the reviewer for that approval and merges once it is given.

When a merge fails, the decision is the merger's, on GitHub's own answer: wait for what GitHub
waits for, merge again at the head it re-reads, or tell the architect what no worker can do — a
repository setting or an App permission only a person can change.

The merge of a task's own pull request counts as its merge regardless of the destination branch.
The architect checks where the change went. The merge supplies the record for the issue's production check, if configured.
The merger leaves other tasks' pull requests open and tells the architect if its merge delivered their work. The architect decides whether to close them.

A conflict with the base, and a check the base's newer code breaks, are the merger's to resolve,
and the issue stays in `merging`: the work passed every step of its task, and what is left is its
merge. The merger merges the base forward in the issue workspace, resolves the conflict so both
sides keep their intent, adapts the change in that merge commit where the base changed code it
uses, posts the merge's comment and pushes. It decides each `before_merge` check that an agent runs
by hand at the new head itself: it reads what the merge changed and what changed since each check's
last pass, runs each check that has no pass it may carry or that those changes can reach, records
why each other pass still holds with `dispatch result --carried-from`, and asks
no other role for a result. CI supplies the other checks' results. The daemon asks it when two
reads find the head conflicting, and asks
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

Dispatch records a confirmed merge and which planned work it delivers.
Another task on the issue can keep running.
Dispatch identifies obsolete pull requests for the architect to close.

## The close

Dispatch verifies close when all planned work requiring delivery has reached its protected base, each current approved check passes, Dispatch shows each issue beneath it `done` at every depth (a child or grandchild in `icebox`, `triage` or `backlog` still holds the close, and a cancel is `done` with a reason), and there is no open defect or request.
For a configured production check, each required merge needs its own result.
A manual close or cancellation creates neither a delivery nor a pass.
The retro can finish after the issue closes.

An `after_merge` read counts when its matching branch basis in the same repository names the recorded merge.
If the recorded merge went into a side branch, Legion uses the repository's default-branch basis instead.
If the basis names a different branch or commit, Legion must prove that its merge contains the recorded merge.
The proof binds both merge commits, the repository and the base branch to that read.
A missing or failed proof leaves the check unread.
A `before_merge` check applies at the required pull request's final head. A result for a repair's different revision cannot stand for it.

Legion asks Dispatch for the close once the issue's workflow snapshot shows every task delivered or
passed, every pull request merged into a protected branch, and every current check passed; it reads
none of that from GitHub, and Dispatch refuses the close while its own verification has not passed.
Legion writes no `close-wait.md` document.
When production verification ends, Dispatch tells the architect which required checks still lack a pass.

### The next change

Dispatch records a failed check after delivery as a defect.
The architect plans a new task on the same issue and keeps the original delivery and its valid results.
The next change starts once the current tasks finish, including waiting tasks.
An incidental defect from a merger or retro follows the same path.

The new task names the recorded defects it will address. Other defects stay visible in Dispatch.

For a next change that edits the repository, the worker opens a new pull request for the same
issue on `legion/<KEY>`. The change starts from the newest merge of the run in the issue's own
repository. If the run merged nothing there, the worker keeps any existing branch and creates
a missing branch at the default branch tip.
Its pull request needs the applicable checks at its own head.
A change that only corrects an external record can use the independent-result procedure below.
An earlier merge keeps its delivery even when a new task is needed.
A `todo` on a child whose next change is already running keeps its generation, task, gates and carried reports.
The Dispatch status stands.
The next change is no deferral, because the issue stays open and Legion starts the work by itself.

**A next change's branch.**
The worker runs `legion working-copy --branch legion/<KEY> --base <base> --merged-head <head>`
from its brief. The command creates a missing branch at the tip of `<base>`. If the branch still
points to `<head>` or one of its ancestors, the command moves the branch and working copy to
that tip. It leaves a branch tip outside that ancestry in place. It refuses a checkout that would leave work behind.
The `jj` fallback in the brief can only check out a branch that needs no change on origin.
If origin needs a new branch or a reset, use a Legion binary that supports the command above.
`<head>` is the final head of the pull request that merged, as the brief gives it.
An implementing task on its own branch uses
`legion working-copy --branch legion/<KEY>.<part> --from <revision>` instead.
For a missing branch, the first input commit in the brief supplies `<revision>`. With no inputs, use the default branch tip.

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
An assessment wake cannot retry a failed phase worker.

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
When merged work awaits verification, the controller can pause verification with `backlog` or
`icebox`. The pause ends the issue's agent sessions and keeps the agreed checks. A person's `todo`
on the issue resumes verification, and so does the controller's `todo` on a child; a move to any
other status of the workflow leaves verification paused.
A session with a claim in the tree can change the Dispatch status within the workflow while
verification stays paused.
The daemon asks Dispatch for verified close when the checks pass or when the architect calls
`close_root` on a root or a child: `close_root` itself refuses no child, it queues the close request.
Dispatch checks delivery, results, defects and asks, and refuses `CLOSE_CHILD_OPEN` while any issue
beneath it, at every depth, is not `done`. The daemon leaves the workflow when it receives the close
from Dispatch.
At the close, Legion may open the [retro after a close](#the-retro-after-a-close).
After a verified close, Legion retains failures that Dispatch records for the root's next admission.
A retraction removes the failure from that admission.
For a closed child, Legion tells only the architect of the parent that owns the remedy.
The controller gets no copy and no alert.

**New work on a closed issue.**
A `todo` on a closed root runs its tree again as a new generation, from its architect, whether or not its work merged, unless Dispatch closed the root as verified.
There a person's `todo`, also one after `backlog` or `icebox`, starts one [next change](#the-next-change) of the root.
For a verified root, Legion applies the verified close and any retained failures or retractions before it acts on Dispatch's authorized reopen.
The architect plans new work from the defects and requests Dispatch records.

## The goal

A root architect's goal is to deliver the approved spec as fast as possible without compromising its goals.
The goal opens when the root's [design gate](#the-design-gate) first opens on a person's approval of the spec, the moment its architect is told it now owns the work.
With `gates.design: off` no person approves the spec, so the root has no goal and no goal check.
Approving a new version changes the goal's spec; writing a draft does not close the goal.

The daemon sends the root architect a `goal-check` notice every `goal_check_interval_minutes` (60 by default), even while the root is verifying without an admission slot.
The notice links to the spec, the plan Legion runs and `goal-check.md`, where the architect records the outcome.
`legion state --json` shows the open goal's start and next check under `goal`.

Closing the root ends the timer.
Parking the root in triage, icebox or backlog, removing its `legion` label, or pausing the project pauses the timer and discards any waiting goal check.
When the root is eligible again, the next check is one full interval away; a root that returns to `todo` from backlog waits until its design gate opens again.
A next change that starts before the root closes leaves its existing check time in place.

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
A project that sets `off` opens no production check, but its close still waits on the checks of its Verification document.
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
A check whose `subject` is `code` is recorded at a commit of the repository's default branch that holds the task's result basis.
A check whose `subject` is `production` or `graph` is recorded at the commit `dispatch results` names as its program's deploy: the build that the live system runs, which holds that basis.
The task keeps the recorded merge as the result basis for `default_branch` checks.
A pass of a check after the merge comes from CI, another program, or an agent that made no commit
of the change, never from the implementer: the tester qualifies.

**A check that reads production.**
A check whose `subject` is `production` or `graph` is decided by the current deploy of the program it reads, which Dispatch holds only where the deployment records that program's deploys there (`deploy.recorded`).
So mark a check `production` or `graph` only for a program whose deploys the deployment records in Dispatch.
A deployment whose delivery settings read `null` (`GET /api/v2/settings/delivery`) has set no deploy repository in Dispatch.
A check marked for a program whose deploys nobody records reads `unknown` with the reason `no_deploy`.
The close still waits.
The project controller reads that reason in Dispatch and asks a person if the wait passes its time limit.
A check with no `subject` reads as `code`: a pass on the default branch at a commit that holds the required merge decides it, and no deploy does.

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
The checking session keeps its pod while it is live, including after the issue closes or the tree
starts to linger. In a lingering tree, the daemon releases the pod when the last open check closes
and any retro using it has ended.
The conversation stays in the session database. A role-topic message, direct Envoy message or
Dispatch-routed human comment or answer reaches the live session.
A message changes no check, look identifier, next-look time, bound or verdict and opens no look.
At the named time, Legion sends the next look to the role the check records.
It starts that role if needed. It sends no look to another role.
If a closed tree prevents the start, Legion logs that the look ended without a report and tells nobody: no architect runs on the issue then, and the controller gets no notice of it.
At each ordinary retry time, Legion checks whether the same condition still holds without opening a look.
When it clears, the next retry opens a look. The start can use the usual wait for automatic pod replacement.
The check still tries its last look at its bound.
A time less than 60 seconds ahead becomes 60 seconds ahead.
A time at or after the check's own bound starts no look of its own, because the look at that bound already stands.
Nothing else starts a look of an open check: no deploy run, no Dispatch `issue.deployed`, no Dispatch build and
no daemon boot, and the daemon reads no deployment's production workflows at all.
A boot that runs another release than the project's last boot, or a release either boot did not record,
can reissue the current look with a new look identifier: when the open look has none, as the first look
of a check that an upgrade made from a saved wait has, or when a queued start of the check's role or a
task that a claim holds is for the current look of this check but names no look identifier or an old
one, or is held by a claim of another role, and no such start or task fits the current look.
No time ends a look:
it ends when its agent reports it, when the agent's claim fails, when its start is held as above,
or when the check closes,
so an agent in a turn finishes that turn.
A look whose start is held starts the next look two hours later.
An agent whose claim fails, in a look or after it ended, backs the check off:
the next look comes two hours later after the first such look,
and twice as long after each failed look in a row after it
(four hours, eight, and so on, never past the check's bound),
until a look the agent reports sets it back to two hours.
That look tries the agent once more, with one attempt left of the budget its failure spent,
so an agent that cannot start is launched once a look rather than a whole budget's worth of times;
a failure that spent no budget, a provider error's, starts a fresh run.
The architect is told of each such failure, with its cause, how the agent's last pod ended
and when the next look tries it.
An operator's `legion claims retry`, or the controller's retry or fresh session,
gives the agent its whole budget again.
The whole check is bounded at `production_check_hours` (336, fourteen days, by default), counted
from its open: the look at that bound, if it starts, is the last.
On the last look, a requirement still unobserved is `pending`, which closes the check as not run,
and the agent writes so on the pull request.
A requirement observed as not met is a `fail`.
A check closed as not run is no pass, so the issue stays open, and its owning architect is told
once.
After that, each result recorded for a check without a pass opens one more look.
While the controller has paused verification with `backlog` or `icebox`, no look starts.
A last look that ends during the pause leaves the check open rather than closing it as not run.
Setting the issue to `todo` resumes verification and makes the look held by the pause due again.
`legion state` prints how many checks
are open and the oldest of them, with when its next look is due.

A child's close deletes its pod, or the end of its retro after the close does, and the disk goes
with it.
Where a merged child closes while a production check remains open, its waiting checker stays live and messageable, and its pod stays with it.
When the last check closes, the ordinary close takes the remaining resources.
Independent operator/controller holds, a project pause, a new run, and claims that failed to start keep their existing rules.
A root's close releases any admission
slot its issues still held, which happens once no other issue of its tree is still in the
workflow, and the finished tree **lingers** for
`linger_hours` (72 by default) in case work resumes, each member's conversation kept in the session
database.
Its Sandboxes are deleted at the root's close unless an open production check or retro still uses that member's session, whose pod then stays until that check or retro ends.
A message or scheduled look reaches the checker without reopening the issue or tree.
Closing a root yourself
from the Dispatch dashboard lingers the tree at once, children and all: your decision outranks
that order. What a stop keeps is the conversation and whatever was pushed to the issue's branch: a
workspace lives as long as the pod it was provisioned in, and the next pod provisions it again
from that branch. Setting a done root back to `todo` yourself starts one next change of it where
Dispatch closed it as verified, and otherwise runs its tree again as a new generation, from its
architect, whether or not its work merged ([the close](#the-close)).

## The retro after a close

An issue can close before its retro. An architect can end a child with `done`, and you can close
an issue, also one that waited in `backlog`, `icebox` or `triage`. When an issue that Legion
started closes and its last run had no retro, Legion runs that retro after the close. An issue
counts as started when its own first phase, or the first phase of an issue beneath it, started.
An issue whose last run had its retro gets no other, and an issue that Legion never started gets
none. A move to `backlog`, `icebox` or `triage` starts no retro: the close after it does.

Legion gives the retro to its assigned agent.
The retro records what the plan taught, a rating and its reason.
The retro keeps its own assignment if it is still running when the issue closes.

The retro's task says that the issue is closed. The retro moves the closed issue nowhere, and the
daemon refuses a backward move of a closed issue. A requirement that the retro finds unmet goes to
the architect of the tree's root, which puts it to you as one decision. A requirement that another
open child of the same parent carries is pending and goes to no one. If the issue is still open but
its pull request merged, the retro uses `report_defect` to record the requirement for the issue's
next change.

The retro ends when its agent reports, its claim fails, or the issue moves to another run.
Only a report rates the plan.
The retro leaves the issue's closed status in place.
A live retro that has yet to report can stay open indefinitely and keep its agent and pod.
`dispatch steps --issue <KEY>` shows the retro as a run of the issue's retro step.

The retro holds no other issue. The linger of a finished tree ends at its deadline, as it does
with no retro: Legion hands over each child that waits and closes the rest of the tree. Only the
retro's agent and its pod stay. When the last retro of a tree past its linger ends, the tree
closes one hour later, so that a finding the retro sent at its end still wakes the root architect.

## Supervision

The daemon counts what goes wrong with each agent: launches that fail, deaths while it had work
outstanding, prompts it acknowledged without taking a turn or answering, and the times it was
relaunched for that. A prompt the agent refused, answered busy, or ran no turn for is an answer:
it charges nothing and ends the run of silent prompts. A turn that starts, a pending task that is
delivered (a turn took it), and a production check look's report each set both counts back to
zero. Once `prompt_failure_limit` sends of one task have failed with an answer other than
a busy answer, the issue's architect is told once for that task with a `worker-stalled` notice,
and the agent is kept. The count and the notice's mark stay with the task, so a restart neither
drops the count nor tells twice, and a notice whose write failed is told at a later sweep. When a
phase worker runs out of a budget, its claim fails without holding its task.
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
claim waits to launch with no process, and the daemon logs one WARN line, `supervise: this
claim's launches failed launch_failure_limit times within the hour; …`, with `failedLaunches`,
`limit`, `until` (the moment the claim is launched again) and the `cause` of the latest failure.
`legion state --json` shows the claim's `wake` as `launch-held`, due at that moment, and does not
list it under `wakesWaiting`, which holds only the wakes the pacing lets out in turn.
Stopping the claim cancels its timer and a workflow start queued before the stop cannot set it again.
Only the agent's ready, a retry by a person or the controller (`legion claims retry`, with or without
`--fresh-session`, or the controller's retry or fresh session), or a person's re-admission of the
issue (a move of it, or of its tree's root, back to `todo`) clears the count: each launches the claim at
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
architect that owns the issue reads it on the claim, and the controller reads it with the limits
beside it.

A restart, the root set to `backlog` and then to `todo` by a person or an operator, runs the whole
tree over as a new generation, whether or not its work merged, which is the move for a tree that
must start from its architect. The exceptions are a root that Dispatch closed as verified, where a
person's same pair starts one next change of it, and a root whose verification the controller
paused, where a person's same pair resumes that verification ([the close](#the-close)).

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
launch the runtime refused is tried again after it, as is a launch whose process died or was stopped at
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
leaves behind. A person reads that record three ways: `legion state`'s `agents in a tool call`
line, which names each working claim in an open call by issue and role
([Observe](/legion/legion/running-legion/#observe)); `legion claims
list`, whose last column is that call for each claim, the project controller's — which is on no
issue, and so on no part of the `legion state` line — included; and `GET /legion/v1/state`, the
bytes `legion state --json` prints, under `issues.<KEY>.architect.step` and
`issues.<KEY>.workers.<role>.claim.step`.
