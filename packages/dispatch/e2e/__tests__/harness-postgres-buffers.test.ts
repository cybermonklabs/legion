/** A stack's Postgres can hold the production-seeded stack's whole database in its buffer pool
 *  (`shared_buffers`, e2e/harness-postgres.ts), so a read of the c-open gate's presses need not go
 *  to the operating system.
 *
 *  The live row starts one stack from the binaries provider, fills its database to the size of
 *  the production-seeded stack's, and reads every row back: no block may come from outside the
 *  pool. It runs only where `DISPATCH_E2E_PG_BIN` names a Postgres installation and psql is on
 *  the PATH, and is skipped elsewhere. */
import { expect, test } from "bun:test";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { pgBinVariable, pgConnectionsVariable, stackPostgres } from "../harness-postgres";
import { sqlAt } from "../psql";
import { rowLimit } from "./bounded-subprocess";

/** The production-seeded stack's database: the largest `pg_database_size` of six c-open gate runs
 *  (599 to 656 MiB; 656 MiB in 20261215T065839Z-08be8b340883-024c), which it reaches at the end of
 *  its seed and keeps through the presses. */
const productionSeedDatabaseBytes = 688_142_015;
/** The filler rows: each holds a 1,920-byte body, stored in line and uncompressed, so four fill
 *  an 8 kB page and the table is as large as the database it stands for. */
const fillerPages = Math.ceil(productionSeedDatabaseBytes / 8192);
const fillerRows = fillerPages * 4;

const prefix = "harness-postgres-buffers";
const runDirectory = temporaryDirectories(prefix, {
  root: socketRoot(prefix, (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "worker-0", ".s.PGSQL.5432"))
  ),
});

const bin = (process.env[pgBinVariable] ?? "").trim();
const missing = [
  ...(bin === "" ? [`${pgBinVariable}, naming a Postgres installation's directory`] : []),
  ...(hostTool("psql") === null ? ["psql on this host's PATH"] : []),
];
if (missing.length > 0) {
  console.warn(
    `Skipped the test in ${import.meta.path} that starts a Postgres. This run does not have: ` +
      `${missing.join("; ")}. Supply what is missing and run the tests again.`
  );
}

test.skipIf(missing.length > 0)(
  "a stack's server reads a database of the production-seeded stack's size from its buffer pool alone",
  async () => {
    const postgres = stackPostgres({
      dir: runDirectory(),
      run: "buffers-row",
      env: { ...process.env, [pgBinVariable]: bin, [pgConnectionsVariable]: "20" },
    });
    if (postgres === undefined) throw new Error("the binaries provider was not made");
    const stack = await postgres.start(0);
    let size: number;
    let plan: string;
    try {
      await sqlAt(stack.url, [
        "create table filler (id int primary key, body text storage plain)",
        `insert into filler select g, repeat(md5(g::text), 60) from generate_series(1, ${fillerRows}) g`,
      ]);
      size = Number(await sqlAt(stack.url, ["select pg_database_size(current_database())"]));
      plan = await sqlAt(stack.url, [
        "explain (analyze, buffers, format json) select sum(length(body)) from filler",
      ]);
    } finally {
      await stack.stop(false);
    }
    expect(size).toBeGreaterThanOrEqual(productionSeedDatabaseBytes);
    const [{ Plan: scan }] = JSON.parse(plan) as [{ Plan: Record<string, number> }];
    expect({ hit: scan["Shared Hit Blocks"], read: scan["Shared Read Blocks"] }).toEqual({
      hit: fillerPages,
      read: 0,
    });
  },
  rowLimit("short", "short")
);
