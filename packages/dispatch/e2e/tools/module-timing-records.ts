/** Checksummed, complete-or-unknown observations; hook events are membership, never extra cost. */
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
export const moduleTimingVersion = 2;
export const moduleTimingBoundary = "playwright-1.64.1:awaited-loader-calls";

export interface TimingInvocation {
  version: typeof moduleTimingVersion;
  boundary: typeof moduleTimingBoundary;
  invocationId: string;
  runnerPid: number;
  nodeVersion: string;
  argv: string[];
  ci: CIIdentity;
  provenance: "ci" | "local";
}
interface ProcessIdentity {
  invocationId: string;
  role: "runner" | "worker";
  pid: number;
  nodeVersion: string;
  workerIndex: number | null;
  parallelIndex: number | null;
  argv: string[];
  ci: CIIdentity;
  provenance: "ci" | "local";
  seq: number;
}
/** Cumulative counters read just before `entryNs` or just after `exitNs`; `atNs`, read before the
 * counters, is on that same monotonic clock. CPU microseconds cover every thread of the process;
 * the event loop is the main thread's, null (unknown) before that loop starts. */
interface ResourceSnapshot {
  atNs: string;
  cpuUserUs: number;
  cpuSystemUs: number;
  eventLoop: { idleMs: number; activeMs: number } | null;
}
export interface ModuleTimingRecord extends ProcessIdentity {
  spanId: string;
  parentSpanId: string | null;
  phase: string;
  bucket: "setup" | "teardown" | "row";
  billable: boolean;
  testFile: string;
  entryNs: string;
  entryResources: ResourceSnapshot;
  exitNs: string;
  exitResources: ResourceSnapshot;
  outcome: "settled" | "failed";
  call: number | null;
}
interface CacheAttempt {
  path: string;
  state: "valid-hit" | "miss" | "invalid" | "unreadable";
  sha256?: string;
  code?: string | null;
}
export interface ModuleTimingObservation extends ProcessIdentity {
  event: string;
  atNs: string;
  mode?: "early" | "late";
  bootstrap?: string;
  cacheDir?: string;
  cacheEntries?: { path: string; sha256: string; valid: boolean }[];
  gaps?: string[];
  counts?: Record<string, number>;
  hooks?: { resolve: number; load: number };
  loads?: number;
  spanId?: string | null;
  parentSpanId?: string | null;
  phase?: string;
  bucket?: "setup" | "teardown" | "row";
  billable?: boolean;
  testFile?: string;
  entryNs?: string;
  entryResources?: ResourceSnapshot;
  call?: number | null;
  url?: string;
  parentURL?: string | null;
  specifier?: string;
  classification?: "measured" | "row" | "outside";
  first?: boolean;
  firstLoad?: number;
  loadSeq?: number;
  cache?: CacheAttempt[];
  transform?: "observed" | "unobserved";
  codePath?: string;
  childPid?: number;
  workers?: number;
  setupFiles?: string[];
  teardownFiles?: string[];
  reporterFiles?: string[];
  mechanism?: string;
  reason?: string;
  failed?: boolean;
}
export interface ModuleTimingBlock extends TimingInvocation {
  records: ModuleTimingRecord[];
  observations: ModuleTimingObservation[];
}
const prefix = "DISPATCH_E2E_MODULE_TIMING_";
const beginPrefix = `${prefix}BEGIN `;
const recordPrefix = `${prefix}RECORD `;
const observationPrefix = `${prefix}OBSERVATION `;
const endPrefix = `${prefix}END `;
function digestOf(...groups: string[][]): string {
  const digest = createHash("sha256");
  for (const payloads of groups)
    for (const payload of payloads) digest.update(payload).update("\n");
  return digest.digest("hex");
}
/** The digest covers the exact invocation, span and observation JSON, each followed by LF. */
export function formatTimingBlock(
  invocation: TimingInvocation,
  records: ModuleTimingRecord[],
  observations: ModuleTimingObservation[]
): string {
  const header: TimingInvocation = {
    version: invocation.version,
    boundary: invocation.boundary,
    invocationId: invocation.invocationId,
    runnerPid: invocation.runnerPid,
    nodeVersion: invocation.nodeVersion,
    argv: invocation.argv,
    ci: invocation.ci,
    provenance: invocation.provenance,
  };
  const headerPayload = JSON.stringify(header);
  const recordPayloads = records.map((item) => JSON.stringify(item));
  const observationPayloads = observations.map((item) => JSON.stringify(item));
  return [
    `${beginPrefix}${headerPayload}`,
    ...recordPayloads.map((payload) => `${recordPrefix}${payload}`),
    ...observationPayloads.map((payload) => `${observationPrefix}${payload}`),
    `${endPrefix}${JSON.stringify({ sha256: digestOf([headerPayload], recordPayloads, observationPayloads), records: records.length, observations: observations.length })}`,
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
function nonnegativeInteger(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}
function finiteNonnegative(value: unknown): value is number {
  return typeof value === "number" && Number.isFinite(value) && value >= 0;
}
function text(value: unknown): value is string {
  return typeof value === "string" && value.length > 0;
}
function timestamp(value: unknown): value is string {
  return typeof value === "string" && /^(0|[1-9]\d*)$/.test(value);
}
function strings(value: unknown): value is string[] {
  return Array.isArray(value) && value.every(text);
}
function resourceSnapshot(value: unknown, field: string): ResourceSnapshot {
  const item = object(value, field);
  requireField(timestamp(item.atNs), `${field} atNs`);
  requireField(
    nonnegativeInteger(item.cpuUserUs) && nonnegativeInteger(item.cpuSystemUs),
    `${field} CPU`
  );
  if (item.eventLoop !== null) {
    const loop = object(item.eventLoop, `${field} eventLoop`);
    requireField(
      finiteNonnegative(loop.idleMs) && finiteNonnegative(loop.activeMs),
      `${field} eventLoop`
    );
  }
  return item as unknown as ResourceSnapshot;
}
function identity(value: Record<string, unknown>): void {
  requireField(text(value.invocationId), "invocationId");
  requireField(strings(value.argv) && value.argv.length > 0, "argv");
  requireField(value.provenance === "ci" || value.provenance === "local", "provenance");
  const ci = object(value.ci, "ci");
  const claimsCI = value.provenance === "ci" || ciKeys.some((key) => ci[key] !== null);
  for (const key of ciKeys) requireField(claimsCI ? text(ci[key]) : ci[key] === null, key);
  requireField(claimsCI === (value.provenance === "ci"), "CI provenance");
  requireField(text(value.nodeVersion) && /^v\d+\.\d+\.\d+/.test(value.nodeVersion), "nodeVersion");
}
function readInvocation(value: unknown): TimingInvocation {
  const item = object(value, "invocation");
  identity(item);
  requireField(item.version === moduleTimingVersion, "version");
  requireField(nonnegativeInteger(item.runnerPid) && item.runnerPid > 0, "runnerPid");
  requireField(item.boundary === moduleTimingBoundary, "boundary");
  return item as unknown as TimingInvocation;
}
function processIdentity(item: Record<string, unknown>, invocation: TimingInvocation): void {
  identity(item);
  requireField(item.invocationId === invocation.invocationId, "record invocationId");
  requireField(item.role === "runner" || item.role === "worker", "role");
  requireField(nonnegativeInteger(item.pid) && item.pid > 0, "pid");
  for (const key of ["workerIndex", "parallelIndex"] as const) {
    requireField(item[key] === null || nonnegativeInteger(item[key]), key);
    requireField(item.role !== "runner" || item[key] === null, `runner ${key}`);
  }
  requireField(
    item.role === "runner" ? item.pid === invocation.runnerPid : item.pid !== invocation.runnerPid,
    "process role"
  );
  requireField(nonnegativeInteger(item.seq), "sequence");
  requireField(JSON.stringify(item.argv) === JSON.stringify(invocation.argv), "invocation argv");
  requireField(item.provenance === invocation.provenance, "invocation provenance");
  const ci = object(item.ci, "ci");
  for (const key of ciKeys) requireField(ci[key] === invocation.ci[key], `invocation ${key}`);
}
function spanFields(item: Record<string, unknown>): void {
  requireField(text(item.spanId), "spanId");
  requireField(item.parentSpanId === null || text(item.parentSpanId), "parentSpanId");
  requireField(text(item.phase), "phase");
  requireField(["setup", "teardown", "row"].includes(String(item.bucket)), "bucket");
  requireField(typeof item.billable === "boolean", "billable");
  requireField(text(item.testFile) && isAbsolute(item.testFile), "testFile");
  requireField(timestamp(item.entryNs), "entryNs");
  requireField(
    item.phase === "loadTestFile"
      ? nonnegativeInteger(item.call) && item.call > 0
      : item.call === null,
    "call count"
  );
  resourceSnapshot(item.entryResources, "entryResources");
}
function readRecord(value: unknown, invocation: TimingInvocation): ModuleTimingRecord {
  const item = object(value, "record");
  processIdentity(item, invocation);
  spanFields(item);
  requireField(
    item.role !== "worker" || (item.workerIndex !== null && item.parallelIndex !== null),
    "worker indexes"
  );
  requireField(timestamp(item.exitNs), "exitNs");
  requireField(BigInt(item.exitNs) >= BigInt(item.entryNs as string), "monotonic interval");
  requireField(item.outcome === "settled" || item.outcome === "failed", "outcome");
  const entry = item.entryResources as ResourceSnapshot;
  const exit = resourceSnapshot(item.exitResources, "exitResources");
  requireField(
    BigInt(entry.atNs) <= BigInt(item.entryNs as string) &&
      BigInt(item.exitNs) <= BigInt(exit.atNs),
    "resource snapshot placement"
  );
  // CPU counts every thread of the process, so no wall-time ceiling applies to its delta.
  requireField(
    exit.cpuUserUs >= entry.cpuUserUs && exit.cpuSystemUs >= entry.cpuSystemUs,
    "decreasing CPU counters"
  );
  // An event loop that has started cannot become unknown again.
  requireField(
    entry.eventLoop === null ||
      (exit.eventLoop !== null &&
        exit.eventLoop.idleMs >= entry.eventLoop.idleMs &&
        exit.eventLoop.activeMs >= entry.eventLoop.activeMs),
    "decreasing event-loop counters"
  );
  return item as unknown as ModuleTimingRecord;
}
function readObservation(value: unknown, invocation: TimingInvocation): ModuleTimingObservation {
  const item = object(value, "observation");
  processIdentity(item, invocation);
  requireField(timestamp(item.atNs), "atNs");
  switch (item.event) {
    case "process-start":
      requireField(item.mode === "early", "incomplete late observation");
      requireField(
        text(item.bootstrap) && text(item.cacheDir) && isAbsolute(item.cacheDir),
        "process bootstrap/cacheDir"
      );
      requireField(Array.isArray(item.cacheEntries), "cacheEntries");
      for (const entry of item.cacheEntries) {
        const cache = object(entry, "cache entry");
        requireField(
          text(cache.path) &&
            isAbsolute(cache.path) &&
            typeof cache.valid === "boolean" &&
            typeof cache.sha256 === "string" &&
            /^[a-f0-9]{64}$/.test(cache.sha256),
          "cache entry"
        );
      }
      break;
    case "process-end":
      object(item.counts, "counts");
      object(item.hooks, "hooks");
      requireField(nonnegativeInteger(item.loads), "loads");
      break;
    case "span-start":
      spanFields(item);
      break;
    case "resolve":
      requireField(
        text(item.specifier) && (item.parentURL === null || text(item.parentURL)),
        "resolve parent/specifier"
      );
      break;
    case "load-start":
      requireField(
        typeof item.first === "boolean" && nonnegativeInteger(item.firstLoad) && item.firstLoad > 0,
        "first load"
      );
      break;
    case "load-end":
      requireField(
        nonnegativeInteger(item.loadSeq) && Array.isArray(item.cache),
        "load completion/cache"
      );
      requireField(
        item.transform === (item.cache.length ? "observed" : "unobserved"),
        "transform observation"
      );
      for (const attempt of item.cache) {
        const cache = object(attempt, "cache attempt");
        requireField(
          text(cache.path) &&
            isAbsolute(cache.path) &&
            ["valid-hit", "miss", "invalid", "unreadable"].includes(String(cache.state)),
          "cache state"
        );
        if (cache.state === "valid-hit" || cache.state === "invalid")
          requireField(
            typeof cache.sha256 === "string" && /^[a-f0-9]{64}$/.test(cache.sha256),
            "cache sha256"
          );
      }
      break;
    case "cache-transfer":
      requireField(
        text(item.testFile) &&
          isAbsolute(item.testFile) &&
          text(item.codePath) &&
          isAbsolute(item.codePath),
        "cache transfer membership"
      );
      break;
    case "worker-fork":
      requireField(nonnegativeInteger(item.childPid) && item.childPid > 0, "childPid");
      break;
    case "configuration":
      requireField(nonnegativeInteger(item.workers) && item.workers > 0, "workers");
      for (const field of ["setupFiles", "teardownFiles", "reporterFiles"])
        requireField(
          Array.isArray(item[field]) &&
            (item[field] as unknown[]).every((file) => text(file) && isAbsolute(file)),
          field
        );
      break;
    case "hook-installed":
      requireField(item.mechanism === "node:module.registerHooks", "hook mechanism");
      break;
    default:
      throw new Error("Invalid module timing evidence: unknown observation");
  }
  if (item.event === "process-start" || item.event === "process-end")
    requireField(Array.isArray(item.gaps) && item.gaps.length === 0, "unobserved boundary/runtime");
  if (["resolve", "load-start", "load-end"].includes(String(item.event))) {
    requireField(text(item.url) && item.url.startsWith("file:"), "module URL");
    requireField(item.spanId === null || text(item.spanId), "module spanId");
    requireField(
      ["measured", "row", "outside"].includes(String(item.classification)),
      "module classification"
    );
    requireField(
      (item.spanId === null) === (item.classification === "outside"),
      "module classification/span"
    );
  }
  return item as unknown as ModuleTimingObservation;
}
function complete(block: ModuleTimingBlock): void {
  requireField(block.records.length > 0, "no loader observations");
  const pids = new Set(block.observations.map((item) => item.pid));
  for (const record of block.records) requireField(pids.has(record.pid), "missing process ledger");
  for (const fork of block.observations.filter((item) => item.event === "worker-fork"))
    requireField(pids.has(fork.childPid as number), "missing worker process");
  for (const pid of pids) {
    const events = block.observations.filter((item) => item.pid === pid);
    const spans = block.records.filter((item) => item.pid === pid);
    const ledger = [...events, ...spans].sort((a, b) => a.seq - b.seq);
    requireField(
      ledger.every((item) => item.nodeVersion === ledger[0]?.nodeVersion),
      "process nodeVersion"
    );
    requireField(
      ledger.every((item, index) => item.seq === index),
      "missing/duplicate process sequence"
    );
    requireField(
      events.filter((item) => item.event === "process-start").length === 1 &&
        ledger[0] === events.find((item) => item.event === "process-start"),
      "missing process start"
    );
    const end = events.find((item) => item.event === "process-end");
    requireField(
      end &&
        events.filter((item) => item.event === "process-end").length === 1 &&
        ledger.at(-1) === end,
      "missing process completion"
    );
    requireField(
      events.filter((item) => item.event === "hook-installed").length === 1,
      "missing hook evidence"
    );
    requireField(
      events.some((item) => item.event === "configuration") &&
        spans.some((item) => item.phase === "config"),
      "missing config boundary"
    );
    const config = spans.find((item) => item.phase === "config");
    requireField(
      config && events.some((item) => item.event === "load-start" && item.spanId === config.spanId),
      "missing config hook membership"
    );
    const starts = events.filter((item) => item.event === "span-start");
    requireField(starts.length === spans.length, "missing span completion");
    const byId = new Map(spans.map((item) => [item.spanId, item]));
    requireField(byId.size === spans.length, "duplicate span");
    const calls: Record<string, number> = {};
    for (const start of starts) {
      const span = byId.get(start.spanId as string);
      requireField(span, "missing span completion");
      for (const field of [
        "parentSpanId",
        "phase",
        "bucket",
        "billable",
        "testFile",
        "entryNs",
        "call",
        "workerIndex",
        "parallelIndex",
      ])
        requireField(
          start[field as keyof ModuleTimingObservation] === span[field as keyof ModuleTimingRecord],
          `span ${field}`
        );
      requireField(
        JSON.stringify(start.entryResources) === JSON.stringify(span.entryResources),
        "span entryResources"
      );
      requireField(
        start.seq < span.seq &&
          BigInt(start.atNs) >= BigInt(span.entryNs) &&
          BigInt(start.atNs) <= BigInt(span.exitNs),
        "span ledger interval"
      );
      const parent = span.parentSpanId === null ? undefined : byId.get(span.parentSpanId);
      requireField(
        span.parentSpanId === null ||
          (parent &&
            BigInt(parent.entryNs) <= BigInt(span.entryNs) &&
            BigInt(parent.exitNs) >= BigInt(span.exitNs)),
        "span parent interval"
      );
      requireField(
        span.billable === (span.bucket !== "row" && (!parent || parent.bucket === "row")),
        "nested/row double charge"
      );
      if (span.phase === "loadTestFile") {
        calls[span.testFile] = (calls[span.testFile] ?? 0) + 1;
        requireField(span.call === calls[span.testFile], "loadTestFile call sequence");
      }
    }
    requireField(
      JSON.stringify(Object.entries(calls).sort()) ===
        JSON.stringify(Object.entries(end.counts ?? {}).sort()),
      "loadTestFile counts"
    );
    const loadStarts = events.filter((item) => item.event === "load-start");
    const loadEnds = events.filter((item) => item.event === "load-end");
    requireField(
      loadStarts.length > 0 && loadStarts.length === loadEnds.length,
      "missing hook load completion"
    );
    const urls = new Set<string>();
    for (const load of loadStarts) {
      const completions = loadEnds.filter(
        (item) => item.loadSeq === load.seq && item.url === load.url
      );
      requireField(completions.length === 1, "missing hook load completion");
      requireField(load.first === !urls.has(load.url as string), "first load membership");
      urls.add(load.url as string);
    }
    requireField(
      end.loads === urls.size &&
        end.hooks?.load === loadStarts.length &&
        end.hooks?.resolve === events.filter((item) => item.event === "resolve").length,
      "partial hook evidence"
    );
    for (const event of events.filter((item) =>
      ["resolve", "load-start", "load-end"].includes(item.event)
    )) {
      if (event.classification === "outside") continue;
      const span = byId.get(event.spanId as string);
      requireField(
        span &&
          BigInt(span.entryNs) <= BigInt(event.atNs) &&
          BigInt(span.exitNs) >= BigInt(event.atNs),
        "module containing span"
      );
      requireField(
        event.classification === (span.bucket === "row" ? "row" : "measured"),
        "module phase"
      );
    }
    // Concurrent top-level spans are retained, not silently dropped or added twice.
    const billable = spans
      .filter((item) => item.billable)
      .sort((a, b) => (BigInt(a.entryNs) < BigInt(b.entryNs) ? -1 : 1));
    for (let index = 1; index < billable.length; index++)
      requireField(
        BigInt(billable[index]?.entryNs ?? "0") >= BigInt(billable[index - 1]?.exitNs ?? "0"),
        "overlapping billable spans: unknown cost"
      );
  }
}
/** Missing, late, truncated, malformed or incomplete evidence throws. Outside loads stay explicit. */
export function readModuleTimingRecords(log: string): ModuleTimingBlock[] {
  const blocks: ModuleTimingBlock[] = [];
  let payloads: string[] | undefined;
  let rawRecords: unknown[] = [];
  let rawObservations: unknown[] = [];
  for (const raw of log.split("\n")) {
    const line = stripVTControlCharacters(raw).replace(/\r$/, "");
    const position = line.indexOf(prefix);
    if (position < 0) continue;
    const structured = line.slice(position);
    if (structured.startsWith(beginPrefix)) {
      requireField(payloads === undefined, "nested block");
      payloads = [structured.slice(beginPrefix.length)];
      rawRecords = [];
      rawObservations = [];
    } else if (structured.startsWith(recordPrefix) || structured.startsWith(observationPrefix)) {
      requireField(payloads !== undefined, "record outside block");
      const record = structured.startsWith(recordPrefix);
      const payload = structured.slice(record ? recordPrefix.length : observationPrefix.length);
      payloads.push(payload);
      (record ? rawRecords : rawObservations).push(JSON.parse(payload));
    } else if (structured.startsWith(endPrefix)) {
      requireField(payloads !== undefined, "end outside block");
      const footer = object(JSON.parse(structured.slice(endPrefix.length)), "footer");
      requireField(footer.sha256 === digestOf(payloads), "sha256 mismatch");
      requireField(
        footer.records === rawRecords.length && footer.observations === rawObservations.length,
        "record count"
      );
      const invocation = readInvocation(JSON.parse(payloads[0] ?? "null"));
      const block = {
        ...invocation,
        records: rawRecords.map((item) => readRecord(item, invocation)),
        observations: rawObservations.map((item) => readObservation(item, invocation)),
      };
      complete(block);
      blocks.push(block);
      payloads = undefined;
    } else throw new Error("Invalid module timing evidence: unknown structured line");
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
