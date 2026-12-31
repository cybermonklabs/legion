import type { NativeClock } from "./clock";

/** Callers arriving during a token request share the next request, not that older token. */
export class SignInRequests {
  readonly #waiting: (() => void)[] = [];
  #running = false;
  #closed = false;
  #cancel: (() => void) | undefined;
  readonly #life = new AbortController();

  constructor(
    readonly clock: NativeClock,
    readonly random: () => number,
    readonly run: (signal: AbortSignal) => Promise<void>,
    readonly warn: (error: unknown) => void
  ) {}

  ask(done: () => void): void {
    if (this.#closed) return;
    this.#waiting.push(done);
    if (!this.#running) void this.#go();
  }

  close(): void {
    this.#closed = true;
    this.#waiting.length = 0;
    this.#life.abort();
    this.#cancel?.();
  }

  async #go(): Promise<void> {
    this.#running = true;
    while (this.#waiting.length > 0 && !this.#closed) {
      const active = this.#waiting.splice(0);
      let tries = 0;
      for (;;) {
        try {
          await this.run(this.#life.signal);
          if (!this.#closed)
            for (const done of active) {
              try {
                done();
              } catch (error) {
                this.warn(error);
              }
            }
          break;
        } catch (error) {
          if (this.#closed) break;
          this.warn(error);
          const ms = Math.min(5000 * 2 ** Math.min(tries++, 3), 30000) * (1 + this.random() / 4);
          const { promise, resolve } = Promise.withResolvers<void>();
          const cancel = this.clock.setTimer(ms, resolve);
          this.#cancel = () => {
            cancel();
            resolve();
          };
          await promise;
          if (this.#closed) break;
        }
      }
    }
    this.#running = false;
  }
}
