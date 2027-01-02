import { createHash, randomUUID } from "node:crypto";
import { open, rename, rm, writeFile } from "node:fs/promises";
import {
  AGENT_TOPIC_PREFIX,
  normalizeSubscriptionTopic,
  ROLE_TOPIC_PREFIX,
  topicForms,
} from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
import { z } from "zod";
import type { ConsumerDeliverySnapshot } from "../consumer-delivery";
import type { LedgerState } from "../delivery-ledger";
import { rememberedTopics } from "../stream-topics";
import { expandSubscriptionTopics, WildcardTopicError } from "../transport";
import {
  type Binding,
  type ConfirmedHostRecords,
  type FollowLists,
  type FollowPayload,
  type HostRecordPayloads,
  hostRecord,
  type RecordView,
} from "./records";
import { newsOf, type TopicChange } from "./records-native";

const UNBOUND_STREAM = "legacy-unbound";

const LISTS = ["topics", "asked", "unfollowed", "unreleasedShortKeys"] as const;

type FollowSets = Readonly<Record<(typeof LISTS)[number], Set<string>>> & {
  readonly rowTaken: boolean;
};

type FollowAsk = Pick<TopicChange, "id" | "topic">;

export interface SavedFollows {
  readonly state: LedgerState | undefined;
  readonly asked: readonly string[];
  readonly position: ConsumerDeliverySnapshot | undefined;
  readonly addedAt: ReadonlyMap<string, number>;
  readonly lastAskAt: ReadonlyMap<string, number>;
  readonly leftAt: ReadonlyMap<string, number | undefined>;
  readonly leftSinceListed: ReadonlySet<string>;
  readonly unansweredAsk: ReadonlyMap<string, FollowAsk>;
  readonly leftSinceAsked: ReadonlyMap<string, string | undefined>;
}

function setsOf(
  lists: (FollowLists & { readonly rowTaken?: true | undefined }) | undefined
): FollowSets {
  return {
    rowTaken: lists?.rowTaken === true,
    topics: new Set(lists?.topics),
    asked: new Set(lists?.asked),
    unfollowed: new Set(lists?.unfollowed),
    unreleasedShortKeys: new Set(lists?.unreleasedShortKeys),
  };
}

function changed(sets: FollowSets | undefined, change: FollowPayload): FollowSets {
  if (change.operation === "replace") return setsOf(change);
  const isRowTaken = sets?.rowTaken === true || change.rowTaken === true;
  const next = setsOf(isRowTaken ? { rowTaken: true } : undefined);
  for (const list of LISTS) {
    for (const topic of sets?.[list] ?? []) next[list].add(topic);
    for (const topic of change.removed[list] ?? []) next[list].delete(topic);
    for (const topic of change.added[list] ?? []) next[list].add(topic);
  }
  for (const topic of change.added.topics ?? []) {
    for (const form of topicForms(normalizeSubscriptionTopic(topic))) next.unfollowed.delete(form);
  }
  for (const topic of change.removed.topics ?? []) {
    if (!next.topics.has(topic)) next.asked.delete(normalizeSubscriptionTopic(topic));
  }
  return next;
}

function topicsNamedBy(name: string): readonly string[] {
  try {
    return expandSubscriptionTopics([name]).flatMap(formsOf);
  } catch (error) {
    if (error instanceof WildcardTopicError) return [];
    throw error;
  }
}

const givesList = (change: FollowPayload): boolean => {
  if (change.operation === "replace") return true;
  const { added, removed, native } = change;
  const given = native === undefined ? [added, removed] : [{ topics: added.topics }];
  return given.some((lists) =>
    LISTS.some((list) => list !== "asked" && (lists[list] ?? []).length > 0)
  );
};

export function unfollowChange(topics: readonly string[]): FollowPayload {
  const unfollowed = new Set(rememberedTopics(topics).map(normalizeSubscriptionTopic));
  return {
    operation: "change",
    added: { unfollowed: [...unfollowed] },
    removed: { topics: [...topics] },
  };
}

export function followsAfter(state: LedgerState | undefined, change: FollowPayload): LedgerState {
  return stateOf(changed(setsOf(state), change));
}

