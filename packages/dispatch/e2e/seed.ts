import { resetFakeEnvoy } from "./agents";
import { forgetSessions, quiesceDocuments, resetLogins } from "./api";
import { resetFakeBroker } from "./fake-broker-helpers";
import { resetFakeEmbedder } from "./fake-embedder-helpers";
import { resetFakeGithub } from "./fake-github-helpers";
import { harnessProcessCount } from "./harness-processes";
import { measured } from "./measure";
import { controlPort, restoreProcesses } from "./process-control";
import { harnessApplicationName, sql } from "./psql";

// What the reset empties is read from the schema: every ordinary table of the `public` schema
// except the ones `keptTables` names. A table a later migration adds is emptied between
// scenarios with nobody writing it down here.
//
// Nothing has to be named here for the reset to reach a table, and the control that holds this
// is `e2e/reset-unnamed-table.e2e.ts`: one of its rows writes into a table nothing here names,
// and the row after it reads that table back empty.

/** The tables the reset must not empty, each beside the reason it stays.
 *
 *  Everything else in `public` is emptied, so an entry here is a judgement a later reader must
 *  be able to check: it says what happens in the world when the reset takes this table's rows,
 *  never that keeping them is safer.
 *
 *  Some of the cursors, horizons, fill records and markers a sweep or a boot writes, and no
 *  scenario seeds, are entries here, each for what its own absence does to the code that reads
 *  it. The comment under this list says what the reset does to the others. */
const keptTables: readonly { table: string; why: string }[] = [
  {
    table: "schema_migrations",
    why: "Which migrations this database has run. A server process applies the migrations at boot and runs the ones this table does not name, so a reset that emptied it would make the next process to start run all of them again over the objects they already created, and fail on the first.",
  },
  {
    table: "dashboard_builds",
    why: "The web build each server process serves, published here once, at boot. In two-process mode each process answers the other build's chunk requests from these rows, and GET /api/v1/dashboard/builds reads the builds the live processes serve. Nothing publishes a build again while a process runs, so a reset that emptied these rows would leave both processes serving a build the database no longer holds.",
  },
  {
    table: "dashboard_assets",
    why: "The files of those builds, published beside them at boot and read whenever a page asks for a chunk of the other process's build.",
  },
  {
    table: "dashboard_build_assets",
    why: "Which file belongs to which build: the same publication at boot, and the join a chunk request reads through.",
  },
  {
    table: "server_processes",
    why: "The registry of the processes serving now, one heartbeated row each. A process whose row has gone asks the registry to admit it again (processes.Registration.renew), and GET /api/v1/dashboard/builds reads the builds of the live rows, so a reset that emptied it would make every process re-admit itself mid-scenario and leave that read answering nothing until they had.",
  },
  {
    table: "duty_holds",
    why: "The leases the running processes hold now. A renewal that reaches no row tells its holder that another process took the lease, and the holder stops the loop that lease guards (duty/hold.go, TryHold). A stack of this suite takes no lease while the fake Envoy stands in for NATS - no row in 40 samples through a whole run - so emptying this table costs nothing on almost every reset and a stopped sweep on the one where a process does hold one.",
  },
  // The four rows below are a migration's own, inserted with no data behind them, and each is
  // read as exactly one row. The suite measured what emptying them costs: with
  // document_search_backfill emptied, the next server to boot logged "read the document_search
  // fill's progress: no rows in result set" and exited 1, and the harness refused to start at
  // all (2026-11-12, this pod). The other three are read the same way.
  {
    table: "document_search_backfill",
    why: "The one row that says how far the fill of document_search for documents stored before that release has got (migration 20261101182501). A process reads `select done from document_search_backfill` at boot, over one row, and a boot that finds none logs the read's error and exits 1: measured, the harness could then start no stack at all.",
  },
  {
    table: "embeddings_project_key_backfill",
    why: "The same shape for the project key each embedding carries (migration 20261109120100): the fill reads `select kind, id from embeddings_project_key_backfill for update`, over the one row the migration inserted, and nothing inserts it again.",
  },
  {
    table: "suggestion_outcome_cursor",
    why: "The one row holding the highest event the suggestion outcome sweep has judged (migration 0154), which every page of that sweep reads as `select event_id from suggestion_outcome_cursor for update` (api/suggestion_outcomes.go, judgeSuggestionPage). With the row gone, that read fails and no pass judges a suggestion again. So the row stays, and the reset writes its event_id back to null, the value the migration seeded (`rewrites`): the id it holds names an event of the log the reset restarts.",
  },
  {
    table: "embeddings_rate_limit",
    why: "The one row the embedder calls draw their tokens from (migration 0078, 200,000 at the start). The draw is an update of that row returning what it took, so with the row gone it takes nothing and every embedding waits for a refill that no row records.",
  },
  // The three rows below are a migration's own too, each the record of a fill that the boot starts
  // in the background and that reads it as exactly one row (api/leased_fill.go, runUnleasedFill):
  // a fill whose row is gone says so once and stops for good. A server keeps a done it has read of
  // such a record for its life (fillRecordRead.done), so a reset that took the row would spare a
  // process that read it before, and leave every other one - each that starts after the reset,
  // and each whose first read of the record comes after it - on the read the fill exists to spare
  // for the rest of its life, reading the record again at most once a second and logging a
  // warning each time that read fails.
  {
    table: "priority_members_fill",
    why: "How far the fill of priority_members has got, and whether it is done (migration 20261203101734). GET /api/v1/priorities reads the stored membership only once this record reads done (api.priorityMembersFilled), and walks each priority's issues until then.",
  },
  {
    table: "priority_members_fields_fill",
    why: "The same record for the fill of the issue fields priority_members stores (migration 20261206010102). The priorities read takes those fields from the stored rows only once it reads done (api.priorityMembersFieldsFilled), and from issues until then.",
  },
  {
    table: "issue_resolved_fill",
    why: "The same record for the fill of issue_resolved (migration 20261205103102). A listing that names an `advances` key reads each row's repository, priority and component owner from issue_resolved only once it reads done (api.issueResolvedFilled), and walks each row's chain until then.",
  },
  {
    table: "search_coverage_filled",
    why: "The one row the fill of the search coverage counts inserts once it ends (migration 20261124011834). The counts loop runs that fill once, at the server's start, where this table holds no row (embedqueue.RunCounts, fillUnlessFilled), and nothing after it writes the row: the loop's later runs are folds and recounts. With the row gone, GET /api/v1/search/coverage answers 503 SEARCH_COVERAGE_NOT_FILLED (embedqueue.ErrCoverageNotFilled) until a server process starts again. The counts themselves are emptied beside it, and the reset leaves them equal to the tables it empties (the comment under this list).",
  },
  {
    table: "parent_status_fix",
    why: "The record that R25's one-time fix has run on this database (migration 20261120131444). A boot reads it only with DISPATCH_PARENT_STATUS_RULE on (api.RunParentStatusFixAtBoot), which no run of this suite sets, but which e2e/run-server.sh passes on to the server when its caller sets it. There, with the row gone, a process a scenario starts again (startProcess, e2e/process-control.ts) runs the fix over that scenario's issues before it serves: it unlinks each open issue from its done parent and moves each not-started ancestor of an issue in work to in_progress, each with a comment by Dispatch's system actor.",
  },
  {
    table: "outbox_kept_expiry_cursor",
    why: "The stream sequence of the last kept-copy expiry notice the outbox read, beside the identity of the stream it counts in (migration 20261124134448). That stream is the stack's NATS stream, which a bus run keeps across every reset (e2e/harness-bus.ts), so the sequence names a place in a log the reset does not restart. With the row gone, the next read starts at the stream's first notice (outbox.keptExpiryStart) and records each one again against the event its id names in the restarted event log (recordKeptExpiry, routedToRole): an event of the next scenario that takes that id and was routed to the same role would have its delivery to that role reopened for another scenario's copy.",
  },
  // The four tables below are the question-map revisions (migration 20261203165018): each key's
  // revision is the sum of its rows' weights, 0 where it has none, and the migration deletes no
  // row but by a fold, so a key that is deleted and taken again keeps rising from where it stood.
  // A server relies on that: the poll's tag and the parsed-blocks cache take an unchanged
  // revision to mean an unchanged input. The reset deletes the rows of every key and the next
  // scenario takes the same issue keys, project keys and seeded documents again, so emptying
  // these would start those keys at 0 again, where a revision an earlier scenario's writes
  // reached already stands for other content.
  {
    table: "question_document_revisions",
    why: "Each document's revision, which every write of its versions, its address, its ask blocks and the asks on them moves (migration 20261203165018). The question-map poll seals it into its tag and answers 304 while it reads the same number (api/question_map_etag.go, questionMapTagState; refs/question_map.go, documentRevisionSQL), so a document key whose revision the reset started at 0 again would read, after as many writes as an earlier scenario made, a number a tag of that scenario's map already names.",
  },
  {
    table: "question_owner_revisions",
    why: "The revision of each owner of a source, an issue by its key or a document no issue owns (migration 20261203165018), which the poll's tag seals beside the document's (refs/question_map.go, ownerRevisionSQL). Every scenario seeds its issues under the same keys, so this is the table whose keys the reset hands to new content most: started at 0 again, an issue key's revision would climb back through numbers that named the earlier scenario's issue.",
  },
  {
    table: "question_project_revisions",
    why: "The revision of each project's access rule (migration 20261203165018), which the poll's tag seals beside the others (refs/question_map.go, projectRevisionSQL). The scenarios create the same project keys again, so the reason the owner revisions stay holds for it too.",
  },
  {
    table: "question_version_revisions",
    why: "The stamp of each stored version of a document (migration 20261203165018), which the process-wide parsed-blocks cache keeps beside each version's parsed question blocks and trusts while it reads the same stamp (refs/question_blocks_cache.go, QuestionBlocksCache, versionBlocks). A server lives across every reset, so a version key whose stamp the reset started at 0 again could read a stamp the cache already holds for another markdown and answer the earlier scenario's question blocks.",
  },
];

