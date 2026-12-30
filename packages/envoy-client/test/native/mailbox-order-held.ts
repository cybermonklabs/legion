export class HeldCopies {
  readonly #until = new Map<string, number>();
  readonly #now: () => number;
  readonly #fail: (detail: string) => void;

  constructor(now: () => number, fail: (detail: string) => void) {
    this.#now = now;
    this.#fail = fail;
  }

  putsOff(key: string, until: number): void {
    this.#until.set(key, until);
  }

  opens(key: string): void {
    const early = (this.#until.get(key) ?? 0) - this.#now();
    if (early > 0) this.#fail(`${key} comes ${early} ms too early`);
  }
}
