export class HeldCopies {
  readonly #until = new Map<string, number>();
  readonly #fail: (detail: string) => void;

  constructor(fail: (detail: string) => void) {
    this.#fail = fail;
  }

  putsOff(key: string, until: number): void {
    this.#until.set(key, until);
  }

  opens(key: string, now: number): void {
    const until = this.#until.get(key) ?? 0;
    if (now < until) this.#fail(`${key} comes ${until - now} ms too early`);
  }
}
