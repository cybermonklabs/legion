import type { DpopKey } from "@legion/cipher-client/dpop";
import { LegionErrorResponse, LegionGoalStateResponse } from "@legion/contracts/legion-api";
import type { RouteAnswer } from "./dispatch-http";
import { messageFor } from "./errors";
import {
  type GoalContextInput,
  goalContext,
  type OmittedPart,
  omittedRecords,
} from "./goal-context";

const GOAL_MS = 20_000;
const AGAIN_MS = 1_000;
const NOT_YET: Readonly<Record<string, true>> = {
  AGENT_KEY_UNKNOWN: true,
  AGENT_NOT_REGISTERED: true,
};
const TASKS_UNREADABLE = "goal task state unavailable";

export const GOAL_PATH = "/legion/v1/state";
export const GOAL_QUERY = "?view=goal";

export interface GoalQuestion {
  readonly root: string;
  readonly part: OmittedPart | undefined;
  readonly after: string | undefined;
  readonly daemon: { readonly base: string; readonly key: DpopKey };
  readonly dispatch: () => Promise<{ readRoute(path: string): Promise<RouteAnswer> }>;
  readonly fetchImpl: (...args: Parameters<typeof fetch>) => ReturnType<typeof fetch>;
  readonly sleep: (ms: number) => Promise<void>;
  readonly now: () => number;
}

/** Gives the goal context of a root architect, or the records left out of it. It is empty for an issue with no open goal. */
export async function goalText(question: GoalQuestion): Promise<string> {
  const late = Promise.withResolvers<never>();
  const stop = setTimeout(
    () => late.reject(new Error(`Legion and Dispatch gave no answer in ${GOAL_MS / 1000} seconds`)),
    GOAL_MS
  );
  try {
    return await Promise.race([read(question), late.promise]);
  } finally {
    clearTimeout(stop);
  }
}

async function read(question: GoalQuestion): Promise<string> {
  const { root, part, after, now } = question;
  const held = await goalView(question);
  if (!held.state.issues[root]?.goal) return "";
  const input = { root, ...held, dispatch: await question.dispatch(), now: now() };
  if (part === undefined) return (await goalContext(input)) ?? "";
  return (await omittedRecords(input, part, after)).join("\n");
}

async function goalView(
  question: GoalQuestion
): Promise<Pick<GoalContextInput, "state" | "tasksUnreadable">> {
  const { root, daemon, fetchImpl, sleep, now } = question;
  const url = new URL(GOAL_PATH, daemon.base).href;
  const deadline = now() + GOAL_MS;
  let nonce: string | undefined;
  for (;;) {
    let reason: string;
    try {
      const proof = await daemon.key.proof({ method: "GET", url, ...(nonce && { nonce }) });
      const response = await fetchImpl(`${url}${GOAL_QUERY}`, {
        redirect: "error",
        signal: AbortSignal.timeout(GOAL_MS),
        headers: { DPoP: proof },
      });
      const answer: unknown = await response.json().catch(() => undefined);
      if (response.status === 200) {
        const view = LegionGoalStateResponse.safeParse(answer);
        if (view.success) return { state: view.data };
        throw new Refused("this command cannot read the answer of the Legion daemon");
      }
      const refusal = LegionErrorResponse.safeParse(answer).data;
      const challenge = response.headers.get("DPoP-Nonce");
      if (refusal?.code === "USE_DPOP_NONCE" && challenge && challenge !== nonce) {
        nonce = challenge;
        continue;
      }
      if (response.status === 502 && refusal?.error === TASKS_UNREADABLE) {
        return {
          state: { issues: { [root]: { goal: {} } } },
          tasksUnreadable: [refusal.error, refusal.reason].filter(Boolean).join(": "),
        };
      }
      reason =
        refusal === undefined
          ? `the Legion daemon answered ${response.status} without a reason`
          : `${refusal.error}${refusal.code === undefined ? "" : ` (${refusal.code})`}`;
      if (response.status < 500 && !NOT_YET[refusal?.code ?? ""]) throw new Refused(reason);
    } catch (error) {
      if (error instanceof Refused) throw error;
      reason = `the Legion daemon gave no answer: ${messageFor(error)}`;
    }
    if (now() + AGAIN_MS >= deadline) throw new Refused(reason);
    await sleep(AGAIN_MS);
  }
}

class Refused extends Error {}
