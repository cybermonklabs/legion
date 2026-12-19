#!/usr/bin/env bun
/**
 * The tables of the Inbox open's cause record, which names what makes an open slow: each kind's
 * path from the press to the open's mark, per build, from the stored records of the Inbox open
 * press's gate and profile Jobs (`e2e/acceptance/inbox-open-press.sh`).
 *
 *   bun scripts/inbox-open-causes.ts <press directory>...
 *
 * Each argument is one Job's `out/press` directory: its `run.json` names the build, the run and
 * the mode, its `report.json` the figure of each press (and, in profile mode, each press's
 * attribution, which the report writes when it is given the build), its `server.log` the access
 * log, and `<layout>/<kind>/<sequence>-<n>.json` the press's own record.
 *
 * A gate directory gives one table for each build and sequence, with a row for each layout and
 * kind, of medians over its presses that have a figure:
 *
 * - n: the presses with a figure (`report.json`'s `ms`, from the judge's end rule);
 * - at bound, no figure: the presses that ended at the open's bound, and those the judge gives no
 *   figure with its reason (a kind the build cannot complete);
 * - reads, two reads: of the presses with a figure, those whose own read was found, and those
 *   where two requests could each be it, which are counted here and left out of the medians;
 * - before read: the press to the start of the open's own read, the request on the route the
 *   mark names (`request_route`): where the mark gives its start (`request_start_ms`), the one
 *   request on that route that starts within `START_WINDOW_MS` after it, and else the one request
 *   on that route after the press; a dash where the mark names no read;
 * - read: that request's start to the end of its response;
 * - decoded bytes: its decoded body;
 * - read to mark: the end of its response to the end of the figure;
 * - mark: the figure;
 * - source: the mark's `render_source` most presses carry.
 *
 * It also gives, for each build and sequence, the layouts and kinds whose presses have frame
 * estimates (marks whose `render_source` is `frame_bound`), each counted by the support its page
 * wrote in `element_timing`: supported, missing (none written), invalid (any other value, such as
 * `unknown`, `false` or a word the page never writes) and unsupported. Each supported, missing or
 * invalid one is a missing observation, and only an unsupported one an unsupported estimate.
 *
 * A profile directory gives, for each build and sequence, a table of each layout and kind's
 * attribution parts, as the report's attribution names them (the median over the profiled
 * presses, by the report's own rank): press and native paint, the own read the report found, then
 * before request, request, server, database time and calls, database wait (the access log's
 * `db_wait_ms`), network, transfer, body read, parse, draw, and the own read's decoded and wire
 * (encoded) bytes. A layout and kind none of whose presses has an own read gets one row per read
 * its presses waited on, by route: its start and end from the press, its bytes, its server time
 * and its database wait.
 */
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";

export interface Resource {
  readonly name: string;
  readonly startTime: number;
  readonly responseEnd: number;
  readonly decodedBodySize: number;
  readonly encodedBodySize?: number;
}

interface PressRecord {
  readonly inputAt: number;
  readonly clickedAt?: number;
  readonly userAgent?: string;
  readonly mark?: {
    readonly context?: {
      readonly render_source?: string;
      readonly request_route?: string;
      readonly request_start_ms?: number;
      readonly element_timing?: unknown;
    };
  };
  readonly prePress?: readonly Resource[];
  readonly resources?: readonly Resource[];
  readonly responses?: readonly { readonly url: string; readonly timingId?: string | null }[];
}

export interface ReportPress {
  readonly index: number;
  readonly kind: string;
  readonly layout: string;
  readonly sequence: string;
  readonly ms: number | string | null;
  readonly noFigure: unknown;
  readonly outcome: string;
}

/** A cell the judge gave figures and gates (`report.json`'s `sequences`). */
export interface JudgedCell {
  readonly layout: string;
  readonly kind: string;
  readonly sequence: string;
  readonly p50?: number | string | null;
  readonly p90?: number | string | null;
  /** The 90th percentile with each open of unknown time taken as 0 and as over the bound, an
   *  infinite figure written as its word. */
  readonly p90Range?: readonly (number | string | null)[] | null;
  readonly gates?: Readonly<Record<string, string>>;
  readonly counts?: Readonly<Record<string, number>>;
}

