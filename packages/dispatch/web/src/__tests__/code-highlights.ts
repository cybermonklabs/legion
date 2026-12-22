/**
 * The wait for the code highlighter. A reading surface replaces the `<code>` of each block it
 * highlights with a coloured copy once the highlighter's tokens come (`drawCodeHighlights`,
 * `features/refs/code-highlighting.ts`); the block's `<pre>` stays. So a code element a test
 * reads or holds before then can leave the page while the test still holds it.
 */

import { act } from "@testing-library/react";

import { requestCodeHighlighting } from "../features/refs/code-highlighting";

/**
 * Waits until the highlighter has answered each code block drawn under `root`, as the page asks
 * for it. The highlighter answers every wait on one source in the order it was asked, and at once
 * where no worker runs, so once this resolves the page's own wait on each block was answered
 * first, and the blocks under `root` are the ones the page keeps.
 */
export async function codeHighlightsSettled(root: ParentNode): Promise<void> {
  const waits = [
    ...root.querySelectorAll<HTMLElement>("pre[data-language] > code, code[data-language]"),
  ].map((code) => {
    const source = code.parentElement?.tagName === "PRE" ? code.parentElement : code;
    const answered = Promise.withResolvers<void>();
    requestCodeHighlighting(
      code.textContent ?? "",
      code.dataset.language ?? source.dataset.language ?? "",
      () => answered.resolve()
    );
    return answered.promise;
  });
  await act(async () => {
    await Promise.all(waits);
  });
}
