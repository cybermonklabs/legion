import { useLayoutEffect } from "react";

/** The attribute the document element carries while the new issue page is drawn, which the rules
 *  of `styles.css` that reach past the page's own element read: the page's typeface on the whole
 *  document, the scroll padding, and the coarse floors of the page's writing box. An attribute
 *  rather than a search for the page's element from `html`: under `html:has([data-issue-page])`,
 *  each change under the document, a keystroke in a writing box among them, has the browser
 *  search the whole document for the page again. */
export const ISSUE_PAGE_DRAWN_ATTRIBUTE = "data-issue-page-drawn";

/** How many new issue pages are mounted, so a page that unmounts in the commit that mounts another
 *  leaves the attribute on. */
let drawnPages = 0;

/** Marks the document element while the calling page is mounted: from the commit that mounts it,
 *  so its rules hold from the first paint, to the commit that unmounts the last such page. */
export function useIssuePageDrawn(): void {
  useLayoutEffect(() => {
    const root = document.documentElement;
    drawnPages += 1;
    root.setAttribute(ISSUE_PAGE_DRAWN_ATTRIBUTE, "");
    return () => {
      drawnPages -= 1;
      if (drawnPages === 0) root.removeAttribute(ISSUE_PAGE_DRAWN_ATTRIBUTE);
    };
  }, []);
}
