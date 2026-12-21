/** @stack real
 * Tester's probe (LINUX-2760 doc-rows), never for merge: reads the document's Spec panel for help
 * text in the two states where the Proof editor draws a placeholder, an empty list item just made
 * with Enter and an empty document, and prints the CSS content each paragraph draws. */
import { expectNoHelpText } from "./help-text";
import { listItems, openListSpec } from "./list-items";
import { placeCaretIn } from "./editor";
import { expect, type Locator, test } from "./test";

function drawn(editor: Locator) {
  return editor.evaluate((root) =>
    Array.from(root.querySelectorAll("p")).map((p) => ({
      after: getComputedStyle(p, "::after").content,
      before: getComputedStyle(p, "::before").content,
      text: p.textContent,
    }))
  );
}

test("probe: an empty list item just made with Enter", async ({ page }) => {
  const editor = await openListSpec(page, "- Parent\n- Target\n", "Target");
  const panel = page.getByRole("tabpanel", { name: "Spec" });
  await expectNoHelpText(editor, panel, "at rest");
  await placeCaretIn(editor, "after", "Target");
  await page.keyboard.press("Enter");
  expect(await listItems(editor), "the item Enter made").toEqual([
    ["Parent", null],
    ["Target", null],
    ["", null],
  ]);
  await expect(editor).toBeFocused();
  console.log(`PROBE empty item drawn: ${JSON.stringify(await drawn(editor))}`);
  await expectNoHelpText(editor, panel, "with the caret in an empty list item");
});

test("probe: an empty document", async ({ page }) => {
  const editor = await openListSpec(page, "Words\n", "Words");
  const panel = page.getByRole("tabpanel", { name: "Spec" });
  await placeCaretIn(editor, "after", "Words");
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.press("Backspace");
  await expect(editor).not.toContainText("Words");
  await expect(editor).toBeFocused();
  console.log(`PROBE empty document drawn: ${JSON.stringify(await drawn(editor))}`);
  await expectNoHelpText(editor, panel, "in an empty document");
});
