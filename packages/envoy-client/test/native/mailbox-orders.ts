import type { SessionCopyId, SessionLiveCopy } from "@legion/contracts/envoy-native";
import {
  acknowledge,
  complete,
  cut,
  giveUpRead,
  hearReach,
  isComplete,
  isNext,
  type Mailbox,
  newMailbox,
  otherMailbox,
  outdateReads,
  readSent,
  readWanted,
  reread,
  saveGap,
  takePage,
} from "../../src/native/mailbox";
import { MailboxReads, MailboxReceipts } from "./mailbox-order-calls";
import { MailboxHost } from "./mailbox-order-host";
import { MailboxJudge } from "./mailbox-order-judge";
import { gapName, MailService, SESSION } from "./mailbox-order-service";

const TURNS_MAX = 400;
const DAY_MS = 24 * 60 * 60_000;

/** One program's mailbox between a service that can lose, repeat and restore, and a host that answers when it likes. */
export class MailboxOrder {
  readonly service = new MailService();
  readonly host = new MailboxHost();
  readonly #judge = new MailboxJudge();
  readonly #receipts = new MailboxReceipts();
  #mailbox: Mailbox = newMailbox(SESSION);
  #firstList = { log_id: this.service.log, list_seq: this.service.list };
  #live: SessionLiveCopy[] = [];
  readonly #reads = new MailboxReads();
  #isGapDue = false;
  #pause = 0;
  #now = 0;

  get faults(): readonly string[] {
    return this.#judge.faults;
  }

  get openReads(): number {
    return this.#reads.triesOf(this.#mailbox);
  }

