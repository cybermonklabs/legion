import { setTimeout as delay } from "node:timers/promises";
import { isDeepStrictEqual } from "node:util";
import {
  DISPATCH_TOPIC_PREFIX,
  legacyTwin,
  normalizeSubscriptionTopic,
  ROLE_TOPIC_PREFIX,
  topicForms,
} from "@legion/contracts";
import type { LedgerState } from "../delivery-ledger";
import { answeredByOlderBuild, type DispatchClient, DispatchServiceError } from "../dispatch-http";
import { subscriptionRemoval } from "../dispatch-subscribe";
import { messageFor } from "../errors";
import { rfc3339MillisIfSet } from "../rfc3339";
import { isInboxOrRoleTopic, rememberedTopics } from "../stream-topics";
import {
  EnvoyApiError,
  EnvoyStoppingError,
  EnvoyUnreachedError,
  expandSubscriptionTopics,
  listenerRoleKey,
  roleClaimMayLand,
  type UnsubscribeInput,
} from "../transport";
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
import {
  type AskedAt,
  asksAlone,
  type FollowLine,
  followChange,
  followsAfter,
  linesByAsk,
  type SavedFollows,
  savedFollows,
  unfollowChange,
} from "./saved-follows";

export type Removal = HostRecordPayloads["removal"];

export type RemovalRequest = Pick<Removal, "eventId" | "topics"> & {
  readonly askedAt?: number | undefined;
};

export type UnfollowAnswer = "committed" | "unanswered" | { readonly refused: string };

export type RemovalDispatch = Pick<
  DispatchClient,
  "unsubscribeRequests" | "reportUnsubscribeRequest"
>;

export type IsKept = (topic: string, savedAskAt?: number) => boolean;

export interface RemovalHost {
  readonly sessionID: string;
  readonly signal: AbortSignal;
  readonly followsBack?: Promise<void>;
  dispatch(timeoutMs: number): Promise<RemovalDispatch | undefined>;
  readonly followed: Pick<FollowedTopics, "asked" | "endedBy">;
  readonly turns: TopicTurns;
  isFollowed(topic: string): boolean;
  lastAskAt(topic: string): number | undefined;
  claim(request: RemovalRequest, isKept?: IsKept): Promise<Removal>;
  takeOut(topics: readonly string[], named: readonly string[], askedAt?: number): Promise<void>;
  save(removal: Removal): Promise<void>;
  inTurn<T>(topics: readonly string[], ask: () => Promise<T>): Promise<T>;
  unfollow(topics: readonly string[]): Promise<UnfollowAnswer>;
  cleared(topics: readonly string[]): Promise<unknown>;
  tell(text: string, eventId: string): Promise<void>;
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
  restoreAsk(topic: string, savedAskAt?: number, since?: number): void;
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
  lastAskAt(topic: string): number | undefined;
  isReplacedAsk(topic: string, askedAt: number): boolean;
  ownAskAt(topic: string, leftAt: number): number | undefined;
  expectLateCall(sessionID: string, topics: readonly string[]): void;
  awaited(): readonly string[];
  isAwaited(topic: string): boolean;
  leftToWaiting(): readonly string[];
  returned(row: readonly string[]): readonly string[];
}

export interface OwnRemoval {
  readonly topics: readonly string[];
  readonly shortKeys?: readonly string[];
  isFollowed(topic: string): boolean;
  send(topics: readonly string[]): Promise<UnfollowAnswer>;
  cleared(topics: readonly string[]): Promise<unknown>;
}

