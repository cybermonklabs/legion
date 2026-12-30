import { closeSync, openSync, writeSync } from "node:fs";
import { legacyTwin, normalizeSubscriptionTopic } from "@legion/contracts";
import type { ConsumerDeliverySnapshot } from "../src/consumer-delivery";
import type { LedgerState } from "../src/delivery-ledger";
import { FOLLOW_CLOCK_ALLOWANCE_MS } from "../src/host/follows";
import type { Arrival, ListenerRow } from "./listener-model";

export type Invariant =
  | "followed-survives"
  | "refused-stays-refused"
  | "debt-applied"
  | "mail-starts-after-follow"
  | "settles-what-was-sent"
  | "restart-follows-user"
  | "refusal-has-cause";

export type ActOutcome = "followed" | "removed" | "refused" | "owed" | "failed" | "pending";

export type RemovalCause = "dispatch" | "subagent-stop" | "retirement";

export type ScheduleEntry =
  | {
      readonly kind: "start";
      readonly process: string;
      readonly visit: string;
      readonly row: string;
      readonly calls: number;
    }
  | { readonly kind: "crash" | "stop"; readonly process: string; readonly calls: number }
  | {
      readonly kind: "follow" | "unfollow";
      readonly process: string;
      readonly visit: string;
      readonly row: string;
      readonly topics: readonly string[];
      readonly at: number;
      readonly calls: number;
      readonly outcome: ActOutcome;
    }
  | {
      readonly kind: "removal";
      readonly cause: RemovalCause;
      readonly process: string;
      readonly visit: string;
      readonly row: string;
      readonly topics: readonly string[];
      readonly at: number;
      readonly calls: number;
    };

export interface HostView {
  readonly process: string;
  readonly visit: string;
  readonly followed: readonly string[];
}

export interface DurableView {
  readonly state?: LedgerState | undefined;
  readonly consumer?: Pick<ConsumerDeliverySnapshot, "follows"> | undefined;
  readonly refusedRecords?: { readonly topics: readonly string[] } | undefined;
}

export interface MailView {
  readonly frames: readonly {
    readonly eventID: string;
    readonly row: string;
    readonly topic: string;
    readonly storedAt: number;
  }[];
  readonly cards: readonly { readonly eventID: string; readonly after: number }[];
}

export interface Observation {
  readonly schedule: readonly ScheduleEntry[];
  readonly log: readonly Arrival[];
  readonly rows: Readonly<Record<string, ListenerRow | undefined>>;
  readonly hosts: readonly HostView[];
  readonly durable: Readonly<Record<string, DurableView>>;
  readonly mail: MailView;
  readonly quiet: boolean;
  readonly drained: boolean;
}

export interface Finding {
  readonly invariant: Invariant;
  readonly row: string;
  readonly topic: string | undefined;
  readonly read: string;
}

export interface Judgement {
  readonly violations: readonly Finding[];
  readonly undone: readonly Finding[];
}

export interface ExploreRun {
  readonly options: () => readonly string[];
  readonly play: (id: string) => Promise<void>;
  readonly observe: (drained: boolean) => Promise<Observation>;
  readonly drain: () => Promise<void>;
  readonly close: () => Promise<void>;
}

export interface Kept extends Finding {
  readonly sequence: readonly string[];
  readonly drained: boolean;
}

export interface Exploration {
  readonly played: number;
  readonly found: Partial<
    Record<Invariant, { readonly sequences: number; readonly shortest: readonly Kept[] }>
  >;
  readonly undone: number;
}

export interface ExploreOptions {
  readonly depth: number;
  readonly samples: number;
  readonly length: number;
  readonly seed: number;
  readonly trace?: string;
  readonly stopAt?: (finding: Finding) => boolean;
  readonly open: () => Promise<ExploreRun>;
}

type Act = Extract<ScheduleEntry, { readonly kind: "follow" | "unfollow" }>;

type Removal = Extract<ScheduleEntry, { readonly kind: "removal" }>;

type Placed = (Act | Removal) & { readonly position: number; readonly rank: number };

type Intent = { readonly intent: "followed" | "removed" | "pending"; readonly by: Placed };

type Life = { readonly from: number; readonly row: string; until: number };

type Report = (crossProcess: boolean, finding: Finding) => void;

const KEPT = 5;

export function topicIdentity(topic: string): string {
  const normalized = normalizeSubscriptionTopic(topic);
  return legacyTwin(normalized) ?? normalized;
}

