import type { Database } from "bun:sqlite";
import { z } from "zod";
import { type Coverage, pageSize } from "../../../shared/contract";
import { defineRoute, HttpError, type Route } from "../../http";
import { cursorParameter, identifier, param, withPage } from "../../pages";
import { type Bindings, iso, type SelectionRead, scopeFilter } from "../../selection";
import type { SurfaceDependencies } from "../../surface-modules";
import { type Fleet, type FleetRow, type FleetTreeRow, fleetSchema, treeSchema } from "./contract";
import { quietMinutes, readTreeSpend } from "./storage";

export { migrations, refresh } from "./storage";

const order = z.tuple([z.int(), identifier, identifier]);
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
  coverage: Coverage[];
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
  priority: number;
  display: string;
  issueKeys: string;
}
interface Counts {
  total: number;
  quiet: number;
  unknown: number;
  noTranscript: number;
}

function snapshotFor(db: Database, read: SelectionRead): Snapshot {
  const snapshot = db
    .query<
      Omit<Snapshot, "coverage"> & { coverage: string },
      [string]
    >(`SELECT observed_at AS observedAt, coverage,
    call_from AS callFrom, call_to AS callTo FROM fleet_snapshot WHERE generation = ?`)
    .get(read.receipt.generation);
  if (!snapshot)
    throw new HttpError(503, "fleet_unavailable", "No live fleet refresh has finished.");
  const coverage: Coverage[] = JSON.parse(snapshot.coverage);
  return { ...snapshot, coverage };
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

function receiptFor(read: SelectionRead, coverage: Coverage[], participating: ReadonlySet<string>) {
  return {
    ...read.receipt,
    coverage: [
      ...read.receipt.coverage,
      ...coverage.filter(
        ({ host, source }) =>
          host === null || source === "fleet-box-roster" || participating.has(host)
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
  const imports = new Map(
    snapshot.coverage
      .filter(({ source, host }) => source === "Fleet transcript imports" && host !== null)
      .map((receipt) => [receipt.host, receipt])
  );
  return db
    .query<{ host: string; sourceHost: string; sessions: number }, Bindings>(`${roster}
    SELECT host, coalesce(source_host, host) AS sourceHost, count(*) AS sessions
    FROM roster GROUP BY host, sourceHost ORDER BY host, sourceHost`)
    .all(read.bindings)
    .reduce<Fleet["hosts"]>((hosts, row) => {
      const receipt = imports.get(row.sourceHost);
      const latest = hosts.at(-1);
      const through = receipt?.through ?? null;
      const state =
        through === null
          ? "unknown"
          : receipt?.state === "complete" && Date.parse(through) >= snapshot.callTo
            ? "complete"
            : "partial";
      if (latest?.host === row.host) {
        latest.sessions += row.sessions;
        if (latest.through === null || through === null) {
          latest.through = null;
          latest.state = "unknown";
        } else {
          if (through < latest.through) latest.through = through;
          if (state !== "complete") latest.state = state;
        }
      } else hosts.push({ host: row.host, through, state, sessions: row.sessions });
      return hosts;
    }, []);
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
      parameters: [cursorParameter, generationParameter],
      schema: fleetSchema,
      summary:
        "Read the live roster, import freshness and last recorded tool calls. Launch tree detail is separate.",
      handle(context) {
        return withPage(
          model,
          context,
          order,
          [],
          ({ read, after, page }) => {
            const snapshot = snapshotFor(db, read);
            const roster = scopedRoster(read);
            const counts = db
              .query<Counts, Bindings>(`${roster} SELECT count(*) AS total,
            count(*) FILTER (WHERE activity_state = 'quiet') AS quiet,
            count(*) FILTER (WHERE activity_state = 'unknown') AS unknown,
            count(*) FILTER (WHERE source_host IS NULL) AS noTranscript FROM roster`)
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
              ? { ...read.bindings, priority: after[0], afterHost: after[1], afterId: after[2] }
              : read.bindings;
            const rows = db
              .query<PreparedRow, Bindings>(`${roster}
            SELECT p.priority, p.host, p.id, p.display,
              (SELECT json_group_array(issue_key ORDER BY issue_key) FROM scoped_members m
                WHERE (m.host, m.id) = (p.host, p.id)) AS issueKeys
            FROM roster p ${after ? "WHERE (p.priority, p.host, p.id) > ($priority, $afterHost, $afterId)" : ""}
            ORDER BY p.priority, p.host, p.id LIMIT ${pageSize + 1}`)
              .all(bind);
            return {
              receipt: receiptFor(read, snapshot.coverage, participating),
              observedAt: iso(snapshot.observedAt),
              quietMinutes,
              repeatWindow: { from: iso(snapshot.callFrom), to: iso(snapshot.callTo) },
              counts,
              hosts,
              sessions: page(
                rows,
                ({ priority, host, id }) => [priority, host, id],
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
              spend: readTreeSpend(db, root, read.from, read.to, snapshot.callTo),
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
