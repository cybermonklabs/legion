/** Reads captured Playwright evidence, not the application's conformance verdict.
 * `--base --report <json>` reads the original settled-page scan without imposing head tags.
 * Head: `--list <json> --report <json> [--focus-list <json> --focus-report <json>]`.
 * Failed browser rows remain measurements; missing or inconsistent evidence exits 1.
 */
import { readFileSync } from "node:fs";
import { basename } from "node:path";
import { parseArgs } from "node:util";
import { gunzipSync } from "node:zlib";

import { accessibilityExclusions } from "../accessibility-exclusions";
import { type Impact, SETTLED } from "../accessibility-gate";
import { rowTimes } from "./shard-weights";

// The tags a head capture's scan names, exactly: WCAG 2.0, 2.1 and 2.2, levels A and AA. A copy,
// not an import of the scan's own `AXE_TAGS`, so a scan whose tags drift fails this reader rather
// than moving it along.
const REQUIRED_AXE_TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];
const IMPACTS: readonly Impact[] = ["critical", "serious", "moderate", "minor"];
const SCAN = "accessibility.e2e.ts";
const FOCUS = "focus-not-obscured.e2e.ts";
type Counts = Record<Impact, number>;
interface Attachment {
  name: string;
  contentType: string;
  body?: string;
}
interface Attempt {
  status: string;
  duration: number;
  stdout: string;
  attachments: Attachment[];
}
interface Spec {
  file: string;
  title: string;
  tests: { projectName: string; results: Attempt[] }[];
}
interface Suite {
  title: string;
  specs: Spec[];
  suites: Suite[];
}
interface Report {
  suites: Suite[];
}
interface Row {
  project: string;
  route: string;
  state: string;
  key: string;
  label: string;
  results: Attempt[];
}
interface FocusReading {
  row: string;
  status: string;
  presses: number;
  focused: number;
  stop: string;
  covered: number;
  coverLines: number;
  unseen: number;
  /** Null on a line printed before the walk counted its drops. */
  dropped: number | null;
}

interface ScanReading {
  row: string;
  status: string;
  tags: string[];
  printed?: Counts;
  recomputed?: Counts;
}

/** Measurements and inconsistencies exposed by the CLI's JSON output. */
export interface AccessibilityEvidence {
  mode: "base" | "head";
  status: "UNKNOWN" | "INVALID" | "KNOWN";
  routeStates: string[];
  routeStateCount: number;
  exclusions: number;
  printed: Counts;
  recomputed: Counts;
  scans: ScanReading[];
  focus: FocusReading[];
  rowSeconds: Record<string, number>;
  errors: string[];
}

function object(value: unknown, at: string): Record<string, unknown> {
  if (value === null || typeof value !== "object" || Array.isArray(value)) {
    throw new Error(`${at}: expected an object`);
  }
  // The object check establishes a string-keyed record; every field still has type unknown.
  return value as Record<string, unknown>;
}

function array(value: unknown, at: string): unknown[] {
  if (!Array.isArray(value)) throw new Error(`${at}: expected an array`);
  return value;
}

function text(value: unknown, at: string): string {
  if (typeof value !== "string") throw new Error(`${at}: expected a string`);
  return value;
}

function count(value: unknown, at: string): number {
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0) {
    throw new Error(`${at}: expected a nonnegative integer`);
  }
  return value;
}

