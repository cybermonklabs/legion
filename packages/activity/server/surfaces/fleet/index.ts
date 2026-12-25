import type { Database } from "bun:sqlite";
import { z } from "zod";
import { type Coverage, pageSize } from "../../../shared/contract";
import { defineRoute, HttpError, type Route } from "../../http";
import { surfacePreparation } from "../../model";
import { belongingPeriods } from "../../model/session-spans";
import { cursorParameter, identifier, param, withPage } from "../../pages";
import {
  type Bindings,
  iso,
  markSurfaceAge,
  type SelectionRead,
  scopeFilter,
} from "../../selection";
import type { SurfaceDependencies } from "../../surface-modules";
import {
  type Fleet,
  type FleetRow,
  type FleetTreeRow,
  fleetSchema,
  rosterOrders,
  treeSchema,
} from "./contract";
import { readTreeSpend, staleMs } from "./storage";
import type { FleetImport } from "./transcripts";

export { migrations, refresh } from "./storage";

const order = z.tuple([z.int(), identifier, identifier]);
const orderParameter = {
  name: "order",
  description:
    "silence (default): the longest gap between the last record and the host's newest imported record first. latest: the newest record first.",
};
const childOrder = z.tuple([identifier, identifier]);
const generationParameter = {
  name: "generation",
  description: "The generation from the live fleet receipt.",
};
const treeParameters = [
  { name: "host", required: true, description: "The placement host on the fleet row." },
  { name: "session", required: true, description: "The session identifier on the fleet row." },
  { ...generationParameter, required: true },
  {
    name: "branchHost",
    description: "The host of the expanded tree member. Supply branchSession too.",
  },
  {
    name: "branchSession",
    description: "The identifier of the expanded tree member. Supply branchHost too.",
  },
  {
    name: "checkpoint",
    description:
      "The checkpoint from the fleet page, so a tree read after a history part answers stale_generation.",
  },
  cursorParameter,
];

interface Snapshot {
  generation: string;
  observedAt: number;
  rosterState: Fleet["rosterState"];
  coverage: Coverage[];
  imports: FleetImport[];
  callFrom: number;
  callTo: number;
}
interface PlacementKey {
  host: string;
  id: string;
}
// A member's stored first record: a row once it was read, with no kind when the store holds none.
interface StoredFirst {
  firstRead: number;
  firstAt: number | null;
  firstKind: string | null;
  starter: "agent" | "scheduled" | null;
}
interface NodeRow extends PlacementKey, StoredFirst {
  rootHost: string;
  rootId: string;
  display: string;
}
interface PreparedRow extends PlacementKey, StoredFirst {
  rank: number;
  transcript: FleetRow["transcript"];
  display: string;
  issueKeys: string;
}
type Counts = Fleet["counts"];

const storedFirst = `f.host IS NOT NULL AS firstRead, f.at AS firstAt,
  f.kind AS firstKind, f.starter AS starter`;
const firstJoin = (alias: string, host: string) =>
  `LEFT JOIN fleet_member_first f ON (f.host, f.id) = (${host}, ${alias}.id)`;

function launch({ firstRead, firstAt, firstKind, starter }: StoredFirst) {
  if (!firstRead) return { launchRead: false, firstEvent: null, starter: null };
  return {
    launchRead: true,
    // A first record with no time keeps its kind; its time shows as a dash.
    firstEvent:
      firstKind === null ? null : { at: firstAt === null ? null : iso(firstAt), kind: firstKind },
    starter:
      starter === null ? null : { at: firstAt === null ? null : iso(firstAt), kind: starter },
  };
}

function snapshotFor(db: Database): Snapshot {
  const snapshot = db
    .query<
      Omit<Snapshot, "coverage" | "imports"> & { coverage: string; imports: string },
      []
    >(`SELECT generation, observed_at AS observedAt, roster_state AS rosterState, coverage, imports,
    call_from AS callFrom, call_to AS callTo FROM fleet_snapshot`)
    .get();
  if (!snapshot)
    throw new HttpError(503, "fleet_unavailable", "No live fleet refresh has finished.");
  return {
    ...snapshot,
    coverage: JSON.parse(snapshot.coverage),
    imports: JSON.parse(snapshot.imports),
  };
}

// Issue links come from the core's current memberships, placed in time by their belonging periods.
function scopedRoster(db: Database, read: SelectionRead): { sql: string; bindings: Bindings } {
  const filter =
    read.receipt.scope.kind === "all"
      ? ""
      : "WHERE EXISTS (SELECT 1 FROM scoped_members m WHERE (m.host, m.id) = (p.host, p.id))";
  const scope = scopeFilter(read.receipt.scope, { issue: "issue_key" });
  const periods = belongingPeriods(
    db,
    read.receipt.generation,
    `SELECT * FROM memberships WHERE ${scope.sql}`,
    "issue"
  );
  return {
    sql: `WITH scoped_members AS (
    SELECT DISTINCT p.host, p.id, m.issue_key FROM fleet_placements p
    JOIN (SELECT issue_key, host, session_id FROM (${periods}) WHERE from_at < $to AND to_at > $from) m
      ON (m.session_id, m.host) = (p.id, coalesce(p.source_host, p.host))
  ), roster AS (SELECT * FROM fleet_placements p ${filter})`,
    bindings: { ...read.bindings, ...scope.bindings },
  };
}

