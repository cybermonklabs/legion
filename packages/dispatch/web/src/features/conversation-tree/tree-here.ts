import { useQuery } from "@tanstack/react-query";

import { primarySpec } from "../../api/issue-cache";
import { issueQuery } from "../../api/queries";
import type { Artifact } from "../../api/types";
import { parseIssuePath, routeIsConversationTree } from "../refs/page-routes";
import { conversationTreeKey } from "./conversation-wire";
import type { ConversationPages } from "./useConversationTree";

export function holdsNodes(read: ConversationPages): boolean {
  return read.pages.some((page) => page.nodes.length > 0);
}

// treeDrawn reports whether the switch draws the tree here. A child issue holds a tree only where
// somebody wrote one, so its own page stands until the read says the tree holds nodes: a page that
// drew the tree while the read was in flight would take it away again on the answer, and nothing
// moves on arrival.
export function treeDrawn(
  switched: boolean,
  parent: string | null | undefined,
  filled: boolean | undefined
): boolean {
  return switched && (typeof parent !== "string" || filled === true);
}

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
    the switch on, save on a child issue until its read finds a node, and the Spec, Verification
    and Decisions tabs where they draw the tree's view. It reads only what the page has already
    read. */
export function useConversationTreeHere(pathname: string, search: string): boolean {
  const switched = routeIsConversationTree(pathname, search);
  const route = switched ? parseIssuePath(pathname, search) : undefined;
  const key = route?.key;
  const issue = useQuery({
    ...issueQuery(key),
    enabled: false,
    select: (issue) => ({ parent: issue.parent, specHeld: holdsSpecDocument(primarySpec(issue)) }),
  }).data;
  const tree = useQuery<ConversationPages, Error, { filled: boolean; requirement: boolean }>({
    enabled: false,
    queryKey: conversationTreeKey(key ?? ""),
    select: (read) => ({ filled: holdsNodes(read), requirement: holdsRequirement(read) }),
  });
  if (route !== undefined && route.kind !== "conversation") {
    const failed = tree.isError && tree.data === undefined;
    return treeViewsDrawn(true, issue?.specHeld ?? true, tree.data?.requirement, failed) === "tree";
  }
  return treeDrawn(switched, issue?.parent, tree.data?.filled);
}
