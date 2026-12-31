import { DISPATCH_ASK_QUESTION_MAX_UNITS, DISPATCH_EVENT_BODY_MAX } from "@legion/contracts";
import { codeRanges } from "@legion/contracts/code-ranges";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { goSpaceAtEnd } from "./go-space";

const ASK_OPTIONS_MAX = 8;
// A UTF-16 surrogate with no partner, which JSON carries as an escape and Go reads as U+FFFD.
const LONE_SURROGATE = /[\ud800-\udbff](?![\udc00-\udfff])|(?<![\ud800-\udbff])[\udc00-\udfff]/g;

// The closing fence of the fenced code block that text ends inside, on a line of its own, or ""
// where a paragraph after text is not code. It is the Dispatch server's fenceCloser
// (usecases/asking/words.go): a reference footer or a paragraph of pictures added after an ask's
// wording first closes that block, so neither is code. Dispatch stores an ask's question with each
// CR LF and lone CR as LF (lineending.ToLF), and finds its fences there, so this reads text so.
export function fenceCloser(text: string): string {
  const lined = text;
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

// Why a Dispatch server refuses the options that a new ask or an edit sends, as it reads them
// before it writes anything (asks/routes/open.go refuseOptions): more than 8 options, or a label
// that is blank, or the same as an earlier one, once Go's JSON decoder has read each lone surrogate
// as U+FFFD, its line endings are LF and Go's strings.TrimSpace has trimmed it.
export function askOptionsProblem(options: unknown): string | undefined {
  if (!Array.isArray(options)) return undefined;
  if (options.length > ASK_OPTIONS_MAX) {
    return `CAP_EXCEEDED: The ask has ${options.length} options. Give ${ASK_OPTIONS_MAX} or fewer.`;
  }
  const seen = new Map<string, number>();
  for (const [index, option] of options.entries()) {
    const written = typeof option?.label === "string" ? option.label : "";
    const label = goTrimSpace(written.replace(LONE_SURROGATE, "\ud800\ud800".slice(0, 0) + "$&").replace(/\r\n?/g, "\n"));
    if (label === "") {
      return `INVALID_ASK: Option ${index + 1} has no label. Give each option a label.`;
    }
    const earlier = seen.get(label);
    if (earlier !== undefined) {
      return `INVALID_ASK: Options ${earlier + 1} and ${index + 1} have the same label, ${JSON.stringify(label)}. Give each option its own label.`;
    }
    seen.set(label, index);
  }
  return undefined;
}

export function askInputProblem(value: unknown, field: "question" | "summary"): string | undefined {
  if (typeof value === "string" && value.length > DISPATCH_ASK_QUESTION_MAX_UNITS) {
    return `The ${field} is ${value.length} UTF-16 units. Shorten it to ${DISPATCH_ASK_QUESTION_MAX_UNITS} or fewer. Link supporting details instead.`;
  }
  return undefined;
}
