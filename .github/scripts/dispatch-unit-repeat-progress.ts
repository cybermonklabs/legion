// The repeat leg's progress preload. Where REPEAT_LEG_PROGRESS names a file, it appends a line
// when each run of a test file begins and when it ends: `run` or `done`, the file's path from Bun's
// working directory and the time in milliseconds since the epoch, tab-separated.
// .github/scripts/dispatch-unit-repeat-leg.sh sets the variable and reads the lines while Bun runs,
// to stop a leg once one file's runs cannot end by the leg's deadline: under --parallel, Bun 1.4.4's
// own output names no passing file. Bun 1.4.4 runs a preload once for each test file a worker
// loads, and its top-level hooks once for each run of --rerun-each: the `beforeAll` before the
// file's own, the `afterAll` after the file's own. Each line is one append of under 4 KiB, so the
// workers' lines do not interleave. Without the variable it registers no hook.
import { afterAll, beforeAll } from "bun:test";
import { appendFileSync } from "node:fs";
import { relative } from "node:path";

const progress = process.env.REPEAT_LEG_PROGRESS;
if (progress) {
  const file = relative(process.cwd(), Bun.main);
  const write = (event: "run" | "done") =>
    appendFileSync(progress, `${event}\t${file}\t${Date.now()}\n`);
  beforeAll(() => write("run"));
  afterAll(() => write("done"));
}
