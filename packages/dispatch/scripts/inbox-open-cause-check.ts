#!/usr/bin/env bun
import { readFileSync } from "node:fs";
import { parseArgs } from "node:util";
import type { AccessLine } from "./inbox-open-access-log";
import {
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

const usage =
  "usage: bun scripts/inbox-open-cause-check.ts <record.md> --historical-marks <n> --configured-login-marks <n> --part-sum-tolerance-ms <ms> --deferred-issue <issue key> <press directory>...";

export interface CauseFacts {
  readonly historicalMarks: number;
  readonly configuredLoginMarks: number;
  readonly partSumToleranceMs: number;
  readonly deferredIssue: string;
}

const LAYOUTS = ["desktop", "intermediate", "phone"] as const;
const TARGET_MS = 200;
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

function judged(value: number | string | null | undefined): string {
  if (typeof value === "number") return value.toFixed(1);
  return value ?? "-";
}

const written = (value: string) => value.trim().replaceAll(",", "");

interface Tag {
  readonly text: string;
  readonly source: "gate" | "profile";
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
    const elapsed = requests.flatMap((line) => (line.elapsedMs === null ? [] : [line.elapsedMs]));
    const untimed =
      elapsed.length < requests.length
        ? `${requests.length - elapsed.length} of ${requests.length} requests' access lines give no elapsed time`
        : undefined;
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
          return untimed ?? elapsed.filter((ms) => ms >= 100).length;
        case "slowest-request":
          return untimed ?? Math.max(0, ...elapsed);
        case "route":
          return requests.filter((line) => line.route === name).length;
        default:
          return undefined;
      }
    })();
    if (value === undefined) return `no aggregate \`${words.join(" ")}\``;
    if (typeof value === "string") return value;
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

