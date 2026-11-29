---
title: Admission and workflow
parent: daemon
paths: [packages/daemon/internal/admit, packages/daemon/internal/intake, packages/daemon/internal/workflow, packages/daemon/internal/classify, packages/daemon/internal/dispatch, packages/daemon/internal/notify, packages/daemon/internal/phase]
---
This component is the issue-cap admission line, durable Dispatch and GitHub event intake, classification, the transition table, status and notice effects, and the Go Dispatch client:
`internal/admit`, `internal/intake`, `internal/workflow`, `internal/classify`, `internal/dispatch`, `internal/notify` and `internal/phase`.
Each of these packages is on `main`, and they are the paths of this component. LEGION-219 (Stage 3) planned them.
The workflow advances phases from facts that the coordinator observes.
The table of the issue's line, not an agent, gives the phase that a move on enters.
Agents choose a phase in three ways.
An architect's plan, where the run takes one, sets the steps of each task that names steps, and each step runs as the phase of its role (`register_plan`, `plan.StepsOf`).
The role that runs the issue's phase can send the issue back to an earlier phase of its line (`request_backward_move`), and the workflow refuses a target that no backward row of that line serves.
A step that reports a fail can name an earlier step of its task to return to (`returnTo`).
A task that names no steps and no sub-owner walks the project's default steps (`plan.StepsOf`).
The line of each task ends with Legion's own retro and merging phases, which no plan names (`plan.Line`).
A run that takes no plan from an architect walks the project's default steps (`defaultRows`), for example where its owner gave none or where its experiment group takes none from its owner.
The exception is a run with no plan rows at all, which walks today's line (`todaysWalk`).

Intake and the workflow engine read the deployment's repository equivalence (`repository_renames`, `config.Config.RepositoryRenames`, a `ghrepo.Renames`) at the sites below, so a transfer that renames a repository leaves the trees already recorded under the old name running:
in intake, `ConsumerSpec.Renames` carries the pair into the consumer's `recordedPullRequest` read;
in `workflow`, one `Engine.sameRepository` compares two names without regard to case and takes the two names of a configured pair as one repository (`ghrepo.Renames.Same`), at `issueForBranch`, `ownPullRequest`, the opened handler's redelivery test, `check.go`'s comparison of a recorded check, `noteOnce` and `Engine.ApplyRepositoryChange`, which therefore corrects nothing when Dispatch re-points an issue at the repository the one it is recorded on moved to, or still names the old name after the rename pass wrote the new one.
The opened handler also reads the clock of a cleared pull request under each name that `ghrepo.Under` gives (`pullRequestOpened`).
Some comparisons of a repository's name do not read the equivalence.
Intake matches an event's repository to the heard set by `strings.EqualFold` alone, and reads no pair.
When the daemon publishes the whole set, at boot or again after a refused update, the set holds the other name of each pair that a record names (`heardRepositories`).
When a new record or a correction names a repository after boot, the daemon adds that name to the set alone, without the other name of its pair (`hearRecorded`).
Intake's `settleObserved` compares two Dispatch resolutions of one issue by `strings.EqualFold` alone.
The engine's `basePush` lists the open pull requests on a base under the push's own name alone, with an exact match (`record.Store.OpenPullRequestsOnBase`).
`ApplyRepositoryChange` makes a recorded issue's repository follow the one Dispatch resolves the issue to, in these passes, which read that resolution: a live Dispatch event (`Engine.dispatchIssue`), the boot listing (admission's reconcile), admission's hand-over of a recorded child as a root of its own, and `internal/daemon`'s `followRecorded`.
It writes nothing on a record that holds no repository (`record.Issue.Unfilled`), which a backfill fills: the boot's, or the refresher's while such a record is left (`backfillLater`).
Once a boot is over, `followRecorded` runs over every recorded issue if that boot's listing found a recorded issue that Dispatch resolves to another repository, because that listing reads GitHub for none.
It runs over each recorded issue whose event's or hand-over's reads GitHub did not answer, until GitHub answers.
The ask for that follow wakes the refresher at once where no follow already owed covers the issue (`requestFollowOf`).
Where one covers it, the ask wakes nothing, because a pass that reads the issue is already coming.
That pass is the one that the earlier ask woke, or, after a pass left the issue owed, the next pass.
The refresher's backoff starts that next pass, unless a new ask wakes one sooner.
`followRecorded` also runs over each issue whose correction the engine skipped because its record moved after the fact was prepared.
When a fact that passes `record.Issue.Outdates` reaches `ApplyRepositoryChange` on a filled record, has an empty `PreparedAgainst`, names a repository that `sameRepository` does not match to the record's, and carries neither a read of GitHub nor a refusal, `followRecorded` runs over that issue too.
Such a fact can be an event prepared while the issue had no record, or while its record held no repository, and applied after a listing recorded the issue or the refresher's backfill filled the record (`backfillLater`).
The engine asks for each of these last two follows when the apply commits.
Each correction is written from the GitHub read that its fact carries (`intake.DispatchIssue.RepositoryRead`: GitHub's spelling and the default branch), read fresh by `correctionReads` for that preparation or shared by `readCorrection` across one `followListing` pass (`followReads`), never from a read the daemon kept across passes.
It applies the correction with one statement of the caller's transaction (`record.(*Postgres).CorrectIssueRepository`), which writes the new repository, its default branch and GitHub's spelling of it, keeps the repository the record held and the moment of the correction, and clears whatever change was waiting.
A fact also carries the repository its record held at its preparation (`intake.DispatchIssue.PreparedAgainst`, `intake.Handover.PreparedAgainst`).
Where that repository is set and the record now holds another repository, `ApplyRepositoryChange` writes nothing from the fact: two reads of Dispatch at one sequence cannot be ordered and a correction moves no sequence, so such a fact would put the record back on an older resolution.
The engine asks for a follow of that issue on its transaction's commit instead (`workflow.Config.FollowIssue`, the daemon's `requestFollowOf`), and the next boot's listing covers a process that stopped between the commit and the ask.
A correction writes no repository that GitHub answered a role App is not installed on.
Unless the record takes the other name of a configured pair in its place (the next paragraph), the record keeps what it has, the issue is told of it unless its last repository note said the same at the same resolution (`noteOnce`), and the change waits on the record (`record.Store.NoteIssueRepositoryChange`).
The preparation of a later event (`prepareRecorded`) reads the change again when the event carries a resolved repository that moves the record, admission's hand-over preparation (`prepareHandover`) does so when its Dispatch read moves the record and is not outdated by `record.Issue.Outdates`, and the follow that the next boot's listing asks for (`followRecorded`) reads it after boot where the issue's listing then still moves the record, since that listing reads GitHub for no repository.
Since dispatch://INFRA-4401 (#4493) the daemon reads no repository mapping, so a waiting change is applied only from one of those three passes, or from a follow that one of them asks for.
The daemon matches no deploy run any more.
The merge that opens a production check starts its first look.
After that, only three things wake the check: the `wake_at` that its own agent gave on a `pending` report, the retry of a look nobody reported, and the check's own bound.
The check's own agent is the role that the check records (`record.ProductionCheck.Role`).
A check that this release opens takes that role from the project's `production_check` (`openCheck`).
So `projects.<KEY>.deploys` is read for nothing and only warned about.

