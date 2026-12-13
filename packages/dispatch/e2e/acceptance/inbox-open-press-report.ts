/*
 * The report of `inbox-open-press.e2e.ts`: for each kind of Inbox row and each of its presses
 * (`cold`, `warm`), the press time and the part of it that each cause takes.
 *
 *   bun e2e/acceptance/inbox-open-press-report.ts <out> <dist>
 *
 * <out> is the spec's output directory, which also holds `server.log`, the access log of the
 * stack the spec ran against; <dist> is the web build the stack served, with its source maps in
 * `source-maps/`. It prints Markdown and writes `<out>/report.json`.
 *
 * The parts of a press, from its click (the click's event time) to its draw (the first frame after
 * its result is in the pane):
 * - `before_request`: from the click to the start of the row's own read (the read whose answer the
 *   result is drawn from, `OWN_READS`), or the whole press when it makes no such read;
 * - `request`: from the read's start to its first byte (Resource Timing), of which `server` is the
 *   handler's own time from the access log (`elapsed_ms`) and `network` the rest;
 * - `transfer`: from the first byte to the last;
 * - `parse`: the body's read and `JSON.parse` (the page's wrapped `Response.prototype.json`);
 * - `draw`: from the parse's end to the draw.
 * Beside them: every other read the press waited on, the main thread's self time by trace event
 * from the click to the draw, and the CPU profile's self time in that window by source module and
 * function, through the build's source maps.
 */

import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { basename, join } from "node:path";

const [out, dist] = process.argv.slice(2);
if (out === undefined || dist === undefined) {
  throw new Error("usage: inbox-open-press-report.ts <out> <dist>");
}

/** The read each kind's result is drawn from. A kind with none is drawn from the Inbox row. */
const OWN_READS: Record<string, RegExp | undefined> = {
  agent: /\/api\/v1\/agents\/[^/]+\/messages(\?|$)/,
  "answered-ask": /\/api\/v1\/asks\/[^/?]+(\?|$)/,
  approval: undefined,
  decision: undefined,
  "document-comment": /\/api\/v1\/artifacts\/[^/]+\/comments(\?|$)/,
  "issue-comment": /\/api\/v1\/issues\/[^/]+\/comments(\?|$)/,
  "issue-message": /\/api\/v1\/issues\/[^/]+\/messages(\?|$)/,
  "open-ask": undefined,
  "spec-comment": /\/api\/v1\/issues\/[^/]+\/comments(\?|$)/,
};

interface Resource {
  readonly name: string;
  readonly startTime: number;
  readonly requestStart: number;
  readonly responseStart: number;
  readonly responseEnd: number;
  readonly transferSize: number;
  readonly decodedBodySize: number;
}
interface JsonRead {
  readonly url: string;
  readonly start: number;
  readonly read: number;
  readonly parsed: number;
  readonly chars: number;
}
interface PressRecord {
  readonly clickedAt: number;
  readonly drawn: { found: number; painted: number } | null;
  /** The result's first element paint by Element Timing, or null where none was reported. */
  readonly native: number | null;
  readonly clicks: { type: string; t: number }[];
  readonly jsonReads: JsonRead[];
  readonly resources: Resource[];
  readonly timed: { url: string; requestId: string | null; status: number }[];
}
interface TraceEvent {
  readonly name: string;
  readonly ph: string;
  readonly ts: number;
  readonly dur?: number;
  readonly pid: number;
  readonly tid: number;
  readonly cat: string;
  readonly args?: { data?: { type?: string }; name?: string };
}
interface ProfileNode {
  readonly id: number;
  readonly callFrame: {
    functionName: string;
    url: string;
    lineNumber: number;
    columnNumber: number;
  };
}
interface CpuProfile {
  readonly nodes: ProfileNode[];
  readonly startTime: number;
  readonly samples: number[];
  readonly timeDeltas: number[];
}
interface AccessLine {
  readonly time: string;
  readonly path: string;
  readonly userAgent: string;
  readonly requestId: string | undefined;
  readonly elapsedMs: number;
  readonly dbMs: number;
  readonly dbCalls: number;
  readonly dbWaitMs: number;
  readonly bytes: number;
}

// --- the access log -------------------------------------------------------------------------