// Beside the rows a scenario itself wrote, the reset empties the tables below, and what
// emptying each one does is the reason it is safe to empty.
//
// Among the cursors, horizons, queues and markers of this schema, the reset empties these:
//
// - event_horizon, the highest event id a reader may read. The row names an event by its id and
//   by that event's created_at, and both statements that touch it skip a row whose event is gone
//   (events/horizon.go), so a row kept past a reset of the event log already answered nothing.
// - duty_passes, the period each leased sweep last ran a pass in. Emptied, the next tick of a
//   sweep runs its pass rather than finding the period served, which is one more pass of work
//   the scenarios pay for on their own timers anyway.
// - embeddings, each keyed by the id of a document or a comment the reset deletes. A kept
//   embedding is the text of a scenario that has ended, and the rows that read search seed what
//   they read after the reset.
// - search_term_queue, the terms owed indexing, each naming an issue, an artifact or an item the
//   reset deletes.
// - search_text_versions_fill, the keyword fill's one cursor row, which names the last event the
//   fill wrote the keyword rows of (search_text_versions, emptied beside it). The fill creates it
//   again, at no event, on its next pass (textversions/fill.go, createCursorQuery), where a row
//   kept past a reset of the event log would name a position in the log the reset emptied.
// - session_titles_backfill, a migration's own row too (20261117100016), which says that the fill
//   of session_titles for the events stored before that release is owed and how far it has got.
//   Unlike the migration rows `keptTables` keeps, it is read as one row or none: the fill deletes
//   it once it is done, and an empty table owes no fill (store.FillSessionTitles), as that
//   migration says of this reset, which empties session_titles and events beside it.
// - issue_sessions_fill, a migration's own row too (20261204124952), which says that the fill of
//   issue_sessions for the events stored before 20261204124951's triggers is owed and how far it
//   has got. It is read as one row or none, as session_titles_backfill is: the migration inserts
//   it only where events already held a row, the fill's last batch deletes it, and an empty table
//   owes no fill (store.FillIssueSessions reads that first and returns, locking nothing). The
//   reset empties issue_sessions and events beside it, so no stored event is left without its
//   pair, and 20261204124951's triggers write the pair of each session event the next scenario
//   stores as that write commits.
// - eval_days_cursor, where the eval day-row refresher stands in the delivery change log and in
//   the event log, and where the stored figures stand in the change log. With no row, the
//   refresher's next pass reads the database as one no pass has committed on
//   (evals/refresher_work.go, page; evals/figures_refresher.go, figureChanges): it starts each
//   cursor at its log's head, and the rebuild such a pass begins is of the families whose rows
//   are served (eval_days_serving) or whose figures are built (eval_figures_built), both of
//   which the reset empties beside it, so it begins none.
// - eval_days_walks, how far each of the refresher's walks over the days has built. With no row,
//   each walk begins at the first input day of what it walks (evals/refresher_work.go, walk), so
//   the walks build every day of the next scenario's inputs, among them the days of any change
//   the cursors pass over by starting at the logs' heads.
// - eval_days_owed, the days a write left owing a rewrite, each a project's day whose rows
//   (eval_days, eval_day_members) the reset deletes beside it. With no row, the next pass owes no
//   day a rewrite (evals/refresher_reads.go, owedDays).
// - eval_rebuild_walks, how far each walk of a rebuild has built, by the rebuild's id. The reset
//   empties eval_rebuilds beside it, so the next pass finds no rebuild building
//   (evals/rebuild.go, readRebuild), as on a database that never began one.
// - server_build_announcements, the builds the server fleet has announced on the bus. With no
//   row, the next announcer pass, within 5 seconds, finds no announcement of the build every live
//   process serves and announces it again where that build carries a commit stamp
//   (startup.Announcer.announce): one more server.started envelope, which no row of this suite
//   reads. The decisions step's catch-up, which reads the newest announcement before one
//   migration, opens its window at the first event where there is none
//   (docs/decision_step.go, catchUpWindowOpens).
// - owner_lock_legacy_mark, when a build older than the owner lock protocol last arrived. Only a
//   dashboard_builds or server_processes row written at protocol 0 stamps it (migration
//   20261115200014), and every process of this suite is this build, which writes 1
//   (store.OwnerLockProtocol), so the reset finds it empty.
// - embedder_active, the embedder identity the embedding queue works for. With no row, the first
//   process to look records its own, which stays active while a live process carries it
//   (embedqueue/active.go, activeIdentity); the vectors a change of identity would drop are rows
//   of embeddings, which the reset empties beside it.
// - search_items_fill, a migration's own row too (20261201082431), which records the fill of
//   search_items for the items stored before its queue's triggers. A process that starts after
//   the reset finds no row, says so once and makes no pass (api.RunSearchItemsFill,
//   store.ErrSearchItemsFillGone), and nothing in this release reads search_items, whose queue's
//   worker writes the rows of the next scenario's items whatever the fill does. A release that
//   reads search_items only once this record reads done would stay on its slow path for good
//   after such a reset, as the readers of the three fills `keptTables` keeps would.
// - session_projects_filled, the marker that every older event's session pairs are recorded.
//   Nothing in this release writes it: the backfill that will is a later slice's
//   (access.SessionClause), so the reset finds it empty.
// - access_events_scrubbed, a marker no code of this release reads or writes (migration
//   20261116085957 leaves both to a later slice).
// - text_tree_rebuild, how far each display parser version's fill of display trees has got. With
//   no row, the fill's next hourly pass opens its cursor at that moment and reads the texts stored
//   below it again (texttreefill's openCursor): one more pass, over texts whose writes stored
//   their trees already.
// - search_coverage_counts and search_coverage_deltas, the search coverage counts and the writes
//   not yet folded into them. The reset's deletes of the counted tables fire the counting
//   triggers (migration 20261124011834), whose minus deltas the second delete pass takes beside
//   the rest, so the counts and the deltas end the reset as empty as the tables they count.
// - comment_watermarks, each comment list's counter. The reset's delete of a comment fires its
//   deferred trigger at the reset's commit (comments_watermark, migration 20261106020619), which
//   writes the counter of that comment's list again, so the table holds a row for each list the
//   last scenario commented on once the reset has committed. The list's validator hashes the
//   issue's created_at beside the counter (api/comment_queries.go, answerCommentList), so an issue
//   that takes an old key again is given no validator the old one's list was given.
// - block_index_event_cursors, where each build's block-index tick stands in the event log. With
//   no row, the next tick starts it at the safe horizon the block index holds in memory
//   (docs/block_index_roll.go, readEventsAfterCursor), which only rises and which no reset of the
//   log sets back. A kept row already stands there, since each tick moves it to the greater of
//   itself and that horizon, so the tick reads the log from the same place either way.
//
// The rest of what the reset empties beside a scenario's own rows is per-scenario data or a
// cache of it: each such table is keyed by a row the reset deletes, or is written again by the
// process that reads it. No name of that rest is written here. The reset reads its targets from
// pg_class each time it runs, so a table a later migration adds is emptied the day it exists,
// and a list of today's names repeated in this comment is a thing that migration would make
// false with nobody reading it.

