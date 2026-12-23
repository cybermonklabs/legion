import { beforeAll, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { constants } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { skipWithoutIgnoreMasks } from "@legion/test-fixtures/held-process";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded, watch, whether } from "./bounded-subprocess";

const withoutMasks = skipWithoutIgnoreMasks(
  "packages/dispatch/e2e/__tests__/harness-pool-signals.test.ts"
);
const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const stubs = temporaryDirectory("harness-pool-signals-", { root: bunModuleRoot() });

const start = join(stubs, "harness-start.ts");
const preload = join(stubs, "preload.ts");
const script = join(stubs, "pool.ts");
beforeAll(() => {
  writeFileSync(
    start,
    `export async function startHarness() {
  return {
    env: { STAND_IN_PORT: "5433" },
    processes: [],
    firstExit: () => new Promise<never>(() => {}),
    async stop() {
      const again = process.env.STOP_SIGNAL as NodeJS.Signals | undefined;
      if (again) {
        const handled = Promise.withResolvers<void>();
        process.kill(process.pid, again);
        process.once(again, () => handled.resolve());
        await handled.promise;
      }
      console.log("stand-in harness: stopped");
    },
  };
}
`
  );
  writeFileSync(
    preload,
    `import { plugin } from "bun";
import { readFileSync } from "node:fs";

plugin({
  name: "harness-start stand-in",
  setup(build) {
    build.onLoad({ filter: /\\/e2e\\/harness-start\\.ts$/ }, () => ({
      contents: readFileSync(${JSON.stringify(start)}, "utf8"),
      loader: "ts",
    }));
  },
});
`
  );
  writeFileSync(
    script,
    `import { dlopen, FFIType } from "bun:ffi";
import { readFileSync } from "node:fs";
import { ignoresSignal } from ${JSON.stringify(fileURLToPath(import.meta.resolve("@legion/test-fixtures/held-process")))};
import { startStacks } from ${JSON.stringify(join(dispatchPackage, "e2e/harness-pool.ts"))};
await startStacks(1, { env: { DATABASE_URL: "postgres://stand-in.invalid/none" } });
console.log("stand-in: stack up");
console.log(\`stand-in: ignores SIGHUP \${ignoresSignal(process.pid, "SIGHUP")}\`);
if (process.platform === "linux") {
  const { symbols } = dlopen("libc.so.6", {
    prctl: { args: [FFIType.i32, FFIType.u64, FFIType.u64, FFIType.u64, FFIType.u64], returns: FFIType.i32 },
  });
  const PR_GET_DUMPABLE = 3;
  const PR_SET_DUMPABLE = 4;
  if (symbols.prctl(PR_SET_DUMPABLE, 0, 0, 0, 0) !== 0) throw new Error("prctl(PR_SET_DUMPABLE, 0) failed");
  console.log(\`stand-in: dumpable \${symbols.prctl(PR_GET_DUMPABLE, 0, 0, 0, 0)}\`);
  // gVisor has no /proc/sys/kernel/core_pattern; the pattern is only evidence for a failure message.
  let pattern = "unreadable";
  try {
    pattern = readFileSync("/proc/sys/kernel/core_pattern", "utf8").trim();
  } catch {}
  console.log(\`stand-in: core pattern \${pattern}\`);
}
process.kill(process.pid, process.env.UP_SIGNAL as NodeJS.Signals);
await new Promise(() => {});
`
  );
});

