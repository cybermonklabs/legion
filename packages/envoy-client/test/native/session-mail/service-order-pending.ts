import { HOUR, SESSION } from "./bench";
import type { ServiceAnswer, ServiceOrderEvent, ServiceRestore } from "./service-order-events";
import type { Reader } from "./service-order-reader";
import type { Moment, StoredList } from "./types";

const RETAIN = 72 * HOUR;

interface Above {
  readonly log_id: string;
  readonly above: bigint;
}

/** @internal What the session's record knows of numbers in the log, so it comes back with the records and ends with their age. */
export interface PendingNumbers {
  /** @internal The highest `base` that a `list` request has named. */
  readonly named?: Above;
  /** @internal The highest number for which a call had to wait. */
  readonly floor?: Above;
}

export interface PendingLook {
  readonly event: ServiceOrderEvent;
  readonly before: Moment;
  readonly after: Moment;
  readonly reader: Reader;
  readonly now: number;
  readonly answer: ServiceAnswer;
  /** @internal The list that a `list` request has named, and no other call. */
  readonly base?: { readonly log_id: string; readonly list_seq: bigint };
}

const higher = (log_id: string, above: bigint, old?: Above): Above =>
  old?.log_id === log_id && old.above > above ? old : { log_id, above };

export class PendingWrites {
  numbers: PendingNumbers = {};

  restored({ stores }: ServiceRestore, saved: PendingNumbers): void {
    if (stores.includes("records")) this.numbers = saved;
  }

  observe({ event, before, after, reader, now, answer, base }: PendingLook): string | undefined {
    const { log, records } = before;
    const record = records.sessions.get(SESSION);
    if (record !== undefined && now - record.writtenAt >= RETAIN) this.numbers = {};
    const isPlaced = reader.read.log_id === log.id;
    if (base?.log_id === log.id && isPlaced)
      this.numbers = { ...this.numbers, named: higher(log.id, base.list_seq, this.numbers.named) };
    const lists = [log.lists.get(SESSION), records.lists.get(SESSION), reader.row].filter(
      (list): list is StoredList => list !== undefined
    );
    if (answer.waits && lists.length > 0) {
      const { named } = this.numbers;
      const above = [
        ...lists.flatMap(({ list, log_seq }) => (list.log_id === log.id ? [log_seq] : [])),
        ...(isPlaced ? [reader.read.log_seq] : []),
        ...(named?.log_id === log.id ? [named.above] : []),
      ].reduce((high, number) => (number > high ? number : high), 0n);
      if (log.last < above)
        this.numbers = { ...this.numbers, floor: higher(log.id, above, this.numbers.floor) };
    }
    const { floor } = this.numbers;
    if (floor === undefined) return undefined;
    if (floor.log_id !== log.id || ("program" in event && log.last >= floor.above)) {
      this.numbers = { ...this.numbers, floor: undefined };
      return undefined;
    }
    if (log.last >= floor.above) return undefined;
    if (answer.gives || answer.absent)
      return `the log is at ${log.last}, below pending ${floor.above}, but the call was decided`;
    const [old, list] = [log, after.log].map(({ lists }) => lists.get(SESSION));
    return list !== undefined && (old?.write_id !== list.write_id || old.log_seq !== list.log_seq)
      ? `a list went in at ${list.log_seq} before pending floor ${floor.above} was reached`
      : undefined;
  }
}
