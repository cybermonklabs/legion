import type { Duty } from "./mailbox-order-statements";

/** Which mailbox is the present one, by all that names one. No restore brings an old name back, so one that was left stays old. */
export class MailboxNames {
  #heard = 0;
  #other?: string;
  #otherAt = 0;
  #duty: Duty = "must not";
  readonly #left = new Set<string>();

  get heard(): number {
    return this.#heard;
  }

  get duty(): Duty {
    return this.#duty;
  }

  leaves(store: string | undefined): void {
    if (store !== undefined) this.#left.add(store);
  }

  names(store: string, own: string | undefined): void {
    if (store === own) {
      if (this.#duty === "must") this.#duty = "may";
      return;
    }
    this.#heard += 1;
    if (this.#left.has(store)) {
      if (this.#duty === "must not") this.#duty = "may";
      return;
    }
    if (this.#other !== store) this.#otherAt = this.#heard;
    this.#other = store;
    this.#duty = "must";
  }

  settles(heard: number, own: string): void {
    if (heard === this.#heard) {
      this.#duty = "must not";
      if (this.#other !== undefined && this.#other !== own) this.#left.add(this.#other);
    } else if (this.#duty === "must" && (heard >= this.#otherAt || own === this.#other)) {
      this.#duty = "may";
    }
  }
}
