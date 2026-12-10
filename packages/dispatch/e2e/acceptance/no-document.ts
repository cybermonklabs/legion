/** Runs `body` with a stand-in `document` where the process has none: one that holds no script,
 *  which the web app's client reads for the page's build (`runningBuild`), so each request it
 *  sends outside a browser names no build. Its `head` answers the client of a checkout that reads
 *  the scripts of the page's `<head>` (#7761), and the stand-in itself one that reads the whole
 *  document's, as a checkout before that change does. The stand-in goes when `body` settles. The
 *  lab's timer of `listAll` (`listall_spans` in lib.sh) runs the client in it. */
export async function withNoDocument<T>(body: () => Promise<T>): Promise<T> {
  const hadDocument = "document" in globalThis;
  if (!hadDocument)
    Object.defineProperty(globalThis, "document", {
      configurable: true,
      value: { head: { querySelectorAll: () => [] }, querySelectorAll: () => [] },
    });
  try {
    return await body();
  } finally {
    if (!hadDocument) Reflect.deleteProperty(globalThis, "document");
  }
}
