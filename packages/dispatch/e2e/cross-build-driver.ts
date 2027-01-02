import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdtempSync, rmSync } from "node:fs";
import { constants } from "node:os";
import type { JSONReport } from "@playwright/test/reporter";
import {
  browserExitCode,
  previousPgDigestVariable,
  previousPgKeyVariable,
  previousPgTemplateVariable,
  privateStackAccepted,
  privateStackRequest,
  supervisedStackVariable,
} from "./cross-build-channel";
import type { Stack } from "./harness-pool";
import {
  directoryKey,
  groupKey,
  procStat,
  reaperStarted,
  reapIfAbandoned,
  startTimeOf,
  stopReaping,
} from "./harness-reaper";
import { tearDown, withTeardown } from "./teardown-errors";

const signals = ["SIGINT", "SIGTERM", "SIGHUP", "SIGQUIT"] as const;
const browserStopGraceMs = 2_000;
const browserCloseGraceMs = 2_000;
const cleanupGraceMs = 8_000;
const deadlineCleanupGraceMs = 4_000;

export async function runWithPrivateStack(
  [program, ...args]: readonly string[],
  start: (signal: AbortSignal) => Promise<Stack>,
  stop: (keepLogs: boolean) => Promise<void>
): Promise<number> {
  const cancellation = new AbortController();
  const browser = spawn(program, args, {
    detached: true,
    stdio: ["ignore", "inherit", "inherit", "ipc"],
  });
  const reportedExit = Promise.withResolvers<[number, null]>();
  let closeTimer: NodeJS.Timeout | undefined;
  const exit = Promise.race([
    once(browser, "close") as Promise<[number | null, NodeJS.Signals | null]>,
    reportedExit.promise,
  ]).finally(() => clearTimeout(closeTimer));
  // The child can fail first, including before Playwright sends its request.
  void exit.catch(() => {});
  const pid = browser.pid;
  const birth = startTimeOf(pid);
  const tracked = pid !== undefined && birth !== undefined ? groupKey(pid) : undefined;
  let killTimer: NodeJS.Timeout | undefined;
  let cleanupTimer: NodeJS.Timeout | undefined;
  let accepted = false;
  let offered = false;
  let requested = false;
  let stackFailed = false;
  let externalSignal: NodeJS.Signals | undefined;
  let cleanup: Promise<void> | undefined;
  let status = 1;
  const signalGroup = (signal: NodeJS.Signals): void => {
    if (pid === undefined || birth === undefined) {
      browser.kill(signal);
      return;
    }
    const owner = startTimeOf(pid);
    if (owner !== undefined && owner !== birth) return;
    try {
      process.kill(-pid, signal);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
    }
  };
  const terminate = () => {
    cancellation.abort();
    if (killTimer !== undefined || browser.exitCode !== null || browser.signalCode !== null) return;
    // Playwright workers belong to this process group. Give them the usual interrupt first.
    signalGroup("SIGINT");
    killTimer = setTimeout(() => signalGroup("SIGKILL"), browserStopGraceMs);
    killTimer.unref();
  };
  const started = Promise.resolve().then(async () => {
    try {
      return await start(cancellation.signal);
    } catch (error) {
      if (cancellation.signal.aborted) {
        // The run fails already: its browser command ended, or a signal came, before the stack did.
        console.error(`cross-build private stack start ended after the run was canceled: ${error}`);
      } else {
        stackFailed = true;
        console.error(`cross-build private stack failed: ${error}`);
        terminate();
      }
      return undefined;
    }
  });
  const stopStack = (keepLogs: boolean): Promise<void> => {
    cleanup ??= started.then(() => stop(keepLogs || process.env.DISPATCH_E2E_KEEP_LOGS === "1"));
    // A signal can start cleanup before the finally block awaits it.
    void cleanup.catch(() => {});
    return cleanup;
  };
  const handOffOnTimeout = (grace: number, exitStatus: number): void => {
    clearTimeout(cleanupTimer);
    cleanupTimer = setTimeout(() => {
      console.error("cross-build-run: cleanup exceeded its grace; the reaper will finish it");
      // Keep the process group and server cleanup entries armed for the reaper.
      process.exit(exitStatus);
    }, grace);
  };
  const shutdown = (signal: NodeJS.Signals): void => {
    if (externalSignal !== undefined && signal === "SIGTERM") process.exit(143);
    externalSignal ??= signal;
    terminate();
    handOffOnTimeout(deadlineCleanupGraceMs, 128 + constants.signals[externalSignal]);
    void stopStack(true);
  };
  const endUnlessClosed = (code: number): void => {
    closeTimer ??= setTimeout(() => {
      const state = pid === undefined || procStat(pid)?.ended !== false ? "had ended" : "still ran";
      console.error(
        `cross-build-run: Playwright exited ${code}, and its process ${state} ` +
          `${browserCloseGraceMs} ms later without closing; the run ends with that code`
      );
      signalGroup("SIGKILL");
      reportedExit.resolve([code, null]);
    }, browserCloseGraceMs);
  };
  browser.on("message", (value) => {
    if (value === privateStackAccepted && offered) {
      accepted = true;
      return;
    }
    const code = browserExitCode(value);
    if (code !== undefined) {
      endUnlessClosed(code);
      return;
    }
    if (value !== privateStackRequest || requested) return;
    requested = true;
    void started.then((stack) => {
      if (stack === undefined || !browser.connected || cancellation.signal.aborted) return;
      offered = true;
      browser.send(
        { kind: privateStackRequest, stack: { index: stack.index, env: stack.env } },
        (error) => {
          if (error) {
            console.error(`cross-build-run: cannot deliver the private stack: ${error.message}`);
            terminate();
          }
        }
      );
    });
  });
  for (const signal of signals) process.on(signal, shutdown);
  let failure: { readonly error: unknown } | undefined;
  try {
    if (tracked !== undefined) {
      reapIfAbandoned(tracked, { group: pid, start: birth, reapGroupAfterLeaderExit: true });
    }
    const [code, signal] = await exit;
    if (stackFailed || (code === 0 && !accepted)) {
      if (!stackFailed)
        console.error("cross-build-run: Playwright did not accept its private stack");
    } else {
      status = code ?? (signal === null ? 1 : 128 + constants.signals[signal]);
    }
  } catch (error) {
    failure = { error };
  }
  terminate();
  if (externalSignal === undefined) handOffOnTimeout(cleanupGraceMs, status || 1);
  // The browser command and the stack stop side by side; the steps below wait for each.
  const browserStopped = Promise.allSettled([exit]).then(() => {
    clearTimeout(killTimer);
    signalGroup("SIGKILL");
    // Only after the group is gone: the reaper ends a group this process could not.
    if (tracked !== undefined) stopReaping(tracked);
  });
  const stackStopped = stopStack(status !== 0);
  await tearDown(
    failure,
    [
      ["the stop of the browser command", () => browserStopped],
      ["the stop of the private stack", () => stackStopped],
      [
        "the removal of the cleanup deadline and the signal handlers",
        () => {
          clearTimeout(cleanupTimer);
          for (const signal of signals) process.off(signal, shutdown);
        },
      ],
    ],
    "cross-build-run"
  );
  return externalSignal === undefined ? status : 128 + constants.signals[externalSignal];
}

