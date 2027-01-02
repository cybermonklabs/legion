import { buildDispatchReference } from "../refs/routes";
import type { ConversationNode } from "./conversation-wire";

export function documentReference(id: string): string | undefined {
  const [, key, slug, block] = id.match(/^([^/#]+)\/([^/#]+)(?:#(.+))?$/) ?? [];
  if (key === undefined || slug === undefined) return undefined;
  const at = block === undefined ? {} : { block: { id: block } };
  return buildDispatchReference(
    slug === "spec" ? { key, kind: "spec", ...at } : { key, kind: "artifact", slug, ...at }
  );
}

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
      return documentReference(node.id);
    case "issue":
      return buildDispatchReference({ key: node.id, kind: "issue" });
    default:
      return undefined;
  }
}
