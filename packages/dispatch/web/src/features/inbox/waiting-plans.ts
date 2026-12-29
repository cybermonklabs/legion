import type { GoingRunContext, MeInboxPlan } from "@legion/contracts/dispatch-api-v2";
import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";

export interface WaitingPlan extends MeInboxPlan {
  readonly at: string;
}

export const WAITING_PLANS_REREAD_MS = 30_000;

export const waitingPlansKey = ["me", "inbox", "plans"] as const;

export const waitingPlansQuery = () =>
  queryOptions({
    queryKey: waitingPlansKey,
    queryFn: async ({ signal }): Promise<readonly WaitingPlan[]> => {
      const inbox = await api.get(
        "/api/v2/me/inbox",
        {},
        { type: ["plan"] },
        { signal, trees: false }
      );
      return (inbox.items ?? []).flatMap((item) =>
        item.kind === "plan" && item.plan !== undefined ? [{ ...item.plan, at: item.at }] : []
      );
    },
    refetchInterval: WAITING_PLANS_REREAD_MS,
  });

function counted(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`;
}

export function planSizeWords(plan: Pick<MeInboxPlan, "changes" | "issues">): string {
  const changes = `A plan of ${counted(plan.changes, "change", "changes")}`;
  return plan.issues > 0 ? `${changes} on ${counted(plan.issues, "issue", "issues")}` : changes;
}

export function conversationPlaceWords(context: GoingRunContext | null | undefined): string {
  const place = context?.issue || context?.project || "";
  return place === "" ? "from your conversation" : `from your conversation on ${place}`;
}
