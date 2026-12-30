import { setTimeout as delay } from "node:timers/promises";
import {
  answeredByOlderBuild,
  type DispatchClient,
  DispatchServiceError,
} from "../dispatch-http";
import { subscriptionRemovedTopics } from "../dispatch-subscribe";
import { messageFor } from "../errors";
import { EnvoyApiError } from "../transport";
import type { HostRecordPayloads, RecordView } from "./records";

export type Removal = HostRecordPayloads["removal"];

export type RemovalRequest = Pick<Removal, "eventId" | "topics">;

export type UnfollowAnswer = "committed" | "unanswered" | { readonly refused: string };

export type RemovalDispatch = Pick<
  DispatchClient,
  "unsubscribeRequests" | "reportUnsubscribeRequest"
>;

export interface RemovalHost {
  readonly sessionID: string;
  readonly signal: AbortSignal;
  dispatch(timeoutMs: number): Promise<RemovalDispatch | undefined>;
  isFollowed(topic: string): boolean;
  takeOut(removal: Removal): Promise<void>;
  save(removal: Removal): Promise<void>;
  unfollow(topics: readonly string[]): Promise<UnfollowAnswer>;
  tell(text: string): void;
  log(text: string): void;
  readonly pause?: (ms: number, signal: AbortSignal) => Promise<void>;
  readonly now?: () => number;
  readonly random?: () => number;
}

export interface Removals {
  start(): void;
  carryOut(request: RemovalRequest): Promise<void>;
  ask(): void;
  connected(): void;
}

const CALL_MAX_MS = 20_000;
const UNFOLLOW_WAIT_MS = 1_000;
const UNFOLLOW_WAIT_MAX_MS = 60_000;
const DISPATCH_WAIT_MS = 60_000;
const DISPATCH_WAIT_MAX_MS = 60 * 60_000;
const ASK_AFTER_MS = 3 * 24 * 60 * 60_000;
export const REMOVAL_PAGE = 200;

export function savedRemovals({
  records,
}: Pick<RecordView, "records">): ReadonlyMap<string, Removal> {
  const removals = new Map<string, Removal>();
  for (const { record } of records) {
    if (record?.kind === "removal") removals.set(record.payload.eventId, record.payload);
  }
  return removals;
}

export function removalRequest(
  raw: string,
  sessionID: string,
  log: (text: string) => void
): RemovalRequest | undefined {
  const topics = subscriptionRemovedTopics(raw, sessionID);
  if (topics === undefined || topics.length === 0) return undefined;
  const { event_id: eventId } = JSON.parse(raw) as { readonly event_id?: unknown };
  if (typeof eventId === "string" && eventId !== "") return { eventId, topics };
  log(`a removal of ${topics.join(", ")} has no event id, so it changes nothing`);
  return undefined;
}

export function unfollowRefusal(error: unknown): UnfollowAnswer {
  if (!(error instanceof EnvoyApiError)) return "unanswered";
  const { status } = error.details;
  if (status === 404) return "committed";
  const isAskedAgain = status < 400 || status >= 500 || [401, 408, 425, 429].includes(status);
  return isAskedAgain ? "unanswered" : { refused: messageFor(error) };
}

const refusalCode = (error: unknown): string | undefined =>
  error instanceof DispatchServiceError ? error.code : undefined;

