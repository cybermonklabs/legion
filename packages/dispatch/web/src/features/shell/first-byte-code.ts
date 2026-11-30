// A page's code that the page's head starts loading at its first byte (dispatch://INFRA-2918):
// the code of the page an address draws as it loads, where that code loads apart from the entry,
// so that its request runs beside the entry's rather than after the entry has run and asked for
// it. The build names each such page's code in the head (`web/vite.config.ts`'s `firstByteCode`):
// its own chunk and every chunk it imports but the entry, its whole import closure, which the
// page needs before it can draw; and it names the entry's own chunk. The head script (`head.ts`)
// preloads the one the address draws, the entry's first. It runs this module as the document is
// parsed, so it imports nothing: whatever it imported would be written into every page's HTML.

/** Each page whose code a build names in the head: the Inbox's (`features/inbox/inbox-code.ts`)
 *  and the Evals tab's (ProjectPage's, app.tsx's `preloadProjectPage`). */
export type FirstByteCode = "inbox" | "project-page";

/** The name of the meta element in which a build names `code`'s chunks: their paths, separated by
 *  spaces. The dev server writes none. */
export function codeMetaName(code: FirstByteCode): string {
  return `dispatch-code-${code}`;
}

/** The name of the meta element in which a build names the entry's own chunk: its path. */
export const ENTRY_META = "dispatch-entry";

/**
 * Starts loading `code` at the page's first byte, behind the entry: a module preload of the
 * entry's own chunk (`ENTRY_META`) at high priority, then one of each chunk the build named for
 * the page (`codeMetaName`) at low priority, so each is fetched and compiled beside the entry, and
 * the entry's own load of the page's code finds it. The architect's one modulepreload of a page's
 * code is this: its whole import closure, each chunk once, started at the first byte.
 *
 * The head script runs before the parser reaches the entry's own script and the stylesheet, and
 * Dispatch serves HTTP/1.1, so a browser holds at most six connections to it. With the page's
 * preloads at the default priority, asked for before the entry's request, the Evals tab's entry
 * ran about 46 ms later on the Broadwell bench, while ProjectPage's chunk arrived earlier
 * (dispatch://INFRA-2918). So the entry's request is asked for before any page chunk's, and the
 * page's at low priority, which lets the browser send the entry's and the stylesheet's ahead of
 * them. A chunk already preloaded is not asked for again.
 */
export function preloadAtFirstByte(code: FirstByteCode, document: Document): void {
  const paths = namedPaths(document, codeMetaName(code));
  if (paths.length === 0) return;
  for (const entry of namedPaths(document, ENTRY_META)) modulePreload(document, entry, "high");
  for (const path of paths) modulePreload(document, path, "low");
}

/** The paths the build named in the head's meta element `name`, none where it wrote none. */
function namedPaths(document: Document, name: string): string[] {
  const content = document.querySelector(`meta[name="${name}"]`)?.getAttribute("content") ?? "";
  return content.split(" ").filter((path) => path !== "");
}

/** Appends to the head a module preload of `path` at `priority`, where none is there yet. */
function modulePreload(document: Document, path: string, priority: "high" | "low"): void {
  if (document.head.querySelector(`link[rel="modulepreload"][href="${path}"]`) !== null) return;
  const link = document.createElement("link");
  link.rel = "modulepreload";
  // As the build's own module scripts and preloads are fetched.
  link.crossOrigin = "";
  link.setAttribute("fetchpriority", priority);
  link.href = path;
  document.head.append(link);
}
