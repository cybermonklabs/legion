/** The attribute for visible text from the page's own vocabulary. */
export const PAGE_CHROME_ATTRIBUTE = "data-page-chrome";

/** The attribute for text an author, the server or another surface supplies. */
export const AUTHOR_TEXT_ATTRIBUTE = "data-author-text";

export const pageChrome: Readonly<Record<string, string>> = Object.freeze({
  [PAGE_CHROME_ATTRIBUTE]: "",
});

export const authorText: Readonly<Record<string, string>> = Object.freeze({
  [AUTHOR_TEXT_ATTRIBUTE]: "",
});
