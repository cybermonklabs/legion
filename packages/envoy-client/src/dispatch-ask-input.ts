import { DISPATCH_ASK_QUESTION_MAX_UNITS } from "@legion/contracts/dispatch-tools";

/** This checks what the command was given, not the question the server stores after adding links. */
export function askInputProblem({ question }: Record<string, unknown>): string | undefined {
  if (typeof question !== "string") return undefined;
  if (question.length > DISPATCH_ASK_QUESTION_MAX_UNITS) {
    return `The question is ${question.length} UTF-16 units. Shorten it to ${DISPATCH_ASK_QUESTION_MAX_UNITS} or fewer. Link supporting details instead.`;
  }
  return undefined;
}
