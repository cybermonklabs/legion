import { LoggableError } from "../errors";
import type { NativeClock } from "./clock";
import type { SignedIn } from "./mail-connection";
import { repeatPause } from "./wait";

const AGAIN_FIRST_MS = 2_000;
const AGAIN_MAX_MS = 30_000;
const DIAL_MS = 20_000;

export class MailDial {
  #tries = 0;
  #pathQuestions = 0;
  #cancelPause: (() => void) | undefined;
  #cancelDial: (() => void) | undefined;

  constructor(
    readonly clock: NativeClock,
    readonly random: () => number
  ) {}

  stood(): void {
    this.#tries = 0;
  }

  pathKnown(): void {
    this.#pathQuestions = 0;
  }

  close(): void {
    this.#cancelPause?.();
    this.#cancelDial?.();
  }

  async signIn(open: (signal: AbortSignal) => Promise<SignedIn>): Promise<SignedIn> {
    const expired = Promise.withResolvers<never>();
    const life = new AbortController();
    const expire = () => {
      life.abort();
      expired.reject(new LoggableError(`the connection did not open within ${DIAL_MS} ms`));
    };
    this.#cancelDial = expire;
    const cancel = this.clock.setTimer(DIAL_MS, expire);
    const signingIn = (async () => open(life.signal))();
    signingIn.then(
      (signed) => {
        if (life.signal.aborted) void signed.connection.close();
      },
      () => {}
    );
    try {
      return await Promise.race([signingIn, expired.promise]);
    } finally {
      cancel();
      this.#cancelDial = undefined;
    }
  }

  pause(): Promise<void> {
    const most = Math.min(AGAIN_FIRST_MS * 2 ** Math.min(this.#tries, 5), AGAIN_MAX_MS);
    this.#tries += 1;
    return this.#wait((most / 2) * (1 + this.random()));
  }

  pauseForPath(): Promise<void> {
    this.#pathQuestions += 1;
    return this.#wait(repeatPause(this.#pathQuestions, this.random));
  }

  #wait(ms: number): Promise<void> {
    const { promise, resolve } = Promise.withResolvers<void>();
    const cancel = this.clock.setTimer(ms, resolve);
    this.#cancelPause = () => {
      cancel();
      resolve();
    };
    return promise;
  }
}
