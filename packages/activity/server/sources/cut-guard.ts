import { z } from "zod";
import {
  HostCoverageError,
  type HostCoverageRange,
  type HostCoverageStatus,
  type Params,
  partsWithinFieldLimit,
  SessionCoverageError,
  type SessionCoverageReason,
  type StoreReader,
  wait,
} from "./store";
import type { SessionKey } from "./types";

/** The raw tables whose rows a read takes at its cut. */
export interface CutDependencies {
  /** `transcripts.messages`. */
  messages?: boolean;
  /** `transcripts.tool_calls`, also through `transcripts.calls` (its FINAL). */
  toolCalls?: boolean;
  /** `transcripts.sessions_latest` (`transcripts.sessions` FINAL), or a session's newest row. */
  sessionsLatest?: boolean;
}

export interface HostRefusal {
  host: string;
  status: HostCoverageStatus;
}

export interface SessionRefusal extends SessionKey {
  reason: SessionCoverageReason;
}

export type CutVerdict =
  | { proven: true }
  | {
      proven: false;
      hosts: HostRefusal[];
      sessions: SessionRefusal[];
      /** How long the guard waited for open loads to commit before it refused the hosts. */
      waitedMs?: number;
    };

/**
 * How a read at a cut waits for loads that had not committed at a check. A load that commits after
 * the cut leaves the cut's committed loads as they were, and its rows, its resets among them, are
 * then in a batch the cut did not commit, which the session check reads. So when a check refuses a
 * read only for open loads, the guard waits until the batch open at that check has committed, then
 * checks those hosts again: before the read, the read goes on; after it, the session check follows.
 */
export interface OpenLoadWait {
  /** The most waits of one read. */
  waits: number;
  /** The time between two reads of a waiting host's loads, in milliseconds. */
  intervalMs: number;
  /** The age of the cut, in milliseconds, at which the guard stops waiting and refuses. */
  cutAgeMs: number;
  /** The clock, in milliseconds since the epoch. */
  now: () => number;
  /** Waits `ms`, or rejects once `signal` aborts. */
  sleep: (ms: number, signal: AbortSignal) => Promise<void>;
  /** Writes one line of the refresh log, without query text. */
  log: (line: string) => void;
}

/** The wait of every refresh read: up to 3 waits, a check every 5 s, until the cut is 30 minutes old. */
export const openLoadWait: OpenLoadWait = {
  waits: 3,
  intervalMs: 5_000,
  cutAgeMs: 30 * 60_000,
  now: Date.now,
  sleep: wait,
  log: (line) => console.warn(line),
};

/** The most session keys in one guard statement. */
export const cutGuardPartKeys = 2_048;

const observed = "fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')";
const pairs = "(SELECT arrayJoin(arrayZip({hosts:Array(String)}, {sessions:Array(String)})))";

/**
 * For each required host, its loads committed before the cut and its loads that started and have
 * not committed. The count, highest batch, newest load time, highest block and an order-free hash of
 * the committed loads' batches, load times and blocks are the host's generation at the cut: a load
 * that the replica shows late changes the count, and a restore of the host's loads changes their
 * blocks. A host with neither has no row: it has no baseline at the cut.
 *
 * The store has no coverage answer of its own; when it has one, that answer replaces this
 * statement and `readHosts`, and nothing else. (ClickHouse refuses an aggregate aliased with the name
 * of a column another aggregate reads, `max(batch) AS batch` beside `cityHash64(batch, ...)`: hence
 * `top_batch`.)
 */
