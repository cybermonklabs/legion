/** @stack real an agent deletes a paragraph that holds a page's unsent words, through the document
 *  socket, IndexedDB and localStorage */
import {
  lostWords,
  openDocument,
  removedLine,
  wordsTypedBesideADeletion,
  wordsTypedWhileOffline,
} from "./lost-words-checks";
import { expect, test } from "./test";
import { withAlice } from "./users";

// SLOW(>=2s): two agent edits that the page hears over its socket, and typing that the server stores first.
test("words typed as an agent deletes their paragraph are shown, and words that the agent had read are not", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    await wordsTypedBesideADeletion(page, await openDocument(page, "Words beside a deletion"));
  });
});

// SLOW(>=2s): three document loads with a Yjs sync each, and a severed socket.
test("words typed offline in a paragraph that an agent deletes are shown after a reload, until the person puts them back", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    await wordsTypedWhileOffline(page, await openDocument(page, "Words typed offline"));
  });
});

// SLOW(>=2s): two agent edits that the page hears over its socket, and typing that the server stores first.
test("on a phone the removed words take one line, their actions the next, and a finger finds Dismiss @phone @phone-only", async ({
  page,
}) => {
  await wordsTypedBesideADeletion(page, await openDocument(page, "Words on a phone"), {
    shown: /^Your words were removed: “Carry a .+…”$/u,
    typed: "Carry a second rope because the rail of the red bridge is loose on the left side.",
  });
  const notice = lostWords(page);
  const line = await removedLine(page).boundingBox();
  const dismiss = notice.getByRole("button", { name: "Dismiss" });
  const close = await dismiss.boundingBox();
  const box = await notice.boundingBox();
  if (line === null || close === null || box === null) throw new Error("the notice has no box");
  expect(line.x + line.width).toBeLessThanOrEqual(box.x + box.width);
  expect(close.y).toBeGreaterThanOrEqual(line.y + line.height);
  expect(box.height, "two lines of 44 pixels and the padding").toBeLessThanOrEqual(100);

  const centre = { x: close.x + close.width / 2, y: close.y + close.height / 2 };
  for (const [x, y] of [
    [-21, 0],
    [21, 0],
    [0, -21],
    [0, 21],
  ] as const) {
    const touched = await page.evaluate(
      (at) => document.elementFromPoint(at.x, at.y)?.closest("button")?.getAttribute("aria-label"),
      { x: centre.x + x, y: centre.y + y }
    );
    expect(touched, `${x}, ${y} from the middle`).toBe("Dismiss");
  }
  await page.touchscreen.tap(centre.x, centre.y + 21);
  await expect(notice).toHaveCount(0);
});
