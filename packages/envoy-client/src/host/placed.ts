import type { Placed, TakenBack } from "./session-mail-host";

export class MessageStopped extends Error {
  constructor() {
    super("a Stop ended this message");
  }
}

export type GivenUp = Exclude<TakenBack, "seen">;

export interface PlacedWork<Effect> {
  readonly signal: AbortSignal;
  isTaken(): boolean;
  hand(): void;
  end(effect: Effect): void;
  giveUp(word: GivenUp, effect: Effect): void;
  fail(error: unknown): void;
}

export function place<Effect>(
  run: (work: PlacedWork<Effect>) => Promise<void>,
  takeOut: (forStop: boolean) => TakenBack | Promise<TakenBack>
): Placed<Effect> {
  const admitted = Promise.withResolvers<void>();
  const effect = Promise.withResolvers<Effect>();
  admitted.promise.catch(() => undefined);
  effect.promise.catch(() => undefined);
  const lease = new AbortController();
  let state: "made" | "handed" | "taken" = "made";
  let asks = 0;
  let givenUp: { readonly word: GivenUp; readonly end: () => void } | undefined;
  const work: PlacedWork<Effect> = {
    signal: lease.signal,
    isTaken: () => state === "taken",
    hand() {
      if (state === "made") state = "handed";
      admitted.resolve();
    },
    end(value) {
      work.hand();
      effect.resolve(value);
    },
    giveUp(word, value) {
      if (state === "taken") return;
      givenUp = { word, end: () => work.end(value) };
      if (asks === 0) givenUp.end();
    },
    fail(error) {
      if (state === "taken") return;
      admitted.reject(error);
      effect.reject(error);
    },
  };
  run(work).catch(work.fail);
  return {
    admitted: admitted.promise,
    effect: effect.promise,
    async takeBack(forStop = false) {
      asks += 1;
      let told: TakenBack = "taken";
      try {
        if (state === "handed") told = await takeOut(forStop);
      } finally {
        asks -= 1;
      }
      const word = forStop ? (givenUp?.word ?? told) : told;
      if (word !== "taken" && !(forStop && word === "not-known")) {
        givenUp?.end();
        return word;
      }
      state = "taken";
      lease.abort(forStop ? new MessageStopped() : new Error("the message was taken back"));
      return word;
    },
  };
}
