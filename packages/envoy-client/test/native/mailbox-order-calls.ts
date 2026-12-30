import type { SessionMailGap, SessionMailPage, SessionPlace } from "@legion/contracts/envoy-native";
import {
  confirmIn,
  handled,
  isPlaceNew,
  isSafe,
  type Mailbox,
  place,
  type ReadCall,
  sendPlace,
  standingPlace,
} from "../../src/native/mailbox";
import { canGo, type Pace, reconnect, sent as waits } from "../../src/native/session-waits";
import type { MailboxHost } from "./mailbox-order-host";
import type { MailboxJudge } from "./mailbox-order-judge";
import { isNewer, type MailService, type Receipt } from "./mailbox-order-service";
import type { Question } from "./mailbox-order-statements";

interface Other {
  readonly other: string;
}

interface Read {
  readonly demand: ReadCall;
  readonly question: Question;
  readonly isForGaps: boolean;
  readonly answer?: SessionMailPage | Other;
}

/** The tries of the one read call, the oldest first. A new version of the reading waits for none of the old ones. */
export class MailboxReads {
  #open: readonly Read[] = [];

  get size(): number {
    return this.#open.length;
  }

  asks(read: Read): void {
    const { version } = read.demand;
    this.#open = [...this.#open.filter(({ demand }) => demand.version === version), read];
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
    this.#open = this.#open.slice(which + 1);
    return { ...read, answer };
  }

  confirms(gaps: readonly SessionMailGap[]): void {
    this.#open = this.#open.map((read) => ({ ...read, demand: confirmIn(read.demand, gaps) }));
  }

  drops(): void {
    this.#open = [];
  }
}

export class MailboxReceipts {
  told: Receipt["handled"] = null;
  #open?: { readonly sent: Receipt; readonly answer?: SessionPlace | Other };
  #pace: Pace = {};

  asks(
    mailbox: Mailbox,
    host: MailboxHost,
    judge: MailboxJudge,
    log: string,
    now: number
  ): Mailbox | undefined {
    const { store, savedGaps: gaps } = mailbox;
    if (this.#open !== undefined || store === undefined) return undefined;
    const last = handled(mailbox);
    const fresh = last !== null && isNewer(last, this.told, log) ? last : null;
    const isRepeat = place(mailbox) !== undefined && canGo(this.#pace, now);
    const isOwed = isRepeat || isPlaceNew(mailbox) || fresh !== null || gaps.length > 0;
    if (!isOwed || !judge.hasRead) {
      judge.receipt(undefined, log, true, now);
      return undefined;
    }
    const spot = standingPlace(mailbox);
    const sent: Receipt = { store, handled: fresh, gaps, ...(spot === undefined ? {} : { spot }) };
    const held = host.held.map(({ store: at, copy }) => ({ store: at, spot: copy }));
    judge.receipt(sent, log, isSafe(mailbox, held, host.refusals, spot), now);
    this.#open = { sent };
    this.#pace = waits(this.#pace, 1, now, () => 0.5);
    return sendPlace(mailbox, spot);
  }

  reaches(service: MailService, heldBack: boolean): boolean {
    if (this.#open === undefined || this.#open.answer !== undefined) return false;
    const { sent } = this.#open;
    const answer = service.receives(sent, heldBack) ?? { other: service.store };
    this.#open = { sent, answer };
    return true;
  }

  answers({ sentPlace = 0n }: Mailbox) {
    const { sent, answer } = this.#open ?? {};
    if (sent === undefined || answer === undefined) return undefined;
    this.#open = undefined;
    if ("other" in answer || answer.seq >= sentPlace) this.#pace = {};
    return { sent, answer };
  }

  loses(): boolean {
    const isOpen = this.#open !== undefined;
    this.#open = undefined;
    return isOpen;
  }

  cuts(now: number): void {
    this.#open = undefined;
    this.#pace = reconnect(this.#pace, now);
  }
}
