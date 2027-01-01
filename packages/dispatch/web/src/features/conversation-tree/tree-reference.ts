import { buildDispatchReference } from "../refs/routes";
import type { ConversationNode } from "./conversation-wire";

/** The Dispatch reference a reader copies from a row of the tree, or none for a node that has no reference of its own. */
export function rowReference(
  node: Pick<ConversationNode, "id" | "kind">,
  issueKey: string
): string | undefined {
  switch (node.kind) {
    case "ask":
    case "comment":
    case "message":
      return buildDispatchReference({ id: node.id, key: issueKey, kind: node.kind });
    case "check":
    case "requirement":
      return buildDispatchReference({ id: node.id, kind: node.kind });
    default:
      return undefined;
  }
}
