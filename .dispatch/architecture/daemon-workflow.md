---
title: Admission and workflow
parent: daemon
---
Admission and workflow advance phases from facts the daemon observes.
Agents do not choose the next phase.

The daemon opens seven durable consumers per project on `ENVOY_NOTIFICATIONS`.
The intake and held grant both use `natsgrant.DaemonConsumers`.
Each name starts with `legion-go-<P>-`, where `P` is the project key.

| Name suffix | Single filter | Counts toward admission |
| --- | --- | --- |
| `dispatch` | `notifications.dispatch.issue.>` | Yes |
| `merge-holds` | `notifications.dispatch.document.<P>.merge-holds-md.>` | Yes |
| `github` | `notifications.github.>` | No |
| `wake` | `notifications.legion.wake` | No |
| `private-dispatch` | `private.<P>.notifications.dispatch.issue.>` | Yes |
| `private-merge-holds` | `private.<P>.notifications.dispatch.document.<P>.merge-holds-md.>` | Yes |
| `private-wake` | `private.<P>.notifications.legion.wake` | No |

The daemon applies private events the same way as their public forms.
The GitHub decoder, not JetStream, filters by repository.
When upgrading, the daemon opens the split merge-holds consumer before narrowing the earlier Dispatch consumer in place.
The split uses the earlier consumer's acknowledgement floor unless it has a stored position of its own.
The daemon moves the relevant open intake failures to the split consumer.
A private consumer with no stored position starts at the first retained message of its filter.
A failed public open stops boot.
The daemon logs failed private creates and retries them without stopping boot.

To read the last stored sequence for a Dispatch filter, the daemon creates a short-lived direct push consumer.
The probe has the same filter, starts at the last matching message and has no delivery subscriber.
The stream leader answers the create with the probe's position and pending count.
The daemon reads the last sequence from that answer, without calling the stream API.
After listing Dispatch issues, reconcile uses the largest last stored sequence among the Dispatch filters it can read.
An unconfirmed probe of an open consumer makes the boot retry reconcile.
For a private consumer that is not open, an unconfirmed probe causes reconcile to omit the filter from the target and log a warning.
The boot starts intake and applies public events while the admission hold waits.

For an open consumer, the daemon reads its pending counts and acknowledgement floor (`CONSUMER.INFO`).
It counts the consumer as idle if nothing is pending or awaiting an acknowledgement and the probe finds no message after the delivered sequence.
If the probe is unconfirmed, the reconcile counts the consumer as busy.
The hold poller uses the pending counts and logs a warning, except when an omitted filter still needs confirmation or catch-up.
For a private consumer that is not open, a probe that finds a message counts it as busy at floor zero.
A confirmed empty filter counts as idle.
An unread filter blocks release even when the target is zero.
The first confirmed probe of an omitted filter sets its own catch-up sequence.
That filter stops blocking release when it is idle or its acknowledgement floor reaches that sequence.
The hold ends when no filter is unread or still catching up and the remaining filters are idle or have reached the target.
The daemon uses the notification retention limit compiled into Envoy's stream configuration, rather than reading stream info.

