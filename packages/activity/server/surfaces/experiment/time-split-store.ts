import type { Database } from "bun:sqlite";
import type { Migration } from "../../model";
import { floorDiv, type Ns } from "../../model/time-ns";
import type { Source, TimeSplit } from "../../model/time-split";
import { hourMs } from "./storage";

/**
 * The surface whose preparation keeps the time split of the experiment members (API design,
 * `parts.model_work`, `parts.failed_request_in_model` and each tools item's `work_ms`). It is a
 * surface of its own, so its failure never drops the tool time and model cost read.
 */
export const experimentTimeSplitSurface = "experiment-time-split";

/**
 * `experiment_time_split_reads` holds each span of a session whose split was read,
 * [`read_from`, `read_to`) in exact milliseconds, with the transcript span end that read saw, the
 * split's own reason when it could not split the session (`split`), the reason the pipeline's
 * calls were not read (`calls`), and whether a statement of the read was refused (`retry`).
 * `experiment_time_split_hours` holds, for each UTC hour of such a span, the whole hour's sums in
 * integer nanoseconds and the hour's slices, so that a window bound inside the hour can cut them.
 * `experiment_time_split_read` holds the generation and observation of the last kept read.
 */
export const experimentTimeSplitMigrations: readonly Migration[] = [
  {
    id: "experiment.020",
    sql: `
      CREATE TABLE experiment_time_split_reads (
        host TEXT NOT NULL, session_id TEXT NOT NULL,
        read_from INTEGER NOT NULL, read_to INTEGER NOT NULL CHECK (read_to > read_from),
        span_to INTEGER, split TEXT, calls TEXT,
        retry INTEGER NOT NULL CHECK (retry IN (0, 1)),
        PRIMARY KEY (host, session_id, read_from)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE experiment_time_split_hours (
        host TEXT NOT NULL, session_id TEXT NOT NULL, hour INTEGER NOT NULL,
        work_ns INTEGER NOT NULL, model_ns INTEGER NOT NULL, failed_ns INTEGER NOT NULL,
        tools TEXT NOT NULL, gaps TEXT, slices TEXT NOT NULL,
        PRIMARY KEY (host, session_id, hour)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE experiment_time_split_read (
        singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
        generation_id TEXT NOT NULL, observed_at INTEGER NOT NULL
      ) STRICT;
    `,
  },
];

const nsPerMs = 1_000_000n;
const hourNs = BigInt(hourMs) * nsPerMs;

/** The module's words for tool work in which no call of the pipeline's records is open. */
export const noOpenCall = "tool work with no call open in the pipeline's records";

// A stored slice is [start, end, flags, classes, reasons]: nanosecond offsets in its hour, the
// bits below, the open call classes of a tool-work slice, and the module's reasons of a gap.
const work = 1;
const workGap = 2;
const model = 4;
/** A failed request that R6 labels `model`, the API's `failed_request_in_model`. */
const failed = 8;
const tool = 16;
const modelGap = 32;
const failedGap = 64;
const toolGap = 128;
type Reason = { reason: string; source: Source };
type StoredSlice = [number, number, number, string[], Reason[]];
/** The first tool-work reason of an hour: its offset in the hour and its words. */
type ToolReason = [number, string];
type Gaps = { model?: Reason[]; failed?: Reason[]; tool?: ToolReason };

/** One span the refresh read for a session. */
export interface StoredRead {
  from: number;
  to: number;
  spanTo: number | null;
  retry: boolean;
}

function flagsOf(slice: TimeSplit["slices"][number]): number {
  const unknown = new Set(slice.unknownMembers);
  return (
    (slice.group === "work" ? work : 0) |
    (slice.unknownGroups.includes("work") ? workGap : 0) |
    (slice.member === "model_work" ? model : 0) |
    (slice.member === "failed_model_request" && slice.group === "work" ? failed : 0) |
    (slice.member === "tool_work" ? tool : 0) |
    (unknown.has("model_work") ? modelGap : 0) |
    (unknown.has("failed_model_request") ? failedGap : 0) |
    (unknown.has("tool_work") ? toolGap : 0)
  );
}

/**
 * Each class's share of `[from, to)` of tool work with `classes` open: the nanosecond at epoch
 * position p goes to the class of rank p mod the class count, by name (the framework's "The time
 * split", line 89, and the time split's `positionCount`). A share is therefore the same however the time is
 * cut, at an hour or at a window bound.
 */
