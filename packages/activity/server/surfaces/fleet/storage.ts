import type { Database } from "bun:sqlite";
import type { Migration, PartialWrite, RefreshStep, WriteGeneration } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import type { FleetRow, FleetTree, FleetTreeRow } from "./contract";
import { type FleetRuntime, readFleetRuntime } from "./runtime";
import {
  type FleetFirstRead,
  type FleetMember,
  type FleetPriceRead,
  type FleetProgress,
  type FleetStored,
  type FleetTranscript,
  type FleetTranscripts,
  hourMs,
  hourStart,
  readFleetTranscripts,
  readHistoryDay,
  sessionKey,
  spendBucketMs,
} from "./transcripts";

// A host's data is stale when its newest import started longer ago than this before the cut, or
// when its newest imported record is this much older than that start. Quiet agents look the same.
export const staleMs = 60 * 60_000;
const unranked = Number.MAX_SAFE_INTEGER;

// Every row is a fact as of the store time of the last kept preparation. fleet_member_spend and
// fleet_member_first outlive a generation: a member's first record has a row once it is read, with no
// kind when the store holds none. fleet_snapshot says how far the backlog has gone: every member's
// prices from prices_from, and the first record of every member started at or after firsts_from.
export const migrations: readonly Migration[] = [
  {
    id: "fleet.001",
    sql: `
    CREATE TABLE fleet_snapshot (generation TEXT PRIMARY KEY, observed_at INTEGER NOT NULL,
      roster_state TEXT NOT NULL, coverage TEXT NOT NULL, imports TEXT NOT NULL,
      call_from INTEGER NOT NULL, call_to INTEGER NOT NULL, prices_from INTEGER NOT NULL,
      firsts_from INTEGER NOT NULL) STRICT;
    CREATE TABLE fleet_nodes (
      host TEXT NOT NULL, id TEXT NOT NULL, started_at INTEGER NOT NULL, parent_host TEXT,
      parent_id TEXT, root_host TEXT NOT NULL, root_id TEXT NOT NULL, display TEXT NOT NULL,
      PRIMARY KEY (host, id)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX fleet_children ON fleet_nodes (parent_host, parent_id, host, id);
    CREATE INDEX fleet_members ON fleet_nodes (root_host, root_id);
    CREATE TABLE fleet_placements (
      host TEXT NOT NULL, id TEXT NOT NULL, source_host TEXT, registration TEXT NOT NULL,
      transcript TEXT NOT NULL, silence_rank INTEGER NOT NULL, latest_rank INTEGER NOT NULL,
      display TEXT NOT NULL, PRIMARY KEY (host, id)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX fleet_roster_silence ON fleet_placements (silence_rank, host, id);
    CREATE INDEX fleet_roster_latest ON fleet_placements (latest_rank, host, id);
    CREATE INDEX fleet_placement_session ON fleet_placements (id, coalesce(source_host, host));
    CREATE TABLE fleet_member_spend (
      host TEXT NOT NULL, id TEXT NOT NULL, bucket INTEGER NOT NULL, usd REAL NOT NULL,
      responses INTEGER NOT NULL, PRIMARY KEY (host, id, bucket)
    ) WITHOUT ROWID, STRICT;
    CREATE TABLE fleet_member_first (
      host TEXT NOT NULL, id TEXT NOT NULL, at INTEGER, kind TEXT, starter TEXT,
      PRIMARY KEY (host, id)
    ) WITHOUT ROWID, STRICT;
  `,
  },
];

interface Key {
  host: string;
  id: string;
}
interface Node {
  record: FleetTranscript;
  title: string;
  parent: Node | null;
  root: Node | null;
  hasChildren: boolean;
}

const key = ({ host, id }: Key) => JSON.stringify([host, id]);
const iso = (at: number | null) => (at === null ? null : new Date(at).toISOString());
const atIso = (at: number) => new Date(at).toISOString();
const titleOf = ({ title, id }: { title: string | null; id: string }) =>
  title?.trim() || `Session …${id.slice(-6)}`;
const reference = ({ record: { host, id }, title }: Node) => ({ host, id, title });

