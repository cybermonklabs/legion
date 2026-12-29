import type { GoingConversation, GoingRunContext } from "@legion/contracts/dispatch-api-v2";
import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";

export interface WaitingPlan {
  readonly run: string;
  readonly conversation: string;
  readonly title: string;
  readonly context: GoingRunContext | null;
  readonly plan: number;
  readonly version: string;
  readonly changes: number;
  readonly waiting: number;
  readonly issues: number;
  readonly at: string;
}

export const WAITING_PLANS_REREAD_MS = 30_000;

const WAITING_PLANS_PAGE = 200;

export const waitingPlansKey = ["going-conversations", "waiting"] as const;

function waitingPlanOf(conversation: GoingConversation): readonly WaitingPlan[] {
  const plan = conversation.plan;
  if (plan === null || plan === undefined || plan.state !== "waiting") return [];
  return [
    {
      at: plan.at,
      changes: plan.changes,
      context: conversation.latest_context ?? null,
      conversation: conversation.id,
      issues: plan.issues,
      plan: plan.plan,
      run: plan.run,
      title: conversation.latest_title,
      version: plan.version,
      waiting: plan.waiting,
    },
  ];
}

export const waitingPlansQuery = () =>
  queryOptions({
    queryKey: waitingPlansKey,
    queryFn: async ({ signal }): Promise<readonly WaitingPlan[]> => {
      const plans = new Map<string, WaitingPlan>();
      for (let offset = 0; ; ) {
        const page = await api.get(
          "/api/v2/going-conversations",
          {},
          { limit: WAITING_PLANS_PAGE, offset, state: "waiting" },
          { signal }
        );
        const items = page.items ?? [];
        for (const plan of items.flatMap(waitingPlanOf)) plans.set(plan.run, plan);
        offset += items.length;
        if (items.length === 0 || offset >= page.total) return [...plans.values()];
      }
    },
    refetchInterval: WAITING_PLANS_REREAD_MS,
  });

function counted(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`;
}

export function planSizeWords(plan: Pick<WaitingPlan, "changes" | "issues">): string {
  const changes = `A plan of ${counted(plan.changes, "change", "changes")}`;
  return plan.issues > 0 ? `${changes} on ${counted(plan.issues, "issue", "issues")}` : changes;
}

export function conversationPlaceWords(context: GoingRunContext | null | undefined): string {
  const place = context?.issue || context?.project || "";
  return place === "" ? "from your conversation" : `from your conversation on ${place}`;
}
