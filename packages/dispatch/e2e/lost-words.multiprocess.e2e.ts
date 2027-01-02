/** @stack real an agent's edit on each of two Dispatch processes deletes a paragraph that holds the
 *  unsent words of a page on process B */
import { baseUrl } from "./api";
import { type DispatchProcess, processPinCookie } from "./harness-processes";
import {
  openDocument,
  wordsTypedBesideADeletion,
  wordsTypedWhileOffline,
} from "./lost-words-checks";
import { expect, type Page, test } from "./test";
import { withAlice } from "./users";

test.beforeEach(async () => {
  const reset = await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
  expect(reset.status, "POST /_proxy/reset").toBe(204);
});

async function onProcessB(page: Page): Promise<Page> {
  await page.context().addCookies([{ name: processPinCookie, url: baseUrl, value: "b" }]);
  return page;
}

for (const { editor, where } of [
  { editor: "b", where: "the page's own process" },
  { editor: "a", where: "the other process" },
] as const satisfies readonly { editor: DispatchProcess; where: string }[]) {
  // SLOW(>=2s): two agent edits that the page hears over its socket, and typing that the server stores first.
  test(`words typed as an edit on ${where} deletes their paragraph are shown`, async ({
    browser,
  }) => {
    await withAlice(browser, async (alicePage) => {
      const page = await onProcessB(alicePage);
      await wordsTypedBesideADeletion(
        page,
        await openDocument(page, "Words beside an edit"),
        editor
      );
    });
  });

  // SLOW(>=2s): three document loads with a Yjs sync each, and a severed socket.
  test(`words typed offline in a paragraph that an edit on ${where} deletes are shown after a reload`, async ({
    browser,
  }) => {
    await withAlice(browser, async (alicePage) => {
      const page = await onProcessB(alicePage);
      await wordsTypedWhileOffline(page, await openDocument(page, "Words typed offline"), editor);
    });
  });
}
