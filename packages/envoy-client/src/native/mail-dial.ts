import { LoggableError } from "../errors";
import type { NativeClock } from "./clock";
import type { SignedIn } from "./mail-connection";

const AGAIN_FIRST_MS = 2_000;
const AGAIN_MAX_MS = 30_000;
const DIAL_MS = 20_000;

/** Bounds each sign-in and owns the pauses between connection attempts. */
export class MailDial {
  #tries = 0;
  #cancelPause: (() => void) | undefined;
  #cancelDial: (() => void) | undefined;

  constructor(
    readonly clock: NativeClock,
    readonly random: () => number
  ) {}

  stood(): void {
    this.#tries = 0;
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
      expired.reject(new LoggableError(`the role connection did not open within ${DIAL_MS} ms`));
    };
    this.#cancelDial = expire;
    const cancel = this.clock.setTimer(DIAL_MS, expire);
    const signingIn = (async () => open(life.signal))();
    signingIn.then(
      (signed) => {
        if (life.signal.aborted) signed.connection.close().catch(() => {});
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
    const { promise, resolve } = Promise.withResolvers<void>();
    const cancel = this.clock.setTimer((most / 2) * (1 + this.random()), resolve);
    this.#cancelPause = () => {
      cancel();
      resolve();
    };
    return promise;
  }
}
