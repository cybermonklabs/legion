import { expect, test } from "bun:test";
import { mkdtempSync, readdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const config = fileURLToPath(new URL("./fixtures/worker-exit.config.ts", import.meta.url));
const holdRemoval = fileURLToPath(
  new URL("./fixtures/hold-artifacts-removal.cjs", import.meta.url)
);
const deadlineMs = 2_000;

async function workerExitRun(env: Record<string, string>) {
  const output = mkdtempSync(join(tmpdir(), "worker-exit-"));
  try {
    const run = await runBounded({
      argv: ["bunx", "playwright", "test", "--config", config],
      bound: "short",
      cwd: dispatchPackage,
      env: {
        ...process.env,
        CI: undefined,
        JEST_WORKER_ID: undefined,
        WORKER_EXIT_OUTPUT: output,
        ...env,
      },
      from: import.meta.url,
    });
    const left = readdirSync(output).filter((name) => name.startsWith(".playwright-artifacts-"));
    return { ...run, left };
  } finally {
    rmSync(output, { force: true, recursive: true });
  }
}

test(
  "a worker whose artifacts the runner is still removing has exited, and the run passes",
  async () => {
    const run = await workerExitRun({
      NODE_OPTIONS: `--require ${holdRemoval}`,
      WORKER_EXIT_HOLD_REMOVAL: "1",
    });
    expect(run.stderr + run.stdout).toContain("worker-exit hold: ");
    expect(run.stdout + run.stderr).not.toContain("did not exit within");
    expect(run.stdout).toContain("1 passed");
    expect(run.code).toBe(0);
    expect(run.left).toEqual([]);
  },
  rowLimit("short")
);

test(
  "a worker that has not exited after its stop is still killed and reported",
  async () => {
    const run = await workerExitRun({
      PWTEST_CHILD_PROCESS_TIMEOUT: String(deadlineMs),
      WORKER_EXIT_HOLD_MAIN_MS: "8000",
    });
    expect(run.stdout + run.stderr).toContain(
      `worker-0 process did not exit within ${deadlineMs}ms after stop, force-killed it`
    );
    expect(run.code).not.toBe(0);
  },
  rowLimit("short")
);
