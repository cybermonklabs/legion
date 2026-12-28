import { type Selection, selectionFrom, selectionParams } from "../shared/contract";

/**
 * The read that the page at `url` sends first, for an address that holds only the shared selection.
 * The page's HTML answer starts it (`preloadScript`), so it runs while the browser loads and runs
 * the bundle, not after. `web/src/preload.test.tsx` runs the HTML answer's script and then the page,
 * and fails if the page does not take each read the script started: a read the page does not take
 * costs the server a second read. An address with a page parameter, or one the selection rules
 * refuse, gets none, as only the page knows how it reads them.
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
      // A window of UTC bounds gets none: the page may round it before it reads.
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

/**
 * The script that starts `reads` as the browser parses the HTML. `fetchAnswer` (web/src/api.ts)
 * takes each answer once, by its address, instead of sending the read. A
 * `Link: rel=preload; as=fetch` header would start the read as early, but WebKit, and so every
 * browser on iOS, does not reuse such a preload and sends the read again
 * (https://bugs.webkit.org/show_bug.cgi?id=236009). A read that fails is sent again by the page.
 */
export function preloadScript(reads: readonly string[]): string {
  // In JSON, "<" is written as \u003c, so no address can end the script element.
  const addresses = JSON.stringify(reads).replaceAll("<", "\\u003c");
  return `<script>(()=>{const started=window.__activityPreload={};for(const read of ${addresses})(started[read]=fetch(read)).catch(()=>{});})();</script>`;
}
