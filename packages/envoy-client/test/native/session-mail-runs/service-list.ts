import type {
  SessionListChange,
  SessionListEnd,
  SessionListLacks,
  SessionListResult,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import { DAY_MS } from "./clock";
import type { RunTopic, RunWorld } from "./data";
import { listInForce, noteGap, type StoredList, type Stores, writeList } from "./stores";

export type ListRefusal = "list_too_large";

export interface ContextsOfRun {
  readonly projectsOf: (context: string) => readonly string[];
  readonly isLimited: (context: string) => boolean;
}

const FAR_TOO_HIGH = 1_000_000;

export function listText(world: RunWorld, list: StoredList) {
  const reasons = new Set(list.takenOff.values());
  const topics = Object.values(world.topics);
  return {
    log_id: list.logId,
    list_seq: BigInt(list.seq),
    list_id: list.listId,
    topics: list.topics,
    leaves_out: list.topics.flatMap((topic) => {
      const what = topics.find((one) => one.topic === topic)?.leaves_out;
      return what === undefined ? [] : [{ topic, what }];
    }),
    taken_off: new Map(
      [...reasons].map((reason) => [
        reason,
        [...list.takenOff].filter(([, other]) => other === reason).map(([topic]) => topic),
      ])
    ),
  };
}

function lacksOf(
  stores: Stores,
  contexts: ContextsOfRun,
  context: string,
  base: number | undefined
): { readonly lacks?: SessionListLacks } {
  const between = stores.lists.written.filter(
    ({ logId, seq }) => base === undefined || logId !== stores.log.id || seq > base
  );
  const own = contexts.projectsOf(context);
  const projects = own.filter((project) =>
    between.some((list) => !contexts.projectsOf(list.context).includes(project))
  );
  const others =
    !contexts.isLimited(context) && between.some((list) => contexts.isLimited(list.context));
  return projects.length === 0 && !others ? {} : { lacks: { projects, others } };
}

interface Judged {
  readonly taken: readonly string[];
  readonly refused: readonly SessionTopicRefusal[];
  readonly later: readonly string[];
}

function sizeOf(world: RunWorld, topics: Iterable<string>): number {
  const known = Object.values(world.topics);
  const sizes = [...topics].map((topic) => known.find((one) => one.topic === topic)?.size ?? 1);
  return sizes.reduce((sum, size) => sum + size, 0);
}

function judge(
  world: RunWorld,
  kept: readonly string[],
  add: readonly string[],
  isWhole: boolean,
  isLater: boolean
): Judged | ListRefusal {
  const known = (topic: string): RunTopic | undefined =>
    Object.values(world.topics).find((one) => one.topic === topic);
  const taken = new Set(kept);
  const refused: SessionTopicRefusal[] = [];
  const later: string[] = [];
  for (const topic of add) {
    const one = known(topic);
    if (one?.refused !== undefined) {
      const { instead } = one;
      refused.push({ topic, reason: one.refused, ...(instead === undefined ? {} : { instead }) });
    } else if (one?.later && isLater && !taken.has(topic)) {
      later.push(topic);
    } else if (isWhole && sizeOf(world, taken) + (one?.size ?? 1) > world.list_size) {
      refused.push({ topic, reason: "list_full" });
    } else {
      taken.add(topic);
    }
  }
  if (sizeOf(world, taken) > world.list_size) return "list_too_large";
  return { taken: [...taken], refused, later };
}

function noteLostList({ records, mailboxes }: Stores, list: string, now: number): void {
  const key = `list ${list}`;
  if (records.noted.has(key)) return;
  records.noted.add(key);
  const since = now - 3 * DAY_MS;
  noteGap(records, { kind: "lost", mailboxId: mailboxes.id, since, isOpenStart: true });
}

/** The answer to a `list` that is no end. The caller has written the presence before. */
export function answerList(
  world: RunWorld,
  stores: Stores,
  contexts: ContextsOfRun,
  context: string,
  request: SessionListChange,
  isLater: boolean,
  now: number
): SessionListResult | ListRefusal {
  const { log, records } = stores;
  const named = request.base;
  const highest = Math.max(log.last, stores.lists.entry?.seq ?? 0);
  const base =
    named === null || named.log_id !== log.id || Number(named.list_seq) > highest + FAR_TOO_HIGH
      ? undefined
      : Number(named.list_seq);
  const entry = listInForce(stores);
  const known = stores.lists.entry?.logId === log.id ? stores.lists.entry.seq : 0;
  const isLost = base !== undefined && base > known;
  if (entry === undefined || isLost) {
    if (!request.whole) {
      const wasAway = named === null && !request.new_session && stores.lists.entry === undefined;
      if (isLost || wasAway) noteLostList(stores, `${log.id} ${base ?? "none"}`, now);
      return { status: "no_list", ...lacksOf(stores, contexts, context, base) };
    }
  } else if (request.whole || base !== entry.seq) {
    if (request.start && !request.whole && named?.log_id === log.id && base === undefined) {
      noteLostList(stores, `${log.id} ${named.list_seq}`, now);
    }
    return {
      status: "changed",
      list: listText(world, entry),
      context_id: entry.context,
      ...lacksOf(stores, contexts, context, base),
    };
  }
  const before = request.whole ? [] : (entry?.topics ?? []);
  const kept = before.filter((topic) => !request.remove.includes(topic));
  const judged = judge(world, kept, request.add, request.whole, isLater);
  if (judged === "list_too_large") return judged;
  const touched = new Set([...request.saved, ...request.remove, ...judged.taken]);
  const list = writeList(stores, {
    logId: log.id,
    listId: request.start ? `list-${log.last + 1}-${log.id}` : (entry?.listId ?? "list"),
    topics: judged.taken,
    context,
    takenOff: new Map([...(entry?.takenOff ?? [])].filter(([topic]) => !touched.has(topic))),
    isEnded: false,
    writtenAt: now,
  });
  if (request.start) records.wantsSignIn = false;
  const { later, refused } = judged;
  return {
    status: "stored",
    list: listText(world, list),
    added: [],
    refused,
    ...(later.length === 0
      ? {}
      : { later: { topics: later, retry_after_ms: world.later_wait * 1_000 } }),
  };
}

/** Only the end that names the present list ends it, and each one is answered alike. */
export function endList(
  stores: Stores,
  { list_id }: SessionListEnd,
  now: number
): SessionListResult {
  const entry = listInForce(stores);
  if (entry?.listId === list_id) {
    writeList(stores, { ...entry, topics: [], isEnded: true, writtenAt: now });
  }
  return { status: "ended" };
}

/** Another program of the session signs in, or changes the list that stands. */
export function changeByOther(
  stores: Stores,
  follow: readonly string[],
  unfollow: readonly string[],
  context: string,
  now: number
): void {
  const entry = listInForce(stores);
  const topics = (entry?.topics ?? []).filter((topic) => !unfollow.includes(topic));
  const touched = [...follow, ...unfollow];
  writeList(stores, {
    logId: stores.log.id,
    listId: entry?.listId ?? `list-other-${stores.log.last + 1}`,
    topics: [...new Set([...topics, ...follow])],
    context,
    takenOff: new Map([...(entry?.takenOff ?? [])].filter(([topic]) => !touched.includes(topic))),
    isEnded: false,
    writtenAt: now,
  });
}

export function takeOff(stores: Stores, topic: string, now: number): void {
  const entry = listInForce(stores);
  if (entry === undefined) return;
  writeList(stores, {
    ...entry,
    topics: entry.topics.filter((other) => other !== topic),
    takenOff: new Map([...entry.takenOff, [topic, "private_project"]]),
    writtenAt: now,
  });
}