export interface Placement {
  readonly side: string;
  readonly builtCommit: string;
  readonly runId: string;
}

/** The support a frame estimate's page wrote in `element_timing`: `missing` where it wrote none,
 *  and `invalid` where it wrote anything but `supported` or `unsupported`. */
export type EstimateSupport = "supported" | "missing" | "invalid" | "unsupported";

export interface Row {
  readonly ending: "figure" | "bound" | "none";
  readonly mark?: number;
  readonly source: string;
  /** Only on a press whose mark is a frame estimate. */
  readonly support?: EstimateSupport;
  readonly twoReads: boolean;
  readonly read?: {
    readonly before: number;
    readonly took: number;
    readonly bytes: number;
    readonly toMark: number;
  };
}

/** One line of the access log of a request; a figure the line does not give is null. */
export interface AccessLine {
  readonly time: string;
  readonly path: string;
  readonly route: string;
  readonly userAgent: string;
  readonly requestId: string | undefined;
  readonly elapsedMs: number | null;
  readonly dbWaitMs: number | null;
}

/** The attribution of one profiled press, as the report wrote it, with what the access log and
 *  the press's record add: its own read's route, wire bytes and database wait, and each read's. */
export interface ProfilePress {
  readonly layout: string;
  readonly kind: string;
  readonly sequence: string;
  readonly index: number;
  readonly pressMs: number | null;
  readonly nativeMs: number | null;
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
  readonly ownRoute: string | null;
  readonly ownWireBytes: number | null;
  readonly ownDbWaitMs: number | null;
  readonly reads: readonly {
    readonly route: string;
    readonly startMs: number;
    readonly endMs: number;
    readonly bytes: number;
    readonly wireBytes: number | null;
    readonly serverMs: number | null;
    readonly dbWaitMs: number | null;
  }[];
}

export type Run =
  | {
      readonly mode: "gate";
      readonly placement: Placement;
      readonly cells: readonly JudgedCell[];
      readonly presses: readonly { readonly press: ReportPress; readonly row: Row }[];
      readonly access: readonly AccessLine[];
    }
  | {
      readonly mode: "profile";
      readonly placement: Placement;
      readonly presses: readonly ProfilePress[];
    };

const usage = "usage: bun scripts/inbox-open-causes.ts <press directory>...";

/** The mark's request start is the client's own, taken before the browser starts the fetch, so a
 *  press's own read starts up to this much after it (a few milliseconds in the gate records) and
 *  never more than `START_TOLERANCE_MS` before it. */
const START_WINDOW_MS = 5;
const START_TOLERANCE_MS = 1;
/** The open's bound, after which the report joins no access line to a press. */
const BOUND_MS = 15_000;

function readJson<T>(path: string): T {
  return JSON.parse(readFileSync(path, "utf8")) as T;
}

/** The path pattern of a route such as `/api/v1/comments/{id}`, one segment for each name. */
function routePattern(route: string): RegExp {
  const escaped = route.replace(/[.*+?^$()|[\]\\]/g, "\\$&").replace(/\\?\{[^}]+\\?\}/g, "[^/]+");
  return new RegExp(`^${escaped}$`);
}

function pathOf(url: string): string {
  try {
    return new URL(url).pathname;
  } catch {
    return url;
  }
}

/** The open's own read in `record`: the one request on the mark's route within the window after
 *  the start the mark gives, or where it gives none the one such request after the press;
 *  `"two reads"` where more than one could be it. */
function ownRead(record: PressRecord): Resource | "two reads" | undefined {
  const context = record.mark?.context;
  const route = context?.request_route;
  if (route === undefined) return undefined;
  const pattern = routePattern(route);
  const start = context?.request_start_ms;
  const at = record.inputAt + (start ?? 0);
  const candidates = (record.resources ?? []).filter(
    (resource) =>
      resource.startTime >= record.inputAt &&
      pattern.test(pathOf(resource.name)) &&
      (start === undefined ||
        (resource.startTime >= at - START_TOLERANCE_MS &&
          resource.startTime <= at + START_WINDOW_MS))
  );
  if (candidates.length > 1) return "two reads";
  return candidates[0];
}

