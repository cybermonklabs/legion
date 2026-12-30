import type {
  SessionHandled,
  SessionMailCopy,
  SessionMailGap,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import { gapName } from "./mailbox-order-service";

interface Message {
  readonly spots: SessionPlace[];
  highest: bigint;
  at: "heard" | "in hand" | "dropped" | "finished";
  canBeForgotten: boolean;
  isShownHere: boolean;
  handled?: SessionPlace;
}

/** What a library can know of messages and places, from what it was shown and what its host said. */
export class MailboxIdentities {
  /** How far the present connection has read. */
  bound?: bigint;
  /** The end of what is finished, kept until a page from the service's place ends below it. */
  own?: SessionPlace;
  readonly #messages = new Map<string, Message>();
  readonly #spots = new Map<bigint, SessionPlace>();
  readonly #reading = new Map<bigint, string>();
  readonly #gaps = new Map<string, "saved" | "confirmed">();
  #told: SessionHandled | null = null;

  /** The first copy of the reading that is not finished. */
  get firstOpen(): bigint | undefined {
    const open = [...this.#reading].filter(([, id]) => this.at(id) !== "finished");
    return open.reduce<bigint | undefined>(
      (first, [seq]) => (first === undefined || seq < first ? seq : first),
      undefined
    );
  }

  at(id: string): Message["at"] | undefined {
    return this.#messages.get(id)?.at;
  }

  spotAt(seq: bigint): SessionPlace | undefined {
    return this.#spots.get(seq);
  }

  /** The numbers of a mailbox count there alone. Its messages stay known. */
  leavesMailbox(): void {
    this.bound = undefined;
    this.own = undefined;
    this.#spots.clear();
    this.#reading.clear();
    this.#told = null;
    for (const message of this.#messages.values()) {
      message.highest = 0n;
      message.isShownHere = false;
    }
  }

  hears(copy: SessionMailCopy): Message {
    const message = this.#messages.get(copy.message_id) ?? {
      spots: [],
      highest: 0n,
      at: "heard" as const,
      canBeForgotten: false,
      isShownHere: false,
    };
    this.#messages.set(copy.message_id, message);
    message.spots.push(copy);
    if (copy.seq > message.highest) message.highest = copy.seq;
    return message;
  }

  shows(copy: SessionMailCopy): void {
    this.hears(copy).isShownHere = true;
    this.#spots.set(copy.seq, copy);
    this.#reading.set(copy.seq, copy.message_id);
  }

  /** A page from the service's place. What the host still has stays in the reading. */
  begins(end: bigint, handled: SessionHandled | null): void {
    this.#told = handled;
    for (const [seq, id] of this.#reading) if (this.at(id) !== "in hand") this.#reading.delete(seq);
    if (this.own !== undefined && this.own.seq > end) this.own = undefined;
  }

  reaches(spot: SessionPlace): void {
    this.#spots.set(spot.seq, spot);
    if (this.bound === undefined || spot.seq > this.bound) this.bound = spot.seq;
  }

  /** Whether the message may go to the host: it is new, or was free to be forgotten. */
  gives(id: string): boolean {
    const message = this.#messages.get(id);
    if (message === undefined) return false;
    const isAllowed =
      message.at !== "in hand" && (message.at !== "finished" || message.canBeForgotten);
    message.at = "in hand";
    message.canBeForgotten = false;
    return isAllowed;
  }

  /** A finished message that comes again and is passed over was known. */
  passesOver(id: string): void {
    const message = this.#messages.get(id);
    if (message !== undefined) message.canBeForgotten = false;
  }

  /** The library refuses the message, and waits for the service's answer. */
  refuses(id: string): void {
    const message = this.#messages.get(id);
    if (message !== undefined) message.at = "in hand";
  }

  drops(id: string): void {
    const message = this.#messages.get(id);
    if (message !== undefined) message.at = "dropped";
  }

  finishes(id: string, handled?: SessionPlace): void {
    const message = this.#messages.get(id);
    if (message === undefined) return;
    message.at = "finished";
    message.canBeForgotten = false;
    if (handled !== undefined) message.handled = handled;
    this.advances();
  }

  /** The last copy before the first unfinished one, or the end of the reading if there is none. */
  advances(): void {
    const { bound, firstOpen } = this;
    if (bound === undefined) return;
    if (this.own !== undefined && firstOpen !== undefined && this.own.seq >= firstOpen)
      this.own = undefined;
    let end = firstOpen === undefined || firstOpen > bound ? bound : undefined;
    if (end === undefined)
      for (const seq of this.#reading.keys())
        if (seq < (firstOpen ?? 0n) && seq > (end ?? -1n)) end = seq;
    if (end !== undefined && end > (this.own?.seq ?? -1n)) this.own = this.#spots.get(end);
  }

  /** A message is free once it is finished, both places have passed all its numbers and no read is open. */
  forgets(answered: bigint, isReadOpen: boolean): void {
    if (isReadOpen) return;
    const { firstOpen } = this;
    for (const message of this.#messages.values()) {
      const { at, highest } = message;
      if (at !== "finished" || highest === 0n || highest > answered) continue;
      const isRead =
        highest <= (this.bound ?? -1n) && (firstOpen === undefined || highest < firstOpen);
      if (isRead || highest <= (this.own?.seq ?? -1n)) message.canBeForgotten = true;
    }
  }

  /** Whether the host handled this message, and one of its copies stood at this place of the log. */
  isHandled({ message_id, log_id, log_seq }: SessionHandled): boolean {
    const message = this.#messages.get(message_id);
    return (
      message?.handled !== undefined &&
      message.spots.some((spot) => spot.log_id === log_id && spot.log_seq === log_seq)
    );
  }

  /** The highest place in `log` of a message that the host handled and that this mailbox has shown. */
  newestHandled(log: string): bigint | undefined {
    const places = [...this.#messages.values()].flatMap(({ handled, isShownHere }) =>
      isShownHere && handled?.log_id === log ? [handled.log_seq] : []
    );
    return places.reduce<bigint | undefined>(
      (newest, seq) => (newest === undefined || seq > newest ? seq : newest),
      undefined
    );
  }

  isSaved(gap: string): boolean {
    return this.#gaps.has(gap);
  }

  saves(gap: string): void {
    this.#gaps.set(gap, "saved");
  }

  confirms(gaps: readonly SessionMailGap[], handled: SessionHandled | null): void {
    for (const gap of gaps) this.#gaps.set(gapName(gap), "confirmed");
    this.#told = handled ?? this.#told;
  }

  isNewestTold(handled: SessionHandled | null, logs: readonly string[]): boolean {
    const owed = logs.map((log) => ({ log, newest: this.newestHandled(log) }));
    if (owed.every(({ newest }) => newest === undefined)) return true;
    return [this.#told, handled].some((told) => {
      if (told === null || !this.isHandled(told)) return false;
      const newest = this.newestHandled(told.log_id);
      return newest === undefined || told.log_seq >= newest;
    });
  }

  faultOfGaps(gaps: readonly SessionMailGap[]): string | undefined {
    const named = new Set(gaps.map(gapName));
    for (const gap of named) if (!this.#gaps.has(gap)) return "one was never saved";
    for (const [gap, at] of this.#gaps)
      if (at === "saved" && !named.has(gap)) return "a saved one is left out";
    return undefined;
  }
}
