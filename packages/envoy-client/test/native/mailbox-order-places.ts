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
  isOvertaken: boolean;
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
      if (sent.receipt.store === store && first <= (sent.receipt.spot?.seq ?? -1n))
        sent.isOvertaken = true;
  }

  receipt(receipt: Receipt | undefined, log: string, isSafe: boolean): SentReceipt | undefined {
    if (receipt === undefined) {
      this.#omits(log);
      return undefined;
    }
    this.#judges(receipt, log, isSafe);
    const place = this.#of(receipt.store);
    if (receipt.spot !== undefined && receipt.spot.seq > place.sent) place.sent = receipt.spot.seq;
    const sent = { receipt, gaps: this.#gaps.snapshot(receipt.gaps), isOvertaken: false };
    this.#out.push(sent);
    return sent;
  }

  answers(sent: SentReceipt, seq: bigint): void {
    this.givesUp(sent);
    if (sent.isOvertaken) return;
    const place = this.#of(sent.receipt.store);
    place.seq = seq;
    place.at = "known";
  }

  givesUp(sent: SentReceipt): void {
    this.#out = this.#out.filter((other) => other !== sent);
  }

  cuts(): void {
    this.#out = [];
  }

  #of(store: string): Answered {
    const place = this.#stores.get(store) ?? { seq: 0n, sent: -1n, at: "start" as const };
    this.#stores.set(store, place);
    return place;
  }

  #duty(own: bigint | undefined): Duty {
    const { seq, at } = this.#of(this.#store);
    if (own !== undefined && (own > seq || (at === "unknown" && own > 0n))) return "must";
    return at === "known" && own !== 0n ? "must not" : "may";
  }

  #omits(log: string): void {
    const own = this.#known.own?.seq;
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
    const { bound = 0n, own, firstOpen, isReturned } = this.#known;
    if (!isSafe) this.#fail("passed", "the library's own check stops it");
    if (spot !== undefined) {
      const known = this.#known.spotAt(spot.seq) ?? (own?.seq === spot.seq ? own : undefined);
      if (firstOpen !== undefined && spot.seq >= firstOpen)
        this.#fail("passed", "a copy is unfinished");
      if (spot.seq > bound) this.#fail("passed", "the reading is not there yet");
      if (known?.log_seq !== spot.log_seq || known.log_id !== spot.log_id)
        this.#fail("passed", "it is not that copy's own place in the log");
      if (own === undefined && !isReturned) this.#fail("passed", "no place is known yet");
    }
    if (own !== undefined && own.seq > (spot?.seq ?? -1n))
      this.#fail("told", `${own.seq} is left out`);
    if (!this.#known.isNewestTold(handled, log)) this.#fail("handled", "the newest is left out");
    if (handled !== null && !this.#known.isHandled(handled))
      this.#fail("handled", `${handled.message_id} was not handled`);
    this.#judgesGaps(gaps);
    if (handled === null && gaps.length === 0 && this.#duty(spot?.seq) === "must not")
      this.#fail("idle", `${spot?.seq} over ${this.#of(this.#store).seq}`);
  }

  #judgesGaps(gaps: Receipt["gaps"]): void {
    const fault = this.#gaps.fault(gaps);
    if (fault !== undefined) this.#fail(fault.statement, fault.detail);
  }
}
