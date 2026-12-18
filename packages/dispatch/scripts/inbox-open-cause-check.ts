#!/usr/bin/env bun
import { readFileSync } from "node:fs";
/**
 * The check of `c-causes`' cause record against the stored runs of record:
 *
 *   bun scripts/inbox-open-cause-check.ts <record.md> <press directory>...
 *
 * The directories are the gate and profile Jobs' `out/press` directories, as
 * `scripts/inbox-open-causes.ts` reads them. It prints each offence and exits 1, or exits 0 when
 * there is none; a directory it cannot read exits 2.
 *
 * A figure of a run of record carries its source as a code span, which the check computes again:
 *
 * - `` `gate <side> <kind> <sequence> <measure> = <desktop> / <intermediate> / <phone>` ``, or with
 *   one layout before the kind and one value: a gate table's column (`n`, `at-bound`,
 *   `no-figure`, `reads`, `two-reads`, `before-read`, `read`, `decoded-bytes`, `read-to-mark`,
 *   `mark`, `source`) over the side's gate runs, or the judge's `p50` or `p90`;
 * - `` `gate <side> all <aggregate> = <value>` ``: over every gate run of the side, `cells`,
 *   `presses`, `pass <gate>` (cells whose gate passes), `count <count>` (the judge's count summed),
 *   `source <render source>` (presses whose mark carries it), and from the access log of the
 *   presses' requests `requests`, `requests-over-100ms`, `slowest-request` and `route <route>`;
 * - `` `profile <run id> <layout> <kind> <sequence> <measure> = <value>` ``: a column of the
 *   profile parts table of that run (`n`, `press`, `native`, `before`, `request`, `server`, `db`,
 *   `db-calls`, `db-wait`, `network`, `transfer`, `body-read`, `parse`, `draw`, `decoded-bytes`,
 *   `wire-bytes`), or `parts = before <v>, request <v>, …` naming several.
 *
 * Its rules, each named in the offence:
 *
 * - `tables`: each table the script makes from the directories stands in the record unchanged;
 * - `figure`: each tagged figure is the one computed again;
 * - `part-sum`: each profiled press's named parts sum to its time within `PART_SUM_TOLERANCE_MS`:
 *   before request, request, the transfer and the body read with the time they share counted
 *   once, parse and draw;
 * - `trace`: each cause row names a profile run of record;
 * - `parts`: each cause row states every named part of a base and of a candidate profile cell;
 * - `handler-only`: no cause row rests on handler or database time alone;
 * - `disposition`: each cause row's repair cell opens with exactly one disposition: `Repaired:`
 *   with a commit and, in its candidate evidence, a head run or row; `LINUX-2465:` with a commit
 *   or a proof link; or `R2:` naming an R2 record of the record;
 * - `bound-link`: each candidate press that ended at its bound in the gates of record has a row of
 *   the candidate bound runs naming its run, its press and a cause row;
 * - `over-target`: each candidate cell over `TARGET_MS` at the 90th percentile in the gates of
 *   record has a row of the over-target steps, and each such row names a cause row or an R2
 *   record, never a diagnostic note (ruling Q8: a note is a cause no over-target step names);
 * - `historical`: the historical bound marks number LINUX-2409's all-people count, each with its
 *   evidence or why it has none, and each unknown with its reason, its telemetry work, and no ms
 *   or CPU figure without a joined request-log line;
 * - `r2`: each R2 record names its owner, why the cause cannot be changed here and its stance
 *   against R1's exclusions, and no owner is a browser, whose measurement limitation R1 says
 *   cannot qualify as an unchangeable cause.
 */
import {
  type AccessLine,
  buildOf,
  cell,
  type GateStats,
  gateStats,
  type JudgedCell,
  type ProfilePress,
  type ProfileStats,
  profileStats,
  type Row,
  type Run,
  readRun,
  runTables,
  shown,
} from "./inbox-open-causes";

const usage = "usage: bun scripts/inbox-open-cause-check.ts <record.md> <press directory>...";

const LAYOUTS = ["desktop", "intermediate", "phone"] as const;
const TARGET_MS = 200;
/** Posted before the runs of record: under the 200 ms target, so a part of 200 ms or more missing
 *  from a press's attribution cannot hide in the tolerance, and above the 119 ms by which the
 *  body read's start after the response (or its overlap with the transfer) moved a press's sum
 *  in the profile runs at `d2cef9db`. */
