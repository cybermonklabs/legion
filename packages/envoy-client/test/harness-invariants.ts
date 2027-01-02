import { legacyTwin, normalizeSubscriptionTopic } from "@legion/contracts";
import type { ConsumerDeliverySnapshot } from "../src/consumer-delivery";
import type { LedgerState } from "../src/delivery-ledger";
import type { HostRecord } from "../src/host/records";
import { followsAfter } from "../src/host/saved-follows";
import { seededDraw } from "./harness-scheduler";
import type { Arrival, ListenerRow } from "./listener-model";

export type Invariant =
  | "followed-survives"
  | "debt-applied"
  | "mail-starts-after-follow"
  | "follow-keeps-its-time"
  | "settles-what-was-sent"
  | "restart-follows-user"
  | "acts-settle"
  | "steps-succeed"
  | "follow-counts"
  | "drain-ends";

export type ActOutcome = "followed" | "removed" | "owed" | "left-out" | "failed" | "pending";

export type StepOutcome = "done" | "pending" | { readonly threw: string };

export type ScheduleEntry =
  | {
      readonly kind: "start";
      readonly process: string;
      readonly outcome: StepOutcome;
      readonly saved: LedgerState | undefined;
    }
  | {
      readonly kind: "visit";
      readonly process: string;
      readonly outcome: StepOutcome;
      readonly saved?: LedgerState | undefined;
    }
  | {
      readonly kind: "claim";
      readonly process: string;
      readonly outcome: StepOutcome;
    }
  | {
      readonly kind: "stop";
      readonly process: string;
      readonly outcome: StepOutcome;
      readonly saved: LedgerState | undefined;
    }
  | {
      readonly kind: "crash";
      readonly process: string;
      readonly saved: LedgerState | undefined;
    }
  | {
      readonly kind: "follow" | "unfollow";
      readonly process: string;
      readonly taken?: readonly string[];
      readonly session?: string;
      readonly saves?: number;
      readonly topics: readonly string[];
      readonly named?: readonly string[];
      readonly at: number;
      readonly calls: number;
      readonly outcome: ActOutcome;
      readonly entriesAtEnd?: number;
    }
  | {
      readonly kind: "removal";
      readonly process: string;
      readonly message?:
        | {
            readonly eventId: string;
            readonly topics: readonly string[];
            readonly storedAt: number;
          }
        | undefined;
      readonly session?: string;
      readonly saves?: number;
      readonly topics: readonly string[];
      readonly named?: readonly string[];
      readonly at: number;
      readonly calls: number;
    };

export interface HostView {
  readonly process: string;
  readonly followed: readonly string[];
}

export interface DurableView {
  readonly state?: LedgerState | undefined;
  readonly saves?: readonly LedgerState[];
  readonly removals?: readonly string[];
  readonly consumer?: Pick<ConsumerDeliverySnapshot, "follows"> | undefined;
}

export interface MailView {
  readonly frames: readonly {
    readonly eventID: string;
    readonly topic: string;
    readonly storedAt: number;
  }[];
  readonly cards: readonly { readonly eventID: string; readonly after: number }[];
  readonly answered?: readonly string[];
}

export interface Observation {
  readonly session: string;
  readonly schedule: readonly ScheduleEntry[];
  readonly log: readonly Arrival[];
  readonly row: ListenerRow | undefined;
  readonly hosts: readonly HostView[];
  readonly durable: DurableView;
  readonly mail: MailView;
  readonly limits?: readonly NamedLimit[];
  readonly quiet: boolean;
  readonly drained: boolean;
}

export interface NamedLimit {
  readonly guide: string;
  readonly sentence: string;
  readonly invariants: readonly Invariant[];
  readonly covers: (observation: Observation, act: Placed, topic: string) => boolean;
}

export interface Finding {
  readonly invariant: Invariant;
  readonly topic: string | undefined;
  readonly read: string;
}

export interface ExploreRun {
  readonly options: () => readonly string[];
  readonly play: (id: string) => Promise<void>;
  readonly observe: (drained: boolean) => Promise<Observation>;
  readonly drain: () => Promise<boolean>;
  readonly close: () => Promise<void>;
}

export interface Kept extends Finding {
  readonly sequence: readonly string[];
  readonly drained: boolean;
}

export interface Exploration {
  readonly played: number;
  readonly found: Partial<Record<Invariant, readonly Kept[]>>;
}

export interface ExploreOptions {
  readonly depth: number;
  readonly samples: number;
  readonly length: number;
  readonly seed: number;
  readonly stopAt?: (finding: Finding) => boolean;
  readonly open: () => Promise<ExploreRun>;
}

type Act = Extract<ScheduleEntry, { readonly kind: "follow" | "unfollow" }>;

type Removal = Extract<ScheduleEntry, { readonly kind: "removal" }>;