function epochShare(rank: number, count: number, from: Ns, to: Ns): Ns {
  const offset = 1n + BigInt(rank);
  return floorDiv(to - offset, BigInt(count)) - floorDiv(from - offset, BigInt(count));
}

/** The sums of some slices: the time split's work group, its two model parts, the tool shares and the gaps. */
class Tally {
  workNs = 0n;
  modelNs = 0n;
  failedNs = 0n;
  tools = new Map<string, Ns>();
  model: Reason[] = [];
  failed: Reason[] = [];
  /** The first tool-work reason in time, at its absolute nanosecond. */
  tool: { at: Ns; reason: string } | null = null;

  slice(from: Ns, to: Ns, flags: number, classes: readonly string[], reasons: readonly Reason[]) {
    if (to <= from) return;
    const length = to - from;
    if (flags & work) this.workNs += length;
    if (flags & model) this.modelNs += length;
    if (flags & failed) this.failedNs += length;
    if (flags & modelGap) this.model.push(...reasons);
    if (flags & failedGap && flags & (work | workGap)) this.failed.push(...reasons);
    // Within one slice, the module takes its gap's reason before the missing call's.
    const first = reasons[0];
    if (flags & toolGap && first !== undefined) this.toolReason(from, first.reason);
    else if (flags & tool && classes.length === 0) this.toolReason(from, noOpenCall);
    if (!(flags & tool)) return;
    for (const [rank, name] of classes.entries())
      this.tools.set(
        name,
        (this.tools.get(name) ?? 0n) + epochShare(rank, classes.length, from, to)
      );
  }

  toolReason(at: Ns, reason: string) {
    if (this.tool === null || at < this.tool.at) this.tool = { at, reason };
  }

  /** Adds a whole stored hour starting at `hourStart`. */
  hour(hourStart: Ns, row: HourRow) {
    this.workNs += BigInt(row.work_ns);
    this.modelNs += BigInt(row.model_ns);
    this.failedNs += BigInt(row.failed_ns);
    for (const [name, ns] of Object.entries(JSON.parse(row.tools) as Record<string, number>))
      this.tools.set(name, (this.tools.get(name) ?? 0n) + BigInt(ns));
    if (row.gaps === null) return;
    const gaps = JSON.parse(row.gaps) as Gaps;
    this.model.push(...(gaps.model ?? []));
    this.failed.push(...(gaps.failed ?? []));
    if (gaps.tool !== undefined) this.toolReason(hourStart + BigInt(gaps.tool[0]), gaps.tool[1]);
  }
}

const order = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);

/** The module's one text for several reasons, as its `evidence` gives it. */
function evidenceText(reasons: readonly Reason[]): string {
  const sorted = [...reasons].sort(
    (a, b) =>
      order(a.source.input, b.source.input) ||
      order(a.source.key, b.source.key) ||
      order(a.source.defect ?? "", b.source.defect ?? "") ||
      order(a.reason, b.reason)
  );
  return [...new Set(sorted.map(({ reason }) => reason))].join("; ");
}

/** One UTC hour of a session's split: its sums in nanoseconds, its gaps and its slices, as JSON. */
interface StoredHour {
  hour: number;
  work_ns: number;
  model_ns: number;
  failed_ns: number;
  tools: string;
  gaps: string | null;
  slices: string;
}

/**
 * The hour rows of a session's split over one read: each slice that adds to the time split's work group,
 * model work, failed requests labelled `model` or tool work, or that holds a gap of one of them,
 * cut at each UTC hour.
 */
