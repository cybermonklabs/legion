/** The lines of a box's text that are the reader's own words: every line but a quote's (`>`,
 *  after at most three spaces, as Markdown reads one). What a check of what the reader wrote
 *  reads - an empty answer, an answer shaped as a question - so a quote is never taken for it. */
export function ownWords(text: string): string {
  return text
    .split("\n")
    .filter((line) => !/^ {0,3}>/.test(line))
    .join("\n");
}