export const cutHostsSql = `SELECT host, state, loads, top_batch AS batch, at, block, hash FROM (
    SELECT toString(host) AS host, 'committed' AS state, count() AS loads, max(batch) AS top_batch,
      toUnixTimestamp64Milli(max(loaded_at)) AS at, max(toInt64(_block_number)) AS block,
      toString(sum(cityHash64(batch, loaded_at, toInt64(_block_number)))) AS hash
    FROM transcripts.loads FINAL
    WHERE host IN {hosts:Array(String)} AND loaded_at < ${observed}
    GROUP BY host
    UNION ALL
    SELECT toString(host), 'open', count(), min(batch), toUnixTimestamp64Milli(min(started_at)),
      toInt64(0), ''
    FROM transcripts.load_starts
    WHERE host IN {hosts:Array(String)}
      AND (host, batch) NOT IN (SELECT host, batch FROM transcripts.loads WHERE host IN {hosts:Array(String)})
    GROUP BY host
  ) ORDER BY host, state`;

const resetPart = `SELECT DISTINCT toString(host) AS host, session_id AS sessionId, batch, 'reset' AS reason
      FROM transcripts.resets FINAL
      WHERE (host, session_id) IN ${pairs} AND ifNull(scope, '') != 'usage'`;

const callPart = `SELECT DISTINCT toString(host), session_id, batch, 'unproven_call'
      FROM transcripts.tool_calls
      WHERE (host, session_id) IN ${pairs} AND (isNull(started_at) OR started_at < ${observed})`;

const sessionPart = `SELECT DISTINCT toString(host), session_id, batch, 'newer_session_row'
      FROM transcripts.sessions
      WHERE (host, session_id) IN ${pairs}`;

/**
 * The sessions of one part of the keys whose rows at the cut a batch the cut did not commit can have
 * changed, by reason.
 *
 * A host's loads grow with all its history, and the rows of these keys name few batches: the loads
 * read names only those `(host, batch)` pairs, the loads key, so its cost does not grow with the
 * host's other loads. `found` holds the rows so that each table is read once.
 */
export function cutSessionsSql({ toolCalls = false, sessionsLatest = false }: CutDependencies) {
  const parts = [
    resetPart,
    ...(toolCalls ? [callPart] : []),
    ...(sessionsLatest ? [sessionPart] : []),
  ];
  return `WITH (
    SELECT groupArray((host, sessionId, batch, reason)) FROM (
      ${parts.join("\n      UNION ALL\n      ")}
    )
  ) AS found
  SELECT DISTINCT tupleElement(row, 1) AS host, tupleElement(row, 2) AS sessionId, tupleElement(row, 4) AS reason
  FROM (SELECT arrayJoin(found) AS row)
  WHERE (tupleElement(row, 1), tupleElement(row, 3)) NOT IN (
    SELECT toString(host), batch FROM transcripts.loads FINAL
    WHERE (host, batch) IN (SELECT tupleElement(row, 1), tupleElement(row, 3) FROM (SELECT arrayJoin(found) AS row))
      AND loaded_at < ${observed})
  ORDER BY host, sessionId, reason`;
}

/** Every statement the guard can send, for recorders that accept only known statements. */
export const cutGuardStatements: readonly string[] = [
  cutHostsSql,
  ...[false, true].flatMap((toolCalls) =>
    [false, true].map((sessionsLatest) => cutSessionsSql({ toolCalls, sessionsLatest }))
  ),
];

const integer = z
  .union([
    z.number(),
    z
      .string()
      .regex(/^-?\d+$/)
      .transform(Number),
  ])
  .pipe(z.number().int());
const hostRow = z.object({
  host: z.string().min(1),
  state: z.enum(["committed", "open"]),
  loads: integer,
  batch: integer,
  at: integer,
  block: integer,
  hash: z.string(),
});
const sessionRow = z.object({
  host: z.string().min(1),
  sessionId: z.string().min(1),
  reason: z.enum(["reset", "unproven_call", "newer_session_row"]),
});

function decode<S extends z.ZodType>(name: string, schema: S) {
  return (raw: unknown): z.output<S> => {
    const result = schema.safeParse(raw);
    if (!result.success) throw new Error(`The activity store returned an invalid ${name} row.`);
    return result.data;
  };
}

type HostState = { generation: string | null; open: boolean; openBatch: number | null };

