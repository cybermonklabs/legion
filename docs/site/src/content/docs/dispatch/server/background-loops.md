---
title: Background loops
---
## Background loops

Dispatch's background loops come in three shapes, so that a database nobody writes costs them nothing except where GitHub gives them no change to wake on.
`cmd/dispatch/main.go` states the classes at the call site.

**Woken loops** run a pass at start and then only when a Postgres notification says their work may have changed, or when a due time their last pass asked for comes round.
With nothing written and nothing due they hold no timer and send no statement.
The loops that run passes (`duty.RunWoken`) start two passes no closer together than a gap of their own: for the four that replaced a ticker (the embedding queue, the reference excerpts, the edit notices and the suggestion outcomes) the period of that ticker, so under load each runs no more often than it did; the Legion facts consumer, which replaced none, states its own below and in its package.

- The embedding queue (`embedqueue.Run`) scans when a write enqueues a row:
  the issue trigger's `embeddings_enqueue` (migration `0151`) and each indexer's `embeddings_enqueue_window` (migration `20261102233625`) notify `dispatch_embeddings` for a new row or a text whose hash changed, and a write that leaves the text as it was notifies nothing.
  The `embeddings` rows the coverage pass writes wake it in process.
  Scans start at least 5 s apart.
  After each scan it reads when the earliest pending row falls due (a failed row's retry, or another process's claim lapsing after its two minutes) and arms one timer for it, never sooner than 5 s away.
  A throttled batch waits 5 s plus its backoff before the next.
  It takes no lease: its claim keeps two processes' scans off each other's rows, and only a process whose embedder has the one active identity claims or embeds anything (Search, below).

- The reference excerpt reconciliation (`docs.Service.RunReferenceExcerptReconciliation`, lease `reference-excerpts`) is woken by a row trigger on `refs` (`0153`) that notifies `dispatch_excerpts_owed` for each document mention left owed an excerpt, whichever build or command wrote it (`rebuild-refs` included).
  Batches of 20 documents start at least 2 s apart, the next as soon as that allows while a full batch leaves documents it can still record.
  A document it cannot read or record is deferred in `reference_excerpt_backoff` (`0152`), keyed by the version that failed:
  one minute after the first failure, doubling to at most six hours, plus up to a fifth again of jitter;
  a success deletes the row, and a newer version starts again from one.
  A document holding an element this build cannot read (`DOC_NEWER_CONTENT`), which a newer build wrote while two builds serve one database, is deferred the same way, its mentions left owed for a build that reads it.
  A deferred document stays out of the batches until it falls due, so documents that keep failing neither hold the loop at 2 s nor keep the ones sorting after them waiting, and the earliest due time is the loop's only timer.
  Each process's first pass also marks owed the excerpts a pre-`0092` build left stale (`refs.MarkStaleExcerpts`), once.

- The edit notice sweep (`docs.Service.RunEditNotices`, lease `edit-notices`) is woken by a row trigger on `document_edit_notices` (`0157`) that notifies `dispatch_edit_notices` each time a writer gives a notice a due time:
  a person's settled version opening or moving its quiet window, from either build.
  A sweep sends the notices that are due, each as one `artifact.human_edited` event, and then reads the earliest due time left (`document_edit_notices_due`) and arms one timer for it, so a notice goes when its quiet window ends.
  Sweeps start at least 5 s apart, the period of the timer it replaced:
  a notice still due after a sweep (past a batch of 20, or one whose send failed) is swept again 5 s later, and a notice goes at most 5 s after its due time.
  A held window, which names nobody and has no due time, neither wakes it nor keeps a timer.

