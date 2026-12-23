import { beforeAll, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { skipWithoutIgnoreMasks } from "@legion/test-fixtures/held-process";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

const withoutMasks = skipWithoutIgnoreMasks("packages/dispatch/e2e/__tests__/harness-up.test.ts");
const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const stubs = temporaryDirectory("harness-up-", { root: bunModuleRoot() });

const pool = join(stubs, "harness-pool.ts");
const preload = join(stubs, "preload.ts");
const unreadable = join(stubs, "unreadable.ts");
beforeAll(() => {
  writeFileSync(
    pool,
    `import { ignoresSignal } from ${JSON.stringify(fileURLToPath(import.meta.resolve("@legion/test-fixtures/held-process")))};

export async function startStacks(count: number) {
  const onInterrupt = (): void => {};
  process.on("SIGINT", onInterrupt);
  await Promise.resolve();
  process.off("SIGINT", onInterrupt);
  const signal = process.env.STAND_IN_UP_SIGNAL as NodeJS.Signals;
  console.error(\`stand-in: \${count} stack up, sending \${signal}\`);
  process.kill(process.pid, signal);
  return [{ env: { STAND_IN_PORT: "5433" } }];
}

export async function stopStacks(keepLogs: boolean) {
  console.log(\`stand-in: ignores SIGHUP \${ignoresSignal(process.pid, "SIGHUP")}\`);
  const again = process.env.STAND_IN_STOP_SIGNAL as NodeJS.Signals | undefined;
  if (again) {
    console.error(\`stand-in: stop begun, sending \${again}\`);
    const handled = Promise.withResolvers<void>();
    process.kill(process.pid, again);
    process.once(again, () => handled.resolve());
    await handled.promise;
  }
  console.log(\`stand-in: stopped, keepLogs=\${keepLogs}\`);
}
`
  );
  writeFileSync(
    preload,
    `import { plugin } from "bun";
import { readFileSync } from "node:fs";

plugin({
  name: "harness-pool stand-in",
  setup(build) {
    build.onLoad({ filter: /\\/e2e\\/harness-pool\\.ts$/ }, () => ({
      contents: readFileSync(${JSON.stringify(pool)}, "utf8"),
      loader: "ts",
    }));
  },
});
`
  );
  writeFileSync(
    unreadable,
    `import { plugin } from "bun";
import { readFileSync } from "node:fs";

plugin({
  name: "an unreadable /proc/self/status",
  setup(build) {
    build.onLoad({ filter: /\\/e2e\\/signal-ignores\\.ts$/ }, ({ path }) => {
      const source = readFileSync(path, "utf8");
      if (!source.includes('"/proc/self/status"')) throw new Error("no /proc/self/status read in " + path);
      return { contents: source.replace('"/proc/self/status"', '"/nonexistent/proc/self/status"'), loader: "ts" };
    });
  },
});
`
  );
});

for (const row of [
  { name: "a Ctrl-C the moment the stack is up", up: "SIGINT" },
  { name: "a SIGHUP the moment the stack is up", up: "SIGHUP", masks: true },
  { name: "a SIGQUIT the moment the stack is up", up: "SIGQUIT", masks: true },
  { name: "a second Ctrl-C while the stack stops", up: "SIGINT", stop: "SIGINT" },
  { name: "a SIGHUP while the stack stops on a Ctrl-C", up: "SIGINT", stop: "SIGHUP", masks: true },
  {
    name: "a SIGQUIT while the stack stops on a Ctrl-C",
    up: "SIGINT",
    stop: "SIGQUIT",
    masks: true,
  },
  {
    name: "a Ctrl-C to a script started ignoring SIGHUP",
    up: "SIGINT",
    ignored: "HUP",
    masks: true,
  },
  {
    name: "a Ctrl-C to a script started ignoring SIGHUP that cannot read what it ignores",
    up: "SIGINT",
    ignored: "HUP",
    masks: true,
    unknown: true,
  },
]) {
  test.skipIf(withoutMasks && row.masks === true)(
    `${row.name} stops the stack once, not the script alone`,
    async () => {
      const run = await runBounded({
        argv: [
          "/bin/sh",
          "-c",
          `${row.ignored === undefined ? "" : `trap '' ${row.ignored}; `}ulimit -c 0 && exec "$@"`,
          "sh",
          process.execPath,
          "--preload",
          preload,
          ...(row.unknown ? ["--preload", unreadable] : []),
          "e2e/harness-up.ts",
        ],
        bound: "short",
        cwd: dispatchPackage,
        env: {
          HOME: process.env.HOME,
          PATH: process.env.PATH,
          STAND_IN_STOP_SIGNAL: row.stop,
          STAND_IN_UP_SIGNAL: row.up,
          TMPDIR: stubs,
        },
        from: import.meta.url,
      });
      expect(run.stderr, "the stand-in pool was not the one loaded").toContain(
        `stand-in: 1 stack up, sending ${row.up}`
      );
      expect(run.stdout).toContain("export STAND_IN_PORT=5433");
      if (row.ignored !== undefined) {
        expect(
          run.stdout,
          `${run.named}, started with SIG${row.ignored} ignored, no longer ignored it by its stop:\n${run.stderr}`
        ).toContain(`stand-in: ignores SIG${row.ignored} true`);
      }
      expect(
        run.stdout.split("\n").filter((line) => line === "stand-in: stopped, keepLogs=false"),
        `${run.named} did not stop the stack exactly once:\n${run.stderr}`
      ).toHaveLength(1);
      expect(run.code, `${run.named} ended ${run.code}:\n${run.stderr}`).toBe(0);
    },
    rowLimit("short")
  );
}
