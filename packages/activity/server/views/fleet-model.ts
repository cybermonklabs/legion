import type {
  FleetActivity,
  FleetCall,
  FleetNode,
  FleetPlacement,
  FleetRow,
  FleetStarter,
  FleetTree,
  FleetUsage,
} from "../../shared/fleet";
import type { SessionTie } from "../../shared/types";

export interface FleetSession {
  id: string;
  parentId: string | null;
  title: string;
}

interface FleetInput {
  imports?: ReadonlyMap<string, { at: number; covered: ReadonlySet<string> }>;
  newerLocalFiles?: ReadonlySet<string>;
  quietMs: number;
  roster: FleetPlacement[];
  sessions: FleetSession[];
  people: ReadonlySet<string>;
  activity?: ReadonlyMap<string, FleetActivity>;
  lastCalls?: ReadonlyMap<string, FleetCall>;
  ties?: ReadonlyMap<string, SessionTie[]>;
  usage?: ReadonlyMap<string, FleetUsage>;
}

export function buildFleet({
  imports,
  newerLocalFiles,
  quietMs,
  roster,
  sessions,
  people,
  activity,
  lastCalls,
  ties,
  usage,
}: FleetInput) {
  const byId = new Map(sessions.map((session) => [session.id, session]));
  const live = new Map(roster.map((row) => [row.id, row]));
  const parents = new Map<string, string>();
  for (const { id, parentId } of sessions) {
    if (!parentId) continue;
    let next: string | undefined = parentId;
    while (next && next !== id) next = parents.get(next);
    if (!next) parents.set(id, parentId);
  }
  const children = new Map<string, string[]>();
  for (const [id, parentId] of parents) {
    const existing = children.get(parentId);
    if (existing) existing.push(id);
    else children.set(parentId, [id]);
  }

  let quietCount = 0;
  const rows: FleetRow[] = roster.map((placement) => {
    const { id } = placement;
    const parentId = placement.fan ? undefined : parents.get(id);
    const starter: FleetStarter = parentId
      ? {
          kind: "parent",
          id: parentId,
          title: live.get(parentId)?.title || byId.get(parentId)?.title || null,
        }
      : !placement.fan && people.has(id)
        ? { kind: "typed" }
        : { kind: "unknown" };
    const lastActivity = activity?.get(id) ?? null;
    const frontier = imports?.get(placement.host);
    const sameHost = lastActivity && (!lastActivity.host || lastActivity.host === placement.host);
    const activityCoverage: FleetRow["activityCoverage"] =
      sameHost && frontier && frontier.at - lastActivity.at <= quietMs
        ? "current"
        : newerLocalFiles?.has(id)
          ? "unimported"
          : sameHost && frontier?.covered.has(id)
            ? "quiet"
            : "unknown";
    const quiet = activityCoverage === "quiet";
    if (quiet) quietCount++;
    return {
      ...placement,
      title: placement.title || byId.get(id)?.title || "Unnamed session",
      starter,
      lastActivity,
      lastCall: lastCalls?.get(id) ?? null,
      quiet,
      activityCoverage,
      ties: ties?.get(id) ?? [],
    };
  });

  const roots = new Set<string>();
  for (const { id } of roster) {
    let root = id;
    for (let parent = parents.get(root); parent; parent = parents.get(root)) root = parent;
    if (children.has(root)) roots.add(root);
  }
  const trees: FleetTree[] = [];
  for (const rootId of roots) {
    let total = 0;
    let running = 0;
    let dollars = 0;
    let priced = 0;
    let unpriced = 0;
    const makeNode = (id: string): FleetNode => {
      const placement = live.get(id);
      const spend = usage?.get(id);
      total++;
      if (placement) running++;
      if (spend) {
        dollars += spend.usd;
        priced += spend.priced;
        unpriced += spend.unpriced;
      }
      return {
        id,
        title: placement?.title || byId.get(id)?.title || "Unnamed session",
        running: Boolean(placement),
        children: (children.get(id) ?? []).map(makeNode),
      };
    };
    const root = makeNode(rootId);
    trees.push({
      root,
      descendants: total - 1,
      running,
      usage: priced || unpriced ? { usd: dollars, priced, unpriced } : null,
    });
  }
  trees.sort((a, b) => b.descendants - a.descendants || a.root.title.localeCompare(b.root.title));
  return { rows, trees, quietCount };
}
