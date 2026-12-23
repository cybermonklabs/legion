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

export interface PodRecord {
  at: number;
  startedAt: number;
  sourceHost: string;
}

interface FleetInput {
  to: number;
  hours?: number;
  dispatchOrigin?: string;
  imports?: ReadonlyMap<string, { at: number; covered: ReadonlySet<string> }>;
  podRecords?: ReadonlyMap<string, PodRecord>;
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
  to,
  hours = 24,
  dispatchOrigin,
  imports,
  podRecords,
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
  const timelineWindow = hours <= 6 ? 6 : hours <= 24 ? 24 : hours <= 72 ? 72 : 168;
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
    const hostImport =
      lastActivity && (!lastActivity.host || lastActivity.host === placement.host)
        ? imports?.get(placement.host)
        : undefined;
    const podRecord = podRecords?.get(id);
    const matchedPod =
      lastActivity &&
      podRecord &&
      lastActivity.host === podRecord.sourceHost &&
      lastActivity.at >= podRecord.startedAt
        ? podRecord
        : undefined;
    const frontierAt = hostImport?.at ?? matchedPod?.at;
    const activityCoverage: FleetRow["activityCoverage"] =
      lastActivity && frontierAt !== undefined && frontierAt - lastActivity.at <= quietMs
        ? to - frontierAt <= 3_600_000
          ? "current"
          : "near-import"
        : newerLocalFiles?.has(id)
          ? "unimported"
          : hostImport?.covered.has(id) || matchedPod
            ? "quiet"
            : "unknown";
    const quiet = activityCoverage === "quiet";
    if (quiet) quietCount++;
    const issueTies =
      ties
        ?.get(id)
        ?.toSorted(
          (a, b) =>
            Number(b.level === "direct") - Number(a.level === "direct") ||
            a.issueKey.localeCompare(b.issueKey)
        ) ?? [];
    const issue = issueTies[0]?.issueKey;
    const livePath = `/agents/${encodeURIComponent(id)}/live`;
    return {
      ...placement,
      title: placement.title || byId.get(id)?.title || "Unnamed session",
      starter,
      lastActivity,
      lastCall: lastCalls?.get(id) ?? null,
      quiet,
      activityCoverage,
      ties: issueTies,
      links: {
        live: dispatchOrigin
          ? new URL(livePath, dispatchOrigin).href
          : `dispatch://agent/${encodeURIComponent(id)}`,
        timeline: issue
          ? `/timeline?root=${encodeURIComponent(issue)}&related=&hours=${timelineWindow}`
          : null,
      },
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
