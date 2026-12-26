---
title: The backlink count
---
## The backlink count

Each server keeps the number of things that reference each issue, the count the issue pages show beside "Referenced by", in the background.
Every write to what that count reads leaves a mark in its own transaction, and each server counts the issues the marks name again after the write and stores the counts.
These loops run in every server, and all but the daily sweep take no lease:
two servers never count one issue at once, since each count takes that issue's own claim row.

- **The definition.**
  The stored counts belong to a count definition:
  a hash of what the server's build counts with (the count's statement, the tables, columns and functions it reads, and the code that decides which reader may see what) and of how the database reads those objects now.
  Each server registers its definition when it starts, before it serves.
  The build hashes the counted node kinds, relations and columns, views and SQL functions, the visibility predicate, the credentials its author rule binds, the code reached from `graphstore.ActingCredential`, and the names of G2's function and the keys function (below).
  A new version whose count differs, or a migration that changes something the count reads, makes a new definition, and the counts of the old one are no longer read.
  `internal/dispatch/refs/backlink_credential_rule.txt` holds the reached functions, methods, constants, variables and types, without comments.
  A change to that code makes a new definition and refill.
  Edits to comments or code the rule does not reach leave the definition unchanged.
  Registration takes the advisory lock distribution takes, refreshes `seen_at` and `catalog_rows` for an existing definition, and logs `dispatch: backlink count definition registered`.
  A failed registration is logged and tried again by the definition loop, after a second, then twice as long each time up to a minute.

