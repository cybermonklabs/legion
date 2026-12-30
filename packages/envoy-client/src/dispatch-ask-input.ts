import { DISPATCH_ASK_QUESTION_MAX_UNITS, DISPATCH_EVENT_BODY_MAX } from "@legion/contracts";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { goSpaceAtEnd } from "./go-space";

export function withAskPictures(question: string, lines: readonly string[]): string {
  if (lines.length === 0) return question;
  const head = question.replace(goSpaceAtEnd, "");
  return head === "" ? lines.join("\n") : `${head}\n\n${lines.join("\n")}`;
}

export function askWordingProblem(question: string, options: unknown): string | undefined {
  let units = question.replace(/\r\n?/g, "\n").length;
  if (Array.isArray(options)) {
    for (const option of options) {
      if (typeof option?.label === "string")
        units += goTrimSpace(option.label).replace(/\r\n?/g, "\n").length;
      if (typeof option?.description === "string")
        units += option.description.replace(/\r\n?/g, "\n").length;
    }
  }
  if (units > DISPATCH_EVENT_BODY_MAX) {
    return `CAP_EXCEEDED: The question and options are ${units} UTF-16 units. Shorten them to ${DISPATCH_EVENT_BODY_MAX} or fewer.`;
  }
  return undefined;
}

export function askInputProblem(value: unknown, field: "question" | "summary"): string | undefined {
  if (typeof value === "string" && value.length > DISPATCH_ASK_QUESTION_MAX_UNITS) {
    return `The ${field} is ${value.length} UTF-16 units. Shorten it to ${DISPATCH_ASK_QUESTION_MAX_UNITS} or fewer. Link supporting details instead.`;
  }
  return undefined;
}