type Placed = (Act | Removal) & { readonly position: number; readonly owed: boolean };

type Settled = "followed" | "removed" | "pending" | undefined;

type Intent = { readonly intent: Exclude<Settled, undefined>; readonly by: Placed };

type Ending = Extract<ScheduleEntry, { readonly kind: "crash" | "stop" }>;

type Life = {
  readonly from: number;
  until: number;
  end?: Ending;
  savedAtNextStart?: LedgerState | undefined;
};

type Report = (finding: Finding) => void;

const KEPT = 5;

const CLOCK_ALLOWANCE_MS = 2_000;

export function topicIdentity(topic: string): string {
  const normalized = normalizeSubscriptionTopic(topic);
  return legacyTwin(normalized) ?? normalized;
}

function holds(topics: readonly string[] | undefined, topic: string): boolean {
  return topics?.some((each) => topicIdentity(each) === topic) ?? false;
}

function isAct(entry: ScheduleEntry): entry is Act | Removal {
  return entry.kind === "follow" || entry.kind === "unfollow" || entry.kind === "removal";
}

function changedNothing(act: Act): boolean {
  return act.outcome === "failed" || act.outcome === "left-out";
}

function isPending(entry: ScheduleEntry): boolean {
  return "outcome" in entry && entry.outcome === "pending";
}

/** The acts and steps that have not ended, though no crash and no stop has cut them off. */
export function unsettled(schedule: readonly ScheduleEntry[]): readonly ScheduleEntry[] {
  return schedule.filter(
    (entry) =>
      isPending(entry) &&
      !schedule.some(
        ({ kind, process }) =>
          process === entry.process &&
          (kind === "crash" || (kind === "stop" && entry.kind !== "stop"))
      )
  );
}

/** Puts a step on the schedule as pending, and its end in the same place once the work has ended. */
export async function recordStep(
  schedule: ScheduleEntry[],
  entryOf: (outcome: StepOutcome) => ScheduleEntry,
  work: Promise<unknown>
): Promise<void> {
  const at = schedule.push(entryOf("pending")) - 1;
  const outcome = await work.then(
    (): StepOutcome => "done",
    (error: unknown): StepOutcome => ({ threw: String(error) })
  );
  schedule[at] = entryOf(outcome);
}

export function savedLists(records: readonly HostRecord[]): readonly LedgerState[] {
  const lists: LedgerState[] = [];
  for (const { kind, payload } of records) {
    if (kind === "follow-change") lists.push(followsAfter(lists.at(-1), payload));
  }
  return lists;
}

export function takenRemovals(records: readonly HostRecord[]): readonly string[] {
  return records.flatMap((record) => (record.kind === "removal" ? [record.payload.eventId] : []));
}

export function removable(
  schedule: readonly ScheduleEntry[],
  topics: readonly string[],
  storedAt: number,
  session?: string
): string[] {
  const acts = schedule
    .filter(isAct)
    .filter((act) => act.session === session)
    .filter((act) => act.kind === "removal" || !changedNothing(act));
  return topics.filter((topic) => {
    const last = acts.filter((act) => holds(act.topics, topicIdentity(topic))).at(-1);
    return last?.kind === "follow" && last.at <= storedAt + CLOCK_ALLOWANCE_MS;
  });
}

function names(arrival: Arrival, topic: string): boolean {
  return (
    holds(arrival.topics, topic) || (arrival.op === "unsubscribe" && arrival.topics.length === 0)
  );
}

function appliedRemoval(arrival: Arrival): boolean {
  return arrival.op === "unsubscribe" && arrival.appliedAt !== undefined;
}

function opOf(act: Act | Removal): "subscribe" | "unsubscribe" {
  return act.kind === "follow" ? "subscribe" : "unsubscribe";
}

function endedTopics(
  acts: readonly (Act | Removal)[],
  lives: ReadonlyMap<string, Life>
): readonly (readonly string[])[] {
  const asked = new Set<string>();
  return acts.map((act) => {
    if (act.kind !== "removal" && changedNothing(act)) return act.topics;
    const isNamed = (topic: string) => holds(act.named, topicIdentity(topic));
    const isFollow = act.kind === "follow";
    const topics = act.topics.filter(
      (topic) =>
        isFollow || act.named === undefined || isNamed(topic) || !asked.has(topicIdentity(topic))
    );
    const life = isPending(act) ? lives.get(act.process) : undefined;
    const cutOff = life?.end === undefined || isPending(life.end) ? undefined : life;
    const saved = cutOff === undefined ? undefined : (cutOff.savedAtNextStart ?? cutOff.end?.saved);
    for (const topic of isFollow ? topics.filter(isNamed) : topics) {
      const identity = topicIdentity(topic);
      const isAsked = cutOff === undefined ? isFollow : holds(saved?.asked, identity);
      if (isAsked) asked.add(identity);
      else asked.delete(identity);
    }
    return topics;
  });
}

