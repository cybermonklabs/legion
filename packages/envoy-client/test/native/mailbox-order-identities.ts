import type { SessionCopyId, SessionHandled, SessionPlace } from "@legion/contracts/envoy-native";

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
  #told = new Map<string, bigint>();
  #start?: bigint;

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

  get owedPlace(): bigint | undefined {
    const seq = this.own?.seq;
    return seq === this.#start ? undefined : seq;
  }

  get highestPlace(): bigint {
    const { bound = -1n, firstOpen = bound + 1n } = this;
    return [...this.#here.keys(), ...this.#prefix.keys()].reduce(
      (highest, seq) =>
        seq > highest && seq <= bound && seq < firstOpen && this.placeAt(seq) ? seq : highest,
      -1n
    );
  }

  placeAt(seq: bigint): SessionPlace | undefined {
    if (this.#ends.has(seq)) return this.#spots.get(seq);
    const one = this.#here.get(seq);
    const isPlace = one?.message_id === undefined || this.at(one.message_id) === "finished";
    return isPlace && one !== undefined ? one : this.#prefix.get(seq);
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

  hears(copy: SessionCopyId, store = this.#store): Message {
    const message = this.#messages.get(copy.message_id) ?? {
      spots: [],
      highest: new Map<string, bigint>(),
      since: new Map<string, bigint>(),
      at: "heard" as const,
      canBeForgotten: false,
    };
    this.#messages.set(copy.message_id, message);
    message.spots.push(copy);
    raises(message.highest, store, copy.seq);
    raises(message.since, store, copy.seq);
    return message;
  }

  shows(copy: SessionCopyId): void {
    this.hears(copy).here = copy;
    this.#spots.set(copy.seq, copy);
    this.#reading.set(copy.seq, copy.message_id);
    this.#here.set(copy.seq, copy);
  }

  begins(end: bigint, handled: SessionHandled | null, start: bigint | undefined): void {
    this.#start = start;
    this.#told = new Map(handled === null ? [] : [[handled.log_id, handled.log_seq]]);
    this.#ends.clear();
    for (const [seq, id] of this.#reading) if (this.at(id) !== "in hand") this.#reading.delete(seq);
    if (this.own !== undefined && this.own.seq > end) this.own = undefined;
  }

  reaches(spot: SessionPlace): void {
    this.#spots.set(spot.seq, spot);
    this.#ends.add(spot.seq);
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
    if (handled !== undefined)
      message.handled = this.#isHere(handled) ? handled : (message.here ?? handled);
    this.advances();
  }

  advances(): void {
    const { bound, firstOpen } = this;
    if (bound === undefined) return;
    let end = firstOpen === undefined || firstOpen > bound ? bound : undefined;
    if (end === undefined)
      for (const seq of [...this.#reading.keys(), ...this.#ends, ...this.#prefix.keys()])
        if (seq < (firstOpen ?? 0n) && seq <= bound && seq > (end ?? -1n)) end = seq;
    this.own = end === undefined ? undefined : (this.#spots.get(end) ?? this.#prefix.get(end));
    if (end === undefined) return;
    for (const seq of [...this.#reading.keys(), ...this.#ends]) {
      const spot = this.#spots.get(seq);
      if (seq <= end && spot !== undefined) this.#prefix.set(seq, spot);
    }
  }

  forgets(answered: bigint | undefined, isReadOpen: boolean): void {
    if (isReadOpen || answered === undefined) return;
    const own = this.highestPlace;
    for (const message of this.#messages.values()) {
      const isHostHandled = message.at === "finished" && message.handled !== undefined;
      const highest = message.highest.get(this.#store);
      if (!isHostHandled || message.canBeForgotten || highest === undefined) continue;
      if (highest > answered || highest > own) continue;
      message.canBeForgotten = true;
      message.since.clear();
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

  get #here(): Map<bigint, Shown> {
    const here = this.#shown.get(this.#store) ?? new Map<bigint, Shown>();
    this.#shown.set(this.#store, here);
    return here;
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
