import type { z } from "zod";
import type { Coverage } from "../../../shared/contract";
import type { Params, StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import type { argumentKinds } from "./contract";
import type { FleetPlacement } from "./runtime";
import {
  callRow,
  callsSql,
  eventRow,
  eventsSql,
  firstRow,
  firstsSql,
  importRow,
  importsSql,
  maxTreeDepth,
  memberRow,
  membersSql,
  type SessionRow,
  sessionRow,
  sessionsSql,
  spendRow,
  spendSql,
} from "./transcript-sql";

export { spendBucketMs } from "./transcript-sql";

export interface FleetTranscript {
  host: string;
  id: string;
  title: string | null;
  parentId: string | null;
  startedAt: number;
  endedAt: number | null;
  batch: number;
  placementHost?: string;
  activity: { at: number; kind: string } | null;
  first: { at: number; kind: string; starter: "agent" | "scheduled" | null } | null;
  call: {
    at: number;
    tool: string;
    firstAt: number | null;
    repeats: number | null;
    arguments: { kind: (typeof argumentKinds)[number]; fields: number };
  } | null;
  // False when the read of this live session's records or calls failed.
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
  pass: "full" | "delta";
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
  spend: FleetSpend | null;
  imports: FleetImport[];
  // Live placements whose session the store holds, but in a copy that cannot be linked to them.
  unlinked: { host: string; id: string }[];
  coverage: Coverage[];
}

interface Identity {
  host: string;
  id: string;
}
const sessionKey = ({ host, id }: Identity) => JSON.stringify([host, id]);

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

// The same rule as the writer's: the parent on the child's own host, else the only copy.
function pickParent<T extends Identity>(child: Identity, copies: readonly T[] | undefined) {
  if (!copies?.length) return undefined;
  return (
    copies.find(({ host }) => host === child.host) ?? (copies.length === 1 ? copies[0] : undefined)
  );
}

function firstEvent(row: z.infer<typeof firstRow>): FleetTranscript["first"] {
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

// A full pass rebuilds every member's spend. Between passes, only members a new batch touched change.
export function spendPass({ previous, observedAt, to }: ReadCut): FleetSpend["pass"] {
  const now = observedAt ?? to;
  return previous === null || Math.floor(previous / 3_600_000) !== Math.floor(now / 3_600_000)
    ? "full"
    : "delta";
}

// About 60 bytes a member keeps one read's parameter under the store's 128 KiB form field limit.
const membersPerSpendRead = 1_500;

export async function readFleetTranscripts(
  store: StoreReader,
  cut: ReadCut,
  live: FleetPlacement[],
  signal: AbortSignal
): Promise<FleetTranscripts> {
  const observedAt = cut.observedAt ?? cut.to;
  if (
    ![cut.from, cut.to, observedAt].every(Number.isSafeInteger) ||
    cut.from >= cut.to ||
    cut.to > observedAt
  )
    throw new RangeError("Invalid Fleet transcript cut.");
  signal.throwIfAborted();
  const read = <S extends z.ZodType>(
    sql: string,
    params: Params,
    schema: S,
    source: string,
    seconds?: number
  ) =>
    store(
      sql,
      { from: cut.from, to: cut.to, observedAt, ...params },
      (raw) => {
        const row = schema.safeParse(raw);
        if (!row.success)
          throw new Error(`The activity store returned an invalid Fleet ${source} row.`);
        return row.data as z.infer<S>;
      },
      signal,
      seconds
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
  function admit(row: Omit<FleetTranscript, "activity" | "first" | "call" | "reads">) {
    const k = sessionKey(row);
    if (!sessions.has(k))
      sessions.set(k, {
        ...row,
        activity: null,
        first: null,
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
  const rootOf = (start: string) => {
    const seen = new Set<string>([start]);
    let current = start;
    for (
      let parent = parentOf.get(current);
      parent && !seen.has(parent);
      parent = parentOf.get(current)
    ) {
      seen.add(parent);
      current = parent;
    }
    return sessions.get(current)?.id ?? (JSON.parse(current) as [string, string])[1];
  };
  const rootById = new Map<string, string>();
  for (const k of parentOf.keys()) {
    const id = (JSON.parse(k) as [string, string])[1];
    if (!rootById.has(id)) rootById.set(id, rootOf(k));
  }
  const seeds = [...rootById.keys()];
  const roots = seeds.map((id) => rootById.get(id) as string);
  const pass = spendPass(cut);
  const since = pass === "full" ? 0 : (cut.previous ?? 0);

  // A member that ended before the window stays only as the way to a descendant inside it.
  const coverage: Coverage[] = [];
  const changed: FleetSpend["members"] = [];
  const priceable: Identity[] = [];
  if (seeds.length) {
    const rows: z.infer<typeof memberRow>[] = [];
    for await (const row of read(membersSql, { seeds, roots, since }, memberRow, "member", 60))
      rows.push(row);
    const membersById = Map.groupBy(rows, ({ id }) => id);
    const keep = new Set<string>();
    for (const row of rows) {
      if (!row.inWindow) continue;
      for (
        let member: z.infer<typeof memberRow> | undefined = row;
        member && !keep.has(sessionKey(member));
        member =
          member.parentId === null
            ? undefined
            : pickParent(member, membersById.get(member.parentId))
      )
        keep.add(sessionKey(member));
    }
    for (const row of rows) {
      if (!keep.has(sessionKey(row)) && !sessions.has(sessionKey(row))) continue;
      const { host, id, title, parentId, startedAt, endedAt, batch } = row;
      // The member read's batch counts resets, so prepared prices match it even for a live session.
      admit({ host, id, title, parentId, startedAt, endedAt, batch }).batch = batch;
      if (row.changed) {
        changed.push({ host, id, batch });
        if (row.inWindow) priceable.push({ host, id });
      }
    }
    if (rows.some(({ capped }) => capped))
      coverage.push({
        source: "Fleet launch trees",
        host: null,
        through: null,
        state: "partial",
        detail: `A launch tree is deeper than ${maxTreeDepth} levels; members below that are not shown.`,
      });
    for await (const row of read(firstsSql, { seeds, roots, since }, firstRow, "first event", 60)) {
      const session = sessions.get(sessionKey(row));
      if (session && (row.firstAt === null || row.firstAt < cut.to))
        session.first = firstEvent(row);
    }
  }

  const partialHosts = new Set<string>();
  for (const batch of chunks(liveFiles, 32)) {
    const params = { files: batch.map(({ host, id, path }) => [host, id, path]) };
    try {
      for await (const row of read(eventsSql, params, eventRow, "event", 60)) {
        const session = sessions.get(sessionKey(row));
        if (!session) continue;
        if (row.activityAt !== null && row.activityAt < cut.to && row.activityKind !== null)
          session.activity = { at: row.activityAt, kind: row.activityKind };
        if (row.untimedActivity > 0) partialHosts.add(row.host);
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
    try {
      for await (const row of read(callsSql, params, callRow, "call", 60)) {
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

  let spend: FleetSpend | null = null;
  if (changed.length === 0) spend = { pass, members: [], buckets: [] };
  else {
    try {
      const buckets: FleetSpendBucket[] = [];
      for (const batch of chunks(priceable, membersPerSpendRead)) {
        const members = batch.map(({ host, id }) => [host, id]);
        for await (const row of read(spendSql, { members }, spendRow, "spend", 120)) {
          if (sessions.has(sessionKey(row))) buckets.push(row);
        }
      }
      spend = { pass, members: changed, buckets };
    } catch {
      signal.throwIfAborted();
      coverage.push({
        source: "Fleet recorded spend",
        host: null,
        through: null,
        state: "partial",
        detail:
          "The recorded price read failed. Sessions read before this refresh keep their earlier estimate.",
      });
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
  return { sessions: [...sessions.values()], spend, imports, unlinked, coverage };
}
