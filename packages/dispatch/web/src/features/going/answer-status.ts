/** The sentence of a Dispatch with no answering model. */
export const NO_MODEL_WORDS = "Answers are off on this Dispatch: it has no answering model.";
export const MODEL_UNREACHABLE_WORDS = "Dispatch could not reach the model.";
export const ANSWER_WITHDRAWN_WORDS =
  "Dispatch withdrew this answer because a comment or message it read was deleted.";

/** A wait frame without a valid time ends the wait. */
export function waitUntil(until: unknown): string | undefined {
  return typeof until === "string" && !Number.isNaN(Date.parse(until)) ? until : undefined;
}
