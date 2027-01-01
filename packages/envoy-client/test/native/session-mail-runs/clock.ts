import type { NativeClock } from "../../../src/native/clock";

interface Timer {
  readonly at: number;
  readonly run: () => void;
}

/** A clock that stands until the player moves it. A timer runs only where the player says that the time has come. */
export class RunClock implements NativeClock {
  #now: number;
  readonly #timers: Timer[] = [];

  constructor(now: number) {
    this.#now = now;
  }

  now(): number {
    return this.#now;
  }

  moveTo(now: number): void {
    this.#now = now;
  }

  setTimer(ms: number, run: () => void): () => void {
    const timer = { at: this.#now + Math.max(ms, 0), run };
    const later = this.#timers.findIndex(({ at }) => at > timer.at);
    this.#timers.splice(later < 0 ? this.#timers.length : later, 0, timer);
    return () => {
      const at = this.#timers.indexOf(timer);
      if (at >= 0) this.#timers.splice(at, 1);
    };
  }

  next(): number | undefined {
    return this.#timers[0]?.at;
  }

  /** Runs the first timer that is due. False where none is. */
  runOne(): boolean {
    const [first] = this.#timers;
    if (first === undefined || first.at > this.#now) return false;
    this.#timers.shift();
    first.run();
    return true;
  }
}