// The node and tuple store (migration 20261109013400) is the one place the reset empties only
// part of a table. Migration 20261109051232 and the type migrations after it seed one `supertag`
// node per block type and one `attribute` node per attribute, with their base-attribute and
// `attribute_of` tuples, and nothing writes them again until a migration runs. They are the block
// schema the server installs (pmdoc/schemanodes) and the targets `block_pointer_targets` reads for
// `graph_edges`, so a reset that took them would leave the instance with no block type at all.
// So the schema read leaves these two tables out of its targets, and each is emptied by a delete
// of its own that keeps those rows and takes every row a scenario wrote, after the projections
// that name its nodes (`comments`, `document_blocks` and `block_refs` carry a foreign key into
// `graph_nodes`; `graph_tuples` carries none). They are locked beside the targets, so the reset
// still holds every table it empties. `source_event` tells the seeded rows apart for nothing: the
// kind does, and that is what these predicates keep.
//
// Each entry's `rows` is the one text of the rows the reset takes from its table, which the probe
// counts and the delete takes, so "rows at the start" counts exactly what the delete removes.
const storeDeletes = [
  { table: "graph_tuples", keep: "from_kind IN ('supertag', 'attribute')" },
  { table: "graph_nodes", keep: "kind IN ('supertag', 'attribute')" },
].map(({ table, keep }) => ({ table, rows: `${table} WHERE NOT (${keep})` }));

// The singleton rows the reset keeps and writes back to the value their migration seeded, because
// that value names a place in the event log this reset restarts. The suggestion outcome sweep's
// cursor (migration 0154) is the highest event id a pass judged, and a pass reads only the events
// above it (internal/dispatch/api/suggestion_outcomes.go): left where an earlier scenario moved it,
// it would pass over every event of the next one below that id. Its pass needs the row, so it is
// written back rather than deleted, and it is locked beside the tables the reset empties, so a pass
// holding it waits for the reset rather than meeting it in a cycle.
const rewrites = [{ table: "suggestion_outcome_cursor", set: "event_id = NULL" }];

