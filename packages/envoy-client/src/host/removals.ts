import { setTimeout as delay } from "node:timers/promises";
import { isDeepStrictEqual } from "node:util";
import {
  DISPATCH_TOPIC_PREFIX,
  legacyTwin,
  normalizeSubscriptionTopic,
  topicForms,
} from "@legion/contracts";
import { answeredByOlderBuild, type DispatchClient, DispatchServiceError } from "../dispatch-http";
import { subscriptionRemoval } from "../dispatch-subscribe";
import { messageFor } from "../errors";
import { rfc3339MillisIfSet } from "../rfc3339";
import { isInboxOrRoleTopic } from "../stream-topics";
import { expandSubscriptionTopics } from "../transport";
import { endedTopics, type FollowedTopics, noLongerFollowed } from "./followed-topics";
import { FOLLOW_CLOCK_ALLOWANCE_MS } from "./follows";
import {
  type Binding,
  type FollowLists,
  type FollowPayload,
  type HostRecord,
  type HostRecordPayloads,
  hostRecord,
  type MayWrite,
  type RecordView,
} from "./records";
import type { TopicChange } from "./records-native";
import type { LedgerState } from "./relay-records";
import {
  followChange,
  followsAfter,
  type SavedFollows,
  savedFollows,
  unfollowChange,
} from "./saved-follows";

export type Removal = HostRecordPayloads["removal"];

export type RemovalRequest = Pick<Removal, "eventId" | "topics"> & {
  readonly askedAt?: number | undefined;
};

export type UnfollowAnswer = "committed" | "unanswered";

export type RemovalDispatch = Pick<
  DispatchClient,
  "unsubscribeRequests" | "reportUnsubscribeRequest"
>;

export interface RemovalHost {
  readonly sessionID: string;
  readonly signal: AbortSignal;
  readonly followsBack?: Promise<void>;
  dispatch(timeoutMs: number): Promise<RemovalDispatch | undefined>;
  readonly followed: Pick<FollowedTopics, "endedBy">;
  readonly turns: TopicTurns;
  isFollowed(topic: string): boolean;
  isFollowedAfter(topic: string, askedAt: number): boolean;
  claim(request: RemovalRequest, isKept?: (topic: string) => boolean): Promise<Removal>;
  takeOut(topics: readonly string[], named: readonly string[], askedAt?: number): Promise<void>;
  save(removal: Removal): Promise<void>;
  inTurn<T>(topics: readonly string[], ask: () => Promise<T>): Promise<T>;
  unfollow(topics: readonly string[]): Promise<UnfollowAnswer>;
  log(text: string): void;
  readonly pause?: (ms: number, signal: AbortSignal) => Promise<void>;
  readonly now?: () => number;
  readonly random?: () => number;
}

export interface WaitingFollow {
  readonly turn: number;
  isOvertaken(topic: string): boolean;
  end(): readonly string[];
}

export interface WaitingRemoval {
  readonly turn: number;
  end(removed: readonly string[]): void;
}

export interface AskedUnfollow {
  readonly named: readonly string[];
  readonly askedAt?: number | undefined;
}

