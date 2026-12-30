import type { MailboxGaps } from "./mailbox-order-gaps";
import type { MailboxIdentities } from "./mailbox-order-identities";
import type { Receipt } from "./mailbox-order-service";
import type { Duty, Fail } from "./mailbox-order-statements";

interface Answered {
  seq: bigint;
  sent: bigint;
  at: "start" | "known" | "unknown";
}

export interface SentReceipt {
  readonly receipt: Receipt;
  readonly gaps: ReadonlyMap<string, number>;
  shown?: bigint;
}

export class PlaceJudge {
  readonly #known: MailboxIdentities;
  readonly #gaps: MailboxGaps;
  readonly #fail: Fail;
  readonly #stores = new Map<string, Answered>();
  #out: SentReceipt[] = [];
  #store = "";

  constructor(known: MailboxIdentities, gaps: MailboxGaps, fail: Fail) {
    this.#known = known;
    this.#gaps = gaps;
    this.#fail = fail;
  }

  get answered(): bigint | undefined {
    const { seq, at } = this.#of(this.#store);
    return at === "known" ? seq : undefined;
  }

  follows(store: string | undefined): void {
    this.#store = store ?? "";
    const place = this.#of(this.#store);
    if (place.at === "known") place.at = "start";
  }

  startPage(store: string, first: bigint): void {
    const place = this.#of(store);
    if (first <= place.seq) place.at = "unknown";
    for (const sent of this.#out)
      if (sent.receipt.store === store && first - 1n < (sent.shown ?? first))
        sent.shown = first - 1n;
  }

  receipt(receipt: Receipt | undefined, log: string, isSafe: boolean): SentReceipt | undefined {
    if (receipt === undefined) {
      this.#omits(log);
      return undefined;
    }
    this.#judges(receipt, log, isSafe);
    const place = this.#of(receipt.store);
    if (receipt.spot !== undefined && receipt.spot.seq > place.sent) place.sent = receipt.spot.seq;
    const sent: SentReceipt = { receipt, gaps: this.#gaps.snapshot(receipt.gaps) };
    this.#out.push(sent);
    return sent;
  }

  answers(sent: SentReceipt, seq: bigint): void {
    this.givesUp(sent);
    if (sent.shown !== undefined && sent.shown < seq) return;
    const place = this.#of(sent.receipt.store);
    place.seq = seq;
    place.at = "known";
    if (sent.receipt.store === this.#store) this.#known.confirmsPlace(seq);
  }

  givesUp(sent: SentReceipt): void {
    this.#out = this.#out.filter((other) => other !== sent);
  }

  cuts(): void {
    this.#out = [];
  }

  #of(store: string): Answered {
    const place = this.#stores.get(store) ?? {
      seq: 0n,
      sent: -1n,
      at: "start" as const,
    };
    this.#stores.set(store, place);
    return place;
  }

  #duty(own: bigint | undefined): Duty {
    const { seq, at } = this.#of(this.#store);
    const isOwed = own !== undefined && (own > seq || (at === "unknown" && own > 0n));
    if (isOwed) return this.#known.isPastPlace(own) ? "may" : "must";
    return at === "known" && own !== 0n ? "must not" : "may";
  }

  #omits(log: string): void {
    const own = this.#known.owedPlace;
    const { seq, sent, at } = this.#of(this.#store);
    if (this.#duty(own) === "must")
      this.#fail(
        (own ?? -1n) > sent ? "fresh" : "again",
        `${own} over ${at === "unknown" ? "an unknown place" : seq} is not offered`
      );
    if (!this.#known.isNewestTold(null, log)) this.#fail("handled", "the newest is left out");
    this.#judgesGaps([]);
  }

  #judges({ spot, handled, gaps }: Receipt, log: string, isSafe: boolean): void {
    const { bound = 0n, owedPlace, firstOpen, firstHeld } = this.#known;
    if (!isSafe) this.#fail("passed", "the library's own check stops it");
    if (spot !== undefined) {
      const known = this.#known.placeAt(spot.seq);
      if (firstOpen !== undefined && spot.seq >= firstOpen)
        this.#fail("passed", "a copy is unfinished");
      if (firstHeld !== undefined && spot.seq >= firstHeld)
        this.#fail("over", `${spot.seq} reaches ${firstHeld}`);
      if (spot.seq > bound) this.#fail("passed", "the reading is not there yet");
      if (known === undefined) this.#fail("passed", "no finished copy and no page's end is there");
      else if (known.log_seq !== spot.log_seq || known.log_id !== spot.log_id)
        this.#fail("passed", "it is not that copy's own place in the log");
    }
    if (owedPlace !== undefined && owedPlace > (spot?.seq ?? -1n) && !this.#mayLeaveOut(owedPlace))
      this.#fail("told", `${owedPlace} is left out`);
    if (!this.#known.isNewestTold(handled, log)) this.#fail("handled", "the newest is left out");
    if (handled !== null && !this.#known.isHandled(handled))
      this.#fail("handled", `${handled.message_id} was not handled`);
    this.#judgesGaps(gaps);
    if (handled === null && gaps.length === 0 && this.#duty(spot?.seq) === "must not")
      this.#fail("idle", `${spot?.seq} over ${this.#of(this.#store).seq}`);
  }

  #mayLeaveOut(own: bigint): boolean {
    return own < (this.answered ?? -1n) || this.#known.isPastPlace(own);
  }

  #judgesGaps(gaps: Receipt["gaps"]): void {
    const fault = this.#gaps.fault(gaps);
    if (fault !== undefined) this.#fail(fault.statement, fault.detail);
  }
}
