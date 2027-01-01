import type { SessionList } from "@legion/contracts/envoy-native";
import type { AnswerGap } from "./answer-gaps";
import { type Deferred, isDeferred } from "./deferral";
import { ELSEWHERE, type Host, newestOf } from "./host";
import { isAt, type ListAt, type ListRequest, type SessionNews } from "./types";

/** @internal What had come when a call or a heartbeat went out: the list answers that count, the saves of the host, the removals,
 * and the pages that have named a wait. */
export interface Moment {
  readonly answers: number;
  readonly saves: number;
  readonly removals: number;
  readonly waits: number;
}

/** @internal One removal of a topic by the service, from the answer that named it to the save that tells it. Its list is the
 * newest one that has named it, and `namedAt` counts the last answer that has. */
export interface Removal {
  readonly id: number;
  readonly namedAt: number;
  readonly topic: string;
  readonly reason: string;
  readonly logId: string;
  readonly listSeq: bigint | null;
  readonly savedAt?: number;
}

/** @internal The number of the save that told a removal. Once an answer from after that no longer names the removal, a list may
 * still call it `saved`, and need not. The same holds where a `stored` still names what its own call has called saved, or where
 * another list than the stored one has named it last. It is owed again once a heartbeat or another list names it. */
export interface Word {
  readonly savedAt: number;
  readonly isOwed: boolean;
}

/** @internal `count` is how many times answers have named a removal, `told` is what counts as told, `due` what no save has told
 * yet, and `words` what the next list calls `saved`. */
export interface Removals {
  readonly count: number;
  readonly told: ReadonlyMap<string, Removal>;
  readonly due: readonly Removal[];
  readonly words: ReadonlyMap<string, Word>;
}

export const NO_REMOVALS: Removals = {
  count: 0,
  told: new Map(),
  due: [],
  words: new Map(),
};

/** @internal An answer with the topics that the service took off. `added` is what a stored try added itself, `saved` what it
 * called saved, and `open` what a list that is still out adds: the answer to that one decides, and what a heartbeat says of
 * such a topic leaves no trace. */
export interface Naming {
  readonly takenOff: SessionList["taken_off"];
  readonly at: { readonly log_id: string; readonly list_seq: bigint | null };
  readonly sent: Moment;
  readonly list?: SessionList;
  readonly added?: readonly string[];
  readonly saved?: readonly string[];
  readonly open?: ReadonlySet<string>;
}

/** @internal A list that has the topic again ends a removal only where it is newer: by its number in the same log, or since its call
 * went out after the last answer that named the removal had come. */
export function hears(
  removals: Removals,
  { takenOff, at, sent, list, added = [], saved = [], open = new Set() }: Naming
): Removals {
  const named = new Set([...takenOff.values()].flat());
  const isNewer = ({ namedAt, logId, listSeq }: Removal) =>
    namedAt <= sent.removals ||
    (list?.log_id === logId && listSeq !== null && list.list_seq > listSeq);
  const isEnded = (topic: string, removal: Removal) =>
    list?.topics.includes(topic)
      ? isNewer(removal)
      : removal.savedAt !== undefined && sent.saves >= removal.savedAt;
  const told = new Map(
    [...removals.told].filter(
      ([topic, removal]) => named.has(topic) || !(added.includes(topic) || isEnded(topic, removal))
    )
  );
  const due = [...removals.due];
  const isOfOther = (topic: string) => {
    const { logId, listSeq } = told.get(topic) ?? { logId: at.log_id, listSeq: at.list_seq };
    return logId !== at.log_id || listSeq !== at.list_seq;
  };
  const words = new Map(
    [...removals.words].flatMap(([topic, word]) => {
      const isBefore = sent.saves < word.savedAt;
      if (saved.includes(topic) && !isBefore)
        return named.has(topic) || isOfOther(topic) ? [[topic, { ...word, isOwed: false }]] : [];
      const isOwed = word.isOwed && (told.has(topic) || (isBefore && !added.includes(topic)));
      return [[topic, { ...word, isOwed }]];
    })
  );
  let { count } = removals;
  for (const [reason, topics] of takenOff)
    for (const topic of topics) {
      if (open.has(topic)) continue;
      const known = told.get(topic);
      count += 1;
      const from = { logId: at.log_id, listSeq: at.list_seq };
      if (known !== undefined) {
        const isLater =
          at.list_seq !== null &&
          (known.logId !== at.log_id || (known.listSeq ?? -1n) < at.list_seq);
        told.set(topic, { ...known, ...(isLater ? from : {}), namedAt: count });
        if (known.savedAt !== undefined && !saved.includes(topic))
          words.set(topic, { savedAt: known.savedAt, isOwed: true });
        continue;
      }
      const removal = { id: count, namedAt: count, topic, reason, ...from };
      told.set(topic, removal);
      words.delete(topic);
      due.push(removal);
    }
  return { count, told, due, words };
}