function placedActs(
  schedule: readonly ScheduleEntry[],
  log: readonly Arrival[],
  lives: ReadonlyMap<string, Life>
): Placed[] {
  const entries = schedule.flatMap((entry, position) =>
    isAct(entry) ? [{ entry, position }] : []
  );
  const ended = endedTopics(
    entries.map(({ entry }) => entry),
    lives
  );
  const acts = entries.map(({ entry, position }, at) => ({
    entry: { ...entry, topics: ended[at] ?? [] },
    position,
  }));
  return acts.map(({ entry, position }, at): Placed => {
    if (entry.kind !== "removal") {
      return { ...entry, position, owed: entry.kind === "unfollow" && entry.outcome === "owed" };
    }
    const next = acts
      .slice(at + 1)
      .find(
        ({ entry: other }) =>
          (other.calls > entry.calls || opOf(other) === opOf(entry)) &&
          other.process === entry.process &&
          other.topics.some((topic) => holds(entry.topics, topicIdentity(topic)))
      );
    const applied = log.some(
      (arrival) =>
        appliedRemoval(arrival) &&
        arrival.process === entry.process &&
        arrival.index >= entry.calls &&
        arrival.index < (next?.entry.calls ?? Number.POSITIVE_INFINITY) &&
        entry.topics.some((topic) => names(arrival, topicIdentity(topic)))
    );
    return { ...entry, position, owed: !applied };
  });
}

function canOutlast(act: Act | Removal, follow: Act, topic: string): boolean {
  return (
    act.kind === "removal" &&
    act.message !== undefined &&
    follow.taken?.includes(act.message.eventId) !== true &&
    holds(act.message.topics, topic) &&
    follow.at <= act.message.storedAt + CLOCK_ALLOWANCE_MS
  );
}

function isRemoving(act: Placed): boolean {
  return (
    act.kind === "removal" ||
    (act.kind === "unfollow" && (act.outcome === "removed" || act.outcome === "owed"))
  );
}

function livesOf(schedule: readonly ScheduleEntry[]): Map<string, Life> {
  const lives = new Map<string, Life>();
  schedule.forEach((entry, position) => {
    if (entry.kind === "start" && !lives.has(entry.process)) {
      for (const life of lives.values()) {
        if (life.until < position) life.savedAtNextStart ??= entry.saved;
      }
      lives.set(entry.process, { from: position, until: Number.POSITIVE_INFINITY });
    }
    if (entry.kind === "crash" || entry.kind === "stop") {
      const life = lives.get(entry.process);
      if (life === undefined || (life.end !== undefined && !isPending(life.end))) return;
      life.until = Math.min(life.until, position);
      life.end = entry;
    }
  });
  return lives;
}

function reading({ schedule, log }: Observation) {
  const lives = livesOf(schedule);
  const acts = placedActs(schedule, log, lives);
  const forever: Life = { from: 0, until: Number.POSITIVE_INFINITY };
  const concurrent = (one: string, other: string): boolean => {
    const first = lives.get(one) ?? forever;
    const second = lives.get(other) ?? forever;
    return one !== other && first.from < second.until && second.from < first.until;
  };
  const mayBeEnded = (kept: Placed & Act, topic: string): boolean =>
    acts.some(
      (act) =>
        canOutlast(act, kept, topic) &&
        log.some(
          (arrival) =>
            appliedRemoval(arrival) && arrival.index >= kept.calls && names(arrival, topic)
        )
    );
  const settledAs = (act: Placed, topic: string): Settled => {
    if (act.kind === "removal") return "removed";
    if (changedNothing(act)) return undefined;
    if (act.outcome === "pending") {
      const life = lives.get(act.process);
      if (life?.end === undefined || isPending(life.end)) return "pending";
      if (!holds((life.savedAtNextStart ?? life.end.saved)?.topics, topic)) {
        return act.kind === "unfollow" ? "removed" : undefined;
      }
    } else if (act.kind !== "follow") return "removed";
    return mayBeEnded(act, topic) ? "pending" : "followed";
  };
  return {
    acts,
    lives,
    concurrent,
    settledAs,
    topics: new Set(acts.flatMap((act) => act.topics.map(topicIdentity))),
    alive: (process: string): boolean =>
      (lives.get(process) ?? forever).until === Number.POSITIVE_INFINITY,
    running: [...lives.values()].some((life) => life.until === Number.POSITIVE_INFINITY),
    restartedAfter: (act: Placed): boolean =>
      schedule.some(
        (entry, position) =>
          entry.kind === "start" &&
          position > act.position &&
          entry.process !== act.process &&
          !concurrent(entry.process, act.process)
      ),
    undoneByOther: (process: string, topic: string): boolean =>
      acts.some((act) => concurrent(act.process, process) && holds(act.topics, topic)) ||
      log.some(
        (arrival) =>
          concurrent(arrival.process, process) && appliedRemoval(arrival) && names(arrival, topic)
      ),
    askedOffSince: (follow: Placed, topic: string): boolean =>
      acts.some(
        (act) =>
          act.kind === "unfollow" &&
          act.process !== follow.process &&
          holds(act.topics, topic) &&
          (act.entriesAtEnd === undefined || act.entriesAtEnd > follow.position)
      ),
  };
}