const PART_SUM_TOLERANCE_MS = 150;
/** LINUX-2409's production record of 2026-12-11 and 12: the Inbox open row's all-people runs over
 *  the 15 s bound, and the configured login's, which are among them. */
const HISTORICAL_ALL_PEOPLE = 10;
const HISTORICAL_CONFIGURED_LOGIN = 5;
const NAMED_PARTS = ["before", "request", "transfer", "body-read", "parse", "draw"] as const;
const HANDLER_MEASURES: Record<string, true> = {
  db: true,
  "db-calls": true,
  "db-wait": true,
  server: true,
};
const CLASSES: Record<string, true> = {
  "late content": true,
  "missing paint observation": true,
  unknown: true,
};
const BROWSER = /\b(chromium|chrome|browser|firefox|safari|webkit)\b/i;
const RUN_ID = /\d{8}T\d{6}Z-[0-9a-f]{12}-[0-9a-f]{4}/;
const COMMIT = /`[0-9a-f]{7,40}`/;
const REQUEST_ID = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/;

export interface Offence {
  readonly rule: string;
  readonly where: string;
  readonly detail: string;
}

type GateRun = Extract<Run, { mode: "gate" }>;
type ProfileRun = Extract<Run, { mode: "profile" }>;

const GATE_TABLE: Record<string, (stats: GateStats) => string> = {
  "at-bound": (stats) => String(stats.atBound),
  "before-read": (stats) => cell(stats.beforeRead),
  "decoded-bytes": (stats) => cell(stats.decodedBytes),
  mark: (stats) => cell(stats.mark),
  n: (stats) => String(stats.n),
  "no-figure": (stats) => String(stats.noFigure),
  read: (stats) => cell(stats.read),
  "read-to-mark": (stats) => cell(stats.readToMark),
  reads: (stats) => String(stats.reads),
  source: (stats) => stats.source,
  "two-reads": (stats) => String(stats.twoReads),
};

const PROFILE_TABLE: Record<string, (stats: ProfileStats) => string> = {
  before: (stats) => shown(stats.before),
  "body-read": (stats) => shown(stats.bodyRead),
  db: (stats) => shown(stats.db),
  "db-calls": (stats) => shown(stats.dbCalls),
  "db-wait": (stats) => shown(stats.dbWait),
  "decoded-bytes": (stats) => shown(stats.decodedBytes),
  draw: (stats) => shown(stats.draw),
  n: (stats) => String(stats.n),
  native: (stats) => shown(stats.native),
  network: (stats) => shown(stats.network),
  parse: (stats) => shown(stats.parse),
  press: (stats) => shown(stats.press),
  request: (stats) => shown(stats.request),
  server: (stats) => shown(stats.server),
  transfer: (stats) => shown(stats.transfer),
  "wire-bytes": (stats) => shown(stats.wireBytes),
};

/** A figure as the judge prints it: tenths of a millisecond, or its word for no time. */
function judged(value: number | string | null | undefined): string {
  if (typeof value === "number") return value.toFixed(1);
  return value ?? "-";
}

const written = (value: string) => value.trim().replaceAll(",", "");

interface Tag {
  readonly text: string;
  readonly source: "gate" | "profile";
  /** The side of a gate tag, the run id of a profile tag. */
  readonly of: string;
  readonly words: readonly string[];
  readonly values: string;
}

function tagsIn(text: string): Tag[] {
  return [...text.matchAll(/`((gate|profile) (\S+) ([^`=]+?) = ([^`]+))`/g)].map((match) => ({
    of: match[3] ?? "",
    source: match[2] as Tag["source"],
    text: match[1] ?? "",
    values: match[5] ?? "",
    words: (match[4] ?? "").trim().split(/\s+/),
  }));
}

/** The figures the tagged values must equal, by the stored runs. */
class Records {
  readonly gates: readonly GateRun[];
  readonly profiles: readonly ProfileRun[];

  constructor(runs: readonly Run[]) {
    this.gates = runs.filter((run): run is GateRun => run.mode === "gate");
    this.profiles = runs.filter((run): run is ProfileRun => run.mode === "profile");
  }