export function withoutEmptyTopics<Saved extends object>(saved: Saved, leftOut: () => void): Saved {
  let isLeftOut = false;
  const named: Saved = JSON.parse(JSON.stringify(saved), (key, value: unknown) => {
    const isTimeOfEmpty = key === "" && typeof value === "number";
    const isListWithEmpty = Array.isArray(value) && value.includes("");
    isLeftOut ||= isTimeOfEmpty || isListWithEmpty;
    if (isTimeOfEmpty) return undefined;
    return isListWithEmpty ? value.filter((topic) => topic !== "") : value;
  });
  if (isLeftOut) leftOut();
  return named;
}

function leaveTime(change: FollowPayload, topic: string, savedAt: number): number | undefined {
  if (change.operation === "change" || change.takenFrom === undefined) return savedAt;
  const forms = topicForms(normalizeSubscriptionTopic(topic));
  if (!change.unfollowed?.some((left) => forms.includes(left))) return undefined;
  return Math.min(askedFileTime(change.takenFrom) ?? savedAt, savedAt);
}

export function unansweredAskOf(
  { unansweredAsk }: Pick<SavedFollows, "unansweredAsk">,
  topic: string
): FollowAsk | undefined {
  const asks = formsOf(topic).map((form) => unansweredAsk.get(form));
  return asks.find((ask) => ask !== undefined);
}

type SavedRecords = RecordView["records"];

function listAfterEnvoyAgent({ record }: SavedRecords[number]) {
  const change = record?.kind === "follow-change" ? record.payload : undefined;
  return change?.operation === "replace" && change.takenFrom !== undefined ? change : undefined;
}

function inReadingOrder(records: SavedRecords): SavedRecords {
  const states = new Set<string | undefined>();
  const placed = records.flatMap((entry, line) => {
    const list = listAfterEnvoyAgent(entry);
    if (list === undefined) return [{ entry, place: line }];
    if (states.has(list.takenFrom)) return [];
    states.add(list.takenFrom);
    const readAt =
      list.readThrough === undefined
        ? -1
        : records.findIndex(({ record }) => record?.id === list.readThrough);
    return [{ entry, place: readAt === -1 ? line : readAt + 0.5 }];
  });
  if (states.size === 0) return records;
  return placed.sort((a, b) => a.place - b.place).map(({ entry }) => entry);
}