Six reads look up one pull request by its repository in the `pull_requests` table and ask under each name that `ghrepo.Under` gives: the engine's `pullRequest`, `pullRequestByBranch`, `pullRequestRow` and `pullRequestRowByBranch`, `internal/daemon`'s `reviewedRepository`, and intake's `recordedPullRequest`.
The fact's own name is first, and the pair's other name is read only when the first finds nothing.
This lets a pull request already open at the transfer go on taking its CI, its review and its merge.
The rename pass reads that table without `ghrepo.Under`: it reads an issue's own row under the pair's `from`, and another issue's row that holds the same branch under the pair's `to` alone (`record.RenameIssueRepository`).
After a transfer, an opened or reopened pull request event under the `to` can write the `to` over a pull request row that holds the `from` (`pullRequestOpened`).
The rename pass of `internal/daemon` (`record.RenameIssueRepository`) writes a pair's `to` over its `from` on these rows of an issue: its record, its pull request, its cleared pull requests, its production check and its repository note.
Where another issue's pull request row holds the same branch under the `to`, the pass deletes the issue's pull request row instead.
It runs at boot over every issue of the project.
It also runs over an issue after the daemon removes the issue's pod at a release of the pod or at a suspension of the issue, and over each issue of a tree after the tree's cleanup (`podEnded`).
It does not run when a pod update replaces the pod.
It writes a pair only after GitHub shows the transfer: both role Apps are installed on the `to` and neither is on the `from`.
It leaves the rows of an issue as they are while the runtime keeps the issue's volume for its next pod.
At boot it also leaves them while the runtime holds the issue's Sandbox or pod, or cannot say whether it holds a pod of the issue.
Under tmux it leaves them while a workspace directory of the issue is under the old name or cannot be read.
Admission and a correction also read the equivalence: where neither role App is installed on the name that Dispatch resolves, they write the pair's other name onto the record if both role Apps are installed on the other name.
Until the pass writes a record that holds a pair's `from`, the record keeps that `from`, unless a correction moves the record to another repository, so the pair must stay configured until no row names the old repository.
The pass writes beside `CorrectIssueRepository` and is no correction: the pair names one repository, so it records no repository the issue left, and its statement matches the old name rather than a copy read earlier.
A name is served when GitHub answers that both role Apps are installed on it.
A name of a pair that GitHub has not answered for counts as served where it is the pair's `to`, and as not served where it is the pair's `from`.
So while GitHub has answered for neither name, the rename rule (`ghrepo.Renames.Serving`) addresses a recorded `from` as the `to`.
Once GitHub has answered for both names, the rule addresses a recorded `from` as the `to` only while the `to` is served and the `from` is not, so a pair may be configured before the transfer.
What moves a record onto another repository is Dispatch's own resolution of the issue, which `ApplyRepositoryChange` applies, and nothing else moves it.