/** `value` as a SQL string literal, with every quote of its own doubled. psql interpolates no
 *  variable inside a quoted literal, so text reaches Postgres as written. */
export function sqlLiteral(value: string): string {
  return `'${value.replaceAll("'", "''")}'`;
}

// The kept tables as one SQL list. The reset interpolates it twice, into the check that every
// kept name is a table of this schema and into the read that leaves those tables out of the
// targets, and one list is what makes those two the same set.
const keptTableList = keptTables.map((kept) => sqlLiteral(kept.table)).join(", ");

// The store's own tables as one SQL list, which the reset leaves out of the schema read's targets
// and locks beside them, so the one list is what the read skips and the lock takes.
const storeTableList = storeDeletes.map((entry) => sqlLiteral(entry.table)).join(", ");

// The tables whose rows the reset writes back, as one SQL list. Each is a kept table, so the
// schema read leaves it out of the targets, and the reset locks it beside them.
const rewriteTableList = rewrites.map((entry) => sqlLiteral(entry.table)).join(", ");

export async function insertExternalLink(issueKey: string, url: string): Promise<void> {
  await sql(
    `INSERT INTO issue_external_links (issue_key, url, kind) VALUES (${sqlLiteral(issueKey)}, ${sqlLiteral(url)}, 'url')`
  );
}

export async function setEventCreatedAt(eventId: number, iso: string): Promise<void> {
  await sql(
    `UPDATE events SET created_at = ${sqlLiteral(iso)}::timestamptz WHERE id = ${Number(eventId)}`
  );
}

/** Makes `number` the number the next issue created in `project` takes. The server numbers an
 *  issue from its project's counter and takes no number from a create. */
export async function setNextIssueNumber(project: string, number: number): Promise<void> {
  await sql(
    `UPDATE projects SET next_number = ${Number(number)} WHERE key = ${sqlLiteral(project)}`
  );
}

/** Dates an issue and every event of it back by `interval`, a Postgres interval such as
 *  `12 minutes`. The server stamps every time itself, so a time in the past is fixtured on the
 *  rows: the events' `created_at`, and the issue row's `created_at`, `updated_at` and
 *  `last_event_at`. The last is the trap: it stands beside `last_seq` as the time of the issue's
 *  newest event, and a read that finds the two agree - the priorities read's newest event under a
 *  priority - takes it and never reads the events, so dating the events alone changes nothing
 *  there. */
export async function dateIssueBack(key: string, interval: string): Promise<void> {
  const by = `interval ${sqlLiteral(interval)}`;
  await sql(
    `UPDATE events SET created_at = created_at - ${by} WHERE issue_key = ${sqlLiteral(key)}`,
    `UPDATE issues SET created_at = created_at - ${by}, updated_at = updated_at - ${by}, last_event_at = last_event_at - ${by} WHERE key = ${sqlLiteral(key)}`
  );
}

/** Dates a seeded comment or message: the server stamps `created_at` itself, so two rows in one
 *  second or one millisecond with chosen fractions can only be fixtured on the row. */
export async function setCreatedAt(
  table: "comments" | "messages",
  id: string,
  iso: string
): Promise<void> {
  await sql(
    `UPDATE ${table} SET created_at = ${sqlLiteral(iso)}::timestamptz WHERE id = ${sqlLiteral(id)}::uuid`
  );
}

/** Stamps a verified service token's subject on a seeded comment's author. The API seeder posts
 *  its actor under the shared token and the server drops a body-supplied `service`, so the only
 *  way to fixture a service-authored write is the `comments.author` jsonb itself. */
export async function setCommentAuthorService(commentId: string, service: string): Promise<void> {
  await sql(
    `UPDATE comments SET author = author || jsonb_build_object('service', ${sqlLiteral(service)}) WHERE id = ${sqlLiteral(commentId)}::uuid`
  );
}

/** Marks a newly created fixture issue as pre-creator metadata. */
export async function clearIssueCreator(issueKey: string): Promise<void> {
  await sql(`UPDATE issues SET created_by = 'null'::jsonb WHERE key = ${sqlLiteral(issueKey)}`);
}

/** The table `retireTheServedBuild` and `retireTheStoppedBuild` keep the dashboard_builds values
 *  they change in until a reset puts them back (`restoreRetiredBuildsBlock`): each kept build's
 *  entry chunk, first start, last start and last time live. A table in the stack's database rather
 *  than values in the row's memory, so a row that times out, or whose worker dies, before its
 *  `finally` still leaves them where the next row's reset reads them, in whichever worker it runs;
 *  and a build is written into it only when it is not there yet, so a retry that retires the build
 *  again keeps the values the build had before the first retire, not the retired ones. */
const retiredBuildsTable = "e2e_retired_builds";

/** How long a registry row counts as live after its last heartbeat, in seconds: a copy of
 *  `processes.LiveWindow` (packages/envoy/internal/dispatch/processes/processes.go), which the
 *  servers read. */
export const liveWindowSeconds = 15;

/** The builds the live server processes serve, as `LiveDashboardBuilds` reads them
 *  (`api/dashboard_builds.go`): the dashboard build of each registry row whose heartbeat is inside
 *  the registry's live window. */
const liveBuilds = `SELECT dashboard_build FROM server_processes
          WHERE heartbeat_at > now() - interval '${liveWindowSeconds} seconds' AND dashboard_build <> ''`;

/** PL/pgSQL that keeps, in `retiredBuildsTable`, the values of each dashboard_builds row that
 *  `which` selects and the table does not hold yet, making the table where there is none. */
function keepBuilds(which: string): string {
  const columns = "build, entry, first_started_at, last_started_at, last_live_at";
  return `
      IF to_regclass('public.${retiredBuildsTable}') IS NULL THEN
        CREATE TABLE ${retiredBuildsTable} AS SELECT ${columns} FROM dashboard_builds WITH NO DATA;
      END IF;
      INSERT INTO ${retiredBuildsTable}
        SELECT ${columns} FROM dashboard_builds
        WHERE (${which}) AND build NOT IN (SELECT build FROM ${retiredBuildsTable});`;
}

/** PL/pgSQL that puts back every dashboard_builds value a retire changed and drops the table that
 *  kept them, where there is one. A last start or a last time live written since the retire is
 *  newer than the one kept, and stays: a process started again writes its build's last start, a
 *  process that stopped its last time live, and neither ever moves back. Every reset runs it
 *  (`resetDatabaseOnce`), and a row that retired a build runs it again in its `finally`
 *  (`restoreRetiredBuilds`). */
