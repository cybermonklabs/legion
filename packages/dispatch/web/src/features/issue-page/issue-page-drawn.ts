import { useInsertionEffect } from "react";

/** The attribute the document element carries while the new issue page is drawn, which the rules
 *  of `styles.css` that reach past the page's own element read: the page's typeface on the whole
 *  document, the scroll padding, and the coarse floors of the page's writing box. An attribute
 *  rather than a search for the page's element from `html`: under `html:has([data-issue-page])`,
 *  each change under the document, a keystroke in a writing box among them, has the browser
 *  search the whole document for the page again. */
export const ISSUE_PAGE_DRAWN_ATTRIBUTE = "data-issue-page-drawn";

/** Marks the document element while the calling page is mounted. An insertion effect, so the mark
 *  stands before the layout effects of the page's own descendants measure under the rules it turns
 *  on, the writing box's first fit among them. */
export function useIssuePageDrawn(): void {
  useInsertionEffect(() => {
    document.documentElement.setAttribute(ISSUE_PAGE_DRAWN_ATTRIBUTE, "");
    return () => {
      document.documentElement.removeAttribute(ISSUE_PAGE_DRAWN_ATTRIBUTE);
    };
  }, []);
}
