import { whatScrolls, whereTheReaderIs } from "../doc/readers-place";

/**
 * The top a margin card wants on the new issue page: the top of its mark in the page's own
 * layout, less `origin`, the top of the card's region (`regionOrigin`, `card-stack.ts`). It
 * answers `undefined` off the new issue page, the tree under an element that carries
 * `data-issue-page`.
 *
 * On the new page a document scrolls in a box of its own (`EditorBox`, `StagedDocument.tsx`)
 * and with the page. Its cards stand in Details, a fixed drawer (`DetailsDrawer`, `Margin.tsx`).
 * No scroll of the document or the page moves that drawer. So the region's origin is already
 * its place in the page's layout, and the mark must be read in the page's layout too. That read
 * is the mark's top on screen, plus the scroll of each box that scrolls it (`whatScrolls`, each
 * read with `whereTheReaderIs`), plus the page's own scroll.
 *
 * On today's page the document scrolls with the page, and so does the margin beside it. The
 * page's scroll moves both, so the mark's top on screen is right there. Today's page gets
 * `undefined`, and the caller keeps its own measure.
 */
export function cardTopOnIssuePage(mark: HTMLElement, origin: number): number | undefined {
  if (mark.closest("[data-issue-page]") === null) {
    return undefined;
  }
  let top = mark.getBoundingClientRect().top;
  for (let box = whatScrolls(mark); box !== null; box = whatScrolls(box)) {
    top += whereTheReaderIs(box);
  }
  return top + whereTheReaderIs(null) - origin;
}
