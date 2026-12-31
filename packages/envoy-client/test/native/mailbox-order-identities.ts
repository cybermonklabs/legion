import type { SessionCopyId, SessionHandled, SessionPlace } from "@legion/contracts/envoy-native";
import type { Question } from "./mailbox-order-statements";
import { lowest, UnseenWords, type Word, type Words } from "./mailbox-order-unseen";

interface Message {
  readonly spots: SessionPlace[];
  readonly highest: Map<string, bigint>;
  readonly since: Map<string, bigint>;
  at: "heard" | "in hand" | "dropped" | "finished";
  canBeForgotten: boolean;
  here?: SessionPlace;
  handled?: SessionPlace;
}

type Shown = SessionPlace & { readonly message_id?: string };

interface Left {
  readonly id: string;
  readonly spot: SessionPlace;
}

function raises(numbers: Map<string, bigint>, store: string, seq: bigint): void {
  if (seq > (numbers.get(store) ?? 0n)) numbers.set(store, seq);
}

export class MailboxIdentities {
  bound?: bigint;
  own?: SessionPlace;
  pageLog?: string;
  #store = "";
  readonly #messages = new Map<string, Message>();
  readonly #spots = new Map<bigint, SessionPlace>();
  readonly #reading = new Map<bigint, string>();
  readonly #ends = new Set<bigint>();
  readonly #prefix = new Map<bigint, SessionPlace>();
  readonly #left = new Map<string, readonly Left[]>();
  readonly #shown = new Map<string, Map<bigint, Shown>>();
  readonly #endings = new Map<string, Map<bigint, SessionPlace>>();
  #kept: ReadonlySet<bigint> = new Set();
  #told = new Map<string, bigint>();
  #start?: bigint;
  readonly #unseen = new UnseenWords();

  get firstOpen(): bigint | undefined {
    const open = [...this.#reading].filter(([, id]) => this.at(id) !== "finished");
    return lowest(open.map(([seq]) => seq));
  }

  get firstHeld(): bigint | undefined {
    return this.#first(({ isSure, isFree }) => isSure && !isFree);
  }

  get words(): Words {
    const isUnseen = ({ id, isSure, isFree }: Word): boolean =>
      isSure && !isFree && this.at(id) !== "in hand";
    return {
      unseen: this.#first(isUnseen),
      doubtful: this.#first(
        ({ id, isSure, isFree }) => !isFree && (!isSure || this.#isElsewhere(id))
      ),
      missed: (number) => this.#unseen.missed(this.#store, number, isUnseen),
      ahead: this.#unseen.ahead(this.#store, isUnseen),
    };
  }

  at(id: string): Message["at"] | undefined {
    return this.#messages.get(id)?.at;
  }

  get owedPlace(): bigint | undefined {
    const seq = this.own?.seq;
    return seq === this.#start ? undefined : seq;
  }

  /** A place below one that is confirmed since the last page that showed it, and below something unfinished. */
  isPastPlace(seq: bigint): boolean {
    const isOver = (other: bigint | undefined): boolean => other !== undefined && other > seq;
    return !this.#kept.has(seq) && (isOver(this.firstOpen) || isOver(this.firstHeld));
  }

  confirmsPlace(place: bigint): void {
    this.#kept = new Set([...this.#kept].filter((seq) => seq >= place));
  }

  get highestPlace(): bigint {
    const { bound = -1n, firstOpen = bound + 1n, firstHeld = bound + 1n } = this;
    return [...this.#here.keys(), ...this.#prefix.keys()].reduce(
      (highest, seq) =>
        seq > highest && seq <= bound && seq < firstOpen && seq < firstHeld && this.placeAt(seq)
          ? seq
          : highest,
      -1n
    );
  }

  placeAt(seq: bigint): SessionPlace | undefined {
    if (this.#ends.has(seq)) return this.#spots.get(seq);
    const one = this.#here.get(seq);
    const isPlace = one?.message_id === undefined || this.at(one.message_id) === "finished";
    if (isPlace && one !== undefined) return one;
    return this.#prefix.get(seq) ?? this.#endings.get(this.#store)?.get(seq);
  }

  wasLeft(store: string): boolean {
    return this.#left.has(store);
  }

  changesMailbox(from: string | undefined, to: string | undefined): void {
    const open = [...this.#reading].flatMap(([seq, id]) => {
      const spot = this.#spots.get(seq);
      return this.at(id) === "in hand" && spot !== undefined ? [{ id, spot }] : [];
    });
    if (from !== undefined) this.#left.set(from, open);
    this.#store = to ?? "";
    this.bound = undefined;
    this.own = undefined;
    this.#spots.clear();
    this.#reading.clear();
    this.#ends.clear();
    this.#prefix.clear();
    this.#kept = new Set();
    this.#told.clear();
    for (const message of this.#messages.values()) {
      if (message.at === "dropped") message.at = "heard";
      message.here = undefined;
    }
    for (const { id, spot } of this.#left.get(this.#store) ?? []) {
      if (this.at(id) !== "in hand") continue;
      this.#spots.set(spot.seq, spot);
      this.#reading.set(spot.seq, id);
    }
  }

  /** A finished message is kept for its copies above either place: one that comes late at a passed number adds none. */
  hears(copy: SessionCopyId, store = this.#store, isPassed = false): Message {
    const message = this.#messages.get(copy.message_id) ?? {
      spots: [],
      highest: new Map<string, bigint>(),
      since: new Map<string, bigint>(),
      at: "heard" as const,
      canBeForgotten: false,
    };
    this.#messages.set(copy.message_id, message);
    message.spots.push(copy);
    if (!isPassed || message.at !== "finished")
      for (const numbers of [message.highest, message.since]) raises(numbers, store, copy.seq);
    return message;
  }

