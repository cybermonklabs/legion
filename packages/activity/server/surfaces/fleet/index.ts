import type { Database } from "bun:sqlite";
import { z } from "zod";
import { type Coverage, pageSize } from "../../../shared/contract";
import { defineRoute, HttpError, type Route } from "../../http";
import { cursorParameter, identifier, param, withPage } from "../../pages";
import { type Bindings, iso, type SelectionRead, scopeFilter } from "../../selection";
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
  cursorParameter,
];

interface Snapshot {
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
interface NodeRow extends PlacementKey {
  rootHost: string;
  rootId: string;
  display: string;
}
interface PreparedRow extends PlacementKey {
  rank: number;
  display: string;
  issueKeys: string;
}
interface Counts {
  total: number;
  noTranscript: number;
  noSession: number;
}

function snapshotFor(db: Database, read: SelectionRead): Snapshot {
  const snapshot = db
    .query<
      Omit<Snapshot, "coverage" | "imports"> & { coverage: string; imports: string },
      [string]
    >(`SELECT observed_at AS observedAt, roster_state AS rosterState, coverage, imports,
    call_from AS callFrom, call_to AS callTo FROM fleet_snapshot WHERE generation = ?`)
    .get(read.receipt.generation);
  if (!snapshot)
    throw new HttpError(503, "fleet_unavailable", "No live fleet refresh has finished.");
  return {
    ...snapshot,
    coverage: JSON.parse(snapshot.coverage),
    imports: JSON.parse(snapshot.imports),
  };
}

function scopedRoster(read: SelectionRead) {
  const filter =
    read.receipt.scope.kind === "all"
      ? ""
      : "WHERE EXISTS (SELECT 1 FROM scoped_members m WHERE (m.host, m.id) = (p.host, p.id))";
  const scope = scopeFilter(read.receipt.scope, { issue: "issue_key" });
  return `WITH scoped_members AS (
    SELECT host, id, issue_key FROM fleet_issue_links
    WHERE ${scope.sql} AND started_at < $to AND (ended_at IS NULL OR ended_at >= $from)
  ), roster AS (SELECT * FROM fleet_placements p ${filter})`;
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
          host === null ||
          source === "fleet-box-roster" ||
          source === "fleet-pod-roster" ||
          participating.has(host)
      ),
    ],
  };
}

function hostRows(
  db: Database,
  roster: string,
  read: SelectionRead,
  snapshot: Snapshot
): Fleet["hosts"] {
  const imports = new Map(snapshot.imports.map((entry) => [entry.host, entry]));
  return db
    .query<{ host: string; sessions: number }, Bindings>(`${roster}
    SELECT source_host AS host, count(*) AS sessions FROM roster
    WHERE source_host IS NOT NULL GROUP BY source_host ORDER BY source_host`)
    .all(read.bindings)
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
    SELECT host, id, root_host AS rootHost, root_id AS rootId, display FROM fleet_nodes
    WHERE (host, id) = (?, ?)
  `)
    .get(host, id);
}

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
          ({ read, after, page }) => {
            const snapshot = snapshotFor(db, read);
            const roster = scopedRoster(read);
            const counts = db
              .query<Counts, Bindings>(`${roster} SELECT count(*) AS total,
            count(*) FILTER (WHERE source_host IS NULL) AS noTranscript,
            count(*) FILTER (WHERE json_extract(display, '$.registration') = 'none') AS noSession
            FROM roster`)
              .get(read.bindings)!;
            const hosts = hostRows(db, roster, read, snapshot);
            const participating = new Set(
              db
                .query<{ host: string }, Bindings>(`${roster}
            SELECT DISTINCT host FROM roster UNION SELECT DISTINCT source_host FROM roster WHERE source_host IS NOT NULL`)
                .all(read.bindings)
                .map(({ host }) => host)
            );
            const bind = after
              ? { ...read.bindings, rank: after[0], afterHost: after[1], afterId: after[2] }
              : read.bindings;
            const rows = db
              .query<PreparedRow, Bindings>(`${roster}
            SELECT p.${rank} AS rank, p.host, p.id, p.display,
              (SELECT json_group_array(issue_key ORDER BY issue_key) FROM scoped_members m
                WHERE (m.host, m.id) = (p.host, p.id)) AS issueKeys
            FROM roster p ${after ? `WHERE (p.${rank}, p.host, p.id) > ($rank, $afterHost, $afterId)` : ""}
            ORDER BY p.${rank}, p.host, p.id LIMIT ${pageSize + 1}`)
              .all(bind);
            return {
              receipt: receiptFor(read, snapshot.coverage, participating),
              observedAt: iso(snapshot.observedAt),
              rosterState: snapshot.rosterState,
              order: rosterOrder,
              repeatWindow: { from: iso(snapshot.callFrom), to: iso(snapshot.callTo) },
              counts,
              hosts,
              sessions: page(
                rows,
                ({ rank, host, id }) => [rank, host, id],
                ({ display, issueKeys }) => ({
                  ...(JSON.parse(display) as Omit<FleetRow, "issueKeys">),
                  issueKeys: JSON.parse(issueKeys),
                })
              ),
            };
          },
          param(context.url, "generation", identifier)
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
          ({ read, after, page }) => {
            const snapshot = snapshotFor(db, read);
            const placement = db
              .query<{ sourceHost: string | null }, Bindings>(`${scopedRoster(read)}
            SELECT source_host AS sourceHost FROM roster WHERE (host, id) = ($host, $id)`)
              .get({ ...read.bindings, host, id: session });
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
              .query<Pick<NodeRow, "host" | "id" | "display">, Bindings>(`
            SELECT host, id, display FROM fleet_nodes WHERE (parent_host, parent_id) = ($host, $id)
            ${after ? "AND (host, id) > ($afterHost, $afterId)" : ""} ORDER BY host, id LIMIT ${pageSize + 1}`)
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
              receipt: receiptFor(read, snapshot.coverage, participating),
              root: JSON.parse(root.display) as FleetTreeRow,
              spend: readTreeSpend(db, root, read.from, read.to, {
                from: snapshot.callFrom,
                to: snapshot.callTo,
              }),
              children: page(
                children,
                ({ host, id }) => [host, id],
                ({ display }) => JSON.parse(display) as FleetTreeRow
              ),
            };
          },
          generation
        );
      },
    }),
  ];
}
