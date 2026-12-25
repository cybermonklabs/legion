import type { Database } from "bun:sqlite";
import { realpath } from "node:fs/promises";
import { homedir, hostname } from "node:os";
import { resolve } from "node:path";
import type { Migration, RefreshStep, WriteGeneration } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import type { FleetRow, FleetTree, FleetTreeRow } from "./contract";
import { readTranscriptWriters, verifyLocalFile } from "./file-coverage";
import { type FleetRuntime, readFleetRuntime } from "./runtime";
import {
  type FleetTranscript,
  type FleetTranscripts,
  readFleetTranscripts,
  spendBucketMs,
} from "./transcripts";

export const quietMinutes = 60;
const localReadBudget = 128 * 1024 * 1024;

// fleet_member_spend and fleet_spend_members outlive a generation: a refresh replaces only the
// members a new batch touched, and an hourly full pass replaces all of them.
export const migrations: readonly Migration[] = [
  {
    id: "fleet.001",
    sql: `
    CREATE TABLE fleet_snapshot (generation TEXT PRIMARY KEY, observed_at INTEGER NOT NULL,
      coverage TEXT NOT NULL, call_from INTEGER NOT NULL, call_to INTEGER NOT NULL) STRICT;
    CREATE TABLE fleet_nodes (
      host TEXT NOT NULL, id TEXT NOT NULL, batch INTEGER NOT NULL,
      parent_host TEXT, parent_id TEXT, root_host TEXT NOT NULL, root_id TEXT NOT NULL,
      display TEXT NOT NULL, PRIMARY KEY (host, id)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX fleet_children ON fleet_nodes (parent_host, parent_id, host, id);
    CREATE INDEX fleet_members ON fleet_nodes (root_host, root_id);
    CREATE TABLE fleet_placements (
      host TEXT NOT NULL, id TEXT NOT NULL, source_host TEXT, priority INTEGER NOT NULL,
      activity_state TEXT NOT NULL, display TEXT NOT NULL, PRIMARY KEY (host, id)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX fleet_roster_order ON fleet_placements (priority, host, id);
    CREATE INDEX fleet_placement_session ON fleet_placements (id, coalesce(source_host, host));
    CREATE TABLE fleet_issue_links (
      host TEXT NOT NULL, id TEXT NOT NULL, issue_key TEXT NOT NULL, started_at INTEGER NOT NULL,
      ended_at INTEGER, PRIMARY KEY (host, id, issue_key)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX fleet_issue_links_issue ON fleet_issue_links (issue_key, host, id);
    CREATE TABLE fleet_spend_members (
      host TEXT NOT NULL, id TEXT NOT NULL, batch INTEGER NOT NULL, PRIMARY KEY (host, id)
    ) WITHOUT ROWID, STRICT;
    CREATE TABLE fleet_member_spend (
      host TEXT NOT NULL, id TEXT NOT NULL, bucket INTEGER NOT NULL, usd REAL NOT NULL,
      responses INTEGER NOT NULL, PRIMARY KEY (host, id, bucket)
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
function starter(first: FleetTranscript["first"]): FleetRow["starter"] {
  return first?.starter ? { at: atIso(first.at), by: first.starter } : null;
}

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
  const roster = runtime.placements.map((placement) => {
    const node = nodes.get(key(placement)) ?? mapped.get(key(placement)) ?? null;
    const record = node?.record;
    const last = record?.activity;
    const call = record?.call;
    const latest = Math.max(last?.at ?? -Infinity, call?.at ?? -Infinity);
    const threshold = cut.to - quietMinutes * 60_000;
    const fileThrough = record?.checkedThrough ?? null;
    const canReadSilence =
      fileThrough !== null &&
      fileThrough >= cut.to &&
      Math.max(record?.startedAt ?? Infinity, placement.startedAt ?? -Infinity) <= threshold;
    const state = latest >= threshold ? "recent" : canReadSilence ? "quiet" : "unknown";
    const { startedAt: _started, ...fields } = placement;
    const first = record?.first ?? null;
    const row: Omit<FleetRow, "issueKeys"> = {
      ...fields,
      title: placement.title?.trim() || node?.title || titleOf(placement),
      state,
      activity:
        latest === -Infinity
          ? null
          : { at: atIso(latest), kind: last?.at === latest ? last.kind : "Tool call" },
      call: call ? { ...call, at: atIso(call.at), firstAt: iso(call.firstAt) } : null,
      fileThrough: iso(fileThrough),
      firstEvent: first && { at: atIso(first.at), kind: first.kind },
      starter: starter(first),
      parent: node?.parent ? reference(node.parent) : null,
      importHost: record?.host ?? null,
      tree: node !== null,
    };
    return {
      row,
      sourceHost: record?.host ?? null,
      priority: (call?.repeats ?? 0) > 0 ? 0 : state === "quiet" ? 1 : state === "unknown" ? 2 : 3,
    };
  });
  const spend = transcripts.spend;
  return (db, generation) => {
    db.exec(`DELETE FROM fleet_placements; DELETE FROM fleet_issue_links; DELETE FROM fleet_nodes;
      DELETE FROM fleet_snapshot;`);
    const insertNode = db.query("INSERT INTO fleet_nodes VALUES (?, ?, ?, ?, ?, ?, ?, ?)");
    const insertPlacement = db.query("INSERT INTO fleet_placements VALUES (?, ?, ?, ?, ?, ?)");
    for (const { record, parent, root, title, hasChildren } of nodes.values()) {
      const row: FleetTreeRow = {
        host: record.host,
        id: record.id,
        title,
        parent: parent && reference(parent),
        starter: starter(record.first),
        hasChildren,
      };
      if (!root) throw new Error("A recorded Fleet session has no tree root.");
      insertNode.run(
        record.host,
        record.id,
        record.batch,
        parent?.record.host ?? null,
        parent?.record.id ?? null,
        root.record.host,
        root.record.id,
        JSON.stringify(row)
      );
    }
    for (const { row, sourceHost, priority } of roster) {
      insertPlacement.run(row.host, row.id, sourceHost, priority, row.state, JSON.stringify(row));
    }
    db.run(`INSERT INTO fleet_issue_links
      SELECT p.host, p.id, m.issue_key, m.started_at, m.ended_at
      FROM memberships m JOIN fleet_placements p
        ON (p.id, coalesce(p.source_host, p.host)) = (m.session_id, m.host)`);
    if (spend) {
      if (spend.pass === "full")
        db.exec("DELETE FROM fleet_member_spend; DELETE FROM fleet_spend_members;");
      else {
        const clear = db.query("DELETE FROM fleet_member_spend WHERE host = ? AND id = ?");
        for (const { host, id } of spend.members) clear.run(host, id);
      }
      const mark = db.query("INSERT OR REPLACE INTO fleet_spend_members VALUES (?, ?, ?)");
      for (const { host, id, batch } of spend.members) mark.run(host, id, batch);
      const insertSpend = db.query("INSERT INTO fleet_member_spend VALUES (?, ?, ?, ?, ?)");
      for (const { host, id, bucket, usd, responses } of spend.buckets)
        insertSpend.run(host, id, bucket, usd, responses);
      if (spend.pass === "full")
        db.query("DELETE FROM fleet_member_spend WHERE bucket < ?").run(
          Math.floor(cut.from / spendBucketMs)
        );
    }
    db.query("INSERT INTO fleet_snapshot VALUES (?, ?, ?, ?, ?)").run(
      generation,
      runtime.observedAt,
      JSON.stringify([...runtime.coverage, ...transcripts.coverage]),
      cut.from,
      cut.to
    );
  };
}

// Spend counts whole buckets, so the window widens to the bucket grid. No response is later than the cut.
export function readTreeSpend(
  db: Database,
  root: Key,
  from: number,
  to: number,
  cutTo: number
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
      from: atIso(first * spendBucketMs),
      to: atIso(Math.min(last * spendBucketMs, cutTo)),
    },
  };
}

export function refresh(store: StoreReader): readonly RefreshStep[] {
  return [
    {
      async prepare(cut, signal) {
        const roster = await readFleetRuntime(signal);
        const transcripts = await readFleetTranscripts(store, cut, roster.placements, signal);
        if (Date.now() - cut.to < quietMinutes * 60_000) {
          const configured =
            process.env.ACTIVITY_FLEET_LOCAL_TRANSCRIPT_ROOTS?.split(",").filter(Boolean);
          const roots = (
            await Promise.all(
              (configured ?? [resolve(homedir(), ".omp/agent/sessions")]).map((root) =>
                realpath(root).catch(() => null)
              )
            )
          ).filter((root): root is string => root !== null);
          const local = hostname();
          const byKey = new Map(transcripts.sessions.map((row) => [key(row), row]));
          let unread = localReadBudget;
          const candidates = roster.placements.flatMap((placement) => {
            const session = byKey.get(key(placement));
            const tail = session?.file;
            if (
              !session ||
              !tail ||
              session.host !== local ||
              tail.length > unread ||
              Math.max(session.startedAt, session.activity?.at ?? 0, session.call?.at ?? 0) >=
                cut.to - quietMinutes * 60_000
            )
              return [];
            unread -= tail.length;
            return [{ session, tail }];
          });
          const writers = candidates.length
            ? await readTranscriptWriters(signal)
            : new Set<string>();
          for (const { session, tail } of candidates) {
            session.checkedThrough = await verifyLocalFile(tail, {
              roots,
              host: local,
              writers,
              signal,
            });
          }
        }
        return prepareFleetWrite(cut, roster, transcripts);
      },
    },
  ];
}
