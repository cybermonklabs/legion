import type { z } from "zod";
import { canonicalCost } from "../../../shared/canonical-cost";
import { experimentItemSchema } from "../../../shared/experiment-api";
import { ExactMs, formatExperimentTime, nanosPerMs } from "../../../shared/experiment-window";
import type { IssueSamples } from "../../compare/issues";
import { type ComparisonDurationsNs, reasonText } from "../../compare/method";
import { type ExactWindow, hourInWindow } from "../../v2-query";

/*
 * The item answer of the experiment routes from the numbers a reader gives (API design, "The
 * item's answer"). The rules that hold whatever the reader are here: USD as sent, hours from the
 * published hour rows, the roles' top sessions, `per_proof` from the sent numbers, a failed read as
 * null with its reason, and `include=sessions`.
 */

/** The exact window as the answer writes it, to the nanosecond. */
export const windowText = (window: ExactWindow) => ({
  from: formatExperimentTime(window.fromNs),
  to: formatExperimentTime(window.toNs),
});

/**
 * A duration as the answer sends it, in milliseconds made from a whole number of nanoseconds (API
 * design, "Duration numbers"): the decimal is formed from the integer, never by a float division,
 * so 1 ns is 0.000001 and a whole millisecond stays an integer.
 */
export const exactMs = (ns: bigint) => new ExactMs(ns);

/** A duration of the answer: exact from a reader, or the number a reader's facts give. */
export type Ms = number | ExactMs;

/**
 * A dollar amount as the routes send it: rounded to 6 decimal places, half away from zero (API
 * design, "The item's answer"), by the rule the reader rounds the total and each role with, so
 * every USD member of one answer gives the same digits for the same amount. That rule rounds the
 * shortest decimal that reads back as the amount: 1.0000025, stored as 1.00000249999…, rounds up,
 * and 1.0000024999999997 rounds down.
 */
export function sentUsd(usd: number): number {
  return canonicalCost(usd).displayed;
}

/**
 * How many of a session's published hour rows intersect the exact window (API design: "`hours`
 * counts published session-hour rows that intersect the exact admitted window"), or null when the
 * session has no publication. Each row starts at a UTC hour, in epoch milliseconds.
 */
export function publishedHours(rows: readonly number[] | null, window: ExactWindow): number | null {
  return rows === null ? null : new Set(rows.filter((hour) => hourInWindow(hour, window))).size;
}

/** A number the route sends, or null and why. */
export type Known<V = number> = { value: V; reason: null } | { value: null; reason: string };
/** A grader count's change: null and why, or known, with the count's reason where it may miss some. */
export type Added = { value: number; reason: string | null } | { value: null; reason: string };

/**
 * Work and cost per point theorem or per proved function, from the numbers the answer sends:
 * `total.parts.work`, the sent `cost.usd` and the count's `added` (API design, `per_proof`). An
 * unknown count, or one that is not positive, names its reason before an unknown total does. A
 * known count's own reason, such as a window past the record's last read, stands beside each
 * number divided by it, and after the reason of a count that is not positive. The work is divided
 * in whole nanoseconds, since the double of a large exact work can round up to the next
 * millisecond before it is rounded down. The cost is divided in whole micro-dollars, since a binary
 * quotient such as 0.123457 / 2 can fall just under the half that rounds up.
 */
export function perCount(work: Known<Ms>, usd: Known, added: Added) {
  const per = <V>(
    total: Known<V>,
    quotient: (value: V, by: number) => number
  ): { value: number | null; reason: string | null } => {
    if (added.value === null) return { value: null, reason: added.reason };
    const beside = (reason: string) =>
      added.reason === null ? reason : `${reason.replace(/\.$/, "")}; ${added.reason}`;
    if (added.value <= 0)
      return {
        value: null,
        reason: beside(
          added.value === 0
            ? "the grader counts none added in the window"
            : "the grader counts fewer at the window's end than at its start"
        ),
      };
    return total.reason === null
      ? { value: quotient(total.value, added.value), reason: added.reason }
      : { value: null, reason: beside(total.reason) };
  };
  const workMs = per(work, (ms, by) =>
    ms instanceof ExactMs ? Number(ms.ns / (BigInt(by) * nanosPerMs)) : Math.floor(ms / by)
  );
  const cost = per(usd, (dollars, by) => {
    const divisor = BigInt(by);
    const micros = BigInt(Math.round(dollars * 1e6));
    return Number((2n * micros + divisor) / (2n * divisor)) / 1e6;
  });
  return {
    work_ms: workMs.value,
    work_ms_reason: workMs.reason,
    usd: cost.value,
    usd_reason: cost.reason,
    added: added.value,
  };
}