  sideOfProfile(runId: string): string | undefined {
    return this.profiles.find((run) => run.placement.runId === runId)?.placement.side;
  }

  /** Each tagged value's figure computed again, or why it cannot be. */
  figures(tag: Tag): { expected: string[]; actual: string[] } | string {
    const actual = tag.values.split(" / ").map(written);
    if (tag.source === "profile") return this.profileFigures(tag, actual);
    const side = this.gates.filter((run) => run.placement.side === tag.of);
    if (side.length === 0) return `no gate run of the ${tag.of} side`;
    if (tag.words[0] === "all") return this.aggregate(side, tag.words.slice(1), actual);
    const layouts = LAYOUTS.includes(tag.words[0] as (typeof LAYOUTS)[number])
      ? [tag.words[0] ?? ""]
      : [...LAYOUTS];
    const [kind, sequence, measure] = tag.words.slice(layouts.length === 1 ? 1 : 0);
    if (actual.length !== layouts.length) {
      return `gives ${actual.length} values for ${layouts.length} layouts`;
    }
    const expected: string[] = [];
    for (const layout of layouts) {
      const rows: Row[] = side.flatMap((run) =>
        run.presses
          .filter(
            ({ press }) =>
              press.layout === layout && press.kind === kind && press.sequence === sequence
          )
          .map(({ row }) => row)
      );
      const judgedCells: JudgedCell[] = side.flatMap((run) =>
        run.cells.filter(
          (entry) => entry.layout === layout && entry.kind === kind && entry.sequence === sequence
        )
      );
      if (rows.length === 0) return `no ${layout} ${kind} ${sequence} press in the gate runs`;
      if (measure === "p50" || measure === "p90") {
        if (judgedCells.length !== 1) return `${judgedCells.length} judged ${layout} cells`;
        expected.push(judged(judgedCells[0]?.[measure]));
      } else {
        const column = GATE_TABLE[measure ?? ""];
        if (column === undefined) return `no gate measure \`${measure}\``;
        expected.push(column(gateStats(rows)));
      }
    }
    return { actual, expected };
  }

  private aggregate(
    side: readonly GateRun[],
    words: readonly string[],
    actual: string[]
  ): { expected: string[]; actual: string[] } | string {
    const cells = side.flatMap((run) => run.cells);
    const presses = side.flatMap((run) => run.presses);
    const requests: AccessLine[] = side.flatMap((run) =>
      run.access.filter((line) => line.path.startsWith("/api/"))
    );
    const [what, name] = words;
    const value = (() => {
      switch (what) {
        case "cells":
          return cells.length;
        case "presses":
          return presses.length;
        case "pass":
          return cells.filter((entry) => entry.gates?.[name ?? ""] === "pass").length;
        case "count":
          return cells.reduce((total, entry) => total + (entry.counts?.[name ?? ""] ?? 0), 0);
        case "source":
          return presses.filter(({ row }) => row.source === name).length;
        case "requests":
          return requests.length;
        case "requests-over-100ms":
          return requests.filter((line) => line.elapsedMs >= 100).length;
        case "slowest-request":
          return Math.max(0, ...requests.map((line) => line.elapsedMs));
        case "route":
          return requests.filter((line) => line.route === name).length;
        default:
          return undefined;
      }
    })();
    if (value === undefined) return `no aggregate \`${words.join(" ")}\``;
    return { actual, expected: [String(value)] };
  }

  private profileFigures(
    tag: Tag,
    actual: string[]
  ): { expected: string[]; actual: string[] } | string {
    const run = this.profiles.find((entry) => entry.placement.runId === tag.of);
    if (run === undefined) return `no profile run \`${tag.of}\` among the directories`;
    const [layout, kind, sequence, measure] = tag.words;
    const presses: ProfilePress[] = run.presses.filter(
      (press) => press.layout === layout && press.kind === kind && press.sequence === sequence
    );
    if (presses.length === 0) return `no ${layout} ${kind} ${sequence} press in ${tag.of}`;
    const stats = profileStats(presses);
    if (measure === "parts") {
      const named = tag.values.split(",").map((pair) => pair.trim().split(/\s+/));
      const expected: string[] = [];
      for (const [name] of named) {
        const column = PROFILE_TABLE[name ?? ""];
        if (column === undefined) return `no profile part \`${name}\``;
        expected.push(column(stats));
      }
      return { actual: named.map(([, value]) => written(value ?? "")), expected };
    }
    const column = PROFILE_TABLE[measure ?? ""];
    if (column === undefined) return `no profile measure \`${measure}\``;
    return { actual, expected: [column(stats)] };
  }
}