Admission and the workflow read the deployment's repository equivalence (`repository_renames`, `config.Config.RepositoryRenames`, a `ghrepo.Renames`) wherever they compare a repository's name, so a transfer that renames a repository leaves the trees already recorded under the old name running:
in intake, `ConsumerSpec.Renames` carries the pair into the consumer's `recordedPullRequest` read;
in `workflow`, one `Engine.sameRepository` stands where `strings.EqualFold` stood, at `issueForBranch`, `ownPullRequest`, the opened handler's redelivery test, `check.go`'s comparison of a recorded check, and `Engine.ApplyRepositoryChange`, which therefore corrects nothing when Dispatch re-points an issue at the repository the one it is recorded on moved to, or still names the old name after the rename pass wrote the new one.
`ApplyRepositoryChange` makes a recorded issue's repository follow the one Dispatch resolves the issue to, in each pass that reads that resolution
— a live Dispatch event (`Engine.dispatchIssue`), the boot listing (admission's reconcile), admission's hand-over of a recorded child as a root of its own, and `internal/daemon`'s `followRecorded`, which runs over every recorded issue once a boot is over, for the changes that boot's listing found and read GitHub for none of, over each recorded issue whose event's or hand-over's reads GitHub did not answer, at once unless a follow already owed covers it and otherwise on the refresher's backoff, until GitHub answers, over each record the refresher's backfill filled, once the fill has committed (`backfillLater`), and over each issue whose correction the engine skipped because its record moved after the fact was prepared.
Each correction is written from what the fact's own preparation read of GitHub for the repository it moves onto (`intake.DispatchIssue.RepositoryRead`: both role Apps' installations, GitHub's spelling and the default branch), never from a read the daemon kept, and a fact no preparation read GitHub for, or whose reads GitHub did not answer, writes nothing.
It applies the correction with one statement of the caller's transaction (`record.(*Postgres).CorrectIssueRepository`), which writes the new repository, its default branch and GitHub's spelling of it, keeps the repository the record held and the moment of the correction, and clears whatever change was waiting.
A fact also carries the repository its record held at its preparation (`intake.DispatchIssue.PreparedAgainst`, `intake.Handover.PreparedAgainst`), and `ApplyRepositoryChange` writes nothing from one whose record holds another repository now: two reads of Dispatch at one sequence cannot be ordered and a correction moves no sequence, so such a fact would put the record back on an older resolution.
The engine asks for a follow of that issue on its transaction's commit instead (`workflow.Config.FollowIssue`, the daemon's `requestFollowOf`), and the next boot's listing covers a process that stopped between the commit and the ask.
A repository a role App is not installed on is not written onto the record:
the record keeps what it has, the issue is told once, and the change waits on the record (`record.Store.NoteIssueRepositoryChange`) for the issue's next event or the next boot, whose preparation reads GitHub again.
Since dispatch://INFRA-4401 (#4493) the daemon reads no repository mapping, so nothing else reads such a repository again, and every waiting change waits for one of those two.
No deploy run is matched any more: the production check a merge opens is woken only by the `wake_at` its own agent
— the role the project's `production_check` names
— gave on a `pending` report, by the retry of a look nobody reported, or by the check's own bound, so `projects.<KEY>.deploys` is read for nothing and only warned about.
The reads keyed on the `pull_requests` table's `repo` column
— the engine's `pullRequest` and `pullRequestByBranch`, `internal/daemon`'s `reviewedRepository` and intake's `recordedPullRequest` — ask under each name `Renames.Lookups` gives, the fact's own first and the pair's other name only when the first finds nothing, which is what lets a pull request already open at the transfer go on taking its CI, its review and its merge.
The equivalence writes no record but for one pass of this release, `internal/daemon`'s rename pass (`record.RenameIssueRepository`), which writes each pair's `to` over its `from` on the stored rows of each issue with no live pod, at boot and when the issue's pod ends;
until it writes a record, the record keeps the repository it was written under, so the pair must stay configured until no row names the old repository.
The pass writes beside `CorrectIssueRepository` and is no correction: the pair names one repository, so it records no repository the issue left, and its statement matches the old name rather than a copy read earlier.
It serves no repository of its own either
— a name is served when GitHub answers that both role Apps are installed on it, and until GitHub has answered for a pair's names its `to` counts as served and its `from` does not
— so a pair may be configured before the transfer and simply answers nothing until the events arrive under the new name.
What moves a record onto another repository is Dispatch's own resolution of the issue, which `ApplyRepositoryChange` applies, and nothing else moves it.