async function readHosts(
  read: StoreReader,
  hosts: readonly string[],
  observedAt: number,
  signal: AbortSignal
) {
  const states = new Map<string, HostState>(
    hosts.map((host) => [host, { generation: null, open: false, openBatch: null }])
  );
  for await (const row of read(
    cutHostsSql,
    { hosts, observedAt },
    decode("cut host", hostRow),
    signal
  )) {
    const state = states.get(row.host);
    if (state === undefined) throw new Error("The activity store returned an unrequested host.");
    if (row.state === "open") {
      state.open = true;
      state.openBatch = row.batch;
    } else state.generation = [row.loads, row.batch, row.at, row.block, row.hash].join(":");
  }
  return states;
}

function hostRefusals(
  states: ReadonlyMap<string, HostState>,
  before?: ReadonlyMap<string, HostState>
): HostRefusal[] {
  const refusals: HostRefusal[] = [];
  for (const [host, state] of states) {
    if (before !== undefined && before.get(host)?.generation !== state.generation)
      refusals.push({ host, status: "generation_changed" });
    else if (state.generation === null) refusals.push({ host, status: "no_baseline" });
    if (state.open) refusals.push({ host, status: "open_load" });
  }
  return refusals;
}

export interface CutGuard {
  /**
   * Checks the hosts of these keys that no earlier call checked, before the first statement that
   * reads them, and keeps the keys for `after`. `waitEndsAt` ends this check's waits earlier than
   * the guard's own end, never later: a read that may start its statements only until some time
   * names it here. An end of +Infinity is no end, the same as naming none; NaN and -Infinity are
   * refused.
   */
  before(
    keys: readonly SessionKey[],
    signal: AbortSignal,
    options?: { waitEndsAt?: number }
  ): Promise<CutVerdict>;
  /**
   * Checks these hosts that no earlier call checked, for a read of whole hosts: `after` checks
   * them again and has no session of them to check.
   */
  hosts(hosts: readonly string[], signal: AbortSignal): Promise<CutVerdict>;
  /**
   * After the read's last statement: every host again at the same cut, then each part of the kept
   * keys. A refusal of `before` stays. A reader that cannot use a buffered answer after seeing
   * an open load can refuse at once with `waitForOpenLoads: false`.
   */
  after(signal: AbortSignal, options?: { waitForOpenLoads?: boolean }): Promise<CutVerdict>;
}

/**
 * The cut guard: whether a read of the transcript store at one observation (its cut) gives the
 * answer the store had at that cut, for the read's session keys. It depends on the store reader
 * alone, so any read of `transcripts.messages`, `transcripts.tool_calls` (or `transcripts.calls`)
 * or `transcripts.sessions_latest` at a cut can use it:
 *
 * ```ts
 * const guard = cutGuard(read, { observedAt, depends: { messages: true, toolCalls: true } });
 * for (const part of parts) {
 *   refuseCut(await guard.before(part.keys, signal)); // before the first statement on its hosts
 *   // ... the part's statements, with this `observedAt` ...
 * }
 * refuseCut(await guard.after(signal)); // after the last statement
 * ```
 *
 * A host refusal makes the whole read unproven: keep nothing of it. A session refusal makes that
 * session's part of it unproven; `refuseCut` throws `SessionCoverageError`, and the caller decides
 * whether it discards those sessions' rows or fails.
 *
 * With `wait`, a check that finds only open loads waits for them as `OpenLoadWait` says, and ends
 * every wait by `waitEndsAt` (on `wait.now`'s clock) as well: a read with a budget names there the
 * time by which its waits must end, so that a wait never takes the time its later work needs. A
 * wait sends a poll only where one as long as the longest host statement of this guard so far would
 * end by then, so a wait does not end a poll past its end. An end of +Infinity is no end, the same
 * as naming none; NaN and -Infinity are refused. Each poll of a wait first stops at `signal`.
 */