export function savedFollows({ records }: Pick<RecordView, "records">): SavedFollows {
  let sets: FollowSets | undefined;
  let isListed = false;
  let position: ConsumerDeliverySnapshot | undefined;
  const timesAtEnd = new Map<string, number>();
  const addedAt = new Map<string, number>();
  const lastAskAt = new Map<string, number>();
  const leftAt = new Map<string, number | undefined>();
  const leftSinceListed = new Set<string>();
  const unansweredAsk = new Map<string, FollowAsk>();
  const leftSinceAsked = new Map<string, string | undefined>();
  const leave = (forms: readonly string[]): void => {
    if (forms.some((form) => sets?.topics.has(form) === true)) return;
    for (const form of forms) {
      const ask = unansweredAskOf({ unansweredAsk }, form);
      leftSinceAsked.set(form, ask?.id ?? leftSinceAsked.get(form));
    }
    for (const form of forms) unansweredAsk.delete(form);
  };
  const endedBy = (who: "session" | "Envoy", topic: string): void => {
    const forms = formsOf(topic);
    if (forms.some((form) => sets?.topics.has(form))) return;
    for (const form of forms) {
      unansweredAsk.delete(form);
      if (who === "Envoy") leftSinceListed.delete(form);
      else {
        lastAskAt.delete(form);
        leftSinceListed.add(form);
      }
    }
  };
  for (const { record } of inReadingOrder(records)) {
    const news = record && newsOf(record);
    if (record?.kind === "follow-change") {
      const change = record.payload;
      const before = sets;
      sets = changed(before, change);
      isListed ||= givesList(change);
      if (change.operation === "change" && change.rowTaken !== true) {
        const { asked = [], unnamed = [] } = change.added;
        for (const topic of [...asked.flatMap(topicsNamedBy), ...unnamed.flatMap(formsOf)]) {
          lastAskAt.set(topic, Math.max(lastAskAt.get(topic) ?? 0, record.recordedAt));
        }
      }
      const { topics } = sets;
      for (const topic of topics) {
        if (before?.topics.has(topic) === true) continue;
        addedAt.set(topic, record.recordedAt);
        if ((position?.follows[topic] ?? 0) >= (leftAt.get(topic) ?? Number.POSITIVE_INFINITY))
          timesAtEnd.delete(topic);
        for (const form of formsOf(topic)) leftSinceAsked.delete(form);
        if (change.native?.list !== undefined)
          for (const form of formsOf(topic)) leftSinceListed.delete(form);
      }
      const isTakeover = change.operation === "replace" && change.takenFrom !== undefined;
      const isOwnEnd = change.native === undefined && !isTakeover;
      const gone = [...(before?.topics ?? [])].filter((topic) => !topics.has(topic));
      const unfollowed = change.operation === "change" ? (change.added.unfollowed ?? []) : [];
      if (isOwnEnd) for (const topic of [...gone, ...unfollowed]) leave(formsOf(topic));
      for (const topic of before?.topics ?? []) {
        if (!topics.has(topic)) leftAt.set(topic, leaveTime(change, topic, record.recordedAt));
        endedBy(news === undefined ? "session" : "Envoy", topic);
        const since = timesAtEnd.get(topic) ?? position?.follows[topic];
        if (since !== undefined && !topics.has(topic)) timesAtEnd.set(topic, since);
      }
      if (change.operation === "replace" && change.since !== undefined) {
        position = {
          resume: position?.resume,
          follows: { ...change.since },
          ended: change.ended && { ...change.ended },
          ...(change.takenFrom === undefined ? {} : { drain: position?.drain }),
        };
      }
    }
    if (news?.list !== undefined)
      for (const [topic, { id }] of unansweredAsk) {
        if (news.answered?.includes(id) !== true) continue;
        unansweredAsk.delete(topic);
        for (const form of formsOf(topic))
          if (!unansweredAsk.has(form)) leftSinceListed.delete(form);
      }
    for (const { id, topic, kind } of news?.changes ?? []) {
      const forms = formsOf(topic);
      if (kind === "unfollow") {
        leave(forms);
        endedBy("session", topic);
        continue;
      }
      unansweredAsk.set(normalizeSubscriptionTopic(topic), { id, topic });
      for (const form of forms) leftSinceAsked.delete(form);
    }
    if (record?.kind !== "relay-position") continue;
    const {
      consumer,
      sequence,
      follows,
      ended,
      gap_floor,
      gap_pending,
      waiting_gap,
      gap_notice_id,
      drain,
    } = record.payload;
    const resume =
      consumer === UNBOUND_STREAM ? position?.resume : { stream_id: consumer, seq: sequence };
    if (follows === undefined) {
      const sameStream = resume?.stream_id === position?.resume?.stream_id;
      if (sameStream) {
        position = {
          ...position,
          follows: position?.follows ?? {},
          resume,
          ...(gap_floor === undefined ? {} : { gap_floor }),
          ...(gap_pending === undefined ? {} : { gap_pending }),
          ...(waiting_gap === undefined ? {} : { waiting_gap }),
          ...(gap_notice_id === undefined ? {} : { gap_notice_id }),
        };
      } else {
        position = {
          follows: position?.follows ?? {},
          ended: position?.ended,
          drain: position?.drain,
          resume,
          ...(gap_floor === undefined ? {} : { gap_floor }),
          ...(gap_pending === undefined ? {} : { gap_pending }),
          ...(waiting_gap === undefined ? {} : { waiting_gap }),
          ...(gap_notice_id === undefined ? {} : { gap_notice_id }),
        };
      }
      continue;
    }
    const times = { ...follows };
    for (const topic of sets?.topics ?? []) {
      const ended = timesAtEnd.get(topic);
      const since = ended ?? position?.follows[topic];
      if (since === undefined) continue;
      if (ended !== undefined && (times[topic] ?? 0) > ended) timesAtEnd.delete(topic);
      else times[topic] = since;
    }
    position = {
      resume,
      follows: times,
      ...(gap_floor === undefined ? {} : { gap_floor }),
      ...(gap_pending === undefined ? {} : { gap_pending }),
      ...(waiting_gap === undefined ? {} : { waiting_gap }),
      ...(gap_notice_id === undefined ? {} : { gap_notice_id }),
      ended: ended && { ...ended },
      drain: drain && { ...drain, owed: [...drain.owed] },
    };
  }
  return {
    state: sets !== undefined && isListed ? stateOf(sets) : undefined,
    asked: [...(sets?.asked ?? [])],
    position,
    addedAt,
    lastAskAt,
    leftAt,
    leftSinceListed,
    unansweredAsk,
    leftSinceAsked,
  };
}