function connect(sessions: FleetTranscript[]): Map<string, Node> {
  const nodes = new Map<string, Node>();
  const byId = new Map<string, Node | null>();
  for (const record of sessions) {
    const node = { record, title: titleOf(record), parent: null, root: null, hasChildren: false };
    nodes.set(key(record), node);
    byId.set(record.id, byId.has(record.id) ? null : node);
  }
  for (const node of nodes.values()) {
    const { id, host, parentId } = node.record;
    if (parentId === null || parentId === id) continue;
    node.parent = nodes.get(key({ host, id: parentId })) ?? byId.get(parentId) ?? null;
  }
  for (const node of nodes.values()) {
    if (node.root) continue;
    const path = new Set<Node>();
    let current = node;
    while (current.parent && !current.root && !path.has(current)) {
      path.add(current);
      current = current.parent;
    }
    if (path.has(current)) {
      // A cycle does not identify a first ancestor. Keep each cyclic member as its own root.
      let member = current;
      do {
        const next = member.parent!;
        member.parent = null;
        member.root = member;
        member = next;
      } while (member !== current);
    }
    current.root ??= current;
    for (const visited of path) visited.root ??= current.root;
  }
  for (const node of nodes.values()) if (node.parent) node.parent.hasChildren = true;
  return nodes;
}

export function prepareFleetWrite(
  cut: ReadCut,
  runtime: FleetRuntime,
  transcripts: FleetTranscripts
): WriteGeneration {
  const nodes = connect(transcripts.sessions);
  const mapped = new Map<string, Node | null>();
  for (const node of nodes.values()) {
    const record = node.record;
    if (!record.placementHost || record.placementHost === record.host) continue;
    const mapKey = key({ host: record.placementHost, id: record.id });
    mapped.set(mapKey, mapped.has(mapKey) ? null : node);
  }
  const newestByHost = new Map(
    transcripts.imports.map(({ host, newestRecord }) => [host, newestRecord])
  );
  const unlinked = new Set(transcripts.unlinked.map(key));
  const roster = runtime.placements.map((placement) => {
    const node = nodes.get(key(placement)) ?? mapped.get(key(placement)) ?? null;
    const record = node?.record;
    const reads = record?.reads ?? { records: true, calls: true };
    const recorded = record?.activity;
    const call = record?.call;
    const latest = reads.records
      ? Math.max(recorded?.at ?? -Infinity, call?.at ?? -Infinity)
      : -Infinity;
    const newest = record ? (newestByHost.get(record.host) ?? null) : null;
    const { startedAt: _started, ...fields } = placement;
    const row: Omit<FleetRow, "issueKeys" | "firstEvent" | "starter" | "launchRead"> = {
      ...fields,
      title:
        placement.title?.trim() ||
        node?.title ||
        (placement.registration === "none"
          ? "Session pod with no live session"
          : titleOf(placement)),
      transcript: record
        ? reads.records && reads.calls
          ? "matched"
          : "partial"
        : unlinked.has(key(placement))
          ? "unlinked"
          : "none",
      activity:
        latest === -Infinity
          ? null
          : { at: atIso(latest), kind: recorded?.at === latest ? recorded.kind : "tool_call" },
      call:
        call && reads.calls ? { ...call, at: atIso(call.at), firstAt: iso(call.firstAt) } : null,
      parent: node?.parent ? reference(node.parent) : null,
      importHost: record?.host ?? null,
      tree: node !== null,
    };
    const known = latest !== -Infinity;
    return {
      row,
      sourceHost: record?.host ?? null,
      // Measured from the host's newest imported record, so a host whose imports lag does not
      // fill the top of the roster.
      silenceRank: known && newest !== null ? latest - newest : unranked,
      latestRank: known ? -latest : unranked,
    };
  });
  return (db, generation) => {
    db.exec("DELETE FROM fleet_placements; DELETE FROM fleet_nodes; DELETE FROM fleet_snapshot;");
    if (transcripts.restart)
      db.exec("DELETE FROM fleet_member_spend; DELETE FROM fleet_member_first;");
    const insertNode = db.query("INSERT INTO fleet_nodes VALUES (?, ?, ?, ?, ?, ?, ?, ?)");
    const insertPlacement = db.query(
      "INSERT INTO fleet_placements VALUES (?, ?, ?, ?, ?, ?, ?, ?)"
    );
    for (const { record, parent, root, title, hasChildren } of nodes.values()) {
      const row: Omit<FleetTreeRow, "firstEvent" | "starter" | "launchRead"> = {
        host: record.host,
        id: record.id,
        title,
        parent: parent && reference(parent),
        hasChildren,
      };
      if (!root) throw new Error("A recorded Fleet session has no tree root.");
      insertNode.run(
        record.host,
        record.id,
        record.startedAt,
        parent?.record.host ?? null,
        parent?.record.id ?? null,
        root.record.host,
        root.record.id,
        JSON.stringify(row)
      );
    }
    for (const { row, sourceHost, silenceRank, latestRank } of roster) {
      insertPlacement.run(
        row.host,
        row.id,
        sourceHost,
        row.registration,
        row.transcript,
        silenceRank,
        latestRank,
        JSON.stringify(row)
      );
    }
    writeFacts(db, transcripts.prices, transcripts.firsts);
    // The hour that holds the window's start stays whole.
    db.query("DELETE FROM fleet_member_spend WHERE bucket < ?").run(
      hourStart(cut.from) / spendBucketMs
    );
    db.exec(`
      DELETE FROM fleet_member_spend WHERE (host, id) NOT IN (SELECT host, id FROM fleet_nodes);
      DELETE FROM fleet_member_first WHERE (host, id) NOT IN (SELECT host, id FROM fleet_nodes);
    `);
    db.query("INSERT INTO fleet_snapshot VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)").run(
      generation,
      runtime.observedAt,
      runtime.state,
      JSON.stringify([...runtime.coverage, ...transcripts.coverage]),
      JSON.stringify(transcripts.imports),
      cut.from,
      cut.to,
      transcripts.progress.pricesFrom,
      transcripts.progress.firstsFrom
    );
  };
}