export interface RemovalResult {
  readonly went: readonly string[];
  readonly stayed: readonly string[];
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
  readonly replacedAskAt?: number;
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

export function isAskedAfter(
  askedAt: number,
  ownAskAt = Number.NEGATIVE_INFINITY,
  savedAskAt = Number.NEGATIVE_INFINITY
): boolean {
  return savedAskAt > ownAskAt
    ? askedAt <= savedAskAt + FOLLOW_CLOCK_ALLOWANCE_MS
    : askedAt < ownAskAt - FOLLOW_CLOCK_ALLOWANCE_MS;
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
  const lastAskAt = (topic: string): number | undefined => wishFor(topic).followedAt || undefined;
  const follow: TopicTurns["follow"] = (topics, at = now(), asked = 0) => {
    turn += 1;
    for (const topic of topics) {
      const wish = wishFor(topic);
      const { asked: askedBefore = 0, followed, removed, followedAt = at, asks = [] } = wish;
      const latest = followed > asked ? now() : at;
      const { replacedAskAt = Number.NEGATIVE_INFINITY } = wish;
      open.wishes.set(interestOf(topic), {
        followed: turn,
        asked: Math.max(askedBefore, asked),
        removed,
        followedAt: Math.max(Math.min(followedAt, latest), at),
        asks: [...asks.filter((ask) => ask <= latest), at].slice(-ASKS_KEPT),
        replacedAskAt: Math.max(replacedAskAt, ...asks.filter((ask) => ask > latest)),
      });
    }
  };
  return {
    moveTo(sessionID, isContinued) {
      const { wishes } = open;
      open = turnsOf(sessionID);
      if (!isContinued) return;
      for (const [interest, wish] of wishes) open.wishes.set(interest, wish);
    },
    follow,
    restoreAsk(topic, savedAskAt = 0, since = 0) {
      follow([topic], Math.max(since, Math.min(savedAskAt, now())));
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
      for (const [interest, { followedAt: _, asks: __, replacedAskAt: ___, ...wish }] of wishes)
        wishes.set(interest, wish);
    },
    isFollowedAgain: (topic, asked) => wishFor(topic).followed > asked,
    isLeftSince: (topic, turn) => (wishFor(topic).leftAt ?? 0) > turn,
    lastAskAt,
    isReplacedAsk: (topic, askedAt) =>
      askedAt <= (wishFor(topic).replacedAskAt ?? Number.NEGATIVE_INFINITY),
    ownAskAt(topic, leftAt) {
      const fitting = (wishFor(topic).asks ?? []).filter((at) => at > 0 && at >= leftAt);
      return fitting.length === 0 ? lastAskAt(topic) : Math.min(...fitting);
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

export async function removeTopics(
  turns: TopicTurns,
  { topics, shortKeys = [], isFollowed, send, cleared }: OwnRemoval
): Promise<RemovalResult> {
  const went = noLongerFollowed(topics, isFollowed);
  const stayed = topics.filter((topic) => !went.includes(topic));
  if (went.length === 0 && shortKeys.length === 0) return { went, stayed, answer: "committed" };
  const sentAt = turns.newest();
  const answer = await send(went);
  if (answer === "committed") {
    await cleared(went.filter((topic) => !turns.isFollowedAgain(topic, sentAt)));
  }
  return { went, stayed, answer };
}

export interface RoleHandBack {
  readonly role: string;
  readonly sessionID: string;
  readonly leftBy: string;
  readonly epoch?: number | undefined;
}

export interface RoleHandBacks {
  send(handBack: RoleHandBack): Promise<void>;
  isUnanswered(role: string, sessionID: string): boolean;
  settle(role: string, sessionID: string): Promise<boolean>;
}

export const roleRelease = ({
  role,
  sessionID,
  leftBy,
  epoch,
}: RoleHandBack): UnsubscribeInput => ({
  sessionID,
  topics: [ROLE_TOPIC_PREFIX + role],
  clientInstanceID: leftBy,
  ...(epoch === undefined ? {} : { holderEpochs: { [role]: epoch } }),
});

export function createRoleHandBacks(
  unsubscribe: (release: UnsubscribeInput) => Promise<void>
): RoleHandBacks {
  const unanswered = new Map<string, RoleHandBack>();
  const open = new Map<string, Promise<unknown>>();
  const claimOf = (role: string, sessionID: string): string =>
    `${listenerRoleKey(role)}@${sessionID}`;
  const keyOf = ({ role, sessionID, leftBy }: RoleHandBack): string =>
    `${claimOf(role, sessionID)}@${leftBy}`;
  const unansweredOf = (claim: string): readonly RoleHandBack[] =>
    [...unanswered.values()].filter(({ role, sessionID }) => claimOf(role, sessionID) === claim);

  const oneAtATime = <T>(claim: string, call: () => Promise<T>): Promise<T> => {
    const answer = (open.get(claim) ?? Promise.resolve()).then(call).finally(() => {
      if (open.get(claim) === ended) open.delete(claim);
    });
    const ended = answer.catch(() => undefined);
    open.set(claim, ended);
    return answer;
  };

  const send = async (handBack: RoleHandBack): Promise<void> => {
    try {
      await unsubscribe(roleRelease(handBack));
    } catch (error) {
      if (roleClaimMayLand(error)) unanswered.set(keyOf(handBack), handBack);
      throw error;
    }
    unanswered.delete(keyOf(handBack));
  };

  const repeat = async (handBack: RoleHandBack): Promise<void> => {
    try {
      await send(handBack);
    } catch (error) {
      if (error instanceof EnvoyStoppingError) throw error;
      if (unfollowRefusal(error) === "unanswered" || roleClaimMayLand(error)) {
        throw new EnvoyUnreachedError(
          `role ${handBack.role} was not asked for: session ${handBack.sessionID} gave it back before, and the listener has not answered that: ${messageFor(error)}`
        );
      }
      unanswered.delete(keyOf(handBack));
    }
  };

  return {
    send: (handBack) =>
      oneAtATime(claimOf(handBack.role, handBack.sessionID), () => send(handBack)),
    isUnanswered(role, sessionID) {
      const claim = claimOf(role, sessionID);
      return open.has(claim) || unansweredOf(claim).length > 0;
    },
    settle(role, sessionID) {
      const claim = claimOf(role, sessionID);
      return oneAtATime(claim, async () => {
        const owed = unansweredOf(claim);
        for (const handBack of owed) await repeat(handBack);
        return owed.length > 0;
      });
    },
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
  current(): Promise<SavedFollows>;
  append(records: readonly HostRecord[]): Promise<unknown>;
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
  ownTimes(follows: Readonly<Record<string, number>>): Record<string, number>;
  followAlways(topics: readonly string[], named: readonly string[]): Promise<readonly string[]>;
  claim(request: RemovalRequest, isKept?: IsKept): Promise<Removal>;
  newest(): LedgerState | undefined;
  known(): LedgerState | undefined;
  isSaved(): boolean;
}

interface AskedList {
  readonly list: LedgerState;
  readonly known: number;
}

async function refusedBy(
  records: Pick<FollowRecords, "appendIf">,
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
  records: Pick<FollowRecords, "appendIf" | "binding" | "now">,
  { eventId, topics: named, askedAt }: RemovalRequest,
  known: LedgerState | undefined,
  unsaved: FollowPayload | undefined,
  isKept: IsKept,
  changesFor: (topics: readonly string[]) => readonly TopicChange[] = () => []
): Promise<Removal> {
  const endedIn = ({
    state,
    lastAskAt,
  }: Partial<Pick<SavedFollows, "state" | "lastAskAt">>): readonly string[] => {
    const follows = unsaved === undefined ? state : followsAfter(state, unsaved);
    const names = new Set(follows?.asked);
    const ended = new Set(
      endedTopics(named, (topic) => names.has(topic)).filter(
        (topic) => !isKept(topic, lastAskAt?.get(topic))
      )
    );
    const stays = new Set(follows?.topics.filter((topic) => !ended.has(topic)));
    return noLongerFollowed([...ended], (topic) => stays.has(topic));
  };
  let saved: Parameters<typeof endedIn>[0] = { state: known };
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
      (view) => claim.may(view) && isDeepStrictEqual(endedIn(savedFollows(view)), topics)
    );
    if (newer === undefined) return removal;
    if (!claim.may(newer)) return claimedBefore(newer, removal);
    saved = savedFollows(newer);
  }
}

const followsIn = (state: LedgerState | undefined): LedgerState => ({
  topics: state?.topics ?? [],
  asked: state?.asked,
});

export function createFollowWriter(
  records: FollowRecords,
  lastAskAt: AskedAt,
  leaves: () => ReadonlyMap<string, number> = () => new Map()
): FollowWriter {
  let follows: LedgerState | undefined;
  let asked: AskedList | undefined;
  const unfollows: FollowPayload[] = [];
  const undated = new Map<string, number>();
  const withClaims = ({ list, known }: AskedList): LedgerState =>
    unfollows.slice(known).reduce<LedgerState>(followsAfter, list);
  const lastAsksFor = (topics: readonly string[]): AskedAt => {
    const asks = new Map(topics.map((topic) => [topic, lastAskAt(topic)]));
    return (topic) => asks.get(topic);
  };
  const saveLines = (lines: readonly FollowLine[]): Promise<unknown> =>
    records.append(
      lines.map(({ change, askedAt = records.now() }) =>
        hostRecord(records.binding, "follow-change", change, askedAt)
      )
    );
  const leaveLines = (
    next: LedgerState,
    leftAt: ReadonlyMap<string, number>
  ): readonly FollowLine[] => {
    const gone = (follows?.topics ?? []).filter(
      (topic) => leftAt.has(topic) && !next.topics.includes(topic)
    );
    return [...new Set(gone.map((topic) => leftAt.get(topic)))].map((askedAt) => ({
      change: unfollowChange(gone.filter((topic) => leftAt.get(topic) === askedAt)),
      askedAt,
    }));
  };
  const append = async (
    topics: readonly string[],
    names: readonly string[],
    askedAt: AskedAt
  ): Promise<void> => {
    const change: FollowPayload = {
      operation: "change",
      added: { topics: [...topics], ...(names.length === 0 ? {} : { asked: names }) },
      removed: {},
    };
    await saveLines(linesByAsk(change, askedAt));
    follows = followsAfter(await records.saved(follows), change);
  };
  return {
    save(list) {
      const own = { list, known: unfollows.length };
      const at = records.now();
      const askOf = lastAsksFor([...list.topics, ...(list.asked ?? [])]);
      const leftAt = leaves();
      asked = own;
      return records.inOrder(async () => {
        const next = withClaims(own);
        follows = await records.saved(follows);
        const left = leaveLines(next, leftAt);
        const change = followChange(
          left.reduce<LedgerState | undefined>(
            (state, { change }) => followsAfter(state, change),
            follows
          ),
          next
        );
        const others = change === undefined ? [] : linesByAsk(change, askOf);
        const lines = [...left, ...others];
        if (lines.length > 0)
          await saveLines(lines.map(({ change, askedAt = at }) => ({ change, askedAt })));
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
        const back = followChange(undefined, { topics, asked: names });
        for (const each of [change, back]) {
          if (each === undefined) continue;
          unfollows.push(each);
          follows = followsAfter(follows, each);
        }
        if (back === undefined) return;
        const isAskedAgain = (topic: string) => lastAskAt(topic) !== askedAt?.get(topic);
        await saveLines([
          ...linesByAsk(back, (topic) => askedAt?.get(topic)),
          ...asksAlone(topics.filter(isAskedAgain), (names ?? []).filter(isAskedAgain), lastAskAt),
        ]);
      }),
    ownTimes: (times) =>
      Object.fromEntries(
        Object.entries(times).filter(([topic, since]) => undated.get(topic) !== since)
      ),
    followAlways(topics, named) {
      const saved = rememberedTopics(topics);
      const names = named.map(normalizeSubscriptionTopic).filter((topic) => saved.includes(topic));
      const askedAt = lastAsksFor([...saved, ...names]);
      return records.inOrder(async () => {
        if (saved.length > 0) await append(saved, names, askedAt);
        return saved;
      });
    },
    claim: (request, isKept = () => false) =>
      records.inOrder(async () => {
        follows = await records.saved(follows);
        const unsaved = asked && followChange(follows, withClaims(asked));
        const removal = await claimIn(records, request, follows, unsaved, isKept);
        const change = unfollowChange(removal.topics);
        unfollows.push(change);
        follows = followsAfter(follows, change);
        return removal;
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
  const startedAt = now();
  let answeredAt = startedAt;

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

  const askListener = (topics: readonly string[]): Promise<RemovalResult> =>
    host.inTurn(topics, async () => {
      host.signal.throwIfAborted();
      return await removeTopics(host.turns, {
        topics,
        isFollowed: (topic) => host.isFollowed(topic),
        send: (left) => host.unfollow(left),
        cleared: (left) => host.cleared(left),
      });
    });

  const isEnded = async (removal: Removal): Promise<boolean> => {
    await host.followsBack;
    for (let wait = UNFOLLOW_WAIT_MS; ; wait = Math.min(wait * 2, UNFOLLOW_WAIT_MAX_MS)) {
      const { went, answer } = await askListener(removal.topics);
      host.signal.throwIfAborted();
      if (answer === "committed") return true;
      if (answer !== "unanswered") {
        const topics = went.join(", ");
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
    if (isUnconfirmed(removal)) {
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

  const takeOut = async (
    eventId: string,
    named: readonly string[],
    askedAt: number | undefined
  ): Promise<void> => {
    await host.followsBack;
    host.signal.throwIfAborted();
    const countedAsk = (topic: string, savedAskAt: number): number | undefined => {
      if (host.turns.isReplacedAsk(topic, savedAskAt)) return undefined;
      return savedAskAt > now() + FOLLOW_CLOCK_ALLOWANCE_MS ? startedAt : savedAskAt;
    };
    const isNewer: IsKept = (topic, savedAskAt) =>
      askedAt !== undefined &&
      isAskedAfter(
        askedAt,
        host.lastAskAt(topic),
        savedAskAt === undefined ? undefined : countedAsk(topic, savedAskAt)
      );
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
        (topic, savedAskAt) => isNewer(topic, savedAskAt) || isFollowedSince(topic)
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

  const carryOutListed = async (request: RemovalRequest): Promise<void> => {
    const { eventId, topics, askedAt = Number.NEGATIVE_INFINITY } = request;
    await host.followsBack;
    const followed = topics.map((topic) => ({
      topic,
      held: host.followed
        .endedBy(topicForms(normalizeSubscriptionTopic(topic)))
        .filter((form) => host.isFollowed(form)),
    }));
    await carryOut(request);
    host.signal.throwIfAborted();
    const ended = followed.filter(({ held }) => held.some((form) => !host.isFollowed(form)));
    if (ended.length === 0 || now() - askedAt < ASK_AFTER_MS) return;
    const names = ended.map(({ topic }) => topic).join(", ");
    const text =
      `A person asked to end this session's subscription to ${names}, and the session no longer ` +
      "follows it. This comes from Dispatch's list of requests, since the message about it is no " +
      "longer kept.";
    inBackground(host.tell(text, `ended.${eventId}`));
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
        if (before === undefined) await carryOutListed(request);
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
