import { resetFakeEnvoy } from "./agents";
import { forgetSessions, resetTestDatabase, seedIssueMetadata, seedTimestamps } from "./api";
import { resetFakeBroker } from "./fake-broker-helpers";
import { resetFakeEmbedder } from "./fake-embedder-helpers";
import { resetFakeGithub } from "./fake-github-helpers";
import { measured } from "./measure";
import { sql } from "./psql";

/** `value` as a SQL string literal, with every quote of its own doubled. psql interpolates no
 *  variable inside a quoted literal, so text reaches Postgres as written. */
export function sqlLiteral(value: string): string {
  return `'${value.replaceAll("'", "''")}'`;
}

export async function insertExternalLink(issueKey: string, url: string): Promise<void> {
  await seedIssueMetadata({ external_link: { issue_key: issueKey, url } });
}

export async function setEventCreatedAt(eventId: number, iso: string): Promise<void> {
  await seedTimestamps({ event: { created_at: iso, id: eventId } });
}

/** Makes `number` the number the next issue created in `project` takes. The server numbers an
 *  issue from its project's counter and takes no number from a create. */
export async function setNextIssueNumber(project: string, number: number): Promise<void> {
  await seedIssueMetadata({ next_issue_number: { next_number: number, project } });
}

/** Dates an issue and every event of it back by `interval`, a Postgres interval such as
 *  `12 minutes`. The server stamps every time itself, so a time in the past is fixtured on the
 *  rows: the events' `created_at`, and the issue row's `created_at`, `updated_at` and
 *  `last_event_at`. The last is the trap: it stands beside `last_seq` as the time of the issue's
 *  newest event, and a read that finds the two agree - the priorities read's newest event under a
 *  priority - takes it and never reads the events, so dating the events alone changes nothing
 *  there. */
export async function dateIssueBack(key: string, interval: string): Promise<void> {
  await seedTimestamps({ issue: { interval, key } });
}

/** Dates a seeded comment or message: the server stamps `created_at` itself, so two rows in one
 *  second or one millisecond with chosen fractions can only be fixtured on the row. */
export async function setCreatedAt(
  table: "comments" | "messages",
  id: string,
  iso: string
): Promise<void> {
  if (table === "comments") {
    await seedTimestamps({ comment: { created_at: iso, id } });
  } else {
    await seedTimestamps({ message: { created_at: iso, id } });
  }
}

/** Stamps a verified service token's subject on a seeded comment's author. The API seeder posts
 *  its actor under the shared token and the server drops a body-supplied `service`, so the only
 *  way to fixture a service-authored write is the `comments.author` jsonb itself. */
export async function setCommentAuthorService(commentId: string, service: string): Promise<void> {
  await seedIssueMetadata({ comment_author_service: { comment_id: commentId, service } });
}

/** Marks a newly created fixture issue as pre-creator metadata. */
export async function clearIssueCreator(issueKey: string): Promise<void> {
  await seedIssueMetadata({ clear_issue_creator: { issue_key: issueKey } });
}

/** The table `retireTheServedBuild` keeps the served build's own dashboard_builds values in until
 *  a reset puts them back (the server's, `resetTestDatabase`, or `restoreRetiredBuilds`). A table
 *  in the stack's database rather than values in the row's memory, so a row that times out, or
 *  whose worker dies, before its `finally` still leaves them where the next row's reset reads
 *  them, in whichever worker it runs; and written only when it is not there yet, so a retry that
 *  retires the build again keeps the values the build had before the first retire, not the
 *  retired ones. */
const retiredBuildsTable = "e2e_retired_builds";

/** PL/pgSQL that puts back every dashboard_builds value `retireTheServedBuild` changed and drops
 *  the table that kept them, where there is one. The server's reset does the same, and a row that
 *  retired the build runs this in its `finally` (`restoreRetiredBuilds`). */
const restoreRetiredBuildsBlock = `
        IF to_regclass('public.${retiredBuildsTable}') IS NOT NULL THEN
          UPDATE dashboard_builds b SET entry = kept.entry, first_started_at = kept.first_started_at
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
      IF to_regclass('public.${retiredBuildsTable}') IS NULL THEN
        CREATE TABLE ${retiredBuildsTable} AS
          SELECT build, entry, first_started_at FROM dashboard_builds
          WHERE build IN (SELECT dashboard_build FROM server_processes
            WHERE heartbeat_at > now() - interval '15 seconds');
      END IF;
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

/**
 * Empties the database through the server's reset hook (`resetTestDatabase`, e2e/api.ts), which
 * closes every live document and finishes the settlements in flight before it empties the tables,
 * and, beside it, the fakes: the fake Envoy, whose process-local subscriptions outlive an emptied
 * database and otherwise match recycled issue keys, the fake broker, whose seeded credential
 * requests would otherwise reach every later row's Inbox, the fake GitHub, whose installations
 * would otherwise let a later row's reconcile succeed against repositories it never seeded, and
 * the fake embedder, whose counted calls and seeded markers belong to the row that made them.
 * Those resets wait on nothing in the database, so they run beside the server's. All settle
 * before this returns, a failed one included, so a reset that fails never leaves another running
 * into the next test's.
 * The reset leaves alice and bob as people with a session at generation 0, so their cookies
 * authenticate again and e2e/api.ts keeps those two (`forgetSessions`, which also forgets every
 * other login's and every browser sign-in since the last reset); a context signing in as one of
 * them carries the kept cookie instead of minting (e2e/users.ts).
 *
 * The two sides are the timing fixture's parts `reset-sql` and `reset-fakes` (e2e/measure.ts):
 * the fakes are one part, settled together so one failing still lets the others finish.
 */
export async function resetDatabase(): Promise<void> {
  const resets = await Promise.allSettled([
    measured("reset-sql", () => resetTestDatabase()),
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
