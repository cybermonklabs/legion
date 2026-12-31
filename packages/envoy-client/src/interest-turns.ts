import { taskSubagentOwner } from "./task-subagent-address";
import type { EnvoyFetch } from "./transport";

type Waiting = (() => void)[];

const turns = new WeakMap<EnvoyFetch, Map<string, Waiting>>();

async function turnIn(waiting: Waiting, waitMs: number, waitedOut: () => Error): Promise<void> {
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  const timer = setTimeout(() => {
    waiting.splice(waiting.indexOf(resolve), 1);
    reject(waitedOut());
  }, waitMs);
  waiting.push(resolve);
  try {
    await promise;
  } finally {
    clearTimeout(timer);
  }
}

export type InterestTurn = {
  readonly fetch: EnvoyFetch;
  readonly sessionID: string;
  readonly waitMs: number;
  readonly waitedOut: () => Error;
};

/**
 * Runs `send` once every earlier call of the session through the same `fetch` is over, and at once
 * when there is none. A task subagent takes its turns with its parent session. A call that has
 * waited `waitMs` is never sent: it rejects with `waitedOut()`.
 */
export async function inInterestTurn<Result>(
  { fetch, sessionID, waitMs, waitedOut }: InterestTurn,
  send: () => Promise<Result>
): Promise<Result> {
  const session = taskSubagentOwner(sessionID) ?? sessionID;
  const sessions = turns.get(fetch) ?? new Map<string, Waiting>();
  turns.set(fetch, sessions);
  const ahead = sessions.get(session);
  const waiting = ahead ?? [];
  if (ahead === undefined) sessions.set(session, waiting);
  else await turnIn(waiting, waitMs, waitedOut);
  try {
    return await send();
  } finally {
    const next = waiting.shift();
    if (next === undefined) sessions.delete(session);
    else next();
  }
}