/** Validate the part of Playwright's schema consumed here, once at the JSON boundary. */
function reportOf(value: unknown, at: string): Report {
  const suiteOf = (value: unknown): Suite => {
    const suite = object(value, at);
    return {
      title: text(suite.title ?? "", `${at} suite title`),
      specs: array(suite.specs ?? [], `${at} specs`).map((value) => {
        const spec = object(value, `${at} spec`);
        const file = text(spec.file, `${at} spec file`);
        const title = text(spec.title, `${at} spec title`);
        const label = `${at} ${file} ${title}`;
        return {
          file,
          title,
          tests: array(spec.tests, `${label} tests`).map((value) => {
            const test = object(value, label);
            return {
              projectName: text(test.projectName, `${label} projectName`),
              results: array(test.results ?? [], `${label} results`).map((value) => {
                const result = object(value, label);
                return {
                  status: text(result.status, `${label} status`),
                  duration: count(result.duration, `${label} duration`),
                  stdout: array(result.stdout ?? [], `${label} stdout`)
                    .map((value) => {
                      const chunk = object(value, `${label} stdout`);
                      return chunk.text === undefined
                        ? Buffer.from(
                            text(chunk.buffer, `${label} stdout buffer`),
                            "base64"
                          ).toString()
                        : text(chunk.text, `${label} stdout text`);
                    })
                    .join(""),
                  attachments: array(result.attachments ?? [], `${label} attachments`).map(
                    (value) => {
                      const attachment = object(value, `${label} attachment`);
                      return {
                        name: text(attachment.name, `${label} attachment name`),
                        contentType: text(
                          attachment.contentType,
                          `${label} attachment contentType`
                        ),
                        body:
                          attachment.body === undefined
                            ? undefined
                            : text(attachment.body, `${label} attachment body`),
                      };
                    }
                  ),
                };
              }),
            };
          }),
        };
      }),
      suites: array(suite.suites ?? [], `${at} suites`).map(suiteOf),
    };
  };
  return { suites: array(object(value, at).suites ?? [], `${at} suites`).map(suiteOf) };
}

/** A row's title is independent of its log and attachment identities. Legacy titles still
 * identify settled pages in head mode, so the base negative control reaches the tag check. */
function rowsOf(report: Report, file: string, errors: string[], at: string): Row[] {
  const rows: Row[] = [];
  const seen = new Set<string>();
  const pattern =
    file === SCAN
      ? /^(\S+)(?: in state (\S+))? has no (?:serious or critical )?accessibility violation in light or dark$/
      : /^(\S+)(?: in state (\S+))? hides no focused element under a fixed or sticky part$/;
  const walk = (suite: Suite): void => {
    for (const spec of suite.specs) {
      if (basename(spec.file) !== file) continue;
      const match = pattern.exec(spec.title);
      if (!match) {
        errors.push(`${at} ${spec.file} ${spec.title}: unrecognized row identity`);
        continue;
      }
      const [, route, namedState] = match;
      const state = namedState ?? SETTLED;
      const key = state === SETTLED ? route : `${route}/${state}`;
      for (const test of spec.tests) {
        const label = `${test.projectName} ${key}`;
        const identity = JSON.stringify([test.projectName, route, state]);
        if (seen.has(identity)) errors.push(`${at} ${label}: duplicate ${file} row`);
        seen.add(identity);
        rows.push({ project: test.projectName, route, state, key, label, results: test.results });
      }
    }
    for (const child of suite.suites) walk(child);
  };
  for (const suite of report.suites) walk(suite);
  return rows;
}

function sameRows(expected: Row[], actual: Row[], errors: string[], at: string): void {
  const identity = (row: Row) => JSON.stringify([row.project, row.route, row.state]);
  const wanted = new Set(expected.map(identity));
  const found = new Set(actual.map(identity));
  for (const row of expected) {
    if (!found.has(identity(row))) errors.push(`${at} ${row.label}: missing report row`);
  }
  for (const row of actual) {
    if (!wanted.has(identity(row))) errors.push(`${at} ${row.label}: unexpected report row`);
  }
}

/** Cost uses the lane's existing algorithm, including failed attempts and excluding skips. */
function secondsOf(report: Report): Record<string, number> {
  const seconds: Record<string, number> = {};
  for (const [key, value] of rowTimes(report)) {
    const [, file] = array(JSON.parse(key), "rowTimes key");
    const name = basename(text(file, "rowTimes file"));
    seconds[name] = (seconds[name] ?? 0) + value;
  }
  return seconds;
}

function axeOf(attachment: Attachment): Record<string, unknown> {
  const encoded = text(attachment.body, `${attachment.name} inline base64 body`);
  if (!/^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$/.test(encoded)) {
    throw new Error(`${attachment.name}: malformed base64`);
  }
  let bytes = Buffer.from(encoded, "base64");
  if (attachment.contentType === "application/gzip") {
    try {
      bytes = gunzipSync(bytes);
    } catch (error) {
      throw new Error(`${attachment.name}: malformed gzip: ${String(error)}`);
    }
  } else if (attachment.contentType !== "application/json") {
    throw new Error(`${attachment.name}: unsupported axe content type ${attachment.contentType}`);
  }
  try {
    return object(JSON.parse(bytes.toString()), attachment.name);
  } catch (error) {
    throw new Error(`${attachment.name}: malformed axe JSON: ${String(error)}`);
  }
}