The design gate follows Dispatch's own verdict on whether the approval of a gated document stands, where Dispatch sends one, and the version rule where it does not (dispatch://INFRA-6065).
Migration `20261127204213_design_gate_verdict` gives each `design_gates` row that verdict, `record.DesignGate.Verdict` (`record.GateVerdict`): `latest_digest_version`, the newest version Dispatch gave a verdict for, `approval_current`, that verdict, `latest_digest`, that version's digest where a fact named it, and `latest_digest_seq` and `latest_digest_at`, the mark of the fact that gave it.
`approved_digest` (`ApprovedDigest`) is the `approved_sha256` an `artifact.digest` named for the approval the row holds; the two digests are for a reader, and the daemon decides nothing from them.
A row is in hash mode while `latest_digest_version` is set and in version mode while it is null, with `approval_current` null exactly then (`design_gates_verdict_check`); every row the migration found is in version mode, and so is every row a Dispatch that sends no digest field leaves.
`digest_owed` is generated as `latest_digest_version < latest_version` and no write sets it, so a late `artifact.version` cannot leave a flag that no digest clears; `record.DigestOwed` derives the same value in Go.
`told_open` (`ToldOpen`) is, in hash mode, whether the step read open when the daemon last told the tree's standing; `basis_root_version` (`GateBasis.RootVersion`) is the version of the root's own document a basis registration stood at; `carried` (`Carried`) marks a copy that `admit`'s `carriedGate` brought from an old root's gate, and the migration set it on each copy it found through `handed_over_roots`.
`record.GateOpen` reads the version rule (`ApprovedVersion == LatestVersion`) in version mode and for a step open on a basis, and otherwise `approval_current` at a `latest_digest_version` at or above `latest_version`, so a row reads closed to every reader that holds work on it while a version owes its digest.
`record.ToldStanding` reads `ToldOpen` in hash mode and `GateOpen` in version mode, and every reader that tells the standing or shows it reads it (`putGateTold`, `api.GatedStepViewsOf`, daemon API contract entry 20261128003114).
`record.ToldOpenAfter` is the one write rule of `ToldOpen`, which `classify.ApplyGateFact` and the workflow's own moves (`gateRegistered`, `putGateTold`) apply: `GateOpen` where no digest is owed, and for a step open on a basis at its latest version, whose openness reads no verdict, so a basis that opens a step while a digest is owed is told at once; otherwise the standing told before.
A registration rebuilds the row of a step with no basis and keeps the standing it last told, also one a basis gave (`registeredVerdict`).
`record.OpenOnBasis` and `record.PendOnBasis` leave a step as it is only where the person's own approval holds it (`heldByPerson`: `GateOpen` in version mode, and in hash mode `approval_current`, which inside a fill window is that approval's standing at the verdict's version), never by the told standing, which a basis can leave on a row whose basis ended or turned pending while a digest is owed; so a basis registered there, or a pending one that a person's approval of the ancestor's request answers, opens the step at the version registered, and the told standing is set after that move.
`dispatch.Approval.Stands` is the one predicate over a read of Dispatch: where Dispatch sends `digest_owed`, the approval stands when `state` is `approved` and `digest_owed` is false, whatever version was approved, and otherwise only an approval of the latest version stands.