const restoreRetiredBuildsBlock = `
        IF to_regclass('public.${retiredBuildsTable}') IS NOT NULL THEN
          UPDATE dashboard_builds b SET entry = kept.entry, first_started_at = kept.first_started_at,
              last_started_at = greatest(b.last_started_at, kept.last_started_at),
              last_live_at = greatest(b.last_live_at, kept.last_live_at)
            FROM ${retiredBuildsTable} kept WHERE b.build = kept.build;
          DROP TABLE ${retiredBuildsTable};
        END IF;`;

/**
 * Retires the build this stack serves for every page that opens a live socket after it: the
 * dashboard_builds row of each build a live process serves names another entry chunk and a first
 * start two hours ago, which, with no other build served in the hour, is a retired build to
 * Dispatch (`retiredBuild`, `api/dashboard_builds.go`). The values it changes are kept first, in a
 * table no reset empties, and the next reset puts them back whatever became of the row that
 * retired the build (`retiredBuildsTable`). Answers how many builds it retired.
 */
export async function retireTheServedBuild(): Promise<number> {
  await sql(`DO $$
    BEGIN
      ${keepBuilds(`build IN (${liveBuilds})`)}
      UPDATE dashboard_builds b
        SET entry = '/assets/index-retired-by-e2e.js', first_started_at = now() - interval '2 hours'
        FROM ${retiredBuildsTable} kept WHERE b.build = kept.build;
    END
  $$`);
  return Number(await sql(`SELECT count(*) FROM ${retiredBuildsTable}`));
}

/**
 * Retires every build but the one the live server processes serve, for every page of another
 * build that opens a live socket after it: the fleet then reads as though it had served that one
 * build alone for two hours, as it does once a deploy has ended and the tabs of the build it
 * replaced are still open. It is the retire of a row that stopped every process of the other build
 * (`stopProcess`, e2e/process-control.ts): a process that drains deletes its registry row as it
 * exits, which stamps its build's last time live (migration 20261130115613). The live build keeps
 * its entry chunk and first started two hours before it did, and every other build was last
 * started and last live two hours before it was, so a page that names another build's entry
 * chunk is a page of a retired build to Dispatch (`retiredBuild`, `api/dashboard_builds.go`).
 * Every row it changes is kept first, as `retireTheServedBuild` keeps its own, and the next reset
 * puts them back. It then reads the live registry, and refuses, naming what it read, a registry
 * whose live rows name no build or more than one, and a registry row of another build whose
 * heartbeat is within the hour, which keeps that build served whatever its stamps say. Answers
 * the entry chunk of the one build the live registry names.
 */
export async function retireTheStoppedBuild(): Promise<string> {
  await sql(`DO $$
    BEGIN
      ${keepBuilds("true")}
      UPDATE dashboard_builds SET first_started_at = first_started_at - interval '2 hours'
        WHERE build IN (${liveBuilds});
      UPDATE dashboard_builds
        SET last_started_at = last_started_at - interval '2 hours',
          last_live_at = last_live_at - interval '2 hours'
        WHERE build NOT IN (${liveBuilds});
    END
  $$`);
  const live = (
    await sql(`SELECT coalesce(b.entry, 'build ' || p.dashboard_build || ', which has no row')
      FROM (SELECT DISTINCT dashboard_build FROM server_processes
        WHERE dashboard_build IN (${liveBuilds})) p
      LEFT JOIN dashboard_builds b ON b.build = p.dashboard_build ORDER BY 1`)
  )
    .split("\n")
    .filter((line) => line !== "");
  const [entry] = live;
  if (live.length !== 1 || entry === undefined) {
    throw new Error(
      `the live registry names ${live.length} builds (${live.join(", ") || "none"}), not one, so ` +
        "no build is retired by the fleet serving one build alone"
    );
  }
  const servedWithinTheHour = await sql(`SELECT string_agg(DISTINCT coalesce(b.entry,
        'build ' || p.dashboard_build), ', ')
      FROM server_processes p LEFT JOIN dashboard_builds b ON b.build = p.dashboard_build
      WHERE p.dashboard_build <> '' AND p.dashboard_build NOT IN (${liveBuilds})
        AND p.heartbeat_at >= now() - interval '1 hour'`);
  if (servedWithinTheHour !== "") {
    throw new Error(
      `a registry row of ${servedWithinTheHour} has a heartbeat within the hour, so Dispatch ` +
        "still counts that build as served: its process exited without deleting its row"
    );
  }
  return entry;
}

/** Puts back what `retireTheServedBuild` or `retireTheStoppedBuild` changed, as the next reset
 *  would. */
export async function restoreRetiredBuilds(): Promise<void> {
  await sql(`DO $$ BEGIN ${restoreRetiredBuildsBlock} END $$`);
}

