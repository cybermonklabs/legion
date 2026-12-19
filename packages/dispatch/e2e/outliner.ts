/** The outliner's platform chords and its block drag, as a person drives them on a document page:
 *  the outliner spec (`outliner.e2e.ts`) and the concurrent-edit witness's producers
 *  (`witness/gestures.ts`) share them. */

import { settledValue } from "./settled";
import { expect, type Locator, type Page } from "./test";

/** The chords of `page`'s platform: `move` with Shift and an arrow moves the selected block (Alt on
 *  Linux, Meta on macOS, `packages/proof-editor/src/outliner-keys.ts`), and `mod` is the command
 *  modifier. */
export async function outlinerKeys(page: Page) {
  // The context's user agent is fixed at creation; document loading cannot change this platform.
  const mac = await page.evaluate(() => navigator.userAgent.includes("Mac"));
  return {
    move: mac ? "Meta+Shift" : "Alt+Shift",
    mod: mac ? "Meta" : "Control",
  };
}

/** The outliner control of the block `source` stands in: its drag handle, or the button `name`. */
export async function blockControl(
  page: Page,
  source: Locator,
  name?: string,
  { click = true }: { click?: boolean } = {}
) {
  // Clicking supplies the caret block on touch; hovering supplies the pointed-at block on desktop,
  // where a row may leave the click out and keep the caret where it was.
  if (click) await source.click();
  await source.hover();
  const controls = page.locator(".proof-outline-controls:visible");
  const id = await settledValue("source block ID", () =>
    source.evaluate((element) => (element.closest("li") ?? element).getAttribute("data-block-id"))
  );
  if (!id) throw new Error("The target block has no stable ID");
  await expect(controls).toHaveAttribute("data-outline-block-id", id);
  return name === undefined
    ? controls.locator('button[draggable="true"]')
    : controls.getByRole("button", { name, exact: true });
}

/** Drags the block `source` stands in by its handle to the `edge` of the block `target` stands
 *  in, and requires the drop line where the drop lands. */
export async function dragBlock(
  page: Page,
  source: Locator,
  target: Locator,
  edge: "before" | "after"
) {
  const handle = await blockControl(page, source);
  await expect(handle).toHaveCount(1);
  const start = await settledValue("source handle geometry", () => handle.boundingBox());
  const end = await settledValue("destination block geometry", () => target.boundingBox());
  if (!start || !end) throw new Error("Missing visible drag endpoints");
  // This context's pointer capabilities are fixed at creation; document layout cannot change them.
  const coarse = await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches);
  expect(start.x).toBeGreaterThanOrEqual(0);
  expect(start.width).toBe(24);
  expect(start.height).toBe(coarse ? 44 : 24);
  const destination = await settledValue("destination line geometry", () =>
    target.evaluate((element) => {
      const rect = (element.closest("li") ?? element).getBoundingClientRect();
      return { top: rect.top, bottom: rect.bottom };
    })
  );
  // The handle is entirely to the left of its text, not an overlay on the words.
  const text = await settledValue("source text geometry", () => source.boundingBox());
  if (!text) throw new Error("Missing source text");
  expect(start.x + start.width).toBeLessThanOrEqual(text.x);
  await page.mouse.move(start.x + start.width / 2, start.y + start.height / 2);
  await page.mouse.down();
  await page.mouse.move(start.x + start.width / 2 + 10, start.y + start.height / 2, { steps: 3 });
  await page.mouse.move(
    end.x + end.width / 2,
    edge === "before" ? end.y + 2 : end.y + end.height - 2,
    { steps: 12 }
  );
  const line = page.locator(".proof-outline-drop-line");
  await expect(line).toBeVisible();
  const indicator = await settledValue("drop indicator geometry", () => line.boundingBox());
  if (!indicator) throw new Error("Missing drop indicator");
  expect(
    Math.abs(indicator.y - (edge === "before" ? destination.top : destination.bottom))
  ).toBeLessThan(3);
  await page.mouse.up();
  await expect(line).toBeHidden();
}
