/** @stack real
 * A probe, not a row: a character typed in the middle of a draft past the live view's box's cap,
 * keydown to the next drawn frame, ten times each on the timing row's 31,990-character text and on
 * a draft of 30 short lines. */
import { expect, test } from "./textarea-list-test";
import { caret, openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

const LONG_BLOCK = "\n  *\n   > - -\n\ta\n\t1)";
const LONG_BLOCKS = LONG_BLOCK.repeat(Math.floor((31_990 - "* a".length) / LONG_BLOCK.length));
const LONG_TEXT = `* ${"a".repeat(31_990 - "* ".length - LONG_BLOCKS.length)}${LONG_BLOCKS}`;
const SHORT_LINES = Array.from({ length: 30 }, (_, index) => `line ${index + 1}`).join("\n");

for (const [name, text] of [
  ["long", LONG_TEXT],
  ["30 lines", SHORT_LINES],
] as const) {
  test(`typing mid: agent live composer, ${name}`, async ({ page }) => {
    test.setTimeout(240_000);
    await page.setViewportSize({ height: 844, width: 1280 });
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "agent live composer");
    await field.evaluate((textarea) => {
      const record = { pressed: [] as number[], shown: [] as number[] };
      (window as unknown as { __rec: typeof record }).__rec = record;
      let pressed = false;
      window.addEventListener(
        "keydown",
        (event) => {
          if (event.key !== "x" || event.target !== textarea) return;
          record.pressed.push(event.timeStamp);
          pressed = true;
        },
        { capture: true }
      );
      textarea.addEventListener("input", () => {
        if (!pressed) return;
        pressed = false;
        requestAnimationFrame(() => setTimeout(() => record.shown.push(performance.now()), 0));
      });
    });
    await field.evaluate((textarea, value) => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(
        textarea,
        value
      );
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    }, text);
    await expect(field).toHaveValue(text);
    const middle = text.indexOf("\n", Math.floor(text.length / 2));
    await caret(field, middle);
    for (let press = 1; press <= 10; press++) {
      await field.press("x");
      await expect
        .poll(() =>
          page.evaluate(() => (window as unknown as { __rec: { shown: number[] } }).__rec.shown.length)
        )
        .toBe(press);
    }
    const record = await page.evaluate(
      () => (window as unknown as { __rec: { pressed: number[]; shown: number[] } }).__rec
    );
    const answers = record.shown.map((at, index) => Math.round(at - (record.pressed[index] ?? at)));
    const sorted = [...answers].sort((a, b) => a - b);
    console.log(
      `TYPING_MID ${name}: median ${sorted[4]} ninth ${sorted[8]} ${JSON.stringify(answers)}`
    );
  });
}
