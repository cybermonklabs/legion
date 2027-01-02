import { useQuery } from "@tanstack/react-query";

import { issueAsksQuery, issueCommentsQuery } from "../../api/queries";
import { threadPath } from "../issue/conversation-switch";
import type { ItemLanding, ItemRoute } from "../issue/useItemLanding";
import { historyIds } from "../issue-page/agents-only";
import type { IssueRoute } from "../refs/page-routes";
import { EVENT_FRESH } from "../refs/reference-queries";
import { commentQuery } from "../refs/reference-target";

export interface ThreadsLanding {
  readonly to: string | undefined;
  readonly waits: boolean;
}

const STAYS: ThreadsLanding = { to: undefined, waits: false };

const WAITS: ThreadsLanding = { to: undefined, waits: true };

function itemRoute(route: IssueRoute): ItemRoute | undefined {
  return route.kind === "ask" || route.kind === "comment" || route.kind === "message"
    ? route
    : undefined;
}

function useHeldByHistory(key: string, item: ItemRoute | undefined): boolean | undefined {
  const onPost = item !== undefined && item.kind !== "ask";
  const comments = useQuery({ ...issueCommentsQuery(key), ...EVENT_FRESH, enabled: onPost });
  const asks = useQuery({ ...issueAsksQuery(key), ...EVENT_FRESH, enabled: onPost });
  if (item === undefined || !onPost) return false;
  if (comments.isPending || asks.isPending) return undefined;
  return historyIds(comments.data, asks.data).has(item.id);
}

export function useThreadsLanding(
  route: IssueRoute,
  landing: ItemLanding | undefined,
  threads: boolean,
  search: string,
  inDocument: boolean,
  historyInDetails: boolean
): ThreadsLanding {
  const item = threads ? itemRoute(route) : undefined;
  const comment = useQuery({
    ...commentQuery(item?.id),
    enabled: item !== undefined && item.kind !== "ask",
  }).data?.comment;
  const held = useHeldByHistory(route.key, historyInDetails ? item : undefined);
  const threadsAt = (record: string): ThreadsLanding => ({
    to: threadPath(route.key, record, search),
    waits: false,
  });
  if (threads && route.kind === "handoff") return threadsAt(route.handoffId);
  if (item === undefined || landing === undefined) return STAYS;
  if (landing.kind === "redirect" && (landing.owner !== undefined || inDocument)) return STAYS;
  if (landing.kind !== "turn" && landing.kind !== "redirect") return STAYS;
  if (held === undefined) return WAITS;
  if (held) return STAYS;
  const thread =
    item.kind === "ask"
      ? item.id
      : comment === undefined
        ? undefined
        : (comment.ask_id ?? comment.reply_to ?? comment.id);
  return thread === undefined ? STAYS : threadsAt(thread);
}