function holds(topics: readonly string[] | undefined, topic: string): boolean {
  return topics?.some((each) => topicIdentity(each) === topic) ?? false;
}

function names(arrival: Arrival, row: string, topic: string): boolean {
  return (
    arrival.session === row &&
    (holds(arrival.topics, topic) || (arrival.op === "unsubscribe" && arrival.topics.length === 0))
  );
}

function appliedRemoval(arrival: Arrival): boolean {
  return arrival.op === "unsubscribe" && arrival.applied;
}

function storedOrderOf(body: unknown): number | undefined {
  if (typeof body !== "object" || body === null || !("stored_order" in body)) return undefined;
  return typeof body.stored_order === "number" ? body.stored_order : undefined;
}

function sendOrderOf(act: Act | Removal, log: readonly Arrival[]): number | undefined {
  const op = act.kind === "follow" ? "subscribe" : "unsubscribe";
  return log.find(
    (arrival) =>
      arrival.process === act.process &&
      arrival.op === op &&
      arrival.order > 0 &&
      arrival.index >= act.calls &&
      act.topics.some((topic) => names(arrival, act.row, topicIdentity(topic)))
  )?.order;
}

function placedActs(schedule: readonly ScheduleEntry[], log: readonly Arrival[]): Placed[] {
  let known = 0;
  const keyed = schedule.flatMap((entry, position) => {
    if (entry.kind !== "follow" && entry.kind !== "unfollow" && entry.kind !== "removal") {
      return [];
    }
    known = sendOrderOf(entry, log) ?? known;
    return [{ entry, position, key: known }];
  });
  return keyed
    .sort((one, other) => one.key - other.key || one.position - other.position)
    .map(({ entry, position }, rank) => ({ ...entry, position, rank }));
}

function livesOf(schedule: readonly ScheduleEntry[]): Map<string, Life> {
  const lives = new Map<string, Life>();
  schedule.forEach((entry, position) => {
    if (entry.kind === "start" && !lives.has(entry.process)) {
      lives.set(entry.process, {
        from: position,
        row: entry.row,
        until: Number.POSITIVE_INFINITY,
      });
    }
    if (entry.kind === "crash" || entry.kind === "stop") {
      const life = lives.get(entry.process);
      if (life !== undefined && life.until === Number.POSITIVE_INFINITY) life.until = position;
    }
  });
  return lives;
}

function lifetimes(schedule: readonly ScheduleEntry[]) {
  const lives = livesOf(schedule);
  const forever: Life = { from: 0, row: "", until: Number.POSITIVE_INFINITY };
  const concurrent = (one: string, other: string): boolean => {
    if (one === other) return false;
    const first = lives.get(one) ?? forever;
    const second = lives.get(other) ?? forever;
    return first.from < second.until && second.from < first.until;
  };
  return {
    concurrent,
    contested: (process: string): boolean =>
      [...lives.keys()].some((other) => concurrent(process, other)),
    alive: (process: string): boolean =>
      (lives.get(process)?.until ?? Number.POSITIVE_INFINITY) === Number.POSITIVE_INFINITY,
    running: (row: string): boolean =>
      [...lives.values()].some(
        (life) => life.row === row && life.until === Number.POSITIVE_INFINITY
      ),
  };
}

function topicsActedOn(acts: readonly Placed[]): Map<string, Set<string>> {
  const byRow = new Map<string, Set<string>>();
  for (const act of acts) {
    const topics = byRow.get(act.row) ?? new Set<string>();
    for (const topic of act.topics) topics.add(topicIdentity(topic));
    byRow.set(act.row, topics);
  }
  return byRow;
}

function intentOf(acts: readonly Placed[], topic: string): Intent | undefined {
  let intent: Intent | undefined;
  for (const act of acts) {
    if (!holds(act.topics, topic)) continue;
    if (act.kind === "removal") intent = { intent: "removed", by: act };
    else if (act.outcome === "pending") intent = { intent: "pending", by: act };
    else if (act.kind === "follow" && act.outcome === "followed") {
      intent = { intent: "followed", by: act };
    } else if (act.kind === "unfollow" && (act.outcome === "removed" || act.outcome === "owed")) {
      intent = { intent: "removed", by: act };
    }
  }
  return intent;
}

function visitsOf(acts: readonly Placed[], row: string): string[] {
  return [...new Set(acts.filter((act) => act.row === row).map((act) => act.visit))];
}

