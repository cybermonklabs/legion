/** Runs `body` with a stand-in `document` where the process has none: one that holds no script,
 *  which the web app's client reads for the page's build (`runningBuild`), so each request it
 *  sends outside a browser names no build. The stand-in goes when `body` settles. The lab's timer
 *  of `listAll` (`listall_spans` in lib.sh) and the production check's test of the page's first
 *  request (`e2e/__tests__/priority-page-production.test.ts`) both run the client in it. */
export async function withNoDocument<T>(body: () => Promise<T>): Promise<T> {
  const hadDocument = "document" in globalThis;
  if (!hadDocument)
    Object.defineProperty(globalThis, "document", {
      configurable: true,
      value: { querySelectorAll: () => [] },
    });
  try {
    return await body();
  } finally {
    if (!hadDocument) Reflect.deleteProperty(globalThis, "document");
  }
}