function hourRows(split: TimeSplit): StoredHour[] {
  const hours = new Map<number, { slices: StoredSlice[]; tally: Tally; start: Ns }>();
  for (const slice of split.slices) {
    const flags = flagsOf(slice);
    if ((flags & (work | model | failed | tool | modelGap | failedGap | toolGap)) === 0) continue;
    const reasons =
      flags & (modelGap | failedGap | toolGap)
        ? slice.sources.map((source) => ({ source, reason: slice.reason }))
        : [];
    for (let at = slice.startNs; at < slice.endNs; ) {
      const index = floorDiv(at, hourNs);
      const start = index * hourNs;
      const end = slice.endNs < start + hourNs ? slice.endNs : start + hourNs;
      const hour = Number(index) * hourMs;
      const row = hours.get(hour) ?? { slices: [], tally: new Tally(), start };
      row.slices.push([
        Number(at - start),
        Number(end - start),
        flags,
        [...slice.openClasses],
        reasons,
      ]);
      row.tally.slice(at, end, flags, slice.openClasses, reasons);
      hours.set(hour, row);
      at = end;
    }
  }
  // An hour keeps each distinct reason once: the text joins them as a set.
  const unique = (reasons: readonly Reason[]) => [
    ...new Map(reasons.map((reason) => [JSON.stringify(reason), reason])).values(),
  ];
  return [...hours].map(([hour, { slices, tally, start }]) => {
    const gaps: Gaps = {
      ...(tally.model.length > 0 && { model: unique(tally.model) }),
      ...(tally.failed.length > 0 && { failed: unique(tally.failed) }),
      ...(tally.tool !== null && {
        tool: [Number(tally.tool.at - start), tally.tool.reason] as ToolReason,
      }),
    };
    return {
      hour,
      work_ns: Number(tally.workNs),
      model_ns: Number(tally.modelNs),
      failed_ns: Number(tally.failedNs),
      tools: JSON.stringify(Object.fromEntries([...tally.tools].map(([k, ns]) => [k, Number(ns)]))),
      gaps: Object.keys(gaps).length === 0 ? null : JSON.stringify(gaps),
      slices: JSON.stringify(slices),
    };
  });
}

/** A session's split over one read, as the store keeps it: the read's row and its hour rows. */
export interface StoredSession {
  read: StoredRead;
  /** The module's reason when it could not split the session; it covers every member. */
  split: string | null;
  /** The module's reason that the pipeline's calls were not read. */
  calls: string | null;
  hours: StoredHour[];
}

/** `split`, the time split over the read's span, as the store keeps it. */
export function storedSession(read: StoredRead, split: TimeSplit): StoredSession {
  if (read.from % hourMs !== 0) throw new Error("A time split read starts at a UTC hour.");
  return {
    read,
    split: split.groupsUnknown,
    calls: split.toolsUnknown?.reason ?? null,
    hours: split.groupsUnknown === null ? hourRows(split).filter(({ hour }) => hour < read.to) : [],
  };
}

/**
 * Replaces a session's split from `read.from` on. A read starts at a UTC hour, so the hours it
 * replaces are whole. A read that meets the one before it with the same reasons extends it, so
 * a session read on at each refresh keeps one row.
 */
export function writeStoredSession(
  writer: Database,
  host: string,
  sessionId: string,
  { read, split, calls, hours }: StoredSession
) {
  writer.run(
    "DELETE FROM experiment_time_split_reads WHERE host = ? AND session_id = ? AND read_from >= ?",
    [host, sessionId, read.from]
  );
  writer.run(
    `UPDATE experiment_time_split_reads SET read_to = ?3
     WHERE host = ?1 AND session_id = ?2 AND read_to > ?3`,
    [host, sessionId, read.from]
  );
  writer.run(
    "DELETE FROM experiment_time_split_hours WHERE host = ? AND session_id = ? AND hour >= ?",
    [host, sessionId, read.from]
  );
  const retry = read.retry ? 1 : 0;
  const extended = writer.run(
    `UPDATE experiment_time_split_reads SET read_to = ?4, span_to = ?5
     WHERE host = ?1 AND session_id = ?2 AND read_to = ?3 AND split IS ?6 AND calls IS ?7
       AND retry = 0 AND ?8 = 0`,
    [host, sessionId, read.from, read.to, read.spanTo, split, calls, retry]
  );
  if (extended.changes === 0)
    writer.run("INSERT INTO experiment_time_split_reads VALUES (?, ?, ?, ?, ?, ?, ?, ?)", [
      host,
      sessionId,
      read.from,
      read.to,
      read.spanTo,
      split,
      calls,
      retry,
    ]);
  const insert = writer.query(
    "INSERT INTO experiment_time_split_hours VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)"
  );
  for (const row of hours)
    insert.run(
      host,
      sessionId,
      row.hour,
      row.work_ns,
      row.model_ns,
      row.failed_ns,
      row.tools,
      row.gaps,
      row.slices
    );
}

/** A duration the seam sends, or the module's reason that it is not known. */
export type NsOrReason = { ns: Ns; reason: null } | { ns: null; reason: string };

/** The members the time split gives a row: each known in nanoseconds, or why it is not. */
export interface SplitMembers {
  modelWork: NsOrReason;
  failedInModel: NsOrReason;
  toolWork: { byClass: ReadonlyMap<string, Ns>; reason: null } | { byClass: null; reason: string };
}

