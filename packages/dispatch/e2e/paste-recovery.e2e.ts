/** @stack real pastes into the live document */
import { documentEditor, openWithCaret, paste } from "./editor";
import { expect, test } from "./test";

// LEGION-566. The live document editor's parserCtx singleton is built once, at boot
// (@milkdown/core's `parser` plugin), and the editor's plain-text paste (`parsePlainText` in
// packages/proof-editor/src/clipboard-paste.ts) reads it, uncaught, for every text/plain paste. A
// paste it refuses - a mark span of a kind this schema has no parser for, the same mid-paragraph
// throw markdown-engine.test.ts's LEGION-540 fixture exercises for the headless parser - used to
// leave that singleton's parser stack open, so the next, perfectly ordinary paste in the same
// document also failed to reach it, for the rest of the session.
// proof-editor's lib.ts now rebuilds the parser on a throw instead of reusing the corrupted one.
// @pr: The live document: a refused paste must not break the next one for the rest of the session.
test("a refused paste no longer breaks the next paste in the live document @pr", async ({
  browser,
}) => {
  const { alice, page } = await openWithCaret(
    browser,
    "Paste recovery",
    "Intro text.",
    "text.",
    "end"
  );
  try {
    await paste(page, { html: "", text: 'see <span data-dispatch="bogus">this</span> now' });
    await paste(page, { html: "", text: "Fixed two bugs" });
    await expect(documentEditor(page)).toContainText("Fixed two bugs");
  } finally {
    await alice.close();
  }
});