/** The members that the design sends as exact durations (API design, "Duration numbers"). */
type DurationKey = "open_ms" | "parts" | "states" | "ms" | "work_ms";
type Durations<T> = T extends number
  ? T | ExactMs
  : T extends object
    ? { [K in keyof T]: Durations<T[K]> }
    : T;
/** An answer whose duration members may hold their exact count. */
type WithExact<T> = T extends object
  ? { [K in keyof T]: K extends DurationKey ? Durations<T[K]> : WithExact<T[K]> }
  : T;

type Item = WithExact<z.input<typeof experimentItemSchema>>;
type SessionRow = NonNullable<Item["sessions"]>[number];
type RoleRow = Item["roles"][number];
type Parts = Item["total"]["parts"];
type Part = keyof Parts;
type PartReason = { part: Part; reason: string };

/** The parts of the time split, in the order the answer schema lists them. */
export const partNames = Object.keys(experimentItemSchema.shape.total.shape.parts.shape) as Part[];

/** A time split as a reader gives it: each part in milliseconds, or null with its reason. */
export interface SplitFacts {
  parts: Parts;
  parts_unknown: PartReason[];
  parts_may_include: PartReason[];
}

export interface ToolFacts {
  tools: { class: string; ms: Ms; work_ms: Ms | null; starts: number }[];
  tools_unknown: string | null;
  tools_work_unknown: string | null;
}

/** Model call counts, or why they are not known. */
export type CallFacts =
  | { model_calls: number; unpriced: number; reason: null }
  | { reason: string };

export interface SessionFacts extends SplitFacts, ToolFacts {
  host: string;
  session_id: string;
  role: string;
  issue_key: string | null;
  started_at: string;
  ended_at: string | null;
  /** The start of each published session-hour row, in epoch milliseconds, or why none is known. */
  hours: { rows: readonly number[]; reason: null } | { rows: null; reason: string };
  /**
   * A reason may stand beside a known open time: time also tied to an issue not proved to be in
   * the project is not in it.
   */
  open_ms: Known<Ms> | { value: Ms; reason: string };
  states: Record<string, Ms>;
  calls: CallFacts;
  /** Dollars as read, before the route rounds them. */
  usd: Known;
}

/** Why a role's session count is not known: a code, and the text a person reads. */
export type CodedReason = { reason: string; detail: string };

export interface RoleFacts extends SplitFacts, ToolFacts {
  role: string;
  /**
   * Null while the count is not established, such as while it depends on a session whose tie is
   * uncertain, or while its unmeasured count is unknown; the role keeps its row either way.
   */
  sessions: number | null;
  sessions_unknown: CodedReason | null;
  states: Record<string, Ms>;
  calls: CallFacts;
  usd: Known;
  /** Null together with `sessions`, with `sessions_unknown` as its reason. */
  unmeasured: number | null;
}

/** What one read of the experiment's sessions gives, or why the read failed. */
export type SessionsRead =
  | {
      sessions: SessionFacts[];
      roles: RoleFacts[];
      total: SplitFacts &
        ToolFacts & {
          open_ms: Known<Ms> | { value: Ms; reason: string };
          unmeasured: number | null;
        };
    }
  | { reason: string };