function field(line: string, name: string): string | undefined {
  const match = new RegExp(`(?:^| )${name}=("(?:[^"\\\\]|\\\\.)*"|\\S+)`).exec(line);
  if (match?.[1] === undefined) return undefined;
  return match[1].startsWith('"') ? (JSON.parse(match[1]) as string) : match[1];
}

function accessLines(): AccessLine[] {
  const path = join(out, "server.log");
  if (!existsSync(path)) return [];
  return readFileSync(path, "utf8")
    .split("\n")
    .filter((line) => line.includes('msg="dispatch: request"') && line.includes("inbox-open-press/"))
    .map((line) => ({
      bytes: Number(field(line, "bytes") ?? "0"),
      dbCalls: Number(field(line, "db_calls") ?? "0"),
      dbMs: Number(field(line, "db_ms") ?? "0"),
      dbWaitMs: Number(field(line, "db_wait_ms") ?? "0"),
      elapsedMs: Number(field(line, "elapsed_ms") ?? "0"),
      path: field(line, "path") ?? "",
      requestId: field(line, "request_id"),
      time: field(line, "time") ?? "",
      userAgent: field(line, "user_agent") ?? "",
    }));
}

// --- source maps ------------------------------------------------------------------------------

type TraceMapping = {
  TraceMap: new (map: string) => unknown;
  originalPositionFor: (
    map: unknown,
    position: { line: number; column: number }
  ) => { source: string | null; line: number | null; name: string | null };
};

/** The source-map reader Vite installs, found in Bun's store, since `@legion/dispatch` does not
 *  declare it and an isolated install links only declared packages (as
 *  `scripts/e2e/dispatch-browser-timing/placement-profile.mjs` finds it). */
async function traceMapping(): Promise<TraceMapping> {
  const store = join(process.cwd(), "../../node_modules/.bun");
  const found = readdirSync(store)
    .filter((name) => name.startsWith("@jridgewell+trace-mapping@"))
    .sort()
    .at(-1);
  if (found === undefined) throw new Error(`no @jridgewell/trace-mapping under ${store}`);
  return (await import(
    join(store, found, "node_modules/@jridgewell/trace-mapping/dist/trace-mapping.mjs")
  )) as TraceMapping;
}

const mapping = await traceMapping();
const maps = new Map<string, unknown>();
function mapFor(url: string): unknown {
  const file = basename(new URL(url, "http://x").pathname);
  if (!maps.has(file)) {
    const path = join(dist, "source-maps", `${file}.map`);
    maps.set(file, existsSync(path) ? new mapping.TraceMap(readFileSync(path, "utf8")) : null);
  }
  return maps.get(file);
}

/** A frame's place in the source: its module (a package, or a file of this repository) and its
 *  function, through the build's source map. */
