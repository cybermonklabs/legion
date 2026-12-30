import type {
  SessionLiveCopy,
  SessionMailCopy,
  SessionMailPage,
} from "@legion/contracts/envoy-native";
import {
  acknowledge,
  complete,
  confirmIn,
  cut,
  isComplete,
  isNext,
  type Mailbox,
  newMailbox,
  otherMailbox,
  type ReadCall,
  readWanted,
  reread,
  saveGap,
  takePage,
} from "../../src/native/mailbox";
import { MailboxHost, MailboxReceipts } from "./mailbox-order-host";
import { MailboxJudge, type Question } from "./mailbox-order-judge";
import { gapName, MailService, SESSION } from "./mailbox-order-service";

const TURNS_MAX = 400;

interface Read {
  readonly demand: ReadCall;
  readonly question: Question;
  readonly isForGaps: boolean;
  readonly answer?: SessionMailPage | { readonly other: string };
}

/** One program's mailbox between a service that can lose, repeat and restore, and a host that answers when it likes. */
export class MailboxOrder {
  readonly service = new MailService();
  readonly #judge = new MailboxJudge();
  readonly #host = new MailboxHost();
  readonly #receipts = new MailboxReceipts();
  #mailbox: Mailbox = newMailbox(SESSION);
  #firstList = { log_id: this.service.log, list_seq: this.service.list };
  #log = this.service.log;
  #live: SessionLiveCopy[] = [];
  #reads: readonly Read[] = [];
  #isGapDue = false;
  #pause = 0;
  #now = 0;

  get faults(): readonly string[] {
    return this.#judge.faults;
  }

  get openReads(): number {
    return this.#reads.length;
  }

  passes(ms: number): boolean {
    this.#now += ms;
    this.#host.gives(this.#now);
    return true;
  }

  /** The copy is on its way on the live subject. */
  sends(live: SessionLiveCopy | undefined): boolean {
    if (live !== undefined) this.#live.push(live);
    return live !== undefined;
  }

  loses(): boolean {
    return this.#live.shift() !== undefined;
  }

