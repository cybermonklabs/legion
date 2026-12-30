import { useQuery } from "@tanstack/react-query";

import type { ItemLanding, ItemRoute } from "../issue/useItemLanding";
import { buildIssuePath, type IssueRoute, threadsTabOn } from "../refs/page-routes";
import { commentQuery, messageQuery } from "../refs/reference-target";

function itemRoute(route: IssueRoute): ItemRoute | undefined {
  return route.kind === "ask" || route.kind === "comment" || route.kind === "message"
    ? route
    : undefined;
}

export function useThreadsLanding(
  route: IssueRoute,
  landing: ItemLanding | undefined,
  search: string
): string | undefined {
  const on = threadsTabOn(search);
  const item = on ? itemRoute(route) : undefined;
  const comment = useQuery({
    ...commentQuery(item?.id),
    enabled: item?.kind === "comment",
  }).data?.comment;
  const message = useQuery({
    ...messageQuery(route.key, item?.id),
    enabled: item?.kind === "message",
  }).data?.message;
  if (on && route.kind === "handoff") {
    return buildIssuePath({ key: route.key, kind: "threads", record: route.handoffId });
  }
  if (item === undefined || landing === undefined) return undefined;
  if (landing.kind !== "turn" && !(landing.kind === "redirect" && landing.owner === undefined)) {
    return undefined;
  }
  const thread =
    item.kind === "ask"
      ? item.id
      : item.kind === "comment"
        ? comment === undefined
          ? undefined
          : (comment.ask_id ?? comment.reply_to ?? comment.id)
        : message === undefined
          ? undefined
          : (message.in_reply_to ?? message.id);
  return thread === undefined
    ? undefined
    : buildIssuePath({ key: route.key, kind: "threads", record: thread });
}
