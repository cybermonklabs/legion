import type { z } from "zod";
import type { Coverage } from "../../../shared/contract";
import type { Params, StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import type { argumentKinds } from "./contract";
import type { FleetPlacement } from "./runtime";
import {
  type ChildRow,
  callRow,
  callsSql,
  changedRow,
  changedSql,
  childRow,
  childrenSql,
  eventRow,
  eventsSql,
  firstRow,
  firstsSql,
  importRow,
  importsSql,
  maxTreeDepth,
  type SessionRow,
  sessionRow,
  sessionsSql,
  spendBucketMs,
  spendRow,
  spendSql,
} from "./transcript-sql";

export { spendBucketMs } from "./transcript-sql";

// A first record; `at` is null when the record has no time.
export type FleetFirst = {
  at: number | null;
  kind: string;
  starter: "agent" | "scheduled" | null;
} | null;

export interface FleetTranscript {
  host: string;
  id: string;
  title: string | null;
  parentId: string | null;
  startedAt: number;
  endedAt: number | null;
  placementHost?: string;
  activity: { at: number; kind: string } | null;
  call: {
    at: number;
    tool: string;
    firstAt: number | null;
    repeats: number | null;
    arguments: { kind: (typeof argumentKinds)[number]; fields: number };
  } | null;
  reads: { records: boolean; calls: boolean };
}

interface Identity {
  host: string;
  id: string;
}
export interface FleetSpendBucket extends Identity {
  bucket: number;
  usd: number;
  responses: number;
}
// Prices read in this refresh: the buckets from `from` to `to` of the listed members, or of every
// member when `members` is null, replace what is stored for that range.
export interface FleetPriceRead {
  members: Identity[] | null;
  from: number;
  to: number;
  buckets: FleetSpendBucket[];
}
// First records read in this refresh. A listed member with no row has no first record in the store;
// a row with a null event has one with no time.
export interface FleetFirstRead {
  members: Identity[];
  rows: (Identity & { first: FleetFirst })[];
}
// How far the stored facts reach: every member's prices from `pricesFrom` to the cut's end, and the
// first record of every member that started at or after `firstsFrom`.
export interface FleetProgress {
  pricesFrom: number;
  firstsFrom: number;
}
// An import can hold a file only up to some time before it starts, and the store keeps no read point
// for a file: the newest record is how far the data shows that the host was read.
export interface FleetImport {
  host: string;
  importStarted: number;
  newestRecord: number | null;
}
export interface FleetTranscripts {
  sessions: FleetTranscript[];
  // True when no stored price or first record can be kept: a first fill, or more changes than one
  // refresh reads. The reads below then start over.
  restart: boolean;
  prices: FleetPriceRead[];
  firsts: FleetFirstRead[];
  progress: FleetProgress;
  imports: FleetImport[];
  // Live placements whose session the store holds, but in a copy that cannot be linked to them.
  unlinked: Identity[];
  coverage: Coverage[];
}

// What the surface's tables hold, true as of `since`, when the store was read for the last kept
// preparation: the members and how far their facts reach.
export interface FleetStored {
  members: ReadonlySet<string>;
  progress: FleetProgress;
  since: number;
}

export const sessionKey = ({ host, id }: Identity) => JSON.stringify([host, id]);

export class FleetStoreRowError extends Error {
  constructor(readonly statement: string) {
    super(`The activity store returned an invalid Fleet ${statement} row.`);
    this.name = "FleetStoreRowError";
  }
}

function* chunks<T>(items: Iterable<T>, size: number) {
  let batch: T[] = [];
  for (const item of items) {
    batch.push(item);
    if (batch.length === size) {
      yield batch;
      batch = [];
    }
  }
  if (batch.length) yield batch;
}

// Runs `work` on each item, at most `limit` at a time, and returns the results in item order. Once
// `stop` says so, no further item starts, and the result is null.
async function inParallel<T, R>(
  items: T[],
  limit: number,
  work: (item: T) => Promise<R>,
  stop: () => boolean = () => false
): Promise<R[] | null> {
  const results: R[] = new Array(items.length);
  let next = 0;
  let stopped = false;
  async function worker() {
    while (next < items.length && !stopped) {
      if (stop()) {
        stopped = true;
        return;
      }
      const index = next++;
      results[index] = await work(items[index] as T);
    }
  }
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, worker));
  return stopped ? null : results;
}

