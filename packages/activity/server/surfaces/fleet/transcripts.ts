import type { z } from "zod";
import type { Coverage } from "../../../shared/contract";
import type { Params, StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import type { argumentKinds } from "./contract";
import type { FleetPlacement } from "./runtime";
import {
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
  metadataRow,
  metadataSql,
  type SessionRow,
  sessionRow,
  sessionsSql,
  spendRow,
  spendSql,
} from "./transcript-sql";

export { spendBucketMs } from "./transcript-sql";

export type FleetFirst = { at: number; kind: string; starter: "agent" | "scheduled" | null } | null;

export interface FleetTranscript {
  host: string;
  id: string;
  title: string | null;
  parentId: string | null;
  startedAt: number;
  endedAt: number | null;
  batch: number;
  recordReset: number;
  placementHost?: string;
  activity: { at: number; kind: string } | null;
  // Read in this refresh; undefined when the stored first event stays.
  first?: FleetFirst;
  call: {
    at: number;
    tool: string;
    firstAt: number | null;
    repeats: number | null;
    arguments: { kind: (typeof argumentKinds)[number]; fields: number };
  } | null;
  reads: { records: boolean; calls: boolean };
}

export interface FleetSpendBucket {
  host: string;
  id: string;
  bucket: number;
  usd: number;
  responses: number;
}
export interface FleetSpend {
  // Members whose window spend these buckets replace, at the batch they were read from.
  members: { host: string; id: string; batch: number }[];
  buckets: FleetSpendBucket[];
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
  spend: FleetSpend;
  // Members whose first event was read in this refresh, at the record reset it was read for.
  firsts: { host: string; id: string; recordReset: number }[];
  imports: FleetImport[];
  // Live placements whose session the store holds, but in a copy that cannot be linked to them.
  unlinked: { host: string; id: string }[];
  coverage: Coverage[];
}

export type FleetStoredNode = Pick<
  FleetTranscript,
  "title" | "parentId" | "startedAt" | "endedAt" | "batch" | "recordReset"
>;
// What the surface's own tables already hold: each member as last read (a batch of -1 when its
// details were not read yet), the batch each member was priced at, the record reset each stored first
// event was read for, and when the store was read for that preparation.
export interface FleetStored {
  nodes: ReadonlyMap<string, FleetStoredNode>;
  priced: ReadonlyMap<string, number>;
  firsts: ReadonlyMap<string, number>;
  since: number | null;
}
export const nothingStored: FleetStored = {
  nodes: new Map(),
  priced: new Map(),
  firsts: new Map(),
  since: null,
};
const unread = -1;

interface Identity {
  host: string;
  id: string;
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

// Runs `work` on each item, at most `limit` at a time, and returns the results in item order.
async function inParallel<T, R>(items: T[], limit: number, work: (item: T) => Promise<R>) {
  const results: R[] = new Array(items.length);
  let next = 0;
  async function worker() {
    while (next < items.length) {
      const index = next++;
      results[index] = await work(items[index] as T);
    }
  }
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, worker));
  return results;
}

// The same rule as the writer's: the parent on the child's own host, else the only copy.
function pickParent<T extends Identity>(child: Identity, copies: readonly T[] | undefined) {
  if (!copies?.length) return undefined;
  return (
    copies.find(({ host }) => host === child.host) ?? (copies.length === 1 ? copies[0] : undefined)
  );
}

