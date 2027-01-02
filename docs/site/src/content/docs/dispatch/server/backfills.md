---
title: Backfills
---
### Filling the keys of stored rows

A row of Dispatch belongs to a project or to an owner, which its key columns name.
A migration adds those columns empty, with a trigger that sets them on each later insert, and one background job of the server fills the rows stored before it (`store.FillKeysInBackground`).
The job starts after boot and holds the lease `key-fill`, so one process fills at a time.
On a database that already held rows when the job's control row was made, the job starts paused, and an operator starts it with one statement; on a new database it runs at once.
The release that brings the table `agreements` has two limits for the operator.
Start or continue no key fill until you will not return to a release before it; it is not enough that every server runs it.
If your key fill has begun, let the servers of the release before end its steps `artifact_versions`, `artifacts`, `asks`, `answer_agreements` and `decision_keeps`, and then upgrade: `envoy-dispatch migrate` refuses while one of these five has not ended, and those servers can go on with their fill.
Other steps may still be open.
It keeps to a share of the time and a write-ahead log rate, which `duty` and `wal_bytes_per_second` of the same row (`key_fill_control`) set.
An operator changes them with one SQL statement, `update key_fill_control set duty = 0.125, wal_bytes_per_second = 1048576;`, and the job keeps to the new pace from its next batch, with no restart.
Where `watched_until` of that row holds a time, a program watches the fill and moves the time on.
Once the time has passed, the job stops on purpose, and it goes on by itself after that program is repaired or restarted.
Empty, the default, asks for no watch.
Before each commit the job checks that the batch changed nothing but keys; the counts that the server's triggers add to `embeddings_write_counts` for each write of `embeddings` are no fault.
A batch that would change anything else is rolled back, and the job pauses itself with the reason in `stopped_because` of that row, until somebody has repaired the cause and cleared the stop with `envoy-dispatch key-fill clear-stop`.
A step whose statement fails at every try stops the job in the same way.
[Running the key fill](#running-the-key-fill), below, has the operator's steps, and says what happens while the meaning vector fill runs too.
It starts each table with batches of 64 blocks.
A batch has half the connection's current PostgreSQL `deadlock_timeout`, 500 ms by default, to take its progress-row lock, fill its rows and commit.
The server's `transaction_timeout` bounds that whole span, including time between statements and the commit, rather than giving each statement a new budget.
Before it prepares a statement that fills rows, and again before it runs the statement, the batch sets `statement_timeout` to nine tenths of the time that its transaction has left, so an overrun cancels the statement and keeps the connection.
With less than 10 ms left it sets nothing, because a limit that rounds to 0 would be none.
The fill retries from its committed progress at half the batch size, after a one-second pause.
The first run of a fill statement on a connection takes longer than the later ones, because the server reads its catalog, plans the statement and compiles the triggers.
The kept connection holds all that for the next try, so the fill also ends on a server where the first run alone takes longer than the limit.
Only an overrun between two statements reaches `transaction_timeout`, which closes the connection.
The batch also waits for a lock for a quarter of `deadlock_timeout` at most, so a row that another transaction holds is told from one that does not fit.
When one block does not fit, the fill takes it in row-offset parts, narrowing those parts down to one row if needed.
Each part commits its filled rows and its `stale` and `filled` counts together, while `next_block` stays at the unfinished block.
After a completed block, the step grows toward 64 blocks only when the transaction used less than a third of its time limit, because a batch that took almost half of it would double into a cancellation again and again.
When one row does not fit in eight tries, the job logs an error that names the row by its primary key and says how long the last try ran, and goes on with each table that takes no keys from that row's table, directly or through another one.
One row of `search_items` gets more time, because a new key on a long text rebuilds the word indexes of the whole text: after its first try ran out of time, each later try has 5 seconds, with the same short wait for a lock, and the next row has the usual limit again.
No other table has a longer limit, because a fill that asks for one more lock after such a long time could have a save that waits for the row cancelled as a deadlock, and the fill of `search_items` writes no other table than its progress.
A write that waits for the row gets it in the pause after the try that it met.
A row that another transaction holds is no such row: the job tries it again each second, for about a minute, before it does the same.
The log line lists the tables left out, and the leased job tries them again later.
Until the row is filled, `waits_for` in `key_fill_control` names it too, in a line such as `a row of comments, (12,3) {"id": "…"}, could not finish within half the server's deadlock_timeout; until it is filled, the fill leaves out comments and every table that takes keys from it`.
The log line and `waits_for` leave out each column of a primary key that the role `dispatch_reader` may not read, such as `idempotency_key` in `request_keys`.
That column has one line for each thing that the fill waits for, and `a migration` is another one.
To see what holds the fill, run `select paused, stopped_because, waits_for from key_fill_control;`.
`graph_tuples`, the largest table, comes last, so an operator can pause the job once every other table is done and fill this one at another time.
Before each batch of that table the job waits until no mark in `session_tuple_marks` is left, which a worker of its own works off, and it logs each minute how many there are.
A walk that found a row to fill is followed by another, and the table is done after a walk that found none.
Where a row takes keys from another row of its table, as a reply does in a direct thread, the fill carries the keys on to the rows that it has already passed, in transactions of their own, so a long thread needs no walk for each reply.
What a crash leaves out there, the next walk finds, because it compares each such row with its source.
Chains of events that name events are short, so the fill carries no keys on there and leaves them to its next walk.

Three steps fill `agent_sessions` before any other table, since other rows take their project from a session.
The first walks `events` and stores a row for each agent session that wrote an entry before it had one, also after the table existed.
The second, `agent_sessions_projects`, gives such a session the project of its earliest entry that notes one which still exists.
It reads the entries of one session in pages, each in a transaction of its own, so a session with very many entries that note no project does not stop it.
Its `filled` counts the sessions that it looked at, and a session whose entries note no project stays without one.
At its end it logs `dispatch: the key fill leaves sessions without a project`: `sessions` counts them, and `wrote_in_the_last_30_days` counts the ones among them that wrote in that time.
The third, `agent_sessions_keys`, fills the keys of the rows themselves.

`key_fills` holds a row for each table, and for each further step over a table a row under the step's name: `next_block`, where the next batch starts; `stale`, the rows filled in this walk; `filled`, the rows filled so far; `unsourced`, the rows whose source is not there or not known; `started_at`, when the step first began; and `done_at`, when it was done.
A server that runs the job stores a row for every step that it knows when it starts, also while the job is paused, so the rows without a `done_at` are what is left to do.
Such a row is no beginning: a step has begun once its row has a `started_at`.
The migration that makes a table can also store a row whose `started_at` and `done_at` are the same time, because a new table has no row to fill, and that is no beginning either.
A further step also sets the `started_at` of its table's row, because the triggers of the table ask for that one.
A server of an earlier release leaves the row of a step that it does not know as it is, and does not call the fill done while that row has no `done_at`; a server of the later release fills the step.
A row can name a row that was deleted or is not saved yet, and the fill then marks it.
While row security is off, everybody reads a marked row as before.
Under the row policies, once a project is private, only a person who sees every project reads it if it is a link, and nobody reads it if it holds words.
If the missing row comes later, its insert takes the mark away and gives the row its keys, where the class list says that a row can be stored before that source (`Late`).
Every other marked row keeps the mark until its next write, as a row that names an issue does.
A row whose source is there but has no key yet never gets a mark.
An entry that names no project, of an agent session that has no row yet, stays without keys until the fill of its table starts, and the fill then gives it the project of its session.
If its session still has no row after that start, a new entry belongs to its session alone.
A message to an agent waits in the same way for the agent's row, because it takes the agent's project where it names none, and the message's events wait for the message.
A vector in `embeddings` of the kind `document` or `comment`, which Dispatch no longer writes, gets a mark too, although its item is there: no rule places such a vector, and it holds words.
A search of an agent waits too: until the fill of `search_records` has started, its record has no `maker_key` while no session row names the agent's project.
After that start, the record of a search by an agent session that has no row gets the project `*`, so that once something is hidden only a person who sees every project reads it, and that session.
A row that names a source which nothing knows yet gets no mark and stays without keys, and the fill ends all the same.
In the tables of the command bar such a row is closed instead, because nobody can say what an answer about an issue that an unnamed agent held was made from, or what a run stored before runs noted their sources.
`unsourced` counts the marked rows, those records and the rows without keys, but outside the tables of the command bar not the rows that took the mark over from their source.
It counts the whole table once `done_at` is set, and until then the blocks that this walk has passed; it is empty for a table whose fill counts none.
Where two tables take keys from each other, it stays empty for the one that is filled first until the other one is done.
Where it is not 0 at the end, the job also logs it, as `rows` in `dispatch: the key fill leaves rows without their source`.
The number stops nothing.
Before the first block of a table, the job commits `started_at` and waits until each transaction of this database that had begun to write by then has ended.
It then waits a second time in the same way, because a row that was written during the first wait can have read its source before the source's first keys were committed.
The server's other databases hold no row of its tables, so their transactions do not count, whether open or prepared.
It holds no lock while it waits, and it waits again after a restart, so a long transaction delays the fill and the fill delays no request.
A process that stops loses at most one uncommitted batch, and the next one repeats any unfinished block from its beginning.
To see what is left, run this as the tables' owner:

```sql
select table_name, next_block, filled, unsourced, done_at from key_fills order by table_name;
```

The job logs `dispatch: key fill` with the table, the step's name in `key_fills`, its rows and its block once a minute, and when a table is done.

#### Running the key fill

An empty `watched_until`, the default, is for a small installation where no program is meant to watch the fill, which `update key_fill_control set watched_until = null;` says.
Nothing measures the load of the fill there, and apart from the fill's own checks only a person who sets `paused = true` stops it.
A full member who sees every project reads and writes a row without keys as before, so a paused fill hides nothing while every project is public.
A step that writes the same number of rows in three passes over its table one after another does not stop the fill, but the log names it (`it may never end`): a person has to look at it.

`duty` is the share of its own time that the job spends in batches, from 0.001 to 1 (default `0.25`): the job sleeps at least the batch's duration times (1/duty − 1), and never less than a third of the batch's duration, so a `duty` above 0.75 has no further effect.
`wal_bytes_per_second` is the write-ahead log (WAL) rate that the job paces to, above 0 (default `2097152`, 2 MiB).
WAL is measured for the whole cluster, including other writers.
The meaning vector fill has a duty and a rate of its own, and neither fill knows of the other.
So with both running at their defaults, they can spend up to half of the time in batches and average up to 4 MiB of WAL a second between them.
Where their batches overlap, each also counts the other's WAL and sleeps longer, so both take longer to finish.
Run one at a time where the database has little room.
A batch gives way to the migrations.
The migration runner gets its lock only while the job sleeps between two batches, which is why the job always sleeps for that third.
During the fill the migration runner's log can therefore say that another runner holds the migration lock, and its migration begins a few seconds later.

Start the fill on an existing database only once every server that runs records each session's use, with no older server left, and the triggers of the graph's tables are installed.
A server that records each use registers that in `server_process_session_recording`, so all of them do once this finds no row: `select instance, commit from server_processes p where not exists (select from server_process_session_recording r where r.instance = p.instance and r.session_recording = 1);`.
The record of a session's use comes with the release that brings the fill, and the graph's triggers in a later one.
A session that writes after the fill has read its entries, and before its use is recorded, would stay without a row, and `graph_tuples`, the last table, would stay without its keys.

Do not start the fill between the release that [copies the priorities and the work records into the graph](#the-copy-of-the-priorities-and-the-work-records-into-the-graph) and the moment when `proved_at` of `graph_stores` in `table_copies` holds a time.
The copied rows come with empty key columns.
If the fill ran first, run its steps for `graph_nodes` and `graph_tuples` again afterwards.

Begin a rollback with pausing the fill (`update key_fill_control set paused = true;`), before any older server starts.
A server of the release before this one records no session's use, and one of a later release that has the fill too would go on with it by its own rules.

To run the fill, as the tables' owner:

1. Read `select paused from key_fill_control;` and `select count(started_at) from key_fills where done_at is distinct from started_at;`: the fill has not begun while they say true and 0.
   The query leaves out each step that is recorded as started and ended at one moment, because the fill did not run it.
   The migration of `check_ins` records its own, and the worker records `embedding_issue_sources` and `search_coverage_issues` when it drops their tables with the older search upkeep.

2. If the meaning vector fill is running, pause it with `update meaning_vectors_fill set paused = true;`, which also holds back each partition's first index build.

3. Start the key fill at the pace that the row holds with `update key_fill_control set paused = false;`, or give the pace in the same statement:
   `update key_fill_control set duty = 0.25, wal_bytes_per_second = 2097152, paused = false;`.
   The first batch can start up to five and a half minutes later, when the job next reads the row.

4. Watch the `dispatch: key fill` log, replication lag and free storage, and read `select table_name, next_block, filled, unsourced, done_at from key_fills order by table_name;`.
   To change the pace, for example to half the default, run `update key_fill_control set duty = 0.125, wal_bytes_per_second = 1048576;`.
   It holds from the next batch; a sleep that has begun keeps its length.
   To pause the fill, run `update key_fill_control set paused = true;`.
   Set `paused = false` to go on from the last committed batch.
   If the log says that the watch has ended, repair or restart the program that watches the fill, as above: the fill then goes on by itself.
   If `select stopped_because from key_fill_control;` gives a text, the fill has stopped itself: repair the cause and clear the stop, as above.

5. Once every table has its `done_at`, set `paused = false` on `meaning_vectors_fill` if step 2 paused it.

#### Counting the wrong keys

`envoy-dispatch key-fill count` counts the rows whose keys are wrong or not complete, table by table, and writes nothing.
Run it once every step of the fill has ended, as the tables' owner and with the program of the build that every server runs, on the primary or on a read replica.
On the primary, `--duty 0.25` lets it read for a quarter of the time.
Any login but the owner gets a refusal and no smaller count.

To see a wrong row days before the fill ends, name tables behind the options, as in `envoy-dispatch key-fill count --duty 0.25 comments issue_links`.
That counts only these, also while the fill goes on with others or is paused, and its exit codes speak of these alone.
It counts a table once the fill has ended the steps of this table and of every table that its keys come from, and otherwise names the steps that are left and ends with 4.
Most tables are ready as soon as their own step has ended: in January 2027 that was 152 of 159, and three more, `artifacts`, `going_requests` and `going_request_posts`, a few steps later.
Only `events` and the tables whose keys come from there (`outbox_role_copy_expiries`, `project_access_changes` and `word_questions`) wait for the last step but one.
A table whose keys no release judges yet, such as `graph_tuples`, cannot be named.
Count all tables once the fill has ended, whatever you have counted before.

Six numbers of each table have to be 0:

- The rows that the fill leaves without complete keys.

- The rows into which the fill would write other keys.

- The rows that their writer does not explain.
  They stand in another project than that of whoever placed them (the writer's credential, the recipient or an agent), or belong to somebody else, or have a reader who is neither the writer nor the recipient, or claim a source that they have not.
  Nothing repairs such a row by itself, since it has its keys, so somebody has to correct it.

- The rows in another project than the row that they were made from, or with another owner or reader: an event, a delivery, an older text or a document's update keeps the keys of its source as a copy.
  No statement of the server moves a source to another project, except that a file in an agent's conversation follows its newest version, so a difference is wrong, also where somebody moved an item by hand.
  An issue has to stand in the project that its key begins with.
  A row that only names an issue, such as a check for near copies, has to stand in the project of that issue.

- The rows that lack a second project or owner of their source, such as the project of a quoted message.
  More people can read them than their source.

- The rows that `envoy-dispatch key-fill begin-again` would repair: [an older server wrote them](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#key-fill) after the fill had ended, or an agent answered a question on a definition and got its project only later.
  For such answers the printed statement is enough, and `begin-again` is not needed.

The count shows a condition that finds each of up to five wrong rows in a table: the ids of its key, or the row's place (`ctid`) where the key holds words.
Below them it prints a statement that gives these rows the keys of their sources again.

To put such rows right:

1. Look at why they differ, and correct the source where that is the wrong one.
   A message that went to its recipient's project because nobody knew its writer then goes to its writer's project by the repair, as a new message would.

2. Run the printed statement as the tables' owner.
   It is one `do` block, or one `update` for `issues` and for a table whose rows take their project from no other row.
   Run it whole and never its parts one by one: it switches the trigger that keeps the stored keys off and on again, and its lock keeps every other save of the table waiting until it has ended.
   Reads go on, and until then they show the keys from before.
   A part of its own would switch the trigger off for everybody.
   Where the table already has [its check](#having-postgresql-refuse-a-row-without-keys), the statement takes it off and puts it back at its end, not validated, so start `add-checks` again afterwards.

3. Count again, because the count shows no more than five rows of each table, and a copy can only be right once its source is.

Some wrong rows come without a printed statement:

- Those that only `envoy-dispatch key-fill begin-again` repairs, such as an agent's session in `agent_sessions` whose project an older server did not store.
  The count says so in a line of its own.

- Those of a table whose rows say by themselves which project they belong to, so nothing in the database can tell what is right there.

Four numbers do not change how the count ends.
Nothing can judge the rows of the first two, so the count shows up to five of each table for you to look at, and the last line says how many there are:

- The rows that stand in no project and whose writer nobody knows, such as the title of a session without its entry in `events`.
  Expect 0 there, or a few old rows.
  If there are more, something writes rows without naming their writer: find out what, before the first private project.

- The searches of an agent without a project that has one now (`search_records`).
  Such a search is right if the agent got its project only later, and nothing stored tells when that was, so look at each.
  If the agent had its project at `searched_at`, set `maker_project_key` to it.

- The rows that fewer people can read than their source, because they have a second project too many or lack a reader that the source got later.
  In three tables this is how it should be, so expect many there: a run keeps each project that it was told of (`going_runs`), and a failed delivery also carries the project of the agent that wrote its reason (`comment_deliveries` and `message_deliveries`).

- The rows made from an older version of a file in an agent's conversation.
  Such a file takes the project of whoever wrote its newest version, and what was made from an older one stays where the file was then.
  In `doc_checkpoints` each older version explains a row, because nothing there says when the row was written.

The last lines say how the count ended, and `N of M tables read` has to name the same number twice:

| Exit code | Meaning |
| --- | --- |
| 0 | No key is known to be wrong, which is not always nothing to look at: rows that nothing can judge end with 0 too. The last line gives their number, and the lines above show up to five of each table. 0 is one of the conditions for `envoy-dispatch row-security on`, which `envoy-dispatch row-security status` lists for a person to check. |
| 1 | A key is wrong, a row is not complete, or the count is not: a table could not be read, it had less than half of the rows that PostgreSQL expects (asked only where that is 1,000 or more), or the program does not judge one that has a column for a key yet. Also a replica that is still behind after 15 minutes, and a database in which no server is registered. The count names it. |
| 2 | The words of the command are wrong, or this release judges no keys of a named table. Nothing was read. |
| 4 | Something is in the way: a server of another build, a migration, a lock, a step of the fill that is left, or a pause. |

What to do next:

- **After 1 with wrong rows:** put them right as above.
  If the count says that an older server wrote behind the fill, run `envoy-dispatch key-fill begin-again`, wait until its steps have their `done_at` again, and count again.
  One of those steps reads all of `events`: half an hour to an hour at a `duty` of 0.25, by an estimate from a small copy.

- **After 1 with unfinished rows:** the fill has passed them over, or a server wrote them without keys.
  The printed statement has the trigger place each one.
  If a row stays unfinished, nothing in the database says where it belongs: find its writer before you go on.

- **After 4:** count again once the named thing has gone.
  A pause does not pass by itself: set `paused = false` in `key_fill_control` first.

Every count of all tables ends with 1 until a release judges the last tables, the graph's among them.
In production the step of `search_items` is closed by hand before the fill begins, so the count names that table's rows as unfinished there until a release takes its key columns away, and such a line is no fault.
Everywhere else the fill walks that table like the others.
A table that the database no longer has is passed over, and a line says so.
A table whose keys come from one that is gone ends the count with 1, because nobody can judge its rows.

A 0 means that each row was right when the count read it; a row that a server writes meanwhile can escape it.
The count looks for other servers and for a pause between its pages, so it misses a server of another build that starts and ends between two looks, and a pause that is set and lifted again while it counts.
A server of another build that comes up meanwhile ends the count: it waits until that server is gone and counts every table again, three counts in all.
On a large database one count takes long: one to two hours by an estimate for 7.4 million events, and four times as long with `--duty 0.25`.
41 minutes of that are the reading of the largest tables, from pages that were measured on a primary in December 2026.
Some 20 to 30 more are the questions about `events` and `document_block_texts`, from pages of a small copy of the schema.

The count cannot find:

- A source that is missing from the server's list of sources, because it takes the expected keys from that list.
  For that, only the server's checks at each read are left, and the pass over every table before the first limited member.

- A row in its recipient's project although its writer's agent already had one, where the writer named a project that did not exist, or a conversation that it may not see or that Dispatch did not know.
  `agent_sessions` does not say since when an agent has its project.

- A use of a session that the server could not record, unless an entry in `events` names its project.

- A row of `request_keys` that names no item, or whose item is gone, and a row of `request_key_steps` whose issue is gone, in a wrong project.
  No request reads these tables.

- A wrong project in the row that the room of a removed document leaves (`doc_room_state`), because the document that says the right one is gone.

#### Having PostgreSQL refuse a row without keys

`envoy-dispatch key-fill add-checks` gives each table with keys a check, by which PostgreSQL refuses a row that lacks its project or owner, or its second projects.
No server and no migration starts it.
Run it by hand in each database: on the primary, as the tables' owner, and with the program of the build that every server runs.
Start it once the fill has ended.
It refuses an earlier start and names the steps that are left: until then a row whose source has no keys yet is saved without its own, and a check would make that save fail.
First it counts each table that has no validated check, as `key-fill count` does and with the same `--duty`, and changes nothing unless no key is wrong there.
On the first start that is the whole count, so you need none before it.
To find wrong rows without a load on the primary, run `key-fill count` on a read replica first.
Then it takes these tables one after the other, by name:

1. It looks for rows without complete keys.
   If it finds one, it ends there and adds no check, because the check could refuse the saves of whoever wrote that row.

2. It adds the check, which holds each new row from then on.
   Every read and write of the table waits for that, half a second at most.
   Where another transaction holds the table, the program lets them go on and tries again after five seconds, for up to 15 minutes.

3. It validates the check for the stored rows, in a transaction of its own.
   Reads and writes go on meanwhile, and only a vacuum, an index build or a migration of the table waits.

It passes over a table that the database no longer has.
It leaves out a table that has a column for a key while no rule of this release says what belongs there, names it at its end, and ends with 1.
`key-fill count` names these tables too, and ends with 1 while there are any.
What is validated stays, whatever ends the program.
Start it again with the same words: it counts and checks only the tables that are left, and begins with the one where it ended.

`envoy-dispatch key-fill checks` shows for each table whether its check stands and whether it is validated, and names the table with which the next start begins and the tables without a rule.
It only reads, and ends with 4 while the next start has something to do, with 1 where only tables without a rule are left, and with 0 once every table has its check.
Look there after each release too: a new table with keys, or one whose rule the release changed, needs another start.

| Exit code of `add-checks` | Meaning | What to do |
| --- | --- | --- |
| 0 | Every table has its check, and it is validated. | Nothing. |
| 1 | The count found a wrong key, rows of the table that is named lack their keys, or only tables without a rule are left. Any other failure ends with 1 too. The text says which it was, and gives the number of rows. | Repair the rows, or wait for the release that brings the rule, and start it again. |
| 4 | Something is in the way that can pass by itself: a server of another build, a migration, a step of the fill or a transaction that holds the table. | Wait until it has gone, and start it again. |

To see who holds a table, here `comments`, run `select pid, application_name, xact_start, query from pg_stat_activity where pid in (select pid from pg_locks where relation = 'public.comments'::regclass and granted);`.

Before you repair rows without keys, find out who wrote them and why the keys are missing, or there will be more.
Then run the statement that the program prints, as the tables' owner.
It updates just these rows, and the trigger of each reads the keys from the row's source again.
The condition at its end also finds the rows in a `select`.
If a row still lacks its keys, or its check refuses the update, its source is missing or has no keys itself: repair that one first.
A row whose keys are wrong, and not missing, needs the statement that `key-fill count` prints for it ([Counting the wrong keys](#counting-the-wrong-keys)).
The check stands meanwhile, and stays validated.

A save that a check refuses fails, and the server's log line has the check's name in `pg_constraint`.
To take the check of one table off, so that such saves go through again, run this as the tables' owner, and repeat it where it ends on the lock timeout:

```sql
begin;
set local lock_timeout = '500ms';
alter table comments drop constraint comments_row_security_key_check;
commit;
```

The next start of `add-checks` puts it back.

### Backfilling the node and tuple store

Before its passes `envoy-dispatch backfill-graph-store` analyzes `node_kind` of `comments`, `document_blocks` and `block_refs` (`TestTheBackfillAnalyzesTheColumnsItsWalksReadBy`): with no statistics of those columns the planner guesses that a fraction of a percent of the rows name no node and reads every such row through a bitmap for each batch instead of one batch through the index.
That analysis has the migration runner's bound, not the role's default: nothing has measured it at production's size, and a failed backfill costs more than a slow analysis.
A block-reference batch's read again under its locks checks each row's block node by that node's key, a subquery Postgres runs for each row (`TestTheHeldBlockRefReadProbesEachRowsBlockNode`): as a join, right after the block pass wrote the block nodes and before any analysis counted them, the plan read every block node once per batch.
Without the four indexes that the command requires, a seeded block pass took 43.9 minutes over 270,529 blocks and 64,460 events, against 20.7 seconds over a tenth of that: repeated full scans made the cost grow with the square of the data.
The block and block-reference walks need ordered indexes because their hash indexes cannot support a key-ordered batch.
If `envoy-dispatch backfill-graph-store` refuses an absent or invalid index, it prints `backfill-graph-store: refused: the index(es) … are absent or invalid` and its remedy, and exits 1 before it writes any node or tuple.
The newest baseline makes each of these indexes, so the background index build of a serving Dispatch process builds none of them again ([Background index builds](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/background-index-builds.md)).
The remedy is to drop an INVALID index of the name, to build the index by its definition in that baseline, and to run the backfill again once the catalog reads the index valid.

A block's parent comes from the document's rendered nesting, which its stored markdown cannot identify for an untyped paragraph.
The backfill therefore leaves placement to block-index reconciliation.
A block can differ in `census --store` until reconciliation drains its document's mark; this alone does not mean the backfill failed.
The newest log line `dispatch: block index` counts those documents as `owed_documents` and gives the age of the oldest as `oldest_owed_age_seconds`; a loop that is only slow logs no error.
A kind reads `complete=true` once every row that it counts names its node, so a row whose party the store refuses keeps it `false`; the block and block-reference rows of a document retired before the run reads them stay unnamed, outside `remaining=` and `skipped=`.
The run also marks a document that is not retired and whose `store_version` is below its `version`, because an earlier build deletes the rows of dropped blocks, states nothing and leaves no row to read.
Store debt uses `store_owed_at` rather than a null `version`, so a build that knows only `version` cannot consume that debt without writing the store.

Use the backfill to repair a disagreement between a marked projection row and the store only where the census prints it as the cure, and not for a `missing` comment or block whose row already names a node, or a `missing` block of a retired document: it leaves other marked rows alone, so the census must expose that drift.
Its reads of a document node's state cause and newest statement time distinguish reused addresses and preserve append order in past-time reads; neither supplies replacement projection content.
A block-reference row must stay unmarked while its source node is missing or gone, because marking it would hide its link from both `graph_edges` arms.
The command can be rerun after an interruption or rollback because its markers commit with its writes.
Run it after a roll that crossed its release, then `envoy-dispatch census --store`: no tick does all of this work.
The outbox writes a role's node only when it settles an event that names the role or that it routes to the role.
Run the backfill before you judge a census difference of `kind=role` or `kind=page`.
It exits 1 when a kind prints `skipped=` or `remaining=` above 0.

Raise `refs.BlockIndexMarkingRule` when what a pass or its tick owes changes (which documents a build marks, which comments its tick writes), so a build with an older rule cannot clear newer work.
Block-index event reads stop at the safe horizon because event ids are not commit order and an uncapped cursor can pass an event that is still committing.
Every tick with a proven safe horizon reads its events, also with no other build live, because an earlier build writes rows with no node and sets no mark.
Events also owe the object pass, because that build can hold every period of the shared lease while it serves.
The object pass runs in a loop of its own, under the lease `object-nodes`: it reads three tables (the issues, the documents and the asks) and every document node to their end, which takes more than a minute at ten times production's rows, and large documents wait for the block index's lease.
For the comments the pass reads no table whole (`graphcensus.writeCommentPass`): it takes the comments naming no node through an index of those alone (`comments_naming_no_node`), and one batch of 200 direct posts a run from a cursor.
One process of a build runs it ten minutes after the build's last pass ended (`block_index_event_cursors.object_nodes_finished_at`), at each tick while another build serves, and once events owe it.
It logs `dispatch: object pass` when it wrote something.
The tick takes document revision rows before nodes, matching the block writers' lock order to avoid a cycle.
Use a cursor or backfill horizon only from the same marking rule, because another rule proves only its own work.
The run records its horizon before it reads any row, once every event at or below it is final, so every event that the run cannot have seen is above it.
The document backfill locks the owner and rechecks the row's UUID before writing, so replacing a document at the same address cannot revive its predecessor's node.
A lens records its document's row id, so that no read answers a removed document's lenses, whatever reused its address.
The block scope fill takes the document revision fence before node locks to keep the same order as other block writers.
The comment backfill locks the owner and rereads the row, so that a cached batch skips a comment that another write has marked since it was listed.

An eventless conversation upload from a build that writes no node can appear as `missing` in the census until the periodic object pass reaches it.
The orphan sweep leaves a document's block descendants alone because physical removal accepts no stored writing.

Release 1, which makes every stored message a comment with the same id, gives its block-index loop a second tick, the moved posts' tick (`docs.Service.ReconcileMovedPosts`).
It marks the copied posts owed their embedding windows (`oweMovedWindows`), 32 at a time in id order from the cursor `moved_posts_copy.windows_cursor`, which is null once every post has been reached.
That tick runs in a process whose roles include `worker`, on the lease connection of the job `block index reconciliation`.
Its lease is its own, `moved-posts`, which the release before never takes, so a process of that release that serves each period of the shared `block-index` lease first does not hold it back.
A tick that marked any logs `dispatch: moved posts` with `windows_owed`, the copied posts it marked.
The block-index tick's window arm and the embedding queue then window and embed an old post as they do any comment.
It marks a group only while no embedding waits and fewer than 32 comments wait for windows, so an issue, document or comment written now waits behind one group at most, and nobody waits for the old posts.
They are done at about one group a minute at best, some 25 hours for 49,000, and on a server whose writes keep the queue filled they can take days.
A group is 32 since a post holds about two windows, so a group's fit in one call of the embedder (96 texts).
A comment whose windows fail each time stays owed, and 32 of those hold the old posts back until they are repaired.
A post whose windows were written since the copy, a deleted post and a post with no issue are passed over.
A deployment with no embedder never empties the queue, so its old posts wait until it has one.
Before any process of release 1 serves, the release pass that copies the moved posts (`moved-posts-copy`) records, once every step of the copy has ended and before it marks the copy done, the block texts of each post that the release before had indexed (`docs.DrainCopiedBlockTexts`).
Where the drain fails, the pass fails and leaves the copy not done, and its next run goes on from the posts still queued.
The store's [rolling-release notes](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#rolling-releases) give the locks and the record in full.

### The recipients' catch-up pass

A build before this one records no recipients, so this pass (`store.CatchUpRecipients`) writes a row for each session that such a build sent a person's event to: without it, an agent's answers read would not list those items.
It is no release pass, because the build before keeps publishing until the roll ends, and publishes again after a rollback: each process with the role `api` runs it before it serves, and then every 5 seconds for its whole life.
The first boot reads every published event of the types that the answers read lists, and a later one only those after the pass's cursor.
A publish records its transaction's start as `published_at`, not its commit, so the cursor stops short of the oldest open transaction that can update `events`.
That delays no other event's rows: the next passes read the same events again.
An item of such a build is listed within about six seconds of its publish, and until then a read at a past cut can miss it too.
While the start of such a transaction is hidden from Dispatch's database role, the cursor stays where it is and the log says so; the boot still serves.
While no cursor exists, an item whose own publish has such a hidden start waits until a pass can read every start.
A failure of the pass at boot ends the boot, so the build before keeps serving.
A session id longer than 1,905 bytes gets no row, and the pass logs its event.

### Backfilling the file text of uploaded files

The file text extractor claims the latest owed version first, so that a version inserted during the backfill does not wait for every older file.
A version that the release before inserts during a roll has a lane of its own, so it is read at once.
Where a search items worker of the release before takes that version's queue row first, search finds the file only after the roll, and only with `DISPATCH_FILE_SEARCH=all`.
The backlog lane, which reads the files stored before this server started, pauses 30 s for each MiB of text so that it does not hold up other search writes; with thousands of files it takes days.
Only with `DISPATCH_FILE_SEARCH=all` does that lane also bring into the search table each stored text file that the table lacks, a file that another process left out during a roll among them.

### The version pass

Each process with the `worker` role runs the version pass (`versions.Pass`, the job `version pass`, started by `startVersionPass` in `cmd/dispatch/startup_version_pass.go`), which stores each older version of a document as a delta, `artifact_version_forms.text_form` 2, and repacks the versions stored before it.
The newest version of each document stays whole in `markdown`.
A run of versions with equal text keeps one body, held by the run's highest version, and each other version of the run stores one copy of that text that names the highest version as its base.
Every other older version is a delta against the version after it, but for a whole text kept so that a read of any version reaches one within 15 steps.
A version write still stores a whole row, and each version keeps its stored search vector; the pass changes only how the text is stored, and every version reads back as it did.
Each call first reads the live processes, and a call that finds one with no row in `server_process_version_forms`, a process of a build before `legion-envoy-v42.0.0`, writes nothing.
It logs `dispatch: version pass waits for every live process to read delta rows`, whose `waiting` names each such process, once each time the set of them changes.

The pass works from owed marks, one row of `artifact_version_pass_owed` for each document it owes: each insert of a document version stamps its document's mark, and the sweep marks each stored document once.
A call claims up to 16 owed documents, the oldest mark first, for 5 minutes, and plans at most 64 changes and reads at most 32 MiB of version text to compute deltas.
A change is one version turned into a delta, or the repoint of one run, which counts as one change and updates every member of the run; each document the call reaches gets its first change even where that change passes what is left of either budget.
It writes each document in one transaction under the document's room lock, reads the changed versions back in that transaction, and deletes the mark once the document has no change left; a document whose room another transaction holds, or that a save reached after the call read it, keeps its mark for a later call.
Where it turns a version into a delta, it takes the search upkeep's slot of the document's issue before that lock.
A document whose work an error rolls back is logged by its id and keeps its mark, and its claim lapses after its 5 minutes.

The pass takes no lease and no connection of the lease pool: the claims keep two processes off the same document, so each such process makes its own calls and two of them share the work.
Its first call runs 30 seconds after the boot.
It waits 2 seconds after a call that changed rows or left owed documents that no live claim holds, and 30 seconds after any other call, so that a document whose work failed does not keep every such process polling.

Two settings drive it, each read once at boot:

- `DISPATCH_VERSION_PASS=off` starts no pass, and a process with the `worker` role logs `dispatch: version pass deferred` once; unset or `on` starts it.

- `DISPATCH_TEST_VERSION_PASS_INTERVAL`, a positive Go duration that only [`dispatchd-test`](/legion/dispatch/server/dispatchd-test/) takes, replaces all three waits, the first call's included.

**The first delta row sets how far back a rollback can go.**
From it on, also in the middle of a roll, no build before `legion-envoy-v42.0.0` is a rollback target, since it reads a delta row as a file version.
The [rollback floor](/legion/dispatch/server/processes/#running-more-than-one-process) is above it, so every release that Dispatch may be rolled back to reads delta rows.
A roll from a build before `legion-envoy-v42.0.0` writes that row once every process of that build is replaced.
A roll from `legion-envoy-v42.0.0` or later writes it while both builds serve, about 30 seconds after the first `worker` process starts, and both builds read it.
A deployment that must keep a rollback past `legion-envoy-v42.0.0` open starts every process with `DISPATCH_VERSION_PASS=off` until it no longer needs it.

Never write another text into a stored version by hand: older versions can be deltas on it, and they would no longer read.

The sweep is the row of `artifact_version_pass_sweep`, of which there is one.
While its `finished_at` is null, each call of the pass first makes one call of the sweep: one short transaction, under a lock timeout of 100 ms, that takes the row unless another process holds it, marks owed the next 500 documents after `after_artifact` in id order, moves `after_artifact` to the last of them and adds them to `marked`.
A call of the sweep that finds no document left sets `finished_at`.
The sweep marks and changes nothing else, so a version a build of the previous release writes during a roll, behind the sweep's cursor, is marked by its insert and taken by a later call.

The pass is done for a database once `artifact_version_pass_owed` holds no row and the sweep row's `finished_at` is set.
To read where it stands:

- `select after_artifact, marked, finished_at, left_rows, left_at from artifact_version_pass_sweep`: the sweep's cursor, the documents it has marked, when it finished, and the latest count of the rows the pass still owes with its time.

- `select count(*), count(*) filter (where claimed_until is null or claimed_until < now()) from artifact_version_pass_owed`: the documents still owed, and those that no live claim holds.

- The log line `dispatch: version pass` of each call that changed, marked or failed anything: its `owed_left` counts documents still owed, and its `changed` counts rows.

- The line `dispatch: version pass sweep finished`, once, on the call whose sweep finished, with the documents the sweep marked (`marked`) and the rows the pass still owed then (`left`), counted over every document that holds a whole version below its newest (`versions.Left`).

- The line `dispatch: version pass left` (`rows`), the count that at most one process an hour takes while documents are owed (`versions.CountLeft`), which also writes `left_rows` and `left_at`: before the sweep finishes it counts over every document holding a whole version below its newest, and once the sweep has finished it counts only documents in `artifact_version_pass_owed`.

- `dispatch: version pass could not repack a document`, with `artifact` and the error, for each document whose work an error rolled back; `dispatch: version pass failed`, with the error, for a call that an error stopped outside the work of one document; and `dispatch: version pass could not count the rows it owes` for an hourly count that failed.

`owed_left` counts documents and `left` counts rows: each version the pass would still make a delta, and each member of a run whose base it would still move to the run's highest version.

`envoy-dispatch versions-repack-check --source-url-file <path> --pg-bin <dir> [--documents 100] [--min-versions 10000] [--max-text-bytes 32GiB] [--batch-bytes 16MiB] [--connect-for 30m] [--stop-after 2]` runs the pass over a copy of the documents of a database that hold the most versions, in a PostgreSQL cluster of its own that it makes from the binaries `--pg-bin` names and removes at its end, and compares what each version reads before and after.
Of those documents it copies each one whose text fits within `--max-text-bytes` beside the ones before it, leaves out one whose text would pass it, and goes on to the next.
It resolves `$TMPDIR` once to an absolute path, following symbolic links before each `..`, and uses that physical directory both to find earlier runs and to make its new cluster.
The source's URL names the role that owns the tables or one with `BYPASSRLS`: the command refuses a login that a row policy holds, since a policy leaves rows out of an answer without an error.
At its start it names on standard error directories that a killed run of the same user may have left: `versions-repack-check-` followed by one or more decimal digits under that directory, and `/tmp/vrc-` followed by the same digits where that run had its socket there.
The first can hold document text; inspect each named directory before deleting anything.
It leaves unnamed only an empty directory and one that a running command holds locked; where the server of a named directory may still run, the line says so and gives the reason.
If it cannot search the temporary directory, list one of the same user's earlier-run directories, or look under `/tmp` for the socket of such a run, it refuses with that path and error before making its new cluster.
It reads the source database's URL only from the file `--source-url-file` names, and prints how many documents it copied and how many it left out for size, counts, byte totals, the time to read the oldest version of the longest run of equal versions, and digests, never a version's text.
It reads the source on one connection, in short `SELECT` statements outside any transaction, each read whole before the copy is written: the choice of documents, then each document's versions up to the highest the choice read, in batches of at most `--batch-bytes` of stored bytes.
The stored-byte total includes every variable-size column of the copied version rows, including summaries, authors and task-run maps when the source schema holds them; a row larger than the batch limit is read alone.
It sets nothing on the source's session, so the login's own statement and idle timeouts hold, and it prints how many statements it sent and the longest of them.
On its own cluster it writes the copy and measures it on a session with no `statement_timeout`, `lock_timeout` or `idle_in_transaction_session_timeout`, so neither the copy nor either vacuum is cut at a limit that a setting of the role or the database gives the session there, such as the 30-second `statement_timeout` that the migrations give the role; the pass itself runs on sessions that keep that default, as the server's do.
Before the pass it reads the byte totals after a plain `VACUUM` of `artifacts`, `artifact_versions` and `artifact_version_forms`, which hold only the rows the copy inserted, so that reading rewrites no table and needs no room for a second copy of one.
After the pass it reads them after a `VACUUM FULL` of those tables, which rewrites each one to return to the disk the space the pass freed, and so needs room for a second copy of each table while it rewrites it.
The before total includes the indexes' insertion layout and the tables' free-space and visibility maps; it is not a rewritten-size baseline.
The live byte totals sum the stored markdown and delta column sizes in both readings.
When the source refuses the connection for the login's connection limit, it waits 30 seconds and tries again, until `--connect-for` has passed.
It refuses, before the pass, a copy with a version it cannot read, such as a delta whose base the source wrote after the choice of documents, and names that document and version.
It prints `versions-repack-check: ok` and exits 0 when every version reads the same and no row is left in the old form; otherwise it prints a `versions-repack-check: differs …` line for each version that reads differently, or the rows left in the old form, and exits 1, as it does when the pass stops with work left.

The text the pass removes from `artifact_versions` frees space in the table's TOAST relation.
Postgres reuses that space for the rows written after it, so new versions fill it before the table's files grow again; only a rewrite of the table, such as `VACUUM FULL`, which locks it for its whole run, returns that space to the disk.

### The copy of the priorities and the work records into the graph

The priorities, and the steps, plans, milestones and attestations of the issues, have tables of their own: `priority_nodes`, `priority_tuples`, `workflow_nodes` and `workflow_tuples`.
Dispatch reads and writes them there, and keeps a copy of every row in `graph_nodes` and `graph_tuples`, where a later release reads them.
Triggers named `graph_store_copy` copy each new write in its own transaction, whichever build makes it.
The job `graph copy` (`graphstore.CopyStores`) of each process with the `worker` role copies the rows from before the triggers.

A node keeps its kind and id.
A fact keeps its number with a distance added: 1,000,000,000,000 for the facts of a priority and 1,500,000,000,000 for those of a work record.
The facts of the graph itself go on from 2,000,000,000,000.

The job works in steps of one short transaction each, and waits while a write waits for a lock that it needs.
A step that keeps the lock of an issue or a priority for 2 seconds is stopped, and the job goes on there with half as many rows at once until that issue or priority is done.
Its row of `table_copies`, `graph_stores`, holds its place, so the next step can come from any process.
It copies the rows by priority and by issue, then the rows that no issue leads to, and compares every row of both sides.
Then it has Postgres read the statistics of both tables of the graph again if it copied a row, and waits for the end of each transaction that was open before its last step.
After that it sets `proved_at` and ends.
Where an old name is a view, as after the release that moves the reads, the job writes nothing and ends.

- `select place, counts, copied_at, compared_at, proved_at from table_copies where copy = 'graph_stores'` shows where it stands.
  `counts` holds the nodes and facts that the job copied, and the differences of its last comparison.

- `select kind, id, detail from table_copy_open where copy = 'graph_stores'` lists the rows that differ, with the names of their columns, at most 100 for each part that it compares.
  Dispatch then logs the error `dispatch: the graph differs from the old stores`, sets no `proved_at`, and an hour later copies what is missing and compares again.
  A row that differs stays as it is until a person or a later build repairs it.

- `dispatch: the copy into the graph goes on` is logged at each part of the work, and `dispatch: a step of the copy into the graph failed` for a step that an error ended, which the job takes again after a minute.

`DISPATCH_TABLE_COPIES=off` starts no such job, and a process with the `worker` role logs `dispatch: table copy deferred`.
The triggers go on.
`DISPATCH_TEST_TABLE_COPY_INTERVAL`, a positive Go duration that only [`dispatchd-test`](/legion/dispatch/server/dispatchd-test/) takes, replaces each wait of the job.

### The search words of document versions

A save stores a document version without its search words, with `search` null in `artifact_versions` and in `document_search`, because most of the time of storing a large version goes into them.
A background step makes them from the version's text right after the save (`document_version_words`).
A search at a past time makes the words of such a version from its text, once it knows that its reader may see the document, and answers as it would with the stored words.
A search of the present is not affected, because its words stand in `search_items`.

Each process with the `worker` role runs two builders that fill in missing words (`search.RunVersionWords`, the job `version words`).
They wake at each commit that appends an event, as a save does, and take the version that waits longest.
A builder makes the words before it locks a row, so neither the document's next save nor another write of the version waits for that.
Each version has a lease of its own for that time (`version-words:<id>`), so two builders never work on one version, in one process or in two.
The version pass leaves a document alone while an older version of it waits for its words.

A version whose words cannot be made is logged with its number and its document (`dispatch: make the search words of a document version`).
The builder leaves it out and tries it again after one second, then after longer waits up to one minute, while the other versions go on.

A save leaves the words out only while `document_version_words_may_wait()` says so: fewer than 200 versions with less than 3 MB of text wait, and none of them waits longer than 5 seconds.
So where the step is stopped or too slow, saves get slower, and a search at a past time still has little text to make words from.
The check reads what waits before the save, and a version holds at most 1 MiB of text.
So one save can bring the waiting text to 4 MB, and of several saves at the same moment each can add its version.
A save that makes the words of its version itself logs `dispatch: a save made the search words of its version itself, because too many document versions wait for theirs`, with the document, the version and its bytes.
While saves do so, a builder logs once a minute `dispatch: too many document versions wait for their search words, so each save makes its own until they are made`, with the number of versions, their bytes and the time of the oldest.

To read what waits: `select count(*), sum(octet_length(markdown)), min(created_at) from artifact_versions where search is null and mime is null`.
