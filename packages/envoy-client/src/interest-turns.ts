import { taskSubagentOwner } from "./task-subagent-address";
import type { EnvoyFetch } from "./transport";

type InterestCall = "subscribe" | "unsubscribe";

type Turn = { readonly call: InterestCall; readonly begin: () => void };

const turns = new WeakMap<EnvoyFetch, Map<string, Turn[]>>();

function begun(asked: readonly Turn[]): readonly Turn[] {
  const subscribe = asked.findIndex(({ call }) => call === "subscribe");
  return subscribe === -1 ? asked : asked.slice(0, Math.max(subscribe, 1));
}

export type InterestTurn = {
  readonly call: InterestCall;
  readonly fetch: EnvoyFetch;
  readonly sessionID: string;
  readonly waitMs: number;
  readonly waitedOut: () => Error;
};

export async function inInterestTurn<Result>(
  { call, fetch, sessionID, waitMs, waitedOut }: InterestTurn,
  send: () => Promise<Result>
): Promise<Result> {
  const session = taskSubagentOwner(sessionID) ?? sessionID;
  const sessions = turns.get(fetch) ?? new Map<string, Turn[]>();
  turns.set(fetch, sessions);
  const asked = sessions.get(session) ?? [];
  sessions.set(session, asked);
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  const own: Turn = { call, begin: resolve };
  asked.push(own);
  try {
    if (!begun(asked).includes(own)) {
      const timer = setTimeout(() => reject(waitedOut()), waitMs);
      await promise.finally(() => clearTimeout(timer));
    }
    return await send();
  } finally {
    asked.splice(asked.indexOf(own), 1);
    if (asked.length === 0) sessions.delete(session);
    for (const turn of begun(asked)) turn.begin();
  }
}