function stateOf({
  topics,
  asked,
  unfollowed,
  unreleasedShortKeys,
  rowTaken,
}: FollowSets): LedgerState {
  return {
    topics: [...topics],
    ...(asked.size === 0 ? {} : { asked: [...asked] }),
    ...(unfollowed.size === 0 ? {} : { unfollowed: [...unfollowed] }),
    ...(unreleasedShortKeys.size === 0 ? {} : { unreleasedShortKeys: [...unreleasedShortKeys] }),
    ...(rowTaken ? { rowTaken } : {}),
  };
}

export function followChange(
  saved: LedgerState | undefined,
  next: LedgerState
): FollowPayload | undefined {
  const [before, after] = [setsOf(saved), setsOf(next)];
  const missingFrom = (from: FollowSets, sets: FollowSets): FollowLists =>
    Object.fromEntries(
      LISTS.flatMap((list) => {
        const topics = [...sets[list]].filter((topic) => !from[list].has(topic));
        return topics.length === 0 ? [] : [[list, topics]];
      })
    );
  const [added, removed] = [missingFrom(before, after), missingFrom(after, before)];
  const taken = after.rowTaken && !before.rowTaken ? { rowTaken: true as const } : {};
  return Object.keys({ ...added, ...removed, ...taken }).length === 0
    ? undefined
    : { operation: "change", added, removed, ...taken };
}

export type AskedAt = (topic: string) => number | undefined;

export interface FollowLine {
  readonly change: FollowPayload;
  readonly askedAt?: number | undefined;
}

interface Asks {
  readonly topics: string[];
  readonly asked: string[];
  readonly unnamed: string[];
}

function asksByTime(
  topics: readonly string[],
  names: readonly string[],
  askedAt: AskedAt
): ReadonlyMap<number | undefined, Asks> {
  const named = new Set(names.flatMap(topicsNamedBy));
  const asks = new Map<number | undefined, Asks>();
  const asksAt = (at: number | undefined): Asks => {
    const known = asks.get(at) ?? { topics: [], asked: [], unnamed: [] };
    asks.set(at, known);
    return known;
  };
  for (const topic of topics) {
    const at = askedAt(topic);
    asksAt(at).topics.push(topic);
    if (at !== undefined && !named.has(normalizeSubscriptionTopic(topic)))
      asksAt(at).unnamed.push(topic);
  }
  for (const name of names) asksAt(askedAt(name) ?? 0).asked.push(name);
  return asks;
}

const withoutEmpty = (lists: FollowLists): FollowLists =>
  Object.fromEntries(Object.entries(lists).filter(([, topics]) => topics.length > 0));

const addedLine = (added: FollowLists): FollowPayload => ({
  operation: "change",
  added: withoutEmpty(added),
  removed: {},
});

export function linesByAsk(change: FollowPayload, askedAt: AskedAt): readonly FollowLine[] {
  if (change.operation === "replace") return [{ change }];
  const { topics = [], asked = [], ...added } = change.added;
  const asks = new Map(asksByTime(topics, asked, askedAt));
  const unasked = asks.get(undefined)?.topics ?? [];
  asks.delete(undefined);
  const [first, ...others] = [...asks].map(([at, lists]) => ({ lists, at }));
  const lines = others.map(({ lists, at }) => ({ change: addedLine(lists), askedAt: at }));
  const isOfNoAsk =
    unasked.length > 0 || change.removed.topics !== undefined || change.rowTaken === true;
  if (first === undefined || isOfNoAsk) {
    const rest = { ...change, added: withoutEmpty({ ...added, topics: unasked }) };
    const dated =
      first === undefined ? [] : [{ change: addedLine(first.lists), askedAt: first.at }];
    return [...dated, ...lines, { change: rest }];
  }
  const merged = { ...change, added: withoutEmpty({ ...added, ...first.lists }) };
  return [{ change: merged, askedAt: first.at }, ...lines];
}

export function asksAlone(
  topics: readonly string[],
  names: readonly string[],
  askedAt: AskedAt
): readonly FollowLine[] {
  return [...asksByTime(topics, names, askedAt)].flatMap(([at, { asked, unnamed }]) =>
    asked.length + unnamed.length === 0
      ? []
      : [{ change: addedLine({ asked, unnamed }), askedAt: at }]
  );
}

