import { useQuery } from "@tanstack/react-query";

import { keptThreadsSwitch } from "../issue/conversation-switch";
import type { ItemLanding, ItemRoute } from "../issue/useItemLanding";
import { buildIssuePath, type IssueRoute } from "../refs/page-routes";
import { commentQuery, messageQuery } from "../refs/reference-target";

function itemRoute(route: IssueRoute): ItemRoute | undefined {
  return route.kind === "ask" || route.kind === "comment" || route.kind === "message"
    ? route
    : undefined;
}

export function useThreadsLanding(
  route: IssueRoute,
  landing: ItemLanding | undefined,
  threads: boolean,
  search: string,
  inDocument: boolean
): string | undefined {
  const item = threads ? itemRoute(route) : undefined;
  const comment = useQuery({
    ...commentQuery(item?.id),
    enabled: item?.kind === "comment",
  }).data?.comment;
  const message = useQuery({
    ...messageQuery(route.key, item?.id),
    enabled: item?.kind === "message",
  }).data?.message;
  const threadsAt = (record: string) =>
    `${buildIssuePath({ key: route.key, kind: "threads", record })}${keptThreadsSwitch(search)}`;
  if (threads && route.kind === "handoff") return threadsAt(route.handoffId);
  if (item === undefined || landing === undefined) return undefined;
  if (landing.kind === "redirect" && (landing.owner !== undefined || inDocument)) return undefined;
  if (landing.kind !== "turn" && landing.kind !== "redirect") return undefined;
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
  return thread === undefined ? undefined : threadsAt(thread);
}
