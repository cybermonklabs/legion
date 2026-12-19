/** `bun e2e/tools/excerpt-log-lines.ts --report <report.json> --log <run.log> --out <lines.json>
 *  [--require-events]`: reads the server's own log lines of each graph excerpt a drawing row drew.
 *  Each row's evidence names, under `owed_log` (`owedExcerptLog`, `task-drawing/excerpts.ts`), the
 *  events the server owes for an excerpt, the events it must not log (`absent`) and the nodes of
 *  the reads that drew it; those values are made by the row, not read. This tool reads the run's
 *  output, where the server's `log/slog` lines go, and writes, for each owed event, the lines of
 *  that event it attributes to the obligation: every agreeing line for one of the excerpt's nodes,
 *  or, for a body read marked `per_read`, the records inside that read's captured request
 *  interval. Each body read requires exactly one unambiguously attributable agreeing record.
 *  Copied request identities count once, and no physical log record can satisfy two obligations.
 *  Other owed events require at least one agreeing line. An event a read must not log fails on any
 *  line of it for the read's node that no read of the report owes it for, and, for a body read,
 *  also on any line inside its own request interval. It exits 1 for missing, ambiguous or
 *  conflicting evidence, wrong body attributes or counts, or an absent event with a line.
 *  With `--require-events`, a report whose rows owe no event fails too. */

import { readFileSync, writeFileSync } from "node:fs";
import { parseArgs } from "node:util";

/** One `log/slog` text line: its message and every other field, quotes taken off. */
export interface ServerLine {
  readonly line: string;
  readonly msg: string;
  readonly fields: Readonly<Record<string, string>>;
}

const SIMPLE_ESCAPES: Record<string, number> = {
  '"': 0x22,
  "'": 0x27,
  "\\": 0x5c,
  a: 0x07,
  b: 0x08,
  f: 0x0c,
  n: 0x0a,
  r: 0x0d,
  t: 0x09,
  v: 0x0b,
};

/** The hex digits of each of Go's hex escapes: a byte, and a code point of 4 or 8 digits. */
const HEX_ESCAPES: Record<string, number> = { U: 8, u: 4, x: 2 };

/** `inner`, the text between the quotes of a value slog's text handler quoted with Go's
 *  `strconv.Quote`, read back: undefined where an escape is none Go writes. A `\x` escape is a
 *  byte, so the text is read as bytes and decoded once at the end. */
function unquote(inner: string): string | undefined {
  if (!inner.includes("\\")) return inner;
  const encoder = new TextEncoder();
  const bytes: number[] = [];
  let at = 0;
  while (at < inner.length) {
    const slash = inner.indexOf("\\", at);
    const plain = slash < 0 ? inner.slice(at) : inner.slice(at, slash);
    bytes.push(...encoder.encode(plain));
    if (slash < 0) break;
    const escaped = inner[slash + 1] ?? "";
    const simple = SIMPLE_ESCAPES[escaped];
    const hex = HEX_ESCAPES[escaped];
    if (simple !== undefined) {
      bytes.push(simple);
      at = slash + 2;
    } else if (hex !== undefined) {
      const digits = inner.slice(slash + 2, slash + 2 + hex);
      if (!/^[0-9a-fA-F]+$/.test(digits) || digits.length !== hex) return undefined;
      const value = Number.parseInt(digits, 16);
      if (escaped === "x") bytes.push(value);
      else if (value > 0x10ffff) return undefined;
      else bytes.push(...encoder.encode(String.fromCodePoint(value)));
      at = slash + 2 + hex;
    } else if (/^[0-7]{3}$/.test(inner.slice(slash + 1, slash + 4))) {
      bytes.push(Number.parseInt(inner.slice(slash + 1, slash + 4), 8));
      at = slash + 4;
    } else {
      return undefined;
    }
  }
  return new TextDecoder().decode(Uint8Array.from(bytes));
}

/** The fields of a `log/slog` text handler line (`key=value`, a value with a space quoted as Go
 *  quotes it), or undefined for a line that is no such record: one with no `time` or no `msg`, or
 *  with a quoted value the line ends inside or that holds an escape `unquote` refuses. */
