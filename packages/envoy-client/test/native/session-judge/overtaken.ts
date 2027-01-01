import type { SessionListResult } from "@legion/contracts/envoy-native";
import type { Facts } from "./facts";
import type { Host } from "./host";
import type { Seen } from "./judge";
import { restoredTopics, startOwed } from "./restoration";
import type { ListRequest } from "./types";
import { longestUntil } from "./waits";

const PAUSES_MS = [5_000, 10_000, 20_000, 30_000];
const MOST_LATE = 1.25;
const LEAST_IN_ROW = 3;

/** @internal */
export const LATE =
  "calls: a list that another program has overtaken again goes later than its pause";

/** @internal How many tries in a row have heard the same, and since when the next one waits. `least` counts from the last moment in
 * which no list was wanted. One in which the host is asked, or in which a save that waits brings something to send, may end the
 * row or not. A new connection ends no such pause, but may let one try go before it: `isOnce` holds until that one has gone. */
export interface Row {
  readonly tries: number;
  readonly least: number;
  readonly since: number | undefined;
  readonly isOnce: boolean;
}

/** @internal The answered lists of one row, whatever each answer was, and how many of them have gone so late that a pause can have
 * held them. No pause holds a list that is not whole and names a topic that none of the row has `asked` for, so its delay has another
 * cause. Only an answer that leaves no list to send, and nothing to save but its own list, ends the row. `since` is the last answer. */
export interface ListsInRow {
  readonly asked: ReadonlySet<string>;
  readonly answers: number;
  readonly rests: number;
  readonly since: number | undefined;
}

/** @internal The tries that have heard `changed`, and those that have heard `no_list`, whose pauses begin when the whole list after it
 * is stored: `isUnstored` holds from such a `no_list` until then. A change that is not among the `known` ones was made since, and may take what waits with it at once. `isFree` says
 * that at the last rest only these pauses held the list. */
export interface Overtaken {
  readonly changed: Row;
  readonly lost: Row;
  readonly isUnstored: boolean;
  readonly known: ReadonlySet<string>;
  readonly isFree: boolean;
  readonly inRow: ListsInRow;
}

const NO_ROW: Row = { tries: 0, least: 0, since: undefined, isOnce: false };

/** @internal */
export const NOT_OVERTAKEN: Overtaken = {
  changed: NO_ROW,
  lost: NO_ROW,
  isUnstored: false,
  known: new Set(),
  isFree: false,
  inRow: { asked: new Set(), answers: 0, rests: 0, since: undefined },
};

const pauseOf = (tries: number): number =>
  tries < 2 ? 0 : (PAUSES_MS[Math.min(tries - 1, PAUSES_MS.length) - 1] ?? 0);

const rowPauseOf = (rests: number): number => PAUSES_MS[Math.min(rests, PAUSES_MS.length - 1)] ?? 0;

const waits = ({ since }: Row, now: number, ms: number): boolean =>
  since !== undefined && now < since + ms;

const hasToWait = (row: Row, now: number): boolean =>
  !row.isOnce && waits(row, now, pauseOf(row.least));

type Answered = Exclude<ListRequest, { readonly end: true }>;

const isWhole = (request: ListRequest): boolean => !("end" in request) && request.whole;

const topicsOf = (request: ListRequest): readonly string[] =>
  "end" in request ? [] : [...request.add, ...request.remove];

const isChange = (request: ListRequest): boolean =>
  !isWhole(request) && topicsOf(request).length > 0;

const isQuestion = ({ add, remove, saved, start, whole }: Answered): boolean =>
  !start && !whole && add.length + remove.length + saved.length === 0;

/** @internal What this list breaks of the pauses. */
export function pauseFaults(
  facts: Facts,
  request: ListRequest,
  { host, now }: Pick<Seen, "host" | "now">
): readonly string[] {
  const { changed, isFree, known, lost } = facts.overtaken;
  const faults: string[] = [];
  if (hasToWait(changed, now))
    faults.push("calls: a list that another program has overtaken again goes before its pause");
  if (isChange(request) && hasToWait(lost, now) && host.changes.every(({ id }) => known.has(id)))
    faults.push("calls: a change that has found no list again goes before its pause");
  if (isFree && isOver(facts, now)) faults.push(LATE);
  return faults;
}

/** @internal The first one goes at once, but where something else has held it for as long as a pause, it may count as one that has
 * waited. */
const waited = ({ since, tries }: Row, now: number): number =>
  tries === 1 && since !== undefined && now >= since + pauseOf(2) ? 2 : tries;

