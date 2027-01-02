import type { SessionListResult } from "@legion/contracts/envoy-native";
import type { ListCall, ListDebts } from "./follows";
import { canGo, overtaken, type Pace } from "./session-waits";

type Step = "sign-in" | "whole" | "whole-again" | "changed" | "after-whole" | "saved" | "again";

/** @internal The lists that follow one another because of the answers alone. Each step goes at once one time (`gone`), and every
 * further list waits longer each time (`tries`). `rested` is the step of a list that has just waited: one for another step may
 * follow it at once. `answered` is missing while the newest list has no answer that counts, since its own pause holds it then. */
export interface ListRow {
  readonly gone: ReadonlySet<Step>;
  readonly tries: number;
  readonly answered?:
    | (Pick<ListCall, "whole"> & Pick<SessionListResult, "status"> & { readonly isSignIn: boolean })
    | undefined;
  /** @internal The sign-in that something else than the answer to a list has begun, until its answer. Once it is `stored` the row
   * stands as it did before. */
  readonly ownStart?: number | undefined;
  /** @internal A list without a sign-in has heard `changed`, and none has gone since. A question has nothing to repeat. */
  readonly owesRepeat?: boolean;
  readonly pace?: Pace;
  readonly rested?: Step;
  /** @internal The changes of the lists that have had an answer, but for those of a list that was too long, and the ones that the
   * host has named for a whole list. */
  readonly tried: ReadonlySet<string>;
  /** @internal The topics in `saved` of a list that was too long, until a shorter one has named them. */
  readonly parts: ReadonlySet<string>;
}

const OF_A_CHANGE: readonly Step[] = ["changed", "after-whole"];

export const NO_LIST_ROW: ListRow = {
  gone: new Set(["again"]),
  tries: 0,
  tried: new Set(),
  parts: new Set(),
};

const isSignIn = ({ changes, debts, notices, start }: ListCall): boolean =>
  start ||
  ((debts.rights !== undefined || debts.fresh !== undefined) &&
    changes.length + notices.size === 0);

function stepOf({ gone, answered, owesRepeat }: ListRow, call: ListCall): Step {
  const { changes, notices, whole } = call;
  if (whole) return gone.has("whole") ? "whole-again" : "whole";
  if (isSignIn(call) && !(answered?.isSignIn && answered.status === "changed")) return "sign-in";
  if (answered?.status === "changed") return "changed";
  if (gone.has("whole") && changes.length > 0) return "after-whole";
  if (owesRepeat && !gone.has("changed")) return "changed";
  return notices.size > 0 ? "saved" : "again";
}

const isOwn = ({ parts, tried }: ListRow, { changes, notices, whole }: ListCall): boolean =>
  !whole &&
  (changes.some(({ id, until }) => until !== undefined || !tried.has(id)) ||
    [...notices.keys()].some((topic) => parts.has(topic)));

const isOfOwnStart = ({ ownStart }: ListRow, { debts }: ListCall): boolean =>
  ownStart !== undefined && debts.start === ownStart;

/** @internal A list that only asks for the list that a heartbeat has named. */
export const isQuestion = ({ changes, debts, notices, replaces }: ListCall): boolean =>
  debts.start === undefined &&
  debts.rights === undefined &&
  debts.fresh === undefined &&
  changes.length === 0 &&
  notices.size === 0 &&
  replaces === undefined;

/** @internal A list that only names replaced sessions once more. The service has named its time, so it belongs to no row. */
const isOfNames = ({ changes, notices, replaces, start }: ListCall): boolean =>
  !start && changes.length === 0 && notices.size === 0 && replaces !== undefined;

/** @internal The pause that holds this list back, if one does. A question follows on a heartbeat and on no answer. */
export function rowPause(row: ListRow, call: ListCall): Pace | undefined {
  const { answered, gone, pace, rested } = row;
  if (answered === undefined || isQuestion(call) || isOwn(row, call)) return undefined;
  if (isOfOwnStart(row, call) || isOfNames(call)) return undefined;
  const step = stepOf(row, call);
  return !gone.has(step) || (rested !== undefined && rested !== step) ? undefined : pace;
}

/** @internal A heartbeat, a live copy or a read has begun a sign-in. */
export const withOwnStart = (row: ListRow, before: ListDebts, { start }: ListDebts): ListRow =>
  start === undefined || start === before.start ? row : { ...row, ownStart: start };

/** @internal A list that no answer has asked for takes no step: the first one, a retry without an answer, and one with a new change.
 * A whole list that the row's own `no_list` asks for as well takes its step, also where a read has begun it.
 * What follows on the first answers to a new change may go at once again. */
export function rowSent(row: ListRow, call: ListCall, now: number): ListRow {
  if (isOfNames(call)) return row;
  if (isOfOwnStart(row, call))
    return call.whole && row.answered?.status === "no_list"
      ? { ...row, gone: new Set([...row.gone, "whole" as const]) }
      : row;
  const { answered, pace: _pace, owesRepeat = false, ...kept } = row;
  const rest = { ...kept, owesRepeat: owesRepeat && isSignIn(call) };
  const { rested, ...unrested } = rest;
  const parts = new Set([...row.parts].filter((topic) => !call.notices.has(topic)));
  const saved: readonly Step[] = call.notices.size > 0 ? ["saved"] : [];
  const gone = new Set([...row.gone, ...saved]);
  if (answered === undefined) return { ...rest, parts, gone };
  if (isOwn(row, call)) {
    for (const step of OF_A_CHANGE) gone.delete(step);
    return { ...rest, parts, gone };
  }
  const step = stepOf(row, call);
  const held = rowPause(row, call);
  const hasWaited = held !== undefined && canGo(held, now);
  return {
    ...unrested,
    parts,
    gone: gone.add(step),
    tries: row.tries + (hasWaited ? 1 : 0),
    ...(hasWaited ? { rested: step } : {}),
  };
}

export const rowTried = (row: ListRow, changes: readonly { readonly id: string }[]): ListRow => ({
  ...row,
  tried: new Set([...row.tried, ...changes.map(({ id }) => id)]),
});

export function rowAnswered(
  row: ListRow,
  list: ListCall,
  result: SessionListResult,
  { now, random }: { readonly now: number; readonly random: () => number }
): ListRow {
  if (isOfNames(list)) return row;
  const isFirst = isSignIn(list);
  const { ownStart, ...rest } = row;
  if (isOfOwnStart(row, list) && result.status === "stored") return rest;
  return {
    ...rowTried(rest, list.changes),
    answered: { isSignIn: isFirst, whole: list.whole, status: result.status },
    owesRepeat: row.owesRepeat || (!isFirst && !isQuestion(list) && result.status === "changed"),
    pace: overtaken({}, row.tries + 2, now, random),
  };
}

export const rowTooLarge = (row: ListRow, { changes, notices }: ListCall): ListRow => ({
  ...row,
  tried: new Set([...row.tried].filter((id) => !changes.some((word) => word.id === id))),
  parts: new Set([...row.parts, ...notices.keys()]),
});
