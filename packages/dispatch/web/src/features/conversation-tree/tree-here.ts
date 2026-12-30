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

export function treeDrawn(
  switched: boolean,
  parent: string | null | undefined,
  filled: boolean | undefined
): boolean {
  return switched && (typeof parent !== "string" || filled === true);
}

export type TreeViewsDrawn = "tree" | "today" | "wait";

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
