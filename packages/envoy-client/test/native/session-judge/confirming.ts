import type { SessionListResult } from "@legion/contracts/envoy-native";
import type { Facts } from "./facts";
import { pauseOf } from "./receipts";
import type { Moment } from "./removals";
import type { ListRequest } from "./types";

type Change = Exclude<ListRequest, { readonly end: true }>;

/** @internal The answered lists in a row that called newer removals saved. `through` is the newest save that one of them named, and
 * `at` when the last answer came. `isForeign` holds while the newest answered list stands under other rights than the session's: the
 * next one has to state these too. */
export interface Confirming {
  readonly tries: number;
  readonly through: number;
  readonly at: number;
  readonly link: number;
  readonly isForeign: boolean;
}

export const NOT_CONFIRMING: Confirming = {
  tries: 0,
  through: 0,
  at: 0,
  link: 0,
  isForeign: false,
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

/** @internal The parts of a long list count once, and so do the tries of one. */
export function confirmingAfter(
  facts: Facts,
  request: Change,
  result: SessionListResult,
  { saves }: Moment,
  { isUnderOwn, now }: { readonly isUnderOwn: boolean; readonly now: number }
): Confirming {
  const { link } = facts;
  const isForeign = result.status === "no_list" ? facts.confirming.isForeign : !isUnderOwn;
  const confirming = { ...facts.confirming, isForeign };
  const through = Math.max(confirming.through, newestSaved(facts, request, saves));
  if (result.status === "stored" && result.list.taken_off.size + result.added.length === 0)
    return { ...NOT_CONFIRMING, through };
  return through > confirming.through
    ? { tries: confirming.tries + 1, through, at: now, link, isForeign }
    : confirming;
}

/** @internal A list that goes for newer removals alone waits longer each time that its answer names one more. While no `stored` stands under
 * the present rights the list goes for these too, since the reads wait for it. */
export function confirmingFaults(facts: Facts, request: Change, now: number): readonly string[] {
  const { at, isForeign, link, through, tries } = facts.confirming;
  const { add, remove, start, whole } = request;
  const isAlone =
    !start &&
    !whole &&
    !isForeign &&
    facts.storedList?.rights === facts.rights &&
    add.length + remove.length === 0 &&
    facts.otherNamedAt === undefined;
  return isAlone &&
    link === facts.link &&
    newestSaved(facts, request) > through &&
    now < at + pauseOf({ tries })
    ? ["calls: a list that only calls removals saved goes again before its pause"]
    : [];
}