export async function saveRepeatedAsk(
  { binding, records }: { readonly binding: Binding; readonly records: ConfirmedHostRecords },
  names: readonly string[],
  askedAt: number
): Promise<void> {
  const change = { operation: "change", added: { asked: names }, removed: {} } as const;
  const line = hostRecord(binding, "follow-change", change, askedAt);
  const saved = await records.appendIf(binding, [line], (view) => {
    const { asked, lastAskAt } = savedFollows(view);
    return (
      names.every((name) => asked.includes(name)) &&
      names.some((name) => (lastAskAt.get(name) ?? 0) < askedAt)
    );
  });
  if (saved.kind === "unavailable") throw new Error(saved.reason);
}

export function relayPosition({
  resume,
  ...position
}: ConsumerDeliverySnapshot): HostRecordPayloads["relay-position"] {
  return {
    ...position,
    consumer: resume?.stream_id ?? UNBOUND_STREAM,
    sequence: resume?.seq ?? 0,
  };
}

/**
 * Names the file in which `envoy-agent` keeps what the agent asked of it. Legion's launcher sets it for an
 * agent whose messages that program brought before, and whose plugin brings them now.
 */
export const ASKED_FILE_VAR = "ENVOY_ASKED_FILE";

const AskedSchema = /* @__PURE__ */ lazySchema("AskedSchema", () =>
  z
    .object({
      topics: z.array(z.string()).optional(),
      leaving: z.array(z.string()).optional(),
      refused: z.unknown().optional(),
      session: z.string().optional(),
      taken_over: z.boolean().optional(),
    })
    .passthrough()
);

export interface FollowsOfEnvoyAgent {
  readonly file: string | undefined;
  readonly session: string;
  /** The topics of the listener's row, or undefined where it has none. It throws where the listener does not answer. */
  readonly row: () => Promise<readonly string[] | undefined>;
  /** Saves the list. `followed` holds the topics that the agent itself followed through `envoy-agent`. */
  readonly save: (follows: FollowPayload, followed: readonly string[]) => Promise<void>;
  readonly log: (message: string, error: unknown) => void;
}

/**
 * Brings the saved list to what the session follows now, where `envoy-agent` ran since this plugin ran last: of
 * the saved topics those that the listener's row still has or that were asked for since `envoy-agent` wrote its
 * file, and those that the agent followed there. What it left there and the listener has not removed yet is owed
 * as an unfollow. It answers true when it saved a list.
 *
 * The file is the sign for that. It is marked once the list is saved, and keeps all that is not about topics.
 * `envoy-agent` begins with the row then, as the file names no topic, and drops the mark when it writes the
 * file again. Where the listener does not answer, or the list is not saved, this throws and the file stays as
 * it is, so the next try does the same again. A file that names another session is left alone.
 *
 * The saved list names the state of the file that it was made from, so each state counts once: where the mark
 * cannot be written, or a second process of the session makes the list late, the agent's later wishes stay.
 * It also names the last record that it was made from, and counts behind that one, so what another process saves
 * before the list is there stays too.
 * Where the file's words are damaged, nobody knows what the agent followed there, so all of the row stays.
 */
