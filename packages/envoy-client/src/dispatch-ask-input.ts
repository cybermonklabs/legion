import { DISPATCH_ASK_QUESTION_MAX_UNITS, DISPATCH_EVENT_BODY_MAX } from "@legion/contracts";
import { codeRanges } from "@legion/contracts/code-ranges";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { goSpaceAtEnd } from "./go-space";

// The closing fence of the fenced code block that text ends inside, on a line of its own, or ""
// where a paragraph after text is not code. It is the Dispatch server's fenceCloser
// (usecases/asking/words.go): a reference footer or a paragraph of pictures added after an ask's
// wording first closes that block, so neither is code. Dispatch stores an ask's question with each
// CR LF and lone CR as LF (lineending.ToLF), and finds its fences there, so this reads text so.
export function fenceCloser(text: string): string {
  const lined = text.replace(/\r\n?/g, "\n");
  const probe = `${lined}\n\nx`;
  const at = probe.length - 1;
  for (const span of codeRanges(probe, { wholeText: true })) {
    if (!span.block || span.start > at || span.end <= at) continue;
    const opener = (probe.slice(span.start).split("\n", 1)[0] ?? "").replace(/^ +/, "");
    const fence = /^(?:`+|~+)/.exec(opener)?.[0] ?? "";
    if (fence.length < 3) return "";
    return lined.endsWith("\n") ? fence : `\n${fence}`;
  }
  return "";
}

export function withAskPictures(question: string, lines: readonly string[]): string {
  if (lines.length === 0) return question;
  const head = question.replace(goSpaceAtEnd, "");
  return head === "" ? lines.join("\n") : `${head}${fenceCloser(head)}\n\n${lines.join("\n")}`;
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
