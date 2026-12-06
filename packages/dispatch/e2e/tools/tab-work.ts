/**
 * `bun run measure:tab-work -- [flags]`, in `packages/dispatch`: the tab-work measure's runner.
 * `e2e/tab-work/args.ts` reads the flags; packages/dispatch/README.md ("Measuring a tab's work")
 * says what each does.
 *
 * 1. A command line it cannot read, a `DISPATCH_E2E_PROCESSES` other than `1`, and a set
 *    `PLAYWRIGHT_BASE_URL` print the usage and exit 2: the measure runs one process of its own
 *    server.
 * 2. It removes any `verdict.json`, `tab-work.jsonl` and `raw/` the run directory holds, so a row
 *    that measured nothing cannot be read from an older run's files.
 * 3. It runs `bun run build:contracts`, and `bun run build:web` unless `--web` names a built
 *    directory, which the server then serves (`DISPATCH_E2E_SERVER_WEB_DIST`, made absolute,
 *    since e2e/run-server.sh reads it from packages/envoy); without `--web` it unsets that
 *    variable, so the server serves the build it just made.
 * 4. It starts one stack on a clone of the shape's template (`startStacks(1)` with
 *    `DISPATCH_E2E_SHAPE=<its --shape>`, e2e/harness-shape.ts): the harness makes the template with
 *    `dispatch-seed`, on the Postgres `DISPATCH_E2E_PG_BIN` names or on the server of a
 *    `DATABASE_URL` the caller gave, and clones it into the stack's database, so this runner
 *    migrates no database and seeds none of its own. The subjects file is the stack's
 *    (`DISPATCH_E2E_SHAPE_SUBJECTS`).
 * 5. It runs `e2e/tab-work.e2e.ts` in Chromium against that stack, with
 *    `DISPATCH_E2E_REUSE_SERVERS=1`, `DISPATCH_E2E_TAB_WORK` naming the options file, which names
 *    the stack's subjects file, and `DISPATCH_E2E_TAB_WORK_CHROMIUM_LOG` naming the file in its
 *    scratch directory that Chromium logs to, where a renderer that crashes writes why (the row
 *    quotes it in the crash's breach).
 * 6. It reads `verdict.json`, prints the report (`e2e/tab-work/report.ts`) and exits 0, 1 or 2;
 *    a run that wrote no verdict is UNKNOWN, exit 2.
 * 7. Whatever the outcome, a SIGTERM or SIGINT included, and a SIGHUP it was not started ignoring
 *    (`scripts/signal-ignores.ts`), it stops the stack, its Postgres and the Playwright run, and
 *    removes its scratch directory; the run directory stays, with what the row wrote.
 */

import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { armsStopListener } from "../../scripts/signal-ignores";
import { startStacks, stopStacks } from "../harness-pool";
import { shapeVariable } from "../harness-shape";
import { shapeSubjectsVariable } from "../shapes";
import { parseTabWorkArgs, TAB_WORK_USAGE, USAGE_EXIT } from "../tab-work/args";
import { exitOf, readGitRun, readVerdict, reportLines } from "../tab-work/report";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

function refuse(why: string): never {
  console.error(`${TAB_WORK_USAGE}\n${why}`);
  process.exit(USAGE_EXIT);
}

/** The children running now, which an exit this process did not reach the end of stops. */
const running = new Set<ReturnType<typeof Bun.spawn>>();

/** Runs `argv` in `cwd` with this process's output, and answers its exit status. */
async function run(argv: readonly string[], cwd: string, env = process.env): Promise<number> {
  const child = Bun.spawn([...argv], {
    cwd,
    env,
    stderr: "inherit",
    stdin: "ignore",
    stdout: "inherit",
  });
  running.add(child);
  try {
    return await child.exited;
  } finally {
    running.delete(child);
  }
}

const argv = process.argv.slice(2);
const parsed = parseTabWorkArgs(argv);
if (!parsed.parsed) refuse(parsed.why);
if ((process.env.DISPATCH_E2E_PROCESSES ?? "1") !== "1") {
  refuse("the measure runs one Dispatch process: unset DISPATCH_E2E_PROCESSES");
}
if (process.env.PLAYWRIGHT_BASE_URL)
  refuse("the measure starts its own server: unset PLAYWRIGHT_BASE_URL");
const { options } = parsed;
const web = options.web === null ? null : resolve(options.web);
if (web !== null && !existsSync(join(web, "index.html"))) {
  refuse(`--web ${web} holds no index.html of a built web app`);
}
const out = options.out === null ? mkdtempSync(join(tmpdir(), "tab-work-")) : resolve(options.out);
mkdirSync(out, { recursive: true });
if (options.out === null) console.log(`tab-work: the run directory is ${out}`);
for (const stale of ["verdict.json", "tab-work.jsonl", "raw"]) {
  rmSync(join(out, stale), { force: true, recursive: true });
}