/** The lines under each `## ` heading. */
function sections(record: string): Map<string, string[]> {
  const result = new Map<string, string[]>();
  let current = "";
  for (const line of record.split("\n")) {
    if (line.startsWith("## ")) {
      current = line.slice(3).trim();
      result.set(current, []);
    } else {
      result.get(current)?.push(line);
    }
  }
  return result;
}

/** The body rows of the table in `lines` whose header row starts with `header`. */
function tableRows(lines: readonly string[], header: string): string[][] {
  const start = lines.findIndex((line) => line.startsWith(header));
  if (start === -1) return [];
  const rows: string[][] = [];
  for (const line of lines.slice(start + 2)) {
    if (!line.startsWith("|")) break;
    rows.push(
      line
        .trim()
        .replace(/^\|/, "")
        .replace(/\|$/, "")
        .split("|")
        .map((part) => part.trim())
    );
  }
  return rows;
}

/** The `### <prefix><title>` blocks of `lines`, each with its lines. */
function blocks(lines: readonly string[], prefix: string): Map<string, string[]> {
  const result = new Map<string, string[]>();
  let current: string | undefined;
  for (const line of lines) {
    if (line.startsWith("### ")) {
      current = line.startsWith(`### ${prefix}`) ? line.slice(4 + prefix.length).trim() : undefined;
      if (current !== undefined) result.set(current, []);
    } else if (current !== undefined) {
      result.get(current)?.push(line);
    }
  }
  return result;
}

const empty = (text: string | undefined) => text === undefined || /^(-|—)?$/.test(text.trim());

function checkTables(record: string, runs: readonly Run[], offences: Offence[]): void {
  const lines = new Set(record.split("\n").map((line) => line.trimEnd()));
  let heading = "";
  for (const line of runTables(runs).split("\n")) {
    if (line.startsWith("### ")) heading = line.slice(4);
    if (line.trim() === "" || lines.has(line.trimEnd())) continue;
    offences.push({
      detail: `the script's line \`${line}\` is not in the record`,
      rule: "tables",
      where: heading,
    });
    return;
  }
}

function checkFigures(record: string, records: Records, offences: Offence[]): void {
  for (const tag of tagsIn(record)) {
    const figures = records.figures(tag);
    if (typeof figures === "string") {
      offences.push({ detail: figures, rule: "figure", where: `\`${tag.text}\`` });
    } else if (figures.expected.join(" / ") !== figures.actual.join(" / ")) {
      offences.push({
        detail: `the runs give ${figures.expected.join(" / ")}`,
        rule: "figure",
        where: `\`${tag.text}\``,
      });
    }
  }
}

/** The own read's transfer and body read together, each instant once: the report's body read
 *  starts at the response's first byte when the main thread is free, so it can hold the transfer.
 *  Their places follow from the report's parts: the transfer starts after before-request and
 *  request, and the body read ends where parse and draw before the press's end begin. */
function readSpanMs(press: ProfilePress, pressMs: number): number {
  const transfer = press.transferMs ?? 0;
  if (press.bodyReadMs === null) return transfer;
  const transferStart = (press.beforeRequestMs ?? 0) + (press.requestMs ?? 0);
  const bodyEnd = pressMs - (press.drawMs ?? 0) - (press.parseMs ?? 0);
  const overlap = Math.max(
    0,
    Math.min(transferStart + transfer, bodyEnd) -
      Math.max(transferStart, bodyEnd - press.bodyReadMs)
  );
  return transfer + press.bodyReadMs - overlap;
}

function checkPartSums(records: Records, offences: Offence[]): void {
  for (const run of records.profiles) {
    for (const press of run.presses) {
      if (press.pressMs === null) continue;
      const sum =
        (press.beforeRequestMs ?? 0) +
        (press.requestMs ?? 0) +
        readSpanMs(press, press.pressMs) +
        (press.parseMs ?? 0) +
        (press.drawMs ?? 0);
      if (Math.abs(press.pressMs - sum) <= PART_SUM_TOLERANCE_MS) continue;
      offences.push({
        detail: `its named parts sum to ${sum.toFixed(1)} ms against the press's ${press.pressMs.toFixed(1)} ms`,
        rule: "part-sum",
        where: `${run.placement.runId} ${press.layout}/${press.kind}/${press.sequence}-${press.index}`,
      });
    }
  }
}