function median(values: readonly number[]): number | undefined {
  if (values.length === 0) return undefined;
  const sorted = [...values].sort((left, right) => left - right);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 === 1 ? sorted[middle] : (sorted[middle - 1] + sorted[middle]) / 2;
}

/** The median by rank the report's attribution prints, so a profile figure here is the report's. */
function rankMedian(values: readonly (number | null)[]): number | null {
  const sorted = values
    .filter((value): value is number => value !== null)
    .sort((left, right) => left - right);
  if (sorted.length === 0) return null;
  return sorted[Math.ceil(0.5 * sorted.length) - 1] ?? null;
}

function mostCommon(values: readonly string[]): string {
  const counts = new Map<string, number>();
  for (const value of values) counts.set(value, (counts.get(value) ?? 0) + 1);
  let best = "-";
  let most = 0;
  for (const [value, count] of counts) {
    if (count > most) {
      best = value;
      most = count;
    }
  }
  return best;
}

export function cell(value: number | undefined): string {
  return value === undefined ? "-" : String(Math.round(value));
}

/** A profile figure as the report prints it, in whole milliseconds or bytes. */
export function shown(value: number | null): string {
  if (value === null) return "-";
  const text = value.toFixed(0);
  return text === "-0" ? "0" : text;
}

function field(line: string, name: string): string | undefined {
  const match = new RegExp(`(?:^| )${name}=("(?:[^"\\\\]|\\\\.)*"|\\S+)`).exec(line);
  if (match?.[1] === undefined) return undefined;
  return match[1].startsWith('"') ? (JSON.parse(match[1]) as string) : match[1];
}

function figure(line: string, name: string): number | null {
  const value = Number(field(line, name));
  return Number.isFinite(value) ? value : null;
}

/** The access lines of the presses' requests in `directory`'s server log. */
export function accessLines(directory: string): AccessLine[] {
  const path = join(directory, "server.log");
  if (!existsSync(path)) return [];
  return readFileSync(path, "utf8")
    .split("\n")
    .filter(
      (line) => line.includes('msg="dispatch: request"') && line.includes("inbox-open-press/")
    )
    .map((line) => ({
      dbWaitMs: figure(line, "db_wait_ms"),
      elapsedMs: figure(line, "elapsed_ms"),
      path: field(line, "path") ?? "",
      requestId: field(line, "request_id"),
      route: field(line, "route") ?? "",
      time: field(line, "time") ?? "",
      userAgent: field(line, "user_agent") ?? "",
    }));
}

/** The access line of each request the press made from its input, by the report's own rule: by the
 *  timing ID of its response, else by the press's user agent, the path and the press's time.
 *  Responses pair with the press's resources, those before the input first, by URL in order. */
function pressLines(
  record: PressRecord,
  access: readonly AccessLine[],
  used: Set<AccessLine>
): Map<Resource, AccessLine> {
  const responses = [...(record.responses ?? [])];
  const timingIds = new Map<Resource, string | null>();
  for (const resource of [...(record.prePress ?? []), ...(record.resources ?? [])]) {
    const at = responses.findIndex((response) => response.url === resource.name);
    if (at === -1) continue;
    timingIds.set(resource, responses[at]?.timingId ?? null);
    responses.splice(at, 1);
  }
  const clickedAt = record.clickedAt ?? 0;
  const lines = new Map<Resource, AccessLine>();
  for (const resource of record.resources ?? []) {
    const timingId = timingIds.get(resource);
    const path = pathOf(resource.name);
    const line =
      (timingId ? access.find((entry) => entry.requestId === timingId) : undefined) ??
      access.find(
        (entry) =>
          !used.has(entry) &&
          entry.userAgent === record.userAgent &&
          entry.path === path &&
          Date.parse(entry.time) >= clickedAt - 1_000 &&
          Date.parse(entry.time) <= clickedAt + BOUND_MS + 5_000
      );
    if (line === undefined) continue;
    used.add(line);
    lines.set(resource, line);
  }
  return lines;
}