/** A session's split clipped to its periods in the window, as the module gives it. */
export type StoredSplit =
  | (SplitMembers & {
      /** The time split's work group, the time R6 labels `model` or a tool state. */
      workNs: Ns;
    })
  | { unread: string };

/**
 * The members of several rows added: each is known when every row's is, and otherwise unknown
 * with the first unknown row's reason, as it words it.
 */
export function summedMembers(rows: readonly SplitMembers[]): SplitMembers {
  const sum = (pick: (row: SplitMembers) => NsOrReason): NsOrReason => {
    let ns = 0n;
    for (const row of rows) {
      const member = pick(row);
      if (member.ns === null) return member;
      ns += member.ns;
    }
    return { ns, reason: null };
  };
  const model = {
    modelWork: sum((row) => row.modelWork),
    failedInModel: sum((row) => row.failedInModel),
  };
  const byClass = new Map<string, Ns>();
  for (const { toolWork } of rows) {
    if (toolWork.byClass === null) return { ...model, toolWork };
    for (const [name, ns] of toolWork.byClass) byClass.set(name, (byClass.get(name) ?? 0n) + ns);
  }
  return { ...model, toolWork: { byClass, reason: null } };
}

/** A session of an item read and the parts of the window it belongs to, in nanoseconds. */
export interface SplitSession {
  host: string;
  sessionId: string;
  periods: readonly { fromNs: Ns; toNs: Ns }[];
}

type ReadRow = {
  host: string;
  sessionId: string;
  readFrom: number;
  readTo: number;
  split: string | null;
  calls: string | null;
};
type HourRow = {
  host: string;
  sessionId: string;
  hour: number;
  work_ns: number;
  model_ns: number;
  failed_ns: number;
  tools: string;
  gaps: string | null;
  slices: string | null;
};

const keyOf = (host: string, sessionId: string) => `${host}\u0000${sessionId}`;

/** Merged, ordered, nonempty parts of a session's periods. */
function merged(periods: SplitSession["periods"]) {
  const sorted = periods
    .filter(({ fromNs, toNs }) => toNs > fromNs)
    .toSorted((a, b) => (a.fromNs < b.fromNs ? -1 : a.fromNs > b.fromNs ? 1 : 0));
  const out: { fromNs: Ns; toNs: Ns }[] = [];
  for (const period of sorted) {
    const last = out.at(-1);
    if (last !== undefined && period.fromNs <= last.toNs) {
      if (period.toNs > last.toNs) last.toNs = period.toNs;
    } else out.push({ ...period });
  }
  return out;
}

/**
 * The stored split of each session, clipped to its periods: whole hours add their sums, and an
 * hour that a period bound cuts adds its slices inside the bound. A session with no stored read
 * has no entry; one whose reads do not cover its periods is `unread`, with the span they cover.
 * Two statements, whatever the number of sessions.
 */