function intentOf(
  acts: readonly Placed[],
  topic: string,
  settledAs: (act: Placed, topic: string) => Settled
): Intent | undefined {
  let intent: Intent | undefined;
  for (const act of acts) {
    if (!holds(act.topics, topic)) continue;
    const settled = settledAs(act, topic);
    if (settled !== undefined) intent = { intent: settled, by: act };
  }
  return intent;
}

function standingFollow(acts: readonly Placed[], topic: string): Placed | undefined {
  let first: Placed | undefined;
  for (const act of acts) {
    if (!holds(act.topics, topic)) continue;
    if (act.kind === "follow" && act.outcome === "followed") first ??= act;
    if (isRemoving(act)) first = undefined;
  }
  return first;
}

function followSince(
  acts: readonly Placed[],
  log: readonly Arrival[],
  topic: string
): Placed | undefined {
  const first = standingFollow(acts, topic);
  const isAfterRemoval =
    first !== undefined &&
    log.some(
      (arrival) => appliedRemoval(arrival) && names(arrival, topic) && arrival.index < first.calls
    );
  return isAfterRemoval ? first : undefined;
}

function mayHaveEnded({ schedule }: Observation, follow: Placed, topic: string): boolean {
  return schedule.some((entry, position) => {
    if (entry.kind !== "removal" && entry.kind !== "unfollow") return false;
    if (!holds(entry.topics, topic)) return false;
    return entry.kind === "removal"
      ? (entry.message?.storedAt ?? entry.at) > follow.at
      : entry.outcome === "pending" && position > follow.position;
  });
}

function savedSince({ durable }: Observation, topic: string): number | undefined {
  const saved = Object.entries(durable.consumer?.follows ?? {})
    .filter(([key]) => topicIdentity(key) === topic)
    .map(([, at]) => at);
  return saved.length === 0 ? undefined : Math.min(...saved);
}

function wasClockSetBack(acts: readonly Placed[]): boolean {
  return acts.some(({ at }, position) =>
    acts.slice(0, position).some((earlier) => earlier.at > at + CLOCK_ALLOWANCE_MS)
  );
}

function lastApplied(
  log: readonly Arrival[],
  op: "subscribe" | "unsubscribe",
  topic: string
): Arrival | undefined {
  return log
    .filter((arrival) => arrival.op === op && arrival.appliedAt !== undefined)
    .filter((arrival) => names(arrival, topic))
    .reduce<Arrival | undefined>(
      (last, arrival) => ((arrival.appliedAt ?? 0) > (last?.appliedAt ?? 0) ? arrival : last),
      undefined
    );
}

function tookAfter(
  log: readonly Arrival[],
  follow: Placed,
  topic: string,
  removal: Arrival
): boolean {
  return (
    removal.index >= follow.calls ||
    log.some(
      (arrival) =>
        arrival.op === "subscribe" &&
        arrival.index >= follow.calls &&
        names(arrival, topic) &&
        (arrival.appliedAt ?? Number.POSITIVE_INFINITY) < (removal.appliedAt ?? 0)
    )
  );
}

function isNamedLimit(
  observation: Observation,
  invariant: Invariant,
  act: Placed,
  topic: string
): boolean {
  return (observation.limits ?? []).some(
    (limit) => limit.invariants.includes(invariant) && limit.covers(observation, act, topic)
  );
}

function mayArriveLate({ op, end, status = 0 }: Arrival): boolean {
  return op === "subscribe" && (end !== "answered" || status === 408 || status >= 500);
}