function placeOf(frame: ProfileNode["callFrame"]): { module: string; fn: string } {
  if (frame.url === "") {
    return { fn: frame.functionName || "(anonymous)", module: frame.functionName || "(native)" };
  }
  const map = mapFor(frame.url);
  if (map === null || map === undefined) {
    return { fn: frame.functionName || "(anonymous)", module: basename(frame.url) };
  }
  const position = mapping.originalPositionFor(map, {
    column: frame.columnNumber,
    line: frame.lineNumber + 1,
  });
  const source = position.source ?? basename(frame.url);
  const packageMatch = /node_modules\/(?:\.bun\/[^/]+\/node_modules\/)?((?:@[^/]+\/)?[^/]+)/.exec(
    source
  );
  const module = packageMatch?.[1] ?? source.replace(/^.*?packages\//, "packages/");
  return {
    fn: `${frame.functionName || position.name || "(anonymous)"} ${module}:${position.line ?? "?"}`,
    module,
  };
}

// --- the trace ---------------------------------------------------------------------------------

interface Trace {
  /** The renderer main thread's events. */
  readonly onMain: TraceEvent[];
  /** The trace's time (microseconds) of the press's click and of the draw mark, where found. */
  readonly clickTs: number | undefined;
  readonly drawnTs: number | undefined;
}

function loadTrace(path: string): Trace {
  if (!existsSync(path)) return { clickTs: undefined, drawnTs: undefined, onMain: [] };
  const parsed = JSON.parse(readFileSync(path, "utf8")) as
    | { traceEvents: TraceEvent[] }
    | TraceEvent[];
  const events = Array.isArray(parsed) ? parsed : parsed.traceEvents;
  const main = events.find(
    (event) => event.name === "thread_name" && event.args?.name === "CrRendererMain"
  );
  const onMain = events.filter(
    (event) => main !== undefined && event.pid === main.pid && event.tid === main.tid
  );
  return {
    clickTs: onMain.find(
      (event) => event.name === "EventDispatch" && event.args?.data?.type === "click"
    )?.ts,
    drawnTs: events.find((event) => event.name === "inbox-open-press-drawn")?.ts,
    onMain,
  };
}

/** The main thread's self time by trace event name in [from, to] (trace microseconds), in ms. */
function selfByName(trace: Trace, from: number, to: number): Record<string, number> {
  const selfMs: Record<string, number> = {};
  const spans = trace.onMain
    .filter((event) => event.ph === "X" && event.dur !== undefined)
    .filter((event) => event.ts + (event.dur ?? 0) > from && event.ts < to)
    .sort((left, right) => left.ts - right.ts || (right.dur ?? 0) - (left.dur ?? 0));
  const stack: { end: number; name: string; childUs: number; ownUs: number }[] = [];
  const close = (until: number) => {
    while (stack.length > 0 && (stack.at(-1)?.end ?? 0) <= until) {
      const done = stack.pop();
      if (done === undefined) break;
      selfMs[done.name] = (selfMs[done.name] ?? 0) + Math.max(0, done.ownUs - done.childUs) / 1000;
      const parent = stack.at(-1);
      if (parent !== undefined) parent.childUs += done.ownUs;
    }
  };
  for (const span of spans) {
    close(span.ts);
    const end = span.ts + (span.dur ?? 0);
    stack.push({
      childUs: 0,
      end,
      name: span.name,
      ownUs: Math.min(end, to) - Math.max(span.ts, from),
    });
  }
  close(Number.POSITIVE_INFINITY);
  return selfMs;
}

/** The time in [from, to] (trace microseconds) the main thread ran a task, in ms. */
function busyMs(trace: Trace, from: number, to: number): number {
  let total = 0;
  let reached = Number.NEGATIVE_INFINITY;
  const tasks = trace.onMain
    .filter(
      (event) =>
        event.ph === "X" &&
        (event.name === "ThreadControllerImpl::RunTask" || event.name === "RunTask")
    )
    .sort((left, right) => left.ts - right.ts);
  for (const task of tasks) {
    const end = task.ts + (task.dur ?? 0);
    const start = Math.max(task.ts, reached, from);
    if (Math.min(end, to) > start) total += Math.min(end, to) - start;
    reached = Math.max(reached, end);
  }
  return total / 1000;
}

// --- the profile -------------------------------------------------------------------------------

interface Profile {
  readonly samples: { at: number; weightMs: number; id: number }[];
  readonly nodes: Map<number, ProfileNode>;
  readonly parents: Map<number, number>;
}

function loadProfile(path: string): Profile {
  const profile = JSON.parse(readFileSync(path, "utf8")) as CpuProfile & {
    nodes: (ProfileNode & { children?: number[] })[];
  };
  const parents = new Map<number, number>();
  for (const node of profile.nodes) {
    for (const child of node.children ?? []) parents.set(child, node.id);
  }
  let at = profile.startTime;
  const samples = profile.samples.map((id, index) => {
    at += profile.timeDeltas[index] ?? 0;
    return { at, id, weightMs: (profile.timeDeltas[index + 1] ?? 0) / 1000 };
  });
  return { nodes: new Map(profile.nodes.map((node) => [node.id, node])), parents, samples };
}

/** The CPU profile's time in [from, to] (trace microseconds, the profile's own clock), by the
 *  function a sample was in (`byFunction`) and by the innermost function of this repository on
 *  its stack (`byOwn`), which names the component, hook or module the time was spent under. */
function attribute(
  profile: Profile,
  from: number,
  to: number
): { byFunction: Record<string, number>; byOwn: Record<string, number> } {
  const byFunction: Record<string, number> = {};
  const byOwn: Record<string, number> = {};
  for (const sample of profile.samples) {
    if (sample.at < from || sample.at > to) continue;
    const node = profile.nodes.get(sample.id);
    if (node === undefined) continue;
    const self = placeOf(node.callFrame);
    byFunction[self.fn] = (byFunction[self.fn] ?? 0) + sample.weightMs;
    let own = "(no frame of this repository)";
    for (let id: number | undefined = sample.id; id !== undefined; id = profile.parents.get(id)) {
      const frame = profile.nodes.get(id)?.callFrame;
      if (frame === undefined || frame.url === "") continue;
      const place = placeOf(frame);
      if (place.module.startsWith("packages/")) {
        own = place.fn;
        break;
      }
    }
    if (self.module.startsWith("(")) own = self.module;
    byOwn[own] = (byOwn[own] ?? 0) + sample.weightMs;
  }
  return { byFunction, byOwn };
}

// --- one press ---------------------------------------------------------------------------------

/** One part of a press, from the click to its draw: `start` from the click to the first read the
 *  press sent (to the result, where it sent none), `reads` from there to the end of the last read
 *  the result waited on, `build` from there to the frame its result was found visible in, and
 *  `paint` from there to the draw. */
interface Phase {
  readonly label: "start" | "reads" | "build" | "paint";
  readonly ms: number;
  readonly busyMs: number;
  readonly traceSelfMs: Record<string, number>;
  readonly byFunction: Record<string, number>;
  readonly byOwn: Record<string, number>;
}

/** A read a press waits on: not the thread's read mark, which it sends once it shows the thread. */
const isMarkWrite = (path: string) => /\/api\/v1\/me\/(threads|agents)\/[^/]+\/(read|state)$/.test(path);

interface PressParts {
  readonly kind: string;
  readonly name: string;
  readonly pressMs: number | null;
  /** From the click to the result's first element paint, where Element Timing reported one. */
  readonly nativeMs: number | null;
  readonly ownRead: string | null;
  readonly beforeRequestMs: number | null;
  readonly requestMs: number | null;
  readonly serverMs: number | null;
  readonly dbMs: number | null;
  readonly dbCalls: number | null;
  readonly networkMs: number | null;
  readonly transferMs: number | null;
  readonly bodyReadMs: number | null;
  readonly parseMs: number | null;
  readonly drawMs: number | null;
  readonly answeredBytes: number | null;
  readonly reads: { path: string; startMs: number; endMs: number; bytes: number; serverMs: number | null }[];
  readonly phases: Phase[];
  readonly overBound: unknown;
}

const access = accessLines();

function pressParts(kind: string, name: string): PressParts {
  const base = join(out, kind, name);
  const record = JSON.parse(readFileSync(`${base}.json`, "utf8")) as PressRecord & {
    overBound?: unknown;
  };
  const sample = name.split("-")[0];
  const click =
    record.clicks.find((entry) => entry.type === "click")?.t ??
    record.clicks.find((entry) => entry.type === "pointerdown")?.t ??
    0;
  const found = record.drawn?.found;
  const painted = record.drawn?.painted;
  const pressMs = painted === undefined ? null : painted - click;
  const until = found ?? click + 15_000;
  const agent = `inbox-open-press/${kind}/${sample}`;
  const serverLine = (path: string) =>
    access.find(
      (entry) =>
        entry.userAgent === agent &&
        entry.path === path &&
        Date.parse(entry.time) >= record.clickedAt - 1_000 &&
        Date.parse(entry.time) <= record.clickedAt + 20_000
    );
  const waited = record.resources.filter(
    (resource) =>
      resource.startTime >= click - 1 &&
      resource.responseEnd <= until &&
      !isMarkWrite(new URL(resource.name).pathname)
  );
  const pattern = OWN_READS[kind];
  const own = pattern === undefined ? undefined : waited.find((resource) => pattern.test(resource.name));
  const ownPath = own === undefined ? null : new URL(own.name).pathname;
  // The client reads a body through a Response of its own, whose URL is empty: its parse is the
  // one that starts after the read's first byte with as many characters as the read's bytes.
  const json =
    own === undefined
      ? undefined
      : record.jsonReads.find(
          (entry) =>
            (entry.url === own.name || entry.url === "") &&
            entry.start >= own.responseStart - 1 &&
            Math.abs(entry.chars - own.decodedBodySize) <= Math.max(64, own.decodedBodySize * 0.02)
        );
  const line = ownPath === null ? undefined : serverLine(ownPath);
  const requestMs = own === undefined ? null : own.responseStart - own.startTime;
  const trace = loadTrace(`${base}.trace.json`);
  const profile = loadProfile(`${base}.cpuprofile`);
  const firstRead = waited.length === 0 ? until : Math.min(...waited.map((entry) => entry.startTime));
  const lastRead = waited.length === 0 ? until : Math.max(...waited.map((entry) => entry.responseEnd));
  const bounds: [Phase["label"], number, number][] = [
    ["start", click, firstRead],
    ["reads", firstRead, lastRead],
    ["build", lastRead, until],
    ["paint", until, painted ?? until],
  ];
  const offset = trace.clickTs === undefined ? undefined : trace.clickTs - click * 1_000;
  const phases = bounds.map(([label, from, to]): Phase => {
    if (offset === undefined) {
      return { busyMs: 0, byFunction: {}, byOwn: {}, label, ms: to - from, traceSelfMs: {} };
    }
    const fromUs = from * 1_000 + offset;
    const toUs = Math.max(from, to) * 1_000 + offset;
    return {
      busyMs: busyMs(trace, fromUs, toUs),
      label,
      ms: Math.max(0, to - from),
      traceSelfMs: selfByName(trace, fromUs, toUs),
      ...attribute(profile, fromUs, toUs),
    };
  });
  return {
    answeredBytes: own?.decodedBodySize ?? null,
    beforeRequestMs: own === undefined ? pressMs : own.startTime - click,
    bodyReadMs: json === undefined ? null : json.read - json.start,
    dbCalls: line?.dbCalls ?? null,
    dbMs: line?.dbMs ?? null,
    drawMs:
      painted === undefined
        ? null
        : json !== undefined
          ? painted - json.parsed
          : own !== undefined
            ? painted - own.responseEnd
            : null,
    kind,
    name,
    nativeMs: record.native === null ? null : record.native - click,
    networkMs: requestMs === null || line === undefined ? null : requestMs - line.elapsedMs,
    overBound: record.overBound ?? null,
    ownRead: ownPath,
    parseMs: json === undefined ? null : json.parsed - json.read,
    phases,
    pressMs,
    reads: waited.map((resource) => {
      const path = new URL(resource.name).pathname;
      return {
        bytes: resource.decodedBodySize,
        endMs: resource.responseEnd - click,
        path: path + new URL(resource.name).search,
        serverMs: serverLine(path)?.elapsedMs ?? null,
        startMs: resource.startTime - click,
      };
    }),
    requestMs,
    serverMs: line?.elapsedMs ?? null,
    transferMs: own === undefined ? null : own.responseEnd - own.responseStart,
  };
}

// --- the report --------------------------------------------------------------------------------

function quantile(values: readonly number[], q: number): number | null {
  if (values.length === 0) return null;
  const sorted = [...values].sort((left, right) => left - right);
  return sorted[Math.min(sorted.length - 1, Math.ceil(q * sorted.length) - 1)] ?? null;
}
const shown = (value: number | null) => (value === null ? "—" : value.toFixed(0));
function median(values: readonly (number | null)[]): number | null {
  return quantile(
    values.filter((value): value is number => value !== null),
    0.5
  );
}
function top(totals: Record<string, number>, count: number): string {
  return Object.entries(totals)
    .sort((left, right) => right[1] - left[1])
    .slice(0, count)
    .map(([key, ms]) => `${key} ${ms.toFixed(0)} ms`)
    .join("; ");
}
function sumInto(into: Record<string, number>, from: Record<string, number>, share: number): void {
  for (const [key, value] of Object.entries(from)) into[key] = (into[key] ?? 0) + value * share;
}

const seed = JSON.parse(readFileSync(join(out, "seed.json"), "utf8")) as Record<string, unknown>;
const lines: string[] = [
  "# Inbox open press",
  "",
  `Seed: ${String(seed.comments)} filler comments; the issue's comment list ${String(seed.commentListBytes)} bytes; the project document's ${String(seed.documentCommentListBytes)} bytes.`,
  "",
  "Each row gives the median over its presses of each part, in milliseconds, and the 90th percentile and the maximum of the whole press.",
  "",
  "| Kind | Press | n | p50 | p90 | max | native p50 (n) | own read | before | request | server | db (calls) | network | transfer | body read | parse | draw | bytes |",
  "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
];
const detail: string[] = [];
const all: PressParts[] = [];
for (const kind of readdirSync(out).filter((entry) => entry in OWN_READS)) {
  const names = readdirSync(join(out, kind))
    .filter((file) => file.endsWith(".json") && !file.endsWith(".trace.json"))
    .map((file) => file.replace(/\.json$/, ""));
  for (const pressName of ["cold", "warm"]) {
    const presses = names
      .filter((name) => name.endsWith(`-${pressName}`))
      .map((name) => pressParts(kind, name));
    if (presses.length === 0) continue;
    all.push(...presses);
    const times = presses.flatMap((entry) => (entry.pressMs === null ? [] : [entry.pressMs]));
    const over = presses.length - times.length;
    const pick = (key: keyof PressParts) => median(presses.map((entry) => entry[key] as number | null));
    lines.push(
      `| ${kind} | ${pressName} | ${presses.length}${over > 0 ? ` (${over} over 15 s)` : ""} | ${shown(quantile(times, 0.5))} | ${shown(quantile(times, 0.9))} | ${shown(quantile(times, 1))} | ${shown(pick("nativeMs"))} (${presses.filter((entry) => entry.nativeMs !== null).length}) | ${presses[0]?.ownRead === null ? "none" : `\`${presses[0]?.ownRead ?? ""}\``} | ${shown(pick("beforeRequestMs"))} | ${shown(pick("requestMs"))} | ${shown(pick("serverMs"))} | ${shown(pick("dbMs"))} (${shown(pick("dbCalls"))}) | ${shown(pick("networkMs"))} | ${shown(pick("transferMs"))} | ${shown(pick("bodyReadMs"))} | ${shown(pick("parseMs"))} | ${shown(pick("drawMs"))} | ${shown(pick("answeredBytes"))} |`
    );
    detail.push(`## ${kind}, ${pressName}`, "");
    for (const label of ["start", "reads", "build", "paint"] as const) {
      const parts = presses.flatMap((entry) => entry.phases.filter((phase) => phase.label === label));
      const traceTotals: Record<string, number> = {};
      const ownTotals: Record<string, number> = {};
      const functionTotals: Record<string, number> = {};
      for (const phase of parts) {
        sumInto(traceTotals, phase.traceSelfMs, 1 / parts.length);
        sumInto(ownTotals, phase.byOwn, 1 / parts.length);
        sumInto(functionTotals, phase.byFunction, 1 / parts.length);
      }
      detail.push(
        `- **${label}**: median ${shown(median(parts.map((phase) => phase.ms)))} ms, main thread busy ${shown(median(parts.map((phase) => phase.busyMs)))} ms.`,
        `  - Trace self time, mean: ${top(traceTotals, 10) || "none"}`,
        `  - CPU time under this repository's functions, mean: ${top(ownTotals, 12) || "none"}`,
        `  - CPU self time by function, mean: ${top(functionTotals, 10) || "none"}`
      );
    }
    const reads = presses
      .slice(0, 2)
      .flatMap((entry) => entry.reads)
      .map(
        (read) =>
          `\`${read.path}\` ${read.startMs.toFixed(0)}→${read.endMs.toFixed(0)} ms, ${read.bytes} B, server ${shown(read.serverMs)} ms`
      );
    detail.push(`- Reads the result waited on (first two presses): ${reads.join("; ") || "none"}`);
    const shownAtBound = presses.flatMap((entry) =>
      entry.overBound === null ? [] : [entry.overBound]
    );
    if (shownAtBound.length > 0) {
      detail.push(
        `- Over the bound, what the pane showed: \`${JSON.stringify(shownAtBound[0]).slice(0, 1500)}\``
      );
    }
    detail.push("");
  }
}
writeFileSync(join(out, "report.json"), JSON.stringify(all, null, 1));
console.log([...lines, "", ...detail].join("\n"));
