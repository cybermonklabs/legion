import type { SessionMailPageGap } from "@legion/contracts/envoy-native";
import { SESSION } from "./bench";
import type { ServiceAnswer, ServiceRestore } from "./service-order-events";
import { coversGap, coversList, storeEnds } from "./service-order-gaps";
import {
  counted,
  gapsIn,
  type ListNumber,
  listsIn,
  RETAIN_MS,
  type Reader,
  unreadLists,
} from "./service-order-reader";
import type { Moment } from "./types";

interface Watch {
  readonly confirmed: string;
  /** @internal The lowest number at which this write was confirmed under its log. */
  readonly at: ListNumber;
  /** @internal The confirmed write and every one that rests on it. */
  readonly writes: Set<string>;
  isRenewed: boolean;
  pending?: { readonly log_seq: bigint; readonly copiedTo: bigint };
}

const isLogged = ({ log }: Moment, { writes }: Watch) =>
  writes.has(log.lists.get(SESSION)?.write_id ?? "");
const isLost = (moment: Moment, watch: Watch) =>
  !isLogged(moment, watch) && !watch.writes.has(moment.records.lists.get(SESSION)?.write_id ?? "");

/** @internal A lost `base` says nothing of a list above its own number. */
const isNamedBy = (base: ListNumber | undefined, { at }: Watch) =>
  base !== undefined && (base.log_id !== at.log_id || base.list_seq >= at.list_seq);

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
        current.list.log_id !== moment.log.id ||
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

  /** @internal Takes a call's answer. True where it gives mail or a list although a loss that is proven stands untold. `lostBase` is the
   * call's `base` where it lies above every list that the service still has. */
  answered(
    before: Moment,
    after: Moment,
    answer: ServiceAnswer,
    shown: ReadonlySet<Watch>,
    lostBase: ListNumber | undefined,
    nowAt: number
  ): boolean {
    for (const { log_seq, write_before, write_id } of listsIn(after)) {
      if (log_seq <= before.log.last || write_before === undefined) continue;
      this.#restsOn.set(write_id, write_before);
      for (const { writes } of this.#watches) if (writes.has(write_before)) writes.add(write_id);
    }
    const [old, now] = [gapsIn(before), gapsIn(after)];
    const joined = [...old].filter(([name]) => !now.has(name));
    const isProven = (watch: Watch) =>
      isNamedBy(lostBase, watch) ||
      shown.has(watch) ||
      watch.pending !== undefined ||
      !isLost(before, watch);
    const found = this.#watches.filter((watch) => !isLogged(after, watch) && isProven(watch));
    const fresh = [...now.keys()].filter((name) => !old.has(name));
    const fanoutAt = after.mailboxes.entries
      .get(SESSION)
      ?.filter((entry) => entry.type === "gap")
      .at(-1)?.first_at;
    const ends = storeEnds(before);
    const startsOf = ({ isRenewed, pending }: Watch) =>
      [
        ends.log,
        isRenewed ? ends.mailboxes : undefined,
        pending === undefined ? undefined : fanoutAt,
      ].filter((at) => at !== undefined);
    const toldBy = (gap: SessionMailPageGap) => [
      ...joined.flatMap(([name, part]) =>
        coversGap(gap, part) ? [...(this.told.get(name) ?? [])] : []
      ),
      ...found.flatMap((watch) =>
        coversList(gap, nowAt, startsOf(watch), now) ? [watch.confirmed] : []
      ),
    ];
    this.told = new Map(
      [...now].map(([name, gap]) => [
        name,
        old.has(name) ? (this.told.get(name) ?? new Set()) : new Set(toldBy(gap)),
      ])
    );
    const isTold = ({ confirmed }: Watch) =>
      [...this.told.values()].some((writes) => writes.has(confirmed));
    const isUntold =
      answer.gives &&
      this.#watches.some(
        (watch) =>
          isLost(after, watch) && (isNamedBy(lostBase, watch) || shown.has(watch)) && !isTold(watch)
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

  confirm(list_seq: bigint, moment: Moment, { row }: Reader): void {
    const list = [row, counted(moment)].find((one) => one?.list.list_seq === list_seq);
    if (list === undefined) return;
    const write = list.write_id;
    const { log_id } = list.list;
    const prior = this.#watches.find(({ confirmed }) => confirmed === write)?.at;
    const at = prior?.log_id === log_id && prior.list_seq < list_seq ? prior : { log_id, list_seq };
    this.#watches = this.#watches.filter(({ writes }) => !writes.has(write));
    const writes = new Set([write]);
    for (const [later, earlier] of this.#restsOn) if (writes.has(earlier)) writes.add(later);
    this.#watches.push({ confirmed: write, at, writes, isRenewed: false });
  }

  isOpen(moment: Moment): boolean {
    return this.#watches.some((watch) => isLost(moment, watch));
  }
}

export function badPredecessor(before: Moment, after: Moment): string | undefined {
  let prior = listsIn(before).at(-1);
  for (const read of after.log.entries) {
    if (read.kind !== "list" || read.entry.log_seq <= before.log.last) continue;
    const { entry, storedAt } = read;
    const expected =
      prior !== undefined && storedAt - prior.writtenAt < RETAIN_MS ? prior.write_id : undefined;
    if (entry.write_before !== expected)
      return `entry ${entry.log_seq} names predecessor ${entry.write_before}, but the log held ${expected}`;
    prior = entry;
  }
  return undefined;
}
