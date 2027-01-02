import { cutText } from "@legion/contracts/text-cut";

const HEAD_LENGTH = 120;

export function textHead(text: string, length: number = HEAD_LENGTH): string {
  const flat = text.replace(/\s+/g, " ").trim();
  if (flat.length <= length) return flat;
  return `${cutText(flat, length)}…`;
}

export const QUESTION_HEAD = 200;

const DISPATCH_WORDS_LABEL = "Dispatch's words:";

export function dispatchWordsText(
  words: string | null | undefined,
  render?: (words: string) => string
): string | undefined {
  if (words === null || words === undefined || words === "") return undefined;
  return `${DISPATCH_WORDS_LABEL} ${render === undefined ? words : render(words)}`;
}

export function askAnswerText(
  answer:
    | {
        readonly selected?: readonly string[] | null | undefined;
        readonly text?: string | null | undefined;
      }
    | null
    | undefined
): string {
  if (answer === null || answer === undefined) return "";
  const selected = (answer.selected ?? []).join(", ");
  const text = answer.text ?? "";
  if (text === "") return selected;
  if (selected === "") return text;
  return `${selected} - ${text}`;
}
