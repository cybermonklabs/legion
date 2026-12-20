/** @stack real
 * Dispatch serves each writing box, and a real browser takes its Tab over a selection that runs
 * from one list item into the next: the item where the selection starts moves, and the selection
 * stays on the same characters. */
import { expect, type Locator, test } from "./textarea-list-test";
import { boxes, openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

const FLAT = "- One\n- Two\n- Three";
const NESTED = "- One\n  - Two\n- Three";

/** From inside Two's words into Three's, in `text`. */
function intoThree(text: string): [number, number] {
  return [text.indexOf("Two") + 1, text.indexOf("Three") + 2];
}

async function selection(field: Locator) {
  return field.evaluate((element) => {
    if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    return [element.selectionStart, element.selectionEnd, element.selectionDirection];
  });
}

for (const box of boxes) {
  // SLOW(>=2s): Opens the real writing box, selects from the second list item into the third, presses Tab and undoes it.
  test(`${box}: Tab with a selection from the second item into the third moves the second item alone`, async ({
    page,
  }) => {
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, box);
    await field.fill(FLAT);
    await field.focus();
    await field.evaluate((element, [start, end]) => {
      if (!(element instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
      element.setSelectionRange(start, end, "forward");
    }, intoThree(FLAT));
    await field.press("Tab");
    await expect(
      field,
      "Tab moves the item the selection starts in, and no other line"
    ).toHaveValue(NESTED);
    await expect(field).toBeFocused();
    expect(await selection(field), "the selection stays on the same characters").toEqual([
      ...intoThree(NESTED),
      "forward",
    ]);
    await field.press("ControlOrMeta+z");
    await expect(field, "one undo restores the text").toHaveValue(FLAT);
    expect(await selection(field), "the undo puts back the selection Tab found").toEqual([
      ...intoThree(FLAT),
      "forward",
    ]);
  });
}
