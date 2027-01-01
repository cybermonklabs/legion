import { setTimeout as delay } from "node:timers/promises";
import { isDeepStrictEqual } from "node:util";
import { DISPATCH_TOPIC_PREFIX, normalizeSubscriptionTopic, topicForms } from "@legion/contracts";
import type { LedgerState } from "../delivery-ledger";
import { answeredByOlderBuild, type DispatchClient, DispatchServiceError } from "../dispatch-http";
import { subscriptionRemovedTopics } from "../dispatch-subscribe";
import { messageFor } from "../errors";
import { EnvoyApiError } from "../transport";
import { endedTopics, noLongerFollowed } from "./followed-topics";
import {
  type Binding,
  type FollowPayload,
  type HostRecord,
  type HostRecordPayloads,
  hostRecord,
  type MayWrite,
  type RecordView,
} from "./records";
import { followChange, followsAfter, savedFollows, unfollowChange } from "./saved-follows";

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
  readonly followsBack?: Promise<void>;
  dispatch(timeoutMs: number): Promise<RemovalDispatch | undefined>;
  isFollowed(topic: string): boolean;
  claim(request: RemovalRequest): Promise<Removal>;
  takeOut(topics: readonly string[], named: readonly string[]): Promise<void>;
  save(removal: Removal): Promise<void>;
  inTurn<T>(topics: readonly string[], ask: () => Promise<T>): Promise<T>;
  unfollow(topics: readonly string[]): Promise<UnfollowAnswer>;
  tell(text: string, eventId: string): Promise<void>;
  log(text: string): void;
  readonly pause?: (ms: number, signal: AbortSignal) => Promise<void>;
  readonly now?: () => number;
  readonly random?: () => number;
}

