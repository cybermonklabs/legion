---
title: Issue backlink count
parent: dispatch-refs
depends_on: {dispatch-duty: build, dispatch-store: build}
paths: [packages/envoy/internal/dispatch/refs/backlink_credential_rule.txt]
---

Every relation the issue backlink count reads, and each of its partitions, carries the count's statement-level mark triggers.
So a write marks the issues it can change in its own transaction and waits for no worker (`TestTriggerInventoryFromIssueStatement`).
A restore with the triggers off, and a migration that replaces or rewrites such a relation, ends by marking every issue it can name.
Logical replication into a counted relation is not supported: its apply fires row triggers and no statement trigger.

A TRUNCATE of a counted relation marks every issue.
Any other write marks the issues its changed rows name themselves, before and after the change, and the nodes they name that are no issue.
The worker turns such a node into the issues that cite it in its own snapshot, after the write committed, so a link another transaction adds at the same moment is never missed, as a lookup in the writer's transaction could miss it (`TestEveryCountedWriteLeavesItsMark`).

The mark loop, the fill and the sweep of every definition claim an issue through its one claim row, which no mark touches, so no two passes of any process or definition count one issue at once (`TestTwoWorkersNeverCountOneIssueAtOnce`).
A count pass counts every part of its issue in one REPEATABLE READ snapshot, and stores them and deletes exactly the marks it read at one commit, so a stop before the commit leaves every mark for the next pass.
The claim is an update of the claim row, so a pass whose snapshot is older than another pass's commit is refused at the claim, and a count never replaces a count of a later snapshot (`TestAnEarlierSnapshotNeverReplacesALaterCount`).