export const LATE_CALL_STAYS: NamedLimit = {
  guide: "packages/envoy-client/ARCHITECTURE.md",
  sentence:
    "Each other topic that came back can be a follow of another process, so it stays, and the next start takes it out if no saved follow names it.",
  invariants: ["debt-applied"],
  covers: (observation, removal, topic) => {
    const { schedule, log } = observation;
    const { acts, lives, alive } = reading(observation);
    const off = lastApplied(log, "unsubscribe", topic);
    const back = lastApplied(log, "subscribe", topic);
    if (off === undefined || back === undefined || off.index < removal.calls) return false;
    const backAt = back.appliedAt ?? 0;
    const senderEnd = lives.get(back.process)?.until ?? Number.POSITIVE_INFINITY;
    const hadEnded = senderEnd < (lives.get(removal.process)?.from ?? 0);
    if (!hadEnded || (off.appliedAt ?? 0) > backAt) return false;
    const expectsIt = (process: string): boolean => {
      const own = acts.find(
        (act) => act.process === process && act.kind !== "follow" && holds(act.topics, topic)
      );
      return log.some(
        (arrival) =>
          arrival.process === process &&
          names(arrival, topic) &&
          (arrival.op === "unsubscribe"
            ? arrival.index < (own?.calls ?? Number.POSITIVE_INFINITY)
            : own !== undefined && mayArriveLate(arrival))
      );
    };
    const startedSince = ([process, { from }]: [string, Life]): boolean =>
      from > removal.position &&
      schedule.slice(from, from + 1).every((entry) => !isPending(entry)) &&
      log
        .filter((arrival) => arrival.process === process && arrival.appliedAt !== undefined)
        .every(({ appliedAt = 0 }) => appliedAt > backAt);
    return ![...lives].some((life) => startedSince(life) || (alive(life[0]) && expectsIt(life[0])));
  },
};

function endedAsRead(
  schedule: readonly ScheduleEntry[],
  position: number,
  hasReadSince: (act: Act | Removal, since: number) => boolean
): readonly string[] {
  const known = schedule
    .slice(0, position + 1)
    .filter(
      (entry, at): entry is Act | Removal =>
        isAct(entry) &&
        (entry.process === schedule.at(position)?.process || hasReadSince(entry, at))
    );
  return endedTopics(known, livesOf(schedule)).at(-1) ?? [];
}

export const OTHER_END_UNSEEN: NamedLimit = {
  guide: "packages/envoy-client/ARCHITECTURE.md",
  sentence:
    "Where another process left a topic by its own name, and this one has not come back to the session since, an unfollow of the wide form here leaves that topic followed.",
  invariants: ["debt-applied"],
  covers: ({ schedule, log }, removal, topic) => {
    const cameBack = (_: Act | Removal, since: number): boolean =>
      schedule
        .slice(since, removal.position)
        .some(
          ({ kind, process }) =>
            process === removal.process && (kind === "start" || kind === "visit")
        );
    const sent = log.some(
      (arrival) =>
        arrival.process === removal.process &&
        arrival.op === "unsubscribe" &&
        arrival.index >= removal.calls &&
        names(arrival, topic)
    );
    return !sent && !holds(endedAsRead(schedule, removal.position, cameBack), topic);
  },
};

export const OTHER_ASK_UNREAD: NamedLimit = {
  guide: "packages/claude-envoy/ARCHITECTURE.md",
  sentence:
    "Where the other process was asked by name for a topic that this one holds only through its wide form, and this one has not read that yet, an unsubscribe of the wide form here ends the topic in both.",
  invariants: ["followed-survives", "restart-follows-user"],
  covers: ({ schedule, log }, follow, topic) => {
    const last = lastApplied(log, "unsubscribe", topic)?.appliedAt;
    if (follow.kind !== "follow" || last === undefined) return false;
    const since = Math.max(
      0,
      ...log
        .filter((arrival) => arrival.op === "subscribe" && names(arrival, topic))
        .map(({ appliedAt = 0 }) => appliedAt)
        .filter((at) => at < last)
    );
    const offs = log.filter(
      (arrival) =>
        appliedRemoval(arrival) && names(arrival, topic) && (arrival.appliedAt ?? 0) > since
    );
    return schedule.some((entry, position) => {
      if (entry.kind !== "unfollow" || position < follow.position) return false;
      if (!offs.some((off) => off.process === entry.process && off.index >= entry.calls))
        return false;
      const hasReadSince = (act: Act | Removal, since: number): boolean =>
        schedule
          .slice(since, position)
          .some(
            ({ kind, process }) =>
              process === entry.process &&
              (kind === "start" || kind === "visit" || kind === "follow")
          ) ||
        log.some(
          ({ process, op, index }) =>
            process === entry.process &&
            op === "subscribe" &&
            index >= act.calls &&
            index < entry.calls
        );
      return holds(endedAsRead(schedule, position, hasReadSince), topic);
    });
  },
};

function actsSettle({ schedule, drained }: Observation, report: Report): void {
  if (!drained) return;
  for (const entry of unsettled(schedule)) {
    const topics = isAct(entry) ? new Set(entry.topics.map(topicIdentity)) : [undefined];
    for (const topic of topics) {
      report({
        invariant: "acts-settle",
        topic,
        read: `${entry.process}'s ${entry.kind} has not ended although the schedule drained`,
      });
    }
  }
}

function stepsSucceed({ schedule }: Observation, report: Report): void {
  for (const entry of schedule) {
    if (!("outcome" in entry) || typeof entry.outcome === "string") continue;
    report({
      invariant: "steps-succeed",
      topic: undefined,
      read: `${entry.process}'s ${entry.kind} threw ${entry.outcome.threw}`,
    });
  }
}