function rowIntent(acts: readonly Placed[], row: string, topic: string): Intent | undefined {
  const intents = visitsOf(acts, row).map((visit) =>
    intentOf(
      acts.filter((act) => act.visit === visit),
      topic
    )
  );
  if (intents.some((each) => each?.intent === "pending")) {
    return intents.find((each) => each?.intent === "pending");
  }
  const followed = intents.filter((each) => each?.intent === "followed");
  if (followed.length === 0) return intents.find((each) => each !== undefined);
  return followed.reduce((latest, each) =>
    (each?.by.rank ?? -1) > (latest?.by.rank ?? -1) ? each : latest
  );
}

function rowHolds(observation: Observation, row: string, topic: string): boolean {
  return holds(observation.rows[row]?.topics, topic);
}

function followSince(
  acts: readonly Placed[],
  log: readonly Arrival[],
  row: string,
  topic: string
): { readonly since: number; readonly by: Placed } | undefined {
  let followed = false;
  let since: { readonly since: number; readonly by: Placed } | undefined;
  for (const act of acts) {
    if (act.row !== row || !holds(act.topics, topic)) continue;
    if (act.kind === "follow" && act.outcome === "followed" && !followed) {
      followed = true;
      const afterRemoval = log.some(
        (arrival) =>
          appliedRemoval(arrival) && names(arrival, row, topic) && arrival.index < act.calls
      );
      since = afterRemoval ? { since: act.at, by: act } : undefined;
    }
    if (
      act.kind === "removal" ||
      (act.kind === "unfollow" && (act.outcome === "removed" || act.outcome === "owed"))
    ) {
      followed = false;
    }
  }
  return followed ? since : undefined;
}

function refusalHasCause(observation: Observation, report: Report): void {
  const { log, schedule } = observation;
  for (const arrival of log) {
    if (arrival.status !== 409 || (arrival.op !== "subscribe" && arrival.op !== "unsubscribe")) {
      continue;
    }
    const stored = storedOrderOf(arrival.body);
    const cause = log.find(
      (each) =>
        each.applied &&
        each.session === arrival.session &&
        each.order === stored &&
        (each.op === "subscribe" || each.op === "unsubscribe")
    );
    if (cause === undefined) continue;
    const finding = (read: string): Finding => ({
      invariant: "refusal-has-cause",
      row: arrival.session ?? "",
      topic: arrival.topics[0] === undefined ? undefined : topicIdentity(arrival.topics[0]),
      read,
    });
    if (cause.process !== arrival.process) {
      report(
        true,
        finding(
          `${arrival.process}'s ${arrival.op} at order ${arrival.order} was refused by ${cause.process}'s ${cause.op} at order ${cause.order}`
        )
      );
      continue;
    }
    const handBack = schedule.some(
      (entry) =>
        entry.kind === "stop" && entry.process === arrival.process && entry.calls <= cause.index
    );
    if (handBack) continue;
    report(
      false,
      finding(
        cause.index > arrival.index
          ? `${arrival.process}'s ${arrival.op} at order ${arrival.order} was refused by its own later ${cause.op} at order ${cause.order}, which overtook it: the process's calls of one session overlapped`
          : `${arrival.process}'s ${arrival.op} at order ${arrival.order} was refused by its own earlier ${cause.op} at order ${cause.order}: the order was not drawn from the process's scope`
      )
    );
  }
}

function refusedStaysRefused(observation: Observation, report: Report): void {
  const { log, schedule, durable } = observation;
  const acts = placedActs(schedule, log);
  const { concurrent, contested } = lifetimes(schedule);
  for (const refused of acts) {
    if (refused.kind !== "unfollow" || refused.outcome !== "refused") continue;
    for (const topic of new Set(refused.topics.map(topicIdentity))) {
      const later = acts.filter(
        (act) => act.rank > refused.rank && act.row === refused.row && holds(act.topics, topic)
      );
      const explainedFrom = Math.min(
        ...later
          .filter(
            (act) =>
              act.kind === "removal" || (act.kind === "unfollow" && act.outcome !== "refused")
          )
          .map((act) => act.calls)
      );
      const took = log.find(
        (arrival) =>
          appliedRemoval(arrival) &&
          names(arrival, refused.row, topic) &&
          arrival.index >= refused.calls &&
          arrival.index < explainedFrom
      );
      if (took !== undefined) {
        report(took.process !== refused.process && concurrent(took.process, refused.process), {
          invariant: "refused-stays-refused",
          row: refused.row,
          topic,
          read: `${refused.process}'s removal was refused, and ${took.process}'s unsubscribe at order ${took.order} applied it later with no new cause`,
        });
        continue;
      }
      if (!observation.quiet || later.length > 0) continue;
      const saved = durable[refused.row];
      const state = saved?.state;
      if (
        holds(state?.unfollowed, topic) &&
        !holds(state?.topics, topic) &&
        !holds(state?.refusedRemovals, topic) &&
        !holds(saved?.refusedRecords?.topics, topic)
      ) {
        report(contested(refused.process), {
          invariant: "refused-stays-refused",
          row: refused.row,
          topic,
          read: `${refused.process}'s removal was refused, yet the saved state still owes it, so a restart would send it`,
        });
      }
    }
  }
}

