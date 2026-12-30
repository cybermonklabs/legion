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
  since: bigint;
  at: "heard" | "in hand" | "dropped" | "finished";
  canBeForgotten: boolean;
  here?: SessionPlace;
  isOwed: boolean;
  handled?: SessionPlace;
}

/**
 * What a library can know of messages and places, from what it was shown and what its host said. With a message that
 * it may forget it may forget the numbers too, so `since` counts anew from there. One handled under the present log
 * is newer than all from the logs before it, and of those nobody knows the order. Nobody knows it either while the
 * list and the last page name different logs.
 */
export class MailboxIdentities {
  bound?: bigint;
  own?: SessionPlace;
  pageLog?: string;
  readonly #messages = new Map<string, Message>();
  readonly #spots = new Map<bigint, SessionPlace>();
  readonly #reading = new Map<bigint, string>();
  readonly #ends = new Set<bigint>();
  readonly #gaps = new Map<string, "saved" | "confirmed">();
  readonly #left = new Map<
    string,
    readonly { readonly id: string; readonly spot: SessionPlace }[]
  >();
  #told: SessionHandled | null = null;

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

  changesMailbox(from: string | undefined, to: string | undefined): void {
    const open = [...this.#reading].flatMap(([seq, id]) => {
      const spot = this.#spots.get(seq);
      return this.at(id) === "in hand" && spot !== undefined ? [{ id, spot }] : [];
    });
    if (from !== undefined) this.#left.set(from, open);
    this.bound = undefined;
    this.own = undefined;
    this.#spots.clear();
    this.#reading.clear();
    this.#ends.clear();
    this.#told = null;
    for (const [id, message] of this.#messages) {
      if (message.at !== "finished" && message.at !== "in hand") this.#messages.delete(id);
      message.highest = 0n;
      message.since = 0n;
      message.here = undefined;
      message.isOwed = false;
    }
    for (const { id, spot } of this.#left.get(to ?? "") ?? []) {
      if (this.at(id) !== "in hand") continue;
      this.#spots.set(spot.seq, spot);
      this.#reading.set(spot.seq, id);
    }
  }

  hears(copy: SessionMailCopy): Message {
    const message = this.#messages.get(copy.message_id) ?? {
      spots: [],
      highest: 0n,
      since: 0n,
      at: "heard" as const,
      canBeForgotten: false,
      isOwed: false,
    };
    this.#messages.set(copy.message_id, message);
    message.spots.push(copy);
    if (copy.seq > message.highest) message.highest = copy.seq;
    if (copy.seq > message.since) message.since = copy.seq;
    return message;
  }

  numbers({ message_id: id, seq }: SessionMailCopy): void {
    const message = this.#messages.get(id);
    if (message === undefined || seq <= message.highest) return;
    const isKnown = message.at === "finished" || message.at === "in hand" || message.highest > 0n;
    if (isKnown) message.highest = seq;
  }

  shows(copy: SessionMailCopy): void {
    this.hears(copy).here = copy;
    this.#spots.set(copy.seq, copy);
    this.#reading.set(copy.seq, copy.message_id);
  }

  passes(end: bigint, copies: readonly SessionMailCopy[]): void {
    const shown = new Set(copies.map(({ message_id: id }) => id));
    for (const [id, message] of this.#messages) {
      const isOpen = message.at === "heard" || message.at === "dropped";
      if (isOpen && message.highest <= end && !shown.has(id)) message.highest = 0n;
    }
  }

  begins(end: bigint, handled: SessionHandled | null): void {
    this.#told = handled;
    this.#ends.clear();
    for (const [seq, id] of this.#reading) if (this.at(id) !== "in hand") this.#reading.delete(seq);
    if (this.own !== undefined && this.own.seq > end) this.own = undefined;
  }

  reaches(spot: SessionPlace): void {
    this.#spots.set(spot.seq, spot);
    this.#ends.add(spot.seq);
    if (this.bound === undefined || spot.seq > this.bound) this.bound = spot.seq;
  }

  gives({ message_id: id, seq }: SessionMailCopy): boolean {
    const message = this.#messages.get(id);
    if (message === undefined) return false;
    const isAllowed =
      message.at !== "in hand" && (message.at !== "finished" || message.canBeForgotten);
    if (message.canBeForgotten) message.highest = message.since;
    this.#opens(message, id, seq);
    message.canBeForgotten = false;
    return isAllowed;
  }

  passesOver(id: string): void {
    const message = this.#messages.get(id);
    if (message !== undefined) message.canBeForgotten = false;
  }

  refuses(id: string, seq: bigint): void {
    const message = this.#messages.get(id);
    if (message !== undefined) this.#opens(message, id, seq);
    this.advances();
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
    if (handled !== undefined)
      message.handled = this.#isHere(handled) ? handled : (message.here ?? handled);
    message.isOwed = handled !== undefined && message.here !== undefined;
    this.advances();
  }

  advances(): void {
    const { bound, firstOpen } = this;
    if (bound === undefined) return;
    if (this.own !== undefined && firstOpen !== undefined && this.own.seq >= firstOpen)
      this.own = undefined;
    let end = firstOpen === undefined || firstOpen > bound ? bound : undefined;
    if (end === undefined)
      for (const seq of [...this.#reading.keys(), ...this.#ends])
        if (seq < (firstOpen ?? 0n) && seq > (end ?? -1n)) end = seq;
    if (end !== undefined && end > (this.own?.seq ?? -1n)) this.own = this.#spots.get(end);
  }

  forgets(answered: bigint, isReadOpen: boolean): void {
    if (isReadOpen) return;
    const { firstOpen } = this;
    for (const message of this.#messages.values()) {
      const { at, highest } = message;
      if (at !== "finished" || highest === 0n || highest > answered) continue;
      const isRead =
        highest <= (this.bound ?? -1n) && (firstOpen === undefined || highest < firstOpen);
      if (message.canBeForgotten || (!isRead && highest > (this.own?.seq ?? -1n))) continue;
      message.canBeForgotten = true;
      message.since = 0n;
    }
  }

  isHandled({ message_id, log_id, log_seq }: SessionHandled): boolean {
    const message = this.#messages.get(message_id);
    return (
      message?.handled !== undefined &&
      message.spots.some((spot) => spot.log_id === log_id && spot.log_seq === log_seq)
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

  isNewestTold(handled: SessionHandled | null, log: string): boolean {
    const done = [...this.#messages].filter(([, one]) => one.here && one.handled);
    const owed = done.flatMap(([id, { isOwed, handled: spot }]) =>
      isOwed && spot !== undefined ? [{ id, spot }] : []
    );
    const logs = new Set(done.flatMap(([, { spots }]) => spots.map(({ log_id }) => log_id)));
    const isOrdered = logs.size < 2 || owed.some(({ spot }) => spot.log_id === log);
    if (owed.length === 0 || !isOrdered || this.pageLog !== log) return true;
    const isCovered = (told: SessionHandled): boolean =>
      owed.every(({ id, spot }) => {
        if (id === told.message_id) return true;
        return told.log_id === spot.log_id ? spot.log_seq <= told.log_seq : spot.log_id !== log;
      });
    return [this.#told, handled].some((told) => told !== null && isCovered(told));
  }

  #isHere({ seq, log_id, log_seq }: SessionPlace): boolean {
    const spot = this.#spots.get(seq);
    return spot?.log_id === log_id && spot.log_seq === log_seq;
  }

  #opens(message: Message, id: string, seq: bigint): void {
    if (message.at === "finished")
      for (const [at, other] of this.#reading)
        if (other === id && at < seq) this.#reading.delete(at);
    message.at = "in hand";
  }

  faultOfGaps(gaps: readonly SessionMailGap[]): string | undefined {
    const named = new Set(gaps.map(gapName));
    for (const gap of named) if (!this.#gaps.has(gap)) return "one was never saved";
    for (const [gap, at] of this.#gaps)
      if (at === "saved" && !named.has(gap)) return "a saved one is left out";
    return undefined;
  }
}