- The suggestion outcome sweep (`api.RunSuggestionOutcomeSweep`) is woken by `dispatch_events` (`0107`), which every event commit notifies whichever process made it.
  Passes start at least 60 s apart.
  A pass reads the events after its cursor (`suggestion_outcome_cursor`, `0154`) and at or below the event log's safe horizon, as the per-process relay behind a reader's events subscription reads:
  event ids are not commit order, so a cursor moved past an event that could still commit would never judge by it.
  The pass takes that horizon once (`events.Horizon.Safe`, the server's one `Horizon`;
  the first pass after a start takes `events.Horizon.Await`, which waits until the event writes of Dispatch's database open at the call end, and ends with its context), and one left with an event above it asks for a pass 60 s on rather than re-reading at once, so a horizon an open event write holds back costs one pass a minute;
  the late commit's own `dispatch_events` notification wakes the loop as any other does.
  A pass also reads the suggestions no pass has judged yet (`write_suggestions.swept`, `0155`), in pages of 1,000, each page in a transaction that holds the cursor row `for update`, and judges only the pending suggestions those can resolve:
  the newly recorded ones, against all their events, and those whose source issue, source document or suggested issue a page's event names.
  An event or suggestion less than 60 s old waits for a later pass, which the pass asks for as its due time, so an agent's writes within a minute are judged together.
  The first pass on a database, whose cursor is null, judges every pending suggestion once, as every pass of the release before it did.
  A failed pass is retried a minute later.
  Like the embedding queue, it takes no lease:
  the cursor row each page holds is what serialises two processes woken by one commit, the first pass included, since the row is there from `0154` with a null `event_id`.
  The second process's page waits on the row and then reads the cursor the first advanced, so it judges what the first did not rather than the same page twice, and no wake is given up to another process's pass.

- The delivery settings both GitHub intakes route by are one cache per process (`delivery.SettingsCache`), read at start and again when `delivery_settings` changes:
  `delivery_settings_changed` notifies `dispatch_delivery_settings` (`0156`) for a change to any column but the freshness ones every GitHub event and reconcile pass rewrite.
  A settings change reaches a running intake without a restart, and neither intake reads the row per message or on a timer;
  a read that fails is tried again 30 s later.
  The release before this one polls the row every 30 s and may run beside it during a roll.

- The Legion facts consumer (`legionfacts.Run`, lease `legion-facts`) keeps each project's `issue_facts` and `issue_filings` true to their inputs, and holds no timer that rewrites a row.
  It is woken by `dispatch_events`, by `dispatch_legion_state`, which the Legion state intake sends for each batch of state events it applies and each whole read, by `delivery_changes`, by `dispatch_workflow_plans` and by `dispatch_workflow_runs` (below), and reads the events after its cursor up to the safe horizon it reads once (`events.Horizon.SafeOrAwait`, which waits on no open transaction past a process's first pass), the intake's observations and the delivery changes (`issue_facts_cursor`).
  It reads the observations by id with no horizon: the intake writes each project's on a runner of its own, so two projects' writes run at once, and every insert this build makes into `legion_observations` takes the observations' lock (`legion.ObservationsLockKey`, the advisory lock `(6901, 0)`) before it draws its ids and holds it to its commit, so the ids this build writes are commit order.
  The previous release's intake takes no such lock, so while a process of that release serves, one of its inserts can commit an id below one the cursor has passed, and that issue's row misses the observation; the whole read each project gets once no live process serves another stamped build (below) covers it.
  An observation stamped after the pass's moment, which a daemon whose clock leads Dispatch's writes, is held: it moves no row, and the page reads the rows of every project past it, so one daemon's clock holds back that daemon's rows alone (`legionfacts.readObservationPage`).
  The observations cursor (`legion_observations`) stands below the first row still held, and the cursor of the rows read ahead (`legion_observations_ahead`) at the last id a page read, with the moment it read them at; each later pass reads the held rows between the two once its moment has passed them.
  A change cursor lost by the change log's one rule (`delivery.CursorLost`, which reads the change's `at` and the cursor row's stamp of the last page that read the change log to its end, judged at each page's own reading of the clock) reads every project whole once; the routine prune of the change the cursor rests on, after a quiet day with passes that read the log to its end within its 24 hours, is no loss.
  A pass that leaves an event above that horizon (`events.Horizon.HeldBack`) or holds an observation asks for its next pass 250 ms on, doubling with each such pass in a row up to 10 s, and a pass that failed asks for its next 10 s on; every other pass answers no due time, and a pass that finds nothing new writes no facts row and only stamps its cursors, whose age the board's header reads (`legionfacts.CursorAge`).
  While an observation is held, the observations cursor keeps the stamp of the last pass that held none, so that age grows with the hold.
  No gap holds a pass a change woke: a change that commits while a pass runs earns the one pass after it, which starts as soon as the running one ends, so a row stands at most the pass running when the event that moved it committed, a lease retry (`legionfacts.PassRetry`) and its own pass behind that event, from the moment the safe horizon can pass it.
  A row holds its issue's facts closed at the newest input they read and how fast each grows after it (`as_of`, `growth`), so a pass that computes an issue whose inputs did not move writes nothing, and a read closes each open part at its own clock (`legionfacts.Row.At`).
  A project the running build has not read whole is read whole once (`issue_facts_computed`).
  A pass writes its rows and its cursors in one transaction, and their triggers record each changed row's change in the change log's outbox (`delivery_changes_pending`, `20261117100001`), taking no lock; the pass moves every pending change into `delivery_changes` right after its commit (`delivery.DrainPending`), a batch of at most 250 rows a transaction.

  - The consumer reads an issue's plans and its runs with no cursor: a plan write (`workflowstore.PutPlan`) appends no event and sends `dispatch_workflow_plans` with its issue's key at its commit, where it appended a tuple, a run write (`workflowstore.PutStep`) does the same on `dispatch_workflow_runs`, and the next pass computes that issue as it computes an event's issue, with the issues above and below it (`legionfacts.WorkflowSignals`).
    A run moves the row where its step is of a role the deployment defines: the run starts that step, and a run that failed and returned its task sends the issue back (`sent_back`).
    Each row keeps the counts of the tuples of its issue's plans and of its runs that its computation read (`plan_tuples` and `run_tuples`, each counted in the statement that reads the plans or the runs), and the first pass after the consumer starts, and the first after each connection of its listener, computes each issue whose stored counts differ from the counts now, one statement per project (`legionfacts.workflowMoved`), so a plan or run write whose notification reached no listener moves its row all the same.

  - A roll runs two builds side by side on one database, and each judges a project's record of its last whole read against its own start.
    A record another build wrote after this process started is a newer build rolling in, which this process yields to: it deletes no row or filing for it, stamping with its own build each its rule computes none for, and the build the record names computes again every row and filing another build wrote or stamped (`written_build` of `issue_facts` and `issue_filings`), woken by the change that write logged, so a roll ends with no row or filing of the older build left.
    The process does not leave such a record alone for ever: once the record is old enough (`legionfacts.registryLag`, the [sum of the registry's live window and heartbeat interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/)), names a stamped commit and no live process serves that commit (`processes.Live`), it reads the project whole and takes the record.
    That is one case of a wider rule: once no live process serves another stamped build, the running build reads each project whole once and takes the record, its own build's record included.
    The registry keeps no row of a process that has stopped, so each page that finds two stamped builds serving at once writes that moment into the row `stamped_builds_roll` of `issue_facts_cursor`, in the transaction that writes its records, and the reset check covers it as it covers the cursors (`legionfacts.resetSinceRead`).
    Once no live process serves another stamped build, a process reads whole each project whose record names its own build and was written at or before that moment, and the whole read moves the record past it; every process of the build reads the one row, so a process that starts after the other build's last process stopped makes that read as well, and a process that finds the record written after the moment reads nothing whole.

  - A reset of the logs between browser scenarios is met twice (`e2e/seed.ts` deletes, in one transaction, the event log's rows, the observations and the facts' cursors, and starts the logs' ids again at 1).
    A horizon above the event log's newest event is one a log since reset proved, so the pass forgets it (`events.Horizon.Reset`) and reads it again, as the keyword fill does, and the first pass after such a reset starts its events cursor in the new log rather than above the ids the new log hands out.
    A reset can also commit between a page's reads and its write, which would write the old logs' positions above the ids the new logs hand out.
    So the write's transaction first locks `issue_facts_cursor` in share row exclusive mode (`legionfacts.lockCursors`), which the reset's delete of the cursor rows conflicts with and `CursorAge`'s read does not, and then reads the cursor rows again: a reset that has deleted them and not yet committed makes the write wait for its commit, and one that has not yet deleted them waits for the write's commit and deletes what it wrote.
    The write is refused, writes nothing and answers that the pass held an input back (`legionfacts.resetSinceRead`) where the cursor rows are not as the page read them, since only the pass that holds the lease writes them, or where the page found none and a position it would write stands above the newest id of the event log or of the observations.
    The loop then asks for its next pass 250 ms on, which finds the cursors where the reset left them.

- The block schema is one value per process, built from the store's type nodes (`schemanodes.Installer`), installed at boot beside the migration run and again when a supertag or attribute node changes:
  the triggers of migration `20261109051232` notify `dispatch_block_schema`.
  A type is data, so a type added by a migration reaches a running server without a restart;
  a read that fails is tried again 30 s later and leaves the schema in use where it is, and so does a value the install refuses; `schemanodes.Installer` makes both checks, the read's (`schemanodes.Read`) and the install's (`pmdoc.Install`).
  Each read runs in one read-only transaction at repeatable read, so a migration that commits while it reads is read whole by the next read, never half.
  A store schema above the version this binary was built for is a store the next release migrated: the process installs it at its own version, with the elements whose `since` is at or below that version and nothing else, and keeps serving, its boot and `/healthz` unaffected, so a release that ships a type migration takes no process of the previous build out of service.
  A read that moved the schema the process serves first writes the numbers it serves now into its registry row (`processes.Registration.RefreshSchema`), then closes every document socket it holds (`docs.Service.CloseDocumentSockets`); the browser connects again presenting the schema its own build compiled, and that admission decides against the schema installed now.
  The subcommands that parse or write documents (`backfill-block-ids`, `backfill-anchor-blocks`, `backfill-graph-store`, `rebuild-refs`) install the store's schema too, after their migration run, so they hold documents to the store's types and not to the file this binary embeds.
  `backfill-files` moves file bytes and parses no document, so it installs no schema.
  Each type change is a migration of its own, which Database migrations lists (The type migrations of the block schema, below).

- The record of GitHub reads, which `/healthz` answers as `github` (see `cmd/dispatch` command documentation), is one copy per process (`githubreads.Copy`), read at start and again each time any process writes `github_read_attempts`:
  the table's row trigger notifies `dispatch_github_read_attempts` (`20261118020802`) with the read's name, and each of the four loops that read GitHub under a lease (the delivery reconcile, the architecture import, the webhook redelivery sweep and the CI reconcile, below) writes its read's row at the end of each pass that asked GitHub anything or met a failure, unless this process's shutdown cut the pass short.
  The copy is kept only where a GitHub App is configured and holds no timer, and the probe reads it alone, so `github` sends the database no statement;
  a read that fails is logged at WARN and keeps the copy it had until the next wake, which is a write by any process or the hub's next successful LISTEN.

The leased woken loops take their lease with no period.
A process that finds it held tries again
— every 2 s for the excerpts, every 5 s for the edit notices, every 10 s for the Legion facts, plus up to a tenth again (`duty.WokenLoop.Retry`)
— until a pass of its own runs, because the other process's pass may have read before the change that woke this one.

**Boot passes** run once at start:

- The drain of the delivery change log's outbox (`delivery.DrainPending`, `20261117100001`) runs once, before the process serves, with no lease: two drains take turns on the change log's lock and move each pending change once.
  A Legion facts pass moves every pending change right after its commit, and the delivery live hub drains before each read of the change log.
  A pending row left by a writer killed between its commit and its drain is moved by the next drain of any process, or else by the next process's boot before it serves (`delivery.DrainPending` states the bound).
  This drain is that boot's: it moves what such a write left while no process was alive, logs `dispatch: moved the delivery changes left pending into the change log` with `moved=<n>` when it moved any, and its own notification wakes every hub listening by then.
  A drain that fails is logged and the boot goes on, since the hub and the Legion facts passes drain again.

- The embedding coverage pass (`embedqueue.Cover`, Search below) runs once, with no lease.
  Its identity steps and the step that records each issue's inputs (`recordIssueSources`) run again after it:
  at once when this process's queue first embeds successfully after the pass skipped the identity steps for a canary the embedder did not answer, and every `identityRecheckInterval` (10 minutes, plus up to a tenth again) for as long as the process runs, so a vector an old-configuration process commits during a roll is dropped, and the inputs of an issue edited since the run before are recorded, so the refresh of its state row stops building and hashing its text.
  Only the process whose embedder has the active identity drops or re-admits anything;
  a process whose identity is not active sends no canary and looks again on the timer, since the identity it is configured with becomes active once no live process carries the one before it.

- The task progress reconciliation (`docs.Service.RunTaskProgressReconciliation`) counts every issue whose stored task count is not its latest version's.
  Every version write records its count in its own transaction, so nothing makes new drift while the process runs but a row another writer held during the pass:
  those are retried up to six more passes, the first a second later and doubling to at most a minute, and drift left after them is logged at WARN and left to the next start.

**Timers that stay**, because nothing announces what they would miss
— a webhook that never arrived (a push to a component source's branch among them, which the architecture import repairs), a delivery that failed, an expired key, a delivery a process that died still owes:

- The delivery reconcile (`delivery.ReconcileInterval`) and the architecture import (`architecture.SyncInterval`) run every 5 minutes through `duty.RunJittered`, the first pass after a random delay within one interval.
  The webhook redelivery sweep (Webhook redelivery, above; `redeliver.Interval`) runs every 2 minutes, its first sweep at start.
  Each waits the interval less up to a tenth of it after every pass (`duty.JitteredWithin`), drawn afresh every time, so no wait is longer than the interval and two processes' passes drift apart rather than ticking in step.
  Each hands its lease a period of 0.9 of its interval (`duty.LeasePeriod`), which every wait is longer than, so a lone process's pass is never refused as a period its own last pass served.
  `DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL` replaces the delivery reconcile's 5 minutes for an end-to-end test, and a deployment never sets it.
  `DISPATCH_TEST_REDELIVERY_INTERVAL` replaces the sweep's 2 minutes for an end-to-end test, and a deployment never sets it.
  `DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START=1` runs the architecture import's first pass as the process starts, rather than after the random delay, for an end-to-end test that must see a pass inside its window, as `DISPATCH_TEST_RECONCILE_AT_START=1` does for the delivery reconcile, and a deployment never sets either.
  GitHub has no feed of what these three would miss.
  A reconcile pass reads the pull request heads first: the rows a write left unread and the rows an older attribution rule judged, never a row a read has stamped on a timer (`delivery.ListStalePullRequestHeads`).
  It runs whether or not the deployment has delivery settings and outside the deploy repository's permission check (`Reconcile.runOnce`), since every deployment compares a recorded result with those heads;
  the optional [close step](/legion/dispatch/server/closing-stale-pull-requests/) runs next under the same lease, also outside the settings and deploy repository's permission check.
  Every other step of the pass needs delivery settings and that check, so without the settings only the head refresh and the close step, if enabled, run.

- The CI reconcile pass (`cireconcile.Interval`, lease `ci-reconcile`) runs every 5 minutes through `duty.RunLeased`, its first pass one interval after the start, and takes up the open pull request heads an event moved since a pass last looked (`pull_request_heads.ci_read_sha`), and beside a listener of the release before, where the process knows which listener ran in the last hour, every open head, stamped or not: it stamps a head whose CI record the listener's webhooks made, and reads from GitHub a head with no record, recording every check run, finished or not, every completed check suite, and the head's commit statuses where the App's token holds Commit statuses (CI reconcile, above).
  It lists no repository's open pull requests, so beside a listener that marks records a pass with no unread head reads nothing of GitHub.
  It needs NATS, whose `envoy_ci_state` bucket it binds and never creates, and the App private key; without either it is off and says so at start.
  Configure its verdict App to match the listener, as described in “CI reconcile” above.
  It records only the check suites whose App can hold a head, GitHub Actions' or one naming no App (`contracts.GithubSuiteCanHold`), whatever that App setting holds.
  Its tick records its period in `duty_passes`, so one process serves each period however many run, and `DISPATCH_TEST_CI_RECONCILE_INTERVAL` replaces the 5 minutes for an end-to-end test.
  That interval is the pass's own bound too: a pass that cannot take up every head it set out to take up within it ends there, logs its line and leaves the rest for the pass after it, so the lease is free when the next pass is due (CI reconcile, above).

- The GitHub rate reading (`runRateReading`, `cmd/dispatch/ratereading.go`) reads each installation of the App at start, then every 10 minutes (`githubrate.Interval`), and in the last minute before each counter reset of any installation (`githubrate.LastMinute`): the next pass is due at the earliest of the interval and, for each counter reset the reading knows and has not yet tried in its last minute, 45 s before it (`githubrate.BeforeReset`), or at once when that reset is already inside its last minute (`githubrate.Next`).
  So a pass that read an installation outside a counter's last minute and ended inside it is followed at once by a pass that reads that installation there.
  A known reset is the one the last pass that read that counter read: a reading that fails keeps the resets read before it, a pass that reads a counter replaces its reset, and a reset is dropped once it has passed or once its installation is no longer listed.
  A reset is tried once a line of its installation is written in its last minute, whether or not that line read the counter (a refused read, or a refused installation list, inside the minute counts too), and a tried reset asks for no more passes, even if GitHub's next answer names it a second later; a failure inside the last minute therefore leaves that hour with no last-minute reading of the counter, rather than asking GitHub again in a loop until the reset.
  Each installation's `before_reset` is true only when its line was written in the last minute before one of that installation's own known resets (`githubrate.InLastMinute`): the resets this reading read, and for a counter it did not read, the reset read before.
  So a failed reading in a last minute, a refused mint or a read GitHub answered with no counter, is a `before_reset` line carrying its `error`, which says that minute was tried and read nothing; an installation with no known reset says false on a failed reading.
  A pass reads first the installations with an untried reset in its last minute, and still reads every one, one line each.
  GitHub announces no counter, so nothing replaces the timer.

  - A pass lists the installations under the App's JWT (`GET /app/installations`, every page) past the client's ten-minute cache of that list, since the cache's ten minutes are the reading's whole interval.
    For each installation it mints a token and reads the REST core counter from the headers of `GET /repos/OWNER/REPO/actions/workflows?per_page=1` on the first repository `GET /installation/repositories?per_page=1` lists, read once and remembered until GitHub answers it 404, and the GraphQL counter from `resources.graphql` of `GET /rate_limit`.
    Those three reads are sent whatever `github_rate_limits` holds the installation to (`githubapp.Client.ReadPastHold`), since the installation it holds is one that spent its budget, and the reading before the reset is the one that must say so: about 6 + 2N core calls an hour of a held installation from each process, N being the App's installations.
    A limit GitHub answers one of them with is still recorded there, so every other read of the installation stays held.
    A secondary limit is the one hold the reading obeys, since GitHub asks a client to send nothing while one holds and may ban an integration that goes on: once GitHub answers any call of the process with an installation's token with one, the process's `githubrate.Counter` notes it until the end GitHub asked for (`Retry-After`, else a minute, at most an hour), and the reading sends that installation nothing until then (`githubapp.Client.SecondaryUntil`).
    GitHub names the core counter in the headers of every answer, a refusal too, so a refused workflows read still gives it, and so does an answered listing that gives no repository to read it on: a refusal, no repository, a name that is no repository's, or a body that is no JSON.

  - The reading logs one INFO `github_rate_reading` line for each installation listed, as JSON on stderr through a logger of its own, beside the process's text lines: `program` (`dispatch`), `process` (the host name), `project` (empty), `app_id` and `app_slug` (the App's id and current slug as the installation list names them for each installation, with `GET /app` read only where the list names neither, and its failure failing no reading), `owner`, `installation_id`, `installations` (how many the list held), `permissions` (each permission the installation grants the App and its access, as `GET /app/installations` named them, `{}` where it named none, on error lines too; a value that is not text is left out) and `before_reset`, then `core_used`, `core_limit`, `core_reset`, `core_own`, `graphql_used`, `graphql_limit`, `graphql_reset` and `graphql_own`.
    A reading that fails carries `error` in place of the counters: a refused token mint (which `github_rate_limits` still holds under the App's scope), a secondary limit that holds the installation, a read GitHub did not answer or answered with no counter, `GET /rate_limit` refused, or a counter that reset before the own-call snapshot.
    The `error` holds at most 1,024 bytes (`githubrate.ErrorLimit`): a longer one is cut at a whole character and ends with the length it was cut from.
    So a pass logs as many lines as the list held, and a list that fails or holds no installation logs one line with its `error`, which names no installation and so carries no `permissions`.

  - `core_own` and `graphql_own` are this process's own calls on that counter since its last reset, by caller kind: the process's two GitHub clients that call with an installation token count on one `githubrate.Counter` (`githubapp.WithRateCounter`), the API's, which the architecture importer and the delivery intakes and reconcile share, and the CI reconcile's; it learns each token a client mints with its installation, and each call counts under the kind its context carries.
    The kinds are `architecture_import`, `delivery_reconcile` and `ci_reconcile` for those leased passes (the one `githubreads.Begin` of each pass names its read and tags its calls), `webhook_intake` for the two delivery intakes, `api` for the API's routes and the GitHub proxy, `rate_reading` for the reading itself, and `other` for a call nothing tagged; `webhook_redelivery` would appear only were the sweep to call with an installation token, and it calls with the App's JWT alone.
    A call under the App's JWT is in no count, since GitHub charges it to no installation: the webhook redelivery sweep's calls, installation lookups and token mints.
    Neither is GitHub's `GET /rate_limit` endpoint, at the API root or at a GitHub Enterprise Server's `/api/v3` root, which costs nothing, nor an answer of `304 Not Modified`, which GitHub charges an authenticated request nothing for; a read of a repository named `rate_limit` is counted like any other.
    The used counts are REST requests or GraphQL points, while the own counts are answered calls: a GraphQL query can cost several points, and a refused REST call can cost nothing, so subtracting the own counts does not measure every other holder's use.

  - The reading takes no lease and runs in every process with the App's private key, since the own counts are each process's; a pass costs each installation one core call, the workflows read, and one more where the installation's repository is listed again, at its first pass and after GitHub answered the remembered repository 404; an installation whose listing gives no repository is read from that listing alone, one call a pass.

- The keyed writes' maintenance sweep (`api.RunMaintenanceSweep`, lease `suggestion-outcomes`, `api.MaintenanceSweepInterval`) deletes the `Idempotency-Key` rows past their 24 hours, ends and clears the answer runs the going routes leave behind (Answering a question, below), deletes the oldest search records past their 90 days with their opened hits, at most 1,000 a pass (Search, below), and then sends every delivery a process that died left owed (Keyed writes, below), once a minute across the processes:
  its pass records its period in `duty_passes` like the timers above, so the other process's tick inside a period already served skips.
  `DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL` replaces the minute for an end-to-end test, and a deployment never sets it.
  No notification replaces this timer, which is why it is the one piece of maintenance that stayed one:
  a key passes its window by the clock alone, an answer run passes its own and a search record its 90 days by the clock too, and a delivery is owed because the process holding it died, which commits nothing to announce.
  It keeps the lease name the suggestion outcome sweep carried this work under, so during a roll the earlier release's pass and this one still exclude each other on it.

Outside these classes, the document compaction sweep (lease `document-compaction`) runs every hour from a tick at start whether or not NATS is configured, the display tree fill (lease `text-tree-fill`, `texttreefill.Run`) runs every hour from a tick at start and holds its lease for a whole pass, which is as long as it takes to store a tree for every stored text that has none at this build's display-parser version, the outbox's publish scan is woken, never periodic (`outbox.Run`), the settlement resumption still runs every minute, the block index reconciliation (lease `block-index`) and the reference forms drain (lease `refs-forms`, `docs.Service.RunRefsFormsReconciliation`) each run every 30 s (every 2 s while a batch is full) and the repair of closed and reopened issues' asks (lease `issue-ask-repair`, Database migrations below) every 10 minutes after its boot pass, each recording its passes in `duty_passes` with its period, and the per-feature listeners (the delivery live hub, the event stream relay and the events outbox) keep their own connections and keep-alive pings.
Each pass of the settlement resumption arms at most 50 owed documents, closed and open issues' alike: first the documents that no pass tried, then the documents that a pass tried, oldest try first.
The pass records each try in the database (`doc_settlements_pending.tried_at`), so the process that takes the lease next reads the same record.

**The search table's worker and fill** (`api.RunSearchItemsWorker`, `api.RunSearchItemsFill`, Search below) keep `search_items`, and neither has one of the three shapes above.
The worker runs in every process with no lease: every second it drains `search_items_queue`, at once again while a batch of 500 queue rows (`store.SearchItemsQueueBatch`) comes back full.
It polls because nothing notifies: inside a person's transaction a trigger writes at most one queue row and nothing else.
Each batch is one transaction that first takes one advisory lock, `pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`, and only then reads the live tables, so two processes' workers and the fill write the table one batch at a time, and no row read earlier lands over a row read later.
A batch that fails is logged at ERROR and its queue rows wait for the next tick, since they go only with the batch's commit.
The fill is leased as the embeddings `project_key` fill is (Running more than one process, above): one pass in the background, started at boot, that one process of a roll makes under the lease `search-items-fill` while the other tries for the lease again every five minutes until the record reads done.
It walks the five kinds in key order, each batch one transaction under the same lock, and keeps its place in the one row of `search_items_fill`, so a process stopped mid-pass leaves the next pass its cursor.
A batch reads at most 200 items (`store.SearchItemsFillBatch`), and the pass sizes each batch by how long the one before it held the lock, since a worker batch waits behind the fill batch that holds it: a pass, a resumed one too, starts at one item, and so does each kind after the first, because the next kind's items cost what the pass has not measured; a batch past 250 ms (`store.SearchItemsFillBatchTarget`) sets the next to its size scaled down by 250 ms over the time it held, down to one item, so one long batch is corrected at once; and a batch under half of that doubles it, up to 200.
It logs `dispatch: the search items fill began` with its cursor, `dispatch: the search items fill is writing` every 30 s while it runs with the size of its next batch, and `dispatch: the search items fill finished` with its rows, batches and duration; a pass whose record reads done logs `dispatch: the search items fill has nothing to do: every searchable item has its row` and reads nothing else.
A failure is logged at ERROR and the process serves on, and a record that is gone, its row or its table, is logged once and the process does not try again.

**The coverage counts loop** (`embedqueue.RunCounts`, Search below) has none of the three shapes above.
Every process runs it, with an embedder or with none, from the moment the server listens and the registry admits the process, so no start waits for it:
it fills the coverage counts where no fill has ended, then folds the writes' delta rows into them every 10 s, plus up to 1 s, and recounts them, each recount starting 11 minutes less `coverageRecountTimeout` after the one before started (with a jitter while that bound is under a minute), so a write the triggers missed is counted within 11 minutes.
Each fill, fold and recount takes one advisory lock inside its own transaction, so two processes' runs take turns rather than lease the work.

**The keyword fill** (`textversions.Run`) is a held duty, not a loop woken per pass, and it has none of the three shapes above.
It writes `search_text_versions`, the keyword table of each past version of the searchable text, from the event log (Search, below).
One process at a time holds its `duty.Hold`, named `search-text-versions-fill`, and fills the table for as long as it serves.
A lease taken per pass would move the fill from one process to another at each pass, and the pause below reads only the answers reads of the process that writes.
The fill starts only after the server listens and the registry of live server processes admits this process (Running more than one process, above).
So the fill never runs inside a migration, and it never runs in a process that the registry refuses or has not admitted yet.
A process that the registry has not admitted serves no answers read, so the pause below would read nothing.
`DISPATCH_SEARCH_FILL=off`, read once at boot, defers the fill: the process starts no fill, takes no hold, writes no row of the table or its cursor, and logs `dispatch: the keyword fill is deferred; this process fills no keyword table` once (`setting=DISPATCH_SEARCH_FILL value=off`).
The same line says whether each table holds a row: `search_text_versions_rows` and `search_text_versions_fill_rows`, each `none` or `some`, read by `select exists(select 1 from public.<table>)`.
The read reads no column and stops at the first visible row, but it may scan dead rows before that one; the statement timeout below bounds that.
Each read runs in a read-only transaction of its own, under three bounds:

- `lock_timeout` of 5 s: Postgres ends a wait for a lock on the table with 55P03.

- `statement_timeout` of 6 s: Postgres ends a read that runs on for any reason with 57014, so no read is left running at the server.

- A client deadline of 10 s for each table, which also covers taking a connection from the pool, a dial or a wait for a free one included.
  At that deadline pgx closes the connection and asks the server to cancel the statement.
  `DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT` replaces that deadline for an end-to-end test with one past the statement timeout, and a deployment never sets it.

The two reads run one after the other before the server listens, so they delay the boot by at most 20 s in all; a lock on a table alone delays it by about 5 s for that table.
`DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT` replaces the 5 s lock timeout for an end-to-end test with one of at least 1 ms (the reads send it to Postgres in whole milliseconds, and Postgres reads a `lock_timeout` of `0ms` as none), the statement timeout staying 1 s past it and the client deadline 4 s past that, and a deployment never sets it.
The read takes ACCESS SHARE on its table and holds it until its transaction rolls back or its connection ends, normally milliseconds after the read; no statement timeout bounds how long it holds it.
Row writes go on beside it, but a `TRUNCATE` or another statement that wants ACCESS EXCLUSIVE waits behind it for that long.
A read that fails, a timeout included, gives `unknown` and the error in `search_text_versions_rows_error` or `search_text_versions_fill_rows_error`, and the boot goes on.
So the boot log alone, with no read of the database, shows whether a process started with the fill off found both tables empty.
No route reads the table yet (Search, below), so search answers alike with the fill off, and a later boot with it `on` or unset starts the fill from the cursor where it stands.
`on` and unset start the fill; any other value refuses the boot, naming the variable.

- `textversions.holdOptions` sets the fill's hold lifetime, renewal interval and stop margin.
  Each renewal extends the hold on the database's clock.
  The holder stops writing before the hold expires.
  Each other process stands by.
  A standby tries for the hold at once, on release (`dispatch_duty_holds`), and at each `textversions.standbyRetry` interval.
  If the holder dies, a standby can take the hold within one retry interval after it expires.
  When the process stops, the batch in flight commits or rolls back, and the holder releases its hold before the pool closes.

- The holder runs a pass when it takes the hold, and then each time a commit writes an event (`dispatch_events`).
  These two wakes are the fill's own, on the shared listener (below).
  A pass reads the event log's safe horizon once (`events.Horizon`) and writes the rows of the events above the cursor up to that horizon, in id order.
  While the horizon stands below an id that a read of the horizon saw, the holder reads it again after 1 s, then 2 s, 4 s and 8 s, until the horizon passes that id.
  An event write that rolls back ends with no notification, so nothing else wakes the fill for the events that wait behind it.
  A fill that is caught up holds no timer and sends no statement except the renewal of its hold.

- Before each batch the fill asks `sessionanswers.Latency`, which times the answers reads (`GET /api/v1/agents/{session_id}/answers`) that this process serves.
  The route times each read from the moment it enters the route's handler chain, as the access-log line times it.
  The fill pauses while a read that took longer than 800 ms ended within the last 10 s, and while a read has run longer than 800 ms and has not ended.
  It asks again each second, and it continues when neither condition has held for 10 s.
  A batch that runs while a read becomes slow commits, and the pause holds back the next batch.

- The cursor row is the one row of `search_text_versions_fill`: every event at or below its `event_id` has its rows.
  The fill creates the row when it finds none.
  A new holder, in this process or in another, continues from the cursor, so no event gets its rows twice and no event is missed.
  Each batch checks the log against the cursor (`events.EventLogWasReset`).
  When the log was reset, the batch deletes the rows of both tables and writes the cursor row again at event 0 with no reach, in one transaction, and the fill starts again from the first event.
  An event whose payload the rules cannot read stops the fill at that event.
  The fill then tries the pass again after 1 s, doubling to a minute, and logs the error each time.

- A batch reads at most 500 events and at most 2 MB of the text its vectors are made from.
  Each event of a type the rules read counts its payload, and a post whose event cut its body counts the body its present row holds too: the read of the events bounds those.
  An event that starts a version counts what that version's vector reads besides, measured while the rules decide:
  an issue's row counts the markdown of the primary document version it names (version 1 for `issue.created`, the version it carries forward for `issue.updated` and `issue.closed`, the named version for `artifact.version`), and a post whose event cut its body counts the whole body the rules give it, where that is longer than its row's.
  The rules end the batch before the first event that takes it past 2 MB.
  The title that an `artifact.version`'s row carries forward is not counted, at most 3,000 bytes a row.
  An event that counts more than 2 MB is a batch alone.
  A batch is one transaction.
  It locks the cursor row, checks that `duty_holds` still names this holder live, writes the rows, moves the cursor, stores the reach, and commits.
  A holder that lost its hold writes nothing.
  `lock_timeout` is 5 s, and `statement_timeout` is 10 s plus 1 s for each MB the batch counts.
  `idle_in_transaction_session_timeout` is 10 s, which ends the transaction of a holder frozen inside a batch and frees the cursor row.
  After each batch the holder rests for as long as the batch ran, so the fill takes at most half of the time of one backend.

- The fill logs when it takes, loses or releases its hold, when it pauses and continues, when it finds a reset log, and when it keeps a cut body.
  While it catches up, it logs a progress line at most every 30 s.
  When it is caught up, a pass logs at most once a minute the reach, the lag of the reach behind `now()`, and how many events the cursor is behind the newest event.
  It takes two connections of the lease pool: `search text versions fill`, for its hold statements, batches and reads, and `search text versions fill hold renewal`.

**One shared listener per process.**
Every woken loop waits on the process's one `pglisten.Hub`, the shared LISTEN connection the document rooms' room sync is registered on too (named `dispatch-listener <process id>` in `pg_stat_activity`, logged under the owner `dispatch`), which holds one connection from the store's listener pool and LISTENs on every loop's channel beside the room-sync channels.
A channel is registered only for a loop that will run:
`dispatch_embeddings` only with an embedder, `dispatch_delivery_settings` only with NATS and the GitHub App, `dispatch_legion_settings` only with NATS, and `dispatch_github_read_attempts` only with a GitHub App configured.
No loop waits for the listener: each runs its boot pass whether or not it has connected, and keeps its due-time timers while it has no connection.
Postgres does not replay a notification sent while nothing listened, so the hub signals every loop after each successful LISTEN, the first included, and a change made while it was redialing (backing off 1 to 30 s) is caught up then.

**The GitHub intake** (`delivery.Intake`) checks each message's subject before it decodes anything:
only `notifications.github.<owner>.<repo>.pr.<n>`, with nothing after the number, `notifications.github.<owner>.<repo>.workflow.<file>.<action>` and `notifications.github.<owner>.<repo>.push.branch.<branch>` can carry a kind it handles, and every other subject
— checks, comments, issues, a push of a tag, job events, `pr.<n>.review` — is acknowledged with no decode.
A wanted message runs under its key: a pull request under its repository and number, read from the subject, a push of a branch under its repository, read from the subject, and a workflow run under its payload's `repo` and `run_id`.
The intake hands a push of a branch to the architecture importer, which imports every enabled component source on that repository and branch at once rather than at its next five-minute pass (`delivery.PushImports`, `architecture.Importer.Pushed`).
The intake binds its durable and runs whether or not `delivery_settings` holds a row (`Intake.Run`): a `pull_request` envelope's head row and a push of a branch read no setting, and only the delivery timeline's own work, a merged pull request's row and a workflow run, waits for the settings (`Intake.route`).
It binds only once the settings cache's first read of `delivery_settings` has answered, whatever it found (`SettingsCache.Read`), so a deployment with settings never routes an envelope by the nothing the cache holds before that read.
Its durable asks for new messages only (`DeliverNewPolicy`), and a take-over that creates it with no start recorded creates it at the stream's next sequence, as an explicit start, so a first bind hands the intake none of the stream's retained history.
A take-over of a durable that exists starts it right after its ack floor, by the rule the session consumers read the floor with (`bus.AckFloor`), and a durable that delivers from the stream's first message (`DeliverAll`), has no start of its own and whose own delivered and acknowledged counts are 0 starts at the stream's next sequence too (`takeOverStart`, which says why each start is what it is).
A start past the stream's end, after the stream was cut or created again, is moved back to the first message the stream holds and logged at `ERROR`, as the session consumers move one (`withinStream`).
A durable lost while the intake delivers from it, deleted or gone with the stream's data, is logged at `ERROR` and created again right after the last ack floor the intake read of it, a start recorded in the hold's token so another holder creates it there too, and the envelopes published before the new create are delivered (`heldDurable.check`).
A push is no delivery fact: a push of a branch calls the importer once, a push of a tag calls nothing, and neither records an `issue.deployed` or moves the Delivery page's event freshness, `last_event_at` (`TestTheIntakeHandsABranchPushToItsImporter`).
A hand-off that fails is logged at `WARN` (`process event`) and the envelope acknowledged, as `Intake.deliver` does for a handler's error other than `ErrHeadNotStored`, since the importer's five-minute pass imports the source all the same.
Messages of one key run in delivery order, each after the one before has finished, since each fetches its pull request's or run's current state from GitHub and writes it, and run at once an older fetch could be written over a newer one;
messages of different keys run at once, at most 4, the durable's `MaxAckPending`.
Its durable's `AckWait`, `MaxAckPending` and filter subject are unchanged.
Every envelope is acknowledged once its handler has run, whatever the handler made of it, with one exception:
a `pull_request` envelope whose pull request's head row could not be stored at all is handed back to NATS instead, after `delivery.headWriteRedeliverAfter` (10 s), for as many as `delivery.headWriteMaxDeliveries` (30) deliveries of it, and acknowledged with an error at the last of them.
No reconcile pass repairs a head row that write did not reach, since the passes read only the rows a write left unread: a row never written is offered to no pass, and a row the write missed keeps the head of the write before it until the pull request's next event.
That hand-back is the process's own answer to the durable rather than the stop's, so it is made only while the process still holds the durable's hold and the hold records the deliver subject the envelope arrived on:
a process whose hold has lapsed publishes nothing, and the next holder's take-over, which recreates the durable at its ack floor, hands it that envelope once.
Once the stop has begun, it is withheld too unless NATS has taken the stop's drain on a live link and answers within `bus.ConnLockWait` (100 ms) that the connection is connected (`intakeDelivery.handBackOwn`), since a stop waits for the handler that makes it.
Outside any stop, the hand-back is published; on a reconnecting link between attempts it is refused at once (the bus sets no reconnect buffer) with an INFO line, and the envelope comes back after the durable's ack wait (`intakeTuning.ackWait`, 5 min) rather than after 10 s.
While an attempt holds nats.go's lock, the publish waits until the attempt ends.
A message whose acknowledgement NATS refused is handed back the same way.
The count the cap is measured against is the consumer's own (`NumDelivered`), so a take-over starts it afresh and the cap bounds the in-flight slots of one consumer rather than the deliveries of all time.
`Intake.StopDelivering` hands the durable over, and the intake's run loop calls it when the process stops, when its hold is lost, and when a check finds the durable delivering elsewhere.
It ends the subscription the bus client holds for it
— after the client has replaced its connection, the one the client bound on the new connection
— and gives up that subscription's registration on the client, so no reconnect binds it again and a later subscribe starts afresh (`bus.Client.DrainSubscription`).
On a live link it ends it by draining it, so the server delivers it nothing more while nats.go hands the callback what the client had already buffered;
with the link down it unsubscribes it instead, and nats.go then drops what that subscription had buffered without calling the callback at all, so those messages are not handed back and there is no drain to wait for — the take-over that follows recreates the durable at its ack floor, so the next holder is handed them at once (`takeOverConfig`).
Either way it holds every message waiting behind its key, and every message the callback is handed meanwhile, until no handler is running.
The messages in their handlers get until the stop's deadline
— `intakeStopBudget`, 15 s after `Run`'s context ends, armed when it ends
— to finish and be acknowledged; the handlers still running then are given up, their GitHub calls cancelled, and their messages negatively acknowledged.
Only then does it negatively acknowledge the held messages, so NATS redelivers them at once to the next holder, which can then not start a pull request's or run's next message while this process still works on the one before it.
The stop's drain and unsubscribe, and the acknowledgements and hand-backs of the handlers it waits for, whether begun before the stop or after, each wait for NATS at most `bus.ConnLockWait` (100 ms), since nats.go holds its connection lock through a reconnect's dial and handshake: a call NATS has not taken by then goes on without its caller (`callNATS`).
A hand-back publish NATS has not taken in that time is published once NATS takes it (`intakeDelivery.publishHandBack`).
The run loop releases the hold only once every hand-back the stop published has reached the server, which a flush of up to 1 s confirms (`heldDurable.handBacksReached`).
With one still pending at the stop's deadline, or a flush that does not answer, `Run` returns and the hold stays renewing on a goroutine of its own (`heldDurable.finalizeHandBacks`).
It releases only once the hand-back has reached the server and a flush on the connection it was written to answers, or once the connection has closed.
Each hand-back marks the intake client's connection until such a flush confirms it (`bus.Client.MarkUnconfirmed`, `bus.Client.ConfirmMarked`), and a marked socket is reset rather than closed, at `Client.Close` and when nats.go gives the connection up as stale and reconnects:
so the hand-back's bytes still in the kernel's send queue are discarded rather than sent after the release, and a flush on the new socket after a reconnect confirms nothing the old one could still send.
A socket that carries no unconfirmed hand-back closes normally, as every other bus client's does.
The release waits for every hand-back the connection carries, not only the latest delivery's: a take-over the intake made again under the same hold can leave an earlier, stopped delivery whose hand-back no flush has confirmed, so a stop whose latest delivery handed nothing back still flushes while the connection carries a mark (`bus.Client.CarriesUnconfirmed`), and a flush confirms only once every marked hand-back has been taken and none was marked behind its PING.
A hold lost meanwhile — its renewals failing, as when the database is out of reach — cannot be kept, so the intake severs its NATS connection instead (`heldDurable.severHandBacks`, `bus.Client.Sever`):
it resets the connection's sockets without waiting for nats.go's lock, so neither a publish waiting behind a held write nor what the kernel had not sent reaches the server, and the bus client dials a new connection.
The hold reports itself lost `intakeHoldMargin` (2 s) before its row lapses, so the sever comes before any standby can recreate the durable.
Every delivery made under a hold has a watcher of that hold of its own (`heldDurable.watchLoss`), which does this on a goroutine nothing else of the intake blocks: at the loss it seals the delivery and severs unless every hand-back it made has landed and a flush answers within 1 s.
The watcher ends once the delivery's stop has sealed it with nothing handed back, or once a flush confirms its hand-backs, so the take-overs an intake makes again under one live hold (after a create or a token write that fails, or a check that finds the durable elsewhere) leave no goroutine behind; a stopped delivery whose hand-back is still unconfirmed keeps its watcher until the loss.
The sever reaches the connection without the bus client's own lock, which a caller holds while it waits for nats.go's, and a socket whose write failed is reset when nats.go closes it, so its unsent bytes are dropped too.
Dispatch shutdown closes that client, which resets each socket that still carries an unconfirmed hand-back, then waits for the finalizer to release the hold through the still-open pool.
Each intake's client writes with a 5 s deadline (`delivery.IntakeWriteDeadline`, nats.go's `FlusherTimeout`), where nats.go's default is a minute: a write to a frozen link holds nats.go's connection lock, and `Client.Close` and nats.go's ping timer wait for that lock.
A reconnect attempt through a frozen link holds the lock too, through its dial and its handshake, each bounded by the bus's 5 s connect timeout.
`Client.Close` waits behind each write queued on that lock, each up to 5 s while the link takes no byte, so no fixed time bounds the close (`delivery.IntakeWriteDeadline` says why).
The close and the release normally finish inside the shutdown reserve, and after the close the finalizer can spend up to the [intake hold renewal interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) releasing the hold.
A process killed before that ends the renewal with its connection, and the standby takes over at the lapse, up to the hold's TTL after its last renewal:
a hand-back that reached the server after a standby had recreated the durable would move that message's pending entry on the standby's consumer.
Every one of those answers, a given-up handler's, a held message's and one a refused acknowledgement makes alike, passes one rule (`intakeDelivery.handBack`).
Outside any stop, the hand-back is published; one made while a write holds nats.go's lock is left running and lands when the lock frees, and one on a reconnecting link is refused at once and comes back after the ack wait.
Once the stop has begun it is withheld unless NATS took the stop's drain on a live link, and after that, withheld when NATS does not answer within `bus.ConnLockWait` that the connection is connected:
nothing then says when the server has the subscription's interest gone, and a hand-back would wait for the reconnect.
It is withheld too once the hold's loss deadline has passed, as the head-write hand-back above is:
from that moment the durable the answer names may be one a take-over has recreated, where it would move the new holder's pending entry for that message and have it delivered a second time.
A holder whose stop runs on past the lapse — one frozen and resumed, one whose handler was given up a margin after the deadline — begins no new hand-back, and the take-over's recreate at the ack floor hands messages it left outstanding to the new holder once.
A hand-back that began before the lapse may still be waiting on NATS, and the hold is released only once each such hand-back has reached the server, as above.
Last it waits for a drain it began to end, cut short by that deadline or by a read of whether NATS is connected, made every 10 ms while it waits, that does not answer within `bus.ConnLockWait` or answers that it is not: nats.go ends a drain under its connection lock, which a reconnect attempt holds.
Cut short, it unsubscribes, with an ERROR line, and what nats.go had buffered for the subscription is not handed back and waits for the take-over; on a slow but healthy link, one read that takes over 100 ms does that.
Once the stop's drain has ended, or it has unsubscribed, no hand-back of that subscription begins any more (`intakeDelivery.seal`):
an unsubscribe does not wait for a subscription callback that is still running, and a callback handing back a message the client had buffered is either admitted and counted before the run loop decides to release the hold, which then waits for it, or withholds its hand-back (`intakeDelivery.admitHandBack`).
The run loop then releases the durable's hold once its hand-backs have reached the server, so a standby takes it over at once rather than at the hold's lapse.
A take-over under way when the context ends — a standby's poll
— spends the same deadline rather than starting one of its own:
its own bounds (`takeOverFinishWithin`, 10 s, and the hold's deadline) end it inside that budget, and no attempt starts once the context has ended.
The server's shutdown waits for `Run`'s stop, which begins at the signal and gives handlers 15 s from it, then closes the intake client and waits each pending hand-back finalizer before it deregisters the process and closes the database pool.
That wait can outlive the usual shutdown reserve only while `Client.Close` waits for nats.go's lock, behind the writes queued on it, each until the 5 s write deadline (above), or behind a reconnect attempt's dial and handshake; a kubelet kill then ends the client and renewal, and the hold lapses.

### The Legion state intake

The Legion state intake (`legion.Intake`, `internal/dispatch/legion/intake.go`) takes every Legion daemon's state events from the durable `legion-state-events` on `notifications.legion.*.state`, under a hold as the GitHub intake's is (`delivery.NewHeldDurable`), and runs whenever the process has NATS, with or without the GitHub App.
A daemon publishes one message for each transaction it committed that moved what Dispatch observes: an issue's phase, tree, slot, wait or step role, a role's claim, the admission block, or its boot.
An issue's step role (`stepRole`) is the role of the deployment whose step the issue runs or is held from, so a move from one step of the deployment to another, which moves no phase, publishes a message that names the step role.
Each message names the store its sequence is counted in (`stateId`, which the state route serves as `daemon.stateId`), and the intake applies no message of another store than the one its starting point read, and no message at all while no good whole read has given the project's cursor a store.
A write of the project's Legion setting that names another daemon, and a delete of the setting, record the store the cursor held as the store of the daemon the setting named before, with the URL the cursor followed (`legion_event_cursors.previous_state_id`, `previous_state_url`).
The intake finishes each message of that store unapplied while the cursor holds no store or another store, and logs `legion intake: a state message of the daemon the project's Legion setting named before is dropped` at INFO, at most once an hour for each project.
Such a message runs on the project's runner, as every message does: it waits behind a whole read in flight, for one `legion.RequestTimeout` at the most, and is judged against the cursor that read leaves.
It calls for no read of its own, and holds one only as a message past the cap below: where a read is owed, is due and no message holds it, it asks for that read, at most once a minute, whatever store the cursor holds, and the intake acknowledges it and makes the read on the project's runner after it.
It asks whatever store the cursor holds because the setting's own daemon can be redeployed into that store, and its messages then carry that store's id, so the intake cannot tell them from the old daemon's; it adds no reason to the read it asks for.
A good read that gives the same store clears both columns.
A write back to the URL recorded names that daemon again and clears both, so its messages then hold and make an owed read as every message does.
A good read made for a message of another store that finds the cursor's store unchanged marks that message's store as no daemon of the project (`legion_event_cursors.foreign_state_ids`, 8 stores at the most), unless it is the store the setting named before, which stays recorded as that store and is never marked (`cursor.marking`), and the intake finishes that store's later messages as it finishes the messages of the store the setting named before, logging each drop as one of another store (`legion intake: a state message of another store than the starting point's is dropped`, at INFO, at most once an hour for each project).
A boot of a marked store, or of the store the setting named before, while the cursor follows the setting's daemon in another store a read verified, calls for a `store` read in place of being dropped, on the project's runner and past the cap below alike, so a daemon that a redeploy started behind the setting's URL in that store is found again; a good read that finds the store takes the mark off, or clears the record of the store the setting named before.
Every write of the setting that resets the cursor clears those marks.
A write that names another URL, or a delete of the setting, while a message holds the owed read ends that hold, whatever daemon the cursor followed, none included, and records that message as released (`legion_event_cursors.released_holders`).
At that message's next delivery while the project has a setting the intake acknowledges it unapplied, takes its record out and no other, marks its store as no daemon of the project unless it is the store recorded or the cursor's own, and logs `legion intake: a write or a delete of the project's Legion setting ended a state message's hold of the owed whole read, so it is acknowledged unapplied` at INFO.
When a record is added and when it goes, a delete and the oldest of more than 8 included, is the rule of `cursor.reset` (`internal/dispatch/legion/cursor.go`), the one place it is stated in full.
A message whose events do not run from its `firstSeq` to its `seq`, one sequence each, does not decode: the intake logs it at ERROR, acknowledges it and moves no cursor.
A transaction whose events pass 900 KB goes out as consecutive messages, split between events (`stateMessageBound`, `packages/daemon/internal/daemon/outbox.go`), and each of them but the last carries `more: true`.
The intake holds those parts in `legion_event_parts` and applies the events of all of them in one batch when the last part arrives, so no row holds a value of a transaction that did not arrive whole.
Messages run under the project their payload names, one at a time per project, and each transaction applied writes the fields it moved, one `legion_reads` row of kind `events` and the project's cursor (`legion_event_cursors`) in one transaction, whose commit wakes the project's board (`legion.StateChannel`).
A project keeps at most 16 messages waiting on its runner, the one running included (`stateMaxWaiting`).
A message that arrives while 16 wait runs beside the runner and makes no read: it owes a read, since its events may be past the snapshot of the read in flight.
This holds for a message of a store the cursor drops too, while a whole read of the project is in flight, since that read can find the store behind the setting's URL and the cursor then takes its later events; and for a boot of such a store that calls for a `store` read (above), read in flight or not, which owes that `store` read as any message of another store does.
The first such message since the read in flight began holds the read after it, even where another message held the read in flight, and goes back to the stream until a minute after the read in flight began, 1 s at the least.
Each later one joins that read: the intake acknowledges it, keeps its `seq` as the highest skipped in its store (`legion_event_cursors.skipped_state_ids` and `skipped_seqs`, 8 stores at the most), and logs `legion intake: a state message is dropped while its project's runner has the most messages waiting and a whole read is owed` at INFO, at most once an hour for each project.
A good read whose store has a skipped `seq` above its `stateSeq` still owes the gap read, whatever it was made for, and the first message past the cap holds it;
a good read whose skipped record holds another store, one that the cursor it leaves does not drop, still owes the `store` read and each reason the messages past the cap added, and the first message past the cap holds it too;
otherwise the read clears the reasons the messages past the cap added, and that message's redelivery is judged as any other message's.
Every whole read empties the skipped sequences as it begins, since it holds every event published before it, so what a read finds there as it lands was skipped while it was in flight;
a good read empties them again once it has decided, a failed read keeps them, and a write of the setting that resets the cursor empties them.
A project with no cursor yet is given one that follows no daemon both by a message past the cap and by the record of a whole read, before either computes what it writes, so the two take turns on the row and neither writes over what the other recorded.
So a project in a read that its daemon does not answer holds 17 messages of the durable's window of 256, and 15 such projects leave room for the messages of every other project.
It reads a daemon's `GET /legion/v1/state?view=observed` whole, on the same project's runner, only where the events cannot carry the state: a project with no starting point, at a take-over, at a write of its Legion setting (`dispatch_legion_settings`, on the shared listener above) or at its next message;
a boot event that does not follow the cursor, or whose `schemaVersion` is not the one the cursor holds;
a message past a gap the stream no longer holds, or a message that does not continue the parts held for it;
a message of another store, so a daemon whose store was replaced is found again;
a message the database refuses for good (a Postgres error of SQLSTATE class 22 or 23), which the intake does not try again in place and logs as `legion intake: the database refuses a state message for good, so it is finished and the project is read whole` at WARN, with the `sqlstate`, on the delivery that acknowledges it;
and a read owed since one failed.
The observed view carries only the members the intake decodes, and a daemon of an earlier build ignores the query and serves its whole state, which the intake reads the same way.
A whole read waits up to 60 s (`legion.RequestTimeout`) and reads at most 64 MiB of the answer (`legion.ResponseLimit`).
An answer over the cap is a failed read.
An answer that declares a `Content-Length` over the cap is refused with that length before any byte of it is read, and any other answer is read one byte past the cap at the most and refused once it reaches that byte (`readBounded`, `internal/dispatch/legion/client.go`).
The read's `legion_reads` row names the cap and that size in its error, the declared length or the 64 MiB and one byte where the read stopped, and its `bytes` is that size, or 2,147,483,647, the most the integer column holds, where the size is larger (`readBytes`).
A project's whole reads start at least a minute apart (`legion.ReadRetryAfter`), whatever their reason, the starting read included: the cursor keeps the start of the project's newest whole read (`legion_event_cursors.last_read_started_at`), which every whole read writes before it calls the daemon, so a read that a stop cuts short keeps its start, and which no write or delete of the setting resets; a good starting read holds back the read after it as every read does.
A message that calls for a read inside that minute makes none: the cursor records the read owed with the message's reason (`legion_event_cursors.read_reasons`).
The first message that owes the read goes back to the stream unacknowledged, with a redelivery delay of the time left in the minute, 1 s at the least (`holdAtLeast`, `delivery.HeldMessage.HandBackAfter`), and the cursor names it as the read's holder (`read_holder`), so its redelivery makes the read;
every later message that joins the owed read is acknowledged.
On the project's runner the holder's redelivery makes the read whatever store the holder is of, a store the cursor drops included, and a holder whose read is not due yet goes back to the stream again; a redelivery past the cap, beside the runner, makes none and goes back to the stream for the time left in the minute, 1 s at the least, due or not, and the cursor counts that hand-back (`judgeCrowded`, `cursor.readFor`).
The cursor stops naming a message as the holder after a good read that leaves no read owed (`cursor.afterRead`), after its tenth hand-back (below), when the first message past the cap since a read in flight began takes the hold of the read after it (above), at a write of the setting that names another URL or a delete of the setting (above), and when a process of an earlier build keeps the intake from the starting point the holder calls for (below).
A delivery that goes back to the stream logs `legion intake: a state message goes back to the stream until its project's owed whole read is due` at INFO as its last line, with the read the message calls for as `reason`, its `delivery` count, its `handBack` count and its `delay`, and logs neither the refusal of a message nor any line of a message acknowledged unapplied.
A read that delivery made before it went back logs its own line first (`legion intake: whole read`, below).
A read that fails sends the holder back until a minute after that read began, 1 s at the least, at most 10 times in all (`stateMaxHolds`).
The cursor counts these hand-backs (`legion_event_cursors.read_holds`), so a take-over, which creates the durable again and starts the message's own delivery count again, does not start the count again, and neither does a write of the setting's own URL (below).
The holder's delivery after its tenth hand-back is acknowledged, whatever its read comes to: on the project's runner it makes the read first where the read is due, as each of its deliveries does, and past the cap it makes none (above).
Where the read was not due, or the read leaves a read owed while the cursor still names that message as the holder, the cursor names no holder from then on, and the intake logs `legion intake: a state message went back to the stream the most times allowed for its project's owed whole read, so it is acknowledged and the read stays owed` at WARN, with its `handBacks` count (`cursor.readFor`).
A good read that leaves no read owed clears the holder as every such read does, and that delivery logs no such line.
A failed read that no message holds waits for the project's next message, boot, settings change or take-over, which makes it once the minute is over: a failed starting read that no message made is one, and so is a read whose message went back 10 times.
A settings change or a take-over makes no read of a project whose owed read a message holds, the starting read included: it joins that read, which the holder's redelivery makes, and queues nothing.
A write of the project's Legion setting either leaves the cursor as it is or resets it.
A write of the URL the setting names already, while a message holds the owed read, leaves it as it is, whether the cursor follows that daemon or no daemon yet: that message's read is the whole read the write calls for, and the count of its hand-backs goes on.
Every other write resets it: the cursor follows no daemon, with no read owed, no holder, no store marked and no held parts, and it keeps the start of the project's newest whole read.
So the project has no starting point until a whole read of the setting's URL is recorded, which the write's wake makes where that read is due and no read recorded first has given the project one.
A whole read of the setting's URL that is in flight as a write of that same URL lands, the holder's read among them, is recorded as any read once it lands, and stands for the read the write calls for: the write's wake runs behind it on the project's runner and makes no starting read after it (`recordWhole`, `cursor.afterRead`).
Where the project's newest whole read began less than a minute before the wake or a take-over, the starting read is not due: where no message holds it, that wake or take-over queues the project's starting point once more for the end of the minute, one deferred call each, and a message that arrives meanwhile holds the starting read as any owed read.
A delete of the setting resets the cursor as a write of another URL does and keeps its row;
its wake reads nothing, since the project has no setting, and a write after it makes its starting read a minute after the project's newest whole read began at the soonest.
`resetCursor` and `cursor.reset` (`internal/dispatch/legion/cursor.go`) hold the whole rule, and rows 6.1 to 6.5 of dispatch://INFRA-3931/artifact/read-rule-cases-md give its cases.
The durable sets no `MaxDeliver`, so the server never drops the holder, and its two-minute ack wait is past the longest delay.
While the holder waits, the durable's ack floor stays below it, so a take-over, which creates the durable again at that floor, replays every message after the holder.
A read waits 60 s at the most and the minute counts from its start, so the bound of 10 hand-backs holds the floor for about 11 minutes at the most, whether or not the daemon answers its reads and however many take-overs come meanwhile, and a take-over replays at most that long of messages, but for the one case `stateMaxHolds` (`internal/dispatch/legion/cursor.go`) names: a released holder whose record 8 newer records pushed out, which may then hold a read again.
So a project has at most one whole read in flight and at most one owed, a burst of messages that call for reads holds at most 17 messages of the durable's window for one read at the most, and a project that owes a read with none in flight holds one message of the window at the most for it, its holder.
Where a message holds the read, a project that goes quiet is at most a minute behind, and its message tries a read that fails again at most 10 times, a minute apart, before the read waits for the project's next message, boot, settings change or take-over.
While a read is owed, the intake applies a message that follows the cursor, and drops a gap, a boot that does not follow, a part that does not continue the held parts and a message of another store, since the owed read holds their events.
A whole read that fails keeps the parts held, and a good one deletes them, since its snapshot holds them.
A message whose first sequence is still past the next one after a good read it called for is no event of the daemon read, since the daemon commits each event before it publishes it.
The intake drops such a message too, and logs each drop at INFO, at most once an hour for each reason and project.
The intake takes no starting point while a Dispatch process of an earlier build is in the fleet: a `server_processes` row at `legion_state_intake` 0 that heartbeated in the last 10 minutes (`processes.EarlierLegionIntake`), since that build still reads each daemon whole every minute.
Meanwhile a message of a project with no starting point applies nothing.
Where the starting read is due, the message is finished, and where the cursor names it as the holder, the cursor names no holder from then on; where that read is not due yet, the message holds it as any owed read, and its redelivery is judged again (`Intake.applyMessage`, `Intake.startBlocked`).
The next message, settings write or take-over after that process has left takes the starting point.
No recurring timer reads a daemon.
Each whole read the intake records logs `legion intake: whole read` at INFO, with the first reason it was owed for as its `reason`, every reason it joined as its `reasons`, whether it was good as `ok`, the read's start on Dispatch's clock as `started`, the time `last_read_started_at` keeps, and, for a failed read, its `error` (`finishWhole`).
A read whose setting no longer names the daemon it read when it lands records nothing but its start, and logs `legion intake: the Legion setting changed during a whole read; it is not recorded` at INFO instead; a read that the intake's stop cuts short records only its start too, and logs neither line.
It stops with the two delivery intakes, under the same 15 s from the signal, before the shutdown closes the database pool.