interface CauseRow {
  readonly id: string;
  readonly text: string;
  readonly repair: string;
  readonly candidate: string;
}

function checkCauseRows(
  rows: readonly CauseRow[],
  r2Titles: readonly string[],
  records: Records,
  offences: Offence[]
): void {
  for (const row of rows) {
    const where = `row ${row.id}`;
    const tags = tagsIn(row.text);
    const profileTags = tags.filter((tag) => tag.source === "profile");
    if (profileTags.length === 0) {
      offences.push({ detail: "names no profile run of record", rule: "trace", where });
    }
    const parts = profileTags.filter((tag) => tag.words[3] === "parts");
    for (const side of ["base", "candidate"]) {
      const stated = parts.filter((tag) => records.sideOfProfile(tag.of) === side);
      if (stated.length === 0) {
        offences.push({
          detail: `states no attribution parts of a ${side} profile cell`,
          rule: "parts",
          where,
        });
      }
      for (const tag of stated) {
        const names = new Set(tag.values.split(",").map((pair) => pair.trim().split(/\s+/)[0]));
        const missing = NAMED_PARTS.filter((name) => !names.has(name));
        if (missing.length > 0) {
          offences.push({
            detail: `its parts of ${tag.of} ${tag.words.slice(0, 3).join(" ")} omit ${missing.join(", ")}`,
            rule: "parts",
            where,
          });
        }
      }
    }
    const measures = tags.map((tag) =>
      tag.source === "profile" ? tag.words[3] : tag.words[tag.words.length - 1]
    );
    if (
      parts.length === 0 &&
      measures.length > 0 &&
      measures.every((measure) => HANDLER_MEASURES[measure ?? ""] === true)
    ) {
      offences.push({
        detail: "rests on handler or database time alone",
        rule: "handler-only",
        where,
      });
    }
    checkDisposition(row, r2Titles, where, offences);
  }
}

function checkDisposition(
  row: CauseRow,
  r2Titles: readonly string[],
  where: string,
  offences: Offence[]
): void {
  const named = [...row.repair.matchAll(/(?:^|\s)(Repaired|LINUX-2465|R2):/g)];
  const disposition = row.repair.match(/^(Repaired|LINUX-2465|R2):/)?.[1];
  if (disposition === undefined || named.length !== 1) {
    offences.push({
      detail:
        named.length > 1
          ? "names more than one disposition"
          : "opens with no disposition (`Repaired:`, `LINUX-2465:` or `R2:`)",
      rule: "disposition",
      where,
    });
    return;
  }
  if (disposition === "Repaired") {
    if (!COMMIT.test(row.repair)) {
      offences.push({ detail: "a repair names no commit", rule: "disposition", where });
    }
    const headEvidence =
      tagsIn(row.candidate).length > 0 ||
      RUN_ID.test(row.candidate) ||
      /thread-parity-\d{8}T\d{6}Z/.test(row.candidate) ||
      /\.(e2e|test)\.tsx?/.test(row.candidate);
    if (!headEvidence) {
      offences.push({
        detail: "its candidate evidence names no head run or row",
        rule: "disposition",
        where,
      });
    }
  } else if (disposition === "LINUX-2465") {
    if (!COMMIT.test(row.repair) && !/dispatch:\/\/\S+|https?:\/\/\S+/.test(row.repair)) {
      offences.push({
        detail: "names LINUX-2465's fix by neither commit nor proof",
        rule: "disposition",
        where,
      });
    }
  } else if (!r2Titles.some((title) => row.repair.includes(title))) {
    offences.push({
      detail: "names no R2 record of the record",
      rule: "disposition",
      where,
    });
  }
}

function causeNamed(cause: string): { row?: string; r2?: string } {
  const row = cause.match(/\brow (\S+?)[.,;)]?(?:\s|$)/)?.[1];
  return row === undefined ? { r2: cause.match(/^R2: (.+)$/)?.[1]?.trim() } : { row };
}

