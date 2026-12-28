import { describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { mkdtemp, rm, stat } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runListing, runWithPrivateStack } from "./cross-build-driver";

const protocol = fileURLToPath(new URL("./cross-build-channel.ts", import.meta.url));
const driver = fileURLToPath(new URL("./cross-build-driver.ts", import.meta.url));
const makeDirectory = temporaryDirectories("cross-build-driver");

test.each([
  ["an earlier executable", { DISPATCH_E2E_BINARY_B: "/another/dispatch" }],
  ["an earlier database archive", { DISPATCH_E2E_PREVIOUS_PG_TEMPLATE: "/another/pg.tar.gz" }],
  ["an empty earlier database archive path", { DISPATCH_E2E_PREVIOUS_PG_TEMPLATE: "" }],
] as const)("the web pair refuses %s before starting Playwright", async (_name, input) => {
  const child = Bun.spawn([process.execPath, driver], {
    env: Object.assign(
      {
        DISPATCH_E2E_SUPERVISED_STACK: "web",
        DISPATCH_E2E_PROCESSES: "2",
        DISPATCH_E2E_PG_CONNECTIONS: "12",
        DISPATCH_E2E_WEB_DIST_B: "/earlier/web",
      },
      input
    ),
    stdout: "ignore",
    stderr: "pipe",
  });
  const [status, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
  expect(status).toBe(1);
  expect(stderr).toContain("The web pair uses two current executables and no earlier database");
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
    require("node:fs").writeFileSync(process.argv[1], String(process.pid));
    process.on("message", () => {});
    process.send("dispatch-cross-build-stack");
  `;
  try {
    const status = await runWithPrivateStack(
      ["node", "-e", waiting, pidFile],
      async (signal) => {
        const limit = Date.now() + 3_000;
        while (!(await stat(pidFile).catch(() => undefined))) {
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
    const pid = Number(await Bun.file(pidFile).text());
    expect(pid).toBeGreaterThan(0);
    expect(() => process.kill(pid, 0)).toThrow();
  } finally {
    await rm(temporary, { recursive: true, force: true });
  }
});

const signalingClient = `
  const { receivePrivateStack } = await import(process.argv[1]);
  await receivePrivateStack([]);
  process.kill(process.pid, Number(process.argv[2]));
  setInterval(() => {}, 1_000);
`;

describe.if(process.platform === "linux")("a real-time signal", () => {
  test.each([
    [36, 164],
    [64, 192],
  ])(
    "a browser command that accepts its stack and then signal %d ends fails with %d",
    async (signal, expectedStatus) => {
      let stopped: boolean | undefined;
      const status = await runWithPrivateStack(
        ["node", "--input-type=module", "-e", signalingClient, protocol, String(signal)],
        async () => ({ index: 0, env: { DATABASE_URL: "the private database" } }),
        async (keepLogs) => {
          stopped = keepLogs;
        }
      );
      expect({ status, stopped }).toEqual({ status: expectedStatus, stopped: true });
    },
    30_000
  );

  test.each([
    ["kill -36 $$", 164],
    ["kill -64 $$", 192],
  ])(
    "a listing that `%s` ends fails with %d",
    async (script, expectedStatus) => {
      expect(await runListing(["sh", "-c", script])).toBe(expectedStatus);
    },
    30_000
  );
});

test("a browser command that accepts its stack and then SIGTERM ends fails with 143", async () => {
  let stopped: boolean | undefined;
  const status = await runWithPrivateStack(
    ["node", "--input-type=module", "-e", signalingClient, protocol, "15"],
    async () => ({ index: 0, env: { DATABASE_URL: "the private database" } }),
    async (keepLogs) => {
      stopped = keepLogs;
    }
  );
  expect({ status, stopped }).toEqual({ status: 143, stopped: true });
}, 30_000);

test.each([
  ["kill -TERM $$", 143],
  ["exit 3", 3],
  ["exit 0", 0],
])(
  "a listing that `%s` ends gives %d",
  async (script, expectedStatus) => {
    expect(await runListing(["sh", "-c", script])).toBe(expectedStatus);
  },
  30_000
);

test("the browser command sees the driver's environment as it is when the command starts", async () => {
  const restore = captureEnvironment(["CROSS_BUILD_PROBE"]);
  try {
    process.env.CROSS_BUILD_PROBE = "set by the driver";
    const status = await runWithPrivateStack(
      ["node", "-e", 'process.exit(process.env.CROSS_BUILD_PROBE === "set by the driver" ? 7 : 8)'],
      async (signal) => {
        await untilAborted(signal);
        throw new Error("startup aborted");
      },
      async () => {}
    );
    expect(status).toBe(7);
  } finally {
    restore();
  }
}, 30_000);

test("a listing sees the driver's environment as it is when the listing starts", async () => {
  const restore = captureEnvironment(["CROSS_BUILD_PROBE"]);
  try {
    process.env.CROSS_BUILD_PROBE = "set by the driver";
    const probe = '[ "$CROSS_BUILD_PROBE" = "set by the driver" ] && exit 5 || exit 6';
    expect(await runListing(["sh", "-c", probe])).toBe(5);
  } finally {
    restore();
  }
}, 30_000);

test.if(process.platform === "linux")(
  "the driver exits 164 when signal 36 ends Playwright --list",
  async () => {
    const bin = makeDirectory();
    writeFileSync(
      join(bin, "node"),
      '#!/bin/sh\n[ "$*" = "node_modules/@playwright/test/cli.js test --list" ] || exit 97\nkill -36 $$\n',
      { mode: 0o755 }
    );
    const child = Bun.spawn([process.execPath, driver, "--list"], {
      env: {
        PATH: `${bin}:${process.env.PATH}`,
        BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
        DISPATCH_E2E_SUPERVISED_STACK: "web",
        DISPATCH_E2E_PROCESSES: "2",
        DISPATCH_E2E_PG_CONNECTIONS: "12",
        DISPATCH_E2E_WEB_DIST_B: "/earlier/web",
      },
      stdout: "ignore",
      stderr: "pipe",
    });
    const [status, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
    expect(status, stderr).toBe(164);
  },
  30_000
);

test("a missing browser command fails before the private stack starts", async () => {
  let started = false;
  const call = runWithPrivateStack(
    [join(makeDirectory(), "missing-playwright")],
    async () => {
      started = true;
      return { index: 0, env: {} };
    },
    async () => undefined
  );
  expect(
    await call.then(
      () => "resolved",
      (error: unknown) => error
    )
  ).toMatchObject({ code: "ENOENT" });
  expect(started).toBe(false);
}, 30_000);