export function createRemovals(
  host: RemovalHost,
  saved: ReadonlyMap<string, Removal> = new Map()
): Removals {
  const now = host.now ?? Date.now;
  const random = host.random ?? Math.random;
  const pause =
    host.pause ??
    ((ms: number, signal: AbortSignal) => delay(ms, undefined, { signal, ref: false }));
  const known = new Map(saved);
  const takenOut = new Map<string, Promise<void>>();
  const running = new Set<string>();
  let calls: Promise<unknown> = Promise.resolve();
  let isAsking = false;
  let isAskedAgain = false;
  let answeredAt = now();

  const inBackground = (work: Promise<void>): void => {
    work.catch((error: unknown) => {
      if (!host.signal.aborted) host.log(`an unsubscribe request stopped: ${messageFor(error)}`);
    });
  };
  const oneCallAtATime = <T>(call: () => Promise<T>): Promise<T> => {
    const answer = calls.then(() => {
      host.signal.throwIfAborted();
      return call();
    });
    calls = answer.catch(() => undefined);
    return answer;
  };
  const spread = (ms: number): number => ms * (1 + random() / 4);
  const keep = async (removal: Removal): Promise<void> => {
    if (!(process.env["LEGION_CONTROL"] === "r6-order")) await takenOut.get(removal.eventId);
    await host.save(removal);
    known.set(removal.eventId, removal);
  };

  const isEnded = async (removal: Removal): Promise<boolean> => {
    for (let wait = UNFOLLOW_WAIT_MS; ; wait = Math.min(wait * 2, UNFOLLOW_WAIT_MAX_MS)) {
      const left = removal.topics.filter((topic) => !host.isFollowed(topic));
      const answer = left.length === 0 ? "committed" : await host.unfollow(left);
      host.signal.throwIfAborted();
      if (answer === "committed") return true;
      if (answer !== "unanswered") {
        const topics = left.join(", ");
        host.log(`the listener refused to end the subscription to ${topics}: ${answer.refused}`);
        if (removal.state === "refused") return false;
        await keep({ ...removal, state: "refused" });
        host.tell(
          `A person asked to end this session's subscription to ${topics}, and Envoy's listener ` +
            `refused it: ${answer.refused}. The session asks it again at its next start.`
        );
        return false;
      }
      await pause(wait, host.signal);
    }
  };

  const reported = async (eventId: string): Promise<"settled" | "kept" | "later"> => {
    try {
      const dispatch = await host.dispatch(CALL_MAX_MS);
      if (dispatch === undefined) return "later";
      await dispatch.reportUnsubscribeRequest(host.sessionID, eventId);
      return "settled";
    } catch (error) {
      host.signal.throwIfAborted();
      if (refusalCode(error) === "UNSUBSCRIBE_REQUEST_NOT_FOUND") return "settled";
      if (refusalCode(error) !== "SESSION_SCOPE") return "kept";
      host.log(`Dispatch refused the report of request ${eventId}: ${messageFor(error)}`);
      return "later";
    }
  };

  const settle = async (first: Removal): Promise<void> => {
    let removal = first;
    if (removal.state === "taken-out" || removal.state === "refused") {
      if (process.env["LEGION_CONTROL"] === "r6-confirmed") void isEnded(removal);
      else if (!(await isEnded(removal))) return;
      removal = { ...removal, state: "committed" };
      await keep(removal);
    }
    for (let wait = DISPATCH_WAIT_MS; ; wait = Math.min(wait * 2, DISPATCH_WAIT_MAX_MS)) {
      const answer = await oneCallAtATime(() => reported(removal.eventId));
      if (answer === "later") return;
      if (answer === "settled") {
        if (removal.state !== "reported") await keep({ ...removal, state: "reported" });
        return;
      }
      await pause(spread(wait), host.signal);
    }
  };

  const run = (removal: Removal): void => {
    if (running.has(removal.eventId)) return;
    running.add(removal.eventId);
    inBackground(settle(removal).finally(() => running.delete(removal.eventId)));
  };

  const carryOut = async (request: RemovalRequest): Promise<void> => {
    const { eventId } = request;
    if (process.env["LEGION_CONTROL"] === "r6-once" || !known.has(eventId)) {
      const topics = request.topics.filter((topic) => process.env["LEGION_CONTROL"] === "empty-removal" || topic !== "");
      const removal: Removal = { eventId, topics, state: "taken-out" };
      known.set(eventId, removal);
      takenOut.set(eventId, host.takeOut(removal));
      if (process.env["LEGION_CONTROL"] === "r6-early") void takenOut.get(eventId)?.then(() => run(removal));
      else run(removal);
    }
    try {
      await takenOut.get(eventId);
    } catch (error) {
      if (!(process.env["LEGION_CONTROL"] === "r6-failed")) known.delete(eventId);
      throw error;
    }
  };

  const openRequests = async (): Promise<
    readonly RemovalRequest[] | { readonly unanswered: unknown } | "later"
  > => {
    try {
      const dispatch = await host.dispatch(CALL_MAX_MS);
      if (dispatch === undefined) return "later";
      const requests: RemovalRequest[] = [];
      for (;;) {
        const page = await dispatch.unsubscribeRequests(host.sessionID, {
          limit: REMOVAL_PAGE,
          offset: requests.length,
        });
        requests.push(...page.map(({ event_id: eventId, topics }) => ({ eventId, topics })));
        if (process.env["LEGION_CONTROL"] === "r6-pages" || page.length < REMOVAL_PAGE) return requests;
      }
    } catch (error) {
      host.signal.throwIfAborted();
      if (refusalCode(error) === "SESSION_SCOPE") {
        host.log(`Dispatch refused to list the unsubscribe requests: ${messageFor(error)}`);
        return "later";
      }
      return { unanswered: error };
    }
  };

  const askUntilAnswered = async (): Promise<void> => {
    let wait = DISPATCH_WAIT_MS;
    do {
      isAskedAgain = false;
      const requests = await oneCallAtATime(openRequests);
      if (requests === "later") return;
      if ("unanswered" in requests) {
        if (wait === 2 * DISPATCH_WAIT_MS && !answeredByOlderBuild(requests.unanswered)) {
          host.log(
            `Dispatch does not list the unsubscribe requests: ${messageFor(requests.unanswered)}`
          );
        }
        await pause(spread(wait), host.signal);
        wait = Math.min(wait * 2, DISPATCH_WAIT_MAX_MS);
        isAskedAgain = true;
        continue;
      }
      answeredAt = now();
      for (const request of requests) {
        const before = known.get(request.eventId);
        if (before === undefined) await carryOut(request);
        else if (before.state === "committed" || before.state === "reported") run(before);
      }
    } while (isAskedAgain);
  };

  const ask = (): void => {
    isAskedAgain = true;
    if (isAsking || host.signal.aborted) return;
    isAsking = true;
    inBackground(
      askUntilAnswered().finally(() => {
        isAsking = false;
      })
    );
  };

  return {
    start() {
      for (const removal of known.values()) if (removal.state !== "reported") run(removal);
      ask();
    },
    carryOut,
    ask,
    connected() {
      if (now() - answeredAt >= ASK_AFTER_MS) ask();
    },
  };
}
