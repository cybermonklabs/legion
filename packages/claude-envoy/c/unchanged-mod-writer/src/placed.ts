import type { Placed, TakenBack } from "@legion/envoy-client/host/session-mail-host"

export type GivenUp = Exclude<TakenBack, "seen">

export interface PlacedWork<Effect> {
  readonly signal: AbortSignal
  isTaken(): boolean
  hand(): void
  end(effect: Effect): void
  giveUp(word: GivenUp): void
}

export function place<Effect>(
  run: (work: PlacedWork<Effect>) => Promise<void>,
  takeOut: (forStop: boolean) => Promise<TakenBack>,
): Placed<Effect> {
  const admitted = Promise.withResolvers<void>()
  const effect = Promise.withResolvers<Effect>()
  admitted.promise.catch(() => undefined)
  effect.promise.catch(() => undefined)
  const lease = new AbortController()
  let state: "made" | "handed" | "taken" = "made"
  let givenUp: GivenUp | undefined
  const work: PlacedWork<Effect> = {
    signal: lease.signal,
    isTaken: () => state === "taken",
    hand() {
      if (state === "made") state = "handed"
      admitted.resolve()
    },
    end(value) {
      work.hand()
      effect.resolve(value)
    },
    giveUp(word) {
      givenUp = word
    },
  }
  run(work).catch((error: unknown) => {
    if (state === "taken") return
    admitted.reject(error)
    effect.reject(error)
  })
  return {
    admitted: admitted.promise,
    effect: effect.promise,
    async takeBack(forStop = false) {
      const told = state === "handed" ? await takeOut(forStop) : "taken"
      const word = givenUp ?? told
      if (word !== "taken") return word
      state = "taken"
      lease.abort(new Error("the message was taken back"))
      return "taken"
    },
  }
}