function firstEvent(row: z.infer<typeof firstRow>): FleetFirst {
  if (row.firstAt === null) return null;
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
const membersPerRead = 1_500;
const parentsPerRead = 3_000;
const walkReads = 4;
const firstPartMs = 15_000;

// Details, prices and first events are read for members whose stored copy is missing or older, live
// sessions first, then the newest. Reading stops at `fillUntil`; what is left is read by later refreshes.
export async function readFleetTranscripts(
  store: StoreReader,
  cut: ReadCut,
  live: FleetPlacement[],
  signal: AbortSignal,
  { stored = nothingStored, fillUntil = Number.POSITIVE_INFINITY } = {}
): Promise<FleetTranscripts> {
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
  function admit(
    row: Omit<FleetTranscript, "activity" | "first" | "call" | "reads" | "recordReset">
  ) {
    const k = sessionKey(row);
    if (!sessions.has(k))
      sessions.set(k, {
        ...row,
        recordReset: 0,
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
      const { host, title, parentId, startedAt, endedAt, batch } = row;
      admit({
        host,
        id,
        title,
        parentId,
        startedAt,
        endedAt,
        batch,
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
        const { host, id, title, parentId, startedAt, endedAt, batch } = parent;
        admit({ host, id, title, parentId, startedAt, endedAt, batch });
        next.push(parent);
      }
    }
    frontier = next;
  }
  const seeds = [
    ...new Set([...parentOf.keys()].map((k) => (JSON.parse(k) as [string, string])[1])),
  ];

  // Every recorded descendant, one level at a time, while the live sessions' records and calls are
  // read. A failed walk fails the step, so the page keeps its last good trees.
  const coverage: Coverage[] = [];
  const partialHosts = new Set<string>();
  const walked = new Map<string, { host: string; id: string; parentId: string }>();
  async function walk() {
    let level = seeds;
    const reached = new Set(seeds);
    for (let depth = 0; level.length; depth++) {
      const next: string[] = [];
      const parts = await inParallel([...chunks(level, parentsPerRead)], walkReads, (parents) =>
        Array.fromAsync(read(childrenSql, { parents }, childRow, "child"))
      );
      for (const row of parts.flat()) {
        if (depth === maxTreeDepth) {
          next.push(row.id);
          continue;
        }
        walked.set(sessionKey(row), row);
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
  await Promise.all([
    walk(),
    ...[...chunks(liveFiles, 32)].flatMap((batch) => {
      const params = { files: batch.map(({ host, id, path }) => [host, id, path]) };
      return [records(batch, params), calls(batch, params)];
    }),
  ]);
  const changed =
    stored.since === null
      ? null
      : new Set(
          (
            await Array.fromAsync(
              read(changedSql, { since: stored.since }, changedRow, "changed session")
            )
          ).map(sessionKey)
        );
  // A member keeps its stored details unless an import since that preparation touched it.
  for (const row of walked.values()) {
    const node = stored.nodes.get(sessionKey(row));
    admit(
      node
        ? { host: row.host, id: row.id, ...node, parentId: row.parentId }
        : {
            host: row.host,
            id: row.id,
            title: null,
            parentId: row.parentId,
            startedAt: 0,
            endedAt: null,
            batch: unread,
          }
    );
  }
  for (const session of sessions.values()) {
    const key = sessionKey(session);
    const node = stored.nodes.get(key);
    const current =
      changed !== null && node !== undefined && node.batch !== unread && !changed.has(key);
    Object.assign(
      session,
      current
        ? { batch: node.batch, recordReset: node.recordReset }
        : { batch: unread, recordReset: unread }
    );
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

  // Live sessions first, then sessions still writing, then the most recently ended.
  const liveKeys = new Set(liveFiles.map(sessionKey));
  const byRecency = (wanted: (session: FleetTranscript) => boolean) =>
    [...sessions.values()]
      .filter(wanted)
      .sort(
        (a, b) =>
          Number(liveKeys.has(sessionKey(b))) - Number(liveKeys.has(sessionKey(a))) ||
          (b.endedAt ?? Number.POSITIVE_INFINITY) - (a.endedAt ?? Number.POSITIVE_INFINITY)
      );
  // Each part is written only when its read finished. A part that failed or was not reached in time
  // stays as stored, and the page counts those members as not read yet. A part starts only when a
  // part as slow as the slowest so far would end by `fillUntil`.
  async function fill<T>(
    wanted: FleetTranscript[],
    readPart: (part: FleetTranscript[]) => Promise<T[]>,
    name: string,
    parallel = 1
  ) {
    const parts = [...chunks(wanted, membersPerRead)];
    const done: { part: FleetTranscript[]; rows: T[] }[] = [];
    let left = wanted.length;
    // Until a part has finished, it is taken to be as slow as the slowest part measured in production.
    let slowest = firstPartMs;
    let measured = false;
    let next = 0;
    let stopped = false;
    async function worker() {
      while (!stopped && next < parts.length) {
        const started = Date.now();
        if (started + slowest >= fillUntil) {
          stopped = true;
          return;
        }
        const part = parts[next++] as FleetTranscript[];
        try {
          done.push({ part, rows: await readPart(part) });
          left -= part.length;
        } catch {
          signal.throwIfAborted();
          stopped = true;
          return;
        }
        const took = Date.now() - started;
        slowest = measured ? Math.max(slowest, took) : took;
        measured = true;
      }
    }
    await Promise.all(Array.from({ length: Math.min(parallel, parts.length) }, worker));
    if (left > 0)
      coverage.push({
        source: name,
        host: null,
        through: null,
        state: "partial",
        detail: `${left} of ${wanted.length} sessions are read by a later refresh.`,
      });
    return done;
  }
  const list = (part: FleetTranscript[]) => ({ members: part.map(({ host, id }) => [host, id]) });
  const detailed = await fill(
    byRecency((session) => session.batch === unread),
    async (part) => Array.fromAsync(read(metadataSql, list(part), metadataRow, "member")),
    "Fleet launch tree members",
    walkReads
  );
  for (const { rows } of detailed)
    for (const row of rows) {
      const session = sessions.get(sessionKey(row));
      if (!session) continue;
      const { title, parentId, startedAt, endedAt, batch, recordReset } = row;
      // A live session keeps the copy its placement linked; the details add its batches.
      Object.assign(
        session,
        liveKeys.has(sessionKey(row))
          ? { batch, recordReset }
          : { title, parentId, startedAt, endedAt, batch, recordReset }
      );
    }
  const known = byRecency((session) => session.batch !== unread);
  const [priced, firstRead] = await Promise.all([
    fill(
      known.filter((session) => stored.priced.get(sessionKey(session)) !== session.batch),
      async (part) => Array.fromAsync(read(spendSql, list(part), spendRow, "spend")),
      "Fleet recorded spend"
    ),
    fill(
      known.filter((session) => stored.firsts.get(sessionKey(session)) !== session.recordReset),
      async (part) => Array.fromAsync(read(firstsSql, list(part), firstRow, "first event")),
      "Fleet first events"
    ),
  ]);
  const spend: FleetSpend = {
    members: priced.flatMap(({ part }) => part.map(({ host, id, batch }) => ({ host, id, batch }))),
    buckets: priced.flatMap(({ rows }) => rows.filter((row) => sessions.has(sessionKey(row)))),
  };
  const firsts: FleetTranscripts["firsts"] = [];
  for (const { part, rows } of firstRead) {
    for (const session of part) {
      session.first = null;
      firsts.push({ host: session.host, id: session.id, recordReset: session.recordReset });
    }
    for (const row of rows) {
      const session = sessions.get(sessionKey(row));
      if (session && (row.firstAt === null || row.firstAt < cut.to))
        session.first = firstEvent(row);
    }
  }

  const hosts = new Set([...sessions.values()].map(({ host }) => host));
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
  return { sessions: [...sessions.values()], spend, firsts, imports, unlinked, coverage };
}