  passes(ms: number): boolean {
    this.#now += ms;
    this.#reads.givesUp(this.#mailbox, this.#now);
    this.host.gives(this.#now);
    return true;
  }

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
    const id = copy.kind === "gap" ? "" : copy.message_id;
    const isHosts = this.host.has(id) || this.host.refused.has(id);
    const gate = this.host.gate(this.#now);
    const next = isNext(this.#mailbox, live, {
      ...gate,
      firstList: this.#firstList,
      isOwn: true,
      isKnown: isHosts || isComplete(this.#mailbox, id),
    });
    this.#mailbox = next.state;
    this.#follows();
    const isOfList =
      copy.kind !== "gap" &&
      copy.log_id === this.#firstList.log_id &&
      (copy.list_seq ?? 0n) >= this.#firstList.list_seq;
    this.#judge.live(live, next.kind, { ...gate, isOfList });
    if (copy.kind !== "gap" && next.kind === "give")
      this.host.takes({ gaps: [], copies: [copy] }, store, this.#now);
    if (copy.kind !== "gap" && next.kind === "known") this.#refusesAgain([copy], store);
    if ("log_id" in copy && copy.log_id !== this.#firstList.log_id) {
      this.#signsIn();
      this.#mailbox = cut(this.#mailbox);
      this.#reads.drops();
      this.#judge.cuts();
    }
    return this.#ends();
  }

  asks(): boolean {
    const gate = { ...this.host.gate(this.#now), gaps: this.#isGapDue, until: this.#pause };
    const demand = readWanted(this.#mailbox, gate);
    const question = this.#judge.asks(demand, gate);
    if (demand === undefined || question === undefined) return false;
    this.#mailbox = readSent(this.#mailbox, demand, this.#now);
    this.#reads.asks({ demand, question, isForGaps: this.#isGapDue });
    return true;
  }

  judges(how: Parameters<MailService["page"]>[1]): boolean {
    return this.#reads.reaches(this.service, how);
  }

  answers(which: number): boolean {
    const read = this.#reads.answers(which);
    if (read === undefined) return false;
    const { demand, question, isForGaps, answer } = read;
    if ("other" in answer) {
      this.#mailbox = giveUpRead(this.#mailbox, demand);
      return this.#moves(answer.other);
    }
    const keep = this.host.keeps(answer.mailbox_id === this.#mailbox.store);
    this.#receipts.sees(demand, answer);
    const next = takePage(this.#mailbox, demand, answer, keep, this.#now, () => 0.5);
    this.#mailbox = next.state;
    const gaps = next.gaps.filter((gap) => !this.host.has(gapName(gap)));
    const isTaken = next.kind === "page";
    if (isTaken) this.#follows();
    const taken = isTaken ? { copies: next.copies, gaps: gaps.map(gapName) } : undefined;
    this.#judge.page(question, answer, taken, this.#now);
    this.#follows();
    if (!isTaken) return this.#ends();
    this.#pause = 0;
    if (gaps.length > 0 || isForGaps) this.#isGapDue = false;
    if (demand.after.size === 0) this.#receipts.told = answer.host_handled ?? null;
    this.host.takes({ gaps, copies: next.copies }, answer.mailbox_id, this.#now);
    return this.#ends();
  }

  says(word: "handled" | "not now" | "never", which: 0 | -1): boolean {
    const item = this.host.opens.at(which);
    if (item === undefined) return false;
    const { what } = item;
    if ("gap" in what && word === "handled") {
      this.host.ends(item);
      this.#judge.saves(item.key);
      this.#mailbox = saveGap(this.#mailbox, what.gap);
    } else if ("gap" in what || word === "not now") {
      const again = this.host.putsOff(item, this.#now);
      if ("copy" in what && (item.isOld || this.#judge.number === undefined)) {
        this.#judge.drops(this.host.drops());
        this.#mailbox = reread(this.#mailbox);
        this.#judge.readsAnew();
        this.#pause = again;
      }
    } else {
      const { message_id: id } = what.copy;
      this.host.ends(item);
      if (word === "handled") {
        this.#mailbox = complete(this.#mailbox, id, true);
        this.#judge.finishes(id, what.copy);
      } else {
        this.host.refused.add(id);
        const { store = "", passed } = this.#mailbox;
        const shown = passed.filter((one) => one.message_id === id).at(-1);
        const spot = what.store === store ? what.copy : shown;
        if (spot === undefined) this.#judge.drops([what]);
        else this.#refusesAgain([{ ...what.copy, ...spot }], store);
      }
    }
    this.host.gives(this.#now);
    return this.#ends();
  }

  refusalIsAnswered(): boolean {
    const [id, refusal] = this.host.refusals.entries().next().value ?? [];
    if (id === undefined || refusal === undefined) return false;
    if (refusal.store !== this.service.store) return this.#moves(this.service.store);
    this.host.refusals.delete(id);
    this.#mailbox = complete(this.#mailbox, id, false);
    this.#judge.finishes(id);
    return this.#ends();
  }

  sendsReceipt(): boolean {
    const { log_id } = this.#firstList;
    const next = this.#receipts.asks(this.#mailbox, this.host, this.#judge, log_id, this.#now);
    this.#mailbox = next ?? this.#mailbox;
    return next !== undefined;
  }

  receiptReaches(isHeldBack: boolean): boolean {
    return this.#receipts.reaches(this.service, isHeldBack);
  }

  receiptIsAnswered(): boolean {
    const result = this.#receipts.answers(this.#mailbox);
    if (result === undefined) return false;
    const { sent, call, answer } = result;
    if ("other" in answer) return this.#moves(answer.other);
    this.#mailbox = acknowledge(this.#mailbox, call, answer, this.#now);
    if (sent.store === this.#mailbox.store)
      this.#receipts.told = sent.handled ?? this.#receipts.told;
    this.#judge.answers(sent, answer.seq, this.#now);
    return this.#ends();
  }

  receiptIsLost(): boolean {
    const isLost = this.#receipts.loses();
    if (isLost) this.#judge.loses(this.#now);
    return isLost;
  }

  breaks(): boolean {
    this.#mailbox = cut(this.#mailbox);
    this.#reads.drops();
    this.receiptIsLost();
    this.#receipts.cuts(this.#now);
    this.#live = [];
    this.#pause = 0;
    this.#judge.drops(this.host.drops());
    this.#judge.connects();
    return this.#ends();
  }

  recoversList(): boolean {
    this.service.list += 1n;
    this.#mailbox = outdateReads(this.#mailbox);
    this.#judge.recovers();
    this.#signsIn();
    return this.#ends();
  }

  changesRights(): boolean {
    this.service.list += 1n;
    this.#signsIn();
    return this.breaks();
  }

  beats(): boolean {
    const { store, last, log, gaps } = this.service;
    this.#moves(store);
    if (this.#firstList.log_id !== log) this.#signsIn();
    if (store === this.#mailbox.store) {
      this.#mailbox = hearReach(this.#mailbox, store, last);
      this.#judge.hears(last);
    }
    const isKnown = this.host.hasGap || this.#mailbox.savedGaps.length > 0;
    this.#isGapDue ||= gaps.length > 0 && !isKnown;
    return true;
  }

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
    if (this.#reads.size === 0) this.#now += DAY_MS;
    const ends = (): boolean => this.says("handled", 0) || this.refusalIsAnswered();
    if ((!this.host.isSlow && ends()) || this.host.gives(this.#now)) return true;
    this.judges("whole");
    this.receiptReaches(false);
    const isAtWork = this.answers(0) || this.receiptIsAnswered() || this.sendsReceipt();
    return isAtWork || this.asks() || (this.host.isSlow && ends());
  }

  #refusesAgain(copies: readonly SessionCopyId[], store: string): void {
    const isDone = (id: string): boolean => isComplete(this.#mailbox, id);
    for (const { message_id: id, seq } of this.host.refusesAgain(copies, store, isDone))
      this.#judge.refuses(id, seq);
  }

  #signsIn(): void {
    this.#firstList = { log_id: this.service.log, list_seq: this.service.list };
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
    this.#judge.drops([...this.host.drops(), ...this.host.endsRefusals()]);
    this.#receipts.told = null;
    this.#isGapDue = false;
    this.#judge.follow(store);
  }

  #ends(): boolean {
    this.#judge.forgets(this.#reads.size > 0);
    return true;
  }
}