function mailStartsAfterFollow(observation: Observation, report: Report): void {
  const { log, schedule, mail, durable } = observation;
  const acts = placedActs(schedule, log);
  const { contested } = lifetimes(schedule);
  for (const card of mail.cards) {
    const frame = mail.frames.find((each) => each.eventID === card.eventID);
    if (frame === undefined) continue;
    const topic = topicIdentity(frame.topic);
    const since = followSince(
      acts.filter((act) => act.position < card.after),
      log,
      frame.row,
      topic
    );
    if (since !== undefined && frame.storedAt < since.since - FOLLOW_CLOCK_ALLOWANCE_MS) {
      report(false, {
        invariant: "mail-starts-after-follow",
        row: frame.row,
        topic,
        read: `card ${card.eventID}, stored at ${frame.storedAt}, was shown after the follow at ${since.since} that came after an accepted removal`,
      });
    }
  }
  if (!observation.quiet) return;
  for (const [row, topics] of topicsActedOn(acts)) {
    const follows = durable[row]?.consumer?.follows ?? {};
    for (const topic of topics) {
      const since = followSince(acts, log, row, topic);
      const saved = Object.entries(follows)
        .filter(([key]) => topicIdentity(key) === topic)
        .map(([, at]) => at);
      if (since === undefined || saved.length === 0) continue;
      const start = Math.min(...saved);
      if (start < since.since - FOLLOW_CLOCK_ALLOWANCE_MS) {
        report(contested(since.by.process), {
          invariant: "mail-starts-after-follow",
          row,
          topic,
          read: `the saved follow time ${start} precedes the follow at ${since.since} that came after an accepted removal`,
        });
      }
    }
  }
}

function settlesWhatWasSent(observation: Observation, report: Report): void {
  if (!observation.quiet) return;
  const { log, schedule, durable } = observation;
  const acts = placedActs(schedule, log);
  const { contested, alive } = lifetimes(schedule);
  for (const owed of acts) {
    if (owed.kind !== "unfollow" || owed.outcome !== "owed") continue;
    const state = durable[owed.row]?.state;
    if (state === undefined) continue;
    for (const topic of new Set(owed.topics.map(topicIdentity))) {
      if (holds(state.unfollowed, topic)) continue;
      const answered = log.some(
        (arrival) =>
          arrival.op === "unsubscribe" &&
          names(arrival, owed.row, topic) &&
          arrival.index >= owed.calls &&
          arrival.end === "answered" &&
          (arrival.status === 200 || arrival.status === 409)
      );
      const later = acts.some(
        (act) => act.rank > owed.rank && act.row === owed.row && holds(act.topics, topic)
      );
      if (answered || later) continue;
      report(contested(owed.process), {
        invariant: "settles-what-was-sent",
        row: owed.row,
        topic,
        read: `${owed.process}'s owed removal left the saved debt with no removal of it answered`,
      });
    }
  }
  for (const arrival of log) {
    if (
      !appliedRemoval(arrival) ||
      arrival.end !== "answered" ||
      arrival.status !== 200 ||
      arrival.session === undefined ||
      !alive(arrival.process)
    ) {
      continue;
    }
    const row = arrival.session;
    const state = durable[row]?.state;
    for (const topic of new Set(arrival.topics.map(topicIdentity))) {
      if (!holds(state?.unfollowed, topic)) continue;
      const owedAgain = acts.some(
        (act) =>
          act.kind === "unfollow" &&
          act.row === row &&
          act.calls > arrival.index &&
          holds(act.topics, topic)
      );
      if (owedAgain) continue;
      report(contested(arrival.process), {
        invariant: "settles-what-was-sent",
        row,
        topic,
        read: `${arrival.process}'s unsubscribe at order ${arrival.order} was answered, yet the saved debt still owes it`,
      });
    }
  }
}

