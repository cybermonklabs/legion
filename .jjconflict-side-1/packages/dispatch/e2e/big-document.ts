/** The one workload of `selection-in-view-boxes.e2e.ts` and `block-places.e2e.ts`, written once so
 *  that both read what another reader's typing costs over the same document and the same typing:
 *  the document, and the characters the other reader types at the end of its last paragraph. */

const SECTIONS = 600;
/** The opening paragraph and heading, three blocks in each section, and the closing heading and
 *  paragraph. */
export const BLOCKS = SECTIONS * 3 + 4;
/** The document's first paragraph, at the end of which the reader puts the caret. */
export const FIRST = "Intro paragraph";
/** The document's last paragraph, which the other reader types at the end of. */
export const LAST = "Outside paragraph";
/** The 20 characters the other reader types. */
export const TYPED = "abcdefghijklmnopqrst";

/** An opening paragraph and heading, then 600 sections of a heading, a paragraph and a nested
 *  list each, then a closing heading and paragraph. */
export function bigDocument(): string {
  const blocks = [FIRST, "# Top"];
  for (let i = 0; i < SECTIONS; i++) {
    blocks.push(
      `## Section ${i}`,
      `Paragraph ${i} with some words in it.`,
      `- Item ${i}a\n  - Child ${i}`
    );
  }
  blocks.push("# End", LAST);
  return `${blocks.join("\n\n")}\n`;
}