// The reset's delete locks its tables one at a time, in its own order, waiting for each while it
// holds the ones before it. A transaction that reads two of those tables in another order can
// close a cycle with it (the Inbox reads asks before comments, the sidebar issues before
// user_issue_state), and PostgreSQL breaks the cycle by aborting one side: the reset, or a server
// request or sweep. Such a transaction can start at any moment: a page an earlier scenario left
// open refetches whenever the live stream tells it to, and the server runs its own sweeps on
// timers. So before the delete, the reset takes ACCESS EXCLUSIVE on every table it empties: each
// ordinary table of the `public` schema that `keptTables` does not name, which the block reads
// from pg_class at the moment it runs, and the store's two (`storeDeletes`), which it empties in
// part; and beside them on each kept table whose row it writes back (`rewrites`). It never waits
// while it holds one of those locks. Each try takes them all with NOWAIT.
// When one is held, the try lets go of every lock it took and names that table's holders, and the
// next try first waits for that one table while it holds none, so the wait cannot close a cycle.
// Once it holds them all, nothing else touches those tables until the block commits; the reset's
// other locks are on the tables' own sequences, which only an insert into one of those tables
// advances. The wait has no bound of its own (`lock_timeout` 0 for the block): a table that is
// never let go ends the row at the row's own deadline, and the line naming its holders is the
// reset's last.
//
// A reset its row gave up on is still running (dispatch://INFRA-3149, run 46190736647). At the
// row's deadline Playwright ends the worker, psql goes with it (the exit handler in e2e/psql.ts),
// and PostgreSQL does not see a client that left while one of its statements runs, so that
// statement - the reset's own DO block - runs on, holding every table it locked, and the next
// row's reset meets those locks. So each reset first ends every other backend of its database
// that a harness psql opened (`harnessApplicationName`, e2e/psql.ts): a worker runs one row at a
// time and the reset is its row's first statement, so each such backend is one an earlier row left
// running. A backend under any other name - the Dispatch server's, a person's session - is not
// the reset's to end. A terminate returns once its signal is sent, before the backend has ended.
// The lock loop after it is what waits for it: a backend lets go of its locks only as it ends, so
// a try that meets one of them waits for that table, and holds none while it does. This is the
// one account of the abandoned reset; e2e/psql.ts, e2e/no-browser-rows.ts and the row that stands
// one up, e2e/reset.e2e.ts, point here.
//
// The deletes check foreign keys one row at a time: each row the graph_nodes delete takes is
// looked up in document_blocks, block_refs and comments, one query per row and key. A session
// plans such a query and, from its sixth run, keeps one generic plan for it until something
// invalidates that plan, such as an ANALYZE of the table the query reads. A worker's psql is one
// session for the whole run, so the plan it keeps was made at an earlier reset, when those tables
// held a few rows and a sequential scan was the cheaper plan. The reset after the largest copy
// (e2e/issue-page-n-header.e2e.ts, 45,738 blocks) then reads all of document_blocks once for each
// of the copy's nodes, unless autovacuum has analyzed the table since the copy was written. So the
// block first discards the plans the session keeps (DISCARD PLANS), and each check is planned
// again for the tables as the reset finds them.
//
// The block keeps a record of itself, which nothing but the shard record reads back
// (.github/scripts/dispatch-browser-shard-record.sh). Each phase ends with a line of its own,
// `reset: <phase> …`, with the phase's time, and the first names how many rows each table it
// empties held at its start; a login that may not load auto_explain (below) adds one more, `reset:
// no statement plans: …`. Those lines are raised at LOG, which the server writes to its log (a
// stack's `postgres.log`, which the shard record keeps) at the default `log_min_messages` and does
// not send to psql at the default `client_min_messages`, so the job's log stays lean. The server
// would also write the whole block after each of them, as the `STATEMENT:` of a message it ranks
// at `log_min_error_statement` (ERROR, by default) or above, which LOG is in its log's ranking; the
// block sets that to PANIC for its own transaction where the login may (the harness's own Postgres
// signs in as its superuser), and a login that may not keeps the copies. The lines a reader of a
// row that hangs in its reset needs - the backends it ended or may not end, the table it waits for
// and who holds it - are raised at WARNING, which the server writes to its log and sends to psql as
// it is raised, and e2e/psql.ts copies to the worker's stderr. Where the login may load
// auto_explain, the block loads it, and a statement of the block that runs longer than
// `slowStatementMs` writes its plan, with each trigger's time and calls, into the server's log.

/** How long a statement of the reset runs before auto_explain writes its plan into the server's
 *  log: well past what the statements of a reset after an ordinary row take, which is tens of
 *  milliseconds for the whole block, so only a slow statement is written. A record's threshold,
 *  not a wait: nothing waits for it and no verdict reads it. */
const slowStatementMs = 1000;

/** The elapsed milliseconds since `phase_start`, in the block's own SQL. */
const elapsedMs = "round(1000 * extract(epoch FROM clock_timestamp() - phase_start))";

