import { restoreRetiredBuildsBlock, retiredBuildsTable } from "./build-retirement";
import { sql } from "./psql";

export function sqlLiteral(value: string): string {
  return `'${value.replaceAll("'", "''")}'`;
}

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

export async function setNextIssueNumber(project: string, number: number): Promise<void> {
  await sql(
    `UPDATE projects SET next_number = ${Number(number)} WHERE key = ${sqlLiteral(project)}`
  );
}

export async function dateIssueBack(key: string, interval: string): Promise<void> {
  const by = `interval ${sqlLiteral(interval)}`;
  await sql(
    `UPDATE events SET created_at = created_at - ${by} WHERE issue_key = ${sqlLiteral(key)}`,
    `UPDATE issues SET created_at = created_at - ${by}, updated_at = updated_at - ${by}, last_event_at = last_event_at - ${by} WHERE key = ${sqlLiteral(key)}`
  );
}

export async function setCreatedAt(
  table: "comments" | "messages",
  id: string,
  iso: string
): Promise<void> {
  await sql(
    `UPDATE ${table} SET created_at = ${sqlLiteral(iso)}::timestamptz WHERE id = ${sqlLiteral(id)}::uuid`
  );
}

export async function setCommentAuthorService(commentId: string, service: string): Promise<void> {
  await sql(
    `UPDATE comments SET author = author || jsonb_build_object('service', ${sqlLiteral(service)}) WHERE id = ${sqlLiteral(commentId)}::uuid`
  );
}

export async function clearIssueCreator(issueKey: string): Promise<void> {
  await sql(`UPDATE issues SET created_by = 'null'::jsonb WHERE key = ${sqlLiteral(issueKey)}`);
}

export const liveWindowSeconds = 15;

const liveBuilds = `SELECT dashboard_build FROM server_processes
          WHERE heartbeat_at > now() - interval '${liveWindowSeconds} seconds' AND dashboard_build <> ''`;

/**
 * Retires the build this stack serves for every page that opens a live socket after it: the
 * dashboard_builds row of each build a live process serves names another entry chunk and a first
 * start two hours ago, which, with no other build served in the hour, is a retired build to
 * Dispatch (`retiredBuild`, `api/dashboard_builds.go`). The values it changes are kept first, in a
 * table no reset empties, each build only where the table does not hold it yet, and the next reset
 * puts them back whatever became of the row that retired the build (`retiredBuildsTable`).
 * Answers how many builds it retired.
 */
export async function retireTheServedBuild(): Promise<number> {
  const columns = "build, entry, first_started_at";
  await sql(`DO $$
    BEGIN
      IF to_regclass('public.${retiredBuildsTable}') IS NULL THEN
        CREATE TABLE ${retiredBuildsTable} AS SELECT ${columns} FROM dashboard_builds WITH NO DATA;
      END IF;
      INSERT INTO ${retiredBuildsTable}
        SELECT ${columns} FROM dashboard_builds
        WHERE build IN (${liveBuilds}) AND build NOT IN (SELECT build FROM ${retiredBuildsTable});
      UPDATE dashboard_builds b
        SET entry = '/assets/index-retired-by-e2e.js', first_started_at = now() - interval '2 hours'
        FROM ${retiredBuildsTable} kept WHERE b.build = kept.build;
    END
  $$`);
  return Number(await sql(`SELECT count(*) FROM ${retiredBuildsTable}`));
}

/** Puts back what `retireTheServedBuild` changed, as the next reset would. */
export async function restoreRetiredBuilds(): Promise<void> {
  await sql(`DO $$ BEGIN ${restoreRetiredBuildsBlock} END $$`);
}