// The page reads the read model's generation, and issue links only to scope the roster.
const scopeSources = new Set(["issue links", "issue snapshots", "memberships"]);

function receiptFor(read: SelectionRead, coverage: Coverage[], participating: ReadonlySet<string>) {
  const scoped = read.receipt.scope.kind !== "all";
  return {
    ...read.receipt,
    coverage: [
      ...read.receipt.coverage.filter(
        ({ source }) => source === "read model" || (scoped && scopeSources.has(source))
      ),
      ...coverage.filter(
        ({ host, source }) =>
          host === null || source === "fleet-box-roster" || participating.has(host)
      ),
    ],
  };
}

function hostRows(
  db: Database,
  roster: { sql: string; bindings: Bindings },
  snapshot: Snapshot
): Fleet["hosts"] {
  const imports = new Map(snapshot.imports.map((entry) => [entry.host, entry]));
  return db
    .query<{ host: string; sessions: number }, Bindings>(`${roster.sql}
    SELECT source_host AS host, count(*) AS sessions FROM roster
    WHERE source_host IS NOT NULL GROUP BY source_host ORDER BY source_host`)
    .all(roster.bindings)
    .map(({ host, sessions }) => {
      const importStarted = imports.get(host)?.importStarted ?? null;
      const newestRecord = imports.get(host)?.newestRecord ?? null;
      const stale =
        importStarted === null ||
        snapshot.callTo - importStarted > staleMs ||
        (newestRecord !== null && importStarted - newestRecord > staleMs);
      return {
        host,
        importStarted: importStarted === null ? null : iso(importStarted),
        newestRecord: newestRecord === null ? null : iso(newestRecord),
        stale,
        sessions,
      };
    });
}

function nodeFor(db: Database, host: string, id: string) {
  return db
    .query<NodeRow, [string, string]>(`
    SELECT n.host, n.id, n.root_host AS rootHost, n.root_id AS rootId, n.display,
      ${storedFirst}
    FROM fleet_nodes n ${firstJoin("n", "n.host")} WHERE (n.host, n.id) = (?, ?)
  `)
    .get(host, id);
}
const treeRow = (node: Pick<NodeRow, "display"> & StoredFirst): FleetTreeRow => ({
  ...(JSON.parse(node.display) as Omit<FleetTreeRow, "launchRead" | "firstEvent" | "starter">),
  ...launch(node),
});