// One statement: a DO block is a transaction of its own, so the inserts that end it are the ones
// the delete's own transaction makes, and the reset pays psql one round trip rather than the five
// a BEGIN, the block, each insert and a COMMIT paid.
async function resetDatabaseOnce(): Promise<void> {
  await sql(
    `DO $$
      DECLARE
        targets regclass[];
        locked regclass[];
        target regclass;
        logging regclass[];
        refilled boolean;
        emptied regclass[] := '{}';
        passes int := 0;
        deletes text[];
        sequence_name text;
        holds_rows boolean;
        held bigint;
        counts text[] := '{}';
        contended regclass;
        holders text;
        missing text[];
        others int[];
        other int;
        ended int[] := '{}';
        tries int := 0;
        restarted int := 0;
        reset_start timestamptz := clock_timestamp();
        phase_start timestamptz := clock_timestamp();
      BEGIN
        -- No copy of this block after each of its LOG lines (the comment above this function).
        -- set_config's third argument makes the setting this transaction's alone, and the block
        -- is one transaction, so the next statement on the session logs as it did before.
        BEGIN
          PERFORM set_config('log_min_error_statement', 'panic', true);
        EXCEPTION WHEN insufficient_privilege THEN
          NULL;
        END;
        -- No wait of this block has a bound of its own, whatever the session set.
        PERFORM set_config('lock_timeout', '0', true);
        -- The foreign-key checks below are planned for the tables as they are now, not run on a
        -- plan an earlier reset left in this session (the comment above this function).
        EXECUTE 'DISCARD PLANS';
        BEGIN
          EXECUTE 'LOAD ''auto_explain''';
          PERFORM set_config('auto_explain.log_min_duration', '${slowStatementMs}', true);
          PERFORM set_config('auto_explain.log_nested_statements', 'on', true);
          PERFORM set_config('auto_explain.log_analyze', 'on', true);
          PERFORM set_config('auto_explain.log_triggers', 'on', true);
        EXCEPTION WHEN insufficient_privilege OR undefined_file THEN
          RAISE LOG 'reset: no statement plans: %', SQLERRM;
        END;
        -- The backends an earlier row left running (the comment above this function).
        SELECT coalesce(array_agg(pid), '{}') INTO others FROM pg_stat_activity
          WHERE datname = current_database() AND pid <> pg_backend_pid()
            AND application_name = ${sqlLiteral(harnessApplicationName)};
        FOREACH other IN ARRAY others LOOP
          BEGIN
            -- False for a pid that ended on its own before the terminate reached it.
            IF pg_terminate_backend(other) THEN
              ended := ended || other;
            END IF;
          EXCEPTION WHEN insufficient_privilege THEN
            -- Another login's backend under this name: the lock loop names it if it holds a table.
            RAISE WARNING 'reset: may not end the backend %: %', other, SQLERRM;
          END;
        END LOOP;
        IF cardinality(ended) > 0 THEN
          RAISE WARNING 'reset: ended the backends % an earlier row left running', ended;
        END IF;
        -- A kept name that no table of this schema carries excuses nothing, and the migration
        -- that renamed or dropped the table would leave the name here unread. The list is
        -- checked against the schema instead, so such a name fails the reset and names itself.
        SELECT array_agg(name ORDER BY name) INTO missing
          FROM unnest(ARRAY[${keptTableList}]::text[])
            AS kept(name)
          WHERE to_regclass('public.' || quote_ident(name)) IS NULL;
        IF missing IS NOT NULL THEN
          RAISE EXCEPTION 'the reset keeps tables this schema has not got: %', missing;
        END IF;
        -- Every ordinary table of the public schema but those and the store's own two, in a fixed
        -- order, which is the order the locks below are taken in. A table a later migration adds
        -- is a target the day it exists, with nobody naming it here.
        SELECT array_agg(c.oid::regclass ORDER BY c.relname) INTO targets
          FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
          WHERE n.nspname = 'public' AND c.relkind = 'r'
            AND c.relname <> ALL (ARRAY[${keptTableList}, ${storeTableList}]::text[]);
        -- Every table this block empties, which is the targets plus the store's own two, and every
        -- table whose row it writes back: the locks cover what the scoped deletes and the
        -- write-backs below touch as well, so nothing writes a node or a tuple between the
        -- projection's delete and theirs, and no pass reads a cursor between the log's delete and
        -- its write-back.
        locked := targets || ARRAY[${storeTableList}, ${rewriteTableList}]::regclass[];
        LOOP
          tries := tries + 1;
          -- A failed try rolls back this block, releasing every lock it took.
          BEGIN
            IF contended IS NOT NULL THEN
              -- PostgreSQL checks a wait for a deadlock after deadlock_timeout (1 s by default);
              -- this wait holds none of the tables' locks, so no cycle can run through it.
              EXECUTE format('LOCK TABLE %s IN ACCESS EXCLUSIVE MODE', contended);
            END IF;
            FOREACH target IN ARRAY locked LOOP
              EXECUTE format('LOCK TABLE %s IN ACCESS EXCLUSIVE MODE NOWAIT', target);
            END LOOP;
            EXIT;
          EXCEPTION WHEN lock_not_available THEN
            contended := target;
          END;
          -- Every lock mode conflicts with ACCESS EXCLUSIVE, so each granted lock on the table this
          -- try met is one that blocked it. A relation's oid names it within its database alone.
          SELECT string_agg(DISTINCT format('%s (%s, %s, pid %s, %s)',
                   left(regexp_replace(a.query, '\\s+', ' ', 'g'), 120), l.mode, a.state, a.pid,
                   coalesce(nullif(a.application_name, ''), 'no application name')), '; ')
            INTO holders
            FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
            WHERE l.granted AND l.pid <> pg_backend_pid() AND l.relation = contended
              AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database());
          RAISE WARNING 'reset: waiting for % to lock it; held by: %', contended,
            coalesce(holders, 'a transaction that ended before this read');
        END LOOP;
        RAISE LOG 'reset: lock % ms, % tries', ${elapsedMs}, tries;
        phase_start := clock_timestamp();
        -- Unlike TRUNCATE, a DELETE fires the delete triggers, and some of them write another
        -- table as the row goes: the delivery tables log their own deletions into
        -- delivery_changes, a delete of a text's references or blocks owes refs_forms_owed its
        -- source, a delete of an issue, a text or a document queues search_items_queue and
        -- search_term_queue, and a delete of a counted row writes its minus count into
        -- search_coverage_deltas. So a pass that emptied a table whose deletion fires one
        -- (pg_trigger's tgtype bit 8) probes again. Of those tables only refs_forms_owed has such
        -- a trigger (refs_forms_owed_decisions_relay, migration 20261126040100), and its relay
        -- writes refs_decisions_forms_owed only for a source that still exists, so once the
        -- sources are gone a later pass empties what it wrote and the passes end. A deferred
        -- trigger writes later, at the block's commit, after every pass, so no pass sees what it
        -- writes: events_issue_sessions_deleted (20261204124951) recomputes the issue_sessions row
        -- of each session event a pass deleted, and with no event of that issue and session left
        -- it deletes the row, so issue_sessions is as empty at the commit as the passes left it.
        -- Its table, events, still counts as one whose deletion fires a trigger, so a reset that
        -- empties events probes a second time. comments_watermark (20261106020619) is deferred
        -- too, and writes again the counter of each comment list a pass deleted a comment of
        -- (comment_watermarks, in the comment under keptTables).
        SELECT coalesce(array_agg(DISTINCT t.tgrelid::regclass), '{}') INTO logging
          FROM pg_trigger t
          WHERE t.tgrelid = ANY (targets::oid[]) AND NOT t.tgisinternal AND (t.tgtype & 8) <> 0;
        LOOP
          -- Almost every scenario dirties a handful of those tables, and emptying the ones
          -- that hold no rows is most of what the old TRUNCATE of all of them cost. Each table is
          -- probed instead, and only the ones holding rows are emptied; on the first pass each of
          -- those is counted as well, for the record.
          deletes := '{}';
          refilled := false;
          FOREACH target IN ARRAY targets LOOP
            EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s)', target) INTO holds_rows;
            IF holds_rows THEN
              IF passes = 0 THEN
                EXECUTE format('SELECT count(*) FROM %s', target) INTO held;
                counts := counts || format('%s=%s', target, held);
              END IF;
              emptied := emptied || target;
              deletes := deletes || format('d%s AS (DELETE FROM %s)', cardinality(deletes), target);
              refilled := refilled OR target = ANY (logging);
            END IF;
          END LOOP;
          IF passes = 0 THEN
${storeDeletes
  .map(
    (entry) =>
      `            SELECT count(*) INTO held FROM ${entry.rows};\n            counts := counts || format('%s=%s', ${sqlLiteral(entry.table)}, held);`
  )
  .join("\n")}
            RAISE LOG 'reset: probe % ms; rows at the start: %', ${elapsedMs},
              coalesce(nullif(array_to_string(counts, ' '), ''), 'none');
            phase_start := clock_timestamp();
          END IF;
          EXIT WHEN cardinality(deletes) = 0;
          -- One statement, because this schema's foreign keys that are neither CASCADE nor SET
          -- NULL are NO ACTION (none is RESTRICT), and a NO ACTION reference is checked at the
          -- end of the statement: every delete is done by then, so no order among them is needed
          -- and a referenced row emptied after its referrers is still fine. Every CTE of a
          -- data-modifying WITH runs, whether the main query reads it or not.
          EXECUTE 'WITH ' || array_to_string(deletes, ', ') || ' SELECT 1';
          RAISE LOG 'reset: delete pass % % ms, % tables', passes + 1, ${elapsedMs},
            cardinality(deletes);
          phase_start := clock_timestamp();
          EXIT WHEN NOT refilled;
          passes := passes + 1;
          IF passes > 3 THEN
            RAISE EXCEPTION 'tables still held rows after % delete passes: %', passes, deletes;
          END IF;
        END LOOP;
        -- The store, after the projections it holds: a node may go only once the rows whose
        -- foreign key names it are gone, which the loop above did. Each delete keeps the rows
        -- the schema migration seeded and takes every row a scenario wrote.
${storeDeletes
  .map(
    (entry) =>
      `        DELETE FROM ${entry.rows};\n        RAISE LOG 'reset: ${entry.table} % ms', ${elapsedMs};\n        phase_start := clock_timestamp();`
  )
  .join("\n")}
${rewrites
  .map(
    (entry) =>
      `        UPDATE ${entry.table} SET ${entry.set};\n        RAISE LOG 'reset: ${entry.table} % ms', ${elapsedMs};\n        phase_start := clock_timestamp();`
  )
  .join("\n")}
        -- What RESTART IDENTITY did, for the tables that were emptied: the sequences their own
        -- columns own (pg_depend's 'a' for a serial, 'i' for an identity column). A DELETE leaves
        -- them where they stood, and the next insert would then collide with a row a trigger
        -- logged under a seq this reset gave back (delivery_changes), so this is not optional.
        FOR sequence_name IN
          SELECT DISTINCT s.oid::regclass::text
            FROM pg_class s
            JOIN pg_depend d ON d.classid = 'pg_class'::regclass AND d.objid = s.oid
              AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a', 'i')
            WHERE s.relkind = 'S' AND d.refobjid = ANY (emptied::oid[])
        LOOP
          EXECUTE format('ALTER SEQUENCE %s RESTART', sequence_name);
          restarted := restarted + 1;
        END LOOP;
        RAISE LOG 'reset: sequences % ms, % restarted', ${elapsedMs}, restarted;
        phase_start := clock_timestamp();
        -- The people the scenarios act as, as if each had signed in: the only assignable names.
        INSERT INTO people (email) VALUES ${resetLogins.map((login) => `(${sqlLiteral(login)})`).join(", ")};
        -- And the session a sign-in of each would have created (PgSessionStore.EnsureSession
        -- inserts the row, whose generation column defaults to 0, and only RevokeSessions
        -- advances it), at that same generation 0. The delete above took every \`user_sessions\`
        -- row with it, and the server admits a cookie only at its login's current generation
        -- (identity.CookieIdentity.Login), so without this row a cookie minted before the reset
        -- would meet none and be refused; with it, the cookie e2e/api.ts kept for alice or bob
        -- authenticates again and this scenario pays no sign-in for them (forgetSessions).
        INSERT INTO user_sessions (login, generation) VALUES ${resetLogins
          .map((login) => `(${sqlLiteral(login)}, 0)`)
          .join(", ")};
        -- The builds, as they were before a row retired one (retireTheServedBuild,
        -- retireTheStoppedBuild): this is what puts them back after a row that never reached its
        -- own finally.
        ${restoreRetiredBuildsBlock}
        -- The reset's last line, one per reset that ended, which
        -- .github/scripts/dispatch-browser-shard-record.sh reads: it counts the server's own LOG
        -- lines of these words as the resets and orders them by the block's time, so a change of
        -- the words is a change of that script. (This comment does not spell the line the script
        -- matches, so a copy of the block the server writes cannot match it either.)
        RAISE LOG 'reset: people and sessions % ms; the block % ms', ${elapsedMs},
          round(1000 * extract(epoch FROM clock_timestamp() - reset_start));
      END
    $$`
  );
}

