import type { IssueAskRow } from "@legion/contracts";
import { buildDispatchReference } from "../refs/routes";
import type { TreeRow } from "./assemble";

export function rowReference(
  row: Pick<TreeRow, "kind" | "node">,
  issueKey: string,
  asks: readonly IssueAskRow[] | undefined
): string | undefined {
  const { node } = row;
  if (row.kind === "answer") {
    const block = asks?.find((ask) => ask.id === node.id)?.answer?.id;
    return block === undefined || block === ""
      ? undefined
      : buildDispatchReference({ block: { id: block }, id: node.id, key: issueKey, kind: "ask" });
  }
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
