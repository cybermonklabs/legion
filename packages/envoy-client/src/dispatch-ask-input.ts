import { DISPATCH_ASK_QUESTION_MAX_UNITS } from "@legion/contracts";

/** Checks the submitted field, before the client or server adds text to the ask. */
export function askInputProblem(value: unknown, field: "question" | "summary"): string | undefined {
  if (typeof value === "string" && value.length > DISPATCH_ASK_QUESTION_MAX_UNITS) {
    return `The ${field} is ${value.length} UTF-16 units. Shorten it to ${DISPATCH_ASK_QUESTION_MAX_UNITS} or fewer. Link supporting details instead.`;
  }
  return undefined;
}