export function parseServerLine(line: string): ServerLine | undefined {
  const fields: Record<string, string> = {};
  const field = /([A-Za-z_][\w.]*)=(?:"((?:[^"\\]|\\.)*)"|(\S*))/g;
  for (const [, key, quoted, bare] of line.matchAll(field)) {
    // A bare value that opens with a quote is a quoted one whose closing quote never came.
    const value = quoted !== undefined ? unquote(quoted) : bare.startsWith('"') ? undefined : bare;
    if (value === undefined) return undefined;
    fields[key] = value;
  }
  if (fields.time === undefined || fields.msg === undefined) return undefined;
  return { fields, line, msg: fields.msg };
}

interface OwedEvent {
  readonly message: string;
  readonly attrs: Readonly<Record<string, unknown>>;
}

interface OwedRead {
  readonly node: string;
  readonly node_kind?: string;
  readonly kind?: string | null;
  readonly to?: string;
  readonly startedAt?: string;
  readonly startedAtMs?: number;
  readonly endedAt?: string;
  readonly endedAtMs?: number;
  readonly requestId?: string;
}

/** An `owed_log` a row's evidence holds: the excerpt, the nodes of its reads, the events it owes
 *  and the messages it must not log. */
interface Owed {
  readonly excerpt: string;
  readonly nodes: readonly string[];
  readonly events: readonly OwedEvent[];
  readonly absent: readonly string[];
  readonly reads: readonly OwedRead[];
  readonly perRead: boolean;
}

/** Every `owed_log` under `value`. One whose events are a sentence ("none: ...") owes no line. */
function owedLogs(value: unknown, found: Owed[] = []): Owed[] {
  if (Array.isArray(value)) {
    for (const item of value) owedLogs(item, found);
    return found;
  }
  if (value === null || typeof value !== "object") return found;
  const object = value as Record<string, unknown>;
  const owed = object.owed_log as
    | {
        excerpt?: unknown;
        reads?: Partial<OwedRead>[];
        events?: unknown;
        absent?: unknown;
        per_read?: unknown;
      }
    | undefined;
  if (owed !== undefined) {
    const events =
      owed.events !== null && typeof owed.events === "object"
        ? Object.values(owed.events as Record<string, OwedEvent | null>)
        : [];
    const reads = (owed.reads ?? []).filter(
      (read): read is OwedRead => typeof read.node === "string"
    );
    found.push({
      absent: Array.isArray(owed.absent) ? owed.absent.map(String) : [],
      events: events.filter((event): event is OwedEvent => event !== null),
      excerpt: String(owed.excerpt),
      nodes: reads.map(({ node }) => node),
      perRead: owed.per_read === true,
      reads,
    });
  }
  for (const child of Object.values(object)) owedLogs(child, found);
  return found;
}

/** Each row's evidence a Playwright JSON report holds: every JSON attachment's body, by row. */
function attachedEvidence(report: unknown): { row: string; evidence: unknown }[] {
  const found: { row: string; evidence: unknown }[] = [];
  const walk = (suite: Record<string, unknown>): void => {
    for (const spec of (suite.specs ?? []) as Record<string, unknown>[]) {
      for (const test of (spec.tests ?? []) as Record<string, unknown>[]) {
        for (const result of (test.results ?? []) as Record<string, unknown>[]) {
          for (const attachment of (result.attachments ?? []) as Record<string, unknown>[]) {
            if (
              attachment.contentType !== "application/json" ||
              typeof attachment.body !== "string"
            ) {
              continue;
            }
            const text = Buffer.from(attachment.body, "base64").toString("utf8");
            found.push({ evidence: JSON.parse(text), row: String(spec.title) });
          }
        }
      }
    }
    for (const child of (suite.suites ?? []) as Record<string, unknown>[]) walk(child);
  };
  for (const suite of ((report as Record<string, unknown>).suites ?? []) as Record<
    string,
    unknown
  >[]) {
    walk(suite);
  }
  return found;
}

export interface MatchedRecord {
  readonly lineNumber: number;
  readonly line: string;
  readonly time: string;
  readonly timestampStartNs: string | null;
  readonly timestampEndNs: string | null;
}

interface AmbiguousRecord extends MatchedRecord {
  readonly reason: string;
  readonly candidates: {
    readonly row: string;
    readonly excerpt: string;
    readonly requestId?: string;
  }[];
}

