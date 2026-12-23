/** A decision's text reads as its one `decision` block; what a view draws is that block's own
 *  content. This module imports nothing, so the e2e suite, which Playwright loads outside Vite,
 *  reads it with no module that imports the block schema's JSON. */
const DECISION_OPENING = /^:{3,}decision(\{[^\n]*\})?\n/;
const DECISION_CLOSING = /\n:{3,}\n*$/;

/** The markdown of a decision's own content: its words without the lines that open and close its
 *  block. */
export function ownWords(text: string): string {
  return DECISION_OPENING.test(text)
    ? text.replace(DECISION_OPENING, "").replace(DECISION_CLOSING, "\n")
    : text;
}
