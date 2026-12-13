import { resetFakeEnvoy } from "./agents";
import { forgetSessions, quiesceDocuments, resetLogins } from "./api";
import { resetFakeBroker } from "./fake-broker-helpers";
import { resetFakeEmbedder } from "./fake-embedder-helpers";
import { resetFakeGithub } from "./fake-github-helpers";
import { resetFakeModel } from "./fake-model-helpers";
import { harnessProcessCount } from "./harness-processes";
import { measured } from "./measure";
import { controlPort, restoreProcesses } from "./process-control";
import { harnessApplicationName, sql } from "./psql";

// What the reset empties is read from the schema: every ordinary or partitioned table of `public`
// except the ones `keptTables` names. A table a later migration adds is emptied between
// scenarios with nobody writing it down here.
//
// Nothing has to be named here for the reset to reach a table, and the control that holds this
// is `e2e/reset-unnamed-table.e2e.ts`: its row writes into a table nothing here names, runs the
// reset, and reads that table back empty.

/** The tables the reset must not empty, each beside the reason it stays.
 *
 *  Everything else in `public` is emptied, so an entry here is a judgement a later reader must
 *  be able to check: it says what happens in the world when the reset takes this table's rows,
 *  never that keeping them is safer.
 *
 *  Some of the cursors, horizons and backfill markers a sweep writes, and no scenario seeds, are
 *  entries here, each for what its own absence does to the code that reads it. The comment under
 *  this list says what the reset does to the others.
 *
 *  An entry's `writeBack`, where it has one, is the SET clause the reset writes the table's kept
 *  row back with (`rewrites`). */
