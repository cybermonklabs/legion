import type { Fail } from "./mailbox-order-statements";

export class HeldCopies {
  readonly #until = new Map<string, number>();
  readonly #now: () => number;
  readonly #judge: { readonly fail: Fail };

  constructor(now: () => number, judge: { readonly fail: Fail }) {
    this.#now = now;
    this.#judge = judge;
  }

  putsOff(key: string, until: number): void {
    this.#until.set(key, until);
  }

  opens(key: string): void {
    const early = (this.#until.get(key) ?? 0) - this.#now();
    if (early > 0) this.#judge.fail("held", `${key} comes ${early} ms too early`);
  }
}