/** @internal A list that is refused as too long has had an answer as well. */
export const answeredRow = ({ inRow, ...rest }: Overtaken, now: number): Overtaken => ({
  ...rest,
  inRow: { ...inRow, answers: inRow.answers + 1, since: now },
});

const sentInRow = (row: ListsInRow, request: ListRequest, now: number): ListsInRow => {
  const topics = topicsOf(request);
  const isNew = !isWhole(request) && topics.some((topic) => !row.asked.has(topic));
  const isLate = row.since !== undefined && now >= row.since + rowPauseOf(0);
  return {
    ...row,
    asked: new Set([...row.asked, ...topics]),
    rests: isLate && !isNew ? row.rests + 1 : row.rests,
    since: undefined,
  };
};

/** @internal What the host names for a whole list counts as asked for, also where no whole list goes out after it. */
export const namedRow = ({ inRow, ...rest }: Overtaken, { changes }: Host): Overtaken => ({
  ...rest,
  inRow: { ...inRow, asked: new Set([...inRow.asked, ...changes.map(({ topic }) => topic)]) },
});

/** @internal No pause of these lists runs any more once one has gone out. One that carries no change may leave the pause of the change. */
export const sentRow = (
  { changed, inRow, lost, ...rest }: Overtaken,
  request: ListRequest,
  now: number
): Overtaken => ({
  ...rest,
  inRow: sentInRow(inRow, request, now),
  changed: { ...changed, tries: waited(changed, now), since: undefined, isOnce: false },
  lost: isChange(request)
    ? { ...lost, since: undefined, isOnce: false }
    : { ...lost, isOnce: lost.isOnce || lost.since !== undefined },
});

const connectedRow = (row: Row): Row => ({ ...row, isOnce: row.tries > 0 });

/** @internal */
export const connectedRows = ({ changed, lost, ...rest }: Overtaken): Overtaken => ({
  ...rest,
  changed: connectedRow(changed),
  lost: connectedRow(lost),
});

const mayWaitInRow = ({ answers, rests, since }: ListsInRow, now: number): boolean =>
  answers >= LEAST_IN_ROW && since !== undefined && now < since + rowPauseOf(rests) * MOST_LATE;

/** @internal A sign-in for new rights may wait for such a pause too, since the new connection need not end it. The first answer of
 * each kind lets its list go at once, and after that the pause may grow with both kinds, which one row of lists can join. From the
 * third answer of a row on, the next list may have to wait, whatever the answers were. */
export const mayWait = ({ overtaken: { changed, inRow, lost } }: Facts, now: number): boolean =>
  mayWaitInRow(inRow, now) ||
  [changed, lost].some((row) =>
    waits(row, now, row.tries < 2 ? 0 : pauseOf(changed.tries + lost.tries) * MOST_LATE)
  );

function isOver(facts: Facts, now: number): boolean {
  const since = facts.overtaken.changed.since ?? facts.overtaken.lost.since;
  return since !== undefined && now > since && !mayWait(facts, now);
}

function isFree(facts: Facts, { host, now }: Seen): boolean {
  const { bad, deferred, listObservations, overtaken, question, refusals, removals, waitingList } =
    facts;
  const wait = facts.waits.get("list");
  const isWished = host.changes.some(
    ({ id, topic }) =>
      !refusals.settled.has(id) &&
      (deferred.get(topic)?.until ?? 0) <= now &&
      !removals.due.some((one) => one.topic === topic)
  );
  return (
    facts.ending === undefined &&
    Math.max(overtaken.changed.tries, overtaken.lost.tries) > 0 &&
    question !== "open" &&
    waitingList === undefined &&
    !bad.has("list") &&
    (wait === undefined || longestUntil(wait) <= now) &&
    !isListOut(facts) &&
    !listObservations.some((one) => restoredTopics(one).length > 0) &&
    (startOwed(facts) || isWished)
  );
}

const isListOut = ({ open }: Facts): boolean =>
  [...open.values()].some(({ request }) => request.verb === "list");

const next = (row: Row, since?: number): Row => ({
  tries: row.tries + 1,
  least: row.least + 1,
  since,
  isOnce: false,
});

/** @internal After this answer to a list. Only a `stored` that has carried a change ends the rows, or one after which none is left,
 * and what it puts into `later` is left: a
 * sign-in between two tries begins no pauses anew. A question that hears `changed` may count in the row of what is sent after
 * it, or not, and what goes after it need not wait. A whole list can name what waits as well, and may count as such then. A
 * sign-in that is stored though no list was lost since the last one begins the pause of the change anew, or not. Nor need one
 * after a list that another call has lost. */
