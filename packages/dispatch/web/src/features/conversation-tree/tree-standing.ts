import { isRemoved } from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import { rowIdOf } from "./row-id";

function rowOf(node: ConversationNode): string {
  return rowIdOf(node.kind, node.id);
}

export function keepStanding(
  nodes: readonly ConversationNode[],
  previous: readonly ConversationNode[],
  needed: ReadonlySet<string>
): readonly ConversationNode[] {
  if (needed.size === 0) return nodes;
  const present = new Set(nodes.map(rowOf));
  const missing = previous.filter((node) => needed.has(rowOf(node)) && !present.has(rowOf(node)));
  if (missing.length === 0) return nodes;
  const kept = [...nodes];
  for (const node of missing) {
    let after = -1;
    for (let index = previous.indexOf(node) - 1; index >= 0; index -= 1) {
      const before = previous[index];
      if (before === undefined) continue;
      const found = kept.findIndex((each) => rowOf(each) === rowOf(before));
      if (found !== -1) {
        after = found;
        break;
      }
    }
    kept.splice(after + 1, 0, isRemoved(node.state) ? node : { ...node, state: "withdrawn" });
  }
  return kept;
}
