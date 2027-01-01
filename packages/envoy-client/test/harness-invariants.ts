import { legacyTwin, normalizeSubscriptionTopic } from "@legion/contracts";
import type { ConsumerDeliverySnapshot } from "../src/consumer-delivery";
import type { LedgerState } from "../src/delivery-ledger";
import type { HostRecord } from "../src/host/records";
import { followsAfter } from "../src/host/saved-follows";
import { seededDraw } from "./harness-scheduler";
import type { Arrival, ListenerOp, ListenerRow } from "./listener-model";

export type Invariant =
  | "followed-survives"
  | "debt-applied"
  | "mail-starts-after-follow"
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
  readonly consumer?: Pick<ConsumerDeliverySnapshot, "follows"> | undefined;
}

export interface MailView {
  readonly frames: readonly {
    readonly eventID: string;
    readonly topic: string;
    readonly storedAt: number;
  }[];
  readonly cards: readonly { readonly eventID: string; readonly after: number }[];
}

export interface Observation {
  readonly session: string;
  readonly schedule: readonly ScheduleEntry[];
  readonly log: readonly Arrival[];
  readonly row: ListenerRow | undefined;
  readonly hosts: readonly HostView[];
  readonly durable: DurableView;
  readonly mail: MailView;
  readonly quiet: boolean;
  readonly drained: boolean;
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

export interface TakingCall {
  readonly op: ListenerOp;
  readonly hasTopic: boolean | undefined;
}

export interface Taking {
  readonly process: string;
  readonly follower: string;
  readonly ranAtFollow: boolean;
  readonly runsAtEnd: boolean;
  readonly standing: Settled;
  readonly followerNamesIt: boolean | undefined;
  readonly calls: readonly TakingCall[];
}

export interface Kept extends Finding {
  readonly sequence: readonly string[];
  readonly drained: boolean;
  readonly takings: readonly Taking[];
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
  readonly isKnown?: (kept: Kept) => boolean;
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

const TAKING_CALLS = 3;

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

function followSince(
  acts: readonly Placed[],
  log: readonly Arrival[],
  topic: string
): Placed | undefined {
  let followed = false;
  let since: Placed | undefined;
  for (const act of acts) {
    if (!holds(act.topics, topic)) continue;
    if (act.kind === "follow" && act.outcome === "followed" && !followed) {
      followed = true;
      const afterRemoval = log.some(
        (arrival) => appliedRemoval(arrival) && names(arrival, topic) && arrival.index < act.calls
      );
      since = afterRemoval ? act : undefined;
    }
    if (isRemoving(act)) followed = false;
  }
  return followed ? since : undefined;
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
  const { log, mail, durable } = observation;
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
    const saved = Object.entries(durable.consumer?.follows ?? {})
      .filter(([key]) => topicIdentity(key) === topic)
      .map(([, at]) => at);
    if (since === undefined || saved.length === 0 || undoneByOther(since.process, topic)) continue;
    const start = Math.min(...saved);
    if (start < since.at - CLOCK_ALLOWANCE_MS) {
      report({
        invariant: "mail-starts-after-follow",
        topic,
        read: `the saved follow time ${start} precedes the follow at ${since.at} that came after an accepted removal`,
      });
    }
  }
}

function settlesWhatWasSent(observation: Observation, report: Report): void {
  const { log, durable, quiet } = observation;
  const { state } = durable;
  if (!quiet || state === undefined) return;
  const { acts, alive, undoneByOther } = reading(observation);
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
    if (!owed.owed) continue;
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

function takenOff(log: readonly Arrival[], topic: string): readonly Arrival[] {
  let isOn = false;
  return log
    .filter((arrival) => arrival.appliedAt !== undefined && names(arrival, topic))
    .sort((one, other) => (one.appliedAt ?? 0) - (other.appliedAt ?? 0))
    .filter(({ op }) => {
      const wasOn = isOn;
      isOn = op === "subscribe";
      return wasOn && !isOn;
    });
}

function standingOf(
  observation: Observation,
  process: string,
  topic: string,
  until: number
): Settled {
  const { schedule } = observation;
  const from = schedule.findIndex((entry) => entry.kind === "start" && entry.process === process);
  const seen: ScheduleEntry[] = [];
  schedule.forEach((entry, position) => {
    if (position >= from && entry.process !== process) return;
    if (entry.kind !== "removal" || entry.process !== process || entry.message === undefined) {
      seen.push(entry);
      return;
    }
    const { topics, storedAt } = entry.message;
    seen.push({ ...entry, topics: removable(seen, topics, storedAt, entry.session) });
  });
  const { acts, settledAs } = reading({ ...observation, schedule: seen });
  let standing: Settled;
  seen.forEach((entry, position) => {
    if (entry.process !== process) return;
    if (entry.kind === "start" || entry.kind === "visit") {
      const isListRead =
        entry.outcome === "done" && (position === 0 || entry.saved?.rowTaken === true);
      if (!isListRead) standing = "pending";
      else if (holds(entry.saved?.topics, topic)) standing = "followed";
      return;
    }
    const act = acts.find((each) => each.position === position);
    if (act === undefined || act.calls > until || !holds(act.topics, topic)) return;
    standing = settledAs(act, topic) ?? standing;
  });
  return standing;
}

function hasTopic({ op, topics, body, end }: Arrival, topic: string): boolean {
  if (op !== "read") return holds(topics, topic);
  if (end !== "answered" || typeof body !== "object" || body === null) return false;
  return (
    "topics" in body &&
    Array.isArray(body.topics) &&
    body.topics.some((each) => typeof each === "string" && topicIdentity(each) === topic)
  );
}

function takingsOf(observation: Observation, { invariant, topic }: Finding): readonly Taking[] {
  if (invariant !== "followed-survives" || topic === undefined) return [];
  const own = ofItsSession(observation);
  const { acts, lives, alive, settledAs } = reading(own);
  const follow = intentOf(acts, topic, settledAs)?.by;
  if (follow === undefined) return [];
  const registered = observation.log
    .filter(({ process, op }) => process === follow.process && op === "subscribe")
    .at(-1);
  const followerNamesIt = alive(follow.process)
    ? registered?.session === own.session && names(registered, topic)
    : undefined;
  return takenOff(own.log, topic)
    .filter((removal) => tookAfter(own.log, follow, topic, removal))
    .map(({ process, index }) => {
      const { from, until } = lives.get(process) ?? { from: Number.NaN, until: Number.NaN };
      return {
        process,
        follower: follow.process,
        ranAtFollow: from < follow.position && follow.position < until,
        runsAtEnd: until === Number.POSITIVE_INFINITY,
        standing: standingOf(own, process, topic, index),
        followerNamesIt,
        calls: observation.log
          .filter((arrival) => arrival.process === process && arrival.index <= index)
          .slice(-TAKING_CALLS)
          .map((arrival) => ({
            op: arrival.op,
            hasTopic: arrival.session === own.session ? hasTopic(arrival, topic) : undefined,
          })),
      };
    });
}

export function judge(observation: Observation): readonly Finding[] {
  const found: Finding[] = [];
  const own = ofItsSession(observation);
  for (const check of [actsSettle, stepsSucceed, followCounts]) {
    check(observation, (finding) => found.push(finding));
  }
  for (const check of [
    mailStartsAfterFollow,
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
  const keep = (finding: Finding, drained: boolean, takings: readonly Taking[] = []): void => {
    const key = `${finding.invariant}\u0000${finding.topic ?? finding.read}`;
    if (!seen.has(key)) seen.set(key, { ...finding, sequence: [...sequence], drained, takings });
  };
  const judged = async (drained: boolean) => {
    const observation = await run.observe(drained);
    for (const finding of judge(observation)) {
      keep(finding, drained, takingsOf(observation, finding));
    }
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
      if (options.isKnown?.(kept) === true) continue;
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
