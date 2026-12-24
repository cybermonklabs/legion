import { realpath } from "node:fs/promises";
import { homedir, hostname } from "node:os";
import { resolve } from "node:path";
import type { Migration, RefreshStep, WriteGeneration } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import type { FleetRow, FleetTreeRow } from "./contract";
import { verifyLocalFile } from "./file-coverage";
import { type FleetRuntime, readFleetRuntime } from "./runtime";
import { type FleetTranscript, type FleetTranscripts, readFleetTranscripts } from "./transcripts";

export const quietMinutes = 60;
const localReadBudget = 128 * 1024 * 1024;

export const migrations: readonly Migration[] = [{
  id: "fleet.001",
  sql: `
    CREATE TABLE fleet_snapshot (generation TEXT PRIMARY KEY, observed_at INTEGER NOT NULL,
      coverage TEXT NOT NULL, call_from INTEGER NOT NULL, call_to INTEGER NOT NULL) STRICT;
    CREATE TABLE fleet_nodes (
      host TEXT NOT NULL, id TEXT NOT NULL,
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
    CREATE TABLE fleet_issue_links (
      host TEXT NOT NULL, id TEXT NOT NULL, issue_key TEXT NOT NULL, started_at INTEGER NOT NULL,
      ended_at INTEGER, PRIMARY KEY (host, id, issue_key)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX fleet_issue_links_issue ON fleet_issue_links (issue_key, host, id);
    CREATE INDEX fleet_placement_session ON fleet_placements (id, coalesce(source_host, host));
    CREATE TABLE fleet_priced_at (
      host TEXT NOT NULL, id TEXT NOT NULL, at INTEGER NOT NULL,
      PRIMARY KEY (host, id, at)
    ) WITHOUT ROWID, STRICT;
    CREATE TABLE fleet_spend_prefix (
      root_host TEXT NOT NULL, root_id TEXT NOT NULL, at INTEGER NOT NULL, usd REAL NOT NULL,
      PRIMARY KEY (root_host, root_id, at)
    ) WITHOUT ROWID, STRICT;
  `,
}];

interface Key { host: string; id: string }
interface Node {
  record: FleetTranscript;
  title: string;
  parent: Node | null;
  root: Node | null;
  hasChildren: boolean;
}

const key = ({ host, id }: Key) => JSON.stringify([host, id]);
const iso = (at: number | null) => at === null ? null : new Date(at).toISOString();
const atIso = (at: number) => new Date(at).toISOString();
const titleOf = ({ title, id }: { title: string | null; id: string }) => title?.trim() || `Session …${id.slice(-6)}`;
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