function followCounts({ schedule }: Observation, report: Report): void {
  schedule.forEach((entry, position) => {
    if (entry.kind !== "follow" || entry.outcome !== "left-out") return;
    const own = schedule.flatMap((act, at) =>
      isAct(act) && act.session === entry.session ? [{ act, isLater: at > position }] : []
    );
    for (const topic of new Set(entry.topics.map(topicIdentity))) {
      const isEnded = own.some(
        ({ act, isLater }) =>
          (isLater && act.kind !== "follow" && holds(act.topics, topic)) ||
          canOutlast(act, entry, topic)
      );
      if (isEnded) continue;
      report({
        invariant: "follow-counts",
        topic,
        read: `${entry.process}'s follow was left out, though no removal can have been asked for after it`,
      });
    }
  });
}

function mailStartsAfterFollow(observation: Observation, report: Report): void {
  const { log, mail } = observation;
  const { acts, topics, undoneByOther } = reading(observation);
  for (const card of mail.cards) {
    const frame = mail.frames.find((each) => each.eventID === card.eventID);
    if (frame === undefined) continue;
    const topic = topicIdentity(frame.topic);
    const since = followSince(
      acts.filter((act) => act.position < card.after),
      log,
      topic
    );
    if (since !== undefined && frame.storedAt < since.at - CLOCK_ALLOWANCE_MS) {
      report({
        invariant: "mail-starts-after-follow",
        topic,
        read: `card ${card.eventID}, stored at ${frame.storedAt}, was shown after the follow at ${since.at} that came after an accepted removal`,
      });
    }
  }
  if (!observation.quiet) return;
  for (const topic of topics) {
    const since = followSince(acts, log, topic);
    const start = savedSince(observation, topic);
    if (since === undefined || start === undefined || undoneByOther(since.process, topic)) continue;
    if (start < since.at - CLOCK_ALLOWANCE_MS) {
      report({
        invariant: "mail-starts-after-follow",
        topic,
        read: `the saved follow time ${start} precedes the follow at ${since.at} that came after an accepted removal`,
      });
    }
  }
}

function followKeepsItsTime(observation: Observation, report: Report): void {
  if (!observation.quiet) return;
  const { acts, topics, askedOffSince } = reading(observation);
  if (wasClockSetBack(acts)) return;
  for (const topic of topics) {
    const first = standingFollow(acts, topic);
    const start = savedSince(observation, topic);
    if (first === undefined || start === undefined || askedOffSince(first, topic)) continue;
    if (mayHaveEnded(observation, first, topic)) continue;
    if (start > first.at + CLOCK_ALLOWANCE_MS) {
      report({
        invariant: "follow-keeps-its-time",
        topic,
        read: `the saved follow time ${start} is later than ${first.process}'s follow at ${first.at}, which still stands`,
      });
    }
  }
}

function settlesWhatWasSent(observation: Observation, report: Report): void {
  const { log, durable, mail, quiet } = observation;
  const { state } = durable;
  if (!quiet || state === undefined) return;
  const { acts, lives, alive, undoneByOther } = reading(observation);
  const taken = [...(durable.removals ?? []), ...(mail.answered ?? [])];
  const waitsForTheNextStart = (act: Placed): boolean =>
    act.kind === "removal" &&
    act.message !== undefined &&
    !taken.includes(act.message.eventId) &&
    !alive(act.process) &&
    ![...lives].some(([process, { from }]) => from > act.position && alive(process));
  const answers = log.filter(
    (arrival) =>
      arrival.op === "unsubscribe" && arrival.end === "answered" && arrival.status === 200
  );
  const isAlreadyOff = (act: Placed, topic: string): boolean => {
    const prior = acts
      .filter((each) => each.position < act.position && holds(each.topics, topic))
      .at(-1);
    if (prior === undefined || !isRemoving(prior)) return false;
    const before = log.filter(({ index }) => index < act.calls);
    const removal = lastApplied(before, "unsubscribe", topic);
    if (removal === undefined || removal.held !== undefined || !answers.includes(removal))
      return false;
    return (removal.appliedAt ?? 0) > (lastApplied(before, "subscribe", topic)?.appliedAt ?? 0);
  };
  for (const owed of acts) {
    if (!owed.owed || waitsForTheNextStart(owed)) continue;
    for (const topic of new Set(owed.topics.map(topicIdentity))) {
      const settled =
        answers.some((arrival) => names(arrival, topic) && arrival.index >= owed.calls) ||
        acts.some((act) => act.position > owed.position && holds(act.topics, topic));
      if (settled || isAlreadyOff(owed, topic)) continue;
      if (holds(state.unfollowed, topic) || undoneByOther(owed.process, topic)) continue;
      const wasSaved = (durable.saves ?? [state])
        .slice(owed.saves ?? 0)
        .some(({ unfollowed }) => holds(unfollowed, topic));
      report({
        invariant: "settles-what-was-sent",
        topic,
        read: `no call answered ${owed.process}'s owed removal, and ${
          wasSaved
            ? "its debt was saved but is no longer on the saved list"
            : "no list saved after it ever held its debt"
        }`,
      });
    }
  }
  for (const arrival of answers) {
    if (!alive(arrival.process)) continue;
    for (const topic of new Set(arrival.topics.map(topicIdentity))) {
      const owedAgain = acts.some(
        (act) =>
          act.kind !== "follow" &&
          act.calls > arrival.index &&
          (holds(act.topics, topic) ||
            (act.kind === "removal" && holds(act.message?.topics, topic)))
      );
      if (!holds(state.unfollowed, topic) || owedAgain) continue;
      if (undoneByOther(arrival.process, topic)) continue;
      report({
        invariant: "settles-what-was-sent",
        topic,
        read: `${arrival.process}'s unsubscribe was answered, yet the saved debt still owes it`,
      });
    }
  }
}

