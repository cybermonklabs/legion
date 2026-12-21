import type {
  IssueItems,
  OwnerItem,
  OwnerItemWait,
  PlanCheckInPage,
  PlanItem,
} from "@legion/contracts/dispatch-api-v2";
import { queryOptions } from "@tanstack/react-query";

import { api, type WriteRequest } from "./client";

export type { PlanCheckIn, PlanItem } from "@legion/contracts/dispatch-api-v2";
export type OwnerState = NonNullable<OwnerItem["state"]>;
export type PlanWait = OwnerItemWait;
export type TaskState = NonNullable<PlanItem["task_state"]>;
export type PlanCheckIns = PlanCheckInPage;

export interface PlanGoal {
  readonly goal_id: string;
  readonly holder: {
    readonly kind: "session" | "architect_role";
    readonly session_id?: string | null;
  };
  readonly started_at: string;
  readonly ended_at?: string | null;
}

export interface PlanItems extends Omit<IssueItems, "goal" | "items"> {
  readonly goal: PlanGoal | null;
  readonly items: readonly PlanItem[];
}

export const planItemsKey = (key: string) => ["plan-items", key] as const;
export const planUpdatesKey = (key: string) => ["issue", key, "plan-updates"] as const;

export const planItemsQuery = (key: string) =>
  queryOptions({ queryKey: planItemsKey(key), queryFn: () => api.getPlanItems(key) });

export type GoalAct =
  | { readonly kind: "start"; readonly session?: string }
  | { readonly kind: "move"; readonly session: string }
  | { readonly kind: "stop"; readonly goalId: string };

export function goalRequest(issue: string, act: GoalAct): WriteRequest {
  const path = `/api/v2/issues/${encodeURIComponent(issue)}/goal`;
  if (act.kind === "stop") {
    return { method: "DELETE", path: `${path}?goal_id=${encodeURIComponent(act.goalId)}` };
  }
  return act.session === undefined
    ? { method: "POST", path }
    : { body: { session_id: act.session }, method: "POST", path };
}
