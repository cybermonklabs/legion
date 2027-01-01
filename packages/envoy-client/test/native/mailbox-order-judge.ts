import type {
  SessionLiveCopy,
  SessionMailPage,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import {
  type Dropped,
  debtsAfter,
  type Facts,
  liveDuty,
  owesStart,
  readFaults,
} from "./mailbox-order-duties";
import { MailboxGaps } from "./mailbox-order-gaps";
import type { Refused } from "./mailbox-order-host";
import { MailboxIdentities } from "./mailbox-order-identities";
import { MailboxNames } from "./mailbox-order-names";
import { PlaceJudge, type SentReceipt } from "./mailbox-order-places";
import { MailboxReading } from "./mailbox-order-reading";
import { PageRest } from "./mailbox-order-rest";
import { type MailService, type Receipt, SESSION } from "./mailbox-order-service";
import {
  type Duty,
  type LiveGate,
  type Question,
  type ReadDemand,
  type ReadGate,
  STATEMENTS,
  type Statement,
  type Taken,
} from "./mailbox-order-statements";
import { ReadTurns } from "./mailbox-order-turns";

export class MailboxJudge {
  readonly faults: string[] = [];
  readonly reading = new MailboxReading();
  store?: string;
  readonly #skips: ReadonlySet<Statement>;
  readonly #turns = new ReadTurns();
  readonly #known = new MailboxIdentities();
  readonly #gaps = new MailboxGaps();
  readonly #places = new PlaceJudge(this.#known, this.#gaps, (...fault) => this.fail(...fault));
  readonly #rest = new PageRest();
  readonly #names = new MailboxNames();
  #dropped: readonly Dropped[] = [];

  constructor(skips: ReadonlySet<Statement> = new Set()) {
    this.#skips = skips;
  }

  get hasRead(): boolean {
    return this.#known.bound !== undefined;
  }

  get isReadOut(): boolean {
    return this.#turns.isOut;
  }

  follow(store: string | undefined, isByOldWord = false, read = this.#turns.asked): void {
    if (store === this.store) return;
    if (isByOldWord && store !== undefined && this.#known.wasLeft(store))
      this.fail("back", `${store} for ${this.store}`);
    if (this.store !== undefined) this.#turns.begins();
    this.#names.follows(this.store, store);
    this.#rest.follows(store, read);
    this.#known.changesMailbox(this.store, store);
    this.#places.follows(store);
    this.reading.follows(store);
    this.store = store;
    this.#dropped = [];
  }

  names(store: string, sentAt?: number): void {
    this.reading.names();
    if (sentAt !== undefined) this.#rest.names(store, sentAt);
    if (this.#names.names(store, this.store, true)) this.#turns.begins();
  }

  beats(store: string, seq: bigint): void {
    this.reading.tells(store, seq);
  }

  asks(demand: ReadDemand | undefined, gate: ReadGate): Question | undefined {
    for (const [statement, detail] of readFaults(this.#facts(gate.now), gate, demand))
      this.fail(statement, detail);
    if (demand === undefined) return undefined;
    return this.#turns.asks({
      sentAt: gate.now,
      store: this.store,
      after: demand.after.get(SESSION),
      reach: demand.reach ?? 0n,
      heard: this.#names.heard,
    });
  }

  givesUp(question: Question): void {
    this.#turns.givesUp(question);
  }

  pageDuty(question: Question, { mailbox_id: store }: SessionMailPage): Duty {
    const isDoubtful = this.#names.isDoubtful(store, question.heard);
    return this.#turns.pageDuty(question, store, this.store, isDoubtful);
  }

  page(
    question: Question,
    page: SessionMailPage,
    duty: Duty,
    taken: Taken | undefined,
    now: number
  ): void {
    const { mailbox_id: store } = page;
    const { after } = question;
    const through = page.through.get(SESSION);
    if (through === undefined) throw new Error("the service names each mailbox");
    this.#turns.givesUp(question);
    const isUnread = page.more && after !== undefined && through.seq <= after;
    if (isUnread && taken === undefined) return;
    if (isUnread) this.fail("unread", `it ends at ${through.seq} after ${after}`);
    for (const copy of page.copies) this.#known.hears(copy, store);
    this.reading.tellsPage(store, page.copies, through.seq);
    if (after === undefined) this.#places.startPage(store, page.copies[0]?.seq ?? through.seq + 1n);
    this.#gaps.page(page.gaps);
    if (taken !== undefined) {
      if (duty === "must not") this.fail("number", "a page that only counts as dropped is taken");
      this.#takes(question, page, through, taken, now);
      return;
    }
    if (duty === "must") this.fail("read", "a page that counts is not taken");
    this.#misses(store, page.copies);
    for (const { gap_id, mailbox_id, last_lost: seq = -1n } of page.gaps)
      if (mailbox_id === store && seq > (after ?? -1n) && this.#gaps.isNew(gap_id))
        this.#known.missesGap(store, seq, this.#turns.asked, true);
    this.#rest.hears(page, this.store, question.id, now);
    if (store !== this.store) this.#names.names(store, this.store, false);
  }

  live(live: SessionLiveCopy, kind: string, gate: LiveGate): void {
    const { copy, mailbox_id: store } = live;
    const isTaken = kind === "give" || kind === "known";
    const isHeard = store === this.store;
    if (copy.kind === "gap") {
      if (isTaken) this.fail("gated", "fan-out's gap");
      this.reading.hearsLive(store, copy.seq);
      this.#known.missesGap(store, copy.seq, this.#turns.asked);
      return;
    }
    const { message_id: id, seq } = copy;
    const duty = isHeard ? liveDuty(this.#facts(gate.now), copy, gate) : "must not";
    if (isTaken && duty === "must not") this.fail("gated", id);
    if (!isTaken && duty === "must") this.fail("live", id);
    const { number, reached } = this.reading;
    const counts = this.reading.hearsLive(store, seq);
    if (!isTaken && counts && seq > reached)
      this.#dropped = [...this.#dropped, { id, seq, canBePassed: number === undefined }];
    const { answered = -1n } = this.#places;
    this.#known.hears(copy, store, isHeard && seq <= answered && seq <= this.#known.highestPlace);
    if (!isTaken) this.#misses(store, [copy]);
    if (!isHeard || !isTaken) return;
    this.#known.shows(copy);
    this.reading.moves(seq);
    this.#known.reaches(copy);
    if (kind === "give" && !this.#known.gives(copy)) this.fail("twice", id);
    this.#known.advances();
  }

  finishes(id: string, handled?: SessionPlace): void {
    this.#known.finishes(id, handled);
  }

  refuses(id: string, seq: bigint): void {
    this.#known.refuses(id, seq);
  }

  gives(gap: string): void {
    const statement = this.#gaps.gives(gap);
    if (statement !== undefined) this.fail(statement, "one comes again");
  }

  saves(gap: string): void {
    this.#gaps.saves(gap);
  }

  drops(copies: readonly { readonly store: string; readonly copy: Refused }[]): void {
    for (const { store, copy } of copies) {
      this.#known.drops(copy.message_id);
      if (store === this.store) this.reading.owes(copy.seq);
    }
  }

  readsAnew(): void {
    this.#turns.begins();
    this.#restarts();
  }

  recovers(): void {
    this.#turns.recovers();
  }

  cuts(): void {
    this.#turns.cuts();
    this.#places.cuts();
    this.#known.bound = undefined;
    this.#restarts();
  }

  receipt(receipt: Receipt | undefined, log: string, isSafe: boolean): SentReceipt | undefined {
    if (this.hasRead) return this.#places.receipt(receipt, log, isSafe);
    if (receipt !== undefined) this.fail("first", "one goes");
    return undefined;
  }

  answers(sent: SentReceipt, place: bigint): void {
    this.#gaps.confirms(sent.gaps);
    if (sent.receipt.store === this.store) this.#known.confirms(sent.receipt.handled);
    this.#places.answers(sent, place);
  }

  loses(sent: SentReceipt): void {
    this.#places.givesUp(sent);
  }

  forgets(): void {
    const isReadOpen = owesStart(this.#facts(0)) || this.#turns.calls.length > 0;
    this.#known.forgets(this.#places.answered, isReadOpen);
  }

  settles(phase: number, service: MailService, since: bigint, isAtRest: boolean): void {
    if (this.faults.length > 0) return;
    const after = ["with no word from outside", "after a heartbeat", "on a new connection"][phase];
    const debts = debtsAfter(this.#facts(0), {
      service,
      phase,
      since,
      isAtRest,
      firstOpen: this.#known.firstOpen,
      firstHeld: this.#known.firstHeld,
      dropped: this.#dropped,
      isFinished: (id) => this.#known.at(id) === "finished",
    });
    for (const debt of debts) this.fail("rest", `${debt} ${after}`);
  }

  fail(statement: Statement, detail: string): void {
    if (!this.#skips.has(statement)) this.faults.push(`${STATEMENTS[statement]} (${detail})`);
  }

  #facts(now: number): Facts {
    const { number, reach, top } = this.reading;
    return {
      store: this.store,
      number,
      reach,
      top,
      isMore: this.#rest.isMore,
      isRecovering: this.#turns.isRecovering,
      named: this.#names.named,
      hold: this.#rest.holds(now),
      isHeldByOther: this.#rest.isOfOther(this.store),
      words: this.#known.words,
    };
  }

  #takes(
    question: Question,
    page: SessionMailPage,
    through: SessionPlace,
    taken: Taken,
    now: number
  ): void {
    this.follow(page.mailbox_id, false, question.id);
    this.#names.settles(question.heard, page.mailbox_id);
    this.#turns.ends();
    if (this.reading.number === undefined || question.after === undefined) {
      this.reading.number = undefined;
      this.#known.bound = undefined;
      const first = question.after === undefined ? page.copies[0] : undefined;
      this.#known.begins(through.seq, page.host_handled ?? null, first && first.seq - 1n);
    }
    this.#rest.takes(page);
    this.#rest.hears(page, this.store, question.id, now);
    this.#known.pageLog = page.log_id;
    this.reading.moves(through.seq);
    this.#known.endsAt(through);
    this.#known.goesOver(question, through.seq, page.copies);
    this.#dropped = this.#dropped.filter(({ seq }) => seq > through.seq);
    for (const copy of page.copies) this.#known.shows(copy);
    const given = new Set(taken.copies.map(({ message_id }) => message_id));
    for (const { message_id: id } of page.copies) {
      const at = this.#known.at(id);
      if (!given.has(id) && at !== "finished" && at !== "in hand") this.fail("given", id);
    }
    for (const copy of taken.copies)
      if (!this.#known.gives(copy)) this.fail("twice", copy.message_id);
    for (const { gap_id: gap } of page.gaps)
      if (this.#gaps.isNew(gap) && !taken.gaps.includes(gap)) this.fail("gapNew", gap);
    for (const gap of taken.gaps) this.gives(gap);
    this.#known.advances();
  }

  #misses(store: string, copies: SessionMailPage["copies"]): void {
    this.#known.misses(store, copies, this.#turns.asked);
  }

  #restarts(): void {
    this.#rest.isMore = false;
    this.reading.number = undefined;
    this.#dropped = this.#dropped.map((one) => ({ ...one, canBePassed: true }));
  }
}