interface ListenerAnswer {
  readonly left: readonly string[];
  readonly answer: UnfollowAnswer;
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

export interface RemovalClaim {
  readonly records: readonly HostRecord[];
  readonly may: MayWrite;
}

export function removalClaim(binding: Binding, removal: Removal, now: number): RemovalClaim {
  const own = hostRecord(binding, "removal", removal, now);
  return {
    records: [hostRecord(binding, "follow-change", unfollowChange(removal.topics), now), own],
    may: ({ records }) =>
      !records.some(
        ({ record }) =>
          record?.kind === "removal" &&
          record.payload.eventId === removal.eventId &&
          record.id !== own.id
      ),
  };
}

function claimedBefore(records: RecordView, removal: Removal): Removal {
  const saved: Removal = { ...removal, ...savedRemovals(records).get(removal.eventId) };
  const followed = new Set(savedFollows(records).state?.topics);
  return { ...saved, topics: noLongerFollowed(saved.topics, (topic) => followed.has(topic)) };
}

export interface FollowRecords {
  readonly binding: Binding;
  readonly now: () => number;
  inOrder<T>(write: () => Promise<T>): Promise<T>;
  saved(known: LedgerState | undefined): Promise<LedgerState | undefined>;
  append(change: FollowPayload): Promise<unknown>;
  appendIf(records: readonly HostRecord[], may: MayWrite): Promise<boolean>;
}

export interface FollowWriter {
  save(list: LedgerState): Promise<LedgerState | undefined>;
  claim(request: RemovalRequest): Promise<Removal>;
  newest(): LedgerState | undefined;
  isSaved(): boolean;
}

interface AskedList {
  readonly list: LedgerState;
  readonly known: number;
}

async function refusedBy(
  records: FollowRecords,
  batch: readonly HostRecord[],
  may: MayWrite
): Promise<RecordView | undefined> {
  const asked: RecordView[] = [];
  const isSaved = await records.appendIf(batch, (view) => {
    asked[0] = view;
    return may(view);
  });
  return isSaved ? undefined : asked[0];
}

async function claimIn(
  records: FollowRecords,
  { eventId, topics: named }: RemovalRequest,
  known: LedgerState | undefined,
  unsaved: FollowPayload | undefined
): Promise<Removal> {
  const endedIn = (saved: LedgerState | undefined): readonly string[] => {
    const follows = unsaved === undefined ? saved : followsAfter(saved, unsaved);
    const names = new Set(follows?.asked);
    const ended = new Set(endedTopics(named, (topic) => names.has(topic)));
    const stays = new Set(follows?.topics.filter((topic) => !ended.has(topic)));
    return noLongerFollowed([...ended], (topic) => stays.has(topic));
  };
  let saved = known;
  for (;;) {
    const topics = endedIn(saved);
    const removal: Removal = { eventId, topics, state: "taken-out" };
    const claim = removalClaim(records.binding, removal, records.now());
    const newer = await refusedBy(
      records,
      claim.records,
      (view) => claim.may(view) && isDeepStrictEqual(endedIn(savedFollows(view).state), topics)
    );
    if (newer === undefined) return removal;
    if (!claim.may(newer)) return claimedBefore(newer, removal);
    saved = savedFollows(newer).state;
  }
}

export function createFollowWriter(records: FollowRecords): FollowWriter {
  let follows: LedgerState | undefined;
  let asked: AskedList | undefined;
  const unfollows: FollowPayload[] = [];
  const withClaims = ({ list, known }: AskedList): LedgerState =>
    unfollows.slice(known).reduce<LedgerState>(followsAfter, list);
  return {
    save(list) {
      const own = { list, known: unfollows.length };
      asked = own;
      return records.inOrder(async () => {
        const next = withClaims(own);
        follows = await records.saved(follows);
        const change = followChange(follows, next);
        if (change !== undefined) await records.append(change);
        follows = next;
        if (asked === own) asked = undefined;
        return next === list ? undefined : next;
      });
    },
    claim: (request) =>
      records.inOrder(async () => {
        follows = await records.saved(follows);
        const unsaved = asked && followChange(follows, withClaims(asked));
        const removal = await claimIn(records, request, follows, unsaved);
        const change = unfollowChange(removal.topics);
        unfollows.push(change);
        follows = followsAfter(follows, change);
        return removal;
      }),
    newest: () => (asked === undefined ? follows : withClaims(asked)),
    isSaved: () => asked === undefined,
  };
}

const isDispatchTopic = (topic: string): boolean =>
  normalizeSubscriptionTopic(topic).startsWith(DISPATCH_TOPIC_PREFIX);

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
  const isAskedAgain = status < 400 || status >= 500 || [401, 404, 408, 425, 429].includes(status);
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
    await host.save(removal);
    known.set(removal.eventId, removal);
  };

  const askListener = (topics: readonly string[]): Promise<ListenerAnswer> =>
    host.inTurn(topics, async () => {
      host.signal.throwIfAborted();
      const left = noLongerFollowed(topics, (topic) => host.isFollowed(topic));
      return { left, answer: left.length === 0 ? "committed" : await host.unfollow(left) };
    });

  const isEnded = async (removal: Removal): Promise<boolean> => {
    await host.followsBack;
    for (let wait = UNFOLLOW_WAIT_MS; ; wait = Math.min(wait * 2, UNFOLLOW_WAIT_MAX_MS)) {
      const { left, answer } = await askListener(removal.topics);
      host.signal.throwIfAborted();
      if (answer === "committed") return true;
      if (answer !== "unanswered") {
        const topics = left.join(", ");
        host.log(`the listener refused to end the subscription to ${topics}: ${answer.refused}`);
        if (removal.state === "refused") return false;
        await host.tell(
          `A person asked to end this session's subscription to ${topics}, and Envoy's listener ` +
            `refused it: ${answer.refused}. The session asks it again at its next start.`,
          removal.eventId
        );
        host.signal.throwIfAborted();
        await keep({ ...removal, state: "refused" });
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
      if (!(await isEnded(removal))) return;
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

  const takeOut = async (eventId: string, named: readonly string[]): Promise<void> => {
    await host.followsBack;
    host.signal.throwIfAborted();
    const claimed = await host.claim({ eventId, topics: named });
    host.signal.throwIfAborted();
    known.set(claimed.eventId, claimed);
    const dropped = host.takeOut(
      claimed.topics,
      named.filter((topic) => claimed.topics.includes(topic))
    );
    if (claimed.state !== "reported") run(claimed);
    await dropped;
  };

  const carryOut = async ({ eventId, topics }: RemovalRequest): Promise<void> => {
    const named = topics.filter(isDispatchTopic);
    const foreign = topics.filter((topic) => topic !== "" && !isDispatchTopic(topic));
    if (foreign.length > 0) {
      host.log(`request ${eventId} names topics that are not Dispatch's: ${foreign.join(", ")}`);
      if (named.length === 0) return;
    }
    if (!known.has(eventId) && !takenOut.has(eventId)) {
      const spellings = named.map(normalizeSubscriptionTopic).flatMap(topicForms);
      takenOut.set(eventId, takeOut(eventId, spellings));
    }
    try {
      await takenOut.get(eventId);
    } catch (error) {
      takenOut.delete(eventId);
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
        if (page.length < REMOVAL_PAGE) return requests;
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