The Go Dispatch client (`internal/dispatch`, `New` with its `Release` option) takes the daemon's release from the workflow runtime (`openWorkflow`) and names it in every request's `User-Agent`, `legion-daemon/<release>`, or `legion-daemon/(devel)` when none is named.
It still calls `/api/v1`, which Dispatch deprecates from the first `legion-envoy` release that carries pull request #4274 and serves until a deployment ends it.

News that a holder is owed of an approved new version (`record.OwedNews`) reaches that holder from the record at send.
The opened role message is composed when the gate opens, and only a holder that is owed no news gets it (`openingDelivery`).
Migration `20261119203047_design_news` adds the told record, `design_news_told`, one row per issue and audience: the `holder` row is what the session holding that issue's phase took, and the `architect` row of a tree root what that tree's root architect took.
`versions` maps a gated step to the approved version taken.
A step that `versions` does not name is a version that the record does not know, and the value 0 is a step taken while no approved version of its document stood.
`opening_owed` says the gate's opening is owed to that audience.
A confirmed delivery's copy of the news its prompt carried (`pending_task_deliveries.carried_news`) is a credit, not a write to the row: every reader reads the told rows through `design_news_told_in`, which adds each standing credit, and a credit counts only in the run it was rendered in (`design_news_current`).
The write that records `carried_ran`, once the turn's result says the turn ran, folds the credit into the row (`store.settleDesignNews`).
A take-back or a retirement writes nothing to the told rows: the delivery written without its copy, or deleted, ends its credit.
`Engine.enter` writes a member's baseline at its first working entry (`record.Store.BaselineTold`), so a delivery retired before its turn ran leaves its news owed.
A member is owed news of a step only when all of these are true:

- The tree is gated on the step.
- The standing gate is open and the tree does not linger.
- The step's approved version is above the told one, or the record does not know the told one.
- The step concerns the member: `spec` and `decisions` concern every member, and `criteria` only the tree root.
- The member is in the workflow, in a phase that has a holder.
- The member's pull request has not merged.

`Engine.backward` also refuses to move back a member whose pull request merged: with `WAITING_ON_CHILDREN` where it waits in `awaiting_children`, and otherwise with `BACKWARD_REFUSED`.
The change set of a pair whose earlier version is above 0 is Dispatch's, read from `GET /api/v1/artifacts/{id}/changes` and kept in `design_changes` once per document and version pair, `read` or `unavailable` with its reason, since two stored versions never change.
A pair from version 0 has no earlier approved version: the daemon records it `read` with no change and does not ask Dispatch.
The outbox kind `design_changes` (`record.DesignNewsReconcile`, one unrun row per tree) runs on a lane of its own, `record.LaneDocuments`, so its Dispatch read holds back no start, stop or suspend of the lifecycle lane and waits behind no architect notice of the board lane.
Its executor, the daemon's `designChanges`, records each pair.
For a told row whose items each name a pair that changed nothing of the work (decision blocks alone, or a version Dispatch answers `unchanged`: `record.DesignChanges.WorkUnchanged`) and that owes no opening, it raises the row's told versions and sends nothing.
For each other told row owed news, it queues a news-only start (`record.SuperviseRequest.News`) for the claim that holds the row, where it can name that claim.
It queues no start for a claim that already has a news-only start queued, holds a task that its worker did not take, or cannot take news now.
A row with an item that the record cannot tell yet, such as a pair whose change set is not recorded, waits.
Four writers queue a `design_changes` row (`record.QueueDesignNews`): `putGateTold` when a gated step's approved version rises or the standing gate opens, `Engine.queueMovedNews` when a phase move, a release from `held` or the operator's restart of a phase (`restartPhase`) leaves its holder owed news, `designNews` when a send drops a carried item that a reconcile can still send (`readNewsAtSend`'s `dropped`, via `queueDesignNews`), and the entry sweep's tick (`queueOwedDesignNews`) as the backstop.
Every start that delivers a phase entry's work, and every news-only start, carries the news its role is owed, which `workflow.RenderNews` renders at send from the record as it stands then.
An item whose change set is not recorded yet stays owed, and a merger's start waits while its change set is not recorded (`mergerWaitsForTheDesignGate`).
A start that names no entry and is not a news-only start, a resume among them, carries its own text alone.
A start that brings back a failed or retired claim delivers no task where the claim still holds a task of its phase that it will work (`keepsStartTask`), so that start carries no news.
The opening is decided for each holder in one function, `openingDelivery`, which `tellGateMoved` calls.
A gate that moves in a tree that lingers tells nobody.
Otherwise `tellGateMoved` addresses the root architect and each member whose phase names a role other than the architect (`RoleFor`).
A holder owed news is sent no role message, its `opening_owed` is set, and the news task leads with the opened sentence.
Each other holder that it addresses is sent the opened role message.
Where its told row shows it, that message adds that nothing its issue holds changed, or, for the root architect, that nothing the tree holds changed.
A child's own architect is sent no role message of the root's gate: it gets the opening only through the news that it is owed for a member in accepting that it holds.
The closed message goes, as before, to the root architect and to each member whose phase names a role other than the architect.
