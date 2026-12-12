// Keep the original row timeout, row-deadline preload and bunfig preloads.
const { appendFileSync } = require("node:fs");
const { spawnSync } = require("node:child_process");
const { join } = require("node:path");

function fault(detail) {
  try {
    appendFileSync(join(process.env.LEGION_DIAG_OUT, "observer-faults.log"),
      `observer-fault pid=${process.pid} stage=actual-bun detail=${detail}\n`);
  } catch (_) { /* Observer faults must not change the workload's status. */ }
}

function mark(phase, status) {
  try {
    const result = spawnSync("python3", [
      join(process.env.LEGION_DIAG_PACKAGE, "probe.py"), "mark",
      phase, "actual-bun", String(status), String(process.pid),
    ], { stdio: ["ignore", "inherit", "inherit"], timeout: 4000 });
    if (result.error || result.status !== 0) {
      fault(`marker-failed phase=${phase} status=${result.status} error=${String(result.error || "none")}`);
    }
  } catch (error) {
    fault(`marker-exception phase=${phase} error=${String(error)}`);
  }
}

if (!process.versions.bun) fault("preload-not-in-Bun");
mark("begin", "bun-" + String(process.versions.bun));
process.on("exit", (status) => mark("exit-hook", status));
// An exit hook is not a kernel exit claim. The supervisor records pidfd exit too.
