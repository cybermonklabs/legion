/** Job: the launcher is a Go binary that bun test does not build, so these rows put a shell
 *  stand-in for it in DISPATCH_E2E_BIN_DIR and hold what `e2e/harness-launcher.ts` and
 *  `e2e/harness-pool.ts` do with the lines it prints: one launch for every stack, each worker's
 *  stack record read out of DISPATCH_E2E_STACKS, a launcher that ends before its ready line
 *  refused with its last lines, a SIGTERM that stops the launcher and every stack, and an exited
 *  line that `firstExit` rejects with, naming the process.
 */

import { expect, test } from "bun:test";
import { chmodSync, existsSync, readFileSync, writeFileSync } from "node:fs";
import { constants } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { binDirVariable, startLauncher } from "../harness-launcher";
import { startStacks, stopStacks } from "../harness-pool";
import { harnessPorts, stacksVariable, stackValue } from "../harness-ports";
import { rowLimit, watch, whether } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const makeDirectory = temporaryDirectories("harness-launcher");
function pidAlive(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

test(
  "the pool starts its stacks through the launcher and hands each worker its record",
  async () => {
    const dir = makeDirectory();
    const argvFile = join(dir, "argv.txt");
    const stoppedFile = join(dir, "stopped");
    const bin = join(dir, "dispatch-stack");
    writeFileSync(
      bin,
      [
        "#!/bin/sh",
        `printf '%s\\n' "$@" > ${JSON.stringify(argvFile)}`,
        `trap 'touch ${JSON.stringify(stoppedFile)}; exit 0' TERM`,
        'printf \'%s\\n\' \'{"kind":"stack","index":0,"env":{"DATABASE_URL":"postgres://stack-0","DISPATCH_E2E_PORT":"19100","FAKE_ENVOY_PORT":"19101","DISPATCH_E2E_NATS_URLS":"nats://127.0.0.1:19102"},"processes":[{"name":"dispatch","pid":1001,"log":"/tmp/s0-dispatch.log"}]}\'',
        'printf \'%s\\n\' \'{"kind":"stack","index":1,"env":{"DATABASE_URL":"postgres://stack-1","DISPATCH_E2E_PORT":"19200","FAKE_ENVOY_PORT":"19201","DISPATCH_E2E_NATS_URLS":"nats://127.0.0.1:19202"},"processes":[{"name":"dispatch","pid":1002,"log":"/tmp/s1-dispatch.log"}]}\'',
        "printf '%s\\n' '{\"kind\":\"ready\"}'",
        "while true; do sleep 1; done",
        "",
      ].join("\n")
    );
    chmodSync(bin, 0o755);

    const stacks = await startStacks(2, {
      bus: true,
      env: {
        HOME: process.env.HOME,
        PATH: process.env.PATH,
        TMPDIR: process.env.TMPDIR,
        [binDirVariable]: dir,
      },
    });
    try {
      expect(stacks).toEqual([
        {
          env: {
            DATABASE_URL: "postgres://stack-0",
            DISPATCH_E2E_NATS_URLS: "nats://127.0.0.1:19102",
            DISPATCH_E2E_PORT: "19100",
            FAKE_ENVOY_PORT: "19101",
          },
          index: 0,
        },
        {
          env: {
            DATABASE_URL: "postgres://stack-1",
            DISPATCH_E2E_NATS_URLS: "nats://127.0.0.1:19202",
            DISPATCH_E2E_PORT: "19200",
            FAKE_ENVOY_PORT: "19201",
          },
          index: 1,
        },
      ]);

      // One launcher invocation for both stacks, with --stacks 2, --bus and --log-dir.
      const argv = readFileSync(argvFile, "utf8").trim().split("\n");
      expect(argv).toContain("--stacks");
      expect(argv[argv.indexOf("--stacks") + 1]).toBe("2");
      expect(argv).toContain("--bus");
      expect(argv).toContain("--log-dir");

      // Each Playwright worker selects its own stack record out of DISPATCH_E2E_STACKS.
      const manifest = JSON.stringify(stacks.map((stack) => stack.env));
      const worker0 = { [stacksVariable]: manifest, TEST_PARALLEL_INDEX: "0" };
      const worker1 = { [stacksVariable]: manifest, TEST_PARALLEL_INDEX: "1" };
      expect(harnessPorts(worker0).dispatch.port).toBe(19100);
      expect(harnessPorts(worker0).fakeEnvoy.port).toBe(19101);
      expect(stackValue(worker0, "DATABASE_URL")).toBe("postgres://stack-0");
      expect(harnessPorts(worker1).dispatch.port).toBe(19200);
      expect(harnessPorts(worker1).fakeEnvoy.port).toBe(19201);
      expect(stackValue(worker1, "DATABASE_URL")).toBe("postgres://stack-1");
    } finally {
      await stopStacks(false);
    }
    expect(existsSync(stoppedFile)).toBe(true);
  },
  rowLimit("short")
);

test(
  "a launcher that ends before its ready line fails the start, naming its last lines",
  async () => {
    const dir = makeDirectory();
    const bin = join(dir, "dispatch-stack");
    writeFileSync(
      bin,
      [
        "#!/bin/sh",
        'echo "dispatch-stack: starting stack 0" >&2',
        'echo "dispatch-stack: stack 0\'s Dispatch failed: bind 127.0.0.1:9000: address already in use" >&2',
        "exit 1",
        "",
      ].join("\n")
    );
    chmodSync(bin, 0o755);

    const failure = await startStacks(1, {
      env: {
        HOME: process.env.HOME,
        PATH: process.env.PATH,
        TMPDIR: process.env.TMPDIR,
        [binDirVariable]: dir,
      },
    }).then(
      () => undefined,
      (error: unknown) => (error instanceof Error ? error.message : String(error))
    );
    expect(failure).toBeDefined();
    expect(failure).toContain("dispatch-stack exited 1 before it was ready");
    expect(failure).toContain("starting stack 0");
    expect(failure).toContain("bind 127.0.0.1:9000: address already in use");
  },
  rowLimit("short")
);

test(
  "a SIGTERM stops the launcher and every stack",
  async () => {
    const dir = makeDirectory();
    const launcherPidFile = join(dir, "launcher.pid");
    const childPidFile = join(dir, "stack-child.pid");
    const bin = join(dir, "dispatch-stack");
    // Stand-in launcher that starts a child process representing a stack service, records both
    // PIDs, prints two stacks + ready, and on SIGTERM kills its stack child and exits 0.
    writeFileSync(
      bin,
      [
        "#!/bin/sh",
        "sleep 60 &",
        "child=$!",
        `printf '%s' "$$" > ${JSON.stringify(launcherPidFile)}`,
        `printf '%s' "$child" > ${JSON.stringify(childPidFile)}`,
        'trap \'kill -TERM "$child" 2>/dev/null; wait "$child" 2>/dev/null; exit 0\' TERM',
        'printf \'%s\\n\' \'{"kind":"stack","index":0,"env":{"DISPATCH_E2E_PORT":"19300"},"processes":[{"name":"dispatch","pid":\'$child\',"log":""}]}\'',
        'printf \'%s\\n\' \'{"kind":"stack","index":1,"env":{"DISPATCH_E2E_PORT":"19301"},"processes":[]}\'',
        "printf '%s\\n' '{\"kind\":\"ready\"}'",
        "wait $child",
        "",
      ].join("\n")
    );
    chmodSync(bin, 0o755);

    const driver = join(dir, "driver.ts");
    writeFileSync(
      driver,
      `import { startStacks } from ${JSON.stringify(join(dispatchPackage, "e2e/harness-pool.ts"))};
await startStacks(2);
console.log("pool: ready");
await new Promise(() => {});
`
    );

    const run = Bun.spawn([process.execPath, driver], {
      cwd: dispatchPackage,
      env: {
        HOME: process.env.HOME,
        PATH: process.env.PATH,
        TMPDIR: dir,
        [binDirVariable]: dir,
      },
      stderr: "pipe",
      stdout: "pipe",
    });
    const ended = watch(run.exited);
    const stderr = new Response(run.stderr).text();
    let stdout = "";
    const reader = run.stdout.getReader();
    const decoder = new TextDecoder();
    const drained = (async () => {
      for (;;) {
        const { done, value } = await reader.read();
        if (done) return;
        stdout += decoder.decode(value);
      }
    })();

    let launcherPid: number | undefined;
    let childPid: number | undefined;
    try {
      expect(
        await whether(() => stdout.includes("pool: ready\n"), ended),
        `pool never became ready; stderr:\n${await Promise.race([stderr, Promise.resolve("")])}`
      ).toBe(true);
      const lPid = Number(readFileSync(launcherPidFile, "utf8").trim());
      const cPid = Number(readFileSync(childPidFile, "utf8").trim());
      launcherPid = lPid;
      childPid = cPid;
      expect(pidAlive(lPid)).toBe(true);
      expect(pidAlive(cPid)).toBe(true);

      run.kill("SIGTERM");
      expect(await whether(ended), "pool did not exit after SIGTERM").toBe(true);
      await drained;
      const endStatus = run.signalCode ?? run.exitCode;
      expect(
        endStatus === "SIGTERM" || endStatus === 128 + constants.signals.SIGTERM,
        `pool ended with ${endStatus}; stderr:\n${await stderr}`
      ).toBe(true);
      expect(
        await whether(() => !pidAlive(lPid) && !pidAlive(cPid)),
        `launcher (${lPid}) or stack child (${cPid}) survived SIGTERM`
      ).toBe(true);
    } finally {
      if (!ended()) run.kill("SIGKILL");
      for (const pid of [launcherPid, childPid]) {
        if (pid !== undefined && pidAlive(pid)) {
          try {
            process.kill(pid, "SIGKILL");
          } catch {
            // already gone
          }
        }
      }
    }
  },
  rowLimit("short", "short", "short")
);

test(
  "firstExit rejects naming the process when the launcher prints an exited line",
  async () => {
    const dir = makeDirectory();
    const trigger = join(dir, "die");
    const bin = join(dir, "dispatch-stack");
    writeFileSync(
      bin,
      [
        "#!/bin/sh",
        'printf \'%s\\n\' \'{"kind":"stack","index":0,"env":{"DISPATCH_E2E_PORT":"19400"},"processes":[{"name":"dispatch","pid":4242,"log":"/tmp/dispatch.log"}]}\'',
        "printf '%s\\n' '{\"kind\":\"ready\"}'",
        `while [ ! -f ${JSON.stringify(trigger)} ]; do sleep 0.05; done`,
        'printf \'%s\\n\' \'{"kind":"exited","name":"dispatch","status":"exit status 1"}\'',
        "exit 1",
        "",
      ].join("\n")
    );
    chmodSync(bin, 0o755);

    const launched = await startLauncher({
      env: {
        HOME: process.env.HOME,
        PATH: process.env.PATH,
        TMPDIR: process.env.TMPDIR,
        [binDirVariable]: dir,
      },
      stacks: 1,
    });
    try {
      expect(launched.stacks[0]?.processes).toEqual([
        { log: "/tmp/dispatch.log", name: "dispatch", pid: 4242 },
      ]);
      const crash = launched.firstExit();
      writeFileSync(trigger, "");
      await expect(crash).rejects.toThrow("dispatch exited (exit status 1)");
      expect(launched.exited).toEqual({ name: "dispatch", status: "exit status 1" });
    } finally {
      await launched.stop();
    }
  },
  rowLimit("short")
);