/** @internal The removals and the words that had been saved, or heard, when a call went out: an answer to it can end them. */
export const savedSince = (
  { told, words }: Removals,
  { removals, saves }: Moment
): readonly unknown[] => [
  [...told].flatMap(([topic, { namedAt }]) => (namedAt <= removals ? [topic] : [])),
  [...told].flatMap(([topic, { savedAt }]) =>
    savedAt !== undefined && saves >= savedAt ? [topic] : []
  ),
  [...words].flatMap(([topic, { savedAt }]) => (saves >= savedAt ? [topic] : [])).sort(),
];

/** @internal The save that is number `saves` has told these removals. */
export function tells(
  removals: Removals,
  { takenOff }: SessionNews,
  saves: number
): { readonly removals: Removals; readonly faults: readonly string[] } {
  const faults: string[] = [];
  const told = new Map(removals.told);
  const words = new Map(removals.words);
  let { due } = removals;
  for (const { topic, reason } of takenOff) {
    if (reason === ELSEWHERE) continue;
    const removal = due.find((one) => one.topic === topic);
    if (removal === undefined) {
      faults.push(
        told.has(topic)
          ? "removals: the host hears twice that the service took a topic off"
          : "removals: the host hears of a removal that no answer that counts has named"
      );
      continue;
    }
    if (removal.reason !== reason)
      faults.push("removals: the host hears another reason than that of the service");
    due = due.filter((one) => one !== removal);
    const known = told.get(topic);
    if (known?.id !== removal.id) continue;
    told.set(topic, { ...known, savedAt: saves });
    words.set(topic, { savedAt: saves, isOwed: true });
  }
  return { removals: { ...removals, told, due, words }, faults };
}

/** @internal The topics of the list as the host has to save them. */
export const leftIn = ({ told }: Removals, { topics }: SessionList): readonly string[] =>
  topics.filter((topic) => !told.has(topic));

export function requestFaults(
  { due, words }: Removals,
  request: ListRequest,
  host: Host,
  deferred: Deferred
): readonly string[] {
  if ("end" in request) return [];
  const faults: string[] = [];
  const saved = new Set(request.saved);
  if ([...saved].some((topic) => !words.has(topic)))
    faults.push("removals: a list calls a topic saved whose removal the host has not saved");
  if ([...words].some(([topic, { isOwed }]) => isOwed && !saved.has(topic)))
    faults.push("removals: a list does not say that the host has saved a removal");
  if (request.whole) return faults;
  if (request.add.some((topic) => due.some((one) => one.topic === topic)))
    faults.push("removals: a follow goes out before the host has saved the removal of its topic");
  const waits = newestOf(host.changes);
  const isWanted = (topic: string) =>
    host.topics.includes(topic) || (!waits.has(topic) && isDeferred(deferred, topic));
  if (request.add.some((topic) => waits.get(topic) !== "follow" && !isWanted(topic)))
    faults.push("follows: a topic goes out that the host does not ask for");
  return faults;
}

/** @internal A list that an answer brought, as the host has to save it. */
export interface Expected extends ListAt {
  readonly topics: readonly string[];
  readonly changes: Host["changes"];
  /** @internal The topics that this answer put into `later`. */
  readonly later: readonly string[];
  /** @internal Its answer makes the library add the topics back that it lacks. */
  readonly isAddBack: boolean;
  readonly gap?: AnswerGap;
  /** @internal The topics that a save which waited when the answer came told as on again. */
  readonly promised: readonly string[];
}

export function savedListFaults(
  expected: readonly Expected[],
  { list }: SessionNews
): { readonly expected: readonly Expected[]; readonly faults: readonly string[] } {
  if (list === undefined) return { expected, faults: [] };
  const isOfList = (one: Expected) => isAt(one, list.at);
  const at = expected.findIndex(
    (one) =>
      isOfList(one) &&
      one.cameBy === list.at.cameBy &&
      one.topics.join("\n") === list.topics.join("\n")
  );
  return {
    expected: at === -1 ? expected.filter((one) => !isOfList(one)) : expected.slice(at + 1),
    faults:
      at === -1
        ? ["removals: the saved list is not that of an answer less the topics taken off"]
        : [],
  };
}
