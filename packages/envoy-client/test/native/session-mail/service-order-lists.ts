import type { SessionListBase, SessionMailPageGap } from "@legion/contracts/envoy-native";
import { HOUR, SESSION } from "./bench";
import type { ServiceAnswer, ServiceRestore } from "./service-order-events";
import type { Moment, StoredList } from "./types";

/** @internal What fan-out has read, worked out from the order's events and not from the place that the service keeps. */
export interface Reader {
  readonly read: { readonly log_id: string; readonly log_seq: bigint };
  readonly row?: StoredList;
}

export function listsIn({ log }: Moment): StoredList[] {
  return log.entries.flatMap((read) => (read.kind === "list" ? [read.entry] : []));
}

export function unreadLists({ read }: Reader, moment: Moment): StoredList[] {
  return listsIn(moment).filter(
    ({ log_seq }) => read.log_id !== moment.log.id || log_seq > read.log_seq
  );
}

/** @internal The time of the list's last writing, which a log that comes back older takes nothing from. */
export function renewedAt(list: StoredList, moment: Moment): number {
  const same = listsIn(moment).filter(({ write_id }) => write_id === list.write_id);
  return Math.max(list.writtenAt, ...same.map(({ writtenAt }) => writtenAt));
}

export function readOn(reader: Reader, moment: Moment): Reader {
  const { id, last } = moment.log;
  const { read } = reader;
  const row = unreadLists(reader, moment).at(-1) ?? reader.row;
  return {
    read: { log_id: id, log_seq: read.log_id === id && read.log_seq > last ? read.log_seq : last },
    ...(row === undefined ? {} : { row: { ...row, writtenAt: renewedAt(row, moment) } }),
  };
}

/** @internal Fan-out after a return of stores: a bucket under a new identity keeps no row, and a list that fan-out has passed
 * without a row is read from the log, where the log still has it. */
export function readAnew({ read, row }: Reader, moment: Moment, isNewBucket: boolean): Reader {
  const passed =
    read.log_id === moment.log.id
      ? listsIn(moment).filter(({ log_seq }) => log_seq <= read.log_seq)
      : [];
  const kept = (isNewBucket ? undefined : row) ?? passed.at(-1);
  return { read, ...(kept === undefined ? {} : { row: kept }) };
}

export function gapsIn({ records }: Moment): Map<string, SessionMailPageGap> {
  return new Map((records.sessions.get(SESSION)?.gaps ?? []).map((gap) => [gap.gap_id, gap]));
}

/** @internal The log of the base's identity holds another entry at its number, or both stores name lower lists alone. A number that
 * the log has let go by age proves nothing. */
export function baseIsLost(moment: Moment, base: SessionListBase, now: number): boolean {
  const { log, records } = moment;
  if (base.log_id !== log.id) return false;
  const newest = [log, records].map(({ lists }) => lists.get(SESSION)?.list);
  if (newest.some((list) => list?.log_id === base.log_id && list.write === base.write))
    return false;
  if (newest.every((list) => list?.log_id !== base.log_id || list.list_seq < base.list_seq))
    return true;
  const writing = log.writes.find(({ through }) => through >= base.list_seq);
  return (
    writing !== undefined &&
    now - writing.at < 72 * HOUR &&
    !listsIn(moment).some(
      ({ list, log_seq }) => log_seq === base.list_seq && list.write === base.write
    )
  );
}

function counted({ log, records }: Moment): StoredList | undefined {
  const logged = log.lists.get(SESSION);
  const copy = records.lists.get(SESSION);
  if (logged === undefined || copy === undefined) return logged ?? copy;
  return copy.writtenRecords !== records.id || logged.count > copy.count ? logged : copy;
}

interface Watch {
  readonly confirmed: string;
  /** @internal The confirmed write and every one that rests on it. */
  readonly writes: Set<string>;
  isRenewed: boolean;
  pending?: { readonly log_seq: bigint; readonly copiedTo: bigint };
}

const isLogged = ({ log }: Moment, { writes }: Watch) =>
  writes.has(log.lists.get(SESSION)?.write_id ?? "");
const isLost = (moment: Moment, watch: Watch) =>
  !isLogged(moment, watch) && !watch.writes.has(moment.records.lists.get(SESSION)?.write_id ?? "");

export type ToldLosses = ReadonlyMap<string, ReadonlySet<string>>;

