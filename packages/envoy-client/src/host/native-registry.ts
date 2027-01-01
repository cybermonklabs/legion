import {
  normalizeSubscriptionTopic,
  parseRoleClaimKey,
  ROLE_TOPIC_PREFIX,
} from "@legion/contracts";
import { LoggableError } from "../errors";
import { machineID } from "../machine";
import type { NativeClock } from "../native/clock";
import { type EnvoyClient, listenerRoleKey, type RoleInfo, UNNAMED_HOLDER } from "../transport";
import { isOwnSubject } from "./follows";
import type { RecordView } from "./records";
import { savedFollows } from "./saved-follows";
import { notAtEnvoy, unlistedWishes } from "./session-mail-news";
import { roleKey } from "./session-outage";
import type { RegistrationAnswer, SessionRegistry } from "./session-registry";
import type { NativeSession, RoleName } from "./session-transport";

const ROLE_ANSWER_WITHIN_MS = 10_000;

export interface NativeRegistryOptions {
  readonly sessionID: string;
  readonly clientInstanceID: string;
  readonly native: NativeSession;
  readonly view: () => Promise<RecordView>;
  readonly directory: () => string;
  readonly listener: Pick<
    EnvoyClient,
    "getInterest" | "getRole" | "unregisterSession" | "unsubscribe"
  >;
  readonly wasNative: (sessionID: string) => boolean;
  readonly isSubagentAddress?: (topic: string) => boolean;
  readonly clock: NativeClock;
  readonly began: (topics: readonly string[], times: ReadonlyMap<string, number>) => void;
  readonly ended: (topics: readonly string[]) => void;
  readonly roleMoved: (isHeld: boolean) => void;
}

export interface NativeRegistry extends SessionRegistry {
  sync(view?: RecordView, knownTopics?: readonly string[]): Promise<void>;
  follow(topics: readonly string[], view?: RecordView): Promise<RegistrationAnswer>;
  roleAnswered(role: RoleName, isHeld: boolean): void;
  roles(): readonly RoleName[];
  claimUnderWay(role: string): string | undefined;
  tellGrant(role: string, text: string): void;
}

const roleName = (role: string): RoleName => parseRoleClaimKey(listenerRoleKey(role));

const roleOf = (topic: string): RoleName | undefined =>
  topic.startsWith(ROLE_TOPIC_PREFIX) ? roleName(topic.slice(ROLE_TOPIC_PREFIX.length)) : undefined;

