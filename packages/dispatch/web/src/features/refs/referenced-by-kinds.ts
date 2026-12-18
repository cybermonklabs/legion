import type { GraphEdge } from "../../api/types";
import { compiledBlockSchema } from "../doc/schema";

/** What a list of what references a node draws (`drawsEdge`): the citing node kinds it knows,
 *  each with its label, and the edge kinds it knows. A module of its own, whose one import at run
 *  time is the manifest the page was built with, so a script run by Bun reads the same sets and
 *  runs the same predicate with no React. */

/** Every node kind a read of the graph answers, which `GraphNode.kind` names, each with the
 *  word the panel reads it under. A kind a newer build adds is skipped where it is met, since no
 *  read answers a node of a kind its own build does not resolve. */
export const NODE_LABELS: Record<GraphEdge["node"]["kind"], string> = {
  artifact: "Artifact",
  ask: "Ask",
  // A part of an ask, and a block of a comment or a message, read as the item that holds it, as
  // the `block` below does (`blockItem`); the server answers each as a node of kind `block`.
  ask_block: "Ask",
  // A block of a document that cites a node shows as the document holding it, linked to the
  // block; a part of an ask, or a block of a comment or message, shows as its item
  // (`blockItem`).
  block: "Artifact",
  comment: "Comment",
  comment_block: "Comment",
  component: "Component",
  // A constraint, a run of the command bar, a kind of the lens catalogue, a lens, a finding of a
  // lens and a risk read under the kind's own name until cybermonklabs/legion#2813 gives them the
  // words a person reads.
  constraint: "constraint",
  interaction: "interaction",
  issue: "Issue",
  lens: "lens",
  lens_block: "lens_block",
  lens_kind: "lens_kind",
  message: "Message",
  message_block: "Message",
  // The page of a role, or of a session that claimed none: it reads as whose page it is,
  // because a reader opens the agent and not the page.
  page: "Agent page",
  person: "Person",
  result: "Result",
  risk: "risk",
  // A role is the agent Dispatch keeps across a restart, and a session is one run of one.
  role: "Agent",
  session: "Session",
};

/** Every structural edge kind the page renders: all the ones `GraphEdgeKind` names. */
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

/** The other kinds the page renders: the edge kinds the `block[]` attributes of the manifest
 *  this page was built with make, each such attribute's name, as Go's `pmdoc.LinkKinds` reads
 *  them. A kind only a newer build's manifest declares is not among them, so the page leaves it
 *  out rather than draw it under another edge's label. */
export const MANIFEST_EDGE_KINDS = new Set(
  compiledBlockSchema.types.flatMap((type) =>
    Object.entries(type.attributes)
      .filter(([, attribute]) => attribute.kind === "block[]")
      .map(([name]) => name)
  )
);

/** Whether a list of what references a node draws `edge`. During a release a newer Dispatch can
 *  answer with an edge kind, or a node kind at the other end, that this page does not know; every
 *  such list - `ReferencedBy.tsx`, and a focused row's in Details (`NodeReferences.tsx`) - leaves
 *  that edge out rather than draw it under another edge's label. */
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

/** The edge kinds and the citing node kinds of every edge `drawsEdge` draws, each sorted and
 *  named once, in lists of the caller's own. A read of one page of an issue's Referenced by list
 *  names them as its `kind` and `node_kind`, so the server lists only the rows this page draws: a
 *  newer server's kind is no row of a page that would leave it out, and the page's count is of the
 *  rows it draws. */
export function drawnKinds(): { edgeKinds: string[]; nodeKinds: string[] } {
  return { edgeKinds: [...EDGE_KINDS], nodeKinds: [...NODE_KINDS] };
}
