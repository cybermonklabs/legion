import { restoreRetiredBuildsBlock, retiredBuildsTable } from "./build-retirement";
import { sql } from "./psql";

/** `value` as a SQL string literal, with every quote of its own doubled. psql interpolates no
 *  variable inside a quoted literal, so text reaches Postgres as written. */
export function sqlLiteral(value: string): string {
  return `'${value.replaceAll("'", "''")}'`;
}

export async function insertExternalLink(issueKey: string, url: string): Promise<void> {
  await sql(
    `INSERT INTO issue_external_links (issue_key, url, kind) VALUES (${sqlLiteral(issueKey)}, ${sqlLiteral(url)}, 'url')`
  );
}

/** The typed histories of the events (packages/envoy/internal/dispatch/store/README.md), each of
 *  whose rows copies its event's `created_at`. A server build older than them has none. */
export const eventHistoryTables = [
  "issues_history",
  "issue_links_history",
  "issue_external_links_history",
  "issue_components_history",
  "projects_history",
  "asks_history",
  "ask_followers_history",
  "comments_history",
  "messages_history",
  "comment_deliveries_history",
  "message_deliveries_history",
  "artifacts_history",
] as const;

/** The statement that sets each history row of the events `where` selects (a condition on `e`, a
 *  row of `events`) to its event's `created_at`, as the trigger copied it, so a read at a cut
 *  through a history dates a re-dated event as a read through its payload does. */
function historiesDatedAsTheirEvents(where: string): string {
  return `DO $$
DECLARE history text;
BEGIN
  FOREACH history IN ARRAY ARRAY[${eventHistoryTables.map(sqlLiteral).join(", ")}] LOOP
    IF to_regclass('public.' || history) IS NOT NULL THEN
      EXECUTE format('UPDATE public.%I h SET created_at = e.created_at FROM events e WHERE e.id = h.event_id AND %s', history, ${sqlLiteral(where)});
    END IF;
  END LOOP;
END $$`;
}

export async function setEventCreatedAt(eventId: number, iso: string): Promise<void> {
  await sql(
    `UPDATE events SET created_at = ${sqlLiteral(iso)}::timestamptz WHERE id = ${Number(eventId)}`,
    historiesDatedAsTheirEvents(`e.id = ${Number(eventId)}`)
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
 *  rows: the events' `created_at` and their history rows', and the issue row's `created_at`,
 *  `updated_at` and `last_event_at`. The last is the trap: it stands beside `last_seq` as the time
 *  of the issue's newest event, and a read that finds the two agree - the priorities read's newest
 *  event under a priority - takes it and never reads the events, so dating the events alone
 *  changes nothing there. */
export async function dateIssueBack(key: string, interval: string): Promise<void> {
  const by = `interval ${sqlLiteral(interval)}`;
  await sql(
    `UPDATE events SET created_at = created_at - ${by} WHERE issue_key = ${sqlLiteral(key)}`,
    historiesDatedAsTheirEvents(`e.issue_key = ${sqlLiteral(key)}`),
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