// Writes price and first-record reads: each replaces what is stored for its members in its range.
function writeFacts(
  db: Database,
  prices: readonly FleetPriceRead[],
  firsts: readonly FleetFirstRead[]
) {
  const clearAll = db.query("DELETE FROM fleet_member_spend WHERE bucket >= ? AND bucket < ?");
  const clearOne = db.query(
    "DELETE FROM fleet_member_spend WHERE host = ? AND id = ? AND bucket >= ? AND bucket < ?"
  );
  const insertSpend = db.query("INSERT INTO fleet_member_spend VALUES (?, ?, ?, ?, ?)");
  for (const { members, from, to, buckets } of prices) {
    const first = Math.floor(from / spendBucketMs);
    const last = Math.ceil(to / spendBucketMs);
    if (members === null) clearAll.run(first, last);
    else for (const { host, id } of members) clearOne.run(host, id, first, last);
    for (const { host, id, bucket, usd, responses } of buckets)
      if (bucket >= first && bucket < last) insertSpend.run(host, id, bucket, usd, responses);
  }
  const clearFirst = db.query("DELETE FROM fleet_member_first WHERE host = ? AND id = ?");
  const insertFirst = db.query("INSERT INTO fleet_member_first VALUES (?, ?, ?, ?, ?)");
  for (const { members, rows } of firsts) {
    const found = new Map(rows.map((row) => [sessionKey(row), row]));
    for (const member of members) {
      clearFirst.run(member.host, member.id);
      const first = found.get(sessionKey(member))?.first ?? null;
      insertFirst.run(
        member.host,
        member.id,
        first?.at ?? null,
        first?.kind ?? null,
        first?.starter ?? null
      );
    }
  }
}

// What the tables hold, true as of `since` (the store time of the last kept preparation).
export function readStored(db: Database, since: number | null): FleetStored | null {
  const snapshot = db
    .query<{ callFrom: number; pricesFrom: number; firstsFrom: number }, []>(
      "SELECT call_from AS callFrom, prices_from AS pricesFrom, firsts_from AS firstsFrom FROM fleet_snapshot"
    )
    .get();
  if (!snapshot || since === null) return null;
  const members = db.query<Key, []>("SELECT host, id FROM fleet_nodes").all();
  return {
    members: new Set(members.map(sessionKey)),
    progress: {
      pricesFrom: Math.max(snapshot.pricesFrom, hourStart(snapshot.callFrom)),
      firstsFrom: snapshot.firstsFrom,
    },
    since,
  };
}