function restartFollowsUser(observation: Observation, report: Report): void {
  if (!observation.quiet) return;
  const { schedule, hosts } = observation;
  const acts = placedActs(schedule, observation.log);
  const lives = livesOf(schedule);
  const { contested, alive } = lifetimes(schedule);
  schedule.forEach((entry, position) => {
    if (entry.kind !== "start" || lives.get(entry.process)?.from !== position) return;
    const earlier = [...lives].filter(
      ([process, life]) =>
        process !== entry.process && life.from < position && life.row === entry.row
    );
    if (earlier.length === 0 || earlier.some(([, life]) => life.until > position)) return;
    const host = hosts.find((each) => each.process === entry.process && each.visit === entry.visit);
    if (host === undefined || !alive(entry.process)) return;
    const known = acts.filter(
      (act) =>
        act.visit === entry.visit && (act.position < position || act.process === entry.process)
    );
    for (const topic of topicsActedOn(known).get(entry.row) ?? []) {
      const intent = intentOf(known, topic);
      if (intent === undefined || intent.intent === "pending") continue;
      const follows = holds(host.followed, topic);
      if (follows === (intent.intent === "followed")) continue;
      const last = intent.by.kind === "removal" ? `${intent.by.cause} removal` : intent.by.kind;
      report(contested(intent.by.process), {
        invariant: "restart-follows-user",
        row: entry.row,
        topic,
        read: `after ${entry.process}'s restart the host ${follows ? "follows" : "does not follow"} it, though the last act on it was ${intent.by.process}'s ${last}`,
      });
    }
  });
}

function followedSurvives(observation: Observation, report: Report): void {
  if (!observation.drained) return;
  const { log, schedule } = observation;
  const acts = placedActs(schedule, log);
  const { concurrent, running } = lifetimes(schedule);
  for (const [row, topics] of topicsActedOn(acts)) {
    if (!running(row)) continue;
    for (const topic of topics) {
      const intent = rowIntent(acts, row, topic);
      if (intent?.intent !== "followed" || rowHolds(observation, row, topic)) continue;
      const follow = intent.by;
      let removed: Arrival | undefined;
      for (const arrival of log) {
        if (
          appliedRemoval(arrival) &&
          names(arrival, row, topic) &&
          arrival.index >= follow.calls
        ) {
          removed = arrival;
        }
      }
      report(
        removed !== undefined &&
          removed.process !== follow.process &&
          concurrent(removed.process, follow.process),
        {
          invariant: "followed-survives",
          row,
          topic,
          read:
            removed === undefined
              ? `${follow.process}'s follow never reached the listener row`
              : `${removed.process}'s unsubscribe at order ${removed.order} removed it after ${follow.process}'s follow`,
        }
      );
    }
  }
}

function debtApplied(observation: Observation, report: Report): void {
  if (!observation.drained) return;
  const { log, schedule } = observation;
  const acts = placedActs(schedule, log);
  const { concurrent, running } = lifetimes(schedule);
  for (const removal of acts) {
    if (
      removal.kind !== "unfollow" ||
      (removal.outcome !== "removed" && removal.outcome !== "owed") ||
      !running(removal.row)
    ) {
      continue;
    }
    for (const topic of new Set(removal.topics.map(topicIdentity))) {
      const superseded = acts.some(
        (act) =>
          act.kind === "follow" &&
          act.rank > removal.rank &&
          act.row === removal.row &&
          act.outcome !== "failed" &&
          holds(act.topics, topic)
      );
      const before = acts.filter((act) => act.rank < removal.rank);
      const heldFor = visitsOf(before, removal.row)
        .filter((visit) => visit !== removal.visit)
        .some(
          (visit) =>
            intentOf(
              before.filter((act) => act.visit === visit),
              topic
            )?.intent === "followed"
        );
      if (superseded || heldFor || !rowHolds(observation, removal.row, topic)) continue;
      const applied = log.find(
        (arrival) =>
          appliedRemoval(arrival) &&
          names(arrival, removal.row, topic) &&
          arrival.index >= removal.calls
      );
      if (applied === undefined) {
        report(false, {
          invariant: "debt-applied",
          row: removal.row,
          topic,
          read: `${removal.process}'s removal was never applied, and the listener row still holds it`,
        });
        continue;
      }
      let readded: Arrival | undefined;
      for (const arrival of log) {
        if (
          arrival.op === "subscribe" &&
          arrival.applied &&
          names(arrival, removal.row, topic) &&
          arrival.index > applied.index
        ) {
          readded = arrival;
        }
      }
      report(
        readded !== undefined &&
          readded.process !== removal.process &&
          concurrent(readded.process, removal.process),
        {
          invariant: "debt-applied",
          row: removal.row,
          topic,
          read: `${removal.process}'s removal was applied at order ${applied.order}, then ${readded?.process ?? "no call"} put it back`,
        }
      );
    }
  }
}