// The same rule as the writer's: the parent on the child's own host, else the only copy.
function pickParent<T extends Identity>(child: Identity, copies: readonly T[] | undefined) {
  if (!copies?.length) return undefined;
  return (
    copies.find(({ host }) => host === child.host) ?? (copies.length === 1 ? copies[0] : undefined)
  );
}

function firstEvent(row: z.infer<typeof firstRow>): FleetFirst {
  const starter =
    row.firstKind !== "user"
      ? null
      : row.firstRole === "user:agent"
        ? "agent"
        : row.firstRole === "user:scheduled"
          ? "scheduled"
          : null;
  return { at: row.firstAt, kind: row.firstKind, starter };
}

// About 60 bytes a member, or 40 bytes a parent, keeps one read's parameter under the store's
// 128 KiB form field limit.
export const membersPerRead = 1_500;
const parentsPerRead = 3_000;
export const parallelReads = 4;
// A first-record read scans each member's whole file, so fewer run at once.
const firstReads = 2;
// More members than this, new or changed since the last kept preparation, are read again with the
// backlog instead of in one refresh.
export const changeLimit = 15_000;
// Until a read again has finished, one is taken to be as slow as this.
const firstPartMs = 15_000;

const dayMs = 24 * 3_600_000;
// Stored prices reach from the start of a UTC hour, and every price read covers whole hours and
// replaces exactly those, so no five-minute bucket is ever half read.
export const hourMs = 3_600_000;
export const hourStart = (at: number) => Math.floor(at / hourMs) * hourMs;
export const hourEnd = (at: number) => Math.ceil(at / hourMs) * hourMs;

export type FleetMember = Pick<FleetTranscript, "host" | "id" | "startedAt">;
interface DayState {
  cut: ReadCut;
  members: FleetMember[];
  progress: FleetProgress;
  // Members whose first record this refresh already read.
  firstsRead: ReadonlySet<string>;
  // Once true, no further read starts and the day is not kept.
  late: () => boolean;
}
interface DayReads {
  prices: (part: Identity[], from: number, to: number) => Promise<FleetSpendBucket[]>;
  firsts: (part: Identity[]) => Promise<FleetFirstRead["rows"]>;
}

// Prepares the newest UTC day of the backlog: every member's prices for the part of the day that the
// stored prices do not reach yet, and the first record of each member started that day that is not
// read yet; the day that holds the window's start also reads every older member's first record, so
// prices and first records complete together. Returns null when nothing is left, or when a read did
// not start in time.
export async function readDay(
  { cut, members, progress, firstsRead, late }: DayState,
  reads: DayReads
): Promise<{ prices?: FleetPriceRead; firsts?: FleetFirstRead; progress: FleetProgress } | null> {
  const unread = members
    .filter(
      (member) => member.startedAt < progress.firstsFrom && !firstsRead.has(sessionKey(member))
    )
    .sort((a, b) => b.startedAt - a.startedAt);
  const pricesTop = progress.pricesFrom > cut.from ? progress.pricesFrom : null;
  const firstsTop = unread[0] ? Math.min(progress.firstsFrom, unread[0].startedAt + 1) : null;
  if (pricesTop === null && firstsTop === null) {
    return progress.firstsFrom > 0 ? { progress: { ...progress, firstsFrom: 0 } } : null;
  }
  const top = Math.max(pricesTop ?? -Infinity, firstsTop ?? -Infinity);
  const day = Math.floor((top - 1) / dayMs) * dayMs;
  const from = Math.max(day, hourStart(cut.from));
  const priceTo = pricesTop === null ? null : Math.min(day + dayMs, pricesTop);
  const last = from <= hourStart(cut.from);
  const started = last ? unread : unread.filter(({ startedAt }) => startedAt >= day);
  const [priced, firstRows] = await Promise.all([
    priceTo !== null && from < priceTo
      ? inParallel(
          [...chunks(members, membersPerRead)],
          parallelReads,
          (part) => reads.prices(part, from, priceTo),
          late
        )
      : Promise.resolve([]),
    inParallel([...chunks(started, membersPerRead)], firstReads, reads.firsts, late),
  ]);
  if (!priced || !firstRows) return null;
  const rest = unread.length > started.length;
  return {
    ...(priceTo !== null && from < priceTo
      ? { prices: { members: null, from, to: priceTo, buckets: priced.flat() } }
      : {}),
    ...(started.length ? { firsts: { members: started, rows: firstRows.flat() } } : {}),
    progress: {
      pricesFrom: priceTo !== null && from < priceTo ? from : progress.pricesFrom,
      firstsFrom: rest ? Math.min(progress.firstsFrom, day) : 0,
    },
  };
}