Each count pass, the wait of the fill's alone count at its gate included, and each comparison of the sweep run in a transaction that bounds its statements at the bound the issue read's own count has (`backlinkCountStatementTimeout`), set in its begin by `store.StatementTimeoutSetting`, since a count of the largest issues can rightly run past the role's default (`store.RoleStatementTimeout`); the ranks, the distribution, the takes, the mark loop's overdue probe and every other statement outside those transactions keep that default (`TestTheCountsTransactionsRunUnderTheCountsBound`, `TestTheFillsAloneCountWaitsAtItsGateUnderTheCountsBound`).
A count or comparison that bound ends (SQLSTATE 57014 with Postgres's message of a statement timeout, not of a cancel by request) is logged once with its issue and how long it ran, and its pass goes on to the next issue (`TestOnlyAStatementTimeoutIsACut`).
A count so cut leaves its issue's marks, so the issue stays owed and the queue-age line still shows it.
Each worker, the mark loop and the fill of each process, keeps its own waits in memory: it pays one count, bounded by `backlinkCountStatementTimeout`, the first time it meets a cut issue, and then tries the issue again no sooner than a minute after its cut, the wait doubling with each cut in a row up to an hour, as the sweep's restart does.
So W workers cost at most W tries of the issue for each step of the wait, and once their waits reach an hour, at most W an hour.
A worker tries a due cut issue only after every other issue it lists, and counts at most one in each pass or round, so it reads what is owed again between two tries: the mark loop lists one owed issue more for each cut issue it holds, tries them only in a pass whose other issues do not fill its batch, goes on past one whose claim another worker holds or whose mark is young, and passes again at once while another is due once one is counted or cut; the fill puts one after the rest of its round and runs another round at once while another is due once that one is counted or cut, but waits for a release while another worker's claim holds it.
While only such issues wait, the mark loop tries no count of them before their retry: a mark's notice, the first retry or its probe wakes it, and since the probe finds the cut issue's own mark, each probe passes, which counts any issue whose mark's notice was lost and leaves the cut issue to its retry; the fill idles until that retry or a new definition's registration.
A count of the issue, or a list that holds every issue owed and not it, starts its waits anew, and a restart forgets them (`TestACountTheBoundCutsLeavesItsIssueOwedAndThePassGoesOn`, `TestAnIssueTheBoundCutWaitsForEveryOtherOwedIssue`, `TestAPassRetriesOneDueCutIssueAndReadsTheListAgain`, `TestTheMarkLoopTriesACutIssueAgainOnlyAtItsRetry`, `TestTheLoopsArmACutRetryAtItsDueTimeAndStopItOnReturn`, `TestTheFillMovesPastACountTheBoundCuts`).
A comparison so cut marks nothing, so its issue does not become owed for it: the sweep leaves the issue uncompared, as it leaves one another worker's claim holds, counts it in `cut` of its `dispatch: backlink count sweep ended` line, goes on, and compares it again the next day (`TestTheSweepGoesOnPastAComparisonTheBoundCuts`).
Any other error, a cancel, a missing function or a lost connection among them, says something about the process's state rather than one issue, so it still ends the pass (`TestAnyOtherErrorOfACountStillEndsThePass`, `TestTheFillHoldsAtMostNPassesAcrossProcesses`).

A reader's stored count is the issue's empty part plus the reader's author part plus its credential part, read in one lookup of the issue's rows by the keys the keys function answers, a part with no row counting 0.
That sum is what the count statement answers that reader (`TestEveryStoredReadAnswersQOfItsReader`, `TestTheStoredReadAnswersEachCase`).

The stored read calls G2's function and the keys function, each named by the sha256 of everything after its name as the build renders it, so a changed function is a new name and a new migration, never one replaced in place (`TestTheStoredReadsFunctionsAreTheOnesGoRenders`).
Each, and the fingerprint function, sets its own search path, so PostgreSQL plans it on its own rather than inlining it into each plan of the issue's row statement.
The name of G2's function is part of the definition, so two builds never share one stamp; the keys function is not, since it decides only what a reader reads.
A stored read that finds a function it calls gone wakes the identity loop, which then holds no definition, so the reads after it answer the live count (`TestADroppedFunctionOfTheStoredReadSendsReadsToTheLiveCount`).

A read answers only a stored count of its own build's definition.
The definition hashes the count statement, the constants it binds, the relations, columns, functions and views it reads, the visibility rendering, the triggers' text, the code that turns a reader into the credential the statement binds (`refs/backlink_credential_rule.txt`), and the name of G2's function.
So two builds of a release each answer their own counts, and a build with none stored for an issue answers the live count, or none, by the read's form.
`go test ./internal/dispatch/refs -run TestTheCredentialRuleIsTheCodeItReaches -update` rewrites the credential rule's text, and a rewrite gives the count a new definition, so the fill counts every issue again on deploy.

Two definitions at once keep their own rows: each raw mark moves from the shared inbox into every registered definition's queue in one statement, and no pass reads another definition's queue (`TestTwoDefinitionsKeepTheirOwnRowsAndMarks`).
A read answers the stored count whatever the worker's state (`TestStoredCountAnsweredWithTheWorkerStopped`).
Each live process refreshes its definition's `seen_at` once a minute whatever its worker does, so a definition is retired only once no process of it has been seen (`TestQuietDefinitionStillServes`).

The fill counts every issue its definition holds no count of, those with the most links first, since their live count costs most (`TestFillOrder`).
N bounds the fill's count passes across every process of a definition, so the database carries at most N of them whatever the number of processes; the passes that follow marks are not among them (`TestTheFillHoldsAtMostNPassesAcrossProcesses`).

Once a day, under one lease across the processes, the sweep compares every stored part of every issue with what the count statement answers now, the issues with the most links first, and marks and logs each issue a part of which differs; it stores nothing (`TestSweep`).
A sweep that stops does not serve the day, and the next try compares every issue again (`TestASweepThatFailedAtAnIssueIsTriedAgainInTheSameDayUntilItEnds`); a comparison the count's bound ends does not stop it.

The daily sweep is within the rule that a timer only checks liveness: it rescans for what no change source can name, a mark lost after its write committed, as R11 requires.
Its other three timers check liveness at constant cost: the mark loop's probe reads one index entry, the oldest mark more than a second old, the identity loop's hourly read reads only the catalog-row stamp and whether the keys function exists, for DDL run outside any migration, and each process's minute report updates `seen_at` on its definition's one row.
Each wakes a loop only when it finds work no notice announced, the report the identity loop when it finds that row gone, since with no row distribution queues the definition no mark and no count meets the moved catalog; every other wake is a change source (`TestTheMarkLoopProbeWakesItForAnOverdueMarkAlone`, `TestTheIdentityLoopRefreshesOnItsWakes`).

A count that changes an issue's parts notifies at its commit, and each process's relay sends every subscription of that issue one frame of the live socket, which is no event and moves no cursor of the event feed (`TestTheNoticeIsNoEvent`).
Only a reader who may read the issue gets a frame: the subscribe refuses any other with `NOT_FOUND`, and each later frame checks the reader's right again (`TestBacklinkCountView`).
Postgres replays no notification sent while nothing listened, so after each LISTEN has committed the relay reads the stored generation of every issue its subscriptions follow and sends a frame to each subscription whose generation moved (`TestBacklinkCountRecovery`).
A subscription joins the relay before it reads, and its first frame carries the reader's stored count, or none (`TestASubscriptionIsRegisteredBeforeItsFirstFrameReads`, `TestTheFirstFrameCarriesTheReadersCount`).
The page reads the issue again only when that count is none or differs from the number it shows.

Each process logs the age of its definition's oldest unacknowledged mark once a minute, and a queue-age alert outside this repository reads that line through a log-based metric, so its words and fields change only with that alert (`TestTheQueueLineIsTheFormTheAlertReads`).

A read at a cut (`as_of`) reads no stored count (`TestIssueReadWritesNothingInEitherForm`).
A read in the form `stored` sends no count statement: where its definition stores no count of the issue, it answers null (`TestTheNewFormMissSendsNoIssueCountStatement`).
