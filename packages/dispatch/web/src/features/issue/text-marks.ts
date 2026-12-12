/**
 * The two marks that divide an issue page's own words from text it did not author: every element
 * whose visible text is the page's own vocabulary carries `PAGE_CHROME_ATTRIBUTE`, and every
 * element whose visible text came from a person or an agent carries `AUTHOR_TEXT_ATTRIBUTE`
 * (`features/issue-page/page-words.ts` says how a reader of the page's words reads them).
 *
 * Both issue pages draw them. Today's page draws them through the header and the sidebar it
 * shares with the new issue page, which read them here. They are here, in a file of data that
 * imports nothing, because a chunk of today's pages may hold this file and holds nothing of the
 * new page's word list (`web/scripts/today-chunks.ts`, rule 1).
 */

/** The attribute every element carries whose visible text is the page's own vocabulary. */
export const PAGE_CHROME_ATTRIBUTE = "data-page-chrome";

/**
 * The attribute every element carries whose visible text is not the page's own vocabulary: what
 * a person or an agent wrote - a title, a name, a node's own text, a value - and what another
 * surface the page hosts draws in its own words, such as a document's rendered body on its
 * stage (`features/issue-page/document-stage.tsx`) or the margin's own cards inside the panel
 * (`features/issue-page/IssueMargin.tsx`). The page declares the words it says itself, and marks
 * the rest as text it did not author.
 */
export const AUTHOR_TEXT_ATTRIBUTE = "data-author-text";

/** The mark an element wears whose text is the page's own vocabulary: `<span {...pageChrome}>`,
 *  so the attribute is spelled once. */
export const pageChrome: Readonly<Record<string, string>> = Object.freeze({
  [PAGE_CHROME_ATTRIBUTE]: "",
});

/** The same, for text the page did not author (`AUTHOR_TEXT_ATTRIBUTE`). */
export const authorText: Readonly<Record<string, string>> = Object.freeze({
  [AUTHOR_TEXT_ATTRIBUTE]: "",
});
