import type { SessionMailPage, SessionPlace } from "@legion/contracts/envoy-native";
import {
  handled,
  isPlaceNew,
  isReadHeard,
  isSafe,
  type Mailbox,
  pageShown,
  place,
  type ReadCall,
  type ReceiptCall,
  sendPlace,
  standingPlace,
} from "../../src/native/mailbox";
import type { MailboxHost } from "./mailbox-order-host";
import type { MailboxJudge } from "./mailbox-order-judge";
import { isNewer, type MailService, type Receipt, SESSION } from "./mailbox-order-service";
import type { Question } from "./mailbox-order-statements";

const PAUSES_MS = [5_000, 10_000, 20_000];
const PAUSE_LONGEST_MS = 30_000;
const JITTER_MIDDLE = 1.125;

interface Other {
  readonly other: string;
}

interface Read {
  readonly demand: ReadCall;
  readonly question: Question;
  readonly isForGaps: boolean;
  readonly answer?: SessionMailPage | Other;
}

/** The tries whose page can still come, the oldest first, also those of a read that has ended. */
export class MailboxReads {
  #open: readonly Read[] = [];

  get size(): number {
    return this.#open.length;
  }

  triesOf({ readsFrom }: Mailbox): number {
    return this.#open.filter(({ demand }) => demand.moment > readsFrom).length;
  }

  asks(read: Read): void {
    this.#open = [...this.#open, read];
  }

  givesUp(mailbox: Mailbox, now: number): void {
    this.#open = this.#open.filter(({ demand }) => isReadHeard(mailbox, demand, now));
  }

  reaches(service: MailService, how: Parameters<MailService["page"]>[1]): boolean {
    const read = this.#open.find(({ answer }) => answer === undefined);
    if (read === undefined) return false;
    const answer = service.page(read.demand, how) ?? { other: service.store };
    this.#open = this.#open.map((one) => (one === read ? { ...one, answer } : one));
    return true;
  }

  answers(which: number) {
    const { answer, ...read } = this.#open[which] ?? {};
    if (read.demand === undefined || answer === undefined) return undefined;
    this.#open = this.#open.filter((_read, at) => at !== which);
    return { ...read, answer };
  }

  drops(): void {
    this.#open = [];
  }
}

/**
 * The one normal receipt call of a program. Its pauses are its own copy of the session's, and a new connection allows one
 * call at once. A real pause is longer by up to a quarter, and here always by the middle of that.
 */
export class MailboxReceipts {
  told: Receipt["handled"] = null;
  #open?: {
    readonly sent: Receipt;
    readonly call: ReceiptCall;
    readonly answer?: SessionPlace | Other;
  };
  #tries = 0;
  #until = 0;
  #isLower = false;

  asks(
    mailbox: Mailbox,
    host: MailboxHost,
    judge: MailboxJudge,
    log: string,
    now: number
  ): Mailbox | undefined {
    const { store, savedGaps: gaps } = mailbox;
    if (this.#open !== undefined || store === undefined) return undefined;
    const last = handled(mailbox, log);
    const fresh = last !== null && isNewer(last, this.told, log) ? last : null;
    if (this.#isLower && isPlaceNew(mailbox)) this.#allowsOne(0);
    const isRepeat = place(mailbox) !== undefined && now >= this.#until;
    const isOwed = isRepeat || isPlaceNew(mailbox) || fresh !== null || gaps.length > 0;
    if (!isOwed || !judge.hasRead) {
      judge.receipt(undefined, log, true, now);
      return undefined;
    }
    const spot = standingPlace(mailbox);
    const sent: Receipt = { store, handled: fresh, gaps, ...(spot === undefined ? {} : { spot }) };
    const held = host.held.map(({ store: at, copy }) => ({ store: at, spot: copy }));
    judge.receipt(sent, log, isSafe(mailbox, held, host.refusals, spot), now);
    this.#open = { sent, call: { mailbox_id: store, gaps } };
    this.#until = now + (PAUSES_MS[this.#tries] ?? PAUSE_LONGEST_MS) * JITTER_MIDDLE;
    this.#tries += 1;
    this.#isLower = false;
    return sendPlace(mailbox, spot);
  }

  reaches(service: MailService, heldBack: boolean): boolean {
    if (this.#open === undefined || this.#open.answer !== undefined) return false;
    const answer = service.receives(this.#open.sent, heldBack) ?? { other: service.store };
    this.#open = { ...this.#open, answer };
    return true;
  }

  sees(read: ReadCall, page: SessionMailPage): void {
    if (this.#open === undefined) return;
    this.#open = { ...this.#open, call: pageShown(this.#open.call, read, page, SESSION) };
  }

  answers({ sentPlace = 0n }: Mailbox) {
    const { sent, call, answer } = this.#open ?? {};
    if (sent === undefined || call === undefined || answer === undefined) return undefined;
    this.#open = undefined;
    this.#isLower = !("other" in answer) && answer.seq < sentPlace;
    if (!this.#isLower) this.#allowsOne(0);
    return { sent, call, answer };
  }

  loses(): boolean {
    const isOpen = this.#open !== undefined;
    this.#open = undefined;
    return isOpen;
  }

  cuts(now: number): void {
    this.#open = undefined;
    this.#allowsOne(now);
  }

  #allowsOne(now: number): void {
    this.#tries = 0;
    this.#until = now;
  }
}