function focusOf(rows: Row[], errors: string[]): FocusReading[] {
  const readings: FocusReading[] = [];
  for (const row of rows) {
    // A skipped final attempt cannot borrow evidence from an earlier attempt.
    const final = row.results.at(-1);
    const lines = (final?.stdout ?? "").split(/\r?\n/);
    const summaries = lines.filter((line) => line.startsWith("FOCUS "));
    if (summaries.length !== 1) {
      errors.push(`${row.label}: expected one FOCUS line, found ${summaries.length}`);
    }
    if (summaries.length === 0) errors.push(`${row.label}: UNKNOWN no FOCUS lines`);
    let coverLines = 0;
    for (const line of lines.filter((line) => line.startsWith("FOCUS-COVERED "))) {
      const match = /^FOCUS-COVERED route=(\S+) state=(\S+) element=.+ parts=.+$/.exec(line);
      if (!match || match[1] !== row.route || match[2] !== row.state) {
        errors.push(`${row.label}: corrupt or swapped FOCUS-COVERED identity: ${line}`);
      } else {
        coverLines += 1;
      }
    }
    for (const line of summaries) {
      const match =
        /^FOCUS route=(\S+) state=(\S+) presses=(\d+) focused=(\d+) stop=(left the page|came back|state closed|bound) covered=(\d+) unseen=(\d+)(?: dropped=(\d+))?$/.exec(
          line
        );
      if (!match || match[1] !== row.route || match[2] !== row.state) {
        errors.push(`${row.label}: corrupt or swapped FOCUS identity: ${line}`);
        continue;
      }
      const [, , , presses, focused, stop, covered, unseen, dropped] = match;
      if (Number(covered) !== coverLines) {
        errors.push(`${row.label}: FOCUS covered=${covered}, FOCUS-COVERED lines=${coverLines}`);
      }
      if (Number(focused) === 0) errors.push(`${row.label}: UNKNOWN no focused elements`);
      readings.push({
        row: row.label,
        status: final?.status ?? "missing",
        presses: Number(presses),
        focused: Number(focused),
        stop,
        covered: Number(covered),
        coverLines,
        unseen: Number(unseen),
        dropped: dropped === undefined ? null : Number(dropped),
      });
    }
  }
  return readings;
}

/** Validates a captured focus-only run and its list, a selection with no scan report of its own,
 * without inventing one. The combined reader adds scan set equality. */
export function readFocusEvidence(report: unknown, list: unknown) {
  const errors: string[] = [];
  const captured = reportOf(report, "focus report");
  const rows = rowsOf(captured, FOCUS, errors, "focus report");
  const listed = rowsOf(reportOf(list, "focus list"), FOCUS, errors, "focus list");
  if (rows.length === 0 || listed.length === 0) errors.push("UNKNOWN no focus rows");
  sameRows(listed, rows, errors, "focus list/report");
  return { rows: focusOf(rows, errors), errors, rowSeconds: secondsOf(captured) };
}

interface EvidenceInput {
  report: unknown;
  list?: unknown;
  focusReport?: unknown;
  focusList?: unknown;
  base?: boolean;
  exclusions?: readonly unknown[];
}

