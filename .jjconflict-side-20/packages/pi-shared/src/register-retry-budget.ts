import { shorterInterval } from "./shorter-interval";
import type { StallLimitsLog } from "./stall-limits";

export const REGISTER_RETRY_BUDGET_MS = 20_000;

const BUDGET_VARIABLE = "LEGION_REGISTER_RETRY_BUDGET_MS";

export function registerRetryBudgetMs(
  env: Record<string, string | undefined>,
  log: StallLimitsLog
): number {
  return shorterInterval(env, BUDGET_VARIABLE, REGISTER_RETRY_BUDGET_MS, (text) =>
    log.warn(`legion: ${text}`)
  );
}
