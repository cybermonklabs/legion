/** A line ending, in any of the three forms markdown reads as one: inside a text run, where the
 *  parse leaves it, between the lines of a plain text (`features/decision-card/stored-reading.ts`'s
 *  `plainReading`), and between the lines of a code block's code
 *  (`features/issue-page/node-references/references-list.ts`'s `blockLine`). */
export const LINE_FEED = /\r\n?|\n/gu;