export function routes({ model }: Pick<SurfaceDependencies, "model">): Route[] {
  const { db } = model;
  return [
    defineRoute({
      path: "/api/fleet",
      parameters: [cursorParameter, generationParameter, orderParameter],
      schema: fleetSchema,
      summary:
        "Read the live roster: each session's last imported record, each host's newest imported record, and each session's last tool call. Launch tree detail is separate.",
      handle(context) {
        const rosterOrder = param(context.url, "order", z.enum(rosterOrders)) ?? "silence";
        const rank = rosterOrder === "silence" ? "silence_rank" : "latest_rank";
        return withPage(
          model,
          context,
          order,
          [rosterOrder],
          ({ read, after, page, checkpoint }) => {
            const snapshot = snapshotFor(db);
            const roster = scopedRoster(db, read);
            const counts = db
              .query<Counts, Bindings>(`${roster.sql} SELECT
            count(*) FILTER (WHERE registration != 'none') AS sessions,
            count(*) FILTER (WHERE registration = 'none') AS noSession,
            count(*) FILTER (WHERE registration != 'none' AND transcript = 'none') AS noTranscript,
            count(*) FILTER (WHERE transcript = 'unlinked') AS unlinked,
            count(*) FILTER (WHERE transcript = 'partial') AS partial FROM roster`)
              .get(roster.bindings)!;
            const hosts = hostRows(db, roster, snapshot);
            const participating = new Set(
              db
                .query<{ host: string }, Bindings>(`${roster.sql}
            SELECT DISTINCT host FROM roster UNION SELECT DISTINCT source_host FROM roster WHERE source_host IS NOT NULL`)
                .all(roster.bindings)
                .map(({ host }) => host)
            );
            const bind = after
              ? { ...roster.bindings, rank: after[0], afterHost: after[1], afterId: after[2] }
              : roster.bindings;
            const rows = db
              .query<PreparedRow, Bindings>(`${roster.sql}
            SELECT p.${rank} AS rank, p.host, p.id, p.transcript, p.display,
              ${storedFirst},
              (SELECT json_group_array(issue_key ORDER BY issue_key) FROM scoped_members m
                WHERE (m.host, m.id) = (p.host, p.id)) AS issueKeys
            FROM roster p ${firstJoin("p", "p.source_host")}
            ${after ? `WHERE (p.${rank}, p.host, p.id) > ($rank, $afterHost, $afterId)` : ""}
            ORDER BY p.${rank}, p.host, p.id LIMIT ${pageSize + 1}`)
              .all(bind);
            return {
              receipt: markSurfaceAge(
                receiptFor(read, snapshot.coverage, participating),
                surfacePreparation(db, "fleet")
              ),
              observedAt: iso(snapshot.observedAt),
              checkpoint,
              rosterState: snapshot.rosterState,
              order: rosterOrder,
              repeatWindow: { from: iso(snapshot.callFrom), to: iso(snapshot.callTo) },
              counts,
              hosts,
              sessions: page(
                rows,
                ({ rank, host, id }) => [rank, host, id],
                ({ display, issueKeys, ...row }) => {
                  const fields = JSON.parse(display) as Omit<
                    FleetRow,
                    "issueKeys" | "launchRead" | "firstEvent" | "starter"
                  >;
                  return {
                    ...fields,
                    // A placement with no matched transcript has no first record to read.
                    ...(row.transcript === "matched" || row.transcript === "partial"
                      ? launch(row)
                      : { launchRead: true, firstEvent: null, starter: null }),
                    issueKeys: JSON.parse(issueKeys),
                  };
                }
              ),
            };
          },
          param(context.url, "generation", identifier),
          { name: "fleet" }
        );
      },
    }),
    defineRoute({
      path: "/api/fleet/tree",
      schema: treeSchema,
      parameters: treeParameters,
      summary:
        "Open a live session's recorded launch tree. Read its price estimate and one page of immediate children.",
      handle(context) {
        const host = param(context.url, "host", identifier, true);
        const session = param(context.url, "session", identifier, true);
        const branchHost = param(context.url, "branchHost", identifier);
        const branchSession = param(context.url, "branchSession", identifier);
        if ((branchHost === undefined) !== (branchSession === undefined))
          throw new HttpError(
            400,
            "invalid_branch",
            "Supply both the branch host and session identifier."
          );
        const generation = param(context.url, "generation", identifier, true);
        return withPage(
          model,
          context,
          childOrder,
          [host, session, branchHost ?? "", branchSession ?? ""],
          ({ read, after, page, checkpoint }) => {
            const snapshot = snapshotFor(db);
            const scoped = scopedRoster(db, read);
            const placement = db
              .query<{ sourceHost: string | null }, Bindings>(`${scoped.sql}
            SELECT source_host AS sourceHost FROM roster WHERE (host, id) = ($host, $id)`)
              .get({ ...scoped.bindings, host, id: session });
            const node = placement?.sourceHost ? nodeFor(db, placement.sourceHost, session) : null;
            const root = node && nodeFor(db, node.rootHost, node.rootId);
            if (!root)
              throw new HttpError(
                404,
                "tree_not_found",
                "No recorded launch tree matches this live session in the selected scope."
              );
            const branch =
              branchHost !== undefined && branchSession !== undefined
                ? nodeFor(db, branchHost, branchSession)
                : root;
            if (!branch || branch.rootHost !== root.host || branch.rootId !== root.id)
              throw new HttpError(
                404,
                "branch_not_found",
                "The member is not in this launch tree."
              );
            const bind: Bindings = after
              ? { host: branch.host, id: branch.id, afterHost: after[0], afterId: after[1] }
              : { host: branch.host, id: branch.id };
            const children = db
              .query<Pick<NodeRow, "host" | "id" | "display"> & StoredFirst, Bindings>(`
            SELECT n.host, n.id, n.display, ${storedFirst}
            FROM fleet_nodes n ${firstJoin("n", "n.host")}
            WHERE (n.parent_host, n.parent_id) = ($host, $id)
            ${after ? "AND (n.host, n.id) > ($afterHost, $afterId)" : ""} ORDER BY n.host, n.id LIMIT ${pageSize + 1}`)
              .all(bind);
            const participating = new Set(
              db
                .query<{ host: string }, [string, string]>(
                  "SELECT DISTINCT host FROM fleet_nodes WHERE (root_host, root_id) = (?, ?)"
                )
                .all(root.host, root.id)
                .map(({ host }) => host)
            );
            participating.add(host);
            return {
              receipt: markSurfaceAge(
                receiptFor(read, snapshot.coverage, participating),
                surfacePreparation(db, "fleet")
              ),
              checkpoint,
              root: treeRow(root),
              spend: readTreeSpend(db, root, read.from, read.to),
              children: page(
                children,
                ({ host, id }) => [host, id],
                (child) => treeRow(child)
              ),
            };
          },
          generation,
          { name: "fleet", checkpoint: param(context.url, "checkpoint", identifier) }
        );
      },
    }),
  ];
}
