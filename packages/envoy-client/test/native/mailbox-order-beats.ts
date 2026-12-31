import type { MailService } from "./mailbox-order-service";

const OPEN_MAX = 2;

export interface Beat {
  readonly sentAt: number;
  readonly receipts: number;
  readonly store: string;
  readonly last: bigint;
  readonly log: string;
  readonly hasGaps: boolean;
}

export class MailboxBeats {
  #out: readonly Pick<Beat, "sentAt" | "receipts">[] = [];
  #judged: readonly Beat[] = [];

  goes(sentAt: number, receipts: number): boolean {
    if (this.#out.length + this.#judged.length >= OPEN_MAX) return false;
    this.#out = [...this.#out, { sentAt, receipts }];
    return true;
  }

  reaches({ store, last, log, gaps }: MailService): boolean {
    const [first, ...others] = this.#out;
    if (first === undefined) return false;
    this.#out = others;
    this.#judged = [...this.#judged, { ...first, store, last, log, hasGaps: gaps.length > 0 }];
    return true;
  }

  answers(which: 0 | -1): Beat | undefined {
    const beat = this.#judged.at(which);
    this.#judged = this.#judged.filter((one) => one !== beat);
    return beat;
  }

  drops(): void {
    this.#out = [];
    this.#judged = [];
  }
}
