import { databaseAddress } from "../pg-url";
import { sqlAt } from "../psql";

async function main() {
  const [, , kind, artifactId] = process.argv;
  const database = process.env.DISPATCH_CHECK_DATABASE_URL;
  if (
    process.env.DISPATCH_E2E_REUSE_SERVERS !== "1" ||
    process.env.DISPATCH_CHECK_MODE !== "test" ||
    process.env.DISPATCH_CHECK_PROJECT !== "SDCHECK" ||
    database === undefined ||
    database !== process.env.DATABASE_URL ||
    !artifactId ||
    !/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(artifactId)
  ) {
    throw new Error("NORESULT: expected an artifact from a private test-stack run.");
  }
  const address = databaseAddress(database);
  const privateAddress =
    "host" in address
      ? address.host === "127.0.0.1"
      : /\/dispatch-e2e-run-[^/]+\/(?:worker|pg)-0\/\.s\.PGSQL\.[0-9]+$/.test(address.path);
  if (!privateAddress)
    throw new Error("NORESULT: test-stack read control requires a private harness database.");
  const owns = `artifact_id = '${artifactId}'::uuid
    and exists (select 1 from artifacts where id = '${artifactId}'::uuid
      and issue_key like 'SDCHECK-%' and kind = 'doc')`;
  const mutate =
    kind === "checkpoint"
      ? `insert into doc_checkpoints (artifact_id, ceiling)
        select artifact_id, max(version) from doc_updates where ${owns}
        group by artifact_id returning artifact_id`
      : kind === "empty"
        ? `delete from doc_updates where ${owns} returning artifact_id`
        : null;
  if (mutate === null) throw new Error("NORESULT: expected a checkpoint or empty-read control.");
  const count = Number(
    await sqlAt(
      database,
      [`with changed as (${mutate}) select count(*) from changed`],
      AbortSignal.timeout(15_000),
      { PATH: process.env.PATH }
    )
  );
  if (!Number.isSafeInteger(count) || count < 1 || (kind === "checkpoint" && count !== 1)) {
    throw new Error(
      `NORESULT: no ${kind} control: expected to change rows of ${artifactId}, got ${count}.`
    );
  }
  console.log(`Prepared ${kind} read control for ${artifactId}: ${count} affected rows.`);
}

try {
  await main();
} catch (error) {
  const message =
    error instanceof Error && !("cmd" in error) ? error.message : "fixture SQL did not complete.";
  console.error(message.startsWith("NORESULT: ") ? message : `NORESULT: ${message}`);
  process.exitCode = 5;
}