function checkPartSums(records: Records, toleranceMs: number, offences: Offence[]): void {
  for (const run of records.profiles) {
    for (const press of run.presses) {
      if (press.pressMs === null) continue;
      const sum =
        (press.beforeRequestMs ?? 0) +
        (press.requestMs ?? 0) +
        readSpanMs(press, press.pressMs) +
        (press.parseMs ?? 0) +
        (press.drawMs ?? 0);
      if (Math.abs(press.pressMs - sum) <= toleranceMs) continue;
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
  deferredIssue: string,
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
    checkDisposition(row, r2Titles, deferredIssue, where, offences);
  }
}

function checkDisposition(
  row: CauseRow,
  r2Titles: readonly string[],
  deferredIssue: string,
  where: string,
  offences: Offence[]
): void {
  const named = [
    ...row.repair.matchAll(new RegExp(`(?:^|\\s)(Repaired|${deferredIssue}|R2):`, "g")),
  ];
  const disposition = row.repair.match(new RegExp(`^(Repaired|${deferredIssue}|R2):`))?.[1];
  if (disposition === undefined || named.length !== 1) {
    offences.push({
      detail:
        named.length > 1
          ? "names more than one disposition"
          : `opens with no disposition (\`Repaired:\`, \`${deferredIssue}:\` or \`R2:\`)`,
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
  } else if (disposition === deferredIssue) {
    if (!COMMIT.test(row.repair) && !/dispatch:\/\/\S+|https?:\/\/\S+/.test(row.repair)) {
      offences.push({
        detail: `names ${deferredIssue}'s fix by neither commit nor proof`,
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
  const candidates = records.gates.filter((entry) => entry.placement.side === "candidate");
  if (candidates.length === 0) {
    for (const rule of ["bound-link", "over-target"]) {
      offences.push({
        detail: "no directory holds a candidate gate run, so no candidate run of record is checked",
        rule,
        where: "candidate gate runs",
      });
    }
  }
  for (const run of candidates) {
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
  for (const run of candidates) {
    if (run.cells.length === 0) {
      offences.push({
        detail: "its report judged no cell, so no cell's 90th percentile is checked",
        rule: "over-target",
        where: run.placement.runId,
      });
    }
    for (const entry of run.cells) {
      const upper = entry.p90Range?.[1];
      const over =
        typeof upper !== "number" ||
        upper > TARGET_MS ||
        typeof entry.p90 === "string" ||
        (typeof entry.p90 === "number" && entry.p90 > TARGET_MS);
      if (!over) continue;
      const name = `${entry.layout} ${entry.kind} ${entry.sequence}`;
      if (
        !steps.some(
          ([, runCell, cellCell]) => runCell?.includes(run.placement.runId) && cellCell === name
        )
      ) {
        offences.push({
          detail: `p90 ${judged(entry.p90)}, ${judged(upper)} with each open of unknown time over the bound, can be over ${TARGET_MS} ms and no over-target step lists it`,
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
        detail: `names ${named.row}, which the record keeps as a diagnostic note; a cause an over-target step names is a changeable cause to repair`,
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

function checkHistorical(lines: readonly string[], facts: CauseFacts, offences: Offence[]): void {
  const rows = tableRows(lines, "| Mark | At |");
  const stated = Number(lines.join("\n").match(/(\d+) all-people over-bound marks/)?.[1] ?? NaN);
  if (rows.length !== facts.historicalMarks || stated !== facts.historicalMarks) {
    const login =
      rows.length === facts.configuredLoginMarks || stated === facts.configuredLoginMarks
        ? `; ${facts.configuredLoginMarks} is the configured login's count, which the all-people count holds`
        : "";
    offences.push({
      detail: `states ${Number.isNaN(stated) ? "no" : stated} all-people marks and lists ${rows.length}, where the production record counts ${facts.historicalMarks}${login}`,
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

export function checkCauseRecord(
  record: string,
  runs: readonly Run[],
  facts: CauseFacts
): Offence[] {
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
  checkPartSums(records, facts.partSumToleranceMs, offences);
  checkCauseRows(causeRows, r2Titles, facts.deferredIssue, records, offences);
  checkBoundsAndSteps(parts, rowIds, noteIds, r2Titles, records, offences);
  checkHistorical(parts.get("Bound runs") ?? [], facts, offences);
  checkR2(record, r2, offences);
  return offences;
}

function commandLine(args: string[]): { record: string; directories: string[]; facts: CauseFacts } {
  const { values, positionals } = parseArgs({
    args,
    allowPositionals: true,
    options: {
      "configured-login-marks": { type: "string" },
      "deferred-issue": { type: "string" },
      "historical-marks": { type: "string" },
      "part-sum-tolerance-ms": { type: "string" },
    },
  });
  const [record, ...directories] = positionals;
  const count = (value: string | undefined) =>
    value !== undefined && /^\d+$/.test(value) ? Number(value) : Number.NaN;
  const facts: CauseFacts = {
    configuredLoginMarks: count(values["configured-login-marks"]),
    deferredIssue: values["deferred-issue"] ?? "",
    historicalMarks: count(values["historical-marks"]),
    partSumToleranceMs: count(values["part-sum-tolerance-ms"]),
  };
  if (
    record === undefined ||
    directories.length === 0 ||
    Number.isNaN(facts.configuredLoginMarks) ||
    Number.isNaN(facts.historicalMarks) ||
    Number.isNaN(facts.partSumToleranceMs) ||
    !/^[A-Z][A-Z0-9]*-\d+$/.test(facts.deferredIssue)
  )
    throw new Error(usage);
  return { directories, facts, record };
}

if (import.meta.main) {
  let read: { record: string; runs: Run[]; facts: CauseFacts };
  try {
    const parsed = commandLine(process.argv.slice(2));
    read = { facts: parsed.facts, record: parsed.record, runs: parsed.directories.map(readRun) };
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exit(2);
  }
  const { facts, runs } = read;
  const offences = checkCauseRecord(readFileSync(read.record, "utf8"), runs, facts);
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