export interface ItemFacts {
  experiment: string;
  label: string | null;
  /** The window that the read admitted: the requested one, clipped to the read model's span. */
  window: ExactWindow;
  read: SessionsRead;
  cost: {
    /** Dollars as read, before the route rounds them. */
    usd: Known;
    calls:
      | { model_calls: number; unpriced: number; uncosted: number; reason: null }
      | { reason: string };
  };
  /**
   * A reason may stand beside a known count or cost: the time that the other sessions share with
   * an issue not proved to be in the project is not in them.
   */
  others: ToolFacts & {
    hosts: string[];
    sessions: Known | { value: number; reason: string };
    usd: Known | { value: number; reason: string };
  };
  merged_pulls: Item["merged_pulls"];
  proofs: Item["proofs"];
  grades: Item["grades"];
  record: Item["record"];
  sources: Item["sources"];
  notes: string[];
  /**
   * The integer nanoseconds behind the answer's durations, for the comparison in this process.
   * The answer sends milliseconds; this stays out of it.
   */
  durationsNs?: ComparisonDurationsNs;
  /**
   * The window's issue contributions by measure, from the selection's own issues, for the
   * comparison in this process. They name issues, so the answer never sends them.
   */
  issues?: IssueSamples;
  /**
   * Why each figure that sums, counts or ranks the sessions is not known: the store does not show
   * its records of which sessions belong to the experiment complete through the window's end.
   * Absent once it does. The reader has already nulled the figures it gives; this names the ones
   * the answer forms itself (the counts, the hours and each role's ranking).
   */
  notProved?: string;
  notices?: Notices;
}

const topSessions = 8;
export const noTie = "no session of the experiment is in the window";

const sent = (usd: { value: number | null }) => (usd.value === null ? null : sentUsd(usd.value));

/** `cost.usd` as the answer sends it: rounded once (`sentUsd`), or null with its reason. */
const sentCost = (usd: Known): Known =>
  usd.value === null ? usd : { value: sentUsd(usd.value), reason: null };

/**
 * Whether a read proves that no session of the experiment is in the window, so that `totalOf`
 * counts 0 sessions and the answer lists no role: it holds none, and no role's count is uncertain.
 */
const provesNoSession = (read: SessionsRead) =>
  !("reason" in read) &&
  read.sessions.length === 0 &&
  read.roles.every(({ sessions_unknown }) => sessions_unknown === null);

const callMembers = (facts: CallFacts) =>
  facts.reason === null
    ? { model_calls: facts.model_calls, unpriced: facts.unpriced, calls_unknown: null }
    : { model_calls: null, unpriced: null, calls_unknown: facts.reason };

/**
 * The hours of several sessions: the sum of each one's published rows in the window, or null when
 * one of them has none published, with each distinct reason (`reasonText`: a cut note is a whole
 * sentence, so the next reason follows it after a space, not after "; ").
 */
function summedHours(rows: readonly SessionRow[]) {
  const reasons = new Set(rows.flatMap(({ hours_unknown }) => hours_unknown ?? []));
  return reasons.size > 0
    ? { hours: null, hours_unknown: reasonText([...reasons]) }
    : { hours: rows.reduce((sum, row) => sum + (row.hours ?? 0), 0), hours_unknown: null };
}

/** The most `parts.work` first, then the lower `session_id`; a session of unknown work last. */
function byWork(a: SessionRow, b: SessionRow) {
  const [x, y] = [a.parts.work, b.parts.work];
  const order =
    x === null || y === null
      ? Number(x === null) - Number(y === null)
      : x instanceof ExactMs && y instanceof ExactMs
        ? Number(y.ns > x.ns) - Number(y.ns < x.ns)
        : (y instanceof ExactMs ? y.ms : y) - (x instanceof ExactMs ? x.ms : x);
  return order !== 0
    ? order
    : a.session_id < b.session_id
      ? -1
      : a.session_id > b.session_id
        ? 1
        : 0;
}

function sessionRow(facts: SessionFacts, window: ExactWindow): SessionRow {
  const { hours, open_ms, calls, usd, ...row } = facts;
  return {
    ...row,
    hours: publishedHours(hours.rows, window),
    hours_unknown: hours.reason,
    open_ms: open_ms.value,
    open_ms_unknown: open_ms.reason,
    ...callMembers(calls),
    usd: sent(usd),
    usd_unknown: usd.reason,
  };
}

/**
 * The members of `total` that do not count the sessions: the agent time, its split and the tools.
 * A failed read gives each as null with its reason.
 */