export async function takeFollowsOfEnvoyAgent(
  view: Pick<RecordView, "records">,
  { file, session, row, save, log }: FollowsOfEnvoyAgent
): Promise<boolean> {
  if (file === undefined) return false;
  const read = await readAsked(file);
  if (read === undefined || read.asked?.taken_over) return false;
  const { topics: named = [], leaving = [], refused: _, ...others } = read.asked ?? {};
  if (others.session !== undefined && others.session !== session) return false;
  const mark = async (): Promise<void> => {
    if (read.asked === undefined) return;
    const roles = leaving.filter(isRole);
    await markTaken(file, read.state, {
      ...others,
      ...(roles.length === 0 ? {} : { leaving: roles }),
      taken_over: true,
    }).catch((error: unknown) =>
      log("the file of envoy-agent's topics is not marked; the next start tries it again", error)
    );
  };
  const isTaken = view.records.some(
    ({ record }) =>
      record?.kind === "follow-change" &&
      record.payload.operation === "replace" &&
      record.payload.takenFrom === read.state
  );
  if (isTaken) {
    await mark();
    return false;
  }
  const registered = await row();
  if (read.asked === undefined) {
    log(
      "the file of envoy-agent's topics is damaged; the listener's row stands for it",
      read.error
    );
  }
  const followed =
    read.asked === undefined
      ? (registered ?? []).filter(
          (topic) => !isRole(topic) && !topic.startsWith(AGENT_TOPIC_PREFIX)
        )
      : named.flatMap(withBase);
  const isIn = (forms: ReadonlySet<string>, topic: string): boolean =>
    formsOf(topic).some((form) => forms.has(form));
  const again = new Set(followed.flatMap(formsOf));
  const ending = leaving.flatMap(withBase).filter((topic) => !isIn(again, topic));
  const left = new Set(ending.flatMap(formsOf));
  const inRow = registered && new Set(registered.flatMap(formsOf));
  const { state, position, lastAskAt } = savedFollows(view);
  const writtenAt = askedFileTime(read.state) ?? Number.POSITIVE_INFINITY;
  const isSince = (topic: string): boolean => (lastAskAt.get(topic) ?? 0) > writtenAt;
  const isKept = (topic: string): boolean =>
    topic.startsWith(AGENT_TOPIC_PREFIX) || inRow === undefined || isIn(inRow, topic);
  const since = state?.topics.filter(isSince) ?? [];
  const topics = new Set([
    ...[...(state?.topics.filter(isKept) ?? []), ...followed].filter((topic) => !isIn(left, topic)),
    ...since,
  ]);
  const isAgain = new Set([...again, ...since.flatMap(formsOf)]);
  const dropped = new Set(state?.topics.filter((topic) => !topics.has(topic)));
  const keptOf = (times: Readonly<Record<string, number>>) =>
    Object.fromEntries(Object.entries(times).filter(([topic]) => !dropped.has(topic)));
  await save(
    {
      operation: "replace",
      takenFrom: read.state,
      readThrough: view.records.flatMap(({ record }) => record?.id ?? []).at(-1),
      topics: [...topics],
      asked: [...new Set([...(state?.asked ?? []), ...named])].filter((topic) => topics.has(topic)),
      unfollowed: [...new Set([...(state?.unfollowed ?? []), ...ending])].filter(
        (topic) => !isIn(isAgain, topic) && !isRole(topic)
      ),
      unreleasedShortKeys: state?.unreleasedShortKeys,
      ...(state?.rowTaken ? { rowTaken: true } : {}),
      ...(position === undefined
        ? {}
        : { since: keptOf(position.follows), ended: position.ended && { ...position.ended } }),
    },
    followed
  );
  await mark();
  return true;
}

const isRole = (topic: string): boolean => topic.startsWith(ROLE_TOPIC_PREFIX);

/** `envoy-agent` and the listener take a name with a last `.>` for the topic before it as well. */
function withBase(topic: string): readonly string[] {
  const base = topic.endsWith(".>") ? topic.slice(0, -2) : "";
  return base.includes(".") && !/[*>]/.test(base) ? [base, topic] : [topic];
}

type AskedFile = { readonly state: string } & (
  | { readonly asked: z.infer<typeof AskedSchema> }
  | { readonly asked?: undefined; readonly error: unknown }
);

async function readAsked(file: string): Promise<AskedFile | undefined> {
  const handle = await open(file, "r").catch((error: unknown) => {
    if (error instanceof Error && "code" in error && error.code === "ENOENT") return undefined;
    throw error;
  });
  if (handle === undefined) return undefined;
  try {
    const text = await handle.readFile("utf8");
    const { mtimeNs } = await handle.stat({ bigint: true });
    const state = `${createHash("sha256").update(text).digest("hex")}@${mtimeNs}`;
    try {
      return { asked: AskedSchema.parse(JSON.parse(text)), state };
    } catch (error) {
      return { error, state };
    }
  } finally {
    await handle.close();
  }
}

function askedFileTime(state: string): number | undefined {
  const written = /@(\d+)$/.exec(state)?.[1];
  return written === undefined ? undefined : Math.floor(Number(written) / 1e6);
}

async function markTaken(file: string, state: string, asked: object): Promise<void> {
  if ((await readAsked(file))?.state !== state) return;
  const written = `${file}.${randomUUID()}`;
  try {
    await writeFile(written, JSON.stringify(asked), { mode: 0o600 });
    await rename(written, file);
  } finally {
    await rm(written, { force: true });
  }
}

function formsOf(topic: string): readonly string[] {
  return topicForms(normalizeSubscriptionTopic(topic));
}