export interface MatchedEvent {
  readonly row: string;
  readonly excerpt: string;
  readonly nodes: readonly string[];
  readonly owed: OwedEvent;
  readonly lines: readonly string[];
  readonly records: readonly MatchedRecord[];
  readonly expected?: number;
  readonly reads?: readonly OwedRead[];
  readonly unexpected?: readonly string[];
  readonly ambiguous?: readonly AmbiguousRecord[];
  readonly problems?: readonly string[];
}

interface EventMatch extends MatchedEvent {
  lines: string[];
  records: MatchedRecord[];
  unexpected: string[];
  ambiguous: AmbiguousRecord[];
  problems: string[];
}

interface Interval {
  readonly start: bigint;
  readonly end: bigint;
}

function serverLines(log: string): (ServerLine & { lineNumber: number })[] {
  return log.split("\n").flatMap((line, index) => {
    const parsed = parseServerLine(line);
    return parsed === undefined ? [] : [{ ...parsed, lineNumber: index + 1 }];
  });
}

function timestampInterval(time: string): Interval | undefined {
  const match = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)$/.exec(time);
  if (match === null) return undefined;
  const [, seconds, fraction = "", zone] = match;
  const epoch = Date.parse(`${seconds}${zone}`);
  if (!Number.isFinite(epoch)) return undefined;
  // slog truncates its timestamp: a millisecond label is a bucket, not an exact instant.
  const start = BigInt(epoch) * 1_000_000n + BigInt(fraction.padEnd(9, "0"));
  return { end: start + 10n ** BigInt(9 - fraction.length), start };
}

function requestInterval(read: OwedRead): Interval | undefined {
  const start = read.startedAtMs;
  const end = read.endedAtMs;
  if (
    typeof start !== "number" ||
    !Number.isFinite(start) ||
    typeof end !== "number" ||
    !Number.isFinite(end) ||
    end < start
  ) {
    return undefined;
  }
  // Rounding inward must not turn a boundary-straddling record into a proven in-request event.
  const nanos = (ms: number, round: (value: number) => number): bigint => {
    const whole = Math.floor(ms);
    return BigInt(whole) * 1_000_000n + BigInt(round((ms - whole) * 1_000_000));
  };
  return { end: nanos(end, Math.floor), start: nanos(start, Math.ceil) };
}

function requestIdentity(read: OwedRead): string {
  return read.requestId ?? JSON.stringify([read.kind, read.to, read.startedAtMs, read.startedAt]);
}

function conflictingRequests(owed: readonly Owed[]): Set<string> {
  const captured = new Map<string, string>();
  const conflicts = new Set<string>();
  for (const read of owed.filter(({ perRead }) => perRead).flatMap(({ reads }) => reads)) {
    const id = requestIdentity(read);
    const metadata = JSON.stringify([read.kind, read.to, read.startedAtMs, read.endedAtMs]);
    const previous = captured.get(id);
    if (previous !== undefined && previous !== metadata) conflicts.add(id);
    captured.set(id, metadata);
  }
  return conflicts;
}

function requestProblems(read: OwedRead, conflicts: ReadonlySet<string>): string[] {
  const problems: string[] = [];
  if (typeof read.requestId !== "string" || read.requestId.length === 0) {
    problems.push("no captured request identity");
  }
  if (typeof read.node_kind !== "string") problems.push("no captured node kind");
  if (requestInterval(read) === undefined) problems.push("no valid observed request start/end");
  if (conflicts.has(requestIdentity(read))) problems.push("conflicting captured request metadata");
  return problems;
}

function overlaps(time: Interval, request: Interval): boolean {
  // A log bucket beginning exactly at a request's end could still be that request's event.
  return time.start <= request.end && time.end > request.start;
}

function attributesKey(attrs: OwedEvent["attrs"]): string {
  return JSON.stringify(Object.entries(attrs).sort(([one], [other]) => one.localeCompare(other)));
}

