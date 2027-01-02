// Pause points: a test stops a command at a named step, to interleave it with another command or to kill it there.
// Inert unless the environment names both a pause directory and the point: CODEGRAPH_BASES_TEST_PAUSE_DIR=<dir> and
// CODEGRAPH_BASES_TEST_PAUSE_AT=<name>[,<name>...]. No config file sets them, and the warm-ups strip the environment.
// At a named point the command writes <dir>/<name>.reached (its PID) and waits until <dir>/<name>.go exists.
import fs from "node:fs";
import path from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

export async function pausePoint(name, env = process.env) {
  const dir = env.CODEGRAPH_BASES_TEST_PAUSE_DIR;
  if (!dir || !(env.CODEGRAPH_BASES_TEST_PAUSE_AT || "").split(",").includes(name)) return;
  fs.writeFileSync(path.join(dir, `${name}.reached`), `${process.pid}\n`);
  while (!fs.existsSync(path.join(dir, `${name}.go`))) await sleep(20);
}