export function cutGuard(
  read: StoreReader,
  cut: { observedAt: number; depends: CutDependencies; wait?: OpenLoadWait; waitEndsAt?: number }
): CutGuard {
  const { observedAt, depends, wait: openWait, waitEndsAt = Number.POSITIVE_INFINITY } = cut;
  if (!Number.isSafeInteger(observedAt)) throw new RangeError("Use an integer cut observation.");
  refuseUnusableEnd(cut.waitEndsAt);
  const checked = new Map<string, HostState>();
  const keys = new Map<string, SessionKey>();
  const refused: HostRefusal[] = [];
  let waits = 0;
  let waitedMs = 0;
  // The longest host statement of this guard so far, on the wait's clock: each check's first
  // statement and each poll, of every check and every wait.
  let longestHostMs = 0;
  const verdict = (hosts: HostRefusal[], sessions: SessionRefusal[] = []): CutVerdict =>
    hosts.length === 0 && sessions.length === 0
      ? { proven: true }
      : {
          proven: false,
          hosts,
          sessions,
          ...(hosts.length > 0 && waitedMs > 0 ? { waitedMs } : {}),
        };
  const onlyOpen = (refusals: readonly HostRefusal[]) =>
    refusals.length > 0 && refusals.every(({ status }) => status === "open_load");
  const readHostsTimed = async (hosts: readonly string[], signal: AbortSignal) => {
    const from = openWait?.now() ?? 0;
    const states = await readHosts(read, hosts, observedAt, signal);
    longestHostMs = Math.max(longestHostMs, (openWait?.now() ?? 0) - from);
    return states;
  };
  const awaitCommits = async (
    states: ReadonlyMap<string, HostState>,
    signal: AbortSignal,
    endsAt: number
  ) => {
    if (openWait === undefined || waits >= openWait.waits) return null;
    const start = openWait.now();
    const aged = observedAt + openWait.cutAgeMs;
    const deadline = Math.min(aged, endsAt);
    if (deadline - longestHostMs <= start) return null;
    const pending = new Map<string, number>();
    for (const [host, state] of states)
      if (state.open && state.openBatch !== null) pending.set(host, state.openBatch);
    const loads = `load${pending.size === 1 ? "" : "s"} of ${[...pending]
      .map(([host, batch]) => `${host} (batch ${batch})`)
      .join(", ")}`;
    waits += 1;
    for (;;) {
      signal.throwIfAborted();
      // The time left to sleep before a poll that ends by the deadline.
      const left = deadline - openWait.now() - longestHostMs;
      if (left <= 0) {
        const took = openWait.now() - start;
        waitedMs += took;
        const why =
          deadline === aged
            ? `the cut is ${openWait.cutAgeMs / 60_000} minutes old`
            : "the read has no time left to wait";
        openWait.log(
          `Activity stopped waiting at the cut for the ${loads} to commit after ${Math.round(took / 1_000)} s: ${why}.`
        );
        return null;
      }
      await openWait.sleep(Math.min(openWait.intervalMs, left), signal);
      const polled = await readHostsTimed([...pending.keys()].sort(), signal);
      const committed = [...pending].every(([host, batch]) => {
        const state = polled.get(host);
        return state === undefined || !state.open || (state.openBatch ?? batch) > batch;
      });
      if (committed) {
        const took = openWait.now() - start;
        waitedMs += took;
        openWait.log(
          `Activity waited ${Math.round(took / 1_000)} s at the cut for the ${loads} to commit (wait ${waits} of ${openWait.waits}).`
        );
        return new Map([...states, ...polled]);
      }
    }
  };
  const checkHosts = async (
    given: readonly string[],
    signal: AbortSignal,
    endsAt: number = waitEndsAt
  ) => {
    const hosts = [...new Set(given)].filter((host) => !checked.has(host)).sort();
    if (hosts.length > 0) {
      const first = await readHostsTimed(hosts, signal);
      let states: ReadonlyMap<string, HostState> = first;
      let refusals = hostRefusals(first);
      while (onlyOpen(refusals)) {
        const polled = await awaitCommits(states, signal, endsAt);
        if (polled === null) break;
        states = polled;
        refusals = hostRefusals(states, first);
      }
      for (const [host, state] of states) checked.set(host, state);
      refused.push(...refusals);
    }
    return verdict([...refused]);
  };
  return {
    async before(given, signal, options) {
      refuseUnusableEnd(options?.waitEndsAt);
      for (const { host, sessionId } of given)
        keys.set(`${host}\u0000${sessionId}`, { host, sessionId });
      return checkHosts(
        given.map(({ host }) => host),
        signal,
        Math.min(waitEndsAt, options?.waitEndsAt ?? Number.POSITIVE_INFINITY)
      );
    },
    hosts: (given, signal) => checkHosts(given, signal),
    async after(signal, { waitForOpenLoads = true } = {}) {
      if (refused.length > 0) return verdict([...refused]);
      if (checked.size === 0) return verdict([]);
      let states = await readHostsTimed([...checked.keys()].sort(), signal);
      let hosts = hostRefusals(states, checked);
      while (waitForOpenLoads && onlyOpen(hosts)) {
        const polled = await awaitCommits(states, signal, waitEndsAt);
        if (polled === null) break;
        states = polled;
        hosts = hostRefusals(states, checked);
      }
      if (hosts.length > 0) return verdict(hosts);
      const sql = cutSessionsSql(depends);
      const all = [...keys.values()];
      const sessions: SessionRefusal[] = [];
      for (let start = 0; start < all.length; start += cutGuardPartKeys)
        for (const part of partsWithinFieldLimit(
          all.slice(start, start + cutGuardPartKeys),
          ({ host, sessionId }) => [host, sessionId]
        )) {
          const params: Params = {
            observedAt,
            hosts: part.map(({ host }) => host),
            sessions: part.map(({ sessionId }) => sessionId),
          };
          for await (const row of read(sql, params, decode("cut session", sessionRow), signal))
            sessions.push(row);
        }
      return verdict([], sessions);
    },
  };
}

