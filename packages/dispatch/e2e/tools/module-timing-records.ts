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
/** `ci`: a CI run's evidence, its five identity fields set. `local`: a run outside CI, all five
 *  null. `action`: a cacheable Bazel test action's evidence, all five null, since a cache hit
 *  would carry the executing run's identity into every run that reads it; the CLI stamps the
 *  identity of the run that read the log (`--served-by`). */
type Provenance = "ci" | "local" | "action";
function isProvenance(value: unknown): value is Provenance {
  return value === "ci" || value === "local" || value === "action";
}
const moduleTimingVersion = 3;
const moduleTimingBoundary = "playwright-1.64.1:awaited-loader-calls";

interface TimingInvocation {
  version: typeof moduleTimingVersion;
  boundary: typeof moduleTimingBoundary;
  invocationId: string;
  runnerPid: number;
  nodeVersion: string;
  argv: string[];
  ci: CIIdentity;
  provenance: Provenance;
}
/** The process that observed an event, with its Playwright indexes at that event, and the event's
 *  place in that process's sequence. The invocation, CI identity and provenance each process
 *  observed equal the block's own, or the block is refused. */
interface EventIdentity {
  role: "runner" | "worker";
  pid: number;
  nodeVersion: string;
  workerIndex: number | null;
  parallelIndex: number | null;
  seq: number;
}
type ProcessContext = Omit<EventIdentity, "seq">;
/** Cumulative counters read just before `entryNs` or just after `exitNs`; `atNs`, read before the
 * counters, is on that same monotonic clock. CPU microseconds cover every thread of the process;
 * the event loop is the main thread's, null (unknown) before that loop starts. */
interface ResourceSnapshot {
  atNs: string;
  cpuUserUs: number;
  cpuSystemUs: number;
  eventLoop: { idleMs: number; activeMs: number } | null;
}
type Bucket = "setup" | "teardown" | "row";
interface SpanFields {
  spanId: string;
  parentSpanId: string | null;
  phase: string;
  bucket: Bucket;
  billable: boolean;
  testFile: string;
  entryNs: string;
  entryResources: ResourceSnapshot;
  call: number | null;
}
export interface ModuleTimingRecord extends EventIdentity, SpanFields {
  exitNs: string;
  exitResources: ResourceSnapshot;
  outcome: "settled" | "failed";
}
interface CacheEntry {
  path: string;
  sha256: string;
  valid: boolean;
}
type CacheAttempt =
  | { path: string; state: "valid-hit" | "invalid"; sha256: string }
  | { path: string; state: "miss" | "unreadable"; code: string | null };
type ModuleLocation =
  | { spanId: string; classification: "measured" | "row" }
  | { spanId: null; classification: "outside" };
type ObservationPayload =
  | {
      event: "process-start";
      mode: "early";
      bootstrap: string;
      cacheDir: string;
      cacheEntries: CacheEntry[];
    }
  | {
      event: "process-end";
      counts: Record<string, number>;
      hooks: { resolve: number; load: number };
      loads: number;
    }
  | ({ event: "span-start" } & SpanFields)
  | ({
      event: "resolve";
      url: string;
      parentURL: string | null;
      specifier: string;
    } & ModuleLocation)
  | ({ event: "load-start"; url: string; first: boolean; firstLoad: number } & ModuleLocation)
  | ({
      event: "load-end";
      url: string;
      loadSeq: number;
      cache: CacheAttempt[];
      transform: "observed" | "unobserved";
      failed?: true;
    } & ModuleLocation)
  | ({ event: "cache-transfer"; testFile: string; codePath: string } & ModuleLocation)
  | { event: "worker-fork"; childPid: number }
  | {
      event: "configuration";
      workers: number;
      setupFiles: string[];
      teardownFiles: string[];
      reporterFiles: string[];
    }
  | { event: "hook-installed"; mechanism: "node:module.registerHooks" };
export type ModuleTimingObservation = EventIdentity & { atNs: string } & ObservationPayload;
type Observed<E extends ModuleTimingObservation["event"]> = Extract<
  ModuleTimingObservation,
  { event: E }