`classify.ApplyGateFact` applies every fact of a gated document to its row, and is `classify.ApplyDesignGateEvent` for a fact with no digest field on a row in version mode.
Entry: an `artifact.version`, an `artifact.digest` or a read that carries `digest_owed` puts a row in version mode in hash mode, first with a verdict at its latest version that the version rule gives over the root's own approval (for a step open on an ancestor's approval, over the row with its basis closed, `record.CloseBasis`), marked by the newest review the row holds, and the standing the row read as `ToldOpen`; the entering fact's own verdict replaces that entry verdict only at or above that version, with a mark the entry verdict's is not after.
Return: an `artifact.version` above `latest_version` that carries no `digest_owed`, or a read whose approval carries none, clears every verdict column; an older such version changes nothing.
A version raises `latest_version`, and while it owes its digest it changes nothing else, but for a root's gate wait that today's rule moves with no answer (`moveAwaitedGate`).
A digest gives the verdict when its version is above the verdict's, or the same with a later mark (`record.EventMark.After`); above `latest_version` it acts first as that version's `artifact.version`, and it writes no approved version.
A true verdict, a digest's or a read's, does not reopen a version whose changes request the row records with no approval of that version.
A person's review keeps today's rules, and in hash mode a review at or above `latest_version` also gives the verdict, true for an approval and false for a changes request, while a review of an older version gives none and queues the gate seed (`classify.GateFactResult.SeedWanted`).
A read (`register_gate`, the gate seed) records what one function gives of the Dispatch body (`intake.ReadApproval`): `approval.version` as the approved version, with its reviewer and the review's mark, wherever Dispatch shows an approval in hash mode, also while the digest is owed, and only an approval of the latest version otherwise; it gives its verdict at `latest_version` where `digest_owed` is false, marked no earlier than that review (`VerdictMark`), and where `digest_owed` is true only raises `latest_version`.
The verdict's mark carries a sequence floor: each reads the issue's `last_seq` before the approval and marks the verdict at the greater of it and the review's sequence (`intake.ReadApproval`), so an event the read did not show, a review whose transaction began before the read and committed after it among them, is ordered after the verdict in either order the two reach the row; a Dispatch that gives no sequence leaves the read's time alone, and a carried copy's seed, whose `last_seq` is the copy's and no place in the old root's log, takes the review's sequence alone as its floor.
The workflow tells a change only where the told standing moves (`putGateTold`, over `standingGateTold`): a fact that leaves the row owing its digest tells, queues and answers nothing, and the fact that settles the row (`classify.GateFactResult.Settled`) runs by today's rules what the owed version held back, the answer of a root's wait and the end of a basis at a root version above `basis_root_version`.
An opening that a verdict gives with no new approval answers a root's wait as an approval does (`answerVerdictOpening`) and is told with today's kinds, naming the approval the row holds and no actor; news follows a rise of the approved version, never a verdict alone (`newsDue`).
A step open on an ancestor's approval follows Dispatch's verdict on the ancestor's document, not on the root's own: the root's own verdict moves nothing for it, and `workflow`'s `ancestorVerdictEndsBasis` closes it (`endOpenBasis`, told as `basis-ended`) when an `artifact.digest` of the basis version or a later one, or a read of the ancestor's document, shows the ancestor's approval not standing, marked after the approval the basis rests on, so a late or replayed fill of the basis version, or a read taken before that approval, ends nothing.
A step pending on an ancestor's request opens on a person's approval of the basis version that Dispatch reports standing (`judgeBasisRead`), and an `artifact.digest` of the basis document is a cue that reads it again (`pendingBasisCue`), as is a fact that settles the root's own row and leaves the step pending (`applyArtifact`), so an approval of the request that the fill window held back opens the step then.
A carried copy takes only what opens it (`copyTakes`): an approval, a digest or a read that shows the approval standing, at the copy's version or a later one.

