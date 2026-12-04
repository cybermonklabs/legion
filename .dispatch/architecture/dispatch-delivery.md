---
title: Delivery timeline intake and reconcile
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-auth, dispatch-duty, dispatch-events, dispatch-model, dispatch-refs, dispatch-store]
paths: [packages/envoy/internal/dispatch/delivery, packages/envoy/internal/dispatch/mergewindow, packages/envoy/internal/dispatch/prclose]
---
The Delivery page's record of pull requests, workflow runs and deploys, kept from GitHub two ways. The intakes consume GitHub notifications from NATS on durable consumers (one binder per durable, the other process standing by): `Intake` checks each message's subject before decoding anything, and runs pull requests and workflow runs at once up to the consumer's `MaxAckPending`, in delivery order per pull request or run; `StopDelivering` hands its queued messages back to NATS for the next holder. `Intake` also hands each push of a branch to the architecture importer, while delivery settings are saved (it runs only then) and as no delivery fact, so a component source is imported when its branch moves; it reaches the importer through `PushImports`, an interface this package declares, so the package imports no `architecture` package (`cmd/dispatch` passes the importer to `StartIntakes`). Both intakes route by one `SettingsCache`, read at start and again when `delivery_settings_changed` notifies `dispatch_delivery_settings` (migration 0156). The reconcile (`Reconcile.Run`) is a five-minute timer loop (`duty.RunJittered`, lease `delivery-reconcile`) that catches up what no webhook delivered, since GitHub has no feed of what was missed; `measures` computes the DORA and pipeline figures from the stored rows. The unowned P0 measure and the open P0 set (`ListUnownedP0`, `CountUnownedP0`, `OpenP0Keys`) count an issue that inherits P0 beside one whose own priority is 0, live at each read: each statement starts with `openP0Descent` (`unowned.go`), which takes the issues whose own priority is 0 through `issues_open_p0` and `issues_done_p0` and descends through `issues_parent_key` to each issue under them that takes that P0. It reaches NATS through the listener's bus client (`envoy-listener`), GitHub through the App client (`dispatch-auth`), and decodes envelopes with the generated Go contracts (`contracts`).

With `DISPATCH_CLOSE_PULL_REQUESTS=on`, `prclose` runs after the head refresh even without delivery settings.
It considers attributed pull requests from branches in the same repository: those whose own issue is `done` or has been in `backlog` for at least an hour and has no unfinished Legion phase, and those of other issues that advance a live priority, have no running Legion tree or live or unresponsive session claim, and have not changed on GitHub for more than seven days.
Locked conversations and archived repositories cannot be closed by the step.
An idle priority close needs the Envoy client to check session claims.
Each pass reads at most 20 pull requests afresh and records at most five closes.
It tries unfinished attempts with no refusal first, then new status and idle entries, then deferred attempts, oldest refusal first.
Locked or archived pull requests are deferred, and a new fork entry is marked dropped.
Before retrying a write, the step reads the pull request, recovers a missing comment ID from the App's marker, and repairs any completed close before checking eligibility again.
The marker search starts one minute before the attempt.
`pull_request_closes` holds one attempt per pull request, issue, rule and entry.
It saves the issue status that Dispatch checked before its latest close request, or the status when it created the attempt if it sent no close request.
The close event uses the status saved with the request that closed the pull request, even if the issue moved before repair.
On a closed pull request with a recorded comment, Dispatch reads GitHub's issue events with its read token.
It records the close on the original issue only if the newest close event is by the App's bot at or after the comment.
It drops a merged attempt or a closed attempt without that evidence.
If Dispatch sent a close and the pull request is open, the same events tell it whether the App closed it and someone reopened it.
Dispatch records that close without sending a new close request.
The search goes newest first and stops at the first close event for a closed pull request, or the first close by the App for an open one.
It stops without a match at an event older than the comment or the end of the history, and refuses to read more than ten pages.
A GitHub 4xx other than a rate limit clears the sent marker.
A 5xx keeps the marker, which Dispatch clears if the pull request is open and the events show no close by the App.
If an open attempt is no longer eligible, Dispatch drops it if it has a comment or deletes it if it has none.
Closed and dropped entries are not retried.
The comment explains the reason and how to keep the pull request; Dispatch posts it before closing and records the close and the issue's `issue.pull_request_closed` event in one transaction.
The two GitHub writes use a token for one repository with `pull_requests: write` alone, apart from GitHub's implicit `metadata: read`, minted only after checking the installation's grant.
A missing write grant is kept for the whole installation and logged once per pass without failing it.
Once Dispatch knows the grant is missing, only a stored closed head or an attempt with a sent close gets a fresh read.
An attempt whose sent close did not apply costs one fresh read and one issue-events lookup before Dispatch clears the sent marker and skips later reads once it knows the grant is missing.
The step is off when the setting is unset.