export function readEvidence(input: EvidenceInput): AccessibilityEvidence {
  const errors: string[] = [];
  const report = reportOf(input.report, "report");
  const rows = rowsOf(report, SCAN, errors, "report");
  const printed: Counts = { critical: 0, serious: 0, moderate: 0, minor: 0 };
  const recomputed: Counts = { critical: 0, serious: 0, moderate: 0, minor: 0 };
  const scans: ScanReading[] = [];
  let unknown = rows.length === 0;
  if (unknown) errors.push("UNKNOWN no accessibility rows");
  const list = input.base ? undefined : reportOf(input.list, "list");
  if (list !== undefined) {
    const listed = rowsOf(list, SCAN, errors, "list");
    if (listed.length === 0) {
      unknown = true;
      errors.push("UNKNOWN no listed accessibility rows");
    }
    sameRows(listed, rows, errors, "scan list/report");
  }
  let lineCount = 0;
  for (const row of rows) {
    const final = row.results.at(-1);
    const lines = (final?.stdout ?? "").split(/\r?\n/).filter((line) => line.startsWith("A11Y "));
    const perScheme = new Map<string, Counts[]>();
    for (const line of lines) {
      lineCount += 1;
      const match =
        /^A11Y route=(\S+)(?: state=(\S+))? scheme=(light|dark) critical=(\d+) serious=(\d+) moderate=(\d+) minor=(\d+)(?: accepted=(\d+))?$/.exec(
          line
        );
      if (!match || match[1] !== row.route || (match[2] ?? SETTLED) !== row.state) {
        errors.push(`${row.label}: corrupt or swapped A11Y identity: ${line}`);
        continue;
      }
      const [, , , scheme, critical, serious, moderate, minor] = match;
      const counts = {
        critical: Number(critical),
        serious: Number(serious),
        moderate: Number(moderate),
        minor: Number(minor),
      };
      for (const impact of IMPACTS) printed[impact] += counts[impact];
      const existing = perScheme.get(scheme) ?? [];
      existing.push(counts);
      perScheme.set(scheme, existing);
    }
    const attachments = new Map<string, Attachment[]>();
    for (const attachment of final?.attachments ?? []) {
      if (!attachment.name.startsWith("axe ")) continue;
      const match = /^axe (\S+) (light|dark)\.json(?:\.gz)?$/.exec(attachment.name);
      if (!match || match[1] !== row.key) {
        errors.push(`${row.label}: corrupt or swapped axe identity: ${attachment.name}`);
        continue;
      }
      const existing = attachments.get(match[2]) ?? [];
      existing.push(attachment);
      attachments.set(match[2], existing);
    }
    for (const scheme of ["light", "dark"]) {
      const label = `${row.label} ${scheme}`;
      const counts = perScheme.get(scheme) ?? [];
      const payloads = attachments.get(scheme) ?? [];
      if (counts.length !== 1)
        errors.push(`${label}: expected one A11Y line, found ${counts.length}`);
      if (payloads.length !== 1)
        errors.push(`${label}: expected one axe payload, found ${payloads.length}`);
      const reading: ScanReading = {
        row: label,
        status: final?.status ?? "missing",
        tags: [],
        printed: counts[0],
      };
      scans.push(reading);
      const attachment = payloads[0];
      if (!attachment) continue;
      try {
        const axe = axeOf(attachment);
        if (!input.base) {
          const options = object(axe.toolOptions, `${label} toolOptions`);
          const runOnly = object(options.runOnly, `${label} runOnly`);
          const tags = array(runOnly.values, `${label} runOnly.values`).map((tag) =>
            text(tag, `${label} tag`)
          );
          reading.tags = tags;
          const missing = REQUIRED_AXE_TAGS.filter((tag) => !tags.includes(tag));
          const extra = tags.filter((tag) => !REQUIRED_AXE_TAGS.includes(tag));
          if (missing.length || extra.length || new Set(tags).size !== tags.length) {
            errors.push(
              `${label}: REQUIRED_AXE_TAGS missing [${missing.join(", ")}], unexpected [${extra.join(", ")}], tags=${JSON.stringify(tags)}`
            );
          }
          if (runOnly.type !== "tag") errors.push(`${label}: runOnly.type must be tag`);
          if (options.rules !== undefined)
            errors.push(`${label}: toolOptions.rules override is forbidden`);
        }
        const totals: Counts = { critical: 0, serious: 0, moderate: 0, minor: 0 };
        for (const value of array(axe.violations, `${label} violations`)) {
          const violation = object(value, `${label} violation`);
          for (const value of array(violation.nodes, `${label} violation nodes`)) {
            const node = object(value, `${label} node`);
            const impact =
              IMPACTS.find((impact) => impact === node.impact) ??
              IMPACTS.find((impact) => impact === violation.impact);
            if (impact !== undefined) totals[impact] += 1;
          }
        }
        reading.recomputed = totals;
        for (const impact of IMPACTS) {
          recomputed[impact] += totals[impact];
          if (counts.length === 1 && counts[0][impact] !== totals[impact]) {
            errors.push(
              `${label}: ${impact} printed=${counts[0][impact]} recomputed=${totals[impact]}`
            );
          }
        }
      } catch (error) {
        errors.push(`${label}: ${String(error)}`);
      }
    }
  }
  if (lineCount === 0) {
    unknown = true;
    errors.push("UNKNOWN no A11Y lines");
  }
  let focus: FocusReading[] = [];
  let focusReport: Report | undefined;
  if (list !== undefined) {
    const separate = input.focusReport !== undefined || input.focusList !== undefined;
    focusReport = separate ? reportOf(input.focusReport, "focus report") : report;
    const focusRows = rowsOf(focusReport, FOCUS, errors, "focus report");
    // A combined capture's list is the one validated above for the scan.
    const focusList = separate ? reportOf(input.focusList, "focus list") : list;
    const listed = rowsOf(focusList, FOCUS, errors, "focus list");
    if (separate || focusRows.length > 0 || listed.length > 0) {
      if (focusRows.length === 0 || listed.length === 0) {
        unknown = true;
        errors.push("UNKNOWN no focus rows");
      }
      sameRows(listed, focusRows, errors, "focus list/report");
      sameRows(rows, focusRows, errors, "scan/focus route states");
      focus = focusOf(focusRows, errors);
    }
  }
  const routeStates = [...new Set(rows.map((row) => row.key))].sort();
  const rowSeconds = secondsOf(report);
  if (focusReport && focusReport !== report) {
    delete rowSeconds[FOCUS];
    const focusSeconds = secondsOf(focusReport)[FOCUS];
    if (focusSeconds !== undefined) rowSeconds[FOCUS] = focusSeconds;
  }
  return {
    mode: input.base ? "base" : "head",
    status:
      unknown || errors.some((error) => error.includes("UNKNOWN"))
        ? "UNKNOWN"
        : errors.length
          ? "INVALID"
          : "KNOWN",
    routeStates,
    routeStateCount: routeStates.length,
    exclusions: (input.exclusions ?? accessibilityExclusions).length,
    printed,
    recomputed,
    scans,
    focus,
    rowSeconds,
    errors,
  };
}