  arrives(): boolean {
    const live = this.#live.shift();
    if (live === undefined) return false;
    const { copy, mailbox_id: store } = live;
    this.#judge.names(store);
    const id = copy.kind === "gap" ? undefined : copy.message_id;
    const gate = this.#host.gate(this.#now);
    const next = isNext(this.#mailbox, live, {
      ...gate,
      firstList: this.#firstList,
      isOwn: true,
      isKnown: id !== undefined && this.#isKnown(id),
    });
    this.#mailbox = next.state;
    this.#follows();
    const isOfList =
      copy.kind !== "gap" &&
      copy.log_id === this.#firstList.log_id &&
      (copy.list_seq ?? 0n) >= this.#firstList.list_seq;
    this.#judge.live(live, next.kind, { ...gate, isOfList });
    if (copy.kind !== "gap" && next.kind === "give")
      this.#host.takes({ gaps: [], copies: [copy] }, store, this.#now);
    if (copy.kind !== "gap" && next.kind === "known") this.#refusesAgain([copy], store);
    if (next.kind === "list") {
      this.#signsIn();
      this.#mailbox = cut(this.#mailbox);
      this.#judge.cuts();
    }
    return this.#ends();
  }

  asks(): boolean {
    const gate = { ...this.#host.gate(this.#now), gaps: this.#isGapDue, until: this.#pause };
    const demand = readWanted(this.#mailbox, gate);
    const question = this.#judge.asks(demand, gate);
    if (demand === undefined || question === undefined) return false;
    const open = this.#reads.filter((read) => read.demand.version === demand.version);
    this.#reads = [...open, { demand, question, isForGaps: this.#isGapDue }];
    return true;
  }

  /** The service answers the oldest read that it has not answered. */
  judges(how: Parameters<MailService["page"]>[1]): boolean {
    const read = this.#reads.find(({ answer }) => answer === undefined);
    if (read === undefined) return false;
    const answer = this.service.page(read.demand, how) ?? { other: this.service.store };
    this.#reads = this.#reads.map((one) => (one === read ? { ...one, answer } : one));
    return true;
  }

  /** The answer comes. Those of the reads before it are not waited for any more. */
  answers(which: number): boolean {
    const { demand, question, isForGaps, answer } = this.#reads[which] ?? {};
    if (demand === undefined || question === undefined || answer === undefined) return false;
    this.#reads = this.#reads.slice(which + 1);
    if ("other" in answer) return this.#moves(answer.other);
    const keep = new Set([
      ...this.#host.held.map(({ copy }) => copy.message_id),
      ...this.#host.refused,
    ]);
    const isReadOpen = this.#reads.length > 0;
    const next = takePage(this.#mailbox, demand, answer, keep, this.#now, () => 0, isReadOpen);
    this.#mailbox = next.state;
    const gaps = next.gaps.filter((gap) => !this.#host.has(gapName(gap)));
    const taken = { copies: next.copies, gaps: gaps.map(gapName) };
    if (next.kind === "page") this.#follows();
    this.#judge.page(question, answer, next.kind === "page" ? taken : undefined, this.#now);
    this.#follows();
    if (next.kind !== "page") return this.#ends();
    this.#log = answer.log_id;
    this.#pause = 0;
    if (gaps.length > 0 || isForGaps) this.#isGapDue = false;
    if (demand.after.size === 0) this.#receipts.told = answer.host_handled ?? null;
    this.#host.takes({ gaps, copies: next.copies }, answer.mailbox_id, this.#now);
    this.#refusesAgain(answer.copies, answer.mailbox_id);
    return this.#ends();
  }

  /** The host says it of the first or the last that it has. A gap it can only save or put off. */
  says(word: "handled" | "not now" | "never", which: 0 | -1): boolean {
    const item = this.#host.opens.at(which);
    if (item === undefined) return false;
    const { what } = item;
    if ("gap" in what && word === "handled") {
      this.#host.ends(item);
      this.#judge.saves(item.key);
      this.#mailbox = saveGap(this.#mailbox, what.gap);
    } else if ("gap" in what || word === "not now") {
      const again = this.#host.putsOff(item, this.#now);
      if ("copy" in what && (item.isOld || this.#judge.number === undefined)) {
        this.#judge.drops(this.#host.drops());
        this.#mailbox = reread(this.#mailbox);
        this.#judge.readsAnew();
        this.#pause = again;
      }
    } else {
      const { message_id: id } = what.copy;
      this.#host.ends(item);
      if (word === "handled") {
        this.#mailbox = complete(this.#mailbox, id, true);
        this.#judge.finishes(id, what.copy);
      } else {
        this.#host.refused.add(id);
        if (what.store === this.#mailbox.store) this.#refusesAgain([what.copy], what.store);
      }
    }
    this.#host.gives(this.#now);
    return this.#ends();
  }

  refusalIsAnswered(): boolean {
    const [id, refusal] = this.#host.refusals.entries().next().value ?? [];
    if (id === undefined || refusal === undefined) return false;
    if (refusal.store !== this.service.store) return this.#moves(this.service.store);
    this.#host.refusals.delete(id);
    this.#mailbox = complete(this.#mailbox, id, false);
    this.#judge.finishes(id);
    return this.#ends();
  }

  sendsReceipt(): boolean {
    const logs = [this.#log, this.service.log] as const;
    return this.#receipts.asks(this.#mailbox, this.#host, this.#judge, logs);
  }

  receiptReaches(isHeldBack: boolean): boolean {
    return this.#receipts.reaches(this.service, isHeldBack);
  }

  receiptIsAnswered(): boolean {
    const result = this.#receipts.answers();
    if (result === undefined) return false;
    const { sent, answer } = result;
    if ("other" in answer) return this.#moves(answer.other);
    const isReadOpen = this.#reads.length > 0;
    this.#mailbox = acknowledge(this.#mailbox, answer, sent.gaps, isReadOpen, sent.store);
    this.#reads = this.#reads.map((read) => ({
      ...read,
      demand: confirmIn(read.demand, sent.gaps),
    }));
    if (sent.store === this.#mailbox.store)
      this.#receipts.told = sent.handled ?? this.#receipts.told;
    this.#judge.answers(sent, answer.seq);
    return this.#ends();
  }

  /** No answer comes, whether or not the service has the receipt. */
  receiptIsLost(): boolean {
    return this.#receipts.loses();
  }

  breaks(): boolean {
    this.#mailbox = cut(this.#mailbox);
    this.#reads = [];
    this.#receipts.loses();
    this.#live = [];
    this.#pause = 0;
    this.#judge.drops(this.#host.drops());
    this.#judge.cuts();
    return this.#ends();
  }

  /** New rights bring a new connection, and a list of their own is stored on it first. */
  changesRights(): boolean {
    this.service.list += 1n;
    this.#signsIn();
    return this.breaks();
  }

  beats(): boolean {
    const { store, last, log, gaps } = this.service;
    if (this.#mailbox.store === undefined) this.#mailbox = { ...this.#mailbox, store };
    this.#moves(store);
    if (this.#firstList.log_id !== log) this.#signsIn();
    if (store === this.#mailbox.store) {
      if (last > (this.#judge.number ?? 0n)) this.#mailbox = { ...this.#mailbox, reach: last };
      this.#judge.hears(last);
    }
    const isKnown = this.#host.hasGap || this.#mailbox.savedGaps.length > 0;
    this.#isGapDue ||= gaps.length > 0 && !isKnown;
    return true;
  }

  /** Nothing fails any more and the host handles all: with no word from outside, then after a heartbeat, then on a new
   * connection. */
  heals(): void {
    this.#live = [];
    for (let phase = 0; phase < 3 && this.faults.length === 0; phase += 1) {
      const number = this.#judge.store === this.service.store ? (this.#judge.number ?? 0n) : 0n;
      const since = number > this.service.place ? number : this.service.place;
      if (phase === 1) this.beats();
      if (phase === 2) this.breaks();
      let turns = 0;
      while (turns < TURNS_MAX && this.faults.length === 0 && this.#settles()) turns += 1;
      this.#judge.settles(phase, this.service, since, turns < TURNS_MAX);
    }
  }

  #settles(): boolean {
    this.#now += 10_000;
    if (this.says("handled", 0) || this.#host.gives(this.#now) || this.refusalIsAnswered())
      return true;
    this.judges("whole");
    this.receiptReaches(false);
    return this.answers(0) || this.receiptIsAnswered() || this.sendsReceipt() || this.asks();
  }

  #isKnown(id: string): boolean {
    return this.#host.has(id) || this.#host.refused.has(id) || isComplete(this.#mailbox, id);
  }

  /** A refused message that comes again, and that the library is not done with, is refused under its new number. */
  #refusesAgain(copies: readonly SessionMailCopy[], store: string): void {
    for (const copy of copies) {
      const { message_id: id } = copy;
      if (!this.#host.refused.has(id) || isComplete(this.#mailbox, id)) continue;
      this.#host.refusals.set(id, { store, spot: copy });
      this.#judge.refuses(id);
    }
  }

  #signsIn(): void {
    this.#firstList = { log_id: this.service.log, list_seq: this.service.list };
    this.#log = this.service.log;
  }

  #moves(store: string): boolean {
    this.#judge.names(store);
    this.#mailbox = otherMailbox(this.#mailbox, store);
    this.#follows();
    return this.#ends();
  }

  #follows(): void {
    const { store } = this.#mailbox;
    if (store === this.#judge.store) return;
    this.#judge.drops(this.#host.drops());
    this.#host.refusals.clear();
    this.#receipts.told = null;
    this.#isGapDue = false;
    this.#judge.follow(store);
  }

  #ends(): boolean {
    this.#judge.forgets(this.#reads.length > 0);
    return true;
  }
}
