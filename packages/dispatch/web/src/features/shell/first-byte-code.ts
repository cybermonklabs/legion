// A page's code that the page's head starts loading at its first byte (dispatch://INFRA-2918):
// the code of the page an address draws as it loads, where that code loads apart from the entry,
// so that its request runs beside the entry's rather than after the entry has run and asked for
// it. The build names each such page's code in the head (`web/vite.config.ts`'s `firstByteCode`):
// its own chunk and every chunk it imports but the entry, its whole import closure, which the
// page needs before it can draw. The head script (`head.ts`) preloads the one the address draws.
// It runs this module as the document is parsed, so it imports nothing: whatever it imported
// would be written into every page's HTML.

/** Each page whose code a build names in the head: the Inbox's (`features/inbox/inbox-code.ts`)
 *  and the Evals tab's (ProjectPage's, app.tsx's `preloadProjectPage`). */
export type FirstByteCode = "inbox" | "project-page";

/** The name of the meta element in which a build names `code`'s chunks: their paths, separated by
 *  spaces. The dev server writes none. */
export function codeMetaName(code: FirstByteCode): string {
  return `dispatch-code-${code}`;
}

/**
 * Starts loading `code` at the page's first byte: a module preload of each chunk the build named
 * for it in the head (`codeMetaName`), so each is fetched and compiled beside the entry, and the
 * entry's own load of the page's code finds it. The architect's one modulepreload of a page's code
 * is this: its whole import closure, each chunk once, started at the first byte.
 */
export function preloadAtFirstByte(code: FirstByteCode, document: Document): void {
  const paths = document
    .querySelector(`meta[name="${codeMetaName(code)}"]`)
    ?.getAttribute("content")
    ?.split(" ")
    .filter((path) => path !== "");
  for (const path of paths ?? []) {
    const link = document.createElement("link");
    link.rel = "modulepreload";
    // As the build's own module scripts and preloads are fetched.
    link.crossOrigin = "";
    link.href = path;
    document.head.append(link);
  }
}