>;
export interface ModuleTimingBlock extends TimingInvocation {
  records: ModuleTimingRecord[];
  observations: ModuleTimingObservation[];
}
const prefix = "DISPATCH_E2E_MODULE_TIMING_";
const frameKinds = ["BEGIN", "CONTEXT", "MANIFEST", "RECORD", "OBSERVATION", "END"] as const;
type FrameKind = (typeof frameKinds)[number];
type DefinitionKind = Exclude<FrameKind, "BEGIN" | "END">;
/** A GitHub Actions log line is `<timestamp> <message>`; `gh run view --log` writes
 *  `<job>\t<step>\t<timestamp> <message>`. GitHub's log download starts some lines with one
 *  U+FEFF, so one U+FEFF is part of the envelope at a raw line's start or just before its
 *  timestamp; any other U+FEFF is message text. Only the one separating space is removed, so an
 *  indented message stays indented and is never a frame. */
const envelope =
  /^(?:(?:[^\t]*\t[^\t]*\t)?\ufeff?\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z |\ufeff)/;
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
function positiveInteger(value: unknown): value is number {
  return nonnegativeInteger(value) && value > 0;
}
function finiteNonnegative(value: unknown): value is number {
  return typeof value === "number" && Number.isFinite(value) && value >= 0;
}
function text(value: unknown): value is string {
  return typeof value === "string" && value.length > 0;
}
function absolute(value: unknown): value is string {
  return text(value) && isAbsolute(value);
}
function timestamp(value: unknown): value is string {
  return typeof value === "string" && /^(0|[1-9]\d*)$/.test(value);
}
function strings(value: unknown): value is string[] {
  return Array.isArray(value) && value.every(text);
}
function digest(value: unknown): value is string {
  return typeof value === "string" && /^[a-f0-9]{64}$/.test(value);
}
function sha256(...payloads: string[]): string {
  const hash = createHash("sha256");
  for (const payload of payloads) hash.update(payload).update("\n");
  return hash.digest("hex");
}
function json(payload: string, field: string): unknown {
  try {
    return JSON.parse(payload);
  } catch {
    throw new Error(`Invalid module timing evidence: malformed ${field}`);
  }
}
function resourceSnapshot(value: unknown, field: string): ResourceSnapshot {
  const item = object(value, field);
  requireField(timestamp(item.atNs), `${field} atNs`);
  requireField(
    nonnegativeInteger(item.cpuUserUs) && nonnegativeInteger(item.cpuSystemUs),
    `${field} CPU`
  );
  let eventLoop: ResourceSnapshot["eventLoop"] = null;
  if (item.eventLoop !== null) {
    const loop = object(item.eventLoop, `${field} eventLoop`);
    requireField(
      finiteNonnegative(loop.idleMs) && finiteNonnegative(loop.activeMs),
      `${field} eventLoop`
    );
    eventLoop = { idleMs: loop.idleMs, activeMs: loop.activeMs };
  }
  return {
    atNs: item.atNs,
    cpuUserUs: item.cpuUserUs,
    cpuSystemUs: item.cpuSystemUs,
    eventLoop,
  };
}
function ciIdentity(value: unknown, provenance: unknown): CIIdentity {
  requireField(isProvenance(provenance), "provenance");
  const ci = object(value, "ci");
  const claimsCI = provenance === "ci" || ciKeys.some((key) => ci[key] !== null);
  const field = (key: (typeof ciKeys)[number]): string | null => {
    const entry = ci[key];
    if (claimsCI) {
      requireField(text(entry), key);
      return entry;
    }
    requireField(entry === null, key);
    return entry;
  };
  const identity: CIIdentity = {
    GITHUB_RUN_ID: field("GITHUB_RUN_ID"),
    GITHUB_RUN_ATTEMPT: field("GITHUB_RUN_ATTEMPT"),
    GITHUB_JOB: field("GITHUB_JOB"),
    RUNNER_NAME: field("RUNNER_NAME"),
    GITHUB_SHA: field("GITHUB_SHA"),
  };
  requireField(claimsCI === (provenance === "ci"), "CI provenance");
  return identity;
}
function nodeVersion(value: unknown): string {
  requireField(text(value) && /^v\d+\.\d+\.\d+/.test(value), "nodeVersion");
  return value;
}
function readInvocation(value: unknown): TimingInvocation {
  const item = object(value, "invocation");
  requireField(text(item.invocationId), "invocationId");
  requireField(strings(item.argv) && item.argv.length > 0, "argv");
  const ci = ciIdentity(item.ci, item.provenance);
  requireField(isProvenance(item.provenance), "provenance");
  const version = nodeVersion(item.nodeVersion);
  requireField(item.version === moduleTimingVersion, "version");
  requireField(positiveInteger(item.runnerPid), "runnerPid");
  requireField(item.boundary === moduleTimingBoundary, "boundary");
  return {
    version: item.version,
    boundary: item.boundary,
    invocationId: item.invocationId,
    runnerPid: item.runnerPid,
    nodeVersion: version,
    argv: item.argv,
    ci,
    provenance: item.provenance,
  };
}
/** A process context binds what one process observed of its invocation and CI identity to the
 *  block's header; a worker's inherited handoff is checked here, not assumed. */