export function createNativeRegistry(options: NativeRegistryOptions): NativeRegistry {
  const { sessionID, native, listener, clock } = options;
  const held = new Map<string, RoleName>();
  const waiting = new Map<string, ReturnType<typeof Promise.withResolvers<boolean>>>();
  let known: Set<string> | undefined;

  const isAddress = (topic: string): boolean =>
    isOwnSubject(sessionID, topic) || options.isSubagentAddress?.(topic) === true;
  const isFollow = (topic: string): boolean => !isAddress(topic) && roleOf(topic) === undefined;
  const followsIn = (view: RecordView): ReadonlySet<string> => {
    const topics = savedFollows(view).state?.topics ?? unlistedWishes(view).follow;
    return new Set(topics.filter(isFollow));
  };
  const follows = async (): Promise<ReadonlySet<string>> => followsIn(await options.view());
  const inSpellingOf = (
    saved: ReadonlySet<string>,
    topics: readonly string[]
  ): ReadonlySet<string> => {
    const spelled = new Map([...saved].map((topic) => [normalizeSubscriptionTopic(topic), topic]));
    return new Set(
      topics
        .filter(isFollow)
        .map((topic) => spelled.get(normalizeSubscriptionTopic(topic)) ?? topic)
    );
  };
  const interest = (topics: Iterable<string>) => ({
    session_id: sessionID,
    machine_id: machineID(),
    dir: options.directory(),
    topics: [...topics],
  });

  const answerWithin = async (answer: Promise<boolean>): Promise<boolean | undefined> => {
    const late = Promise.withResolvers<undefined>();
    const cancel = clock.setTimer(ROLE_ANSWER_WITHIN_MS, () => late.resolve(undefined));
    try {
      return await Promise.race([answer, late.promise]);
    } finally {
      cancel();
    }
  };

  const otherHolder = async (role: string): Promise<string | undefined> => {
    const { holder } = await listener.getRole(role).catch(() => ({ holder: sessionID }));
    return holder === sessionID ? undefined : holder;
  };

  return {
    async sync(given, knownTopics) {
      const view = given ?? (await options.view());
      const saved = followsIn(view);
      const before =
        known ?? (knownTopics === undefined ? saved : inSpellingOf(saved, knownTopics));
      known = new Set(saved);
      const ended = [...before].filter((topic) => !saved.has(topic));
      const began = [...saved].filter((topic) => !before.has(topic));
      if (ended.length > 0) options.ended(ended);
      if (began.length > 0) options.began(began, savedFollows(view).addedAt);
    },
    async follow(topics, given) {
      const view = given ?? (await options.view());
      const atEnvoy = new Set(followsIn(view));
      for (const topic of notAtEnvoy(view)) atEnvoy.delete(topic);
      const wanted = topics.filter((topic) => !atEnvoy.has(topic) && isFollow(topic));
      if (wanted.length > 0) {
        await native.change(wanted.map((topic) => ({ topic, kind: "follow" })));
        for (const topic of wanted) known?.add(topic);
      }
      return { ...interest(topics), subagentDirect: true };
    },
    async unsubscribe(input) {
      if (input.sessionID !== sessionID) {
        if (!options.wasNative(input.sessionID)) await listener.unsubscribe(input);
        return;
      }
      for (const topic of input.topics) {
        const role = roleOf(topic);
        if (role === undefined) continue;
        held.delete(roleKey(role));
        if ((await native.releaseRole(role, "release")) !== "taken") {
          throw new LoggableError(`Envoy has not said yet that role ${role.role} is given back`);
        }
      }
      const saved = await follows();
      const unwanted = input.topics.filter((topic) => saved.has(topic));
      if (unwanted.length === 0) return;
      await native.change(unwanted.map((topic) => ({ topic, kind: "unfollow" })));
      for (const topic of unwanted) known?.delete(topic);
    },
    async setRole({ role, soft, previousSessionID }) {
      const name = roleName(role);
      const key = roleKey(name);
      const isClaimedAgain = soft !== true && native.claimUnderWay(name) !== undefined;
      if (held.has(key) && !isClaimedAgain) return { claimed: true, warnings: [] };
      const answer = waiting.get(key) ?? Promise.withResolvers<boolean>();
      waiting.set(key, answer);
      try {
        const claim = async (): Promise<boolean> => {
          if (soft === true) native.wantRole(name, previousSessionID);
          else if (!isClaimedAgain) await native.takeRole(name);
          return await answer.promise;
        };
        const isHeld = await answerWithin(claim());
        if (isHeld === undefined) {
          if (soft !== true) native.tellGrant(name);
          throw new LoggableError(`Envoy has not said yet whether this session holds role ${role}`);
        }
        if (isHeld) return { claimed: true, warnings: [] };
      } finally {
        if (waiting.get(key) === answer) waiting.delete(key);
      }
      void native.releaseRole(name, "release").catch(() => undefined);
      const holder = await otherHolder(role);
      if (holder === undefined && soft !== true) {
        throw new LoggableError(
          `Envoy did not give this session role ${role}, and named no holder`
        );
      }
      return { claimed: false, holder: holder ?? UNNAMED_HOLDER };
    },
    async getRole(role): Promise<RoleInfo> {
      if (held.has(roleKey(roleName(role)))) {
        return {
          role,
          holder: sessionID,
          last_seen: Math.round(clock.now()),
          state: "live",
          holder_state: "live",
          client_instance_id: options.clientInstanceID,
        };
      }
      const named = await listener.getRole(role);
      return named.holder === sessionID ? { ...named, handed_back: true } : named;
    },
    async getInterest(asked) {
      if (asked !== sessionID) return listener.getInterest(asked);
      return interest(await follows());
    },
    async unregisterSession(input) {
      if (!options.wasNative(input.sessionID)) await listener.unregisterSession(input);
    },
    roleAnswered(role, isHeld) {
      const key = roleKey(role);
      const isLost = held.has(key) && !isHeld;
      if (isHeld) held.set(key, role);
      else held.delete(key);
      const answer = waiting.get(key);
      answer?.resolve(isHeld);
      if (answer === undefined || isLost) options.roleMoved(isHeld);
    },
    roles: () => [...held.values()],
    claimUnderWay: (role) => native.claimUnderWay(roleName(role)),
    tellGrant: (role, text) => native.tellGrant(roleName(role), text),
  };
}
