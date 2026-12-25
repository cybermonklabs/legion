import type { Database } from "bun:sqlite";
import type { Migration, RefreshStep, WriteGeneration } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import type { FleetRow, FleetTree, FleetTreeRow } from "./contract";
import { type FleetRuntime, readFleetRuntime } from "./runtime";
import {
  type FleetStored,
  type FleetStoredNode,
  type FleetTranscript,
  type FleetTranscripts,
  nothingStored,
  readFleetTranscripts,
  sessionKey,
  spendBucketMs,
} from "./transcripts";

// A host's data is stale when its newest import started longer ago than this before the cut, or
// when its newest imported record is this much older than that start. Quiet agents look the same.
export const staleMs = 60 * 60_000;
const unranked = Number.MAX_SAFE_INTEGER;

// fleet_spend_members, fleet_member_spend and fleet_member_first outlive a generation: each refresh
// reads prices and first events only for members whose stored copy is older than the member.
export const migrations: readonly Migration[] = [
  {
    id: "fleet.001",
    sql: `
    CREATE TABLE fleet_snapshot (generation TEXT PRIMARY KEY, observed_at INTEGER NOT NULL,
      roster_state TEXT NOT NULL, coverage TEXT NOT NULL, imports TEXT NOT NULL,
      call_from INTEGER NOT NULL, call_to INTEGER NOT NULL) STRICT;
    CREATE TABLE fleet_nodes (
      host TEXT NOT NULL, id TEXT NOT NULL, batch INTEGER NOT NULL, record_reset INTEGER NOT NULL,
      title TEXT, parent_session TEXT, started_at INTEGER NOT NULL, ended_at INTEGER,
      parent_host TEXT, parent_id TEXT, root_host TEXT NOT NULL, root_id TEXT NOT NULL,
      display TEXT NOT NULL, PRIMARY KEY (host, id)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX fleet_children ON fleet_nodes (parent_host, parent_id, host, id);
    CREATE INDEX fleet_members ON fleet_nodes (root_host, root_id);
    CREATE TABLE fleet_placements (
      host TEXT NOT NULL, id TEXT NOT NULL, source_host TEXT, registration TEXT NOT NULL,
      transcript TEXT NOT NULL, silence_rank INTEGER NOT NULL, latest_rank INTEGER NOT NULL,
      tree_unread INTEGER NOT NULL, display TEXT NOT NULL, PRIMARY KEY (host, id)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX fleet_roster_silence ON fleet_placements (silence_rank, host, id);
    CREATE INDEX fleet_roster_latest ON fleet_placements (latest_rank, host, id);
    CREATE INDEX fleet_placement_session ON fleet_placements (id, coalesce(source_host, host));
    CREATE TABLE fleet_spend_members (
      host TEXT NOT NULL, id TEXT NOT NULL, batch INTEGER NOT NULL, PRIMARY KEY (host, id)
    ) WITHOUT ROWID, STRICT;
    CREATE TABLE fleet_member_spend (
      host TEXT NOT NULL, id TEXT NOT NULL, bucket INTEGER NOT NULL, usd REAL NOT NULL,
      responses INTEGER NOT NULL, PRIMARY KEY (host, id, bucket)
    ) WITHOUT ROWID, STRICT;
    CREATE TABLE fleet_member_first (
      host TEXT NOT NULL, id TEXT NOT NULL, record_reset INTEGER NOT NULL, at INTEGER, kind TEXT,
      starter TEXT, PRIMARY KEY (host, id)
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
    const row: Omit<
      FleetRow,
      "issueKeys" | "firstEvent" | "starter" | "launchRead" | "treeUnread"
    > = {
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
      recordReset: record?.recordReset ?? 0,
      // Measured from the host's newest imported record, so a host whose imports lag does not
      // fill the top of the roster.
      silenceRank: known && newest !== null ? latest - newest : unranked,
      latestRank: known ? -latest : unranked,
    };
  });
  const { spend, firsts } = transcripts;
  const firstOf = new Map(transcripts.sessions.map((record) => [sessionKey(record), record.first]));
  return (db, generation) => {
    db.exec("DELETE FROM fleet_placements; DELETE FROM fleet_nodes; DELETE FROM fleet_snapshot;");
    const insertNode = db.query(
      "INSERT INTO fleet_nodes VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
    );
    const insertPlacement = db.query(
      "INSERT INTO fleet_placements VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?)"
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
        record.batch,
        record.recordReset,
        record.title,
        record.parentId,
        record.startedAt,
        record.endedAt,
        parent?.record.host ?? null,
        parent?.record.id ?? null,
        root.record.host,
        root.record.id,
        JSON.stringify(row)
      );
    }
    for (const { row, sourceHost, recordReset, silenceRank, latestRank } of roster) {
      insertPlacement.run(
        row.host,
        row.id,
        sourceHost,
        row.registration,
        row.transcript,
        silenceRank,
        latestRank,
        JSON.stringify({ ...row, recordReset })
      );
    }
    const clear = db.query("DELETE FROM fleet_member_spend WHERE host = ? AND id = ?");
    const mark = db.query("INSERT OR REPLACE INTO fleet_spend_members VALUES (?, ?, ?)");
    for (const { host, id, batch } of spend.members) {
      clear.run(host, id);
      mark.run(host, id, batch);
    }
    const insertSpend = db.query("INSERT INTO fleet_member_spend VALUES (?, ?, ?, ?, ?)");
    for (const { host, id, bucket, usd, responses } of spend.buckets)
      insertSpend.run(host, id, bucket, usd, responses);
    const storeFirst = db.query(
      "INSERT OR REPLACE INTO fleet_member_first VALUES (?, ?, ?, ?, ?, ?)"
    );
    for (const { host, id, recordReset } of firsts) {
      const first = firstOf.get(sessionKey({ host, id })) ?? null;
      storeFirst.run(
        host,
        id,
        recordReset,
        first?.at ?? null,
        first?.kind ?? null,
        first?.starter ?? null
      );
    }
    db.query("DELETE FROM fleet_member_spend WHERE bucket < ?").run(
      Math.floor(cut.from / spendBucketMs)
    );
    // A roster with an unread source misses whole trees; their stored members stay for its return.
    if (runtime.state === "complete")
      db.exec(`
        DELETE FROM fleet_spend_members WHERE (host, id) NOT IN (SELECT host, id FROM fleet_nodes);
        DELETE FROM fleet_member_spend WHERE (host, id) NOT IN (SELECT host, id FROM fleet_nodes);
        DELETE FROM fleet_member_first WHERE (host, id) NOT IN (SELECT host, id FROM fleet_nodes);
      `);
    // Members of each placement's tree whose details, price or first event a later refresh reads.
    db.exec(`
      WITH unread AS (
        SELECT n.root_host, n.root_id, count(*) AS members FROM fleet_nodes n
        LEFT JOIN fleet_spend_members k ON (k.host, k.id) = (n.host, n.id)
        LEFT JOIN fleet_member_first f ON (f.host, f.id) = (n.host, n.id)
        WHERE k.batch IS NOT n.batch OR f.record_reset IS NOT n.record_reset
        GROUP BY n.root_host, n.root_id
      )
      UPDATE fleet_placements AS p SET tree_unread = u.members
      FROM fleet_nodes n JOIN unread u ON (u.root_host, u.root_id) = (n.root_host, n.root_id)
      WHERE (n.host, n.id) = (p.source_host, p.id);
    `);
    db.query("INSERT INTO fleet_snapshot VALUES (?, ?, ?, ?, ?, ?, ?)").run(
      generation,
      runtime.observedAt,
      runtime.state,
      JSON.stringify([...runtime.coverage, ...transcripts.coverage]),
      JSON.stringify(transcripts.imports),
      cut.from,
      cut.to
    );
  };
}

// `since` is when the store was read for the preparation these tables hold.
export function readStored(db: Database, since: number | null): FleetStored {
  const marks = (sql: string) =>
    new Map(
      db
        .query<{ host: string; id: string; value: number }, []>(sql)
        .all()
        .map(({ host, id, value }) => [sessionKey({ host, id }), value])
    );
  const nodes = db
    .query<FleetStoredNode & Key, []>(`SELECT host, id, title, parent_session AS parentId,
      started_at AS startedAt, ended_at AS endedAt, batch, record_reset AS recordReset FROM fleet_nodes`)
    .all();
  return {
    nodes: new Map(nodes.map(({ host, id, ...node }) => [sessionKey({ host, id }), node])),
    priced: marks("SELECT host, id, batch AS value FROM fleet_spend_members"),
    firsts: marks("SELECT host, id, record_reset AS value FROM fleet_member_first"),
    since: nodes.length ? since : null,
  };
}

// Spend counts whole buckets, so the window widens to the bucket grid, inside what the refresh read.
export function readTreeSpend(
  db: Database,
  root: Key,
  from: number,
  to: number,
  read: { from: number; to: number }
): FleetTree["spend"] {
  const first = Math.floor(from / spendBucketMs);
  const last = Math.ceil(to / spendBucketMs);
  const totals = db
    .query<
      {
        members: number;
        unread: number;
        pricedMembers: number;
        usd: number | null;
        responses: number;
      },
      [string, string, number, number]
    >(`
    WITH members AS (
      SELECT n.host, n.id, coalesce(k.batch = n.batch, 0) AS prepared FROM fleet_nodes n
      LEFT JOIN fleet_spend_members k ON (k.host, k.id) = (n.host, n.id)
      WHERE (n.root_host, n.root_id) = (?1, ?2)
    ), priced AS (
      SELECT s.host, s.id, sum(s.usd) AS usd, sum(s.responses) AS responses
      FROM members m JOIN fleet_member_spend s ON (s.host, s.id) = (m.host, m.id)
      WHERE m.prepared AND s.bucket >= ?3 AND s.bucket < ?4 GROUP BY s.host, s.id
    )
    SELECT (SELECT count(*) FROM members) AS members,
      (SELECT count(*) FROM members WHERE NOT prepared) AS unread,
      count(*) AS pricedMembers, sum(usd) AS usd, coalesce(sum(responses), 0) AS responses FROM priced
  `)
    .get(root.host, root.id, first, last)!;
  return {
    ...totals,
    usd: totals.pricedMembers > 0 ? totals.usd : null,
    window: {
      from: atIso(Math.max(first * spendBucketMs, read.from)),
      to: atIso(Math.min(last * spendBucketMs, read.to)),
    },
  };
}

// Time kept for the reads after the fill and for the write.
const writeReserveMs = 15_000;

export function refresh(store: StoreReader): readonly RefreshStep[] {
  return [
    {
      surface: "fleet",
      async prepare(cut, signal, { db, last, budgetEndsAt }) {
        const roster = await readFleetRuntime(signal);
        const transcripts = await readFleetTranscripts(store, cut, roster.placements, signal, {
          stored: readStored(db, last?.observedAt ?? null),
          fillUntil: budgetEndsAt - writeReserveMs,
        });
        return prepareFleetWrite(cut, roster, transcripts);
      },
    },
  ];
}
