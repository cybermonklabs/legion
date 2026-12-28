import { selectionFrom } from "../shared/contract";
import { formatReadTag, preloadGlobal, readHeader, windowKey } from "../shared/page-markers";
import { activityAddress, readAddress } from "../web/src/address";
import { loadFirstReads } from "./first-reads";

/** The pages whose first read the HTML answer starts: each page's own `first-read.ts`. */
const firstReads = await loadFirstReads();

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
 * The script that starts tagged reads as the browser parses the HTML. The page takes each answer
 * once by its address at its first attempt. A `Link: rel=preload; as=fetch` header would start
 * the read as early, but WebKit, and so every browser on iOS, does not reuse such a preload and
 * sends the read again (https://bugs.webkit.org/show_bug.cgi?id=236009). A read that fails is
 * sent again by the page.
 */
export function preloadScript(reads: readonly string[]): string {
  const requests = reads.map((address) => {
    const { searchParams } = new URL(address, "http://activity.test");
    const additional = [...searchParams.keys()].map((name) => ({ name }));
    const { window } = selectionFrom(searchParams, additional);
    return [address, formatReadTag({ role: "first", attempt: 1, window: windowKey(window) })];
  });
  const encoded = JSON.stringify(requests).replaceAll("<", "\\u003c");
  return `<script>(()=>{const started=window[${JSON.stringify(preloadGlobal)}]={};for(const [read,tag] of ${encoded})(started[read]=fetch(read,{headers:{${JSON.stringify(readHeader)}:tag}})).catch(()=>{});})();</script>`;
}
