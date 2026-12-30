import type { SessionMailPage, SessionPlace } from "@legion/contracts/envoy-native";
import type { SentReceipt } from "./mailbox-order-places";
import type { How, MailService, Receipt } from "./mailbox-order-service";
import type { Question, ReadDemand } from "./mailbox-order-statements";

const GIVEN_UP_MS = 2 * 60_000;

interface Other {
  readonly other: string;
}

interface Read {
  readonly demand: ReadDemand;
  readonly question: Question;
  readonly isForGaps: boolean;
  readonly answer?: SessionMailPage | Other;
}

export class MailboxReads {
  #open: readonly Read[] = [];

  get size(): number {
    return this.#open.length;
  }

  asks(read: Read): void {
    this.#open = [...this.#open, read];
  }

  reaches(service: MailService, how: How, which: 0 | -1): boolean {
    const read = this.#open.filter(({ answer }) => answer === undefined).at(which);
    if (read === undefined) return false;
    const answer = service.page(read.demand, how) ?? { other: service.store };
    this.#open = this.#open.map((one) => (one === read ? { ...one, answer } : one));
    return true;
  }

  answers(which: 0 | -1) {
    const read = this.#open.filter(({ answer }) => answer !== undefined).at(which);
    if (read?.answer === undefined) return undefined;
    this.#open = this.#open.filter((one) => one !== read);
    return { ...read, answer: read.answer };
  }

  confirms(confirm: (demand: ReadDemand) => ReadDemand): void {
    this.#open = this.#open.map((read) => ({ ...read, demand: confirm(read.demand) }));
  }

  expires(now: number): readonly Question[] {
    const over = this.#open.filter(({ question }) => now - question.sentAt >= GIVEN_UP_MS);
    this.#open = this.#open.filter((read) => !over.includes(read));
    return over.map(({ question }) => question);
  }

  loses(): Question | undefined {
    const [first, ...others] = this.#open;
    this.#open = others;
    return first?.question;
  }

  drops(): void {
    this.#open = [];
  }
}

interface Sent {
  readonly token: SentReceipt;
  readonly sentAt: number;
  readonly isLate: boolean;
  readonly answer?: SessionPlace | Other;
}

export class MailboxReceipts {
  told: Receipt["handled"] = null;
  answered = 0;
  #open: readonly Sent[] = [];

  get isBusy(): boolean {
    return this.#open.some(({ isLate }) => !isLate);
  }

  sends(token: SentReceipt, sentAt: number): void {
    this.#open = [...this.#open, { token, sentAt, isLate: false }];
  }

  reaches(service: MailService, isHeldBack: boolean, late: boolean): boolean {
    const sent = this.#open.find(({ isLate, answer }) => isLate === late && answer === undefined);
    if (sent === undefined) return false;
    const answer = service.receives(sent.token.receipt, isHeldBack) ?? { other: service.store };
    this.#open = this.#open.map((one) => (one === sent ? { ...one, answer } : one));
    return true;
  }

  answers(late: boolean) {
    const sent = this.#open.find(({ isLate, answer }) => isLate === late && answer !== undefined);
    if (sent?.answer === undefined) return undefined;
    this.#open = this.#open.filter((one) => one !== sent);
    this.answered += 1;
    return { ...sent, answer: sent.answer };
  }

  countsAsLost(): boolean {
    const isPossible = this.isBusy;
    this.#open = this.#open.map((one) => ({ ...one, isLate: true }));
    return isPossible;
  }

  loses(): SentReceipt | undefined {
    const sent = this.#open.find(({ isLate }) => !isLate);
    this.#open = this.#open.filter((one) => one !== sent);
    return sent?.token;
  }

  drops(): void {
    this.#open = [];
  }
}
