import type { TimelineData, TimelineMarker, TimelineSession } from "../../../../shared/timeline";
import type { IssueNode, Tree } from "../../../../shared/types";

export type Lane =
  | { id: string; depth: number; issue: IssueNode; markers: TimelineMarker[]; sessionCount: number }
  | {
      id: string;
      depth: number;
      session: TimelineSession;
      markers: TimelineMarker[];
      label: string;
      childCount: number;
      childrenShown: boolean;
    };

export function timelineRows(tree: Tree, data: TimelineData, collapsed: ReadonlySet<string>) {
  const markers = new Map<string, TimelineMarker[]>();
  for (const marker of data.markers) {
    const list = markers.get(marker.issueKey);
    if (list) list.push(marker);
    else markers.set(marker.issueKey, [marker]);
  }
  const sessions = new Map<string, TimelineSession[]>();
  for (const session of data.sessions) {
    const key = session.tie.issueKey;
    const list = sessions.get(key);
    if (list) list.push(session);
    else sessions.set(key, [session]);
  }
  const issues = new Map(tree.nodes.map((issue) => [issue.key, issue]));
  const lanes: Lane[] = [];
  const rendered = new Set<string>();
  function issueRows(key: string, depth: number) {
    const issue = issues.get(key);
    if (!issue || rendered.has(key)) return;
    rendered.add(key);
    const attached = sessions.get(key) ?? [];
    lanes.push({
      id: key,
      depth,
      issue,
      markers: markers.get(key) ?? [],
      sessionCount: attached.length,
    });
    if (!collapsed.has(key)) {
      const byId = new Set(attached.map((session) => `${session.host}/${session.id}`));
      const byParent = new Map<string, TimelineSession[]>();
      for (const session of attached) {
        if (!session.parentId) continue;
        const parent = `${session.host}/${session.parentId}`;
        const siblings = byParent.get(parent);
        if (siblings) siblings.push(session);
        else byParent.set(parent, [session]);
      }
      const seen = new Set<string>();
      function sessionRow(
        session: TimelineSession,
        level: number,
        parentLabel?: string,
        visible = true
      ) {
        const identity = `${session.host}/${session.id}`;
        if (seen.has(identity)) return;
        seen.add(identity);
        const id = `${key}/${identity}`;
        const children = byParent.get(identity) ?? [];
        const childrenShown = children.length < 5 !== collapsed.has(id);
        const label = session.label.startsWith(`${parentLabel}.`)
          ? session.label.slice((parentLabel?.length ?? 0) + 1)
          : session.label.replace(/^Legion (.+) · [A-Z0-9]+-\d+$/, "$1");
        if (visible)
          lanes.push({
            id,
            depth: level,
            session,
            markers: session.markers,
            label,
            childCount: children.length,
            childrenShown,
          });
        for (const child of children)
          sessionRow(child, level + 1, session.label, visible && childrenShown);
      }
      for (const session of attached) {
        if (!session.parentId || !byId.has(`${session.host}/${session.parentId}`))
          sessionRow(session, depth + 1);
      }
      for (const session of attached) sessionRow(session, depth + 1);
    }
    for (const child of issue.children) issueRows(child, depth + 1);
  }
  issueRows(tree.root, 0);
  for (const key of tree.relatedRoots) issueRows(key, 0);
  return lanes;
}
