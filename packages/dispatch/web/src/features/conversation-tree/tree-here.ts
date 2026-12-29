import { useQuery } from "@tanstack/react-query";

import { primarySpec } from "../../api/issue-cache";
import { issueQuery } from "../../api/queries";
import type { Artifact } from "../../api/types";
import { parseIssuePath, routeIsConversationTree } from "../refs/page-routes";
import { conversationTreeKey } from "./conversation-wire";
import type { ConversationPages } from "./useConversationTree";

/** What the Spec, Verification and Decisions tabs draw with the switch on: the tree's view, today's
    panel, or nothing while the read that decides it is out. */
export type TreeViewsDrawn = "tree" | "today" | "wait";

/** Whether an issue's spec document holds words: its newest version is not empty. A version that
    does not give its size is taken to hold words, so an older document keeps its panel. */
export function holdsSpecDocument(spec: Artifact | undefined): boolean {
  let newest: NonNullable<Artifact["versions"]>[number] | undefined;
  for (const version of spec?.versions ?? []) {
    if (newest === undefined || version.number > newest.number) newest = version;
  }
  return newest !== undefined && (newest.size === undefined || newest.size > 0);
}

export function holdsRequirement(read: ConversationPages): boolean {
  return read.pages.some((page) => page.nodes.some((node) => node.kind === "requirement"));
}

/** The tree's view where the tree holds a requirement or the issue has no spec document; today's
    panel otherwise, and where the read failed. While the read is out on an issue with a spec
    document neither is drawn, so nothing drawn is then replaced. */
export function treeViewsDrawn(
  switched: boolean,
  specHeld: boolean,
  requirement: boolean | undefined,
  failed: boolean
): TreeViewsDrawn {
  if (!switched) return "today";
  if (!specHeld) return "tree";
  if (failed) return "today";
  if (requirement === undefined) return "wait";
  return requirement ? "tree" : "today";
}

/** Whether the page at this address draws the tree, and so no margin: the Conversation tab with
    the switch on, and the Spec, Verification and Decisions tabs where they draw the tree's view.
    It reads only what the page has already read. */
export function useConversationTreeHere(pathname: string, search: string): boolean {
  const switched = routeIsConversationTree(pathname, search);
  const route = switched ? parseIssuePath(pathname, search) : undefined;
  const key = route?.key;
  const specHeld = useQuery({
    ...issueQuery(key),
    enabled: false,
    select: (issue) => holdsSpecDocument(primarySpec(issue)),
  }).data;
  const tree = useQuery<ConversationPages, Error, boolean>({
    enabled: false,
    queryKey: conversationTreeKey(key ?? ""),
    select: holdsRequirement,
  });
  if (route !== undefined && route.kind !== "conversation") {
    const failed = tree.isError && tree.data === undefined;
    return treeViewsDrawn(true, specHeld ?? true, tree.data, failed) === "tree";
  }
  return switched;
}