Before each start the gate holds, once the record shows the gate open, the outbox reads Dispatch (`designGateStandsInDispatch`): each member's first phase (`firstPhaseStart`, through `startNewsOf`), each merger start, and each held message that would wake a released merger (`mergerWaitsForTheDesignGate`, which `deliverHeld` reads too).
It reads each registered gated step that stands on no basis and is no carried copy.
A read that fails holds the start on its backoff.
Where `Stands` is false, the start is held and that step's gate seed is queued once (`record.EnqueueGateSeed`), whose read closes the record and tells the tree.
A step whose document Dispatch names on another issue is logged and passed over (Departure D3).
A merger's news-only start reads the record alone.
At each boot `queueRecordedGatesPublish` queues one gate seed for each registered gated step that reads closed in a tree in the workflow, carried copies and steps pending on a basis included, so a verdict the intake lost is read again; the boot catch-up (`catchUpWindow`) replays `artifact.digest` with the other artifact events.
A step open on a basis reads its root version from `approved_version` (`record.RegisteredRootVersion`), which both releases write at the registration and `OpenPendingBasis` sets to the pending registration's root version, so only a pending step reads `basis_root_version`, and a pending basis from before the migration reads its verdict's version.
A person's approval of the ancestor's request inside a fill window of a newer root version opens no pending step (`openPendingBasis`): that version's digest ends the wait, told as `basis-ended`.
A daemon from before the migration names none of these columns, so it leaves them as this release last wrote them and never settles what a version owing its digest held back; no reader of this release reads past what it left.
A rollback runs the migration's way back first, for the project that rolls back (`<PROJECT>` in the block), with that project's daemon stopped: for that project's rows alone, on each row that owes its digest it ends each basis, open or pending, whose root version is below `latest_version`, then it marks the carried copies again as the migration does and puts each row in version mode with every other column the migration adds cleared; it drops nothing and deletes no version row, so the daemons of this release that serve other projects from the same database go on, and it tells nobody.
Each boot of a daemon with the workflow, before it applies any fact, writes its `daemon_boot` row and its row of `design_gate_verdict_boots` in one transaction (`openWorkflow`'s `recordBoot`, through `store.Store.RecordWorkflowBoot`, before the repository backfill), and the daemon takes that id over for the boot (`takeBoot`) rather than recording a second row; a boot that returns before it is ready stamps that row as it returns (`stampRecordedBoot`).
A daemon without the workflow records its `daemon_boot` row alone, once it is ready (`store.Store.RecordBoot`), since it runs no reset.
Where the project's newest earlier `daemon_boot` row has no row of `design_gate_verdict_boots`, an earlier release, or this release without the workflow, booted since, and that same transaction puts the project's rows in version mode, clears every column the migration adds and marks the carried copies again as the migration does (`record.ResetGatesAfterEarlierRelease`); it ends no basis and tells nothing, since the columns cannot show what the earlier release did.
It then queues the gate seed of each registered step of each tree in the workflow (`record.EnqueueGateSeeds`), whose verdict tells each change from the standing that version mode reads, as any gate seed's does.

The Go Dispatch client (`internal/dispatch`, `New` with its `Release` option) takes the daemon's release from the workflow runtime (`openWorkflow`) and names it in every request's `User-Agent`, `legion-daemon/<release>`, or `legion-daemon/(devel)` when none is named.
It still calls `/api/v1`, which Dispatch deprecates from the first `legion-envoy` release that carries pull request #4274 and serves until a deployment ends it.

News of an approved new version reaches the holders of a tree's work from the record, never from a message composed when the gate moved.
Migration `20261119203047_design_news` adds the told record, `design_news_told`, one row per issue and audience: the `holder` row is what the session holding that issue's phase took, the `architect` row of a tree root what that tree's root architect took, `versions` maps each gated step to the approved version taken, and `opening_owed` says the gate's opening is owed to that audience.
A confirmed delivery's copy of the news its prompt carried (`pending_task_deliveries.carried_news`) is a credit, not a write to the row: every reader reads the told rows through `design_news_told_in`, which adds each standing credit, and a credit counts only in the run it was rendered in (`design_news_current`).
The write that records `carried_ran`, once the turn's result says the turn ran, folds the credit into the row (`store.settleDesignNews`).
A take-back or a retirement writes nothing to the told rows: the delivery written without its copy, or deleted, ends its credit.
`Engine.enter` writes a member's baseline at its first working entry (`record.Store.BaselineTold`), so a delivery retired before its turn ran leaves its news owed.
`record.OwedNews` is the one rule over it: news is owed while the standing gate is open and a step's approved version is above the told one, `spec` and `decisions` concerning every member and `criteria` the tree root alone, and never to a member whose pull request merged, which `Engine.backward` also refuses to move back (`BACKWARD_REFUSED`).
The change set is Dispatch's, read from `GET /api/v1/artifacts/{id}/changes` and kept in `design_changes` once per document and version pair, `read` or `unavailable` with its reason, since two stored versions never change.
The outbox kind `design_changes` (`record.DesignNewsReconcile`, one unrun row per tree) runs on a lane of its own, `record.LaneDocuments`, so its Dispatch read holds back no start, stop or suspend of the lifecycle lane and waits behind no architect notice of the board lane;
its executor, the daemon's `designChanges`, records each pair, raises the told versions of a change that changed nothing of the work (decision blocks alone, or a version Dispatch answers `unchanged`: `record.DesignChanges.WorkUnchanged`), and queues a news-only start (`record.SuperviseRequest.News`) for each holder owed news.
`putGateTold` queues that row when an approved version rises or the standing gate opens (`newsDue`, which queues none for a row that owes its digest), `Engine.queueMovedNews` when a move leaves its holder owed news, and the entry sweep's tick (`queueOwedDesignNews`) is the backstop.
Every phase start and every news-only start carries the news, which `workflow.RenderNews` renders at send from the record as it stands then, and a merger's start waits while its change set is not recorded (`mergerWaitsForTheDesignGate`).
The opening is decided for each holder in one function, `openingDelivery`, which `tellGateMoved` calls: a holder owed news is sent no role message, its `opening_owed` is set, and the news task leads with the opened sentence;
every other holder is sent the opened role message, with the clause that nothing its issue holds changed where its told row shows it.
The closed message goes to every holder as before.