interface StoredAttribution {
  readonly layout: string;
  readonly kind: string;
  readonly sequence: string;
  readonly index: number;
  readonly pressMs: number | null;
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
  readonly reads?: readonly { path: string; startMs: number; endMs: number; bytes: number }[];
}

function pressFile(
  directory: string,
  press: { layout: string; kind: string; sequence: string; index: number }
) {
  return join(directory, press.layout, press.kind, `${press.sequence}-${press.index}.json`);
}

function profilePresses(directory: string): ProfilePress[] {
  const report = readJson<{ attribution?: readonly StoredAttribution[] }>(
    join(directory, "report.json")
  );
  if (report.attribution === undefined || report.attribution.length === 0) {
    throw new Error(
      `${directory} holds a profile run whose report.json has no attribution: use the report.json of the Job's artifacts, or judge the run again with its build`
    );
  }
  const access = accessLines(directory);
  const used = new Set<AccessLine>();
  return report.attribution.map((part) => {
    const record = readJson<PressRecord>(pressFile(directory, part));
    const lines = pressLines(record, access, used);
    const resources = record.resources ?? [];
    const own =
      part.ownRead === null
        ? undefined
        : resources.find(
            (resource) =>
              resource.startTime >= record.inputAt - 1 && pathOf(resource.name) === part.ownRead
          );
    const ownLine = own === undefined ? undefined : lines.get(own);
    return {
      answeredBytes: part.answeredBytes,
      beforeRequestMs: part.beforeRequestMs,
      bodyReadMs: part.bodyReadMs,
      dbCalls: part.dbCalls,
      dbMs: part.dbMs,
      drawMs: part.drawMs,
      index: part.index,
      kind: part.kind,
      layout: part.layout,
      nativeMs: part.nativeMs,
      networkMs: part.networkMs,
      ownDbWaitMs: ownLine?.dbWaitMs ?? null,
      ownRoute: part.ownRead === null ? null : (ownLine?.route ?? part.ownRead),
      ownWireBytes: own?.encodedBodySize ?? null,
      parseMs: part.parseMs,
      pressMs: part.pressMs,
      reads: (part.reads ?? []).map((read) => {
        const resource = resources.find((entry) => {
          const url = new URL(entry.name);
          return (
            url.pathname + url.search === read.path &&
            Math.abs(entry.startTime - record.inputAt - read.startMs) < 0.01
          );
        });
        const line = resource === undefined ? undefined : lines.get(resource);
        return {
          bytes: read.bytes,
          dbWaitMs: line?.dbWaitMs ?? null,
          endMs: read.endMs,
          route: line?.route ?? read.path.split("?")[0],
          serverMs: line?.elapsedMs ?? null,
          startMs: read.startMs,
          wireBytes: resource?.encodedBodySize ?? null,
        };
      }),
      requestMs: part.requestMs,
      sequence: part.sequence,
      serverMs: part.serverMs,
      transferMs: part.transferMs,
    };
  });
}

function gatePresses(directory: string, presses: readonly ReportPress[]) {
  return presses.map((press) => {
    const figure = typeof press.ms === "number" && press.noFigure === null ? press.ms : undefined;
    const ending = figure !== undefined ? "figure" : press.outcome === "bound" ? "bound" : "none";
    const record = readJson<PressRecord>(pressFile(directory, press));
    const read = figure === undefined ? undefined : ownRead(record);
    const context = record.mark?.context;
    const written = context?.element_timing;
    const row: Row = {
      ending,
      mark: figure,
      source: context?.render_source ?? "-",
      ...(context?.render_source === "frame_bound"
        ? {
            support:
              written === undefined
                ? "missing"
                : written === "supported" || written === "unsupported"
                  ? written
                  : "invalid",
          }
        : {}),
      twoReads: read === "two reads",
      read:
        read === undefined || read === "two reads" || figure === undefined
          ? undefined
          : {
              before: read.startTime - record.inputAt,
              bytes: read.decodedBodySize,
              took: read.responseEnd - read.startTime,
              toMark: record.inputAt + figure - read.responseEnd,
            },
    };
    return { press, row };
  });
}

