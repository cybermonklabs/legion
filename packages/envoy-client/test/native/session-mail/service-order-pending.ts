import type { SessionListBase } from "@legion/contracts/envoy-native";
import { SESSION } from "./bench";
import {
  isListCall,
  type ServiceAnswer,
  type ServiceOrderEvent,
  type ServiceRestore,
} from "./service-order-events";
import { inForce, type Reader, recordOf, wentIn } from "./service-order-reader";
import type { Moment, StoredList } from "./types";

interface Above {
  readonly log_id: string;
  readonly above: bigint;
}

/** @internal What the session's record knows of numbers in the log, so it comes back with the records and ends with their age. */
export interface PendingNumbers {
  /** @internal The highest `base` that named a lost list above every list that counted. The service keeps that number until a
   * program's list goes in above it, and no list that it writes itself ends it. */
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
  readonly lostBase?: SessionListBase;
}

interface PendingAnswer {
  readonly fault?: string;
  /** @internal The log is still below a number for which a call had to wait. */
  readonly isBelow: boolean;
}

const KEEPS_WRITE_BACK = ["second-program", "checkpoint", "deny-topic", "allow-topic"];

const higher = (log_id: string, above: bigint, old?: Above): Above =>
  old?.log_id === log_id && old.above > above ? old : { log_id, above };

const highest = (...numbers: readonly bigint[]) =>
  numbers.reduce((high, number) => (number > high ? number : high), 0n);

/** @internal No list goes into the log below a number that somebody knows. While one has to go in again and the log is below that,
 * every call waits. The stores show it, and a heartbeat or a read that waits says it. A `list` waits for more than that, and finds
 * nothing before fan-out has its place. */
export class PendingWrites {
  numbers: PendingNumbers = {};
  /** @internal A heartbeat or a read has waited since a store or the time last changed, so a list goes back into the log. `floor` says
   * less, since a log under a new identity has no number to wait for, and more, since it outlives such a change. */
  #isWritingBack = false;

  restored({ stores }: ServiceRestore, saved: PendingNumbers): void {
    if (stores.includes("records")) this.numbers = saved;
  }

  /** @internal True where a call says that no list is there while one goes back into the log. */
  denies(event: ServiceOrderEvent, answer: ServiceAnswer, hasGoneIn: boolean): boolean {
    const isDenied = this.#isWritingBack && answer.absent && event.kind !== "heartbeat";
    const isKept = "program" in event || KEEPS_WRITE_BACK.includes(event.kind);
    if (hasGoneIn || answer.gives || !isKept) this.#isWritingBack = false;
    else if (answer.waits && !isListCall(event)) this.#isWritingBack = true;
    return isDenied;
  }

  observe(look: PendingLook): PendingAnswer {
    const { event, before, after, reader, now, answer, lostBase } = look;
    const { log, records } = before;
    const record = recordOf(before, now);
    if (record === undefined && records.sessions.has(SESSION)) this.numbers = {};
    const isPlaced = reader.read.log_id === log.id;
    const { logged, copy, isGone, isPassed } = inForce(before, reader, now);
    const lists = [logged, copy, reader.row];
    const isLacking = isGone || isPassed;
    const numberOf = (list: StoredList | undefined) =>
      list?.list.log_id === log.id ? list.log_seq : 0n;
    const aboveOf = (one: Partial<Above> | undefined) =>
      one?.log_id === log.id ? (one.above ?? 0n) : 0n;
    if (
      lostBase?.log_id === log.id &&
      isPlaced &&
      lostBase.list_seq > highest(numberOf(logged), numberOf(copy))
    )
      this.numbers = {
        ...this.numbers,
        lost: higher(log.id, lostBase.list_seq, this.numbers.lost),
      };
    const place = isPlaced ? reader.read.log_seq : 0n;
    const isFound = isListCall(event)
      ? isPlaced && isLacking
      : "program" in event &&
        (isLacking || (answer.waits && lists.some((list) => list !== undefined)));
    const above = highest(place, aboveOf(this.numbers.lost), ...lists.map(numberOf));
    if (isFound && log.last < above)
      this.numbers = { ...this.numbers, floor: higher(log.id, above, this.numbers.floor) };
    const { floor } = this.numbers;
    if (floor?.log_id !== log.id || ("program" in event && log.last >= floor.above))
      this.numbers = { ...this.numbers, floor: undefined };
    const pending = aboveOf(this.numbers.floor);
    const isBelow = this.numbers.floor !== undefined;
    if ("program" in event && !answer.waits && log.last < pending)
      return {
        isBelow,
        fault: `the log is at ${log.last}, below pending ${pending}, but the call did not wait`,
      };
    const lowest = highest(
      place,
      pending,
      aboveOf(this.numbers.lost),
      ...[record?.whole_wanted, record?.write_back].map(aboveOf),
      ...lists.map(numberOf)
    );
    const list = wentIn(before, after);
    const { lost } = this.numbers;
    if (
      lost?.log_id !== log.id ||
      (answer.isStored && list !== undefined && list.log_seq > lost.above)
    )
      this.numbers = { ...this.numbers, lost: undefined };
    return list === undefined || log.last >= lowest
      ? { isBelow }
      : {
          isBelow,
          fault: `a list went in at ${list.log_seq} before the log had reached ${lowest}`,
        };
  }
}
