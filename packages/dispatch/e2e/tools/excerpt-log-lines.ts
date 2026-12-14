/** `bun e2e/tools/excerpt-log-lines.ts --report <report.json> --log <run.log> --out <lines.json>
 *  [--require-events]`: reads the server's own log lines of each graph excerpt a drawing row drew.
 *  Each row's evidence names, under `owed_log` (`owedExcerptLog`, `task-drawing/excerpts.ts`), the
 *  events the server owes for an excerpt, the events it must not log (`absent`) and the nodes of
 *  the reads that drew it; those values are made by the row, not read. This tool reads the run's
 *  output, where the server's `log/slog` lines go, and writes, for each owed event, every line the
 *  server logged of that event for one of those nodes, and for each absent event every line it
 *  logged of it for a node that no read of the report owes that event for. Body reads marked
 *  `per_read` require exactly one agreeing event per distinct observed read, counted per row
 *  and node from its first observed request onward; repeated evidence references count once.
 *  Other owed events require at least one agreeing line. It exits 1 for a missing event, a body
 *  count or attribute mismatch, or an absent event with a line. With `--require-events`, a report
 *  whose rows owe no event fails too. */

import { readFileSync, writeFileSync } from "node:fs";
import { parseArgs } from "node:util";

/** One `log/slog` text line: its message and every other field, quotes taken off. */
export interface ServerLine {
  readonly line: string;
  readonly msg: string;
  readonly fields: Readonly<Record<string, string>>;
}

/** The fields of a `log/slog` text handler line (`key=value`, a value with a space quoted as Go
 *  quotes it), or undefined for a line that is no such record. */
export function parseServerLine(line: string): ServerLine | undefined {
  const fields: Record<string, string> = {};
  const field = /([A-Za-z_][\w.]*)=("(?:[^"\\]|\\.)*"|\S*)/g;
  for (const [, key, raw] of line.matchAll(field)) {
    fields[key] = raw.startsWith('"') ? (JSON.parse(raw) as string) : raw;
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

export interface MatchedEvent {
  readonly row: string;
  readonly excerpt: string;
  readonly nodes: readonly string[];
  readonly owed: OwedEvent;
  /** Every line the server logged of the event for one of the nodes, with agreeing fields. */
  readonly lines: readonly string[];
  readonly expected?: number;
  readonly reads?: readonly OwedRead[];
  readonly unexpected?: readonly string[];
}

/** The server lines of `log`, each a `log/slog` record. */
function serverLines(log: string): ServerLine[] {
  return log.split("\n").flatMap((line) => {
    const parsed = parseServerLine(line);
    return parsed === undefined ? [] : [parsed];
  });
}

/** Matches owed events to server lines. Body reads are grouped by row, node and expected fields:
 *  their request identities prevent copied evidence from multiplying the expected count, and
 *  their first request excludes earlier seed reads. Lines with wrong fields remain unexpected
 *  even when enough agreeing lines exist. */
export function matchOwedLines(report: unknown, log: string): MatchedEvent[] {
  const lines = serverLines(log);
  const matched: MatchedEvent[] = [];
  const perRead = new Map<
    string,
    {
      row: string;
      excerpt: string;
      node: string;
      event: OwedEvent;
      reads: Map<string, OwedRead>;
    }
  >();
  for (const { row, evidence } of attachedEvidence(report)) {
    for (const owed of owedLogs(evidence)) {
      for (const event of owed.events) {
        if (owed.perRead) {
          for (const read of owed.reads) {
            const attrs = { ...event.attrs, node: read.node, node_kind: read.node_kind };
            const key = JSON.stringify([
              row,
              event.message,
              Object.entries(attrs).sort(([one], [other]) => one.localeCompare(other)),
            ]);
            let group = perRead.get(key);
            if (group === undefined) {
              group = {
                event: { attrs, message: event.message },
                excerpt: owed.excerpt,
                node: read.node,
                reads: new Map(),
                row,
              };
              perRead.set(key, group);
            }
            const identity = JSON.stringify([
              read.kind,
              read.to,
              read.startedAtMs ?? read.startedAt,
            ]);
            group.reads.set(identity, read);
          }
          continue;
        }
        const agreeing = lines.filter(
          ({ fields, msg }) =>
            msg === event.message &&
            owed.nodes.includes(fields.node) &&
            Object.entries(event.attrs).every(([key, value]) => fields[key] === String(value))
        );
        matched.push({
          excerpt: owed.excerpt,
          lines: agreeing.map(({ line }) => line),
          nodes: owed.nodes,
          owed: event,
          row,
        });
      }
    }
  }
  for (const { row, excerpt, node, event, reads: observed } of perRead.values()) {
    const reads = [...observed.values()];
    const since = Math.min(
      ...reads.map((read) => Math.floor(read.startedAtMs ?? Date.parse(read.startedAt ?? "")))
    );
    const candidates = lines.filter(
      ({ fields, msg }) =>
        msg === event.message && fields.node === node && Date.parse(fields.time) >= since
    );
    const agreeing: string[] = [];
    const unexpected: string[] = [];
    for (const { fields, line } of candidates) {
      if (Object.entries(event.attrs).every(([key, value]) => fields[key] === String(value))) {
        agreeing.push(line);
      } else {
        unexpected.push(line);
      }
    }
    matched.push({
      excerpt,
      expected: reads.length,
      lines: agreeing,
      nodes: [node],
      owed: event,
      reads,
      row,
      unexpected,
    });
  }
  return matched;
}

export interface AbsentEvent {
  readonly row: string;
  readonly excerpt: string;
  readonly message: string;
  /** The nodes of the reads that must not log the event: those no read of the report owes it. */
  readonly nodes: readonly string[];
  /** Every line the server logged of the event for one of the nodes: none, where it kept to it. */
  readonly lines: readonly string[];
}

/** For each event a read of `report`'s rows must not log, the server lines of `log` that log it
 *  for one of the read's nodes. A node some read of the report owes the event for is left out,
 *  since a line of it cannot be told from the owed one's. */
export function matchAbsentLines(report: unknown, log: string): AbsentEvent[] {
  const lines = serverLines(log);
  const rows = attachedEvidence(report).map(({ row, evidence }) => ({
    owed: owedLogs(evidence),
    row,
  }));
  const owing = new Set(
    rows.flatMap(({ owed }) =>
      owed.flatMap(({ events, nodes }) =>
        events.flatMap(({ message }) => nodes.map((node) => `${message}\n${node}`))
      )
    )
  );
  return rows.flatMap(({ owed, row }) =>
    owed.flatMap(({ absent, excerpt, nodes }) =>
      absent.map((message) => {
        const kept = nodes.filter((node) => !owing.has(`${message}\n${node}`));
        const logged = lines.filter(
          ({ fields, msg }) => msg === message && kept.includes(fields.node)
        );
        return { excerpt, lines: logged.map(({ line }) => line), message, nodes: kept, row };
      })
    )
  );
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
    ({ expected, lines, unexpected }) =>
      expected !== undefined && (lines.length !== expected || (unexpected?.length ?? 0) > 0)
  );
  for (const { excerpt, expected, lines, nodes, row, unexpected } of wrongCounts) {
    console.log(
      `body event count: ${row}: ${excerpt}: expected ${expected}, got ${lines.length} agreeing and ${unexpected?.length ?? 0} disagreeing lines for ${nodes.join(", ")}`
    );
  }
  const logged = absent.filter(({ lines }) => lines.length > 0);
  for (const { excerpt, lines, message, row } of logged) {
    console.log(`a line it owes none of: ${row}: ${excerpt}: ${message}: ${lines.join(" | ")}`);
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
