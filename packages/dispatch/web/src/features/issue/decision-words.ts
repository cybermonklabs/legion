const DECISION_OPENING = /^:{3,}decision(\{[^\n]*\})?\n/;
const DECISION_CLOSING = /\n:{3,}\n*$/;

export function ownWords(text: string): string {
  return DECISION_OPENING.test(text)
    ? text.replace(DECISION_OPENING, "").replace(DECISION_CLOSING, "\n")
    : text;
}
