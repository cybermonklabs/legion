/** Observe only Playwright's test-file imports, not their nested imports or work inside rows.
 * Node's import tracing spans resolution, Playwright's transform, parsing and awaited evaluation.
 * No loader hook, module cache or transform cache is changed. The no-browser proof is in
 * __tests__/module-timing.test.ts. Keep its boundary proof when upgrading Node or Playwright. */
import { randomUUID } from "node:crypto";
import { tracingChannel } from "node:diagnostics_channel";
import { appendFileSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { valuesTakenAt } from "../playwright-argv";
import {
  ciKeys,
  formatTimingBlock,
  type ModuleTimingRecord,
  moduleTimingBoundary,
  moduleTimingVersion,
  type TimingInvocation,
} from "./module-timing-records";

interface ImportContext {
  url: string;
  parentURL: string;
  error?: unknown;
}

interface Handoff {
  directory: string;
  invocation: TimingInvocation;
}

const handoffVariable = "DISPATCH_E2E_MODULE_TIMING_HANDOFF";

function collect(): void {
  const worker = process.env.TEST_WORKER_INDEX !== undefined;
  const inherited = process.env[handoffVariable];
  let handoff: Handoff | undefined = worker ? JSON.parse(inherited ?? "null") : undefined;
  if (worker && !handoff) throw new Error("Module timing worker has no runner handoff");
  const records: ModuleTimingRecord[] = [];
  const root = fileURLToPath(new URL("..", import.meta.url));
  const pending = new Map<ImportContext, { testFile: string; entryNs: string }>();
  // One outer test-file interval owns all of its static and dynamic dependencies. Do not add
  // nested intervals, even if a dependency itself asks Playwright to import a test file.
  const channel = tracingChannel("module.import");
  channel.start.subscribe((message) => {
    const context = message as ImportContext;
    if (
      pending.size > 0 ||
      !context.parentURL?.endsWith("/playwright/lib/common/index.js") ||
      !context.url?.startsWith("file:")
    )
      return;
    const testFile = fileURLToPath(context.url);
    if (!testFile.startsWith(root)) return;
    if (!/\.(?:e2e|fixture)\.[cm]?[jt]sx?$/.test(testFile)) return;
    const entryNs = process.hrtime.bigint().toString();
    handoff ??= startRunner();
    pending.set(context, { testFile, entryNs });
  });
  channel.asyncEnd.subscribe((message) => {
    const context = message as ImportContext;
    const span = pending.get(context);
    if (!span || !handoff) return;
    const { directory, invocation } = handoff;
    const exitNs = process.hrtime.bigint().toString();
    pending.delete(context);
    const item: ModuleTimingRecord = {
      invocationId: invocation.invocationId,
      role: worker ? "worker" : "runner",
      pid: process.pid,
      workerIndex: worker ? Number(process.env.TEST_WORKER_INDEX) : null,
      parallelIndex: worker ? Number(process.env.TEST_PARALLEL_INDEX) : null,
      ...span,
      exitNs,
      outcome: context.error === undefined ? "settled" : "failed",
      argv: invocation.argv,
      ci: invocation.ci,
    };
    // Persist a worker observation as soon as its import settles, not at worker exit: a later
    // failing row can kill or replace that worker. Only the runner writes timing to stderr.
    if (worker)
      appendFileSync(join(directory, `${process.pid}.jsonl`), `${JSON.stringify(item)}\n`);
    else records.push(item);
  });

  function startRunner(): Handoff {
    const directory = mkdtempSync(join(tmpdir(), "dispatch-module-timing-"));
    const invocation: TimingInvocation = {
      version: moduleTimingVersion,
      invocationId: randomUUID(),
      runnerPid: process.pid,
      nodeVersion: process.version,
      boundary: moduleTimingBoundary,
      argv: [...process.argv],
      ci: Object.fromEntries(
        ciKeys.map((key) => [key, process.env[key] ?? null])
      ) as TimingInvocation["ci"],
    };
    const created = { directory, invocation };
    process.env[handoffVariable] = JSON.stringify(created);
    process.once("exit", () => {
      for (const name of readdirSync(directory).sort()) {
        const text = readFileSync(join(directory, name), "utf8");
        for (const line of text.trimEnd().split("\n")) {
          if (line) records.push(JSON.parse(line) as ModuleTimingRecord);
        }
      }
      const block = Buffer.from(formatTimingBlock(invocation, records));
      // Exit handlers cannot drain an asynchronous stderr write. Pipes may short-write or return
      // EAGAIN, so finish this one block synchronously without losing its footer on a large run.
      const writePause = new Int32Array(new SharedArrayBuffer(4));
      for (let offset = 0; offset < block.length; ) {
        try {
          offset += writeSync(2, block, offset, block.length - offset);
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code !== "EAGAIN") throw error;
          Atomics.wait(writePause, 0, 0, 1);
        }
      }
      rmSync(directory, { recursive: true });
    });
    return created;
  }
}

function listing(argv: readonly string[]): boolean {
  for (let index = 0; index < argv.length; index += 1) {
    const word = argv[index];
    if (word === "--") break;
    if (word === "--list") return true;
    index += valuesTakenAt(argv, index);
  }
  return false;
}

if (
  !listing(process.argv) &&
  (process.env.GITHUB_ACTIONS === "true" || process.env.DISPATCH_E2E_MODULE_TIMING === "1")
) {
  collect();
}