function splitTotal(
  read: SessionsRead
): Omit<Item["total"], "sessions" | "sessions_unknown" | "hours" | "hours_unknown" | "unmeasured"> {
  if ("reason" in read)
    return {
      open_ms: null,
      open_ms_unknown: read.reason,
      parts: Object.fromEntries(partNames.map((part) => [part, null])) as unknown as Parts,
      parts_unknown: partNames.map((part) => ({ part, reason: read.reason })),
      parts_may_include: [],
      tools: [],
      tools_unknown: read.reason,
      tools_work_unknown: null,
    };
  const { open_ms, unmeasured: _unmeasured, ...split } = read.total;
  return { open_ms: open_ms.value, open_ms_unknown: open_ms.reason, ...split };
}

/**
 * The `total` of a sessions read: a failed read gives null counts, and one with no session counts
 * 0, which `itemAnswer` sends only once membership is proved.
 */
function totalOf(read: SessionsRead, rows: readonly SessionRow[]): Item["total"] {
  if ("reason" in read)
    return {
      sessions: null,
      sessions_unknown: read.reason,
      hours: null,
      hours_unknown: read.reason,
      unmeasured: null,
      ...splitTotal(read),
    };
  const sessions = new Set(rows.map((row) => `${row.host}\u0000${row.session_id}`)).size;
  // A role's uncertain session count leaves the total's count unknown too. The hours stand: they
  // are the published hour rows of the sessions the read returned, and only a failed read of the
  // sessions makes them unknown (API design, `total`).
  const uncertain = read.roles.find(({ sessions_unknown }) => sessions_unknown !== null);
  const hours = sessions === 0 ? { hours: null, hours_unknown: noTie } : summedHours(rows);
  return {
    ...(uncertain?.sessions_unknown
      ? {
          sessions: null,
          sessions_unknown: uncertain.sessions_unknown.detail,
          ...hours,
          unmeasured: null,
        }
      : sessions === 0
        ? { sessions: 0, sessions_unknown: null, hours: 0, hours_unknown: null, unmeasured: 0 }
        : { sessions, sessions_unknown: null, ...hours, unmeasured: read.total.unmeasured }),
    ...splitTotal(read),
  };
}

/**
 * `total` while membership is not proved: each count over the sessions is null with `notProved`.
 * A count already null keeps its own reason, but for `noTie`: like a count of 0, it claims that no
 * session is in the window, while a session the read does not hold may be.
 */
function unprovedTotal(total: Item["total"], notProved: string): Item["total"] {
  const own = (reason: string | null) => (reason === null || reason === noTie ? notProved : reason);
  return {
    ...total,
    sessions: null,
    sessions_unknown: own(total.sessions_unknown),
    hours: null,
    hours_unknown: own(total.hours_unknown),
    unmeasured: null,
  };
}

/**
 * The words of a source the read could not prove complete, for the member of the total or the
 * cost that the source feeds. The member keeps its number, as the page shows it beside the same
 * words; these reasons are not bound to a null.
 */
export interface Notices {
  sessions?: string;
  tools?: string;
  usd?: string;
}