function readContext(value: unknown, invocation: TimingInvocation): [string, ProcessContext] {
  const item = object(value, "context");
  requireField(text(item.id), "context id");
  requireField(item.invocationId === invocation.invocationId, "context invocationId");
  requireField(item.role === "runner" || item.role === "worker", "role");
  requireField(positiveInteger(item.pid), "pid");
  requireField(
    item.role === "runner" ? item.pid === invocation.runnerPid : item.pid !== invocation.runnerPid,
    "process role"
  );
  const version = nodeVersion(item.nodeVersion);
  const indexes: Record<"workerIndex" | "parallelIndex", number | null> = {
    workerIndex: null,
    parallelIndex: null,
  };
  for (const key of ["workerIndex", "parallelIndex"] as const) {
    const index = item[key];
    requireField(index === null || nonnegativeInteger(index), key);
    requireField(item.role !== "runner" || index === null, `runner ${key}`);
    indexes[key] = index;
  }
  requireField(item.provenance === invocation.provenance, "invocation provenance");
  const ci = object(item.ci, "ci");
  for (const key of ciKeys) requireField(ci[key] === invocation.ci[key], `invocation ${key}`);
  return [item.id, { role: item.role, pid: item.pid, nodeVersion: version, ...indexes }];
}
function cacheEntry(value: unknown): CacheEntry {
  const item = object(value, "cache entry");
  requireField(
    absolute(item.path) && typeof item.valid === "boolean" && digest(item.sha256),
    "cache entry"
  );
  return { path: item.path, sha256: item.sha256, valid: item.valid };
}
/** A manifest is one distinct transform-cache state, written once however many processes start
 *  in it; its id is the SHA-256 of its entries' JSON. */
