import { beforeAll, expect, test } from "bun:test";
import { existsSync, mkdtempSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

// What e2e/harness-pool.ts leaves of a run of one stack once it stops it. A run of one stack
// gives its processes no log directory (their output is on the runner's stderr), but its
// Postgres, from the binaries in DISPATCH_E2E_PG_BIN, writes only to a postgres.log in the run's
// directory: the template's and the stack's. A failed run, or a failed start, keeps those two
// logs and loses the data directories; a passed run, and a signal that ends a run whose outcome
// nothing knows (e2e/visual-run.sh ends harness-up with a SIGTERM after every run), leave
// nothing.
//
// The pool runs in a script of its own, under Bun, with stand-ins loaded in the place of
// e2e/harness-start.ts and e2e/harness-postgres.ts by a preload, so no Dispatch server and no
// Postgres start. The stand-in Postgres writes each log and a data directory where the binaries
// provider writes them, and its start fails, naming the template's log as the provider's refusal
// does, when the script asks it to.
const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const stubs = temporaryDirectory("harness-run-dir-", { root: bunModuleRoot() });

const start = join(stubs, "harness-start.ts");
const postgres = join(stubs, "harness-postgres.ts");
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
    async stop() {},
  };
}
`
  );
  writeFileSync(
    postgres,
    `import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

export const pgImageVariable = "DISPATCH_E2E_PG_IMAGE";
export const pgBinVariable = "DISPATCH_E2E_PG_BIN";

function cluster(dir: string, what: string): void {
  mkdirSync(join(dir, "pgdata"), { recursive: true });
  writeFileSync(join(dir, "pgdata", "PG_VERSION"), "18\\n");
  writeFileSync(join(dir, "postgres.log"), \`\${what}: LOG:  database system is ready\\n\`);
}

export function stackPostgres(options: { readonly dir: string }) {
  return {
    name: "the stand-in Postgres",
    async start(index: number) {
      const template = join(options.dir, "template");
      cluster(template, "template");
      if (process.env.FAIL_START === "1") {
        throw new Error(
          \`The Dispatch e2e harness cannot start: the stacks' Postgres template did not start (\${join(template, "postgres.log")}): planted\`
        );
      }
      const stack = join(options.dir, \`worker-\${index}\`);
      cluster(stack, \`stack \${index}\`);
      return { socketDirectory: stack, url: "postgres://stand-in.invalid/none", async stop() {} };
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
  name: "harness stand-ins",
  setup(build) {
    build.onLoad({ filter: /\\/e2e\\/harness-start\\.ts$/ }, () => ({
      contents: readFileSync(${JSON.stringify(start)}, "utf8"),
      loader: "ts",
    }));
    build.onLoad({ filter: /\\/e2e\\/harness-postgres\\.ts$/ }, () => ({
      contents: readFileSync(${JSON.stringify(postgres)}, "utf8"),
      loader: "ts",
    }));
  },
});
`
  );
  writeFileSync(
    script,
    `import { startStacks, stopStacks } from ${JSON.stringify(join(dispatchPackage, "e2e/harness-pool.ts"))};
const ending = process.env.ENDING;
try {
  await startStacks(1, { env: {} });
} catch (error) {
  console.log(\`stand-in: start failed: \${(error as Error).message}\`);
  process.exit(0);
}
console.log("stand-in: stack up");
if (ending === "signal") {
  process.kill(process.pid, "SIGTERM");
  await new Promise(() => {});
}
await stopStacks(ending === "failed");
console.log("stand-in: stopped");
`
  );
});

/** Runs the script in a TMPDIR of its own, and returns what it printed and every run directory
 *  it left there. */
async function runPool(env: Record<string, string>) {
  const tmp = mkdtempSync(join(stubs, "tmp-"));
  const run = await runBounded({
    argv: [process.execPath, "--preload", preload, script],
    bound: "short",
    cwd: dispatchPackage,
    env: { HOME: process.env.HOME, PATH: process.env.PATH, TMPDIR: tmp, ...env },
    from: import.meta.url,
  });
  const left = readdirSync(tmp)
    .filter((entry) => entry.startsWith("dispatch-e2e-run-"))
    .map((entry) => join(tmp, entry));
  return { run, left };
}

test(
  "a failed run of one stack keeps the template's and the stack's postgres.log, and loses their data",
  async () => {
    const { run, left } = await runPool({ ENDING: "failed" });
    expect(run.stdout, `${run.named}:\n${run.stderr}`).toContain("stand-in: stopped");
    expect(left, `${run.named} left no run directory:\n${run.stderr}`).toHaveLength(1);
    const root = left[0] as string;
    expect(readFileSync(join(root, "template", "postgres.log"), "utf8")).toContain("template:");
    expect(readFileSync(join(root, "worker-0", "postgres.log"), "utf8")).toContain("stack 0:");
    expect(existsSync(join(root, "template", "pgdata"))).toBe(false);
    expect(existsSync(join(root, "worker-0", "pgdata"))).toBe(false);
    expect(run.stderr).toContain(`the stacks' logs are in ${root}`);
  },
  rowLimit("short")
);

test(
  "a failed start of one stack keeps the postgres.log its refusal names",
  async () => {
    const { run, left } = await runPool({ FAIL_START: "1" });
    const refusal = /stand-in: start failed: .*did not start \((.*postgres\.log)\): planted/.exec(
      run.stdout
    );
    expect(refusal, `${run.named}:\n${run.stdout}\n${run.stderr}`).not.toBeNull();
    const log = (refusal as RegExpExecArray)[1] as string;
    expect(existsSync(log), `${run.named} removed ${log}, the log its refusal names`).toBe(true);
    expect(readFileSync(log, "utf8")).toContain("template:");
    expect(left).toHaveLength(1);
    expect(existsSync(join(left[0] as string, "template", "pgdata"))).toBe(false);
  },
  rowLimit("short")
);

// The controls: the two endings that must leave nothing, before and after the change.
test(
  "a passed run of one stack leaves no run directory",
  async () => {
    const { run, left } = await runPool({ ENDING: "passed" });
    expect(run.stdout, `${run.named}:\n${run.stderr}`).toContain("stand-in: stopped");
    expect(left, `${run.named} left ${left.join(", ")}`).toEqual([]);
  },
  rowLimit("short")
);

test(
  "a SIGTERM to a run of one stack, as visual-run.sh sends harness-up, leaves no run directory",
  async () => {
    const { run, left } = await runPool({ ENDING: "signal" });
    expect(run.stdout, `${run.named}:\n${run.stderr}`).toContain("stand-in: stack up");
    expect(run.code, `${run.named} ended ${run.code}:\n${run.stderr}`).toBe(128 + 15);
    expect(left, `${run.named} left ${left.join(", ")}`).toEqual([]);
  },
  rowLimit("short")
);
