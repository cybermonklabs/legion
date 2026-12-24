/** @stack real
 * Dispatch serves each seeded writing box, and a real browser takes one undo there that restores a
 * long selection: the box's own history puts the text and the selection back, and keeps the
 * selection's end, where it moves from, in the box's view, as the browser's own undo does. */
import { expect, type Locator, test } from "./textarea-list-test";
import { boxes, caret, openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

const LINES = 30;
const DRAFT = Array.from({ length: LINES }, (_, index) => `line ${index + 1}`).join("\n");
const KEPT = 5;

async function load(field: Locator, text: string): Promise<void> {
  await field.evaluate((textarea, value) => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(
      textarea,
      value
    );
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
  }, text);
  await expect(field).toHaveValue(text);
}

function selectionEnd(field: Locator) {
  return field.evaluate((box) => {
    if (!(box instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    const style = getComputedStyle(box);
    const lineHeight = Number.parseFloat(style.lineHeight);
    const end = box.selectionDirection === "backward" ? box.selectionStart : box.selectionEnd;
    let line = 0;
    for (
      let at = box.value.indexOf("\n");
      at !== -1 && at < end;
      at = box.value.indexOf("\n", at + 1)
    ) {
      line += 1;
    }
    const top = Number.parseFloat(style.paddingTop) + line * lineHeight;
    return {
      inView: top >= box.scrollTop - 1 && top + lineHeight <= box.scrollTop + box.clientHeight + 1,
      line: line + 1,
      lineHeight,
      scroll: {
        client: box.clientHeight,
        height: box.scrollHeight,
        top: Math.round(box.scrollTop),
      },
      selection: [box.selectionStart, box.selectionEnd],
    };
  });
}

for (const box of boxes) {
  // SLOW(>=2s): Opens the real writing box, loads a long draft, types over most of it and undoes once, reading the box's scroll after the undo.
  test(`${box}: one undo that puts back a long selection keeps the selection's end in the box's view`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 844, width: 1280 });
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, box);
    await load(field, DRAFT);
    const start = DRAFT.indexOf(`\nline ${KEPT + 1}\n`) + 1;
    await caret(field, start);
    await field.evaluate((textarea) => {
      if (!(textarea instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
      textarea.setSelectionRange(textarea.selectionStart, textarea.value.length, "forward");
    });
    await page.keyboard.type("x");
    await expect(field, `x typed over lines ${KEPT + 1} to ${LINES}`).toHaveValue(
      `${DRAFT.slice(0, start)}x`
    );
    await field.press("ControlOrMeta+z");
    await expect(field, "one undo puts the whole draft back").toHaveValue(DRAFT);
    await expect
      .poll(
        async () => {
          const at = await selectionEnd(field);
          const holds =
            at.inView &&
            at.line === LINES &&
            at.selection[0] === start &&
            at.selection[1] === DRAFT.length;
          return holds ? "in view" : JSON.stringify(at);
        },
        { message: `one undo keeps the restored selection's end, line ${LINES}, in the box's view` }
      )
      .toBe("in view");
  });
}