export class ConfirmedLists {
  #watches: Watch[] = [];
  readonly #restsOn = new Map<string, string>();
  /** @internal For each gap of the session's record the confirmed writes whose loss it tells. It comes back with the records. */
  told: ToldLosses = new Map();

  restored({ stores, fresh }: ServiceRestore, told: ToldLosses): void {
    if (stores.includes("records")) this.told = told;
    for (const watch of this.#watches) {
      if (fresh.length > 0) watch.isRenewed = true;
      if (stores.includes("fanout")) watch.pending = undefined;
    }
  }

  /** @internal The confirmed lists whose loss some store still proves. */
  shown(moment: Moment, { read, row }: Reader): Set<Watch> {
    const current = counted(moment);
    const isRowPassed =
      row?.list.log_id === moment.log.id &&
      (current === undefined ||
        row.log_seq > current.log_seq ||
        (current.list.log_id === read.log_id && read.log_seq >= current.log_seq));
    const copies = (moment.mailboxes.entries.get(SESSION) ?? []).filter(
      ({ type }) => type === "copy"
    );
    return new Set(
      this.#watches.filter(
        ({ writes, isRenewed, pending }) =>
          isRenewed ||
          (isRowPassed && writes.has(row.write_id)) ||
          (pending !== undefined &&
            copies.some(({ seq, log_seq }) => seq > pending.copiedTo && log_seq > pending.log_seq))
      )
    );
  }

  /** @internal Takes a call's answer. True where it gives mail or a list although a loss that is proven stands untold. */
  answered(
    before: Moment,
    after: Moment,
    answer: ServiceAnswer,
    shown: ReadonlySet<Watch>,
    isNamed: boolean
  ): boolean {
    for (const { log_seq, write_before, write_id } of listsIn(after)) {
      if (log_seq <= before.log.last || write_before === undefined) continue;
      this.#restsOn.set(write_id, write_before);
      for (const { writes } of this.#watches) if (writes.has(write_before)) writes.add(write_id);
    }
    const [old, now] = [gapsIn(before), gapsIn(after)];
    const joined = [...old.keys()].filter((name) => !now.has(name));
    const isProven = (watch: Watch) =>
      isNamed || shown.has(watch) || watch.pending !== undefined || !isLost(before, watch);
    const found = this.#watches.filter((watch) => !isLogged(after, watch) && isProven(watch));
    const fresh = [...now.keys()].filter((name) => !old.has(name));
    this.told = new Map(
      [...now.keys()].map((name) => [
        name,
        fresh.includes(name)
          ? new Set([
              ...joined.flatMap((one) => [...(this.told.get(one) ?? [])]),
              ...found.map(({ confirmed }) => confirmed),
            ])
          : (this.told.get(name) ?? new Set()),
      ])
    );
    const isTold = ({ confirmed }: Watch) =>
      [...this.told.values()].some((writes) => writes.has(confirmed));
    const isUntold =
      answer.gives &&
      this.#watches.some(
        (watch) => isLost(after, watch) && (isNamed || shown.has(watch)) && !isTold(watch)
      );
    this.#watches = this.#watches.filter(
      (watch) => isLogged(after, watch) || !(answer.absent || isTold(watch))
    );
    if (fresh.length > 0 || answer.gives)
      for (const watch of this.#watches) watch.isRenewed = false;
    return isUntold;
  }

  read(moment: Moment, reader: Reader, copiedTo: bigint): void {
    let { row } = reader;
    for (const list of unreadLists(reader, moment)) {
      for (const watch of this.#watches) {
        if (watch.writes.has(list.write_id)) watch.pending = undefined;
        else if (row?.list.log_id === list.list.log_id && watch.writes.has(row.write_id))
          watch.pending = { log_seq: list.log_seq, copiedTo };
      }
      row = list;
    }
  }

  confirm(confirmed: SessionListBase): void {
    const write = confirmed.write;
    this.#watches = this.#watches.filter(({ writes }) => !writes.has(write));
    const writes = new Set([write]);
    for (const [later, earlier] of this.#restsOn) if (writes.has(earlier)) writes.add(later);
    this.#watches.push({ confirmed: write, writes, isRenewed: false });
  }

  isOpen(moment: Moment): boolean {
    return this.#watches.some((watch) => isLost(moment, watch));
  }
}