function restartFollowsUser(observation: Observation, report: Report): void {
  if (!observation.quiet) return;
  const { schedule, hosts } = observation;
  const { acts, lives, alive, settledAs, topics, undoneByOther, askedOffSince } =
    reading(observation);
  schedule.forEach((entry, position) => {
    if (entry.kind !== "start" || lives.get(entry.process)?.from !== position) return;
    const earlier = [...lives.values()].filter((life) => life.from < position);
    if (earlier.length === 0 || earlier.some((life) => life.until > position)) return;
    const host = hosts.find((each) => each.process === entry.process);
    if (host === undefined || !alive(entry.process)) return;
    const known = acts.filter((act) => act.position < position || act.process === entry.process);
    for (const topic of topics) {
      const intent = intentOf(known, topic, settledAs);
      if (intent === undefined || intent.intent === "pending") continue;
      const follows = holds(host.followed, topic);
      if (follows === (intent.intent === "followed")) continue;
      const { by } = intent;
      if (
        (undoneByOther(by.process, topic) || undoneByOther(entry.process, topic)) &&
        (follows || askedOffSince(by, topic))
      ) {
        continue;
      }
      if (isNamedLimit(observation, "restart-follows-user", by, topic)) continue;
      report({
        invariant: "restart-follows-user",
        topic,
        read: `after ${entry.process}'s restart the host ${follows ? "follows" : "does not follow"} it, though the last act on it was ${by.process}'s ${by.kind}`,
      });
    }
  });
}

function followedSurvives(observation: Observation, report: Report): void {
  const { log, row, drained } = observation;
  const { acts, topics, concurrent, running, settledAs, undoneByOther, askedOffSince } =
    reading(observation);
  if (!drained || !running) return;
  for (const topic of topics) {
    const intent = intentOf(acts, topic, settledAs);
    if (intent?.intent !== "followed" || holds(row?.topics, topic)) continue;
    const follow = intent.by;
    const removal = lastApplied(log, "unsubscribe", topic);
    const tookIt = removal !== undefined && tookAfter(log, follow, topic, removal);
    if (
      tookIt &&
      (concurrent(removal.process, follow.process) || undoneByOther(removal.process, topic)) &&
      askedOffSince(follow, topic)
    ) {
      continue;
    }
    if (isNamedLimit(observation, "followed-survives", follow, topic)) continue;
    report({
      invariant: "followed-survives",
      topic,
      read: tookIt
        ? `${removal.process}'s unsubscribe removed it after ${follow.process}'s follow`
        : `${follow.process}'s follow never reached the listener row`,
    });
  }
}

function debtApplied(observation: Observation, report: Report): void {
  const { log, row, drained } = observation;
  const { acts, concurrent, running, restartedAfter, settledAs } = reading(observation);
  if (!drained || !running) return;
  for (const removal of acts) {
    if (removal.kind === "follow") continue;
    const isDueAtRestart = removal.owed || isPending(removal);
    if (isDueAtRestart && !restartedAfter(removal)) continue;
    for (const topic of new Set(removal.topics.map(topicIdentity))) {
      if (settledAs(removal, topic) !== "removed") continue;
      const followedAgain = acts.some(
        (act) =>
          act.kind === "follow" &&
          act.position > removal.position &&
          holds(act.topics, topic) &&
          settledAs(act, topic) !== undefined
      );
      if (followedAgain || !holds(row?.topics, topic)) continue;
      const applied = log.some(
        (arrival) =>
          appliedRemoval(arrival) && names(arrival, topic) && arrival.index >= removal.calls
      );
      const readded = lastApplied(log, "subscribe", topic);
      if (applied && readded !== undefined && concurrent(readded.process, removal.process)) {
        continue;
      }
      if (isNamedLimit(observation, "debt-applied", removal, topic)) continue;
      report({
        invariant: "debt-applied",
        topic,
        read: applied
          ? `${removal.process}'s removal was applied, then ${readded?.process ?? "no call"} put it back`
          : `${removal.process}'s removal was never applied, and the listener row still holds it`,
      });
    }
  }
}

