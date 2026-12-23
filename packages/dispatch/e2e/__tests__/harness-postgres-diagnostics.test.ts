/** The record a diagnosed run (`DISPATCH_E2E_PG_DIAG`, e2e/harness-postgres.ts) keeps of each
 *  stack's Postgres: the server's log, with its lock waits and slow statements, and its activity
 *  sampled every 20 ms, in the directory the variable names, which outlives the run's own.
 *
 *  The live row starts one stack from the binaries provider, which takes `initdb` and a server
 *  start, so it runs only where `DISPATCH_E2E_PG_BIN` names a Postgres installation and psql is
 *  on the PATH, and is skipped elsewhere. */
import { expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import {
  pgBinVariable,
  pgConnectionsVariable,
  pgDiagnosticsVariable,
  pgImageVariable,
  stackPostgres,
} from "../harness-postgres";
import { sqlAt } from "../psql";
import { rowLimit, watch, whether } from "./bounded-subprocess";

const directories = temporaryDirectories("pg-diagnosis");

/** The rows of an activity sample file: its lines, each split at its tabs. Only the file's final
 *  newlines are trimmed, since a row whose last fields are empty ends in tabs. */
function sampleRows(text: string): string[][] {
  return text
    .replace(/\n+$/, "")
    .split("\n")
    .map((line) => line.split("\t"));
}

test("the samples reader keeps the empty trailing fields of the file's last row", () => {
  expect(sampleRows("at\tpid\tstate\n1\t2\tstarting\n3\t\t\n")).toEqual([
    ["at", "pid", "state"],
    ["1", "2", "starting"],
    ["3", "", ""],
  ]);
});

test("a diagnosed run is refused without the binaries provider, which alone writes its record", () => {
  for (const provider of [{ [pgImageVariable]: "example.invalid/postgres@sha256:0" }, {}]) {
    expect(() =>
      stackPostgres({
        dir: "/nonexistent",
        run: "diagnosis-row",
        env: { ...provider, [pgDiagnosticsVariable]: "/nonexistent/diagnosis" },
      })
    ).toThrow(
      `${pgDiagnosticsVariable} keeps each stack's Postgres log and activity samples in the ` +
        `directory it names, which only a server started from ${pgBinVariable} writes there`
    );
  }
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
  "a diagnosed stack's server logs a lock wait and samples it, into a directory the run leaves",
  async () => {
    const run = directories("run");
    const diagnostics = join(directories("kept"), "postgres");
    const logFile = join(diagnostics, "postgres-0.log");
    const samplesFile = join(diagnostics, "pg-activity-0.tsv");
    const samples = () => (existsSync(samplesFile) ? sampleRows(readFileSync(samplesFile, "utf8")) : []);
    const isWait = (row: readonly string[]) =>
      row[12] === "select count(*) from held" && row[5] === "Lock";
    const postgres = stackPostgres({
      dir: run,
      run: "diagnosis-row",
      env: {
        ...process.env,
        [pgBinVariable]: bin,
        [pgConnectionsVariable]: "20",
        [pgDiagnosticsVariable]: diagnostics,
      },
    });
    if (postgres === undefined) throw new Error("the binaries provider was not made");
    const stack = await postgres.start(0);
    let holderPid = "";
    let settings = "";
    try {
      settings = await sqlAt(stack.url, [
        "show log_lock_waits",
        "show deadlock_timeout",
        "show log_min_duration_statement",
        "show log_autovacuum_min_duration",
        "show log_checkpoints",
        "show track_io_timing",
      ]);
      await sqlAt(stack.url, ["create table held (id int)", "create table released (id int)"]);
      // The holder keeps the table's lock until the row writes into `released`, which it does
      // only once the waiter has waited past the 50 ms that logs the wait and the 100 ms that
      // logs the statement, and the sampler has sampled the wait twice.
      const holder = sqlAt(stack.url, [
        "begin",
        "lock table held in access exclusive mode",
        "do $$ begin while not exists (select from released) loop perform pg_sleep(0.01); end loop; end $$",
        "commit",
      ]);
      const holderEnded = watch(holder);
      const lockHeld = async () => {
        holderPid = await sqlAt(stack.url, [
          "select coalesce(string_agg(pid::text, ','), '') from pg_locks " +
            "where relation = 'held'::regclass and mode = 'AccessExclusiveLock' and granted",
        ]);
        return holderPid !== "";
      };
      if (!(await whether(lockHeld, holderEnded))) {
        if (holderEnded()) await holder;
        throw new Error("pg_locks never showed the holder's lock on `held` granted");
      }
      const waiter = sqlAt(stack.url, ["select count(*) from held"]);
      const waiterEnded = watch(waiter);
      const waitedOn = async () =>
        (await sqlAt(stack.url, [
          "select count(*) from pg_stat_activity where query = 'select count(*) from held' " +
            "and wait_event_type = 'Lock' and clock_timestamp() - query_start > interval '100 ms'",
        ])) === "1" &&
        existsSync(logFile) &&
        readFileSync(logFile, "utf8").includes("still waiting for AccessShareLock") &&
        samples().filter(isWait).length >= 2;
      const ended = () => holderEnded() || waiterEnded();
      if (!(await whether(waitedOn, ended))) {
        for (const [done, child] of [
          [holderEnded, holder],
          [waiterEnded, waiter],
        ] as const)
          if (done()) await child;
        throw new Error(
          "the waiter never waited 100 ms on the holder's lock with the wait logged and sampled " +
            `twice${ended() ? ": the holder or the waiter ended first" : ""}`
        );
      }
      await sqlAt(stack.url, ["insert into released values (1)"]);
      await waiter;
      await holder;
    } finally {
      await stack.stop(false);
    }
    expect(settings.split("\n")).toEqual(["on", "50ms", "100ms", "0", "on", "on"]);

    const log = readFileSync(logFile, "utf8");
    expect(log).toMatch(
      /still waiting for AccessShareLock on relation \d+ of database \d+ after \d+\.\d+ ms/
    );
    expect(log).toContain(`Process holding the lock: ${holderPid}.`);
    expect(log).toMatch(/duration: \d+\.\d+ ms {2}statement: select count\(\*\) from held/);

    const [header, ...rows] = samples();
    expect(header).toEqual([
      "at",
      "pid",
      "backend_type",
      "application_name",
      "state",
      "wait_event_type",
      "wait_event",
      "backend_xid",
      "backend_xmin",
      "xact_start",
      "query_start",
      "blocked_by",
      "query",
    ]);
    expect(rows.every((row) => row.length === header?.length)).toBe(true);
    const own = rows.filter((row) => row[12] === "sampler");
    const waits = rows.filter(isWait);
    expect(own.length).toBeGreaterThanOrEqual(waits.length);
    expect(own.every((row) => row[3] === "dispatch-e2e-pg-activity")).toBe(true);
    expect(waits.every((row) => row[6] === "relation")).toBe(true);
    expect(waits.some((row) => row[11] === `{${holderPid}}`)).toBe(true);
  },
  rowLimit("short", "short", "short", "short")
);