const keptTables: readonly { table: string; why: string; writeBack?: string }[] = [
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
    table: "server_process_excerpts_owed_by_document",
    why: "Each live process registers at boot that it reads document excerpt debts from reference_excerpt_owed (migration 20261205112557). Emptying its registration would make it read as an older build and make each owed version clear every mention row too (internal/dispatch/processes).",
  },
  {
    table: "server_process_keyword_spec_vectors",
    why: "Each live process registers at boot how it reads issue versions in the keyword table (migration 20261202072449). Emptying its registration would make it read as an older build and leave the keyword pass unable to narrow its work (internal/dispatch/processes).",
  },
  {
    table: "server_process_mergeable_barriers",
    why: "Each live print server process's mergeability cutoff (migration 20261210080924), written with its server_processes row at boot and kept with it (internal/dispatch/processes).",
  },
  {
    table: "server_build_announcements",
    why: "Each build the fleet has announced as `server.started` (migration 0135), one row each time the commit every live process serves changes. Every 5 s a process reads the latest row, and where every live process serves one stamped commit that row does not name, it inserts a row for that commit, which a process with a bus publishes (startup/started.go, Announcer.announce). So a reset that emptied it would have the fleet announce the build it already serves again, under a seq the reset restarted, and publish it again in a bus run.",
  },
  {
    table: "duty_holds",
    why: "The leases the running processes hold now. A renewal that reaches no row tells its holder that another process took the lease, and the holder stops the loop that lease guards (duty/hold.go, TryHold). A stack of this suite takes no lease while the fake Envoy stands in for NATS - no row in 40 samples through a whole run - so emptying this table costs nothing on almost every reset and a stopped sweep on the one where a process does hold one.",
  },
  {
    table: "outbox_kept_expiry_cursor",
    why: "The stream sequence of the last kept-copy expiry notice the outbox read, and the identity of the stream it counts in (migration 20261124134448). The stream is the bus's, which a bus run keeps across every reset (e2e/harness-bus.ts). With no row the outbox reads that stream from its first notice again (outbox.keptExpiryStart), and the check that a notice repeats one already recorded reads outbox_role_copy_expiries, which the reset empties, so each notice the stream holds is recorded again, against the event the restarted log holds under the notice's event id wherever that event was routed to the notice's role (recordKeptExpiry, recordExpiry).",
  },
  {
    table: "block_index_event_cursors",
    why: "Each build's persisted block-index cursor must survive until the index detects the event log reset under it. Without the row, cursor initialization starts at a proven horizon and can skip events written after the reset (internal/dispatch/docs/block_index_roll.go).",
  },
  {
    table: "search_coverage_filled",
    why: "The one row the fill of the search coverage counts inserts when it ends (migration 20261124011834 inserts none). The counts loop runs that fill only at a process's start, where the table holds no row (embedqueue/counts.go, fillUnlessFilled), and GET /api/v1/search/coverage answers 503 SEARCH_COVERAGE_NOT_FILLED while it holds none, so a reset that emptied it would leave that route refusing until each process started again. The counts the row marks filled are emptied beside it, with every item they count, so an empty count is the count of what the database then holds.",
  },
  // The rows below are each a migration's own: the migration inserts it once, when it runs,
  // nothing inserts it again, and each is read as exactly one row. The suite measured what
  // emptying them costs: with document_search_backfill emptied, the next server to boot logged
  // "read the document_search fill's progress: no rows in result set" and exited 1, and the
  // harness refused to start at all. The others are read the same way.
  // `e2e/reset-kept-rows.e2e.ts` checks that the reset keeps each of these rows, and a new row of
  // this kind goes into its `oneRowTables` too.
  {
    table: "document_search_backfill",
    why: "The one row that says how far the fill of document_search for documents stored before that release has got (migration 20261101182501). A process reads `select done from document_search_backfill` at boot, over one row, and a boot that finds none logs the read's error and exits 1: measured, the harness could then start no stack at all.",
  },
  {
    table: "embeddings_project_key_backfill",
    why: "The same shape for the project key each embedding carries (migration 20261109120100): the fill reads `select kind, id from embeddings_project_key_backfill for update`, over the one row the migration inserted, and nothing inserts it again.",
  },
  {
    table: "search_items_fill",
    why: "The one row that says how far the fill of search_items for the items stored before that release has got (migration 20261201082431). A process's fill reads `select done from search_items_fill` and `select kind, id, done from search_items_fill`, each over one row, and nothing inserts it again: a fill that finds no row logs that it has no record to keep its place in, and that process never fills (store.ErrSearchItemsFillGone, api.runLeasedFill).",
  },
  {
    table: "priority_members_fill",
    why: "The one row that says how far the boot fill of priority_members for the issues stored before that release has got (migration 20261203101734). A process reads it as one row, `select done from priority_members_fill` and the fill's `select cursor, done from priority_members_fill for update`, and nothing inserts it again: with no row, every priorities read of a process that has not already read the fill done walks the issues instead of priority_members for the rest of that process's life, and a process that boots after such a reset never fills the table, since its fill finds no progress row and stops (store.ErrPriorityMembersProgressGone).",
  },
  {
    table: "priority_members_fields_fill",
    why: "The one row that says how far the boot fill of the issue fields priority_members stores has got (migration 20261206010102), a record apart from priority_members_fill's. A process reads it as one row, `select done from priority_members_fields_fill` and the fill's `select cursor, done from priority_members_fields_fill for update` (store.CursorFill), and nothing inserts it again: with no row, every priorities read of a process that has not already read the fill done takes those fields from issues rather than from priority_members for the rest of that process's life (api.priorityMembersFieldsFilled), and a process that boots after such a reset never fills them, since its fill finds no progress row and stops (store.ErrPriorityMembersFieldsProgressGone). Its done stays true of what the reset leaves: the fields are on the priority_members rows, which the reset empties, and every row written after it takes its issue's fields (migrations 20261206010100 and 20261206010101).",
  },
  {
    table: "priority_members_order_fill",
    why: "The migration inserts the one progress row of the priority-member order fill. Nothing recreates it after a reset, so deleting it would stop the fill and leave readers on their slow path (internal/dispatch/api/leased_fill.go).",
  },
  {
    table: "issue_resolved_fill",
    why: "The one row that says how far the boot fill of issue_resolved has got (migration 20261205103102), read the same way: `select done from issue_resolved_fill` and the fill's `select cursor, done from issue_resolved_fill for update`, over one row that nothing inserts again. With no row, every listing that names an `advances` key, in a process that has not already read the fill done, climbs each row's parent chain for its repository, priority and component owner rather than reading them from issue_resolved, for the rest of that process's life (api.issueResolvedFilled, listingSource), and a process that boots after such a reset never fills the table, since its fill finds no progress row and stops (store.ErrIssueResolvedProgressGone). Its done stays true of what the reset leaves: issue_resolved's rows go with their issues (`on delete cascade`), and the triggers of migrations 20261205103100 and 20261205103101 write the row of every issue written after it.",
  },
  {
    table: "suggestion_outcome_cursor",
    why: "The one row holding the highest event id the suggestion sweep has judged by (migration 0154), which each page of that sweep reads as `select event_id from suggestion_outcome_cursor for update`. With no row that read fails, and every pass of the sweep fails with it and judges no suggestion (api.judgeSuggestionPage). A pass reads only the events above that id, and the reset restarts the event log under it, so a cursor left where an earlier scenario moved it would pass over every event of the next one below that id: the reset keeps the row and writes it back to the null the migration seeded (`rewrites`).",
    writeBack: "event_id = NULL",
  },
  {
    table: "embeddings_rate_limit",
    why: "The one row the embedder calls draw their tokens from (migration 0078, 200,000 at the start). The draw is an update of that row returning what it took, so with the row gone it takes nothing and every embedding waits for a refill that no row records.",
  },
  {
    table: "word_records_cursor",
    why: "The reader's words job's cursor (migration 20261119050003_word_questions) is the migration's one row, and no server of this harness runs the job to recreate it.",
  },
  // The question-map revisions (migration 20261203165018). A key's revision is the sum of the
  // weights of its rows, 0 where it has none, and it only rises, also when a key is deleted and
  // taken again, since no row is deleted but by a bump's fold. A live process's parsed-block cache
  // and a reader's validator (a question-map poll, GET /api/v1/references/questions, answers 304
  // from the revisions its tag names) cannot then mistake a new row for the old row under one key.
  // The reset restarts the keys a scenario writes, so a reset that emptied these tables would
  // start a reused key at 0 again, and a tag or a cache entry taken in an earlier scenario could
  // read the new key as unchanged.
  {
    table: "question_document_revisions",
    why: "A document's question-map revision: each write of its versions, its address, its ask blocks, the asks on its blocks and its node's visibility raises it. Kept so that it only rises across the reset (the comment above).",
  },
  {
    table: "question_owner_revisions",
    why: "The question-map revision of a source's owner, an issue or a document no issue owns. The issue keys a scenario writes are taken again by the next scenario once the reset restarts them, so a revision emptied here would start that key at 0 again (the comment above).",
  },
  {
    table: "question_project_revisions",
    why: "A project's question-map revision, raised by each write of its access rule. Scenarios take their project keys again after the reset, so it is kept for the same reason (the comment above).",
  },
  {
    table: "question_version_revisions",
    why: "One stored version's stamp, which the parsed-blocks cache of a question map reads, so that a number written again after its version's delete reads another stamp. Kept for the same reason (the comment above).",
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
//   Unlike the migration rows above, it is read as one row or none: the fill deletes it once it
//   is done, and an empty table owes no fill (store.FillSessionTitles), as that migration says of
//   this reset, which empties session_titles and events beside it.
// - eval_days_cursor, eval_days_walks and eval_rebuild_walks, the state of a day-row refresher of
//   the eval registry (migration 20261117100021): its positions in the delivery change log and in
//   the event log, and how far each of its walks, and each walk of its rebuilds, has built. And
//   eval_days_owed, the days a write of day rows left owing a rewrite (20261117100006). Every
//   server process runs that refresher (evals.Store.RunRefresher, which cmd/dispatch starts), so
//   the four can hold rows when the reset runs. Emptied, they leave the refresher's next pass to
//   start as on a fresh database (evals/refresher_work.go's page): it finds no cursor row, so its
//   cursors start at the heads of the change log and the event log, which the reset emptied
//   beside them, and no record of a walk, so every walk begins again from its first input day.
//
// The reset empties ci_reconcile_passes too, the record each CI reconcile pass leaves
// (cireconcile/passes.go): a pass inserts its row when it starts and updates it by the row's id
// when it ends. One lease keeps two passes from overlapping (duty.Exclusive, under which
// cmd/dispatch/main.go runs the pass), so a pass that started before a reset has ended before any
// pass takes an id the restarted sequence hands out again, and its update, which then finds no
// row, writes nothing.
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
// The delete leaves dead row versions behind, so the reset vacuums these tables after its
// transaction commits rather than leaving them to accumulate between scenarios.
//
// The lens catalogue stays too (migrations 20261123174710 and 20261123174720): each `lens_kind`
// node with its tuples, its `constrained_by` to its source among them, and each `constraint` node
// at the far end of one of those with its own tuples, so a driver finds the seeded kinds after a
// reset. A constraint under an issue, and a lens's `has_kind` into a kind, go with everything else.
//
// Each entry's `rows` is the one text of the rows the reset takes from its table, which the probe
// counts and the delete takes, so "rows at the start" counts exactly what the delete removes.
const catalogueSources =
  "(SELECT source.to_id FROM graph_tuples source WHERE source.from_kind = 'lens_kind'" +
  " AND source.kind = 'constrained_by' AND source.to_kind = 'constraint')";

const storeDeletes = [
  {
    table: "graph_tuples",
    keep: `from_kind IN ('supertag', 'attribute', 'lens_kind') OR (from_kind = 'constraint' AND from_id IN ${catalogueSources})`,
  },
  {
    table: "graph_nodes",
    keep: `kind IN ('supertag', 'attribute', 'lens_kind') OR (kind = 'constraint' AND id IN ${catalogueSources})`,
  },
].map(({ table, keep }) => ({ table, rows: `${table} WHERE NOT (${keep})` }));

// The kept rows the reset writes back to the value their migration seeded: the entries of
// `keptTables` that carry a `writeBack`, so the schema read leaves each table out of the targets
// and no delete takes the row the write-back writes. The comment above `resetDatabaseOnce` says
// why the lock the reset takes on each such table closes no cycle, and
// `e2e/reset-kept-rows.e2e.ts` moves the suggestion sweep's cursor to an event of its own and
// reads the write-back after the reset.
const rewrites = keptTables.flatMap(({ table, writeBack }) =>
  writeBack === undefined ? [] : [{ table, set: writeBack }]
);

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

// The kept tables whose row the reset writes back (`rewrites`) as one SQL list, which the reset
// locks after the targets and the store's own two.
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

// The reset and its coverage probe must agree about the schema tables the delete reaches.
const resetTargets = `
        SELECT c.oid::regclass AS rel
          FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
          WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
            AND c.relname <> ALL (ARRAY[${keptTableList}, ${storeTableList}, ${sqlLiteral(retiredBuildsTable)}]::text[])`;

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
// from pg_class at the moment it runs, less the one that keeps a retired build's values
// (`retiredBuildsTable`), and the store's two (`storeDeletes`), which it empties in part, and then
// the table of each kept row it writes back (`rewrites`). Each try takes them all with NOWAIT;
// when one is held, the try lets go of every lock it took and names that table's holders, and the
// next try first waits for that one table while it holds none, so that wait cannot close a cycle.
// Once it holds them all, nothing else touches those tables until the block commits. Its other
// locks are on the tables' own sequences, which only an insert into one of those tables advances,
// and those of the restore at its end (`restoreRetiredBuildsBlock`): the row locks of its update
// of `dashboard_builds`, and the lock of its drop of `retiredBuildsTable`. These are the two waits
// the block can make while it holds the tables. No cycle runs through them, because no transaction
// waits for one of the tables while it holds one of those locks. These are the writers of
// `dashboard_builds` rows:
//   - the dashboard's `Publish` and `Prune` (`dashboard/dashboard.go`);
//   - the statement trigger `server_processes_last_live` (migration 20261130115613), in each delete
//     of `server_processes`, which is a statement of its own (`processes/processes.go`, `Deregister`
//     and `prune`);
//   - this harness: `retireTheServedBuild`, `restoreRetiredBuilds` and the `finally` of
//     `e2e/reset-retired-build.e2e.ts`.
// Each of them reads and writes only `retiredBuildsTable` and the kept tables the block does not
// lock (every kept table but those of `rewrites`), except a publish whose
// row reads `owner_lock_protocol` 0, an earlier build's. Its BEFORE INSERT trigger
// `dashboard_builds_owner_lock_legacy_arrival` (migration 20261115200014), which runs the function
// `owner_lock_legacy_arrival`, takes the owner lock gate, a transaction advisory lock that the block
// never takes, and writes `owner_lock_legacy_mark`, which is one of the tables. The trigger runs
// before the insert takes its row lock, and after it the publish reads and writes only the
// dashboard's kept tables. So while the block holds the tables, such a publish waits before it
// holds a row lock.
// A publish that holds a row lock already holds that table, and the block waits for it while it
// holds none. Only this harness touches `retiredBuildsTable`, and the block first ends every other
// backend of the harness (below). The lock loop's wait has no bound of its own (`lock_timeout` 0
// for the block): a table that is never let go ends the row at the row's own deadline, and the line
// naming its holders is the reset's last.
//
// A reset its row gave up on can still be running. At the row's deadline Playwright ends the
// worker and psql goes with it (the exit handler in e2e/psql.ts). PostgreSQL need not notice the
// lost client while a statement runs, so the reset's DO block or its later VACUUM can run on,
// holding its table locks, and the next row's reset meets those locks. So each reset first ends
// every other backend of its database that a harness psql opened (`harnessApplicationName`,
// e2e/psql.ts): a worker runs one row at a time and the reset is its row's first statement, so each
// such backend is one an earlier row left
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
// The store deletes leave dead row versions until VACUUM can reclaim them. The block's ACCESS
// EXCLUSIVE locks exclude autovacuum, so the reset vacuums the two store tables after committing.
// VACUUM cannot run inside a transaction block, so it has its own SQL statement.
// It waits for ShareUpdateExclusiveLock rather than using SKIP_LOCKED: autovacuum takes that same
// conflicting lock, and skipping a table leaves its deleted row versions for the next reset.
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

// The deletes and inserts share one DO block, so they commit together in one psql request.
// The vacuum is a separate request after that transaction commits (sql, e2e/psql.ts).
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
        SELECT array_agg(rel ORDER BY rel::text) INTO targets FROM (${resetTargets}) AS reset_targets;
        -- Every table this block empties, which is the targets plus the store's own two, and the
        -- table of each kept row it writes back (\`rewrites\`): the locks cover what the scoped
        -- deletes and the write-backs below touch as well, so nothing writes a node or a tuple
        -- between the projection's delete and theirs, and no pass reads a cursor between the
        -- log's delete and its write-back.
        locked := targets || ARRAY[${storeTableList}]::regclass[]
          || ARRAY[${rewriteTableList}]::regclass[];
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
        -- Unlike TRUNCATE, a DELETE fires the row triggers, and some write another table: the
        -- delivery tables log their own deletions into delivery_changes, a delete of a text's
        -- references or blocks owes refs_forms_owed its source, a delete of an issue, a text or a
        -- document queues search_items_queue and search_term_queue, and the search coverage
        -- counts' triggers (migration 20261124011834) write a delta row into search_coverage_deltas
        -- when a delete takes an item away. So a pass that emptied a table whose deletion fires one
        -- (pg_trigger's tgtype bit 8) probes again. refs_forms_owed is such a table too
        -- (refs_forms_owed_decisions_relay, migration 20261126040100,
        -- refs_forms_owed_store_relay, migration 20261206140100, and
        -- refs_forms_owed_result_relay, migration 20261211023100): each relay writes its queue
        -- only for a source that still exists, so once the sources are gone a later pass empties
        -- what it wrote.
        SELECT coalesce(array_agg(DISTINCT t.tgrelid::regclass), '{}') INTO logging
          FROM pg_trigger t
          WHERE t.tgrelid = ANY (targets::oid[]) AND NOT t.tgisinternal AND (t.tgtype & 8) <> 0;
        LOOP
          -- Almost every row dirties a handful of those tables, and emptying the ones that hold
          -- no rows is most of what the old TRUNCATE of all of them cost. Each table is probed
          -- instead, and only the ones holding rows are emptied; on the first pass each of those
          -- is counted as well, for the record.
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
    $$`,
    `VACUUM ${storeDeletes.map((entry) => entry.table).join(", ")}`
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
        resetFakeModel(),
      ]);
      for (const fake of fakes) if (fake.status === "rejected") throw fake.reason;
    }),
  ]);
  for (const reset of resets) if (reset.status === "rejected") throw reset.reason;
  forgetSessions();
}

/**
 * Names every schema table the reset neither empties nor handles separately, whether or not it
 * holds rows. The probe shares the reset's target query so a later change that excludes a table
 * without keeping it or handling its rows separately fails e2e/reset.e2e.ts.
 */
export async function tablesTheResetMisses(): Promise<string[]> {
  const missed = await sql(
    `WITH reset_targets AS (${resetTargets})
        SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
          WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
            AND c.oid NOT IN (SELECT rel::oid FROM reset_targets)
            AND c.oid <> ALL (ARRAY[${keptTableList}, ${storeTableList}]::regclass[]::oid[])
            AND c.relname <> ${sqlLiteral(retiredBuildsTable)}
          ORDER BY c.relname`
  );
  return missed === "" ? [] : missed.split("\n");
}
