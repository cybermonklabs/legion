import { mkdtempSync, rmSync } from "node:fs";
import { constants } from "node:os";
import type { Subprocess } from "bun";
import {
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
  reaperStarted,
  reapIfAbandoned,
  startTimeOf,
  stopReaping,
} from "./harness-reaper";

const signals = ["SIGINT", "SIGTERM", "SIGHUP", "SIGQUIT"] as const;
const browserStopGraceMs = 2_000;
const cleanupGraceMs = 8_000;
const deadlineCleanupGraceMs = 4_000;

export async function runWithPrivateStack(
  [program, ...args]: readonly string[],
  start: (signal: AbortSignal) => Promise<Stack>,
  stop: (keepLogs: boolean) => Promise<void>
): Promise<number> {
  const cancellation = new AbortController();
  let connected = true;
  // Bun.spawn, not node:child_process: Bun 1.4.4's node:child_process reports a signal it names by
  // number, such as a real-time signal, as exit 0. Playwright runs under Node, so its messages are
  // JSON. Bun.spawn's own default environment is the one this process started with, and the
  // driver sets PWTEST_CACHE_DIR later, so the environment is copied as it is now.
  const browser = Bun.spawn([program, ...args], {
    detached: true,
    env: { ...process.env },
    stdio: ["ignore", "inherit", "inherit"],
    serialization: "json",
    ipc: (value) => received(value),
    onDisconnect: () => {
      connected = false;
    },
  });
  const exit = browser.exited.then(() => {
    connected = false;
  });
  const pid = browser.pid;
  const birth = startTimeOf(pid);
  const tracked = birth !== undefined ? groupKey(pid) : undefined;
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
    if (birth === undefined) {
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
      if (!cancellation.signal.aborted) {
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
  const received = (value: unknown): void => {
    if (value === privateStackAccepted && offered) {
      accepted = true;
      return;
    }
    if (value !== privateStackRequest || requested) return;
    requested = true;
    void started.then((stack) => {
      if (stack === undefined || !connected || cancellation.signal.aborted) return;
      offered = true;
      try {
        browser.send({ kind: privateStackRequest, stack: { index: stack.index, env: stack.env } });
      } catch (error) {
        const why = error instanceof Error ? error.message : String(error);
        console.error(`cross-build-run: cannot deliver the private stack: ${why}`);
        terminate();
      }
    });
  };
  for (const signal of signals) process.on(signal, shutdown);
  try {
    if (tracked !== undefined) {
      reapIfAbandoned(tracked, { group: pid, start: birth, reapGroupAfterLeaderExit: true });
    }
    await exit;
    if (stackFailed || (browser.exitCode === 0 && !accepted)) {
      if (!stackFailed)
        console.error("cross-build-run: Playwright did not accept its private stack");
    } else {
      status = endedStatus(browser);
    }
  } finally {
    terminate();
    if (externalSignal === undefined) handOffOnTimeout(cleanupGraceMs, status || 1);
    const stoppedBrowser = Promise.allSettled([exit]).then(() => {
      clearTimeout(killTimer);
      signalGroup("SIGKILL");
    });
    try {
      await Promise.all([stoppedBrowser, stopStack(status !== 0)]);
    } finally {
      clearTimeout(cleanupTimer);
      if (tracked !== undefined) stopReaping(tracked);
      for (const signal of signals) process.off(signal, shutdown);
    }
  }
  return externalSignal === undefined ? status : 128 + constants.signals[externalSignal];
}

export async function runListing(command: readonly string[]): Promise<number> {
  const listing = Bun.spawn([...command], {
    env: { ...process.env },
    stdio: ["inherit", "inherit", "inherit"],
  });
  await listing.exited;
  return endedStatus(listing);
}

function endedStatus(child: Subprocess): number {
  const signal = child.signalCode;
  if (signal === null) return child.exitCode ?? 1;
  return 128 + (typeof signal === "number" ? signal : constants.signals[signal]);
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
    process.exitCode = await runListing(command);
  } else {
    // Bazel's Bun runner removes its TMPDIR at exit, possibly before the reaper reads its list.
    void reaperStarted("/tmp");
    const cache = mkdtempSync("/dev/shm/dispatch-e2e-pw-cache-");
    const cacheKey = directoryKey(cache);
    try {
      reapIfAbandoned(cacheKey, { commands: [["rm", "-rf", "--", cache]] });
      process.env.PWTEST_CACHE_DIR = cache;
      console.error(`startup phase ${Date.now() / 1000} Playwright transform cache ${cache}`);
      let stopPool: ((keepLogs: boolean) => Promise<void>) | undefined;
      process.exitCode = await runWithPrivateStack(
        command,
        async (signal) => {
          console.error(`startup phase ${Date.now() / 1000} private stack boot begin`);
          const { startStacks, stopStacks } = await import("./harness-pool");
          stopPool = stopStacks;
          const [stack] = await startStacks(1, {
            databaseTemplate: mode === "binary" ? archive : undefined,
            signal,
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
    } finally {
      rmSync(cache, { force: true, recursive: true });
      stopReaping(cacheKey);
    }
  }
}