function byFinding(one: Finding, other: Finding): number {
  return (
    one.invariant.localeCompare(other.invariant) ||
    one.row.localeCompare(other.row) ||
    (one.topic ?? "").localeCompare(other.topic ?? "")
  );
}

export function judge(observation: Observation): Judgement {
  const violations: Finding[] = [];
  const undone: Finding[] = [];
  const report: Report = (crossProcess, finding) => {
    (crossProcess ? undone : violations).push(finding);
  };
  refusalHasCause(observation, report);
  refusedStaysRefused(observation, report);
  mailStartsAfterFollow(observation, report);
  settlesWhatWasSent(observation, report);
  restartFollowsUser(observation, report);
  followedSurvives(observation, report);
  debtApplied(observation, report);
  return { violations: violations.sort(byFinding), undone: undone.sort(byFinding) };
}

function seeded(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(state ^ (state >>> 15), state | 1);
    mixed ^= mixed + Math.imul(mixed ^ (mixed >>> 7), mixed | 61);
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4_294_967_296;
  };
}

function keepShortest(shortest: Kept[], kept: Kept): void {
  let at = shortest.length;
  while (at > 0 && (shortest[at - 1]?.sequence.length ?? 0) > kept.sequence.length) at -= 1;
  if (at === KEPT) return;
  shortest.splice(at, 0, kept);
  if (shortest.length > KEPT) shortest.pop();
}

export async function explore(options: ExploreOptions): Promise<Exploration> {
  const found: Partial<Record<Invariant, { sequences: number; shortest: Kept[] }>> = {};
  let played = 0;
  let undone = 0;
  let stopped = false;

  const play = async (
    length: number,
    judgedFrom: number,
    next: (depth: number, choices: readonly string[]) => string
  ): Promise<void> => {
    const run = await options.open();
    const sequence: string[] = [];
    const seen = new Map<string, Kept>();
    const judged = async (drained: boolean) => {
      const judgement = judge(await run.observe(drained));
      undone += judgement.undone.length;
      for (const finding of judgement.violations) {
        const key = `${finding.invariant}\u0000${finding.row}\u0000${finding.topic ?? ""}`;
        if (!seen.has(key)) seen.set(key, { ...finding, sequence: [...sequence], drained });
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
      await run.drain();
      await judged(true);
    } finally {
      await run.close();
    }
    played += 1;
    const counted = new Set<Invariant>();
    for (const kept of seen.values()) {
      const entry = found[kept.invariant] ?? { sequences: 0, shortest: [] };
      found[kept.invariant] = entry;
      if (!counted.has(kept.invariant)) {
        counted.add(kept.invariant);
        entry.sequences += 1;
      }
      keepShortest(entry.shortest, kept);
      if (options.stopAt?.(kept) === true) stopped = true;
    }
  };

  if (options.depth > 0) {
    const path: { readonly choices: readonly string[]; index: number }[] = [];
    let firstNew = 0;
    while (!stopped) {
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
  }
  const random = seeded(options.seed);
  for (let drawn = 0; drawn < options.samples && !stopped; drawn += 1) {
    await play(options.length, 0, (_depth, choices) => {
      return choices[Math.floor(random() * choices.length)] ?? "";
    });
  }

  if (options.trace !== undefined) {
    const trace = openSync(options.trace, "w");
    try {
      for (const { shortest } of Object.values(found)) {
        for (const kept of shortest ?? []) writeSync(trace, `${JSON.stringify(kept)}\n`);
      }
    } finally {
      closeSync(trace);
    }
  }
  return { played, found, undone };
}
