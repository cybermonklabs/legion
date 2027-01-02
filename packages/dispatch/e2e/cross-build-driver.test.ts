import { expect, test } from "bun:test";
import { mkdtemp, readFile, rm, stat } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import {
  requireExecutedCases,
  requireOneTerminalCase,
  runWithPrivateStack,
  withTransformCache,
} from "./cross-build-driver";
import { procStat } from "./harness-reaper";

const protocol = fileURLToPath(new URL("./cross-build-channel.ts", import.meta.url));
const driver = fileURLToPath(new URL("./cross-build-driver.ts", import.meta.url));

const noEarlierDatabase = "The web pair uses two current executables and no earlier database";

test.each([
  ["an earlier executable", { DISPATCH_E2E_BINARY_B: "/another/dispatch" }, noEarlierDatabase],
  [
    "an earlier database archive",
    { DISPATCH_E2E_PREVIOUS_PG_TEMPLATE: "/another/pg.tar.gz" },
    noEarlierDatabase,
  ],
  [
    "an empty earlier database archive path",
    { DISPATCH_E2E_PREVIOUS_PG_TEMPLATE: "" },
    noEarlierDatabase,
  ],
  [
    "a start with no prebuilt database",
    { DISPATCH_E2E_PG_TEMPLATE: "" },
    "The web pair starts from the prebuilt database",
  ],
] as const)("the web pair refuses %s before starting Playwright", async (_name, input, refusal) => {
  const child = Bun.spawn([process.execPath, driver], {
    env: Object.assign(
      {
        DISPATCH_E2E_SUPERVISED_STACK: "web",
        DISPATCH_E2E_PROCESSES: "2",
        DISPATCH_E2E_PG_CONNECTIONS: "12",
        DISPATCH_E2E_PG_TEMPLATE: "/prebuilt/pg.tar",
        DISPATCH_E2E_WEB_DIST_B: "/earlier/web",
      },
      input
    ),
    stdout: "ignore",
    stderr: "pipe",
  });
  const [status, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
  expect(status).toBe(1);
  expect(stderr).toContain(refusal);
});

const client = `
  import { writeFileSync } from "node:fs";
  const { receivePrivateStack } = await import(process.argv[1]);
  writeFileSync(process.argv[2], "the browser command started");
  try {
    const stack = await receivePrivateStack(["TEST_CONTROL_PORT"]);
    process.exit(stack.env.DATABASE_URL === "the private database" &&
      stack.env.TEST_CONTROL_PORT === "14033" ? 0 : 4);
  } catch (error) {
    process.exit(String(error).includes("invalid private stack") ? 9 : 5);
  }
`;

function untilAborted(signal: AbortSignal): Promise<void> {
  if (signal.aborted) return Promise.resolve();
  const done = Promise.withResolvers<void>();
  signal.addEventListener("abort", () => done.resolve(), { once: true });
  return done.promise;
}

test.each([
  ["waits for its own control port", { TEST_CONTROL_PORT: "14033" }, 0, false],
  ["refuses a stack missing its control port", {}, 9, true],
] as const)("Playwright %s", async (_name, ports, expectedStatus, expectedKeepLogs) => {
  const temporary = await mkdtemp(join(tmpdir(), "cross-build-supervisor-"));
  const started = join(temporary, "browser-started");
  let stopped: boolean | undefined;
  try {
    const status = await runWithPrivateStack(
      ["node", "--input-type=module", "-e", client, protocol, started],
      async (signal) => {
        const limit = Date.now() + 3_000;
        while (!(await stat(started).catch(() => undefined))) {
          if (Date.now() >= limit || signal.aborted) throw new Error("browser did not start first");
          await sleep(10);
        }
        return { index: 0, env: Object.assign({ DATABASE_URL: "the private database" }, ports) };
      },
      async (keepLogs) => {
        stopped = keepLogs;
      }
    );
    expect(status).toBe(expectedStatus);
    expect(stopped).toBe(expectedKeepLogs);
  } finally {
    await rm(temporary, { recursive: true, force: true });
  }
});

async function expectGone(pid: number): Promise<void> {
  const limit = Date.now() + 3_000;
  while (procStat(pid)?.ended === false) {
    if (Date.now() >= limit) throw new Error(`process ${pid} still runs`);
    await sleep(10);
  }
}

const staysAfterItsExitEvent = `
  import { writeFileSync } from "node:fs";
  const { receivePrivateStack } = await import(process.argv[1]);
  writeFileSync(process.argv[2], String(process.pid));
  await receivePrivateStack(["TEST_CONTROL_PORT"]);
  process.on("SIGINT", () => {});
  process.on("exit", () => Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0));
  process.exit(Number(process.argv[3]));
`;

test.each([
  ["passed", 0, false],
  ["failed", 1, true],
] as const)(
  "a browser command that %s and then does not close ends the run with its own exit code",
  async (_name, exitCode, expectedKeepLogs) => {
    const temporary = await mkdtemp(join(tmpdir(), "cross-build-supervisor-"));
    const pidFile = join(temporary, "browser-pid");
    let stopped: boolean | undefined;
    try {
      const status = await runWithPrivateStack(
        [
          "node",
          "--input-type=module",
          "-e",
          staysAfterItsExitEvent,
          protocol,
          pidFile,
          String(exitCode),
        ],
        async () => ({
          index: 0,
          env: { DATABASE_URL: "the private database", TEST_CONTROL_PORT: "14033" },
        }),
        async (keepLogs) => {
          stopped = keepLogs;
        }
      );
      expect(status).toBe(exitCode);
      expect(stopped).toBe(expectedKeepLogs);
      const pid = Number(await readFile(pidFile, "utf8"));
      expect(pid).toBeGreaterThan(0);
      await expectGone(pid);
    } finally {
      await rm(temporary, { recursive: true, force: true });
    }
  },
  15_000
);

test("a stack stop that fails fails the run after its browser command passed", async () => {
  const temporary = await mkdtemp(join(tmpdir(), "cross-build-supervisor-"));
  const started = join(temporary, "browser-started");
  try {
    const run = runWithPrivateStack(
      ["node", "--input-type=module", "-e", client, protocol, started],
      async () => {
        const limit = Date.now() + 3_000;
        while (!(await stat(started).catch(() => undefined))) {
          if (Date.now() >= limit) throw new Error("browser did not start first");
          await sleep(10);
        }
        return {
          index: 0,
          env: { DATABASE_URL: "the private database", TEST_CONTROL_PORT: "14033" },
        };
      },
      async () => {
        throw new Error("planted: the stack's database did not stop");
      }
    );
    await expect(run).rejects.toThrow("planted: the stack's database did not stop");
  } finally {
    await rm(temporary, { recursive: true, force: true });
  }
});

function messagesOf(failure: unknown): string[] {
  return failure instanceof AggregateError
    ? failure.errors.map((error: unknown) => String((error as Error).message))
    : [String((failure as Error).message)];
}

test("the transform cache removal runs after a failed stack stop, and the run throws both, the stop first", async () => {
  const temporary = await mkdtemp(join(tmpdir(), "cross-build-supervisor-"));
  const started = join(temporary, "browser-started");
  const cache = join(temporary, "cache");
  const removed: string[] = [];
  try {
    const failure = await withTransformCache(
      cache,
      () =>
        runWithPrivateStack(
          ["node", "--input-type=module", "-e", client, protocol, started],
          async () => {
            const limit = Date.now() + 3_000;
            while (!(await stat(started).catch(() => undefined))) {
              if (Date.now() >= limit) throw new Error("browser did not start first");
              await sleep(10);
            }
            return {
              index: 0,
              env: { DATABASE_URL: "the private database", TEST_CONTROL_PORT: "14033" },
            };
          },
          async () => {
            throw new Error("planted: the stack's database did not stop");
          }
        ),
      (path) => {
        removed.push(path);
        throw new Error("planted: the transform cache was not removed");
      }
    ).then(
      () => undefined,
      (error: unknown) => error
    );
    expect(removed).toEqual([cache]);
    expect(failure).toBeInstanceOf(AggregateError);
    const messages = messagesOf(failure);
    expect(messages).toHaveLength(2);
    expect(messages[0]).toContain("planted: the stack's database did not stop");
    expect(messages[1]).toContain("planted: the transform cache was not removed");
  } finally {
    await rm(temporary, { recursive: true, force: true });
  }
});

test("a browser command that cannot start fails the run with its own error first, then the stack stop's", async () => {
  let stopped = false;
  const failure = await runWithPrivateStack(
    ["/nonexistent/cross-build-browser-command"],
    async (signal) => {
      await untilAborted(signal);
      throw new Error("startup aborted");
    },
    async () => {
      stopped = true;
      throw new Error("planted: the stack's bus did not stop");
    }
  ).then(
    () => undefined,
    (error: unknown) => error
  );
  expect(stopped).toBe(true);
  expect(failure).toBeInstanceOf(AggregateError);
  const messages = messagesOf(failure);
  expect(messages).toHaveLength(2);
  expect(messages[0]).toContain("ENOENT");
  expect(messages[1]).toContain("planted: the stack's bus did not stop");
});

test("a browser command that exits early cancels private stack startup", async () => {
  let canceled = false;
  let stopped: boolean | undefined;
  const status = await runWithPrivateStack(
    ["node", "-e", "process.exit(7)"],
    async (signal) => {
      await untilAborted(signal);
      canceled = true;
      throw new Error("startup aborted");
    },
    async (keepLogs) => {
      stopped = keepLogs;
    }
  );
  expect(status).toBe(7);
  expect(canceled).toBe(true);
  expect(stopped).toBe(true);
});

test("a successful browser exit cannot hide a skipped required case", () => {
  expect(() => requireExecutedCases({ expected: 0, skipped: 1 })).toThrow();
  expect(() => requireExecutedCases({ expected: 1, skipped: 2 })).toThrow();
  expect(() => requireExecutedCases({ expected: 0, skipped: 0 })).toThrow();
  requireExecutedCases({ expected: 3, skipped: 0 });
});

test("a terminal-case target runs exactly one case exactly once", () => {
  const spec = (title: string, ...results: number[]) => ({
    title,
    tests: results.map((count) => ({ results: Array.from({ length: count }, () => ({})) })),
  });
  expect(() => requireOneTerminalCase([])).toThrow();
  expect(() => requireOneTerminalCase([{ specs: [spec("returning tab")] }])).toThrow();
  expect(() => requireOneTerminalCase([{ specs: [spec("returning tab", 0)] }])).toThrow();
  expect(() => requireOneTerminalCase([{ specs: [spec("returning tab", 2)] }])).toThrow();
  expect(() =>
    requireOneTerminalCase([
      { specs: [spec("returning tab", 1)], suites: [{ specs: [spec("a later case", 1)] }] },
    ])
  ).toThrow(/a later case/);
  requireOneTerminalCase([{ specs: [], suites: [{ specs: [spec("returning tab", 1)] }] }]);
});

test("a zero exit without reading the stack cannot pass", async () => {
  let keptLogs = false;
  const status = await runWithPrivateStack(
    [
      "node",
      "-e",
      `
      process.on("message", () => process.exit(0));
      process.send("dispatch-cross-build-stack");
    `,
    ],
    async () => ({ index: 0, env: { DATABASE_URL: "not read" } }),
    async (keepLogs) => {
      keptLogs = keepLogs;
    }
  );
  expect(status).toBe(1);
  expect(keptLogs).toBe(true);
});

test("a failing stack interrupts and reaps the waiting browser command", async () => {
  const temporary = await mkdtemp(join(tmpdir(), "cross-build-supervisor-"));
  const pidFile = join(temporary, "browser-pid");
  const waiting = `
    const fs = require("node:fs");
    fs.writeFileSync(process.argv[1] + ".part", String(process.pid));
    process.on("message", () => {});
    process.send("dispatch-cross-build-stack");
    fs.renameSync(process.argv[1] + ".part", process.argv[1]);
  `;
  const readPid = async (): Promise<number> => {
    const text = await readFile(pidFile, "utf8").catch(() => "");
    return /^[1-9][0-9]*$/.test(text) ? Number(text) : 0;
  };
  try {
    const status = await runWithPrivateStack(
      ["node", "-e", waiting, pidFile],
      async (signal) => {
        const limit = Date.now() + 3_000;
        while ((await readPid()) === 0) {
          if (Date.now() >= limit || signal.aborted) throw new Error("browser did not start first");
          await sleep(10);
        }
        throw new Error("planted stack startup failure");
      },
      async (keepLogs) => {
        expect(keepLogs).toBe(true);
      }
    );
    expect(status).toBe(1);
    const pid = await readPid();
    expect(pid).toBeGreaterThan(0);
    expect(() => process.kill(pid, 0)).toThrow();
  } finally {
    await rm(temporary, { recursive: true, force: true });
  }
});
