import type {
  SessionLiveCopy,
  SessionMailCopy,
  SessionMailPage,
  SessionMailRequest,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import type { Refused } from "./mailbox-order-host";
import { MailboxIdentities } from "./mailbox-order-identities";
import { MailboxNames } from "./mailbox-order-names";
import { PlaceJudge } from "./mailbox-order-places";
import { PageRest } from "./mailbox-order-rest";
import { type MailService, type Receipt, SESSION } from "./mailbox-order-service";
import {
  type Duty,
  type LiveGate,
  type Question,
  type ReadGate,
  STATEMENTS,
  type Statement,
  type Taken,
} from "./mailbox-order-statements";

/** Judges a library by requests, answers, what the host gets and says, and the service. */
export class MailboxJudge {
  readonly faults: string[] = [];
  store?: string;
  number?: bigint;
  readonly #known = new MailboxIdentities();
  readonly #places = new PlaceJudge(this.#known, (...fault) => this.fail(...fault));
  #dropped: { readonly id: string; readonly seq: bigint }[] = [];
  #reach = 0n;
  #top = 0n;
  readonly #tops = new Map<string, bigint>();
  readonly #rest = new PageRest();
  #reading = 0;
  #recovery = 0;
  #isRecovering = false;
  #turn = 0;
  readonly #names = new MailboxNames();

  get hasRead(): boolean {
    return this.#known.bound !== undefined;
  }

  follow(store: string | undefined): void {
    if (store === this.store) return;
    this.#names.leaves(this.store);
    if (this.store !== undefined) this.#tops.set(this.store, this.#top);
    this.#known.changesMailbox(this.store, store);
    this.store = store;
    this.number = undefined;
    this.#places.leavesMailbox();
    this.#reach = 0n;
    this.#top = this.#tops.get(store ?? "") ?? 0n;
    this.#dropped = [];
    this.#rest.clears();
    this.#turn += 1;
  }

  names(store: string): void {
    this.#names.names(store, this.store);
  }

  hears(seq: bigint): void {
    if (seq > this.#top) this.#top = seq;
    if (seq > (this.number ?? 0n) && seq > this.#reach) this.#reach = seq;
  }

  asks(
    request: Omit<SessionMailRequest, "request_id"> | undefined,
    gate: ReadGate
  ): Question | undefined {
    const duty = this.#readDuty(gate);
    if (request === undefined) {
      if (duty === "must") this.fail(this.#isRecovering ? "owed" : "read", "none goes");
      return undefined;
    }
    if (duty === "must not") this.fail("early", "one goes");
    const after = request.after.get(SESSION);
    const { reach = 0n } = request;
    const isSettling = this.#names.duty !== "must not" && after === undefined;
    if (after !== this.number && !isSettling)
      this.fail("number", `a read after ${after}, not ${this.number}`);
    if (reach < this.#reach && !isSettling) this.fail("reach", `${reach} for ${this.#reach}`);
    if (reach > this.#top) this.fail("reach", `${reach} was never heard of here`);
    if ((after !== undefined || reach > 0n) && request.mailbox_id !== this.store)
      this.fail("reach", "a number without its mailbox");
    return {
      isNumbered: after !== undefined,
      reading: this.#reading,
      recovery: this.#recovery,
      turn: this.#turn,
      heard: this.#names.heard,
      isFirst: this.number === undefined && this.#names.duty === "must not",
    };
  }

  page(question: Question, page: SessionMailPage, taken: Taken | undefined, now: number): void {
    const isOther = this.store !== undefined && page.mailbox_id !== this.store;
    const isOld =
      question.recovery !== this.#recovery ||
      (isOther ? question.isNumbered : question.reading !== this.#reading);
    const isDue = !isOther && question.turn === this.#turn;
    const through = page.through.get(SESSION);
    if (through === undefined) throw new Error("the service names each mailbox");
    const hasRest = page.more || page.retry_after_ms !== undefined;
    if (taken === undefined) {
      if (isDue) this.fail("read", "a page that counts is not taken");
      if (isOther) {
        if (!question.isNumbered) this.names(page.mailbox_id);
        return;
      }
      for (const copy of page.copies) this.#known.numbers(copy);
      if (isOld) this.#rest.doubtsOld(page, now);
      else if (hasRest || through.seq > (this.number ?? 0n)) this.#rest.doubts(page, now);
      return;
    }
    this.#isRecovering = false;
    if (isOld) this.fail("number", "a page of an older reading is taken");
    if (!isOther && question.isFirst && through.seq < (this.number ?? 0n))
      this.fail("number", `a second first page takes ${this.number} back to ${through.seq}`);
    this.follow(page.mailbox_id);
    this.#names.settles(question.heard, page.mailbox_id);
    this.#turn += 1;
    const isNew = this.number === undefined || !question.isNumbered;
    if (isNew) {
      this.number = undefined;
      this.#known.bound = undefined;
      this.#known.begins(through.seq, page.host_handled ?? null);
      const first = page.copies[0]?.seq ?? through.seq + 1n;
      if (first <= this.#places.answered) this.#places.goesBack();
    }
    if (isNew || isDue) this.#rest.takes(page, now);
    else if (hasRest || this.#rest.kind !== "none") this.#rest.doubts(page, now);
    this.#known.pageLog = page.log_id;
    this.#moves(through);
    this.#dropped = this.#dropped.filter(({ seq }) => seq > through.seq);
    for (const copy of page.copies) this.#known.shows(copy);
    this.#known.passes(through.seq, page.copies);
    const given = new Set(taken.copies.map(({ message_id }) => message_id));
    for (const { message_id: id, seq } of page.copies) {
      if (seq > this.#top) this.#top = seq;
      if (given.has(id)) continue;
      const at = this.#known.at(id);
      if (at === "finished") this.#known.passesOver(id);
      else if (at !== "in hand") this.fail("given", id);
    }
    for (const copy of taken.copies)
      if (!this.#known.gives(copy)) this.fail("twice", copy.message_id);
    if (taken.gaps.some((gap) => this.#known.isSaved(gap))) this.fail("gap", "one comes again");
    this.#known.advances();
  }

  live(live: SessionLiveCopy, kind: string, gate: LiveGate): void {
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
    if (!isTaken && isHeard && copy.seq > (this.number ?? 0n))
      this.#dropped.push({ id, seq: copy.seq });
    if (!isHeard) return;
    this.#known.hears(copy);
    this.hears(copy.seq);
    if (!isTaken) return;
    this.#known.shows(copy);
    this.#moves(copy);
    if (kind === "known") this.#known.passesOver(id);
    else if (!this.#known.gives(copy)) this.fail("twice", id);
    this.#known.advances();
  }

  finishes(id: string, handled?: SessionPlace): void {
    this.#known.finishes(id, handled);
  }

  refuses(id: string, seq: bigint): void {
    this.#known.refuses(id, seq);
  }

  saves(gap: string): void {
    this.#known.saves(gap);
  }

  drops(copies: readonly { readonly store: string; readonly copy: Refused }[]): void {
    for (const { store, copy } of copies) {
      this.#known.drops(copy.message_id);
      if (store === this.store && copy.seq > this.#reach) this.#reach = copy.seq;
    }
  }

  readsAnew(): void {
    if (this.number !== undefined) this.#reading += 1;
    this.#restarts(true);
  }

  recovers(): void {
    this.#recovery += 1;
    this.#isRecovering = true;
    this.#turn += 1;
  }

  connects(): void {
    this.#places.connects();
    this.cuts();
  }

  cuts(): void {
    this.forgets(false);
    this.#reading += 1;
    this.#known.bound = undefined;
    this.#restarts(false);
  }

  receipt(receipt: Receipt | undefined, log: string, isSafe: boolean, now: number): void {
    this.#places.receipt(receipt, log, isSafe, now);
  }

  answers(receipt: Receipt, place: bigint, now: number): void {
    this.#known.confirms(receipt.gaps, receipt.store === this.store ? receipt.handled : null);
    this.#places.answers(receipt, place, this.store, now);
  }

  loses(now: number): void {
    this.#places.loses(now);
  }

  forgets(isReadOpen: boolean): void {
    this.#known.forgets(this.#places.answered, isReadOpen);
  }

  settles(phase: number, service: MailService, since: bigint, isAtRest: boolean): void {
    if (this.faults.length > 0) return;
    const after = ["with no word from outside", "after a heartbeat", "on a new connection"][phase];
    if (!isAtRest) this.fail("rest", `it goes on and on ${after}`);
    if (this.#isRecovering) this.fail("rest", `the recovery has no page ${after}`);
    if (this.#known.firstOpen !== undefined) this.fail("rest", `one is unfinished ${after}`);
    if (this.#reach > (this.number ?? 0n)) this.fail("rest", `a number is not reached ${after}`);
    const isOwed = (id: string, seq: bigint): boolean =>
      this.#known.at(id) !== "finished" && service.visible.some((copy) => copy.seq === seq);
    for (const { id, seq } of this.#dropped)
      if (this.store === service.store && seq > service.place && isOwed(id, seq))
        this.fail("rest", `${id} came live and is not given ${after}`);
    if (phase === 0) return;
    for (const { message_id: id, seq } of service.visible)
      if (seq > since && isOwed(id, seq)) this.fail("rest", `${id} is not given ${after}`);
    const isTold = service.showsFall(phase === 2);
    if (isTold && service.place < service.last)
      this.fail("rest", `the place stays behind ${after}`);
    if (service.gaps.length > 0) this.fail("rest", `a gap stays open ${after}`);
  }

  fail(statement: Statement, detail: string): void {
    this.faults.push(`${STATEMENTS[statement]} (${detail})`);
  }

  #readDuty({ now, hasWaiting, isFree, gaps, until }: ReadGate): Duty {
    const hold = this.#rest.holds(now);
    if (this.number === undefined) {
      if (now < until || hold === "yes") return "must not";
      return hold === "no" ? "must" : "may";
    }
    const isHeld = hasWaiting || !isFree;
    if (this.#names.duty === "must") return isHeld || hold !== "no" ? "may" : "must";
    if (isHeld || hold === "yes") return this.#names.duty;
    if (hold === "perhaps") return "may";
    const isAsked = this.#reach > this.number || gaps || this.#isRecovering;
    if (isAsked || this.#rest.kind === "stands") return "must";
    return this.#rest.kind === "unsure" || this.#top > this.number ? "may" : this.#names.duty;
  }

  #liveDuty(store: string, copy: SessionMailCopy, gate: LiveGate): Duty {
    const isNext = store === this.store && copy.before !== undefined && copy.before === this.number;
    if (!isNext || !gate.isFree || gate.hasWaiting || !gate.isOfList) return "must not";
    if (this.#rest.kind === "unsure" || this.#names.duty !== "must not") return "may";
    return this.#rest.kind === "none" ? "must" : "must not";
  }

  #moves(spot: SessionPlace): void {
    if (spot.seq > this.#top) this.#top = spot.seq;
    if (this.number === undefined || spot.seq > this.number) this.number = spot.seq;
    this.#known.reaches(spot);
    if (this.#reach <= this.number) this.#reach = 0n;
  }

  #restarts(isFirm: boolean): void {
    this.#rest.restarts(isFirm);
    this.number = undefined;
    this.#turn += 1;
  }
}