function readManifest(value: unknown): [string, CacheEntry[]] {
  const item = object(value, "cache manifest");
  requireField(Array.isArray(item.entries), "cache manifest entries");
  const entries = item.entries.map(cacheEntry);
  requireField(
    typeof item.id === "string" &&
      item.id === createHash("sha256").update(JSON.stringify(item.entries)).digest("hex"),
    "cache manifest digest"
  );
  return [item.id, entries];
}
function definitions<T>(
  values: readonly unknown[],
  field: string,
  read: (value: unknown) => [string, T]
): Map<string, T> {
  const defined = new Map<string, T>();
  for (const value of values) {
    const [id, definition] = read(value);
    requireField(!defined.has(id), `redefined ${field}`);
    defined.set(id, definition);
  }
  return defined;
}
function eventIdentity(
  item: Record<string, unknown>,
  contexts: ReadonlyMap<string, ProcessContext>
): EventIdentity {
  const context = text(item.ctx) ? contexts.get(item.ctx) : undefined;
  requireField(context, "unknown context reference");
  requireField(nonnegativeInteger(item.seq), "sequence");
  return { ...context, seq: item.seq };
}
function spanFields(item: Record<string, unknown>): SpanFields {
  requireField(text(item.spanId), "spanId");
  requireField(item.parentSpanId === null || text(item.parentSpanId), "parentSpanId");
  requireField(text(item.phase), "phase");
  requireField(
    item.bucket === "setup" || item.bucket === "teardown" || item.bucket === "row",
    "bucket"
  );
  requireField(typeof item.billable === "boolean", "billable");
  requireField(absolute(item.testFile), "testFile");
  requireField(timestamp(item.entryNs), "entryNs");
  const call = item.call;
  requireField(
    (call === null || positiveInteger(call)) && (item.phase === "loadTestFile") === (call !== null),
    "call count"
  );
  return {
    spanId: item.spanId,
    parentSpanId: item.parentSpanId,
    phase: item.phase,
    bucket: item.bucket,
    billable: item.billable,
    testFile: item.testFile,
    entryNs: item.entryNs,
    entryResources: resourceSnapshot(item.entryResources, "entryResources"),
    call,
  };
}
function readRecord(
  value: unknown,
  contexts: ReadonlyMap<string, ProcessContext>
): ModuleTimingRecord {
  const item = object(value, "record");
  const identity = eventIdentity(item, contexts);
  const span = spanFields(item);
  requireField(
    identity.role !== "worker" ||
      (identity.workerIndex !== null && identity.parallelIndex !== null),
    "worker indexes"
  );
  requireField(timestamp(item.exitNs), "exitNs");
  requireField(BigInt(item.exitNs) >= BigInt(span.entryNs), "monotonic interval");
  requireField(item.outcome === "settled" || item.outcome === "failed", "outcome");
  const entry = span.entryResources;
  const exit = resourceSnapshot(item.exitResources, "exitResources");
  requireField(
    BigInt(entry.atNs) <= BigInt(span.entryNs) && BigInt(item.exitNs) <= BigInt(exit.atNs),
    "resource snapshot placement"
  );
  // CPU counts every thread of the process, so no wall-time ceiling applies to its delta.
  // gVisor can move time between user and system; only their total must not decrease.
  // Each part is a safe integer, but their sum may exceed Number.MAX_SAFE_INTEGER.
  requireField(
    BigInt(exit.cpuUserUs) + BigInt(exit.cpuSystemUs) >=
      BigInt(entry.cpuUserUs) + BigInt(entry.cpuSystemUs),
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
  return { ...identity, ...span, exitNs: item.exitNs, exitResources: exit, outcome: item.outcome };
}
function moduleLocation(item: Record<string, unknown>): ModuleLocation {
  requireField(item.spanId === null || text(item.spanId), "module spanId");
  if (item.classification === "outside") {
    requireField(item.spanId === null, "module classification/span");
    return { spanId: null, classification: "outside" };
  }
  requireField(
    item.classification === "measured" || item.classification === "row",
    "module classification"
  );
  requireField(item.spanId !== null, "module classification/span");
  return { spanId: item.spanId, classification: item.classification };
}
function moduleURL(item: Record<string, unknown>): string {
  requireField(text(item.url) && item.url.startsWith("file:"), "module URL");
  return item.url;
}
function cacheAttempt(value: unknown): CacheAttempt {
  const item = object(value, "cache attempt");
  requireField(absolute(item.path), "cache state");
  if (item.state === "valid-hit" || item.state === "invalid") {
    requireField(digest(item.sha256), "cache sha256");
    return { path: item.path, state: item.state, sha256: item.sha256 };
  }
  requireField(item.state === "miss" || item.state === "unreadable", "cache state");
  requireField(item.code === null || text(item.code), "cache read code");
  return { path: item.path, state: item.state, code: item.code };
}
function emptyGaps(item: Record<string, unknown>): void {
  requireField(Array.isArray(item.gaps), "unobserved boundary/runtime");
  requireField(
    item.gaps.length === 0,
    `unobserved boundary/runtime: ${item.gaps.map(String).join("; ")}`
  );
}
function payload(
  item: Record<string, unknown>,
  manifests: ReadonlyMap<string, CacheEntry[]>
): ObservationPayload {
  switch (item.event) {
    case "process-start": {
      requireField(item.mode === "early", "incomplete late observation");
      requireField(text(item.bootstrap) && absolute(item.cacheDir), "process bootstrap/cacheDir");
      emptyGaps(item);
      const cacheEntries =
        typeof item.cacheManifest === "string" ? manifests.get(item.cacheManifest) : undefined;
      requireField(cacheEntries, "unresolved cache manifest");
      return {
        event: item.event,
        mode: item.mode,
        bootstrap: item.bootstrap,
        cacheDir: item.cacheDir,
        cacheEntries,
      };
    }
    case "process-end": {
      emptyGaps(item);
      const counts: Record<string, number> = {};
      for (const [file, count] of Object.entries(object(item.counts, "counts"))) {
        requireField(positiveInteger(count), "counts");
        counts[file] = count;
      }
      const hooks = object(item.hooks, "hooks");
      requireField(nonnegativeInteger(hooks.resolve) && nonnegativeInteger(hooks.load), "hooks");
      requireField(nonnegativeInteger(item.loads), "loads");
      return {
        event: item.event,
        counts,
        hooks: { resolve: hooks.resolve, load: hooks.load },
        loads: item.loads,
      };
    }
    case "span-start":
      return { event: item.event, ...spanFields(item) };
    case "resolve": {
      const url = moduleURL(item);
      requireField(
        text(item.specifier) && (item.parentURL === null || text(item.parentURL)),
        "resolve parent/specifier"
      );
      return {
        event: item.event,
        url,
        parentURL: item.parentURL,
        specifier: item.specifier,
        ...moduleLocation(item),
      };
    }
    case "load-start": {
      const url = moduleURL(item);
      requireField(
        typeof item.first === "boolean" && positiveInteger(item.firstLoad),
        "first load"
      );
      return {
        event: item.event,
        url,
        first: item.first,
        firstLoad: item.firstLoad,
        ...moduleLocation(item),
      };
    }
    case "load-end": {
      const url = moduleURL(item);
      requireField(
        nonnegativeInteger(item.loadSeq) && Array.isArray(item.cache),
        "load completion/cache"
      );
      const transform = item.cache.length ? "observed" : "unobserved";
      requireField(item.transform === transform, "transform observation");
      requireField(item.failed === undefined || item.failed === true, "load failure");
      return {
        event: item.event,
        url,
        loadSeq: item.loadSeq,
        cache: item.cache.map(cacheAttempt),
        transform,
        ...(item.failed ? { failed: item.failed } : {}),
        ...moduleLocation(item),
      };
    }
    case "cache-transfer":
      requireField(absolute(item.testFile) && absolute(item.codePath), "cache transfer membership");
      return {
        event: item.event,
        testFile: item.testFile,
        codePath: item.codePath,
        ...moduleLocation(item),
      };
    case "worker-fork":
      requireField(positiveInteger(item.childPid), "childPid");
      return { event: item.event, childPid: item.childPid };
    case "configuration": {
      requireField(positiveInteger(item.workers), "workers");
      const files = (field: "setupFiles" | "teardownFiles" | "reporterFiles"): string[] => {
        const value = item[field];
        requireField(Array.isArray(value) && value.every(absolute), field);
        return value;
      };
      return {
        event: item.event,
        workers: item.workers,
        setupFiles: files("setupFiles"),
        teardownFiles: files("teardownFiles"),
        reporterFiles: files("reporterFiles"),
      };
    }
    case "hook-installed":
      requireField(item.mechanism === "node:module.registerHooks", "hook mechanism");
      return { event: item.event, mechanism: item.mechanism };
    default:
      throw new Error("Invalid module timing evidence: unknown observation");
  }
}
function readObservation(
  value: unknown,
  contexts: ReadonlyMap<string, ProcessContext>,
  manifests: ReadonlyMap<string, CacheEntry[]>
): ModuleTimingObservation {
  const item = object(value, "observation");
  const identity = eventIdentity(item, contexts);
  requireField(timestamp(item.atNs), "atNs");
  return { ...identity, atNs: item.atNs, ...payload(item, manifests) };
}
function ofEvent<E extends ModuleTimingObservation["event"]>(
  items: readonly ModuleTimingObservation[],
  event: E
): Observed<E>[] {
  return items.filter((item): item is Observed<E> => item.event === event);
}
const sharedSpanFields = [
  "parentSpanId",
  "phase",
  "bucket",
  "billable",
  "testFile",
  "entryNs",
  "call",
  "workerIndex",
  "parallelIndex",
] as const;
function complete(block: ModuleTimingBlock): void {
  requireField(block.records.length > 0, "no loader observations");
  const pids = new Set(block.observations.map((item) => item.pid));
  for (const record of block.records) requireField(pids.has(record.pid), "missing process ledger");
  for (const fork of ofEvent(block.observations, "worker-fork"))
    requireField(pids.has(fork.childPid), "missing worker process");
  for (const pid of pids) {
    const events = block.observations.filter((item) => item.pid === pid);
    const spans = block.records.filter((item) => item.pid === pid);
    const ledger: EventIdentity[] = [...events, ...spans].sort((a, b) => a.seq - b.seq);
    requireField(
      ledger.every((item) => item.nodeVersion === ledger[0]?.nodeVersion),
      "process nodeVersion"
    );
    requireField(
      ledger.every((item, index) => item.seq === index),
      "missing/duplicate process sequence"
    );
    const processStarts = ofEvent(events, "process-start");
    requireField(
      processStarts.length === 1 && ledger[0] === processStarts[0],
      "missing process start"
    );
    const ends = ofEvent(events, "process-end");
    const end = ends[0];
    requireField(end && ends.length === 1 && ledger.at(-1) === end, "missing process completion");
    requireField(ofEvent(events, "hook-installed").length === 1, "missing hook evidence");
    requireField(
      ofEvent(events, "configuration").length > 0 && spans.some((item) => item.phase === "config"),
      "missing config boundary"
    );
    const loadStarts = ofEvent(events, "load-start");
    const config = spans.find((item) => item.phase === "config");
    requireField(
      config && loadStarts.some((item) => item.spanId === config.spanId),
      "missing config hook membership"
    );
    const starts = ofEvent(events, "span-start");
    requireField(starts.length === spans.length, "missing span completion");
    const byId = new Map(spans.map((item) => [item.spanId, item]));
    requireField(byId.size === spans.length, "duplicate span");
    const calls: Record<string, number> = {};
    for (const start of starts) {
      const span = byId.get(start.spanId);
      requireField(span, "missing span completion");
      for (const field of sharedSpanFields)
        requireField(start[field] === span[field], `span ${field}`);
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
        JSON.stringify(Object.entries(end.counts).sort()),
      "loadTestFile counts"
    );
    const loadEnds = ofEvent(events, "load-end");
    requireField(
      loadStarts.length > 0 && loadStarts.length === loadEnds.length,
      "missing hook load completion"
    );
    const completions = new Map<string, number>();
    for (const item of loadEnds) {
      const key = JSON.stringify([item.loadSeq, item.url]);
      completions.set(key, (completions.get(key) ?? 0) + 1);
    }
    const urls = new Set<string>();
    for (const load of loadStarts) {
      requireField(
        completions.get(JSON.stringify([load.seq, load.url])) === 1,
        "missing hook load completion"
      );
      requireField(load.first === !urls.has(load.url), "first load membership");
      urls.add(load.url);
    }
    const resolves = ofEvent(events, "resolve");
    requireField(
      end.loads === urls.size &&
        end.hooks.load === loadStarts.length &&
        end.hooks.resolve === resolves.length,
      "partial hook evidence"
    );
    for (const event of [...resolves, ...loadStarts, ...loadEnds]) {
      if (event.spanId === null) continue;
      const span = byId.get(event.spanId);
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
interface OpenBlock {
  header: unknown;
  payloads: string[];
  definitions: Record<DefinitionKind, unknown[]>;
}
function closeBlock(open: OpenBlock, footerValue: unknown): ModuleTimingBlock {
  const footer = object(footerValue, "footer");
  const { CONTEXT, MANIFEST, RECORD, OBSERVATION } = open.definitions;
  requireField(footer.sha256 === sha256(...open.payloads), "sha256 mismatch");
  requireField(
    footer.contexts === CONTEXT.length &&
      footer.manifests === MANIFEST.length &&
      footer.records === RECORD.length &&
      footer.observations === OBSERVATION.length,
    "record count"
  );
  const invocation = readInvocation(open.header);
  const contexts = definitions(CONTEXT, "context", (value) => readContext(value, invocation));
  const manifests = definitions(MANIFEST, "cache manifest", readManifest);
  const block = {
    ...invocation,
    records: RECORD.map((value) => readRecord(value, contexts)),
    observations: OBSERVATION.map((value) => readObservation(value, contexts, manifests)),
  };
  complete(block);
  return block;
}
function isFrameKind(kind: string): kind is FrameKind {
  return (frameKinds as readonly string[]).includes(kind);
}
function frameOf(raw: string): { kind: FrameKind; payload: string } | undefined {
  const line = stripVTControlCharacters(raw).replace(/\r$/, "");
  const message = line.slice(envelope.exec(line)?.[0].length ?? 0);
  if (!message.startsWith(prefix)) return undefined;
  const space = message.indexOf(" ", prefix.length);
  const kind = message.slice(prefix.length, space < 0 ? undefined : space);
  requireField(space >= 0 && isFrameKind(kind), "unknown structured line");
  return { kind, payload: message.slice(space + 1) };
}
/** Reads every block of a whole log, raw or in a supported envelope. Missing, late, truncated,
 *  malformed or incomplete evidence anywhere in the log throws. Outside loads stay explicit. */
export function readModuleTimingRecords(log: string): ModuleTimingBlock[] {
  const blocks: ModuleTimingBlock[] = [];
  let open: OpenBlock | undefined;
  for (const raw of log.split("\n")) {
    const frame = frameOf(raw);
    if (!frame) continue;
    if (frame.kind === "BEGIN") {
      requireField(open === undefined, "nested block");
      open = {
        header: json(frame.payload, "invocation"),
        payloads: [frame.payload],
        definitions: { CONTEXT: [], MANIFEST: [], RECORD: [], OBSERVATION: [] },
      };
    } else if (frame.kind === "END") {
      requireField(open !== undefined, "end outside block");
      blocks.push(closeBlock(open, json(frame.payload, "footer")));
      open = undefined;
    } else {
      requireField(open !== undefined, "record outside block");
      open.payloads.push(frame.payload);
      open.definitions[frame.kind].push(json(frame.payload, frame.kind.toLowerCase()));
    }
  }
  requireField(open === undefined, "truncated block");
  requireField(blocks.length > 0, "no timing block");
  return blocks;
}
/** The identity of the CI run that read a log, from its run identity file: the `NAME=value` lines
 *  setup-bazel writes to $RUNNER_TEMP/run-identity.env, each of the five fields once and non-empty,
 *  every other line ignored, as .github/scripts/dispatch-browser-run-identity.sh reads it. */
export function servedByIdentity(file: string): Record<(typeof ciKeys)[number], string> {
  const found = new Map<string, string>();
  for (const line of file.split("\n")) {
    const at = line.indexOf("=");
    const name = at < 0 ? line : line.slice(0, at);
    if (!(ciKeys as readonly string[]).includes(name)) continue;
    requireField(!found.has(name), `served-by ${name} given twice`);
    found.set(name, line.slice(at + 1));
  }
  const identity = {} as Record<(typeof ciKeys)[number], string>;
  for (const key of ciKeys) {
    const value = found.get(key);
    requireField(text(value), `served-by ${key}`);
    identity[key] = value;
  }
  return identity;
}
if (import.meta.main) {
  const usage =
    "Usage: bun e2e/tools/module-timing-records.ts <job-log-file> [--served-by <run-identity.env>]";
  const [file, flag, identityFile, ...rest] = process.argv.slice(2);
  if (!file || rest.length > 0 || (flag !== undefined && (flag !== "--served-by" || !identityFile)))
    throw new Error(usage);
  const blocks = readModuleTimingRecords(readFileSync(file, "utf8"));
  // Each block with the identity of the run that read the log, which a cached action's evidence
  // (`action` provenance) does not carry itself.
  const servedBy = identityFile ? servedByIdentity(readFileSync(identityFile, "utf8")) : undefined;
  console.log(
    JSON.stringify(
      servedBy ? blocks.map((block) => ({ ...block, servedBy })) : blocks,
      null,
      2
    )
  );
}
