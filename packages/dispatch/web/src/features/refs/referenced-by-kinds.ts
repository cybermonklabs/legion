import type { GraphEdge } from "@legion/contracts";
import { compiledBlockSchema } from "../doc/schema";

const NODE_LABELS: Record<GraphEdge["node"]["kind"], string> = {
  artifact: "Artifact",
  ask: "Ask",
  block: "Artifact",
  comment: "Comment",
  component: "Component",
  constraint: "constraint",
  interaction: "interaction",
  issue: "Issue",
  lens: "lens",
  lens_kind: "lens_kind",
  message: "Message",
  message_block: "Message",
  page: "Agent page",
  person: "Person",
  result: "Result",
  risk: "risk",
  role: "Agent",
  session: "Session",
};

const FINDING_ID_PREFIX = "lens/";

export function nodeLabel(node: Pick<GraphEdge["node"], "id" | "kind">): string {
  return node.id.startsWith(FINDING_ID_PREFIX) ? "Finding" : NODE_LABELS[node.kind];
}

export const RENDERED_EDGE_KINDS: Record<GraphEdge["kind"], true> = {
  affects: true,
  anchored_to: true,
  answers: true,
  attached_to: true,
  authored_by: true,
  blocked_by: true,
  changed_by_run: true,
  child_of: true,
  constrained_by: true,
  depends_on: true,
  followed_by: true,
  has_kind: true,
  mentions: true,
  owned_by: true,
  part_of: true,
  prevented_by: true,
  replies_to: true,
  triggered_by: true,
};

export const MANIFEST_EDGE_KINDS = new Set(
  compiledBlockSchema.types.flatMap((type) =>
    Object.entries(type.attributes)
      .filter(([, attribute]) => attribute.kind === "block[]")
      .map(([name]) => name)
  )
);

export function drawsEdge(edge: GraphEdge): boolean {
  return (
    (Object.hasOwn(RENDERED_EDGE_KINDS, edge.kind) || MANIFEST_EDGE_KINDS.has(edge.kind)) &&
    Object.hasOwn(NODE_LABELS, edge.node.kind)
  );
}

const EDGE_KINDS: readonly string[] = [
  ...new Set([...Object.keys(RENDERED_EDGE_KINDS), ...MANIFEST_EDGE_KINDS]),
].sort();
const NODE_KINDS: readonly string[] = Object.keys(NODE_LABELS).sort();

export function drawnKinds(): { edgeKinds: string[]; nodeKinds: string[] } {
  return { edgeKinds: [...EDGE_KINDS], nodeKinds: [...NODE_KINDS] };
}