function checkBoundsAndSteps(
  parts: Map<string, string[]>,
  rowIds: ReadonlySet<string>,
  noteIds: ReadonlySet<string>,
  r2Titles: readonly string[],
  records: Records,
  offences: Offence[]
): void {
  const boundLines = parts.get("Bound runs") ?? [];
  const boundRows = tableRows(boundLines, "| Run | Press |");
  for (const run of records.gates.filter((entry) => entry.placement.side === "candidate")) {
    for (const { press } of run.presses.filter(({ press }) => press.outcome === "bound")) {
      const name = `${press.layout}/${press.kind}/${press.sequence}-${press.index}`;
      const where = `${run.placement.runId} ${name}`;
      const linked = boundRows.find(
        ([runCell, pressCell]) => runCell?.includes(run.placement.runId) && pressCell === name
      );
      const cause = linked === undefined ? undefined : causeNamed(linked[3] ?? "").row;
      if (cause === undefined || !rowIds.has(cause)) {
        offences.push({
          detail: "a candidate bound run of record links to no cause row",
          rule: "bound-link",
          where,
        });
      }
    }
  }

  const steps = tableRows(parts.get("Over-target steps") ?? [], "| Step | Run |");
  for (const run of records.gates.filter((entry) => entry.placement.side === "candidate")) {
    for (const entry of run.cells) {
      const over =
        typeof entry.p90 === "string" || (typeof entry.p90 === "number" && entry.p90 > TARGET_MS);
      if (!over) continue;
      const name = `${entry.layout} ${entry.kind} ${entry.sequence}`;
      if (
        !steps.some(
          ([, runCell, cellCell]) => runCell?.includes(run.placement.runId) && cellCell === name
        )
      ) {
        offences.push({
          detail: `p90 ${judged(entry.p90)} is over ${TARGET_MS} ms and no over-target step lists it`,
          rule: "over-target",
          where: `${run.placement.runId} ${name}`,
        });
      }
    }
  }
  for (const [step, , cellName, , cause] of steps) {
    const where = `step ${step} ${cellName}`;
    const named = causeNamed(cause ?? "");
    if (named.row !== undefined && noteIds.has(named.row)) {
      offences.push({
        detail: `names ${named.row}, which the record keeps as a diagnostic note; a cause an over-target step names is a changeable cause to repair (ruling Q8)`,
        rule: "over-target",
        where,
      });
    } else if (
      named.row !== undefined ? !rowIds.has(named.row) : !r2Titles.includes(named.r2 ?? "")
    ) {
      offences.push({
        detail: "names no cause row and no R2 record",
        rule: "over-target",
        where,
      });
    }
  }
}

