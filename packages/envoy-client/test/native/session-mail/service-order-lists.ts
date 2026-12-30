import type { SessionListBase, SessionMailPageGap } from "@legion/contracts/envoy-native";
import { HOUR, SESSION } from "./bench";
import type { ServiceAnswer, ServiceRestore } from "./service-order-events";
import { coversGap } from "./service-order-gaps";
import {
  counted,
  endedTo,
  gapsIn,
  inForce,
  isUnread,
  listsIn,
  lostNumber,
  RETAIN_MS,
  type Reader,
  recordOf,
  renewedAt,
  taken,
} from "./service-order-reader";
import type { Moment } from "./types";

/** @internal The age at which the list in fan-out's row can have ended by it. An hour less than 72, since clocks differ. */
const ROW_ENDED_MS = RETAIN_MS - HOUR;

interface Watch {
  readonly confirmed: string;
  readonly at: SessionListBase;
  readonly writes: Set<string>;
  isRenewed: boolean;
  pending?: { readonly log_seq: bigint; readonly copiedTo: bigint };
}

interface Shown {
  readonly untold: ReadonlySet<Watch>;
  /** @internal Lost below the number on the session's record. The program's list that ends that number has to tell them. */
  readonly noted: ReadonlySet<Watch>;
  readonly since?: number;
}

const isLogged = ({ log }: Moment, { writes }: Watch) =>
  writes.has(log.lists.get(SESSION)?.write_id ?? "");
const isLost = (moment: Moment, watch: Watch) =>
  !isLogged(moment, watch) && !watch.writes.has(moment.records.lists.get(SESSION)?.write_id ?? "");

/** @internal A lost list is told by a gap with an open start of 72 hours, or by one that begins where a store or fan-out itself says
 * that the loss began: `starts` has those times. */
export function coversList(
  gap: SessionMailPageGap,
  now: number,
  starts: { readonly known: readonly number[]; readonly fanoutAt?: number }
): boolean {
  const { known, fanoutAt } = starts;
  const from = gap.open_start === true ? [now - RETAIN_MS, ...known] : known;
  return (
    gap.kind === "lost" &&
    gap.session === SESSION &&
    [...from, ...(fanoutAt === undefined ? [] : [fanoutAt])].some((at) => gap.since <= at)
  );
}

/** @internal Up to when the present log and the present mailboxes held the same as those that the session's record names, or the log
 * as the one of a lost `base`. No time stands there where neither names the identity just before this one. */
function storeEnds(
  moment: Moment,
  lostBase: SessionListBase | undefined,
  now: number
): { readonly log?: number; readonly mailboxes?: number } {
  const { log, mailboxes } = moment;
  const record = recordOf(moment, now);
  const known = [record?.log_id ?? counted(moment, now)?.writtenLog, lostBase?.log_id];
  const [end, { recovery }] = [log.returns.at(-1), mailboxes];
  return {
    ...(end !== undefined && known.includes(end.before) ? { log: end.at } : {}),
    ...(recovery !== undefined && recovery.before === record?.mailbox_id
      ? { mailboxes: recovery.at }
      : {}),
  };
}

