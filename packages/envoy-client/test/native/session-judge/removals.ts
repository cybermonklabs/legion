import type { SessionList } from "@legion/contracts/envoy-native";
import { ELSEWHERE, type Host, newestOf } from "./host";
import type { ListAt, ListRequest, SessionNews } from "./types";

/** @internal What had come when a call or a heartbeat went out: the list answers that count, and the saves of the host. */
export interface Moment {
  readonly answers: number;
  readonly saves: number;
}

/** @internal One removal of a topic by the service, from the answer that named it to the save that tells it. Its list is the
 * newest one that has named it. */
export interface Removal {
  readonly id: number;
  readonly topic: string;
  readonly reason: string;
  readonly logId: string;
  readonly listSeq: bigint | null;
  readonly savedAt?: number;
}

/** @internal `told` is what counts as told, `due` what no save has told yet, and `words` what the next list calls `saved`,
 * each with the number of the save that told it. */
export interface Removals {
  readonly count: number;
  readonly told: ReadonlyMap<string, Removal>;
  readonly due: readonly Removal[];
  readonly words: ReadonlyMap<string, number>;
}

export const NO_REMOVALS: Removals = {
  count: 0,
  told: new Map(),
  due: [],
  words: new Map(),
};

/** @internal An answer with the topics that the service took off. It ends the word `saved` only of a notice that the host had
 * saved before the call went out. `added` is what a stored try added itself, and `open` what a list that is still out adds: the
 * answer to that one decides. */
export interface Naming {
  readonly takenOff: SessionList["taken_off"];
  readonly at: { readonly log_id: string; readonly list_seq: bigint | null };
  readonly sent: Moment;
  readonly list?: SessionList;
  readonly added?: readonly string[];
  readonly open?: ReadonlySet<string>;
}

export function hears(
  removals: Removals,
  { takenOff, at, sent, list, added = [], open = new Set() }: Naming
): Removals {
  const named = new Set([...takenOff.values()].flat());
  const isNewer = ({ logId, listSeq }: Removal) =>
    list !== undefined && list.log_id === logId && listSeq !== null && list.list_seq > listSeq;
  const told = new Map(
    [...removals.told].filter(
      ([topic, removal]) =>
        named.has(topic) ||
        !(
          (removal.savedAt !== undefined && sent.saves >= removal.savedAt) ||
          added.includes(topic) ||
          (list?.topics.includes(topic) && isNewer(removal))
        )
    )
  );
  const due = [...removals.due];
  const words = new Map(
    [...removals.words].filter(
      ([topic, savedAt]) => told.has(topic) || (sent.saves < savedAt && !added.includes(topic))
    )
  );
  let { count } = removals;
  for (const [reason, topics] of takenOff)
    for (const topic of topics) {
      const known = told.get(topic);
      if (known !== undefined && at.list_seq !== null) {
        const isLater = known.logId !== at.log_id || (known.listSeq ?? -1n) < at.list_seq;
        if (isLater) told.set(topic, { ...known, logId: at.log_id, listSeq: at.list_seq });
      }
      if (known !== undefined || open.has(topic)) continue;
      count += 1;
      const removal = { id: count, topic, reason, logId: at.log_id, listSeq: at.list_seq };
      told.set(topic, removal);
      due.push(removal);
    }
  return { count, told, due, words };
}

/** @internal The removals and the words that had been saved when a call went out: an answer to it that does not name their topics
 * ends them. */
export const savedSince = ({ told, words }: Removals, { saves }: Moment): readonly unknown[] => [
  [...told].flatMap(([topic, { savedAt }]) =>
    savedAt !== undefined && saves >= savedAt ? [topic] : []
  ),
  [...words].flatMap(([topic, savedAt]) => (saves >= savedAt ? [topic] : [])).sort(),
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
    words.set(topic, saves);
  }
  return { removals: { ...removals, told, due, words }, faults };
}

/** @internal The topics of the list as the host has to save them. */
export const leftIn = ({ told }: Removals, { topics }: SessionList): readonly string[] =>
  topics.filter((topic) => !told.has(topic));

export function requestFaults(
  { due, words }: Removals,
  request: ListRequest,
  host: Host
): readonly string[] {
  if ("end" in request) return [];
  const faults: string[] = [];
  const saved = new Set(request.saved);
  if ([...saved].some((topic) => !words.has(topic)))
    faults.push("removals: a list calls a topic saved whose removal the host has not saved");
  if ([...words.keys()].some((topic) => !saved.has(topic)))
    faults.push("removals: a list does not say that the host has saved a removal");
  if (request.whole) return faults;
  if (request.add.some((topic) => due.some((one) => one.topic === topic)))
    faults.push("removals: a follow goes out before the host has saved the removal of its topic");
  const waits = newestOf(host.changes);
  if (request.add.some((topic) => waits.get(topic) !== "follow" && !host.topics.includes(topic)))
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
}

export function savedListFaults(
  expected: readonly Expected[],
  { list }: SessionNews
): { readonly expected: readonly Expected[]; readonly faults: readonly string[] } {
  if (list === undefined) return { expected, faults: [] };
  const isOfList = ({ logId, listSeq }: Expected) =>
    logId === list.at.logId && listSeq === list.at.listSeq;
  const at = expected.findIndex(
    (one) => isOfList(one) && one.topics.join("\n") === list.topics.join("\n")
  );
  return {
    expected: at === -1 ? expected.filter((one) => !isOfList(one)) : expected.slice(at + 1),
    faults:
      at === -1
        ? ["removals: the saved list is not that of an answer less the topics taken off"]
        : [],
  };
}
