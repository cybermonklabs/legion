import { checkTimerMs, type NativeClock } from "../../src/native/clock";

/** A wait armed on a {@link DrivenClock} that has not fired or been cancelled. */
export interface DrivenTimer {
  /** The clock's reading at which it fires. */
  readonly dueAt: number;
  /** The wait it was armed with. */
  readonly ms: number;
}

/**
 * A `NativeClock` a test drives: time stands still until the test moves it, and a move fires each
 * wait that falls due, in order, so a test reads the code's timing and waits on no real period.
 */
export interface DrivenClock extends NativeClock {
  /**
   * Moves the clock `ms` on. Each wait that falls due on the way fires at its own due time (`now()`
   * reads that time inside it), earliest first and, at one time, in the order they were armed. A
   * wait that a fired one arms fires in the same move when it falls due within it.
   */
  advance(ms: number): void;
  /** The waits armed and not yet fired or cancelled, earliest first. */
  pending(): readonly DrivenTimer[];
}

interface Held extends DrivenTimer {
  readonly order: number;
  readonly fire: () => void;
}

/** A {@link DrivenClock} that starts at `start` milliseconds. */
export function drivenClock(start = 0): DrivenClock {
  let now = start;
  let armed = 0;
  const held: Held[] = [];
  const earliestFirst = (a: Held, b: Held) => a.dueAt - b.dueAt || a.order - b.order;
  return {
    now: () => now,
    setTimer(ms, fire) {
      checkTimerMs(ms);
      const timer: Held = { dueAt: now + ms, ms, order: armed++, fire };
      held.push(timer);
      return () => {
        const at = held.indexOf(timer);
        if (at >= 0) held.splice(at, 1);
      };
    },
    advance(ms) {
      if (!Number.isFinite(ms) || ms < 0) throw new RangeError(`${ms} ms is no move of the clock`);
      const until = now + ms;
      for (;;) {
        held.sort(earliestFirst);
        const next = held[0];
        if (next === undefined || next.dueAt > until) break;
        held.shift();
        now = next.dueAt;
        next.fire();
      }
      now = until;
    },
    pending: () => [...held].sort(earliestFirst).map(({ dueAt, ms }) => ({ dueAt, ms })),
  };
}
