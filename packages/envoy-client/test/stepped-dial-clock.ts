import type { NatsDialClock } from "../src/nats-connection";

export interface SteppedDialClock {
  readonly clock: NatsDialClock;
  armed(): readonly number[];
  pass(ms: number): void;
}

export function steppedDialClock(): SteppedDialClock {
  let reading = 0;
  const pending = new Set<{ readonly ms: number; readonly at: number; readonly run: () => void }>();
  const hold = (ms: number, run: () => void): (() => void) => {
    const timer = { ms, at: reading + ms, run };
    pending.add(timer);
    return () => void pending.delete(timer);
  };
  return {
    clock: {
      now: () => reading,
      sleep: (ms) => {
        const { promise, resolve } = Promise.withResolvers<void>();
        hold(ms, resolve);
        return promise;
      },
      arm: hold,
    },
    armed: () => [...pending].map((timer) => timer.ms),
    pass: (ms) => {
      reading += ms;
      for (const timer of [...pending].sort((left, right) => left.at - right.at)) {
        if (timer.at > reading || !pending.delete(timer)) continue;
        timer.run();
      }
    },
  };
}
