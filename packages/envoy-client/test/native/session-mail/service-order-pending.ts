import type { SessionListBase } from "@legion/contracts/envoy-native";
import { SESSION } from "./bench";
import {
  isListCall,
  type ServiceAnswer,
  type ServiceOrderEvent,
  type ServiceRestore,
} from "./service-order-events";
import { inForce, RETAIN_MS, type Reader, wentIn } from "./service-order-reader";
import type { Moment, StoredList } from "./types";

interface Above {
  readonly log_id: string;
  readonly above: bigint;
}

/** @internal What the session's record knows of numbers in the log, so it comes back with the records and ends with their age. */
export interface PendingNumbers {
  /** @internal The highest `base` that a `list` request has named. */
  readonly named?: Above;
  /** @internal The highest of these that lay above every list that counted. The service keeps the number until a list goes in above it. */
  readonly lost?: Above;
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
  readonly base?: SessionListBase;
}

const higher = (log_id: string, above: bigint, old?: Above): Above =>
  old?.log_id === log_id && old.above > above ? old : { log_id, above };

const highest = (...numbers: readonly bigint[]) =>
  numbers.reduce((high, number) => (number > high ? number : high), 0n);

/** @internal No list goes into the log below a number that somebody knows. While one has to go in again and the log is below that,
 * every call waits. The stores show it, and a heartbeat or a read that waits says it. A `list` waits for more than that, and finds
 * nothing before fan-out has its place. */
export class PendingWrites {
  numbers: PendingNumbers = {};

  restored({ stores }: ServiceRestore, saved: PendingNumbers): void {
    if (stores.includes("records")) this.numbers = saved;
  }

  observe({ event, before, after, reader, now, answer, base }: PendingLook): string | undefined {
    const { log, records } = before;
    const stored = records.sessions.get(SESSION);
    const isEnded = stored !== undefined && now - stored.writtenAt >= RETAIN_MS;
    if (isEnded) this.numbers = {};
    const record = isEnded ? undefined : stored;
    const isPlaced = reader.read.log_id === log.id;
    const lists = [log.lists.get(SESSION), records.lists.get(SESSION), reader.row].filter(
      (list): list is StoredList => list !== undefined
    );
    const { logged, copy, isGone, isPassed } = inForce(before, reader, now);
    const isLacking = isGone || isPassed;
    const numberOf = (list: StoredList | undefined) =>
      list?.list.log_id === log.id ? list.log_seq : 0n;
    const aboveOf = (one: Partial<Above> | undefined) =>
      one?.log_id === log.id ? (one.above ?? 0n) : 0n;
    if (base?.log_id === log.id && isPlaced) {
      const { named, lost } = this.numbers;
      const isLost = base.list_seq > highest(numberOf(logged), numberOf(copy));
      this.numbers = {
        ...this.numbers,
        named: higher(log.id, base.list_seq, named),
        lost: isLost ? higher(log.id, base.list_seq, lost) : lost,
      };
    }
    const place = isPlaced ? reader.read.log_seq : 0n;
    const isFound = isListCall(event)
      ? isPlaced && isLacking
      : "program" in event && (isLacking || (answer.waits && lists.length > 0));
    const above = highest(place, aboveOf(this.numbers.named), ...lists.map(numberOf));
    if (isFound && log.last < above)
      this.numbers = { ...this.numbers, floor: higher(log.id, above, this.numbers.floor) };
    const { floor } = this.numbers;
    if (floor?.log_id !== log.id || ("program" in event && log.last >= floor.above))
      this.numbers = { ...this.numbers, floor: undefined };
    const pending = aboveOf(this.numbers.floor);
    if ("program" in event && !answer.waits && log.last < pending)
      return `the log is at ${log.last}, below pending ${pending}, but the call did not wait`;
    const lowest = highest(
      place,
      pending,
      aboveOf(this.numbers.lost),
      ...[record?.whole_wanted, record?.write_back].map(aboveOf),
      ...[logged, copy, reader.row].map(numberOf)
    );
    const list = wentIn(before, after);
    const { lost } = this.numbers;
    if (lost?.log_id !== log.id || (list !== undefined && list.log_seq > lost.above))
      this.numbers = { ...this.numbers, lost: undefined };
    return list === undefined || log.last >= lowest
      ? undefined
      : `a list went in at ${list.log_seq} before the log had reached ${lowest}`;
  }
}
