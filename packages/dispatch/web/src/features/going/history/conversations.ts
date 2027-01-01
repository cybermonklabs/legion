import type {
  GoingConversation,
  GoingConversationRead,
  GoingRunContext,
} from "@legion/contracts/dispatch-api-v2";
import { queryOptions } from "@tanstack/react-query";

import { api } from "../../../api/client";
import { CHIP_WORDS } from "../page/going-words";
import { BOUND_CODES } from "../plan-card/useRun";
import { LEVEL_BOUNDS } from "../RunControls";
import { endWords, failureWords, reasonCode } from "../run-states";

export const HISTORY_PAGE = 50;

export const HISTORY_REREAD_MS = 30_000;

export const historyKey = ["going-conversations", "history"] as const;

export function conversationsQuery(offset: number) {
  return queryOptions({
    queryKey: [...historyKey, offset],
    queryFn: ({ signal }) =>
      api.get("/api/v2/going-conversations", {}, { limit: HISTORY_PAGE, offset }, { signal }),
    refetchInterval: HISTORY_REREAD_MS,
  });
}

export function conversationQuery(id: string) {
  return queryOptions({
    queryKey: ["going-conversations", id],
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
  done: CHIP_WORDS.done,
  failed: CHIP_WORDS.failed,
  running: CHIP_WORDS.working,
  stopped: CHIP_WORDS.stopped,
  stopped_bound: CHIP_WORDS.stopped,
  waits: CHIP_WORDS.approval,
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

export function levelWords(level: string): string {
  return LEVEL_BOUNDS.find((bound) => bound.level === level)?.label ?? level;
}

function planWords(conversation: GoingConversation): string | undefined {
  const plan = conversation.plan;
  if (plan === null || plan === undefined || plan.state !== "waiting") return undefined;
  const changes = `${plan.changes} ${plan.changes === 1 ? "change" : "changes"}`;
  const issues = `${plan.issues} ${plan.issues === 1 ? "issue" : "issues"}`;
  const size = plan.issues > 0 ? `${changes} on ${issues}` : changes;
  return `A plan of ${size} waits for your approval.`;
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
