/** The sentence of a Dispatch with no answering model. */
export const NO_MODEL_WORDS = "Answers are off on this Dispatch: it has no answering model.";

/** A wait frame without a valid time ends the wait. */
export function waitUntil(until: unknown): string | undefined {
  return typeof until === "string" && !Number.isNaN(Date.parse(until)) ? until : undefined;
}