// Runs `run` with Playwright's transform cache in `cache`, then removes the cache, also after `run`
// failed, and throws each failure, the run's own first. The reaper removes a cache left behind.
export function withTransformCache<T>(
  cache: string,
  run: () => Promise<T>,
  remove: (path: string) => void = (path) => rmSync(path, { force: true, recursive: true })
): Promise<T> {
  const key = directoryKey(cache);
  return withTeardown("cross-build-run", async () => {
    reapIfAbandoned(key, { commands: [["rm", "-rf", "--", cache]] });
    return await run();
  }, [
    [
      `the removal of Playwright's transform cache ${cache}`,
      () => {
        remove(cache);
        // Only after the removal: the reaper removes a cache that is left.
        stopReaping(key);
      },
    ],
  ]);
}

export function requireExecutedCases(
  stats: Pick<JSONReport["stats"], "expected" | "skipped">
): void {
  if (!(stats.expected > 0 && stats.skipped === 0)) {
    throw new Error(`cross-build-run: every selected case must run: ${JSON.stringify(stats)}`);
  }
}

interface ReportSuite {
  readonly specs: readonly {
    readonly title: string;
    readonly tests: readonly { readonly results: readonly unknown[] }[];
  }[];
  readonly suites?: readonly ReportSuite[];
}

// A target that runs one case per stack (DISPATCH_E2E_TERMINAL_CASE=1) leaves a Dispatch process
// stopped after that case, so no second case and no retry may run on the stack.
export function requireOneTerminalCase(suites: readonly ReportSuite[]): void {
  const runs: string[] = [];
  const walk = (suite: ReportSuite): void => {
    for (const spec of suite.specs) {
      for (const run of spec.tests) runs.push(`${spec.title} (${run.results.length} results)`);
    }
    for (const inner of suite.suites ?? []) walk(inner);
  };
  for (const suite of suites) walk(suite);
  if (runs.length !== 1 || !runs[0]?.endsWith(" (1 results)")) {
    throw new Error(
      `cross-build-run: a terminal-case target runs exactly one case once, not ${JSON.stringify(runs)}`
    );
  }
}

