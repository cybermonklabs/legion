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
 * 4. It writes the shape's counts (`shapes:counts`) into the run directory, starts a Postgres of
 *    its own under `$TMPDIR` (`DISPATCH_E2E_PG_BIN`, e2e/harness-postgres.ts), never the pod's
 *    shared server, and seeds it with `go run ./cmd/dispatch-seed --counts --subjects` in
 *    packages/envoy.
 * 5. It starts one stack on that database (`startStacks(1)`, which starts no second Postgres when
 *    `DATABASE_URL` names one) and runs `e2e/tab-work.e2e.ts` in Chromium against it, with
 *    `DISPATCH_E2E_REUSE_SERVERS=1`, `DISPATCH_E2E_TAB_WORK` naming the options file, and
 *    `DISPATCH_E2E_TAB_WORK_CHROMIUM_LOG` naming the file in its scratch directory that Chromium
 *    logs to, where a renderer that crashes writes why (the row quotes it in the crash's breach).
 * 6. It reads `verdict.json`, prints the report (`e2e/tab-work/report.ts`) and exits 0, 1 or 2;
 *    a run that wrote no verdict is UNKNOWN, exit 2.
 * 7. Whatever the outcome, a SIGTERM or SIGINT included, and a SIGHUP it was not started ignoring
 *    (`e2e/signal-ignores.ts`), it stops the stack, its Postgres and the Playwright run, and
 *    removes its scratch directory; the run directory stays, with what the row wrote. A step of
 *    that cleanup that fails is printed, and the exit stays the one the verdict gave.
 */

import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { startStacks, stopStacks } from "../harness-pool";
import { pgBinVariable, stackPostgres } from "../harness-postgres";
import { armsStopListener } from "../signal-ignores";
import { parseTabWorkArgs, TAB_WORK_USAGE, USAGE_EXIT } from "../tab-work/args";
import { exitOf, readGitRun, readVerdict, reportLines } from "../tab-work/report";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const envoyPackage = fileURLToPath(new URL("../../../envoy", import.meta.url));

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

/** Runs one step of the cleanup, printing its failure rather than letting it replace the run's
 *  exit. */
async function cleanUp(what: string, step: () => unknown): Promise<void> {
  try {
    await step();
  } catch (error) {
    console.error(
      `tab-work: ${what} failed: ${error instanceof Error ? error.message : String(error)}`
    );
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
// Read before the run writes into the run directory, which may lie inside the checkout: what the
// run writes there is no change of the checkout it measured.
const runMeta = {
  ...readGitRun(dispatchPackage),
  web: options.web === null ? "head build" : options.web,
};
const out = options.out === null ? mkdtempSync(join(tmpdir(), "tab-work-")) : resolve(options.out);
mkdirSync(out, { recursive: true });
if (options.out === null) console.log(`tab-work: the run directory is ${out}`);
for (const stale of ["verdict.json", "tab-work.jsonl", "raw"]) {
  rmSync(join(out, stale), { force: true, recursive: true });
}

/** The run's exit, which the `finally` below keeps until everything it made is gone. */
let exit: number = 2;
// Short, so the Postgres socket's path stays inside a unix socket's 107 bytes.
const scratch = mkdtempSync(join(tmpdir(), "twr-"));
let stopDatabase: (() => Promise<void>) | undefined;
let stacksUp = false;
/** Stops what this run started that outlives it: each child still running, the run's Postgres
 *  by its data directory (a server mid-start has no `stopDatabase` yet), and the scratch
 *  directory. It runs as this process exits, and before a signal ends it. */
function stopLeftovers(): void {
  for (const child of running) child.kill("SIGKILL");
  if (!existsSync(scratch)) return;
  const pgBin = process.env[pgBinVariable] ?? "";
  if (pgBin !== "") {
    const dataDir = join(scratch, "worker-0", "pgdata");
    Bun.spawnSync([join(pgBin, "pg_ctl"), "stop", "-m", "immediate", "-D", dataDir]);
  }
  rmSync(scratch, { force: true, recursive: true });
}
process.on("exit", stopLeftovers);
// A signal's default action ends this process with no `exit` event and short of the `finally`
// below, so each of these stops what the run started and then sends the signal again. While the
// stack is up, the harness pool answers SIGTERM and SIGHUP itself (`e2e/harness-pool.ts`): it
// stops the stack and sends the signal again, which then finds this listener alone. A signal this
// process was started with ignored gets no listener, as the pool arms none
// (`e2e/signal-ignores.ts`), and a repeat while the stop runs changes nothing.
const endSignals = ["SIGTERM", "SIGINT", "SIGHUP"] as const;
let ending = false;
const onEndSignal = (signal: (typeof endSignals)[number]): void => {
  for (const child of running) child.kill("SIGKILL");
  if (ending || process.listenerCount(signal) > 1) return;
  ending = true;
  void (async () => {
    if (stacksUp) await stopStacks(false);
    await stopDatabase?.().catch(() => {});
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
  const countsFile = join(out, "counts.json");
  const subjectsFile = join(out, "subjects.json");
  if (
    (await run(
      ["bun", "e2e/shapes/counts.ts", "--shape", options.shape, "--out", countsFile],
      dispatchPackage
    )) !== 0
  ) {
    throw new Error("shapes:counts failed");
  }
  const provider = stackPostgres({
    dir: scratch,
    env: process.env,
    run: `tab-work-${process.pid}`,
  });
  if (provider === undefined) {
    throw new Error(`set ${pgBinVariable} to a directory holding initdb and pg_ctl`);
  }
  const database = await provider.start(0);
  stopDatabase = () => database.stop(false);
  const seed = [
    "go",
    "run",
    "./cmd/dispatch-seed",
    "--counts",
    countsFile,
    "--database-url",
    database.url,
    "--subjects",
    subjectsFile,
  ];
  if ((await run(seed, envoyPackage)) !== 0) throw new Error("dispatch-seed failed");
  const [stack] = await startStacks(1, { env: { ...process.env, DATABASE_URL: database.url } });
  stacksUp = true;
  if (stack === undefined) throw new Error("the harness started no stack");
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
  if (stacksUp) await cleanUp("stopping the stack", () => stopStacks(false));
  await cleanUp("stopping the run's Postgres", () => stopDatabase?.());
  await cleanUp("removing the scratch directory", () =>
    rmSync(scratch, { force: true, recursive: true })
  );
}
process.exit(exit);