The views in `model.go` are what the Delivery page's reads answer: `GET /api/v1/delivery/timeline` and `GET /api/v2/delivery/timeline`, one row of the INFRA-979 tree that keeps its v1 shape in both versions (`OfINFRA979`, `api/routes_versions.go`), and one run with its jobs at `GET /api/v1/delivery/runs/{id}` and `GET /api/v2/deploy-runs/{id}` (`api/route_api_v2_deploy-runs_{id}+get.go`). The first `legion-envoy` release that carries pull request #4274 serves the `/api/v2` paths; the `/api/v1` paths are deprecated from that release and answer the same until a deployment ends `/api/v1`.

A merged pull request is deployed by the first deploy of its repository whose commit holds its merge commit, for a pull request of any repository that has deploys (`deploy_attribution.go`).
The reconcile's attribution step (`Reconcile.reconcileDeployAttribution`) stores that deploy in `pull_request_deploys`, one row for each pull request, never updated or deleted, so a rollback ships nothing again.
A pass reads at most 200 pull requests and spends at most 100 GitHub calls, and one pull request's turn spends at most 10 of them, compare asks and commit reads together: it asks `Branches.CommitHolds` about each deploy of the pull request's repository recorded and deployed at or after the merge, oldest deploy first, until one holds it.
A pull request merged into the default branch is held by its first or second candidate, so the turn's bound leaves room for rollbacks and several programs, and a pull request no deploy holds takes no more of a pass than that.
A deploy made before the merge cannot hold the merge commit, so the bound changes no attribution; `recorded_at` covers a sender's `deployed_at` later than the truth, and `deployed_at` covers a row recorded late, such as the first `RecordProductionDeploys` pass, which records every earlier deploy at once.
`CommitHolds` answers from `commit_holds` first, else from `githubapp.Client.CommitOnBranch`, which reads page 2 of GitHub's compare with one commit and decodes only `status`.
The listing ranks the pull requests within each repository: first those whose turn never ended with no holder (`attribution_tried_at` null), then the others by the time their last such turn ended, and within each, oldest merge first.
It takes the 200 of lowest rank, ordered by rank, then `attribution_tried_at` (nulls first), then oldest merge first, so a pass lists the first pull requests of every repository before the second of any, and no repository fills the listing.
GitHub's 422 `not_available` on the compare ("this diff is taking too long to generate") is no failure but its answer that the deploy does not hold the merge: GitHub builds the compare's diff from the merge base of the deploy's commit and the merge commit to the merge commit, and where the deploy holds the merge that base is the merge itself and the diff is empty, so `githubapp.Client.CommitOnBranch` answers it as it answers `ahead`, `commit_holds` stores it for good like any answer, and the pass goes on to the next deploy with no read of the deploy's commit.
Where the compare fails for a reason of the repository (a 403 that is no rate limit, a rate limit, a 422 that is neither GitHub's `No commit found` nor its `not_available`, such as its throttle of the endpoint, a 5xx, a transport failure, a token mint that failed), the failure is the repository's whatever the pass has read: the pull request stays listed for the next pass, and its repository is unanswered for the rest of the pass.
Where the compare fails for a reason of the pair (its 404 that is no rate limit, or its 422 `No commit found`, which `githubapp.Client.CommitOnBranch` alone tags `githubapp.ErrCompareNotFound`), the pass asks whether the repository holds the deploy's commit (`RepositoryHoldsCommit`, one more call, once a pass for each commit of a repository).
GitHub's proof that it does not (422 `No commit found for SHA`) is stored in `commit_holds` as that deploy's no, and the pass goes on to the next deploy, so a deploy recorded at a commit the repository does not hold stalls no pull request and is never asked about again.
Where that read finds the commit, the repository is readable, so the failure is the pair's: the pass stores nothing for the pair and goes on to the next pull request, of the same repository too.
Where that read fails too (an unreadable repository, a rate limit, a 5xx, a transport failure), the failure is the repository's, as above.
Once a repository is unanswered, the pass asks nothing more about its pull requests, which stay listed, and goes on with the other repositories, so a repository GitHub cannot read costs at most two calls a pass and holds back no pull request of another repository.
A turn that ends with no holder for a reason of the pull request itself (a pair that fails while the repository holds the deploy's commit, the turn's bound, or every deploy answering that its commit does not hold the merge) sets the pull request's `attribution_tried_at` to the time it ended; a turn that ends at a failure of the repository or at the end of the pass's calls does not.
Such a pull request goes behind every pull request of its repository not tried since, so a pull request no deploy holds, or whose pair fails on every pass, holds back no other pull request, and those pull requests take turns.
A pull request every deploy is known not to hold leaves the listing until a new deploy of its repository, which lists it again behind those not tried since.
An unknown pair ends its pull request's turn whoever's failure it is, so a later deploy is never taken for an earlier one that was not read.
No read but the listing takes `attribution_tried_at`, and the pull requests' change trigger ignores it, so its write changes no view.
Every reader of a pull request's deploy (the timeline's pull requests and deploy runs, `Deploys.ShippedBy`, the measures, the SQL waiting line and `RecordDeployedEvents`) joins the stored row (`pullRequestShipJoin`), and none decides by time.
`RecordDeployedEvents` writes one `issue.deployed`, naming the run, for a pull request whose attributed deploy has a run, and none for one whose attributed deploy has no run (a route's), which reads deployed at that deploy's `deployed_at`; a run's `ShippedPRs`, its `with_prs` and the timeline's `prs[]` list the pull requests attributed to that run's deploy.
The pull requests merged before a window that its deploys shipped (`Deploys.Earlier`, which `Deploys.ShippedBy` reads beside the window's own) are read from those deploys' rows of `pull_request_deploys` (`pull_request_deploys_deploy`), however long before the window they merged.
A repository that has a row in `deploys` is tracked (`ComputeDeployedStatus`), and its pull request with no row waits.
A pull request merged before the `deployed_at` of its repository's first row of `deploys` is attributed and reads deployed, but Dispatch has no record of the deploy that shipped it first, so the measures count no lead time to production for it (`PullRequestDeploy.LeadTimed`, `measures.PR.LeadTimed`), and open to merge still counts it.

A deploy write (`RecordDeploy` from the deploy routes, `RecordProductionDeploys` from the intake and the reconcile) takes the advisory lock of its repository and program alone, inserts the row and commits; it takes no issue-owner lock.
Every new deploy `RecordDeploy` records owes its `deploy.recorded` events (`fanned_out_at` null), a config-only roll at a new generation included.
A deploy `RecordProductionDeploys` records owes them when its commit is not the program's current deploy's (a rerun of the current build owes none), except in the repository's first such pass, which records every earlier deploy run at once and owes none.
The write that records a deploy owing events wakes the fan-out worker (`RunDeployFanOut`, `dispatch_deploy_fan_out`), which also scans each minute.
The worker announces one deploy at a time, oldest first, under `for no key update skip locked`, so two processes never take one deploy: each transaction reads the next 50 open issues with a live production or graph result after its cursor, filtered by repository in SQL, takes their owner locks, appends the events and moves the cursor.
A deploy carries an optional `generation`, `image_digest` and `config_fingerprint`.
With a generation, the deploy is keyed by its repository, program and generation: the same generation again records nothing, one below the program's newest is `DeployNotNewest`, one deployed before the program's current deploy is `DeployNotNewest` too, and any other is a new deploy whatever its commit, so a config-only roll opens a new observation window.

`githubapp.Conclusion` holds the 11 conclusions GitHub documents for a check run, a check suite, a job and a workflow run, each with one class (pass, fail, no result, cancelled or not completed); the measures (`measures.OutcomeOf`) and the results read class a conclusion by `Conclusion.Class`.
The intake and the reconcile store only the conclusions the columns take, `success`, `failure` and `cancelled` in `delivery_runs` and `skipped` and `timed_out` too in `delivery_run_jobs`, and any other as none (`mapRunConclusion`, `mapJobConclusion`), so no measure sees `startup_failure`, `action_required` or `stale`.

A GitHub delivery can reach the intake more than once.
`applied_deliveries` records each effect a delivery applied, keyed by GitHub's delivery id (the envelope's `SourceEventID`) and the effect's name, in the effect's own transaction (`claimEffect`, `appliedOnce`): a delivery seen again writes none of the effects it applied, and a failed apply records nothing.
The reconcile deletes the records older than seven days (`PruneAppliedDeliveries`).

`Intake` records merge window facts for the repositories `DISPATCH_MERGE_WINDOW_REPOS` names (`window_facts.go`, `RecordWindowEnvelope`): reviews, check settlements, queue moves, draft flags, stack membership and merge groups.
It stores them in `pull_request_reviews`, `pull_request_window_facts`, `pull_request_window_checks`, `merge_window_repositories` and `merge_window_merge_groups`.
Each table notifies `dispatch_merge_window` only when a statement changes a row.
`Intake` does not decode these events for other repositories.
The listener's CI record (`cistore.Reader`) and check settlements use the same rule for each head (`window_checks.go`), without GitHub's check rollup.
An approval counts only once a writers-only GitHub read returns it. A review event is not proof of write access.

A queue move does not establish queue membership.
A queue move, a submitted approval or a review read interrupted by a newer event wakes `WindowReconcile` on `dispatch_merge_window_refresh`.
The refresh reads repositories with a queue move due and pull requests with reviews that need confirmation.
The same loop attempts a complete read every five minutes to recover missed events.
A sibling's refresh does not satisfy a due complete read under the shared `merge-window-reconcile` lease.
A failed queue read marks queue membership unread.
A failed direct or paginated writers-only read marks the affected reviews unread until the next complete read reads those pull requests again, approved or not.
A failed or absent read of the CI record marks the head's checks unread.
A failed search or rules read does not advance the repository's last complete read time.
A complete read revalidates an unchanged, complete short first page of the default branch's rules with a conditional read, and reuses the decoded rules only for the same repository, branch and App installation.
Each complete read and each refresh counts every HTTP request it sends to GitHub, by endpoint, repository, installation and answer, through an observer on the read's context (`githubapp.WithRequestObserver`), and logs the counts as `requests`.
Retries, attribution reads, installation lookups and token mints count too.
`ReadWindow` returns facts for each selected current head and the layer on each head branch.
It reads `pull_request_heads` without writing to it.
`LoadWindowSnapshot` maps those facts and each issue's project, board rank and resolved priority into a snapshot.

`mergewindow` imports no Dispatch delivery code.
It defines readiness (`Ready`), delivery rank (`CompareRank`), snapshot rules (`BuildSnapshot`), the conflict questions (`Needed`) and the verdict of each head (`Evaluate`).
`Evaluator` runs under the `merge-window` lease and wakes on a Dispatch event commit or `dispatch_merge_window`, not on `dispatch_merge_window_refresh`.
It loads a snapshot through `LoadWindowSnapshot`, asks the conflict worker the questions the verdict needs, and posts the check run when a head's verdict changes.
Each pass counts every GitHub request it makes for a repository, by endpoint, repository, installation and answer, through the same observer the reconcile uses (`githubapp.WithRequestObserver`), and logs the counts as `requests`: its token mints, its App identity read, its check-run reads and its check-run writes, refused ones included.
A pass whose check-token mint fails logs its line too, with the requests the mint made.
It stores each published verdict in `merge_window_verdicts`.
With no repository in `DISPATCH_MERGE_WINDOW_REPOS`, neither `WindowReconcile` nor `Evaluator` runs, so the window reads nothing from GitHub and posts no check run.