if (import.meta.main) {
  const mode = process.env[supervisedStackVariable];
  if (mode !== "web" && mode !== "binary") {
    throw new Error("cross-build-run: the private stack needs web or binary mode");
  }
  const archive = process.env[previousPgTemplateVariable];
  const key = process.env[previousPgKeyVariable];
  const digest = process.env[previousPgDigestVariable];
  if (mode === "binary") {
    if (!archive || !key || !digest || !process.env.DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE) {
      throw new Error(
        "cross-build-run: the previous PostgreSQL archive needs its key, digest and release"
      );
    }
    if (!process.env.DISPATCH_E2E_BINARY_B) {
      throw new Error("cross-build-run: binary mode needs the earlier executable");
    }
  } else if (
    archive !== undefined ||
    key !== undefined ||
    digest !== undefined ||
    process.env.DISPATCH_E2E_BINARY_B !== undefined
  ) {
    throw new Error("The web pair uses two current executables and no earlier database");
  } else if (!process.env.DISPATCH_E2E_PG_TEMPLATE) {
    throw new Error("The web pair starts from the prebuilt database: set DISPATCH_E2E_PG_TEMPLATE");
  }
  if (process.env.DISPATCH_E2E_PROCESSES !== "2" || !process.env.DISPATCH_E2E_WEB_DIST_B) {
    throw new Error("cross-build-run: the private stack needs two servers and two web builds");
  }
  if (!/^[1-9]\d*$/.test(process.env.DISPATCH_E2E_PG_CONNECTIONS ?? "")) {
    throw new Error("cross-build-run: the stack needs a connection count from the built server");
  }
  const { harnessVariables, stacksVariable } = await import("./harness-ports");
  const { controlPortVariable, processLogVariable } = await import("./process-control");
  for (const name of [
    "PLAYWRIGHT_BASE_URL",
    "DATABASE_URL",
    stacksVariable,
    controlPortVariable,
    processLogVariable,
    ...Object.values(harnessVariables),
  ]) {
    if (process.env[name]) throw new Error(`cross-build-run: ${name} would reuse another stack`);
  }
  if (
    process.env.DISPATCH_E2E_REUSE_SERVERS === "1" ||
    process.env.DISPATCH_E2E_LAYOUT_SHARD === "1"
  ) {
    throw new Error("cross-build-run: the release comparison requires starting a private stack");
  }
  const command = [
    "node",
    "node_modules/@playwright/test/cli.js",
    "test",
    ...process.argv.slice(2),
  ];
  if (command.includes("--list")) {
    const listing = spawn(command[0], command.slice(1), { stdio: "inherit" });
    const [code] = (await once(listing, "exit")) as [number | null];
    process.exitCode = code ?? 1;
  } else {
    // Bazel's Bun runner removes its TMPDIR at exit, possibly before the reaper reads its list.
    void reaperStarted("/tmp");
    const cache = mkdtempSync("/dev/shm/dispatch-e2e-pw-cache-");
    process.exitCode = await withTransformCache(cache, async () => {
      process.env.PWTEST_CACHE_DIR = cache;
      console.error(`startup phase ${Date.now() / 1000} Playwright transform cache ${cache}`);
      let stopPool: ((keepLogs: boolean) => Promise<void>) | undefined;
      return await runWithPrivateStack(
        command,
        async (signal) => {
          console.error(`startup phase ${Date.now() / 1000} private stack boot begin`);
          const { startStacks, stopStacks } = await import("./harness-pool");
          stopPool = stopStacks;
          const [stack] = await startStacks(1, {
            databaseTemplate: mode === "binary" ? archive : process.env.DISPATCH_E2E_PG_TEMPLATE,
            signal,
            // requireOneTerminalCase below holds such a run to one case.
            terminalCase: process.env.DISPATCH_E2E_TERMINAL_CASE === "1",
          });
          if (stack === undefined)
            throw new Error("The cross-build supervisor did not start a stack");
          console.error(`startup phase ${Date.now() / 1000} private stack boot end`);
          return stack;
        },
        async (keepLogs) => {
          await stopPool?.(keepLogs);
        }
      );
    });
    if (process.exitCode === 0 && process.env.DISPATCH_E2E_REQUIRE_ALL_CASES === "1") {
      const report: JSONReport = await Bun.file(
        `${process.env.TEST_UNDECLARED_OUTPUTS_DIR}/playwright-report.json`
      ).json();
      requireExecutedCases(report.stats);
    }
    if (process.env.DISPATCH_E2E_TERMINAL_CASE === "1") {
      const report = Bun.file(`${process.env.TEST_UNDECLARED_OUTPUTS_DIR}/playwright-report.json`);
      // A failed run that wrote no report fails already; any report it wrote is checked too.
      if (process.exitCode === 0 || (await report.exists())) {
        requireOneTerminalCase(((await report.json()) as JSONReport).suites);
      }
    }
  }
}