function ofItsSession(observation: Observation): Observation {
  const { session: judged } = observation;
  return {
    ...observation,
    schedule: observation.schedule.map((entry) =>
      isAct(entry) && (entry.session ?? judged) !== judged
        ? { ...entry, topics: [], message: undefined }
        : entry
    ),
    log: observation.log.filter(({ session }) => session === judged),
  };
}

export function judge(observation: Observation): readonly Finding[] {
  const found: Finding[] = [];
  const own = ofItsSession(observation);
  for (const check of [actsSettle, stepsSucceed, followCounts]) {
    check(observation, (finding) => found.push(finding));
  }
  for (const check of [
    mailStartsAfterFollow,
    followKeepsItsTime,
    settlesWhatWasSent,
    restartFollowsUser,
    followedSurvives,
    debtApplied,
  ]) {
    check(own, (finding) => found.push(finding));
  }
  return found;
}

async function playRun(
  run: ExploreRun,
  length: number,
  judgedFrom: number,
  next: (depth: number, choices: readonly string[]) => string
): Promise<readonly Kept[]> {
  const sequence: string[] = [];
  const seen = new Map<string, Kept>();
  const keep = (finding: Finding, drained: boolean): void => {
    const key = `${finding.invariant}\u0000${finding.topic ?? finding.read}`;
    if (!seen.has(key)) seen.set(key, { ...finding, sequence: [...sequence], drained });
  };
  const judged = async (drained: boolean) => {
    for (const finding of judge(await run.observe(drained))) keep(finding, drained);
  };
  try {
    for (let depth = 0; depth < length; depth += 1) {
      const choices = run.options();
      if (choices.length === 0) break;
      const id = next(depth, choices);
      sequence.push(id);
      await run.play(id);
      if (depth >= judgedFrom) await judged(false);
    }
    const drainEnded = await run.drain();
    await judged(true);
    if (!drainEnded) {
      keep(
        {
          invariant: "drain-ends",
          topic: undefined,
          read: "the drain ran out of steps before its virtual time had passed",
        },
        true
      );
    }
  } finally {
    await run.close();
  }
  return [...seen.values()];
}

export function playSteps(run: ExploreRun, steps: readonly string[]): Promise<readonly Kept[]> {
  return playRun(run, steps.length, 0, (depth, choices) => {
    const step = steps[depth] ?? "";
    const id = choices.find((choice) => choice.startsWith(step));
    if (id === undefined) throw new Error(`no option begins with ${step}: ${choices.join(", ")}`);
    return id;
  });
}

function keepShortest(shortest: Kept[], kept: Kept): void {
  let at = shortest.length;
  while (at > 0 && (shortest[at - 1]?.sequence.length ?? 0) > kept.sequence.length) at -= 1;
  shortest.splice(at, 0, kept);
  if (shortest.length > KEPT) shortest.pop();
}

export async function explore(options: ExploreOptions): Promise<Exploration> {
  const found: Partial<Record<Invariant, Kept[]>> = {};
  let played = 0;
  let stopped = false;

  const play = async (
    length: number,
    judgedFrom: number,
    next: (depth: number, choices: readonly string[]) => string
  ): Promise<void> => {
    const seen = await playRun(await options.open(), length, judgedFrom, next);
    played += 1;
    for (const kept of seen) {
      const shortest = found[kept.invariant] ?? [];
      found[kept.invariant] = shortest;
      keepShortest(shortest, kept);
      if (options.stopAt?.(kept) === true) stopped = true;
    }
  };

  const path: { readonly choices: readonly string[]; index: number }[] = [];
  let firstNew = 0;
  while (options.depth > 0 && !stopped) {
    await play(options.depth, firstNew, (depth, choices) => {
      if (depth === path.length) path.push({ index: 0, choices });
      const step = path[depth];
      return step?.choices[step.index] ?? choices[0] ?? "";
    });
    let last = path.at(-1);
    while (last !== undefined && last.index + 1 >= last.choices.length) {
      path.pop();
      last = path.at(-1);
    }
    if (last === undefined) break;
    last.index += 1;
    firstNew = path.length - 1;
  }
  const random = seededDraw(options.seed, "explore");
  for (let drawn = 0; drawn < options.samples && !stopped; drawn += 1) {
    await play(
      options.length,
      0,
      (_depth, choices) => choices[Math.floor(random() * choices.length)] ?? ""
    );
  }
  return { played, found };
}
