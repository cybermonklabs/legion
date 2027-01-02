import { buildDispatchReference } from "../refs/routes";
import type { ConversationNode } from "./conversation-wire";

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
    case "artifact":
    case "block":
    case "issue":
      return `dispatch://${node.id}`;
    default:
      return undefined;
  }
}