const usage =
  "usage: bun e2e/tools/accessibility-evidence.ts --list <list.json> --report <report.json> " +
  "[--focus-list <list.json> --focus-report <report.json>]\n" +
  "       bun e2e/tools/accessibility-evidence.ts --base --report <report.json>";

if (import.meta.main) {
  let values: {
    base?: boolean;
    report?: string;
    list?: string;
    "focus-report"?: string;
    "focus-list"?: string;
  };
  try {
    ({ values } = parseArgs({
      options: {
        base: { type: "boolean" },
        report: { type: "string" },
        list: { type: "string" },
        "focus-report": { type: "string" },
        "focus-list": { type: "string" },
      },
      strict: true,
    }));
    if (
      !values.report ||
      (values.base
        ? values.list || values["focus-list"] || values["focus-report"]
        : !values.list) ||
      Boolean(values["focus-list"]) !== Boolean(values["focus-report"])
    ) {
      throw new Error(usage);
    }
  } catch {
    console.error(usage);
    process.exit(2);
  }
  try {
    const reading = readEvidence({
      base: values.base,
      report: JSON.parse(readFileSync(values.report, "utf8")),
      list: values.list ? JSON.parse(readFileSync(values.list, "utf8")) : undefined,
      focusReport: values["focus-report"]
        ? JSON.parse(readFileSync(values["focus-report"], "utf8"))
        : undefined,
      focusList: values["focus-list"]
        ? JSON.parse(readFileSync(values["focus-list"], "utf8"))
        : undefined,
    });
    console.log(JSON.stringify(reading, null, 2));
    if (reading.errors.length > 0) process.exitCode = 1;
  } catch (error) {
    console.error(`UNKNOWN ${String(error)}`);
    process.exitCode = 1;
  }
}