/**
 * Refuses a wait end of NaN, which would poll with no sleep, or of -Infinity. +Infinity is no end,
 * the same as naming none.
 */
function refuseUnusableEnd(endsAt: number | undefined) {
  if (endsAt !== undefined && (Number.isNaN(endsAt) || endsAt === Number.NEGATIVE_INFINITY))
    throw new RangeError("Use a wait end that is a time, or +Infinity or none for no end.");
}

/**
 * Throws for a refused verdict: `HostCoverageError` when a host refused the read, else
 * `SessionCoverageError` with the refused sessions.
 */
export function refuseCut(verdict: CutVerdict, range?: HostCoverageRange) {
  if (verdict.proven) return;
  if (verdict.hosts.length > 0) throw new HostCoverageError(verdict.hosts, verdict.waitedMs, range);
  throw new SessionCoverageError(verdict.sessions);
}

/**
 * The guard's words for each of `asked` whose rows at the cut `verdict` does not prove, keyed by
 * `keyOf`: a host refusal leaves every session asked unproven, since the guard then checks no
 * session; a session refusal leaves that session alone unproven.
 */
export function unprovenSessions(
  verdict: CutVerdict,
  asked: readonly SessionKey[],
  keyOf: (host: string, sessionId: string) => string
): Map<string, string> {
  if (verdict.proven) return new Map();
  if (verdict.hosts.length > 0) {
    const reason = new HostCoverageError(verdict.hosts, verdict.waitedMs).message;
    return new Map(asked.map(({ host, sessionId }) => [keyOf(host, sessionId), reason]));
  }
  const reasons = Map.groupBy(verdict.sessions, ({ host, sessionId }) => keyOf(host, sessionId));
  return new Map(
    [...reasons].map(([key, rows]) => [
      key,
      `The transcript store changed this session after the cut (${rows.map(({ reason }) => reason).join(", ")}).`,
    ])
  );
}
