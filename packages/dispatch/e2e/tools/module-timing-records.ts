/** Read the collector's checksummed blocks from raw or timestamp-prefixed Actions job logs. */
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { isAbsolute } from "node:path";
import { stripVTControlCharacters } from "node:util";

export const ciKeys = [
  "GITHUB_RUN_ID",
  "GITHUB_RUN_ATTEMPT",
  "GITHUB_JOB",
  "RUNNER_NAME",
  "GITHUB_SHA",
] as const;

type CIIdentity = Record<(typeof ciKeys)[number], string | null>;

export const moduleTimingVersion = 1;
export const moduleTimingBoundary = "module.import:start:asyncEnd";

export interface TimingInvocation {
  version: typeof moduleTimingVersion;
  invocationId: string;
  runnerPid: number;
  nodeVersion: string;
  boundary: typeof moduleTimingBoundary;
  argv: string[];
  ci: CIIdentity;
}

export interface ModuleTimingRecord {
  invocationId: string;
  role: "runner" | "worker";
  pid: number;
  workerIndex: number | null;
  parallelIndex: number | null;
  testFile: string;
  entryNs: string;
  exitNs: string;
  outcome: "settled" | "failed";
  argv: string[];
  ci: CIIdentity;
}

export interface ModuleTimingBlock extends TimingInvocation {
  records: ModuleTimingRecord[];
}

const prefix = "DISPATCH_E2E_MODULE_TIMING_";
const beginPrefix = `${prefix}BEGIN `;
const recordPrefix = `${prefix}RECORD `;
const endPrefix = `${prefix}END `;

function digestOf(payloads: string[]): string {
  return createHash("sha256")
    .update(`${payloads.join("\n")}\n`)
    .digest("hex");
}

/** The digest covers the exact JSON payloads, each followed by LF, including the invocation. */
export function formatTimingBlock(
  invocation: TimingInvocation,
  records: ModuleTimingRecord[]
): string {
  const payloads = [JSON.stringify(invocation), ...records.map((item) => JSON.stringify(item))];
  return [
    `${beginPrefix}${payloads[0]}`,
    ...payloads.slice(1).map((payload) => `${recordPrefix}${payload}`),
    `${endPrefix}${JSON.stringify({ sha256: digestOf(payloads), records: records.length })}`,
    "",
  ].join("\n");
}

function requireField(condition: unknown, field: string): asserts condition {
  if (!condition) throw new Error(`Invalid module timing evidence: ${field}`);
}

function object(value: unknown, field: string): Record<string, unknown> {
  requireField(value !== null && typeof value === "object" && !Array.isArray(value), field);
  return value as Record<string, unknown>;
}

function identity(value: Record<string, unknown>): void {
  requireField(
    typeof value.invocationId === "string" && value.invocationId.length > 0,
    "invocationId"
  );
  requireField(
    Array.isArray(value.argv) &&
      value.argv.length > 0 &&
      value.argv.every((v) => typeof v === "string"),
    "argv"
  );
  const ci = object(value.ci, "ci");
  const claimsCI = ciKeys.some((key) => ci[key] !== null);
  for (const key of ciKeys) {
    requireField(
      claimsCI ? typeof ci[key] === "string" && ci[key].length > 0 : ci[key] === null,
      key
    );
  }
}

function nonnegative(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

function readInvocation(value: unknown): TimingInvocation {
  const item = object(value, "invocation");
  identity(item);
  requireField(item.version === moduleTimingVersion, "version");
  requireField(nonnegative(item.runnerPid) && item.runnerPid > 0, "runnerPid");
  requireField(typeof item.nodeVersion === "string" && item.nodeVersion.length > 0, "nodeVersion");
  requireField(item.boundary === moduleTimingBoundary, "boundary");
  return item as unknown as TimingInvocation;
}

function readRecord(value: unknown, invocation: TimingInvocation): ModuleTimingRecord {
  const item = object(value, "record");
  identity(item);
  requireField(item.invocationId === invocation.invocationId, "record invocationId");
  requireField(item.role === "runner" || item.role === "worker", "role");
  requireField(nonnegative(item.pid) && item.pid > 0, "pid");
  for (const key of ["workerIndex", "parallelIndex"] as const) {
    requireField(item[key] === null || nonnegative(item[key]), key);
    requireField(
      item.role === "worker" ? item[key] !== null : item[key] === null,
      `${item.role} ${key}`
    );
  }
  requireField(
    item.role === "runner" ? item.pid === invocation.runnerPid : item.pid !== invocation.runnerPid,
    "process role"
  );
  requireField(typeof item.testFile === "string" && isAbsolute(item.testFile), "testFile");
  for (const key of ["entryNs", "exitNs"] as const) {
    requireField(typeof item[key] === "string" && /^(0|[1-9]\d*)$/.test(item[key]), key);
  }
  requireField(
    BigInt(item.exitNs as string) >= BigInt(item.entryNs as string),
    "monotonic interval"
  );
  requireField(item.outcome === "settled" || item.outcome === "failed", "outcome");
  requireField(JSON.stringify(item.argv) === JSON.stringify(invocation.argv), "invocation argv");
  const ci = object(item.ci, "ci");
  for (const key of ciKeys) requireField(ci[key] === invocation.ci[key], `invocation ${key}`);
  return item as unknown as ModuleTimingRecord;
}

/** Missing, truncated, malformed or corrupted evidence throws; absence is never a zero cost. */
export function readModuleTimingRecords(log: string): ModuleTimingBlock[] {
  const blocks: ModuleTimingBlock[] = [];
  let payloads: string[] | undefined;
  for (const raw of log.split("\n")) {
    const line = stripVTControlCharacters(raw).replace(/\r$/, "");
    const position = line.indexOf(prefix);
    if (position < 0) continue;
    const structured = line.slice(position);
    if (structured.startsWith(beginPrefix)) {
      requireField(payloads === undefined, "nested block");
      payloads = [structured.slice(beginPrefix.length)];
    } else if (structured.startsWith(recordPrefix)) {
      requireField(payloads !== undefined, "record outside block");
      payloads.push(structured.slice(recordPrefix.length));
    } else if (structured.startsWith(endPrefix)) {
      requireField(payloads !== undefined, "end outside block");
      const footer = object(JSON.parse(structured.slice(endPrefix.length)), "footer");
      requireField(footer.sha256 === digestOf(payloads), "sha256 mismatch");
      requireField(footer.records === payloads.length - 1, "record count");
      const invocation = readInvocation(JSON.parse(payloads[0] ?? "null"));
      const records = payloads
        .slice(1)
        .map((payload) => readRecord(JSON.parse(payload), invocation));
      requireField(records.length > 0, "no test-file observations");
      const lastExit = new Map<number, bigint>();
      for (const item of records) {
        requireField(
          BigInt(item.entryNs) >= (lastExit.get(item.pid) ?? 0n),
          "overlapping process spans"
        );
        lastExit.set(item.pid, BigInt(item.exitNs));
      }
      blocks.push({ ...invocation, records });
      payloads = undefined;
    } else {
      throw new Error("Invalid module timing evidence: unknown structured line");
    }
  }
  requireField(payloads === undefined, "truncated block");
  requireField(blocks.length > 0, "no timing block");
  return blocks;
}

if (import.meta.main) {
  const file = process.argv[2];
  if (!file) throw new Error("Usage: bun e2e/tools/module-timing-records.ts <job-log-file>");
  console.log(JSON.stringify(readModuleTimingRecords(readFileSync(file, "utf8")), null, 2));
}