/**
 * Empties every table, after the server has closed every live document and finished the
 * settlements in flight, so the documents the previous scenario had open finish writing before
 * the delete rather than failing against the emptied tables after it. The delete cannot
 * deadlock with whatever else still reaches the database (the comment above resetDatabaseOnce).
 * It also clears the fake Envoy, whose
 * process-local subscriptions outlive an emptied database and otherwise match recycled issue keys,
 * the fake broker, whose seeded credential requests would otherwise reach every later row's
 * Inbox, the fake GitHub, whose installations would otherwise let a later row's reconcile
 * succeed against repositories it never seeded, and the fake embedder, whose counted calls and
 * seeded markers belong to the row that made them; those resets wait on nothing in the database,
 * so they run beside the quiesce and delete, which keep their order. All settle before this
 * returns, a failed one included, so a reset that fails never leaves another running into the
 * next test's.
 * The delete takes `user_sessions` with it and the inserts above put alice's and bob's rows back
 * at generation 0, so their cookies authenticate again and e2e/api.ts keeps those two
 * (`forgetSessions`, which also forgets every other login's and every browser sign-in since the
 * last reset); a context signing in as one of them carries the kept cookie instead of minting
 * (e2e/users.ts).
 *
 * The two sides are the timing fixture's parts `reset-sql` and `reset-fakes` (e2e/measure.ts):
 * the fakes are one part, settled together so one failing still lets the others finish.
 */
export async function resetDatabase(): Promise<void> {
  // In two-process mode a failed row or killed worker can leave one Dispatch process stopped or
  // serving an override web dist, so restore both before quiescing documents across them.
  if (
    harnessProcessCount === 2 &&
    !(process.env.DISPATCH_E2E_REUSE_SERVERS === "1" && controlPort() === undefined)
  ) {
    await restoreProcesses();
  }
  const resets = await Promise.allSettled([
    measured("reset-sql", () => quiesceDocuments().then(resetDatabaseOnce)),
    measured("reset-fakes", async () => {
      const fakes = await Promise.allSettled([
        resetFakeEnvoy(),
        resetFakeBroker(),
        resetFakeGithub(),
        resetFakeEmbedder(),
      ]);
      for (const fake of fakes) if (fake.status === "rejected") throw fake.reason;
    }),
  ]);
  for (const reset of resets) if (reset.status === "rejected") throw reset.reason;
  forgetSessions();
}