export function matchOwedLines(report: unknown, log: string): MatchedEvent[] {
  const rows = attachedEvidence(report).map(({ row, evidence }) => ({
    row,
    owed: owedLogs(evidence),
  }));
  const conflicts = conflictingRequests(rows.flatMap(({ owed }) => owed));
  const pending = new Map<string, { result: EventMatch; read?: OwedRead; interval?: Interval }>();
  for (const { row, owed: obligations } of rows) {
    for (const owed of obligations) {
      for (const event of owed.events) {
        const reads = owed.perRead && owed.reads.length > 0 ? owed.reads : [undefined];
        for (const read of reads) {
          const attrs =
            read === undefined
              ? event.attrs
              : { ...event.attrs, node: read.node, node_kind: read.node_kind };
          const key = owed.perRead
            ? JSON.stringify(["request", read && requestIdentity(read), read?.node, event.message])
            : JSON.stringify([
                "legacy",
                event.message,
                attributesKey(attrs),
                [...new Set(owed.nodes)].sort(),
              ]);
          const previous = pending.get(key);
          if (previous !== undefined) {
            if (attributesKey(previous.result.owed.attrs) !== attributesKey(attrs)) {
              previous.result.problems.push("conflicting expected attributes for one request/node");
            }
            continue;
          }
          pending.set(key, {
            interval: read === undefined ? undefined : requestInterval(read),
            read,
            result: {
              ambiguous: [],
              excerpt: owed.excerpt,
              expected: owed.perRead ? 1 : undefined,
              lines: [],
              nodes: read === undefined ? owed.nodes : [read.node],
              owed: { attrs, message: event.message },
              problems: owed.perRead
                ? read === undefined
                  ? ["no captured requests"]
                  : requestProblems(read, conflicts)
                : [],
              reads: read === undefined ? undefined : [read],
              records: [],
              row,
              unexpected: [],
            },
          });
        }
      }
    }
  }
  const obligations = [...pending.values()];
  for (const line of serverLines(log)) {
    const time = timestampInterval(line.fields.time);
    const record: MatchedRecord = {
      line: line.line,
      lineNumber: line.lineNumber,
      time: line.fields.time,
      timestampEndNs: time?.end.toString() ?? null,
      timestampStartNs: time?.start.toString() ?? null,
    };
    const candidates = obligations.filter(({ interval, result }) => {
      if (line.msg !== result.owed.message || !result.nodes.includes(line.fields.node))
        return false;
      if (result.expected === undefined) {
        return Object.entries(result.owed.attrs).every(
          ([key, value]) => line.fields[key] === String(value)
        );
      }
      return interval !== undefined && (time === undefined || overlaps(time, interval));
    });
    if (candidates.length === 0) continue;
    const uncertain = candidates.some(
      ({ interval, result }) =>
        result.expected !== undefined &&
        (time === undefined ||
          interval === undefined ||
          time.start < interval.start ||
          time.end > interval.end)
    );
    if (candidates.length > 1 || uncertain) {
      const ambiguous: AmbiguousRecord = {
        ...record,
        candidates: candidates.map(({ read, result }) => ({
          excerpt: result.excerpt,
          requestId: read?.requestId,
          row: result.row,
        })),
        reason:
          candidates.length > 1
            ? "record could belong to more than one obligation"
            : "timestamp cannot place the whole record bucket inside the request",
      };
      for (const { result } of candidates) result.ambiguous.push(ambiguous);
      continue;
    }
    const { result } = candidates[0];
    if (
      Object.entries(result.owed.attrs).every(([key, value]) => line.fields[key] === String(value))
    ) {
      result.lines.push(line.line);
      result.records.push(record);
    } else {
      result.unexpected.push(line.line);
    }
  }
  return [...pending.values()].map(({ result }) => result);
}

export interface AbsentEvent {
  readonly row: string;
  readonly excerpt: string;
  readonly message: string;
  /** The nodes whose lines of the event are read: for legacy evidence, those no read of the report
   *  owes it; for a body read, the read's own node. */
  readonly nodes: readonly string[];
  /** Each line of the event the check reads for those nodes: none, where the server kept to it. */
  readonly lines: readonly string[];
  readonly reads?: readonly OwedRead[];
  readonly problems?: readonly string[];
}

