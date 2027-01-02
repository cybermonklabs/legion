import assert from "node:assert/strict";
import { existsSync, readFileSync, renameSync, watch, writeFileSync } from "node:fs";

// A stand-in for `tq sql --format JSONEachRow SQL` in sql-controls.test.ts, run in the row's
// directory. The read `SELECT 'resists SIGTERM'` notes a SIGTERM in `term` and keeps running; the
// read `SELECT 'engine error'` fails as ClickHouse does once the row writes `fail`.

async function waitForEngineError() {
  const fail = Promise.withResolvers<void>();
  const changes = watch(".", () => {
    if (existsSync("fail")) fail.resolve();
  });
  const deadline = setTimeout(
    () => fail.reject(new Error("The fixture engine error was not released")),
    8_000
  );
  try {
    if (!existsSync("fail")) await fail.promise;
  } finally {
    clearTimeout(deadline);
    changes.close();
  }
}

const [subcommand, option, format, sql] = process.argv.slice(2);
assert(subcommand === "sql" && option === "--format" && format === "JSONEachRow" && sql);
if (sql.startsWith("SELECT 'resists SIGTERM'")) {
  const pid = String(process.pid);
  process.on("SIGTERM", () => writeFileSync("term", pid));
  writeFileSync("starting", pid);
  renameSync("starting", "ready");
  await waitForEngineError();
  setTimeout(() => {
    writeFileSync("emergency-exit", pid);
    process.exit(47);
  }, 1_500);
} else if (sql.startsWith("SELECT 'engine error'")) {
  await waitForEngineError();
  assert(process.kill(Number(readFileSync("ready", "utf8")), 0));
  process.stderr.write("fixture engine error\n");
  process.exitCode = 46;
} else {
  throw new Error(`The fixture has no read for ${sql}`);
}