/** One Job's stored `out/press` directory, a gate run's or a profile run's. */
export function readRun(directory: string): Run {
  const run = readJson<{ mode?: string; placement?: Partial<Placement> }>(
    join(directory, "run.json")
  );
  const placement: Placement = {
    builtCommit: run.placement?.builtCommit ?? "unknown",
    runId: run.placement?.runId ?? directory,
    side: run.placement?.side ?? "unknown side",
  };
  if (run.mode === "profile") {
    return { mode: "profile", placement, presses: profilePresses(directory) };
  }
  const report = readJson<{ presses: readonly ReportPress[]; sequences?: readonly JudgedCell[] }>(
    join(directory, "report.json")
  );
  return {
    access: accessLines(directory),
    cells: report.sequences ?? [],
    mode: "gate",
    placement,
    presses: gatePresses(directory, report.presses),
  };
}

export function buildOf(placement: Placement): string {
  return `${placement.side} at \`${placement.builtCommit.slice(0, 12)}\``;
}

export interface GateStats {
  readonly n: number;
  readonly atBound: number;
  readonly noFigure: number;
  readonly reads: number;
  readonly twoReads: number;
  readonly beforeRead: number | undefined;
  readonly read: number | undefined;
  readonly decodedBytes: number | undefined;
  readonly readToMark: number | undefined;
  readonly mark: number | undefined;
  readonly source: string;
}

/** The figures of one layout and kind of a gate table, over `rows`. */
export function gateStats(rows: readonly Row[]): GateStats {
  const figures = rows.filter((row) => row.ending === "figure");
  const count = (ending: Row["ending"]) => rows.filter((row) => row.ending === ending).length;
  const reads = figures.flatMap((row) => (row.read === undefined ? [] : [row.read]));
  return {
    atBound: count("bound"),
    beforeRead: median(reads.map((read) => read.before)),
    decodedBytes: median(reads.map((read) => read.bytes)),
    mark: median(figures.flatMap((row) => (row.mark === undefined ? [] : [row.mark]))),
    n: figures.length,
    noFigure: count("none"),
    read: median(reads.map((read) => read.took)),
    readToMark: median(reads.map((read) => read.toMark)),
    reads: reads.length,
    source: mostCommon(figures.map((row) => row.source)),
    twoReads: figures.filter((row) => row.twoReads).length,
  };
}

export interface ProfileStats {
  readonly n: number;
  readonly press: number | null;
  readonly native: number | null;
  readonly natives: number;
  readonly ownRead: string;
  readonly before: number | null;
  readonly request: number | null;
  readonly server: number | null;
  readonly db: number | null;
  readonly dbCalls: number | null;
  readonly dbWait: number | null;
  readonly network: number | null;
  readonly transfer: number | null;
  readonly bodyRead: number | null;
  readonly parse: number | null;
  readonly draw: number | null;
  readonly decodedBytes: number | null;
  readonly wireBytes: number | null;
}

/** The attribution parts of one layout, kind and sequence of a profile table, over `presses`. */
export function profileStats(presses: readonly ProfilePress[]): ProfileStats {
  const pick = (key: keyof ProfilePress) =>
    rankMedian(presses.map((press) => press[key] as number | null));
  const routes = presses.flatMap((press) => (press.ownRoute === null ? [] : [press.ownRoute]));
  return {
    before: pick("beforeRequestMs"),
    bodyRead: pick("bodyReadMs"),
    db: pick("dbMs"),
    dbCalls: pick("dbCalls"),
    dbWait: pick("ownDbWaitMs"),
    decodedBytes: pick("answeredBytes"),
    draw: pick("drawMs"),
    n: presses.length,
    native: pick("nativeMs"),
    natives: presses.filter((press) => press.nativeMs !== null).length,
    network: pick("networkMs"),
    ownRead: routes.length === 0 ? "none" : mostCommon(routes),
    parse: pick("parseMs"),
    press: pick("pressMs"),
    request: pick("requestMs"),
    server: pick("serverMs"),
    transfer: pick("transferMs"),
    wireBytes: pick("ownWireBytes"),
  };
}

