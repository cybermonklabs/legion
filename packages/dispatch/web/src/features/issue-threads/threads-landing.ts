import { useQuery } from "@tanstack/react-query";

import { issueAsksQuery } from "../../api/queries";
import { keptThreadsSwitch } from "../issue/conversation-switch";
import type { ItemLanding, ItemRoute } from "../issue/useItemLanding";
import { historyIds } from "../issue-page/agents-only";
import { issueCommentsQuery, issueMessagesQuery } from "../issue-page/useIssueTree";
import { buildIssuePath, type IssueRoute } from "../refs/page-routes";
import { EVENT_FRESH } from "../refs/reference-queries";
import { commentQuery, messageQuery } from "../refs/reference-target";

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
  const onComment = item?.kind === "comment";
  const onMessage = item?.kind === "message";
  const comments = useQuery({ ...issueCommentsQuery(key), ...EVENT_FRESH, enabled: onComment });
  const asks = useQuery({ ...issueAsksQuery(key), ...EVENT_FRESH, enabled: onComment });
  const messages = useQuery({ ...issueMessagesQuery(key), ...EVENT_FRESH, enabled: onMessage });
  const reads = onComment ? [comments, asks] : onMessage ? [messages] : [];
  if (item === undefined || reads.length === 0) return false;
  if (reads.some((read) => read.isPending)) return undefined;
  return historyIds(comments.data, messages.data, asks.data).has(item.id);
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
    enabled: item?.kind === "comment",
  }).data?.comment;
  const message = useQuery({
    ...messageQuery(route.key, item?.id),
    enabled: item?.kind === "message",
  }).data?.message;
  const held = useHeldByHistory(route.key, historyInDetails ? item : undefined);
  const threadsAt = (record: string): ThreadsLanding => ({
    to: `${buildIssuePath({ key: route.key, kind: "threads", record })}${keptThreadsSwitch(search)}`,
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
      : item.kind === "comment"
        ? comment === undefined
          ? undefined
          : (comment.ask_id ?? comment.reply_to ?? comment.id)
        : message === undefined
          ? undefined
          : (message.in_reply_to ?? message.id);
  return thread === undefined ? STAYS : threadsAt(thread);
}