export function readStoredSplits(
  db: Database,
  sessions: readonly SplitSession[]
): Map<string, StoredSplit> {
  const result = new Map<string, StoredSplit>();
  const wanted = sessions
    .map((session) => ({ ...session, periods: merged(session.periods) }))
    .filter(({ periods }) => periods.length > 0);
  if (wanted.length === 0) return result;
  const keys = JSON.stringify(wanted.map(({ host, sessionId }) => [host, sessionId]));
  const reads = new Map<string, ReadRow[]>();
  for (const row of db
    .query<ReadRow, [string, string]>(
      // Only the read of the published generation counts, and only while the surface's
      // preparation names that generation: a failed refresh keeps an older read.
      `SELECT host, session_id AS sessionId, read_from AS readFrom, read_to AS readTo, split, calls
       FROM experiment_time_split_reads
       WHERE (host, session_id) IN (
         SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]') FROM json_each(?1)
       ) AND EXISTS (
         SELECT 1 FROM generation g
         JOIN experiment_time_split_read r ON r.generation_id = g.id
         JOIN surface_preparations p ON p.surface = ?2 AND p.generation_id = g.id
       )
       ORDER BY host, session_id, read_from`
    )
    .all(keys, experimentTimeSplitSurface)) {
    const list = reads.get(keyOf(row.host, row.sessionId)) ?? [];
    list.push(row);
    reads.set(keyOf(row.host, row.sessionId), list);
  }
  // The hours each session's periods touch, and which of them a period bound cuts.
  const touched: [string, string, number, number][] = [];
  for (const { host, sessionId, periods } of wanted) {
    if (!reads.has(keyOf(host, sessionId))) continue;
    for (const { fromNs, toNs } of periods)
      for (let index = floorDiv(fromNs, hourNs); index * hourNs < toNs; index++) {
        const start = index * hourNs;
        const whole = fromNs <= start && start + hourNs <= toNs;
        touched.push([host, sessionId, Number(index) * hourMs, whole ? 0 : 1]);
      }
  }
  const hours = new Map<string, HourRow>();
  for (const row of db
    .query<HourRow, [string]>(
      `WITH touched AS (
         SELECT json_extract(value, '$[0]') AS host, json_extract(value, '$[1]') AS session_id,
           json_extract(value, '$[2]') AS hour, max(json_extract(value, '$[3]')) AS edge
         FROM json_each(?) GROUP BY 1, 2, 3
       )
       SELECT h.host, h.session_id AS sessionId, h.hour, h.work_ns, h.model_ns, h.failed_ns,
         h.tools, h.gaps, CASE WHEN t.edge = 1 THEN h.slices END AS slices
       FROM touched t JOIN experiment_time_split_hours h
         ON h.host = t.host AND h.session_id = t.session_id AND h.hour = t.hour`
    )
    .all(JSON.stringify(touched)))
    hours.set(`${keyOf(row.host, row.sessionId)}\u0000${row.hour}`, row);

  for (const { host, sessionId, periods } of wanted) {
    const key = keyOf(host, sessionId);
    const ranges = reads.get(key);
    if (ranges === undefined) continue;
    const covers = (fromNs: Ns, toNs: Ns) => {
      let at = fromNs;
      for (const range of ranges) {
        if (BigInt(range.readFrom) * nsPerMs > at) break;
        const end = BigInt(range.readTo) * nsPerMs;
        if (end > at) at = end;
        if (at >= toNs) return true;
      }
      return false;
    };
    if (!periods.every(({ fromNs, toNs }) => covers(fromNs, toNs))) {
      const first = new Date(ranges[0]?.readFrom ?? 0).toISOString();
      const last = new Date(ranges.at(-1)?.readTo ?? 0).toISOString();
      result.set(key, {
        unread: `the time split of this session is read from ${first} to ${last}, not the whole window`,
      });
      continue;
    }
    const meets = ranges.filter((range) =>
      periods.some(
        ({ fromNs, toNs }) =>
          BigInt(range.readFrom) * nsPerMs < toNs && BigInt(range.readTo) * nsPerMs > fromNs
      )
    );
    const split = meets.find((range) => range.split !== null)?.split ?? null;
    const calls = meets.find((range) => range.calls !== null)?.calls ?? null;
    const tally = new Tally();
    for (const { fromNs, toNs } of periods)
      for (let index = floorDiv(fromNs, hourNs); index * hourNs < toNs; index++) {
        const start = index * hourNs;
        const row = hours.get(`${key}\u0000${Number(index) * hourMs}`);
        if (row === undefined) continue;
        if (fromNs <= start && start + hourNs <= toNs) {
          tally.hour(start, row);
          continue;
        }
        const lo = fromNs > start ? fromNs : start;
        const hi = toNs < start + hourNs ? toNs : start + hourNs;
        for (const [s, e, flags, classes, reasons] of JSON.parse(
          row.slices ?? "[]"
        ) as StoredSlice[]) {
          const a = start + BigInt(s);
          const b = start + BigInt(e);
          tally.slice(a > lo ? a : lo, b < hi ? b : hi, flags, classes, reasons);
        }
      }
    if (split !== null) {
      result.set(key, {
        workNs: tally.workNs,
        modelWork: { ns: null, reason: split },
        failedInModel: { ns: null, reason: split },
        toolWork: { byClass: null, reason: calls ?? split },
      });
      continue;
    }
    const toolReason = calls ?? tally.tool?.reason ?? null;
    result.set(key, {
      workNs: tally.workNs,
      modelWork:
        tally.model.length > 0
          ? { ns: null, reason: evidenceText(tally.model) }
          : { ns: tally.modelNs, reason: null },
      failedInModel:
        tally.failed.length > 0
          ? { ns: null, reason: evidenceText(tally.failed) }
          : { ns: tally.failedNs, reason: null },
      toolWork:
        toolReason === null
          ? { byClass: tally.tools, reason: null }
          : { byClass: null, reason: toolReason },
    });
  }
  return result;
}
