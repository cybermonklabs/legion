import type {
  SessionLiveCopy,
  SessionMailCopy,
  SessionMailPage,
  SessionMailRequest,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import { MailboxIdentities } from "./mailbox-order-identities";
import { type MailService, type Receipt, SESSION } from "./mailbox-order-service";

/** What must not happen, and what has to happen by when, in pairs. */
export const STATEMENTS = {
  twice: "1a: what the host has, or is done with, is not given again under any number",
  given: "1b: a copy that a page shows and that is not known goes to the host with that page",
  gated: "2a: no live copy is taken that does not follow the number, or while a gate stands",
  live: "2b: a live copy that follows the number is taken at once, and a known one moves it",
  early: "3a: no read goes that nothing asks for, before a wait ends, or behind a full row",
  read: "3b: a read goes, and its page counts, as soon as a reason stands and nothing holds it",
  number: "3c: a number never falls within a reading, and an older reading ends no newer one",
  reach: "3d: each read names the highest number heard of, and none of another mailbox",
  passed: "4a: no receipt passes an unfinished copy or the reading, or names an invented place",
  told: "4b: the end of what is finished is told, whatever the service has answered",
  handled: "4c: `handled` names a message that this host handled, and the newest one is told",
  first: "5: no receipt goes before the first page of a connection",
  gap: "9: a saved gap is not given again, and the next receipt names the saved ones alone",
  rest: "1 to 5: the library comes to rest with all mail given, finished and told",
} as const;

/** What stands when a live copy comes. */
export interface Gate {
  readonly now: number;
  readonly isFree: boolean;
  readonly hasWaiting: boolean;
}

/** A read as it went out: its reading, and which mailboxes had been heard of. */
export interface Question {
  readonly isNumbered: boolean;
  readonly reading: number;
  readonly turn: number;
  readonly heard: number;
}

/** What the library made of a page. */
export interface Taken {
  readonly copies: readonly SessionMailCopy[];
  readonly gaps: readonly string[];
}

type Duty = "must" | "may" | "must not";
type Rest = "none" | "more" | "unsure" | { from: number; to: number; isFirm: boolean };

function restOf({ more, retry_after_ms: ms }: SessionMailPage, now: number): Rest {
  if (ms === undefined) return more ? "more" : "none";
  return { from: now + ms, to: now + ms * 1.25, isFirm: true };
}

/** Judges a library by requests, answers, what the host gets and says, and the service. */
export class MailboxJudge {
  readonly faults: string[] = [];
  store?: string;
  /** The end of the present reading. Without one, the next read goes from the service's place. */
  number?: bigint;
  readonly #known = new MailboxIdentities();
  #dropped: { readonly store: string; readonly id: string; readonly seq: bigint }[] = [];
  #answered = 0n;
  #reach = 0n;
  #top = 0n;
  #rest: Rest = "none";
  #doubt = 0;
  #reading = 0;
  #turn = 0;
  /** The mailbox that was named beside the library's own, and whether a fresh read is owed for it. */
  #other?: string;
  #settling: Duty = "must not";
  #heard = 0;

  get hasRead(): boolean {
    return this.#known.bound !== undefined;
  }

  follow(store: string | undefined): void {
    if (store === this.store) return;
    this.store = store;
    this.number = undefined;
    this.#known.leavesMailbox();
    this.#answered = 0n;
    this.#reach = 0n;
    this.#top = 0n;
    this.#rest = "none";
    this.#turn += 1;
  }

  /** Something names this mailbox. Only a fresh read from the place tells which of two is the present one. */
  names(store: string): void {
    if (store === this.store) {
      if (this.#settling === "must") this.#settling = "may";
      return;
    }
    this.#other = store;
    this.#settling = "must";
    this.#heard += 1;
  }

  hears(seq: bigint): void {
    if (seq > this.#top) this.#top = seq;
    if (seq > (this.number ?? 0n) && seq > this.#reach) this.#reach = seq;
  }

  asks(
    request: Omit<SessionMailRequest, "request_id"> | undefined,
    gate: Gate & { readonly gaps: boolean; readonly until: number }
  ): Question | undefined {
    const duty = this.#readDuty(gate);
    if (request === undefined) {
      if (duty === "must") this.fail("read", "none goes");
      return undefined;
    }
    if (duty === "must not") this.fail("early", "one goes");
    const after = request.after.get(SESSION);
    const { reach = 0n } = request;
    const isSettling = this.#settling !== "must not" && after === undefined;
    if (after !== this.number && !isSettling)
      this.fail("number", `a read after ${after}, not ${this.number}`);
    if (reach < this.#reach && !isSettling) this.fail("reach", `${reach} for ${this.#reach}`);
    if (reach > this.#top) this.fail("reach", `${reach} was never heard of here`);
    if ((after !== undefined || reach > 0n) && request.mailbox_id !== this.store)
      this.fail("reach", "a number without its mailbox");
    const isNumbered = after !== undefined;
    return { isNumbered, reading: this.#reading, turn: this.#turn, heard: this.#heard };
  }

  page(question: Question, page: SessionMailPage, taken: Taken | undefined, now: number): void {
    const isOther = this.store !== undefined && page.mailbox_id !== this.store;
    const isOld = isOther ? question.isNumbered : question.reading !== this.#reading;
    const isDue = !isOther && question.turn === this.#turn;
    const through = page.through.get(SESSION);
    if (through === undefined) throw new Error("the service names each mailbox");
    const rest = restOf(page, now);
    if (taken === undefined) {
      if (isDue) this.fail("read", "a page that counts is not taken");
      if (isOther && !question.isNumbered) this.names(page.mailbox_id);
      if (!isOther && (rest !== "none" || (!isOld && through.seq > (this.number ?? 0n))))
        this.#doubts(rest, now);
      if (!isOther && isOld && typeof rest === "object") {
        this.#doubts(rest, now);
        this.#rest = { ...rest, isFirm: false };
      }
      return;
    }
    if (isOld) this.fail("number", "a page of an older reading is taken");
    this.follow(page.mailbox_id);
    if (question.heard === this.#heard) this.#settling = "must not";
    else if (this.#settling === "must" && page.mailbox_id === this.#other) this.#settling = "may";
    this.#turn += 1;
    const isNew = this.number === undefined || !question.isNumbered;
    if (isNew) {
      this.number = undefined;
      this.#known.bound = undefined;
      this.#known.begins(through.seq, page.host_handled ?? null);
    }
    if (isNew || isDue) this.#rest = rest;
    else if (rest !== "none" || this.#rest !== "none") this.#doubts(rest, now);
    this.#moves(through);
    for (const copy of page.copies) this.#known.shows(copy);
    const given = new Set(taken.copies.map(({ message_id }) => message_id));
    for (const { message_id: id, seq } of page.copies) {
      if (seq > this.#top) this.#top = seq;
      if (given.has(id)) continue;
      const at = this.#known.at(id);
      if (at === "finished") this.#known.passesOver(id);
      else if (at !== "in hand") this.fail("given", id);
    }
    for (const { message_id: id } of taken.copies)
      if (!this.#known.gives(id)) this.fail("twice", id);
    if (taken.gaps.some((gap) => this.#known.isSaved(gap))) this.fail("gap", "one comes again");
    this.#known.advances();
  }

  live(live: SessionLiveCopy, kind: string, gate: Gate & { readonly isOfList: boolean }): void {
    const { copy, mailbox_id: store } = live;
    const isTaken = kind === "give" || kind === "known";
    const isHeard = store === this.store && kind !== "mailbox";
    if (copy.kind === "gap") {
      if (isTaken) this.fail("gated", "fan-out's gap");
      if (isHeard) this.hears(copy.seq);
      return;
    }
    const id = copy.message_id;
    const duty = this.#liveDuty(store, copy, gate);
    if (isTaken && duty === "must not") this.fail("gated", id);
    if (!isTaken && duty === "must") this.fail("live", id);
    if (!isTaken && isHeard) this.#dropped.push({ store, id, seq: copy.seq });
    if (!isHeard) return;
    this.#known.hears(copy);
    this.hears(copy.seq);
    if (!isTaken) return;
    this.#known.shows(copy);
    this.#moves(copy);
    if (kind === "known") this.#known.passesOver(id);
    else if (!this.#known.gives(id)) this.fail("twice", id);
    this.#known.advances();
  }

  finishes(id: string, handled?: SessionPlace): void {
    this.#known.finishes(id, handled);
  }

  refuses(id: string): void {
    this.#known.refuses(id);
  }

  saves(gap: string): void {
    this.#known.saves(gap);
  }

  /** Copies that the host does not have any more wait for a new reading. */
  drops(copies: readonly { readonly store: string; readonly copy: SessionMailCopy }[]): void {
    for (const { store, copy } of copies) {
      this.#known.drops(copy.message_id);
      if (store === this.store && copy.seq > this.#reach) this.#reach = copy.seq;
    }
  }

  /** The reading goes back to the service's place. A wait that the service named stands. */
  readsAnew(): void {
    if (this.number !== undefined) this.#reading += 1;
    this.#restarts(true);
  }

  /** A new connection can read at once, or keep a wait that the service named. */
  cuts(): void {
    this.forgets(false);
    this.#reading += 1;
    this.#known.bound = undefined;
    this.#restarts(false);
  }

  /** `receipt` is absent where the library has nothing to say. `logs` are its own and the service's. */
  receipt(receipt: Receipt | undefined, logs: readonly string[], isSafe: boolean): void {
    const { spot, handled = null, gaps = [] } = receipt ?? {};
    const { bound, own, firstOpen } = this.#known;
    if (bound === undefined) {
      if (receipt !== undefined) this.fail("first", "one goes");
      return;
    }
    if (!isSafe) this.fail("passed", "the library's own check stops it");
    if (spot !== undefined) {
      const known = this.#known.spotAt(spot.seq);
      if (spot.seq >= (firstOpen ?? spot.seq + 1n)) this.fail("passed", "a copy is unfinished");
      if (spot.seq > bound) this.fail("passed", "the reading is not there yet");
      if (spot.seq !== 0n && (known?.log_seq !== spot.log_seq || known.log_id !== spot.log_id))
        this.fail("passed", "it is not that copy's own place in the log");
    }
    const place = receipt === undefined ? this.#answered : (spot?.seq ?? -1n);
    if (own !== undefined && own.seq > place) this.fail("told", `${own.seq} is left out`);
    if (!this.#known.isNewestTold(handled, logs)) this.fail("handled", "the newest is left out");
    if (handled !== null && !this.#known.isHandled(handled))
      this.fail("handled", `${handled.message_id} was not handled`);
    const fault = this.#known.faultOfGaps(gaps);
    if (fault !== undefined) this.fail("gap", fault);
  }

  answers({ store, handled, gaps }: Receipt, place: bigint): void {
    this.#known.confirms(gaps, store === this.store ? handled : null);
    if (store === this.store) this.#answered = place;
  }

  forgets(isReadOpen: boolean): void {
    this.#known.forgets(this.#answered, isReadOpen);
  }

  /** All that was heard of is done after phase 0, and all that the service has after each later one. */
  settles(phase: number, service: MailService, since: bigint, isAtRest: boolean): void {
    if (this.faults.length > 0) return;
    const after = ["with no word from outside", "after a heartbeat", "on a new connection"][phase];
    if (!isAtRest) this.fail("rest", `it goes on and on ${after}`);
    if (this.#known.firstOpen !== undefined) this.fail("rest", `one is unfinished ${after}`);
    if (this.#reach > (this.number ?? 0n)) this.fail("rest", `a number is not reached ${after}`);
    const isOwed = (id: string, seq: bigint): boolean =>
      this.#known.at(id) !== "finished" && service.visible.some((copy) => copy.seq === seq);
    for (const { store, id, seq } of this.#dropped)
      if (store === service.store && seq > service.place && isOwed(id, seq))
        this.fail("rest", `${id} came live and is not given ${after}`);
    if (phase === 0) return;
    for (const { message_id: id, seq } of service.visible)
      if (seq > since && isOwed(id, seq)) this.fail("rest", `${id} is not given ${after}`);
    if (service.place < service.last) this.fail("rest", `the place stays behind ${after}`);
    if (service.gaps.length > 0) this.fail("rest", `a gap stays open ${after}`);
  }

  fail(statement: keyof typeof STATEMENTS, detail: string): void {
    this.faults.push(`${STATEMENTS[statement]} (${detail})`);
  }

  #readDuty(gate: Gate & { readonly gaps: boolean; readonly until: number }): Duty {
    const rest = this.#rest;
    const { now } = gate;
    const isWaiting = typeof rest === "object" && now < rest.to;
    if (this.number === undefined) {
      if (now < gate.until) return "must not";
      if (!isWaiting) return rest === "unsure" ? "may" : "must";
      return rest.isFirm && now < rest.from ? "must not" : "may";
    }
    const isHeld = gate.hasWaiting || !gate.isFree;
    if (this.#settling === "must") return isHeld || isWaiting || rest === "unsure" ? "may" : "must";
    if (isHeld) return this.#settling;
    if (rest === "unsure" || (isWaiting && now >= rest.from)) return "may";
    if (isWaiting) return this.#settling;
    const isAsked = rest !== "none" || gate.gaps || this.#reach > this.number;
    return isAsked ? "must" : this.#settling;
  }

  #liveDuty(
    store: string,
    copy: SessionMailCopy,
    gate: Gate & { readonly isOfList: boolean }
  ): Duty {
    const isNext = store === this.store && copy.before !== undefined && copy.before === this.number;
    if (!isNext || !gate.isFree || gate.hasWaiting || !gate.isOfList) return "must not";
    if (this.#rest === "unsure" || this.#settling !== "must not") return "may";
    return this.#rest === "none" ? "must" : "must not";
  }

  #moves(spot: SessionPlace): void {
    if (this.number === undefined || spot.seq > this.number) this.number = spot.seq;
    this.#known.reaches(spot);
    if (this.#reach <= this.number) this.#reach = 0n;
  }

  /** The library can note, or drop, what a second answer to the same reading says of the rest. */
  #doubts(rest: Rest, now: number): void {
    const ends = [this.#rest, rest].map((one) => (typeof one === "object" ? one.to : now));
    this.#doubt = Math.max(this.#doubt, ...ends);
    this.#rest = "unsure";
  }

  #restarts(isFirm: boolean): void {
    const rest = this.#rest === "unsure" ? { from: 0, to: this.#doubt, isFirm } : this.#rest;
    this.#rest = typeof rest === "string" ? "none" : { ...rest, isFirm: rest.isFirm && isFirm };
    this.number = undefined;
    this.#turn += 1;
  }
}
