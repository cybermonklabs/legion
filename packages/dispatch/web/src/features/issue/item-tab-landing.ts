import { useQuery } from "@tanstack/react-query";

import { asksForDocument } from "../../components/list-pane/row-pane-keys";
import { treeRowHolding } from "../conversation-tree/tree-here";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import { useThreadsLanding } from "../issue-threads/threads-landing";
import { type IssueRoute, treeRowPath } from "../refs/page-routes";
import type { ConversationPage } from "./conversation-switch";
import { type ItemLanding, isItemRoute } from "./useItemLanding";

export type ItemTabLanding =
  | { readonly kind: "waits" }
  | { readonly kind: "opens"; readonly to: string };

export function useItemTabLanding(
  route: IssueRoute,
  landing: ItemLanding | undefined,
  page: Pick<ConversationPage, "threads" | "tree">,
  {
    historyInDetails = false,
    search,
    state,
  }: { readonly historyInDetails?: boolean; readonly search: string; readonly state: unknown }
): ItemTabLanding | undefined {
  const { to: thread, waits } = useThreadsLanding(
    route,
    landing,
    page.threads === true,
    search,
    asksForDocument(state),
    historyInDetails
  );
  const item = isItemRoute(route) ? route : undefined;
  const id = landing !== undefined && "id" in landing ? landing.id : item?.id;
  const tree = useQuery({
    ...conversationTreeQuery(route.key),
    enabled: page.tree === true && item !== undefined,
    refetchOnWindowFocus: false,
    select: (read) => treeRowHolding(read, item?.kind === "message" ? "comment" : item?.kind, id),
  });
  const inThreads = item !== undefined || route.kind === "threads" || route.kind === "handoff";
  if ((inThreads && page.threads === undefined) || waits) return { kind: "waits" };
  if (thread === undefined) return undefined;
  if (item === undefined || page.tree === false) return { kind: "opens", to: thread };
  if (tree.data !== undefined) {
    return { kind: "opens", to: treeRowPath(route.key, tree.data) };
  }
  if (page.tree === undefined || (tree.isFetching && tree.failureCount === 0)) {
    return { kind: "waits" };
  }
  return { kind: "opens", to: thread };
}
