import type { SessionCopyId, SessionLiveCopy } from "@legion/contracts/envoy-native";
import { MailboxReads, MailboxReceipts, type Read } from "./mailbox-order-calls";
import { HeldCopies } from "./mailbox-order-held";
import { type Held, type Item, MailboxHost } from "./mailbox-order-host";
import { MailboxJudge } from "./mailbox-order-judge";
import { MailboxLibrary } from "./mailbox-order-library";
import { ListStage } from "./mailbox-order-list";
import { gapName, type How, isNewer, MailService } from "./mailbox-order-service";
import type { Statement } from "./mailbox-order-statements";

export class MailboxMail {
  readonly service = new MailService();
  readonly host: MailboxHost;
  protected readonly library: MailboxLibrary;
  protected readonly judge: MailboxJudge;
  protected readonly list = new ListStage({
    log_id: this.service.log,
    list_seq: this.service.list,
  });
  protected readonly receipts = new MailboxReceipts();
  protected live: SessionLiveCopy[] = [];
  protected isConnected = true;
  protected isGapDue = false;
  protected now = 0;
  readonly #reads = new MailboxReads();
  #pause = 0;
  #since = -1;

  constructor(
    library = new MailboxLibrary(),
    skips?: ReadonlySet<Statement>,
    host = new MailboxHost()
  ) {
    this.library = library;
    this.judge = new MailboxJudge(skips);
    this.host = host;
    this.host.watch = new HeldCopies(() => this.now, this.judge);
  }

  get faults(): readonly string[] {
    return this.judge.faults;
  }

  get openReads(): number {
    return this.#reads.size;
  }

  get isReadOut(): boolean {
    return this.judge.isReadOut;
  }

  passes(ms: number): boolean {
    this.now += ms;
    for (const read of this.#reads.expires(this.now)) this.#givesUp(read);
    this.host.gives(this.now);
    return this.ends();
  }

  sends(live: SessionLiveCopy | undefined): boolean {
    if (live !== undefined && this.isConnected) this.live.push(live);
    return live !== undefined;
  }

  loses(): boolean {
    return this.live.shift() !== undefined;
  }

  arrives(): boolean {
    const live = this.live.shift();
    if (live === undefined) return false;
    const { copy, mailbox_id: store } = live;
    this.#names(store);
    const id = copy.kind === "gap" ? "" : copy.message_id;
    const isHosts = this.host.has(id) || this.host.refused.has(id);
    const gate = this.host.gate(this.now);
    const kind = this.library.live(live, {
      ...gate,
      firstList: this.list.threshold,
      isKnown: isHosts || this.library.isComplete(id),
    });
    this.#follows(true);
    this.judge.live(live, kind, { ...gate, isOfList: this.list.counts(copy) });
    if (kind === "list") {
      this.list.isDue = true;
      return this.breaks();
    }
    if (copy.kind !== "gap" && kind === "give") this.host.takes([], [copy], store, this.now);
    if (copy.kind !== "gap" && kind === "known") this.#refusesAgain([copy], store);
    return this.ends();
  }

  asks(): boolean {
    if (!this.isConnected) return false;
    const gate = {
      ...this.host.gate(this.now),
      gaps: this.isGapDue,
      until: this.#pause,
      listDue: this.list.isDue,
    };
    const demand = this.library.asks(gate);
    const question = this.judge.asks(demand, gate);
    if (demand === undefined || question === undefined) return false;
    this.#reads.asks({ demand, question, isForGaps: this.isGapDue });
    return true;
  }

  judges(how: How, which: 0 | -1 = 0): boolean {
    return this.#reads.reaches(this.service, how, which);
  }

  losesAnswer(): boolean {
    const read = this.#reads.loses();
    if (read !== undefined) this.#givesUp(read);
    return read !== undefined && this.ends();
  }

  answers(which: 0 | -1): boolean {
    const read = this.#reads.answers(which);
    if (read === undefined) return false;
    const { demand, question, isForGaps, answer } = read;
    if ("other" in answer) {
      this.#givesUp(read);
      return this.moves(answer.other, question.sentAt);
    }
    const duty = this.judge.pageDuty(question, answer);
    const keep = this.host.keeps(answer.mailbox_id === this.library.store);
    const page = this.library.page(demand, answer, keep, this.now);
    if (page.isTaken) this.#follows(false, question.id);
    const taken = { copies: page.copies, gaps: page.gaps.map(gapName) };
    this.judge.page(question, answer, duty, page.isTaken ? taken : undefined, this.now);
    this.#follows();
    if (!page.isTaken) return this.ends();
    this.#pause = 0;
    if (page.gaps.length > 0 || isForGaps) this.isGapDue = false;
    if (demand.after.size === 0) this.receipts.told = answer.host_handled ?? null;
    this.host.takes(page.gaps, page.copies, answer.mailbox_id, this.now);
    return this.ends();
  }

  says(word: "handled" | "not now" | "never", which: 0 | -1): boolean {
    const item = this.host.opens.at(which);
    if (item === undefined) return false;
    const { what } = item;
    if ("gap" in what) {
      if (word === "handled") {
        this.host.ends(item);
        this.library.saves(what.gap);
        this.judge.saves(item.key);
      } else this.host.putsOff(item, this.now);
    } else {
      const { kind, message_id: id } = what.copy;
      const isUnfit = kind === "newer_format" || kind === "unreadable";
      if (word === "not now" || (isUnfit && word === "never")) this.#putsOff(item, what);
      else {
        this.host.ends(item);
        if (word === "never" || isUnfit) this.#refuses(what);
        else {
          this.library.finishes(id, true);
          this.judge.finishes(id, what.copy);
        }
      }
    }
    this.host.gives(this.now);
    return this.ends();
  }

  refusalGoes(): boolean {
    return this.isConnected && this.host.sendsRefusal(this.now);
  }

  refusalIsAnswered(): boolean {
    const { sentRefusal: sent } = this.host;
    if (sent === undefined) return false;
    const { id, store, sentAt } = sent;
    if (store !== this.service.store) {
      this.host.losesRefusals();
      return this.moves(this.service.store, sentAt);
    }
    this.host.answersRefusal(id);
    this.library.finishes(id, false);
    this.judge.finishes(id);
    return this.ends();
  }

  sendsReceipt(): boolean {
    const isHeld = this.receipts.isBusy || this.host.hasRefusalToSend;
    if (!this.isConnected || isHeld) return false;
    const { log } = this.list;
    const { held, refusals } = this.host;
    const offer = this.library.offers(this.receipts.told, log, held, refusals);
    const receipt = offer?.isOwed ? offer.receipt : undefined;
    const token = this.judge.receipt(receipt, log, offer?.isSafe ?? true);
    if (receipt === undefined || token === undefined) return false;
    this.library.sends(receipt);
    this.receipts.sends(token, this.now);
    return true;
  }

  receiptReaches(isHeldBack: boolean, late = false): boolean {
    return this.receipts.reaches(this.service, isHeldBack, late);
  }

  receiptIsAnswered(late = false): boolean {
    const result = this.receipts.answers(late);
    if (result === undefined) return false;
    const { token, sentAt, answer } = result;
    const { store, handled } = token.receipt;
    if ("other" in answer) {
      this.judge.loses(token);
      return this.moves(answer.other, sentAt);
    }
    this.library.answers(token.receipt, answer, this.now);
    if (store === this.library.store && handled !== null)
      if (isNewer(handled, this.receipts.told, this.list.log)) this.receipts.told = handled;
    this.judge.answers(token, answer.seq);
    return this.ends();
  }

  receiptIsLost(): boolean {
    const token = this.receipts.loses();
    if (token !== undefined) this.judge.loses(token);
    return token !== undefined && this.ends();
  }

  breaks(): boolean {
    this.library.cuts();
    this.#reads.drops();
    this.receipts.drops();
    this.host.losesRefusals();
    this.live = [];
    this.#pause = 0;
    this.judge.drops(this.host.drops());
    this.judge.cuts();
    return this.ends();
  }

  protected moves(store: string, sentAt: number): boolean {
    this.#names(store, sentAt);
    this.library.moves(store, sentAt);
    this.#follows(sentAt <= this.#since);
    return this.ends();
  }

  protected ends(): boolean {
    this.judge.forgets();
    return true;
  }

  #givesUp({ demand, question }: Read): void {
    this.library.givesUp(demand);
    this.judge.givesUp(question);
  }