// Spend counts whole buckets, so the window widens to the bucket grid. How far the stored prices
// reach is the receipt's to say.
export function readTreeSpend(
  db: Database,
  root: Key,
  from: number,
  to: number
): FleetTree["spend"] {
  const first = Math.floor(from / spendBucketMs);
  const last = Math.ceil(to / spendBucketMs);
  const totals = db
    .query<
      { members: number; pricedMembers: number; usd: number | null; responses: number },
      [string, string, number, number]
    >(`
    WITH members AS (
      SELECT host, id FROM fleet_nodes WHERE (root_host, root_id) = (?1, ?2)
    ), priced AS (
      SELECT s.host, s.id, sum(s.usd) AS usd, sum(s.responses) AS responses
      FROM members m JOIN fleet_member_spend s ON (s.host, s.id) = (m.host, m.id)
      WHERE s.bucket >= ?3 AND s.bucket < ?4 GROUP BY s.host, s.id
    )
    SELECT (SELECT count(*) FROM members) AS members,
      count(*) AS pricedMembers, sum(usd) AS usd, coalesce(sum(responses), 0) AS responses FROM priced
  `)
    .get(root.host, root.id, first, last)!;
  return {
    ...totals,
    usd: totals.pricedMembers > 0 ? totals.usd : null,
    window: { from: atIso(first * spendBucketMs), to: atIso(last * spendBucketMs) },
  };
}

// Time kept for a history part's write, and for a refresh's write (6.4 s measured on production).
const historyWriteMs = 5_000;
const writeReserveMs = 10_000;

// Data is complete from the later of the two reaches: where the stored prices reach, and, while
// first records are open, the end of the window's first hour, since the part that holds the
// window's start reads every older member's first record. The refresh's checkpoint is exact, so
// it replaces the core's (`invalidates`), which the window may have passed.
const checkpoint = (write: WriteGeneration, progress: FleetProgress, cut: ReadCut) => {
  const firstsOpen = progress.firstsFrom > 0;
  if (progress.pricesFrom <= hourStart(cut.from) && !firstsOpen) return write;
  const completeFrom = Math.max(
    progress.pricesFrom,
    firstsOpen ? Math.max(progress.firstsFrom, hourStart(cut.from) + hourMs) : 0
  );
  return { write, completeFrom };
};

export function refresh(
  store: StoreReader,
  readRuntime: (signal: AbortSignal) => Promise<FleetRuntime> = readFleetRuntime
): readonly RefreshStep[] {
  return [
    {
      surface: "fleet",
      async prepare(
        cut,
        signal,
        { db, last, budgetEndsAt }
      ): Promise<WriteGeneration | PartialWrite> {
        const roster = await readRuntime(signal);
        const transcripts = await readFleetTranscripts(store, cut, roster.placements, signal, {
          stored: readStored(db, last?.observedAt ?? null),
          fillUntil: budgetEndsAt - writeReserveMs,
        });
        const write = prepareFleetWrite(cut, roster, transcripts);
        const result = checkpoint(write, transcripts.progress, cut);
        // A restart's reach is the end of the cut's hour: the page names no time after the cut.
        return typeof result === "function"
          ? result
          : { ...result, completeFrom: Math.min(result.completeFrom, cut.to), invalidates: true };
      },
      // One UTC day of the backlog for every stored member, newest first.
      async prepareHistory(cut, signal, { db, budgetEndsAt }) {
        const snapshot = db
          .query<{ callFrom: number; pricesFrom: number; firstsFrom: number }, []>(
            "SELECT call_from AS callFrom, prices_from AS pricesFrom, firsts_from AS firstsFrom FROM fleet_snapshot"
          )
          .get();
        if (!snapshot) return null;
        const progress = { pricesFrom: snapshot.pricesFrom, firstsFrom: snapshot.firstsFrom };
        const members = db
          .query<FleetMember, []>("SELECT host, id, started_at AS startedAt FROM fleet_nodes")
          .all();
        const read = new Set(
          db.query<Key, []>("SELECT host, id FROM fleet_member_first").all().map(sessionKey)
        );
        const day = await readHistoryDay(
          store,
          cut,
          members,
          progress,
          read,
          signal,
          budgetEndsAt - historyWriteMs
        );
        if (!day) return null;
        const write: WriteGeneration = (target) => {
          writeFacts(target, day.prices ? [day.prices] : [], day.firsts ? [day.firsts] : []);
          target
            .query("UPDATE fleet_snapshot SET prices_from = ?, firsts_from = ?")
            .run(day.progress.pricesFrom, day.progress.firstsFrom);
        };
        return checkpoint(write, day.progress, cut);
      },
    },
  ];
}
