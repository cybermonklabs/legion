import { beforeAll, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { ignoresSignal, skipWithoutIgnoreMasks } from "@legion/test-fixtures/held-process";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, watch, whether } from "./bounded-subprocess";

const withoutMasks = skipWithoutIgnoreMasks(
  "packages/dispatch/e2e/__tests__/harness-up-interrupt.test.ts"
);
const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const stubs = temporaryDirectory("harness-up-interrupt-", { root: bunModuleRoot() });
const start = join(stubs, "harness-start.ts");
const preload = join(stubs, "preload.ts");

beforeAll(() => {
  writeFileSync(
    start,
    `const released = Promise.withResolvers<void>();
process.on("SIGUSR2", () => setImmediate(() => released.resolve()));
export async function startHarness() {
  return {
    env: { STAND_IN_PID: String(process.pid) },
    processes: [],
    firstExit: () => new Promise<never>(() => {}),
    async stop() {
      console.log("stand-in harness: stop begun");
      await released.promise;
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
});

for (const row of [
  {
    name: "a Ctrl-C and then a SIGTERM to e2e/harness-up.ts started as visual-run.sh starts it, a shell's background job, stop its stack once",
    shell: 'ulimit -c 0; "$@" & wait $!',
    ended: ["SIGTERM"],
    keepsSigint: false,
  },
  {
    name: "a Ctrl-C and then a SIGTERM to e2e/harness-up.ts started with SIGINT at its default stop its stack once",
    shell: 'ulimit -c 0 && exec "$@"',
    ended: ["SIGTERM", 0],
    keepsSigint: false,
  },
  {
    name: "a Ctrl-C to e2e/harness-up.ts started as a shell's background job finds SIGINT still ignored, and a SIGTERM stops its stack once",
    shell: 'ulimit -c 0; "$@" & wait $!',
    ended: ["SIGTERM"],
    keepsSigint: true,
  },
]) {
  test.skipIf(withoutMasks && row.keepsSigint)(
    row.name,
    async () => {
      const run = Bun.spawn(
        [
          "/bin/sh",
          "-c",
          row.shell,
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
      let pid: number | undefined;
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
        pid = Number(/^export STAND_IN_PID=(\d+)$/m.exec(stdout)?.[1]);
        expect(Number.isInteger(pid) && pid > 0, `no pid in:\n${stdout}`).toBe(true);
        if (row.keepsSigint) {
          expect(
            ignoresSignal(pid, "SIGINT"),
            "harness-up, started with SIGINT ignored, armed a listener for it, which undid the ignore"
          ).toBe(true);
        }
        process.kill(pid, "SIGINT");
        process.kill(pid, "SIGTERM");
        process.kill(pid, "SIGUSR2");
        expect(await whether(ended), "harness-up still ran after its Ctrl-C and SIGTERM").toBe(
          true
        );
        await drained;
        const lines = stdout.split("\n");
        expect(
          {
            begun: lines.filter((line) => line === "stand-in harness: stop begun").length,
            stopped: lines.filter((line) => line === "stand-in harness: stopped").length,
          },
          `harness-up did not stop its stack exactly once:\n${stdout}\n${await stderr}`
        ).toEqual({ begun: 1, stopped: 1 });
        const end: string | number =
          run.signalCode ?? (run.exitCode === 143 ? "SIGTERM" : (run.exitCode ?? -1));
        expect(
          row.ended as readonly (string | number)[],
          `harness-up ended ${run.exitCode} (signal ${run.signalCode})`
        ).toContain(end);
      } finally {
        if (!ended()) run.kill("SIGKILL");
        if (pid !== undefined && !ended()) {
          try {
            process.kill(pid, "SIGKILL");
          } catch {}
        }
      }
    },
    rowLimit("short", "short")
  );
}
