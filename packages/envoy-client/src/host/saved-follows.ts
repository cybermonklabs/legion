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
import { keptByName, type LastAsks, NO_ASKS } from "./followed-topics";
import { FOLLOW_CLOCK_ALLOWANCE_MS } from "./follows";
import type { FollowLists, FollowPayload, HostRecordPayloads, RecordView } from "./records";
import type { NativeSessionPayload } from "./records-native";

const UNBOUND_STREAM = "legacy-unbound";

const LISTS = ["topics", "asked", "unfollowed", "unreleasedShortKeys"] as const;

type FollowSets = Readonly<Record<(typeof LISTS)[number], Set<string>>> & {
  readonly rowTaken: boolean;
};

export interface SavedFollows {
  readonly state: LedgerState | undefined;
  readonly asked: readonly string[];
  readonly position: ConsumerDeliverySnapshot | undefined;
  readonly addedAt: ReadonlyMap<string, number>;
  readonly askedAt: ReadonlyMap<string, number>;
  readonly lastAskAt: ReadonlyMap<string, number>;
  readonly leftAt: ReadonlyMap<string, number | undefined>;
  readonly leftSinceListed: ReadonlySet<string>;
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

function changed(
  sets: FollowSets | undefined,
  change: FollowPayload,
  isAskedSince = (_topic: string): boolean => false
): FollowSets {
  if (change.operation === "replace") return setsOf(change);
  const isRowTaken = sets?.rowTaken === true || change.rowTaken === true;
  const next = setsOf(isRowTaken ? { rowTaken: true } : undefined);
  const along = new Set(change.removed.unlessAsked);
  const isKept = keptByName(sets?.asked ?? [], (topic) => along.has(topic));
  const isPassedOver = (topic: string): boolean =>
    change.removed.byDispatch === true && isAskedSince(topic);
  const kept = new Set(
    [...(sets?.topics ?? [])].filter((topic) => isKept(topic) || isPassedOver(topic))
  );
  for (const list of LISTS) {
    for (const topic of sets?.[list] ?? []) next[list].add(topic);
    for (const topic of change.removed[list] ?? []) next[list].delete(topic);
    for (const topic of change.added[list] ?? []) next[list].add(topic);
  }
  for (const topic of kept) next.topics.add(topic);
  for (const topic of [...(change.added.topics ?? []), ...kept]) {
    for (const form of topicForms(normalizeSubscriptionTopic(topic))) next.unfollowed.delete(form);
  }
  for (const topic of change.removed.topics ?? []) {
    if (!next.topics.has(topic)) next.asked.delete(normalizeSubscriptionTopic(topic));
  }
  return next;
}

type FollowChange = Extract<FollowPayload, { readonly operation: "change" }>;

const isAsk = (change: FollowPayload): change is FollowChange =>
  change.operation === "change" && change.native === undefined && change.rowTaken !== true;

const namesAlone = (change: FollowPayload): boolean =>
  change.operation === "change" &&
  [change.added, change.removed].every((lists) =>
    LISTS.every((list) => list === "asked" || lists[list] === undefined)
  );

const removedTopics = (topics: readonly string[], goesAlong: LastAsks["goesAlong"]) => {
  const unlessAsked = topics.filter(goesAlong);
  return { topics, ...(unlessAsked.length === 0 ? {} : { unlessAsked }) };
};

export function unfollowChange(
  topics: readonly string[],
  goesAlong = NO_ASKS.goesAlong
): FollowChange {
  const unfollowed = new Set(rememberedTopics(topics).map(normalizeSubscriptionTopic));
  return {
    operation: "change",
    added: { unfollowed: [...unfollowed] },
    removed: removedTopics(topics, goesAlong),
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

function nativeIn(record: SavedRecords[number]["record"]): NativeSessionPayload | undefined {
  if (record?.kind === "native-session") return record.payload;
  return record?.kind === "follow-change" ? record.payload.native : undefined;
}

export function savedFollows({ records }: Pick<RecordView, "records">): SavedFollows {
  let sets: FollowSets | undefined;
  let isListed = false;
  let position: ConsumerDeliverySnapshot | undefined;
  const timesAtEnd = new Map<string, number>();
  const addedAt = new Map<string, number>();
  const askedAt = new Map<string, number>();
  const lastAskAt = new Map<string, number>();
  const leftAt = new Map<string, number | undefined>();
  const leftSinceListed = new Set<string>();
  for (const { record } of inReadingOrder(records)) {
    if (record?.kind === "follow-change") {
      const change = record.payload;
      const before = sets;
      const passedOverAfter = record.recordedAt + FOLLOW_CLOCK_ALLOWANCE_MS;
      sets = changed(before, change, (topic) => (lastAskAt.get(topic) ?? 0) > passedOverAfter);
      isListed ||= !namesAlone(change);
      if (isAsk(change)) {
        const { topics = [], asked = [] } = change.added;
        for (const topic of [...topics, ...asked].flatMap(formsOf)) {
          lastAskAt.set(topic, Math.max(lastAskAt.get(topic) ?? 0, record.recordedAt));
        }
      }
      for (const topic of sets.topics) {
        if (before?.topics.has(topic) === true) continue;
        addedAt.set(topic, record.recordedAt);
        if (change.native?.list !== undefined)
          for (const form of formsOf(topic)) leftSinceListed.delete(form);
        const isDated = position?.follows[topic] !== undefined && !timesAtEnd.has(topic);
        if (isAsk(change) && !isDated) askedAt.set(topic, record.recordedAt);
      }
      for (const topic of before?.topics ?? []) {
        if (!sets.topics.has(topic)) askedAt.delete(topic);
        if (!sets.topics.has(topic)) for (const form of formsOf(topic)) lastAskAt.delete(form);
        if (!sets.topics.has(topic)) leftAt.set(topic, leaveTime(change, topic, record.recordedAt));
        const since = timesAtEnd.get(topic) ?? position?.follows[topic];
        if (since !== undefined && !sets.topics.has(topic)) timesAtEnd.set(topic, since);
        const forms = formsOf(topic);
        if (!forms.some((form) => sets?.topics.has(form)))
          for (const form of forms) leftSinceListed.add(form);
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
    const native = nativeIn(record);
    for (const { topic, kind } of native?.changes ?? [])
      if (kind === "follow") for (const form of formsOf(topic)) leftSinceListed.delete(form);
    if (native?.list !== undefined) {
      const listed = new Set(native.list.topics.flatMap(formsOf));
      for (const form of leftSinceListed) if (!listed.has(form)) leftSinceListed.delete(form);
    }
    if (record?.kind !== "relay-position") continue;
    const { consumer, sequence, follows, ended, drain } = record.payload;
    const resume =
      consumer === UNBOUND_STREAM ? position?.resume : { stream_id: consumer, seq: sequence };
    if (follows === undefined) {
      position = { ...position, follows: position?.follows ?? {}, resume };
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
    for (const topic of Object.keys(times)) {
      if (!timesAtEnd.has(topic)) askedAt.delete(topic);
    }
    position = {
      resume,
      follows: times,
      ended: ended && { ...ended },
      drain: drain && { ...drain, owed: [...drain.owed] },
    };
  }
  return {
    state: sets !== undefined && isListed ? stateOf(sets) : undefined,
    asked: [...(sets?.asked ?? [])],
    position,
    addedAt,
    askedAt,
    lastAskAt,
    leftAt,
    leftSinceListed,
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
  next: LedgerState,
  goesAlong = NO_ASKS.goesAlong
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
    : {
        operation: "change",
        added,
        removed: { ...removed, ...(removed.topics && removedTopics(removed.topics, goesAlong)) },
        ...taken,
      };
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
