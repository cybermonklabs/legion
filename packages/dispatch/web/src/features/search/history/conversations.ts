import type {
  GoingConversation,
  GoingConversationRead,
  GoingRunContext,
} from "@legion/contracts/dispatch-api-v2";
import { queryOptions } from "@tanstack/react-query";

import { api } from "../../../api/client";
import { planSizeWords } from "../../../api/waiting-plans";
import { endWords, failureWords, RUN_STATE_WORDS, reasonCode } from "../../going/run-states";
import { CONVERSATION_READS } from "../plan-card/run-reads";
import { BOUND_CODES } from "../plan-card/useRun";

export const HISTORY_PAGE = 50;

export const HISTORY_REREAD_MS = 30_000;

export const historyKey = [CONVERSATION_READS, "history"] as const;

export function conversationsQuery(offset: number) {
  return queryOptions({
    queryKey: [...historyKey, offset],
    queryFn: ({ signal }) =>
      api.get("/api/v2/going-conversations", {}, { limit: HISTORY_PAGE, offset }, { signal }),
    refetchInterval: HISTORY_REREAD_MS,
    staleTime: 0,
  });
}

export function conversationQuery(id: string) {
  return queryOptions({
    queryKey: [CONVERSATION_READS, id],
    queryFn: ({ signal }): Promise<GoingConversationRead> =>
      api.get("/api/v2/going-conversations/{id}", { id }, {}, { signal }),
    retry: false,
  });
}

export type ConversationState =
  | "running"
  | "waits"
  | "done"
  | "stopped_bound"
  | "stopped"
  | "failed";

export const STATE_WORDS: Readonly<Record<ConversationState, string>> = {
  done: RUN_STATE_WORDS.done,
  failed: RUN_STATE_WORDS.failed,
  running: RUN_STATE_WORDS.working,
  stopped: RUN_STATE_WORDS.stopped,
  stopped_bound: RUN_STATE_WORDS.stopped,
  waits: RUN_STATE_WORDS.approval,
};

export type DayGroup = "Today" | "Yesterday" | "This week" | "Earlier";

const DAY_MS = 24 * 60 * 60 * 1000;

export function dayGroup(at: string, now: Date): DayGroup {
  const today = new Date(now);
  today.setHours(0, 0, 0, 0);
  const when = new Date(at).getTime();
  if (when >= today.getTime()) return "Today";
  if (when >= today.getTime() - DAY_MS) return "Yesterday";
  return when >= today.getTime() - 6 * DAY_MS ? "This week" : "Earlier";
}

export function conversationState(conversation: GoingConversation): ConversationState {
  const reason = conversation.stop_reason ?? "";
  switch (conversation.state) {
    case "waiting":
      return "waits";
    case "done":
      return "done";
    case "failed":
      return "failed";
    case "stopped":
      return BOUND_CODES[reasonCode(reason)] === true ? "stopped_bound" : "stopped";
    default:
      return "running";
  }
}

function planWords(conversation: GoingConversation): string | undefined {
  const plan = conversation.plan;
  if (plan === null || plan === undefined || plan.state !== "waiting") return undefined;
  return `A plan of ${planSizeWords(plan)} waits for your approval.`;
}

export function conversationLine(conversation: GoingConversation): string | undefined {
  const state = conversationState(conversation);
  if (state === "waits") return planWords(conversation);
  const reason = conversation.stop_reason ?? "";
  if (state === "failed") return failureWords(reason).text;
  if (state === "stopped" || state === "stopped_bound") {
    return endWords(
      state === "stopped_bound" ? "stopped_bound" : "stopped_person",
      reason,
      conversation.level,
      ""
    )?.text;
  }
  return undefined;
}

export function conversationPlace(context: GoingRunContext | null | undefined): string | undefined {
  const issue = context?.issue ?? "";
  if (issue !== "") return `on ${issue}`;
  const project = context?.project ?? "";
  return project === "" ? undefined : `on the project ${project}`;
}
