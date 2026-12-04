/**
 * `bun run measure:tab-work -- [flags]`, in `packages/dispatch`: the tab-work measure's runner.
 * `e2e/tab-work/args.ts` reads the flags; packages/dispatch/README.md ("Measuring a tab's work")
 * says what each does.
 *
 * 1. A command line it cannot read, `DISPATCH_E2E_PROCESSES=2` and `PLAYWRIGHT_BASE_URL` print the
 *    usage and exit 2: the measure runs one process of its own server.
 * 2. It removes any `verdict.json` and `tab-work.jsonl` the run directory holds, so a row that
 *    measured nothing cannot be read from an older run's file.
 * 3. It runs `bun run build:contracts`, and `bun run build:web` unless `--web` names a built
 *    directory, which the server then serves (`DISPATCH_E2E_SERVER_WEB_DIST`, made absolute,
 *    since e2e/run-server.sh reads it from packages/envoy).
 * 4. It writes the shape's counts (`shapes:counts`) into the run directory, starts a Postgres of
 *    its own under `$TMPDIR` (`DISPATCH_E2E_PG_BIN`, e2e/harness-postgres.ts), never the pod's
 *    shared server, and seeds it with `go run ./cmd/dispatch-seed --counts --subjects` in
 *    packages/envoy.
 * 5. It starts one stack on that database (`startStacks(1)`, which starts no second Postgres when
 *    `DATABASE_URL` names one) and runs `e2e/tab-work.e2e.ts` in Chromium against it, with
 *    `DISPATCH_E2E_REUSE_SERVERS=1` and `DISPATCH_E2E_TAB_WORK` naming the options file.
 * 6. It reads `verdict.json`, prints the report (`e2e/tab-work/report.ts`) and exits 0, 1 or 2;
 *    a run that wrote no verdict is UNKNOWN, exit 2.
 * 7. Whatever the outcome, it stops the stack and its Postgres and removes every path it made.
 */

import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { startStacks, stopStacks } from "../harness-pool";
import { stackPostgres } from "../harness-postgres";
import { parseTabWorkArgs, TAB_WORK_USAGE, USAGE_EXIT } from "../tab-work/args";
import { exitOf, readVerdict, reportLines } from "../tab-work/report";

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
for (const stale of ["verdict.json", "tab-work.jsonl"]) rmSync(join(out, stale), { force: true });

/** The run's exit, which the `finally` below keeps until everything it made is gone. */
let exit: number = 2;
// Short, so the Postgres socket's path stays inside a unix socket's 107 bytes.
const scratch = mkdtempSync(join(tmpdir(), "twr-"));
let stopDatabase: (() => Promise<void>) | undefined;
let stacksUp = false;
// A SIGTERM or SIGINT ends this process from the harness pool's own listener, which stops the
// stack and exits without reaching the `finally` below: the Playwright run and this run's
// Postgres would then be left. So the exit stops both, by process and by data directory.
process.on("exit", () => {
  for (const child of running) child.kill("SIGKILL");
  if (!existsSync(scratch)) return;
  const pgBin = process.env.DISPATCH_E2E_PG_BIN ?? "";
  if (pgBin !== "") {
    const dataDir = join(scratch, "worker-0", "pgdata");
    Bun.spawnSync([join(pgBin, "pg_ctl"), "stop", "-m", "immediate", "-D", dataDir]);
  }
  rmSync(scratch, { force: true, recursive: true });
});
try {
  if ((await run(["bun", "run", "build:contracts"], dispatchPackage)) !== 0) {
    throw new Error("bun run build:contracts failed");
  }
  if (web === null) {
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
    throw new Error("set DISPATCH_E2E_PG_BIN to a directory holding initdb and pg_ctl");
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
  writeFileSync(optionsFile, `${JSON.stringify({ argv, out, subjects: subjectsFile })}\n`);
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
    ],
    dispatchPackage,
    {
      ...process.env,
      ...stack.env,
      DISPATCH_E2E_REUSE_SERVERS: "1",
      DISPATCH_E2E_TAB_WORK: optionsFile,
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
  await stopDatabase?.();
  rmSync(scratch, { force: true, recursive: true });
}
process.exit(exit);