const isNamedBy = (base: SessionListBase | undefined, { at }: Watch) =>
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
  shown(moment: Moment, reader: Reader, now: number): Shown {
    const { read } = reader;
    const { current, row, isHere, isAbove, isNoted } = inForce(moment, reader, now);
    const isRowPassed =
      !isNoted &&
      (isAbove ||
        !isHere(current) ||
        (current.list.log_id === read.log_id && read.log_seq >= current.log_seq));
    const copies = (moment.mailboxes.entries.get(SESSION) ?? []).filter(
      ({ type }) => type === "copy"
    );
    const untold = this.#watches.filter(
      ({ writes, isRenewed, pending }) =>
        isRenewed ||
        (isRowPassed && row !== undefined && writes.has(row.write_id)) ||
        (pending !== undefined &&
          copies.some(({ seq, log_seq }) => seq > pending.copiedTo && log_seq > pending.log_seq))
    );
    const noted = this.#watches.filter(({ writes }) => isNoted && writes.has(row?.write_id ?? ""));
    const { since } = lostNumber(moment, now) ?? {};
    return { untold: new Set(untold), noted: new Set(noted), since };
  }

  /** @internal Takes a call's answer. True where it gives mail or a list although a loss that is proven stands untold. `lostBase` is the
   * call's `base` where no store has its list any more. */
  answered(
    before: Moment,
    after: Moment,
    answer: ServiceAnswer,
    { untold, noted, since }: Shown,
    lostBase: SessionListBase | undefined,
    nowAt: number
  ): boolean {
    for (const { log_seq, write_before, write_id } of listsIn(after)) {
      if (log_seq <= before.log.last || write_before === undefined) continue;
      this.#restsOn.set(write_id, write_before);
      for (const { writes } of this.#watches) if (writes.has(write_before)) writes.add(write_id);
    }
    const [old, now] = [gapsIn(before, nowAt), gapsIn(after, nowAt)];
    const joined = [...old].filter(([name]) => !now.has(name));
    const isEnding = (watch: Watch) => answer.isStored === true && noted.has(watch);
    const isShown = (watch: Watch) => untold.has(watch) || isEnding(watch);
    const isProven = (watch: Watch) =>
      isNamedBy(lostBase, watch) ||
      isShown(watch) ||
      watch.pending !== undefined ||
      !isLost(before, watch);
    const found = this.#watches.filter((watch) => !isLogged(after, watch) && isProven(watch));
    const fresh = [...now.keys()].filter((name) => !old.has(name));
    const fanoutAt = after.mailboxes.entries
      .get(SESSION)
      ?.filter((entry) => entry.type === "gap")
      .at(-1)?.since;
    const ends = storeEnds(before, lostBase, nowAt);
    const startsOf = (watch: Watch) => ({
      known: [
        ends.log,
        watch.isRenewed ? ends.mailboxes : undefined,
        isEnding(watch) ? since : undefined,
      ].filter((at) => at !== undefined),
      ...(watch.pending === undefined || fanoutAt === undefined ? {} : { fanoutAt }),
    });
    const toldBy = (gap: SessionMailPageGap) => [
      ...joined.flatMap(([name, part]) =>
        coversGap(gap, part) ? [...(this.told.get(name) ?? [])] : []
      ),
      ...found.flatMap((watch) =>
        coversList(gap, nowAt, startsOf(watch)) ? [watch.confirmed] : []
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
          isLost(after, watch) && (isNamedBy(lostBase, watch) || isShown(watch)) && !isTold(watch)
      );
    this.#watches = this.#watches.filter(
      (watch) => isLogged(after, watch) || !((answer.absent && !noted.has(watch)) || isTold(watch))
    );
    if (fresh.length > 0 || answer.gives)
      for (const watch of this.#watches) watch.isRenewed = false;
    return isUntold;
  }

  /** @internal Fan-out goes on to the new lists. One that rests on another list than its row names shows that the log has lost that one,
   * unless the row was taken under another identity of the log or the records, or its list had ended by its age: below the log's
   * first number, and old enough when the new one was stored. */
  read(moment: Moment, reader: Reader, copiedTo: bigint, now: number): void {
    let { row } = reader;
    for (const read of moment.log.entries) {
      if (read.kind !== "list" || !isUnread(read.entry, reader, moment)) continue;
      const { entry: list, storedAt } = read;
      const isRowEnded =
        row !== undefined &&
        row.log_seq <= endedTo(moment.log, now) &&
        storedAt - renewedAt(row, moment, reader) >= ROW_ENDED_MS;
      for (const watch of this.#watches) {
        if (watch.writes.has(list.write_id)) watch.pending = undefined;
        else if (
          row?.list.log_id === list.list.log_id &&
          row.takenUnder === moment.records.id &&
          !isRowEnded &&
          watch.writes.has(row.write_id)
        )
          watch.pending = { log_seq: list.log_seq, copiedTo };
      }
      row = taken(list, moment);
    }
  }

  confirm(confirmed: SessionListBase): void {
    const { write } = confirmed;
    const prior = this.#watches.find((watch) => watch.confirmed === write)?.at;
    const at =
      prior?.log_id === confirmed.log_id && prior.list_seq < confirmed.list_seq ? prior : confirmed;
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