for (const row of [
  { up: "SIGTERM" },
  { up: "SIGHUP" },
  { up: "SIGQUIT" },
  { up: "SIGHUP", stop: "SIGHUP" },
  { up: "SIGQUIT", stop: "SIGHUP" },
  { up: "SIGTERM", stop: "SIGQUIT" },
  { up: "SIGTERM", ignored: "HUP" },
] as const) {
  const ignored = "ignored" in row ? row.ignored : undefined;
  const masks = row.up !== "SIGTERM" || "stop" in row || ignored !== undefined;
  test.skipIf(withoutMasks && masks)(
    `a ${row.up}${"stop" in row ? ` and a ${row.stop} while the stack stops` : ""}${ignored === undefined ? "" : ` to a run started ignoring SIG${ignored}`} stops the pool's stack once and ends the process by the ${row.up}`,
    async () => {
      const run = await runBounded({
        argv: [
          "/bin/sh",
          "-c",
          `${ignored === undefined ? "" : `trap '' ${ignored}; `}ulimit -c 0 && exec "$@"`,
          "sh",
          process.execPath,
          "--preload",
          preload,
          script,
        ],
        bound: "short",
        cwd: dispatchPackage,
        env: {
          HOME: process.env.HOME,
          PATH: process.env.PATH,
          STOP_SIGNAL: "stop" in row ? row.stop : undefined,
          TMPDIR: stubs,
          UP_SIGNAL: row.up,
        },
        from: import.meta.url,
      });
      expect(run.stdout, `${run.named}:\n${run.stderr}`).toContain("stand-in: stack up");
      if (process.platform === "linux") {
        expect(run.stdout, `${run.named} left itself dumpable:\n${run.stderr}`).toContain(
          "stand-in: dumpable 0"
        );
      }
      if (ignored !== undefined) {
        expect(
          run.stdout,
          `${run.named}, started with SIG${ignored} ignored, no longer ignored it once its stack was up:\n${run.stderr}`
        ).toContain(`stand-in: ignores SIG${ignored} true`);
      }
      expect(
        run.stdout.split("\n").filter((line) => line === "stand-in harness: stopped"),
        `${run.named} did not stop the stack exactly once:\n${run.stderr}`
      ).toHaveLength(1);
      expect(run.code, `${run.named} ended ${run.code}:\n${run.stdout}\n${run.stderr}`).toBe(
        128 + constants.signals[row.up]
      );
    },
    rowLimit("short")
  );
}

for (const signal of ["SIGHUP", "SIGQUIT"] as const) {
  test.skipIf(withoutMasks)(
    `a ${signal} to e2e/harness-up.ts over the pool stops its stack once`,
    async () => {
      const run = Bun.spawn(
        [
          "/bin/sh",
          "-c",
          'ulimit -c 0 && exec "$@"',
          "sh",
          process.execPath,
          "--preload",
          preload,
          "e2e/harness-up.ts",
        ],
        {
          cwd: dispatchPackage,
          env: {
            DATABASE_URL: "postgres://stand-in.invalid/none",
            HOME: process.env.HOME,
            PATH: process.env.PATH,
            TMPDIR: stubs,
          },
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const ended = watch(run.exited);
      try {
        const stderr = new Response(run.stderr).text();
        const reader = run.stdout.getReader();
        const decoder = new TextDecoder();
        let stdout = "";
        const drained = (async () => {
          for (;;) {
            const { value, done } = await reader.read();
            if (done) return;
            stdout += decoder.decode(value);
          }
        })();
        expect(
          await whether(() => stdout.includes("export DISPATCH_E2E_REUSE_SERVERS=1\n"), ended),
          `the stack never came up; harness-up printed:\n${stdout}`
        ).toBe(true);
        run.kill(signal);
        expect(await whether(ended), `harness-up still ran after its ${signal}`).toBe(true);
        await drained;
        expect(
          stdout.split("\n").filter((line) => line === "stand-in harness: stopped"),
          `harness-up over the pool did not stop its stack exactly once on a ${signal}:\n${await stderr}`
        ).toHaveLength(1);
        expect(
          run.exitCode,
          `harness-up ended ${run.exitCode} (signal ${run.signalCode}):\n${await stderr}`
        ).toBe(0);
      } finally {
        if (!ended()) run.kill("SIGKILL");
      }
    },
    rowLimit("short", "short")
  );
}
