import { activityAddress, readAddress } from "../web/src/address";
import type { FirstRead } from "../web/src/surface";
import { experimentFirstRead } from "../web/src/surfaces/experiment/first-read";
import { overviewFirstRead } from "../web/src/surfaces/overview/first-read";
import { timelineFirstRead } from "../web/src/surfaces/timeline/first-read";

/** The pages whose first read the HTML answer starts. Each page builds its own read. */
const firstReads: readonly FirstRead[] = [
  overviewFirstRead,
  timelineFirstRead,
  experimentFirstRead,
];

/**
 * The read that the page at `url` sends first, as the page's own `FirstRead` builds it from the
 * address the page reads (`readAddress`). The page's HTML answer starts it (`preloadScript`), so it
 * runs while the browser loads and runs the bundle, not after. `web/src/preload.test.tsx` runs the
 * HTML answer's script and then the page, and fails if the page does not take each read the script
 * started: a read the page does not take costs the server a second read. An address the selection
 * rules refuse gets none, as the page shows an error and reads nothing.
 */
export function preloadReads(url: URL): string[] {
  const page = firstReads.find(({ path }) => path === url.pathname);
  if (!page) return [];
  const { selection, queryParameters } = readAddress(
    url.pathname,
    url.search,
    page.queryParameters
  );
  const read = selection && page.read(selection, queryParameters);
  return read ? [activityAddress(read)] : [];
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
