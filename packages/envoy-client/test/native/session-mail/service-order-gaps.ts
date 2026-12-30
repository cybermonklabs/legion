import type { SessionListBase, SessionMailPageGap } from "@legion/contracts/envoy-native";
import { SESSION } from "./bench";
import type { ServiceOrderEvent } from "./service-order-events";
import {
  counted,
  gapsIn,
  isBaseLost,
  listsIn,
  newer,
  RETAIN_MS,
  type Reader,
} from "./service-order-reader";
import type { Moment, StoredList } from "./types";

export type GapCredits = ReadonlySet<string>;

interface GapLook {
  readonly before: Moment;
  readonly after: Moment;
  readonly reader: Reader;
  readonly now: number;
  readonly base: SessionListBase | undefined;
  readonly isWhole: boolean;
}

const isSameEntry = (a: StoredList | undefined, b: StoredList) =>
  a?.write_id === b.write_id && a.log_seq === b.log_seq;
const nameOf = ({ list, write_id, log_seq }: StoredList) =>
  `list:${list.log_id}:${write_id}:${log_seq}`;

/** @internal The stores whose identity the session's record does not name yet, or the record itself, where only something else shows
 * that the session has been here. */
function newStores({ log, records, mailboxes, fanout }: Moment, now: number, isKnown: boolean) {
  const record = records.sessions.get(SESSION);
  if (record === undefined || now - record.writtenAt >= RETAIN_MS) return isKnown ? ["record"] : [];
  return [
    ...(record.log_id === log.id ? [] : [`log:${log.id}`]),
    ...(record.records_id === records.id ? [] : [`records:${records.id}`]),
    ...(record.mailbox_id === mailboxes.id ? [] : [`mailboxes:${mailboxes.id}`]),
    ...(record.fanout_id === fanout.id ? [] : [`fanout:${fanout.id}`]),
  ];
}

/** @internal The lost lists that this call can know of. Where a list counts, that one is named: fan-out has passed it, it stands below the
 * copy's number, only a log before this one had it, or a write puts it in again. Where it has landed once more at a higher number, its
 * older entry is named. A number of fan-out above every list is a loss in both stores, and one beside no list at all tells the end of the
 * last one too. */
function lostLists({ before, after, reader, now }: GapLook): string[] {
  const { log, records } = before;
  const [logged, copy] = [log, records].map(({ lists }) => {
    const list = lists.get(SESSION);
    return list !== undefined && now - list.writtenAt < RETAIN_MS ? list : undefined;
  });
  const isHere = (list: StoredList | undefined): list is StoredList => list?.list.log_id === log.id;
  const row = isHere(reader.row) ? reader.row : undefined;
  const current = newer(logged, copy, records.id);
  const isAbove =
    row !== undefined &&
    ![logged, current].some((list) => isHere(list) && list.log_seq >= row.log_seq);
  const named = isAbove ? [`${current === undefined ? "ended" : "number"}:${nameOf(row)}`] : [];
  if (current === undefined) return named;
  const stands = isSameEntry(logged, current);
  const isPassed =
    !isAbove &&
    (stands || isHere(current)) &&
    reader.read.log_id === log.id &&
    reader.read.log_seq >= current.log_seq &&
    !isSameEntry(row, current);
  const isBelowCopy =
    current === logged &&
    isHere(copy) &&
    copy.writtenRecords === records.id &&
    logged.log_seq <= copy.log_seq;
  const isWrittenAgain =
    !stands &&
    listsIn(after).some(
      ({ write_id, log_seq }) => write_id === current.write_id && log_seq > log.last
    );
  const hasLanded =
    isHere(copy) &&
    logged?.write_id === copy.write_id &&
    logged.writtenLog === log.id &&
    logged.log_seq > copy.log_seq;
  const isLost = isPassed || isBelowCopy || isWrittenAgain || !(stands || isHere(current));
  return [...named, ...(hasLanded ? [nameOf(copy)] : []), ...(isLost ? [nameOf(current)] : [])];
}