export function prepareFleetWrite(cut: ReadCut, runtime: FleetRuntime, transcripts: FleetTranscripts): WriteGeneration {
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
    const canReadSilence = fileThrough !== null && fileThrough >= cut.to &&
      Math.max(record?.startedAt ?? Infinity, placement.startedAt ?? -Infinity) <= threshold;
    const state = latest >= threshold ? "recent" : canReadSilence ? "quiet" : "unknown";
    const { startedAt: _started, ...fields } = placement;
    const row: Omit<FleetRow, "issueKeys"> = {
      ...fields,
      title: placement.title?.trim() || node?.title || titleOf(placement),
      state,
      activity: latest === -Infinity ? null : { at: atIso(latest), kind: last?.at === latest ? last.kind : "Tool call" },
      call: call ? { ...call, at: atIso(call.at), firstAt: iso(call.firstAt) } : null,
      fileThrough: iso(fileThrough),
      starter: starter(record?.first ?? null),
      parent: node?.parent ? reference(node.parent) : null,
      importHost: record?.host ?? null,
      tree: node !== null,
    };
    return { row, sourceHost: record?.host ?? null, priority: (call?.repeats ?? 0) > 0 ? 0 : state === "quiet" ? 1 : state === "unknown" ? 2 : 3 };
  });
  const prefixes = new Map<Node, Map<number, number>>();
  const priced = new Map<Node, Set<number>>();
  for (const price of transcripts.prices) {
    if (price.at < cut.from || price.at >= cut.to) continue;
    const node = nodes.get(key(price));
    if (!node?.root) continue;
    let times = priced.get(node);
    if (!times) priced.set(node, times = new Set());
    times.add(price.at);
    let estimate = prefixes.get(node.root);
    if (!estimate) prefixes.set(node.root, estimate = new Map());
    estimate.set(price.at, (estimate.get(price.at) ?? 0) + price.usd);
  }
  const pricePrefixes = [...prefixes].map(([root, estimates]) => {
    let total = 0;
    return {
      root: root.record,
      prices: [...estimates].sort(([a], [b]) => a - b).map(([at, usd]) => [at, total += usd] as const),
    };
  });
  return (db, generation) => {
    db.exec(`DELETE FROM fleet_placements; DELETE FROM fleet_issue_links; DELETE FROM fleet_spend_prefix;
      DELETE FROM fleet_priced_at; DELETE FROM fleet_nodes; DELETE FROM fleet_snapshot;`);
    const insertNode = db.query("INSERT INTO fleet_nodes VALUES (?, ?, ?, ?, ?, ?, ?)");
    const insertPlacement = db.query("INSERT INTO fleet_placements VALUES (?, ?, ?, ?, ?, ?)");
    const insertPriced = db.query("INSERT INTO fleet_priced_at VALUES (?, ?, ?)");
    const insertPrice = db.query("INSERT INTO fleet_spend_prefix VALUES (?, ?, ?, ?)");
    for (const { record, parent, root, title, hasChildren } of nodes.values()) {
      const row: FleetTreeRow = { host: record.host, id: record.id, title, parent: parent && reference(parent), starter: starter(record.first), hasChildren };
      if (!root) throw new Error("A recorded Fleet session has no tree root.");
      insertNode.run(record.host, record.id, parent?.record.host ?? null, parent?.record.id ?? null,
        root.record.host, root.record.id, JSON.stringify(row));
    }
    for (const { row, sourceHost, priority } of roster) {
      insertPlacement.run(row.host, row.id, sourceHost, priority, row.state, JSON.stringify(row));
    }
    db.run(`INSERT INTO fleet_issue_links
      SELECT p.host, p.id, m.issue_key, m.started_at, m.ended_at
      FROM memberships m JOIN fleet_placements p
        ON (p.id, coalesce(p.source_host, p.host)) = (m.session_id, m.host)`);
    for (const [node, times] of priced) {
      for (const at of times) insertPriced.run(node.record.host, node.record.id, at);
    }
    for (const { root, prices } of pricePrefixes) {
      for (const [at, usd] of prices) insertPrice.run(root.host, root.id, at, usd);
    }
    db.query("INSERT INTO fleet_snapshot VALUES (?, ?, ?, ?, ?)").run(generation, runtime.observedAt,
      JSON.stringify([...runtime.coverage, ...transcripts.coverage]), cut.from, cut.to);
  };
}

export function refresh(store: StoreReader): readonly RefreshStep[] {
  return [{
    async prepare(cut, signal) {
      const roster = await readFleetRuntime(signal);
      const transcripts = await readFleetTranscripts(store, cut, roster.placements, signal);
      const now = Date.now();
      if (now - cut.to < quietMinutes * 60_000) {
        const configured = process.env.ACTIVITY_FLEET_LOCAL_TRANSCRIPT_ROOTS?.split(",").filter(Boolean);
        const roots = (await Promise.all(
          (configured ?? [resolve(homedir(), ".omp/agent/sessions")]).map((root) =>
            realpath(root).catch(() => null)
          )
        )).filter((root): root is string => root !== null);
        const local = hostname();
        const byKey = new Map(transcripts.sessions.map((row) => [key(row), row]));
        let unread = localReadBudget;
        for (const placement of roster.placements) {
          const session = byKey.get(key(placement));
          const receipt = session?.file;
          if (!session || !receipt || session.host !== local || receipt.bytes > unread ||
            Math.max(session.startedAt, session.activity?.at ?? 0, session.call?.at ?? 0) >=
              cut.to - quietMinutes * 60_000) continue;
          unread -= receipt.bytes;
          session.checkedThrough = await verifyLocalFile(receipt, { roots, host: local, signal });
        }
      }
      return prepareFleetWrite(cut, roster, transcripts);
    },
  }];
}
