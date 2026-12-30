import type { MailboxIdentities } from "./mailbox-order-identities";
import type { Receipt } from "./mailbox-order-service";
import type { Duty, Fail } from "./mailbox-order-statements";

const PAUSE_FIRST_MS = 5_000;
const PAUSE_MAX_MS = 30_000;

interface Pause {
  readonly why: "lower" | "no answer";
  readonly from: number;
  readonly to: number;
}

function step(nth: number): number {
  return Math.min(PAUSE_FIRST_MS * 2 ** (nth - 1), PAUSE_MAX_MS);
}

/**
 * Judges receipts by what goes out, when it goes, and what the service answers. All mailboxes share one call, so each
 * earlier pause can count in the growth of the later ones, and the pause after a receipt without an answer stands in any
 * mailbox. So the judge has an earliest and a latest time for a place that goes again.
 */
export class PlaceJudge {
  readonly #known: MailboxIdentities;
  readonly #fail: Fail;
  #answered = 0n;
  #sent = -1n;
  #sentAt = 0;
  #isNew = false;
  #isExtra = false;
  #isUnsure = true;
  #pause?: Pause;
  #lower = 0;
  #lowerSince = 0;
  #unanswered = 0;

  constructor(known: MailboxIdentities, fail: Fail) {
    this.#known = known;
    this.#fail = fail;
  }

  get answered(): bigint {
    return this.#isUnsure ? 0n : this.#answered;
  }

  leavesMailbox(): void {
    this.#answered = 0n;
    this.#sent = -1n;
    this.#isUnsure = true;
    if (this.#pause?.why === "lower") this.#pause = undefined;
    this.#lowerSince = 0;
  }

  goesBack(): void {
    this.#isUnsure = true;
  }

  receipt(receipt: Receipt | undefined, log: string, isSafe: boolean, now: number): void {
    if (this.#known.bound === undefined) {
      if (receipt !== undefined) this.#fail("first", "one goes");
      return;
    }
    if (receipt === undefined) this.#omits(log, now);
    else this.#sends(receipt, log, isSafe, now);
  }

  answers({ store, spot }: Receipt, place: bigint, here: string | undefined, now: number): void {
    if (store !== here) return;
    const isRise = place > this.#answered;
    this.#answered = place;
    this.#isUnsure = false;
    if (spot === undefined && this.#sent < 0n) return;
    if (place >= this.#sent) {
      this.#pause = undefined;
      this.#lower = 0;
      this.#lowerSince = 0;
      this.#unanswered = 0;
      return;
    }
    const old = this.#pause;
    this.#lower += 1;
    this.#lowerSince = isRise || this.#isNew ? 1 : this.#lowerSince + (this.#isExtra ? 0 : 1);
    const from = this.#sentAt + step(Math.max(this.#lowerSince, 1));
    const to = now + step(this.#lower + this.#unanswered) * 1.25;
    this.#pause =
      this.#isExtra && old !== undefined
        ? { why: "lower", from: Math.min(old.from, from), to: Math.max(old.to, to) }
        : { why: "lower", from, to };
  }

  loses(now: number): void {
    this.#unanswered += 1;
    const to = Math.max(this.#pause?.to ?? 0, now + PAUSE_MAX_MS * 1.25);
    this.#pause = { why: "no answer", from: this.#pause?.from ?? 0, to };
  }

  connects(): void {
    if (this.#pause?.why === "no answer") this.#pause = undefined;
    else if (this.#pause !== undefined) this.#pause = { ...this.#pause, from: 0 };
  }

  #isSilent(now: number): boolean {
    return this.#pause?.why === "no answer" && now < this.#pause.to;
  }

  #duty(own: bigint | undefined, now: number): Duty {
    if (own === undefined || own <= this.#answered) return this.#isUnsure ? "may" : "must not";
    if (own > this.#sent) return this.#isSilent(now) ? "may" : "must";
    if (this.#pause === undefined || now >= this.#pause.to) return "must";
    return now >= this.#pause.from ? "may" : "must not";
  }

  #omits(log: string, now: number): void {
    if (this.#isSilent(now)) return;
    const own = this.#known.own?.seq;
    if (this.#duty(own, now) === "must")
      this.#fail(
        (own ?? -1n) > this.#sent ? "fresh" : "again",
        `${own} over ${this.#answered} stays`
      );
    if (!this.#known.isNewestTold(null, log)) this.#fail("handled", "the newest is left out");
    const fault = this.#known.faultOfGaps([]);
    if (fault !== undefined) this.#fail("gap", fault);
  }

  #sends({ spot, handled, gaps }: Receipt, log: string, isSafe: boolean, now: number): void {
    const { bound = 0n, own, firstOpen } = this.#known;
    if (!isSafe) this.#fail("passed", "the library's own check stops it");
    if (spot !== undefined) {
      const known = this.#known.spotAt(spot.seq);
      if (firstOpen !== undefined && spot.seq >= firstOpen)
        this.#fail("passed", "a copy is unfinished");
      if (spot.seq > bound) this.#fail("passed", "the reading is not there yet");
      if (known?.log_seq !== spot.log_seq || known.log_id !== spot.log_id)
        this.#fail("passed", "it is not that copy's own place in the log");
    }
    if (own !== undefined && own.seq > (spot?.seq ?? -1n))
      this.#fail("told", `${own.seq} is left out`);
    if (!this.#known.isNewestTold(handled, log)) this.#fail("handled", "the newest is left out");
    if (handled !== null && !this.#known.isHandled(handled))
      this.#fail("handled", `${handled.message_id} was not handled`);
    const fault = this.#known.faultOfGaps(gaps);
    if (fault !== undefined) this.#fail("gap", fault);
    const isForPlace = handled === null && gaps.length === 0;
    if (isForPlace && this.#duty(spot?.seq, now) === "must not") {
      const isOwed = (spot?.seq ?? -1n) > this.#answered;
      this.#fail(isOwed ? "pause" : "idle", `${spot?.seq} over ${this.#answered}`);
    }
    this.#isNew = spot !== undefined && spot.seq > this.#sent;
    this.#isExtra = !isForPlace && !this.#isNew && now < (this.#pause?.from ?? 0);
    this.#sentAt = now;
    if (this.#isNew) this.#sent = spot?.seq ?? this.#sent;
  }
}
