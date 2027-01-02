import type { SessionListResult } from "@legion/contracts/envoy-native";
import type { Facts } from "./facts";
import { pauseOf } from "./receipts";
import type { Moment } from "./removals";
import type { ListRequest } from "./types";

type Change = Exclude<ListRequest, { readonly end: true }>;

/** @internal The answered lists in a row that called removals saved. `through` is the newest save that one of them
 * named, `said` the save of each topic that a `stored` one has named, and `at` when the last answer came. `isForeign`
 * holds while the newest answered list stands under other rights than the session's: the next one has to state these
 * too. `isFree` lets the next list go at once: it repeats the first `changed` of the row, or follows on a list that has
 * waited. */
export interface Confirming {
  readonly tries: number;
  readonly through: number;
  readonly said: ReadonlyMap<string, number>;
  readonly at: number;
  readonly link: number;
  readonly isForeign: boolean;
  readonly hasChanged: boolean;
  readonly isFree: boolean;
  readonly repeats: ReadonlyMap<string, Repeat>;
}

/** @internal How many `stored` lists have said a removal since it was last owed, and when the last of them was answered. */
interface Repeat {
  readonly tries: number;
  readonly at: number;
  readonly link: number;
}

export const NOT_CONFIRMING: Confirming = {
  tries: 0,
  through: 0,
  said: new Map(),
  at: 0,
  link: 0,
  isForeign: false,
  hasChanged: false,
  isFree: false,
  repeats: new Map(),
};

const newestSaved = (
  { removals: { words } }: Pick<Facts, "removals">,
  { saved }: Change,
  saves = Infinity
): number =>
  saved
    .map((topic) => words.get(topic)?.savedAt ?? 0)
    .filter((savedAt) => savedAt <= saves)
    .reduce((newest, savedAt) => Math.max(newest, savedAt), 0);

/** @internal Whether the list says once more what a `stored` one has said, since the removal has outlived that answer.
 * Another answer takes nothing in, so what its call has said has to go again. */
export const saysAgain = (
  { confirming: { said }, removals: { words } }: Pick<Facts, "confirming" | "removals">,
  saved: Iterable<string>
): boolean =>
  [...saved].some((topic) => said.has(topic) && said.get(topic) === words.get(topic)?.savedAt);

function repeatsAfter(
  { confirming: { repeats }, link, removals: { words } }: Facts,
  { saved }: Change,
  now: number
): Confirming["repeats"] {
  const next = new Map(repeats);
  for (const topic of saved) {
    const isOwed = words.get(topic)?.isOwed ?? true;
    next.set(topic, { tries: isOwed ? 1 : (repeats.get(topic)?.tries ?? 0) + 1, at: now, link });
  }
  return next;
}

/** @internal Until when a removal waits that a list has said and that no answer has named since. */
export const repeatUntil = (
  {
    confirming: { repeats },
    link,
    removals: { words },
  }: Pick<Facts, "confirming" | "link" | "removals">,
  topic: string
): number => {
  const said = repeats.get(topic);
  return said === undefined || said.link !== link || words.get(topic)?.isOwed !== false
    ? -Infinity
    : said.at + pauseOf(said);
};

/** @internal The parts of a long list count once, and so do the tries of one. */
export function confirmingAfter(
  facts: Facts,
  request: Change,
  result: SessionListResult,
  { saves }: Moment,
  {
    isUnderOwn,
    now,
    sentAt,
  }: { readonly isUnderOwn: boolean; readonly now: number; readonly sentAt: number }
): Confirming {
  const { link } = facts;
  const { at, hasChanged, tries } = facts.confirming;
  const isForeign = result.status === "no_list" ? facts.confirming.isForeign : !isUnderOwn;
  const isChanged = result.status === "changed";
  const repeats =
    result.status === "stored" ? repeatsAfter(facts, request, now) : facts.confirming.repeats;
  const confirming = {
    ...facts.confirming,
    isForeign,
    hasChanged: hasChanged || isChanged,
    isFree: (isChanged && !hasChanged) || (tries > 0 && sentAt >= at + pauseOf({ tries })),
    repeats,
  };
  const through = Math.max(confirming.through, newestSaved(facts, request, saves));
  const isAgain = saysAgain(facts, request.saved);
  const said = new Map(confirming.said);
  for (const topic of request.saved) {
    const savedAt = facts.removals.words.get(topic)?.savedAt;
    if (result.status !== "stored") said.delete(topic);
    else if (savedAt !== undefined && savedAt <= saves) said.set(topic, savedAt);
  }
  if (result.status === "stored" && result.list.taken_off.size + result.added.length === 0)
    return { ...NOT_CONFIRMING, through, repeats };
  return through > confirming.through || isAgain
    ? { ...confirming, tries: tries + 1, through, said, at: now, link }
    : { ...confirming, said };
}

/** @internal A list that goes for removals alone waits longer each time that its answer names one more or leaves one
 * standing. While no `stored` stands under the present rights the list goes for these too, since the reads wait for
 * it. */
export function confirmingFaults(facts: Facts, request: Change, now: number): readonly string[] {
  const { at, isForeign, isFree, link, through, tries } = facts.confirming;
  const { add, remove, start, whole } = request;
  const isAlone =
    !start &&
    !whole &&
    !isForeign &&
    facts.storedList?.rights === facts.rights &&
    add.length + remove.length === 0 &&
    facts.otherNamedAt === undefined;
  const isInRow =
    link === facts.link &&
    (newestSaved(facts, request) > through || saysAgain(facts, request.saved)) &&
    now < at + pauseOf({ tries });
  const isRepeat =
    request.saved.length > 0 && request.saved.every((topic) => now < repeatUntil(facts, topic));
  return isAlone && !isFree && (isInRow || isRepeat)
    ? ["calls: a list that only calls removals saved goes again before its pause"]
    : [];
}