export function matchAbsentLines(report: unknown, log: string): AbsentEvent[] {
  const lines = serverLines(log);
  const rows = attachedEvidence(report).map(({ row, evidence }) => ({
    owed: owedLogs(evidence),
    row,
  }));
  const conflicts = conflictingRequests(rows.flatMap(({ owed }) => owed));
  const owing = new Set(
    rows.flatMap(({ owed }) =>
      owed.flatMap(({ events, nodes }) =>
        events.flatMap(({ message }) => nodes.map((node) => `${message}\n${node}`))
      )
    )
  );
  const absent: AbsentEvent[] = [];
  const captured = new Set<string>();
  for (const { owed: obligations, row } of rows) {
    for (const owed of obligations) {
      for (const message of owed.absent) {
        if (!owed.perRead) {
          const nodes = owed.nodes.filter((node) => !owing.has(`${message}\n${node}`));
          const logged = lines.filter(
            ({ fields, msg }) => msg === message && nodes.includes(fields.node)
          );
          absent.push({
            excerpt: owed.excerpt,
            lines: logged.map(({ line }) => line),
            message,
            nodes,
            row,
          });
          continue;
        }
        for (const read of owed.reads.length > 0 ? owed.reads : [undefined]) {
          const identity = JSON.stringify([read && requestIdentity(read), read?.node, message]);
          if (captured.has(identity)) continue;
          captured.add(identity);
          const interval = read === undefined ? undefined : requestInterval(read);
          const node = read?.node;
          const owedSomewhere = owing.has(`${message}\n${node}`);
          const logged = lines.filter(({ fields, msg }) => {
            if (msg !== message || fields.node !== node) return false;
            if (!owedSomewhere) return true;
            const time = timestampInterval(fields.time);
            return interval === undefined || time === undefined || overlaps(time, interval);
          });
          absent.push({
            excerpt: owed.excerpt,
            lines: logged.map(({ line }) => line),
            message,
            nodes: read === undefined ? [] : [read.node],
            problems:
              read === undefined ? ["no captured requests"] : requestProblems(read, conflicts),
            reads: read === undefined ? [] : [read],
            row,
          });
        }
      }
    }
  }
  return absent;
}

if (import.meta.main) {
  const { values } = parseArgs({
    options: {
      log: { type: "string" },
      out: { type: "string" },
      report: { type: "string" },
      "require-events": { type: "boolean" },
    },
  });
  if (values.report === undefined || values.log === undefined || values.out === undefined) {
    console.error(
      "usage: bun e2e/tools/excerpt-log-lines.ts --report <json> --log <log> --out <json> [--require-events]"
    );
    process.exit(2);
  }
  const report = JSON.parse(readFileSync(values.report, "utf8"));
  const log = readFileSync(values.log, "utf8");
  const matched = matchOwedLines(report, log);
  const absent = matchAbsentLines(report, log);
  writeFileSync(values.out, `${JSON.stringify({ absent, owed: matched }, null, 2)}\n`);
  const unlogged = matched.filter(({ lines }) => lines.length === 0);
  for (const { excerpt, nodes, owed, row } of unlogged) {
    console.log(
      `no server line: ${row}: ${excerpt}: ${owed.message} ${JSON.stringify(owed.attrs)} for ${nodes.join(", ")}`
    );
  }
  const wrongCounts = matched.filter(
    ({ expected, lines, unexpected, ambiguous, problems }) =>
      (problems?.length ?? 0) > 0 ||
      (ambiguous?.length ?? 0) > 0 ||
      (expected !== undefined && (lines.length !== expected || (unexpected?.length ?? 0) > 0))
  );
  for (const {
    excerpt,
    expected,
    lines,
    nodes,
    row,
    unexpected,
    ambiguous,
    problems,
  } of wrongCounts) {
    console.log(
      `body event count: ${row}: ${excerpt}: expected ${expected}, got ${lines.length} agreeing, ${unexpected?.length ?? 0} disagreeing and ${ambiguous?.length ?? 0} ambiguous lines for ${nodes.join(", ")}; ${(problems ?? []).join("; ")}`
    );
  }
  const logged = absent.filter(
    ({ lines, problems }) => lines.length > 0 || (problems?.length ?? 0) > 0
  );
  for (const { excerpt, lines, message, row, problems } of logged) {
    console.log(
      `a line it owes none of: ${row}: ${excerpt}: ${message}: ${lines.join(" | ")}; ${(problems ?? []).join("; ")}`
    );
  }
  const checked = absent.filter(({ nodes }) => nodes.length > 0).length;
  console.log(
    `${matched.length} owed events, ${matched.length - unlogged.length} with the server's own lines; ` +
      `${wrongCounts.length} body event counts disagree; ` +
      `${checked} absent events read for their nodes, ${logged.length} with a line`
  );
  const empty = values["require-events"] === true && matched.length === 0;
  process.exit(
    !empty && unlogged.length === 0 && wrongCounts.length === 0 && logged.length === 0 ? 0 : 1
  );
}