export interface TopicTurns {
  moveTo(sessionID: string, isContinued: boolean): void;
  follow(topics: readonly string[], at?: number, asked?: number): void;
  takeOver(topic: string, at: number): void;
  wait(named: readonly string[], at: number): WaitingFollow;
  waitToRemove(topics: readonly string[], asked?: AskedUnfollow): WaitingRemoval;
  askToUnfollow(): number;
  unfollow(topics: readonly string[], named: readonly string[], asked: number): readonly string[];
  remove(topics: readonly string[]): number;
  removeUnawaited(topics: readonly string[]): void;
  newest(): number;
  forgetFollowTimes(): void;
  isFollowedAgain(topic: string, turn: number): boolean;
  isLeftSince(topic: string, turn: number): boolean;
  isFollowedAfter(topic: string, askedAt: number): boolean;
  ownAskAt(topic: string, leftAt: number): number | undefined;
  expectLateCall(sessionID: string, topics: readonly string[]): void;
  awaited(): readonly string[];
  isAwaited(topic: string): boolean;
  leftToWaiting(): readonly string[];
  returned(row: readonly string[]): readonly string[];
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

const isUnconfirmed = ({ state }: Removal): boolean => state === "taken-out" || state === "refused";

export interface RemovalClaim {
  readonly records: readonly HostRecord[];
  readonly may: MayWrite;
}

export function removalClaim(
  binding: Binding,
  removal: Removal,
  now: number,
  askedAt = now,
  changes: readonly TopicChange[] = []
): RemovalClaim {
  const leftAt = Math.min(Math.max(askedAt, 0), now);
  const own = hostRecord(binding, "removal", removal, now);
  const unfollow: FollowPayload = {
    ...unfollowChange(removal.topics),
    ...(changes.length === 0 ? {} : { native: { changes } }),
  };
  return {
    records: [hostRecord(binding, "follow-change", unfollow, leftAt), own],
    may: ({ records }) =>
      !records.some(
        ({ record }) =>
          record?.kind === "removal" &&
          record.payload.eventId === removal.eventId &&
          record.id !== own.id
      ),
  };
}

const OVERTAKEN = -1;

const ASKS_KEPT = 16;

interface TopicWish {
  readonly followed: number;
  readonly asked?: number;
  readonly removed: number;
  readonly leftAt?: number;
  readonly followedAt?: number;
  readonly asks?: readonly number[];
  readonly isTakenOver?: true;
}

interface AskedFollow {
  readonly topics: readonly string[];
  readonly names: readonly string[];
  readonly turn: number;
  readonly turns: Map<string, number>;
  readonly at: number;
  readonly keeps: Map<string, number>;
}

type Spares = (follow: AskedFollow, interest: string) => boolean;

interface AskedRemoval {
  readonly interests: ReadonlySet<string>;
  readonly turn: number;
  readonly spares: Spares;
}

interface SessionTurns {
  readonly wishes: Map<string, TopicWish>;
  readonly waiting: Set<AskedFollow>;
  readonly removing: Set<AskedRemoval>;
  readonly lateCallsUntil: Map<string, number>;
}

export function createTopicTurns(now: () => number = Date.now): TopicTurns {
  const sessions = new Map<string, SessionTurns>();
  const turnsOf = (sessionID: string): SessionTurns => {
    const known = sessions.get(sessionID);
    if (known !== undefined) return known;
    const turns: SessionTurns = {
      wishes: new Map(),
      waiting: new Set(),
      removing: new Set(),
      lateCallsUntil: new Map(),
    };
    sessions.set(sessionID, turns);
    return turns;
  };
  let open = turnsOf("");
  let turn = 0;
  const interestOf = (topic: string): string => {
    const name = normalizeSubscriptionTopic(topic);
    return legacyTwin(name) ?? name;
  };
  const wishFor = (topic: string, { wishes } = open): TopicWish =>
    wishes.get(interestOf(topic)) ?? { followed: 0, removed: 0 };
  const waitingFor = (topic: string, { waiting } = open): readonly AskedFollow[] =>
    [...waiting].filter(({ turns }) => turns.has(interestOf(topic)));
  const turnFor = ({ turn, turns }: AskedFollow, topic: string): number =>
    turns.get(interestOf(topic)) ?? turn;
  const standing = (topic: string, session = open): readonly AskedFollow[] =>
    waitingFor(topic, session).filter(
      (follow) => turnFor(follow, topic) >= wishFor(topic, session).removed
    );
  const keptBy = (
    { keeps }: AskedFollow,
    session = open
  ): readonly (readonly [topic: string, leftAt: number])[] =>
    [...keeps].filter(([topic, leftAt]) => {
      const { followed, removed } = wishFor(topic, session);
      return Math.max(followed, removed) <= leftAt;
    });
  const sparedBy = ({ named, askedAt = Number.POSITIVE_INFINITY }: AskedUnfollow): Spares => {
    const names = new Set(named.map(interestOf));
    return (follow, interest) =>
      askedAt < follow.at - FOLLOW_CLOCK_ALLOWANCE_MS ||
      (!names.has(interest) && follow.names.includes(interest));
  };
  const isFollowedSince = (topic: string, asked: number): boolean =>
    Math.max(wishFor(topic).followed, ...waitingFor(topic).map((follow) => follow.turn)) > asked;
  const removeAt = (
    topics: readonly string[],
    asked: number,
    spares: Spares,
    session = open
  ): void => {
    const { wishes, lateCallsUntil } = session;
    for (const interest of new Set(topics.map(interestOf))) {
      const { followed, removed } = wishFor(interest, session);
      for (const follow of waitingFor(interest, session)) {
        if (follow.turn > asked) continue;
        if (!spares(follow, interest)) follow.turns.set(interest, OVERTAKEN);
        else if (turnFor(follow, interest) >= removed) {
          follow.turns.set(interest, Math.max(removed, asked));
        }
      }
      if (removed > asked) continue;
      wishes.set(interest, { followed, removed: asked, leftAt: turn });
      if (now() >= (lateCallsUntil.get(interest) ?? 0)) lateCallsUntil.delete(interest);
    }
  };
  const remove = (topics: readonly string[]): number => {
    turn += 1;
    removeAt(topics, turn, () => false);
    return turn;
  };
  const isAwaited = (topic: string): boolean => standing(topic).length > 0;
  return {
    moveTo(sessionID, isContinued) {
      const { wishes } = open;
      open = turnsOf(sessionID);
      if (!isContinued) return;
      for (const [interest, wish] of wishes) open.wishes.set(interest, wish);
    },
    follow(topics, at = now(), asked = 0) {
      turn += 1;
      for (const topic of topics) {
        const wish = wishFor(topic);
        const { asked: askedBefore = 0, followed, removed, followedAt = at, asks = [] } = wish;
        const latest = followed > asked ? now() : at;
        open.wishes.set(interestOf(topic), {
          followed: turn,
          asked: Math.max(askedBefore, asked),
          removed,
          followedAt: Math.max(Math.min(followedAt, latest), at),
          asks: [...asks.filter((ask) => ask <= latest), at].slice(-ASKS_KEPT),
        });
      }
    },
    takeOver(topic, at) {
      const wish = wishFor(topic);
      if (wish.followed > wish.removed) return;
      open.wishes.set(interestOf(topic), { ...wish, followedAt: at, isTakenOver: true });
    },
    wait(named, at) {
      turn += 1;
      const topics = expandSubscriptionTopics(named);
      const asked: AskedFollow = {
        topics,
        names: named.map(interestOf),
        turn,
        turns: new Map(topics.map((topic) => [interestOf(topic), turn])),
        at,
        keeps: new Map(),
      };
      const session = open;
      session.waiting.add(asked);
      return {
        turn: asked.turn,
        isOvertaken: (topic) =>
          wishFor(topic, session).removed > turnFor(asked, topic) ||
          [...session.removing].some(
            (removal) =>
              removal.turn > asked.turn &&
              removal.interests.has(interestOf(topic)) &&
              !removal.spares(asked, interestOf(topic))
          ),
        end() {
          session.waiting.delete(asked);
          return keptBy(asked, session).flatMap(([topic, leftAt]) => {
            const heirs = standing(topic, session);
            for (const { keeps } of heirs) keeps.set(topic, leftAt);
            return heirs.length === 0 ? [topic] : [];
          });
        },
      };
    },
    waitToRemove(topics, unfollow = { named: topics }) {
      turn += 1;
      const asked: AskedRemoval = {
        interests: new Set(topics.map(interestOf)),
        turn,
        spares: sparedBy(unfollow),
      };
      const session = open;
      session.removing.add(asked);
      return {
        turn: asked.turn,
        end(removed) {
          session.removing.delete(asked);
          turn += 1;
          removeAt(removed, asked.turn, asked.spares, session);
        },
      };
    },
    askToUnfollow() {
      turn += 1;
      return turn;
    },
    unfollow(topics, named, asked) {
      const spares = sparedBy({ named });
      const ended = topics.filter((topic) => {
        const interest = interestOf(topic);
        for (const follow of waitingFor(topic)) {
          if (follow.turn > asked || spares(follow, interest)) continue;
          follow.turns.set(interest, OVERTAKEN);
        }
        if ((wishFor(topic).asked ?? 0) > asked) return false;
        const heirs = standing(topic);
        for (const { keeps } of heirs) keeps.set(topic, turn);
        return heirs.length === 0;
      });
      remove(ended);
      return ended;
    },
    remove,
    removeUnawaited(topics) {
      remove(topics.filter((topic) => !isAwaited(topic)));
    },
    newest: () => turn,
    forgetFollowTimes() {
      const { wishes } = open;
      for (const [interest, { followedAt: _, asks: __, ...wish }] of wishes)
        wishes.set(interest, wish);
    },
    isFollowedAgain: (topic, asked) => wishFor(topic).followed > asked,
    isLeftSince: (topic, turn) => (wishFor(topic).leftAt ?? 0) > turn,
    isFollowedAfter(topic, askedAt) {
      const { followedAt = Number.NEGATIVE_INFINITY, isTakenOver } = wishFor(topic);
      return isTakenOver === true
        ? askedAt <= followedAt + FOLLOW_CLOCK_ALLOWANCE_MS
        : askedAt < followedAt - FOLLOW_CLOCK_ALLOWANCE_MS;
    },
    ownAskAt(topic, leftAt) {
      const { followedAt, asks, isTakenOver } = wishFor(topic);
      return isTakenOver === true ? undefined : (asks?.find((at) => at >= leftAt) ?? followedAt);
    },
    expectLateCall(sessionID, topics) {
      const { lateCallsUntil } = turnsOf(sessionID);
      for (const topic of topics) lateCallsUntil.set(interestOf(topic), now() + CALL_MAX_MS);
    },
    awaited: () => [...open.waiting].flatMap(({ topics }) => topics).filter(isAwaited),
    isAwaited,
    leftToWaiting: () =>
      [...open.waiting].flatMap((follow) => keptBy(follow)).map(([topic]) => topic),
    returned(row) {
      const { lateCallsUntil } = open;
      const left = new Set<string>();
      for (const [interest, until] of lateCallsUntil) {
        if (now() < until) continue;
        lateCallsUntil.delete(interest);
        const { removed } = wishFor(interest);
        if (removed > 0 && !isFollowedSince(interest, removed)) left.add(interest);
      }
      return row.filter((topic) => left.has(interestOf(topic)) && !isInboxOrRoleTopic(topic));
    },
  };
}

function claimedBefore(records: RecordView, removal: Removal): Removal {
  const saved: Removal = { ...removal, ...savedRemovals(records).get(removal.eventId) };
  const followed = new Set(savedFollows(records).state?.topics);
  return { ...saved, topics: noLongerFollowed(saved.topics, (topic) => followed.has(topic)) };
}

export interface FollowLine {
  readonly change: FollowPayload;
  readonly askedAt?: number | undefined;
}

export interface FollowRecords {
  readonly now: () => number;
  inOrder<T>(write: () => Promise<T>): Promise<T>;
  saved(known: LedgerState | undefined): Promise<LedgerState | undefined>;
  current(): Promise<SavedFollows>;
  append(lines: readonly FollowLine[]): Promise<unknown>;
}

export interface RemovalRecords {
  readonly binding: Binding;
  readonly now: () => number;
  appendIf(records: readonly HostRecord[], may: MayWrite): Promise<boolean>;
}

export interface SavedChanges {
  readonly added: FollowLists;
  readonly left: readonly string[];
  readonly leftAt: ReadonlyMap<string, number | undefined>;
  readonly since: ReadonlyMap<string, number>;
  readonly dated: readonly string[];
}

export interface KeptFollows extends LedgerState {
  readonly askedAt?: ReadonlyMap<string, number | undefined>;
}

export type TakeFollows = (changes: SavedChanges) => KeptFollows;

export interface FollowWriter {
  save(list: LedgerState): Promise<LedgerState | undefined>;
  takeChanges(take: TakeFollows): Promise<void>;
  newest(): LedgerState | undefined;
  known(): LedgerState | undefined;
  isSaved(): boolean;
}

interface AskedList {
  readonly list: LedgerState;
  readonly known: number;
}

async function refusedBy(
  records: Pick<RemovalRecords, "appendIf">,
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

export async function claimIn(
  records: RemovalRecords,
  { eventId, topics: named, askedAt }: RemovalRequest,
  known: LedgerState | undefined,
  isKept: (topic: string) => boolean,
  changesFor: (topics: readonly string[]) => readonly TopicChange[]
): Promise<Removal> {
  const endedIn = (follows: LedgerState | undefined): readonly string[] => {
    const names = new Set(follows?.asked);
    const ended = new Set(
      endedTopics(named, (topic) => names.has(topic)).filter((topic) => !isKept(topic))
    );
    const stays = new Set(follows?.topics.filter((topic) => !ended.has(topic)));
    return noLongerFollowed([...ended], (topic) => stays.has(topic));
  };
  let saved = known;
  for (;;) {
    const topics = endedIn(saved);
    const removal: Removal = { eventId, topics, state: "taken-out" };
    const claim = removalClaim(
      records.binding,
      removal,
      records.now(),
      askedAt,
      changesFor(topics)
    );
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

const followsIn = (state: LedgerState | undefined): LedgerState => ({
  topics: state?.topics ?? [],
  asked: state?.asked,
});

export function createFollowWriter(records: FollowRecords): FollowWriter {
  let follows: LedgerState | undefined;
  let asked: AskedList | undefined;
  const unfollows: FollowPayload[] = [];
  const undated = new Map<string, number>();
  const withClaims = ({ list, known }: AskedList): LedgerState =>
    unfollows.slice(known).reduce<LedgerState>(followsAfter, list);
  return {
    save(list) {
      const own = { list, known: unfollows.length };
      const askedAt = records.now();
      asked = own;
      return records.inOrder(async () => {
        const next = withClaims(own);
        follows = await records.saved(follows);
        const change = followChange(follows, next);
        if (change !== undefined) await records.append([{ change, askedAt }]);
        follows = next;
        if (asked === own) asked = undefined;
        return next === list ? undefined : next;
      });
    },
    takeChanges: (take) =>
      records.inOrder(async () => {
        const { state, position, addedAt, leftAt } = await records.current();
        follows = await records.saved(follows);
        const change = followChange(followsIn(follows), followsIn(state));
        const since = new Map(Object.entries(position?.follows ?? {}));
        const dated = [...undated.keys()].filter((topic) => since.has(topic));
        for (const topic of dated) undated.delete(topic);
        const { added, removed } =
          change?.operation === "change" ? change : { added: {}, removed: {} };
        if (change === undefined && dated.length === 0) return;
        for (const topic of added.topics ?? []) {
          const at = addedAt.get(topic);
          if (at !== undefined && !since.has(topic)) undated.set(topic, at);
        }
        const {
          askedAt,
          topics,
          asked: names,
        } = take({
          added,
          left: removed.topics ?? [],
          leftAt,
          since: new Map([...undated, ...since]),
          dated,
        });
        const back = [...new Set(topics.map((topic) => askedAt?.get(topic)))].flatMap((at) => {
          const isOfAsk = (topic: string) => askedAt?.get(topic) === at;
          const kept = { topics: topics.filter(isOfAsk), asked: names?.filter(isOfAsk) };
          const line = followChange(undefined, kept);
          return line === undefined ? [] : [{ change: line, askedAt: at }];
        });
        for (const each of [change, ...back.map((line) => line.change)]) {
          if (each === undefined) continue;
          unfollows.push(each);
          follows = followsAfter(follows, each);
        }
        if (back.length > 0) await records.append(back);
      }),
    newest: () => (asked === undefined ? follows : withClaims(asked)),
    known: () => follows,
    isSaved: () => asked === undefined,
  };
}

const isDispatchTopic = (topic: string): boolean =>
  normalizeSubscriptionTopic(topic).startsWith(DISPATCH_TOPIC_PREFIX);

export function removalRequest(
  { data, storedAtMs }: { readonly data: string; readonly storedAtMs: number },
  sessionID: string,
  log: (text: string) => void
): RemovalRequest | undefined {
  const { topics = [], askedAt = storedAtMs } = subscriptionRemoval(data, sessionID) ?? {};
  if (topics.length === 0) return undefined;
  const { event_id: eventId } = JSON.parse(data) as { readonly event_id?: unknown };
  if (typeof eventId === "string" && eventId !== "") return { eventId, topics, askedAt };
  log(`a removal of ${topics.join(", ")} has no event id, so it changes nothing`);
  return undefined;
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

  const askEnvoy = (topics: readonly string[]): Promise<UnfollowAnswer> =>
    host.inTurn(topics, async () => {
      host.signal.throwIfAborted();
      const left = noLongerFollowed(topics, (topic) => host.isFollowed(topic));
      return left.length === 0 ? "committed" : await host.unfollow(left);
    });

  const untilEnded = async (removal: Removal): Promise<void> => {
    await host.followsBack;
    for (let wait = UNFOLLOW_WAIT_MS; ; wait = Math.min(wait * 2, UNFOLLOW_WAIT_MAX_MS)) {
      const answer = await askEnvoy(removal.topics);
      host.signal.throwIfAborted();
      if (answer === "committed") return;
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
    if (isUnconfirmed(removal)) {
      await untilEnded(removal);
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

  const takeOut = async (
    eventId: string,
    named: readonly string[],
    askedAt: number | undefined
  ): Promise<void> => {
    await host.followsBack;
    host.signal.throwIfAborted();
    const isNewer = (topic: string): boolean =>
      askedAt !== undefined && host.isFollowedAfter(topic, askedAt);
    const { turn, end } = host.turns.waitToRemove(
      host.followed.endedBy(named).filter((topic) => !isNewer(topic)),
      { named, askedAt }
    );
    const isFollowedSince = (topic: string): boolean => host.turns.isFollowedAgain(topic, turn);
    let ended: readonly string[] = [];
    let claimed: Removal;
    try {
      claimed = await host.claim(
        { eventId, topics: named, askedAt },
        (topic) => isNewer(topic) || isFollowedSince(topic)
      );
      ended = claimed.topics.filter((topic) => !isFollowedSince(topic));
    } finally {
      end(ended);
    }
    host.signal.throwIfAborted();
    known.set(claimed.eventId, claimed);
    const dropped = host.takeOut(ended, named, askedAt);
    if (claimed.state !== "reported") run(claimed);
    await dropped;
  };

  const carryOut = async ({ eventId, topics, askedAt }: RemovalRequest): Promise<void> => {
    const named = topics.filter(isDispatchTopic);
    const foreign = topics.filter((topic) => topic !== "" && !isDispatchTopic(topic));
    if (foreign.length > 0) {
      host.log(`request ${eventId} names topics that are not Dispatch's: ${foreign.join(", ")}`);
      if (named.length === 0) return;
    }
    if (!known.has(eventId) && !takenOut.has(eventId)) {
      const spellings = named.map(normalizeSubscriptionTopic).flatMap(topicForms);
      takenOut.set(eventId, takeOut(eventId, spellings, askedAt));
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
        requests.push(
          ...page.map(({ event_id: eventId, topics, requested_at }) => ({
            eventId,
            topics,
            askedAt: rfc3339MillisIfSet(requested_at),
          }))
        );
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
      for (const removal of known.values()) {
        if (isUnconfirmed(removal)) host.turns.removeUnawaited(removal.topics);
        if (removal.state !== "reported") run(removal);
      }
      ask();
    },
    carryOut,
    ask,
    connected() {
      if (now() - answeredAt >= ASK_AFTER_MS) ask();
    },
  };
}