function storeReads(store: StoreReader, cut: ReadCut, signal: AbortSignal) {
  const observedAt = cut.observedAt ?? cut.to;
  if (
    ![cut.from, cut.to, observedAt].every(Number.isSafeInteger) ||
    cut.from >= cut.to ||
    cut.to > observedAt
  )
    throw new RangeError("Invalid Fleet transcript cut.");
  signal.throwIfAborted();
  const read = <S extends z.ZodType>(sql: string, params: Params, schema: S, source: string) =>
    store(
      sql,
      { from: cut.from, to: cut.to, observedAt, ...params },
      (raw) => {
        const row = schema.safeParse(raw);
        if (!row.success) throw new FleetStoreRowError(source);
        return row.data as z.infer<S>;
      },
      signal
    );
  const list = (part: Identity[]) => ({ members: part.map(({ host, id }) => [host, id]) });
  const prices = async (part: Identity[], from: number, to: number) =>
    Array.fromAsync(read(spendSql, { ...list(part), from, to }, spendRow, "spend"));
  const firsts = async (part: Identity[]) => {
    const rows: FleetFirstRead["rows"] = [];
    for await (const row of read(firstsSql, list(part), firstRow, "first event"))
      if (row.firstAt === null || row.firstAt < cut.to)
        rows.push({ ...row, first: firstEvent(row) });
    return rows;
  };
  return { observedAt, read, prices, firsts };
}

// One part of the history fill, for the writer's wait between refreshes: the newest UTC day the
// stored prices and first records do not reach yet.
export async function readHistoryDay(
  store: StoreReader,
  cut: ReadCut,
  members: FleetMember[],
  progress: FleetProgress,
  firstsRead: ReadonlySet<string>,
  signal: AbortSignal,
  until: number
) {
  const { prices, firsts } = storeReads(store, cut, signal);
  return readDay(
    { cut, members, progress, firstsRead, late: () => Date.now() >= until },
    { prices, firsts }
  );
}

