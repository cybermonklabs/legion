/** @stack real pastes into the live document */
import { documentEditor, openWithCaret, paste } from "./editor";
import { expect, test } from "./test";

test("a refused paste no longer breaks the next paste in the live document", async ({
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