function checkHistorical(lines: readonly string[], offences: Offence[]): void {
  const rows = tableRows(lines, "| Mark | At |");
  const stated = Number(lines.join("\n").match(/(\d+) all-people over-bound marks/)?.[1] ?? NaN);
  if (rows.length !== HISTORICAL_ALL_PEOPLE || stated !== HISTORICAL_ALL_PEOPLE) {
    const login =
      rows.length === HISTORICAL_CONFIGURED_LOGIN || stated === HISTORICAL_CONFIGURED_LOGIN
        ? `; ${HISTORICAL_CONFIGURED_LOGIN} is the configured login's count, which the all-people count holds`
        : "";
    offences.push({
      detail: `states ${Number.isNaN(stated) ? "no" : stated} all-people marks and lists ${rows.length}, where LINUX-2409's record counts ${HISTORICAL_ALL_PEOPLE}${login}`,
      rule: "historical",
      where: "historical bound marks",
    });
  }
  for (const [mark, , kind, evidence, reason, telemetry] of rows) {
    const where = `historical mark ${mark}`;
    if (CLASSES[kind ?? ""] !== true) {
      offences.push({ detail: `class \`${kind}\` is not one of R2's`, rule: "historical", where });
    }
    const cited =
      /\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}/.test(evidence ?? "") ||
      REQUEST_ID.test(evidence ?? "") ||
      /^None\b\S*\s+\S+\s+\S+/.test(evidence ?? "");
    if (!cited) {
      offences.push({
        detail: "cites no evidence of its own and says not why it has none",
        rule: "historical",
        where,
      });
    }
    if (kind !== "unknown") continue;
    if (empty(reason)) {
      offences.push({ detail: "an unknown gives no reason", rule: "historical", where });
    }
    if (
      empty(telemetry) ||
      !(COMMIT.test(telemetry ?? "") || /`[^`]+`|\b[A-Z]+-\d+\b/.test(telemetry ?? ""))
    ) {
      offences.push({
        detail: "an unexplained run names no telemetry work",
        rule: "historical",
        where,
      });
    }
    const figure = /\d[\d,.]*\s*(ms|s)\b|\bCPU\b|\d\s*%/;
    if (figure.test([evidence, reason, telemetry].join(" ")) && !REQUEST_ID.test(evidence ?? "")) {
      offences.push({
        detail: "an unknown carries a time or CPU figure with no joined request-log line",
        rule: "historical",
        where,
      });
    }
  }
}

function checkR2(record: string, r2: Map<string, string[]>, offences: Offence[]): void {
  for (const [title, lines] of r2) {
    const text = lines.join("\n");
    for (const field of [
      "Owner",
      "Why it cannot be changed here",
      "Stance against R1's exclusions",
    ]) {
      if (!new RegExp(`^\\s*- \\*\\*${field}:\\*\\*\\s*\\S`, "m").test(text)) {
        offences.push({ detail: `has no ${field} line`, rule: "r2", where: `R2 record ${title}` });
      }
    }
  }
  for (const line of record.split("\n")) {
    const owner = line.match(/^\s*- \*\*Owner:\*\*\s*(.*)$/)?.[1];
    if (owner !== undefined && BROWSER.test(owner)) {
      offences.push({
        detail: `a browser measurement limitation cannot qualify as an unchangeable cause under R1's exclusions (owner: ${owner})`,
        rule: "r2",
        where: line.trim(),
      });
    }
  }
}

/** Each offence of the cause record `record` against the stored runs `runs`. */
export function checkCauseRecord(record: string, runs: readonly Run[]): Offence[] {
  const offences: Offence[] = [];
  const records = new Records(runs);
  const parts = sections(record);
  const causeRows: CauseRow[] = tableRows(parts.get("Causes") ?? [], "| Id | Cause |").map(
    ([id, cause, base, repair, candidate]) => ({
      candidate: candidate ?? "",
      id: id ?? "",
      repair: repair ?? "",
      text: [cause, base, repair, candidate].join(" | "),
    })
  );
  const noteIds = new Set(
    [...blocks(parts.get("Diagnostic notes") ?? [], "Note ").keys()].map(
      (title) => title.split(":")[0] ?? title
    )
  );
  const r2 = blocks(parts.get("R2 records") ?? [], "R2: ");
  const r2Titles = [...r2.keys()];
  const rowIds = new Set(causeRows.map((row) => row.id));
  for (const id of rowIds) {
    if (noteIds.has(id)) {
      offences.push({
        detail: "is both a cause row and a diagnostic note",
        rule: "over-target",
        where: `row ${id}`,
      });
    }
  }
  checkTables(record, runs, offences);
  checkFigures(record, records, offences);
  checkPartSums(records, offences);
  checkCauseRows(causeRows, r2Titles, records, offences);
  checkBoundsAndSteps(parts, rowIds, noteIds, r2Titles, records, offences);
  checkHistorical(parts.get("Bound runs") ?? [], offences);
  checkR2(record, r2, offences);
  return offences;
}

if (import.meta.main) {
  const [recordPath, ...directories] = process.argv.slice(2);
  if (recordPath === undefined || directories.length === 0) {
    console.error(usage);
    process.exit(2);
  }
  let runs: Run[];
  try {
    runs = directories.map(readRun);
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exit(2);
  }
  const offences = checkCauseRecord(readFileSync(recordPath, "utf8"), runs);
  for (const offence of offences) {
    console.log(`${offence.rule}: ${offence.where}: ${offence.detail}`);
  }
  const builds = [...new Set(runs.map((run) => `${run.mode} ${buildOf(run.placement)}`))];
  console.log(
    offences.length === 0
      ? `pass: the cause record agrees with ${runs.length} runs (${builds.join("; ")})`
      : `fail: ${offences.length} offences over ${runs.length} runs`
  );
  process.exit(offences.length === 0 ? 0 : 1);
}
