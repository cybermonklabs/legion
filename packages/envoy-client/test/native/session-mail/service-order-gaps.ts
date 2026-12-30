import type { SessionListBase, SessionMailPageGap } from "@legion/contracts/envoy-native";
import { SESSION } from "./bench";
import type { ServiceRestore } from "./service-order-events";
import {
  counted,
  gapsIn,
  inForce,
  isBaseLost,
  listsIn,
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
  /** @internal The program starts the session, and no list of its own has been stored yet. */
  readonly isStarting: boolean;
}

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

/** @internal The lost lists that this call can know of. Where a list counts, that one is named: the log lacks it, it stands below the
 * copy's number, or a write puts it in again. Where it has landed once more at a higher number, its older entry is named. A number of
 * fan-out above every list is a loss in both stores, and one beside no list at all tells the end of the last one too. */
function lostLists({ before, after, reader, now }: GapLook): string[] {
  const { log, records } = before;
  const look = inForce(before, reader, now);
  const { logged, copy, current, row, isHere, stands } = look;
  const named =
    look.isAbove && row !== undefined
      ? [`${current === undefined ? "ended" : "number"}:${nameOf(row)}`]
      : [];
  if (current === undefined) return named;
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
  const isLost = look.isPassed || look.isGone || isBelowCopy || isWrittenAgain;
  return [...named, ...(hasLanded ? [nameOf(copy)] : []), ...(isLost ? [nameOf(current)] : [])];
}

/** @internal The causes that a gap has told already. The session's record knows them, so they come back with it and end with it. A gap
 * tells what its own call can know, and no cause that shows only later. A list that comes back with the log can be lost once more, but
 * not one that the log had all along. */
export class GapCauses {
  #used = new Set<string>();
  #call = 0;

  get used(): GapCredits {
    return new Set(this.#used);
  }

  restored({ stores }: ServiceRestore, used: GapCredits, before: Moment, after: Moment): void {
    if (stores.includes("records")) this.#used = new Set(used);
    if (!stores.includes("log")) return;
    const kept = listsIn(before).map(nameOf);
    const returned = listsIn(after)
      .map(nameOf)
      .filter((name) => !kept.includes(name));
    for (const cause of this.#used)
      if (returned.some((name) => cause.endsWith(name))) this.#used.delete(cause);
  }

  #known(look: GapLook): string[] {
    const { before, after, reader, now, base, isWhole, isStarting } = look;
    const { log, records, mailboxes } = before;
    const call = ++this.#call;
    const entries = mailboxes.entries.get(SESSION) ?? [];
    const gone = entries.filter(
      (entry) => entry.type === "gap" || entry.lost || now - entry.message.first_at >= RETAIN_MS
    );
    const isNamed =
      base !== undefined &&
      [counted(before), counted(before, now)].some((current) =>
        isBaseLost(before, base, now, current)
      );
    const isListStored = listsIn(after).some(
      ({ list, log_seq, write_id }) => log_seq > log.last && list.write === write_id
    );
    const isKnown = entries.length > 0 || [log, records].some(({ lists }) => lists.has(SESSION));
    const stores = newStores(before, now, isKnown || reader.row !== undefined);
    const isNew = isStarting && counted(before, now) === undefined && stores.length === 0;
    const isWanted = records.sessions.get(SESSION)?.whole_wanted !== undefined;
    return [
      ...stores,
      ...gone.map(({ seq }) => `mail:${mailboxes.id}:${seq}`),
      ...lostLists(look),
      ...(isNamed ? [`base-call:${call}`] : []),
      ...(isListStored && (isWanted || (isWhole && !isNew)) ? [`whole:${call}`] : []),
    ];
  }

  observe(look: GapLook): string | undefined {
    const { before, after, now } = look;
    const record = before.records.sessions.get(SESSION);
    if (record !== undefined && now - record.writtenAt >= RETAIN_MS) this.#used.clear();
    const old = gapsIn(before);
    const [fresh, second] = [...gapsIn(after).keys()].filter((name) => !old.has(name));
    if (fresh === undefined) return undefined;
    if (second !== undefined) return `one call has noted gap ${second} beside gap ${fresh}`;
    const available = this.#known(look).filter((cause) => !this.#used.has(cause));
    for (const cause of available) this.#used.add(cause);
    return available.length === 0
      ? `gap ${fresh} has no unused loss, recovery, lost-base or whole-list cause`
      : undefined;
  }
}

/** @internal A lost list is told by a gap with an open start of 72 hours, or by one that begins where a store or fan-out itself says
 * that the loss began: `starts` has those times. */
export function coversList(
  gap: SessionMailPageGap,
  now: number,
  starts: { readonly known: readonly number[]; readonly fanoutAt?: number }
): boolean {
  const { known, fanoutAt } = starts;
  const from = gap.open_start === true ? [now - RETAIN_MS] : known;
  return (
    gap.kind === "lost" &&
    gap.session === SESSION &&
    [...from, ...(fanoutAt === undefined ? [] : [fanoutAt])].some((at) => gap.since <= at)
  );
}

/** @internal The gap tells all that `part`, which it has replaced, had told. */
export function coversGap(gap: SessionMailPageGap, part: SessionMailPageGap): boolean {
  return gap.since <= part.since && (gap.open_start === true || part.open_start !== true);
}

/** @internal Up to when the present log and the present mailboxes held the same as those that the session's record names, or the log
 * as the one of a lost `base`. No time stands there where neither names the identity just before this one. */
export function storeEnds(
  moment: Moment,
  lostBase: SessionListBase | undefined
): { readonly log?: number; readonly mailboxes?: number } {
  const { log, records, mailboxes } = moment;
  const record = records.sessions.get(SESSION);
  const known = [record?.log_id ?? counted(moment)?.writtenLog, lostBase?.log_id];
  const [end, { recovery }] = [log.returns.at(-1), mailboxes];
  return {
    ...(end !== undefined && known.includes(end.before) ? { log: end.at } : {}),
    ...(recovery !== undefined && recovery.before === record?.mailbox_id
      ? { mailboxes: recovery.at }
      : {}),
  };
}
