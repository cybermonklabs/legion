import type { DeliveryWork, NoDisplayOutcome } from "@legion/envoy-client/host/records"

export class HeldElsewhereError extends Error {}

export function passedOver<Outcome>(
  work: DeliveryWork<Outcome>,
): DeliveryWork<Outcome | NoDisplayOutcome> {
  const isElsewhere = (error: unknown): error is HeldElsewhereError =>
    error instanceof HeldElsewhereError
  return {
    admitted: work.admitted.catch((error: unknown) => {
      if (!isElsewhere(error)) throw error
    }),
    effect: work.effect.catch((error: unknown) => {
      if (!isElsewhere(error)) throw error
      return {
        kind: "passed-over",
        shown: false,
        reason: error.message,
        heldElsewhere: true,
      } as const
    }),
  }
}
