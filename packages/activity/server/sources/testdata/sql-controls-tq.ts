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
// The test names the reads at the certification cut: the one just before it arms a process that
// ignores SIGTERM, and the one at it fails as the engine does.
const revisionRead = (marker: string | undefined) =>
  marker !== undefined && sql.includes("AS unproven_batches") && sql.includes(marker);
if (revisionRead(process.env.FIXTURE_ARMED)) {
  const pid = String(process.pid);
  process.on("SIGTERM", () => writeFileSync("term", pid));
  writeFileSync("starting", pid);
  renameSync("starting", "ready");
  await waitForEngineError();
  setTimeout(() => {
    writeFileSync("emergency-exit", pid);
    process.exit(47);
  }, 1_500);
} else if (revisionRead(process.env.FIXTURE_FAILED)) {
  await waitForEngineError();
  assert(process.kill(Number(readFileSync("ready", "utf8")), 0));
  process.stderr.write("fixture engine error\n");
  process.exitCode = 46;
} else {
  setTimeout(() => process.exit(47), 8_000);
}
