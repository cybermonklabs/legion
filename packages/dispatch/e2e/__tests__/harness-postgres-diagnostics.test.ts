/** The record a diagnosed run (`DISPATCH_E2E_PG_DIAG`, e2e/harness-postgres.ts) keeps of each
 *  stack's Postgres: the server's log, with its lock waits and slow statements, and its activity
 *  sampled every 20 ms, in the directory the variable names, which outlives the run's own.
 *
 *  The live row starts one stack from the binaries provider, which takes `initdb` and a server
 *  start, so it runs only where `DISPATCH_E2E_PG_BIN` names a Postgres installation and psql is
 *  on the PATH, and is skipped elsewhere. */
import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { hostTool } from "@legion/test-fixtures/host-tools";

import {
  pgBinVariable,
  pgConnectionsVariable,
  pgDiagnosticsVariable,
  pgImageVariable,
  stackPostgres,
} from "../harness-postgres";
import { sqlAt } from "../psql";
import { rowLimit } from "./bounded-subprocess";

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
    const run = mkdtempSync(join(tmpdir(), "pg-diagnosis-run-"));
    const kept = mkdtempSync(join(tmpdir(), "pg-diagnosis-"));
    const diagnostics = join(kept, "postgres");
    try {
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
        await sqlAt(stack.url, ["create table held (id int)"]);
        // The holder keeps the table's lock for a second; the waiter starts once the lock is
        // granted, so it waits past the 50 ms that logs the wait and the 100 ms that logs the
        // statement.
        const holder = sqlAt(stack.url, [
          "begin",
          "lock table held in access exclusive mode",
          "select pg_sleep(1)",
          "commit",
        ]);
        for (;;) {
          holderPid = await sqlAt(stack.url, [
            "select coalesce(string_agg(pid::text, ','), '') from pg_locks " +
              "where relation = 'held'::regclass and mode = 'AccessExclusiveLock' and granted",
          ]);
          if (holderPid !== "") break;
          await sleep(20);
        }
        await sqlAt(stack.url, ["select count(*) from held"]);
        await holder;
      } finally {
        await stack.stop(false);
        rmSync(run, { force: true, recursive: true });
      }
      expect(settings.split("\n")).toEqual(["on", "50ms", "100ms", "0", "on", "on"]);
      expect(existsSync(run)).toBe(false);

      const log = readFileSync(join(diagnostics, "postgres-0.log"), "utf8");
      expect(log).toMatch(
        /still waiting for AccessShareLock on relation \d+ of database \d+ after \d+\.\d+ ms/
      );
      expect(log).toContain(`Process holding the lock: ${holderPid}.`);
      expect(log).toMatch(/duration: \d+\.\d+ ms {2}statement: select count\(\*\) from held/);

      const [header, ...rows] = readFileSync(join(diagnostics, "pg-activity-0.tsv"), "utf8")
        .trimEnd()
        .split("\n")
        .map((line) => line.split("\t"));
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
      expect(own.length).toBeGreaterThan(20);
      expect(own.every((row) => row[3] === "dispatch-e2e-pg-activity")).toBe(true);
      const waits = rows.filter(
        (row) => row[12] === "select count(*) from held" && row[5] === "Lock"
      );
      expect(waits.length).toBeGreaterThan(5);
      expect(waits.every((row) => row[6] === "relation" && row[11] === `{${holderPid}}`)).toBe(
        true
      );
    } finally {
      rmSync(kept, { force: true, recursive: true });
    }
  },
  rowLimit("short", "short")
);