/** @internal The causes that a gap has told already. The session's record knows them, so they come back with it and end with it. A gap
 * tells what its own call can know, and no cause that shows only later. A list that comes back with the log can be lost once more. */
export class GapCauses {
  #used = new Set<string>();
  #call = 0;

  get used(): GapCredits {
    return new Set(this.#used);
  }

  restored(event: ServiceOrderEvent, used?: GapCredits): void {
    if (event.kind === "restore" && event.stores.includes("records")) this.#used = new Set(used);
  }

  #known(look: GapLook): string[] {
    const { before, after, reader, now, base, isWhole } = look;
    const { log, records, mailboxes } = before;
    const call = ++this.#call;
    const entries = mailboxes.entries.get(SESSION) ?? [];
    const gone = entries.filter(
      (entry) => entry.type === "gap" || entry.lost || now - entry.message.first_at >= RETAIN_MS
    );
    const inForce = counted(before, now)?.list;
    const isAbove =
      base?.log_id === log.id &&
      (inForce?.log_id !== base.log_id || base.list_seq > inForce.list_seq);
    const isListStored = listsIn(after).some(
      ({ list, log_seq, write_id }) => log_seq > log.last && list.write === write_id
    );
    const isWanted = isWhole || records.sessions.get(SESSION)?.whole_wanted !== undefined;
    const isKnown = entries.length > 0 || [log, records].some(({ lists }) => lists.has(SESSION));
    return [
      ...newStores(before, now, isKnown || reader.row !== undefined),
      ...gone.map(({ seq }) => `mail:${mailboxes.id}:${seq}`),
      ...lostLists(look),
      ...(isAbove || (base !== undefined && isBaseLost(before, base, now))
        ? [`base-call:${call}`]
        : []),
      ...(isWanted && isListStored ? [`whole:${call}`] : []),
    ];
  }

  observe(event: ServiceOrderEvent, look: GapLook): string | undefined {
    const { before, after, now } = look;
    if (event.kind === "restore") {
      const returned = event.stores.includes("log") ? listsIn(after).map(nameOf) : [];
      for (const cause of this.#used)
        if (returned.some((name) => cause.endsWith(name))) this.#used.delete(cause);
      return undefined;
    }
    const record = before.records.sessions.get(SESSION);
    if (record !== undefined && now - record.writtenAt >= RETAIN_MS) this.#used.clear();
    const old = gapsIn(before);
    const fresh = [...gapsIn(after).keys()].find((name) => !old.has(name));
    if (fresh === undefined) return undefined;
    const available = this.#known(look).filter((cause) => !this.#used.has(cause));
    for (const cause of available) this.#used.add(cause);
    return available.length === 0
      ? `gap ${fresh} has no unused loss, recovery, lost-base or whole-list cause`
      : undefined;
  }
}

/** @internal The gap tells a list that was lost at an unknown time, by a recovery, or by a gap of fan-out from `fanoutAt` on. */
export function coversList(
  gap: SessionMailPageGap,
  now: number,
  recovered: boolean,
  fanoutAt?: number
): boolean {
  if (gap.kind !== "lost" || gap.session !== SESSION) return false;
  if (fanoutAt !== undefined && gap.since <= fanoutAt) return true;
  return gap.open_start === true ? gap.since <= now - RETAIN_MS : recovered && gap.since <= now;
}

export function badPredecessor(before: Moment, after: Moment): string | undefined {
  let prior = listsIn(before).at(-1);
  for (const list of listsIn(after)) {
    if (list.log_seq <= before.log.last) continue;
    const storedAt = after.log.entries.find(
      (entry) =>
        entry.kind === "list" &&
        entry.entry.write_id === list.write_id &&
        entry.entry.log_seq === list.log_seq
    );
    const at = storedAt?.kind === "list" ? storedAt.storedAt : list.writtenAt;
    const expected =
      prior !== undefined && at - prior.writtenAt < RETAIN_MS ? prior.write_id : undefined;
    if (list.write_before !== expected)
      return `entry ${list.log_seq} names predecessor ${list.write_before}, but the log held ${expected}`;
    prior = list;
  }
  return;
}