/** The run's exit, which the `finally` below keeps until everything it made is gone. */
let exit: number = 2;
// The options file and Chromium's log; the stack's Postgres is the pool's, under its own run
// directory (e2e/harness-pool.ts).
const scratch = mkdtempSync(join(tmpdir(), "twr-"));
let stacksUp = false;
/** Stops what this run started that outlives it: each child still running and the scratch
 *  directory. It runs as this process exits, and before a signal ends it. */
function stopLeftovers(): void {
  for (const child of running) child.kill("SIGKILL");
  rmSync(scratch, { force: true, recursive: true });
}
process.on("exit", stopLeftovers);
// A signal's default action ends this process with no `exit` event and short of the `finally`
// below, so each of these stops what the run started and then sends the signal again. While the
// stack is up, the harness pool answers SIGTERM and SIGHUP itself (`e2e/harness-pool.ts`): it
// stops the stack and sends the signal again, which then finds this listener alone. A signal this
// process was started with ignored gets no listener, as the pool arms none
// (`scripts/signal-ignores.ts`), and a repeat while the stop runs changes nothing.
const endSignals = ["SIGTERM", "SIGINT", "SIGHUP"] as const;
let ending = false;
const onEndSignal = (signal: (typeof endSignals)[number]): void => {
  for (const child of running) child.kill("SIGKILL");
  if (ending || process.listenerCount(signal) > 1) return;
  ending = true;
  void (async () => {
    if (stacksUp) await stopStacks(false);
    stopLeftovers();
    for (const each of endSignals) process.off(each, onEndSignal);
    process.kill(process.pid, signal);
  })();
};
for (const signal of endSignals) {
  if (armsStopListener(signal)) process.on(signal, onEndSignal);
}
try {
  if ((await run(["bun", "run", "build:contracts"], dispatchPackage)) !== 0) {
    throw new Error("bun run build:contracts failed");
  }
  if (web === null) {
    // A caller's own built directory would be served over the build made here.
    delete process.env.DISPATCH_E2E_SERVER_WEB_DIST;
    if ((await run(["bun", "run", "build:web"], dispatchPackage)) !== 0) {
      throw new Error("bun run build:web failed");
    }
  } else {
    process.env.DISPATCH_E2E_SERVER_WEB_DIST = web;
  }
  // The stack's server starts on a clone of the shape's template, which the harness makes with
  // `dispatch-seed` (e2e/harness-shape.ts); this runner seeds and migrates nothing itself.
  const [stack] = await startStacks(1, {
    env: { ...process.env, [shapeVariable]: options.shape },
  });
  stacksUp = true;
  if (stack === undefined) throw new Error("the harness started no stack");
  const subjectsFile = stack.env[shapeSubjectsVariable];
  if (subjectsFile === undefined) throw new Error("the stack names no subjects file");
  const runMeta = readGitRun(dispatchPackage, options.web === null ? "head build" : options.web);
  const optionsFile = join(scratch, "options.json");
  writeFileSync(
    optionsFile,
    `${JSON.stringify({
      argv,
      commit: runMeta.commit,
      dirty: runMeta.dirty,
      out,
      subjects: subjectsFile,
      web: runMeta.web,
    })}\n`
  );
  const playwright = await run(
    [
      "bunx",
      "playwright",
      "test",
      "--config",
      "e2e/playwright.config.ts",
      "--project=chromium",
      "e2e/tab-work.e2e.ts",
      "--workers=1",
      // The measure writes raw/, tab-work.jsonl and verdict.json itself, while Playwright's
      // DOM-snapshot trace copies every card of a large shape inside the renderer.
      "--trace=off",
    ],
    dispatchPackage,
    {
      ...process.env,
      ...stack.env,
      DISPATCH_E2E_REUSE_SERVERS: "1",
      DISPATCH_E2E_TAB_WORK: optionsFile,
      DISPATCH_E2E_TAB_WORK_CHROMIUM_LOG: join(scratch, "chromium.log"),
    }
  );
  const verdictFile = join(out, "verdict.json");
  if (!existsSync(verdictFile)) {
    console.log(
      `tab-work: UNKNOWN: the row wrote no verdict.json (Playwright exited ${playwright})`
    );
  } else {
    const verdict = readVerdict(readFileSync(verdictFile, "utf8"));
    for (const line of reportLines(verdict)) console.log(line);
    exit = exitOf(verdict);
  }
} catch (error) {
  console.log(`tab-work: UNKNOWN: ${error instanceof Error ? error.message : String(error)}`);
  exit = 2;
} finally {
  if (stacksUp) await stopStacks(false);
  rmSync(scratch, { force: true, recursive: true });
}
process.exit(exit);