  #names(store: string, sentAt?: number): void {
    if (store !== this.library.store) this.#pause = 0;
    this.judge.names(store, sentAt);
  }

  #putsOff(item: Item, what: Held): void {
    const isOther = what.store !== this.library.store;
    const again = this.host.putsOff(item, this.now);
    if (isOther && this.library.shown(what.copy.message_id) === undefined) {
      this.host.ends(item);
      this.judge.drops([what]);
      return;
    }
    if (!isOther && !item.isOld && this.judge.reading.number !== undefined) return;
    this.judge.drops(this.host.drops());
    this.library.readsAnew();
    this.judge.readsAnew();
    this.#pause = isOther ? 0 : again;
  }

  #refuses(what: Held): void {
    const { copy } = what;
    this.host.refused.add(copy.message_id);
    const { store = "" } = this.library;
    const spot = what.store === store ? copy : this.library.shown(copy.message_id);
    if (spot === undefined) this.judge.drops([what]);
    else this.#refusesAgain([{ ...copy, ...spot }], store);
  }

  #refusesAgain(copies: readonly SessionCopyId[], store: string): void {
    const isDone = (id: string): boolean => this.library.isComplete(id);
    for (const { message_id: id, seq } of this.host.refusesAgain(copies, store, isDone))
      this.judge.refuses(id, seq);
  }

  #follows(isByOldWord = false, read?: number): void {
    const { store } = this.library;
    if (store === this.judge.store) return;
    this.judge.drops([...this.host.drops(), ...this.host.endsRefusals()]);
    this.receipts.told = null;
    this.isGapDue = false;
    this.#pause = 0;
    this.#since = this.now;
    this.judge.follow(store, isByOldWord, read);
  }
}