  misses(store: string, copies: readonly SessionCopyId[], moment: number): void {
    for (const { message_id: id, seq } of copies) {
      const message = this.#messages.get(id);
      const isKept = message?.at === "finished" && !message.canBeForgotten;
      if (isKept) continue;
      const isAway = this.#store !== store;
      this.#unseen.hears({ store, id, seq, moment, isSure: message?.at !== "finished", isAway });
    }
    this.advances();
  }

  goesOver(question: Question, through: bigint, copies: readonly SessionCopyId[]): void {
    const shown = new Set(copies.map(({ message_id }) => message_id));
    this.#unseen.goesOver(this.#store, question, through, (id, isCovered) => {
      if (!shown.has(id) && !isCovered) return "none";
      if (this.at(id) !== "in hand") return "over";
      return this.#isElsewhere(id) ? "free" : "none";
    });
  }

  shows(copy: SessionCopyId): void {
    this.hears(copy).here = copy;
    this.#spots.set(copy.seq, copy);
    this.#reading.set(copy.seq, copy.message_id);
    this.#here.set(copy.seq, copy);
    this.#kept = new Set([...this.#kept, copy.seq]);
  }

  begins(end: bigint, handled: SessionHandled | null, start: bigint | undefined): void {
    this.#start = start;
    this.#told = new Map(handled === null ? [] : [[handled.log_id, handled.log_seq]]);
    this.#ends.clear();
    for (const [seq, id] of this.#reading) if (this.at(id) !== "in hand") this.#reading.delete(seq);
    if (this.own !== undefined && this.own.seq > end) this.own = undefined;
  }

  endsAt(through: SessionPlace): void {
    const endings = this.#endings.get(this.#store) ?? new Map<bigint, SessionPlace>();
    this.#endings.set(this.#store, endings.set(through.seq, through));
    this.reaches(through);
  }

  reaches(spot: SessionPlace): void {
    this.#spots.set(spot.seq, spot);
    this.#ends.add(spot.seq);
    this.#kept = new Set([...this.#kept, spot.seq]);
    this.#here.set(spot.seq, { ...this.#here.get(spot.seq), ...spot });
    if (this.bound === undefined || spot.seq > this.bound) this.bound = spot.seq;
  }

  gives({ message_id: id, seq }: SessionCopyId): boolean {
    const message = this.#messages.get(id);
    if (message === undefined) return false;
    const isAllowed =
      message.at !== "in hand" && (message.at !== "finished" || message.canBeForgotten);
    if (message.canBeForgotten) {
      message.highest.clear();
      for (const [store, since] of message.since) message.highest.set(store, since);
    }
    this.#opens(message, id, seq);
    message.canBeForgotten = false;
    return isAllowed;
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
    this.#unseen.ends(id);
    if (handled !== undefined)
      message.handled = this.#isHere(handled) ? handled : (message.here ?? handled);
    this.advances();
  }

  advances(): void {
    if (this.bound === undefined) return;
    const finished = this.#before([this.firstOpen, this.firstHeld]);
    const own = finished.at(-1) ?? -1n;
    const doubtful = lowest([
      ...this.#elsewhere,
      this.#first(({ isSure, isFree }) => !isSure || isFree) ?? own + 1n,
    ]);
    this.own = own < (doubtful ?? own + 1n) ? this.#spots.get(own) : undefined;
    for (const seq of finished) {
      const spot = this.#spots.get(seq);
      if (spot !== undefined) this.#prefix.set(seq, spot);
    }
  }

  forgets(answered: bigint | undefined, isReadOpen: boolean): void {
    if (isReadOpen || answered === undefined) return;
    const own = this.highestPlace;
    for (const [id, message] of this.#messages) {
      const isHostHandled = message.at === "finished" && message.handled !== undefined;
      const highest = message.highest.get(this.#store);
      if (message.at === "in hand" || highest === undefined) continue;
      if (highest > answered || highest > own) continue;
      message.highest.delete(this.#store);
      message.since.delete(this.#store);
      if (!isHostHandled || message.canBeForgotten) continue;
      message.canBeForgotten = message.highest.size === 0;
      for (const [seq, spot] of this.#here)
        if (spot.message_id === id && seq <= answered) this.#prefix.set(seq, spot);
    }
  }

  isHandled({ message_id, log_id, log_seq }: SessionHandled): boolean {
    const message = this.#messages.get(message_id);
    return (
      message?.handled !== undefined &&
      message.spots.some((spot) => spot.log_id === log_id && spot.log_seq === log_seq)
    );
  }

  confirms(handled: SessionHandled | null): void {
    if (handled !== null) raises(this.#told, handled.log_id, handled.log_seq);
  }

  isNewestTold(handled: SessionHandled | null, log: string): boolean {
    if (this.pageLog !== log) return true;
    let newest = 0n;
    for (const { handled: spot } of this.#messages.values())
      if (spot?.log_id === log && spot.log_seq > newest) newest = spot.log_seq;
    const named = handled?.log_id === log ? handled.log_seq : 0n;
    return named >= newest || (this.#told.get(log) ?? 0n) >= newest;
  }

  #before(open: readonly (bigint | undefined)[]): readonly bigint[] {
    const { bound = -1n } = this;
    return [...new Set([...this.#reading.keys(), ...this.#ends])]
      .filter((seq) => seq <= bound && open.every((first) => first === undefined || seq < first))
      .sort((a, b) => (a < b ? -1 : 1));
  }

  get #here(): Map<bigint, Shown> {
    const here = this.#shown.get(this.#store) ?? new Map<bigint, Shown>();
    this.#shown.set(this.#store, here);
    return here;
  }

  #first(holds: (word: Word) => boolean): bigint | undefined {
    return this.#unseen.first(this.#store, holds);
  }

  /** The numbers here of the messages that are open as copies of another mailbox: a receipt may pass them or wait. */
  get #elsewhere(): readonly bigint[] {
    return [...this.#messages].flatMap(([id, { highest }]) => {
      const seq = highest.get(this.#store);
      return seq !== undefined && this.#isElsewhere(id) ? [seq] : [];
    });
  }

  #isElsewhere(id: string): boolean {
    return this.at(id) === "in hand" && ![...this.#reading.values()].includes(id);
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
}
