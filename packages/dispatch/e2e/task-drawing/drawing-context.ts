/** The signed-in context the one-process drawing rows use to read each drawing function's inputs
 *  without changing them (`probeContext`, `./rows.ts`). */

import type { Browser, BrowserContext } from "../test";
import { asUser } from "../users";
import { probeContext } from "./rows";

/** A context signed in as alice whose pages report each tree the probed functions are handed,
 *  keeping those that hold one of `words`. */
export async function probedContext(
  browser: Browser,
  words: readonly string[]
): Promise<BrowserContext> {
  const context = await asUser(browser, "alice");
  await probeContext(context, words);
  return context;
}
