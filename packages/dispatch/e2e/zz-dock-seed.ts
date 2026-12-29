/** PROTOTYPE, not for merge: the test's seed of the pinned-conversation prototype. It writes the
 *  ledger data for the suite's alice (`zz-dock-data.ts`), then sets the times of writing back by SQL
 *  and marks the agents live, which only the suite's own server allows. */
import { setLiveSessions } from "./agents";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { liveSession } from "./zz-card-fixtures";
import { ANALYST, ARCHITECT, MIRROR, type Seeded, writeDock } from "./zz-dock-data";

export { ANALYST, ARCHITECT, LONG_SPEC, MIRROR, type Seeded } from "./zz-dock-data";

export async function seedDock(): Promise<Seeded> {
  await setLiveSessions([]);
  const { keys, seeded, stamps } = await writeDock("alice");
  const seededAt = Date.now();
  const at = (minutes: number) =>
    `to_timestamp(${seededAt / 1000}) - interval '${minutes} minutes'`;
  for (const stamp of stamps) {
    await sql(
      `UPDATE ${stamp.table} SET created_at = ${at(stamp.minutes)} WHERE id = ${sqlLiteral(stamp.id)}`
    );
  }
  for (const key of keys) {
    await sql(`UPDATE issues SET created_at = ${at(60 * 24 * 3)} WHERE key = ${sqlLiteral(key)}`);
  }
  await sql(
    `UPDATE artifact_versions SET created_at = ${at(330)} - interval '1 minute' * (10 - number)`
  );
  await sql(`UPDATE artifacts SET created_at = ${at(60 * 24 * 3)}`);
  await setLiveSessions([MIRROR, ARCHITECT, ANALYST].map((session) => liveSession(session, false)));
  return { ...seeded, seededAt };
}