// Reads the live sessions, their ancestors and every recorded descendant, and what changed since
// the last kept preparation: members new to the walk or changed are read again over the range the
// stored facts reach. Older data is read by `readHistoryDay`, one day at a time.
export async function readFleetTranscripts(
  store: StoreReader,
  cut: ReadCut,
  live: FleetPlacement[],
  signal: AbortSignal,
  { stored = null as FleetStored | null, fillUntil = Number.POSITIVE_INFINITY } = {}
): Promise<FleetTranscripts> {
  const { observedAt, read, prices: priceRead, firsts: firstRead } = storeReads(store, cut, signal);

  const liveById = new Map<string, Map<string, FleetPlacement>>();
  for (const placement of live) {
    if (placement.registration === "none") continue;
    const placements = liveById.get(placement.id) ?? new Map<string, FleetPlacement>();
    placements.set(placement.host, placement);
    liveById.set(placement.id, placements);
  }
  const sessions = new Map<string, FleetTranscript>();
  const liveFiles: SessionRow[] = [];
  // A pod's transcript is imported under another host. It belongs to the pod when its last machine
  // entry names the pod, or when it is the only copy of that session id in the store.
  function podFor(row: SessionRow, copies: number) {
    if (row.machine !== null && row.machine !== row.host) {
      const pod = liveById.get(row.id)?.get(row.machine);
      return pod?.kind === "pod" &&
        (pod.startedAt === null || row.endedAt === null || row.endedAt >= pod.startedAt)
        ? pod.host
        : undefined;
    }
    if (copies !== 1) return undefined;
    const pods = [...(liveById.get(row.id)?.values() ?? [])].filter(({ kind }) => kind === "pod");
    return pods.length === 1 ? pods[0]?.host : undefined;
  }
  function admit(row: Omit<FleetTranscript, "activity" | "call" | "reads">) {
    const k = sessionKey(row);
    if (!sessions.has(k))
      sessions.set(k, {
        ...row,
        activity: null,
        call: null,
        reads: { records: true, calls: true },
      });
    return sessions.get(k) as FleetTranscript;
  }

  const byId = new Map<string, SessionRow[]>();
  async function lookup(ids: Iterable<string>) {
    for (const batch of chunks(
      [...new Set(ids)].filter((id) => !byId.has(id)),
      2_000
    )) {
      for (const id of batch) byId.set(id, []);
      for await (const row of read(sessionsSql, { ids: batch }, sessionRow, "session"))
        byId.get(row.id)?.push(row);
    }
  }
  await lookup(liveById.keys());
  const unlinked: Identity[] = [];
  const parentOf = new Map<string, string | null>();
  let frontier: SessionRow[] = [];
  for (const [id, placements] of liveById) {
    const rows = byId.get(id) ?? [];
    const linked = new Set<string>();
    for (const row of rows) {
      const placementHost = placements.has(row.host) ? undefined : podFor(row, rows.length);
      if (!placements.has(row.host) && placementHost === undefined) continue;
      linked.add(placementHost ?? row.host);
      const { host, title, parentId, startedAt, endedAt } = row;
      admit({
        host,
        id,
        title,
        parentId,
        startedAt,
        endedAt,
        ...(placementHost ? { placementHost } : {}),
      });
      liveFiles.push(row);
      frontier.push(row);
    }
    if (rows.length)
      for (const host of placements.keys()) if (!linked.has(host)) unlinked.push({ host, id });
  }
  while (frontier.length) {
    await lookup(frontier.flatMap(({ parentId }) => (parentId === null ? [] : [parentId])));
    const next: SessionRow[] = [];
    for (const row of frontier) {
      const k = sessionKey(row);
      if (parentOf.has(k)) continue;
      const parent = row.parentId === null ? undefined : pickParent(row, byId.get(row.parentId));
      parentOf.set(k, parent ? sessionKey(parent) : null);
      if (parent && !sessions.has(sessionKey(parent))) {
        const { host, id, title, parentId, startedAt, endedAt } = parent;
        admit({ host, id, title, parentId, startedAt, endedAt });
        next.push(parent);
      }
    }
    frontier = next;
  }
  const seeds = [
    ...new Set([...parentOf.keys()].map((k) => (JSON.parse(k) as [string, string])[1])),
  ];

  // Every recorded descendant down to `maxTreeDepth` levels, one level at a time, while the live
  // sessions' records and calls are read. A failed walk fails the step, so the page keeps its last
  // good trees.
  const coverage: Coverage[] = [];
  const partialHosts = new Set<string>();
  const walked: ChildRow[] = [];
  async function walk() {
    let level = seeds;
    const reached = new Set(seeds);
    for (let depth = 0; level.length; depth++) {
      const next: string[] = [];
      const parts = await inParallel([...chunks(level, parentsPerRead)], parallelReads, (parents) =>
        Array.fromAsync(read(childrenSql, { parents }, childRow, "child"))
      );
      for (const row of (parts ?? []).flat()) {
        if (depth === maxTreeDepth) {
          next.push(row.id);
          continue;
        }
        walked.push(row);
        if (!reached.has(row.id)) {
          reached.add(row.id);
          next.push(row.id);
        }
      }
      if (depth === maxTreeDepth) {
        if (next.length)
          coverage.push({
            source: "Fleet launch trees",
            host: null,
            through: null,
            state: "partial",
            detail: `A launch tree is deeper than ${maxTreeDepth} levels; members below that are not shown.`,
          });
        return;
      }
      level = next;
    }
  }
  async function records(batch: SessionRow[], params: Params) {
    try {
      for await (const row of read(eventsSql, params, eventRow, "event")) {
        const session = sessions.get(sessionKey(row));
        if (!session) continue;
        if (row.activityAt !== null && row.activityAt < cut.to && row.activityKind !== null)
          session.activity = { at: row.activityAt, kind: row.activityKind };
        if (row.untimedActivity > 0) {
          partialHosts.add(row.host);
          if (session.activity === null) session.reads = { ...session.reads, records: false };
        }
      }
    } catch {
      signal.throwIfAborted();
      for (const row of batch) {
        const session = sessions.get(sessionKey(row));
        if (session)
          Object.assign(session, { activity: null, reads: { ...session.reads, records: false } });
        partialHosts.add(row.host);
      }
    }
  }
  async function calls(batch: SessionRow[], params: Params) {
    try {
      for await (const row of read(callsSql, params, callRow, "call")) {
        const session = sessions.get(sessionKey(row));
        if (!session || row.at >= cut.to) continue;
        session.call = {
          at: row.at,
          tool: row.tool,
          firstAt: row.firstAt,
          repeats: row.repeats,
          arguments: { kind: row.argumentKind, fields: row.fields },
        };
      }
    } catch {
      signal.throwIfAborted();
      for (const row of batch) {
        const session = sessions.get(sessionKey(row));
        if (session)
          Object.assign(session, { call: null, reads: { ...session.reads, calls: false } });
        partialHosts.add(row.host);
      }
    }
  }

  await Promise.all([
    walk(),
    ...[...chunks(liveFiles, 32)].flatMap((batch) => {
      const params = { files: batch.map(({ host, id, path }) => [host, id, path]) };
      return [records(batch, params), calls(batch, params)];
    }),
  ]);
  for (const { host, id, parentId, title, startedAt, endedAt } of walked)
    admit({ host, id, parentId, title, startedAt, endedAt });
  const members = [...sessions.values()];

  // Members new to the walk or changed since the last kept preparation are read again in full, and
  // so are the live sessions. A first fill, or more changes than one refresh reads, starts the
  // backlog over from the cut's end.
  const liveKeys = new Set(liveFiles.map(sessionKey));
  let progress: FleetProgress = { pricesFrom: hourEnd(cut.to), firstsFrom: cut.to };
  let restart = true;
  let again = members.filter((member) => liveKeys.has(sessionKey(member)));
  if (stored) {
    const changed = new Set(
      (
        await Array.fromAsync(
          read(changedSql, { since: stored.since }, changedRow, "changed session")
        )
      ).map(sessionKey)
    );
    const touched = members.filter((member) => {
      const key = sessionKey(member);
      return liveKeys.has(key) || changed.has(key) || !stored.members.has(key);
    });
    if (touched.length <= changeLimit) {
      progress = { ...stored.progress };
      restart = false;
      again = touched;
    }
  }
  const prices: FleetPriceRead[] = [];
  const firsts: FleetFirstRead[] = [];
  if (again.length) {
    // A member read again replaces its prices from the stored reach to the end of the cut's hour;
    // with no stored prices yet, the history fill reads them with every member's. A part starts
    // only when one as slow as the slowest so far ends by `fillUntil`.
    const from = hourStart(Math.max(progress.pricesFrom, cut.from));
    const to = hourEnd(cut.to);
    let slowest = firstPartMs;
    let measured = false;
    const timed = async <T>(work: Promise<T>) => {
      const started = Date.now();
      const out = await work;
      const took = Date.now() - started;
      slowest = measured ? Math.max(slowest, took) : took;
      measured = true;
      return out;
    };
    const late = () => Date.now() + slowest >= fillUntil;
    const [priced, firstRows] = await Promise.all([
      from < to
        ? inParallel(
            [...chunks(again, membersPerRead)],
            parallelReads,
            (part) => timed(priceRead(part, from, to)),
            late
          )
        : Promise.resolve([]),
      inParallel(
        [...chunks(again, membersPerRead)],
        firstReads,
        (part) => timed(firstRead(part)),
        late
      ),
    ]);
    if (priced && firstRows) {
      if (from < to) prices.push({ members: again, from, to, buckets: priced.flat() });
      firsts.push({ members: again, rows: firstRows.flat() });
    } else {
      // The changes do not fit this refresh: every stored fact starts over, and the history fill
      // reads them in the wait, so a missed refresh cannot leave the next one too much to read.
      restart = true;
      progress = { pricesFrom: hourEnd(cut.to), firstsFrom: cut.to };
    }
  }

  // How far prices and first records reach is the core's checkpoint to say ("complete from"): the
  // history step moves it, and a coverage entry written here would outlive that.

  const hosts = new Set(members.map(({ host }) => host));
  const imports: FleetImport[] = [];
  for (const batch of chunks(hosts, 200)) {
    for await (const row of read(importsSql, { hosts: batch }, importRow, "import")) {
      if (hosts.has(row.host) && row.through < observedAt)
        imports.push({
          host: row.host,
          importStarted: row.through,
          newestRecord: row.newestRecord,
        });
    }
  }
  for (const host of hosts) {
    const newest = imports.find((entry) => entry.host === host)?.newestRecord ?? null;
    coverage.push({
      source: "Fleet transcript imports",
      host,
      through: newest === null ? null : new Date(newest).toISOString(),
      state: newest === null ? "unknown" : "partial",
      detail:
        newest === null
          ? "No imported record from this host before this observation."
          : "Newest record imported from this host. A session can have newer records that are not imported yet.",
    });
  }
  for (const host of partialHosts)
    coverage.push({
      source: "Fleet transcript activity",
      host,
      through: null,
      state: "partial",
      detail: "Some transcript activity could not be read or had no event time.",
    });
  signal.throwIfAborted();
  return { sessions: members, restart, prices, firsts, progress, imports, unlinked, coverage };
}