export interface ReadStats {
  readonly route: string;
  readonly n: number;
  readonly start: number | null;
  readonly end: number | null;
  readonly bytes: number | null;
  readonly wireBytes: number | null;
  readonly server: number | null;
  readonly dbWait: number | null;
}

/** One row per route of the reads `presses` waited on. */
export function readStats(presses: readonly ProfilePress[]): ReadStats[] {
  const byRoute = new Map<string, ProfilePress["reads"][number][]>();
  for (const read of presses.flatMap((press) => press.reads)) {
    byRoute.set(read.route, [...(byRoute.get(read.route) ?? []), read]);
  }
  return [...byRoute]
    .sort(([left], [right]) => left.localeCompare(right))
    .map(([route, reads]) => ({
      bytes: rankMedian(reads.map((read) => read.bytes)),
      dbWait: rankMedian(reads.map((read) => read.dbWaitMs)),
      end: rankMedian(reads.map((read) => read.endMs)),
      n: reads.length,
      route,
      server: rankMedian(reads.map((read) => read.serverMs)),
      start: rankMedian(reads.map((read) => read.startMs)),
      wireBytes: rankMedian(reads.map((read) => read.wireBytes)),
    }));
}

/** `items` grouped by build, then sequence, then `layout kind`. */
function grouped<T>(
  entries: readonly { build: string; sequence: string; layout: string; kind: string; item: T }[]
): Map<string, Map<string, Map<string, T[]>>> {
  const tables = new Map<string, Map<string, Map<string, T[]>>>();
  for (const { build, sequence, layout, kind, item } of entries) {
    const bySequence = tables.get(build) ?? new Map<string, Map<string, T[]>>();
    tables.set(build, bySequence);
    const byKind = bySequence.get(sequence) ?? new Map<string, T[]>();
    bySequence.set(sequence, byKind);
    const key = `${layout} ${kind}`;
    byKind.set(key, [...(byKind.get(key) ?? []), item]);
  }
  return tables;
}

function tableLines<T>(
  tables: Map<string, Map<string, Map<string, T[]>>>,
  runs: ReadonlyMap<string, ReadonlySet<string>>,
  title: (sequence: string) => string,
  header: readonly string[],
  rows: (layout: string, kind: string, items: readonly T[]) => string[][]
): string[] {
  const lines: string[] = [];
  for (const [build, bySequence] of [...tables].sort(([left], [right]) =>
    left.localeCompare(right)
  )) {
    for (const sequence of ["first", "repeated"]) {
      const byKind = bySequence.get(sequence);
      if (byKind === undefined) continue;
      const body = [...byKind]
        .sort(([left], [right]) => left.localeCompare(right))
        .flatMap(([key, items]) => {
          const [layout, kind] = key.split(" ");
          return rows(layout, kind, items);
        });
      if (body.length === 0) continue;
      const ids = [...(runs.get(build) ?? [])].sort().map((id) => `\`${id}\``);
      lines.push(`### ${build}, ${title(sequence)}`, "", `Runs: ${ids.join(", ")}.`, "");
      lines.push(`| ${header.join(" | ")} |`, `| ${header.map(() => "---").join(" | ")} |`);
      for (const cells of body) lines.push(`| ${cells.join(" | ")} |`);
      lines.push("");
    }
  }
  return lines;
}

/** The tables, in Markdown, of the press directories `directories`. */
export function causeTables(directories: readonly string[]): string {
  return runTables(directories.map(readRun));
}

