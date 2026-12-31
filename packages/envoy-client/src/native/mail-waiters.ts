import type { NativeClock } from "./clock";

/** Rechecks bounded operations after any actor or heartbeat changes. */
export class MailWaiters {
  readonly #watchers = new Set<() => void>();

  constructor(readonly clock: NativeClock) {}

  look(): void {
    for (const watcher of this.#watchers) watcher();
  }

  until(is: () => boolean, by: () => number): Promise<boolean> {
    if (is()) return Promise.resolve(true);
    const { promise, resolve } = Promise.withResolvers<boolean>();
    let cancel = () => {};
    const look = () => {
      const isIt = is();
      const ms = by() - this.clock.now();
      cancel();
      if (!isIt && ms > 0) {
        cancel = this.clock.setTimer(ms, look);
        return;
      }
      this.#watchers.delete(look);
      resolve(isIt);
    };
    this.#watchers.add(look);
    look();
    return promise;
  }
}
