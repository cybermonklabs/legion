#!/usr/bin/env bun
/**
 * The tables of `c-causes`: each kind's path from the press to the open's mark, per build, from
 * the stored records of `c-open`'s gate Jobs (`e2e/acceptance/inbox-open-press.sh`).
 *
 *   bun scripts/inbox-open-causes.ts <press directory>...
 *
 * Each argument is one Job's `out/press` directory: its `run.json` names the build and the run,
 * its `report.json` the figure of each press, and `<layout>/<kind>/<sequence>-<n>.json` the
 * press's own record. The output, in Markdown, has one table for each build and sequence, with
 * a row for each layout and kind, of medians over its presses that have a figure:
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
 */
import { readFileSync } from "node:fs";
import { join } from "node:path";

interface Resource {
  readonly name: string;
  readonly startTime: number;
  readonly responseEnd: number;
  readonly decodedBodySize: number;
}

interface PressRecord {
  readonly inputAt: number;
  readonly mark?: {
    readonly context?: {
      readonly render_source?: string;
      readonly request_route?: string;
      readonly request_start_ms?: number;
    };
  };
  readonly resources?: readonly Resource[];
}

interface ReportPress {
  readonly index: number;
  readonly kind: string;
  readonly layout: string;
  readonly sequence: string;
  readonly ms: number | string | null;
  readonly noFigure: unknown;
  readonly outcome: string;
}

interface Row {
  readonly ending: "figure" | "bound" | "none";
  readonly mark?: number;
  readonly source: string;
  readonly twoReads: boolean;
  readonly read?: {
    readonly before: number;
    readonly took: number;
    readonly bytes: number;
    readonly toMark: number;
  };
}

const usage = "usage: bun scripts/inbox-open-causes.ts <press directory>...";

/** The mark's request start is the client's own, taken before the browser starts the fetch, so a
 *  press's own read starts up to this much after it (a few milliseconds in the gate records) and
 *  never more than `START_TOLERANCE_MS` before it. */
const START_WINDOW_MS = 5;
const START_TOLERANCE_MS = 1;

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

function cell(value: number | undefined): string {
  return value === undefined ? "-" : String(Math.round(value));
}

/** The tables, in Markdown, of the press directories `directories`. */
export function causeTables(directories: readonly string[]): string {
  /** Rows by build, then sequence, then `layout kind`. */
  const tables = new Map<string, Map<string, Map<string, Row[]>>>();
  const runs = new Map<string, Set<string>>();
  for (const directory of directories) {
    const run = readJson<{ placement?: { side?: string; builtCommit?: string; runId?: string } }>(
      join(directory, "run.json")
    );
    const build = `${run.placement?.side ?? "unknown side"} at \`${(run.placement?.builtCommit ?? "unknown").slice(0, 12)}\``;
    if (!runs.has(build)) runs.set(build, new Set());
    runs.get(build)?.add(run.placement?.runId ?? directory);
    const report = readJson<{ presses: readonly ReportPress[] }>(join(directory, "report.json"));
    for (const press of report.presses) {
      const figure = typeof press.ms === "number" && press.noFigure === null ? press.ms : undefined;
      const ending = figure !== undefined ? "figure" : press.outcome === "bound" ? "bound" : "none";
      const file = join(
        directory,
        press.layout,
        press.kind,
        `${press.sequence}-${press.index}.json`
      );
      const record = readJson<PressRecord>(file);
      const read = figure === undefined ? undefined : ownRead(record);
      const row: Row = {
        ending,
        mark: figure,
        source: record.mark?.context?.render_source ?? "-",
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
      const bySequence = tables.get(build) ?? new Map<string, Map<string, Row[]>>();
      tables.set(build, bySequence);
      const byKind = bySequence.get(press.sequence) ?? new Map<string, Row[]>();
      bySequence.set(press.sequence, byKind);
      const key = `${press.layout} ${press.kind}`;
      byKind.set(key, [...(byKind.get(key) ?? []), row]);
    }
  }

  const lines: string[] = [];
  for (const [build, bySequence] of [...tables].sort(([left], [right]) =>
    left.localeCompare(right)
  )) {
    for (const sequence of ["first", "repeated"]) {
      const byKind = bySequence.get(sequence);
      if (byKind === undefined) continue;
      lines.push(`### ${build}, ${sequence} presses`, "");
      lines.push(
        `Runs: ${[...(runs.get(build) ?? [])]
          .sort()
          .map((id) => `\`${id}\``)
          .join(", ")}.`,
        ""
      );
      lines.push(
        "| Layout | Kind | n | At bound | No figure | Reads | Two reads | Before read | Read | Decoded bytes | Read to mark | Mark | Source |"
      );
      lines.push("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |");
      for (const [key, rows] of [...byKind].sort(([left], [right]) => left.localeCompare(right))) {
        const [layout, kind] = key.split(" ");
        const figures = rows.filter((row) => row.ending === "figure");
        const count = (ending: Row["ending"]) => rows.filter((row) => row.ending === ending).length;
        const reads = figures.flatMap((row) => (row.read === undefined ? [] : [row.read]));
        const marks = figures.flatMap((row) => (row.mark === undefined ? [] : [row.mark]));
        lines.push(
          `| ${layout} | ${kind} | ${figures.length} | ${count("bound")} | ${count("none")} | ${reads.length} | ${figures.filter((row) => row.twoReads).length} | ${cell(median(reads.map((read) => read.before)))} | ${cell(median(reads.map((read) => read.took)))} | ${cell(median(reads.map((read) => read.bytes)))} | ${cell(median(reads.map((read) => read.toMark)))} | ${cell(median(marks))} | ${mostCommon(figures.map((row) => row.source))} |`
        );
      }
      lines.push("");
    }
  }
  return lines.join("\n");
}

if (import.meta.main) {
  const directories = process.argv.slice(2);
  if (directories.length === 0) {
    console.error(usage);
    process.exit(2);
  }
  console.log(causeTables(directories));
}