- **The definition loop.**
  Each server reads the objects its count reads, in one statement, when it starts, whenever a server joins or leaves the registry (a release's servers join once its migrations have committed, whichever server ran them), whenever a count of its mark loop or fill is refused because those objects changed, and whenever its report (below) finds no row of its definition to move `seen_at` on; it registers its definition again when a migration changed them or its row is gone.
  Once an hour it also reads the catalog-row stamp (G2) alone, which deparses nothing, and whether the keys function (below) exists, and reads the objects again only if either moved: a change made outside any migration fires no trigger and adds no server.
  If a function the count calls is no longer the one the server's own migrations made, the server cannot tell what that function reads now:
  it counts nothing and reads no stored count, and logs `dispatch: backlink count definition unverifiable` once, naming the function, until the server that made the change replaces it in the roll.
  Each read takes the full fingerprint, G2, and the md5 of each listed function's and view's installed definition together.
  G2 hashes database-local oids and `xmin` values for the counted columns, view rewrite rules, listed functions, the public `issue_backlink_mark_*` triggers and their functions, and the fingerprint function;
  it omits `pg_class.xmin`, which also changes for unrelated work, but reads `pg_class.relnamespace` to scope the triggers.
  Registration reads G2 and the fingerprint in one statement, so a catalog change cannot pair a new stamp with an old fingerprint.
  If only G2 moves, the next read refreshes the stamp without refilling, waking a worker, or changing stored parts or generations; an unchanged stamp writes nothing.
  The refresh before serving also repairs a stale persisted stamp after a restore without recounting.
  A stored read takes the reader's parts in one lookup of the issue's stored rows, the parts whose keys the keys function answers, and checks the stamps only where the issue's empty part is stored: first G2, and the full fingerprint only when G2 differs, without writing or reading worker state.
  A change to both makes stored reads miss immediately, before the next read:
  the `stored_or_live` form, which the issue page (`IssuePage`) sends, answers the live count, and the `stored` form, which the outline page (`IssueOutlinePage`) sends, answers null.
  Recreating a counted function with the same text moves only G2, so the fingerprint still admits its stored counts until a read refreshes the stamp.
  An unrelated table or unread column changes neither value and leaves counts available.
  A name outside the stamped rows is checked by the full fingerprint on the next read, and by each count's own check, not by G2 before it.
  An unverifiable function or view logs its `process` and `object` once for each change observed until every md5 matches again;
  during a roll, the build whose migrations made that definition fills, and the older build counts nothing until replaced.

- **The stored read's functions.**
  Besides the fingerprint function, the stored read calls two SQL functions:
  G2's function, `issue_backlink_count_catalog_rows_<12 hex>`, which registration, the refresh and the hourly read call too, and the keys function, `issue_backlink_count_keys_<12 hex>`.
  The keys function answers the empty part's key, the reader's author key and its whole-credential key, plus its person-scoped author key only when the credential holds person scope.
  All three set `search_path = pg_catalog, public` for their call, so PostgreSQL plans each on its own, rather than inlining it into each plan of the issue's row statement and analysing its body there.
  The keys function is `immutable`, since every value it builds a key from is text, so a custom plan folds its call to a constant array; it is not strict, so a reader whose credential binds null still reads the empty part.
  Each of the two is named by its whole function: the name ends in the first 12 hex digits of the sha256 of everything after the name as the build renders it, its arguments, result, language, volatility, strictness, `SET` clause and body.
  So a change to either is a new function in a new migration, never one replaced in place, and the old one stays for a build that still calls it; a release drops it only once no build still serving names it, two releases later at the earliest.
  Both function names are part of the definition, so builds with different key or catalog-stamp functions never share stored rows.
  Neither function is stamped by G2, hashed by the fingerprint or held to an md5: a build calls only the names its own renderings give, and a test holds each migrated function to what the build renders.
  So a function replaced by hand under its name is not seen at run time.
  A function dropped is:
  a stored read that fails because a function it calls is gone wakes the definition loop at once, which finds it gone and holds no definition, as for an unverifiable function, so a server misses only the reads it sends before that refresh, and the next issue read answers the live count and the next `backlink_count` subscription null.
  The next hourly read sees a function made again, by the moved G2 stamp or the keys function there once more, and the server registers its definition then.

- **The stored parts.**
  Let Q(a) be the base statement's count for credential a.
  The empty part stores Q(NULL), the count for a reader who proves no author.
  An `author:` part stores Q bound as that author alone without person scope, minus Q(NULL).
  A `credential:` part stores Q bound as that whole credential without author or person scope, minus Q(NULL).
  A `scoped-author:` part stores Q bound as that author alone with person scope, minus Q bound as that author alone without person scope.
  The worker discovers authors and credentials from linked author-private nodes, mapping addressed kinds to stored kinds through the shared visibility registry.
  Ordinary author-private nodes contribute author parts; interactions that compare whole credentials contribute credential parts.
  A `going_runs` interaction instead requires the proved author and person scope together, so it contributes a scoped-author part.
  The stored read sums the empty part, the reader's own author and credential parts, and its scoped-author part only when the reader holds person scope.
  Missing private parts contribute zero.
  All parts are counted and stored in the same snapshot; the live visibility predicate is unchanged.

- **The mark loop.**
  It counts the issues the marks name, woken by each write's commit, by a server leaving the registry (a claim its connection held is let go), and after a failed pass by a retry a second later, then twice as long each time up to a minute.
  Marks notify `dispatch_issue_backlink_marks` at commit.
  A failed raw-mark take or expansion, including a serialization refusal, fails the pass and uses that retry; it is not treated as an empty queue.
  Registration of a definition the process did not hold wakes the mark loop and fill immediately.
  After a pass skips an issue whose claim another worker holds, it also wakes at the next count notice on `dispatch_issue_backlink_counts`, the next release notice on `dispatch_issue_backlink_claims`, or the end of a round of its own fill that counted an issue;
  if still claimed, it waits for another such commit.
  A count that stored nothing new, and a sweep's comparison that marked nothing, send the release notice once their transaction has ended, and only where a mark of that issue waits, so a day's sweep of every issue wakes no loop for nothing.
  Every 5 seconds the loop reads the oldest mark its definition owes that is more than a second old, one entry of an index, and passes only when it finds one:
  that catches a claim a rolled-back transaction let go, which no notice follows.
  While a long count holds an issue's claim past that second with a mark of the issue waiting, each such read finds it, and the loop passes once every 5 seconds until the count commits.
  It counts an issue only once the oldest mark it owes the issue is 250 ms old, so the writer's page reads the issue again before the count runs and a burst of writes to one issue is counted once;
  after a pass leaves such issues, it wakes when the first of them reaches that age, so each is counted at its own 250 ms.

- **The count transaction.**
  The count takes the issue's `issue_backlink_count_claims` row with `for update skip locked`, checks the full fingerprint in its own transaction, and acknowledges the marks it read at the count's commit.
  Changed parts, including a first stored count, take the next generation, notify `dispatch_issue_backlink_counts`, and log `dispatch: backlink count stored` with `process`, `definition`, `issue`, `generation`, `oldest_mark_at`, `claimed_at`, and `committed_at`.
  Unchanged parts keep their generation and `counted_at`, send no count notice, and log `dispatch: backlink count unchanged` with the same fields.
  Every statement of a count's transaction runs under a statement timeout of 170 s, the one the issue read's own count has, rather than the server role's default of 30 s, which the loop's other statements keep, its 5-second read of the oldest mark among them.
  A count that timeout ends logs, at WARN, `dispatch: backlink count cut by its statement bound` with `process`, `definition`, `issue`, `duration` (how long the count ran) and `bound`; the issue keeps its marks, so the queue line below still counts them, and the pass goes on to the next issue.
  The loop keeps its own waits, apart from its server's fill and other servers: it pays one count, of at most 170 s, the first time it meets a cut issue, then tries it again no sooner than one minute after the cut, doubling the wait with each cut in a row up to one hour, as the sweep's retry does.
  So W such loops and fills cost at most W tries of the issue for each step of the wait, and at most W an hour once their waits reach an hour.
  It lists one owed issue more for each issue so cut and, only in a pass whose others do not fill its batch of 500, tries them after those until one is counted or cut again, passing one another worker holds; it passes again at once while another is due.
  While only such issues are owed, the loop waits for the next mark's notice or the first retry, and its 5-second read still runs: it finds the cut issue's own mark, so the loop passes every 5 seconds, counts any issue whose mark's notice was lost, and leaves the cut issue to its retry.
  A count of the issue, or a pass that finds it no longer owed, starts its waits anew; a restart forgets them, and the issue leads by its oldest mark again.
  Any other failed count but a refused one (below) ends the pass, which is retried as above.

- **A refused count.**
  A count of the mark loop or the fill refused by a serialization failure, a deadlock or a unique violation (SQLSTATE 40001, 40P01 or 23505), as one whose snapshot is older than another count's commit is refused at its claim, stores nothing and keeps the issue's marks.
  Its pass or round goes on to the next issue.
  The sweep also goes on, but retains the refused comparison for an in-period retry.
  Any other failure of a count or a comparison, but a cut at the 170 s bound, ends its pass, round or sweep.

- **The fill.**
  After a deploy whose definition has no stored counts, the first deploy of this count among them, each server counts every issue that has none, the issues with the most links first, beside the mark loop.
  Until the fill reaches an issue, there is no stored count of it to read.
  `issue_backlink_count_definitions` records when the fill started and ended.
  The first round records `fill_started_at`; a round whose REPEATABLE READ snapshot finds no missing count records `fill_ended_at`.
  A new issue made during the fill is counted by a later round or the mark loop before the fill ends, and an issue whose claim is held is left for a later round.
  Each count of the fill runs with `max_parallel_workers_per_gather = 0`, so the fill takes no parallel worker, and less CPU, from the reads it runs beside.
  The fill counts up to N issues at once across every server of a definition, each count holding one of the definition's N slots (transaction advisory locks), except at the start of its order:
  the issues of at least 20,000 links, up to the last that keeps the running sum of links within 228,000, are counted one at a time, so no other count of the fill runs on any server beside one of them.
  Such a count first reserves the fill, one reservation at a time;
  while it waits no new count takes a slot, so it starts as soon as the counts running when it reserved have ended, and it then holds all N slots.
  That stretch is computed over every issue, stored or not, so a server that starts mid-fill finds the same one.
  The mark loop and the sweep take no slot.
  A round that counts nothing, its issues held by other counts or by the test hold, waits for the next count or release notice, a server leaving the registry (a claim its connection held is let go with no notice), or the hold's release; after the fill ends, the process runs no round until the registration of a definition it did not hold wakes it.
  Each count of the fill, and the wait of a count it makes one at a time for the counts running beside it, run under the mark loop's 170 s timeout; a count or a wait that timeout ends is logged as the mark loop logs it, and the round goes on to the next issue.
  The server's fill keeps its own waits and tries that issue again as the mark loop does, one minute after the cut at the soonest, the wait doubling with each cut in a row up to one hour, in a round that lists it after every other issue; a round tries one such issue and, while another is due, the next round starts at once if that one was counted or cut, or at a release if another worker held it.
  A round that counted nothing and left such an issue also waits for its retry, and one that skipped no other issue waits for nothing else but a new definition's registration.
  A zero-progress round that skipped claims also probes up to 256 remembered missing keys every 5 seconds, rotating through that list.
  The probe uses the issue, stored-count and claim primary keys, never ranks links, and skips locked claims without waiting.
  A free or missing claim, a count stored elsewhere, or a removed issue starts another round.
  This check recovers after a clean or rolled-back claim release, even with no issue mark, notice or membership change.
  A probe whose keys remain held starts no round; after fill completion no probe runs.

- **The report.**
  Once a minute each server reports how long the oldest mark of its definition has waited for its count, whether or not a mark waits:
  as the gauge `envoy_dispatch_backlink_mark_oldest_seconds` ([Metrics](/legion/dispatch/running-dispatch/#metrics)), as a row of `issue_backlink_count_reports`, and as one INFO line of this form, which a queue-age alert reads:
  `msg="dispatch: backlink count queue" definition=<id> oldest_mark_age_ms=<n> issue_marks=<n> marks_untaken=<n>`.
  `definition` is the definition's 64 lower-case hex digits and `oldest_mark_age_ms` the age in whole milliseconds, 0 when no mark waits.
  `marks_untaken` counts the marks of writes the server has not yet read, and `issue_marks` the marks it made of them, one for each issue a write touched, that wait for that issue's count.
  Two servers write two lines a minute.
  As it starts, each server logs once `dispatch: backlink count reporter started` with its `process` and its `definition`, which names the server of each row.
  A row holds the server's `process`, the time of the report, the age twice, as the server computes it (`worker_age_ms`) and as a fixed SQL query of the marks reads it in the same snapshot (`query_age_ms`), which agree within a millisecond, and the two counts.
  A report deletes its definition's rows that are more than two hours old.
  It also moves the definition's `seen_at` to now, so Distribution, below, never removes a definition while a server of it runs, even with its worker stopped or with nothing to count.
  The report's REPEATABLE READ snapshot takes its time T from `select clock_timestamp()` before reading the ages, so no mark it sees is younger than T.
  A serialization failure or deadlock is retried immediately in a new transaction, up to five tries;
  exhausted tries write no row or queue line and log each error.
  Deleting old report rows and refreshing `seen_at` happen afterward in a READ COMMITTED transaction.

- **Distribution.**
  Each pass of the mark loop first moves each new mark into a queue of every registered definition, and each definition's server then takes only its own queue, so a definition no server runs costs the others nothing.
  A definition that no server has reported for seven days, such as an older version's after a roll, is removed with its counts and its queue.
  A server of that version that starts again within those days counts the marks its queue kept; one that starts later registers it again and fills it.
  Distribution moves at most 500 committed raw marks per transaction under registration's advisory lock:
  one statement deletes them from `issue_backlink_marks` and inserts each into every registered definition's `issue_backlink_mark_queue`.
  No mark id is compared with another, so an earlier id committed after a later mark was taken is still distributed on the next pass.
  A definition registered after distribution needs none of the moved marks, because its fill counts after them.
  Each definition reads only its own queue and `issue_backlink_issue_marks`;
  the migration's queue-reading functions force index reads led by `definition_id` for their calls alone, under custom or generic plans, without changing the count's connection settings.

- **The sweep.**
  Once each day (UTC) for each definition, under one exclusion lease shared across every server and definition, with the first attempt at server start.
  Only a completed sweep serves that definition's day; another definition's completion never serves it.
  After a failed sweep, a missing definition, a held lease, or a failure to acquire the lease or read its record, the server retries after one minute and doubles the wait up to one hour, capped at the UTC day's end.
  After an attempt finds the day served, its next attempt is scheduled 24 hours after that attempt began.
  The sweep starts only once its definition's fill has ended:
  an attempt before that records no start, ranks nothing, leaves the day unserved and logs `dispatch: backlink count sweep held: the fill has not ended`, and the fill's end starts the day's sweep at once, without waiting for the retry.
  The sweep finds a mark that was lost after its write committed.
  It compares every stored count of every issue, the issues with the most links first, with the count made now under that issue's claim, every author, whole-credential and scoped-author part included, and marks each issue a part of which differs, so the mark loop counts it again; it stores nothing itself.
  Each part that differs is logged, at WARN, as `msg="dispatch: backlink count differs" definition=<id> issue=<key> part=<part> stored=<n> counted=<n>`, `none` for a part that is not there.
  It leaves an issue the server already owes a count.
  `issue_backlink_count_definitions` records when the last sweep started and ended, and when the first one that ended started and ended;
  each sweep logs `dispatch: backlink count sweep started` and `dispatch: backlink count sweep ended`, the second with its `length`.
  The sweep holds one lease-pool connection under `backlink-count-sweep` during each attempt and releases it before any retry wait.
  It records completion in `duty_passes` under a separate key, `backlink-count-sweep/<definition>`, with the daily period.
  Its ranking of the issues and each comparison run with `max_parallel_workers_per_gather = 0`, as the fill's counts do, so the sweep takes no parallel worker, and less CPU, from the reads it runs beside.
  After the issues, it compares keys with stored parts that no longer name an issue.
  Each comparison runs under the mark loop's 170 s timeout.
  A held claim, test hold, serialization refusal or cut leaves that key unfinished; the sweep goes on to other keys but records no end while any remain.
  Its running loop retries only unfinished keys in the same day and keeps cumulative comparison, part, difference and cut totals.
  An issue already owed a count needs no comparison because the mark loop will count it.
  An already-running attempt may finish after midnight under the same comparison bounds and serve its starting day if every required comparison completes.
  The loop changes periods between attempts, not by cancelling an active attempt at midnight.
  At its first scheduling decision after the UTC day boundary, remaining keys are logged at WARN as `dispatch: backlink count sweep incomplete`, with `definition`, `unfinished` and `period_end`.
  That period stays unserved, and the new period starts a full ranked sweep.
  Progress is local to the loop: a process restart can restart an incomplete sweep, but cannot mistake it for a completed one.
  Its record fields are `last_sweep_started_at` and `last_sweep_ended_at`, and `first_sweep_started_at` and `first_sweep_ended_at` for the first completed sweep.

So while two versions with two definitions serve one database, each keeps its own counts and marks, and neither deletes a mark the other still needs.
A rollback to a version without this count leaves the marks in place; the next version with it counts them.

A write that fires no trigger leaves no mark, so the counts it changed are not counted again:

- **A restore.**
  `pg_restore` and a plain dump's SQL load every table's rows before they make its triggers.
  The restores this repository runs end by marking every issue, and fail when that mark fails:
  the operator-run restore task of `envoy-infra:aws:Dispatch`, the move of `packages/envoy/scripts/dev-postgres.sh` to a new container (the commands it prints mark each restored database), and the load test's restores of its seed (`stack.sh replay-get` and `cluster.sh replay-prepare` under `packages/envoy/loadtest`).
  A dump made before the backlink count existed holds no stored count and no such function, and is restored as before, its counts filled once a server migrates it.
  After any other restore, Cloud SQL's restore of a backup and its point-in-time recovery among them, run `envoy-dispatch mark-backlink-counts` on the restored database.
  Supply `DATABASE_URL` through the command's environment, not a command-line argument.

- **A bulk load with the triggers off**, under `session_replication_role = replica` or with
  `alter table … disable trigger`: end it by running
  `envoy-dispatch mark-backlink-counts` with `DATABASE_URL` supplied through its environment.
  `packages/envoy/scripts/corpus-copy.sh`, the copy run's restore of the evaluation export, loads
  its rows so, and ends its load with the same mark.

- **A migration that replaces or rewrites a table the count reads**, rather than writing its rows:
  such a migration marks every issue twice in its own transaction, before its first change and as
  its last statement, and a test of the build fails on one that does not.

Each mark names every issue and every key with a stored count, so every server counts every issue again, and an issue the write removed loses its stored count.
Logical replication into the tables the count reads is not supported: its apply fires no statement trigger, so it leaves no mark.

The issue read supports `?referenced_by_count=stored` (the stored count, or null without sending a count statement) and `?referenced_by_count=stored_or_live` (the stored count, or the live count if none is stored).
A read with no form answers the stored count too, or the live count where none is stored; `?referenced_by_count=none` reads no count and answers null.
At a cut the answer leaves the count out in every form.
The access-log field `count_source` on a successful issue read names `stored`, `live`, or `none`; it applies to both API versions.
On `/api/v2`, `include=referenced_by_count` answers what the read with no form answers, and omitting it reads no count.

The page subscribes to `{kind: "backlink_count", issue}` on its existing `/ws/live` socket, with no resume or other view fields.
An invalid view is `INVALID_FRAME`; a missing issue and one the caller cannot read are both `NOT_FOUND`.
The relay registers first, then sends `{type: "backlink_count", sub, issue, count}` with the caller's stored count, using the full caller credential and the applicable parts above, or null if none is stored or no definition is held.
After reading that count, it checks access again and queues the first frame with that access epoch.
The socket discards a queued first frame whose epoch expired; the relay checks access again and retries the same initial stored count or null only if the caller remains authorized.
Revoked access answers `NOT_FOUND` instead.
The page reads the issue again only if that first count is null or differs from the number shown.
Each later `{type: "backlink_count", sub, issue}` has no count and makes the page read the issue again.
It follows a changed count stored by any build, after a fresh check of the caller's access; unchanged counts send no notice, and neither frame appends an event or changes the issue's history.
A count stored between registration and the first reads appears in the first count; one stored after the generations were read also sends a later frame.
After every `LISTEN`, the relay reads subscribed issues' stored generations to recover changes committed while disconnected, retrying failed reads with backoff.
The first frame logs `dispatch: backlink count subscribed` with `process`, `issue`, `count` (`none` for null), and `generation` (0 for none); later notices log `dispatch: backlink count notice` with `process`, `issue`, `sockets`, and `at`.
Its Postgres listener, held only while subscribed, has `application_name=dispatch-backlink-relay <process>`.

`DISPATCH_TEST_BACKLINK_WORKER=0` disables the mark loop, fill, and sweep in a test process, but not definition registration or reporting.
`DISPATCH_TEST_BACKLINK_HOLD_ISSUES` names issues those loops leave uncounted, keeping their marks, until `DELETE /api/v1/_test/backlink-hold`.
A deployment sets neither test setting.

## Across two builds

The issue read's count forms are an exception to reader-first query values ([Running more than one process](/legion/dispatch/server/processes/)): the release that first reads `referenced_by_count=stored` and `referenced_by_count=stored_or_live` (`GET /api/v1/issues/{key}`) also ships the two issue pages that send them, the issue page (`IssuePage`) `stored_or_live` and the outline page (`IssueOutlinePage`) `stored`.
A process of a build before it refuses both values with `400 INVALID_QUERY`, and a page can reach one while the release rolls out and after a rollback to such a build.
So the page reads the issue once more in a form that build reads, the issue page with the form left out and the outline page with `none`, and draws what that read answers (`getIssue` in `web/src/api/client.ts`).
The pages keep that second read for as long as a rollback to a build before the stored forms is possible.

The `backlink_count` view is an exception to the reconnect on `INVALID_FRAME`:
the page keeps the socket and the view, and marks the view as not held on that socket, so it sends no unsubscribe for it there (`onError` in `createLiveSocket`).
The page's next socket sends the view again with every other subscription.
