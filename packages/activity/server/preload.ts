import { type Selection, selectionFrom, selectionParams } from "../shared/contract";

/**
 * The read that the page at `url` sends first, for an address that holds only the shared selection.
 * The page's HTML answer names it in a preload header (`serveAssets`), so the browser sends it
 * while it loads and runs the bundle, not after. `web/src/preload.test.tsx` renders each page and
 * fails if the page does not send the read named here: a preload the page does not use costs the
 * server a second read. An address with a page parameter, or one the selection rules refuse, gets
 * no preload, as only the page knows how it reads them.
 */
export function preloadReads(url: URL): string[] {
  let selection: Selection;
  try {
    selection = selectionFrom(url.searchParams);
  } catch {
    return [];
  }
  const params = selectionParams(selection);
  switch (url.pathname) {
    case "/":
      return [`/api/overview?${params}`];
    case "/timeline":
      return [`/api/timeline?${params}`];
    case "/experiment":
      // The page rounds UTC bounds to whole hours before it reads; a 24- or 168-hour window is
      // already whole.
      if (!("hours" in selection.window)) return [];
      return selection.scope.kind === "experiments"
        ? [`/api/experiment?${params}`]
        : [
            `/api/experiment/list?${selectionParams({ scope: { kind: "all" }, window: selection.window })}`,
          ];
    default:
      return [];
  }
}