export function rowsAfter(
  { noList, overtaken, refusals, rights, storedList }: Facts,
  request: Answered,
  answer: SessionListResult,
  { host, now }: Pick<Seen, "host" | "now">
): Overtaken {
  const { add, start, whole } = request;
  const { status } = answer;
  const { changed, lost } = overtaken;
  const { inRow } = answeredRow(overtaken, now);
  const rows = {
    ...overtaken,
    inRow,
    changed: { ...changed, since: undefined },
    isFree: false,
  };
  if (status === "changed") {
    const row = next(changed, now);
    return {
      ...rows,
      changed:
        isQuestion(request) && storedList?.rights === rights
          ? { ...row, least: changed.least, isOnce: true }
          : row,
    };
  }
  if (status === "no_list") {
    if (start) return rows;
    const known = new Set(host.changes.map(({ id }) => id));
    const row = next(lost);
    const isUnstored = isChange(request) || overtaken.isUnstored;
    return {
      ...rows,
      lost: isChange(request) ? row : { ...row, least: lost.least },
      isUnstored,
      known,
    };
  }
  if (status !== "stored") return rows;
  const waiting = host.changes.filter(({ id }) => !refusals.settled.has(id));
  const isLeft = waiting.length > 0 || (status === "stored" && answer.later !== undefined);
  if (!isLeft || isChange(request)) return { ...NOT_OVERTAKEN, inRow };
  const isRecovery = (noList ?? 0) > (storedList?.call ?? 0);
  const isCarried =
    whole && waiting.some(({ kind, topic }) => (kind === "follow") === add.includes(topic));
  return {
    ...rows,
    changed: whole ? { ...rows.changed, least: 0 } : rows.changed,
    isUnstored: false,
    lost: {
      ...lost,
      least: isRecovery && !isCarried && waiting.length > 0 ? lost.least : 0,
      since: start && lost.tries > 0 ? now : lost.since,
      isOnce: lost.isOnce || !overtaken.isUnstored,
    },
  };
}

const hasListToSend = (facts: Facts, { host }: Pick<Seen, "host">): boolean =>
  startOwed(facts) ||
  facts.slept.isLost ||
  host.changes.some(({ id }) => !facts.refusals.settled.has(id)) ||
  isListOut(facts) ||
  [...facts.removals.words.values()].some(({ isOwed }) => isOwed);

const isHeldBack = ({ listObservations, question, removals, waitingList }: Facts): boolean =>
  question === "open" ||
  waitingList !== undefined ||
  removals.due.length > 0 ||
  listObservations.some((one) => restoredTopics(one).length > 0);

/** @internal An answer after which nothing is left to send, but for what a save still has to bring, may end the row, however soon that
 * save comes. */
export function mayEndRow(before: Facts, facts: Facts, seen: Pick<Seen, "host">): Facts {
  if (hasListToSend(facts, seen)) return facts;
  const { expected, overtaken } = facts;
  const isOfList = overtaken.inRow.answers > before.overtaken.inRow.answers;
  const isUnsaved = expected.length > 1 || expected.some(({ gap }) => gap !== undefined);
  const inRow =
    isOfList && !isHeldBack(facts) && !isUnsaved ? NOT_OVERTAKEN.inRow : overtaken.inRow;
  return { ...facts, overtaken: { ...mayHaveEnded(overtaken), inRow } };
}

const mayHaveEnded = ({ changed, lost, ...rest }: Overtaken): Overtaken => ({
  ...rest,
  changed: { ...changed, least: 0 },
  lost: { ...lost, least: 0 },
});

/** @internal A moment in which no list is wanted ends the row. */
export function restsFrom(facts: Facts, seen: Seen): Facts {
  const { overtaken } = facts;
  if (hasListToSend(facts, seen))
    return { ...facts, overtaken: { ...overtaken, isFree: isFree(facts, seen) } };
  return {
    ...facts,
    overtaken: isHeldBack(facts)
      ? { ...mayHaveEnded(overtaken), isFree: false }
      : { ...NOT_OVERTAKEN, inRow: overtaken.inRow },
  };
}

export const overtakenDemands = (facts: Facts, seen: Seen): readonly string[] =>
  isOver(facts, seen.now) && isFree(facts, seen) ? [LATE] : [];