/** The tables, in Markdown, of the stored runs `runs`. */
export function runTables(runs: readonly Run[]): string {
  const runIds = (mode: Run["mode"]) => {
    const ids = new Map<string, Set<string>>();
    for (const run of runs.filter((entry) => entry.mode === mode)) {
      const build = buildOf(run.placement);
      ids.set(build, (ids.get(build) ?? new Set()).add(run.placement.runId));
    }
    return ids;
  };
  const gates = grouped(
    runs.flatMap((run) =>
      run.mode === "gate"
        ? run.presses.map(({ press, row }) => ({
            ...press,
            build: buildOf(run.placement),
            item: row,
          }))
        : []
    )
  );
  const profiles = grouped(
    runs.flatMap((run) =>
      run.mode === "profile"
        ? run.presses.map((press) => ({ ...press, build: buildOf(run.placement), item: press }))
        : []
    )
  );
  return [
    ...tableLines(
      gates,
      runIds("gate"),
      (sequence) => `${sequence} presses`,
      [
        "Layout",
        "Kind",
        "n",
        "At bound",
        "No figure",
        "Reads",
        "Two reads",
        "Before read",
        "Read",
        "Decoded bytes",
        "Read to mark",
        "Mark",
        "Source",
      ],
      (layout, kind, rows) => {
        const stats = gateStats(rows);
        return [
          [
            layout,
            kind,
            String(stats.n),
            String(stats.atBound),
            String(stats.noFigure),
            String(stats.reads),
            String(stats.twoReads),
            cell(stats.beforeRead),
            cell(stats.read),
            cell(stats.decodedBytes),
            cell(stats.readToMark),
            cell(stats.mark),
            stats.source,
          ],
        ];
      }
    ),
    ...tableLines(
      gates,
      runIds("gate"),
      (sequence) => `frame estimates by support, ${sequence} presses`,
      [
        "Layout",
        "Kind",
        "Estimates",
        "Supported",
        "Missing",
        "Invalid",
        "Unsupported",
        "Missing observations",
        "Unsupported estimates",
      ],
      (layout, kind, rows) => {
        const estimates = rows.flatMap((row) => (row.support === undefined ? [] : [row.support]));
        if (estimates.length === 0) return [];
        const count = (support: EstimateSupport) =>
          estimates.filter((each) => each === support).length;
        return [
          [
            layout,
            kind,
            String(estimates.length),
            String(count("supported")),
            String(count("missing")),
            String(count("invalid")),
            String(count("unsupported")),
            String(estimates.length - count("unsupported")),
            String(count("unsupported")),
          ],
        ];
      }
    ),
    ...tableLines(
      profiles,
      runIds("profile"),
      (sequence) => `profile parts, ${sequence} presses`,
      [
        "Layout",
        "Kind",
        "n",
        "Press",
        "Native (n)",
        "Own read",
        "Before",
        "Request",
        "Server",
        "DB",
        "DB calls",
        "DB wait",
        "Network",
        "Transfer",
        "Body read",
        "Parse",
        "Draw",
        "Decoded bytes",
        "Wire bytes",
      ],
      (layout, kind, presses) => {
        const stats = profileStats(presses);
        return [
          [
            layout,
            kind,
            String(stats.n),
            shown(stats.press),
            `${shown(stats.native)} (${stats.natives})`,
            stats.ownRead === "none" ? "none" : `\`${stats.ownRead}\``,
            shown(stats.before),
            shown(stats.request),
            shown(stats.server),
            shown(stats.db),
            shown(stats.dbCalls),
            shown(stats.dbWait),
            shown(stats.network),
            shown(stats.transfer),
            shown(stats.bodyRead),
            shown(stats.parse),
            shown(stats.draw),
            shown(stats.decodedBytes),
            shown(stats.wireBytes),
          ],
        ];
      }
    ),
    ...tableLines(
      profiles,
      runIds("profile"),
      (sequence) => `profile reads of the kinds with no own read, ${sequence} presses`,
      [
        "Layout",
        "Kind",
        "Read",
        "n",
        "Start",
        "End",
        "Decoded bytes",
        "Wire bytes",
        "Server",
        "DB wait",
      ],
      (layout, kind, presses) =>
        presses.some((press) => press.ownRoute !== null)
          ? []
          : readStats(presses).map((read) => [
              layout,
              kind,
              `\`${read.route}\``,
              String(read.n),
              shown(read.start),
              shown(read.end),
              shown(read.bytes),
              shown(read.wireBytes),
              shown(read.server),
              shown(read.dbWait),
            ])
    ),
  ].join("\n");
}

if (import.meta.main) {
  const directories = process.argv.slice(2);
  if (directories.length === 0) {
    console.error(usage);
    process.exit(2);
  }
  console.log(causeTables(directories));
}