/** The item answer of `facts`; `sessions` is present with `include=sessions` alone. */
export function itemAnswer(facts: ItemFacts, include: readonly "sessions"[]): Item {
  const { read, cost, others, proofs, window, notices = {}, notProved } = facts;
  const rows = "reason" in read ? [] : read.sessions.map((session) => sessionRow(session, window));
  const counted = totalOf(read, rows);
  const tieless = provesNoSession(read);
  const gated = notProved === undefined ? counted : unprovedTotal(counted, notProved);
  // A notice says that the source of the sessions may hold more than the read, so beside it a
  // count of none is not proved.
  const total =
    gated.sessions === 0 && notices.sessions !== undefined
      ? { ...gated, sessions: null, unmeasured: null, hours: null, hours_unknown: notices.sessions }
      : gated;
  const roles: RoleRow[] =
    "reason" in read || tieless
      ? []
      : read.roles.map(({ calls, usd, ...role }) => {
          const own = rows.filter((row) => row.role === role.role);
          const hours = summedHours(own);
          return {
            ...role,
            ...(notProved === undefined || hours.hours === null
              ? hours
              : { hours: null, hours_unknown: notProved }),
            ...callMembers(calls),
            usd: sent(usd),
            usd_unknown: usd.reason,
            ...(notProved === undefined
              ? { top: own.toSorted(byWork).slice(0, topSessions), top_unknown: null }
              : { top: [], top_unknown: notProved }),
          };
        });
  const usd = sentCost(cost.usd);
  const work: Known<Ms> =
    total.parts.work === null
      ? {
          value: null,
          reason:
            total.parts_unknown.find(({ part }) => part === "work")?.reason ??
            "agent work is not known",
        }
      : { value: total.parts.work, reason: null };
  const added = (kind: keyof Item["proofs"]): Added => {
    const { added: value, reason } = proofs[kind];
    return value === null
      ? { value: null, reason: reason ?? `the grader's ${kind} count is not known` }
      : { value, reason };
  };
  // API design: "If an authorized read returns no eligible tie, the item gives null total
  // sessions, hours and calls, with reasons." Once membership is proved a count of none is known,
  // so the total's sessions and hours are 0; the calls keep the design's null.
  const calls = tieless && cost.calls.reason === null ? { reason: noTie } : cost.calls;
  // A reason passes through as its reader words it, so a notice of a member that already has a
  // reason stands among the notes instead.
  const displaced = (
    [
      [total.sessions_unknown, notices.sessions],
      [total.tools_unknown, notices.tools],
      [usd.reason, notices.usd],
    ] as const
  ).flatMap(([own, notice]) => (own !== null && notice !== undefined ? [notice] : []));
  return {
    experiment: facts.experiment,
    label: facts.label,
    window: windowText(window),
    total: {
      ...total,
      sessions_unknown: total.sessions_unknown ?? notices.sessions ?? null,
      tools_unknown: total.tools_unknown ?? notices.tools ?? null,
    },
    roles,
    ...(include.includes("sessions") && { sessions: rows }),
    cost: {
      usd: usd.value,
      usd_unknown: usd.reason ?? notices.usd ?? null,
      ...(calls.reason === null
        ? {
            model_calls: calls.model_calls,
            unpriced: calls.unpriced,
            uncosted: calls.uncosted,
            calls_unknown: null,
          }
        : { model_calls: null, unpriced: null, uncosted: null, calls_unknown: calls.reason }),
    },
    others: {
      hosts: others.hosts,
      sessions: others.sessions.value,
      sessions_unknown: others.sessions.reason,
      usd: sent(others.usd),
      usd_unknown: others.usd.reason,
      tools: others.tools,
      tools_unknown: others.tools_unknown,
      tools_work_unknown: others.tools_work_unknown,
    },
    merged_pulls: facts.merged_pulls,
    proofs,
    per_proof: {
      points: perCount(work, usd, added("points")),
      functions: perCount(work, usd, added("functions")),
    },
    grades: facts.grades,
    record: facts.record,
    sources: facts.sources,
    notes: [...facts.notes, ...displaced],
  };
}

/**
 * The members of the item answer that the comparison reads (`ItemNumbers`), as `itemAnswer` sends
 * them for the same facts. It builds no session row: the counts, hours and top sessions made from
 * the rows are members the comparison does not read, and a row for each session in each of the
 * comparison's ten reads grows with the experiment.
 */
export function itemNumbers(facts: ItemFacts) {
  const { read, cost, notices = {} } = facts;
  const total = splitTotal(read);
  const usd = sentCost(cost.usd);
  return {
    window: windowText(facts.window),
    proofs: facts.proofs,
    merged_pulls: { merges: facts.merged_pulls.merges, reason: facts.merged_pulls.reason },
    total: { ...total, tools_unknown: total.tools_unknown ?? notices.tools ?? null },
    roles: "reason" in read || provesNoSession(read) ? [] : read.roles,
    cost: { usd: usd.value, usd_unknown: usd.reason ?? notices.usd ?? null },
    sources: facts.sources,
  };
}
