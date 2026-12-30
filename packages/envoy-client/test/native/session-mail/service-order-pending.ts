import { SESSION } from "./bench";
import {
  isListCall,
  type ServiceAnswer,
  type ServiceOrderEvent,
  type ServiceRestore,
} from "./service-order-events";
import { inForce, type ListNumber, RETAIN_MS, type Reader, wentIn } from "./service-order-reader";
import type { Moment, StoredList } from "./types";

interface Above {
  readonly log_id: string;
  readonly above: bigint;
}

/** @internal What the session's record knows of numbers in the log, so it comes back with the records and ends with their age. */
export interface PendingNumbers {
  /** @internal The highest `base` that a `list` request has named. */
  readonly named?: Above;
  /** @internal The highest number for which a call had to wait: the log lacked the list in force, and was below that number. */
  readonly floor?: Above;
}

interface PendingLook {
  readonly event: ServiceOrderEvent;
  readonly before: Moment;
  readonly after: Moment;
  readonly reader: Reader;
  readonly now: number;
  readonly answer: ServiceAnswer;
  /** @internal The list that a `list` request has named, and no other call. */
  readonly base?: ListNumber;
}

const higher = (log_id: string, above: bigint, old?: Above): Above =>
  old?.log_id === log_id && old.above > above ? old : { log_id, above };

/** @internal While a list has to go into the log again and the log is below the number that somebody knows, every call waits. The
 * stores show it, and a heartbeat or a read that waits says it. A `list` waits for more than that, and finds nothing before fan-out has
 * its place. */
export class PendingWrites {
  numbers: PendingNumbers = {};

  restored({ stores }: ServiceRestore, saved: PendingNumbers): void {
    if (stores.includes("records")) this.numbers = saved;
  }

  observe({ event, before, after, reader, now, answer, base }: PendingLook): string | undefined {
    const { log, records } = before;
    const record = records.sessions.get(SESSION);
    if (record !== undefined && now - record.writtenAt >= RETAIN_MS) this.numbers = {};
    const isPlaced = reader.read.log_id === log.id;
    if (base?.log_id === log.id && isPlaced)
      this.numbers = { ...this.numbers, named: higher(log.id, base.list_seq, this.numbers.named) };
    const lists = [log.lists.get(SESSION), records.lists.get(SESSION), reader.row].filter(
      (list): list is StoredList => list !== undefined
    );
    const { isGone, isPassed } = inForce(before, reader, now);
    const isLacking = isGone || isPassed;
    const isFound = isListCall(event)
      ? isPlaced && isLacking
      : "program" in event && (isLacking || (answer.waits && lists.length > 0));
    if (isFound) {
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
    if ("program" in event && !answer.waits)
      return `the log is at ${log.last}, below pending ${floor.above}, but the call did not wait`;
    const list = wentIn(before, after);
    return list === undefined
      ? undefined
      : `a list went in at ${list.log_seq} before pending floor ${floor.above} was reached`;
  }
}
