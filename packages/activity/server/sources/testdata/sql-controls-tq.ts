import assert from "node:assert/strict";
import { existsSync, readFileSync, renameSync, watch, writeFileSync } from "node:fs";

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
const cut = Number(process.env.FIXTURE_CERTIFICATION_CUT);
const revisionAt = (at: number) =>
  sql.includes("AS unproven_batches") &&
  sql.includes(`l.loaded_at >= fromUnixTimestamp64Milli(CAST(${at}, 'Int64'), 'UTC')`);
if (revisionAt(cut - 1)) {
  const pid = String(process.pid);
  process.on("SIGTERM", () => writeFileSync("term", pid));
  writeFileSync("starting", pid);
  renameSync("starting", "ready");
  await waitForEngineError();
  setTimeout(() => {
    writeFileSync("emergency-exit", pid);
    process.exit(47);
  }, 1_500);
} else if (revisionAt(cut)) {
  await waitForEngineError();
  assert(process.kill(Number(readFileSync("ready", "utf8")), 0));
  process.stderr.write("fixture engine error\n");
  process.exitCode = 46;
} else {
  setTimeout(() => process.exit(47), 8_000);
}
